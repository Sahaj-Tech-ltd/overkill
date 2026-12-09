package dingtalk

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
)

type fakeDing struct {
	srv        *httptest.Server
	rec        gatewaytest.Recorder
	opens      atomic.Int32
	tokenCalls atomic.Int32
	acks       chan ack
	conns      chan *websocket.Conn
}

func newFakeDing(t *testing.T) *fakeDing {
	f := &fakeDing{acks: make(chan ack, 32), conns: make(chan *websocket.Conn, 4)}
	up := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/gateway/connections/open", func(w http.ResponseWriter, r *http.Request) {
		f.opens.Add(1)
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["clientId"] != "ding-app" || in["clientSecret"] != "ding-secret" {
			http.Error(w, "bad credentials", 401)
			return
		}
		subs, _ := json.Marshal(in["subscriptions"])
		if !strings.Contains(string(subs), BotTopic) {
			http.Error(w, "no robot subscription", 400)
			return
		}
		ws := "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/connect"
		_ = json.NewEncoder(w).Encode(map[string]string{"endpoint": ws, "ticket": "tick-1"})
	})
	mux.HandleFunc("/connect", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ticket") != "tick-1" {
			http.Error(w, "bad ticket", 403)
			return
		}
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.conns <- c
		for {
			var a ack
			if err := c.ReadJSON(&a); err != nil {
				return
			}
			f.acks <- a
		}
	})
	mux.HandleFunc("/v1.0/oauth2/accessToken", func(w http.ResponseWriter, r *http.Request) {
		f.tokenCalls.Add(1)
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in["appKey"] != "ding-app" || in["appSecret"] != "ding-secret" {
			http.Error(w, "bad", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "ding-token", "expireIn": 7200})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.rec.Add(gatewaytest.Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			Auth: r.Header.Get("x-acs-dingtalk-access-token"), Body: body})
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func newTestBot(t *testing.T, f *fakeDing, ag *gatewaytest.Agent, mutate func(*Config)) *Bot {
	t.Helper()
	cfg := Config{
		ClientID: "ding-app", ClientSecret: "ding-secret", RequireMention: true,
		APIBase: f.srv.URL, AllowInsecureWS: true,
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

func (f *fakeDing) robotMessage(id, convType, text string, atMe bool, webhookExpiry time.Time) string {
	m := map[string]any{
		"conversationId": "cidConv", "conversationType": convType, "chatbotUserId": "bot",
		"msgId": id, "senderNick": "Alice", "senderStaffId": "staff-alice", "senderId": "$:alice",
		"isInAtList": atMe, "sessionWebhook": f.srv.URL + "/robot/sendBySession?session=s1",
		"sessionWebhookExpiredTime": webhookExpiry.UnixMilli(), "robotCode": "ding-app",
		"msgtype": "text", "text": map[string]string{"content": text},
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func TestDingTalkStreamEndToEnd(t *testing.T) {
	f := newFakeDing(t)
	ag := &gatewaytest.Agent{Reply: "pong from agent"}
	b := newTestBot(t, f, ag, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = b.Run(ctx) }()

	var conn *websocket.Conn
	select {
	case conn = <-f.conns:
	case <-time.After(5 * time.Second):
		t.Fatal("bot did not connect")
	}
	// SYSTEM ping is echoed.
	_ = conn.WriteJSON(frame{SpecVersion: "1.0", Type: "SYSTEM",
		Headers: map[string]string{"topic": "ping", "messageId": "p1", "contentType": "application/json"},
		Data:    `{"opaque":"xyz"}`})
	a := waitAck(t, f)
	if a.Code != 200 || a.Headers["messageId"] != "p1" || a.Data != `{"opaque":"xyz"}` {
		t.Fatalf("ping ack: %+v", a)
	}
	// Robot callback is acked and dispatched.
	_ = conn.WriteJSON(frame{SpecVersion: "1.0", Type: "CALLBACK",
		Headers: map[string]string{"topic": BotTopic, "messageId": "m1", "contentType": "application/json"},
		Data:    f.robotMessage("msg-1", "1", " hello robot", false, time.Now().Add(90*time.Minute))})
	if a := waitAck(t, f); a.Code != 200 || a.Headers["messageId"] != "m1" {
		t.Fatalf("callback ack: %+v", a)
	}
	if got := ag.WaitInputs(1, 5*time.Second); len(got) != 1 || !strings.Contains(got[0], "hello robot") {
		t.Fatalf("agent got %v", got)
	}
	rep, ok := f.rec.Wait(5*time.Second, func(q gatewaytest.Request) bool { return q.Path == "/robot/sendBySession" })
	if !ok || !strings.Contains(string(rep.Body), "pong from agent") || !strings.Contains(string(rep.Body), `"msgtype":"markdown"`) {
		t.Fatalf("session webhook reply: %+v %s", rep, rep.Body)
	}
	if b.Healthy() != true {
		t.Fatal("bot should report healthy while connected")
	}
	// disconnect makes the bot reconnect with a fresh ticket.
	_ = conn.WriteJSON(frame{Type: "SYSTEM", Headers: map[string]string{"topic": "disconnect", "messageId": "d1"}, Data: `{"reason":"connection is expired"}`})
	select {
	case <-f.conns:
	case <-time.After(10 * time.Second):
		t.Fatal("bot did not reconnect after disconnect")
	}
	if n := f.opens.Load(); n < 2 {
		t.Fatalf("connections/open called %d times", n)
	}
}

func waitAck(t *testing.T, f *fakeDing) ack {
	t.Helper()
	select {
	case a := <-f.acks:
		return a
	case <-time.After(5 * time.Second):
		t.Fatal("no ack")
	}
	return ack{}
}

func TestDingTalkGroupMentionAndAllowList(t *testing.T) {
	f := newFakeDing(t)
	b := newTestBot(t, f, nil, nil)
	var mu sync.Mutex
	var got []gateway.Inbound
	b.dispatch = func(in gateway.Inbound, _ gateway.Reply) { mu.Lock(); got = append(got, in); mu.Unlock() }
	exp := time.Now().Add(time.Hour)
	b.handleMessage([]byte(f.robotMessage("1", "2", "not for me", false, exp)))
	b.handleMessage([]byte(f.robotMessage("2", "2", " run it", true, exp)))
	b.handleMessage([]byte(f.robotMessage("2", "2", " run it", true, exp))) // duplicate
	b.handleMessage([]byte(f.robotMessage("3", "1", "dm", false, exp)))
	if len(got) != 2 || got[0].Text != "run it" || got[0].IsDirect || got[0].ChatKey != "dingtalk:cidConv" ||
		got[0].From != "staff-alice" || !got[1].IsDirect {
		t.Fatalf("got %+v", got)
	}
	b2 := newTestBot(t, f, nil, func(c *Config) { c.AllowedUsers = map[string]bool{"staff-bob": true} })
	var got2 []gateway.Inbound
	b2.dispatch = func(in gateway.Inbound, _ gateway.Reply) { got2 = append(got2, in) }
	b2.handleMessage([]byte(f.robotMessage("4", "1", "dm", false, exp)))
	if len(got2) != 0 {
		t.Fatal("unlisted user dispatched")
	}
}

func TestDingTalkExpiredWebhookUsesOpenAPI(t *testing.T) {
	f := newFakeDing(t)
	b := newTestBot(t, f, nil, nil)
	var m RobotMessage
	_ = json.Unmarshal([]byte(f.robotMessage("5", "2", "x", true, time.Now().Add(-time.Minute))), &m)
	r := &dingReply{bot: b, msg: m}
	if err := r.Final(context.Background(), "", "late answer"); err != nil {
		t.Fatal(err)
	}
	req, ok := f.rec.Wait(time.Second, func(q gatewaytest.Request) bool { return q.Path == "/v1.0/robot/groupMessages/send" })
	if !ok || req.Auth != "ding-token" || !strings.Contains(string(req.Body), `"openConversationId":"cidConv"`) ||
		!strings.Contains(string(req.Body), `"robotCode":"ding-app"`) || !strings.Contains(string(req.Body), "late answer") {
		t.Fatalf("openapi send: %+v %s", req, req.Body)
	}
	for _, q := range f.rec.All() {
		if q.Path == "/robot/sendBySession" {
			t.Fatal("expired session webhook used")
		}
	}
	// Notify to a user reuses the cached token.
	if err := b.Notify(context.Background(), "user:staff-alice", "hi"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.rec.Wait(time.Second, func(q gatewaytest.Request) bool {
		return q.Path == "/v1.0/robot/oToMessages/batchSend" && strings.Contains(string(q.Body), "staff-alice")
	}); !ok {
		t.Fatal("no batchSend for user notify")
	}
	if n := f.tokenCalls.Load(); n != 1 {
		t.Fatalf("token fetched %d times, want 1", n)
	}
}

func TestDingTalkBadCredentials(t *testing.T) {
	f := newFakeDing(t)
	b := newTestBot(t, f, nil, func(c *Config) { c.ClientSecret = "wrong" })
	if _, err := b.openConnection(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected 401 error, got %v", err)
	}
	b2 := newTestBot(t, f, nil, func(c *Config) { c.AllowInsecureWS = false })
	if _, err := b2.openConnection(context.Background()); err == nil {
		t.Fatal("ws:// endpoint accepted without AllowInsecureWS")
	}
}
