package email

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
)

// mailboxState is the per-account, per-folder progress marker. UIDs are
// only meaningful within one UIDVALIDITY; when the server reports a new
// one, LastUID no longer applies.
type mailboxState struct {
	UIDValidity uint32    `json:"uid_validity"`
	LastUID     uint32    `json:"last_uid"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type stateFile struct {
	Mailboxes map[string]mailboxState `json:"mailboxes"`
}

// stateStore persists mailboxState entries in a small JSON file (written
// atomically, mode 0600) so a restart does not reprocess handled mail.
type stateStore struct {
	path string
	mu   sync.Mutex
}

func (s *stateStore) load(key string) (mailboxState, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.readLocked()
	if err != nil {
		return mailboxState{}, false, err
	}
	st, ok := f.Mailboxes[key]
	return st, ok, nil
}

func (s *stateStore) save(key string, st mailboxState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.readLocked()
	if err != nil {
		// A corrupt file must not wedge the gateway forever; start over.
		f = stateFile{}
	}
	if f.Mailboxes == nil {
		f.Mailboxes = map[string]mailboxState{}
	}
	st.UpdatedAt = time.Now().UTC()
	f.Mailboxes[key] = st
	buf, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(s.path, append(buf, '\n'), 0o600)
}

func (s *stateStore) readLocked() (stateFile, error) {
	var f stateFile
	if s.path == "" {
		return f, errors.New("email: no state path")
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return stateFile{}, fmt.Errorf("email: state file %s: %w", s.path, err)
	}
	return f, nil
}
