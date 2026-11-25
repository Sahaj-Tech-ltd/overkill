// Package qq implements a gateway for QQ official bots (bot.q.qq.com).
//
// Receive: the bot gets an access token from app_id + client_secret
// (POST /app/getAppAccessToken), asks GET /gateway for the WebSocket URL,
// connects, waits for Hello (op 10), sends Identify (op 2) with the
// GROUP_AND_C2C_EVENT intent (1<<25) or Resume (op 6) when it has a
// session, and heartbeats (op 1) with the last sequence number. It handles
// C2C_MESSAGE_CREATE (direct messages) and GROUP_AT_MESSAGE_CREATE (group
// messages that @ the bot). Reconnect (op 7) resumes; Invalid Session
// (op 9) starts a new session. A missed heartbeat ACK or a dead socket
// reconnects with exponential backoff.
//
// Security: events only arrive over the TLS WebSocket the bot opened with
// its own access token. AllowedUsers, when set, limits who is answered
// (user_openid for DMs, member_openid in groups); ignored ids are logged
// so the owner can add them.
//
// Send: QQ messages cannot be edited, so PostInitial and Update are no-ops
// and Final sends a passive reply (msg_id + increasing msg_seq) through
// POST /v2/users/{openid}/messages or /v2/groups/{group_openid}/messages.
// Long answers are split into at most four parts (the passive-reply limit
// per message).
package qq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

// Endpoints (https://bot.q.qq.com/wiki/develop/api-v2/).
const (
	DefaultAPIBase    = "https://api.bot.qq.com"
	SandboxAPIBase    = "https://sandbox.api.sgroup.qq.com"
	DefaultTokenURL   = "https://api.bot.qq.com/app/getAppAccessToken"
	IntentGroupAndC2C = 1 << 25

	maxPartBytes = 2000
	maxParts     = 4 // C2C allows 4 passive replies per msg_id, groups 5
	maxBodyBytes = 4 << 20
	dedupeTTL    = 10 * time.Minute
	minBackoff   = 2 * time.Second
	maxBackoff   = 5 * time.Minute
)

// Gateway opcodes.
const (
	opDispatch       = 0
	opHeartbeat      = 1
	opIdentify       = 2
	opResume         = 6
	opReconnect      = 7
	opInvalidSession = 9
	opHello          = 10
	opHeartbeatACK   = 11
)

// Config is the resolved gateway configuration.
type Config struct {
	AppID        string
	ClientSecret string
	Sandbox      bool
	AllowedUsers []string
	MaxTextLen   int

	// Overrides for tests.
	APIBase    string // default by Sandbox
	TokenURL   string
	HTTPClient *http.Client
	Dialer     *websocket.Dialer
	MinBackoff time.Duration
	MaxBackoff time.Duration
}

// Bot implements gateway.Channel for QQ.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger
	allowed    map[string]bool
	client     *http.Client

	dispatch func(ctx context.Context, in gateway.Inbound, reply gateway.Reply)

	tokMu    sync.Mutex
	token    string
	tokenExp time.Time

	mu        sync.Mutex
	sessionID string
	seq       int64
	healthy   bool
	failures  int

	seenMu sync.Mutex
	seen   map[string]time.Time
}

// NewBot validates cfg and returns a Bot. It does not connect.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	if cfg.AppID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("qq: app_id and client_secret are required")
	}
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
		if cfg.Sandbox {
			cfg.APIBase = SandboxAPIBase
		}
	}
	cfg.APIBase = strings.TrimRight(cfg.APIBase, "/")
	if cfg.TokenURL == "" {
		cfg.TokenURL = DefaultTokenURL
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = minBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = maxBackoff
	}
	b := &Bot{
		cfg:        cfg,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		allowed:    map[string]bool{},
		client:     cfg.HTTPClient,
		seen:       map[string]time.Time{},
	}
	if b.client == nil {
		b.client = &http.Client{Timeout: 30 * time.Second}
	}
	for _, u := range cfg.AllowedUsers {
		if u = strings.TrimSpace(u); u != "" {
			b.allowed[u] = true
		}
	}
	b.dispatch = func(ctx context.Context, in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("qq: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(ctx, in, reply)
	}
	return b, nil
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "qq" }

// Healthy reports whether the WebSocket session is ready.
func (b *Bot) Healthy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.healthy
}

// Notify sends an active message: target is a user openid, "user:<openid>"
// or "group:<group_openid>". QQ limits active messages per user and day.
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	kind, id := "user", target
	if k, v, ok := strings.Cut(target, ":"); ok {
		kind, id = k, v
	}
	if id == "" || strings.ContainsAny(id, "/?#") || (kind != "user" && kind != "group") {
		return fmt.Errorf("qq: notify: invalid target %q", target)
	}
	r := &reply{bot: b, kind: kind, id: id}
	return r.send(ctx, text)
}

// Run keeps a gateway session open until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	for {
		err := b.session(ctx)
		b.setHealthy(false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := b.nextBackoff()
		b.Logger.Printf("qq: %v; reconnecting in %v", err, delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (b *Bot) nextBackoff() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := b.cfg.MinBackoff
	for i := 0; i < b.failures && d < b.cfg.MaxBackoff; i++ {
		d *= 2
	}
	if d > b.cfg.MaxBackoff {
		d = b.cfg.MaxBackoff
	}
	b.failures++
	return d
}

func (b *Bot) setHealthy(v bool) {
	b.mu.Lock()
	b.healthy = v
	if v {
		b.failures = 0
	}
	b.mu.Unlock()
}

// ── access token ───────────────────────────────────────────────────────

func (b *Bot) accessToken(ctx context.Context, force bool) (string, error) {
	b.tokMu.Lock()
	defer b.tokMu.Unlock()
	if !force && b.token != "" && time.Now().Before(b.tokenExp) {
		return b.token, nil
	}
	body, _ := json.Marshal(map[string]string{"appId": b.cfg.AppID, "clientSecret": b.cfg.ClientSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.TokenURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	var res struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"` // documented as number, sent as string
		Code        int             `json:"code"`
		Message     string          `json:"message"`
	}
	if err := b.doJSON(req, &res); err != nil {
		return "", fmt.Errorf("qq: access token: %w", err)
	}
	if res.AccessToken == "" {
		return "", fmt.Errorf("qq: access token: code %d: %s", res.Code, res.Message)
	}
	secs, _ := strconv.Atoi(strings.Trim(string(res.ExpiresIn), `" `))
	if secs <= 0 {
		secs = 7200
	}
	// Refresh a minute before expiry (QQ hands out a new token in the
	// last 60s and keeps the old one valid meanwhile).
	ttl := time.Duration(secs)*time.Second - 90*time.Second
	if ttl < 30*time.Second {
		ttl = time.Duration(secs) * time.Second / 2
	}
	b.token, b.tokenExp = res.AccessToken, time.Now().Add(ttl)
	return b.token, nil
}

// doJSON performs req and decodes a JSON response; non-2xx is an error
// carrying QQ's code/message.
func (b *Bot) doJSON(req *http.Request, out any) error {
	resp, err := b.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, ue.Err)
		}
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Code    int    `json:"code"`
			ErrCode int    `json:"err_code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		code := e.ErrCode
		if code == 0 {
			code = e.Code
		}
		return fmt.Errorf("%s %s: HTTP %d (code %d): %s", req.Method, req.URL.Path, resp.StatusCode, code, e.Message)
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: decode: %w", req.Method, req.URL.Path, err)
		}
	}
	return nil
}

// api calls the OpenAPI with the access token, refreshing it once when
// QQ answers 401.
func (b *Bot) api(ctx context.Context, method, path string, body any, out any) error {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.accessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, b.cfg.APIBase+path, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "QQBot "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		err = b.doJSON(req, out)
		if err != nil && attempt == 0 && strings.Contains(err.Error(), "HTTP 401") {
			continue
		}
		return err
	}
	return nil
}

// ── gateway session ────────────────────────────────────────────────────

type payload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  int64           `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
	ID string          `json:"id,omitempty"`
}

type wsConn struct {
	c  *websocket.Conn
	mu sync.Mutex
}

func (w *wsConn) send(op int, d any) error {
	msg := map[string]any{"op": op, "d": d}
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return w.c.WriteJSON(msg)
}

func (b *Bot) session(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("qq: panic in session: %v", r)
		}
	}()
	var gw struct {
		URL string `json:"url"`
	}
	if err := b.api(ctx, http.MethodGet, "/gateway", nil, &gw); err != nil {
		return fmt.Errorf("get gateway url: %w", err)
	}
	if !strings.HasPrefix(gw.URL, "wss://") && !strings.HasPrefix(gw.URL, "ws://127.0.0.1") {
		return fmt.Errorf("gateway url %q is not wss://", gw.URL)
	}
	dialer := b.cfg.Dialer
	if dialer == nil {
		dialer = &websocket.Dialer{HandshakeTimeout: 30 * time.Second, Proxy: http.ProxyFromEnvironment}
	}
	c, _, err := dialer.DialContext(ctx, gw.URL, nil)
	if err != nil {
		return fmt.Errorf("dial gateway: %w", err)
	}
	c.SetReadLimit(maxBodyBytes)
	ws := &wsConn{c: c}
	done := make(chan struct{})
	defer close(done)
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()

	// Hello.
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	var hello payload
	if err := c.ReadJSON(&hello); err != nil {
		return fmt.Errorf("read hello: %w", err)
	}
	if hello.Op != opHello {
		return fmt.Errorf("expected hello (op 10), got op %d", hello.Op)
	}
	var hd struct {
		HeartbeatInterval int64 `json:"heartbeat_interval"`
	}
	_ = json.Unmarshal(hello.D, &hd)
	interval := time.Duration(hd.HeartbeatInterval) * time.Millisecond
	if interval <= 0 {
		interval = 41250 * time.Millisecond
	}

	tok, err := b.accessToken(ctx, false)
	if err != nil {
		return err
	}
	b.mu.Lock()
	sid, seq := b.sessionID, b.seq
	b.mu.Unlock()
	if sid != "" {
		err = ws.send(opResume, map[string]any{"token": "QQBot " + tok, "session_id": sid, "seq": seq})
	} else {
		err = ws.send(opIdentify, map[string]any{
			"token":      "QQBot " + tok,
			"intents":    IntentGroupAndC2C,
			"shard":      []int{0, 1},
			"properties": map[string]string{"$os": "overkill", "$browser": "overkill", "$device": "overkill"},
		})
	}
	if err != nil {
		return fmt.Errorf("identify: %w", err)
	}

	// Heartbeat; a heartbeat that is not ACKed before the next one is due
	// means a zombie connection.
	var ackMu sync.Mutex
	acked := true
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				ackMu.Lock()
				ok := acked
				acked = false
				ackMu.Unlock()
				if !ok {
					b.Logger.Printf("qq: heartbeat not acknowledged; reconnecting")
					_ = c.Close()
					return
				}
				b.mu.Lock()
				var d any
				if b.seq > 0 {
					d = b.seq
				}
				b.mu.Unlock()
				if err := ws.send(opHeartbeat, d); err != nil {
					_ = c.Close()
					return
				}
			}
		}
	}()

	for {
		_ = c.SetReadDeadline(time.Now().Add(interval*2 + 30*time.Second))
		var p payload
		if err := c.ReadJSON(&p); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var ce *websocket.CloseError
			if errors.As(err, &ce) && (ce.Code == 4004 || ce.Code == 4006 || ce.Code == 4007 || ce.Code == 4009 || (ce.Code >= 4900 && ce.Code <= 4913)) {
				b.resetSession()
				if ce.Code == 4004 {
					_, _ = b.accessToken(ctx, true)
				}
			}
			return fmt.Errorf("read: %w", err)
		}
		switch p.Op {
		case opDispatch:
			if p.S > 0 {
				b.mu.Lock()
				b.seq = p.S
				b.mu.Unlock()
			}
			b.handleDispatch(ctx, p)
		case opHeartbeatACK:
			ackMu.Lock()
			acked = true
			ackMu.Unlock()
		case opReconnect:
			return errors.New("server asked to reconnect (op 7)")
		case opInvalidSession:
			b.resetSession()
			return errors.New("invalid session (op 9); identifying again")
		}
	}
}

func (b *Bot) resetSession() {
	b.mu.Lock()
	b.sessionID, b.seq = "", 0
	b.mu.Unlock()
}

type author struct {
	ID           string `json:"id"`
	UserOpenID   string `json:"user_openid"`
	MemberOpenID string `json:"member_openid"`
}

type messageEvent struct {
	ID          string `json:"id"`
	Content     string `json:"content"`
	GroupOpenID string `json:"group_openid"`
	GroupID     string `json:"group_id"`
	Author      author `json:"author"`
}

func (b *Bot) handleDispatch(ctx context.Context, p payload) {
	switch p.T {
	case "READY":
		var r struct {
			SessionID string `json:"session_id"`
			User      struct {
				Username string `json:"username"`
			} `json:"user"`
		}
		_ = json.Unmarshal(p.D, &r)
		b.mu.Lock()
		b.sessionID = r.SessionID
		b.mu.Unlock()
		b.setHealthy(true)
		b.Logger.Printf("qq: ready as %s", r.User.Username)
	case "RESUMED":
		b.setHealthy(true)
		b.Logger.Printf("qq: session resumed")
	case "C2C_MESSAGE_CREATE", "GROUP_AT_MESSAGE_CREATE":
		var m messageEvent
		if err := json.Unmarshal(p.D, &m); err != nil {
			b.Logger.Printf("qq: bad %s payload: %v", p.T, err)
			return
		}
		b.handleMessage(ctx, p.T == "C2C_MESSAGE_CREATE", m)
	}
}

func (b *Bot) handleMessage(ctx context.Context, direct bool, m messageEvent) {
	if m.ID == "" || b.duplicate(m.ID) {
		return
	}
	var from, kind, id string
	if direct {
		from = firstNonEmpty(m.Author.UserOpenID, m.Author.ID)
		kind, id = "user", from
	} else {
		from = firstNonEmpty(m.Author.MemberOpenID, m.Author.ID)
		kind, id = "group", firstNonEmpty(m.GroupOpenID, m.GroupID)
	}
	if from == "" || id == "" {
		return
	}
	if len(b.allowed) > 0 && !b.allowed[from] {
		b.Logger.Printf("qq: ignored message from unlisted openid %s", from)
		return
	}
	text := strings.TrimSpace(m.Content)
	if text == "" {
		return
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	b.dispatch(ctx, gateway.Inbound{
		Channel:  "qq",
		ChatKey:  "qq:" + kind + ":" + id,
		From:     from,
		Text:     text,
		IsDirect: direct,
	}, &reply{bot: b, kind: kind, id: id, msgID: m.ID})
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func (b *Bot) duplicate(id string) bool {
	b.seenMu.Lock()
	defer b.seenMu.Unlock()
	now := time.Now()
	for k, at := range b.seen {
		if now.Sub(at) > dedupeTTL {
			delete(b.seen, k)
		}
	}
	if _, ok := b.seen[id]; ok {
		return true
	}
	b.seen[id] = now
	return false
}

// reply sends passive replies to one inbound message (or active messages
// when msgID is empty).
type reply struct {
	bot   *Bot
	kind  string // "user" | "group"
	id    string
	msgID string

	mu  sync.Mutex
	seq int
}

func (r *reply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "qq", nil
}

func (r *reply) Update(context.Context, string, string) error { return nil }

func (r *reply) Final(ctx context.Context, _ string, text string) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	err := r.send(sctx, text)
	if err != nil {
		r.bot.Logger.Printf("qq: reply to %s %s failed: %v", r.kind, r.id, err)
	}
	return err
}

func (r *reply) Error(ctx context.Context, h string, err error) error {
	return r.Final(ctx, h, "Error: "+err.Error())
}

func (r *reply) StartTyping() (stop func()) { return func() {} }

func (r *reply) send(ctx context.Context, text string) error {
	path := "/v2/users/" + url.PathEscape(r.id) + "/messages"
	if r.kind == "group" {
		path = "/v2/groups/" + url.PathEscape(r.id) + "/messages"
	}
	for _, part := range splitText(text, maxPartBytes, maxParts) {
		body := map[string]any{"content": part, "msg_type": 0}
		if r.msgID != "" {
			r.mu.Lock()
			r.seq++
			seq := r.seq
			r.mu.Unlock()
			body["msg_id"] = r.msgID
			body["msg_seq"] = seq
		}
		if err := r.bot.api(ctx, http.MethodPost, path, body, nil); err != nil {
			return err
		}
	}
	return nil
}

// splitText cuts text into at most parts pieces of at most maxBytes bytes.
func splitText(text string, maxBytes, parts int) []string {
	var out []string
	rest := strings.TrimSpace(text)
	if rest == "" {
		rest = "(no output)"
	}
	for rest != "" && len(out) < parts {
		if len(out) == parts-1 && len(rest) > maxBytes {
			out = append(out, gateway.TruncateMessage(rest, maxBytes-4))
			break
		}
		head, tail := gateway.ChunkAtRune(rest, maxBytes)
		out = append(out, head)
		rest = strings.TrimSpace(tail)
	}
	return out
}
