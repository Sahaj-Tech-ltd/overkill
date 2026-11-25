package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/automation"
	"github.com/Sahaj-Tech-ltd/overkill/internal/browser"
	"github.com/Sahaj-Tech-ltd/overkill/internal/browser/devbrowser"
	"github.com/Sahaj-Tech-ltd/overkill/internal/checkpoint"
	"github.com/Sahaj-Tech-ltd/overkill/internal/compaction/seahorse"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/lsp"
	"github.com/Sahaj-Tech-ltd/overkill/internal/memory"
	"github.com/Sahaj-Tech-ltd/overkill/internal/multimodal"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tags"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/imagegen"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/mediagen"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/messaging"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/tts"
	"github.com/Sahaj-Tech-ltd/overkill/internal/vision"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
)

type describedTool interface{ Description() string }
type schemaTool interface{ Schema() json.RawMessage }

// fullFactoryDeps populates every optional dependency so NewDefaultRegistry
// registers every tool it knows about. Interface deps are satisfied by
// anonymous structs embedding a nil interface: construction only checks
// non-nil, and the test never executes a tool.
func fullFactoryDeps(t *testing.T) tools.FactoryDeps {
	t.Helper()
	cwd := t.TempDir()
	deps := tools.FactoryDeps{
		Canvas:              func(context.Context, string, string) (json.RawMessage, error) { return nil, nil },
		CWD:                 cwd,
		BrowserManager:      &browser.Manager{},
		DevBrowserManager:   &devbrowser.Manager{},
		VisionDescriber:     struct{ vision.Describer }{},
		LSPQuerier:          struct{ tools.LSPQuerier }{},
		LSPManager:          &lsp.Manager{},
		MemoryOrchestrator:  &memory.Orchestrator{},
		PlanQuerier:         struct{ tools.PlanQuerier }{},
		CheckpointManager:   &checkpoint.Manager{},
		SubagentManager:     &subagent.Manager{},
		GoalQuerier:         struct{ tools.GoalQuerier }{},
		TasksStore:          struct{ tools.TasksStore }{},
		SegmentsStore:       struct{ tools.SegmentsStore }{},
		StandingOrdersStore: struct{ tools.StandingOrdersStore }{},
		JournalQuerier:      struct{ tools.JournalQuerier }{},
		JournalReader:       struct{ tools.JournalReader }{},
		PlaybooksStore:      struct{ tools.PlaybooksStore }{},
		AutomationLister:    struct{ tools.AutomationLister }{},
		CronLister:          struct{ tools.CronLister }{},
		FailHypoQuerier:     struct{ tools.FailHypoQuerier }{},
		LearningsQuerier:    struct{ tools.LearningsQuerier }{},
		LearnRecorder:       struct{ tools.LearnRecorder }{},
		PipelineRunner:      struct{ tools.PipelineRunner }{},
		ProjectRootResolver: func() string { return cwd },
		AskUserBridge:       func(context.Context, string, []string) (string, int, bool) { return "", 0, true },
		AlarmGateway:        struct{ tools.AlarmGateway }{},
		TagsManager:         &tags.Manager{},
		ArchitectureWall:    &walls.ArchitectureWall{},
		OuroborosWall:       &walls.OuroborosWall{},
		RegressionBank:      &walls.RegressionBank{},
		AutoCommitter:       &automation.AutoCommitter{},
		MultimodalRegistry:  &multimodal.Registry{},
		IntrospectDir:       cwd,
		SkillExtractDir:     cwd,
	}
	// ExtraTools mirror cmd/overkill/runtime_setup.go.
	deps.ExtraTools = append(deps.ExtraTools, tools.NewCoordinationTools(nil, "peer")...)
	deps.ExtraTools = append(deps.ExtraTools, tools.NewCoordinationContractTool(nil, "peer"))
	deps.ExtraTools = append(deps.ExtraTools, tools.NewDAGMemoryTools(&seahorse.PostgresStore{}, "session")...)
	deps.ExtraTools = append(deps.ExtraTools,
		tts.New(config.TTSConfig{}),
		messaging.New(config.GatewayConfig{}),
		imagegen.New(config.ImageGenConfig{}),
		mediagen.NewVideoTool(config.MediaGenConfig{}, cwd),
		mediagen.NewMusicTool(config.MediaGenConfig{}),
	)
	return deps
}

func assertToolMetadata(t *testing.T, tool tools.Tool) {
	t.Helper()
	name := tool.Name()
	d, ok := tool.(describedTool)
	if !ok || strings.TrimSpace(d.Description()) == "" {
		t.Errorf("%s: missing Description()", name)
	}
	s, ok := tool.(schemaTool)
	if !ok {
		t.Errorf("%s: missing Schema()", name)
		return
	}
	var schema map[string]any
	if err := json.Unmarshal(s.Schema(), &schema); err != nil {
		t.Errorf("%s: schema is not valid JSON: %v", name, err)
		return
	}
	if schema["type"] != "object" {
		t.Errorf("%s: schema top-level type = %v, want object", name, schema["type"])
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Errorf("%s: schema has no properties object", name)
		return
	}
	if req, ok := schema["required"]; ok {
		list, ok := req.([]any)
		if !ok {
			t.Errorf("%s: required is not an array", name)
			return
		}
		for _, r := range list {
			if _, ok := props[r.(string)]; !ok {
				t.Errorf("%s: required field %q not in properties", name, r)
			}
		}
	}
}

func TestDefaultRegistryToolsHaveDescriptionAndObjectSchema(t *testing.T) {
	reg := tools.NewDefaultRegistry(fullFactoryDeps(t))
	names := reg.List()
	if len(names) < 100 {
		t.Fatalf("expected the fully-populated registry to hold 100+ tools, got %d", len(names))
	}
	for _, name := range names {
		tool, err := reg.Get(name)
		if err != nil {
			t.Fatalf("Get(%s): %v", name, err)
		}
		assertToolMetadata(t, tool)
	}
}

func TestRemoteCoordinationToolsHaveObjectSchema(t *testing.T) {
	list, err := tools.NewRemoteCoordinationTools("http://127.0.0.1:1", strings.Repeat("ab", 32))
	if err != nil {
		t.Skipf("remote coordination tools unavailable: %v", err)
	}
	for _, tool := range list {
		assertToolMetadata(t, tool)
	}
}
