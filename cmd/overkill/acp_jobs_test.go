package main

import (
	"context"
	"errors"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/acp"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
)

type fakeJobSender struct {
	id     string
	events []acp.AgentEvent
	got    string
}

func (f *fakeJobSender) StreamACP(_ context.Context, input string) (<-chan acp.AgentEvent, error) {
	f.got = input
	ch := make(chan acp.AgentEvent, len(f.events))
	for _, ev := range f.events {
		ch <- ev
	}
	close(ch)
	return ch, nil
}
func (f *fakeJobSender) Model() string     { return "m" }
func (f *fakeJobSender) SessionID() string { return f.id }

func TestACPJobRunnerRunsIntentAndRecordsSession(t *testing.T) {
	sender := &fakeJobSender{id: "sess-1", events: []acp.AgentEvent{{Type: acp.AgentEventToken, Content: "hi"}, {Type: acp.AgentEventDone}}}
	var recorded [2]string
	run := acpJobRunner(func(_ context.Context, id string) (acp.Sender, error) {
		if id != "" {
			t.Fatalf("resolve got session %q, want new session", id)
		}
		return sender, nil
	}, func(_ context.Context, jobID, sessionID string) error {
		recorded = [2]string{jobID, sessionID}
		return nil
	})
	job := daemon.NewJob("write the release notes", "", "", "")
	if err := run(context.Background(), job); err != nil {
		t.Fatalf("run: %v", err)
	}
	if sender.got != "write the release notes" {
		t.Fatalf("intent = %q", sender.got)
	}
	if recorded != [2]string{job.ID, "sess-1"} {
		t.Fatalf("recorded = %v", recorded)
	}
}

func TestACPJobRunnerFailsOnTurnError(t *testing.T) {
	sender := &fakeJobSender{id: "s", events: []acp.AgentEvent{{Type: acp.AgentEventError, Error: errors.New("provider down")}}}
	run := acpJobRunner(func(context.Context, string) (acp.Sender, error) { return sender, nil }, nil)
	err := run(context.Background(), daemon.NewJob("x", "", "", ""))
	if err == nil || err.Error() != "provider down" {
		t.Fatalf("err = %v, want provider down", err)
	}
}

func TestACPJobRunnerResolveError(t *testing.T) {
	run := acpJobRunner(func(context.Context, string) (acp.Sender, error) { return nil, errors.New("no db") }, nil)
	if err := run(context.Background(), daemon.NewJob("x", "", "", "")); err == nil {
		t.Fatal("want error")
	}
}

func TestACPJobWorkersDefault(t *testing.T) {
	if got := acpJobWorkers(nil); got != 1 {
		t.Fatalf("nil cfg = %d", got)
	}
	c := &config.Config{}
	c.ACP.JobWorkers = 3
	if got := acpJobWorkers(c); got != 3 {
		t.Fatalf("got %d", got)
	}
}
