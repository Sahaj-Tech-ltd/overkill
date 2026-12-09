// Package main — cron RPC. Exposes the daemon's live cron scheduler to
// CLI clients over the daemon socket so `overkill cron add/rm/pause/
// resume` mutate the in-memory schedule (and persist through it) instead
// of writing rows the running daemon would never see. Ops:
// cron.add, cron.list, cron.remove, cron.pause, cron.resume.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/cron"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
)

// cronScheduler is the subset of *cron.Scheduler the cron service needs.
// Tests substitute a fake.
type cronScheduler interface {
	AddJob(job *cron.Job) error
	RemoveJob(id string) error
	PauseJob(id string) error
	ResumeJob(id string) error
	GetJob(id string) (*cron.Job, bool)
	ListJobs() []*cron.Job
}

// cronAddRequest is the wire + CLI shape for creating a job.
type cronAddRequest struct {
	Name       string `json:"name,omitempty"`
	Schedule   string `json:"schedule"`
	Command    string `json:"command"`
	Timezone   string `json:"timezone,omitempty"`
	MaxRetries *int   `json:"max_retries,omitempty"`
}

type cronIDRequest struct {
	ID string `json:"id"`
}

type cronRemoveResult struct {
	ID      string `json:"id"`
	Removed bool   `json:"removed"`
}

// errCronAmbiguousID is returned when an ID prefix matches several jobs.
var errCronAmbiguousID = errors.New("cron: ambiguous job id prefix")

const defaultCronMaxRetries = 3

// buildCronJob validates an add request with the same parser and
// command checks the scheduler/executor use, and fills defaults.
func buildCronJob(req cronAddRequest) (*cron.Job, error) {
	schedule := strings.Join(strings.Fields(req.Schedule), " ")
	if schedule == "" {
		return nil, fmt.Errorf("%w: schedule is required", cron.ErrInvalidJob)
	}
	if _, err := cron.ParseCron(schedule); err != nil {
		return nil, fmt.Errorf("%w: schedule %q: %v (expected 5 fields: minute hour day-of-month month day-of-week)", cron.ErrInvalidJob, schedule, err)
	}
	command := strings.TrimSpace(req.Command)
	if command == "" {
		return nil, fmt.Errorf("%w: command is required", cron.ErrInvalidJob)
	}
	// The executor refuses these at fire time; reject them up front so a
	// job that can never succeed isn't created.
	if err := validateShellCommand(command); err != nil {
		return nil, fmt.Errorf("%w: %v", cron.ErrInvalidJob, err)
	}
	tz := strings.TrimSpace(req.Timezone)
	if tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return nil, fmt.Errorf("%w: timezone %q: %v", cron.ErrInvalidJob, tz, err)
		}
	}
	maxRetries := defaultCronMaxRetries
	if req.MaxRetries != nil {
		if *req.MaxRetries < 0 {
			return nil, fmt.Errorf("%w: max retries must be >= 0", cron.ErrInvalidJob)
		}
		maxRetries = *req.MaxRetries
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = command
		if r := []rune(name); len(r) > 40 {
			name = string(r[:40])
		}
	}
	return &cron.Job{
		Name:           name,
		Schedule:       schedule,
		Timezone:       tz,
		Command:        command,
		ExecutionStyle: cron.StyleMain,
		Status:         cron.StatusActive,
		MaxRetries:     maxRetries,
		Metadata:       map[string]string{},
	}, nil
}

// cronService implements the cron operations on top of a scheduler. The
// daemon wraps its live scheduler; the CLI fallback wraps an unstarted
// scheduler backed by the Postgres store (which persists every mutation).
type cronService struct {
	sched cronScheduler
}

func (s cronService) list() []cron.Job {
	jobs := s.sched.ListJobs()
	out := make([]cron.Job, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, *j)
	}
	sort.Slice(out, func(a, b int) bool {
		if !out[a].CreatedAt.Equal(out[b].CreatedAt) {
			return out[a].CreatedAt.Before(out[b].CreatedAt)
		}
		return out[a].ID < out[b].ID
	})
	return out
}

func (s cronService) add(req cronAddRequest) (cron.Job, error) {
	job, err := buildCronJob(req)
	if err != nil {
		return cron.Job{}, err
	}
	if err := s.sched.AddJob(job); err != nil {
		return cron.Job{}, err
	}
	if got, ok := s.sched.GetJob(job.ID); ok {
		return *got, nil
	}
	return cron.Job{}, fmt.Errorf("cron: job %s vanished after add", job.ID)
}

// resolve accepts a full job ID or a unique prefix of one.
func (s cronService) resolve(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("%w: id is required", cron.ErrInvalidJob)
	}
	if _, ok := s.sched.GetJob(id); ok {
		return id, nil
	}
	var matches []string
	for _, j := range s.sched.ListJobs() {
		if strings.HasPrefix(j.ID, id) {
			matches = append(matches, j.ID)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("%w: %q", cron.ErrJobNotFound, id)
	case 1:
		return matches[0], nil
	default:
		sort.Strings(matches)
		return "", fmt.Errorf("%w %q: matches %s", errCronAmbiguousID, id, strings.Join(matches, ", "))
	}
}

func (s cronService) get(id string) (cron.Job, error) {
	resolved, err := s.resolve(id)
	if err != nil {
		return cron.Job{}, err
	}
	j, ok := s.sched.GetJob(resolved)
	if !ok {
		return cron.Job{}, fmt.Errorf("%w: %q", cron.ErrJobNotFound, id)
	}
	return *j, nil
}

func (s cronService) remove(id string) (cronRemoveResult, error) {
	resolved, err := s.resolve(id)
	if err != nil {
		return cronRemoveResult{}, err
	}
	if err := s.sched.RemoveJob(resolved); err != nil {
		return cronRemoveResult{}, err
	}
	return cronRemoveResult{ID: resolved, Removed: true}, nil
}

func (s cronService) setPaused(id string, paused bool) (cron.Job, error) {
	resolved, err := s.resolve(id)
	if err != nil {
		return cron.Job{}, err
	}
	if paused {
		err = s.sched.PauseJob(resolved)
	} else {
		err = s.sched.ResumeJob(resolved)
	}
	if err != nil {
		return cron.Job{}, err
	}
	return s.get(resolved)
}

// registerCronHandlers wires cron ops onto the daemon socket. Called
// from runDaemonStart once the scheduler is running.
func registerCronHandlers(srv *daemon.Server, sched cronScheduler) {
	for op, h := range cronHandlers(sched) {
		srv.Register(op, h)
	}
}

func cronHandlers(sched cronScheduler) map[string]daemon.Handler {
	svc := cronService{sched: sched}
	return map[string]daemon.Handler{
		"cron.list": func(_ context.Context, _ daemon.Request) (daemon.Response, error) {
			return cronResult(svc.list(), nil)
		},
		"cron.add": func(_ context.Context, req daemon.Request) (daemon.Response, error) {
			var p cronAddRequest
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return cronErrResponse(fmt.Errorf("%w: cron.add: parse: %v", cron.ErrInvalidJob, err)), nil
			}
			return cronResult(svc.add(p))
		},
		"cron.remove": cronIDHandler("cron.remove", func(id string) (any, error) { return svc.remove(id) }),
		"cron.pause":  cronIDHandler("cron.pause", func(id string) (any, error) { return svc.setPaused(id, true) }),
		"cron.resume": cronIDHandler("cron.resume", func(id string) (any, error) { return svc.setPaused(id, false) }),
	}
}

func cronIDHandler(op string, fn func(id string) (any, error)) daemon.Handler {
	return func(_ context.Context, req daemon.Request) (daemon.Response, error) {
		var p cronIDRequest
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return cronErrResponse(fmt.Errorf("%w: %s: parse: %v", cron.ErrInvalidJob, op, err)), nil
		}
		return cronResult(fn(p.ID))
	}
}

func cronResult(v any, err error) (daemon.Response, error) {
	if err != nil {
		return cronErrResponse(err), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return daemon.Response{}, err
	}
	return daemon.Response{Result: b}, nil
}

// cronErrResponse maps service errors onto machine-readable codes so the
// CLI can tell "not found" from "daemon broken".
func cronErrResponse(err error) daemon.Response {
	code := "internal"
	switch {
	case errors.Is(err, cron.ErrJobNotFound):
		code = "not_found"
	case errors.Is(err, errCronAmbiguousID):
		code = "ambiguous"
	case errors.Is(err, cron.ErrInvalidJob):
		code = "invalid"
	}
	return daemon.Response{Err: err.Error(), Code: code}
}
