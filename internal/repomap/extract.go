package repomap

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strings"
)

// Def is one top-level (or class-level) definition in a file.
type Def struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Line int    `json:"line"`
	Sig  string `json:"sig"`
}

// Tags are the definitions a file provides and the identifiers it uses.
type Tags struct {
	Defs []Def          `json:"defs,omitempty"`
	Refs map[string]int `json:"refs,omitempty"`
}

const maxSigLen = 160

// extract dispatches to the language extractor for path.
func extract(path string, src []byte) Tags {
	switch languageOf(path) {
	case "go":
		if tags, ok := extractGo(src); ok {
			return tags
		}
		return extractRegex(src, goRules, goKeywords, "//")
	case "js":
		return extractRegex(src, jsRules, jsKeywords, "//")
	case "ts":
		return extractRegex(src, append(append([]rule{}, jsRules...), tsRules...), jsKeywords, "//")
	case "python":
		return extractRegex(src, pyRules, pyKeywords, "#")
	case "rust":
		return extractRegex(src, rustRules, rustKeywords, "//")
	case "java":
		return extractRegex(src, javaRules, javaKeywords, "//")
	}
	return Tags{}
}

func sigOf(line string) string {
	s := strings.TrimSpace(line)
	s = strings.TrimSuffix(s, "{")
	s = strings.TrimSpace(strings.TrimSuffix(s, ":"))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxSigLen {
		s = s[:maxSigLen] + "…"
	}
	return s
}

// ---------------------------------------------------------------------------
// Go (go/parser)
// ---------------------------------------------------------------------------

func extractGo(src []byte) (Tags, bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution|parser.AllErrors)
	if file == nil || (err != nil && len(file.Decls) == 0) {
		return Tags{}, false
	}
	lines := strings.Split(string(src), "\n")
	lineText := func(pos token.Pos) (int, string) {
		n := fset.Position(pos).Line
		if n >= 1 && n <= len(lines) {
			return n, lines[n-1]
		}
		return n, ""
	}
	tags := Tags{Refs: map[string]int{}}
	defIdents := map[*ast.Ident]bool{}
	addDef := func(id *ast.Ident, kind string, sigPos token.Pos) {
		if id == nil || id.Name == "_" {
			return
		}
		defIdents[id] = true
		line, text := lineText(sigPos)
		tags.Defs = append(tags.Defs, Def{Name: id.Name, Kind: kind, Line: line, Sig: sigOf(text)})
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			kind := "func"
			if d.Recv != nil {
				kind = "method"
			}
			addDef(d.Name, kind, d.Pos())
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					pos := s.Pos()
					if !d.Lparen.IsValid() {
						pos = d.Pos()
					}
					addDef(s.Name, "type", pos)
					// Interface methods are part of the type's contract.
					if it, ok := s.Type.(*ast.InterfaceType); ok && it.Methods != nil {
						for _, m := range it.Methods.List {
							for _, n := range m.Names {
								addDef(n, "method", n.Pos())
							}
						}
					}
				case *ast.ValueSpec:
					kind := "var"
					if d.Tok == token.CONST {
						kind = "const"
					}
					for _, n := range s.Names {
						pos := n.Pos()
						if !d.Lparen.IsValid() {
							pos = d.Pos()
						}
						addDef(n, kind, pos)
					}
				}
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.Ident:
			if !defIdents[x] && x.Name != "_" && !goKeywords[x.Name] {
				tags.Refs[x.Name]++
			}
		}
		return true
	})
	if file.Name != nil {
		delete(tags.Refs, file.Name.Name)
	}
	return tags, true
}

// ---------------------------------------------------------------------------
// Regex extractors (JS/TS, Python, Rust, Java)
// ---------------------------------------------------------------------------

type rule struct {
	re   *regexp.Regexp
	kind string
	// group is the submatch holding the name.
	group int
}

func r(kind, pattern string) rule {
	return rule{re: regexp.MustCompile(pattern), kind: kind, group: 1}
}

var (
	goRules = []rule{
		r("func", `^func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)`),
		r("type", `^type\s+([A-Za-z_]\w*)`),
	}
	jsRules = []rule{
		r("function", `^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)`),
		r("class", `^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)`),
		r("const", `^(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=`),
		r("method", `^\s+(?:(?:public|private|protected|static|async|readonly|override|get|set)\s+)*\*?([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*\([^)]*\)\s*(?::\s*[^{=]+)?\{\s*$`),
	}
	tsRules = []rule{
		r("interface", `^\s*(?:export\s+)?(?:declare\s+)?interface\s+([A-Za-z_$][\w$]*)`),
		r("type", `^\s*(?:export\s+)?(?:declare\s+)?type\s+([A-Za-z_$][\w$]*)\s*(?:<[^=]*>)?\s*=`),
		r("enum", `^\s*(?:export\s+)?(?:declare\s+)?(?:const\s+)?enum\s+([A-Za-z_$][\w$]*)`),
	}
	pyRules = []rule{
		r("function", `^\s*(?:async\s+)?def\s+([A-Za-z_]\w*)`),
		r("class", `^\s*class\s+([A-Za-z_]\w*)`),
		r("const", `^([A-Z_][A-Z0-9_]*)\s*(?::[^=]+)?=[^=]`),
	}
	rustRules = []rule{
		r("fn", `^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?fn\s+([A-Za-z_]\w*)`),
		{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(struct|enum|trait|type|union)\s+([A-Za-z_]\w*)`), kind: "", group: 2},
		r("const", `^\s*(?:pub(?:\([^)]*\))?\s+)?(?:const|static)\s+(?:mut\s+)?([A-Za-z_]\w*)\s*:`),
		r("macro", `^\s*macro_rules!\s*([A-Za-z_]\w*)`),
	}
	javaRules = []rule{
		{re: regexp.MustCompile(`^\s*(?:(?:public|protected|private|abstract|static|final|sealed|non-sealed|strictfp)\s+)*(class|interface|enum|record|@interface)\s+([A-Za-z_]\w*)`), kind: "", group: 2},
		r("const", `^\s*(?:(?:public|protected|private)\s+)?static\s+final\s+[\w<>\[\], ]+?\s+([A-Za-z_]\w*)\s*=`),
		{re: regexp.MustCompile(`^\s*(?:(?:public|protected|private|abstract|static|final|synchronized|native|default|strictfp)\s+)*(?:<[^>]+>\s+)?([\w.]+(?:<[^()]*>)?(?:\[\])*)\s+([A-Za-z_]\w*)\s*\(`), kind: "method", group: 2},
	}
)

var (
	stringRE = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|` + "`[^`]*`")
	identRE  = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
)

func extractRegex(src []byte, rules []rule, keywords map[string]bool, lineComment string) Tags {
	tags := Tags{Refs: map[string]int{}}
	lines := strings.Split(string(src), "\n")
	for i, line := range lines {
		for _, ru := range rules {
			m := ru.re.FindStringSubmatch(line)
			if m == nil || len(m) <= ru.group {
				continue
			}
			name := m[ru.group]
			if keywords[name] {
				continue
			}
			kind := ru.kind
			if kind == "" {
				kind = m[1]
			}
			if kind == "method" && len(m) > 2 && ru.group == 2 && keywords[lastSegment(m[1])] {
				continue // "return foo(", "new Foo(", "else if ("
			}
			tags.Defs = append(tags.Defs, Def{Name: name, Kind: kind, Line: i + 1, Sig: sigOf(line)})
			break
		}
		code := stringRE.ReplaceAllString(line, `""`)
		if idx := strings.Index(code, lineComment); idx >= 0 {
			code = code[:idx]
		}
		for _, id := range identRE.FindAllString(code, -1) {
			if !keywords[id] {
				tags.Refs[id]++
			}
		}
	}
	// A definition's own name on its line is not a use.
	for _, d := range tags.Defs {
		if tags.Refs[d.Name] > 1 {
			tags.Refs[d.Name]--
		} else {
			delete(tags.Refs, d.Name)
		}
	}
	return tags
}

func lastSegment(s string) string {
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func set(words string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

var (
	goKeywords = set(`break case chan const continue default defer else fallthrough for func go goto if import
		interface map package range return select struct switch type var true false nil iota
		string int int8 int16 int32 int64 uint uint8 uint16 uint32 uint64 uintptr byte rune bool error any
		float32 float64 complex64 complex128 len cap make new append copy delete panic recover print println
		close min max clear err ok`)
	jsKeywords = set(`break case catch class const continue debugger default delete do else export extends finally
		for function if import in instanceof let new return super switch this throw try typeof var void while
		with yield async await static get set of from as true false null undefined interface type enum implements
		private protected public readonly declare namespace module abstract keyof infer never unknown any string
		number boolean symbol object bigint require constructor console window document`)
	pyKeywords = set(`False None True and as assert async await break class continue def del elif else except
		finally for from global if import in is lambda nonlocal not or pass raise return try while with yield
		self cls print len str int float bool list dict set tuple range super object isinstance`)
	rustKeywords = set(`as async await break const continue crate dyn else enum extern false fn for if impl in let
		loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while
		union macro_rules Some None Ok Err Box Vec String Option Result i8 i16 i32 i64 i128 isize u8 u16 u32 u64
		u128 usize f32 f64 bool char str`)
	javaKeywords = set(`abstract assert boolean break byte case catch char class const continue default do double
		else enum extends final finally float for goto if implements import instanceof int interface long native
		new package private protected public return short static strictfp super switch synchronized this throw
		throws transient try void volatile while true false null var record yield sealed permits String Object
		Override System`)
)
