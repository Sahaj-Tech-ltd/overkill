package toolsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type fakeTool struct {
	name   string
	schema string
	fail   bool
}

func (f fakeTool) Name() string        { return f.name }
func (f fakeTool) Description() string { return "does " + f.name }
func (f fakeTool) Schema() json.RawMessage {
	if f.schema == "" {
		return nil
	}
	return json.RawMessage(f.schema)
}
func (f fakeTool) Execute(_ context.Context, in json.RawMessage) (json.RawMessage, error) {
	if f.fail {
		return nil, errors.New("boom")
	}
	return json.Marshal("got " + string(in))
}

type fakeCatalog map[string]Tool

func (c fakeCatalog) List() []string {
	var out []string
	for k := range c {
		out = append(out, k)
	}
	return out
}
func (c fakeCatalog) Get(name string) (Tool, error) {
	if t, ok := c[name]; ok {
		return t, nil
	}
	return nil, errors.New("missing")
}

func run(t *testing.T, s *Server, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad line %q", line)
		}
		got = append(got, m)
	}
	return got
}

func TestListFiltersAndNormalizesSchemas(t *testing.T) {
	s := &Server{Catalog: fakeCatalog{
		"memory_search": fakeTool{name: "memory_search", schema: `{"type":"object","properties":{"q":{"type":"string"}}}`},
		"tts":           fakeTool{name: "tts", schema: `{"type":"string"}`},
		"bash":          fakeTool{name: "bash"},
	}, Filter: func(n string) bool { return n != "bash" }}
	resp := run(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := resp[0]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("want 2 tools, got %v", tools)
	}
	first := tools[0].(map[string]any)
	if first["name"] != "memory_search" || first["description"] != "does memory_search" {
		t.Fatalf("unexpected %v", first)
	}
	second := tools[1].(map[string]any)["inputSchema"].(map[string]any)
	if second["type"] != "object" {
		t.Fatalf("schema not normalized: %v", second)
	}
}

func TestCallRunsToolAndReportsErrors(t *testing.T) {
	s := &Server{Catalog: fakeCatalog{
		"ok":   fakeTool{name: "ok"},
		"bad":  fakeTool{name: "bad", fail: true},
		"bash": fakeTool{name: "bash"},
	}, Filter: func(n string) bool { return n != "bash" }}
	resp := run(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ok","arguments":{"a":1}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bad"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bash"}}`,
	)
	byID := map[float64]map[string]any{}
	for _, r := range resp {
		byID[r["id"].(float64)] = r["result"].(map[string]any)
	}
	text := func(r map[string]any) string {
		return r["content"].([]any)[0].(map[string]any)["text"].(string)
	}
	if text(byID[1]) != `got {"a":1}` || byID[1]["isError"] != false {
		t.Fatalf("ok call: %v", byID[1])
	}
	if text(byID[2]) != "boom" || byID[2]["isError"] != true {
		t.Fatalf("bad call: %v", byID[2])
	}
	if byID[3]["isError"] != true {
		t.Fatalf("filtered tool should be refused: %v", byID[3])
	}
}

func TestInitialize(t *testing.T) {
	s := &Server{Name: "overkill-tools", Catalog: fakeCatalog{}}
	resp := run(t, s, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if len(resp) != 1 {
		t.Fatalf("notification must not be answered: %v", resp)
	}
	r := resp[0]["result"].(map[string]any)
	if r["protocolVersion"] != "2025-06-18" || r["serverInfo"].(map[string]any)["name"] != "overkill-tools" {
		t.Fatalf("bad init %v", r)
	}
}
