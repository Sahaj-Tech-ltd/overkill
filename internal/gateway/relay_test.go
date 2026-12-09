package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
)

func TestRelayAgentRejectsNonLoopback(t *testing.T) {
	if _, err := NewRelayAgent("http://example.com:9", "t"); err == nil {
		t.Fatal("remote relay must be refused")
	}
	if _, err := NewRelayAgent("http://127.0.0.1:9", ""); err == nil {
		t.Fatal("missing token must be refused")
	}
}

func TestRelayAgentStreamsTurnAndCommands(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad token"})
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen = append(seen, r.URL.Path+":"+body["session"])
		switch r.URL.Path {
		case "/turn":
			if body["text"] == "fail" {
				fmt.Fprintln(w, `{"type":"error","content":"limit reached"}`)
				return
			}
			fmt.Fprintln(w, `{"type":"token","content":"Hel"}`)
			fmt.Fprintln(w, `{"type":"tool","name":"Read"}`)
			fmt.Fprintln(w, `{"type":"token","content":"lo"}`)
			fmt.Fprintln(w, `{"type":"done"}`)
		case "/command":
			_ = json.NewEncoder(w).Encode(map[string]string{"text": "did " + body["command"]})
		case "/steer":
			_ = json.NewEncoder(w).Encode(map[string]string{"text": "steered"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]string{})
		}
	}))
	defer srv.Close()
	relay, err := NewRelayAgent(strings.Replace(srv.URL, "localhost", "127.0.0.1", 1), "secret")
	if err != nil {
		t.Fatal(err)
	}
	ag, _ := relay.AgentForSession(context.Background(), "tg-42")
	stream, err := ag.Stream(context.Background(), "hi")
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var tools []string
	var done bool
	for ev := range stream {
		switch ev.Type {
		case agent.EventToken:
			text.WriteString(ev.Content)
		case agent.EventToolStart:
			tools = append(tools, ev.ToolCall.Name)
		case agent.EventDone:
			done = true
		}
	}
	if text.String() != "Hello" || len(tools) != 1 || tools[0] != "Read" || !done {
		t.Fatalf("text=%q tools=%v done=%v", text.String(), tools, done)
	}
	stream, _ = ag.Stream(context.Background(), "fail")
	var gotErr error
	for ev := range stream {
		if ev.Type == agent.EventError {
			gotErr = ev.Error
		}
	}
	if gotErr == nil || gotErr.Error() != "limit reached" {
		t.Fatalf("want relay error, got %v", gotErr)
	}
	if out, err := ag.Undo(); err != nil || out != "did undo" {
		t.Fatalf("undo: %q %v", out, err)
	}
	if out := ag.Steer("left"); out != "steered" {
		t.Fatalf("steer: %q", out)
	}
	ag.Interrupt()
	if seen[0] != "/turn:tg-42" || seen[len(seen)-1] != "/interrupt:tg-42" {
		t.Fatalf("unexpected calls %v", seen)
	}

	bad, _ := NewRelayAgent(strings.Replace(srv.URL, "localhost", "127.0.0.1", 1), "wrong")
	badAgent, _ := bad.AgentForSession(context.Background(), "x")
	if _, err := badAgent.Stream(context.Background(), "hi"); err == nil || err.Error() != "bad token" {
		t.Fatalf("want bad token error, got %v", err)
	}
}
