package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// A [drift] section that sets one key keeps the defaults of the others, and
// a config without the section gets them all.
func TestDriftConfigDefaultsSurvivePartialSection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[drift]\nbehaviour_threshold = 3.5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Drift
	if d.Threshold() != 3.5 || !d.IntentEnabled || d.MinSessions() != DefaultDriftBehaviourMinSessions || d.MaxFiles() != DefaultDriftIntentMaxFiles || !reflect.DeepEqual(d.Instructions(), DefaultDriftInstructionFiles()) {
		t.Fatalf("drift = %+v", d)
	}

	if err := os.WriteFile(path, []byte("[drift]\nintent_enabled = false\ninstruction_files = [\"DECISIONS.md\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = Load(path); err != nil {
		t.Fatal(err)
	}
	if cfg.Drift.IntentEnabled || !reflect.DeepEqual(cfg.Drift.Instructions(), []string{"DECISIONS.md"}) || cfg.Drift.Threshold() != DefaultDriftBehaviourThreshold {
		t.Fatalf("drift = %+v", cfg.Drift)
	}
}
