package tui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestPostRunsSerializedWithRenders hammers the renderer from a goroutine
// while posting mutations; the posted callbacks must never run concurrently
// with a paint or another posted callback.
func TestPostRunsSerializedWithRenders(t *testing.T) {
	terminal := &fakePostTerminal{width: 40, height: 10}
	screen := NewMainScreen(terminal, false, "")
	var inPaint, inCallback int32
	var overlap atomic.Int32
	inside := func() bool {
		if atomic.AddInt32(&inPaint, 1) != 1 {
			overlap.Store(1)
		}
		time.Sleep(time.Millisecond)
		atomic.AddInt32(&inPaint, -1)
		return overlap.Load() == 1
	}
	// The paint marker runs inside every render.
	screen.DoRender = func() {
		if inside() {
			t.Error("overlapping render/callback detected")
		}
	}
	screen.Start()
	defer screen.Stop(TuiStopOptions{})

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 50 {
				screen.Post(func() {
					if atomic.AddInt32(&inCallback, 1) != 1 || atomic.LoadInt32(&inPaint) != 0 {
						overlap.Store(1)
					}
					time.Sleep(time.Millisecond)
					atomic.AddInt32(&inCallback, -1)
				})
				time.Sleep(time.Millisecond)
			}
		})
	}
	wg.Wait()
	pendingPosts := func() int {
		// Post appends and drainPosted swaps under postMu; the pump goroutine
		// drains while this test goroutine polls, so the read takes the lock.
		screen.postMu.Lock()
		defer screen.postMu.Unlock()
		return len(screen.posted)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		screen.RenderNow(true)
		if pendingPosts() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	pending := pendingPosts()
	if pending != 0 {
		t.Fatalf("%d posted callbacks never ran", pending)
	}
	if overlap.Load() == 1 {
		t.Fatal("callbacks ran concurrently with renders or each other")
	}
}

// TestPostCallbackMayRequestRender asserts a posted callback can call
// RequestRender without deadlocking.
func TestPostCallbackMayRequestRender(t *testing.T) {
	terminal := &fakePostTerminal{width: 40, height: 10}
	screen := NewMainScreen(terminal, false, "")
	done := make(chan struct{})
	drain := make(chan struct{})
	go func() {
		defer close(drain)
		// Pump until the posted callback has run. Exiting on the first paint
		// (the earlier RenderCount()!=0 condition) is a race: if the Post lands
		// after that paint, its render request has no consumer and the callback
		// never drains.
		for {
			select {
			case <-done:
				return
			case <-screen.RenderTicks():
				screen.RenderNow(false)
			}
		}
	}()
	screen.Start()
	defer func() {
		// The owner loop stops painting before Stop reads render state. Bound
		// the wait so a deadlocked loop still reports the timeout failure
		// instead of blocking the deferred cleanup forever.
		select {
		case <-drain:
			screen.Stop(TuiStopOptions{})
		case <-time.After(5 * time.Second):
			t.Error("owner loop did not drain after callback timeout")
		}
	}()
	screen.Post(func() {
		screen.RequestRender(false)
		close(done)
	})
	select {
	case <-done:
	// Generous on purpose: this bound exists to turn a deadlock into a failure,
	// not to measure speed. Under a race-instrumented run with the packages in
	// parallel, a healthy drain has taken longer than the original 5s.
	case <-time.After(60 * time.Second):
		t.Fatal("posted callback deadlocked")
	}
}

type fakePostTerminal struct {
	width, height int
}

func (f *fakePostTerminal) Start(onInput func(string), onResize func()) {}
func (f *fakePostTerminal) Stop()                                       {}
func (f *fakePostTerminal) RestoreOnExit(before, after string)          {}
func (f *fakePostTerminal) DrainInput(maxMs int, idleMs int) error      { return nil }
func (f *fakePostTerminal) Write(data string)                           {}
func (f *fakePostTerminal) Columns() int                                { return f.width }
func (f *fakePostTerminal) Rows() int                                   { return f.height }
func (f *fakePostTerminal) KittyProtocolActive() bool                   { return false }
func (f *fakePostTerminal) MoveBy(lines int)                            {}
func (f *fakePostTerminal) HideCursor()                                 {}
func (f *fakePostTerminal) ShowCursor()                                 {}
func (f *fakePostTerminal) ClearLine()                                  {}
func (f *fakePostTerminal) ClearFromCursor()                            {}
func (f *fakePostTerminal) ClearScreen()                                {}
func (f *fakePostTerminal) SetTitle(title string)                       {}
func (f *fakePostTerminal) SetProgress(active bool)                     {}
func (f *fakePostTerminal) SetProgramStatus(status ProgramStatus)       {}
