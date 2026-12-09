package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/sandbox"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/require"
)

// noDockerConfig points the sandbox at a Docker CLI that does not exist, so
// the probe fails the same way on every machine.
func noDockerConfig(t *testing.T) *config.Config {
	t.Helper()
	sandbox.ForgetProbes()
	t.Cleanup(sandbox.ForgetProbes)
	cfg := config.Default()
	cfg.Security.Sandbox.Docker = filepath.Join(t.TempDir(), "no-such-docker")
	return cfg
}

func TestConfigUpdateRefusesSandboxWithoutDockerBeforeAnyMutation(t *testing.T) {
	for _, value := range []any{true, "true", 1, nil} {
		t.Run(stringValue(value), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("OVERKILL_HOME", home)
			cfg := noDockerConfig(t)
			path := filepath.Join(home, "config.toml")
			require.NoError(t, cfg.Save(path))
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			s := NewServer(ServerConfig{Config: cfg})
			params, err := json.Marshal(map[string]any{"patch": map[string]any{"agent": map[string]any{"default_model": "should-not-change"}, "ui": map[string]any{"animations": false}, "security": map[string]any{"sandbox_enabled": value}}})
			require.NoError(t, err)
			result, rpcErr := s.handleConfigUpdate(context.Background(), params)
			require.Nil(t, result)
			require.NotNil(t, rpcErr)
			require.Equal(t, InvalidParams, rpcErr.Code)
			require.Contains(t, rpcErr.Message, "sandbox_enabled")
			if value == true {
				require.Contains(t, rpcErr.Message, "was not found", "the refusal says why")
			}
			require.Equal(t, "", cfg.Agent.DefaultModel)
			require.True(t, cfg.UI.Animations)
			require.False(t, cfg.Security.SandboxEnabled)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func stringValue(value any) string { b, _ := json.Marshal(value); return string(b) }

func TestConfigSandboxReportsStatusAndAcceptsExplicitFalse(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := noDockerConfig(t)
	s := NewServer(ServerConfig{Config: cfg})
	response, rpcErr := s.handleConfigGet(context.Background(), nil)
	require.Nil(t, rpcErr)
	security := response.(*ConfigGetResult).Security
	require.Equal(t, false, security["sandbox_available"])
	require.Equal(t, "unavailable", security["sandbox_status"])
	require.Contains(t, security["sandbox_reason"], "tools run on the host")
	require.Contains(t, security["sandbox_reason"], "cannot be switched on here")
	require.Equal(t, "none", security["sandbox_network"])

	// Enabled in config.toml but Docker is gone: reported, and switching it
	// off works.
	cfg.Security.SandboxEnabled = true
	response, _ = s.handleConfigGet(context.Background(), nil)
	security = response.(*ConfigGetResult).Security
	require.Equal(t, "unavailable", security["sandbox_status"])
	require.Contains(t, security["sandbox_reason"], "new sessions will not start")
	_, rpcErr = s.handleConfigUpdate(context.Background(), []byte(`{"patch":{"security":{"sandbox_enabled":false}}}`))
	require.Nil(t, rpcErr)
	require.False(t, cfg.Security.SandboxEnabled)
	path, err := config.ConfigPath()
	require.NoError(t, err)
	saved, err := config.Load(path)
	require.NoError(t, err)
	require.False(t, saved.Security.SandboxEnabled)
}

// A runtime that built host shell tools never starts a sandboxed session.
func TestAPIRuntimeRefusesHostShellWhenSandboxEnabled(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	metadata := session.NewSession(t.TempDir())
	store := &mockSessionStore{sessions: map[string]*session.Session{metadata.ID: metadata}}
	cfg := config.Default()
	cfg.Security.SandboxEnabled = true
	cfg.Agent.DefaultProvider = "fixture"
	cfg.Agent.DefaultModel = "fixture-model"
	cfg.Providers = []config.ProviderConfig{{Name: "fixture", Type: "openai", APIKey: "test-only", Models: []config.ModelConfig{{ID: "fixture-model"}}}}
	s := NewServer(ServerConfig{Config: cfg, SessionStore: store, SessionRuntimeFactory: func(_ context.Context, m *session.Session) (*SessionRuntime, error) {
		registry := tools.NewRegistry()
		require.NoError(t, registry.Register(tools.NewShellTool()))
		return &SessionRuntime{Tools: registry}, nil
	}})
	s.mu.Lock()
	a, err := s.createAgent(context.Background(), metadata.ID)
	s.mu.Unlock()
	require.Nil(t, a)
	require.ErrorIs(t, err, config.ErrSandboxUnsupported)
	require.Contains(t, err.Error(), "shell tools were built without the Docker sandbox")
	require.Empty(t, s.agents)
}

func TestSafetyWallConfigSwitches(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := config.Default()
	s := NewServer(ServerConfig{Config: cfg})
	_, rpcErr := s.handleConfigUpdate(context.Background(), []byte(`{"patch":{"deploy_hours":{"enabled":false},"loop_detection":{"enabled":false}}}`))
	require.Nil(t, rpcErr)
	require.False(t, cfg.DeployHours.Enabled)
	require.False(t, cfg.LoopDetection.Enabled)
	response, _ := s.handleConfigGet(context.Background(), nil)
	got := response.(*ConfigGetResult)
	require.Equal(t, false, got.DeployHours["enabled"])
	require.Equal(t, false, got.LoopDetection["enabled"])
	require.Contains(t, got.DeployHours["summary"], "late night every day 22:00-06:00")
	_, rpcErr = s.handleConfigUpdate(context.Background(), []byte(`{"patch":{"deploy_hours":{"enabled":"yes"}}}`))
	require.NotNil(t, rpcErr)
	require.Contains(t, rpcErr.Message, "deploy_hours.enabled must be a boolean")
}

func TestSafetyWallExclusiveRows(t *testing.T) {
	cfg := noDockerConfig(t)
	cfg.DeployHours.Timezone = "UTC"
	s := NewServer(ServerConfig{Config: cfg})
	old := timeNow
	timeNow = func() time.Time { return time.Date(2026, 11, 27, 23, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { timeNow = old })
	rows := map[string]Exclusive{}
	for _, item := range s.exclusivesStatus() {
		rows[item.ID] = item
	}
	deploy := rows["security.deploy_hours"]
	require.Equal(t, exclusiveOn, deploy.State)
	require.Equal(t, "deploy_hours.enabled", deploy.ConfigKey)
	require.Contains(t, deploy.Reason, "a risky window is active now (late night")
	require.Contains(t, deploy.Reason, "Friday evening Fri 16:00-24:00")
	loop := rows["control.loop_detection"]
	require.Equal(t, exclusiveOn, loop.State)
	require.Contains(t, loop.Reason, "the same call with the same result 3 times")
	sb := rows["security.sandbox"]
	require.Equal(t, exclusiveUnavailable, sb.State)
	require.Equal(t, "security.sandbox_enabled", sb.ConfigKey)
	require.Contains(t, sb.Reason, "was not found")
	require.NotContains(t, rows["security.ouroboros"].Reason, "no time-of-day deploy gate exists")

	cfg.DeployHours.Enabled = false
	cfg.LoopDetection.Enabled = false
	for _, item := range s.exclusivesStatus() {
		if item.ID == "security.deploy_hours" || item.ID == "control.loop_detection" {
			require.Equal(t, exclusiveOff, item.State, item.ID)
		}
	}
}

// With a real Docker engine and the default image present, switching the
// sandbox on is accepted (skipped elsewhere; never pulls).
func TestConfigUpdateEnablesSandboxWhenDockerIsReady(t *testing.T) {
	sandbox.ForgetProbes()
	t.Cleanup(sandbox.ForgetProbes)
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	cfg := config.Default()
	cfg.Security.Sandbox.Pull = "never"
	probe, err := sandbox.New(cfg.Security.Sandbox, home)
	require.NoError(t, err)
	if st := probe.Probe(context.Background()); !st.Available {
		t.Skip("Docker sandbox not available here: " + st.Reason)
	}
	s := NewServer(ServerConfig{Config: cfg})
	_, rpcErr := s.handleConfigUpdate(context.Background(), []byte(`{"patch":{"security":{"sandbox_enabled":true}}}`))
	require.Nil(t, rpcErr)
	require.True(t, cfg.Security.SandboxEnabled)
	response, _ := s.handleConfigGet(context.Background(), nil)
	security := response.(*ConfigGetResult).Security
	require.Equal(t, "on", security["sandbox_status"])
	require.True(t, strings.HasPrefix(security["sandbox_reason"].(string), "shell and pty_shell commands run in Docker"))
}

// Every API session agent gets the walls with the server's current config:
// switching one off with config.update reaches sessions created afterwards.
func TestAPISessionAgentsGetSafetyWalls(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := config.Default()
	cfg.Agent.DefaultProvider = "fixture"
	cfg.Agent.DefaultModel = "fixture-model"
	cfg.Providers = []config.ProviderConfig{{Name: "fixture", Type: "openai", APIKey: "test-only", Models: []config.ModelConfig{{ID: "fixture-model"}}}}
	cfg.LoopDetection.RepeatThreshold = 5
	first := session.NewSession(t.TempDir())
	second := session.NewSession(t.TempDir())
	store := &mockSessionStore{sessions: map[string]*session.Session{first.ID: first, second.ID: second}}
	s := NewServer(ServerConfig{Config: cfg, SessionStore: store, SessionRuntimeFactory: func(_ context.Context, m *session.Session) (*SessionRuntime, error) {
		registry := tools.NewRegistry()
		require.NoError(t, registry.Register(tools.NewShellTool()))
		return &SessionRuntime{Tools: registry}, nil
	}})
	s.mu.Lock()
	a, err := s.createAgent(context.Background(), first.ID)
	s.mu.Unlock()
	require.NoError(t, err)
	require.NotNil(t, a.DeployHoursGate())
	require.True(t, a.DeployHoursGate().Enabled())
	require.True(t, a.LoopDetection().Enabled)
	require.Equal(t, 5, a.LoopDetection().RepeatThreshold, "the server's [loop_detection] values reach the agent")

	_, rpcErr := s.handleConfigUpdate(context.Background(), []byte(`{"patch":{"deploy_hours":{"enabled":false},"loop_detection":{"enabled":false}}}`))
	require.Nil(t, rpcErr)
	s.mu.Lock()
	b, err := s.createAgent(context.Background(), second.ID)
	s.mu.Unlock()
	require.NoError(t, err)
	require.False(t, b.DeployHoursGate().Enabled())
	require.False(t, b.LoopDetection().Enabled)
}
