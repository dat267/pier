package coding

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Upstream's sessionEntryToContextMessages passes `entry.timestamp` to every
// message factory it builds (messages.ts does `new Date(timestamp).getTime()`),
// so a synthetic context message carries the entry's own time instead of the
// moment the transcript happened to be projected.
func TestContextMessagesCarryTheEntryTimestamp(t *testing.T) {
	const stamp = "2026-09-24T05:30:54.488904482Z"
	const stampMS = int64(1790227854488)

	cases := []struct {
		name  string
		entry SessionEntry
	}{
		{"branch summary", SessionEntry{Type: "branch_summary", Summary: "a branch", FromID: "x"}},
		{"compaction", SessionEntry{Type: "compaction", Summary: "a summary", TokensBefore: 10}},
		{"custom message", SessionEntry{Type: "custom_message", CustomType: "note", Content: []byte(`"hello"`)}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			entry := testCase.entry
			entry.Timestamp = stamp
			messages := SessionEntryToContextMessages(&entry)
			if len(messages) != 1 {
				t.Fatalf("messages = %d, want 1", len(messages))
			}
			custom, ok := messages[0].(*ai.CustomMessage)
			if !ok {
				t.Fatalf("message = %T", messages[0])
			}
			if custom.Timestamp != stampMS {
				t.Errorf("timestamp = %d, want %d (the entry's)", custom.Timestamp, stampMS)
			}
		})
	}

	// pi v1.10.0 23b38e60d core/messages.ts createCustomMessage,
	// createCompactionSummaryMessage, createBranchSummaryMessage:
	// new Date(timestamp).getTime() is 0 for an entry stamped exactly at the
	// epoch, so the factories must keep that 0 rather than substituting "now".
	for _, testCase := range cases {
		t.Run("epoch "+testCase.name, func(t *testing.T) {
			entry := testCase.entry
			entry.Timestamp = "1970-01-01T00:00:00.000Z"
			before := time.Now().UnixMilli()
			messages := SessionEntryToContextMessages(&entry)
			if len(messages) != 1 {
				t.Fatalf("messages = %d, want 1", len(messages))
			}
			if custom := messages[0].(*ai.CustomMessage); custom.Timestamp != 0 {
				t.Fatalf("epoch entry timestamp = %d, want 0 (not the projection time %d)", custom.Timestamp, before)
			}
		})
	}
}

// A compaction records the system message its summary replaced (upstream
// appendCompaction), and the projection returns it *before* the summary, so a
// compacted session keeps the tool declarations the summary stands in for.
func TestCompactionContextCarriesTheRecordedSystemMessage(t *testing.T) {
	recorded := &ai.SystemMessage{
		Content:   ai.StringOrBlocks{Text: "you are a tool"},
		Timestamp: 42,
	}
	entry := SessionEntry{
		Type: "compaction", Summary: "a summary", TokensBefore: 10,
		Timestamp:         "2026-09-24T05:30:54.488904482Z",
		SystemMessageJSON: mustMarshalJSON(recorded),
	}
	messages := SessionEntryToContextMessages(&entry)
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want the recorded system message and the summary", len(messages))
	}
	system, ok := messages[0].(*ai.SystemMessage)
	if !ok {
		t.Fatalf("first message = %T, want the system message first", messages[0])
	}
	if text := ai.ContentText(system.Content, ""); text != "you are a tool" {
		t.Errorf("system message = %q", text)
	}
	if system.Timestamp != 42 {
		t.Errorf("system timestamp = %d, want the recorded 42", system.Timestamp)
	}
	if _, ok := messages[1].(*ai.CustomMessage); !ok {
		t.Fatalf("second message = %T, want the summary", messages[1])
	}

	// Without a recorded system message there is only the summary, and an entry
	// whose recorded message cannot be read must not lose the summary either.
	bare := entry
	bare.SystemMessageJSON = nil
	if messages := SessionEntryToContextMessages(&bare); len(messages) != 1 {
		t.Errorf("messages = %d, want 1", len(messages))
	}
	broken := entry
	broken.SystemMessageJSON = []byte(`{not json`)
	if messages := SessionEntryToContextMessages(&broken); len(messages) != 1 {
		t.Errorf("messages = %d, want the summary alone", len(messages))
	}
	// pi v1.10.0 23b38e60d core/session-manager.ts
	// sessionEntryToContextMessages: entry.systemMessage is checked for
	// truthiness, so a null systemMessage contributes no system message.
	nullSystem := entry
	nullSystem.SystemMessageJSON = []byte(`null`)
	if messages := SessionEntryToContextMessages(&nullSystem); len(messages) != 1 {
		t.Errorf("messages = %d, want the summary alone for a null systemMessage", len(messages))
	}
}

// TestAppendCompactionDefaults pins appendCompaction's two fallbacks: a
// compaction with no first kept entry points at itself (upstream
// `firstKeptEntryId ?? id`), and the recorded system message carries the
// compaction's own timestamp rather than a later one.
func TestAppendCompactionDefaults(t *testing.T) {
	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.SystemMessage{Content: ai.StringOrBlocks{Text: "you are a tool"}, Timestamp: 1})
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}, Timestamp: 2})

	id := manager.AppendCompaction("a summary", "", 10, nil, false, nil)
	entry := manager.GetEntry(id)
	if entry == nil {
		t.Fatal("compaction entry missing")
	}
	if entry.FirstKeptEntryID != id {
		t.Fatalf("first kept entry = %q, want the compaction's own id %q", entry.FirstKeptEntryID, id)
	}
	var recorded ai.SystemMessage
	if err := json.Unmarshal(entry.SystemMessageJSON, &recorded); err != nil {
		t.Fatalf("recorded system message: %v", err)
	}
	if recorded.Timestamp != entryTimestampMS(entry) {
		t.Fatalf("system timestamp = %d, want the entry's %d", recorded.Timestamp, entryTimestampMS(entry))
	}
	// A retained first kept entry is kept as given.
	retained := manager.AppendCompaction("another summary", id, 10, nil, false, nil)
	if got := manager.GetEntry(retained); got == nil || got.FirstKeptEntryID != id {
		t.Fatalf("explicit first kept entry was replaced: %+v", got)
	}
}

// Reference: pi v1.4.0 core/session-manager.ts sessionEntryToContextMessages
// normalizes null/missing content by role, including custom-message entries.
func TestContextMessagesNormalizeMissingContent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry SessionEntry
		want  string
	}{
		{"user missing", SessionEntry{Type: "message", Message: json.RawMessage(`{"role":"user","timestamp":1}`)}, `[]`},
		{"user null", SessionEntry{Type: "message", Message: json.RawMessage(`{"role":"user","content":null,"timestamp":1}`)}, `[]`},
		{"user empty string", SessionEntry{Type: "message", Message: json.RawMessage(`{"role":"user","content":"","timestamp":1}`)}, `""`},
		{"system null", SessionEntry{Type: "message", Message: json.RawMessage(`{"role":"system","content":null,"timestamp":1}`)}, `""`},
		{"system empty blocks", SessionEntry{Type: "message", Message: json.RawMessage(`{"role":"system","content":[],"timestamp":1}`)}, `[]`},
		{"custom missing", SessionEntry{Type: "custom_message", CustomType: "note"}, `[]`},
		{"custom null", SessionEntry{Type: "custom_message", CustomType: "note", Content: json.RawMessage(`null`)}, `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := SessionEntryToContextMessages(&tc.entry)
			if len(messages) != 1 {
				t.Fatalf("messages=%d", len(messages))
			}
			encoded, err := ai.MarshalMessage(messages[0])
			if err != nil {
				t.Fatal(err)
			}
			var probe struct {
				Content json.RawMessage `json:"content"`
			}
			if err := json.Unmarshal(encoded, &probe); err != nil {
				t.Fatal(err)
			}
			if string(probe.Content) != tc.want {
				t.Fatalf("content=%s want=%s", probe.Content, tc.want)
			}
		})
	}
}

// pi v1.5.2 (b4afdddf) core/session-manager.ts sessionEntryToContextMessages
// passes entry.display straight to createCustomMessage, which spreads it, so an
// entry written without a display field yields a message without one too.
func TestCustomMessageKeepsAnAbsentDisplayField(t *testing.T) {
	entry := &SessionEntry{
		Type:       "custom_message",
		CustomType: "note",
		Content:    json.RawMessage(`[{"type":"text","text":"no display"}]`),
		Timestamp:  "2026-05-01T12:00:00.000Z",
	}
	messages := SessionEntryToContextMessages(entry)
	if len(messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(messages))
	}
	encoded, err := ai.MarshalMessages(messages)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded[0]), `"display"`) {
		t.Fatalf("message = %s, want no display field", encoded[0])
	}
}

// A compaction entry with no readable timestamp must not be treated as "now".
// CheckCompaction skips a message whose timestamp is at or before the latest
// compaction, so a now-stamp suppressed a real overflow; the reference does
// new Date(undefined).getTime(), which is NaN, and `x <= NaN` is false.
func TestEntryTimestampIsNotNowWhenUnstamped(t *testing.T) {
	before := time.Now().UnixMilli()
	for _, tc := range []struct{ name, ts string }{
		{"empty", ""},
		{"malformed", "not-a-date"},
	} {
		got := entryTimestampMS(&SessionEntry{ID: "e", Timestamp: tc.ts})
		if got >= before {
			t.Errorf("%s timestamp = %d, want a value from before this test (%d): an unstamped entry must not read as now", tc.name, got, before)
		}
	}
	// A present timestamp still parses.
	if got := entryTimestampMS(&SessionEntry{Timestamp: "2026-01-01T00:00:00.000Z"}); got != 1767225600000 {
		t.Errorf("present timestamp = %d", got)
	}
}
