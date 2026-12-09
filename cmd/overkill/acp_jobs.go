package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/acp"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/daemon"
)

// acpJobWorkers is acp.job_workers with its documented default of 1.
func acpJobWorkers(c *config.Config) int {
	if c == nil || c.ACP.JobWorkers < 1 {
		return 1
	}
	return c.ACP.JobWorkers
}

// acpJobRunner is the daemon.RunFunc behind ACP /v1/jobs. Each job runs its
// intent as one turn in a fresh persisted session (the same path /v1/messages
// takes with no session_id), records that session on the job so clients can
// open the transcript, and fails the job when the turn reports an error.
func acpJobRunner(resolve func(context.Context, string) (acp.Sender, error), recordSession func(ctx context.Context, jobID, sessionID string) error) daemon.RunFunc {
	return func(ctx context.Context, job daemon.Job) error {
		if resolve == nil {
			return errors.New("acp jobs: no session runtime")
		}
		sender, err := resolve(ctx, job.SessionID)
		if err != nil {
			return fmt.Errorf("acp jobs: open session: %w", err)
		}
		if recordSession != nil && job.SessionID == "" {
			_ = recordSession(context.Background(), job.ID, sender.SessionID())
		}
		events, err := sender.StreamACP(ctx, job.Intent)
		if err != nil {
			return fmt.Errorf("acp jobs: start turn: %w", err)
		}
		var turnErr error
		for ev := range events {
			if ev.Type != acp.AgentEventError {
				continue
			}
			msg := strings.TrimSpace(ev.Content)
			if ev.Error != nil {
				msg = ev.Error.Error()
			}
			if msg == "" {
				msg = "turn failed"
			}
			turnErr = errors.New(msg)
		}
		return turnErr
	}
}
