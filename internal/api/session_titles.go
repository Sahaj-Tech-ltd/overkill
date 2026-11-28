package api

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// Session titles. PersistAgentSession stores the truncated first message
// straight away (deterministic, no model call, safe on cancelled turns).
// After the first complete exchange the title worker asks a cheap model for
// a 3-7 word title in the background and replaces it; the session's
// metadata then carries title_source=model. Gated by session.auto_title;
// the model is session.title_model (empty: the provider's cheapest priced
// model, then the session model) and the call is bounded by
// session.title_timeout_sec. Any failure keeps the truncated title.

const (
	titleSourceKey   = "title_source"
	titleSourceModel = "model"
	titleSourceUser  = "user"
)

type titleWorker struct {
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closed    bool
	attempted map[string]bool        // one model attempt per session per process
	locks     map[string]*sync.Mutex // serialises title writes with history saves
}

// sessionLock returns the per-session mutex shared by saveSessionState and
// the title writer, so neither overwrites the other's update.
func (w *titleWorker) sessionLock(id string) *sync.Mutex {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.locks == nil {
		w.locks = map[string]*sync.Mutex{}
	}
	l := w.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		w.locks[id] = l
	}
	return l
}

// claim reserves the one title attempt for id and returns the worker
// context, or false when already attempted or shutting down.
func (w *titleWorker) claim(id string) (context.Context, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.attempted[id] {
		return nil, false
	}
	if w.attempted == nil {
		w.attempted = map[string]bool{}
	}
	if w.ctx == nil {
		w.ctx, w.cancel = context.WithCancel(context.Background())
	}
	w.attempted[id] = true
	w.wg.Add(1)
	return w.ctx, true
}

// wait blocks until the title calls already started have finished.
func (w *titleWorker) wait() { w.wg.Wait() }

func (w *titleWorker) stop() {
	w.mu.Lock()
	w.closed = true
	cancel := w.cancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	w.wg.Wait()
}

// hasFirstExchange reports whether history holds a user message followed by
// a non-empty assistant reply.
func hasFirstExchange(history []providers.Message) bool {
	user := false
	for _, m := range history {
		switch {
		case m.Role == "user" && m.Content != "":
			user = true
		case m.Role == "assistant" && m.Content != "" && user:
			return true
		}
	}
	return false
}

// titleModelFor picks the title model: the configured one, else the
// cheapest model of the provider that has pricing data, else the session
// model.
func titleModelFor(configured string, catalogue []providers.Model, sessionModel string) string {
	if configured != "" {
		return configured
	}
	best := ""
	bestCost := 0.0
	for _, m := range catalogue {
		if m.CostOut <= 0 || m.Status == "deprecated" {
			continue
		}
		if best == "" || m.CostOut < bestCost {
			best, bestCost = m.ID, m.CostOut
		}
	}
	if best != "" {
		return best
	}
	return sessionModel
}

// scheduleTitle starts the background title call for sessionID when the
// session has its first exchange and still carries a placeholder title.
func (s *Server) scheduleTitle(sessionID string, a *agent.Agent) {
	if s == nil || a == nil || s.sessionStore == nil || s.cfg == nil {
		return
	}
	s.mu.RLock()
	sessionCfg := s.cfg.Session
	s.mu.RUnlock()
	if !sessionCfg.AutoTitle || !hasFirstExchange(a.History()) {
		return
	}
	ctx, ok := s.titles.claim(sessionID)
	if !ok {
		return
	}
	go func() {
		defer s.titles.wg.Done()
		s.generateTitle(ctx, sessionID, a, sessionCfg)
	}()
}

func (s *Server) generateTitle(ctx context.Context, sessionID string, a *agent.Agent, cfg config.SessionConfig) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("session title: panic: %v", r)
		}
	}()
	meta, err := s.sessionStore.Load(ctx, sessionID)
	if err != nil || meta == nil {
		return
	}
	if src := meta.Metadata[titleSourceKey]; src == titleSourceModel || src == titleSourceUser {
		return
	}
	timeout := time.Duration(cfg.TitleTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultTitleTimeoutSec) * time.Second
	}
	catalogue := a.ProviderModels()
	sessionModel := a.Model()
	model := titleModelFor(cfg.TitleModel, catalogue, sessionModel)
	title, err := s.titleCall(ctx, a, model, timeout)
	if (err != nil || title == "") && model != sessionModel && cfg.TitleModel == "" {
		// The guessed cheap model may not be enabled for this account.
		title, err = s.titleCall(ctx, a, sessionModel, timeout)
	}
	if err != nil || title == "" {
		if err != nil {
			log.Printf("session title: keeping the first-message title for %s: %v", sessionID, err)
		}
		return
	}
	lock := s.titles.sessionLock(sessionID)
	lock.Lock()
	defer lock.Unlock()
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	meta, err = s.sessionStore.Load(saveCtx, sessionID)
	if err != nil || meta == nil {
		return
	}
	if src := meta.Metadata[titleSourceKey]; src == titleSourceUser {
		return
	}
	meta.Title = title
	if meta.Metadata == nil {
		meta.Metadata = map[string]string{}
	}
	meta.Metadata[titleSourceKey] = titleSourceModel
	if err := s.sessionStore.Save(saveCtx, meta); err != nil {
		log.Printf("session title: save %s: %v", sessionID, err)
	}
}

func (s *Server) titleCall(ctx context.Context, a *agent.Agent, model string, timeout time.Duration) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return a.GenerateTitleWithModel(callCtx, model)
}

// titleSource is the session's title origin for SessionInfo: "model",
// "user" or "" (first-message placeholder).
func titleSource(sess *session.Session) string {
	if sess == nil || sess.Metadata == nil {
		return ""
	}
	return sess.Metadata[titleSourceKey]
}
