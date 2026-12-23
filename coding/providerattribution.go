package coding

import (
	"context"
	"strings"
	"sync"

	"github.com/dat267/pier/ai"
)

// Port of core/client-identity.ts. Attribution and session routing live in ai;
// this file resolves the coding identity that request options carry.

// ClientIdentity resolves how session requests identify pi: a detailed user
// agent with the build version, attributing requests to pi as a CLI agent
// (upstream getClientIdentity, v1.7.0 fb0fe823: install telemetry and its
// PI_TELEMETRY switch are gone, so the attribution is unconditional).
func ClientIdentity() *ai.ClientIdentity {
	return &ai.ClientIdentity{
		UserAgent: "detailed", Version: Version, VersionSet: true,
		Client: "pi-coding-agent", ClientSet: true,
		Attribution: ai.PIAttribution, AttributionSet: true,
	}
}

// RuntimeCredentials overlays non-persistent runtime API keys on a credential
// store (port of core/runtime-credentials.ts).
//
// ModelRuntime serializes writes per provider, but reads (GetAuth,
// GetAvailable) run on turn goroutines, so the override map needs its own lock
// (M69). Store calls happen outside it: the store has its own admission.
type RuntimeCredentials struct {
	store         ai.CredentialStore
	mu            sync.RWMutex
	overrides     map[string]string
	overrideOrder []string
	// pendingModifications mirrors RuntimeCredentials.pendingModifications:
	// provider auth refreshes write through Modify, so exit must wait too.
	nextModification     uint64
	pendingModifications map[uint64]chan struct{}
}

// NewRuntimeCredentials wraps a credential store.
func NewRuntimeCredentials(store ai.CredentialStore) *RuntimeCredentials {
	return &RuntimeCredentials{
		store: store, overrides: map[string]string{},
		pendingModifications: map[uint64]chan struct{}{},
	}
}

// SetRuntimeAPIKey records a runtime API key for a provider.
func (r *RuntimeCredentials) SetRuntimeAPIKey(providerID, apiKey string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.overrides[providerID]; !exists {
		r.overrideOrder = append(r.overrideOrder, providerID)
	}
	r.overrides[providerID] = apiKey
}

// RemoveRuntimeAPIKey drops a runtime API key for a provider.
func (r *RuntimeCredentials) RemoveRuntimeAPIKey(providerID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removeOverrideLocked(providerID)
}

// removeOverrideLocked drops one override and its insertion-order slot.
func (r *RuntimeCredentials) removeOverrideLocked(providerID string) {
	if _, exists := r.overrides[providerID]; !exists {
		return
	}
	delete(r.overrides, providerID)
	for index, name := range r.overrideOrder {
		if name == providerID {
			r.overrideOrder = append(r.overrideOrder[:index], r.overrideOrder[index+1:]...)
			break
		}
	}
}

// HasRuntimeAPIKey reports whether a runtime API key is set.
func (r *RuntimeCredentials) HasRuntimeAPIKey(providerID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.overrides[providerID]
	return ok
}

// Read returns the runtime override, otherwise the stored credential.
func (r *RuntimeCredentials) Read(ctx context.Context, providerID string) (*ai.Credential, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	override, ok := r.overrides[providerID]
	r.mu.RUnlock()
	// Upstream tests the override for truthiness (`override ? ... : store.read`),
	// so an empty runtime key falls through to the stored credential.
	if ok && override != "" {
		return &ai.Credential{Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: override}}, nil
	}
	return r.store.Read(ctx, providerID)
}

// List returns stored credential metadata plus the runtime overrides.
func (r *RuntimeCredentials) List(ctx context.Context) ([]ai.CredentialInfo, error) {
	entries, err := r.store.List(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	overrideOrder := append([]string(nil), r.overrideOrder...)
	r.mu.RUnlock()

	byProvider := map[string]ai.CredentialInfo{}
	var order []string
	for _, entry := range entries {
		if _, seen := byProvider[entry.ProviderID]; !seen {
			order = append(order, entry.ProviderID)
		}
		byProvider[entry.ProviderID] = entry
	}
	for _, providerID := range overrideOrder {
		if _, seen := byProvider[providerID]; !seen {
			order = append(order, providerID)
		}
		byProvider[providerID] = ai.CredentialInfo{ProviderID: providerID, Type: ai.CredentialAPIKey}
	}
	out := make([]ai.CredentialInfo, 0, len(order))
	for _, providerID := range order {
		out = append(out, byProvider[providerID])
	}
	return out, nil
}

// Modify delegates to the wrapped store while tracking the write for Settled.
func (r *RuntimeCredentials) Modify(ctx context.Context, providerID string, fn func(current *ai.Credential) (*ai.Credential, error)) (*ai.Credential, error) {
	r.mu.Lock()
	if r.pendingModifications == nil {
		r.pendingModifications = map[uint64]chan struct{}{}
	}
	id := r.nextModification
	r.nextModification++
	done := make(chan struct{})
	r.pendingModifications[id] = done
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pendingModifications, id)
		close(done)
		r.mu.Unlock()
	}()
	return r.store.Modify(ctx, providerID, fn)
}

// Settled waits until every Modify already started has finished, matching
// core/runtime-credentials.ts settled().
func (r *RuntimeCredentials) Settled(ctx context.Context) error {
	for {
		r.mu.RLock()
		pending := make([]chan struct{}, 0, len(r.pendingModifications))
		for _, done := range r.pendingModifications {
			pending = append(pending, done)
		}
		r.mu.RUnlock()
		if len(pending) == 0 {
			return nil
		}
		for _, done := range pending {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// Delete removes the stored credential and any runtime override.
func (r *RuntimeCredentials) Delete(ctx context.Context, providerID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := r.store.Delete(ctx, providerID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.removeOverrideLocked(providerID)
	r.mu.Unlock()
	return nil
}

// IsTruthyEnvFlag mirrors the upstream env flag check: "1", "true", or "yes"
// (case-insensitive).
func IsTruthyEnvFlag(value string) bool {
	if value == "" {
		return false
	}
	if value == "1" {
		return true
	}
	lower := strings.ToLower(value)
	return lower == "true" || lower == "yes"
}
