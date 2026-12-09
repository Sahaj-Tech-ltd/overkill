// Package feishu implements a Feishu / Lark bot gateway (no SDK).
//
// Receive: the HTTP event callback ("send events to developer server").
// The official long-connection mode is only offered through Feishu's SDKs
// and its wire protocol is not documented, so it is not used. Events are
// POSTed to the "/feishu" path on the shared webhook listener (publish it
// as https://<public-host>/feishu and set it as the Request URL).
//
// Verification: with an encrypt key configured, every event must carry
// X-Lark-Signature = hex(sha256(timestamp + nonce + encrypt_key + body))
// and an {"encrypt": ...} body (AES-256-CBC, key = SHA-256(encrypt_key),
// IV = first 16 bytes). Plaintext bodies are then refused. In every case
// the verification token inside the event (header.token for schema 2.0,
// token for 1.0 and url_verification) must match. Failures get a bare 401
// and nothing is dispatched. Valid events are acknowledged with 200 at
// once (Feishu retries after 3 s) and de-duplicated by message_id.
//
// Send: replies use POST /open-apis/im/v1/messages/{message_id}/reply with
// a tenant_access_token (app_id + app_secret, cached). Feishu text
// messages cannot be edited by this gateway, so PostInitial and Update
// are no-ops and Final sends.
package feishu

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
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

// Open platform hosts.
const (
	FeishuBase  = "https://open.feishu.cn"
	LarkBase    = "https://open.larksuite.com"
	DefaultPath = "/feishu"
	// maxChunk stays well under the 150 KB text request limit.
	maxChunk = 30000
)

// BaseURL returns the API host for domain ("feishu" or "lark").
func BaseURL(domain string) string {
	if strings.EqualFold(strings.TrimSpace(domain), "lark") {
		return LarkBase
	}
	return FeishuBase
}

// Config is the resolved gateway configuration.
type Config struct {
	AppID             string
	AppSecret         string
	VerificationToken string
	EncryptKey        string
	Domain            string // "feishu" (default) | "lark"
	// RequireMention ignores group messages that do not @mention the bot.
	RequireMention bool
	// AllowedUsers, when non-empty, limits who may drive the agent
	// (open_id "ou_..." or user_id values).
	AllowedUsers map[string]bool
	Listener     *gateway.WebhookListener
	Path         string
	MaxTextLen   int

	BaseURL    string // overrides Domain (tests)
	HTTPClient *http.Client
}

// Bot implements gateway.Channel for Feishu / Lark.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger

	client *http.Client
	token  *jwtauth.TokenCache
	dedupe gateway.DedupeSet

	dispatch func(in gateway.Inbound, reply gateway.Reply)

	mu        sync.Mutex
	runCtx    context.Context
	serving   bool
	botOpenID string
	botTried  time.Time
	// infoMu serialises bot-info lookups so concurrent messages wait for
	// one answer instead of racing past an in-flight fetch.
	infoMu sync.Mutex
}

// NewBot validates cfg and returns a Bot.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	if cfg.AppID == "" || cfg.AppSecret == "" {
		return nil, errors.New("feishu: app_id and app_secret are required")
	}
	if cfg.VerificationToken == "" {
		return nil, errors.New("feishu: verification_token is required")
	}
	if cfg.Listener == nil {
		return nil, errors.New("feishu: webhook listener is required")
	}
	if cfg.Path == "" {
		cfg.Path = DefaultPath
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = BaseURL(cfg.Domain)
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	b := &Bot{
		cfg:        cfg,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		client:     client,
		// Feishu retries for about 7 hours.
		dedupe: gateway.DedupeSet{TTL: 8 * time.Hour},
	}
	b.token = &jwtauth.TokenCache{Fetch: b.fetchToken}
	b.dispatch = func(in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("feishu: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(b.ctx(), in, reply)
	}
	return b, nil
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "feishu" }

// Healthy reports whether the callback path is registered.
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

// Run registers the callback and blocks until ctx is cancelled.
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
	if b.cfg.EncryptKey == "" {
		b.Logger.Printf("feishu: no encrypt_key; events are checked by verification token only (set an Encrypt Key for signed, encrypted events)")
	}
	return b.cfg.Listener.Serve(ctx, b.cfg.Path, http.HandlerFunc(b.ServeHTTP))
}

// ── crypto ──────────────────────────────────────────────────────────────

// Signature returns hex(sha256(timestamp + nonce + encryptKey + body)).
func Signature(timestamp, nonce, encryptKey string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(timestamp + nonce + encryptKey))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// Decrypt opens an "encrypt" field: base64(iv || AES-256-CBC(plaintext)),
// key = SHA-256(encryptKey), PKCS#7 padding.
func Decrypt(encrypted, encryptKey string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, errors.New("feishu: encrypt is not base64")
	}
	if len(raw) < 2*aes.BlockSize || len(raw)%aes.BlockSize != 0 {
		return nil, errors.New("feishu: bad ciphertext length")
	}
	key := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	iv, data := raw[:aes.BlockSize], raw[aes.BlockSize:]
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
	pad := int(out[len(out)-1])
	if pad >= 1 && pad <= aes.BlockSize && pad <= len(out) {
		ok := true
		for _, c := range out[len(out)-pad:] {
			if int(c) != pad {
				ok = false
				break
			}
		}
		if ok {
			return out[:len(out)-pad], nil
		}
	}
	// The official sample trims to the outermost JSON object instead of
	// unpadding; accept that shape too.
	start, end := bytes.IndexByte(out, '{'), bytes.LastIndexByte(out, '}')
	if start >= 0 && end > start {
		return out[start : end+1], nil
	}
	return nil, errors.New("feishu: decryption failed")
}

// Encrypt is the inverse of Decrypt (tests use it to build fake events).
func Encrypt(plain []byte, encryptKey string, iv []byte) string {
	key := sha256.Sum256([]byte(encryptKey))
	block, _ := aes.NewCipher(key[:])
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	data := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	return base64.StdEncoding.EncodeToString(append(append([]byte(nil), iv...), out...))
}

func equalToken(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ── inbound ─────────────────────────────────────────────────────────────

type envelope struct {
	Encrypt string `json:"encrypt"`
	// url_verification and schema 1.0
	Type      string `json:"type"`
	Token     string `json:"token"`
	Challenge string `json:"challenge"`
	// schema 2.0
	Schema string `json:"schema"`
	Header struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		Token     string `json:"token"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event json.RawMessage `json:"event"`
}

type receiveEvent struct {
	Sender struct {
		SenderID struct {
			OpenID string `json:"open_id"`
			UserID string `json:"user_id"`
		} `json:"sender_id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Message struct {
		MessageID   string `json:"message_id"`
		ChatID      string `json:"chat_id"`
		ChatType    string `json:"chat_type"`
		MessageType string `json:"message_type"`
		Content     string `json:"content"`
		Mentions    []struct {
			Key string `json:"key"`
			ID  struct {
				OpenID string `json:"open_id"`
			} `json:"id"`
			Name string `json:"name"`
		} `json:"mentions"`
	} `json:"message"`
}

// ServeHTTP is the event callback.
func (b *Bot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ok := gateway.ReadWebhookBody(w, r)
	if !ok {
		return
	}
	var outer envelope
	if err := json.Unmarshal(body, &outer); err != nil {
		gateway.WebhookUnauthorized(w)
		return
	}
	plain := body
	if b.cfg.EncryptKey != "" {
		if outer.Encrypt == "" {
			b.Logger.Printf("feishu: rejected a plaintext event (encrypt_key is set)")
			gateway.WebhookUnauthorized(w)
			return
		}
		dec, err := Decrypt(outer.Encrypt, b.cfg.EncryptKey)
		if err != nil {
			b.Logger.Printf("feishu: rejected event: %v", err)
			gateway.WebhookUnauthorized(w)
			return
		}
		plain = dec
	} else if outer.Encrypt != "" {
		b.Logger.Printf("feishu: received an encrypted event but encrypt_key is not configured")
		gateway.WebhookUnauthorized(w)
		return
	}
	var ev envelope
	if err := json.Unmarshal(plain, &ev); err != nil {
		gateway.WebhookUnauthorized(w)
		return
	}
	if ev.Type == "url_verification" {
		// URL verification carries no signature; the token (inside the
		// encrypted body when an encrypt key is set) authenticates it.
		if !equalToken(ev.Token, b.cfg.VerificationToken) {
			b.Logger.Printf("feishu: rejected url_verification with a wrong token")
			gateway.WebhookUnauthorized(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"challenge": ev.Challenge})
		return
	}
	if b.cfg.EncryptKey != "" {
		sig := Signature(r.Header.Get("X-Lark-Request-Timestamp"), r.Header.Get("X-Lark-Request-Nonce"), b.cfg.EncryptKey, body)
		if !equalToken(strings.ToLower(r.Header.Get("X-Lark-Signature")), sig) {
			b.Logger.Printf("feishu: rejected event with a bad signature")
			gateway.WebhookUnauthorized(w)
			return
		}
	}
	tok := ev.Header.Token
	if ev.Schema == "" {
		tok = ev.Token
	}
	if !equalToken(tok, b.cfg.VerificationToken) {
		b.Logger.Printf("feishu: rejected event with a wrong verification token")
		gateway.WebhookUnauthorized(w)
		return
	}
	w.WriteHeader(http.StatusOK)
	if ev.Header.EventType == "im.message.receive_v1" && len(ev.Event) > 0 {
		var re receiveEvent
		if err := json.Unmarshal(ev.Event, &re); err == nil {
			go b.handleMessage(&re)
		}
	}
}

func (b *Bot) handleMessage(re *receiveEvent) {
	defer func() {
		if r := recover(); r != nil {
			b.Logger.Printf("feishu: panic handling message: %v", r)
		}
	}()
	m := re.Message
	if m.MessageID == "" || m.ChatID == "" || b.dedupe.Seen(m.MessageID) {
		return
	}
	if re.Sender.SenderType != "" && re.Sender.SenderType != "user" {
		return
	}
	openID := re.Sender.SenderID.OpenID
	if len(b.cfg.AllowedUsers) > 0 && !b.cfg.AllowedUsers[openID] &&
		(re.Sender.SenderID.UserID == "" || !b.cfg.AllowedUsers[re.Sender.SenderID.UserID]) {
		b.Logger.Printf("feishu: ignored message from unlisted user %s", openID)
		return
	}
	if m.MessageType != "text" {
		return
	}
	var content struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(m.Content), &content); err != nil {
		return
	}
	isDirect := m.ChatType == "p2p"
	botID := ""
	if len(m.Mentions) > 0 {
		botID = b.selfOpenID()
	}
	text := content.Text
	mentioned := false
	for _, mn := range m.Mentions {
		self := botID != "" && mn.ID.OpenID == botID
		if botID == "" && !isDirect {
			// Bot identity unknown: a group message only reaches a bot
			// without the "read all group messages" scope when it is
			// mentioned, so treat any mention as addressing us.
			self = true
		}
		if self {
			mentioned = true
			text = strings.ReplaceAll(text, mn.Key, "")
		} else if mn.Key != "" {
			text = strings.ReplaceAll(text, mn.Key, "@"+mn.Name)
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
	b.dispatch(gateway.Inbound{
		Channel:  "feishu",
		ChatKey:  "feishu:" + m.ChatID,
		From:     openID,
		Text:     text,
		IsDirect: isDirect,
	}, &feishuReply{bot: b, chatID: m.ChatID, messageID: m.MessageID})
}

// selfOpenID returns the bot's open_id (GET /open-apis/bot/v3/info),
// cached; failures are retried at most once a minute.
func (b *Bot) selfOpenID() string {
	b.infoMu.Lock()
	defer b.infoMu.Unlock()
	b.mu.Lock()
	if b.botOpenID != "" || time.Since(b.botTried) < time.Minute {
		id := b.botOpenID
		b.mu.Unlock()
		return id
	}
	b.botTried = time.Now()
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(b.ctx(), 10*time.Second)
	defer cancel()
	var out struct {
		Code int `json:"code"`
		Bot  struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	if err := b.api(ctx, http.MethodGet, "/open-apis/bot/v3/info", nil, &out); err != nil || out.Code != 0 || out.Bot.OpenID == "" {
		b.Logger.Printf("feishu: bot info unavailable (%v); treating any group mention as a mention of the bot", err)
		return ""
	}
	b.mu.Lock()
	b.botOpenID = out.Bot.OpenID
	b.mu.Unlock()
	return out.Bot.OpenID
}

// ── outbound ────────────────────────────────────────────────────────────

func (b *Bot) fetchToken(ctx context.Context) (string, time.Duration, error) {
	payload, _ := json.Marshal(map[string]string{"app_id": b.cfg.AppID, "app_secret": b.cfg.AppSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.BaseURL+"/open-apis/auth/v3/tenant_access_token/internal", bytes.NewReader(payload))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := b.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("feishu: token request: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", 0, fmt.Errorf("feishu: token response: HTTP %d", resp.StatusCode)
	}
	if out.Code != 0 {
		return "", 0, fmt.Errorf("feishu: token request: code %d %s", out.Code, out.Msg)
	}
	return out.TenantAccessToken, time.Duration(out.Expire) * time.Second, nil
}

// api calls an Open API endpoint with the tenant token and decodes into out.
func (b *Bot) api(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.token.Token(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, b.cfg.BaseURL+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
		resp, err := b.client.Do(req)
		if err != nil {
			return fmt.Errorf("feishu: %s: %w", path, err)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var code struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(data, &code)
		// 99991663/99991668 are invalid/expired token codes.
		if attempt == 0 && (resp.StatusCode == http.StatusUnauthorized || code.Code == 99991663 || code.Code == 99991668) {
			b.token.Invalidate()
			continue
		}
		if resp.StatusCode != http.StatusOK || code.Code != 0 {
			return fmt.Errorf("feishu: %s: HTTP %d code %d %s", path, resp.StatusCode, code.Code, code.Msg)
		}
		if out != nil {
			return json.Unmarshal(data, out)
		}
		return nil
	}
	return errors.New("feishu: unauthorized")
}

func textContent(text string) string {
	c, _ := json.Marshal(map[string]string{"text": text})
	return string(c)
}

func (b *Bot) sendToChat(ctx context.Context, chatID, text string) error {
	return b.api(ctx, http.MethodPost, "/open-apis/im/v1/messages?receive_id_type=chat_id", map[string]string{
		"receive_id": chatID, "msg_type": "text", "content": textContent(text),
	}, nil)
}

// Notify sends an unsolicited message to a chat_id ("oc_...").
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("feishu: notify: chat_id required")
	}
	for _, c := range chunks(text) {
		if err := b.sendToChat(ctx, target, c); err != nil {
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

type feishuReply struct {
	bot       *Bot
	chatID    string
	messageID string
}

func (r *feishuReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "feishu", nil
}

func (r *feishuReply) Update(context.Context, string, string) error { return nil }

func (r *feishuReply) Final(ctx context.Context, _ string, text string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	for _, c := range chunks(text) {
		err := r.bot.api(ctx, http.MethodPost, "/open-apis/im/v1/messages/"+url.PathEscape(r.messageID)+"/reply",
			map[string]string{"msg_type": "text", "content": textContent(c)}, nil)
		if err != nil {
			r.bot.Logger.Printf("feishu: reply failed (%v); sending to the chat", err)
			if err := r.bot.sendToChat(ctx, r.chatID, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *feishuReply) Error(ctx context.Context, handle string, err error) error {
	return r.Final(ctx, handle, "⚠️ "+err.Error())
}

func (r *feishuReply) StartTyping() (stop func()) { return func() {} }
