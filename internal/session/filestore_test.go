package session

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

func TestFileStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	store, err := NewFileStore(filepath.Join(t.TempDir(), "sessions"))
	require.NoError(t, err)
	a := NewSession(filepath.Join(t.TempDir(), "a"))
	a.Model, a.Provider = "m", "p"
	require.NoError(t, store.Create(ctx, a))
	require.ErrorIs(t, store.Create(ctx, a), ErrExists)

	_, err = store.Load(ctx, "missing")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = store.Load(ctx, "../escape")
	require.Error(t, err)

	loaded, err := store.Load(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "m", loaded.Model)
	loaded.Messages = []providers.Message{{Role: "user", Content: "hi"}, {Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "c", Name: "fs", Arguments: "{}"}}}}
	loaded.Title = "hello"
	require.NoError(t, store.Save(ctx, loaded))
	msgs, err := store.LoadMessages(ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	require.Equal(t, "c", msgs[1].ToolCalls[0].ID)

	time.Sleep(5 * time.Millisecond)
	b := NewSession(filepath.Join(t.TempDir(), "b"))
	require.NoError(t, store.Create(ctx, b))
	all, err := store.List(ctx, ListOptions{})
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.Equal(t, b.ID, all[0].ID, "newest first")
	only, err := store.List(ctx, ListOptions{Folder: a.Folder})
	require.NoError(t, err)
	require.Len(t, only, 1)
	require.Equal(t, "hello", only[0].Title)

	require.NoError(t, store.Delete(ctx, a.ID))
	require.NoError(t, store.Delete(ctx, a.ID))
	_, err = store.Load(ctx, a.ID)
	require.ErrorIs(t, err, ErrNotFound)
}
