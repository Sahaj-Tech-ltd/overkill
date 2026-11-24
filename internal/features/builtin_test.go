package features

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBuiltinsDefaultOffAndUserConfigWins(t *testing.T) {
	m := NewManager()
	m.Register(&Flag{Name: FlagSpeculation, Default: true})
	m.RegisterBuiltins()
	if !m.Enabled(FlagSpeculation, EvalContext{}) {
		t.Fatal("user-registered speculation flag must not be overridden by builtins")
	}
	if m.Enabled(FlagImpossibleProbe, EvalContext{}) {
		t.Fatal("impossible_probe must default off")
	}
	if m.Get(FlagImpossibleProbe) == nil {
		t.Fatal("builtin flag should be listed")
	}
}

func TestSetDefaultAndSaveRoundTrip(t *testing.T) {
	m := NewManager()
	m.RegisterBuiltins()
	m.Register(&Flag{Name: "beta", Percent: 10, UserOverrides: map[string]bool{"alice": false}})
	if f := m.SetDefault("beta", true); f == nil || !f.Default || f.Percent != 10 {
		t.Fatalf("SetDefault lost fields: %+v", f)
	}
	m.SetDefault(FlagSpeculation, true)
	path := filepath.Join(t.TempDir(), "features.toml")
	if err := m.SaveToTOML(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	loaded := NewManager()
	if err := loaded.LoadFromTOML(path); err != nil {
		t.Fatal(err)
	}
	if !loaded.Enabled(FlagSpeculation, EvalContext{}) || !loaded.Enabled("beta", EvalContext{}) {
		t.Fatal("saved defaults not restored")
	}
	if loaded.Enabled("beta", EvalContext{UserID: "alice"}) {
		t.Fatal("user override not restored")
	}
}
