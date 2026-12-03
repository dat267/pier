//go:build windows

package coding

import (
	"os/exec"
	"testing"
)

// Reference: pi v1.7.0 (fb0fe823) utils/open-browser.ts:24 spawns the launcher
// with `detached: true` on every platform, while clipboard-command.ts:19 exempts
// win32. Node's detached sets UV_PROCESS_DETACHED, which libuv turns into
// CREATE_NEW_PROCESS_GROUP on Windows, so the launcher gets its own console
// control group instead of pier's.
//
// D692: the browser launcher detaches on Windows too, unlike the clipboard
// helper; this test pins the win32 half, the unix twin the executable half.
func TestOpenBrowserDetachesOnWindows(t *testing.T) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", "https://example.com")
	detachBrowserCommand(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr is nil; the launcher would share pier's console group")
	}
	if cmd.SysProcAttr.CreationFlags&createNewProcessGroup == 0 {
		t.Fatalf("CreationFlags = %#x; want CREATE_NEW_PROCESS_GROUP (%#x) set",
			cmd.SysProcAttr.CreationFlags, createNewProcessGroup)
	}
}

// The clipboard helper keeps its own win32 exemption, so the two rules must not
// be merged back into one helper.
func TestClipboardHelperStaysUndetachedOnWindows(t *testing.T) {
	cmd := exec.Command("clip")
	detachHelperCommand(cmd)
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.CreationFlags&createNewProcessGroup != 0 {
		t.Fatalf("clipboard helper gained CREATE_NEW_PROCESS_GROUP; clipboard-command.ts:19 exempts win32")
	}
}
