package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/memory"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rpcResultMap(t *testing.T, r Response) map[string]interface{} {
	t.Helper()
	require.Nil(t, r.Error)
	raw, err := json.Marshal(r.Result)
	require.NoError(t, err)
	var out map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func newModeTestAgent(t *testing.T) *agent.Agent {
	t.Helper()
	p := providers.NewMockProvider("mock", nil, func(providers.Request) (providers.Response, error) {
		return providers.Response{Content: "ok", Usage: providers.Usage{InputTokens: 100, OutputTokens: 20}}, nil
	})
	a := agent.New(agent.Config{Provider: p, Tools: tools.NewRegistry(), Tokenizer: tokenizer.NewEstimator(), Model: "priced-model", MaxTokens: 4096, SessionID: "s1"})
	t.Cleanup(a.Shutdown)
	return a
}

func TestModeGetAndSetForLiveSession(t *testing.T) {
	s, ts := newTestServer(t)
	a := newModeTestAgent(t)
	a.SetAutoMode("supervised")
	s.agents["s1"] = a

	got := rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.get", map[string]string{"session_id": "s1"})))
	assert.Equal(t, "supervised", got["level"])
	assert.Equal(t, false, got["planning"])
	assert.Equal(t, true, got["live"])

	got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.set", map[string]string{"mode": "plan", "session_id": "s1"})))
	assert.Equal(t, "plan", got["mode"])
	assert.Equal(t, true, got["planning"])
	assert.Equal(t, "safe", got["level"])
	assert.True(t, a.ModeState().Planning, "mode.set plan must make the live agent read-only")

	got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.get", map[string]string{"session_id": "s1"})))
	assert.Equal(t, true, got["planning"])

	got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.set", map[string]string{"mode": "build", "session_id": "s1"})))
	assert.Equal(t, false, got["planning"])
	assert.Equal(t, "supervised", got["level"])

	for _, mode := range []string{"safe", "yolo", "auto", "supervised"} {
		got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.set", map[string]string{"mode": mode, "session_id": "s1"})))
		assert.Equal(t, mode, got["level"], mode)
	}
}

func TestModeSetPendingAndGlobal(t *testing.T) {
	s, ts := newTestServer(t)

	got := rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.get", nil)))
	assert.Equal(t, "supervised", got["level"])
	assert.Equal(t, "build", got["mode"])
	assert.Equal(t, false, got["live"])

	got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.set", map[string]string{"mode": "plan", "session_id": "later"})))
	assert.Equal(t, false, got["live"])
	assert.Equal(t, true, got["planning"])
	s.mu.RLock()
	assert.Equal(t, "plan", s.pendingModeLocked("later"), "createAgent applies the pending mode")
	assert.Equal(t, "", s.pendingModeLocked("other"))
	s.mu.RUnlock()

	live := newModeTestAgent(t)
	s.agents["s1"] = live
	got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "mode.set", map[string]string{"mode": "plan"})))
	assert.Equal(t, true, got["planning"])
	assert.True(t, live.ModeState().Planning, "global plan applies to every live session")
	s.mu.RLock()
	assert.Equal(t, "plan", s.pendingModeLocked("new-session"))
	s.mu.RUnlock()
}

func TestModeSetRejectsUnknownAndReadonlyEscalation(t *testing.T) {
	s, ts := newTestServer(t)
	r := readRPCResponse(t, doRPC(t, ts, "mode.set", map[string]string{"mode": "acceptEdits"}))
	require.NotNil(t, r.Error)
	assert.Contains(t, r.Error.Message, "mode must be one of")

	s.cfg.Security.AutonomyLevel = "readonly"
	r = readRPCResponse(t, doRPC(t, ts, "mode.set", map[string]string{"mode": "yolo"}))
	require.NotNil(t, r.Error)
	assert.Contains(t, r.Error.Message, "read-only")
}

func TestConfigUpdateHandlesTUIKeys(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s, ts := newTestServer(t)
	s.cfg.Compaction.SoftTriggerPercent, s.cfg.Compaction.HardTriggerPercent = 50, 95

	patch := map[string]interface{}{"patch": map[string]interface{}{
		"agent":      map[string]interface{}{"max_output_tokens": 2048},
		"cost":       map[string]interface{}{"daily_limit": 5},
		"compaction": map[string]interface{}{"soft_trigger": 40, "hard_trigger": 90},
		"security":   map[string]interface{}{"autonomy_level": "yolo"},
	}}
	r := readRPCResponse(t, doRPC(t, ts, "config.update", patch))
	require.Nil(t, r.Error)
	assert.Equal(t, 2048, s.cfg.Agent.MaxOutputTokens)
	assert.Equal(t, 5.0, s.cfg.Cost.DailyLimitUSD)
	assert.Equal(t, 40, s.cfg.Compaction.SoftTriggerPercent)
	assert.Equal(t, 90, s.cfg.Compaction.HardTriggerPercent)
	assert.Equal(t, "yolo", s.cfg.Security.AutonomyLevel)

	got := rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "config.get", nil)))
	assert.EqualValues(t, 2048, got["agent"].(map[string]interface{})["max_output_tokens"])
	assert.EqualValues(t, 5, got["cost"].(map[string]interface{})["daily_limit"])
	assert.EqualValues(t, 40, got["compaction"].(map[string]interface{})["soft_trigger"])
	assert.EqualValues(t, 90, got["compaction"].(map[string]interface{})["hard_trigger"])

	// The TUI sends null for "unlimited" / "none".
	r = readRPCResponse(t, doRPC(t, ts, "config.update", map[string]interface{}{"patch": map[string]interface{}{
		"agent": map[string]interface{}{"max_output_tokens": nil},
		"cost":  map[string]interface{}{"daily_limit": nil},
	}}))
	require.Nil(t, r.Error)
	assert.Equal(t, 0, s.cfg.Agent.MaxOutputTokens)
	assert.Equal(t, 0.0, s.cfg.Cost.DailyLimitUSD)
}

func TestConfigUpdateRejectsInvalidTypedKeysWithoutPartialApply(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s, ts := newTestServer(t)
	s.cfg.Compaction.SoftTriggerPercent, s.cfg.Compaction.HardTriggerPercent = 50, 95
	cases := []map[string]interface{}{
		{"agent": map[string]interface{}{"max_output_tokens": 4096}, "cost": map[string]interface{}{"daily_limit": -1}},
		{"agent": map[string]interface{}{"max_output_tokens": 1.5}},
		{"compaction": map[string]interface{}{"soft_trigger": 120}},
		{"compaction": map[string]interface{}{"soft_trigger": 96}},
		{"security": map[string]interface{}{"autonomy_level": "acceptEdits"}},
		{"cost": map[string]interface{}{"daily_limit": "ten"}},
	}
	for i, patch := range cases {
		r := readRPCResponse(t, doRPC(t, ts, "config.update", map[string]interface{}{"patch": patch}))
		require.NotNil(t, r.Error, "case %d should be rejected", i)
		assert.Equal(t, InvalidParams, r.Error.Code)
	}
	assert.Equal(t, 0, s.cfg.Agent.MaxOutputTokens, "a rejected patch must not apply its valid keys")
	assert.Equal(t, 50, s.cfg.Compaction.SoftTriggerPercent)
	assert.Equal(t, "", s.cfg.Security.AutonomyLevel)
}

// fakeCostTracker is an in-memory cost.Tracker.
type fakeCostTracker struct {
	mu      sync.Mutex
	entries []cost.Entry
	failErr error
}

func (f *fakeCostTracker) Record(_ context.Context, e cost.Entry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, e)
	return nil
}

func (f *fakeCostTracker) sum(match func(cost.Entry) bool) (cost.CostSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return cost.CostSummary{}, f.failErr
	}
	var s cost.CostSummary
	for _, e := range f.entries {
		if match(e) {
			s.TotalUSD += e.CostUSD
			s.InputTokens += int64(e.InputTokens)
			s.OutputTokens += int64(e.OutputTokens)
			s.RequestCount++
		}
	}
	return s, nil
}

func (f *fakeCostTracker) SessionCost(_ context.Context, id string) (cost.CostSummary, error) {
	return f.sum(func(e cost.Entry) bool { return e.SessionID == id })
}
func (f *fakeCostTracker) DailyCost(context.Context) (cost.CostSummary, error) {
	return f.sum(func(cost.Entry) bool { return true })
}
func (f *fakeCostTracker) RollingCost(context.Context, time.Duration) (cost.CostSummary, error) {
	return f.sum(func(cost.Entry) bool { return true })
}
func (f *fakeCostTracker) CheckBudget(context.Context, string) (cost.BudgetStatus, error) {
	return cost.BudgetStatus{}, nil
}
func (f *fakeCostTracker) Usage(_ context.Context, opts cost.UsageOptions) (*cost.UsageReport, error) {
	summary, err := f.sum(func(e cost.Entry) bool { return opts.SessionID == "" || e.SessionID == opts.SessionID })
	if err != nil {
		return nil, err
	}
	return &cost.UsageReport{Summary: summary}, nil
}
func (f *fakeCostTracker) Close() error { return nil }

func pricedProvider() providers.Provider {
	return providers.NewMockProvider("mock", []providers.Model{{ID: "priced-model", CostIn: 10, CostOut: 30}}, func(providers.Request) (providers.Response, error) {
		return providers.Response{Content: "ok", Usage: providers.Usage{InputTokens: 100000, OutputTokens: 10000}}, nil
	})
}

func TestTurnCostLedgerRecordsChatTurnsAndSessionUsage(t *testing.T) {
	s, ts := newTestServer(t)
	tracker := &fakeCostTracker{}
	s.costTracker = tracker
	prov := pricedProvider()
	a := agent.New(agent.Config{Provider: prov, Tools: tools.NewRegistry(), Tokenizer: tokenizer.NewEstimator(), Model: "priced-model", MaxTokens: 4096, SessionID: "s1"})
	t.Cleanup(a.Shutdown)
	a.SetSpendLedger(&turnCostLedger{s: s, tracker: tracker, sessionID: "s1", provider: "mock", prov: prov, model: a.Model})

	_, err := a.Run(context.Background(), "hello")
	require.NoError(t, err)
	require.Len(t, tracker.entries, 1)
	e := tracker.entries[0]
	assert.Equal(t, "s1", e.SessionID)
	assert.Equal(t, "priced-model", e.Model)
	assert.Equal(t, turnCostTaskID, e.TaskID)
	assert.InDelta(t, 1.3, e.CostUSD, 1e-9) // 100k in * $10/M + 10k out * $30/M

	got := rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "session.usage", map[string]string{"session_id": "s1"})))
	summary := got["report"].(map[string]interface{})["summary"].(map[string]interface{})
	assert.EqualValues(t, 100000, summary["input_tokens"])
	assert.InDelta(t, 1.3, summary["total_usd"], 1e-9)
}

func TestTurnCostLedgerEnforcesDailyLimit(t *testing.T) {
	s, _ := newTestServer(t)
	tracker := &fakeCostTracker{}
	prov := pricedProvider()
	model := "priced-model"
	ledger := &turnCostLedger{s: s, tracker: tracker, sessionID: "s1", provider: "mock", prov: prov, model: func() string { return model }}

	// No limits configured: no tracker queries, never refuses.
	tracker.failErr = errors.New("db down")
	require.NoError(t, ledger.Check(context.Background()))
	tracker.failErr = nil

	s.cfg.Cost.DailyLimitUSD = 2
	require.NoError(t, ledger.Check(context.Background()))
	require.NoError(t, tracker.Record(context.Background(), cost.Entry{SessionID: "other", CostUSD: 2.5}))
	err := ledger.Check(context.Background())
	require.ErrorIs(t, err, cost.ErrDailyLimitExceeded)
	assert.Contains(t, err.Error(), "cost.daily_limit_usd")

	// A refused turn never reaches the provider.
	a := agent.New(agent.Config{Provider: prov, Tools: tools.NewRegistry(), Tokenizer: tokenizer.NewEstimator(), Model: model, MaxTokens: 4096, SessionID: "s1"})
	t.Cleanup(a.Shutdown)
	a.SetSpendLedger(ledger)
	_, err = a.Run(context.Background(), "hello")
	require.ErrorIs(t, err, cost.ErrDailyLimitExceeded)

	// Raising the limit through config applies to the next call.
	s.cfg.Cost.DailyLimitUSD = 10
	require.NoError(t, ledger.Check(context.Background()))

	// An unpriced model cannot be held to a dollar limit.
	model = "mystery-model"
	err = ledger.Check(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no pricing")

	// Tracker failures with limits set fail closed with a clear message.
	model = "priced-model"
	tracker.failErr = errors.New("db down")
	err = ledger.Check(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot check the configured spending limits")
}

// mapMemoryStore is an in-memory memory.Store.
type mapMemoryStore struct {
	mu   sync.Mutex
	next int
	byID map[string]memory.Memory
}

func (m *mapMemoryStore) Store(_ context.Context, mem *memory.Memory) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.byID == nil {
		m.byID = map[string]memory.Memory{}
	}
	m.next++
	mem.ID = fmt.Sprintf("m%d", m.next)
	m.byID[mem.ID] = *mem
	return nil
}
func (m *mapMemoryStore) Retrieve(_ context.Context, q memory.Query) (*memory.SearchResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	res := &memory.SearchResult{}
	for _, mem := range m.byID {
		if strings.Contains(mem.Content, q.Content) {
			res.Memories = append(res.Memories, mem)
		}
	}
	res.Total = len(res.Memories)
	return res, nil
}
func (m *mapMemoryStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byID, id)
	return nil
}
func (m *mapMemoryStore) Get(_ context.Context, id string) (*memory.Memory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mem, ok := m.byID[id]
	if !ok {
		return nil, memory.ErrNotFound
	}
	return &mem, nil
}
func (m *mapMemoryStore) List(context.Context, memory.ListOptions) ([]memory.Memory, error) {
	return nil, nil
}

func TestMemoryToolsRegisteredForSessions(t *testing.T) {
	s, _ := newTestServer(t)
	reg := tools.NewRegistry()
	// Without a database the tools stay absent (nothing to back them).
	require.NoError(t, s.registerMemoryTools(reg, nil, ""))
	assert.False(t, reg.Has("memory_remember"))

	orch := memory.NewOrchestrator(&mapMemoryStore{}, nil, "")
	require.NoError(t, registerMemoryToolSet(reg, orch))
	require.NoError(t, registerMemoryToolSet(reg, orch), "re-registering must be a no-op")
	for _, name := range []string{"memory_remember", "memory_recall", "memory_forget"} {
		assert.True(t, reg.Has(name), name)
	}

	remember, err := reg.Get("memory_remember")
	require.NoError(t, err)
	_, err = remember.Execute(context.Background(), json.RawMessage(`{"content":"the deploy key lives in vault"}`))
	require.NoError(t, err)
	recall, err := reg.Get("memory_recall")
	require.NoError(t, err)
	out, err := recall.Execute(context.Background(), json.RawMessage(`{"query":"deploy key"}`))
	require.NoError(t, err)
	assert.Contains(t, string(out), "the deploy key lives in vault")
}
