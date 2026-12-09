package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Sahaj-Tech-ltd/overkill/internal/codeintel"
	"github.com/Sahaj-Tech-ltd/overkill/internal/docsctx"
	"github.com/Sahaj-Tech-ltd/overkill/internal/docsllm"
)

// NewCodeIntelTools returns the code and docs retrieval tools for the
// workspace at root: code_search, symbol_lookup, find_references,
// find_callers, read_file_slice, resolve_library_id, query_docs and
// feature_lookup. They share the process-wide code index (internal/codeintel),
// a per-workspace docs store (internal/docsctx) and the workspace's feature
// map (internal/featuremap, feature_lookup.go). All are read-only.
func NewCodeIntelTools(root string) []Tool {
	b := &codeIntelBase{root: root}
	return []Tool{
		&codeSearchTool{b}, &symbolLookupTool{b}, &findReferencesTool{b}, &findCallersTool{b}, &readFileSliceTool{b},
		&resolveLibraryTool{b}, &queryDocsTool{b}, &featureLookupTool{b},
	}
}

type codeIntelBase struct {
	root string

	docsOnce sync.Once
	docs     *docsctx.Store
	docsErr  error
}

func (b *codeIntelBase) engine() (*codeintel.Engine, error) {
	if strings.TrimSpace(b.root) == "" {
		return nil, fmt.Errorf("no workspace")
	}
	return codeintel.Shared()
}

func (b *codeIntelBase) docStore() (*docsctx.Store, error) {
	b.docsOnce.Do(func() {
		if strings.TrimSpace(b.root) == "" {
			b.docsErr = fmt.Errorf("no workspace")
			return
		}
		cache := ""
		if dir, err := codeintel.DefaultDir(); err == nil {
			cache = filepath.Join(dir, "docs")
		}
		enricher, embedder := docsllm.FromEnv()
		b.docs, b.docsErr = docsctx.Open(docsctx.Options{Root: b.root, CacheDir: cache, IncludeDeps: true, Enricher: enricher, Embedder: embedder})
	})
	return b.docs, b.docsErr
}

// Read-only retrieval: safe to run alongside other tools and to cancel.
func (b *codeIntelBase) IsConcurrencySafe(json.RawMessage) bool { return true }
func (b *codeIntelBase) InterruptBehavior() InterruptBehavior   { return InterruptCancel }

func decodeInput(name string, input json.RawMessage, v any) error {
	if len(input) == 0 || string(input) == "null" {
		return nil
	}
	if err := json.Unmarshal(input, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func textResult(s string) (json.RawMessage, error) { return json.Marshal(s) }

// ── code_search ────────────────────────────────────────────────────────

type codeSearchTool struct{ *codeIntelBase }

func (t *codeSearchTool) Name() string { return "code_search" }

func (t *codeSearchTool) Description() string {
	return "Indexed code search over the workspace (and other registered repositories with repo:), much faster and better ranked than grep: definitions rank above plain mentions, generated and test files rank lower, vendored code is excluded. Query syntax: literal text (smart case), /regexp/, and filters file:<regexp> -file:<regexp> lang:go repo:<name> branch:<indexed branch> rev:<commit or branch to scan unindexed> case:yes type:symbol (definitions only) type:file (paths only). The index updates itself when files change. Returns file:line matches with the enclosing definition marked."
}

func (t *codeSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"query":{"type":"string","maxLength":2000,"description":"Search query, e.g. 'NewRegistry', 'file:internal/api lang:go /func \\w+Handler/', 'type:symbol Engine'."},` +
		`"max":{"type":"integer","minimum":1,"maximum":200,"description":"Matches to return (default 30)."},` +
		`"context_lines":{"type":"integer","minimum":0,"maximum":5,"description":"Lines of context around each match (default 0)."},` +
		`"all_repos":{"type":"boolean","description":"Search every registered repository, not only the workspace."}` +
		`},"required":["query"],"additionalProperties":false}`)
}

func (t *codeSearchTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Query        string `json:"query"`
		Max          int    `json:"max"`
		ContextLines int    `json:"context_lines"`
		AllRepos     bool   `json:"all_repos"`
	}
	if err := decodeInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	if in.Max == 0 {
		in.Max = 30
	}
	e, err := t.engine()
	if err != nil {
		return nil, err
	}
	res, err := e.Search(ctx, t.root, codeintel.SearchOptions{Query: in.Query, Max: min(in.Max, 200), ContextLines: in.ContextLines, AllRepos: in.AllRepos})
	if err != nil {
		return nil, fmt.Errorf("code_search: %w", err)
	}
	return textResult(FormatSearch(res))
}

// FormatSearch renders search results compactly for a model.
func FormatSearch(res *codeintel.SearchResult) string {
	var b strings.Builder
	how := "indexed"
	if !res.Indexed {
		how = "unindexed scan"
	}
	more := ""
	if res.Truncated {
		more = ", more not shown"
	}
	fmt.Fprintf(&b, "%d match(es) in %d file(s) (%s, %d ms%s)\n", len(res.Matches), res.Files, how, res.DurationMS, more)
	multiRepo := len(res.Repos) > 1
	for _, m := range res.Matches {
		loc := m.Path
		if multiRepo {
			loc = m.Repo + ":" + loc
		}
		if m.Line == 0 {
			fmt.Fprintf(&b, "%s  (path match)\n", loc)
			continue
		}
		tag := ""
		if m.Symbol != nil {
			tag = fmt.Sprintf("  [def %s %s]", m.Symbol.Kind, m.Symbol.FullName())
		}
		if len(m.Branches) > 0 {
			tag += "  {" + strings.Join(m.Branches, ",") + "}"
		}
		for i, l := range m.Before {
			fmt.Fprintf(&b, "%s-%d-  %s\n", loc, m.Line-len(m.Before)+i, l)
		}
		fmt.Fprintf(&b, "%s:%d%s  %s\n", loc, m.Line, tag, strings.TrimSpace(m.Text))
		for i, l := range m.After {
			fmt.Fprintf(&b, "%s-%d-  %s\n", loc, m.Line+1+i, l)
		}
	}
	return b.String()
}

// ── symbol_lookup / find_references / find_callers ────────────────────

var navSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"symbol":{"type":"string","maxLength":1000,"description":"A name (Serve), a qualified name (Server.Serve), a full SCIP symbol, or a position path:line[:col] to resolve the identifier there."},` +
	`"kind":{"type":"string","maxLength":32,"description":"Only definitions of this kind (func, method, type, struct, interface, class, const, var). symbol_lookup only."},` +
	`"max":{"type":"integer","minimum":1,"maximum":500,"description":"Locations to return (default 50)."},` +
	`"all_repos":{"type":"boolean","description":"symbol_lookup: look in every registered repository (references and callers always do)."}` +
	`},"required":["symbol"],"additionalProperties":false}`)

type navInput struct {
	Symbol   string `json:"symbol"`
	Kind     string `json:"kind"`
	Max      int    `json:"max"`
	AllRepos bool   `json:"all_repos"`
}

func (b *codeIntelBase) nav(ctx context.Context, name string, input json.RawMessage, fn func(*codeintel.Engine, context.Context, codeintel.NavOptions) (*codeintel.NavResult, error), callers bool) (json.RawMessage, error) {
	var in navInput
	if err := decodeInput(name, input, &in); err != nil {
		return nil, err
	}
	if in.Max == 0 {
		in.Max = 50
	}
	e, err := b.engine()
	if err != nil {
		return nil, err
	}
	res, err := fn(e, ctx, codeintel.NavOptions{Workspace: b.root, Symbol: in.Symbol, Kind: in.Kind, Max: in.Max, AllRepos: in.AllRepos})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return textResult(FormatNav(res, callers))
}

// FormatNav renders navigation results; with callers set, call sites are
// grouped under the definition that contains them.
func FormatNav(res *codeintel.NavResult, callers bool) string {
	var b strings.Builder
	precision := map[string]string{"scip": "precise (SCIP)", "search": "search-based", "scip+search": "precise (SCIP) where indexed, search-based elsewhere"}[res.Mode]
	more := ""
	if res.Truncated {
		more = ", more not shown"
	}
	fmt.Fprintf(&b, "%s: %d location(s), %s%s\n", res.Name, len(res.Locations), precision, more)
	if res.Note != "" {
		fmt.Fprintf(&b, "note: %s\n", res.Note)
	}
	if callers {
		type group struct {
			key  string
			locs []codeintel.Location
		}
		var groups []*group
		index := map[string]*group{}
		for _, l := range res.Locations {
			caller := l.Caller
			if caller == "" {
				caller = "(top level)"
			}
			key := l.Repo + ":" + l.Path + " " + caller
			g := index[key]
			if g == nil {
				g = &group{key: key}
				index[key] = g
				groups = append(groups, g)
			}
			g.locs = append(g.locs, l)
		}
		fmt.Fprintf(&b, "%d caller(s):\n", len(groups))
		for _, g := range groups {
			fmt.Fprintf(&b, "%s\n", g.key)
			for _, l := range g.locs {
				fmt.Fprintf(&b, "    %d: %s\n", l.Line, clipText(l.Text, 160))
			}
		}
		return b.String()
	}
	for _, l := range res.Locations {
		extra := ""
		if l.Kind != "" {
			extra = " " + l.Kind
		}
		if l.Role != "" && l.Role != "reference" {
			extra += " (" + l.Role + ")"
		}
		fmt.Fprintf(&b, "%s:%s:%d%s  %s\n", l.Repo, l.Path, l.Line, extra, clipText(firstNonEmpty(l.Sig, l.Text), 200))
		if l.Docs != "" {
			fmt.Fprintf(&b, "    %s\n", clipText(strings.ReplaceAll(l.Docs, "\n", " "), 300))
		}
	}
	return b.String()
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func clipText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

type symbolLookupTool struct{ *codeIntelBase }

func (t *symbolLookupTool) Name() string { return "symbol_lookup" }
func (t *symbolLookupTool) Description() string {
	return "Go to definition: where a function, method, type, class or constant is defined, with its signature (and docs when a SCIP index exists). Accepts Name, Type.Method, or path:line:col of a use site. Uses SCIP indexes when present (precise), otherwise the symbol table of the code index."
}
func (t *symbolLookupTool) Schema() json.RawMessage { return navSchema }
func (t *symbolLookupTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	return t.nav(ctx, t.Name(), input, (*codeintel.Engine).Definitions, false)
}

type findReferencesTool struct{ *codeIntelBase }

func (t *findReferencesTool) Name() string { return "find_references" }
func (t *findReferencesTool) Description() string {
	return "Find every use of a symbol across the workspace and all registered repositories (cross-repo). Precise with a SCIP index, otherwise whole-word matches of the name minus its definitions and comments. Accepts Name, Type.Method, a SCIP symbol, or path:line:col."
}
func (t *findReferencesTool) Schema() json.RawMessage { return navSchema }
func (t *findReferencesTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	return t.nav(ctx, t.Name(), input, (*codeintel.Engine).References, false)
}

type findCallersTool struct{ *codeIntelBase }

func (t *findCallersTool) Name() string { return "find_callers" }
func (t *findCallersTool) Description() string {
	return "Blast radius of changing a symbol: its call sites across every registered repository, grouped by the function or method that contains each call. Use before changing a signature or behaviour, and after edits to find callers you have not updated."
}
func (t *findCallersTool) Schema() json.RawMessage { return navSchema }
func (t *findCallersTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	return t.nav(ctx, t.Name(), input, (*codeintel.Engine).Callers, true)
}

// ── read_file_slice ────────────────────────────────────────────────────

type readFileSliceTool struct{ *codeIntelBase }

func (t *readFileSliceTool) Name() string { return "read_file_slice" }
func (t *readFileSliceTool) Description() string {
	return "Read numbered lines of a file in the workspace or a registered repository (at most 600 lines), optionally at a git revision. Give symbol instead of path to read that definition's whole body. Lists the definitions inside the slice."
}
func (t *readFileSliceTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"path":{"type":"string","maxLength":4096,"description":"Repository-relative path."},` +
		`"start":{"type":"integer","minimum":1,"description":"First line (default 1)."},` +
		`"end":{"type":"integer","minimum":1,"description":"Last line, inclusive (default start+149)."},` +
		`"rev":{"type":"string","maxLength":200,"description":"Git revision to read instead of the file on disk."},` +
		`"repo":{"type":"string","maxLength":200,"description":"Registered repository name (default: the workspace)."},` +
		`"symbol":{"type":"string","maxLength":500,"description":"Read this definition's body instead of a path/range, e.g. Server.Serve."}` +
		`},"additionalProperties":false}`)
}
func (t *readFileSliceTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Path, Rev, Repo, Symbol string
		Start, End              int
	}
	if err := decodeInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	if in.Path == "" && in.Symbol == "" {
		return nil, fmt.Errorf("read_file_slice: give path or symbol")
	}
	e, err := t.engine()
	if err != nil {
		return nil, err
	}
	sl, err := e.ReadSlice(ctx, codeintel.SliceOptions{Workspace: t.root, Repo: in.Repo, Path: in.Path, Start: in.Start, End: in.End, Rev: in.Rev, Symbol: in.Symbol})
	if err != nil {
		return nil, fmt.Errorf("read_file_slice: %w", err)
	}
	var b strings.Builder
	at := ""
	if sl.Rev != "" {
		at = " @" + sl.Rev
	}
	fmt.Fprintf(&b, "%s%s lines %d-%d of %d\n", sl.Path, at, sl.Start, sl.End, sl.Total)
	b.WriteString(sl.Text)
	if len(sl.Symbols) > 0 {
		b.WriteString("definitions here:")
		for _, s := range sl.Symbols {
			fmt.Fprintf(&b, " %s(%s):%d", s.FullName(), s.Kind, s.Line)
		}
		b.WriteString("\n")
	}
	return textResult(b.String())
}

// ── resolve_library_id / query_docs ───────────────────────────────────

type resolveLibraryTool struct{ *codeIntelBase }

func (t *resolveLibraryTool) Name() string { return "resolve_library_id" }
func (t *resolveLibraryTool) Description() string {
	return "Find the library ID for query_docs. Searches the workspace's own docs and the docs shipped with its dependencies (Go modules, node_modules, Python site-packages), all local. Returns IDs like /local/<repo>, /go/github.com/spf13/cobra, /npm/react with versions and snippet counts. Call this first unless you already have an ID."
}
func (t *resolveLibraryTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"name":{"type":"string","maxLength":300,"description":"Library or package name, e.g. cobra, react, overkill."},` +
		`"limit":{"type":"integer","minimum":1,"maximum":50,"description":"Libraries to return (default 10)."}` +
		`},"required":["name"],"additionalProperties":false}`)
}
func (t *resolveLibraryTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Name  string `json:"name"`
		Limit int    `json:"limit"`
	}
	if err := decodeInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	store, err := t.docStore()
	if err != nil {
		return nil, fmt.Errorf("resolve_library_id: %w", err)
	}
	libs, err := store.Resolve(ctx, in.Name, in.Limit)
	if err != nil {
		return nil, fmt.Errorf("resolve_library_id: %w", err)
	}
	if len(libs) == 0 {
		return textResult(fmt.Sprintf("No local library matches %q. Only the workspace and its installed dependencies are indexed.", in.Name))
	}
	var b strings.Builder
	for _, l := range libs {
		version := l.Version
		if version == "" {
			version = "-"
		}
		fmt.Fprintf(&b, "%s  (%s, version %s", l.ID, l.Kind, version)
		if len(l.Versions) > 0 {
			fmt.Fprintf(&b, ", also %s", strings.Join(l.Versions, ", "))
		}
		if l.Snippets > 0 {
			fmt.Fprintf(&b, ", %d snippets", l.Snippets)
		}
		b.WriteString(")")
		if l.Description != "" {
			fmt.Fprintf(&b, "\n    %s", clipText(l.Description, 200))
		}
		b.WriteString("\n")
	}
	return textResult(b.String())
}

type queryDocsTool struct{ *codeIntelBase }

func (t *queryDocsTool) Name() string { return "query_docs" }
func (t *queryDocsTool) Description() string {
	return "Up-to-date documentation for a library, as ranked TITLE/DESCRIPTION/CODE snippets that favour runnable examples, cut to a token budget. Give the library_id from resolve_library_id and what you need to know. Version-aware: pass version for a previous release listed by resolve_library_id."
}
func (t *queryDocsTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"library_id":{"type":"string","maxLength":500,"description":"ID from resolve_library_id, e.g. /go/github.com/spf13/cobra."},` +
		`"query":{"type":"string","maxLength":2000,"description":"The question or topic, e.g. 'add a persistent flag'."},` +
		`"tokens":{"type":"integer","minimum":256,"maximum":50000,"description":"Answer budget in tokens (default 5000)."},` +
		`"version":{"type":"string","maxLength":200,"description":"A previous version or tag (default: the installed one)."}` +
		`},"required":["library_id","query"],"additionalProperties":false}`)
}
func (t *queryDocsTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in struct {
		LibraryID string `json:"library_id"`
		Query     string `json:"query"`
		Tokens    int    `json:"tokens"`
		Version   string `json:"version"`
	}
	if err := decodeInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	store, err := t.docStore()
	if err != nil {
		return nil, fmt.Errorf("query_docs: %w", err)
	}
	res, err := store.Query(ctx, docsctx.QueryOptions{LibraryID: in.LibraryID, Query: in.Query, Tokens: in.Tokens, Version: in.Version})
	if err != nil {
		return nil, fmt.Errorf("query_docs: %w", err)
	}
	if strings.TrimSpace(res.Text) == "" {
		return textResult(fmt.Sprintf("No documentation in %s matches %q.", in.LibraryID, in.Query))
	}
	return textResult(res.Text)
}
