// Package email implements an email messaging gateway: it watches an IMAP
// folder for mail from allowed senders and answers over SMTP.
//
// Receive: the bot logs in over IMAP (implicit TLS, STARTTLS, or plaintext
// to loopback only), selects the folder, and handles UNSEEN messages with a
// UID above the last one it handled. It waits for new mail with IDLE when
// the server supports it and otherwise polls every PollInterval. Each
// handled (or rejected) message is marked \Seen and its UID is recorded in
// a state file, so restarts never reprocess mail.
//
// Security: a From header is trivially forged, so a message is only
// handed to the agent when its single From address is on AllowedSenders
// and, with RequireAuth, the receiving server's topmost
// Authentication-Results header shows dmarc=pass, dkim=pass for the From
// domain, or spf=pass for the From domain (see checkAuth). Rejected mail
// is marked \Seen with one log line and never answered (replying to
// unknown senders creates backscatter). Auto-replies, bulk mail and this
// gateway's own replies are skipped the same way.
//
// Send: email cannot edit a message, so PostInitial and Update are
// no-ops and Final sends one text/plain reply threaded with In-Reply-To
// and References.
package email

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

var (
	_ gateway.Channel       = (*Bot)(nil)
	_ gateway.Notifier      = (*Bot)(nil)
	_ gateway.HealthChecker = (*Bot)(nil)
)

const (
	// maxMessageBytes skips messages larger than this (marked \Seen, logged).
	maxMessageBytes = 30 * 1024 * 1024
	// backlogWindow: on the first run for a mailbox (or after UIDVALIDITY
	// changes) only unread mail received within this window is handled, so
	// enabling the gateway does not feed an old unread backlog to the agent.
	backlogWindow = 15 * time.Minute
	minBackoff    = 5 * time.Second
	maxBackoff    = 10 * time.Minute
)

// Config is the resolved gateway configuration (the cmd layer converts
// [gateways.email] into this).
type Config struct {
	IMAPHost string
	IMAPPort int
	IMAPTLS  string // "tls" | "starttls" | "none" (loopback only)
	SMTPHost string
	SMTPPort int
	SMTPTLS  string // "starttls" | "tls" | "none" (loopback only)
	Username string
	Password string
	// FromAddress is the reply sender; empty means Username.
	FromAddress string
	// AllowedSenders holds addresses ("me@example.com") and domains
	// ("@example.com"). It must not be empty.
	AllowedSenders []string
	Folder         string        // empty means "INBOX"
	PollInterval   time.Duration // <= 0 means 60s
	RequireAuth    bool
	// StatePath is the JSON file that records the last handled UID.
	StatePath string
	// MaxTextLen caps inbound text (0 = no extra cap; the dispatcher has
	// its own). MaxImageBytes caps the combined image size per message.
	MaxTextLen    int
	MaxImageBytes int
	// TLSConfig overrides the TLS settings for IMAP and SMTP (tests,
	// private CAs). Nil uses the system roots.
	TLSConfig *tls.Config
}

// Bot implements gateway.Channel for email.
type Bot struct {
	cfg        Config
	Dispatcher *gateway.Dispatcher
	Logger     *log.Logger

	allowed allowList
	sender  *smtpSender
	state   *stateStore
	key     string // state key for this account + folder

	// dispatch hands an accepted message to the dispatcher. Tests may
	// replace it; the default runs Dispatcher.Handle in a goroutine.
	dispatch func(ctx context.Context, in gateway.Inbound, reply gateway.Reply)

	healthMu  sync.Mutex
	connected bool
	failures  int
}

// NewBot validates cfg and returns a Bot. It refuses an empty allowlist and
// plaintext connections to non-loopback hosts.
func NewBot(cfg Config, d *gateway.Dispatcher) (*Bot, error) {
	cfg.IMAPHost = strings.TrimSpace(cfg.IMAPHost)
	cfg.SMTPHost = strings.TrimSpace(cfg.SMTPHost)
	cfg.IMAPTLS = strings.ToLower(strings.TrimSpace(cfg.IMAPTLS))
	cfg.SMTPTLS = strings.ToLower(strings.TrimSpace(cfg.SMTPTLS))
	if cfg.IMAPTLS == "" {
		cfg.IMAPTLS = "tls"
	}
	if cfg.SMTPTLS == "" {
		cfg.SMTPTLS = "starttls"
	}
	if cfg.IMAPPort <= 0 {
		cfg.IMAPPort = 993
	}
	if cfg.SMTPPort <= 0 {
		cfg.SMTPPort = 587
	}
	if cfg.FromAddress == "" {
		cfg.FromAddress = cfg.Username
	}
	if cfg.Folder == "" {
		cfg.Folder = "INBOX"
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 60 * time.Second
	}
	switch {
	case cfg.IMAPHost == "":
		return nil, errors.New("email: imap_host is required")
	case cfg.SMTPHost == "":
		return nil, errors.New("email: smtp_host is required")
	case cfg.Username == "" || cfg.Password == "":
		return nil, errors.New("email: username and password are required")
	case !validAddress(cfg.FromAddress):
		return nil, fmt.Errorf("email: from_address %q is not an email address", cfg.FromAddress)
	case cfg.StatePath == "":
		return nil, errors.New("email: state path is required")
	}
	if err := checkTLSMode("imap_tls", cfg.IMAPTLS, cfg.IMAPHost); err != nil {
		return nil, err
	}
	if err := checkTLSMode("smtp_tls", cfg.SMTPTLS, cfg.SMTPHost); err != nil {
		return nil, err
	}
	allowed, err := newAllowList(cfg.AllowedSenders)
	if err != nil {
		return nil, err
	}
	b := &Bot{
		cfg:        cfg,
		Dispatcher: d,
		Logger:     log.New(io.Discard, "", 0),
		allowed:    allowed,
		state:      &stateStore{path: cfg.StatePath},
		key: strings.ToLower(cfg.Username) + "@" + strings.ToLower(cfg.IMAPHost) + ":" +
			strconv.Itoa(cfg.IMAPPort) + "/" + cfg.Folder,
		sender: &smtpSender{
			host:      cfg.SMTPHost,
			port:      cfg.SMTPPort,
			mode:      cfg.SMTPTLS,
			username:  cfg.Username,
			password:  cfg.Password,
			from:      cfg.FromAddress,
			tlsConfig: cfg.TLSConfig,
		},
	}
	b.dispatch = func(ctx context.Context, in gateway.Inbound, reply gateway.Reply) {
		if b.Dispatcher == nil {
			b.Logger.Printf("email: no dispatcher; dropping message from %s", in.From)
			return
		}
		go b.Dispatcher.Handle(ctx, in, reply)
	}
	return b, nil
}

func checkTLSMode(key, mode, host string) error {
	switch mode {
	case "tls", "starttls":
		return nil
	case "none":
		if !isLoopback(host) {
			return fmt.Errorf("email: %s = \"none\" is only allowed for localhost/127.0.0.1/::1, not %q", key, host)
		}
		return nil
	}
	return fmt.Errorf("email: %s must be tls, starttls or none, got %q", key, mode)
}

// Name implements gateway.Channel.
func (b *Bot) Name() string { return "email" }

// Healthy reports whether the IMAP session is up.
func (b *Bot) Healthy() bool {
	b.healthMu.Lock()
	defer b.healthMu.Unlock()
	return b.connected
}

// Notify sends an unsolicited email (completion push) to target.
func (b *Bot) Notify(ctx context.Context, target, text string) error {
	target = strings.TrimSpace(target)
	if !validAddress(target) {
		return fmt.Errorf("email: notify: invalid address %q", target)
	}
	subject := strings.TrimSpace(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0])
	if len(subject) > 80 {
		subject = gateway.TruncateMessage(subject, 80)
	}
	if subject == "" {
		subject = "notification"
	}
	// The notify poller allows 10s per send; SMTP with STARTTLS and AUTH
	// can take longer, so delivery gets its own budget.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	return b.sender.send(sctx, outgoing{To: target, Subject: "Overkill: " + subject, Body: text})
}

// Run connects, handles mail, and reconnects with exponential backoff
// (5s doubling to 10 min) until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	for {
		err := b.session(ctx)
		b.setConnected(false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		delay := b.nextBackoff()
		b.Logger.Printf("email: %v; reconnecting in %v", err, delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (b *Bot) nextBackoff() time.Duration {
	b.healthMu.Lock()
	defer b.healthMu.Unlock()
	d := minBackoff
	for i := 0; i < b.failures && d < maxBackoff; i++ {
		d *= 2
	}
	if d > maxBackoff {
		d = maxBackoff
	}
	b.failures++
	return d
}

func (b *Bot) setConnected(v bool) {
	b.healthMu.Lock()
	b.connected = v
	if v {
		b.failures = 0
	}
	b.healthMu.Unlock()
}

// session runs one IMAP connection until an error or ctx cancellation.
func (b *Bot) session(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("email: panic in session: %v", r)
		}
	}()
	newMail := make(chan struct{}, 1)
	c, err := b.dialIMAP(ctx, &imapclient.Options{
		UnilateralDataHandler: &imapclient.UnilateralDataHandler{
			Mailbox: func(data *imapclient.UnilateralDataMailbox) {
				if data.NumMessages != nil {
					select {
					case newMail <- struct{}{}:
					default:
					}
				}
			},
		},
	})
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()

	if err := c.Login(b.cfg.Username, b.cfg.Password).Wait(); err != nil {
		return fmt.Errorf("imap login: %w", err)
	}
	sel, err := c.Select(b.cfg.Folder, nil).Wait()
	if err != nil {
		return fmt.Errorf("imap select %q: %w", b.cfg.Folder, err)
	}

	st, ok, lerr := b.state.load(b.key)
	if lerr != nil {
		b.Logger.Printf("email: %v; starting fresh", lerr)
	}
	var cutoff time.Time
	if !ok || st.UIDValidity != sel.UIDValidity {
		if ok {
			b.Logger.Printf("email: folder %s UIDVALIDITY changed (%d -> %d); handling only recent unread mail", b.cfg.Folder, st.UIDValidity, sel.UIDValidity)
		}
		st = mailboxState{UIDValidity: sel.UIDValidity}
		cutoff = time.Now().Add(-backlogWindow)
	}
	b.setConnected(true)
	b.Logger.Printf("email: watching %s as %s", b.cfg.Folder, b.cfg.Username)

	idle := c.Caps().Has(imap.CapIdle)
	for {
		if err := b.poll(ctx, c, &st, cutoff); err != nil {
			return err
		}
		cutoff = time.Time{}
		b.setConnected(true)
		if err := b.wait(ctx, c, idle, newMail); err != nil {
			return err
		}
	}
}

// wait blocks until new mail is announced, PollInterval elapses, or ctx is
// cancelled. With IDLE the server pushes EXISTS updates; IDLE is still
// re-issued every PollInterval so a silently dead connection is noticed.
func (b *Bot) wait(ctx context.Context, c *imapclient.Client, idle bool, newMail <-chan struct{}) error {
	timer := time.NewTimer(b.cfg.PollInterval)
	defer timer.Stop()
	if !idle {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	cmd, err := c.Idle()
	if err != nil {
		return fmt.Errorf("imap idle: %w", err)
	}
	select {
	case <-ctx.Done():
	case <-timer.C:
	case <-newMail:
	}
	if err := cmd.Close(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("imap idle: %w", err)
	}
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("imap idle: %w", err)
	}
	return ctx.Err()
}

// poll handles every UNSEEN message with a UID above st.LastUID, in UID
// order. When cutoff is set, unread mail received before it is left alone.
func (b *Bot) poll(ctx context.Context, c *imapclient.Client, st *mailboxState, cutoff time.Time) error {
	crit := &imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}
	if st.LastUID > 0 {
		var set imap.UIDSet
		set.AddRange(imap.UID(st.LastUID+1), 0)
		crit.UID = []imap.UIDSet{set}
	}
	data, err := c.UIDSearch(crit, nil).Wait()
	if err != nil {
		return fmt.Errorf("imap search: %w", err)
	}
	var uids []imap.UID
	for _, u := range data.AllUIDs() {
		// "n:*" always matches the highest UID, even below n.
		if uint32(u) > st.LastUID {
			uids = append(uids, u)
		}
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	skippedOld := 0
	for _, uid := range uids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		meta, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{
			UID: true, RFC822Size: true, InternalDate: true,
		}).Collect()
		if err != nil {
			return fmt.Errorf("imap fetch: %w", err)
		}
		seen := false
		switch {
		case len(meta) == 0:
			// Expunged meanwhile.
		case !cutoff.IsZero() && !meta[0].InternalDate.IsZero() && meta[0].InternalDate.Before(cutoff):
			skippedOld++
		case meta[0].RFC822Size > maxMessageBytes:
			b.Logger.Printf("email: uid %d is %d bytes (limit %d); marked seen without handling", uid, meta[0].RFC822Size, maxMessageBytes)
			seen = true
		default:
			section := &imap.FetchItemBodySection{Peek: true}
			msgs, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{
				UID: true, BodySection: []*imap.FetchItemBodySection{section},
			}).Collect()
			if err != nil {
				return fmt.Errorf("imap fetch body: %w", err)
			}
			if len(msgs) > 0 {
				b.handleRaw(ctx, uint32(uid), msgs[0].FindBodySection(section))
			}
			seen = true
		}
		// Record progress before flagging, so a connection drop between
		// the two never hands the same message to the agent twice.
		st.LastUID = uint32(uid)
		if err := b.state.save(b.key, *st); err != nil {
			b.Logger.Printf("email: save state: %v", err)
		}
		if seen {
			if err := markSeen(c, uid); err != nil {
				return err
			}
		}
	}
	if skippedOld > 0 {
		b.Logger.Printf("email: first run for %s: left %d older unread message(s) alone", b.cfg.Folder, skippedOld)
	}
	return nil
}

func markSeen(c *imapclient.Client, uid imap.UID) error {
	err := c.Store(imap.UIDSetNum(uid), &imap.StoreFlags{
		Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen},
	}, nil).Close()
	if err != nil {
		return fmt.Errorf("imap store \\Seen: %w", err)
	}
	return nil
}

// handleRaw applies the sender and authentication checks and dispatches
// accepted mail. It never panics and never replies to rejected mail.
func (b *Bot) handleRaw(ctx context.Context, uid uint32, raw []byte) {
	defer func() {
		if r := recover(); r != nil {
			b.Logger.Printf("email: uid %d: panic while handling: %v", uid, r)
		}
	}()
	if len(raw) == 0 {
		b.Logger.Printf("email: uid %d: empty message; skipped", uid)
		return
	}
	pm, err := parseMessage(raw, b.cfg.MaxImageBytes)
	if err != nil {
		b.Logger.Printf("email: uid %d: unparseable message (%v); skipped", uid, err)
		return
	}
	in, ok := b.accept(uid, pm)
	if !ok {
		return
	}
	reply := &emailReply{
		bot:     b,
		to:      pm.FromAddr,
		subject: replySubject(pm.Subject),
		inReply: pm.MessageID,
	}
	reply.references = append(reply.references, pm.References...)
	if len(reply.references) == 0 && len(pm.InReplyTo) > 0 {
		reply.references = append(reply.references, pm.InReplyTo...)
	}
	if pm.MessageID != "" {
		reply.references = append(reply.references, pm.MessageID)
	}
	b.dispatch(ctx, in, reply)
}

// accept decides whether pm may reach the agent and builds the Inbound.
// Each rejection logs exactly one line.
func (b *Bot) accept(uid uint32, pm *parsedMessage) (gateway.Inbound, bool) {
	switch {
	case pm.FromCount != 1 || pm.From == "":
		b.Logger.Printf("email: uid %d: ignored (no single From address)", uid)
		return gateway.Inbound{}, false
	case !b.allowed.match(pm.From):
		b.Logger.Printf("email: uid %d: ignored message from unlisted sender %s", uid, pm.From)
		return gateway.Inbound{}, false
	case pm.AutoGenerated:
		b.Logger.Printf("email: uid %d: ignored automatic/bulk message from %s", uid, pm.From)
		return gateway.Inbound{}, false
	}
	if b.cfg.RequireAuth {
		if ok, why := checkAuth(pm.AuthResults, pm.FromDomain); !ok {
			b.Logger.Printf("email: uid %d: ignored unauthenticated message claiming %s: %s", uid, pm.From, why)
			return gateway.Inbound{}, false
		}
	}
	text := pm.Text
	// A new thread often carries the request in the subject. Include it
	// unless the body is a slash command or $shell shortcut, which must
	// stay at the start of the text.
	if subj := strings.TrimSpace(pm.Subject); subj != "" && !pm.isReply() {
		switch {
		case text == "":
			text = subj
		case !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "$"):
			text = "Subject: " + subj + "\n\n" + text
		}
	}
	if b.cfg.MaxTextLen > 0 && len(text) > b.cfg.MaxTextLen {
		text = gateway.TruncateMessage(text, b.cfg.MaxTextLen)
	}
	if strings.TrimSpace(text) == "" && len(pm.Images) == 0 {
		b.Logger.Printf("email: uid %d: ignored empty message from %s", uid, pm.From)
		return gateway.Inbound{}, false
	}
	return gateway.Inbound{
		Channel:  "email",
		ChatKey:  "email:" + pm.From,
		Thread:   pm.threadRoot(),
		From:     pm.From,
		Text:     text,
		Images:   pm.Images,
		IsDirect: true,
	}, true
}

// dialIMAP connects according to cfg.IMAPTLS. Every read and write gets a
// deadline so a dead connection fails instead of hanging.
func (b *Bot) dialIMAP(ctx context.Context, opts *imapclient.Options) (*imapclient.Client, error) {
	addr := net.JoinHostPort(b.cfg.IMAPHost, strconv.Itoa(b.cfg.IMAPPort))
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	raw, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("imap dial: %w", err)
	}
	conn := &deadlineConn{Conn: raw, read: b.cfg.PollInterval + 2*time.Minute, write: time.Minute}
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12}
	if b.cfg.TLSConfig != nil {
		tlsConf = b.cfg.TLSConfig.Clone()
	}
	if tlsConf.ServerName == "" {
		tlsConf.ServerName = b.cfg.IMAPHost
	}
	switch b.cfg.IMAPTLS {
	case "tls":
		if tlsConf.NextProtos == nil {
			tlsConf.NextProtos = []string{"imap"}
		}
		tc := tls.Client(conn, tlsConf)
		hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			_ = raw.Close()
			return nil, fmt.Errorf("imap tls: %w", err)
		}
		return imapclient.New(tc, opts), nil
	case "starttls":
		o := *opts
		o.TLSConfig = tlsConf
		c, err := imapclient.NewStartTLS(conn, &o)
		if err != nil {
			return nil, fmt.Errorf("imap starttls: %w", err)
		}
		return c, nil
	default: // "none", loopback only (checked in NewBot)
		return imapclient.New(conn, opts), nil
	}
}

// deadlineConn refreshes the read/write deadline before every operation.
type deadlineConn struct {
	net.Conn
	read, write time.Duration
}

func (c *deadlineConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.read))
	return c.Conn.Read(p)
}

func (c *deadlineConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.write))
	return c.Conn.Write(p)
}

// allowList matches lower-cased sender addresses against exact addresses
// and "@domain" entries (exact domain, no subdomains).
type allowList struct {
	addrs   map[string]bool
	domains map[string]bool
}

func newAllowList(entries []string) (allowList, error) {
	a := allowList{addrs: map[string]bool{}, domains: map[string]bool{}}
	for _, e := range entries {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if strings.HasPrefix(e, "@") {
			d := strings.TrimSuffix(e[1:], ".")
			if d == "" || strings.Contains(d, "@") || !strings.Contains(d, ".") {
				return a, fmt.Errorf("email: allowed_senders entry %q is not an address or @domain", e)
			}
			a.domains[d] = true
			continue
		}
		if !validAddress(e) {
			return a, fmt.Errorf("email: allowed_senders entry %q is not an address or @domain", e)
		}
		a.addrs[e] = true
	}
	if len(a.addrs) == 0 && len(a.domains) == 0 {
		return a, errors.New("email: allowed_senders is empty; refusing to start (list the addresses or @domains allowed to drive the agent)")
	}
	return a, nil
}

func (a allowList) match(addr string) bool {
	addr = strings.ToLower(strings.TrimSpace(addr))
	if a.addrs[addr] {
		return true
	}
	if at := strings.LastIndexByte(addr, '@'); at > 0 {
		return a.domains[strings.TrimSuffix(addr[at+1:], ".")]
	}
	return false
}

// emailReply maps gateway.Reply onto one SMTP reply per Final/Error.
type emailReply struct {
	bot        *Bot
	to         string
	subject    string
	inReply    string
	references []string
}

func (r *emailReply) PostInitial(context.Context, gateway.Inbound, string) (string, error) {
	// Email cannot be edited, so no placeholder is sent; Final delivers.
	return "email", nil
}

func (r *emailReply) Update(context.Context, string, string) error { return nil }

func (r *emailReply) Final(ctx context.Context, _ string, text string) error {
	return r.send(ctx, text)
}

func (r *emailReply) Error(ctx context.Context, _ string, err error) error {
	return r.send(ctx, "Error: "+err.Error())
}

func (r *emailReply) StartTyping() (stop func()) { return func() {} }

func (r *emailReply) send(ctx context.Context, text string) error {
	// The dispatcher's Final context is short (10s); SMTP with STARTTLS,
	// AUTH and retries can take longer, so delivery gets its own 90s budget
	// detached from the caller's deadline.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	err := r.bot.sender.send(sctx, outgoing{
		To:         r.to,
		Subject:    r.subject,
		InReplyTo:  r.inReply,
		References: r.references,
		Body:       text,
	})
	if err != nil {
		r.bot.Logger.Printf("email: reply to %s failed: %v", strings.ToLower(r.to), err)
	}
	return err
}
