package codeintel

import (
	"context"
	"path/filepath"
	"sort"
)

// DefinitionsAt names the definitions in the indexed file rel (repository
// relative) that contain line, innermost first, as Name or Container.Name.
// A definition that starts on line counts. Fields are left out.
func (e *Engine) DefinitionsAt(ctx context.Context, root, rel string, line int) ([]string, error) {
	s, err := e.Shard(ctx, root, true)
	if err != nil {
		return nil, err
	}
	rel = filepath.ToSlash(rel)
	var hits []Symbol
	for fid := range s.Files {
		f := &s.Files[fid]
		if f.Path != rel || f.Branches&1 == 0 {
			continue
		}
		for _, sym := range f.Symbols {
			if sym.Kind == "field" || sym.Line > line {
				continue
			}
			if sym.Line == line || sym.EndLine >= line {
				hits = append(hits, sym)
			}
		}
		if len(hits) == 0 {
			if sym, ok := enclosing(f.Symbols, line); ok {
				hits = append(hits, sym)
			}
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Line > hits[j].Line })
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.FullName())
	}
	return out, nil
}
