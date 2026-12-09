package main

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"strings"
)

// Event detection rules (all from types, no guessing by value):
//   - an "event struct" is a module struct type whose name contains "event"
//     (any case); its event-type fields are fields named Type, Kind,
//     EventType or Point, or whose json tag is "type"/"event".
//   - an "event enum" is a named basic type used by such a field, or a named
//     basic type whose name contains "event" and "type"/"kind".
//   - event ids: string constants -> event:<value>; non-string enum
//     constants -> event:<pkg>.<ConstName>.
func (l *loader) detectEvents() {
	for _, tn := range l.namedTypes {
		named, ok := tn.Type().(*types.Named)
		if !ok {
			continue
		}
		lname := strings.ToLower(tn.Name())
		if st, ok := named.Underlying().(*types.Struct); ok && strings.Contains(lname, "event") {
			for i := 0; i < st.NumFields(); i++ {
				f := st.Field(i)
				jt := structTag(st.Tag(i), "json")
				switch {
				case f.Name() == "Type" || f.Name() == "Kind" || f.Name() == "EventType" || f.Name() == "Point",
					jt == "type" || jt == "event":
					l.eventFields[f] = true
					if fn, ok := types.Unalias(f.Type()).(*types.Named); ok {
						if _, basic := fn.Underlying().(*types.Basic); basic && fn.Obj().Pkg() != nil && l.isModule(fn.Obj().Pkg().Path()) {
							l.eventEnums[fn.Obj()] = true
						}
					}
				}
			}
		}
		if _, basic := named.Underlying().(*types.Basic); basic && strings.Contains(lname, "event") &&
			(strings.Contains(lname, "type") || strings.Contains(lname, "kind")) {
			l.eventEnums[tn] = true
		}
	}
	// Declare an event node for every constant of an event enum type.
	for _, p := range l.pkgs {
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			c, ok := scope.Lookup(name).(*types.Const)
			if !ok {
				continue
			}
			if id := l.eventConstID(c); id != "" {
				n := l.ensureEvent(id, c.Pos())
				n.prop("const", "go:"+p.PkgPath+"."+c.Name())
				if named, ok := types.Unalias(c.Type()).(*types.Named); ok {
					n.prop("enum", "go:"+named.Obj().Pkg().Path()+"."+named.Obj().Name())
				}
				l.g.edge(id, "go:"+p.PkgPath+"."+c.Name(), "registers", l.loc(c.Pos()))
			}
		}
	}
}

func (l *loader) isEventEnumType(t types.Type) bool {
	if named, ok := types.Unalias(t).(*types.Named); ok {
		return l.eventEnums[named.Obj()]
	}
	return false
}

func (l *loader) eventConstID(c *types.Const) string {
	if !l.isEventEnumType(c.Type()) || c.Val() == nil {
		return ""
	}
	if c.Val().Kind() == constant.String {
		v := constant.StringVal(c.Val())
		if v == "" {
			return ""
		}
		return "event:" + v
	}
	return "event:" + c.Pkg().Name() + "." + c.Name()
}

func (l *loader) ensureEvent(id string, pos token.Pos) *node {
	return l.g.ensure(id, "event", strings.TrimPrefix(id, "event:"), l.loc(pos))
}

func identOf(e ast.Expr) *ast.Ident {
	switch x := e.(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	case *ast.ParenExpr:
		return identOf(x.X)
	}
	return nil
}

// eventIDFromExpr resolves an expression assigned to / compared with an
// event-type field to an event id, or "".
func (l *loader) eventIDFromExpr(e ast.Expr) string {
	if id := identOf(e); id != nil {
		if c, ok := l.info.Uses[id].(*types.Const); ok {
			if ev := l.eventConstID(c); ev != "" {
				return ev
			}
		}
	}
	tv, ok := l.info.Types[e]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return ""
	}
	v := constant.StringVal(tv.Value)
	if v == "" || len(v) > 80 {
		return ""
	}
	return "event:" + v
}

// isEventTag reports whether e reads an event-type field or has an event enum type.
func (l *loader) isEventTag(e ast.Expr) bool {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		if v, ok := l.info.Uses[sel.Sel].(*types.Var); ok && v.IsField() && l.eventFields[v.Origin()] {
			return true
		}
	}
	if tv, ok := l.info.Types[e]; ok && tv.Type != nil && tv.Value == nil {
		return l.isEventEnumType(tv.Type)
	}
	return false
}

func (l *loader) compositeLit(x *ast.CompositeLit, from string, innerFn ast.Node) {
	t := l.info.TypeOf(x)
	if t == nil {
		return
	}
	if isCobraCommand(t) {
		l.cobraLits = append(l.cobraLits, cobraLitRec{x, from, innerFn})
	}
	if _, ok := t.Underlying().(*types.Struct); !ok {
		return
	}
	for _, elt := range x.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		v, ok := l.info.Uses[key].(*types.Var)
		if !ok || !v.IsField() || !l.eventFields[v.Origin()] {
			continue
		}
		if ev := l.eventIDFromExpr(kv.Value); ev != "" {
			l.ensureEvent(ev, kv.Value.Pos())
			l.g.edge(from, ev, "emits", l.loc(kv.Value.Pos()))
			if bl, ok := kv.Value.(*ast.BasicLit); ok {
				l.bridgeLits[bl] = true
			}
		}
	}
}

func (l *loader) eventCompare(x *ast.BinaryExpr, from string) {
	var other ast.Expr
	switch {
	case l.isEventTag(x.X):
		other = x.Y
	case l.isEventTag(x.Y):
		other = x.X
	default:
		return
	}
	if ev := l.eventIDFromExpr(other); ev != "" {
		l.ensureEvent(ev, other.Pos())
		l.g.edge(from, ev, "listens", l.loc(other.Pos()))
	}
}

var sseFrame = regexp.MustCompile(`(?:^|\n)event: ?([A-Za-z0-9_.:\-]+)`)

// sseLiteral handles literal SSE frames such as "event: done\ndata: ...".
func (l *loader) sseLiteral(r litRec) {
	for _, m := range sseFrame.FindAllStringSubmatch(r.val, -1) {
		ev := "event:" + m[1]
		l.ensureEvent(ev, r.lit.Pos())
		l.g.edge(r.from, ev, "emits", l.loc(r.lit.Pos()))
	}
}
