package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tokenizer"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

type promptRecorder struct {
	mu      sync.Mutex
	prompts []string
}

func (r *promptRecorder) handler(req providers.Request) (providers.Response, error) {
	r.mu.Lock()
	r.prompts = append(r.prompts, req.SystemPrompt)
	r.mu.Unlock()
	return providers.Response{Content: "ok"}, nil
}

func (r *promptRecorder) last(t *testing.T) string {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.prompts) == 0 {
		t.Fatal("no model request was made")
	}
	return r.prompts[len(r.prompts)-1]
}

func newEngineAgent(t *testing.T) (*Agent, *promptRecorder) {
	t.Helper()
	rec := &promptRecorder{}
	a := New(Config{
		Provider:      providers.NewMockProvider("mock", nil, rec.handler),
		Tools:         tools.NewRegistry(),
		Tokenizer:     tokenizer.NewEstimator(),
		Model:         "test-model",
		MaxTokens:     1024,
		ContextWindow: 200000,
		MaxSteps:      3,
	})
	t.Cleanup(a.Shutdown)
	return a, rec
}

func TestPromptSectionsReachTheModel(t *testing.T) {
	a, rec := newEngineAgent(t)
	a.AddPromptSection(PromptSection{Name: "orders", Verbatim: true, Render: func(context.Context, string) string {
		return "STANDING ORDERS (always honor):\n1. Run the tests."
	}})
	a.AddPromptSection(PromptSection{Name: "notes", MaxChars: 40, Render: func(context.Context, string) string {
		return strings.Repeat("reference ", 50)
	}})
	a.AddPromptSection(PromptSection{Name: "panics", Render: func(context.Context, string) string { panic("boom") }})
	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	prompt := rec.last(t)
	if !strings.Contains(prompt, "1. Run the tests.") {
		t.Fatalf("standing orders missing from prompt:\n%s", prompt)
	}
	if !strings.Contains(prompt, "(truncated)") || strings.Count(prompt, "reference") > 10 {
		t.Fatalf("section cap not applied:\n%s", prompt)
	}
	if got := a.PromptSectionNames(); len(got) != 3 {
		t.Fatalf("sections = %v", got)
	}
	a.RemovePromptSection("orders")
	if _, err := a.Run(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.last(t), "Run the tests.") {
		t.Fatal("removed section still rendered")
	}
}

func TestVerbatimSectionsSkipCompression(t *testing.T) {
	a, rec := newEngineAgent(t)
	a.AddPromptSection(PromptSection{Name: "orders", Verbatim: true, Render: func(context.Context, string) string { return "ORDER: keep me verbatim" }})
	a.AddPromptSection(PromptSection{Name: "ref", Render: func(context.Context, string) string { return "REFERENCE BLOCK" }})
	comp := &fakeCompressor{out: "COMPRESSED", saved: 100}
	a.SetPromptCompressor(comp, 0.0000001)
	if _, err := a.Run(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if !comp.called {
		t.Fatal("compressor did not run")
	}
	if !strings.Contains(comp.gotInput, "REFERENCE BLOCK") || strings.Contains(comp.gotInput, "keep me verbatim") {
		t.Fatalf("compressor input wrong:\n%s", comp.gotInput)
	}
	prompt := rec.last(t)
	if !strings.HasPrefix(prompt, "COMPRESSED") || !strings.Contains(prompt, "ORDER: keep me verbatim") {
		t.Fatalf("prompt = %q", prompt)
	}
	if notices := a.takeStreamNotices(); len(notices) != 0 {
		t.Fatalf("Run should drain notices, got %v", notices)
	}
}

func TestPromptCompressionCachesSamePrompt(t *testing.T) {
	a, _ := newEngineAgent(t)
	calls := 0
	a.SetPromptCompressor(compressorFunc(func(string) (string, int) { calls++; return "short", 5 }), 0.0000001)
	for i := 0; i < 3; i++ {
		if got := a.applyPromptCompressionCtx(context.Background(), "a long prompt"); got != "short" {
			t.Fatalf("got %q", got)
		}
	}
	if calls != 1 {
		t.Fatalf("compressor called %d times for the same prompt, want 1", calls)
	}
	notices := a.takeStreamNotices()
	if len(notices) != 1 || notices[0].Phase != "prompt_compressed" {
		t.Fatalf("notices = %v", notices)
	}
}

type compressorFunc func(string) (string, int)

func (f compressorFunc) Compress(_ context.Context, p string) (string, int, error) {
	out, saved := f(p)
	return out, saved, nil
}

func TestHostSlashCommands(t *testing.T) {
	a, rec := newEngineAgent(t)
	var gotArgs string
	a.RegisterSlashCommand(SlashInfo{Name: "/Orders", Description: "orders"}, func(_ context.Context, args string) string {
		gotArgs = args
		return "orders reply"
	})
	res, err := a.Run(context.Background(), "/orders add Always test")
	if err != nil {
		t.Fatal(err)
	}
	if res.Response != "orders reply" || gotArgs != "add Always test" {
		t.Fatalf("response %q args %q", res.Response, gotArgs)
	}
	if len(rec.prompts) != 0 {
		t.Fatal("a host slash command must not call the model")
	}
	if len(a.History()) != 0 {
		t.Fatal("a host slash command must not enter history")
	}
	// Streaming path.
	ch, err := a.Stream(context.Background(), "/orders")
	if err != nil {
		t.Fatal(err)
	}
	var done *RunResult
	for ev := range ch {
		if ev.Type == EventDone {
			done = ev.Result
		}
	}
	if done == nil || done.Response != "orders reply" {
		t.Fatalf("stream result = %+v", done)
	}
	// Unknown commands and built-ins are not intercepted.
	if _, ok := a.handleHostSlash(context.Background(), "/nope"); ok {
		t.Fatal("unknown command intercepted")
	}
	if _, ok := a.handleHostSlash(context.Background(), "/compact"); ok {
		t.Fatal("built-in command intercepted")
	}
	if cmds := a.SlashCommands(); len(cmds) != 1 || cmds[0].Name != "orders" {
		t.Fatalf("slash commands = %+v", cmds)
	}
}

func TestHarnessDigestDedupesBoundsAndRenders(t *testing.T) {
	d := NewHarnessDigest(HarnessDigestConfig{MaxItems: 3, MaxChars: 400})
	d.Observe("red_team_recommended", map[string]any{"tool": "write_file", "reason": "auth code changed"})
	d.Observe("red_team_recommended", map[string]any{"tool": "write_file", "reason": "auth code changed"})
	d.Observe("thinking", map[string]any{"x": 1})                                                       // not a digest kind
	d.Observe("verification", map[string]any{"check": VerificationCheck{Name: "go vet", Passed: true}}) // passed → skip
	d.Observe("verification", map[string]any{"check": VerificationCheck{Name: "go vet", File: "a.go", Status: "failed", Error: "unused x"}})
	d.Observe("auto_compacted", map[string]any{"tokens_before": 9000, "tokens_after": 2000})
	d.Add("journal_alert", "Journal alert (task_completed): nightly build done")
	items := d.Take()
	if len(items) != 3 {
		t.Fatalf("items = %d (%+v), want the newest 3", len(items), items)
	}
	if items[0].Kind != "verification" || !strings.Contains(items[0].Text, "unused x") {
		t.Fatalf("first item = %+v", items[0])
	}
	if again := d.Take(); len(again) != 0 {
		t.Fatalf("Take should drain, got %v", again)
	}
	// The same note re-raised inside the dedupe window is dropped.
	d.Add("journal_alert", "Journal alert (task_completed): nightly build done")
	if got := d.Take(); len(got) != 0 {
		t.Fatalf("duplicate not suppressed: %v", got)
	}
	out := d.Render(items)
	if !strings.HasPrefix(out, "HARNESS NOTES") || len(out) > 400+60 {
		t.Fatalf("render = %q", out)
	}
	if s := DigestSummary(items); !strings.Contains(s, "3 harness notes") || !strings.Contains(s, "history compacted") {
		t.Fatalf("summary = %q", s)
	}
}

func TestHarnessDigestDedupeWindowExpires(t *testing.T) {
	d := NewHarnessDigest(HarnessDigestConfig{DedupeWindow: time.Minute})
	now := time.Now()
	d.now = func() time.Time { return now }
	d.Add("note", "same")
	d.Take()
	now = now.Add(2 * time.Minute)
	d.Add("note", "same")
	if got := d.Take(); len(got) != 1 {
		t.Fatalf("note after the window = %v", got)
	}
}

func TestHarnessDigestReachesNextRequest(t *testing.T) {
	a, rec := newEngineAgent(t)
	d := NewHarnessDigest(HarnessDigestConfig{})
	polled := 0
	d.AddSource(func() []DigestItem {
		polled++
		if polled == 1 {
			return []DigestItem{{Kind: "journal_alert", Text: "Journal alert (pattern_detected): retry loop"}}
		}
		return nil
	})
	a.SetHarnessDigest(d)
	a.emit("red_team_recommended", map[string]any{"tool": "edit", "reason": "security-sensitive path"})
	ch, err := a.Stream(context.Background(), "next task")
	if err != nil {
		t.Fatal(err)
	}
	var notice string
	for ev := range ch {
		if ev.Type == EventStatus && ev.Phase == "harness_digest" {
			notice = ev.Content
		}
	}
	prompt := rec.last(t)
	if !strings.Contains(prompt, "HARNESS NOTES") || !strings.Contains(prompt, "security-sensitive path") || !strings.Contains(prompt, "retry loop") {
		t.Fatalf("digest missing from prompt:\n%s", prompt)
	}
	if !strings.Contains(notice, "2 harness notes") {
		t.Fatalf("stream notice = %q", notice)
	}
	// Consumed: the following turn does not repeat them.
	if _, err := a.Run(context.Background(), "another"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.last(t), "HARNESS NOTES") {
		t.Fatal("notes repeated on the next turn")
	}
	// The digest's own event is not fed back into it.
	a.emit(harnessDigestEvent, map[string]any{"summary": "x"})
	if len(d.Pending()) != 0 {
		t.Fatal("harness_digest event fed back into the digest")
	}
}

func TestReflexionNoticeText(t *testing.T) {
	got := reflexionNoticeText("bash", Reflection{Mode: "env", Hypothesis: "command not installed"})
	if got != "after bash failed (env): command not installed" {
		t.Fatalf("got %q", got)
	}
}
