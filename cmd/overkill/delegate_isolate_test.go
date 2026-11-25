package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
)

func requireSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not installed")
	}
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func hasBranch(dir, branch string) bool {
	cmd := exec.Command("git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = dir
	return cmd.Run() == nil
}

// shAgent is a fake external sub-agent: a shell script run in its workdir.
func shAgent(name, script string) subagent.AgentDef {
	return subagent.AgentDef{Name: name, Command: "sh", Args: []string{"-c", script}}
}

func TestDelegateIsolatedSeparateBranches(t *testing.T) {
	requireSh(t)
	repo := gitInit(t)
	agents := []subagent.AgentDef{
		shAgent("writer-a", "echo alpha > a.txt"),
		shAgent("writer-b", "mkdir -p pkg && echo beta > pkg/b.txt"),
	}
	var outcomes []*worktree.Outcome
	for _, name := range []string{"writer-a", "writer-b"} {
		res, out, err := runDelegate(context.Background(), delegateRun{Agent: name, Query: "write", WorkDir: repo, Timeout: 30 * time.Second, Agents: agents, Isolate: true})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Status != "completed" || out == nil || !out.Committed || !out.BranchKept || out.Merged {
			t.Fatalf("%s: result %+v outcome %+v", name, res, out)
		}
		outcomes = append(outcomes, out)
	}
	a, b := outcomes[0], outcomes[1]
	if a.Branch == b.Branch {
		t.Fatalf("both agents used branch %s", a.Branch)
	}
	if got := gitRun(t, repo, "show", a.Branch+":a.txt"); got != "alpha" {
		t.Fatalf("branch a: %q", got)
	}
	if got := gitRun(t, repo, "show", b.Branch+":pkg/b.txt"); got != "beta" {
		t.Fatalf("branch b: %q", got)
	}
	if tree := gitRun(t, repo, "ls-tree", "-r", "--name-only", a.Branch); strings.Contains(tree, "b.txt") {
		t.Fatalf("branch a has b's file: %s", tree)
	}
	if len(a.Files) != 1 || a.Files[0].Path != "a.txt" || len(b.Files) != 1 || b.Files[0].Path != "pkg/b.txt" {
		t.Fatalf("diff summaries: %+v / %+v", a.Files, b.Files)
	}
	for _, f := range []string{"a.txt", "pkg/b.txt"} {
		if _, err := os.Stat(filepath.Join(repo, f)); !os.IsNotExist(err) {
			t.Fatalf("%s leaked into the main checkout", f)
		}
	}
	var sb strings.Builder
	printDelegateResult(&sb, &subagent.Result{Status: "completed"}, a)
	if !strings.Contains(sb.String(), a.Branch) || !strings.Contains(sb.String(), "A a.txt (+1 -0)") {
		t.Fatalf("report output:\n%s", sb.String())
	}
}

func TestDelegateIsolatedMergeAndConflict(t *testing.T) {
	requireSh(t)
	repo := gitInit(t)
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", "shared.txt")
	gitRun(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "-m", "shared")

	// Clean merge.
	agents := []subagent.AgentDef{shAgent("adder", "echo added > added.txt")}
	_, out, err := runDelegate(context.Background(), delegateRun{Agent: "adder", Query: "add", WorkDir: repo, Timeout: 30 * time.Second, Agents: agents, Isolate: true, Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Merged || out.BranchKept {
		t.Fatalf("outcome %+v", out)
	}
	if data, err := os.ReadFile(filepath.Join(repo, "added.txt")); err != nil || strings.TrimSpace(string(data)) != "added" {
		t.Fatalf("merge did not land: %v %q", err, data)
	}

	// Two agents edit the same line concurrently: the first merges, the
	// second conflicts and its branch is left in place.
	gates := t.TempDir()
	gate := filepath.ToSlash(filepath.Join(gates, "go"))
	script := func(word string) string {
		started := filepath.ToSlash(filepath.Join(gates, word))
		return "echo " + word + " > shared.txt && touch '" + started + "' && i=0; while [ ! -f '" + gate + "' ] && [ $i -lt 6000 ]; do sleep 0.1; i=$((i+1)); done"
	}
	agents = []subagent.AgentDef{shAgent("one", script("one")), shAgent("two", script("two"))}
	var wg sync.WaitGroup
	results := map[string]*worktree.Outcome{}
	var mu sync.Mutex
	for _, name := range []string{"one", "two"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			_, out, err := runDelegate(context.Background(), delegateRun{Agent: name, Query: "edit", WorkDir: repo, Timeout: 15 * time.Minute, Agents: agents, Isolate: true, Merge: true})
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			mu.Lock()
			results[name] = out
			mu.Unlock()
		}(name)
	}
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		_, e1 := os.Stat(filepath.Join(gates, "one"))
		_, e2 := os.Stat(filepath.Join(gates, "two"))
		if e1 == nil && e2 == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := os.WriteFile(filepath.Join(gates, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	merged, conflicted := 0, 0
	var left *worktree.Outcome
	for _, out := range results {
		if out == nil {
			t.Fatal("missing outcome")
		}
		if out.Merged {
			merged++
		}
		if out.Conflict {
			conflicted++
			left = out
		}
	}
	if merged != 1 || conflicted != 1 {
		t.Fatalf("want one merge and one conflict: %+v", results)
	}
	if !left.BranchKept || !hasBranch(repo, left.Branch) || !strings.Contains(left.Note, left.Branch) {
		t.Fatalf("conflicting branch not left for the user: %+v", left)
	}
	if status := gitRun(t, repo, "status", "--porcelain", "--untracked-files=no"); status != "" {
		t.Fatalf("main checkout left mid-merge:\n%s", status)
	}
}

func TestDelegateIsolatedFailureCleansUp(t *testing.T) {
	requireSh(t)
	repo := gitInit(t)
	agents := []subagent.AgentDef{shAgent("broken", "echo partial > half.txt; exit 3")}
	res, out, err := runDelegate(context.Background(), delegateRun{Agent: "broken", Query: "x", WorkDir: repo, Timeout: 30 * time.Second, Agents: agents, Isolate: true, Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failed" || out == nil || !out.Discarded || out.BranchKept || out.Merged {
		t.Fatalf("result %+v outcome %+v", res, out)
	}
	if hasBranch(repo, out.Branch) {
		t.Fatal("failed branch kept")
	}
	if _, err := os.Stat(filepath.Join(repo, "half.txt")); !os.IsNotExist(err) {
		t.Fatal("failed work leaked into the main checkout")
	}
	entries, _ := os.ReadDir(filepath.Join(repo, ".overkill-worktrees"))
	for _, e := range entries {
		if e.IsDir() {
			t.Fatalf("worktree %s left behind", e.Name())
		}
	}

	// --keep preserves the failed attempt.
	res, out, err = runDelegate(context.Background(), delegateRun{Agent: "broken", Query: "x", WorkDir: repo, Timeout: 30 * time.Second, Agents: agents, Isolate: true, Keep: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Discarded || !out.BranchKept || out.Worktree == "" {
		t.Fatalf("outcome %+v", out)
	}
	if data, err := os.ReadFile(filepath.Join(out.Worktree, "half.txt")); err != nil || strings.TrimSpace(string(data)) != "partial" {
		t.Fatalf("kept worktree lost the partial work: %v", err)
	}
}

func TestDelegateIsolateNeedsGit(t *testing.T) {
	requireSh(t)
	agents := []subagent.AgentDef{shAgent("noop", "true")}
	_, _, err := runDelegate(context.Background(), delegateRun{Agent: "noop", Query: "x", WorkDir: t.TempDir(), Timeout: 10 * time.Second, Agents: agents, Isolate: true})
	if err == nil || !strings.Contains(err.Error(), "git repository") {
		t.Fatalf("got %v", err)
	}
}

// fileDriver is a fake child agent that writes one file into its workdir.
type fileDriver struct {
	doneDriver
	path, body string
}

func (d *fileDriver) Step(context.Context) subagent.StepResult {
	_ = os.WriteFile(d.path, []byte(d.body), 0o644)
	return subagent.StepResult{Done: true, Output: "wrote " + filepath.Base(d.path)}
}

func TestParallelRunnerIsolatedReports(t *testing.T) {
	repo := gitInit(t)
	wt := resolveWorktreeManager(repo)
	sub := subagent.NewManager(subagent.Config{MaxChildren: 3})
	sub.SetDriverFactory(func(c *subagent.Contract) (subagent.StepDriver, error) {
		tree := wt.Get(c.ID)
		if tree == nil {
			t.Errorf("no worktree for %s", c.ID)
			return &doneDriver{}, nil
		}
		return &fileDriver{path: filepath.Join(tree.Path, c.ID+".txt"), body: c.Goal + "\n"}, nil
	})
	runner := newParallelRunner(wt, sub, repo)
	contract := func(id string, merge bool) *subagent.Contract {
		return &subagent.Contract{
			ID:              id,
			Goal:            "write " + id,
			ExpectedOutputs: []subagent.Output{{Kind: subagent.OutBehavior, Spec: "ok"}},
			Acceptance:      []subagent.AcceptanceCheck{{Name: "ok", Cmd: "git rev-parse --is-inside-work-tree", ExpectExit: 0}},
			MergeBack:       merge,
		}
	}
	reports := map[string]*subagent.FinalReport{}
	for _, c := range []*subagent.Contract{contract("child-a", false), contract("child-b", false)} {
		id, err := runner.SpawnInWorktree(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := sub.AutonomousWait(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		reports[id] = rep
	}
	a, b := reports["child-a"].Isolation, reports["child-b"].Isolation
	if a == nil || b == nil {
		t.Fatalf("reports missing isolation: %+v %+v", reports["child-a"], reports["child-b"])
	}
	if a.Branch == b.Branch || !a.BranchKept || !b.BranchKept || a.Merged {
		t.Fatalf("isolation reports %+v %+v", a, b)
	}
	if len(a.Files) != 1 || a.Files[0] != "A child-a.txt (+1 -0)" {
		t.Fatalf("diff summary %+v", a.Files)
	}
	if got := gitRun(t, repo, "show", b.Branch+":child-b.txt"); got != "write child-b" {
		t.Fatalf("branch b: %q", got)
	}

	id, err := runner.SpawnInWorktree(context.Background(), contract("child-merge", true))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := sub.AutonomousWait(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Isolation == nil || !rep.Isolation.Merged {
		t.Fatalf("merge-back report %+v", rep.Isolation)
	}
	if _, err := os.Stat(filepath.Join(repo, "child-merge.txt")); err != nil {
		t.Fatalf("merged file missing from main checkout: %v", err)
	}
}
