//go:build windows

package codeintel

import (
	"os/exec"
	"syscall"
)

// hideWindow keeps git child processes from flashing a console window.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
