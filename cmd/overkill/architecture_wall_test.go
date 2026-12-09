package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
)

func TestArchitectureWallFromConfig(t *testing.T) {
	files := map[string]string{"handlers.go": `db, _ := sql.Open("postgres", dsn)`}
	check := func(w *walls.ArchitectureWall) *walls.WallResult {
		t.Helper()
		r, err := w.Check(context.Background(), files)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	if r := check(architectureWall(config.ArchitectureWallConfig{}, t.TempDir())); r.Passed || r.Severity != walls.SeverityWarning {
		t.Fatalf("default config should run the wall and warn: %+v", r)
	}
	off := false
	if r := check(architectureWall(config.ArchitectureWallConfig{Enabled: &off}, t.TempDir())); !r.Passed || r.Message != "Architecture wall disabled" {
		t.Fatalf("enabled=false should skip the wall: %+v", r)
	}
	if r := check(architectureWall(config.ArchitectureWallConfig{StrictMode: true}, t.TempDir())); r.Severity != walls.SeverityBlock {
		t.Fatalf("strict_mode should block: %+v", r)
	}

	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "arch-rules.txt"), []byte("# custom\nno-fmt-print | No fmt.Print in handlers | fmt\\.Print | block\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := architectureWall(config.ArchitectureWallConfig{RulesFile: "arch-rules.txt"}, home)
	r, err := w.Check(context.Background(), map[string]string{"api.go": `fmt.Println("hi")`})
	if err != nil {
		t.Fatal(err)
	}
	if r.Passed || !strings.Contains(strings.Join(r.Details, "\n"), "no-fmt-print") {
		t.Fatalf("rules_file rules should apply (relative to home): %+v", r)
	}
	// A missing rules file keeps the built-in rules.
	if r := check(architectureWall(config.ArchitectureWallConfig{RulesFile: "missing.txt"}, home)); r.Passed {
		t.Fatalf("missing rules file should keep built-in rules: %+v", r)
	}
}
