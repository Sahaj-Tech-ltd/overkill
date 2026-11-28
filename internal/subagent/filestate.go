package subagent

import (
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// ParentTaskID is the task ID the session (parent) agent records its own file
// reads and writes under. Each subagent.Manager belongs to one session, so the
// parent is unambiguous within a tracker.
const ParentTaskID = "parent"

// Conflict kinds reported by FileStateTracker.
const (
	// ConflictChildWroteParentRead: a child wrote a file the parent had
	// read, so the parent's view of that file is stale.
	ConflictChildWroteParentRead = "child_wrote_parent_read"
	// ConflictSiblingWrite: two children wrote the same file.
	ConflictSiblingWrite = "sibling_write"
)

// DefaultConflictHistory is how many conflicts a tracker keeps for Conflicts()
// when SetConflictHistory was not called.
const DefaultConflictHistory = 200

// FileConflict is one detected conflict between agents sharing a workspace.
type FileConflict struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
	// Writer is the task that made the conflicting write.
	Writer string `json:"writer"`
	// Other is the parent (ParentTaskID) or the sibling that wrote Path
	// first.
	Other string    `json:"other"`
	At    time.Time `json:"at"`
}

type conflictKey struct{ kind, path, writer, other string }

// FileStateTracker tracks which files each task (agent) reads and writes.
// It detects conflicts when a child agent modifies files the parent previously
// read, and when sibling children write the same file. All methods are safe
// for concurrent use by multiple goroutines.
type FileStateTracker struct {
	mu     sync.RWMutex
	reads  map[string]map[string]time.Time // taskID -> normalizedPath -> timestamp
	writes map[string]map[string]time.Time // taskID -> normalizedPath -> timestamp

	conflicts []FileConflict
	seen      map[conflictKey]bool
	history   int
	listeners []func(FileConflict)
	readCount int64
	writeCnt  int64
}

// NewFileStateTracker creates a new, ready-to-use FileStateTracker.
func NewFileStateTracker() *FileStateTracker {
	return &FileStateTracker{
		reads:   make(map[string]map[string]time.Time),
		writes:  make(map[string]map[string]time.Time),
		seen:    make(map[conflictKey]bool),
		history: DefaultConflictHistory,
	}
}

// SetConflictHistory sets how many recent conflicts Conflicts() returns.
// Values <= 0 restore DefaultConflictHistory.
func (t *FileStateTracker) SetConflictHistory(n int) {
	if n <= 0 {
		n = DefaultConflictHistory
	}
	t.mu.Lock()
	t.history = n
	if len(t.conflicts) > n {
		t.conflicts = append([]FileConflict(nil), t.conflicts[len(t.conflicts)-n:]...)
	}
	t.mu.Unlock()
}

// OnConflict registers fn to be called (outside the tracker lock) for every
// newly detected conflict. A conflict is reported once per (kind, path,
// writer, other); a parent re-read of the file re-arms the stale-read kind.
func (t *FileStateTracker) OnConflict(fn func(FileConflict)) {
	if fn == nil {
		return
	}
	t.mu.Lock()
	t.listeners = append(t.listeners, fn)
	t.mu.Unlock()
}

// Conflicts returns the most recent conflicts, oldest first.
func (t *FileStateTracker) Conflicts() []FileConflict {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return append([]FileConflict{}, t.conflicts...)
}

// Counts reports how many reads and writes were recorded in total.
func (t *FileStateTracker) Counts() (reads, writes int64) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.readCount, t.writeCnt
}

// normalizeTrackedPath makes paths from different tools comparable: absolute,
// cleaned, and with symlinks (and on Windows short names and letter case)
// resolved when the file or its directory exists.
func normalizeTrackedPath(path string) string {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(absPath); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(absPath)); err == nil {
		return filepath.Join(dir, filepath.Base(absPath))
	}
	return absPath
}

// RecordRead records that taskID read the file at path.
// The path is normalized to an absolute path (see normalizeTrackedPath).
func (t *FileStateTracker) RecordRead(taskID, path string) {
	if taskID == "" || path == "" {
		return
	}
	absPath := normalizeTrackedPath(path)

	t.mu.Lock()
	defer t.mu.Unlock()

	if t.reads[taskID] == nil {
		t.reads[taskID] = make(map[string]time.Time)
	}
	t.reads[taskID][absPath] = time.Now()
	t.readCount++
	if taskID == ParentTaskID {
		// The parent has a fresh view again: a later child write is a new
		// stale read and is reported again.
		for key := range t.seen {
			if key.kind == ConflictChildWroteParentRead && key.path == absPath {
				delete(t.seen, key)
			}
		}
	}
}

// RecordWrite records that taskID wrote to the file at path and reports the
// conflicts this write caused: a child overwriting a file the parent read, or
// a child writing a file a sibling already wrote. New conflicts are returned
// and delivered to OnConflict listeners.
func (t *FileStateTracker) RecordWrite(taskID, path string) []FileConflict {
	if taskID == "" || path == "" {
		return nil
	}
	absPath := normalizeTrackedPath(path)
	now := time.Now()

	t.mu.Lock()
	if t.writes[taskID] == nil {
		t.writes[taskID] = make(map[string]time.Time)
	}
	t.writeCnt++
	var found []FileConflict
	if taskID != ParentTaskID {
		if _, ok := t.reads[ParentTaskID][absPath]; ok {
			found = t.addConflictLocked(found, FileConflict{Kind: ConflictChildWroteParentRead, Path: absPath, Writer: taskID, Other: ParentTaskID, At: now})
		}
		var siblings []string
		for other, files := range t.writes {
			if other == taskID || other == ParentTaskID {
				continue
			}
			if _, ok := files[absPath]; ok {
				siblings = append(siblings, other)
			}
		}
		sort.Strings(siblings)
		for _, other := range siblings {
			found = t.addConflictLocked(found, FileConflict{Kind: ConflictSiblingWrite, Path: absPath, Writer: taskID, Other: other, At: now})
		}
	}
	t.writes[taskID][absPath] = now
	listeners := append([]func(FileConflict){}, t.listeners...)
	t.mu.Unlock()

	for _, c := range found {
		for _, fn := range listeners {
			func() {
				defer func() { _ = recover() }()
				fn(c)
			}()
		}
	}
	return found
}

// addConflictLocked records c unless it was already reported. Caller holds t.mu.
func (t *FileStateTracker) addConflictLocked(found []FileConflict, c FileConflict) []FileConflict {
	key := conflictKey{c.Kind, c.Path, c.Writer, c.Other}
	if t.seen[key] {
		return found
	}
	t.seen[key] = true
	t.conflicts = append(t.conflicts, c)
	if t.history > 0 && len(t.conflicts) > t.history {
		t.conflicts = append([]FileConflict(nil), t.conflicts[len(t.conflicts)-t.history:]...)
	}
	return append(found, c)
}

// KnownReads returns a copy of all normalized file paths that taskID has read.
// Returns an empty (non-nil) slice for unknown tasks.
func (t *FileStateTracker) KnownReads(taskID string) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	taskReads, ok := t.reads[taskID]
	if !ok || len(taskReads) == 0 {
		return []string{}
	}

	result := make([]string, 0, len(taskReads))
	for path := range taskReads {
		result = append(result, path)
	}
	return result
}

// WritesByTask returns a copy of all normalized file paths that taskID has written to.
// Returns an empty (non-nil) slice for unknown tasks.
func (t *FileStateTracker) WritesByTask(taskID string) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	taskWrites, ok := t.writes[taskID]
	if !ok || len(taskWrites) == 0 {
		return []string{}
	}

	result := make([]string, 0, len(taskWrites))
	for path := range taskWrites {
		result = append(result, path)
	}
	return result
}

// WritesSince returns the intersection of knownReads and the files written by taskID
// since the given time. This detects conflicts: files that the parent read and the child wrote.
// Pass time.Time{} (zero value) to include all writes regardless of timestamp.
func (t *FileStateTracker) WritesSince(taskID string, since time.Time, knownReads []string) []string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	taskWrites, ok := t.writes[taskID]
	if !ok || len(taskWrites) == 0 {
		return []string{}
	}

	// Build a set from knownReads for O(1) lookup
	readSet := make(map[string]struct{}, len(knownReads))
	for _, p := range knownReads {
		readSet[p] = struct{}{}
	}

	var conflicts []string
	for path, writeTime := range taskWrites {
		if _, wasRead := readSet[path]; !wasRead {
			continue
		}
		if since.IsZero() || writeTime.After(since) {
			conflicts = append(conflicts, path)
		}
	}

	if conflicts == nil {
		return []string{}
	}
	return conflicts
}
