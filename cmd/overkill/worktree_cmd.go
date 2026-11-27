package main

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
)

// worktreeCmd surfaces the §8.5 parallel-agent worktree manager so
// users can inspect what subagents have checked out and reclaim
// stale trees after a crash. The subagent runtime drives Acquire /
// Release automatically; this is operator-side observability.
var worktreeCmd = &cobra.Command{
	Use:     "worktree",
	Short:   "Manage parallel-agent git worktrees (§8.5)",
	Aliases: []string{"wt"},
}

var (
	worktreeJSON      bool
	worktreeWorkspace string
)

// worktreeView is the JSON shape of one sub-agent worktree.
type worktreeView struct {
	TaskID    string    `json:"task_id"`
	Path      string    `json:"path"`
	Branch    string    `json:"branch"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	Reclaimed bool      `json:"reclaimed"`
}

func viewWorktrees(trees []*worktree.ManagedTree) []worktreeView {
	out := make([]worktreeView, 0, len(trees))
	for _, t := range trees {
		out = append(out, worktreeView{TaskID: t.TaskID, Path: t.Path, Branch: t.Branch, CreatedAt: t.CreatedAt, Reclaimed: t.CreatedAt.IsZero()})
	}
	return out
}

// workManager constructs a Manager for the repository that contains
// --workspace (default: the current directory). Sub-agents allocate under
// the checkout root, so a subdirectory resolves to its repo root. Worktree
// state lives entirely in the repo and on disk; no config is needed.
func workManager() (*worktree.Manager, error) {
	dir := worktreeWorkspace
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		dir = wd
	}
	root, err := worktree.RepoRoot(dir)
	if err != nil {
		return nil, err
	}
	return worktree.NewManager(root, ""), nil
}

var worktreeListCmd = &cobra.Command{
	Use:     "list",
	Short:   "List active subagent worktrees",
	Aliases: []string{"ls"},
	RunE: func(cmd *cobra.Command, args []string) error {
		m, err := workManager()
		if err != nil {
			return err
		}
		// Reclaim first so we surface on-disk trees from prior runs.
		if err := m.Reclaim(); err != nil {
			return err
		}
		trees := m.List()
		if worktreeJSON {
			return printJSONIndented(cmd.OutOrStdout(), viewWorktrees(trees))
		}
		if len(trees) == 0 {
			fmt.Printf("%sno active worktrees%s\n", colorDim, colorReset)
			return nil
		}
		for _, t := range trees {
			created := "(reclaimed)"
			if !t.CreatedAt.IsZero() {
				created = t.CreatedAt.Format(time.RFC3339)
			}
			fmt.Printf("  %s%s%s  %s%s%s\n", colorBold, t.TaskID, colorReset, colorDim, created, colorReset)
			fmt.Printf("    path:   %s\n", t.Path)
			fmt.Printf("    branch: %s\n", t.Branch)
		}
		return nil
	},
}

var worktreeReleaseCmd = &cobra.Command{
	Use:   "release <task-id>",
	Short: "Tear down a subagent worktree (idempotent)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		force, _ := cmd.Flags().GetBool("force")
		deleteBranch, _ := cmd.Flags().GetBool("delete-branch")
		m, err := workManager()
		if err != nil {
			return err
		}
		if err := m.Reclaim(); err != nil {
			return err
		}
		if err := m.Release(args[0], worktree.ReleaseOptions{
			Force:        force,
			DeleteBranch: deleteBranch,
		}); err != nil {
			return err
		}
		if worktreeJSON {
			return printJSONIndented(cmd.OutOrStdout(), map[string]any{"released": []string{args[0]}, "failed": map[string]string{}})
		}
		fmt.Printf("%s✓ released %s%s\n", colorGreen, args[0], colorReset)
		return nil
	},
}

var worktreePruneCmd = &cobra.Command{
	Use:   "prune",
	Short: "Release every active worktree (use after a daemon crash)",
	RunE: func(cmd *cobra.Command, args []string) error {
		force, _ := cmd.Flags().GetBool("force")
		deleteBranch, _ := cmd.Flags().GetBool("delete-branch")
		m, err := workManager()
		if err != nil {
			return err
		}
		if err := m.Reclaim(); err != nil {
			return err
		}
		trees := m.List()
		released, failed := []string{}, map[string]string{}
		for _, t := range trees {
			if err := m.Release(t.TaskID, worktree.ReleaseOptions{Force: force, DeleteBranch: deleteBranch}); err != nil {
				failed[t.TaskID] = err.Error()
				if !worktreeJSON {
					fmt.Fprintf(os.Stderr, "release %s: %v\n", t.TaskID, err)
				}
				continue
			}
			released = append(released, t.TaskID)
			if !worktreeJSON {
				fmt.Printf("%s✓ released %s%s\n", colorGreen, t.TaskID, colorReset)
			}
		}
		if worktreeJSON {
			return printJSONIndented(cmd.OutOrStdout(), map[string]any{"released": released, "failed": failed})
		}
		if len(trees) == 0 {
			fmt.Printf("%snothing to prune%s\n", colorDim, colorReset)
		}
		return nil
	},
}

func init() {
	worktreeCmd.PersistentFlags().BoolVar(&worktreeJSON, "json", false, "print JSON")
	worktreeCmd.PersistentFlags().StringVar(&worktreeWorkspace, "workspace", "", "any directory inside the repository (default: current directory)")
	worktreeCmd.AddCommand(worktreeListCmd)
	worktreeCmd.AddCommand(worktreeReleaseCmd)
	worktreeCmd.AddCommand(worktreePruneCmd)
	worktreeReleaseCmd.Flags().Bool("force", false, "force-remove even with uncommitted changes")
	worktreeReleaseCmd.Flags().Bool("delete-branch", false, "also delete the worktree's branch")
	worktreePruneCmd.Flags().Bool("force", false, "force-remove even with uncommitted changes")
	worktreePruneCmd.Flags().Bool("delete-branch", false, "also delete each worktree's branch")
	rootCmd.AddCommand(worktreeCmd)
}
