package cost

import (
	"fmt"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// RollingWindow is the look-back window for cfg.RollingLimitUSD (default 5h).
func RollingWindow(cfg config.CostConfig) time.Duration {
	hrs := cfg.RollingWindowHrs
	if hrs <= 0 {
		hrs = 5
	}
	return time.Duration(hrs) * time.Hour
}

// HasDollarLimits reports whether cfg sets any USD limit.
func HasDollarLimits(cfg config.CostConfig) bool {
	return cfg.DailyLimitUSD > 0 || cfg.PerTaskLimitUSD > 0 || cfg.RollingLimitUSD > 0
}

// EvaluateBudget applies cfg's limits to measured spend: today's (UTC) total,
// the task's (session's) total and the rolling-window total.
func EvaluateBudget(cfg config.CostConfig, daily, task, rolling CostSummary) BudgetStatus {
	warnPct := cfg.WarnAtPercent
	if warnPct == 0 {
		warnPct = 80
	}

	status := BudgetStatus{
		DailyUsed:   daily.TotalUSD,
		DailyLimit:  cfg.DailyLimitUSD,
		TaskUsed:    task.TotalUSD,
		TaskLimit:   cfg.PerTaskLimitUSD,
		RollingUsed: rolling.TotalUSD,
		Window:      RollingWindow(cfg),
	}

	if cfg.DailyLimitUSD > 0 {
		status.DailyPercent = (daily.TotalUSD / cfg.DailyLimitUSD) * 100
		if daily.TotalUSD >= cfg.DailyLimitUSD {
			status.ShouldAbort = true
		} else if status.DailyPercent >= float64(warnPct) {
			status.ShouldWarn = true
		}
	}

	if cfg.PerTaskLimitUSD > 0 {
		status.TaskPercent = (task.TotalUSD / cfg.PerTaskLimitUSD) * 100
		if task.TotalUSD >= cfg.PerTaskLimitUSD {
			status.ShouldAbort = true
		} else if status.TaskPercent >= float64(warnPct) && !status.ShouldWarn {
			status.ShouldWarn = true
		}
	}

	if cfg.RollingLimitUSD > 0 {
		pct := (rolling.TotalUSD / cfg.RollingLimitUSD) * 100
		if rolling.TotalUSD >= cfg.RollingLimitUSD {
			status.ShouldAbort = true
		} else if pct >= float64(warnPct) && !status.ShouldWarn {
			status.ShouldWarn = true
		}
	}

	return status
}

// LimitError explains which configured limit an aborting status exhausted,
// or returns nil when status allows more spend. The error wraps
// ErrDailyLimitExceeded, ErrTaskLimitExceeded or ErrBudgetExceeded.
func LimitError(cfg config.CostConfig, status BudgetStatus) error {
	if !status.ShouldAbort {
		return nil
	}
	switch {
	case cfg.DailyLimitUSD > 0 && status.DailyUsed >= cfg.DailyLimitUSD:
		return fmt.Errorf("%w: %s spent today (UTC) of the %s cost.daily_limit_usd; raise the limit in settings or wait until 00:00 UTC",
			ErrDailyLimitExceeded, FormatUSD(status.DailyUsed), FormatUSD(cfg.DailyLimitUSD))
	case cfg.PerTaskLimitUSD > 0 && status.TaskUsed >= cfg.PerTaskLimitUSD:
		return fmt.Errorf("%w: this session has spent %s of the %s cost.per_task_limit_usd; raise the limit or start a new session",
			ErrTaskLimitExceeded, FormatUSD(status.TaskUsed), FormatUSD(cfg.PerTaskLimitUSD))
	default:
		return fmt.Errorf("%w: %s spent in the last %s of the %s cost.rolling_limit_usd; raise the limit or wait for older spend to leave the window",
			ErrBudgetExceeded, FormatUSD(status.RollingUsed), status.Window, FormatUSD(cfg.RollingLimitUSD))
	}
}
