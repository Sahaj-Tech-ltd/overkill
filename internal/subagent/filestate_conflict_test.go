package subagent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileStateDetectsChildWriteOfParentRead(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.go")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := NewFileStateTracker()
	var heard []FileConflict
	tr.OnConflict(func(c FileConflict) { heard = append(heard, c) })
	tr.RecordRead(ParentTaskID, file)
	got := tr.RecordWrite("child-1", file)
	if len(got) != 1 || got[0].Kind != ConflictChildWroteParentRead || got[0].Writer != "child-1" || got[0].Other != ParentTaskID {
		t.Fatalf("conflicts = %+v", got)
	}
	if len(heard) != 1 {
		t.Fatalf("listener not called: %+v", heard)
	}
	// Reported once until the parent reads again.
	if again := tr.RecordWrite("child-1", file); len(again) != 0 {
		t.Fatalf("duplicate conflict: %+v", again)
	}
	tr.RecordRead(ParentTaskID, file)
	if again := tr.RecordWrite("child-1", file); len(again) != 1 {
		t.Fatalf("re-read should re-arm detection: %+v", again)
	}
	if n := len(tr.Conflicts()); n != 2 {
		t.Fatalf("Conflicts() = %d", n)
	}
}

func TestFileStateDetectsSiblingWrites(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "shared.go")
	tr := NewFileStateTracker()
	if got := tr.RecordWrite("child-a", file); len(got) != 0 {
		t.Fatalf("first write is no conflict: %+v", got)
	}
	got := tr.RecordWrite("child-b", file)
	if len(got) != 1 || got[0].Kind != ConflictSiblingWrite || got[0].Writer != "child-b" || got[0].Other != "child-a" {
		t.Fatalf("conflicts = %+v", got)
	}
	// The parent writing a file is never a child conflict.
	if got := tr.RecordWrite(ParentTaskID, file); len(got) != 0 {
		t.Fatalf("parent write flagged: %+v", got)
	}
	reads, writes := tr.Counts()
	if reads != 0 || writes != 3 {
		t.Fatalf("counts = %d/%d", reads, writes)
	}
}

func TestFileStateNormalizesRelativeAndAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "x.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	tr := NewFileStateTracker()
	tr.RecordRead(ParentTaskID, "x.txt")
	if got := tr.RecordWrite("child", file); len(got) != 1 {
		t.Fatalf("relative and absolute paths should match: %+v", got)
	}
}

func TestFileStateConflictHistoryBounded(t *testing.T) {
	tr := NewFileStateTracker()
	tr.SetConflictHistory(2)
	dir := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		p := filepath.Join(dir, name)
		tr.RecordWrite("one", p)
		tr.RecordWrite("two", p)
	}
	if got := tr.Conflicts(); len(got) != 2 || filepath.Base(got[1].Path) != "c" {
		t.Fatalf("history = %+v", got)
	}
}
