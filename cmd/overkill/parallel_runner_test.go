package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
)

type doneDriver struct{}

func (d *doneDriver) Step(context.Context) subagent.StepResult {
	return subagent.StepResult{Done: true, Output: "done"}
}
func (d *doneDriver) Budget() subagent.BudgetSnapshot {
	return subagent.BudgetSnapshot{MaxTokens: 100000}
}
func (d *doneDriver) Compact(context.Context) (subagent.BudgetSnapshot, error) {
	return d.Budget(), nil
}
func (d *doneDriver) CheckOutput(_ context.Context, outs []subagent.Output) []string {
	specs := make([]string, 0, len(outs))
	for _, o := range outs {
		specs = append(specs, o.Spec)
	}
	return specs
}

func gitInit(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestParallelRunnerRunsIsolatedContractInWorktree(t *testing.T) {
	repo := gitInit(t)
	wt := resolveWorktreeManager(repo)
	if wt == nil {
		t.Fatal("expected worktree manager for git repo")
	}
	if resolveWorktreeManager(t.TempDir()) != nil {
		t.Fatal("non-git dir must not get a worktree manager")
	}
	sub := subagent.NewManager(subagent.Config{MaxChildren: 2})
	sub.SetDriverFactory(func(*subagent.Contract) (subagent.StepDriver, error) { return &doneDriver{}, nil })
	runner := newParallelRunner(wt, sub, repo)

	c := &subagent.Contract{
		ID:              "iso-task",
		Goal:            "demo",
		ExpectedOutputs: []subagent.Output{{Kind: subagent.OutBehavior, Spec: "ok"}},
		Acceptance:      []subagent.AcceptanceCheck{{Name: "ok", Cmd: "git rev-parse --is-inside-work-tree", ExpectExit: 0}},
	}
	id, err := runner.SpawnInWorktree(context.Background(), c)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	report, err := sub.AutonomousWait(context.Background(), id)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if report == nil || report.Status != "completed" {
		t.Fatalf("report: %+v", report)
	}
	path := filepath.Join(repo, ".overkill-worktrees")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && wt.Get(c.ID) != nil {
		time.Sleep(20 * time.Millisecond)
	}
	if wt.Get(c.ID) != nil {
		t.Fatalf("worktree for %s not released (root %s)", c.ID, path)
	}
	if _, err := os.Stat(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
