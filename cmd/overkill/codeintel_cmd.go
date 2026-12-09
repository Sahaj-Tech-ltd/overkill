package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/codeintel"
	"github.com/Sahaj-Tech-ltd/overkill/internal/featuremap"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// `overkill index` and `overkill search`: the code plane (internal/codeintel)
// from the command line. Every command takes --json for scripts and the
// desktop's "Code search & docs" panel.

func codeintelEngine() (*codeintel.Engine, error) { return codeintel.Shared() }

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func workspaceFlag(cmd *cobra.Command) (string, error) {
	ws, _ := cmd.Flags().GetString("workspace")
	if ws == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		ws = wd
	}
	return filepath.Abs(ws)
}

var indexCmd = &cobra.Command{
	Use:   "index [path]",
	Short: "Build or update the code search index for a repository",
	Long: `Builds a trigram index of a repository (default: the current folder's git
repository): every text file's content with positional trigrams, plus the
definitions in Go, JS/TS, Python, Rust and Java files, so searches rank
definitions above plain matches. Reindexing is incremental: unchanged files
are reused. Files listed in .overkill/codeintel-ignore or .sourcegraph/ignore
(gitignore syntax) are left out, along with vendored trees and lock files.

--branch adds git branches, tags or commits to the same index; files that are
identical across branches are stored once. index.scip at the root and
.overkill/scip/*.scip are ingested automatically for precise navigation.

Examples:
  overkill index
  overkill index --branch main --branch release-1.2 ../other-repo
  overkill index status
  overkill index scip build/index.scip
  overkill index watch`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		root := "."
		if len(args) == 1 {
			root = args[0]
		}
		name, _ := cmd.Flags().GetString("name")
		branches, _ := cmd.Flags().GetStringArray("branch")
		force, _ := cmd.Flags().GetBool("force")
		asJSON, _ := cmd.Flags().GetBool("json")
		runSCIP, _ := cmd.Flags().GetBool("run-scip")
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		opts := codeintel.IndexOptions{Root: root, Name: name, Force: force}
		if cmd.Flags().Changed("branch") {
			opts.Branches = branches
			if len(branches) == 1 && branches[0] == "" {
				opts.Branches = []string{}
			}
		}
		stats, err := e.Index(cmd.Context(), opts)
		if err != nil {
			return err
		}
		var indexers []codeintel.SCIPIndexer
		if runSCIP {
			ix, nav, err := e.RunSCIPIndexers(cmd.Context(), stats.Root)
			if err != nil {
				return err
			}
			indexers = ix
			if nav != nil {
				stats.SCIP = nav.Sources
			}
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), map[string]any{"index": stats, "scip_indexers": indexers})
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Indexed %s (%s): %d files, %s, %d symbols in %d ms (%d reused, %d read)\n",
			stats.Name, stats.Root, stats.Files, humanBytes(stats.Bytes), stats.Symbols, stats.BuildMS, stats.Reused, stats.Read)
		if len(stats.Branches) > 1 {
			fmt.Fprintf(out, "Branches: %s\n", strings.Join(stats.Branches, ", "))
		}
		for _, f := range stats.SCIP {
			fmt.Fprintf(out, "Ingested SCIP: %s\n", f)
		}
		for _, ix := range indexers {
			if !ix.Found {
				fmt.Fprintf(out, "SCIP indexer for %s not installed: %s (precise navigation falls back to search)\n", ix.Language, ix.Binary)
			}
		}
		return nil
	},
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

var indexStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "List registered repositories and their index state",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		stale, _ := cmd.Flags().GetBool("stale")
		asJSON, _ := cmd.Flags().GetBool("json")
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		st, err := e.Status(cmd.Context(), stale)
		if err != nil {
			return err
		}
		if asJSON {
			if st == nil {
				st = []codeintel.RepoStatus{}
			}
			return printJSON(cmd.OutOrStdout(), map[string]any{"dir": e.Dir, "repos": st})
		}
		out := cmd.OutOrStdout()
		if len(st) == 0 {
			fmt.Fprintln(out, "No repositories indexed yet. Run `overkill index` in a repository.")
			return nil
		}
		for _, r := range st {
			state := "not indexed"
			if r.Indexed {
				state = fmt.Sprintf("%d files, %s, %d symbols, built %s", r.Files, humanBytes(r.Bytes), r.Symbols, r.Built.Local().Format("2006-01-02 15:04"))
				if r.Stale != nil && *r.Stale {
					state += " (stale)"
				}
			}
			fmt.Fprintf(out, "%-20s %s\n    %s\n", r.Name, r.Root, state)
			if len(r.Branches) > 1 {
				fmt.Fprintf(out, "    branches: %s\n", strings.Join(r.Branches, ", "))
			}
			if r.SCIP != nil {
				fmt.Fprintf(out, "    scip: %d occurrences from %s\n", r.SCIP.Occurrences, strings.Join(r.SCIP.Tools, ", "))
			}
		}
		return nil
	},
}

var indexAddCmd = &cobra.Command{
	Use:   "add <path>",
	Short: "Register another repository (for cross-repo search and callers) and index it",
	Args:  cobra.ExactArgs(1),
	RunE:  func(cmd *cobra.Command, args []string) error { return indexCmd.RunE(cmd, args) },
}

var indexRemoveCmd = &cobra.Command{
	Use:   "rm <name|path>",
	Short: "Unregister a repository and delete its index",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		target := args[0]
		if abs, err := filepath.Abs(target); err == nil {
			if _, statErr := os.Stat(abs); statErr == nil {
				if root, err := codeintel.NormalizeRoot(cmd.Context(), abs); err == nil {
					target = root
				}
			}
		}
		if err := e.RemoveRepo(target); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Removed %s\n", args[0])
		return nil
	},
}

var indexSCIPCmd = &cobra.Command{
	Use:   "scip [file.scip...]",
	Short: "Ingest SCIP indexes for precise go-to-definition, references and callers",
	Long: `Reads .scip files produced by the scip-* indexers (scip-go, scip-typescript,
scip-python, scip-java, rust-analyzer scip) into the repository's navigation
data. With no files, runs whichever of those indexers are installed for the
repository and ingests what they write to .overkill/scip/. Nothing is
downloaded: indexers that are not installed are listed.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		repo, _ := cmd.Flags().GetString("repo")
		asJSON, _ := cmd.Flags().GetBool("json")
		if repo == "" {
			repo = "."
		}
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if len(args) == 0 {
			indexers, nav, err := e.RunSCIPIndexers(cmd.Context(), repo)
			if err != nil {
				return err
			}
			if asJSON {
				res := map[string]any{"indexers": indexers}
				if nav != nil {
					res["occurrences"], res["symbols"], res["sources"] = len(nav.Occurrences), len(nav.Symbols), nav.Sources
				}
				return printJSON(out, res)
			}
			if len(indexers) == 0 {
				fmt.Fprintln(out, "No SCIP indexer applies to this repository (looked for go.mod, package.json, tsconfig.json, pyproject.toml, Cargo.toml, pom.xml).")
			}
			for _, ix := range indexers {
				state := "not installed"
				if ix.Found {
					state = "ran"
				}
				fmt.Fprintf(out, "%-11s %-16s %s\n", ix.Language, ix.Binary, state)
			}
			if nav != nil {
				fmt.Fprintf(out, "Ingested %d occurrences, %d symbols\n", len(nav.Occurrences), len(nav.Symbols))
			}
			return nil
		}
		nav, err := e.IngestSCIP(cmd.Context(), repo, args)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(out, map[string]any{"sources": nav.Sources, "tools": nav.Tools, "occurrences": len(nav.Occurrences), "symbols": len(nav.Symbols)})
		}
		fmt.Fprintf(out, "Ingested %d occurrences and %d symbols from %s (%s)\n", len(nav.Occurrences), len(nav.Symbols), strings.Join(args, ", "), strings.Join(nav.Tools, ", "))
		return nil
	},
}

var indexWatchCmd = &cobra.Command{
	Use:   "watch [path...]",
	Short: "Keep indexes current in the background (incremental reindex on change)",
	Long: `Watches the given repositories (default: the current one; --all for every
registered repository) and reindexes incrementally a moment after files
change or a branch moves. Runs until interrupted.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		all, _ := cmd.Flags().GetBool("all")
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		roots := args
		if all {
			repos, err := e.Repos()
			if err != nil {
				return err
			}
			for _, r := range repos {
				roots = append(roots, r.Root)
			}
		}
		if len(roots) == 0 {
			roots = []string{"."}
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Watching %d repositor%s. Ctrl+C to stop.\n", len(roots), map[bool]string{true: "y", false: "ies"}[len(roots) == 1])
		return e.Watch(ctx, codeintel.WatchOptions{Roots: roots, OnIndex: func(s *codeintel.IndexStats, err error) {
			if err != nil {
				fmt.Fprintf(out, "%s reindex failed: %v\n", time.Now().Format("15:04:05"), err)
				return
			}
			fmt.Fprintf(out, "%s reindexed %s: %d files (%d read) in %d ms\n", time.Now().Format("15:04:05"), s.Name, s.Files, s.Read, s.BuildMS)
		}})
	},
}

var searchCmd = &cobra.Command{
	Use:   "search <query...>",
	Short: "Search code with the trigram index (Sourcegraph-style query syntax)",
	Long: `Searches the current repository's index (built on first use, refreshed
when files change). Definitions rank above plain matches.

Query syntax: literal text (smart case), /regexp/, file:<re>, -file:<re>,
lang:<go|typescript|…>, repo:<name> (other registered repositories),
branch:<indexed branch>, rev:<commit to scan unindexed>, case:yes|no,
type:symbol (definitions only), type:file (paths only).

Navigation subcommands: symbol, refs, callers, slice, blast, feature.

Examples:
  overkill search NewRegistry
  overkill search 'lang:go file:internal/api /func \w+Handler\(/'
  overkill search --all 'repo:. type:symbol Engine'
  overkill search symbol Server.Serve
  overkill search callers internal/api/server.go:120:6`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ws, err := workspaceFlag(cmd)
		if err != nil {
			return err
		}
		maxN, _ := cmd.Flags().GetInt("max")
		ctxLines, _ := cmd.Flags().GetInt("context")
		all, _ := cmd.Flags().GetBool("all")
		asJSON, _ := cmd.Flags().GetBool("json")
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		res, err := e.Search(cmd.Context(), ws, codeintel.SearchOptions{Query: strings.Join(args, " "), Max: maxN, ContextLines: ctxLines, AllRepos: all})
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), res)
		}
		fmt.Fprint(cmd.OutOrStdout(), tools.FormatSearch(res))
		return nil
	},
}

func navCommand(use, short string, run func(*codeintel.Engine) func(cmd *cobra.Command, opts codeintel.NavOptions) (*codeintel.NavResult, error), callers bool) *cobra.Command {
	c := &cobra.Command{
		Use:   use + " <symbol|path:line[:col]>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := workspaceFlag(cmd)
			if err != nil {
				return err
			}
			maxN, _ := cmd.Flags().GetInt("max")
			kind, _ := cmd.Flags().GetString("kind")
			all, _ := cmd.Flags().GetBool("all")
			asJSON, _ := cmd.Flags().GetBool("json")
			e, err := codeintelEngine()
			if err != nil {
				return err
			}
			res, err := run(e)(cmd, codeintel.NavOptions{Workspace: ws, Symbol: args[0], Kind: kind, Max: maxN, AllRepos: all})
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(cmd.OutOrStdout(), res)
			}
			fmt.Fprint(cmd.OutOrStdout(), tools.FormatNav(res, callers))
			return nil
		},
	}
	c.Flags().Int("max", 100, "Locations to return")
	c.Flags().String("kind", "", "Only definitions of this kind (symbol only)")
	c.Flags().Bool("all", false, "Look for definitions in every registered repository")
	return c
}

var searchSliceCmd = &cobra.Command{
	Use:   "slice <path|symbol> [start] [end]",
	Short: "Print numbered lines of a file, or a definition's body",
	Args:  cobra.RangeArgs(1, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		ws, err := workspaceFlag(cmd)
		if err != nil {
			return err
		}
		rev, _ := cmd.Flags().GetString("rev")
		repo, _ := cmd.Flags().GetString("repo")
		asJSON, _ := cmd.Flags().GetBool("json")
		opts := codeintel.SliceOptions{Workspace: ws, Repo: repo, Rev: rev, Path: args[0]}
		if len(args) > 1 {
			opts.Start, _ = strconv.Atoi(args[1])
		}
		if len(args) > 2 {
			opts.End, _ = strconv.Atoi(args[2])
		}
		root, _ := codeintel.NormalizeRoot(cmd.Context(), ws)
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(args[0]))); err != nil && rev == "" && !strings.ContainsAny(args[0], `/\`) {
			opts.Path, opts.Symbol = "", args[0]
		}
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		sl, err := e.ReadSlice(cmd.Context(), opts)
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(cmd.OutOrStdout(), sl)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s lines %d-%d of %d\n%s", sl.Path, sl.Start, sl.End, sl.Total, sl.Text)
		return nil
	},
}

var searchBlastCmd = &cobra.Command{
	Use:   "blast [symbol...]",
	Short: "Blast radius: call sites of symbols, of the symbols a plan mentions, or of a file's changed definitions",
	Long: `With symbols, lists each one's call sites across every registered repository.
--plan <file> (or - for stdin) finds the workspace symbols a plan names and
lists their callers. --edited <file> compares that file's definitions with
the index and lists references to changed or removed definitions in files
not named by --exclude.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		ws, err := workspaceFlag(cmd)
		if err != nil {
			return err
		}
		planFile, _ := cmd.Flags().GetString("plan")
		edited, _ := cmd.Flags().GetString("edited")
		exclude, _ := cmd.Flags().GetStringArray("exclude")
		maxN, _ := cmd.Flags().GetInt("max")
		asJSON, _ := cmd.Flags().GetBool("json")
		e, err := codeintelEngine()
		if err != nil {
			return err
		}
		var entries []codeintel.BlastEntry
		header := "Call sites:"
		switch {
		case planFile != "":
			var data []byte
			if planFile == "-" {
				data, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), 1<<20))
			} else {
				data, err = os.ReadFile(planFile)
			}
			if err != nil {
				return err
			}
			entries, err = e.PlanBlastRadius(cmd.Context(), ws, string(data), 10, maxN)
			header = "Symbols this plan touches and their call sites:"
		case edited != "":
			entries, err = e.EditBlastRadius(cmd.Context(), ws, edited, exclude, maxN)
			header = "Changed definitions with references in other files:"
		default:
			if len(args) == 0 {
				return fmt.Errorf("give symbols, --plan or --edited")
			}
			entries, err = e.PlanBlastRadius(cmd.Context(), ws, "`"+strings.Join(args, "` `")+"`", len(args), maxN)
		}
		if err != nil {
			return err
		}
		if asJSON {
			if entries == nil {
				entries = []codeintel.BlastEntry{}
			}
			return printJSON(cmd.OutOrStdout(), entries)
		}
		text := codeintel.FormatBlast(entries, header)
		if text == "" {
			text = "Nothing found.\n"
		}
		fmt.Fprint(cmd.OutOrStdout(), text)
		return nil
	},
}

var searchFeatureCmd = &cobra.Command{
	Use:   "feature <symbol|file:line|node-id|feature-id>",
	Short: "Which feature(s) own a symbol, their chain to the UI and ?? status (from docs/featuremap)",
	Long: `Answers from the repository's feature map (docs/featuremap/chains.json and
members.json, written by node tools/featuremap/run.mjs): the features that own
the symbol, most specific first, each with its ui_status and best chain from
code to a UI element, or where the chain search stopped (??). A feature id
prints that feature. Read-only.

Examples:
  overkill search feature LLMRewriter.Rewrite
  overkill search feature internal/rewriter/llm_rewriter.go:43
  overkill search feature prompt-rewriter`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ws, err := workspaceFlag(cmd)
		if err != nil {
			return err
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		out := cmd.OutOrStdout()
		m, res, err := tools.FeatureLookupResult(cmd.Context(), ws, args[0])
		if errors.Is(err, featuremap.ErrNoMap) {
			if asJSON {
				return printJSON(out, map[string]any{"query": args[0], "error": featuremap.ErrNoMap.Error()})
			}
			fmt.Fprint(out, tools.NoFeatureMapText)
			return nil
		}
		if err != nil {
			return err
		}
		if asJSON {
			return printJSON(out, res)
		}
		fmt.Fprint(out, m.Format(res))
		return nil
	},
}

func init() {
	indexCmd.Flags().String("name", "", "Name for the repository (default: folder name)")
	indexCmd.Flags().StringArray("branch", nil, "Also index this git branch, tag or commit (repeatable; --branch '' clears)")
	indexCmd.Flags().Bool("force", false, "Rebuild from scratch instead of reusing unchanged files")
	indexCmd.Flags().Bool("run-scip", false, "Also run installed scip-* indexers and ingest their output")
	indexCmd.PersistentFlags().Bool("json", false, "Print JSON")
	indexAddCmd.Flags().AddFlagSet(indexCmd.LocalNonPersistentFlags())
	indexStatusCmd.Flags().Bool("stale", false, "Check each index against the files on disk")
	indexSCIPCmd.Flags().String("repo", "", "Repository the index belongs to (default: current folder)")
	indexWatchCmd.Flags().Bool("all", false, "Watch every registered repository")
	indexCmd.AddCommand(indexStatusCmd, indexAddCmd, indexRemoveCmd, indexSCIPCmd, indexWatchCmd, indexHookCmd)
	rootCmd.AddCommand(indexCmd)

	searchCmd.PersistentFlags().String("workspace", "", "Repository to search (default: current folder)")
	searchCmd.PersistentFlags().Bool("json", false, "Print JSON")
	searchCmd.Flags().Int("max", 50, "Matches to return")
	searchCmd.Flags().Int("context", 0, "Lines of context around each match (0-5)")
	searchCmd.Flags().Bool("all", false, "Search every registered repository")
	searchSliceCmd.Flags().String("rev", "", "Read at this git revision")
	searchSliceCmd.Flags().String("repo", "", "Registered repository name")
	searchBlastCmd.Flags().String("plan", "", "Plan text file (- for stdin)")
	searchBlastCmd.Flags().String("edited", "", "Edited file to compare with the index")
	searchBlastCmd.Flags().StringArray("exclude", nil, "Files already edited (their references are not reported)")
	searchBlastCmd.Flags().Int("max", 12, "Call sites shown per symbol")
	searchCmd.AddCommand(
		navCommand("symbol", "Go to definition (SCIP when ingested, else the index's symbol table)", func(e *codeintel.Engine) func(*cobra.Command, codeintel.NavOptions) (*codeintel.NavResult, error) {
			return func(cmd *cobra.Command, o codeintel.NavOptions) (*codeintel.NavResult, error) {
				return e.Definitions(cmd.Context(), o)
			}
		}, false),
		navCommand("refs", "Find references across every registered repository", func(e *codeintel.Engine) func(*cobra.Command, codeintel.NavOptions) (*codeintel.NavResult, error) {
			return func(cmd *cobra.Command, o codeintel.NavOptions) (*codeintel.NavResult, error) {
				return e.References(cmd.Context(), o)
			}
		}, false),
		navCommand("callers", "Call sites grouped by the function that contains them (blast radius)", func(e *codeintel.Engine) func(*cobra.Command, codeintel.NavOptions) (*codeintel.NavResult, error) {
			return func(cmd *cobra.Command, o codeintel.NavOptions) (*codeintel.NavResult, error) {
				return e.Callers(cmd.Context(), o)
			}
		}, true),
		searchSliceCmd, searchBlastCmd, searchFeatureCmd,
	)
	rootCmd.AddCommand(searchCmd)
}
