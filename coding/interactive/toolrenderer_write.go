package interactive

import (
	"fmt"
	"strings"

	"github.com/dat267/pier/tui"
)

// writePartialFullHighlightLines is the prefix re-highlighted during streaming.
const writePartialFullHighlightLines = 50

type writeHighlightCache struct {
	rawPath string
	lang    string
	// theme is the concrete theme the lines were colored for; ActiveTheme is a
	// stable live handle (D166), so the concrete pointer is what changes on a
	// switch, as the reference's CodeHighlighter theme check does.
	theme            *Theme
	rawContent       string
	normalizedLines  []string
	highlightedLines []string
	// complete marks a full highlight for complete arguments; the streaming
	// path leaves the tail line-highlighted until args complete.
	complete bool
}

func highlightSingleLine(line string, lang string) string {
	highlighted := highlightCode(line, lang, ActiveTheme())
	if len(highlighted) > 0 {
		return highlighted[0]
	}
	return ""
}

func rebuildWriteHighlightCacheFull(rawPath string, hasRawPath bool, fileContent string) *writeHighlightCache {
	if !hasRawPath {
		return nil
	}
	lang, ok := GetLanguageFromPath(rawPath)
	if !ok {
		return nil
	}
	normalized := replaceTabs(normalizeDisplayText(fileContent))
	return &writeHighlightCache{
		rawPath: rawPath, lang: lang, theme: CurrentTheme(), rawContent: fileContent,
		normalizedLines:  strings.Split(normalized, "\n"),
		highlightedLines: highlightCode(normalized, lang, ActiveTheme()),
	}
}

func updateWriteHighlightCacheIncremental(cache *writeHighlightCache, rawPath string, hasRawPath bool,
	fileContent string) *writeHighlightCache {
	if !hasRawPath {
		return nil
	}
	lang, ok := GetLanguageFromPath(rawPath)
	if !ok {
		return nil
	}
	if cache == nil {
		return rebuildWriteHighlightCacheFull(rawPath, hasRawPath, fileContent)
	}
	// A theme switch between two deltas has to re-highlight: only the first
	// writePartialFullHighlightLines lines are recolored per delta, so the tail
	// would otherwise keep the previous theme's colors (D680).
	if cache.lang != lang || cache.rawPath != rawPath || cache.theme != CurrentTheme() {
		return rebuildWriteHighlightCacheFull(rawPath, hasRawPath, fileContent)
	}
	if !strings.HasPrefix(fileContent, cache.rawContent) {
		return rebuildWriteHighlightCacheFull(rawPath, hasRawPath, fileContent)
	}
	if len(fileContent) == len(cache.rawContent) {
		return cache
	}
	delta := replaceTabs(normalizeDisplayText(fileContent[len(cache.rawContent):]))
	cache.rawContent = fileContent
	if len(cache.normalizedLines) == 0 {
		cache.normalizedLines = append(cache.normalizedLines, "")
		cache.highlightedLines = append(cache.highlightedLines, "")
	}
	segments := strings.Split(delta, "\n")
	lastIndex := len(cache.normalizedLines) - 1
	cache.normalizedLines[lastIndex] += segments[0]
	cache.highlightedLines[lastIndex] = highlightSingleLine(cache.normalizedLines[lastIndex], cache.lang)
	for _, segment := range segments[1:] {
		cache.normalizedLines = append(cache.normalizedLines, segment)
		cache.highlightedLines = append(cache.highlightedLines, highlightSingleLine(segment, cache.lang))
	}
	prefixCount := min(writePartialFullHighlightLines, len(cache.normalizedLines))
	if prefixCount > 0 {
		prefixSource := strings.Join(cache.normalizedLines[:prefixCount], "\n")
		prefixHighlighted := highlightCode(prefixSource, cache.lang, ActiveTheme())
		for i := range prefixCount {
			if i < len(prefixHighlighted) {
				cache.highlightedLines[i] = prefixHighlighted[i]
			} else {
				cache.highlightedLines[i] = highlightSingleLine(cache.normalizedLines[i], cache.lang)
			}
		}
	}
	return cache
}

func formatWriteCall(args map[string]any, options ToolRenderResultOptions, theme *Theme,
	cache *writeHighlightCache, cwd string) string {
	rawPath, hasRawPath := argString(args, "file_path", "path")
	fileContent, hasContent := argString(args, "content")
	var pathArg *string
	if hasRawPath {
		pathArg = &rawPath
	}
	pathDisplay := RenderToolPath(pathArg, theme, cwd, "")
	text := theme.Fg("toolTitle", theme.Bold("write")) + " " + pathDisplay
	if !hasContent {
		text += "\n\n" + theme.Fg("error", "[invalid content arg - expected string]")
	} else if fileContent != "" {
		lang, hasLang := GetLanguageFromPath(rawPath)
		var renderedLines []string
		if hasLang && cache != nil {
			renderedLines = cache.highlightedLines
		} else if hasLang {
			renderedLines = highlightCode(replaceTabs(normalizeDisplayText(fileContent)), lang, ActiveTheme())
		} else {
			renderedLines = strings.Split(normalizeDisplayText(fileContent), "\n")
		}
		lines := trimTrailingEmptyLines(renderedLines)
		totalLines := len(lines)
		maxLines := 10
		if options.Expanded {
			maxLines = len(lines)
		}
		displayLines := lines
		if len(displayLines) > maxLines {
			displayLines = displayLines[:maxLines]
		}
		remaining := len(lines) - len(displayLines)
		parts := make([]string, 0, len(displayLines))
		for _, line := range displayLines {
			if hasLang {
				parts = append(parts, line)
			} else {
				parts = append(parts, theme.Fg("toolOutput", replaceTabs(line)))
			}
		}
		text += "\n\n" + strings.Join(parts, "\n")
		if remaining > 0 {
			text += theme.Fg("muted", fmt.Sprintf("\n... (%d more lines, %d total,", remaining, totalLines)) +
				" " + KeyHint("app.tools.expand", "to expand") + theme.Fg("muted", ")")
		}
	}
	return text
}

type writeCallComponent struct {
	*tui.Text
	cache *writeHighlightCache
}

var writeRenderers = ToolRenderers{
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		decoded := toolArgs(args)
		rawPath, hasRawPath := argString(decoded, "file_path", "path")
		fileContent, hasContent := argString(decoded, "content")
		var component *writeCallComponent
		if existing, ok := context.LastComponent.(*writeCallComponent); ok {
			component = existing
		} else {
			component = &writeCallComponent{Text: tui.NewText("", 0, 0, nil)}
		}
		if hasContent {
			// upstream clears the streaming cache for a complete call and lets
			// the component's CodeHighlighter memo serve repeated renders, so
			// an unchanged complete call is highlighted once. A cached partial
			// result is not equivalent: lines after the refreshed prefix were
			// highlighted one line at a time, so the complete call must rebuild.
			if cache := component.cache; context.ArgsComplete && cache != nil && cache.complete &&
				cache.rawPath == rawPath && cache.rawContent == fileContent && cache.theme == CurrentTheme() {
				// Reuse the highlighting of the same complete content.
			} else if context.ArgsComplete {
				component.cache = rebuildWriteHighlightCacheFull(rawPath, hasRawPath, fileContent)
				if component.cache != nil {
					component.cache.complete = true
				}
			} else {
				component.cache = updateWriteHighlightCacheIncremental(component.cache, rawPath, hasRawPath, fileContent)
				if component.cache != nil {
					component.cache.complete = false
				}
			}
		} else {
			component.cache = nil
		}
		component.SetText(formatWriteCall(decoded, ToolRenderResultOptions{
			Expanded: context.Expanded, IsPartial: context.IsPartial,
		}, theme, component.cache, context.Cwd))
		return component
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		output := formatWriteResult(result, context.IsError, theme)
		if output == "" {
			component := toolContainerComponent(context)
			component.Clear()
			return component
		}
		text := toolTextComponent(context)
		text.SetText(output)
		return text
	},
}

// formatWriteResult renders a write error; a successful write renders nothing
// (upstream formatWriteResult).
func formatWriteResult(result *SortToolResultContent, isError bool, theme *Theme) string {
	if !isError {
		return ""
	}
	// Upstream maps every text block (`c.text || ""`) and joins them, so an
	// empty block still contributes its separator newline.
	var blocks []string
	for _, block := range result.Content {
		if block.Type == "text" {
			blocks = append(blocks, block.Text)
		}
	}
	output := strings.Join(blocks, "\n")
	if output == "" {
		return ""
	}
	return "\n" + theme.Fg("error", output)
}

// --- edit -------------------------------------------------------------------
