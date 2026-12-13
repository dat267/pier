//go:build windows

package mcp

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// processGroupsSupported mirrors upstream's USE_PROCESS_GROUPS: Windows has no
// process groups, so termination goes through taskkill instead.
const processGroupsSupported = false

// configureProcessGroup leaves the child in this process group; Windows
// termination goes through taskkill /T /F. HideWindow matches the upstream
// spawn's windowsHide: true, so no console window flashes for stdio servers.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

// killProcessGroup force-kills the process tree (Windows has no process
// groups to signal).
func killProcessGroup(pid int, _ syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	return exec.Command("taskkill", "/pid", strconv.Itoa(pid), "/T", "/F").Run()
}

// killProcess kills one process.
func killProcess(pid int, _ syscall.Signal) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Kill()
}

// raiseSelf kills this process (Windows has no signal re-raise).
func raiseSelf(_ syscall.Signal) error {
	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		return err
	}
	return process.Kill()
}

// killServersAtExit runs one synchronous taskkill /F /T for the live servers
// when the host exits without closing them. It must finish before the host's
// own exit kills the direct children, after which taskkill /T finds nothing,
// so it is bounded rather than allowed to hold the exit (upstream killLiveServers,
// Windows half: spawnSync with a 2s timeout).
func killServersAtExit(pids []int) {
	if len(pids) == 0 {
		return
	}
	args := []string{"/F", "/T"}
	for _, pid := range pids {
		args = append(args, "/PID", strconv.Itoa(pid))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "taskkill", args...)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = command.Run()
}
