package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleHealthCheckReportsVersionUptimeAndProvider(t *testing.T) {
	s, ts := newTestServer(t)
	s.startedAt = time.Now().Add(-90 * time.Second)
	s.cfg.Providers = []config.ProviderConfig{{Name: "openai", Type: "openai"}}
	SetBuildVersion("1.2.3-test")
	t.Cleanup(func() { SetBuildVersion("dev") })

	r := readRPCResponse(t, doRPC(t, ts, "health.check", nil))
	require.Nil(t, r.Error)
	raw, _ := json.Marshal(r.Result)
	var hc HealthCheckResult
	require.NoError(t, json.Unmarshal(raw, &hc))

	assert.Equal(t, "ok", hc.Status)
	assert.Equal(t, 1, hc.Version)
	assert.Equal(t, "1.2.3-test", hc.AppVersion)
	assert.GreaterOrEqual(t, hc.UptimeSeconds, 89.0)
	assert.Equal(t, 1, hc.Providers)
	require.NotNil(t, hc.Provider)
	assert.Equal(t, "openai", hc.Provider.Name)
	assert.Equal(t, "gpt-5", hc.Provider.Model)
	assert.True(t, hc.Provider.Configured)
	assert.Equal(t, "openai", hc.Provider.Type)
}

func TestHandleHealthCheckDegradedWhenDefaultProviderMissing(t *testing.T) {
	_, ts := newTestServer(t) // default provider "openai", no providers configured

	r := readRPCResponse(t, doRPC(t, ts, "health.check", nil))
	require.Nil(t, r.Error)
	raw, _ := json.Marshal(r.Result)
	var hc HealthCheckResult
	require.NoError(t, json.Unmarshal(raw, &hc))

	assert.Equal(t, "degraded", hc.Status)
	require.NotNil(t, hc.Provider)
	assert.False(t, hc.Provider.Configured)
	assert.Equal(t, 0, hc.Providers)
}
