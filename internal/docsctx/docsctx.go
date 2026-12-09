// Package docsctx is a local, Context7-style documentation context engine.
//
// It discovers documentation for the workspace (the "local" library) and,
// optionally, for its dependencies (Go modules already in the module cache,
// npm packages in node_modules, Python packages in a virtualenv), splits the
// docs into heading-scoped snippets (title, description, code examples),
// indexes them with BM25 (optionally blended with embeddings) and answers
// queries with a token-budgeted, LLM-ready text block.
//
// Inputs: Markdown, MDX, reStructuredText, Jupyter notebooks, OpenAPI/Swagger
// specs and llms.txt. Source code files are never indexed. A context7.json
// (or .overkill/docs.json) manifest at a library root can restrict folders,
// exclude paths, attach rules and list previous versions (git tags) that can
// be queried without checking them out.
//
// Everything is local: dependency docs are read only from folders that
// already exist on disk and nothing is ever fetched. Indexes are built lazily
// on first use and, when Options.CacheDir is set, persisted per library and
// version together with a fingerprint of their sources.
package docsctx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options configures a Store.
type Options struct {
	Root        string   // workspace root (a git repo or plain folder)
	CacheDir    string   // where to persist per-library indexes; "" = no persistence
	GoModCache  string   // "" = $GOMODCACHE, else $GOPATH/pkg/mod, else ~/go/pkg/mod
	IncludeDeps bool     // also index dependency docs
	Enricher    Enricher // optional LLM enrichment; nil = heuristic
	Embedder    Embedder // optional embeddings; nil = BM25 only
}

// Enricher improves a snippet's Title and Description (for example with an
// LLM). Only those two fields of the returned snippet are used; on error the
// heuristic values are kept.
type Enricher interface {
	Enrich(ctx context.Context, s Snippet) (Snippet, error)
}

// Embedder turns texts into vectors. It must return one vector per text.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// Library is one documentation source.
type Library struct {
	ID          string   // e.g. "/local/overkill", "/go/github.com/spf13/cobra", "/npm/react"
	Name        string   // display name
	Version     string   // module version, package.json version, git describe, or ""
	Versions    []string // other indexable versions
	Description string   // manifest description or first README paragraph
	Source      string   // absolute folder
	Kind        string   // "local" | "go" | "npm" | "python"
	Snippets    int      // count after indexing (0 if not indexed yet)
}

// CodeBlock is one code example inside a snippet.
type CodeBlock struct{ Lang, Code string }

// Snippet is one heading-scoped section of documentation.
type Snippet struct {
	Title, Description string
	Code               []CodeBlock
	Source             string // path relative to the library source, forward slashes
	Line               int    // 1-based start line of the section
	Library, Version   string
	Tokens             int     // estimated tokens of the formatted snippet
	Score              float64 // final rerank score (query results only)
}

// QueryOptions selects what to retrieve.
type QueryOptions struct {
	LibraryID string // library ID; a library name is resolved as a fallback
	Query     string
	Version   string // "" = current
	Tokens    int    // budget; default 5000, clamped to 256..50000
}

// Result is a query answer.
type Result struct {
	Library    Library
	Version    string
	Snippets   []Snippet
	Text       string // formatted, budgeted answer
	TokensUsed int
	Ranking    string // "bm25" or "embeddings+bm25"
}

const (
	defaultTokens = 5000
	minTokens     = 256
	maxTokens     = 50000
	recheckEvery  = 2 * time.Second
)

// Store discovers, indexes and queries libraries. It is safe for concurrent use.
type Store struct {
	opts Options
	root string

	discoverMu sync.Mutex
	mu         sync.Mutex
	libs       []*libInfo
	indexes    map[string]*index
	locks      map[string]*sync.Mutex

	builds atomic.Int64 // full parses performed (observability, tests)
}

// libInfo is a discovered library plus private discovery details.
type libInfo struct {
	Library
	lang        string            // main language family
	manifest    *manifest         // nil when absent
	git         bool              // Source is inside a git work tree
	versionDirs map[string]string // go: other cached version -> folder
	metadata    string            // python: METADATA file
}

// Open creates a Store for opts.Root. Nothing is indexed until a query.
func Open(opts Options) (*Store, error) {
	root := opts.Root
	if root == "" {
		root = "."
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("docsctx: root: %w", err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("docsctx: root %s is not a directory", abs)
	}
	return &Store{opts: opts, root: abs, indexes: map[string]*index{}, locks: map[string]*sync.Mutex{}}, nil
}

// Libraries returns the discovered libraries, the local one first.
func (s *Store) Libraries(ctx context.Context) ([]Library, error) {
	infos, err := s.discover(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make([]Library, len(infos))
	for i, li := range infos {
		out[i] = s.public(li)
	}
	return out, nil
}

// public returns the Library with the snippet count of its current index.
func (s *Store) public(li *libInfo) Library {
	l := li.Library
	l.Versions = append([]string(nil), li.Versions...)
	s.mu.Lock()
	if ix := s.indexes[li.ID+"@current"]; ix != nil {
		l.Snippets = len(ix.entries)
	}
	s.mu.Unlock()
	return l
}

// Resolve fuzzy-ranks libraries against name (exact > prefix > substring >
// token overlap, then by snippet count) and returns at most limit (default 10).
func (s *Store) Resolve(ctx context.Context, name string, limit int) ([]Library, error) {
	libs, err := s.Libraries(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 10
	}
	type cand struct {
		lib   Library
		score float64
	}
	var cands []cand
	for _, l := range libs {
		if sc := matchScore(name, l); sc > 0 {
			cands = append(cands, cand{l, sc})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].lib.Snippets != cands[j].lib.Snippets {
			return cands[i].lib.Snippets > cands[j].lib.Snippets
		}
		return cands[i].lib.ID < cands[j].lib.ID
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]Library, len(cands))
	for i, c := range cands {
		out[i] = c.lib
	}
	return out, nil
}

// matchScore: 4 exact, 3 prefix, 2 substring, 1..2 token overlap, 0 none.
func matchScore(q string, l Library) float64 {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return 0.5
	}
	id := strings.ToLower(l.ID)
	keys := []string{id, strings.ToLower(l.Name), id[strings.LastIndex(id, "/")+1:]}
	if i := strings.Index(id[1:], "/"); i >= 0 {
		keys = append(keys, id[i+2:]) // ID without the kind prefix
	}
	best := 0.0
	for _, k := range keys {
		switch {
		case k == q || k == "/"+strings.TrimPrefix(q, "/"):
			best = max(best, 4)
		case strings.HasPrefix(k, q):
			best = max(best, 3)
		case strings.Contains(k, q):
			best = max(best, 2)
		}
	}
	if best > 0 {
		return best
	}
	qt := uniq(tokenize(q))
	if len(qt) == 0 {
		return 0
	}
	have := map[string]bool{}
	for _, t := range tokenize(l.ID + " " + l.Name + " " + l.Description) {
		have[t] = true
	}
	hit := 0
	for _, t := range qt {
		if have[t] {
			hit++
		}
	}
	if hit == 0 {
		return 0
	}
	return 1 + float64(hit)/float64(len(qt))
}

// lookup finds a library by ID, falling back to a confident name match.
func (s *Store) lookup(ctx context.Context, id string) (*libInfo, error) {
	infos, err := s.discover(ctx, false)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(id) == "" {
		if len(infos) > 0 {
			return infos[0], nil
		}
		return nil, errors.New("docsctx: no libraries")
	}
	for _, li := range infos {
		if strings.EqualFold(li.ID, id) {
			return li, nil
		}
	}
	var best *libInfo
	bestScore := 0.0
	for _, li := range infos {
		if sc := matchScore(id, li.Library); sc > bestScore {
			best, bestScore = li, sc
		}
	}
	if best != nil && bestScore >= 3 {
		return best, nil
	}
	return nil, fmt.Errorf("docsctx: unknown library %q (use Resolve to find library IDs)", id)
}

// Reindex rebuilds the current-version index of a library ("" = local),
// ignoring any cached copy, and returns it with its snippet count.
func (s *Store) Reindex(ctx context.Context, libraryID string) (Library, error) {
	if _, err := s.discover(ctx, true); err != nil {
		return Library{}, err
	}
	li, err := s.lookup(ctx, libraryID)
	if err != nil {
		return Library{}, err
	}
	v, err := s.resolveVersion(ctx, li, "")
	if err != nil {
		return Library{}, err
	}
	if _, err := s.getIndex(ctx, li, v, true); err != nil {
		return Library{}, err
	}
	return s.public(li), nil
}

// Query retrieves the best snippets for q within its token budget.
func (s *Store) Query(ctx context.Context, q QueryOptions) (*Result, error) {
	li, err := s.lookup(ctx, q.LibraryID)
	if err != nil {
		return nil, err
	}
	v, err := s.resolveVersion(ctx, li, q.Version)
	if err != nil {
		return nil, err
	}
	ix, err := s.getIndex(ctx, li, v, false)
	if err != nil {
		return nil, err
	}
	budget := q.Tokens
	if budget == 0 {
		budget = defaultTokens
	}
	budget = min(max(budget, minTokens), maxTokens)

	ranked, ranking := s.rank(ctx, ix, q.Query, li.lang)
	var rules []string
	if li.manifest != nil {
		rules = li.manifest.Rules
	}
	text, picked := render(ranked, rules, li.ID, budget)
	lib := s.public(li)
	if v.key != "current" {
		lib.Snippets = len(ix.entries)
	}
	return &Result{Library: lib, Version: v.label, Snippets: picked, Text: text, TokensUsed: estimateTokens(text), Ranking: ranking}, nil
}

// keyLock returns the per-index build lock.
func (s *Store) keyLock(key string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.locks[key]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[key] = l
	}
	return l
}

// getIndex returns the index for li at v, loading or building it as needed.
func (s *Store) getIndex(ctx context.Context, li *libInfo, v version, force bool) (*index, error) {
	key := li.ID + "@" + v.key
	lk := s.keyLock(key)
	lk.Lock()
	defer lk.Unlock()

	s.mu.Lock()
	ix := s.indexes[key]
	s.mu.Unlock()
	if ix != nil && !force && (v.immutable || time.Since(time.Unix(0, ix.checked.Load())) < recheckEvery) {
		return ix, nil
	}
	src, err := s.source(ctx, li, v)
	if err != nil {
		return nil, err
	}
	if ix != nil && !force && ix.fingerprint == src.fingerprint {
		ix.checked.Store(time.Now().UnixNano())
		return ix, nil
	}
	if !force {
		ix = s.loadCache(key, src.fingerprint)
		if ix != nil && s.opts.Embedder != nil && len(ix.vectors) != len(ix.entries) {
			ix.vectors = s.embedEntries(ctx, ix.entries)
			s.saveCache(key, ix)
		}
	} else {
		ix = nil
	}
	if ix == nil {
		ix, err = s.build(ctx, li, v, src)
		if err != nil {
			return nil, err
		}
		s.saveCache(key, ix)
	}
	ix.checked.Store(time.Now().UnixNano())
	s.mu.Lock()
	s.indexes[key] = ix
	s.mu.Unlock()
	return ix, nil
}

// build reads and parses every source file into an index.
func (s *Store) build(ctx context.Context, li *libInfo, v version, src *source) (*index, error) {
	s.builds.Add(1)
	files, err := src.read(ctx)
	if err != nil {
		return nil, err
	}
	var entries []entry
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, e := range parseFile(f, docTitle(f.rel, li.Name)) {
			e.Library, e.Version = li.ID, v.label
			entries = append(entries, e)
		}
	}
	if s.opts.Enricher != nil {
		s.enrich(ctx, entries)
	}
	for i := range entries {
		entries[i].Tokens = estimateTokens(formatSnippet(entries[i].Snippet, li.ID, entries[i].Code))
	}
	if err := ctx.Err(); err != nil {
		return nil, err // don't cache a half-enriched index
	}
	ix := &index{fingerprint: src.fingerprint, entries: entries}
	if s.opts.Embedder != nil {
		ix.vectors = s.embedEntries(ctx, entries)
	}
	ix.prepare()
	return ix, nil
}

// enrich runs the Enricher with bounded concurrency, keeping heuristics on error.
func (s *Store) enrich(ctx context.Context, entries []entry) {
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range entries {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(e *entry) {
			defer func() { <-sem; wg.Done() }()
			out, err := s.opts.Enricher.Enrich(ctx, e.Snippet)
			if err != nil {
				return
			}
			if t := strings.TrimSpace(out.Title); t != "" {
				e.Title = t
			}
			if d := strings.TrimSpace(out.Description); d != "" {
				e.Description = truncate(d, 600)
			}
		}(&entries[i])
	}
	wg.Wait()
}

// embedEntries embeds snippets in batches; nil on any failure.
func (s *Store) embedEntries(ctx context.Context, entries []entry) [][]float32 {
	const batch = 64
	vecs := make([][]float32, 0, len(entries))
	for i := 0; i < len(entries); i += batch {
		end := min(i+batch, len(entries))
		texts := make([]string, 0, end-i)
		for _, e := range entries[i:end] {
			texts = append(texts, embedText(e))
		}
		out, err := s.opts.Embedder.Embed(ctx, texts)
		if err != nil || len(out) != len(texts) {
			return nil
		}
		vecs = append(vecs, out...)
	}
	return vecs
}

func embedText(e entry) string {
	var b strings.Builder
	b.WriteString(e.Title + "\n" + e.Description)
	for _, c := range e.Code {
		b.WriteString("\n" + truncate(c.Code, 400))
	}
	return truncate(b.String(), 2000)
}
