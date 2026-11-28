package security

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// LedgerEntry records a single permission decision for audit/recall.
type LedgerEntry struct {
	Time     time.Time `json:"ts"`
	Tool     string    `json:"tool"`
	Args     string    `json:"args"`
	Decision string    `json:"decision"` // allow_once | allow_session | allow_global | deny
	Risk     string    `json:"risk,omitempty"`
	// Kind says what was decided: "approval" (the user answered a tool
	// approval prompt), "unattended" (refused because nobody could be
	// asked), "blocked_command" (a scanner block the user was asked to
	// lift) or "reader_mode" (a write in reader mode the user was asked
	// about).
	Kind   string `json:"kind,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ledgerArgsMax bounds the tool arguments kept per entry; file contents in
// a write call would otherwise bloat the audit log.
const ledgerArgsMax = 4000

// SessionLedgerPath is where a session's permission ledger lives:
// <home>/sessions/<session id>/permissions.jsonl. Characters outside
// [A-Za-z0-9._-] in the id are replaced so it cannot leave the directory.
func SessionLedgerPath(home, sessionID string) string {
	id := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, sessionID)
	id = strings.Trim(id, ".")
	if id == "" {
		id = "default"
	}
	return filepath.Join(home, "sessions", id, "permissions.jsonl")
}

// Ledger appends permission decisions to a per-session JSONL file and serves
// them back to the TUI for the /permissions overlay.
type Ledger struct {
	mu   sync.RWMutex
	path string
	mem  []LedgerEntry
}

// NewLedger constructs a session ledger at ~/.overkill/sessions/<id>/permissions.jsonl
// (or the path given). The directory is created if missing.
func NewLedger(path string) (*Ledger, error) {
	if path == "" {
		return nil, errors.New("ledger: path required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	l := &Ledger{path: path}
	_ = l.load() // best-effort
	return l, nil
}

// ReadLedger loads a saved ledger for reading without creating its
// directory (a missing file is an empty ledger). Readers such as the
// session.permissions RPC and `overkill permissions` use it so looking up an
// unknown session id leaves nothing behind on disk.
func ReadLedger(path string) (*Ledger, error) {
	if path == "" {
		return nil, errors.New("ledger: path required")
	}
	l := &Ledger{path: path}
	if err := l.load(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Ledger) load() error {
	f, err := os.Open(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e LedgerEntry
		if err := json.Unmarshal([]byte(line), &e); err == nil {
			l.mem = append(l.mem, e)
		}
	}
	return nil
}

// Append writes a new entry to disk and memory.
func (l *Ledger) Append(e LedgerEntry) error {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	if len(e.Args) > ledgerArgsMax {
		e.Args = e.Args[:ledgerArgsMax] + "…"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mem = append(l.mem, e)

	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	return err
}

// Entries returns a snapshot of all entries (oldest first).
func (l *Ledger) Entries() []LedgerEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]LedgerEntry, len(l.mem))
	copy(out, l.mem)
	return out
}

// Recent returns up to n of the newest entries, newest first. n <= 0
// returns all of them.
func (l *Ledger) Recent(n int) []LedgerEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if n <= 0 || n > len(l.mem) {
		n = len(l.mem)
	}
	out := make([]LedgerEntry, 0, n)
	for i := len(l.mem) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, l.mem[i])
	}
	return out
}

// Filter returns entries matching the predicate.
func (l *Ledger) Filter(pred func(LedgerEntry) bool) []LedgerEntry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var out []LedgerEntry
	for _, e := range l.mem {
		if pred(e) {
			out = append(out, e)
		}
	}
	return out
}
