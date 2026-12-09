package main

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// loader processes one packages.Load result (one GOOS) into the shared graph.
type loader struct {
	g       *graph
	repo    string
	modPath string
	pkgs    []*packages.Package // module packages, sorted by path
	fset    *token.FileSet
	info    *types.Info // union of every module package's Info (AST keys are disjoint)
	pkgOf   map[*ast.File]*packages.Package

	fieldID     map[*types.Var]string
	fieldByPos  map[token.Pos]string
	fieldOwner  map[*types.Var]string // field -> owning named type name
	funcDecls   map[*types.Func]*ast.FuncDecl
	namedTypes  []*types.TypeName // module package-level type names, in source order
	paramOf     map[*types.Var]paramRef
	assigns     map[types.Object][]ast.Expr
	litVar      map[*ast.FuncLit]types.Object
	jobs        []walkJob
	calls       []callRec
	strLits     []litRec
	switches    []switchRec
	methodCmps  []cmpRec
	bridgeLits  map[*ast.BasicLit]bool
	cobraLits   []cobraLitRec
	fieldAssign []fieldAssignRec
	compLits    []compLitRec
	rangeX      map[types.Object]ast.Expr // range value var -> ranged expression

	eventFields map[*types.Var]bool
	eventEnums  map[*types.TypeName]bool
}

type paramRef struct {
	fn  *types.Func
	idx int
}

type walkJob struct {
	n    ast.Node
	from string
}

type callRec struct {
	call    *ast.CallExpr
	from    string
	innerFn ast.Node // *ast.FuncDecl or *ast.FuncLit that lexically contains the call
}

type litRec struct {
	lit  *ast.BasicLit
	val  string
	from string
}

type switchRec struct {
	sw   *ast.SwitchStmt
	from string
}

type cmpRec struct {
	x    *ast.BinaryExpr
	from string
}

type cobraLitRec struct {
	lit     *ast.CompositeLit
	from    string
	innerFn ast.Node
}

type fieldAssignRec struct {
	sel  *ast.SelectorExpr
	rhs  ast.Expr
	from string
}

func newLoader(g *graph, repo, modPath string, all []*packages.Package) *loader {
	l := &loader{
		g: g, repo: repo, modPath: modPath,
		info: &types.Info{
			Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
			Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
			Implicits: map[ast.Node]types.Object{},
		},
		pkgOf:       map[*ast.File]*packages.Package{},
		fieldID:     map[*types.Var]string{},
		fieldByPos:  map[token.Pos]string{},
		fieldOwner:  map[*types.Var]string{},
		funcDecls:   map[*types.Func]*ast.FuncDecl{},
		paramOf:     map[*types.Var]paramRef{},
		assigns:     map[types.Object][]ast.Expr{},
		litVar:      map[*ast.FuncLit]types.Object{},
		bridgeLits:  map[*ast.BasicLit]bool{},
		rangeX:      map[types.Object]ast.Expr{},
		eventFields: map[*types.Var]bool{},
		eventEnums:  map[*types.TypeName]bool{},
	}
	// Test-support packages (Go convention: a name ending in "test", such as gatewaytest) that
	// no loaded package imports exist only for _test.go files, which are not loaded.
	imported := map[string]bool{}
	for _, p := range all {
		for path := range p.Imports {
			imported[path] = true
		}
	}
	for _, p := range all {
		if !l.isModule(p.PkgPath) || p.TypesInfo == nil || p.Types == nil {
			continue
		}
		if strings.HasSuffix(p.Name, "test") && !imported[p.PkgPath] {
			continue
		}
		l.pkgs = append(l.pkgs, p)
		if l.fset == nil {
			l.fset = p.Fset
		}
		ti := p.TypesInfo
		for k, v := range ti.Types {
			l.info.Types[k] = v
		}
		for k, v := range ti.Defs {
			l.info.Defs[k] = v
		}
		for k, v := range ti.Uses {
			l.info.Uses[k] = v
		}
		for k, v := range ti.Selections {
			l.info.Selections[k] = v
		}
		for k, v := range ti.Implicits {
			l.info.Implicits[k] = v
		}
	}
	return l
}

func (l *loader) isModule(path string) bool {
	return path == l.modPath || strings.HasPrefix(path, l.modPath+"/")
}

func (l *loader) loc(pos token.Pos) loc {
	if !pos.IsValid() || l.fset == nil {
		return loc{}
	}
	p := l.fset.Position(pos)
	rel, err := filepath.Rel(l.repo, p.Filename)
	if err != nil || strings.HasPrefix(rel, "..") {
		return loc{File: filepath.ToSlash(p.Filename), Line: p.Line}
	}
	return loc{File: filepath.ToSlash(rel), Line: p.Line}
}

func (l *loader) relPkg(path string) string {
	if path == l.modPath {
		return "."
	}
	return strings.TrimPrefix(path, l.modPath+"/")
}

func (l *loader) run() {
	l.declare()
	l.detectEvents()
	for _, j := range l.jobs {
		l.walk(j.n, j.from)
	}
	l.bridgeSwitches()
	l.bridgeMethodCompares()
	l.bridgeCalls()
	l.bridgeRegisterCalls()
	l.bridgeMethodTables()
	l.bridgeRPCClientCalls()
	l.bridgeEmitCalls()
	l.bridgeCobra()
	l.dispatch()
	l.bridgeTools()
	l.bridgeConfig()
	l.bridgeLiterals()
}

// ── ids ───────────────────────────────────────────────────────────────

func (l *loader) externPkg(path string) string {
	id := "gopkg:" + path
	if l.g.nodes[id] == nil || len(l.g.nodes[id].goos) == 0 || !l.g.nodes[id].goos[l.g.curGOOS] {
		n := l.g.add(id, "gopkg", path, loc{})
		n.prop("extern", true)
		first := path
		if i := strings.IndexByte(path, '/'); i >= 0 {
			first = path[:i]
		}
		n.prop("std", !strings.Contains(first, "."))
	}
	return id
}

func (l *loader) methodID(f *types.Func) string {
	f = f.Origin()
	sig, ok := f.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return ""
	}
	t := types.Unalias(sig.Recv().Type())
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	named, ok := t.(*types.Named)
	if !ok {
		return ""
	}
	obj := named.Origin().Obj()
	if obj.Pkg() == nil {
		return ""
	}
	if !l.isModule(obj.Pkg().Path()) {
		return l.externPkg(obj.Pkg().Path())
	}
	return "go:" + obj.Pkg().Path() + "." + obj.Name() + "." + f.Name()
}

// objID maps a referenced object to its graph node id. Locals, labels and
// universe objects return "".
func (l *loader) objID(obj types.Object) string {
	if obj == nil {
		return ""
	}
	if pn, ok := obj.(*types.PkgName); ok {
		p := pn.Imported().Path()
		if l.isModule(p) {
			return "gopkg:" + p
		}
		return l.externPkg(p)
	}
	if obj.Pkg() == nil {
		return ""
	}
	path := obj.Pkg().Path()
	if !l.isModule(path) {
		switch obj.(type) {
		case *types.Label:
			return ""
		}
		if v, ok := obj.(*types.Var); ok && !v.IsField() && v.Parent() != obj.Pkg().Scope() {
			return ""
		}
		return l.externPkg(path)
	}
	scope := obj.Pkg().Scope()
	switch o := obj.(type) {
	case *types.Func:
		o = o.Origin()
		if sig, ok := o.Type().(*types.Signature); ok && sig.Recv() != nil {
			return l.methodID(o)
		}
		if o.Parent() == scope {
			return "go:" + path + "." + o.Name()
		}
	case *types.Var:
		if o.IsField() {
			o = o.Origin()
			if id := l.fieldID[o]; id != "" {
				return id
			}
			return l.fieldByPos[o.Pos()]
		}
		if o.Parent() == scope && o.Name() != "_" {
			return "go:" + path + "." + o.Name()
		}
	case *types.Const:
		if o.Parent() == scope {
			return "go:" + path + "." + o.Name()
		}
	case *types.TypeName:
		if o.Parent() == scope {
			return "go:" + path + "." + o.Name()
		}
	}
	return ""
}

// ── declarations ──────────────────────────────────────────────────────

func (l *loader) declare() {
	for _, p := range l.pkgs {
		pkgID := "gopkg:" + p.PkgPath
		dir := ""
		if len(p.GoFiles) > 0 {
			dir = l.loc(token.NoPos).File
			if rel, err := filepath.Rel(l.repo, filepath.Dir(p.GoFiles[0])); err == nil {
				dir = filepath.ToSlash(rel)
			}
		}
		n := l.g.add(pkgID, "gopkg", p.Name, loc{File: dir})
		n.prop("path", p.PkgPath)
		files := append([]*ast.File(nil), p.Syntax...)
		sortFiles(l, files)
		for _, f := range files {
			l.pkgOf[f] = p
			for _, imp := range f.Imports {
				ip, _ := strconv.Unquote(imp.Path.Value)
				to := "gopkg:" + ip
				if !l.isModule(ip) {
					to = l.externPkg(ip)
				}
				l.g.edge(pkgID, to, "uses", l.loc(imp.Pos()))
			}
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					l.declFunc(p, pkgID, d)
				case *ast.GenDecl:
					for _, s := range d.Specs {
						switch s := s.(type) {
						case *ast.TypeSpec:
							l.declType(p, pkgID, s)
						case *ast.ValueSpec:
							l.declValue(p, pkgID, d.Tok, s)
						}
					}
				}
			}
		}
	}
}

func sortFiles(l *loader, files []*ast.File) {
	name := func(f *ast.File) string { return l.fset.Position(f.Package).Filename }
	for i := 1; i < len(files); i++ {
		for j := i; j > 0 && name(files[j]) < name(files[j-1]); j-- {
			files[j], files[j-1] = files[j-1], files[j]
		}
	}
}

func (l *loader) declFunc(p *packages.Package, pkgID string, d *ast.FuncDecl) {
	fobj, _ := l.info.Defs[d.Name].(*types.Func)
	if fobj == nil {
		return
	}
	at := l.loc(d.Name.Pos())
	var id string
	if d.Recv == nil {
		if d.Name.Name == "init" {
			id = "go:" + p.PkgPath + ".init@" + at.File + ":" + itoa(at.Line)
		} else {
			id = "go:" + p.PkgPath + "." + d.Name.Name
		}
		l.g.add(id, "func", d.Name.Name, at)
		l.g.edge(pkgID, id, "contains", at)
	} else {
		id = l.methodID(fobj)
		if !strings.HasPrefix(id, "go:") {
			return
		}
		n := l.g.add(id, "method", d.Name.Name, at)
		typeID := id[:strings.LastIndexByte(id, '.')]
		n.prop("recv", strings.TrimPrefix(typeID, "go:"+p.PkgPath+"."))
		l.g.edge(typeID, id, "contains", at)
	}
	l.funcDecls[fobj] = d
	sig := fobj.Type().(*types.Signature)
	for i := 0; i < sig.Params().Len(); i++ {
		l.paramOf[sig.Params().At(i)] = paramRef{fobj, i}
	}
	l.jobs = append(l.jobs, walkJob{d, id})
}

func (l *loader) declType(p *packages.Package, pkgID string, s *ast.TypeSpec) {
	tn, _ := l.info.Defs[s.Name].(*types.TypeName)
	if tn == nil {
		return
	}
	at := l.loc(s.Name.Pos())
	id := "go:" + p.PkgPath + "." + s.Name.Name
	n := l.g.add(id, "type", s.Name.Name, at)
	l.g.edge(pkgID, id, "contains", at)
	l.namedTypes = append(l.namedTypes, tn)
	kind := "named"
	if tn.IsAlias() {
		kind = "alias"
	} else {
		switch tn.Type().Underlying().(type) {
		case *types.Struct:
			kind = "struct"
		case *types.Interface:
			kind = "interface"
		case *types.Signature:
			kind = "func"
		case *types.Basic:
			kind = "basic"
		case *types.Map:
			kind = "map"
		case *types.Slice, *types.Array:
			kind = "slice"
		}
	}
	n.prop("typekind", kind)
	if s.TypeParams != nil {
		l.jobs = append(l.jobs, walkJob{s.TypeParams, id})
	}
	l.declTypeExpr(s.Type, id, s.Name.Name, true)
}

// declTypeExpr declares struct fields (recursively, for anonymous nested
// structs) and interface methods under prefix, and queues reference walks
// with the most specific "from" node.
func (l *loader) declTypeExpr(expr ast.Expr, prefix, owner string, top bool) {
	switch t := expr.(type) {
	case *ast.StructType:
		st, _ := l.info.TypeOf(t).(*types.Struct)
		if st == nil {
			return
		}
		i := 0
		for _, f := range t.Fields.List {
			names := f.Names
			count := len(names)
			if count == 0 {
				count = 1
			}
			for k := 0; k < count && i < st.NumFields(); k++ {
				v := st.Field(i)
				tag := st.Tag(i)
				i++
				pos := v.Pos()
				if k < len(names) {
					pos = names[k].Pos()
				}
				fid := prefix + "." + v.Name()
				at := l.loc(pos)
				n := l.g.add(fid, "field", v.Name(), at)
				if tag != "" {
					n.prop("tag", tag)
				}
				if v.Embedded() {
					n.prop("embedded", true)
				}
				l.g.edge(prefix, fid, "contains", at)
				l.fieldID[v] = fid
				l.fieldByPos[v.Pos()] = fid
				l.fieldOwner[v] = owner
				inner := stripComposite(f.Type)
				if innerStruct, ok := inner.(*ast.StructType); ok {
					l.declTypeExpr(innerStruct, fid, owner, false)
					l.jobs = append(l.jobs, walkJob{skipStruct{f.Type, innerStruct}, fid})
				} else {
					l.jobs = append(l.jobs, walkJob{f.Type, fid})
				}
			}
		}
	case *ast.InterfaceType:
		if !top {
			l.jobs = append(l.jobs, walkJob{t, prefix})
			return
		}
		for _, m := range t.Methods.List {
			if len(m.Names) == 0 {
				l.jobs = append(l.jobs, walkJob{m.Type, prefix}) // embedded interface / type-set term
				continue
			}
			for _, name := range m.Names {
				mid := prefix + "." + name.Name
				at := l.loc(name.Pos())
				n := l.g.add(mid, "method", name.Name, at)
				n.prop("abstract", true)
				n.prop("recv", owner)
				l.g.edge(prefix, mid, "contains", at)
				l.jobs = append(l.jobs, walkJob{m.Type, mid})
			}
		}
	default:
		if inner, ok := stripComposite(expr).(*ast.StructType); ok && top {
			l.declTypeExpr(inner, prefix, owner, false)
			l.jobs = append(l.jobs, walkJob{skipStruct{expr, inner}, prefix})
			return
		}
		l.jobs = append(l.jobs, walkJob{expr, prefix})
	}
}

// skipStruct walks an expression but not the nested struct (whose fields
// are walked under their own ids).
type skipStruct struct {
	ast.Expr
	skip *ast.StructType
}

func stripComposite(e ast.Expr) ast.Expr {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.ArrayType:
			e = t.Elt
		case *ast.MapType:
			e = t.Value
		case *ast.ChanType:
			e = t.Value
		case *ast.ParenExpr:
			e = t.X
		default:
			return e
		}
	}
}

func (l *loader) declValue(p *packages.Package, pkgID string, tok token.Token, s *ast.ValueSpec) {
	kind := "var"
	if tok == token.CONST {
		kind = "const"
	}
	ids := make([]string, len(s.Names))
	for i, name := range s.Names {
		obj := l.info.Defs[name]
		at := l.loc(name.Pos())
		id := "go:" + p.PkgPath + "." + name.Name
		if name.Name == "_" {
			id = "go:" + p.PkgPath + "._@" + at.File + ":" + itoa(at.Line)
		}
		ids[i] = id
		n := l.g.add(id, kind, name.Name, at)
		l.g.edge(pkgID, id, "contains", at)
		if c, ok := obj.(*types.Const); ok && c.Val() != nil {
			n.prop("value", c.Val().ExactString())
		}
		if obj != nil && i < len(s.Values) && len(s.Values) == len(s.Names) {
			l.assigns[obj] = append(l.assigns[obj], s.Values[i])
		}
		if s.Type != nil {
			if inner, ok := stripComposite(s.Type).(*ast.StructType); ok {
				l.declTypeExpr(inner, id, name.Name, false)
				l.jobs = append(l.jobs, walkJob{skipStruct{s.Type, inner}, id})
			} else {
				l.jobs = append(l.jobs, walkJob{s.Type, id})
			}
		}
	}
	if len(s.Values) == len(s.Names) {
		for i, v := range s.Values {
			l.jobs = append(l.jobs, walkJob{v, ids[i]})
		}
	} else {
		for _, v := range s.Values {
			for _, id := range ids {
				l.jobs = append(l.jobs, walkJob{v, id})
			}
		}
	}
}

// ── reference walk ────────────────────────────────────────────────────

func (l *loader) walk(root ast.Node, from string) {
	var skip *ast.StructType
	if ss, ok := root.(skipStruct); ok {
		root, skip = ss.Expr, ss.skip
	}
	var stack []ast.Node
	innerFn := func() ast.Node {
		for i := len(stack) - 1; i >= 0; i-- {
			switch stack[i].(type) {
			case *ast.FuncLit, *ast.FuncDecl:
				return stack[i]
			}
		}
		return nil
	}
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if skip != nil && n == ast.Node(skip) {
			return false
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.Ident:
			if obj := l.info.Uses[x]; obj != nil {
				if to := l.objID(obj); to != "" {
					l.g.edge(from, to, "uses", l.loc(x.Pos()))
				}
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if v, err := strconv.Unquote(x.Value); err == nil {
					l.strLits = append(l.strLits, litRec{x, v, from})
				}
			}
		case *ast.CallExpr:
			l.calls = append(l.calls, callRec{x, from, innerFn()})
		case *ast.CompositeLit:
			l.compositeLit(x, from, innerFn())
			l.compLits = append(l.compLits, compLitRec{x, from})
		case *ast.AssignStmt:
			l.assignStmt(x, from)
		case *ast.ValueSpec:
			if len(x.Values) == len(x.Names) {
				for i, name := range x.Names {
					if obj := l.info.Defs[name]; obj != nil {
						l.assigns[obj] = append(l.assigns[obj], x.Values[i])
					}
				}
			}
		case *ast.SwitchStmt:
			l.switches = append(l.switches, switchRec{x, from})
		case *ast.RangeStmt:
			// for _, v := range []T{a, b} — v takes each literal element.
			if id, ok := x.Value.(*ast.Ident); ok {
				if obj := l.info.Defs[id]; obj != nil {
					l.rangeX[obj] = x.X
				}
				if cl, ok := unparen(x.X).(*ast.CompositeLit); ok {
					if obj := l.info.Defs[id]; obj != nil {
						for _, elt := range cl.Elts {
							if _, kv := elt.(*ast.KeyValueExpr); !kv {
								l.assigns[obj] = append(l.assigns[obj], elt)
							}
						}
					}
				}
			}
		case *ast.BinaryExpr:
			if x.Op == token.EQL || x.Op == token.NEQ {
				l.eventCompare(x, from)
				l.methodCmps = append(l.methodCmps, cmpRec{x, from})
			}
		case *ast.FuncDecl:
			if x.Recv != nil {
				// receiver params of methods for paramOf are not needed
			}
		}
		return true
	})
}

func (l *loader) assignStmt(x *ast.AssignStmt, from string) {
	if len(x.Lhs) != len(x.Rhs) {
		return
	}
	for i, lhs := range x.Lhs {
		rhs := x.Rhs[i]
		switch lh := lhs.(type) {
		case *ast.Ident:
			obj := l.info.Defs[lh]
			if obj == nil {
				obj = l.info.Uses[lh]
			}
			if obj != nil {
				l.assigns[obj] = append(l.assigns[obj], rhs)
				if fl, ok := rhs.(*ast.FuncLit); ok {
					l.litVar[fl] = obj
				}
			}
		case *ast.SelectorExpr:
			if v, ok := l.info.Uses[lh.Sel].(*types.Var); ok && v.IsField() {
				if l.eventFields[v.Origin()] {
					if ev := l.eventIDFromExpr(rhs); ev != "" {
						l.ensureEvent(ev, rhs.Pos())
						l.g.edge(from, ev, "emits", l.loc(rhs.Pos()))
					}
				}
				if isCobraField(v) {
					l.fieldAssign = append(l.fieldAssign, fieldAssignRec{lh, rhs, from})
				}
			}
		}
	}
}

// structTag returns the name part of a struct tag key.
func structTag(tag, key string) string {
	v := reflect.StructTag(tag).Get(key)
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return v
}
