package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DefaultWebhookListen is the address the shared webhook listener binds
// when [gateways] webhook_listen is empty. Loopback only: a tunnel
// (Cloudflare Tunnel, Tailscale Funnel, ngrok) or reverse proxy must
// publish it as a public HTTPS URL for the vendors to reach it.
const DefaultWebhookListen = "127.0.0.1:8789"

// DefaultWebhookMaxBody caps a webhook request body (1 MiB). Vendor event
// payloads are a few KB; anything larger is refused with 413.
const DefaultWebhookMaxBody int64 = 1 << 20

// WebhookListener is one HTTP server shared by every webhook-based
// gateway (Teams, Google Chat, LINE, Feishu, ...). Each channel claims an
// exact path ("/teams", "/line") with Register or Serve. The server:
//
//   - binds lazily on the first Serve and shuts down when the last Serve
//     returns, so it only listens while a webhook channel is running;
//   - caps request bodies (MaxBody) and sets read/write/idle timeouts;
//   - answers unknown paths with a bare 404 and recovers handler panics
//     with a bare 500, never echoing internal errors to the caller.
//
// Handlers must verify the vendor signature/token themselves before
// trusting anything in the request.
type WebhookListener struct {
	Addr    string
	MaxBody int64
	Logger  *log.Logger

	mu      sync.RWMutex
	routes  map[string]http.Handler
	serving int // active Serve calls
	srv     *http.Server
	ln      net.Listener
}

// NewWebhookListener returns a listener for addr ("" = DefaultWebhookListen).
// It does not bind until Start or Serve.
func NewWebhookListener(addr string) *WebhookListener {
	if strings.TrimSpace(addr) == "" {
		addr = DefaultWebhookListen
	}
	return &WebhookListener{
		Addr:    strings.TrimSpace(addr),
		MaxBody: DefaultWebhookMaxBody,
		Logger:  log.New(io.Discard, "", 0),
		routes:  map[string]http.Handler{},
	}
}

var (
	sharedListenersMu sync.Mutex
	sharedListeners   = map[string]*WebhookListener{}
)

// SharedWebhookListener returns the process-wide listener for addr,
// creating it on first use, so every webhook channel configured with the
// same address shares one port.
func SharedWebhookListener(addr string) *WebhookListener {
	if strings.TrimSpace(addr) == "" {
		addr = DefaultWebhookListen
	}
	addr = strings.TrimSpace(addr)
	sharedListenersMu.Lock()
	defer sharedListenersMu.Unlock()
	if l, ok := sharedListeners[addr]; ok {
		return l
	}
	l := NewWebhookListener(addr)
	sharedListeners[addr] = l
	return l
}

func normalizeWebhookPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || p[0] != '/' {
		return "", fmt.Errorf("webhook: path %q must start with /", p)
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if strings.ContainsAny(p, "?#* \t") {
		return "", fmt.Errorf("webhook: invalid path %q", p)
	}
	return p, nil
}

// Register claims path for h. Paths match exactly (a trailing slash is
// ignored). Registering a path twice is an error.
func (l *WebhookListener) Register(path string, h http.Handler) error {
	if h == nil {
		return errors.New("webhook: nil handler")
	}
	p, err := normalizeWebhookPath(path)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, dup := l.routes[p]; dup {
		return fmt.Errorf("webhook: path %s is already registered", p)
	}
	l.routes[p] = h
	return nil
}

// Unregister releases path. Unknown paths are ignored.
func (l *WebhookListener) Unregister(path string) {
	p, err := normalizeWebhookPath(path)
	if err != nil {
		return
	}
	l.mu.Lock()
	delete(l.routes, p)
	l.mu.Unlock()
}

// Paths returns the registered paths (for status output).
func (l *WebhookListener) Paths() []string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]string, 0, len(l.routes))
	for p := range l.routes {
		out = append(out, p)
	}
	return out
}

// Start binds the address and serves in the background. It is idempotent.
func (l *WebhookListener) Start() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil {
		return nil
	}
	ln, err := net.Listen("tcp", l.Addr)
	if err != nil {
		return fmt.Errorf("webhook listener: listen %s: %w", l.Addr, err)
	}
	srv := &http.Server{
		Handler:           l,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Google Chat waits up to ~25s for a synchronous reply.
		WriteTimeout:   60 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       log.New(io.Discard, "", 0),
	}
	l.srv, l.ln = srv, ln
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			l.Logger.Printf("webhook listener: %v", err)
		}
	}()
	l.Logger.Printf("webhook listener: listening on %s", ln.Addr())
	return nil
}

// ListenAddr returns the bound address ("" when not listening). Tests use
// it with Addr "127.0.0.1:0".
func (l *WebhookListener) ListenAddr() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.ln == nil {
		return ""
	}
	return l.ln.Addr().String()
}

// Close stops the server (in-flight requests get 5s to finish).
func (l *WebhookListener) Close() error {
	l.mu.Lock()
	srv := l.srv
	l.srv, l.ln = nil, nil
	l.mu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// Serve registers path, makes sure the server is listening, and blocks
// until ctx is cancelled. It then unregisters the path and stops the
// server once no Serve call remains. A channel's Run typically ends with
// `return listener.Serve(ctx, "/name", handler)`.
func (l *WebhookListener) Serve(ctx context.Context, path string, h http.Handler) error {
	if err := l.Register(path, h); err != nil {
		return err
	}
	// Count this caller before binding so a concurrent last-Serve exit
	// cannot close the server underneath it.
	l.mu.Lock()
	l.serving++
	l.mu.Unlock()
	release := func() {
		l.Unregister(path)
		l.mu.Lock()
		l.serving--
		var srv *http.Server
		if l.serving == 0 {
			srv = l.srv
			l.srv, l.ln = nil, nil
		}
		l.mu.Unlock()
		if srv != nil {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = srv.Shutdown(sctx)
			cancel()
		}
	}
	if err := l.Start(); err != nil {
		release()
		return err
	}
	<-ctx.Done()
	release()
	return ctx.Err()
}

// ServeHTTP routes by exact path with a body cap and panic recovery.
func (l *WebhookListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			l.Logger.Printf("webhook listener: panic on %s: %v", r.URL.Path, rec)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	}()
	p := r.URL.Path
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	l.mu.RLock()
	h := l.routes[p]
	l.mu.RUnlock()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	max := l.MaxBody
	if max <= 0 {
		max = DefaultWebhookMaxBody
	}
	if r.ContentLength > max {
		http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, max)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	h.ServeHTTP(w, r)
}

// ReadWebhookBody reads the (already size-capped) body of a POST. On
// failure it writes a bare error response (405, 413 or 400) and returns
// ok=false; the caller just returns.
func ReadWebhookBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return nil, false
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "bad request", http.StatusBadRequest)
		}
		return nil, false
	}
	return body, true
}

// WebhookUnauthorized writes a bare 401 without detail. Verification
// failures are logged by the channel, never echoed to the caller.
func WebhookUnauthorized(w http.ResponseWriter) {
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// DedupeSet remembers recently seen event IDs so vendor retries are not
// dispatched twice. Entries older than TTL are dropped lazily.
type DedupeSet struct {
	TTL  time.Duration
	mu   sync.Mutex
	seen map[string]time.Time
}

// Seen records id and reports whether it was already seen within TTL.
// Empty ids are never considered duplicates.
func (s *DedupeSet) Seen(id string) bool {
	if id == "" {
		return false
	}
	ttl := s.TTL
	if ttl <= 0 {
		ttl = time.Hour
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]time.Time{}
	}
	if len(s.seen) > 4096 {
		for k, t := range s.seen {
			if now.Sub(t) > ttl {
				delete(s.seen, k)
			}
		}
	}
	if t, ok := s.seen[id]; ok && now.Sub(t) <= ttl {
		return true
	}
	s.seen[id] = now
	return false
}

// SplitAllowList splits a comma/space/semicolon separated list into
// trimmed, non-empty entries (allowed_users style config values).
func SplitAllowList(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if f = strings.TrimSpace(f); f != "" {
			out[f] = true
		}
	}
	return out
}
