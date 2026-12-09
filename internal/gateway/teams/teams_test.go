package teams

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/jwtauth"
)

const appID = "11111111-2222-3333-4444-555555555555"

type fakeConnector struct {
	srv        *httptest.Server
	key        *rsa.PrivateKey
	tokenCalls atomic.Int32
	tokenTTL   int
	rec        gatewaytest.Recorder
}

func newFakeConnector(t *testing.T) *fakeConnector {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeConnector{key: key, tokenTTL: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("/openid", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": DefaultIssuer, "jwks_uri": f.srv.URL + "/keys"})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
			jwtauth.JWK("k1", &key.PublicKey, "msteams", "webchat"),
		}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		f.tokenCalls.Add(1)
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "client_credentials" || r.Form.Get("client_id") != appID ||
			r.Form.Get("client_secret") != "secret" || r.Form.Get("scope") != DefaultTokenScope {
			http.Error(w, "bad", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token_type": "Bearer", "access_token": "app-token", "expires_in": f.tokenTTL})
	})
	mux.HandleFunc("/v3/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.rec.Add(gatewaytest.Request{Method: r.Method, Path: r.URL.EscapedPath(), Auth: r.Header.Get("Authorization"), Body: body})
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "act-reply-1"})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeConnector) mint(t *testing.T, key *rsa.PrivateKey, mutate func(map[string]any)) string {
	t.Helper()
	claims := map[string]any{
		"iss":        DefaultIssuer,
		"aud":        appID,
		"exp":        time.Now().Add(time.Hour).Unix(),
		"nbf":        time.Now().Add(-time.Minute).Unix(),
		"serviceurl": f.srv.URL,
	}
	if mutate != nil {
		mutate(claims)
	}
	tok, err := jwtauth.SignRS256(claims, key, "k1")
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func newTestBot(t *testing.T, f *fakeConnector, ag *gatewaytest.Agent, mutate func(*Config)) *Bot {
	t.Helper()
	cfg := Config{
		AppID:             appID,
		AppPassword:       "secret",
		RequireMention:    true,
		Listener:          gateway.NewWebhookListener("127.0.0.1:0"),
		OpenIDMetadataURL: f.srv.URL + "/openid",
		TokenURL:          f.srv.URL + "/token",
	}
	if mutate != nil {
		mutate(&cfg)
	}
	var d *gateway.Dispatcher
	if ag != nil {
		d = gatewaytest.NewDispatcher(ag)
	}
	b, err := NewBot(cfg, d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *fakeConnector) activity(convType, text string, entities ...map[string]any) map[string]any {
	a := map[string]any{
		"type":         "message",
		"id":           "act-1",
		"serviceUrl":   f.srv.URL,
		"channelId":    "msteams",
		"from":         map[string]any{"id": "29:user", "name": "Alice", "aadObjectId": "aad-alice"},
		"recipient":    map[string]any{"id": "28:" + appID, "name": "Overkill"},
		"conversation": map[string]any{"id": "19:conv@thread.v2", "conversationType": convType, "tenantId": "tenant-a"},
		"text":         text,
		"channelData":  map[string]any{"tenant": map[string]any{"id": "tenant-a"}},
	}
	if len(entities) > 0 {
		a["entities"] = entities
	}
	return a
}

func post(t *testing.T, h http.Handler, token string, act map[string]any) int {
	t.Helper()
	body, _ := json.Marshal(act)
	req := httptest.NewRequest(http.MethodPost, "/teams", bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code
}

type captured struct {
	mu  sync.Mutex
	ins []gateway.Inbound
}

func (c *captured) hook(b *Bot) {
	b.dispatch = func(in gateway.Inbound, _ gateway.Reply) {
		c.mu.Lock()
		c.ins = append(c.ins, in)
		c.mu.Unlock()
	}
}

func (c *captured) all() []gateway.Inbound {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]gateway.Inbound(nil), c.ins...)
}

func TestTeamsVerificationRejects(t *testing.T) {
	f := newFakeConnector(t)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	b := newTestBot(t, f, nil, nil)
	var c captured
	c.hook(b)
	act := f.activity("personal", "hello")

	cases := map[string]string{
		"missing token":  "",
		"bad signature":  f.mint(t, other, nil),
		"wrong audience": f.mint(t, f.key, func(m map[string]any) { m["aud"] = "someone-else" }),
		"wrong issuer":   f.mint(t, f.key, func(m map[string]any) { m["iss"] = "https://evil.example" }),
		"expired":        f.mint(t, f.key, func(m map[string]any) { m["exp"] = time.Now().Add(-time.Hour).Unix() }),
		"serviceUrl":     f.mint(t, f.key, func(m map[string]any) { m["serviceurl"] = "https://evil.example/" }),
		"no serviceUrl":  f.mint(t, f.key, func(m map[string]any) { delete(m, "serviceurl") }),
		"garbage":        "not.a.jwt",
	}
	for name, tok := range cases {
		if code := post(t, http.HandlerFunc(b.ServeHTTP), tok, act); code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, code)
		}
	}
	// A key not endorsed for the activity's channel is refused.
	act["channelId"] = "slack"
	if code := post(t, http.HandlerFunc(b.ServeHTTP), f.mint(t, f.key, nil), act); code != http.StatusUnauthorized {
		t.Errorf("unendorsed channel: got %d", code)
	}
	if n := len(c.all()); n != 0 {
		t.Fatalf("dispatched %d message(s) from rejected requests", n)
	}
}

func TestTeamsGroupMentionRule(t *testing.T) {
	f := newFakeConnector(t)
	b := newTestBot(t, f, nil, nil)
	var c captured
	c.hook(b)
	tok := f.mint(t, f.key, nil)
	h := http.HandlerFunc(b.ServeHTTP)

	if code := post(t, h, tok, f.activity("groupChat", "no mention here")); code != 200 {
		t.Fatalf("status %d", code)
	}
	act := f.activity("channel", "<at>Overkill</at> run the tests", map[string]any{
		"type": "mention", "text": "<at>Overkill</at>", "mentioned": map[string]any{"id": "28:" + appID, "name": "Overkill"},
	})
	act["id"] = "act-2"
	post(t, h, tok, act)
	// Mentioning someone else does not count.
	act3 := f.activity("channel", "<at>Bob</at> hi", map[string]any{
		"type": "mention", "text": "<at>Bob</at>", "mentioned": map[string]any{"id": "29:bob"},
	})
	act3["id"] = "act-3"
	post(t, h, tok, act3)

	got := c.all()
	if len(got) != 1 {
		t.Fatalf("got %d dispatches, want 1: %+v", len(got), got)
	}
	if got[0].Text != "run the tests" || got[0].IsDirect || got[0].ChatKey != "teams:19:conv@thread.v2" || got[0].From != "aad-alice" {
		t.Fatalf("bad inbound: %+v", got[0])
	}

	// With require_mention off, group messages pass.
	b2 := newTestBot(t, f, nil, func(c *Config) { c.RequireMention = false })
	var c2 captured
	c2.hook(b2)
	post(t, http.HandlerFunc(b2.ServeHTTP), tok, f.activity("groupChat", "plain"))
	if len(c2.all()) != 1 {
		t.Fatal("require_mention=false should accept group messages")
	}
}

func TestTeamsTenantAndAllowList(t *testing.T) {
	f := newFakeConnector(t)
	b := newTestBot(t, f, nil, func(c *Config) {
		c.TenantID = "tenant-b"
		c.AllowedUsers = map[string]bool{"aad-alice": true}
	})
	var c captured
	c.hook(b)
	tok := f.mint(t, f.key, nil)
	post(t, http.HandlerFunc(b.ServeHTTP), tok, f.activity("personal", "hi"))
	if len(c.all()) != 0 {
		t.Fatal("message from another tenant was dispatched")
	}
	b2 := newTestBot(t, f, nil, func(c *Config) { c.AllowedUsers = map[string]bool{"aad-bob": true} })
	var c2 captured
	c2.hook(b2)
	post(t, http.HandlerFunc(b2.ServeHTTP), tok, f.activity("personal", "hi"))
	if len(c2.all()) != 0 {
		t.Fatal("unlisted user was dispatched")
	}
}

// TestTeamsEndToEnd drives a message through the shared listener, the real
// dispatcher and a fake agent, and checks the reply reaches the connector.
func TestTeamsEndToEnd(t *testing.T) {
	f := newFakeConnector(t)
	ag := &gatewaytest.Agent{Reply: "all green"}
	b := newTestBot(t, f, ag, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = b.Run(ctx) }()
	addr := waitListen(t, b.cfg.Listener)

	body, _ := json.Marshal(f.activity("personal", "status?"))
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/teams", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.mint(t, f.key, nil))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := ag.WaitInputs(1, 5*time.Second); len(got) != 1 || !strings.Contains(got[0], "status?") {
		t.Fatalf("agent inputs: %v", got)
	}
	// Placeholder POSTed as a reply to the activity, then edited (PUT) with the answer.
	placeholder, ok := f.rec.Wait(5*time.Second, func(q gatewaytest.Request) bool {
		return q.Method == http.MethodPost && strings.HasSuffix(q.Path, "/activities/act-1")
	})
	if !ok || placeholder.Auth != "Bearer app-token" || !strings.Contains(placeholder.Path, "conv@thread.v2/activities/act-1") {
		t.Fatalf("no placeholder reply: %+v", f.rec.All())
	}
	final, ok := f.rec.Wait(5*time.Second, func(q gatewaytest.Request) bool {
		return q.Method == http.MethodPut && strings.HasSuffix(q.Path, "/activities/act-reply-1")
	})
	if !ok || !strings.Contains(string(final.Body), "all green") {
		t.Fatalf("no final edit: %+v", f.rec.All())
	}
	if n := f.tokenCalls.Load(); n != 1 {
		t.Fatalf("token fetched %d times, want 1 (cached)", n)
	}
	// A retried delivery of the same activity is not dispatched again.
	req2, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/teams", bytes.NewReader(body))
	req2.Header.Set("Authorization", "Bearer "+f.mint(t, f.key, nil))
	if resp, err := http.DefaultClient.Do(req2); err == nil {
		resp.Body.Close()
	}
	time.Sleep(100 * time.Millisecond)
	if got := ag.Inputs(); len(got) != 1 {
		t.Fatalf("duplicate activity dispatched: %v", got)
	}
	// Unknown paths on the listener are a bare 404.
	resp3, err := http.Get("http://" + addr + "/nope")
	if err == nil {
		resp3.Body.Close()
		if resp3.StatusCode != 404 {
			t.Fatalf("unknown path: %d", resp3.StatusCode)
		}
	}
}

func TestTeamsTokenExpiryRefetch(t *testing.T) {
	f := newFakeConnector(t)
	now := time.Now()
	var mu sync.Mutex
	b := newTestBot(t, f, nil, func(c *Config) {
		c.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	})
	// Proactive sends use the serviceUrl last seen for the conversation.
	b.serviceURLs["19:conv@thread.v2"] = f.srv.URL
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := b.Notify(ctx, "19:conv@thread.v2", "ping"); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.tokenCalls.Load(); n != 1 {
		t.Fatalf("token fetched %d times before expiry, want 1", n)
	}
	mu.Lock()
	now = now.Add(56 * time.Minute) // inside the 5 min refresh margin
	mu.Unlock()
	if err := b.Notify(ctx, "19:conv@thread.v2", "ping"); err != nil {
		t.Fatal(err)
	}
	if n := f.tokenCalls.Load(); n != 2 {
		t.Fatalf("token fetched %d times after expiry, want 2", n)
	}
}

func waitListen(t *testing.T, l *gateway.WebhookListener) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a := l.ListenAddr(); a != "" {
			return a
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("listener did not start")
	return ""
}
