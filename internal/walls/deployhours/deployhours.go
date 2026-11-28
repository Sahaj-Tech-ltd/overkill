// Package deployhours is the deploy-hours wall: a time-of-day / weekday gate
// for risky actions. During a configured risky window (late night and Friday
// evening by default, in the user's local time zone) deploy commands, pushes
// to protected branches, force pushes and edits to auth, migration and
// deploy-config files need an explicit approval, or are refused outright when
// the wall's action is "block".
//
// The gate is pure: the clock and the current-branch lookup are injected, so
// the agent can wire real ones and tests can pin a time.
package deployhours

import (
	"context"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // IANA zones on systems without a zoneinfo database (Windows)

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// Action is what the agent is about to do, as the wall sees it.
type Action struct {
	Tool string
	// Command is the shell command line, when the tool runs one.
	Command string
	// GitPush is set for a typed git tool push (no command line).
	GitPush bool
	// Paths are files the call writes (file tools, or shell redirections).
	Paths []string
}

// Verdict is the wall's decision for one action.
type Verdict struct {
	// Risky is true when the action is classified as risky at any hour.
	Risky bool
	// Category is deploy, push, force push or file.
	Category string
	// Detail says what matched, e.g. "git push to main".
	Detail string
	// Window is the active risky window's description, when one is active.
	Window string
	// Active is Risky during a risky window: the wall applies.
	Active bool
	// Block is true when the wall refuses (action = block) rather than asks.
	Block bool
}

// Reason is the one-line explanation shown to the user and the model.
func (v Verdict) Reason() string {
	if !v.Active {
		return ""
	}
	verb := "needs your explicit approval"
	if v.Block {
		verb = "is blocked"
	}
	return fmt.Sprintf("Deploy-hours wall: %s %s during %s (deploy_hours in config.toml)", v.Detail, verb, v.Window)
}

type window struct {
	name       string
	days       map[time.Weekday]bool
	start, end int // minutes after midnight; end <= start wraps past midnight
}

// Gate evaluates actions against the configured windows.
type Gate struct {
	cfg      config.DeployHoursConfig
	loc      *time.Location
	windows  []window
	branches []string
	paths    []string
	commands []*regexp.Regexp
	now      func() time.Time
	branch   func() string
}

// Option customises a Gate.
type Option func(*Gate)

// WithClock injects the clock (tests).
func WithClock(now func() time.Time) Option { return func(g *Gate) { g.now = now } }

// WithBranchResolver injects the current-branch lookup used for a push that
// names no branch. "" means unknown, which counts as a protected branch.
func WithBranchResolver(fn func() string) Option { return func(g *Gate) { g.branch = fn } }

// New builds a gate. A disabled config yields a gate that never applies.
func New(cfg config.DeployHoursConfig, opts ...Option) (*Gate, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Action == "" {
		cfg.Action = config.DeployHoursConfirm
	}
	g := &Gate{cfg: cfg, loc: time.Local, now: time.Now}
	if tz := strings.TrimSpace(cfg.Timezone); tz != "" && !strings.EqualFold(tz, "local") {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return nil, err
		}
		g.loc = loc
	}
	for i, w := range cfg.Windows {
		start, _ := config.ParseClock(w.Start)
		end, _ := config.ParseClock(w.End)
		name := strings.TrimSpace(w.Name)
		if name == "" {
			name = fmt.Sprintf("window %d", i+1)
		}
		win := window{name: name, start: start, end: end}
		if len(w.Days) > 0 {
			win.days = map[time.Weekday]bool{}
			for _, d := range w.Days {
				wd, _ := config.DeployWeekday(d)
				win.days[wd] = true
			}
		}
		g.windows = append(g.windows, win)
	}
	for _, b := range cfg.ProtectedBranches {
		if b = strings.TrimSpace(b); b != "" {
			g.branches = append(g.branches, b)
		}
	}
	for _, p := range cfg.RiskyPaths {
		if p = strings.TrimSpace(p); p != "" {
			g.paths = append(g.paths, strings.ToLower(strings.ReplaceAll(p, "\\", "/")))
		}
	}
	for _, expr := range cfg.DeployCommands {
		g.commands = append(g.commands, regexp.MustCompile("(?i)"+expr))
	}
	for _, opt := range opts {
		opt(g)
	}
	return g, nil
}

// Enabled reports whether the wall is switched on.
func (g *Gate) Enabled() bool { return g != nil && g.cfg.Enabled }

// Config returns the configuration the gate was built from.
func (g *Gate) Config() config.DeployHoursConfig { return g.cfg }

// Check classifies the action and applies the windows.
func (g *Gate) Check(a Action) Verdict {
	if !g.Enabled() {
		return Verdict{}
	}
	v := g.Classify(a)
	if !v.Risky {
		return v
	}
	if name, ok := g.ActiveWindow(g.now()); ok {
		v.Active = true
		v.Window = name
		v.Block = g.cfg.Action == config.DeployHoursBlock
	}
	return v
}

// ActiveWindow returns the description of the risky window containing t.
func (g *Gate) ActiveWindow(t time.Time) (string, bool) {
	if g == nil {
		return "", false
	}
	local := t.In(g.loc)
	minute := local.Hour()*60 + local.Minute()
	today := local.Weekday()
	yesterday := (today + 6) % 7
	for _, w := range g.windows {
		if w.end > w.start {
			if minute >= w.start && minute < w.end && w.onDay(today) {
				return g.describe(w), true
			}
			continue
		}
		if w.end == w.start {
			continue // empty window
		}
		// Wraps past midnight: the evening part belongs to today, the
		// morning part to the day the window started (yesterday).
		if minute >= w.start && w.onDay(today) {
			return g.describe(w), true
		}
		if minute < w.end && w.onDay(yesterday) {
			return g.describe(w), true
		}
	}
	return "", false
}

func (w window) onDay(d time.Weekday) bool { return w.days == nil || w.days[d] }

func clock(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

func (g *Gate) describe(w window) string {
	return fmt.Sprintf("%s (%s, %s-%s %s)", w.name, w.dayText(), clock(w.start), clock(w.end), g.zoneName())
}

func (w window) dayText() string {
	if w.days == nil {
		return "every day"
	}
	var names []string
	for d := time.Sunday; d <= time.Saturday; d++ {
		if w.days[d] {
			names = append(names, d.String()[:3])
		}
	}
	return strings.Join(names, ", ")
}

func (g *Gate) zoneName() string {
	if tz := strings.TrimSpace(g.cfg.Timezone); tz != "" && !strings.EqualFold(tz, "local") {
		return tz
	}
	return "local time"
}

// Describe summarises the wall's configuration for status pages.
func (g *Gate) Describe() string {
	if g == nil {
		return ""
	}
	var parts []string
	for _, w := range g.windows {
		parts = append(parts, fmt.Sprintf("%s %s %s-%s", w.name, w.dayText(), clock(w.start), clock(w.end)))
	}
	windows := "no windows"
	if len(parts) > 0 {
		windows = strings.Join(parts, "; ")
	}
	action := "asks for explicit approval"
	if g.cfg.Action == config.DeployHoursBlock {
		action = "blocks"
	}
	return fmt.Sprintf("%s (%s): %s deploy commands, pushes to %s, force pushes and edits to %d risky path patterns (auth, migrations, deploy config)",
		windows, g.zoneName(), action, strings.Join(g.branches, ", "), len(g.paths))
}

// Classify reports whether an action is risky, ignoring the clock.
func (g *Gate) Classify(a Action) Verdict {
	if g == nil {
		return Verdict{}
	}
	if a.GitPush {
		if v := g.pushVerdict(nil); v.Risky {
			return v
		}
	}
	if cmd := strings.TrimSpace(a.Command); cmd != "" {
		for _, seg := range splitCommands(cmd) {
			if args, ok := gitPushArgs(seg); ok {
				if v := g.pushVerdict(args); v.Risky {
					return v
				}
				continue
			}
			for _, re := range g.commands {
				if re.MatchString(seg) {
					return Verdict{Risky: true, Category: "deploy", Detail: fmt.Sprintf("deploy command %q", shorten(seg, 80))}
				}
			}
		}
	}
	for _, p := range a.Paths {
		if pattern, ok := g.matchPath(p); ok {
			return Verdict{Risky: true, Category: "file", Detail: fmt.Sprintf("editing %s (matches %s)", shorten(p, 120), pattern)}
		}
	}
	return Verdict{}
}

// pushVerdict classifies git push arguments (nil = the git tool's plain push).
func (g *Gate) pushVerdict(args []string) Verdict {
	var refs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-f" || arg == "--force" || strings.HasPrefix(arg, "--force-with-lease") || strings.HasPrefix(arg, "--force-if-includes"):
			return Verdict{Risky: true, Category: "force push", Detail: "git push --force"}
		case arg == "--all" || arg == "--mirror":
			return Verdict{Risky: true, Category: "push", Detail: "git push " + arg}
		case arg == "--delete" || arg == "-d":
			return Verdict{Risky: true, Category: "push", Detail: "git push --delete"}
		case arg == "-o" || arg == "--push-option" || arg == "--repo" || arg == "--receive-pack" || arg == "--exec":
			i++ // the next token is this flag's value, not a refspec
		case len(arg) > 2 && arg[0] == '-' && arg[1] != '-' && strings.ContainsRune(arg[1:], 'f'):
			return Verdict{Risky: true, Category: "force push", Detail: "git push " + arg + " (force)"}
		case len(arg) > 2 && arg[0] == '-' && arg[1] != '-' && strings.ContainsRune(arg[1:], 'd'):
			return Verdict{Risky: true, Category: "push", Detail: "git push " + arg + " (delete)"}
		case strings.HasPrefix(arg, "-"):
		default:
			refs = append(refs, arg)
		}
	}
	if len(refs) > 1 {
		for _, ref := range refs[1:] {
			if strings.HasPrefix(ref, ":") && len(ref) > 1 {
				return Verdict{Risky: true, Category: "push", Detail: fmt.Sprintf("git push %s (deletes a remote branch)", ref)}
			}
			if strings.HasPrefix(ref, "+") {
				return Verdict{Risky: true, Category: "force push", Detail: fmt.Sprintf("git push %s (forced refspec)", ref)}
			}
			dst := ref
			if i := strings.LastIndex(ref, ":"); i >= 0 {
				dst = ref[i+1:]
				if dst == "" { // ":branch" deletes; "src:" is invalid
					dst = ref
				}
			}
			dst = strings.TrimPrefix(strings.TrimPrefix(dst, ":"), "refs/heads/")
			if dst == "HEAD" {
				dst = g.currentBranch()
			}
			if g.protected(dst) {
				return Verdict{Risky: true, Category: "push", Detail: "git push to " + nonEmpty(dst, "an unknown branch")}
			}
		}
		return Verdict{}
	}
	branch := g.currentBranch()
	if g.protected(branch) {
		return Verdict{Risky: true, Category: "push", Detail: "git push to " + nonEmpty(branch, "the current branch (unknown)")}
	}
	return Verdict{}
}

func (g *Gate) currentBranch() string {
	if g.branch == nil {
		return ""
	}
	return strings.TrimSpace(g.branch())
}

// protected reports whether a branch is protected; "" (unknown) counts.
func (g *Gate) protected(branch string) bool {
	if branch == "" {
		return true
	}
	for _, pattern := range g.branches {
		if pattern == branch {
			return true
		}
		if ok, _ := path.Match(pattern, branch); ok {
			return true
		}
	}
	return false
}

func (g *Gate) matchPath(p string) (string, bool) {
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"))
	norm = strings.TrimPrefix(norm, "./")
	if norm == "" {
		return "", false
	}
	for _, pattern := range g.paths {
		if globMatch(pattern, norm) {
			return pattern, true
		}
	}
	return "", false
}

// globMatch matches slash-separated paths: "*" stays within a segment and
// "**" spans any number of segments (including none). A pattern that does
// not start with "**/" may also match a trailing part of an absolute path.
func globMatch(pattern, name string) bool {
	pp := strings.Split(pattern, "/")
	np := strings.Split(strings.Trim(name, "/"), "/")
	if matchSegments(pp, np) {
		return true
	}
	if pp[0] != "**" {
		for i := 1; i < len(np); i++ {
			if matchSegments(pp, np[i:]) {
				return true
			}
		}
	}
	return false
}

func matchSegments(pp, np []string) bool {
	for len(pp) > 0 {
		if pp[0] == "**" {
			rest := pp[1:]
			if len(rest) == 0 {
				return true
			}
			for i := 0; i <= len(np); i++ {
				if matchSegments(rest, np[i:]) {
					return true
				}
			}
			return false
		}
		if len(np) == 0 {
			return false
		}
		if ok, _ := path.Match(pp[0], np[0]); !ok {
			return false
		}
		pp, np = pp[1:], np[1:]
	}
	return len(np) == 0
}

var commandSep = regexp.MustCompile(`&&|\|\||[;|\n]`)

// splitCommands splits a command line on ;, &&, || and pipes.
func splitCommands(cmd string) []string {
	var out []string
	for _, part := range commandSep.Split(cmd, -1) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// gitPushArgs returns the arguments after "git ... push" in one command.
func gitPushArgs(seg string) ([]string, bool) {
	fields := strings.Fields(seg)
	for i, f := range fields {
		// Quotes stay on the token in sh -c "git push ..." wrappers.
		base := strings.ToLower(path.Base(strings.ReplaceAll(strings.Trim(f, `"'`), "\\", "/")))
		if base != "git" && base != "git.exe" {
			continue
		}
		// Skip global options such as -C dir or -c key=value.
		for j := i + 1; j < len(fields); j++ {
			switch fields[j] {
			case "-C", "-c", "--git-dir", "--work-tree", "--namespace":
				j++
				continue
			}
			if strings.HasPrefix(fields[j], "-") {
				continue
			}
			if strings.Trim(fields[j], `"'`) == "push" {
				return unquote(fields[j+1:]), true
			}
			return nil, false
		}
		return nil, false
	}
	return nil, false
}

func unquote(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = strings.Trim(a, `"'`)
	}
	return out
}

func shorten(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func nonEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// GitBranchResolver returns a current-branch lookup for the repository at
// dir (git rev-parse --abbrev-ref HEAD), cached briefly so one tool call's
// several checks run git once. Any failure yields "" (unknown), which the
// gate treats as a protected branch.
func GitBranchResolver(dir string) func() string {
	var (
		mu      sync.Mutex
		branch  string
		checked time.Time
	)
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		if !checked.IsZero() && time.Since(checked) < branchCacheTTL {
			return branch
		}
		branch, checked = "", time.Now()
		if strings.TrimSpace(dir) == "" {
			return ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), branchLookupTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD")
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		if b := strings.TrimSpace(string(out)); b != "HEAD" {
			branch = b
		}
		return branch
	}
}

const (
	branchCacheTTL      = 5 * time.Second
	branchLookupTimeout = 3 * time.Second
)
