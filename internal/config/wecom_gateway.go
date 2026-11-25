package config

import (
	"fmt"
	"os"
	"strings"
)

// ── WeCom (WeChat Work) ────────────────────────────────────────────────

// WeComConfig governs the optional WeCom self-built app gateway: WeCom
// calls the callback URL (path /wecom/callback) with encrypted messages;
// replies go out through message/send.
type WeComConfig struct {
	Enabled    bool   `toml:"enabled"`
	CorpID     string `toml:"corp_id"`
	CorpSecret string `toml:"corp_secret"` // env: OVERKILL_WECOM_CORP_SECRET
	AgentID    int    `toml:"agent_id"`
	// Token and EncodingAESKey come from the app's "receive messages"
	// (接收消息) API settings.
	Token          string `toml:"token"`
	EncodingAESKey string `toml:"encoding_aes_key"`
	// Listen is the local address of the callback server. Default
	// 127.0.0.1:8791. Put an https reverse proxy or tunnel in front.
	Listen string `toml:"listen"`
	// AllowedUsers (comma list of WeCom userids) optionally narrows who is
	// answered beyond the app's visibility range.
	AllowedUsers string `toml:"allowed_users"`
	// NotifyUser is the userid that receives unsolicited notifications.
	NotifyUser string `toml:"notify_user"`
}

// WeCom defaults.
const DefaultWeComListen = "127.0.0.1:8791"

// Resolved fills defaults and the OVERKILL_WECOM_CORP_SECRET fallback.
func (c WeComConfig) Resolved() WeComConfig {
	c.CorpID = strings.TrimSpace(c.CorpID)
	c.Token = strings.TrimSpace(c.Token)
	c.EncodingAESKey = strings.TrimSpace(c.EncodingAESKey)
	c.Listen = strings.TrimSpace(c.Listen)
	c.NotifyUser = strings.TrimSpace(c.NotifyUser)
	if c.CorpSecret == "" {
		c.CorpSecret = os.Getenv("OVERKILL_WECOM_CORP_SECRET")
	}
	if c.Listen == "" {
		c.Listen = DefaultWeComListen
	}
	return c
}

// AllowedUserList returns the allowed userids.
func (c WeComConfig) AllowedUserList() []string { return splitCommaList(c.AllowedUsers) }

// Check reports the first reason the WeCom config cannot start.
func (c WeComConfig) Check() error {
	r := c.Resolved()
	switch {
	case r.CorpID == "":
		return fmt.Errorf("gateways.wecom.corp_id is required")
	case r.CorpSecret == "":
		return fmt.Errorf("gateways.wecom.corp_secret is required (or set OVERKILL_WECOM_CORP_SECRET)")
	case r.AgentID <= 0:
		return fmt.Errorf("gateways.wecom.agent_id is required")
	case r.Token == "":
		return fmt.Errorf("gateways.wecom.token is required (the callback Token)")
	case len(r.EncodingAESKey) != 43:
		return fmt.Errorf("gateways.wecom.encoding_aes_key must be the 43-character EncodingAESKey")
	}
	return checkGatewayListen("gateways.wecom.listen", r.Listen)
}
