package api

import (
	"context"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
)

// handleFeatures serves features.list and features.set.
//
//	features.list {}                                  → {"flags":[Flag...]}
//	features.list {"session_id":"s","user_id":"u"}    → flags plus per-context "enabled"
//	features.set  {"name":"speculation","enabled":true} → {"flag":Flag,"persisted":bool}
//
// features.set changes the flag's Default (overrides and rollout percentage
// are preserved) and persists to features.toml when the server knows its path.
func (s *Server) handleFeatures(_ context.Context, method string, data []byte) (any, *RPCError) {
	var params struct {
		Name      string `json:"name,omitempty"`
		Enabled   *bool  `json:"enabled,omitempty"`
		SessionID string `json:"session_id,omitempty"`
		UserID    string `json:"user_id,omitempty"`
		Channel   string `json:"channel,omitempty"`
	}
	if len(data) == 0 || string(data) == "null" {
		data = []byte(`{}`)
	}
	if err := coordinationParams(data, &params); err != nil {
		return nil, &RPCError{Code: InvalidParams, Message: err.Error()}
	}
	if s.featureMgr == nil {
		return nil, &RPCError{Code: InvalidRequest, Message: "Feature flags unavailable."}
	}
	if method == "features.set" {
		name := strings.TrimSpace(params.Name)
		if name == "" || params.Enabled == nil {
			return nil, &RPCError{Code: InvalidParams, Message: "name and enabled are required."}
		}
		if len(name) > 64 || strings.ContainsAny(name, " \t\r\n.[]\"'=") {
			return nil, &RPCError{Code: InvalidParams, Message: "invalid flag name."}
		}
		flag := s.featureMgr.SetDefault(name, *params.Enabled)
		persisted := false
		if s.featuresPath != "" {
			if err := s.featureMgr.SaveToTOML(s.featuresPath); err != nil {
				return nil, &RPCError{Code: InternalError, Message: err.Error()}
			}
			persisted = true
		}
		return map[string]any{"flag": flag, "persisted": persisted}, nil
	}
	evalCtx := features.EvalContext{UserID: params.UserID, Channel: params.Channel, Subject: params.SessionID}
	type flagView struct {
		*features.Flag
		Enabled bool `json:"enabled"`
	}
	list := s.featureMgr.SortedList()
	out := make([]flagView, 0, len(list))
	for _, f := range list {
		out = append(out, flagView{Flag: f, Enabled: s.featureMgr.Enabled(f.Name, evalCtx)})
	}
	return map[string]any{"flags": out}, nil
}
