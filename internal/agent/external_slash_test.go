package agent

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

func TestExternalSlashHandlerRunAndStream(t *testing.T) {
	p := &mockProvider{}
	a := newTestAgent(p, nil, nil, nil)
	defer a.Shutdown()
	var mu sync.Mutex
	var calls []string
	a.SetExternalSlashHandler(func(_ context.Context, name, args string) (string, bool) {
		mu.Lock()
		calls = append(calls, name+"|"+args)
		mu.Unlock()
		if name != "ping" {
			return "", false
		}
		return "pong " + args, true
	})
	var events []string
	a.SetEventFn(func(event string, payload map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		if event == "user_message" {
			events = append(events, payload["content"].(string))
		}
	})

	res, err := a.Run(context.Background(), "/Ping  hello there")
	if err != nil {
		t.Fatal(err)
	}
	if res.Response != "pong hello there" {
		t.Fatalf("Run response = %q", res.Response)
	}

	ch, err := a.Stream(context.Background(), "/ping x")
	if err != nil {
		t.Fatal(err)
	}
	var final string
	for ev := range ch {
		if ev.Type == EventDone && ev.Result != nil {
			final = ev.Result.Response
		}
	}
	if final != "pong x" {
		t.Fatalf("Stream response = %q", final)
	}

	// Unknown to the handler: falls through to the model.
	res, err = a.Run(context.Background(), "/unknown thing")
	if err != nil {
		t.Fatal(err)
	}
	if res.Response != "default response" {
		t.Fatalf("unhandled slash did not reach the model: %+v", res)
	}

	// Built-in commands and paths never reach the handler.
	mu.Lock()
	calls = nil
	mu.Unlock()
	if _, handled := a.handleExternalSlash(context.Background(), "/yolo"); handled {
		t.Fatal("built-in command routed to plugins")
	}
	if _, handled := a.handleExternalSlash(context.Background(), "/usr/bin/env"); handled {
		t.Fatal("path routed to plugins")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 0 {
		t.Fatalf("handler called for built-in/path input: %v", calls)
	}
	if len(events) < 3 {
		t.Fatalf("user_message events = %v", events)
	}
}

func TestExternalSlashHandlerPanicIsContained(t *testing.T) {
	a := newTestAgent(&mockProvider{}, nil, nil, nil)
	defer a.Shutdown()
	a.SetExternalSlashHandler(func(context.Context, string, string) (string, bool) { panic("boom") })
	if _, handled := a.handleExternalSlash(context.Background(), "/x"); handled {
		t.Fatal("panicking handler reported handled")
	}
}

type riskTool struct{ risk string }

func (riskTool) Name() string { return "plugin:p:t" }
func (riskTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}
func (r riskTool) RiskLevel() string { return r.risk }

func TestDeclaredToolRiskOverridesClassifier(t *testing.T) {
	reg := tools.NewRegistry()
	if err := reg.Register(riskTool{risk: "high"}); err != nil {
		t.Fatal(err)
	}
	a := newTestAgent(&mockProvider{}, reg, nil, nil)
	defer a.Shutdown()
	got, ok := a.declaredToolRisk("plugin:p:t")
	if !ok || got != "high" {
		t.Fatalf("declared risk = %q %v", got, ok)
	}
	if riskRank("high") <= riskRank("medium") || riskRank("low") >= riskRank("medium") {
		t.Fatal("risk ranking out of order")
	}
	if _, ok := a.declaredToolRisk("missing"); ok {
		t.Fatal("unregistered tool has a declared risk")
	}
}
