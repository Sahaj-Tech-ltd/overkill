package tools

import (
	"os"
	"testing"
)

// TestMain points the process-wide code index and Overkill home at a temp
// folder before any test touches them, so tests never write the real cache.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "overkill-tools-test-")
	if err != nil {
		panic(err)
	}
	if os.Getenv("OVERKILL_CODEINTEL_DIR") == "" {
		os.Setenv("OVERKILL_CODEINTEL_DIR", dir)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
