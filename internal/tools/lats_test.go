package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type fakeRacer struct {
	req LATSRaceRequest
}

func (f *fakeRacer) StartRace(req LATSRaceRequest) (string, error) { f.req = req; return "race-1", nil }
func (f *fakeRacer) WaitRace(ctx context.Context, id string) (any, error) {
	return map[string]any{"id": id, "status": "finished", "winner": "b1"}, nil
}
func (f *fakeRacer) RaceStatus(id string) (any, bool) {
	return map[string]any{"id": id, "status": "running"}, id == "race-1"
}

func TestLATSRaceToolStartsWaitsAndPolls(t *testing.T) {
	racer := &fakeRacer{}
	tool := NewLATSRaceTool(racer)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"task":"fix it","branches":3,"approaches":["a"]}`))
	if err != nil || !strings.Contains(string(out), `"winner":"b1"`) {
		t.Fatalf("out=%s err=%v", out, err)
	}
	if racer.req.Task != "fix it" || racer.req.Branches != 3 || len(racer.req.Approaches) != 1 {
		t.Fatalf("request = %+v", racer.req)
	}
	out, _ = tool.Execute(context.Background(), json.RawMessage(`{"task":"x","wait":false}`))
	if !strings.Contains(string(out), `"race_id":"race-1"`) {
		t.Fatalf("no-wait out = %s", out)
	}
	out, _ = tool.Execute(context.Background(), json.RawMessage(`{"race_id":"race-1"}`))
	if !strings.Contains(string(out), `"running"`) {
		t.Fatalf("status out = %s", out)
	}
	out, _ = tool.Execute(context.Background(), json.RawMessage(`{}`))
	if !strings.Contains(string(out), "task is required") {
		t.Fatalf("empty out = %s", out)
	}
}

func TestFactoryRegistersLATSOnlyWithRacer(t *testing.T) {
	if NewDefaultRegistry(FactoryDeps{CWD: t.TempDir()}).Has("lats_race") {
		t.Fatal("lats_race without racer")
	}
	if !NewDefaultRegistry(FactoryDeps{CWD: t.TempDir(), LATSRacer: &fakeRacer{}}).Has("lats_race") {
		t.Fatal("lats_race missing")
	}
}
