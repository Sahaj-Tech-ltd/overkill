package api

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// sessionRetention runs session.max_sessions passes in the background after a
// session is created, so creating a session never waits on pruning. One pass
// runs at a time; a request that arrives during a pass queues one more.
type sessionRetention struct {
	running atomic.Bool
	again   atomic.Bool
	mu      sync.Mutex
	last    retentionResult
}

type retentionResult struct {
	At       time.Time
	Archived int
	Dir      string
	Err      string
}

// afterSessionCreate enforces session.max_sessions. Sessions open in this
// server or running an operation are kept; each pruned session is written to
// session.archive_dir before it leaves the store.
func (s *Server) afterSessionCreate() {
	s.mu.RLock()
	max := 0
	if s.cfg != nil {
		max = s.cfg.Session.MaxSessions
	}
	store := s.sessionStore
	s.mu.RUnlock()
	if max <= 0 || store == nil {
		return
	}
	if !s.retention.running.CompareAndSwap(false, true) {
		s.retention.again.Store(true)
		return
	}
	go func() {
		defer s.retention.running.Store(false)
		for {
			s.enforceSessionCapOnce()
			if !s.retention.again.Swap(false) {
				return
			}
		}
	}()
}

func (s *Server) enforceSessionCapOnce() {
	s.mu.RLock()
	max, dir, store := 0, "", s.sessionStore
	if s.cfg != nil {
		max, dir = s.cfg.Session.MaxSessions, s.cfg.Session.ResolvedArchiveDir()
	}
	s.mu.RUnlock()
	if max <= 0 || store == nil {
		return
	}
	res := retentionResult{At: time.Now().UTC(), Dir: dir}
	if dir == "" {
		// Without an archive directory pruning would lose data: refuse.
		res.Err = "session.max_sessions is set but no archive directory is known (set session.archive_dir or session.data_dir); nothing was pruned"
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		n, err := session.EnforceMaxWith(ctx, store, max, session.RetentionOptions{Keep: s.sessionInUse, Archive: session.ArchiveToDir(dir)})
		cancel()
		res.Archived = n
		if err != nil {
			res.Err = err.Error()
		}
	}
	if res.Archived > 0 {
		log.Printf("api: session.max_sessions=%d: archived %d session(s) to %s and removed them from the store", max, res.Archived, dir)
	}
	if res.Err != "" {
		log.Printf("api: session.max_sessions: %s", res.Err)
	}
	s.retention.mu.Lock()
	s.retention.last = res
	s.retention.mu.Unlock()
}

// sessionInUse reports whether a session is open in this server (it has a
// live agent) or is running an operation.
func (s *Server) sessionInUse(id string) bool {
	s.mu.RLock()
	_, live := s.agents[id]
	s.mu.RUnlock()
	if live {
		return true
	}
	s.admissionMu.Lock()
	busy := s.sessionOperations[id] != nil
	s.admissionMu.Unlock()
	return busy
}

// retentionStatus is the session.max_sessions part of config.get.
func (s *Server) retentionStatus() map[string]interface{} {
	s.retention.mu.Lock()
	last := s.retention.last
	s.retention.mu.Unlock()
	out := map[string]interface{}{}
	if !last.At.IsZero() {
		out["last_run"] = last.At.Format(time.RFC3339)
		out["last_archived"] = last.Archived
		if last.Err != "" {
			out["last_error"] = last.Err
		}
	}
	return out
}
