//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// detachHelper puts the helper in a session of its own, so the transport's
// group kill cannot reach it (upstream detached: true).
func detachHelper(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
