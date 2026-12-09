package compaction

import (
	"context"
	"fmt"

	"github.com/Sahaj-Tech-ltd/overkill/internal/modelusage"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

const compressSystemPrompt = "You are a prompt compressor. Strip filler words, redundancy, and low-salience content while preserving ALL factual content, code, instructions, and specific details. Return ONLY the compressed prompt. Do not add explanations or meta-commentary."

type PromptCompressor struct {
	provider       providers.Provider
	model          string
	enabled        bool
	minSavingRatio float64
	minTokens      int
	maxTokens      int
}

// Defaults for PromptCompressor; config keys compaction.prompt_compress_*
// override them (internal/config).
const (
	defaultCompressMinSavingRatio = 0.3
	defaultCompressMinTokens      = 500
	defaultCompressMaxTokens      = 4096
)

type CompressionResult struct {
	OriginalTokens   int
	CompressedTokens int
	Ratio            float64
	Skipped          bool
	SkippedReason    string
	ModelUsed        string
}

func NewPromptCompressor(provider providers.Provider, model string) *PromptCompressor {
	return &PromptCompressor{
		provider:       provider,
		model:          model,
		enabled:        true,
		minSavingRatio: defaultCompressMinSavingRatio,
		minTokens:      defaultCompressMinTokens,
		maxTokens:      defaultCompressMaxTokens,
	}
}

func (pc *PromptCompressor) Compress(ctx context.Context, prompt string) (string, *CompressionResult, error) {
	result := &CompressionResult{
		ModelUsed: pc.model,
	}

	if !pc.enabled {
		result.Skipped = true
		result.SkippedReason = "disabled"
		result.OriginalTokens = len(prompt) / 4
		return prompt, result, nil
	}

	if pc.provider == nil {
		result.Skipped = true
		result.SkippedReason = "no provider"
		result.OriginalTokens = len(prompt) / 4
		return prompt, result, nil
	}

	originalTokens := len(prompt) / 4
	result.OriginalTokens = originalTokens

	if originalTokens < pc.minTokens {
		result.Skipped = true
		result.SkippedReason = "too short to compress"
		return prompt, result, nil
	}

	if err := modelusage.Before(ctx); err != nil {
		return prompt, result, err
	}
	resp, err := pc.provider.Complete(ctx, providers.Request{
		Model: pc.model,
		Messages: []providers.Message{
			{Role: "system", Content: compressSystemPrompt},
			{Role: "user", Content: prompt},
		},
		MaxTokens: pc.maxTokens,
	})
	if usageErr := modelusage.RecordSample(ctx, pc.model, resp.Usage, resp.UsageReported); usageErr != nil {
		return prompt, result, usageErr
	}
	if err != nil {
		result.Skipped = true
		result.SkippedReason = "provider error"
		return prompt, result, fmt.Errorf("prompt compressor: provider error: %w", err)
	}

	compressed := resp.Content
	compressedTokens := len(compressed) / 4
	result.CompressedTokens = compressedTokens

	if originalTokens > 0 {
		result.Ratio = float64(originalTokens-compressedTokens) / float64(originalTokens)
	}

	if result.Ratio < pc.minSavingRatio {
		result.Skipped = true
		result.SkippedReason = fmt.Sprintf("savings ratio %.2f below threshold %.2f", result.Ratio, pc.minSavingRatio)
		return prompt, result, nil
	}

	return compressed, result, nil
}

func (pc *PromptCompressor) SetEnabled(enabled bool) {
	pc.enabled = enabled
}

func (pc *PromptCompressor) SetMinSavingRatio(ratio float64) {
	pc.minSavingRatio = ratio
}

// SetMinTokens skips prompts shorter than n estimated tokens (n <= 0 keeps
// the default).
func (pc *PromptCompressor) SetMinTokens(n int) {
	if n > 0 {
		pc.minTokens = n
	}
}

// SetMaxTokens caps the compressor's output (n <= 0 keeps the default).
func (pc *PromptCompressor) SetMaxTokens(n int) {
	if n > 0 {
		pc.maxTokens = n
	}
}

// Model reports the compressor model.
func (pc *PromptCompressor) Model() string { return pc.model }

func (pc *PromptCompressor) IsEnabled() bool {
	return pc.enabled
}

// AgentPromptCompressor wraps a PromptCompressor to satisfy agent.PromptCompressor.
// The agent expects Compress(ctx, prompt) (string, int, error) where int = tokens saved.
type AgentPromptCompressor struct {
	inner *PromptCompressor
}

// NewAgentPromptCompressor builds the adapter. model may be empty (falls back to cheapest).
func NewAgentPromptCompressor(provider providers.Provider, model string) *AgentPromptCompressor {
	return &AgentPromptCompressor{inner: NewPromptCompressor(provider, model)}
}

// Inner exposes the wrapped compressor for configuration.
func (a *AgentPromptCompressor) Inner() *PromptCompressor { return a.inner }

func (a *AgentPromptCompressor) Compress(ctx context.Context, prompt string) (string, int, error) {
	out, res, err := a.inner.Compress(ctx, prompt)
	if err != nil || res == nil {
		return prompt, 0, err
	}
	saved := res.OriginalTokens - res.CompressedTokens
	if saved < 0 {
		saved = 0
	}
	return out, saved, nil
}
