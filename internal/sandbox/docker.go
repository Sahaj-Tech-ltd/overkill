// Package sandbox runs agent shell commands inside a throwaway Docker
// container (security.sandbox_enabled). The session workspace is bind-mounted
// at a fixed container path, networking is off by default, and only the
// environment variables a tool call names explicitly are passed in: the
// host's environment (API keys, tokens) never reaches the container.
//
// It is not a VM: the container shares the host kernel, and anything written
// under the mounted workspace lands on the host. Tools other than shell and
// pty_shell (file edits, git, MCP servers, browser) still run on the host.
package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// Docker is a configured Docker sandbox for one workspace.
type Docker struct {
	cfg       config.SandboxConfig
	workspace string
	// refuse, when set, makes every Command fail with it (a sandbox that
	// was requested but could not be configured never falls back to the host).
	refuse error
	// run executes a docker CLI command (tests replace it).
	run func(ctx context.Context, args ...string) (string, error)
}

// New returns a sandbox for workspace (the host folder that is mounted).
func New(cfg config.SandboxConfig, workspace string) (*Docker, error) {
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(workspace) == "" {
		return nil, fmt.Errorf("%w: the sandbox needs a workspace folder to mount", config.ErrSandboxUnsupported)
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return nil, fmt.Errorf("sandbox: workspace: %w", err)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	d := &Docker{cfg: cfg, workspace: filepath.Clean(abs)}
	d.run = d.cli
	return d, nil
}

// Config returns the effective sandbox settings.
func (d *Docker) Config() config.SandboxConfig { return d.cfg }

// Workspace returns the mounted host folder.
func (d *Docker) Workspace() string { return d.workspace }

func (d *Docker) cli(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, d.cfg.Docker, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Status is what a probe found.
type Status struct {
	Available     bool   `json:"available"`
	ServerVersion string `json:"server_version,omitempty"`
	ImagePresent  bool   `json:"image_present"`
	Reason        string `json:"reason"`
}

// Probe checks that the Docker engine answers and that the image is usable.
// It never pulls: a missing image with pull = "missing" is reported as
// available (Docker pulls it on first use); with pull = "never" it is not.
func (d *Docker) Probe(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	version, err := d.run(ctx, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		reason := "the Docker engine is not running (start Docker Desktop or the docker service)"
		var execErr *exec.Error
		// A configured binary that is not there fails three ways: exec.Error
		// from PATH lookup, a plain ENOENT from an explicit path (Linux), or
		// Windows' "executable file not found". All of them mean the CLI is
		// missing, not that the engine is down.
		if errors.As(err, &execErr) || errors.Is(err, fs.ErrNotExist) || strings.Contains(strings.ToLower(err.Error()), "executable file not found") {
			reason = fmt.Sprintf("the Docker CLI %q was not found (install Docker, or set security.sandbox.docker)", d.cfg.Docker)
		} else if ctx.Err() != nil {
			reason = "the Docker engine did not answer within " + probeTimeout.String()
		} else if detail := firstLine(version); detail != "" {
			reason += ": " + detail
		}
		return Status{Reason: reason}
	}
	st := Status{Available: true, ServerVersion: firstLine(version)}
	if _, err := d.run(ctx, "image", "inspect", "--format", "{{.Id}}", d.cfg.Image); err == nil {
		st.ImagePresent = true
		st.Reason = fmt.Sprintf("Docker %s; shell commands run in %s with %s networking, workspace mounted at %s", st.ServerVersion, d.cfg.Image, d.cfg.Network, d.cfg.WorkspaceMount)
		return st
	}
	if d.cfg.Pull == "never" {
		st.Available = false
		st.Reason = fmt.Sprintf("image %s is not on this computer and security.sandbox.pull is never (run: docker pull %s)", d.cfg.Image, d.cfg.Image)
		return st
	}
	st.Reason = fmt.Sprintf("Docker %s; image %s is not on this computer yet, Docker downloads it on the first sandboxed command", st.ServerVersion, d.cfg.Image)
	return st
}

// Require returns nil when the sandbox can run, else ErrSandboxUnsupported
// wrapped with the reason.
func (d *Docker) Require(ctx context.Context) error {
	st := cachedProbe(ctx, d)
	if st.Available {
		return nil
	}
	return fmt.Errorf("%w: %s", config.ErrSandboxUnsupported, st.Reason)
}

const (
	probeTimeout = 10 * time.Second
	probeTTL     = 30 * time.Second
)

type probeKey struct {
	docker, image, pull string
}

var (
	probeMu    sync.Mutex
	probeCache = map[probeKey]struct {
		st Status
		at time.Time
	}{}
)

// cachedProbe shares recent probe results between sessions.
func cachedProbe(ctx context.Context, d *Docker) Status {
	key := probeKey{d.cfg.Docker, d.cfg.Image, d.cfg.Pull}
	probeMu.Lock()
	if hit, ok := probeCache[key]; ok && time.Since(hit.at) < probeTTL {
		probeMu.Unlock()
		return hit.st
	}
	probeMu.Unlock()
	st := d.Probe(ctx)
	probeMu.Lock()
	probeCache[key] = struct {
		st Status
		at time.Time
	}{st, time.Now()}
	probeMu.Unlock()
	return st
}

// ForgetProbes drops cached probe results (after a settings change).
func ForgetProbes() {
	probeMu.Lock()
	probeCache = map[probeKey]struct {
		st Status
		at time.Time
	}{}
	probeMu.Unlock()
}

// Spec is one command to run in the sandbox.
type Spec struct {
	// Script is passed to sh -c inside the container.
	Script string
	// Dir is the host working directory; it must be inside the workspace.
	Dir string
	// Env holds only the variables the tool call asked for.
	Env map[string]string
	// TTY allocates a terminal (pty_shell).
	TTY bool
}

// Command builds the docker run invocation for spec. name is the container
// name, for Remove after a timeout or cancellation.
func (d *Docker) Command(ctx context.Context, spec Spec) (cmd *exec.Cmd, name string, err error) {
	if d.refuse != nil {
		return nil, "", d.refuse
	}
	dir := spec.Dir
	if dir == "" {
		dir = d.workspace
	}
	containerDir, err := d.ContainerPath(dir)
	if err != nil {
		return nil, "", err
	}
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, "", err
	}
	name = "overkill-sandbox-" + hex.EncodeToString(nonce[:])
	args := d.RunArgs(name, containerDir, spec)
	cmd = exec.CommandContext(ctx, d.cfg.Docker, args...)
	cmd.Dir = d.workspace
	return cmd, name, nil
}

// RunArgs returns the docker CLI arguments for one run (exported for tests
// and for showing users exactly what runs).
func (d *Docker) RunArgs(name, containerDir string, spec Spec) []string {
	mount := d.workspace + ":" + d.cfg.WorkspaceMount
	if d.cfg.ReadOnlyWorkspace {
		mount += ":ro"
	}
	args := []string{"run", "--rm", "-i", "--name", name, "--network", d.cfg.Network, "--pull", d.cfg.Pull,
		"--label", "dev.overkill.sandbox=1", "-v", mount, "-w", containerDir}
	if spec.TTY {
		args = append(args, "-t")
	}
	if user := hostUser(); user != "" {
		args = append(args, "--user", user)
	}
	if d.cfg.Memory != "" {
		args = append(args, "--memory", d.cfg.Memory)
	}
	if d.cfg.CPUs != "" {
		args = append(args, "--cpus", d.cfg.CPUs)
	}
	keys := make([]string, 0, len(spec.Env))
	for k := range spec.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", k+"="+spec.Env[k])
	}
	return append(args, d.cfg.Image, "sh", "-c", spec.Script)
}

// Remove force-removes a container that outlived its docker run client
// (timeout or cancellation). Best effort.
func (d *Docker) Remove(name string) {
	if name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	_, _ = d.run(ctx, "rm", "-f", name)
}

// ContainerPath maps a host directory inside the workspace to its container
// path. Directories outside the workspace are refused.
func (d *Docker) ContainerPath(hostDir string) (string, error) {
	abs, err := filepath.Abs(hostDir)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	rel, err := filepath.Rel(d.workspace, filepath.Clean(abs))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("sandbox: %s is outside the mounted workspace %s", hostDir, d.workspace)
	}
	if rel == "." {
		return d.cfg.WorkspaceMount, nil
	}
	return path.Join(d.cfg.WorkspaceMount, filepath.ToSlash(rel)), nil
}

// HostPath maps a container path under the mount back to the host. Paths
// outside the mount are returned unchanged.
func (d *Docker) HostPath(containerPath string) string {
	p := path.Clean(containerPath)
	mount := d.cfg.WorkspaceMount
	if p == mount {
		return d.workspace
	}
	if strings.HasPrefix(p, mount+"/") {
		return filepath.Join(d.workspace, filepath.FromSlash(strings.TrimPrefix(p, mount+"/")))
	}
	return containerPath
}

// Describe is a one-line summary for status pages.
func (d *Docker) Describe() string {
	ro := ""
	if d.cfg.ReadOnlyWorkspace {
		ro = " read-only"
	}
	return fmt.Sprintf("image %s, network %s, workspace mounted%s at %s", d.cfg.Image, d.cfg.Network, ro, d.cfg.WorkspaceMount)
}

// hostUser keeps files written into the mount owned by the host user on
// Linux/macOS. Docker Desktop on Windows maps ownership itself.
func hostUser() string {
	if runtime.GOOS == "windows" {
		return ""
	}
	uid, gid := os.Getuid(), os.Getgid()
	if uid < 0 || gid < 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", uid, gid)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// Refusing returns a sandbox whose every command fails with err. Callers use
// it when the sandbox was requested but cannot be configured, so tools fail
// closed instead of running on the host.
func Refusing(cfg config.SandboxConfig, err error) *Docker {
	d := &Docker{cfg: cfg.WithDefaults(), refuse: err}
	d.run = d.cli
	return d
}

// ForCommand builds the sandbox for a command-line entry point when
// security.sandbox_enabled is set (nil when it is not). Problems are
// reported through warn and produce a refusing sandbox, never host
// execution.
func ForCommand(ctx context.Context, enabled bool, cfg config.SandboxConfig, workspace string, warn func(string)) *Docker {
	if !enabled {
		return nil
	}
	d, err := New(cfg, workspace)
	if err != nil {
		if warn != nil {
			warn(err.Error())
		}
		return Refusing(cfg, err)
	}
	if err := d.Require(ctx); err != nil && warn != nil {
		warn(err.Error() + "; shell commands will fail until Docker is available")
	}
	return d
}

// Status returns a probe result, reusing one from the last 30 seconds.
func (d *Docker) Status(ctx context.Context) Status { return cachedProbe(ctx, d) }
