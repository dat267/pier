package ai

import (
	"sync"
	"sync/atomic"
	"testing"
)

// Upstream compat.ts registerBuiltInApiProviders only fills absent entries and
// never leaves the registry empty; the port's reload (ResetAPIProviders) used
// to clear it, then re-register under separate locks, so a concurrent stream
// start could find no provider.
func TestResetAPIProvidersNeverExposesAnEmptyRegistry(t *testing.T) {
	var stop atomic.Bool
	var missing atomic.Int64
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				if GetAPIProvider(APIAnthropicMessages) == nil {
					missing.Add(1)
				}
			}
		}()
	}
	for range 5000 {
		ResetAPIProviders()
	}
	stop.Store(true)
	wg.Wait()
	if missing.Load() != 0 {
		t.Fatalf("provider missing %d times during reset", missing.Load())
	}
}
