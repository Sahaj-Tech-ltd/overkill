package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/repomap"
)

var repomapCmd = &cobra.Command{
	Use:   "repomap [path]",
	Short: "Print a ranked map of the repository's most central files and signatures",
	Long: `Builds a ranked repository map: every Go, JS/TS, Python, Rust and Java file
is parsed for the symbols it defines and uses, files are ranked with PageRank
over "references a symbol defined in" edges, and the top files are printed
with their key signatures within a token budget (about 4 characters per
token). --focus personalises the ranking toward the files you are working on.
Parsed tags are cached per workspace under the Overkill cache directory.

Examples:
  overkill repomap
  overkill repomap --tokens 2048 ./service
  overkill repomap --focus internal/api/server.go --focus internal/api/routes.go`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		focus, _ := cmd.Flags().GetStringArray("focus")
		tokens, _ := cmd.Flags().GetInt("tokens")
		noCache, _ := cmd.Flags().GetBool("no-cache")
		root := "."
		if len(args) == 1 {
			root = args[0]
		}
		root, err := filepath.Abs(root)
		if err != nil {
			return err
		}
		// Focus paths are typed relative to the shell's folder; make them
		// absolute so they resolve against the mapped root correctly.
		cwd, _ := os.Getwd()
		for i, f := range focus {
			if !filepath.IsAbs(f) {
				if _, err := os.Stat(filepath.Join(cwd, f)); err == nil {
					focus[i] = filepath.Join(cwd, f)
				} else {
					focus[i] = filepath.Join(root, f)
				}
			}
		}
		cacheDir := ""
		if !noCache {
			if dir, err := repomap.DefaultCacheDir(); err == nil {
				cacheDir = dir
			}
		}
		m, err := repomap.Build(cmd.Context(), repomap.Options{Root: root, Focus: focus, Tokens: tokens, CacheDir: cacheDir})
		if err != nil {
			return err
		}
		if m.Text == "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "no supported source files found")
			return nil
		}
		fmt.Fprint(cmd.OutOrStdout(), m.Text)
		return nil
	},
}

func init() {
	repomapCmd.Flags().StringArray("focus", nil, "File to personalise the ranking toward (repeatable)")
	repomapCmd.Flags().Int("tokens", repomap.DefaultTokens, "Output budget in tokens (about 4 characters each)")
	repomapCmd.Flags().Bool("no-cache", false, "Re-parse every file instead of using the tag cache")
	rootCmd.AddCommand(repomapCmd)
}
