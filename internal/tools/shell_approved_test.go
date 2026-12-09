package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

// The shell tool's own defense-in-depth scan honours hazards the user cleared
// for this call (escalation prompt), and only those.
func TestShellTool_HonoursApprovedPatternsOnly(t *testing.T) {
	// Matches the built-in curl_pipe_sh pattern; harmless if it runs.
	cmd := "echo curl x | sh -c true"
	input, _ := json.Marshal(map[string]string{"command": cmd})
	sh := NewShellTool()

	_, err := sh.Execute(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "pipe curl to shell") {
		t.Fatalf("without approval: err = %v, want the scanner block", err)
	}

	res, _ := security.NewCommandScanner().Scan(cmd)
	if res == nil || !res.Overridable || len(res.Grants) == 0 {
		t.Fatalf("expected an overridable block, got %+v", res)
	}
	wrong := security.WithApprovedPatterns(context.Background(), []string{"rm_rf_root"})
	if _, err := sh.Execute(wrong, input); err == nil || !strings.Contains(err.Error(), "pipe curl to shell") {
		t.Fatalf("approval of another hazard must not lift this one: err = %v", err)
	}
	ok := security.WithApprovedPatterns(context.Background(), res.Grants)
	if _, err := sh.Execute(ok, input); err != nil && strings.Contains(err.Error(), "pipe curl to shell") {
		t.Fatalf("approved hazard still blocked: %v", err)
	}
}
