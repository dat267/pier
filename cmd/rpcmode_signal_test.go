package cmd

import (
	"context"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dat267/pier/coding"
)

// pi v1.5.2 (b4afdddf), modes/rpc/rpc-mode.ts registerSignalHandlers: the first
// signal starts the shutdown, and a repeated one takes the `signalCount > 1`
// branch and exits at once, because a shutdown can wait on work such as an MCP
// token refresh. SIGHUP asks for 129 and SIGTERM for 143.
func TestRPCSignalWatcherForcesARepeatedSignal(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for signal handoff goroutines")
	}
	signals := make(chan os.Signal, 2)
	stop := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	var cancelled atomic.Int32
	forced := make(chan int, 2)
	done, exitCode := watchRPCSignals(signals, func() {
		cancelled.Add(1)
		cancel()
	}, func(code int) { forced <- code }, stop)

	signals <- syscall.SIGTERM
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the first signal did not start the shutdown")
	}
	// A repeated signal during the shutdown forces the exit with the same code.
	signals <- syscall.SIGTERM
	select {
	case code := <-forced:
		if code != 143 {
			t.Fatalf("forced exit code = %d, want 143", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the repeated signal did not force the exit")
	}
	close(stop)
	<-done
	if code := exitCode(); code != 143 {
		t.Fatalf("exit code = %d, want 143", code)
	}
	if got := cancelled.Load(); got != 1 {
		t.Fatalf("cancel called %d times, want once", got)
	}
}

func TestRPCSignalWatcherMapsHangupTo129(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for signal handoff goroutines")
	}
	signals := make(chan os.Signal, 2)
	stop := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done, exitCode := watchRPCSignals(signals, cancel, func(int) {}, stop)
	signals <- syscall.SIGHUP
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the hangup did not start the shutdown")
	}
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not finish the watcher")
	}
	if code := exitCode(); code != 129 {
		t.Fatalf("exit code = %d, want 129", code)
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/rpc/rpc-mode.ts:376-395
// registerSignalHandlers runs killTrackedDetachedChildren() for every signal,
// before the shutdown branch, so a `!` command's background descendant cannot
// outlive an RPC session that was asked to stop. The port tracked the shells but
// only the interactive shutdown swept them, so a SIGTERM to `pier --mode rpc`
// left the descendant running.
func TestRPCSignalWatcherSweepsTrackedShells(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a real shell")
	}
	operations := coding.CreateLocalShellOperations(coding.LocalShellOptions{ShellName: "bash"})
	shellCtx, cancelShell := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		_, _ = coding.ExecuteBashWithOperations(shellCtx, "sleep 30", t.TempDir(), operations, &coding.BashExecutorOptions{})
		close(finished)
	}()
	defer func() {
		cancelShell()
		coding.KillTrackedShellChildren()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("the shell did not finish after the sweep")
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for coding.TrackedShellChildCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if coding.TrackedShellChildCount() == 0 {
		t.Fatal("no shell was tracked")
	}

	signals := make(chan os.Signal, 1)
	stop := make(chan struct{})
	_, cancel := context.WithCancel(context.Background())
	watcherDone, _ := watchRPCSignals(signals, cancel, func(int) {}, stop)
	signals <- syscall.SIGTERM
	deadline = time.Now().Add(5 * time.Second)
	for coding.TrackedShellChildCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := coding.TrackedShellChildCount(); got != 0 {
		t.Fatalf("tracked shells after the signal = %d, want 0: the shutdown did not sweep them", got)
	}
	close(stop)
	<-watcherDone
}
