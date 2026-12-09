package config

import (
	"strings"
	"testing"
)

func TestThinkingEffectiveBudgetTokens(t *testing.T) {
	cases := []struct {
		cfg  ThinkingConfig
		want int
	}{
		{ThinkingConfig{Level: ThinkingOff, BudgetTokens: 9000}, 0},
		{ThinkingConfig{Level: "", BudgetTokens: 9000}, 0},
		{ThinkingConfig{Level: ThinkingHigh}, ThinkingHigh.BudgetTokens()},
		{ThinkingConfig{Level: ThinkingLow, BudgetTokens: 9000}, 9000},
	}
	for _, c := range cases {
		if got := c.cfg.EffectiveBudgetTokens(); got != c.want {
			t.Errorf("%+v: got %d want %d", c.cfg, got, c.want)
		}
	}
}

func TestValidateRejectsNegativeThinkingBudget(t *testing.T) {
	c := Default()
	c.Thinking.BudgetTokens = -5
	for _, err := range c.Validate() {
		if err != nil && strings.Contains(err.Error(), "thinking.budget_tokens") {
			return
		}
	}
	t.Fatal("expected a thinking.budget_tokens validation error")
}

func TestValidateThinkingBudgetFloor(t *testing.T) {
	hasErr := func(budget int) bool {
		c := Default()
		c.Thinking.BudgetTokens = budget
		for _, err := range c.Validate() {
			if err != nil && strings.Contains(err.Error(), "thinking.budget_tokens") {
				return true
			}
		}
		return false
	}
	if !hasErr(MinThinkingBudgetTokens - 1) {
		t.Fatal("a budget below the provider minimum must fail validation")
	}
	if hasErr(0) || hasErr(MinThinkingBudgetTokens) {
		t.Fatal("0 and the minimum are valid")
	}
}
