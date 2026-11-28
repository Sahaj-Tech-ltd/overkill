//go:build !windows

package docsctx

import "os/exec"

func hideWindow(*exec.Cmd) {}
