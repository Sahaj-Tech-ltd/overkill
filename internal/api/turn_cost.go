package api

import (
	"context"
	"fmt"
	"sync"
	"time"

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
//
// monthlyCapUSD is the safety profile's basic.cost_cap_monthly (user.yaml):
// once this calendar month's (UTC) recorded spend reaches it, calls are
// refused like any other exhausted limit. Zero means no monthly cap.
type turnCostLedger struct {
	s         *Server
	tracker   cost.Tracker
	sessionID string
	model     func() string

	monthlyCapUSD float64
	capProfile    string
	now           func() time.Time // tests; nil = time.Now

	mu       sync.RWMutex // guards provider and prov (session.set_model)
	provider string
	prov     providers.Provider
}

// setProvider points pricing and records at a new provider after
// session.set_model.
func (l *turnCostLedger) setProvider(name string, prov providers.Provider) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.provider, l.prov = name, prov
}

func (l *turnCostLedger) currentProvider() (string, providers.Provider) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.provider, l.prov
}

func (l *turnCostLedger) costConfig() config.CostConfig {
	l.s.mu.RLock()
	defer l.s.mu.RUnlock()
	return l.s.cfg.Cost
}

func (l *turnCostLedger) Check(ctx context.Context) error {
	cfg := l.costConfig()
	configured := cost.HasDollarLimits(cfg)
	if !configured && l.monthlyCapUSD <= 0 {
		return nil
	}
	if l.model != nil {
		if model := l.model(); model != "" {
			if _, priced := l.price(model, providers.Usage{InputTokens: 1, OutputTokens: 1}); !priced {
				return fmt.Errorf("%w: model %q has no pricing, so the configured dollar limits cannot be enforced; add cost_in/cost_out for it under [[providers]] or remove the cost limits", cost.ErrBudgetExceeded, model)
			}
		}
	}
	if configured {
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
		if err := cost.LimitError(cfg, cost.EvaluateBudget(cfg, daily, task, rolling)); err != nil {
			return err
		}
	}
	return l.checkMonthlyCap(ctx)
}

// checkMonthlyCap compares this calendar month's (UTC) spend with the safety
// profile's monthly cap, using the tracker's rolling-window total from the
// first of the month.
func (l *turnCostLedger) checkMonthlyCap(ctx context.Context) error {
	if l.monthlyCapUSD <= 0 {
		return nil
	}
	now := time.Now
	if l.now != nil {
		now = l.now
	}
	t := now().UTC()
	monthStart := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	spent, err := l.tracker.RollingCost(ctx, t.Sub(monthStart))
	if err != nil {
		return fmt.Errorf("cost: cannot check the configured spending limits: %w", err)
	}
	if spent.TotalUSD >= l.monthlyCapUSD {
		return fmt.Errorf("%w: %s spent this month (UTC) of the %s monthly cap (basic.cost_cap_monthly, %s safety profile in user.yaml); raise the cap or wait until the 1st",
			cost.ErrBudgetExceeded, cost.FormatUSD(spent.TotalUSD), cost.FormatUSD(l.monthlyCapUSD), profileName(l.capProfile))
	}
	return nil
}

func profileName(name string) string {
	if name == "" {
		return "configured"
	}
	return name
}

func (l *turnCostLedger) Record(ctx context.Context, model string, usage providers.Usage) error {
	price, _ := l.price(model, usage)
	provider, _ := l.currentProvider()
	return l.tracker.Record(ctx, cost.Entry{
		SessionID:    l.sessionID,
		Model:        model,
		Provider:     provider,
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
	if _, prov := l.currentProvider(); prov != nil {
		for _, m := range prov.Models() {
			if m.ID == model && (m.CostIn > 0 || m.CostOut > 0) {
				return cost.CalculateCost(usage, m), true
			}
		}
	}
	l.s.mu.RLock()
	defer l.s.mu.RUnlock()
	return l.s.coordinationModelCost(model, usage)
}
