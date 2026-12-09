package config

import (
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/stretchr/testify/require"
)

func TestParseFallbackModel(t *testing.T) {
	p, m := ParseFallbackModel("openrouter/anthropic/claude-sonnet-4")
	require.Equal(t, "openrouter", p)
	require.Equal(t, "anthropic/claude-sonnet-4", m)
	p, m = ParseFallbackModel(" groq ")
	require.Equal(t, "groq", p)
	require.Empty(t, m)
}

func TestWithFallbacksBuildsChain(t *testing.T) {
	primary := providers.NewMockProvider("primary", nil, func(providers.Request) (providers.Response, error) {
		return providers.Response{}, &providers.HTTPError{StatusCode: 503}
	})
	var gotModel string
	backup := providers.NewMockProvider("backup", nil, func(r providers.Request) (providers.Response, error) {
		gotModel = r.Model
		return providers.Response{Content: "from backup"}, nil
	})
	cfg := Default()
	cfg.Agent.FallbackModels = []string{"backup/backup-model", "missing/x"}
	wrapped, err := cfg.WithFallbacks(primary, map[string]providers.Provider{"backup": backup})
	require.Error(t, err, "unknown provider is reported")
	require.NotSame(t, providers.Provider(primary), wrapped)
	resp, cerr := wrapped.Complete(t.Context(), providers.Request{Model: "primary-model"})
	require.NoError(t, cerr)
	require.Equal(t, "from backup", resp.Content)
	require.Equal(t, "backup-model", gotModel)

	cfg.Agent.FallbackModels = nil
	same, err := cfg.WithFallbacks(primary, nil)
	require.NoError(t, err)
	require.Same(t, providers.Provider(primary), same)
}
