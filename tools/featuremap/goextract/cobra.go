package main

import (
	"go/ast"
	"go/types"
	"sort"
	"strings"
)

const cobraPkg = "github.com/spf13/cobra"

func isCobraCommand(t types.Type) bool {
	named, ok := deref(t).(*types.Named)
	if !ok {
		return false
	}
	o := named.Obj()
	return o.Pkg() != nil && o.Pkg().Path() == cobraPkg && o.Name() == "Command"
}

func isCobraField(v *types.Var) bool {
	if v.Pkg() == nil || v.Pkg().Path() != cobraPkg {
		return false
	}
	switch v.Name() {
	case "RunE", "Run", "Use", "Short":
		return true
	}
	return false
}

// cmdSite is one &cobra.Command{...} literal.
type cmdSite struct {
	lit      *ast.CompositeLit
	use      string   // first word of Use, "" when dynamic
	altUses  []string // further possible Use values (loop-built commands)
	useParam int      // Use comes from this parameter of the enclosing func, else -1
	short    string
	aliases  []string // cobra Aliases: other names the command answers to
	runE     ast.Expr
	from     string
	innerFn  ast.Node
	order    int
}

// cmdInst is a site with its Use resolved (a site built by a helper called
// with different names yields several instances).
type cmdInst struct {
	site *cmdSite
	use  string
}

func (c cmdInst) key() string { return itoa(c.site.order) + "|" + c.use }

type cobraCtx struct {
	l         *loader
	sites     map[*ast.CompositeLit]*cmdSite
	callSites map[*types.Func][]*ast.CallExpr
	visitObj  map[types.Object]bool
	visitFn   map[*types.Func]bool
}

func (l *loader) bridgeCobra() {
	if len(l.cobraLits) == 0 {
		return
	}
	cx := &cobraCtx{l: l, sites: map[*ast.CompositeLit]*cmdSite{}, callSites: map[*types.Func][]*ast.CallExpr{},
		visitObj: map[types.Object]bool{}, visitFn: map[*types.Func]bool{}}
	for i, r := range l.cobraLits {
		s := &cmdSite{lit: r.lit, useParam: -1, from: r.from, innerFn: r.innerFn, order: i}
		for _, elt := range r.lit.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			switch key.Name {
			case "Use":
				vals, param := cx.useValues(kv.Value, r.innerFn, 0)
				if param >= 0 {
					s.useParam = param
				} else if len(vals) > 0 {
					s.use = vals[0]
					s.altUses = vals[1:]
				}
			case "Short":
				if v, ok := l.constString(kv.Value); ok {
					s.short = v
				}
			case "Aliases":
				if cl, ok := unparen(kv.Value).(*ast.CompositeLit); ok {
					for _, e := range cl.Elts {
						if v, ok := l.constString(e); ok && v != "" && !strings.ContainsAny(v, " 	") {
							s.aliases = append(s.aliases, v)
						}
					}
				}
			case "RunE":
				s.runE = kv.Value
			case "Run":
				if s.runE == nil {
					s.runE = kv.Value
				}
			}
		}
		cx.sites[r.lit] = s
	}
	for _, c := range l.calls {
		if f := l.calleeFunc(c.call); f != nil && l.isModuleObj(f) {
			cx.callSites[f] = append(cx.callSites[f], c.call)
		}
	}

	insts := map[string]cmdInst{}
	children := map[string]map[string]bool{}
	hasParent := map[string]bool{}
	addEdge := func(p, ch cmdInst) {
		insts[p.key()], insts[ch.key()] = p, ch
		if children[p.key()] == nil {
			children[p.key()] = map[string]bool{}
		}
		children[p.key()][ch.key()] = true
		hasParent[ch.key()] = true
	}
	for _, c := range l.calls {
		f := l.calleeFunc(c.call)
		if f == nil || f.Name() != "AddCommand" || f.Pkg() == nil || f.Pkg().Path() != cobraPkg {
			continue
		}
		sel, ok := unparen(c.call.Fun).(*ast.SelectorExpr)
		if !ok {
			continue
		}
		parents := cx.resolve(sel.X, 0)
		var kids []cmdInst
		for _, a := range c.call.Args {
			kids = append(kids, cx.resolve(a, 0)...)
		}
		for _, p := range parents {
			for _, k := range kids {
				addEdge(p, k)
			}
		}
	}
	// field assignments: cmd.RunE = ..., cmd.Use = ...
	runOverride := map[*cmdSite]ast.Expr{}
	for _, fa := range l.fieldAssign {
		for _, in := range cx.resolve(fa.sel.X, 0) {
			switch fa.sel.Sel.Name {
			case "RunE", "Run":
				if _, ok := runOverride[in.site]; !ok && in.site.runE == nil {
					runOverride[in.site] = fa.rhs
				}
			}
		}
	}
	for _, s := range cx.sites {
		if s.useParam >= 0 {
			continue
		}
		for _, in := range s.instances() {
			if _, ok := insts[in.key()]; !ok {
				insts[in.key()] = in
			}
		}
	}
	keys := make([]string, 0, len(insts))
	for k := range insts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := insts[keys[i]], insts[keys[j]]
		if a.site.order != b.site.order {
			return a.site.order < b.site.order
		}
		return a.use < b.use
	})
	var visit func(k, path, parentID string, depth int, orphan bool)
	visit = func(k, path, parentID string, depth int, orphan bool) {
		if depth > 12 {
			return
		}
		in := insts[k]
		name := in.use
		if name == "" {
			name = "?"
		}
		if path == "" {
			path = name
		} else {
			path += " " + name
		}
		id := "cli:" + path
		at := l.loc(in.site.lit.Pos())
		n := l.g.ensure(id, "cli", path, at)
		if in.site.short != "" {
			n.prop("short", in.site.short)
		}
		if orphan {
			n.prop("orphan", true)
		}
		if parentID != "" {
			l.g.edge(parentID, id, "contains", at)
		}
		run := in.site.runE
		if run == nil {
			run = runOverride[in.site]
		}
		// an alias (Aliases: []string{"remove", "delete"}) is the same command under another name
		ids := []string{id}
		for _, a := range in.site.aliases {
			if a == name {
				continue
			}
			apath := strings.TrimSuffix(path, name) + a
			aid := "cli:" + apath
			if aid == id {
				continue
			}
			an := l.g.ensure(aid, "cli", apath, at)
			an.prop("alias_of", id)
			if parentID != "" {
				l.g.edge(parentID, aid, "contains", at)
			}
			ids = append(ids, aid)
		}
		for _, cid := range ids {
			if run != nil {
				for _, h := range l.resolveHandler(run, in.site.from) {
					l.g.edge(cid, h, "registers", l.loc(run.Pos()))
				}
			} else {
				l.g.edge(cid, in.site.from, "registers", at)
			}
		}
		kids := sortedKeys(children[k])
		sort.SliceStable(kids, func(i, j int) bool { return insts[kids[i]].site.order < insts[kids[j]].site.order })
		for _, ck := range kids {
			visit(ck, path, id, depth+1, orphan)
		}
	}
	for _, k := range keys {
		if hasParent[k] {
			continue
		}
		in := insts[k]
		visit(k, "", "", 0, in.use != "overkill")
	}
}

func firstWord(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// resolve finds the command literals an expression can evaluate to.
func (cx *cobraCtx) resolve(e ast.Expr, depth int) []cmdInst {
	if depth > 14 || e == nil {
		return nil
	}
	l := cx.l
	switch x := unparen(e).(type) {
	case *ast.UnaryExpr:
		return cx.resolve(x.X, depth+1)
	case *ast.StarExpr:
		return cx.resolve(x.X, depth+1)
	case *ast.CompositeLit:
		if s := cx.sites[x]; s != nil {
			return s.instances()
		}
		var out []cmdInst
		for _, elt := range x.Elts {
			out = append(out, cx.resolve(elt, depth+1)...)
		}
		return out
	case *ast.Ident, *ast.SelectorExpr:
		id := identOf(x)
		v, ok := l.info.Uses[id].(*types.Var)
		if !ok || v.IsField() || cx.visitObj[v] {
			return nil
		}
		cx.visitObj[v] = true
		defer delete(cx.visitObj, v)
		var out []cmdInst
		for _, rhs := range l.assigns[v] {
			out = append(out, cx.resolve(rhs, depth+1)...)
		}
		if pr, ok := l.paramOf[v]; ok {
			for _, call := range cx.callSites[pr.fn] {
				if pr.idx < len(call.Args) {
					out = append(out, cx.resolve(call.Args[pr.idx], depth+1)...)
				}
			}
		}
		return out
	case *ast.CallExpr:
		if b, ok := l.calleeObj(x).(*types.Builtin); ok && b.Name() == "append" {
			var out []cmdInst
			for _, a := range x.Args {
				out = append(out, cx.resolve(a, depth+1)...)
			}
			return out
		}
		f := l.calleeFunc(x)
		if f == nil || !l.isModuleObj(f) || cx.visitFn[f] {
			return nil
		}
		fd := l.funcDecls[f]
		if fd == nil || fd.Body == nil {
			return nil
		}
		cx.visitFn[f] = true
		defer delete(cx.visitFn, f)
		var out []cmdInst
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			ret, ok := n.(*ast.ReturnStmt)
			if !ok {
				return true
			}
			for _, r := range ret.Results {
				t := l.info.TypeOf(r)
				if t == nil {
					continue
				}
				if !isCobraCommand(t) {
					if sl, ok := t.Underlying().(*types.Slice); !ok || !isCobraCommand(sl.Elem()) {
						continue
					}
				}
				for _, in := range cx.resolve(r, depth+1) {
					if in.site.useParam >= 0 && in.site.innerFn == ast.Node(fd) && in.site.useParam < len(x.Args) {
						if s, ok := l.constString(x.Args[in.site.useParam]); ok {
							in.use = firstWord(s)
						}
					}
					out = append(out, in)
				}
			}
			return true
		})
		return out
	}
	return nil
}

func (s *cmdSite) instances() []cmdInst {
	out := []cmdInst{{s, s.use}}
	for _, u := range s.altUses {
		out = append(out, cmdInst{s, u})
	}
	return out
}

// useValues evaluates a Use expression to its possible first words. It
// follows constants, string concatenation, local variables (including
// range variables over literal slices); a parameter of the enclosing
// function is returned as its index for call-site binding.
func (cx *cobraCtx) useValues(e ast.Expr, innerFn ast.Node, depth int) ([]string, int) {
	l := cx.l
	if depth > 8 || e == nil {
		return nil, -1
	}
	if v, ok := l.constString(e); ok {
		return []string{firstWord(v)}, -1
	}
	switch x := unparen(e).(type) {
	case *ast.BinaryExpr:
		left, p := cx.useValues(x.X, innerFn, depth+1)
		if p >= 0 {
			return nil, p
		}
		return left, -1
	case *ast.Ident:
		v, ok := l.info.Uses[x].(*types.Var)
		if !ok || cx.visitObj[v] {
			return nil, -1
		}
		if pr, ok := l.paramOf[v]; ok {
			if fd, ok := innerFn.(*ast.FuncDecl); ok && l.info.Defs[fd.Name] == pr.fn {
				return nil, pr.idx
			}
		}
		cx.visitObj[v] = true
		defer delete(cx.visitObj, v)
		seen := map[string]bool{}
		for _, rhs := range l.assigns[v] {
			vals, _ := cx.useValues(rhs, innerFn, depth+1)
			for _, s := range vals {
				seen[s] = true
			}
		}
		return sortedKeys(seen), -1
	}
	return nil, -1
}
