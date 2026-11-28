package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

type GitTool struct {
	workingDir string
	timeout    time.Duration
}

type GitInput struct {
	Action      string   `json:"action"`
	Staged      bool     `json:"staged"`
	Stat        bool     `json:"stat"`
	Count       int      `json:"count"`
	Paths       []string `json:"paths"`
	Message     string   `json:"message"`
	Ref         string   `json:"ref"`
	StashAction string   `json:"stash_action"`
	Base        string   `json:"base"`
}

func NewGitTool(workingDir string) *GitTool {
	return &GitTool{
		workingDir: workingDir,
		timeout:    30 * time.Second,
	}
}

func (g *GitTool) Name() string {
	return "git"
}

var gitToolSchema = json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["status","diff","log","add","commit","push","reset","stash"],"description":"Git operation to run in the workspace repository."},"staged":{"type":"boolean","description":"diff: show staged changes (--staged)."},"stat":{"type":"boolean","description":"diff: show a diffstat (--stat)."},"base":{"type":"string","description":"diff: compare the working tree (staged and unstaged) against this ref, e.g. HEAD; must not start with '-'."},"count":{"type":"integer","description":"log: number of commits to show (default 10)."},"paths":{"type":"array","items":{"type":"string"},"description":"add: paths to stage. diff: limit the diff to these paths."},"message":{"type":"string","description":"commit: commit message (required for commit)."},"ref":{"type":"string","description":"reset: ref to hard-reset to (default HEAD); must not start with '-'."},"stash_action":{"type":"string","enum":["push","pop","list"],"description":"stash: sub-action (default push)."}},"required":["action"]}`)

// Description implements the optional tool metadata interface.
func (g *GitTool) Description() string {
	return "Run common git operations in the workspace repository: status, diff, log, add, commit, push, reset --hard, and stash push/pop/list. Use for version-control steps; note reset is always --hard and discards uncommitted changes."
}

// Schema implements the optional tool metadata interface.
func (g *GitTool) Schema() json.RawMessage { return gitToolSchema }

func (g *GitTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in GitInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("git: %w", err)
	}

	switch in.Action {
	case "status":
		return g.runGit(ctx, "status", "--porcelain")
	case "diff":
		return g.diff(ctx, &in)
	case "log":
		return g.log(ctx, &in)
	case "add":
		return g.add(ctx, &in)
	case "commit":
		return g.commit(ctx, &in)
	case "push":
		return g.runGit(ctx, "push")
	case "reset":
		return g.reset(ctx, &in)
	case "stash":
		return g.stash(ctx, &in)
	default:
		return nil, fmt.Errorf("git: unknown action %q", in.Action)
	}
}

func (g *GitTool) runGit(ctx context.Context, args ...string) (json.RawMessage, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()

	shell := NewShellTool(func(s *ShellTool) {
		s.defaultWorkingDir = g.workingDir
		s.maxTimeout = g.timeout + 5*time.Second
	})

	gitArgs := append([]string{"git"}, args...)
	quoted := make([]string, len(gitArgs))
	for i, a := range gitArgs {
		quoted[i] = shellQuote(a)
	}
	input, _ := json.Marshal(ShellInput{
		Command:        strings.Join(quoted, " "),
		TimeoutSeconds: int(g.timeout.Seconds()) + 5,
		WorkingDir:     g.workingDir,
	})

	out, err := shell.Execute(cmdCtx, input)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}

	var shellOut ShellOutput
	if err := json.Unmarshal(out, &shellOut); err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}

	result := ToolResult{
		Output:  shellOut.Stdout,
		Success: shellOut.ExitCode == 0,
	}
	if !result.Success {
		result.Error = fmt.Sprintf("exit code %d", shellOut.ExitCode)
	}

	raw, _ := json.Marshal(result)
	return raw, nil
}

func (g *GitTool) diff(ctx context.Context, in *GitInput) (json.RawMessage, error) {
	args, err := gitDiffArgs(in.Base, in.Staged, in.Stat, in.Paths)
	if err != nil {
		return nil, err
	}
	return g.runGit(ctx, args...)
}

func (g *GitTool) log(ctx context.Context, in *GitInput) (json.RawMessage, error) {
	count := 10
	if in.Count > 0 {
		count = in.Count
	}
	args := []string{"log", "--oneline", fmt.Sprintf("-n%d", count)}
	return g.runGit(ctx, args...)
}

func (g *GitTool) add(ctx context.Context, in *GitInput) (json.RawMessage, error) {
	// `--` separator so caller-supplied paths can't be interpreted as
	// flags. Without it, an LLM that passed Paths: ["--git-dir=/etc"]
	// would mutate the wrong repo, and Paths: ["-p"] would flip git
	// add into interactive mode and hang.
	args := []string{"add", "--"}
	args = append(args, in.Paths...)
	return g.runGit(ctx, args...)
}

func (g *GitTool) commit(ctx context.Context, in *GitInput) (json.RawMessage, error) {
	if in.Message == "" {
		return nil, fmt.Errorf("git commit: message is required")
	}
	args := []string{"commit", "-m", in.Message}
	return g.runGit(ctx, args...)
}

func (g *GitTool) reset(ctx context.Context, in *GitInput) (json.RawMessage, error) {
	// Reject Ref values that start with `-` so caller-supplied input
	// can't toggle reset modes (e.g. Ref="--mixed" would silently
	// change semantics, or Ref="--git-dir=/etc" would point at the
	// wrong repo). Pinning the mode ourselves AND validating Ref
	// covers both shapes.
	if strings.HasPrefix(in.Ref, "-") {
		return nil, fmt.Errorf("git reset: ref must not start with -: %q", in.Ref)
	}
	args := []string{"reset", "--hard"}
	if in.Ref != "" {
		args = append(args, in.Ref)
	}
	return g.runGit(ctx, args...)
}

func (g *GitTool) stash(ctx context.Context, in *GitInput) (json.RawMessage, error) {
	switch in.StashAction {
	case "push", "":
		return g.runGit(ctx, "stash", "push")
	case "pop":
		return g.runGit(ctx, "stash", "pop")
	case "list":
		return g.runGit(ctx, "stash", "list")
	default:
		return nil, fmt.Errorf("git stash: unknown stash action %q", in.StashAction)
	}
}
