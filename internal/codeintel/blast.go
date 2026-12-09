package codeintel

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// BlastEntry is one symbol a change touches and who depends on it.
type BlastEntry struct {
	Symbol     string     `json:"symbol"`
	Definition Location   `json:"definition"`
	Change     string     `json:"change,omitempty"` // "signature", "removed" (edits only)
	Callers    []Location `json:"callers"`
	Total      int        `json:"total"` // call sites found (Callers may be cut short)
	Mode       string     `json:"mode"`
}

var (
	backtickRE = regexp.MustCompile("`([A-Za-z_][\\w.#]*)(?:\\(\\))?`")
	wordRE     = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)?\b`)
)

// PlanBlastRadius finds the workspace symbols a plan mentions (backticked
// names first, then distinctive identifiers that are defined in the index)
// and lists their call sites across every registered repository.
func (e *Engine) PlanBlastRadius(ctx context.Context, workspace, plan string, maxSymbols, maxCallers int) ([]BlastEntry, error) {
	if maxSymbols <= 0 {
		maxSymbols = 8
	}
	if maxCallers <= 0 {
		maxCallers = 12
	}
	s, err := e.Shard(ctx, workspace, true)
	if err != nil {
		return nil, err
	}
	defs := s.symbols()
	var names []string
	seen := map[string]bool{}
	consider := func(n string, strong bool) {
		_, base := splitQualified(n)
		if seen[n] || len(base) < 3 {
			return
		}
		if !strong && !distinctive(base) {
			return
		}
		refs := defs[strings.ToLower(base)]
		exact := false
		for _, r := range refs {
			if s.Files[r.file].Symbols[r.sym].Name == base && s.Files[r.file].Symbols[r.sym].Kind != "field" {
				exact = true
			}
		}
		if !exact {
			return
		}
		seen[n] = true
		names = append(names, n)
	}
	for _, m := range backtickRE.FindAllStringSubmatch(plan, -1) {
		consider(m[1], true)
	}
	for _, w := range wordRE.FindAllString(plan, -1) {
		consider(w, false)
	}
	if len(names) > maxSymbols {
		names = names[:maxSymbols]
	}
	var out []BlastEntry
	for _, n := range names {
		entry, err := e.blastFor(ctx, workspace, n, "", maxCallers)
		if err != nil {
			return nil, err
		}
		if entry != nil {
			out = append(out, *entry)
		}
	}
	return out, nil
}

// distinctive keeps identifiers that are unlikely to be plain English:
// mixed case, underscores or digits.
func distinctive(s string) bool {
	if strings.ContainsAny(s, "_0123456789") {
		return true
	}
	upper := 0
	for i, c := range s {
		if c >= 'A' && c <= 'Z' {
			upper++
			if i > 0 {
				return true
			}
		}
	}
	return false
}

func (e *Engine) blastFor(ctx context.Context, workspace, name, change string, maxCallers int) (*BlastEntry, error) {
	defs, err := e.Definitions(ctx, NavOptions{Workspace: workspace, Symbol: name, Max: 1})
	if err != nil || len(defs.Locations) == 0 {
		return nil, err
	}
	sym := name
	if defs.Locations[0].Symbol != "" && !strings.Contains(defs.Locations[0].Symbol, " ") {
		sym = defs.Locations[0].Symbol
	}
	callers, err := e.Callers(ctx, NavOptions{Workspace: workspace, Symbol: sym, Max: 500})
	if err != nil {
		return nil, err
	}
	entry := &BlastEntry{Symbol: sym, Definition: defs.Locations[0], Change: change, Total: len(callers.Locations), Mode: callers.Mode}
	entry.Callers = callers.Locations
	if len(entry.Callers) > maxCallers {
		entry.Callers = entry.Callers[:maxCallers]
	}
	return entry, nil
}

// EditBlastRadius compares the definitions in an edited file on disk with
// the indexed (pre-edit) version. For every definition whose signature
// changed or that disappeared, it lists references in files outside
// edited, which are the call sites the change may have left behind.
func (e *Engine) EditBlastRadius(ctx context.Context, workspace, path string, edited []string, maxCallers int) ([]BlastEntry, error) {
	if maxCallers <= 0 {
		maxCallers = 12
	}
	root, err := NormalizeRoot(ctx, workspace)
	if err != nil {
		return nil, err
	}
	s, err := e.Shard(ctx, root, false)
	if err != nil {
		return nil, err
	}
	rel, err := safeRel(root, path)
	if err != nil {
		return nil, err
	}
	var before []Symbol
	for _, f := range s.Files {
		if f.Path == rel && f.Branches&1 != 0 {
			before = f.Symbols
		}
	}
	if len(before) == 0 {
		return nil, nil
	}
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		content = nil // deleted: every definition is gone
	}
	after := map[string]Symbol{}
	for _, sym := range extractSymbols(rel, content) {
		after[sym.FullName()] = sym
	}
	skip := map[string]bool{rel: true}
	for _, p := range edited {
		if r, err := safeRel(root, p); err == nil {
			skip[r] = true
		}
	}
	var out []BlastEntry
	for _, old := range before {
		if old.Kind == "field" || old.Kind == "var" && old.Container == "" && !distinctive(old.Name) {
			continue
		}
		cur, ok := after[old.FullName()]
		change := ""
		switch {
		case !ok:
			change = "removed"
		case normalizeSig(cur.Sig) != normalizeSig(old.Sig):
			change = "signature"
		default:
			continue
		}
		refs, err := e.Callers(ctx, NavOptions{Workspace: root, Symbol: old.FullName(), Max: 500})
		if err != nil {
			return nil, err
		}
		entry := BlastEntry{Symbol: old.FullName(), Change: change, Mode: refs.Mode,
			Definition: Location{Path: rel, Line: old.Line, Symbol: old.FullName(), Kind: old.Kind, Sig: old.Sig, Role: "definition"}}
		for _, l := range refs.Locations {
			if skip[l.Path] && l.Repo == filepath.Base(root) || skip[l.Path] && l.Repo == s.Name {
				continue
			}
			entry.Total++
			if len(entry.Callers) < maxCallers {
				entry.Callers = append(entry.Callers, l)
			}
		}
		if entry.Total > 0 {
			out = append(out, entry)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Total > out[j].Total })
	return out, nil
}

func normalizeSig(s string) string { return strings.Join(strings.Fields(s), " ") }

// FormatBlast renders entries as compact text for an agent's context.
func FormatBlast(entries []BlastEntry, header string) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n")
	for _, en := range entries {
		what := ""
		switch en.Change {
		case "signature":
			what = " (signature changed)"
		case "removed":
			what = " (removed or renamed)"
		}
		fmt.Fprintf(&b, "- %s%s, defined at %s:%d: %d call site(s)", en.Symbol, what, en.Definition.Path, en.Definition.Line, en.Total)
		if en.Mode != "scip" {
			b.WriteString(" [search-based]")
		}
		b.WriteString("\n")
		for _, c := range en.Callers {
			caller := ""
			if c.Caller != "" {
				caller = " in " + c.Caller
			}
			repo := ""
			if c.Repo != "" {
				repo = c.Repo + ":"
			}
			fmt.Fprintf(&b, "    %s%s:%d%s  %s\n", repo, c.Path, c.Line, caller, clip(c.Text, 140))
		}
		if en.Total > len(en.Callers) {
			fmt.Fprintf(&b, "    … %d more\n", en.Total-len(en.Callers))
		}
	}
	return b.String()
}
