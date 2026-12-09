package childruntime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/agent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
	"github.com/Sahaj-Tech-ltd/overkill/internal/subagent"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/deployhours"
)

// A delegated child gets the parent's safety walls through Configure: during
// a risky window its write to an auth file is refused (nobody can approve
// it) and the model is told why; outside the window the same write runs.
func TestChildGetsDeployHoursWallThroughConfigure(t *testing.T) {
	run := func(at time.Time) (string, error, string) {
		dir := canonicalDir(t)
		var seen string
		provider := &scriptedProvider{complete: func(_ context.Context, req providers.Request, step int) (providers.Response, error) {
			if step == 1 {
				return call("fs", map[string]any{"action": "write", "path": "internal/auth/token.go", "content": "package auth"}), nil
			}
			for _, m := range req.Messages {
				if m.Role == "tool" {
					seen += m.Content
				}
			}
			return providers.Response{Content: "done"}, nil
		}}
		cfg := config.DefaultDeployHours()
		cfg.Timezone = "UTC"
		gate, err := deployhours.New(cfg, deployhours.WithClock(func() time.Time { return at }), deployhours.WithBranchResolver(func() string { return "feature" }))
		if err != nil {
			t.Fatal(err)
		}
		f := testFactory(dir, provider)
		f.Configure = func(child *agent.Agent) { child.SetDeployHoursGate(gate) }
		worker, err := f.Build(subagent.RealWorkerConfig{Goal: "edit auth", Tools: []string{"fs"}, MaxSteps: 2})
		if err != nil {
			t.Fatal(err)
		}
		_, runErr := worker.Run(context.Background())
		data, _ := os.ReadFile(filepath.Join(dir, "internal", "auth", "token.go"))
		return string(data), runErr, seen
	}

	// Friday 2026-11-27 23:30 UTC: late night.
	data, _, seen := run(time.Date(2026, 11, 27, 23, 30, 0, 0, time.UTC))
	if data != "" {
		t.Fatalf("child wrote an auth file during a risky window: %q", data)
	}
	if !strings.Contains(seen, "Deploy-hours wall") || !strings.Contains(seen, "no one is connected to approve it") {
		t.Fatalf("child model was not told why: %q", seen)
	}

	// Tuesday noon: not risky.
	data, err, _ := run(time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC))
	if err != nil || data != "package auth" {
		t.Fatalf("write outside the window: %q %v", data, err)
	}
}
