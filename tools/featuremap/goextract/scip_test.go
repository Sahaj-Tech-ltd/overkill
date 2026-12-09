package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tiny reader for what the emitter writes (scip.proto field numbers).
type tOcc struct {
	rng   []int32
	sym   string
	roles int32
	enc   []int32
}

type tSym struct {
	docs []string
	rels []string
	kind int32
}

type tDoc struct {
	occs []tOcc
	syms map[string]tSym
}

func fields(t *testing.T, b []byte, fn func(num int, v []byte, n uint64)) {
	t.Helper()
	for len(b) > 0 {
		tag, k := binary.Uvarint(b)
		if k <= 0 {
			t.Fatal("bad tag")
		}
		b = b[k:]
		num, typ := int(tag>>3), tag&7
		switch typ {
		case 0:
			v, k := binary.Uvarint(b)
			b = b[k:]
			fn(num, nil, v)
		case 2:
			l, k := binary.Uvarint(b)
			b = b[k:]
			fn(num, b[:l], 0)
			b = b[l:]
		default:
			t.Fatalf("unexpected wire type %d", typ)
		}
	}
}

func packedVals(b []byte) []int32 {
	var out []int32
	for len(b) > 0 {
		v, k := binary.Uvarint(b)
		out = append(out, int32(v))
		b = b[k:]
	}
	return out
}

func readIndex(t *testing.T, data []byte) (root string, docs map[string]*tDoc) {
	docs = map[string]*tDoc{}
	fields(t, data, func(num int, v []byte, _ uint64) {
		switch num {
		case 1:
			fields(t, v, func(n int, mv []byte, _ uint64) {
				if n == 3 {
					root = string(mv)
				}
			})
		case 2:
			d := &tDoc{syms: map[string]tSym{}}
			rel := ""
			fields(t, v, func(n int, dv []byte, _ uint64) {
				switch n {
				case 1:
					rel = string(dv)
				case 2:
					var o tOcc
					fields(t, dv, func(on int, ov []byte, x uint64) {
						switch on {
						case 1:
							o.rng = packedVals(ov)
						case 2:
							o.sym = string(ov)
						case 3:
							o.roles = int32(x)
						case 7:
							o.enc = packedVals(ov)
						}
					})
					d.occs = append(d.occs, o)
				case 3:
					var s tSym
					name := ""
					fields(t, dv, func(sn int, sv []byte, x uint64) {
						switch sn {
						case 1:
							name = string(sv)
						case 3:
							s.docs = append(s.docs, string(sv))
						case 4:
							fields(t, sv, func(rn int, rv []byte, _ uint64) {
								if rn == 1 {
									s.rels = append(s.rels, string(rv))
								}
							})
						case 5:
							s.kind = int32(x)
						}
					})
					d.syms[name] = s
				}
			})
			docs[rel] = d
		}
	})
	return root, docs
}

func (d *tDoc) find(sym string, line int32, roles int32) *tOcc {
	for i := range d.occs {
		o := &d.occs[i]
		if o.sym == sym && o.rng[0] == line && o.roles == roles {
			return o
		}
	}
	return nil
}

func TestSCIPEmitter(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"a/a.go": `// Package a greets.
package a

// Greeter greets.
type Greeter interface {
	Greet(name string) string
}

// English is a Greeter.
type English struct{ Prefix string }

// Greet says hello.
func (e *English) Greet(name string) string {
	msg := e.Prefix + name
	return msg
}

func Use(g Greeter) string { return g.Greet("x") }
`,
		"a/a_test.go": `package a

import "testing"

func TestGreet(t *testing.T) {
	e := &English{Prefix: "hi "}
	if e.Greet("bob") == "" {
		t.Fatal("empty")
	}
}
`,
	}
	for rel, src := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	em := newSCIPEmitter(root, "example.com/m", "go1.26")
	em.addLoad(loadPkgs(root, "linux", true))
	out := filepath.Join(t.TempDir(), "x.scip")
	if _, _, _, err := em.write(out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	projectRoot, docs := readIndex(t, data)
	if !strings.HasPrefix(projectRoot, "file:///") {
		t.Fatalf("project root %q", projectRoot)
	}
	a, test := docs["a/a.go"], docs["a/a_test.go"]
	if a == nil || test == nil {
		t.Fatalf("documents: %v", docs)
	}
	const pkg = "scip-go gomod example.com/m . `example.com/m/a`/"
	greet, iface := pkg+"English#Greet().", pkg+"Greeter#Greet."

	// Definitions carry the Definition role and an enclosing range.
	def := a.find(greet, 12, scipRoleDefinition)
	if def == nil || fmt.Sprint(def.rng) != "[12 18 23]" || len(def.enc) != 4 || def.enc[0] != 12 || def.enc[2] != 15 {
		t.Fatalf("English#Greet definition: %+v", def)
	}
	if a.find(iface, 5, scipRoleDefinition) == nil || a.find(pkg+"English#Prefix.", 9, scipRoleDefinition) == nil {
		t.Fatalf("interface method / field definitions missing: %+v", a.occs)
	}
	if a.find(pkg, 1, scipRoleDefinition) == nil {
		t.Fatal("package clause of the doc file should define the package")
	}
	// A call through the interface references the interface method.
	if a.find(iface, 17, 0) == nil {
		t.Fatal("g.Greet should reference Greeter#Greet.")
	}
	// Locals are per-document "local N", defined then referenced.
	if a.find("local 3", 13, scipRoleDefinition) == nil || a.find("local 3", 14, 0) == nil {
		t.Fatalf("local msg: %+v", a.occs)
	}
	// Test files: references carry the Test role; composite keys reference fields.
	if test.find(greet, 6, scipRoleTest) == nil || test.find(pkg+"English#Prefix.", 5, scipRoleTest) == nil {
		t.Fatalf("test references: %+v", test.occs)
	}
	if test.find("scip-go gomod github.com/golang/go/src go1.26 testing/", 2, scipRoleImport|scipRoleTest) == nil {
		t.Fatalf("import path occurrence: %+v", test.occs)
	}
	// Symbol information: docs, kinds and implementation relationships.
	gs := a.syms[greet]
	if len(gs.docs) != 2 || !strings.Contains(gs.docs[1], "Greet says hello.") || gs.kind != kindMethod || fmt.Sprint(gs.rels) != "["+iface+"]" {
		t.Fatalf("English#Greet info: %+v", gs)
	}
	if fmt.Sprint(a.syms[pkg+"English#"].rels) != "["+pkg+"Greeter#]" || a.syms[iface].kind != kindMethodSpecification {
		t.Fatalf("type relationship / interface kind: %+v %+v", a.syms[pkg+"English#"], a.syms[iface])
	}
}

func TestEscapeDescriptor(t *testing.T) {
	for in, want := range map[string]string{"io": "io", "net/http": "`net/http`", "a`b": "`a``b`", "Ünï": "`Ünï`", "x-y_z$": "x-y_z$"} {
		if got := escapeDescriptor(in); got != want {
			t.Errorf("escapeDescriptor(%q) = %q, want %q", in, got, want)
		}
	}
}
