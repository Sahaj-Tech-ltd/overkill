package gateway

import (
	"context"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

// PairingGate checks whether a sender is approved to interact with the
// agent. Implementations wrap a pairing store (e.g. security.PairingStore)
// and return true when the sender is on the allow-from list or pairing
// is disabled for the channel. False means the sender should receive a
// challenge code and their message should be discarded.
type PairingGate interface {
	IsApproved(channel, senderID string) bool
	IssueChallenge(channel, senderID string) (string, error)
}

// PairingBlockList is optionally implemented by a PairingGate. Senders the
// owner denied are dropped without a reply or a new code.
type PairingBlockList interface {
	IsBlocked(channel, senderID string) bool
}

// PairingMode values for StorePairingGate.Channels.
const (
	PairingModeRequired = "pairing" // unknown senders get a code first
	PairingModeOpen     = "open"    // every sender the adapter admits is answered
)

// StorePairingGate adapts security.PairingStore (the store `overkill pairing
// list/approve/deny` and the desktop Gateways panel manage) to PairingGate.
//
// Pairing applies per channel: Channels maps a channel name ("telegram",
// or "bridge" for every "bridge:<name>" sidecar channel) to "pairing" or
// "open". Channels without an entry use the default: required for every
// DM-capable chat gateway, open for the token-authenticated HTTP bridge
// (its sidecars do their own sender checks, and "from" is a display name).
// Enabled=false turns pairing off everywhere.
type StorePairingGate struct {
	Store     *security.PairingStore
	Enabled   bool
	Channels  map[string]string
	AccountID string
}

// NewStorePairingGate returns a gate over store with the given policy.
func NewStorePairingGate(store *security.PairingStore, enabled bool, channels map[string]string) *StorePairingGate {
	return &StorePairingGate{Store: store, Enabled: enabled, Channels: channels}
}

// Required reports whether unknown senders on channel must pair first.
func (g *StorePairingGate) Required(channel string) bool {
	if g == nil || g.Store == nil || !g.Enabled {
		return false
	}
	base := channel
	if i := strings.IndexByte(base, ':'); i >= 0 {
		base = base[:i]
	}
	for _, key := range []string{channel, base} {
		if mode, ok := g.Channels[key]; ok {
			return !strings.EqualFold(strings.TrimSpace(mode), PairingModeOpen)
		}
	}
	return DefaultPairingRequired(base)
}

// DefaultPairingRequired is the built-in default per channel: every chat
// gateway that can receive direct messages pairs; the HTTP bridge, whose
// callers already hold its bearer token, and internal cron delivery do not.
func DefaultPairingRequired(channel string) bool {
	switch channel {
	case "bridge", "cron", "":
		return false
	}
	return true
}

// IsApproved implements PairingGate.
func (g *StorePairingGate) IsApproved(channel, senderID string) bool {
	if !g.Required(channel) {
		return true
	}
	return g.Store.IsKnown(channel, senderID, g.AccountID)
}

// IssueChallenge implements PairingGate.
func (g *StorePairingGate) IssueChallenge(channel, senderID string) (string, error) {
	req, err := g.Store.IssueChallenge(channel, senderID, g.AccountID)
	if err != nil {
		return "", err
	}
	return req.Code, nil
}

// IsBlocked implements PairingBlockList. A denial applies even on channels
// where pairing is open: the owner explicitly refused that sender.
func (g *StorePairingGate) IsBlocked(channel, senderID string) bool {
	if g == nil || g.Store == nil {
		return false
	}
	return g.Store.IsBlocked(channel, senderID, g.AccountID)
}

// InputHistoryStore persists incoming messages for context-aware
// reply history. Implementations wrap a Postgres-backed ring buffer
// (see InputHistory in input_history.go).
type InputHistoryStore interface {
	Append(ctx context.Context, chatKey, text string) error
}

// PermissionLogger is implemented by agents with a permission ledger
// attached (agent.Agent); /permissions lists its recent decisions.
type PermissionLogger interface {
	PermissionLog() []security.LedgerEntry
}

// permissionsShown caps how many decisions /permissions prints in a chat.
const permissionsShown = 15

func renderPermissions(ag AgentSender) string {
	pl, ok := ag.(PermissionLogger)
	if !ok {
		return "this gateway's agent keeps no permission ledger."
	}
	log := pl.PermissionLog()
	if len(log) == 0 {
		return "no permission decisions recorded yet."
	}
	var b strings.Builder
	b.WriteString("recent permission decisions (newest first):\n")
	for i, n := len(log)-1, 0; i >= 0 && n < permissionsShown; i, n = i-1, n+1 {
		e := log[i]
		kind := e.Kind
		if kind == "" {
			kind = "approval"
		}
		fmt.Fprintf(&b, "  %s  %s  %s (%s)", e.Time.Local().Format("Jan 2 15:04"), e.Decision, e.Tool, kind)
		if e.Reason != "" {
			fmt.Fprintf(&b, " — %s", e.Reason)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
