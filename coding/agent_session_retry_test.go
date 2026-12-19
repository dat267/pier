package coding

import (
	ctxpkg "context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Round 108 tests: the auto-retry loop, post-run continuation, and the
// context-overflow exclusion.

// erroringStreamFn fails the first failures times, then answers.
func erroringStreamFn(failures int64, errorMessage string) agent.StreamFn {
	var calls atomic.Int64
	return func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		call := calls.Add(1)
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			if call <= failures {
				message := &ai.AssistantMessage{
					API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopError, ErrorMessage: &errorMessage,
				}
				stream.Push(ai.AssistantMessageEvent{Type: ai.EventError, Reason: ai.StopError, Error: message})
				return
			}
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
				Content: ai.ContentList{ai.TextContent{Text: "recovered"}}, StopReason: ai.StopStop,
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
		}()
		return stream
	}
}

func retrySession(t *testing.T, policy *ai.RetryPolicy, streamFn agent.StreamFn) *AgentSession {
	t.Helper()
	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(),
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic",
			ContextWindow: 100000, MaxTokens: 8192},
		StreamFn: streamFn,
		Settings: SessionSettings{Retry: policy, Compaction: DefaultCompactionSettings},
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{autoCompaction: false, autoRetry: true}
	return session
}

func TestRetryRecoversFromTransientError(t *testing.T) {
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 3, BaseDelayMS: 1}, erroringStreamFn(1, "server overloaded"))
	events := []*SessionEvent{}
	session.Subscribe(func(event *SessionEvent) { events = append(events, event) })

	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	// The retry ran and the second attempt succeeded; a successful response
	// resets the counter and reports the successful retry.
	if session.RetryAttempt() != 0 {
		t.Fatalf("attempt = %d", session.RetryAttempt())
	}
	if text := session.GetLastAssistantText(); text != "recovered" {
		t.Fatalf("text = %q", text)
	}
	var start, success *SessionEvent
	for _, event := range events {
		switch {
		case event.Type == SessionAutoRetryStart:
			start = event
		case event.Type == SessionAutoRetryEnd && event.Success:
			success = event
		}
	}
	if start == nil || start.Attempt != 1 || start.MaxAttempts != 3 || start.DelayMS <= 0 ||
		start.ErrorMessage != "server overloaded" {
		t.Fatalf("start = %+v", start)
	}
	if success == nil || success.Attempt != 1 {
		t.Fatalf("success = %+v", success)
	}
	// The error assistant message is removed from agent state but kept in the
	// session history.
	stateMessages := session.Messages()
	for _, message := range stateMessages {
		if assistant, ok := message.(*ai.AssistantMessage); ok && assistant.StopReason == ai.StopError {
			t.Fatalf("error message must be dropped from state: %+v", assistant)
		}
	}
	sessionEntries := session.Sessions.GetEntries()
	foundError := false
	for _, entry := range sessionEntries {
		if entry.Type == "message" && strings.Contains(string(entry.Message), "server overloaded") {
			foundError = true
		}
	}
	if !foundError {
		t.Fatal("the error message must stay in session history")
	}
}

func TestRetryExhaustion(t *testing.T) {
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 1, BaseDelayMS: 1}, erroringStreamFn(10, "still overloaded"))
	events := []*SessionEvent{}
	session.Subscribe(func(event *SessionEvent) { events = append(events, event) })

	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	var ends []*SessionEvent
	for _, event := range events {
		if event.Type == SessionAutoRetryEnd {
			ends = append(ends, event)
		}
	}
	if len(ends) != 1 || ends[0].Success || ends[0].Attempt != 1 || ends[0].ErrorMessage != "still overloaded" {
		t.Fatalf("ends = %+v", ends)
	}
	if session.RetryAttempt() != 0 {
		t.Fatalf("attempt = %d", session.RetryAttempt())
	}
}

func TestRetryDisabled(t *testing.T) {
	session := retrySession(t, &ai.RetryPolicy{Enabled: false, MaxRetries: 3, BaseDelayMS: 1}, erroringStreamFn(1, "overloaded"))
	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	if session.RetryAttempt() != 0 {
		t.Fatalf("attempt = %d", session.RetryAttempt())
	}
	if text := session.GetLastAssistantText(); text != "" {
		t.Fatalf("text = %q", text)
	}
}

func TestContextOverflowIsNotRetried(t *testing.T) {
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 1000, MaxTokens: 100}
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 3, BaseDelayMS: 1}, erroringStreamFn(1, "overloaded"))
	session.Agent.SetModel(model)

	// A context-length error is not retryable.
	overflow := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		StopReason: ai.StopError, ErrorMessage: new("This model's maximum context length is 4096 tokens"),
	}
	if session.IsRetryableError(overflow) {
		t.Fatal("context length errors must not be retried")
	}
	// A length stop reason is an overflow too.
	length := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m", StopReason: ai.StopLength,
	}
	if session.IsRetryableError(length) {
		t.Fatal("length stops must not be retried")
	}
	// Usage beyond the context window is an overflow as well.
	overUsage := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		StopReason: ai.StopError, ErrorMessage: new("bad request"),
		Usage: ai.Usage{Input: 2000, TotalTokens: 2000},
	}
	if session.IsRetryableError(overUsage) {
		t.Fatal("usage beyond the window must not be retried")
	}
	// A transient error is retryable.
	transient := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		StopReason: ai.StopError, ErrorMessage: new("overloaded_error"),
	}
	if !session.IsRetryableError(transient) {
		t.Fatal("overloaded errors must be retried")
	}
	if session.IsRetryableError(nil) {
		t.Fatal("nil is not retryable")
	}
}

func TestAbortRetry(t *testing.T) {
	// A long backoff makes the retry abortable.
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 3, BaseDelayMS: 5000}, erroringStreamFn(10, "overloaded"))
	events := []*SessionEvent{}
	session.Subscribe(func(event *SessionEvent) { events = append(events, event) })

	done := make(chan error, 1)
	go func() { done <- session.Prompt(ctxpkg.Background(), "hello", nil) }()

	// Wait for the retry to be scheduled, then abort it.
	deadline := time.Now().Add(2 * time.Second)
	for !session.IsRetrying() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !session.IsRetrying() {
		t.Fatal("retry did not start")
	}
	session.AbortRetry()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("abort did not release the retry")
	}
	var cancelled *SessionEvent
	for _, event := range events {
		if event.Type == SessionAutoRetryEnd && event.ErrorMessage == "Retry cancelled" {
			cancelled = event
		}
	}
	if cancelled == nil || cancelled.Success || cancelled.Attempt != 1 {
		t.Fatalf("events = %+v", events)
	}
	if session.RetryAttempt() != 0 || session.IsRetrying() {
		t.Fatalf("attempt = %d retrying = %v", session.RetryAttempt(), session.IsRetrying())
	}
	// agent-session.ts sets _failedResponse only after _prepareRetry returns
	// true, so an aborted backoff leaves no retry failure for the next request.
	if failure := session.takeRouteFailure(); failure != nil {
		t.Fatalf("route failure = %+v, want none after canceled backoff", failure)
	}
}

func TestRetrySettingsToggle(t *testing.T) {
	dir := t.TempDir()
	// Exercise file-backed settings without sleeping the production default.
	// TestSettingsRetryDefaultsAndOverrides separately pins the 2000 ms default.
	writeFileMkdir(t, filepath.Join(dir, "settings.json"), `{"retry":{"baseDelayMs":1}}`)
	settings := NewSettingsManagerFromFiles(dir, dir, SettingsManagerCreateOptions{})
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 2, BaseDelayMS: 1}, erroringStreamFn(0, ""))
	session.control.Settings = settings

	if !session.RetryEnabled() {
		t.Fatal("retry enabled by default")
	}
	if !session.AutoRetryEnabled() {
		t.Fatal("auto retry toggle")
	}
	session.SetRetryEnabled(false)
	if session.RetryEnabled() {
		t.Fatal("retry must be disabled")
	}
	if settings.GetRetryEnabled() {
		t.Fatal("setting must be persisted")
	}
	// The settings-backed policy drives PrepareRetry.
	starts := 0
	session.Subscribe(func(event *SessionEvent) {
		if event.Type == SessionAutoRetryStart {
			starts++
			if event.DelayMS != 1 || event.MaxAttempts != 3 {
				t.Fatalf("settings-backed retry delay = %d ms, max attempts = %d; want 1 ms and 3", event.DelayMS, event.MaxAttempts)
			}
		}
	})
	session.SetRetryEnabled(true)
	message := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		StopReason: ai.StopError, ErrorMessage: new("overloaded_error"),
	}
	retry, err := session.PrepareRetry(ctxpkg.Background(), message)
	if err != nil || !retry {
		t.Fatalf("retry = %v err = %v", retry, err)
	}
	if session.RetryAttempt() != 1 || starts != 1 {
		t.Fatalf("attempt = %d retry starts = %d", session.RetryAttempt(), starts)
	}
}

func TestPostRunQueuedContinuation(t *testing.T) {
	var calls atomic.Int64
	streamFn := func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		call := calls.Add(1)
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
				Content: ai.ContentList{ai.TextContent{Text: "turn"}}, StopReason: ai.StopStop,
			}
			if call == 1 {
				// Queue a continuation from the agent_end path.
				message.Content = ai.ContentList{ai.ToolCall{ID: "t1", Name: "read", Arguments: []byte(`{}`)}}
				message.StopReason = ai.StopToolUse
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: message.StopReason, Message: message})
		}()
		return stream
	}
	session := retrySession(t, &ai.RetryPolicy{Enabled: false}, streamFn)
	session.control = &AgentSessionControl{autoCompaction: false}

	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	// The tool call ran and the follow-up turn (queued by the agent loop) ran
	// through the post-run continuation.
	if calls.Load() < 2 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func TestRetryWithNoPolicy(t *testing.T) {
	// Without control settings and without a configured policy there is nothing
	// to retry. A session always carries its collaborator block, so "no
	// settings" is an empty block, not a missing one.
	session := retrySession(t, nil, erroringStreamFn(1, "overloaded"))
	session.control = &AgentSessionControl{}
	if session.RetryEnabled() {
		t.Fatal("no policy means disabled")
	}
	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	if session.RetryAttempt() != 0 {
		t.Fatalf("attempt = %d", session.RetryAttempt())
	}
}

// Upstream _prepareRetry persists a context_edit omission for the failed
// response, so a resumed session does not replay it to the model. The port only
// dropped it from agent state, leaving the error message in the durable
// projection.
func TestRetryOmitsTheFailedAttemptFromContext(t *testing.T) {
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 3, BaseDelayMS: 1}, erroringStreamFn(1, "server overloaded"))

	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}

	edits := 0
	for _, entry := range session.Sessions.GetBranch("") {
		if entry.Type == "context_edit" {
			edits++
		}
	}
	if edits == 0 {
		t.Fatal("the retried failure was not omitted from the durable projection")
	}

	assistants := 0
	for _, message := range session.Sessions.Projection().Messages {
		if ai.RoleOf(message) == ai.RoleAssistant {
			assistants++
		}
	}
	if assistants != 1 {
		t.Fatalf("projection has %d assistant messages; want only the recovered response", assistants)
	}
}

// pi v1.4.0 core/agent-session.ts: abort retains _agentRunAbortRequested
// across _prepareRetry and _handlePostAgentRun, including listener callbacks.
func TestAbortAtRetryStartStopsRun(t *testing.T) {
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 1, BaseDelayMS: 1}, erroringStreamFn(1, "overloaded"))
	var settled *SessionEvent
	var cancelled bool
	session.Subscribe(func(event *SessionEvent) {
		if event.Type == SessionAutoRetryStart {
			session.AbortAsync()
		}
		if event.Type == SessionAutoRetryEnd && event.ErrorMessage == "Retry cancelled" {
			cancelled = true
		}
		if event.Type == SessionAgentSettled {
			settled = event
		}
	})
	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	if got := session.GetLastAssistantText(); got == "recovered" {
		t.Fatal("abort allowed another model request")
	}
	if !cancelled {
		t.Fatal("missing retry cancellation event")
	}
	if settled == nil || !settled.Aborted {
		t.Fatalf("settled = %+v", settled)
	}
	// An abort belongs to one run; a later prompt must work normally.
	if err := session.Prompt(ctxpkg.Background(), "next", nil); err != nil {
		t.Fatal(err)
	}
	if settled == nil || settled.Aborted {
		t.Fatalf("next settled = %+v", settled)
	}
	if got := session.GetLastAssistantText(); got != "recovered" {
		t.Fatalf("next text = %q", got)
	}
}

// pi v1.4.0 core/agent-session.ts: _emitAgentSettled reports the run's
// abort flag even when backoff cancellation leaves no aborted assistant.
func TestAbortDuringRetryBackoffReportsAborted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 1, BaseDelayMS: 5000}, erroringStreamFn(1, "overloaded"))
		var settled *SessionEvent
		session.Subscribe(func(event *SessionEvent) {
			if event.Type == SessionAgentSettled {
				settled = event
			}
		})
		done := make(chan error, 1)
		go func() { done <- session.Prompt(ctxpkg.Background(), "hello", nil) }()
		synctest.Wait()
		if !session.IsRetrying() {
			t.Fatal("retry did not enter backoff")
		}
		session.AbortAsync()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("abort did not release the retry backoff")
		}
		if settled == nil || !settled.Aborted {
			t.Fatalf("settled = %+v", settled)
		}
		if session.IsRetrying() || session.RetryAttempt() != 0 {
			t.Fatal("retry did not settle")
		}
	})
}

// pi v1.5.2 (b4afdddf) agent-session.ts resets the retry counter on
// `stopReason !== "error"`, so a "length" stop counts as success and emits
// auto_retry_end with success true. The overflow-recovery flag has a separate,
// stricter guard (`!== "error" && !== "length"`). The two are adjacent in the
// port and easy to conflate, so this pins them apart: a truncating retry counts
// as a successful retry.
func TestRetrySuccessAfterLengthStop(t *testing.T) {
	var calls atomic.Int64
	streamFn := func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		call := calls.Add(1)
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			if call == 1 {
				message := &ai.AssistantMessage{
					API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
					StopReason: ai.StopError, ErrorMessage: new("overloaded"),
				}
				stream.Push(ai.AssistantMessageEvent{Type: ai.EventError, Reason: ai.StopError, Error: message})
				return
			}
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: model.Provider, Model: model.ID,
				Content: ai.ContentList{ai.TextContent{Text: "truncated"}}, StopReason: ai.StopLength,
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopLength, Message: message})
		}()
		return stream
	}
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 3, BaseDelayMS: 1}, streamFn)
	var success *SessionEvent
	session.Subscribe(func(event *SessionEvent) {
		if event.Type == SessionAutoRetryEnd && event.Success {
			success = event
		}
	})
	if err := session.Prompt(ctxpkg.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	if success == nil || success.Attempt != 1 {
		t.Fatalf("a length stop after a retry must report success: %+v", success)
	}
	if session.RetryAttempt() != 0 {
		t.Fatalf("attempt = %d, want the counter reset", session.RetryAttempt())
	}
}

// pi v1.10.0 23b38e60d core/agent-session.ts:1292-1297: _willRetryAfterAgentEnd
// reports false for a run whose abort was requested, checked before the retry
// policy, so a failure the user cancelled never schedules a retry.
func TestWillRetryAfterAgentEndIgnoresAbortedRun(t *testing.T) {
	session := retrySession(t, &ai.RetryPolicy{Enabled: true, MaxRetries: 3, BaseDelayMS: 1}, erroringStreamFn(0, ""))
	errorMessage := "server overloaded"
	failed := &ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		StopReason: ai.StopError, ErrorMessage: &errorMessage,
	}
	event := &agent.AgentEvent{Type: agent.AgentEnd, Messages: []ai.Message{failed}}
	if !session.willRetryAfterAgentEnd(event) {
		t.Fatal("control: a retryable error without an abort must report a retry")
	}

	state := session.prompt()
	state.mu.Lock()
	state.abortRequested = true
	state.mu.Unlock()

	if session.willRetryAfterAgentEnd(event) {
		t.Fatal("an aborted run reported a retry")
	}
}
