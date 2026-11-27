package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	toml "github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/require"
)

// The desktop writes flat keys per [gateways.<name>] table; TOML dotted keys
// reach the nested whatsapp.cloud / whatsapp.whatsmeow tables.
func TestWhatsAppConfigFromDesktopStyleTOML(t *testing.T) {
	doc := `[gateways.whatsapp]
enabled = true
backend = "cloud"
allowed_from = ["15551234567"]
notify_jid = "15551234567@s.whatsapp.net"
cloud.phone_number_id = "123"
cloud.access_token = "test-token"
cloud.app_secret = "test-secret"
cloud.verify_token = "test-verify"
cloud.listen = "127.0.0.1:7798"
`
	var c config.Config
	require.NoError(t, toml.Unmarshal([]byte(doc), &c))
	require.Equal(t, "123", c.Gateways.WhatsApp.Cloud.PhoneNumberID)
	require.Equal(t, []string{"15551234567"}, c.Gateways.WhatsApp.AllowedFrom)
	require.NoError(t, whatsappGatewayError(&c))
	require.Contains(t, strings.Join(configuredGateways(&c), ","), "whatsapp (cloud)")
}

func TestWhatsAppCloudMissingSecretsIsNotStartable(t *testing.T) {
	for _, k := range []string{"WHATSAPP_CLOUD_ACCESS_TOKEN", "WHATSAPP_CLOUD_APP_SECRET", "WHATSAPP_CLOUD_VERIFY_TOKEN"} {
		t.Setenv(k, "")
	}
	c := config.Default()
	c.Gateways.WhatsApp.Enabled = true
	c.Gateways.WhatsApp.Backend = "cloud"
	c.Gateways.WhatsApp.Cloud.PhoneNumberID = "123"
	c.Gateways.WhatsApp.Cloud.AccessToken = "tok"
	err := whatsappGatewayError(c)
	require.ErrorContains(t, err, "app_secret")
	require.ErrorContains(t, err, "verify_token")
	require.NotContains(t, strings.Join(configuredGateways(c), ","), "whatsapp")

	t.Setenv("WHATSAPP_CLOUD_APP_SECRET", "s")
	t.Setenv("WHATSAPP_CLOUD_VERIFY_TOKEN", "v")
	require.NoError(t, whatsappGatewayError(c), "env fallbacks apply like `overkill whatsapp`")
}

func TestWhatsmeowDefaultsStoreToOverkillHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	c := config.Default()
	c.Gateways.WhatsApp.Enabled = true // backend empty = whatsmeow
	r, err := resolveWhatsApp(c.Gateways.WhatsApp)
	require.NoError(t, err)
	require.Equal(t, "whatsmeow", r.Backend)
	require.Equal(t, filepath.Join(home, "whatsapp.db"), r.StorePath)
	require.ErrorContains(t, whatsappGatewayError(c), "whatsapp pair")

	require.NoError(t, os.WriteFile(r.StorePath, []byte("x"), 0o600))
	require.NoError(t, whatsappGatewayError(c))
	require.Contains(t, strings.Join(configuredGateways(c), ","), "whatsapp (whatsmeow)")

	c.Gateways.WhatsApp.Backend = "telepathy"
	require.Error(t, whatsappGatewayError(c))
}
