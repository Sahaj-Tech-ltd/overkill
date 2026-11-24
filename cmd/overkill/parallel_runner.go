package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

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
//  2. When the child reaches a terminal state the worktree is released:
//     plain release on success so the user can review/merge the branch,
//     force-remove + drop branch on failure (a half-finished tree isn't
//     useful). A failed spawn force-releases immediately.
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

// isolate is the subagent.WorkdirIsolator backed by git worktrees.
func (p *parallelRunner) isolate(c *subagent.Contract) (string, func(*subagent.FinalReport, error), error) {
	if p == nil || p.wt == nil {
		return "", nil, fmt.Errorf("parallel: worktree isolation unavailable")
	}
	if c == nil || c.ID == "" {
		return "", nil, fmt.Errorf("parallel: contract id required")
	}
	mt, err := p.wt.Acquire(c.ID, worktree.AcquireOptions{LockReason: "subagent " + c.ID})
	if err != nil {
		return "", nil, fmt.Errorf("parallel: acquire worktree: %w", err)
	}
	contractID := c.ID
	release := func(report *subagent.FinalReport, runErr error) {
		opts := worktree.ReleaseOptions{}
		if runErr != nil || report == nil || report.Status != "completed" {
			opts.Force = true
			opts.DeleteBranch = true
		}
		if rerr := p.wt.Release(contractID, opts); rerr != nil {
			log.Printf("parallel: release %s: %v", contractID, rerr)
		}
	}
	return mt.Path, release, nil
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
