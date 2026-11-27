// Package main — `overkill task list|get` inspects the background task ledger
// (master plan §7.1). The daemon records every cron job, alarm and SOP step in
// its ledger and keeps a JSON snapshot at OVERKILL_HOME/task-ledger.json; these
// commands read that snapshot, so they work from any process.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/spf13/cobra"
)

var taskListJSON bool

var taskCmd = &cobra.Command{
	Use:   "task",
	Short: "Inspect the background task ledger",
}

// taskLedgerPath is the daemon's ledger snapshot under OVERKILL_HOME.
func taskLedgerPath() (string, error) {
	home, err := daemonHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, automation.LedgerFileName), nil
}

// loadTaskLedger returns the saved tasks merged with anything this process
// recorded itself (only non-empty inside the daemon), newest first.
func loadTaskLedger() ([]automation.LedgerTask, error) {
	path, err := taskLedgerPath()
	if err != nil {
		return nil, err
	}
	saved, err := automation.ReadLedgerFile(path)
	if err != nil {
		return nil, err
	}
	live := daemonLedger.List()
	if len(live) == 0 {
		return saved, nil
	}
	seen := make(map[string]bool, len(live))
	for _, t := range live {
		seen[t.ID] = true
	}
	for _, t := range saved {
		if !seen[t.ID] {
			live = append(live, t)
		}
	}
	return live, nil
}

var taskListCmd = &cobra.Command{
	Use:   "list",
	Short: "List recent tasks (newest first)",
	RunE: func(cmd *cobra.Command, args []string) error {
		all, err := loadTaskLedger()
		if err != nil {
			return err
		}
		if all == nil {
			all = []automation.LedgerTask{}
		}
		if len(all) == 0 && !taskListJSON {
			fmt.Printf("%sno tasks recorded yet%s\n", colorYellow, colorReset)
			fmt.Printf("%s(the daemon — `overkill daemon start` — records cron, alarm and SOP runs)%s\n", colorYellow, colorReset)
			return nil
		}
		raw, _ := json.MarshalIndent(all, "", "  ")
		fmt.Fprintln(os.Stdout, string(raw))
		return nil
	},
}

var taskGetCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Show a single task by ID",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		all, err := loadTaskLedger()
		if err != nil {
			return err
		}
		for _, t := range all {
			if t.ID == args[0] {
				raw, _ := json.MarshalIndent(t, "", "  ")
				fmt.Fprintln(os.Stdout, string(raw))
				return nil
			}
		}
		return fmt.Errorf("task %q not found", args[0])
	},
}

func init() {
	taskListCmd.Flags().BoolVar(&taskListJSON, "json", false, "always print JSON (an empty list prints [])")
	taskCmd.AddCommand(taskListCmd)
	taskCmd.AddCommand(taskGetCmd)
	rootCmd.AddCommand(taskCmd)
}
