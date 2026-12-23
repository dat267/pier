package coding

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Port of core/tools/{read,write,ls}.ts (minus the extension wrapper and UI
// renderers, which are host surface). Schemas match the TypeBox-generated
// JSON.

// --- read ---

// ReadToolOptions tune the read tool.
type ReadToolOptions struct {
	// AutoResizeImages resizes images to 2000x2000 max. Default true.
	AutoResizeImages *bool
	// Model returns the model in play, read per call the way upstream reads
	// ctx.model: a session can switch models, and both the image resize limits and
	// the non-vision note depend on the current one. Nil means unknown, which
	// gives the default limits and no note.
	Model func() *ai.Model
}

// ReadToolDetails carries the truncation info.
type ReadToolDetails struct {
	Truncation *TruncationResult `json:"truncation,omitempty"`
	// ImageUnsupportedByModel names the model that was selected when an image was
	// read while it had no image input. Shown to the user only: the model gets
	// pi-ai's placeholder per request, so the stored result stays right after a
	// model switch (read.ts, v1.6.0, #12139).
	ImageUnsupportedByModel *string `json:"imageUnsupportedByModel,omitempty"`
}

// readSchemaJSON mirrors the TypeBox schema.
var readSchemaJSON = mustMarshalJSON(json.RawMessage(`{
	"type": "object",
	"required": ["path"],
	"properties": {
		"path": {"type": "string", "description": "Path to the file to read (relative or absolute)"},
		"offset": {"type": "number", "description": "Line number to start reading from (1-indexed)"},
		"limit": {"type": "number", "description": "Maximum number of lines to read"}
	}
}`))

// ReadToolDescription is upstream's read description.
const ReadToolDescription = "Read the contents of a file. Supports text files and images (jpg, png, gif, webp, bmp). Images are sent as attachments. For text files, output is truncated to 2000 lines or 50KB (whichever is hit first). Use offset/limit for large files. When you need the full file, continue with offset until complete."

// errOperationAborted is the file and search tools' error for a call whose
// context ended (upstream rejects with new Error("Operation aborted")).
var errOperationAborted = errors.New("Operation aborted")

// CreateReadTool builds the read tool.
func CreateReadTool(cwd string, options *ReadToolOptions) agent.AgentTool {
	autoResize := true
	if options != nil && options.AutoResizeImages != nil {
		autoResize = *options.AutoResizeImages
	}
	var modelFor func() *ai.Model
	if options != nil {
		modelFor = options.Model
	}
	return agent.AgentTool{
		Name:                "read",
		Description:         ReadToolDescription,
		Parameters:          readSchemaJSON,
		Label:               "read",
		ConstrainedSampling: preferStrictJSONSchema,
		Execute: func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			var input struct {
				Path   string   `json:"path"`
				Offset *float64 `json:"offset"`
				Limit  *float64 `json:"limit"`
			}
			if err := json.Unmarshal(params, &input); err != nil {
				return agent.AgentToolResult{}, err
			}
			// pi v1.11.0 (0eff2eb14, b6ec42098, 53128d97f): find the file among
			// the path's spellings; messages name the spelling found.
			lookup, lookupErr := FindFile(ctx, ReadCandidates(input.Path, cwd), checkReadAccess)
			if lookupErr != nil {
				return agent.AgentToolResult{}, lookupErr
			}
			if lookup.Kind == FileLookupFailed {
				return agent.AgentToolResult{}, lookup.Error
			}
			absolutePath := lookup.Candidate.AbsolutePath
			shown := lookup.Candidate.Spelling
			// D315: synchronous filesystem calls cannot be interrupted, so sample
			// cancellation at each boundary to prevent a late successful result.
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}

			mimeType, mimeErr := DetectSupportedImageMimeTypeFromFile(absolutePath)
			if mimeErr != nil {
				return agent.AgentToolResult{}, mimeErr
			}
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			if mimeType != "" {
				return readImageFile(ctx, absolutePath, shown, mimeType, autoResize, modelFor)
			}

			startLine := 0.0
			if input.Offset != nil {
				startLine = math.Max(0, *input.Offset-1)
			}
			startLineDisplay := startLine + 1
			// Whole integer ranges stream, so reading a large file costs memory in
			// proportion to the lines shown; other ranges keep whole-file array
			// slicing, whose JavaScript rules define what they select (v1.5.2
			// read.ts isStreamableRange).
			var selection readSelection
			var selectionErr error
			if isStreamableReadRange(input.Offset, input.Limit) {
				limit := (*int)(nil)
				if input.Limit != nil {
					value := int(*input.Limit)
					limit = &value
				}
				selection, selectionErr = selectTextLinesFromStream(ctx, absolutePath, int(startLine), limit)
			} else {
				data, readErr := os.ReadFile(absolutePath)
				if readErr != nil {
					return agent.AgentToolResult{}, readErr
				}
				selection = selectTextLinesFromBuffer(data, startLine, input.Limit)
			}
			if selectionErr != nil {
				return agent.AgentToolResult{}, selectionErr
			}
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			totalFileLines := selection.totalFileLines
			if startLine >= float64(totalFileLines) {
				return agent.AgentToolResult{}, fmt.Errorf("Offset %s is beyond end of file (%d lines total)", formatToolNumber(*input.Offset), totalFileLines)
			}
			// A user-specified limit is honored before truncation.
			userLimitedLines := 0.0
			hasUserLimit := input.Limit != nil
			if hasUserLimit {
				userLimitedLines = math.Min(startLine+*input.Limit, float64(totalFileLines)) - startLine
			}
			truncation := selection.truncation
			var outputText string
			if truncation.FirstLineExceedsLimit {
				firstLineSize := FormatSize(int64(selection.firstLineBytes))
				outputText = fmt.Sprintf("[Line %s is %s, exceeds %s limit. Use bash: sed -n '%sp' %s | head -c %d]",
					formatToolNumber(startLineDisplay), firstLineSize, FormatSize(DefaultMaxBytes), formatToolNumber(startLineDisplay), shown, DefaultMaxBytes)
			} else if truncation.Truncated {
				endLineDisplay := startLineDisplay + float64(truncation.OutputLines) - 1
				nextOffset := endLineDisplay + 1
				outputText = truncation.Content
				if truncation.TruncatedBy == TruncatedByLines {
					outputText += fmt.Sprintf("\n\n[Showing lines %s-%s of %d. Use offset=%s to continue.]",
						formatToolNumber(startLineDisplay), formatToolNumber(endLineDisplay), totalFileLines, formatToolNumber(nextOffset))
				} else {
					outputText += fmt.Sprintf("\n\n[Showing lines %s-%s of %d (%s limit). Use offset=%s to continue.]",
						formatToolNumber(startLineDisplay), formatToolNumber(endLineDisplay), totalFileLines, FormatSize(DefaultMaxBytes), formatToolNumber(nextOffset))
				}
			} else if hasUserLimit && startLine+userLimitedLines < float64(totalFileLines) {
				remaining := float64(totalFileLines) - (startLine + userLimitedLines)
				nextOffset := startLine + userLimitedLines + 1
				outputText = fmt.Sprintf("%s\n\n[%s more lines in file. Use offset=%s to continue.]",
					truncation.Content, formatToolNumber(remaining), formatToolNumber(nextOffset))
			} else {
				outputText = truncation.Content
			}
			var details json.RawMessage
			if truncation.Truncated || truncation.FirstLineExceedsLimit {
				details, _ = ai.MarshalJSON(ReadToolDetails{Truncation: &truncation})
			}
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			return agent.AgentToolResult{
				Content: []ai.Content{ai.TextContent{Text: outputText}},
				Details: details,
			}, nil
		},
	}
}

// nonVisionImageNote is upstream getNonVisionImageNote: a note appended when the
// model cannot accept images at all, so the text says the image will be omitted
// rather than implying it was sent.
func nonVisionImageNote(model *ai.Model) string {
	if model == nil {
		return ""
	}
	if slices.Contains(model.Input, "image") {
		return ""
	}
	return "[Current model does not support images. The image will be omitted from this request.]"
}

// imageResizeOptionsFor resolves the model's resize limits over the defaults, the
// way upstream spreads model.inputLimits.images.resize over DEFAULT_OPTIONS: a
// partially specified block keeps the default for every key it leaves out, and
// so does a key set to 0, which the integer fields cannot tell from an absent
// one (D474).
func imageResizeOptionsFor(model *ai.Model) ImageResizeOptions {
	options := DefaultImageResizeOptions
	if model == nil || model.InputLimits == nil || model.InputLimits.Images == nil {
		return options
	}
	resize := model.InputLimits.Images.Resize
	if resize == nil {
		return options
	}
	if resize.MaxWidth > 0 {
		options.MaxWidth = int(resize.MaxWidth)
	}
	if resize.MaxHeight > 0 {
		options.MaxHeight = int(resize.MaxHeight)
	}
	if resize.MaxBytes > 0 {
		options.MaxBytes = resize.MaxBytes
	}
	if resize.JPEGQuality > 0 {
		options.JPEGQuality = int(resize.JPEGQuality)
	}
	return options
}

// readImageFile prepares an image the way upstream's read tool does. The bytes go
// through ProcessImage, which resizes within the limits (D408: bilinear resampling
// rather than Photon's Lanczos3) or reports an omission message; the processing
// hints and the non-vision note are folded into the text, and the image content
// is attached only when the processing succeeded.
func readImageFile(ctx context.Context, absolutePath, shown, mimeType string, autoResize bool, modelFor func() *ai.Model) (agent.AgentToolResult, error) {
	data, err := os.ReadFile(absolutePath)
	if err != nil {
		return agent.AgentToolResult{}, err
	}
	if ctxErrOf(ctx) != nil {
		return agent.AgentToolResult{}, errOperationAborted
	}
	var model *ai.Model
	if modelFor != nil {
		model = modelFor()
	}
	resizeOptions := imageResizeOptionsFor(model)
	processed := ProcessImage(data, mimeType, &ProcessImageOptions{
		AutoResizeImages: &autoResize,
		ResizeOptions:    &resizeOptions,
	})
	if ctxErrOf(ctx) != nil {
		return agent.AgentToolResult{}, errOperationAborted
	}
	// Name the file: after several reads the model cannot otherwise tell which
	// image is which (read.ts, pi v1.11.0 d1c51309e).
	if !processed.OK {
		text := fmt.Sprintf("Read image file %s [%s]\n%s", shown, mimeType, processed.Message)
		return agent.AgentToolResult{
			Content: []ai.Content{ai.TextContent{Text: text}},
		}, nil
	}
	// The note that the model cannot take images is display state, not model
	// content: the provider already adds its own placeholder per request, so the
	// stored result stays correct after a model switch (read.ts, v1.6.0, #12139).
	details := ReadToolDetails{}
	if nonVisionImageNote(model) != "" {
		id := model.ID
		details.ImageUnsupportedByModel = &id
	}
	var detailsJSON json.RawMessage
	if details.ImageUnsupportedByModel != nil {
		detailsJSON, _ = ai.MarshalJSON(details)
	}
	text := fmt.Sprintf("Read image file %s [%s]", shown, processed.MimeType)
	if len(processed.Hints) > 0 {
		text += "\n" + strings.Join(processed.Hints, "\n")
	}
	return agent.AgentToolResult{
		Content: []ai.Content{
			ai.TextContent{Text: text},
			ai.ImageContent{Data: processed.Data, MimeType: processed.MimeType},
		},
		Details: detailsJSON,
	}, nil
}

// --- write ---

// WriteToolDescription is upstream's write description.
const WriteToolDescription = "Write content to a file. Creates the file if it doesn't exist, overwrites if it does. Automatically creates parent directories."

var writeSchemaJSON = mustMarshalJSON(json.RawMessage(`{
	"type": "object",
	"required": ["path", "content"],
	"properties": {
		"path": {"type": "string", "description": "Path to the file to write (relative or absolute)"},
		"content": {"type": "string", "description": "Content to write to the file"}
	}
}`))

// CreateWriteTool builds the write tool.
func CreateWriteTool(cwd string) agent.AgentTool {
	return agent.AgentTool{
		Name:                "write",
		Description:         WriteToolDescription,
		Parameters:          writeSchemaJSON,
		Label:               "write",
		ConstrainedSampling: preferStrictJSONSchema,
		Execute: func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			var input struct {
				Path    string `json:"path"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal(params, &input); err != nil {
				return agent.AgentToolResult{}, err
			}
			absolutePath := ResolveToCwd(input.Path, cwd)
			dir := filepath.Dir(absolutePath)
			err := WithFileMutationQueue(absolutePath, func() error {
				if ctxErrOf(ctx) != nil {
					return errOperationAborted
				}
				if err := os.MkdirAll(dir, 0o777); err != nil {
					return err
				}
				if ctxErrOf(ctx) != nil {
					return errOperationAborted
				}
				if err := os.WriteFile(absolutePath, []byte(input.Content), 0o666); err != nil {
					return err
				}
				if ctxErrOf(ctx) != nil {
					return errOperationAborted
				}
				return nil
			})
			if err != nil {
				return agent.AgentToolResult{}, err
			}
			return agent.AgentToolResult{
				Content: []ai.Content{ai.TextContent{Text: "Successfully wrote to " + input.Path}},
			}, nil
		},
	}
}

// --- ls ---

// LsToolDetails carries ls truncation info.
type LsToolDetails struct {
	EntryLimitReached *float64          `json:"entryLimitReached,omitempty"`
	Truncation        *TruncationResult `json:"truncation,omitempty"`
}

// LsToolDescription is upstream's ls description.
const LsToolDescription = "List directory contents. Returns entries sorted alphabetically, with '/' suffix for directories. Includes dotfiles. Output is truncated to 500 entries or 50KB (whichever is hit first)."

var lsSchemaJSON = mustMarshalJSON(json.RawMessage(`{
	"type": "object",
	"properties": {
		"path": {"type": "string", "description": "Directory to list (default: current directory)"},
		"limit": {"type": "number", "description": "Maximum number of entries to return (default: 500)"}
	}
}`))

const lsDefaultLimit = 500

// CreateLsTool builds the ls tool.
func CreateLsTool(cwd string) agent.AgentTool {
	return agent.AgentTool{
		Name:        "ls",
		Description: LsToolDescription,
		Parameters:  lsSchemaJSON,
		Label:       "ls",
		Execute: func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			var input struct {
				Path  string   `json:"path"`
				Limit *float64 `json:"limit"`
			}
			if len(params) > 0 {
				if err := json.Unmarshal(params, &input); err != nil {
					return agent.AgentToolResult{}, err
				}
			}
			// pi v1.11.0 (0eff2eb14, b6ec42098, 53128d97f): find the directory
			// among the path's spellings; messages name the place checked.
			lookup, lookupErr := FindExisting(ctx, ReadCandidates(cmp.Or(input.Path, "."), cwd), LocalEntry)
			if lookupErr != nil {
				return agent.AgentToolResult{}, lookupErr
			}
			if lookup.Kind == PathLookupFailed {
				return agent.AgentToolResult{}, LookupFailure(lookup.Candidate, lookup.Error)
			}
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			dirPath := lookup.Candidate.AbsolutePath
			effectiveLimit := float64(lsDefaultLimit)
			if input.Limit != nil {
				// A fractional limit is floored and never below 1: a limit of 0 would
				// list nothing and report an empty directory (pi v1.5.2 ls.ts).
				effectiveLimit = math.Max(1, math.Floor(*input.Limit))
			}
			if lookup.Kind == PathLookupMissing || !PathExists(dirPath) {
				return agent.AgentToolResult{}, fmt.Errorf("Path not found: %s", dirPath)
			}

			// D315: check after synchronous filesystem calls so cancellation cannot
			// let a late directory listing resolve successfully.
			info, err := os.Stat(dirPath)
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			if err != nil {
				if IsAbsence(err) {
					return agent.AgentToolResult{}, fmt.Errorf("Path not found: %s", dirPath)
				}
				return agent.AgentToolResult{}, err
			}
			if !info.IsDir() {
				return agent.AgentToolResult{}, fmt.Errorf("Not a directory: %s", dirPath)
			}
			entries, err := os.ReadDir(dirPath)
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			if err != nil {
				return agent.AgentToolResult{}, fmt.Errorf("Cannot read directory: %s", err.Error())
			}

			// Sort alphabetically, case-insensitively.
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, DecodeUTF8WithReplacement([]byte(entry.Name())))
			}
			sortCaseInsensitive(names)

			var results []string
			entryLimitReached := false
			for _, entry := range names {
				if float64(len(results)) >= effectiveLimit {
					entryLimitReached = true
					break
				}
				fullPath := filepath.Join(dirPath, entry)
				entryInfo, err := os.Stat(fullPath)
				if ctxErrOf(ctx) != nil {
					return agent.AgentToolResult{}, errOperationAborted
				}
				if err != nil {
					continue // skip entries we cannot stat
				}
				suffix := ""
				if entryInfo.IsDir() {
					suffix = "/"
				}
				results = append(results, entry+suffix)
			}

			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			if len(results) == 0 {
				return agent.AgentToolResult{
					Content: []ai.Content{ai.TextContent{Text: "(empty directory)"}},
				}, nil
			}

			rawOutput := strings.Join(results, "\n")
			truncation := TruncateHead(rawOutput, TruncationOptions{MaxLines: uncappedLines})
			output := truncation.Content
			var notices []string
			details := LsToolDetails{}
			if entryLimitReached {
				notices = append(notices, fmt.Sprintf("%s entries limit reached. Use limit=%s for more",
					formatToolNumber(effectiveLimit), formatToolNumber(effectiveLimit*2)))
				details.EntryLimitReached = &effectiveLimit
			}
			if truncation.Truncated {
				notices = append(notices, fmt.Sprintf("%s limit reached", FormatSize(DefaultMaxBytes)))
				details.Truncation = &truncation
			}
			if len(notices) > 0 {
				output += "\n\n[" + strings.Join(notices, ". ") + "]"
			}
			var detailsJSON json.RawMessage
			if len(notices) > 0 {
				detailsJSON, _ = ai.MarshalJSON(details)
			}
			if ctxErrOf(ctx) != nil {
				return agent.AgentToolResult{}, errOperationAborted
			}
			return agent.AgentToolResult{
				Content: []ai.Content{ai.TextContent{Text: output}},
				Details: detailsJSON,
			}, nil
		},
	}
}

func formatToolNumber(value float64) string {
	// Upstream interpolates the number into a template literal, i.e.
	// String(number).
	return ai.JSNumberToString(value)
}

func jsArraySliceIndex(index float64, length int) int {
	index = math.Trunc(index)
	if index < 0 {
		index = math.Max(0, float64(length)+index)
	} else if index > float64(length) {
		index = float64(length)
	}
	return int(index)
}

// sortCaseInsensitive sorts like ls.ts's
// `entries.sort((a, b) => a.toLowerCase().localeCompare(b.toLowerCase()))`:
// root collation of each JavaScript-lowered name, stable so names whose keys
// compare equal keep the order the directory listing produced. The collation
// keys are built once per name instead of once per comparison, which halves the
// allocations and takes a 500-entry listing from 3.9 ms to 3.0 ms (D257 uses the
// same approach for the tui path suggestions).
func sortCaseInsensitive(names []string) {
	keys := make([]string, len(names))
	for index, name := range names {
		keys[index] = ai.JSLower(name)
	}
	order := make([]int, len(names))
	for index := range order {
		order[index] = index
	}
	collator := collate.New(language.Und)
	sort.SliceStable(order, func(i, j int) bool {
		return collator.CompareString(keys[order[i]], keys[order[j]]) < 0
	})
	sorted := make([]string, len(names))
	for position, index := range order {
		sorted[position] = names[index]
	}
	copy(names, sorted)
}

func ctxErrOf(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// mustMarshalJSON panics on marshal failure (schemas are static).
func mustMarshalJSON(v any) json.RawMessage {
	enc, err := ai.MarshalJSON(v)
	if err != nil {
		panic(err)
	}
	return enc
}
