package coding

// D871: the background management tools let an agent without a shell list the
// displaced calls still running, read one call's current output, and cancel it.
// Backgrounding is pier-only (D538), so these tools are too; the user's /tasks
// selector (D870) and these tools share the same registry snapshot.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// backgroundToolNames are the registry names the background management feature
// owns.
var backgroundToolNames = []string{"get_background_task", "cancel_background_task"}

// backgroundToolSnippets are the management tools' one-line system prompt
// entries.
var backgroundToolSnippets = map[string]string{
	"get_background_task":    "List running background tool calls or read one call's current output",
	"cancel_background_task": "Cancel a running background tool call by its handle",
}

// backgroundToolGuidelines are the management tools' prompt bullets.
var backgroundToolGuidelines = map[string][]string{
	"get_background_task": {
		"Use get_background_task without a handle to list the running background calls, or with a handle to read that call's current output.",
		"Do not poll get_background_task to wait for a call to finish: a completion notice arrives on its own.",
	},
	"cancel_background_task": {
		"Use cancel_background_task when a running background call is no longer needed; its completion notice still arrives when it stops.",
	},
}

// BackgroundToolOptions configure the background management tools.
type BackgroundToolOptions struct {
	// Agent owns the displaced-call registry. A nil agent leaves the tools inert.
	Agent *agent.Agent
	// Now supplies the clock for elapsed time; nil uses time.Now.
	Now func() time.Time
}

// BackgroundTools builds the background management tools over opts.
func BackgroundTools(opts BackgroundToolOptions) []agent.AgentTool {
	return []agent.AgentTool{getBackgroundTaskTool(opts), cancelBackgroundTaskTool(opts)}
}

func backgroundToolDefinition(tool agent.AgentTool) AgentToolDefinition {
	return AgentToolDefinition{
		Tool:             tool,
		PromptSnippet:    backgroundToolSnippets[tool.Name],
		PromptGuidelines: backgroundToolGuidelines[tool.Name],
	}
}

func backgroundNow(opts BackgroundToolOptions) time.Time {
	if opts.Now != nil {
		return opts.Now()
	}
	return time.Now()
}

// backgroundTaskView is the JSON shape get_background_task returns. Output is
// set only for a single-call lookup, so a list never reads files.
type backgroundTaskView struct {
	Handle     string  `json:"handle"`
	ToolCallID string  `json:"toolCallId"`
	ToolName   string  `json:"toolName"`
	OutputPath string  `json:"outputPath,omitempty"`
	StartedAt  string  `json:"startedAt,omitempty"`
	ElapsedMS  int64   `json:"elapsedMs"`
	Output     *string `json:"output,omitempty"`
}

func newBackgroundTaskView(handle agent.ToolCallHandle, now time.Time, output *string) backgroundTaskView {
	view := backgroundTaskView{
		Handle:     handle.ID,
		ToolCallID: handle.ToolCallID,
		ToolName:   handle.ToolName,
		OutputPath: handle.OutputPath,
		Output:     output,
	}
	if !handle.StartedAt.IsZero() {
		view.StartedAt = handle.StartedAt.UTC().Format(time.RFC3339Nano)
		view.ElapsedMS = max(now.Sub(handle.StartedAt).Milliseconds(), int64(0))
	}
	return view
}

func backgroundToolTextResult(text string, isError bool) agent.AgentToolResult {
	return agent.AgentToolResult{
		Content: []ai.Content{ai.TextContent{Text: text}},
		IsError: isError,
	}
}

func backgroundToolJSONResult(payload []byte) agent.AgentToolResult {
	return agent.AgentToolResult{
		Content: []ai.Content{ai.TextContent{Text: string(payload)}},
		Details: payload,
	}
}

// getBackgroundTaskTool lists active background calls, or reads one call's
// metadata and current output by handle.
func getBackgroundTaskTool(opts BackgroundToolOptions) agent.AgentTool {
	return agent.AgentTool{
		Name:  "get_background_task",
		Label: "Get Background Task",
		Description: "List the running background tool calls in this session, or read one call's metadata and " +
			"current output by its handle. A completion notice still arrives when a running call finishes, so do not poll this tool.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"handle":{"type":"string","description":"Background call handle such as bg-1a2b3c. Omit to list all running calls."}` +
			`},"additionalProperties":false}`),
		Execute: func(_ context.Context, _ string, params json.RawMessage, _ func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			var input struct {
				Handle string `json:"handle"`
			}
			if len(params) > 0 {
				if err := json.Unmarshal(params, &input); err != nil {
					return backgroundToolTextResult(err.Error(), true), nil
				}
			}
			if opts.Agent == nil {
				return backgroundToolTextResult("Background task management is not available in this session.", true), nil
			}
			handle := strings.TrimSpace(input.Handle)
			calls := opts.Agent.BackgroundCalls()
			now := backgroundNow(opts)
			if handle == "" {
				views := make([]backgroundTaskView, 0, len(calls))
				for _, call := range calls {
					views = append(views, newBackgroundTaskView(call, now, nil))
				}
				payload, err := ai.MarshalIndentJSON(views)
				if err != nil {
					return agent.AgentToolResult{}, err
				}
				return backgroundToolJSONResult(payload), nil
			}
			for _, call := range calls {
				if call.ID != handle {
					continue
				}
				output := readBackgroundTaskOutput(call.OutputPath)
				view := newBackgroundTaskView(call, now, &output)
				payload, err := ai.MarshalIndentJSON(view)
				if err != nil {
					return agent.AgentToolResult{}, err
				}
				return backgroundToolJSONResult(payload), nil
			}
			return backgroundToolTextResult(fmt.Sprintf(
				"No running background task with handle %q. It may have finished; its completion notice has the result.", handle), true), nil
		},
	}
}

// cancelBackgroundTaskTool cancels one running background call by handle.
func cancelBackgroundTaskTool(opts BackgroundToolOptions) agent.AgentTool {
	return agent.AgentTool{
		Name:  "cancel_background_task",
		Label: "Cancel Background Task",
		Description: "Cancel a running background tool call by its handle. " +
			"Its completion notice still arrives when the call stops.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"handle":{"type":"string","description":"Background call handle to cancel, such as bg-1a2b3c."}` +
			`},"required":["handle"],"additionalProperties":false}`),
		Execute: func(_ context.Context, _ string, params json.RawMessage, _ func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			var input struct {
				Handle string `json:"handle"`
			}
			if err := json.Unmarshal(params, &input); err != nil {
				return backgroundToolTextResult(err.Error(), true), nil
			}
			handle := strings.TrimSpace(input.Handle)
			if handle == "" {
				return backgroundToolTextResult("Pass the handle of the background call to cancel.", true), nil
			}
			if opts.Agent == nil {
				return backgroundToolTextResult("Background task management is not available in this session.", true), nil
			}
			if !opts.Agent.CancelBackgroundCall(handle) {
				return backgroundToolTextResult(fmt.Sprintf(
					"No running background task with handle %q. It may have finished or already be cancelling.", handle), true), nil
			}
			return backgroundToolTextResult(fmt.Sprintf(
				"Cancellation requested for background call %s. Its completion notice will arrive when it stops.", handle), false), nil
		},
	}
}

// backgroundTaskOutputLimit caps the output get_background_task returns, keeping
// both the start and the end of a large file and leaving the full file at its
// path.
const backgroundTaskOutputLimit = 20 * 1024

// readBackgroundTaskOutput reads path bounded to backgroundTaskOutputLimit bytes.
// A missing or unreadable file reads as empty: the call may not have produced
// output yet. Large files are sampled from both ends without loading them whole.
func readBackgroundTaskOutput(path string) string {
	if path == "" {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return ""
	}
	if info.Size() <= int64(backgroundTaskOutputLimit) {
		data, err := io.ReadAll(io.LimitReader(file, backgroundTaskOutputLimit))
		if err != nil {
			return ""
		}
		return string(data)
	}
	headSize := backgroundTaskOutputLimit / 2
	head := make([]byte, headSize)
	n, _ := io.ReadFull(file, head)
	head = head[:n]
	tailSize := backgroundTaskOutputLimit - headSize
	tail := make([]byte, tailSize)
	m, _ := file.ReadAt(tail, info.Size()-int64(tailSize))
	tail = tail[:m]
	headText := strings.ToValidUTF8(string(head), "")
	tailText := strings.ToValidUTF8(string(tail), "")
	removed := info.Size() - int64(len(headText)+len(tailText))
	return fmt.Sprintf("%s\n…%d bytes truncated…\n%s", headText, removed, tailText)
}

// registerBackgroundTools adds the management tools to the session registry
// when backgrounding is configured. Exposure is the ordinary tool set, so /tools
// can still turn them off.
func (s *AgentSession) registerBackgroundTools() {
	if s.Agent == nil || s.control == nil {
		return
	}
	tools := BackgroundTools(BackgroundToolOptions{Agent: s.Agent})
	s.control.stateMu.Lock()
	defer s.control.stateMu.Unlock()
	for _, tool := range tools {
		if _, ok := s.control.Tools[tool.Name]; ok {
			continue
		}
		s.control.Tools[tool.Name] = backgroundToolDefinition(tool)
	}
}

// withBackgroundToolsActive returns names with every management tool appended
// that is registered and not turned off in /tools.
func (s *AgentSession) withBackgroundToolsActive(names []string) []string {
	active := append([]string{}, names...)
	for _, name := range backgroundToolNames {
		if _, registered := s.control.Tools[name]; !registered {
			continue
		}
		if s.disabledTools[name] || slices.Contains(active, name) {
			continue
		}
		active = append(active, name)
	}
	return active
}
