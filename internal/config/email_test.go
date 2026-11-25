package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmailConfigDefaults(t *testing.T) {
	e := Default().Gateways.Email
	if e.Enabled || e.IMAPPort != 993 || e.IMAPTLS != "tls" || e.SMTPPort != 587 || e.SMTPTLS != "starttls" ||
		e.Folder != "INBOX" || e.PollSeconds != 60 || !e.RequireAuth {
		t.Fatalf("Default email config = %+v", e)
	}

	// A form that writes empty strings and zeros still gets the defaults;
	// from_address falls back to username; poll_seconds is clamped.
	t.Setenv("OVERKILL_EMAIL_PASSWORD", "from-env")
	r := EmailConfig{Username: "bot@example.com", PollSeconds: 5, IMAPTLS: " STARTTLS "}.Resolved()
	if r.IMAPPort != 993 || r.IMAPTLS != "starttls" || r.SMTPPort != 587 || r.SMTPTLS != "starttls" ||
		r.Folder != "INBOX" || r.PollSeconds != MinEmailPollSeconds || r.FromAddress != "bot@example.com" ||
		r.Password != "from-env" {
		t.Fatalf("Resolved = %+v", r)
	}
	if r := (EmailConfig{Password: "inline"}).Resolved(); r.Password != "inline" {
		t.Errorf("inline password overridden by env: %q", r.Password)
	}
	if got := (EmailConfig{AllowedSenders: " A@x.com, @Corp.test;b@y.com\n"}).AllowedSenderList(); strings.Join(got, "|") != "a@x.com|@corp.test|b@y.com" {
		t.Errorf("AllowedSenderList = %q", got)
	}
}

func TestEmailConfigLoadKeepsRequireAuthWhenOmitted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := `version = 1
[gateways.email]
enabled = true
imap_host = "imap.example.com"
smtp_host = "smtp.example.com"
username = "bot@example.com"
password = "secret"
allowed_senders = "me@example.com, @example.org"
notify_address = "me@example.com"
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	e := cfg.Gateways.Email
	if !e.Enabled || !e.RequireAuth || e.IMAPPort != 993 || e.SMTPTLS != "starttls" || e.PollSeconds != 60 || e.NotifyAddress != "me@example.com" {
		t.Fatalf("loaded email config = %+v", e)
	}
	if err := e.Check(); err != nil {
		t.Fatalf("Check: %v", err)
	}

	// An explicit require_auth = false is honoured.
	if err := os.WriteFile(path, []byte(body+"require_auth = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Gateways.Email.RequireAuth {
		t.Error("require_auth = false ignored")
	}
}

func TestEmailConfigCheck(t *testing.T) {
	t.Setenv("OVERKILL_EMAIL_PASSWORD", "")
	good := EmailConfig{
		Enabled: true, IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com",
		Username: "bot@example.com", Password: "pw", AllowedSenders: "me@example.com",
	}
	if err := good.Check(); err != nil {
		t.Fatalf("good config: %v", err)
	}
	cases := map[string]func(*EmailConfig){
		"allowed_senders is empty": func(e *EmailConfig) { e.AllowedSenders = " , " },
		"not an address":           func(e *EmailConfig) { e.AllowedSenders = "example.com" },
		`imap_tls = "none"`:        func(e *EmailConfig) { e.IMAPTLS = "none" },
		`smtp_tls = "none"`:        func(e *EmailConfig) { e.SMTPTLS = "none" },
		"imap_tls must be":         func(e *EmailConfig) { e.IMAPTLS = "ssl" },
		"password is required":     func(e *EmailConfig) { e.Password = "" },
		"imap_host is required":    func(e *EmailConfig) { e.IMAPHost = "" },
		"from_address":             func(e *EmailConfig) { e.FromAddress = "bot" },
		"notify_address":           func(e *EmailConfig) { e.NotifyAddress = "x\r\nBcc: y@z" },
	}
	for want, mod := range cases {
		e := good
		mod(&e)
		err := e.Check()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: Check = %v", want, err)
		}
	}
	local := good
	local.IMAPHost, local.IMAPTLS, local.SMTPHost, local.SMTPTLS = "127.0.0.1", "none", "localhost", "none"
	if err := local.Check(); err != nil {
		t.Errorf("plaintext to loopback refused: %v", err)
	}

	// Validate reports an enabled, broken email section.
	cfg := Default()
	cfg.Gateways.Email = good
	cfg.Gateways.Email.AllowedSenders = ""
	found := false
	for _, err := range cfg.Validate() {
		if strings.Contains(err.Error(), "allowed_senders") {
			found = true
		}
	}
	if !found {
		t.Error("Validate did not report the empty allowlist")
	}
}

func TestEmailPasswordIsACredentialField(t *testing.T) {
	cfg := Default()
	for _, f := range cfg.credentialFields() {
		if f.name == "gateways.email.password" && f.secret {
			return
		}
	}
	t.Fatal("gateways.email.password is not registered as a secret credential field")
}
