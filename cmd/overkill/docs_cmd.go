package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/codeintel"
	"github.com/Sahaj-Tech-ltd/overkill/internal/docsctx"
	"github.com/Sahaj-Tech-ltd/overkill/internal/docsllm"
)

// `overkill docs`: the docs plane (internal/docsctx) from the command line.

type libraryJSON struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Versions    []string `json:"versions,omitempty"`
	Description string   `json:"description,omitempty"`
	Source      string   `json:"source"`
	Kind        string   `json:"kind"`
	Snippets    int      `json:"snippets"`
}

func toLibraryJSON(l docsctx.Library) libraryJSON {
	return libraryJSON{ID: l.ID, Name: l.Name, Version: l.Version, Versions: l.Versions, Description: l.Description, Source: l.Source, Kind: l.Kind, Snippets: l.Snippets}
}

func openDocs(cmd *cobra.Command) (*docsctx.Store, error) {
	ws, err := workspaceFlag(cmd)
	if err != nil {
		return nil, err
	}
	noDeps, _ := cmd.Flags().GetBool("no-deps")
	cache := ""
	if dir, err := codeintel.DefaultDir(); err == nil {
		cache = filepath.Join(dir, "docs")
	}
	enricher, embedder := docsllm.FromEnv()
	return docsctx.Open(docsctx.Options{Root: ws, CacheDir: cache, IncludeDeps: !noDeps, Enricher: enricher, Embedder: embedder})
}

var docsCmd = &cobra.Command{
	Use:   "docs",
	Short: "Library docs as ranked, token-budgeted snippets (Context7-style, all local)",
	Long: `Indexes documentation from the workspace (Markdown, MDX, reStructuredText,
Jupyter notebooks, OpenAPI specs, llms.txt; never source files) and from the
docs its installed dependencies ship (Go modules, node_modules, Python
site-packages). Each section becomes a TITLE / DESCRIPTION / CODE snippet;
answers are ranked toward the question and runnable examples and cut to a
token budget. A context7.json (or .overkill/docs.json) manifest picks folders,
exclusions, rules and previous versions.

Ranking is BM25 unless an embeddings endpoint is configured; descriptions are
heuristic unless an LLM is configured (see docs/code-intelligence.md).

Examples:
  overkill docs resolve cobra
  overkill docs query /go/github.com/spf13/cobra "add a persistent flag"
  overkill docs query /local/overkill "tools-mcp" --tokens 2000`,
}

var docsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the libraries that have docs",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := openDocs(cmd)
		if err != nil {
			return err
		}
		libs, err := store.Libraries(cmd.Context())
		if err != nil {
			return err
		}
		return printLibraries(cmd, libs)
	},
}

func printLibraries(cmd *cobra.Command, libs []docsctx.Library) error {
	asJSON, _ := cmd.Flags().GetBool("json")
	if asJSON {
		out := make([]libraryJSON, 0, len(libs))
		for _, l := range libs {
			out = append(out, toLibraryJSON(l))
		}
		return printJSON(cmd.OutOrStdout(), out)
	}
	w := cmd.OutOrStdout()
	if len(libs) == 0 {
		fmt.Fprintln(w, "No libraries found.")
	}
	for _, l := range libs {
		v := l.Version
		if v == "" {
			v = "-"
		}
		fmt.Fprintf(w, "%-50s %-8s %s\n", l.ID, l.Kind, v)
		if l.Description != "" {
			d := l.Description
			if len(d) > 120 {
				d = d[:120] + "…"
			}
			fmt.Fprintf(w, "    %s\n", d)
		}
	}
	return nil
}

var docsResolveCmd = &cobra.Command{
	Use:   "resolve <name>",
	Short: "Find library IDs by name",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		limit, _ := cmd.Flags().GetInt("limit")
		store, err := openDocs(cmd)
		if err != nil {
			return err
		}
		libs, err := store.Resolve(cmd.Context(), strings.Join(args, " "), limit)
		if err != nil {
			return err
		}
		return printLibraries(cmd, libs)
	},
}

var docsQueryCmd = &cobra.Command{
	Use:   "query <library-id> <question...>",
	Short: "Ranked doc snippets for a question, within a token budget",
	Args:  cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		tokens, _ := cmd.Flags().GetInt("tokens")
		version, _ := cmd.Flags().GetString("version")
		asJSON, _ := cmd.Flags().GetBool("json")
		store, err := openDocs(cmd)
		if err != nil {
			return err
		}
		res, err := store.Query(cmd.Context(), docsctx.QueryOptions{LibraryID: args[0], Query: strings.Join(args[1:], " "), Tokens: tokens, Version: version})
		if err != nil {
			return err
		}
		if asJSON {
			type snippetJSON struct {
				Title       string              `json:"title"`
				Description string              `json:"description"`
				Code        []docsctx.CodeBlock `json:"code,omitempty"`
				Source      string              `json:"source"`
				Line        int                 `json:"line"`
				Score       float64             `json:"score"`
				Tokens      int                 `json:"tokens"`
			}
			snips := make([]snippetJSON, 0, len(res.Snippets))
			for _, s := range res.Snippets {
				snips = append(snips, snippetJSON{s.Title, s.Description, s.Code, s.Source, s.Line, s.Score, s.Tokens})
			}
			return printJSON(cmd.OutOrStdout(), map[string]any{"library": toLibraryJSON(res.Library), "version": res.Version, "ranking": res.Ranking,
				"tokens_used": res.TokensUsed, "text": res.Text, "snippets": snips, "enrichment": docsllm.Describe()})
		}
		if strings.TrimSpace(res.Text) == "" {
			fmt.Fprintln(cmd.OutOrStdout(), "Nothing matched.")
			return nil
		}
		fmt.Fprint(cmd.OutOrStdout(), res.Text)
		return nil
	},
}

var docsReindexCmd = &cobra.Command{
	Use:   "reindex <library-id>",
	Short: "Rebuild one library's docs index",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := openDocs(cmd)
		if err != nil {
			return err
		}
		lib, err := store.Reindex(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		if asJSON {
			return printJSON(cmd.OutOrStdout(), toLibraryJSON(lib))
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Indexed %s: %d snippets (%s)\n", lib.ID, lib.Snippets, docsllm.Describe())
		return nil
	},
}

func init() {
	docsCmd.PersistentFlags().String("workspace", "", "Workspace whose docs and dependencies to use (default: current folder)")
	docsCmd.PersistentFlags().Bool("json", false, "Print JSON")
	docsCmd.PersistentFlags().Bool("no-deps", false, "Only the workspace's own docs, not its dependencies'")
	docsResolveCmd.Flags().Int("limit", 10, "Libraries to return")
	docsQueryCmd.Flags().Int("tokens", 5000, "Answer budget in tokens (256-50000)")
	docsQueryCmd.Flags().String("version", "", "A previous version or tag from the manifest")
	docsCmd.AddCommand(docsListCmd, docsResolveCmd, docsQueryCmd, docsReindexCmd)
	rootCmd.AddCommand(docsCmd)
}
