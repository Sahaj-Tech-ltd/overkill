package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plan"
)

// The per-turn intent check reads the session plan and goal, finds the
// forbidden dependency, writes one alert and shows up in exclusives.status.
func TestIntentDriftCheckAlertsAndReports(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module x\n\nrequire modernc.org/sqlite v1.29.0\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("Keep it small.\n"), 0o644))

	s := funServer("subtle")
	s.ConfigureExclusives(ExclusivesHost{Home: home})
	s.mu.RLock()
	rt := s.funRT()
	s.mu.RUnlock()
	done := make(chan struct{}, 4)
	rt.intent.mu.Lock()
	rt.intent.done = func() { done <- struct{}{} }
	rt.intent.mu.Unlock()

	in := intentInputs{
		sessionID: "s1", workspace: ws, home: home, cfg: config.DefaultDriftConfig(),
		goal: func(context.Context, string) (*agent.Goal, error) {
			return &agent.Goal{Text: "Ship the API on Postgres."}, nil
		},
		plan: func(context.Context, string) (*plan.Plan, error) {
			return &plan.Plan{SessionID: "s1", Title: "Storage", Items: []plan.Item{{Text: "No SQLite anywhere"}}}, nil
		},
	}
	rt.intent.checkIntentAsync(in)
	<-done

	checks, last, lastErr, alerted := rt.intent.snapshot()
	require.Empty(t, lastErr)
	require.Equal(t, 1, checks)
	require.Equal(t, 1, alerted)
	require.Len(t, last.Divergences, 1)
	require.Equal(t, "plan", last.Divergences[0].Commitment.Source)

	raw, err := os.ReadFile(filepath.Join(home, "alerts", "alerts.json"))
	require.NoError(t, err)
	var alerts []map[string]any
	require.NoError(t, json.Unmarshal(raw, &alerts))
	require.Len(t, alerts, 1)
	require.Equal(t, "intent_drift", alerts[0]["type"])
	require.Contains(t, alerts[0]["message"], "modernc.org/sqlite (go.mod:3)")

	reason := exclusivesByID(t, s)["diagnostics.drift"]["reason"].(string)
	require.Contains(t, reason, "1 checks so far, 1 alerts")
	require.Contains(t, reason, "modernc.org/sqlite")

	// The same divergence is not alerted twice.
	rt.intent.checkIntentAsync(in)
	<-done
	_, _, _, alerted = rt.intent.snapshot()
	require.Equal(t, 1, alerted)

	// Switched off: nothing runs.
	off := in
	off.cfg.IntentEnabled = false
	rt.intent.checkIntentAsync(off)
	checks, _, _, _ = rt.intent.snapshot()
	require.Equal(t, 2, checks)
}

// config.update drift.intent_enabled reaches sessions that captured the
// [drift] section before the change, both ways.
func TestIntentDriftSwitchAppliesToRunningSessions(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module x\n"), 0o644))
	s := funServer("subtle")
	s.ConfigureExclusives(ExclusivesHost{Home: home})
	s.mu.RLock()
	rt := s.funRT()
	s.mu.RUnlock()
	done := make(chan struct{}, 4)
	rt.intent.mu.Lock()
	rt.intent.done = func() { done <- struct{}{} }
	rt.intent.mu.Unlock()
	in := intentInputs{sessionID: "s1", workspace: ws, home: home, cfg: config.DefaultDriftConfig()}

	_, rpcErr := s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"drift":{"intent_enabled":false}}}`))
	require.Nil(t, rpcErr)
	rt.intent.checkIntentAsync(in) // captured IntentEnabled=true, switched off live
	checks, _, _, _ := rt.intent.snapshot()
	require.Equal(t, 0, checks)

	_, rpcErr = s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"drift":{"intent_enabled":true}}}`))
	require.Nil(t, rpcErr)
	off := in
	off.cfg.IntentEnabled = false // captured off, switched on live
	rt.intent.checkIntentAsync(off)
	<-done
	checks, _, _, _ = rt.intent.snapshot()
	require.Equal(t, 1, checks)
}
