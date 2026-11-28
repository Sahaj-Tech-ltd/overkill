package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/codeintel"
	"github.com/Sahaj-Tech-ltd/overkill/internal/featuremap"
)

// ── feature_lookup ─────────────────────────────────────────────────────

type featureLookupTool struct{ *codeIntelBase }

func (t *featureLookupTool) Name() string { return "feature_lookup" }

func (t *featureLookupTool) Description() string {
	return "Which product feature(s) own a piece of code, and how it reaches the UI. Give a symbol (Name, Type.Method, pkg.Type.Method), a file:line, a feature map node id (go:~/internal/x.F, js:desktop/src/a.js#f, rpc:…, ui:…) or a feature id. Answers from the workspace's feature map (docs/featuremap/chains.json and members.json, built by tools/featuremap): the owning features, most specific first, each with its UI status, its best chain from code to a UI element with file:line per step, or where the search stopped when no chain reaches a UI (??). Read-only; says so when the workspace has no feature map."
}

func (t *featureLookupTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"query":{"type":"string","maxLength":1000,"description":"Symbol, file:line, node id or feature id, e.g. 'LLMRewriter.Rewrite', 'internal/rewriter/llm_rewriter.go:43', 'prompt-rewriter'."}` +
		`},"required":["query"],"additionalProperties":false}`)
}

func (t *featureLookupTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Query string `json:"query"`
	}
	if err := decodeInput(t.Name(), input, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Query) == "" {
		return nil, fmt.Errorf("feature_lookup: give a symbol, file:line, node id or feature id")
	}
	text, err := FeatureLookup(ctx, t.root, in.Query)
	if err != nil {
		return nil, err
	}
	return textResult(text)
}

// FeatureLookup answers a feature_lookup query for the workspace at root as
// text. Without a feature map it returns an explanation, not an error.
func FeatureLookup(ctx context.Context, root, query string) (string, error) {
	m, res, err := FeatureLookupResult(ctx, root, query)
	if errors.Is(err, featuremap.ErrNoMap) {
		return NoFeatureMapText, nil
	}
	if err != nil {
		return "", err
	}
	return m.Format(res), nil
}

// NoFeatureMapText is feature_lookup's answer in a workspace without a map.
const NoFeatureMapText = "No feature map in this workspace: " + featuremap.Dir + "/chains.json and members.json are missing. " +
	"They are written by `node tools/featuremap/run.mjs` (or `make featuremap`) in repositories that have tools/featuremap.\n"

// FeatureLookupResult loads the feature map of root's repository and answers
// query. file:line queries name the enclosing definition through the code
// index. It returns featuremap.ErrNoMap when the repository has no map.
func FeatureLookupResult(ctx context.Context, root, query string) (*featuremap.Map, *featuremap.Result, error) {
	if strings.TrimSpace(root) == "" {
		return nil, nil, fmt.Errorf("feature_lookup: no workspace")
	}
	if r, err := codeintel.NormalizeRoot(ctx, root); err == nil {
		root = r
	}
	m, err := featuremap.Load(root)
	if err != nil {
		return nil, nil, err
	}
	resolve := func(rel string, line int) []string {
		e, err := codeintel.Shared()
		if err != nil {
			return nil
		}
		names, _ := e.DefinitionsAt(ctx, root, rel, line)
		return names
	}
	return m, m.Lookup(query, resolve), nil
}
