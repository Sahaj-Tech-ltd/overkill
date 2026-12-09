package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
)

func TestVerifierTestQualityFlagsWeakGoTests(t *testing.T) {
	workspace := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("add.go", "package m\n\nfunc Add(a, b int) int { return a + b }\n")
	write("add_test.go", "package m\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n")
	write("sub_test.go", "package m\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tfor _, c := range []struct{ in, want int }{{0, 0}} {\n\t\tt.Run(\"zero\", func(t *testing.T) { _ = c })\n\t}\n\tif err := error(nil); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n")

	v, err := newVerifierAdapter(context.Background(), workspace, withTestQuality(walls.NewTestQualityWall(walls.TestQualityConfig{Enabled: true})))
	if err != nil {
		t.Fatal(err)
	}
	a := v.(*verifierAdapter)
	root, err := os.OpenRoot(a.cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got := a.testQualityResults(context.Background(), root, []string{
		filepath.Join(a.cwd, "add_test.go"),
		filepath.Join(a.cwd, "sub_test.go"),
		filepath.Join(a.cwd, "add.go"),
	})
	if len(got) != 1 {
		t.Fatalf("got %d results, want 1 (only add_test.go is weak): %+v", len(got), got)
	}
	if got[0].Path != "add_test.go" || got[0].Verifier != "test-quality" || !strings.Contains(got[0].Detail, "edge case") {
		t.Fatalf("unexpected result %+v", got[0])
	}
}

func TestVerifierTestQualityOffWithoutWall(t *testing.T) {
	workspace := t.TempDir()
	v, err := newVerifierAdapter(context.Background(), workspace)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.(*verifierAdapter).testQualityResults(context.Background(), nil, []string{filepath.Join(workspace, "x_test.go")}); got != nil {
		t.Fatalf("want nil, got %+v", got)
	}
}
