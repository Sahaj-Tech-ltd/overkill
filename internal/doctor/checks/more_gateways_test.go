package checks

import (
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/doctor"
)

func TestMoreGatewayChecks(t *testing.T) {
	cfg := config.Default()
	cfg.Gateways.IRC = config.DefaultIRCConfig()
	cfg.Gateways.IRC.Enabled, cfg.Gateways.IRC.Server, cfg.Gateways.IRC.Nick = true, "irc.example.com", "overkill"
	cfg.Gateways.Twilio = config.TwilioConfig{Enabled: true, AccountSID: "ACzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", AuthToken: "t",
		PhoneNumber: "+15550100000", PublicURL: "https://hooks.example.com"} // allowed_numbers missing
	d := newTestDeps(t, cfg)

	if r := runOne(t, RegisterGatewayEnv, d, "gateway.irc_config"); r.Status != doctor.SevWarn || !strings.Contains(r.Detail, "allowed_nicks") {
		t.Errorf("irc without allowlist = %s: %s", r.Status, r.Detail)
	}
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.twilio_config"); r.Status != doctor.SevWarn || !strings.Contains(r.Detail, "allowed_numbers") {
		t.Errorf("twilio invalid = %s: %s", r.Status, r.Detail)
	}
	cfg.Gateways.IRC.AllowedNicks = "alice"
	cfg.Gateways.Twilio.AllowedNumbers = "+15550102000"
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.irc_config"); r.Status != doctor.SevOK {
		t.Errorf("irc ok = %s: %s", r.Status, r.Detail)
	}
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.twilio_config"); r.Status != doctor.SevOK || !strings.Contains(r.Detail, "/twilio/sms") {
		t.Errorf("twilio ok = %s: %s", r.Status, r.Detail)
	}
	if r := runOne(t, RegisterGatewayEnv, d, "gateway.qq_config"); r.Status == doctor.SevOK || r.Status == doctor.SevWarn {
		t.Errorf("disabled qq = %s: %s", r.Status, r.Detail)
	}
}
