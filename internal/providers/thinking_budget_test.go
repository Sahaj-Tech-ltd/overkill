package providers

import "testing"

func TestAnthropicThinkingBudgetOverride(t *testing.T) {
	p := NewAnthropicProvider("test", nil)
	body := p.buildRequestBody(Request{Model: "m", MaxTokens: 4000, ThinkingLevel: "low"}, false)
	if body.Thinking == nil || body.Thinking.BudgetTokens != thinkingBudgetTokens("low") {
		t.Fatalf("level default budget not used: %+v", body.Thinking)
	}
	body = p.buildRequestBody(Request{Model: "m", MaxTokens: 4000, ThinkingLevel: "low", ThinkingBudgetTokens: 10000}, false)
	if body.Thinking == nil || body.Thinking.BudgetTokens != 10000 {
		t.Fatalf("override not used: %+v", body.Thinking)
	}
	if body.MaxTokens <= 10000 {
		t.Fatalf("max_tokens %d must exceed the budget", body.MaxTokens)
	}
	body = p.buildRequestBody(Request{Model: "m", ThinkingLevel: "off", ThinkingBudgetTokens: 10000}, false)
	if body.Thinking != nil {
		t.Fatalf("thinking must stay off when level is off: %+v", body.Thinking)
	}
}
