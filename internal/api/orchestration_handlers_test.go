package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/orchestration"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/stretchr/testify/require"
)

func orchestrationServer(t *testing.T) (*Server, *subagent.Manager) {
	t.Helper()
	s := funServer("subtle")
	mgr := subagent.NewManager(subagent.Config{})
	svc := orchestration.New(orchestration.Options{SessionID: "s1", Workspace: t.TempDir(), Manager: mgr, BranchWorker: func(string, subagent.RealWorkerConfig) (subagent.WorkerRunner, error) { return nil, nil }})
	t.Cleanup(svc.Close)
	s.sessionRuntimes = map[string]*SessionRuntime{"s1": {Orchestration: svc}}
	return s, mgr
}

func TestExclusivesReportOrchestrationLive(t *testing.T) {
	s, mgr := orchestrationServer(t)
	byID := exclusivesByID(t, s)
	require.Equal(t, "on", byID["orchestration.file_state"]["state"])
	// No git worktrees in a temp dir: LATS says so instead of pretending.
	require.Equal(t, "unavailable", byID["orchestration.lats"]["state"])
	require.Contains(t, byID["orchestration.lats"]["reason"], "git")
	require.Equal(t, "unwired", byID["orchestration.contracts"]["state"])

	mgr.SetWorkdirDriverFactory(func(*subagent.Contract, string) (subagent.StepDriver, error) { return nil, nil })
	dir := t.TempDir()
	file := filepath.Join(dir, "x.go")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	mgr.FileState().RecordRead(subagent.ParentTaskID, file)
	mgr.FileState().RecordWrite("child-1", file)
	byID = exclusivesByID(t, s)
	require.Equal(t, "on", byID["orchestration.contracts"]["state"])
	require.Contains(t, byID["orchestration.file_state"]["reason"], "1 conflict")
}

func TestOrchestrationStatusRPC(t *testing.T) {
	s, mgr := orchestrationServer(t)
	dir := t.TempDir()
	mgr.FileState().RecordWrite("a", filepath.Join(dir, "f"))
	mgr.FileState().RecordWrite("b", filepath.Join(dir, "f"))
	res, rpcErr := s.handleOrchestration(t.Context(), "orchestration.status", []byte(`{"session_id":"s1"}`))
	require.Nil(t, rpcErr)
	raw, _ := json.Marshal(res)
	var got struct {
		Ready  bool                 `json:"ready"`
		Status orchestration.Status `json:"status"`
	}
	require.NoError(t, json.Unmarshal(raw, &got))
	require.True(t, got.Ready)
	require.Len(t, got.Status.FileState.Conflicts, 1)
	require.Equal(t, subagent.ConflictSiblingWrite, got.Status.FileState.Conflicts[0].Kind)
	require.False(t, got.Status.LATS.Available)

	res, rpcErr = s.handleOrchestration(t.Context(), "orchestration.status", []byte(`{"session_id":"other"}`))
	require.Nil(t, rpcErr)
	require.Equal(t, false, res.(map[string]interface{})["ready"])

	_, rpcErr = s.handleOrchestration(t.Context(), "lats.start", []byte(`{"session_id":"s1","task":"x"}`))
	require.NotNil(t, rpcErr)
	require.Contains(t, rpcErr.Message, "git")
	_, rpcErr = s.handleOrchestration(t.Context(), "lats.cancel", []byte(`{"session_id":"s1","race_id":"nope"}`))
	require.NotNil(t, rpcErr)
	_, rpcErr = s.handleOrchestration(t.Context(), "contract.run", []byte(`{"session_id":"s1","contract":{"goal":"g","expected_outputs":[{"kind":"file","spec":"a.txt"}]}}`))
	require.NotNil(t, rpcErr)
	require.Contains(t, rpcErr.Message, "driver factory")
}
