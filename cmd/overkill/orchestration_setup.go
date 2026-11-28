package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/childruntime"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/orchestration"
	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
)

// childFactory is the child-agent template every runtime uses: exact
// configured provider routes, the shared skills, the user's instructions and
// personality, read-only when the autonomy level is readonly.
func childFactory(cfg *config.Config, workspace string) childruntime.Factory {
	factory := childruntime.Factory{Workspace: workspace, Skills: skillRegistry, Resolve: func(provider, model string) (providers.Provider, string, error) {
		return resolveChildProvider(cfg, provider, model)
	}}
	if cfg != nil {
		factory.ReadOnly = cfg.Security.AutonomyLevel == "readonly"
		factory.Instructions = cfg.Agent.Instructions
		factory.Personality = personality.Config{Level: personality.ParseLevel(cfg.Personality.Level), Language: cfg.Personality.Language}
		// Delegated children write files too: the deploy-hours wall, loop
		// detector and alerts apply to them as to the parent. A child has no
		// approval client, so a call the wall asks about is refused.
		factory.Configure = func(child *agent.Agent) { wireSafetyWalls(child, cfg, workspace) }
	}
	return factory
}

// contractDriverFactory is installed on every session's subagent manager so
// delegate_task {contract} (and the desktop's "Run autonomously") starts a
// fresh, scope-enforced child agent whose acceptance checks decide the result.
func contractDriverFactory(cfg *config.Config, workspace string, manager *subagent.Manager) func(*subagent.Contract, string) (subagent.StepDriver, error) {
	factory := childFactory(cfg, workspace)
	opts := childruntime.ContractOptions{FileState: manager.FileState()}
	if cfg != nil {
		opts.TurnMaxSteps = cfg.Orchestration.Contracts.EffectiveTurnMaxSteps()
		opts.DefaultSteps = cfg.Orchestration.Contracts.EffectiveDefaultSteps()
		opts.MaxTokens = cfg.Agent.MaxOutputTokens
	}
	return func(c *subagent.Contract, workdir string) (subagent.StepDriver, error) {
		return factory.BuildContractDriver(c, workdir, opts)
	}
}

// latsBranchWorker builds one LATS branch's child agent rooted in the
// branch's own worktree.
func latsBranchWorker(cfg *config.Config) orchestration.BranchWorkerFactory {
	return func(workdir string, child subagent.RealWorkerConfig) (subagent.WorkerRunner, error) {
		if child.MaxTokens == 0 && cfg != nil {
			child.MaxTokens = cfg.Agent.MaxOutputTokens
		}
		return childFactory(cfg, workdir).Build(child)
	}
}

// newOrchestration builds a session's orchestration service. wt may be nil
// (not a git repository): LATS then reports itself unavailable with the
// reason, contracts and conflict tracking still work.
func newOrchestration(cfg *config.Config, sessionID, workspace string, manager *subagent.Manager, wt *worktree.Manager) *orchestration.Service {
	if cfg == nil {
		cfg = config.Default()
	}
	opts := orchestration.Options{SessionID: sessionID, Workspace: workspace, Manager: manager, BranchWorker: latsBranchWorker(cfg), Config: cfg.Orchestration, Alert: conflictAlertSink(sessionID)}
	if wt != nil {
		opts.Worktrees = wt
	}
	return orchestration.New(opts)
}

// conflictAlertMu serialises conflict alert writes in this process. Each
// write is load + append + rewrite of alerts.json, so two conflicts detected
// at once (each delivered on its own goroutine) would otherwise drop one.
var conflictAlertMu sync.Mutex

// conflictAlertSink writes file conflicts to the alert store the desktop's
// Alerts list reads (<home>/alerts). The store is opened per alert so this
// process never overwrites alerts other processes appended meanwhile.
func conflictAlertSink(sessionID string) func(string) {
	home, err := overkillHomeDir()
	if err != nil || home == "" {
		return nil
	}
	dir := filepath.Join(home, "alerts")
	return func(message string) {
		conflictAlertMu.Lock()
		defer conflictAlertMu.Unlock()
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return
		}
		store := journal.NewAlertStore(dir)
		defer store.Close()
		if err := store.Load(); err != nil {
			return
		}
		_ = store.Create(journal.AlertFileConflict, message, sessionID)
	}
}

// latsService is the `overkill run --lats` race runner, built on first use.
var latsService *orchestration.Service

// runLATSRace starts a race for task and prints each branch's progress to w
// until it ends.
func runLATSRace(ctx context.Context, svc *orchestration.Service, task string, w io.Writer) (orchestration.RaceSnapshot, error) {
	id, err := svc.StartRace(tools.LATSRaceRequest{Task: task})
	if err != nil {
		return orchestration.RaceSnapshot{}, err
	}
	last := map[string]string{}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		snap, _ := svc.Race(id)
		for _, b := range snap.Branches {
			line := latsBranchLine(b)
			if last[b.ID] != line {
				last[b.ID] = line
				fmt.Fprintln(w, line)
			}
		}
		if snap.Status != orchestration.RaceRunning {
			return snap, nil
		}
		select {
		case <-ctx.Done():
			svc.CancelRace(id)
			waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if final, err := svc.WaitRace(waitCtx, id); err == nil {
				return final.(orchestration.RaceSnapshot), nil
			}
			return snap, ctx.Err()
		case <-ticker.C:
		}
	}
}

func latsBranchLine(b orchestration.BranchState) string {
	line := fmt.Sprintf("  [lats %s] %s · %s · %d tool calls", b.ID, b.Approach, b.Status, b.ToolCalls)
	if b.Scored {
		line += fmt.Sprintf(" · score %.2f", b.Score)
	}
	if b.Check != nil {
		line += fmt.Sprintf(" · check %s", map[bool]string{true: "passed", false: "failed"}[b.Check.Passed])
	}
	if b.Winner {
		line += " · WINNER"
	}
	return line
}

// latsWinnerText is the run's answer: the winner's summary and where its
// commit lives.
func latsWinnerText(snap orchestration.RaceSnapshot) string {
	for _, b := range snap.Branches {
		if !b.Winner {
			continue
		}
		text := b.Response
		switch {
		case b.Merged:
			text += "\n\n(LATS winner " + b.ID + " merged into the current branch)"
		case b.Kept && b.GitBranch != "":
			text += "\n\n(LATS winner " + b.ID + " committed on branch " + b.GitBranch + "; merge it to keep the change)"
		case b.Note != "":
			text += "\n\n(LATS winner " + b.ID + ": " + b.Note + ")"
		}
		return text
	}
	return snap.Summary
}
