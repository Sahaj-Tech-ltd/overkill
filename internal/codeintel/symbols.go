package codeintel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/repomap"
)

// Symbol is one definition found in a file.
type Symbol struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`                // func, method, type, class, interface, var, const, field…
	Container string `json:"container,omitempty"` // receiver type or enclosing class
	Line      int    `json:"line"`                // 1-based
	EndLine   int    `json:"end_line,omitempty"`  // last line of the body when known
	Sig       string `json:"sig,omitempty"`
}

// FullName is Container.Name, or Name.
func (s Symbol) FullName() string {
	if s.Container != "" {
		return s.Container + "." + s.Name
	}
	return s.Name
}

const maxSig = 200

// extractSymbols parses the definitions in one file. Go uses go/parser with
// exact ranges and receivers; JS/TS, Python, Rust and Java reuse the repo
// map's line rules, where a definition is assumed to end just before the next
// one at the same or a lower indentation.
func extractSymbols(rel string, src []byte) []Symbol {
	if strings.HasSuffix(rel, ".go") {
		if syms, ok := goSymbols(src); ok {
			return syms
		}
	}
	if repomap.LanguageOf(rel) == "" {
		return nil
	}
	tags := repomap.ExtractTags(rel, src)
	if len(tags.Defs) == 0 {
		return nil
	}
	lines := strings.Split(string(src), "\n")
	indent := func(n int) int {
		if n < 1 || n > len(lines) {
			return 0
		}
		l := lines[n-1]
		return len(l) - len(strings.TrimLeft(l, " \t"))
	}
	syms := make([]Symbol, 0, len(tags.Defs))
	for _, d := range tags.Defs {
		syms = append(syms, Symbol{Name: d.Name, Kind: d.Kind, Line: d.Line, Sig: clip(d.Sig, maxSig)})
	}
	sort.SliceStable(syms, func(i, j int) bool { return syms[i].Line < syms[j].Line })
	// Containers and end lines from indentation: a definition belongs to the
	// nearest earlier, less-indented class-like definition.
	for i := range syms {
		in := indent(syms[i].Line)
		end := len(lines)
		for j := i + 1; j < len(syms); j++ {
			if indent(syms[j].Line) <= in {
				end = syms[j].Line - 1
				break
			}
		}
		syms[i].EndLine = end
		for j := i - 1; j >= 0; j-- {
			if indent(syms[j].Line) < in && syms[j].EndLine >= syms[i].Line {
				switch syms[j].Kind {
				case "class", "interface", "struct", "trait", "impl", "enum", "type":
					syms[i].Container = syms[j].Name
				}
				break
			}
		}
	}
	return syms
}

func goSymbols(src []byte) ([]Symbol, bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution|parser.AllErrors)
	if file == nil || (err != nil && len(file.Decls) == 0) {
		return nil, false
	}
	lines := strings.Split(string(src), "\n")
	sig := func(pos token.Pos) string {
		n := fset.Position(pos).Line
		if n < 1 || n > len(lines) {
			return ""
		}
		s := strings.TrimSpace(lines[n-1])
		s = strings.TrimSpace(strings.TrimSuffix(s, "{"))
		return clip(strings.Join(strings.Fields(s), " "), maxSig)
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	var syms []Symbol
	add := func(id *ast.Ident, kind, container string, start, end token.Pos) {
		if id == nil || id.Name == "_" {
			return
		}
		syms = append(syms, Symbol{Name: id.Name, Kind: kind, Container: container, Line: line(id.Pos()), EndLine: line(end), Sig: sig(start)})
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			kind, recv := "func", ""
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind, recv = "method", receiverName(d.Recv.List[0].Type)
			}
			add(d.Name, kind, recv, d.Pos(), d.End())
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					kind := "type"
					switch t := s.Type.(type) {
					case *ast.StructType:
						kind = "struct"
						if t.Fields != nil {
							for _, f := range t.Fields.List {
								for _, n := range f.Names {
									add(n, "field", s.Name.Name, n.Pos(), f.End())
								}
							}
						}
					case *ast.InterfaceType:
						kind = "interface"
						if t.Methods != nil {
							for _, m := range t.Methods.List {
								for _, n := range m.Names {
									add(n, "method", s.Name.Name, n.Pos(), m.End())
								}
							}
						}
					}
					add(s.Name, kind, "", s.Pos(), s.End())
				case *ast.ValueSpec:
					kind := "var"
					if d.Tok == token.CONST {
						kind = "const"
					}
					for _, n := range s.Names {
						add(n, kind, "", s.Pos(), s.End())
					}
				}
			}
		}
	}
	sort.SliceStable(syms, func(i, j int) bool { return syms[i].Line < syms[j].Line })
	return syms, true
}

func receiverName(expr ast.Expr) string {
	for {
		switch t := expr.(type) {
		case *ast.StarExpr:
			expr = t.X
		case *ast.IndexExpr:
			expr = t.X
		case *ast.IndexListExpr:
			expr = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

// enclosing returns the innermost definition whose range covers line, or the
// nearest definition starting before it.
func enclosing(syms []Symbol, line int) (Symbol, bool) {
	best, found := Symbol{}, false
	for _, s := range syms {
		if s.Line > line || s.Kind == "field" {
			continue
		}
		if s.EndLine >= line && (!found || s.Line >= best.Line) {
			best, found = s, true
		}
	}
	if found {
		return best, true
	}
	for _, s := range syms {
		if s.Line <= line && (!found || s.Line > best.Line) && s.Kind != "field" {
			best, found = s, true
		}
	}
	return best, found
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
