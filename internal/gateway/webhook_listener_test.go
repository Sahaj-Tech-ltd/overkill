package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func waitAddr(t *testing.T, l *WebhookListener) string {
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

func TestWebhookListenerRoutesAndLimits(t *testing.T) {
	l := NewWebhookListener("127.0.0.1:0")
	l.MaxBody = 64
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 2)
	go func() {
		served <- l.Serve(ctx, "/a", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, ok := ReadWebhookBody(w, r)
			if !ok {
				return
			}
			_, _ = w.Write([]byte("a:" + string(body)))
		}))
	}()
	go func() {
		served <- l.Serve(ctx, "/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("secret internal detail")
		}))
	}()
	addr := waitAddr(t, l)
	// Wait for both routes.
	for i := 0; i < 200 && len(l.Paths()) < 2; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	base := "http://" + addr

	resp, err := http.Post(base+"/a/", "text/plain", strings.NewReader("hi"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "a:hi" {
		t.Fatalf("route: %d %q", resp.StatusCode, b)
	}
	resp, _ = http.Post(base+"/a", "text/plain", strings.NewReader(strings.Repeat("x", 200)))
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: %d", resp.StatusCode)
	}
	resp, _ = http.Get(base + "/a")
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	resp, _ = http.Post(base+"/missing", "text/plain", strings.NewReader("x"))
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("unknown path: %d", resp.StatusCode)
	}
	resp, _ = http.Post(base+"/boom", "text/plain", strings.NewReader("x"))
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 500 || strings.Contains(string(b), "secret") {
		t.Fatalf("panic leaked: %d %q", resp.StatusCode, b)
	}
	if err := l.Register("/a", http.NotFoundHandler()); err == nil {
		t.Fatal("duplicate path accepted")
	}
	if err := l.Register("no-slash", http.NotFoundHandler()); err == nil {
		t.Fatal("relative path accepted")
	}

	cancel()
	for i := 0; i < 2; i++ {
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Fatal("Serve did not return")
		}
	}
	if l.ListenAddr() != "" {
		t.Fatal("listener still bound after the last Serve returned")
	}
	if _, err := http.Post(base+"/a", "text/plain", strings.NewReader("x")); err == nil {
		t.Fatal("server still answering")
	}
}

func TestSharedWebhookListenerIsShared(t *testing.T) {
	if SharedWebhookListener("127.0.0.1:18999") != SharedWebhookListener(" 127.0.0.1:18999 ") {
		t.Fatal("same address should share one listener")
	}
	if SharedWebhookListener("").Addr != DefaultWebhookListen {
		t.Fatal("empty address should use the default")
	}
}

func TestDedupeSet(t *testing.T) {
	var d DedupeSet
	if d.Seen("a") || !d.Seen("a") || d.Seen("") || d.Seen("") {
		t.Fatal("dedupe semantics")
	}
	if m := SplitAllowList(" a, b;c\n"); len(m) != 3 || !m["c"] {
		t.Fatalf("SplitAllowList: %v", m)
	}
}
