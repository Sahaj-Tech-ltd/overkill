package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/stretchr/testify/require"
)

// The shared runtime gives each session git snapshots in its own hidden ref
// namespace and an autocommitter whose stages follow [autocommit].
func TestRuntimeWiresSessionToolsFromConfig(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	workspace, err := filepath.EvalSymlinks(workspace)
	require.NoError(t, err)
	for _, args := range [][]string{{"init"}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "T"}} {
		out, err := exec.Command("git", append([]string{"-C", workspace}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("1"), 0o644))

	cfg := config.Default()
	cfg.AutoCommit.BuildGreen = true
	cfg.GitSnapshots.Keep = 7
	services, err := newRuntimeServices(cfg, nil, home)
	require.NoError(t, err)
	metadata := session.NewSession(workspace)
	runtime, err := services.BuildSession(t.Context(), metadata)
	require.NoError(t, err)
	defer runtime.Cleanup()

	require.NotNil(t, runtime.AutoCommitter)
	require.True(t, runtime.AutoCommitter.Enabled(automation.StageBuildGreen))
	require.False(t, runtime.AutoCommitter.Enabled(automation.StageTestPass))
	require.Equal(t, config.DefaultBtwMaxToolRounds, runtime.BtwMaxToolRounds)
	require.NotNil(t, runtime.GitSnapshots)
	require.True(t, runtime.GitSnapshots.SessionMode())
	require.True(t, runtime.GitSnapshots.AutoEnabled(), "git_snapshots.enabled defaults to true")
	require.True(t, strings.HasPrefix(runtime.GitSnapshots.RefPrefix(), "refs/overkill/snapshots/"))

	a := agent.New(agent.Config{Provider: &verificationScript{path: "a.txt", broken: "2"}, Tools: runtime.Tools, SessionID: metadata.ID, Model: "fixture", MaxSteps: 4})
	defer a.Shutdown()
	runtime.ApplySessionTools(a)
	reply, err := a.Run(t.Context(), "/snapshot wired")
	require.NoError(t, err)
	require.Contains(t, reply.Response, "Snapshot saved")
	out, err := exec.Command("git", "-C", workspace, "for-each-ref", "--format=%(subject)", runtime.GitSnapshots.RefPrefix()).CombinedOutput()
	require.NoError(t, err, string(out))
	require.Contains(t, string(out), "checkpoint: wired")
	out, _ = exec.Command("git", "-C", workspace, "rev-parse", "--verify", "-q", "HEAD").CombinedOutput()
	require.Empty(t, strings.TrimSpace(string(out)), "snapshot must not create a commit on the (unborn) branch")
}
