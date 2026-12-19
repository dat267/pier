package coding

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dat267/pier/ai"
)

// Port of core/compaction/branch-summarization.ts: summarizing the branch being
// left when navigating the session tree.

// BranchSummaryResult is the outcome of branch summarization.
type BranchSummaryResult struct {
	Summary       string
	Usage         *ai.Usage
	ReadFiles     []string
	ModifiedFiles []string
	Aborted       bool
	Error         string
}

// BranchSummaryDetails is the file tracking stored on a branch summary entry.
type BranchSummaryDetails struct {
	ReadFiles     []string `json:"readFiles"`
	ModifiedFiles []string `json:"modifiedFiles"`
}

// BranchPreparation is the summarization input.
type BranchPreparation struct {
	Messages    []ai.Message
	FileOps     *FileOperations
	TotalTokens int
}

// CollectEntriesResult is the collected branch to summarize.
type CollectEntriesResult struct {
	Entries          []SessionEntry
	CommonAncestorID string
	HasAncestor      bool
}

// TreeNavigation is where the leaf moves when the tree is navigated to an entry.
type TreeNavigation struct {
	// NewLeafID is the entry the leaf becomes, or "" for the root.
	NewLeafID string
	// EditorText is the text a selected user or custom message puts back in the
	// editor.
	EditorText string
}

// TreeNavigationTarget resolves where the leaf moves when the tree is navigated
// to an entry, and the text a selected message puts back in the editor. A user or
// custom message moves the leaf to its parent (empty for the root) and returns its
// text; any other entry becomes the leaf (pi v1.8.0 12a7ca7ee
// resolveTreeNavigationTarget).
func TreeNavigationTarget(entry *SessionEntry) TreeNavigation {
	newLeafID, editorText := treeNavigationTarget(entry)
	return TreeNavigation{NewLeafID: newLeafID, EditorText: editorText}
}

// treeNavigationTarget is TreeNavigationTarget's body.
func treeNavigationTarget(entry *SessionEntry) (newLeafID string, editorText string) {
	newLeafID = entry.ID
	switch entry.Type {
	case "message":
		message, err := ai.UnmarshalMessage(entry.Message)
		if err != nil {
			return newLeafID, ""
		}
		user, ok := message.(*ai.UserMessage)
		if !ok {
			return newLeafID, ""
		}
		editorText = contentTextJoinedNoSep(user.Content)
	case "custom_message":
		var content ai.StringOrBlocks
		if err := json.Unmarshal(entry.Content, &content); err == nil {
			editorText = contentTextJoinedNoSep(content)
		}
	default:
		return newLeafID, ""
	}
	if entry.ParentID != nil {
		return *entry.ParentID, editorText
	}
	return "", editorText
}

// CollectEntriesForBranchSummary walks from oldLeafID back to the common
// ancestor with newLeafID, collecting the entries to summarize. Compaction
// boundaries are included: their summaries become context.
//
// newLeafID is where the leaf moves, which is not the selected entry: navigating
// to a user or custom message moves it to that message's parent, so the selected
// prompt leaves the context and must be summarized too (pi v1.8.0 12a7ca7ee).
// An empty newLeafID means the root, whose path is empty; that is not the same as
// GetBranch(""), which returns the *current* branch.
func CollectEntriesForBranchSummary(session *SessionManager, oldLeafID, newLeafID string) CollectEntriesResult {
	if oldLeafID == "" {
		return CollectEntriesResult{}
	}
	oldPath := map[string]bool{}
	for _, entry := range session.GetBranch(oldLeafID) {
		oldPath[entry.ID] = true
	}
	var targetPath []SessionEntry
	if newLeafID != "" {
		targetPath = session.GetBranch(newLeafID)
	}

	// targetPath is root-first: iterate backwards for the deepest common node.
	commonAncestorID := ""
	hasAncestor := false
	for _, t := range slices.Backward(targetPath) {
		if oldPath[t.ID] {
			commonAncestorID = t.ID
			hasAncestor = true
			break
		}
	}

	var entries []SessionEntry
	seen := map[string]struct{}{}
	current := oldLeafID
	for current != "" && current != commonAncestorID {
		if _, exists := seen[current]; exists {
			break
		}
		seen[current] = struct{}{}
		entry := session.GetEntry(current)
		if entry == nil {
			break
		}
		entries = append(entries, *entry)
		if entry.ParentID == nil {
			current = ""
			continue
		}
		current = *entry.ParentID
	}
	// Reverse to chronological order.
	slices.Reverse(entries)
	return CollectEntriesResult{Entries: entries, CommonAncestorID: commonAncestorID, HasAncestor: hasAncestor}
}

// PrepareBranchEntries is PrepareBranchEntries over the current branch with the
// session's payload reader, so a message entry loaded index-only (D488) is read
// from its line instead of contributing nothing to the summary.
func (m *SessionManager) PrepareBranchEntries(tokenBudget int) BranchPreparation {
	branch := m.GetBranch("")
	m.mu.Lock()
	payloads := m.payloads
	m.mu.Unlock()
	return prepareBranchEntriesWith(branch, tokenBudget, payloads)
}

// branchMessageFromEntryWith extracts the agent message an entry contributes;
// the payload reader reads an index-only entry's message from its line.
func branchMessageFromEntryWith(entry *SessionEntry, payloads *payloadReader) ai.Message {
	switch entry.Type {
	case "message":
		raw := entry.Message
		if entry.lazy && payloads != nil {
			if hydrated, err := payloads.hydrateCopy(entry); err == nil {
				raw = hydrated.Message
			}
		}
		message, err := ai.UnmarshalMessage(raw)
		if err != nil {
			return nil
		}
		// Tool results are skipped: their context is in the assistant's call.
		if _, ok := message.(*ai.ToolResultMessage); ok {
			return nil
		}
		// Custom (non-LLM) messages keep their role: ConvertToLlm projects a
		// bash execution to user text (`excludeFromContext` ones are dropped
		// there), so they count toward the summary budget like the reference.
		if custom, ok := message.(*ai.CustomMessage); ok {
			return custom
		}
		return message
	case "custom_message":
		payload, err := ai.MarshalJSON(customMessagePayload{
			Role: RoleCustom, CustomType: entry.CustomType,
			Content: decodeCustomMessageContent(entry.Content), Display: entry.Display,
			Timestamp: entryTimestampMS(entry),
		})
		if err != nil {
			return nil
		}
		return &ai.CustomMessage{Role: RoleCustom, Content: payload, Timestamp: entryTimestampMS(entry)}
	case "branch_summary":
		return &ai.CustomMessage{
			Role: RoleBranchSummary,
			Content: mustMarshalJSON(struct {
				Summary string `json:"summary"`
				FromID  string `json:"fromId"`
			}{Summary: entry.Summary, FromID: entry.FromID}),
			Timestamp: entryTimestampMS(entry),
		}
	case "compaction":
		return &ai.CustomMessage{
			Role: RoleCompactionSummary,
			Content: mustMarshalJSON(compactionSummaryFields{
				Summary: entry.Summary, TokensBefore: entry.TokensBefore,
			}),
			Timestamp: entryTimestampMS(entry),
		}
	default:
		return nil
	}
}

func decodeCustomMessageContent(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`""`)
	}
	return raw
}

// entryTimestampMS is new Date(entry.timestamp).getTime(): a missing or malformed
// stamp has no time. Callers compare it against an assistant's timestamp, and
// `x <= NaN` is false in JavaScript, so an unstamped entry must not read as "now"
// - that would look newer than every assistant and skip a real overflow.
func entryTimestampMS(entry *SessionEntry) int64 {
	parsed, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
	if err != nil {
		return 0
	}
	return parsed.UnixMilli()
}

// PrepareBranchEntries selects entries for summarization within a token budget,
// walking newest to oldest, and collects file operations (including cumulative
// tracking from nested branch summaries).
func PrepareBranchEntries(entries []SessionEntry, tokenBudget int) BranchPreparation {
	return prepareBranchEntriesWith(entries, tokenBudget, nil)
}

// prepareBranchEntriesWith is PrepareBranchEntries with a payload reader for
// entries loaded index-only.
func prepareBranchEntriesWith(entries []SessionEntry, tokenBudget int, payloads *payloadReader) BranchPreparation {
	var messages []ai.Message
	fileOps := CreateFileOps()
	totalTokens := 0

	// First pass: file ops from every entry so nested summaries contribute.
	for index := range entries {
		entry := &entries[index]
		if entry.Type != "branch_summary" || entry.FromHook != nil && *entry.FromHook || len(entry.Details) == 0 {
			continue
		}
		var details BranchSummaryDetails
		if err := json.Unmarshal(entry.Details, &details); err != nil {
			continue
		}
		for _, file := range details.ReadFiles {
			fileOps.Read[file] = true
		}
		for _, file := range details.ModifiedFiles {
			fileOps.Edited[file] = true
		}
	}

	// Context edits hide or replace earlier entries in model context; the summary
	// input honors the latest edit per target (pi v1.5.0 d0fe21308).
	edits := map[string]*SessionEntry{}
	for index := range entries {
		entry := &entries[index]
		if entry.Type == "context_edit" && entry.TargetID != "" {
			edits[entry.TargetID] = entry
		}
	}

	// Second pass: newest to oldest until the budget is exhausted.
	for index := len(entries) - 1; index >= 0; index-- {
		entry := &entries[index]
		message := branchMessageFromEntryWith(entry, payloads)
		if message == nil {
			continue
		}
		if edit := edits[entry.ID]; edit != nil && (entry.Type == "message" || entry.Type == "custom_message") {
			// An index-only shell carries no bytes to project: hydrate a copy
			// first, or the edited message vanishes from the summary input.
			target := entry
			if entry.lazy && payloads != nil {
				if hydrated, err := payloads.hydrateCopy(entry); err == nil {
					target = &hydrated
				}
			}
			projected := applyContextEdit(projectedMessages(target, nil), edit.Replacement)
			if len(projected) == 0 {
				continue
			}
			message = projected[0]
		}
		ExtractFileOpsFromMessage(message, fileOps)
		tokens := EstimateAgentMessageTokens(message)
		if tokenBudget > 0 && totalTokens+tokens > tokenBudget {
			// A summary entry still fits when there is room enough, because it
			// carries important context.
			if entry.Type == "compaction" || entry.Type == "branch_summary" {
				if float64(totalTokens) < float64(tokenBudget)*0.9 {
					messages = append(messages, message)
					totalTokens += tokens
				}
			}
			break
		}
		messages = append(messages, message)
		totalTokens += tokens
	}
	slices.Reverse(messages)
	return BranchPreparation{Messages: messages, FileOps: fileOps, TotalTokens: totalTokens}
}

// Branch summary prompt text (core/compaction/branch-summarization.ts).
const branchSummaryPreamble = `The user explored a different conversation branch before returning here.
Summary of that exploration:

`

const branchSummaryPrompt = `Create a structured summary of this conversation branch for context when returning later.

Use this EXACT format:

## Goal
[What was the user trying to accomplish in this branch?]

## Constraints & Preferences
- [Any constraints, preferences, or requirements mentioned]
- [Or "(none)" if none were mentioned]

## Progress
### Done
- [x] [Completed tasks/changes]

### In Progress
- [ ] [Work that was started but not finished]

### Blocked
- [Issues preventing progress, if any]

## Key Decisions
- **[Decision]**: [Brief rationale]

## Next Steps
1. [What should happen next to continue this work]

Keep each section concise. Preserve exact file paths, function names, and error messages.`

// GenerateBranchSummaryOptions configure branch summarization.
type GenerateBranchSummaryOptions struct {
	Model               *ai.Model
	APIKey              string
	Headers             ai.ProviderHeaders
	Env                 map[string]string
	Ctx                 context.Context
	CustomInstructions  string
	ReplaceInstructions bool
	ReserveTokens       *int
	// ThinkingLevel is the session's level; a reasoning model summarizes at it.
	ThinkingLevel ai.ThinkingLevel
	StreamFn      StreamFnFn
	Retry         *ai.RetryPolicy
	Callbacks     *SummarizationCallbacks
	// Payloads reads an index-only entry's line (D488); nil for in-memory
	// callers whose entries carry their bytes.
	Payloads *payloadReader
}

// GenerateBranchSummary summarizes the abandoned branch entries.
func GenerateBranchSummary(entries []SessionEntry, options GenerateBranchSummaryOptions) (*BranchSummaryResult, error) {
	reserveTokens := 16384
	if options.ReserveTokens != nil {
		reserveTokens = *options.ReserveTokens
	}
	contextWindow := options.Model.ContextWindow
	if contextWindow <= 0 {
		contextWindow = 128000
	}
	tokenBudget := int(contextWindow) - reserveTokens

	preparation := prepareBranchEntriesWith(entries, tokenBudget, options.Payloads)
	if len(preparation.Messages) == 0 {
		return &BranchSummaryResult{Summary: "No content to summarize"}, nil
	}

	llmMessages := ConvertToLlm(preparation.Messages)
	conversationText := SerializeConversation(llmMessages)

	instructions := branchSummaryPrompt
	if options.ReplaceInstructions && options.CustomInstructions != "" {
		instructions = options.CustomInstructions
	} else if options.CustomInstructions != "" {
		instructions = branchSummaryPrompt + "\n\nAdditional focus: " + options.CustomInstructions
	}
	promptText := conversationBlock(conversationText) + "\n\n" + instructions

	summarizationMessages := []ai.Message{&ai.UserMessage{
		Content:   ai.StringOrBlocks{Blocks: ai.ContentList{ai.TextContent{Text: promptText}}},
		Timestamp: time.Now().UnixMilli(),
	}}
	systemPrompt := SummarizationSystemPrompt
	transcript := ai.NormalizeContext(ai.Context{
		SystemPrompt: &systemPrompt,
		Messages:     summarizationMessages,
	})
	requestOptions := &ai.SimpleStreamOptions{
		APIKey: options.APIKey, Headers: options.Headers,
	}
	if summarizationReasoningEnabled(options.Model, options.ThinkingLevel) {
		requestOptions.Reasoning = options.ThinkingLevel
	}
	if len(options.Env) > 0 {
		requestOptions.Env = options.Env
	}
	if options.Ctx != nil {
		requestOptions.Ctx = options.Ctx
	}

	response, err := CompleteSummarization(options.Model, transcript, requestOptions, options.StreamFn, options.Retry, options.Callbacks)
	if err != nil {
		// A cancelled context is an abort, not a failure (upstream's abort signal
		// surfaces as result.aborted).
		if options.Ctx != nil && options.Ctx.Err() != nil {
			return &BranchSummaryResult{Aborted: true}, nil
		}
		return nil, err
	}
	if response.StopReason == ai.StopAborted {
		return &BranchSummaryResult{Aborted: true}, nil
	}
	if failure := GetSummarizationFailure(response, "Branch summarization"); failure != "" {
		return &BranchSummaryResult{Error: failure}, nil
	}
	for _, block := range response.Content {
		switch block.(type) {
		case ai.ToolCall, *ai.ToolCall:
			return &BranchSummaryResult{Error: "Branch summarization attempted to call a tool"}, nil
		}
	}

	summary := contentTextOf(response.Content)
	summary = branchSummaryPreamble + summary

	readFiles, modifiedFiles, readOmitted, modifiedOmitted := CapFileLists(preparation.FileOps)
	summary += FormatSummaryFileOperations(readFiles, modifiedFiles, readOmitted, modifiedOmitted)
	if summary == "" {
		summary = "No summary generated"
	}
	usage := response.Usage
	return &BranchSummaryResult{
		Summary: summary, Usage: &usage, ReadFiles: readFiles, ModifiedFiles: modifiedFiles,
	}, nil
}

// NavigateTreeOptions configure tree navigation.
type NavigateTreeOptions struct {
	Summarize           bool
	CustomInstructions  string
	ReplaceInstructions bool
	Label               string
}

// NavigateTreeResult is the outcome of tree navigation.
type NavigateTreeResult struct {
	EditorText   string
	Cancelled    bool
	Aborted      bool
	SummaryEntry *SessionEntry
}

// NavigateTree moves the session leaf to another node, optionally summarizing
// the abandoned branch (port of navigateTree; D41 omits the extension
// session_before_tree/session_tree hooks).
func (s *AgentSession) NavigateTree(ctx context.Context, targetID string, options NavigateTreeOptions) (*NavigateTreeResult, error) {
	if s.IsStreaming() {
		return nil, errors.New("Wait for the current response to finish before navigating the session tree.")
	}
	if s.IsCompacting() {
		return nil, errors.New("Wait for the current compaction or tree navigation to finish before navigating the session tree.")
	}
	// D438: claim the session against run starts under the lock that installs
	// a run; a prompt that passed its own check meanwhile is refused there.
	state := s.prompt()
	state.mu.Lock()
	switch {
	case state.runActive || s.Agent.State().IsStreaming:
		state.mu.Unlock()
		return nil, errors.New("Wait for the current response to finish before navigating the session tree.")
	case state.navigating:
		state.mu.Unlock()
		return nil, errors.New("Wait for the current compaction or tree navigation to finish before navigating the session tree.")
	}
	state.navigating = true
	state.mu.Unlock()
	defer func() {
		state.mu.Lock()
		state.navigating = false
		state.mu.Unlock()
	}()

	oldLeafID := ""
	if leaf := s.Sessions.GetLeafID(); leaf != nil {
		oldLeafID = *leaf
	}
	targetEntry := s.Sessions.GetEntry(targetID)
	if targetEntry == nil {
		return nil, fmt.Errorf("Entry %s not found", targetID)
	}
	// The entry the leaf moves to: the selected entry, except that a user or
	// custom message moves the leaf to its parent and hands its text back to the
	// editor (pi v1.8.0 12a7ca7ee resolveTreeNavigationTarget).
	newLeafID, editorText := treeNavigationTarget(targetEntry)
	// A no-op only when the selected entry is the leaf *and* stays the leaf. A
	// user message at the leaf moves the leaf to its parent, so it must still
	// return its text for the editor.
	if targetID == oldLeafID && newLeafID == targetID {
		return &NavigateTreeResult{}, nil
	}
	// Checked after the target and the no-op, as navigateTree does: selecting the
	// leaf needs no model, and an unknown target reports the entry.
	if options.Summarize && !s.HasModel() {
		return nil, errors.New("No model available for summarization")
	}

	// Set up the branch-summary abort controller (upstream sets it for the whole
	// navigation, so isCompacting reports the navigation as busy).
	summaryCtx, cancel := context.WithCancel(ctx)
	s.control.stateMu.Lock()
	s.control.branchSummaryCancel = cancel
	s.control.stateMu.Unlock()
	defer func() {
		s.control.stateMu.Lock()
		s.control.branchSummaryCancel = nil
		s.control.stateMu.Unlock()
		cancel()
		s.resolveIdleWaitIfIdle()
	}()

	// Collect up to the common ancestor with the *new* leaf. A selected user or
	// custom message moves the leaf to its parent, so it leaves the context too
	// and must be summarized with the rest of the branch; collecting to the
	// selected message dropped it, so the prompt vanished unsummarized
	// (pi v1.8.0 12a7ca7ee).
	collection := CollectEntriesForBranchSummary(s.Sessions, oldLeafID, newLeafID)

	var summaryText string
	var summaryDetails json.RawMessage
	var summaryUsage *ai.Usage
	if options.Summarize && len(collection.Entries) > 0 {
		request, err := s.summarizationRequestAuth(summaryCtx, s.Model())
		if err != nil {
			return nil, err
		}
		reserveTokens := 16384
		if s.control.Settings != nil {
			reserveTokens = int(s.control.Settings.GetBranchSummarySettings().ReserveTokens)
		}
		result, err := GenerateBranchSummary(collection.Entries, GenerateBranchSummaryOptions{
			Model: request.Model, APIKey: request.APIKey, Headers: request.Headers, Env: request.Env,
			Ctx: summaryCtx, CustomInstructions: options.CustomInstructions,
			ReplaceInstructions: options.ReplaceInstructions, ReserveTokens: &reserveTokens,
			ThinkingLevel: request.ThinkingLevel,
			StreamFn:      s.compactionStreamFn(),
			// The collected entries come from GetBranch, which hands out
			// index-only shells after a file load (D488).
			Payloads:  s.Sessions.payloadsForRead(),
			Retry:     s.retrySettings(),
			Callbacks: s.summarizationRetryCallbacks("branchSummary"),
		})
		if err != nil {
			return nil, err
		}
		if result.Aborted {
			return &NavigateTreeResult{Cancelled: true, Aborted: true}, nil
		}
		if result.Error != "" {
			return nil, errors.New(result.Error)
		}
		summaryText = result.Summary
		summaryUsage = result.Usage
		details, err := ai.MarshalJSON(BranchSummaryDetails{
			ReadFiles: result.ReadFiles, ModifiedFiles: result.ModifiedFiles,
		})
		if err == nil {
			summaryDetails = details
		}
	}

	summaryEntry, err := s.moveLeafForNavigation(targetID, newLeafID, summaryText, summaryDetails, summaryUsage, options.Label)
	if err != nil {
		return nil, err
	}

	// Refresh agent state from the new branch.
	s.replaceAgentMessagesFromSession()
	// The captured request speaks for the branch that was current when it was
	// sent. This one replaced that context, so a later compaction must not
	// replay it (D419).
	s.requestPrefix.clear()
	s.RestoreToolsFromTranscript()
	if controller := s.GoalController(); controller != nil {
		// The goal was re-folded with the move; expose its tools again over
		// the loadout the transcript restored.
		controller.SyncTools()
	}

	return &NavigateTreeResult{EditorText: editorText, SummaryEntry: summaryEntry}, nil
}

// moveLeafForNavigation moves the session leaf for NavigateTree (with a
// branch summary, to the root, or to an entry) and applies the label. The goal
// is branch state (D223), so goal transitions are held across the move and the
// goal is re-folded from the new branch before they resume: a goal set on the
// abandoned branch is not kept, and no command persists against it once the
// leaf has moved.
func (s *AgentSession) moveLeafForNavigation(targetID, newLeafID, summaryText string, summaryDetails json.RawMessage, summaryUsage *ai.Usage, label string) (*SessionEntry, error) {
	if controller := s.GoalController(); controller != nil {
		controller.beginBranchMove()
		defer controller.finishBranchMove("tree")
	}
	var summaryEntry *SessionEntry
	if summaryText != "" {
		summaryID := s.Sessions.BranchWithSummary(newLeafID, summaryText, summaryDetails, false, summaryUsage)
		summaryEntry = s.Sessions.GetEntry(summaryID)
		if label != "" {
			if _, err := s.Sessions.AppendLabelChange(summaryID, &label); err != nil {
				return nil, err
			}
		}
		return summaryEntry, nil
	}
	if newLeafID == "" {
		s.Sessions.ResetLeaf()
	} else if err := s.Sessions.Branch(newLeafID); err != nil {
		return nil, err
	}
	if label != "" {
		if _, err := s.Sessions.AppendLabelChange(targetID, &label); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// SummarizationRequestAuth is the resolved summarization request auth.
type SummarizationRequestAuth struct {
	Model         *ai.Model
	ThinkingLevel ai.ThinkingLevel
	APIKey        string
	Headers       ai.ProviderHeaders
	Env           map[string]string
}

// summarizationRequestAuth resolves the model, thinking level and auth of a
// summarization request (upstream _getSummarizationRequestAuth). A virtual
// selection is routed with reason "direct" before auth resolution.
func (s *AgentSession) summarizationRequestAuth(ctx context.Context, model *ai.Model) (SummarizationRequestAuth, error) {
	level := s.ThinkingLevel()
	routed, level, err := s.routeSummaryModel(ctx, model, level)
	if err != nil {
		return SummarizationRequestAuth{}, err
	}
	request := SummarizationRequestAuth{Model: routed, ThinkingLevel: level}
	if s.control.ModelRuntime == nil || s.summariesResolveAuthInStream() {
		return request, nil
	}
	resolution, err := s.control.ModelRuntime.GetAuthForModel(routed, &ModelRuntimeAuthOverrides{Ctx: ctx})
	if err != nil {
		// Upstream ignores auth resolution failures unless the request was
		// aborted, letting the stream fall back to environment credentials.
		if ctx.Err() != nil {
			return SummarizationRequestAuth{}, err
		}
		return request, nil
	}
	if resolution != nil {
		request.APIKey = resolution.Auth.APIKey
		request.Headers = resolution.Auth.Headers
		request.Env = resolution.Env
		if resolution.Auth.BaseURL != "" {
			copied := *routed
			copied.BaseURL = resolution.Auth.BaseURL
			request.Model = &copied
		}
	}
	return request, nil
}

// summariesResolveAuthInStream reports whether summarization requests go through
// the stream function that resolves auth itself (the SDK's). Pre-resolving
// credentials there would make the runtime take its API-key path instead of the
// stored OAuth login (pi v1.5.0 6fed3cfb9, #11556).
func (s *AgentSession) summariesResolveAuthInStream() bool {
	return s.CompactionStreamFn == nil && s.streamFnResolvesAuth
}

// compactionStreamFn exposes the compaction stream function: the explicit
// CompactionStreamFn when configured, otherwise the session's stream function
// (upstream uses the agent's stream function).
func (s *AgentSession) compactionStreamFn() StreamFnFn {
	if s.CompactionStreamFn != nil {
		return s.CompactionStreamFn
	}
	if s.streamFn != nil {
		return adaptStreamFn(s.streamFn)
	}
	return nil
}

// RestoreToolsFromTranscript re-declares the tool set the branch last used,
// taken from the transcript's current system message, with modifier-only
// `+name`/`-name` entries applied (port of _restoreToolsFromTranscript).
func (s *AgentSession) RestoreToolsFromTranscript(modifiers ...string) {
	current := s.Sessions.CurrentSystemMessage()
	if current == nil {
		return
	}
	names := make([]string, 0, len(current.ToolsAdded))
	for _, tool := range current.ToolsAdded {
		names = append(names, tool.Name)
	}
	s.SetActiveToolsByName(applyToolModifiers(names, modifiers))
}
