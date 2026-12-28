# Deliberate divergences from pi (D1–D875)

Each D-row records a deliberate difference from pi: a Go runtime constraint, a
corrected upstream defect, or a project choice. Rows are in numeric order and
kept to a few lines:

- a bold one-line summary;
- the upstream source it differs from, what pier does instead, and why;
- the tests that reproduce the difference.

Measurements, investigation notes and history belong in the commit that
introduced the row (`git log -S D149`) and in the comment at its test, not here.
Code comments cite rows by number (`// D149: ...`), and every number a comment
cites has a row here. Rows are pruned when their divergence is resolved, and the
pruning commit removes the citations with them. A row that overlaps another
refers to the one that owns the explanation. The runtime design, stdio RPC
contract and lock inventory are in [ARCHITECTURE.md](ARCHITECTURE.md).

### D41

**Extension mechanics and the package manager are out of scope.**

Extension discovery and runner, package/tools managers, extension resource
selectors and extension prompt templates are absent; seams use function values
or return nil. Context files, skills, SYSTEM.md and APPEND_SYSTEM.md are ported,
and `/reload` reapplies every supported resource. Notices name only supported
work, the package-update card and `pi config` TUI are removed, no install
telemetry is sent, and first-run setup is unreachable because no pier build is
the official distribution. Updates are D174.

### D44/D47

**Go uses function fields instead of overridable methods; listeners are compared
by code pointer.**

### D49

**An astral-plane character is one `StdinBuffer` sequence, not two surrogates.**

Upstream `stdin-buffer.ts` (v1.5.0) splits a non-BMP character into two
lone-surrogate strings; Go strings cannot hold an unpaired surrogate, so the
port emits the whole rune once. A 1500-input differential run found no other
difference.

Tests: `TestProcessTerminalReassemblesUTF8Input` and
`TestStdinBufferPreservesUnicodeEscapeCharacters`.

### D50

**Go stdin reads cannot be paused like Node's stdin stream.**

`ProcessTerminal.Stop` gates delivery instead of joining a blocking read (v1.4.0
`terminal.ts`). The reader belongs to the input file and is shared by every
terminal on it, delivering to whichever is started, so a startup screen's
in-flight read cannot steal the app's first input. A blocked read may linger
until input or EOF.

Test: `TestStdinHandoffBetweenTerminalsDeliversToTheStartedOne`
(`tui/terminal_handoff_test.go`).

### D51

**`StdinBuffer` uses callbacks instead of `EventEmitter`.**

### D75

**Custom-theme watching polls file metadata instead of receiving filesystem events.**

Upstream `theme.ts` watches the directory with a 100 ms debounce;
`coding/interactive/theme.go` polls the active file's mtime every 250 ms to
avoid a watcher dependency. Edits can appear one poll later, and an
mtime-preserving replacement can be missed.

### D90

**Narrow runtime interfaces provide test seams across the wirings.**

### D105/D106

**The renderer `Proxy` becomes an explicit forwarder, and the clipboard uses
platform commands.**

The native (Bun FFI) clipboard has no Go counterpart, so copy and read use
platform commands (wl-paste/xclip, PowerShell, OSC 52, `pngpaste`), and plain
text adds `pbpaste` and `Get-Clipboard -Raw` where upstream read only the native
clipboard (`TestClipboardDarwinPasteCommands`,
`TestClipboardWindowsPasteCommands`). Pasted file paths and images go through
`@file`. Clipboard lifetime is D200/D201.

### D133

**Tool renderers stay built-in; the edit preview runs asynchronously as upstream
does.**

Renderers resolve to built-ins, not extension definitions (D41).
`computeEditsPreview` runs on a worker and applies through the owner post, as in
v1.2.0 `renderers/edit.ts`: `TestEditPreviewAppliesThroughOwnerPost`.

### D140

**The hyper, commandcode and opendesign providers are compiled in.**

They are `providers.ExtensionProviders()`, not loaded from
`~/.pi/agent/extensions` (D41). Hyper and Command Code port the installed
extensions; OpenDesign follows the official open-design/vela client and
refreshes its `/v1/models` catalog. Its context window comes from the endpoint's
`context_length` (matching pi's opendesign extension, e.g. 1M for
deepseek-v4.1-flash-1214), not `metadata.context_budget`, and a persisted
models-store overlay is ignored so stale budget-sized limits cannot override
the compiled catalog.

### D141

**A cached, single-line footer replaces upstream's two-line footer.**

The user's footer extension (`3.5%/1M · <statuses> · model · cwd`) is built in.
Upstream walks every entry per frame, which cost 445 ms per frame on a 10k-entry
session in Go, so pier caches the footer and invalidates it on session events.

### D143

**One UI owner loop replaces JavaScript's single-threaded event loop.**

The interactive loop selects over session events, submissions, work completions
and `ctx.Done()`; blocking work runs off-loop and partials coalesce latest-wins.
Posted selector loads and status timers recheck their context on the owner
(`TestSessionSelectorRejectsPostedResultsAfterCancel`,
`TestSessionSelectorStatusTimerAppliesOnOwner`). D144/D145 and D196/D197 refine
it; the design is in [Runtime structure](ARCHITECTURE.md#runtime-structure).

### D144

**Render requests coalesce on caller-driven ticks.**

The loop paints once per drain instead of arming a throttled timer, and callers
drive every renderer.

### D145

**Input, resize, and signals are producer messages.**

Stdin, SIGWINCH and signal handlers only enqueue; the owner loop dispatches
(D143). Startup screens close their input handoff before stopping the terminal,
so a sender parked on a full queue returns instead of trapping the stdin reader
(v1.5.0 `cli/startup-ui.ts`): `TestStartupLoopReleasesBlockedInputProducer`.

### D149

**The footer provider retains its cross-goroutine lock.**

`FooterDataProvider.mu` (`coding/footerdata.go`) guards state shared with the
500 ms git-HEAD watcher. The [lock inventory](ARCHITECTURE.md#lock-inventory)
is authoritative.

### D151

**`defaultsync` applies the settings model at session start and reload.**

`coding/defaultsync.go` ports the user's extension: `defaultProvider` and
`defaultModel` are reapplied on creation and `/reload`, so manual switches last
one session. Auth availability is checked inline instead of polled, and an
explicit `--model`/`--provider` suspends syncing for the session.

### D154

**Pier has its own dark/light palette.**

`coding/interactive/themes/{dark,light}.json` are the single palette source and
do not track v1.4.0's okhsl redesign. Decorative fills are unset so transparent
terminals show through, signal fills (tool states, user and custom messages)
stay, and amber marks accents (D377 retunes contrast). `piertheme_test.go` pins
it, and the interactive goldens render upstream code with pier's data
(`coding/interactive/testdata/README.md`).

### D155

**Wiring audit: absent collaborators must not silently disable features.**

Function-field seams that were nil-checked but never assigned are wired (queue
status, `!command`, `/new`, fork, `/import`, external editor, auth timers and
more). Dialogs deliver answers through callbacks because selector `Show` returns
where upstream awaits. Missing-cwd retries key on `coding.MissingSessionCwdError`.
The remaining nil seams are test hooks or out of scope (D41).

### D156

**Login waits off the UI loop.**

Upstream's await yields, Go's wait does not, so inline login deadlocked waiting
for prompt input only the blocked loop could deliver. `AuthWiring.startLogin`
runs the flow on a goroutine and posts results back, and the Radius and brand
animations use the owner-loop scheduler instead of interval timers.

Tests: `TestApiKeyLoginRunsOffTheUILoop`, `TestOpenBrowserReapsExitedLauncher`,
`TestDeviceCodeConfirmOpensAndCopies`,
`TestRadiusLoginMenuShimmersOnlyWhileSelected`, `TestRadiusLoginSelectIntro`,
`TestRadiusMcpOfferMatchesUpstream`,
`TestOAuthSelectorAnimatesPreferredPartnerNames`.

### D157

**Home-path completion splits raw input before cleaning.**

Upstream `getFileSuggestions` expands `~` before splitting, so `~/.` cleans to
the home directory and lists its parent. Pier splits first:
`TestFileCompletionUnderHomeFiltersInsideHome`.

### D158

**The session picker stacks below 60 columns.**

Below `mobileTerminalWidth` (60) the title and controls get separate lines and
each session takes two lines, so narrow Termux terminals stay readable. Output
at 60 columns and up is unchanged; upstream's 44-column `narrow` golden is
skipped in `sessionselector_test.go`.

### D159

**Session-wide accounting is folded and displayed off-loop.**

Upstream rescans parsed entries for `/session` and cache-miss rebuilds; on raw
JSON that froze the loop (0.857 s typing delay on a 45 MB session). The entry
scan records the facts the statistics need, and the panel is computed on a
worker. Cache-warm usage entries seed the previous request as upstream `scan`
does: `TestCacheStatsCacheWarmParity`.

### D160

**One settings manager follows session cwd and trust.**

Upstream rebuilds cwd-bound settings and resources on replacement; pier reuses
one manager and repoints it with `SettingsManager.RebindProject`, resolving
trust without a mid-session prompt. Trust answers are cached per project, and
trust-store failures stop resolution before any default. The model runtime
stays process-wide.

### D161

**Tool scratch logs are swept to a 256 MB budget.**

Upstream leaves truncated-output files to the OS, which filled tmpfs on the
development host. Pier sweeps oldest bash/output/powershell logs to 256 MB when
creating one, never touching open files or MCP output files the model may read
back: `TestSweepTempOutputFiles`.

### D164

**Input paints only when requested.**

Fullscreen mouse motion made every stdin chunk repaint the transcript. The loop
now drains input and paints once per coalesced `RequestRender`, and
`VisibleWidth` fast-paths printable ASCII.

Tests: `TestMouseMotionBurstDoesNotRepaint`,
`TestAnimationScanCacheIsDroppedByAPaint`,
`TestAltScreenMouseMoveRequestsNoRender`, and
`TestVisibleWidthStyledTextMatchesPlainText`.

### D165

**The listener-driven OSC 11 probe starts after raw mode.**

Pier also sends an independent OSC 11 background probe (v1.2.0
`theme-controller.ts` sends only the combined query); sending it before raw mode
echoed and froze SSH, so `RunWiring.OnStarted` probes after `UI.Start`. A
restart re-enables color-scheme notifications as v1.5.0 `tui.ts` does. D218
covers the off-loop combined query.

Tests: `TestBackgroundListenerSeesLateReplyDuringColorQuery`,
`TestSystemColorQueryDoesNotHideStartupBackgroundReply`,
`TestBackgroundProbeRoundTripThroughRenderer`,
`TestRendererColorQueryWorksAfterRestart`, and
`TestRendererRestoresColorSchemeNotificationsAfterRestart`.

### D166

**A stable theme handle replaces the upstream Proxy.**

`ActiveTheme()` returns a stable `*Theme` that forwards to `CurrentTheme`, so
components no longer capture a stale concrete theme.

Tests: `TestThemeHandleResolvesTheCurrentTheme`,
`TestMarkdownThemeRecolorsAfterASwitch`.

### D167

**ANSI slicing preserves codes at the start boundary.**

Upstream `sliceWithWidth` emits an in-range reset before the carried color it
should cancel. Pier flushes the carried prefix first
(`tui/sliceansiorder_test.go`).

### D168

**Escape cancels without waiting for idle.**

Go's `AgentSession.Abort` blocks where upstream's awaited abort yields, so
Escape calls `AbortAsync`, which also cancels a running `!` command (D246).
`Abort` keeps its wait for session replacement and tree navigation.

Tests: `TestEscapeHandlerDoesNotWaitForIdle`,
`TestAbortLeavesAUserBashCommandRunning`.

### D169

**Mouse reports reassemble after escape deadlines.**

A mouse report split across the 50 ms flush deadline leaked as Escape plus text
(upstream has the same bug). Pier remembers a flushed potential head and rejoins
valid continuations; unrelated input clears it.

Tests: `TestSplitMouseReportAcrossTheDeadline`,
`TestExpiredMouseHeadRejoinsWheelBurst`,
`TestExpiredMouseTailReassemblesAcrossReads`,
`TestExpiredMouseReportRejoinsAtEveryBoundary`,
`TestExpiredEscapeHeadReleasesNonMouseTail`,
`TestOrphanedMouseReportIsStillDispatched`, and
`TestTruncatedMouseReportIsConsumed`.

### D171

**OS socket failures are retryable.**

Beyond upstream `utils/retry.ts`'s texts, pier retries ECONNABORTED,
ECONNRESET, EPIPE, `unexpected EOF` and Go's HTTP/2 peer-reset and GOAWAY
wording. Quota checks still run first.

### D174

**Updates use GitHub releases and verified release assets.**

Upstream `update` runs its package manager (D41). `pier update` follows GitHub's
`/releases/latest` redirect, avoiding the 60/hour API limit, and installs
`pier-<goos>-<goarch>` after checking its `.sha256`. `selfUpdateCommand` is not
read, and unorderable source versions produce no card.

### D175

**Android gets a pure-Go DNS fallback.**

Without cgo, Go's resolver needs `/etc/resolv.conf`, which Android lacks. Pier
reads Termux's file or `PIER_RESOLV_CONF` instead.

Tests: `TestNameserversFromResolvConf`, `TestNameserversFromResolvConfRejectsNonAddresses`

### D176

**The system prompt omits pi's documentation index.**

Pier does not ship pi's docs tree, so `coding/systemprompt.go` omits the `docs`
section instead of naming missing files.

### D178

**Shell cancellation cannot wait forever on surviving descendants' pipes.**

Descendants can hold inherited pipes open after the tree is killed, so both
shell paths close readers on cancellation and bound draining with
`waitForPipeDrain`, after the 100 ms grace of `utils/child-process.ts`. A kill
gate stops a late timer from signaling a reaped group. Windows also uses a job
object.

### D180

**Go render caches need no V8 rope flattening.**

Upstream `54c19a252`'s `flattenLines` works around V8 ropes; Go strings are
flat. Its weak token cache is ported (`tui/markdown.go`, `weak.Pointer`).

### D181

**Resource text/blob arms track key presence.**

Upstream `mcp/src/protocol/content.ts` checks `"text" in resource`;
`ResourceContents.TextArm` records that choice.

### D182

**MCP stdio cleanup hooks signals, not `os.Exit`.**

Go cannot hook `os.Exit`, so `mcp.installExitHook` kills live process groups on
SIGTERM/SIGINT/SIGHUP and re-raises.

### D183

**HTTP retry classification uses Go errors.**

Upstream retries fetch `TypeError`s; the transport retries non-`McpHttpError`
failures.

### D185

**MCP is wired directly without extension mechanics.**

Pier wires config, conversion and connections directly instead of upstream's
extension (`extensions/mcp`, `core/mcp-servers.ts`). Only `direct` tools are
exposed; there is no codemode, `tool_search` or `read_mcp_resource`, so pier
warns when configured tools are unreachable. OAuth uses a per-process store, and
`isError` stays a flagged result. Connections are D195.

Tests: `TestMcpUnreachableToolsWarningFollowsConfiguredExposures`,
`TestStartupMCPMessagesAppendTheUnreachableWarning`,
`TestReloadMCPWarnsAboutUnreachableTools`,
`TestValidateMcpOAuthClientRegistration`.

### D190

**Animation ticks do not rebuild full tool output.**

Upstream's tick invalidation rewraps all output. Pier bumps a revision and keeps
caches (2.15 ms to 0.07 ms on a 2000-line result). D238 sets the shell tick.

### D193

**System fallback keeps Pier's signal fills.**

Upstream `system-theme.ts` leaves panels transparent without OSC replies; pier
overlays D154's signal fills in `buildSystemTheme`, so generator goldens keep
parity.

### D195

**MCP connects asynchronously and attaches tools to live sessions.**

As in upstream `extensions/mcp/index.ts`, connections start at boot and the
first turn waits up to 10 s for direct-tool servers; tools attach live.
`WaitForDirectTools` polls a per-attempt `settled` flag, so a server that
dropped after connecting does not stall the first prompt. There is no
`mcp_servers` prompt section (D185).

Tests: `TestWaitForDirectToolsReturnsAfterAConnectedServerDrops`,
`TestWaitForDirectToolsStillWaitsForAnUnsettledServer`.

### D196

**Assistant partials carry queue-local stream generations.**

Separate lossless and latest-wins channels lose cross-channel order, so each
assistant start stamps a queue-local generation and stale partials are dropped.
Subscriptions also carry a binding generation and an enqueue stop signal, so a
replacement rejects old listeners and releases parked producers.

Tests: `TestQueuedMessageUpdateCannotOverwriteTheNextMessage`,
`TestSessionReplacementRejectsAnAlreadyAdmittedOldListener`,
`TestSessionReplacementSettlesAProducerParkedOnTheFullEventQueue`.

### D197

**Pre-paint drains apply at most 64 events with fair service.**

A drain alternates lossless events and partials and stops at 64, so constant
producers cannot starve input or paint.

Tests: `TestDrainReadyEventsYieldsUnderContinuousRefill`,
`TestDrainReadyEventsDoesNotStarvePartials`,
`TestRunLoopInputPaintsDuringContinuousEvents`.

### D198

**Paint scheduling uses output-backlog hysteresis.**

New paints pause at 256 KiB of committed terminal output and resume at 128 KiB;
input and events keep flowing and committed frames are never dropped. D202
covers direct output.

Tests: `TestLoopScheduleDefersPaintsUntilOutputDrains`,
`TestRunLoopWithBlockedConsole`.

### D199/D200

**Shutdown cancels optional work but drains accepted saves, and permanent terminal exit shares one 2 s grace.**

`internal/offloop` mandatory queues drain accepted saves FIFO; optional queues
(theme loads, transcript warming, clipboard) are cancelled and their late
results ignored. Permanent teardown then gets 2 s total for replay, protocol
restore and the resume hint; display output may be lost, accepted saves never.

Test: `TestGroupShutdownCancelsOptionalWorkButDrainsSaves`.

### D201

**Optional admission has per-domain task-count limits.**

Copies are limited to four, theme loads to one running plus the newest pending,
and detached bash/compaction/reload to four slots; excess work is rejected
visibly. Saves stay unbounded.

### D202

**Optional terminal output waits before FIFO admission.**

At 256 KiB of committed output, title and progress updates keep one newest
pending hint, and the OSC 52 fallback waits in `WriteOptionalContext` instead of
writing raw stdout. Essential protocol output and committed frames keep
lossless FIFO admission. The FIFO is `ProcessTerminal.writesMu` in the
[lock inventory](ARCHITECTURE.md#lock-inventory).

### D203

**Transcript resize warming yields every 64 direct children.**

After a width change the previous complete frame stays visible while at most 64
children re-render per pass (35.5 ms to 1.45 ms for the first chunk on a
500-pair fixture). The bound counts children, not time.

### D204/D205

**Large built-in Markdown and tool results prepare private snapshots off the owner loop.**

At 64 KiB or more, assistant text and expanded read/bash/powershell output render
from captured snapshots on the optional backend (four jobs) while the previous
frame or a placeholder shows; upstream formats synchronously. Completion
installs only matching generations, and invalidation is posted to the next
owner turn so a rejection retries.

Test: `TestRejectedMarkdownPreparationRetriesAfterSupersededWork`.

### D206

**Eligible tool workers also finish Box padding/backgrounds.**

Upstream `box.ts` styles after rendering children. The D205 worker now also
builds the Box frame, adopted on the owner by `Box.AdoptPreparedFrame` (15.9 ms
to 1.47 ms owner publication on a 1 MB read).

### D207

**Pending updates retain the completed tool Box frame.**

While replacement output is prepared, eligible tools keep the completed frame
and restyle only the clock rows, instead of repainting retained raw output.

### D208

**Accepted pending clocks mutate retained rows with owner revisions.**

Accepted pending work reports Container revisions and its first changed row, so
a clock tick mutates two rows instead of copying the frame (1.055 ms to
0.0025 ms). Unadmitted work still copies so parents retry.

### D209

**Container reuses flattened storage even for first-child changes.**

Upstream `tui.ts` allocates a flattened array per render. Pier rewrites the
changed suffix in place for every child index, growing capacity geometrically.

### D210

**Persistence failure is distinct from queue completion.**

Upstream's synchronous session writes throw; pier's off-loop writes record a
`SessionWriteError`, `FlushWrites` returns it, and the next save rewrites the
accepted prefix. Pier cannot roll back like v1.5.0 `_appendEntry` because later
entries may reference the failed one. Print mode exits 1 on a persistence
failure.

### D211

**Provider rebuilds publish atomically.**

Upstream `model-runtime.ts.rebuildProviders` clears providers and republishes
them one at a time, so a Go reader could see a configured provider missing and
report "No API key found". Pier composes the whole set and swaps it under one
lock (`ai.Models.ReplaceProviders`): `TestRebuildProvidersPublishesTheWholeSet`.

### D218

**The combined system-color query waits off the owner loop.**

Upstream awaits `waitForTerminalColors()` before the first paint while JS keeps
dispatching replies; blocking pier's owner always cost the full 100 ms timeout.
Pier waits on a goroutine, paints the fallback first and repaints, merges every
report field by field so a timed-out snapshot cannot clobber a late OSC 11, and
keeps upstream's grayscale pending state until the first report (`f9a26365`
`theme-controller.ts`).

Tests: `TestProbeSystemColorsDoesNotBlockTheCaller`
(`coding/interactive/interactive_test.go`),
`TestRendererBeginTerminalColorsWaitsOffLoop` (`tui/terminalcolors_test.go`),
`TestStaleSystemColorSnapshotDoesNotClobberLateBackground`,
`TestBackgroundQueryTimeoutReplyRace`, `TestColorSchemeQueryTimeoutReplyRace`,
`TestColorSchemeQueryWaitsForPriorListeners`,
`TestSystemThemeStartsGrayscaleUntilColorsAreReported`.

### D219

**The adaptive system theme uses Pier amber.**

Upstream `system-theme.ts` colors are kept, but the accent tokens are shifted to
amber in OKLCH, adjusting lightness only for contrast (ANSI index 3 without an
RGB background): `TestSystemThemeAccentFollowsTerminalAppearance`.

### D220

**Interactive startup skips the create-time catalog refresh; the background
pass does it.**

Upstream `sdk.ts` refreshes catalogs at create, so the first launch after four
hours waits on one request per provider. Interactive mode restores the persisted
store instead and lets the scheduled background refresh fetch (about 300 ms to
25 ms); print mode and `--list-models` still refresh at create.

Tests: `TestCatalogRefreshAllowedAtCreate` (`cmd/catalogrefresh_test.go`) and
`TestCreateModelRuntimeOfflineCreateLoadsTheStoreWithoutNetwork`
(`coding/remotecatalog_test.go`).

### D221

**A malformed finished tool call's `argumentsError` carries the Go decoder
message, not V8's.**

The shape matches v1.4.0 `parseToolCallArguments`, but the leading message is
`encoding/json`'s wording instead of V8's; the raw text is preserved.

Tests: `TestParseToolCallArguments`, `TestValidateToolArgumentsReportsMalformedArguments`
(`ai/jsonparse_test.go`, `ai/validation_test.go`) and
`TestStreamOpenAICompletionsMalformedFinalArguments`
(`ai/openai_completions_test.go`).

### D223

**The user goal extension is re-ported as a builtin internal package.**

The user's `~/.pi/agent/extensions/goal` is ported natively (no extension host,
D41): `internal/goal` holds the state machine, and the session owns a
`coding.GoalController` instead of the extension's host object. Rounds go
through the host scheduler and recheck their reservation before starting; tree
navigation re-folds the goal from the new branch; transitions and their appends
share `coding.GoalController.mu` (see the
[lock inventory](ARCHITECTURE.md#lock-inventory)). A successful `set_goal` shows
one tool card in place of its create and clear cards. Tools are D234.

Tests: `TestGoalFollowsTheBranchAcrossTreeNavigation`,
`TestAgentSessionConcurrentGoalCommandsKeepTranscriptAndGoalReplayable`,
`TestDisposedSessionDoesNotStartAReservedGoalRound`,
`TestReservedGoalRoundRacingDisposeLeavesNoUnabortableRun`,
`TestGoalResumeLeavesCompletedGoalDisarmed`,
`TestGoalPublisherResumesAfterRecoveredListenerPanic`,
`TestSessionReplacementKeepsGoalCommandNoticesVisible`,
`TestSessionReplacementRejectsRetiredGoalNotices`, plus
`coding/goalcontroller_test.go` and `coding/interactive/goalrender_test.go`.

### D224

**A pending goal round's hidden prompt is restored after compaction.**

Compaction can drop the round's `pi-goal-event` message mid-round, so
`GoalController.roundPromptIfMissing` restores it before the next request when
no round matches the goal id and turn (a pattern borrowed from OpenCode's Plan
plugin; the upstream extension does not do this).

Tests: `TestGoalRoundPromptSurvivesCompactionWithinRound`
(`coding/goal_compaction_test.go`) and
`TestGoalRoundReminderDoesNotReusePreviousGoalsTurn`
(`coding/goalcontroller_test.go`).

### D225

**Session listing scans message metadata instead of decoding every message.**

`buildSessionInfo` scans raw messages for the fields it needs instead of
decoding every block (1.7 s to 0.3 s on 100 MiB), falling back to the typed
decoder. It may list a message upstream's parser would drop. The lazy loader's
`scanSessionLine` stays strict JSON with valid UTF-8.

Tests: `TestScanListingMessageMatchesTypedDecode`,
`TestLoadEntriesBufferedRejectsInvalidMessageJSON`,
`FuzzSessionScanAcceptsOnlyValidJSON`,
`TestSessionScanRejectsInvalidUTF8Strings`,
`FuzzScanListingMessageMatchesDecode`.

### D226

**A custom message that lands between a tool call and its result is deferred.**

The goal note appended during `set_goal` became a user message between the call
and its result, which OpenAI-compatible providers reject. `ConvertToLlm` holds
custom messages until the pending tool results are emitted. Upstream has no goal
extension to interleave.

### D228

**Mid-line `$$`/`\[` are literal text, not a paragraph split.**

Upstream's block-LaTeX `start` hook splits `a $$x$$ b` into a paragraph and a
pending block, and makes parsing quadratic. Pier treats `$$`/`\[` as block math
only at a line start; everything else matches.

### D229

**A skip container serves its cached frame from an aggregate content revision.**

Every content mutation bumps a package-level `contentRevision`, and a
`SkipUnchangedChildren` container reuses its frame while the revision it saw at
frame start still matches, so a scroll frame no longer walks every mounted
message. Resize warming calls `tui.BumpContentRevision`.

### D230

**The scrollbar repaints a cell without re-segmenting the line.**

`scanGraphemes` visits clusters without allocating, so replacing a scrollbar
cell fell from 13,156 to 857 bytes per call with identical bytes.

### D231

**Syntax highlighting is built in.**

The `highlight` package is a from-scratch port of highlight.js 10.7.3 with all
191 languages, matching the reference HTML (`TestGoldenHighlight`), and
`coding/interactive/codehighlight.go` ports the CLI theme's scope-to-token map.
It walks the scope tree directly instead of re-parsing HTML (1.86 ms against the
reference's 3.20 ms), and registers every language at startup where pi loads
most lazily. `RegexpMode` merges the outer and inner regexp rules because RE2
has no lookaround.

### D232

**The agent may clear its own goal.**

The reference extension keeps `clear` human-only, so a stale goal can only be
falsely completed or blocked. Pier's `set_goal` (D234) accepts `clear`, and
`goalClear` also disarms.

### D233

**`/goal set` overwrites a live goal without confirmation.**

The reference asks "Replace goal?"; pier runs `goal_replace` directly and
replies "Goal replaced."

### D234

**The goal tools are `get_goal` and `set_goal`.**

The reference's `create_goal`/`update_goal` require copying an id and revision
back. Pier's `set_goal` takes `objective` to start or replace and `status` to
end, acting on the current goal; both tools stay active so the request prefix
never changes (D418). Every property also accepts null for callers that force
all properties to be required.

### D235

**Stdio RPC is a bounded, extension-free subset.**

`coding/rpcmode.go` implements the v1.4.0 `modes/rpc` commands except
extensions and UI. Prompt preflights are capped at four, long `bash` and
`compact` run off the read loop so `abort` reaches them, interactive pickers are
rejected, and session replacement goes through `RPCModeOptions.ReplaceSession`.
The typed client is `coding/rpcclient`. Usage and the full subset are in
[Stdio RPC](ARCHITECTURE.md#stdio-rpc).

Tests: `TestCreateBranchedSessionBranchesInPlace`,
`TestSessionAbortBashReachesExecution`,
`TestRPCRejectsFieldTypesItCannotHonor`,
`TestRPCValidToggleChangesTheReportedState`, plus `coding/rpcmode_test.go`
and `cmd/rpcmode_test.go`.

### D236

**The unreachable reference packages are removed from the tree.**

The CLI never reached the ports of `chord`, `durable`, `telemetry`, `client`,
`protocol` or `server`, so they live on the `unwired-packages` branch.
Reintroducing one is a feature decision: wire it into a runtime path first.

### D237

**A fresh session persists its initial tool declaration, so a resumed transcript
resolves its loadout.**

Upstream emits the seeded tool declaration only on change, so
`_restoreToolsFromTranscript` (v1.4.0) can resume a default-tools session with
no built-ins. The port appends the initial declaration once to a fresh store.

### D238

**The shell elapsed label ticks at 100ms instead of upstream's 1000ms.**

Upstream redraws every second a label shown in tenths; `shellElapsedTick`
redraws every 100 ms. Other tools keep 1 s.

### D239

**Every pause transition emits a context-only goal message.**

The extension's `machine.ts` tells the model about completion and blocking but
not pauses. The port emits a `<goal_paused>` context message on every
transition to paused; D243 adds the notification.

### D240

**Proxy resolution uses Go's transport, not upstream's node-http-proxy module.**

`net/http.ProxyFromEnvironment` replaces `ai/utils/node-http-proxy.ts`, so a
provider-scoped `options.env` proxy is ignored and `NO_PROXY` follows Go's
rules. Neither upstream call site changes the outcome.

### D241

**Headless stdout has no takeover; diagnostics are written to stderr.**

Go's blocking stdout writes already give ordering and backpressure, so
`core/output-guard.ts` is not ported; diagnostics go straight to stderr and the
headless `--resume` picker draws on stderr.

### D242

**A goal stays active while the session retries a transient failure.**

The extension pauses on every error; pier checks `willRetryAfterAgentEnd` first,
so a retried failure (including D171's HTTP/2 resets) keeps the goal armed.

Tests: `TestAgentSessionRetryableFailureRecoveryKeepsGoalActive`,
`TestGoalControllerFinalFailureStillPauses`, and
`TestBeforeSettleRetryingKeepsTheGoalActive`.

### D243

**Every goal pause emits a human-facing notification.**

Only the extension's budget and reload pauses notify; the port shows
`Goal paused: <reason>` for every pause branch.

Tests: `TestAbortedGoalAttemptPauses`, `TestBeforeSettleAbortDurablyPauses`,
`TestBeforeSettleProviderErrorPauses`, and
`TestGoalControllerFinalFailureStillPauses`.

### D244

**`find` keeps leading and trailing whitespace in result paths.**

Upstream `find.ts` trims each line, breaking names that start or end with a
space. The port strips only `\r`.

Test: `TestFindToolPreservesWhitespaceInFileNames`.

### D245

**MCP HTTP URLs in WHATWG special-scheme form are stored canonically.**

Go's `net/url` does not resolve forms like `http:localhost:8080/mcp` the way the
JS client does, so the port applies WHATWG whitespace and resolution rules and
stores the normalized URL.

Tests: `TestValidateMcpServerConfigNormalizesSpecialHTTPSchemeURL`,
`TestValidateMcpOAuthNormalizesSpecialLoopbackCallbackURL`, and
`TestValidateMcpServerConfigMessages`.

### D246

**A `!` command renders through the shell tool's frame.**

Upstream's `bash-execution.ts` frame waits in the footer dock while the model
streams. The port renders the command as a manual shell tool call that joins the
transcript at once and is aborted with the turn. The session entry is unchanged
(D248, D251).

Tests: `TestBashFrameJoinsTheTranscriptWhileTheModelStreams`,
`TestManualBashFrameTicksWhileTheAgentIsIdle` and
`TestEscapeCancelsTheManualCommandWithTheTurn`.

### D247

**A stale callback timeout cannot remove a replacement waiter.**

Go timers run concurrently, unlike `oauth/callback.ts`'s event loop, so a state
expires only if the map still holds that timer's entry.

Test: `TestStaleCallbackTimeoutDoesNotDeleteReplacementWaiter`.

### D248

**A replayed `!` frame keeps its live transcript position, not its entry
order.**

Upstream stores a command run mid-turn after the turn. The port keeps that
order but stamps the start time, and replay places the frame where the live
transcript showed it.

Tests: `TestSessionBashMessageIsStampedAtStart`,
`TestReplayedBashFrameKeepsItsPositionAmongTheTurn` and
`TestReplayedIdleBashFrameStaysInPlace`.

### D249

**A `bashExecution` message persists the command's duration.**

The port adds an optional trailing `durationMs` so replay can show `Took`;
older messages stay byte-identical.

Tests: `TestSessionBashMessageIsStampedAtStart` and
`TestSessionBashMessageRecordsDuration`.

### D250

**A continued session restores its `!` commands to the editor history.**

Upstream's replay adds only user text to history; the port also restores `!`
and `!!` commands.

Test: `TestTranscriptRestoresBashCommandHistory`.

### D251

**A manual `!` command's call line uses the shell-mode `!` prompt.**

With D246's shared frame, the call line shows `!` instead of `$` so manual
commands remain distinguishable.

Tests: `TestBashCommandFromTheEditor`,
`TestReplayedBashFrameKeepsItsPositionAmongTheTurn` and
`TestReplayedIdleBashFrameStaysInPlace`.

### D252

**Proxy content events reject negative array indices.**

`agent/src/proxy.ts` tolerates a negative `contentIndex`; in Go it panicked, so
it is a protocol error.

Test: `TestProxyRejectsNegativeContentIndex` covers every indexed event type.

### D253

**Integer JSON tokens retain the port's native integer precision.**

`JSON.stringify` routes integers through doubles, which can push an `int64` out
of range, so the shared encoder keeps integer precision. A lone surrogate escape
becomes U+FFFD because Go strings cannot hold it.

Test: `TestMarshalJSONPreservesTypedIntegerRange` observes the round-trip
failure when the encoder normalizes all integer tokens through a double.

### D254

**The settings-backed HTTP idle timeout bounds provider requests.**

Upstream sets Undici header and body timeouts on the dispatcher. Go has no
per-request header timeout, so `ai/streamidle.go` arms one timer per provider
request, re-armed by every body read and counting only time blocked in a read.
SDK deadlines and Node's timer clamps are kept per provider, and the Codex SSE
path no longer cancels at headers.

Tests: `TestProviderStreamsAbortWhenResponseHeadersIdle`,
`TestIdleGuardDoesNotFireWhileTheConsumerIsBusy`,
`TestIdleGuardDoesNotRearmAfterCloseDuringRead`,
`TestStreamAnthropicAbortsWhenStreamIdles`,
`TestStreamAnthropicKeepsAResponsiveStreamAlive`,
`TestStreamMistralAbortsWhenStreamIdles`,
`TestMistralActiveStreamOutlivesTheIdleTimeout`,
`TestStreamProxyAbortsWhenResponseHeadersIdle`,
`TestStreamCodexResponsesKeepsStreamingPastTheHeadersTimeout`,
`TestOpenRouterImagesAbortsWhenResponseHeadersIdle`,
`TestProviderHeaderTimerClampsLargeDelayToOneMillisecond`,
`TestOpenAICompletionsUsesNodeHeaderTimeoutClamp`,
`TestProviderRequestSeparatesHeaderAndBodyTimerSemantics`,
`TestProviderDispatcherHeaderTimerKeepsLargeFastTimerDelay`,
`TestCodexAbortSignalHeaderTimerClampsLargeDelay`,
`TestCodexAbortSignalRejectsOutOfRangeDelayBeforeFetch`,
`TestCodexRejectsNegativeTimeoutBeforeFetch`,
`TestSDKTimeoutDoesNotReplaceDispatcherBodyIdleTimeout`,
`TestStreamProxyUsesDispatcherIdleTimeoutNotProviderOverride`,
`TestMistralSDKTimeoutDoesNotReplaceDispatcherBodyIdleTimeout`,
`TestDispatcherOnlyTimeoutIgnoresProviderOverride`,
`TestCreateAgentSessionRequestOptions`, `TestHTTPIdleTimeoutReachesTheRequest`,
and `TestGuardIdleBodyPreservesFastTimerDelayAndSaturatesDuration`.

### D255

**Non-streaming auth and config requests carry their own default timeout.**

Upstream's dispatcher bounds every fetch; in Go, OAuth, token discovery and
config calls without a deadline get 60 s (`ai.doBoundedRequest`) or 30 s for MCP
OAuth discovery. A shorter caller deadline wins.

Tests: `TestBoundedRequestHonorsTheCallerDeadline`,
`TestGitHubCopilotTokenRefreshIsBounded` and `TestDefaultFetchIsBounded`.

### D256

**A cancellation never reaches the model as Go's context text.**

Any Go tool, hook or auth step can return `context.Canceled`, which used to show
as "context canceled". Tool results become `Operation aborted`, stream setup
reports `Request was aborted` with the `aborted` stop reason (fixed in D846),
and provider errors map to `Request was aborted`, as upstream's abort checks do.

Tests: `TestCanceledToolCallReportsOperationAborted`,
`TestToolFailureKeepsItsMessageWhileTheRunIsCanceled`,
`TestModelsStreamSetupFailureOnCancelReportsAbort`,
`TestModelRuntimeStreamCancellationReachesOAuthAuthResolution` (D855),
`TestNormalizeProviderErrorReportsCanceledRequestsAsAborts` and
`TestHandleRunFailureMapsCanceledContextToAbortMessage`.

### D257

**Model and footer-status ordering use locale-neutral collation.**

Upstream sorts with the host's `localeCompare`. Pier uses
`golang.org/x/text/collate` root collation for model resolution, listings,
selectors, footer statuses and path suggestions, so ordering is deterministic
on any host locale.

Tests: `TestFuzzyModelAliasLocaleOrdering`, `TestListModelsTextUsesLocaleOrdering`,
`TestModelSelectorProviderOrderMatchesUpstreamLocale`,
`TestFooterStatusesUseUpstreamLocaleOrdering`,
`TestAmbiguousModelListsUseLocaleOrdering`,
`TestSortModelsForPickerUsesLocaleOrdering`,
`TestPathSuggestionsUseLocaleOrdering`.

### D258

**The crash hint names the issue tracker, not `/bug`.**

`/bug` is not ported (D41), so crash notices name the crash log and
`https://github.com/dat267/pier/issues`.

Tests: `TestCrashHelpers`, `TestFatalRuntimeError`.

### D259

**MCP sign-in errors do not name a `/mcp` command.**

Interactive MCP sign-in lives in the unported extension surface (D41, D185), so
the OAuth error points at the `oauth` block in `mcp.json`. Stored tokens still
refresh, and `OnRedirect` is a no-op.

Tests: `TestMcpConnectionAsksOAuthServersToSignIn`,
`TestOAuthRefreshOnlyDoesNotStartAnAuthorization`,
`TestOAuthAdapterTokenRefreshesAnExpiredTokenProactively`.

### D261

**An invalid `file://` URL is returned unchanged instead of raising.**

`NormalizePath` has no error result, so a URL Node's `fileURLToPath` would
reject is returned as is and fails later as a path. Valid URLs match Node across
a 1,174-input audit.

Tests: `TestNormalizePathKeepsAnInvalidFileURL`,
`TestNormalizePathFileURLRemovesEncodedSlashBeforeValidation`,
`TestNormalizePathFileURLRejectsInvalidUTF8`,
`TestNormalizePathFileURLIgnoresParserWhitespace`,
`TestNormalizePathFileURLAcceptsEscapedLocalhost`,
`TestNormalizePathFileURLRecognizesDriveRoots`.

### D262

**An escaped suffix after a wildcard matches literally, unlike minimatch's fast
path.**

Scoped-model globbing matches minimatch on 61,412 generated pairs except one
fast path: minimatch compares the raw escape in `*\}`, so it does not match `}`.
Pier compares the unescaped character, as minimatch's own regex does.

Tests: `TestMatchGlobAgainstMinimatch`,
`TestMatchGlobBraceSequencesAndDotSegments`,
`TestMatchGlobEscapedSuffixFastPath`.

### D263

**Expanded thinking keeps italic across all Markdown text elements.**

Upstream's italic default does not reach headings or code, so expanded thinking
sets `MarkdownOptions.ForceItalic`, which re-applies italic after every SGR
reset.

Tests: `TestThinkingMarkdownKeepsStyledTextItalic`,
`TestThinkingItalicSurvivesStreamingAndVisibility`,
`TestThinkingItalicRespectsDisabledStyles`,
`TestMarkdownForceItalicRestoresResets`,
`TestMarkdownForceItalicKeepsImagePayloads`, and
`TestMarkdownForceItalicSurvivesDetachedPreparation`.

### D264

**A summarization that runs out of answer room escalates instead of failing the
compaction.**

Like v1.4.0 (`6fcb48670`), summaries send no `maxTokens`. On a `length` stop
the port retries without thinking, then splits the input at a boundary that
keeps tool pairs together and merges halves through the update prompt, capped
at 10 requests. Upstream fails the compaction.

Tests: `TestSummarizationSendsNoOutputLimit`,
`TestSummarizationRetriesOnceWhenTheTokenCapIsHit`,
`TestSummarizationRetryIsBoundedAndStillFailsLoudly`,
`TestSummarizationDoesNotRetryWithoutALever`,
`TestSummarizationSplitsTheInputWhenTheCapKeepsHitting`,
`TestSummarizationSplitStaysBounded`,
`TestSummarizationSplitKeepsToolCallsWithTheirResults`,
`TestSummarizationSplitSummarizesACallWithItsResult`,
`TestCompactionSplitsResultHeavyToolPairAtLastResort`,
`TestTurnPrefixSummaryMergeKeepsItsOwnSections` and
`TestBranchSummarySendsNoOutputLimit`.

### D265

**Detailed request identity names the actual Go runtime and Go platform.**

Upstream `identity.ts` (v1.4.0) reports Node and JavaScript platform names; the
port reports `runtime.GOOS`, `go/<version>` and `runtime.GOARCH`, e.g.
`pi/1.4.0 (linux; go/<version>; amd64)`. Short and custom modes are unchanged.

Tests: `TestFormatUserAgent`, `TestLiteralUserAgent`,
`TestRequestIdentityHeaders` and `TestImageRequestIdentityHeaders`.

### D266

**Bedrock identifies the caller without pretending to use the JavaScript SDK.**

The raw HTTP Bedrock adapter sends the SDK-escaped identity contribution in
`User-Agent` and `x-amz-user-agent` without inventing `aws-sdk-js` metadata
(v1.4.0 `bedrockUserAgent`). Headers are set before SigV4 signing.

Tests: `TestBedrockIdentityHeaders` uses 12 cases generated from the pinned
function and SDK middleware; `TestBedrockIdentityHeaderOverrides`.

### D267

**Request params keep JavaScript member order; map-backed options need order sidecars.**

Sampling parameters and Bedrock request metadata keep their decoded key order,
as the v1.4.0 builders assign them. Go callers building maps directly pass
`SamplingParamsOrder` or `RequestMetadataOrder`, or keys sort.

Tests: `TestProviderPayloadReplacementsMatchUpstream/openai-*-sampling-order`,
`TestComposeCustomModelPreservesSamplingParamOrder`,
`TestComposeModelOverridePreservesSamplingParamOrder`,
`TestBedrockRequestsMatchSDKWire/request-metadata-order` and
`TestModelsStorePreservesSamplingOrder` (`coding/modelsstore_parity_test.go`).

### D268

**Bedrock JSON hooks represent native binary values as base64 strings.**

Upstream passes native `Uint8Array`s to `onPayload`; the Go hook takes JSON, so
image and redacted-reasoning bytes are base64 strings there. The wire body is
identical: `TestBedrockRequestsMatchSDKWire/binary-content`.

### D269

**An unparseable Google error body carries the Go decoder message, not V8's.**

A malformed JSON error body reports `encoding/json`'s message instead of V8's
`SyntaxError` text. The shape and valid bodies match (the same class as D221).

Tests: `TestProviderPayloadReplacementsMatchUpstream/google-generative-ai-*`
(`ai/provider_payload_replacements_test.go`) and
`TestGoogleAPIErrorMessage` (`ai/google_generative_ai_test.go`).

### D270

**A malformed Bedrock HTTP error body uses Go's status/body text, not the SDK's JSON parse error.**

For an invalid body the SDK surfaces V8's parse error; pier reports
`502 Bad Gateway: proxy exploded`. Other error shapes match
`ai/testdata/bedrock-errors/golden.json`:
`TestBedrockErrorsMatchPinnedSDK/gateway-text-body`.

### D271

**An empty model catalog is persisted as `[]`, and a legacy `null` is repaired on write.**

Pier once wrote `"models":null`, which pi cannot read from the shared store.
`ModelsStoreEntry.MarshalJSON` emits `[]`, refreshes keep the cached body as
upstream does, and every write repairs a legacy null (upstream round-trips it).

Tests: `TestFileModelsStoreEmptyCatalogIsArray` and
`TestFileModelsStoreWriteRepairsLegacyNullCatalog` (`coding/modelsstore_test.go`),
plus `TestRemoteCatalog404AndError` (`coding/remotecatalog_test.go`) and
`TestRemoteCatalogMissingRetainsCachedBody` (`coding/remotecatalog_parity_test.go`).

### D272

**The in-memory credential store exposes committed snapshots, not live references.**

Upstream `credential-store.ts` hands out live objects. Pier runs callbacks
outside its mutex, serialized per provider, and every callback, input and result
gets a deep snapshot, so a failed callback leaves the stored value unchanged and
reentrant reads cannot deadlock.

Tests: `TestInMemoryCredentialStoreModifyCanRead`,
`TestInMemoryCredentialStoreCallbackUsesCommittedSnapshot` and
`TestInMemoryCredentialStoreOAuthCallbackUsesSnapshot`
(`ai/authstore_reentrancy_test.go`), plus `ai/authstore_queue_test.go`.

### D273

**An unparseable cache-warming timestamp leaves the idle gap unmeasured.**

Upstream's `Date.parse` yields `NaN` and an `idleMs` of `NaN`; `int64` cannot
hold that, so pier reports zero. The miss still counts and the idle label is
still not chosen (`warm-invalid-timestamp` in
`coding/testdata/cache-stats/golden.json`).

### D274

**Null MCP resource members are normalized instead of rejected.**

For malformed `"size": null` upstream prints `(nullB)` and pier omits the detail;
for `"blob": null` upstream throws and pier saves an empty blob. The MCP
fixtures exclude both cases.

Tests: `TestResourceContentsArmByPresence`, `TestMcpToolContentMatchesUpstream`.

### D275

**MCP OAuth documents keep only members the typed model can hold.**

Upstream parsers spread the whole input; pier's structs drop unknown members,
wrongly typed fields and empty arrays. No consumer reads them, and
`mcp/oauth/testdata/parse/golden.json` excludes those cases.

### D276

**`ResourceURLFromServerURL` keeps the input's port and host case.**

The helper returns a Go URL string rather than a WHATWG serialization, but its
only consumer, `SelectResource`, compares normalized origins, so every decision
matches.

Tests: `TestOAuthResourceURLMatchesUpstream`,
`TestOAuthSelectResourceMatchesUpstream`,
`TestResourceURLKeepsDefaultPortAndHostCase`.

### D277

**A mistyped settings member falls back to its typed default.**

Upstream getters can echo a wrong-typed raw value (`"enabled": "yes"`). Pier
decodes member by member, so a mistyped member gets its typed default, masks the
global value, and stays untouched on disk.

Tests: `TestSettingsLoadMatchesUpstream` with `coding/testdata/settings-load/`.

### D278

**A malformed session header id is rejected by listing and loading alike.**

Upstream lists a file whose header id is not a string even though it cannot load
it. Pier's typed header rejects it in both; a `""` id is still accepted.

Tests: `TestSessionLoadMatchesUpstream` with `coding/testdata/session-load/`.

### D279

**Filesystem failures keep Go's error text.**

Tools report Go `os` errors (`stat /p: no such file or directory`) rather than
emulating libuv's errno text (like D269/D270). The rest of the read output
matches across a 16-case corpus.

Tests: `TestReadToolMatchesUpstreamTextPath`, `TestReadToolMissingFileError`
(`coding/read_test.go`).

### D280

**An older successful queued settings write does not clear newer dirty values.**

Upstream clears the whole modified set after any success, so an earlier save can
erase a later failed change. Pier clears only the completed snapshot's
unchanged fields.

Test: `TestSettingsRetryRetainsChangesAfterOverlappingQueuedSaveFails`.

### D281

**An over-wide editor grapheme does not recursively wrap itself.**

Upstream `wordWrapLine("界", 1)` recurses until the stack overflows. Pier
leaves an indivisible grapheme intact.

Test: `TestEditorRendersWideGraphemeInNarrowTerminal` (normal-width control and
isolated narrow render, with a child-only stack limit).

### D282

**A malformed `models-store.json` reads as empty but is never overwritten.**

Upstream throws on every operation. Pier's reads tolerate it, so the built-in
catalogs still load, while writes and deletes refuse to replace the file.

Test: `TestFileModelsStoreWriteRejectsMalformedAndNonObjectJSON`
(`coding/modelsstore_test.go`), with the read tolerance pinned by
`TestFileModelsStoreParseErrors`.

### D283

**Settings transactions lock before the first read, even for a missing file.**

Upstream `withLock` skips locking for a missing file, so two Go writers could
lose a first write. Pier locks the global file first. A missing project
directory is created only when a callback writes, then rechecked under the lock.

Tests: `TestFileSettingsStorageConcurrentFirstWrites`,
`TestSettingsProjectDirectoryCreation`.

### D284

**AI and MCP requests retain Go client hooks and the ten-redirect limit.**

Pier keeps `http.DefaultClient`'s ten-hop limit instead of fetch's twenty, and
strips credentials on an origin change for the rest of the chain, checking the
whole redirect history because net/http re-copies headers.

Tests: `TestResponsesRedirectCredentials`, `TestProviderRequestRedirectPolicy`,
`TestStreamableHTTPRedirectChainCannotRestoreCredentials`,
`TestStreamableHTTPRedirectDoesNotForwardAuthorizationAcrossPorts`,
`TestStreamableHTTPRedirectLimitRemainsTen`.

### D285

**Agent stream delivery uses producer-captured read-only partial snapshots.**

Provider and agent run concurrently in Go, so reading the live partial raced
with the next delta. `AssistantMessageEventStream.Push` captures a read-only
view, exposed by `NextSnapshot`; `Next` keeps upstream's shared-live contract.

Tests: `TestAgentOwnsProxyPartialsDuringStreaming`,
`TestAssistantStreamSnapshotDoesNotChangeLiveNext` and
`TestAssistantStreamForwardingPreservesProducerSnapshot`.

### D286

**The prompt keeps no instruction about writing files through the shell (retired).**

A former rule against writing files through the shell did not change model
behavior, so the prompt is the reference's text again.

Tests: `TestSystemPromptHasNoShellWriteRule`,
`TestSystemPromptPreambleMatchesTheReference`.

### D287

**Malformed session parent cycles terminate instead of hanging branch walks.**

Upstream `buildSessionPath` loops forever on a `parentId` cycle. Pier stops at
the first repeated id.

Test: `TestSessionParentCycleDoesNotHang`.

### D288

**A settings writer that loses its lock lease does not commit its pending write.**

Pier checks the lock directory's identity before committing, so a writer whose
stale lock was reclaimed cannot overwrite its successor. It is not an atomic
fence.

Test: `TestSettingsDisplacedWriterCannotCommit`.

### D289

**Session JSONL storage is private to the owning user on POSIX systems.**

Upstream uses umask defaults. Pier writes session files 0600 and session
directories 0700, hardens existing ones, and does not copy imported modes. A
directory reached through an explicit session path is used but not chmodded.

Tests: `TestSessionManagerPersistsFilesWithPrivateMode`,
`TestOpeningExistingSessionMakesFilePrivate`, `TestForkedSessionUsesPrivateModes`,
`TestSessionManagerUsesPrivateDirectoryMode`, `TestSessionDirectoryUsesPrivateMode`,
`TestSessionExportUsesPrivateDirectoryMode`, `TestSessionExportUsesPrivateFileMode`,
`TestImportedSessionUsesPrivateMode`, `TestPathOpenedSessionReportsDerivedDirectory`,
`TestManagedSessionReportsItsDirectory`,
`TestDerivedSessionDirKeepsParentDirectoryMode`,
and `TestDerivedForkKeepsParentDirectoryMode`.

### D290

**Rendered OSC 0/1/2/52 controls and terminal-title control characters are suppressed.**

Upstream passes OSC 52 and title changes through rendered lines. Pier strips
them (keeping OSC 8 and images) and removes control characters from titles where
v1.5.0 replaces them with spaces.

Tests: `TestApplyLineResetsStripsUnsafeOSC`,
`TestProcessTerminalSetTitleStripsControlCharacters`.

### D291

**Custom export colors are validated before HTML interpolation.**

A theme color like `#123456</style><script>` executed in upstream exports; pier
drops values its color parser rejects.

Test: `TestGenerateSessionHTMLEscapesCustomExportCSS`.

### D292/D293/D294/D295

**Files pier writes itself are private on POSIX: session HTML exports, the debug log, MCP configuration and global settings.**

All four can hold conversation or credential data, so they are written 0600
where upstream uses umask defaults. Project settings keep the default mode
because they are meant to be shared.

Tests: `TestExportHTMLWritesPrivateFiles`,
`TestWriteDebugLogFileUsesPrivateMode`, `TestAddMcpServerConfigUsesPrivateFileMode`,
`TestGlobalSettingsFileUsesPrivateMode`,
`TestProjectSettingsFileUsesNodeDefaultMode`.

### D296/D297/D298/D299/D300

**Every diagnostic and state file pier writes is private on POSIX, and so are the global agent-data directories that hold them.**

Crash logs, the TUI write log and `trust.json` are written 0600, and the global
agent directory is hardened to 0700 before use, because a private file in a
world-writable directory can still be replaced. Project `.pi` keeps its mode.

Tests: `TestMainScreenCrashLogUsesPrivateMode`,
`TestTerminalWriteLogUsesPrivateMode`, `TestCrashLogUsesPrivateMode`,
`TestTrustFileUsesPrivateMode`, `TestAuthStorageHardensExistingParentDirectory`,
`TestLoadMcpConfigHardensExistingAgentDir`,
`TestEnsurePrivateDirectoryRejectsBroadPaths`,
`TestEnsurePrivateDirectoryRejectsSymlink`.

### D301

**Custom prompt-section order must be supplied explicitly for Go maps.**

Go maps lose `Object.entries` order, so callers pass `CustomSectionOrder`, and
omitted names sort lexically.

### D302

**MCP initialization cannot resurrect a closed client.**

Upstream can mark a client connected after it closed. Pier rechecks under the
client mutex and returns `McpConnectionClosedError`.

Test: `TestClientConnectDoesNotResurrectClosedConnection`.

### D303

**Session-search regexes use Go's RE2 syntax, not JavaScript's.**

`re:` patterns compile with RE2, so lookaround and backreferences select nothing.
Everything else matched a 130-query corpus; case folding is D824.

Test: `TestSessionSearchRegexUsesRE2Syntax`.

### D304/D305/D306

**A finite JavaScript number that does not fit its Go representation saturates at the nearest bound.**

OAuth expiries, HTTP idle delays and cache-warmer TTLs are int64 in Go, so
out-of-range values saturate instead of wrapping into the opposite state. SDK
`setTimeout` delays keep Node's 32-bit clamp (D254).

Tests: `TestAnthropicTokenExpiryDoesNotWrapForLargeLifetime`,
`TestAnthropicTokenExpiryKeepsLargeNegativeLifetimeInPast`,
`TestOAuthExpiryRemainsFutureAcrossTokenParsers`,
`TestGuardIdleBodyPreservesFastTimerDelayAndSaturatesDuration`, and
`TestCacheWarmerStopsWhenTTLMillisecondsWouldOverflow`.

### D307

**Legacy helpers expose a one-shot terminal color-scheme query.**

`Renderer.QueryTerminalColorScheme` and `DetectTerminalThemeForAuto` send
`CSI ? 996 n`, which upstream lacks; no runtime caller uses them.

Tests: `TestRendererTerminalQueries` and `TestTerminalDetection`.

### D308

**Nested tool-call execution is absent; its session record is retained.**

Nested execution needs codemode or extension hosts (out of scope); the data
model and recorder are kept for session compatibility.

Tests: `TestNestedCallRecorder`, `TestNestedCallRecorderLimits`, and
`TestToolResultNestedCallsRoundTrip`.

### D309

**Programmatic structured tool output and output-schema validation are absent.**

`structuredContent`, `outputSchema` and the full-output reader serve codemode and
extension callers, which are out of scope. Text to the model is the contract.

### D310

**The positional output-accumulator constructor treats zero limits as defaults.**

`NewOutputAccumulator(maxLines, maxBytes, prefix)` treats zero as "default",
where upstream's `??` keeps an explicit zero. No first-party caller asks for
zero.

Reproducer: `TestOutputAccumulatorZeroLimitsUseGoDefaults`.

### D311

**Tool-update listeners are serialized per Go tool invocation.**

Upstream awaits update listeners together, so async ones overlap.
`toolUpdateDispatcher` delivers one invocation's updates serially, and a
parallel batch shares one emission mutex.

Reproducer: `TestToolUpdatesAreSerializedInCallOrder`.

### D312

**Listener subscription changes take effect on the next Go event.**

Upstream iterates live `Set`s; Go snapshots listeners under the lock and calls
them after unlocking, in the agent and in MCP client and transport events.

Reproducers: `TestAgentUnsubscribeDuringDispatchUsesListenerSnapshot`,
`TestClientNotificationUnsubscribeDuringDispatchUsesSnapshot`,
`TestTransportMessageUnsubscribeDuringDispatchUsesSnapshot`.

### D313

**Context token totals follow JavaScript Number precision within Go's int range.**

Sums go through `float64` like JS Numbers and saturate at `int` bounds.

Reproducers: `TestCalculateContextTokensUsesJSNumberRounding`,
`TestEstimateContextTokensUsesJSNumberAddition`, and
`TestCalculateContextTokensSaturatesBeyondGoInt`.

### D315

**Read and ls cancellation cannot interrupt synchronous filesystem calls.**

Go filesystem calls cannot be aborted, so read and ls check cancellation at each
boundary and before returning; a blocked call is still waited for.

Reproducers: `TestReadToolReturnsAbortWhenCanceledDuringMimeSniff`,
`TestLsToolAbortsWhenCanceledDuringFilesystemWork`.

### D316

**Interactive session sharing and bug reporting are not ported.**

`/share`, `/bug` and the `sessionShareDestination` setting are absent; HTML
export remains.

### D317

**Superseded by D364: tool validation now ports pi-schema.**

`TestValidateToolArgumentsEnforcesPattern` and the pi-schema corpus cover the
replacement.

### D318

**BuildInitialPrompt preserves the caller's message slice.**

Upstream shifts the input in place; Go returns `InitialPrompt.Rest`.

Reproducer: `TestBuildInitialPromptDoesNotMutateMessages`.

### D319

**Context estimates use -1 for a missing usage index.**

`LastUsageIndex` is an `int`, so upstream's `null` is `-1`.

Reproducer: `TestEstimateContextTokensMatchesUpstream`.

### D320

**Diagnostic error names use Go types when no explicit name is available.**

Go errors have no `Error.name`, so `ExtractDiagnosticError` uses a `Namer` or
the dynamic type. `FormatThrownValue` uses the same chosen name when the
error's message is empty, as `error.message || error.name` does upstream.

Reproducer: `TestDiagnosticErrorUsesGoTypeNameWithoutNamer`,
`TestDiagnosticErrorWithEmptyMessageUsesNamerForMessage`.

### D321

**The shared Go session constructor also applies CLI scoped-model seeding.**

`CreateAgentSession` folds in `main.ts`'s scoped-model seeding, so a direct SDK
call with a scope may pick a model where upstream's would not.

Reproducer: `TestScopedModelsSeedTheModel`.

### D323

**A failed post-compaction prompt restores every queued message exactly once.**

Upstream's microtask ordering can leave later messages both queued and
restored. Pier restores each once.

Test: `TestCompactionQueueFailureDoesNotDuplicateQueuedMessages`.

### D324

**OAuth discovery normalizes path dot segments and keeps every candidate on the
issuer's origin.**

`parseWHATWGURL` removes dot segments as WHATWG does. Unlike the reference, an
issuer path beginning `//` never sends a candidate to another host.

Tests: `TestDiscoverAuthorizationServerMetadataNormalizesDotSegments`,
`TestBuildAuthorizationServerDiscoveryUrlsNormalizesDotSegments`,
`TestSelectResourceComparesNormalizedPaths`.

### D325

**Streaming JSON previews stop at the Go JSON decoder's nesting limit.**

Past 10,000 levels the streaming preview returns `{}`, matching the final
decoder's limit; a depth-250,000 argument had taken 15.7 s.

Test: `TestParseStreamingJSONRejectsExcessiveNesting`.

### D326/D327/D328

**A token expiry or refresh threshold saturates at its Go int64 unit instead of wrapping across zero.**

Federation and MCP OAuth deadlines are int64, so out-of-range values saturate,
keeping past and future apart and forcing refresh on overflow.

Tests: `TestFederationTokenCacheLargeExpiryStaysCached`,
`TestFederationTokenCacheLargeRefreshBackoffDoesNotReuseExpiredToken`, and
`TestMcpOAuthProviderSaturatesLargeTokenExpiry`.

### D329

**Remote-catalog freshness compares against a cutoff to avoid elapsed-time overflow.**

`checkedAt > now - interval` replaces `now - checkedAt`, which could wrap.

Test: `TestRemoteCatalogMinimumCheckedAtTriggersRefresh`.

### D330

**Positive MCP server timeouts remain active across int64 conversion bounds.**

Conversion clamps tiny values to 1 ms and saturates large ones; a non-finite
product passes zero, keeping upstream's no-timer behavior.

Test: `TestMcpServerTimeoutMsClampsConfiguredSeconds`.

### D331

**Codex error reset estimates avoid int64 timestamp multiplication overflow.**

The reset is computed with upstream's float `Math.round` formula, accepting a
fractional `resets_at`.

Tests: `TestParseCodexErrorResponseLargeResetTimestampDoesNotWrap`,
`TestParseCodexErrorResponseFractionalResetTimestamp`.

### D332

**Finite far-future OAuth device-code seconds saturate at the Go `int` bound.**

`jsnum.ToInt` saturates instead of wrapping a huge `expires_in` negative.

Test: `TestParseXaiDeviceCodeSaturatesLargeFiniteExpiry`.

### D333

**Mistral cached prompt tokens clamp before int64 conversion.**

The cached count is clamped to the prompt-token count before conversion.

Test: `TestMistralStreamClampsLargeCachedTokenUsage`.

### D334/D335/D336/D337/D338

**A finite catalog or settings number that does not fit its Go representation saturates at the nearest bound.**

Radius config limits, idle timeouts, models.json lifetimes and limits, and the
wheel setting are Go integers, so out-of-range values saturate instead of
wrapping negative.

Tests: `TestRadiusGatewayConfigSaturatesLargeNumericFields`,
`TestHTTPIdleTimeoutUsesJavaScriptNumberParsing`,
`TestModelsJSONSaturatesLargePromptCacheAndCostNumbers`,
`TestModelsJSONSaturatesLargeContextAndMaxTokenLimits`, and
`TestSettingsFullscreenWheelScrollLines`.

### D339

**Skill-tree scanning uses a fixed pool rather than one goroutine per directory.**

Upstream scans synchronously; pier reads directories with four workers and
replays depth-first in name order, as libuv's sorted `scandir` does.

Tests: `TestLoadSkillsFromDirBoundsWorkerGoroutines`,
`TestLoadSkillsFromDirVisitsEntriesInNameOrder`,
`TestLoadSkillsFromDirSortsEntriesByName`.

### D340

**Goal cards resolve an unknown phase to a neutral color instead of panicking.**

`Theme.Fg` panics on unknown names, so unknown persisted phases render `muted`.

Tests: `TestGoalEntryRendererRendersUnknownPhase`,
`TestSetGoalResultRendersUnknownPhase`.

### D341

**Successful remote JSON bodies are capped before they are buffered.**

Upstream reads untrusted classifier, MCP and OAuth bodies without a cap. Pier
reads through `internal/boundedio`: 1 MiB for documents, 8 MiB for image
responses, 16 MiB for catalogs and JSON-RPC.

Tests: `TestOpenAIDecisionsRejectsOversizedResponseBody`,
`TestTypeSafeSystemOneRejectsOversizedResponseBody`,
`TestPersonalizeOpenRouterCatalogRejectsOversizedResponseBody`,
`TestVertexMetadataTokenRejectsOversizedResponseBody`,
`TestVertexADCTokenResponseOverTheLimitIsAProtocolError`,
`TestVertexADCTokenResponseCutOffSurfacesTheReadError`,
`TestStreamableHTTPRejectsOversizedJSONResponse`,
`TestDiscoverProtectedResourceMetadataRejectsOversizedBody`,
`TestExchangeAuthorizationCodeRejectsOversizedBody`,
`TestRegisterClientRejectsOversizedBody`,
`TestOAuthDocumentOverTheCapIsAProtocolError`,
`TestOAuthDocumentCutOffSurfacesTheReadError`,
`TestRemoteCatalogRejectsOversizedBody`,
`TestRadiusGatewayConfigOverTheCapIsAProtocolError`,
`TestOpenRouterImagesResponseOverTheCapIsAProtocolError`.

### D342

**Model, provider, and MCP text is stripped of terminal controls before it is
rendered.**

Upstream renders model and provider text as is, so `ESC[2J` clears the screen.
`tui.SanitizeUntrustedText` strips escapes and C0 controls from assistant text,
errors, tool-call fields, session previews, goal text, catalog display names and
skill invocation blocks. Print-mode stdout stays verbatim.

Tests: `TestAssistantTextCannotEmitTerminalControls`,
`TestAssistantThinkingCannotEmitTerminalControls`,
`TestAssistantErrorMessageCannotEmitTerminalControls`,
`TestChatErrorCannotEmitTerminalControls`,
`TestStatusCannotEmitTerminalControls`,
`TestToolCallArgumentsCannotEmitTerminalControls`,
`TestToolNameCannotEmitTerminalControls`,
`TestTreeToolCallPreviewCannotEmitTerminalControls`,
`TestTreeEntryTextCannotEmitTerminalControls`,
`TestSessionSummaryCannotEmitTerminalControls`,
`TestGoalCardCannotEmitTerminalControls`,
`TestModelSelectorCatalogFieldsCannotEmitTerminalControls`,
`TestScopedModelSelectorCatalogFieldsCannotEmitTerminalControls`,
`TestFooterCatalogIDCannotEmitTerminalControls`,
`TestSelectorSessionTextCannotEmitTerminalControls`,
`TestSkillInvocationCannotEmitTerminalControls`,
`TestSessionInfoPanelCannotEmitTerminalControls`,
`TestSessionSelectorStatusCannotEmitTerminalControls`,
`TestSettingsSelectorModelLabelsCannotEmitTerminalControls`.

### D343

**ctrl+o expands the visible window synchronously and catches up off-screen.**

Upstream `setToolsExpanded` rebuilds every card before the next paint (137 ms for
600 bash cards). Pier expands the last 8 cards at once and the rest 8 per loop
beat, the same as the ctrl+t sweep. A transcript replacement resets pending
sweeps through `QueueController.ResetSweeps`.

Tests: `TestSetToolsExpandedRebuildsOnlyTheVisibleWindow`,
`TestMaterializeToolChunkExpandsEveryDeferredCard`,
`TestMaterializeToolChunkIsBounded`,
`TestSetToolsExpandedRestartsPendingSweep`,
`TestSetToolsExpandedReportsStatusImmediately`,
`TestSetToolsExpandedNoOpKeepsDeferredWork`,
`TestToolCardExpansionReachesDeferredCards`,
`TestChatResetStopsBothSweeps`,
`TestWiringChatResetDropsPendingSweeps`.

### D344

**Goal prompt wrappers neutralize closing tags in the text they wrap.**

An objective containing `</untrusted_objective>` could close its wrapper and
read as harness text. `escapeGoalText` rewrites `</` to `&lt;/` in the goal
prompts; stored entries are unchanged.

Test: `TestGoalPromptWrappersCannotBeClosedByTheirContent`.

### D345

**Summarization prompts keep message data inside their tagged blocks.**

Upstream interpolates the conversation and previous summary unescaped, so
`</conversation>` in content escapes the block. Pier rewrites `</` through
`escapePromptDelimiters` in both summarizers.

Tests: `TestConversationSummaryPromptCannotBeClosedByItsContent`,
`TestSerializeConversationMatchesUpstream`.

### D346

**Stored summaries are escaped when they are re-injected as context.**

A summary containing `</summary>` would close its wrapper on every later
request; `convertToLlm` escapes it. Stored bytes are unchanged.

Test: `TestSummaryContextCannotCloseItsWrapper`.

### D347

**Session status reads reuse a projection cache.**

Upstream recomputes context usage per call, which cost 9.6 ms per paint at 40k
entries in Go. `SessionManager` caches the window, its estimate and the latest
compaction per `(leaf, entry count)` (416 ns).

Tests: `TestProjectedWindowIsCachedPerVersion`,
`TestLatestCompactionIsCachedPerVersion`, `BenchmarkGetContextUsage`,
`BenchmarkProjectedEntries`, `BenchmarkLatestCompaction`.

### D348

**Ignored single-character illegal runs are batched without changing token output.**

highlight.js appends each ignored illegal one at a time, which cost 20 ms on 8 KiB
of `0x` in Go. `ignoredIllegalBatch` coalesces runs into one slice (1.27 ms,
against Node's 1.92 ms) with identical tokens.

Tests: `TestLongInvalidJSONNumberAllocationBudget`,
`TestLongInvalidJSONNumberMatchesReference`,
`TestIgnoredIllegalScannerMatchesReference`,
`TestIgnoredIllegalBatchPreservesBuiltinScanner`,
`TestIgnoredIllegalBatchPreservesIterationBudget`, `FuzzIgnoredIllegalBatch`,
`BenchmarkIgnoredIllegalScanner`.

### D349

**Word diffs trim like JavaScript and tokenize without per-token regexes.**

jsdiff's `word.js` trims JavaScript `\s`; Go's `TrimSpace` differed on U+FEFF.
The port uses `tui.IsWhitespaceRune` and a rune scanner (6.3 ms to 0.6 ms;
jsdiff takes 0.95 ms).

Tests: `TestDiffWordTokenizerAllocationBudget`, `FuzzWordTokenizeRoundTrip`,
`BenchmarkDiffWordsLarge`.

### D350

**JSON canonicalization scans bytes instead of decoder tokens.**

`ai.MarshalJSON` canonicalizes with a byte scanner instead of
`json.Decoder.Token`, emits simple values directly, and copies already-canonical
input without reparsing. A realistic 500-message body takes 1.4–1.9 ms against
Node's 0.22 ms, accepted as within the 10x target. Invalid input falls back to
the decoder for its diagnostics.

Tests: `TestCanonicalizeMatchesReference`, `FuzzCanonicalizeMatchesReference`,
`TestCanonicalizeRejectsExcessiveNesting`, `BenchmarkCanonicalizeLargeJSON`,
`BenchmarkMarshalConversation`, `BenchmarkCanonicalizeNormalizedJSON`,
`BenchmarkMarshalConversationRealistic`.

### D351

**A rejected-candidate run stops the dispatch scan after a fixed budget.**

highlight.js rejects a long unmatched run in one pass; the port's per-byte
retries were quadratic (13.7 s at 32 KiB). After 256 regexp-settled rejections
the engine returns no match, so no rule matches after such a run, though
keywords still do. Since D523 the exact walk settles most rejections without
counting them.

Tests: `TestRejectedCandidateRunStopsAtBudget`, `BenchmarkHighlightRejectedRun`.

### D352

**The Responses input array is assembled canonically instead of re-marshaled per item.**

`orderedMap` emits canonical bytes directly, and `convertResponsesMessages`
builds the array once (550 ms to 82 ms on 40k messages).

Tests: `TestConvertResponsesMessagesOutputIsCanonical`,
`BenchmarkConvertResponsesMessages`.

### D353

**Streamed tool arguments render a large preview at most once a frame.**

`ai/streaming_json.go` ports the incremental parser and writes canonical bytes
to an append-only buffer. Previews over 1 KiB refresh at most every 16 ms where
upstream uses copy credit, and a pause triggers an empty-delta refresh so held
bytes still show. A strict final object skips the full parse (100 KiB: 0.81 ms
against the reference's 1.2 ms).

Tests: `TestStreamingArgumentsPreviewIsThrottled`,
`TestStreamingArgumentsSmallCallUpdatesEveryDelta`,
`TestStreamingArgumentsFinishMatchesFullParse`, `FuzzStreamingArguments`,
`TestStreamingJSONUpstreamCases`,
`TestStreamingJSONOutOfOrderKeysMatchReference`,
`TestStreamingArgumentsDescendingIndexKeysStayLinear`,
`TestProxyToolArgumentsPreviewIsThrottled`,
`TestStreamingArgumentsPauseRefreshesThrottledPreview`,
`TestStreamingArgumentsPauseRefreshWaitsForUndeliveredText`,
`TestEventStreamNextWithinNeverLosesAnEvent`,
`BenchmarkStreamingArgumentsLarge`, `BenchmarkStreamingArgumentsKeyShapes`.

### D354

**Streaming markdown reuses its block-cache arrays.**

The block cache's slices grow amortized and only the tail is rewritten (2,000
appends: 682 ms to 163 ms).

Tests: `TestMarkdownStreamRenderReusesCacheSlices`,
`BenchmarkMarkdownStreamAppendLong`.

### D355

**Bedrock text and reasoning stream through builders.**

V8 ropes make `text += delta` cheap; in Go it copied the prefix per delta, so
blocks use `strings.Builder` (100 KiB: 65 ms to 0.46 ms).

Test: `BenchmarkBedrockTextStream`.

### D356

**A markdown transform does not disable incremental lexing.**

`canReuseLex` rejected every transformed source; the prefix check now decides,
as upstream's token cache does (1,000 appends: 2.47 s to 40 ms).

Tests: `TestMarkdownTransformStreamingReusesStablePrefix`,
`TestMarkdownTransformStreamingMatchesFreshRender`,
`FuzzMarkdownTransformIncrementalMatchesFull`,
`BenchmarkMarkdownStreamAppendTransform`.

### D357

**Streaming assistant text caches its clean sanitization prefix.**

D342's sanitizer rescanned the whole message per delta; `StreamingSanitizer`
reuses a clean prefix (100 KiB stream: 226 ms to 9.2 ms).

Tests: `TestStreamingSanitizerMatchesFullSanitize`,
`FuzzStreamingSanitizerMatchesFull`, `BenchmarkAssistantStream100KB`.

### D358

**A single thinking block skips the join copy.**

`joinThinkingBlocks` returns a lone block as is, as JS `join` does.

Tests: `TestJoinThinkingBlocksSingleBlockDoesNotCopy`,
`BenchmarkAssistantThinking100KB`.

### D359

**Canonicalization rejects trailing non-whitespace.**

Like `JSON.parse`, the scanner and its fallback reject text after the value.

Test: `TestCanonicalizeRejectsTrailingText`.

### D360

**Ordered JSON object decoding rejects trailing data.**

`decodeOrderedJSONFields` requires EOF after the closing brace.

Test: `TestDecodeOrderedJSONFieldsRejectsTrailing`.

### D361

**Tool-argument updates skip unchanged raw bytes.**

`UpdateArgs` returns early when the raw arguments are identical (1 MiB x100:
6.5 s to 86 ms).

Tests: `TestUpdateArgsSkipsUnchangedRawMessage`, `BenchmarkToolArgsRepeat`.

### D362

**Assistant streaming reuses its block-component map.**

Two maps alternate instead of a new map per update.

Tests: `TestAssistantBlockComponentMapsAreReused`,
`BenchmarkAssistantStream100KB`, `BenchmarkAssistantThinking100KB`.

### D363

**Each lone low-surrogate escape becomes its own replacement character.**

Only `D800–DBFF` may start a pair, so two lone low surrogates become two U+FFFD
(D253).

Tests: `TestMarshalJSONReplacesLoneSurrogateEscapes`,
`TestParseToolCallArgumentsMatchesReference`.

### D364

**Tool validation ports pi-schema.**

v1.5.2 `validation.ts` and `packages/schema` are ported: ref resolution, the
three coercion passes, unevaluated annotations, every format, and pi-schema
messages (146-probe corpus). RE2 cannot express lookbehind or backreferences, so
such patterns are unconstrained; full `$dynamicRef` scope is not ported.

Tests: `TestValidateToolArgumentsPiSchemaCorpus`,
`TestValidateToolArgumentsLeavesRE2UnsupportedPatternsUnconstrained`,
`TestValidateToolArgumentsCompilesPiSchema`.

### D365

**The v1.5.0 model catalog includes GPT-6.1 Terra.**

The catalog was regenerated from v1.5.0 `catalog/generate.ts`, adding Terra.

Tests: `TestCatalogIncludesGPT61Terra`,
`TestImageCatalogCarriesTheV150Refresh`.

### D366/D367

**Provider usage arithmetic saturates at the int64 boundary, Mistral included.**

Every usage parser adds and subtracts in float space like JS Numbers and
saturates outside int64 instead of wrapping (extends D313/D334).

Tests: `TestMistralStreamSaturatesFiniteUsageBeyondInt64`,
`TestParseChunkUsageDoesNotWrapHugeCacheOrTotalCounts`,
`TestOpenRouterImagesUsageSaturatesHugeFiniteCounts`,
`TestClassifierUsageSaturatesHugeFiniteCounts`, plus
`ai/provider_usage_arithmetic_test.go`.

### D368/D369

**A token total saturates at the int64 bounds instead of wrapping negative.**

Goal round totals, session usage folds and their displays saturate at MaxInt64,
so a wrapped total cannot bypass a goal budget or drop a cost bucket.

Tests: `TestGoalRoundUsageDoesNotOverflowBeforeBudgetCheck`,
`TestGoalMachineDoesNotWrapCumulativeRoundUsage`,
`TestFoldGoalDoesNotWrapCumulativeRoundUsage`,
`TestSessionStatsDoNotWrapPositiveUsage`,
`TestUsageCostBreakdownDoesNotDropHugeTokenBuckets`,
`TestSessionInfoSaturatesHugeTokenColumns`,
`TestCompactionCostNoticeSaturatesHugeUsage`.

### D370

**Cache-miss intermediates use Number arithmetic, with bounded public counters.**

`cache-stats.ts` intermediates use float64; public int64 counters saturate, and
cost uses the unbounded miss.

Tests: `TestCacheMissDoesNotLoseHugePositivePromptUsage`,
`TestCacheMissKeepsPaidRateWhenTokenSumExceedsInt64`,
`TestCacheMissRemembersHugePositiveCacheActivity` and
`TestCacheWasteDoesNotWrapPositiveMissTotals`.

### D371

**Failed manual imports clean up only their own incomplete copy.**

Go's private-mode copy (D289) can fail after creating the destination, so it
removes only the file it created.

Reproducer: `TestImportCopyFailureDoesNotLeaveAPartialSession`.

### D372

**Renaming the active session reuses its live manager and leaf chain.**

Upstream opens a second manager, which in pier would read a stale leaf while
writes are queued. Renaming the active session appends through its manager, and
the selector drains queued writes before refreshing.

Tests: `TestRenamingCurrentSessionKeepsItsLatestLeaf`,
`TestRenamingAnotherSessionStillWrites`,
`TestSessionSelectorRefreshWaitsForQueuedRename`.

### D373

**Crash diagnostics cover worker goroutines and unnamed builds.**

The owner loop records the panic stack, `offloop.Queue` reports worker panics
before re-raising, unstamped builds record the VCS revision, and
`GOTRACEBACK=all` is set.

Tests: `TestAppRunConvertsAPanicIntoAnUncaughtCrash`,
`TestQueueReportsWorkerPanicBeforeDying`,
`TestQueueSurvivesAPanickingReporter`,
`TestCrashRecordIdentifiesTheBuild`.

### D374

**A git-describe build compares against its base tag, not as a semver prerelease.**

`v0.0.44-34-g<hash>[-dirty]` compares as `v0.0.44`, so an ahead checkout is not
offered its own older release.

Tests: `TestGitDescribeBuildIsNotOlderThanItsBaseTag`,
`TestDirtyTaggedBuildDoesNotOfferItsOwnRelease` (v1.5.0 `f9a26365`).

### D375

**A render walk retains its admitted child-line cache across reentrant invalidation.**

A rejected D204 preparation marks the chat dirty during its own Render, and the
next cached row indexed the cleared cache and panicked. Container keeps the
frame's cached slice. This was the root cause of an `index out of range [364]`
crash record.

Tests: `TestStreamingMarkdownBackpressureKeepsCachedFollowingRows`,
`TestContainerKeepsCachedRowsWhenChildRequestsRetry`,
`TestContainerKeepsCachedRowsDeepInALongTranscript`.

### D376

**Config-command timeout also bounds inherited output-pipe waits.**

After the 10 s timeout, Go's `Output` waited for EOF from a surviving child, so
the cancellation hook sets a minimal `Cmd.WaitDelay`. Normal commands still
drain fully.

Reproducers: `TestConfigCommandTimeoutDoesNotWaitForDescendantPipeEOF`,
`TestConfiguredShellTimeoutDoesNotWaitForDescendantPipeEOF`.

### D377

**Pier's palette meets measured contrast floors.**

`themes/{dark,light}.json` are tuned so text clears 4.5:1 on the page and every
fill, dim tokens 3:1, and fills 1.2:1 from the page. Upstream tests no contrast.

Tests: `TestBuiltinThemesMeetContrastTargets`,
`TestPierThemeFilledBackgroundsDiffer`.

### D378

**`/tail` starts a new session from the live context.**

Upstream has no such command. `/tail` writes a new session with exactly the
projected compaction window, re-chaining parents and prepending model and
thinking entries when needed, so the context and estimate are identical.

Tests: `TestTailSessionKeepsTheLiveContext`,
`TestTailSessionKeepsTheLiveContextOnAReopenedSession`,
`TestTailSessionWithoutCompactionCopiesTheBranch`,
`TestTailCommandStartsFromTheLiveContext`,
`TestTailCommandNeedsAPersistedSession`.

### D379

**Summary file lists are capped.**

Upstream's inherited file lists only grow (2,688 paths, 83% of one summary).
Pier keeps the 100 most recently touched paths per list with a `+N more` marker,
in the text and in persisted `details`; lists under the cap are unchanged.

Tests: `TestSummaryFileListsCapToTheMostRecentPaths`,
`TestSummaryFileListsPreferTheCurrentWindow`,
`TestSummaryFileListsSmallInputMatchesUpstreamFormatting`,
`TestSummaryFileListsReportOmittedCounts`,
`TestSummaryFileListsAtTheCapMatchUpstream`, and
`TestCompactSummaryCapsTheFileLists`.

### D380

**Skill frontmatter parses a YAML subset, including block scalars.**

Instead of the `yaml` package, pier parses the subset Agent Skills uses, with
plain continuations, block scalars, and scalar anchors, aliases and explicit
tags matching generated cases. Nested collections are skipped, an unresolved
alias rejects the file, and invalid YAML reports "description is required".

Tests: `TestParseFrontmatterBlockScalars`,
`TestParseFrontmatterBlockScalarKeepsStringTypes`,
`TestLoadSkillWithBlockScalarDescription`,
`TestParseFrontmatterBlockScalarsMatchUpstream`,
`TestParseFrontmatterResolvesScalarAnchorsAliasesAndTags`, and
`TestFrontmatterFoldsAPlainScalarContinuation`.

### D381

**CLI diagnostic color follows the pinned chalk's supports-color decision.**

`coding/clicolor.go` ports supports-color's decision from stdout, including
`FORCE_COLOR`, `TERM` and CI, and chalk's close codes. The pinned version
ignores `NO_COLOR`, so pier does too.

Tests: `TestResolveCLIColorsMatchesTheReference`,
`TestDiagnosticColorFollowsColorSupport` and
`TestFormatCLIDiagnosticDropsColorWhenDisabled`.

### D382

**A fresh session's agent differs in what it holds: tools, model placeholder and
compaction order.**

Pier installs the tool declaration at construction so `GetActiveToolNames`
answers before a prompt; an untouched session reports `messageCount: 1` over RPC
where upstream reports 0. Pier treats the `unknown` placeholder model as absent,
so `compact` reports "No model selected" ([Stdio RPC](ARCHITECTURE.md#stdio-rpc)).

Test: `TestRPCFreshSessionHoldsTheToolDeclaration`.

### D383

**Print and JSON mode emit each streaming event with the state it had when it
was produced.**

Upstream serializes a shared live partial, so earlier events show later state.
Pier's Push-time snapshots (D285) show each event as produced; final events and
persisted entries match.

Tests: `TestAssistantStreamSnapshotDoesNotChangeLiveNext`,
`TestAssistantStreamForwardingPreservesProducerSnapshot`.

### D384

**An MCP provider token that cannot be resolved is reported, not silently
omitted.**

Upstream swallows the error and the server answers 401; `providerTokenForMCP`
surfaces the resolution error instead.

Test: `TestProviderTokenForMCP`.

### D385

**A goal's user follow-ups wait for its final answer.**

The extension lets queued user messages interleave with goal rounds. Pier holds
user follow-ups while the goal pursues (`agent.AgentOptions.DeferFollowUp`) and
releases them one at a time after its final answer. A release checks the
disposed flag under the run lock.

Tests: `TestDrainDeferringSkipsHeldMessages`, `TestDeferredFollowUpSurvivesTheRun`,
`TestDrainDeferringClearsConsumedSlots`,
`TestGoalHoldsFollowUpsUntilItsFinalAnswer`,
`TestGoalReleasedFollowUpsRunWithoutAHost`,
`TestGoalReleaseSkipsDisposedSession`,
`TestGoalReleaseDuringDisposeCleanupSkipsTheRun`,
`TestGoalReleaseRacingDisposeLeavesNoUnabortableRun`,
`TestGoalReleasedFollowUpsAreDeliveredOneAtATime`,
`TestQueuedFollowUpsAreDeliveredOneAtATimeWithoutAGoal`,
`TestQueuedFollowUpsFollowTheAllMode`.

### D386

**HTML export substitutes template placeholders literally.**

Upstream's `String.replace` expands `$&` and `$$` in the bundles, corrupting the
highlighter and footer; `strings.Replace` keeps the bytes.

Test: `TestExportSessionToHTML`.

### D387

**The trust store round-trips every value and sorts keys like JavaScript.**

Pier dropped `null` tombstones and sorted by bytes; it now keeps them and sorts
with `compareUTF16`, as `writeTrustFile` does.

Test: `TestProjectTrustStoreWriteMatchesReference`.

### D388

**Persisted JSON writers keep `JSON.parse` key order.**

The `settings.json`, `mcp.json` and `models-store.json` writers order keys with
`jsnum.ObjectKeyOrder`, putting array-index keys first as JS does.

Test: `TestPersistedJSONWritersUseJavaScriptKeyOrder`.

### D389

**`CanonicalizePath` returns an absolute path like `realpathSync`.**

It resolves through `filepath.Abs` before `EvalSymlinks`, so relative inputs
compare equal to their absolute form.

Test: `TestCanonicalizePathMatchesRealpathOnRelativeInput`.

### D390

**`auth check` sees `models.json` providers, like the reference.**

The check runtime no longer disables `models.json`, so it agrees with
`print-api-key`.

Test: `TestAuthCheckSeesModelsJSONProviders`.

### D391

**Spawned test children inherit the isolated agent directory.**

A test invariant, not a reference difference: `cmd` child-process tests built a
clean environment that dropped `PI_CODING_AGENT_DIR`, so children scanned the
real agent directory and timed out under load. `childAgentEnv` in
`cmd/helpers_test.go` passes it through.

Test: `TestChildProcessesUseTheIsolatedAgentDir`.

### D392

**The session directory honors the environment variable and the setting.**

Pier read only `--session-dir`. `resolveSessionDirectory` applies v1.5.0
`main.ts`'s precedence: flag, then `$PI_CODING_AGENT_SESSION_DIR`, then the
`sessionDir` setting.

Tests: `TestResolveSessionDirectoryMatchesTheReferencePrecedence`,
`TestResumeSessionIDUsesTheConfiguredSessionDir` and
`TestFreshSessionUsesTheConfiguredSessionDir`.

### D394

**An unset `defaultTools` layer keeps the inherited list.**

`mergeDefaultTools` returns `base` when the override is unset, as v1.5.0 does;
pier had dropped the global list.

Test: `TestMergeDefaultToolsKeepsTheBaseWhenTheOverrideIsUnset`.

### D395

**Session statistics tolerate an assistant message without a complete usage.**

Upstream `getSessionStats` throws on a missing, null or partial usage. Pier reads
those as zeros, so a damaged transcript still reports its counts.

Test: `TestSessionStatsToleratesAnIncompleteAssistantUsage`.

### D396

**MCP tool frames preview results like the reference.**

`agent.AgentTool` has no renderers, so MCP calls fell back to pretty JSON and
full output. `coding/interactive/toolrenderer_mcp.go` ports
`createMcpToolRenderers`, with argument pairs in `Object.entries` order (header
per D397).

Tests: `TestMcpToolCallShowsEveryArgument`,
`TestMcpToolResultFramesLimitVisualLines`,
`TestMcpToolFramesReachTheTranscript`.

### D397

**An MCP call frame shows every argument, uncut, and never reflows when it expands.**

Upstream cuts the collapsed pairs at 100 units and reflows them on expand,
moving the row under the pointer. Pier shows every pair uncut in both states,
like a shell command. The result preview keeps the last five rows with the hint
on top, and both states wrap at the render width.

Tests: `TestMcpToolCallShowsEveryArgument`, `TestMcpToolRenderUpstreamParity`,
`TestMcpCallFrameUsesTheServerToolLabelFromARegisteredTool`,
`TestMcpResultExpansionKeepsThePreviewInPlace`,
`TestMcpResultPreviewHintCountsVisualLines`,
`TestMcpToolHintTruncatesToTheFrameWidth`,
`TestMcpResultPreviewWrapsAtTheRenderWidth`.

### D398

**A paragraph whose second character opens display math stays whole.**

marked runs the `latexBlock` start hook on `src.slice(1)`, so `a $$ b` splits
after `a`, and a later display-math line rejoins earlier paragraphs. Pier ports
only the line-start case, keeping paragraphs independent of later source.

Test: `TestMarkdownKeepsAParagraphWhoseSecondCharacterOpensMath`.

### D399

**Han, kana and Southeast Asian runs stay one word.**

Word segmentation implements ICU's UAX #29 rules from a generated Unicode 17
table, matching `Intl.Segmenter` on 55,000 strings, but not ICU's dictionary
engines, so such runs are one word.

Test: `TestWordSegmentsKeepDictionaryRunsWhole`.

### D400

**A fractional read offset still reports an oversized first line.**

Upstream `read.ts` indexes `allLines[2.5]` and throws; pier sizes the line it
sliced and returns the `sed -n` hint.

Test: `TestReadToolFractionalOffsetReportsOversizedLine`.

### D401

**Vertex Gemini 2.5 Flash-Lite uses the Flash-Lite thinking budgets.**

Upstream `google-vertex.ts` lacks the Flash-Lite branch and sends 128 tokens,
below Google's minimum; pier shares the Generative AI table (512).

Test: `TestVertexFlashLiteMinimalBudgetUsesFlashLiteTable`.

### D402

**The working indicator shows elapsed time and tokens, and the transcript notes what a run used.**

A project addition: the working period runs from the first `agent_start` to
`agent_settled`, spanning retries, goal rounds and released follow-ups
(`SessionEvent.FollowUpsPending`). The indicator shows
`Working (1m 5s · ↑48k ↓3.2k)`, and settling adds a display-only line (D416).
Replacing the session discards the period.

Tests: `TestWorkingIndicatorShowsElapsedAndTranscriptNotesTheRun`,
`TestWorkingPeriodSpansGoalRounds`, `TestWorkingPeriodSpansTheReleasedFollowUpRun`,
`TestWorkingElapsedLabelFormats`, `TestLoaderElapsedLabelTicksEachSecond`,
`TestSessionSwitchDiscardsTheOldWorkingPeriod`,
`TestGoalSettleReportsThePendingFollowUpRun`.

### D403

**A collapsed thinking block shows how long it has been thinking, then how long it thought.**

A project addition: collapsed thinking shows `Thinking... (12s)` while
streaming and `Thought for 12.3s` after. It is display-only, so replayed
messages show the plain label.

Tests: `TestCollapsedThinkingShowsHowLongItThought`,
`TestCollapsedThinkingTimesEachRun`,
`TestCollapsedThinkingTicksThroughTheRenderer`.

### D404

**RPC rejects a queue mode or thinking level it cannot honor.**

Upstream stores any value, including a missing one. Pier rejects invalid or
omitted modes and levels and leaves state unchanged.

Test: `TestRPCRejectsModesAndThinkingLevelsItCannotHonor`,
`TestRPCRejectsAnOmittedThinkingLevel`.

### D405

**The compaction spinner shows a ticking "Compacting" or "Auto-compacting"
label.**

Upstream's three sentences and cancel hint become `Compacting (12s)` or
`Auto-compacting (12s)` with D402's clock; escape still aborts.

Test: `TestCompactionIndicatorShowsOneTickingLabel`.

### D406

**A live compaction notice reports how long the run took.**

The notice reads `Compaction: 6m 18s · 2.0k tokens billed`; replayed notices
keep the reference text.

Tests: `TestTranscriptNotices`, `TestEventDispatcherCompaction`.

### D407

**A shell call without a timeout stops after 600 seconds.**

Upstream sets no default, so a pager or server blocks the turn. Pier applies 600
s through upstream's timeout path and says so in the schema and message. The
timeout is validated before spawning; `!` commands are unaffected.

Tests: `TestBashDefaultTimeoutEndsAHungCommand`,
`TestBuiltinToolSchemasMatchUpstream`, `TestBashRejectedTimeoutDoesNotSpawn`,
`TestBashTimeoutValidationPrecedesOtherInputChecks`.

### D408

**An inline image's declared canvas is bounded before a decoder allocates it.**

Go decoders allocate the declared canvas up front, and a failed allocation is
fatal (a 74-byte PNG killed the agent). `decodeInlineImage` refuses canvases
over 100 megapixels with upstream's omission message.

Tests: `TestProcessImageRejectsAnOversizeImageCanvas`,
`TestDecodeInlineImageKeepsNormalImages`.

### D409

**Image base64 is decoded the way `Buffer.from(data, "base64")` does.**

`StdEncoding` rejected unpadded and URL-safe payloads, which then skipped the
inline size limits. `DecodeImageBase64` ports Node's lenient rules for every
image path.

Tests: `TestDecodeImageBase64MatchesNode`,
`TestToolResultImagesNormalizeUnpaddedAndURLSafeBase64`.

### D410

**The footer's git watcher polls the reftable table list too.**

The D75-style poll watched only `HEAD`, which never changes in a reftable repo;
it now also polls `tables.list`, as upstream watches it.

Tests: `TestFooterDataProviderSeesBranchSwitchInReftableRepo`,
`TestFooterDataProviderSeesBranchSwitchInFilesRepo`.

### D411

**Skill ignore files read bracket expressions with git's `wildmatch` grammar.**

`scanIgnoreBracket` ports node-ignore's bracket rules to RE2 (negation, POSIX
classes, ranges, aborts). Case-insensitivity uses the `i` flag. node-ignore's
parent-directory walk is not ported.

Tests: `TestSkillIgnoreBracketExpressionsMatchNodeIgnore`,
`TestSkillIgnoreUnterminatedBracketMatchesNothing`,
`TestSkillIgnoreMatchesCaseInsensitivelyWithoutFoldingThePattern`,
`TestSkillsIgnoreDiscoveryMatchesUpstream`.

### D412

**An SGR parameter wider than an int is clamped, not wrapped.**

A huge JS Number matches no SGR branch, but Go turned it into `0`, a reset. Both
readers clamp at `maxSGRParameter` (2^20). Out-of-range 256-color indices still
differ.

Tests: `TestTrackerIgnoresOutOfRangeSGRParameter`,
`TestTrackerKeepsUnderlineAcrossOutOfRangeSGRParameter`,
`TestParseSGRNumberClampsWideFields`,
`TestParseSGRNumberNeverWrapsToReset`,
`TestAnsiToHTMLIgnoresOutOfRangeSGRParameter`,
`TestAnsiToHTMLKeepsStylesAcrossOutOfRangeParameter`,
`TestAnsiSGRParameterClampsWideFields`,
`TestAnsiSGRParameterNeverWrapsToReset`.

### D413

**Two reference grammars stop matching where the port keeps going.**

highlight.js's nginx variable pattern concatenates a RegExp into a string that
matches nothing, so pier writes the intended pattern, with no relevance. Ruby's
lookaheads truncate a trailing variable, so pier declines the match, applied
only to the second alternative. These were the only mismatches in a
4,584-document run.

Tests: `TestNginxVariablesAreHighlighted`,
`TestRubyVariableAtEndOfInputIsNotPartial`,
`TestNginxVariableVariantScoresNothing`.

### D414

**Request-level `samplingParams` needs an explicit order channel to match the
reference's key order.**

A Go map has no order, so unordered request-level keys sort.
`StreamOptions.SamplingParamsOrder` carries the order (D267).

Test: `TestRequestSamplingParamsOrderChannel`.

### D415

**A WebP chunk length is read unsigned, so a malformed RIFF chunk reports no
orientation instead of hanging.**

Upstream `exif-orientation.ts` reads lengths as signed, so a high-bit length
loops forever. Pier reads unsigned and rejects chunks that do not fit.

Test: `TestExifWebPChunkSizeWithHighBitSet`.

### D416

**The worked-for notice names the time the agent finished.**

The D402 notice reads `14:32 · 1m 23s · ↑48k ↓3.2k · CH89.4%`: finish time,
duration, tokens and the cache-read share, omitted without cache activity.

Tests: `TestWorkedForNoticeNamesTheLocalFinishTime`,
`TestWorkedForNoticeLeadsWithFinishTimeAndCacheShare`,
`TestWorkingIndicatorShowsElapsedAndTranscriptNotesTheRun`.

### D417

**A working label too wide for the editor border ends in an ellipsis.**

Upstream keeps the loader's first wrapped line with no ellipsis. Pier truncates
the whole label with `…`.

Tests: `TestWorkingStatusInBorderElidesOnNarrowScreens`,
`TestCustomEditorAgainstUpstreamGolden`.

### D418

**Both goal tools stay exposed for the whole session.**

Toggling `get_goal` rewrote the cached request prefix (53k uncached tokens after
one create), so both tools stay active and `get_goal` returns `{"goal": null}`.

Test: `TestGoalToolSetStaysConstantAcrossTransitions`,
`TestGoalControllerToolExposure`,
`TestDesiredToolNamesKeepsGetGoalAfterAGoalEnds`

### D419

**A compaction summarizes from the session's own last request.**

Upstream's summary request is a cold prefill of the transcript.
`coding.requestPrefixCapture` records the last request, and `Compact` replays it
with the appended context and the summary instruction, using the turn's session
id, thinking level and cache retention. It falls back to the stock path when the
prefix no longer matches, the model changed, it would not fit, the clamped answer
budget cannot hold the previous summary it must rewrite, or the answer is
unusable (one no-thinking retry first). The capture is released on compaction,
dispose and `NavigateTree`.

Tests: `TestCompactSummarizesFromTheCapturedPrefix`,
`TestCompactRetriesThePrefixWithoutThinkingOnALengthStop`,
`TestSessionCompactionReplaysTheLastTurnPrefix`,
`TestCompactFallsBackWhenThePrefixModelDiffers`,
`TestCompactFallsBackWhenThePrefixSummaryDoesNotFit`,
`TestCompactSkipsThePrefixWhenTheWindowIsFull`,
`TestCompactSkipsThePrefixWhenTheAnswerCannotHoldThePreviousSummary`,
`TestCompactPrefixInstructionFollowsTheConversation`,
`TestCompactReplaysTheCapturedCacheRetention`,
`TestSessionCompactionSkipsThePrefixAfterBranchNavigation`,
`TestSessionCompactionReplaysAppendedContext`,
`TestSessionCompactionReplaysAcrossTurns`,
`TestSessionCompactionReplaysPastACustomMessage`.

### D420

**A status call on a finished or blocked goal says so.**

The extension answered `illegal transition complete -> complete`. Pier replies
`Goal is already complete. Set an objective to start a new goal.` for complete,
blocked and `/goal resume`, and `Goal is already blocked. Set an objective to
start a new goal.` for a second blocked call.

Tests: `TestSetGoalCompleteOnAFinishedGoal`,
`TestSetGoalBlockedOnAFinishedGoal`, `TestGoalResumeOnAFinishedGoal`,
`TestSetGoalBlockedOnABlockedGoal`.

### D421

**A proxy event's content index is bounded.**

A JS sparse array absorbs a huge `contentIndex`; Go's slice growth allocated
4.9 GB. `maxProxyContentBlocks` (4096) rejects it like D252.

Tests: `TestProxyRejectsAnOutOfRangeContentIndex`,
`TestProxyAcceptsARealisticBlockCount`.

### D422

**A custom message's label and renderer-failure text render as data.**

`customType` and recovered panic text pass through `tui.SanitizeUntrustedText`
(D342) instead of reaching the terminal raw.

Tests: `TestTranscriptCustomMessageLabelIsSanitized`,
`TestCustomEntryFallbackSanitizesItsText`.

### D423

**The worked-for run totals saturate.**

The D402 sums wrapped negative in int64; they now fold through
`ai.CalculateContextTokens` and `saturatingTokenSum` (D369).

Tests: `TestWorkingTokenCountsSaturateOnOverflow`,
`TestWorkingTokenCountsKeepOrdinaryValues`.

### D424

**`TruncateMiddle` resolves its slice indices like a JavaScript Buffer.**

Go's truncating division and raw slicing panicked where `subarray` clamps;
`floorDiv2` and `resolveSubarrayIndex` apply the reference's arithmetic, and
negative `truncateTail` limits return an empty window.

Tests: the `middle/*`, `head/*negative*`, `tail/*negative*` and `line/*/-1`
cases in `coding/testdata/truncate`.

### D425

**The session-listing string scan skips plain runs a word at a time.**

The port scans each message body twice where V8 parses once natively;
`scanJSONStringPlainRun` skips eight plain bytes at a time, so the 503 MB corpus
lists in 1.78 s against the reference's 1.96 s.

Tests: `TestSessionJSONStringScanMatchesStrictScan`,
`TestSessionScanAcceptsOnlyValidJSON`, `FuzzSessionScanAcceptsOnlyValidJSON`,
`TestScanSessionIndexEquivalence`, `BenchmarkSessionJSONStringScanStrict`.

### D426

**`JSSlice` walks only the prefix it needs for non-negative indices.**

V8 slices are views; the port encoded the whole string. `jsSliceAbsolute` walks
only to `end` (1 MB: 5.7 ms to 10 µs).

Tests: `TestJSSliceMatchesFullEncoding`,
`TestJSSlicePrefixDoesNotScanTheWholeString`.

### D427

**A collapsed goal card bounds each line, not just the line count.**

One long objective line wrapped to 12,502 rows. `goalPreview` also clips each
kept line to 240 bytes and counts it as hidden; expanding shows everything.

Tests: `TestGoalPreviewBoundsALongLine`,
`TestGoalPreviewKeepsEverythingWhenExpanded`,
`TestCollapsedGoalCardClipsOneOverWideLine`,
`TestCollapsedGoalCardsCapByLines`.

### D428

**A chat notice is bounded; the goal state keeps the full text.**

`internal/goal.CollapsedNoticeText` applies D427's bounds to the blocked-reason
chat notice; the goal state and model message keep the full text.

Tests: `TestChatNoticeIsBounded`, `TestChatNoticeKeepsAShortMessage`.

### D429

**A JSON Schema `type` array keeps its members even when some are not strings.**

Decoding into `[]string` failed on one non-string member; `schemaTypes` keeps
the string members as `constrained-sampling.ts` does.

Tests: `TestSchemaTypesKeepsStringsFromAMixedArray`,
`TestMixedTypeArrayIsAStructuredUnion`.

### D430

**Only a JSON string becomes a text block for custom-message content.**

`encoding/json` decodes `null` into `""`, which became an empty text block;
`customContentToBlocks` requires a quoted string.

Tests: `TestCustomContentNullAddsNoBlock`,
`TestCustomMessageNullContentReachesNoBlock`.

### D431

**A null identity version reads as absent, not as an explicit empty version.**

`"version": null` now falls back to the default version as `??` does.

Tests: `TestIdentityNullVersionUsesTheDefault`.

### D432

**The unknown-action reply bounds the value it echoes.**

`goalUpdate` echoes a rejected action through `TruncateObjective(…, 20)`, like
the command path.

Tests: `TestUnknownActionReplyIsBounded`,
`TestUnknownActionReplyKeepsAShortValue`.

### D433

**`FooterTruncate` returns a text that already fits.**

It applies `truncateToWidth`'s fits check before collapsing to dots at widths of
3 or less.

Tests: `TestFooterTruncateKeepsFittingText`.

### D434

**The loaded-resources listing sorts with root collation.**

`/loaded` sorted by bytes where upstream uses `localeCompare`; it now uses
D257's collator.

Tests: `TestFormatScopeGroupsUsesLocaleOrdering`,
`TestFormatCompactListUsesLocaleOrdering`.

### D435

**The working indicator's cache share rounds halves like JS `toFixed`.**

`cacheShare` formats through `ai.JSNumberToFixed` like the module's other
displays, not Go's round-half-even.

Tests: `TestCacheShareRoundsHalvesLikeToFixed`.

### D436

**A rendered tool path becomes a clickable file link.**

`RenderToolPath` ignored `cwd`; it now wraps the path in a `file://` hyperlink
when supported, as `renderToolPath` does.

Tests: `TestRenderToolPathLinksWhenHyperlinksAreOn`.

### D437

**An image-only queued message still clears its dock-banner entry.**

Upstream's `if (messageText)` guard (v1.5.0 `agent-session.ts`) never removes an
image-only message's `""` entry, so the banner sticks. Pier removes it.

Tests: `TestQueueDisplayRemovalHandlesEmptyText`.

### D438

**A run start is exclusive, and idle transcript appends are ordered with it.**

Upstream's single event loop serializes run starts and appends; in Go, goal
rounds and bash completions race user prompts. The run start checks and sets
`runActive` in one critical section, and a loser fails without disturbing the
winner. Appends, queued prompts, run-end queue checks, navigation and transcript
reloads decide under the same lock; a held synchronous file write keeps file
order. Losing starts that carry a behavior queue behind the winner.

Tests: `TestAgentSessionConcurrentAPIKeepsTranscriptAndPersistenceInStep`,
`TestAgentSessionConcurrentHeavyAPIKeepsTranscriptAndPersistenceInStep`,
`TestALosingRunStartLeavesTheActiveRunsState`,
`TestIdleBashAppendWritesTheSessionFileOutsideTheRunLock`,
`TestHeldSessionWriteKeepsFileOrder`,
`TestFlushWritesIncludesHeldSessionWrites`,
`TestHeldSessionWriteGoesAheadOfANewlyWiredQueue`,
`TestDeferredFlushPanicStillWritesAcceptedEntries`,
`TestCustomMessageSentAsARunEndsIsNotStranded`,
`TestPromptQueuedAsARunEndsIsNotStranded`,
`TestTurnTriggeringCustomMessageIsDeliveredWhenARunStartsFirst`,
`TestPromptWithABehaviorQueuesWhenAnotherRunStartsFirst`,
`TestGoalReleasedFollowUpsQueueBehindARunThatStartedFirst`,
`TestRequeuedFollowUpsKeepTheirPlace`.

### D439

**Session and message JSON decode accepts what `JSON.parse` accepts: unpaired
surrogate escapes and duplicate member names.**

`encoding/json/v2`'s defaults rejected both, dropping entries (and deleting them
on migration). Pier passes `jsontext.AllowInvalidUTF8` and
`jsontext.AllowDuplicateNames` for entries, messages and tool definitions; raw
bytes stay identical.

Test: `TestLoneSurrogateEntrySurvivesMigration`,
`TestLoneSurrogateMessageReachesProjection`,
`TestDuplicateMemberNameEntrySurvivesLoad`,
`TestSystemMessageKeepsToolWithLoneSurrogate` and
`TestToolConstrainedSamplingAcceptsLoneSurrogate`.

### D440

**`LoadPromptTemplates` takes the trust answer, so project prompts are off by
default for an embedder.**

Upstream's package manager filters by trust before the loader (D41). The port's
loader resolves directories itself, so it takes `ProjectTrusted`, and the zero
value is untrusted.

Test: `TestProjectPromptsRequireTrust`.

### D441/D442

**Work that blocks on the filesystem runs on an off-loop queue and hands its result back, where the reference does it inline.**

Opening `/tree`, `/export`, `/resume`, `/fork`, `/clone`, import and renaming
another session took up to 887 ms on the owner loop on a 53 MB session. Each now
runs on an `offloop.Queue` and posts its result; the rebind stays on the loop,
and a nil queue keeps the synchronous path. Session processes share one
superseding slot. Delete stays inline (D443).

Tests: `TestTreeSelectorOpenBuildsOffTheOwnerLoop`,
`TestExportCommandRunsOffTheOwnerLoop`, `TestSwitchSessionOpensOffTheOwnerLoop`,
`TestForkSessionWritesOffTheOwnerLoop`, `TestImportCopiesOffTheOwnerLoop`,
`TestRenameOtherSessionOpensOffTheOwnerLoop`, `TestPickerRenameWaitsForItsReport`,
`TestSessionSelectorDeleteFlow`,
`TestTreeSelectorOpenWithoutAQueueStaysSynchronous`,
`TestExportCommandWithoutAQueueStaysSynchronous`, `BenchmarkTreeOpen`,
`BenchmarkSessionExport`.

### D443

**Deleting a session unlinks the file; the reference hands it to the `trash`
CLI first.**

A `trash` that never exits froze the picker. `DeleteSessionFile` calls
`os.Remove`, so deleted sessions are not recoverable from the desktop trash.

Tests: `TestDeleteSessionFileDoesNotRunTheTrashCLI`,
`TestDeleteSessionFileMissingFileIsNotAnError` and
`TestDeleteSessionFileReportsAnUnlinkFailure`.

### D444

**The MCP manager a session replacement retires closes on the session queue; the
reference awaits its shutdown before the replacement starts.**

Closing a stdio server that ignores SIGTERM takes 2.5 s, which froze every
session switch. The old manager closes on the queue, so both briefly coexist.

Tests: `TestMCPReplacementDoesNotWaitForTheClose`.

### D445/D446/D447/D448/D449/D450

**Stored session text is sanitized wherever the port shows it or seeds an editor with it; the reference renders it verbatim.**

A planted session file controls the cwd, name, tree labels, user messages and
tool-argument keys, all drawn raw upstream (the footer on open). Pier applies
D342's sanitizer at each seam, including the rename editor seed.

Tests: `TestSessionListSanitizesStoredCwd`,
`TestTreeRenderSanitizesStoredRowFields`, `TestUserMessageSanitizesStoredText`,
`TestStoredSessionNameIsSanitized`, `TestFooterLineSanitizesStoredCwd`, and
`TestStoredSessionTextRendersOnlyThemeEscapes`.

### D451

**Selection lists sanitize their item text; the reference draws it verbatim.**

A file name with escape sequences ran them from `@`-completion as the user
typed. Labels and descriptions are sanitized; `item.Value` stays exact.

Tests: `TestSelectListSanitizesItemText`.

### D452

**The editor sanitizes text on entry, so its buffer never holds a raw escape
sequence; the reference inserts what it is given.**

Completions and programmatic inserts could put escapes in the buffer, which is
drawn directly. `normalizeText` and `applyCompletionResultLocked` strip them on
entry, leaving layout and goldens untouched.

Tests: `TestEditorSanitizesTextOnEntry`.

### D453

**A failed output spill publishes no full-output path.**

Upstream returned the path of a spill whose write failed, so the model read a
partial file as complete. Pier drops the file on the first failure; v1.7.0
(`fb0fe823`) now does the same and reports `fullOutputError`.

`Test:` `TestOutputAccumulatorDropsAFailedSpill` and
`TestBashExecutorDropsAFailedSpill`.

### D454

**A rewritten file is published by a rename.**

Upstream's `writeFileSync` truncates first, so a failure loses the old content.
Pier writes a `.tmp` sibling, syncs and renames, keeping the requested mode and
writing through symlinks. A directory that forbids the temp file fails the
write.

`Test:` `TestSessionRewriteKeepsThePreviousFileOnFailure`,
`TestPrivateFileWriteKeepsThePreviousContentOnFailure`,
`TestExportWritePublishesAtomically`,
`TestAuthWriteKeepsThePreviousFileOnFailure`,
`TestProjectSettingsWriteKeepsThePreviousFileOnFailure`,
`TestKeybindingMigrationKeepsTheFileOnFailure`,
`TestAtomicReplaceKeepsTheRequestedMode`,
`TestAtomicReplaceWritesThroughASymlink`.

### D455

**A word-navigation cursor inside a surrogate pair moves to the pair's end.**

Upstream hands `Intl.Segmenter` a lone surrogate there with incidental results,
and pier returned `-1`; the cursor now normalizes to the code point's end.

`Test:` `TestWordNavigationNormalizesItsCursor`.

### D456

**A model-refresh failure list is sorted, because the reference's order is
completion order.**

`errorProviders` sorts the failed providers so the message is deterministic.

`Test:` `TestModelRefreshErrorProvidersAreSorted`.

### D457

**Two partial tool-argument values are approximated while they stream.**

A string ending mid-surrogate-pair shows U+FFFD, and a number upstream rejects
(`01`) is salvaged in the preview. Completed lone surrogates also become U+FFFD.

`Test:` `TestStreamingJSONPartialApproximations`,
`TestToolCallArgumentsReplaceLoneSurrogates`.

### D458

**An MCP tool's schema is completed and re-serialized, so its keys are sorted.**

`mcpToolParameters` fills `type` and `properties` like v1.5.2
`normalizeMcpInputSchema` but round-trips through a map, so keys sort.

`Test:` `TestMcpToolParametersCompleteTheSchema`.

### D459

**The Anthropic thread prefix hash is canonical JSON, not the reference's
stringify.**

`hashAnthropicThreadPrefix` hashes sorted canonical JSON with the same
normalizations. The hash never leaves the process.

`Test:` `TestAnthropicMessageThreadsPrefixHashNormalization`.

### D460/D461/D462/D463/D464

**A diagnostic that carries text pier did not write is sanitized before it is printed.**

Device codes and login messages, stored provider ids, catalog columns, provider
error bodies on stderr and MCP config errors are sanitized (D342), mostly in
`FormatCLIDiagnostic`/`FormatCLIError`/`FormatCLIWarning`. stdout stays raw.

Tests: `TestAuthLoginNotifyDropsProviderTerminalControl`,
`TestLoginDialogDropsProviderTerminalControl`,
`TestHyperlinkKeepsControlCharactersOutOfTheFraming`,
`TestAuthLogoutSanitizesStoredProviderIDs`, `TestAuthLogoutSanitizesProviderName`,
`TestListModelsTextSanitizesCatalogIdentifiers`,
`TestPrintModeProviderErrorKeepsTerminalControlsOut`,
`TestMCPConfigErrorsKeepTerminalControlsOutOfStderr`, and
`TestFormatCLIWarningSanitizesTerminalControls`.

### D465

**The update card sanitizes the release metadata it prints.**

The fetched version and page are sanitized and the link goes through `webLink`.

`Test:` `TestStoredSessionTextRendersOnlyThemeEscapes/update_notice`.

### D466

**The LaTeX renderer normalizes without the regexp engine.**

Byte scans replace the two regexps behind a 5x slowdown on nested scripts
(depth 200: 9.51 ms to 0.30 ms; the reference takes 1.90 ms). Output is
unchanged.

`Test:` `BenchmarkRenderLatexNestedScriptsInline`/
`BenchmarkRenderLatexDisplayMath`/`TestNormalizeScriptValueMatchesTheRelationRegex`/
`TestCollapseWhitespaceRunsMatchesTheWhitespaceRegex`.

### D467

**A concrete color keeps fractional channels until it is written.**

Pier's integer `RgbColor` rounded mixes early (`#c04040` against `#bf4040`).
`colorToRgbChannels` mirrors upstream's fractional `colorToRgb` for mixing,
conversion and ANSI writes.

`Test:` `TestSrgbMixingKeepsUnroundedChannels`/
`TestFractionalChannelsSurviveConversion`/`TestColorGoldensMatchTheReference`.

### D468

**An assistant message read without a usage object is re-serialized with a zero
one.**

`ai.AssistantMessage.Usage` is a struct, so a foreign message without `usage`
gains a zero one when marshaled. Upstream always writes one.

Test: `TestAssistantMessageAlwaysCarriesUsage`.

### D469

**A package source filter set through the API is written with its keys sorted.**

`SetPackages` takes `[]any`, so filters arrive as Go maps and keys sort. Nothing
in pier sets packages.

Test: `TestSettingsPackageFilterKeysAreSorted`.

### D470

**The alt-screen keeps a clamped line's trailing reset; upstream drops it.**

Upstream clamps after appending the reset, leaking color into the next row's
`ESC[2K`. Pier clamps first.

Tests: `TestAltScreenOverWideClampKeepsLineReset`,
`TestAltScreenDeferredReplayClampKeepsLineReset`, `TestAltScreenAgainstUpstreamGolden`.

### D471

**A single-line input strips escape sequences from a paste; the reference pastes
what it is given.**

Pasted text is sanitized like the editor's (D452).

Test: `TestInputPasteCannotEmitTerminalControls`.

### D472

**`-e`/`--extension` is parsed and then reported as ignored, because this build
loads no extensions.**

The flags are accepted so a path never becomes the first message, and each `-e`
warns `Ignoring -e <value>: this build loads no extensions.`

Test: `TestExtensionFlagsAreReported` and `TestParseArgsMatchesReference`.

### D473

**The compaction summary sorts its file lists with a comparison sort.**

An insertion sort was O(n²) on long sessions (78 ms against the reference's 2 ms);
`sort.Slice` with `compareUTF16` takes 3.4 ms.

Test: `BenchmarkCapFileListsLongSession`, `TestCompareUTF16MatchesEncodedUnits`.

### D474

**A model resize field set to 0 keeps the default.**

`omitempty` integers cannot tell 0 from absent, so a 0 resize width or quality
keeps the default where upstream would use 0.

Test: `TestImageResizeOptionsIgnoresExplicitZeros`.

### D475

**The edit tool diffs only the window around its replacements.**

Pier diffed whole files; it now ports `getDiffWindows` (100k lines: 36 ms to
1.1 ms; the reference takes 3.7 ms).

Test: `TestGenerateEditDiffMatchesWholeFileDiff`,
`TestGenerateEditDiffMergesAndSplitsWindows`,
`TestGetDiffWindowsCoversWholeLines` and `BenchmarkEditDiffLargeFile`.

### D476

**The missing-cwd prompt names both directories.**

Pier's yes/no fallback cannot carry directories in option labels, so the prompt
body names both; the selector options stay verbatim.

Test: `TestMissingSessionCwdPromptExplainsTheFallback` and
`TestMissingSessionCwdOptionsMatchTheReference`.

### D477

**A boolean root schema validates instead of crashing.**

Upstream's `WeakMap` cache throws on `true`/`false` schemas; pier validates them.

Test: `TestValidateToolArgumentsAcceptsBooleanRootSchemas`.

### D478

**The announcement card omits its bundled image.**

Pier ships no image assets, so the card renders its text only.

Test: `TestEasterComponentsAgainstUpstreamGolden`.

### D479

**The Armin rain effect ends once every column has settled.**

Upstream never counts a column with no target as settled and animates forever;
pier finishes.

Test: `TestArminAnimationCompletes`.

### D480

**The session picker canonicalizes session paths once, not per frame and per keystroke.**

Upstream calls `realpathSync` per row per frame. `SessionList.pathKey` caches it
(1,000-session filter: 9 ms to 0.78 ms), `internal/uiblock` now flags those
calls, and a self-parent link is ignored.

Tests: `TestSessionListKeepsPathKeysAcrossRenders`,
`TestSessionTreeIgnoresSelfParent`, `BenchmarkSessionListRender`,
`BenchmarkSessionListFilterSessions`.

### D481

**A diff line whose content holds a JavaScript line terminator keeps its marker.**

JS `.` fails on U+2028/U+2029/CR, so upstream renders such lines as context. Go's
`.` matches them, keeping the marker color.

Test: `TestRenderDiffKeepsMarkersOnUnicodeLineTerminatorContent`.

### D482

**The exported document sorts its theme variables.**

Resolved colors are a Go map, so CSS variables sort; an empty export color
counts as unset.

Test: `TestExportThemeVarsAreSorted`.

### D483

**The provider registries list providers sorted by id.**

Go maps lose registration order, so both registries sort by id.

Tests: `TestModelsGetProvidersSortedByID`,
`TestImagesModelsGetProvidersSortedByID`.

### D484

**A missing or mismatched API implementation returns an error instead of throwing.**

Go cannot throw from a stream-returning function, so the same messages arrive as
an error stream (`apiMismatchStream`). Classifier and image API registry
mismatches keep the same message in their error results, because `classify` and
`generateImages` never reject.

Tests: `TestAPIRegistryBuiltins`,
`TestComposeModelProviderMissingAPIProviderStreamsError`,
`TestClassifierAPIRegistryRegistrationAndMismatch`,
`TestImagesAPIRegistryRegistrationAndMismatch`.

### D485

**An overflowing OpenRouter price keeps the fallback rate.**

A non-finite parsed price keeps the fallback instead of becoming `Infinity` and
later `null`.

Test: `TestOpenRouterPriceOverflowKeepsTheFallback`.

### D486

**Keybinding conflicts are reported sorted.**

The bindings are read into a Go map, so conflicts sort; resolved bindings keep
definition order.

Test: `TestKeybindingConflictsAreSorted`.

### D487

**`ParseStreamingJSONText` keeps the streaming preview's tolerance.**

The exported helper uses the adapters' tolerant partial parser, so malformed
inputs (missing commas, loose numbers) differ from `parseStreamingJson`, which
nothing upstream calls.

Test: `TestParseStreamingJSONTextKeepsItsTolerance`.

### D488

**A loaded session keeps an index, not its payloads.**

Upstream keeps every entry resident. Pier records each message's line range and
reads it back with `ReadAt` when the projection needs it (248 MB session: 336 MB
retained heap to 95 MB, export 2.1 GB to 415 MB). A full `GetEntries` snapshot
costs 650 ms instead of 10 ms, and an unreadable payload projects nothing.

Tests: `TestLoadEntriesBufferedAllocatesLikeTheFile`,
`TestLoadEntriesBufferedParallelMatchesEager`,
`TestLoadEntriesBufferedRejectsInvalidMessageJSON`.

### D489

**The HTML export is written as it is produced.**

The payload streams through a base64 encoder entry by entry from
`SessionManager.EachEntry` instead of one string (2.1 GB to 415 MB), with
identical bytes.

Tests: `TestStreamedExportPayloadMatchesTheDocument` and
`TestExportFromFileMatchesTheInMemoryDocument`.

### D490

**`/tree` says it is opening the tree.**

The tree builds off-loop (D441), so the status shows "Opening session tree…"
until it appears.

Test: `TestTreeSelectorOpenAnnouncesTheOpen`.

### D491

**The cache-statistics seed returns its pages when it finishes.**

The seed's parses left freed pages resident, so for session files over 4 MB it
returns them (248 MB session: 357 MB to 229 MB RSS).

Test: `TestCacheSeedReturnsItsPagesAfterALargeSession`.

### D492

**An unset agent directory loads no global MCP config.**

Upstream would read `./mcp.json` as global config; an empty `AgentDir` loads none
(`TestLoadMcpConfigEmptyAgentDirReadsNoGlobalFile`).

### D493

**A replacement session reopens a target that appeared while the outgoing one settled.**

The port opens the replacement before the outgoing run settles, so a last
append could create the file and fail the `wx` claim. `SessionFileAppeared`
triggers a reopen after settling.

Tests: `TestRPCSwitchReopensATargetCreatedWhileTheOutgoingRunSettles`,
`TestSwitchReopensATargetCreatedWhileTheOutgoingRunSettles`.

### D494

**An MCP call frame shows its elapsed/took time at the bottom.**

Upstream's MCP renderer shows no timer. Pier adds the shell's `Elapsed`/`Took`
line at the 100 ms tick (D238), animating from execution start.

Tests: `TestMcpResultShowsElapsedAndTook`,
`TestMcpRunningCallWithoutPartialsKeepsTicking`,
`TestMcpToolTicksTheElapsedLabelAtTenths` and
`TestMcpToolRenderUpstreamParity`.

### D495

**A truncated MCP result reports it in the shell's warning card.**

`coding.LimitMcpContent`'s header and path lines move into the shell-style
warning card, `[Full output: <path>. Truncated: 20.0KB limit]`.

Tests: `TestMcpTruncatedResultShowsTheShellWarningCard`,
`TestMcpTruncatedOneLongLineReportsTheSizeLimit` and
`TestMcpToolRenderUpstreamParity`.

### D496

**Pier-only features have their own `/features` selector, and the goal feature is the first toggle.**

`goalFeature` (off by default) gates the goal controller and tools live; turning
it off keeps the goal. `/tools` toggles registered tools with type-to-filter via
`AgentSession.SetToolEnabled`. Toggles and appearance rows write the workspace
settings file when one exists and is trusted, while machine, identity and
privacy settings stay global. `featureToggles` declares each pier-only feature.

Tests: `TestSettingsGoalFeatureDefaultsOff`, `TestSessionToolToggle`,
`TestToolsSelectorTogglesSessionTools`, `TestToolsSelectorFiltersAsYouType`,
`TestGoalFeatureToggleEnablesAndDisablesTheController`,
`TestCreateAgentSessionHonoursTheGoalFeatureSetting`,
`TestFeatureToggleAppliesAndPersists`,
`TestFeatureSelectorHoldsOnlyPierOnlyToggles`,
`TestGoalCommandReportsDisabledFeature`,
`TestGoalFeatureOffSaysTheGoalIsKept`,
`TestFeatureTogglesWriteTheWorkspaceFileWhenItExists`,
`TestFeatureToggleSkipsAnUntrustedWorkspaceFile`,
`TestSettingsRowsWriteTheWorkspaceFileWhenItExists`,
`TestMachineAndIdentitySettingsStayGlobal`.

### D497

**The goal controller is swapped at runtime, so it is reached through a guarded pointer.**

`SetGoalFeatureEnabled` (D496) races the agent worker's reads, so
`AgentSession.goal` is an `atomic.Pointer`, read through `GoalController()`, and
the registry write takes `control.stateMu`. `AgentSession.disabledTools` keeps a
goal tool turned off in `/tools` off across goal transitions.

Tests: `TestGoalFeatureToggleRacesWithAgentEvents`,
`TestDisabledGoalToolStaysDisabled`, `TestSessionToolToggle`,
`TestToolsSelectorTogglesSessionTools`.

### D498

**A /tools change is recorded in the session transcript, so it survives a relaunch without a turn.**

The loop writes tool diffs only when a request runs, so
`AgentSession.recordToolStateChange` appends the same system-message diff on a
toggle. `defaultTools` is untouched.

Tests: `TestToolToggleWithoutATurnSurvivesResume`, `TestSessionToolToggle`.

### D499

**A surrogate numeric entity decodes to U+FFFD instead of failing the export.**

`String.fromCodePoint(0xD800)` yields a lone surrogate upstream; a Go string
cannot hold it, so `decodeHtmlEntity` yields U+FFFD (D253).

Test: `TestDecodeHtmlEntityMatchesParseInt`.

### D500

**The fork selector reads the user entries instead of the whole session.**

Upstream filters `getEntries()`, which costs a full hydration under D488.
`eachMessageEntryWithRole` hydrates only entries whose scanned role can match
(248 MB session: 4.3 s to 73 ms).

Test: `TestUserMessagesForForkingReadsOnlyUserEntries`.

### D501

**A full session snapshot hydrates outside the manager lock.**

`GetEntries`, `BuildContextEntriesForLeaf` and `GetTree` read from disk under
D488 and held `SessionManager.mu` while doing it, stalling the footer for 1.4 s.
They now copy shells under the lock and hydrate outside it.

Test: `TestGetEntriesDoesNotHoldTheManagerLockWhileHydrating`.

### D503/D504

**A renderer or editor failure is reported to its caller, not thrown through the owner loop.**

A panic on the owner loop would leave the terminal raw, so the main screen
writes the crash log and calls `MainScreen.OnRenderError`, which is wired to
`lifecycle.UncaughtCrash`. A deleted external-editor file returns a failed
result where v1.6.0 throws.

Tests: `TestMainScreenReportsAnOverwideLineInsteadOfThrowing`,
`TestExternalEditorReportsADeletedPromptFile`.

### D505

**A first append into an empty document re-lexes instead of indexing the tail.**

`Document.Update` (pier-only) indexed an empty block slice after a source that
lexed to nothing; it now does a full lex.

Test: `TestDocumentUpdateFromAnEmptyLexDoesNotPanic`.

### D506

**A slice of invalid UTF-8 split by an escape is not width-pinned.**

When an escape splits an invalid UTF-8 sequence, `SliceWithWidth` and
`VisibleWidth` disagree. The UTF-16 reference cannot reach that shape, so
neither number is pinned: `TestSliceWidthOfSplitInvalidUTF8IsNotPinned` fails if
they ever agree.

### D507

**The dynamic `endSameAsBegin` end-pattern override stays, unreachable.**

highlight.js's `endSameAsBegin` field is set by no pinned language, so the port's
override is dead code kept for fidelity.
`TestNoCompiledModeReliesOnEndSameAsBegin` fails if it becomes live.

### D508

**A JSON-RPC error code that cannot be an `int` still fails to decode.**

Codes are `int`; a fractional code is truncated so it decodes, but a code beyond
`int` range still fails.

Test: `TestDecodeMessageAcceptsAFractionalErrorCode`.

### D509

**A faux-provider id has an eight-character suffix, not `Math.random()`'s.**

`fauxRandomSuffix` uses a fixed eight base-36 characters; the id is opaque and
never parsed.

### D510

**One SSE line is capped at 64 MiB.**

Upstream buffers an endless line without limit. The `bufio.Scanner` token cap
fails the stream instead, sitting above the 16 MiB real-event pin.

Test: `TestSSEScannerBoundsOneLine`, `TestOpenAIChunkParserAcceptsLargeDataLine`.

### D511

**An Azure OpenAI base URL must be http(s).**

Other schemes the WHATWG parser accepts are rejected at resolve time; the rest
matched an 11,340-case differential.

Test: `TestNormalizeAzureBaseURL` (`ai/azure_openai_responses_test.go`).

### D512

**A catalog limit above int64 max saturates instead of failing the store.**

One oversized `contextWindow` failed the whole `models.json`.
`Model.UnmarshalJSON` retries with the offending members saturated.

Test: `TestModelToleratesOversizedCatalogLimits`.

### D513

**Token counts render in billions and trillions.**

`formatTokens` continues past `M` with `B` and `T` in the same bands, instead of
`4295M`.

Test: `TestFormatTokensExtendsPastAMillion`.

### D514

**A statusless "request was rejected" is retried.**

`request was rejected` and `request has been rejected` join the retryable text
patterns; a stated 4xx is still not retried.

Test: `TestRejectedRequestIsRetryableWithoutAStatus`.

### D515

**A remote-catalog model with one undecodable member is kept.**

Upstream keeps a wrong-typed member as is; pier's typed decode failed the model.
`dropUndecodableModelMembers` retries without the offending member.

Test: `TestParseRemoteCatalogKeepsAModelWithWrongTypedMembers`.

### D516

**The idn-hostname context rules and the iri-reference parser stay approximate.**

The RFC 5892 context rules, PVALID tables and `URL.canParse` are not ported, so
both formats are only ever stricter than the reference. No tool schema declares
either format.

Tests: `TestIDNAndIRIReferenceKeepTheApproximateRules`,
`TestIDNLabelLengthCountsTheALabelAndUTF16Units`.

### D517

**`SliceHead` reads only the prefix it keeps.**

The port encoded the whole text to UTF-16; `sliceHeadPrefix` walks only the kept
prefix (1.2 MB: 4.96 ms to 197 ns), with identical results over 128,861 cases.

Tests: `TestSliceHeadKeepsWholeCharactersAndScansOnlyThePrefix`,
`BenchmarkSliceHead`, `BenchmarkTruncateForSummary`.

### D518

**`JSLower` lowers ASCII text without building a Caser.**

ASCII input uses `strings.ToLower`, and only non-ASCII builds the Unicode Caser
(743 ns to 145 ns). The Bedrock matchers now lower like JS too.

Tests: `TestJSLowerMatchesJS`, `BenchmarkJSLower`,
`TestGetModelMatchCandidatesLowersLikeJavaScript`,
`TestIsAnthropicClaudeModelLowersLikeJavaScript`.

### D519

**A task item strips its own checkbox when a lazy heading follows the list.**

marked strips `[ ] ` from the last matching inline source document-wide, which
duplicates a checkbox before a lazy heading. Pier strips each item's own.

Test: `TestTaskItemStripsItsOwnCheckboxBeforeALazyHeading`.

### D520

**A nested quote keeps the lines after a re-lexed list.**

marked's nested-quote re-lex loses lazy lines after a list (`>> - a\n> b\nc`
drops `c`). Pier keeps them.

Test: `TestNestedQuoteKeepsTheLinesAfterARelexedList`.

### D521

**Lookahead guards are anchored or hand-written, and read only the text they
test.**

The port evaluates lookaheads as guards, which scanned the remaining input per
candidate. Guards are anchored and line-aware, and the ones Go would still scan
are hand-written (INI, HTTP, mipsasm, protobuf, shell) over a JS `\s` scanner
(27 KiB JS: 94.2 ms to 22.4 ms; hljs 24.7 ms).

Tests: `TestAtLastIndexMatchesTheScan`, `TestIniDottedKeyScan`,
`TestHTTPGuards`, `TestAnchoredSpaceGuards`,
`TestAnchoredSpaceGuardsUseLineEnds`, `BenchmarkHighlightRegexHeavyJavaScript`.

### D523

**The dispatch decides most rules by walking their syntax tree.**

`matchExactAt` walks a rule's syntax tree with RE2's leftmost-first semantics in
at most 512 steps, or reports "unknown" and falls back to the regexp. Java's
method begin is hand-written. TypeScript went from 19.7 ms to 9.7 ms (hljs
9.9 ms).

Tests: `TestExactWalkMatchesTheRegexp`, `TestExactWalkCapturesMatchTheRegexp`,
`TestEndRulesKeepGroupsOnlyWhereOnEndReadsThem`,
`TestExactRunFastPathMatchesTheRegexp`, `TestExactRunFastPathRespectsJSLines`,
`TestExactWalkLiteralASCIIPath`, `TestExactLiteralASCIIFold`,
`TestJavaMethodBeginMatchesTheRegexp`.

### D524

**Rule sets that have no selective first-byte table still dispatch.**

A `^`-led or broad rule used to disable per-byte dispatch for its whole rule set.
Such rules now leave the table and are tried at line starts, and single rules
dispatch through the walk (4 KB README: 5.30 ms to 0.70 ms).

Tests: `TestBeginLineRuleKeepsTheDispatch`,
`TestZeroWidthLineStartRuleKeepsTheDispatch`,
`TestLineStartManualKeepsTheDispatch`, `TestLineStartRejectionsAreNotCounted`,
`TestLineLedRulesKeepTheDispatch`.

### D536

**Per-call work is bounded by the match, not by the remaining input.**

Go's backtracker bitmap, the manual-rule loop, the rune-by-rune checks, the tail
matcher's full scan after an ignored match (R: 5.70 s to 11 ms) and `modeBuffer`
copying all grew with the remaining input. Each is now bounded by the match.

Tests: `TestInputScansMatchRuneScans`, `TestResumeAtLastIndexMatchesTheScan`,
`TestModeBufferGrowsLinearly`.

### D537

**`/loop` repeats a prompt on an interval, or lets the agent pace it.**

A pier-only feature (D568/D569 supersede parts). `/loop [interval] <prompt>`
parses `5m` or `every 20m`, snapping to an even divisor (day loops use
`AddEveryDays`); with no interval the loop paces itself. Fires use the typed-input
path only when idle: busy recurring fires are skipped and one-shots postponed by
`Postpone`. Jobs are in memory, dropped on session replacement, expire after 30
days, and advance by real time across DST. `/loop list` and `/loop stop [id…]`
manage them, the editor divider shows the count, and the feature and its tools
toggle in `/features` and `/tools` (`AdoptLoopScheduler`).

Tests: `TestParseLoopInput`, `TestLoopSchedulerAddUsesTheInterval`,
`TestLoopSchedulerFiresAndDeletes`, `TestLoopSchedulerRecurringStays`,
`TestLoopSchedulerRemove`, `TestLoopSchedulerRejectsBadSchedules`,
`TestLoopSchedulerCap`, `TestLoopSchedulerStopDropsJobs`,
`TestLoopSchedulerMaxAge`, `TestCronToolsCreateAndDelete`,
`TestCronCreateRejectsBadInput`, `TestCronCreateOneShotAndList`,
`TestLoopSchedulerPersistsNothing`,
`TestLoopCommandArmsCronJob`,
`TestLoopCommandSelfPacedRunsNow`, `TestLoopCommandRejectsBadInput`,
`TestLoopCommandReportsDisabledFeature`, `TestLoopCommandStartsPausesResumesAndShows`,
`TestScheduleWakeupChangesTheArmedLoopsInterval`,
`TestAppAdoptsLoopSchedulerOnThePrimarySession`,
`TestAppSkipsLoopToolsWhenTheFeatureIsOff`,
`TestEnablingTheLoopFeatureInFeaturesAddsTheTools`,
`TestLoopFeatureToggleEnablesAndDisables`,
`TestLoopFeatureToggleRespectsToolToggle`,
`TestLoopFeatureToggleAppliesToTheSession`, `TestFeatureSelectorFiltersAsYouType`,
`TestScheduledSubmitKeepsTheDraft`, `TestLoopStatusNamesTheDayOfALaterRun`,
`TestLoopSchedulerDayIntervalCrossesMonthEnd`, `TestLoopStatusKeepsTheLoopOnOneRow`, `TestSelfPacedLoopPromptCarriesTheNote`,
`TestTranscriptHidesTheSelfPacedLoopNote`, `TestQueuedLoopRunHidesTheNote`,
`TestLoopCommandSaysWhenTheFirstRunWaits`, `TestCronListKeepsEachJobOnOneRow`,
`TestSessionReplacementDropsScheduledLoops`, `TestLoopFireWaitsForAnIdleAgent`,
`TestLoopSchedulerPostpone`, `TestLoopWordsAfterASubcommand`,
`TestLoopCommandArgumentCompletions`, `TestLoopFeatureOffNamesTheStoppedLoops`,
`TestLoopUsageNamesTheSubcommands`,
`TestLoopToolsContributeToSystemPrompt`, `TestFooterHoldsOnlyContextModelAndDir`,
`TestEditorLowerDividerCountsBackgroundCalls`.

### D538

**A tool call that outlives a threshold is backgrounded, and the model is woken once.**

A pier-only feature, off by default: the `backgroundToolCalls` setting (`off`,
`30s` … `30m`) moves a call that outlives it to the background. The model gets a
handle, the call keeps running under `context.WithoutCancel` until dispose, and
output streams to a `pi-background-` file. User-message notices mark the start
and the finish (with duration and a 20 KiB head-and-tail cut), queued as steering
during a run or starting a run when idle. Notices queued at the same boundary
drain together in one turn instead of one per turn, and notices arriving while
an idle wake is starting join its opening turn, so several completed calls cost
one model turn. The frame keeps ticking until the finish notice, and the editor
divider counts running calls. A call that finishes in time takes the unchanged
path, run exactly once. Adopting a scheduler drains the old one.

Tests: `TestLoopToolRenderers`, `TestLoopToolsHaveRenderers`,
`TestBackgroundToolCallThresholdSetting`,
`TestBackgroundToolCallThresholdPersists`,
`TestBackgroundThresholdFeatureRow`,
`TestBackgroundThresholdAppliesToTheLiveSession`,
`TestBackgroundThresholdEveryChoiceIsSelectable`,
`TestBackgroundFastCallIsUnchanged`, `TestBackgroundSlowCallReturnsHandle`,
`TestBackgroundFailedCallReportsOnce`, `TestBackgroundRegistryCloseCancels`,
`TestBackgroundDisabledByDefault`, `TestBackgroundThroughARun`,
`TestCloseBackgroundCallsCancels`, `TestSessionWakesOncePerBackgroundCall`,
`TestBackgroundNoticeQueuesDuringARun`, `TestBackgroundCompletionsBatchIntoOneTurn`,
`TestBackgroundCompletionsBatchAtIdleWake`, `TestAgentSteerBatchDrainsTogether`,
`TestAgentSteerBatchClearsWithSteeringQueue`,
`TestStartupSessionBackgroundsToolCalls`,
`TestSessionSkipsWakeAfterDispose`, `TestBackgroundNoticeNamesFileAndCapsBody`,
`TestBackgroundFastCallLeavesNoFile`, `TestBackgroundRealShellCallStreamsToFile`,
`TestBackgroundOutputFileHoldsLatestSnapshot`, `TestBackgroundNoticeCutKeepsUTF8`, `TestBashFrameRendersBackgroundHandle`,
`TestBackgroundHandleRendersInEveryFrame`, `TestBackgroundNoticeClosesItsFrame`,
`TestDispatcherKeepsABackgroundedFramePending`,
`TestAgentEndStopsOrphanedFramesButKeepsABackgroundedOne`, `TestParseCompletionNotice`,
`TestParseCompletionNoticeKeepsStartDuration`,
`TestStartedNoticeNamesBackgroundDuration`,
`TestTranscriptBackgroundNotice`, `TestFooterHoldsOnlyContextModelAndDir`, `TestEditorLowerDividerCountsBackgroundCalls`,
`TestEditorLowerDividerLabelTakesTheBorderColor`.

### D539

**A `$ref` cycle in a tool schema terminates instead of overflowing the stack.**

Upstream's validator recurses until `RangeError`; the port records the
`(schema, value)` pairs on the walk, so a re-entered pair stops the check, the
error walk and the annotation walk. A ring that constrains nothing is rejected
with the reference's message, `Maximum call stack size exceeded`, instead of
being accepted: upstream never answers for it, so accepting would validate
arguments against a schema the reference refuses to evaluate. A recursive schema
that consumes the value on the way down, and a union whose earlier branch
matches, never re-enter and keep validating.

Tests: `TestPiSchemaRefCycleTerminates`,
`TestPiSchemaCyclicRefReferenceDoesNotOverflowTheWalk`.

### D540

**The browser opener seam is safe to install while a login flow is running.**

`SetBrowserOpener` is mutable state read from the login goroutine, so it is
guarded by `browserOpenerMu`, released before the call.

Test: `TestBrowserOpenerIsSafeForConcurrentUse`.

### D541

**The `resource_metadata` challenge parameter stores the WHATWG serialization, not a lowercased spelling.**

The parameter is reused as a URL, so it takes `whatwgSerialize` (default port
dropped, root path added); D276's component-only rule stands.

Tests: `TestWwwAuthenticateResourceMetadataIsWHATWGSerialized`,
`TestResourceURLKeepsDefaultPortAndHostCase`.

### D542

**A custom message's `timestamp` is always written, and `null` when unstamped.**

The encoder dropped a zero timestamp where the reference writes `NaN` as `null`;
`appendCustomTimestamp` writes `null`.

Test: `TestCustomMessageKeepsANullTimestamp`,
`TestMarshalMessageKeepsRoleFirst`.

### D543

**`canonicalMcpServerURL` removes dot segments, like `String(new URL(...))`.**

`parseHTTPURL` now applies `normalizeDotSegments`, so two spellings share
credential state.

Test: `TestCanonicalMcpServerURLMatchesNewURL`.

### D544

**Both named-group spellings count and strip as captures.**

The capture scanners recognized only `(?P<name>…)`; `(?<name>…)` now counts too,
which only embedder grammars can reach.

Test: `TestCountCapturingGroupsMatchesCountMatchGroups`.

### D545

**A stored api-key credential keeps a present empty `key` and `env`.**

`omitempty` dropped `""` and `{}`; `KeyPresent` and `EnvPresent` record
presence, as `JSON.stringify` keeps them.

Test: `TestCredentialKeepsPresentEmptyMembers`.

### D546

**Three settings members floor a fractional number instead of dropping it.**

`editorPaddingX`, `terminal.imageWidthCells` and `autocompleteMaxVisible` are Go
`int`s, so `floorSettingsNumber` floors a fractional value instead of rejecting
it.

Test: `TestToleratedNumberMembersFloorInsteadOfReject`.

### D547

**A copy of an empty key list stays an empty array, not nil.**

`append([]string(nil), …)` returned nil, which marshals as `null`; copies start
from `make`.

Tests: `TestResolvedBindingsUnsetIsAnEmptyArrayNotNil`,
`TestGetKeysUnsetIsAnEmptyArrayNotNil`,
`TestGetUserBindingsKeepsAnExplicitEmptyList`.

### D548

**The Windows path normalizer keeps a trailing separator and a relative path.**

`normalizeWindowsPath` now keeps both, as `win32.normalize` does, for
`isLegacyWslBashPath`. It remains a comparison helper, not a full port.

Tests: `TestNormalizeWindowsPathMatchesNode`,
`TestIsLegacyWslBashPathRequiresDriveLetter`.

### D549

**A word-navigation cursor outside the text normalises into range first.**

Upstream slices with a negative cursor (`slice(-5)`); the exported helpers clamp
the cursor into `[0, length]`. In-range cursors agree.

Test: `TestFindWordBoundsBeyondTheText`.

### D550

**The auth lock refreshes at a third of its stale window, not a half.**

`authFileLock.refresh` touches every 10 s where proper-lockfile defaults to
15 s, leaving a live holder more slack before its lock goes stale.

Test: `TestAuthLockRefreshUsesAThirdOfTheStaleWindow`.

### D551

**A virtual-model router that returns no model is rejected by name.**

Upstream dies with a `TypeError` reading `route.model.provider`.
`ResolveVirtualModel` returns `Virtual model <provider>/<id> routed to no model.`
instead.

Test: `TestVirtualModelRegistrationAndRouting`.

### D552

**A theme predicate reports false for a name it cannot resolve.**

`isLightTheme` throws `Theme not found` upstream; `IsLightTheme` returns false
(dark), the safe answer for choosing CSS variants.

Test: `TestIsLightThemeResolvesTheThemeAppearance`.

### D553

**A context file that cannot be read becomes a diagnostic, not a stderr warning.**

Upstream's `console.error` prints through the TUI frame. Pier collects a
`coding.ResourceDiagnostic`, shown in the loaded-resources area. An absent file
stays silent.

Tests: `TestLoadProjectContextFilesWithDiagnosticsReportsAnUnreadableFile`,
`TestLoadContextFileFromDirPreference`.

### D554

**An unknown content block type is kept verbatim, not treated as a broken message.**

Upstream's untyped `JSON.parse` keeps any block. `OpaqueContent` carries an
unknown block's type and bytes so the message survives and re-saves unchanged. A
block with no `type` is still an error.

Tests: `TestUnknownContentBlockSurvivesRoundTrip`, `TestContentBlockWithoutTypeIsRejected`,
`TestUserContentListRejectsToolCall`.

### D555

**The cost breakdown filters and sorts by the numeric cost.**

v1.8.0 `usage-totals.ts` `totals.cost` is a number, so the port filters
`Cost > 0` and stable-sorts descending, as upstream does. An earlier version of
this row wrongly claimed the upstream lines were `NaN` no-ops.

Test: `TestUsageCostBreakdownFiltersAndSortsByNumericCost`.

### D556

**`/stats` shows a numeric cost, and the footer's cost is a number.**

`SessionStats.cost` is a number upstream (v1.8.0), and `SessionStats.Cost` is a
`float64` formatted with `JSNumberToFixed(…, 3)`. This corrects an earlier
version of this row.

Test: `TestUsageCostBreakdownFiltersAndSortsByNumericCost`,
`TestSessionStatsReportCost`.

### D557

**A request-scoped model and thinking level in `prepareRequest`.**

Pier-only `AgentRequestUpdate.RequestModel` and `RequestThinkingLevel` apply to
one request, so a virtual model can be routed again on every request. The
persistent fields behave as upstream.

Test: `TestPrepareRequestRequestScopedModel`.

### D558

**A proxy URL's trailing slashes are trimmed before `/api/stream` is appended.**

Upstream requests `…//api/stream`; `StreamProxy` trims trailing slashes first.

Test: `TestStreamProxyTrimsTrailingSlashFromProxyURL`.

### D559

**`ResolveHeadersOrThrow` reports the first unresolvable header in key order.**

Go maps have no insertion order, so headers are walked sorted and the error is
stable.

Test: `TestResolveHeaders`.

### D560

**The exact walk rejects a rule by its first byte, and a folded literal's set
covers its whole fold orbit.**

`exactProgram` records a rule's first bytes so `matchExactCaps` rejects in one
comparison. `ruleFirstByteSet` now walks `unicode.SimpleFold`, since `(?i)k`
also matches U+212A. Response maps are made lazily. XML: 74-77 µs to 66-68 µs;
no golden fixture is slower.

Test: `TestFoldedLiteralFirstBytesCoverTheFoldOrbit`,
`TestExactFirstByteRejectionMatchesTheRegexp`, `BenchmarkHighlightXML`,
`TestGoldenHighlight`.

### D561

**An OSC color channel too long to scale reports black, not a theme panic.**

Past 256 hex digits the scale is `+Inf`, and Go's `int(math.Round(NaN))` is
`MinInt`, which panicked the theme. A non-finite scale now yields 0, as
JavaScript's `NaN` does. `TestParseOscColorResponse`.

### D563

**A Responses event the handlers reject becomes the stream's error, not a panic
out of `ProcessResponsesStream`.**

The Codex adapter calls `ProcessResponsesStream` with no outer recover, so the
callback recovers its own panic, as upstream's `try` does.

Test: `TestProcessResponsesStreamFunctionCallAndErrors`.

### D564

**`BuildOpenAICompletionsParams` returns a grammar tool-input failure instead of
panicking.**

The exported builder recovers the converter's panic into its error result.

Tests: `TestBuildOpenAICompletionsParamsReportsAGrammarInputError`,
`TestProcessResponsesStreamFunctionCallAndErrors`.

### D565

**Path completion after a multi-byte separator starts at the next character, not
inside the separator.**

`findLastDelimiter` stored a rune's first byte, so `+1` landed inside CJK
punctuation. It now stores the delimiter's last byte.

Test: `TestExtractPrefixAfterMultibyteSeparator`.

### D566

**Grapheme segmentation follows rules GB9c and GB11 by their UCD properties, not
by script block and not by `unicode.IsMark`.**

Against `Intl.Segmenter` (ICU 78), 168 of 95,345 strings differed and now none
do. GB9c needs a consonant before the linker, the InCB tables are Unicode 17
verbatim, and `isSpacingMark` ends the GB11 emoji chain.

Tests: `TestInCBTablesMatchUnicode17`,
`TestGraphemeGroupsRequireAConsonantBeforeALinker`,
`TestGraphemeGroupsEndTheEmojiChainAtASpacingMark`.

### D567

**A parent cycle in the session tree shows its members instead of hiding them.**

A `parentSessionPath` cycle made both sessions unreachable from any root (and
loops upstream). Unreachable nodes are promoted to roots with the cycle edges
cut.

Test: `TestBuildSessionTreeKeepsSessionsInAParentCycle`.

### D568

**A self-paced `/loop` re-arms itself; `schedule_wakeup` only changes the
interval.**

Pier-only. A one-shot wakeup ended silently when a run did not call the tool
again, so `fireDue` re-arms a `SelfPaced` job at its delay, with a floor of
`LoopDefaultWakeupDelay`. An idle `/loop` submits the first run and arms the next
one an interval ahead.

Tests: `TestSelfPacedWakeupReArmsItself`,
`TestSelfPacedWakeupReArmsWithAFloor`,
`TestLoopCommandSelfPacedRunsOnceThenReArms`,
`TestScheduleWakeupChangesTheArmedLoopsInterval`,
`TestLoopCommandSelfPacedRunsNow`, `TestLoopWordsAfterASubcommand`.

### D569

**The loop feature exposes one tool, `loop`, and schedules by interval only.**

Pier-only. Four cron and wakeup tools became one, `loop(interval, prompt)`, with
no actions; listing, pausing and stopping belong to the user. One-offs and the
cron layer are deleted: a job fires exactly `Interval` after each run. D582
later splits the tool into get/set.

Tests: `TestLoopSchedulerAddUsesTheInterval`,
`TestLoopSchedulerDayIntervalCrossesMonthEnd`,
`TestLoopCommandUsesTheTypedInterval`, `TestLoopToolRenderers`,
`TestCronListKeepsEachJobOnOneRow`, `TestCronCreateOneShotAndList`,
`TestCronListEmpty`, `TestScheduleWakeupClampsDelay`,
`TestEditorLowerDividerCountsBackgroundCalls`,
`TestLoopToolsContributeToSystemPrompt`.

### D570

**`/loop finish` ends a loop after the iteration that is already running.**

Pier-only. Superseded by D577: `/loop` has no finish, and pause replaces it.

Tests: `TestLoopCommandArgumentCompletions`, `TestLoopUsageNamesTheSubcommands`.

### D571

**A session runs one loop, so the scheduler holds a single slot.**

Pier-only. `LoopScheduler` holds one `*LoopJob` with no ids or cap; `Add` and
`SetSelfPaced` replace the armed loop (D573, D577).

Tests: `TestLoopSchedulerRemove`, `TestLoopSchedulerCap`,
`TestLoopSchedulerPauseAndResume`, `TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopStatusKeepsTheLoopOnOneRow`, `TestLoopCommandArgumentCompletions`,
`TestSessionReplacementDropsScheduledLoops`.

### D572

**A run that dies mid tool call reports its failure beside the frame, not as the
call's output.**

Upstream writes the run's error into each pending tool frame, where it reads
like command output. Pier settles those frames with an empty error result and
prints the notice under them (`runEndNotice`), live and on replay.

Tests: `TestAFailedRunReportsItsErrorBesideTheToolFrame`,
`TestTranscriptToolCalls`, `TestAssistantMessageStopNotices`,
`TestCancelledProviderRendersOneAbortNotice`.

### D573

**A schedule retunes the running loop, and the divider says "loop", not "1 loop".**

Pier-only. A second schedule replaces the slot's interval and prompt instead of
being refused, and the divider prints `loop` without a count. Partly superseded
by D581.

Tests: `TestLoopSchedulerRetunesTheRunningLoop`, `TestLoopToolRetunesTheArmedLoop`,
`TestLoopSchedulerRemove`, `TestLoopSchedulerCap`,
`TestEditorLowerDividerCountsBackgroundCalls`.

### D574

**`whatwgurl.Origin` drops a zero-padded default port, as the parser does.**

`:0080` normalizes like the WHATWG port state. Two `ResolvePath` differences
remain on purpose: `""` against `/`, and a decoded `%2F`.

Tests: `TestOriginNormalizes`.

### D575

**A radix literal past 64 bits is still a finite number, as it is upstream.**

When `ParseUint` overflows, a `big.Int` and `big.Float` fallback gives Node's
double. Infinities stay rejected (`TestNumberRejectsInfinitiesLikeIsFinite`).

Tests: `TestNumberMatchesJavaScriptCoercion`.

### D576

**The lower divider names an armed goal, as it names a running loop.**

Pier-only (D496, D537). `App.goalArmed` shows `goal` first in the divider; a
paused or completed goal shows nothing.

Tests: `TestEditorLowerDividerCountsBackgroundCalls`,
`TestAppShowsAnArmedGoalInTheLowerDivider`.

### D577

**`/loop` has four subcommands: start, pause, resume and status.**

Pier-only. `start [interval] <prompt>` replaces the loop, `pause` holds it,
`resume` re-arms it one interval from now, and `status` describes it. `finish`,
`list` and their deferred-removal machinery are deleted.

Tests: `TestLoopSchedulerPauseAndResume`,
`TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopPauseKeepsTheFirstSelfPacedRun`, `TestLoopWordsAfterASubcommand`,
`TestLoopUsageNamesTheSubcommands`, `TestLoopCommandArgumentCompletions`.

### D578

**The divider drops its loop row when the loop is paused.**

The divider reads `LoopScheduler.Active()` through `CustomEditor.LoopActive`;
`Count()` still counts a paused loop for `/features`.

Tests: `TestAppHidesAPausedLoopFromTheDivider`,
`TestEditorLowerDividerCountsBackgroundCalls`,
`TestLoopSchedulerPauseAndResume`.

### D579

**A bare `/loop` takes no parameter and reports the loop.**

The hint reads `start|pause|resume|status`, and an unknown first word is a usage
error.

Tests: `TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopUsageNamesTheSubcommands`, `TestLoopCommandRejectsBadInput`.

### D580

**A loop command reports through the notice channel, and a pause raised during a
run waits for its settle.**

A status-line reply was overwritten mid-run, so start, pause and resume use
`CommandWiring.LoopNotice`. `loopNoticeQueue` holds the latest notice until
`EventsWiring.OnSettled`.

Tests: `TestLoopCommandNoticesStartPauseAndResume`,
`TestLoopNoticeQueueDefersUntilTheRunSettles`.

### D581

**Replacing a loop reports "Loop started", the same as starting one.**

"Loop retuned" read wrong over a paused loop; both cases say
`Loop started (<schedule>).`

Tests: `TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopToolRetunesTheArmedLoop`.

### D582/D583

**The loop feature exposes `get_loop` and `set_loop`, and its row names them.**

Pier-only, mirroring the goal tools: `get_loop` reports the armed loop as JSON
and `set_loop` replaces it. Neither pauses or stops it (D569, D577). The
`/features` row names both.

Tests: `TestGetLoopReportsTheArmedLoop`, `TestLoopToolsContributeToSystemPrompt`,
`TestLoopToolsHaveRenderers`, `TestLoopGetRendererShowsTheState`,
`TestLoopFeatureToggleEnablesAndDisables`, `TestLoopFeatureRowNamesTheTools`.

### D584

**Escape pauses a firing loop.**

Pier-only. The streaming and empty-editor Escape branches call the optional
`KeyWiring.PauseLoop`, but only while `LoopScheduler.Active()`.

Test: `TestKeyWiringEscapePausesTheLoop`, `TestAppEscapePausesTheArmedLoop`.

### D585

**A skills walk visits each directory once, so a symlink cycle cannot hang it.**

Upstream recurses through `skills/a/up -> ..` forever. `scanSkillTree` keeps a
`visited` set keyed by device and inode.

Test: `TestLoadSkillsFromDirStopsAtASymlinkCycle`.

### D586

**The lenient base64 decoder reads UTF-16 code units, not UTF-8 bytes.**

`Buffer.from(str, "base64")` truncates each UTF-16 unit to its low byte, so
`DecodeImageBase64` does too (U+0141 reads as `A`).

Test: `TestDecodeImageBase64MatchesNode`.

### D587

**A stored api-key template that does not resolve leaves no key member.**

Upstream's `key: resolveConfigValue(...)` becomes undefined. Pier sent the literal
`$VAR` text as the key; `withoutResolvedKey` now clears it, so env fallback
applies.

Test: `TestAuthStorageDropsAnUnresolvableKey`.

### D588

**A catalog write keeps every sibling entry exactly as parsed.**

`storedModelsDoc` keeps each provider's JSON, so a write replaces one provider's
bytes and leaves siblings intact, including unknown members and untypable
entries. D271 and D282 still apply.

Test: `TestFileModelsStoreWritePreservesUntouchedEntries`,
`TestFileModelsStoreReadSkipsAnEntryItCannotType`.

### D589

**A crash record is rewritten from its own parsed bytes, and `notified` is read by truthiness.**

`CrashRecord` keeps its raw bytes, so a rewrite keeps every member and invents
none. `notified` uses JS truthiness, and `parseCrashTimestamp` accepts
`Date.parse`'s extra layouts.

Test: `TestTakeUnnotifiedCrashKeepsEveryRecordMember`.

### D590

**`auth login` and `auth logout` parse their own flags, before the shared auth parser.**

`RunAuthCommandNamed` routes them before `parseAuthCommand`, as `main.ts` does.

Test: `TestAuthLoginAndLogoutParseTheirOwnFlags`.

### D591

**An MCP stdio server's absolute `cwd` is used as written.**

`filepath.Join` kept the session cwd in front of an absolute path;
`resolveMcpCwd` uses `ResolvePath`, matching `path.resolve`.

Test: `TestMcpDefaultTransportResolvesAnAbsoluteCwd`.

### D592

**MCP output is saved only when the caller supplies a saver.**

The default saver lives only in `ConvertMcpResult`, and an empty saved path
records no `fullOutputPath`.

Tests: `TestLimitMcpContentWithoutASaverAddsNoNotice`,
`TestLimitMcpContentOmitsAnEmptySavedPath`,
`TestMcpBinaryResourceWithoutASaverIsOmitted`.

### D593

**A combined usage keeps the image output split.**

`CombineUsage` sums `imageOutput` when either side reports it, as upstream does.

Tests: `TestCombineUsageKeepsImageOutput`.

### D594

**A `*` tool pattern cannot span a line break.**

JavaScript's `.` excludes line terminators, so the wildcard is
`[^\n\r\x{2028}\x{2029}]*`. The regexp runs only for names that hold one, and
3,261 differential cases agree.

Tests: `TestToolNameMatchesPatternDoesNotLetAStarSpanALineBreak`,
`TestMcpToolExposurePatternCannotSpanALineBreak`,
`BenchmarkMatchesAnyToolPattern`.

### D595

**A SigV4 canonical header value collapses JavaScript whitespace.**

`canonicalAWSHeaderValue` splits on `jsnum.Whitespace` (BOM yes, NEL no), like
`@smithy/signature-v4`; 18 shapes sign identically.

Tests: `TestCanonicalAWSHeaderValueUsesJavaScriptWhitespace`.

### D596

**A word-navigation segment counts as whitespace when any character in it is
whitespace.**

Upstream's test is "contains whitespace", so `" ́"` is whitespace; the
helpers use the shared `IsWhitespaceChar`.

`Test:` `TestWordNavigationTreatsASegmentWithAnyWhitespaceAsWhitespace`.

### D597

**A provider reference is lowered with the full JavaScript case mapping.**

`FindMatchingProviders` uses `ai.JSLower` (D518) on both sides, which handles
final sigma and `İ`.

`Test:` `TestFindMatchingProvidersLowersLikeJavaScript`,
`TestFindMatchingProvidersTrimsLikeJavaScript`.

### D598

**A changelog link that cleans to a dot still keeps its trailing slash.**

`path.posix.normalize` keeps `"./"`, while `path.Clean` returned a rejected
`"."`. Targets are now normalized the posix way, and 33,849 targets match.

`Test:` `TestNormalizeChangelogLinksNormalizesADotslashTarget`.

### D599

**A tool prompt snippet and its guidelines are normalized before they reach the
prompt.**

`toolPromptContributions` applies `_normalizePromptSnippet` and
`_normalizePromptGuidelines` with JavaScript whitespace, so a multi-line snippet
no longer breaks `<tools>`.

`Test:` `TestToolPromptContributionsNormalizeLikeTheReference`.

### D600

**A synthetic resource path is merged verbatim.**

`IsSyntheticResourcePath` mirrors `isSyntheticPath` (`builtin:` or `<…>`) for
`MergeResourcePaths`; `IsLocalPath` stays for the CLI.

`Test:` `TestMergeResourcePathsKeepsSyntheticPathsVerbatim`.

### D601

**A settings number past the int64 range is refused, not wrapped.**

`float64(math.MaxInt64)` rounds up to 2^63, which let it wrap to `MinInt64`. The
bound for D546's floor path is now 2^63 - 1024.

`Test:` `TestToleratedNumberMembersRefuseAValueOutsideTheIntRange`.

### D602

**CLI diagnostic color follows the supports-color chalk actually vendors.**

chalk 6.0.0 uses its vendored supports-color, not the standalone package pier had
ported. In the vendored version a numeric `FORCE_COLOR` is an exact level that
answers before detection, it must be all digits, and the `--color=…` level flags
answer early. `coding/testdata/clicolor/golden.json` now regenerates from the
vendored module. A 36,000-environment differential found 0 mismatches.

`Test:` `TestResolveCLIColorsHonoursTheVendoredSupportsColor`,
`TestResolveCLIColorsMatchesTheReference`.

### D603

**Terminal capability keywords are matched after the full JavaScript case mapping.**

`strings.ToLower` folds U+0130 to `i`, so `İTERM.APP` matched iTerm. The
terminal variables and `PI_IMAGE_PROTOCOL` now use `ai.JSLower` (D597).

`Test:` `TestDetectTerminalCapabilities`.

### D604

**A pattern of only negation marks matches a value whose segments are all empty.**

In minimatch, `"!"` keeps an empty row that matches when every segment is empty
(so `"/"`), while only the literal `""` uses the whole-string test. `MatchGlob`
now separates the two cases. POSIX classes remain unimplemented.

`Test:` `TestMatchGlobBareNegationMatchesEmptySegments`.

### D605

**A Windows `find` path pattern is matched with minimatch instead of fd's
`--full-path`.**

Upstream `463b8f893` lists every entry with fd and filters with minimatch
(`dot: true`), because fd's `--full-path` fails on Windows. Pier had invented a
`[/\\]` rewrite that matched nothing. `findWindowsPathMatcher` and
`MatchGlobDot` port the real branch.

`Test:` `TestFindWindowsPathPatternUsesTheMatcher`.

### D606

**`ls` builds its collation keys once per name, not once per comparison.**

`sortCaseInsensitive` lowers each name once and sorts an index permutation (as
D257 does), in a stable order. 500 names: 3.9 ms to 3.0 ms.

`Test:` `TestSortCaseInsensitiveMatchesNodeLocaleCompare`.

### D607

**A `/loop` interval whose duration does not fit is not an interval.**

Pier-only (D571). `checkedDuration` refuses a count whose product would wrap
int64, so the input becomes a prompt.

`Test:` `TestParseLoopIntervalRejectsADurationThatOverflows`.

### D608

**A clipboard `file://` line is read with the package's `fileURLToPath` port.**

Pier-only path paste. `parseURIList` uses `filePathFromURL`, which refuses a
remote host and an encoded `/` and strips raw tabs. A bad entry is skipped alone.

`Test:` `TestParseURIListUsesThePackageFileURLRules`.

### D609

**`pier update` takes no arguments, and says so instead of updating.**

Pier's updater (D174) ran a full update for `--check` and similar. Any argument
other than help is now an error.

`Test:` `TestRunUpdateCommandParsing`.

### D610

**A Mistral cached-token key that is present but not a number ends the lookup.**

Upstream chains the keys with `??`, so the first present non-null value stops the
chain and a non-number then gives 0. The port kept looking past it. D333 is
unchanged.

`Test:` `TestMistralCachedTokensStopAtANonNumberKey`.

### D611

**The `uri` format tests the RFC 3986 grammar, not a character check.**

`uri` uses `piURIRE`, transliterated from the reference regex: it rejects `"` and
bare brackets and accepts IPvFuture. `iri` and `url` keep their own rules.

`Test:` `TestPiFormatValidURIUsesTheRFC3986Grammar`.

### D612

**A `contains: ["self"]` mode is the enclosing mode, and a lookahead `end` does not consume.**

The converter turned latex's and maxima's `"self"` into a never-matching regex,
losing nesting. Latex's verbatim lookahead end used `ExcludeEnd` instead of
`ReturnEnd`. 934 inputs match.

`Test:` `TestLanguageParityRegressions`.

### D613

**A header named in several case spellings resolves in a fixed order, not map order.**

A Go map loses document order, so a header with several case spellings resolved
differently between runs. `GetBetaFeatures` visits spellings in byte order with
`anthropic-beta` last; `MergeHeaders` uses byte order.

`Test:` `TestGetBetaFeaturesResolvesAFoldedHeaderDeterministically`,
`TestMergeHeadersIsDeterministicAcrossCaseSpellings`.

### D614

**An escape timeout outside the timer's range clamps before it is converted to an integer.**

`ResolveEscapeTimeoutMs` range-checks the float first, so `0.5` and huge values
land on 1 ms, as `setTimeout` clamps them.

`Test:` `TestResolveEscapeTimeoutMsClampsLikeSetTimeout`.

### D615

**Input listeners are dispatched from a snapshot, so one may unsubscribe itself.**

Removing in place while ranging skipped a listener. Dispatch copies into a
per-call stack array, with no allocation up to eight listeners.

`Test:` `TestRendererInputDispatchSurvivesSelfRemoval`.

### D616

**A branched session recomputes whether it has a conversation.**

`CreateBranchedSession` kept the stale `hasConversationCached` memo and wrote a
file upstream would not. It now clears the memo.

`Test:` `TestCreateBranchedSessionRecomputesWhetherItHasAConversation`.

### D617

**A mapped thinking effort is used whenever it is a string, the empty string included.**

`typeof "" === "string"`, so a `thinkingLevelMap` entry of `""` is sent as is; a
nil entry keeps the default.

`Test:` `TestBedrockEmptyMappedEffortMatchesReference`, `TestMapThinkingLevelToEffort`.

### D618

**A tree row renders a non-string tool argument the way `String()` does.**

`jsOr` applies `||` truthiness and `ai.JSValueToString`, so a wrong-typed argument
renders as upstream does. Custom-tool previews still list keys alphabetically,
because the map order is lost.

`Test:` `TestTreeToolLabelTruncatesBashCommandByUTF16Units`.

### D619

**The model runtime's error text lists providers in composition order, and in a fixed order otherwise.**

`GetError` walks the order `rebuildProviders` composed in, with any others
sorted, instead of map order (as D613 does).

`Test:` `TestModelRuntimeGetErrorListsProvidersDeterministically`.

### D620

**A text signature's `v` is any JSON number equal to 1, and an empty string id is an id.**

`v` decoded into an `int` rejected `1.0`, so the whole signature became the wire
message id. `jsonNumberIs` accepts `1`, `1.0` and `1e0`.

`Test:` `TestParseTextSignatureMatchesUpstream`.

### D621

**A reasoning detail is checked by JavaScript shape, not by what a Go decode accepts.**

A Go decode accepts `null`. Each key is now shape-checked first: `id` and
`signature` may be null, while the payload, `format` and `index` may not.

`Test:` `TestIsOpenAIReasoningDetailRejectsNullPayloads`.

### D622

**A goal snapshot is copied, including the pointers its budget and stop reason hold.**

`Snapshot` shared the live goal's budget and reason pointers; `cloneBudget`
copies them, still with zero allocations (D223).

`Test:` `TestSnapshotIsolationFromCallerWrites`.

### D623

**A skill block is parsed by a scan, not by the reference's regular expression.**

RE2 took 816 µs on a 13.7 KB skill block. A linear scan reproduces the lazy
regex's stopping rule (1.3 µs; Node 2 µs), and a 4,000-case differential agrees.

`Test:` `TestParseSkillBlockExtraction`.

### D624

**A streamed Google text member of any JSON type is coerced the way `+=` coerces it.**

`GooglePart.UnmarshalJSON` renders a non-string `text` with
`ai.JSValueToString` (`null` becomes `"null"`, `7` becomes `"7"`), as `+=` does.

`Test:` `TestGooglePartTextCoercesLikeJavaScript`.

### D625

**A resumed session restores the model its branch selection records, not the model of its last response.**

`CreateAgentSession` used the last model on the branch, so resuming dropped a
virtual router. It now uses `GetBranchSelection`, as `sdk.ts` does.

`Test:` `TestRestoreUsesTheBranchSelectionNotTheLastResponse`.

### D626

**A Copilot account's decision models are recorded and gated on their own list.**

Classifier IDs are stored under `CopilotAvailableClassifierModelKey`, and
`FilterAllModels` gates classifiers on that list. `proxy-ep=` skips empty values
and the device flow accepts empty codes, as upstream does.

`Test:` `TestGitHubCopilotGatesClassifiersOnTheirOwnList`,
`TestParseGitHubCopilotModelCatalog`, `TestGitHubCopilotDeviceFlow`,
`TestGitHubCopilotCredentialExtraFieldsMatchTheReference`.

### D627

**A container's cache compares children by identity, and treats an incomparable one as changed.**

An interface `==` panics on a slice-backed child such as `preparedFrameLines`.
The cache walk recovers and treats such a child as changed, at no measurable
cost (`reflect` was 28% slower).

`Test:` `TestContainerRendersASliceBackedChild`.

### D628

**Every `data:` field of an SSE block is joined, not just the first.**

`parsePiMessagesEvent` read only the first `data:` line; it now joins all of
them with `"\n"`, like `SSEDecoder`.

`Test:` `TestPiMessagesJoinsMultiLineDataFields`.

### D629

**A Kimi device authorization accepts an empty `device_code` or `user_code`.**

Upstream tests the codes only with `typeof`, so an empty code passes. The URIs
still go through `trustedHTTPURL`, and the token and xAI empty checks stay
because upstream has them.

`Test:` `TestKimiDeviceAuthorizationValidation`.

### D630

**A JWT payload is decoded the way `atob` decodes it, padding included.**

`decodeJWT` cut the payload at the first `=`. It now follows forgiving-base64:
exact trailing padding, and no data length of 1 modulo 4. A 504-case
differential matches; D700 corrects the alphabet.

`Test:` `TestDecodeJWTMatchesAtobOnPadding`, `TestGetOpenAICodexAccountID`.

### D631

**A number conversion reads the raw string for its `true`, `false` and `12n`
arms, and respects `Number.MAX_SAFE_INTEGER`.**

Only `+value` trims, so `" true "` stays a string. A bigint string is bounded by
the safe-integer range, `undefined` converts to `0` or `0n`, and `-0n` is `0n`.

`Test:` `TestValidateToolArgumentsNumberConversionDoesNotTrim`,
`TestValidateToolArgumentsNumberConversionRespectsMaxSafeInteger`,
`TestValidateToolArgumentsBigIntHasOneZero` and
`TestValidateToolArgumentsNumberConvertsUndefined`.

### D632

**A `Retry-After` date is read the way `Date.parse` reads it, not by
`http.ParseTime` alone.**

`parseHTTPDateLikeDateParse` adds the zoned RFC 1123, RFC 850 and asctime
layouts, so a `UTC` date is honoured instead of retried at once. Zone-less forms
still fall through.

`Test:` `TestRetryDelayParsesHTTPDateFormsLikeDateParse`,
`TestCodexRetryAfterAcceptsJavaScriptNumberForms`,
`TestCopilotRetryAfterUsesJavaScriptParseFloat`.

### D633

**A terminal variable is lowercased with the JavaScript mapping, not
`strings.ToLower`.**

`TerminalDetectsTrueColor` uses `ai.JSLower`, as `terminalcaps.go` does (D603),
and the two agree on 10,368 environments.

`Test:` `TestTerminalDetectsTrueColor`.

### D634

**The stdio framing scan walks its buffer with an offset, and owns the buffer
locally across a callback.**

Memmoving the tail per line was quadratic (32,000 messages: 633 ms to 128 ms).
The scan keeps a local buffer and offset, so a re-entrant `Close` cannot cause an
out-of-range slice.

`Test:` `TestStdioHandleStdoutScalesLinearly` and
`TestStdioHandleStdoutSurvivesAReentrantClose`.

### D635

**Three block-lexer predicates follow marked's real regex, not a narrower
tokenizer test.**

U+2028 and U+2029 block a setext heading and let a `#` run interrupt a paragraph.
A whitespace-only last line stays in its paragraph. A 6,000-document
differential went from 60 mismatches to 6, all from one input that was already
recorded.

`Test:` `TestSetextUnderlineFollowsTheLHeadingLookahead`.

### D636

**An overflow recovery that continues records the failed response for the model
router.**

When overflow recovery will retry, the branch sets `routeFailure`, as
`_checkCompaction` sets `_failedResponse`.

`Test:` `TestCheckCompactionOverflowError`.

### D637

**An unknown context window skips threshold compaction.**

Upstream's `_checkCompaction` would compact at every boundary with
`contextWindow ?? 0`. The port applies the `contextWindow <= 0` guard upstream
uses on its other path. `TestCheckCompactionSkipsAnUnknownContextWindow`.

### D638

**An object-level dependency error follows the reference's merged map.**

`explain.ts` walks a spread of `dependentRequired` and `dependencies` in
`Object.keys` order. `explainDeps`, `dependentSchemaOrder` and `dependencyOrder`
reproduce that order and override; validation is unchanged.

Test: `TestValidateToolArgumentsKeepsObjectEntryOrder`.

### D639

**A loopback callback answers only a GET, and a settled sign-in is not settled twice.**

The Anthropic and Radius loopback servers now answer only GET, refuse a second
settlement and send `no-store`. Anthropic checks the settled flag before the
state (409 rather than 400, browser-only). The shared ChatGPT success text stays
(`TestOAuthCallbackPagesMatchTheSharedServer`).

Test: `TestRadiusCallbackServerAcceptsOnlyGet`,
`TestAnthropicCallbackServerAcceptsOnlyGetAndHandlesOnce`.

### D640

**A sampling parameter that names a request field keeps that field's slot.**

Upstream's request literal always declares `prompt_cache_key` and
`prompt_cache_retention` at positions 4 and 5, so `Object.assign` keeps a
sampling extra with either name there. `MarshalJSON` opens both slots after
`stream` and drops any that stay unfilled, within 9% of the old cost.

Test: `TestBuildOpenAICompletionsParamsKeepsTheCacheKeySlots`.

### D641/D642

**A usage split serializes where its producer wrote it: after `cost` for a stream that assigns onto a finished literal, before `totalTokens` for a provider that builds one.**

The Anthropic, Bedrock and Mistral streams assign the splits after `cost`. The
Google, OpenAI and OpenRouter-image adapters write them inside the literal,
before `totalTokens`. `Usage` defaults to the first order, and
`UsageWithSplitsBeforeTotal` selects the second. A hand-built fast path makes a
usage marshal 7.4x faster.

Tests: `TestUsageWireOrderAppendsSplitsAfterCost`,
`TestUsageWireOrderWritesSplitsBeforeTotal`.

### D643

**A sparse content list keeps its holes, and a proxy event without `usage` keeps the accumulated one.**

A proxy `text_start` at a high index leaves holes, which `JSON.stringify` writes
as `null`. `ContentList` now round-trips a nil slot as `null`, where it used to
fail the whole list; a block with no `type` still fails (D554). A `done` or
`error` event without `usage` keeps the accumulated usage, a deliberate
defensive difference.

Test: `TestContentListMarshalsANilSlotAsNull`.

### D644

**A classifier result splits cached input out of its token counts, applies OpenRouter's billed cost, and reports the response id.**

The shared `classifierUsage` takes cached and cache-write tokens out of
`input_tokens`, as `parseClassifierUsage` does. The OpenRouter classifiers apply
the reported cost, and `ResponseID` serializes between `timestamp` and `usage`.
Fractional counts stay truncated (D512).

Tests: `TestClassifierUsageSplitsInputTokenDetails`,
`TestSystemOneOpenRouterClassifierAppliesReportedCost`, `TestSystemOneResponseIDKeyOrder`,
`TestSystemOneResponseIDOmitsAnEmptyID`.

### D645

**A code exchange refuses to send a redirect URI the authorization request did not use.**

`FlowOptions.AuthorizationRedirectURL` is checked before the client lookup and
uses the reference's message verbatim. The missing-client error now names both
causes. D259 is separate.

Tests: `TestCodeExchangeRejectsAnotherRedirectURI`,
`TestCodeExchangeMissingClientNamesBothCauses`.

### D646

**A faux stream recovers a throwing callback, and concurrent fetches of one deferred handle resolve once.**

Both faux goroutines recover into an error event, as upstream's `try` does
(D563). A per-entry `resolveMu` makes overlapping `fetchDeferred` calls resolve
once without a race, and each fetch streams its own copy.

Tests: `TestFauxStreamRecoversAThrowingCallback`,
`TestFauxDeferredConcurrentFetchesResolveOnce`.

### D647

**A Bedrock inference-profile ARN's region is recognised by the reference's pattern, not by splitting on colons.**

`bedrockARNRegion` uses `^arn:aws(?:-[a-z0-9-]+)?:bedrock:([a-z0-9-]+):`
verbatim. Splitting on `:` had accepted truncated, uppercase and malformed ARNs.

Test: `TestBedrockARNRegionFollowsTheReferencePattern`.

### D648

**A custom Vertex base URL sends no `projects/<project>/locations/<location>` prefix.**

`@google/genai` uses collection scope for a custom base URL, so the prefix is
emitted only for a `{location}` template or no base URL, and only with both a
project and a location. The rule was captured from the SDK with a stub fetch.

Test: `TestVertexRequestURLLayout`.

### D649

**A token response's `expires_in` is a JSON number, so a fractional lifetime must decode.**

The Anthropic, Radius, Vertex and Google AI Ultra token decoders used `int64`,
which rejected `3600.5` and the whole response with it. The fields are now
`float64`.

Tests: `TestOAuthTokenResponsesAcceptAFractionalExpiresIn`,
`TestRadiusTokenAcceptsAFractionalExpiresIn`,
`TestGoogleAIUltraRefreshAcceptsAFractionalExpiresIn`.

### D650

**The ChatGPT callback port answers an unknown path with its rendered error page.**

The mux registers `/` for the HTML 404 (D639); Go's plain-text 404 is gone.

Test: `TestChatGPTCallbackAnswersAnUnknownPathWithItsErrorPage`.

### D651

**A failed token request that sent no body reports the HTTP reason phrase.**

`tokenErrorDetail` follows `text || response.statusText`.

Tests: `TestOpenAITokenErrorsNameTheReasonPhraseWithoutABody`.

### D652

**The OAuth callback pages carry the pinned revision's coloured logo.**

Upstream `233f17440` switched to the three-colour SVG. The old test compared the
page with the port's own constant, so the regression test pins the reference
text instead.

Tests: `TestOAuthPageUsesTheColouredLogo`, `TestOAuthPageHTML`.

### D653

**A failed first session write keeps the file unclaimed, so a later appearance is still seen.**

`sessionWriteState.absent` was cleared before the write ran. It is now cleared
only on success, so the next save claims the file exclusively and
`SessionFileAppeared` stays truthful.

Tests: `TestFailedFirstWriteKeepsTheFileAbsent`.

### D654

**The legacy edit fold keeps `edits` where the caller put it.**

`prepareEditArguments` returns `{ ...rest, edits }`; the spread copies `edits`
before the explicit property overwrites its value, and a JavaScript object keeps
the first insertion position of an existing key, so folding a legacy
`oldText`/`newText` never moves `edits` to the end. Only a call without `edits`
appends it last. The port moved it to the end, which reordered the
`tool_execution_start` args byte for byte.

Tests: `TestPrepareEditArgumentsKeepsEditsInPlaceWhenFoldingLegacyFields`,
`TestPrepareEditArgumentsPreservesKeyOrder`.

### D655

**An invalid Meta device response prints the parsed body, not an empty object.**

`metaParsedBodyJSON` renders the parsed value (`null`, arrays, partial objects)
as `JSON.stringify(json)` does.

Tests: `TestMetaInvalidDeviceResponsePrintsTheParsedBody`.

### D656

**A failed import removes the copy it made, so no stray session is left behind.**

On a cwd error, `importSessionWork` removes the copy it created, as upstream
does.

Tests: `TestImportCwdFailureRemovesTheCopy`.

### D657

**Every started shell is tracked, and each exit path kills the surviving trees.**

`trackShellChild` and `KillTrackedShellChildren` port upstream's detached-PID
registry. `app.go` installs the sweep for shutdown, emergency exit and crash, so
a backgrounded `!` command no longer outlives pier.

Tests: `TestKillTrackedShellChildrenSweepsARunningShell`.

### D658

**A rejected detached slot still applies the settings the reload committed.**

`ReloadNow` has already committed, so the rejection path calls
`ApplyReloadedSettings` before restoring the editor.

Test: `TestReloadAppliesCommittedSettingsWhenDetachedWorkIsRejected`.

### D659

**The threads-unsupported check reads the error message, not the error body.**

`anthropicErrorMessage` reads `error.message` as the SDK does, instead of
grepping the body for "thread".

Test: `TestAnthropicMessageThreadsReadTheErrorMessageNotTheBody`.

### D660

**A `required` member must be a JSON string, not a value that decodes as one.**

`encoding/json` decodes a `null` member as `""`. `schemaRequiredMembers` checks
each member's own JSON type.

Test: `TestStrictSchemaRejectsANonStringRequiredMember`.

### D661

**A malformed schema is rejected, not a panic and not a hang.**

`decodeSchemaValue` panicked on `{"a":1,}`, spun on `[1,2` and accepted `{}}`. It
now returns errors and requires EOF, as D563 and D564 did for their paths.

Test: `TestValidateToolArgumentsRejectsMalformedSchemas`.

### D662

**A non-object `imageConfig` serializes as an empty config, not an error.**

`@google/genai` copies no members from a non-object, so
`googleDeveloperImageConfig` writes `{}`.

Test: `TestGoogleNonObjectImageConfigSerializesAsNoConfig`.

### D663

**A percent-encoded dot segment collapses like a literal one.**

The WHATWG parser decodes `%2e` before removing dot segments, so the Azure base
URL resolver now works on the decoded path.

Tests: `TestNormalizeAzureBaseURLResolvesEncodedDotSegments`.

### D664

**A `go` statement is never a loop-blocking finding; its body is a goroutine
finding.**

`internal/uiblock`'s `Find` skips `go` statements before classifying them, and
`FindGoroutines` classifies a non-pier callee.

Test: `TestGoToABlockingCallIsNotALoopFinding`.

### D665

**A deferred unlock holds its lock past the block it was written in, but not past
the function.**

`internal/lockcall` dropped a deferred unlock inside a nested block. The held
set now carries out of a block unless that block ends in `return`, `goto` or
`panic`. `TestNoCallbacksUnderLocks` stays clean.

Test: `TestDeferredUnlockInANestedBlockKeepsTheLockHeld`.

### D666

**A cancellation check runs only where the reference runs one.**

Cloudflare auth checks the signal only on the ambient-env path and reports
cancellation as an error, so a complete stored credential resolves despite an
abort.

Test: `TestCloudflareAuthResolvesACompleteCredentialDespiteAnAbort`.

### D667

**An explicit `min_prompt_tokens: null` still selects a tier.**

Upstream skips only `undefined`, and `null` coerces to `0`. The override records
presence, so a null threshold becomes a tier at 0.

Test: `TestOpenRouterModelCostKeepsATierWithANullThreshold`.

### D668

**An empty Anthropic env variable counts as absent, because the reference tests
truthiness.**

An empty `ANTHROPIC_AUTH_TOKEN` sent `Bearer ` and shadowed the API key. Each
branch now requires a non-empty value.

Test: `TestAnthropicAPIKeyAuthRequiresNonEmptyFederationIDs`.

### D669

**A background query that timed out leaves the waiter queue, so the next query is
settled by its own reply.**

`QueryBackground` (pier-only, D307) left a timed-out waiter queued, so every
later reply went to the wrong query. The timeout removes its waiter, and replies
skip expired ones.

Test: `TestTimedOutBackgroundQueryLeavesTheQueue`.

### D670

**`GetTerminalTheme` reports the terminal's current classification, not a value
captured when the controller was built.**

The method reads the global, as upstream does, so an OSC 11 reply that bypasses
the controller is still seen.

Test: `TestGetTerminalThemeFollowsTheTerminalReport`.

### D671

**An ASCII search takes a literal scan instead of a Unicode case-folding
regexp.**

Go's `(?i)` Unicode fold cost 13 ms per keystroke inside the render loop.
`findFoldIndexes` scans literally when the corpus and query are both ASCII:
5.78 ms to 0.36 ms, against 1.55 ms upstream. Non-ASCII input keeps the regexp.

Test: `TestAltScreenSearchASCIIQueryUsesALiteralScan` (checks the
`foldCompilations` counter, not a clock).

### D672

**A failed implicit-trust save after `/reload` reports a warning, not an error.**

`TrustCrashWiring.ShowWarning` and `warnTrustSave` follow upstream's
`showWarning`, falling back to `ShowError`.

Test: `TestImplicitTrustSaveFailureIsAWarning`.

### D673

**A model-catalog refresh is reported as a timeout only when this caller's own
deadline expired.**

`timedOut` tests only `DeadlineExceeded`, as upstream tests only its own timer.
Another waiter's cancellation is no longer a timeout.

Test: `TestHandleModelCommandReportsOnlyItsOwnTimeout`.

### D674

**A slice-backed component still compares as the same value, so removing it
works.**

D627's "changed" reading is wrong for identity: `RemoveChild` missed such a
child and the message grew on every rebuild. `sameComponent` compares directly
when the type is comparable and otherwise uses `sameSliceBacked` (data pointer,
length, capacity), at 0.9 ns.

Test: `TestCustomMessageRebuildReplacesASliceBackedComponent`.

### D675

**Every countdown tick repaints the owner loop.**

Upstream calls `requestRender()` after each tick, while the port never did, so
the retry and selector countdowns froze. `CountdownTimerHost` gained an optional
`RequestRender`.

Test: `TestCountdownTimerRequestsARenderOnEveryTick`.

### D676

**`/tree` opens with the saved filter mode and the entry it was re-opened on.**

`ShowTreeSelector` dropped `treeFilterMode` and the initial selection. Both are
now read on the owner loop and passed to `NewTreeList`.

Test: `TestTreeSelectorOpensWithTheSavedFilterMode` and
`TestTreeSelectorPreselectsTheRequestedEntry`.

### D677

**A scoped-model toggle keeps the row it was made on selected.**

Upstream clamps the index; the port reset it to 0 while a query was active.

Test: `TestScopedModelsSelectorKeepsTheToggledRowSelected`.

### D678

**A key repeated in an MCP call's JSON is one argument, not two.**

The header records a key at its first occurrence with the last value, as a
parsed JS object does.

Test: `TestMcpToolCallShowsEveryArgument`.

### D679

**A theme palette index may be spelled as a JSON float.**

JSON Schema `integer` accepts `1.0` and `1e2`. `ColorValue.UnmarshalJSON`
decodes a `float64` and requires an integral value.

Test: `TestThemeValidationAcceptsIntegralFloatsAsPaletteIndices`.

### D680

**A streaming write preview re-highlights every line after a theme switch.**

The incremental path of pier's highlight cache (D238) ignored theme changes past
the 50-line prefix. A theme change is now a full miss, as on the complete path
(`TestWriteCallRebuildsHighlightAfterAThemeChange`).

Test: `TestWriteCallStreamingRebuildsHighlightAfterAThemeChange`.

### D681

**A catalog refresh's provisional auth entry is written for a virtual-only provider.**

Reserved; no code change yet. Upstream's `!recomposeProvider(id)` means "no real
provider behind this id". The port tests `GetProvider` after recomposing, so the
check is always true and the block is dead. The synchronous
`queueAvailabilityRefresh` covers it today; making that refresh async would
expose the gap.

### D682

**An oversized OSC color channel becomes a zero channel, not a NaN one.**

The reference returns `NaN` for a channel of 256 or more digits. Pier's `int`
channel uses 0, so `TerminalAppearance` says dark where upstream falls through
to light. Fixing that needs a nullable channel type, which real terminals never
exercise.

Tests: `TestParseOscColorResponseToleratesALongChannel`.

### D683

**An empty model id suppresses the read card's image warning.**

Upstream tests `unsupportedBy` by truthiness, so the renderer also tests for an
empty string. The detail is still stored.

Test: `TestReadCardStaysQuietWhenTheModelIDIsEmpty`.

### D684

**SIGSTKFLT and SIGPWR keep Node's names by living in a platform-gated map.**

Those constants exist only on linux and android, so they live in
`processsignal_extra_linux.go`, with an empty twin elsewhere. Signals 16 and 30
now report Node's names instead of Go's prose.

Test: `TestProcessSignalNameUsesNodeNamesOnLinux` (linux/android-tagged).

### D685

**`WebURL` serializes a web URL with WHATWG special-scheme normalization.**

`WebURL` preprocesses input whitespace, treats backslashes before a query or
fragment as path separators, and serializes through `whatwgurl.Serialize`, so
the scheme and host are lowercased, the default port is dropped, and dot
segments are resolved on the escaped path. Its query is percent-encoded with
the WHATWG special-query set. A missing host and a malformed percent escape are
still rejected, and a Unicode host keeps its spelling instead of being
converted to punycode.

Tests: `TestWebURLEncodesTheQueryLikeWHATWG`,
`TestWebURLCanonicalizesSpecialSchemeLikeWHATWG`.

### D686

**A startup timing is the difference of two floored milliseconds.**

`core/timings.ts` subtracts two `Date.now()` integers, while the port truncated
the difference and so came out a millisecond short per mark. Both endpoints are
now truncated first.

Test: `TestTimingsMatchesDateNowFlooring`.

### D687

**A custom session entry takes the configured output pad.**

`NewCustomEntryComponent` takes the pad and exposes `SetOutputPad`. As upstream,
only the panic-fallback Box uses it.

Test: `TestCustomEntryTakesTheConfiguredOutputPad`.

### D688

**A tool result that pre-renders nothing leaves no exported member.**

Upstream writes an entry only `if (rendered)`. The export no longer leaves
`"<id>":{}` when both result renders are empty, and a call-only entry is kept.

Test: `TestExportedToolHTMLOmitsAResultThatRendersNothing`.

### D689

**The resume command prints the agent directory as an absolute path.**

`resolvedAgentDir` applies `filepath.Abs` to a relative `PI_CODING_AGENT_DIR`,
as `resolvePath` does.

Test: `TestFormatResumeCommandResolvesARelativeAgentDir`.

### D690

**The loop-blocking gate classifies `encoding/json/v2` as CPU-bound JSON.**

`internal/uiblock` had no entry for `jsonv2.Unmarshal` or `Marshal`, which pier
uses on the session and message paths. Both are added.

Test: `TestAnalysisFindsBlockingPaths`.

### D691

**A suspended process ignores SIGINT until it resumes.**

`suspendProcess` sinks SIGINT from SIGTSTP until SIGCONT, as `handleCtrlZ` does,
so Ctrl+C does not kill a stopped pier.

`Test: TestSuspendIgnoresSigintUntilResumed`

### D692

**The browser launcher detaches on Windows too, unlike the clipboard helper.**

`open-browser.ts` always detaches, while the clipboard skips win32.
`detachBrowserCommand` sets `CREATE_NEW_PROCESS_GROUP` on Windows (verified only
by the compiler).

Test: `TestOpenBrowserDetachesIntoItsOwnSession`

### D693

**The daxnuts easter egg is not ported: the pin removed it.**

Upstream `1c1e9c0ef` deleted it. The component, its payload and both triggers are
removed.

Test: `TestDaxnutsTriggerIsGoneAfterThePin`

### D694

**Every session replacement inherits the outgoing manager's write queue.**

Each replacement path rewires the old manager's `offloop.Queue` with
`SetWriteQueue` and drains it in `teardownCurrentSession`, so writes never fall
back to the UI thread.

Test: `TestSwitchSessionKeepsTheWriteQueue`, `TestSessionNewKeepsTheWriteQueue`

### D695

**A fractional `outputPad` is not zero, so it leaves the default padding.**

`getOutputPad` tests `=== 0`. A fraction such as `0.4` is now rejected, leaving
the default 1, instead of truncating to 0. This is unlike D546's floored members.

Test: `TestGetOutputPadDoesNotTruncateAFractionToZero`

### D696

**A coerced session timestamp writes ISO 8601's expanded year.**

A year outside 0000–9999 renders as `toISOString` does (`+010000-…`), so it
still parses.

Test: `TestCoercedTimestampUsesISOExpandedYears`

### D697

**A label stamp that does not format adds no blank column.**

The trailing pad is applied only when the stamp formatted.

Test: `TestTreeLabelTimestampAddsNoBlankWhenTheStampDoesNotFormat`

### D698

**A Bedrock image payload decodes the way `atob` decodes it.**

`createImageBlock` uses `atob`, so the payload decodes with `atobDecode` (D630),
which accepts unpadded and spaced base64.

Test: `TestBedrockImagePayloadDecodesLikeAtob`

### D699

**Two other base64 fields decode the way Node decodes them, not strictly.**

The Bedrock redacted reasoning uses `atobDecode`, and grep's rg `bytes` uses
`DecodeImageBase64` (`Buffer.from`).

Test: `TestBedrockRedactedContentDecodesLikeAtob`
Test: `TestDecodeRgTextDecodesLikeBufferFromBase64`

### D700

**`atob` rejects the base64url alphabet, so the port does too.**

D630 had mapped `-`/`_` onto the standard alphabet, but `atob` throws on them,
so a base64url JWT yielded an account id. The mapping is removed (21,554 cases,
0 mismatches). `DecodeImageBase64` stays permissive (D699).

Test: `TestAtobDecodeRejectsTheURLSafeAlphabet`

### D701

**A zero reasoning count inside the details block falls through to the
top-level count.**

Upstream chains these with `||`, so a details `0` falls through to the top-level
`reasoning_tokens` (#12110, Copilot). The cache-read chain keeps `??`.

Test: `TestOpenAICompletionsReadsTopLevelReasoningTokens`

### D702

**An http(s) URL with no host, or a port outside 0-65535, is not a trusted
metadata endpoint.**

`safeUrl` now requires a hostname, a port in range and no WHATWG forbidden host
code points, as `URL.canParse` does. Pier remains stricter on some inputs, which
fails closed.

Test: `TestParseAuthorizationServerMetadataTrustsOnlyHTTPURLs`

### D703

**`canonicalMcpServerURL` normalizes the host the way `String(new URL(...))` does.**

`normalizeURLHost` collapses legacy IPv4, IDNA-encodes, and compresses IPv6, so
spellings of one server share credentials (D543 handled the path half). A
4,000-case differential agrees. D704 closes the escaped-host gap.

Test: `TestCanonicalMcpServerURLMatchesNewURL`

### D704

**`parseHTTPURL` decodes a percent-escaped host the way WHATWG parsing does.**

The authority is decoded before `url.Parse`: lowercased, forbidden code points
refused, UTF-8 required. 112 hostile-host probes match.

Test: `TestParseHTTPURLMatchesWHATWGDiagnostics`

### D705

**`ValidateXaiVerificationURI` returns the WHATWG serialization the reference stores.**

`normalizeOAuthHTTPURL` strips whitespace, decodes host escapes, checks the port,
IDNA-encodes and returns `whatwgurl.Serialize`, the value `url.href` gives.

Test: `TestValidateXaiVerificationURIReturnsTheWHATWGSerialization`

### D706

**A GitHub Enterprise domain with a port above 65535 is refused.**

`NormalizeGitHubDomain` checks the port range first, as `new URL` does. Other
host spellings are left alone because they reach the same host (D703, D705).

Test: `TestNormalizeGitHubDomain`

### D707

**A loopback redirect URI may spell its host any way the parser canonicalizes.**

`isLoopbackRedirectUri` compares the canonical `hostname`, so `127.1` and
`[0:…:1]` count. `whatwgurl.CanonicalizeHost` and `DecodeHostEscapes` do the
same, and the near-misses are still refused.

Test: `TestIsLoopbackRedirectURIHostCase`

### D708

**A pasted authorization code with a malformed percent escape is kept.**

`URLSearchParams` leaves `%zz` as written, while Go dropped the pair.
`urlSearchParamsGet` follows URLSearchParams for Anthropic and OpenRouter.

Test: `TestParseAuthorizationInput`

### D709

**Context usage under a virtual selection is measured against the physical model.**

`_limitsModel()` is the physical model of the latest response. `limitsModel`
ports it for `GetContextUsage`, so a virtual model with no window reports usage.
Auto-compaction still skips virtual selections.

Test: `TestGetContextUsageUsesThePhysicalModelForAVirtualSelection`

### D710

**The image resize profile comes from the model the request runs against.**

Both resize sites use `limitsModel()` (D709), so the routed model's
`inputLimits` apply.

Test: `TestPromptResizeProfileUsesThePhysicalModelForAVirtualSelection`

### D711

**A huge grep `context` count is clamped before the integer conversion.**

The value is clamped to `Number.MAX_SAFE_INTEGER` before the int64 conversion;
`9.3e18` used to wrap and drop `--context` entirely.

Test: `TestGrepToolClampsHugeContextToMaxSafeInteger`

### D712

**A frontmatter block with a duplicate key rejects the file.**

The `yaml` package throws on duplicate keys, so `ParsedFrontmatter.Err` makes the
skill and template loaders drop the file with a warning.

Tests: `TestParseFrontmatterReportsADuplicateKey`,
`TestLoadSkillsRejectsADuplicateKey`

### D713

**A theme menu entry says `automatic`, not `Automatic`.**

Both strings are lowercase in the pin. The golden loader's patch that hid the
difference is removed.

Test: `TestSettingsSelectorHelpers`

### D714

**A POSIX bracket expression inside a glob class matches its Unicode class.**

minimatch expands `[[:alpha:]]` and its siblings to Unicode property sets.
`matchClass` now does too; under nocase, `upper` and `lower` accept any cased
letter.

Test: `TestMatchGlobAgainstMinimatch`

### D715

**A legacy mouse report is complete at six UTF-16 code units, not six runes.**

`isCompleteSequence` measures `ai.JSLength`; the alt-screen parser keeps D49's
astral limitation.

Test: `TestStdinBufferMouseEvents`

### D716

**An integer-like provider id leads `GetProviderIDs` in ascending order.**

The recovered file order goes through `jsnum.ObjectKeyOrder`, as JS object key
order does.

Test: `TestModelConfigProviderIDSortOrder`

### D717

**A persisted `compaction.modelOverrides` keeps the file's key order.**

`SettingsCompaction` records file order and `orderedModelOverrides` writes it
back, so a save no longer alphabetises the map.

Test: `TestSettingsCompactionModelOverridesKeepFileOrder`

### D718

**A proxy SSE payload is trimmed the way `String.prototype.trim` trims.**

`ai.JSTrim` keeps NEL and strips a BOM.

Test: `TestProxyTrimsLikeJSTrim`

### D719

**`AWS_CONFIG_FILE` and `AWS_SHARED_CREDENTIALS_FILE` redirect only their own file.**

As in `@smithy/core`, the two paths resolve independently and both are always
loaded.

Tests: `TestAWSCredentialsFileRedirectKeepsTheConfigFile`,
`TestAWSConfigFileRedirectKeepsTheCredentialsFile`

### D720

**An interactive auth prompt is trimmed the way `String.prototype.trim` trims.**

The sign-in prompt, `--provider` and `--model` use `ai.JSTrim`.

Tests: `TestSelectInTerminalTrimsTheAnswerLikeStringTrim`,
`TestValidateAuthCommandArgsTrimsLikeStringTrim`

### D721

**An image fallback's `file://` link is the URL Node's `pathToFileURL` builds.**

The link encodes `~`, resolves dot segments and collapses slashes, as
`pathToFileURL` does (`whatwgurl.ResolvePath`).

Test: `TestPathToFileURLMatchesNode`

### D722

**A `file://` URL is built by the shared `node:url` body, not by hand.**

The body moves to `whatwgurl.FileURL`, and `coding/paths.go` keeps the Windows
arms (D721).

Test: `TestPathToFileURLMatchesNodeUnix`, `TestPathToFileURLMatchesNode`

### D723

**A oneOf/anyOf tie is broken by the first error path's UTF-16 length.**

`explain.ts` compares `path.length`; the port compared bytes and blamed the wrong
branch on astral keys. It now uses `ai.JSLength`.

Test: `TestPiUnionTieBreakCountsUTF16Units`

### D724

**A git HEAD file and `symbolic-ref` output are trimmed the way JS `trim` trims.**

`resolveGitBranch` and `ResolveGitBranch` use `ai.JSTrim`, so NEL and BOM decide
the branch as they do upstream.

Tests: `TestFooterDataProviderTrimsHEALLikeStringTrim`, `TestResolveGitBranchUsesStringTrim`

### D725

**The TruncatedText and Loader rows are a generated fixture, not a hand-committed one.**

`tui/testdata/select_golden.txt` had no generator. Its unique rows moved to
`tui/testdata/truncated-loader`, whose `generate.mjs` regenerates them from the
pin.

Tests: `TestTruncatedTextAgainstUpstreamGolden`, `TestLoaderAgainstUpstreamGolden`

### D726

**A connection close waits for an in-flight MCP token refresh to save.**

Upstream awaits `McpAuthProvider.settled()` in `close()`.
`oauthAdapter.Settled` waits for the in-flight refresh, bounded at five seconds
(pier's own limit), so a rotated grant is saved.

Tests: `TestOAuthAdapterSettledWaitsForAStoredRefresh`,
`TestMcpServerConnectionCloseWaitsForATokenRefresh`

### D727

**A stored empty thinking level is kept and clamped, not replaced by the default.**

`sdk.ts` chooses the arm by `hasThinkingEntry` alone, so a stored `""` is clamped
to the first available level. Pier now does the same.

Tests: `TestCreateAgentSessionKeepsAStoredEmptyThinkingLevel`

### D728

**`yankPop` clamps its removal start instead of slicing it negative.**

`SetValue` can leave the cursor below the yank length, and a Go negative slice
panics. The start is now `max(0, …)`, like `slice`.

Test: `TestInputYankPopClampsLikeJSSlice`

### D729

**A non-vision image downgrade keeps a block type it does not know.**

`replaceImagesWithPlaceholder` pushes non-image blocks unchanged, but the port
turned an `OpaqueContent` block (D554) into empty text. The generator and Go
projections are now symmetric.

Tests: `TestTransformImageDowngradeMatchesReference`

### D730

**A context estimate weighs a block type it does not know, and tells a missing
tool argument from a null one.**

`estimateMessageTokens` weighs any other block as a tool call, and
`safeJsonStringify` writes `"undefined"` (9 characters) for an absent value.
`OpaqueContent` (D554) now takes the default arm, and a nil argument counts as
`"undefined"`. A nameless unknown block counts as empty rather than throwing.

Tests: `TestEstimateMessageTokensCountsAnUnknownAssistantBlock`,
`TestEstimateMessageTokensDistinguishesAnAbsentArgumentsMember`

### D731

**The tmux capability probe gives up after 250 ms on the clock, not just by
cancelling the child.**

`Output()` waits for pipe EOF, so a descendant holding stdout stalled startup for
3 s (Node: 254 ms). The probe now selects on the result against `ctx.Done()`.

Tests: `TestTmuxForwardsHyperlinksGivesUpAtTheTimeout`

### D732

**A row or column percentage divides before multiplying, as the reference
writes it.**

`tui.ts` computes `floor(maxRow * (p/100))`. `percentPosition` multiplied first,
and the two differ on 86 pairs (29% of 100 rows). `percentOf` already matches
`parseSizeValue`.

Tests: `TestOverlayPercentPositionMatchesTheReferenceOrder`

### D733

**The PATH lookup gives up after its timeout on the clock, not only when the
context fires.**

This is D731 in `findExecutableOnPath`, which every shell spawn runs: a `which`
grandchild held stdout for 3 s. `cmd.WaitDelay` now bounds it to the budget.

Tests: `TestFindExecutableOnPathGivesUpWhenAGrandchildHoldsStdout`

### D734

**An OAuth scope string is split on JavaScript's `\s`, not on Go's Unicode space
set.**

NEL and BOM flipped the direct-token-scope gate in both directions. The split
uses `ai.JSSplitWhitespace` (D599).

Tests: `TestOpenAIChatGPTCredentialSplitsScopesOnJavaScriptWhitespace`

### D735

**The stored-credential listing sorts provider ids by UTF-16 code units.**

`.sort()` compares UTF-16 units, so the listing uses `compareUTF16` (D473).

Tests: `TestAuthLogoutListsStoredProviderIDsInUTF16Order`

### D736

**The session listing orders file names by descending locale collation.**

`b.localeCompare(a)` is descending root collation, which
`scanSessionDirWithProgress` now uses (`CompareRootCollation`, D257).

Tests: `TestScanSessionDirOrdersNamesByDescendingLocaleCollation`

### D737

**The login provider listing sorts ids by UTF-16 code units.**

This is D735 for `auth login`'s `Providers:` hint, using `compareUTF16`.

Tests: `TestAuthLoginListsProviderIDsInUTF16Order`

### D738

**The keybinding migration orders extra keys by UTF-16 code units.**

The migrated file (D454) sorts its extra keys with `coding.CompareUTF16`.

Tests: `TestMarshalKeybindingsSortsExtrasByUTF16Order`

### D739

**A LaTeX bare argument keeps an astral character whole.**

Upstream indexes one UTF-16 unit and splits a surrogate pair. A Go string cannot
hold a lone surrogate (D253, D499), so the port keeps the whole rune. BMP input
agrees.

Tests: `TestLatexKeepsAnAstralArgumentWhole`

### D740

**A link label is lowercased before its whitespace is collapsed.**

marked lowercases first. Collapsing first could make a sigma look word-final
(`ς` instead of `σ`). A 941-label differential went from 3 mismatches to 0.

Tests: `TestLinkLabelLowercasesBeforeCollapsingWhitespace`

### D741

**A frontmatter block indented with a tab rejects the file.**

`yaml` throws `Tabs are not allowed as indentation`, and the parser now sets
`Err` so both loaders reject the file (D712). A tab inside a value stays legal.

Tests: `TestParseFrontmatterRejectsTabIndentation`

### D742

**A scheme allowlist folds ASCII case, not Unicode case.**

JavaScript's `/i` without `u` folds ASCII only, but Go's `(?i)` maps `ſ` to `s`.
That made `httpſ://` a live export link and `inſufficient_quota` retryable.
Patterns now spell out ASCII pairs, and `expandASCIIFolding` rewrites classes.
Exhaustive differentials show 0 divergences.

Tests: `TestAnsiToHTMLRejectsANonASCIISafeScheme`,
`TestNormalizeWindowsShellPathRejectsANonASCIIDriveLetter`,
`TestProviderErrorPatternsFoldASCIIOnly`

### D743

**A reference `\s` means JavaScript's whitespace set, not Go's.**

RE2's `\s` is ASCII only. The changelog link and header patterns, the
latest-version notice, the export `rgb()` parse and the retry patterns now
interpolate `ai.JSWhitespaceClass`. Exhaustive differentials show 0
divergences.

Tests: `TestNormalizeChangelogLinksRejectsAUnicodeSpacedTarget`,
`TestParseChangelogAcceptsUnicodeSpaceAfterTheHeaderMarker`,
`TestChangelogLatestVersionAcceptsUnicodeSpace`,
`TestAdjustBrightnessAcceptsUnicodeSpacesInAnRGBColor`,
`TestProviderErrorPatternsUseJavaScriptWhitespace`

### D744

**A failed availability pass leaves the snapshot alone.**

Upstream assigns the snapshot only after all three reads succeed. A failed
credential list used to blank `StoredProviders`. It now keeps the old snapshot
and calls `recordFullAvailabilityError`.

Tests: `TestModelRuntimeFailedCredentialListKeepsSnapshot`

### D745

**An image model's `imageOutput` rate survives `models.json`.**

`ModelsJSONCost` and `ModelsJSONCostOverride` carry `ImageOutput *float64`, with
`??` semantics. It is not on tier rates, which matches `ModelCostTierSchema`.

Tests: `TestApplyModelOverrideKeepsImageOutputCost`,
`TestModelFromJSONKeepsImageOutputCost`

### D746

**Every reference compat field is settable from `models.json`.**

`supportsReasoningReplay`, `imageInput` and `sendImageOptInHeader` were missing
from both `ModelsJSONCompat` and `compatFields`. All 47 keys are present now.

Tests: `TestModelConfigKeepsEveryCompatField`

### D747

**A non-finite quotient is not an integer multiple.**

`math.Trunc(+Inf) == +Inf` let an overflowing `multipleOf` quotient pass. As in
`checks.ts`, finiteness is now tested first.

Tests: `TestValidateToolArgumentsMatchesPiSchemaProbes`

### D748

**`format: "regex"` is validated by RE2, so its verdict differs from the reference in both directions.**

`IsRegex` asks V8's `/u` parser. RE2 rejects lookaround, backreferences and some
escapes, but accepts POSIX classes and inline flags (16 of 38 cases). Fixing
that needs an ECMAScript engine (as D303 decided), and no built-in schema uses
the format. Pinned by `TestFormatRegexVerdictsDivergeFromJavaScriptAsRecorded`.

### D749

**A coercion's case fold is JavaScript's `toLowerCase`, not Go's `strings.ToLower`.**

`"undefİned"` lowered to `undefined` in Go and was accepted. All five coercion
folds use `ai.JSLower`.

Test: `TestValidateToolArgumentsMatchesPiSchemaProbes`

### D750

**A case-insensitive name comparison folds with JavaScript's `toLowerCase` when the folded value selects behaviour.**

The Claude Code tool-name helpers and the Gemini id folds use `ai.JSLower`, so
`İ` no longer matches the wrong tool or picks the wrong thinking control.

Tests: `TestClaudeCodeToolNamesFoldLikeJavaScript`,
`TestUsesGoogleThinkingLevelFoldsLikeJavaScript`

### D751

**The models-store read cache is never evicted by a store opened on another path.**

Upstream fills the shared slot only while it is empty. The port overwrote it,
so every later read re-parsed the file (138 µs to 5.6 µs).

Test: `TestFileModelsStoreKeepsItsSharedReadStateAfterAnotherPath`

### D752

**A slash-separated provider prefix is chosen by the longest raw provider id, not the longest trimmed one.**

`splitProviderPrefix` compares raw id lengths, so a padded provider id now
resolves as upstream does (17 of 17 references match).

Test: `TestSplitProviderPrefixKeepsTheLongestRawProvider`

### D753

**A streamed SSE event is compared and parsed the way the openai SDK does, with no trim.**

The SDK compares `[DONE]` exactly and throws on malformed JSON.
`iterateOpenAIChunks` now does both, so a truncated event fails the response
instead of ending it quietly.

Test: `TestOpenAIChunkParserKeepsTheDoneSentinelExact`, `TestOpenAIChunkParserRejectsMalformedJSON`

### D754

**A non-numeric cached-token count reports zero instead of leaking through as a string.**

Upstream's `??` chain lets `"9"` become `cacheRead: "9"` and a concatenated
total. Pier's `int64` usage cannot represent that, so the count is 0, as D508
decided.

Test: `TestParseChunkUsageDoesNotWrapHugeCacheOrTotalCounts`

### D755

**The qwen-token-plan providers are named "... Team ...", as the reference spells them.**

Both the name and the auth name now include `Team`. Every other spec was checked
and matches.

Test: `TestBuiltinProviderSpecs`

### D756

**The RGI ZWJ sequence table is pinned by bisectable count and digest, not a floor.**

A floor of 1,500 let 90 deleted sequences pass. The test pins the count (1,614)
and the SHA-256, and the data matches ICU 78.3 exactly.

Test: `TestRGIEmojiZWJTable`

### D757

**The four hand-enumerated emoji range tables are pinned by a digest of their expanded code-point sets.**

A range widened by one code point kept its count and passed. The test now hashes
each expanded set, and all four match ICU 78.3 exactly.

Test: `TestEmojiRangeTables`

### D758

**The SigV4 canonical query string sorts the encoded names and values, not the decoded ones.**

`@smithy/signature-v4` escapes before sorting, and `%` sorts below letters, so
`canonicalizeAWSQuery` now encodes first.

Test: `TestCanonicalizeAWSQuerySortsEncodedNamesAndValues`

### D759

**A device-code interval keeps its fraction, because the reference multiplies a JavaScript number before flooring.**

The intervals are `*float64` end to end, using `floor(seconds * 1000)` with a
1 s minimum, so `2.7` polls at 2700 ms. `TestOpenAICodexDeviceIntervalUsesNumber`
now expects `1.9`.

Test: `TestDeviceCodeIntervalKeepsAFractionalInterval`

### D760

**The Kimi device-code interval keeps its fraction, like every other device flow.**

D759 missed Kimi's truncating local, which is now a `float64`.

Test: `TestKimiDeviceAuthorizationValidation`

### D761

**An auth-header name is folded with JavaScript's `toLowerCase`, not Go's `ToLower`.**

`hasRequestAuth` and `getClientAPIKey` use `ai.JSLower`, so `AUTHORİZATION` no
longer counts as auth. Keys from `http.Header` are ASCII and stay as they are.

Test: `TestHasRequestAuthFoldsTheHeaderNameTheJavaScriptWay`,
`TestGetClientAPIKeyFoldsTheHeaderNameTheJavaScriptWay`

### D762

**A capitalized first character uses the full Unicode upper mapping, not a 1:1 rune map.**

`toUpperCase` expands `ß` to `SS`, so `formatKeyPart` and
`formatAltScreenSearchKey` use the full mapping on a BMP first character (as
`charAt(0)` sees it).

Tests: `TestFormatKeyTextExpandsAFullCaseMapping`,
`TestAltScreenSearchKeyLabelCapitalizesTheFirstRune`

### D763

**An encoded slash is not a path-segment boundary, so a following `..` is not resolved.**

WHATWG resolves `%2e%2e` but does not decode `%2F`. `resolveDotSegments` walks
the escaped path and decodes each segment only to classify it.

Test: `TestNormalizeAzureBaseURLResolvesEncodedDotSegments`

### D764

**A discovery candidate URL is serialized from `issuer.origin`, so the host is lowercased.**

These candidates are request URLs, so `joinPath` serializes the origin (D541).
D324's protocol-relative case is unchanged
(`TestBuildAuthorizationServerDiscoveryUrlsNormalizesDotSegments`).

Test: `TestBuildAuthorizationServerDiscoveryUrlsSerializesLikeWHATWG`

### D765

**The authorization-server fallback URL is the WHATWG serialization of the server's origin.**

`String(new URL("/", serverUrl))` lowercases the host and drops the default port.
The fallback now uses `whatwgSerialize`.

Test: `TestDiscoverOAuthServerInfoSerializesTheOriginFallback`

### D766

**Every WHATWG *special* scheme drops its default port, not only http and https.**

The default-port tables in `whatwgurl` and `mcp/oauth` now cover ws 80, wss 443
and ftp 21. The two serializers otherwise stay separate on purpose.

Tests: `TestDefaultPortCoversEverySpecialScheme`,
`TestOriginDropsASpecialSchemesDefaultPort`,
`TestWwwAuthenticateDropsASpecialSchemesDefaultPort`

### D767

**The MCP OAuth loopback check compares the canonicalized host, as D707 already required elsewhere.**

`flow.ts` `loopback` compares a canonical `url.hostname`, so `loopback` runs
`whatwgurl.CanonicalizeHost` first and `parseWHATWGURL` decodes host escapes.
`deriveApplicationType` and `secureEndpoint` now treat `127.1`, `[0:…:1]` and
`loc%61lhost` as loopback. The near-misses stay refused.

Tests: `TestSecureEndpointLoopbackIsCaseInsensitive`,
`TestDeriveApplicationTypeFollowsSEP837`

### D768

**The callback route compares the WHATWG `pathname`, so a dot segment still reaches the handler.**

`pathname` resolves dot segments (including `%2e`) but keeps other escapes. The
handler applies `normalizeDotSegments` (D324, D543), so `/a/../callback` is
served and `/call%62ack` stays 404. All 16 paths match.

Test: `TestCallbackPagePlainText`

### D769

**A present-but-empty `content-type` renders as empty in the unsupported-type error, not as "missing".**

`type ?? "missing"` keeps `""`. `contentTypeName` checks the header map for
presence instead of using `cmp.Or`.

Test: `TestUnsupportedContentTypeMessageDistinguishesAnEmptyHeader`

### D770

**A reasoning-removal diagnostic keeps the reference's member order, not an alphabetical one.**

A sorted map wrote `action, id, reason, type`. The entry is now built in the
literal's order, `type, id, action, reason`, through `ai.MarshalJSON`.

Test: `TestResponsesRecordsReasoningRemovals`

### D771

**An `input_transformations` diagnostic keeps an empty string member, because `??` drops only null.**

The fields are now `*string`, so `""` survives and only null or absent is
dropped (a companion to D770).

Test: `TestAnthropicInputTransformationDetailsKeepsAnEmptyString`

### D772

**A completion notice neutralizes parentheses and newlines in the tool name, so it can be parsed back.**

Pier-only (D538). A server-named tool such as `my(tool)` produced a notice its
own parser rejected, so the frame stayed mounted. `noticeToolName` maps `()` and
line breaks to `-` for display.

Test: `TestParseCompletionNoticeRoundTripsEveryToolName`

### D773

**A full-output spill that cannot even be created reports why, instead of leaving the reason unset.**

A failure to create the spill file left `FullOutputError` empty while the model
was told about a path that did not exist. The error is now latched into
`tempErr`, as `bash.ts` reports it.

Test: `TestBashExecutorReportsAFailedSpillCreate`

### D774

**A run that left no assistant message still continues a queued message.**

`_handlePostAgentRun` returns `hasQueuedMessages()` when there is no message.
The port now continues through `Agent.Continue` instead of stranding the queue.

Test: `TestPostRunContinuesAQueuedMessageWithoutAnAssistantReply`

### D775

**A reassembled keyboard-protocol reply is forwarded whole, not as its bare tail.**

Upstream forwards the buffered head plus the fragment. The port forwarded only
`;2c`, which typed stray text. The other two arms already matched.

Test: `TestFilterInputSequenceForwardsAReassembledSplit`

### D776

**The pin is v1.8.0, and three upstream rendering fixes are ported with it.**

The pin moves from v1.7.0 to v1.8.0 (`867444aa`). Ported: the list `stylePrefix`
(`be59c5cff`), `Input.setValue` placing the cursor at the end (`35b9817da`,
which updates `TestTreeSelectorLabels`), and the shift-delete defaults
(`8dfd53c83`). `openrouter-images` was tracked in `TODO.md` at that pin.

Test: `TestMarkdownAgainstUpstreamGolden`

### D777

**A URL-safe base64 thought signature survives replay.**

The signature pattern admits `-` and `_` (`5531da4d6`, #12637). Otherwise the
signature was dropped and Gemini 3 answered 400. This also fixes
`TestConvertGoogleMessagesCrossModelThinking`.

Test: `TestConvertGoogleMessagesKeepsAURLSafeThoughtSignature`

### D778

**An exported HTML document's embedded assets are inserted literally, so `$$` survives.**

Upstream `41da1a524` stopped `$$` expansion. Go's `strings.Replace` never
expanded it, and the test keeps that pinned.

Test: `TestExportHTMLSubstitutesAssetsLiterally`

### D779

**An OpenCode Go request-body limit is a context overflow, not a transient error.**

`decoded body exceeds N bytes` (HTTP 400) is now an overflow pattern
(`e2e8a4fb2`, #12625), so overflow compaction runs instead of a retry.

Test: `TestIsContextOverflowRequestSizeStatus`

### D780

**A Bedrock `Throttling error:` message is retryable, and only when the prefix starts it.**

`^throttling error:` is now retryable (`84975815b`, #12573), so token throttles
retry. The overflow-suppression list stays separate.

Test: `TestRetryableBedrockThrottling`

### D781

**A signature-only `reasoning.text` delta is kept, and reasoning entries merge only within one `index`.**

`parseOpenAIReasoningDetail` (`a9ee7a358`) appends `text: ""` to a signature-only
delta and keeps the key order. Merges stay within one `index`.

Tests: `TestParseOpenAIReasoningDetailNormalizesSignatureOnly`,
`TestAppendOpenAIReasoningDetailPreservesKeyOrder`

### D782

**Every Gemini finish reason maps to an outcome, and a transient `MALFORMED_RESPONSE` is retried.**

Five missing reasons (already in the v1.7.0 enum) hit "Unhandled stop reason";
they now map to `error`. `provider stopped with: malformed_response` is retryable
(`db5ee1b18`), while `MALFORMED_FUNCTION_CALL` is not.

Tests: `TestMapGoogleStopReasonAndToolChoice`,
`TestRetryableGoogleMalformedResponse`

### D783

**An `@` path query reaches `fd` after a `--` separator, and its `./` prefix is dropped.**

Without `--`, a query such as `@--no-ignore` ran as an fd flag. `--` now precedes
a non-empty pattern (`4c13cc004`, #12719), and fd's `./` prefix is stripped.

Test: `TestAutocompleteFDTerminatesAFdQueryWithDoubleDash`

### D784

**WSL is one predicate, and it falls back to the kernel release.**

`coding.IsWSL` checks all three variables plus `/proc/version` (`e4ed3d610`), and
`UseWindowsKeybindings` routes through it, so a systemd WSL terminal gets
Windows keybindings.

Tests: `TestUseWindowsKeybindingsDetectsSystemdWSL`, `TestIsWaylandSessionAndWSL`

### D785

**A session opened by path adopts the current project's default directory, and a resume hint names the file when the ID cannot find it.**

Upstream `9063e9d1f`: a store session opened from another project uses the
current project's default directory, and the resume hint gives `--session <file>`
when the ID would not resolve. A directory outside the store keeps its placement
(D289), as checked by `coding.IsDefaultSessionDirOfAnyProject`.

Tests: `TestOpenedStoreSessionUsesTheCurrentProjectsDefaultDir`,
`TestOpenedArbitraryDirStaysDerived`,
`TestFormatResumeCommandResumesAnotherProjectsSessionByPath`,
`TestFormatResumeCommandUsesTheIDInsideTheSessionDir`

### D786

**OpenRouter's `native_finish_reason` is read: it is recorded, and a lone `MALFORMED_RESPONSE` becomes a retry.**

`native_finish_reason` is recorded as `RawStopReason`. `MALFORMED_RESPONSE` with
no visible text becomes a retryable error (`9b911b409`, `4bd98dd63`); there is no
allowlist of clean reasons.

Test: `TestStreamOpenAICompletionsOpenRouterNativeFinishReason`

### D787

**A loopback OAuth callback server is closed outright, because a preconnected socket makes `Shutdown` run out its whole deadline.**

A silent preconnect made `Shutdown` wait its full 1 s deadline and could answer a
later login. All four servers use `shutdownCallbackServer`, which calls `Close`
(`268d21d13`, #12724). The page is still delivered whole.

Test: `TestShutdownCallbackServerClosesAPreconnectedSocket`

### D788

**A Windows bash takes its command from an environment variable, because the Cygwin runtime truncates a quoted argv.**

Git Bash, MSYS2 and Cygwin cut argv at about 8 KB and exit 0. A new `"env"`
transport passes the command in `PI_BASH_COMMAND` (`4b9d057f0`, #12340), except
for WindowsApps and System32 launchers. All call sites use
`prepareShellCommand`. This is verified only by the compiler and the unit test.

Test: `TestWindowsBashUsesEnvTransport`

### D789

**A loaded skill copies its name and description out of the parsed frontmatter.**

Substrings pinned whole `SKILL.md` bodies (20 skills: 20.2 MiB retained, now
0.0), as `fad055892` fixed upstream. Only the skill path copies.

Test: `TestLoadSkillDoesNotRetainTheSkillFile`

### D790

**`auth print-api-key --model` finds a provider whose key is not stored in auth.json.**

The candidate filter also accepts `HasConfiguredAuth` (`e1efbcd64`), so an
environment key works with `--model`. `print-bearer-token` and `auth logout` are
unchanged.

Test: `TestResolveCredentialForPrintFindsAnEnvironmentKey`

### D791

**Navigating `/tree` to a user message summarizes that prompt, and returns its text even at the leaf.**

`CollectEntriesForBranchSummary` takes the new leaf (the prompt's parent), so the
prompt is summarized, and a prompt at the leaf still returns its text
(`12a7ca7ee`). An empty new leaf means the root.

Test: `TestNavigateTreeSummarizesTheSelectedPrompt`

### D792

**Under `screen`, 24-bit colour needs `TERM` to end in `-direct`; under `tmux` the inherited hint still counts.**

`d87e3273f` splits the branch so `screen` needs `-direct`, while `tmux` keeps the
`COLORTERM` hint. Both `tui` and `coding/terminalcaps.go` changed.

Tests: `TestTerminalDetectsTrueColor`, `TestDetectTerminalCapabilities`

### D793

**Printable-key decoding rejects DEL and C1, and every handler uses the one decoder.**

`isControlCodepoint` covers C0, DEL and C1 (`84eddd7bb`). `Input` and `TreeList`
use `DecodePrintableKey`, so modifyOtherKeys letters work. Two rows of
`tui/testdata/keys_golden.txt` were corrected against the pinned module.

Tests: `TestDecodePrintableKeyRejectsControlCodepoints`,
`TestInputAcceptsModifyOtherKeysPrintable`,
`TestTreeSelectorSearchDecodesPrintableKeys`

### D794

**An `upstream SSE stream failed` gateway error is retried.**

The retry list adds `upstream.?sse.?stream.?failed` (`e67240c1f`, #12605).

Tests: `TestRetryableProviderErrorsMatchRelayedGatewayWording`

### D795

**A lost terminal runs the shutdown's cleanup instead of exiting on the spot, and never cuts a running shutdown short.**

`HandleTerminalError` runs the SIGHUP cleanup and then exits 129, or arms a 5 s
deadline if a shutdown is already running (`402b2134e`, #12317). `UncaughtCrash`
records terminal codes as crashes. The extension half has no caller (D41).

Tests: `TestLifecycleTerminalErrorDuringShutdownDoesNotCutItShort`,
`TestLifecycleTerminalLostExitsAfterCleanup`, `TestLifecycleCrashPaths`

### D796

**`Input.SetValue` ends the edit in progress and is one undo step.**

`SetValue` clears `lastAction` and pushes an undo snapshot (`1baa42441`).
`TestInputYankPopClampsLikeJSSlice` now expects the value untouched.

Test: `TestInputSetValueResetsEditHistory`

### D797

**The built-in model defaults track the reference's current catalog.**

The defaults for opencode, openai, azure and openai-codex now match `a5b95c121`.
`TestDefaultModelPerProviderTracksCurrentModels` only compared the table with
itself.

Test: `TestDefaultModelPerProviderMatchesTheReference`

### D798

**A flash message hides on the render loop's frame deadline, not by its own timer.**

A flash carries an `expiresAt` deadline instead of a timer, and
`AltScreen.AnimationFrame` wakes at that deadline (an idle screen used to keep
`Copied!` forever). `setTimeout`'s 1 ms clamps are reproduced.

Tests: `TestFlashingScreenAsksForAFrameAtTheFlashExpiry`,
`TestExpiredFlashIsGoneAndRepainted`, `TestExplicitZeroFlashUsesTimerMinimum`,
`TestOversizedFlashDurationUsesJavaScriptTimerClamp`

### D799

**Right-click paste accepts copied files and images like Ctrl+V, including the clipboard path guards.**

Upstream `handleRightClickPaste` reads only clipboard text; pier routes right-click
through `handleClipboardPaste`'s file/image/text order too. On both paste paths,
`controlCharacterPath` rejects `\p{Cc}`, since a newline in bash mode would start
a second command; bash mode joins with `QuoteIfNeeded`; and the paths are padded
with a space beside non-whitespace text at the cursor, like upstream Ctrl+V.

Tests: `TestHandleRightClickPasteRejectsControlCharactersInFilePaths`,
`TestHandleRightClickPasteQuotesPathsInBashMode`,
`TestHandleRightClickPasteSpacesClipboardFilePaths`,
`TestCtrlVPasteRejectsControlCharactersInFilePaths`,
`TestCtrlVPasteShowsFilePathErrorWithoutImageFallback`,
`TestCtrlVPasteQuotesAndSpacesFilePaths`

### D800

**A provider's baseline and fetched model catalogs are merged once per publish, not on every read.**

`073b0bae8` (#12366) caches the merge. Pier rebuilt it per read (100 lookups:
8.65 s, now 91 ms; reference 8 ms). `setDynamicModels` resets the cache.

Test: `TestCreateProviderMergesModelsOncePerPublish`

### D801

**A session tree with a chain hanging off a parent cycle is still walked in finite time.**

D567's cut walked the parent chain forever on a chain into a loop. It now stops
at the first ancestor it has already cut.

Test: `TestBuildSessionTreeTerminatesOnAChainIntoACycle`

### D802

**A bad `models.json` reloads as a warning, not an error.**

`handleReloadCommand` uses `showWarning`, and the test now asserts the warning
channel (cf. D759, D796).

Test: `TestHandleReloadCommand`

### D804

**A `ModelsGetter` is read live, and only a static baseline is cached.**

D800's cache froze `remoteCatalogProvider`'s live getter. `currentModels` skips
the cache when a `ModelsGetter` is set, and
`TestCreateProviderMergesModelsOncePerPublish` still passes.

Test: `TestCreateProviderGetterSeesTheCurrentBaseline`

### D805

**The constructor fills an entirely unset compaction block, not one with a zero `reserveTokens`.**

Only `CompactionSettings{}` is defaulted, so `enabled:false, reserveTokens:0`
stays as written.

Test: `TestNewAgentSessionKeepsAZeroReserveToken`

### D806

**A malformed Mistral event reports the reference's message, not Go's unmarshal text.**

A shape-decode failure reports `Invalid Mistral streaming event`, as upstream
does.

Test: `TestMistralNonArrayChoicesReportsTheReferenceMessage`

### D807

**The cross-project session warning goes to stderr, like the session-id warning.**

Upstream's `console.log` runs after `takeOverStdout()`, so it writes to stderr.
The port's stdout line corrupted `--mode json`. It now uses `os.Stderr` (D241).

Test: `TestResumeSessionCrossProjectWarningGoesToStderr`

### D808

**`LoadModelConfig` strips the file's comments once, not once per scan.**

Three consumers each re-stripped `models.json`. It is now stripped once (470 KB:
320 ms to 150 ms, reference 22 ms; 6 KB: 3.51 ms to 2.31 ms). The test counts
`stripJSONCommentsCalls`.

Test: `TestLoadModelConfigStripsTheFileOnce`

### D809

**A spill file that cannot be *created* latches an error, from every caller.**

`ensureTempFileLocked` sets `spillErr` on a create failure, so `Snapshot`
reports it however the spill was reached (completing D773).

Test: `TestOutputAccumulatorLatchesAFailedSpillCreate`

### D810

**A configured `anthropic-beta` list is trimmed the way `String.prototype.trim` trims.**

`GetBetaFeatures` trims each feature with `ai.JSTrim` (D718), so BOM and NEL
behave as upstream.

Test: `TestGetBetaFeaturesTrimsLikeJSTrim`

### D811

**An Anthropic HTTP error follows the SDK's makeMessage rules.**

`anthropicAPIErrorMessage` mirrors the pinned SDK's `client.request` and `APIError.makeMessage`: a truthy top-level `message` is used directly (stringified when not a string), else a truthy parsed body is re-serialized, else the raw response text is used; only an empty result becomes `"<status> status code (no body)"`. JSON.parse number semantics apply (`1e400` stringifies as `null`). The openai helper keeps its own rule for the golden.

Test: `TestAnthropicAPIErrorMessageMatchesTheSDK`

### D812

**`withProgressToken` spreads non-object params into an object, as the reference does.**

`spreadIntoObject` reproduces `{...params}`: an array becomes index keys and a
string one key per UTF-16 unit (lone surrogates per D253).

Test: `TestWithProgressTokenSpreadsParamsLikeTheReference`

### D813

**The agent's `SystemPrompt` is refreshed at every transcript mutation, not only on `message_end`.**

Upstream derives the prompt from the transcript on every read. Pier stores it,
so `AppendMessages`, `SetMessages`, `Reset` and `processEvents` all call
`refreshSystemPromptLocked`; the HTML export had lost the prompt after a resume.

Test: `TestAgentStateSystemPromptFollowsTheTranscript`

### D814

**OpenRouter's `native_finish_reason` is compared the way `String.prototype.toLowerCase` compares it.**

`EqualFold` matched `malformed_reſponse` and triggered a retry. The comparison
now uses `JSLower`.

Test: `TestFlagOpenRouterEmptyStopLowercasesLikeJS`

### D815

**A deferred-transcript attach clamps `staleBelow` to the shrunken queue.**

The `pre.ready` attach path did not refresh first, so `staleBelow` could exceed
the queue length and a theme change during replay dereferenced nil.
`attachDeferredTail` now clamps it.

Test: `TestLazyTranscriptPrerenderReadyAttachKeepsStaleBelowInRange`

### D816

**A llama.cpp login defers model selection unconditionally.**

Upstream's `deferSelection` has an `isLlamaCpp ||` branch that the port dropped,
so guidance ran before the catalog refresh.

Test: `TestAuthLlamaCppDefersSelectionUntilTheCatalogRefresh`

### D817

**The llama.cpp post-login guidance keeps its own wording and error channel.**

Upstream's wording names `/llama`'s download, an extension command (D41) that
pier lacks, so the text and channel stay as they are. D816 fixed the deferral.

Test: `TestInteractiveModeHelpers`, `TestAuthCompleteAuthentication`

### D818

**The width cache counts an eviction only when the delete actually removed the entry.**

Concurrent evictions counted attempts, which drove the counter negative and
stopped eviction. `CompareAndDelete` counts only real removals.
`TestWidthCacheEvictsInBatches` was single-threaded.

Test: `TestWidthCacheCapHoldsUnderConcurrentEviction`

### D819

**The `set_goal` tool trims `status` like JavaScript, not with Go's space set.**

`status` uses `ai.JSTrim`, like `objective` (D234).

Test: `TestGoalSetStatusTrimsLikeJavaScript`

### D820

**A GitHub Enterprise domain treats a backslash as a path separator, like `new URL`.**

`\` becomes `/` before parsing, as WHATWG does for special schemes. D706's
remaining host spellings stand.

Test: `TestNormalizeGitHubDomain`

### D821

**The CDATA HTML-block opener folds case like the rest of the HTML block type.**

marked's `html` rule is `/i`. `isHTMLBlockStart` now uses `hasPrefixFold` for
`<![CDATA[`.

Test: `TestHTMLBlockCDATAOpenerIsCaseInsensitive`

### D822

**A hard break needs content after it, not just whitespace.**

marked's `br` ends with `(?!\s*$)`. `onlyWhitespaceFrom` adds that guard to both
branches.

Test: `TestInlineHardBreakNeedsFollowingContent`

### D823

**The two Codex retry patterns fold ASCII case, not Unicode case.**

D742 missed these two Codex patterns, where `ſ` changed the decision. Their ASCII
pairs are now spelled out (30-needle corpus: 0 diffs).

Test: `TestCodexRetryClassification`

### D824

**A session-search regex folds ASCII case, not Unicode case.**

`re:` patterns go through `foldASCIIOnly` and the exported
`ai.ExpandASCIIFolding`, so `resume` no longer matches `reſume`. D303's syntax
gap remains.

Test: `TestSessionSearchRegexFoldsASCIIOnly`

### D825

**The Codex usage-limit code folds ASCII case, not Unicode case.**

`uſage_limit_reached` produced the usage-limit message; the literals now
spell their ASCII pairs out.

Test: `TestCodexUsageLimitCodeFoldsASCIIOnly`

### D826

**A `.skillignore` / `.gitignore` rule uses JavaScript's `i` case canonicalization, like the pinned node-ignore.**

A literal or class member with a single-rune Unicode uppercase folds to that uppercase, ASCII letters fold, and a non-ASCII rune whose uppercase is ASCII (U+017F, U+212A) does not fold onto it; a Greek ypogegrammeni whose uppercase expands stays unchanged. Ranges map and merge every member, and the path is canonicalized before matching (`TestSkillsIgnoreDiscoveryMatchesUpstream`).

Tests: `TestSkillIgnoreRulesFoldASCIIOnly`, `TestSkillIgnoreRulesUseJavaScriptCaseCanonicalization`

### D827

**An `insufficient_scope` challenge folds ASCII case.**

`(?i)` let `ſ` trigger the MCP step-up flow; the pattern now folds ASCII only.

Test: `TestInsufficientScopeFoldsASCIIOnly`

### D828

**Two LaTeX and color literals fold ASCII case.**

LaTeX's `conditionPrefix` and `OKHSL_PATTERN` no longer accept `ſ`.

Tests: `TestLatexCasesConditionFoldsASCIIOnly`, `TestParseOkhslFoldsASCIIOnly`

### D829

**An aborted autocomplete walk stops reading fd's output at once.**

This is D731/D733 on the per-keystroke path: a descendant holding stdout kept
`Run` alive for 3–5 s. The walk reads through `StdoutPipe`, which an abort
closes, and joins both goroutines. `WaitDelay` was rejected because it raced
`TestAutocompleteFDQueryTreatsMetacharactersLiterally`.

Test: `TestAutocompleteFDStopsWhenTheContextIsCancelled`,
`TestAutocompleteFDStopsWhenOnlyADescendantHoldsThePipe`

### D830

**A base64 payload decodes the low byte of each UTF-16 code unit, like `Buffer.from`.**

`decodeBase64` takes each UTF-16 unit's low byte, so `Ľ` (low byte `=`) stops the
decode. The BMP sweep (47,088 characters) shows 0 mismatches.

Test: `TestImageDimensionsDecodeLikeBufferFrom`

### D831

**An exported link's URL is trimmed before its controls are stripped.**

`hyperlink[1].trim().replace(controls)` trims first. Pier stripped first, which
made `\x01  https://x` a live link. It now uses `ai.JSTrim` first (70 cases,
0 diffs); the old test had encoded the bug.

Test: `TestAnsiToHTMLTrimsURLBeforeStrippingControls`

### D832

**A CJK grapheme is its own wrap token**

`splitIntoTokensWithAnsi` flushes each CJK grapheme, while `layout.go` wrapped
whole runs. `isCJKBreakRune` and `wrapPlain` now pack per grapheme (6,000
cases: 0 diffs). Pier keeps tables well formed where the reference's are ragged.

Test: `TestWrapStyledBreaksCJKRunsPerGrapheme`

### D833

**A rule whose required literal run is absent can not match**

A port-only fast path: `exactProgram` records a mandatory ASCII literal run and
rejects a position when the run does not occur after it, memoised in
`jsWorkspace`. Markdown's reference-link rule was quadratic on prose (550 KB:
71 s).

### D834

**A consumed line-start answer is not searched for again**

`jsWorkspace.lineStartFrom` carries the next line start across rounds and
re-entries. 550 KB prose: 71 s to 61 ms (reference 2.45 s), with 0 diffs over
524 cases.

Test: `TestMarkdownProseScansStayLinear`

### D835

**An SGR mouse button is read through JavaScript's ToInt32**

`sgrButton` reproduces ToInt32, so `2^62+64` is a press, not a scroll (320
buttons: 0 diffs).

Test: `TestWheelEventTruncatesButtonToInt32`

### D836

**A pi-messages SSE payload is trimmed like JavaScript**

The payload trim is `ai.JSTrim`, so BOM and NEL behave as upstream (16 cases:
0 diffs).

Test: `TestParsePiMessagesEventTrimsLikeJavaScript`

### D837

**Any numeric spelling a JavaScript number admits loads as a catalog limit**

`saturateModelNumbers` now rewrites out-of-range fractions, `-Inf`, and integral
values spelled with an exponent or decimal point, using a 200-bit mantissa.
D313's precision rule is unchanged.

Test: `TestModelToleratesOversizedCatalogLimits`

### D838

**A base MIME type is trimmed like JavaScript before it is matched**

`baseMimeType` uses `ai.JSTrim` and `ai.JSLower`, so `﻿image/png` inlines
instead of being omitted (384 cases: 0 diffs).

Test: `TestBaseMimeTypeTrimsLikeJavaScript`

### D839

**An OAuth response body is decoded like `JSON.parse`, so an out-of-range number cannot discard it**

`oauthPostForm` and `metaDo` fall back to `parseJavaScriptRecord`, so `1e400`
becomes ±Infinity instead of discarding the token. `oauthPositiveNumber` checks
finiteness (26 documents agree).

Test: `TestOAuthResponseToleratesOutOfRangeNumbers`

### D840

**An OAuth response body is decoded like `JSON.parse` in every remaining caller, not just the two D839 fixed**

The OpenRouter exchange, the Radius gateway config (both readers), the Radius
discovery, the MCP OAuth metadata, token and registration readers and the Codex
device-authorization readers use the same fallback. Infinite `contextWindow`
saturates as before (D332).

Tests: `TestOpenRouterExchangeToleratesOutOfRangeNumbers`,
`TestLoadRadiusGatewayConfig`, `TestRadiusOAuthDiscoveryAndToken`,
`TestDiscoverMetadataToleratesOutOfRangeNumbers`,
`TestOAuthFlowResponsesTolerateOutOfRangeNumbers`,
`TestOpenAICodexDeviceAuthToleratesOutOfRangeNumbers`

### D841

**A device-flow number is read as a finite positive value, so an out-of-range JSON number cannot become an interval or a lifetime**

After D839, `Infinity > 0` passed and the poller spun without sleeping.
`oauthFinitePositive` ports the full predicate. The Copilot and Radius gates
keep their looser `typeof` check, as upstream does.

Test: `TestMetaDeviceAuthorizationRejectsInfiniteNumbers`

### D842

**A Swift string component scores 1 for relevance, not 0**

highlight.js leaves those three modes' relevance unset (so 1); the port's
`Zero()` lowered Swift's score.

Test: `TestSwiftStringComponentRelevance`

### D843

**auth.json is decoded like `JSON.parse`, so one provider's out-of-range number cannot discard every credential**

`ReadOnlyAuthStorage.load` uses `ai.ParseJavaScriptRecord` and
`stripNonFiniteNumbers`, keeping both error messages. `ReadStoredCredential`
parses through `parseAuthStorageData` so an unrelated provider's out-of-range
number does not discard the requested credential.

Tests: `TestAuthStorageToleratesOutOfRangeNumbers`, `TestReadStoredCredential`

### D844

**settings.json is decoded like `JSON.parse`, so one unknown out-of-range number cannot discard every setting**

Loading and migration strip non-finite numbers before the typed decode, so
`futureKey: 1e400` no longer resets every setting.

Test: `TestSettingsToleratesOutOfRangeNumbers`

### D845

**A session line is decoded like `JSON.parse`, so an out-of-range number cannot drop the entry**

A failed line decode retries with infinities saturated to int64 (D368). The raw
line keeps `1e400`, and the hot path is unchanged (`BenchmarkOpenSessionLazy`).

Test: `TestSessionEntryToleratesOutOfRangeNumber`

### D846

**A setup cancelled by the request context stops the stream as `aborted`, not `error`**

`lazy.ts` picks `aborted` when the signal is aborted. `createSetupErrorMessage`
now takes the reason, so the transcript shows the abort and does not retry. This
corrects D256's claim.

Test: `TestModelsStreamSetupFailureOnCancelReportsAbort`

### D847

**An MCP server URL whose host has a `0o` prefix is a domain name, not an octal address**

WHATWG has no `0o` IPv4 form, so `parseIPv4Part` drops it (43 hosts: 0 diffs).

Test: `TestCanonicalMcpServerURLMatchesNewURL`

### D848

**A port is compared and serialized by value, so `:0443` is `:443` and `:08443` is `:8443`**

`isDefaultPort` compares the parsed number (23 URLs: 0 diffs), and serialization
writes a non-default port as its decimal value without leading zeros, as `new
URL` does. An empty fragment remains a known Go limitation that fails closed.

Tests: `TestCanonicalMcpServerURLMatchesNewURL`,
`TestWhatwgSerializeNormalizesTheHost`,
`TestWwwAuthenticateDropsASpecialSchemesDefaultPort`

### D849

**A numeric brace range too large to expand is tested numerically, so the whole range matches**

minimatch tests a range of 100 or more values numerically. Pier expanded only up
to 100,000 values, so `{1..200000}` missed `100001` and above.
`matchDeferredBraceRanges` matches the prefix, number and suffix against the step
lattice, and ranges under the cap are unchanged (1,408 pairs: 0 diffs).

Test: `TestMatchGlobLargeBraceRangeBeyondTheExpansionCap`

### D850

**A POSIX class is a Unicode property set, and the cased classes follow `nocase`**

`alpha`, `alnum` and `word` include `Nl`, and `upper`/`lower` fold only under
`nocase`, which is threaded down to `posixClassMatches` (2,408 pairs: 0 diffs).

Test: `TestMatchGlobPosixClassCategories`

### D851

**`nocase` folds by Unicode simple case mapping, not just ASCII**

minimatch compiles with `iu`. `toLowerRune` folds with `unicode.ToLower`, keeps
`İ` as itself and joins `ς` with `σ`. This matters for every model glob (6,412
pairs: 0 diffs).

Test: `TestMatchGlobNocaseFoldsUnicodeSimply`

### D852

**`dot: true` reaches an ordinary dotfile but never the "." or ".." segments**

`dotFreeFrom`, `globstarMayEnter` and `matchGlobSegment` keep `.` and `..`
unreachable under `dot`, which affects the Windows `find` matcher (3,884 pairs:
0 diffs).

Test: `TestMatchGlobDotNeverCrossesDotOrDotDot`

### D853

**The cost breakdown really does filter and sort by numeric cost**

This corrects D555 and D556: `UsageTotals.cost` was always a number, so the
reference's filter and sort are real and the port already matched. No code
changed.

Test: `TestUsageCostBreakdownFiltersAndSortsByNumericCost`

### D854

**A Copilot model list with a `null` member is no list at all**

`accountModelIds` requires every member to be a string. `encoding/json` decoded
`null` as `""` and applied a filter. `copilotCredentialModelIDs` now checks each
raw member (D621, D626 class).

Test: `TestGitHubCopilotGatesClassifiersOnTheirOwnList`

### D855

**A `0o` host is not an octal address, in the shared parser too**

D847 missed `internal/whatwgurl`, where `0o177.0.0.1` canonicalized to loopback
and let `secureEndpoint` send secrets over HTTP. The branch is removed (35
hosts: 0 diffs). The same pass fixed
`TestModelRuntimeStreamCancellationReachesOAuthAuthResolution` to expect
`StopAborted` (D846).

Test: `TestSecureEndpointLoopbackIsCaseInsensitive`

### D856

**`items: null` is not a tuple schema**

The `items` branch tests for a raw `[`, which is `Array.isArray`, so `null` is
rejected as a boolean schema (22 schemas: 0 diffs).

Test: `TestStrictSchemaTreatsNullItemsAsABooleanSchema`

### D857

**An `fd` walk drains its output before it reaps the child**

D829 called `Wait` while the copy was still reading, which `os/exec` forbids, and
listings came back empty on 1-CPU CI. The copy now finishes first, and
`ctx.Done()` still closes the pipe.

Test: `TestAutocompleteFDTerminatesAFdQueryWithDoubleDash`

### D858

**A callback page is flushed before its login settles, so the stop that follows cannot truncate it**

D787's `Close` could cut a page still sitting in net/http's buffer.
`writeCallbackPage` now flushes before the handler settles. `Close` stays
(`TestShutdownCallbackServerClosesAPreconnectedSocket`).

Test: `TestWriteCallbackPageFlushesBeforeReturning`

### D859

**A finished background call stops its frame at the same paint the divider stops counting it**

The editor's lower divider counts running background calls straight from the registry, which drops a call the moment its process exits. The transcript frame had no such source: it waited for the finish notice (`closeBackgroundFrameFromNotice`), and during a run that notice is steered to the next turn boundary. So for as long as the run kept going, the divider read zero while the frame still ticked `Elapsed`.

The session now emits `background_call_finished` as the handle stops waiting, before it delivers the notice, and the dispatcher finalizes the pending frame from that event. Both paths share `finalizeBackgroundFrame`, so the notice still covers a call whose event the host never saw, and arranges nothing once the event has closed the frame. The frame reads `Took <duration>` with no further animation, in the same paint as the count.

Tests: `TestBackgroundCallEmitsFinishedWhenItsWaitReturns`, `TestBackgroundCallFinishedEventClosesTheFrame`

### D860

**A message queued during auto-compaction reaches the run's next boundary, not the run after it**

`compaction_end` is handled on the UI loop, which owns `compactionQueuedMessages`. The release handed every send to `StartWork`, because `Prompt` blocks when no run is active, and on the work goroutine the enqueue landed after the agent loop had already polled steering for the boundary that compaction had just prepared. A message typed during auto-compaction therefore waited for the following run, which reads like the Alt+Enter follow-up.

`QueueWhileRunning` is the queueing half of `Prompt`: it expands skill commands and templates, then hands the message to the run's steering or follow-up queue under the same run lock `Prompt` uses, and reports whether a run took it. `FlushCompactionQueueOnLoop` takes the queue on the loop and calls it, so a still-active run takes the messages before that poll; it returns the rest, and only then does the host start work. The selector-navigation flush uses the same seam.

Compaction that runs while the session is idle is unchanged: nothing can take the message there, so it comes back and a prompt starts the run.

Test: `TestQueueWhileRunningQueuesSteeringIntoAnActiveRun`, `TestQueueWhileRunningReportsNoActiveRun`, `TestFlushCompactionQueueOnLoopQueuesIntoTheActiveRun`, `TestFlushCompactionQueueOnLoopLeavesAnIdleSessionToTheCaller`

### D861

**A callback request target net/http refuses is answered by Go's own 400, with Go's body**

`handle` is never entered for a target `url.Parse` rejects: `net/http` refuses
the request line first and writes its own `HTTP/1.1 400 Bad Request`. The wire
status matches the reference's `URL.canParse` guard (`22444492a`), but the body
is Go's `400 Bad Request` instead of the page's `Bad request` message. Making
the handler emit the reference body would need a listener that parses request
lines itself, which is a larger surface than this guard is worth.

Test: `TestCallbackServerAnswers400ToARequestTargetThatIsNoURL`

### D862

**A find result keeps the whitespace that is part of its file name.**

`find.ts` trims each line `fd` prints (`rawLine.replace(/\r$/, "").trim()`). `fd`
prints absolute paths, where whitespace at either edge can only come from the
name itself, so trimming reports a path that does not exist and a later read
fails. The port strips the carriage return alone.

Tests: `TestFindKeepsWhitespaceInFileNames`.


### D863

**Every expandable card in the export ignores a click on a link it contains.**

`0e1e3fc81` ("convert OSC 8 hyperlinks in HTML export tool output") added
`||event.target.closest('a')` to the click handler of the `ansi-rendered` tool
card, because that card's body can now hold an anchor. The port applies the same
guard to the template's four other expandable toggles: the plain tool-output
preview and full body, the skill invocation card, the compaction card and the
system prompt preview. The skill card renders its body through `safeMarkedParse`,
so a link there would otherwise follow the link and collapse the card in one
click; the others escape their body, so the guard only keeps the rule uniform.
`TestExportTemplateDoesNotToggleOnLinkClicks` requires every toggle in
`coding/interactive/exporthtml/template.js` to carry it.

### D864

**A Termux height change does not repaint the main screen.**

`tui-main-screen.ts` treats a changed terminal height as a reason for a full
repaint, which keeps the viewport aligned. Under Termux the software keyboard
toggles the height on every show and hide, so a repaint per toggle pushes a
screenful into the scrollback each time. The port skips the repaint when
`TERMUX_VERSION` is set and writes only the rows that changed; elsewhere the
upstream repaint stands. `TestMainScreenTermuxHeightChange` pins both sides, and
the main-screen golden neutralizes `TERMUX_VERSION` so it still compares
upstream's stream.

### D865

**The pi.dev catalog request identifies as the pinned pi version, not pier's CLI version.**

`requestCatalog` sends `getPiUserAgent(VERSION)`, and pi.dev selects a catalog by
the pi version in that header, returning 404 below the published minimum. Pier
sent its own `Version` (`0.0.57`), so every refresh received 404, cleared the
overlay and stayed on the bundled catalog, which lacked models published after
the pin. `newRemoteCatalogRequest` now sends `PiUserAgent(ai.AIVersion)` while
`pier --version` and the updater keep reporting `Version`.

Test: `TestRemoteCatalogRequestUsesPinnedPiVersion`

### D866

**An OpenDesign `upstream_error` reply is retried for the opendesign provider.**

OpenDesign's agent protocol marks `upstream_error` frames retryable
(`apps/daemon/src/agent-protocol/acp/rpc.ts:171`) and its failure classifier
lists the code among transient upstream failures
(`apps/daemon/src/run-failure-classification.ts:430`, open-design `cf58d38`).
The Link gateway returns that code in a 400 body, which pi's retryable pattern
only matched when it carried another failure phrase. `IsRetryableAssistantError`
now accepts the bare code for the opendesign provider, leaving other providers on
pi's classification.

Test: `TestOpenDesignUpstreamErrorIsRetryable`

### D867

**Malformed provider JSON carries the Go decoder message, not V8's.**

`postJsonRequest` and the Radius and OpenRouter catalogue fetches let
`response.json()` reject, so an unparseable body reports the runtime
`SyntaxError`; valid JSON with the wrong shape still reports the provider's
invalid-response message. Pier reports `encoding/json`'s message for the syntax
failure instead (same class as D221 and D269).

Tests: `TestOpenAIDecisionsMalformedJSONSurfacesDecoderError`,
`TestSystemOneMalformedJSONSurfacesDecoderError`, `TestLoadRadiusGatewayConfig`,
`TestPersonalizeOpenRouterCatalogMalformedJSONSurfacesDecoderError`,
`TestOpenAIChatGPTTokenResponseRequiresAnObject`

### D868

**An explicit `pier update` allows 30 seconds to read the latest release.**

Upstream `package-manager-cli.ts` `getSelfUpdatePlan` calls
`getLatestPiRelease(VERSION, { retry: true })`, which keeps the 10-second
version-check timeout. Pier keeps that 10-second budget for the automatic
version check but gives an explicit `pier update` a 30-second release lookup
budget so a slow GitHub connection does not fail after one timeout.

Test: `TestRunUpdateReleaseLookupUsesLongerTimeout`

### D869

**A missing session model falls back once and persists the fallback.**

Upstream `core/sdk.ts:222-250` formats `Could not restore model ...` and leaves
the durable `model_change` entry untouched, so every reopen picks the same
missing model and warns again. Pier appends a `model_change` entry for the
fallback model when session creation selects one, so the warning appears once
and the next open restores the fallback.

Test: `TestMissingModelFallbackPersistsAcrossReopen`

### D870

**The `/tasks` command lists running background tool calls in a selector.**

`/tasks` is pier-only like backgrounding itself (D538): pi v1.10.0
`core/slash-commands.ts` has no such command because its tool calls never move
to the background. Pier opens a selection list in the editor slot, like the
model list, with each active handle, tool name, a compact summary of the call's
arguments, status and output path. Long labels and descriptions end in an
ellipsis instead of being silently cut. The selector refreshes from the session
once a second while open, preserving the selected call, and shows an empty state
when every call has finished. Enter selects a row, closes the selector and
scrolls the fullscreen transcript so that call's tool frame is at the top of the
viewport; in regular mode it says to switch to fullscreen. `x` cancels the
selected call and marks it cancelling, and `y` copies its output path. Finished
calls leave the listing and appear as notices instead.

Test: `TestCommandTasks`, `TestCommandTasksCancelCopyAndRefresh`,
`TestBackgroundTasksSelector`, `TestBackgroundTasksSelectorEllipsis`,
`TestBackgroundTasksSelectorShowsToolSummary`,
`TestBackgroundTasksSelectorRefreshesAndPreservesSelection`,
`TestBackgroundTasksSelectorActions`, `TestAppScrollsToBackgroundTaskFrame`

### D871

**The agent can list, read and cancel running background calls with tools.**

Backgrounding is pier-only (D538), so these session tools are too. A session
with backgrounding configured registers `get_background_task` and
`cancel_background_task` and adds them to its active set unless turned off in
`/tools`, so an agent without a shell can still manage displaced calls. Without
a handle, `get_background_task` lists the active calls as JSON; with a handle it
returns that call's metadata and current output, bounded so a large file keeps
both ends and the full file stays at its path. `cancel_background_task` triggers
the displaced call's context cancel, which stops the tool and lets the ordinary
completion notice arrive; a repeat or unknown handle is an error. Neither tool
waits for completion. Their transcript frames show the handle in the call header
and render task rows or one task's output as text rather than raw JSON.

Tests: `TestCancelBackgroundCall`, `TestBackgroundToolsListGetAndCancel`,
`TestBackgroundTaskOutputReadIsBounded`, `TestBackgroundToolRenderers`

### D872

**The llama.cpp, pi-decision and pi-image implementations stay unported.**

The upstream classifier API registry also holds `llama-cpp-classify` and
`pi-decision`, and the image registry holds `pi-image`. Pier ports neither the
llama.cpp provider nor the Radius decision and image APIs, and ships no
`pi-image` implementation, so those APIs report no implementation. The registry
names and lookup rules otherwise match upstream.

Tests: `TestClassifierAPIRegistryRegistrationAndMismatch`,
`TestImageCatalogDoesNotRegisterUnportedPiImage`,
`TestRadiusClassifierBaselineIsUnported`, `TestImageCatalog`

### D873

**The shell tool's command line uses VS Code's shell grammar scopes.**

Upstream `core/tools/renderers/bash.ts` (pi v1.11.0 968e93846) renders the shell
header, prompt and command together in the `toolTitle` color with bold. Pier
keeps the prompt in that style and highlights a non-empty command with a Go
tokenizer following the command, keyword, option, variable, string, comment and
operator scopes of VS Code's `shell-unix-bash.tmLanguage.json`, keeping bold.
Heredoc delimiters are parsed as strings and their bodies stay string-colored
until the terminator line, so later commands are highlighted again. Empty and
invalid commands stay as before; the read and write renderers keep the shared
highlight.js grammars.

Tests: `TestFormatShellCallHighlightsCommand`,
`TestShellCommandHighlighterMatchesVSCodeScopes`,
`TestShellCommandHighlighterHeredocs`,
`TestShellCommandHighlighterHandlesBashEdgeCases`

### D874

**The PowerShell tool's command line uses VS Code's PowerShell grammar scopes.**

Upstream `core/tools/renderers/bash.ts` (pi v1.11.0 968e93846) shares the shell
renderer between bash and PowerShell and renders the whole header in
`toolTitle`; highlight.js's PowerShell grammar also does not match VS Code's
PowerShell scopes for operators, cmdlets, types, block comments and
here-strings. Pier keeps the prompt in the header style and highlights a
non-empty PowerShell command with a Go tokenizer following VS Code's
`powershell.tmLanguage.json`: cmdlets and executables, keywords, variables,
types and attributes, numbers, operators, strings, comments, scriptblocks and
here-strings. Read and write renderers keep the shared highlight.js grammars.

Tests: `TestFormatPowerShellCallUsesVSCodeScopes`,
`TestPowerShellCommandHighlighterMatchesVSCodeScopes`

### D875

**The powershell tool runs PowerShell 7 on non-Windows hosts when `pwsh` is on PATH.**

Upstream `utils/shell.ts` (pi v1.11.0 968e93846) rejects non-Windows hosts with `The powershell tool is only available on Windows.` and only searches `pwsh.exe` and `powershell.exe`. Pier keeps the Windows discovery order unchanged, but on other platforms resolves `pwsh` on PATH and returns the same PowerShell arguments, so Linux and macOS hosts with PowerShell 7 installed can run the tool. Without `pwsh`, non-Windows hosts report `No PowerShell executable found. Install PowerShell or add pwsh to PATH.` The Windows PowerShell 5.1 exit suffix, the UTF-8 output prefix and the ignored bash `shellPath` override stay unchanged.

Tests: `TestGetPowerShellConfigWindowsOnly`, `TestResolvePowerShellShellOrder`,
`TestPowerShellToolMetadataAndExecFailure`, `TestPowerShellToolRunsPwshOnNonWindows`
