package interactive

import (
	"context"
	"os"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/dat267/pier/ai"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// Port of the InteractiveMode constructor (src/modes/interactive/
// interactive-mode.ts): the composition layer that wires the ported
// interactive-mode wirings into a runnable app. main.ts owns the process-level
// boot (flags, session/services creation); this file owns the object graph.
//
// Divergences:
//   Process-level effects and resource-loader/extension collaborators are
//   injected seams (D90).
//   D133: the app's transcript session adapter returns no extension tool
//   renderers (D41); built-in and MCP tools render through their own
//   renderers, everything else through the fallback.
//   The app takes a pre-booted session/settings/runtime (main.ts builds them);
//   the syntax-grammar load, package-update check and extension rebind are
//   no-ops (out of scope).

// AppSession adapts *coding.AgentSession to the interactive-mode session
// interfaces. It adds the extension tool-renderer lookup (D133) that the
// transcript expects.
type AppSession struct {
	*coding.AgentSession
}

// GetToolRenderers resolves a tool's custom renderers: an extension-registered
// definition falling back to the built-in one. Extension mechanics are out of
// scope (D41), so this resolves to the built-in renderers, and to the MCP
// renderers for an MCP tool (extensions/mcp/tools.ts registers them with the
// tool definition upstream).
// AuthSessionHandle identifies the embedded coding session across a swap of
// the shared AppSession wrapper, so a login refresh callback can detect a
// session replacement (pi v1.11.0 7df308e0b interactive-mode.ts session identity).
func (s *AppSession) AuthSessionHandle() *coding.AgentSession { return s.AgentSession }

func (s *AppSession) GetToolRenderers(toolName string) *ToolRenderers {
	if renderers := WithBuiltInRenderers(toolName, nil); renderers != nil {
		return renderers
	}
	// An MCP tool's label is `server/tool`; it is what the frame shows.
	label := ""
	if tool := s.GetToolDefinition(toolName); tool != nil {
		label = tool.Label
	}
	return mcpToolRenderersFor(toolName, label)
}

// AppOptions are the booted collaborators the app composes.
type AppOptions struct {
	Cwd      string
	AgentDir string
	Terminal tui.Terminal

	TuiMode      string
	Version      string
	AppName      string
	QuietStartup coding.QuietStartupSetting
	Verbose      bool

	Settings    *coding.SettingsManager
	Session     *coding.AgentSession
	Runtime     *coding.ModelRuntime
	SessionMgr  *coding.SessionManager
	Keybindings *AppKeybindingsManager
	// MCP is the session's MCP manager (nil when nothing is configured). Its
	// connections started before the app; the app wires the first-turn wait
	// and attaches the late tools to the live session (upstream's extension
	// registers its tools as they connect).
	MCP *coding.McpManager

	// Offloop is the command's off-loop queue group. The app registers its own
	// queues (theme, pre-render) here and StopMode stops them all at teardown;
	// nil gives the app a group of its own.
	Offloop *offloop.Group

	// InitialThemeSetting seeds the theme controller.
	InitialThemeSetting *string
	// ProjectTrustOverride is --approve/--no-approve: it settles project trust
	// for the run without consulting or updating the trust store, which is what a
	// session switch re-resolves against.
	ProjectTrustOverride *bool
	// InitialProjectTrust is the boot answer for Cwd's project, which seeds the
	// per-project memory so a switch back to it reuses the decision.
	InitialProjectTrust *bool
	// Offline disables the startup catalog refresh.
	Offline bool
	// ProgramResumeToken is the OSC7577_TOKEN the terminal supplied, taken
	// out of the environment by the command before anything started a child
	// process. Empty means the terminal has no resume support.
	ProgramResumeToken string
	// ProgramResumeFlags are the restriction flags as typed
	// (coding.Args.ResumeFlags), repeated in the OSC 7577 resume command.
	ProgramResumeFlags []string
	// Hyperlinks enables OSC 8 links in the update cards.
	Hyperlinks bool
	// StdoutIsTTY gates the resume hint (upstream's process.stdout.isTTY).
	// Nil detects os.Stdout at shutdown.
	StdoutIsTTY *bool
	// InitialMessage/InitialMessages are sent after startup.
	InitialMessage  string
	InitialMessages []string
	// InitialImages are @file image attachments for InitialMessage.
	InitialImages []ai.ImageContent
	// ModelFallbackMessage explains a model restore or resolution fallback; it is
	// shown as a chat warning at startup.
	ModelFallbackMessage string
	// StartupDiagnostics are reported before the first render (upstream's
	// startupDiagnostics, e.g. a --models pattern that matched nothing).
	StartupDiagnostics []StartupDiagnostic

	// Process seams (D90).
	Exit                func(code int)
	WriteOut            func(text string)
	WriteErr            func(text string)
	RegisterSignal      func(sig os.Signal, handler func()) func()
	OnTerminalError     func(handler func(error)) func()
	OnUncaughtException func(handler func(error)) func()
	Platform            string
}

// App is the composed interactive mode.
type App struct {
	// projectTrustByCwd remembers each project's resolved trust for the run
	// (upstream main.ts's projectTrustByCwd): a project resolved once is neither
	// asked nor re-read, so a decision cannot change under the user's feet when
	// the store changes mid-run.
	projectTrustByCwd map[string]bool

	// AutoTrustOnReloadCwd is the cwd /reload may implicitly trust
	// (main.ts:706): captured at startup when the project has no
	// trust-requiring resources and no --approve/--no-approve override is in
	// force, so a later reload can save trust for a project that gained them
	// mid-session without persisting a run-only override.
	autoTrustOnReloadCwd string
	options              AppOptions

	// initialUI is the renderer created at composition time; the lifecycle
	// swaps it on /tui switches and the exit replay.
	initialUI tui.TUI

	ui         tui.TUI
	theme      *InteractiveThemeController
	settings   *coding.SettingsManager
	session    *AppSession
	sessionMgr *coding.SessionManager
	runtime    *coding.ModelRuntime
	// retiredCredentialWrites are the settlement channels of model runtimes a
	// session replacement retired (pi v1.11.0 7c02f8a91 agent-session-runtime.ts
	// retiredCredentialWrites).
	retiredCredentialWrites []<-chan struct{}
	keybindings             *AppKeybindingsManager

	headerContainer          *tui.Container
	loadedResourcesContainer *tui.Container
	documentContainer        *tui.Container
	chat                     *tui.Container
	pendingMessages          *tui.Container
	statusContainer          *tui.Container
	widgetAbove              *tui.Container
	widgetBelow              *tui.Container
	editorContainer          *tui.Container
	footerContainer          *tui.Container

	defaultEditor *CustomEditor
	footer        *FooterComponent
	footerData    *coding.FooterDataProvider
	// Display is the single owner of the display options shared by the
	// transcript, event dispatcher, run wiring, trust wiring and UI state.
	display    *DisplayOptions
	uiState    *InteractiveUIState
	transcript *TranscriptRenderer
	// programStatus reports OSC 7501 state to terminals that support it.
	programStatus *ProgramStatusReporter
	// programResume reports OSC 7577 resume commands to terminals that
	// support them (nil without a token).
	programResume *ProgramResumeReporter
	// mcpManager is the session's MCP manager, swapped on /reload (nil = none
	// configured). reloadMCP builds a fresh one from the re-read config.
	mcpManager *coding.McpManager
	// mcpAgentDir is the agent directory the manager's config re-reads on
	// /reload (options.AgentDir, resolved in NewApp).
	mcpAgentDir string
	// mcpOptionsOverride replaces the manager options a reload builds; the
	// tests inject fake transports through it (production: mcpOptions).
	mcpOptionsOverride func(coding.LoadedMcpConfig) coding.McpManagerOptions
	// TranscriptScrollView is the fullscreen transcript scroll view (upstream's
	// transcriptScrollView).
	transcriptScrollView *tui.ScrollView
	queue                *QueueController
	events               *EventDispatcher
	slot                 *SelectorSlot

	lifecycle    *Lifecycle
	startup      *StartupWiring
	runner       *RunWiring
	key          *KeyWiring
	submit       *SubmitWiring
	selectors    *SelectorWiring
	settingsW    *SettingsWiring
	models       *ModelWiring
	sessions     *SessionWiring
	auth         *AuthWiring
	commands     *CommandWiring
	trust        *TrustCrashWiring
	autocomplete *AutocompleteWiring

	unsubscribe func()
	// sessionEvents is the producer→loop queue (interactivemode_eventqueue.go).
	sessionEvents *sessionEventQueue
	// loopInputs/loopResizes are the terminal producers' channels: the stdin
	// reader sends complete sequences and the resize watcher sends ticks; the
	// run loop dispatches them (stage 3). loopInputsClosed releases a producer
	// parked on a full channel at shutdown.
	runCtx           atomic.Pointer[context.Context]
	loopInputs       chan string
	loopRawInputs    chan string
	rawTerminal      tui.RawInputTerminal
	loopResizes      chan struct{}
	loopSignals      chan os.Signal
	loopInputsClosed chan struct{}
	loopInputsOnce   sync.Once
	initialized      bool
	// startupNoticesShown dedupes the new-changelog startup notice.
	startupNoticesShown bool

	// prerenderQueue warms deferred transcript components off the UI loop.
	// Registered as optional work (D199). A canceled warm may finish private
	// cache work, but cannot publish its result after teardown.
	prerenderQueue *offloop.Queue
	// D199: clipboard reads belong to this mode, not a process-wide queue.
	pasteQueue     *offloop.Queue
	clipboardQueue *offloop.Queue
	markdownQueue  *offloop.Queue
	copyText       func(context.Context, string) error

	// sessionQueue runs the session-file work (open, fork write, import copy) off
	// the owner loop; the UI rebind that follows stays on the loop. postToUI is
	// where that work is handed back. Both stay nil unless the command supplies
	// an off-loop group, so a test app (no loop draining posts) runs the work
	// inline instead of waiting for a callback that never comes.
	sessionQueue *offloop.Queue
	postToUI     func(func())
	// offloopGroup owns the app's off-loop queues (theme, pre-render, paste) so
	// teardown is one StopAll. In production the command passes its group, which
	// also owns the settings and session queues.
	offloopGroup *offloop.Group
	// D200: lifetime for detached optional producers and their UI completions.
	optionalContext context.Context
	cancelOptional  context.CancelFunc
	// D201: no pending detached list, at most four running jobs.
	detachedSlots       chan struct{}
	detachedBusyPending atomic.Bool
	// detachedStartGate runs inside each detached goroutine before its work.
	// Tests hold a worker here to prove that a command uses the session it was
	// submitted for even when a switch lands before the worker starts.
	detachedStartGate func()
	// loopScheduler owns this session's /loop jobs, and loopMaxAge is a recurring
	// job's lifetime. A fired prompt is submitted through OnInput, so a loop
	// arrives as ordinary user input.
	loopScheduler *coding.LoopScheduler
	// loopNotices holds a loop command's notice until the run in flight settles
	// (D580). Loop-owned: raised by the command on the loop, flushed on settle.
	loopNotices loopNoticeQueue
	loopMaxAge  time.Duration
}

// NewApp builds the interactive-mode object graph.
// processPlatform maps runtime.GOOS to Node's process.platform value, which
// the mode's Windows-only checks compare against ("win32").
func processPlatform(goos string) string {
	if goos == "windows" {
		return "win32"
	}
	return goos
}

func NewApp(options AppOptions) *App {
	if options.Platform == "" {
		options.Platform = processPlatform(runtime.GOOS)
	}
	if options.AppName == "" {
		options.AppName = coding.AppName
	}
	if options.AgentDir == "" {
		options.AgentDir = coding.GetAgentDir()
	}
	// Upstream resolves a missing option through the settings manager, whose
	// default is fullscreen; the CLI passes the resolved mode, so this is the
	// fallback for direct construction.
	if options.TuiMode == "" {
		options.TuiMode = "fullscreen"
	}
	if options.Exit == nil {
		options.Exit = os.Exit
	}
	if options.WriteOut == nil {
		options.WriteOut = func(text string) { _, _ = os.Stdout.WriteString(text) }
	}
	if options.WriteErr == nil {
		options.WriteErr = func(text string) { _, _ = os.Stderr.WriteString(text) }
	}

	keybindings := options.Keybindings
	if keybindings == nil {
		keybindings = CreateAppKeybindings(options.AgentDir)
	}
	tui.SetKeybindings(keybindings.KeybindingsManager)

	terminal := options.Terminal
	if terminal == nil {
		terminal = tui.NewProcessTerminal(nil, nil)
	}

	options.Terminal = terminal

	app := &App{
		options:     options,
		settings:    options.Settings,
		sessionMgr:  options.SessionMgr,
		runtime:     options.Runtime,
		keybindings: keybindings,
		mcpAgentDir: options.AgentDir,
	}
	// OSC 7577 (upstream interactive-mode.ts:757): only created when the
	// terminal supplied a token. The terminal object is shared across
	// renderer swaps, so the reporter keeps writing to it.
	if options.ProgramResumeToken != "" {
		app.programResume = NewProgramResumeReporter(options.ProgramResumeToken,
			func() tui.Terminal { return terminal },
			func() (tui.ProgramResumeCommand, bool) {
				if app.sessionMgr == nil {
					return tui.ProgramResumeCommand{}, false
				}
				cwd, err := os.Getwd()
				if err != nil {
					return tui.ProgramResumeCommand{}, false
				}
				return GetProgramResumeCommand(app.sessionMgr, options.AppName, options.ProgramResumeFlags, cwd)
			})
		programResumeAfterResume.Store(app.programResume.ReportAgain)
	}

	// The /loop scheduler is created here, before any wiring, because a session
	// created without it registers no scheduling tools: the primary session comes
	// from the command, already built by the time NewApp runs. Fires are submitted
	// as ordinary input, and with no jobs it holds no timer.
	app.loopMaxAge = coding.LoopRecurringMaxAge
	app.loopScheduler = coding.NewLoopScheduler(nil, nil)
	// The busy check runs on the loop, which owns starting a run, so a fire
	// cannot slip into the message queue between the check and the submit.
	app.loopScheduler.SetFire(func(job coding.LoopJob) {
		app.ui.Post(func() {
			busy := app.session.AgentSession != nil && (app.session.IsStreaming() || app.session.IsCompacting())
			deliverLoopFire(job, busy,
				func(prompt string) { app.submit.HandleScheduledSubmit(context.Background(), prompt) },
				func() { app.loopScheduler.Postpone(loopBusyRetry) })
			// A self-paced job re-arms itself; Postpone retries one whose
			// delivery met a busy agent (D568).
		})
	})
	// Start the timer loop. Without this a job is registered and listed but never
	// fires: every scheduler test drives fireDue directly, so the missing call was
	// invisible to them.
	app.loopScheduler.Start()

	// One owner for the off-loop queues. The command passes its group so a
	// single StopAll at teardown covers the settings and session queues too; a
	// standalone app gets its own.
	app.offloopGroup = options.Offloop
	if app.offloopGroup == nil {
		app.offloopGroup = offloop.NewGroup()
	}

	if options.Offloop != nil {
		// Only the command's composition has a running loop to post back to.
		app.sessionQueue = app.offloopGroup.Queue()
		app.postToUI = func(fn func()) { app.ui.Post(fn) }
	}
	app.optionalContext, app.cancelOptional = context.WithCancel(context.Background())
	app.clipboardQueue = app.offloopGroup.OptionalQueue()
	app.detachedSlots = make(chan struct{}, 4)
	app.copyText = func(ctx context.Context, text string) error {
		return coding.CopyTextToClipboardWithOSC52(ctx, text, func(ctx context.Context, data string) error {
			if output, ok := terminal.(interface {
				WriteOptionalContext(context.Context, string) error
			}); ok {
				return output.WriteOptionalContext(ctx, data)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			terminal.Write(data) // custom terminal; still serialized through its sink
			return nil
		})
	}

	// Renderer + theme. app.UI is the stable forwarding reference (upstream's
	// createInteractiveTuiReference(() => this.renderer)): SwitchTuiMode swaps
	// the lifecycle's renderer and every holder of app.UI follows it.
	app.loopInputs = make(chan string, loopInputCapacity)
	app.loopRawInputs = make(chan string, loopInputCapacity)
	app.loopResizes = make(chan struct{}, 1)
	app.loopSignals = make(chan os.Signal, 4)
	app.loopInputsClosed = make(chan struct{})

	aInitialUI := app.newLoopTui(InteractiveTuiOptions{
		TuiMode:                    options.TuiMode,
		ShowHardwareCursor:         options.Settings.GetShowHardwareCursor(),
		LogDirectory:               options.AgentDir,
		Terminal:                   terminal,
		FullscreenCopyOnSelect:     new(options.Settings.GetFullscreenCopyOnSelect()),
		FullscreenWheelScrollLines: new(options.Settings.GetFullscreenWheelScrollLines()),
		OnRightClickPaste:          app.handleRightClickPaste,
	})
	app.initialUI = aInitialUI
	app.ui = &modeUI{TuiReference: tui.NewTuiReference(func() tui.TUI {
		if app.lifecycle != nil {
			if current := app.lifecycle.CurrentUI(); current != nil {
				return current
			}
		}
		return app.initialUI
	}), ctx: app.optionalContext}
	app.ui.SetClearOnShrink(options.Settings.GetClearOnShrink())
	app.theme = NewInteractiveThemeController(ThemeControllerOptions{
		UI:                  themeUIAdapter{ui: app.ui},
		GetSettingsManager:  func() ThemeSettings { return themeSettingsAdapter{options.Settings} },
		ShowError:           func(message string) { app.showError(message) },
		OnChanged:           func() { app.updateEditorBorderColor() },
		InitialThemeSetting: options.InitialThemeSetting,
		// The COLORFGBG fallback for terminals that do not answer OSC 11
		// (upstream detectTerminalBackgroundFromEnv). The live probe is the
		// deferred OSC 11 request from RunWiring.OnStarted (D165).
		Env: os.Getenv,
		// Theme loads read files from disk; the selector paths that reach the
		// controller run on the UI loop, so they load off it.
		Marshal:    func(fn func()) { app.ui.Post(fn) },
		ThemeQueue: app.offloopGroup.OptionalQueue(),
	})

	// Containers.
	app.headerContainer = &tui.Container{}
	app.loadedResourcesContainer = &tui.Container{}
	app.chat = &tui.Container{}
	// A scroll-only frame must not walk every mounted message and tool; the
	// transcript components bump their revision on every mutation (MarkDirty).
	app.chat.SkipUnchangedChildren = true
	app.documentContainer = &tui.Container{}
	app.documentContainer.AddChild(app.headerContainer)
	app.documentContainer.AddChild(app.loadedResourcesContainer)
	app.documentContainer.AddChild(newResizeDocument(app.chat, func() {
		if app.ui != nil {
			app.ui.RequestRender(false)
		}
	}))
	app.pendingMessages = &tui.Container{}
	app.statusContainer = &tui.Container{}
	app.widgetAbove = &tui.Container{}
	app.widgetBelow = &tui.Container{}
	app.editorContainer = &tui.Container{}
	app.footerContainer = &tui.Container{}

	// Editor.
	autocompleteMaxVisible := options.Settings.GetAutocompleteMaxVisible()
	if autocompleteMaxVisible == 0 {
		// A stored zero is explicit, and the reference editor clamps it to 3.
		// Go's zero option means omitted (default 5), so clamp it before
		// constructing the editor.
		autocompleteMaxVisible = 3
	}
	app.defaultEditor = NewCustomEditor(editorHostAdapter{ui: app.ui}, GetEditorTheme(), keybindings, CustomEditorOptions{
		PaddingX:               options.Settings.GetEditorPaddingX(),
		AutocompleteMaxVisible: autocompleteMaxVisible,
		EmbedWorkingStatus:     true,
	})
	app.editorContainer.AddChild(app.defaultEditor)

	// Footer + data provider.
	cwd := options.Cwd
	if cwd == "" && options.SessionMgr != nil {
		cwd = options.SessionMgr.GetCwd()
	}
	app.footerData = coding.NewFooterDataProvider(cwd, coding.FooterDataProviderOptions{})
	app.session = &AppSession{AgentSession: options.Session}
	// The primary session was built by the command before this app existed, so it
	// has no scheduler and registered no scheduling tools. Adopt it now, which
	// registers the tools and adds them to the active set, so /tools lists them
	// and the agent can call them.
	if app.settings.GetLoopFeatureEnabled() {
		app.adoptLoopScheduler()
	}
	app.footer = NewFooterComponent(app.session, app.footerData)
	// The lower divider names an armed goal (D576), the scheduled loop (D537) and
	// the backgrounded calls (D538). Read at render time through the app's
	// scheduler and the shared *AppSession, so a session switch is followed
	// without rewiring.
	app.defaultEditor.LoopActive = app.loopScheduler.Active
	app.defaultEditor.GoalActive = app.goalArmed
	app.defaultEditor.BackgroundCalls = func() int {
		if app.session.AgentSession == nil {
			return 0
		}
		return app.session.BackgroundCallCount()
	}
	app.footerContainer.AddChild(app.footer)

	// Display options: one value shared by the transcript, event dispatcher,
	// run wiring, trust wiring and UI state (see DisplayOptions). It must
	// exist before the wirings that reference it.
	app.display = &DisplayOptions{
		OutputPad:           options.Settings.GetOutputPad(),
		HideThinkingBlock:   options.Settings.GetHideThinkingBlock(),
		HiddenThinkingLabel: defaultHiddenThinkingLabel,
	}

	// Trust/crash helpers (used by the event dispatcher and lifecycle).
	app.trust = newTrustCrashWiring(app)

	// Upstream main.ts:706: capture at startup so a later /reload can save
	// an implicitly-trusted project whose cwd gained trust-requiring
	// resources during the session.
	app.projectTrustByCwd = map[string]bool{}
	if options.InitialProjectTrust != nil && options.Cwd != "" {
		app.projectTrustByCwd[coding.CanonicalizePath(coding.ResolvePath(options.Cwd, "", coding.PathInputOptions{}))] = *options.InitialProjectTrust
	}
	app.autoTrustOnReloadCwd = ""
	if options.ProjectTrustOverride == nil && app.sessionMgr != nil &&
		!coding.HasTrustRequiringProjectResources(app.sessionMgr.GetCwd()) {
		app.autoTrustOnReloadCwd = app.sessionMgr.GetCwd()
	}

	// UI state + transcript.
	app.uiState = NewInteractiveUIState(app.ui)

	app.uiState.Display = app.display
	app.uiState.FooterData = app.footerData
	app.uiState.Footer = app.footer
	app.uiState.StatusContainer = app.statusContainer
	app.uiState.ChatContainer = app.chat
	app.uiState.WidgetContainerAbove = app.widgetAbove
	app.uiState.WidgetContainerBelow = app.widgetBelow
	app.uiState.FooterContainer = app.footerContainer
	app.uiState.HeaderContainer = app.headerContainer
	app.uiState.DefaultEditor = app.defaultEditor
	app.uiState.Editor = app.defaultEditor
	app.uiState.WorkingMessage = app.uiState.DefaultWorkingMessage

	app.transcript = NewTranscriptRenderer(app.chat, app.ui, app.settings, app.session, app.sessionMgr)
	app.transcript.UpdateEditorBorderColor = func() { app.updateEditorBorderColor() }
	// Replacing the transcript drops the fullscreen selection, whose coordinates point into
	// the transcript that is going away (#9311). The renderer is resolved when a rebuild
	// happens rather than now, because the mode can change in between.
	app.transcript.ResetTextSelection = func() {
		if screen, ok := app.currentRenderer().(*tui.AltScreen); ok {
			screen.ResetTextSelection()
		}
	}
	app.prerenderQueue = app.offloopGroup.OptionalQueue()
	app.pasteQueue = app.offloopGroup.OptionalQueue()
	app.transcript.PrerenderQueue = app.prerenderQueue
	app.markdownQueue = app.offloopGroup.OptionalQueue()
	markdownPreparation := &tui.MarkdownPreparation{
		Submit: func(work func() func()) bool {
			return app.markdownQueue.TryGoContext(4, func(ctx context.Context) {
				if ctx.Err() != nil {
					return
				}
				apply := work()
				if ctx.Err() == nil {
					app.ui.Post(apply)
				}
			})
		},
		RequestRender: func() {
			// A rejected submission requests a retry during Render. Apply its
			// invalidation after that frame has cached child revisions, or the
			// rejected placeholder can be mistaken for a complete cached frame.
			app.ui.Post(func() {
				app.chat.MarkDirty()
				app.documentContainer.MarkDirty()
			})
		},
	}
	app.transcript.MarkdownPreparation = markdownPreparation
	app.transcript.Footer = app.footer
	app.transcript.Editor = app.defaultEditor
	app.transcript.Display = app.display
	// Durable goal lifecycle and round entries render as cards. Controller
	// callbacks are wired below with the idle-round launcher on every bind.
	app.transcript.EntryRenderer = GoalEntryRenderer
	// The MCP wiring: the first turn waits for the direct-tool servers (bounded,
	// upstream DEFAULT_STARTUP_WAIT_MS), attaches whatever connected, reports
	// the connection failures, and every later tool-set change attaches live.
	app.mcpManager = options.MCP
	if manager := options.MCP; manager != nil {
		app.wireMcpManager(manager)
	}
	// Upstream's renderInitialMessages draws the untrusted-project warning, so the
	// warning appears at startup and again whenever the transcript is rebuilt.
	if app.trust != nil {
		app.transcript.RenderProjectTrustWarning = app.trust.RenderProjectTrustWarningIfNeeded
	}

	app.queue = NewQueueController(app.ui, app.session, app.settings, app.defaultEditor, app.chat, app.pendingMessages)
	// The queue reports through these functions, and an unassigned one is a silent
	// no-op — every status it raised (thinking blocks, tool output, thinking
	// level, queued messages) disappeared, which made ctrl+t and ctrl+o look like
	// dead keys. Upstream's queue controller calls the mode's reporters directly.
	app.queue.ShowStatus = func(message string) { app.transcript.ShowStatus(message) }
	app.queue.ShowError = func(message string) { app.showError(message) }
	app.queue.ShowWarning = func(message string) { app.showWarning(message) }
	app.queue.WarnAnthropic = func(ctx context.Context, model *ai.Model) {
		app.startup.MaybeWarnAboutAnthropicSubscriptionAuth(ctx, model)
	}

	app.events = NewEventDispatcher(app.transcript, app.uiState, app.footer, app.settings, app.session, app.sessionMgr, app.defaultEditor)
	app.programStatus = NewProgramStatusReporter(
		func() tui.Terminal { return app.options.Terminal },
		func() string { return app.options.AppName },
		func() string {
			if app.sessionMgr == nil {
				return ""
			}
			return app.sessionMgr.GetSessionName()
		},
	)
	app.events.ProgramStatus = app.programStatus.HandleEvent
	app.events.ReportProgramResumeIfNone = func() {
		if app.programResume != nil {
			app.programResume.ReportIfNone()
		}
	}
	app.events.MarkdownPreparation = markdownPreparation
	app.events.ShowError = func(message string) { app.showError(message) }
	app.events.ShowWarning = func(message string) { app.showWarning(message) }
	app.events.UpdatePendingMessagesDisplay = app.queue.UpdatePendingMessagesDisplay
	app.events.ResetSweeps = app.queue.ResetSweeps
	app.events.UpdateTerminalTitle = func() { app.lifecycle.UpdateTerminalTitle() }
	app.events.UpdateEditorBorderColor = func() { app.updateEditorBorderColor() }
	app.events.Display = app.display
	app.events.TerminalProgress = func(active bool) { terminal.SetProgress(active) }
	app.events.FlushCompactionQueue = func(willRetry bool) {
		// The loop decides whether a run takes the messages; only an idle session
		// needs the send off the loop, because its prompt then starts a run (D860).
		queued := app.queue.FlushCompactionQueueOnLoop(willRetry)
		if len(queued) == 0 {
			return
		}
		app.events.StartWork(func(ctx context.Context) error {
			app.queue.SendCompactionQueue(ctx, queued, willRetry)
			return nil
		})
	}
	app.events.CheckShutdownRequested = app.lifecycleCheckShutdown
	// A loop notice raised during a run waits for its settle (D580).
	app.events.OnSettled = app.flushLoopNotices
	app.events.Init = func() {
		app.transcript.RenderInitialMessages()
		app.lifecycle.UpdateTerminalTitle()
	}
	// The compaction-queue flush can start a turn; run it off-loop so events
	// keep draining while it runs.
	app.events.StartWork = func(fn func(context.Context) error) {
		if app.runner.StartWork != nil {
			app.runner.StartWork(fn)
			return
		}
		_ = fn(context.Background())
	}
	// A /goal resume (or set/replace) on an idle session starts a run through
	// the same work slot as a submitted prompt, so the loop keeps draining.
	app.wireGoalController()

	app.slot = NewSelectorSlot(app.ui, app.editorContainer, app.defaultEditor)

	// Upstream initializes the widget containers with their default spacers
	// before mounting ("renderWidgets(); // Initialize with default spacer"):
	// the empty widgets-above container renders the blank line on top of the
	// divider above the input box.
	app.uiState.RenderWidgets()

	app.lifecycle = NewLifecycle(LifecycleOptions{
		UI: aInitialUI,
		CreateTui: func(mode string) tui.TUI {
			return app.newLoopTui(InteractiveTuiOptions{
				TuiMode:                    mode,
				ShowHardwareCursor:         options.Settings.GetShowHardwareCursor(),
				LogDirectory:               options.AgentDir,
				Terminal:                   terminal,
				FullscreenCopyOnSelect:     new(options.Settings.GetFullscreenCopyOnSelect()),
				FullscreenWheelScrollLines: new(options.Settings.GetFullscreenWheelScrollLines()),
				OnRightClickPaste:          app.handleRightClickPaste,
			})
		},
		Session:      app.session,
		Settings:     app.settings,
		Terminal:     terminal,
		TuiMode:      options.TuiMode,
		LogDirectory: options.AgentDir,
		AppTitle:     options.AppName,
		SessionCwd:   func() string { return app.sessionMgr.GetCwd() },
		SessionName:  func() string { return app.sessionMgr.GetSessionName() },
		Exit:         options.Exit,
		WriteOut:     options.WriteOut,
		WriteErr:     options.WriteErr,
		Platform:     options.Platform,

		SignalSink: func(sig os.Signal) {
			// Non-blocking: shutdown signals coalesce.
			select {
			case app.loopSignals <- sig:
			default:
			}
		},
		RegisterSignal:      options.RegisterSignal,
		OnTerminalError:     options.OnTerminalError,
		OnUncaughtException: options.OnUncaughtException,

		ClearProgramResume: func() {
			if app.programResume != nil {
				app.programResume.Clear()
			}
		},
		DisableThemeAutoSync: func() {
			app.theme.DisableAutoSync()
			StopThemeWatcher()
		},
		// Every exit path sweeps a tool's surviving shell tree (upstream
		// killTrackedDetachedChildren): a `!` command's background descendant must
		// not outlive pier and keep a port or a file open.
		KillDetachedChildren: coding.KillTrackedShellChildren,
		OnTuiModeSwitched: func() {
			app.theme.RebindTUI()
			app.uiState.RebindExtensionTerminalInputListeners()
		},
		RecordCrash:             func(kind string, err error) bool { return app.trust.RecordCrash(kind, err) },
		CrashReportInstructions: func() string { return app.trust.CrashReportInstructions() },
		// Upstream prints "To resume this session:" and the command on its own
		// line after the interactive shutdown (interactive-mode.ts shutdown(),
		// chalk.dim prefix), so a triple-click selects the command (#12237).
		ResumeCommand: func() string {
			stdoutIsTTY := options.StdoutIsTTY
			if stdoutIsTTY == nil {
				detected := term.IsTerminal(int(os.Stdout.Fd()))
				stdoutIsTTY = &detected
			}
			return FormatResumeCommand(app.sessionMgr, options.AppName, *stdoutIsTTY)
		},
		FormatResumeMessage: func(command string) string {
			return "\x1b[2mTo resume this session:\x1b[22m\n" + command
		},
		FullscreenExitOutput: func() string { return options.Settings.GetFullscreenExitOutput() },
		StopMode:             func(output string) { app.StopMode(output) },
	})

	app.startup = newStartupWiring(app)
	// markdownTheme reads markdown.codeBlockIndent through the startup wiring
	// (upstream getMarkdownThemeWithSettings), so the wirings take their theme
	// once it exists rather than from a settings-less copy.
	app.applyMarkdownTheme()
	// The submission channel exists from composition so the run loop always
	// has a consumer side to select on.
	app.startup.InitInputs()

	app.sessionEvents = newSessionEventQueue()

	app.runner = newRunWiring(app)

	app.selectors = newSelectorWiring(app)

	app.settingsW = newSettingsWiring(app)

	app.models = newModelWiring(app)

	app.sessions = newSessionWiring(app)

	app.auth = newAuthWiring(app)
	app.auth.ProgramStatus = app.programStatus

	app.commands = newCommandWiring(app)

	app.key = newKeyWiring(app)

	app.submit = newSubmitWiring(app)

	app.autocomplete = newAutocompleteWiring(app)

	// A seam left nil is a silent no-op at runtime (the queue reporters once
	// were: every status they raised was dropped). Validate the production
	// composition once so a forgotten assignment fails loudly here instead of
	// during a session.
	if missing := app.validateWiring(); len(missing) > 0 {
		panic("interactive app wiring incomplete: " + strings.Join(missing, ", "))
	}

	return app
}

// loopNoticeQueue defers a loop notice raised while the agent is busy to the
// moment the run settles, so the run's own status updates cannot replace it
// before the user reads it. A later notice replaces an earlier one: the queue
// reports the loop's current state, not a history (D580).
type loopNoticeQueue struct {
	pending string
	held    bool
}

// raise shows a notice now, or holds it for the next flush while busy.
func (q *loopNoticeQueue) raise(message string, busy bool, show func(string)) {
	if busy {
		q.pending, q.held = message, true
		return
	}
	q.pending, q.held = "", false
	show(message)
}

// flush shows the notice a busy raise held, once.
func (q *loopNoticeQueue) flush(show func(string)) {
	if !q.held {
		return
	}
	message := q.pending
	q.pending, q.held = "", false
	show(message)
}

// showLoopNotice reports a loop command's result the way a goal notice is
// reported, and holds it while the agent is busy (D580).
func (a *App) showLoopNotice(message string) {
	busy := a.session.AgentSession != nil && (a.session.IsStreaming() || a.session.IsCompacting())
	a.loopNotices.raise(message, busy, a.transcript.ShowStatus)
}

// flushLoopNotices shows the notice a run being in flight held back.
func (a *App) flushLoopNotices() { a.loopNotices.flush(a.transcript.ShowStatus) }

// goalArmed reports whether the current session is pursuing a goal, which the
// lower divider names as "goal" (D576). It reads the session at render time, so a
// session switch or a cleared goal changes the divider without rewiring, and a
// paused goal stops being named because nothing is pursuing it.
func (a *App) goalArmed() bool {
	if a.session.AgentSession == nil {
		return false
	}
	controller := a.session.GoalController()
	return controller != nil && controller.Snapshot().Armed
}

// validateWiring returns the names of required production seams that NewApp
// left unset. It is the guard behind the panic in NewApp and is exported to
// tests in this package through unexported access only.
func (a *App) validateWiring() []string {
	var missing []string
	require := func(name string, present bool) {
		if !present {
			missing = append(missing, name)
		}
	}
	require("ui", a.ui != nil)
	require("uiState", a.uiState != nil)
	require("display", a.display != nil)
	require("transcript", a.transcript != nil)
	require("settings", a.settings != nil)
	require("queue", a.queue != nil)
	require("events", a.events != nil)
	require("footer", a.footer != nil)
	require("footerData", a.footerData != nil)
	require("slot", a.slot != nil)
	require("lifecycle", a.lifecycle != nil)
	require("startup", a.startup != nil)
	require("runner", a.runner != nil)
	require("sessionEvents", a.sessionEvents != nil)
	require("defaultEditor", a.defaultEditor != nil)
	require("key", a.key != nil)
	require("submit", a.submit != nil)
	require("selectors", a.selectors != nil)
	require("settingsW", a.settingsW != nil)
	require("models", a.models != nil)
	require("sessions", a.sessions != nil)
	require("auth", a.auth != nil)
	require("commands", a.commands != nil)
	require("trust", a.trust != nil)
	require("autocomplete", a.autocomplete != nil)

	if a.queue != nil {
		require("queue.ShowStatus", a.queue.ShowStatus != nil)
		require("queue.ShowError", a.queue.ShowError != nil)
		require("queue.ShowWarning", a.queue.ShowWarning != nil)
	}
	if a.events != nil {
		require("events.ShowError", a.events.ShowError != nil)
		require("events.ShowWarning", a.events.ShowWarning != nil)
		require("events.UpdatePendingMessagesDisplay", a.events.UpdatePendingMessagesDisplay != nil)
		require("events.FlushCompactionQueue", a.events.FlushCompactionQueue != nil)
		require("events.CheckShutdownRequested", a.events.CheckShutdownRequested != nil)
		require("events.OnSettled", a.events.OnSettled != nil)
		require("events.Init", a.events.Init != nil)
	}
	if a.transcript != nil {
		require("transcript.Footer", a.transcript.Footer != nil)
		require("transcript.Editor", a.transcript.Editor != nil)
		require("transcript.Display", a.transcript.Display != nil)
		require("transcript.MarkdownTheme", a.transcript.MarkdownTheme != nil)
	}
	if a.runner != nil {
		require("runner.SessionManager", a.runner.SessionManager != nil)
	}
	return missing
}

// skillCommands converts the session's loaded skills into autocomplete slash
// commands (upstream builds `/skill:<name>` entries from the resource loader).
func (a *App) skillCommands() []SkillCommand {
	skills := a.session.Skills()
	commands := make([]SkillCommand, 0, len(skills))
	for _, skill := range skills {
		commands = append(commands, SkillCommand{
			Name: skill.Name, Description: skill.Description, FilePath: skill.FilePath,
			SourceInfo: skill.SourceInfo,
		})
	}
	return commands
}

// Init initializes and mounts the app.
func (a *App) Init(ctx context.Context) {
	if a.initialized {
		return
	}
	a.lifecycle.RegisterSignalHandlers()
	a.theme.ApplyFromSettings()
	// Build the shared fullscreen layout (scrollable transcript + fixed dock)
	// and mount it as the renderer's layout root (upstream init).
	theme := ActiveTheme()
	viewport := CreateChatViewport(ChatViewportOptions{
		Document:            a.documentContainer,
		PendingMessages:     a.pendingMessages,
		Status:              a.statusContainer,
		WidgetsAbove:        a.widgetAbove,
		Editor:              a.editorContainer,
		WidgetsBelow:        a.widgetBelow,
		Footer:              a.footerContainer,
		Scrollbar:           tui.ScrollViewScrollbar(a.settings.GetFullscreenScrollbar()),
		ScrollbarTrackStyle: func(text string) string { return theme.Fg("scrollbarTrack", text) },
		ScrollbarThumbStyle: func(text string) string { return theme.Fg("scrollbarThumb", text) },
	})
	a.transcriptScrollView = viewport.Transcript
	// The lifecycle keeps the fullscreen layout root for later mode switches:
	// mounting a fresh fullscreen renderer without it leaves the viewport
	// detached from the chat containers.
	a.lifecycle.LayoutRoot = viewport.Root
	a.lifecycle.MountInteractiveTui(a.currentRenderer(), []tui.Component{
		a.documentContainer,
		a.pendingMessages,
		a.statusContainer,
		a.widgetAbove,
		a.editorContainer,
		a.widgetBelow,
		a.footerContainer,
	}, viewport.Root)
	a.ui.SetFocus(a.defaultEditor)
	a.initialized = true
	a.lifecycle.MarkInitialized()
	if a.programStatus != nil {
		a.programStatus.Report()
	}
	if a.programResume != nil {
		a.programResume.Report()
	}

	if a.unsubscribe == nil {
		// Pure producer: the callback only enqueues; the run loop applies the
		// event on the UI goroutine (interactivemode_eventqueue.go).
		generation, enqueue, stopProducer := a.sessionEvents.newProducer()
		a.events.sessionGeneration = generation
		unsubscribe := a.session.Subscribe(enqueue)
		a.unsubscribe = func() {
			stopProducer()
			unsubscribe()
		}
	}
	a.autocomplete.SetupAutocompleteProvider()
	a.showStartupNoticesIfNeeded()
}

// /##\s+\[?(\d+\.\d+\.\d+)\]?/ (interactive-mode.ts:986), applied to the whole
// changelog blob rather than a single line, so JavaScript's `\s` matters: a
// NO-BREAK SPACE after "##" still yields the version, while Go's ASCII-only
// `\s` fell back to the running version in the collapsed notice (D743).
var changelogLatestVersionPattern = regexp.MustCompile(`##[` + ai.JSWhitespaceClass + `]+\[?(\d+)\.(\d+)\.(\d+)\]?`)

// showStartupNoticesIfNeeded shows the new-changelog notice once at startup
// (upstream showStartupNoticesIfNeeded).
func (a *App) showStartupNoticesIfNeeded() {
	if a.startupNoticesShown {
		return
	}
	a.startupNoticesShown = true
	if a.startup == nil || a.chat == nil {
		return
	}
	changelogMarkdown := a.startup.GetChangelogForDisplay()
	if changelogMarkdown == "" {
		return
	}
	theme := ActiveTheme()
	if len(a.chat.Children) > 0 {
		a.chat.AddChild(tui.NewSpacer(1))
	}
	a.chat.AddChild(NewDynamicBorder(nil))
	if a.settings.GetCollapseChangelog() {
		latestVersion := a.options.Version
		if match := changelogLatestVersionPattern.FindStringSubmatch(changelogMarkdown); match != nil {
			latestVersion = match[1] + "." + match[2] + "." + match[3]
		}
		condensed := "Updated to v" + latestVersion + ". Use " + theme.Bold("/changelog") + " to view full changelog."
		a.chat.AddChild(tui.NewText(condensed, 1, 0, nil))
	} else {
		a.chat.AddChild(NewThemedText(func() string {
			return ActiveTheme().Bold(ActiveTheme().Fg("accent", "What's New"))
		}, 1, 0))
		a.chat.AddChild(tui.NewSpacer(1))
		a.chat.AddChild(tui.NewMarkdown(ai.JSTrim(changelogMarkdown), 1, 0, *a.markdownTheme(), nil, tui.MarkdownOptions{}))
		a.chat.AddChild(tui.NewSpacer(1))
	}
	a.chat.AddChild(NewDynamicBorder(nil))
	a.ui.RequestRender(false)
}

// applySettingsDependentUI re-applies the settings-derived state (upstream
// applyRuntimeSettings, minus the terminal-capability and HTTP-dispatcher parts;
// the latter is configured once before any request exists, D254). It runs after
// /reload and after a session switch re-points the settings manager at another
// project. It returns whether applying output padding rebuilt the transcript.
func (a *App) applySettingsDependentUI() bool {
	// The apply* methods are the same ones the /settings callbacks use; this
	// path only re-reads the values, so a reload or session switch never writes
	// the setting back and both paths converge on the same UI state.
	w := a.settingsW
	// Upstream reads the markdown theme at every render site; the transcript and
	// event dispatcher hold one, so re-read it before reload's rebuild.
	a.applyMarkdownTheme()
	w.applyThinkingBlockVisibility(a.settings.GetHideThinkingBlock())
	rebuilt := w.applyOutputPad(a.settings.GetOutputPad())
	a.applyFullscreenScrollbarSetting()
	w.applyFullscreenCopyOnSelect(a.settings.GetFullscreenCopyOnSelect())
	w.applyFullscreenWheelScrollLines(a.settings.GetFullscreenWheelScrollLines())
	w.applyShowHardwareCursor(a.settings.GetShowHardwareCursor())
	w.applyClearOnShrink(a.settings.GetClearOnShrink())
	w.applyEditorPaddingX(a.settings.GetEditorPaddingX())
	w.applyAutocompleteMaxVisible(a.settings.GetAutocompleteMaxVisible())
	return rebuilt
}

// runDone returns the run context's Done channel (closed when Run's context is
// cancelled); a background context when no run is active.
func (a *App) runDone() <-chan struct{} {
	if ctx := a.runCtx.Load(); ctx != nil {
		return (*ctx).Done()
	}
	return context.Background().Done()
}

// Run initializes and runs the interactive loop.
func (a *App) Run(ctx context.Context) {
	// Last-resort restore for a return path that skipped Stop, like a panic in
	// the owner loop's cleanup (upstream's process exit handler, v1.4.0
	// 9df819de3). RestoreOnExit no-ops once the renderer stopped, and a hard kill
	// runs no Go code at all.
	defer a.restoreTerminalOnExit()
	a.runGuarded(func() { a.run(ctx) })
}

// restoreTerminalOnExit restores the terminal if the run did not stop it.
func (a *App) restoreTerminalOnExit() {
	if a.lifecycle == nil {
		return
	}
	func() {
		defer func() { _ = recover() }()
		a.lifecycle.RestoreOnExit()
	}()
}

// panicStackError carries the stack of a recovered panic to the crash report.
type panicStackError struct {
	err   error
	stack string
}

func (e *panicStackError) Error() string      { return e.err.Error() }
func (e *panicStackError) Unwrap() error      { return e.err }
func (e *panicStackError) StackTrace() string { return e.stack }

// runGuarded converts a panic escaping the owner loop into the handled crash
// upstream's process uncaughtException handler produces: the terminal is
// restored, the crash recorded and the process exits 1. Without it a panic
// would kill the process with the terminal still in raw mode on the alternate
// screen.
func (a *App) runGuarded(body func()) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		failure, ok := recovered.(error)
		if !ok {
			failure = ai.JSRecoveredError(recovered)
		}
		if a.lifecycle == nil {
			panic(recovered)
		}
		a.lifecycle.UncaughtCrash(&panicStackError{err: failure, stack: string(debug.Stack())})
	}()
	body()
}

func (a *App) run(ctx context.Context) {
	a.runCtx.Store(&ctx)
	if a.sessionEvents != nil {
		a.sessionEvents.SetContext(ctx)
	}
	if a.startup != nil {
		a.startup.SetContext(ctx)
	}
	a.Init(ctx)
	// defaultsync (D151): the session-start sync runs during creation, so its
	// notice is read back from the session and reported with the other startup
	// diagnostics.
	defaultSync := a.session.LastDefaultSync()
	// A keybindings.json that could not be used is reported with the startup
	// diagnostics, after them and before the credential migration (upstream
	// showRuntimeDiagnostics then the keybindings warning).
	startupDiagnostics := a.options.StartupDiagnostics
	if loadError := a.keybindings.GetLoadError(); loadError != "" {
		startupDiagnostics = append(append([]StartupDiagnostic{}, startupDiagnostics...), StartupDiagnostic{Type: "warning", Message: loadError})
	}
	a.runner.Run(ctx, InitOptions{
		ScopedModels:    a.session.ScopedModels(),
		QuietStartup:    a.options.QuietStartup,
		RegisterSignals: func() { a.lifecycle.RegisterSignalHandlers() },
		Mount:           func() {},
	}, RunOptions{
		Offline:              a.options.Offline,
		Hyperlinks:           a.options.Hyperlinks,
		StartupDiagnostics:   startupDiagnostics,
		ModelFallbackMessage: a.options.ModelFallbackMessage,
		InitialMessage:       a.options.InitialMessage,
		InitialMessages:      a.options.InitialMessages,
		InitialImages:        a.options.InitialImages,
		DefaultSyncMessage:   defaultSync.Message,
		DefaultSyncWarning:   defaultSync.Warning,
	})
	a.Close()
}

// Close unsubscribes and disposes the app.
func (a *App) Close() {
	a.cancelOptional()
	// A closed session arms no wakeup and leaves no timer running.
	if a.loopScheduler != nil {
		a.loopScheduler.Stop()
		a.loopScheduler = nil
	}
	// D200: a canceled run can return without invoking Shutdown. Restore the
	// terminal through the same post-persistence grace policy on that path.
	if a.lifecycle != nil && a.lifecycle.IsInitialized() && !a.lifecycle.shuttingDown.Load() {
		output := "transcript"
		if a.lifecycle.options.FullscreenExitOutput != nil {
			output = a.lifecycle.options.FullscreenExitOutput()
		}
		a.StopMode(output)
		a.lifecycle.finishShutdownOutput()
	}
	// D199: context cancellation can bypass StopMode. Close the owned queues
	// even on that exit path.
	if a.offloopGroup != nil {
		a.offloopGroup.StopAll()
	}
	if a.unsubscribe != nil {
		a.unsubscribe()
		a.unsubscribe = nil
	}
	// Release producers parked on the event/input queues (the loop has
	// stopped consuming by now).
	a.sessionEvents.Close()
	if a.startup != nil {
		a.startup.CloseInputs()
	}
	a.loopInputsOnce.Do(func() { close(a.loopInputsClosed) })
	a.footer.Dispose()
	a.footerData.Dispose()
	StopThemeWatcher()
	// A rotated OAuth token has to be saved before the process exits: an
	// in-flight refresh may already have spent the single-use token (#11692,
	// pi v1.5.2 agent-session-runtime.ts dispose). Bounded, because a wedged write
	// must not keep the user's terminal open.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if a.session != nil && a.session.ModelRuntime() != nil {
		_ = a.session.ModelRuntime().SettleCredentialWrites(ctx)
	}
settleRetired:
	for _, done := range a.retiredCredentialWrites {
		select {
		case <-done:
		case <-ctx.Done():
			break settleRetired
		}
	}
	cancel()
}

// lifecycleCheckShutdown performs a requested shutdown.
func (a *App) lifecycleCheckShutdown() { a.lifecycle.CheckShutdownRequested() }

// installRenderErrorHandler makes a main-screen render failure (a line wider
// than the terminal) end the app like upstream's uncaught exception: the
// renderer throws there and interactive mode's uncaughtCrash restores the
// terminal, prints the error, records the crash and exits 1. The render runs on
// the UI loop, which owns the lifecycle's shutdown.
func (a *App) installRenderErrorHandler(screen tui.TUI) {
	if mainScreen, ok := screen.(*tui.MainScreen); ok && a.lifecycle != nil {
		mainScreen.OnRenderError = func(err error) { a.lifecycle.UncaughtCrash(err) }
	}
}

// newLoopTui creates a renderer wired to the UI loop: terminal input and
// resize notifications are delivered as channel messages instead of being
// dispatched inline (stage 3). With a raw-input terminal the handler
// receives RAW stdin chunks; the loop reassembles them through FeedInput on
// the loop goroutine.
func (a *App) newLoopTui(options InteractiveTuiOptions) tui.TUI {
	options.CopySelection = func(text string) (bool, string) {
		accepted := a.tryCopyClipboard(text, func(err error) {
			if err == nil {
				return
			}
			a.ui.Post(func() {
				if screen, ok := a.currentRenderer().(*tui.AltScreen); ok {
					screen.Flash(err.Error())
				}
			})
		})
		if !accepted {
			return false, errClipboardBusy.Error()
		}
		return true, ""
	}
	// The global debug key runs the debug command (upstream sets
	// `ui.onDebug = () => this.handleDebugCommand()` after creating the renderer).
	if options.OnDebug == nil {
		options.OnDebug = a.runDebugCommand
	}
	screen := CreateInteractiveTui(options)
	if screen == nil {
		return screen
	}
	a.installRenderErrorHandler(screen)
	if raw, ok := options.Terminal.(tui.RawInputTerminal); ok {
		raw.EnableRawInput()
		a.rawTerminal = raw
	}
	screen.EnableLoopInput(
		func(data string) {
			select {
			case a.loopRawInputs <- data:
			case <-a.loopInputsClosed:
			case <-a.runDone():
			}
		},
		func() {
			select {
			case a.loopResizes <- struct{}{}:
			default:
			case <-a.runDone():
			}
		},
	)
	return screen
}

// runDebugCommand writes the debug log, which is what /debug does and what the
// renderer's global debug key runs (upstream wires ui.onDebug to
// handleDebugCommand).
func (a *App) runDebugCommand() {
	if a.commands == nil {
		return
	}
	a.commands.HandleDebugCommand(time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
}

// handleRightClickPaste reads the clipboard and feeds it to the focused
// component as a bracketed paste, mirroring upstream's onRightClickPaste
// (interactive-mode.ts handleRightClickPaste). The renderer only invokes it on
// a Windows terminal session. Clipboard errors are swallowed (platform may
// have no clipboard tool or deny access); the focus is re-read after the read
// like upstream guards against it moving.
func (a *App) handleRightClickPaste() {
	target := a.ui.GetFocusedComponent()
	if target == nil {
		return
	}
	a.pasteQueue.GoCoalescedContext("paste", func(ctx context.Context) {
		if ctx.Err() != nil {
			return
		}
		fail := func(err error) {
			message := "Failed to paste from clipboard: " + err.Error()
			a.ui.Post(func() {
				if ctx.Err() != nil {
					return
				}
				a.showError(message)
			})
		}
		// Copied files win over an image and text (upstream handleClipboardPaste):
		// the paths are inserted directly. A path carrying a control character is
		// rejected rather than spliced into the prompt: a newline would start a
		// second command in bash mode, and an escape sequence would reach the
		// terminal (D799).
		paths, err := a.readClipboardFilePaths(ctx)
		if err != nil {
			if ctx.Err() == nil {
				fail(err)
			}
			return
		}
		if len(paths) > 0 {
			a.ui.Post(func() {
				if ctx.Err() != nil {
					return
				}
				if a.ui.GetFocusedComponent() != target {
					return
				}
				handler, ok := target.(tui.InputHandler)
				if !ok {
					return
				}
				pasted, errMessage := a.clipboardPathPaste(paths)
				if errMessage != "" {
					a.showError("Failed to paste from clipboard: " + errMessage)
					return
				}
				handler.HandleInput("\x1b[200~" + pasted + "\x1b[201~")
				a.ui.RequestRender(false)
			})
			return
		}
		// An image on the clipboard is written to a temp file and pasted as a
		// path, so the @file image attachment path handles it (upstream
		// handleClipboardPaste).
		imagePath, err := a.readClipboardImagePath(ctx)
		if err != nil {
			if ctx.Err() == nil {
				fail(err)
			}
			return
		}
		if imagePath != "" {
			a.ui.Post(func() {
				if ctx.Err() != nil {
					return
				}
				if a.ui.GetFocusedComponent() != target {
					return
				}
				handler, ok := target.(tui.InputHandler)
				if !ok {
					return
				}
				handler.HandleInput("\x1b[200~" + imagePath + "\x1b[201~")
				a.ui.RequestRender(false)
			})
			return
		}
		text, err := readClipboardTextContext(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			fail(err)
			return
		}
		if text == "" {
			return
		}
		a.ui.Post(func() {
			if ctx.Err() != nil {
				return
			}
			if a.ui.GetFocusedComponent() != target {
				return
			}
			handler, ok := target.(tui.InputHandler)
			if !ok {
				return
			}
			handler.HandleInput("\x1b[200~" + text + "\x1b[201~")
			a.ui.RequestRender(false)
		})
	})
}

// controlCharacterPath reports whether a copied path contains a control
// character, which upstream rejects before inserting any path.
func controlCharacterPath(paths []string) (string, bool) {
	for _, path := range paths {
		if strings.ContainsFunc(path, func(r rune) bool { return unicode.IsControl(r) }) {
			return path, true
		}
	}
	return "", false
}

// clipboardPathPaste formats copied file paths the way upstream
// handleClipboardPaste inserts them: control characters reject the paste,
// bash mode shell-quotes and space-separates the paths, and a space is added
// next to adjacent non-whitespace characters. Must run on the UI loop because
// it reads the editor cursor and text.
func (a *App) clipboardPathPaste(paths []string) (pasted string, errMessage string) {
	if _, bad := controlCharacterPath(paths); bad {
		return "", "Clipboard file path contains control characters"
	}
	pasted = strings.Join(paths, "\n")
	if a.queue != nil && a.queue.IsBashMode() {
		quoted := make([]string, len(paths))
		for i, path := range paths {
			quoted[i] = QuoteIfNeeded(path)
		}
		pasted = strings.Join(quoted, " ")
	}
	return padClipboardInsertion(a.defaultEditor, pasted), ""
}

// padClipboardInsertion adds a space before and after text when the character
// adjacent to the cursor is not JavaScript whitespace (upstream
// handleClipboardPaste uses /\s/ on the line around the cursor).
func padClipboardInsertion(editor *CustomEditor, text string) string {
	if editor == nil {
		return text
	}
	line, col := editor.Cursor()
	lines := strings.Split(editor.GetText(), "\n")
	currentLine := ""
	if line >= 0 && line < len(lines) {
		currentLine = lines[line]
	}
	if col < 0 {
		col = 0
	}
	if col > len(currentLine) {
		col = len(currentLine)
	}
	leading := ""
	if col > 0 {
		before, _ := utf8.DecodeLastRuneInString(currentLine[:col])
		if !ai.IsJSSpace(before) {
			leading = " "
		}
	}
	trailing := ""
	if col < len(currentLine) {
		after, _ := utf8.DecodeRuneInString(currentLine[col:])
		if !ai.IsJSSpace(after) {
			trailing = " "
		}
	}
	return leading + text + trailing
}

// readClipboardFilePaths reads file paths copied to the clipboard. A read error
// is returned for the paste handler to report; an empty result means there are
// none and the caller should fall back to the image and text paths.
func (a *App) readClipboardFilePaths(ctx context.Context) ([]string, error) {
	paths, err := readClipboardFilePathsContext(ctx)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(paths) == 0 {
		return nil, nil
	}
	return paths, nil
}

// readClipboardImagePath reads an image from the clipboard and writes it to a
// temp file. A read or write error is returned for the paste handler to
// report; an empty path means there is no image and the caller should fall
// back to text.
func (a *App) readClipboardImagePath(ctx context.Context) (string, error) {
	image, err := readClipboardImageContext(ctx)
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if image == nil || len(image.Bytes) == 0 {
		return "", nil
	}
	path, err := coding.WriteClipboardImageTempFile(image)
	if err != nil {
		return "", err
	}
	return path, nil
}

// runDetached runs event-only work in its own goroutine without occupying
// RunWork's single work slot, so it cannot queue behind the active turn. Both
// mode teardown and run-context cancellation reach the child context.
func (a *App) runDetached(fn func(ctx context.Context) error) bool {
	if a.optionalContext.Err() != nil {
		return false
	}
	select {
	case a.detachedSlots <- struct{}{}:
	default:
		if a.detachedBusyPending.CompareAndSwap(false, true) {
			a.ui.Post(func() {
				defer a.detachedBusyPending.Store(false)
				a.showWarning("Background work busy; try again after current tasks finish.")
			})
		}
		return false
	}
	ctx, cancel := context.WithCancel(a.optionalContext)
	stopLoop := func() bool { return false }
	if a.runner != nil {
		if loopCtx := a.runner.LoopContext(); loopCtx != nil {
			stopLoop = context.AfterFunc(loopCtx, cancel)
			if loopCtx.Err() != nil {
				cancel()
			}
		}
	}
	go func() {
		defer func() { <-a.detachedSlots }()
		defer cancel()
		defer stopLoop()
		if a.detachedStartGate != nil {
			a.detachedStartGate()
		}
		if ctx.Err() == nil {
			_ = fn(ctx)
		}
	}()
	return true
}

// currentRenderer returns the concrete active renderer (upstream's
// this.renderer); app.UI is the forwarding reference.
func (a *App) currentRenderer() tui.TUI {
	if a.lifecycle != nil {
		if current := a.lifecycle.CurrentUI(); current != nil {
			return current
		}
	}
	return a.initialUI
}

// terminalWidth is the current terminal width for the deferred-transcript
// pre-render. It is read on the loop (the same call the screen makes when it
// renders); a missing terminal falls back to 80.
func (a *App) terminalWidth() int {
	if a.ui == nil {
		return 80
	}
	if terminal := a.ui.GetTerminal(); terminal != nil {
		return terminal.Columns()
	}
	return 80
}

// StopMode tears the whole mode down (upstream's stop()): the active selector,
// terminal progress, the status indicator, extension terminal input listeners,
// the footer and its data provider, the session-event subscription, the
// renderer (with the fullscreen exit output setting) and the signal handlers.
func (a *App) StopMode(fullscreenExitOutput string) {
	a.cancelOptional()
	// D199: reject new submissions and cancel optional work before draining
	// mandatory saves. Explicit flushes also cover collaborators whose queues
	// were supplied outside this group; no persistence timeout is introduced.
	if a.offloopGroup != nil {
		a.offloopGroup.StopAll()
	}
	if a.settings != nil {
		a.settings.FlushPersists()
	}
	if a.sessionMgr != nil {
		if writeErr := a.sessionMgr.FlushWrites(); writeErr != nil {
			// D210: report unresolved saves after terminal restoration/replay.
			// D200: use the remaining output grace, never direct console I/O.
			defer func() {
				message := "\r\n" + writeErr.Error() + "\r\n"
				terminal := a.lifecycle.outputTerminal()
				if sink, ok := terminal.(interface{ WriteShutdownOutput(string) bool }); ok {
					sink.WriteShutdownOutput(message)
				} else if terminal != nil {
					terminal.Write(message)
				}
			}()
		}
	}
	if a.commands == nil {
		// Teardown before Init finished: disable theme sync and stop the renderer.
		if a.theme != nil {
			a.theme.DisableAutoSync()
		}
		a.lifecycle.StopInteractiveTui(fullscreenExitOutput)
		return
	}
	a.commands.Stop(
		fullscreenExitOutput,
		func() { a.slot.DisposeActiveSelector() },
		func() { a.uiState.ClearExtensionTerminalInputListeners() },
		func() { a.footer.Dispose() },
		func() { a.footerData.Dispose() },
		func() {
			if a.unsubscribe != nil {
				a.unsubscribe()
			}
		},
		func(output string) {
			// Upstream only stops the TUI once init completed.
			if a.lifecycle.IsInitialized() {
				a.lifecycle.StopInteractiveTui(output)
			}
		},
		a.lifecycle.UnregisterSignalHandlers,
	)
}

// runnerShowChatError appends an error line.
func (a *App) runnerShowChatError(message string) { a.runner.ShowChatError(message) }

// runnerShowChatWarning appends a warning line.
func (a *App) runnerShowChatWarning(message string) { a.runner.ShowChatWarning(message) }

// keySetup enables the key handlers.
func (a *App) keySetup() { a.key.SetupKeyHandlers(func() int64 { return time.Now().UnixMilli() }) }

// submitSetup installs the editor submit handler.
func (a *App) submitSetup() {
	a.defaultEditor.OnSubmit = func(text string) {
		if a.lifecycle.IsInitialized() {
			a.submit.HandleSubmit(context.Background(), text)
		} else {
			a.submit.HandleStartupSubmit(text)
		}
	}
}

func (a *App) showError(message string) {
	if a.runner != nil {
		a.runner.ShowChatError(message)
		return
	}
	a.transcript.ShowStatus(message)
}

func (a *App) showWarning(message string) {
	if a.runner != nil {
		a.runner.ShowChatWarning(message)
		return
	}
	a.transcript.ShowStatus(message)
}

// showWarningFromWorker delivers a warning raised on a worker goroutine (the
// startup subscription-auth check, the model cycle) through the owner loop: the
// transcript tree has one writer, and app.showWarning appends to it.
func (a *App) showWarningFromWorker(message string) {
	if a.ui == nil {
		a.showWarning(message)
		return
	}
	a.ui.Post(func() { a.showWarning(message) })
}

// showStatusFromWorker delivers a status raised on a worker goroutine through
// the owner loop, like showWarningFromWorker.
func (a *App) showStatusFromWorker(message string) {
	if a.ui == nil {
		a.transcript.ShowStatus(message)
		return
	}
	a.ui.Post(func() { a.transcript.ShowStatus(message) })
}

// wireMcpManager installs the live wiring of one manager into the session:
// rebuilds attach the tools (posted to the loop), the first turn waits bounded
// for the direct-tool servers then attaches and reports, and the early tool
// sets activate through AttachSession. Called again after a /reload exchange
// with the fresh manager.
func (a *App) wireMcpManager(manager *coding.McpManager) {
	manager.SetOnToolsChange(func() {
		a.ui.Post(func() {
			if a.mcpManager != manager {
				return
			}
			_ = manager.AttachTo(a.session.AgentSession)
		})
	})
	manager.AttachSession(a.session.AgentSession)
	// The first-turn hook is once-per-session: only the manager the first turn
	// will actually see can own the wait, so install it while no turn ran yet.
	if !a.session.HasRunFirstTurn() {
		a.session.SetBeforeFirstTurn(func(ctx context.Context) {
			a.handleMCPFirstTurn(manager, ctx)
		})
	}
}

// handleMCPFirstTurn waits bounded for the direct-tool servers then attaches
// and reports. It runs on the first prompt's worker goroutine, so UI reports
// must go through the owner loop.
func (a *App) handleMCPFirstTurn(manager *coding.McpManager, ctx context.Context) {
	if !manager.WaitForDirectTools(ctx, time.Duration(coding.McpStartupWaitMs)*time.Millisecond) {
		a.showStatusFromWorker("MCP servers are still connecting; their tools become available once connected.")
	}
	_ = manager.AttachTo(a.session.AgentSession)
	for _, message := range manager.ConnectionErrors() {
		a.showWarningFromWorker(message)
	}
}

// reloadMCP exchanges the session's MCP manager for one built from the re-read
// config (upstream reload(): the extension's session_start re-runs loadConfig
// and reconnects). It runs on the owner loop; only the build when a /reload
// detaches it (see reloadMCPPlan) leaves the loop.
func (a *App) reloadMCP(ctx context.Context, cwd string) []string {
	trusted := false
	if a.settings != nil {
		trusted = a.settings.IsProjectTrusted()
	}
	next, messages := a.buildReloadedMCPManager(ctx, cwd, trusted, a.mcpManager != nil)
	a.applyReloadedMCPManager(next)
	return messages
}

// buildReloadedMCPManager loads mcp.json and starts a new manager without
// writing app state, so a detached /reload can run it off the loop. hadManager
// mirrors a.mcpManager at snapshot time: without a manager, an empty config
// starts nothing. Upstream's defaultLoadConfig reads project trust, and the
// reload's implicit trust save runs after session_start, so an untrusted
// project's .pi/mcp.json stays out of the reload.
func (a *App) buildReloadedMCPManager(ctx context.Context, cwd string, trusted, hadManager bool) (*coding.McpManager, []string) {
	config := coding.LoadMcpConfig(coding.McpConfigLoadOptions{AgentDir: a.mcpAgentDir, Cwd: cwd, ProjectTrusted: trusted})
	buildOptions := a.mcpOptions
	if a.mcpOptionsOverride != nil {
		buildOptions = a.mcpOptionsOverride
	}
	var next *coding.McpManager
	if !hadManager {
		enabled := 0
		for _, server := range config.Servers {
			if server.Config.Enabled == nil || *server.Config.Enabled {
				enabled++
			}
		}
		if enabled == 0 {
			return nil, config.Errors
		}
	}
	next = coding.NewMcpManagerAsync(ctx, buildOptions(config))
	messages := config.Errors
	if warning := coding.McpUnreachableToolsWarning(config); warning != "" {
		messages = append(slices.Clip(config.Errors), warning)
	}
	return next, messages
}

// applyReloadedMCPManager installs a built manager on the owner loop.
func (a *App) applyReloadedMCPManager(next *coding.McpManager) {
	if next == nil {
		return
	}
	if a.mcpManager != nil {
		// D444: the retired manager closes on the session queue. ReloadMCPExchange
		// would do it inline, and its Close blocks for a transport's whole
		// grace-and-kill sequence (2.50 s for a server that ignores stdin close and
		// SIGTERM) while this rebind runs on the owner loop.
		a.retireMCPManager(a.mcpManager)
	}
	a.mcpManager = next
	a.wireMcpManager(next)
}

// retireMCPManager closes the manager a session replacement left behind. Its
// Close can block for a transport's whole grace-and-kill sequence (D444), and
// nothing waits on the answer: the replacement is independent, and
// wireMcpManager ignores callbacks from a manager that is no longer attached.
// The close therefore runs on the session queue, and inline only where there is
// no queue, which is a test app and also the only writer (D442).
func (a *App) retireMCPManager(manager *coding.McpManager) {
	if manager == nil {
		return
	}
	closeManager := func() { _ = manager.Close(context.Background()) }
	if a.sessionQueue != nil {
		a.sessionQueue.Go(closeManager)
		return
	}
	closeManager()
}

// mcpOptions builds a manager option set for the CLI wiring: the config plus
// the provider-token seam (upstream's providerToken callback, resolved through
// the runtime the CLI booted). The Cwd is the session's (upstream sessionCwd).
func (a *App) mcpOptions(config coding.LoadedMcpConfig) coding.McpManagerOptions {
	runtime := a.runtime
	return coding.McpManagerOptions{
		Config: config,
		Cwd:    a.sessionMgr.GetCwd(),
		ProviderToken: func(ctx context.Context, provider string) (string, error) {
			if runtime == nil {
				return "", nil
			}
			return providerTokenFromRuntime(ctx, runtime, provider)
		},
	}
}

// providerTokenFromRuntime resolves an `auth.provider` token through the CLI's model
// runtime. A missing or unrefreshable credential yields an empty token rather than an
// error: the reference's reader catches it and returns undefined
// (`extensions/mcp/cli.ts:159-164`), so the request goes out without an Authorization
// header and the server's 401 reports that sign-in is needed. Returning the error
// instead failed the connection before any request was sent.
func providerTokenFromRuntime(_ context.Context, runtime providerTokenSource, provider string) (string, error) {
	resolution, err := runtime.GetAuth(provider, nil)
	if err != nil || resolution == nil {
		return "", nil
	}
	return resolution.Auth.APIKey, nil
}

// providerTokenSource is the part of the model runtime the token seam needs.
type providerTokenSource interface {
	GetAuth(providerID string, overrides *coding.ModelRuntimeAuthOverrides) (*ai.AuthResult, error)
}

func (a *App) updateEditorBorderColor() {
	if a.queue != nil {
		a.queue.UpdateEditorBorderColor()
	}
}

// applyReloadedSettings re-applies settings-dependent state after /reload
// (upstream applyRuntimeSettings + restoreChatBeforeSessionStart +
// themeController.applyFromSettings + setupAutocompleteProvider). It runs on
// the UI loop. Terminal capability overrides and the HTTP dispatcher have no
// port counterpart (D41 scope).
func (a *App) applyReloadedSettings() {
	rebuilt := a.applySettingsDependentUI()
	// Upstream restores the transcript once. Idle output-padding application
	// already rebuilt it; streaming application updates components in place,
	// so that path still needs the reload's full rebuild.
	if !rebuilt && a.startup != nil {
		a.startup.RebuildChatFromMessages()
	}
	// Header expansion (upstream activeHeader.setExpanded).
	if a.uiState != nil {
		if expandable, ok := IsExpandable(a.uiState.BuiltInHeader); ok {
			expandable.SetExpanded(a.display.ToolOutputExpanded)
		}
	}
	// Reloaded resources (upstream showLoadedResources after /reload).
	a.showLoadedResources(false)
	// Custom theme files are re-read from disk by ApplyFromSettings.
	a.theme.ApplyFromSettings()
	// Rebuild the autocomplete provider (upstream setupAutocompleteProvider);
	// the skills list is a func, so it re-reads on the next query.
	a.autocomplete.SetupAutocompleteProvider()
}

func (a *App) updateThinkingBlockVisibility(hidden bool) {
	a.display.HideThinkingBlock = hidden
	// Upstream re-renders the existing assistant messages without rebuilding
	// live tool components.
	for _, child := range chatChildren(a.chat) {
		if component, ok := child.(*AssistantMessageComponent); ok {
			component.SetHideThinkingBlock(hidden)
		}
	}
	a.ui.RequestRender(false)
}

func (a *App) markdownTheme() *tui.MarkdownTheme {
	theme := GetMarkdownTheme()
	if a.startup != nil {
		theme = a.startup.GetMarkdownThemeWithSettings(theme)
	}
	return &theme
}

// applyMarkdownTheme hands the current settings-derived markdown theme to the
// transcript and the event dispatcher, the two wirings that hold one; every
// component copies the value when it is built. Upstream
// (interactive-mode.ts getMarkdownThemeWithSettings) rebuilds the theme at each
// render site instead, so composition and a reload both re-read it here.
func (a *App) applyMarkdownTheme() {
	theme := a.markdownTheme()
	if a.transcript != nil {
		a.transcript.MarkdownTheme = theme
	}
	if a.events != nil {
		a.events.MarkdownTheme = theme
	}
}

// scrollToBackgroundTask scrolls the fullscreen transcript so the tool frame
// for toolCallID is at the top of the viewport and follow-end stays off (D870).
func (a *App) scrollToBackgroundTask(toolCallID string) bool {
	if a.events == nil || a.transcriptScrollView == nil {
		return false
	}
	if TuiMode(a.ui) != "fullscreen" {
		if a.transcript != nil {
			a.transcript.ShowStatus("Switch to fullscreen to scroll to the tool call.")
		}
		return true
	}
	component := a.events.pendingTools[toolCallID]
	if component == nil {
		return false
	}
	offset, ok := a.transcriptComponentOffset(component)
	if !ok {
		return false
	}
	a.transcriptScrollView.ScrollTo(offset, tui.ScrollToRequest{DisableFollow: true})
	a.ui.RequestRender(false)
	return true
}

// transcriptComponentOffset returns the transcript line where target starts.
// Both the chat container and the document container have a layout from the
// last render; the chat sits in the document's last child at one line per row.
func (a *App) transcriptComponentOffset(target tui.Component) (int, bool) {
	if a.chat == nil || a.documentContainer == nil || len(a.documentContainer.Children) == 0 {
		return 0, false
	}
	_, chatLayout := a.chat.MouseLayout()
	chatOffset, ok := layoutChildOffset(chatLayout, target)
	if !ok {
		return 0, false
	}
	_, documentLayout := a.documentContainer.MouseLayout()
	chat := a.documentContainer.Children[len(a.documentContainer.Children)-1]
	documentOffset, ok := layoutChildOffset(documentLayout, chat)
	if !ok {
		return 0, false
	}
	return documentOffset + chatOffset, true
}

func layoutChildOffset(children []struct {
	Component tui.Component
	Height    int
}, target tui.Component) (int, bool) {
	offset := 0
	for _, child := range children {
		if tui.SameComponent(child.Component, target) {
			return offset, true
		}
		offset += child.Height
	}
	return 0, false
}

// applyFullscreenScrollbarSetting applies the fullscreen scrollbar setting to the
// transcript's scroll view.
func (a *App) applyFullscreenScrollbarSetting() {
	if a.transcriptScrollView != nil {
		a.transcriptScrollView.SetScrollbar(tui.ScrollViewScrollbar(a.settings.GetFullscreenScrollbar()))
	}
}

// modelSession returns the ModelSession adapter (its ModelRuntime returns the
// selector-runtime interface).
func (a *App) modelSession() ModelSession { return appModelSession{a.session} }

// commandSession returns the CommandSession adapter for the session bound at
// call time. It holds the concrete AgentSession: a command resolved on the loop
// must keep that session even when bindSessionManager swaps the wiring later.
func (a *App) commandSession() CommandSession { return appCommandSession{a.session.AgentSession} }

// appModelSession overrides ModelRuntime to return ModelSelectorRuntime.
type appModelSession struct{ *AppSession }

func (m appModelSession) ModelRuntime() ModelSelectorRuntime { return m.AgentSession.ModelRuntime() }

// appCommandSession adapts CompactSession to the error-only signature.
type appCommandSession struct{ *coding.AgentSession }

func (c appCommandSession) CompactSession(ctx context.Context, customInstructions string) error {
	_, err := c.AgentSession.CompactSession(ctx, customInstructions)
	return err
}

// themeSettingsControllerAdapter adapts the theme controller to
// SettingsThemeController (error-returning SetThemeSetting).
type themeSettingsControllerAdapter struct{ *InteractiveThemeController }

func (a themeSettingsControllerAdapter) SetThemeSetting(theme string) error {
	a.InteractiveThemeController.SetThemeSetting(theme)
	return nil
}

// --- adapters ---------------------------------------------------------------

// themeUIAdapter adapts tui.TUI to ThemeControllerUI.
type themeUIAdapter struct{ ui tui.TUI }

func (t themeUIAdapter) Invalidate()    { t.ui.Invalidate() }
func (t themeUIAdapter) RequestRender() { t.ui.RequestRender(false) }
func (t themeUIAdapter) SetTerminalColorSchemeNotifications(enabled bool) {
	if renderer, ok := t.ui.(interface{ SetTerminalColorSchemeNotifications(bool) }); ok {
		renderer.SetTerminalColorSchemeNotifications(enabled)
	}
}
func (t themeUIAdapter) OnTerminalColorSchemeChange(listener func(theme TerminalTheme)) func() {
	if renderer, ok := t.ui.(interface {
		OnTerminalColorSchemeChange(func(tui.TerminalColorScheme)) func()
	}); ok {
		return renderer.OnTerminalColorSchemeChange(func(scheme tui.TerminalColorScheme) {
			listener(scheme)
		})
	}
	return func() {}
}

// OnTerminalBackgroundColorChange forwards OSC 11 replies.
func (t themeUIAdapter) OnTerminalBackgroundColorChange(listener func(tui.RgbColor)) func() {
	if renderer, ok := t.ui.(interface {
		OnTerminalBackgroundColorChange(func(tui.RgbColor)) func()
	}); ok {
		return renderer.OnTerminalBackgroundColorChange(listener)
	}
	return func() {}
}

// RequestTerminalBackgroundColor forwards the OSC 11 probe.
func (t themeUIAdapter) RequestTerminalBackgroundColor() {
	if renderer, ok := t.ui.(interface{ RequestTerminalBackgroundColor() }); ok {
		renderer.RequestTerminalBackgroundColor()
	}
}

// QueryTerminalColors forwards the OSC 10/11/4 query.
func (t themeUIAdapter) QueryTerminalColors(timeoutMS int, onLateReply func(tui.TerminalColors)) tui.TerminalColors {
	if renderer, ok := t.ui.(interface {
		QueryTerminalColors(int, func(tui.TerminalColors)) tui.TerminalColors
	}); ok {
		return renderer.QueryTerminalColors(timeoutMS, onLateReply)
	}
	return tui.TerminalColors{}
}

// BeginTerminalColors forwards the non-blocking OSC 10/11/4 query.
func (t themeUIAdapter) BeginTerminalColors() (tui.TerminalColorWait, bool) {
	if renderer, ok := t.ui.(interface {
		BeginTerminalColors() (tui.TerminalColorWait, bool)
	}); ok {
		return renderer.BeginTerminalColors()
	}
	return nil, false
}

// themeSettingsAdapter adapts *coding.SettingsManager to ThemeSettings.
type themeSettingsAdapter struct{ *coding.SettingsManager }

// Flush is a no-op: SetTheme persists immediately.
func (themeSettingsAdapter) Flush() {}

// editorHostAdapter adapts tui.TUI to tui.EditorHost.
type editorHostAdapter struct{ ui tui.TUI }

func (h editorHostAdapter) Rows() int                { return h.ui.GetTerminal().Rows() }
func (h editorHostAdapter) RequestRender(force bool) { h.ui.RequestRender(force) }
func (h editorHostAdapter) Post(fn func())           { h.ui.Post(fn) }
