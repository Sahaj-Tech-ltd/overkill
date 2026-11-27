package main

import (
	"context"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/api"
	"github.com/Sahaj-Tech-ltd/overkill/internal/compaction"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/playbooks"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
)

func TestDesktopExclusivesHostReportsStartupWiring(t *testing.T) {
	cfg := config.Default()
	history, err := compaction.NewHistoryFactory(context.Background(), cfg.Compaction, nil)
	if err != nil {
		t.Fatal(err)
	}
	services := &runtimeServices{Compaction: history}
	services.base.OuroborosWall = walls.NewOuroborosWall(walls.OuroborosConfig{})
	services.base.PlaybooksStore = playbooks.NewStore(t.TempDir())
	probe := api.HostFeature{State: "unwired", Reason: "no provider"}

	host := desktopExclusivesHost(services, cfg, "home", probe)
	if host.Home != "home" {
		t.Fatalf("home = %q", host.Home)
	}
	want := map[string]string{
		"security.ouroboros":        "off", // disabled at startup
		"memory.seahorse":           "off", // no PostgreSQL: lcm
		"personality.fingerprint":   "on",
		"orchestration.playbooks":   "on",
		"speculative.segments":      "on",
		"security.impossible_bench": "unwired",
	}
	for id, state := range want {
		if got := host.Features[id].State; got != state {
			t.Errorf("%s = %q (%s), want %q", id, got, host.Features[id].Reason, state)
		}
	}

	cfg.Ouroboros.Enabled, cfg.Ouroboros.Provider = true, "reviewer"
	if got := desktopExclusivesHost(services, cfg, "", probe); got.Features["security.ouroboros"].State != "on" || got.Features["personality.fingerprint"].State != "unwired" {
		t.Fatalf("enabled ouroboros / no home: %+v", got.Features)
	}
}

func TestDesktopImpossibleProbeNeedsProvider(t *testing.T) {
	feature, stop := startDesktopImpossibleProbe(context.Background(), &config.Config{})
	defer stop()
	if feature.State != "unwired" {
		t.Fatalf("state = %q, want unwired without a provider", feature.State)
	}
	if desktopProbeResponder(nil) != nil {
		t.Fatal("nil config must not build a responder")
	}
}
