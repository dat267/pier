package interactive

// The background task tools' transcript frames (D871). They are pier-only
// tools, so they have no reference renderer; without one they fell through to
// the generic MCP frame, which dumped the argument and result JSON. The call
// header shows the handle, and the result renders task rows or one task's
// output as text.

import (
	"encoding/json"
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// backgroundTaskFrame is the JSON shape of a get_background_task result. The
// list result is an array of these; the detail result is one object with an
// output field.
type backgroundTaskFrame struct {
	Handle     string  `json:"handle"`
	ToolName   string  `json:"toolName"`
	OutputPath string  `json:"outputPath"`
	StartedAt  string  `json:"startedAt"`
	ElapsedMS  int64   `json:"elapsedMs"`
	Output     *string `json:"output"`
}

var backgroundGetRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		return backgroundTaskCall("get_background_task", args, theme, context)
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		if result == nil {
			return text
		}
		if result.IsError {
			text.SetText(renderPlainResult(result, options, theme, context))
			return text
		}
		raw := ai.JSTrim(GetTextOutput(result, context.ShowImages))
		if rendered, ok := renderBackgroundTaskResult(raw, options, theme); ok {
			text.SetText(rendered)
			return text
		}
		text.SetText(renderPlainResult(result, options, theme, context))
		return text
	},
}

var backgroundCancelRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		return backgroundTaskCall("cancel_background_task", args, theme, context)
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		output := ai.JSTrim(GetTextOutput(result, context.ShowImages))
		if result.IsError || output == "" {
			text.SetText(renderPlainResult(result, options, theme, context))
			return text
		}
		text.SetText(strings.TrimLeft(truncatedOutputLines(output,
			expandedMaxLines(options, output, 20), theme), "\n") + truncationSuffix(result.Details, theme))
		return text
	},
}

func backgroundTaskCall(name string, args any, theme *Theme, context *ToolRenderContext) tui.Component {
	text := toolTextComponent(context)
	title := theme.Fg("toolTitle", theme.Bold(name))
	argsMap := toolArgs(args)
	handle, _ := argString(argsMap, "handle")
	handle = ai.JSTrim(handle)
	if handle == "" {
		text.SetText(title)
		return text
	}
	text.SetText(title + " " + theme.Fg("muted", tui.SanitizeUntrustedText(handle)))
	return text
}

func renderBackgroundTaskResult(raw string, options ToolRenderResultOptions, theme *Theme) (string, bool) {
	if raw == "" {
		return "", false
	}
	switch raw[0] {
	case '[':
		var tasks []backgroundTaskFrame
		if json.Unmarshal([]byte(raw), &tasks) != nil {
			return "", false
		}
		if len(tasks) == 0 {
			return theme.Fg("muted", "No background tasks running."), true
		}
		lines := make([]string, 0, len(tasks)*2)
		for _, task := range tasks {
			lines = append(lines, formatBackgroundTaskLine(task, theme))
			if task.OutputPath != "" {
				lines = append(lines, "  "+theme.Fg("dim", tui.SanitizeUntrustedText(task.OutputPath)))
			}
		}
		return strings.Join(lines, "\n"), true
	case '{':
		var task backgroundTaskFrame
		if json.Unmarshal([]byte(raw), &task) != nil {
			return "", false
		}
		lines := []string{formatBackgroundTaskLine(task, theme)}
		if task.OutputPath != "" {
			lines = append(lines, "  "+theme.Fg("dim", tui.SanitizeUntrustedText(task.OutputPath)))
		}
		if task.Output == nil {
			return strings.Join(lines, "\n"), true
		}
		output := tui.SanitizeUntrustedText(strings.TrimRight(*task.Output, "\n"))
		if output == "" {
			lines = append(lines, theme.Fg("muted", "(no output yet)"))
		} else {
			lines = append(lines, strings.TrimLeft(truncatedOutputLines(output,
				expandedMaxLines(options, output, 20), theme), "\n"))
		}
		return strings.Join(lines, "\n"), true
	default:
		return "", false
	}
}

func formatBackgroundTaskLine(task backgroundTaskFrame, theme *Theme) string {
	handle := tui.SanitizeUntrustedText(task.Handle)
	if handle == "" {
		handle = "(unknown)"
	}
	line := theme.Bold(handle)
	if task.ToolName != "" {
		line += " " + theme.Fg("dim", "("+tui.SanitizeUntrustedText(task.ToolName)+")")
	}
	if task.StartedAt != "" || task.ElapsedMS > 0 {
		line += theme.Fg("muted", " running for "+formatDuration(float64(task.ElapsedMS)))
	}
	return line
}
