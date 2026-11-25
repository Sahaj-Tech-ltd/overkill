package config

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// Webhook-based gateways (Teams, Google Chat, LINE, Feishu) share one
// local HTTP listener, [gateways] webhook_listen (default
// 127.0.0.1:8789). The vendors must reach it over public HTTPS, so point
// a Cloudflare Tunnel, Tailscale Funnel, ngrok or reverse proxy at it and
// register https://<public-host>/<path> with each vendor:
//
//	Teams        /teams       (Azure Bot "Messaging endpoint")
//	Google Chat  /googlechat  (Chat API "HTTP endpoint URL")
//	LINE         /line        (Messaging API "Webhook URL")
//	Feishu/Lark  /feishu      (Event subscription "Request URL")
//
// DingTalk uses Stream mode (an outbound WebSocket) and needs no URL.

// DefaultWebhookListen is the default [gateways] webhook_listen address.
const DefaultWebhookListen = "127.0.0.1:8789"

// WebhookListenAddr returns webhook_listen or its default.
func (g GatewayConfig) WebhookListenAddr() string {
	if a := strings.TrimSpace(g.WebhookListen); a != "" {
		return a
	}
	return DefaultWebhookListen
}

// WebhookGatewaysEnabled lists the enabled gateways that need the shared
// webhook listener.
func (g GatewayConfig) WebhookGatewaysEnabled() []string {
	var out []string
	if g.Teams.Enabled {
		out = append(out, "teams")
	}
	if g.GoogleChat.Enabled {
		out = append(out, "googlechat")
	}
	if g.Line.Enabled {
		out = append(out, "line")
	}
	if g.Feishu.Enabled {
		out = append(out, "feishu")
	}
	return out
}

// CheckWebhookListen validates webhook_listen as host:port.
func (g GatewayConfig) CheckWebhookListen() error {
	addr := g.WebhookListenAddr()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("gateways.webhook_listen must be host:port (e.g. %s), got %q", DefaultWebhookListen, addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("gateways.webhook_listen port out of range in %q", addr)
	}
	return nil
}

// WebhookListenIsLoopback reports whether webhook_listen binds loopback only.
func (g GatewayConfig) WebhookListenIsLoopback() bool {
	host, _, err := net.SplitHostPort(g.WebhookListenAddr())
	if err != nil {
		return false
	}
	if IsLoopbackHost(host) {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func envIfEmpty(v, key string) string {
	if strings.TrimSpace(v) == "" {
		return os.Getenv(key)
	}
	return v
}

// ── Microsoft Teams ─────────────────────────────────────────────────────

// TeamsConfig governs the Microsoft Teams gateway (Azure Bot Framework).
// Messaging endpoint: https://<public-host>/teams on webhook_listen.
type TeamsConfig struct {
	Enabled bool `toml:"enabled"`
	// AppID is the bot's Microsoft App ID (Azure Bot resource).
	AppID string `toml:"app_id"`
	// AppPassword is the app's client secret. env: OVERKILL_TEAMS_APP_PASSWORD
	AppPassword string `toml:"app_password"`
	// TenantID makes the bot single-tenant: tokens come from this tenant
	// and messages from other tenants are ignored. Empty = multi-tenant.
	TenantID string `toml:"tenant_id"`
	// RequireMention ignores group chat / channel messages that do not
	// @mention the bot. Personal chats always work. Default true.
	RequireMention bool `toml:"require_mention"`
	// AllowedUsers is a comma-separated list of Entra object IDs (or
	// Teams "29:..." IDs) allowed to drive the agent. Empty = anyone who
	// can reach the bot.
	AllowedUsers string `toml:"allowed_users"`
	// NotifyConversationID receives unsolicited notifications (§7.1
	// Layer 6). Empty = no Teams push delivery.
	NotifyConversationID string `toml:"notify_conversation_id"`
}

// Resolved trims fields and applies the env fallback.
func (t TeamsConfig) Resolved() TeamsConfig {
	t.AppID = strings.TrimSpace(t.AppID)
	t.TenantID = strings.TrimSpace(t.TenantID)
	t.NotifyConversationID = strings.TrimSpace(t.NotifyConversationID)
	t.AppPassword = envIfEmpty(t.AppPassword, "OVERKILL_TEAMS_APP_PASSWORD")
	return t
}

// Check reports the first reason the Teams config cannot start.
func (t TeamsConfig) Check() error {
	r := t.Resolved()
	if r.AppID == "" {
		return fmt.Errorf("gateways.teams.app_id is required (the Azure Bot's Microsoft App ID)")
	}
	if r.AppPassword == "" {
		return fmt.Errorf("gateways.teams.app_password is required (or set OVERKILL_TEAMS_APP_PASSWORD)")
	}
	if strings.ContainsAny(r.AppID, " /?#") {
		return fmt.Errorf("gateways.teams.app_id %q is not an app ID", r.AppID)
	}
	if r.TenantID != "" && strings.ContainsAny(r.TenantID, " /?#") {
		return fmt.Errorf("gateways.teams.tenant_id %q is not a tenant ID or domain", r.TenantID)
	}
	return nil
}

// ── Google Chat ─────────────────────────────────────────────────────────

// GoogleChatConfig governs the Google Chat app gateway.
// HTTP endpoint: https://<public-host>/googlechat on webhook_listen.
type GoogleChatConfig struct {
	Enabled bool `toml:"enabled"`
	// ServiceAccountJSON is the full JSON key of the app's service account
	// (used to send answers that take longer than ~25 s and notifications).
	// Optional: without it only quick answers are delivered.
	// env: OVERKILL_GOOGLECHAT_SERVICE_ACCOUNT_JSON
	ServiceAccountJSON string `toml:"service_account_json"`
	// Audience is the Chat app's "Authentication Audience": the Cloud
	// project number (recommended) or the exact HTTP endpoint URL.
	Audience string `toml:"audience"`
	// AddonEmail is only for Chat apps built as Google Workspace add-ons
	// (URL audience): the service-<number>@gcp-sa-gsuiteaddons... address
	// shown in the Chat API connection settings.
	AddonEmail string `toml:"addon_email"`
	// AllowedUsers is a comma-separated list of "users/<id>" names or
	// email addresses allowed to drive the agent. Empty = anyone who can
	// message the app.
	AllowedUsers string `toml:"allowed_users"`
	// NotifySpace ("spaces/AAAA...") receives unsolicited notifications.
	// Needs service_account_json.
	NotifySpace string `toml:"notify_space"`
}

// Resolved trims fields and applies the env fallback.
func (g GoogleChatConfig) Resolved() GoogleChatConfig {
	g.Audience = strings.TrimSpace(g.Audience)
	g.AddonEmail = strings.TrimSpace(g.AddonEmail)
	g.NotifySpace = strings.TrimSpace(g.NotifySpace)
	g.ServiceAccountJSON = strings.TrimSpace(envIfEmpty(g.ServiceAccountJSON, "OVERKILL_GOOGLECHAT_SERVICE_ACCOUNT_JSON"))
	return g
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Check reports the first reason the Google Chat config cannot start.
func (g GoogleChatConfig) Check() error {
	r := g.Resolved()
	if r.Audience == "" {
		return fmt.Errorf("gateways.googlechat.audience is required (the Cloud project number, or the endpoint URL)")
	}
	if !isDigits(r.Audience) && !strings.HasPrefix(r.Audience, "https://") {
		return fmt.Errorf("gateways.googlechat.audience must be the project number or an https:// endpoint URL, got %q", r.Audience)
	}
	if r.AddonEmail != "" && !validEmailAddress(r.AddonEmail) {
		return fmt.Errorf("gateways.googlechat.addon_email must be an email address, got %q", r.AddonEmail)
	}
	if r.ServiceAccountJSON != "" {
		var sa struct {
			ClientEmail string `json:"client_email"`
			PrivateKey  string `json:"private_key"`
		}
		if err := json.Unmarshal([]byte(r.ServiceAccountJSON), &sa); err != nil {
			return fmt.Errorf("gateways.googlechat.service_account_json is not valid JSON (paste the whole key file)")
		}
		if sa.ClientEmail == "" || sa.PrivateKey == "" {
			return fmt.Errorf("gateways.googlechat.service_account_json needs client_email and private_key")
		}
		if b, _ := pem.Decode([]byte(sa.PrivateKey)); b == nil {
			return fmt.Errorf("gateways.googlechat.service_account_json private_key is not PEM")
		}
	}
	if r.NotifySpace != "" && !strings.HasPrefix(r.NotifySpace, "spaces/") {
		return fmt.Errorf("gateways.googlechat.notify_space must look like spaces/AAAA..., got %q", r.NotifySpace)
	}
	return nil
}

// ── LINE ────────────────────────────────────────────────────────────────

// LineConfig governs the LINE Messaging API gateway.
// Webhook URL: https://<public-host>/line on webhook_listen.
type LineConfig struct {
	Enabled bool `toml:"enabled"`
	// ChannelSecret signs webhooks. env: OVERKILL_LINE_CHANNEL_SECRET
	ChannelSecret string `toml:"channel_secret"`
	// ChannelAccessToken (long-lived) sends replies.
	// env: OVERKILL_LINE_CHANNEL_ACCESS_TOKEN
	ChannelAccessToken string `toml:"channel_access_token"`
	// RequireMention ignores group/room messages that do not @mention
	// the bot. One-on-one chats always work. Default true.
	RequireMention bool `toml:"require_mention"`
	// AllowedUsers is a comma-separated list of LINE user IDs ("U...")
	// allowed to drive the agent. Empty = anyone who adds the bot.
	AllowedUsers string `toml:"allowed_users"`
	// NotifyTo is a user, group or room ID for unsolicited notifications.
	NotifyTo string `toml:"notify_to"`
}

// Resolved trims fields and applies env fallbacks.
func (l LineConfig) Resolved() LineConfig {
	l.ChannelSecret = strings.TrimSpace(envIfEmpty(l.ChannelSecret, "OVERKILL_LINE_CHANNEL_SECRET"))
	l.ChannelAccessToken = strings.TrimSpace(envIfEmpty(l.ChannelAccessToken, "OVERKILL_LINE_CHANNEL_ACCESS_TOKEN"))
	l.NotifyTo = strings.TrimSpace(l.NotifyTo)
	return l
}

// Check reports the first reason the LINE config cannot start.
func (l LineConfig) Check() error {
	r := l.Resolved()
	if r.ChannelSecret == "" {
		return fmt.Errorf("gateways.line.channel_secret is required (or set OVERKILL_LINE_CHANNEL_SECRET)")
	}
	if r.ChannelAccessToken == "" {
		return fmt.Errorf("gateways.line.channel_access_token is required (or set OVERKILL_LINE_CHANNEL_ACCESS_TOKEN)")
	}
	return nil
}

// ── Feishu / Lark ───────────────────────────────────────────────────────

// FeishuConfig governs the Feishu / Lark bot gateway (HTTP event callback).
// Request URL: https://<public-host>/feishu on webhook_listen.
type FeishuConfig struct {
	Enabled bool   `toml:"enabled"`
	AppID   string `toml:"app_id"`
	// AppSecret: env OVERKILL_FEISHU_APP_SECRET
	AppSecret string `toml:"app_secret"`
	// VerificationToken from "Events & Callbacks > Encryption Strategy".
	VerificationToken string `toml:"verification_token"`
	// EncryptKey (recommended) turns on encrypted, signed events; plain
	// events are then refused. env: OVERKILL_FEISHU_ENCRYPT_KEY
	EncryptKey string `toml:"encrypt_key"`
	// Domain is "feishu" (open.feishu.cn, default) or "lark"
	// (open.larksuite.com).
	Domain string `toml:"domain"`
	// RequireMention ignores group messages that do not @mention the bot.
	// Direct chats always work. Default true.
	RequireMention bool `toml:"require_mention"`
	// AllowedUsers is a comma-separated list of open_id ("ou_...") or
	// user_id values allowed to drive the agent. Empty = anyone in chats
	// with the bot.
	AllowedUsers string `toml:"allowed_users"`
	// NotifyChatID ("oc_...") receives unsolicited notifications.
	NotifyChatID string `toml:"notify_chat_id"`
}

// Resolved trims fields, lower-cases Domain (default "feishu") and applies
// env fallbacks.
func (f FeishuConfig) Resolved() FeishuConfig {
	f.AppID = strings.TrimSpace(f.AppID)
	f.AppSecret = envIfEmpty(f.AppSecret, "OVERKILL_FEISHU_APP_SECRET")
	f.EncryptKey = envIfEmpty(f.EncryptKey, "OVERKILL_FEISHU_ENCRYPT_KEY")
	f.VerificationToken = strings.TrimSpace(f.VerificationToken)
	f.Domain = strings.ToLower(strings.TrimSpace(f.Domain))
	if f.Domain == "" {
		f.Domain = "feishu"
	}
	f.NotifyChatID = strings.TrimSpace(f.NotifyChatID)
	return f
}

// Check reports the first reason the Feishu config cannot start.
func (f FeishuConfig) Check() error {
	r := f.Resolved()
	if r.AppID == "" {
		return fmt.Errorf("gateways.feishu.app_id is required")
	}
	if r.AppSecret == "" {
		return fmt.Errorf("gateways.feishu.app_secret is required (or set OVERKILL_FEISHU_APP_SECRET)")
	}
	if r.VerificationToken == "" {
		return fmt.Errorf("gateways.feishu.verification_token is required (Events & Callbacks > Encryption Strategy)")
	}
	if r.Domain != "feishu" && r.Domain != "lark" {
		return fmt.Errorf("gateways.feishu.domain must be feishu or lark, got %q", r.Domain)
	}
	return nil
}

// ── DingTalk ────────────────────────────────────────────────────────────

// DingTalkConfig governs the DingTalk robot gateway in Stream mode (an
// outbound WebSocket; no public URL needed).
type DingTalkConfig struct {
	Enabled bool `toml:"enabled"`
	// ClientID is the app's Client ID (formerly AppKey).
	ClientID string `toml:"client_id"`
	// ClientSecret (formerly AppSecret). env: OVERKILL_DINGTALK_CLIENT_SECRET
	ClientSecret string `toml:"client_secret"`
	// RobotCode identifies the robot for OpenAPI sends. Default client_id.
	RobotCode string `toml:"robot_code"`
	// RequireMention ignores group messages where the robot is not
	// @mentioned. One-on-one chats always work. Default true.
	RequireMention bool `toml:"require_mention"`
	// AllowedUsers is a comma-separated list of staff IDs allowed to drive
	// the agent. Empty = anyone in chats with the robot.
	AllowedUsers string `toml:"allowed_users"`
	// NotifyTo receives unsolicited notifications: a group
	// openConversationId ("cid...") or a user's staff ID.
	NotifyTo string `toml:"notify_to"`
}

// Resolved trims fields, applies the env fallback and defaults RobotCode.
func (d DingTalkConfig) Resolved() DingTalkConfig {
	d.ClientID = strings.TrimSpace(d.ClientID)
	d.ClientSecret = envIfEmpty(d.ClientSecret, "OVERKILL_DINGTALK_CLIENT_SECRET")
	d.RobotCode = strings.TrimSpace(d.RobotCode)
	if d.RobotCode == "" {
		d.RobotCode = d.ClientID
	}
	d.NotifyTo = strings.TrimSpace(d.NotifyTo)
	return d
}

// Check reports the first reason the DingTalk config cannot start.
func (d DingTalkConfig) Check() error {
	r := d.Resolved()
	if r.ClientID == "" {
		return fmt.Errorf("gateways.dingtalk.client_id is required")
	}
	if r.ClientSecret == "" {
		return fmt.Errorf("gateways.dingtalk.client_secret is required (or set OVERKILL_DINGTALK_CLIENT_SECRET)")
	}
	return nil
}

// AllowedUserSet splits a comma/space/semicolon separated allowed_users
// value into a set (empty set = no restriction).
func AllowedUserSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if f = strings.TrimSpace(f); f != "" {
			out[f] = true
		}
	}
	return out
}
