package childruntime

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

// linkDirOrSkip makes link point at the directory target. Windows needs
// Developer Mode or an elevated process for symlinks, so there it falls back
// to a directory junction, which any user can create and which escapes the
// workspace the same way. It skips only when neither can be made.
func linkDirOrSkip(t *testing.T, target, link string) {
	t.Helper()
	err := os.Symlink(target, link)
	if err == nil {
		return
	}
	if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	out, jerr := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if jerr != nil {
		t.Skipf("cannot create a symlink (%v) or a junction (%v: %s) on this Windows host", err, jerr, out)
	}
}
