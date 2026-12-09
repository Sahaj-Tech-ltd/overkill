package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
)

// parallelRunner pairs the worktree manager with the subagent
// manager so each contract that asks for isolation runs inside its own
// git worktree (§8.5). The pairing lives in cmd/overkill — neither
// internal/worktree nor internal/subagent imports the other, keeping the
// dependency graph clean.
//
// Lifecycle (driven by subagent.Manager.SpawnFromFactory through the
// WorkdirIsolator installed by newParallelRunner):
//
//  1. A contract with Isolation "worktree" acquires a worktree keyed by
//     contract.ID; its path becomes the child's workdir.
//  2. When the child reaches a terminal state its work is committed on the
//     branch and the worktree removed: the branch is kept for review (or
//     merged back with Contract.MergeBack), a failed child's worktree and
//     branch are deleted unless Contract.KeepOnFailure. A failed spawn
//     cleans up immediately.
//
// If no worktree.Manager is available (not a git repo), no isolator is
// installed and isolation requests fail loudly instead of silently
// sharing the parent's tree.
type parallelRunner struct {
	wt       *worktree.Manager
	sub      *subagent.Manager
	fallback string // workdir to use when wt is nil
}

// newParallelRunner builds the runner and, when a worktree manager is
// available, installs it as sub's WorkdirIsolator.
func newParallelRunner(wt *worktree.Manager, sub *subagent.Manager, fallbackWorkdir string) *parallelRunner {
	p := &parallelRunner{wt: wt, sub: sub, fallback: fallbackWorkdir}
	if wt != nil && sub != nil {
		sub.SetWorkdirIsolator(p.isolate)
	}
	return p
}

// isolate is the subagent.WorkdirIsolator backed by git worktrees. Each
// child gets its own worktree on its own overkill/delegate/... branch. When
// it stops, its work is committed on that branch and the outcome (branch,
// diff summary, merge result) is attached to the FinalReport:
//   - completed + MergeBack: merged into the current branch if clean,
//     otherwise the branch is left and the report says why;
//   - completed: the branch is kept for review;
//   - failed: worktree and branch are deleted unless KeepOnFailure.
func (p *parallelRunner) isolate(c *subagent.Contract) (string, func(*subagent.FinalReport, error), error) {
	if p == nil || p.wt == nil {
		return "", nil, fmt.Errorf("parallel: worktree isolation unavailable")
	}
	if c == nil || c.ID == "" {
		return "", nil, fmt.Errorf("parallel: contract id required")
	}
	iso, err := p.wt.Isolate(c.ID)
	if err != nil {
		return "", nil, fmt.Errorf("parallel: isolate: %w", err)
	}
	contractID, goal, merge, keep := c.ID, c.Goal, c.MergeBack, c.KeepOnFailure
	release := func(report *subagent.FinalReport, runErr error) {
		failed := runErr != nil || report == nil || report.Status != "completed"
		out, ferr := iso.Finish(context.Background(), worktree.FinishOptions{
			Message: commitMessage(contractID, goal),
			Failed:  failed,
			Merge:   merge,
			Keep:    keep,
		})
		if ferr != nil {
			log.Printf("parallel: finish %s: %v", contractID, ferr)
		}
		if report != nil && out != nil {
			report.Isolation = isolationReport(out, ferr)
		}
	}
	return iso.Tree.Path, release, nil
}

func commitMessage(id, goal string) string {
	goal = strings.TrimSpace(goal)
	if i := strings.IndexByte(goal, '\n'); i >= 0 {
		goal = goal[:i]
	}
	if len(goal) > 72 {
		goal = goal[:72]
	}
	if goal == "" {
		return "overkill: delegated task " + id
	}
	return "overkill: " + goal + "\n\nDelegated task " + id
}

// isolationReport converts a worktree outcome to the subagent report shape.
func isolationReport(out *worktree.Outcome, err error) *subagent.IsolationReport {
	r := &subagent.IsolationReport{Branch: out.Branch, Base: out.Base, Head: out.Head, Worktree: out.Worktree, DiffStat: out.DiffStat, Merged: out.Merged, Conflict: out.Conflict, BranchKept: out.BranchKept, Discarded: out.Discarded, Note: out.Note}
	for _, f := range out.Files {
		r.Files = append(r.Files, fmt.Sprintf("%s %s (+%d -%d)", f.Status, f.Path, f.Added, f.Deleted))
	}
	if err != nil {
		r.Note = strings.TrimPrefix(r.Note+"; error: "+err.Error(), "; ")
	}
	return r
}

// SpawnInWorktree spawns the contract in its own worktree when one is
// available, otherwise in the fallback workdir. Returns the contract ID.
func (p *parallelRunner) SpawnInWorktree(ctx context.Context, c *subagent.Contract) (string, error) {
	if p == nil || p.sub == nil {
		return "", fmt.Errorf("parallel: subagent manager required")
	}
	if c == nil {
		return "", fmt.Errorf("parallel: contract required")
	}
	if p.wt != nil && c.Isolation == "" {
		cp := *c
		cp.Isolation = subagent.IsolationWorktree
		c = &cp
	}
	return p.sub.SpawnFromFactory(ctx, c, p.fallback)
}

// resolveWorktreeManager builds a worktree.Manager rooted at the
// agent's cwd. Returns nil when not running inside a git repo (the
// parallel-worktree feature gracefully no-ops in non-git
// directories).
func resolveWorktreeManager(cwd string) *worktree.Manager {
	if cwd == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(cwd, ".git")); err != nil {
		return nil
	}
	return worktree.NewManager(cwd, "")
}
