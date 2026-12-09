package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSafetyProfileWithoutProfileKeepsBuiltInBehaviour(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"missing": "",
		"empty":   "\n",
		"noprof":  "schema_version: 1\nbasic:\n  confirm_writes: true\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name+".yaml")
			if name != "missing" {
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			u, err := LoadSafetyProfile(path)
			if err != nil {
				t.Fatalf("LoadSafetyProfile: %v", err)
			}
			if u != nil {
				t.Fatalf("got %+v, want nil (no profile)", u)
			}
		})
	}
}

func TestLoadSafetyProfileAppliesProfileThenExplicitFields(t *testing.T) {
	u, err := ParseSafetyProfile([]byte("schema_version: 1\nprofile: Paranoid\n"))
	if err != nil {
		t.Fatal(err)
	}
	if u.Profile != "paranoid" {
		t.Fatalf("Profile = %q", u.Profile)
	}
	if u.Basic.CostCapMonthly != 50 || u.Basic.ConfirmWrites == nil || !*u.Basic.ConfirmWrites {
		t.Fatalf("paranoid defaults missing: %+v", u.Basic)
	}
	if u.Advanced.Scanners.Command.Enabled == nil || !*u.Advanced.Scanners.Command.Enabled {
		t.Fatal("paranoid enables the command scanner")
	}

	u, err = ParseSafetyProfile([]byte(`schema_version: 1
profile: paranoid
basic:
  cost_cap_monthly: 0
  confirm_writes: false
advanced:
  scanners:
    command:
      enabled: false
  permissions:
    denied_tools: [browser_eval]
`))
	if err != nil {
		t.Fatal(err)
	}
	if u.Basic.CostCapMonthly != 0 {
		t.Errorf("explicit cost_cap_monthly: 0 must win, got %v", u.Basic.CostCapMonthly)
	}
	if *u.Basic.ConfirmWrites {
		t.Error("explicit confirm_writes: false must win")
	}
	if *u.Advanced.Scanners.Command.Enabled {
		t.Error("explicit scanner off must win")
	}
	// Fields the file does not mention keep the profile value.
	if u.Advanced.Permissions.AutoApproveAll == nil || *u.Advanced.Permissions.AutoApproveAll {
		t.Error("auto_approve_all should stay false from the profile")
	}
	if got := u.Advanced.Permissions.DeniedTools; len(got) != 1 || got[0] != "browser_eval" {
		t.Errorf("DeniedTools = %v", got)
	}

	u, err = ParseSafetyProfile([]byte("profile: remote\nadvanced:\n  permissions:\n    denied_tools: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Advanced.Permissions.DeniedTools) != 0 {
		t.Errorf("explicit empty list must clear the remote profile's denied tools, got %v", u.Advanced.Permissions.DeniedTools)
	}
	if len(u.Advanced.Permissions.RequireApprovalTools) == 0 {
		t.Error("remote's approval list should stay")
	}
}

func TestLoadSafetyProfileRejectsBadFiles(t *testing.T) {
	if _, err := ParseSafetyProfile([]byte("profile: reckless\n")); err == nil {
		t.Error("unknown profile must be an error")
	}
	if _, err := ParseSafetyProfile([]byte("profile: [unterminated\n")); err == nil {
		t.Error("malformed YAML must be an error")
	}
}
