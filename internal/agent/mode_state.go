package agent

import (
	"fmt"
	"strings"
)

// ModeState is the session's effective autonomy mode, as clients display it.
type ModeState struct {
	// Level is the autonomy level in force: supervised, full, safe, yolo,
	// auto or readonly. Plan mode reports "safe" (approval on every tool).
	Level string `json:"level"`
	// Planning is true in plan mode: write-like tools are refused.
	Planning bool `json:"planning"`
	// Mode is "plan" when Planning is true, otherwise "build".
	Mode string `json:"mode"`
	// ConfiguredLevel is security.autonomy_level from trusted configuration;
	// "build" returns to it.
	ConfiguredLevel string `json:"configured_level"`
	// ConfiguredReadonly is true when configuration pins the session to
	// read-only; interactive modes cannot lift it.
	ConfiguredReadonly bool `json:"configured_readonly"`
}

// InteractiveModes lists the values ApplyMode accepts.
var InteractiveModes = []string{"supervised", "safe", "yolo", "auto", "plan", "build"}

// ModeState reports the current autonomy mode.
func (a *Agent) ModeState() ModeState {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.modeStateLocked()
}

func (a *Agent) modeStateLocked() ModeState {
	level := a.modeLevel
	if a.autoMode != nil && a.autoMode.Level != "" {
		level = string(a.autoMode.Level)
	}
	switch level {
	case "", "default":
		level = string(AutonomySupervised)
	}
	readonly := a.configuredReadonly.Load()
	if readonly {
		level = string(AutonomyReadonly)
	}
	planning := a.planReadonly.Load()
	mode := "build"
	if planning {
		mode = "plan"
	}
	configured := a.configuredLevel
	if configured == "" {
		configured = string(AutonomySupervised)
	}
	return ModeState{Level: level, Planning: planning, Mode: mode, ConfiguredLevel: configured, ConfiguredReadonly: readonly}
}

// ApplyMode switches the session's autonomy mode from a client control (the
// TUI plan/build toggle, the desktop Mode menu). safe, yolo, auto and plan
// behave exactly like the /safe, /yolo, /auto and /plan slash commands; plan
// is read-only. supervised clears any interactive policy. build leaves plan
// mode and restores the configured security.autonomy_level; unlike typing
// /build it does not load or start a plan file. Configured read-only mode
// cannot be lifted: yolo and auto are refused there.
func (a *Agent) ApplyMode(mode string) (ModeState, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "safe", "yolo", "auto", "plan":
		if a.configuredReadonly.Load() && (mode == "yolo" || mode == "auto") {
			return a.ModeState(), fmt.Errorf("configured read-only mode (security.autonomy_level=readonly) prevents switching to %s", mode)
		}
		a.handleSlashCommand(&SlashCommand{Command: mode, Raw: "/" + mode})
	case "supervised":
		a.setInteractiveAutoMode(string(AutonomySupervised), false)
	case "build":
		a.mu.RLock()
		configured := a.configuredLevel
		a.mu.RUnlock()
		a.setInteractiveAutoMode(configured, false)
	default:
		return a.ModeState(), fmt.Errorf("mode must be one of %s, got %q", strings.Join(InteractiveModes, ", "), mode)
	}
	return a.ModeState(), nil
}

// ModeStateFor predicts the ModeState a new session would start in, given the
// configured autonomy level and an optional pending interactive mode. It lets
// servers answer mode queries for sessions whose agent is not loaded yet.
func ModeStateFor(configuredLevel, pendingMode string) ModeState {
	configured := strings.TrimSpace(configuredLevel)
	if configured == "" {
		configured = string(AutonomySupervised)
	}
	readonly := configured == string(AutonomyReadonly)
	state := ModeState{Level: configured, Mode: "build", ConfiguredLevel: configured, ConfiguredReadonly: readonly}
	switch strings.ToLower(strings.TrimSpace(pendingMode)) {
	case "plan":
		state.Level, state.Planning, state.Mode = string(AutonomySafe), true, "plan"
	case "safe", "supervised":
		state.Level = strings.ToLower(strings.TrimSpace(pendingMode))
	case "yolo", "auto":
		if !readonly {
			state.Level = strings.ToLower(strings.TrimSpace(pendingMode))
		}
	}
	if readonly {
		state.Level = string(AutonomyReadonly)
	}
	return state
}
