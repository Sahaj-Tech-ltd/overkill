package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

func mustConfigDir(t *testing.T) string {
	t.Helper()
	home, err := config.ConfigDir()
	require.NoError(t, err)
	return home
}

func TestSessionPermissionsAndPrivilegeRPC(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s, ts := newTestServer(t)
	a := newModeTestAgent(t)
	s.wirePermissionSafety(a, "s1")
	s.agents["s1"] = a

	got := rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "session.permissions", map[string]string{"session_id": "s1"})))
	assert.Equal(t, "writer", got["privilege_mode"])
	assert.Equal(t, true, got["live"])
	assert.Empty(t, got["entries"])

	got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "session.privilege", map[string]string{"session_id": "s1", "mode": "reader"})))
	assert.Equal(t, "reader", got["privilege_mode"])
	assert.Equal(t, security.ModeReader, a.PrivilegeMode())

	r := readRPCResponse(t, doRPC(t, ts, "session.privilege", map[string]string{"session_id": "s1", "mode": "root"}))
	require.NotNil(t, r.Error)
	r = readRPCResponse(t, doRPC(t, ts, "session.privilege", map[string]string{"session_id": "nope", "mode": "reader"}))
	require.NotNil(t, r.Error)

	// A chat that is not loaded reads its saved ledger from disk.
	ledger, err := security.NewLedger(security.SessionLedgerPath(mustConfigDir(t), "old-chat"))
	require.NoError(t, err)
	require.NoError(t, ledger.Append(security.LedgerEntry{Tool: "shell", Args: `{"command":"ls"}`, Decision: "deny", Kind: "unattended"}))
	got = rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "session.permissions", map[string]string{"session_id": "old-chat"})))
	assert.Equal(t, false, got["live"])
	entries, _ := got["entries"].([]interface{})
	require.Len(t, entries, 1)
	assert.Equal(t, "deny", entries[0].(map[string]interface{})["decision"])
	assert.Equal(t, "unattended", entries[0].(map[string]interface{})["kind"])
}
