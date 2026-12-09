package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestMCPBridgeRelaysRequestsAndSkipsNotifications(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		mu.Lock()
		seen = append(seen, msg.Method)
		mu.Unlock()
		if len(msg.ID) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"result":{"method":"` + msg.Method + `"}}`))
	}))
	defer srv.Close()

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","method":"notifications/initialized"}
not json
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
`)
	var out bytes.Buffer
	if err := runMCPBridge(context.Background(), srv.URL+"/mcp", "tok", in, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 output lines (2 results + parse error), got %d: %q", len(lines), out.String())
	}
	got := out.String()
	for _, want := range []string{`"method":"initialize"`, `"method":"tools/list"`, `"code":-32700`} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %s: %s", want, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Errorf("server should see 3 posts (incl. the notification), saw %v", seen)
	}
}

func TestMCPBridgeReportsRefusalsAndRejectsRemoteURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()
	var out bytes.Buffer
	if err := runMCPBridge(context.Background(), srv.URL, "bad", strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"id":7`) || !strings.Contains(out.String(), "refused") {
		t.Errorf("want an error response for id 7, got %s", out.String())
	}
	for _, u := range []string{"https://example.com/mcp", "http://10.0.0.5:9/mcp", "file:///x"} {
		if err := runMCPBridge(context.Background(), u, "t", strings.NewReader(""), io.Discard); err == nil {
			t.Errorf("%s should be refused", u)
		}
	}
	if err := runMCPBridge(context.Background(), "", "", strings.NewReader(""), io.Discard); err == nil {
		t.Error("missing env should fail")
	}
}
