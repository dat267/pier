package coding

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of core/messages.ts convertToLlm and the custom AgentMessage shapes
// of the coding agent (bashExecution, custom, branchSummary,
// compactionSummary).

// Custom role names (core/messages.ts).
const (
	RoleBashExecution     = "bashExecution"
	RoleCustom            = "custom"
	RoleBranchSummary     = "branchSummary"
	RoleCompactionSummary = "compactionSummary"
)

// bashExecutionPayload is the flat BashExecutionMessage shape (core/messages.ts
// field order). exitCode is omitted when the command never exited (cancelled),
// fullOutputPath when empty, and excludeFromContext when false.
type bashExecutionPayload struct {
	Role           string  `json:"role"`
	Command        string  `json:"command"`
	Output         string  `json:"output"`
	ExitCode       *int    `json:"exitCode,omitempty"`
	Cancelled      bool    `json:"cancelled"`
	Truncated      bool    `json:"truncated"`
	FullOutputPath *string `json:"fullOutputPath,omitempty"`
	// FullOutputError is why the full output could not be saved (pi v1.7.0
	// messages.ts fullOutputError).
	FullOutputError    *string `json:"fullOutputError,omitempty"`
	Timestamp          int64   `json:"timestamp"`
	ExcludeFromContext bool    `json:"excludeFromContext,omitempty"`
	// DurationMS is port-only (D249): upstream's bashExecution payload has no
	// execution time, so a reopened session cannot show "Took".
	DurationMS *int64 `json:"durationMs,omitempty"`
}

// CreateBashExecutionMessage builds the `!` bash-execution message.
func CreateBashExecutionMessage(command, output string, exitCode *int, cancelled, truncated bool, fullOutputPath string, excludeFromContext bool, timestamp int64, durationMS *int64) *ai.CustomMessage {
	return createBashExecutionMessageWithError(command, output, exitCode, cancelled, truncated, fullOutputPath, "", excludeFromContext, timestamp, durationMS)
}

// createBashExecutionMessageWithError also records why the full output could
// not be saved (pi v1.7.0 recordBashResult's fullOutputError).
func createBashExecutionMessageWithError(command, output string, exitCode *int, cancelled, truncated bool, fullOutputPath, fullOutputError string, excludeFromContext bool, timestamp int64, durationMS *int64) *ai.CustomMessage {
	var fullError *string
	if fullOutputError != "" {
		fullError = &fullOutputError
	}
	if timestamp == 0 {
		timestamp = time.Now().UnixMilli()
	}
	var fullPath *string
	if fullOutputPath != "" {
		fullPath = &fullOutputPath
	}
	raw, _ := ai.MarshalJSON(bashExecutionPayload{
		Role: RoleBashExecution, Command: command, Output: output,
		ExitCode: exitCode, Cancelled: cancelled, Truncated: truncated,
		FullOutputPath: fullPath, FullOutputError: fullError, Timestamp: timestamp,
		ExcludeFromContext: excludeFromContext, DurationMS: durationMS,
	})
	return &ai.CustomMessage{Role: RoleBashExecution, Content: raw, Timestamp: timestamp}
}

// BashExecutionFields is the decoded content of a bashExecution custom message.
type BashExecutionFields struct {
	Command            string  `json:"command"`
	Output             string  `json:"output"`
	ExitCode           *int    `json:"exitCode"`
	Cancelled          bool    `json:"cancelled"`
	Truncated          bool    `json:"truncated"`
	FullOutputPath     *string `json:"fullOutputPath"`
	FullOutputError    *string `json:"fullOutputError"`
	ExcludeFromContext bool    `json:"excludeFromContext"`
	DurationMS         *int64  `json:"durationMs"`
}

// BashExecutionToText renders the message for the LLM (port of
// bashExecutionToText).
func BashExecutionToText(msg *BashExecutionFields) string {
	var text strings.Builder
	text.WriteString("Ran `")
	text.WriteString(msg.Command)
	text.WriteString("`\n")
	if msg.Output != "" {
		text.WriteString("```\n")
		text.WriteString(msg.Output)
		text.WriteString("\n```")
	} else {
		text.WriteString("(no output)")
	}
	if msg.Cancelled {
		text.WriteString("\n\n(command cancelled)")
	} else if msg.ExitCode != nil && *msg.ExitCode != 0 {
		fmt.Fprintf(&text, "\n\nCommand exited with code %d", *msg.ExitCode)
	}
	if msg.Truncated {
		fmt.Fprintf(&text, "\n\n[%s]", BashTruncationNote(msg.FullOutputPath, msg.FullOutputError))
	}
	return text.String()
}

// BashTruncationNote says what a truncated bash execution knows about its full
// output: where it is, or why it could not be saved (messages.ts
// bashTruncationNote, pi v1.7.0).
func BashTruncationNote(fullOutputPath, fullOutputError *string) string {
	if fullOutputPath != nil && *fullOutputPath != "" {
		return "Output truncated. Full output: " + *fullOutputPath
	}
	if fullOutputError != nil && *fullOutputError != "" {
		return "Output truncated. Could not save the full output: " + *fullOutputError
	}
	return "Output truncated"
}

// customMessageFields decodes a custom message.
type customMessageFields struct {
	CustomType string          `json:"customType"`
	Content    json.RawMessage `json:"content"`
	Display    bool            `json:"display"`
	Details    json.RawMessage `json:"details"`
}

// branchSummaryFields decodes a branchSummary message.
type branchSummaryFields struct {
	Summary string  `json:"summary"`
	FromID  *string `json:"fromId"`
}

// compactionSummaryFields is the content of a compactionSummary message,
// decoded by ConvertToLlm and built from a compaction entry.
type compactionSummaryFields struct {
	Summary      string `json:"summary"`
	TokensBefore int64  `json:"tokensBefore"`
}

// ConvertToLlm maps coding-agent AgentMessages to LLM messages
// (port of messages.ts convertToLlm).
func ConvertToLlm(messages []ai.Message) []ai.Message {
	var out []ai.Message
	// A custom message appended while a tool call is unanswered (a goal
	// lifecycle event fired during tool execution) lands between the assistant
	// tool call and its result. Providers require the result to follow the call
	// directly, so hold the converted note back until the pending calls are
	// answered, then emit it after them.
	pendingToolCalls := map[string]bool{}
	var heldCustom []ai.Message
	flushHeld := func() {
		if len(pendingToolCalls) == 0 && len(heldCustom) > 0 {
			out = append(out, heldCustom...)
			heldCustom = heldCustom[:0]
		}
	}
	for _, m := range messages {
		switch msg := m.(type) {
		case *ai.SystemMessage:
			out = append(out, m)
		case *ai.UserMessage:
			// A user turn ends the batch the note was waiting behind: the call
			// will never be answered now, so release the note where it was written
			// rather than at the end of the transcript.
			clear(pendingToolCalls)
			flushHeld()
			out = append(out, m)
		case *ai.AssistantMessage:
			// A new assistant message ends the previous batch: any call still
			// unanswered is abandoned, so a note held behind such a call must be
			// released here rather than carried to the end of the transcript, past
			// turns it should precede. Clear first, since flushHeld waits for the
			// set to be empty. (The map is created once above and never re-created,
			// so a nil check would be dead.)
			clear(pendingToolCalls)
			flushHeld()
			for _, block := range msg.Content {
				switch call := block.(type) {
				case ai.ToolCall:
					pendingToolCalls[call.ID] = true
				case *ai.ToolCall:
					if call != nil {
						pendingToolCalls[call.ID] = true
					}
				}
			}
			out = append(out, m)
		case *ai.ToolResultMessage:
			delete(pendingToolCalls, msg.ToolCallID)
			out = append(out, m)
			flushHeld()
		case *ai.CustomMessage:
			converted := convertCustomMessage(msg)
			if converted == nil {
				continue
			}
			if len(pendingToolCalls) > 0 {
				heldCustom = append(heldCustom, converted)
				continue
			}
			out = append(out, converted)
		default:
			continue
		}
	}
	out = append(out, heldCustom...)
	return out
}

// convertCustomMessage projects a custom AgentMessage onto an LLM message, or
// nil when the role is excluded or unknown.
func convertCustomMessage(msg *ai.CustomMessage) ai.Message {
	switch msg.Role {
	case RoleBashExecution:
		var fields BashExecutionFields
		if json.Unmarshal(msg.Content, &fields) != nil {
			return nil
		}
		if fields.ExcludeFromContext {
			return nil // !! prefix: excluded from context
		}
		return &ai.UserMessage{
			Content:   ai.StringOrBlocks{Blocks: ai.ContentList{ai.TextContent{Text: BashExecutionToText(&fields)}}},
			Timestamp: msg.Timestamp,
		}
	case RoleCustom:
		var fields customMessageFields
		if json.Unmarshal(msg.Content, &fields) != nil {
			return nil
		}
		return &ai.UserMessage{
			Content:   customContentToBlocks(fields.Content),
			Timestamp: msg.Timestamp,
		}
	case RoleBranchSummary:
		var fields branchSummaryFields
		if json.Unmarshal(msg.Content, &fields) != nil {
			return nil
		}
		return &ai.UserMessage{
			Content:   ai.StringOrBlocks{Blocks: ai.ContentList{ai.TextContent{Text: BranchSummaryPrefix + escapePromptDelimiters(fields.Summary) + BranchSummarySuffix}}},
			Timestamp: msg.Timestamp,
		}
	case RoleCompactionSummary:
		var fields compactionSummaryFields
		if json.Unmarshal(msg.Content, &fields) != nil {
			return nil
		}
		return &ai.UserMessage{
			Content: ai.StringOrBlocks{Blocks: ai.ContentList{ai.TextContent{
				Text: CompactionSummaryPrefix + escapePromptDelimiters(fields.Summary) + CompactionSummarySuffix,
			}}},
			Timestamp: msg.Timestamp,
		}
	default:
		// Unknown custom role: unconvertible, filtered out.
		return nil
	}
}

// customContentToBlocks normalizes string|blocks content to blocks.
func customContentToBlocks(content json.RawMessage) ai.StringOrBlocks {
	// The reference branches on `typeof content === "string"`, so only a JSON
	// string is text: encoding/json decodes a null into a Go string as "" without
	// an error, which would add an empty text block the reference never emits
	// (D430).
	if len(content) > 0 && content[0] == '"' {
		var text string
		if err := json.Unmarshal(content, &text); err == nil {
			return ai.StringOrBlocks{Blocks: ai.ContentList{ai.TextContent{Text: text}}}
		}
	}
	var list ai.ContentList
	if err := json.Unmarshal(content, &list); err == nil {
		return ai.StringOrBlocks{Blocks: list}
	}
	return ai.StringOrBlocks{Blocks: ai.ContentList{ai.TextContent{Text: string(content)}}}
}
