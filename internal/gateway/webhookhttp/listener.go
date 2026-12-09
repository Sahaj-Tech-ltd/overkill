// Package webhookhttp is the small HTTP seam the webhook-driven gateways
// (WeCom, Twilio) serve their callbacks through.
//
// A gateway hands its http.Handler to a Listener and the Listener serves
// it until the context ends. Standalone is the default: one http.Server
// per gateway on the gateway's own listen address. A shared inbound
// listener (one address for every webhook gateway) can replace it by
// implementing Listener and mounting each handler on its paths; the
// gateways do not care which one they get.
package webhookhttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// Listener serves h until ctx is cancelled. Serve returns nil after a
// clean shutdown and an error when the listener cannot start or fails.
type Listener interface {
	Serve(ctx context.Context, h http.Handler) error
}

// Standalone serves on its own address (for example "127.0.0.1:8792").
// Put a TLS-terminating reverse proxy or tunnel in front of it: the
// providers only call https URLs.
type Standalone struct {
	Addr string
	// OnListen, when set, is called with the bound address (tests use
	// ":0" and read the port from here).
	OnListen func(net.Addr)
}

// Serve implements Listener.
func (s Standalone) Serve(ctx context.Context, h http.Handler) error {
	if s.Addr == "" {
		return errors.New("webhookhttp: listen address is empty")
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.Addr)
	if err != nil {
		return fmt.Errorf("webhookhttp: listen %s: %w", s.Addr, err)
	}
	if s.OnListen != nil {
		s.OnListen(ln.Addr())
	}
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		<-errc
		return nil
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("webhookhttp: serve %s: %w", s.Addr, err)
	}
}
