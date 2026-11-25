package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/repomap"
)

// RepoMapTool exposes the ranked repository map (internal/repomap) to the
// agent: the workspace's most central files with their key signatures,
// sized to a token budget and optionally personalised toward focus files.
type RepoMapTool struct {
	root     string
	cacheDir func() string
}

// NewRepoMapTool maps the workspace at root. Tag caches live under the
// Overkill cache directory.
func NewRepoMapTool(root string) *RepoMapTool {
	return &RepoMapTool{root: root, cacheDir: func() string {
		dir, err := repomap.DefaultCacheDir()
		if err != nil {
			return ""
		}
		return dir
	}}
}

func (t *RepoMapTool) Name() string { return "repo_map" }

func (t *RepoMapTool) Description() string {
	return "Ranked map of the workspace: the most central source files (PageRank over which files reference symbols defined in which) with their key function, type and class signatures, trimmed to a token budget. Pass focus with the files you are working on to rank what they use higher. Go, JS/TS, Python, Rust and Java. Read-only."
}

var repoMapSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"focus":{"type":"array","items":{"type":"string","maxLength":4096},"maxItems":64,"description":"Workspace files (relative or absolute) to personalise the ranking toward."},` +
	`"tokens":{"type":"integer","minimum":64,"maximum":16384,"description":"Output budget in tokens (about 4 characters each). Default 1024."}` +
	`},"additionalProperties":false}`)

func (t *RepoMapTool) Schema() json.RawMessage { return repoMapSchema }

type repoMapInput struct {
	Focus  []string `json:"focus"`
	Tokens int      `json:"tokens"`
}

func (t *RepoMapTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in repoMapInput
	if len(input) > 0 && string(input) != "null" {
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("repo_map: %w", err)
		}
	}
	if len(in.Focus) > 64 {
		return nil, fmt.Errorf("repo_map: at most 64 focus files")
	}
	if in.Tokens < 0 || in.Tokens > 16384 {
		return nil, fmt.Errorf("repo_map: tokens must be between 64 and 16384")
	}
	if strings.TrimSpace(t.root) == "" {
		return nil, fmt.Errorf("repo_map: no workspace")
	}
	cacheDir := ""
	if t.cacheDir != nil {
		cacheDir = t.cacheDir()
	}
	m, err := repomap.Build(ctx, repomap.Options{Root: t.root, Focus: in.Focus, Tokens: in.Tokens, CacheDir: cacheDir})
	if err != nil {
		return nil, err
	}
	text := m.Text
	if text == "" {
		text = "(no supported source files found)"
	}
	return json.Marshal(text)
}
