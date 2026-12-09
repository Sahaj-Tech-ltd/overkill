package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/toolsmcp"
)

var codeIntelToolNames = []string{"code_search", "symbol_lookup", "find_references", "find_callers", "read_file_slice", "resolve_library_id", "query_docs", "feature_lookup"}

// codeIntelRepo makes a small git repository and points the shared code
// index at a temp folder. The shared engine is process-wide, so every test
// here uses the same cache directory.
func codeIntelRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	if os.Getenv("OVERKILL_CODEINTEL_DIR") == "" {
		t.Skip("OVERKILL_CODEINTEL_DIR is set by TestMain in codeintel_main_test.go")
	}
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "core.autocrlf", "false"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	files := map[string]string{
		"store/store.go": "package store\n\n// Open opens the store.\nfunc Open(path string) (*Store, error) { return &Store{}, nil }\n\ntype Store struct{}\n",
		"app/app.go":     "package app\n\nimport \"x/store\"\n\nfunc Run() {\n\ts, _ := store.Open(\"db\")\n\t_ = s\n}\n",
		"README.md":      "# Demo\n\n## Open a store\n\nCall Open with a path.\n\n```go\ns, err := store.Open(\"data.db\")\n```\n",
	}
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func callTool(t *testing.T, tool Tool, args string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	raw, err := tool.Execute(ctx, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s(%s): %v", tool.Name(), args, err)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s returned non-string JSON: %s", tool.Name(), raw)
	}
	return s
}

func TestCodeIntelToolsRegisteredWithWorkspace(t *testing.T) {
	reg := NewDefaultRegistry(FactoryDeps{CWD: t.TempDir()})
	names := strings.Join(reg.List(), " ")
	for _, n := range codeIntelToolNames {
		if !strings.Contains(" "+names+" ", " "+n+" ") {
			t.Errorf("%s not registered", n)
		}
	}
	if reg := NewDefaultRegistry(FactoryDeps{}); strings.Contains(strings.Join(reg.List(), " "), "code_search") {
		t.Error("code tools need a workspace")
	}
}

func TestCodeIntelTools(t *testing.T) {
	root := codeIntelRepo(t)
	byName := map[string]Tool{}
	for _, tool := range NewCodeIntelTools(root) {
		byName[tool.Name()] = tool
		if d, ok := tool.(interface{ Description() string }); !ok || d.Description() == "" {
			t.Errorf("%s has no description", tool.Name())
		}
		var schema map[string]any
		if s, ok := tool.(interface{ Schema() json.RawMessage }); !ok || json.Unmarshal(s.Schema(), &schema) != nil {
			t.Errorf("%s has no valid schema", tool.Name())
		}
	}
	out := callTool(t, byName["code_search"], `{"query":"Open"}`)
	if !strings.Contains(out, "store/store.go:4  [def func Open]") {
		t.Fatalf("code_search: %s", out)
	}
	out = callTool(t, byName["symbol_lookup"], `{"symbol":"Open"}`)
	if !strings.Contains(out, "store/store.go:4 func") || !strings.Contains(out, "search-based") {
		t.Fatalf("symbol_lookup: %s", out)
	}
	out = callTool(t, byName["find_references"], `{"symbol":"Open"}`)
	if !strings.Contains(out, "app/app.go:6") {
		t.Fatalf("find_references: %s", out)
	}
	out = callTool(t, byName["find_callers"], `{"symbol":"store/store.go:4:6"}`)
	if !strings.Contains(out, "app/app.go Run") {
		t.Fatalf("find_callers: %s", out)
	}
	out = callTool(t, byName["read_file_slice"], `{"symbol":"Open"}`)
	if !strings.Contains(out, "4| func Open(path string)") {
		t.Fatalf("read_file_slice: %s", out)
	}
	if _, err := byName["read_file_slice"].Execute(context.Background(), json.RawMessage(`{"path":"../../etc/passwd"}`)); err == nil {
		t.Fatal("read_file_slice must refuse paths outside the workspace")
	}
	out = callTool(t, byName["resolve_library_id"], fmt.Sprintf(`{"name":%q}`, filepath.Base(root)))
	if !strings.Contains(out, "/local/") {
		t.Fatalf("resolve_library_id: %s", out)
	}
	id := strings.Fields(out)[0]
	out = callTool(t, byName["query_docs"], fmt.Sprintf(`{"library_id":%q,"query":"open a store","tokens":1000}`, id))
	if !strings.Contains(out, "store.Open(\"data.db\")") || !strings.Contains(out, "TITLE:") {
		t.Fatalf("query_docs: %s", out)
	}
}

type testCatalog struct{ reg *Registry }

func (c testCatalog) List() []string { return c.reg.List() }
func (c testCatalog) Get(name string) (toolsmcp.Tool, error) {
	t, err := c.reg.Get(name)
	if err != nil {
		return nil, err
	}
	return t, nil
}

// The tools reach Claude Code and Codex through `overkill tools-mcp`, which
// serves the registry with toolsmcp; check they list and answer over MCP.
func TestCodeIntelToolsOverMCP(t *testing.T) {
	root := codeIntelRepo(t)
	reg := NewRegistry()
	for _, tool := range NewCodeIntelTools(root) {
		if err := reg.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	srv := &toolsmcp.Server{Name: "overkill-tools", Catalog: testCatalog{reg}}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	go func() { _ = srv.Serve(ctx, inR, outW); outW.Close() }()
	lines := bufio.NewScanner(outR)
	lines.Buffer(make([]byte, 1<<20), 16<<20)
	send := func(id int, method string, params any) map[string]any {
		msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := inW.Write(append(msg, '\n')); err != nil {
			t.Fatal(err)
		}
		for lines.Scan() {
			var resp map[string]any
			if json.Unmarshal(lines.Bytes(), &resp) == nil && resp["id"] == float64(id) {
				return resp
			}
		}
		t.Fatalf("no reply to %s", method)
		return nil
	}
	send(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test"}})
	list := send(2, "tools/list", map[string]any{})
	raw, _ := json.Marshal(list["result"])
	for _, n := range codeIntelToolNames {
		if !strings.Contains(string(raw), `"name":"`+n+`"`) {
			t.Errorf("tools/list is missing %s", n)
		}
	}
	call := send(3, "tools/call", map[string]any{"name": "code_search", "arguments": map[string]any{"query": "type:symbol Store"}})
	raw, _ = json.Marshal(call["result"])
	if !strings.Contains(string(raw), "store/store.go") || strings.Contains(string(raw), `"isError":true`) {
		t.Fatalf("tools/call code_search: %s", raw)
	}
	inW.Close()
}
