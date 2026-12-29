package coding

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// callBackgroundTool runs one background management tool and returns its text
// and error flag.
func callBackgroundTool(t *testing.T, session *AgentSession, name string, params string) (string, bool) {
	t.Helper()
	session.control.stateMu.Lock()
	definition, ok := session.control.Tools[name]
	session.control.stateMu.Unlock()
	if !ok {
		t.Fatalf("tool %q is not registered", name)
	}
	result, err := definition.Tool.Execute(t.Context(), "call", json.RawMessage(params), nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var text strings.Builder
	for _, block := range result.Content {
		if value, ok := block.(ai.TextContent); ok {
			text.WriteString(value.Text)
		}
	}
	return text.String(), result.IsError
}

// D871: a session with backgrounding enabled registers the management tools
// even when no shell tool is active. The agent can list active calls, read one
// call's live output, and cancel it without a shell. The cancellation still
// produces the ordinary completion notice.
func TestBackgroundToolsListGetAndCancel(t *testing.T) {
	manager, dir := newTestSession(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000}
	started := make(chan struct{})
	cancelled := make(chan struct{})
	slow := agent.AgentTool{
		Name: "slow", Label: "slow", Description: "slow", Parameters: json.RawMessage(`{"type":"object"}`),
		Execute: func(ctx context.Context, _ string, _ json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			onUpdate(agent.AgentToolResult{Content: []ai.Content{ai.TextContent{Text: "working..."}}})
			close(started)
			<-ctx.Done()
			close(cancelled)
			return agent.AgentToolResult{}, ctx.Err()
		},
	}
	reply := func(stop ai.StopReason, content ...ai.Content) *ai.AssistantMessage {
		return &ai.AssistantMessage{API: model.API, Provider: model.Provider, Model: model.ID,
			StopReason: stop, Content: content}
	}
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, ConvertToLlm: ConvertToLlm, Model: model,
		Tools:                []agent.AgentTool{slow},
		BackgroundToolCalls:  func() time.Duration { return 10 * time.Millisecond },
		BackgroundOutputPath: backgroundTestOutputPath(t),
		StreamFn: mockSessionStreamFn(
			reply(ai.StopToolUse, ai.ToolCall{ID: "call-slow", Name: "slow", Arguments: json.RawMessage(`{}`)}),
			reply(ai.StopStop, ai.TextContent{Text: "started"}),
			reply(ai.StopStop, ai.TextContent{Text: "noted"}),
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	for _, name := range []string{"get_background_task", "cancel_background_task"} {
		if !slices.Contains(session.ActiveToolNames(), name) {
			t.Fatalf("active tools = %v, missing %s", session.ActiveToolNames(), name)
		}
	}
	if err := session.PromptText(t.Context(), "go"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	<-started
	calls := session.BackgroundCalls()
	if len(calls) != 1 || calls[0].Handle == "" {
		t.Fatalf("BackgroundCalls = %+v", calls)
	}
	handle := calls[0]
	outputPath := handle.OutputPath
	defer os.Remove(outputPath)
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, _ := os.ReadFile(outputPath)
		if strings.Contains(string(raw), "working...") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("output file never held the streamed text: %q", raw)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// No handle lists the active calls.
	text, isError := callBackgroundTool(t, session, "get_background_task", `{}`)
	if isError {
		t.Fatalf("get_background_task list failed: %s", text)
	}
	var listed []struct {
		Handle     string  `json:"handle"`
		ToolCallID string  `json:"toolCallId"`
		ToolName   string  `json:"toolName"`
		OutputPath string  `json:"outputPath"`
		StartedAt  string  `json:"startedAt"`
		ElapsedMS  int64   `json:"elapsedMs"`
		Output     *string `json:"output"`
	}
	if err := json.Unmarshal([]byte(text), &listed); err != nil {
		t.Fatalf("list result is not JSON: %v\n%s", err, text)
	}
	if len(listed) != 1 || listed[0].Handle != handle.Handle || listed[0].ToolCallID != "call-slow" ||
		listed[0].ToolName != "slow" || listed[0].OutputPath != outputPath || listed[0].StartedAt == "" ||
		listed[0].Output != nil {
		t.Fatalf("list result = %+v", listed)
	}

	// A handle returns metadata plus the current output; the lookup trims the
	// handle like JavaScript String.prototype.trim.
	text, isError = callBackgroundTool(t, session, `get_background_task`, "{\"handle\":\"\\uFEFF"+handle.Handle+"\"}")
	if isError || !strings.Contains(text, handle.Handle) {
		t.Fatalf("BOM-prefixed handle get failed: %s", text)
	}
	text, isError = callBackgroundTool(t, session, "get_background_task", fmt.Sprintf(`{"handle":%q}`, handle.Handle))
	if isError {
		t.Fatalf("get_background_task detail failed: %s", text)
	}
	var detail struct {
		Handle    string `json:"handle"`
		Output    string `json:"output"`
		ElapsedMS int64  `json:"elapsedMs"`
	}
	if err := json.Unmarshal([]byte(text), &detail); err != nil {
		t.Fatalf("detail result is not JSON: %v\n%s", err, text)
	}
	if detail.Handle != handle.Handle || !strings.Contains(detail.Output, "working...") {
		t.Fatalf("detail = %+v", detail)
	}
	if text, isError := callBackgroundTool(t, session, "get_background_task", `{"handle":"bg-missing"}`); !isError || !strings.Contains(text, "bg-missing") {
		t.Fatalf("unknown get = %q (error %v)", text, isError)
	}

	// Cancelling stops the call and leaves the ordinary completion notice.
	text, isError = callBackgroundTool(t, session, "cancel_background_task", fmt.Sprintf(`{"handle":%q}`, handle.Handle))
	if isError || !strings.Contains(text, handle.Handle) {
		t.Fatalf("cancel = %q (error %v)", text, isError)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not reach the running tool's context")
	}
	deadline = time.Now().Add(5 * time.Second)
	for len(session.BackgroundCalls()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("BackgroundCalls after cancel = %+v", session.BackgroundCalls())
		}
		time.Sleep(5 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		noticed := false
		for _, message := range session.Agent.State().Messages {
			if strings.Contains(backgroundNoticeText(message), handle.Handle) {
				noticed = true
				break
			}
		}
		if noticed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancel produced no completion notice")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := session.WaitForIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, isError := callBackgroundTool(t, session, "get_background_task", fmt.Sprintf(`{"handle":%q}`, handle.Handle)); !isError {
		t.Fatalf("get after cancel = %q", text)
	}
	if text, isError := callBackgroundTool(t, session, "cancel_background_task", `{"handle":"bg-missing"}`); !isError {
		t.Fatalf("unknown cancel = %q", text)
	}
}

// D871: the get tool reads a large output file without loading all of it and
// keeps the result valid UTF-8 with both ends visible.
func TestBackgroundTaskOutputReadIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "output.log")
	body := strings.Repeat("é HEAD ", 4000) + "TAIL-MARKER"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := readBackgroundTaskOutput(path)
	if len(got) > backgroundTaskOutputLimit+200 {
		t.Fatalf("output is %d bytes, want about the %d limit", len(got), backgroundTaskOutputLimit)
	}
	if !utf8.ValidString(got) {
		t.Fatal("bounded output is not valid UTF-8")
	}
	if !strings.Contains(got, "HEAD") || !strings.Contains(got, "TAIL-MARKER") || !strings.Contains(got, "bytes truncated") {
		t.Fatalf("bounded output lost an end or the marker: %.200s", got)
	}
	if got := readBackgroundTaskOutput(""); got != "" {
		t.Fatalf("empty path read %q", got)
	}
	if got := readBackgroundTaskOutput(filepath.Join(t.TempDir(), "missing.log")); got != "" {
		t.Fatalf("missing path read %q", got)
	}
}
