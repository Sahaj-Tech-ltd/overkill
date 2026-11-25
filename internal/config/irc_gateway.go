package config

import (
	"fmt"
	"os"
	"strings"
)

// ── IRC ────────────────────────────────────────────────────────────────

// IRCConfig governs the optional IRC gateway (raw TCP/TLS client).
type IRCConfig struct {
	Enabled bool   `toml:"enabled"`
	Server  string `toml:"server"`
	Port    int    `toml:"port"` // default 6697
	// TLS defaults to true. Plaintext is accepted only without a
	// sasl_password, or to a loopback server.
	TLS          bool   `toml:"tls"`
	Nick         string `toml:"nick"`
	SASLUser     string `toml:"sasl_user"`     // default nick
	SASLPassword string `toml:"sasl_password"` // env: OVERKILL_IRC_SASL_PASSWORD
	Channels     string `toml:"channels"`      // comma list, e.g. "#dev,#ops"
	// RequireMention: in channels, only messages that mention the nick
	// are answered. Default true. DMs are always answered.
	RequireMention bool `toml:"require_mention"`
	// AllowedNicks (comma list) limits who is answered. Empty = anyone
	// in the joined channels or in DMs.
	AllowedNicks string `toml:"allowed_nicks"`
	// NotifyTarget is a "#channel" or nick for unsolicited notifications.
	NotifyTarget string `toml:"notify_target"`
}

// IRC defaults.
const DefaultIRCPort = 6697

// DefaultIRCConfig is the [gateways.irc] section Default() starts from;
// tls and require_mention are true so a config that omits them stays safe.
func DefaultIRCConfig() IRCConfig {
	return IRCConfig{Port: DefaultIRCPort, TLS: true, RequireMention: true}
}

// Resolved fills defaults and the OVERKILL_IRC_SASL_PASSWORD fallback.
func (c IRCConfig) Resolved() IRCConfig {
	c.Server = strings.TrimSpace(c.Server)
	c.Nick = strings.TrimSpace(c.Nick)
	c.SASLUser = strings.TrimSpace(c.SASLUser)
	c.NotifyTarget = strings.TrimSpace(c.NotifyTarget)
	if c.Port <= 0 {
		c.Port = DefaultIRCPort
	}
	if c.SASLPassword == "" {
		c.SASLPassword = os.Getenv("OVERKILL_IRC_SASL_PASSWORD")
	}
	return c
}

// ChannelList returns the configured channels.
func (c IRCConfig) ChannelList() []string { return splitCommaList(c.Channels) }

// AllowedNickList returns the configured allowed nicks.
func (c IRCConfig) AllowedNickList() []string { return splitCommaList(c.AllowedNicks) }

// Check reports the first reason the IRC config cannot start.
func (c IRCConfig) Check() error {
	r := c.Resolved()
	if r.Server == "" {
		return fmt.Errorf("gateways.irc.server is required")
	}
	if r.Port > 65535 {
		return fmt.Errorf("gateways.irc.port out of range")
	}
	if !validIRCNick(r.Nick) {
		return fmt.Errorf("gateways.irc.nick must be a valid IRC nick, got %q", r.Nick)
	}
	if !r.TLS && r.SASLPassword != "" && !IsLoopbackHost(r.Server) {
		return fmt.Errorf("gateways.irc.tls = false would send sasl_password in clear text to %q; turn tls on", r.Server)
	}
	for _, ch := range r.ChannelList() {
		if len(ch) < 2 || (ch[0] != '#' && ch[0] != '&') {
			return fmt.Errorf("gateways.irc.channels entry %q must start with # or &", ch)
		}
	}
	for _, n := range r.AllowedNickList() {
		if !validIRCNick(n) {
			return fmt.Errorf("gateways.irc.allowed_nicks entry %q is not a valid nick", n)
		}
	}
	return nil
}

func validIRCNick(n string) bool {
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
