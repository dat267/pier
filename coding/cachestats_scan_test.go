package coding

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// cacheStatsTestPrices is a ModelPriceSource with a known cache-read price.
type cacheStatsTestPrices struct{}

func (cacheStatsTestPrices) GetCachePrice(provider string, model string) *ModelCachePrice {
	return &ModelCachePrice{CacheRead: 3}
}

// cacheStatsAssistant builds an assistant message with usage.
func cacheStatsAssistant(input, cacheRead, cacheWrite int64, timestamp int64) *ai.AssistantMessage {
	return &ai.AssistantMessage{
		Provider: "anthropic", Model: "claude-opus-4-5", Timestamp: timestamp,
		Usage: ai.Usage{
			Input: input, CacheRead: cacheRead, CacheWrite: cacheWrite,
			Cost: ai.UsageCost{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
		},
	}
}

// checkCacheMiss compares the running-state notice against the full scan.
func checkCacheMiss(t *testing.T, m *SessionManager, assistant *ai.AssistantMessage, label string) {
	t.Helper()
	want, wantOK := DetectCacheMiss(m.GetEntries(), assistant, cacheStatsTestPrices{})
	got, gotOK := m.CacheMissFor(assistant, cacheStatsTestPrices{})
	if gotOK != wantOK || got != want {
		t.Fatalf("%s: incremental %+v/%v, full scan %+v/%v", label, got, gotOK, want, wantOK)
	}
}

// TestCacheMissForMatchesTheFullScan is the differential guard for the running
// scan state: for every assistant message the incremental notice must equal the
// one DetectCacheMiss computes from the session's entries, including after a
// compaction and a branch summary (which reset the scan) and for a message with
// no usage (which leaves it alone).
func TestCacheMissForMatchesTheFullScan(t *testing.T) {
	m := newTestSessionForProjection(t)
	steps := []ai.Message{
		&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "prompt"}},
		createUserMessage("hello"),
		cacheStatsAssistant(1000, 0, 0, 1),
		createUserMessage("again"),
		cacheStatsAssistant(200, 800, 0, 2),
		createUserMessage("more"),
		cacheStatsAssistant(200, 900, 0, 3),
		createUserMessage("zero usage round"),
		cacheStatsAssistant(0, 0, 0, 4),
		createUserMessage("after zero"),
		cacheStatsAssistant(300, 700, 0, 5),
	}
	for i, step := range steps {
		if assistant, ok := step.(*ai.AssistantMessage); ok {
			checkCacheMiss(t, m, assistant, "step "+strconv.Itoa(i))
		}
		m.AppendMessage(step)
	}

	m.AppendCompaction("summary", m.GetEntries()[0].ID, 1000, nil, false, nil)
	afterCompaction := cacheStatsAssistant(500, 0, 0, 6)
	checkCacheMiss(t, m, afterCompaction, "after compaction")
	m.AppendMessage(afterCompaction)

	leaf := m.GetLeafID()
	m.BranchWithSummary(*leaf, "branch summary", nil, false, nil)
	afterBranch := cacheStatsAssistant(600, 0, 0, 7)
	checkCacheMiss(t, m, afterBranch, "after branch summary")
	m.AppendMessage(afterBranch)

	// The state tracks the branch: an assistant message appended on top of the
	// branch sees the branch summary's reset, not the pre-branch request.
	afterAgain := cacheStatsAssistant(700, 100, 0, 8)
	checkCacheMiss(t, m, afterAgain, "after branch append")
	m.AppendMessage(afterAgain)

	// A cache-warming usage entry is the branch's latest request, so the next
	// assistant message is measured against the warmed prompt in both paths.
	m.AppendUsage("cache_warm", "anthropic", "claude-opus-4-5", ai.Usage{CacheRead: 800}, "")
	afterWarm := cacheStatsAssistant(800, 0, 0, 9)
	checkCacheMiss(t, m, afterWarm, "after cache warm")
	m.AppendMessage(afterWarm)

	// Other usage kinds leave the scan state alone.
	m.AppendUsage("other", "anthropic", "claude-opus-4-5", ai.Usage{CacheRead: 900}, "")
	afterOtherUsage := cacheStatsAssistant(200, 700, 0, 10)
	checkCacheMiss(t, m, afterOtherUsage, "after other usage kind")
}

// The seeding scan returns the pages it allocated once it finishes, for a session
// large enough to matter. That must not change what it installs: every message
// still contributes its facts, and the entries stay index shells (D491).
func TestCacheSeedReturnsItsPagesAfterALargeSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	content := `{"type":"session","version":3,"id":"s1","timestamp":"t0","cwd":"/tmp"}` + "\n"
	const messages = 900
	parent := ""
	for i := range messages {
		parentField := ""
		if parent != "" {
			parentField = `,"parentId":"` + parent + `"`
		}
		content += `{"type":"message","id":"m` + strconv.Itoa(i) + `","timestamp":"t"` + parentField +
			`,"message":{"role":"assistant","content":"` + strings.Repeat("x", 5000) + `"}}` + "\n"
		parent = "m" + strconv.Itoa(i)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() <= 4<<20 {
		t.Fatalf("fixture is %d bytes, want more than the page-return threshold", info.Size())
	}

	manager, err := OpenSession(path, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	waitForSeed(t, manager)
	if got := len(manager.cacheScan.candidates); got != messages {
		t.Fatalf("candidates = %d, want %d", got, messages)
	}
	for _, fileEntry := range manager.fileEntries {
		if entry := fileEntry.Entry; entry != nil && entry.Type == "message" && !entry.lazy {
			t.Fatalf("entry %s was hydrated into the manager", entry.ID)
		}
	}
}

// pi v1.10.0 d71e7d693 (core/cache-stats.ts servedModelKey): a cache-warm
// usage entry records the provider-returned model ID, so a turn whose
// configured ID differs from the served one is not a model switch (#13009).
func TestCacheMissComparesTheServedModelID(t *testing.T) {
	served := "claude-opus-5-5"
	assistant := func(cacheWrite int64, cost float64, timestamp int64) *ai.AssistantMessage {
		return &ai.AssistantMessage{
			Provider: "test", Model: "claude-opus-5.5", ResponseModel: &served, Timestamp: timestamp,
			Usage: ai.Usage{CacheWrite: cacheWrite, Cost: ai.UsageCost{CacheWrite: cost}},
		}
	}
	m := newTestSessionForProjection(t)
	m.AppendMessage(assistant(100_000, 0.375, 0))
	m.AppendUsage("cache_warm", "test", "claude-opus-5-5", ai.Usage{CacheRead: 100_000}, "2026-01-01T00:08:20.000Z")

	miss, ok := DetectCacheMiss(m.GetEntries(), assistant(110_000, 0.4125, 600_000), cacheStatsTestPrices{})
	if !ok {
		t.Fatal("no cache miss detected")
	}
	if miss.ModelChanged {
		t.Fatalf("model changed after a warm recorded with the served ID: %+v", miss)
	}
	if miss.MissedTokens != 100_000 {
		t.Fatalf("missedTokens = %d, want 100000", miss.MissedTokens)
	}
}

// The scan keys its previous request by the model that served it, not the
// configured one (pi v1.10.0 d71e7d693, cache-stats.ts servedModelKey), so an id
// spelled differently by the provider is not a model switch. The running state
// rebuilt each message from its facts struct, which dropped responseModel, so
// the incremental notice reported a switch where the full scan reported none.
func TestCacheMissForKeepsTheServedModelOnTheScanState(t *testing.T) {
	m := newTestSessionForProjection(t)
	served, configured := "claude-opus-5-5", "claude-opus-5.5"
	first := cacheStatsAssistant(1000, 4000, 0, 1)
	first.Model, first.ResponseModel = configured, &served
	m.AppendMessage(first)

	next := cacheStatsAssistant(8000, 0, 0, 2)
	next.Model, next.ResponseModel = configured, &served
	want, wantOK := DetectCacheMiss(m.GetEntries(), next, cacheStatsTestPrices{})
	got, gotOK := m.CacheMissFor(next, cacheStatsTestPrices{})
	if !wantOK || !gotOK {
		t.Fatalf("incremental %+v/%v, full scan %+v/%v: the miss was not counted by both", got, gotOK, want, wantOK)
	}
	if got.ModelChanged {
		t.Fatalf("incremental notice reports a model switch between %q served as %q and itself", configured, served)
	}
	if got != want {
		t.Fatalf("incremental %+v, full scan %+v", got, want)
	}
}
