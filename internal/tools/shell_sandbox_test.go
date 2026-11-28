package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/sandbox"
)

// The shell tool in sandbox mode runs in Docker (skipped when Docker or the
// image is not available here; it never pulls).
func TestShellToolRunsInDockerSandbox(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultSandbox()
	cfg.Pull = "never"
	sb, err := sandbox.New(cfg, ws)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Require(context.Background()); err != nil {
		t.Skip(err.Error())
	}
	shell := NewShellTool(func(s *ShellTool) { s.defaultWorkingDir = ws }, WithSandbox(sb))
	raw, err := shell.Execute(context.Background(), json.RawMessage(`{"command":"cat /etc/os-release | head -1; cd sub && echo inside > f.txt; exit 3","working_dir":"."}`))
	if err != nil {
		t.Fatal(err)
	}
	var out ShellOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Stdout, "Debian") {
		t.Errorf("command must run in the container image, got %q", out.Stdout)
	}
	if out.ExitCode != 3 {
		t.Errorf("exit code = %d", out.ExitCode)
	}
	if data, _ := os.ReadFile(filepath.Join(sb.Workspace(), "sub", "f.txt")); strings.TrimSpace(string(data)) != "inside" {
		t.Errorf("workspace write did not reach the host: %q", data)
	}
	raw, err = shell.Execute(context.Background(), json.RawMessage(`{"command":"cd sub && pwd"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(raw, &out)
	if out.Cwd != filepath.Join(sb.Workspace(), "sub") || !strings.Contains(out.Stdout, "/workspace/sub") {
		t.Errorf("cwd maps back to the host: cwd=%q stdout=%q", out.Cwd, out.Stdout)
	}
}
