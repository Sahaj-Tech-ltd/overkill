package api

import (
	"context"
	"fmt"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/cost"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// turnCostTaskID tags cost records written for ordinary chat turns (as
// opposed to "skill-evolution" drafts) so usage reports can tell them apart.
const turnCostTaskID = "chat"

// turnCostLedger implements agent.SpendLedger for one API session: every
// model call is recorded in the cost tracker, and calls are refused once a
// configured dollar limit (cost.daily_limit_usd, per_task_limit_usd,
// rolling_limit_usd) is used up. Limits are read live from the server config,
// so config.update changes apply to the next model call.
type turnCostLedger struct {
	s         *Server
	tracker   cost.Tracker
	sessionID string
	provider  string
	prov      providers.Provider
	model     func() string
}

func (l *turnCostLedger) costConfig() config.CostConfig {
	l.s.mu.RLock()
	defer l.s.mu.RUnlock()
	return l.s.cfg.Cost
}

func (l *turnCostLedger) Check(ctx context.Context) error {
	cfg := l.costConfig()
	if !cost.HasDollarLimits(cfg) {
		return nil
	}
	if l.model != nil {
		if model := l.model(); model != "" {
			if _, priced := l.price(model, providers.Usage{InputTokens: 1, OutputTokens: 1}); !priced {
				return fmt.Errorf("%w: model %q has no pricing, so the configured dollar limits cannot be enforced; add cost_in/cost_out for it under [[providers]] or remove the cost limits", cost.ErrBudgetExceeded, model)
			}
		}
	}
	daily, err := l.tracker.DailyCost(ctx)
	if err != nil {
		return fmt.Errorf("cost: cannot check the configured spending limits: %w", err)
	}
	task, err := l.tracker.SessionCost(ctx, l.sessionID)
	if err != nil {
		return fmt.Errorf("cost: cannot check the configured spending limits: %w", err)
	}
	var rolling cost.CostSummary
	if cfg.RollingLimitUSD > 0 {
		if rolling, err = l.tracker.RollingCost(ctx, cost.RollingWindow(cfg)); err != nil {
			return fmt.Errorf("cost: cannot check the configured spending limits: %w", err)
		}
	}
	return cost.LimitError(cfg, cost.EvaluateBudget(cfg, daily, task, rolling))
}

func (l *turnCostLedger) Record(ctx context.Context, model string, usage providers.Usage) error {
	price, _ := l.price(model, usage)
	return l.tracker.Record(ctx, cost.Entry{
		SessionID:    l.sessionID,
		Model:        model,
		Provider:     l.provider,
		TaskID:       turnCostTaskID,
		InputTokens:  usage.InputTokens,
		OutputTokens: usage.OutputTokens,
		CachedTokens: usage.CachedInputTokens,
		CostUSD:      price,
	})
}

// price uses the provider's model pricing first (models.dev catalog or
// configured entries) and falls back to the [[providers]] model table.
func (l *turnCostLedger) price(model string, usage providers.Usage) (float64, bool) {
	if l.prov != nil {
		for _, m := range l.prov.Models() {
			if m.ID == model && (m.CostIn > 0 || m.CostOut > 0) {
				return cost.CalculateCost(usage, m), true
			}
		}
	}
	l.s.mu.RLock()
	defer l.s.mu.RUnlock()
	return l.s.coordinationModelCost(model, usage)
}
