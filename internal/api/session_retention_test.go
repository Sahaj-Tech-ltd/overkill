package api

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/stretchr/testify/require"
)

// orderedSessionStore is an in-memory store whose List honours OldestFirst,
// Offset and Limit, as the generic retention path requires.
type orderedSessionStore struct {
	mu sync.Mutex
	m  map[string]*session.Session
}

func (s *orderedSessionStore) Create(_ context.Context, x *session.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[x.ID] = x
	return nil
}
func (s *orderedSessionStore) Save(ctx context.Context, x *session.Session) error {
	return s.Create(ctx, x)
}
func (s *orderedSessionStore) Close() error { return nil }
func (s *orderedSessionStore) Load(_ context.Context, id string) (*session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x, ok := s.m[id]; ok {
		return x, nil
	}
	return nil, session.ErrNotFound
}
func (s *orderedSessionStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return nil
}
func (s *orderedSessionStore) List(_ context.Context, o session.ListOptions) ([]*session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := make([]*session.Session, 0, len(s.m))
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
func (s *orderedSessionStore) has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.m[id]
	return ok
}

func TestSessionCreateEnforcesMaxSessionsAndArchives(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := config.Default()
	archive := t.TempDir()
	cfg.Session.MaxSessions = 2
	cfg.Session.ArchiveDir = archive
	store := &orderedSessionStore{m: map[string]*session.Session{}}
	base := time.Now().UTC().Add(-time.Hour)
	for i, id := range []string{"old-live", "old-idle", "mid"} {
		x := session.NewSession(t.TempDir())
		x.ID = id
		x.UpdatedAt = base.Add(time.Duration(i) * time.Minute)
		store.m[id] = x
	}
	s := NewServer(ServerConfig{Config: cfg, SessionStore: store})
	s.mu.Lock()
	s.agents["old-live"] = &agent.Agent{} // open in a client: must be kept
	s.mu.Unlock()

	_, rpcErr := s.handleSessionCreate(context.Background(), []byte(`{}`))
	require.Nil(t, rpcErr)

	require.Eventually(t, func() bool { return !store.has("old-idle") }, 5*time.Second, 20*time.Millisecond)
	require.True(t, store.has("old-live"), "a session open in a client is never pruned")
	require.True(t, store.has("mid"))
	_, err := os.Stat(filepath.Join(archive, "old-idle.json"))
	require.NoError(t, err, "pruned session is archived first")

	require.Eventually(t, func() bool {
		st := s.retentionStatus()
		return st["last_archived"] == 1
	}, 5*time.Second, 20*time.Millisecond)
}

func TestConfigUpdateMaxSessionsAndBashValidators(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	cfg := config.Default()
	s := NewServer(ServerConfig{Config: cfg})
	got, rpcErr := s.handleConfigGet(context.Background(), nil)
	require.Nil(t, rpcErr)
	res := got.(*ConfigGetResult)
	require.Equal(t, true, res.Security["bash_validators"])
	require.Equal(t, 0, res.Session["max_sessions"])

	_, rpcErr = s.handleConfigUpdate(context.Background(), []byte(`{"patch":{"session":{"max_sessions":150},"security":{"bash_validators":false}}}`))
	require.Nil(t, rpcErr)
	require.Equal(t, 150, cfg.Session.MaxSessions)
	require.False(t, cfg.Security.BashValidatorsEnabled())

	for _, bad := range []string{
		`{"patch":{"session":{"max_sessions":-1}}}`,
		`{"patch":{"session":{"max_sessions":2.5}}}`,
		`{"patch":{"security":{"bash_validators":"no"}}}`,
	} {
		_, rpcErr = s.handleConfigUpdate(context.Background(), []byte(bad))
		require.NotNil(t, rpcErr, bad)
	}
	require.Equal(t, 150, cfg.Session.MaxSessions)
}
