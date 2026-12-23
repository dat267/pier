package ai

import (
	"strings"
	"sync"
)

// Port of pi v1.11.0 (0f4cef67b) api/strict-tool-rejections.ts, replacing
// api/strict-tool-limits.ts from v1.5.2 (b4afdddf).
//
// Claude rejects, on the Anthropic API and on Bedrock, a request whose strict
// tools exceed its limits (observed: 20 strict tools, 16 optional or union
// parameters across all strict tools), and Claude 5.6 and later reject strict
// schemas with keywords outside JSON Schema (for example nullable or x-order).
// A rejected request is retried once without strict tools inside the same call;
// the session is then remembered, so its later requests send preferred strict
// tools non-strict right away. Trying strict again would only repeat the
// rejection, and returning to strict later would rewrite the tool definitions
// and miss the prompt cache.
//
// A schema_enforcement_failed stop reason also marks the session: its reply is
// unusable and the next request sends preferred strict tools non-strict.

const (
	strictToolLimitsExceeded          = "strict_tool_limits_exceeded"
	strictToolSchemaUnsupported       = "strict_tool_schema_unsupported"
	strictToolSchemaEnforcementFailed = "schema_enforcement_failed"
)

// maxSessionsWithRejectedStrictTools bounds the memory of sessions that are
// never cleaned up. A dropped session just pays one more rejection.
const maxSessionsWithRejectedStrictTools = 10_000

var (
	strictToolRejectionMu    sync.Mutex
	strictToolRejectionSet   = map[string]bool{}
	strictToolRejectionOrder []string
)

// strictToolRejectionReason returns why Claude rejected a request's strict
// tools, or "" for any other error (upstream strictToolRejectionReason).
func strictToolRejectionReason(message string) string {
	for _, limit := range []string{
		"The compiled grammar is too large",
		"Too many strict tools (",
		"Schemas contains too many parameters with union types (",
	} {
		if strings.Contains(message, limit) {
			return strictToolLimitsExceeded
		}
	}
	if strings.Contains(message, "is not supported, because it is not a JSON Schema keyword") {
		return strictToolSchemaUnsupported
	}
	return ""
}

// MarkStrictToolsRejected records that Claude rejected a session's strict
// tools, or could not follow them. Without a session it does nothing.
func MarkStrictToolsRejected(sessionID string) {
	if sessionID == "" {
		return
	}
	strictToolRejectionMu.Lock()
	defer strictToolRejectionMu.Unlock()
	if !strictToolRejectionSet[sessionID] {
		strictToolRejectionSet[sessionID] = true
		strictToolRejectionOrder = append(strictToolRejectionOrder, sessionID)
	}
	for len(strictToolRejectionOrder) > maxSessionsWithRejectedStrictTools {
		oldest := strictToolRejectionOrder[0]
		strictToolRejectionOrder = strictToolRejectionOrder[1:]
		delete(strictToolRejectionSet, oldest)
	}
}

// HaveStrictToolsBeenRejected reports whether an earlier request of this
// session had its strict tools rejected or could not follow them.
func HaveStrictToolsBeenRejected(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	strictToolRejectionMu.Lock()
	defer strictToolRejectionMu.Unlock()
	return strictToolRejectionSet[sessionID]
}

// ResetStrictToolsRejected forgets one session's entry, or every entry when the
// session id is empty. CleanupSessionResources calls it when a session ends.
func ResetStrictToolsRejected(sessionID string) {
	strictToolRejectionMu.Lock()
	defer strictToolRejectionMu.Unlock()
	if sessionID == "" {
		strictToolRejectionSet = map[string]bool{}
		strictToolRejectionOrder = nil
		return
	}
	if !strictToolRejectionSet[sessionID] {
		return
	}
	delete(strictToolRejectionSet, sessionID)
	for index, candidate := range strictToolRejectionOrder {
		if candidate == sessionID {
			strictToolRejectionOrder = append(strictToolRejectionOrder[:index], strictToolRejectionOrder[index+1:]...)
			break
		}
	}
}
