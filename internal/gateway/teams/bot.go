// Package teams implements a Microsoft Teams gateway through the Azure Bot
// Framework REST API (no SDK).
//
// Receive: the Bot Connector POSTs activities to the messaging endpoint,
// which is the "/teams" path on the shared webhook listener (publish it as
// https://<public-host>/teams and enter that URL in the Azure Bot
// resource). Every request must carry a Bot Framework JWT: RS256, signed
// by a key from the OpenID metadata at login.botframework.com, issuer
// https://api.botframework.com, audience = the bot's app ID, not expired
// (5 min skew), the key endorsed for the activity's channelId, and the
// token's serviceUrl claim equal to the activity's serviceUrl. Anything
// else gets a bare 401 and is never dispatched.
//
// Send: replies go to the activity's serviceUrl (POST
// /v3/conversations/{id}/activities/{activityId}) with an app token from
// login.microsoftonline.com (client credentials, scope
// https://api.botframework.com/.default), cached until shortly before it
// expires. PostInitial posts the "thinking" placeholder, Update is a no-op
// (Teams throttles edits), Final edits the placeholder in place (PUT) and
// posts any overflow as new messages.
package teams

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

// Bot Framework endpoints (overridable for tests).
const (
	DefaultOpenIDMetadataURL = "https://login.botframework.com/v1/.well-known/openidconfiguration"
	DefaultIssuer            = "https://api.botframework.com"
	DefaultTokenURLFormat    = "https://login.microsoftonline.com/%s/oauth2/v2.0/token"
	DefaultTokenScope        = "https://api.botframework.com/.default"
	// DefaultServiceURL is the documented fallback for proactive messages
	// to a conversation the bot has not heard from since it started.
	DefaultServiceURL = "https://smba.trafficmanager.net/teams/"
	DefaultPath       = "/teams"
	// maxChunk keeps each message well under the Teams 80 KB guidance
	// (sizes are counted in UTF-16, so 20 000 bytes is safe for any text).
	maxChunk = 20000
)

// Config is the resolved gateway configuration.
type Config struct {
	AppID       string
	AppPassword string
	// TenantID, when set, makes the bot single-tenant: app tokens come
	// from that tenant and activities from any other tenant are ignored.
	TenantID string
	// RequireMention ignores group chat / channel messages that do not
	// @mention the bot. Personal chats always work.
	RequireMention bool
	// AllowedUsers, when non-empty, limits who may drive the agent
	// (Entra object IDs from.aadObjectId, or Teams user IDs "29:...").
	AllowedUsers map[string]bool
	Listener     *gateway.WebhookListener
	Path         string // default "/teams"
	MaxTextLen   int

	OpenIDMetadataURL string
	Issuer            string
	TokenURL          string
	HTTPClient        *http.Client
	Now               func() time.Time
}

// Bot implements gateway.Channel for Microsoft Teams.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger

	keys   *jwtauth.KeySet
	token  *jwtauth.TokenCache
	client *http.Client
	dedupe gateway.DedupeSet

	// dispatch hands an accepted message to the dispatcher (tests replace it).
	dispatch func(in gateway.Inbound, reply gateway.Reply)

	mu          sync.Mutex
	runCtx      context.Context
	serving     bool
	serviceURLs map[string]string // conversation id -> last serviceUrl
}

// NewBot validates cfg and returns a Bot. It does not listen; Run does.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.TenantID = strings.TrimSpace(cfg.TenantID)
	if cfg.AppID == "" || cfg.AppPassword == "" {
		return nil, errors.New("teams: app_id and app_password are required")
	}
	if cfg.Listener == nil {
		return nil, errors.New("teams: webhook listener is required")
	}
	if cfg.Path == "" {
		cfg.Path = DefaultPath
	}
	if cfg.OpenIDMetadataURL == "" {
		cfg.OpenIDMetadataURL = DefaultOpenIDMetadataURL
	}
	if cfg.Issuer == "" {
		cfg.Issuer = DefaultIssuer
	}
	if cfg.TokenURL == "" {
		tenant := cfg.TenantID
		if tenant == "" {
			tenant = "botframework.com"
		}
		cfg.TokenURL = fmt.Sprintf(DefaultTokenURLFormat, url.PathEscape(tenant))
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	b := &Bot{
		cfg:         cfg,
		Dispatcher:  d,
		Logger:      log.New(io.Discard, "", 0),
		client:      client,
		keys:        &jwtauth.KeySet{MetadataURL: cfg.OpenIDMetadataURL, Client: client},
		dedupe:      gateway.DedupeSet{TTL: time.Hour},
		serviceURLs: map[string]string{},
	}
	b.token = &jwtauth.TokenCache{Fetch: b.fetchToken, Now: cfg.Now}
	b.dispatch = func(in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("teams: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(b.ctx(), in, reply)
	}
	return b, nil
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "teams" }

// Healthy reports whether the messaging endpoint is registered.
func (b *Bot) Healthy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.serving
}

func (b *Bot) ctx() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runCtx == nil {
		return context.Background()
	}
	return b.runCtx
}

// Run registers the messaging endpoint and blocks until ctx is cancelled.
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
	b.Logger.Printf("teams: messaging endpoint %s on %s", b.cfg.Path, b.cfg.Listener.Addr)
	return b.cfg.Listener.Serve(ctx, b.cfg.Path, http.HandlerFunc(b.ServeHTTP))
}

// ── inbound ─────────────────────────────────────────────────────────────

type account struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	AADObjectID string `json:"aadObjectId,omitempty"`
}

type conversation struct {
	ID               string `json:"id"`
	ConversationType string `json:"conversationType,omitempty"`
	IsGroup          bool   `json:"isGroup,omitempty"`
	TenantID         string `json:"tenantId,omitempty"`
}

type entity struct {
	Type      string   `json:"type"`
	Mentioned *account `json:"mentioned,omitempty"`
	Text      string   `json:"text,omitempty"`
}

type activity struct {
	Type         string       `json:"type"`
	ID           string       `json:"id,omitempty"`
	ServiceURL   string       `json:"serviceUrl,omitempty"`
	ChannelID    string       `json:"channelId,omitempty"`
	From         account      `json:"from"`
	Recipient    account      `json:"recipient"`
	Conversation conversation `json:"conversation"`
	Text         string       `json:"text,omitempty"`
	TextFormat   string       `json:"textFormat,omitempty"`
	ReplyToID    string       `json:"replyToId,omitempty"`
	Entities     []entity     `json:"entities,omitempty"`
	ChannelData  struct {
		Tenant struct {
			ID string `json:"id"`
		} `json:"tenant"`
	} `json:"channelData"`
}

// ServeHTTP is the messaging endpoint. It verifies the bearer token
// before parsing anything it acts on and answers 200 at once; the turn
// runs in the background.
func (b *Bot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ok := gateway.ReadWebhookBody(w, r)
	if !ok {
		return
	}
	var act activity
	if err := json.Unmarshal(body, &act); err != nil {
		// Still require auth so unauthenticated callers learn nothing.
		if _, err := b.verify(r.Context(), r, "", ""); err != nil {
			gateway.WebhookUnauthorized(w)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if _, err := b.verify(r.Context(), r, act.ChannelID, act.ServiceURL); err != nil {
		b.Logger.Printf("teams: rejected request: %v", err)
		gateway.WebhookUnauthorized(w)
		return
	}
	w.WriteHeader(http.StatusOK)
	b.handleActivity(&act)
}

// verify checks the Bot Framework JWT. channelID and serviceURL come from
// the activity and must match the key endorsement and serviceUrl claim.
func (b *Bot) verify(ctx context.Context, r *http.Request, channelID, serviceURL string) (jwtauth.Claims, error) {
	tok := jwtauth.BearerToken(r)
	if tok == "" {
		return nil, errors.New("missing bearer token")
	}
	claims, err := jwtauth.Verify(ctx, tok, b.keys, jwtauth.Options{
		Issuers:   []string{b.cfg.Issuer},
		Audiences: []string{b.cfg.AppID},
		Now:       b.cfg.Now,
		CheckKey: func(k jwtauth.Key) error {
			if channelID == "" {
				return errors.New("activity has no channelId")
			}
			for _, e := range k.Endorsements {
				if e == channelID {
					return nil
				}
			}
			return fmt.Errorf("signing key not endorsed for channel %q", channelID)
		},
	})
	if err != nil {
		return nil, err
	}
	claim := claims.String("serviceurl")
	if claim == "" {
		claim = claims.String("serviceUrl")
	}
	if claim == "" {
		return nil, errors.New("token has no serviceUrl claim")
	}
	if !sameServiceURL(claim, serviceURL) {
		return nil, errors.New("serviceUrl claim does not match the activity")
	}
	return claims, nil
}

func sameServiceURL(a, b string) bool {
	return strings.TrimRight(strings.ToLower(a), "/") == strings.TrimRight(strings.ToLower(b), "/") && a != ""
}

func (b *Bot) handleActivity(act *activity) {
	defer func() {
		if r := recover(); r != nil {
			b.Logger.Printf("teams: panic handling activity: %v", r)
		}
	}()
	if act.Type != "message" {
		return
	}
	convID := act.Conversation.ID
	if convID == "" || act.ServiceURL == "" {
		return
	}
	if b.dedupe.Seen(convID + "|" + act.ID) {
		return
	}
	tenant := act.ChannelData.Tenant.ID
	if tenant == "" {
		tenant = act.Conversation.TenantID
	}
	if b.cfg.TenantID != "" && !strings.EqualFold(tenant, b.cfg.TenantID) {
		b.Logger.Printf("teams: ignored message from tenant %q", tenant)
		return
	}
	if act.From.ID == act.Recipient.ID {
		return
	}
	b.mu.Lock()
	b.serviceURLs[convID] = act.ServiceURL
	b.mu.Unlock()

	if len(b.cfg.AllowedUsers) > 0 && !b.cfg.AllowedUsers[act.From.AADObjectID] && !b.cfg.AllowedUsers[act.From.ID] {
		b.Logger.Printf("teams: ignored message from unlisted user %s", act.From.ID)
		return
	}
	isDirect := act.Conversation.ConversationType == "personal" ||
		(act.Conversation.ConversationType == "" && !act.Conversation.IsGroup)
	mentioned := false
	text := act.Text
	for _, e := range act.Entities {
		if !strings.EqualFold(e.Type, "mention") || e.Mentioned == nil || e.Mentioned.ID != act.Recipient.ID {
			continue
		}
		mentioned = true
		if e.Text != "" {
			text = strings.ReplaceAll(text, e.Text, "")
		}
	}
	if !isDirect && b.cfg.RequireMention && !mentioned {
		return
	}
	text = strings.TrimSpace(text)
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	if text == "" {
		return
	}
	from := act.From.AADObjectID
	if from == "" {
		from = act.From.ID
	}
	in := gateway.Inbound{
		Channel:  "teams",
		ChatKey:  "teams:" + convID,
		From:     from,
		Text:     text,
		IsDirect: isDirect,
	}
	reply := &teamsReply{
		bot:        b,
		serviceURL: act.ServiceURL,
		convID:     convID,
		replyTo:    act.ID,
		botAcct:    act.Recipient,
		userAcct:   act.From,
	}
	b.dispatch(in, reply)
}

// ── outbound ────────────────────────────────────────────────────────────

func (b *Bot) fetchToken(ctx context.Context) (string, time.Duration, error) {
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {b.cfg.AppID},
		"client_secret": {b.cfg.AppPassword},
		"scope":         {DefaultTokenScope},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("teams: token request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("teams: token request: HTTP %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", 0, fmt.Errorf("teams: token response: %w", err)
	}
	return out.AccessToken, time.Duration(out.ExpiresIn) * time.Second, nil
}

// call sends one connector request and returns the activity id from the
// ResourceResponse (if any). A 401 drops the cached token and retries once.
func (b *Bot) call(ctx context.Context, method, serviceURL, path string, body any) (string, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(serviceURL, "/")
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.token.Token(ctx)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := b.client.Do(req)
		if err != nil {
			return "", fmt.Errorf("teams: %s: %w", method, err)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			b.token.Invalidate()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return "", fmt.Errorf("teams: %s %s: HTTP %d", method, path, resp.StatusCode)
		}
		var rr struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(data, &rr)
		return rr.ID, nil
	}
	return "", errors.New("teams: unauthorized")
}

func convPath(convID string, rest ...string) string {
	p := "/v3/conversations/" + url.PathEscape(convID) + "/activities"
	for _, r := range rest {
		p += "/" + url.PathEscape(r)
	}
	return p
}

// Notify posts an unsolicited message to a conversation ID (proactive
// message). The serviceUrl is the last one seen for that conversation,
// or the documented global default.
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("teams: notify: conversation id required")
	}
	b.mu.Lock()
	svc := b.serviceURLs[target]
	b.mu.Unlock()
	if svc == "" {
		svc = DefaultServiceURL
	}
	for _, chunk := range chunks(text) {
		if _, err := b.call(ctx, http.MethodPost, svc, convPath(target), map[string]any{
			"type": "message", "text": chunk, "textFormat": "markdown",
		}); err != nil {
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

// teamsReply maps gateway.Reply onto the Bot Connector conversation API.
type teamsReply struct {
	bot        *Bot
	serviceURL string
	convID     string
	replyTo    string
	botAcct    account
	userAcct   account

	mu       sync.Mutex
	lastText string
}

func (r *teamsReply) activity(text string) map[string]any {
	return map[string]any{
		"type":         "message",
		"text":         text,
		"textFormat":   "markdown",
		"from":         r.botAcct,
		"recipient":    r.userAcct,
		"conversation": map[string]string{"id": r.convID},
		"replyToId":    r.replyTo,
	}
}

func (r *teamsReply) post(ctx context.Context, text string) (string, error) {
	return r.bot.call(ctx, http.MethodPost, r.serviceURL, convPath(r.convID, r.replyTo), r.activity(text))
}

func (r *teamsReply) PostInitial(ctx context.Context, _ gateway.Inbound, text string) (string, error) {
	head, _ := gateway.ChunkAtRune(text, maxChunk)
	id, err := r.post(ctx, head)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.lastText = head
	r.mu.Unlock()
	return id, nil
}

// Update is a no-op: Teams throttles edits, and Final carries the answer.
func (r *teamsReply) Update(context.Context, string, string) error { return nil }

func (r *teamsReply) Final(ctx context.Context, handle, text string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	parts := chunks(text)
	r.mu.Lock()
	unchanged := r.lastText == parts[0]
	r.mu.Unlock()
	first := true
	for _, p := range parts {
		if first && handle != "" {
			first = false
			if unchanged {
				continue
			}
			upd := r.activity(p)
			upd["id"] = handle
			if _, err := r.bot.call(ctx, http.MethodPut, r.serviceURL, convPath(r.convID, handle), upd); err == nil {
				continue
			} else {
				r.bot.Logger.Printf("teams: edit failed (%v); posting a new message", err)
			}
		}
		first = false
		if _, err := r.post(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (r *teamsReply) Error(ctx context.Context, handle string, err error) error {
	return r.Final(ctx, handle, "⚠️ "+err.Error())
}

// StartTyping sends one typing activity (best effort).
func (r *teamsReply) StartTyping() (stop func()) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = r.bot.call(ctx, http.MethodPost, r.serviceURL, convPath(r.convID), map[string]any{
			"type": "typing", "from": r.botAcct, "recipient": r.userAcct,
		})
	}()
	return func() {}
}
