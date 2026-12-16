package interactive

import (
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

func formatSearchResult(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme,
	showImages bool, maxLines int) string {
	return formatSearchResultDetails(result, options, theme, showImages, maxLines, result.Details)
}

func formatSearchResultDetails(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme,
	showImages bool, maxLines int, details any) string {
	output := ai.JSTrim(GetTextOutput(result, showImages))
	text := truncatedOutputLines(output, expandedMaxLines(options, output, maxLines), theme)
	return text + truncationSuffix(details, theme)
}

// --- grep / find ------------------------------------------------------------

func formatGrepCall(args map[string]any, theme *Theme) string {
	pattern, patternOK := argString(args, "pattern")
	rawPath, pathOK := argString(args, "path")
	glob, _ := argString(args, "glob")
	invalidArg := invalidArgText(theme)
	path := "."
	if !pathOK {
		path = ""
	} else if rawPath != "" {
		path = ShortenPath(rawPath)
	}
	text := theme.Fg("toolTitle", theme.Bold("grep")) + " "
	if !patternOK {
		text += invalidArg
	} else {
		text += theme.Fg("accent", "/"+pattern+"/")
	}
	if !pathOK {
		text += theme.Fg("toolOutput", " in "+invalidArg)
	} else {
		text += theme.Fg("toolOutput", " in "+path)
	}
	if glob != "" {
		text += theme.Fg("toolOutput", " ("+glob+")")
	}
	// Upstream tests `limit !== undefined` and interpolates the raw value, so a
	// string or null limit is labelled too.
	if limit, ok := args["limit"]; ok {
		text += theme.Fg("toolOutput", " limit "+ai.JSValueToString(limit))
	}
	return text
}

var grepRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		text.SetText(formatGrepCall(toolArgs(args), theme))
		return text
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		text.SetText(formatSearchResultDetails(result, options, theme, context.ShowImages, 15,
			decodedToolDetails[coding.GrepToolDetails](result.Details)))
		return text
	},
}

func formatFindCall(args map[string]any, theme *Theme) string {
	pattern, patternOK := argString(args, "pattern")
	rawPath, pathOK := argString(args, "path")
	invalidArg := invalidArgText(theme)
	text := theme.Fg("toolTitle", theme.Bold("find")) + " "
	if !patternOK {
		text += invalidArg
	} else {
		text += theme.Fg("accent", pattern)
	}
	if !pathOK {
		text += theme.Fg("toolOutput", " in "+invalidArg)
	} else {
		shown := "."
		if rawPath != "" {
			shown = ShortenPath(rawPath)
		}
		text += theme.Fg("toolOutput", " in "+shown)
	}
	if limit, ok := args["limit"]; ok {
		text += theme.Fg("toolOutput", " (limit "+ai.JSValueToString(limit)+")")
	}
	return text
}

var findRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		text.SetText(formatFindCall(toolArgs(args), theme))
		return text
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		text := toolTextComponent(context)
		text.SetText(formatSearchResultDetails(result, options, theme, context.ShowImages, 20,
			decodedToolDetails[coding.FindToolDetails](result.Details)))
		return text
	},
}
