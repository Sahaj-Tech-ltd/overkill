package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"sort"
)

// loc is a repo-relative source location (forward slashes, 1-based line).
type loc struct {
	File string
	Line int
}

func (a loc) less(b loc) bool {
	if a.File != b.File {
		return a.File < b.File
	}
	return a.Line < b.Line
}

type node struct {
	ID, Kind, Name string
	loc
	props map[string]any             // scalar props, first writer wins
	sets  map[string]map[string]bool // list props, emitted sorted
	goos  map[string]bool
	alt   map[string]bool // other definition sites (file:line) seen in another build
}

type edge struct {
	From, To, Kind string
	loc
}

type graph struct {
	nodes   map[string]*node
	edges   map[edge]bool
	uses    map[[2]string]loc // "uses" edges are de-duplicated per (from,to), keeping the smallest location
	curGOOS string
	allGOOS []string
}

func newGraph() *graph {
	return &graph{nodes: map[string]*node{}, edges: map[edge]bool{}, uses: map[[2]string]loc{}}
}

// add creates or merges a node. The first non-empty location wins; a
// different location in a later build is kept in "alt".
func (g *graph) add(id, kind, name string, l loc) *node {
	n := g.nodes[id]
	if n == nil {
		n = &node{ID: id, Kind: kind, Name: name, loc: l, props: map[string]any{}, sets: map[string]map[string]bool{}, goos: map[string]bool{}, alt: map[string]bool{}}
		g.nodes[id] = n
	} else if l.File != "" {
		if n.File == "" {
			n.loc = l
		} else if n.loc != l {
			n.alt[l.File+":"+itoa(l.Line)] = true
		}
	}
	if g.curGOOS != "" {
		n.goos[g.curGOOS] = true
	}
	return n
}

func (n *node) prop(k string, v any) {
	if _, ok := n.props[k]; !ok {
		n.props[k] = v
	}
}

func (n *node) addSet(k, v string) {
	s := n.sets[k]
	if s == nil {
		s = map[string]bool{}
		n.sets[k] = s
	}
	s[v] = true
}

func (g *graph) edge(from, to, kind string, l loc) {
	if from == "" || to == "" || from == to {
		return
	}
	if kind == "uses" {
		k := [2]string{from, to}
		if old, ok := g.uses[k]; !ok || l.less(old) {
			g.uses[k] = l
		}
		return
	}
	g.edges[edge{from, to, kind, l}] = true
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func marshal(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

type stats struct {
	Nodes, Edges int
	NodeKinds    map[string]int
	EdgeKinds    map[string]int
	Dangling     int
}

// finish converts the graph into sorted slices, dropping edges whose
// endpoints were never declared.
func (g *graph) finish() ([]*node, []edge, stats) {
	st := stats{NodeKinds: map[string]int{}, EdgeKinds: map[string]int{}}
	ids := make([]string, 0, len(g.nodes))
	for id := range g.nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	nodes := make([]*node, 0, len(ids))
	for _, id := range ids {
		n := g.nodes[id]
		if len(g.allGOOS) > 1 && len(n.goos) == 1 {
			for k := range n.goos {
				n.props["goos"] = k
			}
		}
		nodes = append(nodes, n)
		st.NodeKinds[n.Kind]++
	}
	var edges []edge
	for k, l := range g.uses {
		g.edges[edge{k[0], k[1], "uses", l}] = true
	}
	for e := range g.edges {
		if g.nodes[e.From] == nil || g.nodes[e.To] == nil {
			st.Dangling++
			continue
		}
		edges = append(edges, e)
	}
	sort.Slice(edges, func(i, j int) bool {
		a, b := edges[i], edges[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.To != b.To {
			return a.To < b.To
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	for _, e := range edges {
		st.EdgeKinds[e.Kind]++
	}
	st.Nodes, st.Edges = len(nodes), len(edges)
	return nodes, edges, st
}

func writeGraph(w io.Writer, source string, nodes []*node, edges []edge) error {
	bw := bufio.NewWriterSize(w, 1<<20)
	bw.WriteString(`{"source":`)
	bw.Write(marshal(source))
	bw.WriteString(",\n\"nodes\":[\n")
	for i, n := range nodes {
		if i > 0 {
			bw.WriteString(",\n")
		}
		bw.WriteString(`{"id":`)
		bw.Write(marshal(n.ID))
		bw.WriteString(`,"kind":`)
		bw.Write(marshal(n.Kind))
		bw.WriteString(`,"name":`)
		bw.Write(marshal(n.Name))
		bw.WriteString(`,"file":`)
		bw.Write(marshal(n.File))
		bw.WriteString(`,"line":`)
		bw.WriteString(itoa(n.Line))
		extra := map[string]any{}
		for k, v := range n.props {
			extra[k] = v
		}
		for k, s := range n.sets {
			extra[k] = sortedKeys(s)
		}
		if len(n.alt) > 0 {
			extra["alt"] = sortedKeys(n.alt)
		}
		keys := make([]string, 0, len(extra))
		for k := range extra {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			bw.WriteString(",")
			bw.Write(marshal(k))
			bw.WriteString(":")
			bw.Write(marshal(extra[k]))
		}
		bw.WriteString("}")
	}
	bw.WriteString("\n],\n\"edges\":[\n")
	for i, e := range edges {
		if i > 0 {
			bw.WriteString(",\n")
		}
		bw.WriteString(`{"from":`)
		bw.Write(marshal(e.From))
		bw.WriteString(`,"to":`)
		bw.Write(marshal(e.To))
		bw.WriteString(`,"kind":`)
		bw.Write(marshal(e.Kind))
		bw.WriteString(`,"file":`)
		bw.Write(marshal(e.File))
		bw.WriteString(`,"line":`)
		bw.WriteString(itoa(e.Line))
		bw.WriteString("}")
	}
	bw.WriteString("\n]}\n")
	return bw.Flush()
}

// ensure creates a bridge node at l if it does not exist yet; later sightings
// only mark the current GOOS (bridge nodes have many use sites, and the
// first one in deterministic processing order is kept).
func (g *graph) ensure(id, kind, name string, l loc) *node {
	if n := g.nodes[id]; n != nil {
		return g.add(id, kind, name, loc{})
	}
	return g.add(id, kind, name, l)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
