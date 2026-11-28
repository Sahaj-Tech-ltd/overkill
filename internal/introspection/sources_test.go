package introspection

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// newTestRepo writes a tiny repository with a README, a Go package, a doc
// and a TODO marker, so generation has real content to read.
func newTestRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"README.md":            "# Widgetd\n\nWidgetd serves widgets over gRPC. Build with make build.\n",
		"go.mod":               "module example.com/widgetd\n\ngo 1.22\n",
		"internal/widget/w.go": "package widget\n\n// Serve starts the server.\nfunc Serve() error {\n\t// TODO: handle shutdown signals\n\treturn nil\n}\n",
		"docs/design.md":       "# Storage design\n\nWidgets live in PostgreSQL.\n",
		"node_modules/x/y.js":  "// TODO: must be ignored\n",
	}
	for rel, body := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

type capture struct {
	mu   sync.Mutex
	reqs []providers.Request
}

func (c *capture) handler(content string) func(providers.Request) (providers.Response, error) {
	return func(req providers.Request) (providers.Response, error) {
		c.mu.Lock()
		c.reqs = append(c.reqs, req)
		c.mu.Unlock()
		return providers.Response{Content: content}, nil
	}
}

func TestGenerateSendsRealRepositoryContent(t *testing.T) {
	root := newTestRepo(t)
	c := &capture{}
	intro := NewIntrospector(t.TempDir(), providers.NewMockProvider("test", nil, c.handler("# note")), "cheap")
	intro.SetRepo(root, GatherOptions{})
	for _, ft := range []FileType{FileCodebase, FileArchitecture, FileKnownIssues} {
		if _, err := intro.Generate(context.Background(), ft); err != nil {
			t.Fatalf("Generate(%s): %v", ft, err)
		}
	}
	if len(c.reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(c.reqs))
	}
	codebase := c.reqs[0].Messages[0].Content
	for _, want := range []string{"Widgetd serves widgets", "example.com/widgetd", "func Serve"} {
		if !strings.Contains(codebase, want) {
			t.Errorf("CODEBASE input lacks %q:\n%s", want, codebase)
		}
	}
	if !strings.Contains(c.reqs[1].Messages[0].Content, "docs/design.md — Storage design") {
		t.Errorf("ARCHITECTURE input lacks the docs outline:\n%s", c.reqs[1].Messages[0].Content)
	}
	issues := c.reqs[2].Messages[0].Content
	if !strings.Contains(issues, "internal/widget/w.go:5: // TODO: handle shutdown signals") {
		t.Errorf("KNOWN_ISSUES input lacks the TODO marker:\n%s", issues)
	}
	if strings.Contains(issues, "must be ignored") {
		t.Errorf("node_modules was not skipped:\n%s", issues)
	}
	if c.reqs[0].Messages[0].Content == string(FileCodebase) {
		t.Fatal("generation still sends only the file name")
	}
}

func TestGenerateBoundsInput(t *testing.T) {
	root := newTestRepo(t)
	big := strings.Repeat("lorem ipsum ", 20000)
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &capture{}
	intro := NewIntrospector(t.TempDir(), providers.NewMockProvider("test", nil, c.handler("ok")), "cheap")
	intro.SetRepo(root, GatherOptions{MaxInputChars: 4000})
	if _, err := intro.Generate(context.Background(), FileCodebase); err != nil {
		t.Fatal(err)
	}
	if n := len(c.reqs[0].Messages[0].Content); n > 4100 {
		t.Fatalf("input is %d bytes, want <= ~4000", n)
	}
}

func TestGenerateWithoutRepoRefuses(t *testing.T) {
	intro := NewIntrospector(t.TempDir(), providers.NewMockProvider("test", nil, mockHandler("x")), "cheap")
	if _, err := intro.Generate(context.Background(), FileCodebase); err == nil {
		t.Fatal("Generate without a repository root should fail instead of inventing content")
	}
}

func TestCodebaseWithoutProviderUsesScan(t *testing.T) {
	root := newTestRepo(t)
	intro := NewIntrospector(t.TempDir(), nil, "")
	intro.SetRepo(root, GatherOptions{})
	f, err := intro.Generate(context.Background(), FileCodebase)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.Content, "example.com/widgetd") {
		t.Fatalf("scan fallback lacks the module: %s", f.Content)
	}
}

func TestModelCardFromProviderModels(t *testing.T) {
	models := []providers.Model{
		{ID: "big", ContextWindow: 200000, MaxOutputTokens: 32000, CostIn: 3, CostOut: 15, SupportsTools: true, Reasoning: true},
		{ID: "small", ContextWindow: 128000, CostIn: 0.1, CostOut: 0.4},
	}
	intro := NewIntrospector(t.TempDir(), providers.NewMockProvider("test", models, mockHandler("unused")), "small")
	intro.SetModelInUse("big")
	intro.SetProviderName("anthropic")
	f, err := intro.Generate(context.Background(), FileModelCard)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"big (in use)", "200000", "32000", "3.00", "15.00", "anthropic", "small"} {
		if !strings.Contains(f.Content, want) {
			t.Errorf("model card lacks %q:\n%s", want, f.Content)
		}
	}
}

func TestWorkspaceDirIsStableAndDistinct(t *testing.T) {
	home := t.TempDir()
	a := WorkspaceDir(home, filepath.Join(home, "repo-a"))
	b := WorkspaceDir(home, filepath.Join(home, "repo-b"))
	if a == b {
		t.Fatal("different workspaces share a notes directory")
	}
	if a != WorkspaceDir(home, filepath.Join(home, "repo-a")) {
		t.Fatal("WorkspaceDir is not stable")
	}
	if !strings.HasPrefix(filepath.Base(a), "repo-a-") {
		t.Fatalf("unexpected dir name %q", a)
	}
	if WorkspaceDir(home, "") != filepath.Join(home, "introspection") {
		t.Fatal("empty workspace should use the base directory")
	}
}

func TestStatusReportsNotes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, string(FileCodebase)), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := Status(dir)
	if len(st) != 4 || !st[0].Exists || st[0].Topic != "codebase" || st[1].Exists {
		t.Fatalf("status = %+v", st)
	}
	if time.Since(st[0].UpdatedAt) > time.Minute {
		t.Fatalf("updated_at = %v", st[0].UpdatedAt)
	}
}
