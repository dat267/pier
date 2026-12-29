package interactive

// The loop tools' transcript frames. They are pier-only tools (D537), so they
// have no reference renderer; without one they fell through to the generic MCP
// frame, which dumped the raw argument JSON. set_loop renders what the call
// means, the interval and the prompt it will repeat; get_loop renders the state
// it read, which is the whole point of the call.

import (
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// loopSetRenderers renders set_loop: the interval and prompt it was given, not
// the argument object.
var loopSetRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		argsMap := toolArgs(args)
		interval, _ := argString(argsMap, "interval")
		prompt, _ := argString(argsMap, "prompt")
		title := theme.Fg("toolTitle", theme.Bold("set_loop"))
		summary := strings.Join([]string{"interval=" + interval, "prompt=" + singleLine(prompt)}, " ")
		text.SetText(ai.JSTrim(title + " " + theme.Fg("muted", summary)))
		return text
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		output := ai.JSTrim(GetTextOutput(result, context.ShowImages))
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

// loopGetRenderers renders get_loop: the call is the bare name, and the result
// is the loop state it read.
var loopGetRenderers = ToolRenderers{
	RenderCall: func(_ any, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		text.SetText(theme.Fg("toolTitle", theme.Bold("get_loop")))
		return text
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		text.SetText(renderPlainResult(result, options, theme, context))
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
	output := ai.JSTrim(GetTextOutput(result, context.ShowImages))
	if output == "" {
		if result.IsError {
			return theme.Fg("toolOutput", "(failed)")
		}
		return ""
	}
	rendered := truncatedOutputLines(output, expandedMaxLines(options, output, 8), theme)
	return rendered + truncationSuffix(result.Details, theme)
}
