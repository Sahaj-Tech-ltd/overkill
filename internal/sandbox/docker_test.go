package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

func newTestDocker(t *testing.T, cfg config.SandboxConfig) *Docker {
	t.Helper()
	d, err := New(cfg, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRunArgs(t *testing.T) {
	cfg := config.DefaultSandbox()
	cfg.Memory, cfg.CPUs, cfg.ReadOnlyWorkspace = "2g", "1.5", true
	d := newTestDocker(t, cfg)
	args := d.RunArgs("box", "/workspace/sub", Spec{Script: "echo hi", Env: map[string]string{"B": "2", "A": "1"}})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"run --rm -i --name box --network none --pull missing",
		"-v " + d.Workspace() + ":/workspace:ro",
		"-w /workspace/sub",
		"--memory 2g", "--cpus 1.5",
		"-e A=1 -e B=2",
		"debian:bookworm-slim sh -c echo hi",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, " -t ") {
		t.Error("no TTY unless asked")
	}
	if runtime.GOOS != "windows" && !strings.Contains(joined, "--user ") {
		t.Error("unix runs as the host user so mounted files stay owned by them")
	}
	if !strings.Contains(strings.Join(d.RunArgs("b", "/workspace", Spec{Script: "x", TTY: true}), " "), " -t ") {
		t.Error("TTY spec adds -t")
	}
}

func TestPaths(t *testing.T) {
	d := newTestDocker(t, config.DefaultSandbox())
	sub := filepath.Join(d.Workspace(), "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err := d.ContainerPath(sub); err != nil || p != "/workspace/a/b" {
		t.Fatalf("ContainerPath = %q, %v", p, err)
	}
	if p, err := d.ContainerPath(d.Workspace()); err != nil || p != "/workspace" {
		t.Fatalf("ContainerPath(root) = %q, %v", p, err)
	}
	if _, err := d.ContainerPath(filepath.Dir(d.Workspace())); err == nil {
		t.Fatal("a folder outside the workspace is refused")
	}
	if got := d.HostPath("/workspace/a/b"); got != sub {
		t.Fatalf("HostPath = %q want %q", got, sub)
	}
	if got := d.HostPath("/etc"); got != "/etc" {
		t.Fatalf("HostPath outside mount = %q", got)
	}
	if _, err := New(config.DefaultSandbox(), ""); !errors.Is(err, config.ErrSandboxUnsupported) {
		t.Fatalf("no workspace: %v", err)
	}
}

func TestProbeReasons(t *testing.T) {
	d := newTestDocker(t, config.DefaultSandbox())
	d.run = func(ctx context.Context, args ...string) (string, error) {
		return "", &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if st := d.Probe(context.Background()); st.Available || !strings.Contains(st.Reason, "was not found") {
		t.Fatalf("missing CLI: %+v", st)
	}
	d.run = func(ctx context.Context, args ...string) (string, error) {
		return "Cannot connect to the Docker daemon", errors.New("exit status 1")
	}
	if st := d.Probe(context.Background()); st.Available || !strings.Contains(st.Reason, "not running") {
		t.Fatalf("engine down: %+v", st)
	}
	d.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "version" {
			return "29.0.0", nil
		}
		return "", errors.New("no such image")
	}
	if st := d.Probe(context.Background()); !st.Available || st.ImagePresent || !strings.Contains(st.Reason, "downloads it on the first") {
		t.Fatalf("pull missing: %+v", st)
	}
	never := config.DefaultSandbox()
	never.Pull = "never"
	n := newTestDocker(t, never)
	n.run = d.run
	if st := n.Probe(context.Background()); st.Available || !strings.Contains(st.Reason, "docker pull") {
		t.Fatalf("pull never: %+v", st)
	}
	d.run = func(ctx context.Context, args ...string) (string, error) { return "29.0.0", nil }
	if st := d.Probe(context.Background()); !st.Available || !st.ImagePresent || !strings.Contains(st.Reason, "none networking") {
		t.Fatalf("ready: %+v", st)
	}
}

// A configured docker binary that is not on disk must read as "not found",
// not as a dead engine. An explicit path makes the OS report ENOENT instead
// of exec.ErrNotFound, which is what Linux runners hit.
func TestProbeMissingBinaryPath(t *testing.T) {
	d := newTestDocker(t, config.DefaultSandbox())
	d.cfg.Docker = filepath.Join(t.TempDir(), "no-such-docker")
	d.run = d.cli
	st := d.Probe(context.Background())
	if st.Available || !strings.Contains(st.Reason, "was not found") {
		t.Fatalf("missing CLI at a path: %+v", st)
	}
}

// TestDockerRunsInContainer runs a real container when Docker is up and the
// default image is already on this computer (never pulls).
func TestDockerRunsInContainer(t *testing.T) {
	cfg := config.DefaultSandbox()
	cfg.Pull = "never"
	d := newTestDocker(t, cfg)
	if st := d.Probe(context.Background()); !st.Available {
		t.Skip("Docker sandbox not available here: " + st.Reason)
	}
	cmd, _, err := d.Command(context.Background(), Spec{Script: "pwd; ls /sys/class/net; echo made > out.txt; echo HOME_KEY=${OVERKILL_TEST_SECRET:-unset}; echo $ASKED", Env: map[string]string{"ASKED": "yes"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OVERKILL_TEST_SECRET", "leaked")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	text := string(out)
	if !strings.Contains(text, "/workspace\n") {
		t.Errorf("working dir: %s", text)
	}
	if strings.Contains(text, "eth0") || !strings.Contains(text, "lo") {
		t.Errorf("network none means loopback only: %s", text)
	}
	if !strings.Contains(text, "HOME_KEY=unset") || !strings.Contains(text, "yes") {
		t.Errorf("host env must not leak, asked env must arrive: %s", text)
	}
	if data, err := os.ReadFile(filepath.Join(d.Workspace(), "out.txt")); err != nil || strings.TrimSpace(string(data)) != "made" {
		t.Errorf("file written in the container must land in the workspace: %q %v", data, err)
	}
}
