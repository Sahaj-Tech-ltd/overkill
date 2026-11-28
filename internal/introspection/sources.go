package introspection

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// GatherOptions bounds how much repository content generation reads.
// Zero values take the defaults below (config keys introspection.*).
type GatherOptions struct {
	MaxFiles       int // source files the scanner reads
	MaxInputChars  int // repository material sent for one generated file
	MaxTodoMatches int // TODO/FIXME lines collected for KNOWN_ISSUES.md
}

// Defaults for GatherOptions.
const (
	DefaultMaxFiles       = 2000
	DefaultMaxInputChars  = 24000
	DefaultMaxTodoMatches = 80
)

func (o GatherOptions) withDefaults() GatherOptions {
	if o.MaxFiles <= 0 {
		o.MaxFiles = DefaultMaxFiles
	}
	if o.MaxInputChars <= 0 {
		o.MaxInputChars = DefaultMaxInputChars
	}
	if o.MaxTodoMatches <= 0 {
		o.MaxTodoMatches = DefaultMaxTodoMatches
	}
	return o
}

// clip caps s at max bytes on a rune boundary with a marker.
func clip(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n…(truncated)\n"
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// readHead returns up to max bytes of a file ("" when missing).
func readHead(path string, max int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, max)
	n, _ := f.Read(buf)
	return clip(string(buf[:n]), max)
}

// readmeExcerpt finds the repository README and returns its head.
func readmeExcerpt(root string, max int) string {
	for _, name := range []string{"README.md", "README.markdown", "README.rst", "README.txt", "README", "readme.md"} {
		if text := readHead(filepath.Join(root, name), max); strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

// docsOutline lists Markdown files under docs/ (and the root) with their
// first heading, so the architecture pass sees what is documented.
func docsOutline(root string, maxEntries int) string {
	var lines []string
	add := func(rel, path string) {
		if len(lines) >= maxEntries {
			return
		}
		heading := firstHeading(path)
		if heading == "" {
			lines = append(lines, "- "+rel)
		} else {
			lines = append(lines, fmt.Sprintf("- %s — %s", rel, heading))
		}
	}
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".md") {
				add(e.Name(), filepath.Join(root, e.Name()))
			}
		}
	}
	docs := filepath.Join(root, "docs")
	_ = filepath.WalkDir(docs, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if len(lines) >= maxEntries {
			return filepath.SkipAll
		}
		if d.IsDir() {
			if defaultIgnoreDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".md") {
			rel, _ := filepath.Rel(root, path)
			add(filepath.ToSlash(rel), path)
		}
		return nil
	})
	return strings.Join(lines, "\n")
}

func firstHeading(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024)
	for i := 0; sc.Scan() && i < 40; i++ {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") {
			return strings.TrimSpace(strings.TrimLeft(line, "#"))
		}
	}
	return ""
}

var todoPattern = regexp.MustCompile(`\b(TODO|FIXME|HACK|XXX|BUG)\b[:(]?`)

// textSourceExt are the files scanned for TODO/FIXME markers.
var textSourceExt = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".cjs": true, ".mjs": true,
	".py": true, ".rs": true, ".java": true, ".kt": true, ".swift": true, ".c": true, ".h": true,
	".cc": true, ".cpp": true, ".hpp": true, ".cs": true, ".rb": true, ".php": true, ".sh": true,
}

// CollectTodos returns up to max "path:line: text" TODO/FIXME/HACK/XXX/BUG
// lines from source files under root, skipping ignored directories.
func CollectTodos(root string, max, maxFiles int) []string {
	if max <= 0 {
		return nil
	}
	gi := loadGitignore(filepath.Join(root, ".gitignore"))
	var out []string
	files := 0
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if len(out) >= max || (maxFiles > 0 && files >= maxFiles) {
			return filepath.SkipAll
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			if rel != "." && (defaultIgnoreDirs[d.Name()] || (gi != nil && gi.match(rel, true))) {
				return filepath.SkipDir
			}
			return nil
		}
		if !textSourceExt[strings.ToLower(filepath.Ext(path))] {
			return nil
		}
		if gi != nil && gi.match(rel, false) {
			return nil
		}
		if info, ierr := d.Info(); ierr != nil || info.Size() > 1<<20 {
			return nil
		}
		files++
		f, ferr := os.Open(path)
		if ferr != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 256*1024)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if !todoPattern.MatchString(line) {
				continue
			}
			text := strings.TrimSpace(line)
			if len(text) > 200 {
				text = text[:200] + "…"
			}
			out = append(out, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), n, text))
			if len(out) >= max {
				return filepath.SkipAll
			}
		}
		return nil
	})
	return out
}

// RepoMaterial is the bounded repository content behind each generated file.
type RepoMaterial struct {
	Root     string
	Scan     *ScanResult
	ScanText string
	Readme   string
	Docs     string
	Todos    []string
}

// GatherRepo reads the repository once for all generators.
func GatherRepo(root string, opts GatherOptions) (*RepoMaterial, error) {
	opts = opts.withDefaults()
	if root == "" {
		return nil, fmt.Errorf("introspection: repository root required")
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("introspection: %s is not a directory", root)
	}
	scan, err := WalkAndSummarizeLimit(root, opts.MaxFiles)
	if err != nil {
		return nil, err
	}
	share := opts.MaxInputChars
	m := &RepoMaterial{
		Root:     root,
		Scan:     scan,
		ScanText: clip(RenderCodebaseMarkdown(scan), share/2),
		Readme:   readmeExcerpt(root, share/4),
		Docs:     clip(docsOutline(root, 60), share/8),
		Todos:    CollectTodos(root, opts.MaxTodoMatches, opts.MaxFiles),
	}
	return m, nil
}

// inputFor assembles the user message for one generated file.
func (m *RepoMaterial) inputFor(ft FileType, maxChars int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Repository: %s\n\n", filepath.Base(m.Root))
	section := func(title, body string) {
		if strings.TrimSpace(body) == "" {
			return
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", title, strings.TrimSpace(body))
	}
	switch ft {
	case FileCodebase:
		section("Structural scan", m.ScanText)
		section("README (head)", m.Readme)
	case FileArchitecture:
		section("README (head)", m.Readme)
		section("Documentation files", m.Docs)
		section("Structural scan", m.ScanText)
	case FileKnownIssues:
		section("TODO / FIXME markers in the source", strings.Join(m.Todos, "\n"))
		section("Documentation files", m.Docs)
		section("README (head)", m.Readme)
	}
	return clip(b.String(), maxChars)
}

// RenderModelCard documents the provider's listed models from their real
// metadata (no LLM call): context windows, output limits, prices and
// capabilities, with the model in use marked.
func RenderModelCard(providerName, current string, models []providers.Model, now time.Time) string {
	var b strings.Builder
	b.WriteString("# Model card\n\n")
	fmt.Fprintf(&b, "_Generated %s from the provider's model list (no LLM call)._\n\n", now.UTC().Format(time.RFC3339))
	if providerName != "" {
		fmt.Fprintf(&b, "Provider: `%s`\n\n", providerName)
	}
	if current != "" {
		fmt.Fprintf(&b, "Model in use: `%s`\n\n", current)
	}
	if len(models) == 0 {
		b.WriteString("The provider did not list any models, so capabilities and prices are unknown.\n")
		return b.String()
	}
	sorted := append([]providers.Model(nil), models...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if (sorted[i].ID == current) != (sorted[j].ID == current) {
			return sorted[i].ID == current
		}
		return sorted[i].ID < sorted[j].ID
	})
	b.WriteString("| Model | Context window | Max output | $ in / 1M | $ out / 1M | Tools | Vision | Reasoning | Knowledge |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	yes := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	num := func(n int) string {
		if n <= 0 {
			return "?"
		}
		return fmt.Sprintf("%d", n)
	}
	price := func(f float64) string {
		if f <= 0 {
			return "?"
		}
		return fmt.Sprintf("%.2f", f)
	}
	for _, mdl := range sorted {
		name := mdl.ID
		if mdl.ID == current {
			name += " (in use)"
		}
		out := mdl.MaxOutputTokens
		if out <= 0 {
			out = mdl.MaxTokens
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", name, num(mdl.ContextWindow), num(out),
			price(mdl.CostIn), price(mdl.CostOut), yes(mdl.SupportsTools), yes(mdl.SupportsVision), yes(mdl.Reasoning), orQ(mdl.Knowledge))
	}
	return b.String()
}

func orQ(s string) string {
	if strings.TrimSpace(s) == "" {
		return "?"
	}
	return s
}
