package twilio

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
)

const (
	sid   = "ACzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
	token = "test-auth-token"
	pub   = "https://hooks.example.com/ok"
	owner = "+15550102000"
	botNo = "+15550100000"
)

// Example from Twilio's request-validation documentation and SDK tests.
func TestTwilioSignatureKnownVector(t *testing.T) {
	form := url.Values{
		"CallSid": {"CA1234567890ABCDE"},
		"Caller":  {"+14158675309"},
		"Digits":  {"1234"},
		"From":    {"+14158675309"},
		"To":      {"+18005551212"},
	}
	got := Signature("12345", "https://mycompany.com/myapp.php?foo=1&bar=2", form)
	if got != "RSOYDt4T1cUTdK1PDd93/VVr8B8=" {
		t.Errorf("signature = %s", got)
	}
	if !ValidSignature("12345", got, "https://mycompany.com:443/myapp.php?foo=1&bar=2", form) {
		t.Error("explicit :443 variant not accepted")
	}
}

// ── fake Twilio REST API ────────────────────────────────────────────────

type fakeREST struct {
	srv  *httptest.Server
	mu   sync.Mutex
	sent []url.Values
}

func startREST(t *testing.T) *fakeREST {
	f := &fakeREST{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != sid || pass != token {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"code":20003,"message":"Authenticate","status":401}`)
			return
		}
		if r.URL.Path != "/2010-04-01/Accounts/"+sid+"/Messages.json" {
			w.WriteHeader(404)
			return
		}
		_ = r.ParseForm()
		f.mu.Lock()
		f.sent = append(f.sent, r.PostForm)
		f.mu.Unlock()
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"sid":"SM123","status":"queued","error_code":null}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeREST) sentMsgs() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.sent...)
}

// ── harness ─────────────────────────────────────────────────────────────

type env struct {
	rest  *fakeREST
	bot   *Bot
	hook  *httptest.Server
	agent *gatewaytest.Agent
}

func newEnv(t *testing.T, mod func(*Config)) *env {
	t.Helper()
	e := &env{rest: startREST(t), agent: &gatewaytest.Agent{Reply: "**All** tests pass.\n▸ bash\n```\nok\n```"}}
	cfg := Config{
		AccountSID: sid, AuthToken: token, PhoneNumber: botNo, PublicURL: pub,
		AllowedNumbers: []string{"+1 (555) 010-2000"}, Voice: true, VoiceName: "Polly.Joanna",
		Listen: "127.0.0.1:0", APIBase: e.rest.srv.URL, AnswerWait: 2 * time.Second,
	}
	if mod != nil {
		mod(&cfg)
	}
	b, err := NewBot(cfg, gatewaytest.Dispatcher(t, e.agent))
	if err != nil {
		t.Fatal(err)
	}
	if testing.Verbose() {
		b.Logger = log.New(os.Stderr, "[twilio-test] ", log.Lmicroseconds)
	}
	e.bot = b
	e.hook = httptest.NewServer(b.Handler())
	t.Cleanup(e.hook.Close)
	return e
}

// post sends a signed webhook as Twilio would: the signature covers the
// public URL; the request itself goes to the local test server (through
// a proxy that keeps the /ok prefix).
func (e *env) post(t *testing.T, path string, form url.Values, sign func(string) string) (int, string) {
	t.Helper()
	form.Set("AccountSid", sid)
	sig := Signature(token, pub+path, form)
	if sign != nil {
		sig = sign(sig)
	}
	req, _ := http.NewRequest(http.MethodPost, e.hook.URL+"/ok"+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func sms(from, body, msgSid string) url.Values {
	return url.Values{"From": {from}, "To": {botNo}, "Body": {body}, "MessageSid": {msgSid}, "NumMedia": {"0"}}
}

// ── SMS ─────────────────────────────────────────────────────────────────

func TestTwilioSMSFromAllowedNumberIsAnsweredViaREST(t *testing.T) {
	e := newEnv(t, nil)
	code, body := e.post(t, PathSMS, sms(owner, "run the tests", "SM1"), nil)
	if code != 200 || !strings.Contains(body, "<Response></Response>") {
		t.Fatalf("webhook = %d %q", code, body)
	}
	if got := e.agent.WaitInputs(t, 1); got[0] != "run the tests" {
		t.Errorf("agent input = %q", got)
	}
	gatewaytest.Eventually(t, "SMS sent", func() bool { return len(e.rest.sentMsgs()) == 1 })
	m := e.rest.sentMsgs()[0]
	if m.Get("To") != owner || m.Get("From") != botNo || !strings.Contains(m.Get("Body"), "All") {
		t.Errorf("sent = %v", m)
	}

	// Twilio retries a webhook with the same MessageSid: handled once.
	e.post(t, PathSMS, sms(owner, "run the tests", "SM1"), nil)
	time.Sleep(100 * time.Millisecond)
	if n := len(e.agent.Inputs()); n != 1 {
		t.Errorf("duplicate handled (%d inputs)", n)
	}
}

func TestTwilioRejectsBadSignaturesAndOtherAccounts(t *testing.T) {
	e := newEnv(t, nil)
	if code, _ := e.post(t, PathSMS, sms(owner, "hi", "SM2"), func(string) string { return "AAAAAAAAAAAAAAAAAAAAAAAAAAA=" }); code != http.StatusForbidden {
		t.Errorf("bad signature = %d", code)
	}
	if code, _ := e.post(t, PathSMS, sms(owner, "hi", "SM3"), func(string) string { return "" }); code != http.StatusForbidden {
		t.Errorf("missing signature = %d", code)
	}
	// Signed for a different body than the one sent.
	form := sms(owner, "hi", "SM4")
	form.Set("AccountSid", sid)
	sig := Signature(token, pub+PathSMS, form)
	form.Set("Body", "$ rm -rf ~")
	req, _ := http.NewRequest(http.MethodPost, e.hook.URL+PathSMS, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sig)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("tampered body = %d", resp.StatusCode)
	}
	// Correctly signed with our token but for another account SID.
	other := sms(owner, "hi", "SM5")
	other.Set("AccountSid", "ACyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy")
	sig = Signature(token, pub+PathSMS, other)
	req, _ = http.NewRequest(http.MethodPost, e.hook.URL+PathSMS, strings.NewReader(other.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sig)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("other account = %d", resp.StatusCode)
	}
	if code, _ := e.post(t, PathVoice, url.Values{"From": {owner}, "CallSid": {"CA1"}}, func(s string) string { return s[1:] }); code != http.StatusForbidden {
		t.Errorf("voice bad signature = %d", code)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(e.agent.Inputs()); n != 0 {
		t.Errorf("rejected webhooks reached the agent %d times", n)
	}
}

func TestTwilioUnknownNumberGetsNoReply(t *testing.T) {
	e := newEnv(t, nil)
	code, body := e.post(t, PathSMS, sms("+15559999999", "hello?", "SM6"), nil)
	if code != 200 || strings.Contains(body, "<Message") {
		t.Errorf("webhook = %d %q", code, body)
	}
	code, body = e.post(t, PathVoice, url.Values{"From": {"+15559999999"}, "CallSid": {"CA9"}}, nil)
	if code != 200 || !strings.Contains(body, "<Reject") {
		t.Errorf("unknown caller = %d %q", code, body)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(e.agent.Inputs()) + len(e.rest.sentMsgs()); n != 0 {
		t.Errorf("unknown number reached the agent or got an SMS (%d)", n)
	}
}

func TestTwilioLongSMSIsSplit(t *testing.T) {
	e := newEnv(t, nil)
	if err := e.bot.Notify(context.Background(), owner, strings.Repeat("ü", 3500)); err != nil {
		t.Fatal(err)
	}
	sent := e.rest.sentMsgs()
	if len(sent) != 3 {
		t.Fatalf("parts = %d, want 3", len(sent))
	}
	for _, m := range sent {
		if n := len([]rune(m.Get("Body"))); n > maxSMSChars {
			t.Errorf("part has %d characters", n)
		}
	}
	e.bot.cfg.AuthToken = "wrong"
	if err := e.bot.Notify(context.Background(), owner, "x"); err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "wrong") {
		t.Errorf("auth error = %v", err)
	}
}

// ── voice ───────────────────────────────────────────────────────────────

func callForm(callSid string, extra ...string) url.Values {
	v := url.Values{"From": {owner}, "To": {botNo}, "CallSid": {callSid}, "CallStatus": {"in-progress"}}
	for i := 0; i+1 < len(extra); i += 2 {
		v.Set(extra[i], extra[i+1])
	}
	return v
}

func TestTwilioVoiceConversationLoop(t *testing.T) {
	e := newEnv(t, nil)
	code, body := e.post(t, PathVoice, callForm("CA100"), nil)
	if code != 200 || !strings.Contains(body, `<Gather input="speech"`) ||
		!strings.Contains(body, `action="`+pub+PathVoiceGather+`"`) ||
		!strings.Contains(body, `<Say voice="Polly.Joanna">Hi, this is Overkill`) {
		t.Fatalf("greeting = %d %s", code, body)
	}

	code, body = e.post(t, PathVoiceGather, callForm("CA100", "SpeechResult", "Are the tests passing?", "Confidence", "0.9"), nil)
	if code != 200 {
		t.Fatalf("gather = %d", code)
	}
	got := e.agent.WaitInputs(t, 1)
	if !strings.HasSuffix(got[0], "\nAre the tests passing?") || !strings.HasPrefix(got[0], "[Phone call") {
		t.Errorf("agent input = %q", got[0])
	}
	// Spoken answer: markdown, tool markers and code removed; then listen again.
	if !strings.Contains(body, ">All tests pass. (code omitted)</Say>") || !strings.Contains(body, "<Gather") {
		t.Errorf("answer TwiML = %s", body)
	}

	_, body = e.post(t, PathVoiceGather, callForm("CA100", "SpeechResult", "Goodbye."), nil)
	if !strings.Contains(body, "Goodbye.</Say><Hangup/>") {
		t.Errorf("goodbye TwiML = %s", body)
	}
	if n := len(e.agent.Inputs()); n != 1 {
		t.Errorf("goodbye reached the agent (%d inputs)", n)
	}
}

func TestTwilioVoiceSlowAnswerRedirectsThenSpeaks(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.AnswerWait = 100 * time.Millisecond })
	e.agent.Delay = 400 * time.Millisecond
	e.agent.Reply = "Finished."
	e.post(t, PathVoice, callForm("CA200"), nil)
	_, body := e.post(t, PathVoiceGather, callForm("CA200", "SpeechResult", "deploy"), nil)
	if !strings.Contains(body, "<Redirect") || !strings.Contains(body, pub+PathVoiceWait) {
		t.Fatalf("expected a wait redirect, got %s", body)
	}
	for i := 0; i < 20; i++ {
		_, body = e.post(t, PathVoiceWait, callForm("CA200"), nil)
		if strings.Contains(body, "Finished.") {
			break
		}
		if !strings.Contains(body, "<Redirect") {
			t.Fatalf("unexpected wait TwiML %s", body)
		}
	}
	if !strings.Contains(body, "<Say voice=\"Polly.Joanna\">Finished.</Say><Gather") {
		t.Errorf("final TwiML = %s", body)
	}
}

func TestTwilioVoiceSilenceAndTimeLimitEndTheCall(t *testing.T) {
	e := newEnv(t, nil)
	e.post(t, PathVoice, callForm("CA300"), nil)
	_, body := e.post(t, PathVoiceGather, callForm("CA300"), nil)
	if !strings.Contains(body, "still here") {
		t.Errorf("first silence = %s", body)
	}
	_, body = e.post(t, PathVoiceGather, callForm("CA300"), nil)
	if !strings.Contains(body, "<Hangup/>") || strings.Contains(body, "<Gather") {
		t.Errorf("second silence = %s", body)
	}

	e2 := newEnv(t, func(c *Config) { c.MaxCallLength = 50 * time.Millisecond })
	e2.post(t, PathVoice, callForm("CA301"), nil)
	time.Sleep(80 * time.Millisecond)
	_, body = e2.post(t, PathVoiceGather, callForm("CA301", "SpeechResult", "one more thing"), nil)
	if !strings.Contains(body, "time limit") || !strings.Contains(body, "<Hangup/>") {
		t.Errorf("time limit = %s", body)
	}
	if n := len(e2.agent.Inputs()); n != 0 {
		t.Errorf("over-time speech reached the agent")
	}
}

func TestTwilioVoiceOffRejectsCalls(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.Voice = false })
	_, body := e.post(t, PathVoice, callForm("CA400"), nil)
	if !strings.Contains(body, "<Reject") {
		t.Errorf("voice off = %s", body)
	}
	_, body = e.post(t, PathVoiceGather, callForm("CA400", "SpeechResult", "hi"), nil)
	if !strings.Contains(body, "<Hangup/>") || len(e.agent.Inputs()) != 0 {
		t.Errorf("gather with voice off = %s", body)
	}
}

func TestTwilioConfigRules(t *testing.T) {
	base := Config{AccountSID: sid, AuthToken: token, PhoneNumber: botNo, PublicURL: pub, AllowedNumbers: []string{owner}, Listen: "127.0.0.1:0"}
	if _, err := NewBot(base, nil); err != nil {
		t.Fatalf("good: %v", err)
	}
	for name, mod := range map[string]func(*Config){
		"empty allowlist": func(c *Config) { c.AllowedNumbers = nil },
		"no public url":   func(c *Config) { c.PublicURL = "" },
		"bad sid":         func(c *Config) { c.AccountSID = "XX1" },
		"no token":        func(c *Config) { c.AuthToken = "" },
	} {
		c := base
		mod(&c)
		if _, err := NewBot(c, nil); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if got := speakable("# Title\n- item **one**\n[link](http://x)\n"); got != "Title item one link" {
		t.Errorf("speakable = %q", got)
	}
}
