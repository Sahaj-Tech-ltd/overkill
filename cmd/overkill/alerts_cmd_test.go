package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/stretchr/testify/require"
)

func TestAlertsListAndAck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	store := journal.NewAlertStore(filepath.Join(home, "alerts"))
	require.NoError(t, store.Create(journal.AlertTaskCompleted, "first", "s1"))
	require.NoError(t, store.Create(journal.AlertPatternDetected, "second", "s2"))
	pending := store.Pending()
	store.Close()

	dir, err := alertsDir()
	require.NoError(t, err)
	all, err := listAlerts(dir, false)
	require.NoError(t, err)
	require.Len(t, all, 2)

	var out bytes.Buffer
	alertsAckCmd.SetOut(&out)
	alertsJSON, alertsAckAll = true, false
	t.Cleanup(func() { alertsJSON, alertsAckAll, alertsAll = false, false, false })
	require.NoError(t, alertsAckCmd.RunE(alertsAckCmd, []string{pending[0].ID}))
	var ack struct {
		Acknowledged []string `json:"acknowledged"`
		Unread       int      `json:"unread"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &ack))
	require.Equal(t, []string{pending[0].ID}, ack.Acknowledged)
	require.Equal(t, 1, ack.Unread)

	unread, err := listAlerts(dir, true)
	require.NoError(t, err)
	require.Len(t, unread, 1)
	require.Equal(t, pending[1].ID, unread[0].ID)

	out.Reset()
	alertsAckAll = true
	require.NoError(t, alertsAckCmd.RunE(alertsAckCmd, nil))
	unread, err = listAlerts(dir, true)
	require.NoError(t, err)
	require.Empty(t, unread)
	all, err = listAlerts(dir, false)
	require.NoError(t, err)
	require.Len(t, all, 2, "acknowledged alerts are still listed without --unread")

	require.Error(t, alertsAckCmd.RunE(alertsAckCmd, []string{"x"}), "id and --all together")
}

func TestAlertsListMissingFileIsEmpty(t *testing.T) {
	got, err := listAlerts(t.TempDir(), false)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Empty(t, got)
}
