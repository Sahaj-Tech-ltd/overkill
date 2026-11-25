// Package imessage implements an iMessage gateway through a BlueBubbles
// server (https://bluebubbles.app) running on a Mac signed in to Messages.
//
// Receive: the bot polls POST /api/v1/message/query every PollInterval
// for messages newer than the last one it handled (the state file keeps
// that position, so restarts neither replay nor skip). On the first run it
// starts from "now"; an old backlog is never fed to the agent. Messages
// sent by the Mac itself (isFromMe), tapbacks and empty messages are
// skipped.
//
// Security: AllowedHandles is required. Only messages whose sender handle
// (phone number or Apple ID) is on the list reach the agent; nobody else
// is ever answered. The BlueBubbles password travels as the "password"
// query parameter, so a remote server must be reached over https, and the
// password is scrubbed from every error message.
//
// Send: iMessage edits are not used, so PostInitial and Update are no-ops
// and Final sends one text through POST /api/v1/message/text to the
// conversation the message came from.
package imessage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

const (
	queryLimit   = 100
	lookback     = 2 * time.Minute  // late-indexed messages still count
	seenWindow   = 15 * time.Minute // guids remembered this long
	maxSendBytes = 4000
	maxSendParts = 4
	maxBodyBytes = 8 << 20
)

// Config is the resolved gateway configuration.
type Config struct {
	ServerURL      string
	Password       string
	PollInterval   time.Duration // <= 0 means 5s
	AllowedHandles []string      // required
	StatePath      string        // required
	MaxTextLen     int
	HTTPClient     *http.Client // nil = 30s timeout client
}

// Bot implements gateway.Channel for iMessage via BlueBubbles.
type Bot struct {
	cfg        Config
	base       *url.URL
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger
	allowed    map[string]bool
	client     *http.Client

	dispatch func(ctx context.Context, in gateway.Inbound, reply gateway.Reply)

	mu      sync.Mutex
	healthy bool
	st      state
	loaded  bool
}

type state struct {
	LastMS int64            `json:"last_ms"`
	Seen   map[string]int64 `json:"seen"`
}

// NewBot validates cfg and returns a Bot. It does not contact the server.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.ServerURL = strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second
	}
	u, err := url.Parse(cfg.ServerURL)
	switch {
	case cfg.ServerURL == "" || err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
		return nil, fmt.Errorf("imessage: server_url must be an http(s) URL")
	case u.Scheme == "http" && !isLoopback(u.Hostname()):
		return nil, fmt.Errorf("imessage: refusing plain http to %q (the password would be sent in clear text); use https", u.Hostname())
	case cfg.Password == "":
		return nil, errors.New("imessage: password is required")
	case cfg.StatePath == "":
		return nil, errors.New("imessage: state path is required")
	}
	b := &Bot{
		cfg:        cfg,
		base:       u,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		allowed:    map[string]bool{},
		client:     cfg.HTTPClient,
	}
	if b.client == nil {
		b.client = &http.Client{Timeout: 30 * time.Second}
	}
	for _, h := range cfg.AllowedHandles {
		if n := NormalizeHandle(h); n != "" {
			b.allowed[n] = true
		}
	}
	if len(b.allowed) == 0 {
		return nil, errors.New("imessage: allowed_handles is empty; refusing to start (list the phone numbers or Apple IDs allowed to drive the agent)")
	}
	b.dispatch = func(ctx context.Context, in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("imessage: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(ctx, in, reply)
	}
	return b, nil
}

func isLoopback(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// NormalizeHandle lower-cases emails and reduces phone numbers to "+" and
// digits ("+1 (555) 010-2000" -> "+15550102000").
func NormalizeHandle(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if strings.Contains(h, "@") {
		return strings.ToLower(h)
	}
	var b strings.Builder
	for i, r := range h {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "imessage" }

// Healthy reports whether the last poll succeeded.
func (b *Bot) Healthy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.healthy
}

// Notify sends an unsolicited message to a handle (phone or Apple ID).
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	h := NormalizeHandle(target)
	if h == "" || strings.ContainsAny(h, ";") {
		return fmt.Errorf("imessage: notify: invalid handle %q", target)
	}
	return b.send(ctx, "iMessage;-;"+h, text)
}

// Run polls until ctx is cancelled. Errors back off up to 5 minutes.
func (b *Bot) Run(ctx context.Context) error {
	b.loadState()
	failures := 0
	b.Logger.Printf("imessage: polling %s every %v", b.base.Host, b.cfg.PollInterval)
	for {
		err := b.poll(ctx)
		delay := b.cfg.PollInterval
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures++
			for i := 1; i < failures && delay < 5*time.Minute; i++ {
				delay *= 2
			}
			if delay > 5*time.Minute {
				delay = 5 * time.Minute
			}
			b.Logger.Printf("imessage: poll failed: %v (retrying in %v)", err, delay)
		} else {
			failures = 0
		}
		b.mu.Lock()
		b.healthy = err == nil
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

// ── state ──────────────────────────────────────────────────────────────

func (b *Bot) loadState() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.loaded {
		return
	}
	b.loaded = true
	b.st = state{Seen: map[string]int64{}}
	data, err := os.ReadFile(b.cfg.StatePath)
	if err == nil {
		var st state
		if json.Unmarshal(data, &st) == nil && st.LastMS > 0 {
			if st.Seen == nil {
				st.Seen = map[string]int64{}
			}
			b.st = st
			return
		}
	}
	// First run: only messages from now on.
	b.st.LastMS = time.Now().UnixMilli()
	b.saveLocked()
}

func (b *Bot) saveLocked() {
	data, err := json.Marshal(b.st)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(b.cfg.StatePath), 0o700); err != nil {
		b.Logger.Printf("imessage: save state: %v", err)
		return
	}
	tmp := b.cfg.StatePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		b.Logger.Printf("imessage: save state: %v", err)
		return
	}
	if err := os.Rename(tmp, b.cfg.StatePath); err != nil {
		b.Logger.Printf("imessage: save state: %v", err)
	}
}

// ── API types ──────────────────────────────────────────────────────────

type envelope struct {
	Status  int             `json:"status"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Type  string `json:"type"`
		Error string `json:"error"`
	} `json:"error"`
}

type apiMessage struct {
	GUID                  string `json:"guid"`
	Text                  string `json:"text"`
	IsFromMe              bool   `json:"isFromMe"`
	DateCreated           int64  `json:"dateCreated"`
	AssociatedMessageGUID string `json:"associatedMessageGuid"`
	Handle                *struct {
		Address string `json:"address"`
	} `json:"handle"`
	Chats []struct {
		GUID string `json:"guid"`
	} `json:"chats"`
}

// ── polling ────────────────────────────────────────────────────────────

func (b *Bot) poll(ctx context.Context) error {
	b.mu.Lock()
	last := b.st.LastMS
	b.mu.Unlock()
	// "after" is documented in seconds; asking from a little earlier and
	// filtering locally keeps this correct whatever the server's unit.
	after := (last - lookback.Milliseconds()) / 1000
	body := map[string]any{
		"limit":  queryLimit,
		"offset": 0,
		"sort":   "DESC",
		"with":   []string{"chat", "handle"},
		"after":  after,
	}
	var msgs []apiMessage
	if err := b.call(ctx, "/api/v1/message/query", body, &msgs); err != nil {
		return err
	}
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].DateCreated < msgs[j].DateCreated })

	b.mu.Lock()
	var accepted []apiMessage
	maxMS := b.st.LastMS
	for _, m := range msgs {
		if m.GUID == "" {
			continue
		}
		if _, seen := b.st.Seen[m.GUID]; seen {
			continue
		}
		if m.DateCreated < b.st.LastMS-lookback.Milliseconds() {
			continue
		}
		b.st.Seen[m.GUID] = m.DateCreated
		if m.DateCreated > maxMS {
			maxMS = m.DateCreated
		}
		accepted = append(accepted, m)
	}
	b.st.LastMS = maxMS
	for g, at := range b.st.Seen {
		if at < maxMS-seenWindow.Milliseconds() {
			delete(b.st.Seen, g)
		}
	}
	if len(accepted) > 0 {
		b.saveLocked()
	}
	b.mu.Unlock()

	for _, m := range accepted {
		b.handle(ctx, m)
	}
	return nil
}

func (b *Bot) handle(ctx context.Context, m apiMessage) {
	if m.IsFromMe || m.AssociatedMessageGUID != "" {
		return
	}
	sender := ""
	if m.Handle != nil {
		sender = NormalizeHandle(m.Handle.Address)
	}
	if sender == "" || !b.allowed[sender] {
		b.Logger.Printf("imessage: ignored message from unlisted handle %q", sender)
		return
	}
	if len(m.Chats) == 0 || m.Chats[0].GUID == "" {
		b.Logger.Printf("imessage: message %s has no chat; skipped", m.GUID)
		return
	}
	text := strings.TrimSpace(strings.ReplaceAll(m.Text, "￼", "")) // attachment placeholders
	if text == "" {
		return
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	chat := m.Chats[0].GUID
	b.dispatch(ctx, gateway.Inbound{
		Channel:  "imessage",
		ChatKey:  "imessage:" + chat,
		From:     sender,
		Text:     text,
		IsDirect: strings.Contains(chat, ";-;"),
	}, &reply{bot: b, chat: chat})
}

// ── HTTP ───────────────────────────────────────────────────────────────

// call POSTs body to path with the password and decodes data into out.
func (b *Bot) call(ctx context.Context, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	u := *b.base
	u.Path = strings.TrimRight(u.Path, "/") + path
	q := u.Query()
	q.Set("password", b.cfg.Password)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return b.scrub(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", path, b.scrub(unwrapURL(err)))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return fmt.Errorf("POST %s: read: %w", path, err)
	}
	var env envelope
	jerr := json.Unmarshal(data, &env)
	if resp.StatusCode/100 != 2 || jerr != nil || (env.Status != 0 && env.Status/100 != 2) {
		msg := env.Message
		if env.Error != nil && env.Error.Error != "" {
			msg += ": " + env.Error.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(string(data))
			if len(msg) > 200 {
				msg = msg[:200]
			}
		}
		return b.scrub(fmt.Errorf("POST %s: HTTP %d: %s", path, resp.StatusCode, msg))
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("POST %s: decode: %w", path, err)
		}
	}
	return nil
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// scrub removes the password (raw and URL-encoded) from an error.
func (b *Bot) scrub(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	for _, p := range []string{b.cfg.Password, url.QueryEscape(b.cfg.Password)} {
		if p != "" {
			s = strings.ReplaceAll(s, p, "[redacted]")
		}
	}
	return errors.New(s)
}

func (b *Bot) send(ctx context.Context, chat, text string) error {
	parts := splitText(text, maxSendBytes, maxSendParts)
	for _, p := range parts {
		var tmp [12]byte
		_, _ = rand.Read(tmp[:])
		body := map[string]any{
			"chatGuid": chat,
			"tempGuid": "overkill-" + hex.EncodeToString(tmp[:]),
			"message":  p,
			"method":   "apple-script",
		}
		if err := b.call(ctx, "/api/v1/message/text", body, nil); err != nil {
			return err
		}
	}
	return nil
}

// splitText cuts text into at most maxParts pieces of at most maxBytes
// bytes each (the last piece is truncated when it does not fit).
func splitText(text string, maxBytes, maxParts int) []string {
	var out []string
	rest := strings.TrimSpace(text)
	if rest == "" {
		rest = "(no output)"
	}
	for rest != "" && len(out) < maxParts {
		if len(out) == maxParts-1 && len(rest) > maxBytes {
			out = append(out, gateway.TruncateMessage(rest, maxBytes-4))
			break
		}
		head, tail := gateway.ChunkAtRune(rest, maxBytes)
		out = append(out, head)
		rest = strings.TrimSpace(tail)
	}
	return out
}

// reply maps gateway.Reply onto one BlueBubbles send per Final/Error.
type reply struct {
	bot  *Bot
	chat string
}

func (r *reply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "imessage", nil
}

func (r *reply) Update(context.Context, string, string) error { return nil }

func (r *reply) Final(ctx context.Context, _ string, text string) error {
	// The dispatcher's Final deadline is 10s; AppleScript sends can be
	// slower, so delivery gets its own budget.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	err := r.bot.send(sctx, r.chat, text)
	if err != nil {
		r.bot.Logger.Printf("imessage: reply failed: %v", err)
	}
	return err
}

func (r *reply) Error(ctx context.Context, h string, err error) error {
	return r.Final(ctx, h, "Error: "+err.Error())
}

func (r *reply) StartTyping() (stop func()) { return func() {} }
