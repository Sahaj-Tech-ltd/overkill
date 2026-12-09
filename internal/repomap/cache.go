package repomap

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// cacheVersion is bumped whenever extraction output changes shape or meaning.
const cacheVersion = 1

type cacheEntry struct {
	ModNano int64 `json:"mtime"`
	Size    int64 `json:"size"`
	Tags    Tags  `json:"tags"`
}

type cacheFile struct {
	Version int                   `json:"version"`
	Root    string                `json:"root"`
	Files   map[string]cacheEntry `json:"files"`
}

// tagCache holds per-file tags keyed by workspace-relative path and
// invalidated by modification time and size.
type tagCache struct {
	path  string
	data  cacheFile
	dirty bool
}

// DefaultCacheDir is <Overkill config dir>/cache/repomap.
func DefaultCacheDir() (string, error) {
	dir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cache", "repomap"), nil
}

// CacheFile returns the cache path for root inside dir.
func CacheFile(dir, root string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return filepath.Join(dir, hex.EncodeToString(sum[:12])+".json")
}

func loadCache(dir, root string) *tagCache {
	c := &tagCache{data: cacheFile{Version: cacheVersion, Root: root, Files: map[string]cacheEntry{}}}
	if dir == "" {
		return c
	}
	c.path = CacheFile(dir, root)
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return c
	}
	var stored cacheFile
	if json.Unmarshal(raw, &stored) != nil || stored.Version != cacheVersion || stored.Root != root || stored.Files == nil {
		return c
	}
	c.data = stored
	return c
}

func (c *tagCache) lookup(rel string, info os.FileInfo) (Tags, bool) {
	e, ok := c.data.Files[rel]
	if !ok || e.ModNano != info.ModTime().UnixNano() || e.Size != info.Size() {
		return Tags{}, false
	}
	return e.Tags, true
}

func (c *tagCache) store(rel string, info os.FileInfo, t Tags) {
	c.data.Files[rel] = cacheEntry{ModNano: info.ModTime().UnixNano(), Size: info.Size(), Tags: t}
	c.dirty = true
}

// prune drops entries for files that no longer exist in the workspace.
func (c *tagCache) prune(live map[string]Tags) {
	for rel := range c.data.Files {
		if _, ok := live[rel]; !ok {
			delete(c.data.Files, rel)
			c.dirty = true
		}
	}
}

func (c *tagCache) save() {
	if c.path == "" || !c.dirty {
		return
	}
	raw, err := json.Marshal(c.data)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o750); err != nil {
		return
	}
	_ = atomicfile.WriteFile(c.path, raw, 0o600)
}
