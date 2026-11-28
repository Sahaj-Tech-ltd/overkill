package childruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
)

func contractManager(t *testing.T, dir string, provider providers.Provider) *subagent.Manager {
	t.Helper()
	m := subagent.NewManager(subagent.Config{})
	m.SetDefaultWorkdir(dir)
	m.SetWorkdirDriverFactory(func(c *subagent.Contract, workdir string) (subagent.StepDriver, error) {
		return testFactory(dir, provider).BuildContractDriver(c, workdir, ContractOptions{FileState: m.FileState()})
	})
	return m
}

func waitContract(t *testing.T, m *subagent.Manager, id string) *subagent.FinalReport {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rep, err := m.AutonomousWait(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestContractChildWritesInScopeAndPassesAcceptance(t *testing.T) {
	dir := canonicalDir(t)
	provider := &scriptedProvider{complete: func(_ context.Context, req providers.Request, step int) (providers.Response, error) {
		if step == 1 {
			if len(req.Tools) != 2 {
				t.Errorf("contract child should get fs and patch, got %d tools", len(req.Tools))
			}
			return call("fs", map[string]any{"action": "write", "path": "out/result.txt", "content": "ok\n"}), nil
		}
		return providers.Response{Content: "Wrote out/result.txt."}, nil
	}}
	m := contractManager(t, dir, provider)
	c := &subagent.Contract{ID: "c1", Goal: "write the result", Scope: []string{"out"}, ExpectedOutputs: []subagent.Output{{Kind: subagent.OutFile, Spec: "out/result.txt"}}}
	if _, err := os.Stat(filepath.Join(dir, "out")); !os.IsNotExist(err) {
		t.Fatal("precondition")
	}
	id, err := m.SpawnFromFactory(context.Background(), c, "")
	if err != nil {
		t.Fatal(err)
	}
	rep := waitContract(t, m, id)
	if rep.Status != "completed" {
		t.Fatalf("report = %+v", rep)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "out", "result.txt")); err != nil || string(data) != "ok\n" {
		t.Fatalf("file not written: %q %v", data, err)
	}
	if writes := m.FileState().WritesByTask("c1"); len(writes) != 1 {
		t.Fatalf("contract write not tracked: %v", writes)
	}
	if c.Budget.Steps == 0 {
		t.Fatal("default step budget not applied")
	}
}

func TestContractChildScopeViolationEndsRun(t *testing.T) {
	dir := canonicalDir(t)
	provider := &scriptedProvider{complete: func(_ context.Context, req providers.Request, step int) (providers.Response, error) {
		if step == 1 {
			return call("fs", map[string]any{"action": "write", "path": "secret.txt", "content": "nope"}), nil
		}
		return providers.Response{Content: "tried"}, nil
	}}
	m := contractManager(t, dir, provider)
	c := &subagent.Contract{ID: "c2", Goal: "stay in scope", Scope: []string{"allowed"}, ExpectedOutputs: []subagent.Output{{Kind: subagent.OutFile, Spec: "allowed/x.txt"}}}
	id, err := m.SpawnFromFactory(context.Background(), c, "")
	if err != nil {
		t.Fatal(err)
	}
	rep := waitContract(t, m, id)
	if rep.Status != "violated" || len(rep.Violations) == 0 || rep.Violations[0].Criterion != "scope" {
		t.Fatalf("report = %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, "secret.txt")); !os.IsNotExist(err) {
		t.Fatal("out-of-scope write must be denied")
	}
}

func TestContractBehaviorOutputVerifiedByAcceptance(t *testing.T) {
	dir := canonicalDir(t)
	provider := &scriptedProvider{complete: func(_ context.Context, req providers.Request, step int) (providers.Response, error) {
		if step == 1 {
			return call("fs", map[string]any{"action": "write", "path": "flag", "content": "1"}), nil
		}
		return providers.Response{Content: "done"}, nil
	}}
	var ran []string
	m := subagent.NewManager(subagent.Config{})
	m.SetDefaultWorkdir(dir)
	m.SetWorkdirDriverFactory(func(c *subagent.Contract, workdir string) (subagent.StepDriver, error) {
		return testFactory(dir, provider).BuildContractDriver(c, workdir, ContractOptions{Acceptance: func(_ context.Context, cmd string, _ time.Duration, wd string) (int, string, string, error) {
			ran = append(ran, cmd)
			if _, err := os.Stat(filepath.Join(wd, "flag")); err != nil {
				return 1, "", "no flag", nil
			}
			return 0, "ok", "", nil
		}})
	})
	c := &subagent.Contract{ID: "c3", Goal: "set the flag", ExpectedOutputs: []subagent.Output{{Kind: subagent.OutBehavior, Spec: "flag-set"}}, Acceptance: []subagent.AcceptanceCheck{{Name: "flag-set", Cmd: "test -f flag"}}}
	id, err := m.SpawnFromFactory(context.Background(), c, "")
	if err != nil {
		t.Fatal(err)
	}
	rep := waitContract(t, m, id)
	// The final acceptance pass uses the manager's default runner (real
	// shell); the behavior output itself must have been satisfied through
	// the driver's acceptance check.
	if len(ran) == 0 || ran[0] != "test -f flag" {
		t.Fatalf("acceptance check not used to verify the behavior output: %v (report %+v)", ran, rep)
	}
	if len(rep.Outputs) != 1 || !rep.Outputs[0].Satisfied {
		t.Fatalf("behavior output not satisfied: %+v", rep)
	}
}

func TestContractWorkdirMustStayInWorkspace(t *testing.T) {
	dir := canonicalDir(t)
	other := canonicalDir(t)
	c := &subagent.Contract{ID: "c4", Goal: "g", ExpectedOutputs: []subagent.Output{{Kind: subagent.OutFile, Spec: "x"}}}
	_, err := testFactory(dir, &scriptedProvider{}).BuildContractDriver(c, other, ContractOptions{})
	if err == nil || !strings.Contains(err.Error(), "outside the session workspace") {
		t.Fatalf("expected workspace error, got %v", err)
	}
	ro := testFactory(dir, &scriptedProvider{})
	ro.ReadOnly = true
	if _, err := ro.BuildContractDriver(c, "", ContractOptions{}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only refusal, got %v", err)
	}
}
