//go:build !windows

package interactive

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// pi v1.5.2 (b4afdddf) modes/interactive/interactive-mode.ts handleCtrlZ wraps the
// SIGTSTP send in try/catch and clears its keep-alive timer plus its SIGINT
// listener on failure. The port stopped the SIGCONT subscription but left its
// waiter blocked on a channel that can no longer receive, leaking that goroutine
// for the life of the process.
func TestSuspendReleasesItsWaiterWhenTheSignalFails(t *testing.T) {
	previous := suspendProcessGroup
	t.Cleanup(func() { suspendProcessGroup = previous })
	suspendProcessGroup = func() error { return errors.New("cannot suspend") }

	before := runtime.NumGoroutine()
	for range 16 {
		suspendProcess(nil)
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if live := runtime.NumGoroutine(); live > before+2 {
		t.Fatalf("%d goroutines still running after 16 failed suspends (was %d)", live, before)
	}
}

// Reference: pi v1.7.0 (fb0fe823) modes/interactive/interactive-mode.ts:4727-4737.
// handleCtrlZ registers `process.on("SIGINT", ignoreSigint)` before suspending
// and removes it in the SIGCONT handler (and in its catch), so Ctrl+C in the
// terminal does not kill the backgrounded process. The port never ignored
// SIGINT, so a Ctrl+C aimed at the background job terminated pier instead of
// being discarded.
//
// D691: a suspended process ignores SIGINT until it resumes.
func TestSuspendIgnoresSigintUntilResumed(t *testing.T) {
	if os.Getenv("PIER_SUSPEND_SIGINT_PROBE") == "1" {
		probeSuspendSigint()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestSuspendIgnoresSigintUntilResumed")
	cmd.Env = append(os.Environ(), "PIER_SUSPEND_SIGINT_PROBE=1")
	out, err := cmd.CombinedOutput()
	text := string(out)
	if !strings.Contains(text, "SURVIVED_WHILE_SUSPENDED") {
		t.Fatalf("a suspended process died on SIGINT: %v\n%s", err, text)
	}
	// Once resumed, SIGINT must be the default action again, or pier would
	// ignore Ctrl+C for the rest of its life.
	status := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !status.Signaled() || status.Signal() != syscall.SIGINT {
		t.Fatalf("after resume SIGINT was not restored: %v (output=%q)", err, text)
	}
	if strings.Contains(text, "SURVIVED_AFTER_RESUME") {
		t.Fatalf("SIGINT stayed ignored after resume: %q", text)
	}
}

// probeSuspendSigint runs in a child process: it suspends without really
// stopping, checks that SIGINT is discarded, then resumes and expects SIGINT to
// kill it.
func probeSuspendSigint() {
	suspendProcessGroup = func() error { return nil }
	suspendProcess(nil)
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		panic(err)
	}
	time.Sleep(150 * time.Millisecond)
	fmt.Println("SURVIVED_WHILE_SUSPENDED")
	os.Stdout.Sync()
	if err := syscall.Kill(os.Getpid(), syscall.SIGCONT); err != nil {
		panic(err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		panic(err)
	}
	time.Sleep(500 * time.Millisecond)
	fmt.Println("SURVIVED_AFTER_RESUME")
	os.Stdout.Sync()
}
