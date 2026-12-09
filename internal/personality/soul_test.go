package personality

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultSoulTemplate_ContainsSourceOfTruth(t *testing.T) {
	tmpl := defaultSoulTemplate("TestAgent")
	if !strings.Contains(tmpl, "user's words are the spec") {
		t.Error("default soul template must contain the source-of-truth section phrase \"user's words are the spec\"")
	}
}

func TestDefaultSoulTemplate_ContainsAgentName(t *testing.T) {
	tmpl := defaultSoulTemplate("Halley")
	if !strings.Contains(tmpl, "Halley") {
		t.Error("default soul template must include the agent name")
	}
}

func TestCreateDefaultSoul_WritesSourceOfTruth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "soul.md")

	if err := CreateDefaultSoul(path, "Aria"); err != nil {
		t.Fatalf("CreateDefaultSoul: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(data), "user's words are the spec") {
		t.Error("written soul file must contain source-of-truth section")
	}
}

func TestDefaultSoulTemplate_SearchFirstCorrectNeverPresent(t *testing.T) {
	tmpl := defaultSoulTemplate("Any")
	if !strings.Contains(tmpl, "Search first, correct never") {
		t.Error("default soul template must contain the 'Search first, correct never' directive")
	}
}

func TestLoadSoulPrompt(t *testing.T) {
	home := t.TempDir()
	path := SoulPath(home)
	if want := filepath.Join(home, "memories", "soul.md"); path != want {
		t.Fatalf("SoulPath = %q, want %q", path, want)
	}
	if got := LoadSoulPrompt(path); got != "" {
		t.Fatalf("missing soul.md must yield no prompt, got %q", got)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadSoulPrompt(path); got != "" {
		t.Fatalf("blank soul.md must yield no prompt, got %q", got)
	}
	if err := os.WriteFile(path, []byte("Call the user captain."), 0o600); err != nil {
		t.Fatal(err)
	}
	got := LoadSoulPrompt(path)
	if !strings.Contains(got, "Call the user captain.") || !strings.Contains(got, "soul.md") {
		t.Fatalf("soul prompt = %q", got)
	}
	if !strings.Contains(got, "cannot authorize tools") {
		t.Fatal("soul prompt must state it cannot override safety rules")
	}
	if SoulPath("") != "" || LoadSoulPrompt("") != "" {
		t.Fatal("empty home/path must disable soul loading")
	}
}

func TestSoulPromptTruncatesOversizedContent(t *testing.T) {
	big := strings.Repeat("é", MaxSoulPromptBytes) // 2 bytes per rune
	got := SoulPrompt(big)
	if !strings.Contains(got, "truncated") {
		t.Fatal("oversized soul must be marked truncated")
	}
	if len(got) > MaxSoulPromptBytes+1024 {
		t.Fatalf("soul prompt too large: %d bytes", len(got))
	}
	if !utf8ValidString(got) {
		t.Fatal("truncation split a UTF-8 rune")
	}
}

func utf8ValidString(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}
