package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// FileStore keeps each session as one JSON file in a directory. It serves
// single-process runtimes that have no database (the stdio Agent Client
// Protocol transport, for example), so a session can be listed and loaded
// again after the process restarts. It is safe for concurrent use within one
// process; it does not coordinate between processes.
type FileStore struct {
	mu  sync.Mutex
	dir string
}

// NewFileStore opens (creating if needed) a session directory.
func NewFileStore(dir string) (*FileStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("session: file store directory required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("session: file store: %w", err)
	}
	return &FileStore{dir: dir}, nil
}

func (s *FileStore) path(id string) (string, error) {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\:`) {
		return "", fmt.Errorf("session: invalid id %q", id)
	}
	return filepath.Join(s.dir, id+".json"), nil
}

// snapshot copies the exported fields without the session's mutex.
func snapshot(sess *Session) *Session {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	out := &Session{ID: sess.ID, Title: sess.Title, Folder: sess.Folder, ParentID: sess.ParentID, CreatedAt: sess.CreatedAt, UpdatedAt: sess.UpdatedAt, Model: sess.Model, Provider: sess.Provider, TokenCount: sess.TokenCount, CostUSD: sess.CostUSD, TurnCount: sess.TurnCount, Status: sess.Status, BranchedAtTurn: sess.BranchedAtTurn}
	out.Messages = append(out.Messages, sess.Messages...)
	out.Children = append(out.Children, sess.Children...)
	if sess.Metadata != nil {
		out.Metadata = make(map[string]string, len(sess.Metadata))
		for k, v := range sess.Metadata {
			out.Metadata[k] = v
		}
	}
	return out
}

func (s *FileStore) write(sess *Session) error {
	path, err := s.path(sess.ID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(snapshot(sess))
	if err != nil {
		return fmt.Errorf("session: encode %s: %w", sess.ID, err)
	}
	return atomicfile.WriteFile(path, data, 0o600)
}

func (s *FileStore) read(id string) (*Session, error) {
	path, err := s.path(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("session: load %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("session: load %s: %w", id, err)
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("session: decode %s: %w", id, err)
	}
	if sess.Metadata == nil {
		sess.Metadata = make(map[string]string)
	}
	return &sess, nil
}

// Create stores a new session; an existing ID fails with ErrExists.
func (s *FileStore) Create(_ context.Context, sess *Session) error {
	if sess == nil {
		return fmt.Errorf("session: nil session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(sess.ID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("session: create %s: %w", sess.ID, ErrExists)
	}
	now := time.Now().UTC()
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = now
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = now
	}
	if sess.Status == "" {
		sess.Status = "active"
	}
	return s.write(sess)
}

// Load returns the session or an error wrapping ErrNotFound.
func (s *FileStore) Load(_ context.Context, id string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.read(id)
}

// Save replaces a stored session and bumps UpdatedAt.
func (s *FileStore) Save(_ context.Context, sess *Session) error {
	if sess == nil {
		return fmt.Errorf("session: nil session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess.UpdatedAt = time.Now().UTC()
	return s.write(sess)
}

// Delete removes a session; a missing session is not an error.
func (s *FileStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.path(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("session: delete %s: %w", id, err)
	}
	return nil
}

// List returns sessions matching opts, newest first unless OldestFirst.
func (s *FileStore) List(_ context.Context, opts ListOptions) ([]*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("session: list: %w", err)
	}
	var out []*Session
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		sess, err := s.read(strings.TrimSuffix(name, ".json"))
		if err != nil {
			continue
		}
		if opts.Folder != "" && filepath.Clean(sess.Folder) != filepath.Clean(opts.Folder) {
			continue
		}
		if opts.Status != "" && sess.Status != opts.Status {
			continue
		}
		if opts.ParentID != "" && sess.ParentID != opts.ParentID {
			continue
		}
		if !opts.After.IsZero() && !sess.UpdatedAt.After(opts.After) {
			continue
		}
		out = append(out, sess)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			if opts.OldestFirst {
				return out[i].ID < out[j].ID
			}
			return out[i].ID > out[j].ID
		}
		if opts.OldestFirst {
			return out[i].UpdatedAt.Before(out[j].UpdatedAt)
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if opts.Offset > 0 {
		if opts.Offset >= len(out) {
			return nil, nil
		}
		out = out[opts.Offset:]
	}
	if opts.Limit > 0 && len(out) > opts.Limit {
		out = out[:opts.Limit]
	}
	return out, nil
}

// Close is a no-op; the store holds no open handles.
func (s *FileStore) Close() error { return nil }

// LoadMessages returns a copy of a session's committed messages.
func (s *FileStore) LoadMessages(ctx context.Context, id string) ([]providers.Message, error) {
	sess, err := s.Load(ctx, id)
	if err != nil {
		return nil, err
	}
	return append([]providers.Message(nil), sess.Messages...), nil
}
