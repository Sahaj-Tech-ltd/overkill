package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/checkpoint"
)

var (
	checkpointDir       string
	checkpointKeep      int
	checkpointSessionID string
	checkpointWorkspace string
	checkpointJSON      bool
)

var checkpointCmd = &cobra.Command{
	Use:   "checkpoint",
	Short: "Snapshot and restore file state before destructive operations",
	Long: `Overkill checkpoints capture file contents before the agent runs
destructive tool calls (fs_write, fs_delete, git, rm, etc.).

Use "overkill checkpoint list" to see saved snapshots.
Use "overkill checkpoint restore <id>" to roll back to a snapshot.

Whole-workspace checkpoints (the agent takes these before shell commands)
can only be restored with the workspace they were taken in: pass
--workspace, or run the command from that directory.`,
}

// checkpointSummary is the JSON shape of one checkpoint in `list --json`.
type checkpointSummary struct {
	ID         string    `json:"id"`
	SessionID  string    `json:"session_id,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	Scope      string    `json:"scope"`
	Files      int       `json:"files"`
	Paths      []string  `json:"paths"`
	RecoveryOf string    `json:"recovery_of,omitempty"`
}

func summarizeCheckpoint(m checkpoint.Manifest) checkpointSummary {
	scope := m.Scope
	if scope == "" {
		scope = "selected-files"
	}
	paths := make([]string, 0, len(m.Entries))
	for _, e := range m.Entries {
		paths = append(paths, e.Path)
	}
	return checkpointSummary{ID: m.ID, SessionID: m.SessionID, Reason: m.Reason, CreatedAt: m.CreatedAt, Scope: scope, Files: len(m.Entries), Paths: paths, RecoveryOf: m.RecoveryOf}
}

// manifestInWorkspace reports whether every captured file lies under
// workspace (an empty workspace matches everything).
func manifestInWorkspace(m checkpoint.Manifest, workspace string) bool {
	if workspace == "" {
		return true
	}
	if len(m.Entries) == 0 {
		return false
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return false
	}
	for _, e := range m.Entries {
		rel, err := filepath.Rel(root, e.Path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return false
		}
	}
	return true
}

var checkpointListCmd = &cobra.Command{
	Use:   "list",
	Short: "List saved checkpoints (newest first)",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		mgr, err := getCheckpointManager("")
		if err != nil {
			return err
		}
		mans, err := mgr.List(checkpointSessionID)
		if err != nil {
			return fmt.Errorf("listing checkpoints: %w", err)
		}
		summaries := []checkpointSummary{}
		for _, m := range mans {
			if manifestInWorkspace(m, checkpointWorkspace) {
				summaries = append(summaries, summarizeCheckpoint(m))
			}
		}
		if checkpointJSON {
			return printJSONIndented(cmd.OutOrStdout(), summaries)
		}
		w := cmd.OutOrStdout()
		if len(summaries) == 0 {
			fmt.Fprintln(w, "No checkpoints found.")
			return nil
		}
		fmt.Fprintf(w, "%-40s  %-20s  %-5s  %s\n", "ID", "CREATED", "FILES", "REASON")
		fmt.Fprintln(w, "----------------------------------------  --------------------  -----  ------")
		for _, m := range summaries {
			reason := m.Reason
			if reason == "" {
				reason = "-"
			}
			if len(reason) > 40 {
				reason = reason[:37] + "..."
			}
			fmt.Fprintf(w, "%-40s  %-20s  %-5d  %s\n", m.ID, m.CreatedAt.Local().Format("2006-01-02 15:04:05"), m.Files, reason)
		}
		return nil
	},
}

var checkpointRestoreCmd = &cobra.Command{
	Use:   "restore <checkpoint-id>",
	Short: "Restore files from a checkpoint snapshot",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		workspace, err := restoreWorkspace(id)
		if err != nil {
			return err
		}
		mgr, err := getCheckpointManager(workspace)
		if err != nil {
			return err
		}
		skipped, err := mgr.Restore(id)
		if err != nil {
			return fmt.Errorf("restoring checkpoint %s: %w", id, err)
		}
		if skipped == nil {
			skipped = []string{}
		}
		if checkpointJSON {
			return printJSONIndented(cmd.OutOrStdout(), map[string]any{"id": id, "restored": true, "workspace": workspace, "skipped": skipped})
		}
		if len(skipped) > 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "Skipped (files too large to restore):")
			for _, s := range skipped {
				fmt.Fprintf(cmd.OutOrStdout(), "  %s\n", s)
			}
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Restored checkpoint %s\n", id)
		return nil
	},
}

// restoreWorkspace picks the project root for a restore: --workspace when
// given; otherwise the current directory for whole-workspace checkpoints
// (their restore must re-inventory the workspace); otherwise none.
func restoreWorkspace(id string) (string, error) {
	if checkpointWorkspace != "" {
		return filepath.Abs(checkpointWorkspace)
	}
	mgr, err := getCheckpointManager("")
	if err != nil {
		return "", err
	}
	mans, err := mgr.List("")
	if err != nil {
		return "", err
	}
	for _, m := range mans {
		if m.ID == id && m.Scope != "" {
			return os.Getwd()
		}
	}
	return "", nil
}

var checkpointPruneCmd = &cobra.Command{
	Use:   "prune",
	Short: "Remove old checkpoints beyond the retention limit",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := checkpointRoot()
		if err != nil {
			return err
		}
		mgr, err := getCheckpointManager("")
		if err != nil {
			return err
		}
		mans, err := mgr.List("")
		if err != nil {
			return fmt.Errorf("listing checkpoints: %w", err)
		}
		removed := []string{}
		if len(mans) > checkpointKeep {
			for _, m := range mans[checkpointKeep:] { // newest first: drop the oldest
				if err := os.RemoveAll(filepath.Join(dir, m.ID)); err != nil {
					fmt.Fprintf(os.Stderr, "warning: could not remove %s: %v\n", m.ID, err)
					continue
				}
				removed = append(removed, m.ID)
			}
		}
		remaining := len(mans) - len(removed)
		if checkpointJSON {
			return printJSONIndented(cmd.OutOrStdout(), map[string]any{"removed": removed, "remaining": remaining, "keep": checkpointKeep})
		}
		if len(removed) == 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "Nothing to prune (%d checkpoints, keep limit %d)\n", len(mans), checkpointKeep)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Pruned %d checkpoints, %d remaining\n", len(removed), remaining)
		return nil
	},
}

// checkpointRoot is --dir or OVERKILL_HOME/checkpoints, where the runtime
// stores them.
func checkpointRoot() (string, error) {
	if checkpointDir != "" {
		return checkpointDir, nil
	}
	home, err := overkillHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving config dir: %w", err)
	}
	return filepath.Join(home, "checkpoints"), nil
}

func getCheckpointManager(workspace string) (*checkpoint.Manager, error) {
	dir, err := checkpointRoot()
	if err != nil {
		return nil, err
	}
	keep := checkpointKeep
	if keep <= 0 {
		keep = 50
	}
	return checkpoint.NewManagerWithRoot(dir, keep, workspace)
}

func init() {
	checkpointCmd.PersistentFlags().StringVar(&checkpointDir, "dir", "", "Checkpoint directory (default: OVERKILL_HOME/checkpoints)")
	checkpointCmd.PersistentFlags().IntVar(&checkpointKeep, "keep", 50, "Max checkpoints to retain")
	checkpointCmd.PersistentFlags().BoolVar(&checkpointJSON, "json", false, "print JSON")
	checkpointCmd.PersistentFlags().StringVar(&checkpointWorkspace, "workspace", "", "Workspace root: list only its checkpoints; restore within it (default for whole-workspace checkpoints: current directory)")
	checkpointListCmd.Flags().StringVar(&checkpointSessionID, "session", "", "Filter by session ID")
	checkpointCmd.AddCommand(checkpointListCmd)
	checkpointCmd.AddCommand(checkpointRestoreCmd)
	checkpointCmd.AddCommand(checkpointPruneCmd)
	rootCmd.AddCommand(checkpointCmd)
}
