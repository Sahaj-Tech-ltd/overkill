package config

import "time"

// OrchestrationConfig tunes the multi-agent exclusives: LATS multi-branch
// races, contract-driven children and file-state conflict detection. Every
// field is optional; the Effective* methods return the documented default
// for a zero value (docs/orchestration.md lists the keys).
type OrchestrationConfig struct {
	LATS      LATSConfig      `toml:"lats"`
	Contracts ContractsConfig `toml:"contracts"`
	FileState FileStateConfig `toml:"file_state"`
}

// LATSConfig is [orchestration.lats].
type LATSConfig struct {
	// DefaultBranches is how many branches /lats and lats_race run when the
	// caller gives no count. Default 2.
	DefaultBranches int `toml:"default_branches"`
	// MaxBranches caps the branches of one race. Default 4.
	MaxBranches int `toml:"max_branches"`
	// BranchTimeoutSeconds bounds each branch. Default 600.
	BranchTimeoutSeconds int `toml:"branch_timeout_seconds"`
	// BranchMaxSteps bounds each branch agent's model calls. Default 30.
	BranchMaxSteps int `toml:"branch_max_steps"`
	// CancelLosersOnWin stops the other branches as soon as one completes
	// with a positive score. Default true.
	CancelLosersOnWin *bool `toml:"cancel_losers_on_win"`
	// CheckCommand, when set, runs in every finished branch's worktree
	// (sh -c, or cmd /C on Windows without sh); passing adds CheckWeight to
	// the branch score; failing subtracts it and caps the score at 0, so a
	// branch whose check fails never wins. Default empty (no check).
	CheckCommand string `toml:"check_command"`
	// CheckTimeoutSeconds bounds CheckCommand. Default 300.
	CheckTimeoutSeconds int `toml:"check_timeout_seconds"`
	// CheckWeight is the score added or subtracted by CheckCommand.
	// Default 1.0.
	CheckWeight float64 `toml:"check_weight"`
	// MergeWinner merges the winning branch into the checked-out branch
	// when the merge is clean. Default false: the winner stays on its own
	// overkill/delegate/... branch for review.
	MergeWinner bool `toml:"merge_winner"`
	// KeepLosers keeps losing branches instead of deleting them. Default
	// false.
	KeepLosers bool `toml:"keep_losers"`
}

// ContractsConfig is [orchestration.contracts].
type ContractsConfig struct {
	// TurnMaxSteps bounds a contract child's tool loop per turn. Default 25.
	TurnMaxSteps int `toml:"turn_max_steps"`
	// DefaultSteps is the turn budget for contracts that set no
	// budget.steps. Default 20.
	DefaultSteps int `toml:"default_steps"`
}

// FileStateConfig is [orchestration.file_state].
type FileStateConfig struct {
	// Alerts writes each detected conflict to the alert store (shown in
	// the desktop's Alerts list). Default true.
	Alerts *bool `toml:"alerts"`
	// History is how many recent conflicts each session keeps for
	// orchestration.status. Default 200.
	History int `toml:"history"`
}

func intOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func boolOr(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

// EffectiveDefaultBranches returns DefaultBranches or 2, never above the cap.
func (c LATSConfig) EffectiveDefaultBranches() int {
	return min(intOr(c.DefaultBranches, 2), c.EffectiveMaxBranches())
}

// EffectiveMaxBranches returns MaxBranches or 4 (at least 2).
func (c LATSConfig) EffectiveMaxBranches() int { return max(intOr(c.MaxBranches, 4), 2) }

// EffectiveBranchTimeout returns BranchTimeoutSeconds or 10 minutes.
func (c LATSConfig) EffectiveBranchTimeout() time.Duration {
	return time.Duration(intOr(c.BranchTimeoutSeconds, 600)) * time.Second
}

// EffectiveBranchMaxSteps returns BranchMaxSteps or 30.
func (c LATSConfig) EffectiveBranchMaxSteps() int { return intOr(c.BranchMaxSteps, 30) }

// EffectiveCancelLosersOnWin returns CancelLosersOnWin or true.
func (c LATSConfig) EffectiveCancelLosersOnWin() bool { return boolOr(c.CancelLosersOnWin, true) }

// EffectiveCheckTimeout returns CheckTimeoutSeconds or 5 minutes.
func (c LATSConfig) EffectiveCheckTimeout() time.Duration {
	return time.Duration(intOr(c.CheckTimeoutSeconds, 300)) * time.Second
}

// EffectiveCheckWeight returns CheckWeight or 1.0.
func (c LATSConfig) EffectiveCheckWeight() float64 {
	if c.CheckWeight > 0 {
		return c.CheckWeight
	}
	return 1.0
}

// EffectiveTurnMaxSteps returns TurnMaxSteps or 25.
func (c ContractsConfig) EffectiveTurnMaxSteps() int { return intOr(c.TurnMaxSteps, 25) }

// EffectiveDefaultSteps returns DefaultSteps or 20.
func (c ContractsConfig) EffectiveDefaultSteps() int { return intOr(c.DefaultSteps, 20) }

// EffectiveAlerts returns Alerts or true.
func (c FileStateConfig) EffectiveAlerts() bool { return boolOr(c.Alerts, true) }

// EffectiveHistory returns History or 200.
func (c FileStateConfig) EffectiveHistory() int { return intOr(c.History, 200) }
