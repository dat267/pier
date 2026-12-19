package coding

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

func nestedCall(id, name string) ai.ToolCall {
	return ai.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(`{"a":1}`)}
}

// TestNestedCallRecorder covers start/finish, usage summing and the snapshot.
func TestNestedCallRecorder(t *testing.T) {
	recorder := NewNestedCallRecorder()
	if recorder.Snapshot() != nil {
		t.Fatal("an empty recorder must snapshot nil")
	}
	record := recorder.Start(nestedCall("c/1", "grep"))
	if record == nil || record.ID != "c/1" || record.Status != "unfinished" || len(record.Arguments) == 0 {
		t.Fatalf("record = %+v", record)
	}
	// Unfinished calls mark the record incomplete.
	if snapshot := recorder.Snapshot(); snapshot == nil || snapshot.Complete {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	recorder.Finish(record, false, "")
	if record.Status != "ok" || record.DurationMs == nil {
		t.Fatalf("record = %+v", record)
	}
	recorder.AddUsage(ai.Usage{Input: 2, Output: 3, Cost: ai.UsageCost{}})
	recorder.AddUsage(ai.Usage{Input: 1, Output: 4, Cost: ai.UsageCost{}})
	if usage := recorder.TotalUsage(); usage == nil || usage.Input != 3 || usage.Output != 7 {
		t.Fatalf("usage = %+v", usage)
	}
	snapshot := recorder.Snapshot()
	if snapshot == nil || !snapshot.Complete || len(snapshot.Calls) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

// Reference: pi v1.4.0 (4a080252), packages/coding-agent/src/core/nested-tool-calls.ts
// uses Math.round for elapsed performance.now() milliseconds.
func TestNestedCallRecorderRoundsDurationLikeJavascript(t *testing.T) {
	recorder := NewNestedCallRecorder()
	record := recorder.Start(nestedCall("c/1", "tool"))
	recorder.startedAt[record] = time.Now().Add(-1500 * time.Microsecond)
	recorder.Finish(record, false, "")
	if got := *record.DurationMs; got != 2 {
		t.Fatalf("durationMs = %d, want Math.round(1.5) = 2", got)
	}
}

// TestNestedCallRecorderErrorTruncated covers the truncated error text. The
// expected length is the reference's literal 500 (nested-tool-calls.ts
// NESTED_CALL_LIMITS.maxErrorChars), not the port's constant: asserting the
// constant would keep passing if the limit itself changed.
func TestNestedCallRecorderErrorTruncated(t *testing.T) {
	recorder := NewNestedCallRecorder()
	record := recorder.Start(nestedCall("c/1", "bash"))
	recorder.Finish(record, true, strings.Repeat("x", 550))
	if record.Status != "error" || record.Error == nil || len(*record.Error) != 500 {
		t.Fatalf("record = %+v", record)
	}
}

// NestedCallLimits is an exported var, so a caller can set MaxErrorChars to a
// NON-POSITIVE value. nested-tool-calls.ts uses `errorText.slice(0, max)`, where a
// non-positive max counts from the END: slice(0,-1) drops the last character and
// slice(0,0) is empty. The port returned "" for every non-positive limit, silently
// losing an error message a caller had asked to keep.
func TestNestedCallRecorderErrorLimitUsesJSSlice(t *testing.T) {
	old := NestedCallLimits.MaxErrorChars
	t.Cleanup(func() { NestedCallLimits.MaxErrorChars = old })
	for _, tc := range []struct {
		limit int
		want  string
	}{
		{500, "abcdef"},
		{3, "abc"},
		{0, ""},
		{-1, "abcde"},
		{-2, "abcd"},
	} {
		NestedCallLimits.MaxErrorChars = tc.limit
		recorder := NewNestedCallRecorder()
		record := recorder.Start(nestedCall("c/1", "bash"))
		recorder.Finish(record, true, "abcdef")
		got := ""
		if record.Error != nil {
			got = *record.Error
		}
		if got != tc.want {
			t.Fatalf("limit %d: error = %q, want %q", tc.limit, got, tc.want)
		}
	}
}

// The limits themselves are the reference's: 256 calls, 8 KiB per argument,
// 32 KiB total, 500 error characters (nested-tool-calls.ts).
func TestNestedCallLimitsMatchTheReference(t *testing.T) {
	if NestedCallLimits.MaxCalls != 256 || NestedCallLimits.MaxArgumentBytesPerCall != 8*1024 ||
		NestedCallLimits.MaxArgumentBytesTotal != 32*1024 || NestedCallLimits.MaxErrorChars != 500 {
		t.Fatalf("limits = %+v, want 256 / 8KiB / 32KiB / 500", NestedCallLimits)
	}
}

// Reference: pi v1.4.0 (4a080252), packages/coding-agent/src/core/nested-tool-calls.ts
// measures JSON.stringify(arguments) bytes, not the whitespace in the input encoding.
func TestNestedCallRecorderMeasuresSerializedArgumentBytes(t *testing.T) {
	arguments := json.RawMessage("{\n  \"x\": \"" + strings.Repeat("x", 8184) + "\"\n}")
	recorder := NewNestedCallRecorder()
	record := recorder.Start(ai.ToolCall{ID: "c", Name: "t", Arguments: arguments})
	if record == nil || record.ArgumentsBytes != nil || len(record.Arguments) == 0 {
		t.Fatalf("arguments at the serialized byte limit were omitted: %+v", record)
	}
	if len(record.Arguments) != NestedCallLimits.MaxArgumentBytesPerCall {
		t.Fatalf("stored arguments = %d bytes, want compact JSON at the limit", len(record.Arguments))
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/nested-tool-calls.ts start:
// JSON.stringify(toolCall.arguments ?? {}) turns null arguments into {}.
func TestNestedCallRecorderTreatsNullArgumentsAsEmptyObject(t *testing.T) {
	recorder := NewNestedCallRecorder()
	record := recorder.Start(ai.ToolCall{ID: "c", Name: "t", Arguments: json.RawMessage(`null`)})
	if record == nil {
		t.Fatal("null-argument call was dropped")
	}
	if string(record.Arguments) != "{}" || record.ArgumentsBytes != nil {
		t.Fatalf("recorded arguments = %s (bytes %v), want {}", record.Arguments, record.ArgumentsBytes)
	}
}

// TestNestedCallRecorderLimits covers the count and argument-size limits.
func TestNestedCallRecorderLimits(t *testing.T) {
	// The call count caps at maxCalls and marks the record incomplete.
	countRecorder := NewNestedCallRecorder()
	dropped := 0
	for index := 0; index < NestedCallLimits.MaxCalls+5; index++ {
		if countRecorder.Start(nestedCall("c", "t")) == nil {
			dropped++
		}
	}
	if dropped != 5 {
		t.Fatalf("dropped = %d", dropped)
	}
	if snapshot := countRecorder.Snapshot(); snapshot == nil || snapshot.Complete || len(snapshot.Calls) != NestedCallLimits.MaxCalls {
		t.Fatalf("snapshot = %+v", snapshot)
	}

	// One oversized argument is omitted and its size recorded.
	oversized := NewNestedCallRecorder()
	big := ai.ToolCall{ID: "c", Name: "t", Arguments: json.RawMessage(`"` + strings.Repeat("a", NestedCallLimits.MaxArgumentBytesPerCall) + `"`)}
	record := oversized.Start(big)
	if record == nil || record.Arguments != nil || record.ArgumentsBytes == nil || *record.ArgumentsBytes <= NestedCallLimits.MaxArgumentBytesPerCall {
		t.Fatalf("record = %+v", record)
	}
	if snapshot := oversized.Snapshot(); snapshot == nil || snapshot.Complete {
		t.Fatalf("snapshot = %+v", snapshot)
	}

	// The total argument budget marks the record incomplete.
	total := NewNestedCallRecorder()
	chunk := ai.ToolCall{ID: "c", Name: "t", Arguments: json.RawMessage(`"` + strings.Repeat("a", NestedCallLimits.MaxArgumentBytesPerCall-10) + `"`)}
	for range 5 {
		total.Start(chunk)
	}
	if snapshot := total.Snapshot(); snapshot == nil || snapshot.Complete {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

// TestToolResultNestedCallsRoundTrip pins that the tool result's nestedCalls
// field survives the message codec.
func TestToolResultNestedCallsRoundTrip(t *testing.T) {
	message := &ai.ToolResultMessage{
		ToolCallID: "c1", ToolName: "read",
		Content: ai.UserContentList{ai.TextContent{Text: "out"}},
		NestedCalls: &ai.NestedToolCalls{
			Calls:    []ai.NestedToolCallRecord{{ID: "c1/1", Name: "grep", Status: "ok"}},
			Complete: true,
		},
		Timestamp: 1,
	}
	encoded, err := ai.MarshalMessage(message)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"nestedCalls"`) {
		t.Fatalf("nestedCalls missing: %s", encoded)
	}
	decoded, err := ai.UnmarshalMessage(encoded)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := decoded.(*ai.ToolResultMessage)
	if !ok || result.NestedCalls == nil || len(result.NestedCalls.Calls) != 1 || !result.NestedCalls.Complete {
		t.Fatalf("decoded = %+v", decoded)
	}
	if result.NestedCalls.Calls[0].ID != "c1/1" || result.NestedCalls.Calls[0].Name != "grep" {
		t.Fatalf("calls = %+v", result.NestedCalls.Calls)
	}
}
