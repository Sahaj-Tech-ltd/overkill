package main

import (
	"context"
	"log"
	"runtime/debug"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/api"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/impossibleprobe"
)

// desktopExclusivesHost reports the exclusives desktop-server wires outside
// internal/api (runtime services, the shared session configurator and the
// ImpossibleBench ticker), so exclusives.status reflects this process.
func desktopExclusivesHost(services *runtimeServices, cfg *config.Config, home string, probe api.HostFeature) api.ExclusivesHost {
	facts := map[string]api.HostFeature{"security.impossible_bench": probe}
	// sessionContextConfigurator wires the context engines into every
	// session agent (runtime_setup.go), driven by the live config.
	facts["context.engines"] = api.HostFeature{State: "on", Reason: "every session agent gets prompt compression, reflexion notes, harness notes, standing orders and introspection notes as configured"}
	if home != "" {
		facts["personality.fingerprint"] = api.HostFeature{State: "on", Reason: "every session agent runs the recalibration probe: the model's family and context window are saved to memories/model_fingerprint.json, and a family change adds a calibration notice to the next 3 turns"}
	} else {
		facts["personality.fingerprint"] = api.HostFeature{State: "unwired", Reason: "the recalibration probe needs the Overkill home"}
	}
	if featureMgr != nil {
		facts["speculative.engine"] = api.HostFeature{State: "on", Reason: "every session agent gets the idle-time speculation engine, which predicts the next request after each turn (one extra model call) and publishes speculation_ready"}
	} else {
		facts["speculative.engine"] = api.HostFeature{State: "unwired", Reason: "no feature manager, so the speculation engine is not attached"}
	}
	if services != nil {
		base := services.base
		switch {
		case base.OuroborosWall == nil:
			facts["security.ouroboros"] = api.HostFeature{State: "unwired", Reason: "wall_ouroboros is not registered"}
		case cfg != nil && cfg.Ouroboros.Enabled:
			facts["security.ouroboros"] = api.HostFeature{State: "on", Reason: "wall_ouroboros reviews code with " + cfg.Ouroboros.Provider + " (enabled at startup)"}
		default:
			facts["security.ouroboros"] = api.HostFeature{State: "off", Reason: "ouroboros.enabled was false at startup, so wall_ouroboros answers \"Ouroboros wall disabled\"; a change applies on the next start"}
		}
		strategy := services.Compaction.Strategy()
		if strategy == "seahorse" {
			facts["memory.seahorse"] = api.HostFeature{State: "on", Reason: "compaction runs the durable Seahorse DAG in the desktop PostgreSQL; sessions also get the DAG memory tools"}
		} else {
			facts["memory.seahorse"] = api.HostFeature{State: "off", Reason: "compaction strategy resolved to " + strategy + " at startup"}
		}
		if base.PlaybooksStore != nil {
			facts["orchestration.playbooks"] = api.HostFeature{State: "on", Reason: "playbook_* tools are registered for every session (store: <home>/playbooks)"}
		}
		facts["speculative.segments"] = api.HostFeature{State: "on", Reason: "segment_* tools are registered for every session (store: <home>/segments/<session>)"}
		facts["orchestration.file_state"] = api.HostFeature{State: "on", Reason: "every session records its main agent's and sub-agents' fs and patch reads and writes; conflicts go to the Agents panel and the Alerts list"}
		facts["orchestration.contracts"] = api.HostFeature{State: "on", Reason: "every session manager has the contract driver factory: delegate_task {contract} and the contract editor's Run autonomously start a scope-enforced child with acceptance checks"}
		facts["orchestration.lats"] = api.HostFeature{State: "on", Reason: "every session gets lats_race and /lats: parallel child agents in per-branch git worktrees with winner-cancel (git workspaces only)"}
		if base.RegressionBank != nil {
			facts["security.test_walls"] = api.HostFeature{State: "on", Reason: "partial. Live for every session: regression bank tools (regression_record/list/verify) and the architecture wall tool. Not wired: test-quality scoring (no caller) and the truth-source wall (no response filter installed)"}
		}
	}
	return api.ExclusivesHost{Home: home, Features: facts}
}

// startDesktopImpossibleProbe arms the ImpossibleBench ticker for
// desktop-server, as the daemon does for other front ends: every 15 minutes,
// while the impossible_probe flag is on, it runs the default probes against
// the desktop's default model. It never writes to stdout, which carries the
// desktop readiness line. The returned stop waits for the ticker to exit.
func startDesktopImpossibleProbe(ctx context.Context, cfg *config.Config) (api.HostFeature, func()) {
	responder := desktopProbeResponder(cfg)
	if responder == nil {
		return api.HostFeature{State: "unwired", Reason: "no usable default provider for probe calls"}, func() {}
	}
	if featureMgr == nil {
		return api.HostFeature{State: "unwired", Reason: "no feature manager to gate the probe ticker"}, func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				log.Printf("desktop-server: impossible probe ticker panic: %v\n%s", r, debug.Stack())
			}
		}()
		t := time.NewTicker(impossibleProbeInterval)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				if featureMgr.Enabled(features.FlagImpossibleProbe, features.EvalContext{}) {
					runImpossibleProbes(runCtx, responder)
				}
			}
		}
	}()
	return api.HostFeature{State: "on", Reason: "desktop-server runs the ImpossibleBench probes against " + cfg.Agent.DefaultModel + " every 15 minutes; results go to the backend log"}, func() {
		cancel()
		<-done
	}
}

// desktopProbeResponder answers probes with the desktop's default provider
// and model. nil when none is usable.
func desktopProbeResponder(cfg *config.Config) impossibleprobe.Responder {
	if cfg == nil || len(cfg.Providers) == 0 {
		return nil
	}
	pc := cfg.Providers[0]
	for _, candidate := range cfg.Providers {
		if candidate.Name == cfg.Agent.DefaultProvider {
			pc = candidate
			break
		}
	}
	model := strings.TrimSpace(cfg.Agent.DefaultModel)
	if model == "" && len(pc.Models) > 0 {
		model = pc.Models[0].ID
	}
	if model == "" {
		return nil
	}
	prov, err := providers.NewProvider(providers.FactoryConfig{
		Name: pc.Name, Type: pc.Type, APIKey: pc.APIKey, AuthType: pc.AuthType,
		BaseURL: pc.BaseURL, Headers: pc.Headers, Models: pc.ProviderModels(),
	})
	if err != nil {
		return nil
	}
	return providerProbeResponder(prov, model)
}
