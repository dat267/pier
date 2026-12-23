package coding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Port of core/tools/edit.ts.

// nodeErrorCode maps a filesystem error to Node's `error.code` string, the form
// upstream reports (`Error code: ${error.code}`).
func nodeErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		switch errno {
		case syscall.EPERM:
			return "EPERM"
		case syscall.EISDIR:
			return "EISDIR"
		case syscall.ENOTDIR:
			return "ENOTDIR"
		case syscall.ELOOP:
			return "ELOOP"
		case syscall.ENAMETOOLONG:
			return "ENAMETOOLONG"
		case syscall.EROFS:
			return "EROFS"
		case syscall.ENOSPC:
			return "ENOSPC"
		case syscall.EMFILE:
			return "EMFILE"
		case syscall.ENFILE:
			return "ENFILE"
		}
	}
	if os.IsNotExist(err) {
		return "ENOENT"
	}
	if os.IsPermission(err) {
		return "EACCES"
	}
	return ""
}

// EditFileErrorMessage is upstream's `Could not edit file: ${path}.
// ${errorMessage}.`, where errorMessage is `Error code: ${error.code}` when the
// error carries a code and String(error) otherwise.
func EditFileErrorMessage(path string, err error) string {
	if code := nodeErrorCode(err); code != "" {
		return fmt.Sprintf("Could not edit file: %s. Error code: %s.", path, code)
	}
	return fmt.Sprintf("Could not edit file: %s. %v.", path, err)
}

// editFileRefusalError matches edit.ts's access preflight: a file the process
// may not read or write is refused with `Could not edit file: <path>. Error
// code: <code>.` instead of the platform's read or write error. Other
// failures stay raw, as they do upstream when access succeeds and the read or
// write itself fails.
func editFileRefusalError(path string, err error) error {
	switch nodeErrorCode(err) {
	case "EACCES", "EPERM", "EROFS":
		return errors.New(EditFileErrorMessage(path, err))
	}
	return err
}

// EditToolDetails carries the edit's diff and patch.
type EditToolDetails struct {
	// Diff is the display-oriented diff of the changes made.
	Diff string `json:"diff"`
	// Patch is the standard unified patch.
	Patch string `json:"patch"`
	// FirstChangedLine is the first change's line number in the new file.
	FirstChangedLine *int `json:"firstChangedLine,omitempty"`
}

// EditToolDescription is upstream's edit description.
const EditToolDescription = "Edit a single file using exact text replacement. Every edits[].oldText must match a unique, non-overlapping region of the original file. If two changes affect the same block or nearby lines, merge them into one edit instead of emitting overlapping edits. Do not include large unchanged regions just to connect distant changes."

// EditToolSystemPromptContribution is the edit prompt contribution.
const EditToolSystemPromptContribution = "Make precise file edits with exact text replacement, including multiple disjoint edits in one call"

// EditToolSystemPromptGuidelines are the edit prompt guidelines.
var EditToolSystemPromptGuidelines = []string{
	"Use edit for targeted changes. Batch changes to one file in a single call.",
	"Each edits[].oldText must exactly and uniquely match the original file. Keep matches short and non-overlapping; merge nearby changes without including large unchanged regions.",
}

// The nested edit schema keeps TypeBox's object and property insertion order.
var editSchema = mustMarshalJSON(json.RawMessage(`{
	"type": "object",
	"required": ["path", "edits"],
	"properties": {
		"path": {"type": "string", "description": "Path to the file to edit (relative or absolute)"},
		"edits": {
			"type": "array",
			"items": {
				"type": "object",
				"required": ["oldText", "newText"],
				"properties": {
					"oldText": {"type": "string", "description": "Exact text for one targeted replacement. It must be unique in the original file and must not overlap with any other edits[].oldText in the same call."},
					"newText": {"type": "string", "description": "Replacement text for this targeted edit."}
				}
			},
			"description": "One or more targeted replacements. Each edit is matched against the original file, not incrementally. Do not include overlapping or nested edits. If two changes touch the same block or nearby lines, merge them into one edit instead."
		}
	}
}`))

// PrepareEditArguments ports the edit tool's prepareArguments shim: JSON-
// string edits arrays, single-edit objects, and the legacy oldText/newText
// shape all normalize to the edits[] array. The prepared object keeps the
// caller's key order (upstream spreads the input and overwrites edits in
// place), which RPC tool_execution_start args expose.
func PrepareEditArguments(input json.RawMessage) json.RawMessage {
	keys, args, err := readJSONObjectOrdered(bytes.TrimSpace(input))
	if err != nil {
		return input
	}
	order := append([]string{}, keys...)
	setValue := func(key string, value json.RawMessage) {
		if _, ok := args[key]; !ok {
			order = append(order, key)
		}
		args[key] = value
	}
	removeValue := func(key string) {
		if _, ok := args[key]; !ok {
			return
		}
		delete(args, key)
		for index, candidate := range order {
			if candidate == key {
				order = append(order[:index], order[index+1:]...)
				break
			}
		}
	}
	editShape := struct {
		OldText *string `json:"oldText"`
		NewText *string `json:"newText"`
	}{}

	// A provider may send edits as a JSON string instead of an array, or a
	// single edit object instead of a one-element array; both shapes are
	// normalized so the call is not rejected for spelling.
	if raw, ok := args["edits"]; ok {
		var asString string
		if json.Unmarshal(raw, &asString) == nil {
			var parsed []json.RawMessage
			if err := json.Unmarshal(json.RawMessage(asString), &parsed); err != nil {
				if json.Unmarshal(json.RawMessage(asString), &editShape) == nil && editShape.OldText != nil && editShape.NewText != nil {
					setValue("edits", mustMarshalJSON([]json.RawMessage{json.RawMessage(asString)}))
				}
			} else if parsed != nil {
				setValue("edits", json.RawMessage(asString))
			}
		} else if json.Unmarshal(raw, &editShape) == nil && editShape.OldText != nil && editShape.NewText != nil {
			// Single edit object?
			setValue("edits", mustMarshalJSON([]json.RawMessage{raw}))
		}
	}

	// Legacy flat shape: oldText/newText at the top level.
	legacy := struct {
		OldText *string `json:"oldText"`
		NewText *string `json:"newText"`
	}{}
	if json.Unmarshal(input, &legacy) != nil || legacy.OldText == nil || legacy.NewText == nil {
		return marshalOrderedObject(order, args)
	}
	edits := []json.RawMessage{}
	if raw, ok := args["edits"]; ok {
		var list []json.RawMessage
		if json.Unmarshal(raw, &list) == nil {
			edits = append(edits, list...)
		}
	}
	// Upstream builds { oldText, newText } and returns { ...rest, edits }: the
	// spread copies edits before the explicit property overwrites it, and
	// JavaScript keeps the first insertion position of a key, so a legacy fold
	// leaves edits where it was (D654) and only appends it when the caller sent
	// no edits at all.
	editJSON := `{"oldText":` + ai.QuoteJSON(*legacy.OldText) + `,"newText":` + ai.QuoteJSON(*legacy.NewText) + "}"
	edits = append(edits, json.RawMessage(editJSON))
	removeValue("oldText")
	removeValue("newText")
	setValue("edits", mustMarshalJSON(edits))
	return marshalOrderedObject(order, args)
}

// marshalOrderedObject serializes an ordered key list with raw values.
func marshalOrderedObject(order []string, values map[string]json.RawMessage) json.RawMessage {
	var out strings.Builder
	out.WriteByte('{')
	written := 0
	for _, key := range order {
		value, ok := values[key]
		if !ok {
			continue
		}
		if written > 0 {
			out.WriteByte(',')
		}
		written++
		out.Write(mustMarshalJSON(key))
		out.WriteByte(':')
		out.Write(bytes.TrimSpace(value))
	}
	out.WriteByte('}')
	return json.RawMessage(out.String())
}

// CreateEditTool builds the edit tool.
func CreateEditTool(cwd string) agent.AgentTool {
	return agent.AgentTool{
		Name:                "edit",
		Description:         EditToolDescription,
		Parameters:          editSchema,
		Label:               "edit",
		ConstrainedSampling: preferStrictJSONSchema,
		PrepareArguments:    PrepareEditArguments,
		Execute: func(ctx context.Context, toolCallID string, params json.RawMessage, onUpdate func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			var input struct {
				Path  string `json:"path"`
				Edits []Edit `json:"edits"`
			}
			if err := json.Unmarshal(params, &input); err != nil {
				return agent.AgentToolResult{}, err
			}
			if len(input.Edits) == 0 {
				return agent.AgentToolResult{}, errors.New("Edit tool input is invalid. edits must contain at least one replacement.")
			}
			// pi v1.11.0 (74be1a014, 0eff2eb14, b6ec42098, 53128d97f): queue
			// on every place the path may name, then look the file up inside the
			// queue; messages and the patch name the spelling found.
			candidates := ReadCandidates(input.Path, cwd)
			candidatePaths := make([]string, len(candidates))
			for index, candidate := range candidates {
				candidatePaths[index] = candidate.AbsolutePath
			}
			var resultValue agent.AgentToolResult
			var resultErr error
			err := WithFileMutationQueues(candidatePaths, func() error {
				if ctxErrOf(ctx) != nil {
					resultErr = errOperationAborted
					return resultErr
				}
				lookup, lookupErr := FindFile(ctx, candidates, checkFileAccess)
				if lookupErr != nil {
					resultErr = lookupErr
					return lookupErr
				}
				if ctxErrOf(ctx) != nil {
					resultErr = errOperationAborted
					return resultErr
				}
				shown := lookup.Candidate.Spelling
				if lookup.Kind == FileLookupFailed {
					resultErr = errors.New(EditFileErrorMessage(shown, lookup.Error))
					return resultErr
				}
				absolutePath := lookup.Candidate.AbsolutePath

				data, err := os.ReadFile(absolutePath)
				if err != nil {
					resultErr = editFileRefusalError(shown, err)
					return resultErr
				}
				if ctxErrOf(ctx) != nil {
					resultErr = errOperationAborted
					return resultErr
				}
				rawContent := DecodeUTF8WithReplacement(data)
				// Strip the BOM before matching: the model will not include an
				// invisible BOM in oldText.
				bom, content := SplitBom(rawContent)
				normalizedContent := NormalizeToLF(content)
				applied, err := ApplyEditsToNormalizedContent(normalizedContent, input.Edits, shown)
				if err != nil {
					resultErr = err
					return err
				}
				if ctxErrOf(ctx) != nil {
					resultErr = errOperationAborted
					return resultErr
				}

				// Unchanged text keeps its bytes and line endings; inserted line
				// breaks take the ending of the line the edit starts on (v1.5.2
				// applyReplacementsToOriginal).
				finalContent := bom + applyReplacementsToOriginal(content, applied.Replacements)
				if err := os.WriteFile(absolutePath, []byte(finalContent), 0o644); err != nil {
					resultErr = editFileRefusalError(shown, err)
					return resultErr
				}
				if ctxErrOf(ctx) != nil {
					resultErr = errOperationAborted
					return resultErr
				}

				// Diff only the window around the replacements: the cost follows
				// the edit, not the file (D475).
				editDiff := GenerateEditDiff(shown, applied.BaseContent, applied.NewContent, applied.Replacements, 4)
				details := EditToolDetails{Diff: editDiff.Diff, Patch: editDiff.Patch}
				if editDiff.FirstChangedLine >= 0 {
					firstChangedLine := editDiff.FirstChangedLine
					details.FirstChangedLine = &firstChangedLine
				}
				detailsJSON, _ := ai.MarshalJSON(details)
				resultValue = agent.AgentToolResult{
					Content: []ai.Content{ai.TextContent{Text: fmt.Sprintf("Successfully replaced %d block(s) in %s.", len(input.Edits), shown)}},
					Details: detailsJSON,
				}
				return nil
			})
			if resultErr != nil {
				return agent.AgentToolResult{}, resultErr
			}
			if err != nil {
				return agent.AgentToolResult{}, err
			}
			return resultValue, nil
		},
	}
}
