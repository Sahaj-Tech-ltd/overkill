package api

import (
	"context"
	"fmt"
	"log"
	"sort"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/extensions"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// startPlugins launches the plugin host (once per process) and keeps every
// tool registry this server owns in sync with plugin tools. Called from
// StartBackground.
func (s *Server) startPlugins(ctx context.Context) error {
	if s.pluginHost == nil {
		return nil
	}
	s.pluginHost.SetRegistries(s.pluginRegistries)
	return s.pluginHost.Start(ctx)
}

// pluginRegistries is the server registry plus every live session registry.
func (s *Server) pluginRegistries() []*tools.Registry {
	out := []*tools.Registry{s.toolRegistry}
	s.mu.RLock()
	for _, runtime := range s.sessionRuntimes {
		if runtime != nil && runtime.Tools != nil {
			out = append(out, runtime.Tools)
		}
	}
	s.mu.RUnlock()
	return out
}

// attachPlugins connects a new session agent and its registry to the plugin
// host: plugin tools, slash commands, context providers and event hooks.
func (s *Server) attachPlugins(a *agent.Agent, registry *tools.Registry, sessionID string, base func(context.Context, string) string) {
	if s.pluginHost == nil || a == nil {
		return
	}
	s.pluginHost.SyncRegistry(registry)
	s.pluginHost.AttachAgent(a, sessionID)
	a.SetContextProvider(s.pluginHost.ContextProvider(base))
}

// pluginsBackend is the extensions backend for the live plugin host.
func (s *Server) pluginsBackend() extensions.Backend {
	if s.pluginHost == nil {
		return nil
	}
	return extensions.NewLivePluginsBackend(s.pluginHost.Root(), s.pluginHost.Status, s.setPluginEnabled)
}

// setPluginEnabled applies a plugin on/off switch now and persists it in
// plugins.disabled.
func (s *Server) setPluginEnabled(name string, enabled bool) error {
	if s.pluginHost == nil {
		return fmt.Errorf("plugins are turned off (plugins.enabled = false)")
	}
	if err := s.pluginHost.SetEnabled(name, enabled); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return nil
	}
	disabled := make([]string, 0, len(s.cfg.Plugins.Disabled)+1)
	for _, d := range s.cfg.Plugins.Disabled {
		if d != name {
			disabled = append(disabled, d)
		}
	}
	if !enabled {
		disabled = append(disabled, name)
	}
	sort.Strings(disabled)
	next := *s.cfg
	next.Plugins.Disabled = disabled
	path, err := next.PersistencePath()
	if err == nil {
		err = next.Save(path)
	}
	if err != nil {
		log.Printf("api: plugins: save plugins.disabled: %v", err)
		return fmt.Errorf("plugin %s turned %s for now, but saving plugins.disabled failed: %w", name, onOff(enabled), err)
	}
	s.cfg.Plugins.Disabled = disabled
	return nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// PluginsStatusResult is plugins.status.
type PluginsStatusResult struct {
	Enabled  bool                  `json:"enabled"`
	Root     string                `json:"root"`
	Plugins  []plugin.Status       `json:"plugins"`
	Commands []plugin.SlashCommand `json:"commands"`
	Reason   string                `json:"reason,omitempty"`
	// Launched lists plugins a rescan found newly installed and started.
	Launched []string `json:"launched,omitempty"`
}

// handlePlugins serves plugins.status {rescan?} and plugins.toggle {name,
// enabled}. rescan=true first picks up plugins installed or removed since
// the backend started, so a new install loads without a restart.
func (s *Server) handlePlugins(_ context.Context, method string, params []byte) (interface{}, *RPCError) {
	if s.pluginHost == nil {
		return &PluginsStatusResult{Enabled: false, Plugins: []plugin.Status{}, Commands: []plugin.SlashCommand{}, Reason: "plugins are not loaded in this process (plugins.enabled = false, or this runtime has no plugin host)"}, nil
	}
	if method == "plugins.toggle" {
		var p struct {
			Name    string `json:"name"`
			Enabled *bool  `json:"enabled"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		if p.Name == "" || p.Enabled == nil {
			return nil, &RPCError{Code: InvalidParams, Message: "name and enabled are required"}
		}
		if err := s.setPluginEnabled(p.Name, *p.Enabled); err != nil {
			return nil, &RPCError{Code: InvalidRequest, Message: err.Error()}
		}
	}
	var launched []string
	if method == "plugins.status" && len(params) > 0 {
		var p struct {
			Rescan bool `json:"rescan"`
		}
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
		if p.Rescan {
			var err error
			if launched, err = s.pluginHost.Rescan(); err != nil {
				return nil, &RPCError{Code: InternalError, Message: "rescan plugins: " + err.Error()}
			}
		}
	}
	statuses := s.pluginHost.Status()
	if statuses == nil {
		statuses = []plugin.Status{}
	}
	commands := s.pluginHost.SlashCommands()
	if commands == nil {
		commands = []plugin.SlashCommand{}
	}
	return &PluginsStatusResult{Enabled: true, Root: s.pluginHost.Root(), Plugins: statuses, Commands: commands, Launched: launched}, nil
}
