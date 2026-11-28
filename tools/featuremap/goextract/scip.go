package main

// SCIP emitter: an in-house scip-go. It writes a SCIP index
// (github.com/scip-code/scip, scip.proto) for the module's Go code from the
// same go/packages + go/types information the feature graph uses, so
// internal/codeintel gets precise definitions, references and callers
// without an external indexer.
//
// Symbols follow scip-go's format (internal/symbols in scip-go v0.2.x):
//
//	scip-go gomod <module> <version> `<pkg path>`/Type#            type
//	scip-go gomod <module> <version> `<pkg path>`/Type#Method().   concrete method
//	scip-go gomod <module> <version> `<pkg path>`/Iface#Method.    interface method
//	scip-go gomod <module> <version> `<pkg path>`/Type#Field.      struct field
//	scip-go gomod <module> <version> `<pkg path>`/Func().          function
//	scip-go gomod <module> <version> `<pkg path>`/Name.            package var or const
//	scip-go gomod <module> <version> `<pkg path>`/                 package
//	local <n>                                                      anything file-local
//
// The main module's version is "." (codeintel matches symbols with the
// version dropped). Standard library symbols use scip-go's
// "github.com/golang/go/src go<version>" package, other modules their own
// path and version from go.mod.
//
// Output is deterministic: documents sorted by path, occurrences by range,
// symbols by name, no timestamps.

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// SCIP SymbolRole bits.
const (
	scipRoleDefinition  = 0x1
	scipRoleImport      = 0x2
	scipRoleWriteAccess = 0x4
	scipRoleTest        = 0x20
)

// SCIP SymbolInformation.Kind values used here.
const (
	kindConstant            = 8
	kindField               = 15
	kindFunction            = 17
	kindInterface           = 21
	kindMethod              = 26
	kindPackage             = 35
	kindStruct              = 49
	kindType                = 54
	kindTypeAlias           = 55
	kindTypeParameter       = 58
	kindVariable            = 61
	kindMethodSpecification = 67
)

type scipOcc struct {
	line, col, endCol int32
	sym               string
	roles             int32
	enc               []int32 // [startLine, startCol, endLine, endCol], or nil
}

type scipSym struct {
	sym     string
	display string
	kind    int32
	docs    []string
}

type scipDoc struct {
	rel  string
	occs []scipOcc
	syms map[string]*scipSym
}

type scipEmitter struct {
	repo, modPath, goVersion string

	docs map[string]*scipDoc        // repo-relative path -> document
	rels map[string]map[string]bool // symbol -> symbols it implements
	mods map[string]*packages.Module

	// per load (types.Object identity is per packages.Load)
	cache       map[types.Object]string
	fieldPaths  map[*types.Package]map[*types.Var]string
	ifaceOwners map[*types.Package]map[*types.Func]*types.TypeName

	files, testFiles int
}

func newSCIPEmitter(repo, modPath, goVersion string) *scipEmitter {
	return &scipEmitter{
		repo: repo, modPath: modPath, goVersion: goVersion,
		docs: map[string]*scipDoc{}, rels: map[string]map[string]bool{}, mods: map[string]*packages.Module{},
	}
}

func (e *scipEmitter) isModule(path string) bool {
	path = strings.TrimSuffix(path, "_test")
	return path == e.modPath || strings.HasPrefix(path, e.modPath+"/")
}

// isTestVariant reports whether p is a test build of a package
// ("p [p.test]", "p_test [p.test]") or a generated test main ("p.test").
func isTestVariant(p *packages.Package) bool {
	return p.ID != p.PkgPath || strings.HasSuffix(p.ID, ".test")
}

// addLoad indexes one packages.Load result (Tests: true) for one GOOS. Files
// already indexed from an earlier load are skipped; implementation
// relationships are unioned.
func (e *scipEmitter) addLoad(pkgs []*packages.Package) {
	e.cache = map[types.Object]string{}
	e.fieldPaths = map[*types.Package]map[*types.Var]string{}
	e.ifaceOwners = map[*types.Package]map[*types.Func]*types.TypeName{}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if p.Module != nil && e.mods[p.PkgPath] == nil {
			e.mods[p.PkgPath] = p.Module
		}
	})
	var plain, tests []*packages.Package
	for _, p := range pkgs {
		if !e.isModule(p.PkgPath) || p.TypesInfo == nil || p.Types == nil || strings.HasSuffix(p.ID, ".test") {
			continue
		}
		if isTestVariant(p) {
			tests = append(tests, p)
		} else {
			plain = append(plain, p)
		}
	}
	sort.Slice(plain, func(i, j int) bool { return plain[i].ID < plain[j].ID })
	sort.Slice(tests, func(i, j int) bool { return tests[i].ID < tests[j].ID })

	// Implementations among the non-test packages: every module type against
	// every module interface, exactly as the graph's dispatch edges.
	var named []*types.TypeName
	for _, p := range plain {
		named = append(named, pkgTypeNames(p, nil)...)
	}
	e.addImplementations(named, named)

	for _, p := range plain {
		for i, f := range p.Syntax {
			e.file(p, f, i, false)
		}
	}
	// Test variants contribute their _test.go files, and the implementations
	// of types those files declare (mocks, fakes) against the interfaces of the
	// variant and everything it imports from the module.
	for _, p := range tests {
		testOnly := map[string]bool{}
		for i, f := range p.Syntax {
			name := fileName(p, f, i)
			if strings.HasSuffix(name, "_test.go") {
				testOnly[filepath.Clean(name)] = true
				e.file(p, f, i, true)
			}
		}
		cands := pkgTypeNames(p, testOnly)
		if len(cands) == 0 {
			continue
		}
		var ifaces []*types.TypeName
		seen := map[*packages.Package]bool{}
		var visit func(q *packages.Package)
		visit = func(q *packages.Package) {
			if seen[q] || !e.isModule(q.PkgPath) || q.Types == nil {
				return
			}
			seen[q] = true
			ifaces = append(ifaces, scopeTypeNames(q.Types)...)
			paths := make([]string, 0, len(q.Imports))
			for path := range q.Imports {
				paths = append(paths, path)
			}
			sort.Strings(paths)
			for _, path := range paths {
				visit(q.Imports[path])
			}
		}
		visit(p)
		e.addImplementations(ifaces, cands)
	}
}

func fileName(p *packages.Package, f *ast.File, i int) string {
	if i < len(p.CompiledGoFiles) {
		return p.CompiledGoFiles[i]
	}
	return p.Fset.PositionFor(f.Pos(), false).Filename
}

// pkgTypeNames lists p's package-level type names in source order; with
// only set, just those declared in the named files.
func pkgTypeNames(p *packages.Package, only map[string]bool) []*types.TypeName {
	var out []*types.TypeName
	for i, f := range p.Syntax {
		if only != nil && !only[filepath.Clean(fileName(p, f, i))] {
			continue
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, s := range gd.Specs {
				if ts, ok := s.(*ast.TypeSpec); ok {
					if tn, ok := p.TypesInfo.Defs[ts.Name].(*types.TypeName); ok {
						out = append(out, tn)
					}
				}
			}
		}
	}
	return out
}

func scopeTypeNames(pkg *types.Package) []*types.TypeName {
	var out []*types.TypeName
	for _, name := range pkg.Scope().Names() {
		if tn, ok := pkg.Scope().Lookup(name).(*types.TypeName); ok {
			out = append(out, tn)
		}
	}
	return out
}

func (e *scipEmitter) addImplementations(ifaces, cands []*types.TypeName) {
	implementations(ifaces, cands, func(concrete, iface *types.TypeName, cm, im *types.Func) {
		e.addRel(e.global(concrete), e.global(iface))
		e.addRel(e.global(cm), e.global(im))
	})
}

func (e *scipEmitter) addRel(from, to string) {
	if from == "" || to == "" || from == to {
		return
	}
	if e.rels[from] == nil {
		e.rels[from] = map[string]bool{}
	}
	e.rels[from][to] = true
}

// ── symbols ──

func escapeDescriptor(name string) string {
	simple := name != ""
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c == '_' || c == '+' || c == '-' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			simple = false
			break
		}
	}
	if simple {
		return name
	}
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func escapePackageField(s string) string {
	if s == "" {
		return "."
	}
	return strings.ReplaceAll(s, " ", "  ")
}

// pkgPrefix is "scip-go gomod <module> <version> `<path>`/" for a package path.
func (e *scipEmitter) pkgPrefix(path string) string {
	name, version := "", ""
	switch m := e.mods[path]; {
	case e.isModule(path):
		name, version = e.modPath, "."
	case m != nil && m.Path != "std":
		name, version = m.Path, m.Version
	default:
		first := path
		if i := strings.IndexByte(path, '/'); i >= 0 {
			first = path[:i]
		}
		if strings.Contains(first, ".") {
			name, version = path, "."
		} else {
			name, version = "github.com/golang/go/src", e.goVersion
		}
	}
	return "scip-go gomod " + escapePackageField(name) + " " + escapePackageField(version) + " " + escapeDescriptor(path) + "/"
}

// global is obj's SCIP symbol, or "" for file-local and universe objects.
func (e *scipEmitter) global(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	switch o := obj.(type) {
	case *types.Var:
		obj = o.Origin()
	case *types.Func:
		obj = o.Origin()
	}
	if s, ok := e.cache[obj]; ok {
		return s
	}
	s := ""
	if pn, ok := obj.(*types.PkgName); ok {
		s = e.pkgPrefix(pn.Imported().Path())
	} else if d := e.descriptor(obj); d != "" {
		s = e.pkgPrefix(obj.Pkg().Path()) + d
	}
	e.cache[obj] = s
	return s
}

func namedOf(t types.Type) *types.TypeName {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if n, ok := t.(*types.Named); ok {
		return n.Origin().Obj()
	}
	return nil
}

func (e *scipEmitter) descriptor(obj types.Object) string {
	pkg := obj.Pkg()
	scope := pkg.Scope()
	switch o := obj.(type) {
	case *types.TypeName:
		if _, ok := o.Type().(*types.TypeParam); ok || o.Parent() != scope {
			return ""
		}
		return escapeDescriptor(o.Name()) + "#"
	case *types.Const:
		if o.Parent() != scope {
			return ""
		}
		return escapeDescriptor(o.Name()) + "."
	case *types.Var:
		if o.IsField() {
			return e.fieldPath(o)
		}
		if o.Parent() != scope {
			return ""
		}
		return escapeDescriptor(o.Name()) + "."
	case *types.Func:
		sig, ok := o.Type().(*types.Signature)
		if !ok {
			return ""
		}
		recv := sig.Recv()
		if recv == nil {
			if o.Parent() != nil && o.Parent() != scope {
				return ""
			}
			return escapeDescriptor(o.Name()) + "()."
		}
		iface := types.IsInterface(recv.Type())
		tn := namedOf(recv.Type())
		if tn == nil && iface {
			tn = e.ifaceOwner(o)
		}
		if tn == nil || tn.Pkg() != pkg || tn.Parent() != scope {
			return ""
		}
		if iface {
			return escapeDescriptor(tn.Name()) + "#" + escapeDescriptor(o.Name()) + "."
		}
		return escapeDescriptor(tn.Name()) + "#" + escapeDescriptor(o.Name()) + "()."
	}
	return ""
}

// fieldPath is "Type#Field." for a field of a package-level struct type, or
// "Type#Outer.Inner." for a field of an anonymous struct nested in one.
func (e *scipEmitter) fieldPath(v *types.Var) string {
	pkg := v.Pkg()
	m := e.fieldPaths[pkg]
	if m == nil {
		m = map[*types.Var]string{}
		var walk func(t types.Type, prefix string, depth int)
		walk = func(t types.Type, prefix string, depth int) {
			if depth > 8 {
				return
			}
			switch u := types.Unalias(t).(type) {
			case *types.Pointer:
				walk(u.Elem(), prefix, depth+1)
			case *types.Slice:
				walk(u.Elem(), prefix, depth+1)
			case *types.Array:
				walk(u.Elem(), prefix, depth+1)
			case *types.Map:
				walk(u.Elem(), prefix, depth+1)
			case *types.Chan:
				walk(u.Elem(), prefix, depth+1)
			case *types.Struct:
				for i := 0; i < u.NumFields(); i++ {
					f := u.Field(i)
					p := prefix + escapeDescriptor(f.Name()) + "."
					if _, ok := m[f]; !ok {
						m[f] = p
					}
					walk(f.Type(), p, depth+1)
				}
			}
		}
		for _, tn := range scopeTypeNames(pkg) {
			if tn.IsAlias() {
				continue
			}
			if n, ok := tn.Type().(*types.Named); ok {
				if st, ok := n.Underlying().(*types.Struct); ok {
					walk(st, escapeDescriptor(tn.Name())+"#", 0)
				}
			}
		}
		e.fieldPaths[pkg] = m
	}
	return m[v]
}

// ifaceOwner finds the named interface declaring f when f's receiver is the
// bare interface type (interfaces read from export data).
func (e *scipEmitter) ifaceOwner(f *types.Func) *types.TypeName {
	pkg := f.Pkg()
	m := e.ifaceOwners[pkg]
	if m == nil {
		m = map[*types.Func]*types.TypeName{}
		for _, tn := range scopeTypeNames(pkg) {
			if it, ok := tn.Type().Underlying().(*types.Interface); ok && !tn.IsAlias() {
				for i := 0; i < it.NumExplicitMethods(); i++ {
					m[it.ExplicitMethod(i)] = tn
				}
			}
		}
		e.ifaceOwners[pkg] = m
	}
	return m[f]
}

func kindOf(obj types.Object) int32 {
	switch o := obj.(type) {
	case *types.Func:
		sig, ok := o.Type().(*types.Signature)
		if !ok || sig.Recv() == nil {
			return kindFunction
		}
		if types.IsInterface(sig.Recv().Type()) {
			return kindMethodSpecification
		}
		return kindMethod
	case *types.TypeName:
		if o.IsAlias() {
			return kindTypeAlias
		}
		switch o.Type().Underlying().(type) {
		case *types.Struct:
			return kindStruct
		case *types.Interface:
			return kindInterface
		case *types.TypeParam:
			return kindTypeParameter
		}
		return kindType
	case *types.Var:
		if o.IsField() {
			return kindField
		}
		return kindVariable
	case *types.Const:
		return kindConstant
	case *types.PkgName:
		return kindPackage
	}
	return 0
}

// signature is a one-line Go declaration for hover text.
func signature(obj types.Object) string {
	qual := func(p *types.Package) string {
		if p == obj.Pkg() {
			return ""
		}
		return p.Name()
	}
	var s string
	switch o := obj.(type) {
	case *types.TypeName:
		u := o.Type().Underlying()
		switch u.(type) {
		case *types.Struct:
			s = "type " + o.Name() + " struct"
		case *types.Interface:
			s = "type " + o.Name() + " interface"
		default:
			if o.IsAlias() {
				s = "type " + o.Name() + " = " + types.TypeString(types.Unalias(o.Type()), qual)
			} else {
				s = "type " + o.Name() + " " + types.TypeString(u, qual)
			}
		}
	default:
		s = types.ObjectString(obj, qual)
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}

// ── documents ──

type fileCtx struct {
	e      *scipEmitter
	p      *packages.Package
	fset   *token.FileSet
	doc    *scipDoc
	isTest bool
	locals map[types.Object]string
	nextID int
}

func (c *fileCtx) pos(p token.Pos) token.Position { return c.fset.PositionFor(p, false) }

func (c *fileCtx) rangeOf(from, to token.Pos) []int32 {
	a, b := c.pos(from), c.pos(to)
	return []int32{int32(a.Line - 1), int32(a.Column - 1), int32(b.Line - 1), int32(b.Column - 1)}
}

func (c *fileCtx) add(id *ast.Ident, sym string, roles int32, enc []int32) {
	if sym == "" {
		return
	}
	p := c.pos(id.Pos())
	if c.isTest {
		roles |= scipRoleTest
	}
	c.doc.occs = append(c.doc.occs, scipOcc{line: int32(p.Line - 1), col: int32(p.Column - 1), endCol: int32(p.Column - 1 + len(id.Name)), sym: sym, roles: roles, enc: enc})
}

func (c *fileCtx) addRange(from, to token.Pos, sym string, roles int32) {
	a, b := c.pos(from), c.pos(to)
	if a.Line != b.Line || sym == "" {
		return
	}
	if c.isTest {
		roles |= scipRoleTest
	}
	c.doc.occs = append(c.doc.occs, scipOcc{line: int32(a.Line - 1), col: int32(a.Column - 1), endCol: int32(b.Column - 1), sym: sym, roles: roles})
}

func (c *fileCtx) info(sym string, obj types.Object, doc string, global bool) {
	if _, ok := c.doc.syms[sym]; ok {
		return
	}
	s := &scipSym{sym: sym, display: obj.Name(), kind: kindOf(obj)}
	if global {
		s.docs = append(s.docs, "```go\n"+signature(obj)+"\n```")
		if doc = strings.TrimSpace(doc); doc != "" {
			s.docs = append(s.docs, doc)
		}
	}
	c.doc.syms[sym] = s
}

// symbol is obj's global symbol, else its local symbol in this file (one is
// allocated when define is set), else "".
func (c *fileCtx) symbol(obj types.Object, define bool) (string, bool) {
	if s := c.e.global(obj); s != "" {
		return s, true
	}
	if obj == nil || obj.Pkg() == nil {
		return "", false
	}
	if s, ok := c.locals[obj]; ok {
		return s, false
	}
	if !define {
		return "", false
	}
	s := "local " + strconv.Itoa(c.nextID)
	c.nextID++
	c.locals[obj] = s
	return s, false
}

func embeddedIdent(x ast.Expr) *ast.Ident {
	switch t := x.(type) {
	case *ast.Ident:
		return t
	case *ast.StarExpr:
		return embeddedIdent(t.X)
	case *ast.SelectorExpr:
		return t.Sel
	case *ast.IndexExpr:
		return embeddedIdent(t.X)
	case *ast.IndexListExpr:
		return embeddedIdent(t.X)
	case *ast.ParenExpr:
		return embeddedIdent(t.X)
	}
	return nil
}

func commentText(groups ...*ast.CommentGroup) string {
	for _, g := range groups {
		if g != nil {
			if t := strings.TrimSpace(g.Text()); t != "" {
				return t
			}
		}
	}
	return ""
}

func (e *scipEmitter) file(p *packages.Package, f *ast.File, i int, isTest bool) {
	abs := fileName(p, f, i)
	rel, err := filepath.Rel(e.repo, abs)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || !strings.HasSuffix(abs, ".go") {
		return
	}
	rel = filepath.ToSlash(rel)
	if e.docs[rel] != nil {
		return
	}
	doc := &scipDoc{rel: rel, syms: map[string]*scipSym{}}
	e.docs[rel] = doc
	if isTest {
		e.testFiles++
	} else {
		e.files++
	}
	c := &fileCtx{e: e, p: p, fset: p.Fset, doc: doc, isTest: isTest, locals: map[types.Object]string{}}
	info := p.TypesInfo

	// Doc comments and enclosing ranges of declarations.
	docs := map[*ast.Ident]string{}
	encl := map[*ast.Ident]ast.Node{}
	var fields func(x ast.Expr, depth int)
	fields = func(x ast.Expr, depth int) {
		if depth > 8 {
			return
		}
		switch t := x.(type) {
		case *ast.StructType:
			for _, fld := range t.Fields.List {
				idents := fld.Names
				if len(idents) == 0 {
					if id := embeddedIdent(fld.Type); id != nil {
						idents = []*ast.Ident{id}
					}
				}
				for _, id := range idents {
					docs[id] = commentText(fld.Doc, fld.Comment)
					encl[id] = fld
				}
				fields(fld.Type, depth+1)
			}
		case *ast.InterfaceType:
			for _, fld := range t.Methods.List {
				for _, id := range fld.Names {
					docs[id] = commentText(fld.Doc, fld.Comment)
					encl[id] = fld
				}
			}
		case *ast.StarExpr:
			fields(t.X, depth+1)
		case *ast.ArrayType:
			fields(t.Elt, depth+1)
		case *ast.MapType:
			fields(t.Value, depth+1)
		case *ast.ChanType:
			fields(t.Value, depth+1)
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			docs[d.Name] = commentText(d.Doc)
			encl[d.Name] = d
		case *ast.GenDecl:
			lone := !d.Lparen.IsValid()
			for _, s := range d.Specs {
				var node ast.Node = s
				if lone {
					node = d
				}
				groupDoc := (*ast.CommentGroup)(nil)
				if lone {
					groupDoc = d.Doc
				}
				switch s := s.(type) {
				case *ast.TypeSpec:
					docs[s.Name] = commentText(s.Doc, groupDoc, s.Comment)
					encl[s.Name] = node
					fields(s.Type, 0)
				case *ast.ValueSpec:
					for _, id := range s.Names {
						docs[id] = commentText(s.Doc, groupDoc, s.Comment)
						encl[id] = node
					}
				}
			}
		}
	}

	// Identifiers written to.
	writes := map[*ast.Ident]bool{}
	markWrite := func(x ast.Expr) {
		switch t := unparen(x).(type) {
		case *ast.Ident:
			writes[t] = true
		case *ast.SelectorExpr:
			writes[t.Sel] = true
		}
	}
	// Type switch guards (`switch v := x.(type)`) define one object per
	// clause; they all share the guard's local symbol.
	guardOf := map[types.Object]*ast.Ident{}
	guards := map[*ast.Ident]types.Object{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for _, l := range s.Lhs {
				if s.Tok != token.DEFINE {
					markWrite(l)
				} else if id, ok := l.(*ast.Ident); ok && info.Defs[id] == nil && info.Uses[id] != nil {
					writes[id] = true
				}
			}
		case *ast.IncDecStmt:
			markWrite(s.X)
		case *ast.TypeSwitchStmt:
			as, ok := s.Assign.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != 1 {
				break
			}
			id, ok := as.Lhs[0].(*ast.Ident)
			if !ok || id.Name == "_" {
				break
			}
			for _, cl := range s.Body.List {
				if obj := info.Implicits[cl]; obj != nil {
					guardOf[obj] = id
					if guards[id] == nil {
						guards[id] = obj
					}
				}
			}
		}
		return true
	})

	// Pass 1: number the file's locals in source order.
	ast.Inspect(f, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || id.Name == "_" {
			return true
		}
		if obj := guards[id]; obj != nil {
			sym, _ := c.symbol(obj, true)
			for o, gid := range guardOf {
				if gid == id {
					c.locals[o] = sym
				}
			}
			return true
		}
		if obj := info.Defs[id]; obj != nil {
			if _, isPkg := obj.(*types.PkgName); !isPkg {
				c.symbol(obj, true)
			}
		}
		return true
	})

	// The package clause defines the package in one file per package.
	pkgSym := e.pkgPrefix(p.PkgPath)
	roles := int32(0)
	if isPackageDocFile(p, f, i) {
		roles = scipRoleDefinition
		doc.syms[pkgSym] = &scipSym{sym: pkgSym, display: p.Name, kind: kindPackage}
		if t := commentText(f.Doc); t != "" {
			doc.syms[pkgSym].docs = []string{"```go\npackage " + p.Name + "\n```", t}
		}
	}
	c.add(f.Name, pkgSym, roles, nil)

	// Import paths reference their package.
	for _, imp := range f.Imports {
		var pn *types.PkgName
		if imp.Name != nil {
			pn, _ = info.Defs[imp.Name].(*types.PkgName)
		} else {
			pn, _ = info.Implicits[imp].(*types.PkgName)
		}
		if pn == nil {
			continue
		}
		sym := e.pkgPrefix(pn.Imported().Path())
		c.addRange(imp.Path.Pos()+1, imp.Path.End()-1, sym, scipRoleImport)
		if imp.Name != nil && imp.Name.Name != "_" && imp.Name.Name != "." {
			c.add(imp.Name, sym, scipRoleImport, nil)
		}
	}

	// Pass 2: every definition and reference.
	ast.Inspect(f, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || id == f.Name || id.Name == "_" {
			return true
		}
		if obj := guards[id]; obj != nil {
			sym := c.locals[obj]
			c.add(id, sym, scipRoleDefinition, nil)
			c.info(sym, obj, "", false)
			return true
		}
		if obj := info.Defs[id]; obj != nil {
			if _, isPkg := obj.(*types.PkgName); !isPkg {
				sym, global := c.symbol(obj, true)
				var enc []int32
				if node := encl[id]; node != nil {
					enc = c.rangeOf(node.Pos(), node.End())
				}
				c.add(id, sym, scipRoleDefinition, enc)
				if sym != "" {
					c.info(sym, obj, docs[id], global)
				}
			}
		}
		if obj := info.Uses[id]; obj != nil {
			var sym string
			if pn, ok := obj.(*types.PkgName); ok {
				sym = e.pkgPrefix(pn.Imported().Path())
			} else {
				sym, _ = c.symbol(obj, false)
			}
			var r int32
			if writes[id] {
				r |= scipRoleWriteAccess
			}
			c.add(id, sym, r, nil)
		}
		return true
	})
}

// isPackageDocFile picks the file whose package clause defines the package:
// the one with the package doc comment, else <name>.go, else the first file.
func isPackageDocFile(p *packages.Package, f *ast.File, i int) bool {
	pick := -1
	for j, g := range p.Syntax {
		if g.Doc != nil && !strings.HasSuffix(fileName(p, g, j), "_test.go") {
			pick = j
			break
		}
	}
	if pick < 0 {
		for j, g := range p.Syntax {
			if strings.TrimSuffix(filepath.Base(fileName(p, g, j)), ".go") == p.Name {
				pick = j
				break
			}
		}
	}
	if pick < 0 {
		pick = 0
	}
	return pick == i
}

// ── protobuf encoding (scip.proto field numbers) ──

type pb []byte

func (b pb) tag(num int, typ int) pb { return binary.AppendUvarint(b, uint64(num)<<3|uint64(typ)) }
func (b pb) varint(num int, v uint64) pb {
	return binary.AppendUvarint(b.tag(num, 0), v)
}
func (b pb) bytes(num int, v []byte) pb {
	b = binary.AppendUvarint(b.tag(num, 2), uint64(len(v)))
	return append(b, v...)
}
func (b pb) str(num int, s string) pb { return b.bytes(num, []byte(s)) }
func (b pb) packed(num int, vs []int32) pb {
	var inner []byte
	for _, v := range vs {
		inner = binary.AppendUvarint(inner, uint64(uint32(v)))
	}
	return b.bytes(num, inner)
}

func encodeSymbol(s *scipSym, rels []string) []byte {
	var b pb
	b = b.str(1, s.sym) // symbol
	for _, d := range s.docs {
		b = b.str(3, d) // documentation
	}
	for _, r := range rels {
		var rb pb
		rb = rb.str(1, r)    // Relationship.symbol
		rb = rb.varint(3, 1) // is_implementation
		b = b.bytes(4, rb)   // relationships
	}
	if s.kind != 0 {
		b = b.varint(5, uint64(s.kind)) // kind
	}
	if s.display != "" {
		b = b.str(6, s.display) // display_name
	}
	return b
}

func (e *scipEmitter) encodeDoc(d *scipDoc, language string) []byte {
	sort.Slice(d.occs, func(i, j int) bool {
		a, b := d.occs[i], d.occs[j]
		if a.line != b.line {
			return a.line < b.line
		}
		if a.col != b.col {
			return a.col < b.col
		}
		if a.endCol != b.endCol {
			return a.endCol < b.endCol
		}
		if a.sym != b.sym {
			return a.sym < b.sym
		}
		return a.roles < b.roles
	})
	var b pb
	b = b.str(1, d.rel) // relative_path
	for k, o := range d.occs {
		if k > 0 {
			p := d.occs[k-1]
			if p.line == o.line && p.col == o.col && p.endCol == o.endCol && p.sym == o.sym && p.roles == o.roles {
				continue
			}
		}
		var ob pb
		ob = ob.packed(1, []int32{o.line, o.col, o.endCol}) // range
		ob = ob.str(2, o.sym)                               // symbol
		if o.roles != 0 {
			ob = ob.varint(3, uint64(o.roles)) // symbol_roles
		}
		if o.enc != nil {
			ob = ob.packed(7, o.enc) // enclosing_range
		}
		b = b.bytes(2, ob) // occurrences
	}
	syms := make([]string, 0, len(d.syms))
	for s := range d.syms {
		syms = append(syms, s)
	}
	sort.Strings(syms)
	for _, s := range syms {
		var rels []string
		for r := range e.rels[s] {
			rels = append(rels, r)
		}
		sort.Strings(rels)
		b = b.bytes(3, encodeSymbol(d.syms[s], rels)) // symbols
	}
	b = b.str(4, language)
	b = b.varint(6, 1) // position_encoding: UTF8CodeUnitOffsetFromLineStart
	return b
}

func (e *scipEmitter) write(path string) (docs, occs, syms int, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, 0, 0, err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, 0, 0, err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	var meta pb
	var tool pb
	tool = tool.str(1, "overkill-goextract") // ToolInfo.name
	tool = tool.str(2, "1")                  // ToolInfo.version
	meta = meta.bytes(2, tool)               // tool_info
	root := (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(e.repo), "/")}).String()
	meta = meta.str(3, root) // project_root
	meta = meta.varint(4, 1) // text_document_encoding: UTF8
	var head pb
	head = head.bytes(1, meta)
	if _, err := w.Write(head); err != nil {
		f.Close()
		return 0, 0, 0, err
	}
	rels := make([]string, 0, len(e.docs))
	for rel := range e.docs {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		d := e.docs[rel]
		occs += len(d.occs)
		syms += len(d.syms)
		var b pb
		b = b.bytes(2, e.encodeDoc(d, "go"))
		if _, err := w.Write(b); err != nil {
			f.Close()
			return 0, 0, 0, err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return 0, 0, 0, err
	}
	if err := f.Close(); err != nil {
		return 0, 0, 0, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return 0, 0, 0, fmt.Errorf("rename %s: %w", tmp, err)
	}
	return len(rels), occs, syms, nil
}
