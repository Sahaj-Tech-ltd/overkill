package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// ErrTurnRunning is returned by SwitchModel while a turn is in progress.
var ErrTurnRunning = errors.New("agent: a turn is running")

// SwitchModel swaps the model, and optionally the provider and its token-limit
// resolver, for this agent's later turns. It refuses while a turn runs, so a
// turn never changes provider half-way. A nil prov keeps the current provider
// (and limits, when limits is nil too). History, tools, goals and the session
// are untouched; the next turn resolves token limits for the new model.
func (a *Agent) SwitchModel(prov providers.Provider, limits providers.TokenLimitResolver, model string) error {
	model = strings.TrimSpace(model)
	if model == "" {
		return fmt.Errorf("agent: model is required")
	}
	// Hold the run flag for the swap so a turn cannot start half-way through.
	if !a.running.CompareAndSwap(false, true) {
		return ErrTurnRunning
	}
	defer a.running.Store(false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if prov != nil {
		a.provider = prov
		if limits != nil {
			a.tokenLimits = limits
		}
	} else if limits != nil {
		a.tokenLimits = limits
	}
	a.model = model
	return nil
}

// currentProvider returns the provider under the agent lock.
func (a *Agent) currentProvider() providers.Provider {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.provider
}

// SpendLedger returns the installed dollar ledger, or nil.
func (a *Agent) SpendLedger() SpendLedger {
	if box := a.spendLedger.Load(); box != nil {
		return box.ledger
	}
	return nil
}
