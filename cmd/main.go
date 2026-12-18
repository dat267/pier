// Package cmd boots the port of pi's interactive coding-agent CLI: it wires
// the settings, auth, model runtime and agent session from the command-line
// flags and runs the interactive mode (coding/interactive), print mode or the
// bounded stdio RPC subset (pi v1.4.0 modes/rpc/rpc-mode.ts; ARCHITECTURE.md).
// The package manager, extensions and migrations remain out of scope.
//
// D236: the unreachable upstream packages (chord, client, protocol, server,
// telemetry, durable) have no counterpart in the built CLI's dependency graph;
// the entry composition here reaches only ai, agent, coding, coding/interactive,
// coding/rpcclient, tui and mcp.
//
// The module root's main.go is a thin wrapper over Execute, so the module is
// installable from a release asset (`pier update`) rather than
// `go install github.com/dat267/pier@latest`, which would publish this module to
// proxy.golang.org.
package cmd

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/coding/interactive"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
	"golang.org/x/term"
)

// executableName returns the invoked binary name (without the .exe suffix),
// falling back to the upstream product name.
func executableName() string {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	if name == "" || name == "." || name == string(filepath.Separator) {
		return coding.AppName
	}
	return name
}

// programResumeToken is the OSC7577_TOKEN taken from the environment in
// Execute, before anything starts a child process (upstream main.ts:619).
// It is process-wide because Execute is the single entry point; run reads
// it when composing the interactive app.
var programResumeToken string

// errAlreadyReported marks a failure that has already been written to stderr as
// a diagnostic, so main only has to set the exit status.
var errAlreadyReported = errors.New("already reported")

// reportedExitCode lets run unwind its resource/queue defers before Execute
// exits, without printing a second diagnostic or losing a signal exit status.
type reportedExitCode int

func (code reportedExitCode) Error() string { return errAlreadyReported.Error() }
func (code reportedExitCode) Unwrap() error { return errAlreadyReported }
func (code reportedExitCode) ExitCode() int { return int(code) }

// Execute runs the CLI, exiting the process on a fatal error.
func Execute() {
	// A fatal panic prints only the panicking goroutine by default. The port's
	// state is split across the UI owner loop, session writers and provider
	// goroutines, so an intermittent fault (a torn slice header, for instance)
	// needs the other goroutines' stacks to be diagnosable at all. This changes
	// dump verbosity only, never runtime behavior.
	debug.SetTraceback("all")
	// --agent-dir is applied first, before anything reads the agent dir, and
	// before subcommands are recognized so the flag works with them (main.ts,
	// pi v1.7.0).
	rest, agentDirErr := coding.ApplyAgentDirArg(os.Args[1:])
	if agentDirErr != nil {
		fmt.Fprintln(os.Stderr, coding.FormatCLIError("Error: "+agentDirErr.Error()))
		os.Exit(1)
	}
	os.Args = append([]string{os.Args[0]}, rest...)
	// Taken in every mode, before anything starts a child process: pier
	// reports its own resume command, and shells, editors and tool processes
	// it starts must not replace it or register commands that later run
	// with the user's rights (OSC 7577, upstream main.ts:618).
	programResumeToken = tui.TakeProgramResumeToken()
	// Diagnostic color follows the same supports-color decision as the pinned
	// chalk: stdout's terminal state plus the FORCE_COLOR/CI/TERM fallbacks, so
	// a redirected or CI run carries no escape codes (coding/clicolor.go).
	coding.SetCLIColorsEnabled(coding.ResolveCLIColors(
		term.IsTerminal(int(os.Stdout.Fd())), os.LookupEnv, os.Args[1:], goruntime.GOOS))
	// Before anything can reach the network: android has no /etc/resolv.conf, so
	// the pure-Go resolver needs a fallback there.
	configureResolver()
	// main.ts applies offline mode from the raw argv before auth/update
	// commands, which are dispatched before ParseArgs below.
	offlineFlag := slices.Contains(os.Args[1:], "--offline")
	applyOfflineMode(&coding.Args{Offline: offlineFlag})
	appName := executableName()
	// `pi auth check|print-api-key|print-bearer-token` runs before anything
	// else, off the raw argv (upstream runAuthCommand at the top of main).
	if handled, code := coding.RunAuthCommandNamed(appName, os.Args[1:], os.Stdout, os.Stderr); handled {
		if code != 0 {
			os.Exit(code)
		}
		return
	}
	// `pier update` installs the newest release binary (D174). It runs off argv
	// like `auth`: nothing needs to boot to replace this binary.
	if handled, code := coding.RunUpdateCommand(appName, os.Args[1:], os.Stdout, os.Stderr); handled {
		if code != 0 {
			os.Exit(code)
		}
		return
	}
	// Startup timing instrumentation (upstream's resetTimings + time("parseArgs")
	// at the top of main). PI_TIMING=1 makes the boot's cost visible, which the
	// UI-loop stall log cannot see; there is no work when it is off.
	coding.ResetTimings(coding.TimingMain)
	args := coding.ParseArgs(os.Args[1:])
	coding.Time("parseArgs", coding.TimingMain)

	// Parse diagnostics are reported before anything they would invalidate: an
	// unusable flag value should not be followed by a run that ignores it, and
	// upstream reports them straight after parsing, ahead of --version. An error
	// among them is fatal.
	reportDiagnostics(args.Diagnostics)
	if coding.HasErrorDiagnostics(args.Diagnostics) {
		os.Exit(1)
	}

	if args.Version {
		fmt.Println(coding.Version)
		return
	}
	// --export renders a session file and exits before any runtime or TUI is
	// built (upstream handles it right after --version). The output path is the
	// first positional message, which is upstream's convention.
	if args.Export != nil {
		outputPath := ""
		if len(args.Messages) > 0 {
			outputPath = args.Messages[0]
		}
		interactive.NewThemeBoot().EnableCapabilities()
		result, err := interactive.ExportFromFile(*args.Export, outputPath, "")
		if err != nil {
			fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{Type: "error", Message: err.Error()}))
			os.Exit(1)
		}
		fmt.Println("Exported to: " + result)
		return
	}
	// Unknown flags are reported once the modes that answer before a run
	// (--version, --export, --help) have had their say. Upstream reaches the
	// same point through agent-session-services: --version returns first,
	// --export handles its file first, and --help prints the error alongside
	// its help text without failing (core/agent-session-services.ts).
	unknownFlags := coding.UnknownFlagDiagnostics(args)
	if args.Help {
		reportDiagnostics(unknownFlags)
		fmt.Print(coding.PrintHelpNamed(appName))
		return
	}
	if len(unknownFlags) > 0 {
		reportDiagnostics(unknownFlags)
		os.Exit(1)
	}
	if err := run(appName, args); err != nil {
		var status interface{ ExitCode() int }
		if errors.As(err, &status) {
			os.Exit(status.ExitCode())
		}
		if !errors.Is(err, errAlreadyReported) {
			// Upstream main.ts prints a run failure as a red "Error: {message}"
			// line; the session-resolution messages it prints without that prefix
			// carry bareErrorLine.
			if bare, ok := errors.AsType[bareErrorLine](err); ok {
				fmt.Fprintln(os.Stderr, coding.FormatCLIError(bare.text))
			} else {
				reportDiagnostics([]coding.CLIDiagnostic{{Type: "error", Message: err.Error()}})
			}
		}
		os.Exit(1)
	}
}

// bareErrorLine marks a run failure the reference prints red without an
// "Error: " prefix (main.ts resolves a session and prints the message itself).
type bareErrorLine struct{ text string }

func (e bareErrorLine) Error() string { return e.text }

// reportDiagnostics prints diagnostics the way upstream's reportDiagnostics
// does: one colored line per diagnostic on stderr.
func reportDiagnostics(diagnostics []coding.CLIDiagnostic) {
	for _, diagnostic := range diagnostics {
		fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(diagnostic))
	}
}

// describeGetwdError matches v1.5.0 main.ts: a deleted working directory gets a
// plain recovery hint instead of the raw getwd error.
func describeGetwdError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("The current working directory no longer exists. Change to an existing directory and try again.")
	}
	return err
}

// cwdForCrash reports the working directory for a crash record, best effort: a
// crash record is written from paths that must not fail or block.
func cwdForCrash() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return cwd
}

// applyOfflineMode mirrors upstream main.ts, which folds --offline and a truthy
// PI_OFFLINE into the environment before anything reads it. Offline is
// process-wide there: the model runtime and the version check consult the
// environment, not the parsed arguments, and an unset variable would leave the
// release check free to reach the network under --offline.
func applyOfflineMode(args *coding.Args) {
	if !args.Offline && !coding.IsTruthyEnvFlag(os.Getenv("PI_OFFLINE")) {
		return
	}
	_ = os.Setenv("PI_OFFLINE", "1")
	_ = os.Setenv("PI_SKIP_VERSION_CHECK", "1")
}

// resolvePrintMode reports whether the run takes print mode: explicit -p or
// --mode json, or either stream being a non-TTY. RPC owns stdin as a live
// command stream, so it never takes print input.
func resolvePrintMode(args *coding.Args, stdinIsTTY, stdoutIsTTY bool) bool {
	if args.Mode == coding.CLIModeRPC {
		return false
	}
	return args.Print || args.Mode == coding.CLIModeJSON || !stdinIsTTY || !stdoutIsTTY
}

// catalogRefreshAllowedAtCreate reports whether the create-time model catalog
// refresh may use the network. Upstream refreshes at create (refreshOnCreate
// defaults to true). The interactive mode instead passes AllowModelNetwork:false
// so create only restores the persisted overlay (no request), and the background
// pass it already runs after startup (interactive.Run's RefreshModelCatalogs)
// performs the network refresh (D220). Print mode and --list-models resolve a
// model before any background pass, so they keep the create-time refresh.
func catalogRefreshAllowedAtCreate(offline, printMode, listingModels bool) bool {
	if offline {
		return false
	}
	return printMode || listingModels
}

// backgroundToolCallsFor is the startup session's backgrounding threshold
// (D538): the setting, read per run, except in print mode, which has no later
// turn for the completion notice to wake.
func backgroundToolCallsFor(printMode bool, settings *coding.SettingsManager) func() time.Duration {
	if printMode {
		return nil
	}
	return settings.GetBackgroundToolCallThreshold
}

func run(appName string, args *coding.Args) error {
	if args.Mode == coding.CLIModeRPC {
		if len(args.FileArgs) != 0 {
			return errors.New("@file arguments are not supported in RPC mode")
		}
		// D235: a headless protocol never opens a terminal picker or consumes
		// command records as answers to startup prompts.
		if args.Resume {
			return errors.New("RPC mode requires --continue or --session instead of the interactive --resume picker")
		}
	}
	ctx := context.Background()
	applyOfflineMode(args)
	// v1.2.0 main.ts resolveAppMode selects headless mode for either non-TTY
	// stream, as well as explicit -p/--mode json.
	printMode := resolvePrintMode(args, term.IsTerminal(int(os.Stdin.Fd())), term.IsTerminal(int(os.Stdout.Fd())))
	rpcMode := args.Mode == coding.CLIModeRPC
	headlessMode := printMode || rpcMode
	// Bounds the create-time catalog refresh (upstream leaves it unbounded; the
	// Go refresh is synchronous, so it needs a ceiling).
	modelRefreshTimeoutMS := int64(15000)

	// One owner for the off-loop queues: session writes, settings persists and
	// the app's theme and pre-render queues. Teardown drains them all with a
	// single call, so a queue cannot be forgotten.
	offloopGroup := offloop.NewGroup()
	// A panic on a worker goroutine would otherwise kill the process with
	// nothing in the crash log. Record it (with its stack) before the re-raised
	// panic ends the process.
	offloopGroup.SetPanicReporter(func(err error) {
		coding.RecordCrash(coding.CrashInput{Kind: coding.CrashKindUncaughtException, Error: err, Cwd: cwdForCrash()},
			coding.GetCrashLogPath(coding.GetAgentDir()))
	})

	cwd, err := os.Getwd()
	if err != nil {
		return describeGetwdError(err)
	}
	// main.ts uses Node's physical process.cwd(); os.Getwd can preserve a
	// symlink in PWD, which would select a different per-project session directory.
	cwd = coding.CanonicalizePath(cwd)
	agentDir := coding.GetAgentDir()

	// Startup settings: the theme, the session directory and the -r picker run
	// off this manager until the trust decision builds the runtime one.
	settings := newStartupSettingsManager(cwd, agentDir)
	// The global settings' proxy seeds the HTTP environment before anything
	// makes a request (upstream applyHttpProxySettings on the bootstrap manager).
	if global := settings.GetGlobalSettings(); global != nil && global.HTTPProxy != nil {
		coding.ApplyHTTPProxySettings(*global.HTTPProxy)
	}

	// Theme: --use-theme overrides the configured theme for this run only, and
	// has to be applied before any TUI because the -r picker runs before the app.
	if args.UseTheme != nil {
		settings.ApplyOverrides(&coding.Settings{Theme: args.UseTheme})
	}
	// The built-in dark/light themes use pier's palette everywhere (D154):
	// terminal-default decorative fills, distinct signal panels and an amber
	// accent. Library callers and parity fixtures use the same embedded JSON.
	theme := interactive.NewThemeBoot()
	// terminal.trueColor from the settings forces the capability before the
	// palette bakes its escapes (upstream setCapabilityOverrides).
	terminalOverrides := settings.GetTerminalCapabilityOverrides()
	theme.SetTrueColorOverride(terminalOverrides.TrueColor)
	theme.EnableCapabilities()
	// The source stage runs twice: project-local themes need the trust decision,
	// which the pre-boot install cannot read (ThemeBoot explains the sequence).
	applyThemeSources(theme, args, settings, agentDir, cwd, false)
	coding.Time("initTheme", coding.TimingMain)

	// Session manager: resume the newest session or start a fresh one. A metadata
	// command (--list-models) resolves no session and writes nothing, which is
	// also why it never resumes (upstream createSessionManager returns an
	// in-memory manager for it).
	listingModels := args.ListModels != nil || args.ListModelsAll
	var sessions *coding.SessionManager
	if !listingModels && (args.Resume || args.Continue || args.Fork != nil || args.Session != nil || args.SessionID != nil) {
		sessions, err = resumeSession(args, cwd, settings)
		if err != nil {
			if errors.Is(err, errNoSessionSelected) {
				fmt.Println(coding.FormatCLIDiagnostic(coding.CLIDiagnostic{Type: "status", Message: "No session selected"}))
				return nil
			}
			if errors.Is(err, errSessionAborted) {
				fmt.Println(coding.FormatCLIDiagnostic(coding.CLIDiagnostic{Type: "status", Message: "Aborted."}))
				return nil
			}
			return err
		}
	}
	if sessions == nil {
		options := &coding.SessionManagerOptions{SessionDir: resolveSessionDirectory(args, settings)}
		if args.NoSession || listingModels {
			persist := false
			options.Persist = &persist
		}
		sessions = coding.NewSessionManager(cwd, options)
	}
	// Session writes run off the UI loop. A resumed, continued or forked session
	// is created without a queue, so wire it here rather than only on the fresh
	// path — otherwise those sessions wrote synchronously on the loop. One-shot
	// consumers (--no-session, --list-models) keep synchronous writes.
	if sessions != nil && !args.NoSession && !listingModels && sessions.GetWriteQueue() == nil {
		sessions.SetWriteQueue(offloopGroup.Queue())
	}
	coding.Time("createSessionManager", coding.TimingMain)

	// --name labels the session, recorded as a session_info entry — the same
	// entry the /name command writes.
	name, err := sessionNameFor(args)
	if err != nil {
		return err
	}
	if name != nil {
		sessions.AppendSessionInfo(*name)
	}

	// Model runtime backed by auth.json. Upstream refreshes the catalogs at
	// create (refreshOnCreate defaults to true), which is what populates the
	// availability snapshot and the configured-provider set used to resolve the
	// default model; skipping it left every provider unconfigured. The
	// interactive mode keeps the store-load half but defers the network half to
	// its background refresh (D220).
	runtime, err := coding.CreateModelRuntime(coding.CreateModelRuntimeOptions{
		AuthPath:              agentDir + "/auth.json",
		AllowModelNetwork:     catalogRefreshAllowedAtCreate(args.Offline, headlessMode, listingModels),
		ModelRefreshTimeoutMS: &modelRefreshTimeoutMS,
		Signal:                ctx,
	})
	if err != nil {
		return err
	}
	coding.Time("createRuntime", coding.TimingMain)

	// --list-models is a metadata command: it prints the catalog and exits
	// without starting the TUI or creating a session (upstream lists once the
	// runtime exists, before the interactive mode).
	if listingModels {
		return listModels(ctx, runtime, settings, args)
	}

	// Project trust, now that the picker and the metadata commands are done and
	// before any project resource is read: the override, the store's decision,
	// the defaultProjectTrust setting, then the startup prompt. The answer builds
	// the runtime settings manager, so an untrusted project's .pi settings,
	// skills, prompts, themes and prompt files stay unread.
	// The runtime is cwd-bound to the session, not to the process: a resumed
	// session can belong to another directory, and upstream resolves project
	// trust and builds the runtime settings manager for `sessionManager.getCwd()`
	// (main.ts's createRuntime factory takes the session's cwd). The CLI path
	// flags stay process-relative, as upstream's resolveCliPaths does.
	runtimeCwd := cmp.Or(sessions.GetCwd(), cwd)
	trusted, trustErr := resolveStartupProjectTrust(startupTrustOptions{
		cwd:       runtimeCwd,
		agentDir:  agentDir,
		override:  args.ProjectTrustOverride,
		bootstrap: settings,
		hasUI:     trustPromptAvailable(headlessMode, *args),
		prompt:    startupTrustPrompt(settings),
	})
	if trustErr != nil {
		return trustErr
	}
	coding.Time("resolveProjectTrust", coding.TimingMain)
	// Settings parse errors from the startup pass (global and project) would
	// otherwise be lost when the runtime manager replaces it.
	bootstrapSettingsDiagnostics := coding.CollectSettingsDiagnostics(settings)
	// The interactive UI's event loop must never block, so the runtime manager
	// persists settings through the off-loop queue (the bootstrap manager above
	// has no writers). FlushPersists runs at teardown via App.StopMode.
	settings = coding.NewSettingsManagerFromFiles(runtimeCwd, agentDir, coding.SettingsManagerCreateOptions{
		ProjectTrusted: &trusted,
		PersistQueue:   offloopGroup.Queue(),
	})
	if args.UseTheme != nil {
		settings.ApplyOverrides(&coding.Settings{Theme: args.UseTheme})
	}
	settingsDiagnostics := coding.DeduplicateDiagnostics(append(
		bootstrapSettingsDiagnostics, coding.CollectSettingsDiagnostics(settings)...))
	// Now that the project's trust is known, its themes and its theme setting are
	// readable (the pre-boot install could read neither).
	applyThemeSources(theme, args, settings, agentDir, runtimeCwd, trusted)

	if headlessMode {
		// An invalid models.json is a warning, like invalid settings: the runtime
		// keeps working without the file's models, so a typo no longer shows up
		// only as `Model "..." not found` (agent-session-services.ts, pi v1.7.0).
		if modelsJSONError := runtime.GetError(); modelsJSONError != "" {
			fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{
				Type: "warning", Message: "models.json error: " + modelsJSONError,
			}))
		}
	}
	// Resolve the CLI model/thinking overrides.
	model, thinking, err := resolveCliModelFlags(args, runtime)
	if err != nil {
		return err
	}
	if args.Thinking != nil {
		thinking = *args.Thinking
	}

	// --models sets the model cycle scope, overriding the settings' enabled
	// models (upstream `parsed.models ?? settingsManager.getEnabledModels()`).
	// A pattern that matches nothing is reported rather than silently ignored.
	scopedModels, scopeDiagnostics, err := scopedModelsFor(ctx, args, settings, runtime)
	if err != nil {
		return err
	}
	coding.Time("resolveModelScope", coding.TimingMain)
	startupDiagnostics := make([]interactive.StartupDiagnostic, 0, len(settingsDiagnostics)+len(scopeDiagnostics))
	for _, diagnostic := range settingsDiagnostics {
		startupDiagnostics = append(startupDiagnostics, interactive.StartupDiagnostic{
			Type:    diagnostic.Type,
			Message: diagnostic.Message,
		})
	}
	if headlessMode {
		// Upstream reports startup diagnostics to stderr outside interactive mode
		// (pi v1.5.0 main.ts reportDiagnostics).
		for _, diagnostic := range settingsDiagnostics {
			fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic(diagnostic)))
		}
	}
	for _, diagnostic := range scopeDiagnostics {
		startupDiagnostics = append(startupDiagnostics, interactive.StartupDiagnostic{
			Type:    diagnostic.Type,
			Message: diagnostic.Message,
		})
	}

	// Piped stdin becomes part of the first prompt, ahead of @file text and
	// the first positional message (upstream readPipedStdin).
	stdinContent := ""
	if printMode {
		content, _, err := readPipedStdin()
		if err != nil {
			return err
		}
		stdinContent = content
	}

	// @file arguments are read into the session's first message, so a file and
	// the question about it arrive as one prompt.
	initialPrompt, err := initialPromptFor(args, cwd, stdinContent)
	if err != nil {
		return err
	}
	coding.Time("prepareInitialMessage", coding.TimingMain)

	// MCP servers: the agent directory's mcp.json plus, for a trusted project,
	// its .pi/mcp.json (upstream loads them during extension setup). The
	// connections start here and run in the background: the boot does not wait
	// for them (upstream's extension connects asynchronously), so the TUI comes
	// up immediately. The first turn waits for the direct-tool servers instead
	// (bounded, McpStartupWaitMs), and late tools attach to the live session.
	mcpManager, mcpErrors := startMCPServers(ctx, runtime, agentDir, runtimeCwd, trusted, args.NoMCP)
	if mcpManager != nil {
		defer func() { _ = mcpManager.Close(context.Background()) }()
	}
	for _, message := range mcpErrors {
		fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{Type: "warning", Message: message}))
	}

	// Tool flags reach the session through the same projection the tests
	// exercise: --tools/--exclude-tools pass through and --no-tools /
	// --no-builtin-tools map onto the noTools option.
	tools := args.ToolSelection()

	// Print mode waits for the direct-tool servers at the first turn (upstream
	// waits inside before_agent_start, print mode included), attaches whatever
	// connected, and reports the connection failures; the interactive mode
	// wires the same wait with UI notification (AppOptions.MCP). The holder is
	// mutex-guarded because an RPC session replacement installs a new session
	// while this hook may run on another goroutine.
	var mcpSessionMu sync.Mutex
	var mcpSession *coding.AgentSession
	setMCPSession := func(session *coding.AgentSession) {
		mcpSessionMu.Lock()
		mcpSession = session
		mcpSessionMu.Unlock()
	}
	var beforeFirstTurn func(ctx context.Context)
	if mcpManager != nil && headlessMode {
		beforeFirstTurn = func(mcpCtx context.Context) {
			if !mcpManager.WaitForDirectTools(mcpCtx, time.Duration(coding.McpStartupWaitMs)*time.Millisecond) {
				fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{
					Type:    "status",
					Message: "MCP servers are still connecting; their tools become available once connected.",
				}))
			}
			mcpSessionMu.Lock()
			session := mcpSession
			mcpSessionMu.Unlock()
			if session != nil {
				mcpManager.AttachTo(session)
			}
			for _, message := range mcpManager.ConnectionErrors() {
				fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{Type: "warning", Message: message}))
			}
		}
	}
	// sessionOptions is kept so an RPC session-replacement command can rebuild
	// the session against the target manager (upstream createRuntime).
	sessionOptions := &coding.CreateAgentSessionOptions{
		Cwd:             runtimeCwd,
		AgentDir:        agentDir,
		Model:           model,
		ThinkingLevel:   thinking,
		SessionManager:  sessions,
		ModelRuntime:    runtime,
		SettingsManager: settings,
		// Prompt sources: text, or a path to read (the files are discovered
		// when the flags are absent).
		SystemPrompt:       args.SystemPrompt,
		AppendSystemPrompt: args.AppendSystemPrompt,
		// Tool selection (allowlist, denylist, and the disable flags).
		Tools:        tools.Tools,
		ExcludeTools: tools.ExcludeTools,
		NoTools:      tools.NoTools,
		// The print mode's MCP first-turn wait (the interactive mode wires its
		// own through the app).
		BeforeFirstTurn: beforeFirstTurn,
		// Model cycle scope (--models, or the settings' enabled models).
		ScopedModels: scopedModels,
		// Resource flags: explicit skill directories (resolved against cwd, as
		// upstream resolveCliPaths does) and the discovery switches.
		SkillPaths:     coding.ResolveCLIPaths(cwd, args.Skills),
		NoSkills:       args.NoSkills,
		NoContextFiles: args.NoContextFiles,
		// Prompt templates: explicit paths load even when discovery is off.
		PromptTemplatePaths: coding.ResolveCLIPaths(cwd, args.PromptTemplates),
		NoPromptTemplates:   args.NoPromptTemplates,
		// Automatic backgrounding of long tool calls (D538). The RPC session
		// replacement copies these options, so it keeps the threshold too.
		BackgroundToolCalls: backgroundToolCallsFor(printMode, settings),
	}
	created, err := coding.CreateAgentSession(ctx, sessionOptions)
	if err != nil {
		return err
	}
	setMCPSession(created.Session)
	coding.Time("createAgentSession", coding.TimingMain)

	// --api-key pins the credential for this run. It needs a model to attach to,
	// and upstream reports that requirement rather than ignoring the key (the
	// model may come from the cycle scope, so it is read back rather than
	// guessed at).
	if args.APIKey != nil {
		provider := ""
		if sessionModel := created.Session.Model(); sessionModel != nil {
			provider = sessionModel.Provider
		}
		if provider == "" {
			fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{
				Type:    "error",
				Message: "--api-key requires a model to be specified via --model, --provider/--model, or --models",
			}))
			return errAlreadyReported
		}
		if err := runtime.SetRuntimeAPIKey(ctx, provider, *args.APIKey); err != nil {
			return err
		}
	}

	if rpcMode {
		// A settings-derived scope is resolved again for every replacement, after
		// the project rebind, so /resume or /fork into another project takes that
		// project's enabledModels (v1.6.0, model-scope-session-replacement).
		var recomputeScope func(context.Context) ([]coding.ScopedModel, []coding.ModelScopeDiagnostic, error)
		if len(args.Models) == 0 {
			recomputeScope = func(ctx context.Context) ([]coding.ScopedModel, []coding.ModelScopeDiagnostic, error) {
				return scopedModelsFor(ctx, args, settings, runtime)
			}
		}
		replacer := rpcSessionReplacer(sessionOptions, settings, agentDir, args.ProjectTrustOverride, setMCPSession,
			recomputeScope, map[string]bool{}, os.Stderr)
		themeName := ""
		if theme := settings.GetThemeSetting(); theme != nil {
			themeName = *theme
		}
		err := runRPCSession(ctx, created.Session, replacer, themeName)
		offloopGroup.FlushAll()
		return err
	}

	if printMode {
		mode := coding.CLIModeText
		if args.Mode == coding.CLIModeJSON {
			mode = coding.CLIModeJSON
		}
		exitCode := coding.RunPrintMode(created.Session, sessions, coding.PrintModeOptions{
			Mode:           mode,
			InitialMessage: initialPrompt.Message,
			InitialImages:  initialPrompt.Images,
			Messages:       initialPrompt.Rest,
		})
		// Session writes and settings persists run on the off-loop queues; drain
		// the shared group before exit so the transcript survives (upstream
		// disposes the runtime the same way).
		offloopGroup.FlushAll()
		coding.PrintTimings()
		if exitCode != 0 {
			return reportedExitCode(exitCode)
		}
		return nil
	}

	tuiMode := settings.GetTuiMode()
	if args.TuiMode != nil {
		tuiMode = *args.TuiMode
	}

	installBrowserOpener()
	// The explicit setting wins; otherwise the terminal is asked through the environment
	// detection upstream uses. The port injects capabilities instead of detecting them
	// inside the tui package, so this is where they are installed.
	capabilities := coding.DetectTerminalCapabilities(os.Getenv, goruntime.GOOS, coding.TmuxForwardsHyperlinks)
	if terminalOverrides.Hyperlinks != nil {
		capabilities.Hyperlinks = *terminalOverrides.Hyperlinks
	}
	if terminalOverrides.HasImages {
		capabilities.Images = ""
		if override, ok := terminalOverrides.Images.(string); ok {
			capabilities.Images = override
		}
	}
	tui.SetTerminalCapabilities(capabilities)
	// The kitty protocol only accepts PNG, so non-PNG images need the port's
	// stdlib transcoder (upstream setImageTranscoder).
	tui.SetImageTranscoder(coding.EncodeImageAsPNG)

	app := interactive.NewApp(interactive.AppOptions{
		Cwd:          runtimeCwd,
		Hyperlinks:   capabilities.Hyperlinks,
		AgentDir:     agentDir,
		TuiMode:      tuiMode,
		Version:      coding.Version,
		AppName:      appName,
		QuietStartup: settings.GetQuietStartup(),
		Verbose:      args.Verbose,
		Settings:     settings,
		Session:      created.Session,
		Runtime:      runtime,
		SessionMgr:   sessions,
		Offloop:      offloopGroup,
		Offline:      args.Offline,
		MCP:          mcpManager,
		// The first message carries any @file text ahead of the first positional
		// message; the rest stay queued behind it.
		InitialMessage:       initialPrompt.Message,
		InitialMessages:      initialPrompt.Rest,
		InitialImages:        initialPrompt.Images,
		InitialThemeSetting:  args.UseTheme,
		ProjectTrustOverride: args.ProjectTrustOverride,
		InitialProjectTrust:  &trusted,
		// A model restore or resolution fallback is surfaced at startup.
		ModelFallbackMessage: created.ModelFallbackMessage,
		// Model-scope warnings ("No models match pattern ...") are shown at
		// startup, the way upstream passes its startup diagnostics in.
		StartupDiagnostics: startupDiagnostics,
		// OSC 7577: the token the terminal supplied, and the restriction
		// flags as typed (upstream main.ts:1059-1060).
		ProgramResumeToken: programResumeToken,
		ProgramResumeFlags: args.ResumeFlags,
		Exit:               os.Exit,
	})
	coding.Time("newApp", coding.TimingMain)
	coding.PrintTimings()
	app.Run(ctx)
	// Upstream prints again as it stops, so the exit path's timings are visible
	// too.
	coding.PrintTimings()
	return nil
}

// readPipedStdin reads all of stdin when it is piped (not a character
// device), the port of upstream readPipedStdin.
func readPipedStdin() (string, bool, error) {
	info, err := os.Stdin.Stat()
	if err != nil {
		return "", false, err
	}
	if info.Mode()&os.ModeCharDevice != 0 {
		return "", false, nil
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", false, err
	}
	// Upstream trims the piped content and treats whitespace-only input as
	// absent (readPipedStdin: `data.trim() || undefined`), so a prompt from
	// `echo ... | pier -p` carries no trailing newline. String.prototype.trim is
	// the ECMAScript whitespace class (it removes U+FEFF and keeps U+0085), not
	// Go's unicode.IsSpace.
	return ai.JSTrim(string(data)), true, nil
}

// applyThemeSources performs the theme boot's source stage (ThemeBoot owns the
// sequence itself). The theme setting is only readable once the project is
// trusted, so cmd calls this once before the trust decision for the -r picker
// and again after it.
func applyThemeSources(boot *interactive.ThemeBoot, args *coding.Args, settings *coding.SettingsManager, agentDir, cwd string, trusted bool) {
	boot.ApplySources(interactive.ThemeSources{
		AgentDir:   agentDir,
		Cwd:        cwd,
		ThemeName:  themeNameFor(settings),
		ThemePaths: themePathsFor(args, settings, cwd, trusted),
		Trusted:    trusted,
		NoThemes:   args.NoThemes,
	})
}

// themeNameFor resolves the configured theme, falling back to the port's default
// (D154: the port's palette is what the upstream theme names resolve to).
func themeNameFor(settings *coding.SettingsManager) string {
	if setting := settings.GetTheme(); setting != nil && *setting != "" {
		return *setting
	}
	return "dark"
}

// themePathsFor resolves the theme files and directories named by the settings
// and by --theme against the working directory. Pre-trust the paths are the
// global scope's values only: upstream's loadStartupThemes resolves them
// through an in-memory global-only settings manager (cli/startup-ui.ts), and
// neither side names a project file there. Once the project's trust is known,
// the project scope, the agent scope and the --theme values all join.
func themePathsFor(args *coding.Args, settings *coding.SettingsManager, cwd string, trusted bool) []string {
	var paths []string
	if trusted {
		// Project then agent scope, not the merged view: deep-merge replaces
		// arrays, so a project `themes` would hide the agent list, while
		// upstream core/package-manager.ts resolve() adds both into one path
		// map (project entries only when trusted).
		if project := settings.GetProjectSettings(); project != nil {
			paths = append(paths, project.Themes...)
		}
		if global := settings.GetGlobalSettings(); global != nil {
			paths = append(paths, global.Themes...)
		}
		paths = append(paths, args.Themes...)
	} else if global := settings.GetGlobalSettings(); global != nil {
		paths = append(paths, global.Themes...)
	}
	return coding.MergeResourcePaths(cwd, paths)
}

// resolveCliModelFlags resolves the CLI --provider/--model overrides
// (upstream buildSessionOptions' "Model from CLI" block). --provider without
// --model was ignored and another provider's default ran instead; it now fails
// with an error (0c453048b).
func resolveCliModelFlags(args *coding.Args, runtime coding.ModelRuntimeSource) (*ai.Model, ai.ThinkingLevel, error) {
	if args.Provider != nil && args.Model == nil {
		return nil, "", fmt.Errorf("--provider requires --model (for example: --provider %s --model <pattern>)", *args.Provider)
	}
	if args.Model == nil && args.Provider == nil {
		return nil, "", nil
	}
	provider := ""
	if args.Provider != nil {
		provider = *args.Provider
	}
	modelID := ""
	if args.Model != nil {
		modelID = *args.Model
	}
	resolved := coding.ResolveCliModel(coding.ResolveCliModelOptions{
		CLIProvider: provider, CLIModel: modelID, InlineAPIKey: args.APIKey != nil, ModelRuntime: runtime,
	})
	if resolved.Error != "" {
		return nil, "", errors.New(resolved.Error)
	}
	var thinking ai.ThinkingLevel
	if resolved.HasThinking {
		thinking = resolved.ThinkingLevel
	}
	return resolved.Model, thinking, nil
}

// listModels prints the available-model table (upstream main.ts's --list-models
// block): the settings diagnostics and the models.json load error go to stderr
// first, then the table to stdout. An empty pattern lists everything.
func listModels(ctx context.Context, runtime *coding.ModelRuntime, settings *coding.SettingsManager, args *coding.Args) error {
	for _, diagnostic := range coding.CollectSettingsDiagnostics(settings) {
		fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic(diagnostic)))
	}
	if loadError := runtime.GetError(); loadError != "" {
		fmt.Fprintln(os.Stderr, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{
			Type: "warning", Message: "errors loading models.json:\n" + loadError,
		}))
	}
	models, err := runtime.GetAvailable(ctx, "")
	if err != nil {
		return err
	}
	pattern := ""
	if args.ListModels != nil {
		pattern = *args.ListModels
	}
	fmt.Print(coding.ListModelsText(models, pattern))
	return nil
}

// sessionNameFor normalizes a --name value: blank input is an error, not a
// silently unnamed session (upstream normalizeSessionName plus its
// "--name requires a non-empty value" check).
func sessionNameFor(args *coding.Args) (*string, error) {
	if args.Name == nil {
		return nil, nil
	}
	name := coding.NormalizeSessionName(*args.Name)
	if name == nil {
		return nil, errors.New("--name requires a non-empty value")
	}
	return name, nil
}

// scopedModelsFor resolves the models that --models puts in the cycle scope,
// falling back to the settings' enabled models when the flag is absent. Its
// diagnostics report patterns that matched nothing (or carried an unusable
// thinking level) without failing the run.
func scopedModelsFor(ctx context.Context, args *coding.Args, settings *coding.SettingsManager, runtime coding.ModelRuntimeSource) ([]coding.ScopedModel, []coding.ModelScopeDiagnostic, error) {
	patterns := args.Models
	if len(patterns) == 0 {
		patterns = settings.GetEnabledModels()
	}
	if len(patterns) == 0 {
		return nil, nil, nil
	}
	result, err := coding.ResolveModelScopeWithDiagnostics(ctx, patterns, runtime)
	if err != nil {
		return nil, nil, err
	}
	return result.ScopedModels, result.Diagnostics, nil
}

// initialPromptFor reads any @file arguments and composes the session's first
// message from them and the first positional message.
func initialPromptFor(args *coding.Args, cwd string, stdinContent string) (coding.InitialPrompt, error) {
	var fileText string
	var fileImages []ai.ImageContent
	if len(args.FileArgs) > 0 {
		// Upstream leaves resizing to the session, which resizes the images
		// once the request model is known.
		autoResize := false
		processed, err := coding.ProcessFileArguments(args.FileArgs, &coding.ProcessFileOptions{
			AutoResizeImages: &autoResize,
			Cwd:              cwd,
		})
		if err != nil {
			return coding.InitialPrompt{}, err
		}
		fileText, fileImages = processed.Text, processed.Images
	}
	return coding.BuildInitialPrompt(args.Messages, fileText, fileImages, stdinContent), nil
}

// resolvedSession is upstream main.ts's ResolvedSession (kind + payload).
type resolvedSession struct {
	kind string // "path" | "local" | "global" | "not_found"
	path string
	arg  string
	cwd  string
}

// resolveSessionPath resolves a --session/--fork argument (upstream
// main.ts resolveSessionPath): path-looking arguments open directly,
// otherwise the argument matches session IDs — exact first, then prefix —
// against the local project and then globally across all projects.
func resolveSessionPath(sessionArg, cwd, sessionDir string) resolvedSession {
	if strings.Contains(sessionArg, "/") || strings.Contains(sessionArg, "\\") || strings.HasSuffix(sessionArg, ".jsonl") {
		return resolvedSession{kind: "path", path: coding.ResolvePath(sessionArg, cwd, coding.PathInputOptions{})}
	}

	local := coding.ListSessions(cwd, sessionDir)
	for _, info := range local {
		if info.ID == sessionArg {
			return resolvedSession{kind: "local", path: info.Path}
		}
	}
	for _, info := range local {
		if strings.HasPrefix(info.ID, sessionArg) {
			return resolvedSession{kind: "local", path: info.Path}
		}
	}

	all := coding.ListAllSessions(sessionDir)
	for _, info := range all {
		if info.ID == sessionArg {
			return resolvedSession{kind: "global", path: info.Path, cwd: info.Cwd}
		}
	}
	for _, info := range all {
		if strings.HasPrefix(info.ID, sessionArg) {
			return resolvedSession{kind: "global", path: info.Path, cwd: info.Cwd}
		}
	}

	return resolvedSession{kind: "not_found", arg: sessionArg}
}

// errNoSessionSelected is returned when the -r picker is dismissed.
var errNoSessionSelected = errors.New("no session selected")

// errSessionAborted is returned when a prompt is declined (upstream prints
// dim "Aborted." and exits 0).
var errSessionAborted = errors.New("session aborted")

// promptConfirm reads a yes/no answer (upstream promptConfirm's
// `${message} [y/N] ` readline question). A var so tests can stub it.
var promptConfirm = func(message string) bool {
	fmt.Printf("%s [y/N] ", message)
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	answer := strings.ToLower(line)
	return answer == "y" || answer == "yes"
}

// sessionPickerOutput keeps stdout clean in headless modes: a JSONL consumer
// parses every stdout line, and upstream's takeOverStdout redirects stray writes
// to stderr (the port has no takeover, D241), so the picker draws on stderr
// there and on stdout in interactive mode.
var sessionPickerIsTerminal = term.IsTerminal

func sessionPickerOutput(headless bool) *os.File {
	if headless {
		return os.Stderr
	}
	return os.Stdout
}

// selectResumeSession shows the interactive session picker (upstream
// cli/session-picker.ts selectSession). A var so tests can stub it.
var selectResumeSession = func(cwd string, sessionDir string, settings *coding.SettingsManager, headless bool) (string, bool) {
	current := func(ctx context.Context, onProgress interactive.SessionListProgress) ([]coding.SessionInfo, error) {
		return coding.ListSessionsWithProgress(ctx, cwd, sessionDir, coding.SessionListProgress(onProgress))
	}
	all := func(ctx context.Context, onProgress interactive.SessionListProgress) ([]coding.SessionInfo, error) {
		if sessionDir != "" {
			return coding.ListAllSessionsWithProgress(ctx, sessionDir, coding.SessionListProgress(onProgress))
		}
		return coding.ListAllSessionsWithProgress(ctx, "", coding.SessionListProgress(onProgress))
	}
	selected := interactive.SelectSession(interactive.SelectSessionOptions{
		Settings:      settings,
		CurrentLoader: current,
		AllLoader:     all,
		Terminal:      tui.NewProcessTerminal(os.Stdin, sessionPickerOutput(headless)),
	})
	return selected, selected != ""
}

// newStartupSettingsManager builds the settings manager that runs before the
// project trust decision.
//
// Reference: pi v1.5.0 main.ts builds `startupSettingsManager` with
// `SettingsManager.create(cwd, agentDir)` and no projectTrusted option, which
// defaults the project scope to trusted. A project `.pi/settings.json` therefore
// sets the startup sessionDir, theme setting and terminal overrides, and its
// parse errors join the startup diagnostics. Project themes, skills and other
// resources still wait for the trust decision, and defaultProjectTrust reads
// only the global settings, so a project cannot trust itself.
func newStartupSettingsManager(cwd, agentDir string) *coding.SettingsManager {
	return coding.NewSettingsManagerFromFiles(cwd, agentDir, coding.SettingsManagerCreateOptions{})
}

// resolveSessionDirectory is where sessions are stored and looked up
// (upstream main.ts): --session-dir, then $PI_CODING_AGENT_SESSION_DIR
// (tilde-expanded), then the settings' sessionDir. Empty keeps the per-cwd
// default under the agent directory.
func resolveSessionDirectory(args *coding.Args, settings *coding.SettingsManager) string {
	if args != nil && args.SessionDir != nil {
		return coding.NormalizePath(*args.SessionDir, coding.PathInputOptions{})
	}
	if envDir := os.Getenv("PI_CODING_AGENT_SESSION_DIR"); envDir != "" {
		return coding.NormalizePath(envDir, coding.PathInputOptions{})
	}
	if settings != nil {
		if configured := settings.GetSessionDir(); configured != nil {
			return *configured
		}
	}
	return ""
}

// resumeSession opens the session requested by the CLI flags (upstream
// createSessionManager's session selection).
func resumeSession(args *coding.Args, cwd string, settings *coding.SettingsManager) (*coding.SessionManager, error) {
	sessionDir := resolveSessionDirectory(args, settings)
	// Upstream validateSessionIdFlags: --session-id rejects conflicting flags
	// and invalid id formats before any session is opened.
	if args.SessionID != nil {
		var conflicts []string
		if args.Session != nil {
			conflicts = append(conflicts, "--session")
		}
		if args.Continue {
			conflicts = append(conflicts, "--continue")
		}
		if args.Resume {
			conflicts = append(conflicts, "--resume")
		}
		if len(conflicts) > 0 {
			return nil, fmt.Errorf("--session-id cannot be combined with %s", strings.Join(conflicts, ", "))
		}
		if err := coding.AssertValidSessionID(*args.SessionID); err != nil {
			return nil, err
		}
	}
	// Upstream validateForkFlags runs before any session is opened.
	if args.Fork != nil {
		var conflicts []string
		if args.Session != nil {
			conflicts = append(conflicts, "--session")
		}
		if args.Continue {
			conflicts = append(conflicts, "--continue")
		}
		if args.Resume {
			conflicts = append(conflicts, "--resume")
		}
		if args.NoSession {
			conflicts = append(conflicts, "--no-session")
		}
		if len(conflicts) > 0 {
			return nil, fmt.Errorf("--fork cannot be combined with %s", strings.Join(conflicts, ", "))
		}
	}
	// Upstream createSessionManager returns an in-memory manager for
	// --no-session (and --help/--list-models) before resolving any session flag,
	// so an ephemeral run neither opens nor appends to a stored session.
	if args.NoSession {
		if args.SessionID != nil {
			return coding.InMemorySession(cwd, &coding.NewSessionOptions{ID: *args.SessionID}, nil), nil
		}
		return coding.NewSessionManager(cwd, &coding.SessionManagerOptions{Persist: new(bool)}), nil
	}
	if args.Fork != nil {
		// Upstream createSessionManager's fork branch.
		forkID := ""
		if args.SessionID != nil {
			for _, info := range coding.ListSessions(cwd, sessionDir) {
				if info.ID == *args.SessionID {
					// main.ts prints this one red without the "Error: " prefix.
					return nil, bareErrorLine{text: fmt.Sprintf("Session already exists with id '%s'", *args.SessionID)}
				}
			}
			forkID = *args.SessionID
		}
		resolved := resolveSessionPath(*args.Fork, cwd, sessionDir)
		switch resolved.kind {
		case "path", "local", "global":
			return coding.ForkSession(resolved.path, cwd, sessionDir, &coding.NewSessionOptions{ID: forkID})
		default:
			return nil, bareErrorLine{text: fmt.Sprintf("No session found matching '%s'", resolved.arg)}
		}
	}
	if args.Session != nil {
		resolved := resolveSessionPath(*args.Session, cwd, sessionDir)
		switch resolved.kind {
		case "path", "local":
			return coding.OpenSession(resolved.path, sessionDir, "")
		case "global":
			if args.Mode == coding.CLIModeRPC {
				return nil, errors.New("RPC mode cannot prompt to fork a session from another project; use --fork or a session file path")
			}
			// Upstream prompts to fork the session into the current directory
			// (promptConfirm + forkSessionOrExit); declining aborts. Its
			// console.log lands on stderr because takeOverStdout already ran
			// (main.ts:712 precedes createSessionManager), and a JSONL consumer
			// parses every stdout line (D241, D807).
			fmt.Fprintln(os.Stderr, coding.FormatCLIWarning("Session found in different project: "+resolved.cwd))
			if !promptConfirm("Fork this session into current directory?") {
				return nil, errSessionAborted
			}
			return coding.ForkSession(resolved.path, cwd, sessionDir, nil)
		default:
			return nil, bareErrorLine{text: fmt.Sprintf("No session found matching '%s'", resolved.arg)}
		}
	}
	if args.Resume {
		// Upstream parsed.resume opens the interactive session picker. A headless
		// mode keeps stdout for the protocol stream or the final text and draws the
		// picker on stderr.
		headless := args.Mode == coding.CLIModeRPC || resolvePrintMode(
			args,
			sessionPickerIsTerminal(int(os.Stdin.Fd())),
			sessionPickerIsTerminal(int(os.Stdout.Fd())),
		)
		selected, ok := selectResumeSession(cwd, sessionDir, settings, headless)
		if !ok {
			return nil, errNoSessionSelected
		}
		return coding.OpenSession(selected, sessionDir, "")
	}
	if args.Continue {
		// Upstream -c uses SessionManager.continueRecent(cwd, sessionDir), which
		// keeps sessionDir = default(cwd) so the resume hint stays `pi --session …`.
		// A session that cannot be opened is an error, not a silent new session.
		recent, err := coding.ContinueRecentSession(cwd, sessionDir)
		if err != nil {
			return nil, err
		}
		return recent, nil
	}
	if args.SessionID != nil {
		for _, info := range coding.ListSessions(cwd, sessionDir) {
			if info.ID == *args.SessionID {
				return coding.OpenSession(info.Path, sessionDir, "")
			}
		}
		// Upstream (createSessionManager): warn, then create a new session
		// carrying the requested id.
		// Upstream writes this warning with console.error, and its stdout
		// takeover is active in every non-interactive mode, so the warning must
		// go to stderr for text and JSON print mode as well as RPC: a JSONL
		// consumer parses every stdout line.
		fmt.Fprintln(os.Stderr, coding.FormatCLIWarning(fmt.Sprintf("Warning: No project session found with id '%s'; creating a new session with that id.", *args.SessionID)))
		sm := coding.NewSessionManager(cwd, &coding.SessionManagerOptions{SessionDir: sessionDir})
		sm.NewSession(&coding.NewSessionOptions{ID: *args.SessionID})
		return sm, nil
	}
	return nil, errors.New("no sessions to resume")
}

// installBrowserOpener wires the platform browser opener, so the OAuth login
// flow can open the authorization URL (upstream utils/open-browser.ts).
func installBrowserOpener() {
	interactive.SetBrowserOpener(coding.OpenBrowser)
}

// providerTokenForMCP resolves the token of a `/login` provider for an MCP
// server with `auth: { provider }` (upstream's providerToken callback,
// model-registry.ts:198 getApiKeyForProvider). It reports the provider's API key
// and nothing else: upstream reads `?.auth.apiKey`, so an OAuth provider, whose
// auth resolves to headers, yields no token here. A credential that cannot be
// read or refreshed is an error rather than a silent empty token, which is the
// deliberate difference D384 records (upstream swallows it and lets the server
// answer 401).
func providerTokenForMCP(runtime *coding.ModelRuntime, provider string) (string, error) {
	if runtime == nil {
		return "", nil
	}
	resolution, err := runtime.GetAuth(provider, nil)
	if err != nil || resolution == nil {
		return "", err
	}
	if resolution.Auth.APIKey != "" {
		return resolution.Auth.APIKey, nil
	}
	return "", nil
}

// mcpStatusWriter is the stderr seam the connecting status prints to (tests
// capture it instead of writing the real terminal).
var mcpStatusWriter io.Writer = os.Stderr

// printMCPConnectingStatus names the servers the boot is about to connect to,
// singular quoted name for one and a counted list for several (matching the
// "MCP server \"name\" failed to connect" phrasing of the error reports).
func printMCPConnectingStatus(w io.Writer, names []string) {
	if len(names) == 0 {
		return
	}
	var message string
	if len(names) == 1 {
		message = "Connecting to MCP server \"" + names[0] + "\"..."
	} else {
		message = fmt.Sprintf("Connecting to %d MCP servers: %s...", len(names), strings.Join(names, ", "))
	}
	// An untyped diagnostic renders dim with no prefix: status, not a problem.
	_, _ = fmt.Fprintln(w, coding.FormatCLIDiagnostic(coding.CLIDiagnostic{Type: "status", Message: message}))
}

// startMCPServers loads mcp.json, names the servers it is about to connect to,
// and starts the enabled connections in the background (upstream's extension
// connects asynchronously), returning the manager (nil when nothing is
// configured) and the config errors. The direct tools are collected later: at
// the first turn's bounded wait, or live via OnToolsChange.
func startMCPServers(
	ctx context.Context,
	runtime *coding.ModelRuntime,
	agentDir string,
	cwd string,
	trusted bool,
	noMCP bool,
) (*coding.McpManager, []string) {
	// --no-mcp turns the built-in support off for this run: nothing is loaded, so no server
	// connects and no MCP tool is registered, and a config problem is not this run's problem
	// (upstream noMcp).
	if noMCP {
		return nil, nil
	}
	config := coding.LoadMcpConfig(coding.McpConfigLoadOptions{AgentDir: agentDir, Cwd: cwd, ProjectTrusted: trusted})
	enabledNames := []string{}
	for _, server := range config.Servers {
		if server.Config.Enabled == nil || *server.Config.Enabled {
			enabledNames = append(enabledNames, server.Name)
		}
	}
	if len(enabledNames) == 0 {
		return nil, config.Errors
	}
	// The connect is network-bound and can take seconds over TLS, so name what
	// is being connected to while it runs (the TUI is not up yet in
	// interactive mode).
	printMCPConnectingStatus(mcpStatusWriter, enabledNames)
	manager := coding.NewMcpManagerAsync(ctx, coding.McpManagerOptions{
		Config: config,
		Cwd:    cwd,
		ProviderToken: func(_ context.Context, provider string) (string, error) {
			return providerTokenForMCP(runtime, provider)
		},
	})
	return manager, appendMCPUnreachableWarning(config)
}

// appendMCPUnreachableWarning returns the config's load errors followed by the
// warning for tools pier cannot expose (McpUnreachableToolsWarning).
func appendMCPUnreachableWarning(config coding.LoadedMcpConfig) []string {
	messages := config.Errors
	if warning := coding.McpUnreachableToolsWarning(config); warning != "" {
		messages = append(slices.Clip(messages), warning)
	}
	return messages
}
