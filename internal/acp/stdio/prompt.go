package stdio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
)

// turnState tracks the tool calls of one prompt so the permission flow and
// the event stream announce each call exactly once, in order.
type turnState struct {
	agent   *Agent
	session *sessionState
	ctx     context.Context

	mu        sync.Mutex
	announced map[string]bool     // tool call IDs already sent as tool_call
	byKey     map[string][]string // name+args -> IDs, for calls without provider IDs
	synthetic int
}

func callKey(name, args string) string { return name + "\x00" + args }

// idFor returns the ACP tool call ID of a provider call, minting one when the
// provider supplied none. register=false looks up a minted ID instead.
func (t *turnState) idFor(id, name, args string, register bool) string {
	if id != "" {
		return id
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	key := callKey(name, args)
	if !register {
		if ids := t.byKey[key]; len(ids) > 0 {
			return ids[len(ids)-1]
		}
	}
	t.synthetic++
	minted := fmt.Sprintf("overkill-call-%d", t.synthetic)
	t.byKey[key] = append(t.byKey[key], minted)
	return minted
}

// announce sends the tool_call for id once; later calls are no-ops.
func (t *turnState) announce(id, name, args, status string) bool {
	t.mu.Lock()
	if t.announced[id] {
		t.mu.Unlock()
		return false
	}
	t.announced[id] = true
	t.mu.Unlock()
	fields := describeToolCall(t.session.cwd, id, name, args)
	fields.Status = status
	t.agent.notify(t.session.id, SessionUpdate{SessionUpdate: "tool_call", ToolCall: &fields})
	return true
}

// approve is the turn's agent.ApprovalRequestFunc: it turns a tool approval
// into a session/request_permission request and blocks for the answer.
func (t *turnState) approve(req agent.ApprovalRequest) agent.Approval {
	ctx := req.Ctx
	if ctx == nil {
		ctx = t.ctx
	}
	t.session.mu.Lock()
	denied := t.session.denied[req.ToolName]
	t.session.mu.Unlock()
	if denied {
		return agent.Approval{}
	}
	id := t.idFor(req.ToolCallID, req.ToolName, req.Args, false)
	t.announce(id, req.ToolName, req.Args, "pending")
	fields := describeToolCall(t.session.cwd, id, req.ToolName, req.Args)
	fields.Status = "pending"
	params := RequestPermissionRequest{
		SessionID: t.session.id,
		ToolCall:  fields,
		Options: []PermissionOption{
			{OptionID: PermissionAllowOnce, Name: "Allow", Kind: PermissionAllowOnce},
			{OptionID: PermissionAllowAlways, Name: "Allow " + req.ToolName + " for this session", Kind: PermissionAllowAlways},
			{OptionID: PermissionRejectOnce, Name: "Reject", Kind: PermissionRejectOnce},
			{OptionID: PermissionRejectAlways, Name: "Reject " + req.ToolName + " for this session", Kind: PermissionRejectAlways},
		},
	}
	var resp RequestPermissionResponse
	// Either the turn or the call's context ends the wait.
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-t.ctx.Done():
			stop()
		case <-waitCtx.Done():
		}
	}()
	if err := t.agent.conn.Request(waitCtx, "session/request_permission", params, &resp); err != nil {
		t.agent.opts.Logf("acp stdio: permission request for %s: %v", req.ToolName, err)
		return agent.Approval{}
	}
	if resp.Outcome.Outcome != "selected" {
		return agent.Approval{}
	}
	var decision agent.Approval
	switch resp.Outcome.OptionID {
	case PermissionAllowOnce:
		decision = agent.Approval{Allow: true}
	case PermissionAllowAlways:
		decision = agent.Approval{Allow: true, Persist: true}
	case PermissionRejectAlways:
		t.session.mu.Lock()
		t.session.denied[req.ToolName] = true
		t.session.mu.Unlock()
	}
	if decision.Allow {
		t.agent.notify(t.session.id, SessionUpdate{SessionUpdate: "tool_call_update", ToolCall: &ToolCallFields{ToolCallID: id, Status: "in_progress"}})
	}
	return decision
}

// ask presents an agent question as a permission request whose options are
// the question's choices. Free-text questions cannot be asked over ACP.
func (t *turnState) ask(ctx context.Context, q agent.Question) agent.Answer {
	if len(q.Choices) == 0 {
		return agent.Answer{Index: -1, Cancel: true, Text: "This client cannot answer free-text questions; proceed with your best judgement and state your assumptions."}
	}
	if ctx == nil {
		ctx = t.ctx
	}
	t.mu.Lock()
	t.synthetic++
	id := fmt.Sprintf("overkill-question-%d", t.synthetic)
	t.mu.Unlock()
	fields := ToolCallFields{ToolCallID: id, Title: q.Prompt, Kind: "other", Status: "pending", RawInput: map[string]any{"question": q.Prompt, "choices": q.Choices}}
	t.agent.notify(t.session.id, SessionUpdate{SessionUpdate: "tool_call", ToolCall: &fields})
	params := RequestPermissionRequest{SessionID: t.session.id, ToolCall: fields}
	for i, choice := range q.Choices {
		params.Options = append(params.Options, PermissionOption{OptionID: fmt.Sprintf("choice-%d", i), Name: choice, Kind: PermissionAllowOnce})
	}
	params.Options = append(params.Options, PermissionOption{OptionID: "cancel", Name: "Dismiss", Kind: PermissionRejectOnce})
	waitCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-t.ctx.Done():
			stop()
		case <-waitCtx.Done():
		}
	}()
	var resp RequestPermissionResponse
	answer := agent.Answer{Index: -1, Cancel: true}
	if err := t.agent.conn.Request(waitCtx, "session/request_permission", params, &resp); err == nil && resp.Outcome.Outcome == "selected" {
		var index int
		if _, scanErr := fmt.Sscanf(resp.Outcome.OptionID, "choice-%d", &index); scanErr == nil && index >= 0 && index < len(q.Choices) {
			answer = agent.Answer{Text: q.Choices[index], Index: index}
		}
	}
	status, text := "completed", answer.Text
	if answer.Cancel {
		status, text = "failed", "dismissed"
	}
	t.agent.notify(t.session.id, SessionUpdate{SessionUpdate: "tool_call_update", ToolCall: &ToolCallFields{ToolCallID: id, Status: status, Content: []ToolCallContent{textContent(text)}}})
	return answer
}

func eventError(ev agent.StreamEvent) string {
	if ev.Metadata == nil {
		return ""
	}
	switch v := ev.Metadata["error"].(type) {
	case nil:
		return ""
	case error:
		return v.Error()
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

func toolCallOf(ev agent.StreamEvent) (id, name, args string) {
	name = ev.ToolName
	if ev.ToolCall != nil {
		id, args = ev.ToolCall.ID, ev.ToolCall.Arguments
		if name == "" {
			name = ev.ToolCall.Name
		}
	} else if ev.ToolInput != nil {
		data, _ := json.Marshal(ev.ToolInput)
		args = string(data)
	}
	return id, name, args
}

func (a *Agent) prompt(ctx context.Context, params json.RawMessage) (any, *RPCError, func()) {
	var p PromptRequest
	if err := decode(params, &p); err != nil {
		return nil, err, nil
	}
	s, rpcErr := a.knownSession(ctx, p.SessionID)
	if rpcErr != nil {
		return nil, rpcErr, nil
	}
	text, attachments, rpcErr := promptInput(p.Prompt)
	if rpcErr != nil {
		return nil, rpcErr, nil
	}
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return nil, &RPCError{Code: CodeInvalidRequest, Message: "a prompt is already running in this session; cancel it first"}, nil
	}
	s.cancel = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}()

	before, _ := a.backend.Settings(ctx, s.id)
	turn := &turnState{agent: a, session: s, ctx: turnCtx, announced: make(map[string]bool), byKey: make(map[string][]string)}
	started, err := a.backend.StartTurn(turnCtx, s.id, TurnInput{Text: text, Attachments: attachments}, TurnHooks{Approve: turn.approve, Ask: turn.ask})
	if err != nil {
		if errors.Is(err, ErrNoProvider) {
			return nil, &RPCError{Code: CodeInternalError, Message: err.Error(), Data: map[string]any{"reason": "no_provider_configured", "configPath": a.opts.ConfigPath}}, nil
		}
		if turnCtx.Err() != nil {
			return PromptResponse{StopReason: StopCancelled}, nil, nil
		}
		return nil, backendError(err), nil
	}

	var (
		terminal *agent.RunResult
		failure  error
		streamed bool
	)
	for ev := range started.Events {
		switch ev.Type {
		case agent.EventToken:
			if ev.Content != "" {
				streamed = true
				a.notify(s.id, SessionUpdate{SessionUpdate: "agent_message_chunk", Content: &ContentBlock{Type: "text", Text: ev.Content}})
			}
		case agent.EventReasoning:
			if ev.Content != "" {
				a.notify(s.id, SessionUpdate{SessionUpdate: "agent_thought_chunk", Content: &ContentBlock{Type: "text", Text: ev.Content}})
			}
		case agent.EventToolStart:
			id, name, args := toolCallOf(ev)
			id = turn.idFor(id, name, args, true)
			turn.announce(id, name, args, "in_progress")
		case agent.EventToolOutput:
			id, name, args := toolCallOf(ev)
			id = turn.idFor(id, name, args, false)
			turn.announce(id, name, args, "in_progress")
			update := &ToolCallFields{ToolCallID: id, Status: "completed"}
			output := ev.ToolOutput
			if output == "" && ev.Metadata != nil {
				if v, ok := ev.Metadata["output"].(string); ok {
					output = v
				}
			}
			if msg := eventError(ev); msg != "" {
				update.Status = "failed"
				update.Content = []ToolCallContent{textContent(msg)}
				update.RawOutput = map[string]any{"error": msg}
			} else {
				update.Content = append(toolDiff(s.cwd, name, parseToolArgs(args)), textContent(output))
				update.RawOutput = map[string]any{"output": output}
			}
			a.notify(s.id, SessionUpdate{SessionUpdate: "tool_call_update", ToolCall: update})
			if strings.HasPrefix(name, "plan_") || strings.HasPrefix(name, "task_") {
				a.sendPlan(ctx, s, false)
			}
		case agent.EventError:
			if failure == nil {
				failure = ev.Error
			}
		case agent.EventDone:
			terminal = ev.Result
		}
	}
	finishErr := started.Finish()
	if finishErr != nil {
		a.opts.Logf("acp stdio: session %s: persist: %v", s.id, finishErr)
	}

	// A slash command or a blocked prompt answers without streaming tokens.
	if terminal != nil && !streamed {
		reply := terminal.Response
		if reply == "" && terminal.Blocked {
			reply = terminal.BlockReason
		}
		if reply != "" {
			a.notify(s.id, SessionUpdate{SessionUpdate: "agent_message_chunk", Content: &ContentBlock{Type: "text", Text: reply}})
		}
	}
	a.sendPlan(ctx, s, false)
	if after, err := a.backend.Settings(ctx, s.id); err == nil && after.CurrentMode != before.CurrentMode && after.CurrentMode != "" {
		a.notify(s.id, SessionUpdate{SessionUpdate: "current_mode_update", CurrentModeID: after.CurrentMode})
		a.notify(s.id, SessionUpdate{SessionUpdate: "config_option_update", ConfigOptions: configOptions(after)})
	}

	switch {
	case turnCtx.Err() != nil:
		return PromptResponse{StopReason: StopCancelled}, nil, nil
	case failure != nil && (errors.Is(failure, context.Canceled)):
		return PromptResponse{StopReason: StopCancelled}, nil, nil
	case failure != nil && strings.Contains(failure.Error(), "exceeded max steps"):
		return PromptResponse{StopReason: StopMaxTurnRequests}, nil, nil
	case failure != nil:
		return nil, &RPCError{Code: CodeInternalError, Message: failure.Error()}, nil
	case terminal == nil:
		return nil, &RPCError{Code: CodeInternalError, Message: "agent turn ended without a result"}, nil
	case terminal.Blocked && terminal.BlockReason != "" && !streamed:
		return PromptResponse{StopReason: StopRefusal}, nil, nil
	}
	if finishErr != nil {
		return nil, &RPCError{Code: CodeInternalError, Message: "turn finished but the session was not saved: " + finishErr.Error()}, nil
	}
	return PromptResponse{StopReason: StopEndTurn}, nil, nil
}
