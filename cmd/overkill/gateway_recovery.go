package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/api"
	"github.com/Sahaj-Tech-ltd/overkill/internal/checkpoint"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// gatewayCheckpointKeep bounds retained gateway snapshots per chat session.
const gatewayCheckpointKeep = 20

// gatewayCheckpoints backs the gateway /snapshot, /rollback and /snapshots
// commands with the same file checkpoints `overkill checkpoint list|restore`
// reads (OVERKILL_HOME/checkpoints), scoped to the chat's session and the
// gateway's workspace. Unlike the agent's git checkpoint manager it never
// commits to the user's branch.
type gatewayCheckpoints struct {
	dir       string
	workspace string
	keep      int
}

var _ gateway.CheckpointBackend = (*gatewayCheckpoints)(nil)

func newGatewayCheckpoints(home, workspace string) *gatewayCheckpoints {
	return &gatewayCheckpoints{dir: filepath.Join(home, "checkpoints"), workspace: workspace, keep: gatewayCheckpointKeep}
}

func (g *gatewayCheckpoints) manager(sessionID string) (*checkpoint.Manager, error) {
	if g.workspace == "" {
		return nil, errors.New("no workspace selected for gateway snapshots")
	}
	return checkpoint.NewSessionManager(g.dir, g.keep, g.workspace, sessionID)
}

func (g *gatewayCheckpoints) Snapshot(_ context.Context, sessionID, name string) (string, error) {
	mgr, err := g.manager(sessionID)
	if err != nil {
		return "", err
	}
	man, err := mgr.Snapshot(sessionID, "gateway /snapshot: "+name, nil)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("snapshot %s saved: %s (%d files, %s)", man.ID, name, len(man.Entries), man.Scope), nil
}

func (g *gatewayCheckpoints) Rollback(_ context.Context, sessionID string, n int) (string, error) {
	if n < 0 {
		return "", errors.New("snapshot index must be 0 or more")
	}
	mgr, err := g.manager(sessionID)
	if err != nil {
		return "", err
	}
	mans, err := mgr.List(sessionID)
	if err != nil {
		return "", err
	}
	if n >= len(mans) {
		return "", fmt.Errorf("snapshot index %d out of range: %d snapshot(s)", n, len(mans))
	}
	target := mans[n]
	skipped, err := mgr.Restore(target.ID)
	if err != nil {
		return "", err
	}
	msg := fmt.Sprintf("restored snapshot %s (%s)", target.ID, target.Reason)
	if len(skipped) > 0 {
		msg += fmt.Sprintf("; skipped %d file(s): %s", len(skipped), strings.Join(skipped, ", "))
	}
	return msg, nil
}

func (g *gatewayCheckpoints) List(_ context.Context, sessionID string) (string, error) {
	mgr, err := g.manager(sessionID)
	if err != nil {
		return "", err
	}
	mans, err := mgr.List(sessionID)
	if err != nil {
		return "", err
	}
	if len(mans) == 0 {
		return "no snapshots yet; /snapshot [name] creates one", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d snapshot(s), newest first (/rollback N restores one):", len(mans))
	for i, m := range mans {
		fmt.Fprintf(&b, "\n  %d. %s  %s  %s (%d files)", i, m.ID, m.CreatedAt.Local().Format("2006-01-02 15:04"), m.Reason, len(m.Entries))
	}
	return b.String(), nil
}

// gatewaySessionStore is what the gateway forker needs: a session store that
// can branch.
type gatewaySessionStore interface {
	session.Store
	session.Brancher
}

// gatewayForker saves the shared gateway agent's live history under the chat's
// session (creating the row if the gateway never stored it) and branches it,
// so /fork produces a real session the user can /attach to or open elsewhere.
func gatewayForker(store gatewaySessionStore, ag *agent.Agent) func(ctx context.Context, parentID, name string) (string, error) {
	return func(ctx context.Context, parentID, name string) (string, error) {
		parent, err := store.Load(ctx, parentID)
		if err != nil && !errors.Is(err, session.ErrNotFound) {
			return "", err
		}
		if parent == nil {
			created := session.NewSession("gateway")
			created.ID = parentID
			created.Model = ag.Model()
			if err := store.Create(ctx, created); err != nil {
				return "", fmt.Errorf("save parent session: %w", err)
			}
		}
		if err := api.PersistAgentSession(ctx, store, parentID, ag); err != nil {
			return "", err
		}
		child, err := store.Branch(ctx, parentID, len(ag.History()))
		if err != nil {
			return "", err
		}
		if name != "" {
			child.Title = name
			if err := store.Save(ctx, child); err != nil {
				return "", fmt.Errorf("name forked session: %w", err)
			}
		}
		return child.ID, nil
	}
}

// wireGatewayRecovery gives a gateway dispatcher working /snapshot, /rollback
// and /snapshots, and gives its shared agent a /fork backend when a session
// database is available. Relay and bridge agents keep their own behaviour.
func wireGatewayRecovery(disp *gateway.Dispatcher, ag *agent.Agent, home, workspace string, database *sql.DB) {
	if disp != nil && home != "" && workspace != "" {
		disp.Checkpoints = newGatewayCheckpoints(home, workspace)
	}
	if ag == nil || database == nil {
		return
	}
	store, err := session.NewPostgresStore(database)
	if err != nil {
		return
	}
	ag.SetForker(gatewayForker(store, ag))
}
