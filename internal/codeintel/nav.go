package codeintel

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Location is a definition, reference or call site.
type Location struct {
	Repo       string `json:"repo"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Col        int    `json:"col,omitempty"`
	Text       string `json:"text,omitempty"`
	Symbol     string `json:"symbol,omitempty"` // SCIP symbol, or Container.Name in search mode
	Kind       string `json:"kind,omitempty"`
	Sig        string `json:"sig,omitempty"`
	Role       string `json:"role,omitempty"` // definition, reference, import, write
	Caller     string `json:"caller,omitempty"`
	CallerLine int    `json:"caller_line,omitempty"`
	Precise    bool   `json:"precise"`
	Docs       string `json:"docs,omitempty"`
}

// NavOptions selects a symbol for navigation.
type NavOptions struct {
	Workspace string
	// Symbol is a name ("Serve"), a qualified name ("Server.Serve" or
	// "Server#Serve"), a full SCIP symbol, or a position "path:line[:col]".
	Symbol string
	Kind   string // optional kind filter for definitions (func, type, …)
	Max    int    // default 100
	// AllRepos searches every registered repository for definitions;
	// references and callers always cover every registered repository.
	AllRepos bool
}

// NavResult is the outcome of a navigation query.
type NavResult struct {
	Query     string     `json:"query"`
	Mode      string     `json:"mode"` // "scip", "search" or "scip+search"
	Name      string     `json:"name"`
	Symbols   []string   `json:"symbols,omitempty"` // SCIP symbols resolved
	Locations []Location `json:"locations"`
	Truncated bool       `json:"truncated"`
	Note      string     `json:"note,omitempty"`
}

// Nav returns root's SCIP data, or nil when none was ingested.
func (e *Engine) Nav(ctx context.Context, root string) (*NavIndex, error) {
	root, err := NormalizeRoot(ctx, root)
	if err != nil {
		return nil, err
	}
	path := e.navPath(root)
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil
	}
	e.mu.Lock()
	cached := e.navs[rootKey(root)]
	e.mu.Unlock()
	if cached != nil && !info.ModTime().After(cached.mtime) {
		return cached.nav, nil
	}
	n, err := loadNav(path)
	if err != nil {
		return nil, nil
	}
	n.build()
	e.mu.Lock()
	e.navs[rootKey(root)] = &loadedNav{nav: n, mtime: info.ModTime()}
	e.mu.Unlock()
	return n, nil
}

// IngestSCIP reads .scip files into root's navigation index, replacing what
// was there. Document paths are rebased from the index's project root onto
// the repository root.
func (e *Engine) IngestSCIP(ctx context.Context, root string, files []string) (*NavIndex, error) {
	root, err := NormalizeRoot(ctx, root)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("no .scip files given")
	}
	if _, err := e.register(root, "", nil); err != nil {
		return nil, err
	}
	merged := &NavIndex{Format: navFormat, Symbols: map[string]SymbolInfo{}}
	for _, f := range files {
		abs, err := filepath.Abs(f)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		n, err := ParseSCIP(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if prefix := rebasePrefix(root, n.ProjectRoot); prefix != "" {
			for i := range n.Occurrences {
				n.Occurrences[i].Path = prefix + "/" + n.Occurrences[i].Path
			}
		}
		n.Sources = []string{abs}
		merged.Merge(n)
	}
	merged.Ingested = time.Now().UTC()
	if err := saveNav(e.navPath(root), merged); err != nil {
		return nil, err
	}
	merged.build()
	mtime := time.Now()
	if info, err := os.Stat(e.navPath(root)); err == nil {
		mtime = info.ModTime()
	}
	e.mu.Lock()
	e.navs[rootKey(root)] = &loadedNav{nav: merged, mtime: mtime}
	e.mu.Unlock()
	return merged, nil
}

// rebasePrefix is the slash path of projectRoot (a file:// URI) relative to
// root, or "" when they are the same or unrelated.
func rebasePrefix(root, projectRoot string) string {
	if projectRoot == "" {
		return ""
	}
	p := projectRoot
	if u, err := url.Parse(projectRoot); err == nil && u.Scheme == "file" {
		p = u.Path
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' { // /C:/x on Windows
			p = p[1:]
		}
	}
	rel, err := filepath.Rel(root, filepath.FromSlash(p))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}

// scipFiles finds .scip files kept with a repository.
func scipFiles(root string) []string {
	var out []string
	if info, err := os.Stat(filepath.Join(root, "index.scip")); err == nil && info.Mode().IsRegular() {
		out = append(out, filepath.Join(root, "index.scip"))
	}
	matches, _ := filepath.Glob(filepath.Join(root, ".overkill", "scip", "*.scip"))
	return append(out, matches...)
}

// autoIngestSCIP ingests the repository's .scip files when they are newer
// than the navigation index.
func (e *Engine) autoIngestSCIP(ctx context.Context, root string) []string {
	files := scipFiles(root)
	if len(files) == 0 {
		return nil
	}
	navInfo, err := os.Stat(e.navPath(root))
	fresh := err == nil
	if fresh {
		for _, f := range files {
			if info, err := os.Stat(f); err == nil && info.ModTime().After(navInfo.ModTime()) {
				fresh = false
			}
		}
	}
	if fresh {
		return nil
	}
	if _, err := e.IngestSCIP(ctx, root, files); err != nil {
		return nil
	}
	return files
}

// SCIPIndexer is an external indexer that writes a .scip file.
type SCIPIndexer struct {
	Language string   `json:"language"`
	Binary   string   `json:"binary"`
	Args     []string `json:"args"`
	Marker   string   `json:"marker"` // file whose presence selects it
	Found    bool     `json:"found"`  // binary is on PATH
}

// DetectSCIPIndexers lists the indexers that apply to root and whether each
// binary is installed. Nothing is downloaded.
func DetectSCIPIndexers(root string) []SCIPIndexer {
	candidates := []SCIPIndexer{
		{Language: "go", Binary: "scip-go", Marker: "go.mod"},
		{Language: "typescript", Binary: "scip-typescript", Args: []string{"index"}, Marker: "tsconfig.json"},
		{Language: "javascript", Binary: "scip-typescript", Args: []string{"index", "--infer-tsconfig"}, Marker: "package.json"},
		{Language: "python", Binary: "scip-python", Args: []string{"index", "."}, Marker: "pyproject.toml"},
		{Language: "rust", Binary: "rust-analyzer", Args: []string{"scip", "."}, Marker: "Cargo.toml"},
		{Language: "java", Binary: "scip-java", Args: []string{"index"}, Marker: "pom.xml"},
	}
	var out []SCIPIndexer
	seenTS := false
	for _, c := range candidates {
		if _, err := os.Stat(filepath.Join(root, c.Marker)); err != nil {
			continue
		}
		if c.Binary == "scip-typescript" {
			if seenTS {
				continue
			}
			seenTS = true
		}
		_, err := exec.LookPath(c.Binary)
		c.Found = err == nil
		out = append(out, c)
	}
	return out
}

// RunSCIPIndexers runs every installed indexer for root, writing
// .overkill/scip/<language>.scip, then ingests the results. Indexers that are
// not installed are reported, not fetched.
func (e *Engine) RunSCIPIndexers(ctx context.Context, root string) ([]SCIPIndexer, *NavIndex, error) {
	root, err := NormalizeRoot(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	indexers := DetectSCIPIndexers(root)
	outDir := filepath.Join(root, ".overkill", "scip")
	ran := false
	for _, ix := range indexers {
		if !ix.Found {
			continue
		}
		if err := os.MkdirAll(outDir, 0o750); err != nil {
			return indexers, nil, err
		}
		out := filepath.Join(outDir, ix.Language+".scip")
		args := append(append([]string{}, ix.Args...), "--output", out)
		cmd := exec.CommandContext(ctx, ix.Binary, args...)
		cmd.Dir = root
		hideWindow(cmd)
		if msg, err := cmd.CombinedOutput(); err != nil {
			return indexers, nil, fmt.Errorf("%s: %v: %s", ix.Binary, err, clip(strings.TrimSpace(string(msg)), 800))
		}
		ran = true
	}
	if !ran {
		return indexers, nil, nil
	}
	nav, err := e.IngestSCIP(ctx, root, scipFiles(root))
	return indexers, nav, err
}

var positionRE = regexp.MustCompile(`^(.+?):(\d+)(?::(\d+))?$`)

type target struct {
	name, container string
	scip            []string // resolved SCIP symbols
}

func splitQualified(s string) (container, name string) {
	s = strings.TrimSuffix(strings.TrimSuffix(s, "()"), ".")
	if i := strings.LastIndexAny(s, ".#"); i > 0 && i < len(s)-1 && !strings.Contains(s, " ") {
		return s[:i], s[i+1:]
	}
	return "", s
}

// resolve turns the query into a name and, where SCIP data exists, the
// matching SCIP symbols.
func (e *Engine) resolve(ctx context.Context, opts NavOptions, navs map[string]*NavIndex, wsRoot string) (target, error) {
	q := strings.TrimSpace(opts.Symbol)
	if q == "" {
		return target{}, errors.New("give a symbol name or path:line")
	}
	// A full SCIP symbol.
	if strings.Count(q, " ") >= 4 || strings.HasPrefix(q, "local ") {
		return target{name: SymbolName(q), container: symbolContainer(q), scip: []string{q}}, nil
	}
	// A position.
	if m := positionRE.FindStringSubmatch(q); m != nil && wsRoot != "" {
		rel := filepath.ToSlash(m[1])
		if filepath.IsAbs(m[1]) {
			if r, err := filepath.Rel(wsRoot, m[1]); err == nil {
				rel = filepath.ToSlash(r)
			}
		}
		line, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		if nav := navs[rootKey(wsRoot)]; nav != nil {
			if sym := nav.symbolAt(rel, line, col); sym != "" {
				return target{name: SymbolName(sym), container: symbolContainer(sym), scip: []string{sym}}, nil
			}
		}
		s, err := e.Shard(ctx, wsRoot, true)
		if err != nil {
			return target{}, err
		}
		name, container := s.identAt(rel, line, col)
		if name == "" {
			return target{}, fmt.Errorf("no identifier at %s", q)
		}
		return target{name: name, container: container}, nil
	}
	container, name := splitQualified(q)
	t := target{name: name, container: container}
	for _, nav := range navs {
		for _, sym := range nav.byName[strings.ToLower(name)] {
			if container != "" && !strings.EqualFold(symbolContainer(sym), container) {
				continue
			}
			if SymbolName(sym) != name && !strings.EqualFold(SymbolName(sym), name) {
				continue
			}
			t.scip = append(t.scip, sym)
		}
	}
	// Prefer exact-case symbols when both exist.
	var exact []string
	for _, sym := range t.scip {
		if SymbolName(sym) == name {
			exact = append(exact, sym)
		}
	}
	if len(exact) > 0 {
		t.scip = exact
	}
	t.scip = dedupe(t.scip)
	return t, nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// symbolAt finds the occurrence covering line:col (col 0 = any on the line,
// definitions first).
func (n *NavIndex) symbolAt(rel string, line, col int) string {
	n.build()
	best := ""
	for _, i := range n.byPath[rel] {
		o := n.Occurrences[i]
		if line < o.Line || line > o.EndLine {
			continue
		}
		if col > 0 && (col < o.Col || (o.EndLine == line && col > o.EndCol)) {
			continue
		}
		if best == "" || o.Roles&RoleDefinition != 0 {
			best = o.Symbol
		}
	}
	return best
}

// identAt returns the identifier at line:col, or the definition starting on
// that line when col is 0.
func (s *Shard) identAt(rel string, line, col int) (name, container string) {
	for fid := range s.Files {
		f := &s.Files[fid]
		if f.Path != rel || f.Branches&1 == 0 {
			continue
		}
		if col == 0 {
			for _, sym := range f.Symbols {
				if sym.Line == line {
					return sym.Name, sym.Container
				}
			}
		}
		text := s.lineText(fid, line)
		for _, loc := range identRE.FindAllStringIndex(text, -1) {
			if col == 0 || (col-1 >= loc[0] && col-1 < loc[1]) {
				return text[loc[0]:loc[1]], ""
			}
		}
	}
	return "", ""
}

var identRE = regexp.MustCompile(`[A-Za-z_$][\w$]*`)

// navScope loads the shards and SCIP data navigation needs.
func (e *Engine) navScope(ctx context.Context, opts NavOptions, all bool) (repos []Repo, wsRoot string, navs map[string]*NavIndex, err error) {
	if opts.Workspace != "" {
		if wsRoot, err = NormalizeRoot(ctx, opts.Workspace); err != nil {
			return nil, "", nil, err
		}
		if _, err = e.register(wsRoot, "", nil); err != nil {
			return nil, "", nil, err
		}
	}
	registered, err := e.Repos()
	if err != nil {
		return nil, "", nil, err
	}
	for _, r := range registered {
		if all || wsRoot == "" || rootKey(r.Root) == rootKey(wsRoot) {
			repos = append(repos, r)
		}
	}
	sort.SliceStable(repos, func(i, j int) bool {
		return rootKey(repos[i].Root) == rootKey(wsRoot) && rootKey(repos[j].Root) != rootKey(wsRoot)
	})
	navs = map[string]*NavIndex{}
	for _, r := range repos {
		if n, _ := e.Nav(ctx, r.Root); n != nil {
			n.build()
			navs[rootKey(r.Root)] = n
		}
	}
	return repos, wsRoot, navs, nil
}

func (o *NavOptions) max() int {
	if o.Max <= 0 {
		return 100
	}
	return min(o.Max, 2000)
}

func roleOf(r int32) string {
	switch {
	case r&RoleDefinition != 0:
		return "definition"
	case r&RoleImport != 0:
		return "import"
	case r&RoleWriteAccess != 0:
		return "write"
	}
	return "reference"
}

// scipMatches returns the occurrences of the target symbols in nav, also
// matching the same symbol at another package version (cross-repo callers
// built against an older release).
func (n *NavIndex) scipMatches(symbols []string) []int {
	var out []int
	seen := map[string]bool{}
	for _, sym := range symbols {
		for _, s := range append([]string{sym}, n.byNoVer[symbolWithoutVersion(sym)]...) {
			if seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, n.bySymbol[s]...)
		}
	}
	return out
}

func (e *Engine) lineFor(ctx context.Context, root, rel string, line int) string {
	s, err := e.Shard(ctx, root, false)
	if err != nil {
		return ""
	}
	for fid := range s.Files {
		if s.Files[fid].Path == rel && s.Files[fid].Branches&1 != 0 {
			return strings.TrimSpace(s.lineText(fid, line))
		}
	}
	return ""
}

// Definitions finds where a symbol is defined.
func (e *Engine) Definitions(ctx context.Context, opts NavOptions) (*NavResult, error) {
	repos, wsRoot, navs, err := e.navScope(ctx, opts, opts.AllRepos)
	if err != nil {
		return nil, err
	}
	t, err := e.resolve(ctx, opts, navs, wsRoot)
	if err != nil {
		return nil, err
	}
	res := &NavResult{Query: opts.Symbol, Name: t.name, Symbols: t.scip, Locations: []Location{}}
	if len(t.scip) > 0 {
		res.Mode = "scip"
		for _, r := range repos {
			nav := navs[rootKey(r.Root)]
			if nav == nil {
				continue
			}
			for _, i := range nav.scipMatches(t.scip) {
				o := nav.Occurrences[i]
				if o.Roles&RoleDefinition == 0 {
					continue
				}
				info := nav.Symbols[o.Symbol]
				loc := Location{Repo: r.Name, Path: o.Path, Line: o.Line, Col: o.Col, Symbol: o.Symbol, Role: "definition", Precise: true,
					Text: e.lineFor(ctx, r.Root, o.Path, o.Line), Docs: clip(strings.Join(info.Documentation, "\n"), 600)}
				res.Locations = append(res.Locations, loc)
			}
		}
		if len(res.Locations) > 0 {
			return trimNav(res, opts.max()), nil
		}
		// External symbols with no definition indexed: fall through to search.
		res.Mode = "scip+search"
	}
	if res.Mode == "" {
		res.Mode = "search"
	}
	for _, r := range repos {
		s, err := e.Shard(ctx, r.Root, true)
		if err != nil {
			return nil, err
		}
		var exact, folded []Location
		for _, ref := range s.symbols()[strings.ToLower(t.name)] {
			f := &s.Files[ref.file]
			sym := f.Symbols[ref.sym]
			if f.Branches&1 == 0 || (opts.Kind != "" && !strings.EqualFold(sym.Kind, opts.Kind)) {
				continue
			}
			if t.container != "" && !strings.EqualFold(sym.Container, t.container) {
				continue
			}
			loc := Location{Repo: r.Name, Path: f.Path, Line: sym.Line, Symbol: sym.FullName(), Kind: sym.Kind, Sig: sym.Sig, Role: "definition",
				Text: strings.TrimSpace(s.lineText(ref.file, sym.Line))}
			if sym.Name == t.name {
				exact = append(exact, loc)
			} else {
				folded = append(folded, loc)
			}
		}
		rank := func(ls []Location) {
			sort.SliceStable(ls, func(i, j int) bool {
				ti, tj := isTestPath(ls[i].Path), isTestPath(ls[j].Path)
				if ti != tj {
					return !ti
				}
				return kindRank(ls[i].Kind) < kindRank(ls[j].Kind)
			})
		}
		rank(exact)
		rank(folded)
		res.Locations = append(res.Locations, exact...)
		res.Locations = append(res.Locations, folded...)
	}
	if len(res.Locations) == 0 {
		res.Note = fmt.Sprintf("no definition of %q found; try code_search", t.name)
	}
	return trimNav(res, opts.max()), nil
}

func kindRank(k string) int {
	switch k {
	case "func", "method", "type", "struct", "interface", "class", "trait", "enum":
		return 0
	case "const", "var":
		return 1
	case "field":
		return 3
	}
	return 2
}

func trimNav(r *NavResult, n int) *NavResult {
	if len(r.Locations) > n {
		r.Locations = r.Locations[:n]
		r.Truncated = true
	}
	return r
}

// References finds every use of a symbol across all registered repositories.
func (e *Engine) References(ctx context.Context, opts NavOptions) (*NavResult, error) {
	return e.references(ctx, opts, false)
}

// Callers is References grouped by the enclosing definition of each use:
// the blast radius of changing the symbol.
func (e *Engine) Callers(ctx context.Context, opts NavOptions) (*NavResult, error) {
	return e.references(ctx, opts, true)
}

func (e *Engine) references(ctx context.Context, opts NavOptions, callers bool) (*NavResult, error) {
	repos, wsRoot, navs, err := e.navScope(ctx, opts, true)
	if err != nil {
		return nil, err
	}
	t, err := e.resolve(ctx, opts, navs, wsRoot)
	if err != nil {
		return nil, err
	}
	res := &NavResult{Query: opts.Symbol, Name: t.name, Symbols: t.scip, Locations: []Location{}}
	preciseRepos := map[string]bool{}
	if len(t.scip) > 0 {
		res.Mode = "scip"
		for _, r := range repos {
			nav := navs[rootKey(r.Root)]
			if nav == nil {
				continue
			}
			preciseRepos[rootKey(r.Root)] = true
			for _, i := range nav.scipMatches(t.scip) {
				o := nav.Occurrences[i]
				if o.Roles&RoleDefinition != 0 {
					continue
				}
				loc := Location{Repo: r.Name, Path: o.Path, Line: o.Line, Col: o.Col, Symbol: o.Symbol, Role: roleOf(o.Roles), Precise: true,
					Text: e.lineFor(ctx, r.Root, o.Path, o.Line)}
				if callers {
					if loc.Role == "import" {
						continue
					}
					loc.Caller, loc.CallerLine = e.callerOf(ctx, r.Root, nav, o)
				}
				res.Locations = append(res.Locations, loc)
			}
		}
	}
	// Repositories without SCIP data fall back to a word search for the name.
	searched := false
	for _, r := range repos {
		if preciseRepos[rootKey(r.Root)] {
			continue
		}
		s, err := e.Shard(ctx, r.Root, true)
		if err != nil {
			return nil, err
		}
		searched = true
		res.Locations = append(res.Locations, s.wordRefs(t, r.Name, callers, opts.max()+1)...)
	}
	switch {
	case res.Mode == "scip" && searched:
		res.Mode = "scip+search"
	case res.Mode == "":
		res.Mode = "search"
	}
	if searched {
		res.Note = "search-based results match the name as a whole word and may include unrelated symbols with the same name; ingest a SCIP index for precise results"
	}
	sort.SliceStable(res.Locations, func(i, j int) bool {
		a, b := res.Locations[i], res.Locations[j]
		if (a.Repo == "") != (b.Repo == "") || a.Repo != b.Repo {
			return repoOrder(repos, a.Repo) < repoOrder(repos, b.Repo)
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Line < b.Line
	})
	return trimNav(res, opts.max()), nil
}

func repoOrder(repos []Repo, name string) int {
	for i, r := range repos {
		if r.Name == name {
			return i
		}
	}
	return len(repos)
}

// callerOf names the definition enclosing a SCIP occurrence: the innermost
// definition whose enclosing range (emitted by newer indexers) covers it,
// else the file's own symbols.
func (e *Engine) callerOf(ctx context.Context, root string, nav *NavIndex, o Occurrence) (string, int) {
	best := -1
	for _, i := range nav.byPath[o.Path] {
		d := nav.Occurrences[i]
		if d.Roles&RoleDefinition == 0 || d.EncStart == 0 || d.Symbol == o.Symbol || o.Line < d.EncStart || o.Line > d.EncEnd {
			continue
		}
		if best < 0 || d.EncStart >= nav.Occurrences[best].EncStart {
			best = i
		}
	}
	if best >= 0 {
		d := nav.Occurrences[best]
		name := SymbolName(d.Symbol)
		if c := symbolContainer(d.Symbol); c != "" {
			name = c + "." + name
		}
		return name, d.Line
	}
	s, err := e.Shard(ctx, root, false)
	if err != nil {
		return "", 0
	}
	for fid := range s.Files {
		if s.Files[fid].Path == o.Path && s.Files[fid].Branches&1 != 0 {
			if sym, ok := enclosing(s.Files[fid].Symbols, o.Line); ok {
				return sym.FullName(), sym.Line
			}
		}
	}
	return "", 0
}

// wordRefs is search-based find-references: whole-word, case-sensitive
// occurrences of the name, minus its definitions and comment lines.
func (s *Shard) wordRefs(t target, repo string, callers bool, limit int) []Location {
	if t.name == "" {
		return nil
	}
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(t.name) + `\b`)
	var out []Location
	for _, fid := range s.candidateFiles(t.name) {
		f := &s.Files[fid]
		if f.Branches&1 == 0 || (callers && !codeLangs[f.Lang]) {
			continue
		}
		defLines := map[int]bool{}
		for _, sym := range f.Symbols {
			if sym.Name == t.name {
				defLines[sym.Line] = true
			}
		}
		last := -1
		for _, loc := range re.FindAllIndex(f.Content, -1) {
			line, ls, le := s.lineAt(fid, loc[0])
			if line == last || defLines[line] {
				continue
			}
			last = line
			text := strings.TrimSpace(string(f.Content[ls:le]))
			if isCommentLine(text) {
				continue
			}
			l := Location{Repo: repo, Path: f.Path, Line: line, Col: loc[0] - ls + 1, Text: clip(text, 300), Role: "reference"}
			if strings.HasPrefix(text, "import ") || strings.HasPrefix(text, "from ") || strings.Contains(text, "require(") {
				l.Role = "import"
				if callers {
					continue
				}
			}
			if callers {
				if sym, ok := enclosing(f.Symbols, line); ok {
					l.Caller, l.CallerLine = sym.FullName(), sym.Line
				}
			}
			out = append(out, l)
			if len(out) >= limit {
				return out
			}
		}
	}
	return out
}

func (s *Shard) candidateFiles(lit string) []int {
	starts := s.literalStarts(lit)
	var out []int
	if starts == nil {
		for i := range s.Files {
			out = append(out, i)
		}
		return out
	}
	for f := range starts {
		out = append(out, f)
	}
	sort.Ints(out)
	return out
}

// codeLangs are languages whose mentions can be call sites; docs and data
// files are left out of callers.
var codeLangs = map[string]bool{"go": true, "javascript": true, "typescript": true, "python": true, "rust": true, "java": true, "kotlin": true,
	"c": true, "cpp": true, "csharp": true, "ruby": true, "php": true, "swift": true, "shell": true, "powershell": true, "html": true}

func isCommentLine(t string) bool {
	return strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "--")
}
