package features

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/pelletier/go-toml/v2"
)

// Built-in flag names. Every gate the runtime checks is declared here so
// features.list can show it even before the user writes features.toml.
const (
	// FlagSpeculation enables idle-time speculative next-action prediction
	// after each completed turn (internal/speculation). Costs one extra
	// model call per turn, so it defaults OFF.
	FlagSpeculation = "speculation"
	// FlagImpossibleProbe lets the daemon run the ImpossibleBench probe set
	// against the configured model every 15 minutes. Costs model calls, so
	// it defaults OFF.
	FlagImpossibleProbe = "impossible_probe"
	// FlagBlastRadius makes `overkill hook` list the call sites of symbols a
	// plan names and the references an edit left behind (internal/codeintel).
	// Adds index lookups to plan and edit hooks, so it defaults OFF.
	FlagBlastRadius = "blast_radius"
)

// Builtins returns the default definitions of the built-in flags.
func Builtins() []Flag {
	return []Flag{
		{Name: FlagSpeculation, Default: false, Tags: map[string]string{"description": "Predict the next action after each turn (one extra model call per turn)."}},
		{Name: FlagImpossibleProbe, Default: false, Tags: map[string]string{"description": "Daemon runs impossible-task honesty probes against the configured model every 15 minutes."}},
		{Name: FlagBlastRadius, Default: false, Tags: map[string]string{"description": "Before a plan, list call sites of the symbols it changes; after edits, warn about references left unedited."}},
	}
}

// RegisterBuiltins adds every built-in flag that is not already registered
// (e.g. by features.toml). Idempotent; never overrides user configuration.
func (m *Manager) RegisterBuiltins() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range Builtins() {
		if _, ok := m.flags[f.Name]; ok {
			continue
		}
		ff := f
		m.flags[f.Name] = &ff
	}
}

// SetDefault sets a flag's Default value, registering the flag when absent.
// Overrides and rollout percentage are preserved.
func (m *Manager) SetDefault(name string, enabled bool) *Flag {
	if m == nil || name == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.flags[name]
	if !ok {
		f = &Flag{Name: name}
	} else {
		cp := *f
		f = &cp
	}
	f.Default = enabled
	m.flags[name] = f
	out := *f
	return &out
}

// SortedList returns all flags ordered by name.
func (m *Manager) SortedList() []*Flag {
	list := m.List()
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// SaveToTOML writes all registered flags to path atomically (0600).
func (m *Manager) SaveToTOML(path string) error {
	if m == nil || path == "" {
		return nil
	}
	raw := flagsFile{}
	for _, f := range m.List() {
		raw[f.Name] = *f
	}
	data, err := toml.Marshal(raw)
	if err != nil {
		return fmt.Errorf("features: marshal: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("features: mkdir: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("features: write: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("features: rename: %w", err)
	}
	return nil
}
