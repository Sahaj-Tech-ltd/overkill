package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/drift"
	"github.com/Sahaj-Tech-ltd/overkill/internal/plan"
)

var (
	driftWorkspace  string
	driftSession    string
	driftGoal       string
	driftPlanFiles  []string
	driftAlert      bool
	driftRebaseline bool
	driftJSON       bool
)

var driftCmd = &cobra.Command{
	Use:   "drift",
	Short: "Drift detectors: plan versus codebase (intent) and behaviour baseline",
}

var driftCheckCmd = &cobra.Command{
	Use:   "check",
	Short: "Compare the plan, goal, standing orders and AGENTS.md with the repository",
	Long: `check reads the stated intent for a workspace (a session plan with --session,
a goal with --goal, plan documents with --plan, the enabled standing orders and
the instruction files in drift.instruction_files, AGENTS.md and CLAUDE.md by
default), extracts technology and structure commitments ("no SQLite",
"Go + Postgres only", "don't edit website/") and compares them with the
repository: manifest dependencies, file types, and new or changed files.

Divergences are printed with their evidence. --alert also writes new ones to
the alert store (OVERKILL_HOME/alerts), where the desktop Alerts panel and the
gateway notifier pick them up; each divergence is alerted once. The first check
of a workspace records a baseline under OVERKILL_HOME/drift/intent;
--rebaseline accepts the current state as the new baseline.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := overkillHomeDir()
		if err != nil {
			return err
		}
		ws := driftWorkspace
		if ws == "" {
			if ws, err = os.Getwd(); err != nil {
				return err
			}
		}
		dc := config.DefaultDriftConfig()
		if cfg != nil {
			dc = cfg.Drift
		}
		in := drift.SourceInput{Workspace: ws, Home: home, InstructionFiles: dc.Instructions(), Goal: driftGoal, PlanFiles: driftPlanFiles}
		if driftSession != "" {
			p, err := plan.NewStore(filepath.Join(home, "plans"), driftSession).Load()
			if err != nil {
				return fmt.Errorf("drift: read plan for session %s: %w", driftSession, err)
			}
			if p != nil {
				in.PlanTitle = p.Title
				for _, item := range p.Items {
					in.PlanItems = append(in.PlanItems, item.Text)
				}
			}
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
		defer cancel()
		store := drift.NewIntentStore(filepath.Join(home, "drift", "intent"))
		report, err := drift.CheckIntent(ctx, drift.IntentCheck{
			Workspace: ws, Sources: drift.GatherSources(in), Store: store,
			Rebaseline: driftRebaseline, Inventory: drift.InventoryOptions{MaxFiles: dc.MaxFiles()},
		})
		if err != nil {
			return err
		}
		alerted := 0
		if driftAlert {
			if alerted, err = drift.AlertNewDivergences(filepath.Join(home, "alerts"), store, report, driftSession); err != nil {
				return err
			}
		}
		if driftJSON {
			return printJSONIndented(cmd.OutOrStdout(), map[string]any{"report": report, "alerted": alerted})
		}
		fmt.Fprint(cmd.OutOrStdout(), drift.FormatIntentReport(report))
		if driftAlert {
			fmt.Fprintf(cmd.OutOrStdout(), "%d new alert(s)\n", alerted)
		}
		return nil
	},
}

func init() {
	driftCheckCmd.Flags().StringVar(&driftWorkspace, "workspace", "", "repository to check (default: current directory)")
	driftCheckCmd.Flags().StringVar(&driftSession, "session", "", "also read this session's plan (OVERKILL_HOME/plans/<id>.json)")
	driftCheckCmd.Flags().StringVar(&driftGoal, "goal", "", "goal text to treat as intent")
	driftCheckCmd.Flags().StringArrayVar(&driftPlanFiles, "plan", nil, "plan document to treat as intent (repeatable)")
	driftCheckCmd.Flags().BoolVar(&driftAlert, "alert", false, "write new divergences to the alert store")
	driftCheckCmd.Flags().BoolVar(&driftRebaseline, "rebaseline", false, "accept the current repository state as the baseline")
	driftCheckCmd.Flags().BoolVar(&driftJSON, "json", false, "print JSON")
	driftCmd.AddCommand(driftCheckCmd)
	rootCmd.AddCommand(driftCmd)
}
