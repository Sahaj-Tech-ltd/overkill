package agent

import (
	"context"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// GenerateTitle asks the provider for a short, descriptive session title
// using the session model. See GenerateTitleWithModel.
func (a *Agent) GenerateTitle(ctx context.Context) (string, error) {
	return a.GenerateTitleWithModel(ctx, "")
}

// ProviderModels lists the models the agent's provider offers (nil without
// a provider). The API's title worker picks a cheap title model from it.
func (a *Agent) ProviderModels() []providers.Model {
	a.mu.RLock()
	p := a.provider
	a.mu.RUnlock()
	if p == nil {
		return nil
	}
	return p.Models()
}

// GenerateTitleWithModel asks the provider for a short, descriptive session
// title based on the first user-assistant exchange. The API server calls it
// in the background after the first exchange (internal/api/session_titles.go)
// to replace the truncated-first-message placeholder. An empty model uses
// the session model.
//
// Best-effort: a provider error returns ("", err) and the caller keeps the
// placeholder. Capped at 80 output tokens and a single completion call —
// this should not be a hot-path cost. The history is not modified.
func (a *Agent) GenerateTitleWithModel(ctx context.Context, titleModel string) (title string, titleErr error) {
	a.mu.RLock()
	hist := make([]providers.Message, 0, len(a.history))
	for _, m := range a.history {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		hist = append(hist, m)
	}
	model := a.model
	provider := a.provider
	a.mu.RUnlock()
	if titleModel != "" {
		model = titleModel
	}

	if provider == nil || len(hist) == 0 {
		return "", nil
	}

	goalCtx, goalTurn, err := a.beginGoalTurn(ctx)
	if err != nil {
		return "", err
	}
	ctx = goalCtx
	if goalTurn != nil {
		defer goalTurn.cancel(nil)
		defer func() {
			if err := goalTurn.RecordTurnEnd(ctx, 0); err != nil {
				titleErr = err
			}
		}()
	}

	// Trim history to the first two messages — title needs gist, not
	// the entire transcript. Cheap-model context budget tight by design.
	if len(hist) > 2 {
		hist = hist[:2]
	}

	req := providers.Request{
		Model:        model,
		Messages:     hist,
		MaxTokens:    80,
		SystemPrompt: "Output ONLY a 3-7 word title for this conversation. No quotes, no punctuation at the end, no preamble. Just the title.",
	}
	if err := checkModelCall(ctx); err != nil {
		return "", err
	}
	resp, err := provider.Complete(ctx, req)
	if usageErr := recordProviderUsage(ctx, usageResponseModel(req.Model, resp), resp.Usage, resp.UsageReported); usageErr != nil {
		return "", usageErr
	}
	if err != nil {
		return "", err
	}
	title = strings.TrimSpace(resp.Content)
	// Defensive cleanup: strip wrapping quotes / trailing period if the
	// model ignored the instruction. Truncate to a hard 80-rune cap so
	// we never persist a runaway title.
	title = strings.Trim(title, `"'`)
	title = strings.TrimSuffix(title, ".")
	title = strings.TrimSpace(title)
	if r := []rune(title); len(r) > 80 {
		title = string(r[:80])
	}
	return title, nil
}
