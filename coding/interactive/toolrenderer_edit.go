package interactive

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync/atomic"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

type editRenderArgs struct {
	Path            string
	FilePath        string
	HasFilePath     bool
	FilePathInvalid bool
	Edits           []coding.Edit
}

// getRenderablePreviewInput extracts the path/edits pair that can be previewed.
func getRenderablePreviewInput(args any) *editRenderArgs {
	decoded := toolArgs(args)
	if decoded == nil {
		return nil
	}
	path, ok := optionalStringArg(decoded, "path")
	if !ok {
		path, ok = optionalStringArg(decoded, "file_path")
	}
	if !ok || path == "" {
		return nil
	}
	edits := parseEditArgs(decoded)
	if len(edits) == 0 {
		return nil
	}
	filePath, hasFilePath, filePathInvalid := "", false, false
	if rawFilePath, present := decoded["file_path"]; present && rawFilePath != nil {
		var ok bool
		filePath, ok = argString(decoded, "file_path")
		hasFilePath = true
		filePathInvalid = !ok
	}
	return &editRenderArgs{Path: path, FilePath: filePath, HasFilePath: hasFilePath,
		FilePathInvalid: filePathInvalid, Edits: edits}
}

func parseEditArgs(decoded map[string]any) []coding.Edit {
	// A usable edits array wins; an unusable one falls through to the legacy
	// oldText/newText pair, like the reference's every() check.
	if rawList, ok := decoded["edits"].([]any); ok && len(rawList) > 0 {
		edits := make([]coding.Edit, 0, len(rawList))
		usable := true
		for _, entry := range rawList {
			editMap, ok := entry.(map[string]any)
			if !ok {
				usable = false
				break
			}
			oldText, oldOK := editMap["oldText"].(string)
			newText, newOK := editMap["newText"].(string)
			if !oldOK || !newOK {
				usable = false
				break
			}
			edits = append(edits, coding.Edit{OldText: oldText, NewText: newText})
		}
		if usable {
			return edits
		}
	}
	oldText, oldOK := decoded["oldText"].(string)
	newText, newOK := decoded["newText"].(string)
	if oldOK && newOK {
		return []coding.Edit{{OldText: oldText, NewText: newText}}
	}
	return nil
}

// optionalStringArg reads a key as a string when its JSON value has that type;
// unlike argString it does not fall through to the next key for a non-string.
func optionalStringArg(decoded map[string]any, key string) (string, bool) {
	value, ok := decoded[key]
	if !ok {
		return "", false
	}
	text, ok := value.(string)
	return text, ok
}

// editHeaderPath mirrors str(args?.file_path ?? args?.path): nil renders
// invalidArgText, while an absent field yields the empty-path fallback.
func editHeaderPath(args any) *string {
	empty := ""
	decoded := toolArgs(args)
	if decoded == nil {
		return &empty
	}
	raw, ok := decoded["file_path"]
	if !ok || raw == nil {
		raw, ok = decoded["path"]
	}
	if !ok || raw == nil {
		return &empty
	}
	if text, ok := raw.(string); ok {
		return &text
	}
	return nil
}

func formatEditCallHeader(rawPath *string, theme *Theme, cwd string) string {
	pathDisplay := RenderToolPath(rawPath, theme, cwd, "")
	return theme.Fg("toolTitle", theme.Bold("edit")) + " " + pathDisplay
}

func formatEditCall(args *editRenderArgs, theme *Theme, cwd string) string {
	var rawPath *string
	if args == nil {
		empty := ""
		rawPath = &empty
	} else if args.HasFilePath {
		if !args.FilePathInvalid {
			path := args.FilePath
			rawPath = &path
		}
	} else {
		path := args.Path
		rawPath = &path
	}
	return formatEditCallHeader(rawPath, theme, cwd)
}

func getEditHeaderBg(preview *editPreview, settledError bool, theme *Theme) func(string) string {
	if preview != nil {
		if preview.Error != "" {
			return func(text string) string { return theme.Bg("toolErrorBg", text) }
		}
		return func(text string) string { return theme.Bg("toolSuccessBg", text) }
	}
	if settledError {
		return func(text string) string { return theme.Bg("toolErrorBg", text) }
	}
	return func(text string) string { return theme.Bg("toolPendingBg", text) }
}

type editPreview struct {
	Diff             string
	FirstChangedLine *int
	Error            string
}

// editPreviewState carries the async diff preview together with the args key
// it belongs to, so one atomic swap publishes both (stage 4: the worker and the
// renderer share state without a lock).
type editPreviewState struct {
	argsKey string
	preview *editPreview
}

type editCallComponent struct {
	*tui.Box
	// preview is swapped atomically by the preview worker; previewPending is the
	// claim flag that stops a second worker from starting.
	preview        atomic.Pointer[editPreviewState]
	previewPending atomic.Bool
	settledError   bool
}

// setPreviewResult stores the async diff preview (worker side).
func (c *editCallComponent) setPreviewResult(requestKey string, preview *editPreview) {
	current := c.preview.Load()
	if current == nil || current.argsKey != requestKey {
		return
	}
	c.preview.Store(&editPreviewState{argsKey: requestKey, preview: preview})
	c.previewPending.Store(false)
}

// snapshotPreview returns a copy of the published preview, or nil.
func (c *editCallComponent) snapshotPreview() *editPreview {
	state := c.preview.Load()
	if state == nil || state.preview == nil {
		return nil
	}
	snapshot := *state.preview
	return &snapshot
}

func (c *editCallComponent) build(headerPath *string, theme *Theme, cwd string, outputPad int) {
	c.SetBgFn(getEditHeaderBg(c.snapshotPreview(), c.settledError, theme))
	// The reference's self shell applies the transcript padding on every build.
	c.SetPaddingX(outputPad)
	c.Clear()
	c.AddChild(tui.NewText(formatEditCallHeader(headerPath, theme, cwd), 0, 0, nil))
	preview := c.snapshotPreview()
	if preview == nil {
		return
	}
	var body string
	if preview.Error != "" {
		body = theme.Fg("error", preview.Error)
	} else {
		body = RenderDiff(preview.Diff, RenderDiffOptions{})
	}
	c.AddChild(tui.NewSpacer(1))
	c.AddChild(tui.NewText(body, 0, 0, nil))
}

var editRenderers = ToolRenderers{
	// Upstream 0.86.1 renders the edit block through the self shell: the
	// block is a single Box(1,1) (one space horizontal padding, one blank
	// line vertical padding), not nested inside the tool content box.
	RenderShell: "self",
	RenderCall: func(args any, theme *Theme, context *ToolRenderContext) tui.Component {
		var component *editCallComponent
		if box, ok := context.LastComponent.(*editCallComponent); ok {
			component = box
		} else if box, ok := context.LastComponent.(*tui.Box); ok {
			component = &editCallComponent{Box: box}
		} else if state, ok := context.State.(*editCallComponent); ok {
			component = state
		} else {
			component = &editCallComponent{Box: tui.NewBox(1, 1, nil)}
			context.State = component
		}
		previewInput := getRenderablePreviewInput(args)
		argsKey := argsKeyFor(previewInput)
		current := component.preview.Load()
		if current == nil || current.argsKey != argsKey {
			component.preview.Store(nil)
			component.preview.Store(&editPreviewState{argsKey: argsKey})
			component.previewPending.Store(false)
			component.settledError = false
		}
		startPreview := context.ArgsComplete && previewInput != nil && component.preview.Load().preview == nil &&
			!component.previewPending.Load()
		if startPreview {
			component.previewPending.Store(true)
		}
		if startPreview {
			request := previewInput
			requestKey := argsKey
			cwd := context.Cwd
			invalidate := context.Invalidate
			post := context.Post
			go func() {
				preview := computeEditsPreview(request.Path, request.Edits, cwd)
				if post != nil {
					// Apply on the owner loop: setPreviewResult and Invalidate touch
					// the component's render tree, which belongs to the caller.
					post(func() {
						component.setPreviewResult(requestKey, preview)
						if invalidate != nil {
							invalidate()
						}
					})
					return
				}
				// No owner-loop seam (standalone renderer/tests): publish the atomic
				// preview state only; the caller re-renders. Touching the render tree
				// here would race a concurrent updateDisplay.
				component.setPreviewResult(requestKey, preview)
			}()
		}
		component.build(editHeaderPath(args), theme, context.Cwd, context.OutputPad)
		return component
	},
	RenderResult: func(result *SortToolResultContent, options ToolRenderResultOptions, theme *Theme, context *ToolRenderContext) tui.Component {
		callComponent, _ := context.State.(*editCallComponent)
		previewInput := getRenderablePreviewInput(context.Args)
		argsKey := argsKeyFor(previewInput)
		var resultDiff string
		var firstChangedLine *int
		hasResultDiff := false
		if !context.IsError {
			if details := toolDetailsFrom[coding.EditToolDetails](result.Details); details != nil {
				resultDiff = details.Diff
				firstChangedLine = details.FirstChangedLine
				// The reference publishes the diff whenever details carry a
				// string, so an empty diff still clears a stale preview error.
				hasResultDiff = true
			}
		}
		headerPath := editHeaderPath(context.Args)
		if callComponent != nil {
			changed := false
			if hasResultDiff {
				callComponent.preview.Store(&editPreviewState{
					argsKey: argsKey,
					preview: &editPreview{Diff: resultDiff, FirstChangedLine: firstChangedLine},
				})
				callComponent.previewPending.Store(false)
				changed = true
			}
			if callComponent.settledError != context.IsError {
				callComponent.settledError = context.IsError
				changed = true
			}
			if changed {
				callComponent.build(headerPath, theme, context.Cwd, context.OutputPad)
			}
		}
		output := formatEditResult(previewInput, callComponent, result, theme, context.IsError)
		component := toolContainerComponent(context)
		component.Clear()
		if output == "" {
			return component
		}
		component.AddChild(tui.NewSpacer(1))
		component.AddChild(tui.NewText(output, context.OutputPad, 0, nil))
		return component
	},
}

func formatEditResult(args *editRenderArgs, callComponent *editCallComponent, result *SortToolResultContent,
	theme *Theme, isError bool) string {
	rawPath := ""
	if args != nil {
		rawPath = args.Path
	}
	var previewDiff string
	var previewError string
	if callComponent != nil {
		if preview := callComponent.snapshotPreview(); preview != nil {
			previewDiff = preview.Diff
			previewError = preview.Error
		}
	}
	if isError {
		// Upstream maps every text block (`c.text || ""`) and joins them, so
		// an empty block still contributes its separator newline.
		var blocks []string
		for _, block := range result.Content {
			if block.Type == "text" {
				blocks = append(blocks, block.Text)
			}
		}
		errorText := strings.Join(blocks, "\n")
		if errorText == "" || errorText == previewError {
			return ""
		}
		return theme.Fg("error", errorText)
	}
	var resultDiff string
	if details := toolDetailsFrom[coding.EditToolDetails](result.Details); details != nil {
		resultDiff = details.Diff
	}
	if resultDiff != "" && resultDiff != previewDiff {
		return RenderDiff(resultDiff, RenderDiffOptions{FilePath: rawPath})
	}
	return ""
}

// computeEditsPreview mirrors computeEditsDiff: read the file, apply the edits
// to the normalized content, and diff (Go is synchronous).
func computeEditsPreview(path string, edits []coding.Edit, cwd string) *editPreview {
	absolutePath := coding.ResolveToCwd(path, cwd)
	// Upstream checks read access first (wrapping its failure) and lets the
	// read itself propagate raw.
	file, err := os.Open(absolutePath)
	if err != nil {
		return &editPreview{Error: coding.EditFileErrorMessage(path, err)}
	}
	rawContent, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil {
		return &editPreview{Error: err.Error()}
	}
	_, content := coding.SplitBom(coding.DecodeUTF8WithReplacement(rawContent))
	normalizedContent := coding.NormalizeToLF(content)
	result, err := coding.ApplyEditsToNormalizedContent(normalizedContent, edits, path)
	if err != nil {
		return &editPreview{Error: err.Error()}
	}
	diff, firstChangedLine, ok := coding.GenerateDiffString(result.BaseContent, result.NewContent, 3)
	if !ok {
		return &editPreview{Diff: "", FirstChangedLine: nil}
	}
	return &editPreview{Diff: diff, FirstChangedLine: &firstChangedLine}
}

// --- registry ---------------------------------------------------------------

func argsKeyFor(args *editRenderArgs) string {
	if args == nil {
		return ""
	}
	encoded, err := json.Marshal(map[string]any{"path": args.Path, "edits": args.Edits})
	if err != nil {
		return ""
	}
	return string(encoded)
}
