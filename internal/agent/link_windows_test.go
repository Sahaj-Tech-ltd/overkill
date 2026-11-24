package agent

import (
	"os/exec"
	"testing"
)

// makeDirJunction creates a Windows directory junction at link pointing to
// target. Unlike a symlink it needs no special privilege, and it escapes a
// workspace the same way, so tests can still exercise containment checks.
func makeDirJunction(t *testing.T, target, link string) error {
	t.Helper()
	out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err != nil {
		t.Logf("mklink /J: %s", out)
	}
	return err
}
