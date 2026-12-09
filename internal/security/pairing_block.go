package security

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DenySender rejects a sender on a channel: any pending code for them is
// dropped, any approval is revoked, and they are added to the channel's
// blocked list so gateways ignore them (no further pairing codes) until
// UnblockSender is called. by records who denied ("cli" | "web" | "desktop").
func (ps *PairingStore) DenySender(channel, senderID, accountID, by string) error {
	senderID = strings.TrimSpace(senderID)
	if senderID == "" || senderID == "*" {
		return errors.New("pairing: sender id required")
	}
	if by == "" {
		by = "cli"
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()

	requests, err := ps.readPendingLocked(channel)
	if err != nil {
		return err
	}
	kept := make([]PairingRequest, 0, len(requests))
	for _, r := range requests {
		if r.ID == senderID && sameAccount(r.AccountID, accountID) {
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) != len(requests) {
		if err := ps.writePendingLocked(channel, kept); err != nil {
			return err
		}
	}

	allowList, err := ps.readAllowLocked(channel, accountID)
	if err != nil {
		return err
	}
	filtered := make([]KnownSender, 0, len(allowList))
	for _, s := range allowList {
		if s.ID != senderID {
			filtered = append(filtered, s)
		}
	}
	if len(filtered) != len(allowList) {
		if err := ps.writeAllowLocked(channel, accountID, filtered); err != nil {
			return err
		}
	}

	path := ps.blockedFileName(channel, accountID)
	blocked, err := readSenderFile(path, "blocked")
	if err != nil {
		return err
	}
	for _, s := range blocked {
		if s.ID == senderID {
			return nil
		}
	}
	blocked = append(blocked, KnownSender{ID: senderID, Channel: channel, AddedAt: time.Now().UTC(), AddedBy: by})
	return writeSenderFile(path, "blocked", blocked)
}

// UnblockSender removes a sender from the channel's blocked list. They get a
// fresh pairing code the next time they message a bot.
func (ps *PairingStore) UnblockSender(channel, senderID, accountID string) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	path := ps.blockedFileName(channel, accountID)
	blocked, err := readSenderFile(path, "blocked")
	if err != nil {
		return err
	}
	filtered := make([]KnownSender, 0, len(blocked))
	for _, s := range blocked {
		if s.ID != senderID {
			filtered = append(filtered, s)
		}
	}
	if len(filtered) == len(blocked) {
		return fmt.Errorf("pairing: sender %q is not blocked on %s", senderID, channel)
	}
	return writeSenderFile(path, "blocked", filtered)
}

// IsBlocked reports whether the owner denied this sender on the channel.
func (ps *PairingStore) IsBlocked(channel, senderID, accountID string) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.isBlockedLocked(channel, senderID, accountID)
}

func (ps *PairingStore) isBlockedLocked(channel, senderID, accountID string) bool {
	blocked, err := readSenderFile(ps.blockedFileName(channel, accountID), "blocked")
	if err != nil {
		// An unreadable block list must not let a denied sender back in.
		return true
	}
	for _, s := range blocked {
		if s.ID == senderID {
			return true
		}
	}
	return false
}

// ListBlocked returns every denied sender across all channels.
func (ps *PairingStore) ListBlocked() ([]KnownSender, error) {
	return ps.listAllSenders("-blocked.json", "blocked")
}

// ListAllKnown returns every approved sender across all channels.
func (ps *PairingStore) ListAllKnown() ([]KnownSender, error) {
	return ps.listAllSenders("-allowFrom.json", "allowFrom")
}

func (ps *PairingStore) listAllSenders(suffix, field string) ([]KnownSender, error) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	entries, err := os.ReadDir(ps.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var all []KnownSender
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		list, err := readSenderFile(filepath.Join(ps.dir, e.Name()), field)
		if err != nil {
			continue
		}
		all = append(all, list...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].AddedAt.Before(all[j].AddedAt) })
	return all, nil
}

func sameAccount(a, b string) bool {
	norm := func(s string) string {
		if s == "default" {
			return ""
		}
		return s
	}
	return norm(a) == norm(b)
}

func readSenderFile(path, field string) ([]KnownSender, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("pairing: parse %s: %w", path, err)
	}
	var list []KnownSender
	if raw, ok := doc[field]; ok {
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("pairing: parse %s: %w", path, err)
		}
	}
	out := make([]KnownSender, 0, len(list))
	for _, s := range list {
		if s.ID != "" && s.ID != "*" {
			out = append(out, s)
		}
	}
	return out, nil
}

func writeSenderFile(path, field string, list []KnownSender) error {
	if list == nil {
		list = []KnownSender{}
	}
	data, err := json.MarshalIndent(map[string]any{"version": 1, field: list}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}
