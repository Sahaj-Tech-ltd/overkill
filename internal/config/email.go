package config

import (
	"fmt"
	"os"
	"strings"
)

// EmailConfig governs the optional email gateway: the bot polls an IMAP
// folder for mail from allowed senders and replies over SMTP. Off by
// default. Resolved fills defaults; Check lists the rules a config must
// satisfy before the gateway starts.
type EmailConfig struct {
	Enabled  bool   `toml:"enabled"`
	IMAPHost string `toml:"imap_host"`
	IMAPPort int    `toml:"imap_port"` // default 993
	// IMAPTLS is "tls" (implicit TLS, default), "starttls" or "none".
	// "none" is only accepted for loopback hosts.
	IMAPTLS  string `toml:"imap_tls"`
	SMTPHost string `toml:"smtp_host"`
	SMTPPort int    `toml:"smtp_port"` // default 587
	// SMTPTLS is "starttls" (default), "tls" or "none" (loopback only).
	SMTPTLS  string `toml:"smtp_tls"`
	Username string `toml:"username"`
	Password string `toml:"password"` // env: OVERKILL_EMAIL_PASSWORD
	// FromAddress is the address replies are sent from. Default Username.
	FromAddress string `toml:"from_address"`
	// AllowedSenders is a comma-separated list of addresses
	// ("me@example.com") or whole domains ("@example.com"). Required:
	// the gateway refuses to start when it is empty.
	AllowedSenders string `toml:"allowed_senders"`
	Folder         string `toml:"folder"`       // default "INBOX"
	PollSeconds    int    `toml:"poll_seconds"` // default 60, min 15
	// RequireAuth additionally requires the receiving server's topmost
	// Authentication-Results header to show DMARC pass, DKIM pass for the
	// From domain, or SPF pass for the From domain. Default true.
	RequireAuth bool `toml:"require_auth"`
	// NotifyAddress receives unsolicited notifications (§7.1 Layer 6).
	// Empty = no email push delivery.
	NotifyAddress string `toml:"notify_address"`
}

// Email gateway defaults.
const (
	DefaultEmailIMAPPort    = 993
	DefaultEmailIMAPTLS     = "tls"
	DefaultEmailSMTPPort    = 587
	DefaultEmailSMTPTLS     = "starttls"
	DefaultEmailFolder      = "INBOX"
	DefaultEmailPollSeconds = 60
	MinEmailPollSeconds     = 15
)

// DefaultEmailConfig is the [gateways.email] section Default() starts
// from. RequireAuth is true so a config that omits the key stays strict.
func DefaultEmailConfig() EmailConfig {
	return EmailConfig{
		IMAPPort:    DefaultEmailIMAPPort,
		IMAPTLS:     DefaultEmailIMAPTLS,
		SMTPPort:    DefaultEmailSMTPPort,
		SMTPTLS:     DefaultEmailSMTPTLS,
		Folder:      DefaultEmailFolder,
		PollSeconds: DefaultEmailPollSeconds,
		RequireAuth: true,
	}
}

// Resolved returns a copy with defaults filled in for empty fields (a form
// that writes "" or 0 gets the default) and the OVERKILL_EMAIL_PASSWORD
// fallback applied. RequireAuth is left as given.
func (e EmailConfig) Resolved() EmailConfig {
	e.IMAPHost = strings.TrimSpace(e.IMAPHost)
	e.SMTPHost = strings.TrimSpace(e.SMTPHost)
	e.Username = strings.TrimSpace(e.Username)
	e.FromAddress = strings.TrimSpace(e.FromAddress)
	e.NotifyAddress = strings.TrimSpace(e.NotifyAddress)
	e.Folder = strings.TrimSpace(e.Folder)
	e.IMAPTLS = strings.ToLower(strings.TrimSpace(e.IMAPTLS))
	e.SMTPTLS = strings.ToLower(strings.TrimSpace(e.SMTPTLS))
	if e.IMAPPort <= 0 {
		e.IMAPPort = DefaultEmailIMAPPort
	}
	if e.IMAPTLS == "" {
		e.IMAPTLS = DefaultEmailIMAPTLS
	}
	if e.SMTPPort <= 0 {
		e.SMTPPort = DefaultEmailSMTPPort
	}
	if e.SMTPTLS == "" {
		e.SMTPTLS = DefaultEmailSMTPTLS
	}
	if e.Password == "" {
		e.Password = os.Getenv("OVERKILL_EMAIL_PASSWORD")
	}
	if e.FromAddress == "" {
		e.FromAddress = e.Username
	}
	if e.Folder == "" {
		e.Folder = DefaultEmailFolder
	}
	if e.PollSeconds <= 0 {
		e.PollSeconds = DefaultEmailPollSeconds
	} else if e.PollSeconds < MinEmailPollSeconds {
		e.PollSeconds = MinEmailPollSeconds
	}
	return e
}

// AllowedSenderList splits AllowedSenders into lower-cased entries.
// Commas, semicolons and whitespace all separate entries.
func (e EmailConfig) AllowedSenderList() []string {
	fields := strings.FieldsFunc(e.AllowedSenders, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.ToLower(strings.TrimSpace(f)); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// IsLoopbackHost reports whether host is localhost, 127.0.0.1 or ::1, the
// only hosts the email gateway talks to without TLS.
func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// Check reports the first reason the email config cannot start. It
// resolves defaults first and never dials anything.
func (e EmailConfig) Check() error {
	r := e.Resolved()
	if r.IMAPHost == "" {
		return fmt.Errorf("gateways.email.imap_host is required")
	}
	if r.SMTPHost == "" {
		return fmt.Errorf("gateways.email.smtp_host is required")
	}
	if r.Username == "" {
		return fmt.Errorf("gateways.email.username is required")
	}
	if r.Password == "" {
		return fmt.Errorf("gateways.email.password is required (or set OVERKILL_EMAIL_PASSWORD)")
	}
	if r.IMAPPort > 65535 || r.SMTPPort > 65535 {
		return fmt.Errorf("gateways.email: port out of range")
	}
	if err := checkEmailTLS("imap_tls", r.IMAPTLS, r.IMAPHost); err != nil {
		return err
	}
	if err := checkEmailTLS("smtp_tls", r.SMTPTLS, r.SMTPHost); err != nil {
		return err
	}
	if !validEmailAddress(r.FromAddress) {
		return fmt.Errorf("gateways.email.from_address must be an email address (defaults to username), got %q", r.FromAddress)
	}
	if r.NotifyAddress != "" && !validEmailAddress(r.NotifyAddress) {
		return fmt.Errorf("gateways.email.notify_address must be an email address, got %q", r.NotifyAddress)
	}
	allowed := r.AllowedSenderList()
	if len(allowed) == 0 {
		return fmt.Errorf("gateways.email.allowed_senders is empty: list the addresses (or @domains) allowed to drive the agent by email")
	}
	for _, a := range allowed {
		if strings.HasPrefix(a, "@") {
			if d := a[1:]; d == "" || strings.ContainsAny(d, "@") || !strings.Contains(d, ".") {
				return fmt.Errorf("gateways.email.allowed_senders entry %q is not an address or @domain", a)
			}
			continue
		}
		if !validEmailAddress(a) {
			return fmt.Errorf("gateways.email.allowed_senders entry %q is not an address or @domain", a)
		}
	}
	return nil
}

func checkEmailTLS(key, mode, host string) error {
	switch mode {
	case "tls", "starttls":
		return nil
	case "none":
		if !IsLoopbackHost(host) {
			return fmt.Errorf("gateways.email.%s = \"none\" is only allowed for localhost/127.0.0.1/::1, not %q", key, host)
		}
		return nil
	default:
		return fmt.Errorf("gateways.email.%s must be tls, starttls or none, got %q", key, mode)
	}
}

// validEmailAddress is a shape check (one @, non-empty local part and
// domain, no spaces or header-breaking characters), not RFC 5322 parsing.
func validEmailAddress(a string) bool {
	at := strings.IndexByte(a, '@')
	if at <= 0 || at == len(a)-1 || strings.Count(a, "@") != 1 {
		return false
	}
	return !strings.ContainsAny(a, " \t\r\n<>,;\"")
}
