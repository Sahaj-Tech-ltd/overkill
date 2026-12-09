// Package line implements a LINE Messaging API gateway (no SDK).
//
// Receive: LINE POSTs webhook events to the "/line" path on the shared
// webhook listener (publish it as https://<public-host>/line and set it as
// the channel's Webhook URL). The X-Line-Signature header must equal the
// base64 HMAC-SHA256 of the raw body keyed with the channel secret,
// compared in constant time; otherwise the request gets a bare 401 and no
// event is dispatched. Valid requests are answered 200 at once (LINE
// times out after 2 s) and handled in the background, de-duplicated by
// webhookEventId.
//
// Send: the first reply uses the event's reply token (single use, valid
// about one minute); later or slower replies fall back to the push API.
// LINE cannot edit messages, so PostInitial and Update are no-ops; one-on-
// one chats show the loading animation while the agent works. Text is
// split at 5000 UTF-16 code units, up to 5 messages per request.
package line

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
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
	"unicode/utf16"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

// LINE endpoints (overridable for tests).
const (
	DefaultAPIBase  = "https://api.line.me"
	DefaultDataBase = "https://api-data.line.me"
	DefaultPath     = "/line"
	// maxTextUnits is the text message limit (UTF-16 code units).
	maxTextUnits = 5000
	maxPerCall   = 5
	// replyTokenTTL is how long we trust a reply token (documented: use
	// within one minute).
	replyTokenTTL = 50 * time.Second
	maxImageBytes = 10 << 20
)

// Config is the resolved gateway configuration.
type Config struct {
	ChannelSecret      string
	ChannelAccessToken string
	// RequireMention ignores group/room messages that do not @mention the
	// bot. One-on-one chats always work.
	RequireMention bool
	// AllowedUsers, when non-empty, limits who may drive the agent (LINE
	// user IDs "U...").
	AllowedUsers  map[string]bool
	Listener      *gateway.WebhookListener
	Path          string
	MaxTextLen    int
	MaxImageBytes int

	APIBase    string
	DataBase   string
	HTTPClient *http.Client
}

// Bot implements gateway.Channel for LINE.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger

	client *http.Client
	dedupe gateway.DedupeSet

	dispatch func(in gateway.Inbound, reply gateway.Reply)

	mu      sync.Mutex
	runCtx  context.Context
	serving bool
}

// NewBot validates cfg and returns a Bot.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	if cfg.ChannelSecret == "" || cfg.ChannelAccessToken == "" {
		return nil, errors.New("line: channel_secret and channel_access_token are required")
	}
	if cfg.Listener == nil {
		return nil, errors.New("line: webhook listener is required")
	}
	if cfg.Path == "" {
		cfg.Path = DefaultPath
	}
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}
	if cfg.DataBase == "" {
		cfg.DataBase = DefaultDataBase
	}
	cfg.APIBase = strings.TrimRight(cfg.APIBase, "/")
	cfg.DataBase = strings.TrimRight(cfg.DataBase, "/")
	if cfg.MaxImageBytes <= 0 || cfg.MaxImageBytes > maxImageBytes {
		cfg.MaxImageBytes = maxImageBytes
	}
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
	b.dispatch = func(in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("line: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(b.ctx(), in, reply)
	}
	return b, nil
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "line" }

// Healthy reports whether the webhook path is registered.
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

// Run registers the webhook and blocks until ctx is cancelled.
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
	return b.cfg.Listener.Serve(ctx, b.cfg.Path, http.HandlerFunc(b.ServeHTTP))
}

// ValidSignature reports whether sig is the base64 HMAC-SHA256 of body
// keyed with secret.
func ValidSignature(secret string, body []byte, sig string) bool {
	got, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(sig))
	if err != nil || len(got) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

type source struct {
	Type    string `json:"type"`
	UserID  string `json:"userId"`
	GroupID string `json:"groupId"`
	RoomID  string `json:"roomId"`
}

type event struct {
	Type            string  `json:"type"`
	Mode            string  `json:"mode"`
	ReplyToken      string  `json:"replyToken"`
	WebhookEventID  string  `json:"webhookEventId"`
	Timestamp       int64   `json:"timestamp"`
	Source          *source `json:"source"`
	DeliveryContext struct {
		IsRedelivery bool `json:"isRedelivery"`
	} `json:"deliveryContext"`
	Message *struct {
		ID              string `json:"id"`
		Type            string `json:"type"`
		Text            string `json:"text"`
		ContentProvider *struct {
			Type string `json:"type"`
		} `json:"contentProvider"`
		Mention *struct {
			Mentionees []struct {
				Index  int    `json:"index"`
				Length int    `json:"length"`
				Type   string `json:"type"`
				UserID string `json:"userId"`
				IsSelf bool   `json:"isSelf"`
			} `json:"mentionees"`
		} `json:"mention"`
	} `json:"message"`
}

// ServeHTTP is the webhook endpoint.
func (b *Bot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ok := gateway.ReadWebhookBody(w, r)
	if !ok {
		return
	}
	if !ValidSignature(b.cfg.ChannelSecret, body, r.Header.Get("X-Line-Signature")) {
		b.Logger.Printf("line: rejected request with a missing or bad signature")
		gateway.WebhookUnauthorized(w)
		return
	}
	var payload struct {
		Destination string  `json:"destination"`
		Events      []event `json:"events"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusOK)
	received := time.Now()
	for i := range payload.Events {
		ev := payload.Events[i]
		go b.handleEvent(&ev, received)
	}
}

func chatID(s *source) string {
	switch s.Type {
	case "group":
		return s.GroupID
	case "room":
		return s.RoomID
	}
	return s.UserID
}

func (b *Bot) handleEvent(ev *event, received time.Time) {
	defer func() {
		if r := recover(); r != nil {
			b.Logger.Printf("line: panic handling event: %v", r)
		}
	}()
	if ev.Type != "message" || ev.Message == nil || ev.Source == nil || ev.Mode == "standby" {
		return
	}
	if b.dedupe.Seen(ev.WebhookEventID) {
		return
	}
	chat := chatID(ev.Source)
	if chat == "" {
		return
	}
	user := ev.Source.UserID
	if len(b.cfg.AllowedUsers) > 0 && !b.cfg.AllowedUsers[user] {
		b.Logger.Printf("line: ignored message from unlisted user %q", user)
		return
	}
	isDirect := ev.Source.Type == "user"
	var text string
	var images []gateway.InboundImage
	switch ev.Message.Type {
	case "text":
		mentioned := false
		var cuts [][2]int
		if ev.Message.Mention != nil {
			for _, m := range ev.Message.Mention.Mentionees {
				if m.Type == "user" && m.IsSelf {
					mentioned = true
					cuts = append(cuts, [2]int{m.Index, m.Length})
				}
			}
		}
		if !isDirect && b.cfg.RequireMention && !mentioned {
			return
		}
		text = strings.TrimSpace(removeUTF16Ranges(ev.Message.Text, cuts))
	case "image":
		// An image cannot carry a mention, so in groups it is only
		// accepted when mentions are not required.
		if !isDirect && b.cfg.RequireMention {
			return
		}
		if ev.Message.ContentProvider != nil && ev.Message.ContentProvider.Type != "line" {
			return
		}
		ctx, cancel := context.WithTimeout(b.ctx(), 30*time.Second)
		img, err := b.fetchContent(ctx, ev.Message.ID)
		cancel()
		if err != nil {
			b.Logger.Printf("line: image %s: %v", ev.Message.ID, err)
			return
		}
		images = append(images, img)
	default:
		return
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	if text == "" && len(images) == 0 {
		return
	}
	from := user
	if from == "" {
		from = chat
	}
	reply := &lineReply{bot: b, to: chat, token: ev.ReplyToken, received: received, direct: isDirect}
	if isDirect {
		go b.startLoading(chat)
	}
	b.dispatch(gateway.Inbound{
		Channel:  "line",
		ChatKey:  "line:" + chat,
		From:     from,
		Text:     text,
		Images:   images,
		IsDirect: isDirect,
	}, reply)
}

// removeUTF16Ranges deletes [index, index+length) ranges (UTF-16 code
// units, as LINE reports mention positions) from s.
func removeUTF16Ranges(s string, cuts [][2]int) string {
	if len(cuts) == 0 {
		return s
	}
	u := utf16.Encode([]rune(s))
	drop := make([]bool, len(u))
	for _, c := range cuts {
		for i := c[0]; i < c[0]+c[1] && i < len(u); i++ {
			if i >= 0 {
				drop[i] = true
			}
		}
	}
	out := make([]uint16, 0, len(u))
	for i, v := range u {
		if !drop[i] {
			out = append(out, v)
		}
	}
	return string(utf16.Decode(out))
}

// ── outbound ────────────────────────────────────────────────────────────

func (b *Bot) do(ctx context.Context, method, url string, body any) (*http.Response, error) {
	var rdr io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+b.cfg.ChannelAccessToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return b.client.Do(req)
}

func (b *Bot) postJSON(ctx context.Context, path string, body any) error {
	resp, err := b.do(ctx, http.MethodPost, b.cfg.APIBase+path, body)
	if err != nil {
		return fmt.Errorf("line: %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&e)
		return fmt.Errorf("line: %s: HTTP %d %s", path, resp.StatusCode, e.Message)
	}
	return nil
}

func (b *Bot) fetchContent(ctx context.Context, messageID string) (gateway.InboundImage, error) {
	resp, err := b.do(ctx, http.MethodGet, b.cfg.DataBase+"/v2/bot/message/"+url.PathEscape(messageID)+"/content", nil)
	if err != nil {
		return gateway.InboundImage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return gateway.InboundImage{}, fmt.Errorf("get content: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(b.cfg.MaxImageBytes)+1))
	if err != nil {
		return gateway.InboundImage{}, err
	}
	if len(data) > b.cfg.MaxImageBytes {
		return gateway.InboundImage{}, fmt.Errorf("image larger than %d bytes", b.cfg.MaxImageBytes)
	}
	return gateway.InboundImage{Bytes: data, Mime: resp.Header.Get("Content-Type")}, nil
}

func (b *Bot) startLoading(userID string) {
	ctx, cancel := context.WithTimeout(b.ctx(), 10*time.Second)
	defer cancel()
	_ = b.postJSON(ctx, "/v2/bot/chat/loading/start", map[string]any{"chatId": userID, "loadingSeconds": 60})
}

func textMessages(text string) []map[string]string {
	var out []map[string]string
	for _, p := range splitUTF16(text, maxTextUnits) {
		out = append(out, map[string]string{"type": "text", "text": p})
	}
	if len(out) == 0 {
		out = append(out, map[string]string{"type": "text", "text": "(no output)"})
	}
	return out
}

// splitUTF16 splits s into pieces of at most max UTF-16 code units,
// preferring newline boundaries and never splitting a surrogate pair.
func splitUTF16(s string, max int) []string {
	var out []string
	for s != "" {
		units, cut := 0, len(s)
		lastNL := -1
		for i, r := range s {
			n := 1
			if r >= 0x10000 {
				n = 2
			}
			if units+n > max {
				cut = i
				break
			}
			units += n
			if r == '\n' {
				lastNL = i
			}
		}
		if cut < len(s) && lastNL > 0 && cut-lastNL < 1000 {
			cut = lastNL + 1
		}
		if cut == 0 {
			cut = len(s)
		}
		if piece := strings.TrimRight(s[:cut], "\n"); strings.TrimSpace(piece) != "" {
			out = append(out, piece)
		}
		s = s[cut:]
	}
	return out
}

func (b *Bot) push(ctx context.Context, to string, msgs []map[string]string) error {
	for len(msgs) > 0 {
		n := len(msgs)
		if n > maxPerCall {
			n = maxPerCall
		}
		if err := b.postJSON(ctx, "/v2/bot/message/push", map[string]any{"to": to, "messages": msgs[:n]}); err != nil {
			return err
		}
		msgs = msgs[n:]
	}
	return nil
}

// Notify pushes an unsolicited message to a user, group or room ID.
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("line: notify: target id required")
	}
	return b.push(ctx, target, textMessages(text))
}

// lineReply sends with the reply token while it is fresh, then pushes.
type lineReply struct {
	bot      *Bot
	to       string
	token    string
	received time.Time
	direct   bool

	mu   sync.Mutex
	used bool
}

// PostInitial is a no-op: LINE cannot edit messages, and the reply token
// is saved for the answer.
func (r *lineReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "line", nil
}

func (r *lineReply) Update(context.Context, string, string) error { return nil }

func (r *lineReply) Final(ctx context.Context, _ string, text string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	msgs := textMessages(text)
	r.mu.Lock()
	useToken := !r.used && r.token != "" && time.Since(r.received) < replyTokenTTL
	r.used = true
	r.mu.Unlock()
	if useToken {
		n := len(msgs)
		if n > maxPerCall {
			n = maxPerCall
		}
		err := r.bot.postJSON(ctx, "/v2/bot/message/reply", map[string]any{"replyToken": r.token, "messages": msgs[:n]})
		if err == nil {
			msgs = msgs[n:]
		} else {
			r.bot.Logger.Printf("line: reply token failed (%v); pushing instead", err)
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return r.bot.push(ctx, r.to, msgs)
}

func (r *lineReply) Error(ctx context.Context, handle string, err error) error {
	return r.Final(ctx, handle, "⚠️ "+err.Error())
}

func (r *lineReply) StartTyping() (stop func()) {
	if r.direct {
		go r.bot.startLoading(r.to)
	}
	return func() {}
}
