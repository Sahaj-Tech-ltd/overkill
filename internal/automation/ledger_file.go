package automation

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
)

// LedgerFileName is the snapshot file the daemon keeps under OVERKILL_HOME so
// other processes (`overkill task list`) can read what the daemon recorded.
const LedgerFileName = "task-ledger.json"

type ledgerFile struct {
	Version int          `json:"version"`
	Tasks   []LedgerTask `json:"tasks"`
}

// EnablePersistence loads any tasks saved at path, then rewrites the file
// after every Begin and state change. Heartbeats are not persisted; they only
// matter to the in-process sweeper. Write failures are logged, never returned
// to task code.
func (l *Ledger) EnablePersistence(path string) error {
	if path == "" {
		return errors.New("automation: ledger path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("automation: ledger dir: %w", err)
	}
	saved, err := ReadLedgerFile(path)
	if err != nil {
		return err
	}
	l.mu.Lock()
	for i := range saved {
		t := saved[i]
		if _, exists := l.tasks[t.ID]; !exists && t.ID != "" {
			l.tasks[t.ID] = &t
		}
	}
	l.evictLocked()
	l.persistPath = path
	l.mu.Unlock()
	l.persist()
	return nil
}

// persist writes a snapshot of the ledger. Writes are serialized so an older
// snapshot never replaces a newer one.
func (l *Ledger) persist() {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	l.mu.RLock()
	path := l.persistPath
	if path == "" {
		l.mu.RUnlock()
		return
	}
	tasks := make([]LedgerTask, 0, len(l.tasks))
	for _, t := range l.tasks {
		tasks = append(tasks, *t)
	}
	l.mu.RUnlock()
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].StartedAt.After(tasks[j].StartedAt) })
	raw, err := json.MarshalIndent(ledgerFile{Version: 1, Tasks: tasks}, "", "  ")
	if err != nil {
		log.Printf("[automation] ledger encode: %v", err)
		return
	}
	if err := atomicfile.WriteFile(path, raw, 0o600); err != nil {
		log.Printf("[automation] ledger write: %v", err)
	}
}

// ReadLedgerFile returns the tasks saved at path, newest first. A missing
// file is an empty ledger, not an error.
func ReadLedgerFile(path string) ([]LedgerTask, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("automation: read ledger: %w", err)
	}
	var file ledgerFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("automation: decode ledger %s: %w", path, err)
	}
	sort.Slice(file.Tasks, func(i, j int) bool { return file.Tasks[i].StartedAt.After(file.Tasks[j].StartedAt) })
	return file.Tasks, nil
}
