package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// copyStore is a goroutine-safe store that hands out copies, like the
// Postgres store does.
type copyStore struct {
	mu       sync.Mutex
	sessions map[string][]byte
}

func newCopyStore() *copyStore { return &copyStore{sessions: map[string][]byte{}} }

func (c *copyStore) put(s *session.Session) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.sessions[s.ID] = data
	c.mu.Unlock()
	return nil
}
func (c *copyStore) Create(_ context.Context, s *session.Session) error { return c.put(s) }
func (c *copyStore) Save(_ context.Context, s *session.Session) error   { return c.put(s) }
func (c *copyStore) Load(_ context.Context, id string) (*session.Session, error) {
	c.mu.Lock()
	data, ok := c.sessions[id]
	c.mu.Unlock()
	if !ok {
		return nil, session.ErrNotFound
	}
	var s session.Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	if s.Metadata == nil {
		s.Metadata = map[string]string{}
	}
	return &s, nil
}
func (c *copyStore) List(ctx context.Context, _ session.ListOptions) ([]*session.Session, error) {
	c.mu.Lock()
	ids := make([]string, 0, len(c.sessions))
	for id := range c.sessions {
		ids = append(ids, id)
	}
	c.mu.Unlock()
	var out []*session.Session
	for _, id := range ids {
		s, err := c.Load(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}
func (c *copyStore) Delete(_ context.Context, id string) error {
	c.mu.Lock()
	delete(c.sessions, id)
	c.mu.Unlock()
	return nil
}
func (c *copyStore) Close() error { return nil }

type titleStubProvider struct {
	mu     sync.Mutex
	models []providers.Model
	fail   map[string]bool
	reply  string
	calls  []string
}

func (p *titleStubProvider) Name() string               { return "stub" }
func (p *titleStubProvider) Models() []providers.Model  { return p.models }
func (p *titleStubProvider) Stream(context.Context, providers.Request) (<-chan providers.Chunk, error) {
	return nil, errors.New("not implemented")
}
func (p *titleStubProvider) Complete(_ context.Context, req providers.Request) (providers.Response, error) {
	p.mu.Lock()
	p.calls = append(p.calls, req.Model)
	fail := p.fail[req.Model]
	p.mu.Unlock()
	if fail {
		return providers.Response{}, errors.New("model unavailable")
	}
	return providers.Response{Model: req.Model, Content: p.reply}, nil
}
func (p *titleStubProvider) called() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func titleFixture(t *testing.T, sessionCfg config.SessionConfig, prov *titleStubProvider, history []providers.Message) (*Server, *copyStore, string) {
	t.Helper()
	store := newCopyStore()
	cfg := config.Default()
	cfg.Session = sessionCfg
	s := &Server{cfg: cfg, sessionStore: store}
	sess := session.NewSession(t.TempDir())
	if err := store.Create(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	a := agent.New(agent.Config{Provider: prov, Model: "main", MaxTokens: 100})
	t.Cleanup(a.Shutdown)
	a.RestoreHistory(history)
	if err := s.saveSessionState(context.Background(), sess.ID, a); err != nil {
		t.Fatal(err)
	}
	s.titles.wait() // the background title call
	t.Cleanup(s.titles.stop)
	return s, store, sess.ID
}

var firstExchange = []providers.Message{
	{Role: "user", Content: "please fix the login bug where the session cookie expires immediately after sign in on Safari"},
	{Role: "assistant", Content: "Found it: the cookie max-age was in ms."},
}

func loadTitle(t *testing.T, store *copyStore, id string) (string, string) {
	t.Helper()
	sess, err := store.Load(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return sess.Title, sess.Metadata[titleSourceKey]
}

func TestSessionTitle_ModelTitleAfterFirstExchangeUsesCheapModel(t *testing.T) {
	prov := &titleStubProvider{reply: `"Fix Safari login cookie."`, models: []providers.Model{
		{ID: "main", CostOut: 15}, {ID: "free-unknown", CostOut: 0}, {ID: "cheap", CostOut: 0.6}, {ID: "old", CostOut: 0.1, Status: "deprecated"},
	}}
	_, store, id := titleFixture(t, config.SessionConfig{AutoTitle: true, TitleTimeoutSec: 5}, prov, firstExchange)
	title, source := loadTitle(t, store, id)
	if title != "Fix Safari login cookie" || source != titleSourceModel {
		t.Fatalf("title=%q source=%q", title, source)
	}
	if calls := prov.called(); len(calls) != 1 || calls[0] != "cheap" {
		t.Fatalf("title calls = %v, want [cheap]", calls)
	}
}

func TestSessionTitle_FallsBackToSessionModelThenPlaceholder(t *testing.T) {
	prov := &titleStubProvider{reply: "Safari cookie fix", fail: map[string]bool{"cheap": true}, models: []providers.Model{{ID: "cheap", CostOut: 1}}}
	_, store, id := titleFixture(t, config.SessionConfig{AutoTitle: true, TitleTimeoutSec: 5}, prov, firstExchange)
	if title, source := loadTitle(t, store, id); title != "Safari cookie fix" || source != titleSourceModel {
		t.Fatalf("fallback title=%q source=%q", title, source)
	}
	if calls := prov.called(); strings.Join(calls, ",") != "cheap,main" {
		t.Fatalf("calls = %v", calls)
	}

	broken := &titleStubProvider{fail: map[string]bool{"main": true}}
	_, store, id = titleFixture(t, config.SessionConfig{AutoTitle: true, TitleTimeoutSec: 5}, broken, firstExchange)
	title, source := loadTitle(t, store, id)
	if source != "" || !strings.HasPrefix(title, "please fix the login bug") {
		t.Fatalf("placeholder not kept: title=%q source=%q", title, source)
	}
}

func TestSessionTitle_ConfiguredModelOffSwitchAndIncompleteExchange(t *testing.T) {
	prov := &titleStubProvider{reply: "Configured", models: []providers.Model{{ID: "cheap", CostOut: 1}}}
	_, store, id := titleFixture(t, config.SessionConfig{AutoTitle: true, TitleModel: "titler", TitleTimeoutSec: 5}, prov, firstExchange)
	if title, _ := loadTitle(t, store, id); title != "Configured" {
		t.Fatalf("title = %q", title)
	}
	if calls := prov.called(); len(calls) != 1 || calls[0] != "titler" {
		t.Fatalf("configured model not used: %v", calls)
	}

	off := &titleStubProvider{reply: "Nope"}
	_, store, id = titleFixture(t, config.SessionConfig{AutoTitle: false}, off, firstExchange)
	if title, source := loadTitle(t, store, id); source != "" || !strings.HasPrefix(title, "please fix") || len(off.called()) != 0 {
		t.Fatalf("auto_title=false still called the model: %q %q %v", title, source, off.called())
	}

	early := &titleStubProvider{reply: "Too early"}
	_, _, _ = titleFixture(t, config.SessionConfig{AutoTitle: true}, early, firstExchange[:1])
	if len(early.called()) != 0 {
		t.Fatalf("title generated before the first reply: %v", early.called())
	}
}

func TestSessionTitle_SessionListReportsSource(t *testing.T) {
	prov := &titleStubProvider{reply: "Listed title"}
	s, _, id := titleFixture(t, config.SessionConfig{AutoTitle: true, TitleTimeoutSec: 5}, prov, firstExchange)
	result, rpcErr := s.handleSessionList(context.Background(), nil)
	if rpcErr != nil {
		t.Fatal(rpcErr.Message)
	}
	list := result.(*SessionListResult).Sessions
	if len(list) != 1 || list[0].ID != id || list[0].Title != "Listed title" || list[0].TitleSource != "model" {
		t.Fatalf("session.list = %+v", list)
	}
}

func TestTitleModelFor(t *testing.T) {
	if got := titleModelFor("pinned", []providers.Model{{ID: "x", CostOut: 1}}, "main"); got != "pinned" {
		t.Fatal(got)
	}
	if got := titleModelFor("", nil, "main"); got != "main" {
		t.Fatal(got)
	}
	if got := titleModelFor("", []providers.Model{{ID: "a", CostOut: 3}, {ID: "b", CostOut: 2}}, "main"); got != "b" {
		t.Fatal(got)
	}
}

func TestPlanDeepRPC(t *testing.T) {
	t.Setenv("OVERKILL_HOME", t.TempDir())
	store := newCopyStore()
	project := filepath.Join(t.TempDir(), "rpcproj")
	if err := os.MkdirAll(filepath.Join(project, "pkg", "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sess := session.NewSession(project)
	if err := store.Create(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	s := &Server{cfg: config.Default(), sessionStore: store}
	params, _ := json.Marshal(PlanDeepParams{SessionID: sess.ID})
	result, rpcErr := s.handlePlanDeep(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr.Message)
	}
	out := result.(*PlanDeepResult)
	if !strings.HasSuffix(out.PlanPath, "rpcproj-deep-plan.md") || out.Phases < 2 || !strings.Contains(out.Message, out.PlanPath) {
		t.Fatalf("plan.deep result = %+v", out)
	}
	if _, err := os.Stat(out.PlanPath); err != nil {
		t.Fatal(err)
	}
	params, _ = json.Marshal(PlanDeepParams{SessionID: "missing"})
	if _, rpcErr := s.handlePlanDeep(context.Background(), params); rpcErr == nil || rpcErr.Code != InvalidParams {
		t.Fatalf("unknown session should be InvalidParams, got %+v", rpcErr)
	}
}

func TestSessionTitle_KeepsTitleAPersonChose(t *testing.T) {
	store := newCopyStore()
	s := &Server{cfg: config.Default(), sessionStore: store}
	s.cfg.Session = config.SessionConfig{AutoTitle: true, TitleTimeoutSec: 5}
	t.Cleanup(s.titles.stop)
	prov := &titleStubProvider{reply: "Model title"}

	// A title written before title_source existed (no metadata) that is not
	// the first-message placeholder.
	legacy := session.NewSession(t.TempDir())
	legacy.Title = "My release checklist"
	if err := store.Create(context.Background(), legacy); err != nil {
		t.Fatal(err)
	}
	// A title given to session.create.
	params, _ := json.Marshal(map[string]string{"folder": t.TempDir(), "title": "Named at creation"})
	created, rpcErr := s.handleSessionCreate(context.Background(), params)
	if rpcErr != nil {
		t.Fatal(rpcErr.Message)
	}
	named := created.(*SessionCreateResult).Session.ID

	for _, id := range []string{legacy.ID, named} {
		a := agent.New(agent.Config{Provider: prov, Model: "main", MaxTokens: 100})
		t.Cleanup(a.Shutdown)
		a.RestoreHistory(firstExchange)
		if err := s.saveSessionState(context.Background(), id, a); err != nil {
			t.Fatal(err)
		}
	}
	s.titles.wait()
	if title, _ := loadTitle(t, store, legacy.ID); title != "My release checklist" {
		t.Fatalf("legacy title replaced: %q", title)
	}
	if title, source := loadTitle(t, store, named); title != "Named at creation" || source != titleSourceUser {
		t.Fatalf("created title replaced: %q %q", title, source)
	}
	if calls := prov.called(); len(calls) != 0 {
		t.Fatalf("model called for a chosen title: %v", calls)
	}
}

func TestSessionTitle_WaitsForBusySessionThenAppliesOnNextSave(t *testing.T) {
	store := newCopyStore()
	s := &Server{cfg: config.Default(), sessionStore: store}
	s.cfg.Session = config.SessionConfig{AutoTitle: true, TitleTimeoutSec: 5}
	t.Cleanup(s.titles.stop)
	sess := session.NewSession(t.TempDir())
	if err := store.Create(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	prov := &titleStubProvider{reply: "Busy session title"}
	a := agent.New(agent.Config{Provider: prov, Model: "main", MaxTokens: 100})
	t.Cleanup(a.Shutdown)
	a.RestoreHistory(firstExchange)

	// A turn holds the session while the title arrives.
	release, err := s.beginSessionOperation(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveSessionState(context.Background(), sess.ID, a); err != nil {
		t.Fatal(err)
	}
	s.titles.wait()
	if title, source := loadTitle(t, store, sess.ID); source != "" || !strings.HasPrefix(title, "please fix") {
		t.Fatalf("title written while the session was busy: %q %q", title, source)
	}
	// The running operation's next history save applies it.
	if err := s.saveSessionState(context.Background(), sess.ID, a); err != nil {
		t.Fatal(err)
	}
	release()
	if title, source := loadTitle(t, store, sess.ID); title != "Busy session title" || source != titleSourceModel {
		t.Fatalf("pending title not applied: %q %q", title, source)
	}
	// The worker never left the session marked busy.
	release2, err := s.beginSessionOperation(sess.ID)
	if err != nil {
		t.Fatalf("session left busy: %v", err)
	}
	release2()
}

func TestTitleModelFor_SkipsNonTextModels(t *testing.T) {
	catalogue := []providers.Model{
		{ID: "image", CostIn: 0.01, CostOut: 0.01, OutputModalities: []string{"image"}},
		{ID: "pricey-in", CostIn: 5, CostOut: 0.5},
		{ID: "balanced", CostIn: 0.5, CostOut: 1, OutputModalities: []string{"text"}},
	}
	if got := titleModelFor("", catalogue, "main"); got != "balanced" {
		t.Fatalf("got %q, want balanced", got)
	}
}
