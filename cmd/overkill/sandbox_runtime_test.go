package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/sandbox"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/require"
)

func TestSandboxRuntimeAssemblyRejectsInvalidSandboxBeforeCreatingStores(t *testing.T) {
	cfg := config.Default()
	cfg.Security.SandboxEnabled = true
	cfg.Security.Sandbox.Network = "not a network"
	home := filepath.Join(t.TempDir(), "uncreated")
	runtime, err := newRuntimeServices(cfg, nil, home)
	require.Nil(t, runtime)
	require.Error(t, err)
	require.True(t, cfg.Security.SandboxEnabled)
	_, err = os.Stat(home)
	require.True(t, os.IsNotExist(err))
}

// Without Docker a sandboxed session refuses to start; it never falls back to
// host shell tools.
func TestSandboxSessionAssemblyRefusesWithoutDocker(t *testing.T) {
	sandbox.ForgetProbes()
	t.Cleanup(sandbox.ForgetProbes)
	cfg := config.Default()
	cfg.Security.Sandbox.Docker = filepath.Join(t.TempDir(), "no-such-docker")
	runtime, err := newRuntimeServices(cfg, nil, t.TempDir())
	require.NoError(t, err)
	cfg.Security.SandboxEnabled = true
	built, err := runtime.BuildSession(context.Background(), session.NewSession(t.TempDir()))
	require.Nil(t, built)
	require.ErrorIs(t, err, config.ErrSandboxUnsupported)
	require.Contains(t, err.Error(), "was not found")
	_, bound, err := runtime.bindSession(context.Background(), session.NewSession(t.TempDir()))
	require.Nil(t, bound)
	require.ErrorIs(t, err, config.ErrSandboxUnsupported)
}

// With Docker ready, the session's shell and pty_shell tools are sandboxed
// (skipped where Docker or the image is missing; never pulls).
func TestSandboxSessionAssemblyBuildsSandboxedShells(t *testing.T) {
	sandbox.ForgetProbes()
	t.Cleanup(sandbox.ForgetProbes)
	cfg := config.Default()
	cfg.Security.Sandbox.Pull = "never"
	ws := t.TempDir()
	probe, err := sandbox.New(cfg.Security.Sandbox, ws)
	require.NoError(t, err)
	if st := probe.Probe(context.Background()); !st.Available {
		t.Skip("Docker sandbox not available here: " + st.Reason)
	}
	runtime, err := newRuntimeServices(cfg, nil, t.TempDir())
	require.NoError(t, err)
	cfg.Security.SandboxEnabled = true
	built, err := runtime.BuildSession(context.Background(), session.NewSession(ws))
	require.NoError(t, err)
	defer built.Cleanup()
	require.Empty(t, tools.UnsandboxedShells(built.Tools))
}

func TestCommandSandboxFailsClosed(t *testing.T) {
	cfg := config.Default()
	require.Nil(t, commandSandbox(cfg, t.TempDir()), "off means host tools")
	cfg.Security.SandboxEnabled = true
	sb := commandSandbox(cfg, "")
	require.NotNil(t, sb, "a sandbox that cannot be built still refuses commands")
	_, _, err := sb.Command(context.Background(), sandbox.Spec{Script: "true"})
	require.ErrorIs(t, err, config.ErrSandboxUnsupported)
}

func TestWireSafetyWallsOnCLIAgents(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := config.Default()
	cfg.LoopDetection.RepeatThreshold = 5
	a := agent.New(agent.Config{})
	wireSafetyWalls(a, cfg, t.TempDir())
	require.NotNil(t, a.DeployHoursGate())
	require.True(t, a.DeployHoursGate().Enabled())
	require.Equal(t, 5, a.LoopDetection().RepeatThreshold)
}
