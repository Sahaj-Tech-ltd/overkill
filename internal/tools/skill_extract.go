// Package tools — skill_extract surfaces skills.Extract so the agent can
// auto-create a SKILL.md after solving a problem (master plan §6.2 Voyager).
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Sahaj-Tech-ltd/overkill/internal/skills"
)

// SkillExtractTool writes a new SKILL.md under ~/.overkill/skills/<name>/.
type SkillExtractTool struct {
	outputDir string // typically ~/.overkill/skills
}

// NewSkillExtractTool wires the output directory. Pass empty to default to
// ~/.overkill/skills.
func NewSkillExtractTool(outputDir string) *SkillExtractTool {
	if outputDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			outputDir = filepath.Join(home, ".overkill", "skills")
		}
	}
	return &SkillExtractTool{outputDir: outputDir}
}

func (t *SkillExtractTool) Name() string { return "skill_extract" }

var skillExtractToolSchema = json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"Skill name; becomes the skill's directory under the skills folder."},"description":{"type":"string","description":"One-line summary of what the skill does."},"tags":{"type":"array","items":{"type":"string"},"description":"Optional tags for discovery."},"triggers":{"type":"array","items":{"type":"string"},"description":"Optional phrases or situations that should trigger the skill."},"transcript":{"type":"string","description":"Optional transcript or notes of the solved problem to distill into the skill body."}},"required":["name"]}`)

func (t *SkillExtractTool) Description() string {
	return "Write a reusable SKILL.md under the user's skills directory capturing how a problem was solved. Use after successfully solving a problem likely to recur."
}

func (t *SkillExtractTool) Schema() json.RawMessage { return skillExtractToolSchema }

type skillExtractInput struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Triggers    []string `json:"triggers,omitempty"`
	Transcript  string   `json:"transcript,omitempty"`
}

func (t *SkillExtractTool) Execute(ctx context.Context, in json.RawMessage) (json.RawMessage, error) {
	if t.outputDir == "" {
		return errorJSON("skill_extract: output dir not configured"), nil
	}
	var req skillExtractInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, fmt.Errorf("skill_extract: %w", err)
	}
	if req.Name == "" {
		return errorJSON("name is required"), nil
	}
	res, err := skills.Extract(skills.ExtractRequest{
		Name:        req.Name,
		Description: req.Description,
		Tags:        req.Tags,
		Triggers:    req.Triggers,
		Transcript:  req.Transcript,
		OutputDir:   t.outputDir,
	})
	if err != nil {
		return errorJSON(err.Error()), nil
	}
	out, _ := json.Marshal(res)
	return out, nil
}
