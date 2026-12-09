package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/introspection"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

var (
	introspectAll       bool
	introspectDryRun    bool
	introspectWorkspace string
)

var introspectCmd = &cobra.Command{
	Use:   "introspect",
	Short: "Generate the knowledge notes for a workspace (CODEBASE.md, ARCHITECTURE.md, ...)",
	Long: `introspect reads the workspace (structural scan, README, docs, TODO/FIXME
markers) and writes knowledge notes the agent reads with overkill_introspect
and sees listed in its system prompt (introspection.inject):

  CODEBASE.md      — layout, key packages, entry points (scan + README)
  ARCHITECTURE.md  — components and decisions (README + docs + scan)
  KNOWN_ISSUES.md  — open problems from TODO/FIXME markers
  MODEL_CARD.md    — the provider's models: context, output, prices (no LLM)

Notes live in <home>/introspection/<workspace>-<hash>/. By default only
missing notes are generated; --all regenerates everything. In a chat,
/introspect regenerate does the same in the background.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		homeDir, err := config.ConfigDir()
		if err != nil {
			return fmt.Errorf("cannot resolve config dir: %w", err)
		}
		workspace := introspectWorkspace
		if workspace == "" {
			if workspace, err = os.Getwd(); err != nil {
				return err
			}
		}
		if workspace, err = filepath.Abs(workspace); err != nil {
			return err
		}
		introDir := introspection.WorkspaceDir(homeDir, workspace)

		var toGenerate []introspection.FileType
		for _, st := range introspection.Status(introDir) {
			if introspectAll || !st.Exists {
				toGenerate = append(toGenerate, st.File)
			}
		}
		if len(toGenerate) == 0 {
			fmt.Printf("All introspection notes for %s already exist in %s. Use --all to regenerate.\n", workspace, introDir)
			return nil
		}
		if introspectDryRun {
			fmt.Printf("Would generate in %s:\n", introDir)
			for _, ft := range toGenerate {
				fmt.Printf("  - %s\n", ft)
			}
			return nil
		}

		pc, _ := resolveProvider()
		var p providers.Provider
		if pc != nil {
			apiKey := pc.APIKey
			if apiKey == "" {
				apiKey = os.Getenv(providerEnvVar(pc.Name))
			}
			p, err = providers.NewProvider(providers.FactoryConfig{Name: pc.Name, Type: pc.Type, APIKey: apiKey, BaseURL: pc.BaseURL})
			if err != nil {
				return fmt.Errorf("create provider: %w", err)
			}
		} else {
			fmt.Fprintln(os.Stderr, "introspect: no provider configured; only the deterministic notes (codebase scan, known-issue markers, model card) can be written")
		}
		ic := config.IntrospectionConfig{}
		if cfg != nil {
			ic = cfg.Introspection
		}
		model := ""
		if cfg != nil {
			model = cfg.Agent.DefaultModel
		}
		fmt.Printf("Generating %d note(s) for %s...\n", len(toGenerate), workspace)
		summary := runIntrospection(introspectionRequest{dir: introDir, workspace: workspace, provider: p, model: model, cfg: ic, types: toGenerate})
		fmt.Println(summary)
		for _, st := range introspection.Status(introDir) {
			if st.Exists {
				fmt.Printf("  %-20s %s\n", st.File, humanizeSize(st.Bytes))
			}
		}
		return nil
	},
}

func humanizeSize(size int64) string {
	switch {
	case size >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(size)/(1<<20))
	case size >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(size)/(1<<10))
	default:
		return fmt.Sprintf("%d B", size)
	}
}

func init() {
	introspectCmd.Flags().BoolVar(&introspectAll, "all", false, "regenerate all introspection files (not just missing ones)")
	introspectCmd.Flags().BoolVar(&introspectDryRun, "dry-run", false, "show what would be generated without making API calls")
	introspectCmd.Flags().StringVar(&introspectWorkspace, "workspace", "", "workspace to describe (default: current directory)")
	rootCmd.AddCommand(introspectCmd)
}
