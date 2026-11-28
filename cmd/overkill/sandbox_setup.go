package main

import (
	"context"
	"log"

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
