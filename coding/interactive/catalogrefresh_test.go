package interactive

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
)

// D456: the reference registers a failed provider in a Map as each concurrent
// Promise.all refresh settles (packages/ai/src/models.ts:603), so the order it
// then lists is completion order. The port sorts instead, which is what every
// "Could not refresh …" message relies on.
func TestModelRefreshErrorProvidersAreSorted(t *testing.T) {
	failures := map[string]error{}
	for _, provider := range []string{"openai", "github-copilot", "openrouter", "anthropic", "google", "azure", "zai"} {
		failures[provider] = errors.New("refresh failed")
	}
	want := []string{"anthropic", "azure", "github-copilot", "google", "openai", "openrouter", "zai"}
	if got := errorProviders(failures); !slices.Equal(got, want) {
		t.Fatalf("providers = %q, want %q", got, want)
	}
	// The joined message is what the user sees; it must name every provider once.
	if joined := strings.Join(errorProviders(failures), ", "); joined != strings.Join(want, ", ") {
		t.Fatalf("joined = %q", joined)
	}
	if providers := errorProviders(nil); len(providers) != 0 {
		t.Fatalf("no failures = %q, want empty", providers)
	}
}

// Reference: pi v1.5.2 modes/interactive/model-catalog-refresh.ts aborts the
// shared refresh once its last waiter leaves, so no orphan fetch keeps running,
// and a caller arriving after a refresh finished starts a fresh one instead of
// observing the completed entry.
func TestCatalogRefreshAbandonsAndRestarts(t *testing.T) {
	runtime := newSharingCatalogRuntime(t)
	coordinator := &ModelCatalogRefreshCoordinator{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := coordinator.Refresh(ctx, runtime)
		done <- err
	}()
	select {
	case <-runtime.started:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled refresh did not return")
	}
	select {
	case <-runtime.abandoned:
	case <-time.After(5 * time.Second):
		t.Fatal("shared refresh was not cancelled with its last waiter")
	}
	if waiters := coordinator.activeWaiters(runtime); waiters != 0 {
		t.Fatalf("waiters after cancel = %d", waiters)
	}

	// One token per fresh call: each caller starts its own refresh after the
	// cancelled entry was dropped.
	runtime.release <- struct{}{}
	runtime.release <- struct{}{}
	if _, err := coordinator.Refresh(context.Background(), runtime); err != nil {
		t.Fatalf("refresh after completion err = %v", err)
	}
	if _, err := coordinator.Refresh(context.Background(), runtime); err != nil {
		t.Fatalf("second refresh after completion err = %v", err)
	}
	if calls := runtime.calls.Load(); calls != 3 {
		t.Fatalf("refresh calls = %d, want the cancelled call plus two fresh ones", calls)
	}
}

// sharingCatalogRuntime counts refresh calls and reports cancellation.
type sharingCatalogRuntime struct {
	calls     atomic.Int64
	started   chan struct{}
	release   chan struct{}
	abandoned chan struct{}
}

func newSharingCatalogRuntime(t *testing.T) *sharingCatalogRuntime {
	t.Helper()
	return &sharingCatalogRuntime{
		started: make(chan struct{}, 8), release: make(chan struct{}, 8), abandoned: make(chan struct{}, 8),
	}
}

func (f *sharingCatalogRuntime) Refresh(ctx context.Context, _ *coding.ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
	f.calls.Add(1)
	f.started <- struct{}{}
	select {
	case <-f.release:
		return ai.ModelsRefreshResult{}, nil
	case <-ctx.Done():
		f.abandoned <- struct{}{}
		return ai.ModelsRefreshResult{}, ctx.Err()
	}
}

// ---- Chat viewport ----

type fakeCatalogRuntime struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	release chan struct{}
}

func (f *fakeCatalogRuntime) Refresh(ctx context.Context, options *coding.ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.release != nil {
		select {
		case <-f.release:
		case <-ctx.Done():
			return ai.ModelsRefreshResult{Aborted: true}, ctx.Err()
		}
	}
	return ai.ModelsRefreshResult{}, nil
}

// TestCatalogRefreshSharing verifies that concurrent refreshes share one call.
func TestCatalogRefreshSharing(t *testing.T) {
	runtime := &fakeCatalogRuntime{started: make(chan struct{}, 4), release: make(chan struct{})}
	coordinator := &ModelCatalogRefreshCoordinator{}

	var wg sync.WaitGroup
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(runtime.release) }) }
	defer func() {
		release()
		wg.Wait()
	}()
	results := make([]error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			_, err := coordinator.Refresh(context.Background(), runtime)
			results[index] = err
		}(i)
	}

	// Wait until all three callers share the in-flight refresh before
	// releasing it (a late caller would legitimately start a new refresh).
	deadline := time.Now().Add(2 * time.Second)
	for coordinator.activeWaiters(runtime) < 3 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if waiters := coordinator.activeWaiters(runtime); waiters != 3 {
		t.Fatalf("waiters = %d", waiters)
	}
	release()
	wg.Wait()

	for _, err := range results {
		if err != nil {
			t.Fatalf("refresh error: %v", err)
		}
	}
	runtime.mu.Lock()
	calls := runtime.calls
	runtime.mu.Unlock()
	if calls != 1 {
		t.Fatalf("refresh calls = %d", calls)
	}
}

// TestCatalogRefreshCancellation verifies per-caller cancellation.
func TestCatalogRefreshCancellation(t *testing.T) {
	runtime := &fakeCatalogRuntime{started: make(chan struct{}, 4), release: make(chan struct{})}
	coordinator := &ModelCatalogRefreshCoordinator{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(runtime.release) }) }
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := coordinator.Refresh(ctx, runtime)
		done <- err
	}()
	select {
	case <-runtime.started:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancellation error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not return on cancellation")
	}
}

// ---- Theme controller ----

// A joiner that claims the entry between the last releaser's decrement and its
// cancel keeps the refresh alive; an abandoned entry refuses claims. Upstream's
// model-catalog-refresh.ts is single-threaded, so the window is a port-only
// concern: the waiter count and the cancellation are one atomic word.
func TestCatalogRefreshJoinerBetweenReleaseAndCancel(t *testing.T) {
	coordinator := &ModelCatalogRefreshCoordinator{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entry := &activeCatalogRefresh{cancel: cancel, done: make(chan struct{})}
	entry.waiters.Store(1)

	// The releaser's decrement lands, then a joiner claims before the swap.
	entry.waiters.Add(-1)
	if !entry.claim() {
		t.Fatal("claim on a live entry failed")
	}
	if entry.waiters.CompareAndSwap(0, abandoned) {
		t.Fatal("the releaser cancelled an entry a joiner had claimed")
	}
	if ctx.Err() != nil {
		t.Fatal("the shared refresh was cancelled under a live joiner")
	}

	coordinator.releaseWaiter(nil, entry)
	if ctx.Err() == nil {
		t.Fatal("the last release did not cancel")
	}
	if entry.claim() {
		t.Fatal("claim on an abandoned entry succeeded")
	}
}
