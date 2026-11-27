package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/gitinsight"
	"github.com/Sahaj-Tech-ltd/overkill/internal/toolsmcp"
)

var gitInsightToolNames = []string{"git_history", "git_blame", "git_show_commit", "git_branch_summary", "pr_inbox"}

// giRepo builds main (2 commits, the second "(#42)") and a feature branch
// with one more commit, checked out.
func giRepo(t *testing.T) (dir string, hashes []string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir = t.TempDir()
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(at int, author, msg string) string {
		t.Helper()
		date := []string{"GIT_AUTHOR_DATE=" + strconv.Itoa(1700000000+at) + " +0000", "GIT_COMMITTER_DATE=" + strconv.Itoa(1700000000+at) + " +0000"}
		run(date, "add", "-A")
		run(date, "commit", "-q", "--author", author, "-m", msg)
		return run(nil, "rev-parse", "HEAD")
	}
	run(nil, "init", "-q")
	run(nil, "symbolic-ref", "HEAD", "refs/heads/main")
	for _, kv := range [][2]string{{"user.name", "Ada"}, {"user.email", "ada@example.com"}, {"commit.gpgsign", "false"}, {"core.autocrlf", "false"}} {
		run(nil, "config", kv[0], kv[1])
	}
	write("pkg/a.go", "package pkg\n\nfunc A() int { return 1 }\n")
	h1 := commit(0, "Ada <ada@example.com>", "Add pkg")
	write("pkg/a.go", "package pkg\n\nfunc A() int { return 2 }\n")
	h2 := commit(10, "Bob <bob@example.com>", "Return two (#42)\n\nBecause two is better.")
	run(nil, "checkout", "-q", "-b", "feature")
	write("pkg/b.go", "package pkg\n\nfunc B() int { return A() }\n")
	h3 := commit(20, "Bob <bob@example.com>", "Add B")
	return dir, []string{h1, h2, h3}
}

func giExec(t *testing.T, tool Tool, in string, out any) {
	t.Helper()
	raw, err := tool.Execute(context.Background(), json.RawMessage(in))
	if err != nil {
		t.Fatalf("%s(%s): %v", tool.Name(), in, err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("%s output %s: %v", tool.Name(), raw, err)
	}
}

func TestGitInsightToolsExecute(t *testing.T) {
	dir, h := giRepo(t)
	reg := NewDefaultRegistry(FactoryDeps{CWD: dir})
	get := func(name string) Tool {
		t.Helper()
		tool, err := reg.Get(name)
		if err != nil {
			t.Fatalf("%s not registered: %v", name, err)
		}
		return tool
	}

	var hist struct {
		Count   int                 `json:"count"`
		Commits []gitinsight.Commit `json:"commits"`
	}
	giExec(t, get("git_history"), `{"path":"pkg/a.go"}`, &hist)
	if hist.Count != 2 || hist.Commits[0].Hash != h[1] || hist.Commits[0].PR != 42 || hist.Commits[0].Body != "Because two is better." {
		t.Fatalf("history = %+v", hist)
	}
	giExec(t, get("git_history"), `{"author":"bob","limit":1}`, &hist)
	if hist.Count != 1 || hist.Commits[0].Hash != h[2] {
		t.Fatalf("author history = %+v", hist)
	}
	giExec(t, get("git_history"), `{"path":"pkg/a.go","start_line":3,"end_line":3}`, &hist)
	if hist.Count == 0 || hist.Commits[0].Hash != h[1] {
		t.Fatalf("line history = %+v", hist)
	}
	giExec(t, get("git_history"), ``, &hist)
	if hist.Count != 3 {
		t.Fatalf("empty input history = %d", hist.Count)
	}

	var blame struct {
		Path  string                 `json:"path"`
		Lines int                    `json:"lines"`
		Hunks []gitinsight.BlameHunk `json:"hunks"`
	}
	giExec(t, get("git_blame"), `{"path":"pkg/a.go"}`, &blame)
	if blame.Lines != 3 || len(blame.Hunks) != 2 || blame.Hunks[1].Hash != h[1] || blame.Hunks[1].PR != 42 || blame.Hunks[1].Lines[0] != "func A() int { return 2 }" {
		t.Fatalf("blame = %+v", blame)
	}
	giExec(t, get("git_blame"), `{"path":"pkg/a.go","start_line":1,"end_line":1,"rev":"main"}`, &blame)
	if blame.Lines != 1 || blame.Hunks[0].Hash != h[0] {
		t.Fatalf("ranged blame = %+v", blame)
	}

	var show gitinsight.CommitDetail
	giExec(t, get("git_show_commit"), `{"rev":"`+h[1][:8]+`"}`, &show)
	if show.Hash != h[1] || len(show.Files) != 1 || show.Files[0].Path != "pkg/a.go" || !strings.Contains(show.Patch, "+func A() int { return 2 }") {
		t.Fatalf("show = %+v", show)
	}
	show = gitinsight.CommitDetail{}
	giExec(t, get("git_show_commit"), `{"max_patch_bytes":0}`, &show)
	if show.Hash != h[2] || show.Patch != "" || len(show.Files) != 1 {
		t.Fatalf("show HEAD without patch = %+v", show)
	}

	var br gitinsight.BranchReport
	giExec(t, get("git_branch_summary"), `{}`, &br)
	if br.Branch != "feature" || br.Base != "main" || br.Ahead != 1 || br.Behind != 0 || len(br.Commits) != 1 || br.Commits[0].Hash != h[2] ||
		len(br.Files) != 1 || br.Files[0].Status != "A" || !strings.Contains(br.Diff, "func B()") {
		t.Fatalf("branch = %+v", br)
	}

	// Rejections surface as errors, never as git options.
	for name, in := range map[string]string{
		"git_history":        `{"path":"../outside"}`,
		"git_blame":          `{"path":"pkg/a.go","rev":"--output=x"}`,
		"git_show_commit":    `{"rev":"-p"}`,
		"git_branch_summary": `{"base":"--all"}`,
	} {
		if _, err := get(name).Execute(context.Background(), json.RawMessage(in)); err == nil || !errors.Is(err, gitinsight.ErrInvalidArgument) {
			t.Errorf("%s(%s) err = %v", name, in, err)
		}
	}
	if _, err := get("git_blame").Execute(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Error("git_blame without path accepted")
	}
	if _, err := get("git_show_commit").Execute(context.Background(), json.RawMessage(`{"max_patch_bytes":-5}`)); err == nil {
		t.Error("negative patch cap accepted")
	}
	if _, err := get("git_history").Execute(context.Background(), json.RawMessage(`{"nope":1,`)); err == nil {
		t.Error("malformed input accepted")
	}
}

func TestPRInboxToolWithFakeRunner(t *testing.T) {
	reg := NewDefaultRegistry(FactoryDeps{CWD: t.TempDir()})
	tool, err := reg.Get("pr_inbox")
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	tool.(*PRInboxTool).runGH = func(ctx context.Context, args ...string) ([]byte, error) {
		calls++
		if len(args) < 2 || args[0] != "api" || args[1] != "graphql" {
			t.Fatalf("args = %q", args)
		}
		return []byte(`{"data":{"review":{"nodes":[{"number":5,"title":"Please look","url":"https://github.com/o/r/pull/5","isDraft":false,"updatedAt":"2026-11-25T00:00:00Z","repository":{"nameWithOwner":"o/r"},"author":{"login":"x"},"reviewDecision":"REVIEW_REQUIRED","mergeable":"MERGEABLE","commits":{"nodes":[]}}]},` +
			`"mine":{"nodes":[{"number":9,"title":"Mine","url":"https://github.com/me/m/pull/9","isDraft":false,"updatedAt":"2026-11-24T00:00:00Z","repository":{"nameWithOwner":"me/m"},"author":{"login":"me"},"reviewDecision":"APPROVED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"SUCCESS"}}}]}}]},` +
			`"assigned":{"nodes":[]}}}`), nil
	}
	var inbox gitinsight.Inbox
	giExec(t, tool, `{}`, &inbox)
	if calls != 1 || inbox.Total != 2 || len(inbox.Groups) != 2 || inbox.Groups[0].Key != "needs_review" || inbox.Groups[1].Key != "ready_to_merge" || inbox.Groups[1].Items[0].Number != 9 {
		t.Fatalf("inbox = %+v", inbox)
	}
	giExec(t, tool, `{"include_empty":true}`, &inbox)
	if len(inbox.Groups) != 8 {
		t.Fatalf("include_empty groups = %d", len(inbox.Groups))
	}
	tool.(*PRInboxTool).runGH = func(context.Context, ...string) ([]byte, error) { return nil, gitinsight.ErrGHNotAuthenticated }
	if _, err := tool.Execute(context.Background(), nil); !errors.Is(err, gitinsight.ErrGHNotAuthenticated) {
		t.Fatalf("auth err = %v", err)
	}
}

func TestGitInsightToolSchemas(t *testing.T) {
	cases := []struct {
		name   string
		schema json.RawMessage
		input  any
	}{
		{"git_history", NewGitHistoryTool("").Schema(), gitHistoryInput{}},
		{"git_blame", NewGitBlameTool("").Schema(), gitBlameInput{}},
		{"git_show_commit", NewGitShowCommitTool("").Schema(), gitShowCommitInput{}},
		{"git_branch_summary", NewGitBranchSummaryTool("").Schema(), gitBranchSummaryInput{}},
		{"pr_inbox", NewPRInboxTool().Schema(), prInboxInput{}},
	}
	for _, tc := range cases {
		if got, want := schemaPropertyNames(t, tc.schema), jsonTagNames(tc.input); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: schema properties %v != input struct tags %v", tc.name, got, want)
		}
	}

	// Registered with a workspace, absent without one, and offered over MCP.
	reg := NewDefaultRegistry(FactoryDeps{CWD: t.TempDir()})
	server := &toolsmcp.Server{Catalog: mcpCatalog{reg}}
	defs := map[string]bool{}
	for _, def := range server.Definitions() {
		if n, ok := def["name"].(string); ok {
			defs[n] = true
		}
	}
	bare := NewDefaultRegistry(FactoryDeps{})
	for _, name := range gitInsightToolNames {
		tool, err := reg.Get(name)
		if err != nil {
			t.Fatalf("%s not registered", name)
		}
		if !strings.Contains(strings.ToLower(tool.(interface{ Description() string }).Description()), "read-only") {
			t.Errorf("%s description does not say read-only", name)
		}
		if c, ok := tool.(ConcurrencySafeTool); !ok || !c.IsConcurrencySafe(nil) {
			t.Errorf("%s is not concurrency safe", name)
		}
		if !defs[name] {
			t.Errorf("%s missing from MCP definitions", name)
		}
		if _, err := bare.Get(name); err == nil {
			t.Errorf("%s registered without a workspace", name)
		}
	}
}
