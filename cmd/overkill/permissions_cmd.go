package main

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

var permissionsCmd = &cobra.Command{
	Use:   "permissions",
	Short: "Show recent permission decisions (the permission ledger)",
	Long: `Lists the permission decisions recorded for a session, newest first:
tool approvals the user answered, refusals made because nobody could be
asked, scanner blocks the user was asked to lift, and writes requested in
reader mode.

  overkill permissions --session <id>        one chat or overkill run session
  overkill permissions --session gateways    the chat gateways' agent

The desktop chat shows the same list under Permissions.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		session, _ := cmd.Flags().GetString("session")
		limit, _ := cmd.Flags().GetInt("limit")
		asJSON, _ := cmd.Flags().GetBool("json")
		if session == "" {
			return fmt.Errorf("--session is required (a session id, or \"gateways\")")
		}
		home, err := config.ConfigDir()
		if err != nil {
			return err
		}
		ledger, err := security.ReadLedger(security.SessionLedgerPath(home, session))
		if err != nil {
			return err
		}
		entries := ledger.Recent(limit)
		if asJSON {
			if entries == nil {
				entries = []security.LedgerEntry{}
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"session": session, "entries": entries})
		}
		if len(entries) == 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "No permission decisions recorded for %s.\n", session)
			return nil
		}
		for _, e := range entries {
			kind := e.Kind
			if kind == "" {
				kind = "approval"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s  %-13s %-15s %s", e.Time.Local().Format("2006-01-02 15:04:05"), e.Decision, kind, e.Tool)
			if e.Reason != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "  (%s)", e.Reason)
			}
			fmt.Fprintln(cmd.OutOrStdout())
		}
		return nil
	},
}

func init() {
	permissionsCmd.Flags().String("session", "", "Session id to read (\"gateways\" for the chat gateways)")
	permissionsCmd.Flags().Int("limit", 50, "Show at most this many decisions (0 = all)")
	permissionsCmd.Flags().Bool("json", false, "Print JSON")
	rootCmd.AddCommand(permissionsCmd)
}
