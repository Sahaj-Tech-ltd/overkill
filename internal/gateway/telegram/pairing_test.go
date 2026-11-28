package telegram

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway/gatewaytest"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

// The pairing request for a Telegram sender is keyed by the numeric user id,
// not the username or first name, which anyone can choose.
func TestHandle_PairingUsesNumericUserID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"chat":{"id":42,"type":"private"}}}`))
	}))
	defer srv.Close()
	c := New("TEST")
	c.BaseURL = srv.URL

	store := security.NewPairingStore(t.TempDir())
	d := gatewaytest.NewDispatcher(&gatewaytest.Agent{})
	d.Pairing = gateway.NewStorePairingGate(store, true, nil)
	b := NewBot(c, d, nil)
	b.handle(context.Background(), Update{UpdateID: 1, Message: &Message{
		MessageID: 7, Text: "hello",
		From: &User{ID: 987654321, FirstName: "Harsh"},
		Chat: Chat{ID: 42, Type: "private"},
	}})

	deadline := time.Now().Add(3 * time.Second)
	for {
		pending, err := store.ListPending()
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) == 1 {
			if pending[0].ID != "987654321" {
				t.Fatalf("pending sender id = %q, want the numeric Telegram user id", pending[0].ID)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no pairing request issued; pending = %+v", pending)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
