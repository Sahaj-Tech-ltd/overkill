package main

import (
	"fmt"
	"os"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// applyFallbackModels wraps the primary provider in a failover chain when
// [agent].fallback_models is configured. Misconfigured entries are reported
// on stderr and skipped; the primary is always kept.
func applyFallbackModels(cfg *config.Config, primary providers.Provider) providers.Provider {
	if cfg == nil || primary == nil || len(cfg.Agent.FallbackModels) == 0 {
		return primary
	}
	wrapped, err := cfg.WithFallbacks(primary, map[string]providers.Provider{primary.Name(): primary})
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	if wrapped == nil {
		return primary
	}
	return wrapped
}
