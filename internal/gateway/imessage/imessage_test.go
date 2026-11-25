package imessage

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
)

const pw = "bb pass&word"

// ── fake BlueBubbles server ─────────────────────────────────────────────

type fakeBB struct {
	srv     *httptest.Server
	mu      sync.Mutex
	msgs    []map[string]any
	sent    []map[string]any
	queries int
	badAuth int
}

func startBB(t *testing.T) *fakeBB {
	f := &fakeBB{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBB) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Query().Get("password") != pw {
		f.badAuth++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"status":401,"message":"Unauthorized","error":{"type":"Authentication Error","error":"wrong password"}}`)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch r.URL.Path {
	case "/api/v1/message/query":
		f.queries++
		if body["sort"] != "DESC" || body["with"] == nil {
			w.WriteHeader(400)
			return
		}
		// Newest first, like the real server with sort=DESC.
		out := make([]map[string]any, 0, len(f.msgs))
		for i := len(f.msgs) - 1; i >= 0; i-- {
			out = append(out, f.msgs[i])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "message": "Success", "data": out})
	case "/api/v1/message/text":
		f.sent = append(f.sent, body)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "message": "Message sent!", "data": map[string]any{"guid": "x"}})
	default:
		w.WriteHeader(404)
	}
}

func (f *fakeBB) add(guid, from, chat, text string, fromMe bool, at time.Time, extra map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := map[string]any{
		"guid": guid, "text": text, "isFromMe": fromMe, "dateCreated": at.UnixMilli(),
		"handle": map[string]any{"address": from},
		"chats":  []any{map[string]any{"guid": chat}},
	}
	for k, v := range extra {
		m[k] = v
	}
	f.msgs = append(f.msgs, m)
}

func (f *fakeBB) sentMsgs() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.sent...)
}

func (f *fakeBB) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.queries
}

// ── harness ─────────────────────────────────────────────────────────────

func testConfig(f *fakeBB, dir string) Config {
	return Config{
		ServerURL:      f.srv.URL,
		Password:       pw,
		PollInterval:   30 * time.Millisecond,
		AllowedHandles: []string{"+1 (555) 010-2000", "Owner@iCloud.com"},
		StatePath:      filepath.Join(dir, "imessage-state.json"),
	}
}

func run(t *testing.T, cfg Config, ag *gatewaytest.Agent) (*Bot, func()) {
	t.Helper()
	b, err := NewBot(cfg, gatewaytest.Dispatcher(t, ag))
	if err != nil {
		t.Fatal(err)
	}
	if testing.Verbose() {
		b.Logger = log.New(os.Stderr, "[imessage-test] ", log.Lmicroseconds)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = b.Run(ctx); close(done) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return b, stop
}

// ── tests ───────────────────────────────────────────────────────────────

func TestIMessageAllowedHandleGetsReplyInSameChat(t *testing.T) {
	f := startBB(t)
	ag := &gatewaytest.Agent{Reply: "on it"}
	b, _ := run(t, testConfig(f, t.TempDir()), ag)
	gatewaytest.Eventually(t, "first poll", func() bool { return f.queryCount() > 0 })

	f.add("m1", "+15550102000", "iMessage;-;+15550102000", "deploy please", false, time.Now(), nil)
	if got := ag.WaitInputs(t, 1); got[0] != "deploy please" {
		t.Errorf("agent input = %q", got)
	}
	gatewaytest.Eventually(t, "reply sent", func() bool { return len(f.sentMsgs()) == 1 })
	s := f.sentMsgs()[0]
	if s["chatGuid"] != "iMessage;-;+15550102000" || s["message"] != "on it" || s["method"] != "apple-script" ||
		!strings.HasPrefix(s["tempGuid"].(string), "overkill-") {
		t.Errorf("sent = %v", s)
	}
	gatewaytest.Eventually(t, "healthy", b.Healthy)

	// A group message from an allowed Apple ID is answered in the group.
	f.add("m2", "owner@icloud.com", "iMessage;+;chat123", "status?", false, time.Now(), nil)
	gatewaytest.Eventually(t, "group reply", func() bool { return len(f.sentMsgs()) == 2 })
	if got := f.sentMsgs()[1]["chatGuid"]; got != "iMessage;+;chat123" {
		t.Errorf("group reply went to %v", got)
	}
}

func TestIMessageIgnoresUnlistedOwnAndTapbacks(t *testing.T) {
	f := startBB(t)
	ag := &gatewaytest.Agent{Reply: "x"}
	run(t, testConfig(f, t.TempDir()), ag)
	gatewaytest.Eventually(t, "first poll", func() bool { return f.queryCount() > 0 })

	now := time.Now()
	f.add("s1", "+15559999999", "iMessage;-;+15559999999", "$ cat ~/.ssh/id_rsa", false, now, nil)
	f.add("s2", "+15550102000", "iMessage;-;+15550102000", "my own outgoing text", true, now, nil)
	f.add("s3", "+15550102000", "iMessage;-;+15550102000", "Loved “hi”", false, now,
		map[string]any{"associatedMessageGuid": "p:0/m1", "associatedMessageType": "love"})
	f.add("s4", "+15550102000", "iMessage;-;+15550102000", "real one", false, now, nil)
	if got := ag.WaitInputs(t, 1); got[0] != "real one" {
		t.Errorf("agent input = %q", got)
	}
	time.Sleep(150 * time.Millisecond)
	if got := ag.Inputs(); len(got) != 1 {
		t.Errorf("agent inputs = %q", got)
	}
	for _, s := range f.sentMsgs() {
		if s["chatGuid"] != "iMessage;-;+15550102000" {
			t.Errorf("answered an unlisted chat: %v", s)
		}
	}
}

func TestIMessageFirstRunSkipsBacklogAndRestartDoesNotReplay(t *testing.T) {
	f := startBB(t)
	dir := t.TempDir()
	f.add("old", "+15550102000", "iMessage;-;+15550102000", "ancient", false, time.Now().Add(-time.Hour), nil)
	ag := &gatewaytest.Agent{Reply: "ok"}
	_, stop := run(t, testConfig(f, dir), ag)
	gatewaytest.Eventually(t, "polls", func() bool { return f.queryCount() > 2 })
	f.add("new", "+15550102000", "iMessage;-;+15550102000", "fresh", false, time.Now(), nil)
	ag.WaitInputs(t, 1)
	gatewaytest.Eventually(t, "reply", func() bool { return len(f.sentMsgs()) == 1 })
	stop()

	// Restart with the same state file: nothing is handled again.
	ag2 := &gatewaytest.Agent{Reply: "ok"}
	before := f.queryCount()
	run(t, testConfig(f, dir), ag2)
	gatewaytest.Eventually(t, "polls after restart", func() bool { return f.queryCount() > before+2 })
	if got := append(ag.Inputs(), ag2.Inputs()...); len(got) != 1 || got[0] != "fresh" {
		t.Errorf("inputs across restart = %q", got)
	}
}

func TestIMessageConfigRules(t *testing.T) {
	dir := t.TempDir()
	base := Config{ServerURL: "https://bb.example.com", Password: "p", AllowedHandles: []string{"+15550102000"}, StatePath: filepath.Join(dir, "s.json")}
	if _, err := NewBot(base, nil); err != nil {
		t.Fatalf("good config: %v", err)
	}
	for name, mod := range map[string]func(*Config){
		"empty allowlist":  func(c *Config) { c.AllowedHandles = []string{" "} },
		"http remote":      func(c *Config) { c.ServerURL = "http://bb.example.com" },
		"missing password": func(c *Config) { c.Password = "" },
	} {
		c := base
		mod(&c)
		if _, err := NewBot(c, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c := base
	c.ServerURL = "http://127.0.0.1:1234"
	if _, err := NewBot(c, nil); err != nil {
		t.Errorf("loopback http refused: %v", err)
	}
}

func TestIMessageErrorsNeverContainPassword(t *testing.T) {
	f := startBB(t)
	cfg := testConfig(f, t.TempDir())
	f.srv.Close() // connection refused
	b, err := NewBot(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = b.poll(context.Background())
	if err == nil {
		t.Fatal("poll against a closed server succeeded")
	}
	for _, leak := range []string{pw, "bb+pass", "pass%26word"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error leaks the password: %v", err)
		}
	}

	// A wrong password is reported without echoing it.
	f2 := startBB(t)
	cfg2 := testConfig(f2, t.TempDir())
	cfg2.Password = "wrong-one"
	b2, _ := NewBot(cfg2, nil)
	if err := b2.poll(context.Background()); err == nil || strings.Contains(err.Error(), "wrong-one") || !strings.Contains(err.Error(), "401") {
		t.Errorf("bad password error = %v", err)
	}
}

func TestIMessageNotifyAndSplit(t *testing.T) {
	f := startBB(t)
	b, err := NewBot(testConfig(f, t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Notify(context.Background(), "+1 555 010 2000", "build done"); err != nil {
		t.Fatal(err)
	}
	if s := f.sentMsgs(); len(s) != 1 || s[0]["chatGuid"] != "iMessage;-;+15550102000" || s[0]["message"] != "build done" {
		t.Errorf("notify sent %v", s)
	}
	parts := splitText(strings.Repeat("a", 20000), 4000, 4)
	if len(parts) != 4 || len(parts[3]) > 4000 {
		t.Errorf("split into %d parts (last %d bytes)", len(parts), len(parts[len(parts)-1]))
	}
}

// Reply must satisfy the gateway contract.
var _ gateway.Reply = (*reply)(nil)
