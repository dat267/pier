package coding

import (
	"bytes"
	ctxpkg "context"
	"encoding/base64"
	"image"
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

// Round 107 tests: the prompt pipeline (options, expansion, guards, streaming
// behaviors, custom message buffering, abort/waitForIdle).

// recordingStreamFn answers every prompt with a fixed assistant message.
func recordingStreamFn(t *testing.T, prompts *atomic.Int64) agent.StreamFn {
	t.Helper()
	return func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		prompts.Add(1)
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
				Content: ai.ContentList{ai.TextContent{Text: "ack"}}, StopReason: ai.StopStop,
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
		}()
		return stream
	}
}

func newPromptSession(t *testing.T, model *ai.Model, streamFn agent.StreamFn) *AgentSession {
	t.Helper()
	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Model: model, StreamFn: streamFn,
		Tools: []agent.AgentTool{testTool("read")},
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{autoCompaction: true, autoRetry: true, Settings: nil}
	return session
}

func TestPromptSendsUserMessage(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))

	var preflight []bool
	err := session.Prompt(ctxpkg.Background(), "hello", &PromptOptions{
		PreflightResult: func(ok bool) { preflight = append(preflight, ok) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 1 {
		t.Fatalf("prompts = %d", prompts.Load())
	}
	if len(preflight) != 1 || !preflight[0] {
		t.Fatalf("preflight = %v", preflight)
	}
	messages := session.Messages()
	user := firstUserMessage(messages)
	if user == nil || contentTextJoinedNoSep(user.Content) != "hello" {
		t.Fatalf("messages = %+v", messages)
	}
}

// agent-session.ts reads skill invocation files as UTF-8 before expanding them.
func TestPromptExpandsSkillWithMalformedUTF8(t *testing.T) {
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	var prompts atomic.Int64
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))
	path := filepath.Join(t.TempDir(), "SKILL.md")
	content := append([]byte("---\nname: demo\n---\n"), 0xff, 'x')
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	session.SystemPromptOptions.Skills = []Skill{{Name: "demo", FilePath: path, BaseDir: filepath.Dir(path)}}
	if err := session.Prompt(ctxpkg.Background(), "/skill:demo", nil); err != nil {
		t.Fatal(err)
	}
	user := firstUserMessage(session.Messages())
	if user == nil || !strings.Contains(contentTextJoinedNoSep(user.Content), "\uFFFDx") {
		t.Fatalf("skill invocation = %+v; want replacement-decoded body", user)
	}
}

func TestPromptExpandsSkillAndTemplate(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))

	// A skill command expands into the skill block plus args.
	skillDir := t.TempDir()
	skillPath := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("---\nname: demo\n---\n\nDo the demo thing.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session.SystemPromptOptions.Skills = []Skill{{Name: "demo", FilePath: skillPath, BaseDir: skillDir}}
	session.control.PromptTemplates = []PromptTemplate{{Name: "greet", Content: "Hello $1"}}

	if err := session.Prompt(ctxpkg.Background(), "/skill:demo extra args", nil); err != nil {
		t.Fatal(err)
	}
	messages := session.Messages()
	user := firstUserMessage(messages)
	if user == nil {
		t.Fatalf("no user message: %+v", messages)
	}
	text := contentTextJoinedNoSep(user.Content)
	if !strings.Contains(text, `<skill name="demo"`) || !strings.Contains(text, "Do the demo thing.") ||
		!strings.Contains(text, "extra args") {
		t.Fatalf("text = %q", text)
	}
	if strings.Contains(text, "name: demo") {
		t.Fatalf("frontmatter must be stripped: %q", text)
	}

	// An unknown skill passes through unchanged.
	if err := session.Prompt(ctxpkg.Background(), "/skill:missing args", nil); err != nil {
		t.Fatal(err)
	}
	messages = session.Messages()
	last := lastUserMessage(messages)
	if last == nil {
		t.Fatalf("no user message: %+v", messages)
	}
	if contentTextJoinedNoSep(last.Content) != "/skill:missing args" {
		t.Fatalf("text = %q", contentTextJoinedNoSep(last.Content))
	}

	// Prompt templates expand.
	if err := session.Prompt(ctxpkg.Background(), "/greet world", nil); err != nil {
		t.Fatal(err)
	}
	messages = session.Messages()
	last = lastUserMessage(messages)
	if last == nil {
		t.Fatalf("no user message: %+v", messages)
	}
	if !strings.Contains(contentTextJoinedNoSep(last.Content), "Hello world") {
		t.Fatalf("text = %q", contentTextJoin(last.Content))
	}

	// Expansion can be disabled.
	disabled := false
	if err := session.Prompt(ctxpkg.Background(), "/greet world", &PromptOptions{ExpandPromptTemplates: &disabled}); err != nil {
		t.Fatal(err)
	}
	messages = session.Messages()
	last = lastUserMessage(messages)
	if last == nil {
		t.Fatalf("no user message: %+v", messages)
	}
	if contentTextJoinedNoSep(last.Content) != "/greet world" {
		t.Fatalf("text = %q", contentTextJoinedNoSep(last.Content))
	}
}

func TestPromptModelValidation(t *testing.T) {
	var prompts atomic.Int64
	runtime := runtimeWithProviders(t, stubProvider("anthropic"))
	settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	session := newPromptSession(t, runtime.GetModel("anthropic", "anthropic-model"), recordingStreamFn(t, &prompts))
	session.control = &AgentSessionControl{ModelRuntime: runtime, Settings: settings}

	// Without auth the provider guidance message is returned.
	err := session.Prompt(ctxpkg.Background(), "hello", nil)
	if err == nil || !strings.HasPrefix(err.Error(), "No API key found for anthropic.") {
		t.Fatalf("err = %v", err)
	}
	if prompts.Load() != 0 {
		t.Fatal("no prompt expected")
	}

	// With a runtime key the prompt runs.
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "anthropic", "sk-1"); err != nil {
		t.Fatal(err)
	}
	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 1 {
		t.Fatalf("prompts = %d", prompts.Load())
	}

	// A session without a selected model reports the guidance message.
	modelless := newPromptSession(t, nil, recordingStreamFn(t, &prompts))
	modelless.Agent.SetModel(nil)
	if err := modelless.Prompt(ctxpkg.Background(), "hi", nil); err == nil ||
		!strings.Contains(err.Error(), "No model selected.") {
		t.Fatalf("err = %v", err)
	}
}

func TestPromptStreamingBehavior(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))

	// Fake an active run.
	session.prompt().mu.Lock()
	session.prompt().runActive = true
	session.prompt().mu.Unlock()

	// Without a behavior the prompt is rejected.
	var preflight []bool
	if err := session.Prompt(ctxpkg.Background(), "queued", &PromptOptions{
		PreflightResult: func(ok bool) { preflight = append(preflight, ok) },
	}); err == nil || !strings.Contains(err.Error(), "Specify streamingBehavior") {
		t.Fatalf("err = %v", err)
	}
	if len(preflight) != 1 || preflight[0] {
		t.Fatalf("preflight = %v", preflight)
	}

	// steer queues, followUp queues.
	if err := session.Prompt(ctxpkg.Background(), "steered", &PromptOptions{StreamingBehavior: "steer"}); err != nil {
		t.Fatal(err)
	}
	if err := session.Prompt(ctxpkg.Background(), "followed", &PromptOptions{StreamingBehavior: "followUp"}); err != nil {
		t.Fatal(err)
	}
	if steering := session.GetSteeringMessages(); len(steering) != 1 || steering[0] != "steered" {
		t.Fatalf("steering = %v", steering)
	}
	if followUp := session.GetFollowUpMessages(); len(followUp) != 1 || followUp[0] != "followed" {
		t.Fatalf("followUp = %v", followUp)
	}
	if prompts.Load() != 0 {
		t.Fatal("queued prompts must not run")
	}
}

func TestPromptCompactionGuard(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))
	// A compaction in flight is represented by its abort controller
	// (upstream's compactionAbortController), the single source IsCompacting
	// derives from.
	session.mu.Lock()
	session.compactionCancel = func() {}
	session.mu.Unlock()
	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err == nil ||
		!strings.Contains(err.Error(), "Cannot submit a prompt while compaction is in progress") {
		t.Fatalf("err = %v", err)
	}
	session.mu.Lock()
	session.compactionCancel = nil
	session.mu.Unlock()
}

func TestSendUserMessageAndCustomMessages(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))

	// sendUserMessage normalizes content and does not expand templates.
	if err := session.SendUserMessage(ctxpkg.Background(), "plain", ""); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != 1 {
		t.Fatalf("prompts = %d", prompts.Load())
	}
	if err := session.SendUserMessage(ctxpkg.Background(), ai.ContentList{
		ai.TextContent{Text: "with"}, ai.ImageContent{MimeType: "image/png", Data: base64.StdEncoding.EncodeToString(solidPNG(t, 20, 20))},
	}, ""); err != nil {
		t.Fatal(err)
	}
	messages := session.Messages()
	last := lastUserMessage(messages)
	if last == nil {
		t.Fatalf("no user message: %+v", messages)
	}
	// The image survives normalization; the text may carry a processing hint.
	if !strings.HasPrefix(contentTextJoinedNoSep(last.Content), "with") || len(last.Content.Blocks) != 2 {
		t.Fatalf("content = %+v", last.Content)
	}

	// A custom message with triggerTurn runs a turn; without it while idle it is
	// appended only.
	custom := &ai.CustomMessage{Role: RoleCustom, Content: []byte(`{"text":"note"}`), Timestamp: 1}
	if err := session.SendMessage(ctxpkg.Background(), custom, &SendMessageOptions{TriggerTurn: new(false)}); err != nil {
		t.Fatal(err)
	}
	entries := session.Sessions.GetEntries()
	if len(entries) == 0 || entries[len(entries)-1].Type != "custom_message" {
		t.Fatalf("entries = %+v, want a trailing custom_message", entries)
	}

	// While streaming with triggerTurn=false the message is buffered until the
	// turn ends.
	before := prompts.Load()
	session.prompt().mu.Lock()
	session.prompt().runActive = true
	session.prompt().mu.Unlock()
	buffered := &ai.CustomMessage{Role: RoleCustom, Content: []byte(`{"text":"deferred"}`), Timestamp: 2}
	if err := session.SendMessage(ctxpkg.Background(), buffered, &SendMessageOptions{TriggerTurn: new(false)}); err != nil {
		t.Fatal(err)
	}
	if prompts.Load() != before {
		t.Fatal("buffered message must not run a turn")
	}
	session.prompt().mu.Lock()
	session.prompt().runActive = false
	session.prompt().mu.Unlock()
	session.FlushPendingCustomMessages()
	entries = session.Sessions.GetEntries()
	if len(entries) == 0 || entries[len(entries)-1].Type != "custom_message" {
		t.Fatalf("entries = %+v, want a trailing custom_message", entries)
	}

	// Next-turn messages are injected with the next prompt.
	session.QueueNextTurnMessage(&ai.CustomMessage{Role: RoleCustom, Content: []byte(`{"text":"extra"}`), Timestamp: 3})
	if err := session.Prompt(ctxpkg.Background(), "after", nil); err != nil {
		t.Fatal(err)
	}
	messages = session.Messages()
	foundExtra := false
	for _, message := range messages {
		if custom, ok := message.(*ai.CustomMessage); ok && strings.Contains(string(custom.Content), "extra") {
			foundExtra = true
		}
	}
	if !foundExtra {
		t.Fatalf("next-turn message missing: %+v", messages)
	}
}

func TestAbortAndWaitForIdle(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))

	// Idle sessions return immediately.
	start := time.Now()
	if err := session.WaitForIdle(ctxpkg.Background()); err != nil {
		t.Fatal(err)
	}
	// What this guards is an idle wait that blocks until a run is released, not
	// that the check costs under 50ms: that bound raced the scheduler and flaked
	// under -race on CI.
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("idle wait took %v", elapsed)
	}

	// A fake run makes WaitForIdle block until the run is released.
	session.prompt().mu.Lock()
	session.prompt().runActive = true
	session.prompt().mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- session.WaitForIdle(ctxpkg.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("wait returned early: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	session.prompt().mu.Lock()
	session.prompt().runActive = false
	session.prompt().mu.Unlock()
	session.resolveIdleWaitIfIdle()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("wait did not resolve")
	}

	// A cancelled context releases the waiter.
	session.prompt().mu.Lock()
	session.prompt().runActive = true
	session.prompt().mu.Unlock()
	ctx, cancel := ctxpkg.WithCancel(ctxpkg.Background())
	cancel()
	if err := session.WaitForIdle(ctx); err == nil {
		t.Fatal("cancelled wait must error")
	}
	session.prompt().mu.Lock()
	session.prompt().runActive = false
	session.prompt().mu.Unlock()
	session.resolveIdleWaitIfIdle()

	// Abort clears retry state and aborts the agent.
	session.mu.Lock()
	session.retryAttempt = 3
	session.mu.Unlock()
	session.Abort(ctxpkg.Background())
	if session.IsRetrying() {
		t.Fatal("abort must clear retry")
	}
}

// Reference: pi v1.5.0 f9a26365 core/agent-session.ts _startRun flushes
// pending bash/custom messages before _emitAgentSettled clears
// _isAgentRunActive. Reporting idle first let a new prompt start while the old
// run was still appending context.
func TestRunSettlementFlushesBeforeReportingIdle(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))
	// agent_end fires while the run is still active and has no later turn_end
	// to flush this message, so it reaches the run's final settlement flush.
	session.Subscribe(func(event *SessionEvent) {
		if event.Type != SessionAgentEnd {
			return
		}
		deferred := &ai.CustomMessage{Role: RoleCustom, Content: []byte(`{"text":"deferred"}`), Timestamp: 1}
		if err := session.SendMessage(ctxpkg.Background(), deferred, &SendMessageOptions{TriggerTurn: new(false)}); err != nil {
			t.Errorf("queue deferred message: %v", err)
		}
	})

	flushed := false
	streamingDuringFlush := false
	session.Subscribe(func(event *SessionEvent) {
		if event.Type != SessionMessageStart || event.Agent == nil {
			return
		}
		custom, ok := event.Agent.Message.(*ai.CustomMessage)
		if !ok || custom.Role != RoleCustom {
			return
		}
		flushed = true
		streamingDuringFlush = session.IsStreaming()
	})

	if err := session.runAgentPrompt(ctxpkg.Background(), []ai.Message{&ai.UserMessage{Content: ai.StringOrBlocks{Text: "go"}}}); err != nil {
		t.Fatal(err)
	}
	if !flushed {
		t.Fatal("the deferred custom message was not flushed")
	}
	if !streamingDuringFlush {
		t.Fatal("the session reported idle while still flushing the settled run")
	}
	if !session.IsIdle() {
		t.Fatal("the session did not become idle after settlement")
	}
}

// Reference: pi v1.5.0 f9a26365 core/agent-session.ts _startRun's catch resets
// _isAgentRunActive, flushes pending messages and resolves idle waiters when
// preparation throws. Without that cleanup, one failing hook wedges the session
// in the streaming state.
func TestPreTurnHookPanicReleasesRun(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))
	session.SetBeforeFirstTurn(func(ctxpkg.Context) { panic("pre-turn hook exploded") })

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the pre-turn hook panic did not propagate")
			}
		}()
		_ = session.PromptText(ctxpkg.Background(), "first")
	}()

	if session.IsStreaming() {
		t.Fatal("the session remained streaming after the pre-turn hook panicked")
	}
	if !session.IsIdle() {
		t.Fatal("the session remained busy after the pre-turn hook panicked")
	}
	if err := session.PromptText(ctxpkg.Background(), "second"); err != nil {
		t.Fatalf("a later prompt was rejected after the panic: %v", err)
	}
}

// HasRunFirstTurn must report a completed first turn even when no pre-turn
// hook was installed, and a hook installed after that turn must never run
// (SetBeforeFirstTurn: "a turn that already ran never sees it").
func TestFirstTurnHookInstalledAfterATurnIsSkipped(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))
	if session.HasRunFirstTurn() {
		t.Fatal("a fresh session already claims a turn ran")
	}
	if err := session.PromptText(ctxpkg.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	if !session.HasRunFirstTurn() {
		t.Fatal("HasRunFirstTurn is false after a completed turn")
	}
	calls := 0
	session.SetBeforeFirstTurn(func(ctxpkg.Context) { calls++ })
	if err := session.PromptText(ctxpkg.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("pre-turn hook ran %d times after the first turn", calls)
	}
}

// contentTextJoin is a test helper for the joined text of content.
func contentTextJoin(content ai.StringOrBlocks) string {
	if content.String() {
		return content.Text
	}
	var parts []string
	for _, block := range content.Blocks {
		if text, ok := block.(ai.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// Upstream reads the image resize profile from `_limitsModel()`, not the selected
// model (core/agent-session.ts:771 in _afterToolCall, :2156 in
// _normalizePromptImages), so under a virtual selection the physical model that
// produced the latest response supplies `inputLimits.images.resize`. The port
// passed `s.Model()` to both, and a virtual entry carries no inputLimits, so the
// routed model's profile was silently ignored and the defaults applied instead: an
// oversized attachment the physical model would have shrunk went out full size
// (D710).
func TestPromptResizeProfileUsesThePhysicalModelForAVirtualSelection(t *testing.T) {
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		Credentials: ai.NewInMemoryCredentialStore(), DisableModelsJSON: true,
	})
	if err != nil {
		t.Fatalf("create runtime: %v", err)
	}
	virtual := &ai.Model{
		ID: "router", Name: "Router", API: VirtualModelAPI, Provider: "anthropic",
		ContextWindow: 1000, MaxTokens: 128,
	}
	session, captured := capturePromptSession(t, virtual, nil)
	session.control.ModelRuntime = runtime
	if err := runtime.SetRuntimeAPIKey(ctxpkg.Background(), "anthropic", "synthetic-key"); err != nil {
		t.Fatalf("set key: %v", err)
	}
	if err := runtime.RegisterVirtualModel(VirtualModelDefinition{
		Provider: "anthropic", ID: "router", Name: "Router",
		Route: func(ModelRouteRequest) (ModelRoute, error) {
			return ModelRoute{Model: &ai.Model{Provider: "anthropic", ID: "claude-haiku-4-5"}, ThinkingLevel: "off"}, nil
		},
	}); err != nil {
		t.Fatalf("register router: %v", err)
	}
	// Set the physical model's limits last: SetRuntimeAPIKey above rebuilds
	// the provider catalog, which would discard a mutation made before it.
	// The runtime resolves the physical model by the response's provider and
	// id, so the catalog entry is the one the latest response must name.
	physical := runtime.GetModel("anthropic", "claude-haiku-4-5")
	if physical == nil {
		t.Fatal("catalog is missing the physical model")
	}
	physical.InputLimits = &ai.ModelInputLimits{Images: &ai.ModelImageLimits{
		Resize: &ai.ModelImageResize{MaxWidth: 20, MaxHeight: 20},
	}}
	// The latest response came from the physical model.
	session.Agent.SetMessages([]ai.Message{&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: physical.Provider, Model: physical.ID,
		Timestamp: timeNowMS(), StopReason: ai.StopStop,
		Content: ai.ContentList{ai.TextContent{Text: "earlier"}},
		Usage:   ai.Usage{Input: 10, Output: 5, TotalTokens: 15},
	}})

	original := base64.StdEncoding.EncodeToString(solidPNG(t, 200, 200))
	if err := session.Prompt(ctxpkg.Background(), "look", &PromptOptions{
		Images: []ai.ImageContent{{Data: original, MimeType: "image/png"}},
	}); err != nil {
		t.Fatal(err)
	}
	_, imageBlock := firstUserContent(t, *captured)
	if imageBlock == nil {
		t.Fatal("the user message carried no image")
	}
	if imageBlock.Data == original {
		t.Fatal("the routed physical model's resize limits were not applied under a virtual selection")
	}
	raw, err := base64.StdEncoding.DecodeString(imageBlock.Data)
	if err != nil {
		t.Fatalf("normalized image is not base64: %v", err)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode normalized image: %v", err)
	}
	if config.Width > 20 || config.Height > 20 {
		t.Fatalf("normalized image is %dx%d, want at most 20x20", config.Width, config.Height)
	}
}

// pi v1.10.0 23b38e60d core/agent-session.ts queues messages with images in
// _queuedMessagesWithImages and normalizes them at delivery (message_start)
// with _normalizeQueuedMessageImages, adding the resize hints to the text and
// replacing the images in place before listeners and persistence see them.
func TestQueuedUserImagesNormalizeAtDelivery(t *testing.T) {
	model := &ai.Model{
		ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192,
		InputLimits: &ai.ModelInputLimits{Images: &ai.ModelImageLimits{
			Resize: &ai.ModelImageResize{MaxWidth: 20, MaxHeight: 20},
		}},
	}
	session := newPromptSession(t, model, stubStreamFn)
	original := base64.StdEncoding.EncodeToString(solidPNG(t, 200, 200))
	message := queuedUserMessage("look", []ai.ImageContent{{Data: original, MimeType: "image/png"}})
	session.Steer(message)
	session.handleAgentEvent(&agent.AgentEvent{Type: agent.MessageStart, Message: message})
	if steering := session.GetSteeringMessages(); len(steering) != 0 {
		t.Fatalf("steering queue = %v, want delivered message removed", steering)
	}
	user := message
	if len(user.Content.Blocks) != 2 {
		t.Fatalf("content blocks = %+v, want text and normalized image", user.Content.Blocks)
	}
	text, ok := user.Content.Blocks[0].(ai.TextContent)
	if !ok || !strings.HasPrefix(text.Text, "look\n\n[Image: original 200x200, displayed at 20x20") {
		t.Fatalf("queued text = %#v, want resize hint appended", user.Content.Blocks[0])
	}
	image, ok := user.Content.Blocks[1].(ai.ImageContent)
	if !ok || image.Data == original {
		t.Fatalf("queued image was not normalized: %#v", user.Content.Blocks[1])
	}
	session.Agent.ClearAllQueues()
}

// firstUserMessage returns the first user message in a transcript.
func firstUserMessage(messages []ai.Message) *ai.UserMessage {
	for _, message := range messages {
		if user, ok := message.(*ai.UserMessage); ok {
			return user
		}
	}
	return nil
}

// lastUserMessage returns the most recent user message in a transcript.
func lastUserMessage(messages []ai.Message) *ai.UserMessage {
	for _, message := range slices.Backward(messages) {
		if user, ok := message.(*ai.UserMessage); ok {
			return user
		}
	}
	return nil
}

// TestQueueWhileRunningQueuesSteeringIntoAnActiveRun covers the report that a
// message typed while auto-compaction ran reached the model only after the turn
// ended. The flush that releases the compaction queue posts its send to a work
// goroutine, so the enqueue lost the race to the agent loop's steering poll for
// the very boundary the message was queued for, and the leftover steering started
// a run of its own. QueueWhileRunning does the queueing half of Prompt under the
// run lock, so the UI loop can call it before that poll (D860).
func TestQueueWhileRunningQueuesSteeringIntoAnActiveRun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	manager, dir := newTestSession(t)

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseTurn := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseTurn)
	streaming := make(chan struct{}, 1)
	var first sync.Once
	StreamFn := func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			// Hold the first turn open so the session has an active run to queue
			// into, the way a run does while auto-compaction is preparing it. Later
			// turns (the steering and follow-up ones) pass straight through: a
			// second send on this buffered channel would block the run they belong
			// to and the test would wait for a prompt that never returns.
			first.Do(func() {
				streaming <- struct{}{}
				<-release
			})
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: &ai.AssistantMessage{
				API: model.API, Provider: model.Provider, Model: model.ID, StopReason: ai.StopStop,
				Content: ai.ContentList{ai.TextContent{Text: "ack"}},
			}})
		}()
		return stream
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: StreamFn, ConvertToLlm: ConvertToLlm,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools: []agent.AgentTool{testTool("read")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	prompted := make(chan error, 1)
	go func() { prompted <- session.Prompt(ctxpkg.Background(), "start", nil) }()
	select {
	case <-streaming:
	case <-time.After(5 * time.Second):
		t.Fatal("the first turn never started streaming")
	}

	if !session.QueueWhileRunning("steer now", false) {
		releaseTurn()
		t.Fatal("QueueWhileRunning reported no active run while one was streaming")
	}
	if got, want := session.GetSteeringMessages(), []string{"steer now"}; !slices.Equal(got, want) {
		releaseTurn()
		t.Fatalf("steering queue = %v, want %v", got, want)
	}
	if session.QueueWhileRunning("after", true) != true {
		releaseTurn()
		t.Fatal("QueueWhileRunning refused a follow-up while the run was active")
	}
	if got, want := session.GetFollowUpMessages(), []string{"after"}; !slices.Equal(got, want) {
		releaseTurn()
		t.Fatalf("follow-up queue = %v, want %v", got, want)
	}
	releaseTurn()
	select {
	case err := <-prompted:
		if err != nil {
			t.Fatalf("prompt: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the prompt did not return after releasing the first turn")
	}
}

// TestQueueWhileRunningReportsNoActiveRun pins the other half: an idle session
// takes nothing, so its caller starts a run instead of dropping the message.
func TestQueueWhileRunningReportsNoActiveRun(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools: []agent.AgentTool{testTool("read")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	if session.QueueWhileRunning("too early", false) {
		t.Fatal("an idle session reported that a run took the message")
	}
	if got := session.GetSteeringMessages(); len(got) != 0 {
		t.Fatalf("steering queue = %v, want it untouched", got)
	}
}

// pi v1.10.0 9a71cb569 (core/agent-session.ts _promptModel and
// _preparePromptAndToolLoadout): the model section follows the model the next
// request goes to, so a switch sends a patch of that section.
func TestSystemPromptNamesTheRequestModel(t *testing.T) {
	var prompts atomic.Int64
	model := &ai.Model{
		ID: "qwen/qwen4-35b-a3b", Name: "Qwen4 35B A3B", Provider: "openrouter",
		API: ai.APIAnthropicMessages, ContextWindow: 100000, MaxTokens: 8192,
	}
	session := newPromptSession(t, model, recordingStreamFn(t, &prompts))
	defer session.Dispose()
	if prompt := session.SystemPrompt(); !strings.Contains(prompt, "You are powered by the model Qwen4 35B A3B (id: qwen/qwen4-35b-a3b, provider: openrouter).") {
		t.Fatalf("prompt does not name the model:\n%s", prompt)
	}

	next := &ai.Model{
		ID: "next-model", Name: "Next Model", Provider: "anthropic",
		API: ai.APIAnthropicMessages, ContextWindow: 100000, MaxTokens: 8192,
	}
	session.Agent.SetModel(next)
	if prompt := session.SystemPrompt(); !strings.Contains(prompt, "You are powered by the model Next Model (id: next-model, provider: anthropic).") {
		t.Fatalf("prompt does not follow the switch:\n%s", prompt)
	}
	message := session.preparePromptAndToolLoadout()
	if message == nil {
		t.Fatal("no prompt patch after the model switch")
	}
	section := message.Sections["model"]
	if section == nil || !strings.Contains(*section, "Next Model") {
		t.Fatalf("model section = %v", section)
	}
}

// Reference: pi v1.10.0 23b38e60d core/agent-session.ts user content checks
// and _normalizeQueuedMessageImages read block.type; Go callers can hold
// pointer image and text blocks in a queued user message.
func TestQueuedPointerImageMessageNormalizesAtDelivery(t *testing.T) {
	model := &ai.Model{
		ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192,
		InputLimits: &ai.ModelInputLimits{Images: &ai.ModelImageLimits{
			Resize: &ai.ModelImageResize{MaxWidth: 20, MaxHeight: 20},
		}},
	}
	session := newPromptSession(t, model, stubStreamFn)
	original := base64.StdEncoding.EncodeToString(solidPNG(t, 200, 200))
	message := queuedUserMessage("", nil)
	message.Content.Blocks = ai.ContentList{
		&ai.TextContent{Text: "look"},
		&ai.ImageContent{Data: original, MimeType: "image/png"},
	}
	session.Steer(message)
	session.handleAgentEvent(&agent.AgentEvent{Type: agent.MessageStart, Message: message})
	if len(message.Content.Blocks) != 2 {
		t.Fatalf("content blocks = %+v, want text and normalized image", message.Content.Blocks)
	}
	text, ok := message.Content.Blocks[0].(ai.TextContent)
	if !ok || !strings.HasPrefix(text.Text, "look\n\n[Image: original 200x200, displayed at 20x20") {
		t.Fatalf("queued text = %#v, want resize hint appended", message.Content.Blocks[0])
	}
	image, ok := message.Content.Blocks[1].(ai.ImageContent)
	if !ok || image.Data == original {
		t.Fatalf("queued image was not normalized: %#v", message.Content.Blocks[1])
	}
	session.Agent.ClearAllQueues()
}
