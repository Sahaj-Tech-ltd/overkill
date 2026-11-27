package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// resolvedWhatsApp is the effective WhatsApp gateway setup after defaults:
// an empty backend means whatsmeow, an empty store_path means
// OVERKILL_HOME/whatsapp.db (where `overkill whatsapp pair` writes), and the
// Cloud secrets fall back to WHATSAPP_CLOUD_* environment variables.
type resolvedWhatsApp struct {
	Backend   string // "whatsmeow" | "cloud"
	StorePath string
	Cloud     config.WhatsAppCloudConfig
}

func resolveWhatsApp(wa config.WhatsAppConfig) (resolvedWhatsApp, error) {
	out := resolvedWhatsApp{Backend: strings.ToLower(strings.TrimSpace(wa.Backend)), Cloud: wa.Cloud}
	switch out.Backend {
	case "", "whatsmeow":
		out.Backend = "whatsmeow"
		out.StorePath = wa.Whatsmeow.StorePath
		if out.StorePath == "" {
			home, err := overkillHomeDir()
			if err != nil {
				return out, fmt.Errorf("whatsmeow: home dir: %w", err)
			}
			out.StorePath = filepath.Join(home, "whatsapp.db")
		}
	case "cloud":
		c := &out.Cloud
		if c.AccessToken == "" {
			c.AccessToken = os.Getenv("WHATSAPP_CLOUD_ACCESS_TOKEN")
		}
		if c.AppSecret == "" {
			c.AppSecret = os.Getenv("WHATSAPP_CLOUD_APP_SECRET")
		}
		if c.VerifyToken == "" {
			c.VerifyToken = os.Getenv("WHATSAPP_CLOUD_VERIFY_TOKEN")
		}
		if c.Listen == "" {
			c.Listen = config.DefaultWhatsAppCloudAddr
		}
	default:
		return out, fmt.Errorf("whatsapp: unknown backend %q (want whatsmeow or cloud)", wa.Backend)
	}
	return out, nil
}

// check reports why an enabled WhatsApp gateway cannot start, mirroring the
// bots' own startup validation so --list and the relay fail early.
func (r resolvedWhatsApp) check() error {
	switch r.Backend {
	case "whatsmeow":
		if _, err := os.Stat(r.StorePath); errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("whatsapp (whatsmeow): not paired yet: no device store at %s; run `overkill whatsapp pair` with the same OVERKILL_HOME", r.StorePath)
		}
	case "cloud":
		var missing []string
		for _, f := range []struct{ key, val string }{
			{"phone_number_id", r.Cloud.PhoneNumberID}, {"access_token", r.Cloud.AccessToken},
			{"app_secret", r.Cloud.AppSecret}, {"verify_token", r.Cloud.VerifyToken},
		} {
			if f.val == "" {
				missing = append(missing, f.key)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("whatsapp (cloud): missing [gateways.whatsapp.cloud] %s", strings.Join(missing, ", "))
		}
	}
	return nil
}

// whatsappGatewayError is nil when WhatsApp is disabled or startable.
func whatsappGatewayError(cfg *config.Config) error {
	if cfg == nil || !cfg.Gateways.WhatsApp.Enabled {
		return nil
	}
	r, err := resolveWhatsApp(cfg.Gateways.WhatsApp)
	if err != nil {
		return err
	}
	return r.check()
}
