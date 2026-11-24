package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTagsStorePathMovesLegacyFileAndToleratesDirectory(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, "tags")
	if err := os.WriteFile(legacy, []byte(`{"path":"a","tag":"x"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := tagsStorePath(home)
	if got != filepath.Join(home, "tags", "tags.jsonl") {
		t.Fatalf("path %s", got)
	}
	data, err := os.ReadFile(got)
	if err != nil || len(data) == 0 {
		t.Fatalf("legacy tags not moved: %v", err)
	}
	// Directory already present (doctor made it): path is stable.
	if again := tagsStorePath(home); again != got {
		t.Fatalf("unstable path %s", again)
	}
}
