package api

import (
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/require"
)

func exclusivesByID(t *testing.T, s *Server) map[string]map[string]interface{} {
	t.Helper()
	got := funRPC(t, s, "exclusives.status", nil)
	items := got["items"].([]interface{})
	out := make(map[string]map[string]interface{}, len(items))
	for _, raw := range items {
		item := raw.(map[string]interface{})
		out[item["id"].(string)] = item
	}
	return out
}

func TestExclusivesStatusCatalogue(t *testing.T) {
	s := funServer("subtle")
	got := funRPC(t, s, "exclusives.status", nil)
	items := got["items"].([]interface{})
	require.Len(t, items, 43)

	perSection := map[string]int{}
	seen := map[string]bool{}
	for _, raw := range items {
		item := raw.(map[string]interface{})
		id := item["id"].(string)
		require.False(t, seen[id], "duplicate id %s", id)
		seen[id] = true
		perSection[item["section"].(string)]++
		require.NotEmpty(t, item["name"], id)
		require.NotEmpty(t, item["reason"], id)
		require.Contains(t, []string{"on", "off", "unwired", "unavailable"}, item["state"], id)
	}
	// Row counts per section, as on website/exclusives.html, with the drift
	// row split into the plan-vs-codebase detector and the behaviour baseline.
	require.Equal(t, map[string]int{
		"Personality & Soul":              10,
		"Situational Awareness":           2,
		"Security & Trust":                9,
		"Multi-Agent & Orchestration":     4,
		"Memory & Context":                1,
		"Execution & Control":             2,
		"Diagnostics & Observability":     4,
		"Speculative Execution & Tooling": 3,
		"Agent Architecture":              1,
		"Session Tools":                   7,
	}, perSection)

	byID := exclusivesByID(t, s)
	require.Equal(t, "personality.level", byID["personality.cooking"]["config_key"])
	require.Equal(t, "/estop or Stop all agents (estop RPC)", byID["control.estop"]["how"])
	require.Equal(t, "unavailable", byID["security.encryption"]["state"])
	require.Equal(t, "unavailable", byID["personality.doom"]["state"])
	require.Equal(t, "unwired", byID["orchestration.lats"]["state"])
}

func TestExclusivesStatusFollowsLiveWiring(t *testing.T) {
	s := funServer("subtle")
	byID := exclusivesByID(t, s)
	// On: personality level subtle drives the personality features.
	require.Equal(t, "on", byID["personality.movie_quotes"]["state"])
	require.Equal(t, "on", byID["personality.cooking"]["state"])
	// Off by default: rewriter.
	require.Equal(t, "off", byID["security.rewriter"]["state"])
	// No host report: host-wired features are unwired, not guessed.
	require.Equal(t, "unwired", byID["personality.fingerprint"]["state"])
	require.Equal(t, "unwired", byID["security.impossible_bench"]["state"])
	require.Equal(t, "unwired", byID["diagnostics.behaviour_drift"]["state"])
	// The intent check needs no host: it runs on the session's folder.
	require.Equal(t, "on", byID["diagnostics.drift"]["state"])
	require.Equal(t, "drift.intent_enabled", byID["diagnostics.drift"]["config_key"])

	// config.update switches change the reported state.
	s.featureMgr = features.NewManager()
	s.featureMgr.RegisterBuiltins()
	s.featuresPath = ""
	t.Setenv("OVERKILL_HOME", t.TempDir())
	_, rpcErr := s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"personality":{"level":"off"},"rewriter":{"enabled":true}}}`))
	require.Nil(t, rpcErr)
	byID = exclusivesByID(t, s)
	require.Equal(t, "off", byID["personality.movie_quotes"]["state"])
	require.Equal(t, "off", byID["personality.cooking"]["state"])
	require.Equal(t, "on", byID["security.rewriter"]["state"])

	// Host-wired + feature flag: on only when both hold.
	s.ConfigureExclusives(ExclusivesHost{Home: t.TempDir(), Features: map[string]HostFeature{
		"security.impossible_bench": {State: "on", Reason: "ticker armed"},
		"personality.fingerprint":   {State: "on", Reason: "probe runs"},
	}})
	byID = exclusivesByID(t, s)
	require.Equal(t, "off", byID["security.impossible_bench"]["state"])
	require.Equal(t, "on", byID["personality.fingerprint"]["state"])
	require.Equal(t, "on", byID["diagnostics.drift"]["state"])
	require.Equal(t, "on", byID["diagnostics.behaviour_drift"]["state"])
	require.Contains(t, byID["diagnostics.behaviour_drift"]["reason"], "not what it builds")
	_, rpcErr = s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"drift":{"intent_enabled":false}}}`))
	require.Nil(t, rpcErr)
	require.Equal(t, "off", exclusivesByID(t, s)["diagnostics.drift"]["state"])
	_, rpcErr = s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"features":{"impossible_probe":true}}}`))
	require.Nil(t, rpcErr)
	require.Equal(t, "on", exclusivesByID(t, s)["security.impossible_bench"]["state"])

	// Tool-backed rows look at the session tool registry.
	require.Equal(t, "unwired", exclusivesByID(t, s)["orchestration.playbooks"]["state"])
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewPlaybookCreateTool(nil)))
	s.toolRegistry = reg
	require.Equal(t, "on", exclusivesByID(t, s)["orchestration.playbooks"]["state"])
}

func TestExclusivesSeahorseAndReceipts(t *testing.T) {
	s := funServer("subtle")
	s.cfg.Compaction.Strategy = "lcm"
	byID := exclusivesByID(t, s)
	require.Equal(t, "off", byID["memory.seahorse"]["state"])
	require.Contains(t, byID["security.receipts"]["reason"], "0 across 0 live sessions")

	s.agents["x"] = agent.New(agent.Config{SessionID: "x", Tools: tools.NewRegistry(), Model: "fixture"})
	defer s.agents["x"].Shutdown()
	require.Contains(t, exclusivesByID(t, s)["security.receipts"]["reason"], "across 1 live sessions")
}

func TestConfigUpdateExclusiveKeys(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s := funServer("subtle")
	s.featureMgr = features.NewManager()
	s.featureMgr.RegisterBuiltins()

	_, rpcErr := s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"personality":{"level":"full","language":"pt-BR"},"features":{"speculation":true},"compaction":{"strategy":"lcm"}}}`))
	require.Nil(t, rpcErr)
	require.Equal(t, "full", s.cfg.Personality.Level)
	require.Equal(t, "pt-BR", s.cfg.Personality.Language)
	require.Equal(t, "lcm", s.cfg.Compaction.Strategy)
	require.True(t, s.featureMgr.Enabled(features.FlagSpeculation, features.EvalContext{}))
	require.Equal(t, "full", funRPC(t, s, "personality.status", nil)["level"])

	// A bad value leaves the whole patch unapplied.
	for _, patch := range []string{
		`{"patch":{"personality":{"level":"loud"},"rewriter":{"enabled":true}}}`,
		`{"patch":{"rewriter":{"enabled":"yes"}}}`,
		`{"patch":{"ouroboros":{"enabled":true}}}`,
		`{"patch":{"compaction":{"strategy":"seahorse"}}}`, // needs PostgreSQL
		`{"patch":{"features":{"no_such_flag":true}}}`,
		`{"patch":{"personality":{"language":"not a tag"}}}`,
		`{"patch":{"drift":{"intent_enabled":"yes"}}}`,
	} {
		_, rpcErr = s.handleConfigUpdate(t.Context(), []byte(patch))
		require.NotNil(t, rpcErr, patch)
		require.Equal(t, InvalidParams, rpcErr.Code, patch)
	}
	require.False(t, s.cfg.Rewriter.Enabled)
	require.Equal(t, "full", s.cfg.Personality.Level)

	got := funRPC(t, s, "config.get", nil)
	require.Equal(t, map[string]interface{}{"level": "full", "language": "pt-BR"}, got["personality"])
	require.Equal(t, map[string]interface{}{"enabled": false}, got["rewriter"])
	require.Equal(t, "lcm", got["compaction"].(map[string]interface{})["strategy"])
	require.Equal(t, true, got["features"].(map[string]interface{})["speculation"])
	require.Equal(t, false, got["ouroboros"].(map[string]interface{})["enabled"])
}

func TestConfigUpdateOuroborosNeedsCredentials(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	t.Setenv("FIXTUREREVIEW_API_KEY", "")
	cfg := config.Default()
	cfg.Ouroboros.Provider = "fixturereview"
	s := &Server{cfg: cfg}
	_, rpcErr := s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"ouroboros":{"enabled":true}}}`))
	require.NotNil(t, rpcErr)
	require.Contains(t, rpcErr.Message, "FIXTUREREVIEW_API_KEY")
	t.Setenv("FIXTUREREVIEW_API_KEY", "test-only")
	_, rpcErr = s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"ouroboros":{"enabled":true}}}`))
	require.Nil(t, rpcErr)
	require.True(t, s.cfg.Ouroboros.Enabled)
}

func TestExclusivesCavemanRowCarriesPromptCompression(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s := funServer("subtle")
	row := exclusivesByID(t, s)["personality.caveman"]
	require.Equal(t, "compaction.prompt_compress", row["config_key"])
	require.Equal(t, "unwired", row["state"], "without the host's context engines the switch does nothing")

	s.ConfigureExclusives(ExclusivesHost{Home: t.TempDir(), Features: map[string]HostFeature{"context.engines": {State: "on"}}})
	row = exclusivesByID(t, s)["personality.caveman"]
	require.Equal(t, "off", row["state"])
	require.Contains(t, row["reason"], "caveman directives are always on")

	_, rpcErr := s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"compaction":{"prompt_compress":true}}}`))
	require.Nil(t, rpcErr)
	require.True(t, s.cfg.Compaction.PromptCompress)
	row = exclusivesByID(t, s)["personality.caveman"]
	require.Equal(t, "on", row["state"])
	require.Contains(t, row["reason"], "70%")
}

func TestConfigUpdateContextEngineSwitches(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s := funServer("subtle")
	_, rpcErr := s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"reflexion":{"enabled":false},"harness_digest":{"enabled":false},"standing_orders":{"inject":false},"introspection":{"inject":false}}}`))
	require.Nil(t, rpcErr)
	require.False(t, s.cfg.Reflexion.Enabled)
	require.False(t, s.cfg.HarnessDigest.Enabled)
	require.False(t, s.cfg.StandingOrders.Inject)
	require.False(t, s.cfg.Introspection.Inject)

	_, rpcErr = s.handleConfigUpdate(t.Context(), []byte(`{"patch":{"reflexion":{"enabled":"yes"},"standing_orders":{"inject":true}}}`))
	require.NotNil(t, rpcErr)
	require.False(t, s.cfg.StandingOrders.Inject, "an invalid patch changes nothing")

	got, rpcErr := s.handleConfigGet(t.Context(), nil)
	require.Nil(t, rpcErr)
	res := got.(*ConfigGetResult)
	require.Equal(t, false, res.Reflexion["enabled"])
	require.Equal(t, false, res.StandingOrders["inject"])
	require.Equal(t, false, res.Compaction["prompt_compress"])
}
