package drift

// Intent drift, part 1: commitments.
//
// The behavioural detector in drift.go watches how the agent works. This
// half watches what it builds: it reads the session's stated intent (goal,
// plan, standing orders, the workspace's AGENTS.md / CLAUDE.md decisions),
// pulls out technology and structure commitments with fixed grammar rules,
// and checkIntent (intent.go) compares them with the repository.
//
// There is no list of technologies here. A commitment's terms are whatever
// words the plan uses ("no SQLite", "Go + Postgres only", "don't edit
// website/"); the repository side (inventory.go) derives its vocabulary from
// manifests and files. The rules below are English grammar, nothing more.

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Source is one piece of stated intent.
type Source struct {
	// Name says where the text came from: "goal", "plan", "standing order",
	// or a file name such as "AGENTS.md".
	Name string `json:"name"`
	// Path is the file the text was read from, when there is one.
	Path string `json:"path,omitempty"`
	Text string `json:"-"`
}

// CommitmentKind is the shape of a commitment.
type CommitmentKind string

const (
	// CommitForbid: the plan rules something out ("no SQLite", "don't use
	// Redis", "instead of MySQL", "don't edit website/").
	CommitForbid CommitmentKind = "forbid"
	// CommitExclusive: the plan restricts the stack ("Go + Postgres only",
	// "only use pnpm", "stick to Postgres").
	CommitExclusive CommitmentKind = "exclusive"
)

// Commitment is one technology or structure commitment found in a source.
type Commitment struct {
	Kind   CommitmentKind `json:"kind"`
	Source string         `json:"source"`
	Path   string         `json:"path,omitempty"`
	Line   int            `json:"line"`
	// Text is the clause the commitment came from, as written.
	Text string `json:"text"`
	// Terms are the words the commitment is about, lower-cased. A term with
	// a "/" is a path; one starting with "." is a file extension.
	Terms []string `json:"terms"`
}

// Grammar. Each pattern captures the object phrase of the commitment.
var (
	forbidVerbs   = `use|using|add|adding|introduce|adopt|depend on|rely on|ship|include|pull in|bring in|install|edit|touch|modify|change|write to|create|commit to`
	forbidPattern = []*regexp.Regexp{
		regexp.MustCompile(`\b(?:do not|don't|dont|does not|doesn't|must not|mustn't|should not|shouldn't|never|cannot|can't|won't|will not)\s+(?:ever\s+)?(?:` + forbidVerbs + `)\s+(.+)`),
		regexp.MustCompile(`\b(?:no|avoid|avoiding|without|forbid|ban)\s+(.+)`),
		regexp.MustCompile(`\binstead of\s+(.+)`),
		regexp.MustCompile(`(?:^|[,;(]\s*)not\s+(.+)`),
		regexp.MustCompile(`\breplace\s+(.+?)\s+with\b`),
		regexp.MustCompile(`\b(?:stop using|get rid of|move off|move away from|migrate off|migrate away from)\s+(.+)`),
	}
	// "<subject> is banned / forbidden / deprecated": the subject is the term.
	forbidSubject = regexp.MustCompile(`(.+?)\s+(?:is|are)\s+(?:banned|forbidden|not allowed|deprecated|off-limits|off limits|not to be used)\b`)

	// "<stack> only" at the end of a clause, "only <stack>", "exclusively
	// <stack>", "stick to <stack>".
	exclusiveTail = regexp.MustCompile(`(.+?)[\s-]only\s*(?:$|[,.;:)])`)
	exclusiveHead = []*regexp.Regexp{
		regexp.MustCompile(`\bonly\s+(?:use\s+|uses\s+|using\s+|run\s+|runs\s+)?(.+)`),
		regexp.MustCompile(`\bexclusively\s+(?:use\s+|uses\s+|on\s+|with\s+)?(.+)`),
		regexp.MustCompile(`\bstick(?:s)?\s+(?:to|with)\s+(.+)`),
	}
	// In "<subject> is Go + Postgres only" the stack is what follows the
	// last linking word.
	exclusiveLink = regexp.MustCompile(`\b(?:is|are|was|be|stays|stay|remains|remain|uses|use|using|on|in|with|runs|run)\b`)

	// Words that end an object phrase.
	phraseStop = map[string]bool{
		"when": true, "if": true, "unless": true, "because": true, "for": true, "to": true, "in": true,
		"on": true, "at": true, "by": true, "after": true, "before": true, "while": true, "so": true,
		"but": true, "that": true, "which": true, "who": true, "until": true, "since": true, "as": true,
		"from": true, "into": true, "is": true, "are": true, "was": true, "were": true, "be": true, "been": true, "has": true, "have": true, "had": true, "here": true, "there": true,
		"without": true, "instead": true, "except": true, "than": true,
		// A negation starts the next commitment, never continues this one.
		"no": true, "not": true, "never": true, "don": true, "do": true, "does": true,
		"must": true, "should": true, "cannot": true, "can": true, "will": true, "won": true, "avoid": true,
	}
	// Words that start a new clause after a comma ("no MySQL, use
	// Postgres"): verbs of instruction. Grammar, not technology.
	clauseStart = map[string]bool{
		"use": true, "using": true, "keep": true, "prefer": true, "run": true, "put": true, "ask": true,
		"post": true, "make": true, "let": true, "say": true, "check": true, "try": true,
		"always": true, "only": true, "then": true, "else": true, "otherwise": true, "we": true, "you": true,
		"it": true, "they": true, "i": true, "this": true, "these": true, "those": true,
	}
	// Words that join terms inside one object phrase.
	phraseJoin = map[string]bool{"and": true, "or": true, "nor": true, "plus": true}
	// Function words that are never a term.
	stopWords = map[string]bool{
		"a": true, "an": true, "the": true, "any": true, "more": true, "new": true, "other": true, "our": true,
		"your": true, "my": true, "their": true, "this": true, "that": true, "these": true, "those": true,
		"such": true, "extra": true, "additional": true, "further": true, "own": true, "same": true, "all": true,
		"of": true, "it": true, "them": true, "its": true, "one": true, "ones": true, "some": true, "each": true,
		"every": true, "longer": true, "matter": true, "way": true, "need": true, "needed": true, "else": true,
		"thing": true, "things": true, "anything": true, "nothing": true, "everything": true, "something": true,
		"we": true, "you": true, "i": true, "they": true, "he": true, "she": true, "us": true, "me": true,
		"yet": true, "ever": true, "just": true, "also": true, "even": true, "really": true, "very": true,
		"much": true, "many": true, "only": true, "use": true, "using": true, "used": true, "files": true, "file": true,
	}
	// Words inside a phrase: letters, digits and the punctuation names and
	// paths use (c++, c#, node.js, website/, .sqlite, @scope/pkg).
	wordPattern  = regexp.MustCompile(`[@.]?[a-z0-9][a-z0-9+#._/@-]*`)
	markdownJunk = strings.NewReplacer("`", "", "**", "", "__", "", "*", " ", "’", "'", "—", ", ", "–", ", ")
	listMarker   = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)]|#{1,6})\s+`)
)

// maxPhraseWords bounds an object phrase: a commitment names a handful of
// things ("Go + Postgres", "MySQL or SQLite"); a longer run is prose.
const maxPhraseWords = 6

// ExtractCommitments returns every commitment in the sources, in source
// order. Fenced code blocks are skipped.
func ExtractCommitments(sources []Source) []Commitment {
	var out []Commitment
	for _, src := range sources {
		for _, cl := range clauses(src.Text) {
			out = append(out, clauseCommitments(src, cl)...)
		}
	}
	return out
}

type clause struct {
	line int
	text string
}

// clauses splits text into sentence-sized clauses with their line numbers.
func clauses(text string) []clause {
	var out []clause
	fenced := false
	for i, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || trimmed == "" {
			continue
		}
		line := markdownJunk.Replace(listMarker.ReplaceAllString(trimmed, ""))
		for _, part := range splitSentences(line) {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, clause{line: i + 1, text: part})
			}
		}
	}
	return out
}

// splitSentences cuts at ". ", "; ", "! " and "? ", leaving dots inside
// names and versions (node.js, v1.2) alone.
func splitSentences(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s)-1; i++ {
		switch s[i] {
		case '.', ';', '!', '?':
			if s[i+1] == ' ' {
				out = append(out, s[start:i+1])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

func clauseCommitments(src Source, cl clause) []Commitment {
	lower := strings.ToLower(cl.text)
	var out []Commitment
	add := func(kind CommitmentKind, terms []string) {
		if len(terms) == 0 {
			return
		}
		out = append(out, Commitment{Kind: kind, Source: src.Name, Path: src.Path, Line: cl.line, Text: cl.text, Terms: terms})
	}

	var forbid []string
	for _, re := range forbidPattern {
		// The object group runs to the end of the clause, so a second
		// trigger inside it ("no Node changes, no SQLite") is found by
		// matching again from where the first object began.
		for pos := 0; pos < len(lower); {
			m := re.FindStringSubmatchIndex(lower[pos:])
			if m == nil {
				break
			}
			forbid = append(forbid, phraseTerms(lower[pos+m[2]:pos+m[3]], false, true)...)
			pos += max(m[2], 1)
		}
	}
	if m := forbidSubject.FindStringSubmatch(lower); m != nil {
		forbid = append(forbid, phraseTerms(lastWords(m[1], 3), false, true)...)
	}
	add(CommitForbid, uniqueSorted(forbid))

	var exclusive []string
	if m := exclusiveTail.FindStringSubmatch(lower); m != nil {
		subject := m[1]
		if locs := exclusiveLink.FindAllStringIndex(subject, -1); len(locs) > 0 {
			subject = subject[locs[len(locs)-1][1]:]
		}
		exclusive = append(exclusive, phraseTerms(lastWords(subject, maxPhraseWords), true, false)...)
	}
	for _, re := range exclusiveHead {
		if m := re.FindStringSubmatch(lower); m != nil {
			exclusive = append(exclusive, phraseTerms(m[1], false, false)...)
		}
	}
	add(CommitExclusive, uniqueSorted(exclusive))
	return out
}

// phraseTerms turns an object phrase into terms. It stops at the first word
// that ends a phrase (unless tail is set: the phrase already ends where the
// match ended) and drops function words.
//
// With dropHead, each noun phrase of two or more words loses its last word:
// in "no PostgreSQL service" or "no GUI windows" the last word is the
// generic head noun and the words before it say which one, so only those are
// terms. Noun phrases are separated by "and", "or", "nor", "plus", a comma,
// "+", "&" or "/" between words; "no MySQL or SQLite" keeps both.
func phraseTerms(phrase string, tail, dropHead bool) []string {
	if !tail {
		phrase = cutAtSentencePunct(phrase)
	}
	locs := wordPattern.FindAllStringIndex(phrase, -1)
	var terms, segment []string
	flush := func() {
		if dropHead && len(segment) > 1 {
			segment = segment[:len(segment)-1]
		}
		terms = append(terms, segment...)
		segment = nil
	}
	for i, loc := range locs {
		if i >= maxPhraseWords {
			break
		}
		if i > 0 && strings.ContainsAny(phrase[locs[i-1][1]:loc[0]], ",+&/") {
			flush()
		}
		w := strings.TrimRight(phrase[loc[0]:loc[1]], ".,-")
		if w == "" {
			continue
		}
		if !tail && phraseStop[w] {
			break
		}
		if phraseJoin[w] {
			flush()
			continue
		}
		if stopWords[w] || phraseStop[w] {
			continue
		}
		if !strings.ContainsAny(w, "abcdefghijklmnopqrstuvwxyz") {
			continue
		}
		// A hyphenated word ("hard-coded") stays one term, so it only
		// matches a name spelled the same way.
		segment = append(segment, w)
	}
	flush()
	return terms
}

// cutAtSentencePunct ends a phrase at punctuation that is not part of a
// word: a comma, semicolon, colon, bracket or quote, or a dot followed by a
// space or the end.
func cutAtSentencePunct(s string) string {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ';', ':', '!', '?', '(', ')', '[', ']', '"', '\'':
			return s[:i]
		case ',':
			// "MySQL, SQLite or Mongo" lists terms: the comma continues
			// the phrase only when a joining word follows later and the
			// next word does not start a new clause. "No MySQL, use
			// Postgres" and "no GUI windows, never launch X or Y" end at
			// the comma.
			rest := strings.TrimSpace(s[i+1:])
			first := rest
			if j := strings.IndexByte(rest, ' '); j >= 0 {
				first = rest[:j]
			}
			if first == "" || phraseStop[first] || clauseStart[first] || !hasJoinWord(rest) {
				return s[:i]
			}
		case '.':
			if i == len(s)-1 || s[i+1] == ' ' {
				return s[:i]
			}
		}
	}
	return s
}

// hasJoinWord: the text has "and", "or", "nor" or "plus" as a word.
func hasJoinWord(s string) bool {
	for _, w := range strings.Fields(s) {
		if phraseJoin[strings.Trim(w, ".,;:")] {
			return true
		}
	}
	return false
}

func lastWords(s string, n int) string {
	fields := strings.Fields(s)
	if len(fields) > n {
		fields = fields[len(fields)-n:]
	}
	return strings.Join(fields, " ")
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range in {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// textWords is every word of the sources, lower-cased, with the variants
// matchTerm compares (trailing version digits dropped). It decides whether
// the plan mentions a dependency or file type at all.
func textWords(sources []Source) map[string]bool {
	out := map[string]bool{}
	for _, src := range sources {
		for _, w := range wordPattern.FindAllString(strings.ToLower(markdownJunk.Replace(src.Text)), -1) {
			w = strings.TrimRight(w, ".,-")
			for _, piece := range splitName(w) {
				out[piece] = true
				out[stripDigits(piece)] = true
			}
			out[w] = true
		}
	}
	return out
}

// ReadStandingOrders reads the enabled orders of a standing-orders.jsonl
// file (internal/automation's format: one {"text","enabled"} object per
// line). A missing file is no orders.
func ReadStandingOrders(path string) ([]Source, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []Source
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var row struct {
			Text    string `json:"text"`
			Enabled bool   `json:"enabled"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(sc.Text())), &row) != nil || !row.Enabled || strings.TrimSpace(row.Text) == "" {
			continue
		}
		out = append(out, Source{Name: "standing order", Path: path, Text: row.Text})
	}
	return out, sc.Err()
}

// InstructionSources reads the named instruction files (AGENTS.md,
// CLAUDE.md, ...) from the workspace root. Missing files are skipped.
func InstructionSources(workspace string, names []string) []Source {
	var out []Source
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || workspace == "" {
			continue
		}
		path := name
		if !filepath.IsAbs(name) {
			path = filepath.Join(workspace, name)
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			continue
		}
		out = append(out, Source{Name: filepath.Base(name), Path: path, Text: string(data)})
	}
	return out
}

// SourceInput names everything one intent check reads.
type SourceInput struct {
	Workspace string
	// Home is the Overkill home; its standing-orders.jsonl is read.
	Home string
	// InstructionFiles are read from the workspace root (AGENTS.md, ...).
	InstructionFiles []string
	// Goal is the session goal text.
	Goal string
	// PlanTitle and PlanItems are the session plan (internal/plan).
	PlanTitle string
	PlanItems []string
	// PlanFiles are plan documents (a markdown plan picked in the app).
	PlanFiles []string
}

// GatherSources reads the intent sources. Unreadable or empty ones are
// skipped; the result can be empty.
func GatherSources(in SourceInput) []Source {
	var out []Source
	if g := strings.TrimSpace(in.Goal); g != "" {
		out = append(out, Source{Name: "goal", Text: g})
	}
	if text := strings.TrimSpace(strings.Join(append([]string{in.PlanTitle}, in.PlanItems...), "\n")); text != "" {
		out = append(out, Source{Name: "plan", Text: text})
	}
	for _, p := range in.PlanFiles {
		if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
			out = append(out, Source{Name: filepath.Base(p), Path: p, Text: string(data)})
		}
	}
	if in.Home != "" {
		if orders, err := ReadStandingOrders(filepath.Join(in.Home, "standing-orders.jsonl")); err == nil {
			out = append(out, orders...)
		}
	}
	return append(out, InstructionSources(in.Workspace, in.InstructionFiles)...)
}
