package api

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/sandbox"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/deployhours"
)

// safetyAlerts writes safety-wall alerts (loop detector, deploy-hours wall)
// to <Overkill home>/alerts, the store `overkill alerts list` and the desktop
// Alerts panel read. Each write reloads the file first so acknowledgements
// made by the CLI meanwhile are kept.
type safetyAlerts struct {
	mu    sync.Mutex
	store *journal.AlertStore
}

var processAlerts safetyAlerts

// timeNow is the exclusives page clock (tests pin it).
var timeNow = time.Now

func (s *safetyAlerts) Create(kind, message, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store == nil {
		home, err := config.ConfigDir()
		if err != nil {
			return err
		}
		s.store = journal.NewAlertStore(filepath.Join(home, "alerts"))
	}
	if err := s.store.Load(); err != nil {
		return err
	}
	return s.store.Create(journal.AlertType(kind), message, sessionID)
}

// wireSafetyWalls installs the deploy-hours wall, the loop detector and the
// alert sink on a new session agent. The caller holds s.mu.
func (s *Server) wireSafetyWalls(a *agent.Agent, workspace string) error {
	a.SetAlertSink(&processAlerts)
	a.SetLoopDetection(s.cfg.LoopDetection)
	gate, err := deployhours.New(s.cfg.DeployHours, deployhours.WithBranchResolver(deployhours.GitBranchResolver(workspace)))
	if err != nil {
		return fmt.Errorf("api: deploy_hours: %w", err)
	}
	a.SetDeployHoursGate(gate)
	return nil
}

// requireSandboxedTools refuses a session whose shell tools would run on the
// host while security.sandbox_enabled is set.
func (s *Server) requireSandboxedTools(registry *tools.Registry) error {
	if !s.cfg.Security.SandboxEnabled {
		return nil
	}
	if host := tools.UnsandboxedShells(registry); len(host) > 0 {
		return fmt.Errorf("%w: this server's %s tools were built without the Docker sandbox; restart it after enabling the sandbox", config.ErrSandboxUnsupported, strings.Join(host, " and "))
	}
	return nil
}

// sandboxStatus probes Docker for the configured sandbox (cached briefly).
func (s *Server) sandboxStatus(ctx context.Context, cfg config.SandboxConfig) sandbox.Status {
	home, _ := config.ConfigDir()
	if home == "" {
		home = "."
	}
	sb, err := sandbox.New(cfg, home)
	if err != nil {
		return sandbox.Status{Reason: err.Error()}
	}
	return sb.Status(ctx)
}

// sandboxInfo is the security section's sandbox fields for config.get.
func (s *Server) sandboxInfo(ctx context.Context) map[string]interface{} {
	cfg := s.cfg.Security.Sandbox.WithDefaults()
	st := s.sandboxStatus(ctx, cfg)
	status := "off"
	reason := config.SandboxUnavailableReason
	switch {
	case s.cfg.Security.SandboxEnabled && st.Available:
		status, reason = "on", "shell and pty_shell commands run in Docker: "+st.Reason
	case s.cfg.Security.SandboxEnabled:
		status, reason = "unavailable", "security.sandbox_enabled is on but new sessions will not start: "+st.Reason
	case st.Available:
		reason += "; Docker is ready, so it can be switched on (" + st.Reason + ")"
	default:
		status = "unavailable"
		reason += "; it cannot be switched on here: " + st.Reason
	}
	return map[string]interface{}{
		"sandbox_enabled":   s.cfg.Security.SandboxEnabled,
		"sandbox_available": st.Available,
		"sandbox_status":    status,
		"sandbox_reason":    reason,
		"sandbox_image":     cfg.Image,
		"sandbox_network":   cfg.Network,
	}
}

// ── exclusives rows ───────────────────────────────────────────────────

func checkDeployHours(s *Server, e *Exclusive) {
	if s.cfg == nil {
		setState(e, exclusiveUnwired, "no configuration")
		return
	}
	gate, err := deployhours.New(s.cfg.DeployHours)
	if err != nil {
		setState(e, exclusiveOff, "deploy_hours is invalid: "+err.Error())
		return
	}
	if !gate.Enabled() {
		setState(e, exclusiveOff, "deploy_hours.enabled is false. When on: "+gate.Describe())
		return
	}
	reason := "every session agent checks risky tool calls against the windows: " + gate.Describe()
	if name, ok := gate.ActiveWindow(timeNow()); ok {
		reason = "a risky window is active now (" + name + "); " + reason
	}
	setState(e, exclusiveOn, reason+". Windows, time zone, branches, paths and commands are set under [deploy_hours] in config.toml")
}

func checkLoopDetection(s *Server, e *Exclusive) {
	if s.cfg == nil {
		setState(e, exclusiveUnwired, "no configuration")
		return
	}
	l := s.cfg.LoopDetection
	if !l.Enabled {
		setState(e, exclusiveOff, "loop_detection.enabled is false")
		return
	}
	action := fmt.Sprintf("adds a steering note to the agent, and stops the turn on the detection after %d notes", l.StopAfterSteers)
	if l.StopAfterSteers == 0 {
		action = "adds a steering note to the agent (never stops the turn)"
	}
	if l.Action == config.LoopStop {
		action = "stops the turn"
	}
	setState(e, exclusiveOn, fmt.Sprintf("each turn's last %d tool calls are watched: the same call with the same result %d times or the same failure %d times %s, and raises a loop_detected alert (Alerts panel). Tune [loop_detection] in config.toml", l.Window, l.RepeatThreshold, l.FailureThreshold, action))
}

func checkSandbox(s *Server, e *Exclusive) {
	if s.cfg == nil {
		setState(e, exclusiveUnwired, "no configuration")
		return
	}
	info := s.sandboxInfo(context.Background())
	reason, _ := info["sandbox_reason"].(string)
	scope := ". Only shell and pty_shell run in the container; file edits, git, MCP servers and the browser run on the host"
	switch info["sandbox_status"] {
	case "on":
		setState(e, exclusiveOn, reason+scope)
	case "unavailable":
		setState(e, exclusiveUnavailable, reason)
	default:
		setState(e, exclusiveOff, reason+scope)
	}
}

// warmSandboxProbe runs the Docker probe (up to its timeout when the engine
// hangs) without holding s.mu, so the status calls made under the lock hit
// the probe cache instead of stalling every other RPC behind a slow Docker.
// forget drops earlier results first (switching the sandbox on).
func (s *Server) warmSandboxProbe(ctx context.Context, forget bool) {
	s.mu.RLock()
	if s.cfg == nil {
		s.mu.RUnlock()
		return
	}
	cfg := s.cfg.Security.Sandbox.WithDefaults()
	s.mu.RUnlock()
	if forget {
		sandbox.ForgetProbes()
	}
	s.sandboxStatus(ctx, cfg)
}
