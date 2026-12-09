package api

import (
	"context"
	"sync"
	"time"
)

// buildVersion is the binary's release version (cmd/overkill sets it from
// main.Version at startup via SetBuildVersion). It is reported by the
// health.check RPC so frontends can show the real build, not the config
// schema number.
var (
	buildVersionMu sync.RWMutex
	buildVersion   = "dev"
)

// SetBuildVersion records the running binary's version for health.check.
func SetBuildVersion(v string) {
	if v == "" {
		return
	}
	buildVersionMu.Lock()
	buildVersion = v
	buildVersionMu.Unlock()
}

// BuildVersion returns the version recorded by SetBuildVersion.
func BuildVersion() string {
	buildVersionMu.RLock()
	defer buildVersionMu.RUnlock()
	return buildVersion
}

// HealthCheckProvider describes the default provider the server will use for
// new turns. It reports only configuration facts; credentials are never read.
type HealthCheckProvider struct {
	Name       string `json:"name"`
	Model      string `json:"model"`
	Configured bool   `json:"configured"`
	Type       string `json:"type,omitempty"`
}

// HealthCheckResult is the health.check RPC result: the status.health fields
// plus the build version, server uptime and provider status.
type HealthCheckResult struct {
	Status        string               `json:"status"`
	Version       int                  `json:"version"`
	AppVersion    string               `json:"app_version"`
	UptimeSeconds float64              `json:"uptime_s"`
	StartedAt     string               `json:"started_at,omitempty"`
	Provider      *HealthCheckProvider `json:"provider,omitempty"`
	Providers     int                  `json:"providers"`
	Coordination  map[string]bool      `json:"coordination,omitempty"`
}

// handleHealthCheck serves health.check (the TUI header/sidebar version and
// the settings Status tab). Unlike status.health it reports the binary
// version, uptime and whether the default provider is present in config.
func (s *Server) handleHealthCheck(_ context.Context, _ []byte) (interface{}, *RPCError) {
	out := &HealthCheckResult{Status: "ok", AppVersion: BuildVersion()}
	if !s.startedAt.IsZero() {
		out.UptimeSeconds = time.Since(s.startedAt).Round(time.Second).Seconds()
		out.StartedAt = s.startedAt.UTC().Format(time.RFC3339)
	}
	s.mu.RLock()
	if s.cfg != nil {
		out.Version = s.cfg.Version
		out.Providers = len(s.cfg.Providers)
		p := &HealthCheckProvider{Name: s.cfg.Agent.DefaultProvider, Model: s.cfg.Agent.DefaultModel}
		for _, pc := range s.cfg.Providers {
			if pc.Name == p.Name {
				p.Configured = true
				p.Type = pc.Type
				break
			}
		}
		if p.Name != "" {
			out.Provider = p
		}
	}
	s.mu.RUnlock()
	if out.Provider != nil && !out.Provider.Configured {
		out.Status = "degraded"
	}
	out.Coordination = s.CoordinationStatus()
	return out, nil
}
