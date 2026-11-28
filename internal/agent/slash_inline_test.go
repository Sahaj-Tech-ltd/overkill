package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

func TestParseSlashCommand_InlineCommands(t *testing.T) {
	for _, in := range []string{"/deepplan", "/deepplan sub", "/variant a b -- hi", "/diff", "/diff README.md", "/plan deep"} {
		if ParseSlashCommand(in) == nil {
			t.Errorf("%q not recognised", in)
		}
	}
}

func TestSlashRest_KeepsCaseAndNewlines(t *testing.T) {
	got := slashRest("/variant gpt-4o Claude -- Explain\n  This", 1)
	if got != "gpt-4o Claude -- Explain\n  This" {
		t.Fatalf("slashRest = %q", got)
	}
	if got := slashRest("/plan deep  My Dir", 2); got != "My Dir" {
		t.Fatalf("slashRest(2) = %q", got)
	}
	if got := slashRest("/diff", 1); got != "" {
		t.Fatalf("empty rest = %q", got)
	}
}

func TestParseVariantArgs(t *testing.T) {
	models, prompt, err := ParseVariantArgs("m1, m2 m1 -- Say Hi\nplease")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, "|") != "m1|m2" || prompt != "Say Hi\nplease" {
		t.Fatalf("got %v %q", models, prompt)
	}
	for _, bad := range []string{"m1 m2 hello", "-- hello", "m1 --", ""} {
		if _, _, err := ParseVariantArgs(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestVariantCommand_SideBySideReportWithCost(t *testing.T) {
	saved := modelPricer
	modelPricer = func(id string) (float64, float64, bool) {
		if id == "priced" {
			return 1, 2, true // $ per 1M tokens
		}
		return 0, 0, false
	}
	defer func() { modelPricer = saved }()
	prov := &stubProvider{respond: func(req providers.Request) (providers.Response, error) {
		return providers.Response{Model: req.Model, Content: "answer from " + req.Model, Usage: providers.Usage{InputTokens: 1000, OutputTokens: 500}}, nil
	}}
	a := New(Config{Provider: prov, Model: "x", MaxTokens: 100})
	msg, handled := a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/variant priced free -- What is 2+2?"))
	if !handled {
		t.Fatal("not handled")
	}
	for _, want := range []string{"**Model comparison** — 2 models", "#### Variant 1: priced", "#### Variant 2: free", "answer from priced", "$0.0020", "no pricing data", "1,500 tokens", "not added to the conversation"} {
		if !strings.Contains(msg, want) {
			t.Errorf("report missing %q:\n%s", want, msg)
		}
	}
	if len(a.History()) != 0 {
		t.Errorf("variants must not change history, got %d messages", len(a.History()))
	}
}

func TestVariantCommand_RespectsMaxModels(t *testing.T) {
	calls := 0
	prov := &stubProvider{respond: func(req providers.Request) (providers.Response, error) {
		calls++
		return providers.Response{Content: "x"}, nil
	}}
	a := New(Config{Provider: prov, Model: "x", MaxTokens: 100})
	a.SetCommandsConfig(config.CommandsConfig{VariantMaxModels: 2})
	msg, _ := a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/variant a b c -- hi"))
	if !strings.Contains(msg, "at most 2 models") || calls != 0 {
		t.Fatalf("limit not enforced: calls=%d msg=%s", calls, msg)
	}
	msg, _ = a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/variant a b"))
	if !strings.Contains(msg, "Usage:") {
		t.Fatalf("usage not shown: %s", msg)
	}
}

func TestCommandsConfigDefaults(t *testing.T) {
	a := New(Config{})
	if got := a.commandsConfig(); got != config.DefaultCommandsConfig() {
		t.Fatalf("defaults = %+v", got)
	}
}

func TestDeepPlanCommand_WritesArtifacts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OVERKILL_HOME", home)
	project := filepath.Join(t.TempDir(), "demo proj")
	for _, dir := range []string{"cmd/demo", "internal/api", "internal/store"} {
		if err := os.MkdirAll(filepath.Join(project, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"go.mod":                "module example.com/demo\n\ngo 1.22\n",
		"cmd/demo/main.go":      "package main\nfunc main() {}\n",
		"internal/api/api.go":   "package api\ntype Handler interface {\n\tServe()\n}\n",
		"internal/store/s.go":   "package store\n",
		"AGENTS.md":             "rules\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(project, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := New(Config{Workspace: project})
	msg, handled := a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/deepplan"))
	if !handled || !strings.Contains(msg, "Deep plan written") {
		t.Fatalf("deep plan failed: %s", msg)
	}
	planPath := filepath.Join(home, "plans", "demo-proj-deep-plan.md")
	for _, p := range []string{planPath, filepath.Join(home, "plans", "demo-proj-architecture.mmd"), filepath.Join(home, "plans", "demo-proj-deep-plan.html")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("missing artifact %s: %v", p, err)
		}
		if !strings.Contains(msg, p) {
			t.Errorf("chat reply does not report %s:\n%s", p, msg)
		}
	}
	data, _ := os.ReadFile(planPath)
	text := string(data)
	if !strings.Contains(text, "`cmd/demo/main.go`") {
		t.Errorf("entrypoint not detected (forward-slash paths):\n%s", text)
	}
	if !strings.Contains(text, "file: internal/api/api.go") {
		t.Errorf("interface file not listed:\n%s", text)
	}
	// /build must be able to load what /deepplan wrote, with only real phases.
	plan, err := LoadPlan(planPath)
	if err != nil {
		t.Fatalf("LoadPlan: %v", err)
	}
	for _, phase := range plan.Phases {
		if !strings.HasPrefix(phase.Title, "Phase ") {
			t.Errorf("non-phase section parsed as a phase: %q", phase.Title)
		}
	}
	if len(plan.Phases) < 3 {
		t.Errorf("expected reconnaissance, review and implement phases, got %d", len(plan.Phases))
	}
	// /plan deep is the same command; a relative folder resolves against the workspace.
	msg, _ = a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/plan deep internal"))
	if !strings.Contains(msg, filepath.Join(home, "plans", "internal-deep-plan.md")) {
		t.Errorf("/plan deep <folder> did not plan the subfolder:\n%s", msg)
	}
	msg, _ = a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/deepplan does-not-exist"))
	if !strings.Contains(msg, "Deep plan failed") {
		t.Errorf("missing folder should fail clearly: %s", msg)
	}
}

func TestPlanFileStem(t *testing.T) {
	for in, want := range map[string]string{"demo proj": "demo-proj", "..": "project", "a/b": "a-b", "ok_1.2": "ok_1.2"} {
		if got := planFileStem(in); got != want {
			t.Errorf("planFileStem(%q) = %q, want %q", in, got, want)
		}
	}
}

func gitAvailable(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestDiffCommand_UnifiedWithUntrackedAndPath(t *testing.T) {
	gitAvailable(t)
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-q", "-m", "init")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "b.txt"), []byte("keep\nmore\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "new.txt"), []byte("fresh\n"), 0o644)

	a := New(Config{Workspace: repo})
	msg, handled := a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/diff"))
	if !handled {
		t.Fatal("not handled")
	}
	for _, want := range []string{"working tree vs HEAD", "```diff", "-two", "+2", "+more", "+fresh", "3 files changed"} {
		if !strings.Contains(msg, want) {
			t.Errorf("/diff missing %q:\n%s", want, msg)
		}
	}
	msg, _ = a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/diff a.txt"))
	if !strings.Contains(msg, "+2") || strings.Contains(msg, "+more") || !strings.Contains(msg, "1 file changed") {
		t.Errorf("/diff a.txt not limited to the path:\n%s", msg)
	}
	a.SetCommandsConfig(config.CommandsConfig{DiffMaxBytes: 40})
	msg, _ = a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/diff"))
	if !strings.Contains(msg, "commands.diff_max_bytes") {
		t.Errorf("truncation not reported:\n%s", msg)
	}
}

func TestDiffCommand_NoRepoAndNoChanges(t *testing.T) {
	gitAvailable(t)
	plain := t.TempDir()
	a := New(Config{Workspace: plain})
	msg, _ := a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/diff"))
	if !strings.Contains(msg, "not inside a Git repository") {
		t.Errorf("expected a clear no-repo message: %s", msg)
	}
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	a = New(Config{Workspace: repo})
	msg, _ = a.handleSlashCommandContext(context.Background(), ParseSlashCommand("/diff"))
	if !strings.Contains(msg, "no changes") || !strings.Contains(msg, "no commits yet") {
		t.Errorf("empty repo: %s", msg)
	}
}

func TestFormatDiffReport_FenceLongerThanContent(t *testing.T) {
	res := &tools.GitDiffResult{Compared: "working tree vs HEAD", Text: "diff --git a/x.md b/x.md\n+```go\n+code\n+```\n"}
	out := FormatDiffReport(res, nil, 100)
	if !strings.Contains(out, "````diff\n") {
		t.Fatalf("fence not lengthened:\n%s", out)
	}
	files, added, removed := DiffStats(res.Text)
	if files != 1 || added != 3 || removed != 0 {
		t.Fatalf("stats = %d %d %d", files, added, removed)
	}
}
