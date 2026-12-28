package coding

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// pi v1.4.0 (4a080252), core/remote-catalog-provider.ts withRemoteCatalog:
// 404/501 retain stored.models while invalidating Last-Modified and ETag.
func TestRemoteCatalogMissingRetainsCachedBody(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusNotImplemented} {
		for _, cached := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/cached=%t", status, cached), func(t *testing.T) {
				ctx := context.Background()
				var stored *ai.ModelsStoreEntry
				if cached {
					modified, etag := int64(100), `"old"`
					stored = &ai.ModelsStoreEntry{Models: []*ai.Model{{ID: "cached", Provider: "p"}}, LastModified: &modified, Etag: &etag}
				}
				requests := 0
				fetch := func(context.Context, *http.Request) (*http.Response, error) {
					requests++
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				path := filepath.Join(t.TempDir(), "models-store.json")
				store := NewFileModelsStore(path)
				base := ai.CreateProvider(ai.CreateProviderOptions{ID: "p", Models: []*ai.Model{{ID: "builtin", Provider: "p"}}})
				provider := WithRemoteCatalog(base, "https://catalog.invalid", 0, false, fetch)
				if err := provider.RefreshModels(&ai.RefreshModelsContext{
					Ctx: ctx, Stored: stored, AllowNetwork: true, Force: new(true),
					Publish: func(p ai.ModelsPublication) bool {
						if p.Update != nil {
							p.Update()
						}
						if p.Persist != nil {
							if err := store.Write(ctx, "p", p.Persist); err != nil {
								t.Fatal(err)
							}
						}
						return true
					},
				}); err != nil {
					t.Fatal(err)
				}
				saved, err := store.Read(ctx, "p")
				if err != nil {
					t.Fatal(err)
				}
				if saved == nil {
					t.Fatal("catalog was not persisted")
				}
				want := []string{}
				if cached {
					want = append(want, "cached")
				}
				if got := catalogModelIDs(saved.Models); !reflect.DeepEqual(got, want) {
					t.Fatalf("persisted IDs = %v, want %v", got, want)
				}
				if saved.LastModified == nil || *saved.LastModified != 0 || saved.Etag != nil || saved.CheckedAt == nil {
					t.Fatalf("metadata = %+v", saved)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var disk map[string]struct {
					Models json.RawMessage `json:"models"`
				}
				if err := json.Unmarshal(raw, &disk); err != nil {
					t.Fatal(err)
				}
				if !cached && string(disk["p"].Models) != "[]" {
					t.Fatalf("empty models = %s, want []", disk["p"].Models)
				}
				// A fresh wrapper restores the body offline only without a newer builtin catalog.
				for _, hasGeneratedAt := range []bool{false, true} {
					reloaded := WithRemoteCatalog(base, "https://catalog.invalid", 1, hasGeneratedAt, fetch)
					if err := reloaded.RefreshModels(&ai.RefreshModelsContext{Ctx: ctx, Stored: saved, Publish: func(p ai.ModelsPublication) bool {
						if p.Update != nil {
							p.Update()
						}
						return true
					}}); err != nil {
						t.Fatal(err)
					}
					wantLive := []string{"builtin"}
					if cached && !hasGeneratedAt {
						wantLive = append(wantLive, "cached")
					}
					if got := catalogModelIDs(reloaded.GetModels()); !reflect.DeepEqual(got, wantLive) {
						t.Fatalf("offline IDs (generatedAt=%t) = %v, want %v", hasGeneratedAt, got, wantLive)
					}
				}
				if requests != 1 {
					t.Fatalf("requests = %d, want 1", requests)
				}
			})
		}
	}
}

// pi v1.4.0 (4a080252), core/remote-catalog-provider.ts isSupportedModelType.
func TestParseRemoteCatalogSupportedTypes(t *testing.T) {
	models, err := ParseRemoteCatalog("p", []any{
		map[string]any{"id": "legacy"},
		map[string]any{"id": "chat", "type": "chat"},
		map[string]any{"id": "image", "type": "image"},
		map[string]any{"id": "classifier", "type": "classifier"},
		map[string]any{"id": "future", "type": "embedding"},
		map[string]any{"id": "empty", "type": ""},
		map[string]any{"id": "null", "type": nil},
		map[string]any{"id": "number", "type": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := catalogModelIDs(models), []string{"legacy", "chat", "image", "classifier"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("IDs = %v, want %v", got, want)
	}
}

// pi v1.4.0 (4a080252), core/remote-catalog-provider.ts: both wrappers
// retain non-chat models in storage, but getModels only exposes chat models.
func TestCatalogGetModelsExcludesNonChat(t *testing.T) {
	for _, personalized := range []bool{false, true} {
		t.Run(fmt.Sprintf("personalized=%t", personalized), func(t *testing.T) {
			requests := 0
			fetch := func(context.Context, *http.Request) (*http.Response, error) {
				requests++
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`[{"id":"legacy"},{"id":"chat","type":"chat"},{"id":"picture","type":"image"},{"id":"decision","type":"classifier"},{"id":"future","type":"embedding"}]`))}, nil
			}
			base := ai.CreateProvider(ai.CreateProviderOptions{ID: "p", Models: []*ai.Model{{ID: "builtin", Provider: "p"}}})
			wrap := func() *ai.Provider {
				if personalized {
					return WithPersonalizedCatalog(base, func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) { return models, nil }, "https://catalog.invalid", 0, false, fetch)
				}
				return WithRemoteCatalog(base, "https://catalog.invalid", 0, false, fetch)
			}
			provider := wrap()
			var saved *ai.ModelsStoreEntry
			if err := provider.RefreshModels(&ai.RefreshModelsContext{Ctx: context.Background(), AllowNetwork: true, Publish: func(p ai.ModelsPublication) bool {
				if p.Update != nil {
					p.Update()
				}
				if p.Persist != nil {
					saved = p.Persist
				}
				return true
			}}); err != nil {
				t.Fatal(err)
			}
			if saved == nil {
				t.Fatal("catalog was not persisted")
			}
			want := []string{"builtin", "legacy", "chat"}
			if got := catalogModelIDs(provider.GetModels()); !reflect.DeepEqual(got, want) {
				t.Fatalf("live chat IDs = %v, want %v", got, want)
			}
			wantSaved := []string{"legacy", "chat", "picture", "decision"}
			if personalized {
				wantSaved = append([]string{"builtin"}, wantSaved...)
			}
			if got := catalogModelIDs(saved.Models); !reflect.DeepEqual(got, wantSaved) {
				t.Fatalf("persisted IDs = %v, want %v", got, wantSaved)
			}
			// A shared models-store.json may contain non-chat models written by pi.
			saved.Models = append(saved.Models, &ai.Model{ID: "foreign", Provider: "other"})
			offline := wrap()
			if err := offline.RefreshModels(&ai.RefreshModelsContext{Ctx: context.Background(), Stored: saved, Publish: func(p ai.ModelsPublication) bool {
				if p.Update != nil {
					p.Update()
				}
				return true
			}}); err != nil {
				t.Fatal(err)
			}
			if got := catalogModelIDs(offline.GetModels()); !reflect.DeepEqual(got, want) {
				t.Fatalf("offline chat IDs = %v, want %v", got, want)
			}
			if requests != 1 {
				t.Fatalf("requests = %d, want 1", requests)
			}
		})
	}
}

// pi v1.4.0 (4a080252), core/remote-catalog-provider.ts requestCatalog.
func TestCatalogRequestsSupportedModelTypes(t *testing.T) {
	for _, personalized := range []bool{false, true} {
		t.Run(fmt.Sprintf("personalized=%t", personalized), func(t *testing.T) {
			var types string
			fetch := func(_ context.Context, request *http.Request) (*http.Response, error) {
				types = request.URL.Query().Get("types")
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]"))}, nil
			}
			base := ai.CreateProvider(ai.CreateProviderOptions{ID: "p"})
			provider := WithRemoteCatalog(base, "https://catalog.invalid", 0, false, fetch)
			if personalized {
				provider = WithPersonalizedCatalog(base, func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) { return models, nil }, "https://catalog.invalid", 0, false, fetch)
			}
			if err := provider.RefreshModels(&ai.RefreshModelsContext{Ctx: context.Background(), AllowNetwork: true, Publish: func(p ai.ModelsPublication) bool {
				if p.Update != nil {
					p.Update()
				}
				return true
			}}); err != nil {
				t.Fatal(err)
			}
			if types != "chat,image,classifier" {
				t.Fatalf("types query = %q, want chat,image,classifier", types)
			}
		})
	}
}

// Source-generated pi v1.4.0 (4a080252) ordering fixtures. Regenerate:
// node coding/testdata/remote-catalog/generate.mjs ./pi > coding/testdata/remote-catalog/golden.json
func TestRemoteCatalogOrderMatchesUpstream(t *testing.T) {
	raw, err := os.ReadFile("testdata/remote-catalog/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name         string   `json:"name"`
		Payload      string   `json:"payload"`
		Personalized bool     `json:"personalized"`
		PersistedIDs []string `json:"persistedIds"`
		ChatIDs      []string `json:"chatIds"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range fixtures {
		t.Run(fmt.Sprintf("%s/personalized=%t", fixture.Name, fixture.Personalized), func(t *testing.T) {
			fetch := func(context.Context, *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(fixture.Payload))}, nil
			}
			base := ai.CreateProvider(ai.CreateProviderOptions{ID: "p"})
			provider := WithRemoteCatalog(base, "https://catalog.invalid", 0, false, fetch)
			if fixture.Personalized {
				provider = WithPersonalizedCatalog(base, func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) { return models, nil }, "https://catalog.invalid", 0, false, fetch)
			}
			ctx := context.Background()
			store := NewFileModelsStore(filepath.Join(t.TempDir(), "models-store.json"))
			if err := provider.RefreshModels(&ai.RefreshModelsContext{Ctx: ctx, AllowNetwork: true, Publish: func(p ai.ModelsPublication) bool {
				if p.Update != nil {
					p.Update()
				}
				if p.Persist != nil {
					if err := store.Write(ctx, "p", p.Persist); err != nil {
						t.Fatal(err)
					}
				}
				return true
			}}); err != nil {
				t.Fatal(err)
			}
			if got := catalogModelIDs(provider.GetModels()); !reflect.DeepEqual(got, fixture.ChatIDs) {
				t.Errorf("published IDs = %v, want %v", got, fixture.ChatIDs)
			}
			saved, err := store.Read(ctx, "p")
			if err != nil {
				t.Fatal(err)
			}
			if saved == nil {
				t.Fatal("catalog was not persisted")
			}
			if got := catalogModelIDs(saved.Models); !reflect.DeepEqual(got, fixture.PersistedIDs) {
				t.Errorf("persisted IDs = %v, want %v", got, fixture.PersistedIDs)
			}
		})
	}
}

// pi v1.4.0 (4a080252), core/remote-catalog-provider.ts requestCatalog uses
// new URL('/api/models/providers/' + encodeURIComponent(id), catalogBaseUrl).
func TestCatalogRequestUsesBaseOrigin(t *testing.T) {
	for _, test := range []struct{ name, baseURL, providerID, wantURL string }{
		{"path", "https://catalog.invalid/mirror", "p", "https://catalog.invalid/api/models/providers/p?types=chat%2Cimage%2Cclassifier"},
		{"query-fragment", "https://catalog.invalid/mirror?token=base#fragment", "p", "https://catalog.invalid/api/models/providers/p?types=chat%2Cimage%2Cclassifier"},
		{"provider-encoding", "https://catalog.invalid/mirror/", "p/a+ b:!'()*~", "https://catalog.invalid/api/models/providers/p%2Fa%2B%20b%3A!'()*~?types=chat%2Cimage%2Cclassifier"},
	} {
		for _, personalized := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/personalized=%t", test.name, personalized), func(t *testing.T) {
				var gotURL string
				fetch := func(_ context.Context, request *http.Request) (*http.Response, error) {
					gotURL = request.URL.String()
					status, payload := http.StatusNotFound, ""
					if gotURL == test.wantURL {
						status, payload = http.StatusOK, `[{"id":"remote"}]`
					}
					return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(payload))}, nil
				}
				base := ai.CreateProvider(ai.CreateProviderOptions{ID: test.providerID})
				provider := WithRemoteCatalog(base, test.baseURL, 0, false, fetch)
				if personalized {
					provider = WithPersonalizedCatalog(base, func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) { return models, nil }, test.baseURL, 0, false, fetch)
				}
				if err := provider.RefreshModels(&ai.RefreshModelsContext{Ctx: context.Background(), AllowNetwork: true, Publish: func(p ai.ModelsPublication) bool {
					if p.Update != nil {
						p.Update()
					}
					return true
				}}); err != nil {
					t.Fatal(err)
				}
				if gotURL != test.wantURL {
					t.Errorf("URL = %q, want %q", gotURL, test.wantURL)
				}
				if got := catalogModelIDs(provider.GetModels()); !reflect.DeepEqual(got, []string{"remote"}) {
					t.Errorf("published IDs = %v, want [remote]", got)
				}
			})
		}
	}
}

// pi v1.10.0 (23b38e60d) core/remote-catalog-provider.ts requestCatalog sends
// getPiUserAgent(VERSION), and pi.dev selects a catalog by that pi version.
// D865: pier identifies with the pinned pi version, not its own 0.0.x CLI version.
func TestRemoteCatalogRequestUsesPinnedPiVersion(t *testing.T) {
	previous := Version
	t.Cleanup(func() { Version = previous })
	Version = "0.0.57"
	var gotUA string
	fetch := func(_ context.Context, request *http.Request) (*http.Response, error) {
		gotUA = request.Header.Get("User-Agent")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`[{"id":"muse-ember-1.1"}]`)),
		}, nil
	}
	base := ai.CreateProvider(ai.CreateProviderOptions{ID: "p"})
	provider := WithRemoteCatalog(base, "https://catalog.invalid", 0, false, fetch)
	if err := provider.RefreshModels(&ai.RefreshModelsContext{
		Ctx: context.Background(), AllowNetwork: true,
		Publish: func(p ai.ModelsPublication) bool {
			if p.Update != nil {
				p.Update()
			}
			return true
		},
	}); err != nil {
		t.Fatal(err)
	}
	if want := PiUserAgent(ai.AIVersion); gotUA != want {
		t.Fatalf("User-Agent = %q, want %q", gotUA, want)
	}
	if got := catalogModelIDs(provider.GetModels()); !reflect.DeepEqual(got, []string{"muse-ember-1.1"}) {
		t.Fatalf("published IDs = %v, want [muse-ember-1.1]", got)
	}
}

func catalogModelIDs(models []*ai.Model) []string {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}

// TestParseRemoteCatalogKeepsAModelWithWrongTypedMembers pins the tolerance the
// reference gets for free: parseCatalog spreads each entry into its model
// object (`{ ...model, provider }`), so a field of the wrong type is kept and
// degrades quietly downstream (a string contextWindow compares false against a
// number, so the model simply shows no context size). The port decodes into the
// typed ai.Model, which rejected the whole entry and removed the model from the
// picker. The rest of the entry must survive.
func TestParseRemoteCatalogKeepsAModelWithWrongTypedMembers(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		entry  string
		fields func(*testing.T, *ai.Model)
	}{
		{"string contextWindow", `{"id":"a","name":"A","maxTokens":100,"contextWindow":"big"}`,
			func(t *testing.T, model *ai.Model) {
				if model.Name != "A" || model.MaxTokens != 100 {
					t.Fatalf("good members lost: %+v", model)
				}
			}},
		{"two wrong-typed members", `{"id":"a","name":"A","maxTokens":100,"contextWindow":"big","input":"text"}`,
			func(t *testing.T, model *ai.Model) {
				if model.Name != "A" || model.MaxTokens != 100 {
					t.Fatalf("good members lost: %+v", model)
				}
			}},
		{"string input", `{"id":"a","name":"A","input":"text"}`,
			func(t *testing.T, model *ai.Model) {
				if model.Name != "A" {
					t.Fatalf("good member lost: %+v", model)
				}
			}},
		{"string cost", `{"id":"a","name":"A","cost":"free"}`,
			func(t *testing.T, model *ai.Model) {
				if model.Name != "A" {
					t.Fatalf("good member lost: %+v", model)
				}
			}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			models, err := ParseRemoteCatalog("p", json.RawMessage(`[`+testCase.entry+`]`))
			if err != nil {
				t.Fatal(err)
			}
			if len(models) != 1 {
				t.Fatalf("models = %d, want the entry kept", len(models))
			}
			if models[0].ID != "a" {
				t.Fatalf("ID = %q", models[0].ID)
			}
			testCase.fields(t, models[0])
		})
	}
}

// pi v1.10.0 23b38e60d core/remote-catalog-provider.ts
// migrateOpenRouterChatImageApi rewrites a pre-1.8 OpenRouter image list to
// openrouter-chat-images only when no entry already uses the new API.
func TestPersonalizedCatalogMigratesOpenRouterChatImageAPI(t *testing.T) {
	oldImage := func(id string) *ai.Model {
		return &ai.Model{ID: id, Provider: "openrouter", Type: "image", API: "openrouter-images"}
	}
	newImage := func(id string) *ai.Model {
		return &ai.Model{ID: id, Provider: "openrouter", Type: "image", API: "openrouter-chat-images"}
	}
	refresh := func(t *testing.T, provider *ai.Provider, stored *ai.ModelsStoreEntry, ctx context.Context, network bool) []*ai.Model {
		t.Helper()
		var saved []*ai.Model
		err := provider.RefreshModels(&ai.RefreshModelsContext{
			Ctx: ctx, Stored: stored, AllowNetwork: network,
			Publish: func(p ai.ModelsPublication) bool {
				if p.Update != nil {
					p.Update()
				}
				if p.Persist != nil {
					saved = p.Persist.Models
				}
				return true
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	base := func() *ai.Provider {
		return ai.CreateProvider(ai.CreateProviderOptions{
			ID: "openrouter", Models: []*ai.Model{{ID: "builtin", Provider: "openrouter"}},
		})
	}

	t.Run("restored old list", func(t *testing.T) {
		provider := WithPersonalizedCatalog(base(), func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) {
			return models, nil
		}, "https://catalog.invalid", 1000, true, nil)
		refresh(t, provider, &ai.ModelsStoreEntry{Models: []*ai.Model{oldImage("old")}}, context.Background(), false)
		all := provider.GetAllModels()
		if len(all) != 1 || all[0].API != "openrouter-chat-images" {
			t.Fatalf("restored models = %+v, want old image API migrated", all)
		}
	})

	t.Run("restored mixed list", func(t *testing.T) {
		provider := WithPersonalizedCatalog(base(), func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) {
			return models, nil
		}, "https://catalog.invalid", 1000, true, nil)
		refresh(t, provider, &ai.ModelsStoreEntry{Models: []*ai.Model{oldImage("old"), newImage("new")}}, context.Background(), false)
		all := provider.GetAllModels()
		if len(all) != 2 || all[0].API != "openrouter-images" || all[1].API != "openrouter-chat-images" {
			t.Fatalf("mixed models = %+v, want old API unchanged when a new entry exists", all)
		}
	})

	for _, tc := range []struct {
		name      string
		body      string
		wantOldAP string
	}{
		{"remote old list", `[{"type":"image","id":"old","api":"openrouter-images"}]`, "openrouter-chat-images"},
		{"remote mixed list", `[{"type":"image","id":"old","api":"openrouter-images"},{"type":"image","id":"new","api":"openrouter-chat-images"}]`, "openrouter-images"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetch := func(context.Context, *http.Request) (*http.Response, error) {
				header := make(http.Header)
				header.Set("last-modified", "Thu, 01 Jan 1970 00:00:02 GMT")
				return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			}
			var seen []*ai.Model
			provider := WithPersonalizedCatalog(base(), func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) {
				seen = append([]*ai.Model{}, models...)
				return models, nil
			}, "https://catalog.invalid", 1000, true, fetch)
			saved := refresh(t, provider, nil, context.Background(), true)
			find := func(models []*ai.Model, id string) *ai.Model {
				for _, model := range models {
					if model.ID == id {
						return model
					}
				}
				return nil
			}
			if got := find(seen, "old"); got == nil || got.API != tc.wantOldAP {
				t.Fatalf("personalize input = %+v, want old API %q", seen, tc.wantOldAP)
			}
			if got := find(saved, "old"); got == nil || got.API != tc.wantOldAP {
				t.Fatalf("saved = %+v, want old API %q", saved, tc.wantOldAP)
			}
		})
	}
}

type catalogReadAfterCancelBody struct{}

func (catalogReadAfterCancelBody) Read([]byte) (int, error) {
	return 0, fmt.Errorf("body read after canceled fetch")
}
func (catalogReadAfterCancelBody) Close() error { return nil }

// pi v1.10.0 23b38e60d core/remote-catalog-provider.ts withPersonalizedCatalog
// returns immediately when the signal is aborted after requestCatalog, before
// reading the body or calling personalize.
func TestPersonalizedCatalogStopsAfterCanceledFetch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fetch := func(context.Context, *http.Request) (*http.Response, error) {
		cancel()
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: catalogReadAfterCancelBody{}}, nil
	}
	called := false
	base := ai.CreateProvider(ai.CreateProviderOptions{ID: "openrouter"})
	provider := WithPersonalizedCatalog(base, func(models []*ai.Model, _ *ai.RefreshModelsContext) ([]*ai.Model, error) {
		called = true
		return models, nil
	}, "https://catalog.invalid", 0, false, fetch)
	if err := provider.RefreshModels(&ai.RefreshModelsContext{
		Ctx: ctx, AllowNetwork: true,
		Publish: func(ai.ModelsPublication) bool { return true },
	}); err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("personalize ran after the refresh was canceled")
	}
}
