package cron

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type runLog struct {
	output, errMsg string
	success        bool
}

func TestFireOutputReachesRunLog(t *testing.T) {
	var logs []runLog
	fail := false
	s, err := NewScheduler(Config{
		OnFireOutput: func(job *Job) (string, error) {
			if fail {
				return "partial output\nboom", errors.New("exit status 1")
			}
			return "hello from cron\n", nil
		},
		OnRunLog: func(job *Job, output, errMsg string, success bool) {
			logs = append(logs, runLog{output, errMsg, success})
		},
	})
	require.NoError(t, err)
	job := &Job{Name: "out", Schedule: "* * * * *", Command: "echo hello", MaxRetries: 3}
	require.NoError(t, s.AddJob(job))

	s.fireJob(job)
	fail = true
	s.fireJob(job)

	require.Len(t, logs, 2)
	assert.Equal(t, runLog{"hello from cron\n", "", true}, logs[0])
	assert.Equal(t, runLog{"partial output\nboom", "exit status 1", false}, logs[1], "a failed run keeps what it printed")
}

func TestFireOutputPanicIsAFailure(t *testing.T) {
	var got runLog
	s, err := NewScheduler(Config{
		OnFireOutput: func(job *Job) (string, error) { panic("bad hook") },
		OnRunLog:     func(job *Job, output, errMsg string, success bool) { got = runLog{output, errMsg, success} },
	})
	require.NoError(t, err)
	job := &Job{Name: "panic", Schedule: "* * * * *", Command: "x", MaxRetries: 3}
	require.NoError(t, s.AddJob(job))
	s.fireJob(job)
	assert.False(t, got.success)
	assert.Contains(t, got.errMsg, "panicked")
}

func TestSuccessResetsFailureCount(t *testing.T) {
	fail := true
	s, err := NewScheduler(Config{
		OnFire: func(job *Job) error {
			if fail {
				return errors.New("fail")
			}
			return nil
		},
	})
	require.NoError(t, err)
	job := &Job{Name: "flaky", Schedule: "* * * * *", Command: "x", MaxRetries: 2}
	require.NoError(t, s.AddJob(job))

	s.fireJob(job)
	s.fireJob(job)
	require.Equal(t, 2, job.FailureCount)
	require.Equal(t, StatusActive, job.Status)

	fail = false
	s.fireJob(job)
	assert.Equal(t, 0, job.FailureCount, "a success ends the failure streak")
	assert.True(t, job.NextRun.After(time.Now()), "back on its normal schedule")

	// Two more failures after the reset must not trip MaxRetries=2.
	fail = true
	s.fireJob(job)
	s.fireJob(job)
	assert.Equal(t, StatusActive, job.Status)
	assert.Equal(t, 120*time.Second, retryBackoff(job), "backoff restarts from the base after a reset")
}

func TestClipRunOutputKeepsTheTail(t *testing.T) {
	assert.Equal(t, "short", clipRunOutput("short"))
	long := strings.Repeat("a", maxRunOutput) + "THE END"
	got := clipRunOutput(long)
	assert.True(t, strings.HasSuffix(got, "THE END"))
	assert.True(t, strings.HasPrefix(got, "[7 bytes cut]\n"))
	assert.LessOrEqual(t, len(got), maxRunOutput+32)

	// A multi-byte rune straddling the cut is not split.
	multi := strings.Repeat("é", maxRunOutput)
	clipped := clipRunOutput(multi)
	body := clipped[strings.Index(clipped, "\n")+1:]
	assert.True(t, strings.HasPrefix(body, "é"))
}
