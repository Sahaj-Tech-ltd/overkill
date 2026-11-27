package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/stretchr/testify/require"
)

func TestGatewayCheckpointsSnapshotRollbackList(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	file := filepath.Join(workspace, "notes.txt")
	require.NoError(t, os.WriteFile(file, []byte("before"), 0o600))
	cps := newGatewayCheckpoints(home, workspace)
	ctx := context.Background()

	out, err := cps.Snapshot(ctx, "telegram-1", "pre-edit")
	require.NoError(t, err)
	require.Contains(t, out, "pre-edit")

	listed, err := cps.List(ctx, "telegram-1")
	require.NoError(t, err)
	require.Contains(t, listed, "1 snapshot(s)")
	other, err := cps.List(ctx, "discord-2")
	require.NoError(t, err)
	require.Contains(t, other, "no snapshots", "sessions must not see each other's snapshots")

	require.NoError(t, os.WriteFile(file, []byte("after"), 0o600))
	restored, err := cps.Rollback(ctx, "telegram-1", 0)
	require.NoError(t, err)
	require.Contains(t, restored, "restored snapshot")
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "before", string(raw))

	_, err = cps.Rollback(ctx, "telegram-1", 9)
	require.ErrorContains(t, err, "out of range")
}

func TestWireGatewayRecoverySetsDispatcherCheckpoints(t *testing.T) {
	disp := gateway.NewDispatcher(nil, nil)
	wireGatewayRecovery(disp, nil, t.TempDir(), t.TempDir(), nil)
	require.NotNil(t, disp.Checkpoints)
}

// memBranchStore is an in-memory session.Store + Brancher for the forker.
type memBranchStore struct {
	mu   sync.Mutex
	rows map[string]*session.Session
	next int
}

func copySession(s *session.Session) *session.Session {
	return &session.Session{ID: s.ID, Title: s.Title, Folder: s.Folder, ParentID: s.ParentID, Model: s.Model, Status: s.Status, TurnCount: s.TurnCount, Messages: append([]providers.Message(nil), s.Messages...)}
}

func (m *memBranchStore) Create(_ context.Context, s *session.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[s.ID] = copySession(s)
	return nil
}
func (m *memBranchStore) Load(_ context.Context, id string) (*session.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.rows[id]
	if !ok {
		return nil, nil
	}
	return copySession(s), nil
}
func (m *memBranchStore) Save(ctx context.Context, s *session.Session) error { return m.Create(ctx, s) }
func (m *memBranchStore) Delete(_ context.Context, id string) error          { delete(m.rows, id); return nil }
func (m *memBranchStore) List(context.Context, session.ListOptions) ([]*session.Session, error) {
	return nil, nil
}
func (m *memBranchStore) Close() error { return nil }
func (m *memBranchStore) Branch(_ context.Context, parentID string, atTurn int) (*session.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.rows[parentID]
	m.next++
	child := &session.Session{ID: "child-" + strings.Repeat("x", m.next), ParentID: parentID, Messages: append([]providers.Message(nil), p.Messages[:atTurn]...), TurnCount: atTurn}
	m.rows[child.ID] = child
	return copySession(child), nil
}
func (m *memBranchStore) Clone(context.Context, string) (*session.Session, error) { return nil, nil }
func (m *memBranchStore) Merge(context.Context, string) (*session.Session, error) { return nil, nil }

func TestGatewayForkerBranchesLiveHistory(t *testing.T) {
	ag, _ := newWiringAgent(t, "fixture", nil)
	ag.SetHistory([]providers.Message{{Role: "user", Content: "plan the release"}, {Role: "assistant", Content: "ok"}})
	store := &memBranchStore{rows: map[string]*session.Session{}}
	ag.SetForker(gatewayForker(store, ag))
	ag.SetSessionID("telegram-abc")

	childID, err := ag.Fork("try-b")
	require.NoError(t, err)
	child, _ := store.Load(context.Background(), childID)
	require.NotNil(t, child)
	require.Equal(t, "telegram-abc", child.ParentID)
	require.Equal(t, "try-b", child.Title)
	require.Len(t, child.Messages, 2)
	parent, _ := store.Load(context.Background(), "telegram-abc")
	require.NotNil(t, parent, "parent session row is created")
	require.Len(t, parent.Messages, 2)
}
