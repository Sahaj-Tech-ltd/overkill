package api

import (
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setModelServer(t *testing.T) (*Server, string, func(method string, params any) Response) {
	t.Helper()
	s, ts := newTestServer(t)
	s.cfg.Providers = []config.ProviderConfig{
		{Name: "openai", Type: "openai", APIKey: "fixture-only", BaseURL: "http://127.0.0.1:1"},
		{Name: "other", Type: "openai", APIKey: "fixture-only", BaseURL: "http://127.0.0.1:1", Models: []config.ModelConfig{
			{ID: "big", ContextWindow: 200000, CostIn: 1, CostOut: 2},
			{ID: "broken", ContextWindow: 1000, MaxOutputTokens: 4000},
		}},
	}
	sess := session.NewSession(t.TempDir())
	sess.Provider, sess.Model = "openai", "gpt-5"
	s.sessionStore.(*mockSessionStore).sessions[sess.ID] = sess
	call := func(method string, params any) Response { return readRPCResponse(t, doRPC(t, ts, method, params)) }
	return s, sess.ID, call
}

func TestSessionSetModelSwitchesLiveAgentAndPersists(t *testing.T) {
	s, id, call := setModelServer(t)
	a := newModeTestAgent(t)
	a.SetSessionID(id)
	tracker := &fakeCostTracker{}
	ledger := &turnCostLedger{s: s, tracker: tracker, sessionID: id, provider: "openai", model: a.Model}
	a.SetSpendLedger(ledger)
	s.agents[id] = a

	got := rpcResultMap(t, call("session.set_model", map[string]string{"session_id": id, "model": "gpt-5-mini"}))
	assert.Equal(t, "openai", got["provider"], "provider defaults to the chat's own")
	assert.Equal(t, "gpt-5-mini", got["model"])
	assert.Equal(t, true, got["live"])
	assert.Equal(t, "gpt-5-mini", a.Model())

	got = rpcResultMap(t, call("session.set_model", map[string]string{"session_id": id, "provider": "other", "model": "big"}))
	assert.Equal(t, "other", got["provider"])
	assert.Equal(t, "big", a.Model())
	name, prov := ledger.currentProvider()
	assert.Equal(t, "other", name, "cost records follow the new provider")
	require.NotNil(t, prov)
	_, priced := ledger.price("big", providers.Usage{InputTokens: 1000, OutputTokens: 1000})
	assert.True(t, priced, "pricing comes from the new provider's models")

	stored := s.sessionStore.(*mockSessionStore).sessions[id]
	assert.Equal(t, "other", stored.Provider)
	assert.Equal(t, "big", stored.Model)
}

func TestSessionSetModelForUnloadedChatOnlyPersists(t *testing.T) {
	s, id, call := setModelServer(t)
	got := rpcResultMap(t, call("session.set_model", map[string]string{"session_id": id, "provider": "other", "model": "big"}))
	assert.Equal(t, false, got["live"])
	stored := s.sessionStore.(*mockSessionStore).sessions[id]
	assert.Equal(t, "big", stored.Model, "createAgent starts the chat on the saved model")
	assert.Equal(t, "other", stored.Provider)
}

func TestSessionSetModelValidatesAndRefusesDuringTurn(t *testing.T) {
	s, id, call := setModelServer(t)
	for _, params := range []map[string]string{
		{"session_id": id},
		{"session_id": id, "model": "has space"},
		{"session_id": id, "model": "big", "provider": "missing"},
		{"session_id": id, "model": "broken", "provider": "other"},
		{"model": "big"},
	} {
		r := call("session.set_model", params)
		require.NotNil(t, r.Error, "%v should be rejected", params)
		assert.Equal(t, InvalidParams, r.Error.Code, "%v", params)
	}
	// Unknown chats are rejected (the code depends on the store's not-found error).
	require.NotNil(t, call("session.set_model", map[string]string{"session_id": "nope", "model": "big"}).Error)
	stored := s.sessionStore.(*mockSessionStore).sessions[id]
	assert.Equal(t, "gpt-5", stored.Model, "rejected switches change nothing")

	// A turn in progress holds the session operation: the switch is refused.
	a := newModeTestAgent(t)
	s.agents[id] = a
	release, err := s.beginSessionOperation(id)
	require.NoError(t, err)
	r := call("session.set_model", map[string]string{"session_id": id, "model": "gpt-5-mini"})
	release()
	require.NotNil(t, r.Error)
	assert.Equal(t, InvalidRequest, r.Error.Code)
	assert.Contains(t, r.Error.Message, "turn is running")
	assert.Equal(t, "priced-model", a.Model())
}
