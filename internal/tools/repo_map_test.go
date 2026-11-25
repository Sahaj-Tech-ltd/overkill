package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/toolsmcp"
)

type mcpCatalog struct{ reg *Registry }

func (c mcpCatalog) List() []string { return c.reg.List() }
func (c mcpCatalog) Get(name string) (toolsmcp.Tool, error) {
	t, err := c.reg.Get(name)
	if err != nil {
		return nil, err
	}
	return t, nil
}

func TestRepoMapToolInRegistryAndMCP(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"core/core.go": "package core\n\nfunc CentralThing() int { return 1 }\n",
		"a/a.go":       "package a\n\nfunc UseA() int { return core.CentralThing() }\n",
		"b/b.go":       "package b\n\nfunc UseB() int { return core.CentralThing() + core.CentralThing() }\n",
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := NewDefaultRegistry(FactoryDeps{CWD: root})
	tool, err := reg.Get("repo_map")
	if err != nil {
		t.Fatalf("repo_map not registered: %v", err)
	}
	tool.(*RepoMapTool).cacheDir = func() string { return t.TempDir() }

	raw, err := tool.Execute(context.Background(), json.RawMessage(`{"tokens":256,"focus":["a/a.go"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "core/core.go:\n") || !strings.Contains(text, "func CentralThing() int") {
		t.Fatalf("map:\n%s", text)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"tokens":-1}`)); err == nil {
		t.Fatal("negative budget accepted")
	}

	// The same tool is offered over the tools-mcp server.
	server := &toolsmcp.Server{Catalog: mcpCatalog{reg}}
	var found bool
	for _, def := range server.Definitions() {
		if def["name"] == "repo_map" {
			found = true
			schema, _ := json.Marshal(def["inputSchema"])
			if !strings.Contains(string(schema), `"focus"`) || !strings.Contains(string(schema), `"tokens"`) {
				t.Fatalf("schema %s", schema)
			}
		}
	}
	if !found {
		t.Fatal("repo_map missing from MCP tool list")
	}
	var out bytes.Buffer
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"repo_map","arguments":{"tokens":256}}}` + "\n"
	if err := server.Serve(context.Background(), strings.NewReader(call), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "CentralThing") || strings.Contains(out.String(), `"isError":true`) {
		t.Fatalf("MCP call result: %s", out.String())
	}
}
