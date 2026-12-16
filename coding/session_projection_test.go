package coding

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/dat267/pier/ai"
)

// newTestSessionForProjection is a small persisted-free session for the
// correctness tests.
func newTestSessionForProjection(t *testing.T) *SessionManager {
	t.Helper()
	tempAgentDir(t)
	persist := false
	return NewSessionManager(t.TempDir(), &SessionManagerOptions{SessionDir: t.TempDir(), Persist: &persist})
}

// newProjectionTestSession builds a session with enough messages that resolving
// the projection allocates visibly. The size is a compromise: the properties
// under test are ratios (window vs session, warm memo vs cold), so a few
// hundred pairs discriminate as well as a few thousand while the race detector
// (which slows the whole-materialization path about ten times) keeps the package
// under ten seconds. Do not grow it back without re-measuring the package.
func newProjectionTestSession(t *testing.T) *SessionManager {
	t.Helper()
	persist := false
	m := NewSessionManager(t.TempDir(), &SessionManagerOptions{SessionDir: t.TempDir(), Persist: &persist})
	m.AppendMessage(&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "system prompt"}, Timestamp: 1})
	m.AppendModelChange("anthropic", "claude-opus-4-5")
	for range 400 {
		m.AppendMessage(createUserMessage("a message with enough text that decoding it allocates"))
		m.AppendMessage(createAssistantMessageT("a reply with enough text that decoding it allocates"))
	}
	return m
}

// TestProjectionIsCachedUntilTheBranchChanges covers the module's cache: the
// projection decodes every message in the window, so repeat calls must be
// served from the cache until an append or a leaf move changes the version.
func TestProjectionIsCachedUntilTheBranchChanges(t *testing.T) {
	m := newProjectionTestSession(t)

	// Warm the cache: AllocsPerRun itself runs the function once first, so the
	// uncached resolution has to be measured through a version change.
	_ = m.Projection()
	hit := testing.AllocsPerRun(20, func() { _ = m.Projection() })
	if hit > 20 {
		t.Fatalf("a cached projection allocated %.0f objects per call; want ~0", hit)
	}

	// Every append changes the version and forces one resolution. Asserted as
	// identity rather than as an allocation budget: a cache hit hands back the
	// slice it holds, a fresh resolution builds a new one. (An allocation
	// threshold sat here first and turned into a fixture-size measurement — 99
	// objects against a limit of 100 — which failed about one run in five.)
	before := m.Projection()
	m.AppendMessage(createUserMessage("after the cache was warm"))
	after := m.Projection()
	if len(before.Messages) == 0 || len(after.Messages) == 0 {
		t.Fatal("the projection lost its messages")
	}
	if &after.Messages[0] == &before.Messages[0] {
		t.Fatal("an append was served from the cached projection")
	}

	// A leaf move invalidates it too.
	m.ResetLeaf()
	m.AppendMessage(createUserMessage("on a new root"))
	context := m.Projection()
	if len(context.Messages) != 1 {
		t.Fatalf("projection after leaf reset kept %d messages, want only the new root", len(context.Messages))
	}
	root, ok := context.Messages[0].(*ai.UserMessage)
	if !ok || root.Content.Text != "on a new root" {
		t.Fatalf("projection after leaf reset = %#v, want the new root message", context.Messages[0])
	}
}

// TestProjectionSeesTheLatestAppend keeps the cache honest: the resolved
// messages always reflect the current branch.
func TestProjectionSeesTheLatestAppend(t *testing.T) {
	m := newTestSessionForProjection(t)
	firstID := m.AppendMessage(createUserMessage("first"))
	_ = m.Projection()
	secondID := m.AppendMessage(createUserMessage("second"))

	context := m.Projection()
	if len(context.Messages) != 2 {
		t.Fatalf("cached projection has %d messages, want both appends", len(context.Messages))
	}
	var texts []string
	for _, message := range context.Messages {
		user, ok := message.(*ai.UserMessage)
		if !ok {
			t.Fatalf("projected message = %#v, want a user message", message)
		}
		texts = append(texts, user.Content.Text)
	}
	if !slices.Equal(texts, []string{"first", "second"}) {
		t.Fatalf("projected texts = %v, want first then second", texts)
	}
	// The entries travel with the projection (upstream's buildSessionProjection
	// returns them too), so consumers stop re-walking the branch.
	if len(context.Entries) != 2 || context.Entries[0].ID != firstID || context.Entries[1].ID != secondID {
		t.Fatalf("entries = %+v, want the two appended ids", context.Entries)
	}
}

// TestProjectionSlicesAreSafeToAppendTo guards the cache against callers that
// append to the returned slices (the agent does exactly that with Messages).
func TestProjectionSlicesAreSafeToAppendTo(t *testing.T) {
	m := newTestSessionForProjection(t)
	m.AppendMessage(createUserMessage("one"))
	first := m.Projection()
	before := len(first.Messages)
	beforeEntries := len(first.Entries)

	first.Messages = append(first.Messages, createUserMessage("smuggled in"))
	first.Entries = append(first.Entries, SessionEntry{ID: "smuggled"})

	second := m.Projection()
	if len(second.Messages) != before || len(second.Entries) != beforeEntries {
		t.Fatalf("callers could write into the cached projection: %d messages, %d entries",
			len(second.Messages), len(second.Entries))
	}
}

// TestLatestCompactionMatchesTheBranch pins the accessor that replaced
// GetLatestCompactionEntry(GetBranch("")) at its call sites.
func TestLatestCompactionMatchesTheBranch(t *testing.T) {
	m := newTestSessionForProjection(t)
	m.AppendMessage(createUserMessage("old"))
	m.AppendMessage(createAssistantMessageT("reply"))
	entries := m.GetEntries()
	if len(entries) < 2 {
		t.Fatalf("entries = %d, want at least 2", len(entries))
	}
	if got := m.LatestCompaction(); got != nil {
		t.Fatalf("latest compaction = %+v before one was appended", got)
	}
	id := m.AppendCompaction("summary", entries[len(entries)-1].ID, 1000, nil, false, nil)
	got := m.LatestCompaction()
	if got == nil || got.ID != id {
		t.Fatalf("latest compaction = %+v, want %s", got, id)
	}
	reference := GetLatestCompactionEntry(m.GetBranch(""))
	if reference == nil || reference.ID != got.ID {
		t.Fatalf("accessor %+v disagrees with the branch walk %+v", got, reference)
	}
}

// TestCurrentSystemMessageMatchesTheProjection pins the accessor that replaced
// GetCurrentSystemMessage(BuildSessionContext().Messages) at its call sites.
func TestCurrentSystemMessageMatchesTheProjection(t *testing.T) {
	m := newTestSessionForProjection(t)
	if got := m.CurrentSystemMessage(); got != nil {
		t.Fatalf("system message = %+v before one was appended", got)
	}
	m.AppendMessage(&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "prompt one"}, Timestamp: 1})
	m.AppendMessage(createUserMessage("hi"))
	m.AppendMessage(&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "prompt two"}, Timestamp: 2})

	got := m.CurrentSystemMessage()
	reference := ai.GetCurrentSystemMessage(m.Projection().Messages)
	if got == nil || reference == nil {
		t.Fatalf("system message = %+v, projection = %+v", got, reference)
	}
	gotJSON, err := ai.MarshalMessage(got)
	if err != nil {
		t.Fatal(err)
	}
	referenceJSON, err := ai.MarshalMessage(reference)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(referenceJSON) {
		t.Fatalf("accessor %s disagrees with the projection %s", gotJSON, referenceJSON)
	}
}

// TestProjectionDecodesOnlyTheAppendedEntries is the point of the message
// cache: a projection after an append must decode the appended entries, not the
// whole session. Measured as allocations, with the append itself in both
// samples so only the resolution differs.
func TestProjectionDecodesOnlyTheAppendedEntries(t *testing.T) {
	m := newProjectionTestSession(t)
	_ = m.Projection()
	m.AppendMessage(createUserMessage("after the memo was warm"))

	incremental := testing.AllocsPerRun(5, func() {
		m.AppendMessage(createUserMessage("after the memo was warm"))
		_ = m.Projection()
	})
	// A reset memo forces the full decode of the whole session that the
	// resolution used to pay on every append.
	cold := testing.AllocsPerRun(5, func() {
		m.messages.reset()
		m.AppendMessage(createUserMessage("with a cold memo"))
		_ = m.Projection()
	})
	t.Logf("allocations per append+projection: incremental %.0f, cold %.0f", incremental, cold)
	if cold < incremental*5 {
		t.Fatalf("the memo did not carry the session: incremental %.0f, cold %.0f allocations", incremental, cold)
	}
}

// TestProjectionCacheMatchesTheReference pins the cached resolution against the
// reference walk: the memo must not change what a compaction window keeps,
// including the system messages it drops before firstKeptEntryId.
func TestProjectionCacheMatchesTheReference(t *testing.T) {
	m := newTestSessionForProjection(t)
	m.AppendMessage(&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "prompt one"}, Timestamp: 1})
	for range 50 {
		m.AppendMessage(createUserMessage("old message"))
		m.AppendMessage(createAssistantMessageT("old reply"))
	}
	entries := m.GetEntries()
	if len(entries) < 4 {
		t.Fatalf("entries = %d, want at least 4", len(entries))
	}
	m.AppendCompaction("summary of the old history", entries[len(entries)-4].ID, 1000, nil, false, nil)
	m.AppendMessage(&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "prompt two"}, Timestamp: 2})
	for range 5 {
		m.AppendMessage(createUserMessage("new message"))
	}

	cached := m.Projection()
	reference := BuildSessionContext(m.GetEntries(), m.GetLeafID(), m.byID)
	if len(cached.Messages) != len(reference.Messages) {
		t.Fatalf("cached %d messages, reference %d", len(cached.Messages), len(reference.Messages))
	}
	for i := range cached.Messages {
		cachedJSON, err := ai.MarshalMessage(cached.Messages[i])
		if err != nil {
			t.Fatal(err)
		}
		referenceJSON, err := ai.MarshalMessage(reference.Messages[i])
		if err != nil {
			t.Fatal(err)
		}
		if string(normalizeProjectedTimestamp(cachedJSON)) != string(normalizeProjectedTimestamp(referenceJSON)) {
			t.Fatalf("message %d: cached %s, reference %s", i, cachedJSON, referenceJSON)
		}
	}
	for i := range cached.Entries {
		if cached.Entries[i].ID != reference.Entries[i].ID {
			t.Fatalf("entry %d: cached %s, reference %s", i, cached.Entries[i].ID, reference.Entries[i].ID)
		}
	}

	// The entry list the transcript renders goes through the same cache.
	cachedEntries := m.BuildContextEntriesForLeaf()
	referenceEntries := BuildContextEntries(m.GetEntries(), m.GetLeafID(), m.byID)
	if len(cachedEntries) != len(referenceEntries) {
		t.Fatalf("cached %d entries, reference %d", len(cachedEntries), len(referenceEntries))
	}
	for i := range cachedEntries {
		if cachedEntries[i].ID != referenceEntries[i].ID {
			t.Fatalf("entry %d: cached %s, reference %s", i, cachedEntries[i].ID, referenceEntries[i].ID)
		}
	}
}

// normalizeProjectedTimestamp blanks a projected message's timestamp for
// comparison. The port stamps the synthetic context messages (compaction,
// branch summary, custom) at projection time, where upstream passes the entry's
// own timestamp, so two resolutions a millisecond apart differ. Message entries
// carry their stored timestamp and are compared as they are. The divergence is
// documented in session_messagecache.go.
func normalizeProjectedTimestamp(raw []byte) []byte {
	return projectedTimestampPattern.ReplaceAll(raw, []byte(`"timestamp":0`))
}

// projectedTimestampPattern matches a timestamp value at any depth: the
// synthetic messages carry one at the top level and inside "content".
var projectedTimestampPattern = regexp.MustCompile(`"timestamp":(?:"[^"]*"|[0-9]+)`)

// TestCompactedProjectionCostsTheWindowNotTheSession guards the pointer-path
// resolution: resolving a compacted session's projection must copy what the
// window keeps, not the whole entry tree. The old resolution copied every entry
// and rebuilt an id map, which measured ~800 KB of allocation on a 2000-message
// session; the window here is eight entries (the compaction, the six it kept, and the message after it).
func TestCompactedProjectionCostsTheWindowNotTheSession(t *testing.T) {
	m := newTestSessionForProjection(t)
	for range 500 {
		m.AppendMessage(createUserMessage("a message with enough text that copying it is visible in the measurement"))
		m.AppendMessage(createAssistantMessageT("a reply with enough text that copying it is visible too"))
	}
	entries := m.GetEntries()
	if len(entries) < 6 {
		t.Fatalf("entries = %d, want at least 6", len(entries))
	}
	firstKept := entries[len(entries)-6].ID
	m.AppendCompaction("summary of the compacted-away history", firstKept, 100000, nil, false, nil)
	m.AppendMessage(createUserMessage("after the compaction"))

	_ = m.Projection()
	m.mu.Lock()
	m.projection.valid = false
	m.mu.Unlock()

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	context := m.Projection()
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("projection of a %d-entry compacted session allocated %d bytes and kept %d entries",
		len(entries)+1, allocated, len(context.Entries))
	if len(context.Entries) != 8 {
		t.Fatalf("window kept %d entries; want 8", len(context.Entries))
	}
	if allocated > 200_000 {
		t.Fatalf("the projection copied the session (%d bytes for an 8-entry window)", allocated)
	}
}

// Reference: pi v1.4.0 core/session-manager.ts buildSessionProjection emits
// only the newest compaction's messages when its kept range includes an older
// compaction entry. Provenance retains that older entry with no contribution.
func TestProjectionDoesNotReplayRetainedOldCompaction(t *testing.T) {
	manager := newTestSessionForProjection(t)
	first := manager.AppendMessage(createUserMessage("first kept user"))
	manager.AppendMessage(createAssistantMessageT("first reply"))
	oldID := manager.AppendCompaction("old summary", first, 100, nil, false, nil)
	manager.AppendMessage(createUserMessage("later user"))
	manager.AppendCompaction("new summary", first, 200, nil, false, nil)

	for _, context := range []SessionContext{manager.Projection(), BuildSessionContext(manager.GetEntries(), nil, nil)} {
		summaries := 0
		for _, message := range context.Messages {
			if custom, ok := message.(*ai.CustomMessage); ok && custom.Role == RoleCompactionSummary {
				summaries++
				var fields compactionSummaryFields
				if err := json.Unmarshal(custom.Content, &fields); err != nil {
					t.Fatalf("decode compaction summary: %v", err)
				}
				if fields.Summary != "new summary" {
					t.Fatalf("projected compaction summary = %q, want newest", fields.Summary)
				}
			}
		}
		if summaries != 1 {
			t.Fatalf("projected %d compaction summaries, want only newest", summaries)
		}
	}
	foundOld := false
	for _, entry := range manager.ProjectedEntries() {
		if entry.Source.ID == oldID {
			foundOld = true
			if len(entry.Messages) != 0 {
				t.Fatal("old provenance entry still contributes messages")
			}
		}
	}
	if !foundOld {
		t.Fatal("older compaction must remain in provenance")
	}
}

// The footer asks for the context usage on every session event, so the window
// and its estimate are cached by branch version: repeated reads must not
// re-walk (M139).
func TestProjectedWindowIsCachedPerVersion(t *testing.T) {
	manager := newProjectionTestSession(t)
	entries := manager.ProjectedEntries()
	if len(entries) == 0 {
		t.Fatal("no projected entries")
	}
	if again := manager.ProjectedEntries(); len(again) != len(entries) || &again[0] != &entries[0] {
		t.Fatal("repeated read re-projected instead of reusing the cache")
	}
	estimate := manager.ProjectedContextEstimate()
	if again := manager.ProjectedContextEstimate(); again != estimate {
		t.Fatalf("estimate = %+v then %+v", estimate, again)
	}
	if allocs := testing.AllocsPerRun(10, func() { _ = manager.ProjectedEntries() }); allocs != 0 {
		t.Fatalf("cached read allocated %v objects", allocs)
	}
	if allocs := testing.AllocsPerRun(10, func() { _ = manager.ProjectedContextEstimate() }); allocs > 2 {
		t.Fatalf("cached estimate allocated %v objects", allocs)
	}

	// An append changes the version: the next read sees the new entry and its
	// tokens.
	before := estimate.Tokens
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "a new question with more words"}})
	if grown := manager.ProjectedEntries(); len(grown) != len(entries)+1 {
		t.Fatalf("entries after append = %d, want %d", len(grown), len(entries)+1)
	}
	if after := manager.ProjectedContextEstimate().Tokens; after <= before {
		t.Fatalf("estimate after append = %d, want more than %d", after, before)
	}
}

// The newest compaction is read on every session event; it is cached by branch
// version and replaced when a new compaction lands (M139).
func TestLatestCompactionIsCachedPerVersion(t *testing.T) {
	manager := newProjectionTestSession(t)
	if got := manager.LatestCompaction(); got != nil {
		t.Fatalf("compaction = %+v with none appended", got)
	}
	entries := manager.GetEntries()
	if len(entries) == 0 {
		t.Fatal("no entries before appending the compaction")
	}
	rootID := entries[0].ID
	manager.AppendCompaction("summary one", rootID, 100, nil, false, nil)
	first := manager.LatestCompaction()
	if first == nil || first.Type != "compaction" {
		t.Fatalf("compaction = %+v", first)
	}
	if allocs := testing.AllocsPerRun(10, func() { _ = manager.LatestCompaction() }); allocs != 0 {
		t.Fatalf("cached compaction lookup allocated %v objects", allocs)
	}
	manager.AppendCompaction("summary two", rootID, 200, nil, false, nil)
	if next := manager.LatestCompaction(); next == first || next.Summary != "summary two" {
		t.Fatalf("new compaction not picked up: %+v", next)
	}
}

// Reference: pi v1.5.0 (f9a26365), core/session-manager.ts newSession
// drops the old entries. The Go memo must not let an already-admitted
// projection repopulate manager-owned storage after that retirement.
func TestConcurrentProjectionCannotRepopulateDiscardedSessionMemo(t *testing.T) {
	manager := InMemorySession(t.TempDir(), nil, nil)
	manager.AppendMessage(createUserMessage("old first"))
	manager.AppendMessage(createUserMessage("old second"))
	entered := make(chan struct{})
	release := make(chan struct{})
	var decodeOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	manager.SetMessageDecodeForTest(func(entry *SessionEntry) []ai.Message {
		decodeOnce.Do(func() {
			close(entered)
			<-release
		})
		return SessionEntryToContextMessages(entry)
	})
	result := make(chan []weak.Pointer[ai.UserMessage], 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		projection := manager.Projection()
		var pointers []weak.Pointer[ai.UserMessage]
		for _, message := range projection.Messages {
			if user, ok := message.(*ai.UserMessage); ok {
				pointers = append(pointers, weak.Make(user))
			}
		}
		result <- pointers
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("projection did not reach the decoder barrier")
	}
	manager.NewSession(nil)
	unblock()
	var pointers []weak.Pointer[ai.UserMessage]
	select {
	case pointers = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("old projection did not finish")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("old projection goroutine did not exit")
	}
	if len(pointers) != 2 {
		t.Fatalf("old snapshot returned %d user messages, want 2", len(pointers))
	}
	runtime.GC()
	for i, pointer := range pointers {
		if pointer.Value() != nil {
			t.Errorf("discarded decoded message %d is retained by a late projection", i)
		}
	}
	runtime.KeepAlive(manager)
}

func recordSelectionSession(t *testing.T) *AgentSession {
	t.Helper()
	dir := t.TempDir()
	settings := NewSettingsManagerFromFiles(dir, dir, SettingsManagerCreateOptions{})
	model := &ai.Model{
		ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic",
		Reasoning: true, ContextWindow: 100000, MaxTokens: 100,
		ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkMax: nil},
	}
	return newControlSession(t, model, settings)
}

func thinkingLevelEntries(session *AgentSession) []ai.ThinkingLevel {
	var levels []ai.ThinkingLevel
	for _, entry := range session.Sessions.GetEntries() {
		if entry.Type == "thinking_level_change" {
			levels = append(levels, ai.ThinkingLevel(entry.ThinkingLevel))
		}
	}
	return levels
}

// pi v1.5.2 (b4afdddf) agent-session.ts _recordThinkingLevel (#11451): a prompt
// records the live thinking level on the current branch when the latest recorded
// one belongs to another branch, so a resume restores what the session runs. The
// comparison uses the level clamped to the current model.
func TestPromptRecordsTheLiveThinkingLevel(t *testing.T) {
	session := recordSelectionSession(t)
	defer session.Dispose()

	// A level left on the branch by tree navigation, while the session runs low.
	session.Sessions.AppendThinkingLevelChange(ai.ThinkHigh)
	session.Agent.SetThinkingLevel(ai.ThinkLow)

	if err := session.Prompt(context.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	levels := thinkingLevelEntries(session)
	if want := []ai.ThinkingLevel{ai.ThinkHigh, ai.ThinkLow}; !slices.Equal(levels, want) {
		t.Fatalf("recorded levels = %v, want %v", levels, want)
	}
}

// A branch that already records the live level gets no new entry, so a prompt
// does not grow the transcript every turn.
func TestPromptDoesNotRerecordTheSameThinkingLevel(t *testing.T) {
	session := recordSelectionSession(t)
	defer session.Dispose()

	session.Sessions.AppendThinkingLevelChange(ai.ThinkLow)
	session.Agent.SetThinkingLevel(ai.ThinkLow)

	if err := session.Prompt(context.Background(), "hello", nil); err != nil {
		t.Fatal(err)
	}
	if levels := thinkingLevelEntries(session); len(levels) != 1 || levels[0] != ai.ThinkLow {
		t.Fatalf("recorded levels = %v; want the single existing entry", levels)
	}
}

// Reference: pi v1.6.0 core/session-manager.ts getSessionContextSettings reads
// `entry.message.provider`/`entry.message.model` off an assistant message, and
// upstream keeps every entry's parsed message in memory. pier loads a session
// index-only (D488), so an assistant entry's Message is empty until it is
// hydrated; the settings scan read the empty member, found no assistant, and a
// resumed session reported no model at all. That is what restores the model on
// /resume and what the footer prints, so a resumed session silently lost it.
func TestResumedSessionKeepsTheAssistantModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	lines := []string{
		`{"type":"session","version":3,"id":"s1","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/tmp"}`,
		`{"type":"message","id":"m1","parentId":null,"timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":"hi","timestamp":1}}`,
		`{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-01-01T00:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"yo"}],"api":"openai-completions","provider":"acme","model":"m1","usage":{},"stopReason":"stop","timestamp":2}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := OpenSession(path, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	context := manager.Projection()
	if context.Model == nil {
		t.Fatal("the resumed projection has no model; the assistant message was never read")
	}
	if context.Model.Provider != "acme" || context.Model.ModelID != "m1" {
		t.Fatalf("model = %+v, want acme/m1", *context.Model)
	}
	if signature := manager.ContextSignature(); signature.Provider != "acme" || signature.ModelID != "m1" {
		t.Fatalf("ContextSignature = %+v, want acme/m1", signature)
	}
}

// Reference: pi v1.6.0 core/cache-warmer.ts lastPromptTokens reads the last
// assistant message's usage from the branch, and upstream keeps parsed messages
// in memory. `GetBranch` hands out index-only shells after a file load (D488),
// so an assistant entry's Message is empty: the walk skipped every message and
// returned 0, which makes `evaluate` report no economics and stops cache warming
// on a resumed session.
func TestCacheWarmingPromptTokensReadsTheLoadedBranch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	lines := []string{
		`{"type":"session","version":3,"id":"s1","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/tmp"}`,
		`{"type":"message","id":"m1","parentId":null,"timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":"hi","timestamp":1}}`,
		`{"type":"message","id":"m2","parentId":"m1","timestamp":"2026-01-01T00:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"yo"}],"api":"openai-completions","provider":"acme","model":"m1","usage":{"input":900,"output":10,"cacheRead":100,"cacheWrite":0,"totalTokens":1010},"stopReason":"stop","timestamp":2}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := OpenSession(path, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	// 900 input + 100 cacheRead + 0 cacheWrite
	if got := manager.lastCacheWarmingPromptTokensOnBranch(); got != 1000 {
		t.Fatalf("lastCacheWarmingPromptTokensOnBranch = %d, want 1000", got)
	}
}
