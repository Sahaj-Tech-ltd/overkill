package orchestration

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".overkill-worktrees/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "init")
	return dir
}

func branches(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "branch", "--list").CombinedOutput()
	if err != nil {
		t.Fatalf("git branch: %v %s", err, out)
	}
	return string(out)
}

type workerFunc func(ctx context.Context) (*subagent.Result, error)

func (f workerFunc) Run(ctx context.Context) (*subagent.Result, error) { return f(ctx) }

func waitRace(t *testing.T, s *Service, id string) RaceSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := s.WaitRace(ctx, id)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	return out.(RaceSnapshot)
}

func TestRaceRunsBranchesInSeparateWorktreesAndKeepsWinner(t *testing.T) {
	repo := gitRepo(t)
	var started atomic.Int32
	var workdirs = make(chan string, 4)
	keepLosers := false
	s := New(Options{
		SessionID: "s1", Workspace: repo, Manager: subagent.NewManager(subagent.Config{}),
		Worktrees: worktree.NewManager(repo, ""),
		Config:    config.OrchestrationConfig{LATS: config.LATSConfig{KeepLosers: keepLosers, CancelLosersOnWin: new(bool)}},
		BranchWorker: func(workdir string, cfg subagent.RealWorkerConfig) (subagent.WorkerRunner, error) {
			if cfg.MaxSteps != 30 || cfg.Timeout != 10*time.Minute || len(cfg.Tools) != 2 {
				t.Errorf("unexpected worker config %+v", cfg)
			}
			workdirs <- workdir
			return workerFunc(func(ctx context.Context) (*subagent.Result, error) {
				started.Add(1)
				// Both branches must be running at once: real parallelism.
				deadline := time.Now().Add(20 * time.Second)
				for started.Load() < 2 && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if started.Load() < 2 {
					return nil, errors.New("branches did not run in parallel")
				}
				if strings.Contains(cfg.Goal, defaultApproaches[1]) {
					return &subagent.Result{Status: "error", Summary: "gave up"}, errors.New("branch failed")
				}
				path := filepath.Join(workdir, "answer.txt")
				if err := os.WriteFile(path, []byte("42\n"), 0o644); err != nil {
					return nil, err
				}
				if cfg.OnTool != nil {
					cfg.OnTool(subagent.ToolEntry{Tool: "fs", Path: path, Success: true})
				}
				return &subagent.Result{Status: "completed", Summary: "wrote answer", FilesWritten: []string{path}}, nil
			}), nil
		},
	})
	defer s.Close()
	id, err := s.StartRace(tools.LATSRaceRequest{Task: "write the answer"})
	if err != nil {
		t.Fatal(err)
	}
	snap := waitRace(t, s, id)
	if snap.Status != RaceFinished || snap.Winner != "b1" {
		t.Fatalf("race = %+v", snap)
	}
	close(workdirs)
	seen := map[string]bool{}
	for w := range workdirs {
		if w == repo || seen[w] {
			t.Fatalf("branch workdir %q is not a separate worktree", w)
		}
		seen[w] = true
	}
	if len(seen) != 2 {
		t.Fatalf("expected 2 worktrees, got %v", seen)
	}
	win, lose := snap.Branches[0], snap.Branches[1]
	if !win.Winner || win.Status != BranchCompleted || !win.Kept || win.GitBranch == "" || win.ToolCalls != 1 {
		t.Fatalf("winner state %+v", win)
	}
	if lose.Winner || lose.Status != BranchFailed || lose.Kept {
		t.Fatalf("loser state %+v", lose)
	}
	list := branches(t, repo)
	if !strings.Contains(list, win.GitBranch) {
		t.Fatalf("winner branch %s missing from %s", win.GitBranch, list)
	}
	if lose.GitBranch != "" && strings.Contains(list, lose.GitBranch) {
		t.Fatalf("loser branch %s should be deleted: %s", lose.GitBranch, list)
	}
	out, err := exec.Command("git", "-C", repo, "show", win.GitBranch+":answer.txt").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "42" {
		t.Fatalf("winner commit missing answer.txt: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(repo, "answer.txt")); !os.IsNotExist(err) {
		t.Fatalf("main checkout must be untouched without merge_winner")
	}
}

func TestRaceCancelsLosersWhenOneWins(t *testing.T) {
	repo := gitRepo(t)
	s := New(Options{
		SessionID: "s1", Workspace: repo, Manager: subagent.NewManager(subagent.Config{}),
		Worktrees: worktree.NewManager(repo, ""),
		BranchWorker: func(workdir string, cfg subagent.RealWorkerConfig) (subagent.WorkerRunner, error) {
			fast := strings.Contains(cfg.Goal, defaultApproaches[0])
			return workerFunc(func(ctx context.Context) (*subagent.Result, error) {
				if fast {
					_ = os.WriteFile(filepath.Join(workdir, "fast.txt"), []byte("x"), 0o644)
					return &subagent.Result{Status: "completed", Summary: "done fast"}, nil
				}
				<-ctx.Done()
				return &subagent.Result{Status: "interrupted"}, ctx.Err()
			}), nil
		},
	})
	defer s.Close()
	id, err := s.StartRace(tools.LATSRaceRequest{Task: "race", Branches: 2})
	if err != nil {
		t.Fatal(err)
	}
	snap := waitRace(t, s, id)
	if snap.Winner != "b1" || snap.Branches[1].Status != BranchCancelled {
		t.Fatalf("winner-cancel did not stop the slow branch: %+v", snap)
	}
}

func TestRaceCheckCommandDecidesScore(t *testing.T) {
	repo := gitRepo(t)
	var checks atomic.Int32
	s := New(Options{
		SessionID: "s1", Workspace: repo, Manager: subagent.NewManager(subagent.Config{}),
		Worktrees: worktree.NewManager(repo, ""),
		Config:    config.OrchestrationConfig{LATS: config.LATSConfig{CheckCommand: "verify", CancelLosersOnWin: new(bool)}},
		CheckRunner: func(ctx context.Context, cmd string, timeout time.Duration, workdir string) (int, string, string, error) {
			checks.Add(1)
			if _, err := os.Stat(filepath.Join(workdir, "good.txt")); err == nil {
				return 0, "ok", "", nil
			}
			return 1, "", "missing good.txt", nil
		},
		BranchWorker: func(workdir string, cfg subagent.RealWorkerConfig) (subagent.WorkerRunner, error) {
			good := strings.Contains(cfg.Goal, defaultApproaches[1])
			return workerFunc(func(ctx context.Context) (*subagent.Result, error) {
				name := "bad.txt"
				if good {
					name = "good.txt"
				}
				_ = os.WriteFile(filepath.Join(workdir, name), []byte("x"), 0o644)
				return &subagent.Result{Status: "completed", Summary: name}, nil
			}), nil
		},
	})
	defer s.Close()
	id, err := s.StartRace(tools.LATSRaceRequest{Task: "make good"})
	if err != nil {
		t.Fatal(err)
	}
	snap := waitRace(t, s, id)
	if snap.Winner != "b2" || checks.Load() != 2 {
		t.Fatalf("check command should pick b2: %+v (checks %d)", snap, checks.Load())
	}
	if snap.Branches[0].Check == nil || snap.Branches[0].Check.Passed || !snap.Branches[1].Check.Passed {
		t.Fatalf("check results not recorded: %+v", snap.Branches)
	}
}

// With the default cancel_losers_on_win, a branch that finishes first but
// fails the check command must not win and must not cancel a slower branch
// that passes it.
func TestRaceFailedCheckNeitherWinsNorCancelsOthers(t *testing.T) {
	repo := gitRepo(t)
	badDone := make(chan struct{})
	s := New(Options{
		SessionID: "s1", Workspace: repo, Manager: subagent.NewManager(subagent.Config{}),
		Worktrees: worktree.NewManager(repo, ""),
		Config:    config.OrchestrationConfig{LATS: config.LATSConfig{CheckCommand: "verify"}},
		CheckRunner: func(ctx context.Context, cmd string, timeout time.Duration, workdir string) (int, string, string, error) {
			if _, err := os.Stat(filepath.Join(workdir, "good.txt")); err == nil {
				return 0, "ok", "", nil
			}
			return 1, "", "missing good.txt", nil
		},
		BranchWorker: func(workdir string, cfg subagent.RealWorkerConfig) (subagent.WorkerRunner, error) {
			good := strings.Contains(cfg.Goal, defaultApproaches[1])
			return workerFunc(func(ctx context.Context) (*subagent.Result, error) {
				if !good {
					_ = os.WriteFile(filepath.Join(workdir, "bad.txt"), []byte("x"), 0o644)
					defer close(badDone)
					return &subagent.Result{Status: "completed", Summary: "bad answer"}, nil
				}
				// The good branch finishes only after the bad one was scored.
				select {
				case <-badDone:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				time.Sleep(200 * time.Millisecond)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				_ = os.WriteFile(filepath.Join(workdir, "good.txt"), []byte("x"), 0o644)
				return &subagent.Result{Status: "completed", Summary: "good answer"}, nil
			}), nil
		},
	})
	defer s.Close()
	id, err := s.StartRace(tools.LATSRaceRequest{Task: "make good"})
	if err != nil {
		t.Fatal(err)
	}
	snap := waitRace(t, s, id)
	if snap.Winner != "b2" || snap.Branches[1].Status != BranchCompleted {
		t.Fatalf("a failing check must not win or cancel the passing branch: %+v", snap)
	}
	if snap.Branches[0].Winner || snap.Branches[0].Score > 0 {
		t.Fatalf("failed-check branch must score <= 0: %+v", snap.Branches[0])
	}
}

func TestLATSUnavailableOutsideGit(t *testing.T) {
	s := New(Options{Workspace: t.TempDir(), BranchWorker: func(string, subagent.RealWorkerConfig) (subagent.WorkerRunner, error) { return nil, nil }})
	if s.LATSAvailability().Available {
		t.Fatal("LATS must report unavailable without worktrees")
	}
	if _, err := s.StartRace(tools.LATSRaceRequest{Task: "x"}); err == nil || !strings.Contains(err.Error(), "git") {
		t.Fatalf("expected git error, got %v", err)
	}
}

func TestConflictAlertsAndStatus(t *testing.T) {
	mgr := subagent.NewManager(subagent.Config{})
	alerts := make(chan string, 4)
	s := New(Options{SessionID: "s1", Manager: mgr, Alert: func(m string) { alerts <- m }})
	defer s.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "a.go")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	obs := tools.ParentFileRecorder(mgr.FileState())
	obs(tools.FileRead, file)
	mgr.FileState().RecordWrite("child-1", file)
	select {
	case msg := <-alerts:
		if !strings.Contains(msg, "child-1") || !strings.Contains(msg, "a.go") {
			t.Fatalf("alert = %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no conflict alert")
	}
	st := s.Status()
	if len(st.FileState.Conflicts) != 1 || st.FileState.Conflicts[0].Kind != subagent.ConflictChildWroteParentRead || st.FileState.Reads != 1 {
		t.Fatalf("status = %+v", st.FileState)
	}
}

func TestStartContractNeedsDriverFactory(t *testing.T) {
	mgr := subagent.NewManager(subagent.Config{})
	s := New(Options{SessionID: "s1", Manager: mgr})
	defer s.Close()
	c := &subagent.Contract{Goal: "g", ExpectedOutputs: []subagent.Output{{Kind: subagent.OutFile, Spec: "x.txt"}}}
	if _, err := s.StartContract(c); err == nil {
		t.Fatal("expected error without a driver factory")
	}
	mgr.SetWorkdirDriverFactory(func(c *subagent.Contract, workdir string) (subagent.StepDriver, error) {
		return nil, errors.New("boom")
	})
	if _, err := s.StartContract(c); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected factory error, got %v", err)
	}
	if c.ID == "" || c.ParentSession != "s1" {
		t.Fatalf("contract defaults not applied: %+v", c)
	}
}
