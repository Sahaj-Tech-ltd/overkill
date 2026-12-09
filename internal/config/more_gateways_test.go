package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoreGatewayDefaultsAndLoad(t *testing.T) {
	irc := Default().Gateways.IRC
	if irc.Enabled || irc.Port != 6697 || !irc.TLS || !irc.RequireMention {
		t.Fatalf("Default IRC = %+v", irc)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := `version = 1
[gateways.irc]
enabled = true
server = "irc.libera.chat"
nick = "overkill"
sasl_password = "pw"
channels = "#dev, #ops"
allowed_nicks = "alice,bob"

[gateways.imessage]
enabled = true
server_url = "https://bb.example.com/"
password = "bb"
allowed_handles = "+15550102000, me@icloud.com"

[gateways.wecom]
enabled = true
corp_id = "ww123"
corp_secret = "cs"
agent_id = 1000002
token = "tok"
encoding_aes_key = "jWmYm7qr5nMoAUwZRjGtBxmz3KA1tkAj3ykkR6q2B2C"

[gateways.qq]
enabled = true
app_id = "102000001"
client_secret = "qs"
sandbox = true

[gateways.twilio]
enabled = true
account_sid = "ACzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
auth_token = "tt"
phone_number = "+15550100000"
public_url = "https://hooks.example.com/"
allowed_numbers = "+15550102000"
voice = true
voice_name = "Polly.Joanna"
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.Gateways
	// Omitted keys keep their safe defaults.
	if !g.IRC.TLS || !g.IRC.RequireMention || g.IRC.Port != 6697 {
		t.Errorf("IRC defaults lost on load: %+v", g.IRC)
	}
	if got := strings.Join(g.IRC.ChannelList(), "|"); got != "#dev|#ops" {
		t.Errorf("channels = %q", got)
	}
	for name, check := range map[string]func() error{
		"irc": g.IRC.Check, "imessage": g.IMessage.Check, "wecom": g.WeCom.Check, "qq": g.QQ.Check, "twilio": g.Twilio.Check,
	} {
		if err := check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if r := g.IMessage.Resolved(); r.ServerURL != "https://bb.example.com" || r.PollSeconds != 5 {
		t.Errorf("imessage resolved = %+v", r)
	}
	if r := g.WeCom.Resolved(); r.Listen != DefaultWeComListen {
		t.Errorf("wecom listen = %q", r.Listen)
	}
	if r := g.Twilio.Resolved(); r.PublicURL != "https://hooks.example.com" || r.MaxCallMinutes != 10 || r.Listen != DefaultTwilioListen {
		t.Errorf("twilio resolved = %+v", r)
	}
	if !g.QQ.Sandbox || !g.Twilio.Voice {
		t.Error("bools not loaded")
	}
}

func TestMoreGatewayChecks(t *testing.T) {
	for _, env := range []string{"OVERKILL_IRC_SASL_PASSWORD", "OVERKILL_IMESSAGE_PASSWORD", "OVERKILL_WECOM_CORP_SECRET", "OVERKILL_QQ_CLIENT_SECRET", "OVERKILL_TWILIO_AUTH_TOKEN"} {
		t.Setenv(env, "")
	}
	cases := []struct {
		want string
		err  error
	}{
		{"clear text to", IRCConfig{Server: "irc.example.com", Nick: "ok", SASLPassword: "pw"}.Check()},
		{"nick", IRCConfig{Server: "irc.example.com", Nick: "1bad", TLS: true}.Check()},
		{"channels entry", IRCConfig{Server: "irc.example.com", Nick: "ok", TLS: true, Channels: "dev"}.Check()},
		{"allowed_handles is empty", IMessageConfig{ServerURL: "https://bb.example.com", Password: "p"}.Check()},
		{"clear text", IMessageConfig{ServerURL: "http://bb.example.com", Password: "p", AllowedHandles: "+15550102000"}.Check()},
		{"not a +E.164", IMessageConfig{ServerURL: "https://bb.example.com", Password: "p", AllowedHandles: "5550102000"}.Check()},
		{"password is required", IMessageConfig{ServerURL: "https://bb.example.com", AllowedHandles: "+15550102000"}.Check()},
		{"encoding_aes_key", WeComConfig{CorpID: "ww", CorpSecret: "s", AgentID: 1, Token: "t", EncodingAESKey: "short"}.Check()},
		{"agent_id", WeComConfig{CorpID: "ww", CorpSecret: "s", Token: "t"}.Check()},
		{"listen", WeComConfig{CorpID: "ww", CorpSecret: "s", AgentID: 1, Token: "t", EncodingAESKey: strings.Repeat("a", 43), Listen: "nope"}.Check()},
		{"numeric AppID", QQConfig{AppID: "abc", ClientSecret: "s"}.Check()},
		{"client_secret", QQConfig{AppID: "1"}.Check()},
		{"allowed_numbers is empty", TwilioConfig{AccountSID: "ACzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", AuthToken: "t", PhoneNumber: "+15550100000", PublicURL: "https://x.example.com"}.Check()},
		{"public_url must be https", TwilioConfig{AccountSID: "ACzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", AuthToken: "t", PhoneNumber: "+15550100000", PublicURL: "http://x.example.com", AllowedNumbers: "+15550102000"}.Check()},
		{"public_url is required", TwilioConfig{AccountSID: "ACzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", AuthToken: "t", PhoneNumber: "+15550100000", AllowedNumbers: "+15550102000"}.Check()},
		{"account_sid", TwilioConfig{AccountSID: "XX", AuthToken: "t"}.Check()},
	}
	for _, c := range cases {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("want error containing %q, got %v", c.want, c.err)
		}
	}
	// Plaintext IRC without a password, or to loopback, is fine.
	if err := (IRCConfig{Server: "irc.example.com", Nick: "ok"}).Check(); err != nil {
		t.Errorf("plaintext without password: %v", err)
	}
	if err := (IRCConfig{Server: "127.0.0.1", Nick: "ok", SASLPassword: "pw"}).Check(); err != nil {
		t.Errorf("loopback plaintext: %v", err)
	}
	// Env fallbacks.
	t.Setenv("OVERKILL_TWILIO_AUTH_TOKEN", "from-env")
	if r := (TwilioConfig{}).Resolved(); r.AuthToken != "from-env" {
		t.Errorf("twilio env fallback = %q", r.AuthToken)
	}

	// Validate reports an enabled, broken section.
	cfg := Default()
	cfg.Gateways.Twilio = TwilioConfig{Enabled: true}
	found := false
	for _, err := range cfg.Validate() {
		if strings.Contains(err.Error(), "gateways.twilio") {
			found = true
		}
	}
	if !found {
		t.Error("Validate did not report the broken twilio section")
	}
}

func TestMoreGatewaySecretsAreCredentialFields(t *testing.T) {
	want := map[string]bool{
		"gateways.irc.sasl_password": false, "gateways.imessage.password": false,
		"gateways.wecom.corp_secret": false, "gateways.wecom.token": false, "gateways.wecom.encoding_aes_key": false,
		"gateways.qq.client_secret": false, "gateways.twilio.auth_token": false,
	}
	for _, f := range Default().credentialFields() {
		if _, ok := want[f.name]; ok && f.secret {
			want[f.name] = true
		}
	}
	for name, ok := range want {
		if !ok {
			t.Errorf("%s is not a secret credential field", name)
		}
	}
}
