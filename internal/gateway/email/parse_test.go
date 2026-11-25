package email

import (
	"bytes"
	"encoding/base64"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message/mail"
)

func TestEmailCheckAuth(t *testing.T) {
	gmail := "mx.google.com;\r\n       dkim=pass header.i=@example.com header.s=20230601 header.b=AbC;\r\n" +
		"       spf=pass (google.com: domain of alice@example.com designates 1.2.3.4 as permitted sender) smtp.mailfrom=alice@example.com;\r\n" +
		"       dmarc=pass (p=NONE sp=NONE dis=NONE) header.from=example.com"
	outlook := "spf=pass (sender IP is 1.2.3.4) smtp.mailfrom=example.com; dkim=pass (signature was verified) header.d=example.com;dmarc=pass action=none header.from=example.com;compauth=pass reason=100"
	cases := []struct {
		name, header, domain string
		want                 bool
	}{
		{"gmail all pass", gmail, "example.com", true},
		{"outlook", "mx.microsoft.com; " + outlook, "example.com", true},
		{"dmarc only", "mx; dmarc=pass header.from=example.com", "example.com", true},
		{"dmarc without header.from", "mx; dmarc=pass", "example.com", true},
		{"dmarc for another domain", "mx; dmarc=pass header.from=evil.test", "example.com", false},
		{"dkim header.d match", "mx; dkim=pass header.d=Example.COM", "example.com", true},
		{"dkim header.i match", "mx; dkim=pass header.i=bob@example.com", "example.com", true},
		{"dkim other domain", "mx; dkim=pass header.d=evil.test; dmarc=fail header.from=example.com", "example.com", false},
		{"dkim parent domain only (no relaxed alignment)", "mx; dkim=pass header.d=example.com", "mail.example.com", false},
		{"spf match", "mx; spf=pass smtp.mailfrom=bounce@example.com", "example.com", true},
		{"spf domain-only mailfrom", "mx; spf=pass smtp.mailfrom=example.com", "example.com", true},
		{"spf other domain", "mx; spf=pass smtp.mailfrom=evil.test", "example.com", false},
		{"spf softfail", "mx; spf=softfail smtp.mailfrom=example.com", "example.com", false},
		{"all fail", "mx; dmarc=fail header.from=example.com; dkim=fail header.d=example.com; spf=fail smtp.mailfrom=example.com", "example.com", false},
		{"comment hides semicolon", "mx; spf=fail (dkim=pass header.d=example.com; dmarc=pass) smtp.mailfrom=example.com", "example.com", false},
		{"quoted reason with semicolon", `mx; dkim=fail reason="bad; dkim=pass header.d=example.com" header.d=example.com`, "example.com", false},
		{"none", "mx; none", "example.com", false},
		{"empty", "", "example.com", false},
		{"method version", "mx 1; dkim/1=pass header.d=example.com", "example.com", true},
	}
	for _, c := range cases {
		got, why := checkAuth(c.header, c.domain)
		if got != c.want {
			t.Errorf("%s: checkAuth = %v (%s), want %v", c.name, got, why, c.want)
		}
	}
}

func TestEmailTopmostAuthenticationResultsWins(t *testing.T) {
	raw := "Authentication-Results: mx.example.net; dmarc=fail header.from=example.com\r\n" +
		"Authentication-Results: mx.example.net; dmarc=pass header.from=example.com\r\n" +
		"From: alice@example.com\r\nSubject: x\r\n\r\nbody\r\n"
	pm, err := parseMessage([]byte(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pm.AuthResults, "dmarc=fail") {
		t.Fatalf("AuthResults = %q, want the topmost (fail) header", pm.AuthResults)
	}
	// A message without MIME headers is plain text.
	if pm.Text != "body" {
		t.Errorf("Text = %q", pm.Text)
	}
}

func TestEmailStripQuoted(t *testing.T) {
	cases := map[string]string{
		"Do it.\n\nOn Mon, Nov 23, 2026 at 9:00 AM Bot <bot@example.com> wrote:\n> old\n> older": "Do it.",
		"Do it.\nOn Mon, Nov 23, 2026 at 9:00 AM Bot Name <\nbot@example.com> wrote:\n> old":     "Do it.",
		"Line one\n> quoted inline\nLine two":                                                    "Line one\nLine two",
		"Thanks\n-- \nAlice\nCEO":                                                                "Thanks",
		"Thanks\n--\nAlice":                                                                      "Thanks",
		"Reply\n\n-----Original Message-----\nFrom: x":                                           "Reply",
		"Reply\n\n________________________________\nFrom: Bot\nSent: today":                      "Reply",
		"On second thought, skip it.":                                                            "On second thought, skip it.",
		"a\r\n\r\n\r\n\r\nb\r\n":                                                                 "a\n\nb",
	}
	for in, want := range cases {
		if got := stripQuoted(in); got != want {
			t.Errorf("stripQuoted(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEmailHTMLToText(t *testing.T) {
	in := `<html><head><title>t</title><script>alert(1)</script></head><body>
<p>Hello <b>world</b>!</p><div>Line&nbsp;two<br>Line three</div>
<ul><li>one</li><li>two</li></ul>
<blockquote>quoted</blockquote><div id="divRplyFwdMsg">From: x</div></body></html>`
	want := "Hello world!\nLine two\nLine three\none\ntwo" // &nbsp; folds to a space
	if got := htmlToText(in); got != want {
		t.Errorf("htmlToText = %q, want %q", got, want)
	}
}

func TestEmailParseMultipartWithImage(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 1, 2, 3, 4}
	raw := "From: Alice <alice@example.com>\r\nSubject: =?utf-8?q?Caf=C3=A9?=\r\nMessage-ID: <m@x>\r\n" +
		"References: <r1@x>\r\n <r2@x>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Type: multipart/alternative; boundary=A\r\n\r\n" +
		"--A\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nCaf=E9 please\r\n" +
		"--A\r\nContent-Type: text/html\r\n\r\n<p>ignored html</p>\r\n--A--\r\n" +
		"--B\r\nContent-Type: image/png\r\nContent-Disposition: attachment; filename=a.png\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString(png) + "\r\n" +
		"--B\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment\r\n\r\nxx\r\n--B--\r\n"
	pm, err := parseMessage([]byte(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if pm.Text != "Café please" || pm.Subject != "Café" || pm.From != "alice@example.com" || pm.FromDomain != "example.com" {
		t.Errorf("parsed = text %q subject %q from %q domain %q", pm.Text, pm.Subject, pm.From, pm.FromDomain)
	}
	if pm.threadRoot() != "r1@x" || pm.MessageID != "m@x" {
		t.Errorf("thread root %q id %q", pm.threadRoot(), pm.MessageID)
	}
	if len(pm.Images) != 1 || pm.Images[0].Mime != "image/png" || !bytes.Equal(pm.Images[0].Bytes, png) {
		t.Errorf("images = %+v", pm.Images)
	}
	// The image budget is honoured.
	pm, _ = parseMessage([]byte(raw), 4)
	if len(pm.Images) != 0 {
		t.Errorf("image over the total budget kept")
	}
}

func TestEmailThreadKeyAndChatKey(t *testing.T) {
	b := &Bot{cfg: Config{RequireAuth: false}, allowed: allowList{addrs: map[string]bool{"alice@example.com": true}}}
	b.Logger = log.New(io.Discard, "", 0)
	in, ok := b.accept(1, &parsedMessage{FromCount: 1, From: "alice@example.com", FromAddr: "Alice@Example.com", Text: "hi", MessageID: "own@x", InReplyTo: []string{"parent@x"}})
	if !ok || in.ChatKey != "email:alice@example.com" || in.Thread != "parent@x" || in.From != "alice@example.com" || !in.IsDirect || in.Channel != "email" {
		t.Errorf("inbound = %+v ok=%v", in, ok)
	}
	in, _ = b.accept(2, &parsedMessage{FromCount: 1, From: "alice@example.com", Text: "/new", Subject: "x", MessageID: "own@x"})
	if in.Thread != "own@x" || in.Text != "/new" {
		t.Errorf("new thread inbound = %+v", in)
	}
	if _, ok := b.accept(3, &parsedMessage{FromCount: 2, From: "alice@example.com", Text: "hi"}); ok {
		t.Error("two From fields accepted")
	}
}

func TestEmailBuildReplyHeaders(t *testing.T) {
	s := &smtpSender{from: "bot@example.com", now: func() time.Time { return time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC) }}
	var refs []string
	for i := 0; i < 30; i++ {
		refs = append(refs, "id"+strings.Repeat("x", i)+"@example.com")
	}
	data, err := s.build(outgoing{
		To:         "alice@example.com",
		Subject:    "Re: Café\r\nBcc: victim@example.com",
		InReplyTo:  "id@example.com",
		References: refs,
		Body:       strings.Repeat("é", maxReplyBytes),
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := mail.CreateReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if r.Header.Get("Bcc") != "" {
		t.Fatal("subject injected a header")
	}
	if subj, _ := r.Header.Subject(); subj != "Re: Café Bcc: victim@example.com" {
		t.Errorf("subject = %q", subj)
	}
	got, _ := r.Header.MsgIDList("References")
	if len(got) != maxReferences || got[0] != refs[0] || got[len(got)-1] != refs[len(refs)-1] {
		t.Errorf("references kept %d (first %q last %q)", len(got), got[0], got[len(got)-1])
	}
	for _, line := range strings.Split(string(data), "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line longer than 998 octets: %d", len(line))
		}
	}
	part, err := r.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(part.Body)
	if len(body) > maxReplyBytes+len("…")+2 || len(body) < maxReplyBytes/2 {
		t.Errorf("decoded reply body is %d bytes, want capped near %d", len(body), maxReplyBytes)
	}
	if _, err := s.build(outgoing{To: "a@b\r\nBcc: c@d"}); err == nil {
		t.Error("recipient with CRLF accepted")
	}
}

func TestEmailReplySubject(t *testing.T) {
	for in, want := range map[string]string{"Hi": "Re: Hi", "Re: Hi": "Re: Hi", "RE:Hi": "RE:Hi", "  ": "Re: (no subject)", "Reply needed": "Re: Reply needed"} {
		if got := replySubject(in); got != want {
			t.Errorf("replySubject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEmailAllowList(t *testing.T) {
	a, err := newAllowList([]string{" Alice@Example.com ", "@Corp.Test"})
	if err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]bool{
		"alice@example.com": true, "ALICE@EXAMPLE.COM": true, "bob@example.com": false,
		"x@corp.test": true, "x@sub.corp.test": false, "x@corp.test.evil": false, "corp.test": false,
	} {
		if got := a.match(addr); got != want {
			t.Errorf("match(%q) = %v, want %v", addr, got, want)
		}
	}
	for _, bad := range [][]string{nil, {""}, {"@"}, {"@com"}, {"a@b@c"}, {"plain"}} {
		if _, err := newAllowList(bad); err == nil {
			t.Errorf("newAllowList(%q) accepted", bad)
		}
	}
}

func TestEmailIdleWakesOnNewMail(t *testing.T) {
	e := newEnv(t)
	cfg := e.config()
	cfg.PollInterval = time.Hour // only IDLE can deliver the new mail in time
	e.start(t, cfg)
	time.Sleep(200 * time.Millisecond) // let the bot enter IDLE
	e.imap.appendMsg(t, plainMail(owner, "idle", "idle@example.com", dmarcPass, nil, "wake up"), time.Now())
	e.smtp.waitN(t, 1)
}

func TestEmailPollsWhenServerLacksIdle(t *testing.T) {
	e := newEnv(t)
	e.imap = startIMAPWithCaps(t, imap.CapSet{imap.CapIMAP4rev1: {}})
	cfg := e.config()
	e.start(t, cfg)
	e.imap.appendMsg(t, plainMail(owner, "poll", "poll@example.com", dmarcPass, nil, "polled"), time.Now())
	e.smtp.waitN(t, 1)
}
