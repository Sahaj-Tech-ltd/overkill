package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
	"github.com/Sahaj-Tech-ltd/overkill/internal/codeintel"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/features"
)

// Blast-radius hooks (optional, off by default). Turn on with
//
//	[blast_radius]
//	default = true
//
// in features.toml (Settings → feature flags in the desktop), or
// OVERKILL_BLAST_RADIUS=1. When on, `overkill hook` adds to the agent's
// context:
//   - before a plan is presented (Claude Code's ExitPlanMode), the call sites
//     across registered repositories of the symbols the plan names;
//   - after an edit, references to definitions whose signature changed or
//     that were removed, in files the session has not edited.
//
// Both read only an existing index; they never build one inside a hook.

const blastFlag = "blast_radius"

func blastRadiusEnabled() bool {
	if v := os.Getenv("OVERKILL_BLAST_RADIUS"); v != "" {
		return v == "1" || strings.EqualFold(v, "true")
	}
	home, err := config.ConfigDir()
	if err != nil {
		return false
	}
	m := features.NewManager()
	m.RegisterBuiltins()
	if err := m.LoadFromTOML(filepath.Join(home, "features.toml")); err != nil && !os.IsNotExist(err) {
		return false
	}
	return m.Enabled(blastFlag, features.EvalContext{})
}

var hookEditTools = map[string]bool{"Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true, "edit_file": true, "write_file": true, "apply_patch": true}

// blastHookContext returns extra context for a Claude Code hook event, or ""
// when the feature is off, nothing applies, or anything fails.
func blastHookContext(ctx context.Context, event string, in hookInput) string {
	if !blastRadiusEnabled() || in.Cwd == "" {
		return ""
	}
	e, err := codeintel.Shared()
	if err != nil {
		return ""
	}
	// Never build an index inside a hook: only use one that exists.
	if _, err := e.Shard(ctx, in.Cwd, false); err != nil {
		return ""
	}
	switch {
	case event == "pre-tool" && in.ToolName == "ExitPlanMode":
		plan := hookStringField(in.ToolInput, "plan")
		if plan == "" {
			return ""
		}
		entries, err := e.PlanBlastRadius(ctx, in.Cwd, plan, 8, 10)
		if err != nil {
			return ""
		}
		return codeintel.FormatBlast(entries, "Overkill blast radius: symbols this plan touches and where they are called. Account for these call sites in the plan:")
	case event == "post-tool" && hookEditTools[in.ToolName]:
		path := hookStringField(in.ToolInput, "file_path")
		if path == "" {
			path = hookStringField(in.ToolInput, "notebook_path")
		}
		if path == "" {
			return ""
		}
		state := loadBlastState(e, in.SessionID)
		edited := state.Edited
		entries, err := e.EditBlastRadius(ctx, in.Cwd, path, edited, 10)
		state.addEdited(path)
		if err != nil {
			state.save(e, in.SessionID)
			return ""
		}
		var fresh []codeintel.BlastEntry
		for _, en := range entries {
			key := en.Symbol + "\x00" + en.Change + "\x00" + en.Definition.Path
			if state.Warned[key] {
				continue
			}
			state.Warned[key] = true
			fresh = append(fresh, en)
		}
		state.save(e, in.SessionID)
		return codeintel.FormatBlast(fresh, "Overkill blast radius: this edit changed definitions that are still referenced in files you have not edited. Update them or confirm they still work:")
	}
	return ""
}

// blastState remembers, per agent session, which files were edited and
// which changes were already reported.
type blastState struct {
	Edited  []string        `json:"edited"`
	Warned  map[string]bool `json:"warned"`
	Updated time.Time       `json:"updated"`
}

func blastStatePath(e *codeintel.Engine, session string) string {
	sum := sha256.Sum256([]byte(session))
	return filepath.Join(e.Dir, "hook-sessions", hex.EncodeToString(sum[:8])+".json")
}

func loadBlastState(e *codeintel.Engine, session string) *blastState {
	st := &blastState{Warned: map[string]bool{}}
	if session == "" {
		return st
	}
	if data, err := os.ReadFile(blastStatePath(e, session)); err == nil {
		_ = json.Unmarshal(data, st)
		if st.Warned == nil {
			st.Warned = map[string]bool{}
		}
	}
	return st
}

func (s *blastState) addEdited(p string) {
	for _, x := range s.Edited {
		if x == p {
			return
		}
	}
	if len(s.Edited) < 2000 {
		s.Edited = append(s.Edited, p)
	}
}

func (s *blastState) save(e *codeintel.Engine, session string) {
	if session == "" {
		return
	}
	s.Updated = time.Now().UTC()
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	p := blastStatePath(e, session)
	if os.MkdirAll(filepath.Dir(p), 0o750) == nil {
		_ = atomicfile.WriteFile(p, data, 0o600)
	}
}

var indexHookCmd = &cobra.Command{
	Use:   "hook <pre-plan|post-edit>",
	Short: "Blast-radius hook for Claude Code (PreToolUse on ExitPlanMode, PostToolUse on edits)",
	Long: `Reads a Claude Code hook event on stdin and, when the blast_radius feature
flag is on (or OVERKILL_BLAST_RADIUS=1), answers with additional context:
pre-plan lists the call sites of the symbols a plan names; post-edit lists
references to changed definitions in files not yet edited. ` + "`overkill hook`" + `
already does this for the sessions the desktop starts; this command is for
wiring it into other Claude Code setups. Prints nothing on any error.`,
	Args:              cobra.ExactArgs(1),
	SilenceUsage:      true,
	SilenceErrors:     true,
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE: func(cmd *cobra.Command, args []string) error {
		event := map[string]string{"pre-plan": "pre-tool", "post-edit": "post-tool"}[args[0]]
		if event == "" {
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), hookMaxStdin))
		if err != nil {
			return nil
		}
		var in hookInput
		if json.Unmarshal(raw, &in) != nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), hookTimeout)
		defer cancel()
		text := blastHookContext(ctx, event, in)
		if text == "" {
			return nil
		}
		name := map[string]string{"pre-tool": "PreToolUse", "post-tool": "PostToolUse"}[event]
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"hookSpecificOutput": hookSpecificOutput{HookEventName: name, AdditionalContext: clipHook(text, hookContextLimit)}})
	},
}
