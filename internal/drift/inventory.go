package drift

// Intent drift, part 2: what the repository actually contains.
//
// The inventory is derived from the repository itself: dependencies from its
// manifests (go.mod, package.json, Cargo.toml, requirements*.txt), the file
// types present, and from git which files are new or changed in the working
// tree and which dependencies the HEAD commit already had.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Dependency is one declared dependency.
type Dependency struct {
	Name     string `json:"name"`
	Manifest string `json:"manifest"` // repository-relative, forward slashes
	Line     int    `json:"line"`
	// Indirect marks go.mod "// indirect" requirements.
	Indirect bool `json:"indirect,omitempty"`
}

// Inventory is the repository side of the comparison.
type Inventory struct {
	Root string       `json:"root"`
	Deps []Dependency `json:"deps"`
	// Exts maps each file extension (without the dot) to one example path.
	Exts map[string]string `json:"exts"`
	// Files is how many files were listed.
	Files int `json:"files"`
	// Truncated is set when the listing stopped at MaxFiles.
	Truncated bool `json:"truncated,omitempty"`
	// Git is true when the workspace is a git repository and git answered.
	Git bool `json:"git"`
	// NewFiles are untracked or newly added files (git), forward slashes.
	NewFiles []string `json:"new_files,omitempty"`
	// Changed are all files git reports as added, modified, renamed or
	// untracked.
	Changed []string `json:"changed,omitempty"`
	// HeadDeps holds manifest:name for every dependency in the HEAD
	// version of each manifest. Nil without git.
	HeadDeps map[string]bool `json:"-"`

	extCount map[string]int // files per extension
}

// InventoryOptions bounds a repository scan.
type InventoryOptions struct {
	// MaxFiles caps how many files are listed. Zero means the
	// DefaultIntentMaxFiles.
	MaxFiles int
	// Git runs git; nil uses the git on PATH. Tests replace it.
	Git func(ctx context.Context, dir string, args ...string) ([]byte, error)
}

// DefaultIntentMaxFiles is the listing cap when none is configured
// (drift.intent_max_files).
const DefaultIntentMaxFiles = 20000

func (o InventoryOptions) maxFiles() int {
	if o.MaxFiles > 0 {
		return o.MaxFiles
	}
	return DefaultIntentMaxFiles
}

func (o InventoryOptions) git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	if o.Git != nil {
		return o.Git(ctx, dir, args...)
	}
	if _, err := exec.LookPath("git"); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.New(strings.TrimSpace(stderr.String()) + ": " + err.Error())
	}
	return out, nil
}

// ScanRepository lists the workspace and parses its manifests.
func ScanRepository(ctx context.Context, root string, opts InventoryOptions) (*Inventory, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("drift: workspace is not a directory: " + root)
	}
	inv := &Inventory{Root: root, Exts: map[string]string{}, extCount: map[string]int{}}
	files, gitOK := listGitFiles(ctx, root, opts)
	if !gitOK {
		files = walkFiles(root, opts.maxFiles()+1)
	}
	inv.Git = gitOK
	if len(files) > opts.maxFiles() {
		files = files[:opts.maxFiles()]
		inv.Truncated = true
	}
	inv.Files = len(files)
	var manifests []string
	for _, f := range files {
		if ext := fileExt(f); ext != "" {
			inv.extCount[ext]++
			if _, ok := inv.Exts[ext]; !ok {
				inv.Exts[ext] = f
			}
		}
		if isManifest(path.Base(f)) {
			manifests = append(manifests, f)
		}
	}
	for _, m := range manifests {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(m)))
		if err != nil {
			continue
		}
		inv.Deps = append(inv.Deps, parseManifest(m, data)...)
	}
	if gitOK {
		inv.NewFiles, inv.Changed = gitStatus(ctx, root, opts)
		inv.HeadDeps = map[string]bool{}
		for _, m := range manifests {
			data, err := opts.git(ctx, root, "show", "HEAD:"+m)
			if err != nil {
				continue // new manifest, or no commits yet: every dependency is new
			}
			for _, d := range parseManifest(m, data) {
				inv.HeadDeps[m+":"+d.Name] = true
			}
		}
	}
	return inv, nil
}

func listGitFiles(ctx context.Context, root string, opts InventoryOptions) ([]string, bool) {
	out, err := opts.git(ctx, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, false
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f = strings.TrimSpace(f); f != "" {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	return files, true
}

// walkFiles lists files without git, skipping hidden directories and
// dependency folders a manifest installs into (node_modules).
func walkFiles(root string, limit int) []string {
	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= limit {
			return fs.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files
}

// gitStatus returns new (untracked or added) and all changed files.
func gitStatus(ctx context.Context, root string, opts InventoryOptions) (newFiles, changed []string) {
	out, err := opts.git(ctx, root, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, nil
	}
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		code, file := e[:2], e[3:]
		if code[0] == 'R' || code[0] == 'C' {
			i++ // the original path follows a rename or copy
		}
		changed = append(changed, file)
		if code == "??" || code[0] == 'A' {
			newFiles = append(newFiles, file)
		}
	}
	sort.Strings(newFiles)
	sort.Strings(changed)
	return newFiles, changed
}

// fileExt is the lower-cased extension without the dot; "" for none.
func fileExt(p string) string {
	ext := strings.ToLower(path.Ext(p))
	if len(ext) < 2 {
		return ""
	}
	return ext[1:]
}

func isManifest(base string) bool {
	switch {
	case base == "go.mod", base == "package.json", base == "Cargo.toml":
		return true
	case strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
		return true
	}
	return false
}

func parseManifest(rel string, data []byte) []Dependency {
	switch base := path.Base(rel); {
	case base == "go.mod":
		return parseGoMod(rel, data)
	case base == "package.json":
		return parsePackageJSON(rel, data)
	case base == "Cargo.toml":
		return parseCargo(rel, data)
	default:
		return parseRequirements(rel, data)
	}
}

func parseGoMod(rel string, data []byte) []Dependency {
	var out []Dependency
	inBlock := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "require ("):
			inBlock = true
			continue
		case inBlock && line == ")":
			inBlock = false
			continue
		case strings.HasPrefix(line, "require "):
			line = strings.TrimSpace(strings.TrimPrefix(line, "require "))
		case !inBlock:
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "//") {
			continue
		}
		out = append(out, Dependency{Name: fields[0], Manifest: rel, Line: n, Indirect: strings.Contains(line, "// indirect")})
	}
	return out
}

func parsePackageJSON(rel string, data []byte) []Dependency {
	var pkg map[string]json.RawMessage
	if json.Unmarshal(data, &pkg) != nil {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	var out []Dependency
	for _, field := range []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		var deps map[string]any
		if raw, ok := pkg[field]; !ok || json.Unmarshal(raw, &deps) != nil {
			continue
		}
		names := make([]string, 0, len(deps))
		for name := range deps {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			out = append(out, Dependency{Name: name, Manifest: rel, Line: lineOf(lines, `"`+name+`"`)})
		}
	}
	return out
}

var cargoSection = regexp.MustCompile(`^\[(?:workspace\.)?(?:dev-|build-)?dependencies\]$`)
var cargoKey = regexp.MustCompile(`^([A-Za-z0-9_-]+)\s*=`)

func parseCargo(rel string, data []byte) []Dependency {
	var out []Dependency
	in := false
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			in = cargoSection.MatchString(line)
			continue
		}
		if m := cargoKey.FindStringSubmatch(line); in && m != nil {
			out = append(out, Dependency{Name: m[1], Manifest: rel, Line: n})
		}
	}
	return out
}

var requirementName = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)`)

func parseRequirements(rel string, data []byte) []Dependency {
	var out []Dependency
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}
		if m := requirementName.FindStringSubmatch(line); m != nil {
			out = append(out, Dependency{Name: m[1], Manifest: rel, Line: n})
		}
	}
	return out
}

func lineOf(lines []string, needle string) int {
	for i, l := range lines {
		if strings.Contains(l, needle) {
			return i + 1
		}
	}
	return 0
}

// ── names and matching ────────────────────────────────────────────────

var versionElem = regexp.MustCompile(`^v\d+$`)

// depTokens are the words a dependency name answers to: its identity
// element (depIdentity) split on - _ . , and an npm scope. Every token also
// appears without trailing version digits (sqlite3 -> sqlite).
func depTokens(name string) []string {
	id := depIdentity(name)
	if id == "" {
		return nil
	}
	out := append([]string{id}, splitName(id)...)
	if first := strings.SplitN(strings.ToLower(name), "/", 2)[0]; strings.HasPrefix(first, "@") && strings.Contains(name, "/") {
		out = append(out, strings.TrimPrefix(first, "@"))
	}
	var all []string
	for _, t := range out {
		all = append(all, t, stripDigits(t))
	}
	return uniqueSorted(nonEmpty(all))
}

// depIdentity is the element of a dependency name that says what it is.
//
// For a module path that starts with a host (github.com/owner/repo/...,
// golang.org/x/text, modernc.org/sqlite) it is the repository element: the
// third element when there are three or more, otherwise the second. Deeper
// elements are packages inside that repository, so
// github.com/aws/aws-sdk-go-v2/config answers to aws-sdk-go-v2, not to the
// English word "config". Version elements (v5) are dropped first. For any
// other name (npm, crates, PyPI, @scope/pkg) it is the last element.
func depIdentity(name string) string {
	var kept []string
	for _, e := range strings.Split(strings.ToLower(name), "/") {
		if e != "" && !versionElem.MatchString(e) {
			kept = append(kept, e)
		}
	}
	switch {
	case len(kept) == 0:
		return ""
	case len(kept) > 1 && strings.Contains(kept[0], ".") && !strings.HasPrefix(kept[0], "@"):
		if len(kept) >= 3 {
			return kept[2]
		}
		return kept[1]
	}
	return kept[len(kept)-1]
}

// splitName splits a name into its - _ . pieces.
func splitName(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' || r == '.' || r == '@' })
}

func stripDigits(s string) string {
	return strings.TrimRight(s, "0123456789")
}

func nonEmpty(in []string) []string {
	out := in[:0]
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// minPrefixMatch is the shortest word that may match a longer one by prefix
// (postgres / postgresql, mongo / mongodb). Shorter words must be equal,
// so "go" never matches "gorm" and "test" never matches "tests".
const minPrefixMatch = 5

// maxPrefixExtra is how many letters the longer word may add. A name's
// suffix is short ("ql", "db", "js"); a longer one makes another English
// word ("accept" / "acceptance", "config" / "configured", "proto" /
// "protocol"), which is not the same thing.
const maxPrefixExtra = 2

// minDistinctToken is the shortest dependency token that counts on its
// own; shorter pieces ("go" in go-sqlite3) only count as the whole name.
const minDistinctToken = 3

// matchWord reports whether a plan word and a repository word name the
// same thing.
func matchWord(term, word string) bool {
	term, word = strings.ToLower(term), strings.ToLower(word)
	if term == "" || word == "" {
		return false
	}
	if term == word || stripDigits(term) == stripDigits(word) && stripDigits(term) != "" {
		return true
	}
	short, long := term, word
	if len(short) > len(long) {
		short, long = long, short
	}
	return len(short) >= minPrefixMatch && len(long)-len(short) <= maxPrefixExtra && strings.HasPrefix(long, short)
}

// depMatches reports whether term names the dependency.
func depMatches(term string, dep string) bool {
	toks := depTokens(dep)
	if len(toks) == 0 {
		return false
	}
	whole := depIdentity(dep)
	for _, t := range toks {
		if len(t) < minDistinctToken && t != whole {
			continue
		}
		if matchWord(term, t) {
			return true
		}
	}
	return false
}

// fileWords are the words a file answers to: its extension and the pieces
// of its base name.
func fileWords(p string) []string {
	base := strings.ToLower(path.Base(p))
	var out []string
	if ext := fileExt(base); ext != "" {
		out = append(out, ext)
		base = strings.TrimSuffix(base, "."+ext)
	}
	out = append(out, base)
	for _, piece := range splitName(base) {
		if len(piece) >= minDistinctToken {
			out = append(out, piece)
		}
	}
	return uniqueSorted(nonEmpty(out))
}

// isPathTerm: "website/", "internal/drift", "src/legacy/".
func isPathTerm(t string) bool { return strings.Contains(t, "/") && !strings.HasPrefix(t, "@") }

// isExtTerm: ".sqlite", "*.db".
func isExtTerm(t string) bool {
	t = strings.TrimPrefix(t, "*")
	return strings.HasPrefix(t, ".") && len(t) > 1 && !strings.Contains(t[1:], ".")
}

func pathUnder(file, dir string) bool {
	dir = strings.Trim(strings.TrimPrefix(dir, "./"), "/")
	if dir == "" {
		return false
	}
	f := strings.ToLower(file)
	d := strings.ToLower(dir)
	return f == d || strings.HasPrefix(f, d+"/")
}
