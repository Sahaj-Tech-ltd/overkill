package wecom

import (
	"context"
	"encoding/json"
	"fmt"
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

// Official sample values from WeCom's WXBizMsgCrypt demo (URL check).
const (
	sampleToken  = "QDG6eK"
	sampleCorpID = "wx5823bf96d3bd56c7"
	sampleAESKey = "jWmYm7qr5nMoAUwZRjGtBxmz3KA1tkAj3ykkR6q2B2C"
)

func TestWeComOfficialURLCheckVector(t *testing.T) {
	c, err := newCryptor(sampleToken, sampleAESKey, sampleCorpID)
	if err != nil {
		t.Fatal(err)
	}
	echo := "P9nAzCzyDtyTWESHep1vC5X9xho/qYX3Zpb4yKa9SKld1DsH3Iyt3tP3zNdtp+4RPcs8TgAE7OaBO+FZXvnaqQ=="
	if !c.verify("5c45ff5e21c57e6ad56bac8758b79b1d9ac89fd3", "1409659589", "263014780", echo) {
		t.Fatal("official sample signature did not verify")
	}
	plain, err := c.decrypt(echo)
	if err != nil || string(plain) != "1616140317555161061" {
		t.Fatalf("decrypt = %q, %v", plain, err)
	}
}

// ── fake WeCom API ──────────────────────────────────────────────────────

type fakeAPI struct {
	srv       *httptest.Server
	mu        sync.Mutex
	tokens    int
	sent      []map[string]any
	expireNow bool // next send answers 42001 once
}

func startAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			if r.URL.Query().Get("corpid") != sampleCorpID || r.URL.Query().Get("corpsecret") != "corp-secret" {
				_, _ = io.WriteString(w, `{"errcode":40001,"errmsg":"invalid credential"}`)
				return
			}
			f.tokens++
			fmt.Fprintf(w, `{"errcode":0,"errmsg":"ok","access_token":"tok-%d","expires_in":7200}`, f.tokens)
		case "/cgi-bin/message/send":
			if r.URL.Query().Get("access_token") != fmt.Sprintf("tok-%d", f.tokens) {
				_, _ = io.WriteString(w, `{"errcode":40014,"errmsg":"invalid access_token"}`)
				return
			}
			if f.expireNow {
				f.expireNow = false
				_, _ = io.WriteString(w, `{"errcode":42001,"errmsg":"access_token expired"}`)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.sent = append(f.sent, body)
			_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok","invaliduser":""}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) sentMsgs() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.sent...)
}

// ── harness ─────────────────────────────────────────────────────────────

type env struct {
	api   *fakeAPI
	bot   *Bot
	hook  *httptest.Server
	agent *gatewaytest.Agent
}

func newEnv(t *testing.T, allowed ...string) *env {
	t.Helper()
	e := &env{api: startAPI(t), agent: &gatewaytest.Agent{Reply: "收到 / got it"}}
	b, err := NewBot(Config{
		CorpID: sampleCorpID, CorpSecret: "corp-secret", AgentID: 1000002,
		Token: sampleToken, EncodingAESKey: sampleAESKey, Listen: "127.0.0.1:0",
		AllowedUsers: allowed, APIBase: e.api.srv.URL,
	}, gatewaytest.Dispatcher(t, e.agent))
	if err != nil {
		t.Fatal(err)
	}
	if testing.Verbose() {
		b.Logger = log.New(os.Stderr, "[wecom-test] ", log.Lmicroseconds)
	}
	e.bot = b
	e.hook = httptest.NewServer(b.Handler())
	t.Cleanup(e.hook.Close)
	return e
}

func (e *env) post(t *testing.T, inner string, tamper func(q url.Values)) int {
	t.Helper()
	enc, err := e.bot.crypt.encrypt([]byte(inner))
	if err != nil {
		t.Fatal(err)
	}
	ts, nonce := fmt.Sprint(time.Now().Unix()), "n0nce"
	q := url.Values{"msg_signature": {e.bot.crypt.signature(ts, nonce, enc)}, "timestamp": {ts}, "nonce": {nonce}}
	if tamper != nil {
		tamper(q)
	}
	body := "<xml><ToUserName><![CDATA[" + sampleCorpID + "]]></ToUserName><AgentID><![CDATA[1000002]]></AgentID><Encrypt><![CDATA[" + enc + "]]></Encrypt></xml>"
	resp, err := http.Post(e.hook.URL+"/hooks"+CallbackPath+"?"+q.Encode(), "text/xml", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func textXML(from, content, msgID string, agent int) string {
	return fmt.Sprintf("<xml><ToUserName><![CDATA[%s]]></ToUserName><FromUserName><![CDATA[%s]]></FromUserName><CreateTime>1700000000</CreateTime><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[%s]]></Content><MsgId>%s</MsgId><AgentID>%d</AgentID></xml>",
		sampleCorpID, from, content, msgID, agent)
}

// ── tests ───────────────────────────────────────────────────────────────

func TestWeComURLCheckThroughHandler(t *testing.T) {
	e := newEnv(t)
	q := url.Values{
		"msg_signature": {"5c45ff5e21c57e6ad56bac8758b79b1d9ac89fd3"},
		"timestamp":     {"1409659589"}, "nonce": {"263014780"},
		"echostr": {"P9nAzCzyDtyTWESHep1vC5X9xho/qYX3Zpb4yKa9SKld1DsH3Iyt3tP3zNdtp+4RPcs8TgAE7OaBO+FZXvnaqQ=="},
	}
	resp, err := http.Get(e.hook.URL + CallbackPath + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "1616140317555161061" {
		t.Errorf("URL check = %d %q", resp.StatusCode, body)
	}
	q.Set("msg_signature", strings.Repeat("0", 40))
	resp, _ = http.Get(e.hook.URL + CallbackPath + "?" + q.Encode())
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("bad signature URL check = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestWeComTextMessageGetsReplyViaMessageSend(t *testing.T) {
	e := newEnv(t)
	if code := e.post(t, textXML("ZhangSan", "部署一下", "1001", 1000002), nil); code != 200 {
		t.Fatalf("callback = %d", code)
	}
	if got := e.agent.WaitInputs(t, 1); got[0] != "部署一下" {
		t.Errorf("agent input = %q", got)
	}
	gatewaytest.Eventually(t, "message/send", func() bool { return len(e.api.sentMsgs()) == 1 })
	s := e.api.sentMsgs()[0]
	text, _ := s["text"].(map[string]any)
	if s["touser"] != "ZhangSan" || s["msgtype"] != "text" || s["agentid"] != float64(1000002) || text["content"] != "收到 / got it" {
		t.Errorf("sent = %v", s)
	}

	// WeCom retries the same MsgId: handled once. The token is reused.
	e.post(t, textXML("ZhangSan", "部署一下", "1001", 1000002), nil)
	time.Sleep(100 * time.Millisecond)
	if n := len(e.agent.Inputs()); n != 1 {
		t.Errorf("duplicate MsgId handled %d times", n)
	}
	e.api.mu.Lock()
	tokens := e.api.tokens
	e.api.mu.Unlock()
	if tokens != 1 {
		t.Errorf("gettoken called %d times, want 1 (cached)", tokens)
	}
}

func TestWeComBadSignatureAndTamperingAreRejected(t *testing.T) {
	e := newEnv(t)
	if code := e.post(t, textXML("ZhangSan", "hi", "1", 1000002), func(q url.Values) { q.Set("msg_signature", strings.Repeat("a", 40)) }); code != http.StatusForbidden {
		t.Errorf("bad signature = %d", code)
	}
	if code := e.post(t, textXML("ZhangSan", "hi", "2", 1000002), func(q url.Values) { q.Set("timestamp", "1") }); code != http.StatusForbidden {
		t.Errorf("changed timestamp = %d", code)
	}
	if code := e.post(t, textXML("ZhangSan", "hi", "3", 1000002), func(q url.Values) { q.Del("msg_signature") }); code != http.StatusForbidden {
		t.Errorf("missing signature = %d", code)
	}

	// Validly signed but encrypted for another corp: rejected.
	other, _ := newCryptor(sampleToken, sampleAESKey, "wwOTHERCORP")
	enc, _ := other.encrypt([]byte(textXML("ZhangSan", "hi", "4", 1000002)))
	ts, nonce := "1700000000", "x"
	q := url.Values{"msg_signature": {e.bot.crypt.signature(ts, nonce, enc)}, "timestamp": {ts}, "nonce": {nonce}}
	resp, err := http.Post(e.hook.URL+CallbackPath+"?"+q.Encode(), "text/xml",
		strings.NewReader("<xml><Encrypt><![CDATA["+enc+"]]></Encrypt></xml>"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign receive id = %d", resp.StatusCode)
	}

	time.Sleep(100 * time.Millisecond)
	if n := len(e.agent.Inputs()); n != 0 {
		t.Errorf("rejected callbacks reached the agent %d times", n)
	}
}

func TestWeComIgnoresOtherAgentsUnlistedUsersAndNonText(t *testing.T) {
	e := newEnv(t, "lisi")
	e.post(t, textXML("lisi", "for another app", "10", 999), nil)
	e.post(t, textXML("wangwu", "not on the list", "11", 1000002), nil)
	e.post(t, strings.Replace(textXML("lisi", "x", "12", 1000002), "[text]", "[image]", 1), nil)
	e.post(t, textXML("LiSi", "listed", "13", 1000002), nil)
	if got := e.agent.WaitInputs(t, 1); got[0] != "listed" {
		t.Errorf("agent input = %q", got)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(e.agent.Inputs()); n != 1 {
		t.Errorf("agent inputs = %d", n)
	}
}

func TestWeComRefreshesExpiredTokenAndSplitsLongText(t *testing.T) {
	e := newEnv(t)
	e.api.mu.Lock()
	e.api.expireNow = true
	e.api.mu.Unlock()
	long := strings.Repeat("汉", 1500) // 4500 bytes -> 3 parts
	if err := e.bot.Notify(context.Background(), "ZhangSan", long); err != nil {
		t.Fatal(err)
	}
	sent := e.api.sentMsgs()
	if len(sent) != 3 {
		t.Fatalf("sent %d messages, want 3", len(sent))
	}
	for _, s := range sent {
		if c := s["text"].(map[string]any)["content"].(string); len(c) > maxTextBytes {
			t.Errorf("part is %d bytes", len(c))
		}
	}
	e.api.mu.Lock()
	defer e.api.mu.Unlock()
	if e.api.tokens != 2 {
		t.Errorf("gettoken calls = %d, want 2 (refresh after 42001)", e.api.tokens)
	}
}

func TestWeComErrorsDoNotLeakSecret(t *testing.T) {
	e := newEnv(t)
	e.bot.cfg.CorpSecret = "wrong-secret"
	err := e.bot.Notify(context.Background(), "ZhangSan", "x")
	if err == nil || strings.Contains(err.Error(), "wrong-secret") {
		t.Errorf("err = %v", err)
	}
	e.api.srv.Close()
	err = e.bot.Notify(context.Background(), "ZhangSan", "x")
	if err == nil || strings.Contains(err.Error(), "wrong-secret") {
		t.Errorf("err = %v", err)
	}
}

func TestWeComRunServesOnListener(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	var served bool
	e.bot.cfg.Listener = listenerFunc(func(ctx context.Context, h http.Handler) error {
		mu.Lock()
		served = h != nil
		mu.Unlock()
		<-ctx.Done()
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.bot.Run(ctx) }()
	gatewaytest.Eventually(t, "healthy", e.bot.Healthy)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if !served {
		t.Error("Run did not hand its handler to the listener")
	}
}

type listenerFunc func(context.Context, http.Handler) error

func (f listenerFunc) Serve(ctx context.Context, h http.Handler) error { return f(ctx, h) }

func TestWeComConfigRules(t *testing.T) {
	base := Config{CorpID: "ww1", CorpSecret: "s", AgentID: 1, Token: "t", EncodingAESKey: sampleAESKey, Listen: "127.0.0.1:0"}
	if _, err := NewBot(base, nil); err != nil {
		t.Fatalf("good: %v", err)
	}
	for name, mod := range map[string]func(*Config){
		"short key": func(c *Config) { c.EncodingAESKey = "abc" },
		"no token":  func(c *Config) { c.Token = "" },
		"no agent":  func(c *Config) { c.AgentID = 0 },
		"no secret": func(c *Config) { c.CorpSecret = "" },
	} {
		c := base
		mod(&c)
		if _, err := NewBot(c, nil); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
