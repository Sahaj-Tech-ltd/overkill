package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// sopWebhookSettings resolves the daemon's SOP webhook configuration from
// the environment. The webhook is opt-in: without a token it stays off,
// because an unauthenticated trigger endpoint lets any local process run
// stored procedures. Listen defaults to loopback.
func sopWebhookSettings(getenv func(string) string) (listen, token string, err error) {
	token = strings.TrimSpace(getenv("OVERKILL_SOP_WEBHOOK_TOKEN"))
	listen = strings.TrimSpace(getenv("OVERKILL_SOP_WEBHOOK_LISTEN"))
	if token == "" {
		if listen != "" {
			return "", "", errors.New("OVERKILL_SOP_WEBHOOK_LISTEN is set but OVERKILL_SOP_WEBHOOK_TOKEN is empty; a bearer token is required")
		}
		return "", "", nil
	}
	if len(token) < 16 {
		return "", "", errors.New("OVERKILL_SOP_WEBHOOK_TOKEN must be at least 16 characters")
	}
	if listen == "" {
		listen = config.DefaultSOPWebhookAddr
	}
	if _, _, splitErr := net.SplitHostPort(listen); splitErr != nil {
		return "", "", fmt.Errorf("OVERKILL_SOP_WEBHOOK_LISTEN %q: %w", listen, splitErr)
	}
	return listen, token, nil
}

// isLoopbackListen reports whether a host:port binds only to loopback.
func isLoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// startSOPWebhook starts the SOP webhook server (POST /sop/{id}) when
// configured. Returns true when the server was started.
func startSOPWebhook(ctx context.Context, wg *sync.WaitGroup, engine *automation.SOPEngine, getenv func(string) string) bool {
	if engine == nil {
		return false
	}
	listen, token, err := sopWebhookSettings(getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon: sop webhook disabled: %v\n", err)
		return false
	}
	if token == "" {
		return false
	}
	webhook := automation.NewSOPWebhookServer(engine)
	webhook.Listen = listen
	webhook.Token = token
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := webhook.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintf(os.Stderr, "daemon: sop webhook: %v\n", err)
		}
	}()
	if !isLoopbackListen(listen) {
		fmt.Fprintf(os.Stderr, "%sdaemon: SOP webhook listening on non-loopback %s — put it behind TLS/a reverse proxy%s\n", colorYellow, listen, colorReset)
	}
	fmt.Printf("%s✓ SOP webhook armed at http://%s/sop/{id} (bearer token required)%s\n", colorGreen, listen, colorReset)
	return true
}
