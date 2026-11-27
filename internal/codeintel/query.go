package codeintel

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
)

// Query is a parsed search, in a small subset of Sourcegraph's syntax:
//
//	foo bar              literal "foo bar" (smart case: case-sensitive when it has upper case)
//	/fo+ba[rz]/          regular expression (or patterntype:regexp)
//	file:internal/api    path filter (regexp, repeatable; -file: excludes)
//	lang:go              language filter
//	repo:overkill        repository name filter (regexp)
//	branch:main          one indexed branch (default: the files on disk)
//	rev:abc1234          search a commit or branch that is not indexed (scans it)
//	case:yes|no          force case sensitivity
//	type:symbol          match definitions only; type:file matches paths only
//	"quoted text"        literal with spaces or field-like words kept as-is
type Query struct {
	Pattern       string
	Regexp        bool
	CaseSensitive bool
	Files         []*regexp.Regexp
	ExcludeFiles  []*regexp.Regexp
	Langs         []string
	Repos         []*regexp.Regexp
	Branch        string
	Rev           string
	Type          string // "", "symbol", "file"

	re *regexp.Regexp // compiled matcher (always set after Parse)
}

// ParseQuery parses q. A pattern given as /…/ or with patterntype:regexp is a
// regular expression; anything else is literal.
func ParseQuery(q string) (*Query, error) {
	out := &Query{}
	var words []string
	caseSet := ""
	for _, tok := range tokenize(q) {
		key, val, isField := splitField(tok)
		if !isField {
			words = append(words, tok)
			continue
		}
		switch key {
		case "file", "f", "path":
			re, err := regexp.Compile("(?i)" + val)
			if err != nil {
				return nil, fmt.Errorf("file: %w", err)
			}
			out.Files = append(out.Files, re)
		case "-file", "-f", "-path":
			re, err := regexp.Compile("(?i)" + val)
			if err != nil {
				return nil, fmt.Errorf("-file: %w", err)
			}
			out.ExcludeFiles = append(out.ExcludeFiles, re)
		case "lang", "l", "language":
			out.Langs = append(out.Langs, normalizeLang(val))
		case "repo", "r":
			re, err := regexp.Compile("(?i)" + val)
			if err != nil {
				return nil, fmt.Errorf("repo: %w", err)
			}
			out.Repos = append(out.Repos, re)
		case "branch", "b":
			out.Branch = val
		case "rev", "revision", "commit":
			out.Rev = val
		case "case":
			caseSet = strings.ToLower(val)
		case "type", "select":
			switch v := strings.ToLower(val); v {
			case "symbol", "file", "content":
				if v != "content" {
					out.Type = v
				}
			default:
				return nil, fmt.Errorf("type: must be symbol, file or content")
			}
		case "patterntype":
			out.Regexp = strings.EqualFold(val, "regexp") || strings.EqualFold(val, "regex")
		default:
			words = append(words, tok)
		}
	}
	pattern := strings.Join(words, " ")
	if len(pattern) >= 2 && strings.HasPrefix(pattern, "/") && strings.HasSuffix(pattern, "/") {
		out.Regexp = true
		pattern = pattern[1 : len(pattern)-1]
	}
	if len(pattern) >= 2 && pattern[0] == '"' && pattern[len(pattern)-1] == '"' && !out.Regexp {
		pattern = pattern[1 : len(pattern)-1]
	}
	out.Pattern = pattern
	switch caseSet {
	case "yes", "true", "sensitive":
		out.CaseSensitive = true
	case "no", "false", "insensitive":
		out.CaseSensitive = false
	case "":
		if out.Regexp {
			out.CaseSensitive = hasUpperOutsideEscapes(pattern)
		} else {
			out.CaseSensitive = strings.IndexFunc(pattern, unicode.IsUpper) >= 0
		}
	default:
		return nil, fmt.Errorf("case: must be yes or no")
	}
	if out.Pattern == "" && out.Type != "file" && len(out.Files) == 0 {
		return nil, fmt.Errorf("empty search")
	}
	expr := out.Pattern
	if !out.Regexp {
		expr = regexp.QuoteMeta(expr)
	}
	if !out.CaseSensitive {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile("(?m)" + expr)
	if err != nil {
		return nil, fmt.Errorf("pattern: %w", err)
	}
	out.re = re
	return out, nil
}

// Matcher returns the compiled pattern.
func (q *Query) Matcher() *regexp.Regexp { return q.re }

func hasUpperOutsideEscapes(p string) bool {
	for i := 0; i < len(p); i++ {
		if p[i] == '\\' {
			i++
			continue
		}
		if p[i] >= 'A' && p[i] <= 'Z' {
			return true
		}
	}
	return false
}

func normalizeLang(l string) string {
	switch l = strings.ToLower(l); l {
	case "js", "jsx":
		return "javascript"
	case "ts", "tsx":
		return "typescript"
	case "py":
		return "python"
	case "rs":
		return "rust"
	case "golang":
		return "go"
	case "md":
		return "markdown"
	case "sh", "bash":
		return "shell"
	}
	return l
}

func splitField(tok string) (key, val string, ok bool) {
	if strings.HasPrefix(tok, `"`) || strings.HasPrefix(tok, "/") {
		return "", "", false
	}
	i := strings.IndexByte(tok, ':')
	if i <= 0 || i == len(tok)-1 {
		return "", "", false
	}
	key = strings.ToLower(tok[:i])
	for _, c := range strings.TrimPrefix(key, "-") {
		if c < 'a' || c > 'z' {
			return "", "", false
		}
	}
	switch strings.TrimPrefix(key, "-") {
	case "file", "f", "path", "lang", "l", "language", "repo", "r", "branch", "b", "rev", "revision", "commit", "case", "type", "select", "patterntype":
	default:
		return "", "", false
	}
	val = strings.Trim(tok[i+1:], `"`)
	return key, val, true
}

// tokenize splits on spaces, keeping "quoted strings" and /regexps/ whole.
func tokenize(q string) []string {
	var out []string
	q = strings.TrimSpace(q)
	for len(q) > 0 {
		q = strings.TrimLeft(q, " \t")
		if q == "" {
			break
		}
		end := -1
		switch q[0] {
		case '"':
			if j := strings.IndexByte(q[1:], '"'); j >= 0 {
				end = j + 2
			}
		case '/':
			// A regexp runs to the last "/" followed by a space or the end.
			for j := len(q) - 1; j > 0; j-- {
				if q[j] == '/' && (j == len(q)-1 || q[j+1] == ' ') {
					end = j + 1
					break
				}
			}
		}
		if end < 0 {
			if sp := strings.IndexAny(q, " \t"); sp >= 0 {
				end = sp
			} else {
				end = len(q)
			}
		}
		out = append(out, q[:end])
		q = q[end:]
	}
	return out
}

// plan is a boolean query over literals that must appear in a matching file,
// derived from the pattern so the trigram index can narrow the candidates.
type plan struct {
	op   planOp
	lit  string
	kids []*plan
}

type planOp int

const (
	planAll planOp = iota // no constraint: every file is a candidate
	planLit
	planAnd
	planOr
)

func (q *Query) plan() *plan {
	if !q.Regexp {
		return litPlan(q.Pattern)
	}
	flags := syntax.Perl
	if !q.CaseSensitive {
		flags |= syntax.FoldCase
	}
	re, err := syntax.Parse(q.Pattern, flags)
	if err != nil {
		return &plan{op: planAll}
	}
	return regexpPlan(re.Simplify())
}

func litPlan(s string) *plan {
	if len(s) < 3 {
		return &plan{op: planAll}
	}
	return &plan{op: planLit, lit: s}
}

func regexpPlan(re *syntax.Regexp) *plan {
	switch re.Op {
	case syntax.OpLiteral:
		return litPlan(string(re.Rune))
	case syntax.OpCapture:
		return regexpPlan(re.Sub[0])
	case syntax.OpPlus:
		return regexpPlan(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return regexpPlan(re.Sub[0])
		}
	case syntax.OpConcat:
		var kids []*plan
		var run strings.Builder
		flush := func() {
			if p := litPlan(run.String()); p.op != planAll {
				kids = append(kids, p)
			}
			run.Reset()
		}
		for _, sub := range re.Sub {
			if sub.Op == syntax.OpLiteral {
				run.WriteString(string(sub.Rune))
				continue
			}
			flush()
			if p := regexpPlan(sub); p.op != planAll {
				kids = append(kids, p)
			}
		}
		flush()
		switch len(kids) {
		case 0:
			return &plan{op: planAll}
		case 1:
			return kids[0]
		}
		return &plan{op: planAnd, kids: kids}
	case syntax.OpAlternate:
		var kids []*plan
		for _, sub := range re.Sub {
			p := regexpPlan(sub)
			if p.op == planAll {
				return &plan{op: planAll}
			}
			kids = append(kids, p)
		}
		return &plan{op: planOr, kids: kids}
	}
	return &plan{op: planAll}
}
