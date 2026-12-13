//go:build windows

package main

import "os/exec"

// detachHelper is a no-op: the case is POSIX-only (the test skips Windows), but
// TestMain builds every fixture, so this file keeps the package buildable.
func detachHelper(cmd *exec.Cmd) {}
