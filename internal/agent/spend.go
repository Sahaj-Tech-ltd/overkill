package agent

import (
	"context"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// SpendLedger meters this agent's model calls in dollars: it can refuse the
// next call when a configured limit is exhausted and it records the usage of
// every completed call. Hosts (the API server) implement it on top of
// internal/cost; the agent only calls it.
type SpendLedger interface {
	// Check returns a non-nil, user-readable error when the next model call
	// must not run (for example the daily dollar limit is used up).
	Check(ctx context.Context) error
	// Record charges one completed call's provider-reported usage.
	Record(ctx context.Context, model string, usage providers.Usage) error
}

type spendLedgerBox struct{ ledger SpendLedger }

type spendLedgerKey struct{}

// spendBinding is what a turn context carries: the ledger plus the agent
// whose event bus reports record failures.
type spendBinding struct {
	ledger SpendLedger
	agent  *Agent
}

// SetSpendLedger installs (or, with nil, removes) the dollar ledger used for
// every model call this agent makes: turns, compaction, titles, variants and
// automatic memory extraction.
func (a *Agent) SetSpendLedger(l SpendLedger) {
	if l == nil {
		a.spendLedger.Store(nil)
		return
	}
	a.spendLedger.Store(&spendLedgerBox{ledger: l})
}

// attachSpendLedger binds the agent's ledger to a turn context. It reports
// whether the ledger was newly attached so nested turns are not re-checked.
func (a *Agent) attachSpendLedger(ctx context.Context) (context.Context, bool) {
	if _, ok := ctx.Value(spendLedgerKey{}).(*spendBinding); ok {
		return ctx, false
	}
	box := a.spendLedger.Load()
	if box == nil || box.ledger == nil {
		return ctx, false
	}
	return context.WithValue(ctx, spendLedgerKey{}, &spendBinding{ledger: box.ledger, agent: a}), true
}

func spendBindingFrom(ctx context.Context) *spendBinding {
	b, _ := ctx.Value(spendLedgerKey{}).(*spendBinding)
	return b
}

func checkSpend(ctx context.Context) error {
	if b := spendBindingFrom(ctx); b != nil {
		return b.ledger.Check(ctx)
	}
	return nil
}

// recordSpend never fails the turn: the model has already answered, and a
// ledger outage must not discard that answer. Failures are emitted instead.
func recordSpend(ctx context.Context, model string, usage providers.Usage) {
	b := spendBindingFrom(ctx)
	if b == nil || (usage.InputTokens == 0 && usage.OutputTokens == 0 && usage.CachedInputTokens == 0) {
		return
	}
	if err := b.ledger.Record(context.WithoutCancel(ctx), model, usage); err != nil && b.agent != nil {
		b.agent.emit("cost_record_failed", map[string]any{"error": err.Error(), "model": model, "session_id": b.agent.SessionID()})
	}
}

// checkModelCall runs before every provider request: goal budgets and
// coordination accounting first, then the dollar ledger.
func checkModelCall(ctx context.Context) error {
	if err := checkGoalBudget(ctx); err != nil {
		return err
	}
	return checkSpend(ctx)
}
