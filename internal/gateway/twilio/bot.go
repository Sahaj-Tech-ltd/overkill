// Package twilio implements a Twilio gateway: SMS in both directions and,
// optionally, voice calls as a spoken conversation loop.
//
// Webhooks (configure them on the Twilio number; public_url is the https
// base Twilio calls, any path prefix is fine):
//
//	A message comes in  -> POST {public_url}/twilio/sms
//	A call comes in     -> POST {public_url}/twilio/voice
//
// Every request must carry a valid X-Twilio-Signature (HMAC-SHA1 with the
// auth token over public_url + path + query and the sorted POST
// parameters) and the configured AccountSid; anything else gets 403 and
// never reaches the agent. Only numbers on AllowedNumbers are served:
// texts from others are acknowledged with empty TwiML and never answered,
// calls from others are rejected.
//
// SMS: the webhook answers empty TwiML at once; the agent's answer goes
// out through the Messages REST API (split into parts of at most 1600
// characters). SMS cannot be edited, so PostInitial and Update are no-ops.
//
// Voice: the call is answered with <Gather input="speech"> and a <Say>
// greeting. Each speech result is one agent turn; while the agent works
// the call waits on short <Pause>/<Redirect> polls (Twilio allows 15s per
// webhook), then the answer is spoken with <Say> and another <Gather>
// listens for the next question. Saying "goodbye", two silent prompts in a
// row, or reaching MaxCallLength ends the call.
package twilio

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/webhookhttp"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

// Webhook paths (appended to public_url).
const (
	PathSMS         = "/twilio/sms"
	PathVoice       = "/twilio/voice"
	PathVoiceGather = "/twilio/voice/gather"
	PathVoiceWait   = "/twilio/voice/wait"

	DefaultAPIBase   = "https://api.twilio.com"
	maxSMSChars      = 1600
	maxSMSParts      = 4
	maxSayChars      = 3000
	maxBodyBytes     = 1 << 20
	dedupeTTL        = 30 * time.Minute
	defaultMaxCall   = 10 * time.Minute
	defaultWait      = 8 * time.Second
	defaultTurnLimit = 4 * time.Minute
	maxSilentPrompts = 2
)

// Config is the resolved gateway configuration.
type Config struct {
	AccountSID  string
	AuthToken   string
	PhoneNumber string // +E.164, the sender of SMS replies
	// PublicURL is the https base URL Twilio calls; signatures are
	// verified against PublicURL + path + query.
	PublicURL      string
	AllowedNumbers []string // required
	Voice          bool
	VoiceName      string // <Say voice="...">; empty = Twilio default
	MaxCallLength  time.Duration
	Listen         string               // standalone listener address
	Listener       webhookhttp.Listener // overrides Listen (shared listener)
	MaxTextLen     int

	// Overrides for tests.
	APIBase     string
	HTTPClient  *http.Client
	AnswerWait  time.Duration // how long one voice webhook waits for the agent
	TurnTimeout time.Duration // give up on one spoken answer after this long
}

// Bot implements gateway.Channel for Twilio.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger
	allowed    map[string]bool
	client     *http.Client

	dispatch func(ctx context.Context, in gateway.Inbound, reply gateway.Reply)

	ctxMu  sync.Mutex
	runCtx context.Context

	mu        sync.Mutex
	calls     map[string]*call
	seen      map[string]time.Time
	listening bool
}

// call is the state of one voice call.
type call struct {
	from        string
	start       time.Time
	pending     []string      // answers not yet spoken
	notify      chan struct{} // signalled when pending grows
	busy        bool          // an agent turn is running
	turnStarted time.Time
	silent      int
}

// NewBot validates cfg and returns a Bot. It does not listen; Run does.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	cfg.PhoneNumber = normalizeNumber(cfg.PhoneNumber)
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}
	cfg.APIBase = strings.TrimRight(cfg.APIBase, "/")
	if cfg.MaxCallLength <= 0 {
		cfg.MaxCallLength = defaultMaxCall
	}
	if cfg.AnswerWait <= 0 {
		cfg.AnswerWait = defaultWait
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = defaultTurnLimit
	}
	u, err := url.Parse(cfg.PublicURL)
	switch {
	case !strings.HasPrefix(cfg.AccountSID, "AC"):
		return nil, errors.New("twilio: account_sid must start with AC")
	case cfg.AuthToken == "":
		return nil, errors.New("twilio: auth_token is required")
	case cfg.PhoneNumber == "":
		return nil, errors.New("twilio: phone_number is required")
	case cfg.PublicURL == "" || err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return nil, errors.New("twilio: public_url must be the https URL Twilio calls")
	case cfg.Listener == nil && cfg.Listen == "":
		return nil, errors.New("twilio: listen address is required")
	}
	b := &Bot{
		cfg:        cfg,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		allowed:    map[string]bool{},
		client:     cfg.HTTPClient,
		runCtx:     context.Background(),
		calls:      map[string]*call{},
		seen:       map[string]time.Time{},
	}
	if b.client == nil {
		b.client = &http.Client{Timeout: 30 * time.Second}
	}
	for _, n := range cfg.AllowedNumbers {
		if n = normalizeNumber(n); n != "" {
			b.allowed[n] = true
		}
	}
	if len(b.allowed) == 0 {
		return nil, errors.New("twilio: allowed_numbers is empty; refusing to start (list the numbers allowed to text or call the agent)")
	}
	b.dispatch = func(ctx context.Context, in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("twilio: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(ctx, in, reply)
	}
	return b, nil
}

// normalizeNumber keeps "+" and digits ("+1 (555) 010-2000" -> "+15550102000").
func normalizeNumber(n string) string {
	var b strings.Builder
	for i, r := range strings.TrimSpace(n) {
		if (r >= '0' && r <= '9') || (r == '+' && i == 0) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "twilio" }

// Healthy reports whether the webhook listener is up.
func (b *Bot) Healthy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.listening
}

// Run serves the webhooks until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	b.ctxMu.Lock()
	b.runCtx = ctx
	b.ctxMu.Unlock()
	l := b.cfg.Listener
	if l == nil {
		l = webhookhttp.Standalone{Addr: b.cfg.Listen}
	}
	b.mu.Lock()
	b.listening = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.listening = false
		b.mu.Unlock()
	}()
	b.Logger.Printf("twilio: webhooks at %s%s (voice %v)", b.cfg.PublicURL, PathSMS, b.cfg.Voice)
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

// Notify sends an unsolicited SMS to a number.
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	n := normalizeNumber(target)
	if len(n) < 8 || n[0] != '+' {
		return fmt.Errorf("twilio: notify: invalid number %q", target)
	}
	return b.sendSMS(ctx, n, text)
}

// Handler returns the webhook handler. It routes on the path suffix so a
// reverse proxy may keep or strip a prefix.
func (b *Bot) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var route string
		for _, p := range []string{PathVoiceGather, PathVoiceWait, PathVoice, PathSMS} {
			if strings.HasSuffix(r.URL.Path, p) {
				route = p
				break
			}
		}
		if route == "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !b.verify(r, route) {
			b.Logger.Printf("twilio: rejected %s request with a bad signature from %s", route, r.RemoteAddr)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch route {
		case PathSMS:
			b.handleSMS(w, r)
		case PathVoice:
			b.handleCall(w, r)
		case PathVoiceGather:
			b.handleGather(w, r)
		case PathVoiceWait:
			b.handleWait(w, r)
		}
	})
}

// verify checks X-Twilio-Signature against public_url + route + query
// and the AccountSid parameter.
func (b *Bot) verify(r *http.Request, route string) bool {
	full := b.cfg.PublicURL + route
	if r.URL.RawQuery != "" {
		full += "?" + r.URL.RawQuery
	}
	if !ValidSignature(b.cfg.AuthToken, r.Header.Get("X-Twilio-Signature"), full, r.PostForm) {
		return false
	}
	return r.PostForm.Get("AccountSid") == b.cfg.AccountSID
}

func writeTwiML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Response>`+body+`</Response>`)
}

func (b *Bot) duplicate(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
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

// ── SMS ────────────────────────────────────────────────────────────────

func (b *Bot) handleSMS(w http.ResponseWriter, r *http.Request) {
	from := normalizeNumber(r.PostForm.Get("From"))
	writeTwiML(w, "") // never answer through TwiML; replies use the REST API
	if !b.allowed[from] {
		b.Logger.Printf("twilio: ignored SMS from unlisted number %s", from)
		return
	}
	if sid := r.PostForm.Get("MessageSid"); sid != "" && b.duplicate("sms:"+sid) {
		return
	}
	text := strings.TrimSpace(r.PostForm.Get("Body"))
	if text == "" {
		return
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	b.dispatch(b.context(), gateway.Inbound{
		Channel:  "twilio",
		ChatKey:  "twilio:" + from,
		From:     from,
		Text:     text,
		IsDirect: true,
	}, &smsReply{bot: b, to: from})
}

func (b *Bot) sendSMS(ctx context.Context, to, text string) error {
	for _, part := range splitRunes(text, maxSMSChars, maxSMSParts) {
		form := url.Values{"To": {to}, "From": {b.cfg.PhoneNumber}, "Body": {part}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			b.cfg.APIBase+"/2010-04-01/Accounts/"+url.PathEscape(b.cfg.AccountSID)+"/Messages.json",
			strings.NewReader(form.Encode()))
		if err != nil {
			return err
		}
		req.SetBasicAuth(b.cfg.AccountSID, b.cfg.AuthToken)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := b.client.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return fmt.Errorf("twilio: send SMS: %w", err)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			var e struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			_ = json.Unmarshal(data, &e)
			return fmt.Errorf("twilio: send SMS: HTTP %d (code %d): %s", resp.StatusCode, e.Code, e.Message)
		}
	}
	return nil
}

// splitRunes cuts text into at most parts pieces of at most n characters,
// preferring a newline or space break; the last piece is truncated.
func splitRunes(text string, n, parts int) []string {
	rest := []rune(strings.TrimSpace(text))
	if len(rest) == 0 {
		rest = []rune("(no output)")
	}
	var out []string
	for len(rest) > 0 && len(out) < parts {
		if len(rest) <= n {
			out = append(out, string(rest))
			break
		}
		if len(out) == parts-1 {
			out = append(out, string(rest[:n-1])+"…")
			break
		}
		cut := n
		for i := n; i > n*3/4; i-- {
			if rest[i-1] == '\n' || rest[i-1] == ' ' {
				cut = i
				break
			}
		}
		out = append(out, strings.TrimSpace(string(rest[:cut])))
		rest = []rune(strings.TrimSpace(string(rest[cut:])))
	}
	return out
}

type smsReply struct {
	bot *Bot
	to  string
}

func (r *smsReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "twilio", nil
}

func (r *smsReply) Update(context.Context, string, string) error { return nil }

func (r *smsReply) Final(ctx context.Context, _ string, text string) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	err := r.bot.sendSMS(sctx, r.to, text)
	if err != nil {
		r.bot.Logger.Printf("twilio: SMS reply to %s failed: %v", r.to, err)
	}
	return err
}

func (r *smsReply) Error(ctx context.Context, h string, err error) error {
	return r.Final(ctx, h, "Error: "+err.Error())
}

func (r *smsReply) StartTyping() (stop func()) { return func() {} }

// ── voice ──────────────────────────────────────────────────────────────

var goodbyeRe = regexp.MustCompile(`(?i)^\W*(good ?bye|bye( bye)?|hang up|end (the )?call|that'?s all|stop|quit)\W*$`)

func (b *Bot) say(text string) string {
	var sb strings.Builder
	sb.WriteString("<Say")
	if b.cfg.VoiceName != "" {
		sb.WriteString(` voice="`)
		_ = xml.EscapeText(&sb, []byte(b.cfg.VoiceName))
		sb.WriteString(`"`)
	}
	sb.WriteString(">")
	_ = xml.EscapeText(&sb, []byte(text))
	sb.WriteString("</Say>")
	return sb.String()
}

func (b *Bot) gather(prompt string) string {
	var sb strings.Builder
	sb.WriteString(`<Gather input="speech" speechTimeout="auto" timeout="6" actionOnEmptyResult="true" method="POST" action="`)
	_ = xml.EscapeText(&sb, []byte(b.cfg.PublicURL+PathVoiceGather))
	sb.WriteString(`">`)
	if prompt != "" {
		sb.WriteString(b.say(prompt))
	}
	sb.WriteString(`</Gather>`)
	return sb.String()
}

func (b *Bot) goodbye(text string) string { return b.say(text) + "<Hangup/>" }

func (b *Bot) handleCall(w http.ResponseWriter, r *http.Request) {
	from := normalizeNumber(r.PostForm.Get("From"))
	sid := r.PostForm.Get("CallSid")
	if !b.cfg.Voice || !b.allowed[from] || sid == "" {
		if b.cfg.Voice {
			b.Logger.Printf("twilio: rejected call from unlisted number %s", from)
		}
		writeTwiML(w, `<Reject reason="rejected"/>`)
		return
	}
	b.mu.Lock()
	b.pruneCallsLocked()
	if _, ok := b.calls[sid]; !ok {
		b.calls[sid] = &call{from: from, start: time.Now(), notify: make(chan struct{}, 1)}
	}
	b.mu.Unlock()
	b.Logger.Printf("twilio: call %s from %s", sid, from)
	writeTwiML(w, b.gather("Hi, this is Overkill. What can I do for you?")+
		b.goodbye("I didn't hear anything. Goodbye."))
}

// callFor returns the state for an allowed caller's CallSid.
func (b *Bot) callFor(r *http.Request) (*call, string, bool) {
	from := normalizeNumber(r.PostForm.Get("From"))
	sid := r.PostForm.Get("CallSid")
	if !b.cfg.Voice || !b.allowed[from] || sid == "" {
		return nil, sid, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.calls[sid]
	if !ok {
		// Unknown call (for example after a restart): start fresh.
		c = &call{from: from, start: time.Now(), notify: make(chan struct{}, 1)}
		b.calls[sid] = c
	}
	if c.from != from {
		return nil, sid, false
	}
	return c, sid, true
}

func (b *Bot) endCall(sid string) {
	b.mu.Lock()
	delete(b.calls, sid)
	b.mu.Unlock()
}

func (b *Bot) pruneCallsLocked() {
	for sid, c := range b.calls {
		if time.Since(c.start) > b.cfg.MaxCallLength+10*time.Minute {
			delete(b.calls, sid)
		}
	}
}

func (b *Bot) overTime(c *call) bool { return time.Since(c.start) > b.cfg.MaxCallLength }

func (b *Bot) handleGather(w http.ResponseWriter, r *http.Request) {
	c, sid, ok := b.callFor(r)
	if !ok {
		writeTwiML(w, "<Hangup/>")
		return
	}
	if b.overTime(c) {
		b.endCall(sid)
		writeTwiML(w, b.goodbye("We've reached the time limit for this call. Goodbye."))
		return
	}
	speech := strings.TrimSpace(r.PostForm.Get("SpeechResult"))
	if speech == "" {
		b.mu.Lock()
		c.silent++
		silent := c.silent
		b.mu.Unlock()
		if silent >= maxSilentPrompts {
			b.endCall(sid)
			writeTwiML(w, b.goodbye("I didn't hear anything. Goodbye."))
			return
		}
		writeTwiML(w, b.gather("I'm still here. What would you like?")+b.goodbye("Goodbye."))
		return
	}
	if goodbyeRe.MatchString(speech) {
		b.endCall(sid)
		writeTwiML(w, b.goodbye("Goodbye."))
		return
	}
	b.mu.Lock()
	c.silent = 0
	c.busy = true
	c.turnStarted = time.Now()
	b.mu.Unlock()
	text := speech
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	b.dispatch(b.context(), gateway.Inbound{
		Channel:  "twilio",
		ChatKey:  "twilio:voice:" + c.from,
		From:     c.from,
		Text:     "[Phone call: answer briefly in plain spoken sentences, no markdown or code.]\n" + text,
		IsDirect: true,
	}, &voiceReply{bot: b, sid: sid})
	b.respondWhenReady(w, r.Context(), c, sid)
}

func (b *Bot) handleWait(w http.ResponseWriter, r *http.Request) {
	c, sid, ok := b.callFor(r)
	if !ok {
		writeTwiML(w, "<Hangup/>")
		return
	}
	if b.overTime(c) {
		b.endCall(sid)
		writeTwiML(w, b.goodbye("We've reached the time limit for this call. Goodbye."))
		return
	}
	b.respondWhenReady(w, r.Context(), c, sid)
}

// respondWhenReady waits up to AnswerWait for the agent. With an answer it
// speaks it and listens again; otherwise it keeps the call waiting with a
// short pause and a redirect back to the wait webhook.
func (b *Bot) respondWhenReady(w http.ResponseWriter, ctx context.Context, c *call, sid string) {
	timer := time.NewTimer(b.cfg.AnswerWait)
	defer timer.Stop()
	for {
		b.mu.Lock()
		answers := c.pending
		c.pending = nil
		busy, started := c.busy, c.turnStarted
		b.mu.Unlock()
		if len(answers) > 0 {
			var sb strings.Builder
			for _, a := range answers {
				sb.WriteString(b.say(a))
			}
			writeTwiML(w, sb.String()+b.gather("")+b.goodbye("Goodbye."))
			return
		}
		if busy && time.Since(started) > b.cfg.TurnTimeout {
			b.mu.Lock()
			c.busy = false
			b.mu.Unlock()
			writeTwiML(w, b.say("Sorry, that is taking too long. I'll keep working on it; ask me again in a moment.")+
				b.gather("")+b.goodbye("Goodbye."))
			return
		}
		select {
		case <-c.notify:
			continue
		case <-ctx.Done():
			return
		case <-timer.C:
			var sb strings.Builder
			sb.WriteString(`<Pause length="1"/><Redirect method="POST">`)
			_ = xml.EscapeText(&sb, []byte(b.cfg.PublicURL+PathVoiceWait))
			sb.WriteString(`</Redirect>`)
			writeTwiML(w, sb.String())
			return
		}
	}
}

// deliver queues a spoken answer for a call (dropped if the call ended).
func (b *Bot) deliver(sid, text string) {
	b.mu.Lock()
	c, ok := b.calls[sid]
	if ok {
		c.pending = append(c.pending, text)
		c.busy = false
	}
	b.mu.Unlock()
	if !ok {
		b.Logger.Printf("twilio: call %s ended before its answer was ready", sid)
		return
	}
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

var (
	codeBlockRe = regexp.MustCompile("(?s)```.*?```")
	mdRe        = strings.NewReplacer("**", "", "__", "", "`", "", "#", "", "*", "", "> ", "")
	linkRe      = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
)

// speakable turns an agent answer into text for <Say>: no code blocks,
// tool markers or markdown, capped in length.
func speakable(text string) string {
	text = codeBlockRe.ReplaceAllString(text, " (code omitted) ")
	text = linkRe.ReplaceAllString(text, "$1")
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "▸") {
			continue
		}
		l = strings.TrimLeft(l, "-•")
		lines = append(lines, strings.TrimSpace(mdRe.Replace(l)))
	}
	out := strings.Join(lines, " ")
	if utf8.RuneCountInString(out) > maxSayChars {
		out = string([]rune(out)[:maxSayChars]) + "… The rest is too long to read out."
	}
	if strings.TrimSpace(out) == "" {
		out = "Done."
	}
	return out
}

type voiceReply struct {
	bot *Bot
	sid string
}

func (r *voiceReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	return "twilio-voice", nil
}

func (r *voiceReply) Update(context.Context, string, string) error { return nil }

func (r *voiceReply) Final(_ context.Context, _ string, text string) error {
	r.bot.deliver(r.sid, speakable(text))
	return nil
}

func (r *voiceReply) Error(_ context.Context, _ string, err error) error {
	r.bot.Logger.Printf("twilio: call %s: agent error: %v", r.sid, err)
	r.bot.deliver(r.sid, "Sorry, something went wrong.")
	return nil
}

func (r *voiceReply) StartTyping() (stop func()) { return func() {} }
