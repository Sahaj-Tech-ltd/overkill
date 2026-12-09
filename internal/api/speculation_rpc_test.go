package api

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/speculation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func speculationResult(t *testing.T, r Response) SpeculationNextResult {
	t.Helper()
	require.Nil(t, r.Error)
	raw, _ := json.Marshal(r.Result)
	var out SpeculationNextResult
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func TestSpeculationNextWaitsForTheRunningPrediction(t *testing.T) {
	s, ts := newTestServer(t)
	a := agent.New(agent.Config{SessionID: "s1", Tools: tools.NewRegistry(), Model: "fixture"})
	release := make(chan struct{})
	engine := speculation.NewEngine()
	engine.MaxDuration = 5 * time.Second
	engine.OnSpeculate = func(ctx context.Context) (*speculation.Result, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &speculation.Result{Summary: "Run the tests"}, nil
	}
	a.SetSpeculation(engine)
	s.agents["s1"] = a
	engine.Start() // what the agent does after a turn

	go func() { time.Sleep(150 * time.Millisecond); close(release) }()
	got := speculationResult(t, readRPCResponse(t, doRPC(t, ts, "speculation.next", map[string]any{"session_id": "s1"})))
	assert.True(t, got.Available)
	assert.Equal(t, "ready", got.State)
	assert.Equal(t, "Run the tests", got.Summary)
}

func TestSpeculationNextReportsDiscardedAndUnavailable(t *testing.T) {
	s, ts := newTestServer(t)
	// No live agent for the session.
	got := speculationResult(t, readRPCResponse(t, doRPC(t, ts, "speculation.next", map[string]any{"session_id": "nope"})))
	assert.False(t, got.Available)

	// Feature flag off: the engine's callback fails and the cycle is discarded.
	a := agent.New(agent.Config{SessionID: "s2", Tools: tools.NewRegistry(), Model: "fixture"})
	engine := speculation.NewEngine()
	engine.OnSpeculate = func(context.Context) (*speculation.Result, error) { return nil, errors.New("flag off") }
	a.SetSpeculation(engine)
	s.agents["s2"] = a
	engine.Start()
	got = speculationResult(t, readRPCResponse(t, doRPC(t, ts, "speculation.next", map[string]any{"session_id": "s2"})))
	assert.True(t, got.Available)
	assert.Equal(t, "discarded", got.State)
	assert.Empty(t, got.Summary)

	r := readRPCResponse(t, doRPC(t, ts, "speculation.next", map[string]any{"session_id": "s2", "wait_ms": -1}))
	require.NotNil(t, r.Error)
	assert.Equal(t, InvalidParams, r.Error.Code)
	r = readRPCResponse(t, doRPC(t, ts, "speculation.next", map[string]any{}))
	require.NotNil(t, r.Error)
}

func TestSpeculationNextHonoursAShortWait(t *testing.T) {
	s, ts := newTestServer(t)
	a := agent.New(agent.Config{SessionID: "s3", Tools: tools.NewRegistry(), Model: "fixture"})
	engine := speculation.NewEngine()
	engine.MaxDuration = 5 * time.Second
	engine.OnSpeculate = func(ctx context.Context) (*speculation.Result, error) { <-ctx.Done(); return nil, ctx.Err() }
	a.SetSpeculation(engine)
	s.agents["s3"] = a
	engine.Start()
	t.Cleanup(engine.Discard)
	started := time.Now()
	got := speculationResult(t, readRPCResponse(t, doRPC(t, ts, "speculation.next", map[string]any{"session_id": "s3", "wait_ms": 50})))
	assert.Equal(t, "running", got.State)
	assert.Less(t, time.Since(started), 2*time.Second)
}
