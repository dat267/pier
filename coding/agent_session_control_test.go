package coding

import (
	ctxpkg "context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Round 105 tests: the AgentSession state/control surface (tools, queue modes,
// model and thinking management, auto toggles, bash state, context usage).

func testTool(name string) agent.AgentTool {
	return agent.AgentTool{
		Name: name, Description: name + " tool",
		Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(ctx ctxpkg.Context, toolCallID string, params json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			return agent.AgentToolResult{}, nil
		},
	}
}

func newControlSession(t testing.TB, model *ai.Model, settings *SettingsManager) *AgentSession {
	t.Helper()
	session, err := NewAgentSession(&SessionConfig{
		Cwd:           t.TempDir(),
		Model:         model,
		StreamFn:      stubStreamFn,
		Tools:         []agent.AgentTool{testTool("read")},
		ThinkingLevel: ai.ThinkMedium,
	})
	if err != nil {
		t.Fatal(err)
	}
	control := &AgentSessionControl{Settings: settings, Tools: map[string]AgentToolDefinition{
		"read":  {Tool: testTool("read"), PromptGuidelines: []string{"read carefully"}},
		"bash":  {Tool: testTool("bash")},
		"edit":  {Tool: testTool("edit")},
		"write": {Tool: testTool("write")},
	}}
	control.autoCompaction = true
	control.autoRetry = true
	session.control = control
	return session
}

func TestSessionToolManagement(t *testing.T) {
	session := newControlSession(t, &ai.Model{
		ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic",
		Reasoning: true, ContextWindow: 1000, MaxTokens: 100,
	}, nil)

	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read"}) {
		t.Fatalf("active = %v", names)
	}
	all := session.GetAllTools()
	if len(all) != 4 {
		t.Fatalf("all = %+v", all)
	}
	// Sorted by name.
	if all[0].Name != "bash" || all[1].Name != "edit" {
		t.Fatalf("all = %+v", all)
	}
	var read ToolInfo
	for _, entry := range all {
		if entry.Name == "read" {
			read = entry
		}
	}
	if read.Description != "read tool" || len(read.PromptGuidelines) != 1 || read.PromptGuidelines[0] != "read carefully" {
		t.Fatalf("read = %+v", read)
	}
	if session.GetToolDefinition("read") == nil {
		t.Fatal("definition missing")
	}
	if session.GetToolDefinition("missing") != nil {
		t.Fatal("unknown tool must be nil")
	}

	// Unknown names are ignored when activating.
	session.SetActiveToolsByName([]string{"bash", "missing", "edit"})
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"bash", "edit"}) {
		t.Fatalf("active = %v", names)
	}
	if session.SystemPromptOptions == nil || !slices.Equal(session.SystemPromptOptions.SelectedTools, []string{"bash", "edit"}) {
		t.Fatalf("prompt options = %+v", session.SystemPromptOptions)
	}
}

// pi v1.5.0 b9e3eef6c (#11495): the active tools are a set. Tools that stay
// active keep their order and newly active ones append, so reordering the same
// names cannot change the declared tool order or the prompt.
func TestSetActiveToolsKeepsOrderForTheSameSet(t *testing.T) {
	session := newControlSession(t, &ai.Model{
		ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 1000, MaxTokens: 100,
	}, nil)
	session.SetActiveToolsByName([]string{"read", "bash", "edit"})
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read", "bash", "edit"}) {
		t.Fatalf("active = %v", names)
	}
	session.SetActiveToolsByName([]string{"edit", "read", "bash"})
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read", "bash", "edit"}) {
		t.Fatalf("same set reordered: active = %v", names)
	}
	if session.SystemPromptOptions == nil || !slices.Equal(session.SystemPromptOptions.SelectedTools, []string{"read", "bash", "edit"}) {
		t.Fatalf("prompt tools = %+v", session.SystemPromptOptions)
	}
	// Kept tools keep their order; newly active ones append in request order.
	session.SetActiveToolsByName([]string{"write", "read"})
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read", "write"}) {
		t.Fatalf("active = %v", names)
	}
}

func TestSessionQueueModes(t *testing.T) {
	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"steeringMode":"one-at-a-time","followUpMode":"all"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := NewSettingsManagerFromFiles(dir, dir, SettingsManagerCreateOptions{})
	session := newControlSession(t, &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"}, settings)

	// Settings drive the modes on sync (change the agent's live modes directly so
	// the settings-backed setters' own persistence is exercised separately).
	session.Agent.SetSteeringMode(QueueModeAll)
	session.Agent.SetFollowUpMode(QueueModeOneAtATime)
	session.SyncQueueModesFromSettings()
	if session.SteeringMode() != QueueModeOneAtATime || session.FollowUpMode() != QueueModeAll {
		t.Fatalf("modes = %q %q", session.SteeringMode(), session.FollowUpMode())
	}

	// The public setters apply the mode and persist it, as core/agent-session.ts
	// setSteeringMode/setFollowUpMode write settingsManager.
	session.SetSteeringMode(QueueModeAll)
	session.SetFollowUpMode(QueueModeOneAtATime)
	if session.SteeringMode() != QueueModeAll || session.FollowUpMode() != QueueModeOneAtATime {
		t.Fatalf("set modes = %q %q", session.SteeringMode(), session.FollowUpMode())
	}
	if settings.GetSteeringMode() != QueueModeAll || settings.GetFollowUpMode() != QueueModeOneAtATime {
		t.Fatalf("persisted modes = %q %q", settings.GetSteeringMode(), settings.GetFollowUpMode())
	}

	// Queueing records the texts and clearing reports them.
	session.Steer(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "steer one"}})
	session.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "follow one"}})
	if session.PendingMessageCount() != 2 {
		t.Fatalf("pending = %d", session.PendingMessageCount())
	}
	if steering := session.GetSteeringMessages(); len(steering) != 1 || steering[0] != "steer one" {
		t.Fatalf("steering = %v", steering)
	}
	if followUp := session.GetFollowUpMessages(); len(followUp) != 1 || followUp[0] != "follow one" {
		t.Fatalf("followUp = %v", followUp)
	}
	steering, followUp := session.ClearQueue()
	if len(steering) != 1 || len(followUp) != 1 || session.PendingMessageCount() != 0 {
		t.Fatalf("cleared = %v %v pending = %d", steering, followUp, session.PendingMessageCount())
	}
}

func TestSessionModelAndThinking(t *testing.T) {
	dir := t.TempDir()
	settings := NewSettingsManagerFromFiles(dir, dir, SettingsManagerCreateOptions{})
	model := &ai.Model{
		ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic",
		Reasoning: true, ContextWindow: 1000, MaxTokens: 100,
		ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkMax: nil},
	}
	session := newControlSession(t, model, settings)

	if !session.SupportsThinking() {
		t.Fatal("model supports thinking")
	}
	levels := session.GetAvailableThinkingLevels()
	if len(levels) == 0 {
		t.Fatal("levels must not be empty")
	}
	found := false
	for _, level := range levels {
		if level == ai.ThinkOff {
			found = true
		}
	}
	if !found {
		t.Fatalf("levels = %v", levels)
	}

	// Setting a supported level records a thinking-level change entry.
	session.SetThinkingLevel(ai.ThinkHigh, ModelMutationOptions{})
	if session.ThinkingLevel() != ai.ThinkHigh {
		t.Fatalf("level = %q", session.ThinkingLevel())
	}
	entries := session.Sessions.GetEntries()
	last := lastEntry(t, entries)
	if last.Type != "thinking_level_change" || last.ThinkingLevel != ai.ThinkHigh {
		t.Fatalf("last entry = %+v", last)
	}

	// Setting the same level again appends nothing.
	countBefore := len(entries)
	session.SetThinkingLevel(ai.ThinkHigh, ModelMutationOptions{})
	if len(session.Sessions.GetEntries()) != countBefore {
		t.Fatal("unchanged level must not append")
	}

	// A level the model does not support is clamped.
	session.SetThinkingLevel(ai.ThinkMax, ModelMutationOptions{})
	if session.ThinkingLevel() == ai.ThinkMax {
		t.Fatalf("level = %q (must be clamped)", session.ThinkingLevel())
	}

	// Persistence writes the requested level and model defaults.
	session.SetThinkingLevel(ai.ThinkLow, ModelMutationOptions{Persist: true})
	if got := settings.GetDefaultThinkingLevel(); got == nil || *got != ai.ThinkLow {
		t.Fatalf("default level = %v", got)
	}
	if err := session.SetModel(ctxpkg.Background(), model, ModelMutationOptions{Persist: true}); err != nil {
		t.Fatal(err)
	}
	provider := settings.GetDefaultProvider()
	modelID := settings.GetDefaultModel()
	if provider == nil || modelID == nil || *modelID == "" || *provider == "" {
		t.Fatalf("default model = %v/%v", provider, modelID)
	}

	// Cycling advances through the levels.
	next, ok := session.CycleThinkingLevel(ModelMutationOptions{})
	if !ok {
		t.Fatal("cycle must succeed")
	}
	if next != session.ThinkingLevel() {
		t.Fatalf("next = %q level = %q", next, session.ThinkingLevel())
	}

	// A model without reasoning does not cycle.
	session.Agent.SetModel(&ai.Model{ID: "plain", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100, MaxTokens: 10})
	if session.SupportsThinking() {
		t.Fatal("plain model must not support thinking")
	}
	if _, ok := session.CycleThinkingLevel(ModelMutationOptions{}); ok {
		t.Fatal("cycle must fail without thinking")
	}
	// A non-reasoning model supports only "off" (upstream clamps to it).
	if levels := session.GetAvailableThinkingLevels(); len(levels) != 1 || levels[0] != ai.ThinkOff {
		t.Fatalf("levels = %v", levels)
	}
	// A nil model falls back to every level.
	session.Agent.SetModel(nil)
	if levels := session.GetAvailableThinkingLevels(); len(levels) != len(ThinkingLevelOptions) {
		t.Fatalf("levels = %v", levels)
	}
	if session.SupportsThinking() {
		t.Fatal("nil model must not support thinking")
	}
}

// Saving a model persists the default model but must not rewrite the global
// thinking default (upstream setModel calls setThinkingLevel with no options;
// agent-session.ts:2131 "Model persistence does not implicitly rewrite the
// global thinking default"). The target's own override still applies to the
// session level.
func TestSessionModelSaveDoesNotPersistThinkingLevel(t *testing.T) {
	dir := t.TempDir()
	settings := NewSettingsManagerFromFiles(dir, dir, SettingsManagerCreateOptions{})
	settings.SetDefaultThinkingLevel(ai.ThinkHigh)
	settings.SetModelThinkingLevel("anthropic", "m", ai.ThinkLow)

	model := &ai.Model{
		ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic",
		Reasoning: true, ContextWindow: 1000, MaxTokens: 100,
		ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkMax: nil},
	}
	session := newControlSession(t, model, settings)
	session.SetThinkingLevel(ai.ThinkHigh, ModelMutationOptions{})

	if err := session.SetModel(ctxpkg.Background(), model, ModelMutationOptions{Persist: true}); err != nil {
		t.Fatal(err)
	}
	// The model default is persisted (upstream behavior, unchanged).
	if got := settings.GetDefaultModel(); got == nil || *got != "m" {
		t.Fatalf("default model = %v", got)
	}
	if got := settings.GetDefaultProvider(); got == nil || *got != "anthropic" {
		t.Fatalf("default provider = %v", got)
	}
	// The per-model override still applies to the session.
	if session.ThinkingLevel() != ai.ThinkLow {
		t.Fatalf("session level = %q", session.ThinkingLevel())
	}
	// But saving a model leaves the global default alone.
	if got := settings.GetDefaultThinkingLevel(); got == nil || *got != ai.ThinkHigh {
		t.Fatalf("default thinking level = %v (must stay %q)", got, ai.ThinkHigh)
	}
}

func TestSessionModelCycleDoesNotPersistThinkingLevel(t *testing.T) {
	runtime := runtimeWithProviders(t, stubProvider("anthropic"), stubProvider("beta"))
	settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	settings.SetDefaultThinkingLevel(ai.ThinkHigh)
	// Whichever model comes next carries a differing per-model override, so the
	// resolved level for the switch is "low".
	settings.SetModelThinkingLevel("anthropic", "anthropic-model", ai.ThinkLow)
	settings.SetModelThinkingLevel("beta", "beta-model", ai.ThinkLow)

	session := newControlSession(t, runtime.GetModel("anthropic", "anthropic-model"), settings)
	session.control.ModelRuntime = runtime
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "anthropic", "sk-1"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "beta", "sk-2"); err != nil {
		t.Fatal(err)
	}

	result, err := session.CycleModel(ctxpkg.Background(), "forward", ModelMutationOptions{Persist: true})
	if err != nil || result == nil {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if got := settings.GetDefaultThinkingLevel(); got == nil || *got != ai.ThinkHigh {
		t.Fatalf("default thinking level = %v (must stay %q)", got, ai.ThinkHigh)
	}
}

func TestSessionModelSwitchAuth(t *testing.T) {
	base := stubProvider("anthropic")
	runtime := runtimeWithProviders(t, base)
	settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	session := newControlSession(t, &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"}, settings)
	session.control.ModelRuntime = runtime

	// Without configured auth the switch is rejected.
	model := runtime.GetModel("anthropic", "anthropic-model")
	if err := session.SetModel(ctxpkg.Background(), model, ModelMutationOptions{}); err == nil ||
		err.Error() != "No API key for anthropic/anthropic-model" {
		t.Fatalf("err = %v, want the missing API key error", err)
	}
	// With a runtime key it succeeds and appends a model-change entry.
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "anthropic", "sk-1"); err != nil {
		t.Fatal(err)
	}
	if err := session.SetModel(ctxpkg.Background(), model, ModelMutationOptions{}); err != nil {
		t.Fatal(err)
	}
	if session.Model().ID != "anthropic-model" {
		t.Fatalf("model = %+v", session.Model())
	}
	entries := session.Sessions.GetEntries()
	last := lastEntry(t, entries)
	if last.Type != "model_change" && last.Type != "thinking_level_change" {
		t.Fatalf("last entry = %+v", last)
	}

	// Cycling requires at least two available models.
	if result, err := session.CycleModel(ctxpkg.Background(), "forward", ModelMutationOptions{}); err != nil || result != nil {
		t.Fatalf("result = %+v err = %v", result, err)
	}

	// With two available models cycling moves on.
	other := stubProvider("beta")
	runtime.defaults["beta"] = other
	runtime.builtins["beta"] = other
	runtime.recomposeProvider("beta")
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "beta", "sk-2"); err != nil {
		t.Fatal(err)
	}
	result, err := session.CycleModel(ctxpkg.Background(), "forward", ModelMutationOptions{})
	if err != nil || result == nil || result.IsScoped {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	first := result.Model.ID
	result, err = session.CycleModel(ctxpkg.Background(), "backward", ModelMutationOptions{})
	if err != nil || result == nil || result.Model.ID == first {
		t.Fatalf("result = %+v err = %v", result, err)
	}

	// Scoped models take precedence, and scoped thinking levels are applied.
	session.SetScopedModels([]ScopedModel{
		{Model: runtime.GetModel("anthropic", "anthropic-model")},
		{Model: runtime.GetModel("beta", "beta-model"), ThinkingLevel: ai.ThinkHigh, HasThinking: true},
	})
	if scoped := session.ScopedModels(); len(scoped) != 2 {
		t.Fatalf("scoped = %+v", scoped)
	}
	result, err = session.CycleModel(ctxpkg.Background(), "forward", ModelMutationOptions{})
	if err != nil || result == nil || !result.IsScoped {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	// Persisting a model outside the scope appends it.
	outside := &ai.Model{ID: "outside", API: ai.APIAnthropicMessages, Provider: "anthropic", Reasoning: false}
	runtime.defaults["anthropic"] = base
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "anthropic", "sk-1"); err != nil {
		t.Fatal(err)
	}
	session.addPersistedDefaultToNonEmptyScope(outside)
	if scoped := session.ScopedModels(); len(scoped) != 3 {
		t.Fatalf("scoped = %+v", scoped)
	}
}

func TestScopedModelsRevisionTracksReplacements(t *testing.T) {
	session := newControlSession(t, &ai.Model{ID: "m", Provider: "test"}, nil)
	initial := session.ScopedModelsRevision()

	session.SetScopedModels([]ScopedModel{{Model: &ai.Model{ID: "first", Provider: "test"}}})
	models, revision := session.ScopedModelsWithRevision()
	if len(models) != 1 || revision != initial+1 {
		t.Fatalf("scope snapshot = %+v at revision %d, want one model at revision %d", models, revision, initial+1)
	}
	session.SetScopedModels(nil)
	models, revision = session.ScopedModelsWithRevision()
	if len(models) != 0 || revision != initial+2 {
		t.Fatalf("scope snapshot after clear = %+v at revision %d, want empty at revision %d", models, revision, initial+2)
	}
}

// Upstream setAutoCompactionEnabled and setAutoRetryEnabled write the
// settings manager toggles, and the enabled getters read them back
// (agent-session.ts). The port kept separate control booleans, so a toggle
// never reached the settings-backed compaction/retry policy or disk.
func TestAutoTogglesUseSettingsManager(t *testing.T) {
	dir := t.TempDir()
	settings := NewSettingsManagerFromFiles(dir, dir, SettingsManagerCreateOptions{})
	session := newControlSession(t, &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192}, settings)
	if !session.AutoCompactionEnabled() || !session.AutoRetryEnabled() {
		t.Fatal("settings defaults should enable both toggles")
	}
	session.SetAutoCompactionEnabled(false)
	if settings.GetCompactionEnabled() || session.AutoCompactionEnabled() {
		t.Fatal("auto-compaction toggle did not update the settings manager")
	}
	if _, enabled := session.compactionSettings(); enabled {
		t.Fatal("compaction still enabled after disabling the setting")
	}
	session.SetAutoRetryEnabled(false)
	if settings.GetRetryEnabled() || session.AutoRetryEnabled() {
		t.Fatal("auto-retry toggle did not update the settings manager")
	}
	reloaded := NewSettingsManagerFromFiles(dir, dir, SettingsManagerCreateOptions{})
	if reloaded.GetCompactionEnabled() || reloaded.GetRetryEnabled() {
		t.Fatal("both toggles must be persisted to settings.json")
	}
	settings.SetCompactionEnabled(true)
	if !session.AutoCompactionEnabled() {
		t.Fatal("enabled getter must read the settings manager")
	}
	settings.SetRetryEnabled(true)
	if !session.AutoRetryEnabled() {
		t.Fatal("retry getter must read the settings manager")
	}
}

func TestSessionAutoTogglesAndBash(t *testing.T) {
	session := newControlSession(t, &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"}, nil)
	if !session.AutoCompactionEnabled() || !session.AutoRetryEnabled() {
		t.Fatal("toggles defaulted")
	}
	session.SetAutoCompactionEnabled(false)
	session.SetAutoRetryEnabled(false)
	if session.AutoCompactionEnabled() || session.AutoRetryEnabled() {
		t.Fatal("toggles not applied")
	}

	// Retry state: isRetrying reflects an in-flight retry sleep (upstream's
	// abort controller), while retryAttempt is the attempt counter.
	if session.IsRetrying() || session.RetryAttempt() != 0 {
		t.Fatal("no retry expected")
	}
	session.mu.Lock()
	session.retryAttempt = 2
	session.mu.Unlock()
	if session.IsRetrying() || session.RetryAttempt() != 2 {
		t.Fatalf("retry = %v %d", session.IsRetrying(), session.RetryAttempt())
	}
	session.AbortRetry()
	if session.IsRetrying() {
		t.Fatal("abort retry")
	}

	// Bash recording: a result recorded while idle lands in agent state and
	// session history as a message entry.
	exitCode := 1
	session.RecordBashResult("echo hi", BashResult{Output: "hi", ExitCode: &exitCode, Truncated: true, FullOutputPath: "/tmp/full"}, false)
	if session.HasPendingBashMessages() {
		t.Fatal("idle results are not deferred")
	}
	entries := session.Sessions.GetEntries()
	last := lastEntry(t, entries)
	if last.Type != "message" {
		t.Fatalf("entry = %+v, want a message entry", last)
	}
	lastMessages := session.Sessions.EntryMessages(&last)
	if len(lastMessages) != 1 {
		t.Fatalf("entry messages = %+v, want one bash execution message", lastMessages)
	}
	lastCustom, ok := lastMessages[0].(*ai.CustomMessage)
	if !ok || lastCustom.Role != RoleBashExecution {
		t.Fatalf("entry message = %#v, want a bashExecution custom message", lastMessages[0])
	}
	var fields BashExecutionFields
	if err := json.Unmarshal(lastCustom.Content, &fields); err != nil {
		t.Fatalf("decode bash fields %s: %v", lastCustom.Content, err)
	}
	if fields.Command != "echo hi" || fields.Output != "hi" || fields.ExitCode == nil || *fields.ExitCode != 1 ||
		!fields.Truncated || fields.FullOutputPath == nil || *fields.FullOutputPath != "/tmp/full" {
		t.Fatalf("bash fields = %+v", fields)
	}
	foundBash := false
	for _, message := range session.Messages() {
		if custom, ok := message.(*ai.CustomMessage); ok && custom.Role == RoleBashExecution {
			foundBash = true
		}
	}
	if !foundBash {
		t.Fatal("bash message missing from agent state")
	}

	// While streaming the result is deferred until the flush.
	session.prompt().mu.Lock()
	session.prompt().runActive = true
	session.prompt().mu.Unlock()
	session.RecordBashResult("echo deferred", BashResult{Output: "deferred"}, false)
	if !session.HasPendingBashMessages() {
		t.Fatal("streaming results are deferred")
	}
	session.prompt().mu.Lock()
	session.prompt().runActive = false
	session.prompt().mu.Unlock()
	session.FlushPendingBashMessages()
	if session.HasPendingBashMessages() {
		t.Fatal("flush must clear pending")
	}
	entries = session.Sessions.GetEntries()
	last = lastEntry(t, entries)
	if last.Type != "message" {
		t.Fatalf("flushed entry = %+v, want a message entry", last)
	}
	flushedMessages := session.Sessions.EntryMessages(&last)
	if len(flushedMessages) != 1 {
		t.Fatalf("flushed entry messages = %+v, want one", flushedMessages)
	}
	flushedCustom, ok := flushedMessages[0].(*ai.CustomMessage)
	if !ok || flushedCustom.Role != RoleBashExecution {
		t.Fatalf("flushed message = %#v, want a bashExecution custom message", flushedMessages[0])
	}
	var flushedFields BashExecutionFields
	if err := json.Unmarshal(flushedCustom.Content, &flushedFields); err != nil {
		t.Fatalf("decode flushed bash fields %s: %v", flushedCustom.Content, err)
	}
	if flushedFields.Command != "echo deferred" || flushedFields.Output != "deferred" {
		t.Fatalf("flushed bash fields = %+v", flushedFields)
	}
}

func TestSessionContextUsageAndStats(t *testing.T) {
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 1000, MaxTokens: 100}
	session := newControlSession(t, model, nil)

	// With no messages the estimate is zero and the percent is defined.
	usage := session.GetContextUsage()
	if usage == nil || usage.ContextWindow != 1000 || usage.Tokens == nil || usage.Percent == nil {
		t.Fatalf("usage = %+v", usage)
	}
	// Without a model there is no usage report.
	session.Agent.SetModel(nil)
	if usage := session.GetContextUsage(); usage != nil {
		t.Fatalf("usage = %+v", usage)
	}
	// Without a context window there is no report either.
	session.Agent.SetModel(&ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"})
	if usage := session.GetContextUsage(); usage != nil {
		t.Fatalf("usage = %+v", usage)
	}

	// After a compaction without post-compaction assistant usage the count is
	// unknown (upstream's null).
	session.Agent.SetModel(model)
	session.Sessions.AppendCompaction("summary", "", 42, nil, false, nil)
	if usage := session.GetContextUsage(); usage == nil || usage.Tokens != nil || usage.Percent != nil || usage.ContextWindow != 1000 {
		t.Fatalf("usage = %+v", usage)
	}

	// Stats aggregate entries.
	assistant := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "hi"}}, StopReason: ai.StopStop,
		Usage: ai.Usage{Input: 10, Output: 5, TotalTokens: 15, Cost: ai.UsageCost{Total: 0.01}},
	}
	session.Sessions.AppendMessage(assistant)
	session.Agent.SetMessages([]ai.Message{assistant})
	stats := session.GetSessionStats()
	if stats.AssistantMessages != 1 || stats.Tokens.Input != 10 || stats.Tokens.Output != 5 ||
		stats.Tokens.Total != 15 || stats.Cost != 0.01 {
		t.Fatalf("stats = %+v", stats)
	}
	if stats.SessionID == "" {
		t.Fatalf("stats = %+v", stats)
	}
	if session.GetLastAssistantText() != "hi" {
		t.Fatalf("last text = %q", session.GetLastAssistantText())
	}
	if stats.ContextUsage == nil {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestSessionNamesAndForking(t *testing.T) {
	session := newControlSession(t, &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"}, nil)
	if session.SessionName() != "" {
		t.Fatalf("name = %q", session.SessionName())
	}
	events := []*SessionEvent{}
	session.Subscribe(func(event *SessionEvent) { events = append(events, event) })
	session.SetSessionName("my session")
	if session.SessionName() != "my session" {
		t.Fatalf("name = %q", session.SessionName())
	}
	found := false
	for _, event := range events {
		if event.Type == SessionInfoChanged {
			found = true
		}
	}
	if !found {
		t.Fatalf("events = %+v", events)
	}

	// Forking lists user messages with text only.
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}})
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "  "}})
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "third"}})
	// contentText does not trim, so whitespace-only messages are still listed.
	forks := session.GetUserMessagesForForking()
	if len(forks) != 3 || forks[0].Text != "first" || forks[1].Text != "  " || forks[2].Text != "third" {
		t.Fatalf("forks = %+v", forks)
	}
	if forks[0].EntryID == "" {
		t.Fatalf("forks = %+v", forks)
	}

	// Dispose clears listeners and aborts.
	session.Dispose()
	if !session.isDisposed() {
		t.Fatal("dispose must mark the control block")
	}
	session.emit(&SessionEvent{Type: SessionQueueUpdate})
	if len(events) != 1 {
		t.Fatalf("events after dispose = %+v", events)
	}
}

func TestSessionDefaultsWithoutControl(t *testing.T) {
	// A session built without the optional control block degrades gracefully.
	session, err := NewAgentSession(&SessionConfig{
		Cwd:      t.TempDir(),
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	if session.IsCompacting() || session.AutoCompactionEnabled() || session.AutoRetryEnabled() {
		t.Fatal("no control block means no toggles")
	}
	if tools := session.GetAllTools(); len(tools) != 0 {
		t.Fatalf("tools = %+v", tools)
	}
	if session.GetToolDefinition("read") != nil {
		t.Fatal("no definitions without a registry")
	}
	session.SetActiveToolsByName([]string{"read"})
	session.RecordBashResult("cmd", BashResult{}, false)
	session.AbortBash()
	if session.HasPendingBashMessages() || session.IsBashRunning() {
		t.Fatal("no bash runs without execution")
	}
}

// stubStreamFn answers every prompt with a fixed assistant message.
func stubStreamFn(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return textReplyStream(model, "ack")
}

// textReplyStream is a stream whose only event is a done assistant message
// from model carrying text.
func textReplyStream(model *ai.Model, text string) *ai.AssistantMessageEventStream {
	stream := ai.NewAssistantMessageEventStream()
	go func() {
		stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: &ai.AssistantMessage{
			API: model.API, Provider: model.Provider, Model: model.ID, StopReason: ai.StopStop,
			Content: ai.ContentList{ai.TextContent{Text: text}},
		}})
	}()
	return stream
}

// Upstream getSessionStats returns getContextUsage(), so after a compaction
// without post-compaction assistant usage the stats carry null tokens and
// percent rather than an estimate.
// Upstream getContextUsage starts from `_limitsModel()`
// (core/agent-session.ts:4417-4420,705-707), which prefers the physical model of
// the latest response over a virtual selection, so the reported window is the one
// the request actually ran against. The port read `s.Model()` directly, so under
// a virtual selection the virtual window (often 0, or an unrelated number) was
// reported instead of the physical model's (D709).
func TestGetContextUsageUsesThePhysicalModelForAVirtualSelection(t *testing.T) {
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		Credentials: ai.NewInMemoryCredentialStore(), DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	physical := runtime.GetModel("anthropic", "claude-haiku-4-5")
	if physical == nil || physical.ContextWindow <= 0 {
		t.Fatal("catalog is missing the physical model")
	}
	// A virtual definition may omit contextWindow, which the catalog turns into 0.
	virtual := &ai.Model{
		ID: "router", Name: "Router", API: VirtualModelAPI, Provider: "anthropic",
		ContextWindow: 0, MaxTokens: 128000, Reasoning: true,
	}
	session := newControlSession(t, virtual, nil)
	session.control.ModelRuntime = runtime
	// The latest response names the physical model the router chose.
	session.Agent.SetMessages([]ai.Message{&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: physical.Provider, Model: physical.ID,
		Timestamp: timeNowMS(), StopReason: ai.StopStop,
		Content: ai.ContentList{ai.TextContent{Text: "hi"}},
		Usage:   ai.Usage{Input: 100, Output: 10, TotalTokens: 110},
	}})

	usage := session.GetContextUsage()
	if usage == nil {
		t.Fatal("a virtual selection with a routed response must report usage")
	}
	if usage.ContextWindow != physical.ContextWindow {
		t.Fatalf("ContextWindow = %d, want the physical model's %d", usage.ContextWindow, physical.ContextWindow)
	}
}

func TestSessionStatsContextUsageMatchesGetContextUsage(t *testing.T) {
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 1000, MaxTokens: 100}
	session := newControlSession(t, model, nil)
	session.Sessions.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "question"}})
	stats := session.GetSessionStats()
	if stats.ContextUsage == nil || stats.ContextUsage.Tokens == nil || stats.ContextUsage.Percent == nil {
		t.Fatalf("pre-compaction stats contextUsage = %+v", stats.ContextUsage)
	}
	session.Sessions.AppendCompaction("summary", "", 42, nil, false, nil)
	stats = session.GetSessionStats()
	if stats.ContextUsage == nil {
		t.Fatal("stats lost contextUsage")
	}
	if stats.ContextUsage.Tokens != nil || stats.ContextUsage.Percent != nil {
		t.Fatalf("post-compaction stats contextUsage = %+v; want null tokens/percent", stats.ContextUsage)
	}
	if stats.ContextUsage.ContextWindow != 1000 {
		t.Fatalf("contextWindow = %d; want 1000", stats.ContextUsage.ContextWindow)
	}
	if usage := session.GetContextUsage(); usage == nil || usage.Tokens != nil || stats.ContextUsage.ContextWindow != usage.ContextWindow {
		t.Fatalf("stats diverged from GetContextUsage: stats %+v usage %+v", stats.ContextUsage, usage)
	}
}

// D556: SessionStats.Cost is a NUMBER, so the /stats gate `stats.Cost > 0` is a
// real comparison. The reference declares the field `number` but assigns the
// UsageCost record, so its gate is `object > 0` (always false, the Cost block never
// renders) and its `stats.cost.toFixed(3)` would throw. Upstream's footer has the
// same defect one level down.
func TestSessionStatsReportCost(t *testing.T) {
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 1000, MaxTokens: 100}
	session := newControlSession(t, model, nil)
	session.Sessions.AppendMessage(&ai.AssistantMessage{
		Provider: "anthropic", Model: "m", StopReason: ai.StopStop,
		Usage: ai.Usage{Input: 10, Output: 5, Cost: ai.UsageCost{Total: 0.375}},
	})
	stats := session.GetSessionStats()
	if stats.Cost != 0.375 {
		t.Fatalf("stats.Cost = %v, want the numeric total 0.375", stats.Cost)
	}
	// The gate and the formatting both require a number, which is what the field
	// being a float64 gives. A record here would make the gate false forever.
	if stats.Cost <= 0 {
		t.Fatal("a positive cost must pass the /stats gate")
	}
	if got := ai.JSNumberToFixed(stats.Cost, 3); got != "0.375" {
		t.Fatalf("formatted cost = %q, want 0.375", got)
	}
}

// /copy skips a turn that ended without an answer: after Esc during a tool call
// or a provider error the last assistant message has no text, and the previous
// answer is what the user wants to copy. A normally-ended reply stays last even
// when empty (agent-session.ts getLastAssistantText, v1.6.0, #12119).
func TestGetLastAssistantTextSkipsUnfinishedTurns(t *testing.T) {
	build := func() *AgentSession {
		tempAgentDir(t)
		session, err := NewAgentSession(&SessionConfig{
			Cwd: t.TempDir(), Sessions: NewSessionManager(t.TempDir(), nil),
			StreamFn: stubStreamFn, Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(session.Dispose)
		return session
	}
	answer := &ai.AssistantMessage{API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "the answer"}}, StopReason: ai.StopStop}

	for _, ending := range []struct {
		name    string
		message *ai.AssistantMessage
	}{
		{"aborted tool call", &ai.AssistantMessage{API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
			Content: ai.ContentList{ai.ToolCall{ID: "c", Name: "read", Arguments: json.RawMessage(`{}`)}}, StopReason: ai.StopToolUse}},
		{"aborted empty", &ai.AssistantMessage{API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
			Content: ai.ContentList{}, StopReason: ai.StopAborted}},
		{"error empty", &ai.AssistantMessage{API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
			Content: ai.ContentList{}, StopReason: ai.StopError}},
		{"length", &ai.AssistantMessage{API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
			Content: ai.ContentList{}, StopReason: ai.StopLength}},
	} {
		t.Run(ending.name, func(t *testing.T) {
			session := build()
			session.Sessions.AppendMessage(answer)
			session.Sessions.AppendMessage(ending.message)
			session.replaceAgentMessagesFromSession()
			if got := session.GetLastAssistantText(); got != "the answer" {
				t.Fatalf("last assistant text = %q, want the previous answer", got)
			}
		})
	}

	// A reply that ended normally stays the last reply, even without text.
	session := build()
	session.Sessions.AppendMessage(answer)
	session.Sessions.AppendMessage(&ai.AssistantMessage{API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{}, StopReason: ai.StopStop})
	session.replaceAgentMessagesFromSession()
	if got := session.GetLastAssistantText(); got != "" {
		t.Fatalf("last assistant text = %q, want empty for a normally-ended empty reply", got)
	}
}

// D500: the reference builds the list from getEntries and keeps the user
// entries; an index-only load (D488) makes that hydrate the whole session, so
// pier filters on the scanned role and hydrates only the matches.
//
// Reference: pi v1.6.0 core/agent-session.ts getUserMessagesForForking builds its
// list from `this.sessionManager.getEntries()` and calls `contentText` only for
// the entries whose role is user. pier's index-only load (D488) makes
// getEntries hydrate every entry's line, so the fork selector read the whole
// session file and decoded every message just to find a handful of user turns.
func TestUserMessagesForForkingReadsOnlyUserEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	// 400 non-user messages with 8KB bodies, so a full hydration is measurable,
	// and 20 user messages among them.
	lines := []string{`{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}`}
	parent := ""
	body := strings.Repeat("x", 8000)
	var want []string
	for i := range 400 {
		id := "m" + strconv.Itoa(i)
		parentField := ""
		if parent != "" {
			parentField = `,"parentId":"` + parent + `"`
		}
		role, content := "toolResult", `[{"type":"text","text":"`+body+`"}]`
		if i%20 == 0 {
			role = "user"
			content = `"hello ` + strconv.Itoa(i) + `"`
			want = append(want, "hello "+strconv.Itoa(i))
		}
		lines = append(lines, `{"type":"message","id":"`+id+`","timestamp":"t"`+parentField+
			`,"message":{"role":"`+role+`","content":`+content+`}}`)
		parent = id
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := OpenSession(path, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	session := &AgentSession{Sessions: manager}

	forks := session.GetUserMessagesForForking()
	if len(forks) != len(want) {
		t.Fatalf("forks = %d, want %d", len(forks), len(want))
	}
	for i, fork := range forks {
		if fork.Text != want[i] {
			t.Fatalf("fork %d = %q, want %q", i, fork.Text, want[i])
		}
	}

	// A second call reads no bodies at all: the entries it ignores are never
	// hydrated. The load's background cache scan is still allocating, so drain
	// it first rather than measuring its churn.
	manager.waitForCacheSeed()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	again := session.GetUserMessagesForForking()
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 256*1024 {
		t.Fatalf("second call allocated %d bytes, want the user messages only", allocated)
	}
	if len(again) != len(want) {
		t.Fatalf("second user messages = %d, want %d", len(again), len(want))
	}
	for i, fork := range again {
		if fork.Text != want[i] {
			t.Fatalf("second fork %d = %q, want %q", i, fork.Text, want[i])
		}
	}
}

// Reference: pi v1.10.0 23b38e60d core/agent-session.ts getLastAssistantText
// checks content.type === "text" on each content block. Go callers can hold a
// *ai.TextContent in the interface slice; the value-only assertion dropped it.
func TestGetLastAssistantTextAcceptsPointerTextBlocks(t *testing.T) {
	tempAgentDir(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: NewSessionManager(t.TempDir(), nil),
		StreamFn: stubStreamFn, Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Dispose)
	session.Agent.SetMessages([]ai.Message{&ai.AssistantMessage{API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{&ai.TextContent{Text: " pointer answer "}}, StopReason: ai.StopStop}})
	if got := session.GetLastAssistantText(); got != "pointer answer" {
		t.Fatalf("last assistant text = %q, want pointer answer", got)
	}
}
