package main

// Bridges added by the integration pass (build.mjs found them as missing
// feature seeds):
//
//   - srv.Register("alarm.set", handler): daemon RPC registration by a
//     module method named Register whose first argument is a constant
//     dotted method name and whose second argument is a function value.
//   - map[string]Handler{"cron.add": func(...){...}}: RPC method tables
//     built from map literals whose values are functions.
//   - Tools whose Name() returns a struct field (t.name): the names are
//     resolved from composite literals of that type, through constants,
//     range-over-literal loops (`for _, name := range []string{...}`) and
//     ranges over slices of struct literals (`for _, spec := range specs`
//     with `name: spec.name`).

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"strings"
)

type compLitRec struct {
	lit  *ast.CompositeLit
	from string
}

// rpcMethodName: dotted or slashed lower-case JSON-RPC method names.
var rpcMethodName = regexp.MustCompile(`^[a-z][a-z0-9_]*([./][a-z][a-z0-9_]*)+$`)

func isFuncType(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Signature)
	return ok
}

// bridgeRegisterCalls handles X.Register("ns.method", fn) on module types. A single-word
// name ("ping") is taken too when the same Register method also registers dotted names
// (it is that server's method table, not an unrelated registry).
func (l *loader) bridgeRegisterCalls() {
	type reg struct {
		c    callRec
		s    string
		fn   *types.Func
		args []ast.Expr
	}
	var regs []reg
	dotted := map[*types.Func]bool{}
	for _, c := range l.calls {
		fn := l.calleeFunc(c.call)
		if fn == nil || fn.Name() != "Register" || !l.isModuleObj(fn) {
			continue
		}
		args := c.call.Args
		if len(args) < 2 {
			continue
		}
		s, ok := l.constString(args[0])
		if !ok || !isFuncType(l.info.TypeOf(args[1])) {
			continue
		}
		if rpcMethodName.MatchString(s) {
			dotted[fn] = true
		} else if !rpcWord.MatchString(s) {
			continue
		}
		regs = append(regs, reg{c, s, fn, args})
	}
	for _, r := range regs {
		if !rpcMethodName.MatchString(r.s) && !dotted[r.fn] {
			continue
		}
		l.registerRoute(false, r.s, nil, r.args[1], r.c.from, r.args[0])
	}
}

var rpcWord = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// bridgeRPCClientCalls handles Go clients of an RPC server: client.Call("ping", nil) with a
// module method named Call whose first argument is a constant naming a registered rpc node.
func (l *loader) bridgeRPCClientCalls() {
	for _, c := range l.calls {
		fn := l.calleeFunc(c.call)
		if fn == nil || (fn.Name() != "Call" && fn.Name() != "CallContext") || !l.isModuleObj(fn) || len(c.call.Args) == 0 {
			continue
		}
		arg := c.call.Args[0]
		if fn.Name() == "CallContext" && len(c.call.Args) > 1 {
			arg = c.call.Args[1]
		}
		s, ok := l.constString(arg)
		if !ok || l.g.nodes["rpc:"+s] == nil {
			continue
		}
		if bl, ok := unparen(arg).(*ast.BasicLit); ok {
			l.bridgeLits[bl] = true
		}
		l.g.edge(c.from, "rpc:"+s, "invokes", l.loc(arg.Pos()))
	}
}

// bridgeEmitCalls handles events sent through an emit helper with a constant name:
// a.emit("diagnostic_suggestion", payload), bus.Emit(EventKindX, ...). The callee is a
// module function or method whose name starts with "emit" (any case) and whose first
// parameter is a string named like an event (event, kind, typ) or of an event enum type;
// the constant becomes event:<value>.
func (l *loader) bridgeEmitCalls() {
	for _, c := range l.calls {
		fn := l.calleeFunc(c.call)
		if fn == nil || !l.isModuleObj(fn) || len(c.call.Args) == 0 || !strings.HasPrefix(strings.ToLower(fn.Name()), "emit") {
			continue
		}
		sig, ok := fn.Type().(*types.Signature)
		if !ok || sig.Params().Len() == 0 {
			continue
		}
		if b, ok := sig.Params().At(0).Type().Underlying().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
			continue
		}
		if pn := strings.ToLower(sig.Params().At(0).Name()); !strings.Contains(pn, "event") && !strings.Contains(pn, "kind") && pn != "typ" && pn != "type" && !l.isEventEnumType(sig.Params().At(0).Type()) {
			continue
		}
		arg := c.call.Args[0]
		ev := l.eventIDFromExpr(arg)
		if ev == "" || !eventName.MatchString(strings.TrimPrefix(ev, "event:")) {
			continue
		}
		if bl, ok := unparen(arg).(*ast.BasicLit); ok {
			l.bridgeLits[bl] = true
		}
		l.ensureEvent(ev, arg.Pos())
		l.g.edge(c.from, ev, "emits", l.loc(arg.Pos()))
	}
}

var eventName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:\-]*$`)

// bridgeMethodTables handles map[string]<func type>{"ns.method": handler}.
func (l *loader) bridgeMethodTables() {
	for _, r := range l.compLits {
		t := l.info.TypeOf(r.lit)
		if t == nil {
			continue
		}
		m, ok := t.Underlying().(*types.Map)
		if !ok || !isFuncType(m.Elem()) {
			continue
		}
		if b, ok := m.Key().Underlying().(*types.Basic); !ok || b.Info()&types.IsString == 0 {
			continue
		}
		var keys []*ast.KeyValueExpr
		for _, elt := range r.lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if s, ok := l.constString(kv.Key); ok && rpcMethodName.MatchString(s) {
				keys = append(keys, kv)
			}
		}
		// a table needs at least two method-shaped keys, so that a single
		// dotted key in an unrelated callback map is not taken for RPC.
		if len(keys) < 2 {
			continue
		}
		for _, kv := range keys {
			s, _ := l.constString(kv.Key)
			// the handler often repeats its own name (cronIDHandler("cron.pause", ...));
			// that literal is part of the registration, not a call to the method.
			ast.Inspect(kv.Value, func(n ast.Node) bool {
				if bl, ok := n.(*ast.BasicLit); ok {
					if v, ok := l.constString(bl); ok && v == s {
						l.bridgeLits[bl] = true
					}
				}
				return true
			})
			l.registerRoute(false, s, nil, kv.Value, r.from, kv.Key)
		}
	}
}

type strPos struct {
	s   string
	pos token.Pos
}

// litElts returns the elements of the composite literal an expression
// denotes directly or through a variable's recorded assignments.
func (l *loader) litElts(e ast.Expr, depth int) []ast.Expr {
	if depth > 4 {
		return nil
	}
	switch x := unparen(e).(type) {
	case *ast.CompositeLit:
		return x.Elts
	case *ast.Ident:
		var out []ast.Expr
		for _, a := range l.assigns[l.info.Uses[x]] {
			out = append(out, l.litElts(a, depth+1)...)
		}
		return out
	}
	return nil
}

// fieldValue returns the expression given for field name in a struct literal.
func (l *loader) fieldValue(lit *ast.CompositeLit, name string) ast.Expr {
	t := l.info.TypeOf(lit)
	if t == nil {
		return nil
	}
	st, ok := deref(t).Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for i, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == name {
				return kv.Value
			}
			continue
		}
		if i < st.NumFields() && st.Field(i).Name() == name {
			return elt
		}
	}
	return nil
}

// resolveStrings returns the constant strings an expression can take.
func (l *loader) resolveStrings(e ast.Expr, depth int) []strPos {
	if e == nil || depth > 4 {
		return nil
	}
	if s, ok := l.constString(e); ok {
		return []strPos{{s, e.Pos()}}
	}
	var out []strPos
	switch x := unparen(e).(type) {
	case *ast.Ident:
		obj := l.info.Uses[x]
		for _, a := range l.assigns[obj] {
			out = append(out, l.resolveStrings(a, depth+1)...)
		}
		if rx, ok := l.rangeX[obj]; ok {
			for _, elt := range l.litElts(rx, 0) {
				out = append(out, l.resolveStrings(elt, depth+1)...)
			}
		}
	case *ast.SelectorExpr:
		id, ok := unparen(x.X).(*ast.Ident)
		if !ok {
			return nil
		}
		obj := l.info.Uses[id]
		var lits []*ast.CompositeLit
		if rx, ok := l.rangeX[obj]; ok {
			for _, elt := range l.litElts(rx, 0) {
				if cl, ok := unparen(elt).(*ast.CompositeLit); ok {
					lits = append(lits, cl)
				}
			}
		}
		for _, a := range l.assigns[obj] {
			if u, ok := unparen(a).(*ast.UnaryExpr); ok && u.Op == token.AND {
				a = u.X
			}
			if cl, ok := unparen(a).(*ast.CompositeLit); ok {
				lits = append(lits, cl)
			}
		}
		for _, cl := range lits {
			out = append(out, l.resolveStrings(l.fieldValue(cl, x.Sel.Name), depth+1)...)
		}
	}
	return out
}

// toolNameField returns the struct field a Name() method body returns
// (`return t.name`), or nil.
func (l *loader) toolNameField(fd *ast.FuncDecl) *types.Var {
	var field *types.Var
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := n.(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return true
		}
		sel, ok := unparen(ret.Results[0]).(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if v, ok := l.info.Uses[sel.Sel].(*types.Var); ok && v.IsField() {
			field = v
		}
		return field == nil
	})
	return field
}

// dynamicToolNames records tool:* nodes for a tool type whose Name()
// returns a field, from every composite literal of that type.
func (l *loader) dynamicToolNames(named *types.Named, field *types.Var, execID, typeID string) {
	for _, r := range l.compLits {
		t := l.info.TypeOf(r.lit)
		if t == nil {
			continue
		}
		ln, ok := deref(t).(*types.Named)
		if !ok || ln.Origin() != named.Origin() {
			continue
		}
		for _, sp := range l.resolveStrings(l.fieldValue(r.lit, field.Name()), 0) {
			if sp.s == "" || !toolNameRe.MatchString(sp.s) {
				continue
			}
			at := l.loc(sp.pos)
			id := "tool:" + sp.s
			node := l.g.ensure(id, "tool", sp.s, at)
			node.addSet("types", typeID)
			node.prop("dynamic_name", true)
			l.g.edge(id, execID, "registers", at)
		}
	}
}

var toolNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\-]*$`)
