package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// memRetentionStore is a minimal in-memory Store for the generic retention
// path (no PostgreSQL needed).
type memRetentionStore struct{ m map[string]*Session }

func (s *memRetentionStore) Create(_ context.Context, x *Session) error { s.m[x.ID] = x; return nil }
func (s *memRetentionStore) Save(_ context.Context, x *Session) error   { s.m[x.ID] = x; return nil }
func (s *memRetentionStore) Close() error                               { return nil }
func (s *memRetentionStore) Load(_ context.Context, id string) (*Session, error) {
	if x, ok := s.m[id]; ok {
		return x, nil
	}
	return nil, ErrNotFound
}
func (s *memRetentionStore) Delete(_ context.Context, id string) error {
	if _, ok := s.m[id]; !ok {
		return ErrNotFound
	}
	delete(s.m, id)
	return nil
}
func (s *memRetentionStore) List(_ context.Context, o ListOptions) ([]*Session, error) {
	all := make([]*Session, 0, len(s.m))
	for _, x := range s.m {
		all = append(all, x)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].UpdatedAt.Equal(all[j].UpdatedAt) {
			return all[i].ID < all[j].ID
		}
		return all[i].UpdatedAt.Before(all[j].UpdatedAt)
	})
	if o.Offset >= len(all) {
		return nil, nil
	}
	all = all[o.Offset:]
	if o.Limit > 0 && len(all) > o.Limit {
		all = all[:o.Limit]
	}
	return all, nil
}

func seedRetention(n int) *memRetentionStore {
	s := &memRetentionStore{m: map[string]*Session{}}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		x := NewSession("/w")
		x.ID = string(rune('a' + i))
		x.UpdatedAt = base.Add(time.Duration(i) * time.Minute)
		s.m[x.ID] = x
	}
	return s
}

func TestEnforceMaxWithArchivesBeforeDeleting(t *testing.T) {
	store := seedRetention(5) // a (oldest) .. e (newest)
	dir := t.TempDir()
	deleted, err := EnforceMaxWith(context.Background(), store, 3, RetentionOptions{Archive: ArchiveToDir(dir)})
	if err != nil || deleted != 2 {
		t.Fatalf("deleted=%d err=%v", deleted, err)
	}
	for _, id := range []string{"a", "b"} {
		if _, ok := store.m[id]; ok {
			t.Fatalf("%s still in store", id)
		}
		data, err := os.ReadFile(filepath.Join(dir, id+".json"))
		if err != nil {
			t.Fatalf("archive %s: %v", id, err)
		}
		var back Session
		if err := json.Unmarshal(data, &back); err != nil || back.ID != id {
			t.Fatalf("archive %s unreadable: %v %q", id, err, back.ID)
		}
	}
}

func TestEnforceMaxWithKeepsLiveSessions(t *testing.T) {
	store := seedRetention(4)
	deleted, err := EnforceMaxWith(context.Background(), store, 2, RetentionOptions{Keep: func(id string) bool { return id == "a" }})
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("deleted=%d, want 1 (a is kept, b pruned)", deleted)
	}
	if _, ok := store.m["a"]; !ok {
		t.Fatal("kept session a was pruned")
	}
	if _, ok := store.m["b"]; ok {
		t.Fatal("b should be pruned")
	}
}

func TestEnforceMaxWithArchiveFailureDeletesNothing(t *testing.T) {
	store := seedRetention(3)
	_, err := EnforceMaxWith(context.Background(), store, 1, RetentionOptions{Archive: func(context.Context, *Session) error { return errors.New("disk full") }})
	if err == nil {
		t.Fatal("want error")
	}
	if len(store.m) != 3 {
		t.Fatalf("store has %d sessions, want 3", len(store.m))
	}
}

func TestArchiveToDirRejectsPathIDs(t *testing.T) {
	if err := ArchiveToDir(t.TempDir())(context.Background(), &Session{ID: "../x"}); err == nil {
		t.Fatal("want error for path-like id")
	}
}

func TestArchiveToDirCreatesMissingDirectory(t *testing.T) {
	// session.archive_dir defaults to <data_dir>/session-archive, which does
	// not exist before the first pass.
	dir := filepath.Join(t.TempDir(), "data", "session-archive")
	store := seedRetention(3)
	deleted, err := EnforceMaxWith(context.Background(), store, 2, RetentionOptions{Archive: ArchiveToDir(dir)})
	if err != nil || deleted != 1 {
		t.Fatalf("deleted=%d err=%v", deleted, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.json")); err != nil {
		t.Fatalf("archive not written: %v", err)
	}
}
