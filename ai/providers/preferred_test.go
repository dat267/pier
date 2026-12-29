package providers

import (
	"slices"
	"testing"
)

// Reference: pi v1.12.0 (145f6b3a1) providers/preferred.ts exports
// PREFERRED_PROVIDER_IDS, isPreferredProvider and compareProviders from pi-ai
// so provider lists share one order independent of the model catalog.
func TestComparePreferredProvidersOrdersPartnersFirst(t *testing.T) {
	if !slices.Equal(PreferredProviderIDs, []string{"radius", "openrouter"}) {
		t.Fatalf("PreferredProviderIDs = %v", PreferredProviderIDs)
	}
	type provider struct{ id, name string }
	providers := []provider{
		{"zai", "Z.AI"},
		{"openrouter", "OpenRouter"},
		{"anthropic", "Anthropic"},
		{"radius", "Radius"},
		{"google", "Google"},
	}
	slices.SortFunc(providers, func(a, b provider) int {
		return ComparePreferredProviders(a.id, a.name, b.id, b.name)
	})
	got := make([]string, len(providers))
	for index, p := range providers {
		got[index] = p.id
	}
	want := []string{"radius", "openrouter", "anthropic", "google", "zai"}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if !IsPreferredProvider("radius") || !IsPreferredProvider("openrouter") || IsPreferredProvider("anthropic") {
		t.Fatal("IsPreferredProvider does not recognize only the preferred partners")
	}
}
