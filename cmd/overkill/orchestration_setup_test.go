package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/orchestration"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

func TestSessionSubagentsGetContractDriverFactory(t *testing.T) {
	dir := t.TempDir()
	infra := setupSubagentSystemForWorkspace(config.Default(), dir)
	if !infra.Manager.HasDriverFactory() {
		t.Fatal("session managers must have a contract driver factory so delegate_task {contract} runs")
	}
	svc := newOrchestration(config.Default(), "s1", dir, infra.Manager, nil)
	defer svc.Close()
	if !svc.ContractsAvailability().Available {
		t.Fatalf("contracts should be available: %+v", svc.ContractsAvailability())
	}
	lats := svc.LATSAvailability()
	if lats.Available || !strings.Contains(lats.Reason, "git") {
		t.Fatalf("LATS outside git must say why it is unavailable: %+v", lats)
	}
	var _ tools.LATSRacer = svc
}

func TestRunLATSRaceReportsUnavailable(t *testing.T) {
	svc := newOrchestration(config.Default(), "run", t.TempDir(), nil, nil)
	defer svc.Close()
	var out bytes.Buffer
	if _, err := runLATSRace(t.Context(), svc, "do it", &out); err == nil || !strings.Contains(err.Error(), "git") {
		t.Fatalf("expected a git error, got %v", err)
	}
}

func TestLATSWinnerText(t *testing.T) {
	snap := orchestration.RaceSnapshot{Branches: []orchestration.BranchState{{ID: "b1"}, {ID: "b2", Winner: true, Response: "done", Kept: true, GitBranch: "overkill/delegate/x"}}}
	if got := latsWinnerText(snap); !strings.Contains(got, "done") || !strings.Contains(got, "overkill/delegate/x") {
		t.Fatalf("winner text = %q", got)
	}
	line := latsBranchLine(orchestration.BranchState{ID: "b1", Approach: "direct", Status: "running", ToolCalls: 2})
	if !strings.Contains(line, "b1") || !strings.Contains(line, "2 tool calls") {
		t.Fatalf("branch line = %q", line)
	}
}

func TestConflictAlertSinkKeepsConcurrentAlerts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	sink := conflictAlertSink("s1")
	if sink == nil {
		t.Fatal("sink should be available with OVERKILL_HOME set")
	}
	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sink(fmt.Sprintf("File conflict %d", i))
		}(i)
	}
	wg.Wait()
	store := journal.NewAlertStore(filepath.Join(home, "alerts"))
	defer store.Close()
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	pending := store.Pending()
	if len(pending) != n {
		t.Fatalf("expected %d alerts, got %d", n, len(pending))
	}
	for _, a := range pending {
		if a.Type != journal.AlertFileConflict || a.SessionID != "s1" {
			t.Fatalf("alert = %+v", a)
		}
	}
}
