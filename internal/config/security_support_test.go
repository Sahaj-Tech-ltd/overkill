package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSandboxDefaultsAndExplicitFalseAreSupported(t *testing.T) {
	require.False(t, Default().Security.SandboxEnabled)
	require.Equal(t, DefaultSandbox(), Default().Security.Sandbox)
	for _, toml := range []string{"version = 1\n", "version = 1\n[security]\nsandbox_enabled = false\n"} {
		path := filepath.Join(t.TempDir(), "config.toml")
		require.NoError(t, os.WriteFile(path, []byte(toml), 0600))
		cfg, err := Load(path)
		require.NoError(t, err)
		require.False(t, cfg.Security.SandboxEnabled)
		require.NoError(t, cfg.Security.ValidateSupported())
		require.Empty(t, cfg.Validate())
	}
}

// sandbox_enabled = true is a real request now: Load keeps it (Docker is
// checked when a session's tools are built, not at load).
func TestSandboxExplicitTrueLoadsWithSandboxSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	input := []byte("version = 1\n[security]\nsandbox_enabled = true\n[security.sandbox]\nimage = \"alpine:3.20\"\nnetwork = \"bridge\"\nmemory = \"2g\"\n")
	require.NoError(t, os.WriteFile(path, input, 0600))
	cfg, err := Load(path)
	require.NoError(t, err)
	require.True(t, cfg.Security.SandboxEnabled)
	require.Equal(t, "alpine:3.20", cfg.Security.Sandbox.Image)
	require.Equal(t, "bridge", cfg.Security.Sandbox.Network)
	require.Equal(t, "/workspace", cfg.Security.Sandbox.WorkspaceMount, "unset keys keep defaults")
	require.Equal(t, "2g", cfg.Security.Sandbox.Memory)
}

func TestSandboxInvalidValuesRejected(t *testing.T) {
	for _, bad := range []SandboxConfig{
		{Image: "bad image"}, {Network: "no spaces"}, {WorkspaceMount: "relative"}, {WorkspaceMount: "/"},
		{Pull: "always"}, {Memory: "lots"}, {CPUs: "two"},
	} {
		cfg := Default()
		cfg.Security.Sandbox = bad
		require.Error(t, cfg.Security.ValidateSupported(), "%+v", bad)
		require.Error(t, cfg.Save(filepath.Join(t.TempDir(), "config.toml")))
	}
}

func TestSandboxWarningsDescribeHostExecution(t *testing.T) {
	for _, level := range []string{"auto", "full", "yolo"} {
		cfg := Default()
		cfg.Security.AutonomyLevel = level
		var found bool
		for _, warning := range cfg.Warnings() {
			text := warning.String()
			require.NotContains(t, text, "consider enabling sandbox")
			found = found || strings.Contains(text, "execution sandbox off")
		}
		require.True(t, found, level)
		cfg.Security.SandboxEnabled = true
		for _, warning := range cfg.Warnings() {
			require.NotContains(t, warning.String(), "execution sandbox off")
		}
	}
}

func TestDeployHoursAndLoopDefaultsAndValidation(t *testing.T) {
	cfg := Default()
	require.True(t, cfg.DeployHours.Enabled)
	require.Equal(t, DeployHoursConfirm, cfg.DeployHours.Action)
	require.Len(t, cfg.DeployHours.Windows, 2)
	require.NoError(t, cfg.DeployHours.Validate())
	require.True(t, cfg.LoopDetection.Enabled)
	require.NoError(t, cfg.LoopDetection.Validate())

	bad := DefaultDeployHours()
	bad.Action = "warn"
	require.Error(t, bad.Validate())
	bad = DefaultDeployHours()
	bad.Windows = []DeployHourWindow{{Start: "25:00", End: "01:00"}}
	require.Error(t, bad.Validate())
	bad = DefaultDeployHours()
	bad.Windows = []DeployHourWindow{{Days: []string{"funday"}, Start: "01:00", End: "02:00"}}
	require.Error(t, bad.Validate())
	bad = DefaultDeployHours()
	bad.Timezone = "Not/AZone"
	require.Error(t, bad.Validate())
	bad = DefaultDeployHours()
	bad.DeployCommands = []string{"("}
	require.Error(t, bad.Validate())

	loop := DefaultLoopDetection()
	loop.Action = "panic"
	require.Error(t, loop.Validate())
	loop = DefaultLoopDetection()
	loop.RepeatThreshold = 1
	require.Error(t, loop.Validate())

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("version = 1\n[deploy_hours]\naction = \"block\"\ntimezone = \"Asia/Kolkata\"\n[[deploy_hours.windows]]\nname = \"weekend\"\ndays = [\"sat\", \"sun\"]\nstart = \"00:00\"\nend = \"24:00\"\n[loop_detection]\nenabled = false\n"), 0600))
	loaded, err := Load(path)
	require.NoError(t, err)
	require.True(t, loaded.DeployHours.Enabled)
	require.Equal(t, DeployHoursBlock, loaded.DeployHours.Action)
	require.Equal(t, []DeployHourWindow{{Name: "weekend", Days: []string{"sat", "sun"}, Start: "00:00", End: "24:00"}}, loaded.DeployHours.Windows)
	require.NotEmpty(t, loaded.DeployHours.ProtectedBranches)
	require.False(t, loaded.LoopDetection.Enabled)
	require.Equal(t, 3, loaded.LoopDetection.RepeatThreshold)
	require.Empty(t, loaded.Validate())
}
