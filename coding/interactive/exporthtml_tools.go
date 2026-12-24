package interactive

import (
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
)

// This file is the producer the export page's `renderedTools` map expects
// (export-html/tool-renderer.ts): a tool whose card is drawn by the transcript's
// own renderer, which for this port means an MCP tool. The page's template draws
// the built-in tools itself; an MCP call has no template branch, so without this
// it fell back to raw JSON.

// exportToolWidth is the column width the pre-rendered cards are laid out for
// (export-html/tool-renderer.ts default).
const exportToolWidth = 100

// renderToolHTMLForExport pre-renders every MCP tool call and result on the
// branch, keyed by tool call id. A renderer that panics is skipped, so the page
// falls back to its structured rendering.
//
// Cost, measured on a session with 300 MCP calls whose results are 40 lines:
// 216ms and 58MB peak RSS, against 8ms and 3MB without the pre-render, and the
// page grows from 799KB to 4MB. That is what drawing the cards costs, and it is
// the reference's cost too; the export runs off the loop, so it is a command's
// latency rather than a stall.
func renderToolHTMLForExport(session *coding.AgentSession, theme *Theme, cwd string) map[string]*renderedToolHTML {
	if session == nil || session.Sessions == nil {
		return nil
	}
	renderers := func(name string) *ToolRenderers {
		if builtin := WithBuiltInRenderers(name, nil); builtin != nil {
			return nil // the template renders built-in cards itself
		}
		label := ""
		if definition := session.GetToolDefinition(name); definition != nil {
			label = definition.Label
		}
		return mcpToolRenderersFor(name, label)
	}

	rendered := map[string]*renderedToolHTML{}
	state := map[string]any{}
	argsByCall := map[string]any{}
	visit := func(branchEntry coding.SessionEntry) error {
		// EachEntry yields file entries in order and hydrates each lazy index
		// shell one at a time (D488), matching the reference's getEntries() walk.
		entry := branchEntry
		if entry.Type != "message" || len(entry.Message) == 0 {
			return nil
		}
		message, err := ai.UnmarshalMessage(entry.Message)
		if err != nil {
			return nil
		}
		switch typed := message.(type) {
		case *ai.AssistantMessage:
			for _, block := range typed.Content {
				call, ok := block.(ai.ToolCall)
				if !ok {
					continue
				}
				definition := renderers(call.Name)
				if definition == nil || definition.RenderCall == nil {
					continue
				}
				argsByCall[call.ID] = call.Arguments
				context := &ToolRenderContext{
					Args: call.Arguments, ToolCallID: call.ID, State: state[call.ID], Cwd: cwd,
					ExecutionStarted: true, ArgsComplete: true, IsPartial: true,
					Expanded: false, ShowImages: false, OutputPad: 1,
				}
				component := safeRenderCall(definition.RenderCall, call.Arguments, theme, context)
				if component == nil {
					continue
				}
				state[call.ID] = context.State
				result := rendered[call.ID]
				if result == nil {
					result = &renderedToolHTML{}
					rendered[call.ID] = result
				}
				result.CallHTML = AnsiLinesToHTML(trimBlankRenderedLines(component.Render(exportToolWidth)))
			}
		case *ai.ToolResultMessage:
			definition := renderers(typed.ToolName)
			if definition == nil || definition.RenderResult == nil {
				return nil
			}
			sortResult := &SortToolResultContent{IsError: typed.IsError, Details: typed.Details}
			for _, block := range typed.Content {
				switch content := block.(type) {
				case ai.TextContent:
					sortResult.Content = append(sortResult.Content, ToolResultContent{Type: "text", Text: content.Text})
				case ai.ImageContent:
					sortResult.Content = append(sortResult.Content, ToolResultContent{Type: "image", Data: content.Data, MimeType: content.MimeType})
				}
			}
			collapsed := renderExportResult(definition, sortResult, false, theme, cwd, state[typed.ToolCallID], typed.ToolCallID, argsByCall[typed.ToolCallID])
			expanded := renderExportResult(definition, sortResult, true, theme, cwd, state[typed.ToolCallID], typed.ToolCallID, argsByCall[typed.ToolCallID])
			// Only create the member when there is something to show: the
			// reference adds a result entry inside `if (rendered)`, so a result
			// that renders nothing leaves the id absent and the page falls back to
			// its structured rendering (D688). A call-only entry is kept.
			if expanded == "" && collapsed == "" {
				return nil
			}
			result := rendered[typed.ToolCallID]
			if result == nil {
				result = &renderedToolHTML{}
				rendered[typed.ToolCallID] = result
			}
			result.ResultHTMLExpanded = expanded
			if collapsed != "" && collapsed != expanded {
				result.ResultHTMLCollapsed = collapsed
			}
		}
		return nil
	}
	_ = session.Sessions.EachEntry(visit)
	if len(rendered) == 0 {
		return nil
	}
	return rendered
}

// renderExportResult renders one result state, returning "" when the renderer
// fails or the component has no content.
func renderExportResult(definition *ToolRenderers, result *SortToolResultContent, expanded bool,
	theme *Theme, cwd string, sharedState any, toolCallID string, args any) string {
	// Upstream's createRenderContext hands a result the call's recorded args and
	// the result's error flag (export-html/tool-renderer.ts renderResult).
	context := &ToolRenderContext{
		Args: args, IsError: result.IsError, ToolCallID: toolCallID, State: sharedState, Cwd: cwd,
		ExecutionStarted: true, ArgsComplete: true, IsPartial: false,
		Expanded: expanded, ShowImages: false, OutputPad: 1,
	}
	component := safeRenderResult(definition.RenderResult, result, ToolRenderResultOptions{Expanded: expanded}, theme, context)
	if component == nil {
		return ""
	}
	return AnsiLinesToHTML(trimBlankRenderedLines(component.Render(exportToolWidth)))
}

// trimBlankRenderedLines drops leading and trailing lines that hold nothing but
// escapes (export-html/tool-renderer.ts trimRenderedResultLines).
func trimBlankRenderedLines(lines []string) []string {
	blank := func(line string) bool { return ai.JSTrim(stripAnsiEscapes(line)) == "" }
	start, end := 0, len(lines)
	for start < end && blank(lines[start]) {
		start++
	}
	for end > start && blank(lines[end-1]) {
		end--
	}
	return lines[start:end]
}

// exportRenderTheme returns the applied theme, or nil when none is initialized
// (an SDK host exporting without a TUI): the pre-rendered map is optional, and
// every renderer falls back to the page's structured rendering.
func exportRenderTheme() *Theme {
	defer func() { _ = recover() }()
	return ActiveTheme()
}
