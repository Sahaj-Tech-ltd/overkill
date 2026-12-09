// Package tools — memory_* tools wrap the memory.Orchestrator (master plan
// §6.1). Each tool is nil-safe: when the Orchestrator hasn't been wired the
// tool returns a polite "memory not configured" message rather than panicking.
package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Sahaj-Tech-ltd/overkill/internal/memory"
)

// MemoryRememberTool stores a memory and (when the bridge is wired) its embedding.
type MemoryRememberTool struct {
	orch *memory.Orchestrator
}

func NewMemoryRememberTool(o *memory.Orchestrator) *MemoryRememberTool {
	return &MemoryRememberTool{orch: o}
}

func (t *MemoryRememberTool) Name() string { return "memory_remember" }
func (t *MemoryRememberTool) Description() string {
	return "Store a long-term memory (fact, event, or procedure) with optional tags; it is embedded for semantic recall when embeddings are configured. Use for information worth remembering across sessions."
}
func (t *MemoryRememberTool) Schema() json.RawMessage { return memoryRememberSchema }

var memoryRememberSchema = json.RawMessage(`{"type":"object","properties":{"content":{"type":"string","description":"The memory text to store."},"type":{"type":"string","enum":["episodic","semantic","procedural"],"description":"Memory type; anything else defaults to semantic."},"tags":{"type":"array","items":{"type":"string"},"description":"Optional tags for filtering."},"session_id":{"type":"string","description":"Optional session id to associate."}},"required":["content"]}`)

type memoryRememberInput struct {
	Content   string   `json:"content"`
	Type      string   `json:"type,omitempty"` // episodic | semantic | procedural
	Tags      []string `json:"tags,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
}

func (t *MemoryRememberTool) Execute(ctx context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.orch == nil {
		return errorJSON("memory not configured"), nil
	}
	var req memoryRememberInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("memory_remember: %w", err)
	}
	if req.Content == "" {
		return errorJSON("content is required"), nil
	}
	mt := memory.MemoryType(req.Type)
	switch mt {
	case memory.MemoryEpisodic, memory.MemorySemantic, memory.MemoryProcedural:
	default:
		mt = memory.MemorySemantic
	}
	m, err := t.orch.RememberSemantic(ctx, req.Content, mt, req.Tags, req.SessionID)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	out, _ := json.Marshal(map[string]any{
		"id":         m.ID,
		"semantic":   t.orch.HasEmbeddings(),
		"embed_err":  m.Metadata["embed_error"],
		"vector_err": m.Metadata["vector_error"],
	})
	return out, nil
}

// MemoryRecallTool searches stored memories by relevance.
type MemoryRecallTool struct {
	orch *memory.Orchestrator
}

func NewMemoryRecallTool(o *memory.Orchestrator) *MemoryRecallTool {
	return &MemoryRecallTool{orch: o}
}

func (t *MemoryRecallTool) Name() string { return "memory_recall" }
func (t *MemoryRecallTool) Description() string {
	return "Search stored long-term memories by semantic relevance to a query, optionally filtered by type and tags. Use to retrieve prior facts, decisions or procedures."
}
func (t *MemoryRecallTool) Schema() json.RawMessage { return memoryRecallSchema }

var memoryRecallSchema = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Search query."},"top_k":{"type":"integer","description":"Maximum results (default 10)."},"types":{"type":"array","items":{"type":"string","enum":["episodic","semantic","procedural"]},"description":"Only return memories of these types."},"tags":{"type":"array","items":{"type":"string"},"description":"Only return memories sharing at least one of these tags."}},"required":["query"]}`)

type memoryRecallInput struct {
	Query string   `json:"query"`
	TopK  int      `json:"top_k,omitempty"`
	Types []string `json:"types,omitempty"` // episodic | semantic | procedural
	Tags  []string `json:"tags,omitempty"`
}

func (t *MemoryRecallTool) Execute(ctx context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.orch == nil {
		return errorJSON("memory not configured"), nil
	}
	var req memoryRecallInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("memory_recall: %w", err)
	}
	if req.Query == "" {
		return errorJSON("query is required"), nil
	}
	if req.TopK <= 0 {
		req.TopK = 10
	}
	res, err := t.orch.SemanticRecall(ctx, req.Query, req.TopK)
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	// Post-filter by type / tags (the underlying SemanticRecall fallback
	// hits Retrieve which already supports these, but the bridge path does
	// not — so we filter here for parity).
	if len(req.Types) > 0 || len(req.Tags) > 0 {
		filtered := make([]memory.Memory, 0, len(res.Memories))
		for _, m := range res.Memories {
			if len(req.Types) > 0 && !typeIn(req.Types, string(m.Type)) {
				continue
			}
			if len(req.Tags) > 0 && !tagsIntersect(req.Tags, m.Tags) {
				continue
			}
			filtered = append(filtered, m)
		}
		res.Memories = filtered
		res.Total = len(filtered)
	}
	out, _ := json.Marshal(res)
	return out, nil
}

func typeIn(want []string, got string) bool {
	for _, w := range want {
		if w == got {
			return true
		}
	}
	return false
}

func tagsIntersect(want []string, got []string) bool {
	set := make(map[string]struct{}, len(got))
	for _, g := range got {
		set[g] = struct{}{}
	}
	for _, w := range want {
		if _, ok := set[w]; ok {
			return true
		}
	}
	return false
}

// MemoryForgetTool deletes a stored memory (and its vector if applicable).
type MemoryForgetTool struct {
	orch *memory.Orchestrator
}

func NewMemoryForgetTool(o *memory.Orchestrator) *MemoryForgetTool {
	return &MemoryForgetTool{orch: o}
}

func (t *MemoryForgetTool) Name() string { return "memory_forget" }
func (t *MemoryForgetTool) Description() string {
	return "Delete a stored long-term memory (and its vector embedding) by id. Use when a memory is wrong or obsolete."
}
func (t *MemoryForgetTool) Schema() json.RawMessage { return memoryForgetSchema }

var memoryForgetSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Id of the memory to delete (from memory_recall/memory_remember)."}},"required":["id"]}`)

type memoryForgetInput struct {
	ID string `json:"id"`
}

func (t *MemoryForgetTool) Execute(ctx context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.orch == nil {
		return errorJSON("memory not configured"), nil
	}
	var req memoryForgetInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("memory_forget: %w", err)
	}
	if req.ID == "" {
		return errorJSON("id is required"), nil
	}
	if err := t.orch.ForgetSemantic(ctx, req.ID); err != nil {
		return errorJSON(err.Error()), nil
	}
	out, _ := json.Marshal(map[string]any{"ok": true})
	return out, nil
}
