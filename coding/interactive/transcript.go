package interactive

import (
	"context"
	"encoding/json"
	"github.com/dat267/pier/agent"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// Port of the transcript-rendering half of
// src/modes/interactive/interactive-mode.ts: addMessageToChat,
// renderSessionItems/Entries, the cache/compaction/thinking notices and the
// status lines.
//
// Divergences: the extension entry/message renderers are seams that return nil
// because extension mechanics are out of scope (D41); the tool renderer registry
// is injected as a resolver.

// RenderSessionItem is one transcript render input.
type RenderSessionItem struct {
	Message     ai.Message
	CustomEntry *coding.SessionEntry
	UsageEntry  *coding.SessionEntry
	CostNotice  *CompactionCostNotice
}

// TranscriptSession is the session surface the transcript needs.
type TranscriptSession interface {
	// GetToolRenderers resolves the renderers for a tool (nil for the fallback).
	GetToolRenderers(toolName string) *ToolRenderers
	// GetRetryAttempt returns the current retry attempt count.
	GetRetryAttempt() int
	// GetModelPriceSource returns the cache-price source.
	GetModelPriceSource() coding.ModelPriceSource
}

// ManagedToolStatus is a managed-tool status update.
type ManagedToolStatus struct {
	Type    string // "info" | "warning"
	Message string
}

// TranscriptRenderer renders messages and session entries into a chat
// container.
type TranscriptRenderer struct {
	MarkdownPreparation *tui.MarkdownPreparation
	Chat                *tui.Container
	UI                  tui.RenderRequester
	// ResetTextSelection drops a fullscreen text selection before the transcript it
	// points into is replaced; nil when the host tracks no selection (upstream
	// renderSessionEntries resets when the renderer is an AltScreen, #9311).
	ResetTextSelection func()
	Settings           *coding.SettingsManager
	Session            TranscriptSession
	SessionInfo        *coding.SessionManager

	Footer *FooterComponent
	Editor *CustomEditor
	// UpdateEditorBorderColor refreshes the editor border when a transcript
	// rebuild updates the footer (upstream renderSessionItems).
	UpdateEditorBorderColor func()

	Display *DisplayOptions

	MarkdownTheme *tui.MarkdownTheme
	Transformers  []MarkdownTransformer

	// StreamingComponent is the in-progress assistant component (custom
	// entries are inserted before it).
	StreamingComponent tui.Component

	// EntryRenderer resolves extension entry renderers (out of scope).
	EntryRenderer func(customType string) EntryRenderer
	// MessageRenderer resolves extension message renderers (out of scope).
	MessageRenderer func(customType string) MessageRenderer

	// RenderProjectTrustWarning draws the untrusted-project warning, which
	// RenderInitialMessages runs through on every rebuild (upstream
	// renderProjectTrustWarningIfNeeded).
	RenderProjectTrustWarning func()

	pendingTools             map[string]*ToolExecutionComponent
	goalActions              goalActionCards
	lastStatusSpacer         *tui.Spacer
	lastStatusText           *ThemedText
	lastStatusMessage        string
	managedToolStatusStarted bool
	// cacheWarmingNotice totals consecutive cache refreshes into the trailing
	// warming line (upstream addCacheWarmingUsage).
	cacheWarmingNotice *cacheWarmingNotice

	// Lazy materialization: on a large session load only the last window of
	// components attaches to Chat immediately (the visible bottom); the rest
	// wait here and are inserted in time-budgeted chunks from the UI loop
	// (MaterializeDeferred), so the first paint is instant instead of a
	// multi-hundred-millisecond full-transcript render. Touched only on the
	// loop goroutine (render/entry paths and loop beats all run there).
	deferredComponents []tui.Component
	// staleBelow is how many of deferredComponents (from the oldest) missed an
	// invalidate of the chat: a theme change reaches only attached children,
	// and these were built, and may have been warmed, against the old theme.
	// They are invalidated on the loop just before their chunk is warmed or
	// attached, so a change costs nothing up front for a long queue and the
	// worker never races an invalidate. Chunks leave from the tail, so the stale
	// ones are always a prefix.
	staleBelow int
	// deferredDisplay is the display state the deferred components reflect.
	// ctrl+o, ctrl+t and an output-padding change sweep only the attached chat
	// children, so when Display moves away from it the queue goes stale, and
	// refreshDeferredTail applies the current state as each chunk comes up.
	deferredDisplay DisplayOptions

	// PrerenderQueue warms the deferred components' render caches off the UI
	// loop (internal/offloop): a large entry's markdown lex + styling is the
	// last long beat, so the worker renders it ahead of the attach and the loop
	// only inserts an already-warmed chunk. nil keeps the synchronous path
	// (tests, one-shot renders).
	PrerenderQueue *offloop.Queue
	// pre is the warm-ahead handoff between the loop and the worker; every
	// field is guarded by pre.mu. The rest of the renderer is loop-only.
	pre prerenderState
}

// prerenderState is the warm-ahead handoff between the loop and the worker.
// The loop reads and writes it from MaterializeDeferred; the worker writes it
// once a warm finishes.
type prerenderState struct {
	mu    sync.Mutex
	ready bool // a warmed chunk is waiting to attach
	width int  // the width it was warmed for
	count int  // how many components it holds
	busy  bool // a warm is running
	gen   int  // bumped when a warmed chunk is discarded, so a stale warm is ignored
}

// NewTranscriptRenderer creates the renderer.
func NewTranscriptRenderer(chat *tui.Container, ui tui.RenderRequester, settings *coding.SettingsManager, session TranscriptSession, sessionInfo *coding.SessionManager) *TranscriptRenderer {
	r := &TranscriptRenderer{
		Chat:         chat,
		UI:           ui,
		Settings:     settings,
		Session:      session,
		SessionInfo:  sessionInfo,
		Display:      &DisplayOptions{},
		pendingTools: map[string]*ToolExecutionComponent{},
	}
	if chat != nil {
		chat.OnInvalidate = r.invalidateDeferred
	}
	return r
}

// invalidateDeferred marks every deferred component stale after the chat was
// invalidated, and discards a warmed chunk: it was rendered against what the
// invalidate replaced. An in-flight warm is left alone (the worker owns those
// components until it finishes); the generation bump makes its result ignored.
func (r *TranscriptRenderer) invalidateDeferred() {
	if len(r.deferredComponents) == 0 {
		return
	}
	r.staleBelow = len(r.deferredComponents)
	r.pre.mu.Lock()
	r.pre.ready = false
	r.pre.gen++
	r.pre.mu.Unlock()
}

// refreshDeferredTail invalidates the stale components among the count at the
// tail of the deferred queue, the next chunk to warm or attach. It runs on the
// loop while no warm holds those components.
func (r *TranscriptRenderer) refreshDeferredTail(count int) {
	from := len(r.deferredComponents) - count
	stale := r.staleBelow
	if stale <= from {
		return
	}
	// Lowered first: an Invalidate that re-enters the chat's invalidate marks
	// the whole queue stale again, and that must survive this loop.
	r.staleBelow = from
	display := r.deferredDisplay
	for _, component := range r.deferredComponents[from:stale] {
		applyDisplayOptions(component, display)
		component.Invalidate()
	}
}

// applyDisplayOptions gives a component the display state the chat sweeps
// apply to attached children: ctrl+o's expansion, ctrl+t's thinking
// visibility, and the output padding.
func applyDisplayOptions(component tui.Component, display DisplayOptions) {
	if expandable, ok := IsExpandable(component); ok {
		expandable.SetExpanded(display.ToolOutputExpanded)
	}
	if assistant, ok := component.(*AssistantMessageComponent); ok {
		assistant.SetHideThinkingBlock(display.HideThinkingBlock)
	}
	if padded, ok := component.(interface{ SetOutputPad(int) }); ok {
		padded.SetOutputPad(display.OutputPad)
	}
}

func (r *TranscriptRenderer) requestRender() {
	if r.UI != nil {
		r.UI.RequestRender(false)
	}
}

// GetUserMessageText extracts the text of a user message.
func (r *TranscriptRenderer) GetUserMessageText(message ai.Message) string {
	user, ok := message.(*ai.UserMessage)
	if !ok {
		return ""
	}
	return ai.ContentText(user.Content, "")
}

// ShowManagedToolStatus shows a managed-tool status update in the chat.
func (r *TranscriptRenderer) ShowManagedToolStatus(status ManagedToolStatus) {
	if !r.managedToolStatusStarted {
		r.Chat.AddChild(tui.NewSpacer(1))
		r.managedToolStatusStarted = true
	}
	message := status.Message
	if status.Type == "warning" {
		message = "Warning: " + status.Message
	}
	color := "dim"
	if status.Type == "warning" {
		color = "warning"
	}
	statusMessage := message
	statusColor := color
	r.Chat.AddChild(NewThemedText(func() string { return ActiveTheme().Fg(statusColor, statusMessage) }, 1, 0))
	r.lastStatusSpacer = nil
	r.lastStatusText = nil
	r.requestRender()
}

// AddWorkedFor notes in the transcript when the agent finished and how long it
// worked on a prompt (D402, D416). The finish time leads because that is what
// the line is read for; the tokens and the cache share follow. Neither the time
// nor the duration carries a label: they are told apart by their shape, and the
// line only appears at the end of a run. It is its own line, so a later status
// does not replace it.
func (r *TranscriptRenderer) AddWorkedFor(worked time.Duration, tokens workingTokenCount) {
	label := workingClock().Local().Format("15:04") + " · " +
		formatDuration(float64(worked.Milliseconds()))
	if text := tokens.String(); text != "" {
		label += " · " + text
	}
	if share := tokens.cacheShare(); share != "" {
		label += " · " + share
	}
	r.Chat.AddChild(tui.NewSpacer(1))
	r.Chat.AddChild(NewThemedText(func() string { return ActiveTheme().Fg("dim", label) }, 1, 0))
	r.lastStatusSpacer = nil
	r.lastStatusText = nil
	r.requestRender()
}

// ShowStatus shows a status message, replacing a previous consecutive status.
func (r *TranscriptRenderer) ShowStatus(message string) {
	// Status text can carry a provider error, i.e. remote data; the terminal
	// must never execute its control sequences (D342).
	message = tui.SanitizeUntrustedText(message)
	children := r.Chat.Children
	var last, secondLast tui.Component
	if len(children) > 0 {
		last = children[len(children)-1]
	}
	if len(children) > 1 {
		secondLast = children[len(children)-2]
	}

	if last != nil && secondLast != nil && last == tui.Component(r.lastStatusText) && secondLast == tui.Component(r.lastStatusSpacer) {
		// The themed text re-evaluates its style on the next render, so a
		// theme change (the system theme receiving the terminal's colors)
		// cannot leave the line stale (upstream showStatus).
		r.lastStatusMessage = message
		r.lastStatusText.Invalidate()
		r.requestRender()
		return
	}

	spacer := tui.NewSpacer(1)
	r.lastStatusMessage = message
	text := NewThemedText(func() string { return ActiveTheme().Fg("dim", r.lastStatusMessage) }, 1, 0)
	r.Chat.AddChild(spacer)
	r.Chat.AddChild(text)
	r.lastStatusSpacer = spacer
	r.lastStatusText = text
	r.requestRender()
}

// AddCustomEntryToChat renders a custom session entry.
func (r *TranscriptRenderer) AddCustomEntryToChat(entry *coding.SessionEntry) {
	if r.EntryRenderer == nil {
		return
	}
	renderer := r.EntryRenderer(entry.CustomType)
	if renderer == nil {
		return
	}
	// Renderers receive the entry's payload (upstream hands the entry to the
	// extension renderer). Raw() is the whole session line and is empty for an
	// entry that was just appended, so a live goal card would never draw.
	component := NewCustomEntryComponent(CustomEntry{CustomType: entry.CustomType, Data: entry.Data}, renderer,
		r.Display.OutputPad)
	component.SetExpanded(r.Display.ToolOutputExpanded)
	if !component.HasContent() {
		return
	}
	r.goalActions.record(entry, component)
	// Insert before the streaming component when present.
	if r.StreamingComponent != nil {
		for index, child := range r.Chat.Children {
			if child == r.StreamingComponent {
				r.Chat.Children = append(r.Chat.Children[:index],
					append([]tui.Component{component}, r.Chat.Children[index:]...)...)
				return
			}
		}
	}
	r.Chat.AddChild(component)
}

// AddMessageToChat renders one agent message.
func (r *TranscriptRenderer) AddMessageToChat(message ai.Message, populateHistory bool) {
	switch typed := message.(type) {
	case *ai.CustomMessage:
		switch typed.Role {
		case coding.RoleBashExecution:
			// A `!` command renders through the shell tool's frame, exactly like
			// a model bash call (D246); the session entry stays the bashExecution
			// custom message, so the file and LLM context are upstream's.
			fields := decodeBashExecutionMessage(typed.Content)
			cwd := ""
			if r.SessionInfo != nil {
				cwd = r.SessionInfo.GetCwd()
			}
			component := newToolFrame("bash", "replay-bash-"+strconv.FormatInt(typed.Timestamp, 10),
				map[string]any{"command": fields.Command}, toolFrameOptions{
					Session: r.Session, Settings: r.Settings, Display: r.Display,
					Prep: r.MarkdownPreparation, UI: r.UI, Cwd: cwd, Manual: true,
				})
			component.MarkExecutionStarted()
			component.SetArgsComplete()
			if fields.DurationMS != nil {
				component.SetResultDuration(fields.DurationMS)
			}
			details := &coding.BashToolDetails{}
			if fields.FullOutputPath != nil && *fields.FullOutputPath != "" {
				details.FullOutputPath = fields.FullOutputPath
			} else if fields.FullOutputError != nil && *fields.FullOutputError != "" {
				details.FullOutputError = fields.FullOutputError
			}
			isError := fields.Cancelled || (fields.ExitCode != nil && *fields.ExitCode != 0)
			component.UpdateResult(&SortToolResultContent{
				Content: []ToolResultContent{{Type: "text", Text: fields.Output}},
				Details: details,
				IsError: isError,
			}, false)
			r.Chat.AddChild(component)
			// A continued session restores its `!` commands to the editor
			// history like its prompts; upstream only replays user messages, so
			// the command was gone after a reload (D250). The recorded command is
			// trimmed, so the restored entry is the normalized form.
			if populateHistory && r.Editor != nil && fields.Command != "" {
				prefix := "!"
				if fields.ExcludeFromContext {
					prefix = "!!"
				}
				r.Editor.AddToHistory(prefix + fields.Command)
			}
		case coding.RoleCompactionSummary:
			summary, tokensBefore := decodeCompactionSummary(typed.Content)
			r.Chat.AddChild(tui.NewSpacer(1))
			component := NewCompactionSummaryMessageComponent(summary, tokensBefore, r.MarkdownTheme, r.Display.OutputPad)
			component.SetExpanded(r.Display.ToolOutputExpanded)
			r.Chat.AddChild(component)
		case coding.RoleBranchSummary:
			summary := decodeBranchSummary(typed.Content)
			r.Chat.AddChild(tui.NewSpacer(1))
			component := NewBranchSummaryMessageComponent(summary, r.MarkdownTheme, r.Display.OutputPad)
			component.SetExpanded(r.Display.ToolOutputExpanded)
			r.Chat.AddChild(component)
		default:
			customType, text, blocks, display := decodeCustomMessage(typed.Content)
			if !display {
				return
			}
			var renderer MessageRenderer
			if r.MessageRenderer != nil {
				renderer = r.MessageRenderer(customType)
			}
			component := NewCustomMessageComponent(CustomMessagePayload{CustomType: customType, Text: text, Blocks: blocks},
				renderer, r.MarkdownTheme, r.Display.OutputPad)
			component.SetExpanded(r.Display.ToolOutputExpanded)
			r.Chat.AddChild(component)
		}
	case *ai.UserMessage:
		textContent := r.GetUserMessageText(message)
		if textContent == "" {
			return
		}
		// A self-paced /loop run carries a note for the model (D537); the user
		// sees, and recalls, the prompt they wrote.
		if stripped := coding.LoopPromptWithoutNote(textContent); len(stripped) < len(ai.JSTrim(textContent)) {
			textContent = stripped
		}
		if len(r.Chat.Children) > 0 {
			r.Chat.AddChild(tui.NewSpacer(1))
		}
		// A background call's completion notice is the harness's, not typed
		// input (D538): it draws as a block and stays out of the history.
		if title, body, ok := agent.ParseCompletionNotice(textContent); ok {
			component := NewBackgroundNoticeComponent(title, body, r.MarkdownTheme)
			component.SetExpanded(r.Display.ToolOutputExpanded)
			component.SetOutputPad(r.Display.OutputPad)
			r.Chat.AddChild(component)
			return
		}
		skillBlock := coding.ParseSkillBlock(textContent)
		if skillBlock != nil {
			component := NewSkillInvocationMessageComponent(skillBlock.Name, skillBlock.Content, r.MarkdownTheme)
			component.SetExpanded(r.Display.ToolOutputExpanded)
			component.SetOutputPad(r.Display.OutputPad)
			r.Chat.AddChild(component)
			if skillBlock.UserMessage != "" {
				r.Chat.AddChild(tui.NewSpacer(1))
				r.Chat.AddChild(NewUserMessageComponent(skillBlock.UserMessage, r.MarkdownTheme, r.Display.OutputPad, r.Transformers))
			}
		} else {
			r.Chat.AddChild(NewUserMessageComponent(textContent, r.MarkdownTheme, r.Display.OutputPad, r.Transformers))
		}
		if populateHistory && r.Editor != nil {
			r.Editor.AddToHistory(textContent)
		}
	case *ai.AssistantMessage:
		component := NewAssistantMessageComponent(typed, r.Display.HideThinkingBlock, r.MarkdownTheme,
			r.Display.HiddenThinkingLabel, r.Display.OutputPad, r.Transformers)
		component.SetMarkdownPreparation(r.MarkdownPreparation)
		r.Chat.AddChild(component)
	case *ai.ToolResultMessage:
		// Tool results render inline with their tool calls.
	case *ai.SystemMessage:
		// Not rendered.
	}
}

func decodeBashExecutionMessage(content json.RawMessage) coding.BashExecutionFields {
	var fields coding.BashExecutionFields
	if len(content) > 0 {
		_ = json.Unmarshal(content, &fields)
	}
	return fields
}

func decodeCompactionSummary(content json.RawMessage) (string, int64) {
	var fields struct {
		Summary      string `json:"summary"`
		TokensBefore int64  `json:"tokensBefore"`
	}
	if len(content) > 0 {
		_ = json.Unmarshal(content, &fields)
	}
	// The summary is model-generated session text; render it as data (D342).
	return tui.SanitizeUntrustedText(fields.Summary), fields.TokensBefore
}

func decodeBranchSummary(content json.RawMessage) string {
	var fields struct {
		Summary string `json:"summary"`
	}
	if len(content) > 0 {
		_ = json.Unmarshal(content, &fields)
	}
	return tui.SanitizeUntrustedText(fields.Summary)
}

func decodeCustomMessage(content json.RawMessage) (string, string, []string, bool) {
	var fields struct {
		CustomType string          `json:"customType"`
		Content    json.RawMessage `json:"content"`
		Display    *bool           `json:"display"`
	}
	if len(content) > 0 {
		_ = json.Unmarshal(content, &fields)
	}
	text, blocks := decodeCustomMessageText(fields.Content)
	display := fields.Display != nil && *fields.Display
	return fields.CustomType, text, blocks, display
}

// decodeCustomMessageText splits the custom message's content the way the
// reference component does (pi v1.5.0 f9a26365
// modes/interactive/components/custom-message.ts rebuild): string content is
// the text, and a block list contributes its text blocks, joined with newlines.
// The same block form reaches the model through convertCustomMessage's
// customContentToBlocks, so dropping it here rendered those messages blank.
func decodeCustomMessageText(content json.RawMessage) (string, []string) {
	if len(content) == 0 {
		return "", nil
	}
	var plain string
	if err := json.Unmarshal(content, &plain); err == nil {
		return plain, nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &blocks); err != nil {
		return "", nil
	}
	texts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	return "", texts
}

// RenderSessionItems renders a list of transcript items.
func (r *TranscriptRenderer) RenderSessionItems(items []RenderSessionItem, updateFooter bool, populateHistory bool) {
	// Lazy path: a large replay (session load, renderer swap) collects into a
	// collector container and attaches only the last window to the real chat;
	// the rest drains through MaterializeDeferred. Small renders attach
	// directly, exactly as before.
	if populateHistory && len(items) >= lazyTranscriptThresholdItems {
		r.resetDeferred()
		collector := &tui.Container{}
		realChat := r.Chat
		r.Chat = collector
		r.renderSessionItems(items, updateFooter, populateHistory)
		r.Chat = realChat

		children := collector.Children
		cut := max(len(children)-lazyTranscriptWindowComponents, 0)
		r.deferredComponents = children[:cut:cut]
		if r.Display != nil {
			r.deferredDisplay = *r.Display
		}
		for _, component := range children[cut:] {
			realChat.AddChild(component)
		}
		r.requestRender()
		return
	}
	r.resetDeferred()
	r.renderSessionItems(items, updateFooter, populateHistory)
}

// lazyTranscriptThresholdItems is the item count above which a replay
// materializes lazily.
const lazyTranscriptThresholdItems = 400

// lazyTranscriptWindowComponents is how many tail components attach
// immediately.
const lazyTranscriptWindowComponents = 120

// lazyTranscriptChunkComponents is how many deferred components attach per
// loop beat (kept small: the next paint renders each newly attached child).
const lazyTranscriptChunkComponents = 64

// MaterializeDeferred attaches one chunk of deferred transcript components at
// the given render width. It returns true while work remains; the UI loop
// calls it from its beat until it returns false. The chunk is small because
// the NEXT paint renders every newly attached child (~0.2ms each): a too-large
// chunk would just move the freeze into that frame, so the work is amortized
// over frames.
//
// With PrerenderQueue wired the chunk's render caches are warmed off the UI
// loop first (a large entry's markdown lex + styling is the last long beat).
// A call then either attaches an already-warmed chunk or hands the next one to
// the worker — never both — so a beat stays cheap.
func (r *TranscriptRenderer) MaterializeDeferred(width int) bool {
	if len(r.deferredComponents) == 0 {
		return false
	}
	if r.Display != nil && *r.Display != r.deferredDisplay {
		r.deferredDisplay = *r.Display
		r.invalidateDeferred()
	}
	if r.PrerenderQueue == nil {
		// Synchronous fallback (tests, one-shot renders): warm in place, then
		// attach, exactly as before the pre-render worker existed.
		count := min(lazyTranscriptChunkComponents, len(r.deferredComponents))
		r.refreshDeferredTail(count)
		warmComponents(r.deferredComponents[len(r.deferredComponents)-count:], width)
		r.attachDeferredTail(count)
		return len(r.deferredComponents) > 0
	}

	r.pre.mu.Lock()
	if r.pre.ready {
		if r.pre.width == width {
			count := r.pre.count
			r.pre.ready = false
			r.pre.mu.Unlock()
			r.attachDeferredTail(count)
			return len(r.deferredComponents) > 0
		}
		// Warmed for a width the terminal no longer has: the cache is keyed by
		// width, so the loop would miss it anyway. Discard and warm again; the
		// bump makes the stale warm ignore itself when it finishes.
		r.pre.ready = false
		r.pre.gen++
	}
	if r.pre.busy {
		r.pre.mu.Unlock()
		return true
	}
	count := min(lazyTranscriptChunkComponents, len(r.deferredComponents))
	gen := r.pre.gen
	r.pre.busy = true
	r.pre.mu.Unlock()
	// Component Invalidate can be extension code, so it runs unlocked; busy
	// keeps another beat from handing out this chunk, and an invalidate that
	// re-enters meanwhile bumps gen, so this warm's result is ignored.
	r.refreshDeferredTail(count)
	components := r.deferredComponents[len(r.deferredComponents)-count:]

	r.PrerenderQueue.GoContext(func(ctx context.Context) {
		warmComponentsContext(ctx, components, width)
		r.pre.mu.Lock()
		if r.pre.gen == gen && ctx.Err() == nil {
			r.pre.ready = true
			r.pre.width = width
			r.pre.count = count
		}
		r.pre.busy = false
		r.pre.mu.Unlock()
		// D199: a detached warm may finish after shutdown. Its private caches
		// are harmless, but it must not wake the torn-down renderer.
		if ctx.Err() == nil {
			r.requestRender()
		}
	})
	return true
}

// HasDeferred reports whether deferred components are still waiting to attach.
func (r *TranscriptRenderer) HasDeferred() bool {
	return len(r.deferredComponents) > 0
}

// attachDeferredTail attaches up to count components from the tail of the
// deferred queue. Components are stored oldest-first; attaching from the end
// at the top of the chat keeps the transcript order (older entries land above
// the already-attached tail and any live messages).
func (r *TranscriptRenderer) attachDeferredTail(count int) {
	for n := 0; n < count && len(r.deferredComponents) > 0; n++ {
		last := len(r.deferredComponents) - 1
		component := r.deferredComponents[last]
		r.deferredComponents[last] = nil
		r.deferredComponents = r.deferredComponents[:last]
		r.Chat.InsertChildAt(0, component)
	}
	// The queue shrank, so a staleBelow counted before this attach can point
	// past its end. refreshDeferredTail slices [len-count:staleBelow], which
	// panicked on the pre-warmed branch: it attaches without a refresh, so a
	// theme change landing between the warm and the attach left staleBelow at
	// the old length.
	if r.staleBelow > len(r.deferredComponents) {
		r.staleBelow = len(r.deferredComponents)
	}
	r.requestRender()
}

// resetDeferred drops the deferred queue and invalidates any in-flight warm so
// its result cannot land in the rebuilt transcript.
func (r *TranscriptRenderer) resetDeferred() {
	r.deferredComponents = nil
	r.staleBelow = 0
	r.pre.mu.Lock()
	r.pre.ready = false
	r.pre.gen++
	r.pre.mu.Unlock()
}

// warmComponents pre-renders every component in the list at width.
func warmComponents(components []tui.Component, width int) {
	warmComponentsContext(context.Background(), components, width)
}

func warmComponentsContext(ctx context.Context, components []tui.Component, width int) {
	for _, component := range components {
		if ctx.Err() != nil {
			return
		}
		if p, ok := component.(tui.Preparer); ok {
			p.Prepare(width)
		}
	}
}

func (r *TranscriptRenderer) renderSessionItems(items []RenderSessionItem, updateFooter bool, populateHistory bool) {
	r.goalActions = goalActionCards{}
	r.pendingTools = map[string]*ToolExecutionComponent{}
	renderedPendingTools := map[string]*ToolExecutionComponent{}

	var cacheMisses map[*ai.AssistantMessage]coding.CacheMiss
	if r.Settings != nil && r.Settings.GetNotices().CacheMisses && r.SessionInfo != nil && r.Session != nil {
		cacheMisses = map[*ai.AssistantMessage]coding.CacheMiss{}
		for _, entry := range r.SessionInfo.CollectCacheMisses(r.Session.GetModelPriceSource()) {
			cacheMisses[entry.Message] = entry.Miss
		}
	}

	if updateFooter {
		if r.Footer != nil {
			r.Footer.Invalidate()
		}
		if r.UpdateEditorBorderColor != nil {
			r.UpdateEditorBorderColor()
		}
	}

	for index := range items {
		item := &items[index]
		if item.CustomEntry != nil {
			r.AddCustomEntryToChat(item.CustomEntry)
			continue
		}
		if item.UsageEntry != nil {
			r.AddCacheWarmingUsage(item.UsageEntry)
			continue
		}
		if item.CostNotice != nil {
			r.AddCompactionCostNotice(*item.CostNotice)
			continue
		}

		assistant, isAssistant := item.Message.(*ai.AssistantMessage)
		if isAssistant {
			r.AddMessageToChat(item.Message, populateHistory)
			// A replay names the abort's retry count like the live run did, on a
			// copy: the stored message is the agent's.
			notice := runEndNotice(assistant)
			if assistant.StopReason == ai.StopAborted {
				errorMessage := "Operation aborted"
				retryAttempt := 0
				if r.Session != nil {
					retryAttempt = r.Session.GetRetryAttempt()
				}
				if retryAttempt > 0 {
					suffix := "s"
					if retryAttempt == 1 {
						suffix = ""
					}
					errorMessage = "Aborted after " + strconv.Itoa(retryAttempt) + " retry attempt" + suffix
				}
				copied := *assistant
				copied.ErrorMessage = &errorMessage
				notice = runEndNotice(&copied)
			}
			for _, content := range assistant.Content {
				toolCall, ok := content.(ai.ToolCall)
				if !ok {
					if pointer, isPointer := content.(*ai.ToolCall); isPointer {
						toolCall, ok = *pointer, true
					}
				}
				if !ok {
					continue
				}
				var definition *ToolRenderers
				if r.Session != nil {
					definition = r.Session.GetToolRenderers(toolCall.Name)
				}
				options := ToolExecutionOptions{}
				if r.Settings != nil {
					showImages := r.Settings.GetShowImages()
					options.ShowImages = &showImages
					options.ImageWidthCells = r.Settings.GetImageWidthCells()
				}
				cwd := ""
				if r.SessionInfo != nil {
					cwd = r.SessionInfo.GetCwd()
				}
				component := NewToolExecutionComponent(toolCall.Name, toolCall.ID, toolCall.Arguments,
					options, definition, r.UI, cwd)
				component.SetResultPreparation(r.MarkdownPreparation)
				component.SetExpanded(r.Display.ToolOutputExpanded)
				// A replayed transcript pads tool output exactly like a live one (upstream #10557).
				component.SetOutputPad(r.Display.OutputPad)
				r.Chat.AddChild(component)

				if notice != "" {
					// D572: the call never returned, so the frame settles as failed
					// with no output and the run's notice follows it below.
					component.UpdateResult(&SortToolResultContent{IsError: true}, false)
				} else {
					renderedPendingTools[toolCall.ID] = component
					r.goalActions.start(toolCall.Name, toolCall.ID, toolCall.Arguments)
				}
			}
			if notice != "" && assistantHasToolCalls(assistant) {
				r.Chat.AddChild(tui.NewSpacer(1))
				r.Chat.AddChild(NewThemedText(func() string {
					return ActiveTheme().Fg("error", notice)
				}, 1, 0))
			}
			if assistant.StopReason != ai.StopAborted && assistant.StopReason != ai.StopError {
				if miss, ok := cacheMisses[assistant]; ok {
					r.AddCacheMissNotice(miss)
				}
			}
			continue
		}

		if toolResult, ok := item.Message.(*ai.ToolResultMessage); ok {
			if component, ok := renderedPendingTools[toolResult.ToolCallID]; ok {
				component.SetResultDuration(toolResult.DurationMs)
				result := sortToolResultFromMessage(toolResult)
				component.UpdateResult(result, false)
				r.goalActions.finish(toolResult.ToolCallID, result, r.Chat)
				delete(renderedPendingTools, toolResult.ToolCallID)
			}
			continue
		}

		r.AddMessageToChat(item.Message, populateHistory)
	}

	maps.Copy(r.pendingTools, renderedPendingTools)
	r.requestRender()
}

// RenderSessionEntries renders compaction-aware session entries.
func (r *TranscriptRenderer) RenderSessionEntries(entries []coding.SessionEntry, updateFooter bool, populateHistory bool) {
	// The transcript these coordinates point into is about to be replaced (#9311).
	if r.ResetTextSelection != nil {
		r.ResetTextSelection()
	}
	var items []RenderSessionItem
	// entryTimes mirrors items with the append time of the entry each item
	// came from; the deferred bash frames are placed by it (D248).
	entryTimes := make([]int64, 0, len(entries))
	appendItem := func(item RenderSessionItem, at int64) {
		items = append(items, item)
		entryTimes = append(entryTimes, at)
	}
	for index := range entries {
		entry := &entries[index]
		at := replayEntryTimeMS(entry)
		if entry.Type == "custom" || (entry.Type == "usage" && entry.Kind == "cache_warm") {
			if entry.Type == "custom" {
				appendItem(RenderSessionItem{CustomEntry: entry}, at)
			} else {
				appendItem(RenderSessionItem{UsageEntry: entry}, at)
			}
			continue
		}
		var messages []ai.Message
		if r.SessionInfo != nil {
			messages = r.SessionInfo.EntryMessages(entry)
		} else {
			messages = coding.SessionEntryToContextMessages(entry)
		}
		if (entry.Type == "compaction" || entry.Type == "branch_summary") && entry.Usage != nil && len(messages) > 0 {
			for _, message := range messages {
				appendItem(RenderSessionItem{Message: message}, at)
			}
			appendItem(RenderSessionItem{CostNotice: &CompactionCostNotice{
				Type: "compaction_cost", Kind: entry.Type, Usage: *entry.Usage,
			}}, at)
			continue
		}
		for _, message := range messages {
			appendItem(RenderSessionItem{Message: message}, at)
		}
	}
	items, entryTimes = placeReplayedBashFrames(items, entryTimes)
	r.RenderSessionItems(items, updateFooter, populateHistory)
}

// replayEntryTimeMS is an entry's append time, or 0 when it cannot be read
// (such an entry never moves a deferred frame, so it fails toward the order on
// disk).
func replayEntryTimeMS(entry *coding.SessionEntry) int64 {
	if entry.Timestamp == "" {
		return 0
	}
	parsed, err := time.Parse(time.RFC3339Nano, entry.Timestamp)
	if err != nil {
		return 0
	}
	return parsed.UnixMilli()
}

// placeReplayedBashFrames puts each `!` frame at the point the live transcript
// showed it (D248). The frame joins the transcript when the command is
// triggered, but RecordBashResult appends the session entry when the command
// completes (and defers it to the turn's end while the agent streams, to keep
// tool-call ordering). The message timestamp is the command's start, so the
// frame belongs before the first entry appended after that moment: the entries
// the command ran alongside replay after it, like the tool frames the live
// transcript showed below it. A frame never moves later than its entry's own
// position, so an entry sharing the start millisecond keeps the recorded order.
func placeReplayedBashFrames(items []RenderSessionItem, entryTimes []int64) ([]RenderSessionItem, []int64) {
	type frame struct {
		item RenderSessionItem
		at   int64
		orig int
		pos  int
	}
	var frames []frame
	kept := items[:0]
	keptTimes := entryTimes[:0]
	for index := range items {
		if message, ok := items[index].Message.(*ai.CustomMessage); ok &&
			message.Role == coding.RoleBashExecution && message.Timestamp > 0 {
			frames = append(frames, frame{item: items[index], at: message.Timestamp, orig: len(kept)})
			continue
		}
		kept = append(kept, items[index])
		keptTimes = append(keptTimes, entryTimes[index])
	}
	if len(frames) == 0 {
		return items, entryTimes
	}
	for index := range frames {
		pos := sort.Search(len(keptTimes), func(j int) bool { return keptTimes[j] > frames[index].at })
		frames[index].pos = min(pos, frames[index].orig)
	}
	sort.SliceStable(frames, func(i, j int) bool {
		if frames[i].pos != frames[j].pos {
			return frames[i].pos < frames[j].pos
		}
		if frames[i].at != frames[j].at {
			return frames[i].at < frames[j].at
		}
		return frames[i].orig < frames[j].orig
	})
	mergedItems := make([]RenderSessionItem, 0, len(kept)+len(frames))
	mergedTimes := make([]int64, 0, len(kept)+len(frames))
	next := 0
	for index := range kept {
		for next < len(frames) && frames[next].pos == index {
			mergedItems = append(mergedItems, frames[next].item)
			mergedTimes = append(mergedTimes, frames[next].at)
			next++
		}
		mergedItems = append(mergedItems, kept[index])
		mergedTimes = append(mergedTimes, keptTimes[index])
	}
	for ; next < len(frames); next++ {
		mergedItems = append(mergedItems, frames[next].item)
		mergedTimes = append(mergedTimes, frames[next].at)
	}
	return mergedItems, mergedTimes
}

// cacheWarmingNotice is the trailing warming line and the spend it totals.
type cacheWarmingNotice struct {
	component *ThemedText
	total     float64
	note      string
	noteSet   bool
}

// AddCacheWarmingUsage renders a cache-warming usage entry. Back-to-back
// refreshes land on the trailing line with the cumulative cost (upstream
// interactive-mode addCacheWarmingUsage).
func (r *TranscriptRenderer) AddCacheWarmingUsage(entry *coding.SessionEntry) {
	if r.Settings == nil || !r.Settings.GetNotices().CacheWarming {
		return
	}
	total := 0.0
	if entry.Usage != nil {
		total = entry.Usage.Cost.Total
	}
	note := ""
	noteSet := entry.Note != nil
	if entry.Note != nil {
		note = *entry.Note
	}
	previous := r.cacheWarmingNotice
	children := r.Chat.Children
	if previous != nil && len(children) > 0 && children[len(children)-1] == tui.Component(previous.component) &&
		previous.note == note && previous.noteSet == noteSet {
		previous.total += total
		previous.component.Invalidate()
		return
	}
	notice := &cacheWarmingNotice{total: total, note: note, noteSet: noteSet}
	notice.component = NewThemedText(func() string {
		return ActiveTheme().Fg("dim", coding.FormatCacheWarmingUsage(notice.total, notice.note))
	}, 1, 0)
	r.cacheWarmingNotice = notice
	r.Chat.AddChild(tui.NewSpacer(1))
	r.Chat.AddChild(notice.component)
}

// RenderKeptEntriesBelowNotice renders the entries a live compaction kept,
// under a notice that earlier messages are gone (pi v1.11.0 e700f9933). The
// caller draws the summary below them, so without the notice the top of the
// chat would not say history is missing. A full render needs no notice: the
// summary itself comes first.
func (r *TranscriptRenderer) RenderKeptEntriesBelowNotice(entries []coding.SessionEntry, tokensBefore int64) {
	outputPad := 1
	if r.Display != nil {
		outputPad = r.Display.OutputPad
	}
	spacer := tui.NewSpacer(1)
	notice := NewCompactedHistoryNoticeComponent(tokensBefore, outputPad)
	r.Chat.AddChild(spacer)
	r.Chat.AddChild(notice)
	// Kept entries can render nothing (none kept, or only context edits): the
	// summary then comes right after, and the notice would only repeat it.
	r.RenderSessionEntries(entries, true, true)
	if children := r.Chat.Children; len(children) > 0 && children[len(children)-1] == notice {
		r.Chat.RemoveChild(spacer)
		r.Chat.RemoveChild(notice)
	}
}

// AddCompactionCostNotice renders a compaction/branch-summary billing notice.
func (r *TranscriptRenderer) AddCompactionCostNotice(notice CompactionCostNotice) {
	if r.Settings == nil || !r.Settings.GetNotices().CompactionCosts {
		return
	}
	totalUsage := notice.Usage
	totalUsage.TotalTokens = 0
	tokens := int64(ai.CalculateContextTokens(totalUsage))
	cost := ""
	if notice.Usage.Cost.Total >= 0.01 {
		cost = " (~$" + ai.JSNumberToFixed(notice.Usage.Cost.Total, 2) + ")"
	}
	label := "Branch summary"
	if notice.Kind == "compaction" {
		label = "Compaction"
	}
	line := label + ": "
	// D406: a live compaction reports how long the run took, in the same form as
	// the worked-for line's duration (e.g. "6m 18s · 2.0k tokens billed"), where
	// upstream prints the billed tokens alone.
	if notice.Duration > 0 {
		line += formatDuration(float64(notice.Duration.Milliseconds())) + " · "
	}
	line += FormatTokens(tokens) + " tokens billed" + cost
	r.Chat.AddChild(tui.NewSpacer(1))
	r.Chat.AddChild(NewThemedText(func() string { return ActiveTheme().Fg("warning", line) }, 1, 0))
}

// droppedReasoningDiagnostics maps a provider's input-transformation diagnostic
// to what it withheld: the provider name, the transformation type and the singular
// and plural noun (interactive-mode.ts REASONING_DROP_DIAGNOSTICS, v1.6.0).
var droppedReasoningDiagnostics = map[string]struct {
	provider string
	kind     string
	noun     [2]string
}{
	"anthropic_input_transformations": {"Anthropic", "thinking_dropped", [2]string{"thinking block", "thinking blocks"}},
	"openai_input_transformations":    {"OpenAI", "reasoning", [2]string{"reasoning item", "reasoning items"}},
}

// DroppedReasoning is what a provider withheld from the request that produced a
// message: the diagnostic kind, the count and the reasons it gave.
type DroppedReasoning struct {
	Provider string
	// Diagnostic is the provider diagnostic the counts came from, so a notice
	// compares like with like across a model switch.
	Diagnostic string
	Singular   string
	Plural     string
	Count      int
	Reasons    []string
}

// GetDroppedReasoning counts the reasoning blocks a provider reported as withheld.
func GetDroppedReasoning(message *ai.AssistantMessage) *DroppedReasoning {
	for _, diagnostic := range message.Diagnostics {
		kind, ok := droppedReasoningDiagnostics[diagnostic.Type]
		if !ok || len(diagnostic.Details) == 0 {
			continue
		}
		var details struct {
			Transformations []json.RawMessage `json:"transformations"`
		}
		if json.Unmarshal(diagnostic.Details, &details) != nil {
			continue
		}
		count := 0
		seenReason := map[string]bool{}
		var reasons []string
		for _, raw := range details.Transformations {
			var transformation map[string]any
			if json.Unmarshal(raw, &transformation) != nil || transformation == nil {
				continue
			}
			if transformation["type"] != kind.kind {
				continue
			}
			count++
			if reason, ok := transformation["reason"].(string); ok && !seenReason[reason] {
				seenReason[reason] = true
				reasons = append(reasons, reason)
			}
		}
		if count == 0 {
			continue
		}
		return &DroppedReasoning{Provider: kind.provider, Diagnostic: diagnostic.Type,
			Singular: kind.noun[0], Plural: kind.noun[1], Count: count, Reasons: reasons}
	}
	return nil
}

// CountDroppedThinkingBlocks counts the dropped-thinking diagnostics.
func CountDroppedThinkingBlocks(message *ai.AssistantMessage) int {
	if dropped := GetDroppedReasoning(message); dropped != nil {
		return dropped.Count
	}
	return 0
}

// MaybeShowThinkingDropNotice shows a notice when new thinking blocks dropped.
func (r *TranscriptRenderer) MaybeShowThinkingDropNotice(message *ai.AssistantMessage) {
	if r.Settings == nil || !r.Settings.GetNotices().ReasoningDrops || r.SessionInfo == nil {
		return
	}
	droppedCount := CountDroppedThinkingBlocks(message)
	if droppedCount == 0 {
		return
	}

	// Providers report a withheld block again on every later request that replays
	// it, so only a larger count of the *same* diagnostic means new losses
	// (upstream compares `previous?.diagnostic === dropped.diagnostic`). The
	// branch's last assistant message is the previous response: message_end
	// reaches the UI before the current message is persisted.
	var previous *DroppedReasoning
	branch := r.SessionInfo.GetBranch("")
	for _, entry := range slices.Backward(branch) {

		payload := r.SessionInfo.EntryMessage(&entry)
		if entry.Type != "message" || len(payload) == 0 {
			continue
		}
		decoded, err := ai.UnmarshalMessage(payload)
		if err != nil {
			continue
		}
		if assistant, ok := decoded.(*ai.AssistantMessage); ok {
			previous = GetDroppedReasoning(assistant)
			break
		}
	}
	current := GetDroppedReasoning(message)
	if current == nil {
		return
	}
	if previous != nil && previous.Diagnostic == current.Diagnostic && droppedCount <= previous.Count {
		return
	}
	noun := current.Plural
	if current.Count == 1 {
		noun = current.Singular
	}
	reasonText := ""
	if len(current.Reasons) > 0 {
		reasonText = ": " + strings.Join(current.Reasons, ", ")
	}
	dropped := current.Provider + " dropped " + strconv.Itoa(current.Count) + " " + noun + reasonText + " (details in session)"
	r.Chat.AddChild(tui.NewSpacer(1))
	r.Chat.AddChild(NewThemedText(func() string { return ActiveTheme().Fg("warning", dropped) }, 1, 0))
}

// MaybeShowCacheMissNotice shows a notice for a significant cache miss.
func (r *TranscriptRenderer) MaybeShowCacheMissNotice(message *ai.AssistantMessage) {
	if r.Settings == nil || !r.Settings.GetNotices().CacheMisses || r.SessionInfo == nil || r.Session == nil {
		return
	}
	miss, ok := r.SessionInfo.CacheMissFor(message, r.Session.GetModelPriceSource())
	if ok {
		r.AddCacheMissNotice(miss)
	}
}

// AddCacheMissNotice renders a cache-miss notice when it is significant.
func (r *TranscriptRenderer) AddCacheMissNotice(miss coding.CacheMiss) {
	if miss.MissedTokens < 20000 && miss.MissedCost < 0.1 {
		return
	}
	cost := ""
	if miss.MissedCost >= 0.01 {
		cost = " (~$" + ai.JSNumberToFixed(miss.MissedCost, 2) + ")"
	}
	reBilled := FormatTokens(miss.MissedTokens) + " tokens re-billed" + cost
	label := "Cache miss"
	if miss.ModelChanged {
		label = "Cache miss after model switch"
	} else if miss.IdleMs >= coding.CacheTTLMs {
		minutes := miss.IdleMs / 60000
		if miss.IdleMs%60000 >= 30000 {
			minutes++
		}
		label = "Cache miss after " + strconv.Itoa(int(minutes)) + "m idle"
	}
	line := label + ": " + reBilled
	r.Chat.AddChild(tui.NewSpacer(1))
	r.Chat.AddChild(NewThemedText(func() string { return ActiveTheme().Fg("warning", line) }, 1, 0))
}

// RenderInitialMessages renders the initial transcript and the compaction
// status.
func (r *TranscriptRenderer) RenderInitialMessages() {
	if r.SessionInfo == nil {
		return
	}
	entries := r.SessionInfo.BuildContextEntriesForLeaf()
	r.RenderSessionEntries(entries, true, true)

	// Upstream renderInitialMessages draws the untrusted-project warning here, so
	// it is present at startup and comes back with every rebuild (the tree
	// navigation's included).
	if r.RenderProjectTrustWarning != nil {
		r.RenderProjectTrustWarning()
	}

	compactionCount := r.SessionInfo.GetCompactionCount()
	if compactionCount > 0 {
		times := strconv.Itoa(compactionCount) + " times"
		if compactionCount == 1 {
			times = "1 time"
		}
		r.ShowStatus("Session compacted " + times)
	}
}

// sortToolResultFromMessage converts a tool-result message into the render
// payload.
func sortToolResultFromMessage(message *ai.ToolResultMessage) *SortToolResultContent {
	result := &SortToolResultContent{IsError: message.IsError}
	if message.Details != nil {
		result.Details = message.Details
	}
	blocks := make([]ai.Content, 0, len(message.Content))
	for _, block := range message.Content {
		blocks = append(blocks, block)
	}
	result.Content = toolResultContentFromBlocks(blocks)
	return result
}

// PendingTools returns the pending tool components (test helper).
func (r *TranscriptRenderer) PendingTools() map[string]*ToolExecutionComponent { return r.pendingTools }
