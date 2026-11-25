package config

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// ── iMessage (BlueBubbles) ─────────────────────────────────────────────

// IMessageConfig governs the optional iMessage gateway through a
// BlueBubbles server's REST API.
type IMessageConfig struct {
	Enabled   bool   `toml:"enabled"`
	ServerURL string `toml:"server_url"` // e.g. https://bluebubbles.example.com or http://127.0.0.1:1234
	Password  string `toml:"password"`   // env: OVERKILL_IMESSAGE_PASSWORD
	// PollSeconds is how often new messages are queried. Default 5, min 2.
	PollSeconds int `toml:"poll_seconds"`
	// AllowedHandles (comma list of phone numbers in E.164 or Apple ID
	// emails) is required: messages from anyone else are never answered.
	AllowedHandles string `toml:"allowed_handles"`
	// NotifyHandle receives unsolicited notifications.
	NotifyHandle string `toml:"notify_handle"`
}

// iMessage defaults.
const (
	DefaultIMessagePollSeconds = 5
	MinIMessagePollSeconds     = 2
)

// Resolved fills defaults and the OVERKILL_IMESSAGE_PASSWORD fallback.
func (c IMessageConfig) Resolved() IMessageConfig {
	c.ServerURL = strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	c.NotifyHandle = strings.TrimSpace(c.NotifyHandle)
	if c.Password == "" {
		c.Password = os.Getenv("OVERKILL_IMESSAGE_PASSWORD")
	}
	if c.PollSeconds <= 0 {
		c.PollSeconds = DefaultIMessagePollSeconds
	} else if c.PollSeconds < MinIMessagePollSeconds {
		c.PollSeconds = MinIMessagePollSeconds
	}
	return c
}

// AllowedHandleList returns the allowed handles.
func (c IMessageConfig) AllowedHandleList() []string { return splitCommaList(c.AllowedHandles) }

// Check reports the first reason the iMessage config cannot start.
func (c IMessageConfig) Check() error {
	r := c.Resolved()
	if r.ServerURL == "" {
		return fmt.Errorf("gateways.imessage.server_url is required")
	}
	u, err := url.Parse(r.ServerURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("gateways.imessage.server_url must be an http(s) URL, got %q", r.ServerURL)
	}
	if u.Scheme == "http" && !IsLoopbackHost(u.Hostname()) {
		return fmt.Errorf("gateways.imessage.server_url uses http to %q: the password would travel in clear text; use https (or a loopback address)", u.Hostname())
	}
	if r.Password == "" {
		return fmt.Errorf("gateways.imessage.password is required (or set OVERKILL_IMESSAGE_PASSWORD)")
	}
	if len(r.AllowedHandleList()) == 0 {
		return fmt.Errorf("gateways.imessage.allowed_handles is empty: list the phone numbers or Apple IDs allowed to drive the agent")
	}
	for _, h := range r.AllowedHandleList() {
		if !validIMessageHandle(h) {
			return fmt.Errorf("gateways.imessage.allowed_handles entry %q is not a +E.164 phone number or email", h)
		}
	}
	if r.NotifyHandle != "" && !validIMessageHandle(r.NotifyHandle) {
		return fmt.Errorf("gateways.imessage.notify_handle %q is not a +E.164 phone number or email", r.NotifyHandle)
	}
	return nil
}

func validIMessageHandle(h string) bool {
	if strings.Contains(h, "@") {
		return validEmailAddress(h)
	}
	return validPhoneE164(h)
}

// validE164 accepts "+" followed by 7 to 15 digits.
func validPhoneE164(p string) bool {
	if len(p) < 8 || len(p) > 16 || p[0] != '+' {
		return false
	}
	for _, r := range p[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
