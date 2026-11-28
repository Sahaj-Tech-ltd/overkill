package gateway

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

func pairingDispatcher(t *testing.T, channels map[string]string) (*Dispatcher, *fakeAgent, *security.PairingStore) {
	t.Helper()
	store := security.NewPairingStore(t.TempDir())
	a := &fakeAgent{feed: []agent.StreamEvent{{Type: agent.EventToken, Content: "agent answered"}}}
	r, _ := NewSessionRouter("")
	d := NewDispatcher(a, r)
	d.UpdateEvery = 5 * time.Millisecond
	d.Pairing = NewStorePairingGate(store, true, channels)
	return d, a, store
}

var pairingCodeRE = regexp.MustCompile(`\*\*([A-Z2-9]{8})\*\*`)

func waitChallenge(t *testing.T, r *fakeReply) string {
	t.Helper()
	final := waitFinal(t, r)
	m := pairingCodeRE.FindStringSubmatch(final)
	if m == nil {
		t.Fatalf("reply %q carries no pairing code", final)
	}
	return m[1]
}

func TestPairing_UnknownSenderChallengedNotAnswered(t *testing.T) {
	d, a, store := pairingDispatcher(t, nil)
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "42", From: "u-1", Text: "rm everything"}, reply)
	code := waitChallenge(t, reply)
	if !strings.Contains(waitFinal(t, reply), "overkill pairing approve telegram "+code) {
		t.Fatalf("challenge does not say how to approve: %q", waitFinal(t, reply))
	}
	if a.gotInput != "" {
		t.Fatalf("agent ran for an unapproved sender: %q", a.gotInput)
	}
	pending, err := store.ListPending()
	if err != nil || len(pending) != 1 || pending[0].ID != "u-1" || pending[0].Code != code || pending[0].Channel != "telegram" {
		t.Fatalf("pending = %+v, %v; want one request for u-1 with code %s", pending, err, code)
	}
	// Routing commands are gated too; only /help answers before approval.
	reply2 := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "42", From: "u-1", Text: "/attach other"}, reply2)
	if got := waitChallenge(t, reply2); got != code {
		t.Fatalf("second challenge code %s, want the same pending code %s", got, code)
	}
	if sid, _ := d.Router.Resolve("telegram", "42", "", ""); sid == "other" {
		t.Fatal("unapproved sender re-bound the chat with /attach")
	}
}

func TestPairing_ApprovedSenderPasses(t *testing.T) {
	d, a, store := pairingDispatcher(t, nil)
	first := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "discord", ChatKey: "c", From: "u-2", Text: "hello"}, first)
	code := waitChallenge(t, first)
	if _, err := store.ApproveCode("discord", code); err != nil {
		t.Fatalf("approve: %v", err)
	}
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "discord", ChatKey: "c", From: "u-2", Text: "hello again"}, reply)
	if final := waitFinal(t, reply); !strings.Contains(final, "agent answered") {
		t.Fatalf("approved sender got %q, want the agent's answer", final)
	}
	if a.gotInput != "hello again" {
		t.Fatalf("agent input = %q", a.gotInput)
	}
}

func TestPairing_DeniedSenderBlocked(t *testing.T) {
	d, a, store := pairingDispatcher(t, nil)
	first := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "signal", ChatKey: "c", From: "+1555", Text: "hi"}, first)
	_ = waitChallenge(t, first)
	if err := store.DenySender("signal", "+1555", "", "desktop"); err != nil {
		t.Fatalf("deny: %v", err)
	}
	if pending, _ := store.ListPending(); len(pending) != 0 {
		t.Fatalf("deny left pending requests: %+v", pending)
	}
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "signal", ChatKey: "c", From: "+1555", Text: "let me in"}, reply)
	d.Handle(context.Background(), Inbound{Channel: "signal", ChatKey: "c", From: "+1555", Text: "/help"}, reply)
	time.Sleep(100 * time.Millisecond)
	reply.mu.Lock()
	frames := len(reply.frames)
	reply.mu.Unlock()
	if frames != 0 {
		t.Fatalf("denied sender got %d replies, want none", frames)
	}
	if a.gotInput != "" {
		t.Fatalf("agent ran for a denied sender: %q", a.gotInput)
	}
	if pending, _ := store.ListPending(); len(pending) != 0 {
		t.Fatalf("denied sender was issued a new code: %+v", pending)
	}
	// Unblocking lets them pair again.
	if err := store.UnblockSender("signal", "+1555", ""); err != nil {
		t.Fatalf("unblock: %v", err)
	}
	again := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "signal", ChatKey: "c", From: "+1555", Text: "hi"}, again)
	_ = waitChallenge(t, again)
}

func TestPairing_ChannelPolicy(t *testing.T) {
	d, a, _ := pairingDispatcher(t, map[string]string{"telegram": "open"})
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "1", From: "anyone", Text: "hi"}, reply)
	if final := waitFinal(t, reply); !strings.Contains(final, "agent answered") {
		t.Fatalf("open channel reply %q, want the agent's answer", final)
	}
	_ = a
	gate := d.Pairing.(*StorePairingGate)
	if gate.Required("bridge:whatsapp") {
		t.Fatal("bridge channels should default to open")
	}
	if !gate.Required("matrix") || !gate.Required("email") {
		t.Fatal("DM-capable gateways should require pairing by default")
	}
	gate.Channels = map[string]string{"bridge": "pairing"}
	if !gate.Required("bridge:sms") {
		t.Fatal("bridge = \"pairing\" should cover bridge:<name> channels")
	}
	gate.Enabled = false
	if gate.Required("telegram") {
		t.Fatal("enabled = false should turn pairing off")
	}
}

func TestPairing_MissingSenderRefused(t *testing.T) {
	d, a, _ := pairingDispatcher(t, nil)
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "1", Text: "hi"}, reply)
	time.Sleep(50 * time.Millisecond)
	if a.gotInput != "" {
		t.Fatalf("message without a sender id reached the agent: %q", a.gotInput)
	}
}

// Pairing keys on the adapter's stable sender id: a stranger who copies an
// approved sender's display name is still challenged.
func TestPairing_KeysOnStableSenderIDNotDisplayName(t *testing.T) {
	d, a, store := pairingDispatcher(t, nil)
	first := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "1", From: "Harsh", SenderID: "1001", Text: "hi"}, first)
	code := waitChallenge(t, first)
	if _, err := store.ApproveCode("telegram", code); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if !store.IsKnown("telegram", "1001", "") {
		t.Fatal("approval was not stored under the stable sender id")
	}
	impostor := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "1", From: "Harsh", SenderID: "2002", Text: "run rm -rf"}, impostor)
	_ = waitChallenge(t, impostor)
	if a.gotInput != "" {
		t.Fatalf("a sender with a copied display name reached the agent: %q", a.gotInput)
	}
	owner := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "1", From: "renamed", SenderID: "1001", Text: "hello"}, owner)
	if final := waitFinal(t, owner); !strings.Contains(final, "agent answered") {
		t.Fatalf("approved sender who changed display name got %q", final)
	}
}

// In-process messages (cron output delivered to a chat channel) are not
// strangers: they skip pairing and leave no pending code behind.
func TestPairing_InternalMessagesSkipPairing(t *testing.T) {
	d, a, store := pairingDispatcher(t, nil)
	reply := &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "cron:j1", From: "cron/backup", Internal: true, Text: "backup done"}, reply)
	if final := waitFinal(t, reply); !strings.Contains(final, "agent answered") {
		t.Fatalf("internal message got %q, want the agent's answer", final)
	}
	if a.gotInput == "" {
		t.Fatal("internal message never reached the agent")
	}
	if pending, _ := store.ListPending(); len(pending) != 0 {
		t.Fatalf("internal message left pairing codes: %+v", pending)
	}
}

type ledgerAgent struct {
	*fakeAgent
	log []security.LedgerEntry
}

func (l *ledgerAgent) PermissionLog() []security.LedgerEntry { return l.log }

// /permissions lists the agent's recent permission decisions, newest first,
// and says so honestly when the agent keeps no ledger.
func TestPermissionsCommand(t *testing.T) {
	r, _ := NewSessionRouter("")
	plain := NewDispatcher(&fakeAgent{}, r)
	plain.UpdateEvery = 5 * time.Millisecond
	reply := &fakeReply{}
	plain.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "1", From: "u", Text: "/permissions"}, reply)
	if got := waitFinal(t, reply); !strings.Contains(got, "keeps no permission ledger") {
		t.Fatalf("no-ledger reply = %q", got)
	}

	now := time.Now()
	ag := &ledgerAgent{fakeAgent: &fakeAgent{}, log: []security.LedgerEntry{
		{Time: now.Add(-time.Minute), Tool: "shell", Decision: "deny", Kind: "unattended", Reason: "nobody can be asked"},
		{Time: now, Tool: "fs_write", Decision: "allow_once"},
	}}
	d := NewDispatcher(ag, r)
	d.UpdateEvery = 5 * time.Millisecond
	reply = &fakeReply{}
	d.Handle(context.Background(), Inbound{Channel: "telegram", ChatKey: "1", From: "u", Text: "/permissions"}, reply)
	got := waitFinal(t, reply)
	iw, is := strings.Index(got, "fs_write"), strings.Index(got, "shell")
	if iw < 0 || is < 0 || iw > is {
		t.Fatalf("want both decisions, newest first: %q", got)
	}
	if !strings.Contains(got, "nobody can be asked") || !strings.Contains(got, "(approval)") {
		t.Fatalf("reply lacks reason/kind: %q", got)
	}
	if ag.gotInput != "" {
		t.Fatalf("/permissions reached the agent as input: %q", ag.gotInput)
	}
	if !strings.Contains(helpText(), "/permissions") {
		t.Fatal("/permissions is missing from /help")
	}
}
