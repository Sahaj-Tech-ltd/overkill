package gateway

import "context"

// CheckpointBackend backs the /snapshot, /rollback and /snapshots slash
// commands. Implementations scope every call to the chat's session so one
// chat cannot list or restore another chat's snapshots. Results are short
// human-readable lines sent straight back to the chat.
type CheckpointBackend interface {
	// Snapshot captures the workspace under name and describes the result.
	Snapshot(ctx context.Context, sessionID, name string) (string, error)
	// Rollback restores the Nth newest snapshot (0 = latest).
	Rollback(ctx context.Context, sessionID string, n int) (string, error)
	// List describes the session's snapshots, newest first.
	List(ctx context.Context, sessionID string) (string, error)
}
