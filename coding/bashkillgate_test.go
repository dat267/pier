package coding

import (
	"runtime"
	"sync"
	"testing"
	"time"
)

// A kill that starts before the wait finishes runs; once the wait has
// finished, a late timer or abort must not signal the reaped group (whose pid
// can be reused) or rewrite the result as a timeout.
func TestKillGateRunsOnlyBeforeFinish(t *testing.T) {
	var gate killGate
	killed := 0
	gate.runKill(func() { killed++ })
	gate.finish()
	gate.runKill(func() { killed++ })
	if killed != 1 {
		t.Fatalf("kills = %d, want 1", killed)
	}
}

// Interleaving: a kill holds the gate while it runs, a concurrent finish waits
// for it, and a later kill is skipped. This is the timeout-vs-exit window.
func TestKillGateSerializesWithFinish(t *testing.T) {
	var gate killGate
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	killed := 0
	var killWG sync.WaitGroup
	killWG.Go(func() {
		gate.runKill(func() {
			killed++
			close(entered)
			<-release
		})
	})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the kill never entered the gate")
	}
	finished := make(chan struct{})
	go func() {
		gate.finish()
		close(finished)
	}()
	// Let the finish goroutine run; with the gate it cannot complete while the
	// kill is in flight, so only a broken gate closes finished here.
	for range 1000 {
		runtime.Gosched()
	}
	select {
	case <-finished:
		t.Fatal("finish returned while a kill was still in flight")
	default:
	}
	unblock()
	killWG.Wait()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("finish did not return after the kill released the gate")
	}
	gate.runKill(func() { killed++ })
	if killed != 1 {
		t.Fatalf("kills = %d, want 1", killed)
	}
}
