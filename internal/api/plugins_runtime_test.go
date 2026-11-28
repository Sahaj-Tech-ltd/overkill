package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/extensions"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin/pluginhost"
)

func TestPluginsStatusWithoutHostIsHonest(t *testing.T) {
	s := NewServer(ServerConfig{Config: config.Default()})
	res, rpcErr := s.handlePlugins(context.Background(), "plugins.status", nil)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	out := res.(*PluginsStatusResult)
	if out.Enabled || out.Reason == "" || out.Plugins == nil || out.Commands == nil {
		t.Fatalf("status = %+v", out)
	}
}

func TestPluginsStatusAndToggleWithHost(t *testing.T) {
	cfg := config.Default()
	cfg.Plugins.Dir = t.TempDir()
	host := pluginhost.New(cfg)
	s := NewServer(ServerConfig{Config: cfg, PluginHost: host, ExtensionsManager: extensions.NewManager()})
	if err := s.startPlugins(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer host.Stop()
	res, rpcErr := s.handlePlugins(context.Background(), "plugins.status", nil)
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	out := res.(*PluginsStatusResult)
	if !out.Enabled || out.Root != cfg.Plugins.Dir || len(out.Plugins) != 0 {
		t.Fatalf("status = %+v", out)
	}
	params, _ := json.Marshal(map[string]any{"name": "missing", "enabled": false})
	if _, rpcErr := s.handlePlugins(context.Background(), "plugins.toggle", params); rpcErr == nil {
		t.Fatal("toggling an unknown plugin succeeded")
	}
	params, _ = json.Marshal(map[string]any{"name": "missing"})
	if _, rpcErr := s.handlePlugins(context.Background(), "plugins.toggle", params); rpcErr == nil || rpcErr.Code != InvalidParams {
		t.Fatalf("missing enabled flag: %+v", rpcErr)
	}
	res, rpcErr = s.handlePlugins(context.Background(), "plugins.status", []byte(`{"rescan":true}`))
	if rpcErr != nil || !res.(*PluginsStatusResult).Enabled || len(res.(*PluginsStatusResult).Launched) != 0 {
		t.Fatalf("rescan of an empty folder = %+v, %+v", res, rpcErr)
	}
	if _, rpcErr := s.handlePlugins(context.Background(), "plugins.status", []byte(`{"rescan":"yes"}`)); rpcErr == nil || rpcErr.Code != InvalidParams {
		t.Fatalf("bad rescan flag: %+v", rpcErr)
	}
	if s.pluginsBackend() == nil {
		t.Fatal("live plugins backend not available")
	}
}
