package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
)

// ArchiveToDir returns a RetentionOptions.Archive func that writes each
// pruned session, messages included, to <dir>/<id>.json (mode 0600) before
// the store deletes it. Nothing is deleted when the write fails.
func ArchiveToDir(dir string) func(context.Context, *Session) error {
	return func(_ context.Context, s *Session) error {
		if strings.TrimSpace(dir) == "" {
			return errors.New("no archive directory")
		}
		if s == nil || s.ID == "" || strings.ContainsAny(s.ID, `/\:`) || s.ID == "." || s.ID == ".." {
			return fmt.Errorf("invalid session id %q", sessionIDOf(s))
		}
		data, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			return err
		}
		// The default <data_dir>/session-archive does not exist until the
		// first pass needs it.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create archive directory: %w", err)
		}
		return atomicfile.WriteFile(filepath.Join(dir, s.ID+".json"), data, 0o600)
	}
}

func sessionIDOf(s *Session) string {
	if s == nil {
		return ""
	}
	return s.ID
}
