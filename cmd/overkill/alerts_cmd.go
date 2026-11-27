package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/journal"
)

var (
	alertsJSON   bool
	alertsUnread bool
	alertsAll    bool
	alertsAckAll bool
)

var alertsCmd = &cobra.Command{
	Use:   "alerts",
	Short: "List and acknowledge alerts (behaviour monitor, task completions, probes)",
	Long: `Alerts are written by the daemon (behaviour monitor findings, background
task completions, drift and probe results) to OVERKILL_HOME/alerts/alerts.json.
The gateway notify poller pushes unread ones to chat; these commands read and
acknowledge them directly.`,
}

// alertsDir is the alerts store the daemon writes.
func alertsDir() (string, error) {
	home, err := overkillHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "alerts"), nil
}

func openAlertStore() (*journal.AlertStore, error) {
	dir, err := alertsDir()
	if err != nil {
		return nil, err
	}
	store := journal.NewAlertStore(dir)
	if err := store.Load(); err != nil {
		store.Close()
		return nil, err
	}
	return store, nil
}

// listAlerts reads the store's file (the store has no accessor for
// acknowledged alerts) and returns alerts newest first; unreadOnly keeps
// unacknowledged ones.
func listAlerts(dir string, unreadOnly bool) ([]journal.Alert, error) {
	out := []journal.Alert{}
	raw, err := os.ReadFile(filepath.Join(dir, "alerts.json"))
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(raw) == 0) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var all []journal.Alert
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("alerts: decode %s: %w", dir, err)
	}
	for _, a := range all {
		if !unreadOnly || !a.Acknowledged {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp.After(out[j].Timestamp) })
	return out, nil
}

var alertsListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List unread alerts, newest first (--all for acknowledged too)",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		dir, err := alertsDir()
		if err != nil {
			return err
		}
		// Default is unread only; --all includes acknowledged alerts.
		alerts, err := listAlerts(dir, !alertsAll)
		if err != nil {
			return err
		}
		if alertsJSON {
			return printJSONIndented(cmd.OutOrStdout(), alerts)
		}
		if len(alerts) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "no alerts")
			return nil
		}
		for _, a := range alerts {
			mark := " "
			if !a.Acknowledged {
				mark = "*"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s  %s  %-20s %s\n", mark, a.ID, a.Timestamp.Local().Format("2006-01-02 15:04"), a.Type, a.Message)
		}
		return nil
	},
}

var alertsAckCmd = &cobra.Command{
	Use:   "ack <id> | --all",
	Short: "Acknowledge one alert, or all of them",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if alertsAckAll == (len(args) == 1) {
			return errors.New("give one alert id or --all")
		}
		store, err := openAlertStore()
		if err != nil {
			return err
		}
		defer store.Close()
		var acked []string
		if alertsAckAll {
			for _, a := range store.Pending() {
				acked = append(acked, a.ID)
			}
			err = store.DismissAll()
		} else {
			acked = []string{args[0]}
			err = store.Acknowledge(args[0])
		}
		if err != nil {
			return err
		}
		if acked == nil {
			acked = []string{}
		}
		if alertsJSON {
			return printJSONIndented(cmd.OutOrStdout(), map[string]any{"acknowledged": acked, "unread": len(store.Pending())})
		}
		fmt.Fprintf(cmd.OutOrStdout(), "acknowledged %d alert(s)\n", len(acked))
		return nil
	},
}

func init() {
	alertsListCmd.Flags().BoolVar(&alertsJSON, "json", false, "print JSON")
	alertsListCmd.Flags().BoolVar(&alertsAll, "all", false, "include acknowledged alerts")
	alertsListCmd.Flags().BoolVar(&alertsUnread, "unread", true, "only unacknowledged alerts (the default; kept for scripts)")
	alertsAckCmd.Flags().BoolVar(&alertsJSON, "json", false, "print JSON")
	alertsAckCmd.Flags().BoolVar(&alertsAckAll, "all", false, "acknowledge every unread alert")
	alertsCmd.AddCommand(alertsListCmd, alertsAckCmd)
	rootCmd.AddCommand(alertsCmd)
}
