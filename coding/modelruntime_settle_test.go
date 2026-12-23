package coding

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// blockingCredentialStore holds every write until the test releases it, so a
// credential change can be in flight while the process settles.
type blockingCredentialStore struct {
	inner   ai.CredentialStore
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingCredentialStore() *blockingCredentialStore {
	return &blockingCredentialStore{
		inner: ai.NewInMemoryCredentialStore(), entered: make(chan struct{}), release: make(chan struct{}),
	}
}

func (s *blockingCredentialStore) block() {
	s.once.Do(func() { close(s.entered) })
	<-s.release
}

func (s *blockingCredentialStore) Read(ctx context.Context, providerID string) (*ai.Credential, error) {
	return s.inner.Read(ctx, providerID)
}

func (s *blockingCredentialStore) List(ctx context.Context) ([]ai.CredentialInfo, error) {
	return s.inner.List(ctx)
}

func (s *blockingCredentialStore) Modify(ctx context.Context, providerID string, fn func(*ai.Credential) (*ai.Credential, error)) (*ai.Credential, error) {
	s.block()
	return s.inner.Modify(ctx, providerID, fn)
}

func (s *blockingCredentialStore) Delete(ctx context.Context, providerID string) error {
	s.block()
	return s.inner.Delete(ctx, providerID)
}

// pi v1.5.2 (b4afdddf) agent-session-runtime.ts dispose waits for credential
// writes in flight before the process exits (#11692): an OAuth refresh may
// already have spent the single-use refresh token, so exiting before the new one
// is saved loses the login.
func TestSettleCredentialWritesWaitsForPendingChanges(t *testing.T) {
	store := newBlockingCredentialStore()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		Credentials: store, DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_ = runtime.Logout(context.Background(), "anthropic")
	}()
	<-store.entered

	settled := make(chan error, 1)
	go func() { settled <- runtime.SettleCredentialWrites(context.Background()) }()
	select {
	case err := <-settled:
		t.Fatalf("settle returned before the credential write finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(store.release)
	select {
	case err := <-settled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("settle did not return after the credential write finished")
	}
	<-writeDone
}

// pi v1.10.0 (23b38e60d) core/model-runtime.ts settleCredentialWrites calls
// RuntimeCredentials.settled, which waits for every credential store Modify in
// flight, such as a background OAuth refresh. ModelRuntime.SettleCredentialWrites
// only waited for its own credentialOps, so a Modify started by request auth
// through the overlay could outlive exit.
func TestSettleCredentialWritesWaitsForOverlayModify(t *testing.T) {
	store := newBlockingCredentialStore()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		Credentials: store, DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_, _ = runtime.creds.Modify(context.Background(), "anthropic", func(current *ai.Credential) (*ai.Credential, error) {
			return current, nil
		})
	}()
	<-store.entered

	settled := make(chan error, 1)
	go func() { settled <- runtime.SettleCredentialWrites(context.Background()) }()
	select {
	case err := <-settled:
		t.Fatalf("settle returned before the overlay modify finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(store.release)
	select {
	case err := <-settled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("settle did not return after the overlay modify finished")
	}
	<-writeDone
}

// oauthRefreshTestProvider builds a provider whose OAuth refresh runs the
// supplied callback and whose catalog refresh is a no-op, so Refresh reaches
// the OAuth refresh path.
func oauthRefreshTestProvider(id string, refresh func(context.Context, *ai.OAuthCredential) (*ai.OAuthCredential, error), calls *atomic.Int32) *ai.Provider {
	provider := ai.CreateProvider(ai.CreateProviderOptions{
		ID: id, Name: id,
		Auth: ai.ProviderAuth{OAuth: &ai.OAuthAuth{
			Name: id + " OAuth",
			Refresh: func(ctx context.Context, credential *ai.OAuthCredential) (*ai.OAuthCredential, error) {
				if calls != nil {
					calls.Add(1)
				}
				return refresh(ctx, credential)
			},
			ToAuth: func(credential *ai.OAuthCredential) (*ai.ModelAuth, error) {
				return &ai.ModelAuth{APIKey: credential.Access}, nil
			},
		}},
		Models: []*ai.Model{{ID: id + "-model", API: ai.APIOpenAICompletions, Provider: id}},
	})
	provider.RefreshModels = func(*ai.RefreshModelsContext) error { return nil }
	return provider
}

func newOAuthDisposeTestRuntime(t *testing.T, store *memoryCredentialStore, provider *ai.Provider) *ModelRuntime {
	t.Helper()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		DisableModelsJSON: true, RefreshOnCreate: new(false),
		Credentials: store, ModelsStore: NewInMemoryCodingAgentModelsStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.defaults = map[string]*ai.Provider{provider.ID: provider}
	runtime.builtins = map[string]*ai.Provider{provider.ID: provider}
	runtime.rebuildProviders()
	return runtime
}

func seedExpiredOAuth(store *memoryCredentialStore, providerID string) {
	store.entries[providerID] = &ai.Credential{Type: ai.CredentialOAuth, OAuth: &ai.OAuthCredential{
		Access: "old-access", Refresh: "old-refresh", Expires: 0,
	}}
}

// pi v1.11.0 7c02f8a91 core/model-runtime.ts dispose: a disposed runtime
// starts no new OAuth refresh from refresh() or getAuth().
func TestModelRuntimeDisposeStartsNoNewRefreshes(t *testing.T) {
	store := newMemoryCredentialStore()
	seedExpiredOAuth(store, "alpha")
	var refreshCalls atomic.Int32
	provider := oauthRefreshTestProvider("alpha", func(context.Context, *ai.OAuthCredential) (*ai.OAuthCredential, error) {
		return &ai.OAuthCredential{Access: "new-access", Refresh: "new-refresh", Expires: time.Now().Add(time.Hour).UnixMilli()}, nil
	}, &refreshCalls)
	runtime := newOAuthDisposeTestRuntime(t, store, provider)
	select {
	case <-runtime.Dispose():
	case <-time.After(time.Second):
		t.Fatal("dispose did not settle a runtime with no writes")
	}

	if _, err := runtime.GetAuth("alpha", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetAuth after dispose error = %v, want context.Canceled", err)
	}
	allowNetwork := true
	result, err := runtime.Refresh(context.Background(), &ModelsRefreshCallOptions{AllowNetwork: &allowNetwork})
	if err != nil {
		t.Fatalf("Refresh after dispose error = %v", err)
	}
	if !result.Aborted {
		t.Fatal("Refresh after dispose not aborted")
	}
	if got := refreshCalls.Load(); got != 0 {
		t.Fatalf("OAuth refresh calls after dispose = %d, want 0", got)
	}
	credential, err := store.Read(context.Background(), "alpha")
	if err != nil || credential == nil || credential.OAuth == nil || credential.OAuth.Refresh != "old-refresh" {
		t.Fatalf("stored credential = %+v, err = %v", credential, err)
	}
}

// pi v1.11.0 7c02f8a91 core/model-runtime.ts dispose resolves when credential
// writes already in progress are saved; the refresh that already holds the
// lock finishes and persists its rotated token.
func TestModelRuntimeDisposeWaitsForStartedRefresh(t *testing.T) {
	store := newMemoryCredentialStore()
	seedExpiredOAuth(store, "alpha")
	started := make(chan struct{})
	release := make(chan struct{})
	var refreshCalls atomic.Int32
	provider := oauthRefreshTestProvider("alpha", func(context.Context, *ai.OAuthCredential) (*ai.OAuthCredential, error) {
		close(started)
		<-release
		return &ai.OAuthCredential{Access: "new-access", Refresh: "new-refresh", Expires: time.Now().Add(time.Hour).UnixMilli()}, nil
	}, &refreshCalls)
	runtime := newOAuthDisposeTestRuntime(t, store, provider)
	authDone := make(chan error, 1)
	go func() {
		_, err := runtime.GetAuth("alpha", nil)
		authDone <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("OAuth refresh did not start")
	}

	done := runtime.Dispose()
	select {
	case <-done:
		t.Fatal("dispose returned before the started credential write was saved")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("dispose did not finish after the credential write was saved")
	}
	select {
	case <-authDone:
	case <-time.After(time.Second):
		t.Fatal("GetAuth did not return after dispose")
	}
	credential, err := store.Read(context.Background(), "alpha")
	if err != nil || credential == nil || credential.OAuth == nil || credential.OAuth.Refresh != "new-refresh" {
		t.Fatalf("rotated credential = %+v, err = %v", credential, err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("OAuth refresh calls = %d, want 1", got)
	}
}

// pi v1.11.0 7df308e0b core/model-runtime.ts refresh returns aborted at once on
// a disposed runtime, before reloading models.json.
func TestModelRuntimeDisposeRefreshSkipsConfigReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "models.json")
	if err := os.WriteFile(path, []byte(`{"providers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	refresh := false
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		ModelsPath: path, RefreshOnCreate: &refresh,
		ModelsStore: NewInMemoryCodingAgentModelsStore(), Credentials: newMemoryCredentialStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-runtime.Dispose():
	case <-time.After(time.Second):
		t.Fatal("dispose did not settle a runtime with no writes")
	}
	if err := os.WriteFile(path, []byte(`{invalid`), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := runtime.Refresh(context.Background(), &ModelsRefreshCallOptions{})
	if err != nil {
		t.Fatalf("Refresh after dispose error = %v", err)
	}
	if !result.Aborted {
		t.Fatal("Refresh after dispose not aborted")
	}
	if got := runtime.GetError(); got != "" {
		t.Fatalf("disposed Refresh reloaded models.json: %q", got)
	}
}
