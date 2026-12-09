package main

import (
	"context"
	"fmt"
	"os"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin/pluginhost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// daemonPluginHost is the daemon's shared plugin host (started by the
// daemon's API server), so gateway agents built inside the daemon reuse the
// running plugins instead of launching their own copies.
var daemonPluginHost *pluginhost.Host

// startCommandPlugins runs installed plugins for a one-shot or gateway
// command: it starts host (pluginhost.New(cfg), or the runtime services'
// host), keeps reg in sync with plugin tools and waits up to
// plugins.start_timeout_sec so the tools exist on the first turn. A nil host
// (plugins.enabled = false) is a no-op. The caller defers the returned stop.
func startCommandPlugins(ctx context.Context, host *pluginhost.Host, reg *tools.Registry) (*pluginhost.Host, func()) {
	if host == nil {
		return nil, func() {}
	}
	if err := host.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "plugins: %v\n", err)
		host.Stop()
		return nil, func() {}
	}
	if reg != nil {
		host.Attach(reg)
	}
	host.WaitReady(ctx)
	return host, host.Stop
}

// attachCommandAgent connects an agent to a plugin host: plugin slash
// commands, event hooks and context providers (appended to base, which may
// be nil).
func attachCommandAgent(host *pluginhost.Host, a *agent.Agent, sessionID string, base func(context.Context, string) string) {
	if host == nil || a == nil {
		return
	}
	host.AttachAgent(a, sessionID)
	a.SetContextProvider(host.ContextProvider(base))
}

// attachSharedPlugins attaches a registry and agent to an already running
// host (the daemon's) and returns a detach function.
func attachSharedPlugins(host *pluginhost.Host, reg *tools.Registry, a *agent.Agent, sessionID string) func() {
	if host == nil {
		return func() {}
	}
	if reg != nil {
		host.Attach(reg)
	}
	attachCommandAgent(host, a, sessionID, nil)
	return func() {
		if reg != nil {
			host.Detach(reg)
		}
	}
}
