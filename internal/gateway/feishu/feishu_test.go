package feishu

import (
	"bytes"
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
)

const (
	vtoken = "verif-token"
	ekey   = "encrypt-key-123"
	botOID = "ou_bot"
)

// Vector from the Feishu encrypt-key docs (open.larksuite.com,
// event-subscription-configure-/encrypt-key-encryption-configuration-case).
func TestFeishuDecryptVector(t *testing.T) {
	got, err := Decrypt("P37w+VZImNgPEO1RBhJ6RtKl7n6zymIbEG1pReEzghk=", "test key")
	if err != nil || string(got) != "hello world" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := Decrypt("bm90IGNpcGhlcnRleHQ=", "test key"); err == nil {
		t.Fatal("short ciphertext accepted")
	}
}

type fakeFeishu struct {
	srv        *httptest.Server
	rec        gatewaytest.Recorder
	tokenCalls atomic.Int32
	expire     int
}

func newFakeFeishu(t *testing.T) *fakeFeishu {
	f := &fakeFeishu{expire: 7200}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.rec.Add(gatewaytest.Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization"), Body: body})
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			f.tokenCalls.Add(1)
			var in map[string]string
			_ = json.Unmarshal(body, &in)
			if in["app_id"] != "cli_app" || in["app_secret"] != "app-secret" {
				_, _ = w.Write([]byte(`{"code":10014,"msg":"app secret invalid"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok", "tenant_access_token": "t-token", "expire": f.expire})
		case "/open-apis/bot/v3/info":
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","bot":{"open_id":"` + botOID + `","app_name":"Overkill"}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0,"msg":"success","data":{"message_id":"om_reply"}}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newTestBot(t *testing.T, f *fakeFeishu, ag *gatewaytest.Agent, mutate func(*Config)) *Bot {
	t.Helper()
	cfg := Config{
		AppID: "cli_app", AppSecret: "app-secret", VerificationToken: vtoken, EncryptKey: ekey,
		RequireMention: true, Listener: gateway.NewWebhookListener("127.0.0.1:0"), BaseURL: f.srv.URL,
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

func messageEvent(id, chatType, text, token string, mentions ...map[string]any) map[string]any {
	content, _ := json.Marshal(map[string]string{"text": text})
	return map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "e-" + id, "event_type": "im.message.receive_v1", "token": token, "app_id": "cli_app"},
		"event": map[string]any{
			"sender": map[string]any{"sender_id": map[string]any{"open_id": "ou_alice"}, "sender_type": "user"},
			"message": map[string]any{
				"message_id": "om_" + id, "chat_id": "oc_chat", "chat_type": chatType,
				"message_type": "text", "content": string(content), "mentions": mentions,
			},
		},
	}
}

// post sends v encrypted (when key != "") and signed with sigKey.
func post(t *testing.T, h http.Handler, v any, key, sigKey string) *httptest.ResponseRecorder {
	t.Helper()
	plain, _ := json.Marshal(v)
	body := plain
	if key != "" {
		body, _ = json.Marshal(map[string]string{"encrypt": Encrypt(plain, key, []byte("0123456789abcdef"))})
	}
	req := httptest.NewRequest(http.MethodPost, "/feishu", bytes.NewReader(body))
	ts, nonce := "1700000000", "nonce-1"
	req.Header.Set("X-Lark-Request-Timestamp", ts)
	req.Header.Set("X-Lark-Request-Nonce", nonce)
	if sigKey != "" {
		req.Header.Set("X-Lark-Signature", Signature(ts, nonce, sigKey, body))
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

type capture struct {
	mu  sync.Mutex
	ins []gateway.Inbound
	ch  chan struct{}
}

func hook(b *Bot) *capture {
	c := &capture{ch: make(chan struct{}, 8)}
	b.dispatch = func(in gateway.Inbound, _ gateway.Reply) {
		c.mu.Lock()
		c.ins = append(c.ins, in)
		c.mu.Unlock()
		c.ch <- struct{}{}
	}
	return c
}

func (c *capture) all() []gateway.Inbound {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]gateway.Inbound(nil), c.ins...)
}

func TestFeishuURLVerification(t *testing.T) {
	f := newFakeFeishu(t)
	b := newTestBot(t, f, nil, nil)
	h := http.HandlerFunc(b.ServeHTTP)
	ch := map[string]string{"challenge": "abc123", "token": vtoken, "type": "url_verification"}
	rr := post(t, h, ch, ekey, "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"challenge":"abc123"`) {
		t.Fatalf("challenge: %d %s", rr.Code, rr.Body.String())
	}
	ch["token"] = "wrong"
	if rr := post(t, h, ch, ekey, ""); rr.Code != 401 {
		t.Fatalf("wrong token challenge: %d", rr.Code)
	}
	// Plaintext challenge refused while an encrypt key is configured.
	ch["token"] = vtoken
	if rr := post(t, h, ch, "", ""); rr.Code != 401 {
		t.Fatalf("plaintext challenge: %d", rr.Code)
	}
}

func TestFeishuRejectsBadEvents(t *testing.T) {
	f := newFakeFeishu(t)
	b := newTestBot(t, f, nil, nil)
	c := hook(b)
	h := http.HandlerFunc(b.ServeHTTP)
	ev := messageEvent("1", "p2p", "hi", vtoken)
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"no signature":    post(t, h, ev, ekey, ""),
		"wrong sig key":   post(t, h, ev, ekey, "other-key"),
		"wrong enc key":   post(t, h, ev, "other-key", ekey),
		"plaintext":       post(t, h, ev, "", ekey),
		"wrong token":     post(t, h, messageEvent("2", "p2p", "hi", "bad-token"), ekey, ekey),
		"missing token":   post(t, h, messageEvent("3", "p2p", "hi", ""), ekey, ekey),
		"not json at all": func() *httptest.ResponseRecorder { return post(t, h, "x", "", "") }(),
	} {
		if rr.Code != 401 {
			t.Errorf("%s: got %d, want 401", name, rr.Code)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(c.all()); n != 0 {
		t.Fatalf("dispatched %d rejected events", n)
	}
	// Without an encrypt key, the plaintext token is the check.
	b2 := newTestBot(t, f, nil, func(c *Config) { c.EncryptKey = "" })
	c2 := hook(b2)
	if rr := post(t, http.HandlerFunc(b2.ServeHTTP), messageEvent("4", "p2p", "hi", "nope"), "", ""); rr.Code != 401 {
		t.Fatalf("plaintext wrong token: %d", rr.Code)
	}
	if rr := post(t, http.HandlerFunc(b2.ServeHTTP), messageEvent("5", "p2p", "hi", vtoken), "", ""); rr.Code != 200 {
		t.Fatalf("plaintext good token: %d", rr.Code)
	}
	select {
	case <-c2.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("valid plaintext event not dispatched")
	}
}

func TestFeishuGroupMentionRule(t *testing.T) {
	f := newFakeFeishu(t)
	b := newTestBot(t, f, nil, nil)
	c := hook(b)
	h := http.HandlerFunc(b.ServeHTTP)
	post(t, h, messageEvent("1", "group", "hello all", vtoken), ekey, ekey)
	post(t, h, messageEvent("2", "group", "@_user_1 hi", vtoken,
		map[string]any{"key": "@_user_1", "id": map[string]any{"open_id": "ou_bob"}, "name": "Bob"}), ekey, ekey)
	post(t, h, messageEvent("3", "group", "@_user_1 run tests @_user_2", vtoken,
		map[string]any{"key": "@_user_1", "id": map[string]any{"open_id": botOID}, "name": "Overkill"},
		map[string]any{"key": "@_user_2", "id": map[string]any{"open_id": "ou_bob"}, "name": "Bob"}), ekey, ekey)
	select {
	case <-c.ch:
	case <-time.After(3 * time.Second):
		t.Fatal("mentioned message not dispatched")
	}
	time.Sleep(150 * time.Millisecond)
	got := c.all()
	if len(got) != 1 {
		t.Fatalf("got %d dispatches, want 1: %+v", len(got), got)
	}
	if got[0].Text != "run tests @Bob" || got[0].IsDirect || got[0].ChatKey != "feishu:oc_chat" || got[0].From != "ou_alice" {
		t.Fatalf("bad inbound %+v", got[0])
	}
	// Retried delivery is not dispatched again.
	post(t, h, messageEvent("3", "group", "@_user_1 run tests", vtoken,
		map[string]any{"key": "@_user_1", "id": map[string]any{"open_id": botOID}, "name": "Overkill"}), ekey, ekey)
	time.Sleep(100 * time.Millisecond)
	if len(c.all()) != 1 {
		t.Fatal("duplicate message dispatched")
	}
}

func TestFeishuEndToEndReply(t *testing.T) {
	f := newFakeFeishu(t)
	ag := &gatewaytest.Agent{Reply: "done"}
	b := newTestBot(t, f, ag, nil)
	if rr := post(t, http.HandlerFunc(b.ServeHTTP), messageEvent("9", "p2p", "deploy please", vtoken), ekey, ekey); rr.Code != 200 {
		t.Fatalf("status %d", rr.Code)
	}
	if got := ag.WaitInputs(1, 5*time.Second); len(got) != 1 || !strings.Contains(got[0], "deploy please") {
		t.Fatalf("agent got %v", got)
	}
	rep, ok := f.rec.Wait(5*time.Second, func(q gatewaytest.Request) bool { return q.Path == "/open-apis/im/v1/messages/om_9/reply" })
	if !ok || rep.Auth != "Bearer t-token" || !strings.Contains(string(rep.Body), `\"text\":\"done\"`) {
		t.Fatalf("reply: %+v %s", rep, rep.Body)
	}
	// Notify reuses the cached tenant token.
	if err := b.Notify(b.ctx(), "oc_chat", "ping"); err != nil {
		t.Fatal(err)
	}
	if n := f.tokenCalls.Load(); n != 1 {
		t.Fatalf("token fetched %d times, want 1", n)
	}
	if _, ok := f.rec.Wait(time.Second, func(q gatewaytest.Request) bool {
		return q.Path == "/open-apis/im/v1/messages" && q.Query == "receive_id_type=chat_id"
	}); !ok {
		t.Fatal("notify did not call im/v1/messages")
	}
}

func TestFeishuTokenError(t *testing.T) {
	f := newFakeFeishu(t)
	b := newTestBot(t, f, nil, func(c *Config) { c.AppSecret = "wrong" })
	if err := b.Notify(b.ctx(), "oc_chat", "x"); err == nil || !strings.Contains(err.Error(), "10014") {
		t.Fatalf("expected token error, got %v", err)
	}
}
