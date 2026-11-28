package api

import (
	"context"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/orchestration"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
)

// Orchestration RPCs (desktop agents panel, /lats, contract editor):
//
//	orchestration.status {session_id}               races, contracts, file conflicts
//	lats.start           {session_id, task, branches?, approaches?}
//	lats.cancel          {session_id, race_id}
//	contract.run         {session_id, contract}     subagent.Contract JSON
//	contract.cancel      {session_id, contract_id}

type orchestrationParams struct {
	SessionID  string             `json:"session_id"`
	Task       string             `json:"task"`
	Branches   int                `json:"branches"`
	Approaches []string           `json:"approaches"`
	RaceID     string             `json:"race_id"`
	Contract   *subagent.Contract `json:"contract"`
	ContractID string             `json:"contract_id"`
}

// sessionOrchestration returns the session's orchestration service without
// creating the runtime (status polls must not contend with a running turn).
func (s *Server) sessionOrchestration(sessionID string) *orchestration.Service {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if rt := s.sessionRuntimes[sessionID]; rt != nil {
		return rt.Orchestration
	}
	return nil
}

// ensureOrchestration returns the session's service, creating the session
// runtime (briefly taking session admission) when no turn has built it yet.
func (s *Server) ensureOrchestration(ctx context.Context, sessionID string) (*orchestration.Service, *RPCError) {
	if svc := s.sessionOrchestration(sessionID); svc != nil {
		return svc, nil
	}
	if _, rpcErr := s.getOrCreateAgent(ctx, sessionID); rpcErr != nil {
		return nil, rpcErr
	}
	if svc := s.sessionOrchestration(sessionID); svc != nil {
		return svc, nil
	}
	return nil, &RPCError{Code: InternalError, Message: "orchestration is not available in this runtime (no session runtime factory wired it)"}
}

func (s *Server) handleOrchestration(ctx context.Context, method string, params []byte) (interface{}, *RPCError) {
	var p orchestrationParams
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}
	switch method {
	case "orchestration.status":
		svc := s.sessionOrchestration(p.SessionID)
		if svc == nil {
			return map[string]interface{}{"session_id": p.SessionID, "ready": false, "reason": "starts with the chat's first message, /lats or a contract run"}, nil
		}
		return map[string]interface{}{"ready": true, "status": svc.Status()}, nil
	case "lats.start":
		if strings.TrimSpace(p.Task) == "" {
			return nil, &RPCError{Code: InvalidParams, Message: "task is required"}
		}
		svc, rpcErr := s.ensureOrchestration(ctx, p.SessionID)
		if rpcErr != nil {
			return nil, rpcErr
		}
		id, err := svc.StartRace(tools.LATSRaceRequest{Task: p.Task, Branches: p.Branches, Approaches: p.Approaches})
		if err != nil {
			return nil, &RPCError{Code: InvalidRequest, Message: err.Error()}
		}
		snap, _ := svc.Race(id)
		return map[string]interface{}{"race_id": id, "race": snap}, nil
	case "lats.cancel":
		svc := s.sessionOrchestration(p.SessionID)
		if svc == nil || !svc.CancelRace(p.RaceID) {
			return nil, &RPCError{Code: InvalidParams, Message: "no such race"}
		}
		return map[string]interface{}{"cancelled": true}, nil
	case "contract.run":
		if p.Contract == nil {
			return nil, &RPCError{Code: InvalidParams, Message: "contract is required"}
		}
		svc, rpcErr := s.ensureOrchestration(ctx, p.SessionID)
		if rpcErr != nil {
			return nil, rpcErr
		}
		p.Contract.ParentSession = p.SessionID
		id, err := svc.StartContract(p.Contract)
		if err != nil {
			return nil, &RPCError{Code: InvalidRequest, Message: err.Error()}
		}
		return map[string]interface{}{"contract_id": id, "status": "spawned"}, nil
	case "contract.cancel":
		svc := s.sessionOrchestration(p.SessionID)
		if svc == nil || !svc.CancelContract(p.ContractID) {
			return nil, &RPCError{Code: InvalidParams, Message: "no such contract"}
		}
		return map[string]interface{}{"cancelled": true}, nil
	}
	return nil, &RPCError{Code: MethodNotFound, Message: "unknown method: " + method}
}
