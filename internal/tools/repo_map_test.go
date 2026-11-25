package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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

	execText := func(in string) string {
		t.Helper()
		raw, err := tool.Execute(context.Background(), json.RawMessage(in))
		if err != nil {
			t.Fatal(err)
		}
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := execText(`{"tokens":256}`); !strings.HasPrefix(text, "core/core.go:\n") || !strings.Contains(text, "func CentralThing() int") {
		t.Fatalf("map:\n%s", text)
	}
	// Focus personalises the ranking: the focus file, then what it uses.
	text := execText(`{"tokens":256,"focus":["a/a.go"]}`)
	if !strings.HasPrefix(text, "a/a.go:\n") || strings.Index(text, "core/core.go:") > strings.Index(text, "b/b.go:") {
		t.Fatalf("focused map:\n%s", text)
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
	// Keep stdin open until the reply arrives: the server cancels in-flight
	// calls when its input closes.
	out := &lockedBuffer{}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- server.Serve(context.Background(), pr, out) }()
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"repo_map","arguments":{"tokens":256}}}` + "\n"
	if _, err := io.WriteString(pw, call); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for !strings.Contains(out.String(), "\n") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "CentralThing") || strings.Contains(out.String(), `"isError":true`) {
		t.Fatalf("MCP call result: %s", out.String())
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
