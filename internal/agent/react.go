package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/hooks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/pipeline"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

type StepResult struct {
	Thought             string
	Action              string
	Observation         string
	ToolCalls           []providers.ToolCall
	ToolResults         []ToolResult
	Tokens              providers.Usage
	VerificationFailure string
	// LoopStop is set when the loop detector ended the turn.
	LoopStop string
	Done     bool
}

type ToolResult struct {
	ToolCallID string          `json:"tool_call_id"`
	ToolName   string          `json:"tool_name"`
	Output     json.RawMessage `json:"output"`
	Error      error           `json:"-"`
}

func (a *Agent) step(ctx context.Context) (*StepResult, error) {
	prov := a.currentProvider()
	if prov == nil {
		return nil, fmt.Errorf("agent: provider not configured (Config.Provider was nil)")
	}
	req := a.buildRequest(ctx)
	// Notices are for streaming clients; Run callers read events instead.
	_ = a.takeStreamNotices()

	resp, err := providers.WithRetryCtx(ctx, func() (*providers.Response, error) {
		if err := checkModelCall(ctx); err != nil {
			return nil, err
		}
		r, e := prov.Complete(ctx, req)
		if err := recordProviderUsage(ctx, usageResponseModel(req.Model, r), r.Usage, r.UsageReported); err != nil {
			return &r, err
		}
		return &r, e
	}, func(err error) bool {
		var httpErr *providers.HTTPError
		if errors.As(err, &httpErr) {
			return httpErr.IsRetryable()
		}
		return false
	})
	if err != nil {
		return nil, fmt.Errorf("provider complete: %w", err)
	}

	if resp.Model != "" {
		// SetModel takes the write lock; bare assignment races with the
		// many RLock-protected reads of a.model elsewhere (OpenCode #2).
		a.SetModel(resp.Model)
	}

	result := &StepResult{
		Thought:   resp.Content,
		Tokens:    resp.Usage,
		ToolCalls: resp.ToolCalls,
	}

	// §4.10 post-response filter (sycophancy strip etc.). Mirrors
	// the stream path. The react path is the non-streaming variant
	// used by `overkill run`; both code paths now share the cleanup.
	filtered := a.applyResponseFilter(resp.Content)

	if len(resp.ToolCalls) == 0 {
		if note := a.verificationCompletion(ctx); note != "" {
			filtered = "Post-write verification failed.\n\n" + note
			result.VerificationFailure = note
		}
		a.appendMessage(providers.Message{
			Role:    "assistant",
			Content: filtered,
		})
		result.Done = true
		result.Thought = filtered
		// §4.19 journal: record agent reply (no tool calls).
		a.recordFlight(journal.EntryAgentReply, filtered)
		return result, nil
	}

	a.appendMessage(providers.Message{
		Role:      "assistant",
		Content:   filtered,
		ToolCalls: resp.ToolCalls,
	})

	// §4.19 journal: record agent reply + tool call dispatch.
	a.recordFlight(journal.EntryAgentReply, filtered+" [dispatched "+fmt.Sprintf("%d", len(resp.ToolCalls))+" tool calls]")

	result.ToolResults = make([]ToolResult, 0, len(resp.ToolCalls))

	for _, tc := range resp.ToolCalls {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("context cancelled: %w", ctx.Err())
		default:
		}

		if a.hooks != nil {
			a.hooks.Fire(ctx, hooks.BeforeToolCall, hooks.Event{
				ToolName:  tc.Name,
				ToolInput: json.RawMessage(tc.Arguments),
				SessionID: a.SessionID(),
			})
		}

		if !a.checkToolCallApproval(ctx, tc.ID, tc.Name, tc.Arguments) {
			deniedErr := a.denialError(tc.Name, tc.Arguments)
			result.ToolResults = append(result.ToolResults, ToolResult{
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Error:      deniedErr,
			})
			a.appendToolResultMessage(tc.ID, tc.Name, json.RawMessage(`{}`), deniedErr)
			continue
		}

		var input json.RawMessage
		if tc.Arguments != "" {
			input = json.RawMessage(tc.Arguments)
		} else {
			input = json.RawMessage("{}")
		}

		// Forethought: assess the impact of this tool call BEFORE execution
		// so subscribers (plugins, journal, telemetry) can flag protected-path
		// edits, dangerous shell, etc. Defensive — never panics the loop.
		a.emitImpact(tc.Name, input)

		// Master plan §4.3 Pre-Exec Command Scanner: re-run the security
		// scanners against the LLM-generated tool call. The user-input
		// scan at Run() entry doesn't see this — a jailbroken model can
		// synthesise destructive commands that bypass that gate. We feed
		// the scanner the actual command/path so deny patterns fire HERE
		// even when the original user message looked benign.
		if blocked, reason := a.preToolScan(tc.Name, string(input)); blocked {
			a.emit("tool_call_blocked", map[string]any{
				"tool":       tc.Name,
				"reason":     reason,
				"session_id": a.SessionID(),
			})
			blockErr := fmt.Errorf("tool %q blocked by security scanner: %s", tc.Name, reason)
			result.ToolResults = append(result.ToolResults, ToolResult{
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Error:      blockErr,
			})
			a.appendToolResultMessage(tc.ID, tc.Name, json.RawMessage(`{}`), blockErr)
			continue
		}

		// §6.5 Red Team trigger: emit a recommendation when a
		// write-class tool touches a critical-system path (auth /
		// crypto / payments / data-loss). Non-blocking — surfaces
		// the suggestion via event so the user can opt into
		// wall_ouroboros without paying the LLM cost on every call.
		a.preToolRedTeamCheck(tc.Name, input)

		// A configured checkpoint is required before its protected mutation.
		// Never acknowledge an uncaptured write as protected.
		if reason, err := a.preToolCheckpoint(tc.Name, string(input)); err != nil {
			a.emit("checkpoint_failed", map[string]any{
				"tool":       tc.Name,
				"reason":     reason,
				"error":      err.Error(),
				"session_id": a.SessionID(),
			})
			checkpointErr := fmt.Errorf("tool %q not executed: required checkpoint failed: %w", tc.Name, err)
			result.ToolResults = append(result.ToolResults, ToolResult{ToolCallID: tc.ID, ToolName: tc.Name, Error: checkpointErr})
			a.appendToolResultMessage(tc.ID, tc.Name, json.RawMessage(`{}`), checkpointErr)
			continue
		} else if reason != "" {
			a.emit("checkpoint_taken", map[string]any{
				"tool":       tc.Name,
				"reason":     reason,
				"session_id": a.SessionID(),
			})
		}

		// Notify subscribers (plugins, journal) before execution.
		a.emit("tool_call", map[string]any{
			"tool":       tc.Name,
			"input":      string(input),
			"session_id": a.SessionID(),
		})
		// Preamble streaming: emit a short natural-language preamble
		// before tool execution (like Codex's "thinking" messages).
		if a.thinkEnabled() {
			a.emit("thinking", map[string]any{
				"message":    generatePreamble(tc.Name),
				"tool":       tc.Name,
				"session_id": a.SessionID(),
			})
		}
		toolResult, toolErr := a.executeTool(ctx, tc.Name, input)

		// §4.19 journal: record tool execution. Best-effort only.
		a.recordFlight(journal.EntryToolCall, tc.Name+" input="+string(input))

		// Append to the cryptographic receipt chain so the non-streaming
		// react path produces the same audit trail as the streaming path.
		// Old code only appended in stream.go — every TUI / Run()-based
		// tool call (the entire non-streaming code path) had no record.
		if a.receipts != nil {
			a.receipts.Append(a.SessionID(), tc.Name, input, toolResult, toolErr)
		}

		if a.hooks != nil {
			hookOutput := toolResult
			if toolErr != nil {
				// json.Marshal escapes embedded quotes; Sprintf'd
				// {"error":"%s"} produced invalid JSON when the error
				// text contained a `"` (e.g. `file "x" not found`).
				errJSON, _ := json.Marshal(map[string]string{"error": toolErr.Error()})
				hookOutput = json.RawMessage(errJSON)
			}
			a.hooks.Fire(ctx, hooks.AfterToolCall, hooks.Event{
				ToolName:   tc.Name,
				ToolInput:  input,
				ToolOutput: hookOutput,
				SessionID:  a.SessionID(),
			})
		}

		result.ToolResults = append(result.ToolResults, ToolResult{
			ToolCallID: tc.ID,
			ToolName:   tc.Name,
			Output:     toolResult,
			Error:      toolErr,
		})

		a.appendToolResultMessage(tc.ID, tc.Name, toolResult, toolErr)

		// §4.1 mid-loop steering drain (Phase 1.5 #1): if the user
		// injected guidance between tool calls, append it to history
		// now so the next model step sees it. Two modes baked into
		// the SteeringQueue: one-at-a-time and drain-all.
		//
		// L15: yield for up to 30ms so a steering message in-flight
		// (e.g. gateway /steer arriving concurrently) lands before we
		// drain. Wait() blocks while the queue is empty; a very short
		// timeout means this is essentially a non-blocking check.
		a.mu.RLock()
		sq := a.steering
		a.mu.RUnlock()
		if sq != nil && sq.Pending() == 0 {
			yieldCtx, yieldCancel := context.WithTimeout(ctx, 30*time.Millisecond)
			_ = sq.Wait(yieldCtx)
			yieldCancel()
		}
		a.drainSteering()
	}

	a.verifyToolResults(ctx, result.ToolCalls, result.ToolResults)

	// Reflexion pass (paper #51 AlphaGRPO / Shinn 2023). Same shape
	// as the stream-path injection in stream.go — for each failed
	// tool, produce a structured note and append as a system message
	// before the next model turn. Budgeted to avoid drowning the
	// next prompt when many tools fail at once.
	if rf, budget := a.getReflector(); rf != nil && budget > 0 {
		notes := 0
		for i, tr := range result.ToolResults {
			if notes >= budget {
				break
			}
			errStr := ""
			if tr.Error != nil {
				errStr = tr.Error.Error()
			}
			outStr := string(tr.Output)
			if errStr == "" && !rf.IsFailure(tr.ToolName, outStr, "") {
				continue
			}
			callArgs := ""
			if i < len(result.ToolCalls) {
				callArgs = result.ToolCalls[i].Arguments
			}
			f := Failure{
				ToolName: tr.ToolName,
				Input:    callArgs,
				Output:   outStr,
				Error:    errStr,
			}
			refl := rf.Reflect(f)
			note := rf.FormatNote(tr.ToolName, refl)
			if note == "" {
				continue
			}
			a.appendMessage(providers.Message{
				Role:    "system",
				Content: note,
			})
			notes++
			a.emit("reflexion", map[string]any{
				"tool":       tr.ToolName,
				"mode":       refl.Mode,
				"confidence": refl.Confidence,
				"session_id": a.SessionID(),
			})
		}
	}

	// Loop detector: steer with a note, or end the turn when it repeats on.
	if v := a.handleLoops(result.ToolCalls, result.ToolResults); v != nil && v.Stop {
		a.appendMessage(providers.Message{Role: "assistant", Content: v.Note})
		result.Done = true
		result.Thought = v.Note
		result.LoopStop = v.Note
	}

	return result, nil
}

// checkToolApproval gates a tool call on the user's permission decision.
// Tools are considered risky if their name or arguments match common destructive
// patterns; everything else is auto-allowed.
func (a *Agent) checkToolApproval(toolName, args string) bool {
	return a.checkToolCallApproval(context.Background(), "", toolName, args)
}

// checkToolCallApproval is checkToolApproval for a specific provider tool
// call; ctx and callID reach a call-aware approval callback.
func (a *Agent) checkToolCallApproval(ctx context.Context, callID, toolName, args string) bool {
	// A read-only authority ceiling is enforced in executeTool. Do not ask
	// approval for a forbidden mutation, or prevent the native observations
	// explicitly admitted by planning mode when no approval UI is available.
	if a.PrivilegeMode() == security.ModeReader {
		return true
	}
	// The deploy-hours wall: report an active decision once per call. A block
	// is refused by the pre-execution scan (policyBlocks); a confirm goes to
	// the approval flow below through PolicyRequiresApproval.
	a.noteDeployHours(toolName, a.deployHoursVerdict(toolName, args))
	// A call the safety profile refuses outright is not worth a prompt; the
	// pre-execution scan refuses it with the profile's reason.
	if blocked, _ := a.policyBlocks(toolName, args); blocked {
		return true
	}
	risk := classifyToolRisk(toolName, args)
	// A tool's own declaration (plugin tools) can raise the risk, never
	// lower it below the built-in classification.
	if declared, ok := a.declaredToolRisk(toolName); ok && riskRank(declared) > riskRank(risk) {
		risk = declared
	}
	if risk == "low" {
		a.mu.RLock()
		requiresApproval := a.autoMode != nil && a.autoMode.IsSafe()
		a.mu.RUnlock()
		if !requiresApproval && !a.PolicyRequiresApproval(toolName, args, risk) {
			return true
		}
	}
	return a.approvalCheckFor(ctx, callID, toolName, args, risk)
}

func riskRank(risk string) int {
	switch risk {
	case "low":
		return 0
	case "high":
		return 2
	}
	return 1
}

// declaredToolRisk is the risk a registered tool declares for itself (plugin
// tools do), when it is one of low, medium or high.
func (a *Agent) declaredToolRisk(toolName string) (string, bool) {
	a.mu.RLock()
	reg := a.toolRegistry
	a.mu.RUnlock()
	risk, ok := reg.DeclaredRisk(toolName)
	switch risk {
	case "low", "medium", "high":
		return risk, ok
	}
	return "", false
}

// classifyToolRisk returns a coarse risk label for permission UX. Anything
// touching the shell, filesystem writes, or network mutations is at least medium.
func classifyToolRisk(toolName, args string) string {
	switch toolName {
	case "shell", "bash", "pty_shell":
		return "high"
	case "fs":
		if security.IsWriteLikeTool("fs", json.RawMessage(args)) {
			return "medium"
		}
		return "low"
	case "fs_write", "write_file", "edit_file", "fs_delete", "patch":
		return "medium"
	case "git":
		return "medium"
	case "web_fetch":
		return "low"
	case "browser_eval":
		return "high"
	case "browser_click", "browser_fill", "browser_select":
		return "medium"
	case "browser_open", "browser_screenshot", "browser_text",
		"browser_markdown", "browser_wait":
		return "low"
	case "browser_navigate":
		var a struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal([]byte(args), &a)
		if a.URL == "" {
			return "low"
		}
		s := strings.ToLower(a.URL)
		switch {
		case strings.HasPrefix(s, "javascript:"),
			strings.HasPrefix(s, "data:"),
			strings.HasPrefix(s, "vbscript:"),
			strings.HasPrefix(s, "chrome:"):
			return "high"
		case strings.HasPrefix(s, "file:"), strings.HasPrefix(s, "ftp:"):
			return "medium"
		default:
			return "low"
		}
	}
	if security.IsWriteLikeTool(toolName, json.RawMessage(args)) {
		return "medium"
	}
	return "low"
}

func (a *Agent) executeTool(ctx context.Context, name string, input json.RawMessage) (json.RawMessage, error) {
	if err := checkGoalBudget(ctx); err != nil {
		return nil, err
	}
	if a.toolRegistry == nil {
		return nil, fmt.Errorf("no tool registry configured")
	}
	if blocked, reason := a.policyBlocks(name, string(input)); blocked {
		return nil, fmt.Errorf("%w: %s", security.ErrWriteDenied, reason)
	}
	if security.IsWriteLikeTool(name, input) {
		if a.configuredReadonly.Load() {
			return nil, fmt.Errorf("%w: configured security.autonomy_level=readonly blocks tool %s", security.ErrWriteDenied, name)
		}
		if a.planReadonly.Load() {
			return nil, fmt.Errorf("%w: plan read-only mode blocks tool %s", security.ErrWriteDenied, name)
		}
	}

	// Privilege gate (master plan §4.3): in reader mode, write-like calls
	// are denied with a structured error the model can see and react to
	// (e.g. ask the user to flip mode).
	// With an escalation prompt wired, the user is asked to allow the call
	// (once, or by switching the chat to writer mode) instead.
	if g := a.privilege.Load(); g != nil {
		if ok, why := g.Allow(name, input); !ok && !a.escalateReader(name, input, why) {
			return nil, fmt.Errorf("%w: %s", security.ErrWriteDenied, why)
		}
	}
	// Hazards the user cleared for this exact call (escalation prompt or an
	// earlier grant) are passed to the tool's own defense-in-depth scan.
	if ids := a.takeApproved(name, string(input)); len(ids) > 0 {
		ctx = security.WithApprovedPatterns(ctx, ids)
	}

	t, err := a.toolRegistry.Get(name)
	if err != nil {
		return nil, fmt.Errorf("tool %q not found", name)
	}

	// Tools assembled before the session provider exists (pipeline_run)
	// run their model calls on this agent's provider and current model.
	ctx = pipeline.WithProvider(ctx, a.currentProvider(), a.Model())
	output, err := t.Execute(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("tool %q execution failed: %w", name, err)
	}

	return output, nil
}
