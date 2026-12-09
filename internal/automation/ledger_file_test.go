package automation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLedgerPersistenceRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", LedgerFileName)
	l := NewLedger(10)
	if err := l.EnablePersistence(path); err != nil {
		t.Fatal(err)
	}
	ok := l.Begin("cron", "nightly")
	bad := l.Begin("alarm", "wake")
	l.Complete(ok.ID, "done")
	l.Fail(bad.ID, errors.New("boom"))

	// Another process reads only the file.
	got, err := ReadLedgerFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d tasks, want 2", len(got))
	}
	byID := map[string]LedgerTask{}
	for _, task := range got {
		byID[task.ID] = task
	}
	if byID[ok.ID].State != TaskCompleted || byID[ok.ID].Result != "done" {
		t.Fatalf("completed task = %+v", byID[ok.ID])
	}
	if byID[bad.ID].State != TaskFailed || byID[bad.ID].Error != "boom" {
		t.Fatalf("failed task = %+v", byID[bad.ID])
	}

	// A restarted daemon reloads the history.
	again := NewLedger(10)
	if err := again.EnablePersistence(path); err != nil {
		t.Fatal(err)
	}
	if _, found := again.Get(ok.ID); !found {
		t.Fatal("history not reloaded")
	}
}

func TestReadLedgerFileMissingIsEmpty(t *testing.T) {
	got, err := ReadLedgerFile(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestReadLedgerFileCorruptErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), LedgerFileName)
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLedgerFile(path); err == nil {
		t.Fatal("want decode error")
	}
}

// Step-by-step mode used to re-wait on an approved step forever.
func TestSOPStepByStepProgressesAfterApproval(t *testing.T) {
	var ran []string
	e := NewSOPEngine(nil, func(a string) (string, error) { ran = append(ran, a); return "ok", nil })
	if err := e.Create(&SOP{ID: "s", Name: "s", Mode: ModeStepByStep, Steps: []Step{{ID: "a", Action: "one"}, {ID: "b", Action: "two"}}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := e.Execute(ctx, "s"); !errors.Is(err, ErrStepWaiting) {
		t.Fatalf("first run: %v", err)
	}
	if err := e.ApproveStep("s", "a"); err != nil {
		t.Fatal(err)
	}
	if err := e.Execute(ctx, "s"); !errors.Is(err, ErrStepWaiting) {
		t.Fatalf("after approving a: %v", err)
	}
	if len(ran) != 1 || ran[0] != "one" {
		t.Fatalf("ran %v", ran)
	}
	if err := e.ApproveStep("s", "b"); err != nil {
		t.Fatal(err)
	}
	if err := e.Execute(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Get("s"); got.Status != SOPStatusCompleted || len(ran) != 2 {
		t.Fatalf("status %s ran %v", got.Status, ran)
	}
}
