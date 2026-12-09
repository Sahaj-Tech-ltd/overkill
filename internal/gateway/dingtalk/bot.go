// Package dingtalk implements a DingTalk robot gateway in Stream mode: an
// outbound WebSocket to DingTalk, so no public endpoint is needed.
//
// Connect: POST https://api.dingtalk.com/v1.0/gateway/connections/open
// with clientId/clientSecret and the robot message subscription returns
// an endpoint and a single-use ticket (valid 90 s); the bot dials
// "<endpoint>?ticket=<ticket>" (gorilla/websocket). Every frame is
// acknowledged with the same messageId; SYSTEM "ping" frames echo their
// data, "disconnect" makes the bot reconnect with a fresh ticket. A dead
// connection is detected with WebSocket pings, and reconnects back off
// from 3 s to 60 s.
//
// Receive: CALLBACK frames on topic /v1.0/im/bot/messages/get carry the
// robot message (conversationType "1" = one-on-one, "2" = group; group
// robots are only sent messages that @mention them, and isInAtList is
// checked as well when require_mention is on).
//
// Send: replies POST to the message's sessionWebhook (valid about 90
// minutes). When it has expired, or for notifications, the robot OpenAPI
// is used (groupMessages/send or oToMessages/batchSend with an accessToken
// from /v1.0/oauth2/accessToken, cached). DingTalk cannot edit robot
// messages, so PostInitial and Update are no-ops.
package dingtalk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/jwtauth"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

// DingTalk endpoints and protocol constants.
const (
	DefaultAPIBase = "https://api.dingtalk.com"
	BotTopic       = "/v1.0/im/bot/messages/get"
	maxChunk       = 4000
	minBackoff     = 3 * time.Second
	maxBackoff     = 60 * time.Second
	pingEvery      = 60 * time.Second
	readTimeout    = 3 * time.Minute
)

// Config is the resolved gateway configuration.
type Config struct {
	ClientID     string // AppKey
	ClientSecret string // AppSecret
	// RobotCode identifies the robot for OpenAPI sends (default ClientID).
	RobotCode string
	// RequireMention ignores group messages where the robot is not in the
	// @ list. One-on-one chats always work.
	RequireMention bool
	// AllowedUsers, when non-empty, limits who may drive the agent
	// (senderStaffId or senderId values).
	AllowedUsers map[string]bool
	MaxTextLen   int

	APIBase    string
	HTTPClient *http.Client
	// AllowInsecureWS permits a ws:// stream endpoint (tests only).
	AllowInsecureWS bool
}

// Bot implements gateway.Channel for DingTalk.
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
	connected bool
	failures  int
}

// NewBot validates cfg and returns a Bot.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	cfg.RobotCode = strings.TrimSpace(cfg.RobotCode)
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("dingtalk: client_id and client_secret are required")
	}
	if cfg.RobotCode == "" {
		cfg.RobotCode = cfg.ClientID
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
	b.token = &jwtauth.TokenCache{Fetch: b.fetchToken}
	b.dispatch = func(in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("dingtalk: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(b.ctx(), in, reply)
	}
	return b, nil
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "dingtalk" }

// Healthy reports whether the stream connection is up.
func (b *Bot) Healthy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connected
}

func (b *Bot) ctx() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.runCtx == nil {
		return context.Background()
	}
	return b.runCtx
}

func (b *Bot) setConnected(v bool) {
	b.mu.Lock()
	b.connected = v
	if v {
		b.failures = 0
	}
	b.mu.Unlock()
}

func (b *Bot) nextBackoff() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := minBackoff
	for i := 0; i < b.failures && d < maxBackoff; i++ {
		d *= 2
	}
	if d > maxBackoff {
		d = maxBackoff
	}
	b.failures++
	// Up to 20% jitter, as the official SDK does.
	return d + time.Duration(rand.Int64N(int64(d)/5+1))
}

// Run keeps a stream connection open until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	b.mu.Lock()
	b.runCtx = ctx
	b.mu.Unlock()
	for {
		err := b.session(ctx)
		b.setConnected(false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := b.nextBackoff()
		if err != nil {
			b.Logger.Printf("dingtalk: %v; reconnecting in %v", err, delay.Round(time.Second))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

// openConnection asks for a stream endpoint and ticket.
func (b *Bot) openConnection(ctx context.Context) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"clientId":     b.cfg.ClientID,
		"clientSecret": b.cfg.ClientSecret,
		"subscriptions": []map[string]string{
			{"type": "SYSTEM", "topic": "ping"},
			{"type": "SYSTEM", "topic": "disconnect"},
			{"type": "CALLBACK", "topic": BotTopic},
		},
		"ua": "overkill-gateway/1.0",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.APIBase+"/v1.0/gateway/connections/open", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("open connection: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("open connection: HTTP %d (check client_id/client_secret and that Stream mode is enabled)", resp.StatusCode)
	}
	var out struct {
		Endpoint string `json:"endpoint"`
		Ticket   string `json:"ticket"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("open connection: %w", err)
	}
	if out.Endpoint == "" || out.Ticket == "" {
		return "", errors.New("open connection: empty endpoint or ticket")
	}
	u, err := url.Parse(out.Endpoint)
	if err != nil || (u.Scheme != "wss" && !(b.cfg.AllowInsecureWS && u.Scheme == "ws")) {
		return "", fmt.Errorf("open connection: unexpected endpoint %q", out.Endpoint)
	}
	q := u.Query()
	q.Set("ticket", out.Ticket)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

type frame struct {
	SpecVersion string            `json:"specVersion"`
	Type        string            `json:"type"`
	Headers     map[string]string `json:"headers"`
	Data        string            `json:"data"`
}

type ack struct {
	Code    int               `json:"code"`
	Headers map[string]string `json:"headers"`
	Message string            `json:"message"`
	Data    string            `json:"data"`
}

// session runs one stream connection.
func (b *Bot) session(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("dingtalk: panic in session: %v", r)
		}
	}()
	octx, cancel := context.WithTimeout(ctx, 30*time.Second)
	wsURL, err := b.openConnection(octx)
	cancel()
	if err != nil {
		return err
	}
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("dial stream: %w", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	var writeMu sync.Mutex
	write := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(v)
	}
	_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})
	pingDone := make(chan struct{})
	defer close(pingDone)
	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-pingDone:
				return
			case <-t.C:
				writeMu.Lock()
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second))
				writeMu.Unlock()
			}
		}
	}()
	b.setConnected(true)
	b.Logger.Printf("dingtalk: stream connected")

	for {
		var f frame
		if err := conn.ReadJSON(&f); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("stream read: %w", err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		topic := f.Headers["topic"]
		reply := ack{Code: 200, Message: "OK", Headers: map[string]string{
			"messageId": f.Headers["messageId"], "contentType": "application/json",
		}}
		switch f.Type {
		case "SYSTEM":
			switch topic {
			case "ping":
				reply.Data = f.Data
				if err := write(reply); err != nil {
					return fmt.Errorf("stream write: %w", err)
				}
			case "disconnect":
				_ = write(reply)
				return errors.New("server asked to reconnect")
			default:
				_ = write(reply)
			}
		case "CALLBACK":
			reply.Data = `{"response":null}`
			if err := write(reply); err != nil {
				return fmt.Errorf("stream write: %w", err)
			}
			if topic == BotTopic {
				b.handleMessage([]byte(f.Data))
			}
		case "EVENT":
			reply.Data = `{"status":"SUCCESS","message":"success"}`
			_ = write(reply)
		default:
			reply.Code = 404
			reply.Message = "unknown frame type"
			_ = write(reply)
		}
	}
}

// RobotMessage is the robot callback payload (subset).
type RobotMessage struct {
	ConversationID            string `json:"conversationId"`
	ConversationType          string `json:"conversationType"`
	ChatbotUserID             string `json:"chatbotUserId"`
	MsgID                     string `json:"msgId"`
	SenderNick                string `json:"senderNick"`
	SenderStaffID             string `json:"senderStaffId"`
	SenderID                  string `json:"senderId"`
	IsInAtList                bool   `json:"isInAtList"`
	SessionWebhook            string `json:"sessionWebhook"`
	SessionWebhookExpiredTime int64  `json:"sessionWebhookExpiredTime"`
	RobotCode                 string `json:"robotCode"`
	Msgtype                   string `json:"msgtype"`
	Text                      struct {
		Content string `json:"content"`
	} `json:"text"`
}

func (b *Bot) handleMessage(data []byte) {
	defer func() {
		if r := recover(); r != nil {
			b.Logger.Printf("dingtalk: panic handling message: %v", r)
		}
	}()
	var m RobotMessage
	if err := json.Unmarshal(data, &m); err != nil || m.ConversationID == "" {
		return
	}
	if b.dedupe.Seen(m.MsgID) {
		return
	}
	sender := m.SenderStaffID
	if sender == "" {
		sender = m.SenderID
	}
	if len(b.cfg.AllowedUsers) > 0 && !b.cfg.AllowedUsers[m.SenderStaffID] && !b.cfg.AllowedUsers[m.SenderID] {
		b.Logger.Printf("dingtalk: ignored message from unlisted user %s", sender)
		return
	}
	isDirect := m.ConversationType == "1"
	if !isDirect && b.cfg.RequireMention && !m.IsInAtList {
		return
	}
	if m.Msgtype != "text" {
		return
	}
	text := strings.TrimSpace(m.Text.Content)
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	if text == "" {
		return
	}
	b.dispatch(gateway.Inbound{
		Channel:  "dingtalk",
		ChatKey:  "dingtalk:" + m.ConversationID,
		From:     sender,
		Text:     text,
		IsDirect: isDirect,
	}, &dingReply{bot: b, msg: m})
}

// ── outbound ────────────────────────────────────────────────────────────

func (b *Bot) fetchToken(ctx context.Context) (string, time.Duration, error) {
	body, _ := json.Marshal(map[string]string{"appKey": b.cfg.ClientID, "appSecret": b.cfg.ClientSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.APIBase+"/v1.0/oauth2/accessToken", bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("dingtalk: token request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("dingtalk: token request: HTTP %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"accessToken"`
		ExpireIn    int    `json:"expireIn"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", 0, err
	}
	return out.AccessToken, time.Duration(out.ExpireIn) * time.Second, nil
}

func (b *Bot) postJSON(ctx context.Context, rawURL string, headers map[string]string, body any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("dingtalk: send: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("dingtalk: send: HTTP %d", resp.StatusCode)
	}
	var res struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if json.Unmarshal(data, &res) == nil && res.ErrCode != 0 {
		return fmt.Errorf("dingtalk: send: errcode %d %s", res.ErrCode, res.ErrMsg)
	}
	return nil
}

// openAPISend sends one text message through the robot OpenAPI: to a
// group (openConversationId) or to users (staff IDs).
func (b *Bot) openAPISend(ctx context.Context, conversationID string, userIDs []string, text string) error {
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := b.token.Token(ctx)
		if err != nil {
			return err
		}
		param, _ := json.Marshal(map[string]string{"content": text})
		body := map[string]any{"robotCode": b.cfg.RobotCode, "msgKey": "sampleText", "msgParam": string(param)}
		path := "/v1.0/robot/groupMessages/send"
		if conversationID != "" {
			body["openConversationId"] = conversationID
		} else {
			path = "/v1.0/robot/oToMessages/batchSend"
			body["userIds"] = userIDs
		}
		err = b.postJSON(ctx, b.cfg.APIBase+path, map[string]string{"x-acs-dingtalk-access-token": tok}, body)
		if err != nil && attempt == 0 && strings.Contains(err.Error(), "HTTP 401") {
			b.token.Invalidate()
			continue
		}
		return err
	}
	return errors.New("dingtalk: unauthorized")
}

// Notify sends an unsolicited message. target is a group
// openConversationId ("cid...") or a user's staff ID ("user:<id>" or a
// bare ID that does not start with "cid").
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return errors.New("dingtalk: notify: target required")
	}
	for _, c := range chunks(text) {
		var err error
		switch {
		case strings.HasPrefix(target, "user:"):
			err = b.openAPISend(ctx, "", []string{strings.TrimPrefix(target, "user:")}, c)
		case strings.HasPrefix(target, "cid"):
			err = b.openAPISend(ctx, target, nil, c)
		default:
			err = b.openAPISend(ctx, "", []string{target}, c)
		}
		if err != nil {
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

// dingReply answers through the sessionWebhook while it is valid.
type dingReply struct {
	bot *Bot
	msg RobotMessage
}

func (r *dingReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "dingtalk", nil
}

func (r *dingReply) Update(context.Context, string, string) error { return nil }

func (r *dingReply) webhookValid() bool {
	if r.msg.SessionWebhook == "" {
		return false
	}
	if r.msg.SessionWebhookExpiredTime == 0 {
		return true
	}
	return time.Now().Add(time.Minute).Before(time.UnixMilli(r.msg.SessionWebhookExpiredTime))
}

func (r *dingReply) Final(ctx context.Context, _ string, text string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	for _, c := range chunks(text) {
		if r.webhookValid() {
			err := r.bot.postJSON(ctx, r.msg.SessionWebhook, nil, map[string]any{
				"msgtype":  "markdown",
				"markdown": map[string]string{"title": "Overkill", "text": c},
			})
			if err == nil {
				continue
			}
			r.bot.Logger.Printf("dingtalk: session webhook failed (%v); using the OpenAPI", err)
		}
		var err error
		if r.msg.ConversationType == "1" {
			err = r.bot.openAPISend(ctx, "", []string{r.msg.SenderStaffID}, c)
		} else {
			err = r.bot.openAPISend(ctx, r.msg.ConversationID, nil, c)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *dingReply) Error(ctx context.Context, handle string, err error) error {
	return r.Final(ctx, handle, "⚠️ "+err.Error())
}

func (r *dingReply) StartTyping() (stop func()) { return func() {} }
