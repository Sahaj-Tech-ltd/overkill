package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/cron"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
)

// newCronRootCmd: `overkill cron` manages scheduled jobs. Mutations go to the running daemon's
// live scheduler over the RPC socket; when no daemon is reachable they
// are written to the Postgres store directly (the daemon loads every
// stored job when it starts).
func newCronRootCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cron",
		Short: "Manage scheduled cron jobs run by the daemon",
		Long: `Manage cron jobs executed by 'overkill daemon start'.

Each job runs its command on a standard 5-field cron schedule
(minute hour day-of-month month day-of-week). Commands are executed by the
daemon via 'sh -c'; shell metacharacters (; & | $ ( ) etc.) are rejected.

When the daemon is running, changes are applied to its live scheduler.
Otherwise they are written to the database (DATABASE_URL) and picked up
the next time the daemon starts. Job IDs may be abbreviated to any unique
prefix.`,
	}
}

// cronJobView is the JSON shape printed by `overkill cron ... --json`.
type cronJobView struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	Schedule       string     `json:"schedule"`
	Timezone       string     `json:"timezone"`
	Command        string     `json:"command"`
	ExecutionStyle string     `json:"execution_style"`
	Status         string     `json:"status"`
	Paused         bool       `json:"paused"`
	NextRun        *time.Time `json:"next_run"`
	LastRun        *time.Time `json:"last_run"`
	RunCount       int        `json:"run_count"`
	FailureCount   int        `json:"failure_count"`
	MaxRetries     int        `json:"max_retries"`
	CreatedAt      *time.Time `json:"created_at"`
}

func optTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func newCronJobView(j cron.Job) cronJobView {
	return cronJobView{
		ID:             j.ID,
		Name:           j.Name,
		Schedule:       j.Schedule,
		Timezone:       j.Timezone,
		Command:        j.Command,
		ExecutionStyle: string(j.ExecutionStyle),
		Status:         string(j.Status),
		Paused:         j.Status == cron.StatusPaused,
		NextRun:        optTime(j.NextRun),
		LastRun:        optTime(j.LastRun),
		RunCount:       j.RunCount,
		FailureCount:   j.FailureCount,
		MaxRetries:     j.MaxRetries,
		CreatedAt:      optTime(j.CreatedAt),
	}
}

// cronBackend is what the subcommands talk to: the daemon over RPC, or
// a local scheduler over the Postgres store.
type cronBackend interface {
	List() ([]cron.Job, error)
	Add(req cronAddRequest) (cron.Job, error)
	Remove(id string) (cronRemoveResult, error)
	Pause(id string) (cron.Job, error)
	Resume(id string) (cron.Job, error)
}

// cronRPCCaller is satisfied by *daemon.Client.
type cronRPCCaller interface {
	Call(op string, params any) (json.RawMessage, error)
}

type rpcCronBackend struct{ client cronRPCCaller }

func (b rpcCronBackend) call(op string, params, out any) error {
	raw, err := b.client.Call(op, params)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("cron: %s: decode daemon reply: %w", op, err)
	}
	return nil
}

func (b rpcCronBackend) List() ([]cron.Job, error) {
	var out []cron.Job
	err := b.call("cron.list", nil, &out)
	return out, err
}

func (b rpcCronBackend) Add(req cronAddRequest) (cron.Job, error) {
	var out cron.Job
	err := b.call("cron.add", req, &out)
	return out, err
}

func (b rpcCronBackend) Remove(id string) (cronRemoveResult, error) {
	var out cronRemoveResult
	err := b.call("cron.remove", cronIDRequest{ID: id}, &out)
	return out, err
}

func (b rpcCronBackend) Pause(id string) (cron.Job, error) {
	var out cron.Job
	err := b.call("cron.pause", cronIDRequest{ID: id}, &out)
	return out, err
}

func (b rpcCronBackend) Resume(id string) (cron.Job, error) {
	var out cron.Job
	err := b.call("cron.resume", cronIDRequest{ID: id}, &out)
	return out, err
}

// localCronBackend runs the same service over an unstarted scheduler
// whose store is the database; every mutation is persisted by the
// scheduler itself, so semantics (next_run, defaults) match the daemon.
type localCronBackend struct{ svc cronService }

func (b localCronBackend) List() ([]cron.Job, error)                  { return b.svc.list(), nil }
func (b localCronBackend) Add(req cronAddRequest) (cron.Job, error)   { return b.svc.add(req) }
func (b localCronBackend) Remove(id string) (cronRemoveResult, error) { return b.svc.remove(id) }
func (b localCronBackend) Pause(id string) (cron.Job, error)          { return b.svc.setPaused(id, true) }
func (b localCronBackend) Resume(id string) (cron.Job, error)         { return b.svc.setPaused(id, false) }

// cronRunLogStore is the store surface needed by `cron runs`.
type cronRunLogStore interface {
	cron.JobStore
	GetRunLogs(ctx context.Context, jobID string, limit int) ([]cron.RunLog, error)
}

// Seams overridden by tests.
var (
	cronDaemonClient = func() (cronRPCCaller, error) {
		path, err := daemon.SocketPath()
		if err != nil {
			return nil, err
		}
		return daemon.NewClient(path).WithTimeout(5 * time.Second), nil
	}
	cronOpenStore = func(cmd *cobra.Command) (cronRunLogStore, func() error, error) {
		owner, err := openCommandDatabase(cmd.Context(), cmd, cfg, true)
		if err != nil {
			return nil, nil, fmt.Errorf("cron: database: %w", err)
		}
		store, err := cron.NewPostgresJobStore(owner.DB)
		if err != nil {
			_ = owner.Close()
			return nil, nil, err
		}
		return store, owner.Close, nil
	}
	// cronDaemonProcess reports a live daemon PID from the pidfile, used
	// to warn when the process is up but its socket isn't.
	cronDaemonProcess = func() (int, bool) {
		pid, err := readPID()
		if err != nil || pid <= 0 {
			return 0, false
		}
		return pid, pidIsRunning(pid)
	}
)

func openLocalCronBackend(cmd *cobra.Command) (localCronBackend, func() error, error) {
	store, closeFn, err := cronOpenStore(cmd)
	if err != nil {
		return localCronBackend{}, nil, err
	}
	sched, err := cron.NewScheduler(cron.Config{Store: store})
	if err != nil {
		_ = closeFn()
		return localCronBackend{}, nil, err
	}
	return localCronBackend{svc: cronService{sched: sched}}, closeFn, nil
}

// cronShouldFallBack reports whether an RPC error means "no usable cron
// endpoint on the daemon" (as opposed to a real error from it).
func cronShouldFallBack(err error) (fallback bool, daemonUp bool) {
	if errors.Is(err, daemon.ErrDaemonDown) {
		return true, false
	}
	var rpcErr *daemon.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == "unknown_op" {
		return true, true
	}
	return false, false
}

// withCronBackend runs op against the daemon, falling back to the
// database when the daemon is unreachable (or doesn't serve cron ops).
// mutating ops print a note to stderr when they took the fallback path.
func withCronBackend(cmd *cobra.Command, mutating bool, op func(cronBackend) error) error {
	if client, err := cronDaemonClient(); err == nil {
		err := op(rpcCronBackend{client: client})
		fallback, daemonUp := cronShouldFallBack(err)
		if !fallback {
			return cronFriendlyErr(err)
		}
		if mutating {
			if daemonUp {
				fmt.Fprintf(cmd.ErrOrStderr(), "note: the running daemon does not serve cron RPC; writing to the database — restart the daemon to apply\n")
			} else if pid, alive := cronDaemonProcess(); alive {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: daemon process %d is running but its RPC socket is unreachable; writing to the database — restart the daemon to apply\n", pid)
			} else {
				fmt.Fprintf(cmd.ErrOrStderr(), "note: daemon not running; writing to the database — the daemon loads it on next start\n")
			}
		}
	}
	local, closeFn, err := openLocalCronBackend(cmd)
	if err != nil {
		return err
	}
	defer closeFn()
	return cronFriendlyErr(op(local))
}

// cronFriendlyErr strips the transport prefix from daemon-side service
// errors so both paths print the same message.
func cronFriendlyErr(err error) error {
	var rpcErr *daemon.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code != "internal" && rpcErr.Code != "" {
		return errors.New(rpcErr.Message)
	}
	return err
}

func cronJSON(cmd *cobra.Command) bool {
	v, _ := cmd.Flags().GetBool("json")
	return v
}

func writeCronJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func fmtCronTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04 MST")
}

func printCronJob(w io.Writer, j cron.Job) {
	fmt.Fprintf(w, "  id:        %s\n", j.ID)
	fmt.Fprintf(w, "  name:      %s\n", j.Name)
	sched := j.Schedule
	if j.Timezone != "" {
		sched += " (" + j.Timezone + ")"
	}
	fmt.Fprintf(w, "  schedule:  %s\n", sched)
	fmt.Fprintf(w, "  command:   %s\n", j.Command)
	fmt.Fprintf(w, "  status:    %s\n", j.Status)
	fmt.Fprintf(w, "  next run:  %s\n", fmtCronTime(j.NextRun))
}

func newCronListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List cron jobs",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withCronBackend(cmd, false, func(b cronBackend) error {
				jobs, err := b.List()
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if cronJSON(cmd) {
					views := make([]cronJobView, 0, len(jobs))
					for _, j := range jobs {
						views = append(views, newCronJobView(j))
					}
					return writeCronJSON(out, views)
				}
				if len(jobs) == 0 {
					fmt.Fprintln(out, "no cron jobs")
					return nil
				}
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tSTATUS\tSCHEDULE\tNEXT RUN\tRUNS\tNAME")
				for _, j := range jobs {
					sched := j.Schedule
					if j.Timezone != "" {
						sched += " " + j.Timezone
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n", j.ID, j.Status, sched, fmtCronTime(j.NextRun), j.RunCount, j.Name)
				}
				return tw.Flush()
			})
		},
	}
}

func newCronAddCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "add",
		Short: "Create a cron job",
		Long: `Create a cron job.

Examples:
  overkill cron add --schedule "*/15 * * * *" --command "overkill doctor" --name health
  overkill cron add --schedule "0 9 * * 1-5" --timezone Europe/London --command "echo standup"

--prompt is an alias for --command (the job's command text).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := cronAddRequestFromFlags(cmd)
			if err != nil {
				return err
			}
			// Validate locally first so bad input never needs the daemon or DB.
			if _, err := buildCronJob(req); err != nil {
				return err
			}
			return withCronBackend(cmd, true, func(b cronBackend) error {
				job, err := b.Add(req)
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if cronJSON(cmd) {
					return writeCronJSON(out, newCronJobView(job))
				}
				fmt.Fprintln(out, "created cron job")
				printCronJob(out, job)
				return nil
			})
		},
	}
}

func cronAddRequestFromFlags(cmd *cobra.Command) (cronAddRequest, error) {
	f := cmd.Flags()
	schedule, _ := f.GetString("schedule")
	command, _ := f.GetString("command")
	prompt, _ := f.GetString("prompt")
	name, _ := f.GetString("name")
	tz, _ := f.GetString("timezone")
	if command != "" && prompt != "" && command != prompt {
		return cronAddRequest{}, errors.New("cron add: --command and --prompt are aliases; pass only one")
	}
	if command == "" {
		command = prompt
	}
	if strings.TrimSpace(schedule) == "" {
		return cronAddRequest{}, errors.New("cron add: --schedule is required")
	}
	if strings.TrimSpace(command) == "" {
		return cronAddRequest{}, errors.New("cron add: --command (or --prompt) is required")
	}
	req := cronAddRequest{Name: name, Schedule: schedule, Command: command, Timezone: tz}
	if f.Changed("max-retries") {
		n, _ := f.GetInt("max-retries")
		req.MaxRetries = &n
	}
	return req, nil
}

func newCronRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm <id>",
		Aliases: []string{"remove", "delete"},
		Short:   "Delete a cron job",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withCronBackend(cmd, true, func(b cronBackend) error {
				res, err := b.Remove(args[0])
				if err != nil {
					return err
				}
				if cronJSON(cmd) {
					return writeCronJSON(cmd.OutOrStdout(), res)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "removed cron job %s\n", res.ID)
				return nil
			})
		},
	}
}

func cronToggleCmd(use, short string, pause bool) *cobra.Command {
	return &cobra.Command{
		Use:   use + " <id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withCronBackend(cmd, true, func(b cronBackend) error {
				var (
					job cron.Job
					err error
				)
				if pause {
					job, err = b.Pause(args[0])
				} else {
					job, err = b.Resume(args[0])
				}
				if err != nil {
					return err
				}
				if cronJSON(cmd) {
					return writeCronJSON(cmd.OutOrStdout(), newCronJobView(job))
				}
				verb := "resumed"
				if pause {
					verb = "paused"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s cron job %s (next run %s)\n", verb, job.ID, fmtCronTime(job.NextRun))
				return nil
			})
		},
	}
}

func newCronRunsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "runs <id>",
		Short: "Show recent executions of a cron job (newest first)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			limit, _ := cmd.Flags().GetInt("limit")
			if limit <= 0 {
				return errors.New("cron runs: --limit must be > 0")
			}
			// Run logs live only in the database; read them directly.
			store, closeFn, err := cronOpenStore(cmd)
			if err != nil {
				return err
			}
			defer closeFn()
			return runCronRuns(cmd, store, args[0], limit)
		},
	}
}

func runCronRuns(cmd *cobra.Command, store cronRunLogStore, id string, limit int) error {
	sched, err := cron.NewScheduler(cron.Config{Store: store})
	if err != nil {
		return err
	}
	resolved, err := cronService{sched: sched}.resolve(id)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	logs, err := store.GetRunLogs(ctx, resolved, limit)
	if err != nil {
		return err
	}
	if logs == nil {
		logs = []cron.RunLog{}
	}
	out := cmd.OutOrStdout()
	if cronJSON(cmd) {
		return writeCronJSON(out, logs)
	}
	if len(logs) == 0 {
		fmt.Fprintf(out, "no runs recorded for %s\n", resolved)
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN AT\tRESULT\tDETAIL")
	for _, l := range logs {
		result, detail := "ok", l.Output
		if !l.Success {
			result, detail = "failed", l.Error
		}
		detail = strings.ReplaceAll(strings.TrimSpace(detail), "\n", " ")
		if r := []rune(detail); len(r) > 80 {
			detail = string(r[:80]) + "…"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", fmtCronTime(l.RunAt), result, detail)
	}
	return tw.Flush()
}

// newCronCommand builds a fresh `cron` command tree (tests execute their
// own tree so flag state never leaks between runs).
func newCronCommand() *cobra.Command {
	root := newCronRootCmd()
	root.PersistentFlags().Bool("json", false, "Print machine-readable JSON to stdout")

	add := newCronAddCmd()
	add.Flags().String("schedule", "", `5-field cron expression, e.g. "*/15 * * * *" (required)`)
	add.Flags().String("command", "", "command the daemon runs when the job fires (required)")
	add.Flags().String("prompt", "", "alias for --command")
	add.Flags().String("name", "", "human-readable name (default: start of the command)")
	add.Flags().String("timezone", "", "IANA timezone for the schedule, e.g. America/New_York (default: UTC)")
	add.Flags().Int("max-retries", defaultCronMaxRetries, "consecutive failures allowed before the job is marked failed")

	runs := newCronRunsCmd()
	runs.Flags().Int("limit", 20, "maximum number of runs to show")

	root.AddCommand(
		newCronListCmd(),
		add,
		newCronRmCmd(),
		cronToggleCmd("pause", "Pause a cron job (it stays registered but does not fire)", true),
		cronToggleCmd("resume", "Resume a paused cron job", false),
		runs,
	)
	// Runtime errors (bad schedule, unknown id) shouldn't dump usage.
	for _, c := range root.Commands() {
		c.SilenceUsage = true
	}
	return root
}

func init() {
	rootCmd.AddCommand(newCronCommand())
}
