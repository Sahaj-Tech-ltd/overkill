package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Sahaj-Tech-ltd/overkill/internal/worktree"
)

// WorktreeListTool surfaces existing git worktrees.
type WorktreeListTool struct{ repo string }

func NewWorktreeListTool(repo string) *WorktreeListTool { return &WorktreeListTool{repo: repo} }
func (t *WorktreeListTool) Name() string                { return "worktree_list" }

var worktreeListToolSchema = json.RawMessage(`{"type":"object","properties":{}}`)

func (t *WorktreeListTool) Description() string {
	return "List the repository's existing git worktrees with their paths and branches. Use before adding or removing a worktree."
}

func (t *WorktreeListTool) Schema() json.RawMessage { return worktreeListToolSchema }

func (t *WorktreeListTool) Execute(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
	wts, err := worktree.List(t.repo)
	if err != nil {
		return nil, fmt.Errorf("worktree_list: %w", err)
	}
	return json.Marshal(map[string]any{"worktrees": wts})
}

// WorktreeAddTool creates a new isolated workspace.
type WorktreeAddTool struct{ repo string }
type worktreeAddInput struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

func NewWorktreeAddTool(repo string) *WorktreeAddTool { return &WorktreeAddTool{repo: repo} }
func (t *WorktreeAddTool) Name() string               { return "worktree_add" }

var worktreeAddToolSchema = json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Filesystem path for the new worktree."},"branch":{"type":"string","description":"Branch to check out in the worktree (optional)."}},"required":["path"]}`)

func (t *WorktreeAddTool) Description() string {
	return "Create a new git worktree at the given path, optionally on a branch, giving an isolated workspace. Use to work on a parallel change without disturbing the current checkout."
}

func (t *WorktreeAddTool) Schema() json.RawMessage { return worktreeAddToolSchema }

func (t *WorktreeAddTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in worktreeAddInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	if in.Path == "" {
		return nil, fmt.Errorf("worktree_add: path required")
	}
	if err := worktree.Add(t.repo, in.Path, in.Branch); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "path": in.Path, "branch": in.Branch})
}

// WorktreeRemoveTool removes a worktree (risky — agent must route via approval).
type WorktreeRemoveTool struct{ repo string }
type worktreeRemoveInput struct {
	Path  string `json:"path"`
	Force bool   `json:"force"`
}

func NewWorktreeRemoveTool(repo string) *WorktreeRemoveTool { return &WorktreeRemoveTool{repo: repo} }
func (t *WorktreeRemoveTool) Name() string                  { return "worktree_remove" }

var worktreeRemoveToolSchema = json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"Path of the worktree to remove."},"force":{"type":"boolean","description":"Remove even if the worktree has uncommitted changes."}},"required":["path"]}`)

func (t *WorktreeRemoveTool) Description() string {
	return "Remove a git worktree by path; force discards uncommitted changes in it. Destructive — only use on worktrees you created and no longer need."
}

func (t *WorktreeRemoveTool) Schema() json.RawMessage { return worktreeRemoveToolSchema }

func (t *WorktreeRemoveTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in worktreeRemoveInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	if in.Path == "" {
		return nil, fmt.Errorf("worktree_remove: path required")
	}
	var err error
	if in.Force {
		err = worktree.RemoveForce(t.repo, in.Path)
	} else {
		err = worktree.Remove(t.repo, in.Path)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"ok": true, "path": in.Path})
}
