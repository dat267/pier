package coding

import (
	"encoding/json"
	"testing"

	"github.com/dat267/pier/ai"
)

// TestMessageCacheDecodesAnEntryOnce pins the memo: an entry's messages and
// role are derived from its immutable Message bytes, so repeat projections
// reuse them instead of decoding the session again.
func TestMessageCacheDecodesAnEntryOnce(t *testing.T) {
	decodes := 0
	cache := &messageCache{decode: func(entry *SessionEntry) []ai.Message {
		decodes++
		return SessionEntryToContextMessages(entry)
	}}
	raw, err := ai.MarshalMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	entry := SessionEntry{
		Type:    "message",
		ID:      "entry-1",
		Message: raw,
	}
	if messages := cache.messages(&entry); len(messages) != 1 {
		t.Fatalf("messages = %#v", messages)
	}
	if messages := cache.messages(&entry); len(messages) != 1 {
		t.Fatalf("messages = %#v", messages)
	}
	if decodes != 1 {
		t.Fatalf("the entry was decoded %d times; want 1", decodes)
	}
	if role := cache.role(&entry); role != "user" {
		t.Fatalf("role = %q; want user", role)
	}
	if role := cache.role(&entry); role != "user" {
		t.Fatalf("role = %q; want user", role)
	}
	// The role has its own slot: reading it does not force the messages.
	if !cacheRoleIsMemoized(cache, "entry-1") {
		t.Fatal("the role was not memoized")
	}

	// An entry without an ID has nothing stable to key on and is never cached.
	anonymous := entry
	anonymous.ID = ""
	cache.messages(&anonymous)
	cache.messages(&anonymous)
	if decodes != 3 {
		t.Fatalf("an anonymous entry was cached (decodes = %d)", decodes)
	}

	// Non-message entries have no role.
	custom := SessionEntry{Type: "compaction", ID: "entry-2", Summary: "summary"}
	if role := cache.role(&custom); role != "" {
		t.Fatalf("role = %q for a compaction entry", role)
	}

	// Reset drops the memo (a manager starting a new session).
	cache.reset()
	cache.messages(&entry)
	if decodes != 4 {
		t.Fatalf("reset did not drop the memo (decodes = %d)", decodes)
	}
}

// cacheRoleIsMemoized reports whether the cache holds a role for the entry,
// which the fact that no decode happens on a second read would otherwise hide.
func cacheRoleIsMemoized(cache *messageCache, id string) bool {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cached := cache.byID[id]
	return cached != nil && cached.haveRole
}

// The memo's premise is that an entry's projection never changes once cached
// (entries are append-only). Pin it at the level a reader sees: appending adds
// exactly one message and the earlier message keeps its identity, so the cache is
// handing out the same object rather than re-decoding.
func TestMessageCacheAppendKeepsEarlierProjection(t *testing.T) {
	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "one"}, Timestamp: 1})
	before := manager.Projection().Messages
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "two"}, Timestamp: 2})
	after := manager.Projection().Messages
	if len(after) != len(before)+1 {
		t.Fatalf("append changed the projection by %d messages, want +1", len(after)-len(before))
	}
	if len(before) > 0 && before[0] != after[0] {
		t.Fatal("an earlier message was re-created after an append")
	}
}

// projectedRole must consult the cache (whose resolve hook hydrates lazy
// shells) before treating an empty Message as no role: a shell whose role the
// line scanner could not read has no bytes until resolved, and answering ""
// keeps a system message inside the compaction window.
func TestProjectedRoleResolvesLazyShellThroughCache(t *testing.T) {
	shell := &SessionEntry{Type: "message", ID: "lazy-1", lazy: true}
	hydrated := &SessionEntry{Type: "message", ID: "lazy-1", Message: json.RawMessage(`{"role":"system","content":"note"}`)}
	cache := &messageCache{resolve: func(entry *SessionEntry) *SessionEntry { return hydrated }}
	if role := projectedRole(shell, cache); role != "system" {
		t.Fatalf("projectedRole(lazy shell) = %q, want system", role)
	}
}
