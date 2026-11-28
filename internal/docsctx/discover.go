package docsctx

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxFileSize  = 1 << 20
	maxFiles     = 5000
	cacheFormat  = 1
	readmeMaxLen = 300
)

// manifest is the context7.json / .overkill/docs.json shape.
type manifest struct {
	ProjectTitle     string   `json:"projectTitle"`
	Description      string   `json:"description"`
	Folders          []string `json:"folders"`
	ExcludeFolders   []string `json:"excludeFolders"`
	ExcludeFiles     []string `json:"excludeFiles"`
	Rules            []string `json:"rules"`
	PreviousVersions []struct {
		Tag string `json:"tag"`
	} `json:"previousVersions"`
}

var manifestNames = []string{"context7.json", ".overkill/docs.json"}

func parseManifest(data []byte) *manifest {
	var m manifest
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	return &m
}

func loadManifest(dir string) *manifest {
	for _, n := range manifestNames {
		if data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(n))); err == nil {
			if m := parseManifest(data); m != nil {
				return m
			}
		}
	}
	return nil
}

func normPattern(p string) string {
	p = strings.TrimSpace(filepath.ToSlash(p))
	p = strings.TrimPrefix(p, "./")
	return strings.Trim(p, "/")
}

func hasGlob(p string) bool { return strings.ContainsAny(p, "*?[") }

// matchGlob matches a slash path against a pattern where "**" spans segments.
func matchGlob(pattern, name string) bool {
	return matchSegs(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegs(p, n []string) bool {
	for len(p) > 0 {
		if p[0] == "**" {
			p = p[1:]
			if len(p) == 0 {
				return true
			}
			for i := 0; i <= len(n); i++ {
				if matchSegs(p, n[i:]) {
					return true
				}
			}
			return false
		}
		if len(n) == 0 {
			return false
		}
		if ok, err := path.Match(p[0], n[0]); err != nil || !ok {
			return false
		}
		p, n = p[1:], n[1:]
	}
	return len(n) == 0
}

// dirExcluded reports whether the slash directory rel is excluded.
func (m *manifest) dirExcluded(rel string) bool {
	if m == nil {
		return false
	}
	for _, p := range m.ExcludeFolders {
		p = normPattern(p)
		switch {
		case p == "":
		case !strings.Contains(p, "/") && !hasGlob(p):
			if slicesContains(strings.Split(rel, "/"), p) {
				return true
			}
		case hasGlob(p):
			if matchGlob(p, rel) || matchGlob(p+"/**", rel) {
				return true
			}
		case rel == p || strings.HasPrefix(rel, p+"/"):
			return true
		}
	}
	return false
}

// inFolders reports whether the file rel lies under a manifest folder.
func (m *manifest) inFolders(rel string) bool {
	if m == nil || len(m.Folders) == 0 {
		return true
	}
	for _, f := range m.Folders {
		f = normPattern(f)
		if f == "" {
			return true
		}
		if hasGlob(f) {
			if matchGlob(f+"/**", rel) || matchGlob(f, rel) {
				return true
			}
		} else if strings.HasPrefix(rel, f+"/") || rel == f {
			return true
		}
	}
	return false
}

// mayContain reports whether directory rel can hold files under a folder.
func (m *manifest) mayContain(rel string) bool {
	if m == nil || len(m.Folders) == 0 {
		return true
	}
	for _, f := range m.Folders {
		f = normPattern(f)
		if f == "" || hasGlob(f) || strings.HasPrefix(f, rel+"/") || f == rel || strings.HasPrefix(rel, f+"/") {
			return true
		}
	}
	return false
}

// allowed applies default and manifest rules to a file path (slash, relative).
func (m *manifest) allowed(rel string) bool {
	parts := strings.Split(rel, "/")
	for i, seg := range parts[:len(parts)-1] {
		if skipDir(seg) || m.dirExcluded(strings.Join(parts[:i+1], "/")) {
			return false
		}
	}
	if !m.inFolders(rel) || docKind(rel) == "" {
		return false
	}
	if m != nil {
		base := parts[len(parts)-1]
		for _, p := range m.ExcludeFiles {
			p = normPattern(p)
			if p == "" {
				continue
			}
			if strings.Contains(p, "/") {
				if matchGlob(p, rel) {
					return false
				}
			} else if ok, _ := path.Match(p, base); ok {
				return false
			}
		}
	}
	return true
}

func skipDir(name string) bool {
	switch strings.ToLower(name) {
	case "node_modules", "vendor", ".git", "dist", "build", "out", "target", "testdata", "__pycache__", "site-packages":
		return true
	}
	return strings.HasPrefix(name, ".")
}

// docKind classifies a file by name; "" means not a doc candidate.
func docKind(rel string) string {
	base := strings.ToLower(path.Base(rel))
	if strings.HasPrefix(base, "changelog") {
		return ""
	}
	switch base {
	case "llms.txt", "llms-full.txt":
		return "md"
	case "package.json", "package-lock.json", "composer.json", "context7.json", "docs.json", "pnpm-lock.yaml", "tsconfig.json":
		return ""
	}
	switch path.Ext(base) {
	case ".md", ".markdown":
		return "md"
	case ".mdx":
		return "mdx"
	case ".rst":
		return "rst"
	case ".txt":
		return "txt"
	case ".ipynb":
		return "ipynb"
	case ".yaml", ".yml", ".json":
		return "openapi"
	}
	return ""
}

func slicesContains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// discover finds libraries once (or again when refresh is set).
func (s *Store) discover(ctx context.Context, refresh bool) ([]*libInfo, error) {
	s.discoverMu.Lock()
	defer s.discoverMu.Unlock()
	s.mu.Lock()
	libs := s.libs
	s.mu.Unlock()
	if libs != nil && !refresh {
		return libs, nil
	}
	libs = []*libInfo{s.discoverLocal(ctx)}
	if s.opts.IncludeDeps {
		seen := map[string]bool{libs[0].ID: true}
		add := func(li *libInfo) {
			if li != nil && !seen[li.ID] {
				seen[li.ID] = true
				libs = append(libs, li)
			}
		}
		for _, li := range s.discoverGo() {
			add(li)
		}
		for _, li := range s.discoverNPM() {
			add(li)
		}
		for _, li := range s.discoverPython() {
			add(li)
		}
	}
	s.mu.Lock()
	s.libs = libs
	s.mu.Unlock()
	return libs, nil
}

func (s *Store) discoverLocal(ctx context.Context) *libInfo {
	root := s.root
	m := loadManifest(root)
	base := filepath.Base(root)
	li := &libInfo{manifest: m, lang: detectLang(root)}
	li.ID = "/local/" + slug(base)
	li.Name, li.Kind, li.Source = base, "local", root
	if m != nil {
		if m.ProjectTitle != "" {
			li.Name = m.ProjectTitle
		}
		li.Description = m.Description
		for _, v := range m.PreviousVersions {
			if t := strings.TrimSpace(v.Tag); t != "" {
				li.Versions = append(li.Versions, t)
			}
		}
	}
	if li.Description == "" {
		li.Description = readmeParagraph(root)
	}
	if out, err := runGit(ctx, root, nil, "rev-parse", "--is-inside-work-tree"); err == nil && strings.TrimSpace(string(out)) == "true" {
		li.git = true
		if out, err := runGit(ctx, root, nil, "describe", "--tags", "--always"); err == nil {
			li.Version = strings.TrimSpace(string(out))
		}
	}
	if li.Version == "" {
		var pkg struct{ Version string }
		if data, err := os.ReadFile(filepath.Join(root, "package.json")); err == nil && json.Unmarshal(data, &pkg) == nil {
			li.Version = pkg.Version
		}
	}
	return li
}

func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return '-'
		}
		return r
	}, s)
}

func detectLang(dir string) string {
	exists := func(n string) bool { _, err := os.Stat(filepath.Join(dir, n)); return err == nil }
	switch {
	case exists("go.mod"):
		return "go"
	case exists("package.json"):
		return "javascript"
	case exists("pyproject.toml"), exists("setup.py"), exists("requirements.txt"):
		return "python"
	case exists("Cargo.toml"):
		return "rust"
	}
	return ""
}

// readmeParagraph returns the first prose paragraph of a README in dir.
func readmeParagraph(dir string) string {
	for _, n := range []string{"README.md", "readme.md", "Readme.md", "README.markdown", "README.rst", "README.txt", "README"} {
		data, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		if len(data) > 64<<10 {
			data = data[:64<<10]
		}
		kind := "md"
		if strings.HasSuffix(strings.ToLower(n), ".rst") {
			kind = "rst"
		}
		for _, sec := range parseSections(kind, normalizeNewlines(string(data)), "") {
			for _, p := range sec.prose {
				if p = cleanInline(p); len(p) > 20 {
					return truncate(p, readmeMaxLen)
				}
			}
		}
	}
	return ""
}

// ---- Go modules ----

type goReq struct{ path, version string }

// parseGoMod returns direct requirements with replacements applied (a local
// replacement has version "" and an absolute or relative path).
func parseGoMod(data []byte) (reqs []goReq, replace map[string]goReq) {
	replace = map[string]goReq{}
	block := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		indirect := strings.Contains(line, "// indirect")
		if i := strings.Index(line, "//"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		if line == ")" {
			block = ""
			continue
		}
		f := strings.Fields(line)
		verb := block
		if block == "" {
			verb, f = f[0], f[1:]
			if len(f) == 1 && f[0] == "(" {
				block = verb
				continue
			}
		}
		for i := range f {
			if u, err := strconv.Unquote(f[i]); err == nil {
				f[i] = u
			}
		}
		switch verb {
		case "require":
			if len(f) >= 2 && !indirect {
				reqs = append(reqs, goReq{f[0], f[1]})
			}
		case "replace":
			arrow := slicesIndex(f, "=>")
			if arrow < 1 || arrow+1 >= len(f) {
				continue
			}
			to := goReq{path: f[arrow+1]}
			if arrow+2 < len(f) {
				to.version = f[arrow+2]
			}
			replace[f[0]] = to
		}
	}
	return reqs, replace
}

func slicesIndex(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	return -1
}

// escapeModule applies Go module-cache case escaping ("A" -> "!a").
func escapeModule(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsUpper(r) {
			b.WriteByte('!')
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

func unescapeModule(s string) string {
	var b strings.Builder
	up := false
	for _, r := range s {
		if r == '!' {
			up = true
			continue
		}
		if up {
			r, up = unicode.ToUpper(r), false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *Store) modCache() string {
	if s.opts.GoModCache != "" {
		return s.opts.GoModCache
	}
	if v := os.Getenv("GOMODCACHE"); v != "" {
		return v
	}
	if gp := filepath.SplitList(os.Getenv("GOPATH")); len(gp) > 0 && gp[0] != "" {
		return filepath.Join(gp[0], "pkg", "mod")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "go", "pkg", "mod")
	}
	return ""
}

func (s *Store) discoverGo() []*libInfo {
	data, err := os.ReadFile(filepath.Join(s.root, "go.mod"))
	if err != nil {
		return nil
	}
	reqs, repl := parseGoMod(data)
	cache := s.modCache()
	var out []*libInfo
	for _, r := range reqs {
		dir, ver := "", r.version
		if to, ok := repl[r.path]; ok {
			if to.version == "" { // local directory replacement
				dir = to.path
				if !filepath.IsAbs(dir) {
					dir = filepath.Join(s.root, filepath.FromSlash(dir))
				}
				ver = ""
			} else {
				r, ver = goReq{to.path, to.version}, to.version
			}
		}
		if dir == "" {
			if cache == "" {
				continue
			}
			dir = filepath.Join(cache, filepath.FromSlash(escapeModule(r.path)+"@"+escapeModule(ver)))
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		li := &libInfo{lang: "go", manifest: loadManifest(dir), versionDirs: map[string]string{}}
		li.ID, li.Name, li.Version, li.Source, li.Kind = "/go/"+r.path, r.path, ver, dir, "go"
		li.Description = readmeParagraph(dir)
		if li.manifest != nil && li.manifest.Description != "" {
			li.Description = li.manifest.Description
		}
		if ver != "" { // other cached versions of the same module
			parent, prefix := filepath.Split(filepath.Join(cache, filepath.FromSlash(escapeModule(r.path))))
			if ents, err := os.ReadDir(parent); err == nil {
				for _, e := range ents {
					if v, ok := strings.CutPrefix(e.Name(), prefix+"@"); ok && e.IsDir() && unescapeModule(v) != ver {
						v = unescapeModule(v)
						li.Versions = append(li.Versions, v)
						li.versionDirs[v] = filepath.Join(parent, e.Name())
					}
				}
			}
		}
		out = append(out, li)
	}
	return out
}

// ---- npm ----

func (s *Store) discoverNPM() []*libInfo {
	data, err := os.ReadFile(filepath.Join(s.root, "package.json"))
	if err != nil {
		return nil
	}
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return nil
	}
	names := map[string]bool{}
	for n := range pkg.Dependencies {
		names[n] = true
	}
	for n := range pkg.DevDependencies {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	var out []*libInfo
	for _, n := range sorted {
		if strings.Contains(n, "..") {
			continue
		}
		dir := filepath.Join(s.root, "node_modules", filepath.FromSlash(n))
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		var meta struct{ Version, Description string }
		if b, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
			_ = json.Unmarshal(b, &meta)
		}
		li := &libInfo{lang: "javascript", manifest: loadManifest(dir)}
		li.ID, li.Name, li.Version, li.Source, li.Kind = "/npm/"+n, n, meta.Version, dir, "npm"
		li.Description = meta.Description
		if li.Description == "" {
			li.Description = readmeParagraph(dir)
		}
		out = append(out, li)
	}
	return out
}

// ---- Python ----

func (s *Store) discoverPython() []*libInfo {
	var sites []string
	for _, venv := range []string{".venv", "venv"} {
		base := filepath.Join(s.root, venv)
		sites = append(sites, filepath.Join(base, "Lib", "site-packages"))
		if m, _ := filepath.Glob(filepath.Join(base, "lib", "python*", "site-packages")); len(m) > 0 {
			sites = append(sites, m...)
		}
	}
	var out []*libInfo
	for _, site := range sites {
		infos, _ := filepath.Glob(filepath.Join(site, "*.dist-info"))
		sort.Strings(infos)
		for _, di := range infos {
			meta := filepath.Join(di, "METADATA")
			data, err := os.ReadFile(meta)
			if err != nil {
				continue
			}
			h, _ := parseMetadata(data)
			name := h["name"]
			if name == "" {
				continue
			}
			li := &libInfo{lang: "python", metadata: meta}
			li.ID, li.Name, li.Version, li.Source, li.Kind = "/python/"+pep503(name), name, h["version"], di, "python"
			li.Description = h["summary"]
			out = append(out, li)
		}
	}
	return out
}

func pep503(n string) string {
	n = strings.ToLower(n)
	var b strings.Builder
	dash := false
	for _, r := range n {
		if r == '-' || r == '_' || r == '.' {
			if !dash {
				b.WriteByte('-')
			}
			dash = true
			continue
		}
		dash = false
		b.WriteRune(r)
	}
	return b.String()
}

// parseMetadata splits a dist-info METADATA file into lowercase headers and
// the long-description body.
func parseMetadata(data []byte) (map[string]string, string) {
	text := normalizeNewlines(string(data))
	h := map[string]string{}
	head, body, _ := strings.Cut(text, "\n\n")
	last := ""
	for _, ln := range strings.Split(head, "\n") {
		if (strings.HasPrefix(ln, " ") || strings.HasPrefix(ln, "\t")) && last != "" {
			h[last] += "\n" + strings.TrimPrefix(strings.TrimLeft(ln, " \t"), "|")
			continue
		}
		k, v, ok := strings.Cut(ln, ":")
		if !ok {
			continue
		}
		last = strings.ToLower(strings.TrimSpace(k))
		if _, dup := h[last]; !dup {
			h[last] = strings.TrimSpace(v)
		}
	}
	if strings.TrimSpace(body) == "" {
		body = h["description"]
	}
	return h, body
}

// ---- versions and sources ----

// version is a resolved query version.
type version struct {
	label     string // reported version
	key       string // index key: "current", a module version or "git:<tag>"
	dir       string // folder to scan (non-git)
	commit    string // git commit to read docs from
	immutable bool
}

func (s *Store) resolveVersion(ctx context.Context, li *libInfo, v string) (version, error) {
	v = strings.TrimSpace(v)
	if v == "" || v == li.Version || v == "current" || v == "latest" {
		return version{label: li.Version, key: "current", dir: li.Source, immutable: li.Kind == "go" && li.Version != ""}, nil
	}
	if dir, ok := li.versionDirs[v]; ok {
		return version{label: v, key: v, dir: dir, immutable: true}, nil
	}
	if li.git && !strings.HasPrefix(v, "-") && !strings.ContainsAny(v, " \t\n:") {
		if out, err := runGit(ctx, li.Source, nil, "rev-parse", "--verify", "--quiet", v+"^{commit}"); err == nil {
			return version{label: v, key: "git:" + v, commit: strings.TrimSpace(string(out)), immutable: true}, nil
		}
	}
	return version{}, fmt.Errorf("docsctx: %s has no version %q (available: %s)", li.ID, v, strings.Join(append([]string{li.Version}, li.Versions...), ", "))
}

// docFile is one readable doc.
type docFile struct {
	rel  string // slash path relative to the library source
	kind string
	data []byte
}

// source is the file listing of one library version plus a lazy reader.
type source struct {
	fingerprint string
	read        func(ctx context.Context) ([]docFile, error)
}

func (s *Store) fingerprintFlags() string {
	return fmt.Sprintf("format=%d enrich=%t\n", cacheFormat, s.opts.Enricher != nil)
}

func (s *Store) source(ctx context.Context, li *libInfo, v version) (*source, error) {
	h := sha256.New()
	io.WriteString(h, s.fingerprintFlags())
	if li.metadata != "" { // python: the METADATA long description is the doc
		st, err := os.Stat(li.metadata)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(h, "%d %d\n", st.Size(), st.ModTime().UnixNano())
		return &source{fingerprint: hex.EncodeToString(h.Sum(nil)), read: func(context.Context) ([]docFile, error) {
			data, err := os.ReadFile(li.metadata)
			if err != nil {
				return nil, err
			}
			hd, body := parseMetadata(data)
			kind := "md"
			if ct := strings.ToLower(hd["description-content-type"]); strings.Contains(ct, "rst") || (!strings.Contains(ct, "markdown") && looksLikeRST(body)) {
				kind = "rst"
			}
			return []docFile{{rel: "METADATA", kind: kind, data: []byte(body)}}, nil
		}}, nil
	}
	if v.commit != "" {
		return s.gitSource(li, v, h)
	}
	type ref struct{ rel, abs string }
	var refs []ref
	m := li.manifest
	err := filepath.WalkDir(v.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == v.dir {
			return nil
		}
		rel, _ := filepath.Rel(v.dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipDir(d.Name()) || m.dirExcluded(rel) || !m.mayContain(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !m.allowed(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxFileSize {
			return nil
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\n", rel, info.Size(), info.ModTime().UnixNano())
		refs = append(refs, ref{rel, p})
		if len(refs) >= maxFiles {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, n := range manifestNames { // manifest edits change folders/excludes
		if st, err := os.Stat(filepath.Join(v.dir, filepath.FromSlash(n))); err == nil {
			fmt.Fprintf(h, "manifest %s %d %d\n", n, st.Size(), st.ModTime().UnixNano())
		}
	}
	return &source{fingerprint: hex.EncodeToString(h.Sum(nil)), read: func(ctx context.Context) ([]docFile, error) {
		out := make([]docFile, 0, len(refs))
		for _, r := range refs {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			data, err := os.ReadFile(r.abs)
			if err != nil {
				continue
			}
			out = append(out, docFile{rel: r.rel, kind: docKind(r.rel), data: data})
		}
		return out, nil
	}}, nil
}

// gitSource lists docs at a commit with ls-tree and reads them with cat-file.
func (s *Store) gitSource(li *libInfo, v version, h hash.Hash) (*source, error) {
	fmt.Fprintf(h, "commit %s\n", v.commit)
	fp := hex.EncodeToString(h.Sum(nil))
	return &source{fingerprint: fp, read: func(ctx context.Context) ([]docFile, error) {
		prefixOut, err := runGit(ctx, li.Source, nil, "rev-parse", "--show-prefix")
		if err != nil {
			return nil, err
		}
		prefix := strings.TrimSpace(string(prefixOut))
		m := li.manifest
		for _, n := range manifestNames { // prefer the manifest as of that version
			if data, err := runGit(ctx, li.Source, nil, "show", v.commit+":"+prefix+n); err == nil {
				if pm := parseManifest(data); pm != nil {
					m = pm
					break
				}
			}
		}
		out, err := runGit(ctx, li.Source, nil, "ls-tree", "-r", "-l", "-z", "--full-tree", v.commit)
		if err != nil {
			return nil, err
		}
		type obj struct{ rel, oid string }
		var objs []obj
		for _, rec := range strings.Split(string(out), "\x00") {
			meta, p, ok := strings.Cut(rec, "\t")
			f := strings.Fields(meta)
			if !ok || len(f) < 4 || f[1] != "blob" {
				continue
			}
			rel, ok := strings.CutPrefix(p, prefix)
			if !ok || !m.allowed(rel) {
				continue
			}
			if size, err := strconv.ParseInt(f[3], 10, 64); err != nil || size > maxFileSize {
				continue
			}
			objs = append(objs, obj{rel, f[2]})
			if len(objs) >= maxFiles {
				break
			}
		}
		if len(objs) == 0 {
			return nil, nil
		}
		var in bytes.Buffer
		for _, o := range objs {
			in.WriteString(o.oid + "\n")
		}
		raw, err := runGit(ctx, li.Source, &in, "cat-file", "--batch")
		if err != nil {
			return nil, err
		}
		files := make([]docFile, 0, len(objs))
		r := bufio.NewReader(bytes.NewReader(raw))
		for _, o := range objs {
			header, err := r.ReadString('\n')
			if err != nil {
				return nil, fmt.Errorf("docsctx: git cat-file: %w", err)
			}
			f := strings.Fields(header)
			if len(f) < 3 {
				continue // "<oid> missing"
			}
			size, _ := strconv.Atoi(f[2])
			data := make([]byte, size+1) // content + trailing LF
			if _, err := io.ReadFull(r, data); err != nil {
				return nil, fmt.Errorf("docsctx: git cat-file: %w", err)
			}
			files = append(files, docFile{rel: o.rel, kind: docKind(o.rel), data: data[:size]})
		}
		return files, nil
	}}, nil
}

// runGit runs git in dir without a console window.
func runGit(ctx context.Context, dir string, stdin io.Reader, args ...string) ([]byte, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotepath=off"}, args...)...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return nil, err
		}
		return nil, errors.New("git " + args[0] + ": " + msg)
	}
	return out, nil
}
