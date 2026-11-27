package pipeline

import (
	"context"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

type providerContextKey struct{}

type contextProvider struct {
	provider providers.Provider
	model    string
}

// WithProvider attaches the calling agent's provider and model to ctx. An
// Executor built without a provider (the pipeline_run tool is assembled before
// any session provider exists) uses them for that run, so the pipeline always
// talks to the same model as the agent that invoked it.
func WithProvider(ctx context.Context, provider providers.Provider, model string) context.Context {
	if provider == nil {
		return ctx
	}
	return context.WithValue(ctx, providerContextKey{}, contextProvider{provider: provider, model: model})
}

func providerFromContext(ctx context.Context) (providers.Provider, string, bool) {
	if ctx == nil {
		return nil, "", false
	}
	cp, ok := ctx.Value(providerContextKey{}).(contextProvider)
	if !ok || cp.provider == nil {
		return nil, "", false
	}
	return cp.provider, cp.model, true
}

// bind returns an executor that has a provider: itself when one was
// configured, otherwise a copy using the provider carried by ctx.
func (e *Executor) bind(ctx context.Context) *Executor {
	if e.provider != nil {
		return e
	}
	provider, model, ok := providerFromContext(ctx)
	if !ok {
		return e
	}
	bound := *e
	bound.provider = provider
	if bound.model == "" {
		bound.model = model
	}
	return &bound
}
