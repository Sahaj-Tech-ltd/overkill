package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
)

// delegateCmd wires the CLI entry point for sub-agent delegation.
//
//	overkill delegate --agent explore "find the auth code"
//	overkill delegate --agent plan "add rate limiting"
//	overkill delegate --agent verify "check for SQL injection"
//	overkill delegate --agent coder --isolate --merge "add the retry flag"
//
// Built-in agents (explore, plan, verify) are registered on boot;
// user-defined agents from ~/.overkill/agents/*.md are picked up
// by the hotreload bus.
var delegateCmd = &cobra.Command{
	Use:   "delegate [query]",
	Short: "Delegate a task to a named sub-agent",
	Long: `Send a task to a named sub-agent (explore, plan, verify, or
user-defined agents from ~/.overkill/agents/).

With --isolate the sub-agent runs in its own git worktree on its own
overkill/delegate/... branch, so its writes never touch your checkout.
When it finishes its changes are committed on that branch and the branch
and a diff summary are printed. --merge merges the branch into your current
branch if the sub-agent succeeded and the merge is clean; otherwise the
branch is left for you and the output says why. A failed sub-agent's
worktree and branch are deleted unless --keep. Defaults come from the
[delegate] section of config.toml (isolate, merge, keep).

Examples:
  overkill delegate --agent explore "find where auth tokens are validated"
  overkill delegate --agent plan "add rate limiting to the API"
  overkill delegate --agent verify "check recent changes for SQL injection"
  overkill delegate --agent coder --isolate --merge "add a --dry-run flag"`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		agentName, _ := cmd.Flags().GetString("agent")
		workDir, _ := cmd.Flags().GetString("workdir")
		timeoutSec, _ := cmd.Flags().GetInt("timeout")

		if agentName == "" {
			return fmt.Errorf("--agent is required (explore, plan, verify, or a custom agent name)")
		}
		defaults := config.Default().Delegate
		if loaded, err := config.Load(""); err == nil && loaded != nil {
			defaults = loaded.Delegate
		}
		isolate, merge, keep := defaults.Isolate, defaults.Merge, defaults.Keep
		if cmd.Flags().Changed("isolate") {
			isolate, _ = cmd.Flags().GetBool("isolate")
		}
		if cmd.Flags().Changed("merge") {
			merge, _ = cmd.Flags().GetBool("merge")
		}
		if cmd.Flags().Changed("keep") {
			keep, _ = cmd.Flags().GetBool("keep")
		}
		if (cmd.Flags().Changed("merge") && merge || cmd.Flags().Changed("keep") && keep) && !isolate {
			return fmt.Errorf("--merge and --keep need --isolate (or isolate = true under [delegate])")
		}

		if workDir == "" {
			workDir, _ = os.Getwd()
		}
		if timeoutSec <= 0 {
			timeoutSec = 300 // 5 min default
		}

		// Register built-in agents. Pass nil resolver for CLI mode
		// (router is not wired into delegate command directly).
		run := delegateRun{
			Agent:   agentName,
			Query:   args[0],
			WorkDir: workDir,
			Timeout: time.Duration(timeoutSec) * time.Second,
			Agents:  subagent.BuiltinAgents(nil),
			Isolate: isolate,
			Merge:   merge,
			Keep:    keep,
		}
		result, outcome, err := runDelegate(cmd.Context(), run)
		printDelegateResult(cmd.OutOrStdout(), result, outcome)
		if err != nil {
			return fmt.Errorf("delegate: %w", err)
		}
		return nil
	},
}

// delegateRun is one `overkill delegate` invocation.
type delegateRun struct {
	Agent   string
	Query   string
	WorkDir string
	Timeout time.Duration
	Agents  []subagent.AgentDef
	// Isolate runs the agent in its own worktree; Merge and Keep apply then.
	Isolate bool
	Merge   bool
	Keep    bool
}

// runDelegate resolves the agent and runs it, in place or in an isolated
// worktree. With isolation the outcome reports the branch and what happened
// to it, even when the agent itself failed.
func runDelegate(ctx context.Context, run delegateRun) (*subagent.Result, *worktree.Outcome, error) {
	newDelegator := func(dir string) *subagent.ExternalDelegator {
		d := subagent.NewExternalDelegator(dir, run.Timeout, nil)
		for _, def := range run.Agents {
			d.Register(def)
		}
		return d
	}
	agents := newDelegator(run.WorkDir).ListAgents()
	found := false
	available := make([]string, 0, len(agents))
	for _, a := range agents {
		available = append(available, a.Name)
		if a.Name == run.Agent {
			found = true
		}
	}
	if !found {
		return nil, nil, fmt.Errorf("agent %q not found — available: %v", run.Agent, available)
	}
	if !run.Isolate {
		result, err := newDelegator(run.WorkDir).Delegate(ctx, run.Agent, run.Query)
		return result, nil, err
	}

	root, err := worktree.RepoRoot(run.WorkDir)
	if err != nil {
		return nil, nil, fmt.Errorf("--isolate needs a git repository: %w", err)
	}
	sub := subdirWithin(root, run.WorkDir)
	iso, err := worktree.NewManager(root, "").Isolate(delegateTaskID(run.Agent))
	if err != nil {
		return nil, nil, fmt.Errorf("isolate: %w", err)
	}
	dir := filepath.Join(iso.Tree.Path, sub)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		dir = iso.Tree.Path
	}
	result, runErr := newDelegator(dir).Delegate(ctx, run.Agent, run.Query)
	failed := runErr != nil || result == nil || result.Status != "completed"
	outcome, finishErr := iso.Finish(context.Background(), worktree.FinishOptions{
		Message: delegateCommitMessage(run.Agent, run.Query),
		Failed:  failed,
		Merge:   run.Merge,
		Keep:    run.Keep,
	})
	return result, outcome, errors.Join(runErr, finishErr)
}

// subdirWithin maps workDir to the same relative folder inside a worktree.
func subdirWithin(root, workDir string) string {
	canon := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		return p
	}
	rel, err := filepath.Rel(canon(root), canon(workDir))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return rel
}

// delegateTaskID is short on purpose: it becomes part of the worktree path,
// and Windows checkouts fail once paths pass MAX_PATH.
func delegateTaskID(agent string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	if len(agent) > 20 {
		agent = agent[:20]
	}
	return agent + "-" + hex.EncodeToString(b[:])
}

func delegateCommitMessage(agent, query string) string {
	line := strings.TrimSpace(query)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if len(line) > 60 {
		line = line[:60]
	}
	return "overkill delegate (" + agent + "): " + line
}

func printDelegateResult(w io.Writer, result *subagent.Result, outcome *worktree.Outcome) {
	if result != nil {
		fmt.Fprintf(w, "Status: %s\n", result.Status)
		if result.Summary != "" {
			fmt.Fprintf(w, "\n%s\n", result.Summary)
		}
		if result.Error != "" {
			fmt.Fprintf(w, "\nError: %s\n", result.Error)
		}
	}
	if outcome == nil {
		return
	}
	fmt.Fprintf(w, "\nIsolation:\n  branch:   %s", outcome.Branch)
	if !outcome.BranchKept {
		fmt.Fprint(w, " (deleted)")
	}
	fmt.Fprintln(w)
	if outcome.Worktree != "" {
		fmt.Fprintf(w, "  worktree: %s\n", outcome.Worktree)
	}
	if len(outcome.Files) > 0 {
		fmt.Fprintf(w, "  changes:  %d file(s)\n", len(outcome.Files))
		for _, f := range outcome.Files {
			fmt.Fprintf(w, "    %s %s (+%d -%d)\n", f.Status, f.Path, f.Added, f.Deleted)
		}
	}
	switch {
	case outcome.Merged:
		fmt.Fprintln(w, "  merged:   yes")
	case outcome.Conflict:
		fmt.Fprintln(w, "  merged:   no (conflict)")
	}
	if outcome.Note != "" {
		fmt.Fprintf(w, "  note:     %s\n", outcome.Note)
	}
}

func init() {
	delegateCmd.Flags().StringP("agent", "a", "", "Sub-agent name (explore, plan, verify, or custom)")
	delegateCmd.Flags().StringP("workdir", "w", "", "Working directory (default: current dir)")
	delegateCmd.Flags().IntP("timeout", "t", 0, "Timeout in seconds (default: 300)")
	delegateCmd.Flags().Bool("isolate", false, "Run the sub-agent in its own git worktree and branch")
	delegateCmd.Flags().Bool("merge", false, "With --isolate: merge the branch back if the sub-agent succeeded and it merges cleanly")
	delegateCmd.Flags().Bool("keep", false, "With --isolate: keep a failed sub-agent's worktree and branch")

	rootCmd.AddCommand(delegateCmd)
}
