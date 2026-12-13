package coding

import (
	"bytes"
	"encoding/json"
	"sync"

	"github.com/dat267/pier/ai"
)

// messageCache memoizes what a session entry projects to: its LLM messages and,
// for message entries, the JSON role a compaction window matches "system"
// against.
//
// Session entries are append-only. An entry's Message bytes are written when it
// is appended or loaded and never rewritten afterwards (the only rewrite, the
// v2 to v3 role migration, runs during load, before any projection), so the
// cache needs no invalidation: a projection after an append decodes only the
// appended entries instead of the whole session. Before this, every append
// invalidated the projection and the next resolution re-decoded every message
// in the window, which is what made any new reader of the session a latency
// hazard. The manager captures this memo with its entry path and replaces it
// on reset/fork, so late readers cannot repopulate a replacement generation.
//
// The memoized messages are shared across projections, matching upstream, which
// holds the message objects in agent state. Callers must treat them as
// read-only; the immutable entry they came from is never rewritten, so nothing
// can invalidate them.
type messageCache struct {
	mu sync.Mutex

	byID map[string]*cachedEntry
	// decode is the entry-to-messages step, injectable for tests.
	decode func(*SessionEntry) []ai.Message
	// resolve hydrates a lazily loaded entry for the role read (nil when every
	// entry carries its payload). See payloadReader.
	resolve func(*SessionEntry) *SessionEntry
}

// cachedEntry is one entry's memoized projection facts. The halves are filled
// independently: only the entries a compaction window might drop need a role.
type cachedEntry struct {
	messages     []ai.Message
	haveMessages bool
	role         string
	haveRole     bool
}

// messages returns the entry's projected LLM messages, decoding them once.
// Only message entries are memoized: the other entry types project to a
// synthetic message whose timestamp the port stamps at projection time
// (CreateCompactionSummaryMessage and friends; upstream passes the entry's own
// timestamp), so caching one would freeze the first resolution's stamp.
func (c *messageCache) messages(entry *SessionEntry) []ai.Message {
	if entry.ID == "" || entry.Type != "message" {
		return c.decodeEntry(entry)
	}
	c.mu.Lock()
	if cached := c.byID[entry.ID]; cached != nil && cached.haveMessages {
		messages := cached.messages
		c.mu.Unlock()
		return messages
	}
	c.mu.Unlock()

	decoded := c.decodeEntry(entry)
	c.mu.Lock()
	cached := c.lookupLocked(entry.ID)
	if !cached.haveMessages {
		cached.messages, cached.haveMessages = decoded, true
	}
	messages := cached.messages
	c.mu.Unlock()
	return messages
}

// role returns the entry's JSON role ("" for non-message entries), decoding it
// once. It is what applyCompactionWindow matches "system" against.
func (c *messageCache) role(entry *SessionEntry) string {
	if entry.Type != "message" {
		return ""
	}
	// A lazily loaded entry records its role at scan time, so the compaction
	// window never reads a payload to answer this.
	if entry.roleKnown {
		return entry.role
	}
	if c.resolve != nil {
		if resolved := c.resolve(entry); resolved != entry {
			entry = resolved
		}
	}
	if len(entry.Message) == 0 {
		return ""
	}
	if entry.ID == "" {
		return decodeEntryRole(entry)
	}
	c.mu.Lock()
	if cached := c.byID[entry.ID]; cached != nil && cached.haveRole {
		role := cached.role
		c.mu.Unlock()
		return role
	}
	c.mu.Unlock()

	decoded := decodeEntryRole(entry)
	c.mu.Lock()
	cached := c.lookupLocked(entry.ID)
	if !cached.haveRole {
		cached.role, cached.haveRole = decoded, true
	}
	role := cached.role
	c.mu.Unlock()
	return role
}

// reset drops every memoized entry in a standalone memo.
func (c *messageCache) reset() {
	c.mu.Lock()
	c.byID = nil
	c.mu.Unlock()
}

// retained starts a detached memo for a new session generation. Kept entries
// preserve decoded message identity; old readers can finish populating only
// their retired memo, never the replacement's contents.
func (c *messageCache) retained(entries map[string]*SessionEntry) *messageCache {
	next := &messageCache{}
	if c == nil {
		return next
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next.decode = c.decode
	if len(entries) == 0 {
		return next
	}
	for id, cached := range c.byID {
		if entries[id] != nil {
			copied := *cached
			if next.byID == nil {
				next.byID = map[string]*cachedEntry{}
			}
			next.byID[id] = &copied
		}
	}
	return next
}

// lookupLocked returns the entry's cache slot, creating the map on first use.
func (c *messageCache) lookupLocked(id string) *cachedEntry {
	if c.byID == nil {
		c.byID = map[string]*cachedEntry{}
	}
	cached := c.byID[id]
	if cached == nil {
		cached = &cachedEntry{}
		c.byID[id] = cached
	}
	return cached
}

// decodeEntry projects the entry's messages. Decoding happens outside the cache
// lock: a large session's first projection decodes thousands of entries, and
// holding the cache lock for it would park every other decoder. A duplicate
// decode of the same entry is harmless; the first stored result wins.
func (c *messageCache) decodeEntry(entry *SessionEntry) []ai.Message {
	decode := c.decode
	if decode == nil {
		decode = SessionEntryToContextMessages
	}
	return decode(entry)
}

// decodeEntryRole reads only the role field, which is cheaper than decoding the
// whole message.
func decodeEntryRole(entry *SessionEntry) string {
	var header struct {
		Role string `json:"role"`
	}
	if json.Unmarshal(entry.Message, &header) != nil {
		return ""
	}
	return header.Role
}

// entryRole returns a message entry's JSON role: from the scanned index shell
// when the loader recorded it, else from the retained bytes, hydrating a lazy
// entry whose role the scanner could not take at face value.
func entryRole(entry *SessionEntry, payloads *payloadReader) string {
	if entry.roleKnown {
		return entry.role
	}
	if len(entry.Message) == 0 && entry.lazy && payloads != nil {
		if hydrated, err := payloads.hydrateCopy(entry); err == nil {
			entry = &hydrated
		}
	}
	return decodeEntryRole(entry)
}

// EntryMessages returns an entry's original messages, before context edits.
// Like pi's sessionEntryToContextMessages, replay keeps the persisted message
// identity. Borrowed messages are read-only, as with Projection. Only canonical
// message payloads use the manager's cache: callers can also render standalone
// or modified entries, which must not reuse another entry's decoded content.
func (m *SessionManager) EntryMessages(entry *SessionEntry) []ai.Message {
	if entry.Type != "message" || entry.ID == "" {
		return SessionEntryToContextMessages(entry)
	}
	m.mu.Lock()
	canonical := m.byID[entry.ID]
	cache := m.messages
	payloads := m.payloads
	m.mu.Unlock()
	if canonical == nil || canonical.Type != "message" {
		return SessionEntryToContextMessages(entry)
	}
	if canonical.lazy {
		// The canonical entry is an index shell, so the caller's copy can only
		// be recognized by its bytes, not by a shared allocation.
		hydrated, err := payloads.hydrateCopy(canonical)
		if err != nil || !bytes.Equal(hydrated.Message, entry.Message) {
			return SessionEntryToContextMessages(entry)
		}
		return cache.messages(canonical)
	}
	if len(canonical.Message) != len(entry.Message) {
		return SessionEntryToContextMessages(entry)
	}
	if len(entry.Message) > 0 && &canonical.Message[0] != &entry.Message[0] {
		return SessionEntryToContextMessages(entry)
	}
	return cache.messages(canonical)
}

// projectedMessages projects an entry's LLM messages, reading through the
// session's cache when there is one. A nil cache is the reference path used by
// BuildSessionContext and BuildContextEntries.
func projectedMessages(entry *SessionEntry, cache *messageCache) []ai.Message {
	if cache != nil {
		return cache.messages(entry)
	}
	return SessionEntryToContextMessages(entry)
}

// projectedRole reads the role a compaction window matches "system" against.
func projectedRole(entry *SessionEntry, cache *messageCache) string {
	if entry.Type != "message" {
		return ""
	}
	// A lazily loaded entry records its role at scan time; its payload is not
	// in memory, so length checks must not stand in for "has a role".
	if entry.roleKnown {
		return entry.role
	}
	if len(entry.Message) == 0 {
		return ""
	}
	if cache != nil {
		return cache.role(entry)
	}
	return decodeEntryRole(entry)
}
