// Package googlechat implements a Google Chat app gateway over HTTP (no
// Google client libraries).
//
// Receive: Chat POSTs interaction events to the app's HTTP endpoint, the
// "/googlechat" path on the shared webhook listener (publish it as
// https://<public-host>/googlechat). Each request carries a bearer token
// that is verified before anything is dispatched:
//
//   - audience = project number (digits): a JWT signed by
//     chat@system.gserviceaccount.com (keys from its X.509 metadata URL),
//     iss chat@system.gserviceaccount.com, aud = the project number;
//   - audience = endpoint URL: a Google-signed OIDC ID token (keys from
//     www.googleapis.com/oauth2/v3/certs), iss accounts.google.com, aud =
//     the URL, email = chat@system.gserviceaccount.com (or, for apps built
//     as Workspace add-ons, the configured add-on service account) with
//     email_verified.
//
// Prefer the project number: with the URL audience any Chat app whose
// owner points it at your URL gets tokens your endpoint accepts.
//
// Reply: answers ready within SyncWait (default 25 s; Chat allows 30 s)
// are returned in the HTTP response. Slower answers are sent with the Chat
// REST API (spaces.messages.create, in the same thread) authenticated as
// the app's service account (RS256 JWT bearer grant, scope chat.bot).
// Without a service account only synchronous answers are possible.
package googlechat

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
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/jwtauth"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

// Google endpoints (overridable for tests).
const (
	ChatIssuer           = "chat@system.gserviceaccount.com"
	DefaultChatCertsURL  = "https://www.googleapis.com/service_accounts/v1/metadata/x509/chat@system.gserviceaccount.com"
	DefaultOIDCCertsURL  = "https://www.googleapis.com/oauth2/v3/certs"
	DefaultAPIBase       = "https://chat.googleapis.com"
	DefaultTokenURL      = "https://oauth2.googleapis.com/token"
	ChatBotScope         = "https://www.googleapis.com/auth/chat.bot"
	DefaultPath          = "/googlechat"
	DefaultSyncWait      = 25 * time.Second
	maxChunk             = 30000 // Chat allows 32 000 bytes per message
	jwtBearerGrant       = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	maxServiceAccountLen = 64 << 10
)

// ServiceAccount is the subset of a service-account JSON key we use.
type ServiceAccount struct {
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
	TokenURI     string `json:"token_uri"`
}

// ParseServiceAccount validates a service-account JSON key.
func ParseServiceAccount(raw string) (*ServiceAccount, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > maxServiceAccountLen {
		return nil, errors.New("service account JSON is too large")
	}
	var sa ServiceAccount
	if err := json.Unmarshal([]byte(raw), &sa); err != nil {
		return nil, errors.New("service_account_json is not valid JSON")
	}
	if sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, errors.New("service_account_json needs client_email and private_key")
	}
	if _, err := jwtauth.ParseRSAPrivateKey(sa.PrivateKey); err != nil {
		return nil, fmt.Errorf("service_account_json: %v", err)
	}
	if sa.TokenURI == "" {
		sa.TokenURI = DefaultTokenURL
	}
	return &sa, nil
}

// IsProjectNumber reports whether audience is a Cloud project number.
func IsProjectNumber(audience string) bool {
	if audience == "" {
		return false
	}
	for _, r := range audience {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Config is the resolved gateway configuration.
type Config struct {
	// ServiceAccountJSON is the app's service-account key (JSON text).
	// Optional: without it replies must be synchronous.
	ServiceAccountJSON string
	// Audience is the project number or the exact endpoint URL configured
	// as the Chat app's authentication audience.
	Audience string
	// AddonEmail is the expected token email for Chat apps built as
	// Workspace add-ons (service-<number>@gcp-sa-gsuiteaddons...). Only
	// used with an endpoint-URL audience.
	AddonEmail string
	// AllowedUsers, when non-empty, limits who may drive the agent
	// ("users/123..." resource names or email addresses).
	AllowedUsers map[string]bool
	Listener     *gateway.WebhookListener
	Path         string
	MaxTextLen   int
	SyncWait     time.Duration

	ChatCertsURL string
	OIDCCertsURL string
	APIBase      string
	HTTPClient   *http.Client
	Now          func() time.Time
}

// Bot implements gateway.Channel for Google Chat.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger

	sa     *ServiceAccount
	keys   *jwtauth.KeySet
	token  *jwtauth.TokenCache
	client *http.Client
	dedupe gateway.DedupeSet

	dispatch func(in gateway.Inbound, reply gateway.Reply)

	mu      sync.Mutex
	runCtx  context.Context
	serving bool
}

// NewBot validates cfg and returns a Bot.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.Audience = strings.TrimSpace(cfg.Audience)
	cfg.AddonEmail = strings.TrimSpace(cfg.AddonEmail)
	if cfg.Audience == "" {
		return nil, errors.New("googlechat: audience (project number or endpoint URL) is required")
	}
	if !IsProjectNumber(cfg.Audience) && !strings.HasPrefix(cfg.Audience, "https://") {
		return nil, errors.New("googlechat: audience must be the project number or an https:// endpoint URL")
	}
	if cfg.Listener == nil {
		return nil, errors.New("googlechat: webhook listener is required")
	}
	if cfg.Path == "" {
		cfg.Path = DefaultPath
	}
	if cfg.SyncWait <= 0 {
		cfg.SyncWait = DefaultSyncWait
	}
	if cfg.ChatCertsURL == "" {
		cfg.ChatCertsURL = DefaultChatCertsURL
	}
	if cfg.OIDCCertsURL == "" {
		cfg.OIDCCertsURL = DefaultOIDCCertsURL
	}
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}
	cfg.APIBase = strings.TrimRight(cfg.APIBase, "/")
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	b := &Bot{
		cfg:        cfg,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		client:     client,
		dedupe:     gateway.DedupeSet{TTL: time.Hour},
	}
	if strings.TrimSpace(cfg.ServiceAccountJSON) != "" {
		sa, err := ParseServiceAccount(cfg.ServiceAccountJSON)
		if err != nil {
			return nil, fmt.Errorf("googlechat: %w", err)
		}
		b.sa = sa
	}
	if IsProjectNumber(cfg.Audience) {
		b.keys = &jwtauth.KeySet{URL: cfg.ChatCertsURL, Format: "x509", Client: client}
	} else {
		b.keys = &jwtauth.KeySet{URL: cfg.OIDCCertsURL, Client: client}
	}
	b.token = &jwtauth.TokenCache{Fetch: b.fetchToken, Now: cfg.Now}
	b.dispatch = func(in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("googlechat: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(b.ctx(), in, reply)
	}
	return b, nil
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "googlechat" }

// Healthy reports whether the endpoint is registered.
func (b *Bot) Healthy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.serving
}

// CanSendAsync reports whether a service account is configured.
func (b *Bot) CanSendAsync() bool { return b.sa != nil }

func (b *Bot) ctx() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runCtx == nil {
		return context.Background()
	}
	return b.runCtx
}

// Run registers the endpoint and blocks until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	b.mu.Lock()
	b.runCtx = ctx
	b.serving = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.serving = false
		b.mu.Unlock()
	}()
	if b.sa == nil {
		b.Logger.Printf("googlechat: no service_account_json; answers slower than %v are dropped", b.cfg.SyncWait)
	}
	return b.cfg.Listener.Serve(ctx, b.cfg.Path, http.HandlerFunc(b.ServeHTTP))
}

// ── verification ────────────────────────────────────────────────────────

func (b *Bot) verify(ctx context.Context, r *http.Request) error {
	tok := jwtauth.BearerToken(r)
	if tok == "" {
		return errors.New("missing bearer token")
	}
	if IsProjectNumber(b.cfg.Audience) {
		_, err := jwtauth.Verify(ctx, tok, b.keys, jwtauth.Options{
			Issuers:   []string{ChatIssuer},
			Audiences: []string{b.cfg.Audience},
			Now:       b.cfg.Now,
		})
		return err
	}
	claims, err := jwtauth.Verify(ctx, tok, b.keys, jwtauth.Options{
		Issuers:   []string{"https://accounts.google.com", "accounts.google.com"},
		Audiences: []string{b.cfg.Audience},
		Now:       b.cfg.Now,
	})
	if err != nil {
		return err
	}
	want := ChatIssuer
	if b.cfg.AddonEmail != "" {
		want = b.cfg.AddonEmail
	}
	if !strings.EqualFold(claims.String("email"), want) || !claims.Bool("email_verified") {
		return fmt.Errorf("token email %q is not %s", claims.String("email"), want)
	}
	return nil
}

// ── events ──────────────────────────────────────────────────────────────

type user struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	Type        string `json:"type"`
}

type space struct {
	Name            string `json:"name"`
	Type            string `json:"type"`      // deprecated: ROOM | DM
	SpaceType       string `json:"spaceType"` // SPACE | GROUP_CHAT | DIRECT_MESSAGE
	SingleUserBotDM bool   `json:"singleUserBotDm"`
}

type message struct {
	Name         string `json:"name"`
	Text         string `json:"text"`
	ArgumentText string `json:"argumentText"`
	Sender       *user  `json:"sender"`
	Thread       *struct {
		Name string `json:"name"`
	} `json:"thread"`
	Space       *space `json:"space"`
	Annotations []struct {
		Type        string `json:"type"`
		UserMention *struct {
			User user   `json:"user"`
			Type string `json:"type"`
		} `json:"userMention"`
	} `json:"annotations"`
}

// event covers both the Chat API interaction event and the Workspace
// add-on event object ({"chat":{...messagePayload...}}).
type event struct {
	Type    string   `json:"type"`
	Space   *space   `json:"space"`
	Message *message `json:"message"`
	User    *user    `json:"user"`
	Chat    *struct {
		User           *user  `json:"user"`
		Space          *space `json:"space"`
		MessagePayload *struct {
			Space   *space   `json:"space"`
			Message *message `json:"message"`
		} `json:"messagePayload"`
		AddedToSpacePayload *struct {
			Space *space `json:"space"`
		} `json:"addedToSpacePayload"`
	} `json:"chat"`
}

// normalized returns (eventType, space, message, user, addon).
func (e *event) normalized() (string, *space, *message, *user, bool) {
	if e.Chat != nil {
		switch {
		case e.Chat.MessagePayload != nil:
			sp := e.Chat.MessagePayload.Space
			if sp == nil {
				sp = e.Chat.Space
			}
			return "MESSAGE", sp, e.Chat.MessagePayload.Message, e.Chat.User, true
		case e.Chat.AddedToSpacePayload != nil:
			return "ADDED_TO_SPACE", e.Chat.AddedToSpacePayload.Space, nil, e.Chat.User, true
		}
		return "", e.Chat.Space, nil, e.Chat.User, true
	}
	sp := e.Space
	if sp == nil && e.Message != nil {
		sp = e.Message.Space
	}
	return e.Type, sp, e.Message, e.User, false
}

// ServeHTTP is the app endpoint.
func (b *Bot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ok := gateway.ReadWebhookBody(w, r)
	if !ok {
		return
	}
	if err := b.verify(r.Context(), r); err != nil {
		b.Logger.Printf("googlechat: rejected request: %v", err)
		gateway.WebhookUnauthorized(w)
		return
	}
	var ev event
	if err := json.Unmarshal(body, &ev); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	typ, sp, msg, usr, addon := ev.normalized()
	if typ != "MESSAGE" || msg == nil || sp == nil || sp.Name == "" {
		writeJSON(w, map[string]any{})
		return
	}
	in, ok := b.inbound(sp, msg, usr)
	if !ok {
		writeJSON(w, map[string]any{})
		return
	}
	reply := newChatReply(b, sp.Name, threadName(msg))
	b.dispatch(in, reply)
	text, sync := reply.waitSync(r.Context(), b.cfg.SyncWait)
	if !sync {
		writeJSON(w, map[string]any{})
		return
	}
	writeJSON(w, syncResponse(text, addon))
}

func threadName(m *message) string {
	if m != nil && m.Thread != nil {
		return m.Thread.Name
	}
	return ""
}

func (b *Bot) inbound(sp *space, msg *message, usr *user) (gateway.Inbound, bool) {
	if b.dedupe.Seen(msg.Name) {
		return gateway.Inbound{}, false
	}
	sender := msg.Sender
	if sender == nil {
		sender = usr
	}
	if sender == nil || sender.Type == "BOT" {
		return gateway.Inbound{}, false
	}
	if len(b.cfg.AllowedUsers) > 0 && !b.cfg.AllowedUsers[sender.Name] && !b.cfg.AllowedUsers[strings.ToLower(sender.Email)] {
		b.Logger.Printf("googlechat: ignored message from unlisted user %s", sender.Name)
		return gateway.Inbound{}, false
	}
	isDirect := sp.SpaceType == "DIRECT_MESSAGE" || sp.Type == "DM" || sp.SingleUserBotDM
	// Chat only delivers space messages that @mention the app, and
	// argumentText is the text with the app mention removed.
	text := strings.TrimSpace(msg.ArgumentText)
	if text == "" {
		text = strings.TrimSpace(msg.Text)
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	if text == "" {
		return gateway.Inbound{}, false
	}
	return gateway.Inbound{
		Channel:  "googlechat",
		ChatKey:  "googlechat:" + sp.Name,
		From:     sender.Name,
		Text:     text,
		IsDirect: isDirect,
	}, true
}

func syncResponse(text string, addon bool) map[string]any {
	msg := map[string]any{"text": text}
	if addon {
		return map[string]any{"hostAppDataAction": map[string]any{
			"chatDataAction": map[string]any{"createMessageAction": map[string]any{"message": msg}},
		}}
	}
	return msg
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// ── REST ────────────────────────────────────────────────────────────────

func (b *Bot) fetchToken(ctx context.Context) (string, time.Duration, error) {
	if b.sa == nil {
		return "", 0, errors.New("googlechat: no service account configured")
	}
	key, err := jwtauth.ParseRSAPrivateKey(b.sa.PrivateKey)
	if err != nil {
		return "", 0, err
	}
	now := time.Now()
	if b.cfg.Now != nil {
		now = b.cfg.Now()
	}
	assertion, err := jwtauth.SignRS256(map[string]any{
		"iss":   b.sa.ClientEmail,
		"scope": ChatBotScope,
		"aud":   b.sa.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}, key, b.sa.PrivateKeyID)
	if err != nil {
		return "", 0, err
	}
	form := url.Values{"grant_type": {jwtBearerGrant}, "assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.sa.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("googlechat: token request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("googlechat: token request: HTTP %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", 0, err
	}
	return out.AccessToken, time.Duration(out.ExpiresIn) * time.Second, nil
}

// api calls the Chat REST API and returns the message name from the body.
func (b *Bot) api(ctx context.Context, method, path string, body any) (string, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.token.Token(ctx)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, method, b.cfg.APIBase+path, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		resp, err := b.client.Do(req)
		if err != nil {
			return "", fmt.Errorf("googlechat: %s: %w", method, err)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			b.token.Invalidate()
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("googlechat: %s: HTTP %d", method, resp.StatusCode)
		}
		var m struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(data, &m)
		return m.Name, nil
	}
	return "", errors.New("googlechat: unauthorized")
}

func validSpace(name string) bool {
	return strings.HasPrefix(name, "spaces/") && !strings.ContainsAny(name, "?#") && !strings.Contains(name, "..")
}

func (b *Bot) create(ctx context.Context, spaceName, thread, text string) (string, error) {
	if !validSpace(spaceName) {
		return "", fmt.Errorf("googlechat: invalid space %q", spaceName)
	}
	body := map[string]any{"text": text}
	path := "/v1/" + spaceName + "/messages"
	if thread != "" {
		body["thread"] = map[string]string{"name": thread}
		path += "?messageReplyOption=REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD"
	}
	return b.api(ctx, http.MethodPost, path, body)
}

// Notify posts an unsolicited message to a space ("spaces/AAAA...").
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	if b.sa == nil {
		return errors.New("googlechat: notify needs service_account_json")
	}
	for _, c := range chunks(text) {
		if _, err := b.create(ctx, strings.TrimSpace(target), "", c); err != nil {
			return err
		}
	}
	return nil
}

func chunks(text string) []string {
	var out []string
	for text != "" {
		head, tail := gateway.ChunkAtRune(text, maxChunk)
		out = append(out, head)
		text = tail
	}
	if len(out) == 0 {
		out = []string{"(no output)"}
	}
	return out
}

// ── reply ───────────────────────────────────────────────────────────────

// chatReply answers in the HTTP response while the request is still open
// (sync) and through the REST API afterwards.
type chatReply struct {
	bot    *Bot
	space  string
	thread string

	mu       sync.Mutex
	syncOpen bool
	started  bool // PostInitial ran (a turn is in progress)
	syncCh   chan string
}

func newChatReply(b *Bot, spaceName, thread string) *chatReply {
	return &chatReply{bot: b, space: spaceName, thread: thread, syncOpen: true, syncCh: make(chan string, 1)}
}

// waitSync blocks until the first Final arrives (returns its text) or the
// window closes (returns sync=false; a "working" note is returned instead
// when a turn is running and REST delivery is possible).
func (r *chatReply) waitSync(ctx context.Context, wait time.Duration) (string, bool) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case text := <-r.syncCh:
		return text, true
	case <-timer.C:
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case text := <-r.syncCh: // raced with the timer
		return text, true
	default:
	}
	r.syncOpen = false
	if r.started && r.bot.sa != nil {
		return "⏳ Working on it — the answer will follow.", true
	}
	if r.started {
		r.bot.Logger.Printf("googlechat: answer for %s is taking longer than %v and no service account is configured to send it later", r.space, wait)
	}
	return "", false
}

func (r *chatReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	r.mu.Lock()
	r.started = true
	r.mu.Unlock()
	// No placeholder: a quick answer goes in the HTTP response, and a
	// slow one gets a "working" note there instead.
	return "chat", nil
}

// Update is a no-op; Final carries the answer.
func (r *chatReply) Update(context.Context, string, string) error { return nil }

func (r *chatReply) Final(ctx context.Context, _ string, text string) error {
	parts := chunks(text)
	r.mu.Lock()
	if r.syncOpen {
		r.syncOpen = false
		r.syncCh <- parts[0]
		parts = parts[1:]
	}
	r.mu.Unlock()
	if len(parts) == 0 {
		return nil
	}
	if r.bot.sa == nil {
		return errors.New("googlechat: reply too slow or too long for a synchronous answer and no service account is configured")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	for _, p := range parts {
		if _, err := r.bot.create(ctx, r.space, r.thread, p); err != nil {
			r.bot.Logger.Printf("googlechat: send to %s failed: %v", r.space, err)
			return err
		}
	}
	return nil
}

func (r *chatReply) Error(ctx context.Context, handle string, err error) error {
	return r.Final(ctx, handle, "⚠️ "+err.Error())
}

func (r *chatReply) StartTyping() (stop func()) { return func() {} }
