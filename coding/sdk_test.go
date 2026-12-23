package coding

import (
	ctxpkg "context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Round 120 tests: the CreateAgentSession assembly (model restore/fallback,
// thinking-level restore and clamp, tool selection, the block-images filter,
// and the settings-backed request options).

func TestCreateAgentSessionDefaults(t *testing.T) {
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
	settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	result, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	session := result.Session
	if session == nil {
		t.Fatal("no session")
	}
	// The model resolves from the runtime with auth configured... none here, so
	// the fallback message explains.
	if !strings.Contains(result.ModelFallbackMessage, "No models available.") {
		t.Fatalf("fallback = %q", result.ModelFallbackMessage)
	}
	if session.HasModel() {
		t.Fatalf("model = %+v", session.Model())
	}
	if session.ThinkingLevel() != ai.ThinkOff {
		t.Fatalf("thinking level = %q", session.ThinkingLevel())
	}
	// The default tool set is read/bash/edit/write.
	if names, want := session.GetActiveToolNames(), []string{"read", "bash", "edit", "write"}; !slices.Equal(names, want) {
		t.Fatalf("tools = %q, want %q", names, want)
	}
	// The initial state is persisted for resume.
	entries := session.Sessions.GetEntries()
	if len(entries) == 0 {
		t.Fatal("no session entries persisted")
	}
	last := entries[len(entries)-1]
	if last.Type != "thinking_level_change" {
		t.Fatalf("last entry = %+v", last)
	}
	foundModelChange := false
	for _, entry := range entries {
		if entry.Type == "model_change" {
			foundModelChange = true
		}
	}
	if foundModelChange {
		t.Fatal("no model change without a model")
	}
	// The cache warmer is wired.
	if session.CacheWarmer == nil {
		t.Fatal("cache warmer missing")
	}
	if status := session.GetCacheWarmingStatus(); status == nil {
		t.Fatal("cache warming status missing")
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/settings-manager.ts
// parseTimeoutSetting throws for a present but unparseable timeout, and
// core/sdk.ts:342-348 builds request options through both getters. Pier
// validated neither at creation: the HTTP idle error was swallowed in
// buildRequestOptions and the WebSocket getter silently reported absent.
func TestCreateAgentSessionRejectsInvalidTimeoutSettings(t *testing.T) {
	for _, tc := range []struct {
		name, settings, want string
	}{
		{"http idle", `{"httpIdleTimeoutMs":"5s"}`, "Invalid httpIdleTimeoutMs setting: 5s"},
		{"websocket connect", `{"websocketConnectTimeoutMs":-1}`, "Invalid websocketConnectTimeoutMs setting: -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tempAgentDir(t)
			agentDir, projectDir := settingsDirs(t)
			writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), tc.settings)
			settings := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
			if _, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
				Cwd: projectDir, SettingsManager: settings,
			}); err == nil || err.Error() != tc.want {
				t.Fatalf("CreateAgentSession err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCreateAgentSessionModelResolveAndPersist(t *testing.T) {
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
	// A default model id the catalog does not know resolves to the provider's
	// default model instead.
	settings.SetDefaultProvider("anthropic")
	settings.SetDefaultModel("not-in-catalog")

	session, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !session.Session.HasModel() {
		t.Fatalf("model = %+v", session.Session.Model())
	}
	resolvedID := session.Session.Model().ID
	if resolvedID == "not-in-catalog" {
		t.Fatalf("model = %+v", session.Session.Model())
	}

	// Restoring from a session's model change entry.
	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content:    ai.ContentList{ai.TextContent{Text: "reply"}},
		StopReason: ai.StopStop,
	})
	manager.AppendModelChange("anthropic", resolvedID)
	manager.AppendThinkingLevelChange(ai.ThinkHigh)
	restored, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings, SessionManager: manager,
	})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Session.Model() == nil || restored.Session.Model().ID != resolvedID {
		t.Fatalf("model = %+v", restored.Session.Model())
	}
	if restored.Session.ThinkingLevel() != ai.ThinkHigh {
		t.Fatalf("thinking level = %q", restored.Session.ThinkingLevel())
	}
	// The messages are restored into the agent state.
	messages := restored.Session.Messages()
	if len(messages) != 2 || ai.RoleOf(messages[0]) != ai.RoleUser || ai.RoleOf(messages[1]) != ai.RoleAssistant {
		t.Fatalf("restored messages = %+v, want the user and assistant messages", messages)
	}

	// A model reference the runtime cannot serve falls back with a message and
	// then resolves the provider default.
	manager.AppendModelChange("nope", "nope")
	fallback, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings, SessionManager: manager,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fallback.ModelFallbackMessage, "Could not restore model nope/nope") ||
		!strings.Contains(fallback.ModelFallbackMessage, ". Using anthropic/") {
		t.Fatalf("fallback = %q", fallback.ModelFallbackMessage)
	}
	if !fallback.Session.HasModel() {
		t.Fatalf("model = %+v", fallback.Session.Model())
	}
}

func radiusStartupModel(providerID, id string) *ai.Model {
	return &ai.Model{
		ID: id, Name: id, API: ai.APIPiMessages, Provider: ai.ProviderId(providerID),
		Input: []string{"text"}, ContextWindow: 1000, MaxTokens: 100,
	}
}

func radiusStartupConfig(models []string, defaultModel string) string {
	entries := make([]string, 0, len(models))
	for _, id := range models {
		entries = append(entries, fmt.Sprintf(
			`{"id":%q,"name":%q,"reasoning":false,"input":["text"],"cost":{"input":1,"output":2,"cacheRead":0,"cacheWrite":0},"contextWindow":1000,"maxTokens":100}`,
			id, id))
	}
	return fmt.Sprintf(`{"baseUrl":"https://radius.example/v1","defaultModel":%q,"models":[%s]}`, defaultModel, strings.Join(entries, ","))
}

func newRadiusStartupRuntime(t *testing.T, providerID, name, gatewayURL string, stored []*ai.Model) *ModelRuntime {
	t.Helper()
	dir := t.TempDir()
	modelsPath := filepath.Join(dir, "models.json")
	content := fmt.Sprintf(`{"providers":{%q:{"name":%q,"oauth":"radius","baseUrl":%q}}}`,
		providerID, name, gatewayURL+"/v1")
	if err := os.WriteFile(modelsPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	credentials := newMemoryCredentialStore()
	credentials.entries[providerID] = &ai.Credential{
		Type: ai.CredentialOAuth,
		OAuth: &ai.OAuthCredential{
			Access: "access-token", Refresh: "refresh-token",
			Expires: time.Now().Add(time.Hour).UnixMilli(),
		},
	}
	store := ai.NewInMemoryModelsStore()
	if len(stored) > 0 {
		if err := store.Write(ctxpkg.Background(), providerID, &ai.ModelsStoreEntry{Models: stored, Source: gatewayURL}); err != nil {
			t.Fatal(err)
		}
	}
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		AuthPath: filepath.Join(dir, "auth.json"), ModelsPath: modelsPath,
		Credentials: credentials, ModelsStore: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	return runtime
}

// Reference: pi v1.11.0 1fdd6b30f packages/coding-agent/test/radius.test.ts
// selects the Radius model at startup from the account recommendation, the
// built-in default, the saved choice or the explicit model, and skips discovery
// offline and for saved or explicit choices.
func TestCreateAgentSessionSelectsRadiusAccountDefaultAtStartup(t *testing.T) {
	const bundled = "deepseek-v4.1-flash"
	for _, scenario := range []string{"recommended", "unavailable", "failed", "offline", "saved", "explicit"} {
		t.Run(scenario, func(t *testing.T) {
			unsetEnvForTest(t, "PI_OFFLINE")
			if scenario == "offline" {
				t.Setenv("PI_OFFLINE", "1")
			}
			var fetches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				fetches.Add(1)
				if scenario == "failed" {
					writer.WriteHeader(http.StatusInternalServerError)
					_, _ = writer.Write([]byte("private upstream details"))
					return
				}
				writer.Header().Set("Content-Type", "application/json")
				defaultModel := "auto"
				if scenario == "unavailable" {
					defaultModel = "disabled"
				}
				_, _ = writer.Write([]byte(radiusStartupConfig([]string{"auto", bundled}, defaultModel)))
			}))
			defer server.Close()

			runtime := newRadiusStartupRuntime(t, "radius", "Radius", server.URL, []*ai.Model{radiusStartupModel("radius", bundled)})
			settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
			if scenario == "saved" {
				settings.SetDefaultProvider("radius")
				settings.SetDefaultModel(bundled)
			}
			var explicit *ai.Model
			if scenario == "explicit" {
				explicit = runtime.GetModel("radius", bundled)
				if explicit == nil {
					t.Fatal("stored Radius model is not cached")
				}
			}
			cwd := t.TempDir()
			sessionManager := NewSessionManager(cwd, &SessionManagerOptions{Persist: new(false)})
			created, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
				Cwd: cwd, Model: explicit, ModelRuntime: runtime,
				SettingsManager: settings, SessionManager: sessionManager,
			})
			if err != nil {
				t.Fatal(err)
			}
			wantID := bundled
			if scenario == "recommended" {
				wantID = "auto"
			}
			selected := created.Session.Model()
			if selected == nil || selected.Provider != "radius" || selected.ID != wantID {
				t.Fatalf("selected model = %+v, want radius/%s", selected, wantID)
			}
			wantFetches := int32(1)
			if scenario == "offline" || scenario == "saved" || scenario == "explicit" {
				wantFetches = 0
			}
			if got := fetches.Load(); got != wantFetches {
				t.Fatalf("catalog fetches = %d, want %d", got, wantFetches)
			}
			wantFallback := ""
			if scenario == "failed" {
				wantFallback = "Could not refresh the Radius model catalog. Using radius/" + bundled
			}
			if created.ModelFallbackMessage != wantFallback {
				t.Fatalf("fallback = %q, want %q", created.ModelFallbackMessage, wantFallback)
			}
		})
	}
}

// Reference: pi v1.11.0 1fdd6b30f packages/coding-agent/test/radius.test.ts
// discovers a custom gateway catalog once before restoring a session model,
// saved preference or automatic selection.
func TestCreateAgentSessionDiscoversCustomRadiusGatewayBeforeSelection(t *testing.T) {
	for _, tc := range []struct {
		previous string
		wantID   string
		wantMsg  string
	}{
		{wantID: "recommended"},
		// D151: defaultsync deliberately reapplies the saved settings default
		// at session start; FindInitialModel itself restores the resumed model
		// before the saved default (TestFindInitialModelRestoresSessionBeforeSavedDefault).
		{previous: "previous", wantID: "first"},
		{previous: "gone", wantID: "first", wantMsg: "Could not restore model radius-dev/gone. Using radius-dev/first"},
	} {
		name := "none"
		if tc.previous != "" {
			name = tc.previous
		}
		t.Run(name, func(t *testing.T) {
			unsetEnvForTest(t, "PI_OFFLINE")
			var fetches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				fetches.Add(1)
				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(radiusStartupConfig([]string{"first", "recommended", "previous"}, "recommended")))
			}))
			defer server.Close()

			runtime := newRadiusStartupRuntime(t, "radius-dev", "radius-dev", server.URL, nil)
			settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
			cwd := t.TempDir()
			sessionManager := NewSessionManager(cwd, &SessionManagerOptions{Persist: new(false)})
			if tc.previous != "" {
				sessionManager.AppendModelChange("radius-dev", tc.previous)
				sessionManager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
				settings.SetDefaultProvider("radius-dev")
				settings.SetDefaultModel("first")
			}
			created, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
				Cwd: cwd, ModelRuntime: runtime,
				SettingsManager: settings, SessionManager: sessionManager,
			})
			if err != nil {
				t.Fatal(err)
			}
			selected := created.Session.Model()
			if selected == nil || selected.Provider != "radius-dev" || selected.ID != tc.wantID {
				t.Fatalf("selected model = %+v, want radius-dev/%s", selected, tc.wantID)
			}
			if created.ModelFallbackMessage != tc.wantMsg {
				t.Fatalf("fallback = %q, want %q", created.ModelFallbackMessage, tc.wantMsg)
			}
			if got := fetches.Load(); got != 1 {
				t.Fatalf("catalog fetches = %d, want 1", got)
			}
		})
	}
}

// newReloadSettings builds a settings manager over a writable settings file
// and returns the file's path for later rewrites.
func newReloadSettings(t *testing.T) (*SettingsManager, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigDirName, "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeReloadSettings(t, path, `{}`)
	agentDir := agentDirForSettings(t)
	// goalFeature is opt-in and GLOBAL only (D496), so it goes in the agent-dir
	// settings, not this project file. These reload tests assert that the goal
	// tools belong to the default set, so they turn the feature on explicitly.
	globalPath := filepath.Join(agentDir, "settings.json")
	if err := os.MkdirAll(filepath.Dir(globalPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeReloadSettings(t, globalPath, `{"goalFeature":true}`)
	return NewSettingsManagerFromFiles(dir, agentDir, SettingsManagerCreateOptions{}), path
}

func writeReloadSettings(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestToolModifiersRemainAppliedAfterSettingsReload ports reload behavior from
// packages/coding-agent/src/core/agent-session.ts (ddaa0a034).
func TestToolModifiersRemainAppliedAfterSettingsReload(t *testing.T) {
	tempAgentDir(t)
	runtime := testSessionRuntime(t)
	settings, settingsPath := newReloadSettings(t)
	writeReloadSettings(t, settingsPath, `{"defaultTools":["read"]}`)
	settings.Reload()
	extra := agent.AgentTool{Name: "inactive_tool", Label: "inactive", Description: "inactive tool"}
	session, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings,
		ExtraTools: []agent.AgentTool{extra}, Tools: []ToolName{"-bash", "+grep"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := session.Session.GetActiveToolNames(), []string{"read", "grep", "set_goal", "get_goal"}; !slices.Equal(got, want) {
		t.Fatalf("initial tools = %q, want %q", got, want)
	}
	writeReloadSettings(t, settingsPath, `{"defaultTools":["read","bash","inactive_tool"]}`)
	session.Session.Reload()
	got := append([]string{}, session.Session.ActiveToolNames()...)
	slices.Sort(got)
	if want := []string{"get_goal", "grep", "inactive_tool", "read", "set_goal"}; !slices.Equal(got, want) {
		t.Fatalf("tools after reload = %q, want %q with bash still removed", got, want)
	}
}

// TestReloadActivatesToolsNewlyAddedToDefaultTools ports default-tools-setting.test.ts
// "reload" (db6cc71dc, #10245): /reload enables tools newly added to
// defaultTools; removals stay active, session-disabled tools stay off, and
// explicit --tools/--no-tools/--exclude keep overriding.
func TestReloadActivatesToolsNewlyAddedToDefaultTools(t *testing.T) {
	tempAgentDir(t)
	runtime := testSessionRuntime(t)
	settings, settingsPath := newReloadSettings(t)
	session, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	active := func(s *AgentSession) []string {
		names := append([]string{}, s.ActiveToolNames()...)
		slices.Sort(names)
		return names
	}
	if got, want := active(session.Session), []string{"bash", "edit", "get_goal", "read", "set_goal", "write"}; !slices.Equal(got, want) {
		t.Fatalf("initial tools = %q, want %q", got, want)
	}
	// bash disabled during the session stays off unless the setting newly adds it.
	session.Session.SetActiveToolsByName([]string{"read", "edit", "write"})

	writeReloadSettings(t, settingsPath, `{"defaultTools":["+grep"]}`)
	session.Session.Reload()
	if got, want := active(session.Session), []string{"edit", "grep", "read", "write"}; !slices.Equal(got, want) {
		t.Fatalf("after +grep = %q, want %q", got, want)
	}

	// Removing tools from the setting does not disable them.
	writeReloadSettings(t, settingsPath, `{"defaultTools":["-read"]}`)
	session.Session.Reload()
	if got, want := active(session.Session), []string{"edit", "grep", "read", "write"}; !slices.Equal(got, want) {
		t.Fatalf("after -read = %q, want %q", got, want)
	}

	// Explicit --tools keeps overriding the setting.
	allowlisted, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings, Tools: []ToolName{"read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeReloadSettings(t, settingsPath, `{"defaultTools":["+grep"]}`)
	allowlisted.Session.Reload()
	if got, want := allowlisted.Session.ActiveToolNames(), []string{"read"}; !slices.Equal(got, want) {
		t.Fatalf("--tools after reload = %q, want %q", got, want)
	}

	// --no-tools keeps overriding too.
	builtinless, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings, NoTools: "builtin",
	})
	if err != nil {
		t.Fatal(err)
	}
	builtinless.Session.Reload()
	if got := builtinless.Session.ActiveToolNames(); len(got) != 0 {
		t.Fatalf("--no-tools after reload = %v", got)
	}

	// CLI exclusions apply to newly added names as well.
	excluded, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings, ExcludeTools: []ToolName{"grep"},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeReloadSettings(t, settingsPath, `{"defaultTools":["+grep"]}`)
	excluded.Session.Reload()
	if got, want := active(excluded.Session), []string{"bash", "edit", "get_goal", "read", "set_goal", "write"}; !slices.Equal(got, want) {
		t.Fatalf("excluded after reload = %q, want %q", got, want)
	}
}

// agentDirForSettings gives the settings manager a clean global scope. It is the
// test's own temp dir, so the suite stops leaving one empty /tmp/pi-agent-dir*
// behind per call (492 of them had accumulated).
func agentDirForSettings(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// A reload that activates new defaultTools reads and sets the active set in
// one step: MCP tools attached while it runs stay active. Upstream reload and
// the MCP registry refresh share one event loop (agent-session.ts, pi v1.5.2
// b4afdddf).
func TestReloadKeepsToolsAttachedWhileItRuns(t *testing.T) {
	tempAgentDir(t)
	runtime := testSessionRuntime(t)
	settings, settingsPath := newReloadSettings(t)
	session, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeReloadSettings(t, settingsPath, `{"defaultTools":["+grep"]}`)
	const attaches = 40
	var group sync.WaitGroup
	group.Go(func() {
		for range 20 {
			session.Session.Reload()
		}
	})
	group.Go(func() {
		var tools []agent.AgentTool
		for index := range attaches {
			tools = append(tools, testTool(fmt.Sprintf("mcp__srv__t%d", index)))
			session.Session.AttachExtraTools(append([]agent.AgentTool{}, tools...))
		}
	})
	group.Wait()
	active := 0
	for _, name := range session.Session.ActiveToolNames() {
		if strings.HasPrefix(name, "mcp__") {
			active++
		}
	}
	if active != attaches {
		t.Fatalf("%d of %d attached MCP tools are active after the reloads", active, attaches)
	}
}

func TestFilterImageBlocksMatchesTheReferencePlaceholderRule(t *testing.T) {
	// Reference: pi v1.10.0 23b38e60d core/sdk.ts convertToLlmWithBlockImages.
	// Every image maps to the placeholder and then a filter drops any placeholder
	// whose preceding mapped entry is also that placeholder, whether the entry
	// came from an image or was already in the content.
	const p = "PH"
	img := ai.ImageContent{Data: "x", MimeType: "image/png"}
	tx := func(s string) ai.TextContent { return ai.TextContent{Text: s} }
	seqs := [][]ai.Content{
		{},
		{img},
		{img, img},
		{tx("a"), img, tx("b"), img},
		{tx(p), img},
		{tx(p), tx(p), img},
		{img, tx(p), img},
		{img, tx(p)},
		{tx("a"), tx(p), img},
		{tx(p)},
		{img, tx("a"), img, img, tx("b")},
	}
	want := [][]string{
		{},
		{"text:" + p},
		{"text:" + p},
		{"text:a", "text:" + p, "text:b", "text:" + p},
		{"text:" + p},
		{"text:" + p},
		{"text:" + p},
		{"text:" + p},
		{"text:a", "text:" + p},
		{"text:" + p},
		// Consecutive images share ONE placeholder: the state stays true.
		{"text:" + p, "text:a", "text:" + p, "text:b"},
	}
	if len(seqs) != len(want) {
		t.Fatalf("%d sequences, %d expectations", len(seqs), len(want))
	}
	for i, seq := range seqs {
		if got := projectForZZ(filterImageBlocks(seq, p)); !slices.Equal(got, want[i]) {
			t.Errorf("seq %d: %q, want %q", i, got, want[i])
		}
	}
}

func projectForZZ(blocks []ai.Content) []string {
	out := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch v := b.(type) {
		case ai.TextContent:
			out = append(out, "text:"+v.Text)
		case ai.ImageContent:
			out = append(out, "image")
		}
	}
	return out
}

// TestCreateAgentSessionKeepsAStoredEmptyThinkingLevel covers the restore arm's
// selector: the reference picks by `hasThinkingEntry` alone and assigns
// existingSession.thinkingLevel as stored (core/sdk.ts), so an unrecognisable value
// (here "") is not replaced by the global default. It reaches clampThinkingLevel,
// which resolves it to the model's first supported level; reading the stored value
// to decide made an empty level look absent (D727).
func TestCreateAgentSessionKeepsAStoredEmptyThinkingLevel(t *testing.T) {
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
	settings.SetDefaultModel("claude-sonnet-4-5")
	settings.SetDefaultThinkingLevel("low")

	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	m := runtime.GetModel("anthropic", "claude-sonnet-4-5")
	if m == nil {
		t.Skip("catalog model unavailable")
	}
	manager.AppendModelChange("anthropic", m.ID)
	manager.AppendThinkingLevelChange("")

	session, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), ModelRuntime: runtime, SettingsManager: settings, SessionManager: manager,
	})
	if err != nil {
		t.Fatal(err)
	}
	levels := ai.GetSupportedThinkingLevels(m)
	got := session.Session.ThinkingLevel()
	if len(levels) == 0 {
		t.Skipf("catalog model %s supports no thinking levels", m.ID)
	}
	// The global default (low) differs from the clamped first level (off), so
	// substituting the default is visible as low.
	if got != levels[0] {
		t.Fatalf("thinking level = %q, want the clamped stored level %q (not the global default low)", got, levels[0])
	}
}

// pi v1.10.0 23b38e60d core/sdk.ts resolves a provided agentDir with
// resolvePath before using it for auth/models, settings, session dir and
// resource loading.
func TestCreateAgentSessionResolvesRelativeAgentDir(t *testing.T) {
	tempAgentDir(t)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	base := CanonicalizePath(cwd)
	relative, err := filepath.Rel(base, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runtime := testSessionRuntime(t)
	settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	created, err := CreateAgentSession(ctxpkg.Background(), &CreateAgentSessionOptions{
		Cwd: t.TempDir(), AgentDir: relative, ModelRuntime: runtime, SettingsManager: settings,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 1000, MaxTokens: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer created.Session.Dispose()
	want := ResolvePath(relative, base, PathInputOptions{})
	if created.Session.agentDir != want {
		t.Fatalf("agentDir = %q, want resolved %q", created.Session.agentDir, want)
	}
}

// Reference: pi v1.10.0 23b38e60d core/sdk.ts convertToLlmWithBlockImages
// checks block.type === "image"/"text"; Go callers can hold pointer content
// blocks in user and tool-result messages.
func TestBlockImageConversionAcceptsPointerBlocks(t *testing.T) {
	const p = "PH"
	img := &ai.ImageContent{Data: "x", MimeType: "image/png"}
	text := &ai.TextContent{Text: "keep"}
	if !hasImageBlocks(ai.ContentList{text, img}) {
		t.Fatal("hasImageBlocks missed a pointer image")
	}
	if hasImageBlocks(ai.ContentList{text}) {
		t.Fatal("hasImageBlocks reported a pointer text as an image")
	}
	filtered := filterImageBlocks(ai.ContentList{img, img, text, img}, p)
	if len(filtered) != 3 {
		t.Fatalf("filtered has %d blocks, want placeholder, pointer text, placeholder: %#v", len(filtered), filtered)
	}
	first, ok := filtered[0].(ai.TextContent)
	if !ok || first.Text != p {
		t.Fatalf("first block = %#v, want placeholder", filtered[0])
	}
	second, ok := filtered[1].(*ai.TextContent)
	if !ok || second.Text != "keep" {
		t.Fatalf("second block = %#v, want original pointer text", filtered[1])
	}
	third, ok := filtered[2].(ai.TextContent)
	if !ok || third.Text != p {
		t.Fatalf("third block = %#v, want placeholder", filtered[2])
	}
}
