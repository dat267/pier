package interactive

import (
	"cmp"
	"context"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/goal"
	"github.com/dat267/pier/tui"
)

// Port of the run/init orchestration and the chat status/notification
// helpers of src/modes/interactive/interactive-mode.ts (init, run,
// clearEditor, showError, showWarning, showNewVersionNotification,
// showPackageUpdateNotification, getStartupExpansionState).
//
// Divergences: the collaborators are injected function values (D90); the
// extension/resource seams stay out of scope (D41).

// LatestRelease is the new-version notification payload. Upstream's feed carries
// release notes, which its card does not print either — it links to them — so the
// port carries the release page URL next to the version (D174).
type LatestRelease struct {
	Version string
	URL     string
}

// RunWiring drives init and the main loop.
type RunWiring struct {
	Startup *StartupWiring

	UI       tui.TUI
	Settings *coding.SettingsManager
	// SessionManager resolves the active manager on-owner after session swaps.
	// D210: persistence error notifications wake the loop without blocking saves.
	SessionManager func() *coding.SessionManager
	Terminal       tui.Terminal

	// HeaderContainer holds the built-in/custom header.
	HeaderContainer *tui.Container
	// BuiltInHeader is the constructed startup header.
	BuiltInHeader tui.Component
	// Chat is the transcript container.
	Chat *tui.Container
	// Display is the shared display options (error padding, header expansion).
	Display *DisplayOptions
	// Verbose forces the expanded header and the startup notices.
	Verbose bool
	// QuietStartup is the resolved quiet-startup setting (upstream
	// shouldShowStartupDetails reads it).
	QuietStartup coding.QuietStartupSetting
	// AppName is the product name.
	AppName string
	// Version is the running version.
	Version string

	// SetupKeyHandlers enables the full key handlers after tool setup.
	SetupKeyHandlers func()
	// SetupSubmitHandler enables the submit handler.
	SetupSubmitHandler func()
	// RebindSession rebinds the session (extensions/resources).
	RebindSession func(ctx context.Context) error
	// RenderInitialMessages renders the initial transcript.
	RenderInitialMessages func()
	// ShowLoadedResources renders the loaded-resource sections (skills).
	ShowLoadedResources func(force bool)
	// OnPartialEventApplied observes one applied partial-channel event
	// (test seam: partial events are otherwise superseded no-ops without a
	// streaming assistant component).
	OnPartialEventApplied func()
	// OnStarted runs once after the terminal is started (raw mode + input reader
	// live). Terminal probes that write a query belong here: a query written
	// before raw mode is echoed back into the input stream.
	OnStarted func()
	// OnThemeChange registers the theme-file watcher callback.
	OnThemeChange func(callback func()) func()
	// OnBranchChange registers the git-branch watcher callback.
	OnBranchChange func(callback func()) func()
	// LoadHighlightLanguages loads the syntax grammars in the background.
	LoadHighlightLanguages func() error
	// RefreshModelCatalogs refreshes the catalogs in the background.
	RefreshModelCatalogs func(ctx context.Context) error
	// CheckVersion checks for a new release.
	CheckVersion func(version string) (*LatestRelease, bool)
	// CheckTmux returns the tmux warning ("" when fine).
	CheckTmux func() string
	// TakeCrash returns the unnotified crash record.
	TakeCrash func() *coding.CrashRecord
	// CrashLogPath names the file the crash record was written to, for the
	// startup notice. It is resolved when the wiring is built: resolving it
	// reads the agent directory, which must not happen on the UI loop.
	CrashLogPath string
	// Prompt sends a prompt to the session.
	// Prompt submits a prompt; images ride with it the way upstream's
	// session.prompt(text, images) attaches them (@file images on the first
	// message).
	Prompt func(ctx context.Context, text string, images []ai.ImageContent) error
	// Events applies session events. Only the run loop calls it.
	Events *EventDispatcher
	// SessionEvents carries the lossless session events and PartialEvents the
	// coalescable streaming updates (interactivemode_eventqueue.go). Both are
	// producer-written, loop-consumed channels.
	SessionEvents <-chan queuedSessionEvent
	PartialEvents <-chan queuedSessionEvent
	// InputEvents carries complete terminal sequences from the stdin reader and
	// ResizeEvents the resize ticks (stage 3). The loop dispatches both.
	// D145: input, resize and signals are producer messages; the owner loop
	// dispatches input, paints on resize and handles shutdown, where upstream
	// delivers these on its single JS thread.
	InputEvents  <-chan string
	ResizeEvents <-chan struct{}
	// SignalEvents carries process signals (SIGTERM/SIGHUP) to the loop.
	SignalEvents <-chan os.Signal
	// OnSignal performs the signal work on the loop goroutine.
	OnSignal func(sig os.Signal)
	// StartWork schedules blocking work off the loop (the event dispatcher
	// uses it to run the compaction-queue flush). The loop installs it while
	// running; callers must be on the loop goroutine.
	StartWork func(fn func(context.Context) error)

	// schedule is the loop's scheduling state: the work queue, the animation
	// scan cache and the paint coalescing (interactivemode_schedule.go). runLoop
	// installs it and only the loop goroutine touches it; nil outside the loop.
	schedule *loopSchedule
	// beats counts loop iterations (the watchdog beat: a stalled loop stops
	// advancing it, so a watchdog can detect a hang).
	beats atomic.Uint64
	// PendingBeatWork reports whether a beat still has pending work (a
	// deferred transcript chunk, a thinking sweep). While it does, the loop
	// keeps ticking between frames: with no animation and no input the select
	// below has no wake-up, so a resumed session's replay would never
	// materialize.
	PendingBeatWork func() bool
	// OnBeat runs once per loop iteration (on the loop goroutine): the lazy
	// transcript materializer uses it to attach deferred chunks between
	// paints.
	OnBeat func()
	// RawInputs carries RAW stdin chunks from a raw-input terminal;
	// the loop reassembles them through RawTerminal.FeedInput on the loop
	// goroutine. Nil for sequence-mode terminals (fakes, library use).
	RawInputs <-chan string
	// RawTerminal is the raw-input terminal (nil for sequence mode).
	RawTerminal tui.RawInputTerminal
	// ShowStatus/ShowError/ShowWarning report messages.
	ShowStatus  func(message string)
	ShowError   func(message string)
	ShowWarning func(message string)
	// WarnAnthropic runs the subscription-auth warning check.
	WarnAnthropic func(ctx context.Context)
	// RequestRender requests a render.
	RequestRender func()
	// UpdateEditorBorderColor refreshes the editor border after a theme change.
	UpdateEditorBorderColor func()

	initialized bool
}

func (w *RunWiring) showWarning(message string) {
	if w.ShowWarning != nil {
		w.ShowWarning(message)
	}
}

func (w *RunWiring) showStatus(message string) {
	if w.ShowStatus != nil {
		w.ShowStatus(message)
	}
}

func (w *RunWiring) requestRender() {
	if w.RequestRender != nil {
		w.RequestRender()
	} else if w.UI != nil {
		w.UI.RequestRender(false)
	}
}

// ClearEditor empties the editor.
func (w *RunWiring) ClearEditor(setText func(string)) {
	if setText != nil {
		setText("")
	}
	w.requestRender()
}

// ShowChatError appends an error line to the chat.
func (w *RunWiring) ShowChatError(message string) {
	if w.Chat == nil {
		return
	}
	errorMessage := tui.SanitizeUntrustedText(message)
	outputPad := w.Display.OutputPad
	w.Chat.AddChild(tui.NewSpacer(1))
	w.Chat.AddChild(NewThemedText(func() string { return ActiveTheme().Fg("error", "Error: "+errorMessage) }, outputPad, 0))
	w.requestRender()
}

// ShowChatWarning appends a warning line to the chat. A notice stays a notice:
// these carry model-supplied goal text, which is unbounded (D428).
func (w *RunWiring) ShowChatWarning(message string) {
	if w.Chat == nil {
		return
	}
	warningMessage := tui.SanitizeUntrustedText(goal.CollapsedNoticeText(message))
	w.Chat.AddChild(tui.NewSpacer(1))
	w.Chat.AddChild(NewThemedText(func() string { return ActiveTheme().Fg("warning", "Warning: "+warningMessage) }, 1, 0))
	w.requestRender()
}

// upgradeCommand is how this binary is upgraded, for the update card. Upstream's
// card says `<app> update` and its command runs the package manager; the port has
// that command now, installing the release asset from GitHub instead (D174), so
// the card uses upstream's wording rather than naming `go install`.
const upgradeCommand = "pier update"

// ShowNewVersionNotification renders the update card.
func (w *RunWiring) ShowNewVersionNotification(release LatestRelease, hyperlinks bool) {
	if w.Chat == nil {
		return
	}
	// The release page, not upstream's pi.dev changelog: the notes that matter
	// are this module's releases (D174). A payload without a page (the check
	// always carries one) falls back to the release list.
	changelogURL := cmp.Or(release.URL, coding.PortReleasesPage)
	// The version and page come from the update check's response, so they are
	// data: the card printed them raw, and a control character in the page ended
	// the renderer's hyperlink early (D465).
	version := tui.SanitizeUntrustedText(release.Version)
	safeURL := tui.SanitizeUntrustedText(changelogURL)
	// Built through themed text so a theme change after startup (the system
	// theme receiving the terminal's colors) recolors the card (upstream
	// showNewVersionNotification).
	warningBorder := func(text string) string { return ActiveTheme().Fg("warning", text) }
	w.Chat.AddChild(tui.NewSpacer(1))
	w.Chat.AddChild(NewDynamicBorder(warningBorder))
	w.Chat.AddChild(NewThemedText(func() string {
		theme := ActiveTheme()
		action := theme.Fg("accent", upgradeCommand)
		updateInstruction := theme.Fg("muted", "New version "+version+" is available. Run ") + action
		return theme.Bold(theme.Fg("warning", "Update Available")) + "\n" + updateInstruction
	}, 1, 0))
	w.Chat.AddChild(NewThemedText(func() string {
		theme := ActiveTheme()
		changelogLink := theme.Fg("accent", safeURL)
		if hyperlinks {
			changelogLink = webLink(theme.Fg("accent", safeURL), safeURL)
		}
		return theme.Fg("muted", "Changelog: ") + changelogLink
	}, 1, 0))
	w.Chat.AddChild(NewDynamicBorder(warningBorder))
	w.requestRender()
}

// GetStartupExpansionState reports whether the header starts expanded.
func (w *RunWiring) GetStartupExpansionState() bool {
	return w.Verbose || w.Display.ToolOutputExpanded
}

// BuildStartupHeader builds the logo + instructions header.
func (w *RunWiring) BuildStartupHeader(scopedModels []coding.ScopedModel) tui.Component {
	theme := ActiveTheme()
	logo := theme.Bold(theme.Fg("accent", w.AppName)) + theme.Fg("dim", " "+coding.NormalizeTag(w.Version))

	hint := KeyHint
	expandedInstructions := strings.Join([]string{
		hint("app.interrupt", "to interrupt"),
		hint("app.clear", "to clear"),
		RawKeyHint(KeyText("app.clear")+" twice", "to exit"),
		hint("app.exit", "to exit (empty)"),
		hint("app.suspend", "to suspend"),
		KeyHint("tui.editor.deleteToLineEnd", "to delete to end"),
		hint("app.thinking.cycle", "to cycle thinking level"),
		RawKeyHint(KeyText("app.model.cycleForward")+"/"+KeyText("app.model.cycleBackward"), "to cycle models"),
		hint("app.model.select", "to select model"),
		hint("app.tools.expand", "to expand tools"),
		hint("app.thinking.toggle", "to expand thinking"),
		hint("app.editor.external", "for external editor"),
		RawKeyHint("/", "for commands"),
		RawKeyHint("!", "to run bash"),
		RawKeyHint("!!", "to run bash (no context)"),
		hint("app.message.followUp", "to queue follow-up"),
		hint("app.message.dequeue", "to edit all queued messages"),
		hint("app.clipboard.pasteImage", "to paste files on macOS, images, or text"),
		RawKeyHint("drop files", "to attach"),
	}, "\n")
	compactInstructions := strings.Join([]string{
		hint("app.interrupt", "interrupt"),
		RawKeyHint(KeyText("app.clear")+"/"+KeyText("app.exit"), "clear/exit"),
		RawKeyHint("/", "commands"),
		RawKeyHint("!", "bash"),
		hint("app.tools.expand", "more"),
	}, theme.Fg("muted", " · "))
	// Startup details (model scope, loaded resources) are hidden by
	// quietStartup: true or "header" (upstream shouldShowStartupDetails).
	showDetails := w.Verbose || (!w.QuietStartup.Enabled && !w.QuietStartup.Header)
	compactOnboarding := "Press " + KeyText("app.tools.expand") + " to show full startup help"
	if showDetails {
		compactOnboarding += " and loaded resources"
	}
	compactOnboarding = theme.Fg("dim", compactOnboarding+".")
	// Upstream ends the header with an onboarding line claiming the agent can
	// explain its features and look up its docs. Pier ships no docs tree
	// (D176) and the prompt carries no product-feature inventory, so the claim
	// was false; the line is dropped.
	// Model scope notice (upstream getModelScopeNotice): show the configured
	// scoped models and the cycle key while startup details are visible.
	modelScopeLine := ""
	if showDetails && len(scopedModels) > 0 {
		entries := make([]string, 0, len(scopedModels))
		for _, scoped := range scopedModels {
			if scoped.Model == nil {
				continue
			}
			entry := scoped.Model.ID
			if scoped.HasThinking {
				entry += ":" + scoped.ThinkingLevel
			}
			entries = append(entries, entry)
		}
		if len(entries) > 0 {
			cycle := KeyDisplayText("app.model.cycleForward")
			hint := ""
			if cycle != "" {
				hint = theme.Fg("muted", " ("+cycle+" to cycle)")
			}
			modelScopeLine = "\n" + theme.Fg("dim", "Model scope: "+strings.Join(entries, ", ")+hint)
		}
	}
	expanded := w.GetStartupExpansionState()
	header := NewExpandableText(
		func() string {
			return logo + "\n" + compactInstructions + "\n" + compactOnboarding + modelScopeLine
		},
		func() string { return logo + "\n" + expandedInstructions + modelScopeLine },
		expanded, 1, 0)
	return header
}

// BuildMinimalHeader builds the silenced header.
func (w *RunWiring) BuildMinimalHeader() tui.Component {
	return tui.NewText("", 0, 0, nil)
}

// Init mounts the UI, renders the header and wires the startup handlers.
func (w *RunWiring) Init(ctx context.Context, scopedModels []coding.ScopedModel, registerSignals func(), mount func(), quietStartup coding.QuietStartupSetting) {
	if w.initialized {
		return
	}
	if registerSignals != nil {
		registerSignals()
	}
	if mount != nil {
		mount()
	}
	// Before the UI and extensions start: a dialog opened during startup would
	// otherwise miss a theme file change, since cached Box output only follows
	// a theme change through invalidate() (pi v1.11.0 a8dce15a0
	// interactive-mode.ts registers onThemeChange before ui.start).
	if w.OnThemeChange != nil {
		w.OnThemeChange(func() {
			if w.UI != nil {
				w.UI.Invalidate()
			}
			if w.UpdateEditorBorderColor != nil {
				w.UpdateEditorBorderColor()
			}
			w.requestRender()
		})
	}
	if w.UI != nil {
		w.UI.Start()
	}
	w.initialized = true

	w.QuietStartup = quietStartup
	// Header (unless silenced).
	if w.HeaderContainer != nil {
		if w.Verbose || !quietStartup.Enabled {
			w.BuiltInHeader = w.BuildStartupHeader(scopedModels)
			w.HeaderContainer.AddChild(tui.NewSpacer(1))
			w.HeaderContainer.AddChild(w.BuiltInHeader)
			w.HeaderContainer.AddChild(tui.NewSpacer(1))
		} else {
			w.BuiltInHeader = w.BuildMinimalHeader()
			w.HeaderContainer.AddChild(w.BuiltInHeader)
		}
	}
	w.requestRender()

	if w.OnStarted != nil {
		w.OnStarted()
	}

	// Enable the remaining handlers after the managed-tool setup.
	if w.SetupKeyHandlers != nil {
		w.SetupKeyHandlers()
	}
	if w.SetupSubmitHandler != nil {
		w.SetupSubmitHandler()
	}
	w.requestRender()

	// Session binding before the initial messages.
	if w.RebindSession != nil {
		_ = w.RebindSession(ctx)
	}
	if w.RenderInitialMessages != nil {
		w.RenderInitialMessages()
	}
	if w.ShowLoadedResources != nil {
		w.ShowLoadedResources(false)
	}
	// Upstream sets isInitialized inside startup init, before events flow,
	// so the first-event fallback never re-runs init mid-session. Without
	// this, the dispatcher's Init (RenderInitialMessages) fired on the first
	// session event — the user's first message — re-rendering the whole
	// transcript without clearing and duplicating every entry on screen.
	if w.Events != nil {
		w.Events.Initialized = true
	}

	// Watchers.
	if w.OnBranchChange != nil {
		w.OnBranchChange(func() { w.requestRender() })
	}
	if w.Startup != nil {
		w.Startup.UpdateAvailableProviderCount()
	}
	if w.UI != nil {
		w.UI.RenderNow(false)
	}
	if w.LoadHighlightLanguages != nil {
		// Only the grammar loading (file reads and parsing) runs off the loop:
		// an invalidation walks the mounted components and drops their render
		// caches, so it goes through Post, the one entry point tui.TUI documents
		// as safe for a producer goroutine.
		ui := w.UI
		go func() {
			_ = w.LoadHighlightLanguages()
			if ui == nil {
				return
			}
			ui.Post(func() {
				if !w.initialized {
					return
				}
				ui.Invalidate()
				w.requestRender()
			})
		}()
	}
}

// InitOptions are the init orchestration knobs.
type InitOptions struct {
	ScopedModels    []coding.ScopedModel
	QuietStartup    coding.QuietStartupSetting
	RegisterSignals func()
	Mount           func()
}

// Run initializes and runs the interactive loop.
func (w *RunWiring) Run(ctx context.Context, options InitOptions, runOptions RunOptions) {
	w.Init(ctx, options.ScopedModels, options.RegisterSignals, options.Mount, options.QuietStartup)

	if !runOptions.Offline && os.Getenv("PI_OFFLINE") == "" && w.RefreshModelCatalogs != nil {
		refreshCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		go func() {
			defer cancel()
			_ = w.RefreshModelCatalogs(refreshCtx)
			if w.Startup != nil {
				w.Startup.UpdateAvailableProviderCount()
			}
		}()
	}
	go w.notifyNewVersion(runOptions.Hyperlinks)
	go w.notifyTmuxWarning()

	// Startup warnings (in upstream order).
	for _, diagnostic := range runOptions.StartupDiagnostics {
		switch diagnostic.Type {
		case "error":
			w.ShowChatError(diagnostic.Message)
		case "warning":
			w.ShowChatWarning(diagnostic.Message)
		default:
			w.showStatus(diagnostic.Message)
		}
	}
	if len(runOptions.MigratedProviders) > 0 {
		w.ShowChatWarning("Migrated credentials to auth.json: " + strings.Join(runOptions.MigratedProviders, ", "))
	}
	if runOptions.ModelsJSONError != "" {
		w.ShowChatError("models.json error: " + runOptions.ModelsJSONError)
	}
	if runOptions.ModelFallbackMessage != "" {
		w.ShowChatWarning(runOptions.ModelFallbackMessage)
	}
	// defaultsync (D151): report the sync the way the extension notified on
	// session_start — informational when it switched, a warning when the
	// configured default could not be applied.
	if runOptions.DefaultSyncMessage != "" {
		if runOptions.DefaultSyncWarning {
			w.ShowChatWarning(runOptions.DefaultSyncMessage)
		} else {
			w.ShowStatus(runOptions.DefaultSyncMessage)
		}
	}
	if w.TakeCrash != nil {
		if crash := w.TakeCrash(); crash != nil {
			w.ShowChatWarning(crashNoticeText(w.AppName, crash, w.CrashLogPath))
		}
	}
	if w.WarnAnthropic != nil {
		go w.WarnAnthropic(ctx)
	}

	// Main loop.
	if w.Startup == nil || w.Prompt == nil {
		return
	}

	// Initial messages are ordinary prompts that run before the loop accepts
	// submissions (upstream awaits them ahead of the input loop), so they are
	// seeded as pending loop work rather than into the submission channel.
	initial := make([]string, 0, 1+len(runOptions.InitialMessages))
	initialImages := runOptions.InitialImages
	if runOptions.InitialMessage != "" {
		initial = append(initial, runOptions.InitialMessage)
	} else {
		// Upstream only prompts initialMessage under `if (initialMessage)`,
		// so images without that message are dropped.
		initialImages = nil
	}
	initial = append(initial, runOptions.InitialMessages...)

	w.runLoop(ctx, initial, initialImages)
}

// renderTicks returns the active renderer's tick channel (nil when the
// renderer has its own timer, e.g. in tests that drive RenderNow directly).
func (w *RunWiring) renderTicks() <-chan struct{} {
	if w.UI == nil {
		return nil
	}
	return w.UI.RenderTicks()
}

// sessionEventDrainBudget bounds each pre-paint drain independently of producer
// activity. D197: a continuously refilled channel must not pin the UI loop.
const sessionEventDrainBudget = 64

// drainReadyEvents applies a bounded batch of queued session events. The
// caller then paints once (loop-side coalescing) and returns to the main select.
func (w *RunWiring) drainReadyEvents() {
	for drained := 0; drained < sessionEventDrainBudget; {
		before := drained
		select {
		case event, ok := <-w.SessionEvents:
			if !ok {
				w.SessionEvents = nil
				continue
			}
			drained++
			if w.Events != nil {
				w.Events.handleQueuedEvent(event)
			}
		default:
		}
		if drained == sessionEventDrainBudget {
			return
		}
		// Give both classes a turn while they are ready (D197). Lossless-first
		// draining alone starves partials when a producer keeps refilling it.
		select {
		case event, ok := <-w.PartialEvents:
			if !ok {
				w.PartialEvents = nil
				continue
			}
			drained++
			if w.Events != nil {
				w.Events.handleQueuedEvent(event)
			}
			if w.OnPartialEventApplied != nil {
				w.OnPartialEventApplied()
			}
		default:
		}
		if drained == before {
			return
		}
	}
}

// renderUI paints the current state (loop goroutine only). A paint is the only
// thing that can change a component's animation state, so it also invalidates
// the cached animation walk (D164): the next loop iteration re-walks and
// re-arms the animation timer.
func (w *RunWiring) renderUI() {
	if w.schedule != nil {
		w.schedule.invalidateScan()
	}
	if w.UI != nil {
		w.UI.RenderNow(false)
	}
}

// feedRawInput reassembles one raw stdin chunk on the loop goroutine and
// dispatches the complete sequences it carries.
func (w *RunWiring) feedRawInput(raw string) {
	if w.RawTerminal == nil || w.UI == nil {
		return
	}
	for _, sequence := range w.RawTerminal.FeedInput([]byte(raw)) {
		w.UI.HandleTerminalInput(sequence)
	}
}

// drainReadyRawInput feeds every raw chunk already queued before the caller
// paints, so a burst (mouse motion, a fast typist, a paste) is dispatched once
// and painted once rather than once per chunk — the same coalescing the event
// channels get from drainReadyEvents, and half of D164. The drain is bounded
// by the channel capacity, so a producer that never pauses cannot pin the loop
// here. Loop goroutine only.
func (w *RunWiring) drainReadyRawInput() {
	if w.RawTerminal == nil || w.UI == nil {
		return
	}
	for range loopInputCapacity {
		select {
		case raw, ok := <-w.RawInputs:
			if !ok {
				w.RawInputs = nil
				return
			}
			w.feedRawInput(raw)
		default:
			return
		}
	}
}

// LoopBeats reports the loop's iteration count (watchdog beat).
func (w *RunWiring) LoopBeats() uint64 { return w.beats.Load() }

// RunWork schedules blocking work on the loop. It never blocks, and it may
// only be called from the loop goroutine (handlers dispatch work this way);
// external goroutines must not touch the loop-owned work state. It is a no-op
// when no loop is running.
func (w *RunWiring) RunWork(fn func(context.Context) error) {
	if w.schedule != nil {
		w.schedule.runWork(fn)
	}
}

// LoopContext returns the run loop's work context. Only the loop goroutine
// may call it (the context is loop-owned state).
func (w *RunWiring) LoopContext() context.Context {
	if w.schedule == nil {
		return nil
	}
	return w.schedule.workContext()
}

// runLoopHost adapts the wiring's renderer and raw terminal to the schedule's
// seam (loopHost). Every method tolerates a missing renderer or terminal.
type runLoopHost struct{ w *RunWiring }

func (h runLoopHost) PendingWriteBytes() int64 {
	if terminal, ok := h.w.Terminal.(outputBacklog); ok {
		return terminal.PendingWriteBytes()
	}
	return 0
}

func (h runLoopHost) NextAnimation() (bool, time.Duration) {
	if h.w.UI == nil {
		return false, 0
	}
	return h.w.UI.NextAnimation()
}

func (h runLoopHost) NextInputFlushDeadline() (time.Time, bool) {
	if h.w.RawTerminal == nil {
		return time.Time{}, false
	}
	return h.w.RawTerminal.NextInputFlushDeadline()
}

func (h runLoopHost) FlushPendingInput() {
	if h.w.RawTerminal == nil || h.w.UI == nil {
		return
	}
	for _, sequence := range h.w.RawTerminal.FlushPendingInput() {
		h.w.UI.HandleTerminalInput(sequence)
	}
}

func (h runLoopHost) RenderTicks() <-chan struct{} { return h.w.renderTicks() }

func (h runLoopHost) TakeRenderRequest() (content, view bool) {
	if h.w.UI != nil {
		if consumer, ok := h.w.UI.(interface{ TakeRenderRequest() (bool, bool) }); ok {
			return consumer.TakeRenderRequest()
		}
	}
	return true, false
}

func (h runLoopHost) HasPendingBeatWork() bool {
	if h.w.PendingBeatWork == nil {
		return false
	}
	return h.w.PendingBeatWork()
}

// runLoop is the UI's single writer. It applies session events and user input
// in arrival order and runs blocking work in a goroutine so a turn's events
// keep draining while it runs (upstream awaits the prompt and processes the
// event queue meanwhile; D-row: see AGENTS.md).
func (w *RunWiring) runLoop(ctx context.Context, initialWork []string, initialImages []ai.ImageContent) {
	inputs := w.Startup.Inputs()
	// The schedule owns the loop's timers and its work queue; the select below
	// is the only thing that waits on them (interactivemode_schedule.go). It
	// paints through w.renderUI, which is also what invalidates the animation
	// scan. Coalesced render requests paint at most once per frame interval, so
	// a fast event stream (streaming deltas) cannot saturate the loop with
	// back-to-back full repaints; resize and animation paints stay immediate.
	schedule := newLoopSchedule(runLoopHost{w}, w.renderUI)
	w.schedule = schedule
	schedule.setContext(ctx)
	w.StartWork = w.RunWork
	defer func() {
		schedule.close()
		schedule.clearContext()
		w.schedule = nil
		w.StartWork = nil
	}()
	var animationCh <-chan time.Time

	for index, text := range initialWork {
		// The first starts, the rest queue behind it. Upstream attaches the @file
		// images to the initial message, so only the first prompt carries them.
		images := initialImages
		if index > 0 {
			images = nil
		}
		schedule.runWork(func(context.Context) error {
			return w.Prompt(ctx, text, images)
		})
	}

	for {
		w.beats.Add(1)
		if w.OnBeat != nil {
			w.OnBeat()
		}
		var (
			inputsCh <-chan string
			doneCh   <-chan error
		)
		if !schedule.workActive() {
			inputsCh = inputs
		} else {
			doneCh = schedule.workDone()
		}
		animationCh = schedule.arm()
		var writeErrors <-chan struct{}
		var sessionManager *coding.SessionManager
		if w.SessionManager != nil {
			sessionManager = w.SessionManager()
			if sessionManager != nil {
				writeErrors = sessionManager.WriteErrorsReady()
			}
		}

		select {
		case <-writeErrors:
			for _, failure := range sessionManager.DrainWriteErrors() {
				w.ShowChatError(failure.String())
			}
		case <-ctx.Done():
			return
		case event, ok := <-w.SessionEvents:
			if !ok {
				w.SessionEvents = nil
				continue
			}
			if w.Events != nil {
				w.Events.handleQueuedEvent(event)
			}
		case event, ok := <-w.PartialEvents:
			if !ok {
				w.PartialEvents = nil
				continue
			}
			if w.Events != nil {
				w.Events.handleQueuedEvent(event)
			}
			if w.OnPartialEventApplied != nil {
				w.OnPartialEventApplied()
			}
		case raw, ok := <-w.RawInputs:
			if !ok {
				w.RawInputs = nil
				continue
			}
			// Raw input is latency-sensitive: reassemble, dispatch every
			// complete sequence already queued, then paint once — if the
			// dispatch asked for a paint at all (D164).
			w.feedRawInput(raw)
			w.drainReadyRawInput()
			w.drainReadyEvents()
			schedule.paintIfRequested()
		case data, ok := <-w.InputEvents:
			if !ok {
				w.InputEvents = nil
				continue
			}
			// Input is latency-sensitive: dispatch, then paint once if it asked
			// for one.
			if w.UI != nil {
				w.UI.HandleTerminalInput(data)
			}
			w.drainReadyEvents()
			schedule.paintIfRequested()
		case _, ok := <-w.ResizeEvents:
			if !ok {
				w.ResizeEvents = nil
				continue
			}
			schedule.markContentRequest()
			schedule.paintNow()
		case sig, ok := <-w.SignalEvents:
			if !ok {
				w.SignalEvents = nil
				continue
			}
			if w.OnSignal != nil {
				w.OnSignal(sig)
			}
		case <-animationCh:
			// A beat that woke for an expired input flush does that in arm();
			// here the animation deadline clears so the next iteration re-walks.
			schedule.animationFired()
			schedule.flushExpiredInput()
			schedule.markContentRequest()
			schedule.paintNow()
		case <-w.renderTicks():
			// Coalesce a bounded batch of ready events, then paint once. Any
			// remaining events wake subsequent iterations (D197).
			w.drainReadyEvents()
			schedule.coalescePaint()
		case <-schedule.paintChannel():
			schedule.paintNow()
		case text := <-inputsCh:
			// Typed input carries no images; only the @file initial message does.
			schedule.runWork(func(context.Context) error { return w.Prompt(ctx, text, nil) })
		case err := <-doneCh:
			schedule.finishWork()
			if err != nil {
				w.ShowChatError(err.Error())
			}
		}
	}
}

// crashNoticeText renders the startup notice for one crash record. A terminal
// loss is not a crash: the process disappeared because its terminal went away,
// and the session is still there to resume (interactive-mode.ts
// handleTerminalLost). A real crash names the crash log and the issue tracker,
// since /bug is not ported (D258).
func crashNoticeText(appName string, crash *coding.CrashRecord, crashLogPath string) string {
	if crash.Kind == coding.CrashKindTerminalLost {
		return appName + " exited on " + crash.Timestamp + " because its terminal went away (" + crash.Message +
			"). Use /resume to continue that session."
	}
	details := ""
	if crashLogPath != "" {
		details = " The details are in " + crashLogPath + ";"
	}
	return appName + " crashed on " + crash.Timestamp + " (" + crash.Message + ")." + details +
		" Open an issue at " + coding.PortRepositoryURL + "/issues to report it."
}

// RunOptions are the run orchestration inputs.
type RunOptions struct {
	Offline              bool
	Hyperlinks           bool
	StartupDiagnostics   []StartupDiagnostic
	MigratedProviders    []string
	ModelsJSONError      string
	ModelFallbackMessage string
	// DefaultSyncMessage is the defaultsync sync notice (D151).
	DefaultSyncMessage string
	DefaultSyncWarning bool
	InitialMessage     string
	InitialMessages    []string
	// InitialImages are the @file image attachments belonging to InitialMessage
	// (upstream attaches them to that first message).
	InitialImages []ai.ImageContent
}

// StartupDiagnostic is a pre-init diagnostic.
type StartupDiagnostic struct {
	Type    string // "error" | "warning" | other
	Message string
}

// newRunWiring assembles the RunWiring (port of the corresponding InteractiveMode wiring).
func newRunWiring(app *App) *RunWiring {
	return &RunWiring{
		OnBeat: func() {
			if app.transcript.HasDeferred() {
				app.transcript.MaterializeDeferred(app.terminalWidth())
			}
			app.queue.MaterializeThinkingChunk()
			app.queue.MaterializeToolChunk()
		},
		PendingBeatWork: func() bool {
			return app.transcript.HasDeferred() || app.queue.HasThinkingChunk() || app.queue.HasToolChunk()
		},
		RawTerminal:     app.rawTerminal,
		RawInputs:       app.loopRawInputs,
		Startup:         app.startup,
		Events:          app.events,
		SessionEvents:   app.sessionEvents.Events(),
		PartialEvents:   app.sessionEvents.Partials(),
		InputEvents:     app.loopInputs,
		ResizeEvents:    app.loopResizes,
		SignalEvents:    app.loopSignals,
		OnSignal:        app.lifecycle.HandleSignal,
		UI:              app.ui,
		Settings:        app.settings,
		SessionManager:  func() *coding.SessionManager { return app.sessionMgr },
		Terminal:        app.ui.GetTerminal(),
		HeaderContainer: app.headerContainer,
		Chat:            app.chat,
		Display:         app.display,
		Verbose:         app.options.Verbose,
		AppName:         app.options.AppName,
		Version:         app.options.Version,

		SetupKeyHandlers:      app.keySetup,
		SetupSubmitHandler:    app.submitSetup,
		RenderInitialMessages: func() { app.transcript.RenderInitialMessages() },
		ShowLoadedResources:   app.showLoadedResources,
		OnThemeChange: func(callback func()) func() {
			// The theme watcher fires on its own goroutine; deliver the change
			// on the UI loop (stage 4).
			OnThemeChange(func() {
				if app.ui != nil {
					app.ui.Post(callback)
					return
				}
				callback()
			})
			return func() {}
		},
		OnBranchChange: func(callback func()) func() { return app.footerData.OnBranchChange(callback) },
		RefreshModelCatalogs: func(ctx context.Context) error {
			_, err := RefreshModelCatalogs(ctx, app.runtime)
			return err
		},
		CheckVersion: checkForNewVersionNotification,
		CheckTmux:    func() string { return app.startup.CheckTmuxKeyboardSetup(os.Getenv("TMUX") != "") },
		TakeCrash: func() *coding.CrashRecord {
			return coding.TakeUnnotifiedCrash(coding.GetCrashLogPath(app.options.AgentDir), time.Now().UnixMilli())
		},
		CrashLogPath: coding.GetCrashLogPath(app.options.AgentDir),

		Prompt: func(ctx context.Context, text string, images []ai.ImageContent) error {
			return app.session.Prompt(ctx, text, &coding.PromptOptions{Images: images})
		},
		ShowStatus:  func(message string) { app.transcript.ShowStatus(message) },
		ShowError:   app.runnerShowChatError,
		ShowWarning: app.runnerShowChatWarning,
		WarnAnthropic: func(ctx context.Context) {
			app.startup.MaybeWarnAboutAnthropicSubscriptionAuth(ctx, app.session.Model())
		},
		RequestRender:           func() { app.ui.RequestRender(false) },
		UpdateEditorBorderColor: func() { app.updateEditorBorderColor() },
		OnStarted:               func() { app.theme.ProbeTerminalBackground(); app.theme.ProbeSystemColors() },
	}
}

// notifyNewVersion runs the release check and reports the result on the UI loop.
func (w *RunWiring) notifyNewVersion(hyperlinks bool) {
	if w.CheckVersion == nil {
		return
	}
	release, ok := w.CheckVersion(w.Version)
	if !ok || release == nil {
		return
	}
	w.runOnUI(func() { w.ShowNewVersionNotification(*release, hyperlinks) })
}

// notifyTmuxWarning runs the tmux keyboard check and reports the result on the
// UI loop.
func (w *RunWiring) notifyTmuxWarning() {
	if w.CheckTmux == nil {
		return
	}
	if warning := w.CheckTmux(); warning != "" {
		w.runOnUI(func() { w.showWarning(warning) })
	}
}

// runOnUI marshals a mutation onto the UI loop: the checks above run on their
// own goroutines and every touch of the chat tree has to happen on the loop that
// renders it and routes input (upstream's checks run on its single-threaded
// event loop). A headless wiring has no loop, and runs the work inline.
func (w *RunWiring) runOnUI(fn func()) {
	if w.UI != nil {
		w.UI.Post(fn)
		return
	}
	fn()
}

// checkForNewVersionNotification adapts the release check to the wiring seam:
// only a strictly newer release of this module becomes a notification (the
// check compares semver and swallows its own errors). The request is bounded by
// the check's own timeout rather than the run context, which upstream's check
// does not take either, and it is skipped when offline.
func checkForNewVersionNotification(version string) (*LatestRelease, bool) {
	return versionNotification(coding.CheckForLatestPortRelease(context.Background(), version))
}

// versionNotification is the seam's contract: no release (offline, no newer
// version, or a failed check) means no card.
func versionNotification(release *coding.LatestRelease) (*LatestRelease, bool) {
	if release == nil {
		return nil, false
	}
	return &LatestRelease{Version: release.Version, URL: release.URL}, true
}
