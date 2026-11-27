package docsctx

import (
	"context"
	"errors"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func openStore(t *testing.T, opts Options) *Store {
	t.Helper()
	s, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func query(t *testing.T, s *Store, q QueryOptions) *Result {
	t.Helper()
	r, err := s.Query(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func titles(sn []Snippet) []string {
	var out []string
	for _, s := range sn {
		out = append(out, s.Title)
	}
	return out
}

func entryByTitle(es []entry, title string) *entry {
	for i := range es {
		if es[i].Title == title {
			return &es[i]
		}
	}
	return nil
}

const longProse = "This paragraph is deliberately long enough that the section is not considered tiny and is kept as its own snippet in the index."

func TestParsers(t *testing.T) {
	tests := []struct {
		name, rel, body string
		check           func(t *testing.T, es []entry)
	}{
		{"markdown", "docs/install.md", "---\ntitle: x\n---\r\n# Install\r\n\r\nInstall the **tool** with [the script](http://x).\r\n" + longProse + "\r\n\r\n## Windows\r\n\r\n<!-- hidden -->\r\nRun the [installer](x) on Windows. " + longProse + "\r\n\r\n```powershell\r\n./install.ps1\r\n```\r\n\r\n### Tiny\r\n\r\nShort note.\r\n\r\nSetext Title\r\n============\r\n\r\nIndented example follows. " + longProse + "\r\n\r\n    go run ./cmd\r\n    echo done\r\n",
			func(t *testing.T, es []entry) {
				in := entryByTitle(es, "Install")
				if in == nil || !strings.HasPrefix(in.Description, "Install the tool with the script.") || in.Line != 4 {
					t.Fatalf("install section: %+v", in)
				}
				win := entryByTitle(es, "Install > Windows")
				if win == nil || len(win.Code) != 1 || win.Code[0].Lang != "powershell" || win.Code[0].Code != "./install.ps1" {
					t.Fatalf("windows section: %+v", win)
				}
				if strings.Contains(win.Body, "hidden") || !strings.Contains(win.Body, "Tiny: Short note.") {
					t.Fatalf("tiny section not merged / comment kept: %q", win.Body)
				}
				if entryByTitle(es, "Install > Windows > Tiny") != nil {
					t.Fatal("tiny section kept")
				}
				st := entryByTitle(es, "Setext Title")
				if st == nil || len(st.Code) != 1 || st.Code[0].Code != "go run ./cmd\necho done" {
					t.Fatalf("setext/indented: %+v", st)
				}
			}},
		{"mdx", "guide.mdx", "import { Tabs } from '@site/tabs'\nexport const meta = {}\n\n# Usage\n\n<Callout type=\"info\">\nKeep the **callout** text. " + longProse + "\n</Callout>\n{/* comment */}\n\n```jsx\n<Tabs />\n```\n",
			func(t *testing.T, es []entry) {
				u := entryByTitle(es, "Usage")
				if u == nil || !strings.Contains(u.Body, "Keep the callout text.") || strings.Contains(u.Body, "Callout") || strings.Contains(u.Body, "import") {
					t.Fatalf("mdx: %+v", u)
				}
				if len(u.Code) != 1 || u.Code[0].Code != "<Tabs />" || u.Line != 4 {
					t.Fatalf("mdx code/line: %+v", u)
				}
			}},
		{"rst", "docs/index.rst", "=====\nGuide\n=====\n\nIntro text with ``inline`` and :func:`run`. " + longProse + "\n\nInstall\n-------\n\nInstall it like this::\n\n    pip install thing\n\n.. code-block:: python\n   :linenos:\n\n   import thing\n   thing.run()\n\n.. note:: Remember the " + longProse + "\n\n.. toctree::\n   hidden/page\n",
			func(t *testing.T, es []entry) {
				g := entryByTitle(es, "Guide")
				if g == nil || !strings.HasPrefix(g.Description, "Intro text with inline and run.") {
					t.Fatalf("rst guide: %+v", g)
				}
				in := entryByTitle(es, "Guide > Install")
				if in == nil || len(in.Code) != 2 || in.Code[0].Code != "pip install thing" || in.Code[1].Lang != "python" || in.Code[1].Code != "import thing\nthing.run()" {
					t.Fatalf("rst install: %+v", in)
				}
				if !strings.HasPrefix(in.Description, "Install it like this:") || !strings.Contains(in.Body, "Remember the") || strings.Contains(in.Body, "hidden/page") {
					t.Fatalf("rst prose: %q", in.Body)
				}
			}},
		{"txt not rst", "notes.txt", "just some notes\nnothing structured\n", func(t *testing.T, es []entry) {
			if len(es) != 0 {
				t.Fatalf("plain txt indexed: %+v", es)
			}
		}},
		{"txt rst", "notes.txt", "Notes\n=====\n\n" + longProse + "\n", func(t *testing.T, es []entry) {
			if entryByTitle(es, "Notes") == nil {
				t.Fatalf("rst txt: %+v", es)
			}
		}},
		{"ipynb", "nb/demo.ipynb", `{"cells":[{"cell_type":"markdown","source":["# Demo\n","Plot the data. ` + longProse + `"]},{"cell_type":"code","source":"import pandas as pd\npd.read_csv('x')"}],"metadata":{"kernelspec":{"language":"python"}}}`,
			func(t *testing.T, es []entry) {
				d := entryByTitle(es, "Demo")
				if d == nil || len(d.Code) != 1 || d.Code[0].Lang != "python" || !strings.Contains(d.Code[0].Code, "pd.read_csv") {
					t.Fatalf("ipynb: %+v", es)
				}
			}},
		{"openapi yaml", "api/openapi.yaml", `openapi: 3.0.0
info: {title: Pets}
servers: [{url: "https://api.pets.dev/v1"}]
paths:
  /pets/{petId}:
    parameters:
      - {name: petId, in: path, required: true, schema: {type: string}, example: p1}
    get:
      summary: Get a pet
      description: Returns one pet.
      parameters:
        - $ref: '#/components/parameters/Verbose'
      responses:
        200: {description: OK}
    post:
      summary: Update a pet
      requestBody:
        content:
          application/json:
            schema: {$ref: '#/components/schemas/Pet'}
      responses:
        "204": {description: Updated}
components:
  parameters:
    Verbose: {name: verbose, in: query, required: true, schema: {type: boolean}}
  schemas:
    Pet:
      type: object
      properties:
        name: {type: string}
        tags: {type: array, items: {type: string}}
`, func(t *testing.T, es []entry) {
			if len(es) != 2 {
				t.Fatalf("want 2 operations, got %v", es)
			}
			g := entryByTitle(es, "Pets > GET /pets/{petId} - Get a pet")
			if g == nil || g.Line != 8 || !strings.Contains(g.Body, "petId (path, string, required)") || !strings.Contains(g.Body, "200 OK") {
				t.Fatalf("get op: %+v", g)
			}
			if c := g.Code[0].Code; !strings.Contains(c, `curl -X GET "https://api.pets.dev/v1/pets/p1?verbose=true"`) {
				t.Fatalf("curl: %s", c)
			}
			p := entryByTitle(es, "Pets > POST /pets/{petId} - Update a pet")
			if p == nil || !strings.Contains(p.Code[0].Code, `"name": "string"`) || !strings.Contains(p.Code[0].Code, `"tags": [`) {
				t.Fatalf("post op: %+v", p)
			}
		}},
		{"swagger json", "swagger.json", `{"swagger":"2.0","info":{"title":"Legacy"},"host":"old.dev","basePath":"/api","paths":{"/items":{"get":{"summary":"List items","parameters":[{"name":"limit","in":"query","type":"integer","required":true}]}}}}`,
			func(t *testing.T, es []entry) {
				if len(es) != 1 || !strings.Contains(es[0].Code[0].Code, `"https://old.dev/api/items?limit=0"`) {
					t.Fatalf("swagger: %+v", es)
				}
			}},
		{"not openapi", "config.yaml", "name: x\nversion: 2\n", func(t *testing.T, es []entry) {
			if len(es) != 0 {
				t.Fatalf("plain yaml indexed: %+v", es)
			}
		}},
		{"llms.txt", "llms.txt", "# Project\n\n> Summary of the project. " + longProse + "\n\n## Docs\n\n- [Guide](https://x/guide.md): how to start. " + longProse + "\n",
			func(t *testing.T, es []entry) {
				d := entryByTitle(es, "Project > Docs")
				if d == nil || !strings.HasPrefix(d.Description, "- Guide: how to start.") {
					t.Fatalf("llms: %+v", es)
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kind := docKind(tc.rel)
			if kind == "" {
				t.Fatalf("%s not a doc", tc.rel)
			}
			tc.check(t, parseFile(docFile{rel: tc.rel, kind: kind, data: []byte(tc.body)}, docTitle(tc.rel, "lib")))
		})
	}
}

func TestGlobAndManifestRules(t *testing.T) {
	m := &manifest{Folders: []string{"docs", "guides/*"}, ExcludeFolders: []string{"legacy", "docs/**/internal"}, ExcludeFiles: []string{"*.draft.md", "docs/skip.md"}}
	for rel, want := range map[string]bool{
		"docs/a.md": true, "README.md": false, "guides/x/y.md": true, "docs/legacy/a.md": false,
		"docs/a/b/internal/c.md": false, "docs/n.draft.md": false, "docs/skip.md": false, "docs/sub/skip.md": true,
		"docs/node_modules/a.md": false, "docs/main.go": false, "docs/CHANGELOG.md": false,
	} {
		if got := m.allowed(rel); got != want {
			t.Errorf("allowed(%q) = %v, want %v", rel, got, want)
		}
	}
	if !matchGlob("**/*.md", "a/b/c.md") || !matchGlob("**/*.md", "c.md") || matchGlob("a/*", "a/b/c") {
		t.Error("matchGlob")
	}
}

func TestManifestFoldersExcludesRules(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"context7.json":      `{"projectTitle":"Demo","description":"Demo docs","folders":["docs"],"excludeFolders":["docs/old"],"excludeFiles":["secret.md"],"rules":["Always call Close()","Prefer v2 APIs"]}`,
		"README.md":          "# Readme\n\nzebra outside folders. " + longProse,
		"docs/guide.md":      "# Guide\n\nzebra inside guide. " + longProse,
		"docs/old/legacy.md": "# Legacy\n\nzebra legacy. " + longProse,
		"docs/secret.md":     "# Secret\n\nzebra secret. " + longProse,
	})
	s := openStore(t, Options{Root: root})
	libs, _ := s.Libraries(context.Background())
	if libs[0].Name != "Demo" || libs[0].Description != "Demo docs" || libs[0].Kind != "local" {
		t.Fatalf("local lib: %+v", libs[0])
	}
	r := query(t, s, QueryOptions{Query: "zebra"})
	if got := titles(r.Snippets); len(got) != 1 || got[0] != "Guide" {
		t.Fatalf("snippets %v", got)
	}
	if !strings.HasPrefix(r.Text, "Rules:\n- Always call Close()\n- Prefer v2 APIs\n") {
		t.Fatalf("rules missing:\n%s", r.Text)
	}
}

func TestBM25AndFormat(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.mod": "module example.com/demo\n",
		"docs/guide.md": "# Guide\n\n## Installation\n\nDownload the binary and put it on your PATH. " + longProse +
			"\n\n## Configuration\n\nEdit the config file to change ports and logging levels. " + longProse +
			"\n\n## Deploying to Kubernetes\n\nDeploy the service to a Kubernetes cluster with the helm chart. " + longProse +
			"\n\n```go\npackage main\n\nimport \"example.com/demo\"\n\nfunc main() { demo.Deploy() }\n```\n",
	})
	s := openStore(t, Options{Root: root})
	r := query(t, s, QueryOptions{Query: "deploy kubernetes cluster"})
	if len(r.Snippets) == 0 || r.Snippets[0].Title != "Guide > Deploying to Kubernetes" || r.Ranking != "bm25" {
		t.Fatalf("ranking: %v %s", titles(r.Snippets), r.Ranking)
	}
	sn := r.Snippets[0]
	if sn.Source != "docs/guide.md" || sn.Line != 11 || sn.Library != r.Library.ID {
		t.Fatalf("snippet meta: %+v", sn)
	}
	want := "TITLE: Guide > Deploying to Kubernetes\nDESCRIPTION: Deploy the service"
	if !strings.HasPrefix(r.Text, want) || !strings.Contains(r.Text, "SOURCE: "+r.Library.ID) || !strings.Contains(r.Text, "docs/guide.md:11\n\nLANGUAGE: go\nCODE:\n```go\npackage main") {
		t.Fatalf("format:\n%s", r.Text)
	}
	if r.TokensUsed != estimateTokens(r.Text) {
		t.Fatal("TokensUsed mismatch")
	}
}

func TestRerankPrefersRunnableExample(t *testing.T) {
	root := t.TempDir()
	prose := "Set the client timeout with the timeout option so slow requests fail fast instead of hanging forever in production deployments."
	writeFiles(t, root, map[string]string{
		"go.mod": "module example.com/demo\n",
		"a.md":   "# Setting the client timeout\n\n" + prose + "\n",
		"b.md":   "# Client timeout setting\n\n" + prose + "\n\n```go\npackage main\n\nimport \"example.com/client\"\n\nfunc main() {\n\tc := client.New(client.WithTimeout(5))\n\tc.Run()\n}\n```\n",
	})
	r := query(t, openStore(t, Options{Root: root}), QueryOptions{Query: "client timeout"})
	if len(r.Snippets) != 2 || len(r.Snippets[0].Code) == 0 {
		t.Fatalf("want runnable example first: %v", titles(r.Snippets))
	}
	if q := codeQuality([]CodeBlock{{Lang: "bash", Code: "$ go install x"}}, "go"); q >= codeQuality(r.Snippets[0].Code, "go") {
		t.Fatalf("prompt-only code scored %v", q)
	}
}

func TestDedupeNearIdentical(t *testing.T) {
	root := t.TempDir()
	sec := "# Retry policy\n\nConfigure the retry policy with exponential backoff. " + longProse + "\n"
	writeFiles(t, root, map[string]string{"a.md": sec, "b/copy.md": sec})
	r := query(t, openStore(t, Options{Root: root}), QueryOptions{Query: "retry backoff"})
	if len(r.Snippets) != 1 {
		t.Fatalf("duplicates kept: %v", titles(r.Snippets))
	}
}

func TestTokenBudget(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	for i := 0; i < 30; i++ {
		b.WriteString("## Widget step " + strings.Repeat("x", i%5+1) + strconv.Itoa(i) + "\n\nWidget setup paragraph " + strconv.Itoa(i) + ". " + longProse + "\n\n```go\n")
		for j := 0; j < 40; j++ {
			b.WriteString("widget.Configure(" + strconv.Itoa(i*100+j) + ")\n")
		}
		b.WriteString("```\n\n")
	}
	writeFiles(t, root, map[string]string{"docs/widgets.md": "# Widgets\n\n" + b.String()})
	s := openStore(t, Options{Root: root})
	for _, budget := range []int{10, 300, 1000, 5000} {
		r := query(t, s, QueryOptions{Query: "widget configure", Tokens: budget})
		limit := max(budget, minTokens)
		if r.TokensUsed > limit || estimateTokens(r.Text) > limit || len(r.Snippets) == 0 {
			t.Fatalf("budget %d: used %d, %d snippets", budget, r.TokensUsed, len(r.Snippets))
		}
		if budget == 5000 && r.TokensUsed < 4000 {
			t.Fatalf("budget underused: %d", r.TokensUsed)
		}
	}
}

func TestCacheReuseAndRebuild(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{"docs/a.md": "# Alpha\n\nalpha original text. " + longProse})
	ctx := context.Background()

	s1 := openStore(t, Options{Root: root, CacheDir: cache})
	query(t, s1, QueryOptions{Query: "alpha"})
	if s1.builds.Load() != 1 {
		t.Fatalf("first build count %d", s1.builds.Load())
	}
	s2 := openStore(t, Options{Root: root, CacheDir: cache})
	if r := query(t, s2, QueryOptions{Query: "alpha"}); s2.builds.Load() != 0 || len(r.Snippets) != 1 {
		t.Fatalf("cache not reused: builds %d", s2.builds.Load())
	}

	writeFiles(t, root, map[string]string{"docs/a.md": "# Alpha\n\nalpha changed text mentions omega. " + longProse})
	future := time.Now().Add(time.Hour)
	_ = os.Chtimes(filepath.Join(root, "docs", "a.md"), future, future)

	s3 := openStore(t, Options{Root: root, CacheDir: cache})
	if r := query(t, s3, QueryOptions{Query: "omega"}); s3.builds.Load() != 1 || len(r.Snippets) != 1 {
		t.Fatalf("not rebuilt after change: builds %d", s3.builds.Load())
	}
	// A long-lived store notices the change on its next recheck.
	s2.mu.Lock()
	for _, ix := range s2.indexes {
		ix.checked.Store(0)
	}
	s2.mu.Unlock()
	if r := query(t, s2, QueryOptions{Query: "omega"}); len(r.Snippets) != 1 || s2.builds.Load() != 0 {
		t.Fatalf("long-lived store: %d snippets, builds %d (want reuse of s3's cache)", len(r.Snippets), s2.builds.Load())
	}
	if lib, err := s2.Reindex(ctx, ""); err != nil || lib.Snippets != 1 || s2.builds.Load() != 1 {
		t.Fatalf("reindex: %+v %v builds %d", lib, err, s2.builds.Load())
	}
}

// fakeEmbedder hashes words into a small bag-of-words vector.
type fakeEmbedder struct {
	fail  bool
	calls int
}

func (f *fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	f.calls++
	if f.fail {
		return nil, errors.New("embedding service down")
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, 64)
		for _, w := range tokenize(t) {
			h := fnv.New32a()
			h.Write([]byte(w))
			v[h.Sum32()%64]++
		}
		out[i] = v
	}
	return out, nil
}

func TestEmbedderRanking(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{"a.md": "# Caching\n\nThe cache stores responses. " + longProse + "\n\n# Logging\n\nLogs go to stderr. " + longProse})
	emb := &fakeEmbedder{}
	r := query(t, openStore(t, Options{Root: root, CacheDir: cache, Embedder: emb}), QueryOptions{Query: "cache responses"})
	if r.Ranking != "embeddings+bm25" || len(r.Snippets) == 0 || r.Snippets[0].Title != "Caching" {
		t.Fatalf("embeddings: %s %v", r.Ranking, titles(r.Snippets))
	}
	// Vectors are cached with the index: a new store only embeds the query.
	emb2 := &fakeEmbedder{}
	if r := query(t, openStore(t, Options{Root: root, CacheDir: cache, Embedder: emb2}), QueryOptions{Query: "cache"}); emb2.calls != 1 || r.Ranking != "embeddings+bm25" {
		t.Fatalf("vectors not cached: %d calls, %s", emb2.calls, r.Ranking)
	}
	r = query(t, openStore(t, Options{Root: root, Embedder: &fakeEmbedder{fail: true}}), QueryOptions{Query: "cache"})
	if r.Ranking != "bm25" || len(r.Snippets) == 0 || r.Snippets[0].Title != "Caching" {
		t.Fatalf("failing embedder should fall back to bm25, got %s %v", r.Ranking, titles(r.Snippets))
	}
}

type fakeEnricher struct{ fail bool }

func (f fakeEnricher) Enrich(_ context.Context, s Snippet) (Snippet, error) {
	if f.fail {
		return s, errors.New("llm unavailable")
	}
	s.Title = "Enriched: " + s.Title
	s.Description = "Better description."
	return s, nil
}

func TestEnricher(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.md": "# Setup\n\nSetup steps here. " + longProse})
	r := query(t, openStore(t, Options{Root: root, Enricher: fakeEnricher{}}), QueryOptions{Query: "setup"})
	if len(r.Snippets) != 1 || r.Snippets[0].Title != "Enriched: Setup" || r.Snippets[0].Description != "Better description." {
		t.Fatalf("enriched: %+v", r.Snippets)
	}
	r = query(t, openStore(t, Options{Root: root, Enricher: fakeEnricher{fail: true}}), QueryOptions{Query: "setup"})
	if len(r.Snippets) != 1 || r.Snippets[0].Title != "Setup" || !strings.HasPrefix(r.Snippets[0].Description, "Setup steps here.") {
		t.Fatalf("fallback: %+v", r.Snippets)
	}
}

func TestDependencyDiscovery(t *testing.T) {
	root, mod := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{
		"go.mod":                                                 "module example.com/app\n\ngo 1.22\n\nrequire (\n\tgithub.com/BurntSushi/toml v1.3.2\n\tgithub.com/missing/mod v1.0.0\n\tgolang.org/x/indirect v0.1.0 // indirect\n)\n\nrequire github.com/spf13/cobra v1.8.0\n\nreplace github.com/spf13/cobra => ./third_party/cobra\n",
		"third_party/cobra/README.md":                            "# Cobra\n\nA commander for modern CLI apps. " + longProse,
		"package.json":                                           `{"dependencies":{"left-pad":"^1.3.0"},"devDependencies":{"@scope/tool":"1.0.0","absent":"1"}}`,
		"node_modules/left-pad/package.json":                     `{"version":"1.3.0","description":"String left pad"}`,
		"node_modules/left-pad/README.md":                        "# left-pad\n\nPad strings on the left. " + longProse,
		"node_modules/@scope/tool/readme.md":                     "# Tool\n\nScoped tool docs. " + longProse,
		".venv/Lib/site-packages/Foo_Bar-2.0.dist-info/METADATA": "Metadata-Version: 2.1\nName: Foo_Bar\nVersion: 2.0\nSummary: Foo things\nDescription-Content-Type: text/markdown\n\n# Foo Bar\n\nUse foobar to frobnicate widgets. " + longProse + "\n\n```python\nimport foobar\nfoobar.frob()\n```\n",
	})
	writeFiles(t, mod, map[string]string{
		"github.com/!burnt!sushi/toml@v1.3.2/README.md": "# TOML\n\nTOML parser for Go with reflection. " + longProse,
		"github.com/!burnt!sushi/toml@v1.3.2/decode.go": "package toml // reflection",
		"github.com/!burnt!sushi/toml@v1.2.0/README.md": "# TOML\n\nOld toml docs. " + longProse,
		"golang.org/x/indirect@v0.1.0/README.md":        "# Indirect\n\n" + longProse,
	})
	ctx := context.Background()
	s := openStore(t, Options{Root: root, IncludeDeps: true, GoModCache: mod})
	libs, err := s.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Library{}
	for _, l := range libs {
		byID[l.ID] = l
	}
	toml, ok := byID["/go/github.com/BurntSushi/toml"]
	if !ok || toml.Version != "v1.3.2" || toml.Kind != "go" || len(toml.Versions) != 1 || toml.Versions[0] != "v1.2.0" || !strings.HasPrefix(toml.Description, "TOML parser") {
		t.Fatalf("toml lib: %+v (all %v)", toml, byID)
	}
	if _, ok := byID["/go/github.com/missing/mod"]; ok {
		t.Fatal("missing module discovered")
	}
	if _, ok := byID["/go/golang.org/x/indirect"]; ok {
		t.Fatal("indirect module discovered")
	}
	if c := byID["/go/github.com/spf13/cobra"]; c.Source != filepath.Join(root, "third_party", "cobra") {
		t.Fatalf("replace: %+v", c)
	}
	if lp := byID["/npm/left-pad"]; lp.Version != "1.3.0" || lp.Description != "String left pad" {
		t.Fatalf("npm: %+v", lp)
	}
	if _, ok := byID["/npm/@scope/tool"]; !ok {
		t.Fatal("scoped npm package missing")
	}
	if _, ok := byID["/npm/absent"]; ok {
		t.Fatal("absent npm package discovered")
	}
	py, ok := byID["/python/foo-bar"]
	if !ok || py.Version != "2.0" || py.Description != "Foo things" {
		t.Fatalf("python: %+v", py)
	}

	r := query(t, s, QueryOptions{LibraryID: toml.ID, Query: "reflection parser"})
	if len(r.Snippets) != 1 || r.Version != "v1.3.2" || !strings.Contains(r.Text, "SOURCE: /go/github.com/BurntSushi/toml@v1.3.2 README.md:1") {
		t.Fatalf("toml query:\n%s", r.Text)
	}
	if r := query(t, s, QueryOptions{LibraryID: toml.ID, Query: "old docs", Version: "v1.2.0"}); len(r.Snippets) != 1 || r.Version != "v1.2.0" {
		t.Fatalf("other cached version: %+v", r)
	}
	if r := query(t, s, QueryOptions{LibraryID: "/python/foo-bar", Query: "frobnicate"}); len(r.Snippets) != 1 || r.Snippets[0].Code[0].Lang != "python" {
		t.Fatalf("python query: %+v", r.Snippets)
	}
	if r := query(t, s, QueryOptions{LibraryID: "left-pad", Query: "pad"}); r.Library.ID != "/npm/left-pad" {
		t.Fatalf("name fallback: %s", r.Library.ID)
	}
	if escapeModule("github.com/BurntSushi/TOML") != "github.com/!burnt!sushi/!t!o!m!l" || unescapeModule("!burnt!sushi") != "BurntSushi" {
		t.Fatal("module escaping")
	}
}

func TestResolveOrdering(t *testing.T) {
	root, mod := t.TempDir(), t.TempDir()
	writeFiles(t, root, map[string]string{"go.mod": "module x\n\nrequire (\n\tgithub.com/acme/supercobra v1.0.0\n\tgithub.com/spf13/cobra v1.8.0\n\tgithub.com/acme/cobra-extras v0.1.0\n\tgithub.com/acme/viper v1.0.0\n)\n"})
	for _, m := range []string{"github.com/acme/supercobra@v1.0.0", "github.com/spf13/cobra@v1.8.0", "github.com/acme/cobra-extras@v0.1.0", "github.com/acme/viper@v1.0.0"} {
		writeFiles(t, mod, map[string]string{m + "/README.md": "# Lib\n\nSome library. " + longProse})
	}
	s := openStore(t, Options{Root: root, IncludeDeps: true, GoModCache: mod})
	got, err := s.Resolve(context.Background(), "cobra", 0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range got {
		ids = append(ids, l.ID)
	}
	want := []string{"/go/github.com/spf13/cobra", "/go/github.com/acme/cobra-extras", "/go/github.com/acme/supercobra"}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("resolve order %v, want %v", ids, want)
	}
	if got, _ := s.Resolve(context.Background(), "cobra", 1); len(got) != 1 {
		t.Fatal("limit not applied")
	}
}

func TestSourceFilesNeverIndexed(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"main.go":       "package main\n// quuxtoken\nfunc main() {}\n",
		"web/app.js":    "// quuxtoken\nexport const x = 1\n",
		"tool/run.py":   "# quuxtoken\nprint('x')\n",
		"src/lib.ts":    "// quuxtoken\n",
		"README.md":     "# Readme\n\nNothing here. " + longProse,
		"CHANGELOG.md":  "# Changes\n\nquuxtoken " + longProse,
		"dist/out.md":   "# Built\n\nquuxtoken " + longProse,
		"big/huge.md":   "# Huge\n\nquuxtoken " + strings.Repeat("a ", maxFileSize/2+1),
		"testdata/x.md": "# Fixture\n\nquuxtoken " + longProse,
	})
	s := openStore(t, Options{Root: root})
	if r := query(t, s, QueryOptions{Query: "quuxtoken"}); len(r.Snippets) != 0 {
		t.Fatalf("excluded content indexed: %v", titles(r.Snippets))
	}
	r := query(t, s, QueryOptions{Query: ""})
	for _, sn := range r.Snippets {
		if sn.Source != "README.md" {
			t.Fatalf("unexpected source %s", sn.Source)
		}
	}
}

func TestPreviousVersionsFromGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
		cmd.Dir = root
		hideWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	writeFiles(t, root, map[string]string{
		"context7.json": `{"previousVersions":[{"tag":"v1.0.0"}]}`,
		"docs/api.md":   "# API\n\nCall legacyConnect to open a session. " + longProse + "\n\n```go\nclient.LegacyConnect()\n```\n",
		"main.go":       "package main\n",
	})
	git("add", "-A")
	git("commit", "-q", "-m", "v1")
	git("tag", "v1.0.0")
	writeFiles(t, root, map[string]string{"docs/api.md": "# API\n\nCall modernDial to open a session. " + longProse})
	git("commit", "-q", "-am", "v2")

	s := openStore(t, Options{Root: root, CacheDir: t.TempDir()})
	libs, _ := s.Libraries(context.Background())
	if len(libs[0].Versions) != 1 || libs[0].Versions[0] != "v1.0.0" || libs[0].Version == "" {
		t.Fatalf("versions: %+v", libs[0])
	}
	old := query(t, s, QueryOptions{Query: "legacy connect session", Version: "v1.0.0"})
	if len(old.Snippets) != 1 || old.Version != "v1.0.0" || !strings.Contains(old.Text, "client.LegacyConnect()") || !strings.Contains(old.Text, "@v1.0.0 docs/api.md:1") {
		t.Fatalf("old version:\n%s", old.Text)
	}
	cur := query(t, s, QueryOptions{Query: "legacy connect modern dial"})
	if len(cur.Snippets) != 1 || strings.Contains(cur.Text, "LegacyConnect") || !strings.Contains(cur.Text, "modernDial") {
		t.Fatalf("current version:\n%s", cur.Text)
	}
	if _, err := s.Query(context.Background(), QueryOptions{Query: "x", Version: "v9.9.9"}); err == nil {
		t.Fatal("unknown version accepted")
	}
}

func TestConcurrentQueries(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.md": "# Topic\n\nConcurrency topic text. " + longProse})
	s := openStore(t, Options{Root: root})
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			_, err := s.Query(context.Background(), QueryOptions{Query: "concurrency"})
			errs <- err
		}()
	}
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if s.builds.Load() != 1 {
		t.Fatalf("builds %d, want 1", s.builds.Load())
	}
}

func TestRealRepo(t *testing.T) {
	if testing.Short() {
		t.Skip("indexes the whole repository")
	}
	s := openStore(t, Options{Root: filepath.Join("..", "..")})
	r := query(t, s, QueryOptions{Query: "tools-mcp"})
	if len(r.Snippets) == 0 {
		t.Fatal("no snippets for tools-mcp")
	}
	t.Logf("%s: %d snippets in index, top %q (%d tokens)", r.Library.ID, r.Library.Snippets, r.Snippets[0].Title, r.TokensUsed)
}
