package childruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// ContractOptions tunes contract-driven children. Zero values pick the
// documented defaults (see orchestration.contracts in docs/orchestration.md).
type ContractOptions struct {
	// TurnMaxSteps bounds the agent's tool loop inside one turn.
	TurnMaxSteps int
	// DefaultSteps is the contract step (turn) budget applied when the
	// contract sets none, so a child can never loop forever.
	DefaultSteps int
	// FileState, when set, records the child's reads and writes under the
	// contract ID for conflict detection.
	FileState *subagent.FileStateTracker
	// Acceptance runs acceptance commands while checking expected outputs.
	// Defaults to subagent.DefaultAcceptanceRunner.
	Acceptance subagent.AcceptanceRunner
	// MaxTokens is the output-token limit per model call (0: model default).
	MaxTokens int
}

// Defaults for ContractOptions when a field is zero.
const (
	DefaultContractTurnMaxSteps = 25
	DefaultContractSteps        = 20
)

// BuildContractDriver builds a fresh, scope-enforced child agent for contract
// c working in workdir, and adapts it to subagent.StepDriver so a
// subagent.AutonomousRunner can drive it. Every write-like fs/patch call goes
// through subagent.EnforcedTool: writes outside c.Scope (or inside
// c.OutOfScope) are denied and end the run as "violated". workdir must be the
// factory workspace or a directory inside it (an isolated worktree lives
// there); empty means the workspace.
func (f Factory) BuildContractDriver(c *subagent.Contract, workdir string, opts ContractOptions) (subagent.StepDriver, error) {
	if c == nil {
		return nil, fmt.Errorf("child runtime: contract is required")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if f.Workspace == "" {
		return nil, fmt.Errorf("child runtime: workspace is required")
	}
	if f.Resolve == nil {
		return nil, fmt.Errorf("child runtime: provider resolver is not configured")
	}
	if f.ReadOnly || f.AuditReadOnly {
		return nil, fmt.Errorf("child runtime: contract children write files, but this runtime is read-only (security.autonomy_level = readonly)")
	}
	workspace, err := contractDir(f.Workspace)
	if err != nil {
		return nil, fmt.Errorf("child runtime: workspace: %w", err)
	}
	if workdir == "" {
		workdir = workspace
	}
	workdir, err = contractDir(workdir)
	if err != nil {
		return nil, fmt.Errorf("child runtime: workdir: %w", err)
	}
	if rel, err := filepath.Rel(workspace, workdir); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("child runtime: contract workdir %q is outside the session workspace", workdir)
	}
	if c.Budget.Steps == 0 {
		steps := opts.DefaultSteps
		if steps <= 0 {
			steps = DefaultContractSteps
		}
		c.Budget.Steps = steps
	}
	turnSteps := opts.TurnMaxSteps
	if turnSteps <= 0 {
		turnSteps = DefaultContractTurnMaxSteps
	}
	provider, model, err := f.Resolve("", "")
	if err != nil {
		return nil, err
	}
	if provider == nil || model == "" {
		return nil, fmt.Errorf("child runtime: provider and model must be configured")
	}
	for _, candidate := range provider.Models() {
		if candidate.ID == model && !candidate.SupportsTools {
			return nil, fmt.Errorf("%w: model %q does not support tools", subagent.ErrUnsupportedCapability, model)
		}
	}
	limits := providers.TokenLimitsFor(provider.Models(), opts.MaxTokens)
	contextWindow, outputTokens, err := limits(model)
	if err != nil {
		return nil, fmt.Errorf("child runtime: token limits: %w", err)
	}

	violations := make(chan subagent.ContractViolation, 16)
	registry := tools.NewRegistry()
	for _, inner := range []tools.Tool{tools.NewFSTool(workdir), tools.NewPatchTool(workdir)} {
		enforced := subagent.NewEnforcedTool(inner, c, nil, violations).WithRoot(workdir)
		wrapped := &contractTool{inner: inner, enforced: enforced, workdir: workdir, fileState: opts.FileState, taskID: c.ID}
		if err := registry.Register(wrapped); err != nil {
			return nil, err
		}
	}
	prompt := personality.WithPromptStyle("You are an autonomous sub-agent working under a frozen contract. Use only the fs and patch tools provided; paths are relative to your working directory. You cannot run commands: the contract's acceptance checks are run for you after each turn. Writes outside the contract scope are denied and end the run.", f.Personality.Level, f.Personality.Language)
	child := agent.New(agent.Config{ContextWindow: contextWindow, TokenLimits: limits, Tokenizer: tokenizer.NewEstimator(), Provider: provider, Tools: registry, Model: model, MaxTokens: outputTokens, MaxSteps: turnSteps, SessionID: "contract-" + c.ID, DisableAtMentions: true, SystemPrompt: prompt})
	child.SetSkillRegistry(f.Skills)
	acceptance := opts.Acceptance
	if acceptance == nil {
		acceptance = subagent.DefaultAcceptanceRunner
	}
	return &contractDriver{ContractDriver: agent.NewContractDriver(child, c, workdir), agent: child, contract: c, workdir: workdir, acceptance: acceptance, violations: violations}, nil
}

func contractDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", resolved)
	}
	return filepath.Clean(resolved), nil
}

// contractTool is EnforcedTool with the inner tool's model-facing metadata
// and file-state recording.
type contractTool struct {
	inner     tools.Tool
	enforced  *subagent.EnforcedTool
	workdir   string
	fileState *subagent.FileStateTracker
	taskID    string
}

func (t *contractTool) Name() string { return t.inner.Name() }
func (t *contractTool) Description() string {
	if d, ok := t.inner.(interface{ Description() string }); ok {
		return d.Description()
	}
	return toolDefinition(t.inner.Name()).Description
}
func (t *contractTool) Schema() json.RawMessage {
	if s, ok := t.inner.(interface{ Schema() json.RawMessage }); ok {
		return s.Schema()
	}
	return toolDefinition(t.inner.Name()).Parameters
}

func (t *contractTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	out, err := t.enforced.Execute(ctx, input)
	if err != nil || t.fileState == nil {
		return out, err
	}
	var args struct{ Action, Path string }
	_ = json.Unmarshal(input, &args)
	if args.Path == "" {
		return out, err
	}
	path := args.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(t.workdir, path)
	}
	switch {
	case t.inner.Name() == "patch" || args.Action == "write" || args.Action == "edit":
		t.fileState.RecordWrite(t.taskID, path)
	case args.Action == "read":
		t.fileState.RecordRead(t.taskID, path)
	}
	return out, err
}

// contractDriver extends agent.ContractDriver with what the autonomous runner
// needs from a real child: scope denials end the run as violations, and
// non-file expected outputs are verified by running their acceptance checks.
type contractDriver struct {
	*agent.ContractDriver
	agent      *agent.Agent
	contract   *subagent.Contract
	workdir    string
	acceptance subagent.AcceptanceRunner
	violations chan subagent.ContractViolation
	closeOnce  sync.Once
}

func (d *contractDriver) Step(ctx context.Context) subagent.StepResult {
	res := d.ContractDriver.Step(ctx)
	select {
	case v := <-d.violations:
		if res.Err == nil {
			res.Err = v
		}
	default:
	}
	return res
}

// Close shuts the child agent down; the manager calls it when the contract
// reaches a terminal state.
func (d *contractDriver) Close() {
	d.closeOnce.Do(func() { d.agent.Shutdown() })
}

// CheckOutput marks file outputs that exist, and non-file outputs whose
// acceptance check passes: the check named like the output's spec, or, when
// none is named so, every acceptance check.
func (d *contractDriver) CheckOutput(ctx context.Context, outputs []subagent.Output) []string {
	done := d.ContractDriver.CheckOutput(ctx, outputs)
	pending := false
	for _, o := range outputs {
		if o.Kind != subagent.OutFile {
			pending = true
			break
		}
	}
	if !pending || len(d.contract.Acceptance) == 0 {
		return done
	}
	results := map[string]bool{}
	run := func(check subagent.AcceptanceCheck) bool {
		if passed, ok := results[check.Name]; ok {
			return passed
		}
		timeout := time.Duration(check.TimeoutSeconds) * time.Second
		exit, stdout, _, err := d.acceptance(ctx, check.Cmd, timeout, d.workdir)
		passed := err == nil && exit == check.ExpectExit && (check.ExpectStdoutContains == "" || strings.Contains(stdout, check.ExpectStdoutContains))
		results[check.Name] = passed
		return passed
	}
	for _, o := range outputs {
		if o.Kind == subagent.OutFile {
			continue
		}
		named := false
		passed := true
		for _, check := range d.contract.Acceptance {
			if check.Name == o.Spec {
				named = true
				passed = run(check)
				break
			}
		}
		if !named {
			for _, check := range d.contract.Acceptance {
				if !run(check) {
					passed = false
					break
				}
			}
		}
		if passed {
			done = append(done, o.Spec)
		}
	}
	return done
}
