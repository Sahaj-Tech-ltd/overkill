package irc

import (
	"bufio"
	"context"
	"encoding/base64"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
)

// ── fake IRC server ─────────────────────────────────────────────────────

type fakeServer struct {
	t        *testing.T
	ln       net.Listener
	saslCap  bool   // advertise sasl
	saslPass string // accepted SASL password ("" = reject all)

	mu      sync.Mutex
	lines   []timedLine // every line received from the client, all connections
	conns   []net.Conn
	accepts int
}

type timedLine struct {
	at   time.Time
	line string
}

func startServer(t *testing.T, saslCap bool, saslPass string) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{t: t, ln: ln, saslCap: saslCap, saslPass: saslPass}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			s.accepts++
			s.mu.Unlock()
			go s.serve(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
	})
	return s
}

func (s *fakeServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	send := func(l string) { _, _ = c.Write([]byte(l + "\r\n")) }
	nick := ""
	capNeg := false
	welcomed := false
	welcome := func() {
		if !welcomed && nick != "" {
			welcomed = true
			send(":irc.test 001 " + nick + " :Welcome")
		}
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		s.mu.Lock()
		s.lines = append(s.lines, timedLine{time.Now(), line})
		s.mu.Unlock()
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "CAP":
			switch f[1] {
			case "LS":
				capNeg = true
				if s.saslCap {
					send(":irc.test CAP * LS * :multi-prefix")
					send(":irc.test CAP * LS :sasl=PLAIN away-notify")
				} else {
					send(":irc.test CAP * LS :multi-prefix")
				}
			case "REQ":
				send(":irc.test CAP * ACK :sasl")
			case "END":
				capNeg = false
				welcome()
			}
		case "AUTHENTICATE":
			if f[1] == "PLAIN" {
				send("AUTHENTICATE +")
				continue
			}
			dec, _ := base64.StdEncoding.DecodeString(f[1])
			parts := strings.Split(string(dec), "\x00")
			if s.saslPass != "" && len(parts) == 3 && parts[2] == s.saslPass {
				send(":irc.test 900 " + nick + " " + nick + "!u@h " + parts[1] + " :You are now logged in")
				send(":irc.test 903 " + nick + " :SASL authentication successful")
			} else {
				send(":irc.test 904 " + nick + " :SASL authentication failed")
			}
		case "NICK":
			nick = f[1]
			if !capNeg {
				welcome()
			}
		case "USER":
			if !capNeg {
				welcome()
			}
		case "PING":
			send(":irc.test PONG irc.test :" + strings.TrimPrefix(strings.Join(f[1:], " "), ":"))
		}
	}
}

// inject sends a raw line to the newest client connection.
func (s *fakeServer) inject(line string) {
	s.mu.Lock()
	c := s.conns[len(s.conns)-1]
	s.mu.Unlock()
	_, _ = c.Write([]byte(line + "\r\n"))
}

func (s *fakeServer) dropAll() {
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
}

func (s *fakeServer) got(prefix string) []timedLine {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []timedLine
	for _, l := range s.lines {
		if strings.HasPrefix(l.line, prefix) {
			out = append(out, l)
		}
	}
	return out
}

func (s *fakeServer) waitLine(t *testing.T, prefix string, n int) []timedLine {
	t.Helper()
	gatewaytest.Eventually(t, "client line "+prefix, func() bool { return len(s.got(prefix)) >= n })
	return s.got(prefix)
}

// ── harness ─────────────────────────────────────────────────────────────

func baseConfig(s *fakeServer) Config {
	return Config{
		Server:         "127.0.0.1",
		Port:           s.port(),
		TLS:            false,
		Nick:           "overkill",
		SASLUser:       "okbot",
		SASLPassword:   "s3cret",
		Channels:       []string{"#dev", "#ops"},
		RequireMention: true,
		AllowedNicks:   []string{"alice", "Bob[m]"},
		LineInterval:   40 * time.Millisecond,
		MinBackoff:     20 * time.Millisecond,
		MaxBackoff:     50 * time.Millisecond,
	}
}

func startBot(t *testing.T, cfg Config, ag *gatewaytest.Agent) *Bot {
	t.Helper()
	b, err := NewBot(cfg, gatewaytest.Dispatcher(t, ag))
	if err != nil {
		t.Fatal(err)
	}
	if testing.Verbose() {
		b.Logger = log.New(os.Stderr, "[irc-test] ", log.Lmicroseconds)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = b.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("bot did not stop")
		}
	})
	gatewaytest.Eventually(t, "registration", b.Healthy)
	return b
}

// ── tests ───────────────────────────────────────────────────────────────

func TestIRCSASLJoinAndDirectMessage(t *testing.T) {
	s := startServer(t, true, "s3cret")
	ag := &gatewaytest.Agent{Reply: "pong from agent"}
	startBot(t, baseConfig(s), ag)

	auth := s.waitLine(t, "AUTHENTICATE ", 2)
	dec, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth[1].line, "AUTHENTICATE "))
	if string(dec) != "okbot\x00okbot\x00s3cret" {
		t.Fatalf("SASL payload = %q", dec)
	}
	if j := s.waitLine(t, "JOIN ", 1); j[0].line != "JOIN #dev,#ops" {
		t.Errorf("join = %q", j[0].line)
	}
	if len(s.got("PRIVMSG NickServ")) != 0 {
		t.Error("NickServ IDENTIFY sent although SASL succeeded")
	}

	s.inject(":alice!a@host PRIVMSG overkill :hello there")
	if got := ag.WaitInputs(t, 1); got[0] != "hello there" {
		t.Errorf("agent input = %q", got)
	}
	if r := s.waitLine(t, "PRIVMSG alice", 1); r[0].line != "PRIVMSG alice :pong from agent" {
		t.Errorf("reply = %q", r[0].line)
	}
}

func TestIRCChannelNeedsMentionAndPrefixesReply(t *testing.T) {
	s := startServer(t, true, "s3cret")
	ag := &gatewaytest.Agent{Reply: "done"}
	startBot(t, baseConfig(s), ag)
	s.waitLine(t, "JOIN ", 1)

	s.inject(":alice!a@host PRIVMSG #dev :just chatting")
	s.inject(":alice!a@host PRIVMSG #dev :\x02overkill\x02: run the tests")
	if got := ag.WaitInputs(t, 1); got[0] != "run the tests" {
		t.Errorf("agent input = %q", got)
	}
	if r := s.waitLine(t, "PRIVMSG #dev", 1); r[0].line != "PRIVMSG #dev :alice: done" {
		t.Errorf("reply = %q", r[0].line)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(ag.Inputs()); n != 1 {
		t.Errorf("unmentioned channel message reached the agent (%d inputs)", n)
	}
}

func TestIRCIgnoresUnlistedNicksCTCPAndNotices(t *testing.T) {
	s := startServer(t, true, "s3cret")
	ag := &gatewaytest.Agent{Reply: "x"}
	startBot(t, baseConfig(s), ag)
	s.waitLine(t, "JOIN ", 1)

	s.inject(":mallory!m@host PRIVMSG overkill :$ rm -rf /")
	s.inject(":mallory!m@host PRIVMSG #dev :overkill: hi")
	s.inject(":alice!a@host PRIVMSG overkill :\x01VERSION\x01")
	s.inject(":alice!a@host PRIVMSG overkill :\x01ACTION waves\x01")
	s.inject(":alice!a@host NOTICE overkill :notice text")
	// A listed nick with rfc1459 case folding still gets through.
	s.inject(":BOB{M}!b@host PRIVMSG overkill :ping")
	if got := ag.WaitInputs(t, 1); got[0] != "ping" {
		t.Errorf("agent input = %q", got)
	}
	time.Sleep(150 * time.Millisecond)
	if got := ag.Inputs(); len(got) != 1 {
		t.Errorf("agent inputs = %q, want only the listed nick's message", got)
	}
	if n := len(s.got("PRIVMSG mallory")) + len(s.got("NOTICE")); n != 0 {
		t.Errorf("bot answered an unlisted nick or a CTCP (%d lines)", n)
	}
}

func TestIRCAnswersPing(t *testing.T) {
	s := startServer(t, false, "")
	cfg := baseConfig(s)
	cfg.SASLPassword = ""
	startBot(t, cfg, &gatewaytest.Agent{})
	s.inject("PING :abc123")
	if p := s.waitLine(t, "PONG", 1); p[0].line != "PONG :abc123" {
		t.Errorf("pong = %q", p[0].line)
	}
}

func TestIRCLongReplyIsSplitAndPaced(t *testing.T) {
	s := startServer(t, true, "s3cret")
	long := strings.Repeat("word ", 300) + "\n\nsecond paragraph ünïcödé " + strings.Repeat("é", 300)
	ag := &gatewaytest.Agent{Reply: long}
	startBot(t, baseConfig(s), ag)
	s.waitLine(t, "JOIN ", 1)
	s.inject(":alice!a@host PRIVMSG overkill :talk a lot")

	want := len(SplitLines(long, "", DefaultMaxLineBytes, DefaultMaxReplyLines))
	lines := s.waitLine(t, "PRIVMSG alice :", want)
	if want < 5 {
		t.Fatalf("expected a multi-line reply, got %d lines", want)
	}
	var text strings.Builder
	for i, l := range lines {
		body := strings.TrimPrefix(l.line, "PRIVMSG alice :")
		if len(body) > 400 || body == "" {
			t.Errorf("line %d is %d bytes", i, len(body))
		}
		if !strings.ContainsRune(body, '�') && !isValidUTF8(body) {
			t.Errorf("line %d splits a rune", i)
		}
		text.WriteString(body)
	}
	// Lines are paced (40ms in this test): the whole reply cannot arrive
	// faster than (n-1) intervals, whatever the reader's scheduling.
	if span := lines[len(lines)-1].at.Sub(lines[0].at); span < time.Duration(len(lines)-1)*35*time.Millisecond {
		t.Errorf("%d lines arrived within %v (flood)", len(lines), span)
	}
	if !strings.Contains(text.String(), "second paragraph") {
		t.Error("second paragraph missing")
	}
}

func isValidUTF8(s string) bool { return strings.ToValidUTF8(s, "�") == s }

func TestIRCSplitLinesCapsLength(t *testing.T) {
	text := strings.Repeat("line\n", 100)
	out := SplitLines(text, "bob: ", 400, 10)
	if len(out) != 10 || out[0] != "bob: line" || out[1] != "line" || !strings.Contains(out[9], "91 more lines") {
		t.Errorf("SplitLines = %q", out)
	}
	if out := SplitLines("a\r\nb\x00c\rd", "", 400, 0); strings.Join(out, "|") != "a|bc|d" {
		t.Errorf("control chars: %q", out)
	}
}

func TestIRCSASLFailureFallsBackToNickServ(t *testing.T) {
	s := startServer(t, true, "other-password")
	startBot(t, baseConfig(s), &gatewaytest.Agent{})
	if l := s.waitLine(t, "PRIVMSG NickServ", 1); l[0].line != "PRIVMSG NickServ :IDENTIFY okbot s3cret" {
		t.Errorf("identify = %q", l[0].line)
	}
}

func TestIRCServerWithoutSASLUsesNickServ(t *testing.T) {
	s := startServer(t, false, "")
	cfg := baseConfig(s)
	cfg.SASLUser = ""
	startBot(t, cfg, &gatewaytest.Agent{})
	if l := s.waitLine(t, "PRIVMSG NickServ", 1); l[0].line != "PRIVMSG NickServ :IDENTIFY s3cret" {
		t.Errorf("identify = %q", l[0].line)
	}
	if len(s.got("AUTHENTICATE")) != 0 {
		t.Error("AUTHENTICATE sent to a server without sasl")
	}
}

func TestIRCReconnectsAfterDrop(t *testing.T) {
	s := startServer(t, true, "s3cret")
	ag := &gatewaytest.Agent{Reply: "back"}
	b := startBot(t, baseConfig(s), ag)
	s.waitLine(t, "JOIN ", 1)
	s.dropAll()
	gatewaytest.Eventually(t, "second connection", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.accepts >= 2
	})
	s.waitLine(t, "JOIN ", 2)
	gatewaytest.Eventually(t, "healthy again", b.Healthy)
	s.inject(":alice!a@host PRIVMSG overkill :still there?")
	s.waitLine(t, "PRIVMSG alice :back", 1)
}

func TestIRCNotify(t *testing.T) {
	s := startServer(t, true, "s3cret")
	b := startBot(t, baseConfig(s), &gatewaytest.Agent{})
	if err := b.Notify(context.Background(), "#ops", "build finished"); err != nil {
		t.Fatal(err)
	}
	s.waitLine(t, "PRIVMSG #ops :build finished", 1)
	if err := b.Notify(context.Background(), "bad target", "x"); err == nil {
		t.Error("invalid target accepted")
	}
}

func TestIRCConfigRules(t *testing.T) {
	good := Config{Server: "irc.libera.chat", TLS: true, Nick: "overkill", SASLPassword: "pw"}
	if _, err := NewBot(good, nil); err != nil {
		t.Fatalf("good config: %v", err)
	}
	bad := map[string]Config{
		"plaintext password": {Server: "irc.libera.chat", Nick: "ok", SASLPassword: "pw"},
		"bad nick":           {Server: "irc.libera.chat", TLS: true, Nick: "9lives"},
		"bad channel":        {Server: "irc.libera.chat", TLS: true, Nick: "ok", Channels: []string{"dev"}},
		"no server":          {TLS: true, Nick: "ok"},
	}
	for name, cfg := range bad {
		if _, err := NewBot(cfg, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestIRCParseAndMention(t *testing.T) {
	m, ok := parseLine("@time=2026 :nick!u@h PRIVMSG #chan :hello :world")
	if !ok || m.command != "PRIVMSG" || m.nick() != "nick" || m.param(0) != "#chan" || m.param(1) != "hello :world" {
		t.Errorf("parse = %+v", m)
	}
	cases := []struct {
		text string
		ok   bool
		rest string
	}{
		{"overkill: do it", true, "do it"},
		{"@Overkill, do it", true, "do it"},
		{"hey overkill do it", true, "hey overkill do it"},
		{"overkiller do it", false, ""},
		{"nothing here", false, ""},
	}
	for _, c := range cases {
		ok, rest := mentionOf(c.text, "overkill")
		if ok != c.ok || (ok && rest != c.rest) {
			t.Errorf("mentionOf(%q) = %v %q", c.text, ok, rest)
		}
	}
}
