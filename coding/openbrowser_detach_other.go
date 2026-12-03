//go:build !unix && !windows

package coding

import "os/exec"

// detachBrowserCommand is a no-op where the platform has no process group to
// leave.
func detachBrowserCommand(cmd *exec.Cmd) {}
