package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/stretchr/testify/require"
)

func profilePolicy(t *testing.T, yaml string) SafetyPolicy {
	t.Helper()
	u, err := config.ParseSafetyProfile([]byte(yaml))
	require.NoError(t, err)
	return SafetyPolicyFromOverrides(u)
}

func TestSafetyPolicyFromProfiles(t *testing.T) {
	yolo := profilePolicy(t, "profile: yolo\n")
	require.True(t, yolo.IsZero(), "yolo adds nothing on top of the autonomy level: %+v", yolo)

	def := profilePolicy(t, "profile: default\n")
	require.True(t, def.ConfirmWrites)
	require.True(t, def.ConfirmDangerous)
	require.Empty(t, def.DeniedTools)

	remote := profilePolicy(t, "profile: remote\n")
	require.Equal(t, []string{"pty_shell"}, remote.DeniedTools)
	require.Contains(t, remote.RequireApprovalTools, "shell")

	// Explicit fields win over the profile.
	loose := profilePolicy(t, "profile: default\nbasic:\n  confirm_writes: false\n")
	require.False(t, loose.ConfirmWrites)
	require.True(t, loose.ConfirmDangerous)
	autoApprove := profilePolicy(t, "profile: paranoid\nadvanced:\n  permissions:\n    auto_approve_all: true\n")
	require.False(t, autoApprove.ConfirmWrites, "auto_approve_all lifts confirm_writes")
	require.True(t, autoApprove.ConfirmDangerous, "but dangerous commands still ask")

	require.True(t, SafetyPolicyFromOverrides(nil).IsZero())
}

// ConfirmWrites + ConfirmDangerous ask at every level, even auto; reads stay
// silent; without a client the calls that need approval are refused.
func TestSafetyPolicyForcesApprovalAtEveryLevel(t *testing.T) {
	for _, level := range []string{"", "supervised", "yolo", "auto"} {
		t.Run("level="+level, func(t *testing.T) {
			a := &Agent{}
			a.SetAutoMode(level)
			a.SetSafetyPolicy(SafetyPolicy{Profile: "default", ConfirmWrites: true, ConfirmDangerous: true})
			var asked []string
			a.SetApprovalFunc(func(tool, args, risk string) Approval { asked = append(asked, tool); return Approval{Allow: true} })

			require.True(t, a.checkToolApproval("fs", `{"action":"read","path":"a.go"}`))
			require.Empty(t, asked, "reads never ask under confirm_writes")
			require.True(t, a.checkToolApproval("fs", `{"action":"write","path":"a.go","content":"x"}`))
			require.True(t, a.checkToolApproval("shell", `{"command":"go test ./..."}`))
			require.True(t, a.checkToolApproval("shell", `{"command":"rm -rf build"}`))
			require.Equal(t, []string{"fs", "shell", "shell"}, asked)

			// Headless: nobody can be asked, so the writes are refused.
			a.SetApprovalFunc(nil)
			require.True(t, a.checkToolApproval("fs", `{"action":"read","path":"a.go"}`))
			require.False(t, a.checkToolApproval("fs", `{"action":"write","path":"a.go","content":"x"}`))
			require.False(t, a.checkToolApproval("shell", `{"command":"ls"}`))
		})
	}
}

func TestSafetyPolicyDangerousOnlyAndAllowForChat(t *testing.T) {
	a := &Agent{}
	a.SetAutoMode("auto")
	a.SetSafetyPolicy(SafetyPolicy{ConfirmDangerous: true})
	var asked int
	a.SetApprovalFunc(func(tool, args, risk string) Approval { asked++; return Approval{Allow: true, Persist: true} })
	require.True(t, a.checkToolApproval("shell", `{"command":"go build ./..."}`))
	require.True(t, a.checkToolApproval("fs", `{"action":"write","path":"a.go","content":"x"}`))
	require.Equal(t, 0, asked, "auto still runs ordinary commands and edits silently")
	require.True(t, a.checkToolApproval("shell", `{"command":"git push origin main"}`))
	require.True(t, a.checkToolApproval("shell", `{"command":"git push origin main"}`))
	require.Equal(t, 2, asked, "allow-for-this-chat never covers a dangerous command")

	// Without a policy the auto level keeps its old behaviour.
	a.SetSafetyPolicy(SafetyPolicy{})
	require.True(t, a.checkToolApproval("shell", `{"command":"rm -rf build"}`))
	require.Equal(t, 2, asked)
}

func TestSafetyPolicyRequireApprovalToolsIncludesLowRisk(t *testing.T) {
	a := &Agent{}
	a.SetAutoMode("yolo")
	a.SetSafetyPolicy(SafetyPolicy{RequireApprovalTools: []string{"web"}})
	var asked int
	a.SetApprovalFunc(func(tool, args, risk string) Approval { asked++; return Approval{Allow: false} })
	require.False(t, a.checkToolApproval("web", `{"url":"https://example.com"}`))
	require.Equal(t, 1, asked)
	require.True(t, a.PolicyRequiresApproval("web", `{}`, "low"))
	require.False(t, a.PolicyRequiresApproval("fs", `{"action":"read"}`, "low"))
}

type stubTool struct{ name string }

func (s stubTool) Name() string { return s.name }
func (s stubTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"ok":true}`), nil
}

func TestSafetyPolicyDeniedToolsAreHiddenAndRefused(t *testing.T) {
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(stubTool{name: "pty_shell"}))
	require.NoError(t, reg.Register(stubTool{name: "web"}))
	a := &Agent{toolRegistry: reg}
	a.SetSafetyPolicy(SafetyPolicy{Profile: "remote", DeniedTools: []string{"pty_shell"}, AllowedWebDomains: []string{"Example.com"}})

	var names []string
	for _, d := range a.buildToolDefs() {
		names = append(names, d.Name)
	}
	require.Equal(t, []string{"web"}, names, "denied tools are not offered to the model")

	// Never prompts for a denied tool; the scan refuses it with the reason.
	a.SetApprovalFunc(func(string, string, string) Approval { t.Fatal("denied tool must not prompt"); return Approval{} })
	require.True(t, a.checkToolApproval("pty_shell", `{"command":"ls"}`))
	blocked, reason := a.preToolScan("pty_shell", `{"command":"ls"}`)
	require.True(t, blocked)
	require.Contains(t, reason, "denied by the remote safety profile")
	_, err := a.executeTool(context.Background(), "pty_shell", json.RawMessage(`{"command":"ls"}`))
	require.True(t, errors.Is(err, security.ErrWriteDenied), "err = %v", err)

	// Web domain allowlist: listed host and subdomains pass.
	blocked, _ = a.preToolScan("web", `{"url":"https://docs.example.com/x"}`)
	require.False(t, blocked)
	blocked, reason = a.preToolScan("web", `{"url":"https://evil.test/"}`)
	require.True(t, blocked)
	require.Contains(t, reason, "allowed web domains")
	blocked, _ = a.preToolScan("web", `{"url":"https://notexample.com/"}`)
	require.True(t, blocked, "suffix match must be on a dot boundary")
	out, err := a.executeTool(context.Background(), "web", json.RawMessage(`{"url":"https://example.com"}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"ok":true}`, string(out))

	// Clearing the policy restores the tool.
	a.SetSafetyPolicy(SafetyPolicy{})
	require.Len(t, a.buildToolDefs(), 2)
	blocked, _ = a.preToolScan("pty_shell", `{"command":"ls"}`)
	require.False(t, blocked)
}

func TestSafetyPolicyReviewShellSyntaxAsksForValidatorAskVerdicts(t *testing.T) {
	sub := `{"command":"echo $(whoami)"}`
	plain := `{"command":"ls -la"}`
	a := &Agent{}
	a.SetSafetyPolicy(SafetyPolicy{ConfirmDangerous: true, ReviewShellSyntax: true})
	if !a.PolicyRequiresApproval("shell", sub, "high") {
		t.Fatal("command substitution should need approval with ReviewShellSyntax")
	}
	if a.PolicyRequiresApproval("shell", plain, "high") {
		t.Fatal("plain ls should not need approval")
	}
	a.SetSafetyPolicy(SafetyPolicy{ConfirmDangerous: true})
	if a.PolicyRequiresApproval("shell", sub, "high") {
		t.Fatal("without ReviewShellSyntax (bash_validators off) the validator verdict must not prompt")
	}
	a.SetSafetyPolicy(SafetyPolicy{ReviewShellSyntax: true, DeniedTools: []string{"x"}})
	if a.PolicyRequiresApproval("shell", sub, "high") {
		t.Fatal("profiles that do not confirm dangerous commands (yolo) must not prompt")
	}
}
