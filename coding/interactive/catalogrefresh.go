package interactive

import (
	"context"
	"maps"
	"slices"
	"sync/atomic"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
)

// Port of src/modes/interactive/model-catalog-refresh.ts: share concurrent
// all-catalog refreshes while keeping each caller's cancellation independent.

// errorProviders names the providers a catalog refresh could not update, in
// sorted order. The reference registers each failure as a concurrent
// Promise.all promise settles (packages/ai/src/models.ts:603), so its order is
// completion order and changes from run to run; the port sorts instead (D456).
func errorProviders(errors map[string]error) []string {
	return slices.Sorted(maps.Keys(errors))
}

// ModelCatalogRuntime is the refresh surface the coordinator needs.
type ModelCatalogRuntime interface {
	Refresh(ctx context.Context, options *coding.ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error)
}

type refreshOutcome struct {
	result ai.ModelsRefreshResult
	err    error
}

type activeCatalogRefresh struct {
	cancel context.CancelFunc
	done   chan struct{}

	// Stage 4 gap: no mutex. The outcome is published atomically, waiters and
	// settled are atomics, and the coordinator's map is republished
	// copy-on-write.
	//
	// waiters holds the waiter count, or abandoned once the last waiter gave up.
	// Count and cancellation share one word so a joiner's claim and the last
	// releaser's cancel cannot interleave: whichever compare-and-swap lands
	// first wins, and a joiner never inherits a cancellation it did not ask for.
	outcome atomic.Pointer[refreshOutcome]
	waiters atomic.Int64
	settled atomic.Bool
}

// abandoned is the waiters value of a refresh its last waiter cancelled.
const abandoned = -1

// claim adds a waiter unless the refresh was abandoned.
func (a *activeCatalogRefresh) claim() bool {
	for {
		count := a.waiters.Load()
		if count == abandoned {
			return false
		}
		if a.waiters.CompareAndSwap(count, count+1) {
			return true
		}
	}
}

// ModelCatalogRefreshCoordinator deduplicates concurrent refreshes per
// runtime (the registry is shared by the model/scoped selectors, the auth
// flows and the CLI's create-time refresh).
type ModelCatalogRefreshCoordinator struct {
	active atomic.Pointer[map[ModelCatalogRuntime]*activeCatalogRefresh]
}

// loadActive returns a snapshot of the registry.
func (c *ModelCatalogRefreshCoordinator) loadActive() map[ModelCatalogRuntime]*activeCatalogRefresh {
	if published := c.active.Load(); published != nil {
		return *published
	}
	return nil
}

// publishIfAbsent inserts the entry unless another caller published one for
// the runtime first; the compare-and-swap loop keeps the check and the store
// atomic.
func (c *ModelCatalogRefreshCoordinator) publishIfAbsent(runtime ModelCatalogRuntime, entry *activeCatalogRefresh) bool {
	for {
		previous := c.active.Load()
		var current map[ModelCatalogRuntime]*activeCatalogRefresh
		if previous != nil {
			current = *previous
		}
		if _, exists := current[runtime]; exists {
			return false
		}
		next := make(map[ModelCatalogRuntime]*activeCatalogRefresh, len(current)+1)
		maps.Copy(next, current)
		next[runtime] = entry
		if c.active.CompareAndSwap(previous, &next) {
			return true
		}
	}
}

// unpublish removes the runtime's entry only while it still points at entry.
func (c *ModelCatalogRefreshCoordinator) unpublish(runtime ModelCatalogRuntime, entry *activeCatalogRefresh) {
	for {
		previous := c.active.Load()
		if previous == nil {
			return
		}
		current := *previous
		if current[runtime] != entry {
			return
		}
		next := make(map[ModelCatalogRuntime]*activeCatalogRefresh, len(current))
		for key, value := range current {
			if key == runtime {
				continue
			}
			next[key] = value
		}
		if c.active.CompareAndSwap(previous, &next) {
			return
		}
	}
}

// RefreshModelCatalogs refreshes the model catalogs, sharing an in-flight
// refresh for the same runtime.
func RefreshModelCatalogs(ctx context.Context, runtime ModelCatalogRuntime) (ai.ModelsRefreshResult, error) {
	return defaultCatalogCoordinator.Refresh(ctx, runtime)
}

var defaultCatalogCoordinator = &ModelCatalogRefreshCoordinator{}

// Refresh performs a shared refresh.
func (c *ModelCatalogRefreshCoordinator) Refresh(ctx context.Context, runtime ModelCatalogRuntime) (ai.ModelsRefreshResult, error) {
	if ctx.Err() != nil {
		return ai.ModelsRefreshResult{}, ctx.Err()
	}

	active := c.join(runtime)

	select {
	case <-ctx.Done():
		c.releaseWaiter(runtime, active)
		return ai.ModelsRefreshResult{}, ctx.Err()
	case <-active.done:
		// run stores the outcome before closing done, and nothing else closes
		// it, so the outcome is always published by now.
		outcome := active.outcome.Load()
		c.releaseWaiter(runtime, active)
		return outcome.result, outcome.err
	}
}

// join returns the in-flight refresh for the runtime, starting one when none is
// published (or when the previous one was cancelled), and claims a waiter slot
// only once the entry is confirmed published and unsettled.
func (c *ModelCatalogRefreshCoordinator) join(runtime ModelCatalogRuntime) *activeCatalogRefresh {
	for {
		current := c.loadActive()[runtime]
		if current != nil && !current.settled.Load() && current.claim() {
			// Re-validate: a concurrent caller may have replaced the entry
			// between the load and the claim.
			if c.loadActive()[runtime] == current && !current.settled.Load() {
				return current
			}
			c.releaseWaiter(runtime, current)
			continue
		}
		refreshContext, cancel := context.WithCancel(context.Background())
		created := &activeCatalogRefresh{cancel: cancel, done: make(chan struct{})}
		created.waiters.Store(1)
		if !c.publishIfAbsent(runtime, created) {
			// Another caller published first: join theirs on the next pass.
			cancel()
			continue
		}
		go c.run(refreshContext, runtime, created)
		return created
	}
}

// run performs the refresh and publishes its outcome.
func (c *ModelCatalogRefreshCoordinator) run(ctx context.Context, runtime ModelCatalogRuntime, active *activeCatalogRefresh) {
	result, err := runtime.Refresh(ctx, nil)
	active.outcome.Store(&refreshOutcome{result: result, err: err})
	// Unpublish before signalling completion: the Go port has real concurrency,
	// so a caller arriving after the shared refresh finished must start a fresh
	// refresh instead of joining the completed one and observing its (possibly
	// cancelled) error.
	c.unpublish(runtime, active)
	active.settled.Store(true)
	close(active.done)
}

// activeWaiters reports the number of waiters on the in-flight refresh for a
// runtime (test observation helper).
func (c *ModelCatalogRefreshCoordinator) activeWaiters(runtime ModelCatalogRuntime) int {
	if active, ok := c.loadActive()[runtime]; ok {
		return int(active.waiters.Load())
	}
	return 0
}

func (c *ModelCatalogRefreshCoordinator) releaseWaiter(runtime ModelCatalogRuntime, active *activeCatalogRefresh) {
	if active.waiters.Add(-1) > 0 {
		return
	}
	// The last waiter gave up: cancel the shared operation and let a later
	// caller start fresh. done is closed by run. The swap fails when a joiner
	// claimed the entry after the decrement, and then the refresh lives on.
	if active.settled.Load() {
		return
	}
	if active.waiters.CompareAndSwap(0, abandoned) {
		c.unpublish(runtime, active)
		active.cancel()
	}
}
