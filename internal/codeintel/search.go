package codeintel

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Match is one search hit. Line 0 means the path itself matched.
type Match struct {
	Repo     string   `json:"repo"`
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Column   int      `json:"column,omitempty"` // 1-based byte column
	Text     string   `json:"text,omitempty"`
	Before   []string `json:"before,omitempty"`
	After    []string `json:"after,omitempty"`
	Symbol   *Symbol  `json:"symbol,omitempty"` // set when the hit is a definition
	Branches []string `json:"branches,omitempty"`
	Score    float64  `json:"score"`
}

// SearchOptions bounds a search.
type SearchOptions struct {
	Query        string
	Max          int  // matches in total (default 50, at most 1000)
	PerFile      int  // matches per file (default 5)
	ContextLines int  // lines of context around each match (0-5)
	AllRepos     bool // search every registered repository, not only the workspace
}

// SearchResult is the ranked outcome of a search.
type SearchResult struct {
	Query      string   `json:"query"`
	Matches    []Match  `json:"matches"`
	Files      int      `json:"files"`     // files with at least one hit
	Truncated  bool     `json:"truncated"` // more hits exist than returned
	Indexed    bool     `json:"indexed"`   // false when an unindexed revision was scanned
	Repos      []string `json:"repos"`
	DurationMS int64    `json:"duration_ms"`
}

type fileHits struct {
	repo    string
	path    string
	matches []Match
	score   float64
}

func (o *SearchOptions) normalize() {
	if o.Max <= 0 {
		o.Max = 50
	}
	if o.Max > 1000 {
		o.Max = 1000
	}
	if o.PerFile <= 0 {
		o.PerFile = 5
	}
	if o.ContextLines < 0 {
		o.ContextLines = 0
	}
	if o.ContextLines > 5 {
		o.ContextLines = 5
	}
}

// candidates evaluates the literal plan against the trigram index. A nil
// map means every file is a candidate.
func (s *Shard) candidates(p *plan) map[int]bool {
	switch p.op {
	case planLit:
		starts := s.literalStarts(p.lit)
		if starts == nil {
			return nil
		}
		out := make(map[int]bool, len(starts))
		for f := range starts {
			out[f] = true
		}
		return out
	case planAnd:
		var acc map[int]bool
		for _, k := range p.kids {
			c := s.candidates(k)
			if c == nil {
				continue
			}
			if acc == nil {
				acc = c
				continue
			}
			for f := range acc {
				if !c[f] {
					delete(acc, f)
				}
			}
		}
		return acc
	case planOr:
		acc := map[int]bool{}
		for _, k := range p.kids {
			c := s.candidates(k)
			if c == nil {
				return nil
			}
			for f := range c {
				acc[f] = true
			}
		}
		return acc
	}
	return nil
}

// literalStarts finds the files and offsets where lit may start, using
// positional trigrams: every chosen trigram must occur at the right distance
// from the others. It returns nil when lit has no indexable trigram (every
// file is a candidate) and an empty map when nothing can match.
func (s *Shard) literalStarts(lit string) map[int][]int32 {
	b := []byte(lit)
	type tri struct {
		off  int
		buf  []byte
		cost int
	}
	var tris []tri
	seen := map[uint32]bool{}
	for i := 0; i+3 <= len(b); i++ {
		if !indexableTrigram(b, i) {
			continue
		}
		key := trigramAt(b, i)
		if seen[key] {
			continue
		}
		seen[key] = true
		buf, ok := s.Postings[key]
		if !ok {
			return map[int][]int32{}
		}
		tris = append(tris, tri{i, buf, postingCost(buf)})
	}
	if len(tris) == 0 {
		return nil
	}
	sort.Slice(tris, func(i, j int) bool { return tris[i].cost < tris[j].cost })
	if len(tris) > 4 {
		tris = tris[:4]
	}
	cur := map[int][]int32{}
	for f, offs := range decodePostings(tris[0].buf, nil) {
		for _, o := range offs {
			if st := int(o) - tris[0].off; st >= 0 {
				cur[f] = append(cur[f], int32(st))
			}
		}
	}
	for _, t := range tris[1:] {
		next := decodePostings(t.buf, func(f int) bool { _, ok := cur[f]; return ok })
		for f, starts := range cur {
			offs := next[f]
			kept := starts[:0]
			for _, st := range starts {
				want := st + int32(t.off)
				i := sort.Search(len(offs), func(i int) bool { return offs[i] >= want })
				if i < len(offs) && offs[i] == want {
					kept = append(kept, st)
				}
			}
			if len(kept) == 0 {
				delete(cur, f)
			} else {
				cur[f] = kept
			}
		}
		if len(cur) == 0 {
			break
		}
	}
	return cur
}

type searchScope struct {
	mask     uint64
	repoName string
	bonus    float64
}

// search runs q over the shard.
func (s *Shard) search(ctx context.Context, q *Query, scope searchScope, opts SearchOptions) []fileHits {
	cands := s.candidates(q.plan())
	if q.Type == "file" || q.Type == "symbol" {
		cands = nil // path and symbol-name matches are not content matches
	}
	var out []fileHits
	for fid := range s.Files {
		if cands != nil && !cands[fid] {
			continue
		}
		if fid%256 == 0 && ctx.Err() != nil {
			break
		}
		f := &s.Files[fid]
		if f.Branches&scope.mask == 0 || !q.fileAllowed(f.Path, f.Lang) {
			continue
		}
		hits := s.searchFile(q, fid, opts)
		if len(hits) == 0 {
			continue
		}
		fh := fileHits{repo: scope.repoName, path: f.Path, matches: hits}
		branches := s.BranchNames(f.Branches)
		if len(s.Branches) == 1 {
			branches = nil
		}
		for i := range fh.matches {
			fh.matches[i].Repo = scope.repoName
			fh.matches[i].Branches = branches
		}
		fh.score = fileScore(f.Path, f.Test, f.Generated, q, fh.matches) + scope.bonus
		out = append(out, fh)
	}
	return out
}

func (q *Query) fileAllowed(path, lang string) bool {
	for _, re := range q.Files {
		if !re.MatchString(path) {
			return false
		}
	}
	for _, re := range q.ExcludeFiles {
		if re.MatchString(path) {
			return false
		}
	}
	if len(q.Langs) > 0 {
		ok := false
		for _, l := range q.Langs {
			if l == lang {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// searchFile returns the scored hits in one file (at most opts.PerFile+1 so
// callers can tell a file was truncated).
func (s *Shard) searchFile(q *Query, fid int, opts SearchOptions) []Match {
	f := &s.Files[fid]
	re := q.re
	switch q.Type {
	case "file":
		if q.Pattern == "" || re.MatchString(f.Path) {
			return []Match{{Path: f.Path, Score: 10}}
		}
		return nil
	case "symbol":
		var out []Match
		for i := range f.Symbols {
			sym := f.Symbols[i]
			if !re.MatchString(sym.Name) && !re.MatchString(sym.FullName()) {
				continue
			}
			m := Match{Path: f.Path, Line: sym.Line, Text: strings.TrimSpace(s.lineText(fid, sym.Line)), Symbol: &sym}
			m.Score = matchScore(&sym, exactName(q, sym.Name), true)
			out = append(out, m)
		}
		sortMatches(out)
		return out
	}
	var out []Match
	lastLine := -1
	for _, loc := range re.FindAllIndex(f.Content, -1) {
		if loc[1] == loc[0] {
			continue
		}
		line, ls, le := s.lineAt(fid, loc[0])
		matched := string(f.Content[loc[0]:min(loc[1], le)])
		sym := symbolOnLine(f.Symbols, line, matched)
		score := matchScore(sym, sym != nil && exactName(q, sym.Name), wordBounded(f.Content, loc[0], loc[1]))
		if line == lastLine {
			// Keep the best hit on a line (e.g. "Serve" over the "Serve" in "Server").
			if prev := &out[len(out)-1]; score > prev.Score {
				prev.Column, prev.Symbol, prev.Score = loc[0]-ls+1, sym, score
			}
			continue
		}
		lastLine = line
		if len(out) > 200 {
			break
		}
		m := Match{Path: f.Path, Line: line, Column: loc[0] - ls + 1, Text: clip(strings.TrimRight(string(f.Content[ls:le]), " \t"), 400), Symbol: sym, Score: score}
		if opts.ContextLines > 0 {
			for n := max(1, line-opts.ContextLines); n < line; n++ {
				m.Before = append(m.Before, clip(s.lineText(fid, n), 400))
			}
			total := len(s.lineStarts(fid))
			for n := line + 1; n <= min(total, line+opts.ContextLines); n++ {
				m.After = append(m.After, clip(s.lineText(fid, n), 400))
			}
		}
		out = append(out, m)
	}
	if !q.Regexp && q.Pattern != "" && re.MatchString(f.Path) {
		out = append(out, Match{Path: f.Path, Score: 12})
	}
	sortMatches(out)
	return out
}

// symbolOnLine returns the definition on line whose name the matched text
// contains (or that contains the matched text).
func symbolOnLine(syms []Symbol, line int, matched string) *Symbol {
	lm := strings.ToLower(matched)
	for _, pass := range []bool{true, false} {
		for i := range syms {
			if syms[i].Line != line {
				continue
			}
			ln := strings.ToLower(syms[i].Name)
			if (pass && strings.Contains(lm, ln)) || (!pass && strings.Contains(ln, lm)) {
				sc := syms[i]
				return &sc
			}
		}
	}
	return nil
}

func exactName(q *Query, name string) bool {
	if q.Regexp {
		loc := q.re.FindStringIndex(name)
		return loc != nil && loc[0] == 0 && loc[1] == len(name)
	}
	if q.CaseSensitive {
		return name == q.Pattern
	}
	return strings.EqualFold(name, q.Pattern)
}

func wordBounded(c []byte, a, b int) bool {
	isWord := func(x byte) bool {
		return x == '_' || x >= '0' && x <= '9' || x >= 'a' && x <= 'z' || x >= 'A' && x <= 'Z'
	}
	return (a == 0 || !isWord(c[a-1])) && (b >= len(c) || !isWord(c[b]))
}

// matchScore ranks definitions far above plain mentions, the way Zoekt
// boosts ctags symbol hits.
func matchScore(sym *Symbol, exact, word bool) float64 {
	score := 1.0
	if word {
		score += 4
	}
	if sym != nil {
		score += 50
		if exact {
			score += 50
		}
		switch sym.Kind {
		case "func", "method", "type", "struct", "interface", "class", "trait", "enum":
			score += 10
		case "field":
			score -= 20
		}
	}
	return score
}

func fileScore(path string, test, generated bool, q *Query, ms []Match) float64 {
	best := 0.0
	for _, m := range ms {
		if m.Score > best {
			best = m.Score
		}
	}
	score := best + 0.5*float64(min(len(ms), 10))
	if test {
		score -= 8
	}
	if generated {
		score -= 15
	}
	if q.Pattern != "" && !q.Regexp {
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		if strings.EqualFold(base, q.Pattern) {
			score += 20
		}
	}
	return score - float64(len(path))/500
}

func sortMatches(ms []Match) {
	sort.SliceStable(ms, func(i, j int) bool {
		if ms[i].Score != ms[j].Score {
			return ms[i].Score > ms[j].Score
		}
		return ms[i].Line < ms[j].Line
	})
}

// rankHits orders files best-first and flattens them into at most opts.Max
// matches, keeping each file's hits together.
func rankHits(all []fileHits, opts SearchOptions) ([]Match, int, bool) {
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		if all[i].repo != all[j].repo {
			return all[i].repo < all[j].repo
		}
		return all[i].path < all[j].path
	})
	var out []Match
	truncated := false
	for _, fh := range all {
		ms := fh.matches
		if len(ms) > opts.PerFile {
			ms = ms[:opts.PerFile]
			truncated = true
		}
		for _, m := range ms {
			if len(out) >= opts.Max {
				return out, len(all), true
			}
			out = append(out, m)
		}
	}
	return out, len(all), truncated
}

// scanRevision searches a commit that is not in the index by reading its
// blobs through git (the unindexed fallback).
func scanRevision(ctx context.Context, root, repoName, rev string, q *Query, opts SearchOptions) ([]fileHits, error) {
	commit, err := gitOutput(ctx, root, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("rev %q: %w", rev, err)
	}
	blobs, err := listRevision(ctx, root, strings.TrimSpace(commit), LoadIgnore(root))
	if err != nil {
		return nil, err
	}
	reader, err := newBlobReader(ctx, root)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	lit := literalPrefilter(q)
	var out []fileHits
	for _, b := range blobs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if !q.fileAllowed(b.Path, langOf(b.Path)) {
			continue
		}
		if q.Type == "file" {
			if q.Pattern == "" || q.re.MatchString(b.Path) {
				out = append(out, fileHits{repo: repoName, path: b.Path, matches: []Match{{Repo: repoName, Path: b.Path, Score: 10, Branches: []string{rev}}}, score: 10})
			}
			continue
		}
		content, err := reader.Read(b.Blob)
		if err != nil {
			return out, err
		}
		if looksBinary(content) || (lit != nil && !lit.Match(content)) {
			continue
		}
		tmp := &Shard{Files: []FileEntry{{Path: b.Path, Content: content, Lang: langOf(b.Path), Test: isTestPath(b.Path), Generated: looksGenerated(b.Path, content), Symbols: extractSymbols(b.Path, content), Branches: 1}}, Branches: []string{rev}}
		hits := tmp.searchFile(q, 0, opts)
		if len(hits) == 0 {
			continue
		}
		for i := range hits {
			hits[i].Repo = repoName
			hits[i].Branches = []string{rev}
		}
		f := &tmp.Files[0]
		out = append(out, fileHits{repo: repoName, path: b.Path, matches: hits, score: fileScore(b.Path, f.Test, f.Generated, q, hits)})
	}
	return out, nil
}

// literalPrefilter is a cheap byte test that must pass before running the
// full pattern on unindexed content.
func literalPrefilter(q *Query) *regexp.Regexp {
	if q.Type == "symbol" || q.Pattern == "" {
		return nil
	}
	if !q.Regexp {
		return q.re
	}
	return nil
}
