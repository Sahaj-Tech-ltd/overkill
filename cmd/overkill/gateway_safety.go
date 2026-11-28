package main

import (
	"os"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/vision"
)

// defaultVisionModel is used when [vision] model is empty.
const defaultVisionModel = "claude-opus-4-5"

// wireGatewaySafety attaches the pairing gate and the image describer to a
// gateway dispatcher. Every entry point that builds a Dispatcher calls it
// (overkill gateway / daemon, telegram, discord, signal, matrix, mattermost,
// bridge), so unknown senders are challenged and photos are captioned the
// same way wherever the bot runs.
func wireGatewaySafety(disp *gateway.Dispatcher, cfg *config.Config) {
	if disp == nil {
		return
	}
	disp.Pairing = newGatewayPairingGate(cfg, pairingDir())
	describer, why := buildVisionDescriber(cfg)
	if describer != nil {
		disp.Vision = describer
	} else {
		disp.VisionUnavailable = why
	}
	if cfg != nil {
		if cfg.Vision.TimeoutSec > 0 {
			disp.VisionTimeout = time.Duration(cfg.Vision.TimeoutSec) * time.Second
		}
		disp.SetVisionConcurrency(cfg.Vision.MaxConcurrent)
	}
}

// newGatewayPairingGate builds the pairing gate over the store in dir (the
// same store `overkill pairing` and the desktop Gateways panel manage),
// applying [gateways.pairing].
func newGatewayPairingGate(cfg *config.Config, dir string) *gateway.StorePairingGate {
	store := security.NewPairingStore(dir)
	enabled := true
	var channels map[string]string
	if cfg != nil {
		p := cfg.Gateways.Pairing
		enabled = p.Enabled
		channels = p.Channels
		store.SetLimits(time.Duration(p.TTLMinutes)*time.Minute, p.MaxPending)
	}
	return gateway.NewStorePairingGate(store, enabled, channels)
}

// buildVisionDescriber returns the image describer gateways and the
// vision_describe tool use, or a user-facing reason when none can be built.
// Credentials come from [vision] api_key, then ANTHROPIC_API_KEY, then an
// [[providers]] entry of type "anthropic" with an api_key.
func buildVisionDescriber(cfg *config.Config) (vision.Describer, string) {
	var vc config.VisionConfig
	if cfg != nil {
		vc = cfg.Vision
	}
	switch p := strings.ToLower(strings.TrimSpace(vc.Provider)); p {
	case "", "anthropic":
	case "off", "none":
		return nil, "photo descriptions are turned off ([vision] provider = \"" + vc.Provider + "\")"
	default:
		return nil, "the configured vision provider \"" + vc.Provider + "\" is not supported (only anthropic is)"
	}
	key, baseURL := strings.TrimSpace(vc.APIKey), ""
	if key == "" {
		key = strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	}
	if key == "" && cfg != nil {
		for _, p := range cfg.Providers {
			if (strings.EqualFold(p.Type, "anthropic") || (p.Type == "" && strings.EqualFold(p.Name, "anthropic"))) && strings.TrimSpace(p.APIKey) != "" {
				key, baseURL = strings.TrimSpace(p.APIKey), strings.TrimRight(p.BaseURL, "/")
				break
			}
		}
	}
	if key == "" {
		return nil, "no vision model is configured (set [vision] api_key, ANTHROPIC_API_KEY, or add an Anthropic key in the desktop Gateways panel)"
	}
	model := strings.TrimSpace(vc.Model)
	if model == "" {
		model = defaultVisionModel
	}
	d := vision.NewAnthropic(key, model)
	if baseURL != "" {
		d.BaseURL = strings.TrimSuffix(baseURL, "/v1")
	}
	return d, ""
}

// attachGatewayLedger records the gateway agent's permission decisions
// (refusals it could not ask anyone about, approvals) under
// <home>/sessions/gateways/permissions.jsonl. Chat users read them with
// /permissions; `overkill permissions --session gateways` prints them.
func attachGatewayLedger(ag *agent.Agent) {
	if ag == nil {
		return
	}
	home, err := config.ConfigDir()
	if err != nil {
		return
	}
	if ledger, err := security.NewLedger(security.SessionLedgerPath(home, gatewayLedgerSession)); err == nil {
		ag.SetPermissionLedger(ledger)
	}
}

// gatewayLedgerSession is the ledger name shared by gateway agents.
const gatewayLedgerSession = "gateways"
