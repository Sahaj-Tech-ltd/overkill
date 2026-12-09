package gitinsight

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fixture is a small repository:
//
//	main:    c1 -- c2 (#42) -- c3 (rename) -- c4 (merge-PR subject) -- c7
//	feature:                                      \-- c5 -- c6   (HEAD)
type fixture struct {
	dir                        string
	c1, c2, c3, c4, c5, c6, c7 string
	ada, bob                   string
}

const baseTime = 1700000000

func isolateGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	empty := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_DATE", "")
	t.Setenv("GIT_COMMITTER_DATE", "")
}

func runIn(t *testing.T, dir string, env []string, args ...string) string {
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

func writeFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitAs(t *testing.T, dir, author string, at int, msg string) string {
	t.Helper()
	date := strconv.Itoa(baseTime+at) + " +0000"
	env := []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}
	runIn(t, dir, env, "add", "-A")
	runIn(t, dir, env, "commit", "-q", "--author", author, "-m", msg)
	return runIn(t, dir, nil, "rev-parse", "HEAD")
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	isolateGit(t)
	f := &fixture{dir: t.TempDir(), ada: "Ada Lovelace <ada@example.com>", bob: "Bob Builder <bob@example.com>"}
	d := f.dir
	runIn(t, d, nil, "init", "-q")
	runIn(t, d, nil, "symbolic-ref", "HEAD", "refs/heads/main")
	for _, kv := range [][2]string{
		{"user.name", "Ada Lovelace"}, {"user.email", "ada@example.com"},
		{"commit.gpgsign", "false"}, {"tag.gpgsign", "false"}, {"core.autocrlf", "false"},
	} {
		runIn(t, d, nil, "config", kv[0], kv[1])
	}
	writeFile(t, d, "src/app.go", "line1\nline2\nline3\nline4\nline5\n")
	writeFile(t, d, "README.md", "# demo\n")
	f.c1 = commitAs(t, d, f.ada, 0, "Initial commit")

	writeFile(t, d, "src/app.go", "line1\nline2\nline3 changed by bob\nline4\nline5\n")
	f.c2 = commitAs(t, d, f.bob, 100, "Tweak line three (#42)\n\nLonger explanation.\n\nSecond paragraph.")

	runIn(t, d, nil, "mv", "src/app.go", "src/main.go")
	f.c3 = commitAs(t, d, f.ada, 200, "Rename app to main")

	writeFile(t, d, "src/main.go", "line1\nline2\nline3 changed by bob\nline4\nline5\nline6\n")
	f.c4 = commitAs(t, d, f.ada, 300, "Merge pull request #7 from ada/more-lines")

	runIn(t, d, nil, "checkout", "-q", "-b", "feature")
	writeFile(t, d, "docs/notes.txt", "first note\nsecond note\nthird note\n")
	f.c5 = commitAs(t, d, f.bob, 400, "Add notes")
	writeFile(t, d, "src/main.go", "line1 by bob\nline2\nline3 changed by bob\nline4\nline5\nline6\n")
	f.c6 = commitAs(t, d, f.bob, 500, "Change first line")

	runIn(t, d, nil, "checkout", "-q", "main")
	writeFile(t, d, "README.md", "# demo\n\nMore words.\n")
	f.c7 = commitAs(t, d, f.ada, 600, "Expand readme")
	runIn(t, d, nil, "checkout", "-q", "feature")
	return f
}

func hashes(cs []Commit) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Hash
	}
	return out
}

func sameList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestLog(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	all, err := Log(ctx, f.dir, LogOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{f.c6, f.c5, f.c4, f.c3, f.c2, f.c1}; !sameList(hashes(all), want) {
		t.Fatalf("log = %v, want %v", hashes(all), want)
	}
	head := all[0]
	if head.Author != "Bob Builder" || head.Email != "bob@example.com" || head.Time != baseTime+500 {
		t.Fatalf("head = %+v", head)
	}
	if head.Date != "2023-11-14T22:21:40Z" {
		t.Fatalf("date = %q", head.Date)
	}
	if len(head.Parents) != 1 || head.Parents[0] != f.c5 || !strings.HasPrefix(f.c6, head.Short) {
		t.Fatalf("parents/short = %v %q", head.Parents, head.Short)
	}
	if !strings.Contains(strings.Join(head.Refs, ","), "HEAD -> feature") {
		t.Fatalf("refs = %v", head.Refs)
	}
	c2 := all[4]
	if c2.PR != 42 || c2.Subject != "Tweak line three (#42)" || c2.Body != "Longer explanation.\n\nSecond paragraph." {
		t.Fatalf("c2 = %+v", c2)
	}
	if all[2].PR != 7 {
		t.Fatalf("c4 PR = %d", all[2].PR)
	}
	if len(all[5].Parents) != 0 || all[5].Parents == nil {
		t.Fatalf("root parents = %#v", all[5].Parents)
	}

	limited, err := Log(ctx, f.dir, LogOptions{Limit: 2})
	if err != nil || len(limited) != 2 {
		t.Fatalf("limit: %v %d", err, len(limited))
	}

	// Path history, with and without following the rename. Backslashes are
	// accepted as separators.
	plain, err := Log(ctx, f.dir, LogOptions{Path: `src\main.go`})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{f.c6, f.c4, f.c3}; !sameList(hashes(plain), want) {
		t.Fatalf("path log = %v, want %v", hashes(plain), want)
	}
	followed, err := Log(ctx, f.dir, LogOptions{Path: "src/main.go", Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{f.c6, f.c4, f.c3, f.c2, f.c1}; !sameList(hashes(followed), want) {
		t.Fatalf("follow log = %v, want %v", hashes(followed), want)
	}

	// Line history: line 1 last changed in c6; the patch is stripped.
	lines, err := Log(ctx, f.dir, LogOptions{Path: "src/main.go", StartLine: 1, EndLine: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 || lines[0].Hash != f.c6 {
		t.Fatalf("-L log = %v", hashes(lines))
	}
	for _, c := range lines {
		if c.Hash == f.c2 {
			t.Fatalf("-L 1,1 includes c2, which did not touch line 1")
		}
		if strings.Contains(c.Body, "diff --git") || strings.Contains(c.Body, "@@") || strings.Contains(c.Subject, "\n") {
			t.Fatalf("patch leaked into commit: %+v", c)
		}
	}
	line3, err := Log(ctx, f.dir, LogOptions{Path: "src/main.go", StartLine: 3, EndLine: 3, Ref: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if len(line3) == 0 || line3[0].Hash == f.c6 {
		t.Fatalf("-L 3,3 main = %v", hashes(line3))
	}

	// Author and grep filters match case-insensitively.
	bob, err := Log(ctx, f.dir, LogOptions{Author: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{f.c6, f.c5, f.c2}; !sameList(hashes(bob), want) {
		t.Fatalf("author log = %v, want %v", hashes(bob), want)
	}
	grep, err := Log(ctx, f.dir, LogOptions{Grep: "LINE THREE"})
	if err != nil || len(grep) != 1 || grep[0].Hash != f.c2 {
		t.Fatalf("grep log = %v %v", err, hashes(grep))
	}

	// A ref and a range.
	mainLog, err := Log(ctx, f.dir, LogOptions{Ref: "main", Limit: 1})
	if err != nil || len(mainLog) != 1 || mainLog[0].Hash != f.c7 {
		t.Fatalf("main log = %v %v", err, hashes(mainLog))
	}
	rng, err := Log(ctx, f.dir, LogOptions{Ref: "main..feature"})
	if err != nil || !sameList(hashes(rng), []string{f.c6, f.c5}) {
		t.Fatalf("range log = %v %v", err, hashes(rng))
	}
}

func TestBlame(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	lines, err := Blame(ctx, f.dir, "src/main.go", 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 6 {
		t.Fatalf("blame lines = %d", len(lines))
	}
	if l := lines[0]; l.Line != 1 || l.Hash != f.c6 || l.Author != "Bob Builder" || l.Email != "bob@example.com" || l.Content != "line1 by bob" || l.Summary != "Change first line" {
		t.Fatalf("line 1 = %+v", l)
	}
	if l := lines[2]; l.Hash != f.c2 || l.PR != 42 || l.Path != "src/app.go" || l.Short != f.c2[:7] || l.Time != baseTime+100 {
		t.Fatalf("line 3 = %+v", l)
	}
	if l := lines[5]; l.Hash != f.c4 || l.PR != 7 || l.Path != "" {
		t.Fatalf("line 6 = %+v", l)
	}
	for _, l := range lines {
		if l.Uncommitted {
			t.Fatalf("clean tree has an uncommitted line: %+v", l)
		}
	}

	// Uncommitted edit on line 2.
	writeFile(t, f.dir, "src/main.go", "line1 by bob\nline2 edited\nline3 changed by bob\nline4\nline5\nline6\n")
	ranged, err := Blame(ctx, f.dir, "src/main.go", 2, 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ranged) != 2 || ranged[0].Line != 2 || ranged[1].Line != 3 {
		t.Fatalf("ranged = %+v", ranged)
	}
	if !ranged[0].Uncommitted || ranged[0].Content != "line2 edited" || ranged[0].PR != 0 {
		t.Fatalf("uncommitted line = %+v", ranged[0])
	}
	if ranged[1].Uncommitted || ranged[1].Hash != f.c2 {
		t.Fatalf("line 3 = %+v", ranged[1])
	}

	// Open-ended range and a revision.
	tail, err := Blame(ctx, f.dir, "src/main.go", 5, 0, "")
	if err != nil || len(tail) != 2 || tail[1].Line != 6 {
		t.Fatalf("tail = %v %+v", err, tail)
	}
	old, err := Blame(ctx, f.dir, "src/main.go", 1, 1, "main")
	if err != nil || len(old) != 1 || old[0].Hash != f.c1 || old[0].Author != "Ada Lovelace" || old[0].Uncommitted {
		t.Fatalf("blame main = %v %+v", err, old)
	}

	hunks := GroupBlame(lines)
	// c6 (1), c1 (2), c2 (3), c1 (4-5), c4 (6)
	if len(hunks) != 5 || hunks[3].StartLine != 4 || hunks[3].EndLine != 5 || len(hunks[3].Lines) != 2 || hunks[3].Hash != f.c1 {
		t.Fatalf("hunks = %+v", hunks)
	}

	if _, err := Blame(ctx, f.dir, "missing.go", 0, 0, ""); err == nil {
		t.Fatal("blame of a missing file succeeded")
	}
}

func TestShow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	d, err := Show(ctx, f.dir, f.c2[:10], 0)
	if err != nil {
		t.Fatal(err)
	}
	if d.Hash != f.c2 || d.PR != 42 || d.Body != "Longer explanation.\n\nSecond paragraph." {
		t.Fatalf("commit = %+v", d.Commit)
	}
	if len(d.Files) != 1 || d.Files[0] != (FileChange{Path: "src/app.go", Status: "M", Additions: 1, Deletions: 1}) {
		t.Fatalf("files = %+v", d.Files)
	}
	if !strings.Contains(d.Patch, "+line3 changed by bob") || d.PatchTruncated {
		t.Fatalf("patch = %q", d.Patch)
	}

	r, err := Show(ctx, f.dir, f.c3, -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Files) != 1 || r.Files[0].Status != "R" || r.Files[0].OldPath != "src/app.go" || r.Files[0].Path != "src/main.go" || r.Patch != "" {
		t.Fatalf("rename = %+v patch %q", r.Files, r.Patch)
	}

	small, err := Show(ctx, f.dir, f.c5, 20)
	if err != nil {
		t.Fatal(err)
	}
	if !small.PatchTruncated || len(small.Patch) > 20 {
		t.Fatalf("truncated patch = %d bytes, truncated=%v", len(small.Patch), small.PatchTruncated)
	}
	if len(small.Files) != 1 || small.Files[0].Status != "A" || small.Files[0].Additions != 3 {
		t.Fatalf("added file = %+v", small.Files)
	}

	root, err := Show(ctx, f.dir, f.c1, 0)
	if err != nil || len(root.Files) != 2 {
		t.Fatalf("root = %v %+v", err, root)
	}

	head, err := Show(ctx, f.dir, "", 0)
	if err != nil || head.Hash != f.c6 {
		t.Fatalf("default rev = %v %v", err, head)
	}
	if _, err := Show(ctx, f.dir, "nosuchbranch", 0); err == nil {
		t.Fatal("show of a missing rev succeeded")
	}
}

func TestBranchSummary(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	r, err := BranchSummary(ctx, f.dir, "main")
	if err != nil {
		t.Fatal(err)
	}
	if r.Branch != "feature" || r.Detached || r.Head != f.c6 || r.Base != "main" || r.MergeBase != f.c4 {
		t.Fatalf("report = %+v", r)
	}
	if r.Ahead != 2 || r.Behind != 1 || !sameList(hashes(r.Commits), []string{f.c6, f.c5}) || r.CommitsTruncated {
		t.Fatalf("ahead/behind = %d/%d %v", r.Ahead, r.Behind, hashes(r.Commits))
	}
	want := map[string]FileChange{
		"docs/notes.txt": {Path: "docs/notes.txt", Status: "A", Additions: 3},
		"src/main.go":    {Path: "src/main.go", Status: "M", Additions: 1, Deletions: 1},
	}
	if len(r.Files) != 2 {
		t.Fatalf("files = %+v", r.Files)
	}
	for _, fc := range r.Files {
		if want[fc.Path] != fc {
			t.Fatalf("file %+v, want %+v", fc, want[fc.Path])
		}
	}
	if r.Additions != 4 || r.Deletions != 1 {
		t.Fatalf("totals = +%d -%d", r.Additions, r.Deletions)
	}
	if !strings.Contains(r.Diff, "docs/notes.txt") || strings.Contains(r.Diff, "More words") || r.DiffTruncated {
		t.Fatalf("diff = %q", r.Diff)
	}
	if r.Dirty || len(r.UncommittedFiles) != 0 {
		t.Fatalf("clean tree reported dirty: %v", r.UncommittedFiles)
	}

	// Default base resolves to main; a dirty tree is reported.
	writeFile(t, f.dir, "scratch.txt", "x\n")
	d, err := BranchSummaryWith(ctx, f.dir, BranchOptions{MaxDiffBytes: 30, MaxCommits: 1})
	if err != nil {
		t.Fatal(err)
	}
	if d.Base != "main" || !d.Dirty || len(d.UncommittedFiles) != 1 || d.UncommittedFiles[0] != "scratch.txt" {
		t.Fatalf("default base/dirty = %+v", d)
	}
	if !d.DiffTruncated || len(d.Diff) > 30 || len(d.Commits) != 1 || !d.CommitsTruncated {
		t.Fatalf("caps = diff %d %v commits %d %v", len(d.Diff), d.DiffTruncated, len(d.Commits), d.CommitsTruncated)
	}

	// On the base itself nothing is ahead.
	runIn(t, f.dir, nil, "checkout", "-q", "main")
	m, err := BranchSummary(ctx, f.dir, "")
	if err != nil || m.Ahead != 0 || len(m.Commits) != 0 || len(m.Files) != 0 || m.Diff != "" {
		t.Fatalf("on main = %v %+v", err, m)
	}

	// Detached HEAD.
	runIn(t, f.dir, nil, "checkout", "-q", "--detach", f.c5)
	det, err := BranchSummary(ctx, f.dir, "main")
	if err != nil || !det.Detached || det.Branch != "" || det.Ahead != 1 {
		t.Fatalf("detached = %v %+v", err, det)
	}

	if _, err := BranchSummary(ctx, f.dir, "master"); err == nil {
		t.Fatal("missing base accepted")
	}
}

func TestPRFromSubject(t *testing.T) {
	cases := map[string]int{
		"Fix the thing (#123)":                        123,
		"Fix the thing (#123)  ":                      123,
		"Merge pull request #456 from someone/branch": 456,
		"Merge pull request #9 from a/b (#10)":        9,
		"Mention #12 in the middle":                   0,
		"Fix (#12) then more":                         0,
		"Merge branch 'main' into feature":            0,
		"":                                            0,
		"Revert \"Add x (#77)\" (#78)":                78,
		"Merge pull request #abc from x":              0,
	}
	for in, want := range cases {
		if got := PRFromSubject(in); got != want {
			t.Errorf("PRFromSubject(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestInputValidation(t *testing.T) {
	isolateGit(t)
	dir := t.TempDir()
	ctx := context.Background()
	badPaths := []string{"", "../x", "a/../../x", `..\x`, "/etc/passwd", `\\server\share`, `C:\x`, "c:x", "a\x00b", "a\nb", "."}
	for _, p := range badPaths {
		if _, err := Log(ctx, dir, LogOptions{Path: p, Limit: 1}); p != "" && !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("Log path %q: err = %v", p, err)
		}
		if _, err := Blame(ctx, dir, p, 0, 0, ""); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("Blame path %q: err = %v", p, err)
		}
	}
	badRefs := []string{"-p", "--output=/tmp/x", "a b", "a\tb", "a\nb", "x\x00y", strings.Repeat("a", 300)}
	for _, r := range badRefs {
		if _, err := Log(ctx, dir, LogOptions{Ref: r}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("Log ref %q: err = %v", r, err)
		}
		if _, err := Show(ctx, dir, r, 0); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("Show rev %q: err = %v", r, err)
		}
		if _, err := Blame(ctx, dir, "a.go", 0, 0, r); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("Blame rev %q: err = %v", r, err)
		}
		if _, err := BranchSummary(ctx, dir, r); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("BranchSummary base %q: err = %v", r, err)
		}
	}
	if _, err := BranchSummary(ctx, dir, "main..feature"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("range base: %v", err)
	}
	for _, o := range []LogOptions{
		{Limit: -1},
		{Author: "a\nb"},
		{Grep: "x\x00"},
		{Since: "1 day\r"},
		{StartLine: 3},                            // range without path
		{Path: "a.go", StartLine: 5, EndLine: 2},  // inverted
		{Path: "a.go", StartLine: -1, EndLine: 2}, // negative
	} {
		if _, err := Log(ctx, dir, o); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("Log %+v: err = %v", o, err)
		}
	}
	if _, err := Blame(ctx, dir, "a.go", 5, 2, ""); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("inverted blame range: %v", err)
	}
	if _, err := Log(ctx, "", LogOptions{}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("empty repo: %v", err)
	}
	for in, want := range map[string]string{`src\main.go`: "src/main.go", "./a//b/": "a/b", "-dash.go": "-dash.go", ":(top)x": ":(top)x"} {
		if got, err := CleanPath(in); err != nil || got != want {
			t.Errorf("CleanPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// A path that looks like an option or pathspec magic is still a literal path.
func TestOptionLikePathIsLiteral(t *testing.T) {
	f := newFixture(t)
	writeFile(t, f.dir, "-n", "dash\n")
	commitAs(t, f.dir, f.ada, 700, "Add dash file")
	got, err := Log(context.Background(), f.dir, LogOptions{Path: "-n"})
	if err != nil || len(got) != 1 || got[0].Subject != "Add dash file" {
		t.Fatalf("log -- -n = %v %+v", err, got)
	}
	bl, err := Blame(context.Background(), f.dir, "-n", 0, 0, "")
	if err != nil || len(bl) != 1 || bl[0].Content != "dash" {
		t.Fatalf("blame -- -n = %v %+v", err, bl)
	}
	none, err := Log(context.Background(), f.dir, LogOptions{Path: ":(glob)**"})
	if err != nil || len(none) != 0 {
		t.Fatalf("pathspec magic was interpreted: %v %d commits", err, len(none))
	}
}

const cannedInbox = `{"data":{
 "review":{"nodes":[
  {"number":1,"title":"Review me","url":"https://github.com/o/r/pull/1","isDraft":false,"updatedAt":"2026-11-20T10:00:00Z","repository":{"nameWithOwner":"o/r"},"author":{"login":"alice"},"reviewDecision":"REVIEW_REQUIRED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"SUCCESS"}}}]}},
  {"number":2,"title":"Also review me, newer","url":"https://github.com/o/r/pull/2","isDraft":false,"updatedAt":"2026-11-25T10:00:00Z","repository":{"nameWithOwner":"o/r"},"author":{"login":"carol"},"reviewDecision":null,"mergeable":"UNKNOWN","commits":{"nodes":[]}},
  {}
 ]},
 "mine":{"nodes":[
  {"number":10,"title":"CI red","url":"https://github.com/me/x/pull/10","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"APPROVED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE"}}}]}},
  {"number":11,"title":"Errored","url":"https://github.com/me/x/pull/11","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"REVIEW_REQUIRED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"ERROR"}}}]}},
  {"number":12,"title":"Fix please","url":"https://github.com/me/x/pull/12","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"CHANGES_REQUESTED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"SUCCESS"}}}]}},
  {"number":13,"title":"Ship it","url":"https://github.com/me/x/pull/13","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"APPROVED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"SUCCESS"}}}]}},
  {"number":14,"title":"Ship it, no checks","url":"https://github.com/me/x/pull/14","isDraft":false,"updatedAt":"2026-11-22T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"APPROVED","mergeable":"UNKNOWN","commits":{"nodes":[{"commit":{"statusCheckRollup":null}}]}},
  {"number":15,"title":"Conflicted","url":"https://github.com/me/x/pull/15","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"APPROVED","mergeable":"CONFLICTING","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"SUCCESS"}}}]}},
  {"number":16,"title":"Pending checks","url":"https://github.com/me/x/pull/16","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"APPROVED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"PENDING"}}}]}},
  {"number":17,"title":"WIP","url":"https://github.com/me/x/pull/17","isDraft":true,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"APPROVED","mergeable":"MERGEABLE","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"FAILURE"}}}]}},
  {"number":18,"title":"Mine and assigned","url":"https://github.com/me/x/pull/18","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"REVIEW_REQUIRED","mergeable":"MERGEABLE","commits":{"nodes":[]}}
 ]},
 "assigned":{"nodes":[
  {"number":18,"title":"Mine and assigned","url":"https://github.com/me/x/pull/18","isDraft":false,"updatedAt":"2026-11-21T00:00:00Z","repository":{"nameWithOwner":"me/x"},"author":{"login":"me"},"reviewDecision":"REVIEW_REQUIRED","mergeable":"MERGEABLE","commits":{"nodes":[]}},
  {"number":1,"title":"Review me","url":"https://github.com/o/r/pull/1","isDraft":false,"updatedAt":"2026-11-20T10:00:00Z","repository":{"nameWithOwner":"o/r"},"author":{"login":"alice"},"reviewDecision":"REVIEW_REQUIRED","mergeable":"MERGEABLE","commits":{"nodes":[]}},
  {"number":30,"title":"Help out","url":"https://github.com/o/r/pull/30","isDraft":false,"updatedAt":"2026-11-19T00:00:00Z","repository":{"nameWithOwner":"o/r"},"author":{"login":"dave"},"reviewDecision":"","mergeable":"MERGEABLE","commits":{"nodes":[]}}
 ]}
}}`

func TestPRInboxBucketing(t *testing.T) {
	var gotArgs []string
	fake := func(ctx context.Context, args ...string) ([]byte, error) {
		gotArgs = args
		return []byte(cannedInbox), nil
	}
	inbox, err := PRInbox(context.Background(), fake)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotArgs) != 4 || gotArgs[0] != "api" || gotArgs[1] != "graphql" || gotArgs[2] != "-f" || !strings.HasPrefix(gotArgs[3], "query=") {
		t.Fatalf("gh args = %q", gotArgs)
	}
	q := gotArgs[3]
	for _, s := range []string{
		"is:open is:pr review-requested:@me archived:false",
		"is:open is:pr author:@me archived:false",
		"is:open is:pr assignee:@me archived:false",
		"first: 30", "statusCheckRollup", "reviewDecision", "mergeable", "nameWithOwner", "isDraft",
	} {
		if !strings.Contains(q, s) {
			t.Errorf("query lacks %q", s)
		}
	}

	want := map[string][]int{
		GroupNeedsReview:      {2, 1},
		GroupCIFailing:        {10, 11},
		GroupChangesRequested: {12},
		GroupReadyToMerge:     {14, 13},
		GroupConflicts:        {15},
		GroupWaiting:          {16, 18},
		GroupDrafts:           {17},
		GroupAssigned:         {30},
	}
	order := []string{GroupNeedsReview, GroupCIFailing, GroupChangesRequested, GroupReadyToMerge, GroupConflicts, GroupWaiting, GroupDrafts, GroupAssigned}
	if len(inbox.Groups) != len(order) {
		t.Fatalf("groups = %d", len(inbox.Groups))
	}
	total := 0
	for i, g := range inbox.Groups {
		if g.Key != order[i] || g.Title == "" {
			t.Fatalf("group %d = %q %q", i, g.Key, g.Title)
		}
		var nums []int
		for _, pr := range g.Items {
			nums = append(nums, pr.Number)
		}
		w := want[g.Key]
		if len(nums) != len(w) {
			t.Fatalf("%s = %v, want %v", g.Key, nums, w)
		}
		for j := range w {
			if nums[j] != w[j] {
				t.Fatalf("%s = %v, want %v", g.Key, nums, w)
			}
		}
		total += len(nums)
	}
	if inbox.Total != total || total != 12 {
		t.Fatalf("total = %d (%d)", inbox.Total, total)
	}
	pr1 := inbox.Groups[0].Items[1]
	if pr1.Repo != "o/r" || pr1.Author != "alice" || !pr1.ReviewRequested || !pr1.Assigned || pr1.Authored || pr1.Checks != "SUCCESS" {
		t.Fatalf("pr1 = %+v", pr1)
	}
	pr18 := inbox.Groups[5].Items[1]
	if !pr18.Authored || !pr18.Assigned || pr18.Checks != "" {
		t.Fatalf("pr18 = %+v", pr18)
	}
}

func TestPRInboxErrors(t *testing.T) {
	ctx := context.Background()
	authErr := func(context.Context, ...string) ([]byte, error) { return nil, ErrGHNotAuthenticated }
	if _, err := PRInbox(ctx, authErr); !errors.Is(err, ErrGHNotAuthenticated) {
		t.Fatalf("auth err = %v", err)
	}
	gqlErr := func(context.Context, ...string) ([]byte, error) {
		return []byte(`{"errors":[{"message":"Something broke"}]}`), errors.New("exit status 1")
	}
	if _, err := PRInbox(ctx, gqlErr); err == nil || !strings.Contains(err.Error(), "Something broke") {
		t.Fatalf("graphql err = %v", err)
	}
	partial := func(context.Context, ...string) ([]byte, error) {
		return []byte(`{"data":{"review":{"nodes":[]},"mine":null,"assigned":{"nodes":[]}},"errors":[{"message":"mine timed out"}]}`), nil
	}
	in, err := PRInbox(ctx, partial)
	if err != nil || len(in.Warnings) != 1 || in.Total != 0 || len(in.Groups) != 8 {
		t.Fatalf("partial = %v %+v", err, in)
	}
	for _, g := range in.Groups {
		if g.Items == nil {
			t.Fatalf("group %s has nil items", g.Key)
		}
	}
	garbage := func(context.Context, ...string) ([]byte, error) { return []byte("not json"), nil }
	if _, err := PRInbox(ctx, garbage); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestDefaultGHMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := DefaultGH(context.Background(), "api", "graphql"); !errors.Is(err, ErrGHNotFound) {
		t.Fatalf("err = %v", err)
	}
	if !ghNotSignedIn("You are not logged into any GitHub hosts. To log in, run: gh auth login") || ghNotSignedIn("HTTP 502") {
		t.Fatal("sign-in detection")
	}
}
