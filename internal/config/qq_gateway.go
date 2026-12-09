package config

import (
	"fmt"
	"os"
	"strings"
)

// ── QQ official bot ────────────────────────────────────────────────────

// QQConfig governs the optional QQ official bot gateway (bot.q.qq.com):
// events arrive over the WebSocket gateway; replies use the v2 message
// APIs with an access token from app_id + client_secret.
type QQConfig struct {
	Enabled      bool   `toml:"enabled"`
	AppID        string `toml:"app_id"`
	ClientSecret string `toml:"client_secret"` // env: OVERKILL_QQ_CLIENT_SECRET
	// Sandbox uses the sandbox OpenAPI host (only sandbox members/groups
	// can talk to the bot).
	Sandbox bool `toml:"sandbox"`
	// AllowedUsers (comma list of user openids) optionally limits who is
	// answered. Empty = everyone who can message the bot.
	AllowedUsers string `toml:"allowed_users"`
	// NotifyUser is a user openid for unsolicited (active) messages.
	NotifyUser string `toml:"notify_user"`
}

// Resolved trims fields and applies the OVERKILL_QQ_CLIENT_SECRET fallback.
func (c QQConfig) Resolved() QQConfig {
	c.AppID = strings.TrimSpace(c.AppID)
	c.NotifyUser = strings.TrimSpace(c.NotifyUser)
	if c.ClientSecret == "" {
		c.ClientSecret = os.Getenv("OVERKILL_QQ_CLIENT_SECRET")
	}
	return c
}

// AllowedUserList returns the allowed openids.
func (c QQConfig) AllowedUserList() []string { return splitCommaList(c.AllowedUsers) }

// Check reports the first reason the QQ config cannot start.
func (c QQConfig) Check() error {
	r := c.Resolved()
	if r.AppID == "" {
		return fmt.Errorf("gateways.qq.app_id is required")
	}
	for _, ch := range r.AppID {
		if ch < '0' || ch > '9' {
			return fmt.Errorf("gateways.qq.app_id must be the numeric AppID, got %q", r.AppID)
		}
	}
	if r.ClientSecret == "" {
		return fmt.Errorf("gateways.qq.client_secret is required (or set OVERKILL_QQ_CLIENT_SECRET)")
	}
	return nil
}
