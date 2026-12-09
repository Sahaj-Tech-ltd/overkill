package api

import (
	"github.com/Sahaj-Tech-ltd/overkill/internal/memory"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// registerMemoryTools adds memory_remember, memory_recall and memory_forget
// to a session's registry when the server has a Postgres pool. The caller
// holds s.mu (createAgent), which also guards the lazily built store. A
// registry that already has the tools (shared or factory-provided) is left
// unchanged.
func (s *Server) registerMemoryTools(registry *tools.Registry, prov providers.Provider, model string) error {
	if s.db == nil || registry == nil || registry.Has("memory_remember") {
		return nil
	}
	if s.memoryStore == nil && s.memoryStoreErr == nil {
		store, err := memory.NewPostgresStore(s.db)
		if err != nil {
			s.memoryStoreErr = err
		} else {
			s.memoryStore = store
		}
	}
	if s.memoryStoreErr != nil {
		return s.memoryStoreErr
	}
	return registerMemoryToolSet(registry, memory.NewOrchestrator(s.memoryStore, prov, model))
}

func registerMemoryToolSet(registry *tools.Registry, orch *memory.Orchestrator) error {
	for _, tool := range []tools.Tool{
		tools.NewMemoryRememberTool(orch),
		tools.NewMemoryRecallTool(orch),
		tools.NewMemoryForgetTool(orch),
	} {
		if registry.Has(tool.Name()) {
			continue
		}
		if err := registry.Register(tool); err != nil {
			return err
		}
	}
	return nil
}
