package api

import (
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The TUI settings "Thinking budget" row writes thinking.budget_tokens.
func TestConfigUpdateThinkingBudgetTokens(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s, ts := newTestServer(t)
	s.cfg.Thinking.Level = config.ThinkingMedium

	got := rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "config.get", nil)))
	thinking := got["thinking"].(map[string]interface{})
	assert.EqualValues(t, 4096, thinking["budget_tokens"], "level default when no override")
	assert.Nil(t, thinking["budget_tokens_override"])

	r := readRPCResponse(t, doRPC(t, ts, "config.update", map[string]interface{}{"patch": map[string]interface{}{
		"thinking": map[string]interface{}{"budget_tokens": 12000},
	}}))
	require.Nil(t, r.Error)
	assert.Equal(t, 12000, s.cfg.Thinking.BudgetTokens)
	thinking = rpcResultMap(t, r)["thinking"].(map[string]interface{})
	assert.EqualValues(t, 12000, thinking["budget_tokens"])
	assert.EqualValues(t, 12000, thinking["budget_tokens_override"])
	assert.EqualValues(t, 4096, thinking["level_budget_tokens"])

	// null clears the override back to the level's budget.
	r = readRPCResponse(t, doRPC(t, ts, "config.update", map[string]interface{}{"patch": map[string]interface{}{
		"thinking": map[string]interface{}{"budget_tokens": nil},
	}}))
	require.Nil(t, r.Error)
	assert.Equal(t, 0, s.cfg.Thinking.BudgetTokens)

	// 500 is below the 1024 minimum Anthropic accepts.
	for _, bad := range []interface{}{-1, 1.5, "lots", 500} {
		r = readRPCResponse(t, doRPC(t, ts, "config.update", map[string]interface{}{"patch": map[string]interface{}{
			"thinking": map[string]interface{}{"budget_tokens": bad},
		}}))
		require.NotNil(t, r.Error, "budget %v should be rejected", bad)
		assert.Equal(t, InvalidParams, r.Error.Code)
	}
}

// The featuremap flagged these TUI keys as unread by Go; they are aliases the
// server accepts. Keep both spellings working.
func TestConfigUpdateKeepsTUIKeyAliases(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	s, ts := newTestServer(t)
	r := readRPCResponse(t, doRPC(t, ts, "config.update", map[string]interface{}{"patch": map[string]interface{}{
		"compaction":    map[string]interface{}{"soft_trigger_percent": 30, "hard_trigger_percent": 80},
		"cost":          map[string]interface{}{"daily_limit_usd": 2.5},
		"system_prompt": "be brief",
	}}))
	require.Nil(t, r.Error)
	assert.Equal(t, 30, s.cfg.Compaction.SoftTriggerPercent)
	assert.Equal(t, 80, s.cfg.Compaction.HardTriggerPercent)
	assert.Equal(t, 2.5, s.cfg.Cost.DailyLimitUSD)
	assert.Equal(t, "be brief", s.cfg.Agent.SystemPrompt)
	got := rpcResultMap(t, readRPCResponse(t, doRPC(t, ts, "config.get", nil)))
	assert.Equal(t, "be brief", got["system_prompt"])
}
