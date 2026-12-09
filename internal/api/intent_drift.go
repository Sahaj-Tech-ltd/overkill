package api

import (
	"context"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/drift"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plan"
)

// intentDriftTimeout bounds one background intent check (repository
// listing, manifests, git). It is an operational guard, not a rule.
const intentDriftTimeout = 2 * time.Minute

// intentState is the plan-versus-codebase drift state of this server.
type intentState struct {
	mu      sync.Mutex
	running map[string]bool // session IDs with a check in flight
	checks  int
	last    *drift.IntentReport
	lastErr string
	alerted int
	// enabled, once set by config.update (drift.intent_enabled), overrides
	// the [drift] section each session captured when it was created, so
	// the switch applies to running sessions too.
	enabled *bool
	// done, when set, is called after each background check (tests).
	done func()
}

// setEnabled records a live drift.intent_enabled change.
func (st *intentState) setEnabled(on bool) {
	st.mu.Lock()
	st.enabled = &on
	st.mu.Unlock()
}

// intentInputs are what one session's check reads besides the repository.
type intentInputs struct {
	sessionID string
	workspace string
	home      string
	cfg       config.DriftConfig
	goal      func(context.Context, string) (*agent.Goal, error)
	plan      func(context.Context, string) (*plan.Plan, error)
}

// checkIntentAsync runs the intent check for one session in the background
// after a turn; a check already running for the session is not doubled.
func (st *intentState) checkIntentAsync(in intentInputs) {
	if in.workspace == "" {
		return
	}
	st.mu.Lock()
	on := in.cfg.IntentEnabled
	if st.enabled != nil {
		on = *st.enabled
	}
	if !on {
		st.mu.Unlock()
		return
	}
	if st.running == nil {
		st.running = map[string]bool{}
	}
	if st.running[in.sessionID] {
		st.mu.Unlock()
		return
	}
	st.running[in.sessionID] = true
	st.mu.Unlock()
	go func() {
		defer func() {
			st.mu.Lock()
			delete(st.running, in.sessionID)
			done := st.done
			st.mu.Unlock()
			if done != nil {
				done()
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), intentDriftTimeout)
		defer cancel()
		report, alerted, err := runIntentCheck(ctx, in)
		st.mu.Lock()
		defer st.mu.Unlock()
		st.checks++
		if err != nil {
			st.lastErr = err.Error()
			log.Printf("drift: intent check: %v", err)
			return
		}
		st.lastErr = ""
		st.last = report
		st.alerted += alerted
	}()
}

func runIntentCheck(ctx context.Context, in intentInputs) (*drift.IntentReport, int, error) {
	src := drift.SourceInput{Workspace: in.workspace, Home: in.home, InstructionFiles: in.cfg.Instructions()}
	if in.goal != nil {
		if g, err := in.goal(ctx, in.sessionID); err == nil && g != nil {
			src.Goal = g.Text
		}
	}
	if in.plan != nil {
		if p, err := in.plan(ctx, in.sessionID); err == nil && p != nil {
			src.PlanTitle = p.Title
			for _, item := range p.Items {
				src.PlanItems = append(src.PlanItems, item.Text)
			}
		}
	}
	var store *drift.IntentStore
	if in.home != "" {
		store = drift.NewIntentStore(filepath.Join(in.home, "drift", "intent"))
	}
	report, err := drift.CheckIntent(ctx, drift.IntentCheck{
		Workspace: in.workspace, Sources: drift.GatherSources(src), Store: store,
		Inventory: drift.InventoryOptions{MaxFiles: in.cfg.MaxFiles()},
	})
	if err != nil {
		return nil, 0, err
	}
	alerted := 0
	if in.home != "" {
		if alerted, err = drift.AlertNewDivergences(filepath.Join(in.home, "alerts"), store, report, in.sessionID); err != nil {
			log.Printf("drift: intent alerts: %v", err)
		}
	}
	return report, alerted, nil
}

// snapshot returns the state for exclusives.status.
func (st *intentState) snapshot() (checks int, last *drift.IntentReport, lastErr string, alerted int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.checks, st.last, st.lastErr, st.alerted
}
