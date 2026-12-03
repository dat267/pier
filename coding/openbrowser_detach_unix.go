//go:build unix

package coding

import (
	"os/exec"
	"syscall"
)

// detachBrowserCommand gives the browser launcher a session of its own, as
// upstream spawn's `detached: true` does (libuv setsid()). open-browser.ts sets
// it on every platform, unlike clipboard-command.ts which exempts win32, so the
// browser launcher does not share detachHelperCommand's platform exception.
func detachBrowserCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
