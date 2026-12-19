package rpcclient

import (
	"bufio"
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRPCClientClosedStdinPeer(t *testing.T) {
	if os.Getenv("PIER_RPC_CLOSED_STDIN_PEER") != "1" {
		t.Skip("subprocess fixture")
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	if _, err := bufio.NewReader(os.Stdin).ReadBytes('\n'); err != nil {
		os.Exit(2)
	}
	_ = os.Stdin.Close()
	_, _ = os.Stdout.WriteString(`{"type":"stdin_closed"}` + "\n")
	<-signals
	os.Exit(0)
}

// Reference: pi v1.5.0 (f9a26365), modes/rpc/rpc-client.ts
// childProcess.stdin's error handler rejects every pending request, not just
// the command whose write detected that the peer stopped reading.
func TestRPCClientClosedStdinExitPeer(t *testing.T) {
	if os.Getenv("PIER_RPC_CLOSED_STDIN_EXIT_PEER") != "1" {
		t.Skip("subprocess fixture")
	}
	if _, err := bufio.NewReader(os.Stdin).ReadBytes('\n'); err != nil {
		os.Exit(2)
	}
	_ = os.Stdin.Close()
	_, _ = os.Stdout.WriteString(`{"type":"stdin_closed"}` + "\n")
	gate := os.Getenv("PIER_RPC_CLOSED_STDIN_EXIT_GATE")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(gate); err == nil {
			os.Exit(7)
		}
	}
	os.Exit(3)
}

func TestClientStdinFailureRejectsEarlierPendingRequests(t *testing.T) {
	client := New(Options{
		CLIPath:        os.Args[0],
		PeerArgs:       []string{"-test.run=^TestRPCClientClosedStdinPeer$"},
		Cwd:            t.TempDir(),
		Env:            map[string]string{"PIER_RPC_CLOSED_STDIN_PEER": "1", "PI_CODING_AGENT_DIR": t.TempDir()},
		RequestTimeout: 10 * time.Second,
	})
	t.Cleanup(client.Stop)
	stdinClosed := make(chan struct{})
	unsubscribe := client.OnEvent(func(event Event) {
		if event.Type() == "stdin_closed" {
			close(stdinClosed)
		}
	})
	defer unsubscribe()
	if err := client.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { _, err := client.State(); first <- err }()
	select {
	case <-stdinClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("peer did not accept the first request and close its stdin")
	}
	_, secondErr := client.Messages()
	if secondErr == nil || !strings.Contains(secondErr.Error(), "Agent process stdin error:") {
		t.Fatalf("second request error = %v, want stdin failure", secondErr)
	}
	select {
	case err := <-first:
		if err == nil || !strings.Contains(err.Error(), "Agent process stdin error:") {
			t.Fatalf("earlier pending request error = %v, want stdin failure", err)
		}
	case <-time.After(time.Second):
		client.Stop()
		<-first
		t.Fatal("stdin failure left an earlier request pending until its unrelated timeout or process exit")
	}
}

// pi v1.10.0 modes/rpc/rpc-client.ts keeps the process-exit error when the
// child exits after a stdin error: the exit handler always writes exitError,
// while the stdin error handler preserves an existing exitError.
func TestClientExitErrorWinsAfterStdinFailure(t *testing.T) {
	gate := t.TempDir() + "/exit"
	client := New(Options{
		CLIPath:  os.Args[0],
		PeerArgs: []string{"-test.run=^TestRPCClientClosedStdinExitPeer$"},
		Cwd:      t.TempDir(),
		Env: map[string]string{
			"PIER_RPC_CLOSED_STDIN_EXIT_PEER": "1",
			"PIER_RPC_CLOSED_STDIN_EXIT_GATE": gate,
			"PI_CODING_AGENT_DIR":             t.TempDir(),
		},
		RequestTimeout: 5 * time.Second,
	})
	t.Cleanup(client.Stop)
	stdinClosed := make(chan struct{})
	unsubscribe := client.OnEvent(func(event Event) {
		if event.Type() == "stdin_closed" {
			close(stdinClosed)
		}
	})
	defer unsubscribe()
	if err := client.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { _, err := client.State(); first <- err }()
	select {
	case <-stdinClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("peer did not close stdin")
	}
	_, secondErr := client.Messages()
	if secondErr == nil || !strings.Contains(secondErr.Error(), "Agent process stdin error:") {
		t.Fatalf("second request error = %v, want stdin failure", secondErr)
	}
	select {
	case err := <-first:
		if err == nil || !strings.Contains(err.Error(), "Agent process stdin error:") {
			t.Fatalf("earlier pending request error = %v, want stdin failure", err)
		}
	case <-time.After(time.Second):
		t.Fatal("earlier pending request stayed pending")
	}
	if err := os.WriteFile(gate, []byte("exit"), 0o600); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	done := client.processDone
	client.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("peer did not exit")
	}
	_, err := client.State()
	if err == nil || !strings.Contains(err.Error(), "Agent process exited (code=7 signal=null)") {
		t.Fatalf("request after process exit = %v, want process exit error", err)
	}
}
