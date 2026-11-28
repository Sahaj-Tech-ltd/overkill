package main

import (
	"context"
	"fmt"
	"os"

	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// enforceCLISessionCap applies session.max_sessions after `overkill run`
// creates its session: the oldest sessions other than this one are written to
// session.archive_dir and then removed. Failures are reported, never fatal.
func enforceCLISessionCap(ctx context.Context, store session.Store, current string) {
	if cfg == nil || cfg.Session.MaxSessions <= 0 || store == nil {
		return
	}
	dir := cfg.Session.ResolvedArchiveDir()
	if dir == "" {
		fmt.Fprintln(os.Stderr, "session.max_sessions is set but no archive directory is known (set session.archive_dir); nothing was pruned")
		return
	}
	n, err := session.EnforceMaxWith(ctx, store, cfg.Session.MaxSessions, session.RetentionOptions{
		Keep:    func(id string) bool { return id == current },
		Archive: session.ArchiveToDir(dir),
	})
	if n > 0 {
		fmt.Fprintf(os.Stderr, "session.max_sessions=%d: archived %d old session(s) to %s\n", cfg.Session.MaxSessions, n, dir)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "session.max_sessions: %v\n", err)
	}
}
