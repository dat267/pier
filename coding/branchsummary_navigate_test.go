package coding

import (
	ctxpkg "context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Round 106 tests: branch summarization and session tree navigation.

func sessionWithBranch(t *testing.T) *SessionManager {
	t.Helper()
	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "start"}})
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{
			ai.TextContent{Text: "reading"},
			ai.ToolCall{ID: "call-1", Name: "read", Arguments: json.RawMessage(`{"path":"/tmp/a.txt"}`)},
		},
		StopReason: ai.StopStop,
	})
	manager.AppendMessage(&ai.ToolResultMessage{
		ToolCallID: "call-1", ToolName: "read", Content: ai.UserContentList{ai.TextContent{Text: "file body"}},
	})
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{
			ai.ToolCall{ID: "call-2", Name: "edit", Arguments: json.RawMessage(`{"path":"/tmp/b.txt"}`)},
		},
		StopReason: ai.StopStop,
	})
	return manager
}

func requireEntries(t *testing.T, entries []SessionEntry, min int) []SessionEntry {
	t.Helper()
	if len(entries) < min {
		t.Fatalf("entries = %d, want at least %d", len(entries), min)
	}
	return entries
}

func lastEntry(t *testing.T, entries []SessionEntry) SessionEntry {
	t.Helper()
	if len(entries) == 0 {
		t.Fatal("no session entries")
	}
	return entries[len(entries)-1]
}

func TestNavigateTree(t *testing.T) {
	manager := sessionWithBranch(t)
	entries := requireEntries(t, manager.GetEntries(), 2)
	rootID := entries[0].ID
	leafID := entries[len(entries)-1].ID

	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{}

	// Navigating to the current leaf is a no-op.
	result, err := session.NavigateTree(ctxpkg.Background(), leafID, NavigateTreeOptions{})
	if err != nil || result.Cancelled || result.EditorText != "" {
		t.Fatalf("result = %+v err = %v", result, err)
	}

	// Navigating to the root user message resets the leaf and returns the text.
	result, err = session.NavigateTree(ctxpkg.Background(), rootID, NavigateTreeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.EditorText != "start" {
		t.Fatalf("editorText = %q", result.EditorText)
	}
	if leaf := session.Sessions.GetLeafID(); leaf != nil {
		t.Fatalf("leaf = %v", *leaf)
	}

	// An unknown target is an error.
	if _, err := session.NavigateTree(ctxpkg.Background(), "missing", NavigateTreeOptions{}); err == nil ||
		!strings.Contains(err.Error(), "Entry missing not found") {
		t.Fatalf("err = %v", err)
	}

	// Summarizing requires a model.
	modelless, err := NewAgentSession(&SessionConfig{Cwd: t.TempDir(), Sessions: manager, StreamFn: stubStreamFn})
	if err != nil {
		t.Fatal(err)
	}
	modelless.control = &AgentSessionControl{}
	if _, err := modelless.NavigateTree(ctxpkg.Background(), entries[1].ID, NavigateTreeOptions{Summarize: true}); err == nil ||
		err.Error() != "No model available for summarization" {
		t.Fatalf("err = %v", err)
	}
}

func TestNavigateTreeWithSummary(t *testing.T) {
	manager := sessionWithBranch(t)
	entries := requireEntries(t, manager.GetEntries(), 2)
	rootID := entries[0].ID
	leafID := entries[len(entries)-1].ID

	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{}
	session.CompactionStreamFn = func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: "anthropic", Model: model.ID,
				Content:    ai.ContentList{ai.TextContent{Text: "branch summary body"}},
				StopReason: ai.StopStop,
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
		}()
		return stream
	}

	result, err := session.NavigateTree(ctxpkg.Background(), rootID, NavigateTreeOptions{
		Summarize: true, Label: "explored",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SummaryEntry == nil || !strings.Contains(result.SummaryEntry.Summary, "branch summary body") {
		t.Fatalf("summaryEntry = %+v", result.SummaryEntry)
	}
	// The summary records the branch position it left.
	if result.SummaryEntry.FromID != leafID {
		t.Fatalf("summaryEntry = %+v (wanted fromId %s)", result.SummaryEntry, leafID)
	}
	// The details carry the file lists.
	var details BranchSummaryDetails
	if err := json.Unmarshal(result.SummaryEntry.Details, &details); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(details.ReadFiles, []string{"/tmp/a.txt"}) || !slices.Equal(details.ModifiedFiles, []string{"/tmp/b.txt"}) {
		t.Fatalf("details = %+v, want read a.txt and modified b.txt", details)
	}
	// A label entry follows the summary.
	after := requireEntries(t, session.Sessions.GetEntries(), 1)
	last := lastEntry(t, after)
	if last.Type != "label" || last.Label == nil || *last.Label != "explored" {
		t.Fatalf("last = %+v", last)
	}

	// Without summarize, the label attaches to the target entry.
	if _, err := session.NavigateTree(ctxpkg.Background(), entries[1].ID, NavigateTreeOptions{Label: "target"}); err != nil {
		t.Fatal(err)
	}
	after = requireEntries(t, session.Sessions.GetEntries(), 1)
	last = lastEntry(t, after)
	if last.Type != "label" || last.TargetID != entries[1].ID {
		t.Fatalf("last = %+v", last)
	}
}

// pi v1.4.0 defaults reserveTokens only when it is omitted; an explicit zero
// in branchSummary settings leaves the entire model context available.
func TestNavigateTreeHonorsZeroBranchSummaryReserve(t *testing.T) {
	manager := sessionWithBranch(t)
	rootID := requireEntries(t, manager.GetEntries(), 1)[0].ID
	const longBranchText = "This branch text must remain in summary context. "
	longText := strings.Repeat(longBranchText, 500)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: longText}})

	zero := int64(0)
	settings := NewInMemorySettingsManager(&Settings{
		BranchSummary: &SettingsBranchSummary{ReserveTokens: &zero},
	}, SettingsManagerCreateOptions{})
	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 20000, MaxTokens: 8192},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{Settings: settings}

	calls := 0
	included := false
	session.CompactionStreamFn = func(model *ai.Model, context ai.TranscriptContext, _ *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		calls++
		for _, message := range context.Messages {
			if user, ok := message.(*ai.UserMessage); ok {
				included = strings.Contains(contentTextJoinedNoSep(user.Content), longBranchText)
			}
		}
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: "anthropic", Model: model.ID,
				Content: ai.ContentList{ai.TextContent{Text: "summary"}}, StopReason: ai.StopStop,
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
		}()
		return stream
	}

	if _, err := session.NavigateTree(ctxpkg.Background(), rootID, NavigateTreeOptions{Summarize: true}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !included {
		t.Fatalf("summary calls = %d, long branch text included = %v; want one call with the text", calls, included)
	}
}

func TestRestoreToolsFromTranscript(t *testing.T) {
	manager := newTestSessionManager(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{Tools: map[string]AgentToolDefinition{
		"read": {Tool: testTool("read")},
		"bash": {Tool: testTool("bash")},
	}}
	// The transcript's current system message declares the tools.
	prompt := &ai.SystemMessage{
		Content:    ai.StringOrBlocks{Text: "system"},
		ToolsAdded: []ai.Tool{{Name: "read", Description: "read", Parameters: json.RawMessage(`{}`)}, {Name: "unknown", Parameters: json.RawMessage(`{}`)}},
	}
	manager.AppendMessage(prompt)
	session.RestoreToolsFromTranscript()
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read"}) {
		t.Fatalf("active = %v, want read", names)
	}

	// With no system message in the transcript nothing changes.
	empty := newTestSessionManager(t)
	session2, err := NewAgentSession(&SessionConfig{Cwd: t.TempDir(), Sessions: empty, Model: session.Model(), StreamFn: stubStreamFn})
	if err != nil {
		t.Fatal(err)
	}
	session2.control = &AgentSessionControl{Tools: map[string]AgentToolDefinition{"read": {Tool: testTool("read")}}}
	session2.Agent.SetTools([]agent.AgentTool{testTool("read")})
	session2.RestoreToolsFromTranscript()
	if names := session2.GetActiveToolNames(); !slices.Equal(names, []string{"read"}) {
		t.Fatalf("active = %v, want read", names)
	}
}

func TestNewSessionRestoresToolLoadoutFromTranscript(t *testing.T) {
	// Upstream 6f2f164ab: a default-tools session restores the tool loadout its
	// transcript records once the registry is built, with modifier-only --tools
	// entries applied. Before the fix the constructor only restored when the
	// caller passed no initial tools, which the SDK never does.
	transcript := func(t *testing.T) *SessionManager {
		t.Helper()
		manager := newTestSessionManager(t)
		manager.AppendMessage(&ai.SystemMessage{
			Content:    ai.StringOrBlocks{Text: "system"},
			ToolsAdded: []ai.Tool{{Name: "read", Parameters: json.RawMessage(`{}`)}, {Name: "grep", Parameters: json.RawMessage(`{}`)}},
		})
		return manager
	}
	registry := func() *AgentSessionControl {
		return &AgentSessionControl{Tools: map[string]AgentToolDefinition{
			"read": {Tool: testTool("read")},
			"bash": {Tool: testTool("bash")},
			"grep": {Tool: testTool("grep")},
		}}
	}
	newSession := func(t *testing.T, usesDefault bool, modifiers []string) *AgentSession {
		t.Helper()
		session, err := NewAgentSession(&SessionConfig{
			Cwd: t.TempDir(), Sessions: transcript(t),
			Model:                &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
			StreamFn:             stubStreamFn,
			Tools:                []agent.AgentTool{testTool("read"), testTool("bash")},
			UsesDefaultTools:     usesDefault,
			DefaultToolModifiers: modifiers,
			Control:              registry(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return session
	}

	// A default-tools session keeps the transcript loadout.
	session := newSession(t, true, nil)
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read", "grep"}) {
		t.Fatalf("active = %v; want read,grep", names)
	}
	// Modifier-only --tools entries apply to the restored loadout; an unknown
	// +name is dropped by the registry check.
	session = newSession(t, true, []string{"-grep", "+edit"})
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read"}) {
		t.Fatalf("active = %v; want read", names)
	}
	// An explicit tool list does not restore the transcript loadout.
	session = newSession(t, false, nil)
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read", "bash"}) {
		t.Fatalf("active = %v; want read,bash", names)
	}
}

func TestResumeRestoreKeepsMCPToolsAttachable(t *testing.T) {
	// A transcript loadout can name MCP tools, but the registry does not hold
	// them at construction (the MCP manager attaches them later). The restore
	// drops them for now; AttachExtraTools re-adds them on top of the restored
	// built-ins, so a resumed session still gets its MCP tools.
	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.SystemMessage{
		Content: ai.StringOrBlocks{Text: "system"},
		ToolsAdded: []ai.Tool{
			{Name: "read", Parameters: json.RawMessage(`{}`)},
			{Name: "mcp__docs__echo", Parameters: json.RawMessage(`{}`)},
		},
	})
	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:            &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn:         stubStreamFn,
		Tools:            []agent.AgentTool{testTool("read"), testTool("bash")},
		UsesDefaultTools: true,
		Control: &AgentSessionControl{Tools: map[string]AgentToolDefinition{
			"read": {Tool: testTool("read")},
			"bash": {Tool: testTool("bash")},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read"}) {
		t.Fatalf("active before MCP attach = %v; want read", names)
	}
	session.AttachExtraTools([]agent.AgentTool{testTool("mcp__docs__echo")})
	if names := session.GetActiveToolNames(); !slices.Equal(names, []string{"read", "mcp__docs__echo"}) {
		t.Fatalf("active after MCP attach = %v; want read,mcp__docs__echo", names)
	}
}

// tempAgentDir points the agent dir at a temp directory for the test, so
// persisted session files never land in the repository or home.
func tempAgentDir(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
}

// newTestSessionManager builds a persisted session manager in a temp cwd.
func newTestSessionManager(t *testing.T) *SessionManager {
	t.Helper()
	tempAgentDir(t)
	return NewSessionManager(t.TempDir(), nil)
}

// TestNavigateTreeAbortBranchSummary covers the branch-summary abort
// controller: navigation reports IsCompacting and AbortBranchSummary cancels
// the in-flight summary.
func TestNavigateTreeAbortBranchSummary(t *testing.T) {
	manager := sessionWithBranch(t)
	entries := requireEntries(t, manager.GetEntries(), 1)
	rootID := entries[0].ID

	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{}

	started := make(chan struct{})
	session.CompactionStreamFn = func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		stream := ai.NewAssistantMessageEventStream()
		close(started)
		go func() {
			<-options.Ctx.Done()
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: "anthropic", Model: model.ID,
				StopReason: ai.StopAborted,
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopAborted, Message: message})
		}()
		return stream
	}

	type outcome struct {
		result *NavigateTreeResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := session.NavigateTree(ctxpkg.Background(), rootID, NavigateTreeOptions{Summarize: true})
		done <- outcome{result, err}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		session.AbortBranchSummary()
		t.Fatal("branch summary did not start")
	}
	if !session.IsCompacting() {
		t.Fatal("navigation must report as compacting")
	}
	session.AbortBranchSummary()

	var got outcome
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("navigate tree did not finish after abort")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.result == nil || !got.result.Aborted || !got.result.Cancelled {
		t.Fatalf("result = %+v", got.result)
	}
	if session.IsCompacting() {
		t.Fatal("still compacting after navigation finished")
	}
}

// TestFreshSessionPersistsItsInitialToolDeclaration covers the resume half of a
// fresh default-tools session: the agent seeds the initial tool declaration
// into state but never emits it, so the transcript only held the later deltas
// (goal/MCP tools). A resume restores the loadout from the transcript
// (upstream 6f2f164ab), so it resolved no built-in tools. The constructor now
// persists the initial declaration for a fresh session.
func TestFreshSessionPersistsItsInitialToolDeclaration(t *testing.T) {
	manager := newTestSessionManager(t)
	tools := []agent.AgentTool{
		{Name: "read", Description: "read", Parameters: []byte(`{"type":"object"}`)},
		{Name: "bash", Description: "bash", Parameters: []byte(`{"type":"object"}`)},
	}
	registry := func() *AgentSessionControl {
		return &AgentSessionControl{Tools: map[string]AgentToolDefinition{
			"read": {Tool: tools[0]},
			"bash": {Tool: tools[1]},
		}}
	}
	newSession := func() *AgentSession {
		session, err := NewAgentSession(&SessionConfig{
			Cwd: t.TempDir(), Sessions: manager,
			Model:            &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192},
			StreamFn:         stubStreamFn,
			Tools:            tools,
			UsesDefaultTools: true,
			Control:          registry(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return session
	}

	first := newSession()
	// The declaration is persisted at construction, before the turn runs.
	entries := manager.GetEntries()
	if len(entries) == 0 || entries[0].Type != "message" {
		t.Fatalf("first entry = %+v; want the initial declaration message", entries)
	}
	var declaration struct {
		Role       string `json:"role"`
		ToolsAdded []struct {
			Name string `json:"name"`
		} `json:"toolsAdded"`
	}
	if err := json.Unmarshal(entries[0].Message, &declaration); err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, tool := range declaration.ToolsAdded {
		declared = append(declared, tool.Name)
	}
	if declaration.Role != "system" || !slices.Equal(declared, []string{"read", "bash"}) {
		t.Fatalf("first entry = role %q tools %v; want a system message declaring read,bash", declaration.Role, declaration.ToolsAdded)
	}
	if err := first.PromptText(ctxpkg.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if names := first.GetActiveToolNames(); !slices.Equal(names, []string{"read", "bash"}) {
		t.Fatalf("active after the run = %v; want read,bash", names)
	}

	resumed := newSession()
	if names := resumed.GetActiveToolNames(); !slices.Equal(names, []string{"read", "bash"}) {
		t.Fatalf("resumed active = %v; want read,bash", names)
	}
}

// TestNavigateTreeSummarizesTheSelectedPrompt pins D791. Navigating /tree to a
// user message with "Summarize" moves the new leaf to that message's parent, but
// the entries to summarize were collected up to the selected message. The prompt
// therefore left the context without being summarized: with hello / hi / migrate
// the parser / Done., going back to the second prompt sent the summarizer only
// `[Assistant]: Done.` (pi v1.8.0 12a7ca7ee, resolveTreeNavigationTarget).
//
// Collection is now anchored on the new leaf, so a selected prompt is summarized
// with the rest of the branch. Selecting an assistant message is unchanged.
func TestNavigateTreeSummarizesTheSelectedPrompt(t *testing.T) {
	manager := newTestSessionManager(t)
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}})
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "hi"}}, StopReason: ai.StopStop,
	})
	secondPrompt := manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "migrate the parser body"}})
	manager.AppendMessage(&ai.AssistantMessage{
		API: ai.APIAnthropicMessages, Provider: "anthropic", Model: "m",
		Content: ai.ContentList{ai.TextContent{Text: "Done."}}, StopReason: ai.StopStop,
	})
	firstPrompt := requireEntries(t, manager.GetEntries(), 1)[0].ID

	session, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	session.control = &AgentSessionControl{}
	var captured ai.TranscriptContext
	session.CompactionStreamFn = func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		captured = context
		stream := ai.NewAssistantMessageEventStream()
		go func() {
			message := &ai.AssistantMessage{
				API: ai.APIAnthropicMessages, Provider: "anthropic", Model: model.ID,
				Content:    ai.ContentList{ai.TextContent{Text: "branch summary body"}},
				StopReason: ai.StopStop,
			}
			stream.Push(ai.AssistantMessageEvent{Type: ai.EventDone, Reason: ai.StopStop, Message: message})
		}()
		return stream
	}

	if _, err := session.NavigateTree(ctxpkg.Background(), secondPrompt, NavigateTreeOptions{Summarize: true}); err != nil {
		t.Fatal(err)
	}
	prompted := capturedText(captured)
	if !strings.Contains(prompted, "migrate the parser body") {
		t.Fatalf("summarizer saw %q; the selected prompt must be summarized, not silently dropped", prompted)
	}

	// The first prompt has no parent to move to; it is summarized too.
	captured = ai.TranscriptContext{}
	second, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	second.control = &AgentSessionControl{}
	second.CompactionStreamFn = session.CompactionStreamFn
	if _, err := second.NavigateTree(ctxpkg.Background(), firstPrompt, NavigateTreeOptions{Summarize: true}); err != nil {
		t.Fatal(err)
	}
	if prompted := capturedText(captured); !strings.Contains(prompted, "hello") {
		t.Fatalf("summarizer saw %q; the first prompt must be summarized too", prompted)
	}

	// A user message that is already the leaf still hands its text back: the
	// leaf moves to its parent, so this is not a no-op.
	manager2 := newTestSessionManager(t)
	onlyPrompt := manager2.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "only prompt"}})
	third, err := NewAgentSession(&SessionConfig{
		Cwd: t.TempDir(), Sessions: manager2,
		Model:    &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 8192},
		StreamFn: stubStreamFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	third.control = &AgentSessionControl{}
	result, err := third.NavigateTree(ctxpkg.Background(), onlyPrompt, NavigateTreeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.EditorText != "only prompt" {
		t.Fatalf("editor text = %q; a user message at the leaf must return its text", result.EditorText)
	}
}

// capturedText flattens a captured transcript into one string for assertions.
func capturedText(context ai.TranscriptContext) string {
	var builder strings.Builder
	for _, message := range context.Messages {
		if user, ok := message.(*ai.UserMessage); ok {
			builder.WriteString(contentTextJoinedNoSep(user.Content))
			builder.WriteString("\n")
		}
		if assistant, ok := message.(*ai.AssistantMessage); ok {
			for _, block := range assistant.Content {
				if text, ok := block.(ai.TextContent); ok {
					builder.WriteString(text.Text)
					builder.WriteString("\n")
				}
			}
		}
	}
	return builder.String()
}

// pi v1.10.0 23b38e60d core/agent-session.ts:4215 looks the target up and
// returns the leaf no-op before it requires a model for summarization. The port
// required the model first, so navigating to the entry that is already the leaf
// with summarize on a session without a model threw instead of returning, and an
// unknown target reported the model error instead of the entry error.
func TestNavigateTreeChecksTheTargetBeforeTheModel(t *testing.T) {
	manager := sessionWithBranch(t)
	session, err := NewAgentSession(&SessionConfig{Cwd: t.TempDir(), Sessions: manager, StreamFn: stubStreamFn})
	if err != nil {
		t.Fatal(err)
	}
	if session.HasModel() {
		t.Fatal("the fixture must have no model")
	}
	leaf := manager.GetLeafID()
	if leaf == nil {
		t.Fatal("the fixture has no leaf")
	}
	label := "checkpoint"
	labelID, err := manager.AppendLabelChange(*leaf, &label)
	if err != nil {
		t.Fatal(err)
	}
	// A label entry is not a user or custom message, so selecting it leaves the
	// leaf where it is: the no-op path.
	result, err := session.NavigateTree(ctxpkg.Background(), labelID, NavigateTreeOptions{Summarize: true})
	if err != nil {
		t.Fatalf("no-op navigation without a model = %v", err)
	}
	if result.Cancelled || result.SummaryEntry != nil || result.EditorText != "" {
		t.Fatalf("no-op result = %+v", result)
	}
	// An unknown target names the entry, not the missing model.
	if _, err := session.NavigateTree(ctxpkg.Background(), "no-such-entry", NavigateTreeOptions{Summarize: true}); err == nil ||
		err.Error() != "Entry no-such-entry not found" {
		t.Fatalf("unknown target error = %v, want the entry error", err)
	}
}
