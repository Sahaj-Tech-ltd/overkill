// Package irc implements an IRC gateway over a raw TCP/TLS connection
// (standard library only).
//
// Connect: TLS by default (port 6697). Registration negotiates IRCv3
// capabilities; when sasl_user/sasl_password are set and the server offers
// "sasl", the bot authenticates with SASL PLAIN. When the server has no
// SASL, or SASL fails, it falls back to "PRIVMSG NickServ :IDENTIFY" after
// registration. The SASL password is never sent over a plaintext
// connection to a non-loopback host.
//
// Receive: the bot joins the configured channels and answers private
// messages (DMs) and channel messages that mention its nick (unless
// require_mention is off). NOTICEs and CTCP requests (including ACTION)
// are ignored. When allowed_nicks is set, every other nick is ignored.
// Note that IRC nicks are not authenticated by the protocol itself; use a
// network with services and registered nicks if you rely on allowed_nicks.
//
// Send: IRC cannot edit messages, so PostInitial and Update are no-ops and
// Final sends the reply as PRIVMSG lines of at most 400 bytes, paced at
// about one line per second through a single queue (flood-safe). Very
// long replies are cut after MaxReplyLines lines with a note.
//
// Liveness: server PINGs are answered; the bot also PINGs the server when
// the link is quiet and reconnects with exponential backoff when the
// connection dies.
package irc

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

// Defaults.
const (
	DefaultPort          = 6697
	DefaultMaxLineBytes  = 400
	DefaultLineInterval  = time.Second
	DefaultMaxReplyLines = 30
	DefaultPingInterval  = 90 * time.Second
	defaultMinBackoff    = 5 * time.Second
	defaultMaxBackoff    = 5 * time.Minute
	sendQueueSize        = 512
	maxInboundLine       = 8191 + 512 // tags + message
)

// Config is the resolved gateway configuration (the cmd layer converts
// [gateways.irc] into this).
type Config struct {
	Server string
	Port   int  // <= 0 means 6697
	TLS    bool // plaintext is allowed, but never with a SASL password to a remote host
	Nick   string
	// SASLUser / SASLPassword: account credentials. SASLUser empty means
	// Nick. With no password the bot does not authenticate.
	SASLUser       string
	SASLPassword   string
	Channels       []string
	RequireMention bool
	// AllowedNicks, when non-empty, is the only set of nicks answered.
	AllowedNicks []string

	// MaxTextLen caps inbound text (0 = no extra cap).
	MaxTextLen int
	// Tuning (zero = default). Tests shorten these.
	LineInterval  time.Duration
	MaxLineBytes  int
	MaxReplyLines int
	PingInterval  time.Duration
	MinBackoff    time.Duration
	MaxBackoff    time.Duration
	// TLSConfig overrides TLS settings (tests, private CAs).
	TLSConfig *tls.Config
}

// Bot implements gateway.Channel for IRC.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger

	allowed  map[string]bool
	channels []string

	// dispatch hands an accepted message to the dispatcher.
	dispatch func(ctx context.Context, in gateway.Inbound, reply gateway.Reply)

	mu         sync.Mutex
	conn       *conn // current connection, nil when down
	registered bool
	failures   int
}

// NewBot validates cfg and returns a Bot. It does not connect; Run does.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.Server = strings.TrimSpace(cfg.Server)
	cfg.Nick = strings.TrimSpace(cfg.Nick)
	cfg.SASLUser = strings.TrimSpace(cfg.SASLUser)
	if cfg.Port <= 0 {
		cfg.Port = DefaultPort
	}
	if cfg.LineInterval <= 0 {
		cfg.LineInterval = DefaultLineInterval
	}
	if cfg.MaxLineBytes <= 0 || cfg.MaxLineBytes > DefaultMaxLineBytes {
		cfg.MaxLineBytes = DefaultMaxLineBytes
	}
	if cfg.MaxReplyLines <= 0 {
		cfg.MaxReplyLines = DefaultMaxReplyLines
	}
	if cfg.PingInterval <= 0 {
		cfg.PingInterval = DefaultPingInterval
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = defaultMinBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	switch {
	case cfg.Server == "":
		return nil, errors.New("irc: server is required")
	case cfg.Port > 65535:
		return nil, fmt.Errorf("irc: port %d out of range", cfg.Port)
	case !ValidNick(cfg.Nick):
		return nil, fmt.Errorf("irc: nick %q is not a valid IRC nick", cfg.Nick)
	case !cfg.TLS && cfg.SASLPassword != "" && !isLoopback(cfg.Server):
		return nil, fmt.Errorf("irc: refusing to send sasl_password without TLS to %q (set tls = true)", cfg.Server)
	}
	b := &Bot{
		cfg:        cfg,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		allowed:    map[string]bool{},
	}
	for _, n := range cfg.AllowedNicks {
		if n = strings.TrimSpace(n); n != "" {
			if !ValidNick(n) {
				return nil, fmt.Errorf("irc: allowed_nicks entry %q is not a valid nick", n)
			}
			b.allowed[casefold(n)] = true
		}
	}
	for _, c := range cfg.Channels {
		if c = strings.TrimSpace(c); c != "" {
			if !ValidChannel(c) {
				return nil, fmt.Errorf("irc: channel %q must start with # or & and contain no spaces or commas", c)
			}
			b.channels = append(b.channels, c)
		}
	}
	b.dispatch = func(ctx context.Context, in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("irc: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(ctx, in, reply)
	}
	return b, nil
}

// ValidNick is a shape check for IRC nicks (RFC 2812 plus common
// extensions): no spaces, no leading digit or '-', at most 32 bytes.
func ValidNick(n string) bool {
	if n == "" || len(n) > 32 {
		return false
	}
	for i, r := range n {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case strings.ContainsRune("[]\\`_^{|}", r):
		case (r >= '0' && r <= '9') || r == '-':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// ValidChannel reports whether c looks like a joinable channel name.
func ValidChannel(c string) bool {
	if len(c) < 2 || len(c) > 64 || (c[0] != '#' && c[0] != '&') {
		return false
	}
	return !strings.ContainsAny(c, " ,\x07\r\n\x00")
}

func isLoopback(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// casefold applies the rfc1459 case mapping most networks use.
func casefold(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z':
			return r + 32
		case r == '[':
			return '{'
		case r == ']':
			return '}'
		case r == '\\':
			return '|'
		case r == '~':
			return '^'
		}
		return r
	}, s)
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "irc" }

// Healthy reports whether the bot is connected and registered.
func (b *Bot) Healthy() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn != nil && b.registered
}

// Notify sends an unsolicited message to a channel ("#ops") or nick.
func (b *Bot) Notify(_ context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	if !ValidChannel(target) && !ValidNick(target) {
		return fmt.Errorf("irc: notify: invalid target %q", target)
	}
	return b.sendText(target, "", text)
}

// Run connects and reconnects with exponential backoff until ctx ends.
func (b *Bot) Run(ctx context.Context) error {
	for {
		err := b.session(ctx)
		b.setConn(nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := b.nextBackoff()
		b.Logger.Printf("irc: %v; reconnecting in %v", err, delay)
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

func (b *Bot) setConn(c *conn) {
	b.mu.Lock()
	b.conn = c
	b.registered = false
	b.mu.Unlock()
}

func (b *Bot) setRegistered() {
	b.mu.Lock()
	b.registered = true
	b.failures = 0
	b.mu.Unlock()
}

func (b *Bot) currentConn() *conn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn
}

// conn is one live connection: a direct writer for protocol lines and a
// paced queue for PRIVMSG lines.
type conn struct {
	nc    net.Conn
	wmu   sync.Mutex
	queue chan string
	done  chan struct{}
	once  sync.Once

	nickMu sync.Mutex
	nick   string
}

func (c *conn) writeNow(line string) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.nc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err := io.WriteString(c.nc, line+"\r\n")
	return err
}

func (c *conn) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.nc.Close()
	})
}

func (c *conn) currentNick() string {
	c.nickMu.Lock()
	defer c.nickMu.Unlock()
	return c.nick
}

func (c *conn) setNick(n string) {
	c.nickMu.Lock()
	c.nick = n
	c.nickMu.Unlock()
}

// pump writes queued lines at most one per interval.
func (c *conn) pump(interval time.Duration, logger *log.Logger) {
	var last time.Time
	for {
		select {
		case <-c.done:
			return
		case line := <-c.queue:
			if wait := interval - time.Since(last); !last.IsZero() && wait > 0 {
				select {
				case <-c.done:
					return
				case <-time.After(wait):
				}
			}
			if err := c.writeNow(line); err != nil {
				logger.Printf("irc: write: %v", err)
				c.close()
				return
			}
			last = time.Now()
		}
	}
}

func (b *Bot) dial(ctx context.Context) (net.Conn, error) {
	addr := net.JoinHostPort(b.cfg.Server, strconv.Itoa(b.cfg.Port))
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 60 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}
	if !b.cfg.TLS {
		return raw, nil
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if b.cfg.TLSConfig != nil {
		tc = b.cfg.TLSConfig.Clone()
	}
	if tc.ServerName == "" {
		tc.ServerName = b.cfg.Server
	}
	conn := tls.Client(raw, tc)
	hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := conn.HandshakeContext(hctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("tls %s: %w", addr, err)
	}
	return conn, nil
}

// regState tracks capability negotiation and SASL during registration.
type regState struct {
	caps       map[string]bool
	capDone    bool
	saslTried  bool
	saslOK     bool
	registered bool
	nickTries  int
}

// session runs one connection until it fails or ctx ends.
func (b *Bot) session(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("irc: panic in session: %v", r)
		}
	}()
	nc, err := b.dial(ctx)
	if err != nil {
		return err
	}
	c := &conn{nc: nc, queue: make(chan string, sendQueueSize), done: make(chan struct{}), nick: b.cfg.Nick}
	defer c.close()
	stop := context.AfterFunc(ctx, c.close)
	defer stop()
	b.setConn(c)
	go c.pump(b.cfg.LineInterval, b.Logger)

	user := b.cfg.Nick
	if b.cfg.SASLUser != "" {
		user = b.cfg.SASLUser
	}
	for _, l := range []string{
		"CAP LS 302",
		"NICK " + b.cfg.Nick,
		"USER " + sanitizeUser(user) + " 0 * :Overkill",
	} {
		if err := c.writeNow(l); err != nil {
			return fmt.Errorf("register: %w", err)
		}
	}

	// Keepalive: PING when quiet; a read deadline catches dead links.
	go func() {
		t := time.NewTicker(b.cfg.PingInterval)
		defer t.Stop()
		for {
			select {
			case <-c.done:
				return
			case <-t.C:
				_ = c.writeNow("PING :overkill")
			}
		}
	}()

	st := &regState{caps: map[string]bool{}}
	r := bufio.NewReaderSize(nc, 4096)
	for {
		_ = nc.SetReadDeadline(time.Now().Add(b.cfg.PingInterval*2 + 30*time.Second))
		line, err := readLine(r)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read: %w", err)
		}
		m, ok := parseLine(line)
		if !ok {
			continue
		}
		if err := b.handleLine(ctx, c, st, m); err != nil {
			return err
		}
	}
}

func sanitizeUser(u string) string {
	u = strings.Map(func(r rune) rune {
		if r <= ' ' || r == '@' || r == ':' || r > 126 {
			return -1
		}
		return r
	}, u)
	if u == "" {
		u = "overkill"
	}
	if len(u) > 16 {
		u = u[:16]
	}
	return u
}

// readLine reads one CRLF/LF-terminated line, refusing absurd lengths.
func readLine(r *bufio.Reader) (string, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return "", err
		}
		buf = append(buf, chunk...)
		if len(buf) > maxInboundLine {
			return "", errors.New("line too long")
		}
		if !isPrefix {
			return string(buf), nil
		}
	}
}

func (b *Bot) handleLine(ctx context.Context, c *conn, st *regState, m message) error {
	switch m.command {
	case "PING":
		return c.writeNow("PONG :" + m.param(0))
	case "ERROR":
		return fmt.Errorf("server closed the link: %s", m.param(0))
	case "CAP":
		return b.handleCap(c, st, m)
	case "AUTHENTICATE":
		if m.param(0) == "+" {
			user := b.cfg.SASLUser
			if user == "" {
				user = b.cfg.Nick
			}
			payload := base64.StdEncoding.EncodeToString([]byte(user + "\x00" + user + "\x00" + b.cfg.SASLPassword))
			return sendAuthenticate(c, payload)
		}
	case "903": // RPL_SASLSUCCESS
		st.saslOK = true
		b.Logger.Printf("irc: SASL authentication succeeded")
		return b.endCap(c, st)
	case "902", "904", "905", "906", "907", "908":
		b.Logger.Printf("irc: SASL failed (%s %s); falling back to NickServ", m.command, m.param(len(m.params)-1))
		return b.endCap(c, st)
	case "001": // RPL_WELCOME
		if nick := m.param(0); nick != "" {
			c.setNick(nick)
		}
		st.registered = true
		b.setRegistered()
		if b.cfg.SASLPassword != "" && !st.saslOK {
			id := b.cfg.SASLPassword
			if b.cfg.SASLUser != "" && casefold(b.cfg.SASLUser) != casefold(b.cfg.Nick) {
				id = b.cfg.SASLUser + " " + b.cfg.SASLPassword
			}
			if err := c.writeNow("PRIVMSG NickServ :IDENTIFY " + id); err != nil {
				return err
			}
		}
		for _, line := range joinLines(b.channels) {
			if err := c.writeNow(line); err != nil {
				return err
			}
		}
		b.Logger.Printf("irc: registered as %s on %s", c.currentNick(), b.cfg.Server)
	case "433", "432": // nick in use / erroneous
		if !st.registered {
			st.nickTries++
			if st.nickTries > 5 {
				return fmt.Errorf("nick %q unavailable", b.cfg.Nick)
			}
			next := b.cfg.Nick + strings.Repeat("_", st.nickTries)
			if len(next) > 30 {
				next = next[:30]
			}
			c.setNick(next)
			return c.writeNow("NICK " + next)
		}
	case "NICK":
		if casefold(m.nick()) == casefold(c.currentNick()) {
			c.setNick(m.param(0))
		}
	case "KICK":
		if casefold(m.param(1)) == casefold(c.currentNick()) {
			b.Logger.Printf("irc: kicked from %s by %s", m.param(0), m.nick())
		}
	case "PRIVMSG":
		b.handlePrivmsg(ctx, c, m)
	}
	return nil
}

func (b *Bot) handleCap(c *conn, st *regState, m message) error {
	if len(m.params) < 2 {
		return nil
	}
	sub := strings.ToUpper(m.params[1])
	switch sub {
	case "LS":
		// "CAP * LS * :caps" marks a continuation line.
		more := len(m.params) >= 4 && m.params[2] == "*"
		for _, cp := range strings.Fields(m.params[len(m.params)-1]) {
			name := cp
			if i := strings.IndexByte(cp, '='); i >= 0 {
				name = cp[:i]
			}
			st.caps[strings.ToLower(name)] = true
		}
		if more || st.capDone {
			return nil
		}
		if st.caps["sasl"] && b.cfg.SASLPassword != "" && !st.saslTried {
			st.saslTried = true
			return c.writeNow("CAP REQ :sasl")
		}
		return b.endCap(c, st)
	case "ACK":
		if strings.Contains(" "+strings.ToLower(m.params[len(m.params)-1])+" ", " sasl ") {
			return c.writeNow("AUTHENTICATE PLAIN")
		}
		return b.endCap(c, st)
	case "NAK":
		b.Logger.Printf("irc: server refused SASL capability; falling back to NickServ")
		return b.endCap(c, st)
	}
	return nil
}

func (b *Bot) endCap(c *conn, st *regState) error {
	if st.capDone {
		return nil
	}
	st.capDone = true
	return c.writeNow("CAP END")
}

// sendAuthenticate splits a SASL payload into 400-byte AUTHENTICATE lines
// (IRCv3 SASL 3.1); a payload that is an exact multiple of 400 ends with
// "AUTHENTICATE +".
func sendAuthenticate(c *conn, payload string) error {
	for len(payload) >= 400 {
		if err := c.writeNow("AUTHENTICATE " + payload[:400]); err != nil {
			return err
		}
		payload = payload[400:]
	}
	if payload == "" {
		payload = "+"
	}
	return c.writeNow("AUTHENTICATE " + payload)
}

// joinLines groups channels into JOIN commands under 400 bytes each.
func joinLines(chans []string) []string {
	var out []string
	cur := ""
	for _, ch := range chans {
		if cur != "" && len(cur)+1+len(ch) > 400 {
			out = append(out, "JOIN "+cur)
			cur = ""
		}
		if cur != "" {
			cur += ","
		}
		cur += ch
	}
	if cur != "" {
		out = append(out, "JOIN "+cur)
	}
	return out
}

func (b *Bot) handlePrivmsg(ctx context.Context, c *conn, m message) {
	from := m.nick()
	target, text := m.param(0), m.param(1)
	me := c.currentNick()
	if from == "" || target == "" || casefold(from) == casefold(me) {
		return
	}
	if strings.HasPrefix(text, "\x01") {
		return // CTCP (VERSION, PING, ACTION, ...) is ignored
	}
	if len(b.allowed) > 0 && !b.allowed[casefold(from)] {
		b.Logger.Printf("irc: ignored message from unlisted nick %s", from)
		return
	}
	text = stripFormatting(text)
	direct := casefold(target) == casefold(me)
	if !direct {
		mentioned, rest := mentionOf(text, me)
		if b.cfg.RequireMention && !mentioned {
			return
		}
		if mentioned {
			text = rest
		}
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	in := gateway.Inbound{
		Channel:  "irc",
		From:     from,
		Text:     text,
		IsDirect: direct,
	}
	reply := &ircReply{bot: b}
	if direct {
		in.ChatKey = "irc:" + casefold(from)
		reply.target = from
	} else {
		in.ChatKey = "irc:" + casefold(target)
		reply.target = target
		reply.prefix = from + ": "
	}
	b.dispatch(ctx, in, reply)
}

// mentionOf reports whether text addresses nick ("nick: hi", "nick, hi",
// "@nick hi") or mentions it as a whole word, and returns the text with a
// leading address removed.
func mentionOf(text, nick string) (bool, string) {
	t := strings.TrimSpace(text)
	low, n := casefold(t), casefold(nick)
	lead := strings.TrimPrefix(low, "@")
	off := len(low) - len(lead)
	if strings.HasPrefix(lead, n) {
		after := t[off+len(n):]
		if after == "" {
			return true, ""
		}
		switch after[0] {
		case ':', ',', ' ', ';':
			return true, strings.TrimLeft(after, ":,; ")
		}
	}
	for i := 0; ; {
		j := strings.Index(low[i:], n)
		if j < 0 {
			return false, text
		}
		j += i
		if (j == 0 || !isNickChar(low[j-1])) && (j+len(n) == len(low) || !isNickChar(low[j+len(n)])) {
			return true, text
		}
		i = j + 1
	}
}

func isNickChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		strings.IndexByte("[]\\`_^{|}-", c) >= 0
}

// stripFormatting removes mIRC colour/bold/italic/underline/reset codes.
func stripFormatting(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case 0x02, 0x0f, 0x11, 0x16, 0x1d, 0x1e, 0x1f:
			continue
		case 0x03: // ^C[fg[,bg]]
			j := i + 1
			for k := 0; k < 2 && j < len(s) && s[j] >= '0' && s[j] <= '9'; k++ {
				j++
			}
			if j < len(s)-1 && s[j] == ',' && s[j+1] >= '0' && s[j+1] <= '9' {
				j += 2
				if j < len(s) && s[j] >= '0' && s[j] <= '9' {
					j++
				}
			}
			i = j - 1
			continue
		case 0x04: // hex colour ^D[RRGGBB[,RRGGBB]]
			j := i + 1
			for k := 0; k < 6 && j < len(s) && isHex(s[j]); k++ {
				j++
			}
			i = j - 1
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// sendText queues text for target as paced PRIVMSG lines.
func (b *Bot) sendText(target, prefix, text string) error {
	c := b.currentConn()
	if c == nil || !b.Healthy() {
		return errors.New("irc: not connected")
	}
	lines := SplitLines(text, prefix, b.cfg.MaxLineBytes, b.cfg.MaxReplyLines)
	for _, l := range lines {
		select {
		case c.queue <- "PRIVMSG " + target + " :" + l:
		case <-c.done:
			return errors.New("irc: connection closed while sending")
		default:
			return errors.New("irc: send queue full")
		}
	}
	return nil
}

// SplitLines turns text into IRC-safe lines: no CR/LF/NUL, each at most
// maxBytes bytes (split at a space or rune boundary), the first prefixed
// with prefix, empty lines dropped, and at most maxLines lines (the last
// one replaced by a note on how many were left out).
func SplitLines(text, prefix string, maxBytes, maxLines int) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.ReplaceAll(text, "\x00", "")
	var out []string
	first := true
	for _, raw := range strings.Split(text, "\n") {
		raw = strings.TrimRight(raw, " \t")
		if strings.TrimSpace(raw) == "" {
			continue
		}
		for raw != "" {
			p := ""
			if first {
				p = prefix
			}
			budget := maxBytes - len(p)
			if budget < 16 {
				budget = 16
			}
			head, tail := splitAt(raw, budget)
			out = append(out, p+head)
			first = false
			raw = tail
		}
	}
	if len(out) == 0 {
		return []string{prefix + "(no output)"}
	}
	if maxLines > 0 && len(out) > maxLines {
		cut := len(out) - (maxLines - 1)
		out = append(out[:maxLines-1], fmt.Sprintf("… (%d more lines not shown)", cut))
	}
	return out
}

// splitAt cuts s to at most n bytes, preferring the last space in the
// final quarter, never splitting a UTF-8 rune.
func splitAt(s string, n int) (string, string) {
	if len(s) <= n {
		return s, ""
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if sp := strings.LastIndexByte(s[:cut], ' '); sp > n*3/4 {
		return s[:sp], strings.TrimLeft(s[sp:], " ")
	}
	return s[:cut], s[cut:]
}

// ircReply maps gateway.Reply onto PRIVMSG lines to one target.
type ircReply struct {
	bot    *Bot
	target string
	prefix string // "nick: " in channels
}

func (r *ircReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	// IRC cannot edit messages; Final delivers the answer.
	return "irc", nil
}

func (r *ircReply) Update(context.Context, string, string) error { return nil }

func (r *ircReply) Final(_ context.Context, _ string, text string) error {
	err := r.bot.sendText(r.target, r.prefix, text)
	if err != nil {
		r.bot.Logger.Printf("irc: reply to %s failed: %v", r.target, err)
	}
	return err
}

func (r *ircReply) Error(ctx context.Context, h string, err error) error {
	return r.Final(ctx, h, "Error: "+err.Error())
}

func (r *ircReply) StartTyping() (stop func()) { return func() {} }

// message is one parsed IRC protocol line.
type message struct {
	tags    string
	prefix  string
	command string
	params  []string
}

func (m message) param(i int) string {
	if i < 0 || i >= len(m.params) {
		return ""
	}
	return m.params[i]
}

// nick returns the nick part of a "nick!user@host" prefix.
func (m message) nick() string {
	p := m.prefix
	if i := strings.IndexAny(p, "!@"); i >= 0 {
		p = p[:i]
	}
	return p
}

// parseLine parses "[@tags] [:prefix] COMMAND params... [:trailing]".
func parseLine(line string) (message, bool) {
	var m message
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "@") {
		i := strings.IndexByte(line, ' ')
		if i < 0 {
			return m, false
		}
		m.tags, line = line[1:i], strings.TrimLeft(line[i:], " ")
	}
	if strings.HasPrefix(line, ":") {
		i := strings.IndexByte(line, ' ')
		if i < 0 {
			return m, false
		}
		m.prefix, line = line[1:i], strings.TrimLeft(line[i:], " ")
	}
	for line != "" {
		if strings.HasPrefix(line, ":") && m.command != "" {
			m.params = append(m.params, line[1:])
			break
		}
		i := strings.IndexByte(line, ' ')
		var tok string
		if i < 0 {
			tok, line = line, ""
		} else {
			tok, line = line[:i], strings.TrimLeft(line[i:], " ")
		}
		if m.command == "" {
			m.command = strings.ToUpper(tok)
		} else {
			m.params = append(m.params, tok)
		}
	}
	return m, m.command != ""
}
