package config

import (
	"fmt"
	"net/url"
	"os"
	"strings"
)

// ── Twilio (SMS + voice) ───────────────────────────────────────────────

// TwilioConfig governs the optional Twilio gateway: SMS in through a
// signed webhook and out through the Messages API; optionally voice calls
// as a <Gather>/<Say> conversation loop.
type TwilioConfig struct {
	Enabled     bool   `toml:"enabled"`
	AccountSID  string `toml:"account_sid"`
	AuthToken   string `toml:"auth_token"`   // env: OVERKILL_TWILIO_AUTH_TOKEN
	PhoneNumber string `toml:"phone_number"` // the Twilio number, +E.164
	// PublicURL is the https base URL Twilio calls (for example
	// https://hooks.example.com). Webhooks are PublicURL + /twilio/sms
	// and PublicURL + /twilio/voice; signatures are checked against it.
	PublicURL string `toml:"public_url"`
	// AllowedNumbers (comma list, +E.164) is required: texts and calls
	// from anyone else are never answered.
	AllowedNumbers string `toml:"allowed_numbers"`
	// Voice answers calls to PhoneNumber. Default false.
	Voice bool `toml:"voice"`
	// VoiceName is the <Say> voice, e.g. "Polly.Joanna". Empty = Twilio's default.
	VoiceName string `toml:"voice_name"`
	// MaxCallMinutes ends calls after this long. Default 10.
	MaxCallMinutes int `toml:"max_call_minutes"`
	// Listen is the local webhook server address. Default 127.0.0.1:8792.
	Listen string `toml:"listen"`
	// NotifyNumber receives unsolicited notifications by SMS.
	NotifyNumber string `toml:"notify_number"`
}

// Twilio defaults.
const (
	DefaultTwilioListen         = "127.0.0.1:8792"
	DefaultTwilioMaxCallMinutes = 10
)

// Resolved fills defaults and the OVERKILL_TWILIO_AUTH_TOKEN fallback.
func (c TwilioConfig) Resolved() TwilioConfig {
	c.AccountSID = strings.TrimSpace(c.AccountSID)
	c.PhoneNumber = strings.TrimSpace(c.PhoneNumber)
	c.PublicURL = strings.TrimRight(strings.TrimSpace(c.PublicURL), "/")
	c.VoiceName = strings.TrimSpace(c.VoiceName)
	c.Listen = strings.TrimSpace(c.Listen)
	c.NotifyNumber = strings.TrimSpace(c.NotifyNumber)
	if c.AuthToken == "" {
		c.AuthToken = os.Getenv("OVERKILL_TWILIO_AUTH_TOKEN")
	}
	if c.MaxCallMinutes <= 0 {
		c.MaxCallMinutes = DefaultTwilioMaxCallMinutes
	}
	if c.Listen == "" {
		c.Listen = DefaultTwilioListen
	}
	return c
}

// AllowedNumberList returns the allowed numbers.
func (c TwilioConfig) AllowedNumberList() []string { return splitCommaList(c.AllowedNumbers) }

// Check reports the first reason the Twilio config cannot start.
func (c TwilioConfig) Check() error {
	r := c.Resolved()
	if !strings.HasPrefix(r.AccountSID, "AC") || len(r.AccountSID) != 34 {
		return fmt.Errorf("gateways.twilio.account_sid must be the 34-character Account SID starting with AC")
	}
	if r.AuthToken == "" {
		return fmt.Errorf("gateways.twilio.auth_token is required (or set OVERKILL_TWILIO_AUTH_TOKEN)")
	}
	if !validPhoneE164(r.PhoneNumber) {
		return fmt.Errorf("gateways.twilio.phone_number must be +E.164, got %q", r.PhoneNumber)
	}
	u, err := url.Parse(r.PublicURL)
	if r.PublicURL == "" || err != nil || u.Host == "" {
		return fmt.Errorf("gateways.twilio.public_url is required: the https base URL Twilio calls (signatures are checked against it)")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && IsLoopbackHost(u.Hostname())) {
		return fmt.Errorf("gateways.twilio.public_url must be https, got %q", r.PublicURL)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("gateways.twilio.public_url must not have a query or fragment")
	}
	nums := r.AllowedNumberList()
	if len(nums) == 0 {
		return fmt.Errorf("gateways.twilio.allowed_numbers is empty: list the +E.164 numbers allowed to text or call the agent")
	}
	for _, n := range nums {
		if !validPhoneE164(n) {
			return fmt.Errorf("gateways.twilio.allowed_numbers entry %q is not +E.164", n)
		}
	}
	if r.NotifyNumber != "" && !validPhoneE164(r.NotifyNumber) {
		return fmt.Errorf("gateways.twilio.notify_number %q is not +E.164", r.NotifyNumber)
	}
	return checkGatewayListen("gateways.twilio.listen", r.Listen)
}
