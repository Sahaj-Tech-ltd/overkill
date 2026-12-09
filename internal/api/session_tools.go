package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// Session tools RPCs:
//
//	stash.save {text}            → {entry, dropped}
//	stash.list {}                → {entries:[{id,text,saved_at}], max_entries}
//	stash.pop  {id?}             → {entry} (removes it; newest when id is empty)
//	stash.drop {id}              → {dropped}
//	snapshots.list {session_id}  → {available, reason?, auto, keep, ref_prefix, snapshots:[…]}
//	snapshots.create {session_id, name?}         → {snapshot}
//	snapshots.rollback {session_id, target}      → {message}
//
// The draft stash is the user's stash.json in the Overkill home directory
// (session.StashStore). Snapshots are the session's git snapshots
// (agent.NewSessionCheckpointManager), the same ones /snapshot, /snapshots
// and /rollback use in chat.

type sessionToolsState struct {
	stashOnce sync.Once
	stash     *session.StashStore
	stashErr  error
	// stashPath overrides session.DefaultStashPath (tests).
	stashPath string
}

func (s *Server) stashStore() (*session.StashStore, error) {
	st := &s.sessionTools
	st.stashOnce.Do(func() {
		path := st.stashPath
		if path == "" {
			path, st.stashErr = session.DefaultStashPath()
			if st.stashErr != nil {
				return
			}
		}
		st.stash, st.stashErr = session.NewStashStore(path)
	})
	return st.stash, st.stashErr
}

type stashEntryView struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	SavedAt string `json:"saved_at"`
}

func stashView(e session.StashEntry) stashEntryView {
	return stashEntryView{ID: e.ID, Text: e.Text, SavedAt: e.SavedAt.UTC().Format(time.RFC3339)}
}

func (s *Server) handleStash(_ context.Context, method string, params []byte) (interface{}, *RPCError) {
	var p struct {
		Text string `json:"text"`
		ID   string `json:"id"`
	}
	if len(params) > 0 {
		if err := unmarshalParams(params, &p); err != nil {
			return nil, err
		}
	}
	store, err := s.stashStore()
	if err != nil {
		return nil, &RPCError{Code: InternalError, Message: "the draft stash is unavailable: " + err.Error()}
	}
	s.mu.RLock()
	maxEntries, maxChars := s.cfg.Stash.MaxEntriesOrDefault(), s.cfg.Stash.MaxEntryCharactersOrDefault()
	s.mu.RUnlock()
	switch method {
	case "stash.save":
		if strings.TrimSpace(p.Text) == "" {
			return nil, &RPCError{Code: InvalidParams, Message: "there is no draft to stash"}
		}
		if len([]rune(p.Text)) > maxChars {
			return nil, &RPCError{Code: InvalidParams, Message: fmt.Sprintf("the draft is longer than stash.max_entry_characters (%d)", maxChars)}
		}
		id, err := store.Save(p.Text)
		if err != nil {
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		dropped, _ := store.Trim(maxEntries)
		entries, _ := store.List()
		for _, e := range entries {
			if e.ID == id {
				return map[string]any{"entry": stashView(e), "dropped": dropped, "count": len(entries)}, nil
			}
		}
		return map[string]any{"entry": stashEntryView{ID: id, Text: p.Text}, "dropped": dropped, "count": len(entries)}, nil
	case "stash.list":
		entries, err := store.List()
		if err != nil {
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		out := make([]stashEntryView, 0, len(entries))
		for _, e := range entries {
			out = append(out, stashView(e))
		}
		return map[string]any{"entries": out, "max_entries": maxEntries}, nil
	case "stash.pop":
		entry, err := store.Pop(strings.TrimSpace(p.ID))
		if err != nil {
			return nil, &RPCError{Code: InvalidParams, Message: strings.TrimPrefix(err.Error(), "stash: ")}
		}
		return map[string]any{"entry": stashView(entry)}, nil
	case "stash.drop":
		if strings.TrimSpace(p.ID) == "" {
			return nil, &RPCError{Code: InvalidParams, Message: "id is required"}
		}
		if err := store.Delete(p.ID); err != nil {
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		return map[string]any{"dropped": true}, nil
	}
	return nil, &RPCError{Code: MethodNotFound, Message: "unknown method: " + method}
}

// gitSnapshotsFor returns the session's snapshot manager: the live runtime's
// when its agent is loaded, otherwise one built from the session's folder
// with the current [git_snapshots] settings.
func (s *Server) gitSnapshotsFor(ctx context.Context, sessionID string) (*agent.CheckpointManager, *RPCError) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, &RPCError{Code: InvalidParams, Message: "session_id is required"}
	}
	s.mu.RLock()
	runtime := s.sessionRuntimes[sessionID]
	store := s.sessionStore
	keep, auto := s.cfg.GitSnapshots.KeepOrDefault(), s.cfg.GitSnapshots.Enabled
	s.mu.RUnlock()
	if runtime != nil && runtime.GitSnapshots != nil {
		return runtime.GitSnapshots, nil
	}
	if store == nil {
		return nil, &RPCError{Code: InternalError, Message: "no session store"}
	}
	sess, err := store.Load(ctx, sessionID)
	if err != nil || sess == nil {
		return nil, &RPCError{Code: InvalidParams, Message: "unknown session"}
	}
	canonical, err := CanonicalSession(sess)
	if err != nil {
		return nil, &RPCError{Code: InvalidParams, Message: err.Error()}
	}
	return agent.NewSessionCheckpointManager(canonical.Folder, sessionID, keep, auto), nil
}

func (s *Server) handleSnapshots(ctx context.Context, method string, params []byte) (interface{}, *RPCError) {
	var p struct {
		SessionID string `json:"session_id"`
		Name      string `json:"name"`
		Target    string `json:"target"`
	}
	if err := unmarshalParams(params, &p); err != nil {
		return nil, err
	}
	cm, rpcErr := s.gitSnapshotsFor(ctx, p.SessionID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	switch method {
	case "snapshots.list":
		s.mu.RLock()
		keep := s.cfg.GitSnapshots.KeepOrDefault()
		s.mu.RUnlock()
		result := map[string]any{"available": true, "auto": cm.AutoEnabled(), "keep": keep, "ref_prefix": cm.RefPrefix(), "snapshots": []any{}}
		snaps, err := cm.ListSnapshots()
		if err != nil {
			if errors.Is(err, agent.ErrNotGitRepository) {
				result["available"] = false
				result["reason"] = "This chat's folder is not a git repository, so git snapshots are not taken. File checkpoints above still work."
				return result, nil
			}
			return nil, &RPCError{Code: InternalError, Message: err.Error()}
		}
		list := make([]map[string]any, 0, len(snaps))
		for i, snap := range snaps {
			created := ""
			if !snap.Time.IsZero() {
				created = snap.Time.Local().Format("2006-01-02 15:04:05")
			}
			short := snap.Hash
			if len(short) > 10 {
				short = short[:10]
			}
			list = append(list, map[string]any{"index": i, "hash": snap.Hash, "short": short, "message": strings.TrimPrefix(snap.Message, "checkpoint: "), "created": created, "ref": snap.Ref})
		}
		result["snapshots"] = list
		return result, nil
	case "snapshots.create", "snapshots.rollback":
		// Both change repository state; never while a turn runs in this chat.
		release, err := s.beginSessionOperation(p.SessionID)
		if err != nil {
			return nil, &RPCError{Code: InvalidRequest, Message: "a turn is running in this chat; stop it or wait, then try again"}
		}
		defer release()
		if method == "snapshots.create" {
			name := strings.TrimSpace(p.Name)
			if name == "" {
				name = "manual " + time.Now().Format("2006-01-02 15:04:05")
			}
			snap, err := cm.SnapshotContext(ctx, name)
			if err != nil {
				return nil, &RPCError{Code: InvalidRequest, Message: err.Error()}
			}
			return map[string]any{"snapshot": map[string]any{"hash": snap.Hash, "message": strings.TrimPrefix(snap.Message, "checkpoint: "), "ref": snap.Ref}}, nil
		}
		if s.cfg != nil && s.cfg.Security.AutonomyLevel == "readonly" {
			return nil, &RPCError{Code: InvalidRequest, Message: "configured read-only mode prevents rolling back files"}
		}
		message, err := cm.RollbackTo(ctx, p.Target)
		if err != nil {
			return nil, &RPCError{Code: InvalidRequest, Message: err.Error()}
		}
		return map[string]any{"message": message}, nil
	}
	return nil, &RPCError{Code: MethodNotFound, Message: "unknown method: " + method}
}

// sessionToolsPatch is a validated config.update patch for [git_snapshots],
// [autocommit] and [btw].
type sessionToolsPatch struct {
	snapshotsEnabled *bool
	snapshotsKeep    *int
	stages           map[string]bool
	commitTimeout    *int
	btwRounds        *int
	btwTokens        *int
}

var autocommitKeys = map[string]string{"test_pass": "test-pass", "build_green": "build-green", "lint_clean": "lint-clean", "patch_applied": "patch-applied"}

func validateSessionToolsConfigPatch(patch map[string]interface{}) (sessionToolsPatch, *RPCError) {
	var out sessionToolsPatch
	bad := func(format string, args ...any) (sessionToolsPatch, *RPCError) {
		return sessionToolsPatch{}, &RPCError{Code: InvalidParams, Message: fmt.Sprintf(format, args...)}
	}
	section := func(name string) (map[string]interface{}, bool) {
		m, ok := patch[name].(map[string]interface{})
		return m, ok
	}
	positive := func(name string, v interface{}) (*int, bool) {
		n, ok := toInt(v)
		if !ok || n <= 0 {
			return nil, false
		}
		return &n, true
	}
	if raw, exists := patch["git_snapshots"]; exists && raw != nil {
		m, ok := section("git_snapshots")
		if !ok {
			return bad("git_snapshots must be an object")
		}
		if v, exists := m["enabled"]; exists {
			b, ok := v.(bool)
			if !ok {
				return bad("git_snapshots.enabled must be a boolean")
			}
			out.snapshotsEnabled = &b
		}
		if v, exists := m["keep"]; exists {
			n, ok := positive("keep", v)
			if !ok {
				return bad("git_snapshots.keep must be a positive whole number")
			}
			out.snapshotsKeep = n
		}
	}
	if raw, exists := patch["autocommit"]; exists && raw != nil {
		m, ok := section("autocommit")
		if !ok {
			return bad("autocommit must be an object")
		}
		for key, v := range m {
			if stage, known := autocommitKeys[key]; known {
				b, ok := v.(bool)
				if !ok {
					return bad("autocommit.%s must be a boolean", key)
				}
				if out.stages == nil {
					out.stages = map[string]bool{}
				}
				out.stages[stage] = b
			} else if key == "timeout_seconds" {
				n, ok := positive(key, v)
				if !ok {
					return bad("autocommit.timeout_seconds must be a positive whole number")
				}
				out.commitTimeout = n
			}
		}
	}
	if raw, exists := patch["btw"]; exists && raw != nil {
		m, ok := section("btw")
		if !ok {
			return bad("btw must be an object")
		}
		if v, exists := m["max_tool_rounds"]; exists {
			n, ok := positive("max_tool_rounds", v)
			if !ok {
				return bad("btw.max_tool_rounds must be a positive whole number")
			}
			out.btwRounds = n
		}
		if v, exists := m["max_answer_tokens"]; exists {
			n, ok := toInt(v)
			if !ok || n < 0 {
				return bad("btw.max_answer_tokens must be zero or a positive whole number")
			}
			out.btwTokens = &n
		}
	}
	return out, nil
}

// applySessionToolsConfigPatch stores the values in s.cfg (new chats) and
// applies them to every live chat at once. The caller holds s.mu.
func (s *Server) applySessionToolsConfigPatch(p sessionToolsPatch) {
	if p.snapshotsEnabled != nil {
		s.cfg.GitSnapshots.Enabled = *p.snapshotsEnabled
	}
	if p.snapshotsKeep != nil {
		s.cfg.GitSnapshots.Keep = *p.snapshotsKeep
	}
	for stage, on := range p.stages {
		switch stage {
		case "test-pass":
			s.cfg.AutoCommit.TestPass = on
		case "build-green":
			s.cfg.AutoCommit.BuildGreen = on
		case "lint-clean":
			s.cfg.AutoCommit.LintClean = on
		case "patch-applied":
			s.cfg.AutoCommit.PatchApplied = on
		}
	}
	if p.commitTimeout != nil {
		s.cfg.AutoCommit.TimeoutSeconds = *p.commitTimeout
	}
	if p.btwRounds != nil {
		s.cfg.Btw.MaxToolRounds = *p.btwRounds
	}
	if p.btwTokens != nil {
		s.cfg.Btw.MaxAnswerTokens = *p.btwTokens
	}
	for sid, runtime := range s.sessionRuntimes {
		if runtime == nil {
			continue
		}
		if runtime.GitSnapshots != nil {
			if p.snapshotsEnabled != nil {
				runtime.GitSnapshots.SetAuto(*p.snapshotsEnabled)
			}
			if p.snapshotsKeep != nil {
				runtime.GitSnapshots.SetKeep(*p.snapshotsKeep)
			}
		}
		if runtime.AutoCommitter != nil {
			if len(p.stages) > 0 {
				runtime.AutoCommitter.ApplyStages(p.stages)
			}
			if p.commitTimeout != nil {
				runtime.AutoCommitter.SetTimeout(time.Duration(*p.commitTimeout) * time.Second)
			}
		}
		if p.btwRounds != nil || p.btwTokens != nil {
			runtime.BtwMaxToolRounds, runtime.BtwMaxTokens = s.cfg.Btw.MaxToolRoundsOrDefault(), s.cfg.Btw.MaxAnswerTokens
			if a := s.agents[sid]; a != nil {
				a.SetBtwLimits(runtime.BtwMaxToolRounds, runtime.BtwMaxTokens)
			}
		}
	}
}

// checkGitSnapshots reports the automatic git snapshot switch.
func checkGitSnapshots(s *Server, e *Exclusive) {
	if s.cfg == nil || !s.cfg.GitSnapshots.Enabled {
		setState(e, exclusiveOff, "git_snapshots.enabled is off: /snapshot, /snapshots and /rollback still work, but no snapshot is taken automatically before file-changing tools")
		return
	}
	setState(e, exclusiveOn, fmt.Sprintf("before a tool that can change files, chats in git repositories snapshot the working tree as a commit under refs/overkill/snapshots/<chat>/ (never the branch, index or stash), keeping the last %d per chat; /rollback or the Checkpoints dialog restores one", s.cfg.GitSnapshots.KeepOrDefault()))
}

// checkAutoCommit reports one autocommit stage switch.
func checkAutoCommit(stage string) exclusiveCheck {
	return func(s *Server, e *Exclusive) {
		on := s.cfg != nil && s.cfg.AutoCommit.Stages()[stage]
		if !on {
			setState(e, exclusiveOff, "off: autocommit_stage {stage:\""+stage+"\"} reports committed=false. When on, it runs git add -A && git commit on the chat's current branch")
			return
		}
		setState(e, exclusiveOn, "when the agent reports "+stage+" with autocommit_stage, it runs git add -A && git commit -m \"autocommit("+stage+"): …\" on the chat's current branch")
	}
}

// addSessionToolsConfig reports [git_snapshots], [autocommit], [btw] and
// [stash] in config.get. The caller holds s.mu.
func (s *Server) addSessionToolsConfig(result *ConfigGetResult) {
	c := s.cfg
	result.GitSnapshots = map[string]interface{}{"enabled": c.GitSnapshots.Enabled, "keep": c.GitSnapshots.KeepOrDefault()}
	result.AutoCommit = map[string]interface{}{"test_pass": c.AutoCommit.TestPass, "build_green": c.AutoCommit.BuildGreen, "lint_clean": c.AutoCommit.LintClean, "patch_applied": c.AutoCommit.PatchApplied, "timeout_seconds": c.AutoCommit.TimeoutOrDefault()}
	result.Btw = map[string]interface{}{"max_tool_rounds": c.Btw.MaxToolRoundsOrDefault(), "max_answer_tokens": c.Btw.MaxAnswerTokens}
	result.Stash = map[string]interface{}{"max_entries": c.Stash.MaxEntriesOrDefault(), "max_entry_characters": c.Stash.MaxEntryCharactersOrDefault()}
}
