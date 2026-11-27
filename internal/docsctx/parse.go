package docsctx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	descMax      = 400
	bodyMax      = 8000
	codeBlockMax = 16 << 10
	tinySection  = 120 // prose chars below which a code-less section merges into its parent
)

// section is a heading-scoped chunk before it becomes a snippet.
type section struct {
	chain []string
	level int // 0 = before any heading / not hierarchical
	line  int
	prose []string
	code  []CodeBlock
}

func (s *section) empty() bool { return len(s.prose) == 0 && len(s.code) == 0 }

// entry is an indexed snippet plus the full prose used for retrieval.
type entry struct {
	Snippet
	Body string
}

func normalizeNewlines(s string) string {
	s = strings.TrimPrefix(s, string(rune(0xFEFF)))
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// docTitle derives a title for content before the first heading.
func docTitle(rel, libName string) string {
	base := path.Base(rel)
	name := strings.TrimSuffix(base, path.Ext(base))
	switch strings.ToLower(name) {
	case "readme", "metadata", "llms", "llms-full":
		return libName
	case "index":
		if d := path.Base(path.Dir(rel)); d != "." && d != "/" {
			name = d
		} else {
			return libName
		}
	}
	name = strings.NewReplacer("-", " ", "_", " ").Replace(name)
	if r, n := utf8.DecodeRuneInString(name); n > 0 {
		name = string(unicode.ToUpper(r)) + name[n:]
	}
	return name
}

// parseFile turns one doc file into snippets.
func parseFile(f docFile, title string) []entry {
	text := normalizeNewlines(string(f.data))
	kind := f.kind
	switch kind {
	case "openapi":
		return toEntries(parseOpenAPI([]byte(text)), f.rel, title)
	case "txt":
		if !looksLikeRST(text) {
			return nil
		}
		kind = "rst"
	case "ipynb":
		text, kind = notebookMarkdown(f.data), "md"
	case "mdx":
		text, kind = stripMDX(text), "md"
	}
	return toEntries(parseSections(kind, text, title), f.rel, title)
}

func parseSections(kind, text, title string) []*section {
	if kind == "rst" {
		return parseRST(text, title)
	}
	return parseMarkdown(text, title)
}

// toEntries merges tiny sections into their parents, drops empty ones and
// builds snippets.
func toEntries(secs []*section, rel, title string) []entry {
	extra := make(map[*section][]string)
	merged := make(map[*section]bool)
	for i := len(secs) - 1; i >= 0; i-- {
		s := secs[i]
		if s.level == 0 || len(s.code) > 0 || len(strings.Join(s.prose, " "))+len(strings.Join(extra[s], " ")) >= tinySection {
			continue
		}
		for j := i - 1; j >= 0; j-- {
			if p := secs[j]; p.level > 0 && p.level < s.level {
				if !s.empty() || len(extra[s]) > 0 {
					txt := strings.Join(append(append([]string(nil), s.prose...), extra[s]...), " ")
					if len(s.chain) > 0 {
						txt = s.chain[len(s.chain)-1] + ": " + txt
					}
					extra[p] = append([]string{txt}, extra[p]...)
				}
				merged[s] = true
				break
			}
		}
	}
	var out []entry
	for _, s := range secs {
		if merged[s] {
			continue
		}
		prose := append(append([]string(nil), s.prose...), extra[s]...)
		if len(prose) == 0 && len(s.code) == 0 {
			continue
		}
		t := strings.Join(s.chain, " > ")
		if t == "" {
			t = title
		}
		var body strings.Builder
		for _, p := range prose {
			if c := cleanInline(p); c != "" {
				body.WriteString(c + "\n")
			}
		}
		out = append(out, entry{
			Snippet: Snippet{Title: t, Description: describe(prose), Code: s.code, Source: rel, Line: s.line},
			Body:    truncate(body.String(), bodyMax),
		})
	}
	return out
}

func describe(paras []string) string {
	var b strings.Builder
	for _, p := range paras {
		p = cleanInline(p)
		if p == "" {
			continue
		}
		if b.Len() > 0 {
			if b.Len() >= descMax/2 {
				break
			}
			b.WriteByte(' ')
		}
		b.WriteString(p)
	}
	return truncate(b.String(), descMax)
}

// truncate cuts s to about n bytes at a word boundary.
func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if i := strings.LastIndexAny(s[:cut], " \n\t"); i > n/2 {
		cut = i
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

var (
	reImage    = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	reLink     = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	reRefLink  = regexp.MustCompile(`\[([^\]]+)\]\[[^\]]*\]`)
	reHTMLTag  = regexp.MustCompile(`</?[A-Za-z][^<>]*>`)
	reBold     = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	reUnder    = regexp.MustCompile(`(^|\s)__([^_\s][^_]*)__`)
	reEm       = regexp.MustCompile(`(^|\s)\*([^*\s][^*]*)\*`)
	reRSTRole  = regexp.MustCompile(":[A-Za-z:+-]+:`([^`<]*?)\\s*(?:<[^>]*>)?`")
	reRSTLink  = regexp.MustCompile("`([^`<]+?)\\s*<[^>]*>`__?")
	reRSTRef   = regexp.MustCompile("`([^`]+)`_+")
	reSpaces   = regexp.MustCompile(`\s+`)
	reMDXBlock = regexp.MustCompile(`(?s)\{/\*.*?\*/\}|</?[A-Za-z][A-Za-z0-9.:_-]*(?:\s[^<>]*?)?/?>`)
)

// cleanInline strips Markdown/RST inline markup from prose.
func cleanInline(s string) string {
	s = reImage.ReplaceAllString(s, "")
	s = reLink.ReplaceAllString(s, "$1")
	s = reRefLink.ReplaceAllString(s, "$1")
	s = reRSTRole.ReplaceAllString(s, "$1")
	s = reRSTLink.ReplaceAllString(s, "$1")
	s = reRSTRef.ReplaceAllString(s, "$1")
	s = html.UnescapeString(reHTMLTag.ReplaceAllString(s, ""))
	s = reBold.ReplaceAllString(s, "$1")
	s = reUnder.ReplaceAllString(s, "$1$2")
	s = reEm.ReplaceAllString(s, "$1$2")
	s = strings.ReplaceAll(s, "``", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(reSpaces.ReplaceAllString(s, " "))
}

func splitLines(s string) []string { return strings.Split(s, "\n") }

func indentOf(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4 - n%4
		default:
			return n
		}
	}
	return n
}

func isListItem(t string) bool {
	if len(t) > 1 && strings.ContainsRune("-*+", rune(t[0])) && t[1] == ' ' {
		return true
	}
	i := 0
	for i < len(t) && i < 9 && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	return i > 0 && i+1 < len(t) && (t[i] == '.' || t[i] == ')') && t[i+1] == ' '
}

func repeatedOf(t string, chars string, minLen int) bool {
	t = strings.TrimSpace(t)
	if len(t) < minLen || !strings.ContainsRune(chars, rune(t[0])) {
		return false
	}
	return strings.Trim(t, t[:1]) == ""
}

// cleanMDLine normalises block-level prefixes of one prose line.
func cleanMDLine(t string) string {
	for strings.HasPrefix(t, ">") {
		t = strings.TrimSpace(t[1:])
	}
	if len(t) > 1 && (t[0] == '*' || t[0] == '+') && t[1] == ' ' {
		t = "-" + t[1:]
	}
	if strings.HasPrefix(t, "|") {
		if strings.Trim(t, "|:- ") == "" {
			return ""
		}
		t = strings.TrimSpace(strings.ReplaceAll(strings.Trim(t, "|"), "|", " · "))
	}
	return t
}

// headingStack tracks the heading chain by level.
type headingStack [7]string

func (h *headingStack) push(level int, text string) []string {
	h[level] = text
	for i := level + 1; i < len(h); i++ {
		h[i] = ""
	}
	var chain []string
	for i := 1; i <= level; i++ {
		if h[i] != "" {
			chain = append(chain, h[i])
		}
	}
	return chain
}

// parseMarkdown splits Markdown into sections (ATX and setext headings,
// fenced and indented code, HTML comments, front matter).
func parseMarkdown(text, title string) []*section {
	lines := splitLines(text)
	cur := &section{chain: nil, line: 1}
	secs := []*section{cur}
	var hs headingStack
	var para []string
	flush := func() {
		if len(para) > 0 {
			cur.prose = append(cur.prose, strings.Join(para, " "))
			para = nil
		}
	}
	newSection := func(level int, heading string, line int) {
		flush()
		cur = &section{chain: hs.push(level, cleanInline(heading)), level: level, line: line}
		secs = append(secs, cur)
	}
	i := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" { // front matter
		for j := 1; j < len(lines); j++ {
			if t := strings.TrimSpace(lines[j]); t == "---" || t == "..." {
				i = j + 1
				break
			}
		}
	}
	lastBlank, inList, inComment := true, false, false
	for ; i < len(lines); i++ {
		ln := lines[i]
		t := strings.TrimSpace(ln)
		ind := indentOf(ln)
		if inComment {
			if strings.Contains(t, "-->") {
				inComment = false
			}
			continue
		}
		if strings.HasPrefix(t, "<!--") {
			inComment = !strings.Contains(t[4:], "-->")
			continue
		}
		if ind <= 3 && (strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")) {
			flush()
			ch := t[:1]
			n := len(t) - len(strings.TrimLeft(t, ch))
			lang := strings.Fields(strings.Trim(t[n:], " {}.") + " ")
			var buf []string
			for i++; i < len(lines); i++ {
				c := strings.TrimSpace(lines[i])
				if strings.HasPrefix(c, strings.Repeat(ch, n)) && strings.Trim(c, ch) == "" {
					break
				}
				buf = append(buf, dedentN(lines[i], ind))
			}
			l := ""
			if len(lang) > 0 {
				l = lang[0]
			}
			addCode(cur, l, strings.Join(buf, "\n"))
			lastBlank = true
			continue
		}
		if t == "" {
			flush()
			lastBlank = true
			continue
		}
		if ind <= 3 && strings.HasPrefix(t, "#") {
			n := len(t) - len(strings.TrimLeft(t, "#"))
			if n <= 6 && (len(t) == n || t[n] == ' ' || t[n] == '\t') {
				h := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(t[n:]), "#"))
				newSection(n, h, i+1)
				lastBlank, inList = true, false
				continue
			}
		}
		if ind <= 3 && lastBlank && len(para) == 0 && i+1 < len(lines) && !isListItem(t) {
			if nx := lines[i+1]; indentOf(nx) <= 3 && (repeatedOf(nx, "=", 1) || repeatedOf(nx, "-", 2)) {
				lvl := 1
				if strings.TrimSpace(nx)[0] == '-' {
					lvl = 2
				}
				newSection(lvl, t, i+1)
				i++
				lastBlank, inList = true, false
				continue
			}
		}
		if ind >= 4 && lastBlank && !inList && len(para) == 0 {
			var buf []string
			j := i
			for ; j < len(lines) && (indentOf(lines[j]) >= 4 || strings.TrimSpace(lines[j]) == ""); j++ {
				buf = append(buf, dedentN(lines[j], 4))
			}
			addCode(cur, "", strings.TrimRight(strings.Join(buf, "\n"), "\n "))
			i = j - 1
			lastBlank = true
			continue
		}
		if ind <= 3 && (repeatedOf(t, "-", 3) || repeatedOf(t, "*", 3) || repeatedOf(t, "_", 3)) {
			flush()
			lastBlank = true
			continue
		}
		if isListItem(t) {
			inList = true
		} else if lastBlank && ind == 0 {
			inList = false
		}
		if c := cleanMDLine(t); c != "" {
			para = append(para, c)
		}
		lastBlank = false
	}
	flush()
	return secs
}

func dedentN(s string, n int) string {
	for n > 0 && len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
		n--
	}
	return s
}

func addCode(s *section, lang, code string) {
	code = strings.Trim(code, "\n")
	if strings.TrimSpace(code) == "" {
		return
	}
	if len(code) > codeBlockMax {
		code = code[:codeBlockMax]
		if i := strings.LastIndexByte(code, '\n'); i > 0 {
			code = code[:i]
		}
	}
	s.code = append(s.code, CodeBlock{Lang: normLang(lang), Code: code})
}

// normLang canonicalises fence languages.
func normLang(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	switch l {
	case "golang":
		return "go"
	case "js", "mjs", "cjs", "node":
		return "javascript"
	case "ts":
		return "typescript"
	case "py", "python3", "ipython", "ipython3", "pycon":
		return "python"
	case "sh", "shell", "zsh", "console", "shell-session", "shellsession", "terminal":
		return "bash"
	case "yml":
		return "yaml"
	case "ps", "ps1", "pwsh":
		return "powershell"
	}
	return l
}

// langFamily groups languages for main-language matching.
func langFamily(l string) string {
	switch normLang(l) {
	case "javascript", "typescript", "jsx", "tsx":
		return "javascript"
	case "bash", "powershell", "bat", "cmd", "fish":
		return "shell"
	}
	return normLang(l)
}

// stripMDX removes import/export lines, JSX comments and tags (keeping their
// text) outside code fences, preserving line numbers.
func stripMDX(text string) string {
	lines := splitLines(text)
	var out, chunk []string
	inFence := false
	fence := ""
	flushChunk := func() {
		if len(chunk) == 0 {
			return
		}
		s := reMDXBlock.ReplaceAllStringFunc(strings.Join(chunk, "\n"), func(m string) string {
			return strings.Repeat("\n", strings.Count(m, "\n"))
		})
		out = append(out, strings.Split(s, "\n")...)
		chunk = nil
	}
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if inFence {
			out = append(out, ln)
			if strings.HasPrefix(t, fence) {
				inFence = false
			}
			continue
		}
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			flushChunk()
			inFence, fence = true, t[:3]
			out = append(out, ln)
			continue
		}
		if strings.HasPrefix(t, "import ") || strings.HasPrefix(t, "export ") {
			ln = ""
		}
		chunk = append(chunk, ln)
	}
	flushChunk()
	return strings.Join(out, "\n")
}

// notebookMarkdown renders a Jupyter notebook as Markdown with fenced code.
func notebookMarkdown(data []byte) string {
	var nb struct {
		Cells []struct {
			CellType string          `json:"cell_type"`
			Source   json.RawMessage `json:"source"`
		} `json:"cells"`
		Metadata struct {
			Kernelspec   struct{ Language string } `json:"kernelspec"`
			LanguageInfo struct{ Name string }     `json:"language_info"`
		} `json:"metadata"`
	}
	if json.Unmarshal(data, &nb) != nil {
		return ""
	}
	lang := nb.Metadata.LanguageInfo.Name
	if lang == "" {
		lang = nb.Metadata.Kernelspec.Language
	}
	if lang == "" {
		lang = "python"
	}
	var b strings.Builder
	for _, c := range nb.Cells {
		var src string
		var parts []string
		if json.Unmarshal(c.Source, &parts) == nil {
			src = strings.Join(parts, "")
		} else {
			_ = json.Unmarshal(c.Source, &src)
		}
		src = normalizeNewlines(src)
		switch c.CellType {
		case "markdown":
			b.WriteString(src + "\n\n")
		case "code":
			if strings.TrimSpace(src) != "" {
				b.WriteString("```" + lang + "\n" + strings.TrimRight(src, "\n") + "\n```\n\n")
			}
		}
	}
	return b.String()
}

// ---- reStructuredText ----

var (
	reRSTDirective = regexp.MustCompile(`^\.\.\s+([A-Za-z0-9_:-]+)::\s*(.*)$`)
	rstAdorn       = "=-~^\"'`#*+:._!$%&,/;<>?@\\|"
)

func isAdornment(t string) bool { return repeatedOf(t, rstAdorn, 3) && indentOf(t) == 0 }

// looksLikeRST detects reStructuredText in .txt files and package metadata.
func looksLikeRST(text string) bool {
	lines := splitLines(text)
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if reRSTDirective.MatchString(t) {
			return true
		}
		if i+1 < len(lines) && t != "" && indentOf(ln) == 0 && !isAdornment(t) &&
			repeatedOf(lines[i+1], "=-~^*#", 3) && len(strings.TrimSpace(lines[i+1])) >= utf8.RuneCountInString(t) {
			return true
		}
	}
	return false
}

var rstProseDirectives = map[string]bool{
	"note": true, "warning": true, "tip": true, "important": true, "hint": true, "caution": true,
	"danger": true, "attention": true, "error": true, "admonition": true, "seealso": true,
	"versionadded": true, "versionchanged": true, "deprecated": true, "topic": true, "rubric": true,
}

// parseRST splits reStructuredText into sections.
func parseRST(text, title string) []*section {
	lines := splitLines(text)
	cur := &section{line: 1}
	secs := []*section{cur}
	var hs headingStack
	var styles []string
	var para []string
	defLang := ""
	literalNext, paraIndent := false, 0
	flush := func() {
		if len(para) > 0 {
			cur.prose = append(cur.prose, strings.Join(para, " "))
			para = nil
		}
	}
	heading := func(style, text string, line int) {
		flush()
		lvl := slicesIndex(styles, style)
		if lvl < 0 {
			styles = append(styles, style)
			lvl = len(styles) - 1
		}
		lvl = min(lvl+1, 6)
		cur = &section{chain: hs.push(lvl, cleanInline(text)), level: lvl, line: line}
		secs = append(secs, cur)
	}
	// block collects the indented block after line i (lines indented > base).
	block := func(i, base int) ([]string, int) {
		var buf []string
		j := i
		for ; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) != "" && indentOf(lines[j]) <= base {
				break
			}
			buf = append(buf, lines[j])
		}
		minInd := -1
		for _, b := range buf {
			if strings.TrimSpace(b) != "" && (minInd < 0 || indentOf(b) < minInd) {
				minInd = indentOf(b)
			}
		}
		for k := range buf {
			buf[k] = dedentN(buf[k], minInd)
		}
		return buf, j
	}
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		t := strings.TrimSpace(ln)
		ind := indentOf(ln)
		if t == "" {
			flush()
			continue
		}
		if literalNext && ind > paraIndent {
			literalNext = false
			flush()
			buf, j := block(i, paraIndent)
			addCode(cur, defLang, strings.Join(buf, "\n"))
			i = j - 1
			continue
		}
		literalNext = false
		if isAdornment(t) && i+2 < len(lines) && strings.TrimSpace(lines[i+1]) != "" && strings.TrimSpace(lines[i+2]) == t {
			heading(t[:1]+"o", strings.TrimSpace(lines[i+1]), i+2)
			i += 2
			continue
		}
		if ind == 0 && !isAdornment(t) && i+1 < len(lines) && isAdornment(lines[i+1]) {
			heading(strings.TrimSpace(lines[i+1])[:1], t, i+1)
			i++
			continue
		}
		if m := reRSTDirective.FindStringSubmatch(t); m != nil {
			flush()
			name := strings.ToLower(m[1])
			switch {
			case name == "code-block" || name == "code" || name == "sourcecode":
				j := i + 1
				for j < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[j]), ":") && indentOf(lines[j]) > ind {
					j++
				}
				buf, end := block(j, ind)
				lang := m[2]
				if lang == "" {
					lang = defLang
				}
				addCode(cur, lang, strings.Join(buf, "\n"))
				i = end - 1
			case name == "highlight":
				defLang = m[2]
			case rstProseDirectives[name]:
				if m[2] != "" {
					para = append(para, m[2])
				}
			default: // toctree, image, include, ...: skip with its body
				_, end := block(i+1, ind)
				i = end - 1
			}
			continue
		}
		if strings.HasPrefix(t, "..") { // comment, target or substitution
			_, end := block(i+1, ind)
			i = end - 1
			continue
		}
		if strings.HasSuffix(t, "::") {
			literalNext, paraIndent = true, ind
			switch {
			case t == "::":
				t = ""
			case strings.HasSuffix(t, " ::"):
				t = strings.TrimSuffix(t, " ::")
			default:
				t = strings.TrimSuffix(t, ":")
			}
		}
		if t != "" {
			para = append(para, t)
		}
	}
	flush()
	return secs
}

// ---- OpenAPI / Swagger ----

var (
	reYAMLSpec = regexp.MustCompile(`(?m)^["']?(openapi|swagger)["']?\s*:`)
	httpVerbs  = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}
)

// parseOpenAPI returns one section per path+method, or nil if data is not a spec.
func parseOpenAPI(data []byte) []*section {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		if !bytes.Contains(data, []byte(`"openapi"`)) && !bytes.Contains(data, []byte(`"swagger"`)) {
			return nil
		}
	} else if !reYAMLSpec.Match(data) {
		return nil
	}
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	top := doc.Content[0]
	if nodeGet(top, "openapi") == nil && nodeGet(top, "swagger") == nil {
		return nil
	}
	var rawRoot any
	if top.Decode(&rawRoot) != nil {
		return nil
	}
	root, _ := normYAML(rawRoot).(map[string]any)
	api := str(dig(root, "info", "title"))
	if api == "" {
		api = "API"
	}
	base := str(dig(root, "servers", 0, "url"))
	if base == "" {
		if host := str(root["host"]); host != "" {
			scheme := str(dig(root, "schemes", 0))
			if scheme == "" {
				scheme = "https"
			}
			base = scheme + "://" + host + str(root["basePath"])
		} else {
			base = "http://localhost"
		}
	}
	paths := nodeGet(top, "paths")
	if paths == nil || paths.Kind != yaml.MappingNode {
		return nil
	}
	var secs []*section
	for i := 0; i+1 < len(paths.Content); i += 2 {
		p := paths.Content[i].Value
		item, _ := dig(root, "paths", p).(map[string]any)
		pathItem := paths.Content[i+1]
		for j := 0; j+1 < len(pathItem.Content); j += 2 {
			method := strings.ToLower(pathItem.Content[j].Value)
			if !slicesContains(httpVerbs, method) {
				continue
			}
			op, _ := item[method].(map[string]any)
			secs = append(secs, openAPIOperation(root, api, base, p, method, item, op, pathItem.Content[j].Line))
		}
	}
	return secs
}

func openAPIOperation(root map[string]any, api, base, p, method string, item, op map[string]any, line int) *section {
	verb := strings.ToUpper(method)
	sec := &section{chain: []string{api, verb + " " + p}, line: line}
	if s := str(op["summary"]); s != "" {
		sec.chain[1] += " - " + s
		sec.prose = append(sec.prose, s)
	}
	if d := str(op["description"]); d != "" {
		sec.prose = append(sec.prose, strings.Join(strings.Fields(d), " "))
	}
	if id := str(op["operationId"]); id != "" {
		sec.prose = append(sec.prose, "Operation ID: "+id+".")
	}
	var params []map[string]any
	for _, src := range []any{item["parameters"], op["parameters"]} {
		list, _ := src.([]any)
		for _, x := range list {
			if pm, ok := resolveRef(root, x, 0).(map[string]any); ok {
				params = append(params, pm)
			}
		}
	}
	var pdesc []string
	url := base + p
	var query, headers []string
	var body any
	for _, pm := range params {
		name, in := str(pm["name"]), str(pm["in"])
		schema := resolveRef(root, pm["schema"], 0)
		typ := str(pm["type"])
		if sm, ok := schema.(map[string]any); ok && typ == "" {
			typ = str(sm["type"])
		}
		d := fmt.Sprintf("%s (%s", name, in)
		if typ != "" {
			d += ", " + typ
		}
		if req, _ := pm["required"].(bool); req {
			d += ", required"
		}
		d += ")"
		if s := str(pm["description"]); s != "" {
			d += " " + strings.Join(strings.Fields(s), " ")
		}
		pdesc = append(pdesc, d)
		ex := pm["example"]
		if ex == nil && schema != nil {
			ex = exampleFor(root, schema, 0)
		}
		if ex == nil {
			ex = exampleFor(root, map[string]any{"type": typ}, 0)
		}
		switch in {
		case "path":
			if pm["example"] != nil {
				url = strings.ReplaceAll(url, "{"+name+"}", fmt.Sprint(pm["example"]))
			}
		case "query":
			if req, _ := pm["required"].(bool); req || pm["example"] != nil {
				query = append(query, name+"="+fmt.Sprint(ex))
			}
		case "header":
			headers = append(headers, name+": "+fmt.Sprint(ex))
		case "body":
			body = exampleFor(root, schema, 0)
		}
	}
	if len(pdesc) > 0 {
		sec.prose = append(sec.prose, "Parameters: "+strings.Join(pdesc, "; ")+".")
	}
	if rb, ok := resolveRef(root, op["requestBody"], 0).(map[string]any); ok {
		content, _ := rb["content"].(map[string]any)
		for _, ct := range sortedKeys(content) {
			mt, _ := content[ct].(map[string]any)
			if strings.Contains(ct, "json") || body == nil {
				if mt["example"] != nil {
					body = mt["example"]
				} else {
					body = exampleFor(root, mt["schema"], 0)
				}
				if strings.Contains(ct, "json") {
					break
				}
			}
		}
	}
	if resp, ok := op["responses"].(map[string]any); ok {
		var rs []string
		for _, code := range sortedKeys(resp) {
			r, _ := resolveRef(root, resp[code], 0).(map[string]any)
			rs = append(rs, strings.TrimSpace(code+" "+str(r["description"])))
		}
		if len(rs) > 0 {
			sec.prose = append(sec.prose, "Responses: "+strings.Join(rs, "; ")+".")
		}
	}
	if len(query) > 0 {
		url += "?" + strings.Join(query, "&")
	}
	cmd := []string{fmt.Sprintf("curl -X %s %q", verb, url)}
	if req, ok := op["security"].([]any); (ok && len(req) > 0) || (!ok && root["security"] != nil) {
		cmd = append(cmd, `  -H "Authorization: Bearer $TOKEN"`)
	}
	for _, h := range headers {
		cmd = append(cmd, fmt.Sprintf("  -H %q", h))
	}
	if body != nil {
		js, _ := json.MarshalIndent(body, "  ", "  ")
		cmd = append(cmd, `  -H "Content-Type: application/json"`, "  -d '"+strings.ReplaceAll(string(js), "'", `'\''`)+"'")
	}
	sec.code = []CodeBlock{{Lang: "bash", Code: strings.Join(cmd, " \\\n")}}
	return sec
}

func nodeGet(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// normYAML converts map[any]any (non-string YAML keys) to map[string]any.
func normYAML(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			t[k] = normYAML(x)
		}
		return t
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, x := range t {
			m[fmt.Sprint(k)] = normYAML(x)
		}
		return m
	case []any:
		for i := range t {
			t[i] = normYAML(t[i])
		}
	}
	return v
}

func dig(v any, keys ...any) any {
	for _, k := range keys {
		switch kk := k.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[kk]
		case int:
			a, _ := v.([]any)
			if kk >= len(a) {
				return nil
			}
			v = a[kk]
		}
	}
	return v
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// resolveRef follows a local "$ref" (#/a/b) up to a small depth.
func resolveRef(root map[string]any, v any, depth int) any {
	m, ok := v.(map[string]any)
	if !ok || depth > 8 {
		return v
	}
	ref := str(m["$ref"])
	if !strings.HasPrefix(ref, "#/") {
		return v
	}
	var cur any = root
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		cur = dig(cur, part)
	}
	if cur == nil {
		return v
	}
	return resolveRef(root, cur, depth+1)
}

// exampleFor generates an example value from a JSON schema.
func exampleFor(root map[string]any, schema any, depth int) any {
	if depth > 6 {
		return nil
	}
	s, ok := resolveRef(root, schema, 0).(map[string]any)
	if !ok {
		return nil
	}
	for _, k := range []string{"example", "default"} {
		if s[k] != nil {
			return s[k]
		}
	}
	if e, ok := s["enum"].([]any); ok && len(e) > 0 {
		return e[0]
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		if alts, ok := s[k].([]any); ok && len(alts) > 0 {
			return exampleFor(root, alts[0], depth+1)
		}
	}
	if all, ok := s["allOf"].([]any); ok {
		out := map[string]any{}
		for _, a := range all {
			if m, ok := exampleFor(root, a, depth+1).(map[string]any); ok {
				for k, v := range m {
					out[k] = v
				}
			}
		}
		return out
	}
	typ := str(s["type"])
	if props, ok := s["properties"].(map[string]any); ok || typ == "object" {
		out := map[string]any{}
		for k, p := range props {
			out[k] = exampleFor(root, p, depth+1)
		}
		return out
	}
	switch typ {
	case "array":
		return []any{exampleFor(root, s["items"], depth+1)}
	case "integer":
		return 0
	case "number":
		return 0.0
	case "boolean":
		return true
	case "string":
		switch str(s["format"]) {
		case "date-time":
			return "2024-01-01T00:00:00Z"
		case "date":
			return "2024-01-01"
		case "email":
			return "user@example.com"
		case "uuid":
			return "00000000-0000-0000-0000-000000000000"
		}
		return "string"
	}
	return nil
}
