package config

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// DeployHoursConfig is the deploy-hours wall: during the configured risky
// windows, risky actions (deploy commands, pushes to protected branches,
// force pushes, edits to auth, migration and deploy-config files) need an
// explicit approval, or are refused when Action is "block".
//
//	[deploy_hours]
//	enabled = true
//	action = "confirm"          # confirm | block
//	timezone = ""               # IANA name; "" = this computer's local zone
//	protected_branches = ["main", "master", "production", "prod", "release", "release/*"]
//	risky_paths = ["**/auth/**", "**/migrations/**", ...]
//	deploy_commands = ['\bkubectl\s+apply\b', ...]   # Go regular expressions
//
//	[[deploy_hours.windows]]
//	name = "late night"
//	days = []                   # mon..sun; empty = every day
//	start = "22:00"
//	end = "06:00"               # an end before the start runs past midnight
type DeployHoursConfig struct {
	Enabled           bool               `toml:"enabled"`
	Action            string             `toml:"action"`
	Timezone          string             `toml:"timezone"`
	Windows           []DeployHourWindow `toml:"windows"`
	ProtectedBranches []string           `toml:"protected_branches"`
	RiskyPaths        []string           `toml:"risky_paths"`
	DeployCommands    []string           `toml:"deploy_commands"`
}

// DeployHourWindow is one recurring risky window in the wall's time zone.
type DeployHourWindow struct {
	Name  string   `toml:"name"`
	Days  []string `toml:"days"`
	Start string   `toml:"start"`
	End   string   `toml:"end"`
}

// Deploy-hours actions.
const (
	DeployHoursConfirm = "confirm"
	DeployHoursBlock   = "block"
)

// DefaultDeployHours returns the shipped wall: on, asking for confirmation
// late at night (22:00-06:00, every day) and on Friday evening (from 16:00).
func DefaultDeployHours() DeployHoursConfig {
	return DeployHoursConfig{
		Enabled:  true,
		Action:   DeployHoursConfirm,
		Timezone: "",
		Windows: []DeployHourWindow{
			{Name: "late night", Start: "22:00", End: "06:00"},
			{Name: "Friday evening", Days: []string{"fri"}, Start: "16:00", End: "24:00"},
		},
		ProtectedBranches: []string{"main", "master", "production", "prod", "release", "release/*"},
		RiskyPaths: []string{
			"**/auth/**", "**/authn/**", "**/authz/**", "**/oauth/**", "**/auth.*", "**/*_auth.*", "**/*-auth.*",
			"**/migrations/**", "**/migration/**", "**/migrate/**", "**/*.migration.*",
			".github/workflows/**", "**/deploy/**", "**/k8s/**", "**/helm/**", "**/terraform/**", "**/*.tf",
		},
		DeployCommands: []string{
			`\bkubectl\s+(apply|create|delete|replace|patch|rollout|scale|set)\b`,
			`\bhelm\s+(install|upgrade|uninstall|rollback)\b`,
			`\bterraform\s+(apply|destroy|import)\b`,
			`\b(pulumi|cdk|sam|serverless|sls)\s+(up|deploy|destroy)\b`,
			`\b(fly|flyctl)\s+deploy\b`,
			`\bvercel\b.*(--prod\b|\bdeploy\b)`,
			`\bnetlify\s+deploy\b`,
			`\bgcloud\b.*\bdeploy\b`,
			`\baws\b.*\b(deploy|update-service|update-function-code)\b`,
			`\bdocker\s+(push|stack\s+deploy)\b`,
			`\b(npm|pnpm|yarn)\s+publish\b`,
			`\bcargo\s+publish\b`,
			`\bgh\s+release\s+create\b`,
			`\b(make|just|npm\s+run|pnpm\s+run|yarn)\s+(deploy|release)\b`,
			`\bansible-playbook\b`,
			`\b(prisma\s+migrate\s+deploy|alembic\s+upgrade|goose\b.*\bup|rails\s+db:migrate|rake\s+db:migrate|flyway\s+migrate)\b`,
		},
	}
}

var deployDays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// DeployWeekday maps "mon".."sun" (any case, full names accepted) to a weekday.
func DeployWeekday(day string) (time.Weekday, bool) {
	d := strings.ToLower(strings.TrimSpace(day))
	if len(d) > 3 {
		d = d[:3]
	}
	w, ok := deployDays[d]
	return w, ok
}

// ParseClock parses "HH:MM" (00:00-24:00) into minutes after midnight.
func ParseClock(s string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &h, &m); err != nil {
		return 0, fmt.Errorf("time %q must be HH:MM", s)
	}
	if h < 0 || m < 0 || m > 59 || h > 24 || (h == 24 && m != 0) {
		return 0, fmt.Errorf("time %q is out of range", s)
	}
	return h*60 + m, nil
}

// Validate checks the wall's values without loading time zones from disk
// more than once.
func (d DeployHoursConfig) Validate() error {
	switch d.Action {
	case "", DeployHoursConfirm, DeployHoursBlock:
	default:
		return fmt.Errorf("config: deploy_hours.action must be confirm or block, got %q", d.Action)
	}
	if tz := strings.TrimSpace(d.Timezone); tz != "" && !strings.EqualFold(tz, "local") {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("config: deploy_hours.timezone %q: %v", tz, err)
		}
	}
	for i, w := range d.Windows {
		if _, err := ParseClock(w.Start); err != nil {
			return fmt.Errorf("config: deploy_hours.windows[%d].start: %v", i, err)
		}
		if _, err := ParseClock(w.End); err != nil {
			return fmt.Errorf("config: deploy_hours.windows[%d].end: %v", i, err)
		}
		for _, day := range w.Days {
			if _, ok := DeployWeekday(day); !ok {
				return fmt.Errorf("config: deploy_hours.windows[%d].days: unknown day %q (use mon..sun)", i, day)
			}
		}
	}
	for _, expr := range d.DeployCommands {
		if _, err := regexp.Compile(expr); err != nil {
			return fmt.Errorf("config: deploy_hours.deploy_commands %q: %v", expr, err)
		}
	}
	return nil
}

// LoopDetectionConfig is the loop detector: it watches each turn's tool
// calls and steps in when the agent repeats the same call (same tool, same
// arguments, same result) or hits the same failure again and again.
//
//	[loop_detection]
//	enabled = true
//	repeat_threshold = 3      # identical calls with identical results within the window
//	failure_threshold = 3     # same failure (tool + error) within the window
//	window = 20               # most recent tool calls of the turn looked at; 0 = the whole turn
//	action = "steer"          # steer | stop
//	stop_after_steers = 2     # steer: stop the turn on the detection after this many notes; 0 = never
type LoopDetectionConfig struct {
	Enabled          bool   `toml:"enabled"`
	RepeatThreshold  int    `toml:"repeat_threshold"`
	FailureThreshold int    `toml:"failure_threshold"`
	Window           int    `toml:"window"`
	Action           string `toml:"action"`
	StopAfterSteers  int    `toml:"stop_after_steers"`
}

// Loop detector actions.
const (
	LoopSteer = "steer"
	LoopStop  = "stop"
)

// DefaultLoopDetection returns the shipped detector settings (on).
func DefaultLoopDetection() LoopDetectionConfig {
	return LoopDetectionConfig{Enabled: true, RepeatThreshold: 3, FailureThreshold: 3, Window: 20, Action: LoopSteer, StopAfterSteers: 2}
}

// Validate checks the detector's values.
func (l LoopDetectionConfig) Validate() error {
	switch l.Action {
	case "", LoopSteer, LoopStop:
	default:
		return fmt.Errorf("config: loop_detection.action must be steer or stop, got %q", l.Action)
	}
	if l.RepeatThreshold < 0 || l.RepeatThreshold == 1 || l.FailureThreshold < 0 || l.FailureThreshold == 1 {
		return fmt.Errorf("config: loop_detection thresholds must be 0 (off) or at least 2")
	}
	if l.Window < 0 || l.StopAfterSteers < 0 {
		return fmt.Errorf("config: loop_detection.window and stop_after_steers must not be negative")
	}
	return nil
}

// SandboxConfig is the execution sandbox used when security.sandbox_enabled
// is true: shell and pty_shell commands run in a throwaway Docker container
// with the session workspace mounted, instead of on the host.
//
//	[security.sandbox]
//	docker = "docker"                 # Docker CLI
//	image = "debian:bookworm-slim"    # needs sh; put your toolchain in it
//	network = "none"                  # none | bridge | host | any docker network name
//	workspace_mount = "/workspace"
//	read_only_workspace = false
//	pull = "missing"                  # missing | never
//	memory = ""                       # docker --memory, e.g. "2g"; "" = no limit
//	cpus = ""                         # docker --cpus, e.g. "2"; "" = no limit
type SandboxConfig struct {
	Docker            string `toml:"docker"`
	Image             string `toml:"image"`
	Network           string `toml:"network"`
	WorkspaceMount    string `toml:"workspace_mount"`
	ReadOnlyWorkspace bool   `toml:"read_only_workspace"`
	Pull              string `toml:"pull"`
	Memory            string `toml:"memory"`
	CPUs              string `toml:"cpus"`
}

// DefaultSandbox returns the shipped sandbox settings.
func DefaultSandbox() SandboxConfig {
	return SandboxConfig{Docker: "docker", Image: "debian:bookworm-slim", Network: "none", WorkspaceMount: "/workspace", Pull: "missing"}
}

var (
	sandboxName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	sandboxImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,299}$`)
	sandboxSize  = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[bkmgBKMG]?$`)
)

// Validate checks the sandbox values. It does not contact Docker.
func (s SandboxConfig) Validate() error {
	if s.Image != "" && !sandboxImage.MatchString(s.Image) {
		return fmt.Errorf("config: security.sandbox.image %q is not a valid image reference", s.Image)
	}
	if s.Network != "" && !sandboxName.MatchString(s.Network) {
		return fmt.Errorf("config: security.sandbox.network %q is not a valid network name", s.Network)
	}
	if m := s.WorkspaceMount; m != "" && (!strings.HasPrefix(m, "/") || strings.ContainsAny(m, ":,\x00") || m == "/") {
		return fmt.Errorf("config: security.sandbox.workspace_mount must be an absolute container path other than /, got %q", m)
	}
	switch s.Pull {
	case "", "missing", "never":
	default:
		return fmt.Errorf("config: security.sandbox.pull must be missing or never, got %q", s.Pull)
	}
	if s.Memory != "" && !sandboxSize.MatchString(s.Memory) {
		return fmt.Errorf("config: security.sandbox.memory %q must look like 512m or 2g", s.Memory)
	}
	if s.CPUs != "" && !sandboxSize.MatchString(s.CPUs) {
		return fmt.Errorf("config: security.sandbox.cpus %q must be a number", s.CPUs)
	}
	if strings.ContainsAny(s.Docker, "\x00\n") {
		return fmt.Errorf("config: security.sandbox.docker is not a valid program path")
	}
	return nil
}

// WithDefaults fills empty fields with the shipped defaults.
func (s SandboxConfig) WithDefaults() SandboxConfig {
	d := DefaultSandbox()
	if s.Docker == "" {
		s.Docker = d.Docker
	}
	if s.Image == "" {
		s.Image = d.Image
	}
	if s.Network == "" {
		s.Network = d.Network
	}
	if s.WorkspaceMount == "" {
		s.WorkspaceMount = d.WorkspaceMount
	}
	if s.Pull == "" {
		s.Pull = d.Pull
	}
	return s
}
