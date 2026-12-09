package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/settings"
	"github.com/stretchr/testify/require"
)

type settingsViewNested struct {
	Depth int `setting:"depth" default:"2"`
}

type settingsViewFixture struct {
	Level  string `setting:"level" default:"off" desc:"how hard to think"`
	Budget int    `setting:"budget" default:"5"`
	Inner  settingsViewNested
}

func TestBuildSettingsViewShowsEffectiveValues(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "settings.toml"), []byte("[fixture]\nlevel = \"high\"\n"), 0o600))
	reg := &settings.Registry{}
	fixture := &settingsViewFixture{}
	reg.Register("fixture", fixture)
	require.NoError(t, reg.LoadAll(dir))

	view := buildSettingsView(dir, reg.Groups())
	require.True(t, view.Exists)
	require.Len(t, view.Groups, 1)
	g := view.Groups[0]
	require.Equal(t, "fixture", g.Key)
	require.Equal(t, "high", g.Values["level"])
	require.Equal(t, 5, g.Values["budget"])
	require.Equal(t, 2, g.Values["inner.depth"])
	require.Len(t, g.Schema, 3)
}

func TestBuildSettingsViewMissingFile(t *testing.T) {
	view := buildSettingsView(t.TempDir(), nil)
	require.False(t, view.Exists)
	require.NotNil(t, view.Groups)
}
