package line

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
)

const secret = "8c570fa6dd201bb328f1c1eac23a96d8"

// Test vector from https://developers.line.biz/en/docs/messaging-api/verify-webhook-signature/
func TestLineSignatureVector(t *testing.T) {
	body := []byte(`{"destination":"U8e742f61d673b39c7fff3cecb7536ef0","events":[]}`)
	if !ValidSignature(secret, body, "GhRKmvmHys4Pi8DxkF4+EayaH0OqtJtaZxgTD9fMDLs=") {
		t.Fatal("documented signature rejected")
	}
	if ValidSignature(secret, body, "GhRKmvmHys4Pi8DxkF4+EayaH0OqtJtaZxgTD9fMDLt=") || ValidSignature(secret, body, "") {
		t.Fatal("bad signature accepted")
	}
}

type fakeLine struct {
	srv         *httptest.Server
	rec         gatewaytest.Recorder
	replyStatus atomic.Int32
}

func newFakeLine(t *testing.T) *fakeLine {
	f := &fakeLine{}
	f.replyStatus.Store(200)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.rec.Add(gatewaytest.Request{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: body})
		switch {
		case strings.HasSuffix(r.URL.Path, "/content"):
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG fake"))
		case r.URL.Path == "/v2/bot/message/reply" && f.replyStatus.Load() != 200:
			w.WriteHeader(int(f.replyStatus.Load()))
			_, _ = w.Write([]byte(`{"message":"Invalid reply token"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newTestBot(t *testing.T, f *fakeLine, ag *gatewaytest.Agent, mutate func(*Config)) *Bot {
	t.Helper()
	cfg := Config{
		ChannelSecret:      secret,
		ChannelAccessToken: "line-token",
		RequireMention:     true,
		Listener:           gateway.NewWebhookListener("127.0.0.1:0"),
		APIBase:            f.srv.URL,
		DataBase:           f.srv.URL,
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

func sign(body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func deliver(t *testing.T, h http.Handler, events []map[string]any, sig func([]byte) string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"destination": "Ubot", "events": events})
	req := httptest.NewRequest(http.MethodPost, "/line", bytes.NewReader(body))
	if sig != nil {
		req.Header.Set("X-Line-Signature", sig(body))
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code
}

func textEvent(id, srcType, text string, mentionees ...map[string]any) map[string]any {
	src := map[string]any{"type": srcType, "userId": "Ualice"}
	if srcType == "group" {
		src["groupId"] = "Cgroup"
	}
	msg := map[string]any{"id": "m" + id, "type": "text", "text": text}
	if len(mentionees) > 0 {
		msg["mention"] = map[string]any{"mentionees": mentionees}
	}
	return map[string]any{
		"type": "message", "mode": "active", "replyToken": "rt-" + id, "webhookEventId": "ev-" + id,
		"timestamp": time.Now().UnixMilli(), "source": src, "message": msg,
		"deliveryContext": map[string]any{"isRedelivery": false},
	}
}

func TestLineRejectsBadSignature(t *testing.T) {
	f := newFakeLine(t)
	ag := &gatewaytest.Agent{Reply: "x"}
	b := newTestBot(t, f, ag, nil)
	ev := []map[string]any{textEvent("1", "user", "hi")}
	if code := deliver(t, http.HandlerFunc(b.ServeHTTP), ev, nil); code != 401 {
		t.Fatalf("missing signature: %d", code)
	}
	if code := deliver(t, http.HandlerFunc(b.ServeHTTP), ev, func([]byte) string { return sign([]byte("other")) }); code != 401 {
		t.Fatalf("wrong signature: %d", code)
	}
	if code := deliver(t, http.HandlerFunc(b.ServeHTTP), ev, func([]byte) string { return "!!notbase64" }); code != 401 {
		t.Fatalf("garbage signature: %d", code)
	}
	time.Sleep(100 * time.Millisecond)
	if len(ag.Inputs()) != 0 || len(f.rec.All()) != 0 {
		t.Fatal("rejected webhook was processed")
	}
	// The console's verify request (no events) gets 200.
	if code := deliver(t, http.HandlerFunc(b.ServeHTTP), nil, sign); code != 200 {
		t.Fatalf("verify request: %d", code)
	}
}

func TestLineReplyThenPush(t *testing.T) {
	f := newFakeLine(t)
	ag := &gatewaytest.Agent{Reply: "hello back"}
	b := newTestBot(t, f, ag, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = b.Run(ctx) }()
	addr := waitListen(t, b.cfg.Listener)

	body, _ := json.Marshal(map[string]any{"destination": "Ubot", "events": []any{textEvent("1", "user", "hi there")}})
	req, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/line", bytes.NewReader(body))
	req.Header.Set("X-Line-Signature", sign(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := ag.WaitInputs(1, 5*time.Second); len(got) != 1 || !strings.Contains(got[0], "hi there") {
		t.Fatalf("agent got %v", got)
	}
	rep, ok := f.rec.Wait(5*time.Second, func(q gatewaytest.Request) bool { return q.Path == "/v2/bot/message/reply" })
	if !ok || rep.Auth != "Bearer line-token" || !strings.Contains(string(rep.Body), `"replyToken":"rt-1"`) ||
		!strings.Contains(string(rep.Body), "hello back") {
		t.Fatalf("reply call: %+v %s", rep, rep.Body)
	}
	if _, ok := f.rec.Wait(time.Second, func(q gatewaytest.Request) bool { return q.Path == "/v2/bot/chat/loading/start" }); !ok {
		t.Fatal("no loading animation for a 1:1 chat")
	}
	// Redelivery of the same event is dropped.
	req2, _ := http.NewRequest(http.MethodPost, "http://"+addr+"/line", bytes.NewReader(body))
	req2.Header.Set("X-Line-Signature", sign(body))
	if resp, err := http.DefaultClient.Do(req2); err == nil {
		resp.Body.Close()
	}
	time.Sleep(100 * time.Millisecond)
	if len(ag.Inputs()) != 1 {
		t.Fatal("duplicate event dispatched")
	}

	// An expired/used reply token falls back to push.
	f.replyStatus.Store(400)
	r := &lineReply{bot: b, to: "Ualice", token: "rt-x", received: time.Now()}
	if err := r.Final(context.Background(), "", "via push"); err != nil {
		t.Fatal(err)
	}
	push, ok := f.rec.Wait(time.Second, func(q gatewaytest.Request) bool { return q.Path == "/v2/bot/message/push" })
	if !ok || !strings.Contains(string(push.Body), `"to":"Ualice"`) || !strings.Contains(string(push.Body), "via push") {
		t.Fatalf("push fallback: %+v", push)
	}
	// A second Final on the same reply never reuses the token.
	before := len(f.rec.All())
	_ = r.Final(context.Background(), "", "again")
	for _, q := range f.rec.All()[before:] {
		if q.Path == "/v2/bot/message/reply" {
			t.Fatal("reply token reused")
		}
	}
}

func TestLineGroupMentionRule(t *testing.T) {
	f := newFakeLine(t)
	ag := &gatewaytest.Agent{Reply: "ok"}
	b := newTestBot(t, f, ag, nil)
	var got []gateway.Inbound
	done := make(chan struct{}, 4)
	b.dispatch = func(in gateway.Inbound, _ gateway.Reply) { got = append(got, in); done <- struct{}{} }
	h := http.HandlerFunc(b.ServeHTTP)
	deliver(t, h, []map[string]any{textEvent("1", "group", "no mention")}, sign)
	deliver(t, h, []map[string]any{textEvent("2", "group", "@Bob hi", map[string]any{"index": 0, "length": 4, "type": "user", "userId": "Ubob"})}, sign)
	deliver(t, h, []map[string]any{textEvent("3", "group", "@All hi", map[string]any{"index": 0, "length": 4, "type": "all"})}, sign)
	deliver(t, h, []map[string]any{textEvent("4", "group", "🍎 @Overkill deploy", map[string]any{"index": 3, "length": 9, "type": "user", "userId": "Ubot", "isSelf": true})}, sign)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("mentioned message not dispatched")
	}
	time.Sleep(100 * time.Millisecond)
	if len(got) != 1 {
		t.Fatalf("got %d dispatches, want 1", len(got))
	}
	if got[0].Text != "🍎  deploy" || got[0].IsDirect || got[0].ChatKey != "line:Cgroup" || got[0].From != "Ualice" {
		t.Fatalf("bad inbound %+v", got[0])
	}
}

func TestLineImage(t *testing.T) {
	f := newFakeLine(t)
	b := newTestBot(t, f, nil, nil)
	done := make(chan gateway.Inbound, 1)
	b.dispatch = func(in gateway.Inbound, _ gateway.Reply) { done <- in }
	ev := map[string]any{
		"type": "message", "mode": "active", "replyToken": "rt", "webhookEventId": "img-1",
		"source":  map[string]any{"type": "user", "userId": "Ualice"},
		"message": map[string]any{"id": "123", "type": "image", "contentProvider": map[string]any{"type": "line"}},
	}
	deliver(t, http.HandlerFunc(b.ServeHTTP), []map[string]any{ev}, sign)
	select {
	case in := <-done:
		if len(in.Images) != 1 || in.Images[0].Mime != "image/png" {
			t.Fatalf("image not attached: %+v", in)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("image message not dispatched")
	}
}

func TestSplitUTF16(t *testing.T) {
	s := strings.Repeat("🍎", 3000) // 6000 units
	parts := splitUTF16(s, maxTextUnits)
	if len(parts) != 2 {
		t.Fatalf("parts=%d", len(parts))
	}
	for _, p := range parts {
		if n := len(utf16.Encode([]rune(p))); n > maxTextUnits {
			t.Fatalf("part has %d units", n)
		}
	}
	if strings.Join(parts, "") != s {
		t.Fatal("split lost text")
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
