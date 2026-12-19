package interactive

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// pi v1.4.0 packages/coding-agent/src/modes/interactive/components/countdown-timer.ts
// runs interval callbacks on the TUI event loop; ticks must reach the UI owner,
// and queued callbacks must be ignored after disposal.
type countdownPostTestHost struct {
	posts chan func()
}

func (h *countdownPostTestHost) Post(fn func()) { h.posts <- fn }

func TestCountdownTimerPostsTicksToUIOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &countdownPostTestHost{posts: make(chan func(), 1)}
		ticks := make(chan int, 2)
		timer := NewCountdownTimer(3000, host, func(seconds int) { ticks <- seconds }, nil)
		defer timer.Dispose()

		if got := <-ticks; got != 3 {
			t.Fatalf("initial tick = %d, want 3", got)
		}

		select {
		case got := <-ticks:
			t.Fatalf("periodic tick %d ran on the timer goroutine instead of being posted", got)
		case fn := <-host.posts:
			fn()
			if got := <-ticks; got != 2 {
				t.Fatalf("posted tick = %d, want 2", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("countdown did not deliver its first periodic tick")
		}
	})
}

func TestCountdownTimerMaxIntTimeoutDoesNotOverflow(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	var initialSeconds int
	timer := NewCountdownTimer(maxInt, nil, func(seconds int) { initialSeconds = seconds }, nil)
	defer timer.Dispose()

	want := maxInt/1000 + 1
	if initialSeconds != want {
		t.Fatalf("initial seconds for timeout %d = %d, want %d", maxInt, initialSeconds, want)
	}
}

func TestRetryStatusMaxIntDelayDoesNotOverflow(t *testing.T) {
	InitTheme("dark", false)
	maxInt := int(^uint(0) >> 1)
	status := NewRetryStatusIndicator(nil, 1, 3, maxInt)
	defer status.Dispose()

	want := "in " + strconv.Itoa(maxInt/1000+1) + "s..."
	if got := status.Text.Text(); !strings.Contains(got, want) {
		t.Fatalf("retry status = %q, want substring %q", got, want)
	}
}

func TestCountdownTimerDisposeSuppressesQueuedTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &countdownPostTestHost{posts: make(chan func(), 1)}
		ticks := make(chan int, 2)
		timer := NewCountdownTimer(3000, host, func(seconds int) { ticks <- seconds }, nil)
		defer timer.Dispose()

		if got := <-ticks; got != 3 {
			t.Fatalf("initial tick = %d, want 3", got)
		}

		select {
		case got := <-ticks:
			t.Fatalf("periodic tick %d ran before its owner post", got)
		case fn := <-host.posts:
			timer.Dispose()
			fn()
		case <-time.After(2 * time.Second):
			t.Fatal("countdown did not post its first periodic tick")
		}

		select {
		case got := <-ticks:
			t.Fatalf("queued tick %d ran after disposal", got)
		default:
		}
	})
}

// D675: every countdown tick repaints the owner loop.
// Reference: pi v1.7.0 (fb0fe823) components/countdown-timer.ts runs
// `this.remainingSeconds--; this.onTick(...); this.tui?.requestRender();`
// inside its interval, so the new second is painted even when onTick only
// stores text. The port posts the tick through its host and never asks for a
// render: both real callers' onTick mutate text alone
// (`Loader.SetMessage` invalidates, `Text.SetText` invalidates), so the visible
// digit stopped changing and a dialog's "closing in Ns" froze while the count
// still ran down.
func TestCountdownTimerRequestsARenderOnEveryTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &countdownRenderHost{posts: make(chan func(), 4)}
		ticks := make(chan int, 4)
		timer := NewCountdownTimer(3000, host, func(seconds int) { ticks <- seconds }, nil)
		defer timer.Dispose()

		if got := <-ticks; got != 3 {
			t.Fatalf("initial tick = %d, want 3", got)
		}
		for want := 2; want >= 1; want-- {
			select {
			case fn := <-host.posts:
				fn()
				if got := <-ticks; got != want {
					t.Fatalf("posted tick = %d, want %d", got, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("no tick delivered for second %d", want)
			}
		}
		if host.renderCount() < 2 {
			t.Fatalf("renders after two ticks = %d, want at least 2", host.renderCount())
		}
	})
}

// countdownRenderHost posts callbacks and counts render requests.
type countdownRenderHost struct {
	posts   chan func()
	mu      sync.Mutex
	renders int
}

func (h *countdownRenderHost) Post(fn func()) { h.posts <- fn }

func (h *countdownRenderHost) RequestRender(bool) {
	h.mu.Lock()
	h.renders++
	h.mu.Unlock()
}

func (h *countdownRenderHost) renderCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.renders
}

// Reference: pi v1.10.0 23b38e60d components/countdown-timer.ts runs onTick,
// then requestRender, then dispose and onExpire on the expiry tick, and a
// disposed interval never calls requestRender.
func TestCountdownTimerExpiryOrderAndDisposedRender(t *testing.T) {
	t.Run("expiry order", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var order []string
			var mu sync.Mutex
			appendOrder := func(event string) {
				mu.Lock()
				order = append(order, event)
				mu.Unlock()
			}
			host := &countdownOrderedHost{posts: make(chan func(), 4), append: appendOrder}
			timer := NewCountdownTimer(1000, host, func(seconds int) {
				appendOrder("tick:" + strconv.Itoa(seconds))
			}, func() {
				appendOrder("expire")
			})
			defer timer.Dispose()
			// The initial tick is synchronous; the single second tick arrives via Post.
			select {
			case fn := <-host.posts:
				fn()
			case <-time.After(2 * time.Second):
				t.Fatal("countdown did not post its expiry tick")
			}
			mu.Lock()
			got := append([]string(nil), order...)
			mu.Unlock()
			want := []string{"tick:1", "tick:0", "render", "expire"}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("expiry sequence = %v, want %v", got, want)
			}
		})
	})

	t.Run("disposed render", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			host := &countdownOrderedHost{posts: make(chan func(), 4)}
			ticks := 0
			timer := NewCountdownTimer(2000, host, func(int) { ticks++ }, nil)
			defer timer.Dispose()
			select {
			case fn := <-host.posts:
				timer.Dispose()
				fn()
			case <-time.After(2 * time.Second):
				t.Fatal("countdown did not post a tick")
			}
			if host.renderCount() != 0 {
				t.Fatalf("disposed timer requested %d renders", host.renderCount())
			}
			if ticks != 1 {
				t.Fatalf("ticks = %d, want only the initial tick", ticks)
			}
		})
	})
}

type countdownOrderedHost struct {
	posts   chan func()
	mu      sync.Mutex
	renders int
	append  func(string)
}

func (h *countdownOrderedHost) Post(fn func()) { h.posts <- fn }

func (h *countdownOrderedHost) RequestRender(bool) {
	h.mu.Lock()
	h.renders++
	h.mu.Unlock()
	if h.append != nil {
		h.append("render")
	}
}

func (h *countdownOrderedHost) renderCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.renders
}
