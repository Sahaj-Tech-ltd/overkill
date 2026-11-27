package cost

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

func TestEvaluateBudgetDailyLimit(t *testing.T) {
	cfg := config.CostConfig{DailyLimitUSD: 5}
	if !HasDollarLimits(cfg) || HasDollarLimits(config.CostConfig{}) {
		t.Fatal("HasDollarLimits mismatch")
	}
	under := EvaluateBudget(cfg, CostSummary{TotalUSD: 1}, CostSummary{}, CostSummary{})
	if under.ShouldAbort || under.ShouldWarn || LimitError(cfg, under) != nil {
		t.Fatalf("under limit: %+v", under)
	}
	warn := EvaluateBudget(cfg, CostSummary{TotalUSD: 4.5}, CostSummary{}, CostSummary{})
	if !warn.ShouldWarn || warn.ShouldAbort {
		t.Fatalf("warn at 90%%: %+v", warn)
	}
	over := EvaluateBudget(cfg, CostSummary{TotalUSD: 5.01}, CostSummary{}, CostSummary{})
	err := LimitError(cfg, over)
	if !errors.Is(err, ErrDailyLimitExceeded) {
		t.Fatalf("err = %v, want daily limit", err)
	}
	if !strings.Contains(err.Error(), "$5.01") || !strings.Contains(err.Error(), "$5.00") {
		t.Fatalf("error should name spend and limit: %v", err)
	}
}

func TestEvaluateBudgetTaskAndRolling(t *testing.T) {
	cfg := config.CostConfig{PerTaskLimitUSD: 1, RollingLimitUSD: 2, RollingWindowHrs: 3}
	if RollingWindow(cfg) != 3*time.Hour || RollingWindow(config.CostConfig{}) != 5*time.Hour {
		t.Fatal("rolling window default/override wrong")
	}
	task := EvaluateBudget(cfg, CostSummary{}, CostSummary{TotalUSD: 1}, CostSummary{})
	if !errors.Is(LimitError(cfg, task), ErrTaskLimitExceeded) {
		t.Fatalf("task: %v", LimitError(cfg, task))
	}
	rolling := EvaluateBudget(cfg, CostSummary{}, CostSummary{}, CostSummary{TotalUSD: 2})
	if !errors.Is(LimitError(cfg, rolling), ErrBudgetExceeded) {
		t.Fatalf("rolling: %v", LimitError(cfg, rolling))
	}
}
