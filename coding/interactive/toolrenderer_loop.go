package interactive

// The loop tool's transcript frame. It is a pier-only tool (D537), so it has no
// reference renderer; without one it fell through to the generic MCP frame, which
// dumped the raw argument JSON. This renders what the call means: the interval,
// and the prompt it will repeat.

import (
	"strings"

	"github.com/dat267/pier/tui"
)

// loopRenderers renders the loop tool: the interval and prompt it was given, not
// the argument object.
var loopRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		argsMap := toolArgs(args)
		interval, _ := argString(argsMap, "interval")
		prompt, _ := argString(argsMap, "prompt")
		title := theme.Fg("toolTitle", theme.Bold("loop"))
		summary := strings.Join([]string{"interval=" + interval, "prompt=" + singleLine(prompt)}, " ")
		text.SetText(strings.TrimSpace(title + " " + theme.Fg("muted", summary)))
		return text
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		output := strings.TrimSpace(GetTextOutput(result, context.ShowImages))
		if result.IsError || output == "" {
			text.SetText(renderPlainResult(result, options, theme, context))
			return text
		}
		// A result is one sentence the call frame already implies, so only the
		// text itself draws a body.
		joined := output
		text.SetText(strings.TrimLeft(truncatedOutputLines(joined,
			expandedMaxLines(options, joined, 20), theme), "\n") + truncationSuffix(result.Details, theme))
		return text
	},
}

// singleLine flattens a prompt's whitespace so it renders as one argument. The
// shell and MCP frames never truncate their arguments, so neither does this: the
// frame wraps rather than cutting the user's text.
func singleLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// renderPlainResult is a result frame for a tool whose result is one sentence: the
// text itself, trimmed, with an error kept visible.
func renderPlainResult(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) string {
	output := strings.TrimSpace(GetTextOutput(result, context.ShowImages))
	if output == "" {
		if result.IsError {
			return theme.Fg("toolOutput", "(failed)")
		}
		return ""
	}
	rendered := truncatedOutputLines(output, expandedMaxLines(options, output, 8), theme)
	return rendered + truncationSuffix(result.Details, theme)
}
