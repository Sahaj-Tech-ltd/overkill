package featuremap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixture copies testdata/docs/featuremap into a temp workspace with a
// go.mod for module "x".
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dst := filepath.Join(root, filepath.FromSlash(Dir))
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"chains.json", "members.json", "coverage.json"} {
		data, err := os.ReadFile(filepath.Join("testdata", "docs", "featuremap", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestLookup(t *testing.T) {
	m, err := Load(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if m.ModPath != "x" || len(m.Features) != 2 {
		t.Fatalf("map: mod=%q features=%d", m.ModPath, len(m.Features))
	}

	// A name owned by two features: the more specific (fewer owned nodes) first,
	// the ?? one with where its search stopped, the mapped one with its chain.
	res := m.Lookup("Open", nil)
	if res.As != "name" || len(res.Nodes) != 1 || res.Nodes[0].ID != "go:x/store.Open" || len(res.Features) != 2 || res.Features[0].ID != "store-audit" {
		t.Fatalf("Open: %+v", res)
	}
	out := m.Format(res)
	for _, want := range []string{
		"go:~/store.Open: owned by 2 feature(s)",
		"store-audit - Store audit [data, extra tier] ui_status=??",
		"ui: ?? (no chain reaches a UI element)",
		"entry search stopped: no frontend caller at cli:x audit (cmd/audit.go:7)",
		"store-open - Open a store [data, core tier] ui_status=confirmed",
		"go:~/store.Open  store/store.go:4  -uses->",
		"ui:desktop#open-btn  desktop/src/index.html:3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Open output lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "store-audit -") > strings.Index(out, "store-open -") {
		t.Errorf("features out of order:\n%s", out)
	}

	// Type.Method style and JS names match on a dotted suffix.
	if res := m.Lookup("Panel.run", nil); len(res.Nodes) != 1 || res.Nodes[0].ID != "js:desktop/src/a.js#Panel.run" {
		t.Fatalf("Panel.run: %+v", res)
	}
	if res := m.Lookup("store.Open", nil); len(res.Nodes) != 1 {
		t.Fatalf("pkg-qualified: %+v", res)
	}
	// A feature id prints that feature.
	if res := m.Lookup("store-open", nil); res.As != "feature" || len(res.Features) != 1 || len(res.Features[0].BestChain) != 4 {
		t.Fatalf("feature id: %+v", res)
	}
	// Node ids, with the module shorthand; coverage marks orphans and shared nodes.
	if out := m.Format(m.Lookup("go:~/store.Orphan", nil)); !strings.Contains(out, "orphan (?? in coverage.json)") {
		t.Fatalf("orphan: %s", out)
	}
	if out := m.Format(m.Lookup("go:x/store.Store", nil)); !strings.Contains(out, "shared runtime (shared:3 features reach it)") || !strings.Contains(out, "store-open") {
		t.Fatalf("shared: %s", out)
	}
	if res := m.Lookup("rpc:app.run", nil); res.As != "node" || len(res.Features) != 1 {
		t.Fatalf("rpc node: %+v", res)
	}
	// file:line goes through the resolver, innermost definition first.
	res = m.Lookup("app/app.go:6", func(rel string, line int) []string {
		if rel != "app/app.go" || line != 6 {
			t.Fatalf("resolver got %s:%d", rel, line)
		}
		return []string{"Run.func1", "Run"}
	})
	if res.As != "position" || len(res.Nodes) != 1 || res.Nodes[0].ID != "go:x/app.Run" {
		t.Fatalf("position: %+v", res)
	}
	if res := m.Lookup("Nope", nil); len(res.Nodes) != 0 || res.Note == "" {
		t.Fatalf("unknown name: %+v", res)
	}
}

func TestLoadWithoutMap(t *testing.T) {
	if _, err := Load(t.TempDir()); err != ErrNoMap {
		t.Fatalf("want ErrNoMap, got %v", err)
	}
}
