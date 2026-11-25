// Package repomap builds a ranked map of a repository: the files that matter
// most, with their key definitions, sized to a token budget.
//
// It follows the approach of Aider's repo map. Each source file is parsed
// for the symbols it defines and the identifiers it references (go/parser for
// Go; line-oriented extraction for JS/TS, Python, Rust and Java). Files form a
// graph where A→B means A references a symbol defined in B, weighted by how
// often, with very common names damped. PageRank over that graph, optionally
// personalised toward "focus" files, orders the files; the top ones are
// rendered with their signatures until the budget is spent.
package repomap

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultTokens is the budget used when Options.Tokens is zero.
const DefaultTokens = 1024

// charsPerToken approximates tokens from rendered characters.
const charsPerToken = 4

// Options configures one map build.
type Options struct {
	// Root is the workspace directory.
	Root string
	// Focus lists files (relative to Root, or absolute inside it) that the
	// ranking is personalised toward, e.g. the files currently being edited.
	Focus []string
	// Tokens is the output budget (≈4 characters per token).
	Tokens int
	// CacheDir holds per-workspace tag caches. Empty disables caching.
	CacheDir string
}

// RankedFile is one file with its PageRank score and selected definitions.
type RankedFile struct {
	Path string  `json:"path"`
	Rank float64 `json:"rank"`
	Defs []Def   `json:"defs,omitempty"`
}

// Map is the result of a build.
type Map struct {
	Root   string       `json:"root"`
	Files  []RankedFile `json:"files"` // every parsed file, best first
	Text   string       `json:"text"`  // rendered map within the budget
	Tokens int          `json:"tokens"`
	Shown  int          `json:"shown"` // files included in Text
	// Parsed and Cached count files re-parsed versus served from cache.
	Parsed int `json:"parsed"`
	Cached int `json:"cached"`
}

// Build lists, parses and ranks the workspace and renders the map.
func Build(ctx context.Context, opts Options) (*Map, error) {
	if strings.TrimSpace(opts.Root) == "" {
		return nil, errors.New("repomap: root is required")
	}
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		return nil, fmt.Errorf("repomap: %w", err)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("repomap: %s is not a directory", opts.Root)
	}
	budget := opts.Tokens
	if budget <= 0 {
		budget = DefaultTokens
	}
	files, err := listFiles(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("repomap: list files: %w", err)
	}
	sort.Strings(files)

	cache := loadCache(opts.CacheDir, root)
	tags := make(map[string]Tags, len(files))
	result := &Map{Root: root}
	for _, rel := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxFileBytes {
			continue
		}
		if entry, ok := cache.lookup(rel, info); ok {
			tags[rel] = entry
			result.Cached++
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || looksBinary(src) {
			continue
		}
		t := extract(rel, src)
		tags[rel] = t
		cache.store(rel, info, t)
		result.Parsed++
	}
	cache.prune(tags)
	cache.save()

	focus := normalizeFocus(root, opts.Focus, tags)
	ranks, defScore := rank(tags, focus)
	ordered := make([]string, 0, len(tags))
	for rel := range tags {
		ordered = append(ordered, rel)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ranks[ordered[i]] != ranks[ordered[j]] {
			return ranks[ordered[i]] > ranks[ordered[j]]
		}
		return ordered[i] < ordered[j]
	})
	for _, rel := range ordered {
		result.Files = append(result.Files, RankedFile{Path: rel, Rank: ranks[rel], Defs: keyDefs(tags[rel].Defs, defScore[rel])})
	}
	result.Text, result.Shown = render(result.Files, budget)
	result.Tokens = estimateTokens(result.Text)
	return result, nil
}

func estimateTokens(s string) int { return (len(s) + charsPerToken - 1) / charsPerToken }

func normalizeFocus(root string, focus []string, tags map[string]Tags) map[string]bool {
	out := map[string]bool{}
	for _, f := range focus {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		p := f
		if filepath.IsAbs(p) {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				continue
			}
			p = rel
		}
		p = filepath.ToSlash(filepath.Clean(p))
		if _, ok := tags[p]; ok {
			out[p] = true
		}
	}
	return out
}

// identWeight damps names that carry little signal about structure.
func identWeight(name string, definers int) float64 {
	w := 1.0
	if definers > 5 {
		w *= 0.1 // defined everywhere (String, Close, init, ...)
	}
	if len(name) < 3 || strings.HasPrefix(name, "_") {
		w *= 0.1
	}
	if len(name) >= 8 && (strings.ContainsAny(name, "_") || hasInnerUpper(name)) {
		w *= 2 // long, specific identifiers are strong evidence
	}
	return w
}

func hasInnerUpper(s string) bool {
	for i := 1; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return true
		}
	}
	return false
}

// rank builds the reference graph and runs personalised PageRank. It also
// returns, per file, a score for each defined name: how much rank flows into
// the file through references to that name.
func rank(tags map[string]Tags, focus map[string]bool) (map[string]float64, map[string]map[string]float64) {
	nodes := make([]string, 0, len(tags))
	for rel := range tags {
		nodes = append(nodes, rel)
	}
	sort.Strings(nodes)
	index := make(map[string]int, len(nodes))
	for i, n := range nodes {
		index[n] = i
	}
	definers := map[string][]int{}
	for i, n := range nodes {
		seen := map[string]bool{}
		for _, d := range tags[n].Defs {
			if !seen[d.Name] {
				seen[d.Name] = true
				definers[d.Name] = append(definers[d.Name], i)
			}
		}
	}
	type edgeKey struct{ from, to int }
	weights := map[edgeKey]float64{}
	nameFlow := map[edgeKey]map[string]float64{}
	for i, n := range nodes {
		for name, count := range tags[n].Refs {
			defs := definers[name]
			if len(defs) == 0 {
				continue
			}
			w := identWeight(name, len(defs)) * math.Sqrt(float64(count))
			for _, j := range defs {
				if j == i {
					continue
				}
				k := edgeKey{i, j}
				weights[k] += w
				if nameFlow[k] == nil {
					nameFlow[k] = map[string]float64{}
				}
				nameFlow[k][name] += w
			}
		}
	}
	n := len(nodes)
	out := make([][]struct {
		to int
		w  float64
	}, n)
	outSum := make([]float64, n)
	for k, w := range weights {
		out[k.from] = append(out[k.from], struct {
			to int
			w  float64
		}{k.to, w})
		outSum[k.from] += w
	}
	personal := make([]float64, n)
	if len(focus) > 0 {
		for rel := range focus {
			personal[index[rel]] = 1 / float64(len(focus))
		}
	} else if n > 0 {
		for i := range personal {
			personal[i] = 1 / float64(n)
		}
	}
	pr := pagerank(n, out, outSum, personal)

	ranks := make(map[string]float64, n)
	for i, name := range nodes {
		ranks[name] = pr[i]
	}
	defScore := map[string]map[string]float64{}
	for k, flows := range nameFlow {
		if outSum[k.from] == 0 {
			continue
		}
		to := nodes[k.to]
		if defScore[to] == nil {
			defScore[to] = map[string]float64{}
		}
		for name, w := range flows {
			defScore[to][name] += pr[k.from] * w / outSum[k.from]
		}
	}
	return ranks, defScore
}

func pagerank(n int, out [][]struct {
	to int
	w  float64
}, outSum, personal []float64) []float64 {
	const damping = 0.85
	pr := make([]float64, n)
	copy(pr, personal)
	next := make([]float64, n)
	for iter := 0; iter < 100; iter++ {
		dangling := 0.0
		for i := range next {
			next[i] = 0
		}
		for i := 0; i < n; i++ {
			if outSum[i] == 0 {
				dangling += pr[i]
				continue
			}
			for _, e := range out[i] {
				next[e.to] += damping * pr[i] * e.w / outSum[i]
			}
		}
		diff := 0.0
		for i := 0; i < n; i++ {
			next[i] += (1-damping)*personal[i] + damping*dangling*personal[i]
			diff += math.Abs(next[i] - pr[i])
		}
		pr, next = next, pr
		if diff < 1e-9 {
			break
		}
	}
	return pr
}

// keyDefs orders a file's definitions by how much rank flows through them,
// then by position, keeping unreferenced ones after referenced ones.
func keyDefs(defs []Def, score map[string]float64) []Def {
	out := append([]Def(nil), defs...)
	sort.SliceStable(out, func(i, j int) bool {
		si, sj := score[out[i].Name], score[out[j].Name]
		if si != sj {
			return si > sj
		}
		return out[i].Line < out[j].Line
	})
	return out
}

// maxDefsPerFile keeps one huge file from consuming the whole budget.
const maxDefsPerFile = 24

// render emits files in rank order. Each file shows its most-referenced
// definitions in source order; a file that does not fit whole is trimmed to
// the definitions that do. Rendering stops at the first file whose header no
// longer fits.
func render(files []RankedFile, budget int) (string, int) {
	limit := budget * charsPerToken
	var b strings.Builder
	shown := 0
	for _, f := range files {
		if len(f.Defs) == 0 {
			continue
		}
		header := f.Path + ":\n"
		if b.Len()+len(header) > limit {
			break
		}
		defs := f.Defs
		if len(defs) > maxDefsPerFile {
			defs = defs[:maxDefsPerFile]
		}
		var lines []Def
		used := b.Len() + len(header)
		for _, d := range defs {
			l := len(defLine(d))
			if used+l > limit {
				continue
			}
			used += l
			lines = append(lines, d)
		}
		if len(lines) == 0 {
			break
		}
		sort.SliceStable(lines, func(i, j int) bool { return lines[i].Line < lines[j].Line })
		b.WriteString(header)
		for _, d := range lines {
			b.WriteString(defLine(d))
		}
		shown++
	}
	return b.String(), shown
}

func defLine(d Def) string {
	sig := d.Sig
	if sig == "" {
		sig = d.Kind + " " + d.Name
	}
	return "│ " + sig + "\n"
}
