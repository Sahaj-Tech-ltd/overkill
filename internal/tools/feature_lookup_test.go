package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestFeatureLookupTool answers from a tiny feature map (the fixture in
// internal/featuremap/testdata) laid over the code index test repository.
func TestFeatureLookupTool(t *testing.T) {
	root := codeIntelRepo(t)
	tool := &featureLookupTool{&codeIntelBase{root: root}}
	if out := callTool(t, tool, `{"query":"Open"}`); !strings.Contains(out, "No feature map in this workspace") {
		t.Fatalf("without a map: %s", out)
	}

	dst := filepath.Join(root, "docs", "featuremap")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"chains.json", "members.json", "coverage.json"} {
		data, err := os.ReadFile(filepath.Join("..", "featuremap", "testdata", "docs", "featuremap", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// file:line: the code index names the definition on that line (func Open).
	out := callTool(t, tool, `{"query":"store/store.go:4"}`)
	for _, want := range []string{"go:~/store.Open: owned by 2 feature(s)", "store-audit - Store audit", "entry search stopped: no frontend caller", "go:~/store.Open  store/store.go:4  -uses->"} {
		if !strings.Contains(out, want) {
			t.Errorf("file:line output lacks %q:\n%s", want, out)
		}
	}
	if out := callTool(t, tool, `{"query":"store-open"}`); !strings.Contains(out, "ui: ui:desktop#open-btn") {
		t.Fatalf("feature id: %s", out)
	}
	if _, err := tool.Execute(t.Context(), []byte(`{"query":"  "}`)); err == nil {
		t.Fatal("empty query should fail")
	}
}
