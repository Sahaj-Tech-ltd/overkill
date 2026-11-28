package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDriftCheckCommandAlertsOnce(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module x\n\nrequire modernc.org/sqlite v1.29.0\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("Decisions:\n- No SQLite; Postgres only.\n"), 0o644))

	run := func() map[string]any {
		var out bytes.Buffer
		driftCheckCmd.SetOut(&out)
		driftCheckCmd.SetContext(context.Background())
		require.NoError(t, driftCheckCmd.RunE(driftCheckCmd, nil))
		var got map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &got), out.String())
		return got
	}
	driftWorkspace, driftAlert, driftJSON = ws, true, true
	t.Cleanup(func() { driftWorkspace, driftAlert, driftJSON = "", false, false })

	got := run()
	require.EqualValues(t, 1, got["alerted"])
	report := got["report"].(map[string]any)
	divs := report["divergences"].([]any)
	require.Len(t, divs, 1)
	require.Equal(t, "sqlite", divs[0].(map[string]any)["term"])

	unread, err := listAlerts(filepath.Join(home, "alerts"), true)
	require.NoError(t, err)
	require.Len(t, unread, 1)
	require.Equal(t, "intent_drift", string(unread[0].Type))

	require.EqualValues(t, 0, run()["alerted"], "a divergence is alerted once")
}
