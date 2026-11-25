package googlechat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/jwtauth"
)

const projectNumber = "123456789012"

type fakeGoogle struct {
	srv        *httptest.Server
	chatKey    *rsa.PrivateKey // signs Chat (project-number) tokens
	oidcKey    *rsa.PrivateKey // signs Google OIDC tokens
	saKey      *rsa.PrivateKey // the app's service account
	tokenCalls atomic.Int32
	rec        gatewaytest.Recorder
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{}
	for _, k := range []**rsa.PrivateKey{&g.chatKey, &g.oidcKey, &g.saKey} {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		*k = key
	}
	certPEM := selfSigned(t, g.chatKey)
	mux := http.NewServeMux()
	mux.HandleFunc("/x509", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"chatkid": certPEM})
	})
	mux.HandleFunc("/oidc-certs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{jwtauth.JWK("oidckid", &g.oidcKey.PublicKey)}})
	})
	mux.HandleFunc("/sa-keys", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{jwtauth.JWK("sakid", &g.saKey.PublicKey)}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		g.tokenCalls.Add(1)
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != jwtBearerGrant {
			http.Error(w, "bad grant", 400)
			return
		}
		// The assertion must be signed by the service account key and
		// carry the chat.bot scope and this token URL as audience.
		ks := &jwtauth.KeySet{URL: g.srv.URL + "/sa-keys"}
		claims, err := jwtauth.Verify(r.Context(), r.Form.Get("assertion"), ks, jwtauth.Options{
			Issuers: []string{"bot@proj.iam.gserviceaccount.com"}, Audiences: []string{g.srv.URL + "/token"},
		})
		if err != nil || claims.String("scope") != ChatBotScope {
			http.Error(w, "bad assertion", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "sa-token", "expires_in": 3600, "token_type": "Bearer"})
	})
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		g.rec.Add(gatewaytest.Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), Body: body})
		_ = json.NewEncoder(w).Encode(map[string]string{"name": "spaces/AAA/messages/m-reply"})
	})
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

func selfSigned(t *testing.T, key *rsa.PrivateKey) string {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: ChatIssuer},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func (g *fakeGoogle) serviceAccountJSON(t *testing.T) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(g.saKey)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	b, _ := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "bot@proj.iam.gserviceaccount.com",
		"private_key": pemKey, "private_key_id": "sakid", "token_uri": g.srv.URL + "/token",
	})
	return string(b)
}

func (g *fakeGoogle) chatToken(t *testing.T, key *rsa.PrivateKey, mutate func(map[string]any)) string {
	t.Helper()
	c := map[string]any{"iss": ChatIssuer, "aud": projectNumber, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
	if mutate != nil {
		mutate(c)
	}
	tok, err := jwtauth.SignRS256(c, key, "chatkid")
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (g *fakeGoogle) oidcToken(t *testing.T, aud, email string) string {
	t.Helper()
	tok, err := jwtauth.SignRS256(map[string]any{
		"iss": "https://accounts.google.com", "aud": aud, "email": email, "email_verified": true,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}, g.oidcKey, "oidckid")
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func newTestBot(t *testing.T, g *fakeGoogle, ag *gatewaytest.Agent, mutate func(*Config)) *Bot {
	t.Helper()
	cfg := Config{
		ServiceAccountJSON: g.serviceAccountJSON(t),
		Audience:           projectNumber,
		Listener:           gateway.NewWebhookListener("127.0.0.1:0"),
		ChatCertsURL:       g.srv.URL + "/x509",
		OIDCCertsURL:       g.srv.URL + "/oidc-certs",
		APIBase:            g.srv.URL,
		SyncWait:           2 * time.Second,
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

func messageEvent(spaceType, name, text, argText string) map[string]any {
	return map[string]any{
		"type":  "MESSAGE",
		"space": map[string]any{"name": "spaces/AAA", "spaceType": spaceType},
		"message": map[string]any{
			"name": name, "text": text, "argumentText": argText,
			"sender": map[string]any{"name": "users/42", "displayName": "Alice", "type": "HUMAN", "email": "alice@example.com"},
			"thread": map[string]any{"name": "spaces/AAA/threads/T1"},
		},
		"user": map[string]any{"name": "users/42", "type": "HUMAN"},
	}
}

func send(t *testing.T, h http.Handler, token string, ev any) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(ev)
	req := httptest.NewRequest(http.MethodPost, "/googlechat", bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func TestGoogleChatVerificationRejects(t *testing.T) {
	g := newFakeGoogle(t)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	ag := &gatewaytest.Agent{Reply: "x"}
	b := newTestBot(t, g, ag, nil)
	ev := messageEvent("DIRECT_MESSAGE", "spaces/AAA/messages/1", "hi", "hi")
	for name, tok := range map[string]string{
		"missing":      "",
		"bad sig":      g.chatToken(t, other, nil),
		"wrong aud":    g.chatToken(t, g.chatKey, func(m map[string]any) { m["aud"] = "999" }),
		"wrong iss":    g.chatToken(t, g.chatKey, func(m map[string]any) { m["iss"] = "evil@example.com" }),
		"expired":      g.chatToken(t, g.chatKey, func(m map[string]any) { m["exp"] = time.Now().Add(-time.Hour).Unix() }),
		"oidc for num": g.oidcToken(t, projectNumber, ChatIssuer),
	} {
		if code, _ := send(t, http.HandlerFunc(b.ServeHTTP), tok, ev); code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, code)
		}
	}
	// Endpoint-URL audience: email must be the Chat system account.
	const endpoint = "https://bot.example.com/googlechat"
	b2 := newTestBot(t, g, ag, func(c *Config) { c.Audience = endpoint })
	if code, _ := send(t, http.HandlerFunc(b2.ServeHTTP), g.oidcToken(t, endpoint, "someone@evil.example"), ev); code != 401 {
		t.Errorf("wrong email: got %d", code)
	}
	if code, _ := send(t, http.HandlerFunc(b2.ServeHTTP), g.oidcToken(t, "https://other.example/", ChatIssuer), ev); code != 401 {
		t.Errorf("wrong URL audience: got %d", code)
	}
	time.Sleep(50 * time.Millisecond)
	if got := ag.Inputs(); len(got) != 0 {
		t.Fatalf("rejected requests reached the agent: %v", got)
	}
	// And the right OIDC token is accepted.
	if code, _ := send(t, http.HandlerFunc(b2.ServeHTTP), g.oidcToken(t, endpoint, ChatIssuer), ev); code != 200 {
		t.Errorf("valid OIDC token: got %d", code)
	}
}

func TestGoogleChatSyncReply(t *testing.T) {
	g := newFakeGoogle(t)
	ag := &gatewaytest.Agent{Reply: "quick answer"}
	b := newTestBot(t, g, ag, nil)
	code, out := send(t, http.HandlerFunc(b.ServeHTTP), g.chatToken(t, g.chatKey, nil),
		messageEvent("SPACE", "spaces/AAA/messages/2", "@Overkill what time is it", "what time is it"))
	if code != 200 || out["text"] != "quick answer" {
		t.Fatalf("sync reply: %d %v", code, out)
	}
	got := ag.Inputs()
	if len(got) != 1 || !strings.Contains(got[0], "what time is it") || strings.Contains(got[0], "@Overkill") {
		t.Fatalf("agent got %v", got)
	}
	if len(g.rec.All()) != 0 || g.tokenCalls.Load() != 0 {
		t.Fatal("a synchronous answer should not call the REST API")
	}
	// Add-on event format gets the add-on response shape.
	addon := map[string]any{
		"commonEventObject": map[string]any{"hostApp": "CHAT"},
		"chat": map[string]any{
			"user": map[string]any{"name": "users/42", "type": "HUMAN"},
			"messagePayload": map[string]any{
				"space":   map[string]any{"name": "spaces/AAA", "spaceType": "DIRECT_MESSAGE"},
				"message": map[string]any{"name": "spaces/AAA/messages/3", "text": "hello", "sender": map[string]any{"name": "users/42", "type": "HUMAN"}},
			},
		},
	}
	_, out = send(t, http.HandlerFunc(b.ServeHTTP), g.chatToken(t, g.chatKey, nil), addon)
	if _, ok := out["hostAppDataAction"]; !ok {
		t.Fatalf("add-on response shape: %v", out)
	}
}

func TestGoogleChatAsyncReplyViaREST(t *testing.T) {
	g := newFakeGoogle(t)
	ag := &gatewaytest.Agent{Reply: "slow answer", Delay: 600 * time.Millisecond}
	b := newTestBot(t, g, ag, func(c *Config) { c.SyncWait = 150 * time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.runCtx = ctx
	code, out := send(t, http.HandlerFunc(b.ServeHTTP), g.chatToken(t, g.chatKey, nil),
		messageEvent("DIRECT_MESSAGE", "spaces/AAA/messages/4", "think hard", "think hard"))
	if code != 200 || !strings.Contains(out["text"].(string), "Working on it") {
		t.Fatalf("expected a working note, got %d %v", code, out)
	}
	req, ok := g.rec.Wait(5*time.Second, func(q gatewaytest.Request) bool {
		return q.Method == http.MethodPost && q.Path == "/v1/spaces/AAA/messages"
	})
	if !ok {
		t.Fatal("no REST message")
	}
	if req.Auth != "Bearer sa-token" || !strings.Contains(string(req.Body), "slow answer") ||
		!strings.Contains(string(req.Body), "spaces/AAA/threads/T1") ||
		!strings.Contains(req.Query, "REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD") {
		t.Fatalf("bad REST call: %+v body=%s", req, req.Body)
	}
	// Token is cached across sends.
	if err := b.Notify(context.Background(), "spaces/AAA", "note"); err != nil {
		t.Fatal(err)
	}
	if n := g.tokenCalls.Load(); n != 1 {
		t.Fatalf("token fetched %d times, want 1", n)
	}
	if err := b.Notify(context.Background(), "../etc", "x"); err == nil {
		t.Fatal("invalid space accepted")
	}
}

func TestGoogleChatIgnoresBotsAndDuplicates(t *testing.T) {
	g := newFakeGoogle(t)
	ag := &gatewaytest.Agent{Reply: "ok"}
	b := newTestBot(t, g, ag, func(c *Config) { c.AllowedUsers = map[string]bool{"users/42": true} })
	h := http.HandlerFunc(b.ServeHTTP)
	tok := g.chatToken(t, g.chatKey, nil)
	ev := messageEvent("DIRECT_MESSAGE", "spaces/AAA/messages/5", "hi", "hi")
	send(t, h, tok, ev)
	send(t, h, tok, ev) // retry of the same message
	botEv := messageEvent("DIRECT_MESSAGE", "spaces/AAA/messages/6", "hi", "hi")
	botEv["message"].(map[string]any)["sender"] = map[string]any{"name": "users/app", "type": "BOT"}
	send(t, h, tok, botEv)
	other := messageEvent("DIRECT_MESSAGE", "spaces/AAA/messages/7", "hi", "hi")
	other["message"].(map[string]any)["sender"] = map[string]any{"name": "users/99", "type": "HUMAN"}
	send(t, h, tok, other)
	if got := ag.Inputs(); len(got) != 1 {
		t.Fatalf("agent got %d prompts, want 1: %v", len(got), got)
	}
}

func TestParseServiceAccount(t *testing.T) {
	g := newFakeGoogle(t)
	if _, err := ParseServiceAccount(g.serviceAccountJSON(t)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"{", `{"client_email":"x"}`, `{"client_email":"x","private_key":"nope"}`} {
		if _, err := ParseServiceAccount(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
