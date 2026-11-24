package main

import (
	"path/filepath"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// journalDirFor is where the flight recorder lives: the same config dir the
// runtime records into (OVERKILL_HOME, %LOCALAPPDATA%\overkill on Windows,
// ~/.overkill elsewhere). Commands used to read ~/.overkill/journal, which on
// Windows never held anything.
func journalDirFor(userHome string) string {
	if dir, err := config.ConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "journal")
	}
	return filepath.Join(userHome, ".overkill", "journal")
}
