//go:build unix

package coding

import (
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// Reference: pi v1.7.0 (fb0fe823) utils/open-browser.ts:24 spawns the launcher
// with `detached: true` on every platform, so it leads its own session. This is
// the executable half of D692: the win32 half (CREATE_NEW_PROCESS_GROUP) is
// compiler-verified only, because CI has no Windows runner.
func TestOpenBrowserDetachesIntoItsOwnSession(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	detachBrowserCommand(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	sid, err := unix.Getsid(pid)
	if err != nil {
		t.Fatal(err)
	}
	if sid != pid {
		t.Fatalf("session = %d, want the launcher to lead its own session (%d)", sid, pid)
	}
	// And it must not share pier's process group.
	if pgid, err := unix.Getpgid(pid); err == nil && pgid == unix.Getpgrp() {
		t.Fatalf("launcher pgid = %d, which is pier's group", pgid)
	}
}
