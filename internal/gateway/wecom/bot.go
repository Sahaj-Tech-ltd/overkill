// Package wecom implements a WeCom (企业微信, WeChat Work) self-built app
// gateway.
//
// Receive: WeCom calls the app's callback URL (path /wecom/callback, any
// prefix) with msg_signature, timestamp and nonce. GET is the one-time
// URL check: the signature over echostr is verified and the decrypted
// echostr is returned. POST carries an XML envelope whose Encrypt field is
// AES-256-CBC encrypted with the EncodingAESKey; the signature is verified
// before anything is decrypted, the receive ID must equal corp_id and the
// AgentID must equal agent_id. A request that fails any check is rejected
// with 403 and never reaches the agent. Accepted requests are answered
// with an empty 200 at once (WeCom retries when it gets no answer within
// five seconds) and duplicates are dropped by MsgId.
//
// Send: WeCom app messages cannot be edited, so PostInitial and Update are
// no-ops and Final sends the answer through cgi-bin/message/send (text,
// split at 2048 bytes) with an access token from cgi-bin/gettoken, cached
// until shortly before it expires and refreshed when WeCom reports it
// invalid.
package wecom

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/webhookhttp"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

const (
	// CallbackPath is where WeCom posts messages (configure
	// https://<your host>/wecom/callback as the app's receive URL).
	CallbackPath   = "/wecom/callback"
	DefaultAPIBase = "https://qyapi.weixin.qq.com"
	maxTextBytes   = 2048
	maxParts       = 5
	maxBodyBytes   = 1 << 20
	dedupeTTL      = 10 * time.Minute
)

// Config is the resolved gateway configuration.
type Config struct {
	CorpID         string
	CorpSecret     string
	AgentID        int
	Token          string
	EncodingAESKey string
	// Listen is the standalone callback server address (used when
	// Listener is nil).
	Listen string
	// Listener overrides the HTTP listener (a shared webhook listener).
	Listener webhookhttp.Listener
	// AllowedUsers optionally limits who is answered (WeCom userids).
	AllowedUsers []string
	MaxTextLen   int
	APIBase      string       // default https://qyapi.weixin.qq.com
	HTTPClient   *http.Client // nil = 30s timeout
}

// Bot implements gateway.Channel for WeCom.
type Bot struct {
	cfg        Config
	crypt      *cryptor
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger
	allowed    map[string]bool
	client     *http.Client

	// runCtx is the Run context; dispatched turns outlive the HTTP request.
	ctxMu  sync.Mutex
	runCtx context.Context

	dispatch func(ctx context.Context, in gateway.Inbound, reply gateway.Reply)

	tokMu     sync.Mutex
	token     string
	tokenExp  time.Time
	lastToken atomic.Value // string; read by scrub without tokMu
	seenMu    sync.Mutex
	seen      map[string]time.Time
	healthMu  sync.Mutex
	listening bool
}

// NewBot validates cfg and returns a Bot. It does not listen; Run does.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.CorpID = strings.TrimSpace(cfg.CorpID)
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}
	cfg.APIBase = strings.TrimRight(cfg.APIBase, "/")
	switch {
	case cfg.CorpID == "":
		return nil, errors.New("wecom: corp_id is required")
	case cfg.CorpSecret == "":
		return nil, errors.New("wecom: corp_secret is required")
	case cfg.AgentID <= 0:
		return nil, errors.New("wecom: agent_id is required")
	case cfg.Listener == nil && cfg.Listen == "":
		return nil, errors.New("wecom: listen address is required")
	}
	c, err := newCryptor(cfg.Token, cfg.EncodingAESKey, cfg.CorpID)
	if err != nil {
		return nil, err
	}
	b := &Bot{
		cfg:        cfg,
		crypt:      c,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		allowed:    map[string]bool{},
		client:     cfg.HTTPClient,
		seen:       map[string]time.Time{},
		runCtx:     context.Background(),
	}
	if b.client == nil {
		b.client = &http.Client{Timeout: 30 * time.Second}
	}
	for _, u := range cfg.AllowedUsers {
		if u = strings.TrimSpace(u); u != "" {
			b.allowed[strings.ToLower(u)] = true
		}
	}
	b.dispatch = func(ctx context.Context, in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("wecom: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(ctx, in, reply)
	}
	return b, nil
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "wecom" }

// Healthy reports whether the callback listener is up.
func (b *Bot) Healthy() bool {
	b.healthMu.Lock()
	defer b.healthMu.Unlock()
	return b.listening
}

// Run serves the callback until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	b.ctxMu.Lock()
	b.runCtx = ctx
	b.ctxMu.Unlock()
	l := b.cfg.Listener
	if l == nil {
		l = webhookhttp.Standalone{Addr: b.cfg.Listen}
	}
	b.healthMu.Lock()
	b.listening = true
	b.healthMu.Unlock()
	defer func() {
		b.healthMu.Lock()
		b.listening = false
		b.healthMu.Unlock()
	}()
	b.Logger.Printf("wecom: callback listening (path %s)", CallbackPath)
	if err := l.Serve(ctx, b.Handler()); err != nil {
		return err
	}
	return ctx.Err()
}

func (b *Bot) context() context.Context {
	b.ctxMu.Lock()
	defer b.ctxMu.Unlock()
	return b.runCtx
}

// Notify sends an unsolicited text to a WeCom userid.
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsAny(target, "|@ ") {
		return fmt.Errorf("wecom: notify: invalid userid %q", target)
	}
	return b.send(ctx, target, text)
}

// Handler returns the callback handler (routes on the path suffix so a
// reverse proxy may add a prefix).
func (b *Bot) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, CallbackPath) {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			b.handleVerify(w, r)
		case http.MethodPost:
			b.handleMessage(w, r)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
}

func (b *Bot) handleVerify(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query() // echostr arrives URL-encoded; Query decodes it
	echo := q.Get("echostr")
	if !b.crypt.verify(q.Get("msg_signature"), q.Get("timestamp"), q.Get("nonce"), echo) {
		b.Logger.Printf("wecom: rejected URL check with a bad signature from %s", r.RemoteAddr)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	plain, err := b.crypt.decrypt(echo)
	if err != nil {
		b.Logger.Printf("wecom: URL check: %v", err)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(plain)
}

type envelopeXML struct {
	ToUserName string `xml:"ToUserName"`
	AgentID    string `xml:"AgentID"`
	Encrypt    string `xml:"Encrypt"`
}

type messageXML struct {
	ToUserName   string `xml:"ToUserName"`
	FromUserName string `xml:"FromUserName"`
	CreateTime   int64  `xml:"CreateTime"`
	MsgType      string `xml:"MsgType"`
	Content      string `xml:"Content"`
	MsgID        string `xml:"MsgId"`
	AgentID      string `xml:"AgentID"`
	Event        string `xml:"Event"`
}

func (b *Bot) handleMessage(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil || len(body) > maxBodyBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	var env envelopeXML
	if err := xml.Unmarshal(body, &env); err != nil || env.Encrypt == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	if !b.crypt.verify(q.Get("msg_signature"), q.Get("timestamp"), q.Get("nonce"), env.Encrypt) {
		b.Logger.Printf("wecom: rejected callback with a bad signature from %s", r.RemoteAddr)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	plain, err := b.crypt.decrypt(env.Encrypt)
	if err != nil {
		b.Logger.Printf("wecom: rejected callback: %v", err)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var m messageXML
	if err := xml.Unmarshal(plain, &m); err != nil {
		b.Logger.Printf("wecom: undecodable message XML: %v", err)
		w.WriteHeader(http.StatusOK)
		return
	}
	// Answer now: WeCom retries when it gets no reply within 5 seconds.
	w.WriteHeader(http.StatusOK)
	b.accept(m)
}

func (b *Bot) accept(m messageXML) {
	if m.AgentID != "" && strings.TrimSpace(m.AgentID) != strconv.Itoa(b.cfg.AgentID) {
		b.Logger.Printf("wecom: ignored message for agent %s (configured %d)", m.AgentID, b.cfg.AgentID)
		return
	}
	if m.ToUserName != "" && m.ToUserName != b.cfg.CorpID {
		b.Logger.Printf("wecom: ignored message addressed to another corp")
		return
	}
	if m.MsgType != "text" {
		if m.MsgType != "event" {
			b.Logger.Printf("wecom: ignored %s message from %s (only text is handled)", m.MsgType, m.FromUserName)
		}
		return
	}
	user := strings.TrimSpace(m.FromUserName)
	if user == "" {
		return
	}
	if len(b.allowed) > 0 && !b.allowed[strings.ToLower(user)] {
		b.Logger.Printf("wecom: ignored message from unlisted user %s", user)
		return
	}
	key := m.MsgID
	if key == "" {
		key = user + "/" + strconv.FormatInt(m.CreateTime, 10)
	}
	if b.duplicate(key) {
		return
	}
	text := strings.TrimSpace(m.Content)
	if text == "" {
		return
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	b.dispatch(b.context(), gateway.Inbound{
		Channel:  "wecom",
		ChatKey:  "wecom:" + user,
		From:     user,
		Text:     text,
		IsDirect: true,
	}, &reply{bot: b, user: user})
}

func (b *Bot) duplicate(key string) bool {
	b.seenMu.Lock()
	defer b.seenMu.Unlock()
	now := time.Now()
	for k, at := range b.seen {
		if now.Sub(at) > dedupeTTL {
			delete(b.seen, k)
		}
	}
	if _, ok := b.seen[key]; ok {
		return true
	}
	b.seen[key] = now
	return false
}

// ── outbound ───────────────────────────────────────────────────────────

type apiResult struct {
	ErrCode     int    `json:"errcode"`
	ErrMsg      string `json:"errmsg"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	InvalidUser string `json:"invaliduser"`
}

// tokenInvalid lists errcodes meaning "fetch a new access_token".
func tokenInvalid(code int) bool { return code == 40001 || code == 40014 || code == 42001 }

func (b *Bot) accessToken(ctx context.Context, force bool) (string, error) {
	b.tokMu.Lock()
	defer b.tokMu.Unlock()
	if !force && b.token != "" && time.Now().Before(b.tokenExp) {
		return b.token, nil
	}
	q := url.Values{"corpid": {b.cfg.CorpID}, "corpsecret": {b.cfg.CorpSecret}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.cfg.APIBase+"/cgi-bin/gettoken?"+q.Encode(), nil)
	if err != nil {
		return "", b.scrub(err)
	}
	var res apiResult
	if err := b.do(req, &res); err != nil {
		return "", fmt.Errorf("wecom: gettoken: %w", err)
	}
	if res.ErrCode != 0 || res.AccessToken == "" {
		return "", fmt.Errorf("wecom: gettoken: errcode %d: %s", res.ErrCode, res.ErrMsg)
	}
	ttl := time.Duration(res.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 7200 * time.Second
	}
	// Refresh five minutes early (WeCom may also invalidate tokens early;
	// send retries once with a fresh token when told so).
	if ttl > 10*time.Minute {
		ttl -= 5 * time.Minute
	} else {
		ttl /= 2
	}
	b.token, b.tokenExp = res.AccessToken, time.Now().Add(ttl)
	b.lastToken.Store(res.AccessToken)
	return b.token, nil
}

func (b *Bot) send(ctx context.Context, user, text string) error {
	for _, part := range splitText(text, maxTextBytes, maxParts) {
		if err := b.sendOne(ctx, user, part); err != nil {
			return err
		}
	}
	return nil
}

func (b *Bot) sendOne(ctx context.Context, user, text string) error {
	payload, _ := json.Marshal(map[string]any{
		"touser":  user,
		"msgtype": "text",
		"agentid": b.cfg.AgentID,
		"text":    map[string]string{"content": text},
		"safe":    0,
	})
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.accessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			b.cfg.APIBase+"/cgi-bin/message/send?access_token="+url.QueryEscape(tok), bytes.NewReader(payload))
		if err != nil {
			return b.scrub(err)
		}
		req.Header.Set("Content-Type", "application/json")
		var res apiResult
		if err := b.do(req, &res); err != nil {
			return fmt.Errorf("wecom: message/send: %w", err)
		}
		if tokenInvalid(res.ErrCode) && attempt == 0 {
			continue
		}
		if res.ErrCode != 0 {
			return fmt.Errorf("wecom: message/send: errcode %d: %s", res.ErrCode, res.ErrMsg)
		}
		if res.InvalidUser != "" {
			return fmt.Errorf("wecom: message/send: user %s is invalid or outside the app's visibility", res.InvalidUser)
		}
		return nil
	}
	return errors.New("wecom: message/send: access token rejected twice")
}

func (b *Bot) do(req *http.Request, out any) error {
	resp, err := b.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return b.scrub(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// scrub removes the corp secret and current token from an error.
func (b *Bot) scrub(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	secrets := []string{b.cfg.CorpSecret, url.QueryEscape(b.cfg.CorpSecret)}
	if tok, _ := b.lastToken.Load().(string); tok != "" {
		secrets = append(secrets, tok, url.QueryEscape(tok))
	}
	for _, p := range secrets {
		if p != "" {
			s = strings.ReplaceAll(s, p, "[redacted]")
		}
	}
	return errors.New(s)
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

// reply maps gateway.Reply onto app messages to one user.
type reply struct {
	bot  *Bot
	user string
}

func (r *reply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "wecom", nil
}

func (r *reply) Update(context.Context, string, string) error { return nil }

func (r *reply) Final(ctx context.Context, _ string, text string) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	err := r.bot.send(sctx, r.user, text)
	if err != nil {
		r.bot.Logger.Printf("wecom: reply to %s failed: %v", r.user, err)
	}
	return err
}

func (r *reply) Error(ctx context.Context, h string, err error) error {
	return r.Final(ctx, h, "Error: "+err.Error())
}

func (r *reply) StartTyping() (stop func()) { return func() {} }
