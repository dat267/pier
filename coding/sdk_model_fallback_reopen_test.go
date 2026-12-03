package coding

import (
	ctxpkg "context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/dat267/pier/ai"
)

// Reopening a session whose stored model is gone warns on every open: the
// restore only formats a fallback message and never replaces the durable
// model_change entry, so the next open sees the same missing model
// (core/sdk.ts:222-250 in the pin: `getBranchSelection` reads the branch and
// only `modelFallbackMessage` is built; nothing appends a change).
func TestReopeningASessionWithAMissingModelWarnsAgain(t *testing.T) {
	tempAgentDir(t)
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		AuthPath:        filepath.Join(GetAgentDir(), "auth.json"),
		ModelsPath:      filepath.Join(GetAgentDir(), "models.json"),
		Credentials:     newMemoryCredentialStore(),
		RefreshOnCreate: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "anthropic", "sk-1"); err != nil {
		t.Fatal(err)
	}
	settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	settings.SetDefaultProvider("anthropic")

	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	manager.AppendModelChange("anthropic", "a-model-that-left-the-catalog")

	countModelChanges := func() int {
		count := 0
		for _, entry := range manager.GetBranch("") {
			if entry.Type == "model_change" {
				count++
			}
		}
		return count
	}
	open := func() *CreateAgentSessionResult {
		result, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
			Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings, SessionManager: manager,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := countModelChanges()
	first := open()
	if first.ModelFallbackMessage == "" {
		t.Fatal("first open did not report the missing model")
	}
	if after := countModelChanges(); after != before {
		t.Fatalf("model_change entries = %d, want %d: the fallback must not be persisted", after, before)
	}
	second := open()
	if second.ModelFallbackMessage == "" {
		t.Fatal("second open did not warn again")
	}
	if second.ModelFallbackMessage != first.ModelFallbackMessage {
		t.Fatalf("second warning = %q, first = %q", second.ModelFallbackMessage, first.ModelFallbackMessage)
	}
	if after := countModelChanges(); after != before {
		t.Fatalf("model_change entries = %d after two opens, want %d", after, before)
	}
}

// TestRestoreUsesTheBranchSelectionNotTheLastResponse: core/sdk.ts:217-219 in
// the pin reads `getBranchSelection(sessionManager.getBranch(), ...)` and says
// why in a comment: "Assistant messages name the physical model that answered,
// so a virtual selection is only in model_change entries." A virtual
// model_change therefore holds over the responses that follow it. The port read
// `Projection().Model`, which is the last model reference on the branch, so a
// session whose router answered last restored the physical model the router
// routed to instead of the router (D625).
func TestRestoreUsesTheBranchSelectionNotTheLastResponse(t *testing.T) {
	tempAgentDir(t)
	ctx := ctxpkg.Background()
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		AuthPath:        filepath.Join(GetAgentDir(), "auth.json"),
		ModelsPath:      filepath.Join(GetAgentDir(), "models.json"),
		Credentials:     newMemoryCredentialStore(),
		RefreshOnCreate: new(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetRuntimeAPIKey(ctx, "anthropic", "sk-1"); err != nil {
		t.Fatal(err)
	}
	physical := runtime.GetModels("anthropic")[0]
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{
		Provider: "anthropic", ID: "router", Name: "Router",
		ThinkingLevels: []string{"off", "high"},
		Route: func(ModelRouteRequest) (ModelRoute, error) {
			return ModelRoute{Model: &ai.Model{Provider: physical.Provider, ID: physical.ID}, State: json.RawMessage(`{}`)}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	settings := NewSettingsManagerFromFiles(cwd, GetAgentDir(), SettingsManagerCreateOptions{})
	manager := NewSessionManager(cwd, nil)
	manager.AppendModelChange("anthropic", "router")
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	manager.AppendMessage(&ai.AssistantMessage{
		API: physical.API, Provider: physical.Provider, Model: physical.ID,
		Content: ai.ContentList{ai.TextContent{Text: "answered"}}, StopReason: ai.StopStop, Timestamp: 2,
	})

	result, err := CreateAgentSession(ctx, &CreateAgentSessionOptions{
		Cwd: cwd, AgentDir: GetAgentDir(), ModelRuntime: runtime,
		SettingsManager: settings, SessionManager: manager,
	})
	if err != nil {
		t.Fatal(err)
	}
	restored := result.Session.Model()
	if restored == nil || restored.Provider != "anthropic" || restored.ID != "router" {
		t.Fatalf("restored model = %+v, want the anthropic/router selection", restored)
	}
}
