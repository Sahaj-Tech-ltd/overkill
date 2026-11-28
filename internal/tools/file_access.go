package tools

import (
	"path/filepath"

	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
)

// FileAccessKind says whether a workspace file was read or written.
type FileAccessKind string

const (
	FileRead  FileAccessKind = "read"
	FileWrite FileAccessKind = "write"
)

// FileAccessObserver is told about every successful workspace file read and
// write the fs and patch tools perform. path is absolute. The session wires it
// to the subagent manager's FileStateTracker so conflicts between the parent
// agent and its children are detected. It must be fast and must not block.
type FileAccessObserver func(kind FileAccessKind, path string)

// WithAccessObserver installs obs on the fs tool and returns it.
func (f *FSTool) WithAccessObserver(obs FileAccessObserver) *FSTool {
	f.observer = obs
	return f
}

// WithAccessObserver installs obs on the patch tool and returns it.
func (p *PatchTool) WithAccessObserver(obs FileAccessObserver) *PatchTool {
	p.observer = obs
	return p
}

func notifyFileAccess(obs FileAccessObserver, root, path string, kind FileAccessKind) {
	if obs == nil || path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	func() {
		defer func() { _ = recover() }()
		obs(kind, filepath.Clean(path))
	}()
}

// ParentFileRecorder records the session (parent) agent's file access in
// tracker under subagent.ParentTaskID. Nil tracker returns nil.
func ParentFileRecorder(tracker *subagent.FileStateTracker) FileAccessObserver {
	if tracker == nil {
		return nil
	}
	return func(kind FileAccessKind, path string) {
		if kind == FileRead {
			tracker.RecordRead(subagent.ParentTaskID, path)
			return
		}
		tracker.RecordWrite(subagent.ParentTaskID, path)
	}
}
