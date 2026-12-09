package main

import "go/types"

// implementations is the implements logic shared by the graph's
// implements/dispatch edges (loader.dispatch) and the SCIP emitter's
// is_implementation relationships (scip.go).
//
// Interfaces are the non-alias, non-generic named types in ifaceTypes whose
// underlying type is an interface with at least one method. Candidates are the
// non-alias, non-generic, non-interface named types in candTypes with a
// non-empty pointer method set. For every candidate whose value (else pointer)
// method set satisfies an interface, fn is called once per interface method
// with the concrete method that implements it. Calls happen in interface order
// (as given), then candidate order (as given), then interface method order.
func implementations(ifaceTypes, candTypes []*types.TypeName, fn func(concrete, iface *types.TypeName, cm, im *types.Func)) {
	type cand struct {
		tn     *types.TypeName
		t, ptr types.Type
		ms     *types.MethodSet
		pms    *types.MethodSet
	}
	var ifaces []*types.TypeName
	for _, tn := range ifaceTypes {
		if tn.IsAlias() {
			continue
		}
		named, ok := tn.Type().(*types.Named)
		if !ok || named.TypeParams().Len() > 0 {
			continue
		}
		if it, ok := named.Underlying().(*types.Interface); ok && it.NumMethods() > 0 {
			ifaces = append(ifaces, tn)
		}
	}
	var cands []*cand
	byName := map[string][]int{}
	for _, tn := range candTypes {
		if tn.IsAlias() {
			continue
		}
		named, ok := tn.Type().(*types.Named)
		if !ok || named.TypeParams().Len() > 0 {
			continue
		}
		if _, ok := named.Underlying().(*types.Interface); ok {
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
				fn(c.tn, itn, cf, m)
			}
		}
	}
}
