package subagent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestCheckScopeUnderIsolatedRoot(t *testing.T) {
	root := t.TempDir()
	c := &Contract{Scope: []string{"internal/foo"}, OutOfScope: []string{"internal/foo/secret.go"}}
	cases := []struct {
		path string
		want bool
	}{
		{"internal/foo/a.go", true},
		{filepath.Join(root, "internal", "foo", "a.go"), true},
		{filepath.Join(root, "internal", "bar", "a.go"), false},
		{filepath.Join(root, "internal", "foo", "secret.go"), false},
		{"../outside.go", false},
		{filepath.Join(filepath.Dir(root), "elsewhere", "internal", "foo", "a.go"), false},
	}
	for _, tc := range cases {
		if got, why := c.CheckScopeUnder(root, tc.path); got != tc.want {
			t.Errorf("CheckScopeUnder(%q) = %v (%s), want %v", tc.path, got, why, tc.want)
		}
	}
	// Without a root it is plain CheckScope.
	if ok, _ := c.CheckScopeUnder("", "internal/foo/a.go"); !ok {
		t.Fatal("empty root must behave like CheckScope")
	}
	// An unscoped contract still cannot leave the isolated copy.
	open := &Contract{}
	if ok, _ := open.CheckScopeUnder(root, filepath.Join(filepath.Dir(root), "x.go")); ok {
		t.Fatal("writes outside the isolated root must be refused")
	}
	if ok, _ := open.CheckScopeUnder(root, filepath.Join(root, "any", "x.go")); !ok {
		t.Fatal("unscoped writes inside the root are allowed")
	}
}

type pathTool struct{ called bool }

func (p *pathTool) Name() string { return "fs_write" }
func (p *pathTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	p.called = true
	return json.RawMessage(`"ok"`), nil
}

func TestEnforcedToolWithRootChecksRelativeScope(t *testing.T) {
	root := t.TempDir()
	c := &Contract{Scope: []string{"src"}}
	inner := &pathTool{}
	tool := NewEnforcedTool(inner, c, nil, nil).WithRoot(root)
	in, _ := json.Marshal(map[string]string{"path": filepath.Join(root, "src", "x.go")})
	if _, err := tool.Execute(context.Background(), in); err != nil {
		t.Fatalf("absolute in-scope path inside the worktree refused: %v", err)
	}
	in, _ = json.Marshal(map[string]string{"path": filepath.Join(root, "docs", "x.md")})
	if _, err := tool.Execute(context.Background(), in); err == nil {
		t.Fatal("out-of-scope write allowed")
	}
}
