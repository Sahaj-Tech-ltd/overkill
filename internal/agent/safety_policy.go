package agent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/bash"
)

// SafetyPolicy is the user.yaml safety profile (internal/config profiles) as
// the agent enforces it. It only adds requirements on top of the autonomy
// level (supervised/safe/yolo/auto): it never skips an approval the level
// asks for. Loosening is the autonomy level's job.
type SafetyPolicy struct {
	// Profile is the profile name, for reporting.
	Profile string
	// DeniedTools are hidden from the model and refused if called anyway.
	DeniedTools []string
	// RequireApprovalTools ask the user at every autonomy level.
	RequireApprovalTools []string
	// ConfirmWrites makes medium- and high-risk calls (file writes, shell,
	// git, browser actions) ask at every autonomy level, including auto.
	ConfirmWrites bool
	// ConfirmDangerous makes dangerous shell commands (IsDangerousTool: git
	// push, rm -rf, curl | sh, ...) ask at every autonomy level. "Allow for
	// this chat" never covers them.
	ConfirmDangerous bool
	// AllowedWebDomains, when non-empty, limits URL-fetching tools to these
	// hosts and their subdomains. Empty means no restriction.
	AllowedWebDomains []string
	// ReviewShellSyntax adds the bash validator chain's "ask" verdicts
	// (command substitution, brace expansion, obfuscated flags, newlines...)
	// to the dangerous commands ConfirmDangerous asks about. Callers set it
	// from security.bash_validators. It has no effect without
	// ConfirmDangerous.
	ReviewShellSyntax bool
}

// IsZero reports whether the policy adds nothing to built-in behaviour.
func (p SafetyPolicy) IsZero() bool {
	return len(p.DeniedTools) == 0 && len(p.RequireApprovalTools) == 0 && !p.ConfirmWrites && !p.ConfirmDangerous && len(p.AllowedWebDomains) == 0
}

// SafetyPolicyFromOverrides maps the user.yaml fields that have agent-side
// machinery onto a SafetyPolicy:
//
//   - advanced.permissions.denied_tools          -> DeniedTools
//   - advanced.permissions.require_approval_tools -> RequireApprovalTools
//   - basic.confirm_writes unless advanced.permissions.auto_approve_all
//     -> ConfirmWrites
//   - advanced.scanners.command.enabled, or skip_destructive_confirm: false
//     -> ConfirmDangerous
//   - advanced.permissions.allowed_web_domains   -> AllowedWebDomains
//
// basic.cost_cap_monthly is enforced by the caller's spend ledger, not here.
func SafetyPolicyFromOverrides(u *config.UserOverrides) SafetyPolicy {
	if u == nil {
		return SafetyPolicy{}
	}
	isTrue := func(b *bool) bool { return b != nil && *b }
	perms := u.Advanced.Permissions
	return SafetyPolicy{
		Profile:              u.Profile,
		DeniedTools:          append([]string(nil), perms.DeniedTools...),
		RequireApprovalTools: append([]string(nil), perms.RequireApprovalTools...),
		ConfirmWrites:        isTrue(u.Basic.ConfirmWrites) && !isTrue(perms.AutoApproveAll),
		ConfirmDangerous:     isTrue(u.Advanced.Scanners.Command.Enabled) || (perms.SkipDestructiveConfirm != nil && !*perms.SkipDestructiveConfirm),
		AllowedWebDomains:    append([]string(nil), perms.AllowedWebDomains...),
	}
}

// safetyRules is the normalised, immutable form held by the agent.
type safetyRules struct {
	policy          SafetyPolicy
	denied          map[string]bool
	requireApproval map[string]bool
	webDomains      []string
}

func newSafetyRules(p SafetyPolicy) *safetyRules {
	r := &safetyRules{policy: p, denied: map[string]bool{}, requireApproval: map[string]bool{}}
	for _, name := range p.DeniedTools {
		if name = strings.TrimSpace(name); name != "" {
			r.denied[name] = true
		}
	}
	for _, name := range p.RequireApprovalTools {
		if name = strings.TrimSpace(name); name != "" {
			r.requireApproval[name] = true
		}
	}
	for _, d := range p.AllowedWebDomains {
		d = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), ".")
		if d != "" {
			r.webDomains = append(r.webDomains, d)
		}
	}
	sort.Strings(r.webDomains)
	return r
}

// SetSafetyPolicy installs the session's safety profile. A zero policy
// restores built-in behaviour.
func (a *Agent) SetSafetyPolicy(p SafetyPolicy) {
	if p.IsZero() {
		a.safety.Store(nil)
		return
	}
	a.safety.Store(newSafetyRules(p))
}

// SafetyPolicy returns the installed policy (zero when none).
func (a *Agent) SafetyPolicy() SafetyPolicy {
	if r := a.safety.Load(); r != nil {
		return r.policy
	}
	return SafetyPolicy{}
}

// PolicyRequiresApproval reports whether the safety profile requires the user
// to approve this call regardless of the autonomy level. Approval funcs that
// auto-allow at the default level must still ask when this is true.
func (a *Agent) PolicyRequiresApproval(toolName, args, risk string) bool {
	// The deploy-hours wall asks at every autonomy level during its windows.
	if a.deployHoursConfirm(toolName, args) {
		return true
	}
	r := a.safety.Load()
	if r == nil {
		return false
	}
	if r.requireApproval[toolName] {
		return true
	}
	if r.policy.ConfirmWrites && (risk == "medium" || risk == "high") {
		return true
	}
	if !r.policy.ConfirmDangerous {
		return false
	}
	return isDangerousCall(toolName, args) || (r.policy.ReviewShellSyntax && shellSyntaxNeedsReview(toolName, args))
}

// shellSyntaxNeedsReview reports whether the bash validator chain asks for
// review of a shell call's command.
func shellSyntaxNeedsReview(toolName, args string) bool {
	switch toolName {
	case "shell", "bash", "pty_shell":
	default:
		return false
	}
	var in struct {
		Command string `json:"command"`
		Cmd     string `json:"cmd"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return false
	}
	cmd := in.Command
	if cmd == "" {
		cmd = in.Cmd
	}
	if strings.TrimSpace(cmd) == "" {
		return false
	}
	return bash.Validate(cmd).NeedsReview()
}

// policyBlocks reports whether the safety profile refuses this call outright.
func (a *Agent) policyBlocks(toolName, args string) (bool, string) {
	if v := a.deployHoursVerdict(toolName, args); v.Active && v.Block {
		return true, v.Reason()
	}
	r := a.safety.Load()
	if r == nil {
		return false, ""
	}
	if r.denied[toolName] {
		return true, fmt.Sprintf("tool %q is denied by the %s safety profile", toolName, profileLabel(r.policy.Profile))
	}
	if len(r.webDomains) > 0 && fetchesURL(toolName) {
		host, present := urlHost(args)
		if present && !r.allowsHost(host) {
			if host == "" {
				host = "(no host)"
			}
			return true, fmt.Sprintf("%s to %s is outside the %s safety profile's allowed web domains (%s)", toolName, host, profileLabel(r.policy.Profile), strings.Join(r.webDomains, ", "))
		}
	}
	return false, ""
}

// toolHidden reports whether a tool is left out of the model's tool list.
func (a *Agent) toolHidden(name string) bool {
	r := a.safety.Load()
	return r != nil && r.denied[name]
}

func (r *safetyRules) allowsHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return false
	}
	for _, d := range r.webDomains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func profileLabel(name string) string {
	if name == "" {
		return "configured"
	}
	return name
}

// fetchesURL lists the tools whose "url" argument opens a network location.
func fetchesURL(toolName string) bool {
	switch toolName {
	case "web", "web_fetch", "http_get", "browser_open", "browser_navigate":
		return true
	}
	return false
}

// urlHost returns the host of the call's "url" argument and whether a URL was
// given at all. Unparseable arguments count as a URL with no host (refused).
func urlHost(args string) (string, bool) {
	var in struct {
		URL string `json:"url"`
	}
	if strings.TrimSpace(args) == "" {
		return "", false
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return "", true
	}
	raw := strings.TrimSpace(in.URL)
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", true
	}
	return u.Hostname(), true
}
