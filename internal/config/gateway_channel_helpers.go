package config

import (
	"fmt"
	"net"
	"strings"
)

// Helpers shared by the [gateways.irc], [gateways.imessage],
// [gateways.wecom], [gateways.qq] and [gateways.twilio] sections (one
// file each, *_gateway.go). Each section follows the email gateway's
// shape: Resolved fills defaults (a form that writes "" or 0 gets the
// default) and applies the env fallback for its secret; Check returns the
// first reason the section cannot start and never dials anything. Lists
// are comma-separated strings.

// splitCommaList splits a comma/semicolon/whitespace separated list, trimming
// entries and dropping empty ones. Case is preserved.
func splitCommaList(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func checkGatewayListen(key, addr string) error {
	if _, port, err := net.SplitHostPort(addr); err != nil || port == "" {
		return fmt.Errorf("%s must be host:port (for example 127.0.0.1:8792), got %q", key, addr)
	}
	return nil
}
