package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
)

var (
	procedureJSON            bool
	procedureName            string
	procedureDescription     string
	procedureMode            string
	procedureSteps           []string
	procedureRequireApproval bool
	procedureFile            string
	procedureID              string
	procedureRun             bool
)

var procedureCmd = &cobra.Command{
	Use:     "procedure",
	Aliases: []string{"sop", "procedures"},
	Short:   "Manage procedures (SOPs): ordered shell steps with optional approvals",
	Long: `Procedures (SOPs) are named lists of shell steps stored in Postgres.
When the daemon is running these commands go through it, so the daemon's
engine and its SOP webhook see the change and steps run in the daemon.
Without a daemon they use the database directly and run steps in this
process.

Modes: auto (run all steps), supervised (stop at steps marked
requires_approval), step (stop before every step), priority (run by step
priority), deterministic (each step's output becomes the next action).`,
}

// procedureBackend is either the running daemon or a local engine.
type procedureBackend interface {
	List() ([]*automation.SOP, error)
	Create(*automation.SOP) (*automation.SOP, error)
	Act(procedureActParams) (procedureResult, error)
	Close() error
}

type daemonProcedures struct{ client *daemon.Client }

func (d daemonProcedures) List() ([]*automation.SOP, error) {
	raw, err := d.client.Call("sop.list", nil)
	if err != nil {
		return nil, err
	}
	var out []*automation.SOP
	return out, json.Unmarshal(raw, &out)
}

func (d daemonProcedures) Create(sop *automation.SOP) (*automation.SOP, error) {
	raw, err := d.client.Call("sop.create", sop)
	if err != nil {
		return nil, err
	}
	var out automation.SOP
	return &out, json.Unmarshal(raw, &out)
}

func (d daemonProcedures) Act(p procedureActParams) (procedureResult, error) {
	raw, err := d.client.Call("sop.act", p)
	if err != nil {
		return procedureResult{}, err
	}
	var out procedureResult
	return out, json.Unmarshal(raw, &out)
}

func (daemonProcedures) Close() error { return nil }

type localProcedures struct {
	engine *automation.SOPEngine
	close  func() error
}

func (l localProcedures) List() ([]*automation.SOP, error) {
	return sortedProcedures(l.engine.List()), nil
}

func (l localProcedures) Create(sop *automation.SOP) (*automation.SOP, error) {
	if err := l.engine.Create(sop); err != nil {
		return nil, err
	}
	created, _ := l.engine.Get(sop.ID)
	return created, nil
}

func (l localProcedures) Act(p procedureActParams) (procedureResult, error) {
	return actOnProcedure(context.Background(), l.engine, p, false)
}

func (l localProcedures) Close() error {
	if l.close != nil {
		return l.close()
	}
	return nil
}

// openProcedureBackend prefers the daemon (if it answers sop.list) and falls
// back to the database.
func openProcedureBackend(cmd *cobra.Command) (procedureBackend, error) {
	if path, err := daemon.SocketPath(); err == nil {
		client := daemon.NewClient(path).WithTimeout(10 * time.Second)
		if _, err := client.WithTimeout(time.Second).Call("sop.list", nil); err == nil {
			return daemonProcedures{client: client}, nil
		}
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	owner, err := openCommandDatabase(ctx, cmd, cfg, false)
	if err != nil {
		return nil, err
	}
	if owner.DB == nil {
		_ = owner.Close()
		return nil, errors.New("procedure: no daemon running and no database (set DATABASE_URL or database_url)")
	}
	store, err := automation.NewPostgresSOPStore(owner.DB)
	if err != nil {
		_ = owner.Close()
		return nil, fmt.Errorf("procedure: open store: %w", err)
	}
	return localProcedures{engine: automation.NewSOPEngine(store, shellExecutor), close: owner.Close}, nil
}

func sortedProcedures(in []*automation.SOP) []*automation.SOP {
	if in == nil {
		in = []*automation.SOP{}
	}
	sort.SliceStable(in, func(i, j int) bool { return in[i].CreatedAt.After(in[j].CreatedAt) })
	return in
}

var procedureModes = map[string]automation.SOPMode{
	"auto":          automation.ModeAuto,
	"supervised":    automation.ModeSupervised,
	"sequential":    automation.ModeAuto,
	"step":          automation.ModeStepByStep,
	"manual":        automation.ModeStepByStep,
	"step-by-step":  automation.ModeStepByStep,
	"priority":      automation.ModePriority,
	"deterministic": automation.ModeDeterministic,
}

func procedureModeName(m automation.SOPMode) string {
	switch m {
	case automation.ModeSupervised:
		return "supervised"
	case automation.ModeStepByStep:
		return "step"
	case automation.ModePriority:
		return "priority"
	case automation.ModeDeterministic:
		return "deterministic"
	}
	return "auto"
}

// procedureSpec is the create input, from flags and/or a JSON file.
type procedureSpec struct {
	Name            string
	Description     string
	Mode            string
	Steps           []string
	RequireApproval bool
	ID              string
}

// buildProcedure turns create input into an SOP.
func buildProcedure(file io.Reader, spec procedureSpec) (*automation.SOP, error) {
	sop := &automation.SOP{}
	if file != nil {
		if err := json.NewDecoder(file).Decode(sop); err != nil {
			return nil, fmt.Errorf("procedure file: %w", err)
		}
	}
	if spec.Name != "" {
		sop.Name = spec.Name
	}
	if spec.Description != "" {
		sop.Description = spec.Description
	}
	if spec.Mode != "" {
		mode, ok := procedureModes[strings.ToLower(spec.Mode)]
		if !ok {
			return nil, fmt.Errorf("unknown --mode %q (auto, supervised, step, priority, deterministic)", spec.Mode)
		}
		sop.Mode = mode
	}
	for _, action := range spec.Steps {
		sop.Steps = append(sop.Steps, automation.Step{Action: action})
	}
	for i := range sop.Steps {
		step := &sop.Steps[i]
		if step.ID == "" {
			step.ID = "step-" + strconv.Itoa(i+1)
		}
		if step.Name == "" {
			step.Name = step.ID
		}
		if spec.RequireApproval {
			step.RequiresApproval = true
		}
	}
	if spec.ID != "" {
		sop.ID = spec.ID
	}
	if sop.ID == "" {
		sop.ID = uuid.NewString()
	}
	if strings.TrimSpace(sop.Name) == "" {
		return nil, errors.New("procedure needs a name (--name)")
	}
	if len(sop.Steps) == 0 {
		return nil, errors.New("procedure needs at least one step (--step)")
	}
	return sop, nil
}

func printJSONIndented(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printProcedureLine(w io.Writer, sop *automation.SOP) {
	done := 0
	for _, s := range sop.Steps {
		if s.Status == automation.StepDone {
			done++
		}
	}
	fmt.Fprintf(w, "%s  %-10s %-13s %d/%d steps  %s\n", sop.ID, sop.Status, procedureModeName(sop.Mode), done, len(sop.Steps), sop.Name)
	for _, s := range sop.Steps {
		if s.Status == automation.StepWaiting {
			fmt.Fprintf(w, "    waiting for approval: %s (overkill procedure approve %s %s)\n", s.ID, sop.ID, s.ID)
		}
	}
}

var procedureListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List procedures (newest first)",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		backend, err := openProcedureBackend(cmd)
		if err != nil {
			return err
		}
		defer backend.Close()
		sops, err := backend.List()
		if err != nil {
			return err
		}
		sops = sortedProcedures(sops)
		if procedureJSON {
			return printJSONIndented(cmd.OutOrStdout(), sops)
		}
		if len(sops) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "no procedures")
			return nil
		}
		for _, sop := range sops {
			printProcedureLine(cmd.OutOrStdout(), sop)
		}
		return nil
	},
}

var procedureCreateCmd = &cobra.Command{
	Use:   "create --name NAME --step CMD [--step CMD ...]",
	Short: "Create a procedure (start it with --run)",
	Example: "  overkill procedure create --name deploy --mode supervised --require-approval --step \"make test\" --step \"make deploy\"\n" +
		"  overkill procedure create --file sop.json --run --json",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		var file io.Reader
		if procedureFile != "" {
			f, err := os.Open(procedureFile)
			if err != nil {
				return err
			}
			defer f.Close()
			file = f
		}
		sop, err := buildProcedure(file, procedureSpec{
			Name: procedureName, Description: procedureDescription, Mode: procedureMode,
			Steps: procedureSteps, RequireApproval: procedureRequireApproval, ID: procedureID,
		})
		if err != nil {
			return err
		}
		backend, err := openProcedureBackend(cmd)
		if err != nil {
			return err
		}
		defer backend.Close()
		created, err := backend.Create(sop)
		if err != nil {
			return err
		}
		result := procedureResult{Procedure: created, Outcome: "ok"}
		var runErr error
		if procedureRun {
			result, runErr = backend.Act(procedureActParams{Op: "run", ID: created.ID})
			if result.Procedure == nil {
				return runErr
			}
		}
		if procedureJSON {
			if err := printJSONIndented(cmd.OutOrStdout(), result); err != nil {
				return err
			}
			return runErr
		}
		printProcedureLine(cmd.OutOrStdout(), result.Procedure)
		return runErr
	},
}

func procedureActionCmd(op, use, short string, args cobra.PositionalArgs) *cobra.Command {
	c := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  args,
		RunE: func(cmd *cobra.Command, args []string) error {
			p := procedureActParams{Op: op, ID: args[0]}
			if len(args) > 1 {
				p.StepID = args[1]
			}
			backend, err := openProcedureBackend(cmd)
			if err != nil {
				return err
			}
			defer backend.Close()
			result, actErr := backend.Act(p)
			if result.Procedure == nil {
				return actErr
			}
			if procedureJSON {
				if err := printJSONIndented(cmd.OutOrStdout(), result); err != nil {
					return err
				}
				return actErr
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", op, result.Outcome)
			printProcedureLine(cmd.OutOrStdout(), result.Procedure)
			return actErr
		},
	}
	c.Flags().BoolVar(&procedureJSON, "json", false, "print JSON")
	return c
}

func init() {
	procedureListCmd.Flags().BoolVar(&procedureJSON, "json", false, "print JSON")
	f := procedureCreateCmd.Flags()
	f.BoolVar(&procedureJSON, "json", false, "print JSON")
	f.StringVar(&procedureName, "name", "", "procedure name")
	f.StringVar(&procedureDescription, "description", "", "what the procedure does")
	f.StringVar(&procedureMode, "mode", "", "auto (default), supervised, step, priority or deterministic")
	f.StringArrayVar(&procedureSteps, "step", nil, "shell command for one step (repeat, in order)")
	f.BoolVar(&procedureRequireApproval, "require-approval", false, "mark every step as needing 'procedure approve' (use with --mode supervised)")
	f.StringVar(&procedureFile, "file", "", "JSON file with a whole procedure: {name, description, mode (0-4), steps:[{id,name,action,priority,requires_approval}]}")
	f.StringVar(&procedureID, "id", "", "explicit ID (default: random UUID)")
	f.BoolVar(&procedureRun, "run", false, "start running it right away")
	procedureCmd.AddCommand(procedureListCmd, procedureCreateCmd,
		procedureActionCmd("approve", "approve <id> [step-id]", "Approve the waiting step (or the named one) and continue running", cobra.RangeArgs(1, 2)),
		procedureActionCmd("pause", "pause <id>", "Pause an active procedure", cobra.ExactArgs(1)),
		procedureActionCmd("resume", "resume <id>", "Resume a paused procedure and continue running", cobra.ExactArgs(1)),
		procedureActionCmd("cancel", "cancel <id>", "Cancel a procedure", cobra.ExactArgs(1)),
		procedureActionCmd("run", "run <id>", "Run an active procedure's remaining steps", cobra.ExactArgs(1)),
	)
	rootCmd.AddCommand(procedureCmd)
}
