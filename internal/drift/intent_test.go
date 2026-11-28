package drift

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func noGit(context.Context, string, ...string) ([]byte, error) {
	return nil, errors.New("not a git repo")
}

func write(t *testing.T, root, rel, text string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitments(text string) []Commitment {
	return ExtractCommitments([]Source{{Name: "plan", Text: text}})
}

func TestExtractCommitments(t *testing.T) {
	cases := []struct {
		text string
		kind CommitmentKind
		want []string
	}{
		{"We use Postgres, not SQLite.", CommitForbid, []string{"sqlite"}},
		{"Studio is Go + Postgres only.", CommitExclusive, []string{"go", "postgres"}},
		{"Don't use Redis for caching.", CommitForbid, []string{"redis"}},
		{"Do not edit website/ until the fixes merge.", CommitForbid, []string{"website/"}},
		{"No MySQL or SQLite in this service.", CommitForbid, []string{"mysql", "sqlite"}},
		{"MySQL is deprecated here.", CommitForbid, []string{"mysql"}},
		{"Use Postgres instead of MongoDB", CommitForbid, []string{"mongodb"}},
		{"- Only use pnpm for installs", CommitExclusive, []string{"pnpm"}},
		{"Replace jQuery with plain DOM calls.", CommitForbid, []string{"jquery"}},
		{"Never add `*.sqlite` files.", CommitForbid, []string{".sqlite"}},
	}
	for _, c := range cases {
		got := commitments(c.text)
		var terms []string
		for _, cm := range got {
			if cm.Kind == c.kind {
				terms = append(terms, cm.Terms...)
			}
		}
		if !reflect.DeepEqual(terms, c.want) {
			t.Errorf("%q: %s terms = %v, want %v (all: %+v)", c.text, c.kind, terms, c.want, got)
		}
	}
}

func TestExtractCommitmentsIgnoresProse(t *testing.T) {
	for _, text := range []string{
		"Ask only when a concrete blocker requires help.",
		"Post on the channel only when tagged.",
		"The tests pass.",
	} {
		for _, cm := range commitments(text) {
			if cm.Kind == CommitExclusive {
				t.Errorf("%q: unexpected exclusive commitment %+v", text, cm)
			}
		}
	}
	got := commitments("Intro\n```\nno sqlite here, it is code\n```\n")
	if len(got) != 0 {
		t.Fatalf("fenced code produced commitments: %+v", got)
	}
}

func TestExtractCommitmentsLineNumbers(t *testing.T) {
	got := ExtractCommitments([]Source{{Name: "AGENTS.md", Path: "/w/AGENTS.md", Text: "# Rules\n\nKeep it simple.\nNo Redis.\n"}})
	if len(got) != 1 || got[0].Line != 4 || got[0].Source != "AGENTS.md" || got[0].Text != "No Redis." {
		t.Fatalf("got %+v", got)
	}
}

func TestDepMatching(t *testing.T) {
	yes := [][2]string{{"sqlite", "modernc.org/sqlite"}, {"sqlite", "github.com/mattn/go-sqlite3"}, {"pgx", "github.com/jackc/pgx/v5"}, {"pg", "pg"}, {"sqlite", "better-sqlite3"}, {"prisma", "@prisma/client"}, {"postgres", "postgresql"}}
	for _, c := range yes {
		if !depMatches(c[0], c[1]) {
			t.Errorf("%q should match %q (tokens %v)", c[0], c[1], depTokens(c[1]))
		}
	}
	no := [][2]string{{"go", "github.com/mattn/go-sqlite3"}, {"go", "gorm.io/gorm"}, {"test", "tests"}, {"redis", "github.com/lib/pq"}, {"com", "github.com/lib/pq"}}
	for _, c := range no {
		if depMatches(c[0], c[1]) {
			t.Errorf("%q should not match %q (tokens %v)", c[0], c[1], depTokens(c[1]))
		}
	}
}

const goMod = `module example.com/app

go 1.22

require (
	github.com/jackc/pgx/v5 v5.5.0
	modernc.org/sqlite v1.29.0
	golang.org/x/sys v0.1.0 // indirect
)
`

func TestForbiddenDependencyWithEvidence(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", goMod)
	write(t, root, "main.go", "package main\n")
	sources := []Source{{Name: "AGENTS.md", Text: "Storage decisions:\n\nPostgres via pgx. No SQLite.\n"}}
	r, err := CheckIntent(context.Background(), IntentCheck{Workspace: root, Sources: sources, Inventory: InventoryOptions{Git: noGit}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Divergences) != 1 {
		t.Fatalf("divergences = %+v", r.Divergences)
	}
	d := r.Divergences[0]
	if d.Rule != RuleForbiddenPresent || d.Term != "sqlite" || !d.New || d.Fingerprint == "" {
		t.Fatalf("divergence = %+v", d)
	}
	if len(d.Evidence) != 1 || d.Evidence[0].Kind != "dependency" || d.Evidence[0].Path != "go.mod" || d.Evidence[0].Line != 7 {
		t.Fatalf("evidence = %+v", d.Evidence)
	}
	if !strings.Contains(d.Message, "AGENTS.md:3") || !strings.Contains(d.Message, "modernc.org/sqlite (go.mod:7)") {
		t.Fatalf("message = %q", d.Message)
	}
}

// fakeGit answers ls-files, status and show HEAD:<file> from fixed data.
func fakeGit(files []string, status string, head map[string]string) func(context.Context, string, ...string) ([]byte, error) {
	return func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch args[0] {
		case "ls-files":
			return []byte(strings.Join(files, "\x00") + "\x00"), nil
		case "status":
			return []byte(status), nil
		case "show":
			if text, ok := head[strings.TrimPrefix(args[1], "HEAD:")]; ok {
				return []byte(text), nil
			}
			return nil, errors.New("fatal: path not in HEAD")
		}
		return nil, errors.New("unexpected git call")
	}
}

func TestOutsideStackNewFileType(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", goMod)
	write(t, root, "main.go", "package main\n")
	write(t, root, "data/dev.sqlite", "SQLite format 3")
	git := fakeGit([]string{"data/dev.sqlite", "go.mod", "main.go"}, "?? data/dev.sqlite\x00", map[string]string{"go.mod": goMod})
	sources := []Source{{Name: "plan", Text: "Backend is Go + Postgres only."}}
	r, err := CheckIntent(context.Background(), IntentCheck{Workspace: root, Sources: sources, Inventory: InventoryOptions{Git: git}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Divergences) != 1 {
		t.Fatalf("divergences = %+v", r.Divergences)
	}
	d := r.Divergences[0]
	if d.Rule != RuleOutsideStack || d.Term != ".sqlite" || d.Evidence[0].Path != "data/dev.sqlite" {
		t.Fatalf("divergence = %+v", d)
	}
	if !r.Git || r.Files != 3 {
		t.Fatalf("report = %+v", r)
	}
}

func TestOutsideStackNewDependencyVersusHead(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", goMod)
	write(t, root, "main.go", "package main\n")
	head := "module example.com/app\n\nrequire github.com/jackc/pgx/v5 v5.5.0\n"
	git := fakeGit([]string{"go.mod", "main.go"}, " M go.mod\x00", map[string]string{"go.mod": head})
	sources := []Source{{Name: "goal", Text: "Go + Postgres (pgx) only."}}
	r, err := CheckIntent(context.Background(), IntentCheck{Workspace: root, Sources: sources, Inventory: InventoryOptions{Git: git}})
	if err != nil {
		t.Fatal(err)
	}
	// sqlite is new and unnamed; sys is indirect; pgx was in HEAD.
	if len(r.Divergences) != 1 || r.Divergences[0].Term != "modernc.org/sqlite" {
		t.Fatalf("divergences = %+v", r.Divergences)
	}
}

func TestBaselineAndAlertedState(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	write(t, root, "go.mod", "module x\n\nrequire github.com/jackc/pgx/v5 v5.5.0\n")
	write(t, root, "main.go", "package main\n")
	store := NewIntentStore(filepath.Join(home, "drift", "intent"))
	check := IntentCheck{Workspace: root, Store: store, Sources: []Source{{Name: "plan", Text: "Go and pgx only."}}, Inventory: InventoryOptions{Git: noGit}, Now: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }}
	r, err := CheckIntent(context.Background(), check)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Divergences) != 0 || r.BaselineAt.IsZero() {
		t.Fatalf("first check: %+v", r)
	}
	write(t, root, "go.mod", "module x\n\nrequire (\n\tgithub.com/jackc/pgx/v5 v5.5.0\n\tgithub.com/redis/go-redis/v9 v9.0.0\n)\n")
	write(t, root, "cache/cache.lua", "-- lua")
	r, err = CheckIntent(context.Background(), check)
	if err != nil {
		t.Fatal(err)
	}
	terms := map[string]bool{}
	for _, d := range r.Divergences {
		terms[d.Term] = d.New
	}
	if !terms["github.com/redis/go-redis/v9"] || !terms[".lua"] || len(terms) != 2 {
		t.Fatalf("second check divergences = %+v", r.Divergences)
	}
	var fps []string
	for _, d := range r.Divergences {
		fps = append(fps, d.Fingerprint)
	}
	if err := store.MarkAlerted(root, fps); err != nil {
		t.Fatal(err)
	}
	r, _ = CheckIntent(context.Background(), check)
	for _, d := range r.Divergences {
		if d.New {
			t.Fatalf("divergence still new after MarkAlerted: %+v", d)
		}
	}
	check.Rebaseline = true
	r, _ = CheckIntent(context.Background(), check)
	if len(r.Divergences) != 0 {
		t.Fatalf("after rebaseline: %+v", r.Divergences)
	}
}

func TestProseOnlyDoesNotRestrictStack(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", goMod)
	git := fakeGit([]string{"go.mod"}, "", map[string]string{})
	r, err := CheckIntent(context.Background(), IntentCheck{Workspace: root, Sources: []Source{{Name: "AGENTS.md", Text: "The hub is desktop-only."}}, Inventory: InventoryOptions{Git: git}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Divergences) != 0 {
		t.Fatalf("divergences = %+v", r.Divergences)
	}
}

func TestPathCommitment(t *testing.T) {
	root := t.TempDir()
	write(t, root, "website/index.html", "<p>")
	write(t, root, "main.go", "package main\n")
	git := fakeGit([]string{"main.go", "website/index.html"}, " M website/index.html\x00 M main.go\x00", nil)
	r, err := CheckIntent(context.Background(), IntentCheck{Workspace: root, Sources: []Source{{Name: "plan", Text: "Do not edit website/ until the fixes merge."}}, Inventory: InventoryOptions{Git: git}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Divergences) != 1 || r.Divergences[0].Evidence[0].Kind != "changed_file" || r.Divergences[0].Evidence[0].Path != "website/index.html" {
		t.Fatalf("divergences = %+v", r.Divergences)
	}
}

func TestNoSourcesNote(t *testing.T) {
	r, err := CheckIntent(context.Background(), IntentCheck{Workspace: t.TempDir(), Inventory: InventoryOptions{Git: noGit}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Note == "" || len(r.Divergences) != 0 {
		t.Fatalf("report = %+v", r)
	}
}

func TestReadStandingOrdersAndInstructionSources(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "standing-orders.jsonl")
	write(t, dir, "standing-orders.jsonl", `{"id":"1","text":"No Redis.","enabled":true}
{"id":"2","text":"No Kafka.","enabled":false}
not json
`)
	orders, err := ReadStandingOrders(p)
	if err != nil || len(orders) != 1 || orders[0].Text != "No Redis." {
		t.Fatalf("orders = %+v, %v", orders, err)
	}
	if missing, err := ReadStandingOrders(filepath.Join(dir, "none.jsonl")); err != nil || missing != nil {
		t.Fatalf("missing file: %v %v", missing, err)
	}
	write(t, dir, "AGENTS.md", "No SQLite.")
	srcs := InstructionSources(dir, []string{"AGENTS.md", "CLAUDE.md"})
	if len(srcs) != 1 || srcs[0].Name != "AGENTS.md" {
		t.Fatalf("sources = %+v", srcs)
	}
}

func TestManifestParsers(t *testing.T) {
	pkg := parsePackageJSON("web/package.json", []byte("{\n  \"dependencies\": {\n    \"better-sqlite3\": \"^9\"\n  },\n  \"devDependencies\": {\"vitest\": \"1\"}\n}\n"))
	if len(pkg) != 2 || pkg[0].Name != "better-sqlite3" || pkg[0].Line != 3 {
		t.Fatalf("package.json = %+v", pkg)
	}
	cargo := parseCargo("Cargo.toml", []byte("[package]\nname = \"x\"\n\n[dependencies]\nrusqlite = \"0.31\"\n\n[dev-dependencies]\ntempfile = \"3\"\n"))
	if len(cargo) != 2 || cargo[0].Name != "rusqlite" || cargo[1].Name != "tempfile" {
		t.Fatalf("Cargo.toml = %+v", cargo)
	}
	req := parseRequirements("requirements.txt", []byte("# deps\nSQLAlchemy==2.0\n-r other.txt\npsycopg[binary]>=3\n"))
	if len(req) != 2 || req[0].Name != "SQLAlchemy" || req[1].Name != "psycopg" {
		t.Fatalf("requirements = %+v", req)
	}
}

// Prose found by running the check on real plan documents: each of these
// produced a false divergence before the grammar and matching fixes.
func TestExtractCommitmentsRealProse(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		// The head noun is generic; the modifier names the thing.
		{"workflows supply no PostgreSQL service.", []string{"postgresql"}},
		{"No GUI windows, never launch Electron or a browser.", []string{"gui"}},
		// A comma followed by an instruction starts a new clause.
		{"No MySQL, use Postgres.", []string{"mysql"}},
		// A second trigger inside the first object is its own commitment.
		{"Studio is Go + Postgres only: no Node Studio server changes, no SQLite.", []string{"node", "server", "sqlite", "studio"}},
		{"No MySQL, SQLite or Mongo.", []string{"mongo", "mysql", "sqlite"}},
		{"No live messages were sent during this audit.", []string{"live"}},
	}
	for _, c := range cases {
		var terms []string
		for _, cm := range commitments(c.text) {
			if cm.Kind == CommitForbid {
				terms = append(terms, cm.Terms...)
			}
		}
		if !reflect.DeepEqual(uniqueSorted(terms), c.want) {
			t.Errorf("%q: forbid terms = %v, want %v", c.text, terms, c.want)
		}
	}
}

func TestDepMatchingSubPackagesAndEnglishWords(t *testing.T) {
	no := [][2]string{
		{"config", "github.com/aws/aws-sdk-go-v2/config"},
		{"acceptance", "github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding"},
		{"rpc", "google.golang.org/genproto/googleapis/rpc"},
		{"checkout", "gopkg.in/check.v1"},
		{"configured", "config"},
	}
	for _, c := range no {
		if depMatches(c[0], c[1]) {
			t.Errorf("%q should not match %q (tokens %v)", c[0], c[1], depTokens(c[1]))
		}
	}
	yes := [][2]string{{"aws", "github.com/aws/aws-sdk-go-v2/config"}, {"text", "golang.org/x/text"}, {"yaml", "gopkg.in/yaml.v3"}, {"mongo", "mongodb"}, {"node", "@types/node"}}
	for _, c := range yes {
		if !depMatches(c[0], c[1]) {
			t.Errorf("%q should match %q (tokens %v)", c[0], c[1], depTokens(c[1]))
		}
	}
}

func TestForbiddenIgnoresIndirectDependency(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", goMod) // golang.org/x/sys is // indirect
	r, err := CheckIntent(context.Background(), IntentCheck{Workspace: root, Sources: []Source{{Name: "plan", Text: "No sys."}}, Inventory: InventoryOptions{Git: noGit}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Divergences) != 0 {
		t.Fatalf("indirect dependency reported: %+v", r.Divergences)
	}
}

// An accepted baseline silences uncommitted additions it already holds;
// the automatic first baseline does not.
func TestAcceptedBaselineSilencesUncommittedAdditions(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	write(t, root, "go.mod", goMod)
	write(t, root, "main.go", "package main\n")
	headMod := "module example.com/app\n\nrequire github.com/jackc/pgx/v5 v5.5.0\n"
	git := fakeGit([]string{"go.mod", "main.go"}, " M go.mod\x00", map[string]string{"go.mod": headMod})
	store := NewIntentStore(filepath.Join(home, "drift", "intent"))
	check := IntentCheck{Workspace: root, Store: store, Sources: []Source{{Name: "goal", Text: "Go + Postgres (pgx) only."}}, Inventory: InventoryOptions{Git: git}}
	for i := 0; i < 2; i++ {
		r, err := CheckIntent(context.Background(), check)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Divergences) != 1 || r.Divergences[0].Term != "modernc.org/sqlite" {
			t.Fatalf("check %d: divergences = %+v", i+1, r.Divergences)
		}
	}
	check.Rebaseline = true
	if r, _ := CheckIntent(context.Background(), check); len(r.Divergences) != 0 {
		t.Fatalf("rebaseline check: %+v", r.Divergences)
	}
	check.Rebaseline = false
	if r, _ := CheckIntent(context.Background(), check); len(r.Divergences) != 0 {
		t.Fatalf("after accepting the baseline: %+v", r.Divergences)
	}
	// A dependency added after the accepted baseline is reported again.
	write(t, root, "go.mod", strings.Replace(goMod, "modernc.org/sqlite v1.29.0", "modernc.org/sqlite v1.29.0\n\tgithub.com/redis/go-redis/v9 v9.0.0", 1))
	r, _ := CheckIntent(context.Background(), check)
	if len(r.Divergences) != 1 || r.Divergences[0].Term != "github.com/redis/go-redis/v9" {
		t.Fatalf("after a new dependency: %+v", r.Divergences)
	}
}
