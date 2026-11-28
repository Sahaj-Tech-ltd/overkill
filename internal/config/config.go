package config

import (
	"path/filepath"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/instructions"
)

// ThinkingLevel controls how much internal reasoning/thinking the model
// exposes. Not all providers support all levels — unsupported levels
// are silently downgraded to the nearest supported option.
type ThinkingLevel string

const (
	ThinkingOff     ThinkingLevel = "off"
	ThinkingMinimal ThinkingLevel = "minimal"
	ThinkingLow     ThinkingLevel = "low"
	ThinkingMedium  ThinkingLevel = "medium"
	ThinkingHigh    ThinkingLevel = "high"
	ThinkingXHigh   ThinkingLevel = "x-high"
)

// ThinkingBudgetTokens maps each ThinkingLevel to a budget_tokens value
// for Anthropic (and any other provider that uses token-budget thinking).
func (t ThinkingLevel) BudgetTokens() int {
	switch t {
	case ThinkingMinimal:
		return 1024
	case ThinkingLow:
		return 2048
	case ThinkingMedium:
		return 4096
	case ThinkingHigh:
		return 8192
	case ThinkingXHigh:
		return 16384
	default:
		return 0
	}
}

// Valid returns whether the level is a known value.
func (t ThinkingLevel) Valid() bool {
	switch t {
	case ThinkingOff, ThinkingMinimal, ThinkingLow, ThinkingMedium, ThinkingHigh, ThinkingXHigh:
		return true
	default:
		return false
	}
}

// Next returns the next level in the cycle. Wraps from x-high back to off.
func (t ThinkingLevel) Next() ThinkingLevel {
	switch t {
	case ThinkingOff:
		return ThinkingMinimal
	case ThinkingMinimal:
		return ThinkingLow
	case ThinkingLow:
		return ThinkingMedium
	case ThinkingMedium:
		return ThinkingHigh
	case ThinkingHigh:
		return ThinkingXHigh
	case ThinkingXHigh:
		return ThinkingOff
	default:
		return ThinkingOff
	}
}

// AutoMemoryConfig enables provider-backed extraction only by explicit opt-in.
type AutoMemoryConfig struct {
	Enabled        bool `toml:"enabled"`
	MinNewMessages int  `toml:"min_new_messages"`
}

type Config struct {
	// sourcePath is immutable loaded-profile identity, never serialized.
	sourcePath     string
	secretBindings map[string]secretBinding
	AutoMemory     AutoMemoryConfig  `toml:"auto_memory"`
	Version        int               `toml:"version"`
	Agent          AgentConfig       `toml:"agent"`
	Thinking       ThinkingConfig    `toml:"thinking"`
	Providers      []ProviderConfig  `toml:"providers"`
	TTS            TTSConfig         `toml:"tts"`
	Personality    PersonalityConfig `toml:"personality"`
	Security       SecurityConfig    `toml:"security"`
	Session        SessionConfig     `toml:"session"`
	Cost           CostConfig        `toml:"cost"`
	Compaction     CompactionConfig  `toml:"compaction"`
	MCP            MCPConfig         `toml:"mcp"`
	LSP            LSPConfig         `toml:"lsp"`
	Skills         SkillsConfig      `toml:"skills"`
	UI             UIConfig          `toml:"ui"`
	Sync           SyncConfig        `toml:"sync"`
	Share          ShareConfig       `toml:"share"`
	ACP            ACPConfig         `toml:"acp"`
	Plugins        PluginsConfig     `toml:"plugins"`
	Slack          SlackConfig       `toml:"slack"`
	Gateways       GatewayConfig     `toml:"gateways"`
	Cron           CronConfig        `toml:"cron"`
	Vision         VisionConfig      `toml:"vision"`
	Browser        BrowserConfig     `toml:"browser"`
	Rewriter       RewriterConfig    `toml:"rewriter"`
	Ouroboros      OuroborosConfig   `toml:"ouroboros"`
	TestQuality    TestQualityConfig `toml:"test_quality"`
	RedTeam        RedTeamConfig     `toml:"red_team"`
	ImageGen       ImageGenConfig    `toml:"image_gen"`
	MediaGen       MediaGenConfig    `toml:"media_gen"`
	Delegate       DelegateConfig    `toml:"delegate"`

	// DatabaseURL is the PostgreSQL connection string for persistent stores
	// (learning corrections, etc.). Falls back to DATABASE_URL env var.
	// Example: "postgres://user:***@localhost:5432/overkill?sslmode=disable"
	DatabaseURL   string              `toml:"database_url"`
	LocalDatabase LocalDatabaseConfig `toml:"local_database"`
}

// LocalDatabaseConfig explicitly opts ordinary commands into a private, persistent
// PostgreSQL cluster. An external DATABASE_URL/database_url always takes priority.
// BinDir must point to already-installed postgres, initdb, and pg_ctl binaries.
type LocalDatabaseConfig struct {
	Enabled bool   `toml:"enabled"`
	BinDir  string `toml:"bin_dir"`
	DataDir string `toml:"data_dir"`
}

// ThinkingConfig governs extended thinking / chain-of-thought visibility.
// Providers that support thinking (Anthropic, DeepSeek R1, OpenAI o-series)
// surface internal reasoning tokens as the agent streams.
type ThinkingConfig struct {
	// Level sets the thinking budget. Supported values:
	// off, minimal, low, medium, high, x-high.
	// Default is "off" (no thinking tokens surfaced).
	Level ThinkingLevel `toml:"level"`
}

// OuroborosConfig governs the Ouroboros adversarial-review wall
// (master plan §6.5 Wall 1). The wall MUST run against a different
// provider/model than the main agent — otherwise it's just the agent
// grading its own homework. Off by default.
type OuroborosConfig struct {
	Enabled    bool   `toml:"enabled"`
	Provider   string `toml:"provider"`    // e.g. "openai", "anthropic"
	Model      string `toml:"model"`       // model id on the review provider
	APIKey     string `toml:"api_key"`     // falls back to <PROVIDER>_API_KEY
	BaseURL    string `toml:"base_url"`    // optional override
	StrictMode bool   `toml:"strict_mode"` // when true, warnings also block
	// SystemPrompt overrides the default adversarial reviewer prompt.
	// When empty, the built-in prompt is used.
	SystemPrompt string `toml:"system_prompt"`
}

// TestQualityConfig governs the test-quality wall, which runs after the
// agent writes a Go *_test.go file and reports weak tests back to it (no test
// functions, no edge or error cases). It reads source only; it does not run
// tests or measure coverage.
type TestQualityConfig struct {
	// Enabled turns the wall on (default true; set false to skip it).
	Enabled *bool `toml:"enabled,omitempty"`
	// MinCoverage (0-1) asks for measured statement coverage. The post-write
	// check has no coverage profile, so a non-zero value only adds a note
	// that coverage could not be measured. Default 0.
	MinCoverage float64 `toml:"min_coverage,omitempty"`
	// RequireTests treats an empty test file as a failure instead of a
	// warning. Default false.
	RequireTests bool `toml:"require_tests,omitempty"`
	// StrictMode reports every finding as a failure. Default false.
	StrictMode bool `toml:"strict_mode,omitempty"`
}

// IsEnabled reports test_quality.enabled (default true).
func (c TestQualityConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// RedTeamConfig governs the red-team adversarial test generator
// (master plan §6.5, Wall 1 extension). Unlike Ouroboros (which
// reviews code for bugs), RedTeam writes and runs actual adversarial
// tests. The generator MUST use a separate provider/model from the
// build agent — otherwise it's the agent trying to break its own code.
// Off by default.
type RedTeamConfig struct {
	Enabled  bool   `toml:"enabled"`
	Provider string `toml:"provider"`  // e.g. "deepseek", "openai"
	Model    string `toml:"model"`     // model id on the test-gen provider
	APIKey   string `toml:"api_key"`   // falls back to <PROVIDER>_API_KEY
	BaseURL  string `toml:"base_url"`  // optional override
	MaxTests int    `toml:"max_tests"` // max tests per changed file (default 5)
	// SystemPrompt overrides the default adversarial test generator prompt.
	// When empty, the built-in prompt is used.
	SystemPrompt string `toml:"system_prompt"`
}

// ImageGenConfig governs text-to-image generation (image_gen tool).
// Provider can be "openai" (DALL-E 3), "stability" (Stability AI),
// or "replicate" (Flux Schnell). API keys fall back to env vars:
// OPENAI_API_KEY, STABILITY_API_KEY, REPLICATE_API_TOKEN.
type ImageGenConfig struct {
	Provider       string `toml:"provider"`        // "openai" | "stability" | "replicate"
	OpenAIKey      string `toml:"openai_key"`      // falls back to OPENAI_API_KEY
	StabilityKey   string `toml:"stability_key"`   // falls back to STABILITY_API_KEY
	ReplicateToken string `toml:"replicate_token"` // falls back to REPLICATE_API_TOKEN
}

// Default fal.ai endpoints for generate_video and generate_music. They are
// written into new configs by Default and used when [media_gen] leaves a
// model empty; change them in config.toml, not here, to switch models.
const (
	DefaultFalQueueURL          = "https://queue.fal.run"
	DefaultFalVideoModel        = "fal-ai/kling-video/v3/pro/text-to-video"
	DefaultFalImageToVideoModel = "fal-ai/kling-video/v3/pro/image-to-video"
	DefaultFalMusicModel        = "fal-ai/stable-audio-25/text-to-audio"
	DefaultMediaGenTimeoutSec   = 600
)

// MediaGenConfig governs video and music generation (generate_video and
// generate_music) through fal.ai's queue API. The key falls back to FAL_KEY.
// Input field names differ between fal models, so the duration and image
// field names are configurable alongside the model ids.
type MediaGenConfig struct {
	FalKey            string `toml:"fal_key"`              // falls back to FAL_KEY
	QueueURL          string `toml:"queue_url"`            // default https://queue.fal.run
	VideoModel        string `toml:"video_model"`          // text-to-video endpoint id
	ImageToVideoModel string `toml:"image_to_video_model"` // used when image_path is given
	MusicModel        string `toml:"music_model"`          // text-to-music endpoint id
	// VideoDurationField is sent as a string ("5"); default "duration".
	VideoDurationField string `toml:"video_duration_field"`
	// ImageField carries the start frame for image-to-video; default "start_image_url".
	ImageField string `toml:"image_field"`
	// MusicDurationField is sent as an integer; default "seconds_total".
	MusicDurationField string `toml:"music_duration_field"`
	// TimeoutSeconds bounds queue wait plus download; default 600 (10 min).
	TimeoutSeconds int `toml:"timeout_seconds"`
	// OutputDir receives generated files; default the system temp directory.
	OutputDir string `toml:"output_dir"`
}

// DelegateConfig sets defaults for `overkill delegate`. Flags override them.
type DelegateConfig struct {
	// Isolate runs each delegated sub-agent in its own git worktree and branch.
	Isolate bool `toml:"isolate"`
	// Merge merges an isolated sub-agent's branch back when it finished
	// cleanly and the merge has no conflicts.
	Merge bool `toml:"merge"`
	// Keep leaves a failed sub-agent's worktree and branch in place.
	Keep bool `toml:"keep"`
}

// TTSConfig governs text-to-speech settings for the tts.speak tool.
type TTSConfig struct {
	Provider      string `toml:"provider"`       // default provider: "edge"|"kittentts"|"openai"|"elevenlabs"
	OpenAIKey     string `toml:"openai_key"`     // falls back to OPENAI_API_KEY
	ElevenLabsKey string `toml:"elevenlabs_key"` // falls back to ELEVENLABS_API_KEY
	Voice         string `toml:"voice"`          // default voice for the provider
}

// RewriterConfig governs the prompt rewriter middleware (master plan §4.10).
// Disabled by default. When Enabled is true the agent pipes each user message
// through the rewriter before constructing the provider request.
type RewriterConfig struct {
	Enabled          bool   `toml:"enabled"`
	StripSycophancy  bool   `toml:"strip_sycophancy"`
	AntiPatternGuard bool   `toml:"anti_pattern_guard"`
	LLMRewrite       bool   `toml:"llm_rewrite"`
	Model            string `toml:"model"`
}

// BrowserConfig governs the agentic browser. Off by default — tools are not
// registered when Enabled is false.
type BrowserConfig struct {
	Enabled      bool          `toml:"enabled"`
	Headless     bool          `toml:"headless"`
	ChromePath   string        `toml:"chrome_path"`
	UserAgent    string        `toml:"user_agent"`
	AllowedHosts []string      `toml:"allowed_hosts"`
	BlockedHosts []string      `toml:"blocked_hosts"`
	Timeout      time.Duration `toml:"timeout"`
}

// SlackConfig governs the optional Slack bot gateway.
// Off by default; tokens may also come from SLACK_BOT_TOKEN /
// SLACK_APP_TOKEN at runtime.
// Supports Socket Mode (preferred — no public webhook URL needed)
// with fallback to Events API if Socket Mode is unavailable.
type SlackConfig struct {
	Enabled         bool     `toml:"enabled"`
	AppToken        string   `toml:"app_token"`        // xapp-... (Socket Mode)
	BotToken        string   `toml:"bot_token"`        // xoxb-... (Web API)
	AllowedUsers    []string `toml:"allowed_users"`    // empty = all users allowed
	AllowedChannels []string `toml:"allowed_channels"` // empty = all where invited
	// NotifyChannelID is the channel the gateway pushes unsolicited
	// notifications to (§7.1 Layer 6). Empty = no Slack push delivery.
	NotifyChannelID string `toml:"notify_channel_id"`
}

// TelegramConfig governs the optional Telegram bot gateway.
// Off by default; token may also come from TELEGRAM_BOT_TOKEN at runtime.
type TelegramConfig struct {
	Enabled      bool    `toml:"enabled"`
	BotToken     string  `toml:"bot_token"`
	AllowedChats []int64 `toml:"allowed_chats"` // empty = any chat the bot is in
	// NotifyChatID is the chat the gateway pushes unsolicited
	// notifications to (§7.1 Layer 6 task-completion alerts). When
	// zero, Telegram is not used for push delivery even if the
	// gateway is otherwise enabled.
	NotifyChatID int64 `toml:"notify_chat_id"`
}

// BridgeConfig governs the HTTP webhook bridge for sidecar gateways
// (Baileys WhatsApp, discord.js, SMS relays, iMessage bridges).
// Listens on loopback by default; expose only behind a reverse proxy
// if you need remote access.
type BridgeConfig struct {
	Workspace string `toml:"workspace"` // canonical server-side workspace; defaults to startup cwd
	Enabled   bool   `toml:"enabled"`
	Listen    string `toml:"listen"` // default 127.0.0.1:7799
	Token     string `toml:"token"`  // shared secret; empty disables auth
}

// DiscordConfig governs the optional Discord bot gateway.
// Off by default; token may also come from DISCORD_BOT_TOKEN at runtime.
//
// The bot responds in DMs unconditionally and in guild channels only
// when @mentioned. AllowedGuilds/AllowedChannels restrict where the
// bot replies — empty lists mean "any guild/channel the bot can see".
type DiscordConfig struct {
	Enabled         bool     `toml:"enabled"`
	BotToken        string   `toml:"bot_token"`
	AllowedGuilds   []string `toml:"allowed_guilds"`   // empty = any
	AllowedChannels []string `toml:"allowed_channels"` // empty = any
	// RequireMention, when true, makes the bot ignore guild messages
	// that don't @mention it. DMs always work regardless. Default true
	// (set explicitly in config if you want the bot to react to every
	// channel message — usually a bad idea).
	RequireMention bool `toml:"require_mention"`
	// NotifyChannelID is the channel the gateway pushes unsolicited
	// notifications to (§7.1 Layer 6). Empty = no Discord push
	// delivery.
	NotifyChannelID string `toml:"notify_channel_id"`
	// CutoffSec is the sliding window for Discord edit rate limiting
	// in seconds. Default 5.
	CutoffSec int `toml:"cutoff_sec"`
	// CleanupSec is the interval in seconds for cleaning up stale
	// edit rate limit entries. Default 600 (10 minutes).
	CleanupSec int `toml:"cleanup_sec"`
}

// WhatsAppConfig governs the optional WhatsApp gateway. Two backends:
//
//   - "whatsmeow": Go-native unofficial client. Personal use only;
//     TOS gray-area. Strict upgrade over Baileys-Node-sidecar — same
//     posture, no Node runtime. Requires a one-time QR pair via
//     `overkill whatsapp pair`.
//   - "cloud": WhatsApp Business Cloud API. Official, production-
//     grade, paid per conversation at scale. 24h messaging window
//     applies for free-form messages. Requires Meta Business
//     verification + a public HTTPS webhook (reverse proxy).
//
// Backend is a config-level switch — pick at config write time, not
// per-message. Both backends share the same Inbound/Reply contract
// through the gateway dispatcher.
type WhatsAppConfig struct {
	Enabled bool   `toml:"enabled"`
	Backend string `toml:"backend"` // "whatsmeow" | "cloud"

	// AllowedFrom restricts which sender phone numbers the bot
	// responds to (E.164 form, no leading +). Empty = any.
	AllowedFrom []string `toml:"allowed_from"`

	// Whatsmeow sub-config — only consulted when Backend = "whatsmeow".
	Whatsmeow WhatsAppWhatsmeowConfig `toml:"whatsmeow"`
	// Cloud sub-config — only consulted when Backend = "cloud".
	Cloud WhatsAppCloudConfig `toml:"cloud"`
	// NotifyJID is the WhatsApp JID (e.g. "1234567890@s.whatsapp.net")
	// the gateway pushes unsolicited notifications to (§7.1 Layer 6).
	// Empty = no WhatsApp push delivery.
	NotifyJID string `toml:"notify_jid"`
}

// WhatsAppWhatsmeowConfig holds settings for the unofficial backend.
type WhatsAppWhatsmeowConfig struct {
	// StorePath is the SQLite file holding the device keys. Created
	// by `overkill whatsapp pair`. Default: ~/.overkill/whatsapp.db
	StorePath string `toml:"store_path"`
}

// WhatsAppCloudConfig holds settings for the Meta Cloud API backend.
type WhatsAppCloudConfig struct {
	PhoneNumberID string `toml:"phone_number_id"`
	AccessToken   string `toml:"access_token"` // env: WHATSAPP_CLOUD_ACCESS_TOKEN
	AppSecret     string `toml:"app_secret"`   // env: WHATSAPP_CLOUD_APP_SECRET
	VerifyToken   string `toml:"verify_token"` // env: WHATSAPP_CLOUD_VERIFY_TOKEN
	// Listen is the HTTP bind address for the webhook server. Place
	// behind a reverse proxy that terminates HTTPS — Meta only
	// delivers webhooks to HTTPS endpoints. Default from config.DefaultWhatsAppCloudAddr.
	Listen string `toml:"listen"`
	// SeenTTLSec caps how long (in seconds) a seen message ID is
	// remembered for deduplication. Default 600 (10 minutes).
	SeenTTLSec int `toml:"seen_ttl_sec"`
}

// SignalConfig governs the optional Signal gateway via signal-cli REST API.
// Off by default; requires signal-cli daemon running with --rest-api.
type SignalConfig struct {
	Enabled    bool   `toml:"enabled"`
	RestAPIURL string `toml:"rest_api_url"` // default http://localhost:8080
	Account    string `toml:"account"`      // E.164 phone number
	AuthToken  string `toml:"auth_token"`   // Bearer token for signal-cli auth
	// NotifyNumber is the E.164 phone number the gateway pushes
	// unsolicited notifications to (§7.1 Layer 6). Empty = no Signal push delivery.
	NotifyNumber string `toml:"notify_number"`
	// SeenTTLSec caps how long (in seconds) a seen message hash is
	// remembered for deduplication. Default 600 (10 minutes).
	SeenTTLSec int `toml:"seen_ttl_sec"`
}

// MatrixConfig governs the optional Matrix (Element, etc.) gateway via
// raw HTTP against the Matrix Client-Server API. Off by default.
// If AccessToken is empty but Password is set, the bot auto-logs in
// with m.login.password to obtain a token at startup.
type MatrixConfig struct {
	Enabled       bool   `toml:"enabled"`
	HomeserverURL string `toml:"homeserver_url"` // default https://matrix.org
	UserID        string `toml:"user_id"`        // @user:homeserver
	AccessToken   string `toml:"access_token"`   // env: MATRIX_ACCESS_TOKEN
	Password      string `toml:"password"`       // for auto-login if no token
	// NotifyRoomID is the Matrix room ID (e.g. "!abc123:homeserver")
	// the gateway pushes unsolicited notifications to (§7.1 Layer 6).
	// Empty = no Matrix push delivery.
	NotifyRoomID string `toml:"notify_room_id"`
	// SeenTTLSec caps how long (in seconds) a seen event ID is
	// remembered for deduplication. Default 600 (10 minutes).
	SeenTTLSec int `toml:"seen_ttl_sec"`
	// MemberCountTTLSec expires cached member counts so routing decisions
	// don't stay permanently stale after membership changes.
	// Default 300 (5 minutes).
	MemberCountTTLSec int `toml:"member_count_ttl_sec"`
}

// MattermostConfig governs the optional Mattermost bot gateway.
// Uses the Mattermost WebSocket API for real-time events and the
// REST API for posting messages. Off by default.
type MattermostConfig struct {
	Enabled   bool   `toml:"enabled"`
	ServerURL string `toml:"server_url"` // e.g. https://mattermost.example.com
	BotToken  string `toml:"bot_token"`  // env: MATTERMOST_BOT_TOKEN
	TeamName  string `toml:"team_name"`  // team the bot joins
	// NotifyChannelID is the Mattermost channel ID the gateway pushes
	// unsolicited notifications to (§7.1 Layer 6). Empty = no Mattermost push delivery.
	NotifyChannelID string `toml:"notify_channel_id"`
}

// GatewayConfig wires all remote messaging gateways. Each sub-section is
// independently togglable so users can run telegram alone, discord
// alone, whatsapp alone, the bridge alone, or any combination.
type GatewayConfig struct {
	Telegram   TelegramConfig   `toml:"telegram"`
	Discord    DiscordConfig    `toml:"discord"`
	Slack      SlackConfig      `toml:"slack"`
	WhatsApp   WhatsAppConfig   `toml:"whatsapp"`
	Bridge     BridgeConfig     `toml:"bridge"`
	Signal     SignalConfig     `toml:"signal"`
	Matrix     MatrixConfig     `toml:"matrix"`
	Mattermost MattermostConfig `toml:"mattermost"`
	Email      EmailConfig      `toml:"email"` // see email.go
	// Teams, Google Chat, LINE, Feishu and DingTalk: see chat_gateways.go.
	Teams      TeamsConfig      `toml:"teams"`
	GoogleChat GoogleChatConfig `toml:"googlechat"`
	Line       LineConfig       `toml:"line"`
	Feishu     FeishuConfig     `toml:"feishu"`
	DingTalk   DingTalkConfig   `toml:"dingtalk"`
	// WebhookListen is the local address of the shared HTTP listener for
	// webhook gateways (Teams /teams, Google Chat /googlechat, LINE /line,
	// Feishu /feishu). Default 127.0.0.1:8789. Point a public HTTPS URL
	// (Cloudflare Tunnel, Tailscale Funnel, ngrok, reverse proxy) at it.
	WebhookListen string `toml:"webhook_listen"`

	// IRC, iMessage (BlueBubbles), WeCom, QQ and Twilio: *_gateway.go.
	IRC      IRCConfig      `toml:"irc"`
	IMessage IMessageConfig `toml:"imessage"`
	WeCom    WeComConfig    `toml:"wecom"`
	QQ       QQConfig       `toml:"qq"`
	Twilio   TwilioConfig   `toml:"twilio"`

	// MaxTextLen caps the text per inbound message to prevent OOM from
	// huge pastes. Default 100000.
	MaxTextLen int `toml:"max_text_len"`
	// MaxImageBytes caps total image bytes per message. Default 20000000.
	MaxImageBytes int `toml:"max_image_bytes"`
	// RateLimitPerMin is the rate limit per sender per minute. Default 10.
	RateLimitPerMin int `toml:"rate_limit_per_min"`
	// UpdateEveryMs is the batch reply edit interval in milliseconds. Default 750ms.
	UpdateEveryMs int `toml:"update_every_ms"`
	// BackoffInitialSec is the initial backoff in seconds for gateway hub
	// restarts. Default 1.
	BackoffInitialSec int `toml:"backoff_initial_sec"`
	// BackoffMaxSec is the maximum backoff cap in seconds for gateway hub
	// restarts. Default 30.
	BackoffMaxSec int `toml:"backoff_max_sec"`
}

// VisionConfig governs the standalone vision describer used by remote
// gateways for inbound photos and by the vision_describe tool. Off by
// default; provider must be "anthropic" today (more to come).
type VisionConfig struct {
	Enabled  bool   `toml:"enabled"`
	Provider string `toml:"provider"` // "anthropic"
	APIKey   string `toml:"api_key"`  // falls back to ANTHROPIC_API_KEY
	Model    string `toml:"model"`    // e.g. claude-sonnet-4-5-20250929
}

// PluginsConfig governs the subprocess plugin runtime. Disabled is a list
// of plugin names to skip during discovery (used by /plugins toggle).
type PluginsConfig struct {
	Disabled []string `toml:"disabled"`
	Dir      string   `toml:"dir"`
	// Enabled loads installed plugins into every runtime (default true).
	Enabled *bool `toml:"enabled,omitempty"`
	// MaxRestarts is how often a crashing plugin is restarted before it is
	// left stopped until the next launch (default 3).
	MaxRestarts int `toml:"max_restarts,omitempty"`
	// StartTimeoutSec is how long one-shot runs (overkill run, gateway
	// commands) wait for plugins to start before the first turn
	// (default 10). Long-running servers never wait: plugin tools appear
	// as each plugin registers them.
	StartTimeoutSec int `toml:"start_timeout_sec,omitempty"`
	// ContextMaxChars caps the plugin context added to the system prompt
	// each turn (default 8000).
	ContextMaxChars int `toml:"context_max_chars,omitempty"`
	// ContextTimeoutMS bounds each plugin's context.provide call
	// (default 2000).
	ContextTimeoutMS int `toml:"context_timeout_ms,omitempty"`
}

// Plugin runtime defaults (plugins.* keys).
const (
	DefaultPluginMaxRestarts      = 3
	DefaultPluginStartTimeoutSec  = 10
	DefaultPluginContextMaxChars  = 8000
	DefaultPluginContextTimeoutMS = 2000
)

// IsEnabled reports plugins.enabled (default true).
func (c PluginsConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// MaxRestartsOrDefault is plugins.max_restarts or its default.
func (c PluginsConfig) MaxRestartsOrDefault() int {
	if c.MaxRestarts > 0 {
		return c.MaxRestarts
	}
	return DefaultPluginMaxRestarts
}

// StartTimeout is plugins.start_timeout_sec or its default.
func (c PluginsConfig) StartTimeout() time.Duration {
	if c.StartTimeoutSec > 0 {
		return time.Duration(c.StartTimeoutSec) * time.Second
	}
	return DefaultPluginStartTimeoutSec * time.Second
}

// ContextMaxCharsOrDefault is plugins.context_max_chars or its default.
func (c PluginsConfig) ContextMaxCharsOrDefault() int {
	if c.ContextMaxChars > 0 {
		return c.ContextMaxChars
	}
	return DefaultPluginContextMaxChars
}

// ContextTimeout is plugins.context_timeout_ms or its default.
func (c PluginsConfig) ContextTimeout() time.Duration {
	if c.ContextTimeoutMS > 0 {
		return time.Duration(c.ContextTimeoutMS) * time.Millisecond
	}
	return DefaultPluginContextTimeoutMS * time.Millisecond
}

// CronConfig governs the cron scheduler's behaviour. Cron jobs produce
// output asynchronously; we hold that output until the agent is idle.
type CronConfig struct {
	// IdleWindowSec is how long (in seconds) the agent must be idle before
	// buffered cron outputs are flushed through the gateway.
	// Default 300 (5 minutes).
	IdleWindowSec int `toml:"idle_window_sec"`
}

// SyncConfig governs cross-machine session sync. Backend can be one of
// "" (disabled), "file", "s3", or "git".
type SyncConfig struct {
	Backend  string         `toml:"backend"`
	AutoPush bool           `toml:"auto_push"`
	S3       SyncS3Config   `toml:"s3"`
	Git      SyncGitConfig  `toml:"git"`
	File     SyncFileConfig `toml:"file"`
	// PushTimeoutSec is the timeout in seconds for auto-push sync operations.
	// Default 30.
	PushTimeoutSec int `toml:"push_timeout_sec"`
}

type SyncS3Config struct {
	Endpoint  string `toml:"endpoint"`
	Bucket    string `toml:"bucket"`
	Region    string `toml:"region"`
	AccessKey string `toml:"access_key"`
	SecretKey string `toml:"secret_key"`
	Prefix    string `toml:"prefix"`
	UseSSL    bool   `toml:"use_ssl"`
}

type SyncGitConfig struct {
	RemoteURL string `toml:"remote_url"`
	Branch    string `toml:"branch"`
	LocalDir  string `toml:"local_dir"`
}

type SyncFileConfig struct {
	Path string `toml:"path"`
}

// ShareConfig governs the /share command and `overkill share` CLI.
type ShareConfig struct {
	Backend     string `toml:"backend"`      // "gist" | "transfer-sh"
	GitHubToken string `toml:"github_token"` // PAT with gist scope
}

// ACPConfig governs the Agent Communication Protocol server.
type ACPPeerConfig struct {
	Name      string `toml:"name"`
	URL       string `toml:"url"`
	TokenFile string `toml:"token_file"`
}

type ACPConfig struct {
	Peers          []ACPPeerConfig `toml:"peers"`
	Listen         string          `toml:"listen"`
	Token          string          `toml:"token"`
	AllowedOrigins []string        `toml:"allowed_origins"`
	Enabled        bool            `toml:"enabled"`
	// JobWorkers is how many /v1/jobs jobs `overkill acp serve` runs at
	// once. Default 1; values below 1 mean 1.
	JobWorkers int `toml:"job_workers"`
}

// UIConfig controls TUI-level cosmetics. Animations is a soft kill-switch for
// every animated component — useful over slow SSH or in dumb terminals.
type UIConfig struct {
	Animations bool   `toml:"animations"`
	Theme      string `toml:"theme"`
}

type SkillsConfig struct {
	Enabled []string `toml:"enabled"`
}

type MCPConfig struct {
	Servers []MCPServer `toml:"servers"`
}

type MCPServer struct {
	Name    string            `toml:"name"`
	Command string            `toml:"command"`
	Args    []string          `toml:"args"`
	Env     map[string]string `toml:"env"`
	Enabled *bool             `toml:"enabled,omitempty"` // nil preserves legacy default-on; explicit false disables launch.
	// mcpshield capability — empty/zero means "trusted, no caps"
	// (legacy default). Explicit tool lists apply even with trusted=true.
	// Paths require an explicit local workspace and per-tool argument bindings.
	// Users locking down a server set one or more
	// of these to opt into the policy gate.
	PathWorkspace        string              `toml:"path_workspace,omitempty"`         // Local child cwd/base for declared path arguments.
	PathArgumentBindings map[string][]string `toml:"path_argument_bindings,omitempty"` // Tool -> RFC6901 pointers; empty list explicitly means no path inputs.
	AllowedTools         []string            `toml:"allowed_tools,omitempty"`
	AllowedPathPrefixes  []string            `toml:"allowed_path_prefixes,omitempty"`
	MaxBytesPerCall      int                 `toml:"max_bytes_per_call,omitempty"`
	Trusted              *bool               `toml:"trusted,omitempty"` // nil = default trusted
}

type LSPConfig struct {
	Servers []LSPServer `toml:"servers"`

	// MaxMessageBytes caps the maximum size of an LSP message in bytes.
	// Messages exceeding this cap are rejected to prevent OOM.
	// Default 33554432 (32 MiB).
	MaxMessageBytes int `toml:"max_message_bytes"`
}

type LSPServer struct {
	Language  string   `toml:"language"`
	Command   string   `toml:"command"`
	Args      []string `toml:"args"`
	Filetypes []string `toml:"filetypes"`
}

type AgentConfig struct {
	Instructions          instructions.Config `toml:"instructions"`
	Name                  string              `toml:"name"`
	DefaultProvider       string              `toml:"default_provider"`
	DefaultModel          string              `toml:"default_model"`
	MaxTurns              int                 `toml:"max_turns"`
	MaxOutputTokens       int                 `toml:"max_output_tokens"`
	SpecDriven            bool                `toml:"spec_driven"`
	SystemPromptOverrides map[string]string   `toml:"system_prompt_overrides"`
	// SystemPrompt is a user-editable base system prompt. When non-empty,
	// it's prepended to the personality-generated prompt. Changing it
	// mid-session triggers context compaction + a fresh conversation.
	SystemPrompt string `toml:"system_prompt"`
	// FallbackModels lists ordered failover targets used when the primary
	// provider fails with a provider-side error (rate limit, outage, auth).
	// Each entry is "provider/model" (model may itself contain slashes, e.g.
	// "openrouter/anthropic/claude-sonnet-4") or a bare "provider" to reuse
	// the request model. Providers must be declared under [[providers]].
	FallbackModels []string `toml:"fallback_models,omitempty"`
}

type ProviderConfig struct {
	Name     string            `json:"name,omitempty" toml:"name"`
	Type     string            `json:"type,omitempty" toml:"type"`
	APIKey   string            `json:"apiKey,omitempty" toml:"api_key"`
	AuthType string            `json:"authType,omitempty" toml:"auth_type"`
	BaseURL  string            `json:"baseUrl,omitempty" toml:"base_url"`
	Models   []ModelConfig     `json:"models,omitempty" toml:"models"`
	Headers  map[string]string `json:"headers,omitempty" toml:"headers"`
}

type ModelConfig struct {
	ID              string  `toml:"id"`
	Name            string  `toml:"name"`
	MaxTokens       int     `toml:"max_tokens"`        // Legacy context capacity; never an output limit.
	ContextWindow   int     `toml:"context_window"`    // Takes precedence over max_tokens.
	MaxOutputTokens int     `toml:"max_output_tokens"` // Independent completion ceiling; zero uses provider defaults.
	CostIn          float64 `toml:"cost_in"`
	CostOut         float64 `toml:"cost_out"`
	CostCacheIn     float64 `toml:"cost_cache_in"`
	CostCacheOut    float64 `toml:"cost_cache_out"`
}

type PersonalityConfig struct {
	Level    string `toml:"level"`
	Language string `toml:"language"`
}

type SecurityConfig struct {
	AutonomyLevel  string   `toml:"autonomy_level"`
	DenyPatterns   []string `toml:"deny_patterns"`
	ForbiddenPaths []string `toml:"forbidden_paths"`
	MaxCommandLen  int      `toml:"max_command_len"`
	// SandboxEnabled is retained for config compatibility; true is unsupported.
	SandboxEnabled bool `toml:"sandbox_enabled"`
	// BashValidators runs the shell validator chain (internal/tools/bash)
	// on every shell and pty_shell command. Unset means on. Commands the
	// chain denies (process substitution, IFS injection, control characters
	// and the like) are refused; commands it flags for review ask for
	// approval when the safety profile confirms dangerous commands.
	BashValidators *bool `toml:"bash_validators,omitempty"`
}

// BashValidatorsEnabled reports security.bash_validators (default true).
func (c SecurityConfig) BashValidatorsEnabled() bool {
	return c.BashValidators == nil || *c.BashValidators
}

type SessionConfig struct {
	AutoTitle bool `toml:"auto_title"`
	// MaxSessions caps how many top-level sessions are kept. When a new
	// session pushes the count over the cap, the oldest idle sessions (by
	// last update; never one open in a client or running a turn) are written
	// to ArchiveDir and then removed from the session store. 0 (the default)
	// keeps every session.
	MaxSessions int    `toml:"max_sessions"`
	DataDir     string `toml:"data_dir"`
	// ArchiveDir is where sessions pruned by MaxSessions are written as
	// <id>.json, messages included. Empty means <data_dir>/session-archive.
	ArchiveDir string `toml:"archive_dir,omitempty"`
}

// DefaultSeahorseDepthWarning is compaction.seahorse_depth_warning's default.
const DefaultSeahorseDepthWarning = 2

// SeahorseDepthWarningLevel is compaction.seahorse_depth_warning, or its
// default when unset.
func (c CompactionConfig) SeahorseDepthWarningLevel() int {
	if c.SeahorseDepthWarning > 0 {
		return c.SeahorseDepthWarning
	}
	return DefaultSeahorseDepthWarning
}

// ResolvedArchiveDir is ArchiveDir, or <data_dir>/session-archive when unset.
// It is empty only when neither directory is known.
func (c SessionConfig) ResolvedArchiveDir() string {
	if c.ArchiveDir != "" {
		return c.ArchiveDir
	}
	if c.DataDir != "" {
		return filepath.Join(c.DataDir, "session-archive")
	}
	return ""
}

type CostConfig struct {
	DailyLimitUSD   float64 `toml:"daily_limit_usd"`
	PerTaskLimitUSD float64 `toml:"per_task_limit_usd"`
	// RollingWindowHrs is the look-back window for RollingLimitUSD.
	// Default 5 hours per master plan §4.5. Ignored when
	// RollingLimitUSD is 0.
	RollingWindowHrs int `toml:"rolling_window_hrs"`
	// RollingLimitUSD caps total spend over the last RollingWindowHrs.
	// 0 disables the rolling cap entirely. Exceeding the limit sets
	// BudgetStatus.ShouldAbort; crossing WarnAtPercent of it sets
	// ShouldWarn. Caps daily-spike protection independently of the
	// daily limit (different bucket: 5h vs 24h).
	RollingLimitUSD float64 `toml:"rolling_limit_usd"`
	WarnAtPercent   int     `toml:"warn_at_percent"`
}

type CompactionConfig struct {
	// Strategy is auto (durable Seahorse with PostgreSQL, otherwise LCM),
	// seahorse, lcm or legacy. UseLCM=false retains the legacy kill switch.
	Strategy string `toml:"strategy,omitempty"`

	SoftTriggerPercent int `toml:"soft_trigger_percent"`
	HardTriggerPercent int `toml:"hard_trigger_percent"`
	PreserveMessages   int `toml:"preserve_messages"`
	// SeahorseDepthWarning is the Seahorse summary depth at which compacted
	// history carries a warning not to assert details from condensed
	// summaries without expanding them (memory_expand). Default 2; 0 means
	// the default.
	SeahorseDepthWarning int `toml:"seahorse_depth_warning,omitempty"`
	MaxSummaryTokens     int `toml:"max_summary_tokens"`
	// Model overrides the model used for the summarisation LLM call.
	// Empty falls back to the same provider's cheapest listed model at runtime.
	Model string `toml:"model,omitempty"`
	// UseLCM enables the selected compactor strategy. When false, manual
	// compaction retains the legacy single-call path and automatic strategy
	// compaction is disabled. Defaults to true for compatibility.
	UseLCM bool `toml:"use_lcm"`
	// PromptCompress, when true, runs the assembled system prompt through
	// the LLMLingua-style compressor on high-utilization turns (≥0.7).
	// Off by default — adds a per-turn LLM round-trip when triggered.
	PromptCompress bool `toml:"prompt_compress"`
}

const CurrentVersion = 1

// Network defaults — well-known ports for Overkill's sub-services.
// Each service uses a dedicated loopback port so they can coexist without
// port conflicts.
const (
	DefaultWebUIAddr         = "127.0.0.1:8420"
	DefaultSSEDashboardAddr  = "127.0.0.1:7802"
	DefaultSOPWebhookAddr    = "127.0.0.1:7801"
	DefaultWhatsAppCloudAddr = "127.0.0.1:7798"
	DefaultACPAddr           = "127.0.0.1:7777"
)
