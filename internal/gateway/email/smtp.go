package email

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
)

// maxReplyBytes caps one outgoing reply body; longer text is truncated.
const maxReplyBytes = 200 * 1024

// maxReferences caps how many Message-IDs a reply carries in References
// (the thread root plus the most recent ones), keeping the header bounded.
const maxReferences = 20

// outgoing is one email the gateway sends.
type outgoing struct {
	To         string
	Subject    string
	InReplyTo  string   // Message-ID without brackets, may be empty
	References []string // without brackets
	Body       string
}

// smtpSender submits mail over SMTP with STARTTLS or implicit TLS and AUTH
// PLAIN. Plaintext ("none") is only permitted for loopback hosts, and AUTH
// is never sent over an unencrypted connection to a non-loopback host
// (net/smtp's PlainAuth enforces the same rule).
type smtpSender struct {
	host      string
	port      int
	mode      string // "starttls" | "tls" | "none"
	username  string
	password  string
	from      string
	tlsConfig *tls.Config
	now       func() time.Time
}

func (s *smtpSender) tlsConf() *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if s.tlsConfig != nil {
		cfg = s.tlsConfig.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName = s.host
	}
	return cfg
}

// send delivers msg, retrying transient failures (network errors and 4xx
// replies) a few times with exponential backoff.
func (s *smtpSender) send(ctx context.Context, m outgoing) error {
	data, err := s.build(m)
	if err != nil {
		return err
	}
	delay := 2 * time.Second
	for attempt := 1; ; attempt++ {
		err = s.deliver(ctx, m.To, data)
		if err == nil || attempt >= 3 || !transientSMTP(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay *= 4
	}
}

func (s *smtpSender) deliver(ctx context.Context, to string, data []byte) error {
	addr := net.JoinHostPort(s.host, strconv.Itoa(s.port))
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("email: smtp dial: %w", err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	encrypted := false
	if s.mode == "tls" {
		tc := tls.Client(conn, s.tlsConf())
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return fmt.Errorf("email: smtp tls: %w", err)
		}
		conn = tc
		encrypted = true
	}
	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("email: smtp greeting: %w", err)
	}
	defer c.Close()
	if s.mode == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("email: smtp server does not offer STARTTLS; refusing to continue unencrypted")
		}
		if err := c.StartTLS(s.tlsConf()); err != nil {
			return fmt.Errorf("email: smtp starttls: %w", err)
		}
		encrypted = true
	}
	if s.username != "" {
		if ok, _ := c.Extension("AUTH"); ok {
			if !encrypted && !isLoopback(s.host) {
				return errors.New("email: refusing to send SMTP AUTH over an unencrypted connection")
			}
			if err := c.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
				return fmt.Errorf("email: smtp auth: %w", err)
			}
		} else if !isLoopback(s.host) {
			return errors.New("email: smtp server does not offer AUTH")
		}
	}
	if err := c.Mail(s.from); err != nil {
		return fmt.Errorf("email: smtp MAIL FROM: %w", err)
	}
	if err := c.Rcpt(to); err != nil {
		return fmt.Errorf("email: smtp RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("email: smtp DATA: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return fmt.Errorf("email: smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("email: smtp end of data: %w", err)
	}
	_ = c.Quit()
	return nil
}

// transientSMTP reports whether err is worth retrying: network failures
// and 4xx replies are, 5xx replies and local refusals are not.
func transientSMTP(err error) bool {
	var tp *textproto.Error
	if errors.As(err, &tp) {
		return tp.Code >= 400 && tp.Code < 500
	}
	var ne net.Error
	return errors.As(err, &ne)
}

// build renders m as an RFC 5322 message: text/plain UTF-8,
// quoted-printable, with threading headers.
func (s *smtpSender) build(m outgoing) ([]byte, error) {
	to := cleanHeaderValue(m.To)
	if !validAddress(to) {
		return nil, fmt.Errorf("email: invalid recipient %q", m.To)
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	var b bytes.Buffer
	writeHeader := func(k, v string) {
		b.WriteString(k)
		b.WriteString(": ")
		b.WriteString(v)
		b.WriteString("\r\n")
	}
	writeHeader("From", s.from)
	writeHeader("To", to)
	writeHeader("Subject", encodeSubject(cleanHeaderValue(m.Subject)))
	writeHeader("Date", now.Format(time.RFC1123Z))
	writeHeader("Message-ID", "<"+newMessageID(s.from)+">")
	if id := cleanMsgID(m.InReplyTo); id != "" {
		writeHeader("In-Reply-To", "<"+id+">")
	}
	if refs := capReferences(m.References); len(refs) > 0 {
		b.WriteString("References:")
		lineLen := len("References:")
		for _, r := range refs {
			tok := "<" + r + ">"
			if lineLen+1+len(tok) > 76 && lineLen > len("References:") {
				b.WriteString("\r\n")
				lineLen = 0
			}
			b.WriteByte(' ')
			b.WriteString(tok)
			lineLen += 1 + len(tok)
		}
		b.WriteString("\r\n")
	}
	writeHeader("MIME-Version", "1.0")
	writeHeader("Content-Type", "text/plain; charset=utf-8")
	writeHeader("Content-Transfer-Encoding", "quoted-printable")
	// RFC 3834: mark the reply as automatic so other responders (and this
	// gateway) do not answer it.
	writeHeader("Auto-Submitted", "auto-replied")
	writeHeader(ownHeader, "email")
	b.WriteString("\r\n")

	body := gateway.TruncateMessage(m.Body, maxReplyBytes)
	body = strings.ReplaceAll(body, "\r\n", "\n")
	qp := quotedprintable.NewWriter(&b)
	if _, err := qp.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	b.WriteString("\r\n")
	return b.Bytes(), nil
}

// capReferences keeps the thread root and the most recent IDs.
func capReferences(refs []string) []string {
	var clean []string
	seen := map[string]bool{}
	for _, r := range refs {
		if r = cleanMsgID(r); r != "" && !seen[r] {
			seen[r] = true
			clean = append(clean, r)
		}
	}
	if len(clean) <= maxReferences {
		return clean
	}
	out := []string{clean[0]}
	return append(out, clean[len(clean)-(maxReferences-1):]...)
}

// newMessageID returns "<random>@<domain of from>" (without brackets).
func newMessageID(from string) string {
	domain := "localhost"
	if at := strings.LastIndexByte(from, '@'); at >= 0 && at < len(from)-1 {
		domain = cleanMsgID(from[at+1:])
	}
	var buf [16]byte
	_, _ = rand.Read(buf[:])
	return "overkill." + strconv.FormatInt(time.Now().Unix(), 36) + "." + hex.EncodeToString(buf[:]) + "@" + domain
}

func validAddress(a string) bool {
	at := strings.IndexByte(a, '@')
	return at > 0 && at < len(a)-1 && strings.Count(a, "@") == 1 && !strings.ContainsAny(a, " \t\r\n<>,;\"")
}

func isLoopback(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// replySubject prefixes "Re: " unless the subject already starts with it.
func replySubject(subject string) string {
	s := strings.TrimSpace(subject)
	if s == "" {
		return "Re: (no subject)"
	}
	if len(s) >= 3 && strings.EqualFold(s[:3], "re:") {
		return s
	}
	return "Re: " + s
}
