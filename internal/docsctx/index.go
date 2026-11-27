package docsctx

import (
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode"
)

const (
	bm25K1      = 1.2
	bm25B       = 0.75
	titleWeight = 3
	minRelevant = 0.05
	dupJaccard  = 0.85
	separator   = "----------------------------------------"
)

// index is one library version's snippets plus BM25 statistics.
type index struct {
	fingerprint string
	entries     []entry
	vectors     [][]float32
	checked     atomic.Int64 // unix nanos of the last fingerprint check

	tf    []map[string]float64
	dl    []float64
	avgdl float64
	df    map[string]int
}

// prepare computes BM25 statistics (title x3, prose, code identifiers).
func (ix *index) prepare() {
	ix.tf = make([]map[string]float64, len(ix.entries))
	ix.dl = make([]float64, len(ix.entries))
	ix.df = map[string]int{}
	total := 0.0
	for i, e := range ix.entries {
		m := map[string]float64{}
		for _, t := range tokenize(e.Title) {
			m[t] += titleWeight
		}
		for _, t := range tokenize(e.Body) {
			m[t]++
		}
		for _, c := range e.Code {
			for _, t := range tokenize(c.Code) {
				m[t]++
			}
		}
		for t, f := range m {
			ix.dl[i] += f
			ix.df[t]++
		}
		ix.tf[i] = m
		total += ix.dl[i]
	}
	if len(ix.entries) > 0 {
		ix.avgdl = total / float64(len(ix.entries))
	}
}

func (ix *index) bm25(q []string) []float64 {
	scores := make([]float64, len(ix.entries))
	n := float64(len(ix.entries))
	for _, t := range q {
		df := float64(ix.df[t])
		if df == 0 {
			continue
		}
		idf := math.Log(1 + (n-df+0.5)/(df+0.5))
		for i, m := range ix.tf {
			f := m[t]
			if f == 0 {
				continue
			}
			norm := 1 - bm25B + bm25B*ix.dl[i]/math.Max(ix.avgdl, 1)
			scores[i] += idf * f * (bm25K1 + 1) / (f + bm25K1*norm)
		}
	}
	return scores
}

var stopwords = map[string]bool{
	"the": true, "and": true, "or": true, "of": true, "to": true, "in": true, "is": true, "it": true,
	"for": true, "on": true, "with": true, "as": true, "by": true, "an": true, "be": true, "are": true,
	"this": true, "that": true, "how": true, "do": true, "can": true, "from": true, "at": true, "use": true,
	"what": true, "you": true, "your": true, "if": true, "we": true, "not": true, "using": true,
}

// tokenize lowercases, splits on non-alphanumerics and camelCase/snake_case,
// keeps whole identifiers too, drops stopwords and applies light stemming.
func tokenize(s string) []string {
	var out []string
	emit := func(w string) {
		w = strings.ToLower(w)
		if len(w) < 2 || stopwords[w] {
			return
		}
		out = append(out, stem(w))
	}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		parts := splitCamel(w)
		for _, p := range parts {
			emit(p)
		}
		if len(parts) > 1 {
			emit(w)
		}
	}
	return out
}

func splitCamel(w string) []string {
	rs := []rune(w)
	var parts []string
	start := 0
	for i := 1; i < len(rs); i++ {
		prev, cur := rs[i-1], rs[i]
		next := rune(0)
		if i+1 < len(rs) {
			next = rs[i+1]
		}
		if (unicode.IsLower(prev) && unicode.IsUpper(cur)) ||
			(unicode.IsUpper(prev) && unicode.IsUpper(cur) && unicode.IsLower(next)) ||
			(unicode.IsLetter(prev) != unicode.IsLetter(cur) && unicode.IsDigit(prev) != unicode.IsDigit(cur) && len(rs) > 3) {
			parts = append(parts, string(rs[start:i]))
			start = i
		}
	}
	return append(parts, string(rs[start:]))
}

func stem(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		return w[:len(w)-1]
	}
	return w
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	out := xs[:0:0]
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

type scored struct {
	entry
	score float64
}

// rank scores entries: relevance (BM25, optionally blended with cosine
// similarity) reranked with a code-quality prior.
func (s *Store) rank(ctx context.Context, ix *index, query, lang string) ([]scored, string) {
	q := uniq(tokenize(query))
	rel := ix.bm25(q)
	normalize(rel)
	ranking := "bm25"
	if s.opts.Embedder != nil && len(ix.vectors) == len(ix.entries) && len(ix.entries) > 0 && strings.TrimSpace(query) != "" {
		if qv, err := s.opts.Embedder.Embed(ctx, []string{query}); err == nil && len(qv) == 1 {
			for i, v := range ix.vectors {
				rel[i] = 0.5*math.Max(0, cosine(qv[0], v)) + 0.5*rel[i]
			}
			normalize(rel)
			ranking = "embeddings+bm25"
		}
	}
	emptyQuery := len(q) == 0 && ranking == "bm25"
	out := make([]scored, 0, len(ix.entries))
	for i, e := range ix.entries {
		if !emptyQuery && rel[i] < minRelevant {
			continue
		}
		out = append(out, scored{e, 0.8*rel[i] + 0.2*codeQuality(e.Code, lang)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	return out, ranking
}

func normalize(xs []float64) {
	hi := 0.0
	for _, x := range xs {
		hi = math.Max(hi, x)
	}
	if hi > 0 {
		for i := range xs {
			xs[i] /= hi
		}
	}
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

var (
	reImport = regexp.MustCompile(`(?m)^\s*(import\b|from\s+\S+\s+import\b|package\s+\w|require\(|const\s+\w+\s*=\s*require|use\s+\w|#include|using\s+\w)`)
	reCall   = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_.]*\(`)
)

// codeQuality rewards runnable-looking examples in the library's language.
func codeQuality(code []CodeBlock, lang string) float64 {
	best := 0.0
	for _, c := range code {
		q := 0.4
		var lines, prompts int
		for _, l := range strings.Split(c.Code, "\n") {
			if t := strings.TrimSpace(l); t != "" {
				lines++
				if strings.HasPrefix(t, "$ ") || strings.HasPrefix(t, "> ") || strings.HasPrefix(t, "PS>") {
					prompts++
				}
			}
		}
		if lines > 1 {
			q += 0.15
		}
		if reImport.MatchString(c.Code) {
			q += 0.15
		}
		if reCall.MatchString(c.Code) {
			q += 0.1
		}
		if lang != "" && langFamily(codeLang(c)) == langFamily(lang) {
			q += 0.2
		}
		if prompts == lines {
			q -= 0.25
		}
		best = math.Max(best, math.Min(1, math.Max(0, q)))
	}
	return best
}

// codeLang returns the block language, guessing when the fence had none.
func codeLang(c CodeBlock) string {
	if c.Lang != "" {
		return c.Lang
	}
	code := c.Code
	switch {
	case strings.Contains(code, "package ") && strings.Contains(code, "func "), strings.Contains(code, ":= "):
		return "go"
	case strings.Contains(code, "def ") || strings.HasPrefix(strings.TrimSpace(code), "import ") && !strings.Contains(code, "from '"):
		return "python"
	case strings.Contains(code, "=>") || strings.Contains(code, "const ") || strings.Contains(code, "require("):
		return "javascript"
	case strings.HasPrefix(strings.TrimSpace(code), "$ "):
		return "bash"
	}
	return ""
}

func estimateTokens(s string) int { return (len(s) + 3) / 4 }

// formatSnippet renders a snippet block with the given code blocks.
func formatSnippet(sn Snippet, libID string, code []CodeBlock) string {
	var b strings.Builder
	b.WriteString("TITLE: " + sn.Title + "\n")
	if sn.Description != "" {
		b.WriteString("DESCRIPTION: " + sn.Description + "\n")
	}
	src := libID
	if sn.Version != "" {
		src += "@" + sn.Version
	}
	b.WriteString("SOURCE: " + src + " " + sn.Source + ":" + strconv.Itoa(sn.Line) + "\n")
	for _, c := range code {
		lang := codeLang(c)
		b.WriteString("\nLANGUAGE: " + lang + "\nCODE:\n```" + lang + "\n" + c.Code + "\n```\n")
	}
	return b.String()
}

// fitCode drops trailing code lines (then whole blocks) until the formatted
// snippet is at most maxLen bytes; ok is false if even no code won't fit.
func fitCode(sn Snippet, libID string, maxLen int) (string, []CodeBlock, bool) {
	code := append([]CodeBlock(nil), sn.Code...)
	for {
		txt := formatSnippet(sn, libID, code)
		if len(txt) <= maxLen {
			return txt, code, true
		}
		if len(code) == 0 {
			return "", nil, false
		}
		excess := len(txt) - maxLen
		last := &code[len(code)-1]
		lines := strings.Split(strings.TrimSuffix(last.Code, "\n..."), "\n")
		removed := 0
		for len(lines) > 0 && removed < excess {
			removed += len(lines[len(lines)-1]) + 1
			lines = lines[:len(lines)-1]
		}
		if len(lines) < 2 {
			code = code[:len(code)-1]
			continue
		}
		last.Code = strings.Join(lines, "\n") + "\n..."
	}
}

// render fills the budget with snippets in score order, skipping near-duplicates.
func render(ranked []scored, rules []string, libID string, budget int) (string, []Snippet) {
	var b strings.Builder
	limit := budget * 4 // estimateTokens(len) <= budget  <=>  len <= 4*budget
	if len(rules) > 0 {
		r := "Rules:\n"
		for _, x := range rules {
			r += "- " + x + "\n"
		}
		r += "\n" + separator + "\n\n"
		if len(r) > limit {
			r = truncate(r, limit-len("…")-1)
		}
		b.WriteString(r)
	}
	var picked []Snippet
	var sets []map[string]bool
	for _, c := range ranked {
		set := tokenSet(c.entry)
		dup := false
		for _, o := range sets {
			if jaccard(set, o) >= dupJaccard {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		sep := ""
		if len(picked) > 0 {
			sep = "\n" + separator + "\n\n"
		}
		room := limit - b.Len() - len(sep)
		txt := formatSnippet(c.Snippet, libID, c.Code)
		sn := c.Snippet
		truncated := false
		if len(txt) > room {
			var code []CodeBlock
			var ok bool
			if txt, code, ok = fitCode(c.Snippet, libID, room); !ok {
				continue
			}
			sn.Code, truncated = code, true
		}
		b.WriteString(sep + txt)
		sn.Score, sn.Tokens = c.score, estimateTokens(txt)
		picked = append(picked, sn)
		sets = append(sets, set)
		if truncated || limit-b.Len() < 64 {
			break
		}
	}
	return b.String(), picked
}

func tokenSet(e entry) map[string]bool {
	m := map[string]bool{}
	for _, t := range tokenize(e.Title + " " + e.Description) {
		m[t] = true
	}
	for _, c := range e.Code {
		for _, t := range tokenize(c.Code) {
			m[t] = true
		}
	}
	return m
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	inter := 0
	for t := range a {
		if b[t] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// ---- persistence ----

type cacheFile struct {
	Format      int
	Fingerprint string
	Entries     []entry
	Vectors     [][]float32
}

func (s *Store) cachePath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(s.opts.CacheDir, "docsctx-"+hex.EncodeToString(sum[:12])+".gob")
}

func (s *Store) loadCache(key, fingerprint string) *index {
	if s.opts.CacheDir == "" {
		return nil
	}
	f, err := os.Open(s.cachePath(key))
	if err != nil {
		return nil
	}
	defer f.Close()
	var c cacheFile
	if gob.NewDecoder(f).Decode(&c) != nil || c.Format != cacheFormat || c.Fingerprint != fingerprint {
		return nil
	}
	ix := &index{fingerprint: c.Fingerprint, entries: c.Entries, vectors: c.Vectors}
	if len(ix.vectors) != len(ix.entries) {
		ix.vectors = nil
	}
	ix.prepare()
	return ix
}

// saveCache writes the index atomically; failures only cost a rebuild later.
func (s *Store) saveCache(key string, ix *index) {
	if s.opts.CacheDir == "" {
		return
	}
	if os.MkdirAll(s.opts.CacheDir, 0o755) != nil {
		return
	}
	dst := s.cachePath(key)
	tmp, err := os.CreateTemp(s.opts.CacheDir, ".docsctx-*.tmp")
	if err != nil {
		return
	}
	err = gob.NewEncoder(tmp).Encode(cacheFile{Format: cacheFormat, Fingerprint: ix.fingerprint, Entries: ix.entries, Vectors: ix.vectors})
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
}
