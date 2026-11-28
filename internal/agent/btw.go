package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

// /btw side questions.
//
// "/btw <question>" forks the chat's full context into a side conversation
// that may only use read-only tools (security.IsWriteLikeTool is the gate,
// the same one plan mode uses), answers inline, and leaves the main history
// untouched. "/btw promote" copies the latest side question and answer into
// the main history so later turns can build on it; "/btw drop" forgets it.

// BtwPrefix starts every side answer so clients can recognise it and offer
// the promote action.
const BtwPrefix = "💭 **By the way**"

// Defaults when SetBtwLimits was not called; the runtime passes [btw] config.
const (
	defaultBtwMaxToolRounds = 8
)

// BtwExchange is one side question and its answer.
type BtwExchange struct {
	Question string    `json:"question"`
	Answer   string    `json:"answer"`
	At       time.Time `json:"at"`
	Tools    []string  `json:"tools,omitempty"`
}

type btwState struct {
	mu            sync.Mutex
	last          *BtwExchange
	maxToolRounds int
	maxTokens     int
}

// SetBtwLimits sets the side-question tool-round cap and reply token cap
// ([btw] max_tool_rounds / max_answer_tokens). Non-positive values use the
// defaults (8 rounds; the session's own max tokens).
func (a *Agent) SetBtwLimits(maxToolRounds, maxTokens int) {
	a.btw.mu.Lock()
	a.btw.maxToolRounds, a.btw.maxTokens = maxToolRounds, maxTokens
	a.btw.mu.Unlock()
}

// LastBtw returns the latest unpromoted side exchange, if any.
func (a *Agent) LastBtw() *BtwExchange {
	a.btw.mu.Lock()
	defer a.btw.mu.Unlock()
	if a.btw.last == nil {
		return nil
	}
	out := *a.btw.last
	return &out
}

const btwDirective = "\n\n[SIDE QUESTION MODE] The user asked a quick side question (\"by the way\") while working in this chat. " +
	"Answer it directly and concisely using the conversation above as context. This side thread is read-only: " +
	"you may only use tools that read (files, search, history); any tool that writes, edits, deletes or runs commands will be refused. " +
	"Do not continue or change the main task, and do not claim to have made changes."

// btwReadOnlyProbes are inputs used to decide which tools to offer: a tool is
// offered when at least one read-style input is not write-like (for example
// fs with action "read"). Every actual call is still checked with its real
// input before it runs.
var btwReadOnlyProbes = []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"action":"read"}`), json.RawMessage(`{"action":"get"}`), json.RawMessage(`{"action":"state"}`)}

func btwOffersTool(name string) bool {
	if name == "ask_user" {
		return false // a side question never blocks on the user
	}
	for _, probe := range btwReadOnlyProbes {
		if !security.IsWriteLikeTool(name, probe) {
			return true
		}
	}
	return false
}

// SideQuestion answers question in a read-only fork of the current context.
// The main history is not modified.
func (a *Agent) SideQuestion(ctx context.Context, question string) (*BtwExchange, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return nil, fmt.Errorf("ask a question after /btw")
	}
	a.mu.RLock()
	history := make([]providers.Message, len(a.history))
	copy(history, a.history)
	base := a.systemPrompt
	registry := a.toolRegistry
	maxTokens := a.maxTokens
	a.mu.RUnlock()

	a.btw.mu.Lock()
	rounds, replyTokens := a.btw.maxToolRounds, a.btw.maxTokens
	a.btw.mu.Unlock()
	if rounds <= 0 {
		rounds = defaultBtwMaxToolRounds
	}
	if replyTokens > 0 {
		maxTokens = replyTokens
	}

	var defs []providers.Tool
	for _, def := range a.buildToolDefs() {
		if btwOffersTool(def.Name) {
			defs = append(defs, def)
		}
	}
	system := a.withInstructions(BuildSystemPrompt(base, registry)) + btwDirective
	msgs := append(history, providers.Message{Role: "user", Content: question})
	exchange := &BtwExchange{Question: question, At: time.Now()}
	provider := a.currentProvider()
	if provider == nil {
		return nil, fmt.Errorf("no model provider is configured")
	}
	for round := 0; ; round++ {
		tools := defs
		if round >= rounds {
			tools = nil // out of tool rounds: the next reply must be the answer
		}
		req := providers.Request{Model: a.Model(), Messages: msgs, Tools: tools, MaxTokens: maxTokens, SystemPrompt: system, ThinkingLevel: a.ThinkingLevel()}
		if err := checkModelCall(ctx); err != nil {
			return nil, err
		}
		resp, err := provider.Complete(ctx, req)
		if usageErr := recordProviderUsage(ctx, usageResponseModel(req.Model, resp), resp.Usage, resp.UsageReported); usageErr != nil {
			return nil, usageErr
		}
		if err != nil {
			return nil, fmt.Errorf("side question: %w", err)
		}
		if len(resp.ToolCalls) == 0 || tools == nil {
			exchange.Answer = strings.TrimSpace(resp.Content)
			if exchange.Answer == "" {
				exchange.Answer = "(no answer)"
			}
			break
		}
		msgs = append(msgs, providers.Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls})
		for _, call := range resp.ToolCalls {
			input := json.RawMessage(call.Arguments)
			if len(strings.TrimSpace(call.Arguments)) == 0 {
				input = json.RawMessage(`{}`)
			}
			var content string
			switch {
			case !btwOffersTool(call.Name) || security.IsWriteLikeTool(call.Name, input):
				content = "error: /btw side questions are read-only; " + call.Name + " was refused. Answer from what you can read."
			case !a.checkToolApproval(call.Name, string(input)):
				// The chat's permission mode still applies: Safe mode asks
				// before every tool, reads included, and a refusal stands.
				content = "error: the user did not allow " + call.Name + ". Answer from the conversation so far."
			default:
				out, execErr := a.executeTool(ctx, call.Name, input)
				if execErr != nil {
					content = "error: " + execErr.Error()
				} else {
					content = string(out)
					if a.maxToolOutputChars > 0 && len(content) > a.maxToolOutputChars {
						content = content[:a.maxToolOutputChars] + "\n[...truncated]"
					}
				}
				exchange.Tools = append(exchange.Tools, call.Name)
			}
			msgs = append(msgs, providers.Message{Role: "tool", ToolCallID: call.ID, Content: content})
		}
	}
	a.btw.mu.Lock()
	a.btw.last = exchange
	a.btw.mu.Unlock()
	a.emit("btw_answered", map[string]any{"session_id": a.SessionID(), "question": question, "tools": exchange.Tools})
	return exchange, nil
}

// PromoteBtw appends the latest side question and answer to the main history
// and clears it. It returns the promoted exchange.
func (a *Agent) PromoteBtw() (*BtwExchange, error) {
	a.btw.mu.Lock()
	last := a.btw.last
	a.btw.last = nil
	a.btw.mu.Unlock()
	if last == nil {
		return nil, fmt.Errorf("there is no side answer to promote; ask one with /btw <question>")
	}
	a.mu.Lock()
	a.history = append(a.history,
		providers.Message{Role: "user", Content: "(side question, promoted into this chat) " + last.Question},
		providers.Message{Role: "assistant", Content: last.Answer},
	)
	a.mu.Unlock()
	a.emit("btw_promoted", map[string]any{"session_id": a.SessionID(), "question": last.Question})
	return last, nil
}

// DropBtw forgets the latest side exchange without promoting it.
func (a *Agent) DropBtw() bool {
	a.btw.mu.Lock()
	defer a.btw.mu.Unlock()
	had := a.btw.last != nil
	a.btw.last = nil
	return had
}

// handleBtwCommand runs /btw, /btw promote and /btw drop.
func (a *Agent) handleBtwCommand(ctx context.Context, cmd *SlashCommand) string {
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cmd.Raw), strings.Fields(cmd.Raw)[0]))
	switch strings.ToLower(rest) {
	case "":
		return "💭 Usage: `/btw <question>` asks a read-only side question with this chat's context; `/btw promote` adds the last side answer to the chat; `/btw drop` discards it."
	case "promote":
		ex, err := a.PromoteBtw()
		if err != nil {
			return "⚠️ " + err.Error()
		}
		return "📌 **Promoted** the side question into this chat: " + quoteLine(ex.Question)
	case "drop", "discard":
		if a.DropBtw() {
			return "🗑️ Side answer discarded; this chat is unchanged."
		}
		return "There is no side answer to discard."
	}
	ex, err := a.SideQuestion(ctx, rest)
	if err != nil {
		return "⚠️ Side question failed: " + err.Error()
	}
	reply := BtwPrefix + " — " + quoteLine(ex.Question) + "\n\n" + ex.Answer + "\n\n"
	if len(ex.Tools) > 0 {
		reply += "_Read with: " + strings.Join(dedupe(ex.Tools), ", ") + "._ "
	}
	reply += "_This side answer is not part of the chat history. `/btw promote` adds it; `/btw drop` discards it._"
	return reply
}

func quoteLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 120 {
		s = string(r[:117]) + "…"
	}
	return "“" + s + "”"
}

func dedupe(items []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}
