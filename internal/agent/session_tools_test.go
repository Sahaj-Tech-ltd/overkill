package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s: %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestSessionSnapshotsNeverTouchBranchOrIndex(t *testing.T) {
	dir, cleanup := initTestRepo(t)
	defer cleanup()
	writeFile(t, dir, "a.txt", "one")
	writeFile(t, dir, "staged.txt", "staged")
	gitOut(t, dir, "add", "staged.txt")
	head := gitOut(t, dir, "rev-parse", "HEAD")
	status := gitOut(t, dir, "status", "--porcelain")
	commits := commitCount(t, dir)

	cm := NewSessionCheckpointManager(dir, "sess/1", 50, true)
	snap, err := cm.SnapshotContext(context.Background(), "first")
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := gitOut(t, dir, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved: %s -> %s", head, got)
	}
	if commitCount(t, dir) != commits {
		t.Fatal("snapshot added a commit to the branch")
	}
	if got := gitOut(t, dir, "status", "--porcelain"); got != status {
		t.Fatalf("index/worktree status changed:\n%s\nvs\n%s", status, got)
	}
	if !strings.HasPrefix(snap.Ref, "refs/overkill/snapshots/sess-1/") {
		t.Fatalf("unexpected ref %q", snap.Ref)
	}
	if parent := gitOut(t, dir, "rev-parse", snap.Hash+"^"); parent != head {
		t.Fatalf("snapshot parent = %s, want HEAD %s", parent, head)
	}
	if files := gitOut(t, dir, "ls-tree", "-r", "--name-only", snap.Hash); !strings.Contains(files, "a.txt") || !strings.Contains(files, "staged.txt") {
		t.Fatalf("snapshot tree missing untracked/staged files: %s", files)
	}
	if strings.Contains(gitOut(t, dir, "log", "--branches", "--format=%s"), "checkpoint: first") {
		t.Fatal("snapshot is visible on a branch")
	}
}

func TestSessionSnapshotRollbackAndUndo(t *testing.T) {
	dir, cleanup := initTestRepo(t)
	defer cleanup()
	writeFile(t, dir, "a.txt", "one")
	cm := NewSessionCheckpointManager(dir, "s2", 50, true)
	first, err := cm.SnapshotContext(context.Background(), "before edits")
	if err != nil {
		t.Fatal(err)
	}
	head := gitOut(t, dir, "rev-parse", "HEAD")
	writeFile(t, dir, "a.txt", "two")
	if err := os.MkdirAll(filepath.Join(dir, "newdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, filepath.Join("newdir", "b.txt"), "new")

	msg, err := cm.RollbackTo(context.Background(), first.Hash[:8])
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "a.txt")); got != "one" {
		t.Fatalf("a.txt = %q after rollback", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "newdir")); !os.IsNotExist(err) {
		t.Fatalf("newer file/dir not removed: %v", err)
	}
	if gitOut(t, dir, "rev-parse", "HEAD") != head {
		t.Fatal("rollback moved HEAD")
	}
	snaps, err := cm.ListSnapshots()
	if err != nil || len(snaps) != 2 {
		t.Fatalf("want recovery + original snapshot, got %d (%v)", len(snaps), err)
	}
	if !strings.Contains(msg, shortHash(snaps[0].Hash)) {
		t.Fatalf("message does not name the recovery snapshot: %s", msg)
	}
	// Undo the rollback with the recovery snapshot (index 0).
	if _, err := cm.RollbackTo(context.Background(), "0"); err != nil {
		t.Fatalf("undo rollback: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "a.txt")); got != "two" {
		t.Fatalf("a.txt = %q after undo", got)
	}
	if got := readFile(t, filepath.Join(dir, "newdir", "b.txt")); got != "new" {
		t.Fatalf("b.txt = %q after undo", got)
	}
}

func TestSessionAutoSnapshotDedupeDisableAndNonRepo(t *testing.T) {
	dir, cleanup := initTestRepo(t)
	defer cleanup()
	cm := NewSessionCheckpointManager(dir, "s3", 50, true)
	ctx := context.Background()
	if _, created, err := cm.AutoSnapshot(ctx, "before shell"); err != nil || !created {
		t.Fatalf("first auto snapshot: created=%v err=%v", created, err)
	}
	if _, created, err := cm.AutoSnapshot(ctx, "before shell"); err != nil || created {
		t.Fatalf("unchanged tree must not create a snapshot: created=%v err=%v", created, err)
	}
	writeFile(t, dir, "c.txt", "x")
	if _, created, _ := cm.AutoSnapshot(ctx, "before patch"); !created {
		t.Fatal("changed tree must create a snapshot")
	}
	cm.SetAuto(false)
	writeFile(t, dir, "d.txt", "y")
	if _, created, _ := cm.AutoSnapshot(ctx, "off"); created {
		t.Fatal("auto snapshot ran while disabled")
	}

	plain := NewSessionCheckpointManager(t.TempDir(), "s3", 50, true)
	if _, created, err := plain.AutoSnapshot(ctx, "x"); err != nil || created {
		t.Fatalf("non-repo auto snapshot: created=%v err=%v", created, err)
	}
	if _, err := plain.SnapshotContext(ctx, "x"); err == nil {
		t.Fatal("manual snapshot outside a repo must report an error")
	}
}

func TestSessionSnapshotKeepPrunes(t *testing.T) {
	dir, cleanup := initTestRepo(t)
	defer cleanup()
	cm := NewSessionCheckpointManager(dir, "s4", 2, true)
	for _, name := range []string{"a", "b", "c"} {
		if _, err := cm.SnapshotContext(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}
	snaps, err := cm.ListSnapshots()
	if err != nil || len(snaps) != 2 {
		t.Fatalf("keep=2 retained %d (%v)", len(snaps), err)
	}
	if snaps[0].Message != "checkpoint: c" || snaps[1].Message != "checkpoint: b" {
		t.Fatalf("wrong snapshots kept: %+v", snaps)
	}
	other := NewSessionCheckpointManager(dir, "other", 2, true)
	if list, _ := other.ListSnapshots(); len(list) != 0 {
		t.Fatal("sessions must not see each other's snapshots")
	}
}

func TestSnapshotSlashCommandsAndPreToolAuto(t *testing.T) {
	dir, cleanup := initTestRepo(t)
	defer cleanup()
	a := newTestAgent(&mockProvider{}, nil, nil, nil)
	if msg, _ := a.handleSlashCommand(ParseSlashCommand("/snapshots")); !strings.Contains(msg, "not available") {
		t.Fatalf("unwired message = %q", msg)
	}
	a.SetCheckpointManager(NewSessionCheckpointManager(dir, "test-session", 50, true))
	writeFile(t, dir, "x.txt", "1")
	msg, handled := a.handleSlashCommand(ParseSlashCommand("/snapshot Before Refactor"))
	if !handled || !strings.Contains(msg, "Snapshot saved") || !strings.Contains(msg, "branch is untouched") {
		t.Fatalf("/snapshot = %q", msg)
	}
	writeFile(t, dir, "x.txt", "2")
	if _, err := a.preToolCheckpoint("fs", `{"action":"write","path":"x.txt"}`); err != nil {
		t.Fatalf("pre-tool snapshot must not block: %v", err)
	}
	list, _ := a.handleSlashCommand(ParseSlashCommand("/snapshots"))
	if !strings.Contains(list, "2 checkpoint(s)") || !strings.Contains(list, "before fs") || !strings.Contains(list, "Before Refactor") {
		t.Fatalf("/snapshots = %q", list)
	}
	rolled, _ := a.handleSlashCommand(ParseSlashCommand("/rollback 1"))
	if !strings.Contains(rolled, "Restored") {
		t.Fatalf("/rollback = %q", rolled)
	}
	if got := readFile(t, filepath.Join(dir, "x.txt")); got != "1" {
		t.Fatalf("x.txt = %q after /rollback 1", got)
	}
}

type recordingProvider struct {
	mockProvider
	requests []providers.Request
}

func (r *recordingProvider) Complete(ctx context.Context, req providers.Request) (providers.Response, error) {
	r.requests = append(r.requests, req)
	return r.mockProvider.Complete(ctx, req)
}

func TestBtwReadOnlySideQuestionAndPromote(t *testing.T) {
	reg := tools.NewRegistry()
	var wrote, read bool
	_ = reg.Register(&mockTool{name: "write_file", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		wrote = true
		return json.RawMessage(`{"ok":true}`), nil
	}})
	_ = reg.Register(&mockTool{name: "grep", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		read = true
		return json.RawMessage(`{"matches":["main.go:1"]}`), nil
	}})
	p := &recordingProvider{mockProvider: mockProvider{responses: []providers.Response{
		{ToolCalls: []providers.ToolCall{{ID: "1", Name: "grep", Arguments: `{"pattern":"main"}`}, {ID: "2", Name: "write_file", Arguments: `{"path":"x"}`}}},
		{Content: "It lives in main.go."},
	}}}
	a := New(Config{Provider: p, Tools: reg, Model: "m", MaxTokens: 1000, SystemPrompt: "sys", MaxSteps: 5, SessionID: "s"})
	a.RestoreHistory([]providers.Message{{Role: "user", Content: "build the thing"}, {Role: "assistant", Content: "working on it"}})

	msg, handled := a.handleSlashCommand(ParseSlashCommand("/btw Where is the Main function?"))
	if !handled || !strings.HasPrefix(msg, BtwPrefix) || !strings.Contains(msg, "It lives in main.go.") {
		t.Fatalf("/btw reply = %q", msg)
	}
	if !read || wrote {
		t.Fatalf("read tool ran=%v, write tool ran=%v (must be refused)", read, wrote)
	}
	first := p.requests[0]
	if len(first.Messages) != 3 || first.Messages[0].Content != "build the thing" || first.Messages[2].Content != "Where is the Main function?" {
		t.Fatalf("side request lacks parent context or exact question: %+v", first.Messages)
	}
	for _, tool := range first.Tools {
		if tool.Name == "write_file" {
			t.Fatal("write tool offered to the side question")
		}
	}
	if !strings.Contains(first.SystemPrompt, "SIDE QUESTION MODE") {
		t.Fatal("side directive missing from system prompt")
	}
	if len(p.requests[1].Messages) < 6 || !strings.Contains(p.requests[1].Messages[5].Content, "read-only") {
		t.Fatalf("write refusal not returned to the model: %+v", p.requests[1].Messages)
	}
	if h := a.History(); len(h) != 2 {
		t.Fatalf("main history changed by /btw: %d messages", len(h))
	}
	promoted, _ := a.handleSlashCommand(ParseSlashCommand("/btw promote"))
	if !strings.Contains(promoted, "Promoted") {
		t.Fatalf("/btw promote = %q", promoted)
	}
	h := a.History()
	if len(h) != 4 || !strings.Contains(h[2].Content, "Where is the Main function?") || h[3].Content != "It lives in main.go." {
		t.Fatalf("promoted history = %+v", h)
	}
	if again, _ := a.handleSlashCommand(ParseSlashCommand("/btw promote")); !strings.Contains(again, "no side answer") {
		t.Fatalf("second promote = %q", again)
	}
}

func TestBtwToolRoundCap(t *testing.T) {
	reg := tools.NewRegistry()
	_ = reg.Register(&mockTool{name: "grep", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}})
	loop := providers.Response{Content: "looking", ToolCalls: []providers.ToolCall{{ID: "1", Name: "grep", Arguments: `{}`}}}
	p := &recordingProvider{mockProvider: mockProvider{responses: []providers.Response{loop, loop, loop, loop}}}
	a := New(Config{Provider: p, Tools: reg, Model: "m", MaxTokens: 1000, MaxSteps: 5, SessionID: "s"})
	a.SetBtwLimits(2, 0)
	ex, err := a.SideQuestion(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.requests) != 3 || p.requests[2].Tools != nil {
		t.Fatalf("expected 2 tool rounds then a tool-free request; got %d requests", len(p.requests))
	}
	if ex.Answer != "looking" {
		t.Fatalf("answer = %q", ex.Answer)
	}
}

// /btw does not bypass the chat's permission mode: in Safe mode every tool,
// reads included, needs the user's approval, and a refusal stands.
func TestBtwRespectsSafeModeApproval(t *testing.T) {
	reg := tools.NewRegistry()
	var read bool
	_ = reg.Register(&mockTool{name: "grep", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		read = true
		return json.RawMessage(`{}`), nil
	}})
	p := &recordingProvider{mockProvider: mockProvider{responses: []providers.Response{
		{ToolCalls: []providers.ToolCall{{ID: "1", Name: "grep", Arguments: `{"pattern":"x"}`}}},
		{Content: "answered without reading"},
	}}}
	a := New(Config{Provider: p, Tools: reg, Model: "m", MaxTokens: 1000, MaxSteps: 5, SessionID: "s"})
	a.handleSlashCommand(ParseSlashCommand("/safe"))
	var asked []string
	a.SetApprovalFunc(func(tool, _, _ string) Approval { asked = append(asked, tool); return Approval{} })
	ex, err := a.SideQuestion(context.Background(), "where is x?")
	if err != nil {
		t.Fatal(err)
	}
	if read {
		t.Fatal("grep ran although the user refused it in Safe mode")
	}
	if len(asked) != 1 || asked[0] != "grep" {
		t.Fatalf("approval asked for %v, want [grep]", asked)
	}
	if len(p.requests) != 2 || !strings.Contains(p.requests[1].Messages[len(p.requests[1].Messages)-1].Content, "did not allow") {
		t.Fatalf("refusal not returned to the model: %+v", p.requests[len(p.requests)-1].Messages)
	}
	if ex.Answer != "answered without reading" || len(ex.Tools) != 0 {
		t.Fatalf("exchange = %+v", ex)
	}
}

// A chat whose folder is a subdirectory of a repository snapshots and rolls
// back that folder only: files elsewhere in the repository are never
// overwritten or deleted by a rollback.
func TestSessionSnapshotRollbackStaysInsideWorkspace(t *testing.T) {
	repo, cleanup := initTestRepo(t)
	defer cleanup()
	for _, d := range []string{"app", "other"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, repo, filepath.Join("app", "main.txt"), "v1")
	writeFile(t, repo, filepath.Join("other", "notes.txt"), "mine v1")
	workspace := filepath.Join(repo, "app")
	cm := NewSessionCheckpointManager(workspace, "sub", 50, true)
	snap, err := cm.SnapshotContext(context.Background(), "start")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, repo, filepath.Join("app", "main.txt"), "v2")
	writeFile(t, repo, filepath.Join("app", "new.txt"), "agent file")
	writeFile(t, repo, filepath.Join("other", "notes.txt"), "mine v2")
	writeFile(t, repo, filepath.Join("other", "fresh.txt"), "user file")

	msg, err := cm.RollbackTo(context.Background(), snap.Hash[:8])
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if got := readFile(t, filepath.Join(workspace, "main.txt")); got != "v1" {
		t.Fatalf("app/main.txt = %q, want v1", got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("app/new.txt should be removed: %v (%s)", err, msg)
	}
	if got := readFile(t, filepath.Join(repo, "other", "notes.txt")); got != "mine v2" {
		t.Fatalf("rollback changed a file outside the chat folder: other/notes.txt = %q", got)
	}
	if got := readFile(t, filepath.Join(repo, "other", "fresh.txt")); got != "user file" {
		t.Fatalf("rollback deleted or changed a file outside the chat folder: %q", got)
	}
	// Undo restores the chat folder's later state.
	if _, err := cm.RollbackTo(context.Background(), "0"); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if got := readFile(t, filepath.Join(workspace, "new.txt")); got != "agent file" {
		t.Fatalf("undo did not bring back app/new.txt: %q", got)
	}
}
