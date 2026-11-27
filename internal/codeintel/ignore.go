package codeintel

import (
	"bufio"
	"bytes"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// IgnoreFiles are read from a repository root, in order. Each holds
// gitignore-style patterns for code that should not be indexed (generated,
// vendored, fixtures). `.sourcegraph/ignore` is honoured for repositories
// that already have one.
var IgnoreFiles = []string{".overkill/codeintel-ignore", ".sourcegraph/ignore"}

// defaultIgnore applies to every repository: third-party trees, lock files
// and minified bundles that would drown real matches.
var defaultIgnore = []string{
	"node_modules/", "vendor/", "third_party/", ".git/", ".overkill-worktrees/",
	"go.sum", "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "Cargo.lock", "poetry.lock", "composer.lock",
	"*.min.js", "*.min.css", "*.map", "*.svg", "*.lock",
}

type ignoreRule struct {
	re     *regexp.Regexp
	negate bool
	dir    bool
}

// Ignore matches slash-separated repository-relative paths against
// gitignore-style patterns: `name` matches at any depth, `a/b` and `/a` are
// anchored to the root, a trailing `/` matches a directory and everything
// under it, `*` stays within one segment, `**` crosses segments and `!`
// re-includes. The last matching pattern wins.
type Ignore struct {
	rules []ignoreRule
}

// LoadIgnore builds the matcher for root: the defaults plus every file in
// IgnoreFiles that exists.
func LoadIgnore(root string) *Ignore {
	ig := &Ignore{}
	ig.Add(defaultIgnore...)
	for _, name := range IgnoreFiles {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			continue
		}
		ig.AddText(data)
	}
	return ig
}

// AddText adds the patterns in an ignore file's contents.
func (ig *Ignore) AddText(data []byte) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		ig.Add(sc.Text())
	}
}

// Add adds patterns. Blank lines and `#` comments are skipped.
func (ig *Ignore) Add(patterns ...string) {
	for _, p := range patterns {
		p = strings.TrimSpace(strings.TrimSuffix(p, "\r"))
		if p == "" || strings.HasPrefix(p, "#") {
			continue
		}
		rule := ignoreRule{}
		if strings.HasPrefix(p, "!") {
			rule.negate = true
			p = p[1:]
		}
		if strings.HasSuffix(p, "/") {
			rule.dir = true
			p = strings.TrimSuffix(p, "/")
		}
		anchored := strings.Contains(p, "/")
		p = strings.TrimPrefix(p, "/")
		if p == "" {
			continue
		}
		expr := globToRegexp(p)
		if anchored {
			expr = "^" + expr
		} else {
			expr = "(^|/)" + expr
		}
		// A pattern matches the path itself or, as a directory, anything below it.
		expr += "(/.*)?$"
		re, err := regexp.Compile(expr)
		if err != nil {
			continue
		}
		rule.re = re
		ig.rules = append(ig.rules, rule)
	}
}

// Match reports whether rel (slash-separated) is ignored.
func (ig *Ignore) Match(rel string) bool {
	if ig == nil {
		return false
	}
	rel = strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(rel)), "/")
	ignored := false
	for _, r := range ig.rules {
		loc := r.re.FindStringSubmatchIndex(rel)
		if loc == nil {
			continue
		}
		// A directory-only rule needs something below the matched directory.
		if r.dir && loc[len(loc)-2] < 0 {
			continue
		}
		ignored = !r.negate
	}
	return ignored
}

func globToRegexp(glob string) string {
	var b strings.Builder
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				i++
				if i+1 < len(glob) && glob[i+1] == '/' {
					i++
					b.WriteString("(.*/)?")
				} else {
					b.WriteString(".*")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			end := strings.IndexByte(glob[i:], ']')
			if end > 0 {
				class := glob[i+1 : i+end]
				if strings.HasPrefix(class, "!") {
					class = "^" + class[1:]
				}
				b.WriteString("[" + class + "]")
				i += end
			} else {
				b.WriteString(`\[`)
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}
