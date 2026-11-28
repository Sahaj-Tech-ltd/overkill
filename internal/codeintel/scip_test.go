package codeintel

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

// A tiny SCIP writer for tests: the same wire format scip-go produces.
type occ struct {
	sym          string
	line, c1, c2 int32
	roles        int32
	enc          []int32 // optional enclosing range [startLine, startChar, endLine, endChar]
	typed        bool    // use single_line_range (field 8) instead of packed range
}

func encMsg(fields ...[]byte) []byte {
	var b []byte
	for _, f := range fields {
		b = append(b, f...)
	}
	return b
}

func fBytes(num protowire.Number, v []byte) []byte {
	b := protowire.AppendTag(nil, num, protowire.BytesType)
	return protowire.AppendBytes(b, v)
}

func fString(num protowire.Number, v string) []byte { return fBytes(num, []byte(v)) }

func fVarint(num protowire.Number, v uint64) []byte {
	b := protowire.AppendTag(nil, num, protowire.VarintType)
	return protowire.AppendVarint(b, v)
}

func packed(vals ...int32) []byte {
	var b []byte
	for _, v := range vals {
		b = protowire.AppendVarint(b, uint64(v))
	}
	return b
}

func encOcc(o occ) []byte {
	var parts [][]byte
	if o.typed {
		parts = append(parts, fBytes(8, encMsg(fVarint(1, uint64(o.line)), fVarint(2, uint64(o.c1)), fVarint(3, uint64(o.c2)))))
	} else {
		parts = append(parts, fBytes(1, packed(o.line, o.c1, o.c2)))
	}
	parts = append(parts, fString(2, o.sym))
	if o.roles != 0 {
		parts = append(parts, fVarint(3, uint64(o.roles)))
	}
	if o.enc != nil {
		parts = append(parts, fBytes(7, packed(o.enc...)))
	}
	return encMsg(parts...)
}

func encDoc(rel string, occs []occ, infos ...[]byte) []byte {
	parts := [][]byte{fString(1, rel), fString(4, "go")}
	for _, o := range occs {
		parts = append(parts, fBytes(2, encOcc(o)))
	}
	for _, info := range infos {
		parts = append(parts, fBytes(3, info))
	}
	return encMsg(parts...)
}

func encInfo(sym, doc string) []byte {
	return encMsg(fString(1, sym), fString(3, doc), fString(6, SymbolName(sym)))
}

func encIndex(projectRoot string, docs ...[]byte) []byte {
	meta := encMsg(fVarint(1, 0), fBytes(2, encMsg(fString(1, "scip-go"), fString(2, "0.2.10"))), fString(3, projectRoot), fVarint(4, 1))
	parts := [][]byte{fBytes(1, meta)}
	for _, d := range docs {
		parts = append(parts, fBytes(2, d))
	}
	return encMsg(parts...)
}

const (
	symServe  = "scip-go gomod example.com/m v1.0.0 `example.com/m/server`/Server#Serve()."
	symServer = "scip-go gomod example.com/m v1.0.0 `example.com/m/server`/Server#"
	symMain   = "scip-go gomod example.com/m v1.0.0 `example.com/m/cmd`/main()."
	symHelper = "scip-go gomod example.com/m v1.0.0 `example.com/m/cmd`/helper()."
	// The same Serve as seen from another repository built against v0.9.0.
	symServeOld = "scip-go gomod example.com/m v0.9.0 `example.com/m/server`/Server#Serve()."
)

func fileURI(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file://" + p
}

func TestSymbolNames(t *testing.T) {
	cases := map[string][2]string{
		symServe:  {"Serve", "Server"},
		symServer: {"Server", ""},
		"scip-typescript npm pkg 1.0 src/`app.ts`/Router#route().": {"route", "Router"},
		"local 3": {"", ""},
	}
	for sym, want := range cases {
		if got := SymbolName(sym); got != want[0] {
			t.Errorf("SymbolName(%q) = %q, want %q", sym, got, want[0])
		}
		if want[0] != "" {
			if got := symbolContainer(sym); got != want[1] {
				t.Errorf("symbolContainer(%q) = %q, want %q", sym, got, want[1])
			}
		}
	}
	if symbolWithoutVersion(symServe) != symbolWithoutVersion(symServeOld) {
		t.Fatal("version-insensitive keys differ")
	}
}

func TestSCIPPreciseNavigationAcrossRepos(t *testing.T) {
	root := testRepo(t)
	e := newEngine(t)
	ctx := context.Background()
	idx := encIndex(fileURI(root),
		encDoc("server/server.go", []occ{
			{sym: symServer, line: 3, c1: 5, c2: 11, roles: RoleDefinition},
			{sym: symServe, line: 8, c1: 18, c2: 23, roles: RoleDefinition, typed: true},
		}, encInfo(symServe, "Serve starts the server."), encInfo(symServer, "Server answers requests.")),
		encDoc("cmd/main.go", []occ{
			{sym: symMain, line: 4, c1: 5, c2: 9, roles: RoleDefinition, enc: []int32{4, 0, 7, 1}},
			{sym: symServer, line: 5, c1: 15, c2: 21},
			{sym: symServe, line: 6, c1: 7, c2: 12, roles: RoleReadAccess},
			{sym: symHelper, line: 9, c1: 5, c2: 11, roles: RoleDefinition},
			{sym: symServe, line: 12, c1: 5, c2: 10},
		}),
	)
	scipPath := filepath.Join(root, "index.scip")
	if err := os.WriteFile(scipPath, idx, 0o644); err != nil {
		t.Fatal(err)
	}
	// Indexing picks up index.scip automatically.
	stats, err := e.Index(ctx, IndexOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.SCIP) != 1 {
		t.Fatalf("index.scip not ingested: %+v", stats)
	}
	nav, _ := e.Nav(ctx, root)
	if nav == nil || len(nav.Occurrences) != 7 || nav.Tools[0] != "scip-go 0.2.10" {
		t.Fatalf("nav: %+v", nav)
	}

	defs, err := e.Definitions(ctx, NavOptions{Workspace: root, Symbol: "Server.Serve"})
	if err != nil {
		t.Fatal(err)
	}
	if defs.Mode != "scip" || len(defs.Locations) != 1 || defs.Locations[0].Line != 9 || !defs.Locations[0].Precise || defs.Locations[0].Docs != "Serve starts the server." {
		t.Fatalf("scip definitions: %+v", defs)
	}
	// Go to definition from a use site.
	defs, err = e.Definitions(ctx, NavOptions{Workspace: root, Symbol: "cmd/main.go:7:8"})
	if err != nil || len(defs.Locations) != 1 || defs.Locations[0].Path != "server/server.go" {
		t.Fatalf("definition from position: %v %+v", err, defs)
	}

	// A second repository that calls Serve at an older version.
	other := t.TempDir()
	run(t, other, "init", "-q", "-b", "main")
	write(t, other, "client/client.go", "package client\n\nimport \"example.com/m/server\"\n\nfunc Dial() {\n\tvar s server.Server\n\ts.Serve(\":1\")\n}\n")
	otherIdx := encIndex(fileURI(other), encDoc("client/client.go", []occ{
		{sym: "scip-go gomod example.com/client v0.1.0 `example.com/client/client`/Dial().", line: 4, c1: 5, c2: 9, roles: RoleDefinition},
		{sym: symServeOld, line: 6, c1: 3, c2: 8},
	}))
	otherScip := filepath.Join(t.TempDir(), "client.scip")
	if err := os.WriteFile(otherScip, otherIdx, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Index(ctx, IndexOptions{Root: other, Name: "client"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.IngestSCIP(ctx, other, []string{otherScip}); err != nil {
		t.Fatal(err)
	}

	refs, err := e.References(ctx, NavOptions{Workspace: root, Symbol: "Server.Serve"})
	if err != nil {
		t.Fatal(err)
	}
	if refs.Mode != "scip" || len(refs.Locations) != 3 {
		t.Fatalf("scip references: %+v", refs)
	}
	callers, err := e.Callers(ctx, NavOptions{Workspace: root, Symbol: "Server.Serve"})
	if err != nil {
		t.Fatal(err)
	}
	byCaller := map[string]string{}
	for _, l := range callers.Locations {
		byCaller[l.Caller] = l.Repo + ":" + l.Path
	}
	if byCaller["main"] == "" || byCaller["helper"] == "" || byCaller["Dial"] != "client:client/client.go" {
		t.Fatalf("cross-repo callers: %+v", callers.Locations)
	}
}

func TestParseSCIPRejectsGarbage(t *testing.T) {
	if _, err := ParseSCIP([]byte{0x0a, 0xff, 0xff}); err == nil {
		t.Fatal("want error for truncated message")
	}
	n, err := ParseSCIP(nil)
	if err != nil || len(n.Occurrences) != 0 {
		t.Fatalf("empty index: %v %+v", err, n)
	}
}

func TestDetectSCIPIndexers(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module x\n")
	write(t, root, "package.json", "{}")
	got := DetectSCIPIndexers(root)
	if len(got) != 2 || got[0].Binary != "scip-go" || got[1].Binary != "scip-typescript" {
		t.Fatalf("indexers: %+v", got)
	}
}

// SCIP numbers locals per document: "local 0" in two files are two symbols.
func TestSCIPLocalsAreScopedToTheirDocument(t *testing.T) {
	idx := encIndex("",
		encDoc("a.go", []occ{
			{sym: "local 0", line: 1, c1: 1, c2: 2, roles: RoleDefinition},
			{sym: "local 0", line: 2, c1: 1, c2: 2},
		}, encInfo("local 0", "")),
		encDoc("b.go", []occ{
			{sym: "local 0", line: 5, c1: 1, c2: 2, roles: RoleDefinition},
		}),
	)
	n, err := ParseSCIP(idx)
	if err != nil {
		t.Fatal(err)
	}
	n.build()
	if got := len(n.bySymbol["local 0 a.go"]); got != 2 {
		t.Fatalf("a.go local: %d occurrences, want 2 (%+v)", got, n.Occurrences)
	}
	if got := len(n.bySymbol["local 0 b.go"]); got != 1 {
		t.Fatalf("b.go local: %d occurrences, want 1", got)
	}
	if _, ok := n.Symbols["local 0 a.go"]; !ok {
		t.Fatalf("symbol info not scoped: %v", n.Symbols)
	}
	if sym := n.symbolAt("b.go", 6, 2); sym != "local 0 b.go" {
		t.Fatalf("symbolAt = %q", sym)
	}
}
