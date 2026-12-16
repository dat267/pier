package coding

import (
	ctxpkg "context"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dat267/pier/ai"
)

// Round 113 tests: the cache warmer (delay/TTL/replayability, the warm-or-stop
// economics, the safety windows, and the persisted usage).

func warmerModel() *ai.Model {
	return &ai.Model{
		ID: "m", Name: "M", API: ai.APIAnthropicMessages, Provider: "anthropic",
		Reasoning: false, ContextWindow: 100000, MaxTokens: 8192,
		Cost: ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75}},
		// A short TTL keeps the warm delay at one second for tests.
		PromptCache: ai.ModelPromptCache{ai.CacheRetentionShort: 11, ai.CacheRetentionLong: 3600},
	}
}

func TestGetCacheWarmingDelayMS(t *testing.T) {
	if delay, ok := GetCacheWarmingDelayMS(300_000); !ok || delay != 270_000 {
		t.Fatalf("delay = %d ok = %v", delay, ok)
	}
	if delay, ok := GetCacheWarmingDelayMS(11_000); !ok || delay != 1_000 {
		t.Fatalf("delay = %d ok = %v", delay, ok)
	}
	// Tiny TTLs cannot preserve the ten-second margin.
	if _, ok := GetCacheWarmingDelayMS(10_000); ok {
		t.Fatal("10s TTL must not be warmable")
	}
	if _, ok := GetCacheWarmingDelayMS(5_000); ok {
		t.Fatal("5s TTL must not be warmable")
	}
	// A TTL just above the margin keeps the capped delay.
	if delay, ok := GetCacheWarmingDelayMS(10_500); !ok || delay != 500 {
		t.Fatalf("delay = %d ok = %v", delay, ok)
	}
}

func TestGetPromptCacheTTLMs(t *testing.T) {
	model := warmerModel()
	// The retention comes from the request options, defaulting to short.
	if ttl, ok := GetPromptCacheTTLMs(model, nil); !ok || ttl != 11_000 {
		t.Fatalf("ttl = %d ok = %v", ttl, ok)
	}
	long := &ai.SimpleStreamOptions{CacheRetention: ai.CacheRetentionLong}
	if ttl, ok := GetPromptCacheTTLMs(model, long); !ok || ttl != 3_600_000 {
		t.Fatalf("ttl = %d ok = %v", ttl, ok)
	}
	// The PI_CACHE_RETENTION env selects the tier.
	t.Setenv("PI_CACHE_RETENTION", "long")
	if ttl, ok := GetPromptCacheTTLMs(model, nil); !ok || ttl != 3_600_000 {
		t.Fatalf("ttl = %d ok = %v", ttl, ok)
	}
	// Caching off disables warming.
	none := &ai.SimpleStreamOptions{CacheRetention: ai.CacheRetentionNone}
	if _, ok := GetPromptCacheTTLMs(model, none); ok {
		t.Fatal("retention none must disable warming")
	}
	// A model without cache lifetimes cannot be warmed.
	bare := &ai.Model{ID: "b", API: ai.APIAnthropicMessages, Provider: "anthropic"}
	if _, ok := GetPromptCacheTTLMs(bare, nil); ok {
		t.Fatal("missing lifetimes must disable warming")
	}
}

// The pinned core/cache-warmer.ts keeps TTL multiplication in JavaScript
// Number space and stops deadlines beyond MAX_WARMING_AGE_MS instead of
// wrapping them into a near-term warm request.
func TestCacheWarmerStopsWhenTTLMillisecondsWouldOverflow(t *testing.T) {
	model := warmerModel()
	model.PromptCache[ai.CacheRetentionShort] = 18_446_744_073_709_602
	warmer, manager, _ := newTestWarmer(t, CacheWarmingStreaming)
	defer warmer.Cancel()
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Usage: ai.Usage{Input: 1000, TotalTokens: 1000},
	})
	warmer.Start(CacheWarmRequest{Model: model}, func() bool { return true })

	status := warmer.Status()
	if status.State != "inactive" || status.Reason != "one-hour safety limit reached" {
		t.Fatalf("status = %+v, want inactive beyond the one-hour safety window", status)
	}
}

func TestIsCacheWarmingReplayable(t *testing.T) {
	// Non-Anthropic models and non-reasoning requests replay fine.
	openai := &ai.Model{ID: "o", API: ai.APIOpenAICompletions, Provider: "openai"}
	if !IsCacheWarmingReplayable(openai, &ai.SimpleStreamOptions{Reasoning: ai.ThinkHigh}) {
		t.Fatal("non-anthropic must be replayable")
	}
	model := warmerModel()
	if !IsCacheWarmingReplayable(model, nil) {
		t.Fatal("no options must be replayable")
	}
	// The API gate is what keeps a VIRTUAL model out of cache warming, which in
	// turn is why the public Models.StreamSimple never sees one (it has no virtual
	// routing, unlike the reference's streamSimple). A virtual model's API is
	// pi-virtual, so it is replayable-but-skipped further up; pin that the gate
	// refuses an Anthropic-shaped virtual selection too.
	virtual := &ai.Model{ID: "v", API: VirtualModelAPI, Provider: "anthropic"}
	if !IsCacheWarmingReplayable(virtual, &ai.SimpleStreamOptions{Reasoning: ai.ThinkHigh}) {
		t.Fatal("a non-Anthropic API id must not reach the Anthropic reasoning check")
	}
	if virtual.API == ai.APIAnthropicMessages {
		t.Fatal("VirtualModelAPI must differ from the Anthropic API id")
	}

	// Anthropic reasoning with budget-based thinking cannot replay.
	reasoning := &ai.SimpleStreamOptions{Reasoning: ai.ThinkHigh}
	if IsCacheWarmingReplayable(model, reasoning) {
		t.Fatal("budget-based thinking must not replay")
	}
	// Adaptive thinking is forced: the replay is safe.
	adaptive := warmerModel()
	adaptive.Compat = &ai.ModelCompat{AnthropicMessages: &ai.AnthropicMessagesCompat{ForceAdaptiveThinking: new(true)}}
	if !IsCacheWarmingReplayable(adaptive, reasoning) {
		t.Fatal("adaptive thinking must replay")
	}
	// "off" is a truthy reasoning level for the reference (cache-warming.ts
	// checks `!options?.reasoning`), so a budget-based model refuses the replay
	// even with thinking off.
	off := &ai.SimpleStreamOptions{Reasoning: ai.ThinkOff}
	if IsCacheWarmingReplayable(model, off) {
		t.Fatal(`the reference does not treat "off" as an absent reasoning level`)
	}
	if !IsCacheWarmingReplayable(adaptive, off) {
		t.Fatal("adaptive thinking must replay with thinking off")
	}
}

func newTestWarmer(t *testing.T, mode CacheWarmingMode) (*CacheWarmer, *SessionManager, *atomic.Int64) {
	t.Helper()
	manager := newTestSessionManager(t)
	var runs atomic.Int64
	streamFn := func(streamModel *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		runs.Add(1)
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: streamModel.Provider, Model: streamModel.ID,
				Content:       ai.ContentList{ai.TextContent{Text: "warm"}},
				StopReason:    ai.StopStop,
				Usage:         ai.Usage{Input: 1000, CacheRead: 900, Output: 1, TotalTokens: 1001, Cost: ai.UsageCost{Total: 0.0003}},
				ResponseModel: new(streamModel.ID),
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
		}()
		return stream
	}
	modeHolder := atomic.Value{}
	modeHolder.Store(mode)
	warmer := NewCacheWarmer(streamFn, manager, func() CacheWarmingMode {
		return modeHolder.Load().(CacheWarmingMode)
	})
	warmer.modeHolder = &modeHolder
	return warmer, manager, &runs
}

func TestCacheWarmerStartStopReasons(t *testing.T) {
	model := warmerModel()
	warmer, _, runs := newTestWarmer(t, CacheWarmingIdle)
	defer warmer.Cancel()

	// Waiting for the first request.
	if status := warmer.Status(); status.State != "inactive" || status.Reason != "waiting for first request" {
		t.Fatalf("status = %+v", status)
	}

	// Mode off stops immediately.
	warmer.modeHolder.Store(CacheWarmingOff)
	warmer.Start(CacheWarmRequest{Model: model}, func() bool { return true })
	if status := warmer.Status(); status.State != "inactive" || status.Reason != "cache warming disabled" {
		t.Fatalf("status = %+v", status)
	}
	warmer.modeHolder.Store(CacheWarmingIdle)

	// A model without cache lifetimes cannot be warmed.
	bare := &ai.Model{ID: "b", API: ai.APIAnthropicMessages, Provider: "anthropic"}
	warmer.Start(CacheWarmRequest{Model: bare}, func() bool { return true })
	if status := warmer.Status(); status.Reason != "cache lifetime unavailable" {
		t.Fatalf("status = %+v", status)
	}

	// Retention none is reported distinctly.
	none := &ai.SimpleStreamOptions{CacheRetention: ai.CacheRetentionNone}
	warmer.Start(CacheWarmRequest{Model: model, Options: none}, func() bool { return true })
	if status := warmer.Status(); status.Reason != "request disabled prompt caching" {
		t.Fatalf("status = %+v", status)
	}

	// Budget-based Anthropic thinking cannot replay.
	reasoning := &ai.SimpleStreamOptions{Reasoning: ai.ThinkHigh}
	warmer.Start(CacheWarmRequest{Model: model, Options: reasoning}, func() bool { return true })
	if status := warmer.Status(); status.Reason != "request cannot be replayed safely" {
		t.Fatalf("status = %+v", status)
	}
	if runs.Load() != 0 {
		t.Fatalf("runs = %d", runs.Load())
	}
	// A scheduled run with an empty session has no economics to decide on.
	warmer.Start(CacheWarmRequest{Model: model}, func() bool { return true })
	if status := warmer.Status(); status.State != "inactive" || status.Reason != "cache economics unavailable" {
		t.Fatalf("status = %+v", status)
	}
}

func TestCacheWarmerEconomicsAndWarm(t *testing.T) {
	model := warmerModel()
	warmer, manager, runs := newTestWarmer(t, CacheWarmingIdle)

	// Seed usage so the economics are available: 1000 prompt tokens.
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content:    ai.ContentList{ai.TextContent{Text: "reply"}},
		StopReason: ai.StopStop,
		Usage:      ai.Usage{Input: 1000, CacheRead: 0, TotalTokens: 1000},
	})

	defer warmer.Cancel()
	warmed := make(chan *SessionEntry, 1)
	// The forced decision keeps warming; later warms must not block the warmer.
	warmer.OnWarmed = func(entry *SessionEntry) {
		select {
		case warmed <- entry:
		default:
		}
	}
	// The decision override is installed before Start so the timer goroutine
	// observes it without a race.
	warmer.Decide = func(event CacheWarmingDecisionEvent) CacheWarmingAction { return CacheWarmingActionWarm }
	warmer.Start(CacheWarmRequest{Model: model, Options: &ai.SimpleStreamOptions{MaxTokens: new(100)}}, func() bool { return true })

	// Right after Start the run is in the streaming phase (probability 1);
	// settling the agent moves it to idle without stopping (mode idle).
	warmer.OnAgentSettled()

	status := warmer.Status()
	if status.State != "scheduled" {
		t.Fatalf("status = %+v", status)
	}
	if status.Decision == nil || !status.Decision.EconomicsAvailable {
		t.Fatalf("decision = %+v", status.Decision)
	}
	// Warm cost: 1000 cache reads at $0.3/M ($0.0003) plus one output token at
	// $15/M ($0.000015).
	if status.Decision.WarmCost < 0.00031 || status.Decision.WarmCost > 0.00032 {
		t.Fatalf("warmCost = %v", status.Decision.WarmCost)
	}
	// Miss cost: 1000 tokens at the cache-write rate minus the cache-read rate.
	if status.Decision.MissCost < 0.0034 || status.Decision.MissCost > 0.0035 {
		t.Fatalf("missCost = %v", status.Decision.MissCost)
	}
	if status.Decision.ContinuationProbability != idleCacheWarmingContinuationProbability {
		t.Fatalf("probability = %v", status.Decision.ContinuationProbability)
	}
	// 0.15 * 0.00345 - 0.0003 is below $0.05, so pi stops warming.
	if status.Decision.Action != CacheWarmingActionStop {
		t.Fatalf("action = %q", status.Decision.Action)
	}

	// The forced "warm" decision runs the refresh and persists usage.
	select {
	case entry := <-warmed:
		if entry.Type != "usage" || entry.Kind != "cache_warm" || entry.Provider != "anthropic" {
			t.Fatalf("entry = %+v", entry)
		}
		if entry.Usage.Input != 1000 || entry.Usage.Output != 1 {
			t.Fatalf("usage = %+v", entry.Usage)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("warm request did not complete")
	}
	if runs.Load() != 1 {
		t.Fatalf("runs = %d", runs.Load())
	}

	// The usage text renders the trimmed cost.
	entries := manager.GetEntries()
	if len(entries) == 0 {
		t.Fatal("warm refresh appended no session entry")
	}
	last := &entries[len(entries)-1]
	if last.Type != "usage" || last.Kind != "cache_warm" {
		t.Fatalf("last entry = %+v, want the cache_warm usage entry", last)
	}
	note := ""
	if last.Note != nil {
		note = *last.Note
	}
	text := FormatCacheWarmingUsage(last.Usage.Cost.Total, note)
	// The forced decision is an extension override, which the usage note carries.
	if !strings.HasPrefix(text, "Cache warmed (extension override): $0.0003") {
		t.Fatalf("text = %q", text)
	}
}

// Reference: pi v1.4.0 (4a080252), core/cache-warmer.ts reads/writes the run
// phase synchronously on one event loop; the Go port's status/settle/mode hooks
// may run concurrently and must synchronize the same state.
func TestCacheWarmerStatusConcurrentWithAgentSettle(t *testing.T) {
	model := warmerModel()
	model.PromptCache[ai.CacheRetentionShort] = 3600
	warmer, manager, _ := newTestWarmer(t, CacheWarmingIdle)
	defer warmer.Cancel()
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Usage: ai.Usage{Input: 1000, TotalTokens: 1000},
	})
	warmer.Start(CacheWarmRequest{Model: model}, func() bool { return true })

	for range 100 {
		start := make(chan struct{})
		var group sync.WaitGroup
		group.Add(3)
		go func() {
			defer group.Done()
			<-start
			_ = warmer.Status()
		}()
		go func() {
			defer group.Done()
			<-start
			warmer.OnModeChanged()
		}()
		go func() {
			defer group.Done()
			<-start
			warmer.OnAgentSettled()
		}()
		close(start)
		group.Wait()
	}
}

func TestCacheWarmerStreamingModeStopsAtSettle(t *testing.T) {
	model := warmerModel()
	warmer, manager, runs := newTestWarmer(t, CacheWarmingStreaming)
	defer warmer.Cancel()
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "reply"}}, StopReason: ai.StopStop,
		Usage: ai.Usage{Input: 1000, TotalTokens: 1000},
	})
	warmer.Start(CacheWarmRequest{Model: model}, func() bool { return true })
	if status := warmer.Status(); status.State != "scheduled" {
		t.Fatalf("status = %+v", status)
	}
	// In streaming mode the agent settling stops warming.
	warmer.OnAgentSettled()
	status := warmer.Status()
	if status.State != "inactive" || status.Reason != "agent run settled" {
		t.Fatalf("status = %+v", status)
	}
	if runs.Load() != 0 {
		t.Fatalf("runs = %d", runs.Load())
	}
}

func TestCacheWarmerStaleContext(t *testing.T) {
	model := warmerModel()
	warmer, manager, _ := newTestWarmer(t, CacheWarmingIdle)
	defer warmer.Cancel()
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "reply"}}, StopReason: ai.StopStop,
		Usage: ai.Usage{Input: 1000, TotalTokens: 1000},
	})
	current := true
	warmer.Start(CacheWarmRequest{Model: model}, func() bool { return current })
	if status := warmer.Status(); status.State != "scheduled" {
		t.Fatalf("status = %+v", status)
	}
	// The conversation changed: the run is invalidated.
	current = false
	status := warmer.Status()
	if status.State != "inactive" || status.Reason != "conversation context changed" {
		t.Fatalf("status = %+v", status)
	}
}

func TestFormatCacheWarmingStatus(t *testing.T) {
	now := int64(1_000_000)
	// Inactive without a decision.
	if got := FormatCacheWarmingStatus(CacheWarmingStatus{State: "inactive", Reason: "waiting for first request"}, now); got != "Inactive (waiting for first request)" {
		t.Fatalf("got = %q", got)
	}
	// Scheduled with economics.
	decision := &CacheWarmingDecision{
		Phase: "idle", WarmCost: 0.0003, MissCost: 0.00345,
		ContinuationProbability: 0.15, ExpectedSavings: -0.00015,
		EconomicsAvailable: true, Action: CacheWarmingActionStop,
	}
	const details = "15% continuation probability, expected savings -$0.000 < $0.050"
	const decisionDetails = details + " -> stop"
	scheduled := CacheWarmingStatus{State: "scheduled", NextWarmAt: now + 90_000, Decision: decision}
	if got, want := FormatCacheWarmingStatus(scheduled, now), "Decision in 1m 30s ("+decisionDetails+")"; got != want {
		t.Fatalf("got = %q, want %q", got, want)
	}
	// Stopped and warming variants.
	if got, want := FormatCacheWarmingStatus(CacheWarmingStatus{State: "inactive", Decision: decision}, now), "Stopped ("+decisionDetails+")"; got != want {
		t.Fatalf("got = %q, want %q", got, want)
	}
	if got, want := FormatCacheWarmingStatus(CacheWarmingStatus{State: "refreshing", Decision: decision}, now), "Warming cache ("+decisionDetails+")"; got != want {
		t.Fatalf("got = %q, want %q", got, want)
	}
	// An extension override is called out and has no action suffix.
	if got, want := FormatCacheWarmingStatus(CacheWarmingStatus{State: "inactive", Decision: decision, ExtensionOverride: true}, now), "Stopped (extension override, "+details+")"; got != want {
		t.Fatalf("got = %q, want %q", got, want)
	}
	// Decision now for an immediate refresh.
	if got, want := FormatCacheWarmingStatus(CacheWarmingStatus{State: "scheduled", NextWarmAt: now, Decision: decision}, now), "Decision now ("+decisionDetails+")"; got != want {
		t.Fatalf("got = %q, want %q", got, want)
	}
}

func TestFormatCacheWarmingStatusFarFutureDoesNotOverflow(t *testing.T) {
	maxInt64 := int64(^uint64(0) >> 1)
	seconds := maxInt64/1000 + 1
	want := fmt.Sprintf("Decision in %dh %dm %ds", seconds/3600, seconds%3600/60, seconds%60)
	decision := &CacheWarmingDecision{EconomicsAvailable: true, Action: CacheWarmingActionWarm}
	status := CacheWarmingStatus{State: "scheduled", NextWarmAt: maxInt64, Decision: decision}
	want += " (0% continuation probability, expected savings $0.000 >= $0.050 -> warm)"
	if got := FormatCacheWarmingStatus(status, 0); got != want {
		t.Fatalf("status = %q, want %q", got, want)
	}
}

func TestSessionCacheWarmingWiring(t *testing.T) {
	model := warmerModel()
	settings := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	session := newControlSession(t, model, settings)
	defer session.Dispose()
	warmer, manager, _ := newTestWarmer(t, session.control.Settings.GetCacheWarmingMode())
	defer warmer.Cancel()
	session.CacheWarmer = warmer
	settings.SetCacheWarmingMode(CacheWarmingIdle)
	// The test warmer reads its mode from the holder; keep it in sync with the
	// settings the session writes.
	defer warmer.modeHolder.Store(CacheWarmingOff)
	warmer.modeHolder.Store(CacheWarmingIdle)
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "reply"}}, StopReason: ai.StopStop,
		Usage: ai.Usage{Input: 1000, TotalTokens: 1000},
	})

	// The status accessor surfaces the warmer state.
	if status := session.GetCacheWarmingStatus(); status == nil {
		t.Fatal("status missing")
	} else if status.State != "inactive" {
		t.Fatalf("status = %+v", status)
	}

	// Prompting with the session id restarts warming.
	if err := session.Prompt(ctxpkg.Background(), "hello", &PromptOptions{SessionID: session.SessionID()}); err != nil {
		t.Fatal(err)
	}
	if status := session.GetCacheWarmingStatus(); status == nil || status.State != "scheduled" {
		t.Fatalf("status = %+v, want warming restarted from the prompted request", status)
	}

	// Settling the run stops warming in streaming mode; here the mode is idle so
	// the run stays scheduled until the context changes.
	session.CacheWarmer.OnAgentSettled()
	if status := session.GetCacheWarmingStatus(); status == nil || status.State != "scheduled" {
		t.Fatalf("idle-mode warming after settle = %+v, want it still scheduled", status)
	}

	// The mode setter reconciles (the warmer reads the settings-backed mode,
	// which the settings write updates before the reconcile).
	warmer.modeHolder.Store(CacheWarmingOff)
	session.SetCacheWarmingMode(CacheWarmingOff)
	if status := session.GetCacheWarmingStatus(); status == nil || status.State != "inactive" || status.Reason != "cache warming disabled" {
		t.Fatalf("status = %+v", status)
	}
	if session.control.Settings.GetCacheWarmingMode() != CacheWarmingOff {
		t.Fatal("mode must be persisted")
	}
}

// Upstream uses toFixed(3), which rounds half away from zero.
func TestFormatDollarsUsesJSFixed(t *testing.T) {
	if got := formatDollars(0.0625); got != "$0.063" {
		t.Fatalf("formatDollars = %q; want $0.063", got)
	}
	if got := formatDollars(-0.0625); got != "-$0.063" {
		t.Fatalf("formatDollars(-) = %q; want -$0.063", got)
	}
}

// Upstream uses toFixed(6), which rounds half away from zero.
func TestFormatCacheWarmingUsageUsesJSFixed(t *testing.T) {
	if got := FormatCacheWarmingUsage(0.0078125, ""); got != "Cache warmed: $0.007813" {
		t.Fatalf("text = %q; want $0.007813", got)
	}
}

// Reference: pi v1.5.2 (b4afdddf) api/cache-warming.ts
// `getCacheWarmingRequestOptions`: the refresh repeats the last request with a
// one-token output cap, without retries and without replacing the
// conversation's provider continuation state (Anthropic message threads).
func TestCacheWarmingReplayDisablesContinuation(t *testing.T) {
	model := warmerModel()
	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "reply"}}, StopReason: ai.StopStop,
		Usage: ai.Usage{Input: 1000, Output: 1, TotalTokens: 1001},
	})
	captured := make(chan *ai.SimpleStreamOptions, 1)
	warmer := NewCacheWarmer(func(streamModel *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		select {
		case captured <- options:
		default:
		}
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: streamModel.Provider, Model: streamModel.ID,
				Content: ai.ContentList{ai.TextContent{Text: "warm"}}, StopReason: ai.StopStop,
				Usage: ai.Usage{Input: 1000, CacheRead: 900, Output: 1, TotalTokens: 1001},
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
		}()
		return stream
	}, manager, func() CacheWarmingMode { return CacheWarmingIdle })
	defer warmer.Cancel()
	warmer.Decide = func(event CacheWarmingDecisionEvent) CacheWarmingAction { return CacheWarmingActionWarm }
	warmer.Start(CacheWarmRequest{
		Model:   model,
		Options: &ai.SimpleStreamOptions{MaxTokens: new(100), MaxRetries: new(5)},
	}, func() bool { return true })
	warmer.OnAgentSettled()

	select {
	case options := <-captured:
		if options.DisableContinuation == nil || !*options.DisableContinuation {
			t.Fatal("warm request would replace the conversation's thread state")
		}
		if options.MaxTokens == nil || *options.MaxTokens != 1 {
			t.Fatalf("maxTokens = %v", options.MaxTokens)
		}
		if options.MaxRetries == nil || *options.MaxRetries != 0 {
			t.Fatalf("maxRetries = %v", options.MaxRetries)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("warm request did not start")
	}
}

// pi v1.6.0 (faac5858) core/cache-warmer.ts refresh checks the run is current
// and appends the warm usage with no await between, so a cancel can not land
// in between. In the port the refresh runs on its own goroutine: a Cancel
// after its last check (here, from the host's currency callback) still let it
// append usage to the session, and once Cancel returned a write could still
// be in flight (the TempDir cleanup of
// TestCacheWarmingReplayDisablesContinuation failed on such a file).
func TestCacheWarmerAppendsNothingAfterCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := warmerModel()
		manager := newTestSessionManager(t)
		manager.AppendMessage(&ai.AssistantMessage{
			API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
			Content: ai.ContentList{ai.TextContent{Text: "reply"}}, StopReason: ai.StopStop,
			Usage: ai.Usage{Input: 1000, Output: 1, TotalTokens: 1001},
		})
		var streamed atomic.Bool
		var warmer *CacheWarmer
		warmer = NewCacheWarmer(func(streamModel *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			streamed.Store(true)
			stream := ai.NewAssistantMessageEventStream()
			go stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: streamModel.Provider, Model: streamModel.ID,
				Content: ai.ContentList{ai.TextContent{Text: "warm"}}, StopReason: ai.StopStop,
				Usage: ai.Usage{Input: 1000, CacheRead: 900, Output: 1, TotalTokens: 1001},
			}})
			return stream
		}, manager, func() CacheWarmingMode { return CacheWarmingIdle })
		defer warmer.Cancel()
		warmer.Decide = func(event CacheWarmingDecisionEvent) CacheWarmingAction { return CacheWarmingActionWarm }
		warmer.Start(CacheWarmRequest{Model: model, Options: &ai.SimpleStreamOptions{}}, func() bool {
			// The check after the stream result: the conversation moves on now.
			if streamed.Load() {
				warmer.Cancel()
			}
			return true
		})
		warmer.OnAgentSettled()
		time.Sleep(time.Hour)
		synctest.Wait()
		if !streamed.Load() {
			t.Fatal("warm request did not start")
		}
		for _, entry := range manager.GetEntries() {
			if entry.Type == "usage" && entry.Kind == "cache_warm" {
				t.Fatalf("a cancelled refresh appended usage %+v", entry)
			}
		}
	})
}

// pi v1.4.0 (4a080252), core/cache-warmer.ts schedule/refresh: allow half
// the pre-expiry margin for timer and decision delays, then stop rather than
// risk a full-price cache write. For an 11s TTL, delay=1s and deadline=6s.
func TestCacheWarmerSkipsRefreshPastDispatchDeadline(t *testing.T) {
	for _, fixture := range []struct {
		name                        string
		modeDelay, decisionDelay    time.Duration
		wantRequests, wantDecisions int64
	}{
		{"on-time", 0, 0, 1, 1},
		{"deadline-control", 0, 5 * time.Second, 1, 1},
		{"late-dispatch", 6 * time.Second, 0, 0, 0},
		{"late-decision", 0, 6 * time.Second, 0, 1},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				model := warmerModel()
				warmer, manager, requests := newTestWarmer(t, CacheWarmingIdle)
				defer warmer.Cancel()
				manager.AppendMessage(&ai.AssistantMessage{
					API: model.API, Provider: model.Provider, Model: model.ID, StopReason: ai.StopStop,
					Content: ai.ContentList{ai.TextContent{Text: "reply"}}, Usage: ai.Usage{Input: 1000, TotalTokens: 1000},
				})
				var modes, decisions atomic.Int64
				warmer.GetMode = func() CacheWarmingMode {
					if modes.Add(1) == 2 {
						time.Sleep(fixture.modeDelay)
					}
					return CacheWarmingIdle
				}
				warmer.Decide = func(CacheWarmingDecisionEvent) CacheWarmingAction {
					decisions.Add(1)
					time.Sleep(fixture.decisionDelay)
					return CacheWarmingActionWarm
				}
				warmer.Start(CacheWarmRequest{Model: model, Options: &ai.SimpleStreamOptions{CacheRetention: ai.CacheRetentionShort}}, func() bool { return true })
				time.Sleep(time.Second + fixture.modeDelay + fixture.decisionDelay + time.Millisecond)
				synctest.Wait()
				if got := requests.Load(); got != fixture.wantRequests {
					t.Errorf("refresh requests = %d, want %d", got, fixture.wantRequests)
				}
				if got := decisions.Load(); got != fixture.wantDecisions {
					t.Errorf("policy decisions = %d, want %d", got, fixture.wantDecisions)
				}
				if fixture.wantRequests == 0 {
					if status := warmer.Status(); status.State != "inactive" || status.Reason != "cache refresh deadline missed" {
						t.Fatalf("late refresh status = %+v", status)
					}
				}
			})
		})
	}
}

// pi v1.5.0 core/cache-warmer.ts lastPromptTokens returns the Number sum of
// the latest assistant input, cacheRead and cacheWrite. The Go port must
// saturate that sum rather than wrapping it negative.
func TestLastCacheWarmingPromptTokensSaturatesHugeUsage(t *testing.T) {
	entry := func(usage ai.Usage) SessionEntry {
		raw, err := ai.MarshalMessage(&ai.AssistantMessage{
			API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
			Usage: usage,
		})
		if err != nil {
			t.Fatal(err)
		}
		return SessionEntry{Type: "message", Message: raw}
	}
	if got, want := lastCacheWarmingPromptTokensWith([]SessionEntry{entry(ai.Usage{Input: 100, CacheRead: 20, CacheWrite: 5})}, nil), int64(125); got != want {
		t.Fatalf("ordinary prompt tokens = %d, want %d", got, want)
	}
	huge := ai.Usage{Input: 6e18, CacheRead: 6e18, CacheWrite: 6e18}
	if got, want := lastCacheWarmingPromptTokensWith([]SessionEntry{entry(huge)}, nil), int64(math.MaxInt64); got != want {
		t.Fatalf("huge prompt tokens = %d, want %d", got, want)
	}
}
