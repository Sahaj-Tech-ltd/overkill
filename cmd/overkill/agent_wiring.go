package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/speculation"
)

// featuresTOMLPath is where root.go loads feature flags from and where
// features.set persists them.
func featuresTOMLPath() string {
	home, err := config.ConfigDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "features.toml")
}

// sessionAgentConfigurator returns the api.SessionRuntime.ConfigureAgent hook
// shared by the CLI (run.go) and API/TUI/desktop (createAgent) paths.
func sessionAgentConfigurator(home string) func(*agent.Agent, providers.Provider) {
	return func(a *agent.Agent, prov providers.Provider) {
		if a == nil {
			return
		}
		attachRoutineForwarder(a, processRoutineForwarder)
		attachSpeculation(a, prov, featureMgr)
		applyRecalibrationProbe(a, home)
	}
}

// ── Routine forwarding (§7.1 Layer 4) ──────────────────────────────────

// processRoutineForwarder is shared so the daemon-down backoff applies to
// every agent in this process.
var processRoutineForwarder routineFirer = newRoutineEventForwarder()

type routineFirer interface{ Fire(event string) }

// routineSkipEvents are high-frequency stream events that would only add
// socket churn; routines key on lifecycle events (tool_call_blocked,
// recovery, budget_warning, ...).
var routineSkipEvents = map[agent.EventKind]bool{"thinking": true}

// attachRoutineForwarder subscribes to the agent's event bus and ships each
// lifecycle event to the daemon's routine engine as routine.fire. When the
// daemon is not running the forwarder backs off and every fire is a no-op.
// Synthetic session_start / session_end triggers bracket the session.
func attachRoutineForwarder(a *agent.Agent, fwd routineFirer) {
	bus := a.Bus()
	if bus == nil || fwd == nil {
		return
	}
	sub := bus.Subscribe("", 128)
	done := a.Done()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("routine forwarder: panic: %v", r)
			}
		}()
		defer bus.Unsubscribe(sub)
		fwd.Fire("session_start")
		for {
			select {
			case <-done:
				fwd.Fire("session_end")
				return
			case ev, ok := <-sub.Ch:
				if !ok {
					return
				}
				if ev.Kind == "" || routineSkipEvents[ev.Kind] {
					continue
				}
				fwd.Fire(string(ev.Kind))
			}
		}
	}()
}

// ── Speculation (feature flag "speculation", default OFF) ─────────────

var errSpeculationDisabled = errors.New("speculation: feature flag disabled")

const speculationPrompt = "You predict what a developer will ask their coding agent next. " +
	"Given the recent conversation, reply with ONE short sentence describing the most likely next request. " +
	"No preamble, no tool use."

// attachSpeculation installs an idle-time speculation engine. The flag is
// evaluated per cycle (subject = session ID) so features.set takes effect
// without restarting sessions; while disabled each cycle ends immediately
// without a model call. Ready predictions are published on the agent bus
// as "speculation_ready".
func attachSpeculation(a *agent.Agent, prov providers.Provider, fm *features.Manager) *speculation.Engine {
	if fm == nil || prov == nil {
		return nil
	}
	engine := speculation.NewEngine()
	engine.MaxDuration = 20 * time.Second
	engine.OnSpeculate = func(ctx context.Context) (*speculation.Result, error) {
		if !fm.Enabled(features.FlagSpeculation, features.EvalContext{Subject: a.SessionID()}) {
			return nil, errSpeculationDisabled
		}
		transcript := speculationTranscript(a.History(), 6, 1500)
		if transcript == "" {
			return nil, errors.New("speculation: empty history")
		}
		started := time.Now()
		resp, err := prov.Complete(ctx, providers.Request{
			Model:        a.Model(),
			SystemPrompt: speculationPrompt,
			Messages:     []providers.Message{{Role: "user", Content: transcript + "\n\nPredict the next request."}},
			MaxTokens:    120,
		})
		if err != nil {
			return nil, err
		}
		summary := strings.TrimSpace(resp.Content)
		if summary == "" {
			return nil, errors.New("speculation: empty prediction")
		}
		return &speculation.Result{Summary: summary, StartedAt: started, CompletedAt: time.Now()}, nil
	}
	engine.OnStateChange = func(_, next speculation.State) {
		if next != speculation.StateReady {
			return
		}
		if r := engine.Result(); r != nil {
			if bus := a.Bus(); bus != nil {
				bus.Emit("speculation_ready", map[string]any{"session_id": a.SessionID(), "summary": r.Summary})
			}
		}
	}
	a.SetSpeculation(engine)
	return engine
}

// speculationTranscript flattens the last n user/assistant messages into one
// prompt (tool-call pairing rules make replaying raw history unsafe).
func speculationTranscript(history []providers.Message, n, maxChars int) string {
	var picked []providers.Message
	for i := len(history) - 1; i >= 0 && len(picked) < n; i-- {
		m := history[i]
		if (m.Role == "user" || m.Role == "assistant") && strings.TrimSpace(m.Content) != "" {
			picked = append(picked, m)
		}
	}
	if len(picked) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Recent conversation:\n")
	for i := len(picked) - 1; i >= 0; i-- {
		content := picked[i].Content
		if len(content) > maxChars {
			content = content[:maxChars] + "…"
		}
		fmt.Fprintf(&b, "[%s] %s\n", picked[i].Role, content)
	}
	return b.String()
}

// ── Recalibration probe (§4.16) ───────────────────────────────────────

// recalibrationMu serialises the fingerprint load/compare/save so two
// sessions created concurrently don't both claim (or both miss) the swap.
var recalibrationMu sync.Mutex

const recalibrationTurns = 3

// applyRecalibrationProbe compares the session's model against the
// persisted fingerprint. On a model-family change it injects the
// recalibration probe (previous model's failed-hypothesis areas) into the
// system prompt for the first few turns, then persists the new fingerprint.
func applyRecalibrationProbe(a *agent.Agent, home string) {
	if home == "" {
		return
	}
	model := a.Model()
	if strings.TrimSpace(model) == "" {
		return
	}
	recalibrationMu.Lock()
	defer recalibrationMu.Unlock()
	path := filepath.Join(home, "memories", "model_fingerprint.json")
	tracker := personality.NewFingerprintTracker()
	notice, err := tracker.BootCheck(path, model)
	if err != nil {
		log.Printf("recalibration: fingerprint: %v", err)
		return
	}
	if err := tracker.SaveToFile(path); err != nil {
		log.Printf("recalibration: save fingerprint: %v", err)
	}
	if notice == "" {
		return
	}
	text := notice
	store := journal.NewFailedHypothesisStore(filepath.Join(home, "failed_hypotheses"))
	if probe := buildRecalibrationProbe(store, tracker.Previous(), 5); probe != "" {
		text += "\n" + probe
	}
	a.SetBootNotice(text, recalibrationTurns)
}
