package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// ProviderModels translates explicit model configuration without ever using
// legacy max_tokens (context capacity) as an output limit.
func ProviderModels(entries []ModelConfig) []providers.Model {
	models := make([]providers.Model, 0, len(entries))
	for _, entry := range entries {
		contextWindow := entry.ContextWindow
		if contextWindow == 0 {
			contextWindow = entry.MaxTokens
		}
		models = append(models, providers.Model{
			ID: entry.ID, Name: entry.Name, MaxTokens: entry.MaxTokens,
			ContextWindow: contextWindow, MaxOutputTokens: entry.MaxOutputTokens, DefaultMaxTokens: entry.MaxOutputTokens,
			CostIn: entry.CostIn, CostOut: entry.CostOut,
			CostCacheIn: entry.CostCacheIn, CostCacheOut: entry.CostCacheOut,
			SupportsTools: true,
		})
	}
	return models
}

// ProviderModels returns the explicitly configured model metadata.
func (p ProviderConfig) ProviderModels() []providers.Model { return ProviderModels(p.Models) }

// ParseFallbackModel splits a fallback_models entry into provider name and
// model. Only the first "/" separates them so vendor-prefixed model IDs keep
// their slashes.
func ParseFallbackModel(entry string) (provider, model string) {
	entry = strings.TrimSpace(entry)
	if i := strings.Index(entry, "/"); i >= 0 {
		return strings.TrimSpace(entry[:i]), strings.TrimSpace(entry[i+1:])
	}
	return entry, ""
}

// WithFallbacks wraps primary in a providers.FailoverProvider built from
// Agent.FallbackModels. existing supplies already-constructed providers by
// name (may be nil); missing ones are created from [[providers]] entries,
// resolving an empty api_key from <NAME>_API_KEY. Entries naming unknown or
// unconstructible providers are skipped and reported in the returned error
// (the returned provider is always usable).
func (c *Config) WithFallbacks(primary providers.Provider, existing map[string]providers.Provider) (providers.Provider, error) {
	if c == nil || primary == nil || len(c.Agent.FallbackModels) == 0 {
		return primary, nil
	}
	var targets []providers.FallbackTarget
	var problems []string
	built := map[string]providers.Provider{}
	for _, entry := range c.Agent.FallbackModels {
		name, model := ParseFallbackModel(entry)
		if name == "" {
			continue
		}
		p := existing[name]
		if p == nil {
			p = built[name]
		}
		if p == nil {
			var pc *ProviderConfig
			for i := range c.Providers {
				if c.Providers[i].Name == name {
					pc = &c.Providers[i]
					break
				}
			}
			if pc == nil {
				problems = append(problems, fmt.Sprintf("%q: provider not configured", entry))
				continue
			}
			key := pc.APIKey
			if key == "" {
				key = os.Getenv(strings.ToUpper(strings.ReplaceAll(pc.Name, "-", "_")) + "_API_KEY")
			}
			np, err := providers.NewProvider(providers.FactoryConfig{
				Name: pc.Name, Type: pc.Type, APIKey: key, AuthType: pc.AuthType,
				BaseURL: pc.BaseURL, Headers: pc.Headers, Models: pc.ProviderModels(),
			})
			if err != nil {
				problems = append(problems, fmt.Sprintf("%q: %v", entry, err))
				continue
			}
			built[name] = np
			p = np
		}
		targets = append(targets, providers.FallbackTarget{Provider: p, Model: model})
	}
	wrapped := providers.NewFailoverProvider(primary, targets...)
	if len(problems) > 0 {
		return wrapped, fmt.Errorf("config: fallback_models: %s", strings.Join(problems, "; "))
	}
	return wrapped, nil
}
