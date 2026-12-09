//go:build !windows

package codeintel

import "os/exec"

func hideWindow(*exec.Cmd) {}
