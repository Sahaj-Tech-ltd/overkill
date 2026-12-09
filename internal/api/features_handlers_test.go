package api

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
	"github.com/stretchr/testify/require"
)

type featuresListResult struct {
	Flags []struct {
		Name    string `json:"name"`
		Default bool   `json:"default"`
		Enabled bool   `json:"enabled"`
	} `json:"flags"`
}

func decodeFeatures(t *testing.T, res Response) featuresListResult {
	t.Helper()
	require.Nil(t, res.Error)
	data, err := json.Marshal(res.Result)
	require.NoError(t, err)
	var out featuresListResult
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

func TestFeaturesListAndSetThroughHTTP(t *testing.T) {
	mgr := features.NewManager()
	path := filepath.Join(t.TempDir(), "features.toml")
	s := NewServer(ServerConfig{Config: config.Default(), FeatureManager: mgr, FeaturesPath: path})
	startHTTPServer(t, s)

	listed := decodeFeatures(t, sidebarRPC(t, s, "features.list", map[string]any{}))
	found := false
	for _, f := range listed.Flags {
		if f.Name == features.FlagSpeculation {
			found = true
			require.False(t, f.Enabled, "speculation defaults off")
		}
	}
	require.True(t, found, "builtin speculation flag is listed")

	set := sidebarRPC(t, s, "features.set", map[string]any{"name": features.FlagSpeculation, "enabled": true})
	require.Nil(t, set.Error)
	require.True(t, mgr.Enabled(features.FlagSpeculation, features.EvalContext{}))

	reloaded := features.NewManager()
	require.NoError(t, reloaded.LoadFromTOML(path))
	require.True(t, reloaded.Enabled(features.FlagSpeculation, features.EvalContext{}), "features.set persists")

	bad := sidebarRPC(t, s, "features.set", map[string]any{"name": features.FlagSpeculation})
	require.NotNil(t, bad.Error)
	require.Equal(t, InvalidParams, bad.Error.Code)
}

func TestFeaturesUnavailableWithoutManager(t *testing.T) {
	s := NewServer(ServerConfig{Config: config.Default()})
	startHTTPServer(t, s)
	res := sidebarRPC(t, s, "features.list", map[string]any{})
	require.NotNil(t, res.Error)
}
