//go:build windows

package coding

import (
	"os/exec"
	"syscall"
)

// createNewProcessGroup is CREATE_NEW_PROCESS_GROUP. Node's `detached: true`
// passes UV_PROCESS_DETACHED, which libuv turns into CREATE_NEW_PROCESS_GROUP on
// Windows, so the launcher does not share pier's console control group (a Ctrl+C
// in pier's console would otherwise reach it). syscall exposes no CREATE_*
// constants on Windows, so the flag is written out.
const createNewProcessGroup = 0x00000200

// detachBrowserCommand gives the browser launcher its own process group.
// open-browser.ts passes `detached: true` on every platform, so the browser
// launcher must not inherit detachHelperCommand's win32 exemption, which belongs
// to clipboard-command.ts.
func detachBrowserCommand(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNewProcessGroup
}
