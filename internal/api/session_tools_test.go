package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/stretchr/testify/require"
)

func rpcError(t *testing.T, s *Server, method string, params interface{}) *RPCError {
	t.Helper()
	raw, err := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	s.handleRPC(rec, httptest.NewRequest(http.MethodPost, "/rpc", bytes.NewReader(raw)))
	var resp struct {
		Error *RPCError `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Error
}

func TestStashRPCSaveListPopDrop(t *testing.T) {
	s := funServer("off")
	s.sessionTools.stashPath = filepath.Join(t.TempDir(), "stash.json")
	s.cfg.Stash.MaxEntries = 2
	s.cfg.Stash.MaxEntryCharacters = 20

	require.NotNil(t, rpcError(t, s, "stash.save", map[string]string{"text": "   "}))
	require.NotNil(t, rpcError(t, s, "stash.save", map[string]string{"text": "this draft is far too long to keep"}))
	saved := funRPC(t, s, "stash.save", map[string]string{"text": "first"})
	firstID := saved["entry"].(map[string]interface{})["id"].(string)
	funRPC(t, s, "stash.save", map[string]string{"text": "second"})
	third := funRPC(t, s, "stash.save", map[string]string{"text": "third"})
	require.EqualValues(t, 1, third["dropped"], "max_entries=2 drops the oldest")

	list := funRPC(t, s, "stash.list", nil)["entries"].([]interface{})
	require.Len(t, list, 2)
	require.Equal(t, "third", list[0].(map[string]interface{})["text"])
	require.NotNil(t, rpcError(t, s, "stash.pop", map[string]string{"id": firstID}), "trimmed entry is gone")

	popped := funRPC(t, s, "stash.pop", map[string]string{})["entry"].(map[string]interface{})
	require.Equal(t, "third", popped["text"])
	secondID := funRPC(t, s, "stash.list", nil)["entries"].([]interface{})[0].(map[string]interface{})["id"].(string)
	funRPC(t, s, "stash.drop", map[string]string{"id": secondID})
	require.Empty(t, funRPC(t, s, "stash.list", nil)["entries"])
	require.NotNil(t, rpcError(t, s, "stash.pop", map[string]string{}))
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init"}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "T"}} {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f.txt"), []byte("v1"), 0o644))
	out, err := exec.Command("git", "-C", dir, "add", ".").CombinedOutput()
	require.NoError(t, err, string(out))
	out, err = exec.Command("git", "-C", dir, "commit", "-m", "init").CombinedOutput()
	require.NoError(t, err, string(out))
	return dir
}

func TestSnapshotsRPCListCreateRollback(t *testing.T) {
	dir := initRepo(t)
	s := funServer("off")
	cm := agent.NewSessionCheckpointManager(dir, "chat-1", 10, true)
	s.sessionRuntimes = map[string]*SessionRuntime{"chat-1": {GitSnapshots: cm}}

	empty := funRPC(t, s, "snapshots.list", map[string]string{"session_id": "chat-1"})
	require.Equal(t, true, empty["available"])
	require.Equal(t, true, empty["auto"])
	require.Empty(t, empty["snapshots"])

	funRPC(t, s, "snapshots.create", map[string]string{"session_id": "chat-1", "name": "good state"})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f.txt"), []byte("broken"), 0o644))
	list := funRPC(t, s, "snapshots.list", map[string]string{"session_id": "chat-1"})["snapshots"].([]interface{})
	require.Len(t, list, 1)
	first := list[0].(map[string]interface{})
	require.Equal(t, "good state", first["message"])

	result := funRPC(t, s, "snapshots.rollback", map[string]string{"session_id": "chat-1", "target": first["short"].(string)})
	require.Contains(t, result["message"], "Restored")
	got, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
	require.Equal(t, "v1", string(got))

	// A turn in progress blocks rollback.
	release, err := s.beginSessionOperation("chat-1")
	require.NoError(t, err)
	require.NotNil(t, rpcError(t, s, "snapshots.rollback", map[string]string{"session_id": "chat-1", "target": "0"}))
	release()

	plain := funServer("off")
	plain.sessionRuntimes = map[string]*SessionRuntime{"x": {GitSnapshots: agent.NewSessionCheckpointManager(t.TempDir(), "x", 10, true)}}
	notRepo := funRPC(t, plain, "snapshots.list", map[string]string{"session_id": "x"})
	require.Equal(t, false, notRepo["available"])
	require.NotEmpty(t, notRepo["reason"])
}

func TestSessionToolsConfigPatchAppliesLive(t *testing.T) {
	s := funServer("off")
	committer := automation.NewAutoCommitter(t.TempDir(), nil, s.cfg.AutoCommit.Stages())
	cm := agent.NewSessionCheckpointManager(t.TempDir(), "c", 10, true)
	s.sessionRuntimes = map[string]*SessionRuntime{"c": {GitSnapshots: cm, AutoCommitter: committer}}
	require.False(t, committer.Enabled(automation.StageTestPass))

	_, rpcErr := validateSessionToolsConfigPatch(map[string]interface{}{"autocommit": map[string]interface{}{"test_pass": "yes"}})
	require.NotNil(t, rpcErr)
	_, rpcErr = validateSessionToolsConfigPatch(map[string]interface{}{"git_snapshots": map[string]interface{}{"keep": 0.0}})
	require.NotNil(t, rpcErr)

	p, rpcErr := validateSessionToolsConfigPatch(map[string]interface{}{
		"autocommit":    map[string]interface{}{"test_pass": true, "timeout_seconds": 5.0},
		"git_snapshots": map[string]interface{}{"enabled": false},
		"btw":           map[string]interface{}{"max_tool_rounds": 3.0},
	})
	require.Nil(t, rpcErr)
	s.applySessionToolsConfigPatch(p)
	require.True(t, s.cfg.AutoCommit.TestPass)
	require.True(t, committer.Enabled(automation.StageTestPass))
	require.Equal(t, []string{automation.StageTestPass}, committer.EnabledStages())
	require.False(t, s.cfg.GitSnapshots.Enabled)
	require.False(t, cm.AutoEnabled())
	require.Equal(t, 3, s.sessionRuntimes["c"].BtwMaxToolRounds)

	byID := exclusivesByID(t, s)
	require.Equal(t, "on", byID["session.autocommit.test_pass"]["state"])
	require.Equal(t, "autocommit.test_pass", byID["session.autocommit.test_pass"]["config_key"])
	require.Equal(t, "off", byID["session.autocommit.lint_clean"]["state"])
	require.Equal(t, "off", byID["session.git_snapshots"]["state"])
	require.Equal(t, "git_snapshots.enabled", byID["session.git_snapshots"]["config_key"])
	require.Equal(t, "on", byID["session.btw"]["state"])
}
