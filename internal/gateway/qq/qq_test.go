package qq

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/chattest"
)

// ── fake QQ platform: token endpoint, OpenAPI and WebSocket gateway ────

type sentMsg struct {
	Path string
	Auth string
	Body map[string]any
}

type fakeQQ struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	writeMu     sync.Mutex // gorilla websocket allows one writer at a time
	tokenCalls  int
	sent        []sentMsg
	frames      []map[string]any // client -> server frames, all connections
	conns       []*websocket.Conn
	heartbeatMs int
	ignoreHB    bool // do not ACK heartbeats
}

func startQQ(t *testing.T) *fakeQQ {
	f := &fakeQQ{t: t, heartbeatMs: 300}
	up := websocket.Upgrader{}
	mux := http.NewServeMux()
	mux.HandleFunc("/app/getAppAccessToken", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["appId"] != "102000001" || body["clientSecret"] != "client-secret" {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"code":100016,"message":"invalid appid or secret"}`)
			return
		}
		f.mu.Lock()
		f.tokenCalls++
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"access_token":"tok-abc","expires_in":"7200"}`)
	})
	mux.HandleFunc("/gateway", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "QQBot tok-abc" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/ws"})
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns = append(f.conns, c)
		hb := f.heartbeatMs
		f.mu.Unlock()
		f.writeJSON(c, map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": hb}})
		for {
			var fr map[string]any
			if err := c.ReadJSON(&fr); err != nil {
				return
			}
			f.mu.Lock()
			f.frames = append(f.frames, fr)
			ignore := f.ignoreHB
			f.mu.Unlock()
			switch int(fr["op"].(float64)) {
			case 1:
				if !ignore {
					f.writeJSON(c, map[string]any{"op": 11})
				}
			case 2:
				f.writeJSON(c, map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{
					"version": 1, "session_id": "sess-1", "user": map[string]any{"id": "1", "username": "okbot", "bot": true}, "shard": []int{0, 1},
				}})
			case 6:
				f.writeJSON(c, map[string]any{"op": 0, "s": 50, "t": "RESUMED", "d": ""})
			}
		}
	})
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.sent = append(f.sent, sentMsg{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: body})
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"id":"sent-1","timestamp":"2026-11-24T10:00:00+08:00"}`)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		f.mu.Lock()
		for _, c := range f.conns {
			_ = c.Close()
		}
		f.mu.Unlock()
		f.srv.Close()
	})
	return f
}

// push writes an event to the newest gateway connection.
func (f *fakeQQ) push(v any) {
	f.mu.Lock()
	c := f.conns[len(f.conns)-1]
	f.mu.Unlock()
	f.writeJSON(c, v)
}

// writeJSON serializes writers: the server goroutine and push() both write.
func (f *fakeQQ) writeJSON(c *websocket.Conn, v any) {
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	_ = c.WriteJSON(v)
}

func (f *fakeQQ) framesOp(op int) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, fr := range f.frames {
		if int(fr["op"].(float64)) == op {
			out = append(out, fr)
		}
	}
	return out
}

func (f *fakeQQ) sentMsgs() []sentMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMsg(nil), f.sent...)
}

func (f *fakeQQ) connCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

func startBot(t *testing.T, f *fakeQQ, ag *chattest.Agent, allowed ...string) *Bot {
	t.Helper()
	b, err := NewBot(Config{
		AppID: "102000001", ClientSecret: "client-secret", AllowedUsers: allowed,
		APIBase: f.srv.URL, TokenURL: f.srv.URL + "/app/getAppAccessToken",
		MinBackoff: 20 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
	}, chattest.Dispatcher(t, ag))
	if err != nil {
		t.Fatal(err)
	}
	if testing.Verbose() {
		b.Logger = log.New(os.Stderr, "[qq-test] ", log.Lmicroseconds)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = b.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("bot did not stop")
		}
	})
	chattest.Eventually(t, "READY", b.Healthy)
	return b
}

func c2c(id, openid, content string) map[string]any {
	return map[string]any{"op": 0, "s": 2, "t": "C2C_MESSAGE_CREATE", "id": "ev-" + id, "d": map[string]any{
		"id": id, "content": content, "timestamp": "2026-11-24T10:00:00+08:00",
		"author": map[string]any{"user_openid": openid},
	}}
}

// ── tests ───────────────────────────────────────────────────────────────

func TestQQIdentifyAndC2CReply(t *testing.T) {
	f := startQQ(t)
	ag := &chattest.Agent{Reply: "你好, done"}
	startBot(t, f, ag)

	id := f.framesOp(2)
	if len(id) != 1 {
		t.Fatalf("identify frames = %d", len(id))
	}
	d := id[0]["d"].(map[string]any)
	if d["token"] != "QQBot tok-abc" || d["intents"] != float64(1<<25) {
		t.Errorf("identify = %v", d)
	}

	f.push(c2c("msg-1", "USER_OPENID_A", " 帮我看看 "))
	if got := ag.WaitInputs(t, 1); got[0] != "帮我看看" {
		t.Errorf("agent input = %q", got)
	}
	chattest.Eventually(t, "reply", func() bool { return len(f.sentMsgs()) == 1 })
	s := f.sentMsgs()[0]
	if s.Path != "/v2/users/USER_OPENID_A/messages" || s.Auth != "QQBot tok-abc" ||
		s.Body["content"] != "你好, done" || s.Body["msg_type"] != float64(0) ||
		s.Body["msg_id"] != "msg-1" || s.Body["msg_seq"] != float64(1) {
		t.Errorf("sent = %+v", s)
	}

	// The platform may push the same message twice: handled once.
	f.push(c2c("msg-1", "USER_OPENID_A", "帮我看看"))
	time.Sleep(100 * time.Millisecond)
	if n := len(ag.Inputs()); n != 1 {
		t.Errorf("duplicate handled: %d inputs", n)
	}
	f.mu.Lock()
	calls := f.tokenCalls
	f.mu.Unlock()
	if calls != 1 {
		t.Errorf("token fetched %d times, want 1 (cached)", calls)
	}
}

func TestQQGroupAtMessageRepliesToGroup(t *testing.T) {
	f := startQQ(t)
	ag := &chattest.Agent{Reply: "group answer"}
	startBot(t, f, ag)
	f.push(map[string]any{"op": 0, "s": 3, "t": "GROUP_AT_MESSAGE_CREATE", "d": map[string]any{
		"id": "gmsg-1", "content": " status", "group_openid": "GROUP_X", "group_id": "GROUP_X",
		"author": map[string]any{"id": "M1", "member_openid": "MEMBER_1"},
	}})
	if got := ag.WaitInputs(t, 1); got[0] != "status" {
		t.Errorf("agent input = %q", got)
	}
	chattest.Eventually(t, "group reply", func() bool { return len(f.sentMsgs()) == 1 })
	if s := f.sentMsgs()[0]; s.Path != "/v2/groups/GROUP_X/messages" || s.Body["msg_id"] != "gmsg-1" {
		t.Errorf("sent = %+v", s)
	}
}

func TestQQAllowlistIgnoresOthers(t *testing.T) {
	f := startQQ(t)
	ag := &chattest.Agent{Reply: "ok"}
	startBot(t, f, ag, "USER_OK")
	f.push(c2c("m1", "USER_STRANGER", "$ whoami"))
	f.push(c2c("m2", "USER_OK", "hello"))
	if got := ag.WaitInputs(t, 1); got[0] != "hello" {
		t.Errorf("agent input = %q", got)
	}
	time.Sleep(100 * time.Millisecond)
	for _, s := range f.sentMsgs() {
		if strings.Contains(s.Path, "USER_STRANGER") {
			t.Errorf("answered an unlisted user: %+v", s)
		}
	}
	if n := len(ag.Inputs()); n != 1 {
		t.Errorf("inputs = %d", n)
	}
}

func TestQQHeartbeatCarriesSequence(t *testing.T) {
	f := startQQ(t)
	startBot(t, f, &chattest.Agent{})
	chattest.Eventually(t, "heartbeat with seq", func() bool {
		for _, fr := range f.framesOp(1) {
			if fr["d"] == float64(1) {
				return true
			}
		}
		return false
	})
}

func TestQQReconnectResumesAndInvalidSessionReidentifies(t *testing.T) {
	f := startQQ(t)
	b := startBot(t, f, &chattest.Agent{})
	f.push(map[string]any{"op": 0, "s": 42, "t": "SOMETHING_ELSE", "d": map[string]any{}})
	chattest.Eventually(t, "seq 42", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.seq == 42 })

	f.push(map[string]any{"op": 7})
	chattest.Eventually(t, "resume", func() bool { return len(f.framesOp(6)) == 1 })
	r := f.framesOp(6)[0]["d"].(map[string]any)
	if r["session_id"] != "sess-1" || r["seq"] != float64(42) || r["token"] != "QQBot tok-abc" {
		t.Errorf("resume = %v", r)
	}

	chattest.Eventually(t, "second connection", func() bool { return f.connCount() >= 2 })
	chattest.Eventually(t, "resumed healthy", b.Healthy)
	f.push(map[string]any{"op": 9, "d": false})
	chattest.Eventually(t, "re-identify", func() bool { return len(f.framesOp(2)) == 2 })
}

func TestQQMissedHeartbeatAckReconnects(t *testing.T) {
	f := startQQ(t)
	f.mu.Lock()
	f.ignoreHB = true
	f.heartbeatMs = 60
	f.mu.Unlock()
	startBot(t, f, &chattest.Agent{})
	chattest.Eventually(t, "reconnect after zombie", func() bool { return f.connCount() >= 2 })
}

func TestQQNotifyAndConfig(t *testing.T) {
	f := startQQ(t)
	b, err := NewBot(Config{AppID: "102000001", ClientSecret: "client-secret", APIBase: f.srv.URL, TokenURL: f.srv.URL + "/app/getAppAccessToken"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Notify(context.Background(), "group:GROUP_X", strings.Repeat("长", 1900)); err != nil {
		t.Fatal(err)
	}
	sent := f.sentMsgs()
	if len(sent) != 3 || sent[0].Path != "/v2/groups/GROUP_X/messages" || sent[0].Body["msg_id"] != nil {
		t.Errorf("notify sent %d parts: %+v", len(sent), sent[0])
	}
	if err := b.Notify(context.Background(), "chan:x", "y"); err == nil {
		t.Error("bad target accepted")
	}
	bad, _ := NewBot(Config{AppID: "102000001", ClientSecret: "wrong", APIBase: f.srv.URL, TokenURL: f.srv.URL + "/app/getAppAccessToken"}, nil)
	if err := bad.Notify(context.Background(), "u", "x"); err == nil || !strings.Contains(err.Error(), "invalid appid") || strings.Contains(err.Error(), "wrong") {
		t.Errorf("bad secret error = %v", err)
	}
	if _, err := NewBot(Config{AppID: "1"}, nil); err == nil {
		t.Error("missing secret accepted")
	}
	if b, _ := NewBot(Config{AppID: "1", ClientSecret: "s", Sandbox: true}, nil); b.cfg.APIBase != SandboxAPIBase {
		t.Errorf("sandbox base = %s", b.cfg.APIBase)
	}
}
