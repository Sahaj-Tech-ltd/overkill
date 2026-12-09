// Package featuremap answers "which product feature owns this code?" from the
// feature map that tools/featuremap writes into a workspace
// (docs/featuremap/chains.json and members.json, plus coverage.json when
// present). It only reads those files; nothing is rebuilt here.
package featuremap

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Dir is the feature map's folder, relative to the workspace root.
const Dir = "docs/featuremap"

// ErrNoMap means the workspace has no chains.json/members.json.
var ErrNoMap = errors.New("no feature map in this workspace")

// Step is one node of a chain from a feature's seed to its UI.
type Step struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
	Edge string `json:"edge_kind_to_next,omitempty"`
}

// Tried is where a chain search stopped when it found nothing.
type Tried struct {
	Category  string `json:"category"`
	Reason    string `json:"reason"`
	StoppedAt *Step  `json:"stopped_at"`
}

// Feature is one entry of chains.json, reduced to what a lookup shows.
type Feature struct {
	ID             string           `json:"id"`
	Name           string           `json:"name"`
	Category       string           `json:"category"`
	Tier           string           `json:"tier"`
	UIStatus       string           `json:"ui_status"`
	UI             []string         `json:"ui"` // UI end nodes, or ["??"] / ["??claimed"]
	ChainText      string           `json:"chain_text"`
	BestChain      []Step           `json:"best_chain"`
	ClaimCheck     string           `json:"claim_check"`
	Implementation string           `json:"implementation"`
	Tried          map[string]Tried `json:"tried,omitempty"`
	Owns           int              `json:"owns"` // nodes it owns (members.json)
}

// Unmapped reports whether no chain reaches a UI ("??" or "??claimed").
func (f *Feature) Unmapped() bool {
	return len(f.UI) == 1 && strings.HasPrefix(f.UI[0], "??")
}

// Map is a loaded feature map.
type Map struct {
	Root     string
	ModPath  string
	Features map[string]*Feature
	owners   map[string][]string // node id -> owning feature ids, sorted
	coverage map[string]json.RawMessage
	nodes    []string // every owned node id, sorted
}

type cacheEntry struct {
	m     *Map
	stamp string
}

var (
	cacheMu sync.Mutex
	cache   = map[string]cacheEntry{}
)

func stamp(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%s:%d:%d;", p, info.Size(), info.ModTime().UnixNano())
		}
	}
	return b.String()
}

// Load reads the feature map of the workspace at root, reusing the last load
// while the files are unchanged. It returns ErrNoMap when chains.json or
// members.json is missing.
func Load(root string) (*Map, error) {
	dir := filepath.Join(root, filepath.FromSlash(Dir))
	chainsPath, membersPath, coveragePath := filepath.Join(dir, "chains.json"), filepath.Join(dir, "members.json"), filepath.Join(dir, "coverage.json")
	for _, p := range []string{chainsPath, membersPath} {
		if _, err := os.Stat(p); err != nil {
			return nil, ErrNoMap
		}
	}
	st := stamp(chainsPath, membersPath, coveragePath, filepath.Join(root, "go.mod"))
	cacheMu.Lock()
	if c, ok := cache[root]; ok && c.stamp == st {
		cacheMu.Unlock()
		return c.m, nil
	}
	cacheMu.Unlock()
	m, err := load(root, chainsPath, membersPath, coveragePath)
	if err != nil {
		return nil, err
	}
	cacheMu.Lock()
	cache[root] = cacheEntry{m: m, stamp: st}
	cacheMu.Unlock()
	return m, nil
}

type rawChain struct {
	Steps []Step `json:"steps"`
}

type rawFeature struct {
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	Category       string                `json:"category"`
	Tier           string                `json:"tier"`
	UIStatus       string                `json:"ui_status"`
	UI             json.RawMessage       `json:"ui"`
	ChainText      string                `json:"chain_text"`
	BestChain      string                `json:"best_chain"`
	Chains         map[string][]rawChain `json:"chains"`
	ClaimCheck     string                `json:"claim_check"`
	Implementation string                `json:"implementation"`
	Tried          map[string]Tried      `json:"tried"`
}

var bestRE = regexp.MustCompile(`^([a-z_]+)\[(\d+)\]$`)

func load(root, chainsPath, membersPath, coveragePath string) (*Map, error) {
	m := &Map{Root: root, Features: map[string]*Feature{}, owners: map[string][]string{}}
	var chains struct {
		Features []rawFeature `json:"features"`
	}
	if err := readJSON(chainsPath, &chains); err != nil {
		return nil, err
	}
	for _, rf := range chains.Features {
		f := &Feature{ID: rf.ID, Name: rf.Name, Category: rf.Category, Tier: rf.Tier, UIStatus: rf.UIStatus, ChainText: rf.ChainText,
			ClaimCheck: rf.ClaimCheck, Implementation: rf.Implementation, Tried: rf.Tried}
		var one string
		if json.Unmarshal(rf.UI, &one) == nil && one != "" {
			f.UI = []string{one}
		} else {
			_ = json.Unmarshal(rf.UI, &f.UI)
		}
		if g := bestRE.FindStringSubmatch(rf.BestChain); g != nil {
			i, _ := strconv.Atoi(g[2])
			if list := rf.Chains[g[1]]; i < len(list) {
				f.BestChain = list[i].Steps
			}
		}
		m.Features[f.ID] = f
	}
	var members struct {
		Features map[string]struct {
			ByKind map[string]map[string][]string `json:"by_kind"`
			Owns   int                            `json:"owns"`
		} `json:"features"`
	}
	if err := readJSON(membersPath, &members); err != nil {
		return nil, err
	}
	if _, err := os.Stat(coveragePath); err == nil {
		var cov struct {
			Nodes map[string]json.RawMessage `json:"nodes"`
		}
		if err := readJSON(coveragePath, &cov); err == nil {
			m.coverage = cov.Nodes
		}
	}
	m.ModPath = modulePath(root, m.coverage)
	for id, mf := range members.Features {
		if f := m.Features[id]; f != nil {
			f.Owns = mf.Owns
		}
		for kind, groups := range mf.ByKind {
			for key, names := range groups {
				for _, name := range names {
					node := m.nodeID(kind, key, name)
					m.owners[node] = append(m.owners[node], id)
				}
			}
		}
	}
	for node, ids := range m.owners {
		sort.Strings(ids)
		m.nodes = append(m.nodes, node)
	}
	sort.Strings(m.nodes)
	return m, nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// modulePath is the Go module path from go.mod, else from coverage ids.
func modulePath(root string, coverage map[string]json.RawMessage) string {
	if data, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if f := strings.Fields(line); len(f) == 2 && f[0] == "module" {
				return strings.Trim(f[1], `"`)
			}
		}
	}
	for id := range coverage {
		if strings.HasPrefix(id, "go:") {
			if i := strings.Index(id, "/internal/"); i > 0 {
				return id[3:i]
			}
		}
	}
	return ""
}

var goKinds = map[string]bool{"func": true, "method": true, "type": true, "var": true, "const": true, "field": true}

// nodeID rebuilds a graph node id from members.json's kind/group/name.
func (m *Map) nodeID(kind, key, name string) string {
	switch {
	case key == "":
		return name
	case goKinds[kind]:
		if key == "." {
			return "go:" + m.ModPath + "." + name
		}
		return "go:" + m.ModPath + "/" + key + "." + name
	case kind == "jsfunc":
		return "js:" + key + "#" + name
	}
	return name
}

// Short writes a node id with the module path dropped ("go:~/internal/x.F").
func (m *Map) Short(id string) string {
	if m.ModPath != "" {
		id = strings.Replace(id, "go:"+m.ModPath+"/", "go:~/", 1)
		id = strings.Replace(id, "go:"+m.ModPath+".", "go:~.", 1)
	}
	return id
}

// Node is a matched graph node and who owns it.
type Node struct {
	ID       string   `json:"id"`
	Owners   []string `json:"owners"`             // features owning it (members.json)
	Coverage string   `json:"coverage,omitempty"` // coverage.json: "shared:<n>", "??" (orphan) or the owner count
}

// Result is a lookup's answer.
type Result struct {
	Query    string     `json:"query"`
	As       string     `json:"as"` // feature, node, name or position
	Nodes    []Node     `json:"nodes,omitempty"`
	Features []*Feature `json:"features,omitempty"` // most specific first
	Note     string     `json:"note,omitempty"`
}

// PositionResolver names the definitions at rel:line (repository-relative),
// innermost first, as "Name" or "Container.Name".
type PositionResolver func(rel string, line int) []string

var posRE = regexp.MustCompile(`^(.+?):(\d+)(?::\d+)?$`)

const maxNodes = 12

// Lookup answers a feature id, a graph node id ("go:…", "js:…", "rpc:…",
// "go:~/…"), a file:line, or a symbol name ("Rewrite", "LLMRewriter.Rewrite",
// "rewriter.LLMRewriter.Rewrite").
func (m *Map) Lookup(q string, at PositionResolver) *Result {
	q = strings.TrimSpace(q)
	res := &Result{Query: q}
	if f := m.Features[q]; f != nil {
		res.As = "feature"
		res.Features = []*Feature{f}
		return res
	}
	if strings.HasPrefix(q, "go:~") && m.ModPath != "" {
		q = "go:" + m.ModPath + strings.TrimPrefix(q, "go:~")
	}
	if pm := posRE.FindStringSubmatch(q); pm != nil && !strings.Contains(pm[1], "#") && !isNodePrefix(q) {
		res.As = "position"
		rel := filepath.ToSlash(pm[1])
		if filepath.IsAbs(pm[1]) {
			if r, err := filepath.Rel(m.Root, pm[1]); err == nil {
				rel = filepath.ToSlash(r)
			}
		}
		line, _ := strconv.Atoi(pm[2])
		var names []string
		if at != nil {
			names = at(rel, line)
		}
		if len(names) == 0 {
			res.Note = fmt.Sprintf("no definition found at %s:%d", rel, line)
			return res
		}
		for _, name := range names {
			if ids := m.nodesAt(rel, name); len(ids) > 0 {
				m.fill(res, ids)
				return res
			}
		}
		res.Note = fmt.Sprintf("%s:%d is in %s, which no feature owns (or the feature map predates it)", rel, line, names[0])
		if cov := m.coverageOf(m.guessID(rel, names[0])); cov != "" {
			res.Note += "; coverage: " + cov
		}
		return res
	}
	if isNodePrefix(q) {
		res.As = "node"
		m.fill(res, []string{q})
		if len(res.Nodes[0].Owners) == 0 && res.Nodes[0].Coverage == "" {
			res.Note = "no feature owns " + m.Short(q) + " (or it is not a graph node id)"
		}
		return res
	}
	res.As = "name"
	ids := m.byName(q)
	if len(ids) == 0 {
		res.Note = fmt.Sprintf("no owned symbol named %q; try a feature id, Type.Method, a node id or file:line", q)
		return res
	}
	m.fill(res, ids)
	return res
}

func isNodePrefix(q string) bool {
	for _, p := range []string{"go:", "js:", "rpc:", "http:", "cfg:", "cli:", "tool:", "slash:", "event:", "ipc:", "preload:", "ui:", "site:", "gopkg:"} {
		if strings.HasPrefix(q, p) {
			return true
		}
	}
	return false
}

// byName matches node names: the exact name, or a dotted suffix of it.
func (m *Map) byName(q string) []string {
	q = strings.ReplaceAll(strings.TrimSuffix(strings.TrimSuffix(q, "()"), "."), "#", ".")
	var out []string
	for _, id := range m.nodes {
		name := nodeName(id)
		if name == "" {
			continue
		}
		full := id
		if i := strings.LastIndexAny(id, "/#"); i >= 0 {
			full = id[i+1:] // pkg.Name for go ids, Name for js ids
		}
		if name == q || strings.HasSuffix(name, "."+q) || full == q {
			out = append(out, id)
		}
	}
	return out
}

// nodeName is the declaration name inside a go/js node id.
func nodeName(id string) string {
	switch {
	case strings.HasPrefix(id, "js:"):
		if i := strings.Index(id, "#"); i >= 0 {
			return id[i+1:]
		}
	case strings.HasPrefix(id, "go:"):
		rest := id[3:]
		if i := strings.LastIndex(rest, "/"); i >= 0 {
			rest = rest[i+1:]
		}
		if i := strings.Index(rest, "."); i >= 0 {
			return rest[i+1:]
		}
	}
	return ""
}

// nodesAt finds owned nodes for a definition name in a file.
func (m *Map) nodesAt(rel, name string) []string {
	if id := m.guessID(rel, name); len(m.owners[id]) > 0 || m.coverageOf(id) != "" {
		return []string{id}
	}
	var out []string
	if !strings.HasSuffix(rel, ".go") {
		prefix := "js:" + rel + "#"
		for _, id := range m.nodes {
			if strings.HasPrefix(id, prefix) && (id[len(prefix):] == name || strings.HasSuffix(id, "."+name)) {
				out = append(out, id)
			}
		}
	}
	return out
}

func (m *Map) guessID(rel, name string) string {
	if strings.HasSuffix(rel, ".go") {
		dir := filepath.ToSlash(filepath.Dir(rel))
		if dir == "." {
			return "go:" + m.ModPath + "." + name
		}
		return "go:" + m.ModPath + "/" + dir + "." + name
	}
	return "js:" + rel + "#" + name
}

func (m *Map) coverageOf(id string) string {
	raw, ok := m.coverage[id]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return strconv.Itoa(len(list)) + " feature(s)"
	}
	return ""
}

// fill adds the nodes (at most maxNodes) and their owners, most specific
// feature (fewest owned nodes) first.
func (m *Map) fill(res *Result, ids []string) {
	if len(ids) > maxNodes {
		res.Note = fmt.Sprintf("%d symbols match; showing %d (give Type.Method, a node id or file:line to narrow)", len(ids), maxNodes)
		ids = ids[:maxNodes]
	}
	seen := map[string]bool{}
	for _, id := range ids {
		n := Node{ID: id, Owners: m.owners[id], Coverage: m.coverageOf(id)}
		res.Nodes = append(res.Nodes, n)
		for _, fid := range n.Owners {
			if f := m.Features[fid]; f != nil && !seen[fid] {
				seen[fid] = true
				res.Features = append(res.Features, f)
			}
		}
	}
	sort.SliceStable(res.Features, func(i, j int) bool {
		a, b := res.Features[i], res.Features[j]
		if a.Owns != b.Owns {
			return a.Owns < b.Owns
		}
		return a.ID < b.ID
	})
}

const maxDetailed = 8

// Format renders a result for a model or a terminal.
func (m *Map) Format(res *Result) string {
	var b strings.Builder
	if res.Note != "" {
		fmt.Fprintf(&b, "note: %s\n", res.Note)
	}
	for _, n := range res.Nodes {
		owners := "no owning feature"
		if len(n.Owners) > 0 {
			owners = fmt.Sprintf("owned by %d feature(s)", len(n.Owners))
		}
		if n.Coverage != "" && strings.HasPrefix(n.Coverage, "shared:") {
			owners += ", shared runtime (" + n.Coverage + " features reach it)"
		} else if n.Coverage == "??" {
			owners += ", orphan (?? in coverage.json)"
		}
		fmt.Fprintf(&b, "%s: %s\n", m.Short(n.ID), owners)
	}
	for i, f := range res.Features {
		if i == maxDetailed && res.As != "feature" {
			rest := make([]string, 0, len(res.Features)-i)
			for _, g := range res.Features[i:] {
				rest = append(rest, g.ID)
			}
			fmt.Fprintf(&b, "\nalso owned by: %s\n", strings.Join(rest, ", "))
			break
		}
		fmt.Fprintf(&b, "\n%s - %s [%s, %s tier] ui_status=%s\n", f.ID, f.Name, f.Category, f.Tier, f.UIStatus)
		if f.Unmapped() {
			fmt.Fprintf(&b, "  ui: %s (no chain reaches a UI element)\n", f.UI[0])
			for _, kind := range sortedKeys(f.Tried) {
				t := f.Tried[kind]
				at := ""
				if t.StoppedAt != nil {
					at = fmt.Sprintf(" at %s (%s:%d)", m.Short(t.StoppedAt.ID), t.StoppedAt.File, t.StoppedAt.Line)
				}
				fmt.Fprintf(&b, "  %s search stopped: %s%s\n", kind, firstNonEmpty(t.Category, t.Reason), at)
			}
		} else {
			fmt.Fprintf(&b, "  ui: %s\n", strings.Join(f.UI, ", "))
			for _, s := range f.BestChain {
				loc := ""
				if s.File != "" {
					loc = fmt.Sprintf("  %s:%d", s.File, s.Line)
				}
				edge := ""
				if s.Edge != "" {
					edge = "  -" + s.Edge + "->"
				}
				fmt.Fprintf(&b, "    %s%s%s\n", m.Short(s.ID), loc, edge)
			}
		}
		if f.ClaimCheck != "" || f.Implementation != "" {
			fmt.Fprintf(&b, "  claim_check=%s implementation=%s owns=%d nodes\n", f.ClaimCheck, f.Implementation, f.Owns)
		}
	}
	if b.Len() == 0 {
		return "nothing found\n"
	}
	return strings.TrimLeft(b.String(), "\n")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
