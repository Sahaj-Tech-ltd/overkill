package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
)

func TestFSAndPatchReportFileAccess(t *testing.T) {
	dir := t.TempDir()
	var seen []string
	obs := func(kind FileAccessKind, path string) { seen = append(seen, string(kind)+":"+filepath.Base(path)) }
	fs := NewFSTool(dir).WithAccessObserver(obs)
	ctx := context.Background()
	mustRun := func(tool Tool, in any) {
		raw, _ := json.Marshal(in)
		if _, err := tool.Execute(ctx, raw); err != nil {
			t.Fatal(err)
		}
	}
	mustRun(fs, map[string]any{"action": "write", "path": "a.txt", "content": "one\n"})
	mustRun(fs, map[string]any{"action": "read", "path": "a.txt"})
	mustRun(fs, map[string]any{"action": "stat", "path": "a.txt"})
	mustRun(NewPatchTool(dir).WithAccessObserver(obs), map[string]any{"path": "a.txt", "patch": "@@ -1 +1 @@\n-one\n+two\n"})
	raw, _ := json.Marshal(map[string]any{"action": "read", "path": "missing.txt"})
	if _, err := fs.Execute(ctx, raw); err == nil {
		t.Fatal("expected error")
	}
	want := []string{"write:a.txt", "read:a.txt", "write:a.txt"}
	if len(seen) != len(want) {
		t.Fatalf("seen = %v", seen)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("seen = %v", seen)
		}
	}
}

func TestFactoryRecordsParentAccessInSubagentTracker(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := subagent.NewManager(subagent.Config{})
	reg := NewDefaultRegistry(FactoryDeps{CWD: dir, SubagentManager: mgr})
	tool, err := reg.Get("fs")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"action": "read", "path": "a.txt"})
	if _, err := tool.Execute(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	if reads := mgr.FileState().KnownReads(subagent.ParentTaskID); len(reads) != 1 {
		t.Fatalf("parent read not tracked: %v", reads)
	}
	if conflicts := mgr.FileState().RecordWrite("child-1", filepath.Join(dir, "a.txt")); len(conflicts) != 1 {
		t.Fatalf("expected a conflict, got %v", conflicts)
	}
}
