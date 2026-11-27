// Package codeintel is Overkill's code plane: a Zoekt-style trigram index
// with symbol-aware ranking over the workspace and any registered
// repositories, an unindexed fallback that scans a commit through git,
// precise navigation from SCIP indexes, and search-based navigation when no
// SCIP index exists.
//
// Indexes live under <Overkill config dir>/cache/codeintel (override with
// OVERKILL_CODEINTEL_DIR), one folder per repository, plus repos.json listing
// the registered repositories. Everything is pure Go plus the git CLI; no
// external indexer is required.
package codeintel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// Repo is a registered repository.
type Repo struct {
	Name     string    `json:"name"`
	Root     string    `json:"root"`
	Branches []string  `json:"branches,omitempty"`
	Added    time.Time `json:"added"`
}

// RepoStatus describes one repository's index.
type RepoStatus struct {
	Repo
	Indexed    bool      `json:"indexed"`
	Files      int       `json:"files"`
	Bytes      int64     `json:"bytes"`
	Symbols    int       `json:"symbols"`
	Trigrams   int       `json:"trigrams"`
	Built      time.Time `json:"built,omitempty"`
	BuildMS    int64     `json:"build_ms,omitempty"`
	IndexBytes int64     `json:"index_bytes,omitempty"`
	Stale      *bool     `json:"stale,omitempty"`
	SCIP       *struct {
		Sources     []string  `json:"sources"`
		Tools       []string  `json:"tools"`
		Occurrences int       `json:"occurrences"`
		Symbols     int       `json:"symbols"`
		Ingested    time.Time `json:"ingested"`
	} `json:"scip,omitempty"`
	Error string `json:"error,omitempty"`
}

// IndexStats reports one build.
type IndexStats struct {
	Name     string   `json:"name"`
	Root     string   `json:"root"`
	Branches []string `json:"branches"`
	Files    int      `json:"files"`
	Bytes    int64    `json:"bytes"`
	Symbols  int      `json:"symbols"`
	Reused   int      `json:"reused"`
	Read     int      `json:"read"`
	BuildMS  int64    `json:"build_ms"`
	SCIP     []string `json:"scip,omitempty"` // .scip files picked up automatically
}

// Engine owns the indexes on disk and caches loaded ones in memory. It is
// safe for concurrent use; several processes may share one directory.
type Engine struct {
	Dir string
	// FreshEvery throttles staleness checks per repository (default 20s).
	FreshEvery time.Duration

	mu      sync.Mutex
	shards  map[string]*loadedShard
	navs    map[string]*loadedNav
	checked map[string]time.Time
	builds  map[string]*sync.Mutex
}

type loadedShard struct {
	shard *Shard
	mtime time.Time
}

type loadedNav struct {
	nav   *NavIndex
	mtime time.Time
}

// DefaultDir is OVERKILL_CODEINTEL_DIR or <config dir>/cache/codeintel.
func DefaultDir() (string, error) {
	if d := os.Getenv("OVERKILL_CODEINTEL_DIR"); d != "" {
		return filepath.Clean(d), nil
	}
	dir, err := config.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cache", "codeintel"), nil
}

// New returns an engine storing indexes in dir.
func New(dir string) *Engine {
	return &Engine{Dir: dir, FreshEvery: 20 * time.Second, shards: map[string]*loadedShard{}, navs: map[string]*loadedNav{}, checked: map[string]time.Time{}, builds: map[string]*sync.Mutex{}}
}

var (
	sharedOnce sync.Once
	shared     *Engine
	sharedErr  error
)

// Shared is the process-wide engine on DefaultDir.
func Shared() (*Engine, error) {
	sharedOnce.Do(func() {
		dir, err := DefaultDir()
		if err != nil {
			sharedErr = err
			return
		}
		shared = New(dir)
	})
	return shared, sharedErr
}

// NormalizeRoot makes root absolute and, inside a git work tree, moves it to
// the repository's top level so a subfolder workspace shares its repo's index.
func NormalizeRoot(ctx context.Context, root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("no repository folder")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if top, ok := rootCache.Load(rootKey(abs)); ok {
		return top.(string), nil
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", abs)
	}
	key := rootKey(abs)
	if top, err := gitOutput(ctx, abs, "rev-parse", "--show-toplevel"); err == nil && strings.TrimSpace(top) != "" {
		abs = filepath.Clean(filepath.FromSlash(strings.TrimSpace(top)))
		rootCache.Store(key, abs)
	}
	return abs, nil
}

// rootCache remembers folder → repository top level for the process.
var rootCache sync.Map

func rootKey(root string) string {
	k := filepath.Clean(root)
	if runtime.GOOS == "windows" {
		k = strings.ToLower(k)
	}
	return k
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

func (e *Engine) repoDir(root string) string {
	sum := sha256.Sum256([]byte(rootKey(root)))
	name := strings.Trim(unsafeName.ReplaceAllString(filepath.Base(root), "-"), "-.")
	if name == "" {
		name = "repo"
	}
	return filepath.Join(e.Dir, name+"-"+hex.EncodeToString(sum[:6]))
}

func (e *Engine) shardPath(root string) string { return filepath.Join(e.repoDir(root), "shard.gob") }
func (e *Engine) navPath(root string) string   { return filepath.Join(e.repoDir(root), "scip.gob") }
func (e *Engine) registryPath() string         { return filepath.Join(e.Dir, "repos.json") }

// Repos lists the registered repositories.
func (e *Engine) Repos() ([]Repo, error) {
	data, err := os.ReadFile(e.registryPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var repos []Repo
	if err := json.Unmarshal(data, &repos); err != nil {
		return nil, fmt.Errorf("repos.json: %w", err)
	}
	return repos, nil
}

func (e *Engine) saveRepos(repos []Repo) error {
	sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
	data, err := json.MarshalIndent(repos, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(e.Dir, 0o750); err != nil {
		return err
	}
	return atomicfile.WriteFile(e.registryPath(), data, 0o600)
}

// register adds or updates a repository, choosing a unique name.
func (e *Engine) register(root, name string, branches []string) (Repo, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	repos, err := e.Repos()
	if err != nil {
		return Repo{}, err
	}
	key := rootKey(root)
	for i, r := range repos {
		if rootKey(r.Root) == key {
			if name != "" && name != r.Name {
				repos[i].Name = name
			}
			if branches != nil {
				repos[i].Branches = branches
			}
			return repos[i], e.saveRepos(repos)
		}
	}
	if name == "" {
		name = filepath.Base(root)
	}
	base, n := name, 2
	for {
		clash := false
		for _, r := range repos {
			if r.Name == name {
				clash = true
			}
		}
		if !clash {
			break
		}
		name = fmt.Sprintf("%s-%d", base, n)
		n++
	}
	r := Repo{Name: name, Root: root, Branches: branches, Added: time.Now().UTC()}
	repos = append(repos, r)
	return r, e.saveRepos(repos)
}

// RemoveRepo unregisters a repository by name or root and deletes its index.
func (e *Engine) RemoveRepo(nameOrRoot string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	repos, err := e.Repos()
	if err != nil {
		return err
	}
	for i, r := range repos {
		if r.Name == nameOrRoot || rootKey(r.Root) == rootKey(nameOrRoot) {
			repos = append(repos[:i], repos[i+1:]...)
			delete(e.shards, rootKey(r.Root))
			delete(e.navs, rootKey(r.Root))
			_ = os.RemoveAll(e.repoDir(r.Root))
			return e.saveRepos(repos)
		}
	}
	return fmt.Errorf("no registered repository %q", nameOrRoot)
}

func (e *Engine) buildLock(root string) *sync.Mutex {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := rootKey(root)
	if e.builds[k] == nil {
		e.builds[k] = &sync.Mutex{}
	}
	return e.builds[k]
}

// Index builds or incrementally updates a repository's index and registers
// it. Branches nil keeps the registered branch list. .scip files found at the
// root (index.scip) or under .overkill/scip/ are ingested too.
func (e *Engine) Index(ctx context.Context, opts IndexOptions) (*IndexStats, error) {
	root, err := NormalizeRoot(ctx, opts.Root)
	if err != nil {
		return nil, err
	}
	opts.Root = root
	repo, err := e.register(root, opts.Name, opts.Branches)
	if err != nil {
		return nil, err
	}
	opts.Name = repo.Name
	opts.Branches = repo.Branches
	lock := e.buildLock(root)
	lock.Lock()
	defer lock.Unlock()
	var prev *Shard
	if !opts.Force {
		prev, _ = loadShard(e.shardPath(root))
	}
	s, err := buildShard(ctx, opts, prev)
	if err != nil {
		return nil, err
	}
	if err := saveShard(e.shardPath(root), s); err != nil {
		return nil, err
	}
	e.cacheShard(root, s)
	stats := &IndexStats{Name: s.Name, Root: root, Branches: s.Branches, Files: len(s.Files), Reused: s.Reused, Read: s.Read, BuildMS: s.BuildMS}
	for _, f := range s.Files {
		stats.Bytes += f.Size
		stats.Symbols += len(f.Symbols)
	}
	stats.SCIP = e.autoIngestSCIP(ctx, root)
	return stats, nil
}

func (e *Engine) cacheShard(root string, s *Shard) {
	mtime := time.Now()
	if info, err := os.Stat(e.shardPath(root)); err == nil {
		mtime = info.ModTime()
	}
	e.mu.Lock()
	e.shards[rootKey(root)] = &loadedShard{shard: s, mtime: mtime}
	e.checked[rootKey(root)] = time.Now()
	e.mu.Unlock()
}

// ErrNotIndexed is returned when a repository has no index yet.
var ErrNotIndexed = errors.New("not indexed yet")

// Shard returns root's index, reloading it when another process rewrote it.
// With build set, a missing index is built first and a stale one is updated
// incrementally (at most once per FreshEvery).
func (e *Engine) Shard(ctx context.Context, root string, build bool) (*Shard, error) {
	root, err := NormalizeRoot(ctx, root)
	if err != nil {
		return nil, err
	}
	path := e.shardPath(root)
	info, statErr := os.Stat(path)
	e.mu.Lock()
	cached := e.shards[rootKey(root)]
	e.mu.Unlock()
	var s *Shard
	if cached != nil && statErr == nil && !info.ModTime().After(cached.mtime) {
		s = cached.shard
	} else if statErr == nil {
		if loaded, err := loadShard(path); err == nil {
			s = loaded
			e.mu.Lock()
			e.shards[rootKey(root)] = &loadedShard{shard: s, mtime: info.ModTime()}
			e.mu.Unlock()
		}
	}
	if s == nil {
		if !build {
			return nil, fmt.Errorf("%s: %w (run `overkill index`)", root, ErrNotIndexed)
		}
		if _, err := e.Index(ctx, IndexOptions{Root: root}); err != nil {
			return nil, err
		}
		return e.Shard(ctx, root, false)
	}
	if build {
		e.mu.Lock()
		due := time.Since(e.checked[rootKey(root)]) >= e.FreshEvery
		if due {
			e.checked[rootKey(root)] = time.Now()
		}
		e.mu.Unlock()
		if due && s.stale(ctx) {
			if _, err := e.Index(ctx, IndexOptions{Root: root, Name: s.Name}); err == nil {
				return e.Shard(ctx, root, false)
			}
		}
	}
	return s, nil
}

// Status reports every registered repository. checkStale compares each
// index with the files on disk (one git ls-files and a stat per file).
func (e *Engine) Status(ctx context.Context, checkStale bool) ([]RepoStatus, error) {
	repos, err := e.Repos()
	if err != nil {
		return nil, err
	}
	out := make([]RepoStatus, 0, len(repos))
	for _, r := range repos {
		st := RepoStatus{Repo: r}
		if info, err := os.Stat(e.shardPath(r.Root)); err == nil {
			st.IndexBytes = info.Size()
		}
		s, err := e.Shard(ctx, r.Root, false)
		if err != nil {
			if !errors.Is(err, ErrNotIndexed) {
				st.Error = err.Error()
			}
		} else {
			st.Indexed = true
			st.Files = len(s.Files)
			st.Trigrams = len(s.Postings)
			st.Built, st.BuildMS = s.Built, s.BuildMS
			st.Branches = s.Branches
			for _, f := range s.Files {
				st.Bytes += f.Size
				st.Symbols += len(f.Symbols)
			}
			if checkStale {
				stale := s.stale(ctx)
				st.Stale = &stale
			}
		}
		if nav, err := e.Nav(ctx, r.Root); err == nil && nav != nil {
			st.SCIP = &struct {
				Sources     []string  `json:"sources"`
				Tools       []string  `json:"tools"`
				Occurrences int       `json:"occurrences"`
				Symbols     int       `json:"symbols"`
				Ingested    time.Time `json:"ingested"`
			}{nav.Sources, nav.Tools, len(nav.Occurrences), len(nav.Symbols), nav.Ingested}
		}
		out = append(out, st)
	}
	return out, nil
}

// scope picks the repositories a query covers: the workspace first, then
// every other registered repository that matches repo: filters.
func (e *Engine) scope(ctx context.Context, workspace string, q *Query, allRepos bool) ([]Repo, error) {
	repos, err := e.Repos()
	if err != nil {
		return nil, err
	}
	var ws string
	if workspace != "" {
		if ws, err = NormalizeRoot(ctx, workspace); err != nil {
			return nil, err
		}
		found := false
		for _, r := range repos {
			if rootKey(r.Root) == rootKey(ws) {
				found = true
			}
		}
		if !found {
			r, err := e.register(ws, "", nil)
			if err != nil {
				return nil, err
			}
			repos = append(repos, r)
		}
	}
	var out []Repo
	for _, r := range repos {
		ok := true
		for _, re := range q.Repos {
			if !re.MatchString(r.Name) && !re.MatchString(filepath.ToSlash(r.Root)) {
				ok = false
			}
		}
		if len(q.Repos) == 0 && ws != "" && rootKey(r.Root) != rootKey(ws) && !allRepos {
			// Without repo: the workspace is searched alone, so results stay
			// focused; other repositories come in through repo: filters.
			ok = false
		}
		if ok {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return rootKey(out[i].Root) == rootKey(ws) && rootKey(out[j].Root) != rootKey(ws) })
	return out, nil
}

// Search runs a query over the workspace (and repositories selected with
// repo:). A missing or stale workspace index is built or updated first.
func (e *Engine) Search(ctx context.Context, workspace string, opts SearchOptions) (*SearchResult, error) {
	start := time.Now()
	opts.normalize()
	q, err := ParseQuery(opts.Query)
	if err != nil {
		return nil, err
	}
	repos, err := e.scope(ctx, workspace, q, opts.AllRepos)
	if err != nil {
		return nil, err
	}
	if len(repos) == 0 {
		return nil, errors.New("no repository matches; register one with `overkill index add <path>`")
	}
	res := &SearchResult{Query: opts.Query, Indexed: true}
	var all []fileHits
	for i, r := range repos {
		res.Repos = append(res.Repos, r.Name)
		bonus := 0.0
		if i == 0 && workspace != "" {
			bonus = 3
		}
		s, err := e.Shard(ctx, r.Root, true)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.Name, err)
		}
		if q.Rev != "" {
			if bit, ok := revBit(ctx, s, q.Rev); ok {
				all = append(all, s.search(ctx, q, searchScope{mask: bit, repoName: r.Name, bonus: bonus}, opts)...)
				continue
			}
			hits, err := scanRevision(ctx, s.Root, r.Name, q.Rev, q, opts)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.Name, err)
			}
			res.Indexed = false
			all = append(all, hits...)
			continue
		}
		mask := uint64(1)
		if q.Branch != "" {
			bit, ok := s.branchBit(q.Branch)
			if !ok {
				return nil, fmt.Errorf("%s: branch %q is not indexed (index it with `overkill index --branch %s`, or search it unindexed with rev:%s)", r.Name, q.Branch, q.Branch, q.Branch)
			}
			mask = bit
		}
		all = append(all, s.search(ctx, q, searchScope{mask: mask, repoName: r.Name, bonus: bonus}, opts)...)
	}
	res.Matches, res.Files, res.Truncated = rankHits(all, opts)
	if res.Matches == nil {
		res.Matches = []Match{}
	}
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// revBit maps a revision onto an indexed branch when it resolves to the same
// commit, so rev: on an indexed branch stays an index lookup.
func revBit(ctx context.Context, s *Shard, rev string) (uint64, bool) {
	if bit, ok := s.branchBit(rev); ok && bit != 1 {
		return bit, true
	}
	commit, err := gitOutput(ctx, s.Root, "rev-parse", "--verify", "-q", rev+"^{commit}")
	if err != nil {
		return 0, false
	}
	commit = strings.TrimSpace(commit)
	for i := 1; i < len(s.Commits); i++ {
		if s.Commits[i] == commit {
			return 1 << uint(i), true
		}
	}
	return 0, false
}
