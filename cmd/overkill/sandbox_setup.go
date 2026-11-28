package main

import (
	"context"
	"log"
	"path/filepath"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/deployhours"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/sandbox"
)

// commandSandbox is the Docker sandbox for a gateway or one-shot entry point
// (nil when security.sandbox_enabled is off). It never falls back to host
// execution: when Docker is missing the shell tools fail with the reason.
func commandSandbox(cfg *config.Config, workspace string) *sandbox.Docker {
	if cfg == nil {
		return nil
	}
	return sandbox.ForCommand(context.Background(), cfg.Security.SandboxEnabled, cfg.Security.Sandbox, workspace, func(msg string) {
		log.Printf("sandbox: %s", msg)
	})
}

// sessionSandbox is the sandbox for one session's tools. Unlike
// commandSandbox it refuses up front, so a session never starts with a
// sandbox that cannot run.
func sessionSandbox(ctx context.Context, cfg *config.Config, workspace string) (*sandbox.Docker, error) {
	if cfg == nil || !cfg.Security.SandboxEnabled {
		return nil, nil
	}
	sb, err := sandbox.New(cfg.Security.Sandbox, workspace)
	if err != nil {
		return nil, err
	}
	if err := sb.Require(ctx); err != nil {
		return nil, err
	}
	return sb, nil
}

// wireSafetyWalls installs the deploy-hours wall, the loop detector and the
// alert store on an agent built outside the API server (overkill run, chat
// gateways). Server sessions get the same from internal/api.
func wireSafetyWalls(a *agent.Agent, cfg *config.Config, workspace string) {
	if a == nil || cfg == nil {
		return
	}
	a.SetLoopDetection(cfg.LoopDetection)
	gate, err := deployhours.New(cfg.DeployHours, deployhours.WithBranchResolver(deployhours.GitBranchResolver(workspace)))
	if err != nil {
		log.Printf("deploy_hours: %v (wall not installed)", err)
	} else {
		a.SetDeployHoursGate(gate)
	}
	if home, err := overkillHomeDir(); err == nil {
		a.SetAlertSink(&cliAlertSink{dir: filepath.Join(home, "alerts")})
	}
}

// cliAlertSink appends to <home>/alerts like the behaviour monitor does.
type cliAlertSink struct {
	mu    sync.Mutex
	dir   string
	store *journal.AlertStore
}

func (c *cliAlertSink) Create(kind, message, sessionID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store == nil {
		c.store = journal.NewAlertStore(c.dir)
	}
	if err := c.store.Load(); err != nil {
		return err
	}
	return c.store.Create(journal.AlertType(kind), message, sessionID)
}
