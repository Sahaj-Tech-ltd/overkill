package automation

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutoCommitter_DisabledStageNoop(t *testing.T) {
	called := false
	c := NewAutoCommitter("/tmp", func(ctx context.Context, dir, msg string) (bool, error) {
		called = true
		return true, nil
	}, nil)
	committed, err := c.Commit(context.Background(), StageTestPass, "x")
	if err != nil || committed {
		t.Fatalf("disabled should noop, got committed=%v err=%v", committed, err)
	}
	if called {
		t.Fatal("runner should not be called when stage disabled")
	}
}

func TestAutoCommitter_EnabledStageFires(t *testing.T) {
	var seenMsg string
	c := NewAutoCommitter("/tmp", func(ctx context.Context, dir, msg string) (bool, error) {
		seenMsg = msg
		return true, nil
	}, nil)
	c.SetEnabled(StageBuildGreen, true)
	committed, err := c.Commit(context.Background(), StageBuildGreen, "build green for foo")
	if err != nil || !committed {
		t.Fatalf("expected commit, got committed=%v err=%v", committed, err)
	}
	if seenMsg == "" || !contains(seenMsg, "build-green") || !contains(seenMsg, "build green for foo") {
		t.Fatalf("commit msg malformed: %q", seenMsg)
	}
}

func TestAutoCommitter_RunnerErrorPropagates(t *testing.T) {
	c := NewAutoCommitter("/tmp", func(ctx context.Context, dir, msg string) (bool, error) {
		return false, errors.New("git not found")
	}, nil)
	c.SetEnabled(StageLintClean, true)
	if _, err := c.Commit(context.Background(), StageLintClean, "x"); err == nil {
		t.Fatal("expected error to propagate")
	}
}

func TestAutoCommitter_NothingToCommitOK(t *testing.T) {
	c := NewAutoCommitter("/tmp", func(ctx context.Context, dir, msg string) (bool, error) {
		return false, nil
	}, nil)
	c.SetEnabled(StageTestPass, true)
	committed, err := c.Commit(context.Background(), StageTestPass, "noop")
	if err != nil || committed {
		t.Fatalf("nothing-to-commit should be (false, nil): committed=%v err=%v", committed, err)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestAutoCommitterStagesFromConfigMapAndTimeout(t *testing.T) {
	var gotDeadline time.Duration
	runner := func(ctx context.Context, dir, msg string) (bool, error) {
		deadline, _ := ctx.Deadline()
		gotDeadline = time.Until(deadline)
		return true, nil
	}
	c := NewAutoCommitter(t.TempDir(), runner, map[string]bool{StageBuildGreen: true, StageTestPass: false})
	if got := c.EnabledStages(); len(got) != 1 || got[0] != StageBuildGreen {
		t.Fatalf("EnabledStages = %v", got)
	}
	c.ApplyStages(map[string]bool{StageTestPass: true, StageBuildGreen: false})
	if got := c.EnabledStages(); len(got) != 1 || got[0] != StageTestPass {
		t.Fatalf("after ApplyStages = %v", got)
	}
	c.SetTimeout(2 * time.Second)
	if ok, err := c.Commit(context.Background(), StageTestPass, "tests"); !ok || err != nil {
		t.Fatalf("commit: %v %v", ok, err)
	}
	if gotDeadline <= 0 || gotDeadline > 2*time.Second {
		t.Fatalf("timeout not applied: %v", gotDeadline)
	}
	if ok, _ := c.Commit(context.Background(), StageBuildGreen, "x"); ok {
		t.Fatal("disabled stage committed")
	}
}

// The default runner makes a real commit on the current branch for an
// enabled stage, and reports (false, nil) when there is nothing to commit.
func TestDefaultCommitRunnerCommitsWithRealGit(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "T")
	git("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := NewAutoCommitter(dir, nil, map[string]bool{StageBuildGreen: true})
	committed, err := c.Commit(context.Background(), StageBuildGreen, "build ok")
	if err != nil || !committed {
		t.Fatalf("enabled stage: committed=%v err=%v", committed, err)
	}
	if subject := git("log", "-1", "--format=%s"); subject != "autocommit(build-green): build ok" {
		t.Fatalf("commit subject = %q", subject)
	}
	committed, err = c.Commit(context.Background(), StageBuildGreen, "again")
	if err != nil || committed {
		t.Fatalf("nothing to commit: committed=%v err=%v", committed, err)
	}
	if n := git("rev-list", "--count", "HEAD"); n != "1" {
		t.Fatalf("commits = %s, want 1", n)
	}
	// A disabled stage never commits.
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	if committed, err := c.Commit(context.Background(), StageTestPass, "x"); err != nil || committed {
		t.Fatalf("disabled stage: committed=%v err=%v", committed, err)
	}
}
