package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

const deployCall = `{"command":"make deploy-prod"}`

func escalationAgent(t *testing.T, answer EscalationDecision) (*Agent, *int32, *security.Ledger) {
	t.Helper()
	pm := security.NewPermissionManager()
	scanner := security.NewCommandScanner(
		security.WithProjectPath(t.TempDir()),
		security.WithPermissionManager(pm),
		security.WithExtraDenyPatterns([]string{`deploy-prod`}),
		security.WithMaxCommandLen(200),
	)
	ledger, err := security.NewLedger(filepath.Join(t.TempDir(), "permissions.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{scanners: []security.Scanner{scanner}}
	a.SetPermissionLedger(ledger)
	var asked int32
	a.SetEscalation(func(_ context.Context, req EscalationRequest) EscalationDecision {
		atomic.AddInt32(&asked, 1)
		if req.Kind != EscalationBlockedCommand || req.Tool != "shell" || len(req.Patterns) != 1 || req.Patterns[0] != "user_deny_0" {
			t.Errorf("unexpected escalation request %+v", req)
		}
		return answer
	})
	return a, &asked, ledger
}

func TestEscalation_AllowOnceLiftsOneCall(t *testing.T) {
	a, asked, ledger := escalationAgent(t, EscalateOnce)
	if blocked, reason := a.preToolScan("shell", deployCall); blocked {
		t.Fatalf("allowed once but still blocked: %s", reason)
	}
	if got := a.takeApproved("shell", deployCall); len(got) != 1 || got[0] != "user_deny_0" {
		t.Fatalf("approved patterns for the tool's own scan = %v", got)
	}
	// The grant was consumed: the next identical call asks again.
	if blocked, _ := a.preToolScan("shell", deployCall); blocked {
		t.Fatal("second allow once should pass too")
	}
	if *asked != 2 {
		t.Fatalf("asked %d times, want 2 (once grants are single-use)", *asked)
	}
	entries := ledger.Entries()
	if len(entries) != 2 || entries[0].Decision != "allow_once" || entries[0].Kind != EscalationBlockedCommand || !strings.Contains(entries[0].Reason, "deploy-prod") {
		t.Fatalf("ledger = %+v", entries)
	}
}

func TestEscalation_AllowForChatStopsAsking(t *testing.T) {
	a, asked, _ := escalationAgent(t, EscalateSession)
	for i := 0; i < 3; i++ {
		if blocked, reason := a.preToolScan("shell", deployCall); blocked {
			t.Fatalf("call %d blocked after allow for this chat: %s", i, reason)
		}
		if got := a.takeApproved("shell", deployCall); len(got) == 0 {
			t.Fatalf("call %d: tool scan not told the hazard is cleared", i)
		}
	}
	if *asked != 1 {
		t.Fatalf("asked %d times, want 1", *asked)
	}
}

func TestEscalation_DenyKeepsBlock(t *testing.T) {
	a, _, ledger := escalationAgent(t, EscalateDeny)
	if blocked, _ := a.preToolScan("shell", deployCall); !blocked {
		t.Fatal("denied escalation must keep the block")
	}
	if e := ledger.Entries(); len(e) != 1 || e[0].Decision != "deny" {
		t.Fatalf("ledger = %+v", e)
	}
}

func TestEscalation_NotOfferedForNonOverridableOrAuto(t *testing.T) {
	a, asked, _ := escalationAgent(t, EscalateOnce)
	long := `{"command":"make deploy-prod ` + strings.Repeat("x", 300) + `"}`
	if blocked, _ := a.preToolScan("shell", long); !blocked {
		t.Fatal("an over-long command is not overridable")
	}
	if *asked != 0 {
		t.Fatal("non-overridable block must not ask")
	}
	a.autoMode = &AutoMode{Level: AutonomyAuto}
	if blocked, _ := a.preToolScan("shell", deployCall); !blocked {
		t.Fatal("auto never asks, so the block stays")
	}
	if *asked != 0 {
		t.Fatal("auto level must not ask")
	}
	a.autoMode = nil
	a.SetEscalation(nil)
	if blocked, _ := a.preToolScan("shell", deployCall); !blocked {
		t.Fatal("without an escalation prompt the block is final")
	}
}

func TestEscalation_ReaderModeAsksBeforeWrites(t *testing.T) {
	reg := tools.NewRegistry()
	if err := reg.Register(stubTool{name: "shell"}); err != nil {
		t.Fatal(err)
	}
	ledger, _ := security.NewLedger(filepath.Join(t.TempDir(), "p.jsonl"))
	a := &Agent{toolRegistry: reg}
	a.SetPermissionLedger(ledger)
	a.SetPrivilegeGate(security.NewPrivilegeGate(security.ModeReader))
	input := json.RawMessage(`{"command":"touch x"}`)

	if _, err := a.executeTool(context.Background(), "shell", input); !errors.Is(err, security.ErrWriteDenied) {
		t.Fatalf("reader mode without a prompt: err = %v, want ErrWriteDenied", err)
	}
	answer := EscalateOnce
	a.SetEscalation(func(_ context.Context, req EscalationRequest) EscalationDecision {
		if req.Kind != EscalationReaderMode {
			t.Errorf("kind = %q", req.Kind)
		}
		return answer
	})
	if _, err := a.executeTool(context.Background(), "shell", input); err != nil {
		t.Fatalf("allow once in reader mode: %v", err)
	}
	if a.PrivilegeMode() != security.ModeReader {
		t.Fatal("allow once must not leave reader mode")
	}
	answer = EscalateSession
	if _, err := a.executeTool(context.Background(), "shell", input); err != nil {
		t.Fatalf("allow for chat: %v", err)
	}
	if a.PrivilegeMode() != security.ModeWriter {
		t.Fatal("allow for this chat should switch to writer mode")
	}
	if e := ledger.Entries(); len(e) != 2 || e[0].Kind != EscalationReaderMode || e[1].Decision != "allow_session" {
		t.Fatalf("ledger = %+v", e)
	}
}

func TestApprovalLedgerRecordsUnattendedRefusals(t *testing.T) {
	ledger, _ := security.NewLedger(filepath.Join(t.TempDir(), "p.jsonl"))
	a := &Agent{autoMode: &AutoMode{Level: AutonomySafe}}
	a.SetPermissionLedger(ledger)
	if a.approvalCheck("shell", `{"command":"ls"}`, "medium") {
		t.Fatal("safe level with nobody to ask must refuse")
	}
	a.SetApprovalFunc(func(string, string, string) Approval { return Approval{Allow: true, Persist: true} })
	if !a.approvalCheck("fs", `{"action":"write"}`, "medium") {
		t.Fatal("approved call refused")
	}
	e := ledger.Entries()
	if len(e) != 2 || e[0].Decision != "deny" || e[0].Kind != "unattended" || e[1].Decision != "allow_session" || e[1].Kind != "approval" {
		t.Fatalf("ledger = %+v", e)
	}
}
