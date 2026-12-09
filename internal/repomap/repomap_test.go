package repomap

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var fixture = map[string]string{
	"core/store.go": `package core

// StoreRecord is the shared record type.
type StoreRecord struct {
	Key   string
	Value string
}

// NewRecordStore opens the store.
func NewRecordStore() *RecordStore { return &RecordStore{} }

type RecordStore struct{ items map[string]StoreRecord }

func (s *RecordStore) LookupRecord(key string) StoreRecord { return s.items[key] }
`,
	"api/handler.go": `package api

import "example.com/x/core"

func ServeLookup(key string) string {
	s := core.NewRecordStore()
	rec := s.LookupRecord(key)
	var other core.StoreRecord
	_ = other
	return rec.Value
}
`,
	"cli/main.go": `package main

import "example.com/x/core"

func main() {
	s := core.NewRecordStore()
	_ = s.LookupRecord("a")
	_ = s.LookupRecord("b")
}
`,
	"web/util.ts": `export function formatDate(d: Date): string {
  return d.toISOString();
}
`,
	"web/app.ts": `import { formatDate } from "./util";

export class RecordView {
  render(record: StoreRecord): string {
    return formatDate(new Date()) + LookupRecord(record.Key);
  }
}
`,
	"tools/helpers.py": `def parse_sync_args(argv):
    return argv[1:]
`,
	"tools/sync.py": `from helpers import parse_sync_args

class SyncJob:
    def run(self, argv):
        args = parse_sync_args(argv)
        return LookupRecord(args[0])
`,
	"README.md": "not source",
}

func writeFixture(t *testing.T, git bool) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range fixture {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if git {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not installed")
		}
		cmd := exec.Command("git", "init", "-q")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
	}
	return root
}

func indexOf(m *Map, rel string) int {
	for i, f := range m.Files {
		if f.Path == rel {
			return i
		}
	}
	return -1
}

func rankOf(m *Map, rel string) float64 {
	if i := indexOf(m, rel); i >= 0 {
		return m.Files[i].Rank
	}
	return -1
}

func TestCentralFileRanksFirst(t *testing.T) {
	for _, git := range []bool{true, false} {
		root := writeFixture(t, git)
		m, err := Build(context.Background(), Options{Root: root, Tokens: 4096})
		if err != nil {
			t.Fatal(err)
		}
		if len(m.Files) != 7 {
			t.Fatalf("git=%v: want 7 source files, got %d: %+v", git, len(m.Files), m.Files)
		}
		if m.Files[0].Path != "core/store.go" {
			t.Fatalf("git=%v: want core/store.go first, got %+v", git, m.Files)
		}
		if !strings.HasPrefix(m.Text, "core/store.go:\n") {
			t.Fatalf("map should start with the central file:\n%s", m.Text)
		}
		for _, want := range []string{"func (s *RecordStore) LookupRecord(key string) StoreRecord", "export function formatDate(d: Date): string", "def parse_sync_args(argv)", "export class RecordView", "class SyncJob"} {
			if !strings.Contains(m.Text, want) {
				t.Errorf("git=%v: map missing %q:\n%s", git, want, m.Text)
			}
		}
	}
}

func TestBudgetRespected(t *testing.T) {
	root := writeFixture(t, false)
	for _, budget := range []int{8, 20, 40} {
		m, err := Build(context.Background(), Options{Root: root, Tokens: budget})
		if err != nil {
			t.Fatal(err)
		}
		if m.Tokens > budget {
			t.Fatalf("budget %d: rendered %d tokens:\n%s", budget, m.Tokens, m.Text)
		}
		if budget >= 20 && m.Shown == 0 {
			t.Fatalf("budget %d: nothing shown", budget)
		}
	}
	small, _ := Build(context.Background(), Options{Root: root, Tokens: 20})
	large, _ := Build(context.Background(), Options{Root: root, Tokens: 4096})
	if small.Shown >= large.Shown {
		t.Fatalf("a smaller budget should show fewer files: %d vs %d", small.Shown, large.Shown)
	}
	if def, _ := Build(context.Background(), Options{Root: root}); def.Tokens > DefaultTokens {
		t.Fatalf("default budget exceeded: %d", def.Tokens)
	}
}

func TestFocusShiftsRanking(t *testing.T) {
	root := writeFixture(t, false)
	plain, err := Build(context.Background(), Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	focused, err := Build(context.Background(), Options{Root: root, Focus: []string{filepath.Join(root, "tools", "sync.py")}})
	if err != nil {
		t.Fatal(err)
	}
	if rankOf(focused, "tools/helpers.py") <= rankOf(plain, "tools/helpers.py") {
		t.Fatalf("focus on sync.py should raise helpers.py: %v -> %v", rankOf(plain, "tools/helpers.py"), rankOf(focused, "tools/helpers.py"))
	}
	if indexOf(focused, "tools/helpers.py") > indexOf(focused, "web/util.ts") {
		t.Fatalf("with focus on sync.py, helpers.py should outrank web/util.ts: %+v", focused.Files)
	}
	// Files unreachable from the focus lose their rank entirely.
	if rankOf(plain, "web/util.ts") <= 0 || rankOf(focused, "web/util.ts") >= rankOf(plain, "web/util.ts")/10 {
		t.Fatalf("web/util.ts should fall away under focus: %v -> %v", rankOf(plain, "web/util.ts"), rankOf(focused, "web/util.ts"))
	}
	if !strings.HasPrefix(focused.Text, "tools/sync.py:\n") && !strings.HasPrefix(focused.Text, "core/store.go:\n") {
		t.Fatalf("focused map should lead with the focus file or what it uses:\n%s", focused.Text)
	}
}

func TestCacheInvalidatesOnEdit(t *testing.T) {
	root := writeFixture(t, false)
	cacheDir := t.TempDir()
	first, err := Build(context.Background(), Options{Root: root, CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if first.Parsed != 7 || first.Cached != 0 {
		t.Fatalf("first build: parsed %d cached %d", first.Parsed, first.Cached)
	}
	if _, err := os.Stat(CacheFile(cacheDir, root)); err != nil {
		t.Fatalf("cache file not written: %v", err)
	}
	second, err := Build(context.Background(), Options{Root: root, CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if second.Parsed != 0 || second.Cached != 7 {
		t.Fatalf("second build: parsed %d cached %d", second.Parsed, second.Cached)
	}
	path := filepath.Join(root, "web", "util.ts")
	body := fixture["web/util.ts"] + "\nexport function parseDuration(s: string): number {\n  return Number(s);\n}\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	third, err := Build(context.Background(), Options{Root: root, CacheDir: cacheDir, Tokens: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if third.Parsed != 1 || third.Cached != 6 {
		t.Fatalf("after edit: parsed %d cached %d", third.Parsed, third.Cached)
	}
	if !strings.Contains(third.Text, "parseDuration") {
		t.Fatalf("edited definition missing:\n%s", third.Text)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fourth, err := Build(context.Background(), Options{Root: root, CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	if len(fourth.Files) != 6 || indexOf(fourth, "web/util.ts") >= 0 {
		t.Fatalf("deleted file still mapped: %+v", fourth.Files)
	}
}

func TestExtractorsFindDefinitions(t *testing.T) {
	cases := []struct {
		path, src string
		want      []string
	}{
		{"x.rs", "pub struct Engine {}\nimpl Engine {\n    pub async fn start(&self) -> Result<()> { Ok(()) }\n}\npub trait Runner {}\nconst LIMIT: usize = 3;\nmacro_rules! log_it { () => {} }\n", []string{"Engine", "start", "Runner", "LIMIT", "log_it"}},
		{"X.java", "public class Server {\n  public static final int PORT = 8080;\n  public List<String> listUsers(int n) {\n    return helper(n);\n  }\n}\ninterface Handler { void handle(Request r); }\n", []string{"Server", "PORT", "listUsers", "Handler"}},
		{"x.py", "MAX_ITEMS = 10\nclass Queue:\n    async def push(self, item):\n        pass\n", []string{"MAX_ITEMS", "Queue", "push"}},
		{"x.tsx", "export interface Props { id: string }\nexport type Mode = 'a' | 'b';\nexport const Button = (p: Props) => <div/>;\nexport enum Color { Red }\n", []string{"Props", "Mode", "Button", "Color"}},
		{"x.go", "package x\ntype Reader interface { ReadAll() error }\nconst (\n\tA = 1\n)\nvar Global int\nfunc (r *T) Method() {}\n", []string{"Reader", "ReadAll", "A", "Global", "Method"}},
	}
	for _, c := range cases {
		tags := extract(c.path, []byte(c.src))
		got := map[string]bool{}
		for _, d := range tags.Defs {
			got[d.Name] = true
		}
		for _, w := range c.want {
			if !got[w] {
				t.Errorf("%s: missing def %q in %+v", c.path, w, tags.Defs)
			}
		}
		for _, bad := range []string{"return", "helper", "if"} {
			if got[bad] {
				t.Errorf("%s: spurious def %q", c.path, bad)
			}
		}
	}
}
