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
//
// This replaces SysProcAttr, so any other attribute a caller had set is dropped;
// the windows twin sets only its own flag instead. OpenBrowser is the only
// caller and builds a fresh exec.Command, so nothing is lost today (hideWindow
// and the job-object fields would be, if this were ever reused).
func detachBrowserCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
