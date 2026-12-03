package providers

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Behavior tests for the faux deferred-response protocol (upstream
// providers/faux.ts). Upstream tests this surface through the Models
// registry (test/providers.test.ts), which is not yet ported; these assert
// the core's contract directly.

func fauxDeferredOpts() *ai.SimpleStreamOptions {
	return &ai.SimpleStreamOptions{Deferred: &ai.DeferredRequest{}}
}

func TestFauxDeferredReturnsHandleThenScriptedResponse(t *testing.T) {
	core := NewFauxCore(FauxOptions{})
	core.SetResponses([]FauxResponseStep{{Message: FauxAssistantMessage("final text", FauxMessageOptions{})}})
	model := core.GetModel("")

	// Submission returns a deferred message with a handle.
	submission := fauxComplete(t, core, model, ai.Context{Messages: []ai.Message{fauxUserMsg("hi", 1)}}, fauxDeferredOpts())
	if submission.StopReason != ai.StopDeferred {
		t.Fatalf("stopReason = %s; want deferred", submission.StopReason)
	}
	if submission.Deferred == nil || submission.Deferred.ID == "" {
		t.Fatalf("deferred handle missing: %+v", submission.Deferred)
	}
	if len(submission.Content) != 0 {
		t.Fatalf("deferred submission should carry no content: %v", submission.Content)
	}
	handle := submission.Deferred
	if handle.Provider != model.Provider || handle.ModelID != model.ID || handle.API != model.API {
		t.Fatalf("handle attribution = %+v", handle)
	}

	// Fetch resolves the scripted response.
	fetched := core.FetchDeferred(model, handle, nil)
	result, err := fetched.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopStop || result.Content[0].(ai.TextContent).Text != "final text" {
		t.Fatalf("fetched = %s / %v", result.StopReason, result.Content)
	}
	if core.State().DeferredFetchCount != 1 {
		t.Fatalf("deferredFetchCount = %d", core.State().DeferredFetchCount)
	}
}

func TestFauxDeferredPendingFetchesReturnHandle(t *testing.T) {
	core := NewFauxCore(FauxOptions{})
	core.SetResponses([]FauxResponseStep{{Message: FauxAssistantMessage("final", FauxMessageOptions{})}})
	model := core.GetModel("")

	// Core with pendingFetches=1: first fetch returns the handle again.
	deferredCore := NewFauxCore(func() FauxOptions {
		o := FauxOptions{}
		o.Deferred.PendingFetches = 1
		return o
	}())
	deferredCore.SetResponses([]FauxResponseStep{{Message: FauxAssistantMessage("final", FauxMessageOptions{})}})

	submission := fauxComplete(t, deferredCore, model, ai.Context{Messages: []ai.Message{fauxUserMsg("hi", 1)}}, fauxDeferredOpts())
	handle := submission.Deferred

	pending := deferredCore.FetchDeferred(model, handle, nil)
	pendingResult, err := pending.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pendingResult.StopReason != ai.StopDeferred || pendingResult.Deferred == nil || pendingResult.Deferred.ID != handle.ID {
		t.Fatalf("pending fetch = %+v", pendingResult)
	}

	final := deferredCore.FetchDeferred(model, handle, nil)
	finalResult, err := final.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if finalResult.StopReason != ai.StopStop {
		t.Fatalf("final stopReason = %s", finalResult.StopReason)
	}
}

func TestFauxDeferredUnknownAndCancelledHandles(t *testing.T) {
	core := NewFauxCore(FauxOptions{})
	core.SetResponses([]FauxResponseStep{{Message: FauxAssistantMessage("final", FauxMessageOptions{})}})
	model := core.GetModel("")

	unknown := core.FetchDeferred(model, &ai.DeferredHandle{Provider: model.Provider, ModelID: model.ID, API: model.API, ID: "nope"}, nil)
	result, err := unknown.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.StopReason != ai.StopError || *result.ErrorMessage != "Unknown faux deferred response: nope" {
		t.Fatalf("unknown = %s / %v", result.StopReason, result.ErrorMessage)
	}

	submission := fauxComplete(t, core, model, ai.Context{Messages: []ai.Message{fauxUserMsg("hi", 1)}}, fauxDeferredOpts())
	handle := submission.Deferred
	if err := core.CancelDeferred(model, handle, nil); err != nil {
		t.Fatal(err)
	}
	if len(core.State().CancelledDeferred) != 1 || core.State().CancelledDeferred[0].ID != handle.ID {
		t.Fatalf("cancelled = %+v", core.State().CancelledDeferred)
	}
	cancelled := core.FetchDeferred(model, handle, nil)
	cancelledResult, err := cancelled.Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cancelledResult.StopReason != ai.StopError || *cancelledResult.ErrorMessage != "Faux deferred response was cancelled: "+handle.ID {
		t.Fatalf("cancelled fetch = %s / %v", cancelledResult.StopReason, cancelledResult.ErrorMessage)
	}
}

func TestFauxDeferredSubmissionCarriesPollAfterMs(t *testing.T) {
	core := NewFauxCore(func() FauxOptions {
		o := FauxOptions{}
		o.Deferred.PollAfterMs = 1500
		o.Deferred.HasPollAfterMs = true
		return o
	}())
	core.SetResponses([]FauxResponseStep{{Message: FauxAssistantMessage("final", FauxMessageOptions{})}})
	model := core.GetModel("")
	submission := fauxComplete(t, core, model, ai.Context{Messages: []ai.Message{fauxUserMsg("hi", 1)}}, fauxDeferredOpts())
	if submission.Deferred == nil || submission.Deferred.PollAfterMs == nil || *submission.Deferred.PollAfterMs != 1500 {
		t.Fatalf("pollAfterMs = %+v", submission.Deferred)
	}
	// JSON key parity for the handle wire shape.
	enc, err := ai.MarshalJSON(submission.Deferred)
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(enc, &probe); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"provider", "modelId", "api", "id", "pollAfterMs"} {
		if _, ok := probe[key]; !ok {
			t.Fatalf("handle JSON missing %q: %s", key, enc)
		}
	}
}

// pi v1.7.0 (fb0fe823) providers/faux.ts `fetchDeferred` runs its body in a
// queueMicrotask, and JavaScript has one thread, so two fetches of one handle
// can never observe each other's `entry.final` write. In Go each fetch is a
// goroutine: the lazy resolve wrote entry.final under FauxCore.mu and then read
// it back outside the lock, which the race detector reports the moment two
// fetches of the same handle overlap (one resolving, one reading the field).
// The resolve also ran once per overlapping fetch, so a scripted factory step
// fired twice where the reference runs it once.
func TestFauxDeferredConcurrentFetchesResolveOnce(t *testing.T) {
	core := NewFauxCore(FauxOptions{})
	var factoryCalls atomic.Int64
	core.SetResponses([]FauxResponseStep{{Factory: func(
		_ ai.TranscriptContext, _ *ai.SimpleStreamOptions, _ *FauxProviderState, _ *ai.Model,
	) (*ai.AssistantMessage, error) {
		factoryCalls.Add(1)
		time.Sleep(2 * time.Millisecond)
		return FauxAssistantMessage("final", FauxMessageOptions{}), nil
	}}})
	model := core.GetModel("")
	submission := fauxComplete(t, core, model, ai.Context{Messages: []ai.Message{fauxUserMsg("hi", 1)}}, fauxDeferredOpts())
	handle := submission.Deferred

	const fetches = 8
	results := make([]*ai.AssistantMessage, fetches)
	var wait sync.WaitGroup
	for index := range fetches {
		wait.Add(1)
		go func() {
			defer wait.Done()
			result, err := core.FetchDeferred(model, handle, nil).Result(context.Background())
			if err != nil {
				t.Errorf("fetch %d: %v", index, err)
				return
			}
			results[index] = result
		}()
	}
	wait.Wait()
	// Every fetch gets the one resolved response.
	for index, result := range results {
		if result == nil || result.StopReason != ai.StopStop {
			t.Fatalf("fetch %d = %+v", index, result)
		}
		if len(result.Content) != 1 || result.Content[0].(ai.TextContent).Text != "final" {
			t.Fatalf("fetch %d content = %v", index, result.Content)
		}
	}
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("the factory ran %d times, want once", got)
	}
	// Upstream streams entry.final itself, so the first fetch's durationMs is
	// visible to a later fetch of the same handle; a clone per fetch must not
	// drop it.
	time.Sleep(2 * time.Millisecond)
	again, err := core.FetchDeferred(model, handle, nil).Result(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if results[0].DurationMs == nil || again.DurationMs == nil {
		t.Fatalf("durationMs = %v then %v; want both set", results[0].DurationMs, again.DurationMs)
	}
	if *again.DurationMs < 0 {
		t.Fatalf("durationMs = %d, want non-negative", *again.DurationMs)
	}
	if got := factoryCalls.Load(); got != 1 {
		t.Fatalf("the factory ran %d times after a later fetch, want once", got)
	}
}

// pi v1.7.0 (fb0fe823) providers/faux.ts wraps the whole stream and
// fetchDeferred microtask in `try { ... } catch (error) { outer.push({ type:
// "error", ... }) }` (lines 531 and 597), so a callback that throws becomes the
// stream's error event. The port ran the OnResponse hook, the scripted factory
// and the streaming loop on a bare goroutine, so the same throw panicked out of
// the goroutine and killed the test process instead of failing the response.
func TestFauxStreamRecoversAThrowingCallback(t *testing.T) {
	panicHook := func(ai.ProviderResponse, *ai.Model) { panic("hook exploded") }
	core := NewFauxCore(FauxOptions{})
	model := core.GetModel("")
	core.SetResponses([]FauxResponseStep{{Message: FauxAssistantMessage("x", FauxMessageOptions{})}})
	opts := &ai.SimpleStreamOptions{StreamOptions: ai.StreamOptions{OnResponse: panicHook}}
	result, err := core.Stream(model, ai.TranscriptContext{}, opts).Result(context.Background())
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if result.StopReason != ai.StopError || result.ErrorMessage == nil ||
		!strings.Contains(*result.ErrorMessage, "hook exploded") {
		t.Fatalf("stream result = %s / %v; want an error naming the panic", result.StopReason, result.ErrorMessage)
	}

	// The same hook on a deferred fetch.
	core2 := NewFauxCore(FauxOptions{})
	model2 := core2.GetModel("")
	core2.SetResponses([]FauxResponseStep{{Message: FauxAssistantMessage("y", FauxMessageOptions{})}})
	submission := fauxComplete(t, core2, model2, ai.Context{Messages: []ai.Message{fauxUserMsg("hi", 1)}}, fauxDeferredOpts())
	fetchOpts := &ai.SimpleStreamOptions{StreamOptions: ai.StreamOptions{OnResponse: panicHook}}
	fetched, err := core2.FetchDeferred(model2, submission.Deferred, fetchOpts).Result(context.Background())
	if err != nil {
		t.Fatalf("FetchDeferred: %v", err)
	}
	if fetched.StopReason != ai.StopError || fetched.ErrorMessage == nil ||
		!strings.Contains(*fetched.ErrorMessage, "hook exploded") {
		t.Fatalf("fetch result = %s / %v; want an error naming the panic", fetched.StopReason, fetched.ErrorMessage)
	}

	// A scripted factory that panics is the same shape.
	core3 := NewFauxCore(FauxOptions{})
	model3 := core3.GetModel("")
	core3.SetResponses([]FauxResponseStep{{Factory: func(
		ai.TranscriptContext, *ai.SimpleStreamOptions, *FauxProviderState, *ai.Model,
	) (*ai.AssistantMessage, error) {
		panic("factory exploded")
	}}})
	factoryResult, err := core3.Stream(model3, ai.TranscriptContext{}, nil).Result(context.Background())
	if err != nil {
		t.Fatalf("factory Stream: %v", err)
	}
	if factoryResult.StopReason != ai.StopError || factoryResult.ErrorMessage == nil ||
		!strings.Contains(*factoryResult.ErrorMessage, "factory exploded") {
		t.Fatalf("factory result = %s / %v", factoryResult.StopReason, factoryResult.ErrorMessage)
	}
}
