package email

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"log"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-message/mail"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

const (
	botUser = "bot@example.com"
	botPass = "bot-password"
	owner   = "alice@example.com"
)

// ── fake agent ──────────────────────────────────────────────────────────

type fakeAgent struct {
	mu        sync.Mutex
	sessionID string
	inputs    []string
	reply     string
}

func (f *fakeAgent) SessionID() string { f.mu.Lock(); defer f.mu.Unlock(); return f.sessionID }
func (f *fakeAgent) SetSessionID(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessionID = id
}
func (f *fakeAgent) Stream(_ context.Context, in string) (<-chan agent.StreamEvent, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, in)
	reply := f.reply
	f.mu.Unlock()
	ch := make(chan agent.StreamEvent, 2)
	ch <- agent.StreamEvent{Type: agent.EventToken, Content: reply}
	close(ch)
	return ch, nil
}
func (f *fakeAgent) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.inputs...)
}
func (f *fakeAgent) EStop()                                    {}
func (f *fakeAgent) Interrupt()                                {}
func (f *fakeAgent) SetQuestionFunc(agent.QuestionFunc)        {}
func (f *fakeAgent) Undo() (string, error)                     { return "", nil }
func (f *fakeAgent) Retry(context.Context) (string, error)     { return "", nil }
func (f *fakeAgent) Steer(string) string                       { return "" }
func (f *fakeAgent) Fork(string) (string, error)               { return "", nil }
func (f *fakeAgent) Snapshot(string) (string, error)           { return "", nil }
func (f *fakeAgent) Rollback(int) (string, error)              { return "", nil }
func (f *fakeAgent) Snapshots() (string, error)                { return "", nil }
func (f *fakeAgent) SetGoal(context.Context, string) error     { return nil }
func (f *fakeAgent) GetGoal(context.Context) (string, error)   { return "", nil }
func (f *fakeAgent) PauseGoal(context.Context) error           { return nil }
func (f *fakeAgent) ResumeGoal(context.Context) error          { return nil }
func (f *fakeAgent) ClearGoal(context.Context) error           { return nil }
func (f *fakeAgent) ExportHistory(path string) (string, error) { return path, nil }
func (f *fakeAgent) SetThinkingLevel(string)                   {}
func (f *fakeAgent) ThinkingLevel() string                     { return "off" }
func (f *fakeAgent) Mode() string                              { return "build" }
func (f *fakeAgent) IsBusy() bool                              { return false }
func (f *fakeAgent) Compact(context.Context) (*agent.CompactResult, error) {
	return &agent.CompactResult{}, nil
}

// ── tiny SMTP server (EHLO/AUTH PLAIN/MAIL/RCPT/DATA/QUIT, no TLS) ─────

type smtpMsg struct {
	From string
	To   []string
	Auth string // username from AUTH PLAIN
	Data []byte
}

type smtpServer struct {
	ln   net.Listener
	mu   sync.Mutex
	msgs []smtpMsg
}

func startSMTP(t *testing.T) *smtpServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &smtpServer{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *smtpServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *smtpServer) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	r := textproto.NewReader(bufio.NewReader(c))
	w := bufio.NewWriter(c)
	reply := func(line string) {
		_, _ = w.WriteString(line + "\r\n")
		_ = w.Flush()
	}
	reply("220 localhost ESMTP test")
	var cur smtpMsg
	var auth string
	for {
		line, err := r.ReadLine()
		if err != nil {
			return
		}
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch verb {
		case "EHLO", "HELO":
			_, _ = w.WriteString("250-localhost\r\n250-8BITMIME\r\n250 AUTH PLAIN\r\n")
			_ = w.Flush()
		case "AUTH":
			parts := strings.Fields(line)
			if len(parts) < 2 || strings.ToUpper(parts[1]) != "PLAIN" {
				reply("504 unsupported")
				continue
			}
			resp := ""
			if len(parts) >= 3 {
				resp = parts[2]
			} else {
				reply("334 ")
				if resp, err = r.ReadLine(); err != nil {
					return
				}
			}
			dec, err := base64.StdEncoding.DecodeString(resp)
			fields := bytes.Split(dec, []byte{0})
			if err != nil || len(fields) != 3 {
				reply("535 bad auth")
				continue
			}
			auth = string(fields[1])
			reply("235 2.7.0 ok")
		case "MAIL":
			cur = smtpMsg{Auth: auth, From: extractPath(line)}
			reply("250 ok")
		case "RCPT":
			cur.To = append(cur.To, extractPath(line))
			reply("250 ok")
		case "DATA":
			reply("354 go ahead")
			data, err := r.ReadDotBytes()
			if err != nil {
				return
			}
			cur.Data = data
			s.mu.Lock()
			s.msgs = append(s.msgs, cur)
			s.mu.Unlock()
			reply("250 queued")
		case "RSET", "NOOP":
			reply("250 ok")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("502 unknown")
		}
	}
}

func extractPath(line string) string {
	if i := strings.IndexByte(line, '<'); i >= 0 {
		if j := strings.IndexByte(line[i:], '>'); j > 0 {
			return line[i+1 : i+j]
		}
	}
	return ""
}

func (s *smtpServer) messages() []smtpMsg {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]smtpMsg(nil), s.msgs...)
}

func (s *smtpServer) waitN(t *testing.T, n int) []smtpMsg {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m := s.messages(); len(m) >= n {
			return m
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected %d SMTP message(s), got %d", n, len(s.messages()))
	return nil
}

// ── in-memory IMAP server ───────────────────────────────────────────────

type imapHarness struct {
	addr string
}

func startIMAP(t *testing.T) *imapHarness {
	t.Helper()
	return startIMAPWithCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}})
}

func startIMAPWithCaps(t *testing.T, caps imap.CapSet) *imapHarness {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser(botUser, botPass)
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(user)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		InsecureAuth: true,
		Caps:         caps,
		Logger:       log.New(io.Discard, "", 0),
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return &imapHarness{addr: ln.Addr().String()}
}

func (h *imapHarness) port() int {
	_, p, _ := net.SplitHostPort(h.addr)
	n, _ := strconv.Atoi(p)
	return n
}

// client opens a separate session (the test's view of the mailbox).
func (h *imapHarness) client(t *testing.T) *imapclient.Client {
	t.Helper()
	c, err := imapclient.DialInsecure(h.addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Login(botUser, botPass).Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func (h *imapHarness) appendMsg(t *testing.T, raw string, when time.Time) imap.UID {
	t.Helper()
	c := h.client(t)
	cmd := c.Append("INBOX", int64(len(raw)), &imap.AppendOptions{Time: when})
	if _, err := cmd.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := cmd.Wait()
	if err != nil {
		t.Fatal(err)
	}
	return data.UID
}

func (h *imapHarness) seen(t *testing.T, uid imap.UID) bool {
	t.Helper()
	c := h.client(t)
	msgs, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{Flags: true, UID: true}).Collect()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch flags uid %d: %v (%d)", uid, err, len(msgs))
	}
	for _, f := range msgs[0].Flags {
		if f == imap.FlagSeen {
			return true
		}
	}
	return false
}

func (h *imapHarness) waitSeen(t *testing.T, uid imap.UID) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if h.seen(t, uid) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("uid %d never marked \\Seen", uid)
}

func (h *imapHarness) setUnseen(t *testing.T, uid imap.UID) {
	t.Helper()
	c := h.client(t)
	err := c.Store(imap.UIDSetNum(uid), &imap.StoreFlags{Op: imap.StoreFlagsDel, Silent: true, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close()
	if err != nil {
		t.Fatal(err)
	}
}

// ── harness ─────────────────────────────────────────────────────────────

type env struct {
	imap  *imapHarness
	smtp  *smtpServer
	agent *fakeAgent
	dir   string
}

func newEnv(t *testing.T) *env {
	return &env{
		imap:  startIMAP(t),
		smtp:  startSMTP(t),
		agent: &fakeAgent{reply: "Reply from agent: done.\nSecond line = ok."},
		dir:   t.TempDir(),
	}
}

func (e *env) config() Config {
	return Config{
		IMAPHost:       "127.0.0.1",
		IMAPPort:       e.imap.port(),
		IMAPTLS:        "none",
		SMTPHost:       "127.0.0.1",
		SMTPPort:       e.smtp.port(),
		SMTPTLS:        "none",
		Username:       botUser,
		Password:       botPass,
		AllowedSenders: []string{owner, "@corp.test"},
		PollInterval:   200 * time.Millisecond,
		RequireAuth:    true,
		StatePath:      filepath.Join(e.dir, "gateway-email-state.json"),
	}
}

// start runs a bot wired to a real Dispatcher (fake agent behind it) and
// returns a stop function that waits for Run to return.
func (e *env) start(t *testing.T, cfg Config) (stop func()) {
	t.Helper()
	router, err := gateway.NewSessionRouter(filepath.Join(e.dir, "router.json"))
	if err != nil {
		t.Fatal(err)
	}
	disp := gateway.NewDispatcher(e.agent, router)
	disp.UpdateEvery = 10 * time.Millisecond
	bot, err := NewBot(cfg, disp)
	if err != nil {
		t.Fatal(err)
	}
	if testing.Verbose() {
		bot.Logger = log.New(os.Stderr, "[email-test] ", log.Lmicroseconds)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- bot.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Error("bot did not stop")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func buildMail(headers [][2]string, body string) string {
	var b strings.Builder
	for _, h := range headers {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	b.WriteString(strings.ReplaceAll(body, "\n", "\r\n"))
	return b.String()
}

func plainMail(from, subject, msgID, auth string, extra [][2]string, body string) string {
	h := [][2]string{}
	if auth != "" {
		h = append(h, [2]string{"Authentication-Results", auth})
	}
	h = append(h,
		[2]string{"From", from},
		[2]string{"To", botUser},
		[2]string{"Subject", subject},
		[2]string{"Date", time.Now().Format(time.RFC1123Z)},
		[2]string{"Message-ID", "<" + msgID + ">"},
	)
	h = append(h, extra...)
	h = append(h,
		[2]string{"MIME-Version", "1.0"},
		[2]string{"Content-Type", "text/plain; charset=utf-8"},
	)
	return buildMail(h, body)
}

const dmarcPass = "mx.example.net; spf=pass smtp.mailfrom=alice@example.com; dkim=pass header.d=example.com; dmarc=pass (p=reject) header.from=example.com"

func readReply(t *testing.T, m smtpMsg) (*mail.Reader, string) {
	t.Helper()
	r, err := mail.CreateReader(bytes.NewReader(m.Data))
	if err != nil {
		t.Fatalf("reply does not parse: %v\n%s", err, m.Data)
	}
	p, err := r.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(p.Body)
	return r, string(body)
}

// ── end-to-end tests ────────────────────────────────────────────────────

func TestEmailAllowedSenderWithDMARCPassGetsThreadedReply(t *testing.T) {
	e := newEnv(t)
	e.start(t, e.config())

	body := "Please run the tests.\n\n-- \nAlice\n\nOn Mon, Nov 23, 2026 at 9:00 AM Bot <bot@example.com> wrote:\n> old question\n"
	uid := e.imap.appendMsg(t, plainMail("Alice <Alice@Example.com>", "Build status", "m2@example.com", dmarcPass,
		[][2]string{{"In-Reply-To", "<m1@example.com>"}, {"References", "<root@example.com> <m1@example.com>"}}, body), time.Now())

	msgs := e.smtp.waitN(t, 1)
	m := msgs[0]
	if m.From != botUser || len(m.To) != 1 || m.To[0] != "Alice@Example.com" || m.Auth != botUser {
		t.Fatalf("envelope = from %q to %v auth %q", m.From, m.To, m.Auth)
	}
	r, text := readReply(t, m)
	h := r.Header
	if got := h.Get("To"); got != "Alice@Example.com" {
		t.Errorf("To = %q", got)
	}
	if subj, _ := h.Subject(); subj != "Re: Build status" {
		t.Errorf("Subject = %q", subj)
	}
	if got := h.Get("In-Reply-To"); got != "<m2@example.com>" {
		t.Errorf("In-Reply-To = %q", got)
	}
	if refs, _ := h.MsgIDList("References"); strings.Join(refs, " ") != "root@example.com m1@example.com m2@example.com" {
		t.Errorf("References = %v", refs)
	}
	if id, _ := h.MessageID(); !strings.HasSuffix(id, "@example.com") {
		t.Errorf("Message-ID = %q, want the from_address domain", id)
	}
	if h.Get("Date") == "" || h.Get("Auto-Submitted") != "auto-replied" {
		t.Errorf("missing Date or Auto-Submitted: %q %q", h.Get("Date"), h.Get("Auto-Submitted"))
	}
	if ct := h.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cte := h.Get("Content-Transfer-Encoding"); cte != "quoted-printable" {
		t.Errorf("Content-Transfer-Encoding = %q", cte)
	}
	if !strings.Contains(string(m.Data), "=3D") {
		t.Errorf("body not quoted-printable encoded: %s", m.Data)
	}
	if strings.TrimSpace(text) != "Reply from agent: done.\r\nSecond line = ok." && strings.TrimSpace(text) != "Reply from agent: done.\nSecond line = ok." {
		t.Errorf("body = %q", text)
	}
	// Quoted history and the signature never reach the agent; a reply in
	// an existing thread is not prefixed with its subject.
	if got := e.agent.got(); len(got) != 1 || got[0] != "Please run the tests." {
		t.Errorf("agent input = %q", got)
	}
	e.imap.waitSeen(t, uid)

	// A follow-up already prefixed "RE:" keeps its subject as is.
	e.imap.appendMsg(t, plainMail(owner, "RE: Build status", "m3@example.com", dmarcPass,
		[][2]string{{"In-Reply-To", "<m2@example.com>"}, {"References", "<root@example.com> <m2@example.com>"}}, "And deploy."), time.Now())
	msgs = e.smtp.waitN(t, 2)
	r2, _ := readReply(t, msgs[1])
	if subj, _ := r2.Header.Subject(); subj != "RE: Build status" {
		t.Errorf("follow-up Subject = %q", subj)
	}
}

func TestEmailForgedSenderIsIgnoredAndMarkedSeen(t *testing.T) {
	e := newEnv(t)
	e.start(t, e.config())

	// Topmost header (added by the receiving server) says fail; a lower
	// attacker-supplied header claims pass and must not count.
	forged := buildMail([][2]string{
		{"Authentication-Results", "mx.example.net; dmarc=fail (p=reject) header.from=example.com; dkim=fail header.d=example.com; spf=softfail smtp.mailfrom=evil.test"},
		{"Authentication-Results", dmarcPass},
		{"From", owner},
		{"To", botUser},
		{"Subject", "rm -rf"},
		{"Message-ID", "<forged@evil.test>"},
	}, "$ rm -rf /")
	uid := e.imap.appendMsg(t, forged, time.Now())
	noAuth := e.imap.appendMsg(t, plainMail(owner, "no header", "noauth@example.com", "", nil, "hello"), time.Now())
	e.imap.waitSeen(t, uid)
	e.imap.waitSeen(t, noAuth)
	time.Sleep(400 * time.Millisecond)
	if n := len(e.smtp.messages()); n != 0 {
		t.Fatalf("forged mail got %d reply(ies); must never be answered", n)
	}
	if got := e.agent.got(); len(got) != 0 {
		t.Fatalf("forged mail reached the agent: %q", got)
	}
}

func TestEmailUnknownSenderIsIgnored(t *testing.T) {
	e := newEnv(t)
	e.start(t, e.config())
	uid := e.imap.appendMsg(t, plainMail("mallory@evil.test", "hi", "x@evil.test",
		"mx.example.net; dmarc=pass header.from=evil.test", nil, "do things"), time.Now())
	// A subdomain of an allowed @domain is not allowed either.
	sub := e.imap.appendMsg(t, plainMail("eve@sub.corp.test", "hi", "y@sub.corp.test",
		"mx.example.net; dmarc=pass header.from=sub.corp.test", nil, "do things"), time.Now())
	e.imap.waitSeen(t, uid)
	e.imap.waitSeen(t, sub)
	time.Sleep(400 * time.Millisecond)
	if n := len(e.smtp.messages()); n != 0 || len(e.agent.got()) != 0 {
		t.Fatalf("unknown sender handled: %d replies, inputs %q", n, e.agent.got())
	}

	// An allowed @domain sender is accepted.
	e.imap.appendMsg(t, plainMail("bob@corp.test", "Hello", "z@corp.test",
		"mx.example.net; dkim=pass header.i=@corp.test header.s=s1", nil, "status?"), time.Now())
	e.smtp.waitN(t, 1)
	if got := e.agent.got(); len(got) != 1 || got[0] != "Subject: Hello\n\nstatus?" {
		t.Errorf("agent input = %q", got)
	}
}

func TestEmailRequireAuthFalseAcceptsAllowedSenderWithoutHeader(t *testing.T) {
	e := newEnv(t)
	cfg := e.config()
	cfg.RequireAuth = false
	e.start(t, cfg)
	e.imap.appendMsg(t, plainMail(owner, "", "plain@example.com", "", nil, "/help-me please"), time.Now())
	msgs := e.smtp.waitN(t, 1)
	r, _ := readReply(t, msgs[0])
	if subj, _ := r.Header.Subject(); subj != "Re: (no subject)" {
		t.Errorf("Subject = %q", subj)
	}
	// Unknown senders are still refused without require_auth.
	uid := e.imap.appendMsg(t, plainMail("x@evil.test", "s", "e@evil.test", "", nil, "hi"), time.Now())
	e.imap.waitSeen(t, uid)
	time.Sleep(300 * time.Millisecond)
	if n := len(e.smtp.messages()); n != 1 {
		t.Errorf("unknown sender answered without require_auth (%d replies)", n)
	}
}

func TestEmailHTMLOnlyMailBecomesText(t *testing.T) {
	e := newEnv(t)
	e.start(t, e.config())
	html := buildMail([][2]string{
		{"Authentication-Results", dmarcPass},
		{"From", owner},
		{"To", botUser},
		{"Subject", "Report"},
		{"Message-ID", "<html1@example.com>"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/html; charset=utf-8"},
	}, "<html><head><style>p{}</style></head><body><p>Hello <b>there</b>,</p><div>check &amp; fix</div>"+
		"<div class=\"gmail_quote\">On Mon wrote:<blockquote>old</blockquote></div></body></html>")
	e.imap.appendMsg(t, html, time.Now())
	e.smtp.waitN(t, 1)
	if got := e.agent.got(); len(got) != 1 || got[0] != "Subject: Report\n\nHello there,\ncheck & fix" {
		t.Errorf("agent input = %q", got)
	}
}

func TestEmailRestartDoesNotReprocess(t *testing.T) {
	e := newEnv(t)
	stop := e.start(t, e.config())
	a := e.imap.appendMsg(t, plainMail(owner, "one", "a@example.com", dmarcPass, nil, "first"), time.Now())
	e.smtp.waitN(t, 1)
	e.imap.waitSeen(t, a)
	stop()

	state, err := os.ReadFile(filepath.Join(e.dir, "gateway-email-state.json"))
	if err != nil || !strings.Contains(string(state), `"last_uid": `+strconv.Itoa(int(a))) {
		t.Fatalf("state file = %s (%v)", state, err)
	}

	// Mark the handled message unread again: only the state file now
	// keeps the second bot from answering it twice.
	e.imap.setUnseen(t, a)
	e.start(t, e.config())
	b := e.imap.appendMsg(t, plainMail(owner, "two", "b@example.com", dmarcPass, nil, "second"), time.Now())
	e.smtp.waitN(t, 2)
	e.imap.waitSeen(t, b)
	time.Sleep(400 * time.Millisecond)
	if n := len(e.smtp.messages()); n != 2 {
		t.Errorf("replies = %d, want 2", n)
	}
	if got := e.agent.got(); len(got) != 2 || got[0] != "Subject: one\n\nfirst" || got[1] != "Subject: two\n\nsecond" {
		t.Errorf("agent inputs = %q", got)
	}
	if e.imap.seen(t, a) {
		t.Error("restarted bot touched the already-handled message")
	}
}

func TestEmailFirstRunLeavesOldBacklogAlone(t *testing.T) {
	e := newEnv(t)
	old := e.imap.appendMsg(t, plainMail(owner, "old", "old@example.com", dmarcPass, nil, "stale request"), time.Now().Add(-2*time.Hour))
	e.start(t, e.config())
	e.imap.appendMsg(t, plainMail(owner, "new", "new@example.com", dmarcPass, nil, "fresh request"), time.Now())
	e.smtp.waitN(t, 1)
	time.Sleep(300 * time.Millisecond)
	if got := e.agent.got(); len(got) != 1 || !strings.Contains(got[0], "fresh request") {
		t.Errorf("agent inputs = %q", got)
	}
	if e.imap.seen(t, old) {
		t.Error("old unread mail was touched on first run")
	}
}

func TestEmailAutoReplyIsIgnored(t *testing.T) {
	e := newEnv(t)
	e.start(t, e.config())
	uid := e.imap.appendMsg(t, plainMail(owner, "Out of office", "ooo@example.com", dmarcPass,
		[][2]string{{"Auto-Submitted", "auto-replied"}}, "I am away"), time.Now())
	e.imap.waitSeen(t, uid)
	time.Sleep(300 * time.Millisecond)
	if n := len(e.smtp.messages()); n != 0 {
		t.Errorf("auto-reply was answered (%d)", n)
	}
}

func TestEmailRefusesToStartWithoutAllowedSenders(t *testing.T) {
	e := newEnv(t)
	cfg := e.config()
	cfg.AllowedSenders = nil
	if _, err := NewBot(cfg, nil); err == nil || !strings.Contains(err.Error(), "allowed_senders is empty") {
		t.Fatalf("err = %v", err)
	}
	cfg.AllowedSenders = []string{"  ", ""}
	if _, err := NewBot(cfg, nil); err == nil {
		t.Fatal("blank allowed_senders accepted")
	}
	cfg.AllowedSenders = []string{"not-an-address"}
	if _, err := NewBot(cfg, nil); err == nil {
		t.Fatal("malformed allowed_senders entry accepted")
	}
}

func TestEmailRefusesPlaintextToRemoteHost(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name string
		mod  func(*Config)
	}{
		{"imap", func(c *Config) { c.IMAPHost = "imap.example.com" }},
		{"smtp", func(c *Config) { c.SMTPHost = "smtp.example.com" }},
	} {
		cfg := e.config()
		tc.mod(&cfg)
		_, err := NewBot(cfg, nil)
		if err == nil || !strings.Contains(err.Error(), `"none" is only allowed`) {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	cfg := e.config()
	cfg.IMAPHost, cfg.SMTPHost = "localhost", "::1"
	if _, err := NewBot(cfg, nil); err != nil {
		t.Errorf("loopback hosts refused: %v", err)
	}
}

func TestEmailNotifySendsToTarget(t *testing.T) {
	e := newEnv(t)
	bot, err := NewBot(e.config(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := bot.Notify(context.Background(), owner, "Task finished\nall green"); err != nil {
		t.Fatal(err)
	}
	m := e.smtp.waitN(t, 1)[0]
	r, body := readReply(t, m)
	if subj, _ := r.Header.Subject(); subj != "Overkill: Task finished" || !strings.Contains(body, "all green") {
		t.Errorf("subject %q body %q", subj, body)
	}
	if r.Header.Get("In-Reply-To") != "" {
		t.Error("notification should not be threaded")
	}
	if err := bot.Notify(context.Background(), "bad\r\nBcc: x@y", "x"); err == nil {
		t.Error("header-injecting target accepted")
	}
}

func TestEmailSMTPRefusesServerWithoutSTARTTLS(t *testing.T) {
	// smtp_tls = "starttls" must not fall back to plaintext (and so never
	// sends AUTH in the clear) when the server does not offer STARTTLS.
	s := startSMTP(t)
	sender := &smtpSender{host: "127.0.0.1", port: s.port(), mode: "starttls", username: "u", password: "p", from: botUser}
	err := sender.send(context.Background(), outgoing{To: owner, Subject: "x", Body: "y"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v", err)
	}
	if n := len(s.messages()); n != 0 {
		t.Fatalf("message sent without TLS (%d)", n)
	}
}
