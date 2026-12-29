package coding

import (
	"sync"

	"github.com/dat267/pier/ai/providers"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Port of pi v1.5.2 (b4afdddf) core/preferred-providers.ts: the preferred
// partner providers and the order provider lists show them in. The list moved
// to pi-ai in v1.12.0 (145f6b3a1); these exported names stay as wrappers for
// existing callers and D257's root collation helper.

// PreferredProviderIDs are the preferred partner providers, most preferred
// first.
var PreferredProviderIDs = providers.PreferredProviderIDs

// IsPreferredProvider reports whether the provider is a preferred partner.
func IsPreferredProvider(providerID string) bool {
	return providers.IsPreferredProvider(providerID)
}

// PreferredProviderRank is the provider's position among the preferred partners,
// or len(PreferredProviderIDs) for any other provider.
func PreferredProviderRank(providerID string) int {
	return providers.PreferredProviderRank(providerID)
}

// ComparePreferredProviders orders providers: preferred partners first, in their
// order, then all others by name.
func ComparePreferredProviders(aID, aName, bID, bName string) int {
	return providers.ComparePreferredProviders(aID, aName, bID, bName)
}

// rootCollation is the root collation `localeCompare` uses without the host
// locale (D257). One collator is shared, because building one per comparison
// cost 1.25 us and 5 KB and the footer sorts its status keys on every frame;
// a Collator keeps scratch iterators, so the shared instance is used under a
// lock. Sorts reach it both on the UI loop and off it (the /login argument
// completion runs in the editor's autocomplete goroutine).
var rootCollation struct {
	once sync.Once
	mu   sync.Mutex
	coll *collate.Collator
}

// CompareRootCollation orders two strings like JavaScript's default
// `a.localeCompare(b)`, using root collation rather than the host locale.
func CompareRootCollation(a, b string) int {
	rootCollation.once.Do(func() { rootCollation.coll = collate.New(language.Und) })
	rootCollation.mu.Lock()
	defer rootCollation.mu.Unlock()
	return rootCollation.coll.CompareString(a, b)
}
