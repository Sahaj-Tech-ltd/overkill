package codeintel

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

// WatchOptions configures the background reindex job.
type WatchOptions struct {
	Roots    []string
	Debounce time.Duration // quiet time after the last change (default 1.5s)
	Poll     time.Duration // fallback staleness poll (default 60s; 0 keeps the default, <0 disables)
	OnIndex  func(*IndexStats, error)
}

// Watch keeps the given repositories' indexes current until ctx ends: file
// events (and a periodic staleness poll, for branch moves and missed
// events) trigger an incremental reindex after a quiet period.
func (e *Engine) Watch(ctx context.Context, opts WatchOptions) error {
	if opts.Debounce <= 0 {
		opts.Debounce = 1500 * time.Millisecond
	}
	if opts.Poll == 0 {
		opts.Poll = time.Minute
	}
	roots := make([]string, 0, len(opts.Roots))
	for _, r := range opts.Roots {
		root, err := NormalizeRoot(ctx, r)
		if err != nil {
			return err
		}
		roots = append(roots, root)
	}
	reindex := func(root string) {
		stats, err := e.Index(ctx, IndexOptions{Root: root})
		if opts.OnIndex != nil {
			opts.OnIndex(stats, err)
		}
	}
	for _, root := range roots {
		if _, err := e.Shard(ctx, root, false); err != nil {
			reindex(root)
		}
	}

	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer w.Close()
	owner := map[string]string{} // watched dir → root
	addTree := func(root, dir string) {
		ig := LoadIgnore(root)
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if p != root && (walkSkipDirs[d.Name()] || (strings.HasPrefix(d.Name(), ".") && d.Name() != ".overkill") || ig.Match(rel+"/x")) {
				return filepath.SkipDir
			}
			if _, ok := owner[p]; !ok && len(owner) < 20000 {
				if w.Add(p) == nil {
					owner[p] = root
				}
			}
			return nil
		})
	}
	for _, root := range roots {
		addTree(root, root)
		// Branch switches and commits move HEAD.
		if gitDir := filepath.Join(root, ".git"); isDir(gitDir) {
			if w.Add(gitDir) == nil {
				owner[gitDir] = root
			}
		}
	}

	pending := map[string]time.Time{}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var poll <-chan time.Time
	if opts.Poll > 0 {
		pt := time.NewTicker(opts.Poll)
		defer pt.Stop()
		poll = pt.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			dir := filepath.Dir(ev.Name)
			root, ok := owner[dir]
			if !ok {
				continue
			}
			if filepath.Base(dir) == ".git" && !strings.EqualFold(filepath.Base(ev.Name), "HEAD") {
				continue
			}
			if ev.Op&fsnotify.Create != 0 && isDir(ev.Name) {
				addTree(root, ev.Name)
			}
			pending[root] = time.Now()
		case <-w.Errors:
		case <-tick.C:
			for root, at := range pending {
				if time.Since(at) >= opts.Debounce {
					delete(pending, root)
					reindex(root)
				}
			}
		case <-poll:
			for _, root := range roots {
				if s, err := e.Shard(ctx, root, false); err == nil && s.stale(ctx) {
					reindex(root)
				}
			}
		}
	}
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
