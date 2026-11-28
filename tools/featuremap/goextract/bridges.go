package main

import (
	"go/ast"
	"go/constant"
	"go/types"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

func (l *loader) constString(e ast.Expr) (string, bool) {
	tv, ok := l.info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(tv.Value), true
}

// calleeObj returns the object a call's function expression names
// (*types.Func for funcs/methods, *types.Var for func-typed variables).
func (l *loader) calleeObj(call *ast.CallExpr) types.Object {
	fun := unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	if id := identOf(fun); id != nil {
		return l.info.Uses[id]
	}
	return nil
}

func (l *loader) calleeFunc(call *ast.CallExpr) *types.Func {
	f, _ := l.calleeObj(call).(*types.Func)
	if f != nil {
		f = f.Origin()
	}
	return f
}

func (l *loader) isModuleObj(o types.Object) bool {
	return o != nil && o.Pkg() != nil && l.isModule(o.Pkg().Path())
}

// pkgOfID extracts the import path from a go:<path>.<Name>... id.
func pkgOfID(id string) string {
	s := strings.TrimPrefix(id, "go:")
	i := strings.LastIndexByte(s, '/')
	if i < 0 {
		i = 0
	}
	if j := strings.IndexByte(s[i:], '.'); j >= 0 {
		return s[:i+j]
	}
	return s
}

// firstModuleCall returns the id of the first module function/method called
// (in source order) within stmts, ignoring nested function literals.
func (l *loader) firstModuleCall(stmts []ast.Stmt) string {
	found := ""
	for _, s := range stmts {
		ast.Inspect(s, func(n ast.Node) bool {
			if found != "" {
				return false
			}
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if c, ok := n.(*ast.CallExpr); ok {
				if f := l.calleeFunc(c); f != nil && l.isModuleObj(f) {
					if id := l.objID(f); strings.HasPrefix(id, "go:") {
						found = id
						return false
					}
				}
			}
			return true
		})
		if found != "" {
			break
		}
	}
	return found
}

// resolveHandler finds the code a handler expression ultimately runs:
// function values passed (s.handleX inside s.withMiddleware(s.handleX)),
// else the enclosing declaration for function literals, else factory calls.
func (l *loader) resolveHandler(expr ast.Expr, from string) []string {
	if expr == nil {
		return []string{from}
	}
	callee := map[*ast.Ident]bool{}
	var refs, callees, litUses []string
	lit := false
	// A function literal registered from inside a package init function: init only wires
	// commands up (and touches rootCmd, which reaches every command), so the handler is the
	// literal itself, represented by the module symbols its body uses.
	inInit := strings.HasSuffix(from, ".init") || strings.Contains(from, ".init@")
	ast.Inspect(expr, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			lit = true
			if inInit {
				seen := map[string]bool{}
				ast.Inspect(x.Body, func(m ast.Node) bool {
					if id, ok := m.(*ast.Ident); ok {
						if obj := l.info.Uses[id]; obj != nil {
							if to := l.objID(obj); strings.HasPrefix(to, "go:") && !seen[to] {
								seen[to] = true
								litUses = append(litUses, to)
							}
						}
					}
					return true
				})
			}
			return false
		case *ast.CallExpr:
			if id := identOf(unparen(x.Fun)); id != nil {
				callee[id] = true
			}
		case *ast.Ident:
			f, ok := l.info.Uses[x].(*types.Func)
			if !ok || !l.isModuleObj(f) {
				return true
			}
			id := l.objID(f)
			if !strings.HasPrefix(id, "go:") {
				return true
			}
			if callee[x] {
				callees = append(callees, id)
			} else {
				refs = append(refs, id)
			}
		}
		return true
	})
	switch {
	case len(refs) > 0:
		return refs
	case lit && len(litUses) > 0:
		return litUses
	case lit:
		return []string{from}
	case len(callees) > 0:
		return callees
	}
	return []string{from}
}

var httpVerbs = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "CONNECT": true, "TRACE": true}

var slashName = regexp.MustCompile(`^/[a-z][a-z0-9_-]*$`)

// ── switch-based dispatch: JSON-RPC methods, slash commands, event handlers ──

func (l *loader) bridgeSwitches() {
	for _, r := range l.switches {
		sw := r.sw
		if sw.Tag == nil {
			continue
		}
		pkg := pkgOfID(r.from)
		rel := l.relPkg(pkg)
		isEvent := l.isEventTag(sw.Tag)
		isRPC := false
		if l.isMethodTag(sw.Tag) {
			// a JSON-RPC method switch has at least one namespaced method
			// ("fun.fact", "tools/list"); this excludes e.g. email auth
			// method switches ("spf", "dkim").
			for _, st := range sw.Body.List {
				for _, e := range st.(*ast.CaseClause).List {
					if s, ok := l.constString(e); ok && strings.ContainsAny(s, "./") && !strings.HasPrefix(s, "/") {
						isRPC = true
					}
				}
			}
		}
		isSlashField := false
		if sel, ok := unparen(sw.Tag).(*ast.SelectorExpr); ok {
			if v, ok := l.info.Uses[sel.Sel].(*types.Var); ok && v.IsField() && strings.Contains(l.fieldOwner[v.Origin()], "Slash") {
				isSlashField = true
			}
		}
		isSlashLit := false
		if !isRPC && !isEvent && !isSlashField && !tagLooksLikePath(sw.Tag) {
			n, bad := 0, false
			for _, st := range sw.Body.List {
				for _, e := range st.(*ast.CaseClause).List {
					if s, ok := l.constString(e); ok {
						if slashName.MatchString(s) {
							n++
						} else {
							bad = true
						}
					}
				}
			}
			isSlashLit = n >= 2 && !bad
		}
		if !isEvent && !isRPC && !isSlashField && !isSlashLit {
			continue
		}
		surface := "core"
		if strings.HasPrefix(rel, "internal/gateway") {
			surface = "gateway"
		}
		for _, st := range sw.Body.List {
			cc := st.(*ast.CaseClause)
			target := l.firstModuleCall(cc.Body)
			for _, e := range cc.List {
				at := l.loc(e.Pos())
				if bl, ok := unparen(e).(*ast.BasicLit); ok {
					l.bridgeLits[bl] = true
				}
				switch {
				case isEvent:
					ev := l.eventIDFromExpr(e)
					if ev == "" {
						continue
					}
					l.ensureEvent(ev, e.Pos())
					l.g.edge(r.from, ev, "listens", at)
					// mapping functions: case EventX: return "wire_name"
					for _, s := range cc.Body {
						if ret, ok := s.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
							if w, ok := l.constString(ret.Results[0]); ok && w != "" && "event:"+w != ev {
								l.ensureEvent("event:"+w, ret.Results[0].Pos())
								l.g.edge(ev, "event:"+w, "emits", l.loc(ret.Results[0].Pos()))
							}
						}
					}
				case isRPC:
					s, ok := l.constString(e)
					if !ok || httpVerbs[s] || !strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz") {
						continue
					}
					id := "rpc:" + s
					n := l.g.ensure(id, "rpc", s, at)
					n.addSet("pkgs", rel)
					l.g.edge(id, r.from, "registers", at)
					l.g.edge(id, target, "registers", at)
				case isSlashField || isSlashLit:
					s, ok := l.constString(e)
					if !ok || s == "" {
						continue
					}
					if !strings.HasPrefix(s, "/") {
						s = "/" + s
					}
					id := "slash:" + surface + ":" + s
					n := l.g.ensure(id, "slash", s, at)
					n.addSet("pkgs", rel)
					l.g.edge(id, r.from, "registers", at)
					l.g.edge(id, target, "registers", at)
				}
			}
		}
	}
}

func tagLooksLikePath(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			low := strings.ToLower(id.Name)
			if strings.Contains(low, "path") || strings.Contains(low, "url") || strings.Contains(low, "route") {
				found = true
			}
		}
		return !found
	})
	return found
}

// isMethodTag: a string switch over a variable named "method" or a module
// struct field named Method (net/http's Request.Method is excluded).
func (l *loader) isMethodTag(e ast.Expr) bool {
	tv, ok := l.info.Types[e]
	if !ok || tv.Type == nil {
		return false
	}
	if b, ok := tv.Type.Underlying().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
		return false
	}
	switch x := unparen(e).(type) {
	case *ast.Ident:
		return strings.EqualFold(x.Name, "method")
	case *ast.SelectorExpr:
		if x.Sel.Name != "Method" {
			return false
		}
		v, ok := l.info.Uses[x.Sel].(*types.Var)
		return ok && v.IsField() && l.isModuleObj(v)
	}
	return false
}

// ── call-based registration: HTTP routes and Handle("method", fn) ──

type routeWrapper struct{ pat, handler, methods int }

func (l *loader) bridgeCalls() {
	wrappers := map[types.Object]routeWrapper{}
	var wrapperOrder []types.Object
	for _, c := range l.calls {
		fn := l.calleeFunc(c.call)
		if fn == nil {
			continue
		}
		name := fn.Name()
		if name != "HandleFunc" && name != "Handle" && name != "HandleMethod" {
			continue
		}
		isHTTP := isNetHTTPRegistration(fn)
		if !isHTTP && !l.isModuleObj(fn) {
			continue
		}
		args := c.call.Args
		if len(args) < 2 {
			continue
		}
		if s, ok := l.constString(args[0]); ok {
			l.registerRoute(isHTTP, s, nil, args[1], c.from, args[0])
			continue
		}
		// pattern comes from a parameter of the enclosing function: a wrapper.
		sig, key := l.fnSig(c.innerFn)
		if sig == nil || key == nil {
			continue
		}
		w := routeWrapper{pat: paramIndex(l, sig, args[0]), handler: paramIndex(l, sig, args[1]), methods: -1}
		if w.pat < 0 {
			continue
		}
		if sig.Variadic() {
			last := sig.Params().At(sig.Params().Len() - 1)
			if sl, ok := last.Type().(*types.Slice); ok {
				if b, ok := sl.Elem().Underlying().(*types.Basic); ok && b.Info()&types.IsString != 0 {
					w.methods = sig.Params().Len() - 1
				}
			}
		}
		if _, seen := wrappers[key]; !seen {
			wrapperOrder = append(wrapperOrder, key)
		}
		wrappers[key] = routeWrapper{w.pat, w.handler, w.methods}
		_ = isHTTP
	}
	if len(wrappers) == 0 {
		return
	}
	for _, c := range l.calls {
		obj := l.calleeObj(c.call)
		if f, ok := obj.(*types.Func); ok {
			obj = f.Origin()
		}
		w, ok := wrappers[obj]
		if !ok || w.pat >= len(c.call.Args) {
			continue
		}
		pat, ok := l.constString(c.call.Args[w.pat])
		if !ok {
			continue
		}
		var handler ast.Expr
		if w.handler >= 0 && w.handler < len(c.call.Args) {
			handler = c.call.Args[w.handler]
		}
		var methods []string
		if w.methods >= 0 {
			for _, a := range c.call.Args[min(w.methods, len(c.call.Args)):] {
				if s, ok := l.constString(a); ok {
					methods = append(methods, s)
				}
			}
		}
		l.registerRoute(true, pat, methods, handler, c.from, c.call.Args[w.pat])
	}
	_ = wrapperOrder
}

func isNetHTTPRegistration(fn *types.Func) bool {
	if fn.Pkg() == nil || fn.Pkg().Path() != "net/http" {
		return false
	}
	return true
}

func (l *loader) fnSig(fn ast.Node) (*types.Signature, types.Object) {
	switch f := fn.(type) {
	case *ast.FuncDecl:
		obj, _ := l.info.Defs[f.Name].(*types.Func)
		if obj == nil {
			return nil, nil
		}
		return obj.Type().(*types.Signature), obj
	case *ast.FuncLit:
		sig, _ := l.info.TypeOf(f).(*types.Signature)
		return sig, l.litVar[f]
	}
	return nil, nil
}

func paramIndex(l *loader, sig *types.Signature, e ast.Expr) int {
	id, ok := unparen(e).(*ast.Ident)
	if !ok {
		return -1
	}
	v := l.info.Uses[id]
	for i := 0; i < sig.Params().Len(); i++ {
		if sig.Params().At(i) == v {
			return i
		}
	}
	return -1
}

func (l *loader) registerRoute(isHTTP bool, pattern string, methods []string, handler ast.Expr, from string, patExpr ast.Expr) {
	if bl, ok := unparen(patExpr).(*ast.BasicLit); ok {
		l.bridgeLits[bl] = true
	}
	at := l.loc(patExpr.Pos())
	rel := l.relPkg(pkgOfID(from))
	var ids []string
	if isHTTP || strings.HasPrefix(pattern, "/") {
		path := pattern
		if i := strings.IndexByte(pattern, ' '); i > 0 && httpVerbs[pattern[:i]] {
			methods = []string{pattern[:i]}
			path = strings.TrimSpace(pattern[i+1:])
		}
		if len(methods) == 0 {
			methods = []string{"ANY"}
		}
		for _, m := range methods {
			id := "http:" + m + " " + path
			n := l.g.ensure(id, "http", m+" "+path, at)
			n.prop("path", path)
			n.addSet("pkgs", rel)
			ids = append(ids, id)
		}
	} else {
		id := "rpc:" + pattern
		n := l.g.ensure(id, "rpc", pattern, at)
		n.addSet("pkgs", rel)
		ids = append(ids, id)
	}
	for _, id := range ids {
		for _, h := range l.resolveHandler(handler, from) {
			l.g.edge(id, h, "registers", at)
		}
	}
}

// ── interface dispatch ──

func (l *loader) dispatch() {
	type cand struct {
		tn     *types.TypeName
		t, ptr types.Type
		ms     *types.MethodSet
		pms    *types.MethodSet
	}
	var ifaces []*types.TypeName
	var cands []*cand
	byName := map[string][]int{}
	for _, tn := range l.namedTypes {
		if tn.IsAlias() {
			continue
		}
		named, ok := tn.Type().(*types.Named)
		if !ok || named.TypeParams().Len() > 0 {
			continue
		}
		if it, ok := named.Underlying().(*types.Interface); ok {
			if it.NumMethods() > 0 {
				ifaces = append(ifaces, tn)
			}
			continue
		}
		c := &cand{tn: tn, t: named, ptr: types.NewPointer(named)}
		c.ms = types.NewMethodSet(c.t)
		c.pms = types.NewMethodSet(c.ptr)
		if c.pms.Len() == 0 {
			continue
		}
		idx := len(cands)
		cands = append(cands, c)
		for i := 0; i < c.pms.Len(); i++ {
			byName[c.pms.At(i).Obj().Name()] = append(byName[c.pms.At(i).Obj().Name()], idx)
		}
	}
	for _, itn := range ifaces {
		it := itn.Type().Underlying().(*types.Interface)
		best := ""
		for i := 0; i < it.NumMethods(); i++ {
			n := it.Method(i).Name()
			if best == "" || len(byName[n]) < len(byName[best]) {
				best = n
			}
		}
		for _, ci := range byName[best] {
			c := cands[ci]
			var ms *types.MethodSet
			switch {
			case types.Implements(c.t, it):
				ms = c.ms
			case types.Implements(c.ptr, it):
				ms = c.pms
			default:
				continue
			}
			for i := 0; i < it.NumMethods(); i++ {
				m := it.Method(i)
				sel := ms.Lookup(m.Pkg(), m.Name())
				if sel == nil {
					continue
				}
				cf, ok := sel.Obj().(*types.Func)
				if !ok {
					continue
				}
				cid, iid := l.methodID(cf), l.methodID(m)
				if !strings.HasPrefix(cid, "go:") || !strings.HasPrefix(iid, "go:") {
					continue
				}
				at := l.loc(cf.Pos())
				l.g.edge(cid, iid, "implements", at)
				l.g.edge(iid, cid, "dispatch", at)
			}
		}
	}
}

// ── agent tools ──

func (l *loader) bridgeTools() {
	var toolIface *types.Interface
	for _, p := range l.pkgs {
		if p.PkgPath == l.modPath+"/internal/tools" {
			if tn, ok := p.Types.Scope().Lookup("Tool").(*types.TypeName); ok {
				toolIface, _ = tn.Type().Underlying().(*types.Interface)
			}
		}
	}
	if toolIface == nil {
		return
	}
	for _, tn := range l.namedTypes {
		named, ok := tn.Type().(*types.Named)
		if !ok || tn.IsAlias() || named.TypeParams().Len() > 0 {
			continue
		}
		if _, isIface := named.Underlying().(*types.Interface); isIface {
			continue
		}
		var ms *types.MethodSet
		switch {
		case types.Implements(named, toolIface):
			ms = types.NewMethodSet(named)
		case types.Implements(types.NewPointer(named), toolIface):
			ms = types.NewMethodSet(types.NewPointer(named))
		default:
			continue
		}
		nameSel := ms.Lookup(nil, "Name")
		execSel := ms.Lookup(nil, "Execute")
		if nameSel == nil || execSel == nil {
			continue
		}
		nameFn := nameSel.Obj().(*types.Func).Origin()
		fd := l.funcDecls[nameFn]
		if fd == nil || fd.Body == nil {
			continue
		}
		execID := l.methodID(execSel.Obj().(*types.Func))
		typeID := "go:" + tn.Pkg().Path() + "." + tn.Name()
		if f := l.toolNameField(fd); f != nil {
			l.dynamicToolNames(named, f, execID, typeID)
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			ret, ok := n.(*ast.ReturnStmt)
			if !ok || len(ret.Results) != 1 {
				return true
			}
			s, ok := l.constString(ret.Results[0])
			if !ok || s == "" {
				return true
			}
			if bl, ok := ret.Results[0].(*ast.BasicLit); ok {
				l.bridgeLits[bl] = true
			}
			at := l.loc(ret.Results[0].Pos())
			id := "tool:" + s
			node := l.g.ensure(id, "tool", s, at)
			node.addSet("types", typeID)
			l.g.edge(id, execID, "registers", at)
			return true
		})
	}
}

// ── config keys (toml tags from the root config struct) ──

func (l *loader) bridgeConfig() {
	var root *types.TypeName
	for _, p := range l.pkgs {
		if p.PkgPath == l.modPath+"/internal/config" {
			root, _ = p.Types.Scope().Lookup("Config").(*types.TypeName)
		}
	}
	if root == nil {
		return
	}
	l.walkCfg(root.Type(), "", "", map[*types.TypeName]bool{})
}

func deref(t types.Type) types.Type {
	t = types.Unalias(t)
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			return t
		}
		t = types.Unalias(p.Elem())
	}
}

func (l *loader) walkCfg(t types.Type, prefix, parentID string, seen map[*types.TypeName]bool) {
	t = deref(t)
	if named, ok := t.(*types.Named); ok {
		obj := named.Origin().Obj()
		if !l.isModuleObj(obj) || seen[obj] {
			return
		}
		seen[obj] = true
		defer delete(seen, obj)
	}
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return
	}
	qual := func(p *types.Package) string { return p.Name() }
	for i := 0; i < st.NumFields(); i++ {
		f := st.Field(i)
		raw := structTagRaw(st.Tag(i), "toml")
		name := structTag(st.Tag(i), "toml")
		if name == "-" {
			continue
		}
		untagged := false
		if name == "" {
			if f.Embedded() && raw == "" {
				l.walkCfg(f.Type(), prefix, parentID, seen)
				continue
			}
			if !f.Exported() {
				continue
			}
			name, untagged = f.Name(), true
		}
		key := name
		if prefix != "" {
			key = prefix + "." + name
		}
		id := "cfg:" + key
		at := l.loc(f.Pos())
		n := l.g.ensure(id, "cfg", key, at)
		n.prop("type", types.TypeString(f.Type(), qual))
		if untagged {
			n.prop("untagged", true)
		}
		if fid := l.objID(f); fid != "" {
			l.g.edge(id, fid, "reads_cfg", at)
		}
		if parentID != "" {
			l.g.edge(parentID, id, "contains", at)
		}
		ft := deref(f.Type())
		switch u := ft.Underlying().(type) {
		case *types.Struct:
			l.walkCfg(ft, key, id, seen)
		case *types.Slice:
			l.walkCfg(u.Elem(), key+"[]", id, seen)
		case *types.Array:
			l.walkCfg(u.Elem(), key+"[]", id, seen)
		case *types.Map:
			l.walkCfg(u.Elem(), key+".*", id, seen)
		}
	}
}

func structTagRaw(tag, key string) string {
	v, _ := reflect.StructTag(tag).Lookup(key)
	return v
}

func sortStrings(s []string) { sort.Strings(s) }

// ── string literals naming bridge nodes ──

func (l *loader) bridgeLiterals() {
	// HTTP paths are deliberately not matched against literals: paths such
	// as "/v1/messages" also name third-party APIs, so a match would be a guess.
	for _, r := range l.strLits {
		if strings.Contains(r.val, "event:") {
			l.sseLiteral(r)
		}
		if l.bridgeLits[r.lit] || r.val == "" || len(r.val) > 200 {
			continue
		}
		at := l.loc(r.lit.Pos())
		if strings.Contains(r.val, ".") && l.g.nodes["cfg:"+r.val] != nil {
			l.g.edge(r.from, "cfg:"+r.val, "uses", at)
		}
		if !strings.HasPrefix(r.val, "/") && strings.ContainsAny(r.val, "./") && l.g.nodes["rpc:"+r.val] != nil {
			l.g.edge(r.from, "rpc:"+r.val, "invokes", at)
		}
	}
}

// bridgeMethodCompares handles if-chains such as `if method == "x.y"` on
// a JSON-RPC method tag (sub-dispatchers that do not use a switch).
func (l *loader) bridgeMethodCompares() {
	for _, c := range l.methodCmps {
		var other ast.Expr
		switch {
		case l.isMethodTag(c.x.X):
			other = c.x.Y
		case l.isMethodTag(c.x.Y):
			other = c.x.X
		default:
			continue
		}
		s, ok := l.constString(other)
		if !ok || !strings.ContainsAny(s, "./") || strings.HasPrefix(s, "/") || strings.ContainsAny(s, " \t\n") {
			continue
		}
		if bl, ok := unparen(other).(*ast.BasicLit); ok {
			l.bridgeLits[bl] = true
		}
		at := l.loc(other.Pos())
		id := "rpc:" + s
		n := l.g.ensure(id, "rpc", s, at)
		n.addSet("pkgs", l.relPkg(pkgOfID(c.from)))
		l.g.edge(id, c.from, "registers", at)
	}
}
