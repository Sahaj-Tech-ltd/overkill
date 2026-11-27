package api

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeGoals struct {
	mu    sync.Mutex
	goals map[string]*agent.Goal
}

func (f *fakeGoals) Get(_ context.Context, id string) (*agent.Goal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g := f.goals[id]; g != nil {
		c := *g
		return &c, nil
	}
	return nil, nil
}
func (f *fakeGoals) set(id string, active bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.goals[id]
	if g == nil {
		return errors.New("goal: no goal set for session " + id)
	}
	g.Active = active
	return nil
}
func (f *fakeGoals) Pause(_ context.Context, id string) error  { return f.set(id, false) }
func (f *fakeGoals) Resume(_ context.Context, id string) error { return f.set(id, true) }
func (f *fakeGoals) Clear(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.goals, id)
	return nil
}

func TestGoalControls(t *testing.T) {
	s, ts := newTestServer(t)
	sess := session.NewSession(t.TempDir())
	s.sessionStore.(*mockSessionStore).sessions[sess.ID] = sess
	call := func(method string) Response {
		return readRPCResponse(t, doRPC(t, ts, method, map[string]string{"session_id": sess.ID}))
	}

	r := call("goal.pause")
	require.NotNil(t, r.Error)
	assert.Contains(t, r.Error.Message, "unavailable")

	goals := &fakeGoals{goals: map[string]*agent.Goal{}}
	s.goalControls = goals
	r = call("goal.pause")
	require.NotNil(t, r.Error)
	assert.Equal(t, InvalidParams, r.Error.Code)
	assert.Contains(t, r.Error.Message, "no goal")

	goals.goals[sess.ID] = &agent.Goal{Text: "ship it", Active: true, TokenBudget: 100, TokensUsed: 5}
	got := rpcResultMap(t, call("goal.pause"))
	goal := got["goal"].(map[string]interface{})
	assert.Equal(t, false, goal["active"])
	assert.Equal(t, "paused", goal["status"])
	assert.Equal(t, "ship it", goal["objective"])

	got = rpcResultMap(t, call("goal.resume"))
	goal = got["goal"].(map[string]interface{})
	assert.Equal(t, true, goal["active"])
	assert.Equal(t, "active", goal["status"])

	// Refused while a turn holds the session, like /goal's busy guard.
	release, err := s.beginSessionOperation(sess.ID)
	require.NoError(t, err)
	r = call("goal.clear")
	release()
	require.NotNil(t, r.Error)
	assert.Contains(t, r.Error.Message, "turn is running")

	got = rpcResultMap(t, call("goal.clear"))
	assert.Nil(t, got["goal"])
	assert.Equal(t, true, got["cleared"])
	got = rpcResultMap(t, call("goal.clear"))
	assert.Equal(t, false, got["cleared"], "clearing twice is harmless")

	// Unknown chats are rejected (the code depends on the store's not-found error).
	r = readRPCResponse(t, doRPC(t, ts, "goal.resume", map[string]string{"session_id": "missing"}))
	require.NotNil(t, r.Error)
	r = readRPCResponse(t, doRPC(t, ts, "goal.resume", map[string]string{"session_id": "../x"}))
	require.NotNil(t, r.Error)
	assert.Equal(t, InvalidParams, r.Error.Code)
}
