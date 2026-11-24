package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/cron"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
)

// fakeCronStore is an in-memory cronRunLogStore (no Postgres).
type fakeCronStore struct {
	mu   sync.Mutex
	jobs map[string]cron.Job
	logs map[string][]cron.RunLog
}

func newFakeCronStore() *fakeCronStore {
	return &fakeCronStore{jobs: map[string]cron.Job{}, logs: map[string][]cron.RunLog{}}
}

func (f *fakeCronStore) SaveJob(_ context.Context, j *cron.Job) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs[j.ID] = *j
	return nil
}

func (f *fakeCronStore) LoadJobs(_ context.Context) ([]cron.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]cron.Job, 0, len(f.jobs))
	for _, j := range f.jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out, nil
}

func (f *fakeCronStore) DeleteJob(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.jobs[id]; !ok {
		return cron.ErrJobNotFound
	}
	delete(f.jobs, id)
	delete(f.logs, id)
	return nil
}

func (f *fakeCronStore) GetRunLogs(_ context.Context, id string, limit int) ([]cron.RunLog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	logs := f.logs[id]
	if len(logs) > limit {
		logs = logs[:limit]
	}
	return append([]cron.RunLog(nil), logs...), nil
}

func (f *fakeCronStore) job(id string) (cron.Job, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	return j, ok
}

// fakeDaemonCaller dispatches RPCs to the real cron handlers in-process,
// with the same JSON round-trip and error mapping as daemon.Client.
type fakeDaemonCaller struct {
	handlers map[string]daemon.Handler
	down     bool
	calls    []string
}

func (c *fakeDaemonCaller) Call(op string, params any) (json.RawMessage, error) {
	c.calls = append(c.calls, op)
	if c.down {
		return nil, daemon.ErrDaemonDown
	}
	h, ok := c.handlers[op]
	if !ok {
		return nil, &daemon.RPCError{Code: "unknown_op", Message: "unknown op: " + op}
	}
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	resp, err := h(context.Background(), daemon.Request{Op: op, Params: raw})
	if err != nil {
		return nil, &daemon.RPCError{Code: "internal", Message: err.Error()}
	}
	if resp.Err != "" {
		return nil, &daemon.RPCError{Code: resp.Code, Message: resp.Err}
	}
	return resp.Result, nil
}

func newTestScheduler(t *testing.T, store cron.JobStore) *cron.Scheduler {
	t.Helper()
	s, err := cron.NewScheduler(cron.Config{Store: store})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	return s
}

// withCronSeams points the CLI at the given daemon caller and store.
// A nil store makes any database access fail the test.
func withCronSeams(t *testing.T, caller cronRPCCaller, store *fakeCronStore) {
	t.Helper()
	prevClient, prevStore, prevProc := cronDaemonClient, cronOpenStore, cronDaemonProcess
	t.Cleanup(func() { cronDaemonClient, cronOpenStore, cronDaemonProcess = prevClient, prevStore, prevProc })
	cronDaemonClient = func() (cronRPCCaller, error) { return caller, nil }
	cronDaemonProcess = func() (int, bool) { return 0, false }
	cronOpenStore = func(*cobra.Command) (cronRunLogStore, func() error, error) {
		if store == nil {
			t.Fatalf("database fallback used unexpectedly")
		}
		return store, func() error { return nil }, nil
	}
}

func runCronCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	c := newCronCommand()
	c.SilenceUsage, c.SilenceErrors = true, true
	var out, errOut bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), errOut.String(), err
}

// decodeSingleJSON asserts stdout is exactly one JSON value.
func decodeSingleJSON(t *testing.T, stdout string, v any) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	if err := dec.Decode(v); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if dec.More() {
		t.Fatalf("stdout has more than one JSON value:\n%s", stdout)
	}
}

func TestBuildCronJob(t *testing.T) {
	two := 2
	neg := -1
	cases := []struct {
		name    string
		req     cronAddRequest
		wantErr string
	}{
		{"ok", cronAddRequest{Schedule: "*/5 * * * *", Command: "echo hi"}, ""},
		{"ok tz", cronAddRequest{Schedule: "0 9 * * 1-5", Command: "echo hi", Timezone: "UTC", MaxRetries: &two}, ""},
		{"empty schedule", cronAddRequest{Command: "echo"}, "schedule is required"},
		{"four fields", cronAddRequest{Schedule: "* * * *", Command: "echo"}, "expected 5 fields"},
		{"out of range", cronAddRequest{Schedule: "61 * * * *", Command: "echo"}, "out of range"},
		{"descriptor unsupported", cronAddRequest{Schedule: "@daily", Command: "echo"}, "expected 5 fields"},
		{"empty command", cronAddRequest{Schedule: "* * * * *", Command: "  "}, "command is required"},
		{"shell metachar", cronAddRequest{Schedule: "* * * * *", Command: "echo a; rm -rf /"}, "dangerous"},
		{"bad tz", cronAddRequest{Schedule: "* * * * *", Command: "echo", Timezone: "Mars/Olympus"}, "timezone"},
		{"negative retries", cronAddRequest{Schedule: "* * * * *", Command: "echo", MaxRetries: &neg}, "max retries"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, err := buildCronJob(tc.req)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !errors.Is(err, cron.ErrInvalidJob) {
				t.Fatalf("err = %v, want ErrInvalidJob containing %q (job %+v)", err, tc.wantErr, job)
			}
		})
	}

	job, err := buildCronJob(cronAddRequest{Schedule: " 0   9 * * * ", Command: "echo a fairly long command that exceeds forty characters"})
	if err != nil {
		t.Fatal(err)
	}
	if job.Schedule != "0 9 * * *" || job.MaxRetries != defaultCronMaxRetries || job.ExecutionStyle != cron.StyleMain || job.Status != cron.StatusActive {
		t.Fatalf("defaults not applied: %+v", job)
	}
	if len([]rune(job.Name)) != 40 {
		t.Fatalf("default name should be first 40 chars of command, got %q", job.Name)
	}
}

func TestCronRPC_RoundTrip(t *testing.T) {
	store := newFakeCronStore()
	sched := newTestScheduler(t, store)
	b := rpcCronBackend{client: &fakeDaemonCaller{handlers: cronHandlers(sched)}}

	job, err := b.Add(cronAddRequest{Name: "n", Schedule: "*/10 * * * *", Command: "echo hi", Timezone: "UTC"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if job.ID == "" || job.NextRun.IsZero() || job.Status != cron.StatusActive {
		t.Fatalf("bad created job: %+v", job)
	}
	if _, ok := sched.GetJob(job.ID); !ok {
		t.Fatal("job not in live scheduler")
	}
	if _, ok := store.job(job.ID); !ok {
		t.Fatal("job not persisted by scheduler")
	}

	jobs, err := b.List()
	if err != nil || len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("list = %+v, %v", jobs, err)
	}

	prefix := job.ID[:8]
	paused, err := b.Pause(prefix)
	if err != nil || paused.Status != cron.StatusPaused || paused.ID != job.ID {
		t.Fatalf("pause = %+v, %v", paused, err)
	}
	if sj, _ := store.job(job.ID); sj.Status != cron.StatusPaused {
		t.Fatalf("pause not persisted: %s", sj.Status)
	}
	resumed, err := b.Resume(job.ID)
	if err != nil || resumed.Status != cron.StatusActive || !resumed.NextRun.After(time.Now()) {
		t.Fatalf("resume = %+v, %v", resumed, err)
	}

	_, err = b.Pause("does-not-exist")
	var rpcErr *daemon.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "not_found" {
		t.Fatalf("pause unknown: want not_found RPCError, got %v", err)
	}
	_, err = b.Add(cronAddRequest{Schedule: "nope", Command: "echo"})
	if !errors.As(err, &rpcErr) || rpcErr.Code != "invalid" {
		t.Fatalf("add invalid: want invalid RPCError, got %v", err)
	}

	res, err := b.Remove(prefix)
	if err != nil || !res.Removed || res.ID != job.ID {
		t.Fatalf("remove = %+v, %v", res, err)
	}
	if len(sched.ListJobs()) != 0 {
		t.Fatal("job still in live scheduler after remove")
	}
	if _, ok := store.job(job.ID); ok {
		t.Fatal("job still in store after remove")
	}
}

func TestCronService_AmbiguousPrefix(t *testing.T) {
	sched := newTestScheduler(t, nil)
	for _, id := range []string{"abc-1", "abc-2"} {
		if err := sched.AddJob(&cron.Job{ID: id, Schedule: "* * * * *", Command: "echo"}); err != nil {
			t.Fatal(err)
		}
	}
	svc := cronService{sched: sched}
	_, err := svc.resolve("abc")
	if !errors.Is(err, errCronAmbiguousID) {
		t.Fatalf("want ambiguous, got %v", err)
	}
	if resp := cronErrResponse(err); resp.Code != "ambiguous" {
		t.Fatalf("code = %q", resp.Code)
	}
	if got, err := svc.resolve("abc-2"); err != nil || got != "abc-2" {
		t.Fatalf("exact resolve = %q, %v", got, err)
	}
	if resp := cronErrResponse(cron.ErrJobNotFound); resp.Code != "not_found" {
		t.Fatalf("code = %q", resp.Code)
	}
}

func TestCronCLI_UsesDaemonWhenRunning(t *testing.T) {
	sched := newTestScheduler(t, newFakeCronStore())
	caller := &fakeDaemonCaller{handlers: cronHandlers(sched)}
	withCronSeams(t, caller, nil) // DB must not be touched

	stdout, stderr, err := runCronCLI(t, "add", "--schedule", "0 * * * *", "--prompt", "echo hourly", "--name", "hourly", "--json")
	if err != nil {
		t.Fatalf("add: %v (stderr %s)", err, stderr)
	}
	var created cronJobView
	decodeSingleJSON(t, stdout, &created)
	if created.Name != "hourly" || created.Command != "echo hourly" || created.Schedule != "0 * * * *" || created.Paused || created.NextRun == nil || created.LastRun != nil || created.MaxRetries != 3 {
		t.Fatalf("unexpected created job: %+v", created)
	}
	if stderr != "" {
		t.Fatalf("daemon path should not print fallback note, got %q", stderr)
	}
	if _, ok := sched.GetJob(created.ID); !ok {
		t.Fatal("add did not reach the live scheduler")
	}

	stdout, _, err = runCronCLI(t, "pause", created.ID[:6], "--json")
	if err != nil {
		t.Fatalf("pause: %v", err)
	}
	var paused cronJobView
	decodeSingleJSON(t, stdout, &paused)
	if !paused.Paused || paused.Status != "paused" {
		t.Fatalf("pause json: %+v", paused)
	}

	stdout, _, err = runCronCLI(t, "list", "--json")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var list []map[string]any
	decodeSingleJSON(t, stdout, &list)
	if len(list) != 1 {
		t.Fatalf("list len = %d", len(list))
	}
	for _, key := range []string{"id", "name", "schedule", "timezone", "command", "status", "paused", "next_run", "last_run", "run_count", "failure_count", "max_retries", "created_at", "execution_style"} {
		if _, ok := list[0][key]; !ok {
			t.Errorf("list item missing %q: %v", key, list[0])
		}
	}

	stdout, _, err = runCronCLI(t, "rm", created.ID, "--json")
	if err != nil {
		t.Fatalf("rm: %v", err)
	}
	var removed cronRemoveResult
	decodeSingleJSON(t, stdout, &removed)
	if !removed.Removed || removed.ID != created.ID || len(sched.ListJobs()) != 0 {
		t.Fatalf("rm result %+v, remaining %d", removed, len(sched.ListJobs()))
	}

	if _, _, err = runCronCLI(t, "resume", "missing"); err == nil || !strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "daemon:") {
		t.Fatalf("resume missing: want clean not-found error, got %v", err)
	}
}

func TestCronCLI_FallsBackToStoreWhenDaemonDown(t *testing.T) {
	store := newFakeCronStore()
	withCronSeams(t, &fakeDaemonCaller{down: true}, store)

	stdout, stderr, err := runCronCLI(t, "add", "--schedule", "30 8 * * *", "--command", "echo morning", "--timezone", "UTC", "--json")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	var created cronJobView
	decodeSingleJSON(t, stdout, &created)
	if !strings.Contains(stderr, "daemon not running") {
		t.Fatalf("expected fallback note on stderr, got %q", stderr)
	}
	stored, ok := store.job(created.ID)
	if !ok || stored.NextRun.IsZero() || stored.Status != cron.StatusActive || stored.MaxRetries != 3 {
		t.Fatalf("job not persisted correctly: %+v", stored)
	}

	// A daemon starting afterwards loads the job, ready to fire.
	daemonSched := newTestScheduler(t, store)
	if j, ok := daemonSched.GetJob(created.ID); !ok || j.NextRun.IsZero() {
		t.Fatalf("daemon scheduler did not load fallback job: %+v", j)
	}

	if _, _, err := runCronCLI(t, "pause", created.ID); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if j, _ := store.job(created.ID); j.Status != cron.StatusPaused {
		t.Fatalf("pause not persisted: %s", j.Status)
	}
	stdout, _, err = runCronCLI(t, "resume", created.ID, "--json")
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	var resumed cronJobView
	decodeSingleJSON(t, stdout, &resumed)
	if resumed.Paused || resumed.NextRun == nil {
		t.Fatalf("resume json: %+v", resumed)
	}

	stdout, _, err = runCronCLI(t, "list", "--json")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var list []cronJobView
	decodeSingleJSON(t, stdout, &list)
	if len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %+v", list)
	}

	if _, _, err := runCronCLI(t, "rm", created.ID); err != nil {
		t.Fatalf("rm: %v", err)
	}
	if _, ok := store.job(created.ID); ok {
		t.Fatal("rm did not delete from store")
	}

	stdout, _, err = runCronCLI(t, "list", "--json")
	if err != nil || strings.TrimSpace(stdout) != "[]" {
		t.Fatalf("empty list should print [], got %q (%v)", stdout, err)
	}
}

func TestCronCLI_UnknownOpFallsBack(t *testing.T) {
	store := newFakeCronStore()
	// Daemon reachable but built without cron handlers.
	withCronSeams(t, &fakeDaemonCaller{handlers: map[string]daemon.Handler{}}, store)
	_, stderr, err := runCronCLI(t, "add", "--schedule", "* * * * *", "--command", "echo x")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if !strings.Contains(stderr, "restart the daemon") {
		t.Fatalf("expected restart note, got %q", stderr)
	}
	if jobs, _ := store.LoadJobs(context.Background()); len(jobs) != 1 {
		t.Fatalf("store has %d jobs", len(jobs))
	}
}

func TestCronCLI_WarnsWhenDaemonUpButSocketUnreachable(t *testing.T) {
	store := newFakeCronStore()
	withCronSeams(t, &fakeDaemonCaller{down: true}, store)
	cronDaemonProcess = func() (int, bool) { return 4242, true }
	_, stderr, err := runCronCLI(t, "add", "--schedule", "* * * * *", "--command", "echo x")
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if !strings.Contains(stderr, "daemon process 4242 is running") {
		t.Fatalf("expected split-brain warning, got %q", stderr)
	}
}

func TestCronCLI_AddValidationNeedsNoBackend(t *testing.T) {
	caller := &fakeDaemonCaller{down: true}
	withCronSeams(t, caller, nil)
	for _, args := range [][]string{
		{"add", "--schedule", "bad", "--command", "echo"},
		{"add", "--command", "echo"},
		{"add", "--schedule", "* * * * *"},
		{"add", "--schedule", "* * * * *", "--command", "a", "--prompt", "b"},
	} {
		if _, _, err := runCronCLI(t, args...); err == nil {
			t.Errorf("%v: expected error", args)
		}
	}
	if len(caller.calls) != 0 {
		t.Fatalf("invalid input reached the daemon: %v", caller.calls)
	}
}

func TestCronCLI_Runs(t *testing.T) {
	store := newFakeCronStore()
	_ = store.SaveJob(context.Background(), &cron.Job{ID: "job-1234", Schedule: "* * * * *", Command: "echo", Status: cron.StatusActive})
	now := time.Now().UTC()
	store.logs["job-1234"] = []cron.RunLog{
		{ID: 2, JobID: "job-1234", Success: false, Error: "boom", RunAt: now},
		{ID: 1, JobID: "job-1234", Success: true, RunAt: now.Add(-time.Minute)},
	}
	withCronSeams(t, &fakeDaemonCaller{down: true}, store)

	stdout, _, err := runCronCLI(t, "runs", "job-12", "--limit", "1", "--json")
	if err != nil {
		t.Fatalf("runs: %v", err)
	}
	var logs []map[string]any
	decodeSingleJSON(t, stdout, &logs)
	if len(logs) != 1 || logs[0]["error"] != "boom" || logs[0]["success"] != false {
		t.Fatalf("runs json = %v", logs)
	}
	for _, key := range []string{"id", "job_id", "output", "error", "success", "run_at"} {
		if _, ok := logs[0][key]; !ok {
			t.Errorf("run log missing %q", key)
		}
	}

	_ = store.SaveJob(context.Background(), &cron.Job{ID: "other", Schedule: "* * * * *", Command: "echo", Status: cron.StatusActive})
	stdout, _, err = runCronCLI(t, "runs", "other", "--json")
	if err != nil || strings.TrimSpace(stdout) != "[]" {
		t.Fatalf("no runs should print [], got %q (%v)", stdout, err)
	}
	if _, _, err := runCronCLI(t, "runs", "missing"); err == nil {
		t.Fatal("runs for unknown job should fail")
	}
	stdout, _, err = runCronCLI(t, "runs", "job-1234")
	if err != nil || !strings.Contains(stdout, "failed") || !strings.Contains(stdout, "boom") {
		t.Fatalf("runs table = %q (%v)", stdout, err)
	}
}

// TestCronRPC_OverDaemonSocket exercises registerCronHandlers through the
// real daemon socket server and client.
func TestCronRPC_OverDaemonSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "okc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	srv := daemon.NewServer(sock)
	sched := newTestScheduler(t, newFakeCronStore())
	registerCronHandlers(srv, sched)
	if err := srv.Start(); err != nil {
		t.Skipf("unix socket unavailable: %v", err)
	}
	t.Cleanup(srv.Stop)

	b := rpcCronBackend{client: daemon.NewClient(sock)}
	job, err := b.Add(cronAddRequest{Schedule: "15 3 * * *", Command: "echo nightly"})
	if err != nil {
		t.Fatalf("add over socket: %v", err)
	}
	jobs, err := b.List()
	if err != nil || len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("list over socket = %+v, %v", jobs, err)
	}
	if _, err := b.Remove(job.ID); err != nil {
		t.Fatalf("remove over socket: %v", err)
	}
	if len(sched.ListJobs()) != 0 {
		t.Fatal("remove did not reach scheduler")
	}
}
