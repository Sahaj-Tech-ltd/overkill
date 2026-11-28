package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGitDiffArgs(t *testing.T) {
	cases := []struct {
		base   string
		staged bool
		stat   bool
		paths  []string
		want   []string
	}{
		{want: []string{"diff", "--no-color"}},
		{staged: true, stat: true, want: []string{"diff", "--no-color", "--stat", "--staged"}},
		{base: "HEAD", staged: true, paths: []string{"a b.go"}, want: []string{"diff", "--no-color", "HEAD", "--", "a b.go"}},
	}
	for _, c := range cases {
		got, err := gitDiffArgs(c.base, c.staged, c.stat, c.paths)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("gitDiffArgs(%q,%v,%v,%v) = %v, %v; want %v", c.base, c.staged, c.stat, c.paths, got, err, c.want)
		}
	}
	if _, err := gitDiffArgs("--output=/tmp/x", false, false, nil); err == nil {
		t.Error("a base starting with - must be rejected")
	}
}

func TestGitToolDiffRejectsOptionBase(t *testing.T) {
	in, _ := json.Marshal(GitInput{Action: "diff", Base: "--no-index"})
	if _, err := NewGitTool(t.TempDir()).Execute(context.Background(), in); err == nil || !strings.Contains(err.Error(), "base") {
		t.Fatalf("expected base rejection, got %v", err)
	}
}

func TestGitDiffRejectsOptionPaths(t *testing.T) {
	if _, err := GitDiff(context.Background(), t.TempDir(), GitDiffOptions{Paths: []string{"-p"}}); err == nil {
		t.Fatal("a path starting with - must be rejected")
	}
	if _, err := GitDiff(context.Background(), "", GitDiffOptions{}); err == nil {
		t.Fatal("an empty folder must be rejected")
	}
}

// gitTestRepo makes a repository with one commit (a.txt) and returns its
// folder; it skips when git is not installed.
func gitTestRepo(t *testing.T, commit bool) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.invalid")
	run("config", "user.name", "Test")
	run("config", "core.autocrlf", "false")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	if commit {
		run("commit", "-q", "-m", "init")
	}
	return dir
}

func TestGitDiffWorkingTreeAndUntracked(t *testing.T) {
	dir := gitTestRepo(t, true)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\nTWO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new file.txt"), []byte("fresh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := GitDiff(context.Background(), dir, GitDiffOptions{Base: "HEAD", IncludeUntracked: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-two", "+TWO", "+fresh", "b/new file.txt"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("diff missing %q:\n%s", want, res.Text)
		}
	}
	if strings.Contains(res.Text, filepath.ToSlash(os.DevNull)+" b/") || strings.Contains(res.Text, "a/"+filepath.ToSlash(os.DevNull)) {
		t.Errorf("untracked header names the null device:\n%s", res.Text)
	}
	if res.Compared != "working tree vs HEAD" || res.Truncated {
		t.Errorf("compared=%q truncated=%v", res.Compared, res.Truncated)
	}

	// Narrowed to one path: the untracked file is left out.
	res, err = GitDiff(context.Background(), dir, GitDiffOptions{Base: "HEAD", Paths: []string{"a.txt"}, IncludeUntracked: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Text, "fresh") || !strings.Contains(res.Text, "+TWO") {
		t.Errorf("path-limited diff wrong:\n%s", res.Text)
	}

	// MaxBytes truncates and reports it.
	res, err = GitDiff(context.Background(), dir, GitDiffOptions{Base: "HEAD", IncludeUntracked: true, MaxBytes: 40})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Text) > 40 {
		t.Errorf("expected truncation at 40 bytes, got %d bytes truncated=%v", len(res.Text), res.Truncated)
	}
}

func TestGitDiffNoCommitsFallsBackToStaged(t *testing.T) {
	dir := gitTestRepo(t, false)
	res, err := GitDiff(context.Background(), dir, GitDiffOptions{Base: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compared != "staged changes (no commits yet)" || !strings.Contains(res.Text, "+one") {
		t.Errorf("compared=%q text:\n%s", res.Compared, res.Text)
	}
}

func TestGitDiffOutsideRepoAndUnknownBase(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	plain := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(plain))
	if _, err := GitDiff(context.Background(), plain, GitDiffOptions{Base: "HEAD"}); err == nil || !strings.Contains(err.Error(), "not inside a Git repository") {
		t.Fatalf("expected not-a-repo error, got %v", err)
	}
	dir := gitTestRepo(t, true)
	if _, err := GitDiff(context.Background(), dir, GitDiffOptions{Base: "no-such-branch"}); err == nil || !strings.Contains(err.Error(), "unknown revision") {
		t.Fatalf("expected unknown revision error, got %v", err)
	}
}
