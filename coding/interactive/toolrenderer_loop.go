package interactive

// The scheduled-prompt tools' transcript frames. They are pier-only tools (D537),
// so they have no reference renderer; without one they fell through to the
// generic MCP frame, which dumped the raw argument JSON. These render what the
// call means: the schedule, and the prompt it will run.

import (
	"math"
	"strconv"
	"strings"

	"github.com/dat267/pier/tui"
)

// loopRenderers renders the loop tool: the action it took, and the interval or
// job it names, not the argument object.
var loopRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		argsMap := toolArgs(args)
		action, _ := argString(argsMap, "action")
		title := theme.Fg("toolTitle", theme.Bold("loop"))
		summary := ""
		switch action {
		case "schedule":
			interval, _ := argString(argsMap, "interval")
			prompt, _ := argString(argsMap, "prompt")
			recurring := true
			if value, ok := argsMap["recurring"].(bool); ok {
				recurring = value
			}
			parts := []string{"interval=" + interval}
			if !recurring {
				parts = append(parts, "once")
			}
			parts = append(parts, "prompt="+singleLine(prompt))
			summary = strings.Join(parts, " ")
		case "cancel":
			id, _ := argString(argsMap, "id")
			summary = "job " + id
		case "pace":
			if seconds, ok := argsMap["delay_seconds"].(float64); ok && seconds > 0 {
				summary = humanDelay(seconds)
			}
		}
		heading := title
		if action != "" {
			heading += " " + theme.Fg("toolOutput", action)
		}
		text.SetText(strings.TrimSpace(heading + " " + theme.Fg("muted", summary)))
		return text
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		output := strings.TrimSpace(GetTextOutput(result, context.ShowImages))
		if result.IsError || output == "" {
			text.SetText(renderPlainResult(result, options, theme, context))
			return text
		}
		// A listing is one row per job; the other actions answer in a sentence the
		// call frame already implies, so only errors and lists draw a body.
		var lines []string
		for _, line := range strings.Split(output, "\n") {
			lines = append(lines, compactJobRow(line))
		}
		joined := strings.Join(lines, "\n")
		text.SetText(strings.TrimLeft(truncatedOutputLines(joined,
			expandedMaxLines(options, joined, 20), theme), "\n") + truncationSuffix(result.Details, theme))
		return text
	},
}

// compactJobRow shortens one job row for a frame: the next-run timestamp is noise
// next to the schedule, and the prompt is cut so a job stays one line.
func compactJobRow(row string) string {
	trimmed := strings.TrimSpace(row)
	if trimmed == "" {
		return ""
	}
	// "<id> — <schedule> (<kind>), next run <time>: <prompt>"
	if at := strings.Index(trimmed, ", next run "); at >= 0 {
		rest := trimmed[at:]
		if colon := strings.Index(rest, ": "); colon >= 0 {
			trimmed = trimmed[:at] + ": " + singleLine(rest[colon+2:])
		}
	}
	return trimmed
}

// singleLine flattens a prompt's whitespace so it renders as one argument. The
// shell and MCP frames never truncate their arguments, so neither does this: the
// frame wraps rather than cutting the user's text.
func singleLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// humanDelay renders a wakeup delay given in seconds. It works on the float
// rather than a time.Duration, whose nanosecond count wraps for a delay past
// about 292 years.
func humanDelay(seconds float64) string {
	whole := math.Floor(seconds)
	switch {
	case whole >= 3600 && math.Mod(whole, 3600) == 0:
		return plural(whole/3600, "hour")
	case whole >= 60:
		return plural(math.Floor(whole/60), "minute")
	default:
		return plural(whole, "second")
	}
}

// plural renders "<n> <unit>", with an s for anything but one.
func plural(count float64, unit string) string {
	if count == 1 {
		return "1 " + unit
	}
	return strconv.FormatFloat(count, 'f', -1, 64) + " " + unit + "s"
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
