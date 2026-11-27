package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gitinsight"
)

func TestGitxParseLineRange(t *testing.T) {
	ok := map[string][2]int{"10,20": {10, 20}, "5": {5, 5}, " 3 - 4 ": {3, 4}, "7:7": {7, 7}}
	for in, want := range ok {
		a, b, err := gitxParseLineRange(in)
		if err != nil || a != want[0] || b != want[1] {
			t.Errorf("gitxParseLineRange(%q) = %d,%d,%v; want %v", in, a, b, err, want)
		}
	}
	for _, in := range []string{"", "0", "0,3", "5,2", "a,b", "3,", ",3", "-1"} {
		if _, _, err := gitxParseLineRange(in); err == nil {
			t.Errorf("gitxParseLineRange(%q) accepted", in)
		}
	}
}

// The git insight tools must reach Claude Code and Codex through tools-mcp.
func TestGitInsightToolsNotSkippedByToolsMCP(t *testing.T) {
	for _, name := range []string{"git_history", "git_blame", "git_show_commit", "git_branch_summary", "pr_inbox"} {
		if toolsMCPSkip[name] {
			t.Errorf("%s is in toolsMCPSkip", name)
		}
	}
}

func gitxTestRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// The environment may name a bot identity; it beats user.name.
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "Ada")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "ada@example.com")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("symbolic-ref", "HEAD", "refs/heads/main")
	run("config", "user.name", "Ada")
	run("config", "user.email", "ada@example.com")
	run("config", "commit.gpgsign", "false")
	run("config", "core.autocrlf", "false")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "First")
	run("checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("commit", "-q", "-am", "Change two (#5)")
	return dir
}

func runGitx(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newGitxCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func TestGitxCommands(t *testing.T) {
	dir := gitxTestRepo(t)

	out, err := runGitx(t, "-C", dir, "history")
	if err != nil || !strings.Contains(out, "Change two (#5)") || !strings.Contains(out, "First") {
		t.Fatalf("history: %v\n%s", err, out)
	}
	out, err = runGitx(t, "-C", dir, "history", "a.txt", "--line", "2,2", "--json")
	if err != nil {
		t.Fatalf("history --line: %v\n%s", err, out)
	}
	var commits []gitinsight.Commit
	if err := json.Unmarshal([]byte(out), &commits); err != nil || len(commits) == 0 || commits[0].PR != 5 {
		t.Fatalf("history json: %v %+v", err, commits)
	}

	out, err = runGitx(t, "-C", dir, "blame", "a.txt")
	if err != nil || !strings.Contains(out, "| two changed") || !strings.Contains(out, "Ada") {
		t.Fatalf("blame: %v\n%s", err, out)
	}
	out, err = runGitx(t, "-C", dir, "blame", "a.txt", "--line", "1", "--json")
	var lines []gitinsight.BlameLine
	if err != nil || json.Unmarshal([]byte(out), &lines) != nil || len(lines) != 1 || lines[0].Content != "one" {
		t.Fatalf("blame json: %v\n%s", err, out)
	}

	out, err = runGitx(t, "-C", dir, "show")
	if err != nil || !strings.Contains(out, "(PR #5)") || !strings.Contains(out, "M +1 -1") || !strings.Contains(out, "+two changed") {
		t.Fatalf("show: %v\n%s", err, out)
	}

	out, err = runGitx(t, "-C", dir, "branch", "--json")
	var br gitinsight.BranchReport
	if err != nil || json.Unmarshal([]byte(out), &br) != nil || br.Branch != "feature" || br.Base != "main" || br.Ahead != 1 || br.Diff != "" {
		t.Fatalf("branch json: %v\n%s", err, out)
	}
	out, err = runGitx(t, "-C", dir, "branch")
	if err != nil || !strings.Contains(out, "branch feature vs main: 1 ahead, 0 behind") {
		t.Fatalf("branch: %v\n%s", err, out)
	}

	if _, err := runGitx(t, "-C", dir, "blame", "../x"); err == nil {
		t.Fatal("blame ../x accepted")
	}
	if _, err := runGitx(t, "-C", dir, "history", "--line", "9,1", "a.txt"); err == nil {
		t.Fatal("bad --line accepted")
	}
}

func TestGitxInbox(t *testing.T) {
	prev := gitxRunGH
	t.Cleanup(func() { gitxRunGH = prev })
	gitxRunGH = func(ctx context.Context, args ...string) ([]byte, error) {
		return []byte(`{"data":{"review":{"nodes":[{"number":3,"title":"Look","url":"https://github.com/o/r/pull/3","isDraft":false,"updatedAt":"2026-11-25T00:00:00Z","repository":{"nameWithOwner":"o/r"},"author":{"login":"zed"},"reviewDecision":"REVIEW_REQUIRED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"PENDING"}}}]}}]},"mine":{"nodes":[]},"assigned":{"nodes":[]}}}`), nil
	}
	out, err := runGitx(t, "inbox")
	if err != nil || !strings.Contains(out, "Needs your review (1)") || !strings.Contains(out, "o/r#3 Look (@zed)") || !strings.Contains(out, "ci:pending") {
		t.Fatalf("inbox: %v\n%s", err, out)
	}
	out, err = runGitx(t, "inbox", "--json")
	var in gitinsight.Inbox
	if err != nil || json.Unmarshal([]byte(out), &in) != nil || in.Total != 1 || len(in.Groups) != 8 {
		t.Fatalf("inbox json: %v\n%s", err, out)
	}
}
