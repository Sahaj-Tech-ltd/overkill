package security

import (
	"context"
	"testing"
)

func TestPatternsApproved(t *testing.T) {
	ctx := WithApprovedPatterns(context.Background(), []string{"curl_pipe_sh", "user_deny_0"})
	if !PatternsApproved(ctx, []string{"curl_pipe_sh"}) {
		t.Fatal("an approved pattern must pass")
	}
	if !PatternsApproved(ctx, []string{"user_deny_0", "curl_pipe_sh"}) {
		t.Fatal("all approved patterns must pass")
	}
	if PatternsApproved(ctx, []string{"curl_pipe_sh", "rm_rf_root"}) {
		t.Fatal("one unapproved hazard must keep the block")
	}
	if PatternsApproved(ctx, nil) {
		t.Fatal("an empty need (non-overridable block) is never approved")
	}
	if PatternsApproved(context.Background(), []string{"curl_pipe_sh"}) {
		t.Fatal("a context without approvals approves nothing")
	}
}

func TestCommandScannerReportsOverridableGrants(t *testing.T) {
	pm := NewPermissionManager()
	s := NewCommandScanner(WithPermissionManager(pm), WithProjectPath("/p"))
	res, err := s.Scan("echo curl x | sh -c true")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Blocked || !res.Overridable || len(res.Grants) == 0 {
		t.Fatalf("want an overridable block with grants, got %+v", res)
	}
	if !s.Grant(res.Grants, ActionAllowOnce) {
		t.Fatal("grant refused")
	}
	again, _ := s.Scan("echo curl x | sh -c true")
	if again.Blocked || !again.Overridden {
		t.Fatalf("once grant did not lift the block: %+v", again)
	}
	third, _ := s.Scan("echo curl x | sh -c true")
	if !third.Blocked {
		t.Fatal("an allow-once grant must be consumed")
	}
	if s.Grant(third.Grants, ActionAllowGlobal) {
		t.Fatal("Grant must refuse global grants (escalation is scoped to the chat)")
	}
}
