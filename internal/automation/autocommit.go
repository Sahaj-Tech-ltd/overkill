// Package automation — religious commits per stage (master plan §4.8).
//
// AutoCommitter runs `git add -A && git commit -m <msg>` after named
// stages (test-pass, build-green, lint-clean) so the user can `git reset`
// to any milestone without losing intermediate work.
//
// Opt-in (off by default). The autocommit_stage tool calls Commit(stageName);
// stages come from config [autocommit] (see config.AutoCommitConfig) and can
// be switched live from the desktop Exclusives panel via config.update.
package automation

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// Stage names that the agent / wave runners can fire commits at.
const (
	StageTestPass     = "test-pass"
	StageBuildGreen   = "build-green"
	StageLintClean    = "lint-clean"
	StagePatchApplied = "patch-applied"
)

// CommitRunner runs `git -C dir add -A && git -C dir commit -m msg`.
// Returned bool reports whether the commit produced output (false = nothing
// to commit, treated as success).
type CommitRunner func(ctx context.Context, dir, msg string) (committed bool, err error)

// DefaultCommitRunner shells out to git.
func DefaultCommitRunner(ctx context.Context, dir, msg string) (bool, error) {
	add := exec.CommandContext(ctx, "git", "add", "-A")
	add.Dir = dir
	if out, err := add.CombinedOutput(); err != nil {
		return false, fmt.Errorf("git add: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	// Nothing staged means nothing to commit: success without a commit. This
	// does not depend on git's (localised) "nothing to commit" message.
	staged := exec.CommandContext(ctx, "git", "diff", "--cached", "--quiet")
	staged.Dir = dir
	if err := staged.Run(); err == nil {
		return false, nil
	} else if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return false, fmt.Errorf("git diff --cached: %w", err)
	}
	// git commit refuses empty commits by default. (It has no
	// --allow-empty=false form: that is a usage error, exit 129.)
	commit := exec.CommandContext(ctx, "git", "commit", "-m", msg)
	commit.Dir = dir
	out, err := commit.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "nothing to commit") {
			return false, nil
		}
		return false, fmt.Errorf("git commit: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// AutoCommitter is the per-session committer.
type AutoCommitter struct {
	mu      sync.Mutex
	repoDir string
	runner  CommitRunner
	enabled map[string]bool
	timeout time.Duration
}

// DefaultCommitTimeout bounds one add+commit when SetTimeout was not called.
// The runtime passes autocommit.timeout_seconds from config.
const DefaultCommitTimeout = 30 * time.Second

// Stages lists every stage name autocommit_stage accepts, in display order.
var Stages = []string{StageTestPass, StageBuildGreen, StageLintClean, StagePatchApplied}

// NewAutoCommitter wires a runner and a per-stage enable map. Pass nil
// runner to use DefaultCommitRunner. Pass nil enabled map to start with
// all stages disabled (caller flips on what they want).
func NewAutoCommitter(repoDir string, runner CommitRunner, enabled map[string]bool) *AutoCommitter {
	if runner == nil {
		runner = DefaultCommitRunner
	}
	if enabled == nil {
		enabled = map[string]bool{}
	}
	return &AutoCommitter{repoDir: repoDir, runner: runner, enabled: enabled, timeout: DefaultCommitTimeout}
}

// SetEnabled flips an individual stage.
func (c *AutoCommitter) SetEnabled(stage string, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.enabled[stage] = on
}

// Enabled reports whether a stage is set to fire.
func (c *AutoCommitter) Enabled(stage string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled[stage]
}

// Commit runs the commit if the stage is enabled. Skips silently otherwise.
// Returns (committed, error). committed=false with nil err means
// "stage disabled" or "nothing changed".
func (c *AutoCommitter) Commit(ctx context.Context, stage, summary string) (bool, error) {
	if !c.Enabled(stage) {
		return false, nil
	}
	msg := fmt.Sprintf("autocommit(%s): %s", stage, summary)
	c.mu.Lock()
	timeout := c.timeout
	c.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return c.runner(cctx, c.repoDir, msg)
}

// SetTimeout bounds each add+commit. Non-positive values restore the default.
func (c *AutoCommitter) SetTimeout(d time.Duration) {
	if d <= 0 {
		d = DefaultCommitTimeout
	}
	c.mu.Lock()
	c.timeout = d
	c.mu.Unlock()
}

// ApplyStages sets every stage named in stages (true = enabled). Stages not
// in the map keep their current setting.
func (c *AutoCommitter) ApplyStages(stages map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for stage, on := range stages {
		c.enabled[stage] = on
	}
}

// EnabledStages returns the enabled stages in Stages order, then any other
// enabled names sorted, so callers can tell the model what will commit.
func (c *AutoCommitter) EnabledStages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	known := map[string]bool{}
	for _, stage := range Stages {
		known[stage] = true
		if c.enabled[stage] {
			out = append(out, stage)
		}
	}
	var extra []string
	for stage, on := range c.enabled {
		if on && !known[stage] {
			extra = append(extra, stage)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

// RepoDir returns the repository directory commits are made in.
func (c *AutoCommitter) RepoDir() string { return c.repoDir }
