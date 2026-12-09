package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func branchExists(dir, branch string) bool {
	cmd := exec.Command("git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = dir
	return cmd.Run() == nil
}

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitFile(t *testing.T, repo, rel, body string) {
	t.Helper()
	write(t, repo, rel, body)
	gitOut(t, repo, "add", rel)
	gitOut(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "-m", "add "+rel)
}

func TestIsolateTwoTasksLandOnSeparateBranches(t *testing.T) {
	repo := initRepo(t)
	m := NewManager(repo, "")
	a, err := m.Isolate("delegate-a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Isolate("delegate-b")
	if err != nil {
		t.Fatal(err)
	}
	if a.Tree.Path == b.Tree.Path || a.Tree.Branch == b.Tree.Branch {
		t.Fatalf("tasks share a checkout: %+v %+v", a.Tree, b.Tree)
	}
	write(t, a.Tree.Path, "a.txt", "from a\n")
	write(t, b.Tree.Path, "pkg/b.txt", "from b\nline 2\n")

	outA, err := a.Finish(context.Background(), FinishOptions{Message: "task a"})
	if err != nil {
		t.Fatal(err)
	}
	outB, err := b.Finish(context.Background(), FinishOptions{Message: "task b"})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []*Outcome{outA, outB} {
		if !o.Committed || !o.BranchKept || o.Merged || o.Worktree != "" || o.Head == o.Base {
			t.Fatalf("outcome %+v", o)
		}
		if !strings.HasPrefix(o.Branch, DelegateBranchPrefix) || !branchExists(repo, o.Branch) {
			t.Fatalf("branch %s missing", o.Branch)
		}
	}
	if len(outA.Files) != 1 || outA.Files[0].Path != "a.txt" || outA.Files[0].Status != "A" || outA.Files[0].Added != 1 {
		t.Fatalf("diff summary a: %+v", outA.Files)
	}
	if len(outB.Files) != 1 || outB.Files[0].Path != "pkg/b.txt" || outB.Files[0].Added != 2 || !strings.Contains(outB.DiffStat, "pkg/b.txt") {
		t.Fatalf("diff summary b: %+v %q", outB.Files, outB.DiffStat)
	}
	if got := gitOut(t, repo, "show", outA.Branch+":a.txt"); got != "from a" {
		t.Fatalf("branch a content %q", got)
	}
	if got := gitOut(t, repo, "ls-tree", "-r", "--name-only", outA.Branch); strings.Contains(got, "b.txt") {
		t.Fatalf("branch a must not contain b's file: %s", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("unmerged work must not appear in the main checkout")
	}
	if _, err := os.Stat(a.Tree.Path); !os.IsNotExist(err) {
		t.Fatal("clean worktree should be removed once committed")
	}
}

func TestIsolateMergeAndConflict(t *testing.T) {
	repo := initRepo(t)
	commitFile(t, repo, "shared.txt", "original\n")
	m := NewManager(repo, "")
	first, err := m.Isolate("merge-first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Isolate("merge-second")
	if err != nil {
		t.Fatal(err)
	}
	write(t, first.Tree.Path, "shared.txt", "first version\n")
	write(t, second.Tree.Path, "shared.txt", "second version\n")

	out1, err := first.Finish(context.Background(), FinishOptions{Message: "first", Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out1.Merged || out1.Conflict || out1.BranchKept {
		t.Fatalf("clean merge expected: %+v", out1)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "shared.txt")); strings.TrimSpace(string(data)) != "first version" {
		t.Fatalf("main checkout not updated: %q", data)
	}

	out2, err := second.Finish(context.Background(), FinishOptions{Message: "second", Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if out2.Merged || !out2.Conflict || !out2.BranchKept || !strings.Contains(out2.Note, out2.Branch) {
		t.Fatalf("conflict should leave the branch: %+v", out2)
	}
	if !branchExists(repo, out2.Branch) {
		t.Fatal("conflicting branch deleted")
	}
	if status := gitOut(t, repo, "status", "--porcelain", "--untracked-files=no"); status != "" {
		t.Fatalf("main checkout left mid-merge: %s", status)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "shared.txt")); strings.TrimSpace(string(data)) != "first version" {
		t.Fatalf("conflict changed main checkout: %q", data)
	}
}

func TestIsolateMergeRefusesDirtyMainCheckout(t *testing.T) {
	repo := initRepo(t)
	commitFile(t, repo, "notes.txt", "v1\n")
	m := NewManager(repo, "")
	iso, err := m.Isolate("dirty-main")
	if err != nil {
		t.Fatal(err)
	}
	write(t, iso.Tree.Path, "new.txt", "x\n")
	write(t, repo, "notes.txt", "uncommitted edit\n")
	out, err := iso.Finish(context.Background(), FinishOptions{Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Merged || !out.BranchKept || !strings.Contains(out.Note, "uncommitted") {
		t.Fatalf("outcome %+v", out)
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "notes.txt")); string(data) != "uncommitted edit\n" {
		t.Fatal("user's uncommitted edit was touched")
	}
}

func TestIsolateFailureCleanupAndKeep(t *testing.T) {
	repo := initRepo(t)
	m := NewManager(repo, "")
	failed, err := m.Isolate("fails")
	if err != nil {
		t.Fatal(err)
	}
	write(t, failed.Tree.Path, "half.txt", "half-done\n")
	out, err := failed.Finish(context.Background(), FinishOptions{Failed: true, Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Discarded || out.BranchKept || out.Merged || out.Worktree != "" {
		t.Fatalf("outcome %+v", out)
	}
	if _, err := os.Stat(failed.Tree.Path); !os.IsNotExist(err) {
		t.Fatal("failed worktree not removed")
	}
	if branchExists(repo, out.Branch) {
		t.Fatal("failed branch not deleted")
	}
	if m.Get("fails") != nil {
		t.Fatal("allocation still active")
	}

	kept, err := m.Isolate("fails-kept")
	if err != nil {
		t.Fatal(err)
	}
	write(t, kept.Tree.Path, "half.txt", "half-done\n")
	out, err = kept.Finish(context.Background(), FinishOptions{Failed: true, Keep: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Discarded || !out.BranchKept || out.Worktree != kept.Tree.Path {
		t.Fatalf("outcome %+v", out)
	}
	if data, err := os.ReadFile(filepath.Join(kept.Tree.Path, "half.txt")); err != nil || string(data) != "half-done\n" {
		t.Fatal("kept worktree lost its files")
	}
}

func TestIsolateNoChangesCleansUp(t *testing.T) {
	repo := initRepo(t)
	m := NewManager(repo, "")
	iso, err := m.Isolate("nothing")
	if err != nil {
		t.Fatal(err)
	}
	out, err := iso.Finish(context.Background(), FinishOptions{Merge: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Committed || out.BranchKept || out.Worktree != "" || out.Note != "no changes" {
		t.Fatalf("outcome %+v", out)
	}
}
