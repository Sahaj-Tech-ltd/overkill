package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/checkpoint"
	"github.com/stretchr/testify/require"
)

func TestManifestInWorkspace(t *testing.T) {
	ws := t.TempDir()
	in := checkpoint.Manifest{Entries: []checkpoint.Entry{{Path: filepath.Join(ws, "a.txt")}, {Path: filepath.Join(ws, "sub", "b.txt")}}}
	out := checkpoint.Manifest{Entries: []checkpoint.Entry{{Path: filepath.Join(ws, "a.txt")}, {Path: filepath.Join(filepath.Dir(ws), "elsewhere.txt")}}}
	require.True(t, manifestInWorkspace(in, ws))
	require.False(t, manifestInWorkspace(out, ws))
	require.True(t, manifestInWorkspace(out, ""))
	require.False(t, manifestInWorkspace(checkpoint.Manifest{}, ws))
}

func TestCheckpointRestoreWorkspaceScope(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	file := filepath.Join(ws, "f.txt")
	require.NoError(t, os.WriteFile(file, []byte("v1"), 0o600))
	// A whole-workspace checkpoint like the agent takes before shell commands.
	mgr, err := checkpoint.NewSessionManager(filepath.Join(home, "checkpoints"), 5, ws, "s1")
	require.NoError(t, err)
	man, err := mgr.Snapshot("s1", "pre-shell", nil)
	require.NoError(t, err)
	require.NotEmpty(t, man.Scope)
	require.NoError(t, os.WriteFile(file, []byte("v2"), 0o600))

	checkpointWorkspace = ws
	t.Cleanup(func() { checkpointWorkspace = "" })
	got, err := restoreWorkspace(man.ID)
	require.NoError(t, err)
	restoreMgr, err := getCheckpointManager(got)
	require.NoError(t, err)
	_, err = restoreMgr.Restore(man.ID)
	require.NoError(t, err)
	raw, _ := os.ReadFile(file)
	require.Equal(t, "v1", string(raw))
}

func TestTaskLedgerReadsDaemonFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	daemonSide := automation.NewLedger(10)
	require.NoError(t, daemonSide.EnablePersistence(filepath.Join(home, automation.LedgerFileName)))
	task := daemonSide.Begin("cron", "nightly")
	daemonSide.Complete(task.ID, "ok")

	all, err := loadTaskLedger()
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, automation.TaskCompleted, all[0].State)
}

func TestRoutineView(t *testing.T) {
	v := viewRoutine(&automation.Routine{ID: "r", Trigger: "t", Action: "a", Cooldown: 90e9, Enabled: true})
	require.Equal(t, "1m30s", v.Cooldown)
	require.Equal(t, 90.0, v.CooldownSeconds)
}

func TestOverkillHomeDirHonoursOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	got, err := overkillHomeDir()
	require.NoError(t, err)
	require.Equal(t, filepath.Clean(home), got)
	d, err := daemonHomeDir()
	require.NoError(t, err)
	require.Equal(t, got, d)
	dir, err := alertsDir()
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, "alerts"), dir)
}
