# Deliberate divergences from pi (D1–D858)

Each D-row records a deliberate difference from pi: a Go runtime constraint, a
corrected upstream defect, or a project choice. Rows are in numeric order and
usually have:

- a bold one-line summary;
- `Reference:` the upstream source, with the revision it was compared against;
- what pier does instead, and why;
- a `Test:` line naming the tests that reproduce the difference.

Code comments cite rows by number (`// D149: ...`), and every number a comment
cites has a row here: the comments that cited numbers from before this file
existed now name the row that owns the explanation, or state the difference
inline without a number. Rows are pruned when their divergence is resolved, and
the pruning commit removes the citations with them; the history is in `git log`.
A row that overlaps another refers to the one that owns the explanation. The
runtime design, stdio RPC contract and lock inventory are in
[ARCHITECTURE.md](ARCHITECTURE.md).

### D41

**Extension mechanics and the package manager are out of scope.**

Extension discovery, the runner, package/tools managers, extension resource
selectors, and extension-supplied prompt templates are absent. Seams use
function values or return nil. Context files, skills, SYSTEM.md and
APPEND_SYSTEM.md are ported.

`/reload` follows `AgentSession.reload` for supported resources: settings and
queue modes, `ai.ResetAPIProviders`, resource files, and a system prompt rebuilt
from active tool names. It also reapplies keybindings, implicit project trust,
the UI, and themes (`applyReloadedSettings`, `ApplyFromSettings`, `SetTheme`).
The built-in tool registry is not rebuilt: its tools capture no
settings-dependent state, and bash reads shell settings per call.

User-visible notices name only supported work. The reload notice omits
"extensions"; trust text names only the `.pi` settings/resources actually gated.
The package-update card and `pi config` resource-manager TUI are removed: both
require installed package resources. The latter was 1,315 lines reachable only
from its golden test. The extension selector's tools-expanded hook is absent.
No install-telemetry ping is sent because there is no backend (pi v1.7.0 removed
it too); fresh-install version recording remains for the changelog. The first-run setup dialog is
unreachable rather than unported: `shouldRunFirstTimeSetup` requires
`isOfficialDistribution`, which compares the package name to
`@earendil-works/pi-coding-agent`, and no pier build carries that identity, so
`showFirstTimeSetup` cannot run for the same reason it cannot in a renamed build
of upstream. `NewFirstTimeSetupComponent` stays as a golden-tested component.

The release check runs off-loop and reports on-loop. Its former module-proxy
feed and `go install …@latest` card were superseded by D174. Offline behavior
matches upstream: `cmd.applyOfflineMode` folds `--offline` and truthy
`PI_OFFLINE` into `PI_OFFLINE` and `PI_SKIP_VERSION_CHECK` process-wide.

### D44/D47

**Go uses function fields instead of overridable methods; listeners are compared
by code pointer.**

### D49

**An astral-plane character is one `StdinBuffer` sequence, not two surrogates.**

Reference: pi v1.5.0 (f9a26365) `packages/tui/src/stdin-buffer.ts`
`extractCompleteSequences` takes one UTF-16 code unit per step
(`sequences.push(remaining[0])`), so a character outside the BMP reaches the
listener as two lone-surrogate strings. Go strings cannot hold an unpaired
surrogate, so the port iterates runes and emits the whole character once; the
same reason makes `runeCount` count runes where upstream tests
`sequence.length === 1`, which only feeds the pending Kitty printable-codepoint
dedupe.

A byte-level differential run of 1500 inputs (escape sequences, bracketed
pastes, terminal replies, CJK and Latin text, randomly split across chunks and
decoded through Node's `StringDecoder` the way `stdin.setEncoding("utf8")` does)
matched the pinned buffer on every input without an astral character; the astral
split is the only difference it found.

Tests: `TestProcessTerminalReassemblesUTF8Input` and
`TestStdinBufferPreservesUnicodeEscapeCharacters`.

### D50

**Go stdin reads cannot be paused like Node's stdin stream.**

`ProcessTerminal.Stop` gates input delivery without joining a blocking console
read. If that read completes while still stopped, it discards its bytes and
relinquishes reader ownership. A later `Start` reopens input with a fresh buffer
and handler, reusing an in-flight reader rather than competing for the same fd.
The reader belongs to the input file, not to one terminal: every
`ProcessTerminal` on that file shares it, and a read goes to whichever terminal
is started when it returns, as Node's single `process.stdin` stream delivers to
the attached listener. Without that, the startup trust prompt or the `--resume`
picker left its read in flight next to the app's new reader. That read then won
the app's first input, the terminal-color replies, and discarded it, so the
system theme never got the terminal's colors. The shared reader's mutex
serializes admission and exit only; reads, parsing and callbacks run outside
it. The raw buffer stays on the UI owner, while library-mode buffers
are atomically published to the one reader. Restarting inside an input callback
is supported. A blocked read may remain until input/EOF arrives; this is not
Node's synchronous `process.stdin.pause()` behavior.

Reference: pi v1.4.0 (`4a080252`), `packages/tui/src/terminal.ts` `start`/`stop`.
Scenario: a renderer-mode switch or suspend/resume stops and starts the same
terminal; new input must work, with no second concurrent stdin reader. CR-053
repairs the old permanent closed flag and restart reader admission.

Test: `TestStdinHandoffBetweenTerminalsDeliversToTheStartedOne`
(`tui/terminal_handoff_test.go`).

### D51

**`StdinBuffer` uses callbacks instead of `EventEmitter`.**

### D75

**Custom-theme watching polls file metadata instead of receiving filesystem events.**

Pinned pi v1.4.0 `packages/coding-agent/src/modes/interactive/theme/theme.ts`
watches the custom-theme directory and debounces a matching change for 100 ms.
`coding/interactive/theme.go` polls the active file every 250 ms and reloads only
when its modification time advances. An ordinary edit can therefore take an
extra poll interval to appear; a replacement that preserves or backdates the
mtime can be missed. The watcher keeps the last valid theme through temporary
missing or invalid file states. This standard-library implementation avoids a
filesystem-watcher dependency.

### D90

**Narrow runtime interfaces provide test seams across the wirings.**

### D105/D106

**The renderer `Proxy` becomes an explicit forwarder, and the clipboard uses
platform commands.**

The ES `Proxy` renderer reference becomes an explicit forwarder. Clipboard
copy/read operations are injected; the native (Bun FFI) clipboard has no Go
counterpart. Text copy/read, clipboard file-path read and clipboard image read
use the platform commands (`clipboard.ts`, `clipboard-image.ts`):
wl-paste/xclip under Wayland/X11, the WSL `Set-Clipboard` PowerShell fallback
and the Windows Terminal headless OSC 52 path for copy, PowerShell
`Get-Clipboard` for Windows, and `pngpaste` on macOS. Plain text needs its own
substitute for the same reason: upstream reads it only from the native
clipboard on macOS and Windows, so the port adds `pbpaste` and PowerShell
`Get-Clipboard -Raw` with UTF-8 output (`TestClipboardDarwinPasteCommands`,
`TestClipboardWindowsPasteCommands`), where it previously pasted nothing.
Clipboard file paths and images are pasted as text, so the `@file` attachment
path handles them.
Upstream reads file paths only from the native clipboard; the URI-list and
PowerShell forms are port-local substitutes. App-owned clipboard lifetime and
admission are covered by D200/D201.

### D133

**Tool renderers stay built-in; the edit preview runs asynchronously as upstream
does.**

Tool renderers still resolve to built-ins, not extension definitions (D41). The
synchronous-preview gap is closed: `computeEditsPreview` runs on a worker and
applies through the owner post, matching the asynchronous preview in v1.2.0
`core/tools/renderers/edit.ts`. `TestEditPreviewAppliesThroughOwnerPost` covers
that handoff.

### D140

**The hyper and commandcode provider extensions are compiled in.**

The user's hyper and commandcode provider extensions are compiled in as
`providers.ExtensionProviders()`, not loaded from `~/.pi/agent/extensions`
(extension loading is out of scope, D41).

### D141

**A cached, single-line footer replaces upstream's two-line footer.**

The user's footer-extension format is built in:
`3.5%/1M · <statuses> · model · cwd` on one dim line. Upstream walks every
session entry per frame; with raw JSON in Go that required `json.Unmarshal`
per message, measured at 445ms per frame on a 10k-entry session. Pier caches
the footer and invalidates it on session events. `FormatTokens` and
`FormatCwdForFooter` retain upstream behavior. `app.UI` uses the D105 forwarder
so `/tui` and exit-replay renderer swaps reach every holder.

### D143

**One UI owner loop replaces JavaScript's single-threaded event loop.**

The interactive loop selects over session events, submissions, work completions,
and `ctx.Done()`. Blocking work runs off-loop; streaming partials coalesce
latest-wins. Input/signals, selector callbacks, and lifecycle callbacks also
apply on that loop (ownership refactor stages 3–4). Upstream awaits prompts on
the JS event loop.
D144/D145 define input/render ownership; D196/D197 define queue ordering and
fairness. Session-selector loader posts recheck their captured load context
when the owner executes them, so cancellation or refresh also invalidates
already-queued progress/completions
(`TestSessionSelectorRejectsPostedResultsAfterCancel`). Status-expiry timers
also post to that owner; their cancellation check runs inside the posted
callback (`TestSessionSelectorStatusTimerAppliesOnOwner`). The full design is
in [Runtime structure](ARCHITECTURE.md#runtime-structure).

### D144

**Render requests coalesce on caller-driven ticks.**

The interactive loop paints once per drain instead of arming a throttled render
timer. Timer mode was later removed for standalone pickers and library
renderers too; callers now drive every renderer.

### D145

**Input, resize, and signals are producer messages.**

The stdin reader, SIGWINCH watcher, and signal handlers only enqueue. The owner
loop dispatches input, paints on resize, and handles shutdown; upstream delivers
these on one JS thread. See D143 for the loop; decoding is consumer-owned.
Startup screens close their input handoff before stopping the terminal, so an
already-admitted sender parked on a full queue can return. Before this, the sole
stdin reader stayed trapped in the retired callback and input stopped working
once the next screen reused it. `TestStartupLoopReleasesBlockedInputProducer`
fills the startup queue behind a controlled initial paint and confirms producer
release on settlement (v1.5.0 `f9a26365` cli/startup-ui.ts ownership handoff).

### D149

**The footer provider retains its cross-goroutine lock.**

`FooterDataProvider.mu` (`coding/footerdata.go`) protects cwd, git paths/branch,
statuses, and listeners shared by footer rendering and its 500 ms git-HEAD
watcher, which reads git state and calls `Refresh`. Retiring it would require
posting poll results to the UI loop and delivering listeners outside the lock,
a `coding/` change outside the UI refactor. The
[lock inventory](ARCHITECTURE.md#lock-inventory) is authoritative.

### D151

**`defaultsync` applies the settings model at session start and reload.**

`coding/defaultsync.go`, wired through `coding/sdk.go` and
`coding/agent_session_reload.go`, ports the user's extension. Upstream restores
a session's model indefinitely; Pier reapplies `defaultProvider`/`defaultModel`
on creation and `/reload`, as the extension did on `session_start`. Manual
switches last only for the current session; there is no persisted claim, command,
or opt-out except clearing the default. The full catalog model is applied, not
a bare reference lacking footer limits (`?/0`).

Two differences from the extension:

- Its provider-auth snapshot arrives asynchronously, so it polls every 150 ms
  for up to 4 s. Pier's `queueAvailabilityRefresh` is inline, so one attempt
  suffices. Failure texts remain `no configured auth` and
  `no configured auth, or not in the catalog`.
- An explicit `--model`/`--provider` (`CreateAgentSessionOptions.Model` non-nil)
  suspends synchronization for the session, including reloads.

Startup diagnostics report a switch informationally and an unavailable default
as a warning.

### D154

**Pier has its own dark/light palette.**

`coding/interactive/themes/dark.json` and `light.json` are the single palette
source for the CLI, library callers and HTML export. `ResolveThemeSetting`,
`ParseAutoThemeSetting`, and `GetDefaultTheme` still select by terminal
appearance. Pier deliberately does not track pi v1.4.0's okhsl palette redesign.
Compared with upstream `theme/{dark,light}.json`:

- Decorative fills (`selectedBg`, `searchMatchBg`) are unset (`\x1b[49m`) so
  transparent/blurred terminal backgrounds show through. Primary text uses
  terminal foreground. Lists mark selection with an accent-colored `→ `.
- Signal fills remain: `toolPendingBg`, `toolSuccessBg`, `toolErrorBg`,
  `userMessageBg`, and `customMessageBg`. They distinguish tool states, user
  blocks, and custom/compaction frames; failed and successful tools otherwise
  had identical output. HTML export uses the same signal tokens.
- Amber identifies the wordmark, borders, selection, and list bullets.
  User panels are warm (`#393630` dark, `#efdcc0` light), rather than the
  original upstream snapshot's `#343541` blue-gray or `#e8e8e8` gray. D377
  retuned these values for measured contrast without changing the hues.

Fills remain distinct after `rgbTo256`: low-spread dark colors use the gray
ramp, hues use the cube. `#393630` maps to 237 versus pending 235; a subtler dark
collapsed onto the same index. `piertheme_test.go` pins the palette.

The former embedded upstream snapshot and redundant `InstallPierTheme` override
are gone. No caller needs to install the palette; clearing the registry exposes
pier's built-ins, not a second color scheme. Both `loadThemeJSON` and `loadTheme`
still prefer caller-registered themes, and `Theme` retains their source documents
so memory-only themes can export. Capability setup must precede theme loading
because escapes are baked at construction. D193's no-color system panels read
these same JSON files; D219 covers adaptive system accents.

Fifteen interactive golden families are reproducibly generated using read-only
upstream rendering code with pier's JSON data, rather than pinning an unused
upstream palette. See `coding/interactive/testdata/README.md` for commands,
source revisions and the explicitly retained legacy non-color fixture contracts.
Reference: pi v1.4.0 (`4a080252`), `modes/interactive/theme/theme.ts` and
`theme/{dark,light}.json`. Scenario: resolve `dark` without a registry, or export
it from a library caller; colors must agree with the CLI's amber palette.

### D155

**Wiring audit: absent collaborators must not silently disable features.**

Function-field seams were often nil-checked without being assigned. Fixed:
queue `ShowStatus`/`ShowError`/`ShowWarning` (including ctrl+t feedback),
`HandlerWiring.HandleBashCommand` (`!command`), `/new`, `HandleCloneCommand`
and selector `RuntimeFork` (`coding.ForkSessionAtEntry`, `App.forkAtEntry`),
`/import` (`ImportFromJSONL`), `OnExternalEditor`, auth `ScheduleTimer`,
`OnLabelChange`, and `ApplyFullscreenScrollbarSetting`.

Dialogs use callback chains, not value-returning seams: `ShowExtensionConfirm`
and `PromptForMissingCwd` deliver via `onAnswer`, since selector `Show` mounts
and returns while upstream awaits answers. This enables `/import`'s "Replace
current session?" and the import/resume missing-cwd prompts, whose answer is a
`coding.MissingSessionCwdChoice`. App helpers reuse the extension selector's
title/description/options/timeout component.
Retries key on `coding.MissingSessionCwdError`, not `strings.Contains(err, "cwd")`,
which missed upstream's "working directory" wording. Bedrock's `ShowAuthSelect`
is a list inside the login dialog, preserving its focus/input routing (D156).

Closed or intentional seams:

- `ClearStatusContainerIfIdle` implements upstream's
  `!enabled && !activeStatusIndicator && statusContainer.clear()` and shares
  reload logic.
- `RebindSession` is redundant: composition binds initially;
  `applySessionReplacement` swaps the session and every wiring's `SessionInfo`.
- `OnPartialEventApplied` and `OnPromptShown` are labeled test hooks, like
  `Now`/`ScheduleTimer`/`DeleteSession` overrides.
- HTTP dispatch, package management, tmux, process-level seams, extension
  mechanics, and `ShowExtensionSelector` remain out of scope (D41).
- `SessionSelectorOptions.DeleteSession` and `CopyActiveSelection` have working
  defaults (deleter and AltScreen selection copy). Unreferenced `MaybeSaveTrust`
  does not mean trust saving is absent; reload implements it separately.

An AST scan with a maintained allowlist was dropped because it confused
fallbacks/test hooks with dead wiring; this row records the audit instead.

### D156

**Login waits off the UI loop.**

Inline `ShowLoginDialog`/`ShowApiKeyLoginDialog` called `LoginProvider`, which
waited on `ShowAuthPrompt` input that only the blocked UI loop could deliver.
OAuth device flows, API-key entry, and Bedrock method/profile selects hung.
Upstream's await yields; Go's wait does not.

`AuthWiring.startLogin` reports blocked status on-owner, runs the shared flow
on a goroutine, then posts status clearing, editor restoration, error reporting,
and `CompleteProviderAuthentication`.
`LoginDialogComponent` marshals `Show*` mutations with `post`; prompt channels
are created synchronously and the automatic sign-in URL launch stays on the
flow goroutine. The device-code prompt's Enter action (open the verification
page and copy the code, pi v1.5.0 login-dialog.ts) runs from input handling
like upstream, consuming the action once. A successfully started launcher is
waited for asynchronously so Unix child processes are reaped without blocking
login (`TestOpenBrowserReapsExitedLauncher`,
`TestDeviceCodeConfirmOpensAndCopies`).
Nil `post` applies inline for tests. This was the fifth deadlock, found by source
review rather than PTY driving. `TestApiKeyLoginRunsOffTheUILoop` dispatches,
renders, and routes input on one loop, failing with
"the login flow is running on the UI loop" rather than hanging.

The Radius login menu likewise uses the owner-loop animation scheduler instead
of `radius-login-selector.ts`'s 50ms interval: the selected row shimmers on idle
frames without a timer mutating attached UI state. The auth selector's
preferred-partner brand animation (`components/provider-brand.ts`) uses the same
scheduler instead of `startBrandAnimation`'s interval timer. Its auth-method selector
shows the upstream intro and posts responses back to the waiting login worker.
The post-login MCP offer reads/writes global config on an app-owned mandatory
queue, posts the dialog/result on the owner loop, and reloads only after a
consented write succeeds; shutdown drains accepted writes.
Tests: `TestRadiusLoginMenuShimmersOnlyWhileSelected`,
`TestRadiusLoginSelectIntro`, `TestRadiusMcpOfferMatchesUpstream`,
`TestOAuthSelectorAnimatesPreferredPartnerNames`.

### D157

**Home-path completion splits raw input before cleaning.**

Upstream `getFileSuggestions` expands `~` before splitting directory and
filter. `path.join` (like `filepath.Join`) cleans `~/.` to the home directory,
which then splits into its parent and name, so Tab on `~/.` lists `/home` and
offers `~/dat/`. Pier splits the raw input first: a trailing `.` filters
dotfiles inside home, while `..` clears the filter and stays in the suggestion.
`TestFileCompletionUnderHomeFiltersInsideHome` guards the fix.

### D158

**The session picker stacks below 60 columns.**

Upstream `components/session-selector.ts` uses a one-line title/controls header
and right-hand metadata columns. On 40–55-column Termux terminals, controls and
hints truncate and messages get roughly twenty columns. Below
`mobileTerminalWidth` (60), Pier gives title/controls separate lines, wraps hint
separators, and gives each session two lines: full-width message, then indented
metadata. Visibility and page-up/page-down use `maxVisible/2`.

At 60 columns and above, upstream output is unchanged. Its 44-column `narrow`
golden is the sole deliberate exception, skipped in `sessionselector_test.go`
with this row cited. This applies to both `/resume` and `pier -r`.

### D159

**Session-wide accounting is folded and displayed off-loop.**

Upstream `handleSessionCommand` and transcript cache-miss rebuilding scan parsed
entries inline. Pier stores raw JSON, so repeated decoding froze its one UI
loop. On a 19k-entry, 45 MB session, `/session` delayed typing by 0.857s and
cache-miss rebuilding cost 563ms cold (startup, reload/switch/tree/compaction).

The existing entry scan now records `role`, `usage`, `provider`, `model`,
`responseModel`, `timestamp`, and assistant content block types. Payloads remain
undecoded; `content` stays raw because user messages may hold strings rather
than block lists. Statistics, cost breakdowns, and misses fold these facts using
`detectCacheMissFor` and reference aggregation. Only counted misses decode
messages; transcript notices use memoized message pointers. Live notices are
O(1); full entry-list functions remain for callers without a session.

The panel worker reads mutex-guarded settings/session state, copied agent state,
and the projection, never components, then posts the panel. Headless wiring
computes inline. Measurements on that session:

- Off-loop dispatch alone reduced typing delay to 0.038s; panel completion
  followed 0.69s later.
- Folded cache-miss scan: 563ms to 30ms. Panel scans: 629ms to 31ms; panel visible
  after 0.080s instead of 0.857s.
- Load cost moved from 507ms to 610ms due to content-type scanning. Startup pays
  before the TUI; reload/switch still pay on-loop.

Three recorded gaps are closed: `type === "usage"` cache-warming spend is
attributed to provider/model; synthetic messages use `entry.timestamp`, not
projection time; recorded compaction system messages precede summaries.

Cache-warming usage entries also seed the scan's previous request, as upstream
`scan` does: a `cache_warm` entry with non-zero prompt tokens becomes the
branch's latest request (its prompt, provider/model and timestamp,
`reportedCache: true`), so a following total miss is counted instead of being
suppressed by the older assistant turn's missing cache activity. Other usage
kinds leave the scan alone. Both the running state and the free-function scan
share that rule, and `TestCacheStatsCacheWarmParity` pins it against fixtures
generated from the pin (D273 covers the unparseable-timestamp idle gap).

### D160

**One settings manager follows session cwd and trust.**

Upstream `main.ts.createRuntime` rebuilds cwd-bound settings/resources/session
on replacement using `sessionManager.getCwd()`, `resolveProjectTrusted`, and
`projectTrustByCwd`. Pier reuses one manager:

- Boot resolves trust, builds settings, and creates the session using
  `sessions.GetCwd()`, not process cwd. CLI resource paths remain
  process-relative (`resolveCliPaths`).
- Replacement clears loaded resources, pending messages, compaction queue,
  streaming state, and pending tools. `StartupWiring.RenderCurrentSessionState`
  uses `renderInitialMessages`, not reload's `rebuildChatFromMessages`, restoring
  trust warnings, footer, and editor history as upstream
  `rebindCurrentSession`/`renderCurrentSessionState` do.
- `SettingsManager.RebindProject` repoints all holders after resolving trust
  with `hasUI` false: undecided projects remain untrusted, with no mid-session
  prompt. Run overrides (`--use-theme`) and `applySettingsDependentUI` reapply,
  matching upstream `applyRuntimeSettings`. Accepted saves retain their
  submission's storage and diagnostic path; an old project's completion cannot
  clear the new project's dirty retry state.

Trust answers cache per project for the run, seeded at boot. Project
`.pi/themes` loads only when trusted; theme sources reinstall after the initial
trust decision because the `-r` picker needs themes before project resources
are readable. Trust-store read, parse and lock failures stop resolution before
any default or prompt. `ProjectTrustStore.Get`/`GetEntry` preserve their nullable
signatures but panic with the store error, matching upstream's throwing getters;
`ReadEntry` provides the error-returning form used by resolution and UI callers.
UI failures are reported without saving or claiming a successful trust change.

Extensions remain absent (D41). The model runtime remains process-wide:
`models.json` is agent-dir scoped on both sides, so switches do not change its
path; Pier rereads it on `/model`, not on switch. Settings, skills, templates,
context, system prompt, themes, and trust otherwise follow the session project.

### D161

**Tool scratch logs are swept to a 256 MB budget.**

Upstream leaves truncated output files to the OS. On the development host, one
174 MB command persisted for days; after three days, 230 files occupied 442 MB
of scratch RAM on tmpfs. Pier sweeps oldest-first when creating a log, down to
256 MB, covering `pi-bash-<id>.log`, `pi-output`, and `pi-powershell` prefixes.
The file being created and other output files still open by this process,
unrelated tool logs, and matching directory names are never touched. Closed
files remain eligible, and so do files another pier process holds open, since
the active-file registry is per process. The model still receives "[Output
truncated. Full output: <path>]". `TestSweepTempOutputFiles` checks exclusions
and oldest-first order.

The sweep stops at the tool-output prefixes on purpose. MCP output files
(`pi-mcp-<hex>.txt` and binary resource dumps, written by `SaveMcpToTempFile`
through the same `utils/output-files.ts` convention) are left to the OS exactly
as upstream leaves them: they are not swept, are not part of the budget, and a
sweep triggered by another tool skips them. Sweeping them would delete files
the model was told it could read back, so a growing MCP scratch directory on
tmpfs is accepted, as in the reference (CR-072).

### D164

**Input paints only when requested.**

Fullscreen `?1003h` reports every mouse motion. Previously every stdin chunk
triggered an O(transcript) paint, starving queued keystrokes. The loop now drains
queued chunks and paints once only when `paintIfRequested` consumes a coalesced
`RequestRender` tick; the 16 ms timer cannot repaint that same request. A burst
of 60 moves plus one key costs 2–3 paints, not 63. Keyboard input requests
renders; unchanged moves, key releases, and terminal replies do not.

The animation walk caches between paints and invalidates after a paint that
could change animation state. `VisibleWidth` also fast-paths printable ASCII
after stripping sequences, avoiding grapheme allocation/search for styled text:
5.0 µs to 1.0 µs and 1104 to 324 B/op on a tool-output line.

Tests: `TestMouseMotionBurstDoesNotRepaint`,
`TestAnimationScanCacheIsDroppedByAPaint`,
`TestAltScreenMouseMoveRequestsNoRender`, and
`TestVisibleWidthStyledTextMatchesPlainText`.

### D165

**The listener-driven OSC 11 probe starts after raw mode.**

Upstream v1.2.0 `theme-controller.ts` queries combined OSC 10/11/4 colors and
repeats after appearance reports. Pier also sends nonblocking
`Renderer.RequestTerminalBackgroundColor` (`ESC ] 11 ; ? BEL`) for an independent
background listener. Sending before raw mode caused echoed queries and an SSH
freeze. `RunWiring.OnStarted` probes after `UI.Start`, and `RebindTUI` rearms it.
`CSI ? 2031` notification requests before `Start` only set a flag; `Start`
replays the toggle. Like pinned v1.5.0 (`f9a26365`) `TuiBase.start/stop`
in `packages/tui/src/tui.ts`, restarting the same renderer clears query-stop
state and re-enables the desired notifications. Stop disables their wire mode
without forgetting that setting, so suspend/external-editor resumes keep
appearance tracking live.

`HandleTerminalInput` delivers OSC 11 to both the combined query and the
listener. A background-only late reply can therefore update an auto theme
without the combined query's final DA1 sentinel. No reply leaves the
environment/system fallback. D218 covers off-loop combined-query waits.

Tests: `TestBackgroundListenerSeesLateReplyDuringColorQuery`,
`TestSystemColorQueryDoesNotHideStartupBackgroundReply`,
`TestBackgroundProbeRoundTripThroughRenderer`,
`TestRendererColorQueryWorksAfterRestart`, and
`TestRendererRestoresColorSchemeNotificationsAfterRestart`.

### D166

**A stable theme handle replaces the upstream Proxy.**

Upstream's `theme` Proxy reads `globalThis[THEME_KEY]` per access. Pier's
`ActiveTheme()` returns a stable `*Theme`: `Fg`, `Bg`, `GetFgAnsi`,
`GetBgAnsi`, and `ColorMode` forward through `Theme.concrete` to `CurrentTheme`.
`GetMarkdownTheme` factories capture that handle, and `Renderer.Invalidate`
clears caches after a switch. This replaces components capturing stale
concrete themes and the attempted `App.rebuildForTheme` workaround.

Construction-time `theme.fg` strings, such as header Text, remain baked on both
sides; `onChanged` still follows `updateEditorBorderColor`.

Tests: `TestThemeHandleResolvesTheCurrentTheme`,
`TestMarkdownThemeRecolorsAfterASwitch`.

### D167

**ANSI slicing preserves codes at the start boundary.**

Upstream `utils.ts.sliceWithWidth` buffers pre-range codes but immediately emits
in-range codes. If a slice starts on an inline-code reset, the reset precedes
the carried color it should cancel, turning following text yellow after a
selection/double-click. Pier flushes the carried prefix before an in-range code.
Existing goldens lack this case and remain unchanged;
`tui/sliceansiorder_test.go` checks the ordering.

### D168

**Escape cancels without waiting for idle.**

Upstream's awaited `session.abort()` yields; Go's `AgentSession.Abort` blocks in
`waitForSessionIdle`. Calling it on Escape froze later input until the turn
unwound. A live trace measured `slow UI phase "raw-input" 188ms` in
`HandleEscape`, `RestoreQueuedMessagesToEditor`, and `Abort`, with neighboring
keystrokes at `read=8.8ms write=91ms`.

Escape calls `AbortAsync`, which cancels the retry, compaction, agent run and
a running `!` command (it belongs to the turn, D246) and returns immediately.
`Abort`, like upstream's `abort()`, stops the turn but leaves a user bash
command running (`TestAbortLeavesAUserBashCommandRunning`). Queue restoration
already precedes cancellation. `Abort` retains its wait where
settlement is required: session replacement (`sessionswitch.go`, before
disposal) and tree navigation (`interactivemode_selectors.go`, before reading
the tree). `TestEscapeHandlerDoesNotWaitForIdle` covers the loop-safe path.

### D169

**Mouse reports reassemble after escape deadlines.**

The buffer flushes incomplete sequences after 50 ms and lone ESC after 10 ms.
Reports split across a deadline can dispatch Escape, then type a rune-split tail
such as `[<65;59;42M` (wheel-down at column 59, row 42). Windows `ReadConsole`
and delayed Android reads exposed this; upstream's ESC-required regex has the
same failure.

Pier remembers a flushed potential head (ESC, `\x1b[`, or truncated
`\x1b[<...`) and rejoins valid continuations across multiple reads, including
bursts with subsequent reports or keys. Unrelated input clears the head, and a
rejoined head is dropped again once the buffer can no longer become a report, so
typing `[200~` or `[A` after Escape stays text; a lone `[` that times out is
released as text too. AltScreen
also accepts ESC-less reports and consumes truncated fragments. An Android
`books` replay reproduced `64;11;24M` leaking into the old editor; the fixed
binary consumed the burst and stayed in alternate screen. An Escape already
dispatched cannot be undone.

Tests: `TestSplitMouseReportAcrossTheDeadline`,
`TestExpiredMouseHeadRejoinsWheelBurst`,
`TestExpiredMouseTailReassemblesAcrossReads`,
`TestExpiredMouseReportRejoinsAtEveryBoundary`,
`TestExpiredEscapeHeadReleasesNonMouseTail`,
`TestOrphanedMouseReportIsStillDispatched`, and
`TestTruncatedMouseReportIsConsumed`.

### D171

**OS socket failures are retryable.**

`packages/ai/src/utils/retry.ts` matches fetch/HTTP/websocket texts such as
`socket hang up`, `connection refused`, `connection lost`, `reset before headers`,
and `timed out`. Pier also retries `software caused connection abort`
(ECONNABORTED, Termux/Windows), `connection reset by peer` (ECONNRESET),
`broken pipe` (EPIPE), `unexpected EOF`, and Go's HTTP/2 peer-reset wording
(`stream error: stream ID ...; PROTOCOL_ERROR; received from peer`, plus
`http2: server sent GOAWAY`). Quota/billing checks still run first, so a
usage-limit error mentioning a reset is not retried.

### D174

**Updates use GitHub releases and verified release assets.**

Upstream `<app> update` runs its package manager (absent here, D41). Pier reads
GitHub's `/releases/latest` redirect, then `pier update` installs the release.yml
asset `pier-<goos>-<goarch>` after checking its sibling `.sha256`. Windows moves
the running image aside first (upstream's self-update quarantine); downloaded
assets also need their executable bit set.

The card names `pier update` and this module's release page, not `go install`
or pi.dev's changelog. v1.5.0's global `selfUpdateCommand` setting and
`PI_SELF_UPDATE_COMMAND` override, which run a user-supplied package-manager
command instead, are not read: pier's update path is always the verified release
download above. No module-proxy publication is required. Unorderable
source versions (the commit hash from `just install` or unstamped `0.0.0`)
produce no card: upstream `isNewerPackageVersion` falls back to inequality for
non-semver, which would mark these builds outdated forever.

The GitHub API is deliberately avoided: unauthenticated clients share 60
requests/hour/IP, then receive 403. A mobile update observed
`x-ratelimit-remaining: 0` versus `4991/5000` authenticated. The redirect is not
rate-limited, and known asset names need no API listing. Android DNS fallback
is a separate issue (D175).

### D175

**Android gets a pure-Go DNS fallback.**

Releases use `CGO_ENABLED=0`. Go's resolver reads `/etc/resolv.conf`, absent on
Android (`/etc` points to read-only `/system/etc`), then tries `127.0.0.1:53` and
`[::1]:53`, failing with "connection refused". Termux's patched Go works because
it uses `$PREFIX/etc/resolv.conf`.

When stock config is missing, Android boot reads that Termux file or
`PIER_RESOLV_CONF` and installs `net.Resolver` rotating among its nameservers.
Node uses platform libc rather than resolv.conf, so upstream needs no equivalent.

Tests: `TestNameserversFromResolvConf`, `TestNameserversFromResolvConfRejectsNonAddresses`

### D176

**The system prompt omits pi's documentation index.**

Upstream `buildSystemPromptSections` emits a `docs` section pointing at pi's
README/docs/examples and routes questions to extensions.md, themes.md,
skills.md, prompt-templates.md, tui.md, keybindings.md, sdk.md,
custom-provider.md, models.md, packages.md, and environment-variables.md.
Pier ships port/architecture notes, not that tree or `examples/`, so
`coding/systemprompt.go` omits the section rather than naming nonexistent files.
The rest, including the preamble naming pi as the reference harness, is unchanged.

### D178

**Shell cancellation cannot wait forever on surviving descendants' pipes.**

Upstream kills by process-tree pid (`taskkill /F /T` on Windows), then waits for
stdio to close. Background servers, `start /b`, or `setsid` descendants may keep
inherited output pipes open beyond the killed tree. Both shell entry points
close output readers on cancellation and bound post-exit draining with
`waitForPipeDrain`. They wait for the direct child to exit before starting the
100 ms idle grace, matching `packages/coding-agent/src/utils/child-process.ts`
and preserving descendant output written shortly after shell exit. A kill gate
serializes timeout and abort kills with that wait (`coding/bashexecutor.go`):
once the child is reaped, a late timer cannot signal the group (whose pid can be
reused) or turn a completed command into a timeout.

Windows additionally uses a job object: `TerminateJobObject` reaches children
whose parent exited, unlike `taskkill /T`; assignment failure falls back to
taskkill. Normal completion closes the job without termination so intentional
background processes survive. The reproducer fell from 9s after cancellation
to under 0.1s.

### D180

**Go render caches need no V8 rope flattening.**

Upstream `54c19a252` adds `flattenLines` to Markdown/Text/Box caches: V8 string
concatenation retains rope trees, which held about a fifth of a long assistant
message's heap. Go strings and `strings.Builder` output are already flat.
The same commit's weak token cache is ported: `tui/markdown.go` uses
`weak.Pointer`; collected tokens reparse on the next render.

### D181

**Resource text/blob arms track key presence.**

Upstream `packages/mcp/src/protocol/content.ts` checks `"text" in resource`,
including empty text. `ResourceContents.TextArm` records that choice on decode
and marshals the text member whenever active.

### D182

**MCP stdio cleanup hooks signals, not `os.Exit`.**

Upstream `packages/mcp/src/transports/stdio.ts` kills process groups in
`process.once("exit")`. Go libraries cannot hook `os.Exit`; `mcp.installExitHook`
watches SIGTERM/SIGINT/SIGHUP, kills live groups, restores the default action,
and re-raises.

### D183

**HTTP retry classification uses Go errors.**

Upstream `packages/mcp/src/transports/streamable-http.ts` retries fetch
`TypeError` network failures. Go's net/http uses typed errors, so the transport
retries non-`McpHttpError` failures.

### D185

**MCP is wired directly without extension mechanics.**

Upstream `core/mcp-servers.ts` plus `extensions/mcp/` use extension registration
for exposure, namespaces, codemode, `tool_search`, resources, `/mcp` UI, and
`auth.json` OAuth. Pier wires config, conversion, and connections directly:

- Agent-dir `mcp.json` and trusted project `.pi/mcp.json` configure servers.
  Connections and live-tool attachment follow D195 (superseding synchronous
  boot and reload-only tool updates).
- `direct` tools enter `CreateAgentSessionOptions.ExtraTools` and built-in
  `--tools`/`defaultTools` selection. `codemode`, `deferred`, and `hidden` tools
  register but are never exposed; there is no codemode or `tool_search`.
  `codemode` stays the default exposure so an `mcp.json` means the same as in
  pi, which makes a server added without `"exposure": "direct"` contribute no
  tools. Upstream's `ensureDiscoveryActive` warns when such tools have no tool
  to reach them; pier warns under the same condition at startup, `/reload` and
  session replacement, naming the servers and the `"exposure": "direct"` fix
  instead of upstream's generic text, since no setting activates the missing
  tools. Tests: `TestMcpUnreachableToolsWarningFollowsConfiguredExposures`,
  `TestStartupMCPMessagesAppendTheUnreachableWarning` and
  `TestReloadMCPWarnsAboutUnreachableTools`.
- OAuth uses a per-process credential store, not `auth.json`; `/mcp` sign-in
  persistence is unported. Accordingly, `oauth.clientRegistration: "cimd"` is
  not carried through config/runtime: upstream's Client ID Metadata Document
  selection is wired by `extensions/mcp/oauth.ts` for the unported sign-in flow.
  `validateMcpOAuth` still refuses what the reference's validation refuses: an
  unknown value, `"cimd"` next to `clientId`/`clientName`, and `"cimd"` with a
  `callbackUrl` the documents would not list
  (`TestValidateMcpOAuthClientRegistration`).
  `read_mcp_resource` is absent, so resource links do not advertise it.
- Radius OAuth login offers the upstream global provider-auth MCP setup.
  It preserves unrelated config and indentation, replaces MCP OAuth with
  `auth.provider` only after consent, and reloads the MCP manager afterward.
- Definitions omit upstream renderers, output schema, and annotations;
  interactive MCP calls use generic tool rendering. `isError` stays a flagged
  `agent.AgentToolResult`, preserving converted content and details through the
  agent loop; it is not converted to a Go error.

Reference: `packages/coding-agent/src/extensions/mcp` and `core/mcp-servers.ts`.

### D190

**Animation ticks do not rebuild full tool output.**

Upstream `ToolExecutionComponent.invalidate()` calls `super.invalidate()` and
`updateDisplay()`; bash's 1s `context.invalidate` interval rewraps all output.
Pier preserves explicit invalidation but uses `tui.AnimationTicker`:
`ToolExecutionComponent.AnimationTick` only calls `Container.BumpRevision`,
retaining caches. `Box.matchCache` checks versioned-child revisions (in-place
suffix changes cannot be detected by slice comparison); `Box.Render` backgrounds
from the first changed line. `bashPreviewComponent.Invalidate` also retains
incremental line counts.

For a 2000-line result, tick cost fell from 2.15 ms to 0.07 ms; bash preview
from 139 µs to 0.0009 ms. D238 sets the shell tick; D207/D208 refine
pending-frame clocks. References:
`packages/coding-agent/src/modes/interactive/components/tool-execution.ts` and
`packages/coding-agent/src/core/tools/renderers/bash.ts`.

### D193

**System fallback keeps Pier's signal fills.**

Upstream `system-theme.ts.indexedColors` leaves all panels transparent when no
OSC 10/11/4 colors arrive. Pier reads D154's built-in JSON signal fills for the
detected appearance to `toolPendingBg`, `toolSuccessBg`, `toolErrorBg`,
`userMessageBg`, and `customMessageBg`. `selectedBg`/`searchMatchBg` remain
transparent (`transparentBackgroundColors`). The overlay runs in
`buildSystemTheme`, not `GenerateSystemThemeColors`, so generator goldens
remain upstream-parity.

Reference: `packages/coding-agent/src/modes/interactive/theme/system-theme.ts`.

### D195

**MCP connects asynchronously and attaches tools to live sessions.**

Upstream `packages/coding-agent/src/extensions/mcp/index.ts` starts connections
at boot, then waits once at `before_agent_start` for `hasDirectTools` servers.
`DEFAULT_STARTUP_WAIT_MS` caps that at 10s; expiry reports
"MCP servers are still connecting; their tools become available once connected."
Tools register live as connections finish.

Pier follows this through `NewMcpManagerAsync`, session `BeforeFirstTurn`
(first `runAgentPrompt`), and `AttachExtraTools`. Print warnings go to stderr;
interactive warnings go to UI status. This replaces 1.0.2 synchronous boot/TLS
waiting; the `Connecting to MCP server "name"...` diagnostic remains.

`ReloadMCPExchange` closes old connections, rereads agent-dir/trusted-project
`mcp.json`, starts `NewMcpManagerAsync`, and `AttachSession` restores live wiring.
This matches upstream shutdown/start reasons "reload" and reconnect.

Remaining differences:

- Connection failures surface at first-turn wait completion rather than startup;
  config errors still report at boot. Reload failures join its error report,
  whose status names "MCP servers" among reloaded items.
- No `mcp_servers` prompt section: it describes non-direct exposures Pier does
  not expose (D185).
- `WaitForDirectTools` polls every 20ms instead of awaiting ready promises, so
  it reads a per-attempt `settled` flag rather than the live connection state:
  upstream's `ready` promise settles when an attempt connects or fails and is
  only replaced by a reconnect, so a direct server that dropped after it
  connected must not make the first prompt wait the budget again
  (`TestWaitForDirectToolsReturnsAfterAConnectedServerDrops`,
  `TestWaitForDirectToolsStillWaitsForAnUnsettledServer`).

### D196

**Assistant partials carry queue-local stream generations.**

D143's lossless lifecycle and latest-wins partial channels do not preserve
cross-channel order. A delayed partial from assistant A must not overwrite B
or create A's tools after A's end and B's start.

Each assistant start stamps a monotonically increasing generation. Both
run-loop application paths reject updates not matching the applied start,
including partials overtaking their own start; lossless end events carry full
content. Generations exist only in the queue envelope, not session events,
persisted JSON, or provider payloads. Direct dispatchers still require ordered
events. `TestQueuedMessageUpdateCannotOverwriteTheNextMessage` checks rendered
content/pending tools for A's delayed partial and B's valid next partial.

Session subscriptions also capture a binding generation. The owner rejects
other bindings even if their listener snapshots were admitted before
unsubscribe and publish after a replacement's queue clear. Those callbacks
remain safe to finish without changing the listener registry contract.
`TestSessionReplacementRejectsAnAlreadyAdmittedOldListener` reproduces a late
custom message reaching the replacement transcript before this filtering.

Each subscription also owns an enqueue stop signal. Replacement retires it
before awaiting the outgoing run, releasing a producer parked on the full
lossless channel without dropping current-binding events or changing session
persistence. `TestSessionReplacementSettlesAProducerParkedOnTheFullEventQueue`
reproduces the circular wait when the owner waited for Abort before retiring
its producer.

### D197

**Pre-paint drains apply at most 64 events with fair service.**

Channel capacity did not bound a drain continually refilled by producers, and
lossless traffic could starve partials. Each round now attempts one lossless
event and one partial, giving unused capacity to whichever remains ready.
FIFO within each channel and all lossless deliveries are preserved. Remaining
events wake the main select, allowing paint/input/cancellation/watchdog beats.
The bound is event count, not individual handler time.

Tests refill synchronously through loop-side hooks, avoiding scheduling luck:
`TestDrainReadyEventsYieldsUnderContinuousRefill` checks bounds/eventual delivery;
`TestDrainReadyEventsDoesNotStarvePartials` checks both classes;
`TestRunLoopInputPaintsDuringContinuousEvents` checks input paint, a subsequent
cancel key, and advancing loop beats.

### D198

**Paint scheduling uses output-backlog hysteresis.**

`ProcessTerminal.PendingWriteBytes` gives an atomic snapshot of queued/in-flight
committed output, excluding open frames; unlike `WriteBacklog`, it takes no
terminal handoff mutex on the UI loop. At 256 KiB or more, new paints pause;
they resume at 128 KiB or less. The existing timer retains the pending paint
and retries every 16 ms without needing another request. New requests cannot
postpone that retry. Input, flush deadlines, events, and cancellation continue.

Committed differential frames/writes are never dropped or reordered. Watermarks
are not hard caps: a large frame or direct writes can overshoot. This applies
only to the interactive schedule, not standalone screens, direct renderer
clients, persistence, or shutdown flushing. Terminals without the optional
lock-free snapshot retain old scheduling.

`TestLoopScheduleDefersPaintsUntilOutputDrains` uses `testing/synctest` for all
paint paths, hysteresis, retry wakeups, and input tagging.
`TestRunLoopWithBlockedConsole` verifies bounded repeated-paint growth,
responsive events/cancellation, and FIFO delivery followed by a current frame
when a real pipe writer recovers. Backlog tests cover queued, in-flight,
open-frame, and drained snapshots. D202 covers optional direct-output admission.

### D199/D200

**Shutdown cancels optional work but drains accepted saves, and permanent terminal exit shares one 2 s grace.**

`internal/offloop.Group.Queue` is mandatory: accepted session/settings tasks
drain FIFO without a cancellation deadline. `Group.OptionalQueue` rejects new
work, cancels context, drops waiting tasks, and does not wait for a running
worker ignoring cancellation. `StopAll` starts every shutdown before awaiting
mandatory drains, so a blocked save cannot delay optional cancellation.
Explicit `Flush`/`FlushAll` still wait for running optional work.

The app classifies theme loads, transcript pre-rendering, keyboard clipboard
reads, `/copy`, fullscreen selection and OAuth URL copies as optional, all
sharing the app's optional FIFO rather than a process-global queue; paste
coalescing is per app, and keyboard/Windows right-click reads share coalesced
paste ownership while right-click focus/insertion apply on-owner. Detached
bash/compaction inherits mode lifetime and active run context. `StopMode` and
`Close` stop owned queues, with `StopMode` retaining explicit collaborator
flushes outside the group. Stop/Close cancels that lifetime before mandatory
drains. Theme reads check cancellation before publishing; watcher lifetime
follows queue context; posted theme switches/previews/pastes check again on
execution; the stable UI forwarder gates posts at both submission and execution,
including already-queued callbacks. Transcript warming checks between children
and cannot publish or request render after cancellation.

Cancellation does not kill arbitrary goroutines, reads, preparation, console
syscalls or legacy clipboard providers; late results are ignored, and
standalone clipboard/component APIs keep legacy defaults or may opt into
context-aware helpers. Clipboard subprocess cancellation closes the parent's
reader/writer pipes as well as killing the direct child, so daemonized
descendants cannot strand a pipe read or input-copy goroutine after timeout; the
descendants are not killed merely for retaining clipboard ownership. Platform
helpers receive the queue context, so cancellation stops fallback commands and
cannot fall through to OSC 52.

After accepted saves drain, permanent interactive teardown shares **2 s** across
fullscreen replay, protocol restoration, post-stop hooks and the resume hint.
`App.Close` uses this policy when run cancellation bypasses
`Lifecycle.Shutdown`. Temporary stops, editor handoffs and ordinary library stops
remain lossless and unbounded unless a caller explicitly starts a grace period.
Timeout ends flush waits without dropping or reordering the in-memory FIFO; CLI
exit can lose undelivered display/protocol output, never accepted saves. Raw-mode
restoration is still attempted. The resume hint uses the same FIFO and remaining
budget, or is skipped on timeout. Finalization closes admission and tells the
writer to drain and exit if the console recovers; it neither kills nor closes
stdout. Serialization and provider payloads are unchanged, and accepted saves
still have no timeout.

`TestGroupShutdownCancelsOptionalWorkButDrainsSaves` uses `testing/synctest` to
hold a save and a cancellation-ignoring worker: cancellation precedes save
release, saves remain ordered, shutdown need not release the optional worker, and
queued or late tasks never run. Other tests cover mode stop/close, late reads and
watchers, posted switch/preview callbacks, paste, canceled transcript
publication, copy ownership and cancellation, right-click async reads, detached
cancellation, already-posted rejection, pre-canceled commands with OSC 52
fallback, the exact 2 s shared deadline, FIFO retention, late rejection,
finalization, hint suppression and routing, finalization before Exit, and
canceled-run Close.

### D201

**Optional admission has per-domain task-count limits.**

These live-mode limits complement D198's paint watermarks and D200's exit grace:

- Copies: four total (one running, three waiting). `Queue.TryGoContext` counts
  under its handoff lock and rejects without waiting; accepted copies stay
  FIFO. `/copy`/selection return busy/false, and OAuth callbacks report the same
  busy error through UI marshaling.
- Theme switches/previews: one running and one newest-pending load.
  `Queue.GoLatestContext` replaces a fixed pending key in O(1). It does not
  cancel/reorder running work; intermediate pending choices are superseded.
- Detached bash/compaction/reload: four parallel slots, no pending list.
  Excess work reports visibly; slots release on worker return, so ignoring
  cancellation still occupies a slot. Rejection warnings coalesce to at most
  one pending UI notification. Reload's boolean admission result restores its
  temporary loading screen/focus on rejection.

Overlapping paste reads and single-chunk transcript warming already coalesce.
These are not byte caps or global SDK/UI-post/model-turn/direct-output limits.
Mandatory saves retain unbounded, lossless FIFO admission/draining; committed
terminal frames are not evicted. Settings/theme JSON is unchanged.

Blocked-worker tests reduce 64 waiting copies plus one running to three waiting
plus one running, and 65 waiting themes plus one running to one successor plus
one running. Tests also cover FIFO/capacity reuse/latest replacement/shutdown,
busy feedback, warning coalescing, reload restoration, final theme choice, and
owner input painting with a blocked clipboard daemon.

### D202

**Optional terminal output waits before FIFO admission.**

At 256 KiB committed output, title/active-progress updates keep one newest
uncommitted hint each until recovery to 128 KiB, and the interactive OSC 52
fallback waits for capacity instead of writing raw stdout. Permanent shutdown
discards only uncommitted metadata, never committed frames. The FIFO and its
waiters are `ProcessTerminal.writesMu` in the
[lock inventory](ARCHITECTURE.md#lock-inventory).

#### Direct terminal output inventory

D198's paint watermarks do not cover direct terminal writes. The direct-write
inventory distinguishes producers rather than imposing a lossy cap on the
terminal's generic FIFO:

- Differential main/fullscreen paints, cursor/screen commands, alternate-screen
  transitions and scrollback replay retain lossless committed FIFO admission.
  Renderer paints remain scheduled through D198; a large frame can overshoot.
- Bracketed paste, keyboard negotiation, color queries/subscriptions, cursor
  restoration, progress clear and graceful-exit hints are essential protocol or
  lifecycle output. They do not wait for optional admission. Queries with reply
  deadlines cannot be delayed behind optional output without changing semantics.
- Window-title updates and active-progress refreshes/keepalives are redundant
  metadata. At 256 KiB of committed queued plus in-flight output, they defer
  before enqueueing. There is one newest-pending slot per kind, not a mutation
  of any committed FIFO entry. The writer admits deferred hints after recovery
  to 128 KiB or less, without requiring another input event. Progress clear
  invalidates pending active hints, and stopped ticker generations cannot
  reintroduce an active indicator. Permanent shutdown discards uncommitted hints.
- Interactive clipboard OSC 52 fallback previously wrote raw stdout from its
  worker, bypassing terminal ordering, backlog measurement and exit policy.
  `CopyTextToClipboardWithOSC52` injects the fallback sink, while retaining the
  platform helper order and existing 100,000-byte encoded-payload limit. The
  app captures its stable terminal sink at construction. ProcessTerminal uses
  `WriteOptionalContext`; custom terminals retain their own Write behavior.

`WriteOptionalContext` is an off-loop API. It waits before accepting a complete
packet until committed bytes plus packet length fit within 256 KiB and no
renderer frame is open. Cancellation, output finalization or permanent shutdown
release waiting producers without dropping accepted output. Packets larger than
256 KiB are rejected rather than split through escape sequences or frames.
Accepted packets retain FIFO ordering. Admission is not a delivery confirmation;
D200 still governs display output remaining at exit. D201 bounds app clipboard
jobs (including waiting producers) to four; this API does not bound arbitrary
SDK callers that spawn their own waiting goroutines.

A title stays one atomic value: an oversized title on an idle terminal is
allowed to overshoot instead of truncating or deadlocking. Deferred metadata
memory is therefore bounded by one title value plus one fixed progress sequence,
not by an absolute title-byte limit. Generic `Write`, standalone clipboard APIs
and standalone fullscreen selection defaults retain compatibility; this is not a
global hard byte cap or an admission rule for arbitrary SDK writes. No saved
session/settings JSON or provider payload changes.

Blocked-writer regression: 64 repeated same-title/progress updates plus 10
virtual keepalive ticks formerly added 1,296 committed bytes behind a 262,144-byte
in-flight prefix. Now they add zero committed bytes while stalled, retain only
newest metadata, and recover without replaying active progress after clear.
Tests also observe waiting/canceled optional admission, responsive essential
writes, atomic frame/FIFO recovery, oversized-title progress, injected clipboard
fallback errors, and app-owned OSC 52 routing. Existing D198 owner-loop
blocked-console input tests and the SSA UI-blocking gate remain active.

### D203

**Transcript resize warming yields every 64 direct children.**

Profiles identified the full Container walk, Markdown lex/wrap, and GC as the
resize cost, not queues/I/O. A 500-pair fixture took 35.53 ms and 10.48 MB per
resize (10 iterations); initial single probes of roughly 1 MB paste/tool updates
took 17.30 ms/18.26 ms.

An owner-only resize document wraps chat. After a complete frame exists, width
changes warm at most 64 direct children per Render and request continuation.
The previous complete flattened frame stays visible, never a partial new-width
frame. Ancestor cache skipping disables while incomplete. Width/child-identity
changes restart the snapshot; publication renders current children so stale
prepared content cannot replace newer state. No workers mutate attached children.

First-chunk cost fell to 1.45 ms and 0.59 MB (Linux/amd64, 10 iterations).
Remaining chunks are outside timing: this reduces per-call latency, not total
work. Opt-in benchmarks do not become ordinary timing assertions. Tests check
chunk bounds, cached-parent continuation, app composition, ordered frames, and
superseded width/child snapshots.

The bound counts children, not time; one large child, initial mount, paste,
streaming, flattening, or custom renderers can still dominate. Layout can call
Render repeatedly per paint. Frames may briefly be stale on resize. Standalone
containers, ownership, JSON/provider payloads, and D198/D202 output policy remain
unchanged.

### D204/D205

**Large built-in Markdown and tool results prepare private snapshots off the owner loop.**

A 16,000-pair heading/paragraph fixture (about 1 MB) took 296.63 ms and
114.11 MB cold (Linux/amd64, three iterations), dominated by Markdown/token keys
and GC. D203 cannot yield within one large child. Upstream formats both
synchronously: assistant text in `interactive-mode.ts` (`f9a26365`), and
`core/tools/renderers/{read,bash}.ts` for expanded read and both shell modes.

At 64 KiB source or more, built-in assistant text/thinking and live/replayed
expanded read, bash and powershell submit a private snapshot to the app's
optional backend and display prior complete results, or `Preparing message...`
and `Preparing tool output...`. Both share one four-job budget (one running,
three pending); rejection retains no queued work and requests a later paint.
Workers capture content, expansion/partial state, concrete theme/style and
transform configuration, key hint, truncation/full-output metadata, and copied
slices or pointers, never live caches; persisted JSON metadata up to 16 KiB is
copied, not decoded on-owner, and elapsed clocks remain owner-owned and live.

The app posts ancestor invalidation to the next owner turn: doing it
synchronously during Render let that frame cache the rejected placeholder as
unchanged, and when every accepted job was then superseded, the newest content
stayed pending forever. `TestRejectedMarkdownPreparationRetriesAfterSupersededWork`
drives that full-queue/stale-completion ordering and confirms retry after
capacity returns.

Owner-posted completion installs caches only for matching
content/width/style/expansion/theme/backend generations, including returns to
cached widths, and dirties ancestors. Teardown uses D199/D200 cancellation/post
gates; a running parse may finish privately but cannot publish canceled results.
Empty complete frames remain valid rather than resurrecting old content.
Detached session `Prepare` stays synchronous with no nested submissions, to avoid
recursive admission. Standalone Markdown, custom assistant transformers, custom
callbacks, plain-text tools, images, unknown metadata objects, JSON metadata over
16 KiB, raw fallback and other tool types stay synchronous unless explicitly
opted into a captured-safe backend. No UI-state lock or JSON/provider change is
added; old complete lines can briefly remain during changes.

Admission-only cost, not end-to-end latency. Linux/amd64, three iterations: a
Markdown admission measured 0.024 ms and 3,704 bytes; for a 1,050,000-byte
expanded fixture, read cold cost 60.31 ms/28,389,757 bytes with admission
0.077 ms/21,216 bytes, and bash cold 59.00 ms/23,180,128 bytes with admission
0.034 ms/5,592 bytes. Admission uses a sink, including construction and
`UpdateResult`. Worker allocations/GC, ANSI wrap/tracking, concatenation, final
flattening and the synchronous paths above remain limits (D206).

Tests: `TestRejectedMarkdownPreparationRetriesAfterSupersededWork`, plus cases
covering identical completed Markdown and tool output, blocked-worker input,
bounded admission, live/replay composition, stale
cached-width/content/theme/generation rejection, copied values, custom callback
ownership, persisted metadata, empty-frame retention and synchronous detached
warming.

### D206

**Eligible tool workers also finish Box padding/backgrounds.**

Upstream `packages/tui/src/components/box.ts` styles/pads after child rendering.
D205 left this full pass on-owner: a 1,050,000-byte fixture's publication cost
15.90 ms read or 14.65 ms bash, about 10.63 MB/90,000 allocations.

Built-in headers/default shells capture header lines, concrete background, and
elapsed text on-owner. The same worker finishes a detached Box frame;
generation-matching completion installs results and adopts its cache, rebinding
metadata to original owner children. Attached components, callbacks, and clocks
never run on workers. Custom call headers and self-render shells do not opt in;
standalone Box/detached synchronous warming remain unchanged. D204/D205's
budget and lifetime guards apply without a new queue or lock.

`Box.AdoptPreparedFrame` is owner-only: generation, current child lines at width,
padding, child count, and background sampling must match. The handed-off snapshot
must remain immutable. Later changes invalidate normally; mouse callbacks and
coordinates remain original. If time advanced during preparation, only trailing
clock rows/bottom padding repaint.

Linux/amd64, three iterations: owner publication fell to 1.47 ms read/0.994 ms
bash, each 1,024,312 bytes/8 allocations. Timing excludes fixture/worker
work, includes apply/first owner render, and is not end-to-end latency. Padding
moved rather than disappeared; flattening, headers, retained-frame invalidation
(D207), and GC remain limits. Tests cover identical frames, no full owner pass,
stale rejection, timers, custom headers, geometry/background rejection, and
original mouse targets.

### D207

**Pending updates retain the completed tool Box frame.**

Upstream `tool-execution.ts` rebuilds shells and Box restyles lines. D205/D206
still repainted retained raw output after invalidation: a 1,050,000-byte fixture
cost 14.83 ms read/15.88 ms bash, about 10.15 MB/90,000 allocations for pending
invalidation/admission/render.

Eligible tools now retain complete header/padding/background frames during
replacement preparation. Prepared metadata is separate from displayed metadata:
an unpainted completion cannot replace retained-frame geometry. Cold tools use
the pending label; synchronous fallback/collapse/empty paths, custom headers,
and self-render shells keep existing contracts. Content/width/theme changes
admit work without repainting old large output on-owner.

Only two clock rows restyle with the retained frame's concrete background/width.
`ChangedFrom` describes the returned frame for parent prefix reuse. Mouse dispatch
uses displayed width/layout, not pending width, avoiding full attached renders
on resize clicks; original result callbacks still use current owner state.
Originally all pending tools were unversioned and copied slices when clocks
changed; D208 now versions accepted pending work while keeping busy work
retryable. The D204/D205 budget, generation checks, teardown guards, and unchanged
JSON apply.

Linux/amd64, three iterations: read pending work fell to 0.061 ms/1,997 bytes/
48 allocations; bash to 0.039 ms/1,800 bytes/43 allocations. This excludes initial
preparation/workers, not an end-to-end claim. Old header/theme/width may remain
visible; large headers, busy clock copies, flattening, and GC remain limits.
Tests cover retained frames without attached background passes, replacements,
live cached-parent clocks, busy retries, stale rejection, and resize mouse routing.

### D208

**Accepted pending clocks mutate retained rows with owner revisions.**

Upstream `packages/coding-agent/src/core/tools/renderers/bash.ts` updates a
trailing elapsed label. D207 copied the entire pending frame for every clock
change because unversioned parent caches compare slices. Now only
unadmitted/rejected work is unversioned. Accepted pending work reports owner
Container revisions and its first changed row, allowing two-row mutation and
parent Box prefix reuse without modifying private worker snapshots.

Busy/unadmitted clocks still copy slices so skipping parents retry admission
and see ticks. Completion/source changes keep existing invalidation/generation
rules. No queue, lock, worker, or JSON/provider changes.

Linux/amd64, 20 iterations with blocked accepted replacement over 1,050,000 bytes:
a tick fell from 1.055 ms/484,070 bytes/17 allocations to
0.002456 ms/684 bytes/16 allocations. This isolates tick/render, not parents,
workers, or input latency. Headers, busy copies, flattening, and GC remain limits.
Tests cover backing reuse/revision changes, cached-parent clocks, retries,
Box tail updates, stale rejection, and displayed resize geometry.

### D209

**Container reuses flattened storage even for first-child changes.**

Upstream `packages/tui/src/tui.ts` allocates a flattened line array per render.
Pier reused later-child suffixes but first-child changes built scratch storage,
allocated, and copied again, penalizing nested single-transcript/tool containers.
All child indices now rewrite the changed suffix in existing owner storage.
Capacity grows geometrically; initial render, invalidation, and structural cache
drops still rebuild. Shrink clears removed string references. Revisions and
`ChangedFrom` propagate in-place changes through Containers/Boxes. No additional
queue, worker, lock, or JSON/provider change is introduced.

Linux/amd64, 20 iterations with an allocation-free first child in 30,000 warm
lines: flattening fell from 1.406 ms/540,672 bytes/one allocation to
0.0265 ms/zero bytes/zero allocations. This measures flattening only, not
Markdown, workers, terminal paint, or input latency. Changed-suffix copies remain
linear; invalidation/growth, headers, busy copies, and GC remain limits. Tests
cover reuse, zero warm allocations, cleared references, output/growth/width,
and nested version propagation.

### D210

**Persistence failure is distinct from queue completion.**

Upstream `core/session-manager.ts` synchronous writes throw on filesystem errors.
Pier's off-loop `rewriteFile`/`writeSessionLine` formerly discarded errors;
`FlushWrites` only confirmed draining, failed initial writes set `flushed`, and
missing serializer cases silently dropped entries. Appends could therefore
report success with a headerless/truncated file.

`SessionWriteError` now records rewrite/append/marshal/mkdir failures with path
and operation. `FlushWrites` drains accepted work and returns unresolved errors;
`DrainWriteErrors` clears diagnostics without disk waits; `WriteErrorsReady`
coalesces nonblocking wakeups for idle UI reporting. Failed writes mark state
uninitialized, forcing the next save to rewrite the full accepted prefix.
Each append captures an immutable prefix of the append-only entry slice so
recovery cannot duplicate later queued entries. New sessions/branches replace
write state, preventing old worker generations from publishing into replacements.

The UI selects on wakeups and reports chat errors. v1.5.0's `_appendEntry`
rolls the in-memory entry, leaf and id map back when its synchronous persist
throws; pier cannot apply that after an off-loop failure because later entries
may already reference the failed one. It keeps the accepted prefix in memory
and the next save rewrites that prefix (the failed append marked the state
uninitialized), so the file never gains a child with a missing parent; a failure
with no later append leaves memory ahead until the reported error is handled.

Teardown drains saves, then routes unresolved diagnostics through D200's output
grace, never direct stdout. Print mode flushes on ordinary and signal returns;
persistence failures report on stderr and exit 1 on ordinary returns, while
signal returns keep 129/143, so JSON stdout stays clean. Formats are unchanged.

Tests cover sync/queued initial and append failures, prefix/truncation
recovery, per-task duplicate prevention, coalesced wakeups, idle reporting,
teardown, and print exit codes.

### D211

**Provider rebuilds publish atomically.**

Upstream `core/model-runtime.ts.rebuildProviders` clears providers then publishes
one at a time through `recomposeProvider`. Go readers could observe a missing
configured provider during that window. Pre-prompt `Models.CheckAuth` interpreted
"provider not composed" as "no auth configured", producing
"No API key found for anthropic." through `FormatNoAPIKeyFoundMessage`.
`TestSubmitFromEditorReachesSession` then hit its 30 s deadline. Under CPU load,
200 runs produced seven failures and five "provider not composed for anthropic"
diagnostics.

Pier builds without publishing (`composeProvider`), then swaps the whole map
under one lock (`ai.Models.ReplaceProviders`), superseding in-flight refreshes
for replaced IDs. Single-provider `recomposeProvider` remains unchanged.
`TestRebuildProvidersPublishesTheWholeSet` concurrently rebuilds/reads and failed
on the old shape around iteration 1650 of 2000.

### D218

**The combined system-color query waits off the owner loop.**

Upstream `theme-controller.ts.queryTerminalColors` and `interactive-mode.ts`
await `this.themeController.waitForTerminalColors()` before building the header;
JS yields to dispatch replies. Blocking Pier's owner prevented dispatch and
always consumed the full 100 ms `TERMINAL_QUERY_TIMEOUT_MS` before first paint
(measured ~150 ms regardless of terminal).

`BeginTerminalColors`/`TerminalColorWait` in `tui/terminalqueries.go` and
`tui/render.go` register/write on-owner, wait on a goroutine, and apply through
`Marshal`; late replies apply through `onLateReply`. Pier paints the fallback
before colors settle, then repaints, unlike upstream's single initial paint.
First-frame median improved from ~155 ms to ~53 ms. D165 covers raw-mode timing
and OSC 11 listener fan-out.

Because the wait moved off the loop, a timed-out query's snapshot and a late OSC
11 reply can apply in either order. `querySystemColors` folds every report into
the stored colors (upstream `applyTerminalColors` merges field by field), so an
empty timeout result cannot clobber a background that arrived after the timeout.
Before the merge, a timeout applied after the standalone listener's reply zeroed
the background and the system theme lost the terminal's real appearance.

The retained blocking OSC 11 background and color-scheme helpers also use the
existing query handoff mutex for pending requests and timeout/reply settlement.
Scheme waiters are separate from owner-only listener registries; off-loop cleanup
never mutates attached callbacks. Listeners run after unlocking and before the
scheme waiters receive their results. No UI-state lock is added.

Because the first paint legitimately precedes the reply, the system theme keeps
upstream's pending state: the controller marks the terminal colors pending when
it takes over, and `buildSystemTheme` passes `saturation: 0` plus
`appearanceHint: getTerminalTheme()` until `SetSystemTerminalColors` records the
first report. The frames before the reply are terminal-default (grayscale)
rather than ANSI palette colors with a guessed appearance, so the startup look
does not depend on whether the reply beats the paint. The D193 signal panel fills
follow the detected appearance, so they too wait for the first report: choosing
them from the environment fallback made launch show deep-green tool boxes on one
run and the reported bright variant on the next.

Reference: pinned `f9a26365`
`packages/coding-agent/src/modes/interactive/theme/theme-controller.ts` (the
constructor's `markTerminalColorsPending()`) and `theme.ts` `createSystemTheme`.

Tests: `TestProbeSystemColorsDoesNotBlockTheCaller`
(`coding/interactive/interactive_test.go`) and
`TestRendererBeginTerminalColorsWaitsOffLoop` (`tui/terminalcolors_test.go`) for
the off-loop wait; `TestStaleSystemColorSnapshotDoesNotClobberLateBackground`
for the merge; `TestBackgroundQueryTimeoutReplyRace`,
`TestColorSchemeQueryTimeoutReplyRace` and
`TestColorSchemeQueryWaitsForPriorListeners` for the blocking helpers; and
`TestSystemThemeStartsGrayscaleUntilColorsAreReported` for the pending state.

### D219

**The adaptive system theme uses Pier amber.**

Upstream `packages/coding-agent/src/modes/interactive/theme/system-theme.ts`
generates colors from terminal background/palette. Pier keeps generation and
appearance selection, then shifts `accent`, `borderAccent`, `customMessageLabel`,
`mdCode`, and `mdListBullet` to amber in OKLCH, preserving generated chroma and
adjusting lightness only to retain contrast. Without RGB background it uses ANSI
index 3, supplied by the terminal palette. D154's dark/light overrides already
use amber; this extends identity to default `system`.
`TestSystemThemeAccentFollowsTerminalAppearance` checks hue, contrast on light/dark
backgrounds, and indexed fallback.

### D220

**Interactive startup skips the create-time catalog refresh; the background
pass does it.**

Upstream `packages/coding-agent/src/core/sdk.ts` refreshes the model catalogs at
create (`refreshOnCreate` defaults to true). When the persisted
`models-store.json` is older than four hours (`RemoteCatalogRefreshIntervalMS`),
that makes the first launch after a break wait on one HTTP request per provider,
bounded by the 15 s `ModelRefreshTimeoutMS`. Pier keeps the create-time refresh
for print mode and `--list-models`, which resolve a model before any background
pass, but the interactive mode runs create with `AllowModelNetwork: false`: it
restores the persisted overlay and availability snapshot from
`models-store.json` without a request, and the `RefreshModelCatalogs` pass that
`interactive.Run` already schedules after startup performs the network refresh.
Startup for an interactive session after the freshness window drops from the
request time to the store-load time (~260-310 ms to ~25 ms on the development
host), and the catalog still updates a moment later through the same runtime.

Tests: `TestCatalogRefreshAllowedAtCreate` (`cmd/catalogrefresh_test.go`) and
`TestCreateModelRuntimeOfflineCreateLoadsTheStoreWithoutNetwork`
(`coding/remotecatalog_test.go`).

### D221

**A malformed finished tool call's `argumentsError` carries the Go decoder
message, not V8's.**

Upstream v1.4.0 (`parseToolCallArguments`, `ai/utils/json-parse.ts`) sets
`argumentsError` from the `JSON.parse` (or repair) `SyntaxError` message when a
finished tool call's complete arguments text is not a JSON object. The port
produces the same shape (`<message>`, a blank line, `Received arguments:`, the
raw text), the empty `{}` arguments and the `Invalid arguments for tool "x":`
validation failure, but the leading message is `encoding/json`'s, which differs
from V8's wording (`invalid character ...` vs `Unexpected token ...`). The
model-facing content (the raw text that failed) is preserved.

Tests: `TestParseToolCallArguments`, `TestValidateToolArgumentsReportsMalformedArguments`
(`ai/jsonparse_test.go`, `ai/validation_test.go`) and
`TestStreamOpenAICompletionsMalformedFinalArguments`
(`ai/openai_completions_test.go`).

### D223

**The user goal extension is re-ported as a builtin internal package.**

`~/.pi/agent/extensions/goal` is an installed user extension, not stock pi, and
the port has no extension host (D41). An earlier builtin was removed, then
re-ported as tree code at the user's request: `internal/goal` holds the state,
machine, command parser and renderers, `coding.GoalController` is the host
glue, and `coding/interactive` renders the transcript and tool cards.

The port follows the current extension sources, which are newer than the
removed builtin: `agent_before_settle` (continuation with a hidden round
message) replaces `agent_settled`/`retry_due`, `goal_replace` and the
`version` field exist, and each admitted round folds its token/cost usage.

Because the feature is native, the integration does not keep the extension's
host-object shape. Instead of an injected host and a callback sink bound after
construction, the session owns its controller: `SessionConfig.Goal` makes
`NewAgentSession` build `GoalController` against an unexported `goalSink`
adapter, register the tools, and replay the branch. `AgentSession.Goal` is a
plain field (like `CacheWarmer`), the `agent_end` hook is called from
`handleAgentEvent` before listeners see the event, and the tool-exposure policy
is the pure `goal.DesiredToolNames` next to the state machine. UI notices
produced during construction (the restored-goal notice) are buffered and
delivered by `SetUIHooks`. The interactive mode installs that posted UI hook
and the idle-round launcher on every session bind, including `/new` and switch,
so replacement controllers do not silently buffer notices. The owner checks
the originating controller before applying a posted notice, rejecting outgoing
notifications even if they were already enqueued. `/reload` calls
`Start("reload")` without re-reading the branch by hand. Tree navigation
moves the branch the goal is folded from, so it re-folds the goal from the new
branch, disarmed as a fork would be, while goal transitions are held across the
leaf move: a goal set on the abandoned branch is not kept, and no command
persists against it once the leaf has moved
(`TestGoalFollowsTheBranchAcrossTreeNavigation`,
`TestAgentSessionConcurrentGoalCommandsKeepTranscriptAndGoalReplayable`).

Idle round delivery uses the host work scheduler (D143). A queued closure
checks that its goal id, revision and pending turn still identify an armed,
active reservation before starting a run; pausing, clearing, replacing or
pausing/resuming while it waits invalidates it. The session sink also checks
its existing disposed flag before delivering deferred goal work, since disposal
need not change the durable goal reservation
(`TestDisposedSessionDoesNotStartAReservedGoalRound`). The round's run start
re-checks it in the critical section that installs the run, so a round racing
`Dispose` cannot start a run the abort misses
(`TestReservedGoalRoundRacingDisposeLeavesNoUnabortableRun`). A rejected resume leaves
activation unchanged, including for terminal completed goals
(`TestGoalResumeLeavesCompletedGoalDisarmed`). Already-started work retains
its existing cancellation policy. Tool exposure is synchronized before a
trigger-turn message can start an idle model request inline, so the first round
has the active goal's tools rather than waiting until that run returns.
Machine transitions and their durable append effects share the controller lock
(see `coding.GoalController.mu` in the
[lock inventory](ARCHITECTURE.md#lock-inventory)), so concurrent goal tools
cannot persist clear/create entries out of order.

The two tools (`get_goal`/`set_goal`, D234) are registered in the session tool
registry and join the default active set. Unlike the extension, an explicit
`--tools` allowlist still filters them out, because `SetActiveToolsByName` owns
pier's allowlist semantics. The `registerMessageRenderer` for hidden
`pi-goal-event` messages is not ported (those messages are `display:false`, so
the transcript never draws them); the `pi-goal` and `pi-goal-turn` entry
renderers cover the visible cards. Durable entries are published as
`entry_appended` events after the controller unlocks (upstream emits on append),
and entry renderers receive the entry's payload, so a live transcript draws the
goal cards without a reload. Publisher admission is released with a defer, so a
session listener that panics through the tool dispatcher's recovery does not
disable later goal-card publication
(`TestGoalPublisherResumesAfterRecoveredListenerPanic`).

The tool cards are multi-line like the built-in ones: `set_goal` shows the
objective as a wrapped body with a compact created/replaced outcome line, and
`get_goal` shows state, objective, budget usage and any stop reason, with a
click/expand preview for long text (`internal/goal/render.go`). Goal cards leave
one blank line between nonempty sections: title, status, objective, optional
budget/blocker details, and tool outcome (including errors). This applies to
creation, completion, blocked, clear and empty-goal results as well as durable
lifecycle cards. Label-only events and admitted-round entries remain compact.
Handled mouse events mark the custom-entry wrapper dirty, so renderer-local
expand/collapse changes invalidate its revision and repaint in the cached
transcript.

A collapsed goal card is capped by lines, not characters: the same five-line
preview the shell card uses, followed by `... (N more lines, click or expand for
full text)`. One long line is shown whole, and a collapsed preview keeps its
first lines as written instead of flattening them.

A successful objective `set_goal` action shows one tool card, rather than also
showing its durable create and replacement-clear cards. This user-requested
presentation difference matches the result's goal ID to the create card and,
for a replacement, its immediately preceding clear record. The owner retains
these component references only while objective tools are pending, then removes
the redundant cards after success. Replay applies the same rule. Command-driven
changes, errors and incomplete tool calls keep their lifecycle cards. All
clear/create records and append events remain intact for persistence and replay.

Tests: `internal/goal`'s state/machine/command/render suites,
`coding/goalcontroller_test.go` (effect application, replay, tool exposure,
continuation/error/abort outcomes),
`TestSessionReplacementKeepsGoalCommandNoticesVisible` (initial/new/switch),
`TestSessionReplacementRejectsRetiredGoalNotices` (posted/late callbacks), and
`coding/interactive/goalrender_test.go` plus `toolrenderer_goal_test.go`.

### D224

**A pending goal round's hidden prompt is restored after compaction.**

The upstream goal extension queues one `pi-goal-event` round message at
`agent_before_settle` (`~/.pi/agent/extensions/goal/index.ts`). A compaction
between tool calls can summarize or remove that message while the round is
still active. The machine retains its pending turn, but the next model request
may no longer have the round instructions. `GoalController.roundPromptIfMissing`
checks the post-compaction agent messages before each next assistant request
and restores the hidden round message only when no `pi-goal-event` round
matches the active goal id and turn. Round-event details carry the current
`goalId`, so a prior goal's round 1 cannot suppress a different goal's round 1.
Paused, completed, and unarmed goals do not inject a reminder. Matching the
custom event type, goal id, and turn avoids duplicates.

This Go-port-local repair borrows the per-request reminder reconciliation
pattern in OpenCode's Plan plugin (`packages/core/src/plugin/plan.ts`, commit
`37e3912d8ea5814593b8591bdc85f91cb69949e2`); the upstream goal extension does
not reconcile round prompts this way.

Tests: `TestGoalRoundPromptSurvivesCompactionWithinRound`
(`coding/goal_compaction_test.go`) and
`TestGoalRoundReminderDoesNotReusePreviousGoalsTurn`
(`coding/goalcontroller_test.go`).

### D225

**Session listing scans message metadata instead of decoding every message.**

`buildSessionInfo` (the session picker's per-session summary) walks each stored
message for its role, timestamp and user/assistant text. The typed decoder
materializes every block, including thinking, tool-call arguments and
tool-result bodies that the listing never reads; on a 100 MiB session that was
almost the whole cost. The Go port scans the raw message instead, taking the
fields it needs and skipping the rest in place, with the typed decoder as the
fallback for any shape the scanner does not fully understand
(`coding/session_manager.go`'s `scanListingMessage`, the same contract as the
lazy loader's `scanSessionLine`).

The scanner validates structure only where it reads values, so for a session
whose message JSON the typed decoder would reject (a malformed block field, an
invalid number), the listing may still report that message's metadata where
upstream's `parseSessionEntryLine` would drop the entry. Valid sessions list
identically; `TestScanListingMessageMatchesTypedDecode` pins the agreement for
the shapes both accept.

The lazy loader's `scanSessionLine` is stricter: its
message member must be strictly valid JSON, or the line falls back to the
typed decoder and is dropped like upstream's `JSON.parse`. It previously used
a bracket counter that accepted invalid escapes, raw control characters,
leading zeros and trailing commas and could turn a corrupt line into a message
shell (`TestLoadEntriesBufferedRejectsInvalidMessageJSON`,
`FuzzSessionScanAcceptsOnlyValidJSON`). Strict scanning costs about 2x the
metadata scan (3 MiB: 2.4 ms to 5.7 ms; still about 600 MB/s). The fast string
reader also rejects invalid UTF-8 so the caller decodes it like `JSON.parse`
(replacement characters); previously a malformed role or id kept its raw bytes
and the listing disagreed with the typed decode
(`TestSessionScanRejectsInvalidUTF8Strings`,
`FuzzScanListingMessageMatchesDecode`).

Measured on a 100 MiB session (30,314 messages): `buildSessionInfo` 1.7s to
0.3s, and a 105 MiB session directory lists in 0.3s instead of 2.0s.

### D226

**A custom message that lands between a tool call and its result is deferred.**

The goal controller appends its lifecycle note (`pi-goal-event`, `display:false`)
while the `set_goal` tool executes, so the session order is assistant tool
call, goal `custom` entry, goal `custom_message`, tool result. `ConvertToLlm`
turned that note into a user message, and the OpenAI-compatible transform treats
a user message as interrupting the tool flow: it synthetically answered the call
and left the real result behind a user message, so opencode-go rejected the
request with `Messages with role 'tool' must be a response to a preceding
message with 'tool_calls'` (request reproduced from the 100 MiB session: one
orphan tool result).

`ConvertToLlm` holds converted custom messages while an assistant message's
tool calls are unanswered and emits them after the results, mirroring the
transform's existing transparency for system messages. Genuine user messages
are untouched (they still interrupt tool flow through the transform). The note
stays in context, only after the result. This is Go-port-only: upstream has no
goal extension to interleave.

Any custom role is held, not just the goal event; the ordering rule is about
the tool pair, and the roles are out-of-band notes rather than turns.

### D228

**Mid-line `$$`/`\[` are literal text, not a paragraph split.**

Upstream's block LaTeX extension implements `start(source)` as
`/(?:^|\n) {0,3}(?:\$\$|\\\[)/`, and Marked reads a returned index as "the
preceding paragraph ends here". So `a $$x^2$$ b` parses as a paragraph `a`
followed by a pending `latexBlock` whose raw is `" $$x^2$$ b"`, and renders as
three lines with the raw display math; `a \[x^2\] b` splits the same way. The
same hook makes the whole parse quadratic: `start` scans the remaining source
once per block. Plain `marked.lexer` is linear (25.6 to 25.2 MB/s from 32 KB to
256 KB on paragraphs-only); adding only that `start` hook drops it to 5.7 to
0.9 MB/s, and pi's component render measures 2.36 ms at 16 KB against 302 ms at
256 KB.

pier treats `$$`/`\[` as block LaTeX only at a line start (after at most three
spaces) and as literal text otherwise, so `a $$x^2$$ b` stays one paragraph.
Only this mid-line case differs; line-start block math, inline `$…$` (including
upstream's closed-span validity checks in `internal/markdown/inline.go`), pending spans
and `\(…\)` all match upstream. Reproducing pi here would import the quadratic
`start` seam for an artifact no user asks for.

### D229

**A skip container serves its cached frame from an aggregate content revision.**

Upstream `packages/tui/src/tui.ts` re-renders the composed document every frame;
the fullscreen transcript's scroll child is the whole chat container, so a wheel
frame walked every mounted message (an interface assertion plus a `RenderVersion`
read per child) to decide reuse. On a long session that walk was the frame's
scaling term (47% of a 3000-pair expanded-thinking frame with the scrollbar
hidden, and it grew linearly with the mounted children).

Pier keeps a package-level `contentRevision` counter. Every content mutation
bumps it (`Container.dropRenderCache`/`BumpRevision`, the `Text`/`Spacer`/
`Markdown`/`Box` invalidations, `resizeDocument`'s multi-frame warm). A
`SkipUnchangedChildren` container caches the revision at the **start** of the
frame and returns its cached lines while that revision still matches, reading no
child revision at all. Caching the start revision (not the post-render one) is
what makes a child that bumps while rendering keep invalidating until it settles.
The invariant extends the existing `SkipUnchangedChildren` contract — every
child already had to bump on a change — to a global counter, so an unrelated
mutation costs one extra walk and never a stale frame. The cooperative resize
warm (`resizeDocument`, D203) calls the exported `tui.BumpContentRevision` so an
ancestor keeps re-rendering it across frames.

Linux/amd64, expanded thinking, wheel-style frame with the transient scrollbar:
500 pairs 304 µs/173 KB/865 allocs and 1500 pairs 478 µs fell to 238 µs and
~260 µs, so the frame is now flat in transcript size instead of growing with it.
This measures the render, not the terminal write. Tests pin the zero-revision-read
warm frame, descendant-mutation invalidation, the resize warm continuation and
the existing per-child walk-once behavior.

### D230

**The scrollbar repaints a cell without re-segmenting the line.**

Upstream `packages/tui/src/layout.ts` replaces a cell by slicing the line three
times and rebuilding the string. Pier's `SegmentGraphemes` built a `[]string`
with one header per character for ASCII, so a visible scrollbar row allocated
four such slices per frame (`GetGraphemeCellRange` plus three `SliceByColumn`
calls); `segmentGraphemes` was 59.6% of a scroll frame's allocated bytes.

`scanGraphemes` visits clusters without allocating, and `GetGraphemeCellRange`,
`SliceWithWidth` and `GetOsc8LinkAtColumn` use it. The scrollbar cell bytes are
unchanged (a golden table pins wide glyphs, tabs, ANSI and OSC 8), and
`replaceScrollbarCell` fell from 13,156 to 857 bytes/call. This measures one
cell replacement, not the whole frame.

### D231

**Syntax highlighting is built in.**

Syntax highlighting was removed earlier because Chroma v3 ran at ~0.5 MB/s on
the UI loop and made code fences a render stall. The `highlight` package is now a
from-scratch port of highlight.js 10.7.3 (the v1.4.0 reference engine), all 191
`lib/index.js` languages are registered, and `TestGoldenHighlight` matches the
reference HTML byte-for-byte on every fixture.

`coding/interactive/codehighlight.go` ports the reference's
`renderHighlightedHtml` and `buildCliHighlightTheme`: it walks the port's scope
tree, tracks the open scopes, resolves a scope by exact name then
`.`-prefix then `-`-prefix, colors each line with the innermost scope that has a
formatter (an empty line stays empty), and decodes the entities highlight.js
emits. A registered language gets per-token colors; any other language keeps
upstream's no-valid-language fallback, one `mdCodeBlock` color per line. The
scope-to-token map is upstream's (`keyword`->`syntaxKeyword`,
`built_in`->`syntaxType`, `literal`/`number`->`syntaxNumber`,
`regexp`/`string`->`syntaxString`, `subst`->`text`,
`comment`/`doctag`->`syntaxComment`, `meta`->`muted`,
`function`/`title`->`syntaxFunction`, `class`/`type`->`syntaxType`,
`tag`->`syntaxPunctuation`, `name`->`syntaxKeyword`,
`attr`/`variable`/`params`->`syntaxVariable`, `operator`->`syntaxOperator`,
`punctuation`->`syntaxPunctuation`, `emphasis`/`strong`/`link`->
italic/bold/underline, `addition`/`deletion`->
`toolDiffAdded`/`toolDiffRemoved`), so the ANSI differs from upstream only by the
theme palette (D154).

The reference builds highlight.js's HTML and then re-parses it; the port's
`highlight` package already returns the same scope tree, so
`renderHighlightedNodes` walks the tree directly and skips the HTML round-trip
(equivalent, since the HTML walk was exactly escape-then-unescape). On the 10.9
KB `internal/highlight/testdata/sample_big.go`, the wired path measures 1.86 ms
(5.86 MB/s) against the reference's JS wired path at 3.20 ms (3.42 MB/s) in the
same session, so the stall does not return. The port uses no third-party
highlighter: `github.com/alecthomas/chroma/v3` and its indirect
`dlclark/regexp2` dependency stay removed, keeping the binary-size and startup
gains of their removal.

Auto-detection follows `core.js highlightAuto`: relevance first, then the base
language of a `supersetOf` pair (Arduino prefers C++), then the reference's
registration order, which `lang_order.go` holds as a generated list because Go
registration order is alphabetical and upstream registers `xml` and `yaml`
early. Manual begins (used where RE2 cannot express a rule) take part in the
same rule ordering: at one position the earlier rule wins, as in the reference's
alternation.

`RegexpMode` collapses the reference's zero-width outer regexp rule and its
inner `regexp` rule into one mode with `relevance: 2`: the port's lookahead guard
replaces the outer rule (RE2 has no lookaround), so both relevance
contributions must land on the guard-started mode. Mode relevance generally
follows `core.js` exactly — an undeclared relevance is 1, a declared 0 zeroes
the mode, and variant expansion inherits the wrapper's relevance — pinned by
`internal/highlight/testdata/relevance` (generated by running the pinned engine).

One divergence remains from the reference loader: pi registers 21 languages
eagerly and imports the rest lazily, so an uncommon language can render plain
until `loadAllHighlightLanguages` resolves. Pier registers all 191 at startup,
so an uncommon language is always colored. The token output is identical once
loaded.

### D232

**The agent may clear its own goal.**

The reference goal extension keeps `clear` human-only: its `update_goal` accepts
only `complete` and `blocked`, and `/goal clear` is the only way to tombstone a
goal. A model that judges the current goal irrelevant or superseded can only
complete it (claiming an outcome it did not reach) or block it (after three
rounds), and `create_goal` refuses while an unfinished goal exists ("A goal
already exists. Clear it first."), so it cannot start the corrected goal in the
same turn.

Pier exposes `clear` to the agent through its `set_goal` tool (D234), which
tombstones the goal through the same `OpClear` path as the human command and
stops goal work; the reply says so. Because the goal is gone, `set_goal` with a
new objective succeeds immediately after, so the agent can replace a stale goal
with the right one in one turn.

`goalClear` now also disarms and clears `pendingTurn`. The goal loop already
stopped because the view is nil, so the only change is a consistent snapshot
(the reference leaves `armed` set after a clear).

### D233

**`/goal set` overwrites a live goal without confirmation.**

The reference `/goal set` over an unfinished goal asks the human to confirm
("Replace goal?") before it tombstones the old goal and creates the new one; a
declined confirmation leaves the goal untouched. Pier overwrites directly: the
same `goal_replace` path runs (tombstone, create, queue the first round) with no
prompt, and the command replies "Goal replaced." The goal state machine and its
replay are unchanged.

The confirmation hook that existed only for this prompt is removed;
`GoalController.SetUIHooks` now installs the notify callback alone.

### D234

**The goal tools are `get_goal` and `set_goal`.**

The reference exposes three tools: `get_goal` (read), `create_goal` (create;
refuses a live goal), and `update_goal` (complete/blocked/clear, each guarded by
the exact `goal_id` and `revision` from `get_goal`). A model that wants to change
direction must clear first (D232), and every completion copies a ref back from
`get_goal`.

Pier collapses the write path into one tool. `set_goal` takes `objective` to
start the goal or replace a live one, and `status` (`complete`/`blocked`/`clear`;
`blocked_reason` for blocked) to end it. The exact id/revision guard is gone: the
tool acts on the current goal, so the model never has to copy a ref back, and a
replaced goal is tombstoned through the same `goal_replace` path so replay still
validates every step. The agent's objective path uses a create-or-replace
`goal_agent_set` machine event that does not queue a round (the run is active, so
`agent_before_settle` reserves the next one), unlike the human `/goal set`, which
queues the first round.

`get_goal` is the only other tool. `DesiredToolNames` keeps both active for the
whole session, so a goal transition never changes the request prefix (D418).

All three `set_goal` properties explicitly accept null, while remaining
optional. Reproducer: a caller exposes every property as required without
strict-schema conversion, forcing a non-null `status` alongside a new
`objective`; execution rejects both and retries cannot express the intended
call. Nullable properties let that caller send
`{"objective":"fix it","status":null,"blocked_reason":null}`. The reverse ends a
goal with a null objective. Exactly one nonempty objective or status is still
required; two active values and two null values remain errors. The regression
test exercises both strict and non-strict Responses declarations with all
properties required, normal agent validation, and execution. The upstream
counterpart is the extension's separate create/update tools, not a pi built-in
tool.

### D235

**Stdio RPC is a bounded, extension-free subset.**

Reference: pi v1.4.0 `packages/coding-agent/src/modes/rpc/{rpc-mode,rpc-types,jsonl}.ts`.
`coding/rpcmode.go` implements prompt/steer/follow_up/abort/clear_queue,
state/messages, model/thinking selection, queue modes, session introspection
(stats/entries/tree/fork messages/last assistant text), naming, `get_commands`,
compaction and retry controls, bash execution, and the session-replacement
commands (`new_session`, `switch_session`, `fork`, `clone`). It uses the
existing JSON event shaper, preserves optional correlation ids and response key
order, and keeps auth preflight off the command owner. Successful prompt
acceptance reports `started`/`queued`, after the run flag is installed,
independently of completion. The old boolean preflight callback remains
available to Go callers.

Deliberate boundaries and Go-specific behavior:

- Four pending prompt preflights may wait in addition to an accepted turn.
  Admission stays in input order; excess requests get a correlated failure,
  rather than growing an unbounded goroutine queue.
- Untrusted command shapes and required fields are checked explicitly. A valid
  id/type survives a field error; invalid envelopes and JSON syntax errors use
  `command: "parse"`. Parser error text is Go's, not JavaScript's engine text.
- A single unbuffered byte handoff serializes records and backpressures
  producers. Cancellation releases the owner and prompt workers even when an
  OS read/write cannot be interrupted. At most one input read and one output
  write may remain blocked until the OS releases them or the process exits;
  these pumps never mutate session state. In-flight output may be lost at
  shutdown, but accepted session saves drain without a deadline.
- RPC never opens the `--resume` picker or the cross-project session-fork
  confirmation. It rejects those paths with guidance to use noninteractive
  flags, and session-id warnings go to stderr, not protocol stdout. `@file`
  rejection follows upstream; images arrive through command payloads.
- `bash` and `compact` run off the read loop so a later `abort`/`abort_bash`
  can cancel them; the reference fires every input line without awaiting, which
  this port narrows to those two long-running commands. `abort` also cancels a
  manual compaction and branch summary (upstream `abort()` does).
- Session replacement runs through `RPCModeOptions.ReplaceSession`. The runner
  unsubscribes and disposes the old session after settling its workers, then
  builds and subscribes the replacement; with no factory the commands fail
  explicitly. `cmd` supplies the factory (upstream `createRuntime`): the new
  session shares the model runtime, settings and tool selection, a
  cross-project switch resolves that project's trust without a prompt and
  rebinds the one settings manager (D160), and the MCP first-turn hook is
  re-pointed at the new session. `export_html` renders through an injected
  `RPCModeOptions.ExportToHtml` seam because the exporter lives in
  `coding/interactive` and `coding` cannot import it; `cmd` supplies
  `interactive.ExportSessionToHTML` with the settings theme. Extensions/UI
  remain deferred; this does not wire the independent framed-CBOR server into
  the CLI. The typed subprocess client is ported separately in
  `coding/rpcclient` (spawn, id-correlated requests, `OnEvent`, wait/collect
  helpers, SIGTERM stop with a one-second kill escalation).
- `SessionManager.CreateBranchedSession` held the manager lock and then called
  the locking `GetBranch`, deadlocking every call. No prior caller exercised
  it; the RPC fork/clone path does, so it now uses the locked `branchLocked`
  helper (regression test `TestCreateBranchedSessionBranchesInPlace`).
- `get_last_assistant_text` omits `text` when there is no text. The reference
  runtime does the same (`JSON.stringify` drops the `undefined` value) even
  though its declared response type says `text: string | null`.
- `get_commands` lists prompt templates and then skills, each with `sourceInfo`.
  It never emits extension commands, which are out of scope.
- `set_auto_retry` writes the persisted retry setting
  (`settingsManager.setRetryEnabled`), the value the run loop reads, rather
  than the in-memory display toggle.

`cmd/rpcmode.go` unregisters and joins its signal waiter and returns 143/129
through the normal host cleanup path. The shared session queue-display lists
are mutex-protected across commands and agent events; listeners run outside
the lock. Queued user messages retain empty texts, image blocks and creation
timestamps. `AbortBash` now passes the tracked child context to execution,
matching upstream instead of cancelling an unused controller.

Tests: `coding/rpcmode_test.go` covers wire errors/correlation, LF/CRLF/Unicode
and large records, acceptance/events, queued templates/images/empty texts,
abort during auth and generation, admission limits, model/thinking/queue
selection, output failure/backpressure, and EOF accepted-save draining.
`coding/rpcmode_session_test.go` covers the session introspection, compaction,
retry and bash commands and the new field validation.
`coding/rpcmode_replace_test.go` covers new_session, switch_session, fork
(before/at), clone and the unavailable-factory errors.
`cmd/rpcmode_test.go` exercises CLI boot, noninteractive startup boundaries,
stdout cleanliness, signal unwinding, and an end-to-end `new_session` through
the real binary. `TestSessionAbortBashReachesExecution`
reproduces and guards the shell cancellation fix.
`TestRPCRejectsFieldTypesItCannotHonor` pins each rejected field type with its
message, the echoed command and an unchanged session;
`TestRPCValidToggleChangesTheReportedState` is its control. See
[Stdio RPC](ARCHITECTURE.md#stdio-rpc) for usage and the complete supported
subset.

### D236

**The unreachable reference packages are removed from the tree.**

Reference: pi v1.4.0 `packages/{chord,durable,telemetry}`; upstream's typed
host had already replaced its `client`, `protocol` and `server` packages before
v1.3.0. The port had counterparts for all of them, but none is reachable from
the built CLI: `go list -deps github.com/dat267/pier` never pulls in `chord`,
`chord/{delta,services,facets}`, `client`, `protocol`, `server`,
`server/testing`, `telemetry` or `durable`. The CLI runs the interactive, print
and RPC modes over `ai`/`agent`/`coding`/`tui`/`mcp`; the chord transport
belongs to the durable remote-execution host, which the CLI does not run.
`telemetry` was ported but imported by nothing: upstream `ai` only carries an
optional `telemetryContext`, which the port does not set.

The packages and their tests are removed from `main` and preserved on the
`unwired-packages` branch, which points at the pre-removal commit.
`go mod tidy` drops the dependencies they alone used
(`github.com/sgtdi/fswatcher`, `modernc.org/sqlite`). Later D-rows that describe
those packages are historical, not a description of the current tree.

Reintroducing any of them is a feature decision, not a port fix: wire it into a
runtime path first, then move it back from the branch.

### D237

**A fresh session persists its initial tool declaration, so a resumed transcript
resolves its loadout.**

Reference: pi v1.4.0 `core/agent-session.ts` `_restoreToolsFromTranscript`
(6f2f164ab) and `agent/agent.ts` `createMutableAgentState`. The agent seeds the
initial system message (prompt plus the active tools in `toolsAdded`) into
state, but the loop only emits that message when `declareToolChanges` finds a
change. On the first turn the seeded declaration already matches the executable
set, so nothing is emitted and the transcript holds only the later deltas (the
goal and MCP tools). `_restoreToolsFromTranscript` then replays the transcript's
declarations against an empty base, and because `_usesDefaultTools` restores
even when the caller passes tools, a default-tools session resumes with no
built-in tools, or with only the later additions.

Reproduced in the port before the fix: construct a session on a fresh
`SessionManager`, run one prompt, then construct a second session from the same
store. The second session's active tools were `[]` without the goal controller
and `[set_goal]` with it; the reference's transcript can omit the declaration
for the same reason.

The port appends the seeded initial declaration to the store once, when the
session has no prior entries and no caller-supplied initial messages, so the
transcript is self-contained and the restore resolves the recorded loadout. A
session already in the broken state (its transcript never declared the
built-ins) stays broken; resuming it with an explicit `--tools` list takes the
non-default-tools path, skips the restore, and recovers it.

v1.4.0 (`bd3c9b823`) resolves the loadout from every system message on the
branch, honors the removals those messages record, and activates extension tools
registered after the branch recorded its loadout. The port replays the same
declarations through `GetCurrentTools`, so removals and pre-compaction
declarations reach the restored set. Extension activation stays out of scope
(D41); MCP tools that register later are attached by the CLI's manager
(`AttachExtraTools`), not by this restore.

### D238

**The shell elapsed label ticks at 100ms instead of upstream's 1000ms.**

`core/tools/render-utils.ts` arms `setInterval(() => context.invalidate(), 1000)`
while a shell call runs, but its label formats with `toFixed(1)` (tenths), so
the running clock is displayed with a resolution its redraw period cannot show:
`Elapsed 2.0s` jumps to `3.0s` a whole second at a time. The port's
`shellElapsedTick` is 100ms, so the display moves by .1s and the tenths
resolution is real. Non-shell running tools keep the upstream 1s tick, and the
final `Took` value is unaffected (it reads the recorded duration). The cost is
ten small differential paints a second while a shell command runs.

### D239

**Every pause transition emits a context-only goal message.**

Reference: the installed goal extension's `machine.ts` (the extension source,
D223). It wraps up a completed or blocked goal with a `<goal_complete>` or
`<goal_blocked>` message, but a pause only appends the durable pause entry
(reload and a budget stop also notify the human). `agent_end` abort,
`agent_before_settle` abort/error and `/goal pause` therefore left the model
with no record that goal work had stopped, so its next turn still saw the
objective as a live task.

The port emits a `<goal_paused>` custom message (`pi-goal-event`, display false,
triggerTurn false, details `kind: "paused"`) on every transition to paused:
the round-end abort/error/budget stops, `/goal pause`, and the reload pause. It
carries the stop code and reason, the objective as reference only, and the
`/goal resume` hint. It stays context-only and never starts a run; reload and
the budget stop keep their notify. `DisplayBody` also strips
`<goal_paused>` so the dormant paused event card renders correctly if an event
renderer is ever wired. D243 extends the notify to every pause.

### D240

**Proxy resolution uses Go's transport, not upstream's node-http-proxy module.**

Reference: `ai/utils/node-http-proxy.ts` (`getProxyForUrl` /
`resolveHttpProxyUrlForTarget`, the `no_proxy` parser, the per-provider `env`
lookup) and its two callers. The port uses `http.DefaultClient`, whose transport
resolves `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY` and their lowercase forms through
`net/http.ProxyFromEnvironment` (`coding/httpdispatcher.go` seeds the two
uppercase forms from the configured proxy setting). Two upstream behaviors are
therefore absent:

- A provider-scoped `options.env` proxy (`resolveHttpProxyUrlForTarget(url,
  options.env)`) is ignored; only the process environment is read.
- Upstream's own `no_proxy` parser (bracketed hosts, `*.`/leading-dot/`*`
  suffixes, a per-entry port) is replaced by Go's `httpproxy` semantics, which
  also accept CIDR entries and `*`.

The two upstream call sites do not change the outcome: the Codex one feeds the
WebSocket transport, which is out of scope (D28), and the Bedrock one only
forces HTTP/1 and installs proxy agents when the AWS SDK would otherwise use
HTTP/2, while the port's client is already HTTP/1.1 over the shared transport.

### D241

**Headless stdout has no takeover; diagnostics are written to stderr.**

Reference: `core/output-guard.ts` (`takeOverStdout`, `writeRawStdout`,
`waitForRawStdoutBackpressure`, `flushRawStdout`), used by `main.ts`,
`modes/print-mode.ts` and `modes/rpc-mode.ts`. After takeover, upstream
redirects every stray `process.stdout.write` to stderr and serializes protocol
output through a raw tail that retries `ENOBUFS`/`EAGAIN`. The port does not
patch `os.Stdout`: a Go `os.File` write is blocking, so `coding/printmode.go`'s
`printStdout` mutex plus that blocking write already provide output ordering and
backpressure, and the diagnostics upstream would redirect are written to stderr
directly (`cmd/main.go`, `coding.FormatCLIDiagnostic`). The `--resume` picker,
which upstream's takeover would also send to stderr, instead draws on stderr for
the explicit headless flags (`--print`, `--mode json`) and on stdout otherwise
(`cmd.sessionPickerOutput`). `restoreStdout` has no counterpart.

### D242

**A goal stays active while the session retries a transient failure.**

Reference: the installed goal extension's `machine.ts` pauses on every
`agent_before_settle` outcome of `error`. Pier checks the session's
`willRetryAfterAgentEnd` result first. When auto-retry is enabled, attempts
remain, and the assistant error is retryable, the goal remains armed and does
not pause or enqueue a duplicate round. The retry continues the existing round;
its successful settle can reserve the next one. A final non-retried error still
pauses with `run-error`. User aborts, exhausted budgets, and reload pauses keep
their existing pause behavior (D239 covers the context-only pause message).

This applies to transient HTTP/2 stream resets as well: D171's classifier
recognizes Go's
`stream error: stream ID ...; PROTOCOL_ERROR; received from peer` and HTTP/2
GOAWAY wording, which upstream's fetch/websocket error list does not contain.

Tests: `TestAgentSessionRetryableFailureRecoveryKeepsGoalActive`,
`TestGoalControllerFinalFailureStillPauses`, and
`TestBeforeSettleRetryingKeepsTheGoalActive`.

### D243

**Every goal pause emits a human-facing notification.**

Reference: the installed goal extension's `machine.ts` (the extension source,
D223). Its `agent_before_settle` abort and error branches, and the `goal_pause`
branch, commit the durable pause entry without a `notify` effect; only the
budget stop and the reload pause notify. A goal that stopped after a run error,
or on a cancellation, therefore went silent in the UI even though the goal had
stopped.

The port emits `Goal paused: <reason>` (level `warning`) from every pause
branch: `agent_end` abort, `agent_before_settle` abort and error, the budget
stop, and the reload pause. `/goal pause` already notifies through the command
reply, so `goalPause` keeps that notice instead of adding a second. The
notification is additive: the durable pause entry and D239's context-only
`<goal_paused>` message are unchanged. A retryable failure that the session
retries never pauses, so it emits no notice (D242).

Tests: `TestAbortedGoalAttemptPauses`, `TestBeforeSettleAbortDurablyPauses`,
`TestBeforeSettleProviderErrorPauses`, and
`TestGoalControllerFinalFailureStillPauses`.

### D244

**`find` keeps leading and trailing whitespace in result paths.**

Reference: `core/tools/find.ts` trims each fd output line
(`rawLine.replace(/\r$/, "").trim()`) before relativizing it. For a file whose
name legitimately begins or ends with a space, that trim yields a path that does
not exist, so the model cannot read what it just found. The port removes only the
trailing carriage return and preserves the rest of the name; the trim is the
upstream defect here. Every other line-normalization rule matches: empty lines
are skipped and the path is still relativized against the search root.

Test: `TestFindToolPreservesWhitespaceInFileNames`.

### D245

**MCP HTTP URLs in WHATWG special-scheme form are stored canonically.**

Reference: `core/mcp-servers.ts` validates with `URL.canParse` and retains the raw
config string. The JavaScript HTTP client later resolves special URLs such as
`http:localhost:8080/mcp` and backslash separators. Go's `net/url` does not
perform that resolution. The port validates with equivalent effective URL
semantics and stores the normalized absolute URL so `net/http` and the MCP
transport reach the same host and path. Ordinary absolute HTTP(S) URLs are
retained unchanged. The WHATWG parser's whitespace preprocessing (leading and
trailing C0 controls/spaces stripped, tab/CR/LF removed anywhere) is applied
before validation and parsing, so a config URL with a stray space or newline
loads as upstream's does; the stored effective URL is the stripped form.

Tests: `TestValidateMcpServerConfigNormalizesSpecialHTTPSchemeURL`,
`TestValidateMcpOAuthNormalizesSpecialLoopbackCallbackURL`, and
`TestValidateMcpServerConfigMessages`.

### D246

**A `!` command renders through the shell tool's frame.**

Reference: `interactive-mode.ts` `handleBashCommand` (the frame goes into
`pendingMessagesContainer` while `session.isStreaming`, and
`flushPendingBashComponents` moves it into the transcript only on a normal
submission) and `components/bash-execution.ts` (its own bordered `$ command`
frame with a 20-line preview, status-line hints and a loader).

Upstream renders a manual command with a component of its own, keeps it in the
footer dock while the model streams, and only shows it in the transcript on the
next submission; the dock sizes to its children, so on a 30-row terminal a
completed preview leaves the transcript one row. The port treats the command as
a manual shell **tool call**: it builds the same `ToolExecutionComponent` a
model `bash` call uses (with `core/tools/renderers/bash.ts`), so the call line,
collapsed preview and hidden-line hint, click-to-expand, partial/error
backgrounds and the Elapsed/Took label are upstream's tool behavior, and the
frame joins the transcript as soon as the command is triggered.

The session entry is unchanged: a `bashExecution` custom message recorded by
`recordBashResult` (deferred to the turn's end while the agent streams), which
`ConvertToLlm` still projects as a user message; D248 restores the frame's
position on replay. A running `!` command belongs to the active turn, so Escape
aborts it with the turn. The call line's prompt is the shell-mode `!` rather
than the tool's `$` (D251). The `!!` form keeps its context exclusion but no
longer has upstream's separate dim styling, which a tool frame has no equivalent
for.

Tests: `TestBashFrameJoinsTheTranscriptWhileTheModelStreams`,
`TestManualBashFrameTicksWhileTheAgentIsIdle` and
`TestEscapeCancelsTheManualCommandWithTheTurn`.

### D247

**A stale callback timeout cannot remove a replacement waiter.**

Reference: `packages/mcp/src/oauth/callback.ts` clears and deletes a state in a
single-threaded JavaScript event loop. Go's `time.AfterFunc` callbacks can run
concurrently with callback handling. A timer that had fired before its old
waiter was removed could otherwise delete a newly registered waiter with the
same state. The port expires a state only when the map still points to that
timer's entry.

Test: `TestStaleCallbackTimeoutDoesNotDeleteReplacementWaiter`.

### D248

**A replayed `!` frame keeps its live transcript position, not its entry
order.**

Reference: `core/agent-session.ts` `recordBashResult` defers the message while
the agent is streaming ("to avoid breaking tool_use/tool_result ordering") and
`_flushPendingBashMessages` appends it when the run ends (`prompt`'s `finally`).
The session therefore stores a command run during a turn after everything the
turn produced, while the live transcript shows the frame when it is triggered
(D246), so a resumed transcript would draw it at the end of the turn.

The port keeps the upstream session order: the entry is still a
`bashExecution` custom message appended at the turn's end, so the file and the
LLM context are unchanged, and `ConvertToLlm` already holds a custom message out
of context when it would split a tool call from its result. The message is
instead stamped with the command's start (`recordBashResult` keeps the record
time for callers that bypass `executeBash`), and the replayed transcript places
the frame before the first entry appended after that moment, which is the
position the live transcript gave it. A frame never moves later than its own
entry, so an entry sharing the start millisecond keeps the recorded order;
entry timestamps that cannot be read never move a frame.

Tests: `TestSessionBashMessageIsStampedAtStart`,
`TestReplayedBashFrameKeepsItsPositionAmongTheTurn` and
`TestReplayedIdleBashFrameStaysInPlace`.

### D249

**A `bashExecution` message persists the command's duration.**

Reference: `core/messages.ts` `BashExecutionMessage` has no execution time, so a
replayed manual command cannot show the shell tool's `Took` label. The port adds
`durationMs` after the upstream keys (omitted when unknown), so a message
written before the field existed, or by upstream, stays byte-identical and
shows no label. `ExecuteBash` records the measured duration with the message
stamped at the command's start (D248).

Tests: `TestSessionBashMessageIsStampedAtStart` and
`TestSessionBashMessageRecordsDuration`.

### D250

**A continued session restores its `!` commands to the editor history.**

Reference: `interactive-mode.ts` `addMessageToChat` adds only user-message text
to the editor history when `populateHistory` is set; its `bashExecution` branch
renders the frame and stops. A reloaded session therefore loses every `!`/`!!`
command from the up-arrow history, even though the live submit added the typed
text. The port restores `!` + the recorded command (`!!` for the excluded form)
while replaying the message. The command was trimmed before execution, so the
restored entry is the normalized form rather than the raw typed text.

Test: `TestTranscriptRestoresBashCommandHistory`.

### D251

**A manual `!` command's call line uses the shell-mode `!` prompt.**

Reference: `components/bash-execution.ts` renders its own `$ command` header, and
`theme.ts` colors the editor border with `bashMode` while the input starts with
`!`. D246 already gives a manual command the shell tool's frame, so the frame
alone no longer tells the two apart. The port swaps the call line's prompt from
the shell tool's `$` to `!` (the sigil the user typed), leaving the rest of the
frame identical and the color unchanged. A manual power-shell command would use
the same `!` prompt; the result renderer, including a custom session renderer,
is unchanged.

Tests: `TestBashCommandFromTheEditor`,
`TestReplayedBashFrameKeepsItsPositionAmongTheTurn` and
`TestReplayedIdleBashFrameStaysInPlace`.

### D252

**Proxy content events reject negative array indices.**

Reference: `packages/agent/src/proxy.ts` assigns
`partial.content[contentIndex]`. A proxy sending
`{"type":"text_start","contentIndex":-1}` creates a JavaScript array property
that is absent from JSON output. The same assignment panicked in the port's
streaming goroutine and could terminate the process. Indexed proxy events return
a protocol error for negative indices; the stream reports its ordinary error
event instead of attempting a Go slice access.

Test: `TestProxyRejectsNegativeContentIndex` covers every indexed event type.

### D253

**Integer JSON tokens retain the port's native integer precision.**

Reference: `core/session-manager.ts` and AI providers serialize JavaScript
numbers with `JSON.stringify`. Go's typed timestamp and token-count fields use
`int64`; rewriting their integer tokens through a double can move a valid Go
value outside its type's range. For example, `9223372036854775807` rounds to
`9223372036854776000`, which cannot be read back into `int64`. The shared JSON
encoder retains integer token precision while normalizing floating-point
spellings and negative zero. A lone surrogate escape (`"\ud800"`) becomes
U+FFFD instead: Go strings cannot hold an unpaired surrogate, while
`JSON.stringify` would preserve the escape, so pier normalizes it rather than
emitting text it cannot represent (a valid pair still becomes the character).
Tool arguments still use JavaScript double semantics through their ordered
value decoder.

Test: `TestMarshalJSONPreservesTypedIntegerRange` observes the round-trip
failure when the encoder normalizes all integer tokens through a double.

### D254

**The settings-backed HTTP idle timeout bounds provider requests.**

Reference: `core/http-dispatcher.ts` sets Undici's `headersTimeout` and
`bodyTimeout` from the global idle setting. `core/sdk.ts` separately sets the
provider request's `timeoutMs` from `retry.provider.timeoutMs`, falling back to
the effective idle timeout only when no provider override exists. OpenAI,
Anthropic, Codex, Mistral, and OpenRouter image APIs pass `timeoutMs` to their
requests (`api/azure-openai-responses.ts` shares the OpenAI SDK); Google,
Vertex, Bedrock, and Pi Messages rely on the dispatcher timeout.

Go's `http.Transport` has no per-request header timeout, and writing
`ResponseHeaderTimeout` on the process-wide `http.DefaultTransport` races with
in-flight requests (D40). The port therefore arms one timer per provider request
(`ai/streamidle.go`), including the single-request OpenRouter image generation.
Dispatcher-only requests use the raw settings delay for both header and body
idle phases, matching Undici's FastTimer. `coding/sdk.go` passes the global
setting separately from the provider SDK `TimeoutMs`; a provider retry override
therefore cannot shorten the body-idle setting. OpenAI, Anthropic, and
OpenRouter image SDK requests also have a Node `setTimeout` deadline around
`fetch` (`pi/node_modules/openai/src/client.ts`,
`pi/node_modules/@anthropic-ai/sdk/src/client.ts`): the port uses the smaller of
that SDK deadline and the global header-idle timeout, then switches to the raw
Undici body-idle delay after headers arrive. In either case every body read
re-arms the timer, so only silence fails the stream and a stream that keeps
producing data outlives the timeout.

The timer counts time blocked in a body read, not wall-clock silence: a callback
that fires while the consumer is processing re-arms instead of cancelling, and
the deadline runs from the last delivered bytes, so a loaded machine, a GC pause
or a slow renderer cannot abort a connection whose bytes already arrived. A nil
or non-positive global idle setting disables only the Undici bound; an SDK
header deadline remains independent.

Close marks the body closed before stopping the timer; resets check that flag
again afterwards. A pending read returning buffered bytes after close, or a late
timer callback, cannot restart a timer that retains the closed response.
`TestIdleGuardDoesNotRearmAfterCloseDuringRead` covers that shutdown race without
sleeping.

Codex keeps upstream's `Codex SSE response headers timed out` wording for the
headers case; its `AbortSignal.timeout` header delay also keeps Node's 1ms clamp
and uint32 range check. Mistral keeps upstream's headers-only header timer and
`Mistral response headers timed out` wording (`ai/mistral_conversations.go`;
upstream's `AbortSignal.timeout` wraps the headers only) while its body idles
under the shared guard. The federation stream (`ai/pi_messages.go`) and the
agent proxy fetch (`agent/proxy.go`) use the global idle timeout. The proxy's
provider `TimeoutMs` remains local and is not serialized, matching
`agent/proxy.ts`. The other idle-timeout messages ("Provider response headers
idle", "Provider stream idle") are the port's own; upstream surfaces undici's
`Headers Timeout Error`/`Body Timeout Error` instead.

The same change removed a port-only defect: the Codex SSE path cancelled the
request context as soon as the headers arrived, truncating every stream to the
events already buffered.

Tests: `TestProviderStreamsAbortWhenResponseHeadersIdle`,
`TestIdleGuardDoesNotFireWhileTheConsumerIsBusy`,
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

Reference: `core/http-dispatcher.ts` installs the idle timeout on the process
dispatcher, so every `fetch` in pi inherits a bound, including OAuth token
exchanges, device-code polling, ADC and metadata token discovery, the Radius
gateway config, MCP OAuth discovery and federation token exchange. The port
cannot set a transport timeout per request (D40) and the settings-backed value
only reaches provider streams, so those calls take a default bound when their
context has none: 60s in `ai` (`ai.doBoundedRequest`) and 30s for MCP OAuth
discovery (`oauth.defaultFetch`, matching the 30s MCP request timeout). A caller
deadline is always shorter and wins, and closing the response releases the
timer. Requests that already carried a shorter bound are unchanged:
`postOAuthJSON` 30s, the OpenRouter exchange, GitHub Copilot's 5s token retry,
the OpenRouter catalog's 15s and MCP request timeouts.

Tests: `TestBoundedRequestHonorsTheCallerDeadline`,
`TestGitHubCopilotTokenRefreshIsBounded` and `TestDefaultFetchIsBounded`.

### D256

**A cancellation never reaches the model as Go's context text.**

Reference: `agent/src/agent-loop.ts` reports a call it aborted before starting it
as `createErrorToolResult("Operation aborted")`, provider streams shape their
terminal event with `output.stopReason = signal.aborted ? "aborted" : "error"`,
and `api/models.ts` `applyAuth` calls `signal.throwIfAborted()`, so a cancel
during auth resolution fails `lazyStream` with the abort reason. Upstream tools
take an `AbortSignal` and cannot produce a context error; in Go the cancellation
is a `context.Canceled` (or a `DeadlineExceeded`) value that any tool, hook or
auth step can return, and it used to reach the transcript as "context canceled".

The port normalizes it at three boundaries, all wrapping-aware
(`ai.isContextError`, `agent.isContextError`):

- Tool execution: a canceled run whose tool returns a context error records
  `Operation aborted`, the same result the loop writes for a call it aborted
  before starting it. A tool's own failure keeps its message even when the run is
  canceled around it.
- Lazy stream setup: a setup failure caused by the request context is reported
  with `Request was aborted` **and** the `aborted` stop reason. (This row used to
  claim `api/lazy.ts` "hardcodes `stopReason: \"error\"`"; that was false against
  the pin, where `createSetupErrorMessage` takes `stopReason: "error" | "aborted"`
  and `:84` passes `signal?.aborted ? "aborted" : "error"`. The port kept the error
  reason, so a cancel during setup rendered `Error: Request was aborted` where the
  reference renders `Operation aborted`; D846 fixed it.) Upstream shows the
  DOMException text there ("This operation was aborted"); the port uses its
  canonical abort text so one cancellation reads the same wherever it lands.
- Provider error normalization and run failure: `NormalizeProviderError` and
  `handleRunFailure` map any wrapping context error to `Request was aborted`, so
  the openai-completions/google/bedrock/responses/codex fail paths and the
  agent's failure message agree. Upstream reaches the same text by throwing
  `Error("Request was aborted")` at each abort check.

Tests: `TestCanceledToolCallReportsOperationAborted`,
`TestToolFailureKeepsItsMessageWhileTheRunIsCanceled`,
`TestModelsStreamSetupFailureOnCancelReportsAbort` (now asserting
`StopAborted`), `TestModelRuntimeStreamCancellationReachesOAuthAuthResolution` (which
kept asserting `StopError` and left `./coding` red until D855 corrected it),
`TestNormalizeProviderErrorReportsCanceledRequestsAsAborts` and
`TestHandleRunFailureMapsCanceledContextToAbortMessage`.

### D257

**Model and footer-status ordering use locale-neutral collation.**

Reference: pi v1.4.0 `core/model-resolver.ts`, `bestFuzzyMatch`,
`cli/list-models.ts`, and `modes/interactive/components/model-selector.ts`
sort providers and IDs by Node's default `localeCompare`; the builtin footer
(`modes/interactive/components/footer.ts`) sorts extension-status keys the same
way. Pier uses `golang.org/x/text/collate` root collation in model resolution,
CLI listing, the interactive selector, and footer status rendering, rather than
byte order or a host-selected locale. This restores the reported punctuation
and case ordering (`model-2` over `model_1`, `model-Z` over `model-z`) while
keeping ordering deterministic. On a Swedish Node host, `model-ä` ranks after
`model-z`; Pier selects `model-z` regardless of the host locale. Locale and
Unicode collation version differences are not an assertion of byte-identical
ICU behavior.

The providers of an ambiguous `--models` pattern and the candidates of an
ambiguous `--model` (pi v1.6.0, `faac5858`, `resolveModelScopeFromModels` and
`resolveCliModel`) sort with the same collator; they had kept byte order, which
put `Zai` first and `a-b` before `a_b`. So does the settings selector's
per-model thinking picker (`settings-selector.ts`). The tui path and fuzzy
file suggestions (`packages/tui/src/autocomplete.ts`) had approximated
`localeCompare` with a case-folded byte comparison, which put `foo-bar.go`
before `foo_bar.go` and `éclair.go` after every ASCII name; they now sort by
root-collation keys built once per sort, which on 2,000 names took 4.8 ms
against the approximation's 6.2 ms.

Tests: `TestFuzzyModelAliasLocaleOrdering`, `TestListModelsTextUsesLocaleOrdering`,
`TestModelSelectorProviderOrderMatchesUpstreamLocale`,
`TestFooterStatusesUseUpstreamLocaleOrdering`,
`TestAmbiguousModelListsUseLocaleOrdering`,
`TestSortModelsForPickerUsesLocaleOrdering`,
`TestPathSuggestionsUseLocaleOrdering`.

### D258

**The crash hint names the issue tracker, not `/bug`.**

Reference: `modes/interactive/interactive-mode.ts` points the crash report at
its `/bug` flow, which uploads a bundle to the developers. The port omits the
share and bug-report flows (D41), so a hint that says "run /bug" names a command
that does not exist. The startup notice and the post-crash instructions instead
name the recorded crash log (`GetCrashLogPath`) and
`https://github.com/dat267/pier/issues`, which is what a user can act on. The
crash record itself is unchanged.

Tests: `TestCrashHelpers`, `TestFatalRuntimeError`.

### D259

**MCP sign-in errors do not name a `/mcp` command.**

Reference: `extensions/mcp/runtime.ts`, `signInRequiredMessage`, tells the user
to run `/mcp` when a server has no provider auth. Upstream drives OAuth sign-in
from that command; the port has neither the command nor a sign-in entry point
(D185 keeps the OAuth store per-process). The provider form of the message still
names `/login <provider>`, which exists. The OAuth form points at the
`oauth` block in `mcp.json` instead of at a command that does not exist.

The interactive sign-in itself is not ported. In the reference (pi v1.6.0)
`packages/mcp/src/oauth/sign-in.ts` `startMcpSignIn`/`completeMcpSignIn` are
called only from `extensions/mcp/oauth.ts`, the extension surface D41 leaves out,
and porting them means a loopback listener, the create-CIMD fallback, the `/mcp`
command and a cross-process refresh lock (the reference's file lock and
`McpRefreshLockBusyError`; `writesMu` serializes only one process). The library
keeps upstream's `OnRedirect` option and `RedirectToAuthorization` call, and
`coding/mcpruntime.go` passes a no-op that leaves the pending state and code
verifier untouched. A stored token is still refreshed before it expires
(`oauthAdapter.Token`), and an expired or revoked one surfaces as the sign-in
error above.

Tests: `TestMcpConnectionAsksOAuthServersToSignIn`,
`TestOAuthRefreshOnlyDoesNotStartAnAuthorization`,
`TestOAuthAdapterTokenRefreshesAnExpiredTokenProactively`.

### D261

**An invalid `file://` URL is returned unchanged instead of raising.**

Reference: `utils/paths.ts`, `normalizePath`, calls Node's `fileURLToPath`
unguarded, so a non-local host (`file://host/x`), an encoded slash
(`file:///tmp/a%2Fb`), malformed percent encoding or invalid encoded UTF-8
throws and the caller reports a URL error. `NormalizePath` returns a string and
has no error result, so it returns the input unchanged when `filePathFromURL`
rejects the URL; the caller then fails on a path ("file not found:
file://host/x") instead of on the URL. The follow-up URL-parser audit matched
1,174 generated inputs against Node: dot segments resolve before encoded-slash
validation, invalid encoded UTF-8 is rejected, raw tabs/newlines and trailing C0
whitespace follow WHATWG rules, escaped localhost is recognized, and
drive-letter roots survive parent segments (including the legacy `C|` spelling).

Tests: `TestNormalizePathKeepsAnInvalidFileURL`,
`TestNormalizePathFileURLRemovesEncodedSlashBeforeValidation`,
`TestNormalizePathFileURLRejectsInvalidUTF8`,
`TestNormalizePathFileURLIgnoresParserWhitespace`,
`TestNormalizePathFileURLAcceptsEscapedLocalhost`,
`TestNormalizePathFileURLRecognizesDriveRoots`.

### D262

**An escaped suffix after a wildcard matches literally, unlike minimatch's fast
path.**

Reference: `core/model-resolver.ts` matches scoped-model patterns with
`minimatch(value, pattern, { nocase: true })`. A follow-up comparison of 61,412
generated pattern/value pairs covered brace expansion (comma groups,
`{1..3}`-style sequences, literal `{a}`, inner-first nesting, escapes), path
canonicalization (`..` removes the preceding segment; `.` stays literal), the
`.`/`..` and dotfile segment rules, empty paths, absolute paths, repeated and
trailing separators, and globstars. It left 87 mismatches, all in the
escaped-suffix fast path described below.

Brace expansion caps Cartesian-product allocation and nested alternatives before
growing buffers, retains suffixes after truncating alternatives, ignores discarded
empty alternatives when counting the budget, and honors the reference's nesting
and rewrite limits. Negative padding counts the sign, large sequence values use
JavaScript numbers, escaped class hyphens stay literal, empty invalid ranges
match nothing even when negated, backslash pairs follow
minimatch's conditional brace-expansion pass, and literal-brace and `${...}`
handling follows brace-expansion. Matcher memo tables grow with visited
states instead of reserving the full pattern/value product on a first-character
mismatch. Regression tests measure allocations with modest fixtures.

One difference remains, in minimatch's fast paths (`starDotExtRE` and
`qmarksRE`): for a pattern whose wildcard is followed by an escaped suffix such
as `*\}`, minimatch compares the raw escape text (`endsWith("\\}")`) instead of
the escaped character, so `*\}` does not match `}`. Pier compares the unescaped
character and matches, which is what minimatch's own compiled regex does. The
affected shape is a wildcard followed only by characters outside
`+@!?*[(` with an escape among them; a model-scope pattern has no use for it.

Tests: `TestMatchGlobAgainstMinimatch`,
`TestMatchGlobBraceSequencesAndDotSegments`,
`TestMatchGlobEscapedSuffixFastPath`.

### D263

**Expanded thinking keeps italic across all Markdown text elements.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/modes/interactive/components/assistant-message.ts`
sets `defaultTextStyle.italic`, but
`packages/tui/src/components/markdown.ts` renders headings, code spans, fenced
code and their decorations through separate styles. For example, a thinking
block containing `# Heading` and an inline code span displays those elements
without italic even while its ordinary prose is italic.

The port opts expanded thinking into `MarkdownOptions.ForceItalic`. After
Markdown styling and wrapping, each newly rendered text line inherits italic,
restores it after SGR resets (including combined and empty parameters), and
closes it at the line boundary. Bold, colors, links and syntax highlighting
remain intact. Image escape payloads are not wrapped. This presentation is
cached with the rendered block and captured by detached Markdown preparation;
it does not add a transcript-wide rendering pass. Normal Markdown, answer text,
collapsed thinking, disabled terminal styles and model-facing messages are
unchanged.

Tests: `TestThinkingMarkdownKeepsStyledTextItalic`,
`TestThinkingItalicSurvivesStreamingAndVisibility`,
`TestThinkingItalicRespectsDisabledStyles`,
`TestMarkdownForceItalicRestoresResets`,
`TestMarkdownForceItalicKeepsImagePayloads`, and
`TestMarkdownForceItalicSurvivesDetachedPreparation`.

### D264

**A summarization that runs out of answer room escalates instead of failing the
compaction.**

Reference: `core/compaction/compaction.ts` (`generateSummaryWithUsage`,
`createSummarizationOptions`, `getSummarizationFailure`,
`completeSummarization`, `UPDATE_SUMMARIZATION_PROMPT`).

Upstream v1.3.0 failed the whole compaction on the first `length` stop with
`Summarization failed: generation hit the token cap and the summary is
incomplete`, which left a long session uncompactable. Upstream v1.4.0 addresses
the common cause by sending no `maxTokens` for a summary request
(`6fcb48670`), so the provider sizes the answer from the request: the model's
output limit, reduced to fit the remaining context, as for a normal turn. The
port does the same, and the fixed caps (`0.8 * reserveTokens` for a conversation
summary, `0.5` for a turn prefix, a hardcoded `4096` for a branch summary) are
gone with them.

What remains reachable is a `length` stop where the answer really did fill the
room that was left, or where the thinking tokens took most of it. The port
escalates there instead of giving up:

1. Same input, without the thinking tokens: the retry turns reasoning off, which
   is the only share left to free once the provider sizes the budget.
2. Less input at a time: the messages are split near the middle by estimated
   token weight, the first half is summarized down to a checkpoint, and the
   second half is merged into it through upstream's update prompt. Each chunk's
   answer then has the whole budget for its own request, and a chunk that still
   overflows splits again. The split never falls between a tool call and its
   result: the boundary nearest the weight midpoint is chosen whose left side has
   no outstanding call, so a parallel batch and its results stay in one chunk.
   Only when every boundary sits inside a call/result chain does the weight split
   win, because a separated pair still beats failing the compaction. That
   fallback is always an interior boundary, including when a large final tool
   result alone crosses half the input weight.

One summarization spends at most `maxSummarizationRequests` (10) requests, and
every pass shares one routing id, as one upstream `completeSummarization` call
does across its retries. Usage accumulates across the passes, since the tokens
were really spent. Only a single message that overflows on its own, a model that
overflows every chunk, or a summarization that exhausts that budget still
reports upstream's message, so partial text never becomes a checkpoint. The
split-turn path uses the same escalation, merging through a turn-prefix merge
instruction so its checkpoint keeps the turn-prefix sections
(`## Original Request`, `## Progress So Far`, `## Context Needed to Continue`)
instead of being restyled into the conversation ones.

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

Reference: pi v1.4.0 (`4a080252`),
`packages/ai/src/utils/identity.ts` (`adc5fa9f8`, `04a93bad8`). Upstream's
`formatUserAgent` reports Node/Bun and JavaScript platform/architecture names.
For example, a Node request on Linux amd64 identifies itself as
`pi/1.4.0 (linux; node/v<version>; x64)`.

The port keeps the product/version and detailed layout but reports
`runtime.GOOS`, `go/<runtime.Version without the go prefix>` and
`runtime.GOARCH`: `pi/1.4.0 (linux; go/<version>; amd64)` in that scenario.
Windows reports `windows`, not `win32`. This identifies the actual runtime
rather than pretending to run Node. Short mode remains exactly `pi`; custom
mode is verbatim, including an empty value. In the Go options,
`CustomUserAgent` selects a literal even when it equals `short` or `detailed`.

Tests: `TestFormatUserAgent`, `TestLiteralUserAgent`,
`TestRequestIdentityHeaders` and `TestImageRequestIdentityHeaders`.

### D266

**Bedrock identifies the caller without pretending to use the JavaScript SDK.**

Reference: pi v1.4.0 (`4a080252`),
`packages/ai/src/api/bedrock-converse-stream.ts` (`bedrockUserAgent`,
`adc5fa9f8`, `04a93bad8`), plus the reference lockfile's `@aws-sdk/core`
3.977.9 user-agent configuration and middleware.

Upstream gives the AWS SDK a product/version pair in detailed mode, a product
pair in short mode, or a custom string. The SDK escapes these tokens, adds
its own SDK/runtime/feature metadata and emits `User-Agent` and
`x-amz-user-agent`. A detailed request therefore includes the contribution
`pi/1.4.0` after JavaScript SDK metadata.

The port uses a raw HTTP Bedrock adapter, not that SDK. It emits the same
escaped identity contribution as both header values, without inventing
`aws-sdk-js` metadata: detailed mode sends `pi/1.4.0`, short mode `pi`, and
custom mode the SDK-normalized custom value. An explicit empty custom value
suppresses Go's default user agent. Unlike ordinary HTTP identity formatting,
Bedrock custom values are not verbatim: spaces, unsupported punctuation and
non-ASCII UTF-16 units are escaped as the SDK does, and `api/` names are
lowercased.

Headers are installed before SigV4 signing. Caller `User-Agent` strings can
override the default; null caller values are ignored on Bedrock, as upstream's
header middleware specifies. Reserved `x-amz-*` overrides stay ignored.

Tests: `TestBedrockIdentityHeaders` uses 12 cases generated by executing the
pinned `bedrockUserAgent` function and AWS SDK middleware.
`TestBedrockIdentityHeaderOverrides` covers caller overrides, null/empty
values, reserved headers and the signed `x-amz-user-agent` header.

### D267

**Request params keep JavaScript member order; map-backed options need order sidecars.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/api/openai-completions.ts`
`buildParams`, `packages/ai/src/api/openai-responses.ts` `buildParams`, and
`packages/ai/src/api/bedrock-converse-stream.ts` `requestMetadata`.

The port retains sampling-parameter key order when decoding model JSON,
including custom `models.json` definitions, model overrides, and thinking-level
parameters. The OpenAI Completions and Responses builders merge those in
JavaScript first-assignment order. Model serialization also uses these order
sidecars, so file and in-memory model-store clones retain the decoded defaults
and thinking-level override order. Go callers that construct map-backed
sampling parameters directly can provide `SamplingParamsOrder` on `Model` or
`StreamOptions`; without it, unknown map order falls back to sorted keys.

Bedrock request metadata preserves order when options are decoded from JSON.
Go callers constructing `RequestMetadata` maps directly can provide
`RequestMetadataOrder`; absent that sidecar, keys sort. Raw `OnPayload`
replacements still preserve their JSON member order.

Tests: `TestProviderPayloadReplacementsMatchUpstream/openai-*-sampling-order`,
`TestComposeCustomModelPreservesSamplingParamOrder`,
`TestComposeModelOverridePreservesSamplingParamOrder` and
`TestBedrockRequestsMatchSDKWire/request-metadata-order`. Both wire fixtures are
generated by executing pi v1.4.0 and its pinned AWS SDK.
`TestModelsStorePreservesSamplingOrder` (`coding/modelsstore_parity_test.go`)
checks defaults and thinking-level override order through both in-memory stores
and the file store, including the serialized model and captured HTTP request.

### D268

**Bedrock JSON hooks represent native binary values as base64 strings.**

Reference: pi v1.4.0 (`4a080252`),
`packages/ai/src/api/bedrock-converse-stream.ts` `createImageBlock` and
`decodeRedactedContent`, plus its AWS SDK Converse serializer.

Upstream passes native `Uint8Array` values to `onPayload` for image bytes and
redacted reasoning. The Go hook accepts JSON (`json.RawMessage`), not a native
JavaScript object, and represents those values as base64 strings. Reproducer:
an image block with `data: "aW1hZ2U="` produces native bytes at
`messages[0].content[0].image.source.bytes` upstream; the Go hook's member is
`"aW1hZ2U="`. HTTP serialization uses base64 in both implementations, so the
wire body is still byte-compared without normalization.

The Bedrock fixture generator normalizes native binary values only when
recording the hook's JSON view; it never changes the command passed to the SDK
or the captured HTTP body. `TestBedrockRequestsMatchSDKWire/binary-content`
covers image and redacted-reasoning bytes.

### D269

**An unparseable Google error body carries the Go decoder message, not V8's.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/api/google-generative-ai.ts`
catch plus `@google/genai`'s `throwErrorIfNotOK`: a non-2xx response whose
`content-type` includes `application/json` is read with `response.json()`, so a
malformed body throws V8's `SyntaxError` (`Unexpected token 'o', "nope" is not
valid JSON`, `Unexpected end of JSON input`) and that text becomes
`errorMessage`. The port re-parses the body for its
`JSON.parse`/`JSON.stringify`-equivalent message and, when that fails, reports
its decoder's error text instead (`invalid character 'o' in literal null
(expecting 'u')`; an empty body reports `unexpected end of JSON input`). The
shape is preserved: no status prefix is added, and the request still fails with
`stopReason: "error"`. Valid JSON bodies and non-JSON content types match
upstream byte-for-byte. Same class as D221: the port does not emulate
JavaScript engine error messages, so the V8 wording difference is accepted, not
a pending fix.

Tests: `TestProviderPayloadReplacementsMatchUpstream/google-generative-ai-*`
(`ai/provider_payload_replacements_test.go`) and
`TestGoogleAPIErrorMessage` (`ai/google_generative_ai_test.go`).

### D270

**A malformed Bedrock HTTP error body uses Go's status/body text, not the SDK's JSON parse error.**

Reference: pi v1.4.0 (`4a080252`),
`packages/ai/src/api/bedrock-converse-stream.ts` `formatBedrockError`, plus the
pinned `@aws-sdk/core` REST-JSON `handleError` and
`@aws-sdk/client-bedrock-runtime` ConverseStream deserializer. The SDK parses
HTTP error bodies as JSON regardless of content type. For an invalid body such
as `proxy exploded`, V8's `JSON.parse` error and the SDK's deserialization
suffix become the assistant error. Pier reports
`502 Bad Gateway: proxy exploded`. This is user-visible text only; modeled
errors, valid unmodeled JSON errors, empty bodies, and modeled stream exceptions
match the source fixture.

As in D269, the V8 wording is deliberately not emulated.
`ai/testdata/bedrock-errors/golden.json` is generated by executing pi
against stubbed HTTP responses and a modeled stream exception. The Go test pins
the accepted difference at `TestBedrockErrorsMatchPinnedSDK/gateway-text-body`.

### D271

**An empty model catalog is persisted as `[]`, and a legacy `null` is repaired on write.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/models-store.ts` declares
`ModelsStoreEntry.models` as `readonly AnyModel[]`, and
`packages/coding-agent/src/core/remote-catalog-provider.ts` uses
`stored ?? { models: [] }` as the fallback when persisting a missing catalog or
transient failure. A 404/501 refresh retains an existing models array, sets
`lastModified` to zero and removes the ETag; only an entry without a cached body
starts with `[]`. Pier previously cleared that body and persisted
`"models":null`. Both tools share `~/.pi/agent/models-store.json`, so pi's
restoration through `remoteModels(...).filter(...)` could throw on the null
array. `ModelsStoreEntry.MarshalJSON` emits `[]` for a nil catalog, and catalog
refreshes retain the body like upstream.

The departure: upstream `FileModelsStore.write` round-trips the parsed file, so
an untouched provider's legacy `"models":null` would survive a later write. Pier
normalizes every entry to the array shape instead, repairing the corruption it
produced. This repair changes only the null array, not the entry's metadata.

Tests: `TestFileModelsStoreEmptyCatalogIsArray` and
`TestFileModelsStoreWriteRepairsLegacyNullCatalog` (`coding/modelsstore_test.go`),
plus `TestRemoteCatalog404AndError` (`coding/remotecatalog_test.go`) and
`TestRemoteCatalogMissingRetainsCachedBody` (`coding/remotecatalog_parity_test.go`).

### D272

**The in-memory credential store exposes committed snapshots, not live references.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/auth/credential-store.ts`
`read` and `modify`. Upstream returns live credential objects and passes the
stored object into the callback. If a callback changes `current.key` and then
throws, the mutation remains visible; a caller can also mutate a credential
returned by `read` without another `modify` call.

Pier runs callbacks outside the data mutex, with per-provider completion chains
serializing `modify` and `delete`. To avoid races with concurrent and reentrant
readers, callbacks, inputs and returned values own deep credential snapshots,
including API-key environments and OAuth raw extras. Reads during a callback
see the last committed value. Successful in-place edits still commit even if
the callback returns nil. A callback error or cancellation before commit
leaves the stored value unchanged. Cancellation does not forcibly stop an
already-running synchronous callback.

A queued cancellation returns promptly but retains its place behind the active
operation until that operation settles, so later writes cannot overtake it.
Unrelated providers and read/list calls do not wait on a callback. This fixes
the previous reentrant-read deadlock without exposing shared mutable values.

Tests: `TestInMemoryCredentialStoreModifyCanRead`,
`TestInMemoryCredentialStoreCallbackUsesCommittedSnapshot` and
`TestInMemoryCredentialStoreOAuthCallbackUsesSnapshot`
(`ai/authstore_reentrancy_test.go`), plus ordering, cross-provider progress and
cancellation coverage in `ai/authstore_queue_test.go`.

### D273

**An unparseable cache-warming timestamp leaves the idle gap unmeasured.**

Reference: pi v1.4.0 (`4a080252`), `packages/coding-agent/src/core/cache-stats.ts`
`scan`. A `cache_warm` usage entry seeds the previous request with
`timestamp: Date.parse(entry.timestamp)`. `Date.parse` returns `NaN` for a
malformed timestamp, so the next turn's `idleMs` is `Math.max(0, ts - NaN)`,
which is `NaN`. That value is below `CACHE_TTL_MS` and never selects the
"Cache miss after Nm idle" label; the notice still reports the token and cost
part of the miss.

Pier stores `CacheMiss.IdleMs` as an `int64`, which cannot hold `NaN`. When the
entry timestamp does not parse, the previous request keeps the warmed prompt,
model key and `reportedCache`, but its idle gap is reported as zero
(`timestampKnown` is false in `coding/cachestats.go`). The observable behavior
matches: the miss is counted, and the TTL idle label is not chosen. A
timestamp that does parse behaves exactly as upstream.

Test: `warm-invalid-timestamp` in `coding/testdata/cache-stats/golden.json`,
generated from the pinned `cache-stats.ts`; the fixture records upstream's
`idleMs: null` (`NaN`) and `coding/cachestats_parity_test.go` asserts the zero
sentinel plus the unchanged token/cost accounting.

### D274

**Null MCP resource members are normalized instead of rejected.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/extensions/mcp/tools.ts` `blockToContent`. Both
members below are malformed: the MCP schema types `size` as a number and `blob`
as a string.

- A `resource_link` with `"size": null` formats the null in upstream:
  `formatSize(null)` returns `"nullB"`, so the message reads
  `[Resource <uri> "<name>" (nullB)]`. Pier's `ContentBlock.Size` is a Go
  `*int64`, where JSON null and an absent member are both nil, so it omits the
  parenthesized detail. Matching the text would require a raw-member presence
  flag for invalid data, so the omission is deliberate.
- A resource with `"blob": null` satisfies upstream's `"blob" in resource`
  check, and `Buffer.from(null, "base64")` then throws a `TypeError` that
  rejects the whole conversion. Pier decodes null into the empty string and
  treats it as an empty blob, saving a zero-byte temp file with the
  "(unknown type, 0B)"/"(<mime>, 0B) saved to ..." text. The blob arm is
  otherwise key-presence tracked (`protocol.ResourceContents.BlobArm`, D181).

Tests: the MCP tool fixtures (`coding/testdata/mcp-tools/golden.json`)
deliberately exclude both null cases; `TestResourceContentsArmByPresence`
pins key-presence tracking, and `TestMcpToolContentMatchesUpstream` covers the
neither-member resource that shares this code path.

### D275

**MCP OAuth documents keep only members the typed model can hold.**

Reference: pi v1.4.0 (`4a080252`), `packages/mcp/src/oauth/types.ts`. The
reference parsers spread the whole input object and only override the fields
they validate, so a document's unknown members (`revocation_endpoint`,
`x_extra`, `x_custom`), an empty `authorization_servers: []`, and a declared
member with the wrong type (`grant_types: "authorization_code"`,
`token_endpoint_auth_method: 5`) all survive in the result and its structured
clone.

Pier models the documents with structs. `ParseClientInformation` copies
every declared metadata member verbatim (including empty strings) and keeps
`redirect_uris`' `[]` default, so a valid registration response matches the
pin; `ParseProtectedResourceMetadata` and `ParseAuthorizationServerMetadata`
validate every declared field. Members outside that model are dropped: unknown
keys, wrongly typed declared members (the Go field stays nil), and empty
`authorization_servers`/`scopes_supported` arrays (`omitempty`). The extra
members are kept on the metadata structs' `Extra` map but are not marshaled.

No supported path observes them: discovery state lives in the in-memory store
and every consumer reads typed fields. `mcp/oauth/testdata/parse/golden.json`
therefore excludes those cases, with the reasons recorded in its generator.

### D276

**`ResourceURLFromServerURL` keeps the input's port and host case.**

Reference: `packages/mcp/src/oauth/discovery.ts` `resourceUrlFromServerUrl`
returns a WHATWG `URL`, so `https://example.com:443/mcp` serializes as
`https://example.com/mcp` and `HTTPS://EXAMPLE.COM/MCP` lowercases the host.
Pier's helper returns a Go `url.URL` string with the fragment cleared, keeping
the explicit default port and the host case.

The helper's only consumer is `SelectResource`, which compares origins
(lowercased hosts, default ports stripped) and paths, so every match decision
and returned resource string agrees with the pin; only the helper's own output
and a mismatch message built from it can differ. WHATWG whitespace
preprocessing is applied before parsing, so padded inputs behave as upstream.

Tests: `TestOAuthResourceURLMatchesUpstream` and
`TestOAuthSelectResourceMatchesUpstream` replay
`mcp/oauth/testdata/parse/golden.json`, which pins the whitespace cases and the
`selectResource` decisions; the default-port and host-case helper outputs are
excluded there for this reason. `TestResourceURLKeepsDefaultPortAndHostCase`
pins those excluded outputs and that `SelectResource` still matches them.

### D277

**A mistyped settings member falls back to its typed default.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/settings-manager.ts`. The reference parses
`settings.json` into a raw object and reads each member with a `??` default, so
a wrong-typed value survives the load and its getter can return it as-is: with
`"compaction": {"enabled": "yes"}`, `getCompactionEnabled()` returns the string
`"yes"`, and a mistyped `thinkingBudgets.low` is echoed by
`getThinkingBudgets()`. A mistyped project value also shadows the global one
before the getter defaults.

Pier decodes into typed structs. `MigrateSettingsRaw` decodes member by
member (and nested struct members within a member), so a value the field cannot
hold only leaves that member at its zero value and the typed getter applies its
default; unrelated members survive. A project member rejected this way masks the
inherited global member, so the default applies instead of the global value
showing through. The public `MigrateSettingsRaw`/`MigrateSettings` use the same
path.

The remaining differences are deliberate:

- A getter that the reference does not type-check can echo the raw value there
  (`compactionEnabled == "yes"`). Pier's typed getters always return their
  declared type and therefore the default.
- A leaf collection with an invalid element (`"defaultTools": ["read", 5]`, a
  map value of the wrong type) is left at its zero value; the reference keeps
  the raw array/map and lets the getter filter. A present-but-empty object is
  kept (as `{}` would be), so schema round trips and save paths are unchanged.
- A member with an unsupported JSON type is absent from the typed view, but the
  raw file survives on disk: the persist path merges modified members into the
  raw content, and the value is repaired only when the user fixes it.

Tests: `TestSettingsLoadMatchesUpstream` with `coding/testdata/settings-load/`
(global and project scope, mistyped string/number/array/nested values, an
invalid-JSON control and an unknown-member control).

### D278

**A malformed session header id is rejected by listing and loading alike.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/session-manager.ts`. `loadEntriesFromFile`
requires the first parsed entry to be a `session` header whose `id` is a string;
an empty string counts, while a missing, `null` or non-string id discards the
file. `buildSessionInfo` (the resume listing) only checks `type === "session"`,
so the reference *lists* such a file with the invalid id (`undefined`, `null` or
a number) even though it cannot open it — the picker offers a session that fails
to resume.

Pier's typed `SessionHeader` cannot hold a non-string id, so the header line
fails to decode and the listing skips the file. Loading and listing therefore
both reject a header whose id is missing, `null` or non-string, which is
deliberately stricter than the reference's listing. A header with a string id —
including `""` — is accepted by both, matching the reference; the loaders check
the raw member so an empty id is distinguished from an absent one
(`sessionHeaderHasStringID`).

Tests: `TestSessionLoadMatchesUpstream` with `coding/testdata/session-load/`
(valid, empty, missing, null and non-string ids, a non-session first entry, and
malformed/blank first lines; listing is compared where the header id is a
string).

### D279

**Filesystem failures keep Go's error text.**

Reference: pi v1.4.0 (`4a080252`), `core/tools/read.ts` calls Node's
`fs.access` before reading, so a missing file rejects with libuv's message
(`ENOENT: no such file or directory, access '<path>'`), and the write/edit/read
tools surface the same style of errno text through Node's fs promises. The port
returns Go's `os` errors, for example
`stat /path/nope.txt: no such file or directory`.

Emulating Node's errno phrases would mean porting libuv's per-code messages and
per-syscall wording (`access`, `open`, `write`), the same class of
runtime-diagnostic emulation the port declines for V8 JSON errors (D269/D270).
The tool result still names the path and the failure, and providers read it as
an error result, not as data. The write tool's directory case is the same
divergence: Node reports
`EISDIR: illegal operation on a directory, open '<path>'` and the port keeps
Go's os error. Every other part of the read tool's output matches token for
token: a generated corpus compares it over 16 cases (empty files,
offsets and limits including fractional and out-of-range values, blank lines,
CRLF, a BOM, invalid UTF-8, a >50 KB line, >2000 lines with the truncation
notice, and nested paths).

Tests: `TestReadToolMatchesUpstreamTextPath`, `TestReadToolMissingFileError`
(`coding/read_tool_parity_test.go`).

### D280

**An older successful queued settings write does not clear newer dirty values.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/settings-manager.ts` clears the whole
modified-field set after each successful queued task. If another setter runs
while that task is pending, its fields are already in the shared set; an earlier
success can clear them before a later write fails. Subsequent saves then omit
those failed changes.

Pier's queued worker clears only the fields in the completed task's snapshot,
and only if the current value still equals the persisted snapshot. Later fields
and newer values remain dirty for retry. This is a deliberate reliability fix;
synchronous writes still clear under the manager lock.

Test: `TestSettingsRetryRetainsChangesAfterOverlappingQueuedSaveFails`.

### D281

**An over-wide editor grapheme does not recursively wrap itself.**

Reference: pi v1.4.0 (`4a080252`), `packages/tui/src/components/editor.ts`
`wordWrapLine("界", 1)` recurses with identical input until JavaScript throws
`RangeError: Maximum call stack size exceeded`. The corresponding Go path
fatally exhausts its goroutine stack. `Editor.Render(2)` reaches this case
because it reserves one column for the cursor.

Pier only recursively unwraps paste markers, which are multi-grapheme atomic
editing segments. An indivisible wide grapheme stays intact even when wider
than the available layout column, avoiding non-progress recursion and preserving
the pending input. Ordinary wrapping and visual splitting of paste markers are
unchanged.

Test: `TestEditorRendersWideGraphemeInNarrowTerminal` (normal-width control and
isolated narrow render, with a child-only stack limit).

### D282

**A malformed `models-store.json` reads as empty but is never overwritten.**

Reference: pi v1.4.0 (`4a080252`), `packages/coding-agent/src/core/models-store.ts`
parses the file with an uncaught `JSON.parse`, so malformed content makes
`read`, `write` and `delete` throw, and no write rewrites the file. A non-object
top level (`null`, an array, trailing content) likewise throws or, for an array,
drops the entry being written.

Pier's read path keeps its established tolerance: malformed content yields an
empty store, so startup still falls back to the built-in catalogs. Its write and
delete paths reject a file they cannot parse, or whose top level is not an
object, and leave it untouched, so a catalog refresh cannot replace every other
provider's stored entry with the one being written. Reads stay available while
mutations refuse to destroy unreadable content.

Test: `TestFileModelsStoreWriteRejectsMalformedAndNonObjectJSON`
(`coding/modelsstore_test.go`), with the read tolerance pinned by
`TestFileModelsStoreParseErrors`.

### D283

**Settings transactions lock before the first read, even for a missing file.**

Reference: pi v1.4.0 (`4a080252`), `packages/coding-agent/src/core/settings-manager.ts`
`FileSettingsStorage.withLock` invokes the callback before locking when the file
is absent. Two concurrent Go callers can both read absence and overwrite one
another's first update; JavaScript's synchronous callbacks cannot overlap in
one process.

Pier acquires the existing file lock before reading, for both existing and
missing settings files, and may report lock failures. This avoids adding a
second locking protocol and serializes first writers across storage instances
and processes. The global directory is created first (D300). A missing PROJECT
config directory is not created for a read: the callback runs on an absent file
without a lock, and only a callback that returns content creates the directory
and takes the lock, as upstream does, so opening a workspace leaves no `.pi/`
behind. If another writer created the file in between, the callback runs again
on its content under the lock, so a first write is still never lost.

Tests: `TestFileSettingsStorageConcurrentFirstWrites`,
`TestSettingsProjectDirectoryCreation`.

### D284

**AI and MCP requests retain Go client hooks and the ten-redirect limit.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/api/openai-responses.ts`
uses the SDK's fetch transport. Pier removes authorization, cookies and proxy
credentials after an origin change and keeps them removed on subsequent hops,
but retains the configured `http.DefaultClient` transport, timeout and redirect
hook, and its existing default ten-hop limit rather than fetch's twenty.
The global client and original request headers are not mutated.

Tests: `TestResponsesRedirectCredentials`, `TestProviderRequestRedirectPolicy`.

MCP's built-in Streamable HTTP client also keeps Go's ten-hop limit. Reference:
v1.5.0 (`f9a26365`) `packages/mcp/src/transports/streamable-http.ts` uses Fetch.
Because net/http copies the initial headers again on each redirect, checking
only the latest origin leaked stripped credentials on an A-to-B-to-B chain.
The hook checks the bounded redirect history and keeps bearer, proxy and cookie
credentials removed for the rest of that request. Separate requests retain
their own credentials, and same-origin chains retain nonsensitive headers.

Tests: `TestStreamableHTTPRedirectChainCannotRestoreCredentials`,
`TestStreamableHTTPRedirectDoesNotForwardAuthorizationAcrossPorts`,
`TestStreamableHTTPRedirectLimitRemainsTen`.

### D285

**Agent stream delivery uses producer-captured read-only partial snapshots.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/utils/event-stream.ts`,
`types.ts` and `packages/agent/src/agent-loop.ts` `streamAssistantResponse`.
Upstream's provider partial is a shared live helper, and the agent spreads its
fields on one JavaScript thread. In Go, the provider and agent run concurrently:
copying the live struct or serializing its content on the agent/UI goroutine
races with the provider's next delta, even before the UI event handoff.

`AssistantMessageEventStream.Push` captures message fields, content slots and
diagnostic slots on the producing goroutine. Published block values and their
text/JSON payloads stay read-only; copying slots does not copy the growing text
prefix. Forwarding streams retain the original capture instead of re-reading the
live helper on a different worker. `NextSnapshot` selects that read-only view,
and the agent uses it for both its message and inner event. The existing `Next`
and serialized event shape retain the upstream shared-live `Partial` contract;
callers that need concurrent read/retention use `NextSnapshot` instead. Producers
must publish through `AssistantMessageEventStream.Push`.

No UI-state lock, callback queue, or provider/session JSON field is added.

Tests: `TestAgentOwnsProxyPartialsDuringStreaming` reproduces mutation of an
emitted event without the race detector, and also covers the race under `-race`;
`TestAssistantStreamSnapshotDoesNotChangeLiveNext` and
`TestAssistantStreamForwardingPreservesProducerSnapshot` preserve the old helper
and forwarded snapshots.

### D286

**The prompt keeps no instruction about writing files through the shell (retired).**

Upstream pi v1.4.0 (`4a080252`) `core/system-prompt.ts` `buildRules` adds no
rule about the shell; its tool contributions stop at
`Use write only for new files or complete rewrites` and the edit guidelines. The
port used to add one line when a shell tool and a file tool were both selected,
`Change files with the edit and write tools, never the shell.`, to keep edits on
the tools whose diff preview and byte-exact replacement it can show.

It did not change behaviour: models still wrote files with `cat > file <<EOF`
(the longer version that listed redirection, heredocs, `tee`, `sed -i`, `perl`,
`python` and inline `node` scripts did no better), so the rule is gone and the
prompt is the reference's own text, preamble and rules included.
`TestSystemPromptHasNoShellWriteRule` keeps any such line from creeping back and
`TestSystemPromptPreambleMatchesTheReference` pins the preamble word for word.

### D287

**Malformed session parent cycles terminate instead of hanging branch walks.**

Reference: pi v1.4.0 (`4a080252`), `packages/coding-agent/src/core/session-manager.ts`
`buildSessionPath` follows `parentId` without cycle detection. A valid JSONL file
with two entries pointing to each other therefore loops indefinitely when
`GetBranch` or a context projection walks from the leaf. Pier stops at the first
repeated entry ID in branch, projection, and branch-summary walks; a cycle is
represented once in root-to-leaf traversal order. This changes only malformed
session graphs and avoids wedging the agent while preserving their readable
entries.

Test: `TestSessionParentCycleDoesNotHang` opens a synthetic session containing
two disconnected parent cycles in a bounded child process and checks branch,
projection-path, and branch-summary traversal, including one acyclic control
in the existing session-manager suite.

### D288

**A settings writer that loses its lock lease does not commit its pending write.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/settings-manager.ts` writes from inside
`FileSettingsStorage.withLock`; the pinned implementation relies on
`proper-lockfile` and has no explicit ownership check before the write. Pier checks
that the acquired lock directory still has the same file identity after the
callback and before committing, preventing a suspended writer from overwriting a
successor after stale-lock reclamation. This is a deliberate concurrency-hardening
divergence. The identity check is not an atomic fencing token, so a lock can still
be replaced in the narrow interval between the check and the write.

Test: `TestSettingsDisplacedWriterCannotCommit` blocks a holder, replaces its
lock directory, gives the replacement lock to a successor, and verifies that the
displaced holder fails without overwriting the original settings or removing the
successor's lock.

### D289

**Session JSONL storage is private to the owning user on POSIX systems.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/session-manager.ts` and
`packages/coding-agent/src/core/session-export.ts` use Node's default 0666/0777
creation modes, filtered by umask;
`packages/coding-agent/src/core/agent-session-runtime.ts` preserves imported
source modes with `copyFileSync`. Pier creates and rewrites session JSONL files
with mode 0600, uses mode 0700 for session directories, hardens existing session
files and known session directories when opened, and does not copy source
permissions to imported sessions. A directory inherited from a session file
opened by explicit path is not a pier session store: sessions derived from that
manager (new, clone, fork, import) keep using it for placement but leave its
mode alone, so cloning a session from a shared or user-owned directory cannot
chmod it (M73). Newly created export parent directories use 0700; explicitly
selected existing export directories retain their permissions. On Windows these
POSIX mode bits do not replace inherited ACLs; this hardening addresses the
reproduced permissive-umask exposure on POSIX.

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

Reference: pi v1.4.0 `packages/tui/src/tui.ts` `applyLineResets` and
`packages/tui/src/utils.ts` `normalizeTerminalOutput` pass OSC 52 through;
`packages/tui/src/terminal.ts` `setTitle` wraps the provided title without
removing control characters. Pier removes OSC 0/1/2 title changes and OSC 52
clipboard operations at the final rendered-line
boundary while preserving OSC 8 hyperlinks and supported image sequences; it
also strips Unicode control characters from OSC 0 title text. This is a
deliberate terminal-output security divergence. v1.5.0
`utils.ts replaceControlCharacters` replaces each C0/C1 run with one space
before `setTitle`; pier keeps removing the characters entirely, which is the
stronger boundary and does not leave a placeholder in a title.

Tests: `TestApplyLineResetsStripsUnsafeOSC` covers BEL, ESC-ST, C1 ST,
unterminated controls, image lines and OSC 8;
`TestProcessTerminalSetTitleStripsControlCharacters` verifies the emitted OSC 0
sequence cannot be terminated by title content.

### D291

**Custom export colors are validated before HTML interpolation.**

Reference: pi v1.4.0
`packages/coding-agent/src/modes/interactive/theme/theme-schema.ts` accepts
string color values;
`packages/coding-agent/src/modes/interactive/theme/theme.ts`
`getThemeExportColors` returns custom CSS strings, and
`packages/coding-agent/src/core/export-html/index.ts` inserts them into the
`<style>` element. A color such as `#123456</style><script>…` closes the style
element and executes when the export is opened. Pier validates export values
with its color parser and omits invalid values. This is an intentional
export-security divergence.

Test: `TestGenerateSessionHTMLEscapesCustomExportCSS` reproduces and prevents
an injected script in the generated style element.

### D292/D293/D294/D295

**Files pier writes itself are private on POSIX: session HTML exports, the debug log, MCP configuration and global settings.**

Reference: pi v1.4.0 `writeFileSync` defaults in
`core/export-html/index.ts`, `modes/interactive/interactive-mode.ts`,
`extensions/mcp/config.ts` and `core/settings-manager.ts`. Every one honors the
process umask and preserves an existing destination's mode.

Pier creates and rewrites all four with mode 0600, including when replacing an
existing file. An export carries conversation contents, the debug log carries
rendered UI lines and agent context messages, and MCP configuration can carry
authorization headers and other credentials, so none of them should be readable
under a permissive umask. The debug log's parent directory policy is unchanged.

Global settings can carry proxy credentials and are private for the same reason;
project settings keep the upstream umask-based mode, because a repository's
`.pi` settings are meant to be shared. Windows inherited ACLs are not changed in
any of them.

Tests: `TestExportHTMLWritesPrivateFiles` checks both export entry points under
umask 000, including pre-existing 0644 destinations;
`TestWriteDebugLogFileUsesPrivateMode` and `TestAddMcpServerConfigUsesPrivateFileMode`
check new and existing files under umask 000; and
`TestGlobalSettingsFileUsesPrivateMode` covers new and existing global files
while `TestProjectSettingsFileUsesNodeDefaultMode` pins the unchanged project
mode.

### D296/D297/D298/D299/D300

**Every diagnostic and state file pier writes is private on POSIX, and so are the global agent-data directories that hold them.**

Reference: pi v1.4.0 `writeFileSync` defaults in `core/crash-log.ts`,
`packages/tui/src/tui-main-screen.ts`, `core/trust-manager.ts` and
`packages/tui/src/terminal.ts`; `core/settings-manager.ts` creates the global
settings directory with Node defaults, and `core/auth-storage.ts` requests mode
0700 only when creating a missing auth directory. Existing directories can
therefore stay world-writable.

Each file pier writes carries data another local user should not read. A crash
record holds error details, stack paths, session paths and cwd; the TUI's
`pi-tui-crash.log` holds every rendered line; the opt-in `PI_TUI_WRITE_LOG`
capture holds prompts and responses; and `trust.json` controls whether project
resources are trusted and contains project paths, so another user able to modify
it could silently authorize them.

Pier creates and rewrites all four files with mode 0600. It also creates and
hardens the global agent-data directory to mode 0700 before reading or writing
global settings, auth, MCP or trust data, because a mode-0600 file inside a
world-writable directory can still be replaced by another local user; the MCP
loader and trust store harden their explicit agent directory before access.
Project `.pi` directories retain their shareable permissions. Windows inherited
ACLs are not changed.

Tests: Linux `TestMainScreenCrashLogUsesPrivateMode` and
`TestTerminalWriteLogUsesPrivateMode` check new and existing files;
`TestCrashLogUsesPrivateMode` and `TestTrustFileUsesPrivateMode` check new and
existing files under umask 000; `TestAuthStorageHardensExistingParentDirectory`
and `TestLoadMcpConfigHardensExistingAgentDir` check directory repair under umask
000; Linux `TestEnsurePrivateDirectoryRejectsBroadPaths` ensures cwd, parent and
root paths are not accidentally chmodded, and Linux
`TestEnsurePrivateDirectoryRejectsSymlink` prevents chmod from following an
agent-directory symlink.

### D301

**Custom prompt-section order must be supplied explicitly for Go maps.**

Reference: pi v1.4.0 `packages/coding-agent/src/core/system-prompt.ts` inserts
custom sections through `Object.entries`, preserving JavaScript property order.
Go maps have no insertion order, so Pier accepts `CustomSectionOrder` to preserve
the caller's intended order; custom names omitted from that slice are sorted
lexically for deterministic output. The builder retains first-insertion order
through prompt rendering and session patches: overriding a base section keeps
its slot, while a built-in name absent from the base follows custom order.
Tests reproduce explicit ordering, the fallback, and newly added built-in names.
The `prepareLoadout` extension hook itself remains out of scope under D41.

### D302

**MCP initialization cannot resurrect a closed client.**

Reference: pi v1.4.0 `packages/mcp/src/client.ts` sets `connected` after awaiting
`notifications/initialized` without rechecking closure. If that send has already
dispatched but completes after client close or a transport drop, upstream returns
success and changes `closed` back to `connected`. Pier rechecks `connecting` under
the client mutex before publishing metadata or connected state; a winning close
returns `McpConnectionClosedError` instead. No callback runs under that mutex.

Test: `TestClientConnectDoesNotResurrectClosedConnection` gates send completion
and checks explicit close, peer drop, and an ordinary successful-connect control.

### D303

**Session-search regexes use Go's RE2 syntax, not JavaScript's.**

Reference: pi v1.4.0
`packages/coding-agent/src/modes/interactive/components/session-selector-search.ts`
`parseSearchQuery` compiles `re:` patterns with `new RegExp(pattern, "i")`.
Pier compiles `regexp.Compile("(?i)" + pattern)`: RE2 has no lookaround or
backreferences, so patterns upstream accepts (`(?=...)`, `\1`) are parse
errors and therefore select nothing. Patterns both engines support behave the
same, including leftmost matching and the score `UTF-16 index × 0.1`.
Case-insensitivity does **not** behave the same: that row's `(?i)` folded Unicode
case, which is the separate defect D824 fixed. Everything else in the query language (quoted phrases,
unclosed-quote fallback, name filter, relevance ordering) is unchanged; the
differential corpus of 130 queries over 60 sessions matched upstream, error
text aside.

Test: `TestSessionSearchRegexUsesRE2Syntax` pins the rejected constructs and a
matching plain pattern.

### D304/D305/D306

**A finite JavaScript number that does not fit its Go representation saturates at the nearest bound.**

Reference: pi v1.4.0 keeps every value below as a JavaScript `Number`: OAuth
expiry arithmetic (`auth/oauth/anthropic.ts`, `radius.ts`, `xai.ts`,
`kimi-coding.ts`, `openai-codex.ts`, `openai-chatgpt.ts`,
`github-copilot.ts`), `core/http-dispatcher.ts` passing millisecond delays to
Undici FastTimer, and `core/cache-warmer.ts` multiplying model TTL seconds by
1000. Go stores them as int64 Unix milliseconds, an int64 nanosecond
`time.Duration`, and int64 milliseconds respectively, so a finite out-of-range
value cannot be represented exactly.

Pier saturates at the nearest bound instead of wrapping into the opposite state:
`ai/oauth_expiry.go` keeps a credential's future-or-past answer intact,
`ai/streamidle.go` saturates only values above about 292 years to
`time.Duration(math.MaxInt64)` rather than overflowing into an immediate timer
(the practical outcome stays a non-expiring timeout), and
`coding/cachewarmer.go` pushes a far-future lifetime outside its one-hour warming
window so a past lifetime cannot wrap into a short positive delay. Ordinary
lifetimes and TTLs retain their exact values. SDK header `setTimeout` delays use
Node's separate signed-32-bit clamp instead (D254).

Tests: `TestAnthropicTokenExpiryDoesNotWrapForLargeLifetime`,
`TestAnthropicTokenExpiryKeepsLargeNegativeLifetimeInPast`,
`TestOAuthExpiryRemainsFutureAcrossTokenParsers`,
`TestGuardIdleBodyPreservesFastTimerDelayAndSaturatesDuration`, and
`TestCacheWarmerStopsWhenTTLMillisecondsWouldOverflow` reproduce the overflow in
each parser.

### D307

**Legacy helpers expose a one-shot terminal color-scheme query.**

Reference: pi v1.4.0 (`4a080252`), `packages/tui/src/tui.ts` exposes color-scheme
report listeners and notification toggles, but no `CSI ? 996 n` query; the
interactive `theme-controller.ts` subscribes to reports and requests terminal
colors. Pier retains `Renderer.QueryTerminalColorScheme` and
`DetectTerminalThemeForAuto` as compatibility helpers that send `CSI ? 996 n`
and expect `CSI ? 997`; no first-party runtime caller uses these helpers. The
active theme controller instead follows the upstream report/OSC-color path.

Tests: `TestRendererTerminalQueries` and `TestTerminalDetection` cover the
compatibility helpers.

### D308

**Nested tool-call execution is absent; its session record is retained.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/nested-tool-calls.ts` and `agent-session.ts`
execute nested tools through the agent pipeline, emit parent-linked events, and
record nested usage on the caller's result. Pier keeps the nested-call data
model and recorder for session compatibility, but has no nested-execution host.
The upstream entrypoints are `ctx.executeTool()` from codemode/extension tools,
which are out of scope in `AGENTS.md`; no first-party Go runtime caller uses the
recorder. This is a deliberate feature omission, not evidence of parity for
nested execution.

Tests: `TestNestedCallRecorder`, `TestNestedCallRecorderLimits`, and
`TestToolResultNestedCallsRoundTrip` cover the retained data-model surface.

### D309

**Programmatic structured tool output and output-schema validation are absent.**

Reference: pi v1.4.0 (`4a080252`), `packages/agent/src/types.ts` and
`agent-loop.ts` carry `structuredContent` through tool results and hooks;
`packages/coding-agent/src/core/tools/bash.ts` emits bounded machine-readable
Bash output using `OutputAccumulator.readFullOutput`. Built-in `read`/`bash`
output schemas and MCP/extension tools use this data for programmatic callers
such as codemode scripts. Pier's `AgentToolResult` and `AfterToolCallResult` do
not carry it, `AgentTool` has no `outputSchema`, and the output accumulator has
no full-output reader. This is an intentional omission of the codemode and
extension consumer surface excluded by `AGENTS.md`; text returned to the model
remains the supported contract. Do not claim parity for programmatic structured
tool results or output-schema validation.

### D310

**The positional output-accumulator constructor treats zero limits as defaults.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/tools/output-accumulator.ts` uses nullish
coalescing (`options.maxLines ?? DEFAULT_MAX_LINES` and the corresponding
`maxBytes` expression), so an explicit zero remains zero. Pier's
`NewOutputAccumulator(maxLines, maxBytes, prefix)` has positional integer
arguments and uses zero to mean “use defaults”; this preserves the established
Go constructor convention used by first-party shell callers, which pass zeros
to request normal limits. No first-party shell path requests a zero-byte or
zero-line display limit. The difference is confined to direct callers of this
Go constructor.

Reproducer: `TestOutputAccumulatorZeroLimitsUseGoDefaults` in
`coding/outputaccumulator_utf8_test.go` records the Go side; the upstream
constructor expression establishes the explicit-zero behavior.

### D311

**Tool-update listeners are serialized per Go tool invocation.**

Reference: pi v1.4.0 (`4a080252`), `packages/agent/src/agent-loop.ts`
invokes `emitToolExecutionUpdate` inline for each `onUpdate`, stores the
returned promises, and awaits them together with `Promise.all`. An asynchronous
upstream listener can therefore overlap later update listeners, although their
invocation order follows the tool's updates. Go's `AgentEventSink` is
synchronous; `toolUpdateDispatcher` drains one invocation's updates serially to
preserve the single-writer callback contract in `AGENTS.md`. This can add
latency when listeners block, but tool duration is captured before the update
drain. This is an intentional concurrency difference, not timing parity. A
parallel batch also shares one emission mutex, so no two workers call the sink at
the same time and the single-writer contract holds across the batch.

Reproducer: `TestToolUpdatesAreSerializedInCallOrder` in
`agent/tool_prepare_panic_test.go` covers Go serialization; a pinned Bun probe
with an async upstream listener observed five simultaneous callbacks.

### D312

**Listener subscription changes take effect on the next Go event.**

Reference: pi v1.4.0 (`4a080252`), `packages/agent/src/agent.ts`
`processEvents` iterates its live `Set`; if a listener unsubscribes a later
listener during dispatch, that listener is skipped for the current event (and
newly added listeners can be visited). Go snapshots listeners under `listenerMu`
before releasing the lock and invoking callbacks, so subscription changes apply
to subsequent events only. This is intentional to keep user code
outside the mutex and make concurrent subscribe/unsubscribe safe, per the
single-writer callback ownership rules in `AGENTS.md`.

Reproducer: `TestAgentUnsubscribeDuringDispatchUsesListenerSnapshot` in
`agent/agent_test.go` covers the Go contract; a pinned Bun probe showed the
upstream live-Set case invokes only the first listener.

The same snapshot contract applies to `mcp.Client.handleNotification` versus
`packages/mcp/src/client.ts` `handleNotification`, and to MCP transport events
versus `packages/mcp/src/transports/transport.ts`: an earlier callback can
unsubscribe a later one in upstream's live `Set`, while Go invokes the
already-admitted callback snapshot. This preserves the existing rule that user
callbacks never run while the notification or transport registry mutex is held.

Reproducers: `TestClientNotificationUnsubscribeDuringDispatchUsesSnapshot` in
`mcp/client_notification_dispatch_test.go` and
`TestTransportMessageUnsubscribeDuringDispatchUsesSnapshot` in
`mcp/transport_events_test.go`; pinned Node Set iteration invokes only the first
listener in each case.

### D313

**Context token totals follow JavaScript Number precision within Go's int range.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/utils/estimate.ts`
adds token usage and trailing estimates as JavaScript `Number`s. Go rounds
through `float64` for usage-field sums and context totals, so values above 2^53
match JavaScript's loss of integer precision rather than retaining exact int64
arithmetic. The public Go result uses `int`; values beyond that type's range
saturate at its bounds because the corresponding JavaScript number cannot be
represented. This boundary is limited to implausibly large reported usage.

Reproducers: `TestCalculateContextTokensUsesJSNumberRounding`,
`TestEstimateContextTokensUsesJSNumberAddition`, and
`TestCalculateContextTokensSaturatesBeyondGoInt` in `ai/estimate_test.go`.

### D315

**Read and ls cancellation cannot interrupt synchronous filesystem calls.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/tools/read.ts` and `ls.ts` install abort
listeners while awaiting filesystem operations, rejecting with
`Operation aborted` as soon as the signal fires. Go's `os.Stat`, MIME sniff,
`os.ReadFile`, and directory reads are synchronous and cannot be interrupted by
a context. The read and ls tools check cancellation after filesystem or
image-processing boundaries and before returning, preventing a canceled
operation from later resolving successfully. If a filesystem call is blocked,
however, the caller still waits for that call to return. Running these calls in
detached goroutines would leak work and is not done.

Reproducers: `TestReadToolReturnsAbortWhenCanceledDuringMimeSniff` in
`coding/read_cancel_unix_test.go` uses a FIFO to cancel during MIME detection,
then releases the read and checks that Go returns an abort rather than a late
success. `TestLsToolAbortsWhenCanceledDuringFilesystemWork` in
`coding/ls_cancel_test.go` covers cancellation after the ls entry check.

### D316

**Interactive session sharing and bug reporting are not ported.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/modes/interactive/session-share.ts`, `bug-report.ts`,
`interactive-mode.ts`, and `components/settings-selector.ts`. The port omits
`/share` and `/bug`; it does not upload session transcripts to Radius/GitHub
Gists or collect and deliver bug report bundles. The associated
`sessionShareDestination` setting row is also absent because neither destination
has an effect here. The live-service and sensitive-data consent flows are
outside this port. Local HTML export is a separate supported operation.

### D317

**Superseded by D364: tool validation now ports pi-schema.**

The v1.4.0 TypeBox subset documented here was replaced for v1.5.0. The old
validator ignored `pattern`, `format`, numeric and length bounds, and several
JSON Schema keywords. `TestValidateToolArgumentsEnforcesPattern` and the
pi-schema corpus keep the replacement honest.

### D318

**BuildInitialPrompt preserves the caller's message slice.**

Reference: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/cli/initial-message.ts` shifts the first positional
message from `parsed.messages` in place. Go's exported `BuildInitialPrompt`
returns the remaining messages in `InitialPrompt.Rest` without mutating the
input slice. This preserves caller ownership; the composed prompt and queued
messages are otherwise unchanged.

Reproducer: `TestBuildInitialPromptDoesNotMutateMessages` in
`coding/cliinitial_test.go`.

### D319

**Context estimates use -1 for a missing usage index.**

Reference: pi v1.4.0 (`4a080252`),
`packages/ai/src/utils/estimate.ts` and
`packages/coding-agent/src/core/compaction/compaction.ts` return `null` when
no assistant usage applies. Go exposes `LastUsageIndex` as an `int` and uses
`-1` for that case; valid indices remain unchanged. Callers should test for a
nonnegative index rather than serialize this Go field as the upstream result.

Reproducer: `TestEstimateContextTokensMatchesUpstream` in
`coding/estimate_parity_test.go` maps upstream's null golden value to the Go
`-1` sentinel.

### D320

**Diagnostic error names use Go types when no explicit name is available.**

Reference: pi v1.4.0 (`4a080252`), `packages/ai/src/utils/diagnostics.ts`
reads the JavaScript `Error.name` property. Go errors have no corresponding
field, so `ExtractDiagnosticError` uses an explicit `Namer` when provided and
the dynamic Go type otherwise. This makes diagnostic metadata language-specific
instead of always synthesizing the JavaScript default name `Error`.

Reproducer: `TestDiagnosticErrorUsesGoTypeNameWithoutNamer` in
`ai/diagnostics_test.go`.

### D321

**The shared Go session constructor also applies CLI scoped-model seeding.**

References: pi v1.4.0 (`4a080252`),
`packages/coding-agent/src/core/sdk.ts` treats `scopedModels` as the model-cycle
scope and resolves an initial model separately; `packages/coding-agent/src/main.ts`
`buildSessionOptions` seeds a new CLI session from an in-scope settings default
or the first scoped model. Pier folds that CLI step into `CreateAgentSession`,
which is shared by the CLI and SDK. CLI behavior therefore matches the combined
upstream path, while a direct Go SDK call with a scope can select a model where
upstream `createAgentSession` alone would not.

Reproducer: `TestScopedModelsSeedTheModel` in `coding/scopedmodel_test.go`.

### D323

**A failed post-compaction prompt restores every queued message exactly once.**

Reference: pi v1.4.0
`packages/coding-agent/src/modes/interactive/interactive-mode.ts`
`flushCompactionQueue`. Upstream registers the prompt rejection handler, then
`await`s the remaining messages into the session queue. The handler's
microtask usually runs after the first `followUp`/`steer` has already queued
that message, so `clearQueue` drops it and the restored copy is the only one;
with more than one remaining message, the later iterations run after the
clear and survive in both the session queue and the restored compaction
queue. Pier restores, returns, and leaves every message in the restored queue
only: the duplication in the multi-message microtask window is a timing
artifact, not observable behavior users can rely on, and it would display,
restore and send the same message twice.

Test: `TestCompactionQueueFailureDoesNotDuplicateQueuedMessages`.

### D324

**OAuth discovery normalizes path dot segments and keeps every candidate on the
issuer's origin.**

Reference: pi v1.4.0 `packages/mcp/src/oauth/discovery.ts`. The reference builds
its well-known URLs from WHATWG `URL.pathname`, which removes `.` and `..`
segments while parsing (including the `%2e` spellings), so an issuer such as
`https://as.example/a/../b` is discovered through
`/.well-known/oauth-authorization-server/b`. Go's `url.URL.EscapedPath` keeps
those segments, so `parseWHATWGURL` now applies the same normalization before
any consumer reads the path (`mcp/oauth/url.go`). That covers the protected
resource candidate, the authorization-server candidates and `SelectResource`'s
path comparison (`TestDiscoverAuthorizationServerMetadataNormalizesDotSegments`,
`TestBuildAuthorizationServerDiscoveryUrlsNormalizesDotSegments`,
`TestSelectResourceComparesNormalizedPaths`).

One reference quirk is intentionally not followed: for an issuer whose path
begins with `//`, the reference resolves its third candidate against the origin
as a protocol-relative path, so `https://h//x` probes host `x`. Pier keeps every
candidate on the issuer's origin; the first two candidates already agree. Test:
the `https://h//x` row in
`TestBuildAuthorizationServerDiscoveryUrlsNormalizesDotSegments`.

### D325

**Streaming JSON previews stop at the Go JSON decoder's nesting limit.**

Reference: pi v1.4.0 `packages/ai/src/utils/json-parse.ts`
`parseStreamingJson` falls back to `partial-json` and catches parser errors as
an empty object. Pier's final tool-argument parser uses Go `encoding/json`,
which rejects nesting deeper than 10,000 levels; before this bound, the
recursive streaming fallback accepted such a prefix and the Anthropic stream
reparsed it after every `input_json_delta`. A single 500 KB, depth-250,000
synthetic provider argument took 15.69 seconds to parse. The partial parser now
applies the Go decoder's 10,000-level bound and returns `{}` for deeper
streaming previews. Completed arguments were already rejected by the final
decoder. This intentionally changes only previews of arguments that cannot
pass final decoding, and avoids unbounded recursion/time on provider input.

Test: `TestParseStreamingJSONRejectsExcessiveNesting`.

### D326/D327/D328

**A token expiry or refresh threshold saturates at its Go int64 unit instead of wrapping across zero.**

Reference: pi v1.4.0 keeps every deadline below as a JavaScript `Number`. Its
OIDC federation delegates to the Anthropic SDK, where
`lib/credentials/oidc-federation.ts` computes `nowAsSeconds() + expiresIn` and
`lib/credentials/token-cache.ts` reuses a token whose expiry remains far in the
future while comparing a cached token's remaining lifetime against the refresh
thresholds before reuse; `packages/mcp/src/oauth/provider.ts` computes
`Date.now() + expires_in * 1000`.

Pier stores these deadlines as int64 Unix seconds (federation) and int64 Unix
milliseconds (MCP OAuth). Conversion and addition retain ordinary values and
fractional truncation, but saturate at the nearest int64 bound when a finite
lifetime, or the sum, cannot be represented. This preserves whether a token is in
the future or the past rather than wrapping it into the opposite cache state, and
for the refresh threshold it means a backoff that exceeds int64 always forces a
refresh instead of making an expired token look fresh.

Tests: `TestFederationTokenCacheLargeExpiryStaysCached`,
`TestFederationTokenCacheLargeRefreshBackoffDoesNotReuseExpiredToken`, and
`TestMcpOAuthProviderSaturatesLargeTokenExpiry`.

### D329

**Remote-catalog freshness compares against a cutoff to avoid elapsed-time overflow.**

Reference: pi v1.4.0 `packages/coding-agent/src/core/remote-catalog-provider.ts`
compares `Date.now() - checkedAt` against the refresh interval using JavaScript
Numbers. Pier persists `checkedAt` as int64 Unix milliseconds; subtracting an
extreme persisted timestamp can wrap and make stale catalog data appear fresh.
The equivalent strict cutoff comparison (`checkedAt > now - interval`) avoids
the overflow while preserving the interval boundary and future-timestamp behavior.

Test: `TestRemoteCatalogMinimumCheckedAtTriggersRefresh`.

### D330

**Positive MCP server timeouts remain active across int64 conversion bounds.**

Reference: pi v1.4.0 `packages/coding-agent/src/extensions/mcp/runtime.ts`
converts configured seconds to milliseconds, and `packages/mcp/src/client.ts`
passes positive finite values to `setTimeout`. Pier stores request timeouts as
int64 milliseconds. Conversion preserves ordinary truncation, clamps finite
positive sub-millisecond values to 1ms, and saturates finite oversized delays
so the existing JavaScript-timer compatibility clamp handles them. If the
seconds-to-milliseconds product is non-finite, the runtime passes an explicit
zero to preserve the upstream no-timer behavior instead of falling back to a
Go default.

Test: `TestMcpServerTimeoutMsClampsConfiguredSeconds`.

### D331

**Codex error reset estimates avoid int64 timestamp multiplication overflow.**

Reference: pi v1.4.0 `packages/ai/src/api/openai-codex-responses.ts` computes
reset minutes from `resets_at * 1000 - Date.now()` using JavaScript Numbers.

Pier first kept an int64 path for ordinary timestamps and used JavaScript-number
arithmetic only past the int64 millisecond range. That split rounded
differently from the reference on every ordinary value (integer division
truncates, `Math.round` rounds), so the port reported one minute less than the
reference for a reset 90 seconds away, and it typed `resets_at` as an int64,
which failed the body unmarshal on a fractional value the reference accepts.
Both are now one float64 path: `Math.max(0, Math.round((resets_at*1000 -
Date.now()) / 60000))` and `Number` stringification, with zero, negative and NaN
taking the reference's falsy branch.

Tests: `TestParseCodexErrorResponseLargeResetTimestampDoesNotWrap`,
`TestParseCodexErrorResponseFractionalResetTimestamp`.

### D332

**Finite far-future OAuth device-code seconds saturate at the Go `int` bound.**

Reference: pi v1.4.0 `packages/ai/src/auth/oauth/xai.ts` accepts finite positive
`expires_in` values and passes them to the device-code poller. Pier stores
provider expiry and interval seconds as `int`; direct float conversion can wrap
a large finite positive value to a negative number and expire the authorization
immediately. `jsnum.ToInt` preserves ordinary truncation and saturates
out-of-range values, so a far-future expiry remains future and oversized polling
intervals still pass through the existing JavaScript timer clamp.

Test: `TestParseXaiDeviceCodeSaturatesLargeFiniteExpiry`.

### D333

**Mistral cached prompt tokens clamp before int64 conversion.**

Reference: pi v1.4.0 `packages/ai/src/api/mistral-conversations.ts` computes
`Math.min(promptTokens, Math.max(0, cachedTokens))` after accepting only finite
numbers. Pier stores the cached-token count as int64 and clamps the finite
provider number to the known prompt-token bound before conversion, so huge
values cannot wrap negative and become a false zero. Ordinary in-range
conversion continues to truncate as before.

Test: `TestMistralStreamClampsLargeCachedTokenUsage`.

### D334/D335/D336/D337/D338

**A finite catalog or settings number that does not fit its Go representation saturates at the nearest bound.**

Reference: pi v1.4.0 accepts these values as unbounded JavaScript `Number`s:
`providers/radius-config.ts` (`contextWindow`, `maxTokens`, cost-tier
`inputTokensAbove`), `core/http-dispatcher.ts` (finite nonnegative idle
timeouts, floored), `providers/model-schema.ts` plus
`core/provider-composer.ts` (prompt-cache lifetimes, cost-tier thresholds,
`contextWindow`, `maxTokens`, carried from definitions and overrides), and
`core/settings-manager.ts` (numeric settings clamped to 1..100 by the pinned
`packages/tui/src/wheel-scroll.ts`).

Pier stores them as int64, or as a Go `int` for cache lifetimes and the
fullscreen wheel count, so a finite out-of-range value cannot be represented.
Decoding saturates instead of wrapping a large positive catalog number negative:
this keeps `internal/jsnum` conversions, the HTTP idle timeout (which would
otherwise become a negative, timer-less setting), the models.json limits, and
the wheel setting safe. Ordinary in-range values preserve truncation, and for
the wheel setting the configured clamp then still produces the intended maximum.

Tests: `TestRadiusGatewayConfigSaturatesLargeNumericFields`,
`TestHTTPIdleTimeoutUsesJavaScriptNumberParsing`,
`TestModelsJSONSaturatesLargePromptCacheAndCostNumbers`,
`TestModelsJSONSaturatesLargeContextAndMaxTokenLimits`, and
`TestSettingsFullscreenWheelScrollLines`.

### D339

**Skill-tree scanning uses a fixed pool rather than one goroutine per directory.**

Reference: pi v1.4.0 `packages/coding-agent/src/core/skills.ts`
`loadSkillsFromDirInternal` recursively scans child directories synchronously.
Pier retains parallel directory reads but bounds the worker count at four, rather
than creating a goroutine for every discovered directory. The scan map is
assembled by the worker results and replayed depth-first, so skills and
diagnostics keep one deterministic order.

Each directory's entries are sorted by name before the walk. The earlier port
used the filesystem's native order on the belief that `readdirSync` returns it;
Node goes through libuv's `uv_fs_scandir`, which sorts. The difference only
showed in a differential run (M222): the same fixture came back alphabetical
from the reference (`alpha,beta,caps,...`) and in creation order from a raw
`ReadDir` (`alpha,beta,outer,caps,...`). Sorting matches the reference and keeps
the skill list in the prompt stable across filesystems.

Tests: `TestLoadSkillsFromDirBoundsWorkerGoroutines`,
`TestLoadSkillsFromDirVisitsEntriesInNameOrder`,
`TestLoadSkillsFromDirSortsEntriesByName`.

### D340

**Goal cards resolve an unknown phase to a neutral color instead of panicking.**

Goal cards render persisted `pi-goal` entries and `set_goal` tool details, whose
phase is not re-validated before rendering. `Theme.Fg` panics on an unknown
color name, so a session written by a different build (or corrupted data) killed
the TUI on its first frame even though `FoldGoal` already treats such a session
as corrupt and only warns. `internal/goal/render.go` now resolves phase colors
through one total helper that falls back to `muted`; known phases keep their
colors, the blocked-reason line keeps its `warning` fallback, and the get_goal
state line now shows an unknown phase as `muted` instead of `success`.

Tests: `TestGoalEntryRendererRendersUnknownPhase`,
`TestSetGoalResultRendersUnknownPhase`.

### D341

**Successful remote JSON bodies are capped before they are buffered.**

Reference: pi v1.4.0 (4a080252) parses classifier, MCP Streamable HTTP, and MCP
OAuth responses without a byte cap. Those documents are untrusted network input
from a provider, MCP server, or authorization server, and pier buffers them
before validating, so an endpoint could exhaust process memory. Pier reads them
through `internal/boundedio` and fails as a protocol error once the body exceeds
the limit: 1 MiB for classifier, OAuth, Vertex token and Radius gateway
config documents, 8 MiB for an OpenRouter image response, and 16 MiB for the
OpenRouter catalog, the pi.dev catalog and MCP JSON-RPC responses (the existing
`MaxMessageBytes` default, shared with the SSE and stdio paths). Error bodies and
SSE frames already had their own caps.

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
`TestOpenRouterImagesResponseOverTheCapIsAProtocolError`, plus the
`internal/boundedio` unit controls.

### D342

**Model, provider, and MCP text is stripped of terminal controls before it is
rendered.**

Reference: pi v1.4.0 (4a080252) `packages/coding-agent` renders assistant text,
thinking, and provider error text as-is; `packages/tui/src/tui.ts`
`applyLineResets` also passes CSI controls through, keeping only the D290 OSC
filter. A provider or model that returns `ESC[2J` therefore clears the user's
screen, and cursor/mode controls can do worse. Pier treats that text as data:
`tui.SanitizeUntrustedText` removes every escape sequence (CSI, OSC, DCS, SOS,
PM, APC, and single-character escapes) and every C0 control except newline and
tab (C1 characters are ordinary UTF-8 text and stay, matching the goal
renderers' whitespace parity), and it runs on:

- assistant text and thinking before Markdown rendering, assistant
  abort/error lines, chat errors and warnings, transcript status text,
  compaction error text, and the tree selector's error preview;
- the tool-call fields the cards interpolate: every string and key in the
  decoded arguments (tool names, paths, commands, patterns, file bodies) and
  the fallback/self renderer's tool name, while the tool still executes the raw
  arguments;
- session display text that other clients or models wrote: the tree selector's
  entries and tool-call previews, and compaction/branch summaries;
- goal objectives, blockers, and event bodies in the goal cards;
- model catalog IDs, display names and provider badges in both model selectors
  (including unavailable configured IDs), and the footer's model ID. Catalog
  identity and selection/search values stay raw; only display text is cleaned.
  Reference: v1.5.0 `f9a26365` components/model-selector.ts and
  scoped-models-selector.ts render these fields as-is. Reproducers:
  `TestModelSelectorCatalogFieldsCannotEmitTerminalControls`,
  `TestScopedModelSelectorCatalogFieldsCannotEmitTerminalControls`,
  `TestFooterCatalogIDCannotEmitTerminalControls`.

Renderer-generated styling, hyperlinks, and image escapes are unaffected
because they are applied after sanitizing. Print-mode stdout is deliberately
left verbatim: it is program output that may be piped, not a terminal render.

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
`TestGoalCardCannotEmitTerminalControls`, and the `tui`
`SanitizeUntrustedText` unit table.

### D343

**ctrl+o expands the visible window synchronously and catches up off-screen.**

Reference: pi v1.4.0 (4a080252) `modes/interactive/interactive-mode.ts`
`setToolsExpanded` calls `setExpanded` on every chat child before the next paint.
Each call rebuilds that card's display and drops its render cache, so the frame
after ctrl+o re-renders the whole transcript: 137 ms measured for 600 bash cards
with 200-line outputs, against 0.23 ms for a cached paint. Pier applies the
expansion to the trailing `toolSweepWindowComponents` (8) cards and queues the
rest oldest-first, draining `toolSweepChunkComponents` (8) per loop beat through
`MaterializeToolChunk`; the status line still reports the new state on the
keypress, and the loop keeps beating while work remains. Off-screen cards keep
their previous rendering until their turn, which only a scroll into them could
observe during the ~1 s catch-up. This mirrors the existing ctrl+t thinking
sweep.

A pending sweep belongs to the transcript it started on. `QueueController`
outlives the chat children, so every transcript replacement (session switch,
branch navigation, compaction rebuild) goes through `StartupWiring.resetChat` or
`EventDispatcher.ResetSweeps` and calls `QueueController.ResetSweeps` before the
children are dropped; otherwise the loop would keep rebuilding discarded cards
and repaint the replacement transcript once per chunk (M77).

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

Goal objectives and blocker text come from `/goal` and from the model's
`set_goal`, and rounds re-inject the objective inside `<untrusted_objective>` to
tell the model it is data. Text containing `</untrusted_objective>` used to close
that block early, leaving its own following lines outside the wrapper and ahead
of the harness framing lines, so a prompt-injected turn could persist
instructions that read as harness text later. `escapeGoalText` now rewrites every
`</` in the embedded objective, blocker code, and blocker message to `&lt;/` in
`GoalRoundPrompt`, `PauseContext`, and `WrapupContext`; other markup is untouched
so an objective like `fix <b>` still reads normally. Stored entries and display
cards are unchanged.

Test: `TestGoalPromptWrappersCannotBeClosedByTheirContent`.

### D345

**Summarization prompts keep message data inside their tagged blocks.**

Reference: pi v1.4.0 (4a080252) `core/compaction/compaction.ts` and
`core/compaction/branch-summarization.ts` interpolate the serialized conversation
between `<conversation>` tags (and the chained summary between
`<previous-summary>` tags) without escaping. Message content comes from users,
models, and tool results, so text containing `</conversation>` closed the block
early and left its following lines outside it, ahead of the summarization
instructions; a chained summary could do the same and persist the payload across
compactions. Pier now rewrites every `</` in the conversation text and the
previous summary to `&lt;/` through `escapePromptDelimiters`/`conversationBlock`
in both summarizers. Other markup is unchanged, and the serialized conversation
itself still matches upstream byte for byte.

Tests: `TestConversationSummaryPromptCannotBeClosedByItsContent`,
`TestSerializeConversationMatchesUpstream`.

### D346

**Stored summaries are escaped when they are re-injected as context.**

Reference: pi v1.4.0 (4a080252) `core/messages.ts` defines
`COMPACTION_SUMMARY_PREFIX`/`BRANCH_SUMMARY_PREFIX` with `<summary>` tags and
`convertToLlm` concatenates the stored summary between them unescaped. A summary
is model output and can contain `</summary>` itself (the M71 fix stops the
summarizer prompt from being closed, not the model from emitting the text), so
every later request would end the summary block early and leave the trailing text
outside it, reading as harness context for the rest of the session. Pier escapes
`</` in the summary through `escapePromptDelimiters` for both custom roles. The
stored entry bytes are unchanged; only the converted context is escaped.

Test: `TestSummaryContextCannotCloseItsWrapper`.

### D347

**Session status reads reuse a projection cache.**

Reference: pi v1.4.0 `core/agent-session.ts` `getContextUsage` and
`core/session-manager.ts` `getBranch`/`getLatestCompactionEntry` recompute from
the parsed entries on every call, and the interactive footer invalidates on
every session event (each streaming update included). The Go port's
`GetContextUsage` re-projected the whole compaction window and re-estimated its
tokens, and `ProjectedEntries` re-walked it; measured at 40,000 entries:
9.6 ms per `GetContextUsage` and 4.6 ms per `ProjectedEntries`, paid per paint
while streaming. `SessionManager` now caches the resolved window and its token
estimate, plus the newest branch compaction, under the same `(leaf, entry count)`
key as `Projection`; entries are immutable after they are appended and the
slices are handed out with no spare capacity, so the cache cannot be written
through. Measured after: 416 ns per `GetContextUsage` and 30 ns per
`ProjectedEntries`. The cached values are the same the reference computes, which
the existing projection, estimate and compaction tests pin; the caches
themselves are covered by `TestProjectedWindowIsCachedPerVersion` and
`TestLatestCompactionIsCachedPerVersion`, and
`BenchmarkGetContextUsage`/`BenchmarkProjectedEntries`/`BenchmarkLatestCompaction`
keep the cost visible.

### D348

**Ignored single-character illegal runs are batched without changing token output.**

Reference: pi v1.5.0 (`f9a26365`)
`packages/coding-agent/src/utils/syntax-highlight.ts` uses highlight.js 10.7.3.
Its `core.js` `processLexeme` appends each ignored illegal to `modeBuffer`.
On the reproduced 8 KiB JSON input (`0x` repeated 4,096 times), Go's immutable
string concatenation and per-character matching cost about 20 ms/op and 24,700
allocations. Byte-buffer and source-span prototypes reached 4.8 and 3.9–4.6
ms/op but still lost to Node, so neither was retained.

`ignoredIllegalBatch` now coalesces consecutive ignored character-class
illegals into one source slice. A lazy, capture-free regex searches begin/end
rules once, consuming the real preceding rune before each potential token so
`^` and `\b` never see an artificial slice boundary. The ordinary matcher then
resolves rule priority, captures and callbacks at that position. Isolated
illegals, partial-resume scans, manual rules, zero-width and multi-character
illegal patterns retain the old scanner. The batched character count preserves
the port's existing iteration guard, including UTF-16 surrogate units, and
cannot consume a token past that guard. The per-mode `sync.Once` publishes an
immutable matcher, runs no user code and adds no UI ownership or worker handoff.

Same-process paired scanner measurements on an Intel N150 (three 100-iteration
runs, warmed) show 20.07–20.25 ms/op unbatched versus 1.27–1.47 ms/op batched
(medians 20.14 and 1.27), with allocations falling from about 24,700 to 30. Five
warmed pinned Node runs measured 1.88–1.99 ms/op (median 1.92), so the retained
fix beats the reference on the reproduced input. Representative JSON (7,424
bytes), valid JSON, normal JavaScript and Python showed no meaningful regression
in the paired runs. This is a bounded improvement, not a claim that every
language beats Node. Reproduce with `BenchmarkIgnoredIllegalScanner` and `node
internal/highlight/testdata/ignored-illegals/benchmark.mjs`.

Tests: the red-first `TestLongInvalidJSONNumberAllocationBudget` (24,654
allocations before, budget 256), `TestLongInvalidJSONNumberMatchesReference`,
`TestIgnoredIllegalScannerMatchesReference` (454 Node-generated fixtures),
`TestIgnoredIllegalBatchPreservesBuiltinScanner`,
`TestIgnoredIllegalBatchPreservesIterationBudget`, and
`FuzzIgnoredIllegalBatch` cover output, callbacks, ordering, Unicode, nested and
continued sublanguages, fallbacks and the original scanner.

### D349

**Word diffs trim like JavaScript and tokenize without per-token regexes.**

Reference: pi v1.5.0 (`f9a26365`) `components/diff.ts` uses jsdiff 8.0.4
`word.js`. Its `equals` trims JavaScript `\s`, and its
`tokenizeIncludingWhitespace` splits into extended-word runs, whitespace runs
and single other characters, then copies whitespace onto neighboring tokens.
The port trimmed with Go's `strings.TrimSpace`, so a U+FEFF-prefixed word was
removed and re-added instead of compared equal, and it matched a regex for
every token part. The equal function now uses the port's JavaScript whitespace
predicate (`tui.IsWhitespaceRune`, allocation-free), and the tokenizer scans
runes and records source ranges. Tokens may overlap, exactly as jsdiff's
duplicated whitespace does; `join` strips the later copy. The rendered output
is unchanged, pinned by Node-generated diff goldens that now include FEFF, NEL,
NBSP, punctuation, leading whitespace, emoji, accents and a soft hyphen.

Measured on a 2,000-word line with two changed words (warmed, 50 iterations,
five runs): 6.27–6.38 ms and 8,160 objects before; 0.55–0.64 ms and 138 objects
after; pinned jsdiff 0.92–1.00 ms. The allocation regression budget is 1,000
objects (`TestDiffWordTokenizerAllocationBudget`), and
`FuzzWordTokenizeRoundTrip` checks that every split can be joined back to the
source. `BenchmarkDiffWordsLarge` keeps the cost visible.

### D350

**JSON canonicalization scans bytes instead of decoder tokens.**

Reference: pi v1.5.0 `JSON.stringify` produces JavaScript key order, escaping
and number text; `ai.MarshalJSON` canonicalizes Go output to those bytes. The
decoder-based pass (`json.Decoder.Token` recursively, plus a fresh encoder per
string) cost 55 ms and 456k allocations on a 754 KB conversation body, and
`MarshalJSON` took about 90–100 ms end to end. The replacement parses one value
with a byte scanner into a single output buffer, decodes strings with the same
lone-surrogate and invalid-UTF-8 replacement rules, keeps `JSON.stringify`'s
control-character escapes and literal U+2028/U+2029, and reuses
`javascriptJSONNumber`/`appendJSObjectKey` for number text and index-key order.
Objects still buffer their fields, since keys are reordered and deduplicated;
arrays append directly. `jsnum.ArrayIndex` validates digits itself instead of calling `ParseUint`,
which allocated a syntax error for every ordinary key.

Invalid input falls back to the decoder path, so the standard diagnostic
wording callers report is unchanged (D269). The scanner enforces the decoder's
10,000-level nesting limit; without it, hostile deeply nested input recursed
until the stack failed instead of reporting an error. The scanner's output is
pinned byte-for-byte against that decoder oracle by
`TestCanonicalizeMatchesReference` and `FuzzCanonicalizeMatchesReference` (614k
inputs in a 30-second run), and `TestCanonicalizeRejectsExcessiveNesting` pins
the boundary.

`MarshalJSON` also emits strings, booleans, integers and valid
`json.RawMessage` directly instead of encoding and re-parsing them, which the
nested message marshalers do constantly. Measured on the same body: canonical
pass 55 → 11 ms and 456k → 148k allocations; `MarshalJSON` about 33–36 ms and
288k allocations (benchmarks
`BenchmarkCanonicalizeLargeJSON`, `BenchmarkMarshalConversation`). Content
lists now append their canonical blocks directly instead of round-tripping a
`[]json.RawMessage`, and the common text/thinking/image/tool-call blocks are
emitted field by field rather than encoded and spliced. A nil block pointer
encodes as `null` instead of the previously malformed splice.

A validator first recognizes input that the encoder already produced in
canonical form (no insignificant whitespace, canonical escapes and number text,
index keys first, no duplicates, valid UTF-8) and returns an owned copy without
reparsing; noncanonical or invalid input takes the full parser, so diagnostics
are unchanged. Small objects check duplicate keys in a fixed array; wider ones
switch to a set so the check stays linear on hostile input. The conversation
benchmark is now 11–12 ms and 24k allocations (from 33–38 ms/288k); the
normalized fast path also covers whole request bodies whose raw tool arguments
are already canonical. A 790 KB already-normalized body canonicalizes in 2.5 ms
(`BenchmarkCanonicalizeNormalizedJSON`) versus 11–12 ms through the parser.

M143 is closed on a fair, realistic baseline rather than the original minimal
4k body. `BenchmarkMarshalConversationRealistic` builds user/assistant pairs
with model metadata, usage, cost and timestamps. Node `JSON.stringify` of the
same canonical bytes (verified byte-identical by
`ai/testdata/marshal-conversation/benchmark.mjs`) measures 0.045 ms for 100
messages, 0.223 ms for 500, and 1.97–2.14 ms for 4,000. Pier measures
0.29–0.37, 1.43–1.88, and 13.4–15.2 ms: 6.3–8.4x Node throughout, not the
earlier impression of a pathological gap. The target is to stay within 10x
Node and under 2 ms for a realistic 500-message body; the remaining cost is
Go's reflection encoder plus byte-parity canonicalization, which is accepted
for realistic sizes. `BenchmarkMarshalConversation` keeps the older minimal
4k body visible.

### D351

**A rejected-candidate run stops the dispatch scan after a fixed budget.**

Reference: pi v1.5.0 runs highlight.js 10.7.3, whose sticky alternation rejects
a long run with no matching rule in one engine pass. The Go port's per-byte
dispatch retries an anchored submatcher at each candidate; every retry can scan
the remaining tail before failing, so a rejected run was quadratic. Measured
for `0x` repeated under JavaScript: 8 KiB took 0.40 s and 32 KiB 13.7 s, versus
0.46 s in Node at 32 KiB. After 256 consecutive rejected candidates the port
now returns no match, and the engine appends the remainder through the normal
keyword pass (plain text for the rejected run). The same run now takes 23 ms at
8 KiB and 0.22 s at 32 KiB, faster than the reference. Ordinary inputs find a
match long before the budget; all generated goldens, the corpus, and the paired
JavaScript/JSON/Python benchmarks are unchanged.

The difference only affects input past 256 rejected candidate bytes, but there
it lasts for the rest of the input: the no-match return ends the engine loop, so
no rule (number, string, comment) matches anywhere after the run, while keywords
still apply to the appended text. For `"a"` repeated 256 times plus
` (1 "s" /* c */ int` as C, the reference (pi v1.6.0) colours all four tokens
and the port only `int`. Resuming would need a fresh first-byte scan, itself
linear over the run: on the 32 KiB input above, one refill took 673 ms, eight
1.99 s and an unbounded refill 13.2 s, against a 315 ms baseline. A real fix
needs the anchored submatcher to fail in O(1) per candidate.
Re-measured after D523 landed: 8 KiB takes 46-51 ms, 16 KiB 221 ms and 32 KiB 448 ms, with
a step between 8 and 10 KiB and linear growth after it, so the residual cost is linear in the
input rather than quadratic. Raising the budget to 1<<20 restores the quadratic underneath
(16 KiB 3.0 s), which is what confirms the budget is still what bounds the run. The cost sits
at the submatcher's unanchored tail search; extending the exact walk does not help (a 1000x
larger walk budget made 16 KiB slower, 222 ms to 475 ms), because falling back to the regexp
is cheaper than walking further.

`TestRejectedCandidateRunStopsAtBudget` pins the short-run reference behavior,
the budget cutoff and the missing rule highlighting, and
`BenchmarkHighlightRejectedRun` keeps the cost visible; this is the same
responsiveness trade as the existing iteration cap.

Since D523 most rejections are settled by the exact walk, bounded per rule
(the walk charges its greedy scans to its step budget too), so only a
rejection that runs the regexp is counted. Counting
every rejection had cut off ordinary text: a C++ block comment of 300 words
starting with `a` (each rejected by the comment's `\b(?:a|an|...)\b` phrase
rule) never closed, so the rest of the file stayed comment, where the
reference (pi v1.6.0) closes it at `*/`; a 256-byte `0x` run or `a` run also
now matches the reference. A run past the walk's budget still meets the
cutoff, and its cost is unchanged: 32 KiB of `0x` takes 0.45 s, as in Node,
and 32 KiB of `a` as C 1.29 s against Node's 3.03 s. The paired JavaScript,
TypeScript, JSON, Go and Markdown benchmarks are unchanged, and the 30 KB
bash, C, C++, CSS, Java, JSON, Python, Rust, XML and YAML samples render
byte for byte as highlight.js does.

### D352

**The Responses input array is assembled canonically instead of re-marshaled per item.**

Reference: pi v1.5.0 `convertResponsesMessages` builds plain objects and
stringifies once. The Go port built each input item with
`mustMarshalJSON(orderKeys(...))`, whose `orderedMap` marshaled every key and
value through `MarshalJSON`, so a 40,000-message transcript ran 600k
canonicalizations and 7.9M allocations (550 ms, 368 MB) before the final array
was canonicalized again. `orderedMap` now keeps parallel key/value slices and
emits canonical bytes directly (`appendCanonicalJSONString`, integer/raw/nested
map paths); `convertResponsesMessages` appends those ordered maps and the
assistant converter's items, canonicalizing reasoning signatures on the way,
and emits the array once without a second full canonicalization pass.

Measured on the same transcript: 550 ms and 368 MB with 7.9M allocations →
82 ms and 78 MB with 0.79M allocations. Output stays canonical, pinned by
`TestConvertResponsesMessagesOutputIsCanonical`, the existing Responses input
and wire parity tests, and a 500-turn allocation budget; the benchmark is
`BenchmarkConvertResponsesMessages`.

### D353

**Streamed tool arguments render a large preview at most once a frame.**

Reference: pi v1.5.0 `utils/streaming-json.ts` parses each provider append
incrementally and shares completed values between snapshots, so a snapshot
costs the open path. Pier ports the parser's rules exactly (`ai/streaming_json.go`)
but writes the canonical `JSON.stringify` bytes of the root object into an
append-only buffer as it reads. Two cases `JSON.parse` orders differently
from the text (a duplicate key keeps its first position; array-index keys sort
first, ascending) turn that object unordered: its members stay in arrival
order in the buffer, a preview emits them in JS order, and closing the object
rewrites its bytes in canonical order once. A preview is that buffer plus the
closing tail of the open path.
Contiguous `json.RawMessage` previews cannot share bytes (each one ends where
the next continues), so every preview copies the buffer: previews up to 1 KiB
refresh at every delta, larger ones at most once per 16 ms frame, and the
preview is exact once the root object closes. The reference instead spends
per-append copy credit and lets a large open container lag. So that a stream
pausing mid-call still shows every byte received, a toolcall_delta whose
preview was held back carries a refresh handle: when the agent's
`NextSnapshot` sees no event within a frame, it renders the current preview
under the arguments' lock (only if no later text awaits its own event) and
delivers it as a toolcall_delta with an empty delta. JSON and RPC output
therefore carry those extra empty-delta updates during pauses.

When the complete text is one strict JSON object, the buffer already is the
final value, so `streamingArguments.Finish` returns it without the full
`ParseToolCallArguments` parse; any tolerated or malformed input, or a lone
surrogate, takes that parse, which also reports malformed arguments.

Measured in 16-byte deltas including the finish, `BenchmarkStreamingArgumentsLarge`
against the reference's `ToolCallArgumentsStream` (append + finish) under Node
on the same machine: a 100 KiB write took 11.5 ms and 12.1 MB in the previous
byte-doubling schedule, 1.2 ms in the reference, and 0.81 ms and 1.1 MB now; a
200-edit call (19 KB) 7.9 ms, 0.80 ms and 0.30 ms; a 55-byte bash call 19 µs,
3.3 µs and 1.35 µs. Byte-credit schedules were measured first: matching the
reference's freshness copied 30 MB for the 100 KiB write (10 ms), and none that
beat it kept the preview within a few KiB.

Keys out of order were first spliced into the buffer by copying every
member after the insertion point, and placed by a linear rescan of the frame,
so `BenchmarkStreamingArgumentsKeyShapes` (2,000 members, about 22 KB) took
1.1 ms for named keys, 12.6 ms for ascending index keys and 123 ms for
descending ones, behind the reference's 132, 76 and 106 ms; at 4,000 members
descending took 522 ms against the reference's 255. Placing an in-order key
in O(1) and keeping an out-of-order object unordered brings them to 1.2, 1.2
and 1.4 ms (1.8, 2.4 and 3.2 ms at 4,000), with the named and large-call
benchmarks unchanged.

The OpenAI completions, Responses, Anthropic, Bedrock, Mistral, and
pi-messages adapters and the agent proxy share the stream. Tests:
`TestStreamingArgumentsPreviewIsThrottled` pins the frame schedule and exact
finish; `TestStreamingArgumentsSmallCallUpdatesEveryDelta` pins the per-delta
window; `TestStreamingArgumentsFinishMatchesFullParse` and
`FuzzStreamingArguments` pin `Finish` to the full parse;
`TestStreamingJSONUpstreamCases` carries the reference's test cases;
`TestStreamingJSONOutOfOrderKeysMatchReference` pins out-of-order previews to
the reference's and `TestStreamingArgumentsDescendingIndexKeysStayLinear` keeps
them linear;
`TestProxyToolArgumentsPreviewIsThrottled` covers the proxy;
`TestStreamingArgumentsPauseRefreshesThrottledPreview`,
`TestStreamingArgumentsPauseRefreshWaitsForUndeliveredText` and
`TestEventStreamNextWithinNeverLosesAnEvent` pin the pause refresh;
`BenchmarkStreamingArgumentsLarge` keeps the cost visible.

### D354

**Streaming markdown reuses its block-cache arrays.**

Reference: pi v1.5.0 `components/markdown.ts` keeps the stable token prefix and
final lines across `setText` appends. The port had that cache but rebuilt the
`finals` and `fullKeys` slices and copied every block key on each render, so a
long streaming message did quadratic allocation; it also copied the whole
source through `strings.ReplaceAll` even when it had no tabs. The port now grows
the two cache slices amortized, overwrites only the tail, skips the
tab-normalization copy when no tab is present, and flattens the finals directly
into the result instead of through an intermediate `contentLines`.

Measured on growing paragraph appends (no tabs): 200 appends 11 ms/13.6 MB →
3.4–5.5 ms/3.0 MB; 1,000 appends 169 ms/306 MB → 45–52 ms/36 MB; 2,000 appends
682 ms/1.22 GB → 163 ms/124 MB. The remaining growth is the returned line slice,
which callers receive whole. `TestMarkdownStreamRenderReusesCacheSlices` pins
the backing arrays; `BenchmarkMarkdownStreamAppendLong` keeps the scale
visible.

### D355

**Bedrock text and reasoning stream through builders.**

Reference: pi v1.5.0 `api/bedrock-converse-stream.ts` accumulates text with
JavaScript string concatenation; V8 represents the growing value as a rope, so
each delta is cheap even though every partial event exposes the full text.
`block.text += delta` in the port copied the whole prefix per delta (Bedrock
sends small content deltas), and the partial snapshot then copied it again.
The port keeps `strings.Builder` values on the block and uses `String()` for
snapshots:
appending is amortized and later appends never change bytes already covered by
an earlier snapshot's length.

Measured for 100 KiB of text in 16-byte deltas: 65.4 ms and 348 MB allocated
before, 0.46 ms and 0.77 MB after (224 MB/s; allocations are mostly the content
slice rebuilt for each partial). `BenchmarkBedrockTextStream` keeps this
visible; the existing Bedrock stream parity tests pin the emitted snapshots.

### D356

**A markdown transform does not disable incremental lexing.**

Reference: pi v1.5.0 `components/markdown.ts` applies `options.transform` before
its token cache and reuses rendered blocks by token, so a transform is not
grounds for discarding the previous parse. The port's `canReuseLex` rejected
every transformed source, and the assistant path always installs a transform;
each streaming delta therefore re-lexed and re-rendered the whole message. The
port keeps the transform and lets the existing prefix check decide: if the new
transformed source starts with the cached transformed source, the cached block
window is still valid. Non-monotonic rewrites fail the prefix check and re-lex.

Measured on 1,000 growing paragraph appends with the production-style identity
transform: 2.47 s and 1.63 GB allocated before, 37–41 ms and 36 MB after.
`TestMarkdownTransformStreamingReusesStablePrefix` pins the tail-only render;
`TestMarkdownTransformStreamingMatchesFreshRender` checks identity, prefixing,
replacement, and last-line-uppercasing transforms at every prefix;
`FuzzMarkdownTransformIncrementalMatchesFull` covers arbitrary sources;
`BenchmarkMarkdownStreamAppendTransform` keeps the scale visible. When no
transformer is installed, the assistant leaves `Transform` nil instead of
building an identity closure on every update (100 KiB stream: 83k → 77k
allocations), which is behaviorally identical.

### D357

**Streaming assistant text caches its clean sanitization prefix.**

Reference: pi v1.5.0 passes assistant text to the renderer without terminal
sanitization; pier treats remote text as data (D342). The sanitizer's
`HasTerminalControl` scanned the whole message on every streaming update, which
made a 100 KiB reply arriving in 16-byte deltas take 226 ms. A per-block
`StreamingSanitizer` fixes that: when the new text starts with the previous text
and the appended suffix has no control bytes, reuse the clean-prefix result;
controls, rewrites, or a previously dirty text fall back to the full scan. The
sanitized output is identical.

`TestStreamingSanitizerMatchesFullSanitize` and
`FuzzStreamingSanitizerMatchesFull` check every prefix against the full scan;
`BenchmarkAssistantStream100KB` measures the end-to-end update plus paint, now
9.2 ms with the same allocations.

### D358

**A single thinking block skips the join copy.**

Reference: pi v1.5.0 `assistant-message.ts` joins thinking runs with
`blocks.join("\n\n")`; JavaScript returns the single element without building
a new string. The port's `joinThinkingBlocks` always wrote the block into a
`strings.Builder`, copying the whole thinking text on every streaming delta. It
now returns the sole block directly.

Measured end-to-end with 100 KiB of thinking in 16-byte deltas: 148 ms and
359 MB allocated before, 10.3 ms and 11 MB after.
`TestJoinThinkingBlocksSingleBlockDoesNotCopy` pins zero allocations;
`BenchmarkAssistantThinking100KB` keeps the scale visible.

### D359

**Canonicalization rejects trailing non-whitespace.**

Reference: pi v1.5.0 parses provider and persisted bodies with `JSON.parse`,
which rejects text after the first value. The byte scanner and its
`json.Decoder` fallback both stopped after the first value, so `1 2`,
`{} trailing` and `truex` were silently truncated (the `json.RawMessage`
marshal path already guarded with `json.Valid`). After parsing one value the
scanner now allows only trailing whitespace; the fallback decodes once with
`UseNumber` (JSON.parse accepts values beyond float64, so `1e1000` must still
become `null`) and requires a second decode to return EOF, reporting the
offending character.

`TestCanonicalizeRejectsTrailingText` pins the rejection, trailing whitespace
acceptance, and `1e1000`; the differential fuzz oracle now shares the strict
behavior.

### D360

**Ordered JSON object decoding rejects trailing data.**

Reference: pi v1.5.0 parses provider/tool JSON fragments with `JSON.parse`,
which rejects text after the object. `decodeOrderedJSONFields` (shared by
OpenAI, Bedrock, Mistral, Google, constrained-sampling and system-one paths)
stopped after the last member, so `{"a":1}]` was accepted and the suffix
ignored. The decoder now requires the closing brace and then EOF, allowing only
trailing whitespace.

`TestDecodeOrderedJSONFieldsRejectsTrailing` covers trailing text, a second
object, a stray delimiter, and trailing whitespace; existing provider goldens
remain byte-identical.

### D361

**Tool-argument updates skip unchanged raw bytes.**

Reference: pi v1.5.0 streams tool arguments through `ToolCallArgumentsStream`;
the UI still receives a delta event for every provider chunk. The port's
`UpdateArgs` marked the display pending unconditionally, so each render
re-decoded and rebuilt the full argument preview even when the throttled
preview bytes had not changed. It now compares `json.RawMessage`/`[]byte`
arguments and returns before invalidating when they are identical.

A repeated 1 MiB write argument rendered 100 times: 6.53 s and 7.56 GB allocated
before, 86 ms and 70 MB after. The equality check preserves every changed
update; `TestUpdateArgsSkipsUnchangedRawMessage` covers both paths and
`BenchmarkToolArgsRepeat` keeps the scale visible.

### D362

**Assistant streaming reuses its block-component map.**

Every assistant update built a fresh `map[assistantBlockKey]tui.Component` for
the current block set, even though the previous map was only read to reuse
Markdown instances. The port now alternates between two maps and calls `clear`
on the older one; the old map's components stay referenced for one generation so
lookups remain valid, then are released. No output changes.

Measured on the 100 KiB stream: 77k → 64k allocations and 9–10 ms → 6.0–6.7 ms;
thinking: 102k → 90k allocations and 10.7–13 ms → 9.1–9.6 ms.
`TestAssistantBlockComponentMapsAreReused` pins the alternation;
`BenchmarkAssistantStream100KB` and `BenchmarkAssistantThinking100KB` keep the
scale visible.

### D363

**Each lone low-surrogate escape becomes its own replacement character.**

Reference: JavaScript `JSON.parse` keeps every UTF-16 code unit, so
`"\udc00\udc00"` is two lone low surrogates; Go strings cannot represent
them, and D253 replaces each with U+FFFD. The canonical scanner treated any
surrogate as the high half of a pair, so two consecutive low escapes collapsed
into one U+FFFD. Only values in `D800–DBFF` may start a pair; a low surrogate is
emitted as U+FFFD and scanning continues.

`TestMarshalJSONReplacesLoneSurrogateEscapes` covers consecutive low/lows and
low/high; the canonical differential fuzz preserves two replacements, and
`TestParseToolCallArgumentsMatchesReference` normalizes the reference's golden
the same way for tool arguments.

### D364

**Tool validation ports pi-schema.**

Reference: pi v1.5.2 (`b4afdddf`), `packages/ai/src/utils/validation.ts` and
`packages/schema/src/{compiler,checks,coerce,explain,resolver}.ts`. Tool
schemas are parsed into ordered nodes, local `$ref`/`$id`/anchors are resolved,
all three coercion passes run (optional-null removal, TypeBox conversions,
primitive coercion), and failures use pi-schema messages and dotted paths.
The corpus in `ai/testdata/validation-pi/` holds the 146 serializable upstream
probes, including recursive refs, pattern/format/length bounds, dependencies,
composed schemas, `unevaluatedProperties`, and the huge-enum error cutoff.

`unevaluatedProperties` and `unevaluatedItems` use the same annotation merge as
the reference: prefix/items/contains, allOf/anyOf/oneOf, if/then/else,
dependent schemas and refs mark what they evaluated. Every standard format in
`packages/schema/src/formats` is checked. `$dynamicRef` resolves same-resource
anchors and pointers like `$ref`; full `$id`-resource dynamic-scope selection is
not ported. External `$ref` documents stay unresolved because
`validation.ts` passes no `schemas` map, which matches the reference.

Deliberate boundary: Go's RE2 lacks lookbehind and backreferences, so a valid
ECMAScript pattern using them is left unconstrained. A malformed pattern such as
`[` still fails schema compilation instead of being ignored.

Tests: `TestValidateToolArgumentsPiSchemaCorpus` replays the corpus;
`TestValidateToolArgumentsLeavesRE2UnsupportedPatternsUnconstrained` pins the
lookbehind and backreference boundary (each pattern rejects the value under
Node's `u`-flag RegExp) against a supported control pattern, and
`TestValidateToolArgumentsCompilesPiSchema` the malformed-pattern failure.

### D365

**The v1.5.0 model catalog includes GPT-6.1 Terra.**

Reference: pi v1.5.0 `f9a26365`, `packages/ai/catalog/generate.ts` and
`catalog/providers/openai*.ts`. The checked-in catalog had been generated
before Terra was added to the catalog source. Regenerating upstream data with
`node catalog/generate.ts --strict --data-only` and then running
`scripts/gen_catalog.py` adds Terra for OpenAI, Azure
OpenAI Responses, Codex, Bedrock, OpenRouter and gateway providers. The OpenAI
entry uses the official $1/$5 pricing with a 272k context window; Codex uses a
500k window. `TestCatalogIncludesGPT61Terra` pins the three first-party
surfaces. The image and classifier catalogs were regenerated from the same
data-only output; `TestImageCatalogCarriesTheV150Refresh` pins the refreshed
OpenRouter image entry and the existing flux model. The generator commands in
`AGENTS.md` and the scripts now name `catalog/generate.ts`.

### D366/D367

**Provider usage arithmetic saturates at the int64 boundary, Mistral included.**

Reference: pi v1.5.0 (`f9a26365`), `packages/ai/src/api/`:
`openai-completions.ts` `parseChunkUsage`, `anthropic-messages.ts` usage updates,
`mistral-conversations.ts` `consumeChatStream`, the Google adapters' usage
folding, `openai-responses-shared.ts` `processResponsesStream`,
`bedrock-converse-stream.ts` `handleMetadata`, `classifier-shared.ts`
`parseClassifierUsage`, and `openrouter-images.ts` `parseUsage` use JavaScript
Number arithmetic. Pier performs their token additions and multi-cache
subtraction in float space, then saturates results outside its int64 usage
representation instead of wrapping. Ordinary token counts are unchanged, and
larger in-range results follow JavaScript rounding, as in D313. This extends the
representation rule in D313/D334 to every usage parser listed here.

Mistral has its own reproducer: `TestMistralStreamSaturatesFiniteUsageBeyondInt64`
serves finite `1e308` usage fields through the HTTP streaming boundary, where
before the fix input became zero and output/total became MinInt64.

Reproducers: `TestParseChunkUsageDoesNotWrapHugeCacheOrTotalCounts` and
`ai/provider_usage_arithmetic_test.go` supply representable `6e18` counts whose
sums exceeded int64, and cache counts whose subtraction previously wrapped
into false positive input usage. The streaming tests cover initial/delta totals,
Mistral's missing-total fallback, Google thoughts, Responses cache subtraction,
and Bedrock's fallback total and repeated one-hour cache details.
`TestOpenRouterImagesUsageSaturatesHugeFiniteCounts` and
`TestClassifierUsageSaturatesHugeFiniteCounts` cover the non-streaming image and
classifier parsers.

### D368/D369

**A token total saturates at the int64 bounds instead of wrapping negative.**

Reference: pi v1.5.0 (`f9a26365`) adds usage with JavaScript Numbers.
`packages/coding-agent/src/core/usage-totals.ts` and `agent-session.ts`
`getSessionStats` therefore cannot wrap positive counts negative. The native goal
feature (D223) has no counterpart in the pin; its token accounting follows the
positive-usage accumulation of the originally ported extension.

Pier's per-run goal total, its live and replayed cumulative totals, and the shared
session usage fold all saturate at MaxInt64 instead. The session fold saturates
each int64 field addition at its representation bounds, and its final four-field
total uses Number arithmetic that saturates at int64 bounds too; session
statistics and cached/reference cost breakdowns use that same fold, and the
session-info and compaction-notice displays sum through Number-space helpers
instead of wrapping the saturated columns. Negative usage reports remain ignored.
Ordinary counts, budget limits, activation, cost arithmetic, bucket
ordering/filtering and persistence layouts are unchanged, and D253 keeps the
native integer spelling on disk, including a saturated round's usage.

Reproducers: `TestGoalRoundUsageDoesNotOverflowBeforeBudgetCheck` restores a
valid token budget and supplies two positive `6e18` assistant records, where the
previous wrapped round total was discarded as negative, bypassing the budget;
`TestGoalMachineDoesNotWrapCumulativeRoundUsage` and
`TestFoldGoalDoesNotWrapCumulativeRoundUsage` pin live and replayed round sums,
and the controller regression replays its emitted durable entries.
`TestSessionStatsDoNotWrapPositiveUsage` covers huge cross-field sums, repeated
column additions and ordinary controls,
`TestUsageCostBreakdownDoesNotDropHugeTokenBuckets` verifies both paths retain a
positive-token model bucket even with zero cost rather than filtering it out after
its total wraps negative, and `TestSessionInfoSaturatesHugeTokenColumns` and
`TestCompactionCostNoticeSaturatesHugeUsage` cover the display sums.

### D370

**Cache-miss intermediates use Number arithmetic, with bounded public counters.**

Reference: pi v1.5.0 (`f9a26365`),
`packages/coding-agent/src/core/cache-stats.ts` `detectMiss`, `asPreviousRequest`
and `scan`. Private prompt totals, paid-token rates and sticky cache activity
use float64 Number arithmetic so an intermediate sum cannot wrap or lose a
miss before subtraction. Public int64 missed-token counts and their cumulative
totals saturate at representation bounds instead. Missed cost is computed from
the unbounded Number-space miss, not the saturated display count. The existing
candidate/full-scan paths, noise floor, price lookup and persistence are intact.

Reproducers in `coding/cache_usage_boundary_test.go` cover a wide prompt with
an in-range miss, a miss beyond int64, paid-rate overflow, sticky cache activity
and cumulative missed-token totals, through both cached and reference APIs:
`TestCacheMissDoesNotLoseHugePositivePromptUsage`,
`TestCacheMissKeepsPaidRateWhenTokenSumExceedsInt64`,
`TestCacheMissRemembersHugePositiveCacheActivity` and
`TestCacheWasteDoesNotWrapPositiveMissTotals`.
Ordinary cache-stat goldens remain unchanged.

### D371

**Failed manual imports clean up only their own incomplete copy.**

Reference: pi v1.5.0 (`f9a26365`),
`packages/coding-agent/src/core/agent-session-runtime.ts` `importFromJsonl`
delegates to Node `copyFileSync` with `COPYFILE_EXCL`. Pier's private-mode
copy uses Go file I/O (D289), which can fail after creating the destination.
On copy/close error it now attempts to remove only that newly created file,
retaining the original error and never removing a preexisting destination.
Successful copies whose later session validation fails remain unchanged.

Reproducer: `TestImportCopyFailureDoesNotLeaveAPartialSession` drives a
rejected directory read through `/import`, with fresh/existing-name controls.
Previously each failure left an empty numbered session file. This is a Go
error-path guarantee, not matching-input Node parity: local Node v26.10.0
accepts this directory input as an empty regular copy rather than throwing.
Go retains its existing import error instead of adopting that acceptance.

### D372

**Renaming the active session reuses its live manager and leaf chain.**

Reference: pi v1.5.0 (`f9a26365`),
`packages/coding-agent/src/modes/interactive/interactive-mode.ts` opens a
second `SessionManager` for the rename. Its synchronous `open` + `appendSessionInfo`
keeps that safe in the reference's single thread. Pier's session writes run on
the UI write queue, so opening a second manager while the active one still has
writes queued would read a stale leaf: the `session_info` entry can then become
the file's leaf while the newest message becomes a side branch. When the path
is the active session, the rename now appends through the active manager,
sharing its leaf chain and write queue. Other sessions keep the opened-manager
path. The visible entry shape and name sanitization are unchanged.

Reproducer: `TestRenamingCurrentSessionKeepsItsLatestLeaf` blocks the session
write queue, queues a message, renames, and reopens the file. Previously the
queued message was missing from the reopened branch and the active manager
still reported the old name. `TestRenamingAnotherSessionStillWrites` covers the
non-active path.

The selector's off-loop current/all-scope loaders capture their directory and
queue inputs on the owner, then drain accepted writes before reading disk.
Without this barrier, a rename's immediate refresh could outrun the queued
save, restore the old name in the list, and stay stale after the save finished.
`TestSessionSelectorRefreshWaitsForQueuedRename` drives the keyboard rename
with a controlled blocked writer and verifies the refreshed name. The UI never
waits on that barrier (upstream's rename/save finishes before its reload).

### D373

**Crash diagnostics cover worker goroutines and unnamed builds.**

Reference: pi v1.4.0 `packages/coding-agent/src/core/crash-log.ts` records an
uncaught exception's message, stack, session file and cwd. The reference runs
one thread, so every failure reaches its single handler. The port has an owner
loop plus off-loop queues, provider goroutines and timers, so three additions
keep a crash diagnosable:

- The owner loop records the recovered panic's stack; before this, `stack` was
  always null because only errors implementing `StackTrace()` supplied one.
- `offloop.Queue` reports a worker panic (with the panicking goroutine's stack)
  through a reporter before re-raising it. The panic stays fatal, as an
  uncaught exception is upstream; the report only fills the crash log, which
  otherwise never saw a worker's failure.
- A build without the version ldflags records the VCS revision Go embeds in its
  build info instead of the source default `0.0.0`, and `cmd.Execute` sets
  `GOTRACEBACK=all` so a fatal dump includes the other goroutines. Both change
  diagnostics only.

Tests: `TestAppRunConvertsAPanicIntoAnUncaughtCrash` (recorded stack),
`TestQueueReportsWorkerPanicBeforeDying` and
`TestQueueSurvivesAPanickingReporter` (worker report, fatal panic kept),
`TestCrashRecordIdentifiesTheBuild`.

### D374

**A git-describe build compares against its base tag, not as a semver prerelease.**

Reference: pi v1.4.0 `packages/coding-agent/src/utils/version-check.ts` compares
published package versions. Pier's justfile stamps `git describe --tags
--always --dirty`, so an ahead checkout is `v0.0.44-34-g<hash>`. Semver reads
that suffix as a prerelease of `0.0.44`, ranking the final `v0.0.44` release
newer: the update card appears and `pier update` would reinstall the older tag.
Pier recognizes the `<base>-<distance>-g<hash>[-dirty]` shape and compares the
candidate against `<base>` instead. At an exact tag, Git omits the distance
and emits `<tag>-dirty`; this local dirty marker is also removed before the
comparison, so local edits cannot make the base release look newer. Ordinary
semver, plain tags and the no-tag short-hash fallback keep their comparison.

Tests: `TestGitDescribeBuildIsNotOlderThanItsBaseTag`,
`TestDirtyTaggedBuildDoesNotOfferItsOwnRelease` (v1.5.0 `f9a26365`).

### D375

**A render walk retains its admitted child-line cache across reentrant invalidation.**

Reference: pi v1.5.0 (`f9a26365`) `packages/tui/src/tui.ts` renders child
components synchronously. Pier reuses unchanged children (D229) and defers
large Markdown (D204). When that bounded queue rejects a streaming thinking
render, its synchronous retry callback marks the chat dirty. This clears the
chat's cache while its Render walk is still running; a following unchanged
row then indexed the cleared cache and panicked. Container already snapshots
child identities against reentrant changes. It now also retains the admitted
cached-line slice for that frame, so invalidation affects the next cache
without invalidating reads already selected by the current walk. This adds
no cache, worker, copy or synchronization.

Reproducer: `TestStreamingMarkdownBackpressureKeepsCachedFollowingRows` uses
the real App queue with four occupied slots, streams thinking across 64KiB,
and renders a cached status row below it. Previously it panicked with
`index out of range [1] with length 0` at Container.Render. The previous
complete thinking frame and following row now remain visible under pressure.
`TestContainerKeepsCachedRowsWhenChildRequestsRetry` also pins the Container
contract directly with a rejecting Markdown backend and cached following row.

This is also the root cause of the crash record `index out of range [364] with
length 0` (2026-11-04, session
`--home-dat-repos-web--/2026-11-03T21-56-29-871Z_...jsonl`), which predated panic
stack capture and could not be matched at the time. Restoring the pre-fix read
(`c.cacheChildren[i]` instead of the frame's snapshot) reproduces that exact
message at that exact index, and
`TestContainerKeepsCachedRowsDeepInALongTranscript` keeps the 364-row shape as a
regression: a long transcript puts the cached following row at index 364, and a
rejected Markdown retry in the row above it must not lose the frame. The one-off
index is the row position, not a distinct defect.

### D376

**Config-command timeout also bounds inherited output-pipe waits.**

Reference: pi v1.5.0 (`f9a26365`)
`packages/coding-agent/src/core/resolve-config-value.ts` uses
execSync/spawnSync with a 10,000ms timeout. Go's CommandContext killed the
shell but Output kept waiting for EOF from a surviving child, so a timed-out
API-key command could block auth resolution indefinitely. Config commands now
set a minimal nonzero Cmd.WaitDelay only inside the cancellation hook. Wait
joins that hook before examining the delay. This closes inherited pipes after
the failed command is canceled, while normal commands still drain all output
without a time limit. The shell kill behavior and resolved key values stay
unchanged. The timeout policy stays 10s; tests shorten it to exercise a real
FIFO-held child without a slow ordinary test.

Same-input probe (`sleep 11; printf synthetic-value`, 10s timeout) took
11.006s before. Node execSync took 10.0104–10.0137s over three repeats; final
Go took 10.0086–10.0098s, returning failed resolution in every case. Normal
`printf synthetic-value` controls (50 samples per trial) remained correct:
Go baseline medians 1.70–1.92ms, final unloaded medians 1.60–2.18ms (overlapping
spawn-time noise), Node medians 2.96–3.85ms. No normal-output truncation or
extra deadline was introduced.

Reproducers: `TestConfigCommandTimeoutDoesNotWaitForDescendantPipeEOF`,
`TestConfiguredShellTimeoutDoesNotWaitForDescendantPipeEOF`. Both use a
controlled FIFO child and release/join it on failure; the original public-path
test was first observed failing at the real 10s deadline before shortening it.

### D377

**Pier's palette meets measured contrast floors.**

D154's hand-tuned hex values drifted below WCAG AA where text is drawn inside
the signal panels: `muted`/`toolOutput`/`toolDiffContext`/`mdQuote` reached
4.04–4.20:1 on the light fills and 3.53:1 on `userMessageBg` dark, `dim` sat at
1.99–2.98:1, and the pale light fills were only 1.15–1.20:1 from the page. The
result read as washed out in both appearances. `themes/{dark,light}.json` are
now adjusted along their existing hue/saturation, not replaced: normal text and
semantic colors clear 4.5:1 against the page and every panel fill, `dim`,
`mdLinkUrl`, `thinkingOff` and `thinkingMinimal` clear 3:1, and each fill is at
least 1.2:1 from the page so a panel edge stays visible. Light fills keep
mapping to distinct `rgbTo256` indices, pinned by
`TestPierThemeFilledBackgroundsDiffer`.

Upstream derives its palette from okhsl tokens and tests no contrast, so this is
a pier divergence, not parity. The gate is measured rather than stylistic:
`TestBuiltinThemesMeetContrastTargets` computes WCAG relative luminance for both
built-in documents; the regenerated interactive goldens carry the new values.
The amber identity (D219) and D154's structural choices are unchanged.

### D378

**`/tail` starts a new session from the live context.**

Reference: pi v1.5.0 (`f9a26365`). Upstream has no such command: `newSession`
takes only a `setup(sessionManager)` callback that extension code uses to seed
entries, and extension mechanics are out of scope here (D41). Pier adds
`/tail`, which writes a new session holding the same live context while the
compacted prefix stops traveling with the file. This is deliberate, so it does
not claim upstream behavior.

The copied set is exactly the window `ProjectedContextEstimate` reads: the
newest compaction, the branch entries its `firstKeptEntryId` keeps before it
(system messages are not replayed there, matching `walkCompactionWindow`), and
everything after it, including context edits. Entry IDs are preserved so the
compaction's `firstKeptEntryId` stays valid; parents are re-chained through
`setParentID` (and `setFirstKeptEntryID` when the compaction points outside the
window), because a loaded entry marshals its retained JSON line: setting the
struct field alone leaves the written parent pointing at an entry the window
drops, and the kept range stops being reachable from the leaf (M221).
Re-chaining re-roots the window, and a `model_change`/`thinking_level_change`
pair is prepended when the window no longer contains them, so a resume keeps the
current provider, model and effort. The new header records the source as
`parentSession`, and the same write path as a branch fork (`writeForkedSession`)
produces the file. A session without a compaction has no window to cut, so the
whole branch is copied and the context still matches. Sessions that do not
persist are refused with a status instead of silently starting empty.

The projection is the contract, not the byte count: the new session's messages
and token estimate are identical to the source's, verified by
`TestTailSessionKeepsTheLiveContext` (tool pair, context edit, kept system
message), `TestTailSessionKeepsTheLiveContextOnAReopenedSession` (loaded entries
carry their original lines, M221), and
`TestTailSessionWithoutCompactionCopiesTheBranch`. The command path is pinned by
`TestTailCommandStartsFromTheLiveContext` and
`TestTailCommandNeedsAPersistedSession`. Cold history remains readable only
through the source session; the tail session is a new starting point, not a
backup.

### D379

**Summary file lists are capped.**

Reference: pi v1.5.0 (`f9a26365`) `core/compaction/utils.ts`
(`formatFileOperations`) writes every tracked path into the summary, and
`core/compaction/compaction.ts` (`extractFileOperations`) seeds the next
compaction with the previous one's `details`, so the lists only grow. A real
session reached 2,688 paths: 123 KB of a 149 KB summary (83%, about 31K tokens)
on every request until the next compaction, including build-cache artifacts and
duplicate spellings of the same path.

Pier caps each list at `maxSummaryFileListEntries` (100) paths, keeps the most
recently touched ones, sorts them for stable output, and appends `+N more`
inside a block that lost paths; a block whose list fits carries no marker, so a
complete read list beside a capped modified list no longer says `+0 more`. `FileOperations.Order` records the last touch of every path so
the window outranks the inherited list; inherited entries keep the order of the
previous, already-sorted details. A caller that builds the exported
`FileOperations` sets without the mark helpers has no recency to rank, so the
remaining slots take the sorted paths and the omitted count stays exact. The cap
applies to the prose summary and to the persisted `details`, which is what the
next compaction inherits, so growth stops instead of being capped only in the
text. Lists at or under the cap are byte-identical to upstream, and the file-ops
parity fixture keeps exercising `ComputeFileLists`/`FormatFileOperations`
unchanged.

Measured on the real 2,688-path session: the inherited details alone were 1,386
read plus 1,397 modified paths (127,540 bytes); the cap renders 100 plus 100 with
the markers in 6,631 bytes, about 95% less per request until the next
compaction. Paths are still verbatim (no cleaning or existence check), so the
upstream label is preserved.

Tests: `TestSummaryFileListsCapToTheMostRecentPaths`,
`TestSummaryFileListsPreferTheCurrentWindow`,
`TestSummaryFileListsSmallInputMatchesUpstreamFormatting`,
`TestSummaryFileListsReportOmittedCounts`,
`TestSummaryFileListsAtTheCapMatchUpstream` (no marker at exactly the cap), and
`TestCompactSummaryCapsTheFileLists` (summary marker plus capped details).

### D380

**Skill frontmatter parses a YAML subset, including block scalars.**

Reference: pi v1.5.0 (`f9a26365`) `utils/frontmatter.ts` parses frontmatter with
the `yaml` package. Pier parses the subset the Agent Skills spec's frontmatter
uses: flat `key: value` pairs, quoted and plain scalars with the common boolean,
numeric and null values, a plain scalar continued on more-indented lines, and
literal (`|`) and folded (`>`) block scalars with either chomping indicator
(`-`, `+`) and an indentation digit. A continuation follows yaml's folding: one
line break becomes a space, N blank lines become N newlines, an inline comment
is not content, and a more-indented dash line continues the scalar (a key that
already has an inline value cannot open a nested sequence); a less-indented or
mapping-looking line ends it. Block scalars are loaded from the same lines the
reference passes to the parser, so the frontmatter's closing delimiter drops its
own final newline before chomping; that one-line difference is what makes `|+`
with a single trailing blank line render as `"a\n"` in both. 152 generated cases
(`coding/testdata/frontmatter-block`) match the package for value text, string
typing and body.

Remaining differences, both outside the Agent Skills spec:

- Nested mappings and sequences are not parsed; a nested key is skipped rather
  than stored as an object.
- Invalid YAML is reported differently: the `skills/invalid-yaml` fixture warns
  "description is required" where the reference prints the parser's "Flow
  sequence in block collection..." message. Values pier cannot parse never
  reach the prompt, so the warning is the actionable part.

A differential over whole skill trees confirms the subset holds where it
matters: block and plain descriptions, quoted values, `name: true` and `name: ~`
(which fall back to the directory name because the loader only accepts string
values), `disable-model-invocation` in both boolean and quoted form, a nested
mapping, a missing description and a numeric description. Both sides load the
same eight titles with the same descriptions and flags, and report the same two
`description is required` diagnostics (the missing and the numeric case), so the
typed values the parser distinguishes never change which skills reach the
prompt.

Every upstream skill fixture now matches, including `skills/multiline-description`
(the block-scalar case that motivated this row) and each fixture's diagnostic
wording.

Tests: `TestParseFrontmatterBlockScalars`,
`TestParseFrontmatterBlockScalarKeepsStringTypes`,
`TestLoadSkillWithBlockScalarDescription`,
`TestParseFrontmatterBlockScalarsMatchUpstream`, and
`TestFrontmatterFoldsAPlainScalarContinuation`.

### D381

**CLI diagnostic color follows the pinned chalk's supports-color decision.**

Reference: pi v1.5.0 (`f9a26365`) prints parse and runtime diagnostics with
`chalk.red`/`chalk.yellow` (`cli/args.ts`, `main.ts`,
`core/agent-session-services.ts`), so terminal detection decides whether the
line carries ANSI codes. Pier colored them unconditionally: a redirected stderr,
a `TERM=dumb` shell and an unnamed CI all received `[31m`. `coding/clicolor.go`
ports the boolean answer of the bundled supports-color: stdout's terminal state,
`FORCE_COLOR` (empty, `true` and a numeric level force on; `0` and `false` force
off), `TERM=dumb`, the platform branch, the known CI providers, `TERM_PROGRAM`,
`TERM` patterns and `COLORTERM`. Detection reads stdout, not stderr, matching
chalk: a colored error still appears when only stderr is redirected.

The color close codes match chalk too: a foreground color ends with
`\x1b[39m` and intensity with `\x1b[22m`, not a full `\x1b[0m` reset, so a pty
run of `--mode nope`, `--thinking nope` or `auth check --bogus` is
byte-identical to the reference. The `auth` subcommands print their failures
through the same helpers, so their errors and the dim "Use ..." hint color with
the terminal instead of never coloring.

The pinned supports-color does not read `NO_COLOR`, so neither does the port: a
controlled pty run of the reference with `NO_COLOR=1` still colors, unlike
modern chalk.

Tests: `TestResolveCLIColorsMatchesTheReference` (every case observed on the
reference binary), `TestDiagnosticColorFollowsColorSupport` (redirected,
forced, forced off, dumb) and `TestFormatCLIDiagnosticDropsColorWhenDisabled`.

### D382

**A fresh session's agent differs in what it holds: tools, model placeholder and
compaction order.**

Reference: pi v1.5.0 (`f9a26365`) builds the coding agent with `tools: []`
(`core/sdk.ts`) and installs the loadout inside the per-prompt preparation
(`core/agent-session.ts` sets `agent.state.tools`), so an untouched session has
no messages: RPC `get_state` reports `messageCount: 0` and `get_messages`
returns `[]`. Pier passes the configured tools into the agent's initial state
(`coding/agent_session.go`), which makes `ai.CreateInitialSystemMessage` install
the leading `{role: "system", content: "", toolsAdded: [...]}` message at
construction. Until a turn runs, RPC therefore reports `messageCount: 1` and
`get_messages` returns that declaration (with the schemas of every enabled
tool), while the reference reports none.

The port keeps the early install because `GetActiveToolNames` (used by
`/tools` and by the session round-trip) must answer before any prompt, and
because non-prompt loops (goal reminders, injected bash messages, compaction
retries) rely on the agent already holding the executable set. Moving the
install into the prompt path would need the active names sourced from the tool
registry and was not worth the regression risk in the UI and loop paths. The
difference is limited to an untouched session: once a turn runs, both carry a
declaration message ahead of the prompt-section message, and the request bytes
converge. Verified against pi-written sessions: the reference's interactive
sessions persist the same shape (declaration entry first, then `model_change`
and `thinking_level_change`, then the section message carrying only the delta
of tools registered later), while a print-mode reference run folds everything
into one section message. Pier matches the interactive shape, so the extra entry
is the same one the reference writes whenever a session is created in the TUI.

The model placeholder is the second half of the difference: the reference's
session always carries a placeholder model (`id: "unknown"`,
`provider: "unknown"`) and `get_state` sends it; pier's `HasModel` treats that
placeholder as absent, so `get_state` omits the optional `model` field
(documented in [Stdio RPC](ARCHITECTURE.md#stdio-rpc)) and `compact` fails with
"No model selected" where the reference prepares the compaction first and
reports "Nothing to compact (session too small)" on an empty session. The
reference's own "No model selected" throw (`core/agent-session.ts`) needs
`session.model` to be `undefined`, which the placeholder makes unreachable.

Reproducer: `printf '%s\n' '{"type":"get_state","id":"1"}'
'{"type":"get_messages","id":"2"}' | pier --offline --mode rpc --no-mcp
--no-session` reports `messageCount: 1` and one system message, where the
reference reports `0` and `[]`; the same run with
`{"type":"compact","id":"3"}` (stdin kept open, since closing it cancels the
worker per D235) reports "No model selected", where the reference emits
`compaction_start`, `compaction_end` with "Compaction failed: Nothing to compact
(session too small)" and the same error on the response.

Test: `TestRPCFreshSessionHoldsTheToolDeclaration` pins the in-process shape
with the coding tools: `messageCount: 1`, no `model` field, the single empty
system declaration, and "No model selected" from `compact`.

### D383

**Print and JSON mode emit each streaming event with the state it had when it
was produced.**

Reference: pi v1.5.0 (`f9a26365`) serializes the same shared assistant partial
for `message_start` and every `message_update` (D285 describes the same live
helper). Because later deltas mutate that object before the bytes are written,
the reference's stream shows later state in earlier events: against a local
openai-completions endpoint whose usage arrives in the final chunk, its
`message_start` already carried the first text block and every `message_update`
carried the final usage (12 in / 4 out) while its text deltas were still
streaming. Pier snapshots the partial on the producing goroutine
(`AssistantMessageEventStream.Push`), so `message_start` carries an empty
assistant message and usage ramps per delta, reaching the same values at
`text_end`.

The frames, deltas, `message_end`, `turn_end`, `agent_end` and the persisted
assistant entry are identical; only the intermediate events differ. Mirroring
the reference would mean holding the response until its late fields are known,
which costs the streaming latency D285 exists to protect, so the snapshotted
stream stays. Compared on 2026-11-06 against the installed 1.5.0 over the same
local endpoint: request key order, streamed deltas, `message_end` usage/cost,
`stopReason`/`rawStopReason` and the session's assistant entry all match.

Tests: `TestAssistantStreamSnapshotDoesNotChangeLiveNext` pins the Push-time
snapshot (an empty start partial with zero usage while the live helper has
moved on), and `TestAssistantStreamForwardingPreservesProducerSnapshot` keeps
it across a forwarding stream.

### D384

**An MCP provider token that cannot be resolved is reported, not silently
omitted.**

Reference: pi v1.5.0 (`f9a26365`) wires `auth: { provider }` to
`modelRegistry.getApiKeyForProvider` (`extensions/mcp/index.ts`), which wraps
`runtime.getAuth(provider)` in a `try`/`catch` returning `undefined`
(`core/model-registry.ts`). A provider whose key cannot be resolved therefore
contributes no `Authorization` header, and the server's 401 is what the user
sees. Pier's `providerTokenForMCP` (`cmd/main.go`) returns the resolution error
instead, so the MCP request fails with the cause: `API key auth failed for
provider <id>: Failed to resolve API key for provider "<id>" from shell command:
...` or the missing environment variable.

The port keeps the error because a silent 401 sends the user looking at the MCP
server when the credential template was the problem; the failure is the same
either way (that server's tools are unavailable for the run). Unknown providers
and a missing runtime still return an empty token without an error, matching the
reference's `undefined`.

Test: `TestProviderTokenForMCP` covers four boundaries: resolvable key, unknown
provider, no runtime and unresolvable key. The reference side was read from the
pinned source; the equivalent template failure was not driven through its MCP
path.

### D385

**A goal's user follow-ups wait for its final answer.**

Reference: pinned pi v1.5.0 has no goal; pier's goal is the ported extension
described under D223. That extension yields to queued user input: its
`agent_before_settle` dispatch passes `HasPendingMessages` to the state machine,
which then starts no new round, so a follow-up is delivered between or after
goal rounds or starts its own run. A user who presses Alt+Enter during a goal
therefore mixes their message into the goal's stream before the goal has
finished.

Pier keeps the run's user follow-ups queued until the goal is done and the agent
has answered it, then delivers them as their own run:

- `agent.AgentOptions.DeferFollowUp` lets the caller hold individual queued
  follow-ups. The stop boundary and `Agent.Continue` drain the queue through
  `pendingMessageQueue.drainDeferring`, which skips held messages, keeps their
  order, and still returns the rest (goal rounds are custom messages, so they
  pass while user messages wait). `HasDeliverableMessages` keeps the post-run
  continuation from treating an all-held queue as work.
- `AgentSession` installs the predicate: a user message is held while the
  current run was entered with an active goal (`goalHeldThisRun`, latched by any
  agent event while the goal pursues, so a goal created mid-run counts) and the
  goal is still pursuing. Goal rounds continue as before (one run each under
  D223's delivery model).
- When the goal stops pursuing (complete, blocked, paused, cleared or capped),
  the session releases the held messages after that run's final answer:
  `releaseGoalHeldFollowUps` drains them and starts them as a new run through
  the session run pipeline, so the run emits `agent_settled` and keeps retry and
  compaction handling. On a host with a work slot it is queued there; without
  one it waits for the run in flight to settle before starting (starting from
  the agent-end callback would be rejected as already processing). Both paths
  check the disposed flag: a release queued during shutdown must not start a run
  on a closed session. `Dispose` sets the flag before its abort and cleanup
  steps, so a release the host runs while they are in progress is skipped too.
  The flag lives under the prompt-state lock that also installs a run, so a
  release racing `Dispose` either sees it or starts a run the abort reaches.
  An aborted run releases nothing; interactive's Esc
  restore owns that queue.
- The release keeps the queue's own granularity. `Agent.ReleaseFollowUpMessages`
  drains by mode and ignores `DeferFollowUp`, because the release runs only once
  the reason for holding is gone. In the default one-at-a-time mode the released
  run carries the first held follow-up, and that run's own stop boundary delivers
  the rest one turn at a time; `all` still delivers the whole queue in one turn.
  Before this, the release took every held message and one request answered all
  of them, so several Alt+Enter presses were answered together.
- The deferring drain clears the slots it empties, so a delivered message is not
  retained by the queue's backing array.

Tests: `TestDrainDeferringSkipsHeldMessages`, `TestDeferredFollowUpSurvivesTheRun`
and `TestDrainDeferringClearsConsumedSlots` (queue deferral, continuation, slot
clearing); `TestGoalHoldsFollowUpsUntilItsFinalAnswer` (two goal rounds complete
without the follow-up, a third run carries it only afterwards),
`TestGoalReleasedFollowUpsRunWithoutAHost` and
`TestGoalReleaseSkipsDisposedSession`,
`TestGoalReleaseDuringDisposeCleanupSkipsTheRun`,
`TestGoalReleaseRacingDisposeLeavesNoUnabortableRun`; `TestGoalReleasedFollowUpsAreDeliveredOneAtATime`
(three held follow-ups each get their own request, in queue order),
`TestQueuedFollowUpsAreDeliveredOneAtATimeWithoutAGoal` (the control, with a
handshake instead of sleeps) and `TestQueuedFollowUpsFollowTheAllMode` (the mode
still batches).

### D386

**HTML export substitutes template placeholders literally.**

Reference: pi v1.5.0 `packages/coding-agent/src/core/export-html/index.ts`
builds the document with `template.replace("{{HIGHLIGHT_JS}}", hljsJs)` and
friends. `String.replace` with a string pattern expands `$` replacements in the
*replacement* text, and the pinned bundles contain them: the highlight bundle's
CSS-selector character class includes `$&`, and `template.js` writes the footer
cost as `$${totalCost.toFixed(3)}`. The reference's own export therefore embeds
the literal text `{{HIGHLIGHT_JS}}` inside its highlighter (in place of `$&`) and
exports a cost line reading `${totalCost.toFixed(3)}`, which is a
`ReferenceError` for the undefined identifier `totalCost` when the document
renders.

Pier substitutes with `strings.Replace`, so the injected bytes are exactly the
bundled bytes: the `$&` selector survives, no placeholder text remains in the
document, and the literal `$${totalCost…}` is preserved for the footer renderer.
The exported HTML is still self-contained; it differs from the reference's
corrupted output only where the reference lost bytes.

Test: `TestExportSessionToHTML` asserts the document contains no
`{{HIGHLIGHT_JS}}` and keeps both `$&` and `$${totalCost.toFixed(3)}` byte for
byte.

### D387

**The trust store round-trips every value and sorts keys like JavaScript.**

Reference: pi v1.5.0 `core/trust-manager.ts` `writeTrustFile` copies entries
whose value is `true`, `false` or `null`, then serializes
`Object.keys(data).sort()` order. Pier dropped `null` members on every write and
sorted by Go byte comparison rather than UTF-16 code-unit order.

A `null` member is the "Trust parent folder" option's tombstone for the project
path (`setMany` clears the key when the decision is null). Both implementations
read `null` as no decision, so a dropped tombstone does not change which
decision wins; the defect is a persistence round-trip one. A store written by
pi (or by an earlier pier) loses those entries on the next unrelated decision,
and keys holding astral characters are re-serialized in a different order than
the reference, so `trust.json` bytes drift from the reference for the same
logical store. Astral ordering cannot change which entry resolves: rows that
differ only in path spelling separate at ASCII segments.

Pier keeps `null` members and sorts with `compareUTF16`.

Test: `TestProjectTrustStoreWriteMatchesReference` pins the exact bytes against
the reference's own output for the same store.

### D388

**Persisted JSON writers keep `JSON.parse` key order.**

Reference: pi v1.5.0 `settings-manager.ts` `persistScopedSettings`,
`extensions/mcp/config.ts` `editMcpServers` and `core/models-store.ts`
`FileModelsStore` all read the file, mutate the parsed object and
`JSON.stringify` it. Because the parsed value is an ordinary object, JavaScript's
own property enumeration applies: array-index keys (`"0"`, `"1"`, `"2"`,
`"10"`, but not `"01"`, `"-1"` or `"4294967295"`) come first in numeric order,
then the remaining keys keep insertion order.

Pier emitted pure file order for `settings.json`, `mcp.json` and
`models-store.json`, so a hand-written file with numeric keys was rewritten in a
different order than the reference produces for the same edit. The order is
stable and both sides preserve the other keys, so this is a byte-parity defect
rather than a data one; it also affected the read order pier reported for
`models-store.json` providers.

All three writers route their key list through the existing
`jsnum.ObjectKeyOrder` helper.

Test: `TestPersistedJSONWritersUseJavaScriptKeyOrder` pins the exact bytes for
each file against the reference's own output (`"1"`, `"2"`, `"10"` before the
ordinary keys, `"01"`/`"4294967295"` staying in place) and failed on all three
writers before the fix.

### D389

**`CanonicalizePath` returns an absolute path like `realpathSync`.**

Reference: pi v1.5.0 `utils/paths.ts` `canonicalizePath` is `fs.realpathSync`,
which resolves a relative argument against `process.cwd()` and therefore always
returns an absolute path. Pier used `filepath.EvalSymlinks`, which resolves
symlinks but keeps a relative input relative, so the same directory produced two
comparison keys: `CanonicalizePath("sub")` was `sub` where the reference gives
`/work/sub`, and `PathsEqual` therefore treated one location as two.

The helper resolves through `filepath.Abs` before `EvalSymlinks`, so a
relative input yields the absolute physical path and a failed resolution still
falls back to the raw path as before. Every current caller passes an absolute or
already-resolved path (boot cwd, session cwd, a `ResolvePath` result), so this
was a latent contract mismatch rather than a reachable behavioral difference.

Test: `TestCanonicalizePathMatchesRealpathOnRelativeInput` pins the absolute
result for `""`, `"."`, `".."`, `"sub"`, `"./sub"` and `"sub/"`, checks that two
spellings of one directory compare equal, and keeps an already absolute path
unchanged as the control.

### D390

**`auth check` sees `models.json` providers, like the reference.**

Reference: pi v1.5.0 `cli/auth-check.ts` `createAuthCheckModelRuntime` calls
`ModelRuntime.create` with only `credentials`, `modelsStore` and
`allowModelNetwork`, so the runtime loads the default `models.json` and a
provider declared there is found by `checkProviderAuth`. Pier's auth-check
runtime passed `DisableModelsJSON: true` (added with the `pi auth` subcommands),
so `pi auth check --provider <models.json provider>` reported
`provider_not_found` with exit 1 while `pi auth print-api-key` for the same
provider resolved its literal, `$ENV` or `!command` key: the two subcommands
disagreed about which providers exist. `auth check --model <provider>/<id>` for
such a provider also failed with `invalid_state` and exit 2.

Pier builds the check runtime the way the reference does. The initial
catalog refresh stays off (`RefreshOnCreate: false`), matching
`refreshOnCreate: false`, so the check neither touches the network nor merges a
`models-store.json` overlay the reference would not have.

Test: `TestAuthCheckSeesModelsJSONProviders` covers a literal key, an `$ENV` key,
a provider without a key (`credentials_not_configured`, exit 1) and the
`--model` form; all four failed with `provider_not_found` before the fix. A
rebuild was also compared against the reference binary: eight `auth check` /
`print-api-key` cases now match on stdout and exit code.

### D391

**Spawned test children inherit the isolated agent directory.**

Not a reference divergence but a port-testing invariant recorded here because it
outlived a CI-shaped failure. `cmd`'s child-process tests spawn this binary as a
test helper to check exit codes, color decisions and headless startup. Three
sites built `command.Env` from scratch (a clean environment keeps the
developer's `CI`, `NO_COLOR` and `TERM` out of the color decision), which also
dropped `PI_CODING_AGENT_DIR`: the child then resolved the developer's real
`~/.pi/agent` instead of the temporary directory `isolatedAgentDir` sets.

The session-resolution case scans that directory. On the developer's host it
held 445 MB and 57 session files, so the child took ~15 s alone and was killed
at the 30 s `childProcessTimeout` under `go test -race ./...`, which reported
`exit = -1 (signal: killed)`. That violates the AGENTS.md rule that tests use
temporary agent state and never the real agent directory, and it made the gate
load-dependent.

`childAgentEnv` in `cmd/helpers_test.go` is the single environment builder for
those children: it passes `PI_CODING_AGENT_DIR` and `HOME` and appends the
case-specific entries. The session-resolution child dropped from ~15 s to 0.08
s.

Test: `TestChildProcessesUseTheIsolatedAgentDir` spawns the helper through that
builder and asserts the child's `GetAgentDir()` is the isolated directory; it
failed with `/home/dat/.pi/agent` at both sites before the change.

### D392

**The session directory honors the environment variable and the setting.**

Reference: pi v1.5.0 `main.ts` resolves the session directory as
`--session-dir` (`normalizePath`) ?? `$PI_CODING_AGENT_SESSION_DIR`
(`expandTildePath`) ?? `settingsManager.getSessionDir()`, and passes the result
to `createSessionManager`, so the resume picker, `--continue`, `--session-id`
creation and a fresh run all use it. Pier read only `--session-dir`: a run with
`PI_CODING_AGENT_SESSION_DIR` or the `sessionDir` setting configured wrote its
session into the default per-cwd agent directory instead, and `-c`/`-r` searched
there.

`resolveSessionDirectory` in `cmd/main.go` applies the reference's
precedence and expansion, and both the fresh and resume paths take the directory
from it. An unset configuration still yields the empty string, which keeps the
per-cwd default under the agent directory.

Tests: `TestResolveSessionDirectoryMatchesTheReferencePrecedence` (setting only,
environment over setting, flag over both, tilde expansion, unconfigured),
`TestResumeSessionIDUsesTheConfiguredSessionDir` and
`TestFreshSessionUsesTheConfiguredSessionDir`. The resume test failed against
the previous wiring, which created the session under
`~/.pi/agent/sessions/--<cwd>--`. A rebuilt binary was also compared with the
reference: a first run and `-c` land in the configured directory for both the
environment variable and the setting, and `-c` reports the same continued
session.

### D394

**An unset `defaultTools` layer keeps the inherited list.**

Reference: pi v1.5.0 `core/settings-manager.ts` `mergeDefaultTools` returns
`base` as its first check (`if (overrides === undefined) return base;`), so a
project settings file that does not mention `defaultTools` leaves the global
selection alone. Pier returned nil for that case while its merge caller assigned
the result only when non-nil, so a global `defaultTools` was dropped as soon as
the project layer set anything.

Reproduced through the settings files: global `"defaultTools": ["read","bash"]`
with a project `{"defaultTools": ["+grep"]}` gives the reference
`read, bash, grep` in the system prompt's tools section; pier exposed only the
built-in defaults, so the project's `+grep` added nothing. `mergeDefaultTools`
returns `base` before the modifier check, matching the reference.

Test: `TestMergeDefaultToolsKeepsTheBaseWhenTheOverrideIsUnset` covers base kept,
empty base kept as empty, both unset, modifier appends, plain replacement and a
nil base; the first case failed before the change. Verified after the fix with a
rebuilt binary: the same project now exposes `read, bash, grep` as the reference
does (pier additionally lists its own `set_goal`, D223).

### D395

**Session statistics tolerate an assistant message without a complete usage.**

Reference: pi v1.5.0 `core/agent-session.ts` `getSessionStats` calls
`addUsageToTotals(usageTotals, assistantMsg.usage)` for every assistant message,
and `core/usage-totals.ts` `addUsageToTotals` dereferences `usage.input`,
`usage.output`, `usage.cacheRead`, `usage.cacheWrite` and `usage.cost.total`
without a guard. A persisted assistant message whose usage is absent, `null` or
partially populated therefore makes the whole call throw: over RPC,
`get_session_stats` answers `success: false` with
`Cannot read properties of undefined (reading 'input')` (`null` gives the
`null` wording, and a usage without `cost` gives `(reading 'total')`).

Pier decodes usage into a value type during projection, so those three shapes
read as zeros and `get_session_stats` returns the counts, an empty token total
and the context usage. Every message either side writes carries a complete usage
record (verified on a persisted fake-provider session), so this only reaches the
boundary through a hand-edited or foreign session file. The port keeps the
tolerant read on purpose: a damaged transcript still reports how many messages it
holds, and an RPC surface that fails whole is a worse outcome than one reporting
zeros for the unreadable part.

Test: `TestSessionStatsToleratesAnIncompleteAssistantUsage` covers the absent,
`null` and partial-usage shapes (one assistant message, input tokens 0/0/5).

### D396

**MCP tool frames preview results like the reference.**

Reference: pi v1.5.0 (f9a26365) `extensions/mcp/tools.ts`
`createMcpToolRenderers` renders a call through
`core/tools/render-utils.ts` `formatToolCallWithArgs` (collapsed: the
`server/tool` label plus `key=value` pairs cut to 100 characters; expanded: one
`key: value` line per argument) and a result through
`modes/interactive/components/visual-truncate.ts` `VisualLinePreview`
(`OUTPUT_PREVIEW_LINES = 5`, `keep: "start"`, `... (N more lines, ctrl+o to
expand)`, plus `Full output: <path>` while collapsed).

Pier's `agent.AgentTool` carries no renderers, so MCP calls fell back to
`ToolExecutionComponent.formatToolExecution`: the arguments as pretty-printed
JSON and every result line. A call with a handful of arguments spanned a dozen
rows, and a result with one long minified JSON line wrapped across the whole
screen. `coding/interactive/toolrenderer_mcp.go` ports both halves, and the
app's session adapter resolves them for an `mcp__` tool from its registered
`server/tool` label.

The key order follows `Object.entries` (array-index names first, then file
order), and each value is the parsed value re-serialized the way the reference's
`JSON.stringify` does it. The pairs are not cut, so the header is the
reference's collapsed pairs uncut (D397).

Tests: `TestMcpToolCallShowsEveryArgument` (pairs, value serialization,
`Object.entries` order against the reference's own output, uncut) and
`TestMcpToolResultFramesLimitVisualLines` (5 wrapped lines with the hint, one
long line bounded, expanded shows everything, and the saved full-output path)
and `TestMcpToolFramesReachTheTranscript` (the app's adapter resolves the
renderers from the tool label).

### D397

**An MCP call frame shows every argument, uncut, and never reflows when it expands.**

Reference: pi v1.5.0 (f9a26365) `extensions/mcp/tools.ts`
`createMcpToolRenderers` renders the call through
`core/tools/render-utils.ts` `formatToolCallWithArgs(label, args, theme,
context.expanded)`: collapsed, the label and its `key=value` pairs cut to 100
units on one line; expanded, the label plus one indented `key: value` line per
argument and no pairs line at all.

Pier renders the reference's collapsed pair line uncut, in both states: the
label, then every `key=value` pair in `Object.entries` order, wrapped by the text
component. A cut argument, an MCP call's query above all, could not be read at
any frame size, and the reference's reflow also moved the row under the pointer,
because a click anywhere in the frame toggles expansion (`createResultRegion`,
`modes/interactive/components/tool-execution.ts`). Showing the pairs whole is how
`formatShellCall` (`core/tools/renderers/bash.ts`) shows a command, and the
frame's expanded state changes only the result body.
`TestMcpToolCallShowsEveryArgument` pins the header,
`TestMcpToolRenderUpstreamParity` compares every other row of an expanded frame
with the reference's output (its header rows are skipped, its body must match),
and `TestMcpCallFrameUsesTheServerToolLabelFromARegisteredTool` covers the label.

The result half differs too, and reads like a shell call's preview: the
`... (N earlier lines, ctrl+o to expand)` hint leads the preview, right under the
arguments, and the preview keeps the last five rows. The reference puts the hint
below a preview of the first five rows (`VisualLinePreview` with `keep: "start"`),
so a long frame buried the hint and the hint then described rows above the ones
it sat under. Expanding drops the hint and shows every row, so the preview keeps
its text and order (`TestMcpResultExpansionKeepsThePreviewInPlace`,
`TestMcpResultPreviewHintCountsVisualLines`,
`TestMcpToolHintTruncatesToTheFrameWidth`).

This row also records a bug the first version of the port had. The collapsed
preview measured visual lines at a fixed 80 columns while the expanded body
wrapped at the real width, so on a wide terminal a row broken in the collapsed
view stayed whole in the expanded one, and the hint's count was wrong. Both
states now wrap once at the width `Render` receives, matching upstream's
`VisualLinePreview` and `Text` pair (`TestMcpResultPreviewWrapsAtTheRenderWidth`,
`TestMcpResultPreviewHintCountsVisualLines`).


### D398

**A paragraph whose second character opens display math stays whole.**

Reference: pi v1.5.0 (f9a26365) `packages/tui/src/components/markdown.ts`
registers the `latexBlock` extension with the start hook
`/(?:^|\n) {0,3}(?:\$\$|\\\[)/`. marked 18.0.11 `Lexer.blockTokens` runs that
hook on `src.slice(1)` to clip the top-level paragraph before an extension
start, then joins the next paragraph back with `"\n"` when the extension
declines (`lastParagraphClipped`). Because the hook's `^` matches the start of
the sliced source, a paragraph whose second character (after up to three
spaces) begins `$$` or `\[` is clipped after its first character. Upstream
renders `a $$ b` as the lines `a`, a blank line and `$$ b`, and `x$$ y` as `x`
and `$$ y`.

Pier ports the line-start case. A `$$` or `\[` line ends a paragraph only when
the LaTeX tokenizer takes it, so `text\n$$ plain` stays one paragraph as it
does upstream. Pier does not split a paragraph at its second character, so the
sentence renders as written.

The same flag has a document-wide side effect that pier does not port either.
The hook finds any later opener, so `lastParagraphClipped` is set for every
paragraph before a display-math line. Two paragraphs that marked would emit
separately are then joined: `a\nb c\n-|-` is the paragraphs `a` and `b c\n-|-`,
but with `\n\n$$x$$` appended upstream lexes one paragraph. Porting it would
make every earlier paragraph depend on the rest of the source, which the
markdown component's windowed re-lex (`tui/markdown.go`) relies on not
happening.

Test: `TestMarkdownKeepsAParagraphWhoseSecondCharacterOpensMath`.

### D399

**Han, kana and Southeast Asian runs stay one word.**

Reference: pi v1.5.0 (f9a26365) `packages/tui/src/utils.ts` segments words
with `Intl.Segmenter`. That is ICU's word break iterator (Node 26, ICU 78.3,
Unicode 17), the UAX #29 rules as tailored by ICU's `word.txt`. Pier implements
those rules over a table that `scripts/gen_wordbreak.py` generates from the
Unicode 17 UCD. With Han, kana and Complex_Context scripts left out, its
segments and `isWordLike` match `Intl.Segmenter` on 55,000 random strings drawn
from every Word_Break class. Word navigation then matches at every grapheme
boundary.

ICU also hands runs of Han and kana, and of Thai, Lao, Khmer and Myanmar, to
dictionary break engines, which split them into words (`日本語` `の` `テキスト`).
Pier keeps the run that the rules' `$KanaKanji` chain, or the ALetter rules for
Complex_Context text, produce as one word. Matching the engines would mean
shipping ICU's dictionaries. Ctrl+arrow therefore skips a whole such run.

Test: `TestWordSegmentsKeepDictionaryRunsWhole`.

### D400

**A fractional read offset still reports an oversized first line.**

Reference: pi v1.5.0 (f9a26365) `packages/coding-agent/src/core/tools/read.ts`
sizes the oversized first line with `allLines[startLine]`. The schema accepts
any number, and a fractional `offset` such as `2.5` makes `startLine` fractional,
so the lookup is `undefined` and `Buffer.byteLength` throws a `TypeError` that
the model sees as the tool result. Pier sizes the line it actually sliced
(`slice` truncates the index) and returns the usual `sed -n` hint, which the
model can act on. Every other fractional-offset result matches upstream.

Test: `TestReadToolFractionalOffsetReportsOversizedLine`.

### D401

**Vertex Gemini 2.5 Flash-Lite uses the Flash-Lite thinking budgets.**

Reference: pi v1.5.0 (f9a26365) `packages/ai/src/api/google-vertex.ts`
`getGoogleBudget` has no `2.5-flash-lite` branch, so Flash-Lite matches the
`2.5-flash` table and minimal reasoning sends a 128-token budget, below the
512-token minimum Google documents for Flash-Lite. The same function in
`google-generative-ai.ts` has the Flash-Lite branch and sends 512. Pier uses
that one table for both APIs, so Vertex Flash-Lite also sends 512. The other
levels and models send the same budgets as upstream.

Test: `TestVertexFlashLiteMinimalBudgetUsesFlashLiteTable`.

### D402

**The working indicator shows elapsed time and tokens, and the transcript notes what a run used.**

Reference: pi v1.5.0 (f9a26365)
`packages/coding-agent/src/modes/interactive/components/status-indicator.ts`
shows only the working message, and an agent run ends without a transcript
line. Pier is a project choice here: the working period runs from the first
`agent_start` until `agent_settled`, so the agent runs a retry, a compaction
continuation or a queued follow-up starts inside it count as one period. An
active armed goal also keeps it open: an `agent_settled` whose goal is still
pursued (and not aborted) waits for the goal's next round, so a goal's rounds
are one period with one notice; if a user prompt arrives instead, the waiting
period closes at that settle before the prompt starts its own. The follow-ups
that goal held (D385) belong to the same period: the settle that releases them
reports the run still to come (`SessionEvent.FollowUpsPending`), so the
released run's time and tokens are added to the agent's until everything
finishes, with one notice at the end. Because that run opens with the
follow-up's own user message, the settle also marks the period as continuing,
and that one message starts no new period; an actual prompt still closes a
waiting period at its settle. The
working indicator appends the time since in whole seconds (`Working (1m 5s)`),
across every working indicator the period shows, and ticks once a second even
when a custom indicator hides the spinner frames. Once the provider reports usage it
adds the run's tokens in and out in the footer's token format
(`Working (1m 5s · ↑48k ↓3.2k)`): finished assistant messages plus the
streaming one's usage so far (never lower than that message already showed),
where in counts every prompt token processed
(input, cache reads and cache writes), so a multi-turn run counts its context
once per turn. At `agent_settled` the transcript adds a dim
`14:32 · 1m 23s · ↑48k ↓3.2k · CH89.4%` line (D416),
with tenths under a minute as the bash tool's `Took` label has. The line is display-only: it is not written to the session,
so a resumed session does not show it. A period belongs to the session it
timed, so replacing the session discards it in `teardownCurrentSession` instead
of carrying its elapsed time and tokens into the new session's first notice,
and drops the working indicator with it; upstream's own replacement paths begin
with `clearStatusIndicator` (`interactive-mode.ts` `handleResumeSession`,
`handleImportCommand`, `handleClearCommand`, `stop`).

Tests: `TestWorkingIndicatorShowsElapsedAndTranscriptNotesTheRun`,
`TestWorkingPeriodSpansGoalRounds`, `TestWorkingPeriodSpansTheReleasedFollowUpRun`,
`TestWorkingElapsedLabelFormats`, `TestLoaderElapsedLabelTicksEachSecond`,
`TestSessionSwitchDiscardsTheOldWorkingPeriod`;
`TestGoalSettleReportsThePendingFollowUpRun` covers the flag itself.

### D403

**A collapsed thinking block shows how long it has been thinking, then how long it thought.**

Reference: pi v1.5.0 (f9a26365)
`packages/coding-agent/src/modes/interactive/components/assistant-message.ts`
shows the hidden-thinking label alone in place of a collapsed thinking block.
Pier is a project choice here: each run of thinking blocks that streams into
the transcript is timed from when it first appears until a later block (text
or a tool call) appears or the message stops streaming. While it streams, the
collapsed label shows the elapsed whole seconds and ticks each second
(`Thinking... (12s)`); once it ends it reads `Thought for 12.3s`, or a custom
label followed by the time (`Pondering (12.3s)`). Expanded thinking is
unchanged. The timing is display-only and lives on the transcript component,
so a message loaded from the session, or a rebuilt transcript, shows the plain
label.

Tests: `TestCollapsedThinkingShowsHowLongItThought`,
`TestCollapsedThinkingTimesEachRun`,
`TestCollapsedThinkingTicksThroughTheRenderer`.

### D404

**RPC rejects a queue mode or thinking level it cannot honor.**

Reference: pi v1.5.0 (f9a26365) `modes/rpc/rpc-mode.ts` passes
`command.mode` straight to `setSteeringMode`/`setFollowUpMode` and
`command.level` to `session.setThinkingLevel` without validating either, so a
`"bogus"` mode or level is stored, persisted, and reported by `get_state`.
Pier fails those commands with `mode must be all or one-at-a-time` and
`level must be a valid thinking level`, leaving the current mode and level
unchanged, so the agent never adopts a value it cannot honor. The rest of the
command surface validates field types the same way.

The same applies to a command that omits the field: the reference reports
`success: true` for `{"type":"set_thinking_level"}` with no `level` and leaves
the level alone, and pier answers `level must be a valid thinking level`. A
missing value is one it cannot honor, so it takes the same path.

Test: `TestRPCRejectsModesAndThinkingLevelsItCannotHonor`,
`TestRPCRejectsAnOmittedThinkingLevel`.

### D405

**The compaction spinner shows a ticking "Compacting" or "Auto-compacting"
label.**

Reference: pi v1.5.0 (f9a26365) `modes/interactive/components/status-indicator.ts`
`CompactionStatusIndicator` prints a sentence plus a cancel hint and no clock:
`Compacting context... (escape to cancel)` for a manual compaction,
`Auto-compacting... (escape to cancel)` at the threshold and
`Context overflow detected, Auto-compacting... (escape to cancel)` for overflow.

Pier prints `Compacting (12s)` for a manual run and `Auto-compacting (12s)` for a
threshold or overflow run: two short labels in place of the three sentences and
the hint, with the working indicator's elapsed-time suffix
(`tui.Loader.SetElapsed`, D402) refreshed on each whole second, so a long
compaction shows a moving clock instead of a static line. The reason still
reaches the session event and the RPC `isCompacting` state, and escape still
aborts a compaction because `handleCompactionStart` swaps `Editor.OnEscape`;
only the hint text and the overflow prefix are gone.

Test: `TestCompactionIndicatorShowsOneTickingLabel`.

### D406

**A live compaction notice reports how long the run took.**

Reference: pi v1.5.0 (f9a26365) `modes/interactive/interactive-mode.ts`
`addCompactionCostNotice` prints `${label}: ${formatTokens(tokens)} tokens
billed${cost}` and nothing about time.

Pier prefixes the elapsed time of a live compaction in the same form as the
"Worked for" line, e.g. `Compaction: 6m 18s · 2.0k tokens billed (~$0.03)`,
measured from the compaction start event to its result, so a multi-minute
auto-compaction reads as a run rather than an instant charge. A replayed notice
leaves the duration zero and keeps the reference text, because a session stores
the summary usage but not the run's wall time.

Tests: `TestTranscriptNotices`, `TestEventDispatcherCompaction`.

### D407

**A shell call without a timeout stops after 600 seconds.**

Reference: pi v1.5.0 (f9a26365) `packages/coding-agent/src/core/tools/bash.ts`
declares `timeout` as "Timeout in seconds (optional, no default timeout)" and
sets no timer when it is undefined, so a command that never exits (a pager, a
prompt waiting for input, a server or watcher run in the foreground) blocks the
turn until the user aborts it, and the abort ends the turn instead of returning
control to the agent.

Pier applies a 600-second timeout to a call that names none, through upstream's
own timeout path: the process tree is killed and the call fails with the output
so far, which the session stores in the call's tool result like any other, plus
`Command timed out after 600 seconds (the default timeout; pass a larger timeout
if the command needs longer)`. The schema's description says `(optional,
defaults to 600)` so the model knows to pass a longer timeout. An explicit
timeout replaces the default and keeps upstream's message. `!` commands run
through the user bash executor and are not affected.

The default is validated where upstream validates an explicit one: before the
shell is resolved, before the working directory is checked and before the
command is spawned, so a call whose timeout is rejected reports that error and
never runs the command. An earlier version checked the timeout after
`cmd.Start()`, which left every rejected call's shell spawned and unreaped.

Tests: `TestBashDefaultTimeoutEndsAHungCommand`,
`TestBuiltinToolSchemasMatchUpstream`, `TestBashRejectedTimeoutDoesNotSpawn`,
`TestBashTimeoutValidationPrecedesOtherInputChecks`.

### D408

**An inline image's declared canvas is bounded before a decoder allocates it.**

Reference: pi v1.5.0 (f9a26365) `packages/coding-agent/src/utils/image-resize-core.ts`
`resizeImageInProcess` decodes through Photon (`PhotonImage.new_from_byteslice`)
inside one `try`/`catch` that returns `null` on any throw, and
`utils/image-process.ts` `processImage` turns that `null` into
`[Image omitted: could not be resized below the inline image size limit.]`.
Photon runs in WASM, so a canvas larger than its linear memory traps as a JS
exception and takes the omission path.

Go's decoders allocate the whole canvas from the header before they read any
pixel data, and a failed allocation is a fatal runtime error that no `recover`
catches. A 74-byte PNG declaring a 30000x30000 canvas allocated 3.4 GiB before
reporting missing pixel data, and a larger declaration aborted the process
outright, so the same input that is an omission message upstream killed the
agent.

`decodeInlineImage` reads the header with `image.DecodeConfig` first and refuses
a declared canvas above 100 megapixels (which keeps every phone photo, medium
format capture and stitched panorama inside the bound while capping the
transient decode allocation), reporting the same omission message as a decode
that failed. `EncodeImageAsPNG` reaches the guard through the same decoder, so
the kitty transcode path is bounded too.

Tests: `TestProcessImageRejectsAnOversizeImageCanvas` (the allocation stays under
256 MiB for a 74-byte 30000x30000 PNG and the result is the omission message)
and `TestDecodeInlineImageKeepsNormalImages` (the control: 1x1 and 3000x100
still decode).

### D409

**Image base64 is decoded the way `Buffer.from(data, "base64")` does.**

Reference: pi v1.5.0 (f9a26365) `packages/coding-agent/src/utils/tool-result-images.ts`
`normalizeToolResultImages` and `core/agent-session.ts` `_normalizePromptImages`
both decode a block with `Buffer.from(block.data, "base64")` before calling
`processImage`. Node's decoder ignores characters outside the alphabet, accepts
either the standard or the URL-safe one (mixed freely), needs no padding, and
stops at the first `=`.

Pier used `base64.StdEncoding.DecodeString`, which rejects all of those. A block
whose payload was unpadded or URL-safe failed to decode, and both call sites then
keep the original block (a deliberate choice: a tool's output is never silently
deleted). The block therefore skipped the inline limits entirely: the same
3000x3000 PNG that is resized to 2.5 MB as padded standard base64 traveled at its
full 48 MB encoding when the tool emitted it unpadded or URL-safe, which is what
`base64 -w0`-style output and many encoders produce.

`DecodeImageBase64` ports Node's rules, and the tool-result normalizer, the
prompt-image normalizer, the kitty PNG transcoder and the MCP resource-blob path
all use it, so a payload is bounded identically whatever alphabet carried it.
The decoder returns one flag for "nothing usable", which keeps the existing
keep-the-original-block behavior for a payload that is really not base64; the MCP
path turns the same flag into its `invalid base64` note. Consolidating also
removed a second, hand-rolled copy of these rules in `coding/mcptools.go`.

Tests: `TestDecodeImageBase64MatchesNode` (padded, unpadded, URL-safe, mixed,
wrapped, padded-then-trailing-garbage, and the single-trailing-character drop,
each against bytes measured from Node) and
`TestToolResultImagesNormalizeUnpaddedAndURLSafeBase64` (all three alphabets
produce the same normalized image).

### D410

**The footer's git watcher polls the reftable table list too.**

Reference: pi v1.5.0 (f9a26365) `packages/coding-agent/src/core/footer-data-provider.ts`
watches the directory holding `HEAD` and, when the repository has a
`reftable` directory, also `.git/reftable` and `.git/reftable/tables.list`,
because "branch switches update files in the reftable directory instead of
HEAD". Pier replaces those fs events with a 500 ms poll (D75), and it polled
`HEAD` alone, so in a reftable repository it never saw a switch: the branch it
resolved at startup stayed on screen for the rest of the session. Such a
repository keeps `HEAD` at `ref: refs/heads/.invalid` permanently, so no
content comparison of `HEAD` can ever change. The poll now compares `HEAD` and
the table list together, and the table list is resolved once at setup, matching
upstream's one-time `existsSync` checks.

The `.invalid` sentinel itself is still resolved with `git symbolic-ref`, as
upstream resolves it. Upstream also watches the reftable directory, which the
port does not need: every reftable mutation rewrites `tables.list`.

Tests: `TestFooterDataProviderSeesBranchSwitchInReftableRepo` and the files
backend control `TestFooterDataProviderSeesBranchSwitchInFilesRepo`.

### D411

**Skill ignore files read bracket expressions with git's `wildmatch` grammar.**

Reference: pi v1.5.0 (f9a26365) `packages/coding-agent/src/core/skills.ts` hands
every `.gitignore`/`.ignore`/`.fdignore` line to the pinned `node_modules/ignore`,
whose `scanBracket` follows git's `wildmatch.c`. Pier translates each rule to an
RE2 pattern instead, and its bracket handling was a verbatim body copy: a
leading `^` became the literal member `^` (so `[^a]` matched `a` and `^` and
nothing else), `[:name:]` produced `[[:alpha:]` and the whole rule was dropped,
a leading `]` was read as the terminator, a reversed range (`[c-a]`) was dropped,
and an unterminated `[` matched literally instead of aborting the pattern.

`scanIgnoreBracket` now ports the member loop: `!`/`^` negate, a leading `]` is a
member, `\` escapes the next member, the twelve POSIX ASCII classes expand
(an unknown one aborts the pattern), an out-of-order range keeps its lower
bound, an unterminated expression aborts the pattern, and an escaped trailing
backslash aborts it. A bracket expression never matches `/`: a negated class
excludes it, and a positive one has `/` cut out of every interval that spans it,
since RE2 has no lookahead to subtract it the way node-ignore does.

Case-insensitivity is now the regexp `i` flag rather than folding the pattern
first. node-ignore compares raw characters when deciding whether a `-` opens a
range, so `[a-Z]` drops the reversed range and keeps `a`, while a folded
`[a-z]` matched every letter. `[[:upper:]]` and `[[:lower:]]` therefore expand
case-insensitively, which is what the pinned matcher's `i` flag makes them do.

Known remaining difference: node-ignore's `ignores()` also walks parent
directories, while the loader prunes a matched directory and never descends.
A single-segment comparison agrees; a rule whose effect depends on an
intermediate parent alone (`a/b` against the path `a/b/c`, where `a/b` is a
file-level pattern) can differ. No rule in the corpus depends on it.

Tests: `coding/skills_ignore_bracket_test.go`
(`TestSkillIgnoreBracketExpressionsMatchNodeIgnore`,
`TestSkillIgnoreUnterminatedBracketMatchesNothing`,
`TestSkillIgnoreMatchesCaseInsensitivelyWithoutFoldingThePattern`) and the
extended
`coding/testdata/skills-ignore/golden.json` cases `class-caret-negation`,
`class-posix-alpha`, `class-posix-digit`, `class-posix-upper`, `class-range`,
`class-escaped-close`, `class-unterminated` and `class-unknown-posix`, read by
`TestSkillsIgnoreDiscoveryMatchesUpstream`.

### D412

**An SGR parameter wider than an int is clamped, not wrapped.**

Reference: pi v1.5.0 (f9a26365) reads SGR parameters with JavaScript's
`Number.parseInt`: `packages/tui/src/utils.ts` `AnsiCodeTracker.process` and
`packages/coding-agent/src/core/export-html/ansi-to-html.ts` `applySgrCode`
(the latter as `parseInt(p, 10) || 0`). A field wider than 2^53 parses to a huge
Number that is truthy and matches no SGR branch, so the sequence leaves every
attribute untouched.

Go's `strconv.Atoi` fails on such a field and the port stored `0`, which is the
reset code: one malformed parameter in the middle of a styled line dropped every
attribute for the rest of it. `tui/tracker.go` `parseSGRNumber` accumulated into
an `int` instead, so `\x1b[18446744073709551616m` wrapped to exactly `0` and did
the same across a wrapped line. Both readers now clamp at `maxSGRParameter`
(2^20, past every code either parser reads), so a wide field falls through every
branch like the reference's huge Number.

`color256ToHex` is unchanged: the reference computes a gray ramp with plain
Number arithmetic, so an out-of-range 256-color index already produced the same
odd hex on both sides, and clamping it was a divergence, not a fix. A 256-color
index above `maxSGRParameter` therefore differs (both sides emit a nonsensical
color, in different nonsense).

Tests: `tui/tracker_overflow_test.go`
(`TestTrackerIgnoresOutOfRangeSGRParameter`,
`TestTrackerKeepsUnderlineAcrossOutOfRangeSGRParameter`),
`tui/tracker_sgrparameter_test.go` (`TestParseSGRNumberClampsWideFields`,
`TestParseSGRNumberNeverWrapsToReset`),
`coding/interactive/exporthtml_ansi_overflow_test.go`
(`TestAnsiToHTMLIgnoresOutOfRangeSGRParameter`,
`TestAnsiToHTMLKeepsStylesAcrossOutOfRangeParameter`) and
`coding/interactive/exporthtml_sgrparameter_test.go`
(`TestAnsiSGRParameterClampsWideFields`,
`TestAnsiSGRParameterNeverWrapsToReset`).

### D413

**Two reference grammars stop matching where the port keeps going.**

Reference: pi v1.5.0 (f9a26365) renders highlight.js 10.7.3. Two of its grammars
have rules that do not match the text they were meant to match, and a
bug-for-bug port would color less than the port does.

`languages/nginx.js` builds its third variable variant as
`begin: /[$@]/ + hljs.UNDERSCORE_IDENT_RE`. In JavaScript a RegExp plus a string
is string concatenation, so the reference compiles `/[$@]/[a-zA-Z_]\w*` — a
literal `/`, a `$` or `@`, another `/` — and matches no nginx variable at all:
`echo $HOME`, `set $x 1;` and `map $a $b { }` all render uncolored variables.
Pier writes the pattern the grammar meant (`[$@]` + `[a-zA-Z_]\w*`) and colors
them.

`languages/ruby.js` ends its variable rule with
`(?=[^@$?])(?![A-Za-z])(?![@$?'])`. The regex engine backtracks `(\w+)` to
satisfy those lookaheads, so the reference drops the last word character of a
variable that ends the input: `@a42` renders `@a4` plus a plain `2`, and
`x = @decorator42` renders `@decorator4` plus `2`. RE2 has no lookahead, so the
port checks the following character in a before-begin guard and declines the
match instead, leaving the text uncolored; a variable followed by anything else
matches in both. Reproducing the reference exactly would color a truncated name,
so the port keeps declining.

The three lookaheads qualify only the rule's *second* alternative, because
concatenation binds tighter than `|`: `(\$\W)|((\$|@@?)(\w+))(?=...)...`. A `$`
followed by a non-word byte therefore matches through `(\$\W)` with no lookahead
at all, and colours even at end of input. An earlier port applied the before-begin
guard to both alternatives and declined `$ `, `$$`, `$@`, `$?`, `$/` and `a $ b`,
which the reference colours. The guard now returns early when the first
alternative's own two-byte match (`$` plus one non-word byte) is what matched, so
only the second alternative keeps the D413 behaviour.

Neither difference is deliberate in the sense of a design choice the port made
first: both were found by a differential run of 4,584 documents over the 191
registered languages, where they are the only mismatches. They are recorded here
because the port keeps its own output.

The nginx variant colors a variable but scores nothing, because the reference's
broken pattern adds no relevance either: without that, `highlightAuto` picked
nginx for perl, bash and processing snippets where the reference picks those
languages. A second differential run of 444 documents through
`hljs.highlightAuto` matches the reference on every document once the variant's
relevance is pinned.

Tests: `internal/highlight/reference_grammar_quirks_test.go`
(`TestNginxVariablesAreHighlighted`, `TestRubyVariableAtEndOfInputIsNotPartial`)
and `internal/highlight/autodetect_nginx_score_test.go`
(`TestNginxVariableVariantScoresNothing`).

### D414

**Request-level `samplingParams` needs an explicit order channel to match the
reference's key order.**

Upstream keeps a request's `samplingParams` as a JavaScript object, so
`Object.assign` onto the request body and `JSON.stringify` emit its keys in
insertion order. A Go map has no order, so the port sorts the keys it was not
told the order of: `{top_k: 5, min_p: 0.1}` becomes `"min_p":0.1,"top_k":5`
where the reference sends `"top_k":5,"min_p":0.1`.

`StreamOptions.SamplingParamsOrder` is the channel. The builtin catalog uses it
for `Model.SamplingParams` (from the raw JSON keys), so model-level parameters
already match the reference byte for byte; a caller that builds a request-level
map from JSON should fill it the same way. Omitting it is supported and
deterministic, just not the reference's order.

Merging is unaffected: an extra that names an existing field keeps that field's
position and takes the extra's value, as JavaScript assignment does.

Test: `ai/sampling_order_channel_test.go`
(`TestRequestSamplingParamsOrderChannel`).

### D415

**A WebP chunk length is read unsigned, so a malformed RIFF chunk reports no
orientation instead of hanging.**

`utils/exif-orientation.ts` folds a chunk's four length bytes into a signed
int:

```ts
const chunkSize = bytes[o+4] | (bytes[o+5] << 8) | (bytes[o+6] << 16) | (bytes[o+7] << 24);
```

A length with the high bit set is therefore negative, and both uses misbehave:

- an `EXIF` chunk of `0x80000000` passes `dataStart + chunkSize > bytes.length`
  and `chunkSize >= 6`, so the size is ignored and the chunk's bytes are read as
  TIFF, reporting whatever orientation they encode;
- a non-`EXIF` chunk of `0xFFFFFFF8` computes `offset = dataStart + chunkSize +
  chunkSize % 2` back to its own start, so `while (offset + 8 <= bytes.length)`
  never advances. Measured on the pinned source: still looping after 3 seconds;
  the process needs a signal.

The port reads the length as unsigned and rejects a chunk that does not fit,
so a malformed WebP reports orientation 1 (the image is embedded unrotated) and
returns immediately. A truncated or hostile image cannot cost more than the
scan of its own bytes, which is what the rest of the sniffing code guarantees.

Test: `coding/exiforientation_chunk_sign_test.go`
(`TestExifWebPChunkSizeWithHighBitSet`), which also pins the two well-formed
controls.

### D416

**The worked-for notice names the time the agent finished.**

Reference: pi v1.5.0 (f9a26365) ends an agent run without a transcript line;
pier's `Worked for` notice is itself a project addition (D402).

The notice is read for when a run ended, so it leads with the local wall-clock
time the working period finished, in 24-hour hours and minutes, then the
duration, then the tokens, then the share of them the provider served from its
prompt cache: `14:32 · 1m 23s · ↑48k ↓3.2k · CH89.4%`. No word labels the first
two fields: a clock time and a duration are told apart by their shape, and the
notice only ever appears at the end of a run, so the time cannot be read as a
start. It reads the same clock as the period (`workingClock`), so the time is
the settle that closed it, and it stays display-only like the rest of the line.
The date is left out because the line never reaches the session: every copy was
written by the process showing it, whose day is the day of the notice.

The cache share is `cacheRead` over the counted input (D402's in, which already
includes cache reads and writes), to a tenth of a percent, written tight against
its label (`CH89.4%`) to keep the line narrow. A provider that
reports no cache activity has no share to show, so the field is omitted rather
than printed as 0%; the working indicator's own label is unchanged (D417 keeps
it narrow). The compaction notice keeps the duration-first form of D406.

Tests: `TestWorkedForNoticeNamesTheLocalFinishTime`,
`TestWorkedForNoticeLeadsWithFinishTimeAndCacheShare`,
`TestWorkingIndicatorShowsElapsedAndTranscriptNotesTheRun`.

### D417

**A working label too wide for the editor border ends in an ellipsis.**

Reference: pi v1.5.0 (f9a26365)
`packages/coding-agent/src/modes/interactive/components/status-indicator.ts`
`renderInBorder` renders the loader at the border's width and keeps its first
line, truncated with no ellipsis, so on a narrow screen the label stops at the
word break the loader wrapped at (`⠋ Working (1m 16s`) and reads as complete.

When the loader wraps, pier truncates the whole unwrapped line to the border
width with an ellipsis instead (`⠋ Working (1m 16s · ↑3.4M ↓…`), so the cut is
visible and the label keeps as much of the clock and tokens as fits. A label that
fits renders exactly as upstream's, and so does a border so narrow that
upstream's first line holds only the spinner (the editor goldens pin that
case).

Tests: `TestWorkingStatusInBorderElidesOnNarrowScreens`,
`TestCustomEditorAgainstUpstreamGolden`.

### D418

**Both goal tools stay exposed for the whole session.**

Reference: the goal extension's `DesiredToolNames` (D223, D234) exposes
`get_goal` only while a goal is pursued, and withdraws it when the goal
completes, pauses or is cleared.

A provider caches the request prefix, and the tool array plus the system
prompt's tools and rules sections sit at the front of it. Toggling `get_goal`
rewrote both, so every create, complete, pause and resume re-billed the whole
conversation as uncached input: in this repository's session log one `set_goal`
create was followed by a request of 53,685 uncached input tokens with
`cacheRead` 0. Both tools are now active from session start, and `get_goal`
answers `{"goal": null}` when there is none, so a transition only appends
messages.

Test: `TestGoalToolSetStaysConstantAcrossTransitions`,
`TestGoalControllerToolExposure`,
`TestDesiredToolNamesKeepsGetGoalAfterAGoalEnds`

### D419

**A compaction summarizes from the session's own last request.**

Reference: pi v1.5.0 (f9a26365) `core/compaction/compaction.ts`
(`generateSummaryWithUsage`, `serializeConversation`): a summary is a new
request whose system prompt is the summarization prompt and whose only user
message is the serialized conversation.

That request shares no prefix with anything the provider has processed, so its
whole input is a cold prefill of a transcript copy. This repository's own
session log records it: 20 compactions, every one with `cacheRead` 0, 4,828,865
cold input tokens and $0.78 of input, the largest a 290,519-token request for
$0.087.

`coding.requestPrefixCapture` records each request the agent sends, and
`Compact` replays it with the summary instruction appended, so the provider's
prefix cache covers the conversation and only the instruction is new. The replay
uses the conversation's `SessionID`, the captured thinking level (a template
that renders effort in the system prompt would otherwise re-prefill everything)
and the conversation's `CacheRetention`, resolved the way the turn's own request
resolved it (a `cache_control` marker is part of the cached prefix, so a replay
that asked for a different retention than the turn did would miss), instead of
the summarization path's usual `CacheRetentionNone`.

The replay is the captured request extended with the context that was appended
after it (the turn's own answer, a bash execution, a custom message). Replaying
the bare request would summarize an older context than the stock path does and
drop that content; extending it keeps the cached prefix untouched, so only the
appended tail is new input.

It steps aside, and the stock serialized prompt runs, when the capture is
missing, the current context no longer starts with the captured request (the
converter is re-run and every captured message must still be the same message at
its index, compared by content rather than by pointer, because `ConvertToLlm`
allocates a fresh message for every custom message, so a `!cmd`, a goal event or
a summary in the prefix is the same conversation at a new address; that check is
how a branch switch or a cleared session reads), the context now
ends in an unanswered tool call (which cannot be the last message of a request),
the model or provider changed (a wire format and its cache are per
model), the replay plus instruction would not fit the context window (overflow
recovery is where the window is the problem), or the answer cannot become a
checkpoint: a length stop, a tool call, an error. A length stop retries the same
replay once without thinking before stepping aside: the budget it hit is the
reasoning share, the replay is the only request that reads the conversation from
the cache, and the stock path pays a cold prefill of the same conversation. A
session log with a 485k-token conversation showed each compaction paying the
cached replay plus 357k to 421k cold input tokens when it fell back, four times
in one day. A captured request speaks only
for the branch that was current when it was sent, so the capture is released
when a compaction spends it, when the session is disposed, and when the session
replaces its context wholesale (`NavigateTree`, which also carries `/clear`):
replaying it after a branch switch would summarize a conversation the new branch
never had, and no conversion-level check can stand in for that, because the
capture holds the converted wire messages, not the live ones. A failed replay's usage still
joins the summary that replaces it. Because a replay describes everything above
the instruction, it produces one conversation checkpoint and no separate
split-turn section; a stock compaction keeps that structure (D264).

Tests: `TestCompactSummarizesFromTheCapturedPrefix`,
`TestCompactRetriesThePrefixWithoutThinkingOnALengthStop`,
`TestSessionCompactionReplaysTheLastTurnPrefix`,
`TestCompactFallsBackWhenThePrefixModelDiffers`,
`TestCompactFallsBackWhenThePrefixSummaryDoesNotFit`,
`TestCompactSkipsThePrefixWhenTheWindowIsFull`,
`TestCompactPrefixInstructionFollowsTheConversation`,
`TestCompactReplaysTheCapturedCacheRetention`,
`TestSessionCompactionSkipsThePrefixAfterBranchNavigation`,
`TestSessionCompactionReplaysAppendedContext`,
`TestSessionCompactionReplaysAcrossTurns`,
`TestSessionCompactionReplaysPastACustomMessage`.

### D420

**A status call on a finished goal says so.**

Reference: the installed goal extension's `machine.ts` (the extension source,
D223). Its `set_goal` status path hands a `complete` change to the state
validator, and a goal that is already complete has no transition to complete,
so the model received `illegal transition complete -> complete`: the phase
graph's own wording, naming a state machine the model cannot see or act on. A
real session made exactly that call after finishing its goal.

The port answers instead: `Goal is already complete. Set an objective to start
a new goal.` The phase graph's error stays as it is for an impossible
transition the port never produces itself. The sibling refusals already name the
current state and the next step (a stale revision is answered with the current
id and revision), and this one now matches them. `blocked` on a finished goal
keeps its own guard, which reports the round count.

`blocked` on a finished goal is answered the same way. It used to hit the
round-count guard first, which told the model to keep working over a goal it
had already finished.

`/goal resume` on a finished goal is answered the same way; it used to reach
the validator and report `illegal transition complete -> active`.

Tests: `TestSetGoalCompleteOnAFinishedGoal`,
`TestSetGoalBlockedOnAFinishedGoal`, `TestGoalResumeOnAFinishedGoal`.

### D421

**A proxy event's content index is bounded.**

Reference: pi v1.5.0 (`f9a26365`) `packages/agent/src/proxy.ts`
(`processProxyEvent`) assigns `partial.content[proxyEvent.contentIndex]`. A
JavaScript array accepts an arbitrary index as a sparse entry, so an
out-of-range index costs one slot. Go's `grow()` in `agent/proxy.go` extends the
slice to `contentIndex`, materializing every interface slot below it.

The proxy server is untrusted input: it can be a remote endpoint, so a
compromised or buggy one must not size the agent's message from one line of
JSON. Measured on the current code: a single `text_start` with
`contentIndex: 50000000` allocated 4,934,256,400 bytes and grew the partial
message to 50,000,001 blocks, before the event type was validated.

`maxProxyContentBlocks` (4096) bounds it. A real answer holds a few dozen
blocks, so the cap leaves three orders of magnitude of room. An event past it is
rejected with the same shape as D252's negative-index rejection, which the
stream reports as an error instead of panicking.

Tests: `TestProxyRejectsAnOutOfRangeContentIndex`,
`TestProxyAcceptsARealisticBlockCount`.

### D422

**A custom message's label and renderer-failure text render as data.**

Reference: pi v1.5.0 (`f9a26365`)
`modes/interactive/components/custom-message.ts` (`rebuild`) and
`components/custom-entry.ts` interpolate the entry's own text into the frame
unfiltered:

```ts
const label = theme.fg("customMessageLabel", `\x1b[1m[${this.message.customType}]\x1b[22m`);
```

`customType` is persisted in the session and comes from an extension's
`sendMessage`; a value carrying an escape sequence ran a terminal control
function (an OSC 0 title set, a mode change) in the middle of a frame. The
custom entry's renderer-failure fallback interpolated both the `customType` and
the recovered panic text the same way.

The port already treats that content as data one line below (D342: model- and
extension-generated session text renders as data), so the label and the
fallback message now pass through `tui.SanitizeUntrustedText` too. What the
reference shows for ordinary labels is unchanged.

Tests: `TestTranscriptCustomMessageLabelIsSanitized`,
`TestCustomEntryFallbackSanitizesItsText`.

### D423

**The worked-for run totals saturate.**

D369 established that session usage display sums fold in Number space and
saturate at the int64 bounds, and 06be6972 applied that to the session-info panel
and the compaction notices. The worked-for notice (D402) reintroduced the wrap:
`workingTokensOf` added `Input + CacheRead + CacheWrite` in int64 and
`workingTokenCount.plus` added each column in int64, so a run over two messages
that each reported a large cache read wrapped negative and rendered
`↑-8446744073709551616`. A single message whose own prompt fields overflow
rendered `↑-2`.

`workingTokensOf` now folds the prompt total through
`ai.CalculateContextTokens` (the same Number-space helper the panel uses), and
`plus` adds through `saturatingTokenSum`, which clamps at the int64 bounds.
Ordinary counts are unchanged. The reference computes these with JavaScript
numbers, which saturate at 2^53 instead of wrapping, so no wrap is visible
there either.

Tests: `TestWorkingTokenCountsSaturateOnOverflow`,
`TestWorkingTokenCountsKeepOrdinaryValues`.

### D424

**`TruncateMiddle` resolves its slice indices like a JavaScript Buffer.**

Reference: pi v1.5.0 (`f9a26365`) `core/tools/truncate.ts` `truncateMiddle`.
It computes `headEnd = Math.floor(maxBytes / 2)` and
`tailStart = buf.length - (maxBytes - Math.floor(maxBytes / 2))`, then slices
the Buffer with both. `Buffer.prototype.subarray` resolves a negative index from
the end and clamps either sign to the buffer, so every `maxBytes` produces a
result, and a non-positive or tiny one returns a still-truncated document:
`truncateMiddle("abc", -1)` is `"ab…1 chars truncated…"`.

The port divided with Go's truncating integer division (`maxBytes / 2`, so -1
gave 0 rather than the reference's -1) and sliced the string with the raw
indices, which panicked with `slice bounds out of range` once `tailStart` fell
below zero or past the end. `floorDiv2`, `resolveSubarrayIndex` and the
`subarray(end, start)` empty-range rule now apply the reference's arithmetic.
`LimitMcpContent` only ever passes 20 KB, so this was latent rather than
reachable from the tool path, but a panicking helper reached from rendering is
not a contract worth keeping.

`truncateTail` had the same class of gap on the other side of the window: it
pre-sized its slice with `make([]string, 0, min(maxLines, totalLines))` and
panicked with `makeslice: cap out of range` for a negative `maxLines`, where the
reference's loop condition simply never holds. Its partial-line branch then reached
`truncateStringToBytesFromEnd` with a negative length, which sliced out of
range, where `Buffer.prototype.slice` clamps and returns "". A negative
`maxLines` or `maxBytes` now returns the reference's defined empty window.

Tests: the `middle/*`, `head/*negative*`, `tail/*negative*` and `line/*/-1`
cases in `coding/testdata/truncate`, regenerated from the pinned functions by
`coding/testdata/truncate/generate.mjs`. The negative cases run over non-empty
content only: the reference reads `lines[0]` before its loop, so an empty
content throws there.

### D425

**The session-listing string scan skips plain runs a word at a time.**

Reference: `packages/coding-agent/src/core/session-manager.ts` (pi v1.5.0,
`f9a26365`), `parseSessionEntryLine` over `JSON.parse`, and
`buildSessionInfosWithConcurrency` with `MAX_CONCURRENT_SESSION_INFO_LOADS = 10`.

The reference parses each line once, in V8's native JSON parser. The port's
`scanSessionLine` shells the line and hands the message body to
`scanListingMessage`, so every message body is scanned twice; on a 260 MB
session that is 466 MB of string scanning. `scanJSONStringStrict` did it one
byte at a time with a four-way `switch`, which was 54.6% of the CPU profile of
the listing path.

`scanJSONStringStrict` now skips runs of plain bytes eight at a time with
`scanJSONStringPlainRun` and only enters the byte-at-a-time `switch` at a quote,
a backslash or a control byte. `hasZeroByte` finds those with the usual
`(word-ones)&^word&0x80..` test; a control byte is detected by its high three
bits being clear. The accept set is unchanged: any byte >= 0x80 is still plain,
and invalid UTF-8 in a string is still left to the decoder, as
`scanPlainStringBytes` already did.

Measured on the real corpus under `~/.pi/agent/sessions` (60 files, 503 MB):

- one 260 MB session, single file: reference 939-998 ms, port 1143-1176 ms
  before, 942-963 ms after;
- whole corpus: reference 1952-1976 ms, port 2214 ms before, 1777-1785 ms
  after.

`BenchmarkSessionJSONStringScanStrict` reports 737 MB/s before and 2023 MB/s
after on the same input.

Tests: `TestSessionJSONStringScanMatchesStrictScan` pins the two scanners to the
same accept set and result, `TestSessionScanAcceptsOnlyValidJSON` and
`FuzzSessionScanAcceptsOnlyValidJSON` pin the shell against `encoding/json`, and
`TestScanSessionIndexEquivalence` pins the full-file scan.

### D426

**`JSSlice` walks only the prefix it needs for non-negative indices.**

Reference: `packages/ai/src/utils/text.ts` (pi v1.5.0, `f9a26365`), `ownedSlice`:
`` `${text.slice(start, end)} `.slice(0, -1) ``. V8's `String.prototype.slice`
returns a view, so a 500-character excerpt of a megabyte body costs the excerpt.

The port encoded the whole string to UTF-16 before clamping, so every call was
O(len(s)) in time and allocation. Measured `JSSlice(body, 0, 500)` against the
old implementation in one process: 64 KB 372 µs -> 6.0 µs, 1 MB 5.71 ms ->
10.0 µs, 8 MB 34.8 ms -> 5.5 µs; allocations 6 -> 5. The callers are error-body
truncation (500 characters from a provider body), radius body truncation,
mistral error text, `SanitizeID` (64) and pi-messages ids.

`jsSliceAbsolute` walks only up to `end` and appends UTF-16 units by index, so a
cut inside a surrogate pair still yields U+FFFD exactly as the full encode does.
A negative index keeps the full encode, because `slice` resolves it against the
string's UTF-16 length.

Tests: `TestJSSliceMatchesFullEncoding` compares the fast path against the full
encoding for every index pair over ASCII, astral, combining and invalid UTF-8
inputs; `TestJSSlicePrefixDoesNotScanTheWholeString` caps its allocations at the
full encoding's.

### D427

**A collapsed goal card bounds each line, not just the line count.**

The goal card keeps the objective unmangled: `goalPreview` returns the first
`goalPreviewLines` lines rather than flattening them into a summary. That cap
counts lines, so one long line was passed through whole and `tui.Text.Render`
then wrapped it to the transcript width, emitting one output line per width
band. Measured through the real renderer (`goalSetRenderers.RenderCall`, then
`Render(80)`): a 1 MB objective on a single line drew 12,502 lines in 82 ms, and
20 lines of 200 KB drew 12,503; 100,000 short lines correctly drew 8.

`set_goal`'s `objective` is free text with no length limit in the tool schema,
and the same objective is drawn from the call's arguments, from the durable goal
entry, and by `get_goal`'s result card. `goalPreview` now also clips each kept
line to `goalPreviewChars` on a rune boundary and counts each clipped line as
hidden, so the existing `... (N more lines, click or expand for full text)` hint
covers it and an expanded card still shows the whole objective.

The goal feature has no upstream counterpart (it is pier-only), so this is a
port-side fix with no reference to cite; the bound is 240 bytes, comfortably
wider than one screen line at any terminal width the UI supports.

D223 chose a line-count cap over a character cap so a long objective keeps its
line structure instead of a mid-word cut. That still holds for a multi-line
objective; what D427 adds is a per-line bound, because an unbroken 1 MB line
has no line structure to keep. `TestCollapsedGoalCardsCapByLines` keeps
covering the multi-line shape.

Tests: `TestGoalPreviewBoundsALongLine` (1 MB single line, 20x200 KB lines and
100,000 short lines each render at most 40 lines),
`TestGoalPreviewKeepsEverythingWhenExpanded` (expanded keeps every character,
collapsed hides some), and the updated
`TestCollapsedGoalCardClipsOneOverWideLine`.

### D428

**A chat notice is bounded; the goal state keeps the full text.**

`set_goal status=blocked` stores the model's `blocked_reason` trimmed and
otherwise unbounded (`internal/goal/machine.go`), and `pauseNotice` embeds it in
a `NotifyEffect` that reaches `RunWiring.ShowChatWarning`. That sanitized escape
sequences but appended every line to the transcript. Measured through the real
path, then `Render(80)`:

| blocked_reason | chat lines before | after |
|---|---|---|
| 100 KB on one line | 1,284 | 6 |
| 15,000 short lines | 15,001 | 6 |

`internal/goal.CollapsedNoticeText` applies the same bounds D427 set for a goal
card (five lines, 240 bytes each) and names the elided remainder in the existing
expand hint. Only the chat line is bounded: the goal state, the durable entry
and the `get_goal` card keep the whole reason, and the model-facing wrap-up
message carries it unchanged, so nothing that needs the full text loses it.

The goal feature has no upstream counterpart, so there is no reference to cite.

Tests: `TestChatNoticeIsBounded` (a 100 KB single line and a 15,000-line reason
each add at most eight chat lines) and `TestChatNoticeKeepsAShortMessage` (an
ordinary notice is unchanged).

### D429

**A JSON Schema `type` array keeps its members even when some are not strings.**

Reference: `packages/ai/src/api/constrained-sampling.ts` (pi v1.5.0,
`f9a26365`), line 40:
`typeof schema.type === "string" ? [schema.type] : Array.isArray(schema.type) ? schema.type : []`.
The membership tests compare each member against a type name, so a non-string
member can never match but does not remove its neighbours.

The port decoded the member into `[]string`, so one non-string element failed
the whole decode and `schemaTypes` returned nil. `isStructuredSchema` then
answered false for `{"type":["object",5]}` and the `anyOf` guard accepted a
union the reference rejects: `{"anyOf":[{"type":["object",5]}]}` built a strict
schema in the port and threw `object and array unions are unsupported` in the
reference.

`schemaTypes` now decodes the array into raw members, keeps the ones that are
JSON strings, and ignores the rest, which answers identically for every
membership test. The string form and a `type` that is neither a string nor an
array keep their previous answers. Two decode quirks are handled explicitly
because `encoding/json` decodes a JSON `null` into a Go string as `""` with no
error: a `type` of `null` previously produced the single type name `""`.

Tests: `TestSchemaTypesKeepsStringsFromAMixedArray` and
`TestMixedTypeArrayIsAStructuredUnion`, whose plain-object variant is the
control that both implementations reject.

### D430

**Only a JSON string becomes a text block for custom-message content.**

Reference: `packages/coding-agent/src/core/messages.ts` (pi v1.5.0,
`f9a26365`), line 163:
`typeof m.content === "string" ? [{type:"text", text: m.content}] : m.content`.
`typeof null === "object"`, so a null content passes through and adds nothing.

The port decoded the member into a Go string first, and `encoding/json` decodes
a JSON `null` into a string as `""` without an error, so a null content became
one empty text block: `ConvertToLlm` on `{"customType":"note","content":null}`
produced `[{"type":"text","text":""}]` where the reference produces no block.
That stray block reached every following request.

`customContentToBlocks` now requires the raw member to start with a quote before
treating it as string content, then falls through to the block path and finally
to the raw-text fallback. An empty string is still string content, as it is
upstream.

Tests: `TestCustomContentNullAddsNoBlock` (null, empty string, plain string and
block content) and `TestCustomMessageNullContentReachesNoBlock` (the converted
request carries no block).

### D431

**A null identity version reads as absent, not as an explicit empty version.**

Reference: `packages/ai/src/utils/identity.ts` (pi v1.5.0, `f9a26365`), line 63:
`identity?.version ?? PI_AI_VERSION`. `??` treats `null` like absent, so
`{"version":null}` renders the default version while `{"version":""}` renders an
empty one.

The port's decoder set `VersionSet` for any present `version` member, including
JSON null, so a stored null read as the explicit empty version and
`FormatUserAgent` emitted `pi/ (linux; ...)` with no version at all.
`isJSONNull` now keeps that member absent, and the explicit-empty case stays for
`""`, which is what `VersionSet` exists for.

A second null case in the same decoder is left alone deliberately:
`{"userAgent":{"mode":"custom","custom":null}}` reads as an empty custom string,
where the reference passes a null `custom` through. Neither value is a string a
header can carry, so there is no observable difference worth a special case.

Tests: `TestIdentityNullVersionUsesTheDefault` (null uses the default, `""`
stays explicit, a real version still wins).

### D432

**The unknown-action reply bounds the value it echoes.**

`set_goal` echoes a rejected action back to the model so it can retry with a
legal one. `goalUpdate` interpolated that value whole, so a 100,000-character
action produced a 100,057-character reply: the model's own malformed input
spent context to be read back verbatim.

The sibling command path already bounds the same echo: `command.go` prints
`Unknown subcommand "…"` through `TruncateObjective(trimmed, 20)`. `goalUpdate`
now uses the same bound, which also flattens whitespace and keeps the quoting
intact. A short typo is still shown as written.

The tool path bounds nothing extra: `coding/goalcontroller.go` rejects an
unknown status before dispatching, so this reply reaches the model only when
the machine is driven directly. It is fixed at the machine because that is
where the echo is written, and because the next caller should not have to
remember the rule.

The goal feature has no upstream counterpart, so there is no reference to cite.

Tests: `TestUnknownActionReplyIsBounded` and
`TestUnknownActionReplyKeepsAShortValue`.

### D433

**`FooterTruncate` returns a text that already fits.**

Reference: `packages/tui/src/utils.ts` (pi v1.5.0, `f9a26365`),
`truncateToWidth` lines 1192-1205, which `footer.ts` calls. When the ellipsis
does not fit (`ellipsisWidth >= maxWidth`) it first returns the text unchanged
if the text itself fits, and only then clips the ellipsis.

The port short-circuited every `maxWidth <= 3` to `"..."[:maxWidth]` before any
width check, so a fitting footer value became dots:

| text | width | reference | port before |
|---|---|---|---|
| `ab` | 2 | `ab` | `..` |
| `a` | 2 | `a` | `..` |
| `a` | 1 | `a` | `.` |
| `` | 2 | `` | `..` |
| `abc` | 3 | `abc` | `...` |

`FooterTruncate` renders the footer's cwd basename at 25 columns and the joined
status line at `min(80, width)`, so a narrow terminal reaches that branch. The
fix applies the fits-check first, in the reference's order; texts wider than the
budget still collapse to the ellipsis (`日本語` at 2 is `..` in both).

`tui.TruncateToWidth` already ports this branch correctly but emits ANSI resets,
which the footer's plain strings cannot carry, so the plain helper stays and
gains the missing check.

Tests: `TestFooterTruncateKeepsFittingText` (fitting and non-fitting cases at
widths 1-4, plus a CJK case).

### D434

**The loaded-resources listing sorts with root collation.**

Reference: `modes/interactive/interactive-mode.ts` (pi v1.5.0, `f9a26365`):
`formatScopeGroups` lines 1778-1787 sorts a group's paths, its package sources
and each package's paths with `a.localeCompare(b)`, and `formatCompactList`
lines 1888-1893 sorts its labels the same way.

The port used `sort.Slice`/`sort.Strings`, i.e. UTF-8 byte order, so five of six
corpora list in an order the reference never produces:

| input | reference | port before |
|---|---|---|
| `a/b.md`, `a/B.md`, `a/c.md` | `a/b.md`, `a/B.md`, `a/c.md` | `a/B.md`, `a/b.md`, `a/c.md` |
| `Zebra.md`, `apple.md`, `Banana.md`, `cherry.md` | `apple.md`, `Banana.md`, `cherry.md`, `Zebra.md` | `Banana.md`, `Zebra.md`, `apple.md`, `cherry.md` |
| `a/b/c.md`, `a/b-c.md`, `a/b_c.md`, `a/b.c.md`, `a/b1.md` | `a/b_c.md`, `a/b-c.md`, `a/b.c.md`, `a/b/c.md`, `a/b1.md` | `a/b-c.md`, `a/b.c.md`, `a/b/c.md`, `a/b1.md`, `a/b_c.md` |

D257 already settled this question for model and footer ordering by choosing
`golang.org/x/text/collate` root collation over byte order or a host locale;
this call site was missed. The same collator now sorts the group paths, the
package sources, the per-package paths and the collapsed label list. Root
collation reproduces `localeCompare` on all six corpora (0 diffs), including
case folding and `ä`. `sort:false` callers keep their discovery order.

Reachable from the expanded `/loaded` listing
(`coding/interactive/loadedresources.go:314` and `:337`).

Tests: `TestFormatScopeGroupsUsesLocaleOrdering`,
`TestFormatCompactListUsesLocaleOrdering`.

### D435

**The working indicator's cache share rounds halves like JS `toFixed`.**

`cacheShare` (`coding/interactive/statusindicator.go:165`) is pier's own display
(D416), so there is no upstream string to match. The question is internal
consistency: every other one-decimal or fixed display in this module formats
through `ai.JSNumberToFixed`, which follows JS `toFixed`
(upstream `modes/interactive/components/footer.ts:27-29`, `:162`). `cacheShare`
used `strconv.FormatFloat(share, 'f', 1, 64)`, and Go rounds halfway cases to
even.

Over `cacheRead` 1..3 and `in` 1..2000, twelve values differed; nine were
halfway cases:

| in | cacheRead | port before | JS `toFixed(1)` |
|---|---|---|---|
| 16 | 1 | `CH6.2%` | `CH6.3%` |
| 32 | 2 | `CH6.2%` | `CH6.3%` |
| 80 | 1 | `CH1.2%` | `CH1.3%` |
| 400 | 1 | `CH0.2%` | `CH0.3%` |
| 1600 | 100 | `CH6.2%` | `CH6.3%` |

Reachable whenever `2000*cacheRead/in` is an odd integer. The other three
differences are the deliberate `> 100` clamp, which stays. The share now formats
through `ai.JSNumberToFixed`; the clamp and the empty cases (no cache activity,
no counted input) are unchanged.

Tests: `TestCacheShareRoundsHalvesLikeToFixed`.

### D436

**A rendered tool path becomes a clickable file link.**

Reference: `core/tools/render-utils.ts` (pi v1.5.0, `f9a26365`),
`renderToolPath` lines 170-180 returns
`linkPath(theme.fg("accent", shortenPath(value)), value, cwd)`, and `linkPath`
lines 15-19 returns the styled text when `getCapabilities().hyperlinks` is off
and otherwise wraps it in `pathToFileURL(resolvePath(rawPath, cwd)).href`.

The port implemented only the capability-off branch: `RenderToolPath` accepted
`cwd` and never used it, so output was byte-identical whether the terminal
reported hyperlinks or not, and a path in the transcript was never clickable
while markdown links beside it were.

The fix resolves the path against `cwd`, converts it with
`coding.PathToFileURL` (already present and byte-identical to Node's
`pathToFileURL` on seven cases including `#`, `?`, `%`, `+`, `[` and non-ASCII),
and wraps the styled text with `tui.Hyperlink`. With hyperlinks off the output
is unchanged, so terminals without support see the same bytes as before.

Reachable from the `read`, `write`, `edit` and `ls` renderers.

Tests: `TestRenderToolPathLinksWhenHyperlinksAreOn`.

### D437

**An image-only queued message still clears its dock-banner entry.**

Reference: `core/agent-session.ts` (pi v1.5.0, `f9a26365`) line 1141 guards
the dequeue removal with `if (messageText)`. A queued message with no text
(images only) records `""`: `contentText(content, "")` returns `""` for a block
list with no text block, and `_queueSteer` at line 2324 pushes that value. The
guard then skips removal, so the entry survives the `message_start` that
delivers it and `pendingMessageCount` (line 2499) never returns to zero: the
dock banner keeps showing a message already in the transcript.

pier drops the empty entry, so the banner clears. The removal is by text, as in
the reference (`indexOf` + `splice`), and an empty entry can only be the one
being delivered, since `Steer` records exactly one entry per queued message.

Tests: `TestQueueDisplayRemovalHandlesEmptyText`.

### D438

**A run start is exclusive, and idle transcript appends are ordered with it.**

Reference: `core/agent-session.ts` (pi v1.5.0, `f9a26365`): `prompt()` checks
`isStreaming` before awaiting `checkAuth` and `_startRun`, and
`recordBashResult` and `sendCustomMessage` check it before appending. On one
event loop the appends cannot interleave with each other, and a second
`_startRun` that slips past the check fails in `agent.prompt` but still runs its
`finally`, which settles the session while the first run continues.

In the port those callers overlap: a goal round or a bash completion runs off
the UI loop while a user prompt runs on it. The session's run start therefore
checks `runActive` in the critical section that sets it, and a start that finds
a run already active fails with the agent's "already processing" error, leaving
the winner's run flag, cancel and idle waiters alone. Clearing them would make
the session look idle between the winner's agent runs (its follow-ups and
retries, where the agent itself is not streaming). Bash results and idle custom
messages decide "append now or defer to the run" and append, to the agent
transcript and then the session, under that same lock, so a run cannot start in
between and two appends land in the same order in memory and on disk. Only the
entry's place is fixed under the lock: on a session with no write queue the
synchronous file write is held and made after the unlock, and any other
synchronous write makes the held ones first, so the file keeps that order.
The run's
end delivers anything deferred after its own flush before clearing the flag.
A prompt flushes deferred messages only while idle, under the same lock. Tree
navigation claims the session under it too, so a run and a navigation never
overlap, and compaction and navigation reload the agent transcript from the
session in one step under it.

Tests: `TestAgentSessionConcurrentAPIKeepsTranscriptAndPersistenceInStep`
(the transcript and the session file diverged in about 8 runs in 20 before),
`TestAgentSessionConcurrentHeavyAPIKeepsTranscriptAndPersistenceInStep`
(compaction, navigation and tool changes mixed in) and
`TestALosingRunStartLeavesTheActiveRunsState`;
`TestIdleBashAppendWritesTheSessionFileOutsideTheRunLock` and
`TestHeldSessionWriteKeepsFileOrder` for the held write, with
`TestFlushWritesIncludesHeldSessionWrites`,
`TestHeldSessionWriteGoesAheadOfANewlyWiredQueue` and
`TestDeferredFlushPanicStillWritesAcceptedEntries` for its edges;
`TestCustomMessageSentAsARunEndsIsNotStranded` for a custom message sent
without a turn, whose "defer to the run's end or append now" decision is made
under the lock too; and
`TestPromptQueuedAsARunEndsIsNotStranded` for a prompt queued as a steer or
follow-up: it queues only while a run is active, decided under the lock, and
the run's end checks for queued messages under the same lock and continues
instead of ending, so a queued message is always taken by the run or finds the
session idle and starts its own. Upstream makes the last queue check and
clears its run flag in one synchronous stretch of its event loop. A custom message that triggers a turn (goal
rounds among them) queues behind an active run or starts one, and a start
that loses to another caller's run queues behind that run instead of failing
(`TestTurnTriggeringCustomMessageIsDeliveredWhenARunStartsFirst`). A prompt
given a streaming behavior does the same, and a prompt whose run did not start
puts back the next-turn messages it took, since upstream refuses a busy prompt
before taking them (`TestPromptWithABehaviorQueuesWhenAnotherRunStartsFirst`).
Follow-ups the goal released go back to the front of the queue when another
caller's run started before their own
(`TestGoalReleasedFollowUpsQueueBehindARunThatStartedFirst`,
`TestRequeuedFollowUpsKeepTheirPlace`).

### D439

**Session and message JSON decode accepts what `JSON.parse` accepts: unpaired
surrogate escapes and duplicate member names.**

Reference: `core/session-manager.ts` and `core/agent-session.ts` (pi v1.5.0,
`f9a26365`) read session lines with `JSON.parse`, which accepts `"\ud83d"` (an
unpaired surrogate escape) and keeps the last value of a duplicate member name;
`JSON.stringify` writes the surrogate back as `\ud83d`. The port decodes session
lines and message content with `encoding/json/v2` for speed (707 ms to 276 ms on
a 55 MB session), and v2's default options reject both forms at the lexer, so
`UnmarshalFileEntry` dropped the entry and `Projection` dropped the message.

The port therefore calls `json/v2` with `jsontext.AllowInvalidUTF8` and
`jsontext.AllowDuplicateNames` on the session-entry decode and on the message
decode path. Both options only admit input that failed before: anything that
already decoded is unchanged, and a message's raw bytes stay byte-identical, so
re-persisting a session the reference wrote keeps its bytes. A Go string cannot
hold an unpaired surrogate, so the decoded text carries U+FFFD while the raw
JSON keeps the escape.

This mattered most for older files: opening a v1/v2-format session migrates and
rewrites it, so the dropped entries were deleted from the user's file rather
than only hidden.

A tool definition carries its own `UnmarshalJSON`, so the rule reaches
`Tool` and `ConstrainedSamplingConfig` too: one tool with a surrogate in its
description otherwise fails its whole system message, dropping the tool set from
the replay.

Test: `TestLoneSurrogateEntrySurvivesMigration` (the entry is gone from the
rewritten file without the options), `TestLoneSurrogateMessageReachesProjection`
(the projected message count is short without them),
`TestDuplicateMemberNameEntrySurvivesLoad`,
`TestSystemMessageKeepsToolWithLoneSurrogate` and
`TestToolConstrainedSamplingAcceptsLoneSurrogate`.

### D440

**`LoadPromptTemplates` takes the trust answer, so project prompts are off by
default for an embedder.**

Reference: pi v1.5.0 `f9a26365` splits this differently. Its
`core/resource-loader.ts` calls `loadPromptTemplates` with an explicit path list
and `includeDefaults: false`, and `core/package-manager.ts` builds that list
inside `if (projectTrusted)`, so the trust filter lives in the caller and the
loader itself never sees `<cwd>/.pi/prompts` when the project is untrusted.

The port has no package manager (out of scope, D41), so the loader resolves the
default directories itself. It therefore takes `ProjectTrusted` in
`LoadPromptTemplatesOptions` and gates only the project directory on it; the
user's prompts load either way, as upstream's do. The zero value is untrusted, so
an embedder that leaves the field alone gets no project commands until it says
otherwise. That is the deliberate divergence: upstream's loader would load them
when handed the path, and the port's cannot tell without being told.

Test: `TestProjectPromptsRequireTrust` (an untrusted project's command was
loaded before the gate, alongside the user's).

### D441/D442

**Work that blocks on the filesystem runs on an off-loop queue and hands its result back, where the reference does it inline.**

Reference: pi v1.5.0 `f9a26365` does this work synchronously in front of the UI.
`interactive-mode.ts showTreeSelector` builds the tree via `buildSessionTree` and
`core/session-export.ts` serializes the branch inside the export handler; its
parsed session entries are already JavaScript objects, so the tree build only
walks them. `agent-session-runtime.ts switchSession`/`fork`/`importFromJsonl` and
`session-manager.ts` delete do their file work inline too, but those are async
`fs` calls in an event-loop runtime that yields between them, so the blocking
part is small. In the port the same operations are synchronous system calls on
the goroutine that paints, and the port keeps the raw line bytes, so it has to
decode each entry's message on every open.

Measured on a 25,583-entry session (53 MB), each on the owner loop: opening
`/tree` took 596 ms and `/export out.jsonl` 887 ms, so the terminal painted
nothing for that long; opening the file for `/resume` took 57 ms, writing the
fork's new file for `/fork` and `/clone` 519 ms, copying an import 22 ms, and a
rename of a session other than the active one 57 ms. The first paint after each
started late by that much. Parity does not outrank responsiveness, so each now
takes an `offloop.Queue` and a `PostToUI` callback: the file work runs on the
queue, the resulting selector, message or status is delivered on the loop, and
the loop keeps painting. For the session commands the rebind (which owns attached
UI state, the MCP manager and the transcript) stays on the loop. A nil queue or
nil `PostToUI` keeps the synchronous path, which is what tests and embedders use,
and the synchronous entry points stay: `switchSession`, `importFromJSONL`,
`forkAtEntry`, `tailSession` and the picker's deleter are what the async paths
fall back to, so nothing depends on a loop that happens to be running.

The three session processes share one queue slot, so a switch, fork, import or
tail started later supersedes an earlier one instead of applying over the session
the user chose; a rename keeps its own slot, because cancelling it would leave the
picker waiting for a report that never comes.

The picker's delete was moved the same way and then put back, and its cause turned
out to be the subprocess itself: in a fullscreen session the confirmation prompt
cleared and nothing else happened, because the worker was parked in a `trash` that
never exited. D443 removes the subprocess, which both frees the loop and makes the
inline path a syscall, so the delete stays inline.

The same commit removes repeated decoding rather than moving it: the tree decodes
each entry's message and its content blocks once (596 ms → 274 ms) and keeps
tool-call arguments raw until a row is formatted (only the visible rows decode
them), and the export skips re-chaining an entry whose stored `parentId` already
equals the previous entry's id (887 ms → 482 ms, 1.84 M → 329 k allocations).
Those two are not divergences: output bytes and tree contents are unchanged, and
the golden fixtures still match.

Tests: `TestTreeSelectorOpenBuildsOffTheOwnerLoop`,
`TestExportCommandRunsOffTheOwnerLoop`, `TestSwitchSessionOpensOffTheOwnerLoop`,
`TestForkSessionWritesOffTheOwnerLoop`, `TestImportCopiesOffTheOwnerLoop`,
`TestRenameOtherSessionOpensOffTheOwnerLoop`, `TestPickerRenameWaitsForItsReport`
and `TestSessionSelectorDeleteFlow` for the inline delete; both synchronous twins,
`TestTreeSelectorOpenWithoutAQueueStaysSynchronous` and
`TestExportCommandWithoutAQueueStaysSynchronous`, pin the fallback.
`BenchmarkTreeOpen` and `BenchmarkSessionExport` pin the cost.

### D443

**Deleting a session unlinks the file; the reference hands it to the `trash`
CLI first.**

Reference: pi v1.5.0 `f9a26365` `session-selector.ts` `deleteSessionFile` runs
`trash <path>` and only unlinks when that fails, so a mistaken delete can be
undone from the desktop trash.

A `trash` that does not exit blocks whoever waits for it. In the port that was
the owner loop: `/resume`'s Ctrl+D froze the terminal with no status and no way
out, and the off-loop version looked like a delete that did nothing, because the
worker stayed inside the subprocess and the result never came back. The reporter
hit both. `DeleteSessionFile` now calls `os.Remove` and reports `unlink`, so the
pick pause is a syscall. A missing file counts as deleted, so a repeated delete
is not an error.

The cost is the recoverability the reference buys: a deleted session is gone,
not in the trash. The picker still asks for confirmation, and the row names the
session it is about to delete.

Tests: `TestDeleteSessionFileDoesNotRunTheTrashCLI` (a `trash` stub on `PATH`
that records being run), `TestDeleteSessionFileMissingFileIsNotAnError` and
`TestDeleteSessionFileReportsAnUnlinkFailure`; the picker flow stays covered by
`TestSessionSelectorDeleteFlow`.

### D444

**The MCP manager a session replacement retires closes on the session queue; the
reference awaits its shutdown before the replacement starts.**

Reference: pi v1.5.0 `f9a26365` `extensions/mcp/index.ts` `reload()` awaits
`session_shutdown` before `session_start` reconnects, and the port's
`coding.ReloadMCPExchange` did the same: `manager.Close(ctx)` inline, then the
new manager.

The port's rebind runs on the owner loop, and closing one stdio server that
ignores stdin close and SIGTERM costs the transport's full sequence: 500 ms of
stdin-close grace, then SIGTERM, then 2000 ms before SIGKILL
(`mcp/transport_stdio.go`). Measured end to end on a `sh -c 'trap "" TERM; sleep
3600'` server: `Close` 2.502 s, `ReloadMCPExchange` 2.503 s, so every session
switch froze the UI for 2.5 s per such server. The user's own machine produced
exactly this class of hang once, with `trash` never exiting (D443).

Nothing waits on the answer. The replacement connects from the re-read config
independently, and `wireMcpManager` ignores callbacks from a manager that is no
longer attached, so a late close cannot disturb the new session. The cost is a
brief overlap in which both managers exist: a hung server is being killed while
its replacement starts, and a healthy one closes in microseconds. The close runs
inline only when there is no queue, which is a test app and also its only writer
(D442).

Tests: `TestMCPReplacementDoesNotWaitForTheClose`, which blocks in the transport's
`Close` and fails if the rebind waits for it.

### D445/D446/D447/D448/D449/D450

**Stored session text is sanitized wherever the port shows it or seeds an editor with it; the reference renders it verbatim.**

Reference: pi v1.5.0 `f9a26365` interpolates these strings as they are:
`components/session-selector.ts:466` puts `shortenHomePath(session.cwd)` into the
row and `:818` seeds the rename editor with `session?.name`;
`components/tree-selector.ts:747` interpolates `flatNode.node.label`;
`components/user-message.ts:47` builds its Markdown from `this.text` unchanged
(and the Markdown renderer forwards escape sequences, verified by rendering one
through `tui.NewMarkdown`); `components/footer.ts:165` draws
`formatCwdForFooter(...)` without sanitizing, guarding only the extension
statuses; `core/tools/render-utils.ts:107` builds a collapsed argument preview as
`` `${key}=${JSON.stringify(value)}` ``, where the value is safe by accident
because `JSON.stringify` escapes controls but the key is not;
`interactive-mode.ts:6776` prints `Session name: ${currentName}` and `:6791` prints
`Session name set: ${displayName}`.

Every one of those strings comes from somewhere pier does not control: a cwd, a
path and a name live in the session JSONL header and records, a tree bookmark
label lives in the same file, a replayed user message is a stored transcript
entry, and a tool call's argument keys are model output that also persists there.
A shared, imported or planted session file therefore chooses bytes the reference
draws directly, so the transcript executes what they contain: `\x1b[2J` clears the
screen and `\x1b]52;c;…\x07` writes the clipboard. The footer needs no command at
all, because it is always visible, so merely opening the session is enough.

The port applies its rule for untrusted terminal text (D342, D422) at each seam
and drops the sequences instead, including in the collapsed MCP frame header and
in the name that seeds the rename editor. An unrecognized message role takes the
row's default branch too, but is not reachable from a stored message.

Tests: `TestSessionListSanitizesStoredCwd`,
`TestTreeRenderSanitizesStoredRowFields`, `TestUserMessageSanitizesStoredText`,
`TestStoredSessionNameIsSanitized`, `TestFooterLineSanitizesStoredCwd`, and
`TestStoredSessionTextRendersOnlyThemeEscapes`, whose `mcp call header` case
covers the argument keys (D449).

### D451

**Selection lists sanitize their item text; the reference draws it verbatim.**

Reference: pi v1.5.0 `f9a26365` `components/select-list.ts` renders
`item.label || item.value` and the description as given, which is what the port
did too.

The reachable path is `@`-completion. A cloned repository can contain a file whose
name carries escape sequences (Linux permits any byte but `/` and NUL), so the
suggestion list draws attacker-chosen bytes while the user types, and `ESC[2J` or
an OSC 52 clipboard write executes without the user selecting anything. Other
providers fill the same list with project skill and command text.

Only the display is sanitized, following D342/D422: `item.Value` stays exact,
because callers insert it as a path. D452 closes the editor's own path by
sanitizing on entry: layout and cursor arithmetic run over the buffer and 76
goldens pin its bytes, so the sanitizing happens where the text enters.

Tests: `TestSelectListSanitizesItemText`.

### D452

**The editor sanitizes text on entry, so its buffer never holds a raw escape
sequence; the reference inserts what it is given.**

Reference: pi v1.5.0 `f9a26365` `editor.ts` inserts the text its API is handed and
draws the buffer as-is. The port now strips escape sequences in `normalizeText`
(which `SetText`, `InsertTextAtCursor` and the paste path already funnel through)
and in `applyCompletionResultLocked`, which installs the whole lines a provider
returns.

The buffer is a terminal sink: the editor draws it directly. Text reaches it
without a keystroke in two ways. A completion can insert a file name from disk,
and a cloned repository can hold one with escape sequences; a paste can carry
them as raw bytes, though the port's paste path already filtered control
characters, so only the programmatic paths were open. Keystrokes cannot produce a
raw ESC, which is why the buffer had been assumed safe.

Sanitizing on entry rather than at render time is the point: layout, cursor
mapping, selection and highlighting all run over the buffer, so a display-layer
fix would move every column, and 76 goldens pin the current bytes. The cost is
that a completed name containing escapes no longer matches the file exactly; such
a name is unusable through a completion either way, and the buffer stays
editable.

Tests: `TestEditorSanitizesTextOnEntry`, one case per entry point.

### D453

**A failed output spill publishes no full-output path.** When a tool result is
truncated, pier appends `[Output truncated. Full output: <path>]` and spills the
whole output to a temp file. If a write to that file fails — ENOSPC on a tmpfs
is the expected case, which is why D161 sweeps this scratch at all — upstream
keeps the path it already returned, so the model reads a partial file as the
complete output. pier discards the file on the first write failure and reports
no path, keeping the truncation notice and the retained tail.

`Reference:` pi v1.5.0 (f9a26365) `core/tools/output-accumulator.ts`
`ensureTempFile` assigns `this.tempFilePath` before writing the buffered chunks,
and the writes go to a Node stream whose `error` event nothing listens for, so
`fullOutputPath` is returned either way. In Go the write error is synchronous,
so the port had already recorded it (the executor kept it in a `tempErr` it never
read) and only had to stop publishing the path.

The latch matters: after a failed spill, a later `Snapshot` or `Finish` must not
create a second file for output that is no longer buffered, which would be an
empty file offered as the full one.

`Test:` `TestOutputAccumulatorDropsAFailedSpill` (buffered backlog and streamed
chunk) and `TestBashExecutorDropsAFailedSpill`.

Amended for pi v1.7.0 (`fb0fe823`): upstream now also drops a failed file and
reports `fullOutputError` (`bash-executor.ts`, `output-accumulator.ts`
`fullOutputFile`), which pier surfaces in the bash footer, details, RPC result,
recorded message and renderers. The drop itself remains pier's earlier
behavior; `TestBashExecutorDropsAFailedSpill` also pins the reported reason.

### D454

**A rewritten file is published by a rename.** `trust.json`, `mcp.json`,
`auth.json`, `keybindings.json`, settings, the crash and debug logs, the
`/export` target and a whole-file session rewrite are produced by writing a temp
file beside the target, syncing and closing it, then renaming it into place. A write that fails partway therefore leaves the previous
content readable.

`Reference:` pi v1.5.0 (f9a26365) `core/private-file.ts` and
`core/agent-session.ts` publish with `writeFileSync`, which truncates the
destination before writing it. A full disk, a device error, or a killed process
inside that window therefore leaves an empty or half-written file — for a
session rewrite that is the whole transcript, and for `mcp.json` it is
hand-written configuration.

The port keeps the previous behavior on success: the same bytes, the same
owner-only `0600` mode, and no leftover temp file (`createTemp` + rename). The
temp name carries a `.tmp` suffix, so a crashed write cannot leave something
`/resume` might read as a session.

The mode argument keeps `os.WriteFile`'s meaning (it applies on creation, so the
umask still decides), which is why the project settings file stays `0666` masked
and `keybindings.json` stays `0644` rather than becoming owner-only.

One consequence is deliberate: a directory that forbids creating the temp file
now fails the write instead of falling back to truncating the target. Failing
loudly keeps the old data; the alternative is the data loss this row exists to
prevent.

A symlinked target is written through, as `writeFileSync` does: the rename
replaces the file the link points to and the link stays, so a dotfiles-managed
`settings.json` keeps working.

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

`FindWordBackward` and `FindWordForward` take UTF-16 code-unit offsets, like the
pin's functions. A caller contract that the editor already honours is that the
cursor sits on a code-point boundary; a cursor that does not (inside a
supplementary code point) is now normalized to that code point's end before
segmenting, so the result is always a valid offset in `[0, len]`.

`Reference:` pi v1.5.0 (f9a26365) `packages/tui/src/word-navigation.ts` slices
`text.slice(0, cursor)`, so a mid-pair cursor hands `Intl.Segmenter` a lone
surrogate — half a code point, which has no representation in Go's strings and
no defined segmentation. Its answers there are incidental: `🇯🇵 flag` at cursor 1
moves forward to 4 and backward to 0.

Pier previously answered `-1` for the backward case, because
`byteOffsetForUTF16Index` rounds such a cursor up to the next rune while the
cursor value stayed behind it. A caller slicing with the raw result would have
panicked. D399's claim that word navigation matches at every grapheme boundary
still holds and is unchanged by this row; a differential over 1180 (text,
cursor) pairs now differs only for cursors inside a surrogate pair, plus the
dictionary-run case D399 records.

`Test:` `TestWordNavigationNormalizesItsCursor`.

### D456

**A model-refresh failure list is sorted, because the reference's order is
completion order.**

A "Could not refresh …" message names the providers whose catalog refresh
failed. The reference registers each failure in a `Map` from inside the
concurrent `Promise.all` refresh (`packages/ai/src/models.ts:603`) and then lists
that map's keys, so the order is whichever provider failed first and changes from
run to run. The port returns a Go map (`ModelsRefreshResult.Errors`) and sorts
the keys in `errorProviders`, so the same failure set always produces the same
message, which is also what the tests can assert.

`Test:` `TestModelRefreshErrorProvidersAreSorted`.

### D457

**Two partial tool-argument values are approximated while they stream.**

Both are visible only in the partial arguments the UI shows between deltas, and
both correct themselves on the next delta; completed arguments always come from
the full text, so a tool never receives either.

A string that ends inside a surrogate pair: the reference keeps the half it has
and stringifies it as an escape (`\ud83d`), a Go string cannot hold a lone
surrogate, and the port writes U+FFFD. A number the reference rejects outright
(`01`, `.5`, `1.`, `+1`): it reports no partial value, while the port salvages
what it can (`01` reports 1), which keeps the field visible instead of blanking
it.

The same constraint reaches the completed arguments, so a model that emits half
a surrogate pair in its tool arguments hands the tool U+FFFD where the reference
hands it the preserved code unit.

`Test:` `TestStreamingJSONPartialApproximations`,
`TestToolCallArgumentsReplaceLoneSurrogates`.

### D458

**An MCP tool's schema is completed and re-serialized, so its keys are sorted.**

`Reference:` `packages/mcp/src/input-schema.ts` `normalizeMcpInputSchema`, pi
v1.5.2 (b4afdddf). It returns `{...schema, type, properties}`, keeping the
server's key order and appending the two it fills in.

The port completes the same two fields, but round-trips the object through a Go
map (`coding/mcpruntime.go` `mcpToolParameters`), so the keys come out sorted
instead of in server order. A JSON object is unordered and every provider parses
it as one, so only the bytes differ, and sorting is stable where the server's
order is arbitrary. Keeping the server's order would need an ordered map for a
field whose order nothing observes.

`Test:` `TestMcpToolParametersCompleteTheSchema`.

### D459

**The Anthropic thread prefix hash is canonical JSON, not the reference's
stringify.**

`Reference:` `packages/ai/src/api/anthropic-messages.ts` `hashThreadPrefix`, pi
v1.5.2 (b4afdddf). It hashes `JSON.stringify` of the request settings and the
messages the server holds, so its hash depends on member order.

The port (`ai/anthropic_threads.go` `hashAnthropicThreadPrefix`) parses the same
values and hashes a canonical form with sorted keys through `ShortHash`, keeping
the normalization upstream relies on: `cache_control` members are dropped and a
string `content` counts as one text block. The hash never leaves the process; it
is stored beside a session's thread and compared only with a request the port
built itself, so both sides always come from the same encoder. The result is the
semantically correct answer where the reference's byte hash would treat a
reordered message as changed.

`Test:` `TestAnthropicMessageThreadsPrefixHashNormalization`.

### D460/D461/D462/D463/D464

**A diagnostic that carries text pier did not write is sanitized before it is printed.**

Reference: pi v1.5.2 (b4afdddf). Every one of these paths prints a string from
outside the program to a terminal that is only showing a diagnostic:
`cli/auth-login.ts` and `components/login-dialog.ts` print the device flow's
`user_code`, the authorization URL's `instructions`, and an info event's `message`
and link labels exactly as the server sent them; `cli/auth-logout.ts` lists the
stored provider ids from `auth.json` verbatim when the named provider has no
credential; `cli/list-models.ts` prints the `provider` and `model` columns as they
arrive from configuration; `modes/print-mode.ts` writes the request's failure
message to stderr, and that message carries the provider's HTTP body verbatim (up
to the truncation cap); and `cli/` reporting with `core/mcp/config.ts` prints
warnings and errors before any renderer runs, where an invalid MCP server name
keeps its own bytes (`coding.validateMcpServerConfig` quotes it raw).

Any of those can carry `ESC]0;title BEL` or `ESC[2J`, so a provider, a catalog
entry, a repository's `.pi/mcp.json` or a shared session file can retitle the
window, emit an OSC 8 hyperlink over its own text, or erase the screen while the
user is signing in, asking which credentials exist, listing models, or reading an
error.

The port runs the message through `tui.SanitizeUntrustedText` (D342, D422) at each
seam. `FormatCLIDiagnostic`, `FormatCLIError` and `FormatCLIWarning` in
`coding/clidiagnostics.go` are the single CLI choke point, because every CLI line
goes through one of them, and pier's own messages carry no controls to change.
For `--list-models` the column widths are measured on the sanitized text so they
stay aligned, while sorting and filtering still use the raw values so the order
matches upstream. stderr is a diagnostic channel; stdout carries the model's
answer and stays raw, because it is data that users pipe into other programs.
`--json` mode is unchanged: encoding already escapes the controls. Ids and
messages without control characters render unchanged.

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

`Reference:` the new-version notification (`showNewVersionNotification`) and the
update check, pi v1.5.2 (b4afdddf). The card prints the fetched release's version
as text and its page as an OSC 8 hyperlink target and label, all straight from
the check's response, so a control character in either one retitles the terminal
of a user who is only being told an update exists.

The port passes both through `tui.SanitizeUntrustedText` (D342) and frames the
link through `webLink`, which falls back to plain text when the value is not a
web URL. A real version and release page carry no control character, so
the card is unchanged.

`Test:` `TestStoredSessionTextRendersOnlyThemeEscapes/update_notice`.

### D466

**The LaTeX renderer normalizes without the regexp engine.**

`Reference:` `packages/tui/src/latex.ts` (`renderLatex`,
`normalizeScriptValue`, the layout-line whitespace collapse), pi v1.5.2
(b4afdddf). Rendering the same input showed the port five times slower than the
pin: `x^{^{...y...}}` with 200 nested scripts took 9.51 ms/op against 1.90 ms,
and depth 1000 took 237 ms against 51.6 ms. Two regexps owned the profile:
`\s*([=+-])\s*` in `normalizeScriptValue`, which nested scripts re-apply to the
accumulated value at every level, and `[ 	]+` per layout line, which the
backtracker made the single largest item in a display render.

Three scans replace them, each pinned to the regexp it replaces:
`normalizeScriptValue` returns early when the value holds no `=`, `+` or `-` and
otherwise scans bytes, dropping whitespace runs that touch a relation character
(Go's `\s` is `[\t\n\f\r ]`, so `\v` stays); the `canUseLayout` scan runs only
in display mode, matching upstream's `display && canUseLayout` short-circuit;
`collapseWhitespaceRuns` scans `[ \t]+`. Rendering is unchanged: the golden
corpus regenerates byte for byte.

Measured on linux/amd64 (Go 1.27.3) against Node 26.10.0 running the pin:
nested scripts depth 200 fell from 9.51 ms to 0.30 ms (reference 1.90 ms), depth
1000 from 237 ms to 7.6 ms (reference 51.6 ms, which throws a `RangeError` at
depth 2000), the aligned display block from 5.15 us to 2.53 us (reference
3.82 us), and the inline formula from 3.98 us to 2.47 us (reference 6.0 us). The
display layout path stays superlinear (depth 1000 renders in 79 ms) because it
composes layout nodes per level; the reference cannot finish that input at all.

`Test:` `BenchmarkRenderLatexNestedScriptsInline`/
`BenchmarkRenderLatexDisplayMath`/`TestNormalizeScriptValueMatchesTheRelationRegex`/
`TestCollapseWhitespaceRunsMatchesTheWhitespaceRegex`.

### D467

**A concrete color keeps fractional channels until it is written.**

`Reference:` `packages/tui/src/colors.ts` (`colorToRgb`, `mixColors`,
`colorToHex`, `colorAnsi`, `rgbToAnsi256`) and `packages/tui/src/oklab.ts`
(`linearSrgbToRgb`), pi v1.5.2 (b4afdddf). Upstream's `colorToRgb` returns the
rounded channels of an OKLCH color but the stored channels of an RGB color, and
a mix leaves those fractional; `mixColors` interpolates them and only the hex
formatter and the ANSI writers round.

Pier's `RgbColor` is integer because terminal replies, ANSI codes and image
metadata are, so `ColorToRgb` rounded every channel before anything else read
it. A chained sRGB mix therefore used 128 where the reference uses 127.5 and
reached `#c04040` where the reference reaches `#bf4040`, and the OKLCH/OKHSL
conversions and the 256-color downgrade read the rounded channel.

`colorToRgbChannels` now mirrors upstream's `colorToRgb` exactly: indexed is the
palette entry, RGB is the stored channel (possibly fractional), OKLCH is
gamut-mapped and rounded by `linearSrgbToRgb`. `MixColors` in the sRGB space,
`ColorToOklch`, `ColorToOkhsl`, `ColorToHex`, `colorAnsi` and `rgbToAnsi256`
read that form, so a fractional channel survives to the write step, and
`rgbToAnsi256` compares the fractional channels the way the reference does (a
channel of exactly 47.5 stays in the cube's first cell). `ColorToRgb` stays the
integer view.

A side-by-side run over 8700 records (an OKLCH grid, all 256 indexed colors,
fractional RGB fixtures, three mixes each) matched exactly after the change; the
8 remaining records are grays whose hue is `atan2` of a ~1e-16 chroma, where the
last bits of the matrix arithmetic differ between engines, so the tests compare
an achromatic hue only when the chroma is meaningful.

`Test:` `TestSrgbMixingKeepsUnroundedChannels`/
`TestFractionalChannelsSurviveConversion`/`TestColorGoldensMatchTheReference`.

### D468

**An assistant message read without a usage object is re-serialized with a zero
one.**

Reference: pi v1.5.2 (b4afdddf) builds every `AssistantMessage` with a `usage`
object (`ai/types.ts`, `agent-loop.ts`), so the field is always present in a
message it writes. Pier models usage as a struct field
(`ai.AssistantMessage.Usage`), which the struct tags always emit, so a message
read from a hand-edited or foreign session file without `usage` gains
`{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{...}}`
when it is re-serialized (the debug log and any code that marshals context
messages). Dropping the field would need a custom marshaler over the assistant
message's field order, which persisted sessions depend on byte for byte, for a
shape upstream never writes.

Test: `TestAssistantMessageAlwaysCarriesUsage`.

### D469

**A package source filter set through the API is written with its keys sorted.**

Reference: pi v1.5.2 (b4afdddf) `core/settings-manager.ts` stores package sources
as JavaScript objects, so `setPackages([{source: "pkg-b", skills: ["s"]}])`
persists the keys in that order. Pier's `SetPackages` and `SetProjectPackages`
take `[]any`, so by the time the writer sees a filter it is a Go map and the
encoder sorts its keys. Nothing in pier sets packages (the package manager is out
of scope), and a faithful fix needs an order-preserving input such as raw JSON or
an ordered object, which changes the public API, so the current shape is pinned
instead. A settings file that already carries a filter keeps its key order: the
save path re-uses the file's element order (D468's neighbour).

Test: `TestSettingsPackageFilterKeysAreSorted`.

### D470

**The alt-screen keeps a clamped line's trailing reset; upstream drops it.**

Reference: pi v1.5.2 (b4afdddf) `tui-alt-screen.ts` appends the line reset and
then clamps an over-wide line, so the clamp discards the reset and any trailing
style close. The next row is written as `ESC[<row>;1H` + `ESC[2K` + content, and
`ESC[2K` erases with the current background, so the whole row picked up the
leaked color: the line above the editor's working-status border turned a frame
color after a resize. Pier clamps first and applies the resets last, so the
reset survives. The alt-screen cases whose lines would be clamped (`verbatim`
cases such as `copy-wide-chars`) keep every line under the width, so the replay
compares their write streams in full.

Tests: `TestAltScreenOverWideClampKeepsLineReset`,
`TestAltScreenDeferredReplayClampKeepsLineReset`, `TestAltScreenAgainstUpstreamGolden`.

### D471

**A single-line input strips escape sequences from a paste; the reference pastes
what it is given.**

Reference: pi v1.5.2 (b4afdddf) `components/input.ts` `handlePaste` removes the
newlines and carriage returns and expands tabs, then installs the rest verbatim,
and `Input.render` draws the value as-is. The value is therefore a terminal sink
that a paste can reach without a keystroke: copying text out of a transcript or a
file and pasting it into the rename dialog or a search box delivers whatever
escape sequences the source held (an OSC 52 clipboard write, a CSI 2J clear).
Pier runs the pasted text through `tui.SanitizeUntrustedText` after the newline
and tab handling, the rule the editor already applies on entry (D342, D452);
typed text is unaffected because a keystroke cannot produce a raw ESC. The cost
is that a pasted name holding escapes no longer matches its source exactly, which
the editor's row already accepts.

Test: `TestInputPasteCannotEmitTerminalControls`.

### D472

**`-e`/`--extension` is parsed and then reported as ignored, because this build
loads no extensions.**

Reference: pi v1.5.2 (b4afdddf) `cli/args.ts` `parseArgs` collects `-e`,
`--extension`, `-ne` and `--no-extensions` into `extensions`/`noExtensions` and
the session loads the named extensions. Extension mechanics are out of scope in
`AGENTS.md`, so pier accepts the flags (an `-e` path must never fall through to
`unknownFlags` and become the first message to the model, and `-ne` asks for
fewer of something that does not exist, so it stays quiet) and adds one warning
diagnostic for each `-e` value: `Ignoring -e <value>: this build loads no
extensions.` A missing `-e` value is an error rather than upstream's
`unknownFlags` fall-through. The warning is a deliberate difference from the
reference's silent acceptance, and it is the only diagnostic pier adds during
parsing.

Test: `TestExtensionFlagsAreReported` and `TestParseArgsMatchesReference`.

### D473

**The compaction summary sorts its file lists with a comparison sort.**

Reference: pi v1.5.2 (b4afdddf) `core/compaction/compaction.ts`
`computeFileLists` orders the read-only and modified paths with
`Array.prototype.sort`, and V8's sort is O(n log n). The port's `sortStrings`
was an insertion sort, which is O(n²) on the thousands of paths a long session
tracks. D379 caps the lists a summary prints, but the cap runs after the sort,
so every compaction and branch summary paid for the full list.

Measured on the same workload (5,000 distinct paths, a third of them edited,
6,667 entries after the modified set grows): `CapFileLists` took 78.3 ms per
finalize before the change, against 2.0 ms for the reference's
`Array.prototype.sort` on the same strings in Node. After replacing the
insertion sort with `sort.Slice` and the same `compareUTF16` comparator the
finalize takes 3.4 ms, including the set building and capping the benchmark
also measures. The output order is unchanged and pinned by
`TestCompareUTF16MatchesEncodedUnits` (supplementary scalar before U+E000,
prefixes, NULs, mixed scripts); the benchmark is
`BenchmarkCapFileListsLongSession`.

Test: `BenchmarkCapFileListsLongSession`.

### D474

**A model resize field set to 0 keeps the default.**

Reference: pi v1.5.2 (b4afdddf) `utils/image-resize-core.ts`
`resizeImageInProcess` merges its options as `{ ...DEFAULT_OPTIONS, ...options }`,
so a model config with `inputLimits.images.resize.maxWidth: 0` (or
`jpegQuality: 0`) passes 0 into the resize and encode steps: a 0 width collapses
the image and a 0 quality re-encodes at the worst setting. `ai.ModelImageResize`
holds plain integers with `omitempty`, so 0 and an absent field decode alike, and
pier's `imageResizeOptionsFor` keeps the default for both. Omitting the key is
the reference's own way to ask for the default, so the only loss is a config that
asked for a degenerate image on purpose.

Test: `TestImageResizeOptionsIgnoresExplicitZeros`.

### D475

**The edit tool diffs only the window around its replacements.**

Reference: pi v1.5.2 (b4afdddf) `core/tools/edit-diff.ts` `generateEditDiff`
walks `getDiffWindows` (a `DIFF_WINDOW_MARGIN_LINES` of 32 around each
replacement, overlapping windows merged) and diffs one window at a time, so the
cost of an edit follows the size of the change. Pier computed
`generateDiffString` and `generateUnifiedPatch` over the whole base and new
content for every edit, a jsdiff Myers diff of both files.

Measured on the same fixture (numbered lines, one 80-byte line changed in the
middle, display diff plus patch): the whole-file path took 0.51 ms at 2,000
lines, 7.43 ms at 20,000 and 36.06 ms at 100,000, against 0.5/0.83/3.7 ms for the
reference's `generateEditDiff` driven from the pinned module. The ported windowed
path takes 0.051/0.171/1.13 ms, including the two whole-text line counts the
reference also does, so it now beats the reference at every size. The display
formatter was extracted from `GenerateDiffString` so both paths share it, and the
edit-tool goldens gained a fixture with two edits far enough apart to split into
two windows and join with one skip marker.

Test: `TestGenerateEditDiffMatchesWholeFileDiff`,
`TestGenerateEditDiffMergesAndSplitsWindows`,
`TestGetDiffWindowsCoversWholeLines` and `BenchmarkEditDiffLargeFile`.

### D476

**The missing-cwd prompt names both directories.**

Reference: pi v1.5.2 (b4afdddf) `core/session-cwd.ts`
`formatMissingSessionCwdPrompt` renders one line, `Session cwd does not exist:
<cwd>`, and both of its callers pass that line as the *label* of a selector whose
options carry the fallback directory ("Continue in <cwd> (asks again next
time)", "Fork into <cwd> (new session ID, original kept)", "Cancel"). Pier's
fallback path (`TrustCrashWiring.PromptForMissingSessionCwd`) is a yes/no
confirm, where the labels say only Yes and No, so the body has to name the
current directory and what continuing means by itself. The interactive selector
path shares the text, so both ask the same question.

The option labels are the reference's verbatim.

Test: `TestMissingSessionCwdPromptExplainsTheFallback` and
`TestMissingSessionCwdOptionsMatchTheReference`.

### D477

**A boolean root schema validates instead of crashing.**

Reference: pi v1.5.2 (b4afdddf) `packages/ai/src/utils/validation.ts` `getValidator`
caches compiled validators in a `WeakMap` keyed by the tool's `parameters`
object. A boolean schema (`true` or `false`, both legal JSON Schema) is not an
object, so `validatorCache.set(true, validator)` throws `TypeError: Invalid
value used as weak map key` before any value is validated: every call of a tool
declared that way fails with that TypeError instead of a validation decision.
Pier compiles the schema like any other, so `true` accepts every value and
`false` rejects every value with `root: no value is allowed here`, and no other
tool behavior changes.

Test: `TestValidateToolArgumentsAcceptsBooleanRootSchemas`.

### D478

**The announcement card omits its bundled image.**

Reference: pi v1.5.2 (b4afdddf)
`packages/coding-agent/src/modes/interactive/components/earendil-announcement.ts`
builds the card with an `Image` component over a bundled asset file. The port
ships no image assets, so the card keeps the surrounding spacers and renders no
image lines; upstream's `Image` component also renders nothing when the
terminal has no inline-image capabilities, so the text shape is the same. The
golden harness removes the reference's `Image` child for the same reason.

Test: `TestEasterComponentsAgainstUpstreamGolden`.

### D479

**The Armin rain effect ends once every column has settled.**

Reference: pi v1.5.2 (b4afdddf)
`packages/coding-agent/src/modes/interactive/components/armin.ts` `tickRain`
clears `allSettled` for every column that is not fully settled and only then
searches for that column's target row. A column whose lowest non-space pixel is
already inside the settled region finds no target, draws nothing, and never
increments `settled`, so the effect reports not-done forever and upstream's
`setInterval` keeps requesting renders at 30 fps for the rest of the session.
Pier treats such a column as complete, so the effect finishes and the owner
loop stops arming frames. The rendered grid is identical, because that column
has nothing left to draw.

Test: `TestArminAnimationCompletes`.

### D480

**The session picker canonicalizes session paths once, not per frame and per keystroke.**

Reference: pi v1.5.2 (b4afdddf)
`modes/interactive/components/session-selector.ts` `getSessionPathKey` calls
`canonicalizePath`, a `realpathSync` walk, from `render` for every visible row
and twice per session from its tree build. The reference therefore resolves the
filesystem on every frame of the picker and on every keystroke of its search
filter.

Pier keeps the same comparison key but caches it per path: `SessionList.pathKey`
reads a map seeded by `SetSessions`, and `buildSessionTree` takes the lookup as
a function. Measured on this tree (Intel N150, `-benchtime 50x`): with 100
sessions and ten visible rows, one `Render` took 69.3 µs and 338 allocations
before and 23.9 µs and 188 after; with 1,000 sessions and the threaded sort, one
`FilterSessions` took 9.02 ms and 31,043 allocations before and 0.78 ms and 1,043
after. The reference's own cost is the per-row `realpathSync` the port removed,
so it pays at least the before figure.

The guard was extended with the same round: `internal/uiblock` now classifies
`filepath.Abs`, `filepath.EvalSymlinks`, `time.LoadLocation` and
`crypto/rand.Read` as blocking, which is how the per-frame canonicalization was
found. The tree build also ignores a parent link whose canonical path is the
session's own, which upstream accepts and then recurses on forever.

Tests: `TestSessionListKeepsPathKeysAcrossRenders`,
`TestSessionTreeIgnoresSelfParent`, `BenchmarkSessionListRender`,
`BenchmarkSessionListFilterSessions`.

### D481

**A diff line whose content holds a JavaScript line terminator keeps its marker.**

Reference: pi v1.5.2 (b4afdddf)
`packages/coding-agent/src/modes/interactive/components/diff.ts` `parseDiffLine`
matches `/^([+-\s])(\s*\d*)\s(.*)$/`. A JavaScript `.` cannot match U+2028,
U+2029 or CR, so the whole match fails on a line whose content contains one and
the reference falls into the context branch: the line loses its `-`/`+` colour
and renders dim, with no intra-line highlight. A file can hold U+2028 inside a
line; the edit tool's own diffs never contain CR, because it normalizes line
endings before diffing.

Pier keeps Go's `.`, which matches those runes, so the line still parses and is
coloured as removed or added. The rendering is the only difference; the marker
column is unchanged.

Test: `TestRenderDiffKeepsMarkersOnUnicodeLineTerminatorContent`.

### D482

**The exported document sorts its theme variables.**

Reference: pi v1.5.2 (b4afdddf)
`packages/coding-agent/src/core/export-html/index.ts` `generateThemeVars` walks
`Object.entries(getResolvedThemeColors(themeName))`, so the CSS custom properties
follow the theme colour record's insertion order: `customMessageLabel` before
`customMessageBg`, `mdCode` before `dim`. Pier keeps the resolved colours in a Go
map, which has no order, so it sorts the names. The declaration set is the same
and CSS does not care about the order of custom properties; only the exported
text differs, and sorting keeps the document deterministic between runs.

The same function treats an empty theme export colour as absent
(`themeExport.pageBg ?? derived.pageBg` upstream, `if themeExport.pageBg != ""`
here), because `GetThemeExportColors` returns empties for "not set"; a theme that
sets `"export": {"pageBg": ""}` therefore gets the derived colour rather than a
blank declaration.

Test: `TestExportThemeVarsAreSorted`.

### D483

**The provider registries list providers sorted by id.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/models.ts` and `packages/ai/src/image-models.ts` keep providers
in a `Map`, so `getProviders()` returns `Array.from(this.providers.values())` in
registration order, and `getModels()` concatenates the providers' models in that
order. A Go map has no insertion order, and the order is not recoverable from
one, so both registries sort by provider id instead: the chat registry already
did, the image registry now does the same.

The result is stable between runs and processes, which registration order cannot
be once the providers come from a map; it differs from the reference's order
wherever registration order is not already alphabetical.

Tests: `TestModelsGetProvidersSortedByID`,
`TestImagesModelsGetProvidersSortedByID`.

### D484

**A missing or mismatched API implementation streams an error instead of throwing.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/compat.ts` `resolveApiProvider` throws
`No API provider registered for api: <api>`, and `wrapStream` and
`wrapStreamSimple` throw `Mismatched api: <model api> expected <api>`, both
synchronously inside `stream()` and `streamSimple()`. Go cannot throw across a
function that returns a stream, so the port returns an error stream carrying the
same message and an error stop reason instead: `apiMismatchStream` in
`ai/apiregistry.go`, and the nil branch of the `GetAPIProvider` lookup in
`coding/providercomposer.go`. Every caller already handles an error event, so no
call site needs a separate failure path.

Tests: `TestAPIRegistryBuiltins`,
`TestComposeModelProviderMissingAPIProviderStreamsError`.

### D485

**An overflowing OpenRouter price keeps the fallback rate.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/providers/openrouter-api.ts` `perMillion` returns
`Number((Number.parseFloat(value ?? "") * 1_000_000).toFixed(6))` whenever the
parsed value is non-negative. A price string that overflows a double
(`"1e999"`, `"Infinity"`) therefore becomes `+Infinity`, which a later cost sum
turns into `NaN` and which `JSON.stringify` writes as `null`, so a session would
lose the accounting it wrote. Pier keeps the fallback rate (`0` for a base price,
the base rate for a tier) when the parsed value is not finite, as it already
does for `NaN`. Every finite price, including the invalid-text prefixes
`parseFloat` accepts, converts identically.

Test: `TestOpenRouterPriceOverflowKeepsTheFallback`.

### D486

**Keybinding conflicts are reported sorted.**

Reference: pi v1.5.2 (b4afdddf) `packages/tui/src/keybindings.ts` `rebuild()`
walks `Object.entries(this.userBindings)` and emits each conflict with its
claimants in that insertion order, so a keybindings file that declares `zzz`
before `aaa` reports `zzz` first.

A Go map has no insertion order to reproduce, and the port reads the file into one
(`map[string][]string`), so both the claimed key and its claimant names are
sorted. Nothing in the tree consumes `GetConflicts` today, so the order is a
diagnostic convenience rather than behaviour a user can observe; the resolved
bindings do keep definition order, which is the order upstream's
`getResolvedBindings` writes.

Test: `TestKeybindingConflictsAreSorted`.

### D487

**`ParseStreamingJSONText` keeps the streaming preview's tolerance.**

Reference: pi v1.5.2 (b4afdddf) `packages/ai/src/utils/json-parse.ts`
`parseStreamingJson`, which parses strictly, then repairs, then falls back to
`partial-json`. Pier's exported helper is the same three steps with its own
partial parser, the one the streaming adapters use to keep a tool call's argument
preview moving. On 458 adversarial inputs (43 documents and every prefix) 42
differ, all malformed: a missing comma is tolerated (`{"a":1 "b":2}` gives
`{"a":1}` where the reference gives `{}`), an invalid escape keeps its text, a
loose number (`{"p":.5}`, `{"plus":+1}`) parses, `NaN` and `Infinity` prefixes
yield `{}` rather than `null`, an unterminated string keeps its trailing
spaces, and an unterminated key drops the member where partial-json keeps the empty
key it read (`{""k"'` gives `{"":"'"}` there and `{}` here). A fuzz corpus of 519
inputs found 154 differences, all in these categories; only two are object-shaped,
and both are named here.

The difference is deliberate. The reference has no caller of `parseStreamingJson`
(grep of `packages/ai/src` finds it in comments only), while the port's adapters
need the tolerant preview, and one function cannot match both references. Matching
it exactly would mean porting the remaining `partial-json` rules and keeping a
second Node-generated corpus for an exported helper nothing in the reference
calls.

Test: `TestParseStreamingJSONTextKeepsItsTolerance`.

### D488

**A loaded session keeps an index, not its payloads.**

Reference: pi v1.5.2 (b4afdddf) `packages/coding-agent/src/core/session-manager.ts`
reads the whole file and keeps every entry object, message bytes included, for
the life of the process. A real session holds one message per turn, so a long one
reaches hundreds of megabytes while only the entries inside the newest
compaction window are ever used.

Pier has loaded entries in a fast path for a while (`sessionLineMeta`, raw
message captured without a structural decode), but every entry still referenced
the file buffer, so the buffer stayed alive and the retained heap was the file
size plus the entry structs.

Now the fast path records each message entry's line range and drops the bytes.
`SessionEntry.raw`/`Message` stay empty for a loaded entry; `payloadReader` reads
the recorded range back with `ReadAt` and `SessionManager.resolveMessages` decodes
it for the projection through the existing per-entry memo. The canonical entries
stay immutable shells: `GetEntry` and the full snapshots (`GetBranch` for a
render/export caller, `GetEntries`) hydrate caller-owned copies, and the branch,
fork and export paths hydrate one entry at a time as they write. The compaction
window, the `role`/conversation checks (`roleKnown`, captured by the scanner) and
the cache-statistics scan therefore never need a message payload in memory.

Measured on the 248MB session
`--home-dat-repos-pier--/2026-10-19T20-31-53-750357137Z_01a155dd-…` (72,114
entries, 811 projected messages; heap from `runtime.MemStats` after `GC`, RSS
from a PTY TUI run and an RPC `--session` run):

| metric | reference layout | index-only |
| --- | --- | --- |
| heap retained after load + projection | 336MB | 95MB |
| RPC resident (steady / peak) | 626MB / 626MB | 330MB / 415MB |
| TUI resident (peak) | 690MB | 415MB |
| load, median of 5 runs on an idle machine | 340ms | 346ms |
| projection, median of 5 runs | 83ms | 92ms |
| `GetEntries` snapshot (72,114 entries) | 10ms | 650ms |
| `--export` resident / time | 2,132MB / 7.1s | 415MB / 3.8s |

The first numbers taken for this row came from one noisy run, and claimed a
faster load (236ms → 186ms). Re-measuring five times per build shows the load is
unchanged: the extra shell bookkeeping and the `debug.FreeOSMemory` call cost what
they cost. The projection pays for 811 payload reads instead of finding the bytes
in memory.

The projected context is byte-identical before and after (`sha256` of the
marshalled messages, `b50ff1d6f4c7a…`): the file bytes, prompts and export output
do not change. A full snapshot is the one place the trade is visible:
`GetEntries` copies every entry's line out of the file (10ms → 650ms on the
session above), because each entry is read from disk instead of keeping the file
resident. The per-entry `pread` version this started as took about 1s; one
sequential pass in aligned chunks brought it down, and the copied lines are what
that caller asked for. The export and fork paths read one entry at a time and do
not build a snapshot.

Two residuals are deliberate. The loader still reads the file once to find its
line boundaries (peak, not steady: streaming the scan is the next step if the
transient matters). And a payload that cannot be read (the session file deleted
under a running session) projects nothing for that entry instead of resurrecting
it, because the bytes are the file.

Tests: `TestLoadEntriesBufferedAllocatesLikeTheFile` bounds what a load retains,
`TestLoadEntriesBufferedParallelMatchesEager` hydrates the shells and compares
them with the eager decode, and `TestLoadEntriesBufferedRejectsInvalidMessageJSON`
pins that the shell path still rejects what the decoder rejects.

### D489

**The HTML export is written as it is produced.**

Reference: pi v1.5.2 (b4afdddf) `packages/coding-agent/src/core/export-html/index.ts`
builds the document as one string: the session payload becomes a base64 string,
`{{SESSION_DATA}}` is replaced inside a copy of the page, and the result is
written in one call. The entries are also taken as one decoded array.

Pier writes the template's two halves around a base64 encoder that streams the
payload, and the payload itself is emitted member by member in the encoded
struct's order, with entries arriving one at a time from
`SessionManager.EachEntry`. Nothing holds the document, and the entries the
export has already written are not kept.

Measured on the 248MB session (72,114 entries, `--export` to HTML, max RSS of the
process): 2,132MB and 7.1s before, 415MB and 3.8s after. The written file is
byte-identical to the previous build's on the same session, including the
member order of a `custom` entry (CR-073), which is why the payload writer marshals
each entry through its pointer receiver instead of a value.

Tests: `TestStreamedExportPayloadMatchesTheDocument` and
`TestExportFromFileMatchesTheInMemoryDocument`.

### D490

**`/tree` says it is opening the tree.**

Reference: pi v1.5.2 (b4afdddf) `packages/coding-agent/src/modes/interactive/interactive-mode.ts`
builds the tree synchronously inside the keypress, so `showTreeSelector` has
nothing to announce: the selector appears before another frame can render.

Pier builds the list off the owner loop (`SelectorWiring.TreeQueue`), which on a
long session takes hundreds of milliseconds, so a silent `/tree` looks like a
dropped keystroke. The status line shows "Opening session tree…" before the work
starts and is cleared when the selector is on screen; an empty session replaces it
with "No entries in session".

Test: `TestTreeSelectorOpenAnnouncesTheOpen`.

### D491

**The cache-statistics seed returns its pages when it finishes.**

Reference: pi v1.5.2 (b4afdddf) `packages/coding-agent/src/core/cache-stats.ts`
walks the session's entry objects, whose message bytes are already in memory
because the reference keeps the whole file resident.

Pier's seed parses every message's JSON off the index shells, off the owner loop,
to keep the per-turn facts the cache-miss accounting needs. Those parses allocate
tens of megabytes on a long session, and Go keeps the freed pages resident: the
seeded session then costs its file twice over even though the facts are small.
The seed now returns the pages once, in its own goroutine, for session files above
4MB. Nothing it installs changes; the entries stay shells.

Measured as the resident size of a TUI run on the same sessions, seed with and
without the return:

| session | before | after |
| --- | --- | --- |
| 28.9MB | 115MB | 97MB |
| 248MB | 357MB | 229MB |

A streamed walk ("one forward cursor over the file instead of a pread per entry")
was implemented twice and dropped both times. For memory it cut the walk's
allocation by 4% (4.0MB against 4.2MB on a 1.6MB fixture) and moved resident size
not at all. For IO it turned 72,114 reads into about 70, and the seed's wall time
on the 248MB session did not move either (1.7s before, 1.7s after): the cost is
parsing every message's JSON for its facts, not reading it. The page return is the
whole win and is a few lines; the remaining lever is that parse, which is a design
question (persist facts, or compute them lazily per notice) rather than IO work.

Test: `TestCacheSeedReturnsItsPagesAfterALargeSession` exercises the >4MB path and
pins that the seed installs every message's facts and leaves the entries lazy.

### D492

**An unset agent directory loads no global MCP config.**

Upstream `loadMcpConfig` joins `options.agentDir` with `mcp.json`
(`extensions/mcp/config.ts`), so an empty directory reads `./mcp.json` in the
process's working directory. No upstream caller passes an empty directory, and
in the port it would load a working-directory file as global configuration,
skipping the trust gate and the "auth is only allowed in the global mcp.json"
rule. The port treats an empty `AgentDir` as "no global config"
(`TestLoadMcpConfigEmptyAgentDirReadsNoGlobalFile`).

### D493

**A replacement session reopens a target that appeared while the outgoing one settled.**

Upstream `agent-session-runtime.ts` awaits `teardownCurrent` before
`createRuntime` opens the replacement's file. The port opens it first, so the
interactive switch can do that file I/O off the owner loop, and the RPC switch
opens it before `installSession` waits. Either way the outgoing run's last
append can create the target after that open. The opened manager then believes
the file is absent, and its first write takes the exclusive claim upstream's
`_persist` uses (`openSync(sessionFile, "wx")`) against a file that is already
there, failing the session with `file exists` (CI run 44230627195).
`SessionFileAppeared` detects that state and the replacement is reopened once
the outgoing session has settled, which also loads the run's settled tail.
Observable behavior matches upstream; only the order of the open changes.

Tests: `TestRPCSwitchReopensATargetCreatedWhileTheOutgoingRunSettles`,
`TestSwitchReopensATargetCreatedWhileTheOutgoingRunSettles`.

### D494

**An MCP call frame shows its elapsed/took time at the bottom.**

The shell renderers (`core/tools/renderers/bash.ts`) and the codemode renderer
print `Elapsed <time>` while a call runs and `Took <time>` once it finishes,
through `core/tools/render-utils.ts` `toolTimerText`. The reference's MCP
renderer (`extensions/mcp/tools.ts` `createMcpToolRenderers`) prints neither, so
a long MCP call, a query that runs for a minute, gave no sign of how long it had
been running. Pier appends the same muted line at the bottom of an MCP call
frame, from the same clock the shell keeps (start on execution, stop on the final
or error result, the tool's recorded `durationMs` winning over the clock for a
replayed frame).

The clock lives under the arguments while the call runs and in the result once
one arrives, so exactly one row shows it, and it repaints at the shell's cadence
(`shellElapsedTick`, 100ms, D238) rather than the upstream one-second tick: the
label prints tenths, so a one-second tick made the number jump a whole second at
a time. An MCP server need not stream a partial result either, so the tool asks
for animation frames from execution start to the final result instead of only
while a partial result is present.

Tests: `TestMcpResultShowsElapsedAndTook` (running without a result, a partial
result keeping one clock row, final and replayed),
`TestMcpRunningCallWithoutPartialsKeepsTicking` (no-result tick, no tick after
the final result), `TestMcpToolTicksTheElapsedLabelAtTenths` and
`TestMcpToolRenderUpstreamParity` (the extra rows are that line and nothing else).

### D495

**A truncated MCP result reports it in the shell's warning card.**

`coding.LimitMcpContent` cuts a long MCP result the way Codex does: the text
starts with `Warning: truncated output (original token count: N)`, then
`Total output lines: M`, then the kept text, and ends with a
`[Full output: <path> (read it with offset/limit)]` line. The reference's MCP
renderer (`extensions/mcp/tools.ts` `createMcpToolRenderers`) prints that text as
ordinary tool output and, while collapsed, a muted `Full output: <path>` row
below it, so the frame read as a wall of prose rather than a warning.

Pier prints the shell's card instead (`core/tools/renderers/bash.ts:70-86`): the
header and the trailing path line leave the body, and one blank line then a
warning-colored `[Full output: <path>. Truncated: 20.0KB limit]` closes the
frame, in both states, since the kept text is still truncated when expanded. The
cut is by bytes (`McpOutputMaxBytes`), and an MCP result is often one very long
JSON line, where a line count says nothing, so the card names the size the way
the shell card's byte branch does. A result whose text carries no header keeps
the card's path-only form.

Tests: `TestMcpTruncatedResultShowsTheShellWarningCard` (header and path line
removed, the size limit, one path, the warning color, both states, each kept line
still shown) and `TestMcpTruncatedOneLongLineReportsTheSizeLimit` (a 40KB
single-line result through `coding.LimitMcpContent`) and `TestMcpToolRenderUpstreamParity` (the card's rows are the only
ones skipped).

### D496

**Pier-only features have their own `/features` selector, and the goal feature is the first toggle.**

pi has no goal feature, so pier's controller, `/goal` and its `get_goal`/`set_goal`
tools are added behavior with no switch: a user who does not want the agent
setting objectives had to accept the tools in every request. A global
`goalFeature` setting gates it. It is off by default, like every pier-only
feature: pier adds optional behavior, and a user who has not asked for it gets the
reference's plain agent. Off, a new session installs no controller, the two tools
leave the registry and the active set, and `/goal`, the renderer hooks and the
idle-round scheduler all see a nil controller. On, a session installs the controller, registers the
tools and replays the goal stored on the branch, so a goal set before disabling
comes back disarmed instead of vanishing; the toggle applies to a live session,
not only at startup.

The agent's tools have their own `/tools` selector, not a second list inside
`/features`: a `SettingsList` focuses the list itself, so a tab bound on the
selector never saw the key and the second list was unreachable. `/tools` lists
every registered tool (`ToolNames`, active or not), and typing filters the list
through the same `EnableSearch` path `/settings` uses, which the reference's own
`settings-selector.ts` passes for its settings list. Without it a keystroke
reached no input at all and the only way to find a tool was to scroll: the row
set is every MCP tool of every connected server on top of the built-ins. A row
calls the new `AgentSession.SetToolEnabled`, which rebuilds the active set through
`setActiveToolsByNameLocked`, so the system prompt's tool section follows, an
explicit `--tools` allowlist and `--exclude-tools` still bound the result, and an
unknown name is an error instead of a new tool. `defaultTools` stays the startup
selection; no settings file is edited and no restart is needed.

The toggles live in their own `/features` selector, not in `/settings`. `/settings`
is the reference's list, compared row for row against its golden, and a pier-only
row there would either break that comparison or need a filter over the reference's
output; keeping the toggles separate leaves both lists honest. `featureToggles`
is the one place a pier-only feature is declared (id, label, description and
current state), and `NewFeatureSettingsSelector` renders it, so a new feature needs
its `featureToggles` entry, an `ApplyFeatureToggle` case and nothing else.

A setting writes the file that owns it. When the workspace has a settings file
(and the project is trusted), the `/features` toggles and the `/settings` rows that
describe appearance and behaviour write that file, adding the key when it is not
there yet, so a project keeps those settings together and a sibling project is
unaffected; otherwise they write the global `settings.json`, and no workspace file
is created for them. Writing the global file while a workspace file sets the key
would have left the setting shadowed by the merge the reader uses: the selector
showed the old value again and the change went somewhere the user could not see.
A nested setting writes only the key it changed, so a workspace `terminal` object
keeps its other keys.

Settings that describe the machine, the user or a privacy choice stay global even
when a workspace file exists: `shellPath`, `shellCommandPrefix`, `npmCommand`, the
default provider and model, the per-model thinking levels, `enabledModels`,
`defaultProjectTrust`, `enableAnalytics`,
`lastChangelogVersion` and the package, extension, skill, prompt and theme path
lists (which have their own `SetProject*` writers for the workspace half). A
repository must not be able to choose the shell pier runs, the model it defaults
to, or whether this user opts in to analytics.

With the goal feature off there is no controller, so `/goal` says "The goal
feature is off. Turn it on in /features." instead of clearing the editor and
doing nothing, as `/loop` does (D537). Turning the feature off keeps the
session's goal, which turning it back on restores, and the status says so ("Goal
off; the goal is kept for when it is back on.") so off does not read as deleted.

Tests: `TestSettingsGoalFeatureDefaultsOff` (default, global scope, reload),
`TestSessionToolToggle` (a tool leaves and rejoins the active set and the prompt,
an unknown name errors), `TestToolsSelectorTogglesSessionTools` (`/tools` lists
every tool with its state and a toggle reaches the session),
`TestToolsSelectorFiltersAsYouType` (typing narrows the rendered rows to the
matching tools, a query matching nothing shows the empty state, and clearing the
query restores every tool),
`TestGoalFeatureToggleEnablesAndDisablesTheController` (live toggle, tool set,
registry, branch state restored),
`TestCreateAgentSessionHonoursTheGoalFeatureSetting` (startup),
`TestFeatureToggleAppliesAndPersists` (the selector's row stores, applies and
rewires), `TestFeatureSelectorHoldsOnlyPierOnlyToggles` (`/features` holds the
pier-only rows and `/settings` none of them, whose golden still matches) and
`TestGoalCommandReportsDisabledFeature` (a disabled `/goal` says so) and
`TestGoalFeatureOffSaysTheGoalIsKept`.

The scope rule above is pinned by
`TestFeatureTogglesWriteTheWorkspaceFileWhenItExists` (a workspace file takes all
three feature toggles and gains the keys it lacks; with no file the global file
takes them and no workspace file appears),
`TestFeatureToggleSkipsAnUntrustedWorkspaceFile`,
`TestSettingsRowsWriteTheWorkspaceFileWhenItExists` (a `/settings` row changes the
effective value a workspace value was shadowing, and a nested object gains only the
key that changed) and `TestMachineAndIdentitySettingsStayGlobal`.

### D497

**The goal controller is swapped at runtime, so it is reached through a guarded pointer.**

`SetGoalFeatureEnabled` (D496) writes the controller while the session runs, and
the agent worker reads it in four places: the event handler (`handleAgentEvent`,
which latches the follow-up hold), the turn refresh
(`prepareNextTurnWithContext`, the round reminder), the settle emit
(`GoalPursuing`) and `releaseGoalHeldFollowUps`, plus the branch-move hooks. As a
plain pointer that is a data race the moment a toggle overlaps a run;
`TestGoalFeatureToggleRacesWithAgentEvents` reproduced it under `-race` with the
writer at `SetGoalFeatureEnabled` and readers on the worker.

`AgentSession.goal` is an `atomic.Pointer[GoalController]` now and
`GoalController()` is the only way in, so a caller gets a controller or nil and
never a half-written value. The registry write in the enable path takes
`control.stateMu` too, because `ToolNames`, `GetAllTools` and the prompt
contributions read that map under it and a concurrent map write panics.

`/tools` can also disable `get_goal`/`set_goal`, but the goal feature re-adds
both names on every transition (`goal.DesiredToolNames`, called from
`SyncGoalTools`, `Start` and `finishBranchMove`), which silently undid the
toggle. `AgentSession.disabledTools` records an explicit disable and
`syncGoalTools` filters it out, so a tool turned off in `/tools` stays off;
re-enabling it clears the record. `TestDisabledGoalToolStaysDisabled` drives the
transition; `TestSessionToolToggle` and `TestToolsSelectorTogglesSessionTools`
pin the toggles themselves.

### D498

**A /tools change is recorded in the session transcript, so it survives a relaunch without a turn.**

The agent loop writes a tool-state diff as a system message, but only when a
request runs (`agent/loop.go`, `withToolChanges`). A `/tools` toggle followed by
closing pier therefore changed nothing on disk: the next launch started from
`defaultTools` again. The toggle writes the same form itself,
`AgentSession.recordToolStateChange`, which diffs the branch's declared tools
(`SessionManager.CurrentTools`) against the new set and appends a system message
with `toolsAdded`/`toolsRemoved`, appending nothing when the branch already
declares that set. A resume reads it through `GetCurrentTools`, which
`RestoreToolsFromTranscript` already used, so a re-enable is recorded the same
way and survives too.

This keeps `defaultTools` untouched, so a fresh session in the same directory
still starts from the setting, and a settings file is never rewritten by a
session toggle.

Tests: `TestToolToggleWithoutATurnSurvivesResume` (disable, dispose, resume, then
re-enable and resume again), `TestSessionToolToggle` (the toggle and the prompt's
tool section).

### D499

**A surrogate numeric entity decodes to U+FFFD instead of failing the export.**

`decodeHtmlEntity` (`packages/coding-agent/src/utils/html.ts`) turns a numeric
entity into a character with `String.fromCodePoint`, and for a surrogate code
point it returns a lone surrogate: `String.fromCodePoint(0xD800)` is the
one-code-unit string `"\ud800"`, which is well formed for JavaScript. A tool
result containing `&#xD800;` therefore carries an unpaired surrogate into the
HTML export upstream. A Go string cannot hold one, so the rune conversion yields
U+FFFD and the export keeps going, which is also what the JSON paths do with a
lone surrogate escape (D253).

`String.fromCodePoint` throws `RangeError` only for a value that is not an
integer in 0..0x10FFFF (negative, fractional, `NaN`, `Infinity` or above the
range), and those are already refused before the conversion by the port's own
range check.

Test: `TestDecodeHtmlEntityMatchesParseInt`.

### D500

**The fork selector reads the user entries instead of the whole session.**

`getUserMessagesForForking` (`packages/coding-agent/src/core/agent-session.ts`)
calls `sessionManager.getEntries()` and then keeps the entries whose role is
`user`. Upstream can afford that: every entry object holds its parsed message for
the life of the process. Pier loads a session index-only (D488), so `GetEntries`
hydrates every entry's line back from the file, and the fork selector paid a full
session read plus a structural decode of every message to list a handful of
turns.

`SessionManager.eachMessageEntryWithRole` filters on the role the loader recorded
while scanning (`role`/`roleKnown`) and hydrates only the entries that can match,
falling back to a hydration when the scanner could not read the role. On the
248MB session (72,114 entries, 529 user messages) the call drops from a 630ms
`GetEntries` plus a 3.7s decode to 73ms; a 400-message synthetic session with
8KB bodies allocates 13MB before and a few KB after.

The same shape applies to any reader that wants one entry type; this row covers
the one the fork selector calls, and `EachEntry` remains the streaming path for
callers that really need every entry.

Test: `TestUserMessagesForForkingReadsOnlyUserEntries` (the list and its texts,
then a second call's allocation budget).

### D501

**A full session snapshot hydrates outside the manager lock.**

Three readers hand a caller every entry: `GetEntries`, `BuildContextEntriesForLeaf` and `GetTree`. All three ran their disk pass under `SessionManager.mu`, and because pier loads sessions index-only (D488) that pass is a `ReadAt` per entry's line. On the 248MB session (72,114 entries) `GetEntries` took 650ms and `GetTree` 585ms, and during it every per-frame reader queued behind the lock: the footer's `GetSessionName` waited 1.4s, which is exactly the owner-loop stall the lock inventory exists to prevent.

Each reader now copies the entry shells (and, for the tree, the label maps) under the lock and hydrates the copy outside it, which is the shape `EachEntry` already had. Measured on the same session: the footer's read during a snapshot drops from 1.4s to 1ms, and the snapshot itself keeps its cost, since it was always the caller's own disk pass.

`TestGetEntriesDoesNotHoldTheManagerLockWhileHydrating` pins it with a controlled handshake: it holds the payload reader so the hydration pass cannot finish, then requires another goroutine to take the manager lock and a per-frame read to return while the snapshot is still blocked. Before the change the lock was never released and the test failed with "the snapshot held the manager lock while it was blocked hydrating".

### D503/D504

**A renderer or editor failure is reported to its caller, not thrown through the owner loop.**

`tui-main-screen.ts` writes the crash log, stops the screen and
`throw new Error(errorMsg)` out of the render path. A Go renderer cannot throw
through a render caller usefully: the render runs on the owner loop, which owns
the lifecycle shutdown, and a panic there ends the process with the terminal
still in raw mode. pier writes the same crash log, stops the screen and passes
the error to `MainScreen.OnRenderError`; `App.installRenderErrorHandler` wires
that to `lifecycle.UncaughtCrash`, which is the handler the reference's
`uncaughtException` path also ends in. The crash log text and location are
unchanged.

The same rule covers the external editor. pi v1.6.0
`packages/coding-agent/src/modes/interactive/external-editor.ts` reads the temp
file with `stripBom(readFileSync(filePath, "utf-8"))`; the `finally` only removes
the directory, so an editor that deletes the prompt file makes the synchronous
read throw out of `editInExternalEditor`. The Go port returns a failed result
whose message is `Failed to read the edited prompt: …` instead of panicking
through its caller, which is the same contract as its other failure branches
(launch failure, non-zero exit).

Both divergences were already in the code and in each file's header comment, but
no D-row recorded them and no test covered either path.

Tests: `TestMainScreenReportsAnOverwideLineInsteadOfThrowing`,
`TestExternalEditorReportsADeletedPromptFile`.

### D505

**A first append into an empty document re-lexes instead of indexing the tail.**

`Document.Update` (pier-only: upstream re-renders the whole message on every
delta) reuses the stable prefix and re-lexes the tail from the first unstable
block's byte offset. `FirstUnstable` clamps its start to 0, so a previous source
that lexed to *no* block (the empty string, or only blank lines) made `Update`
read `d.blocks[0].Start` on an empty slice: the first non-empty delta of a
streamed message panicked. A document with no blocks now takes the full-lex path,
which is what the `d.blocks == nil` branch above it already did for a fresh
document.

Test: `TestDocumentUpdateFromAnEmptyLexDoesNotPanic` (empty then `"a"`, asserting
the result equals a fresh lex). `FuzzIncrementalMatchesFull` and the two prefix
tests in that file now call `Update("")` first: their loops start at a one-byte
prefix, so none of them ever reached the zero-block state and the panic survived
a fuzz target that should have caught it.

### D506

**A slice of invalid UTF-8 split by an escape is not width-pinned.**

A Go string can hold invalid UTF-8, and a terminal escape can sit between two
halves of one sequence. `SliceWithWidth` advances per escape-separated chunk, so
each orphan byte counts one column, while `VisibleWidth` re-decodes the
chunk-joined text of the strip as a single rune: for `"\xc7\x1b]\x1b\\\x8a0"`
the slicer reports 2 and `VisibleWidth` of the sliced text reports 1.
The reference iterates UTF-16 units (`result += str[i]`, `utils.ts:399`), where
two lone surrogates cannot re-form a character, so it cannot reach the shape and
has no rule for it. Pinning the slicer or the width to either number would invent
one. `checkSliceInvariants` therefore skips the equality assertion only for a
slice of invalid UTF-8 containing an escape, and
`TestSliceWidthOfSplitInvalidUTF8IsNotPinned` pins the divergence: it fails if the
two ever agree, which is the signal to delete this row.

### D507

**The dynamic `endSameAsBegin` end-pattern override stays, unreachable.**

`doBeginMatch` recompiles the matched lexeme as the mode's end pattern when the
compiled mode sets `endSameAsBegin`, which is highlight.js `core.js:1808`'s
`if (newMode && newMode.endSameAsBegin) newMode.endRe = escape(lexeme)`. No
language in the pin sets that field: the `END_SAME_AS_BEGIN` helper
(`core.js:600`) installs only the begin/end callbacks that compare capture 1, and
the port installs the same callbacks in `EndSameAsBegin` (`modes.go:105`). So the
field, `escapeLiteral` and the `endMode.mode.starts.endSameAsBegin` arm are all
dead in both implementations.

The port keeps them for fidelity and pins the state:
`TestNoCompiledModeReliesOnEndSameAsBegin` walks eight compiled languages and
fails if any mode sets the field, which is the signal that the code became live.
`escapeLiteral` was verified to produce the same pattern source as the reference's
`escape` on 18 inputs including every special character and a non-ASCII string.

### D508

**A JSON-RPC error code that cannot be an `int` still fails to decode.**

`isJsonRpcResponse` accepts any number as `error.code` (`jsonrpc.ts:107`), and JS
numbers are doubles, so the reference accepts `1.5` and even `1e300`. The port
models the code as `int` in both `JsonRpcErrorObject.Code` and `McpError.Code`,
which every construction site and comparison uses. A fractional code is truncated
toward zero before the typed decode, so the realistic case (a server sending a
number with a fractional part) now decodes instead of leaking a raw Go unmarshal
error out of `DecodeMessage`. A code outside the int range still fails that way.
Widening two struct fields to `float64` for a value no server sends was not worth
the churn.

Test: `TestDecodeMessageAcceptsAFractionalErrorCode`.

### D509

**A faux-provider id has an eight-character suffix, not `Math.random()`'s.**

Reference: pi v1.5.2 (b4afdddf) `packages/ai/src/providers/faux.ts:163`
`randomId(prefix)` spells `${prefix}:${Date.now()}:${Math.random().toString(36).slice(2)}`,
so the suffix is base-36 with a variable length of roughly 10 to 12 characters. The
port builds the same three fields with a fixed eight characters from the same
base-36 alphabet (`fauxRandomSuffix`).

The difference is unobservable in practice: the id is an opaque tag, and the port
only ever tests it for non-emptiness. It reaches a tool call's `id`, a deferred
handle's `id`, and, when no `api` is configured, the faux provider's api name, which
travels into a model's `api` field. Nothing parses or compares the suffix, and no
test pins a generated value.

A differential against `faux.ts` was not run: its provider API surface (a live
`fetch`, `DeferredHandle` objects and async iteration) has no direct Go call shape,
so the comparison would test the harness. The port's own 91 tests at 84% statement
coverage are the evidence for the streaming behaviour instead.

### D510

**One SSE line is capped at 64 MiB.**

Reference: pi v1.5.2 (b4afdddf) has no per-line limit for a streamed response. The
OpenAI adapter's `LineDecoder` (`openai/src/internal/decoders/line.ts`) appends each
chunk to a buffer and scans for a newline, and the Anthropic adapter does the same with
`buffer += decoder.decode(...)`. A stream that never sends a newline therefore costs
memory proportional to what it sends, which the port measured at 127 MiB allocated for
a 64 MiB endless line, with no error.

The port keeps a `bufio.Scanner` and sets its maximum token size, so an over-long line
fails the stream instead of growing without bound. AGENTS.md keeps responsiveness over
parity where upstream costs memory per byte, and an idle timeout does not cover this
case because a continuously-streaming line is never idle.

The cap has to sit above the widest real event: `TestOpenAIChunkParserAcceptsLargeDataLine`
pins a 16 MiB data line as valid. 64 MiB leaves room for that and for a base64 image
delta, while `bufio.Scanner`'s doubling growth peaks near 207 MiB rather than the 831 MiB
a 256 MiB cap produced (measured, which is why the larger cap was rejected).

Test: `TestSSEScannerBoundsOneLine`. Cited at `ai/sse_lines.go`.

### D511

**An Azure OpenAI base URL must be http(s).**

Reference: pi v1.6.0 (`faac5858`) parses the base URL with the WHATWG `URL`
constructor (`ai/src/api/azure-openai-config.ts:39`), which accepts any scheme it
knows: `ftp://host/` and `ws://host/` parse, and `normalizeAzureBaseUrl` then
rewrites their path like any other. The port rejects a scheme other than http or
https.

The scheme is the only accepted difference. Every other part of the parse matched
the reference byte for byte once the port was corrected, checked by an 11,340-case
differential against Node's `URL` over scheme, host, port, path and query
combinations: zero differences. A base URL the SDK would dial over ftp cannot serve
a Responses request, and failing at resolve time gives the user the configured
value instead of a connection error from inside the request. This is the same
trade as the existing relative-URL rejection, which the reference gets free from
the `URL` constructor throwing.

Test: `TestNormalizeAzureBaseURL` (`ai/azure_openai_responses_test.go`). Cited at
`ai/azure_openai_responses.go`.

### D512

**A catalog limit above int64 max saturates instead of failing the store.**

Reference: pi v1.6.0 (`faac5858`) parses `models-store.json` with `JSON.parse`,
where every number is a float64, so a provider that reports a `contextWindow` or
`maxTokens` above int64 max (a nonsense value, or a mistyped literal) is still a
loadable model and the number is kept as-is.

The port stores those ten members as `int64`, and the standard decoder fails the
whole entry on such a number, so `models.json` did not load at all and startup
showed `models.json error: json: cannot unmarshal number 1e19 into Go struct
field .contextWindow of type int64`. Losing the entire catalog, including every
other provider, is worse than losing the exponent of one abnormal limit.

`Model.UnmarshalJSON` now retries once on that failure with the offending members
rewritten to the int64 bounds, the same coercion `jsnum.ToInt64` already
applies on the Radius and usage paths. Ordinary values (at or below int64 max)
are unchanged and go through the single decode, so byte parity holds for every
catalog that fits. A saturated value differs from the reference only for a
number no real provider sends.

Test: `TestModelToleratesOversizedCatalogLimits`. Cited at `ai/models.go`.

### D513

**Token counts render in billions and trillions.**

Reference: pi v1.6.0 (`faac5858`) `modes/interactive/components/footer.ts`
`formatTokens` stops at megabytes: `< 10_000_000` renders `(count/1e6).toFixed(1) + "M"`,
anything larger `Math.round(count/1e6) + "M"`. A long session therefore renders a
running total as `4295M`, and one that reaches a trillion as `1000000M`, with the
digits growing without bound in a line that sits inside the status indicator's
fixed border. The footer extension's `formatTokens` has the same shape.

The port continues the same band pattern with `B` and `T`: the fractional band for
`< 10×` then a rounded whole unit, so `4295000000` renders `4.3B` and
`1234567890123` renders `1.2T`. Every count below a million renders exactly as
before, and the `1000M` / `1000B` rollover at each unit boundary is kept, because
upstream has the same `1000k` shape at its own boundary.

Test: `TestFormatTokensExtendsPastAMillion`. Cited at `coding/interactive/footer.go`.

### D514

**A statusless "request was rejected" is retried.**

Reference: pi v1.6.0 (`faac5858`) `utils/retry.ts` classifies a failed assistant
message by matching its text against `RETRYABLE_PROVIDER_ERROR_PATTERN`. The list
covers gateway wording such as `provider returned error`, `server error` and
`you can retry your request`, but not a bare "The request was rejected.", so a
gateway that relays that phrasing as an Anthropic `api_error` event with no HTTP
status ends the run.

Nothing in "The request was rejected." says the request is malformed: no status,
no parameter name, no validation wording. It is the same shape as the phrasings
the list already retries. The port adds `request was rejected` and
`request has been rejected` to the retryable list. A persistent rejection still
exhausts the attempt budget, so the cost of being wrong is one wasted retry, not
a loop.

The transport layer is unchanged: when the rejection carries a status,
`isRetryableProviderError` reads it, and a stated 4xx is still declined because
it would repeat. Only a statusless text classification changes.

Test: `TestRejectedRequestIsRetryableWithoutAStatus`. Cited at `ai/retry.go`.

### D515

**A remote-catalog model with one undecodable member is kept.**

Reference: pi v1.6.0 (`faac5858`) `core/remote-catalog-provider.ts` `parseCatalog`
filters entries by shape and then spreads each one into its model object
(`{ ...model, provider: providerId }`). No field is type-checked, so an entry
whose `contextWindow` is the string `"big"` is still a model: it reaches the
picker and degrades quietly, because a string compares false against a number
and the model simply shows no context size.

The port decodes each entry into the typed `ai.Model`, where one wrong-typed
member fails the whole struct, so the entry was skipped and the model vanished
from the picker. Keeping the model with its good members is closer to the
reference than removing it. `dropUndecodableModelMembers` retries the decode with
the offending member removed, dropping only what the failure requires, so `name`
and `maxTokens` survive. This runs only after a decode failure, so a
well-formed catalog is unchanged and byte parity holds for every real one.

The remaining difference is unavoidable and narrower than it was: a field the
port cannot represent is absent rather than carried as the wrong type, where the
reference would pass the raw value through. Tests:
`TestParseRemoteCatalogKeepsAModelWithWrongTypedMembers`. Cited at
`coding/remotecatalog.go`.

### D516

**The idn-hostname context rules and the iri-reference parser stay approximate.**

Reference: pi v1.6.0 (`faac5858`) validates `idn-hostname` with the shared
`packages/schema/src/formats/typebox/idna` rules and `iri-reference` with
`!InvalidIriChars && !MalformedScheme && URL.canParse(value, "http://example.com")`
(`iri_reference.ts:41`).

The port ports the label length rules (UTF-16 units and the 63-octet A-label,
through a port of the reference's punycode `Encode`), the hyphen and ACE-prefix
reservation, and hostname normalization. It does not port the RFC 5892 CONTEXTO
neighbour rules (`label/unicode.ts:87`: U+00B7 between two `l`, U+0375 before
Greek, U+05F3/U+05F4 after Hebrew, U+200C/U+200D after a virama) or the PVALID
category tables (`label/unicode.ts:84`), and admits any `unicode.IsLetter` or
`IsNumber` rune instead. So it rejects `l·l` and `א׳`, and `::1`, `:` and
`Zzé+59`, all of which the reference accepts; a 1,200-cell differential found
no rune the port admits and the reference forbids. For `iri-reference` the port
applies a character rule stricter than the WHATWG parser and rejects `.@12Z|`,
`{` and `}`.

Both differences make the port stricter, never more permissive. Closing them
means copying about 410 lines of Unicode tables (`pattern/pattern.ts`,
`format/puny.ts`, `format/bidi.ts`) and a `URL.canParse` approximation, while
no tool schema in either tree declares either format: only the generic format
dispatcher reaches them. `golang.org/x/net/idna` is not a substitute: with
`ValidateForRegistration()` and `StrictDomainName(true)` it agrees with the
reference on `l·l` and the A-label length but rejects `::1`, `:` and `Zzé+59`
as the port does, and it would add a module the graph lists only indirectly.

Tests: `TestIDNAndIRIReferenceKeepTheApproximateRules`,
`TestIDNLabelLengthCountsTheALabelAndUTF16Units`.

### D517

**`SliceHead` reads only the prefix it keeps.**

Reference: pi v1.6.0 (`faac5858`) `core/tools/truncate.ts` `sliceHead` and
`truncateLine`, and `core/compaction/utils.ts` `truncateForSummary`. V8's
`slice` returns a view of the string and `.length` is stored, so the reference
pays only for the kept head.

The port encoded the whole text to UTF-16 (`utf16.Encode([]rune(text))`) and
decoded the kept units back, and its callers measured the whole text with
`JSLength` first (`truncateForSummary` twice). `sliceHeadPrefix` now returns the
kept prefix as a substring and whether it is the whole text, which also answers
`length <= maxChars`: it checks eight bytes at a time for ASCII and walks
characters only from the first non-ASCII byte. Invalid UTF-8 in the prefix still
becomes U+FFFD byte by byte, as the round-trip produced. A differential test
against the old functions over 128,861 random cases (ASCII, accented, CJK,
astral, invalid bytes, literal U+FFFD; every budget from -2 to length + 2)
found no difference. `truncateUTF16` takes a byte-length shortcut and reuses
`JSSlice`'s prefix walk (D426).

Measured on a 1.2 MB input, 2,000-unit head, before -> after:
`SliceHead` ASCII 4.96 ms / 6.3 MB -> 197 ns / 0 B, mixed 6.42 ms -> 3.7 µs / 0 B;
`TruncateLine` (500 units) 6.1-7.7 ms -> 0.23-1.3 µs; `truncateForSummary`
8.2-9.0 ms / 6 MB -> 1.0-1.8 ms / 2.7 KB. The reference's `sliceHead` on the same
input measured 18 ns ASCII and 25 ns mixed in Node. That constant-time view is
out of reach for a UTF-8 string, where finding the 2,000th UTF-16 unit means
reading the bytes before it; the port's cost is now proportional to the head,
not the text. `truncateForSummary` still counts a truncated text once, because
it reports how many characters it cut. An eight-byte ASCII skip in `JSLength`
made that count 7x faster on ASCII but 1.2-1.6x slower on CJK, European and mixed
text in every variant tried, so it was not kept.

Tests: `TestSliceHeadKeepsWholeCharactersAndScansOnlyThePrefix`,
`BenchmarkSliceHead`, `BenchmarkTruncateForSummary`.

### D518

**`JSLower` lowers ASCII text without building a Caser.**

Reference: pi v1.6.0 (`faac5858`) lowercases with `String.prototype.toLowerCase`
in model resolution, the model, session and tree selectors, autocomplete and the
fuzzy matcher, which lowers the query and every candidate on each keystroke.

`ai.JSLower` and `tui`'s copy (since folded into it) built a `cases.Lower(language.Und)` Caser per
call to get the full Unicode mapping (final sigma, U+0130). For ASCII input that
mapping is `strings.ToLower`, so both now check for a non-ASCII byte first and
use the Caser only then. Measured per call on a 36-byte model ID: mixed case
743 ns / 304 B -> 145 ns / 48 B, already lowercase 666 ns / 256 B -> 58 ns / 0 B;
accented text keeps the full mapping (641 ns). Node's `toLowerCase` on the same
strings measured 45 ns. The remaining gap is the allocation and ASCII scan of a
mixed-case string: a hand-written `unsafe.String` variant reached 111 ns, too
little to justify `unsafe` over the standard library.

The Bedrock model matchers (`GetModelMatchCandidates`, `IsAnthropicClaudeModel`)
used `strings.ToLower` where the reference calls `toLowerCase()`, which differs on
U+0130 (one rune here, two there) and the Greek final sigma. Their needles are
ASCII today, so no decision changed, but the mapping now matches the reference's
and D518's rule.

Tests: `TestJSLowerMatchesJS`, `BenchmarkJSLower`,
`TestGetModelMatchCandidatesLowersLikeJavaScript`,
`TestIsAnthropicClaudeModelLowersLikeJavaScript`.

### D519

**A task item strips its own checkbox when a lazy heading follows the list.**

Reference: pi v1.6.0 (`faac5858`) renders Markdown with marked 18.0.11, whose
`Tokenizer.list` lexes every item and then, for each task item whose first
token is text or a paragraph, strips `[ ] ` from the last source in the
document-wide `inlineQueue` that matches `/^\[[ xX]\] +\S/`. A lazy setext
underline after the list (`- [ ] a\n- [ ] b\n=`) makes the last item's first
token a heading, so that item loses its task flag, and the first item's strip
lands on the heading's queued source. Upstream renders the first item as
`- [ ] [ ] a` and the heading as `b`.

Pier strips each task item's marker from that item's own text, so the first
item renders `- [ ] a` and the heading keeps `[ ] b` as written. Reproducing
the reference would duplicate the checkbox, and would make an item's text
depend on later items' inline sources.

Test: `TestTaskItemStripsItsOwnCheckboxBeforeALazyHeading`.

### D520

**A nested quote keeps the lines after a re-lexed list.**

Reference: pi v1.6.0 (`faac5858`) renders Markdown with marked 18.0.11. In
`Tokenizer.blockquote`, a chunk whose last token is a list re-lexes the list
with the lazy lines after it, and a chunk whose last token is a nested quote
re-lexes that quote from its `raw` plus the outer quote's remaining lines. The
inner quote's `raw` ends at its list's raw, so when both happen
(`>> - a\n> b\nc`), the inner quote is rebuilt from `> - a` and the outer lines,
and the lazy lines it had taken are lost: upstream renders `- a` and `b` but no
`c`, and `>> - \n> b\nc` as an empty item alone.

Pier keeps every line of the source in the inner quote, so the text renders as
written. The case needs a list inside a nested quote followed by two lazy
lines, so it is rare, but the reference loses text the model wrote.

Test: `TestNestedQuoteKeepsTheLinesAfterARelexedList`.

### D521

**Lookahead guards are anchored or hand-written, and read only the text they
test.**

Reference: pi v1.6.0 (`faac5858`) highlights with highlight.js 10.7.3, whose
lookaheads are part of each rule's sticky regex in V8 and cost only the bytes
they read. The port evaluates a lookahead as a guard after the candidate
match. Unanchored, a failing guard searched the rest of the input for a later
match that `startsWith` then discarded, and choosing the line semantics
scanned the whole tail; anchored with `\A`, a pattern Go cannot prefilter
(an unbounded `\s*` before `$`, `.*` before a literal) still costs a full pass
over the remaining input per call, about 120 us on a 24 KiB tail. Either way
the cost was per candidate, so the highlight was quadratic.

Guards take the document's line class (`MatchStringWS` with `m.jsLines`) and
are anchored. Those Go would still scan in full are hand-written over the same
grammar: INI's dotted key (`scanIniKey`, `iniKeyGuard`), HTTP's version and
request lines (`httpVersionGuard`, `httpRequestGuard`, which read the current
line only, since `$` is a line end under the m flag), mipsasm's `(?!\s*$)`,
protobuf's `(?=\s*=[^\n]+;$)` and shell's `(?=\s*$)` (`spaceToLineEnd`). They
share one JavaScript `\s` scanner (`skipJSSpace`, `jsSpaceWidth`), which
covers U+00A0, U+1680, U+2000-200A, U+2028, U+2029, U+202F, U+205F, U+3000 and
U+FEFF as JavaScript's `\s` does. A mode whose rules include the default end
`\B|\b` always matches at `lastIndex`, so `execAtLastIndex` tries the anchored
alternation there only.

Measured against the reference on the same input (Intel N150): the 27 KiB
`BenchmarkHighlightRegexHeavyJavaScript` 94.2 to 22.4 ms (hljs 24.7); a 24 KiB
INI file 113 to 4.8 ms and linear (hljs 16.1); each HTTP, mipsasm and protobuf
guard 120 us to 2-5 ns on a 24 KiB tail; shell's sample, with D536, 2.27x to
0.98x of hljs.

Tests: `TestAtLastIndexMatchesTheScan`, `TestIniDottedKeyScan`,
`TestHTTPGuards`, `TestAnchoredSpaceGuards`,
`TestAnchoredSpaceGuardsUseLineEnds`, `BenchmarkHighlightRegexHeavyJavaScript`.

### D523

**The dispatch decides most rules by walking their syntax tree.**

Reference: pi v1.6.0 (`faac5858`) highlights with highlight.js 10.7.3, whose
rules are alternatives of one sticky regex that V8 runs natively. The port's
per-byte dispatch called Go's regexp for every candidate, about 1 us a call,
and most candidates fail.

`matchExactAt` walks a rule over the input in priority order and returns the
leftmost-first match RE2 returns, or "unknown", which sends the position to
the regexp as before. It covers literals, classes, alternations, captures,
word boundaries, repetitions, `^`, `$` and the dot (JavaScript's four line
terminators when the input has `\r`, U+2028 or U+2029, `\n` alone otherwise),
and charges every step, greedy scans included, to a 512-step budget, so a walk
is O(1). Its costs are kept low by:

- a node type holding, for a one-rune node, an ASCII bitmap, so a run whose
  body matches only ASCII is scanned byte by byte;
- folding an ASCII literal pair by a case bit flip, keeping
  `unicode.SimpleFold` for the pairs it relates above ASCII (U+212A with `k`,
  U+017F with `s`);
- per-byte lists of the alternatives of a long alternation that can begin with
  the next byte (a folded literal adds its whole fold orbit);
- recording capture groups, so a rule whose groups a callback reads needs no
  regexp, and walking each mode's end regex in `endOfMode`;
- a hand-written begin where the walk is long at every candidate: Java's
  method declaration, `(GENERIC_IDENT_RE\s+)+UNDERSCORE_IDENT_RE\s*\(`, took
  about 90 steps at every letter and 95% of Java's walk steps
  (`javaMethodBegin`). Java's 24 KiB sample: 8.76 to 2.87 ms (hljs 5.27).

End rules keep their groups only when the mode, or the parent it ends with,
has `OnEnd`, the only reader of an end match's groups (`END_SAME_AS_BEGIN`).

Same method on the same inputs: TypeScript 19.7 to 9.7 ms (hljs 9.9), marked
20.6 to 11.3 ms, C++ 10.96 to 10.02 ms, pgsql 4.18x to 1.26x of hljs, vbscript
3.56x to 0.76x, sas 2.50x to 0.61x, Python 7.7 to 4.0 ms (hljs 4.5). Measured
and closed: a required-literal mask or per-candidate literal search (quadratic,
or 0.3%), memoising `(rule, pos)` (2% duplicates), the prefilter before the
walk, per-branch early rejection, and a lock-free `subMatcher`. A
necessary-condition prefilter for the rules the walk could not settle
(`mayMatchAt`) was removed once the walk covered them: it was consulted at no
position of the 191 samples.

Tests: `TestExactWalkMatchesTheRegexp`, `TestExactWalkCapturesMatchTheRegexp`,
`TestEndRulesKeepGroupsOnlyWhereOnEndReadsThem`,
`TestExactRunFastPathMatchesTheRegexp`, `TestExactRunFastPathRespectsJSLines`,
`TestExactWalkLiteralASCIIPath`, `TestExactLiteralASCIIFold`,
`TestJavaMethodBeginMatchesTheRegexp`.

### D524

**Rule sets that have no selective first-byte table still dispatch.**

Reference: pi v1.6.0 (`faac5858`) runs a mode's rules as one sticky-regex
alternation, so no rule's shape changes how the others are tried. The port's
per-byte dispatch needs every rule's first-byte set, and their union must
cover at most 240 bytes. Otherwise one rule disabled it for the whole rule set,
which then ran the joined regexp's NFA over the remaining input on every call:
markdown's bare `^` (setext), armasm's `^[ \t]*`, autohotkey's title rules
(manual, `[^\n";]` first), basic's `illegal: '^.'`, and every single-rule
matcher.

- A rule that is `^`, or `^` followed by an optional run, contributes no
  candidate byte, and `execDispatch` also visits line starts
  (`nextLineStart`: 0 and the byte after each terminator), where the rule's
  match comes from the walk or its own anchored regexp.
- When the table would pass the cap, a `^`-led rule and a manual marked
  `ManualLineStart` keep their bytes in their submatchers but leave the
  table, and are reached at line starts.
- A single rule dispatches when the walk can settle it.
- A position whose byte no regex rule begins with ran no regexp, so its
  rejection does not count toward D351's budget.

Same method, 24 KiB samples against hljs: a 4 KB README 5.30 to 0.70 ms (hljs
0.71), armasm 82.4 to 13.2 ms, autohotkey 4.78x to 0.87x, basic 4.66x to
0.64x.

Tests: `TestBeginLineRuleKeepsTheDispatch`,
`TestZeroWidthLineStartRuleKeepsTheDispatch`,
`TestLineStartManualKeepsTheDispatch`, `TestLineStartRejectionsAreNotCounted`,
`TestLineLedRulesKeepTheDispatch`.

### D536

**Per-call work is bounded by the match, not by the remaining input.**

Reference: pi v1.6.0 (`faac5858`) runs highlight.js 10.7.3 on V8, where a
regex call on a long remainder costs the work of the match and the
per-input checks are free. Several of the port's per-call costs grew with
the remaining input instead, so a highlight was quadratic in its length:

- Go's backtracker clears a visited bitmap the size of the remaining input on
  every call, tens of microseconds on a 24 KiB tail even for a match at the
  first byte. The walk (D523) and the dispatch (D524) keep most calls off it.
- `execScan` walked its manual-rule loop to the matched rule even in a mode
  with no manual rules; the loop now requires them.
- The checks for an astral rune and for `\r`, U+2028 or U+2029 decoded rune by
  rune; they now skip ASCII in bulk. 24 KiB of plain text: 170.7 to 4.4 us
  (hljs 6 us for the whole call).
- After an ignored match, highlight.js's `ResumableMultiRegex.exec`
  (src/lib/mode_compiler.js) keeps the tail matcher's result only when it is
  at lastIndex. The port ran the tail matcher's whole scan first, once per
  lexeme, so R was quadratic, and so was HTTP, whose body auto-detects
  against every language. `execAt` now asks the tail matcher at lastIndex
  only. R on HTTP's 24 KiB body: 5.70 s to 11 ms (hljs 7.3 ms); HTTP 5.97x
  to 0.48x of hljs.
- `modeBuffer += lexeme` is linear in V8, whose strings are ropes, but copies
  the whole buffer per piece in Go. `appendBuffer` keeps a single piece as a
  substring of the input and gathers more in a reused `[]byte`, made a string
  once per flush: stata on HTTP's body allocated 21 MB per highlight before.

Tests: `TestInputScansMatchRuneScans`, `TestResumeAtLastIndexMatchesTheScan`,
`TestModeBufferGrowsLinearly`.

### D537

**`/loop` repeats a prompt on an interval, or lets the agent pace it.**

**Superseded in part by D568 and D569**: the loop re-arms itself, so the model no
longer calls `schedule_wakeup` to keep it alive; that tool is gone, and pacing,
listing, cancelling and stopping are the user's `/loop` subcommands. Intervals
below describe the current behaviour; `cron` is deleted as D569 records.

pi has no way to repeat a prompt: a user who wants a task rechecked every few
minutes has to ask again by hand. `/loop [interval] <prompt>` closes that gap.
The input is parsed as a leading `5m`/`2h`/`30s`/`1d` token, else a trailing
`every 20m` or `every 5 minutes` clause, else no interval at all, in which case
the whole input is the prompt and the loop self-paces. What follows `every` must
be a time expression, so `check every PR` keeps its text intact. An interval
becomes the equivalent cron expression; how an interval that does not express
exactly is handled is described below.

A scheduled prompt fires into the ordinary input path, so a loop arrives as
typed input: nothing downstream needs to know a timer produced it. A fire never
enters the message queue while the agent is running or compacting: it would be
delivered at the next tool boundary and steer the turn in progress. A busy
recurring job skips that fire, because its next interval arrives on its own,
while a busy self-paced job is retried every few seconds, because skipping it
would end the loop. A self-paced loop re-arms itself at its own interval (D568),
so no call keeps it alive and only `/loop stop` ends it.
The model sees only the prompt, so a self-paced run carries a one-line note
(`LoopSelfPacedPrompt`) saying it is one run of a `/loop` that re-arms itself;
without it `/loop check the deploy` looked like a single request. A wakeup's plain-text prompt gets the note again, once; a slash
command such as `/loop check` is left whole for its own command, and `/loop list`
shows the prompt without the note. The note is for the model only: the
transcript and a reloaded session's history show the prompt the user wrote, and
the first run is submitted like a scheduled fire, so it never enters the editor
history. A run queued behind a busy turn is listed, and restored into the editor
by Escape or the dequeue key, as the prompt alone; text without the note is left
exactly as typed.

A job is in-memory only: nothing about it is written to the session file or the
agent directory, and closing the TUI drops it, because the next process starts
with an empty scheduler. The reference persists a durable job to
`.claude/scheduled_tasks.json`; pier has no such file, so a loop always ends with
the session. That includes replacing the session inside one process: the
scheduler is the app's, but `/new`, a resume, a fork or an import drops every job
(`teardownCurrentSession`), so a loop never fires into a conversation that did not
set it up. What survives is the prompts a loop fired, which are ordinary input
and so part of the transcript like any typed message.

The scheduler starts no timer until a job exists, and `Close` stops it, so an
idle session holds no timer and a closed one leaves no goroutine. Recurring jobs
expire after 30 days so a forgotten loop does not run forever, and the job count
is capped, because a runaway loop is worse than a refused one. A wake-up that
arrives long after a job was due advances the job past the current time rather
than past its own last match: the older rule left the job still due, so the timer
found a zero wait and spun, enqueuing one prompt per missed match. A 2-hour
suspend of a 5-minute job fired 24 prompts, and a laptop resume is exactly that
case. A missed interval runs once, not once per missed occurrence. The user sees and
cancels jobs without asking the agent: `/loop list` names each job's id,
schedule, next run and prompt, `/loop stop <id>` cancels one and `/loop stop`
all of them. Only those
exact shapes are commands (before them, `/loop list`
started a self-paced loop whose prompt was "list"), so a prompt such as
"list the files" still runs. A self-paced loop's `schedule_wakeup` arms a one-shot job on the
same scheduler, so it is listed and cancellable like the rest; one wakeup is
pending at a time, a new one replaces it, and its `stop` clears only that wakeup
rather than every job (before, nothing armed the wakeup at all, so a self-paced
loop never resumed, and its stop wiped the user's interval loops).

The next-match search advances by real time, not by rebuilding the wall clock. An
hour that does not match jumps forward one hour, and in a DST spring-forward gap
the skipped local hour does not exist, so rebuilding it normalises back to the same
clock and the cursor never moves: the walk burned its whole budget and reported no
match. Every 02:xx daily job was therefore permanently dead in a DST zone, which
cost 5.8 s of futile search for each of the 60 minute values, and a schedule the
tool had accepted never fired. Advancing by an hour of real time moves past the gap. A fall-back keeps the repeated wall hour,
so a daily 01:30 job fires for both 01:30 EDT and 01:30 EST and a `*/5` loop takes
13 fires in that hour rather than 12. That is the wall clock the user asked about,
it is bounded to one hour once a year, and it is the opposite of the gap, where
nothing would ever fire.

An interval snaps to the nearest step that divides its unit, because a cron step
only spaces runs evenly when it does: `*/45` fires at :00 and :45, gaps of 45 and
15 minutes, and `*/7` leaves a 4-minute gap before each hour. Minutes snap to a
divisor of 60, hours to a divisor of 24 and days to whole days, ties going to the
longer step since fewer runs is the safer mistake, and seconds round up to a
minute (before, `90s` quietly became every minute while `30s` was refused). The
status names any rounding, so `/loop 45m` reports "Every hour; 45m rounded to an
interval that divides evenly". No day step but 1 divides every month, and cron's
day-of-month step restarts on the 1st (`*/7` runs Nov 29 then Dec 1), so a
whole-day loop is not left to cron: `AddEveryDays` runs it at the next midnight
and then every N calendar days, keeping the cron only as its label. An interval
past 28 days is refused instead, because no day step but 1 fits every month and a
longer one would drift; the status says so.

`/loop` is listed in `/features` alongside the other pier-only surface, and its
tools are registered in the ordinary registry, so `/tools` shows and can disable
them like any other tool. Those tools have their own transcript frames: a tool with
no built-in renderer falls through to the generic MCP frame, which printed the raw
argument JSON, so `cron_create` showed a wall of `{"cron":...,"prompt":...}`. They
now render what the call means instead, following the shell and MCP convention
that `formatShellCall` and `formatMcpCall` share: a bold title, then `key=value`
arguments in the muted style, never truncated. So `cron_create` reads
`cron_create schedule=Every minute prompt=…` and the frame wraps rather than cutting
the user's own text; a one-shot job adds `once`, the job being cancelled is named,
and the wakeup shows its delay or its stop.

A successful create draws no body, because the model-facing text
repeats the schedule the call frame already shows, and a cron_list row drops the
next-run timestamp that made it wrap.

That needs care on the primary session: the command
builds it before the app exists, so it is created with no scheduler and registers
nothing. The app adopts it through `AdoptLoopScheduler` while composing, which
registers the four tools and adds them to the active set; registering alone is not
enough, because a tool in the registry but not the active set is invisible to the
agent. A session the app creates itself (switch, fork, import) is handed the
scheduler at construction instead.

The feature is opt-in, so the same adoption has to happen when `/features` turns
it on. Only a session built while the feature was already on adopted a scheduler
at composition, and a session built while it was off has none, so the toggle
stored the setting, reached a session whose `SetLoopFeatureEnabled` returned early
for want of a scheduler, and left `/tools` without the four tools while `/loop`
reported itself enabled. `SettingsWiring.AdoptLoopScheduler` now hands the session
the app's scheduler before applying the toggle, and `App.adoptLoopScheduler` is
the one place the app does that, serving both composition and the row.

The toggle reaches the live session, not just the settings file: off removes the
four scheduling tools from the registry and the active set, drops every pending
job so a disabled feature cannot fire a prompt behind the user's back, and makes
`/loop` say the feature is off rather than doing nothing. A scheduling tool the
user turned off in `/tools` stays off across a toggle, the rule the goal tools
follow. Both `/features` and `/tools` filter as you type.

`/loop list` names each job's next run in the schedule's own 12-hour style,
with "tomorrow" or the date when it is not today, so a daily loop's midnight run
does not read as a bare "00:00". Each job stays on one row: a multi-line prompt
the agent scheduled shows its first line and " …", so a later line such as "1.
Read the logs" cannot pass for job 1. The agent's `cron_list` keeps each job on
one row the same way, its prompt on one line and without a wakeup's note. Between runs the editor's lower divider, the
line just above the footer, says "1 scheduled" (or "N scheduled"), read
from the app's scheduler at render time; adding or stopping a job prints a status
and a fire starts a run, so each change is followed by a render. It is not a
footer status: the footer holds only the context window, the model and the
directory name, because that line is cut to the terminal width (upstream format.ts
footerLine) and the count cut the model name off at 52 columns.

A fire never enters the message queue. The app checks on the UI loop whether
the agent is running or compacting (`deliverLoopFire`): an idle agent gets the
prompt through the typed-input dispatch (`HandleScheduledSubmit`) with the
editor detached, so it never clears the draft the user is writing or adds the
prompt to the editor history. A busy agent gets nothing: a recurring job skips
that fire, since its next interval comes anyway, and a one-shot (a self-paced
loop's wakeup, or a `cron_create` with `recurring: false`) goes back into the
scheduler under its own id (`Postpone`) and is tried again in 5 seconds, since
skipping it would end the loop. A self-paced `/loop` typed during a run is
likewise not queued: its first run is a wakeup due now, and its status says so
("Loop scheduled: its first run starts once the agent is idle…"), and `/loop
list` names it "Once, when the agent is idle" rather than "Once, in 0 seconds",
with no next-run time beside it, since it waits for the agent and not a clock. `/loop stop`
with no id says "Stopped 1 loop." or "Stopped N loops.", and "No loops
scheduled." when there was nothing to stop. The editor completes `/loop`'s
subcommands (`list`, `stop`) and, after `stop `, each scheduled job's id with its
schedule and prompt beside it; any other text is a prompt and gets no completion.
A subcommand or id typed in full is not offered again: in an argument menu Enter
only applies the completion (upstream `packages/tui/src/components/editor.ts`), so
a menu repeating `list` would make `/loop list` take two Enters. `/loop stop`
takes several ids (`/loop stop 1 3`), naming any unknown one without undoing the
rest, and after each id the menu offers the jobs not yet named; with two or more words it is the command only when each is id-shaped and
one names a scheduled job, so a prompt such as "stop the deploy checks" still runs.
A bare `/loop` answers with every form it takes ("Usage: /loop [interval]
<prompt>, /loop list, or /loop stop [id…]").

The scheduling tools carry a prompt snippet and guideline bullets, as the goal
tools do. The system prompt's tools section lists only tools with a snippet
(upstream `packages/coding-agent/src/core/system-prompt.ts`), so they were absent
from it while `set_goal` was listed with "use it for a multi-step objective that
should continue across rounds". The `cron_create` bullet draws the line: a repeat
on an interval or at a set time is a schedule, one objective worked on until it
is done is a goal.
Turning the loop feature off in `/features` drops every scheduled job, and its
status names them ("Loop feature off; stopped 2 loops.").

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

A foreground shell or MCP call that blocks for minutes freezes the whole turn:
the user cannot steer, the transcript cannot advance, and the only escape is
aborting the process. The harness now moves such a call to the background when it
outlives 60 seconds. The model receives a handle in place of a result, the
process keeps running with its output going to a file, and one notification wakes
the model when the call ends.

The decision is the harness's alone. There is no `run_in_background` argument, no
key binding and no cancel-them-later tool, because each of those is a knob the
operator then has to reason about, and the threshold covers every case they were
meant to serve. A tool cannot request a move and a caller cannot force one.

Adopting a scheduler drains the outgoing one first. A rebind that left jobs on the
previous scheduler kept them firing on their own timer with nobody reading them, so
one `/loop` produced duplicate ticks, and because a scheduler's id counter restarts,
a stale job and a fresh one could share an id: `cron_delete` then reported "No
scheduled job" for a job it had just removed.

The one knob is the threshold itself, in `/features`, because how long is "too
long" depends on the work: a shell command suits a minute, long builds want ten or
thirty, and someone who would rather wait wants it off. It is off by default like
every pier-only feature, so the reference's plain behavior is what a run gets
unless the operator asks for more. The row is a choice list (`off`, `30s`, `1m`, `2m`, `5m`,
`10m`, `30m`) rather than a boolean, since "on" alone cannot express it. Every
stored value is spelled as the row spells it (`1m`, `2m`, not `1m0s`, `2m0s`),
because `Duration.String()` adds the zero units and the list cycles from the
index of the current value: an unlisted value would show `2m0s` and make Enter
jump to the first entry ("off") instead of the next one. A hand-edited value
between the steps still shows itself (`1m30s`). It is
stored as the `backgroundToolCalls` setting, read per run so a change applies to
the next tool call rather than only to a new session, and a stored value this
build cannot read falls back to the default instead of to off. The default IS
off, so a typo is the same as an unset value rather than a surprise.

The pinned reference runs every tool call to completion
(`packages/agent/src/agent-loop.ts` has no timeout and no backgrounding), so this
is pier-only. That makes transcript parity the constraint rather than a
convenience: the handle is an ordinary tool result and BOTH wake-ups are ordinary
user messages, one when the call is displaced (so the model reads "still running"
as a message of its own) and one when it ends.

A displaced call has not finished, so its message frame keeps rendering and
ticking with the live output: the dispatcher records the handle as a PARTIAL
result and keeps the component pending, so the call's later
`tool_execution_update` events still reach it. Freezing the frame at the handle
showed a running command as if it had finished, and its output arrived nowhere.

Two consequences follow, both about when a frame may stop. A run's end no
longer drops the pending map: it finalizes each orphan (a dropped component
stayed PARTIAL, and a shell frame ticks while its result is partial or absent, so
an abandoned frame ticked forever) while a displaced call, which outlives its
run by design, keeps its frame tracked and ticking. And a displaced call ends as
a *message*, not as a `tool_execution_end`, so its finish notice is what closes
its frame; the start notice shares the header and leaves it running. While a run is active it is queued as a steering message, so it
reaches the transcript at that run's next turn boundary (after the tool calls in
flight, before the next model request), as a message typed mid-run does; as a
follow-up it waited for the run to stop, so a call that finished early stayed
out of the transcript until the agent had done all its other work
(`TestBackgroundNoticeQueuesDuringARun`). Escape clears it with the rest of the
queue, as it did a follow-up. An idle session has no boundary, so the notice starts
a run itself instead of waiting for the user's next message, checking and
starting under the run-lifecycle lock as D438 does. No entry type, message role or session version is added, `CurrentSessionVersion`
stays 3, and the existing round-trip and append fixtures still reproduce the
reference's bytes.

The output file is opened before the call starts and each streamed update
replaces its contents, so a long call's progress is readable from the handle
while it runs rather than only when it ends. An update is the whole result so
far, not a delta (upstream `interactive-mode.ts` replaces the shown result with
each one), so appending them would repeat every earlier line; a failure keeps the
streamed output unless its error text, as a shell's does, already starts with it.
A call that finishes inside the threshold
removes the file it never needed. The completion notice names the file and caps
its own body, because a call that produced megabytes would otherwise flood the
transcript it wakes. The cap follows pi's model-facing output convention
(`packages/mcp/src/output-limit.ts`: `MCP_OUTPUT_MAX_BYTES` is 20 KiB and
`truncateMiddle` keeps the start and the end until the middle becomes a
`…N chars truncated…` marker, behind a warning that states the original token and
line counts): the notice is the only path by which a displaced call's output
reaches the model, so it takes the same limit and the same cut as an MCP tool
result. Keeping both ends is the point of that cut, since a long call's first
lines say what it began and its last lines say how it ended; the earlier
pier-only tail cut with its "(cut; …)" sentence threw the start away.

A displaced call gets its own context, `context.WithoutCancel` of the run's, so
the turn settling does not kill it; that is the whole point. It is cancelled when
the session is disposed, never by the run it started in, so a closed pier leaves
no orphan process. Its output file uses the scratch directory and `pi-background-`
prefix the truncation files already use, so the existing sweep ages it out.

Every session the CLI builds reads the threshold, including the first one and
the RPC session replacement, which copies its options; print mode keeps it off,
since no later turn wakes.

The handle's text is written for the model ("do not wait for it…"), and the
start notice already tells the user the call is running, so no frame renders a
handle line at all: a displaced call keeps the ordinary tool frame pi gives every
call, and the status result renders nothing (the live stream supplies the output
as the call reports it). Printing the model's instructions as tool output and
printing a note about the log file the notice already names were both worse than
the plain frame.

The frame's time is the call's whole life, so a displaced call records no
`DurationMs` with its handle: a recorded duration would freeze the label at the
part the call spent in the foreground (a 91-second call read "Took 1m 0s"). The
elapsed label measures the frame's own clock and stops at the finish notice.

A finish notice also states how long the call took ("… finished in 1m 24s", or
"in 2.4s" under a minute), in the same format the tool frame's "Took" label uses,
because a displaced call shows nothing about itself until it ends and its duration
is part of what the model learns there. A start notice uses the same clock and
says "… started after 1m 0s", so the model knows how long the call stayed in the
foreground before the harness moved it rather than only that a move happened
(`TestStartedNoticeNamesBackgroundDuration`). The transcript's header parser keeps
that suffix in the title (`TestParseCompletionNoticeKeepsStartDuration`), so the
notice stays recognizable. The handle carries its start time for both; a handle
built without one omits the duration rather than inventing it.

Both notices are stored as ordinary user messages, but the transcript
recognizes their exact header (as it recognizes a skill block) and draws each as
a collapsed "[background] bg-… (bash) started/finished" block that expands to
the output file and, for the completion, the fenced result. They are not added to
the editor history, so Up never recalls them as typed input.

While any displaced call runs, the editor's lower divider, the line just above
the footer, says so ("── 1 background ──", after the scheduled count when there is
one, both in the divider's own color), read from `BackgroundCallCount`
at render time, so the user knows a command is still running after its frame
scrolls away. It was in the footer once, but that line is cut to the terminal
width and the count crowded the model name off a narrow terminal; the divider
spans the full width and carries nothing else. It gives way to the editor's
"↓ N more" scroll indicator. The divider is drawn through a `BottomBorder` hook
on `tui.Editor`, the twin of upstream's `renderTopBorder` override, which has no
bottom counterpart. No new session event is needed: a call is displaced as its
frame ends, and one that finishes wakes the agent, so each change is followed
by a render.

A call that finishes inside the threshold takes the unchanged path: same result,
same events, no handle, no registry entry. That is pinned by
`TestBackgroundFastCallIsUnchanged`, which compares the two paths' bytes and counts
executions: the wait races the call, so a fall-through to the foreground path ran
every tool twice. Equal results hid it for an idempotent tool and made it
destructive for one that is not, which is how one `cron_create` armed two jobs.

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
`TestBackgroundNoticeQueuesDuringARun`, `TestStartupSessionBackgroundsToolCalls`,
`TestSessionSkipsWakeAfterDispose`, `TestBackgroundNoticeNamesFileAndCapsBody`,
`TestBackgroundFastCallLeavesNoFile`, `TestBackgroundRealShellCallStreamsToFile`,
`TestBackgroundOutputFileHoldsLatestSnapshot`, `TestBackgroundNoticeCutKeepsUTF8`, `TestBashFrameRendersBackgroundHandle`,
`TestBackgroundHandleRendersInEveryFrame`, `TestBackgroundNoticeClosesItsFrame`,
`TestDispatcherKeepsABackgroundedFramePending`,
`TestAgentEndStopsOrphanedFramesButKeepsABackgroundedOne`, `TestParseCompletionNotice`,
`TestTranscriptBackgroundNotice`, `TestFooterHoldsOnlyContextModelAndDir`, `TestEditorLowerDividerCountsBackgroundCalls`,
`TestEditorLowerDividerLabelTakesTheBorderColor`.

### D539

**A `$ref` cycle in a tool schema terminates instead of overflowing the stack.**

Reference: pi v1.5.2 (`b4afdddf`), `packages/schema/src/validator.ts` `check`
recurses through `$ref` until Node throws `RangeError: Maximum call stack size
exceeded`. Measured on the built package: a direct cycle (`a -> b -> a`), a self
cycle (`a -> a`), a 40-deep ref ring, and an object cycle all recurse until that
throw; an array cycle answers `check=false` first and never recurses far enough.

Pier tracks the `(schema, value)` pairs already on the walk's stack
(`piCheckVisit`), so a pair that re-enters returns instead of recursing. All four
shapes terminate in microseconds and report a result: the direct, self and
object cycles accept `{}`, the array cycle rejects it. Repeated validation of the
same malformed schema therefore cannot exhaust the goroutine stack, which would
be a crash rather than an error in Go.

Test: `TestPiSchemaRefCycleTerminates`.

### D540

**The browser opener seam is safe to install while a login flow is running.**

Reference: pi v1.6.0 (`faac5858`), `packages/coding/src/modes/interactive/
components/login-dialog.ts` does not own a browser opener; it imports
`openBrowser` directly. Pier injects the opener (`SetBrowserOpener`) so `cmd`
can wire the platform handler, which makes it mutable package state. The login
dialog reads it from the login flow's goroutine rather than the owner loop,
because opening a browser runs `exec` and can block.

An unsynchronised read of that variable races a concurrent install, which `-race`
reports. Pier guards it with `browserOpenerMu` and releases the lock before
calling the opener, so a blocking exec never stalls an install. With the write
at startup only, production never reaches the race; the guard keeps the exported
seam safe for a test or embedder that installs an opener mid-flow.

Test: `TestBrowserOpenerIsSafeForConcurrentUse`.

### D541

**The `resource_metadata` challenge parameter stores the WHATWG serialization, not a lowercased spelling.**

Reference: pi v1.6.0 (`faac5858`), `packages/mcp/src/oauth/discovery.ts`
`parseWwwAuthenticate` resolves the parameter with `new URL(resourceMetadata)`,
so the stored `URL` serializes with the scheme's default port dropped
(`https://x.test:443/md` becomes `https://x.test/md`) and a path always present
(a bare host becomes `https://x.test/`). Pier keeps the parsed `url.URL` and
formats it with `whatwgSerialize`, which lowercases the host, drops the default
port and adds the root path.

D276 keeps the input's port and host case in `ResourceURLFromServerURL` because
its only consumer compares components. This parameter is different: it is passed
to the follow-up discovery request and to the flow's cache, so it takes the full
serialization. D276's rule is therefore unchanged, and `parseWHATWGURL` still
leaves the spelling alone for component-only readers.

Tests: `TestWwwAuthenticateResourceMetadataIsWHATWGSerialized` covers the default
port, the bare host and a non-default port; `TestResourceURLKeepsDefaultPortAndHostCase`
keeps D276's behaviour.

### D542

**A custom message's `timestamp` is always written, and `null` when unstamped.**

Reference: pi v1.6.0 (`faac5858`),
`packages/coding-agent/src/core/messages.ts` builds every custom message with
`timestamp: new Date(stamp).getTime()`. The field is required, so it is always
serialized; a missing or malformed `stamp` makes `getTime()` return `NaN`, which
`JSON.stringify` writes as `null`.

Pier stores the stamp as an `int64` and its `entryTimestampMS` reports `0` for an
unreadable stamp (the same input the reference renders as `NaN`, D-domain fixed in
`coding/session_contextmessages_test.go`). The encoder previously DROPPED the member
when it was zero, so a `branch_summary`, `compaction_summary`, `custom` or
`bashExecution` message built from an entry with an unparsable stamp persisted
without a `timestamp` key at all, where the reference persists `"timestamp":null`.

`appendCustomTimestamp` now writes the member unconditionally and renders the zero
sentinel as `null`, keeping the key and its position.

Test: `TestCustomMessageKeepsANullTimestamp` (all four roles plus the no-content
shape, with a real stamp as the control);
`TestMarshalMessageKeepsRoleFirst` pins the spliced shape.

### D543

**`canonicalMcpServerURL` removes dot segments, like `String(new URL(...))`.**

Reference: pi v1.6.0 (`faac5858`), `packages/mcp/src/oauth/provider.ts` keys its
stored state with `this.serverUrl = String(new URL(options.serverUrl))`. The
WHATWG parser removes `.` and `..` path segments, so
`https://host/a/../mcp` becomes `https://host/mcp`.

Pier's `canonicalMcpServerURL` lowercases the host, drops the scheme's default
port and adds the root path, but `parseHTTPURL` did not normalize dot segments, so
two spellings of one server URL were treated as two servers. `own` ignores state
whose `ServerURL` differs, so each spelling kept separate credential state and a
user who wrote a `..` in the server URL would sign in again (or fail to reuse the
stored client) where the reference reused it.

`parseHTTPURL` now applies the same `normalizeDotSegments` its WHATWG sibling uses,
so its other callers (`secureEndpoint`, `deriveApplicationType`) see the
normalized path as well.

Test: `TestCanonicalMcpServerURLMatchesNewURL`.

### D544

**Both named-group spellings count and strip as captures.**

Reference: pi v1.6.0 (`faac5858`) `packages/highlight` bundles highlight.js
18.x, whose `countMatchGroups(re)` counts captures by EXECUTING the regex
(`new RegExp(re.toString() + '|').exec('').length - 1`) and whose `join` counts
them while scanning for `(`. Neither makes a spelling distinction, so
`(?<name>...)` and `(?P<name>...)` both count as one capture.

Pier's `countCapturingGroups` and `stripCapturingGroups` are syntactic scanners
that only recognized `(?P<name>...)`. A rule using `(?<name>...)` therefore
undercounted by one and kept the group capturing, which shifts every later
group's index in the joined multi-regex `buildModeRegex` uses, so the wrong mode
receives the match.

No bundled grammar uses either spelling (0 occurrences in `lang_*.go` and in the
pinned highlight.js `lib/languages/*.js`), so this is unreachable from pier's own
languages. `RegisterLanguage` is exported, though, so an embedder's grammar can
reach it, which is why the scanners now handle both forms.

Test: `TestCountCapturingGroupsMatchesCountMatchGroups`.

### D545

**A stored api-key credential keeps a present empty `key` and `env`.**

Reference: pi v1.6.0 (`faac5858`), `packages/coding-agent/src/core/auth-storage.ts`
writes every mutation with `JSON.stringify(data, null, 2)`, which drops only
`undefined`. Its `ApiKeyCredential` declares `key?: string` and `env?: ProviderEnv`,
so a login answered with an empty secret persists as `{"type":"api_key","key":""}`,
and a provider that reports `env: {}` keeps that member.

Pier's struct tags were `omitempty`, which drops `""` as well as an empty object, so
both members vanished on the next `auth.json` write. That is reachable: the API-key
login prompt returns whatever the user typed without an empty check
(`coding/authterminal.go` `Secret`/`Question`), `ai/models_login.go` persists the
returned credential, and `coding/authstorage.go` writes it through
`Credential.MarshalJSON`.

`ApiKeyCredential.KeyPresent` and `EnvPresent` record that a member was present, set by
`UnmarshalJSON` from the decoded object and by `NewApiKeyCredential` for a login that
always supplies a key. A non-empty key or env implies presence, so the flags only
matter for the empty forms, and every existing `ApiKeyCredential{Key: "..."}` literal
and `credential.Key` comparison keeps working.

Test: `TestCredentialKeepsPresentEmptyMembers`.

### D546

**Three settings members floor a fractional number instead of dropping it.**

Reference: pi v1.6.0 (`faac5858`), `core/settings-manager.ts` declares
`editorPaddingX`, `terminal.imageWidthCells` and `autocompleteMaxVisible` as
`Type.Number`, and only floors them in their SETTERS
(`Math.floor` inside `setEditorPaddingX`, `setImageWidthCells`,
`setAutocompleteMaxVisible`). A hand-edited `settings.json` may therefore hold `2.7`
and the getter returns it untouched.

Pier stores those three in Go `int` fields. A strict decode of `2.7` into an `int`
fails, and `decodeSettingsTolerantWithRejects` then DROPS the member, so the default
silently replaces the user's value. `floorSettingsNumber` accepts a fractional value
for exactly those three names and floors it, which keeps the setting.

The list is deliberately narrow: a fractional `compaction.reserveTokens` still
rejects through its getter, and its message names the safe-integer rule. Any other
numeric settings member keeps the strict decode.

Test: `TestToleratedNumberMembersFloorInsteadOfReject`.

### D547

**A copy of an empty key list stays an empty array, not nil.**

Reference: pi v1.6.0 (`faac5858`), `packages/tui/src/keybindings.ts` copies key
lists with array spread: `getResolvedBindings` uses
`keys.length === 1 ? keys[0]! : [...keys]`, `getKeys` uses
`[...(this.keysById.get(id) ?? [])]`, and `getUserBindings` uses the object spread
`{ ...this.userBindings }`. Every one of those keeps an EMPTY list as `[]`, so a JSON
consumer reads `[]`.

Pier cloned them with `append([]string(nil), value...)`, which returns **nil** when the
input is empty or absent. The three methods therefore marshaled an unset keybinding as
`null`, and an explicit `[]` in a user config came back as nil too. The existing
`TestResolvedBindingsShape` did not catch it because it asserts `len(unset) == 0`,
which holds for a nil slice.

All three copies now start from `make([]string, 0, len(value))`. Nothing else changes:
the elements, the order, and the single-key bare-string shape are untouched.

Tests: `TestResolvedBindingsUnsetIsAnEmptyArrayNotNil`,
`TestGetKeysUnsetIsAnEmptyArrayNotNil`,
`TestGetUserBindingsKeepsAnExplicitEmptyList`.

### D548

**The Windows path normalizer keeps a trailing separator and a relative path.**

`isLegacyWslBashPath` compares a whole normalized path against the System32 and
Sysnative launcher paths (`packages/coding-agent/src/utils/shell.ts`), so its
answer is only as good as the normalizer underneath it. Pier's
`normalizeWindowsPath` dropped a trailing separator and prefixed a separator onto
every path, which diverged from `win32.normalize` in two ways:

- `win32.normalize("C:\windows\system32\bash.exe\")` keeps one trailing separator,
  so the reference does not treat that path as the launcher. Pier stripped it and
  matched.
- `win32.normalize("..\..\x\windows\system32\bash.exe")` stays relative, and the
  fallback's `^[a-z]:\\windows\\(?:system32|sysnative)\\bash\.exe$` guard rejects
  it. Pier rooted it to `\x\windows\system32\bash.exe` and could match.

Both shapes are latent: the callers pass a `shellPath` setting and `%SystemRoot%`,
neither of which produces a trailing separator or a drive-relative path. The
normalizer also stays narrower than Node for shapes that cannot end with the
launcher suffix (a `..` popping past the start, a lone `.`, a `\\?\` device
prefix), so it is documented as a normalizer for the comparison rather than a port
of `win32.normalize`.

Tests: `TestNormalizeWindowsPathMatchesNode`,
`TestIsLegacyWslBashPathRequiresDriveLetter`.

### D549

**A word-navigation cursor outside the text normalises into range first.**

`word-navigation.ts` only bounds the cursor on one side. `findWordBackward` checks
`cursor <= 0`, and `findWordForward` checks `cursor >= text.length`; neither rejects a
negative cursor, and both then slice with it. A negative cursor therefore uses
`slice(-5)`, which returns the LAST five units, so
`findWordForward("hello world", -5)` walks forward from the end of the string and
returns 0 by accident of the arithmetic rather than by intent. Past the end, upstream
keeps the raw cursor as its starting offset while the slice clamps, so 16 and 1000 both
return 11 for "hello world".

The port normalises the cursor into `[0, length]` before slicing, so a negative cursor
walks from the true start and an over-long one walks back one word from the end. Every
in-range cursor agrees with the reference, and the editor only ever passes one
(`utf16IndexForByteOffset` of its own byte cursor), so this is a property of the
exported helper rather than a change to editor behaviour. The behaviour is pinned
rather than latent because `FindWordBackward`/`FindWordForward` are exported and a
caller outside `tui/` can reach it.

Test: `TestFindWordBoundsBeyondTheText`.

### D550

**The auth lock refreshes at a third of its stale window, not a half.**

Reference: pi v1.6.0 (`faac5858`), `packages/coding-agent/src/core/auth-storage.ts:122`
locks `auth.json` through `proper-lockfile` with `stale: 30_000`, and the library
defaults its refresh to `options.update = options.stale / 2` clamped to
`[1000, stale / 2]` (`node_modules/proper-lockfile/lib/lockfile.js:220-221`), i.e. every
15 s.

The port's `authFileLock.refresh` touches the lock's mtime every `staleMs/3` — 10 s.
A contender takes the lock over once `time.Since(mtime) > staleMs`, so what matters is
the margin between two refreshes and the stale window: the port leaves 20 s where the
library leaves 15 s, and a holder whose refresh is delayed by scheduling, a slow disk or
a suspended process is therefore LESS likely to have its still-live lock stolen. A dead
holder is detected at the same 30 s on both.

This is a deliberate safety margin rather than a parity claim: the reference's own
default is only a default, the two differ solely in how much slack a live holder gets,
and no supported behaviour depends on a lock being stolen 5 s earlier.

Test: `TestAuthLockRefreshUsesAThirdOfTheStaleWindow`.

### D551

**A virtual-model router that returns no model is rejected by name.**

Reference: pi v1.6.0 (`faac5858`), `packages/coding-agent/src/core/model-runtime.ts:1065`
reads `route.model.provider` straight off the router's return value. A router that resolves
to no model therefore dies with a JavaScript `TypeError: Cannot read properties of undefined
(reading 'provider')`, which says nothing about the virtual model that caused it.

Go has no such exception, so the port checks for a nil route model in
`ResolveVirtualModel` (`coding/modelruntime_virtual.go`) and returns
`Virtual model <provider>/<id> routed to no model.` instead. The condition is reachable from
a user router, which is the only writer of a `ModelRoute`, and the message names the virtual
model the reference's crash omits.

Everything else on that path matches: the `is not registered`, `is not a physical model` and
`has no credentials` texts are the reference's, and `route.State` passes through untouched.

Test: `TestVirtualModelRegistrationAndRouting`.

### D552

**A theme predicate reports false for a name it cannot resolve.**

Reference: pi v1.6.0 (`faac5858`),
`packages/coding-agent/src/modes/interactive/theme/theme.ts:842` defines
`isLightTheme(name) = loadTheme(name ?? currentThemeName ?? SYSTEM_THEME_NAME).appearance === "light"`,
and `loadTheme` reaches `loadThemeJson`, which throws `Theme not found: <name>` for a name
that is neither built in, registered, nor present in the custom themes directory.

A predicate cannot throw in Go, so `IsLightTheme` in
`coding/interactive/themefactories.go` returns false when `loadTheme` reports that error. The
answer is the safe one for the only thing the value is used for (choosing light or dark CSS
variants): an unresolvable theme is treated as dark rather than aborting the caller.

The sibling `GetThemeExportColors` needs no row: its `recover` is the port of the
reference's own bare `catch { return {} }`.

Test: `TestIsLightThemeResolvesTheThemeAppearance`.

### D553

**A context file that cannot be read becomes a diagnostic, not a stderr warning.**

Reference: pi v1.6.0 (`faac5858`), `packages/coding-agent/src/core/resource-loader.ts:228`
prints `console.error(chalk.yellow("Warning: Could not read <path>: <err>"))` when a file
passes its `existsSync`/`isFile` gates and then fails to read.

The port collects it as a `coding.ResourceDiagnostic` instead, surfaced in the interactive
loaded-resources area beside the skill, prompt and theme sections. Three reasons the write is
not ported: nothing in the reference redirects `console`, so its warning prints straight
through the TUI frame it is drawn over; the reference has no collected channel for this case
even though it has one for themes (`themeDiagnostics`); and a write to stderr from inside the
context loader would put I/O in a library layer that `resourceOptions` callers do not expect.

A file that is merely absent stays silent on both sides: the reference's warning sits behind
`existsSync`, and a Stat failure is the normal case for a directory with no context file.

Tests: `TestLoadProjectContextFilesWithDiagnosticsReportsAnUnreadableFile`,
`TestLoadContextFileFromDirPreference`.

### D554

**An unknown content block type is kept verbatim, not treated as a broken message.**

Reference: pi v1.6.0 (`faac5858`) loads session entries with a plain `JSON.parse` and no
discriminator check, so a content block of any `type` survives into the context.

The port decodes blocks by `type` and rejected the whole message on an unrecognised one, so
`ai.UnmarshalMessage` on a user message holding `{"type":"futureBlock","v":1}` errored and
every caller that treats a decode error as "skip this message" dropped it, including its valid
`text` block. `OpaqueContent` in `ai/messages.go` now carries the block's `type` and its
original JSON bytes, so the message survives and a later save re-emits the block unchanged.
Unknown members inside a known type are unaffected: they are already ignored by the typed
decoders, while an opaque block keeps its own bytes exactly.

A block with **no** `type` is still an error. That is malformed rather than newer, and the
opaque form needs a discriminator to report.

Reachable only from a newer pier: the four known types are this project's whole set, and an
older pier reading a newer session's block is the case this preserves. `OpaqueContent`
satisfies `UserContent`, because a future user block is what it most likely is; a future
assistant-only block still round-trips as `Content` but is refused in a user list by the
existing check, so a known `toolCall` in the wrong list keeps failing.

Tests: `TestUnknownContentBlockSurvivesRoundTrip`, `TestContentBlockWithoutTypeIsRejected`,
`TestUserContentListRejectsToolCall`.

### D555

**The cost breakdown filters and sorts by the numeric cost.**

Reference: pi v1.8.0 (`867444aa`), `packages/coding-agent/src/core/usage-totals.ts`. The breakdown
entry is declared `{ key: string; cost: number; tokens: number }` (`:57-59`) and built at `:92-96`
from `totals.cost`. `UsageTotals.cost` is declared `number` (`:4-10`) and initialised to `0`
(`createUsageTotals`, `:12-20`), and `addUsageToTotals` accumulates it with
`totals.cost += usage.cost.total` (`:22-28`), so it is a plain number. The filter at `:97` is a real
numeric comparison and the sort at `:98` a real numeric subtraction.

An earlier version of this row claimed `totals.cost` was a `UsageCost` record and that both lines
were therefore `NaN` no-ops. That was false at the revision it cited as well: at `faac5858` the
field was already `number` and already `0`-initialised. Probed the compiled
`getUsageCostBreakdown` over four assistant entries (cost 5/0 tokens, 1/10, 2/10, 2/10): it keeps
the cost-only bucket and orders `costly, same1, same2, cheap`, byte-identical to
`rankUsageBreakdown`'s `[{"a/costly",5,0},{"a/same1",2,10},{"a/same2",2,10},{"a/cheap",1,10}]`.

The port matches that directly: `totals.Cost > 0` and `sort.SliceStable` by descending numeric cost,
with a tie left in insertion order.

Test: `TestUsageCostBreakdownFiltersAndSortsByNumericCost`.

### D556

**`/stats` shows a numeric cost, and the footer's cost is a number.**

Reference: pi v1.8.0 (`867444aa`). `SessionStats.cost` is declared `number`
(`core/agent-session.ts:372`) and `getSessionStats` assigns `cost: usageTotals.cost` (`:4449`),
where `usageTotals` is a `createUsageTotals()` result (`:4406`). Its `cost` field is a `number`
(`usage-totals.ts:4-20`), so `modes/interactive/interactive-mode.ts:7086-7088`'s
`stats.cost > 0` is a real comparison and `stats.cost.toFixed(3)` a real format call; the footer's
`if (usageTotals.cost || …)` / `usageTotals.cost.toFixed(3)` (`components/footer.ts:193-194`) works
the same way.

An earlier version of this row claimed `cost` was the `UsageCost` record, making the gate always
false and the format throw. That was false at the revision it cited too, for the same reason as
D555, and the signed numbers here are not the ones that revision had.

The port carries `SessionStats.Cost` as a `float64` and formats it with `JSNumberToFixed(…, 3)`,
which is the same arithmetic on both sides.

Test: `TestUsageCostBreakdownFiltersAndSortsByNumericCost` pins the breakdown's numeric cost and
ordering; `TestSessionStatsReportCost` pins the stats value.

### D557

**A request-scoped model and thinking level in `prepareRequest`.**

Reference: pi v1.6.0 (`faac5858`), `packages/agent/src/agent-loop.ts` applies a
`prepareRequest` update (`model`, `thinkingLevel`) to the run's config, so the
selection persists into every later request. The pinned `packages/agent` has no
way to apply a value to one request only.

`AgentRequestUpdate.RequestModel` and `RequestThinkingLevel` apply to the request
that follows and leave the run's own selection untouched, so the next request is
prepared again. A harness that routes a virtual model to a physical one needs
this: with only the persistent form, the routed physical model would replace the
virtual selection and the next request could not be routed again. The persistent
fields behave as upstream; the request-scoped ones are pier-only.

Test: `TestPrepareRequestRequestScopedModel`.

### D558

**A proxy URL's trailing slashes are trimmed before `/api/stream` is appended.**

Reference: pi v1.6.0 (`faac5858`), `packages/agent/src/proxy.ts` `streamProxy` fetches
`${options.proxyUrl}/api/stream`, so a configured `https://genai.example.com/` requests
`https://genai.example.com//api/stream`, which many servers route to a 404.

`StreamProxy` applies `strings.TrimRight(ProxyURL, "/")` first, so a URL with or without a
trailing slash reaches the same endpoint. A URL that works upstream (no trailing slash) is
unchanged; only the broken spelling now works.

Test: `TestStreamProxyTrimsTrailingSlashFromProxyURL`.

### D559

**`ResolveHeadersOrThrow` reports the first unresolvable header in key order.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/resolve-config-value.ts`
`resolveHeadersOrThrow` walks `Object.entries(headers)`, so the header named by the error is
the first one in the object's insertion order.

A Go map has no insertion order, and ranging over it named a different header on each run
when several were unresolvable (and ran command headers in a random order). `ResolveHeadersOrThrow`
now walks the keys sorted, so the error is stable. With one bad header the message is unchanged.

Test: `TestResolveHeaders`.

### D560

**The exact walk rejects a rule by its first byte, and a folded literal's set
covers its whole fold orbit.**

Reference: pi v1.7.0 (`fb0fe823`) runs highlight.js 10.7.3, whose sticky
alternation decides every rule in one engine pass; the port's dispatch asks each
candidate rule's walk separately (D523), so a rule that cannot match at the
current byte was still walked until its first test failed. XML is the worst
case: a tag walk opens a mode per name, attribute and string, and
`<script>`/`<style>` add an auto-detected sublanguage, so `sample.xml` made 145
dispatch decisions and 334 walks in 355 bytes against 305 after the change.

`exactProgram` now records every byte its rule can begin with (the same
`addFirstBytes` the dispatch's first-byte table uses), and `matchExactCaps`
returns "no match" in one comparison when the byte at the position is not in it.
The set is only kept for a rule with a non-zero minimum length, because a rule
that can match empty starts at a byte no element consumes.

Building that set found a bug in `ruleFirstByteSet`: a folded literal added only
`unicode.ToUpper` and `unicode.ToLower` of its first rune, but case folding is an
orbit, and `k`, `K` and U+212A (KELVIN SIGN) share one while only U+212A starts
with byte 0xE2. A rule like `(?i)k` therefore had a set that omitted a byte its
regexp matches; the dispatch's own pre-filter had the same gap, unused only
because no language starts a rule with a folded non-ASCII alternative. Both now
walk `unicode.SimpleFold`.

Three smaller costs on the same path, all reference-faithful: `doBeginMatch`
made an empty `map[string]string` for every mode entry although only
END_SAME_AS_BEGIN reads `response.data`, `startNewMode` made one for every mode
without a callback, and `multiRegex.compile` ran `preparePattern` three times per
rule. Both maps are now made on first use and the prepared rule is shared.

`BenchmarkHighlightXML` (`internal/highlight/testdata/sample.xml`) moves from
74.3-77.2 us (4.5-4.7 MB/s, 794 allocations) to 65.9-67.9 us (5.1-5.4 MB/s, 672
allocations), measured by interleaving the two trees because this machine's load
average moved single runs by 10%. Measured before and after over all 192 golden
fixtures, the total moves from 7.12 ms to 6.82 ms with no fixture slower: the two
the first pass flagged (`sample.vala`, `sample.http`) re-measured at 12.3-13.2 us
against 13.9-14.3 and at 495 us against 492-520.

What is left on that fixture is not the dispatch. Replacing the `<style>` and
`<script>` bodies with spaces of the same length, so only the sublanguage work
goes away, moves it from 66-67 us to 55-56 us, and emptying them moves it to
48-50 us: the two auto-detected blocks are 11 us and the tree, keyword and mode
work over the rest is the other 49. A cache of sublanguage results keyed on the
block's text therefore cannot reach the remaining gap: a second identical
`<style>` block costs +11 us today, and the fixture has no repeated block to
save. Even a zero-cost sublanguage path stays at 49 us, against 36.8 us for
`zyedidia/highlight` on the same file, so the rest of the difference is pier's
own token-tree and per-mode cost, not a missing shortcut.

`TestGoldenHighlight` still matches every `.html` byte for byte. Over the same
17 fixtures, measured back to back on one machine, pier totals 1.79 ms against
14.37 ms for `zyedidia/highlight` (8x faster); XML is the single loss at 54.3 us
against 36.8 us.

Test: `TestFoldedLiteralFirstBytesCoverTheFoldOrbit` and
`TestExactFirstByteRejectionMatchesTheRegexp`; `BenchmarkHighlightXML` keeps the
cost visible.

### D561

**An OSC color channel too long to scale reports black, not a theme panic.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/tui/src/terminal-colors.ts`
`parseOscHexChannel`, which computes `16 ** channel.length - 1` and
`parseInt(channel, 16) / max * 255` in JavaScript doubles.

The port computed the maximum with `math.Pow` and the value in float64, which
matches the reference only while `16**len` stays finite. Past 256 hex digits it
is `+Inf`, so the quotient is `NaN`, and `int(math.Round(NaN))` in Go is
`math.MinInt` where `Math.round(NaN)` in JavaScript is `NaN`. The parsed reply
then carried `RgbColor{-9223372036854775808, ...}` with `HasRGB` true, and the
theme's `rgbToThemeColor` feeds those channels to `tui.NewRgbColor`, which
rejects anything outside 0..255 with an error the caller panics on. A terminal
reply is untrusted input, so a long channel crashed the app.

A channel that is not all hex digits is still rejected. A valid one now returns
0 for each channel when the scale is not finite, which is what the reference's
`Math.round(NaN)` converts to. `TestParseOscColorResponse` covers both the
overflowing channel and the ordinary `rgb:`/`#rrggbb` forms.

### D562

**An ANSI 256-color index past the table exports as black, not a malformed
color.**

Reference: pi v1.7.0 (`fb0fe823`)
`packages/coding-agent/src/core/export-html/ansi-to-html.ts` `color256ToHex`,
whose three branches are guarded by `index < 16`, `index < 232` and an
unguarded grayscale ramp.

The port clamped an SGR parameter to `maxSGRParameter`, so a `38;5;1000` reached
its grayscale branch with an index the table does not have. That branch computes
`8 + (index-232)*10`, which is 7688 for 1000, and `%02x` widens a value past two
digits instead of truncating it, so the exported span carried
`color:#1e081e081e08` (the same four-digit channel three times). The HTML is
still well formed and the browser drops the declaration, but the export named a
color that does not exist and no test looked at an index outside 0-255.

Indices 0-255 keep their exact output. A larger one now returns the black the
table's first entry uses, which is what an undefined index visually falls back
to. `TestAnsiToHTML` covers `38;5;1000` beside the in-range cases.

### D563

**A Responses event the handlers reject becomes the stream's error, not a panic
out of `ProcessResponsesStream`.**

Reference: pi v1.7.0 (`fb0fe823`)
`packages/ai/src/api/openai-responses.ts`, whose whole stream loop sits inside
`try { ... } catch (error) { output.stopReason = "error"; ... }`.

The port reports a rejected event from inside the callback with `panic(err)`
(`error`, `response.failed`, and a custom-tool-input close that contradicts the
streamed value). `StreamOpenAIResponses` happens to sit under an outer `recover`,
so the OpenAI and Azure paths survived, but `ProcessResponsesStream` is also
called directly by the Codex adapter, which has nothing above it: a server that
sent `response.custom_tool_call_input.done` with an input that did not extend the
streamed deltas killed the process.

The callback now recovers its own panic, records it, and makes the remaining
events no-ops, so the failure is the error the function returns. Same idiom,
one level closer to where the reference's `try` sits.

Test: `TestProcessResponsesStreamFunctionCallAndErrors` (the "custom tool input
that contradicts the streamed value" subtest).

### D564

**`BuildOpenAICompletionsParams` returns a grammar tool-input failure instead of
panicking.**

Reference: pi v1.7.0 (`fb0fe823`)
`packages/ai/src/api/openai-completions.ts`, where `getGrammarToolInput`
(`constrained-sampling.ts:169`) throws for a custom tool call whose argument is
not a string, and the call site sits inside the stream's `try`.

The port's converter reports that same failure with `panic(err)`, which the
stream function recovers, so the streaming path was unaffected. But
`BuildOpenAICompletionsParams` is a separate exported entry point whose signature
is `(*OpenAICompletionsParams, error)`: a caller that builds a request body
without streaming got an unrecovered panic from a transcript it cannot convert,
where its sibling `ConvertAnthropicMessages` returns an error for the same class
of failure. The builder now converts through a small wrapper that recovers the
converter's panic into the error it already promises.

Tests: `TestBuildOpenAICompletionsParamsReportsAGrammarInputError`;
`TestProcessResponsesStreamFunctionCallAndErrors` still covers the streaming
path.

### D565

**Path completion after a multi-byte separator starts at the next character, not
inside the separator.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/tui/src/autocomplete.ts`,
`findLastDelimiter`. It walks UTF-16 units, adds the consumed character's length,
and stores `index - 1`, so its callers' `slice(index + 1)` begins on the
character after the delimiter, whatever the delimiter's width.

The port walked `range text`, which yields each rune's first byte, and stored
that. Slicing from `index+1` then landed inside the delimiter whenever it was
multi-byte, which every CJK punctuation separator is: typing `日本，x/pa` handed
the file search `"\xbc\x8cx/pa"`, an invalid-UTF-8 prefix, so completion after
Chinese or Japanese punctuation looked for a path that cannot exist. A one-byte
delimiter masked the bug because its first and last byte coincide.

`findLastDelimiter` now records `index + len(string(character)) - 1`, the
delimiter's last byte, keeping the callers' `+1` slice.

Test: `TestExtractPrefixAfterMultibyteSeparator`.

### D566

**Grapheme segmentation follows rules GB9c and GB11 by their UCD properties, not
by script block and not by `unicode.IsMark`.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/tui/src/utils.ts`, which segments with
`Intl.Segmenter` (ICU 78, Unicode 17).

Three differences, found by comparing `VisibleWidth` against the pin over 95,345
generated strings (168 wrong before, 0 after):

1. GB9c needs `Consonant [Extend Linker]* Linker [Extend Linker]* x Consonant`.
   The port joined a linker to any following letter of the linker's own script
   block whenever the linker was the previous code point, so a linker that began
   a cluster absorbed the next consonant, and the `[Extend Linker]*` tail broke
   the chain at an Extend between the linker and the consonant.
2. InCB is a property, not a script block: Devanagari's virama joins an Oriya,
   Bengali or Myanmar consonant but not a Tamil one, and nine of the twenty
   InCB=Linker viramas (Khmer, Kannada, Sinhala, Gurmukhi, Grantha,
   Tulu-Tigalari, ...) join at all. The block map got the cross-script joins
   backwards and ignored those nine. Both tables now hold the Unicode 17
   DerivedCoreProperties InCB lines verbatim.
3. GB11 joins `ExtPict Extend* ZWJ x ExtPict`, and only Extend continues that
   chain. `isGraphemeExtend` uses `unicode.IsMark`, which also covers Mc
   (SpacingMark), so a spacing mark such as U+093F wrongly continued the chain
   and a following emoji was absorbed: `👍🏽ि‍🤖` measured 3 cells where the pin
   says 5. `isSpacingMark` now separates Mc, and both GB11 and the GB9c chain
   end there.

Tests: `TestInCBTablesMatchUnicode17`,
`TestGraphemeGroupsRequireAConsonantBeforeALinker`,
`TestGraphemeGroupsEndTheEmojiChainAtASpacingMark`.

### D567

**A parent cycle in the session tree shows its members instead of hiding them.**

Reference: pi v1.7.0 (`fb0fe823`)
`packages/coding-agent/src/modes/interactive/components/session-selector.ts`
`buildSessionTree`, which guards only a session naming itself and otherwise
recurses.

A session file names its parent, so a stale or hand-edited `parentSessionPath`
can point two sessions at each other. Both then sit in a cycle no root reaches,
the activity walk that starts at the roots never visits them, and the resume
picker listed neither: two sessions vanished with no error. The reference does
not crash either, it never returns; the port cannot leave the loop unbounded and
must not lose sessions, so after linking it marks everything reachable from the
roots and promotes each remaining node to a root with every cycle edge into it
cut. A cycle-free set takes the same path as before: the reachability pass only
runs when a root count shows nodes are unreachable.

Test: `TestBuildSessionTreeKeepsSessionsInAParentCycle`. The rebuild benchmark is
unchanged at 1.0/4.1/18.4 ms for 500/2,000/10,000 sessions.

### D568

**A self-paced `/loop` re-arms itself; `schedule_wakeup` only changes the
interval.**

No upstream counterpart: `/loop`, `schedule_wakeup` and the cron tools are pier's
own, so this is a design change and not a parity copy.

Before this, a self-paced loop was a single one-shot wakeup. It fired once, the
scheduler dropped it (`if !job.Recurring { continue }`), and nothing in the
process could re-arm it: the loop continued only if the run itself called
`schedule_wakeup` again. A run that finished without that call ended the loop
silently, with no job, no error and no notice, which made `/loop <prompt>` behave
like a single `/goal` prompt. That is not a discipline problem to be fixed with
a stronger prompt note; the mechanism has to carry it.

`SetWakeup` now marks the job `SelfPaced` with its `WakeupDelay`, and `fireDue`
re-arms such a job at that interval instead of dropping it. A run therefore
repeats without any tool call, and only `stop` ends the loop.

`schedule_wakeup` follows: it calls `SetWakeupDelay`, which changes the next fire
on the armed job and keeps its stored prompt, instead of arming a new job from the
prompt it was passed. The prompt field stays accepted and optional, because a new
job armed from a `/loop …` prompt would re-enter the slash command rather than
the loop; the job's own prompt is the already-noted text. With no loop armed the
tool reports that instead of starting one.

`/loop <prompt>` now always arms the job, idle or busy, so the loop exists from
the first run; a busy agent's first run waits in the scheduler as before (D537).
`Postpone`, which exists for a busy delivery, pushes a self-paced job back in
place rather than reviving a dropped one.

A self-paced loop is armed with delay 0 so its first run starts at once, so the
re-arm interval has a floor of `LoopDefaultWakeupDelay` (one minute, the tool's
own minimum). Without it the job was due on every scheduler pass: the timer found
a zero wait, fired, re-armed at zero and spun, enqueuing a prompt per pass.

`/loop` on an idle agent submits the first run itself, through the same prompt
path a fire takes, so the job it arms is the run *after* that one and is set one
interval ahead. Arming it at zero instead started every loop with two identical
runs, which a stub provider showed as two completions in the same second. A busy
agent has run nothing yet, so its job stays due immediately (listed as "Once,
when the agent is idle"), which keeps the D537 behaviour.

Tests: `TestSelfPacedWakeupReArmsItself`,
`TestSelfPacedWakeupReArmsWithAFloor`,
`TestLoopCommandSelfPacedRunsOnceThenReArms`,
`TestScheduleWakeupChangesTheArmedLoopsInterval`,
`TestLoopCommandSelfPacedRunsNow`, `TestLoopWordsAfterASubcommand`.

### D569

**The loop feature exposes one tool, `loop`, and schedules by interval only.**

No upstream counterpart: these tools are pier-only.

The feature had four tools (`schedule_wakeup`, `cron_create`, `cron_delete`,
`cron_list`) whose names said nothing to a model that had never seen them, and
the cron ones took an expression the model had to construct. They are now one
tool, `loop`, with exactly two parameters: `interval` (`5m`, `2h`, `1d`, at least
a minute) and `prompt`, both required, and nothing else.

The tool has no actions. It cannot list, cancel, pace or stop: those are the
user's, `/loop list` and `/loop stop`, and giving the model a second way to
reach them made it report state the user could already see and stop a loop the
user had started. A self-paced `/loop` re-arms itself, so nothing about pacing is
the model's business either. `LoopToolOptions.OnWakeup`/`OnStop`,
`LoopScheduler.SetWakeupDelay`, `LoopScheduler.ClearWakeup` and the wakeup delay
bounds are deleted with their last caller; `Remove` and `RemoveAll` now forget
`wakeupID` themselves, which is how `/loop stop` ends a self-paced loop.

A one-off is not expressible. `LoopJob.Recurring` and `Add`'s `recurring`
argument are gone: a schedule that should run once is a goal, not a loop, and
keeping a second shape in the same tool only made the model pick between two
similar words. Superseded in part by D582, which splits that one tool into
`get_loop` and `set_loop` the way the goal tools are split; the actions and the
one-off refusal below are unchanged. Consequently every job stays armed after its fire, so `Postpone`
retimes the one already there, and a busy `/loop` retries only the self-paced job
(`job.SelfPaced`) rather than every job that is not `Recurring`.

Intervals are exact. The cron layer (`coding/cron.go`, `ParseCron`,
`HumanCronSchedule`, `LoopCronForInterval`, `AddEveryDays`) is deleted: it
existed to snap an interval onto a cron step that divides its unit, so `/loop 7m`
ran every 6 and `/loop 45m` ran hourly, and `AddEveryDays` existed only to keep a
day step off cron's day-of-month arithmetic. A job now stores its `Interval` and
fires `Interval` after each run, so a day step is a 24-hour step and there is no
month-end special case. A sub-minute interval is refused rather than promoted.

The lower divider's loop count reads "1 loop" / "2 loops" instead of "scheduled".

Tests: `TestLoopSchedulerAddUsesTheInterval`,
`TestLoopSchedulerDayIntervalCrossesMonthEnd`,
`TestLoopCommandUsesTheTypedInterval`, `TestLoopToolRenderers`,
`TestCronListKeepsEachJobOnOneRow`, `TestCronCreateOneShotAndList`,
`TestCronListEmpty`, `TestScheduleWakeupClampsDelay`,
`TestEditorLowerDividerCountsBackgroundCalls`,
`TestLoopToolsContributeToSystemPrompt`.

### D570

**`/loop finish` ends a loop after the iteration that is already running.**

No upstream counterpart: `/loop` is pier-only.

`/loop stop` read as an abort, but it could not abort anything: it removed the
job, and a run that was already streaming kept going, so the command's name
promised a cancellation it did not perform. `/loop finish` says what actually
happens. A loop whose run is in flight is marked `LoopJob.Finishing`: `fireDue`
skips it, the job stays listed so the divider's count and `/loop list` still
show a loop that is running, and the host removes it when that run settles
(`LoopScheduler.EndRun`, wired to `SessionAgentSettled`). A loop with no run in
flight has no iteration to finish and goes at once, so the command never
pretends a loop is still running when it is not.

`Finish` returns `(deferred, ok)` so the status can say which happened: "Loop 1
finishes its run, then stops." or "Loop 1 ended.". A deferred removal waits for
one settle, which covers the goal rounds and follow-ups that settle runs for.

A self-paced loop's first run is submitted by `/loop` itself rather than by a
fire, so that job had never recorded a fire and `Finish` removed it while its
run was still streaming, which the live check caught. `MarkRunning` records the
run at that submit, so the first iteration finishes like any other.

Superseded by D577: `/loop` has no finish. The rename only picked the least wrong
name for a command the user then still could not use on a loop they wanted to
keep, and pause covers what finish did without the deferred removal, `EndRun` and
`MarkRunning` that carried it.

Tests: `TestLoopCommandArgumentCompletions`, `TestLoopUsageNamesTheSubcommands`.

### D571

**A session runs one loop, so the scheduler holds a single slot.**

No upstream counterpart: `/loop` is pier-only.

Two loops competing for one agent is not a state the user asked for and not one
they can see: the divider counts them, but a run from each interleaves in the
same transcript with no way to tell which prompt produced which turn. The
scheduler held a `[]*LoopJob` with an id per job, a 50-job cap, `Remove(id)`,
`RemoveAll`, per-job `Postpone`, a `wakeupID` for the self-paced entry, and a
`pendingRemoval` map keyed by id. All of that exists only to tell jobs apart, so
with one loop it is gone: `LoopScheduler` holds `*LoopJob`, and the API is
`Add`/`SetSelfPaced`/`Job`/`Clear`/`Pause`/`Resume`/`Postpone(delay)` with no
ids anywhere. `Count()` still reports 0 or 1 for the divider, and
`loopJobID` is deleted with the cap and `errLoopCapReached`.

Both entry points retune the armed loop rather than arming a second one (D573):
`Add`, the interval form, replaces its interval and prompt, and `SetSelfPaced`,
the `/loop start <prompt>` form, replaces it with a self-paced one, because
naming a new prompt means that prompt. A start replaces a paused loop too, since
a start means it runs (D577). `/loop` takes no ids, so the completion menu offers
no ids either.

Tests: `TestLoopSchedulerRemove`, `TestLoopSchedulerCap`,
`TestLoopSchedulerPauseAndResume`, `TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopStatusKeepsTheLoopOnOneRow`, `TestLoopCommandArgumentCompletions`,
`TestSessionReplacementDropsScheduledLoops`.

### D572

**A run that dies mid tool call reports its failure beside the frame, not as the
call's output.**

Upstream (`pi` v1.7.0, `fb0fe823`): `assistant-message.ts` suppresses a run's
aborted/error notice when the message carries a tool call, on the grounds that
"tool execution components show the error", and `interactive-mode.ts` settles
each pending frame with `updateResult({content: [{type: "text", text:
errorMessage}], isError: true})`.

That draws the provider's or the abort's wording in `toolOutput` inside the
call's frame, so `A service behind this endpoint returned an invalid response.
Retry shortly.` reads like something the command printed, at the tail of output
the command never finished producing. Only the frame's `toolErrorBg` background
marks it as a failure, and for the shell frame that background is the whole
signal.

The reason belongs to the run, not to the call. `EventDispatcher.handleMessageEnd`
and the replay path in `TranscriptRenderer` now settle the abandoned frames with
an empty error result, so each shows as failed with no output, and then add the
notice as an ordinary error line under them, the way every other run failure
prints. `runEndNotice` and `assistantHasToolCalls` are shared by the message
component, the dispatcher and the replay, so the three agree on the wording and
on when the component itself draws it.

Tests: `TestAFailedRunReportsItsErrorBesideTheToolFrame`,
`TestTranscriptToolCalls`, `TestAssistantMessageStopNotices`,
`TestCancelledProviderRendersOneAbortNotice`.

### D573

**A schedule retunes the running loop, and the divider says "loop", not "1 loop".**

No upstream counterpart: `/loop` is pier-only.

The agent could not correct a cadence it had started. `Add` refused while a loop
was armed (`errLoopActive`), so turning a two-hour maintenance pass into a
one-minute one meant the user running `/loop finish` and asking again, which also
threw away the loop's history of runs. A second schedule now retunes the one slot
instead: the interval, the prompt and the age window are the new ones, re-armed
from now, and the old cadence and prompt are gone. The loop is still never
stopped from a tool: a loop the user is finishing is refused
(`errLoopFinishing`), because it fires no further run and a retune would undo the
finish. `errLoopActive` is deleted, and `SetSelfPaced` states the same rule.

The divider label follows. `LoopScheduler.Count()` still reports 0 or 1 for the
wiring that drops the loop when the feature is turned off, but the lower divider
prints `loop` with no number: a count that cannot pass one read like a tally that
could.

Superseded in part by D581: the replacement reports "Loop started" like a first
start, and the loop is held by pause rather than refused while finishing.

Tests: `TestLoopSchedulerRetunesTheRunningLoop`, `TestLoopToolRetunesTheArmedLoop`,
`TestLoopSchedulerRemove`, `TestLoopSchedulerCap`,
`TestEditorLowerDividerCountsBackgroundCalls`.

### D574

**`whatwgurl.Origin` drops a zero-padded default port, as the parser does.**

The WHATWG URL parser normalizes a port while parsing it (`port state`), so
`new URL("http://example.com:0080/z").origin` is `http://example.com`, and
`new URL("https://example.com:08443/z").origin` is `https://example.com:8443`.
`net/url` keeps the port as written, so `Origin` trimmed only the literal `:80`
and `:443` suffixes and answered `http://example.com:0080` where the parser
answers `http://example.com`. Two URLs the parser calls the same origin
therefore compared different, which is a false mismatch in the MCP OAuth
discovery and ChatGPT loopback checks that use the origin for equality. `Origin`
now writes the port as the parser does, dropping the leading zeros and then the
scheme's default, and leaves a port that is not a run of digits as written
because `net/url` accepts it and the parser does not.

Two differences remain and are deliberate. `ResolvePath("")` is `""` where the
parser's pathname is `/`: both sides of the comparison come from a parsed URL, so
an absent path compares equal to an absent path either way. `ResolvePath` also
resolved `%2F` as a separator, because the caller passes the decoded
`url.URL.Path`: an encoded slash is a literal character there, so a path such as
`/a/%2f/..` resolves differently. That direction only accepts a path the parser
would also resolve to the expected one, or rejects one it would accept, and the
check it serves reports a paste error rather than authorizing anything.

Tests: `TestOriginNormalizes`.

### D575

**A radix literal past 64 bits is still a finite number, as it is upstream.**

`jsnum.Number` handles `0x`/`0b`/`0o` strings with `strconv.ParseUint`, which
reports an overflow past 64 bits, so a longer literal came back unusable where
`Number()` gives a finite value: `Number("0x1FFFFFFFFFFFFFFFF")` is 2^64 and
`Number("0x" + "f"*40)` is 1.461501637330903e48. The digits now accumulate in a
`big.Int` when `ParseUint` overflows, and one correctly rounded `big.Float`
conversion gives the same double Node does; the ordinary path keeps the
allocation-free `ParseUint`. The fallback accepts digits only, because
`big.Int.SetString` would also take a sign and `Number("0x+10")` is NaN upstream.

A differential run over 66 literals against `Number()` in Node now differs only on
the non-finite values, which `Finite` rejects on purpose
(`TestNumberRejectsInfinitiesLikeIsFinite`): `"Infinity"`, `"-Infinity"` and
`"1e400"` are `ok=false` here, so a caller's `|| default` applies instead of an
infinite timeout or expiry.

Tests: `TestNumberMatchesJavaScriptCoercion`.

### D576

**The lower divider names an armed goal, as it names a running loop.**

No upstream counterpart: the goal feature is pier-only (D496) and the divider
label is pier-only (D537).

The divider already names a running loop and counts backgrounded calls, so a
session pursuing a goal looked idle there even though every settle starts another
round. It now prints `goal` first, with no count for the same reason the loop has
none (D571), and keeps the existing order after it: `── goal · loop · 1
background ──`. `App.goalArmed` reads the current session's controller at render
time, so a session switch or a cleared goal changes the divider without
rewiring. A paused, blocked-without-arming or completed goal names nothing,
because the divider reports what is being worked on, not what is stored.

Tests: `TestEditorLowerDividerCountsBackgroundCalls`,
`TestAppShowsAnArmedGoalInTheLowerDivider`.

### D577

**`/loop` has four subcommands: start, pause, resume and status.**

No upstream counterpart: `/loop` is pier-only.

The command had grown a vocabulary that only made sense to its own history:
`list` showed the loop, `finish` ended it after the running iteration, an
interval argument started it, and a bare prompt started a self-paced one. There
was no way to hold a loop without destroying it, and `finish` needed a deferred
removal (`LoopJob.Finishing`, `LoopScheduler.Finish`/`EndRun`, `MarkRunning`, and
a `SessionAgentSettled` hook) to avoid cutting a run short. The command now takes
one of four words, so what it does is readable from its first token:

- `start [interval] <prompt>` starts the loop, replacing the one that is running
  or paused; without an interval it is self-paced and re-arms itself (D568).
- `pause` stops the loop firing and keeps its prompt and schedule.
- `resume` re-arms it one interval from now, so a long pause does not fire a
  catch-up run.
- `status` describes it, and says it is paused when it is.

Everything after `start` is the prompt, so `/loop start finish 1 2` runs a prompt
that begins with a removed subcommand's word; text after the other three is a
usage error rather than silently ignored. `finish`, `list`, `LoopJob.Finishing`,
`LoopScheduler.Finish`/`EndRun`/`MarkRunning`, `errLoopFinishing` and the
`OnAgentSettled` hook are deleted: a loop is held by pause, replaced by start, and
dropped by a session switch, a shutdown, or turning the loop feature off.

Tests: `TestLoopSchedulerPauseAndResume`,
`TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopPauseKeepsTheFirstSelfPacedRun`, `TestLoopWordsAfterASubcommand`,
`TestLoopUsageNamesTheSubcommands`, `TestLoopCommandArgumentCompletions`.

### D578

**The divider drops its loop row when the loop is paused.**

The lower divider read `LoopScheduler.Count()`, which reports the armed slot, so
`/loop pause` left `── loop ──` on screen while nothing fired: the row said a
loop was running when the only thing running was the command that stopped it. The
editor now reads `LoopScheduler.Active()` (armed and not paused) through
`CustomEditor.LoopActive`, so a paused loop has no row and `/loop status` is what
says it is paused. `Count()` still reports the armed slot for the `/features` row
that names how many loops turning the feature off stopped, and a paused loop is
one of them.

Tests: `TestAppHidesAPausedLoopFromTheDivider`,
`TestEditorLowerDividerCountsBackgroundCalls`,
`TestLoopSchedulerPauseAndResume`.

### D579

**A bare `/loop` takes no parameter and reports the loop.**

`/loop` began as `/loop [interval] <prompt>`, so its argument hint read
`[interval] <prompt> | list | stop [id…]` and a bare `/loop` was a usage error.
After D577 the parameterless command has nothing to say about arguments: it
reports the loop, the way a bare `/goal` reports the goal. The hint now reads
`start|pause|resume|status`, and `/loop <anything else>` is still a usage error,
so an unrecognised first word is never guessed to be a prompt.

Tests: `TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopUsageNamesTheSubcommands`, `TestLoopCommandRejectsBadInput`.

### D580

**A loop command reports through the notice channel, and a pause raised during a
run waits for its settle.**

`/loop pause` answered on the status line, which every later status write
replaces: a pause typed while the agent was streaming was gone before the turn
ended, so the command looked like it had done nothing. Start, pause and resume now
report through `CommandWiring.LoopNotice`, the channel a goal notice uses
(`GoalController.SetUIHooks` to `TranscriptRenderer.ShowStatus`), and a notice
raised while the session is streaming or compacting is held by
`loopNoticeQueue` until `SessionAgentSettled` flushes it through
`EventsWiring.OnSettled`. A later notice replaces an earlier one, because the
queue reports the loop's current state rather than a history: pausing and
resuming during one run reports the resume. `status` keeps answering on the
status line, since it is a query rather than a change.

`OnSettled` is the narrow hook D577 deleted together with `/loop finish`; it now
carries this notice instead of a deferred job removal.

Tests: `TestLoopCommandNoticesStartPauseAndResume`,
`TestLoopNoticeQueueDefersUntilTheRunSettles`.

### D581

**Replacing a loop reports "Loop started", the same as starting one.**

D573 made the command and the tool say "Loop retuned" when a loop was already
armed, so the user could tell a replacement from a first start. That distinction
cost a check against `Count()` and read wrong in the case it was meant to
clarify: starting over a paused loop reported a retune even though nothing had
been firing. Both now say `Loop started (<schedule>).`, which is what the user
asked for and what is armed after the call; the previous schedule is visible in
`/loop status` whenever it matters.

Tests: `TestLoopCommandStartsPausesResumesAndShows`,
`TestLoopToolRetunesTheArmedLoop`.

### D582/D583

**The loop feature exposes `get_loop` and `set_loop`, and its row names them.**

No upstream counterpart: the goal feature is pier-only (D496) and so is `/loop`.

The feature had one tool, `loop`, which both wrote and was the only way to learn
what was armed: an agent that wanted to know its own schedule had to remember what
it had passed, and the transcript frame for the read was the same write frame. The
goal feature already teaches the model a split (`get_goal` reads, `set_goal`
writes, with `PromptSnippet`s and guidelines keyed by name in the system prompt),
so the loop follows it: `get_loop` takes no parameters and reports the armed loop
as JSON (`prompt`, `schedule`, `nextFire`, `selfPaced`, `paused`, or `null` when
none is armed, with the same object in the result `details`), and `set_loop` takes
the interval and the prompt and replaces whatever was armed. `LoopTools` returns
both, `loopToolNames` lists both for the feature toggle and the registry, and the
transcript has a frame per tool instead of one title for both.

Read-only means read-only: `get_loop` never changes the loop, and neither tool can
pause, resume or stop it, because those stay the user's `/loop` subcommands
(D569, D577).

The `/features` row names the two tools for the same reason: it read `Enable
/loop and the scheduling tools`, while the goal row above it read `Enable /goal
and the get_goal and set_goal tools`. "The scheduling tools" described nothing the
user could check, so after this split the row says `get_loop` and `set_loop`, and
the two feature rows read the same way.

Tests: `TestGetLoopReportsTheArmedLoop`, `TestLoopToolsContributeToSystemPrompt`,
`TestLoopToolsHaveRenderers`, `TestLoopGetRendererShowsTheState`,
`TestLoopFeatureToggleEnablesAndDisables`, `TestLoopFeatureRowNamesTheTools`.
### D584

**Escape pauses a firing loop.**

No upstream counterpart: `/loop` is pier-only (D537, D577).

Upstream's escape handler (`interactive-mode.ts` `defaultEditor.onEscape`) stops
the active run, aborts a bash call, leaves bash mode, or runs the double-escape
action. None of that has anything to say about a loop, because upstream has no
loop. Once `/loop` exists, Escape while a loop is firing is the user stopping the
work the loop asked for: leaving the loop armed starts another run minutes later
that nobody asked for, and the user has to remember a second command (`/loop
pause`) to say what Escape already meant.

The port therefore calls the app's `HandleLoopCommand("pause")` from two escape
branches: the streaming one (after the queue is restored) and the empty-editor
one, which is the idle case. Escape that merely leaves bash mode, or that lands
while the editor holds typed text, is not an interrupt and pauses nothing. The
pause is attempted only while `LoopScheduler.Active()` is true, so an Escape with
no loop, or over a loop the user already paused, stays silent instead of printing
`No loop is running.` on every press. The result is the pause command's own
notice, so the line under the editor and `/loop status` agree.

`KeyWiring` gained the `PauseLoop` seam rather than reaching into the app, like
its other handlers, and `validateWiring` does not require it: a headless wiring
in a test has no scheduler, and an unset seam is a no-op.

Test: `TestKeyWiringEscapePausesTheLoop`, `TestAppEscapePausesTheArmedLoop`.

### D585

**A skills walk visits each directory once, so a symlink cycle cannot hang it.**

Reference: pi v1.7.0 (fb0fe823) `core/skills.ts` `loadSkillsFromDirInternal`
recurses into every directory entry that `statSync` calls a directory, with no
visited set.

A skill collection with a relative symlink that resolves to one of its own
ancestors (`skills/a/up -> ..`) makes the reference walk that subtree forever:
`loadSkillsFromDir` on such a tree was still running after 20 seconds, and it
would freeze session creation, because skills are one of the four concurrent boot
passes. The port scans directories on a bounded pool, and that pool queued each
repeated directory again: 41 copies of a two-skill tree in a 10-second budget
before the fix.

`scanSkillTree` now keeps a `visited` set keyed by directory identity
(`statDeviceInode`, falling back to `filepath.EvalSymlinks` where the platform
exposes no inode) rather than by path, because a link names the same directory
differently. A repeated directory is dropped from the parent's entries before the
queue is filled, so both the scan and the assembly pass stop there, and a
legitimate symlink to a different directory is still followed.

Test: `TestLoadSkillsFromDirStopsAtASymlinkCycle`.

### D586

**The lenient base64 decoder reads UTF-16 code units, not UTF-8 bytes.**

Reference: pi v1.7.0 (fb0fe823) `utils/tool-result-images.ts`
`normalizeToolResultImages` and `core/agent-session.ts` `_normalizePromptImages`
decode image payloads with `Buffer.from(data, "base64")`, whose input is a
JavaScript string, so it reads UTF-16 code units and truncates each to its low
byte before deciding whether it belongs to the alphabet.

The port skipped whole UTF-8 bytes instead, so a non-ASCII character whose low
byte spells a base64 letter was dropped where the reference kept it: `"QUJDŁQUJD"`
(U+0141 is 0x41, the letter `A`) decoded to `414243` instead of
`414243010509`, and `"QUJDĽQUJD"` (U+013D is 0x3D, a pad) kept decoding past
what the reference treats as the end of the payload. The payload is image data,
so a mismatch changes the decoded size and can push an image past the inline
limit or, in the other direction, silently truncate it.

`DecodeImageBase64` now encodes the string to UTF-16 units and truncates each,
so `U+0141`, `U+013D` and `U+0100` behave as the reference does (letter, pad and
skip). ASCII input is unchanged, and 2,019 seeded payloads with non-ASCII and
astral characters now decode byte for byte as Node does.

Test: `TestDecodeImageBase64MatchesNode`.

### D587

**A stored api-key template that does not resolve leaves no key member.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/coding-agent/src/core/auth-storage.ts` `AuthStorage.read` ends with
`return { ...credential, key: resolveConfigValue(credential.key, credential.env) }`.
`resolveConfigValue` returns `undefined` when a `$VAR` template names an unset or
empty environment variable or its `!command` fails, and `JSON.stringify` omits an
undefined member, so the reference hands back a credential that has no `key` at
all.

The port only replaced the key when resolution succeeded and otherwise returned
the stored text, so `api-key` auth (`ai/helpers.ts` `envApiKeyAuth`, whose check
is `credential?.key`) treated `"$ANTHROPIC_API_KEY"` or a failed `!command` as a
real key and sent that literal string to the provider. Upstream instead falls
through to the provider's environment variables, which is what makes an unset
variable in `auth.json` behave like no entry there.

`AuthStorage.Read` and `ReadOnlyAuthStorage.Read` now return
`withoutResolvedKey` in that case: the key is cleared and `KeyPresent` is false,
so the marshalled credential has the same members as the reference's (a present
`env` still shows). The read-only store keeps a `!command` key unresolved by
design, exactly as the reference's does.

Test: `TestAuthStorageDropsAnUnresolvableKey`.

### D588

**A catalog write keeps every sibling entry exactly as parsed.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/models-store.ts`
`FileModelsStore` parses the file with `JSON.parse`, changes one provider and
writes the whole parsed object back with `JSON.stringify`. Every other provider
therefore survives untouched, including members and entry shapes the TypeScript
interface does not declare: the interface is a compile-time type, not a decoder.

Pier decoded all entries into the typed `ai.ModelsStoreEntry` and re-encoded
them, which lost two things. A sibling's unknown member disappeared on the next
write of any provider (an entry `{"models":[],"futureMember":{...}}` came back as
`{"models":[]}`), and a sibling the typed decoder rejected (`{"models":"text"}`,
or a non-object entry) failed the whole parse, so every write and delete returned
a Go decode error and every read served an empty store.

`storedModelsDoc` now keeps each provider's canonical JSON beside the decoded
catalogs. A read decodes the entries it can and skips the rest, so a sibling
that does not fit the struct no longer hides the others; a write replaces one
provider's bytes, re-orders the new key through `jsnum.ObjectKeyOrder` when it is
an array index (as assigning it to the parsed object does), and re-indents the
document. A malformed file and a non-object top level still fail the write
(D282), the tolerant read still serves an empty store for them, and a legacy
`"models":null` is still repaired to `[]` on write (D271).

A read still answers from the typed view, so an entry carrying a member the
struct does not model decodes to that struct without the member, and an entry
whose `models` is not an array reads as no catalog; the byte the next write
stores is the file's own.

Test: `TestFileModelsStoreWritePreservesUntouchedEntries`,
`TestFileModelsStoreReadSkipsAnEntryItCannotType`.

### D589

**A crash record is rewritten from its own parsed bytes, and `notified` is read by truthiness.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/crash-log.ts`.
`readCrashLog` returns the parsed objects (filtered on `timestamp`/`message`
being strings), `takeUnnotifiedCrash` writes
`records.map((record) => (record.notified ? record : { ...record, notified: true }))`,
and `writeCrashLog` stringifies the array. Two consequences the port missed:

- Every member of every record survives the rewrite, including one the
  `CrashRecord` interface does not declare, and none is invented. Pier decoded
  into the typed struct and re-encoded it, so a record carrying `extra` lost it
  (dropping detail the bug report attaches) and a record carrying only
  `timestamp` and `message` came back with empty `version`, `kind`,
  `stack: null`, `sessionFile: null` and `cwd`.
- `!record.notified` is JavaScript truthiness, so `"yes"`, `1` and `{}` count as
  announced while `0` and `null` do not. Pier read the member as a boolean, so a
  crash with `notified: "yes"` or `notified: 1` was announced again on every
  start, and a crash with `notified: 0` was never shown. The announced record
  keeps its original value in the file, as the spread does.

`Date.parse` also accepts more than RFC 3339: a date-only form (UTC), a space in
place of `T` (local time), and engine extensions such as RFC 1123. A record with
one of those timestamps was skipped as unparseable, so its crash never showed.
`parseCrashTimestamp` tries those layouts.

`CrashRecord` keeps the record's canonical bytes in an unexported `raw` member,
`MarshalJSON` and the writer emit those bytes with the changed members applied,
and a record this process builds (no `raw`) is emitted from its fields as before.
`RecordCrash` appends such a record beside the parsed ones, so an existing
record with an unknown member keeps it across a new crash.

Test: `TestTakeUnnotifiedCrashKeepsEveryRecordMember`.

### D590

**`auth login` and `auth logout` parse their own flags, before the shared auth parser.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/main.ts`
`runAuthCommand` checks help, then handles `auth login` and `auth logout`, and
only after them calls `parseAuthCommand`. Those two commands ignore every flag
but their own (`auth-login.ts` `parseLoginRequest` accepts `--api-key` and
`--no-browser`; `auth-logout.ts` takes one provider) and print their own usage
line for anything else.

Pier put every subcommand through `parseAuthCommand`'s shared flag loop, so
`pi auth logout --json` failed with `--json is only supported by auth check` and
`pi auth login --min-expiry 1h` with `--min-expiry is only supported by
print-bearer-token`, instead of the usage line the reference prints. The loop ran
before the per-command parsers, so no later check could correct it.

`RunAuthCommandNamed` now routes `auth login` and `auth logout` right after the
help check, each with its own argument list (`--offline` still dropped, as
`main.ts` does), and the dead logout branch below is gone. `--json`,
`--credentials`, `--no-refresh` and `--min-expiry` still produce the same errors
for the credential commands, because those flags are only valid there.

Test: `TestAuthLoginAndLogoutParseTheirOwnFlags`.

### D591

**An MCP stdio server's absolute `cwd` is used as written.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/extensions/mcp/runtime.ts`
`createDefaultTransport` passes `resolve(cwd, expandHome(config.cwd ?? "."))` to
the stdio transport. Node's `path.resolve` discards its earlier segments once it
reaches an absolute one, so `cwd: "/srv/app"` runs the server in `/srv/app`
whatever the session directory is, and a `~/project` cwd runs in
`<home>/project`.

Pier built the same value with `filepath.Join(cwd, expandMcpHome(config.Cwd))`,
and `filepath.Join` never discards the first element: a server configured with
`"cwd": "/srv/app"` was spawned in `<session cwd>/srv/app`, which usually does not
exist, so the server failed to start with a spawn error naming a path the user
did not write. A `~/project` cwd had the same shape (`<session cwd>/<home>/project`).

`resolveMcpCwd` resolves the expanded config cwd through `ResolvePath`, which
returns an absolute input cleaned and resolves a relative one against the
session cwd. Relative cwds, `.` and an absent cwd are unchanged.

Test: `TestMcpDefaultTransportResolvesAnAbsoluteCwd`.

### D592

**MCP output is saved only when the caller supplies a saver.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/mcp/src/output-limit.ts`
`limitMcpContent` and `packages/mcp/src/model-content.ts` `blockToContent`. The
truncation notice reads `if (saveOutput)`, and a binary resource without a saver
returns `toLlmContent`'s `[binary resource <uri> (<mime>) omitted]`. Only
`convertMcpResult` defaults the saver, before it converts: `options.saveOutput ?? saveToTempFile`.

Pier defaulted inside both `LimitMcpContent` and `mcpBlockToContent`, so an
exported helper called without a saver wrote temp files the reference never
creates. `mcp/protocol/content.go`'s omission note was unreachable for the same
reason. The default now lives only in `ConvertMcpResult`, which passes the
resolved saver to both steps, matching the reference's call site.

The same function spreads `...(fullOutputPath ? { fullOutputPath } : {})`, so a
saver that succeeds with an empty path keeps the `[Full output:  (read it with
offset/limit)]` notice and records no location. Pier always set the member.
`LimitMcpContent` now leaves `fullOutputPath` nil for an empty path.

Tests: `TestLimitMcpContentWithoutASaverAddsNoNotice`,
`TestLimitMcpContentOmitsAnEmptySavedPath`,
`TestMcpBinaryResourceWithoutASaverIsOmitted`.

### D593

**A combined usage keeps the image output split.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/usage-totals.ts`
`combineUsage` sums `imageOutput` when either side reports it, the same
`first.x !== undefined || second.x !== undefined` rule it applies to
`cacheWrite1h` and `reasoning`.

Pier's `CombineUsage` summed those two splits and dropped `imageOutput`, so a
compaction summary's usage, a nested-call total, or an escalated turn lost the
image output tokens an image model reported. The count is a subset of `output`,
so the visible totals stayed right and only the split vanished, which is why the
existing tests did not see it. The field is carried through with the same
"either side reports it" rule.

Tests: `TestCombineUsageKeepsImageOutput`.

### D594

**A `*` tool pattern cannot span a line break.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/mcp-servers.ts`
`toolPatternRegExp` splits a `*`-pattern on the star, escapes each part and joins
them with `.*`, then anchors the result. A JavaScript `.` matches every character
except a line terminator — LF, CR, U+2028 and U+2029 — so `*` matches `a b` but
not `a\nb`. `createToolNameMatcher` (the `--tools`/`--exclude-tools` selection)
and `getMcpToolExposure` (`toolExposure` patterns) both match this way.

Pier had two matchers over the same pattern language, and both let the star span
a break. `ToolNameMatchesPattern` walked the segments with `strings.Index`, and
`mcpToolPatternRegexp` joined them with Go's `.*`, which has no such exclusion.
The two also could not agree with each other on a name containing a terminator.

An MCP server names its own tools in its `tools/list` reply, so a name such as
`run\nrm` reaches the matcher. With `"toolExposure": {"*": "direct"}` the port
exposed that tool where the reference leaves it at the server's exposure, and an
`--exclude-tools "*"` selection did not exclude it, so the excluded tool was
still declared to the model.

`mcpToolPatternRegexp` now spells the wildcard as `[^\n\r\x{2028}\x{2029}]*`, and
`ToolNameMatchesPattern` runs the same compiled form. Because that matcher is
consulted once per registered tool on every request, the compiled regexp is used
only when the name holds a terminator; without one the two are provably the same
and `greedyPatternMatch` keeps the previous cost. Measured over five entries and
four realistic names: 1.7 µs before, 0.9 µs after (matching stops at the first
hit), and 3,261 differential cases against the pinned `toolPatternRegExp` agree.

Tests: `TestToolNameMatchesPatternDoesNotLetAStarSpanALineBreak`,
`TestMcpToolExposurePatternCannotSpanALineBreak`, and the
`BenchmarkMatchesAnyToolPattern` note in the same file.

### D595

**A SigV4 canonical header value collapses JavaScript whitespace.**

Reference: pi v1.7.0 (`fb0fe823`) signs Bedrock through the AWS SDK, whose
`@smithy/signature-v4` canonicalizes each header value with
`value.trim().replace(/\s+/g, " ")`. A JavaScript `\s` (`jsnum.Whitespace`)
contains U+FEFF and does not contain U+0085 (NEL); Go's `strings.Fields` uses the
Unicode space set, which is the other way round, so pier's
`canonicalAWSHeaderValue` proved the wrong bytes for either character: a header
carrying a BOM kept it where the reference collapses it to a space, and one
carrying a NEL had it replaced where the reference keeps it.

Both make the signature differ from the one AWS recomputes, so a request with
such a header in `models.json` is rejected with `SignatureDoesNotMatch` while the
reference succeeds. The value now splits on `jsnum.Whitespace`.

Verified against `@smithy/signature-v4` from `./pi/node_modules`: 18 header-value
shapes (spaces, tab, VT, FF, NBSP, U+2000, U+3000, U+2028/U+2029, U+202F,
U+205F, U+200B, U+180E, BOM, NEL, empty and all-space) now sign byte-identically.

Tests: `TestCanonicalAWSHeaderValueUsesJavaScriptWhitespace`.

### D596

**A word-navigation segment counts as whitespace when any character in it is
whitespace.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/tui/src/word-navigation.ts` tests a
segment with `isWhitespaceChar` from `utils.ts`, which is `S.test(char)` where
`S` is the one-character class "contains a whitespace character". It is a
contains test, not an every-rune test: `Intl.Segmenter` groups a space with the
combining mark that follows it into one non-word segment, so `"one \u0301two"`
segments as `["one", " \u0301", "two"]` and the middle segment is whitespace
there.

Pier tested that segment with a local `isWhitespaceString` requiring every rune
to be whitespace, so `" \u0301"` counted as a word. Ctrl+Right from the end of
`one` stopped at the space instead of skipping to `two`, Ctrl+Left from inside
the mark stopped short instead of crossing the space, and the same run was
treated as punctuation rather than whitespace when adjacent to it. The exported
functions now use the shared `IsWhitespaceChar`, the predicate the editor's own
navigation already used, and the local helper is gone.

`Test:` `TestWordNavigationTreatsASegmentWithAnyWhitespaceAsWhitespace`.

### D597

**A provider reference is lowered with the full JavaScript case mapping.**

Reference: pi v1.7.0 (`fb0fe823`)
`packages/coding-agent/src/core/provider-matching.ts` normalizes the typed
reference with `providerRef.trim().toLowerCase()` and compares it against
`provider.id.toLowerCase()` and `provider.name.toLowerCase()`. JavaScript's
`toLowerCase` is the full Unicode case mapping, where Go's `strings.ToLower` is
the simple one, and the two differ on 1,488 code points.

`FindMatchingProviders` used `strings.ToLower` on both sides, so it disagreed
with the reference wherever a full mapping expands or picks a context-sensitive
form:

- `"ΑΣ"` lowers to `"ας"` (final sigma, U+03C2) there and `"ασ"` here, so
  `pi auth login ας` and `/login ας` found no provider while the reference
  opened the match, and `ασ` matched here where the reference found nothing.
- `"İstanbul"` lowers to `"i"` + U+0307 there and `"i"` here, the same mismatch
  both ways.

Both sides now go through `ai.JSLower`, the full-mapping helper D518 already
introduced for model resolution. `ai.JSLower` reproduces every one of the 1,488
mappings; `strings.ToLower` misses exactly one. The trim stays `ai.JSTrim`, whose
difference from `strings.TrimSpace` `TestFindMatchingProvidersTrimsLikeJavaScript`
already pins.

`Test:` `TestFindMatchingProvidersLowersLikeJavaScript`.

### D598

**A changelog link that cleans to a dot still keeps its trailing slash.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/coding-agent/src/utils/changelog.ts`
resolves a local link target with `path.posix.join` and `path.posix.normalize`.
Both keep a trailing slash the target ended with, even when the cleaned result is
the dot directory, and `resolveRepositoryPath` then accepts that result because
`"./"` is neither `"."` nor `".."`. So `normalizeChangelogLinks("[x](/./)")` is
`https://github.com/earendil-works/pi/tree/v1.2.3/./` there.

Pier used `path.Clean`, which drops the trailing slash and returns `"."`, and
`path.Join`, which cleans its result, so every such target was rejected as a
traversal and left exactly as written:

- `[x](/./)` and `[x](/a/../)` stayed a bare path instead of pointing at the
  repository root;
- `[x](../../)` and `[x](.././../)` did the same, because `path.Join` collapsed
  the `"./"` that `path.posix.join` produces.

An absolute target is now normalized without its leading slashes and keeps the
trailing slash only when what remains is non-empty and ends with one, which is
the rule `path.posix.normalize` follows (`"/./"` is `"./"`, while `"/"`,
`"/a/.."` and `""` are `"."` and stay rejected). A relative target is concatenated
with the base, cleaned once, and given its slash back when it ended with one.

Verified against `normalizeChangelogLinks` from the pinned `dist`: 33,849 link
targets (two seeded atom corpora plus every short combination of the
path-shaping atoms `/ . .. a a/ /. ./`, and a 20,000-case mixed corpus) now match
byte for byte. The committed `testdata/changelog-links/golden.json` regenerates
unchanged.

`Test:` `TestNormalizeChangelogLinksNormalizesADotslashTarget`.

### D599

**A tool prompt snippet and its guidelines are normalized before they reach the
prompt.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/coding-agent/src/core/agent-session.ts`
builds the tool prompt maps through `_normalizePromptSnippet` and
`_normalizePromptGuidelines`. The first collapses a snippet with
`replace(/[\r\n]+/g, " ").replace(/\s+/g, " ").trim()` and drops it when nothing
is left; the second trims each guideline, drops the empty ones and keeps the
first occurrence.

Pier's `toolPromptContributions` copied both through raw. A tool definition whose
`PromptSnippet` held a newline therefore broke the `<tools>` list: the renderer
writes `- <name>: <snippet>`, so the second line arrived unbulleted and read as a
stray paragraph. Padded or duplicated guidelines reached `<rules>` unchanged
too; the renderer's own `buildRules` happens to trim and dedupe those, so that
half was only latent, but the snippet half was visible. Built-in snippets are
single-line today, so this only showed for a registry tool whose definition
carries a multi-line snippet, which is what the test builds.

Both maps now pass through the same normalization, using `ai.JSTrim` and
`ai.JSSplitWhitespace` so the whitespace class is JavaScript's `\s` (which holds
U+FEFF and excludes U+0085) rather than Go's Unicode space set.

Verified against the reference's two normalizers: 4,012 snippet shapes and 2,009
guideline lists over `\r`, `\n`, `\r\n`, tab, NBSP, U+3000, U+2003, U+2028,
U+2029, U+0085, U+FEFF, ZWSP and astral text, all byte-identical.

`Test:` `TestToolPromptContributionsNormalizeLikeTheReference`.

### D600

**A synthetic resource path is merged verbatim.**

Reference: pi v1.7.0 (`fb0fe823`) resolves resource paths through
`resource-loader.ts` `mergePaths`, which calls `resolveResourcePath` and keys the
result with `getResourcePathKey`. Both consult `source-info.ts` `isSyntheticPath`,
which is true only for a path starting with `builtin:` or `<`; such a path is
returned uninterpolated and appears in the merged list in its own spelling, while
every other string, including `npm:`, `git:`, `https:` and `file:`, is resolved
against the cwd and keyed by its canonical filesystem path.

Pier's `MergeResourcePaths` decided with `IsLocalPath` instead. That helper is
right for its own callers (`resolveCliPaths` in `main.ts`), where a package
source must stay unresolved, but its prefix list is not `isSyntheticPath`'s: it
excludes `builtin:` from the local set while `isSyntheticPath` includes it, and
it has no notion of the `<...>` form at all. A `builtin:` or `<sdk:name>` resource
path therefore came back resolved against the cwd (`/work/builtin:skills`,
`/work/<sdk:tool>`) rather than as the identity the loader registered it under,
and two spellings of the same synthetic path could be deduplicated against a
real file path.

`IsSyntheticResourcePath` now mirrors `isSyntheticPath` and the merge uses it;
`IsLocalPath` is untouched for the CLI path it was written for.

Verified against the pin's `resolvePath`, `isSyntheticPath` and
`getResourcePathKey`: 3,000 merge inputs over 22 path shapes (`builtin:`,
`<x>`, `<sdk:tool>`, `npm:`, `git:`, `https:`, `file:`, `~`, relative, absolute,
`..` traversal, doubled slashes, non-ASCII, a Windows path) now all match, from
2,127 mismatches before the change.

`Test:` `TestMergeResourcePathsKeepsSyntheticPathsVerbatim`.

### D601

**A settings number past the int64 range is refused, not wrapped.**

Reference: pi v1.7.0 (`fb0fe823`) `core/settings-manager.ts` declares
`editorPaddingX`, `terminal.imageWidthCells` and `autocompleteMaxVisible` as
TypeBox `Type.Number`, so a stored `9223372036854775807` reaches the getter as
the nearest double, `9223372036854776000`, and the setters clamp. Pier stores the
three in `int` fields and D546 lets them floor a fractional value instead of
dropping the member.

`floorSettingsNumber` guarded the conversion with
`floored > float64(math.MaxInt64)`. `float64(math.MaxInt64)` rounds UP to 2^63, so
a floored value of exactly 2^63 passed the guard and `int64(2^63)` wrapped to
`MinInt64`. A hand-edited `"editorPaddingX": 9223372036854775807` therefore
stored -9223372036854775808 rather than being refused the way `1e19` already was.
`editorPaddingX` is the only member of D546's three that reaches this path for
that input: the other two are `*int` fields, where the strict decoder accepts any
int64 exactly and only a literal 2^63 reaches the floor path. The downstream
clamps hid the wrapped value from the editor, but the stored value was wrong and
the settings selector would display it.

The upper bound is now 9223372036854774784 (2^63 - 1024), the largest `float64`
strictly below 2^63; the lower bound stays exact because -2^63 is representable.
A value outside that range falls back to the strict decoder, which rejects the
member as before.

Verified against the reference's `JSON.parse` plus `Math.floor` over 4,028
stored numbers: every boundary around 2^63 (2^63, 2^63 - 1024, 2^63 - 256, -2^63,
-2^63 - 1024), a fractional set, powers of ten up to 1e300, and 4,000 seeded
magnitudes. A value the double can hold floors to the same integer; a value past
the int64 range is now refused: 3 mismatches before the change, 0 after.
`-9223372036854775809` parses to exactly -2^63 as a double, so it stays accepted,
as the reference accepts it.

`Test:` `TestToleratedNumberMembersRefuseAValueOutsideTheIntRange`.

### D602

**CLI diagnostic color follows the supports-color chalk actually vendors.**

Reference: pi v1.7.0 (`fb0fe823`) is pinned to `chalk` 6.0.0, which imports its
own `node_modules/chalk/source/vendor/supports-color/index.js` and never consults
the standalone `supports-color` package that also sits in `node_modules`. The two
disagree on two rules, and `coding/clicolor.go` ported the standalone one:

- A numeric `FORCE_COLOR` names an EXACT level and answers before every detection
  branch (`forceColor !== undefined && hasNumericForceColor()`), so
  `FORCE_COLOR=3 TEAMCITY_VERSION=8.0.0` colors. The standalone package treats the
  number as a floor and keeps detecting, so pier returned plain text.
- `FORCE_COLOR` must be entirely digits (`/^\d+$/`) to count. `FORCE_COLOR=2abc`
  is ignored there, where the standalone package parses its leading digits and
  treats it as 2, so pier colored a redirected output the reference left plain.

The `--color=16m`, `--color=full`, `--color=truecolor` and `--color=256` argv
flags are a third rule with the same shape: the vendored `sniffFlags` block
answers them before Azure DevOps and the terminal check, while the port folded
them into the on/off flag level where a later detection branch could still win.

`resolveForceColorLevel` now reports whether `FORCE_COLOR` was all digits and
whether a level flag was passed, and `ResolveCLIColors` answers both before
detection. The all-digits scan also replaces the old "parse the leading digits"
loop, which was quadratic in the length of a malformed value.

The committed `coding/testdata/clicolor/golden.json` was generated from the
standalone package through `require.resolve("supports-color")`, so it pinned the
wrong answers for eleven cases (`FORCE_COLOR=2abc`, and the numeric levels 3, 9,
`99999999999999999999`, `9223372036854775808` on the win32 branch).
`generate.mjs` now resolves the vendored module and the fixture regenerates
byte-identically.

Verified against the vendored module itself: 36,000 environments over argv sets,
TTY states and the linux/win32/darwin branches, 1,020 mismatches before the change
and 0 after. The earlier `TestResolveCLIColorsMatchesTheReference` golden passes
against the corrected fixture.

`Test:` `TestResolveCLIColorsHonoursTheVendoredSupportsColor`.

### D603

**Terminal capability keywords are matched after the full JavaScript case mapping.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/tui/src/terminal-image.ts`
`detectCapabilitiesFromEnvironment` lowercases each variable with
`process.env.TERM_PROGRAM?.toLowerCase() || ""` and compares the result against
ASCII keywords (`"ghostty"`, `"iterm.app"`, `"jetbrains-jediterm"`, the `"tmux"`/
`"screen"`/`"alacritty"` prefixes). `detectCapabilities` does the same for
`PI_IMAGE_PROTOCOL`. `coding/terminalcaps.go` used `strings.ToLower`, which is the
simple one-to-one mapping.

The two differ on exactly one code point: U+0130 (capital I with dot above) lowers
to `i` U+0307 (combining dot) in JavaScript and to plain `i` in Go, out of 1,488
mappings where the two disagree at all. So upstream never matches
`TERM_PROGRAM=\u0130TERM.APP` against `iterm.app`, because the lowered string is
`i\u0307term.app`, while the port folded it to `iterm.app` and switched on the
iTerm2 image protocol, truecolor and hyperlinks for a terminal that is not iTerm.
The same fold reached `TERMINAL_EMULATOR=JETBRA\u0130NS-JEDITERM`. Upstream
accepts the already-decomposed `i\u0307term.app` (it is the lowered form), so this
is not a reject-the-weird-input rule but a different answer for the same input.

The port now uses `ai.JSLower`, the shared full-mapping helper added for the same
class in D597, for all four variables and for `PI_IMAGE_PROTOCOL`.

Verified against the pinned TypeScript run directly: 40,025 cases over seeded
combinations of the 18 variables this decision reads, both TTY-independent
branches and the linux/win32 platform split, plus a sweep that puts the dotted I
in each of the five variables. 1 mismatch before the change (the
`\u0130TERM.APP` case, which the reference leaves at the unknown-terminal default),
0 after.

`Test:` `TestDetectTerminalCapabilities`.

### D604

**A pattern of only negation marks matches a value whose segments are all empty.**

Reference: pi v1.7.0 (`fb0fe823`) `node_modules/minimatch` v11.0.3. `Minimatch#make`
sets its `this.empty` flag only when the pattern is falsy BEFORE negation is
stripped (`if (!pattern) { this.empty = true; return }`), and `#match` answers a
flagged instance with `f === ''`. `parseNegate` then strips the leading `!` marks,
so `"!"` reaches `parse("")`, and `parse`'s empty-pattern shortcut returns `''`
rather than the `GLOBSTAR`/`Matcher` a real row would hold.

That empty row is matched by basename against the value's parts, so it matches
when every part is empty: `"/"` splits to no parts and `""` splits to one empty
part, which is why `!!` matches both. Only a pattern that was literally `""`
takes the whole-string shortcut, so `""` matches just `""` while `"!!"` matches
`"/"` too.

`coding/glob.go` short-circuited an empty body to `value == ""` in every case, so
`"!"` matched `"/"` (the reference leaves it unmatched, and `"!!"` therefore
matched `"/"` while the reference matches it) and `"!!"` failed on `"/"`.

`MatchGlob` now separates the two cases: a body emptied by `!` marks keeps the
empty row, which matches when every value segment is empty, while the literal `""`
pattern keeps the whole-string comparison.

Found by a differential over 120,132 pattern/value/nocase triples seeded from the
syntax the port claims to support plus an exhaustive small cross product: 2
mismatches before the change, 0 after. The other 75 were all POSIX character
classes (`[[:alpha:]]`), which the `MatchGlob` doc comment already declares
unimplemented and which model ids never use. Excluding those, 113,276 cases agree.

`Test:` `TestMatchGlobBareNegationMatchesEmptySegments`.

### D605

**A Windows `find` path pattern is matched with minimatch instead of fd's
`--full-path`.**

Reference: pi v1.7.0 (`fb0fe823`) `core/tools/find.ts`, added by upstream
`463b8f893` (#11972). fd before 10.5.1 never matches `--full-path` globs on
Windows, and the workarounds for that break on 10.5.1 itself
(sharkdp/fd#2067). pi cannot pin an fd version: it uses whatever is on `PATH` or
in the agent's `bin` directory and downloads the latest release only when none
exists. So on Windows a path pattern (one containing `/` after the backslash
normalization) takes a separate branch: fd is told to list every entry with
`-- "" <searchPath>`, and each result is matched by minimatch with
`{ dot: true, noext: true, nocase: <smart case> }` against the path relative to
the search root, or against the absolute line for an absolute pattern. A trailing
`/**` becomes `/**/*` because minimatch's `src/**` also matches `src` itself and
fd's does not.

`coding/tools_search.go` instead carried an invented rewrite: every `/` in the
pattern became the class `[/\\]` and the pattern was still passed with
`--full-path`. That class appears nowhere in the reference, and the glob it built
is exactly the `--full-path` form the reference says no fd version matches on
Windows, so `find` with a path pattern returned nothing there. A basename pattern
(no `/`) was already correct on both: fd matches basenames on every version, so
no matcher is built.

The port now builds the same branch: `findWindowsPathMatcher` returns the
minimatch pattern and whether to match the relativized result or the absolute
line; the tool then lists every entry, with no `--glob` or `--max-results`, and
filters. `MatchGlob`
gained a `dot` option (`MatchGlobDot`) threaded through the segment matcher, the
globstar, and the extglob simulation, because minimatch's `dot: true` lets `*`,
`?`, a class and a globstar all reach a leading dot. `MatchGlob` keeps
`dot: false`, so model-scope resolution is unchanged.

Verified against the pinned `minimatch` 11.0.3: 494 pattern/value/nocase triples
agree with `dot: false` (the existing behavior, unchanged) and 800 agree with
`dot: true` (the new path), covering dotfiles, dot directories under a globstar,
trailing `/**`, brace groups and smart case. The only divergence, `+(a|b)` being
treated as an extglob where the reference passes `noext: true`, is pre-existing in
`MatchGlob` and affects both modes equally; it is not reachable from a find
pattern in practice and is not part of this change.

`Test:` `TestFindWindowsPathPatternUsesTheMatcher`.

### D606

**`ls` builds its collation keys once per name, not once per comparison.**

Reference: pi v1.7.0 (`fb0fe823`) `core/tools/ls.ts` sorts with
`entries.sort((a, b) => a.toLowerCase().localeCompare(b.toLowerCase()))`. A
comparator sort evaluates that expression O(n log n) times.

`sortCaseInsensitive` in `coding/tools_fs.go` reproduced the comparator
literally, recomputing `ai.JSLower` for both arguments inside every comparison.
It now lowers each name once and sorts an index permutation against those keys,
which is the same approach D257 already uses for the tui path suggestions. The
observable order is unchanged: the sort is still stable on the lowered keys, so
names whose keys compare equal keep the directory listing's order, which is the
only thing that decides case-only ties.

Measured on this machine (Intel N150), 500 names, `-benchtime 50x`:

| | ns/op | B/op | allocs/op |
|---|---|---|---|
| recompute in comparator | 3,910,205 | 1,775,596 | 24,481 |
| keys once per name | 2,964,421 | 1,608,273 | 12,746 |

500 is `ls`'s default entry limit, so that is the realistic worst case; at n=50
the change is 220 us to 190 us. This is not a hot path (`ls` runs when the model
calls it), but the measurement is reproducible and the diff is small.

`TestSortCaseInsensitiveMatchesNodeLocaleCompare` pins the order against the
reference's own output for 24 names and pins the stability of case-only ties.
It passes before and after the change on purpose: the change is a performance
one, and the test exists so a future comparator edit cannot silently alter the
order.

`Test:` `TestSortCaseInsensitiveMatchesNodeLocaleCompare`.

### D607

**A `/loop` interval whose duration does not fit is not an interval.**

No upstream counterpart: `/loop` is pier-only (D571).

`parseLoopInterval` and `parseEveryClause` read a decimal count and a unit, then
multiplied them as `time.Duration(value) * time.Hour` and so on. Go's int64
multiplication wraps silently, so a count near or past the limit produced a
duration unrelated to the one typed. `999999999999h` became 2,003,763 hours
instead of 114 million, and `2000000d` became 1,883,139 hours; both stayed
positive, so `/loop start` armed a loop that fired far sooner than asked and
`/loop status` reported the wrapped schedule (`Every 7213547538 seconds`).
`10000000d` and `2562048h` wrapped negative, which `Add` then rejected through
its sub-minute check, so the whole prompt was silently not a schedule.

`checkedDuration` multiplies only after confirming the count fits
(`int64(value) > math.MaxInt64/scale`), and returns false otherwise. Both parsers
share it. An interval that does not fit is now treated exactly like any other
unrecognised token: `ParseLoopInput` finds no interval and the input becomes the
whole prompt. The boundary is exact per unit, verified by probe: 9,223,372,036s,
153,722,867m, 2,562,047h and 106,751d are accepted without wrapping, and one more
of each is refused.

`Test:` `TestParseLoopIntervalRejectsADurationThatOverflows`.

### D608

**A clipboard `file://` line is read with the package's `fileURLToPath` port.**

The reference has no counterpart: `core/.../clipboard-image.ts` reads images, and
the file-path paste (`ReadClipboardFilePathsContext`, reachable from the tui
renderer) is pier-only. So there is no upstream rule to match, and the rule comes
from what the rest of pier already does with a `file://` URL.

`parseURIList` reimplemented the conversion with `net/url.Parse` instead of the
`filePathFromURL` helper the package already owns, and the two disagree:

- `file://host/tmp/a.png` names a remote host. Node's `fileURLToPath` refuses a
  non-local host and `filePathFromURL` returns an error for it. `url.Parse`
  accepted the URL and the host was dropped, so pasting a path from a remote
  machine silently resolved to a *different* local file.
- `file:///tmp/a%2Fb.png` percent-encodes a separator. Node refuses an encoded
  slash (`File URL path must not include encoded / characters`). `url.Parse`
  decoded it, so one filename became two path segments.
- A raw tab is stripped by WHATWG URL preprocessing, so `file:///tmp/a<TAB>b.png`
  names `/tmp/ab.png` and must be kept. `url.Parse` errored and the whole entry
  was dropped.

`parseURIList` now calls `filePathFromURL` and skips only the entries that helper
rejects, so a bad entry no longer takes its neighbours with it. Non-`file://` lines
still pass through unchanged, and `#` comments are still skipped.

`Test:` `TestParseURIListUsesThePackageFileURLRules`.

### D609

**`pier update` takes no arguments, and says so instead of updating.**

The reference has no counterpart: upstream `<app> update` runs a package manager
(D174), and its arguments are that package manager's, so there is no upstream
argument grammar to match. Pier's updater has one form, `pier update`, and the
command used to ignore every extra argument: `pier update --check`, `pier update
-n` and `pier update junk` all ran a full update and replaced the running binary.

That is the wrong failure for a destructive operation. Updating is irreversible
once the rename lands, and `--check` or `-n` is exactly what a user types when
they mean to look first. Every other pier subcommand already rejects what it does
not take: `auth` rejects an unknown subcommand and a flag that the subcommand does
not support, and `auth login` rejects a second positional. `pier update` now does
the same for any second argument that is not its help flag, reporting
`Error: pier update takes no arguments` and exiting 1 without touching the
network or the target. `--help`, `-h` and `help` still print the usage and change
nothing.

`Test:` `TestRunUpdateCommandParsing`.

### D610

**A Mistral cached-token key that is present but not a number ends the lookup.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/ai/src/api/mistral-conversations.ts` `getMistralCachedPromptTokens`.
The six usage keys are chained with `??`:

```ts
rawUsage.promptTokensDetails?.cachedTokens ??
  rawUsage.prompt_tokens_details?.cached_tokens ??
  ... ??
  0;
```

`??` skips only `null` and `undefined`. A key that *is* present with any other
value (a numeric string `"9"`, a bool, an array, an empty string) ends the chain
with that value, and the next line's `typeof rawCachedTokens === "number"` then
rejects it, so the result is 0. The port tested each key with a `float64`
assertion and treated a failure as "keep looking", so a non-number in
`promptTokensDetails.cachedTokens` made it read `prompt_tokens_details.cached_tokens`
instead and report that count. That is a wrong `cacheRead`, and a wrong `input`,
since the reference sets `input = max(0, promptTokens - cachedPromptTokens)`.

Same class of mistake as reading a JSON key by type instead of by presence: the
port now walks the keys in order, stops at the first present non-null value the
way `??` does, and only then applies the number test. A `null` container, a
`null` leaf, and an absent key all fall through unchanged, and a `0` stops the
chain because `0 ?? next` is `0`. The clamp (`min(promptTokens, max(0, value))`)
and the D333 out-of-range handling are unchanged.

`Test:` `TestMistralCachedTokensStopAtANonNumberKey`.

### D611

**The `uri` format tests the RFC 3986 grammar, not a character check.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/schema/src/formats/typebox/uri.ts` `IsUri` tests the whole value
against one anchored RFC 3986 regex: a scheme (`[a-z][a-z0-9+\-.]*:`) followed by
the uri-reference body, in one piece. The port used `validURIText`, a per-byte
character check, plus `url.Parse` for the scheme, which is not the same language.
Four inputs came out wrong:

- `http://example.com/a"b` was accepted; a quote is not in the path character
  set.
- `http://example.com/[` and `http://example.com/]` were accepted; a bare square
  bracket only appears around an IP literal in the authority.
- `http://[v1.foo]/x` was rejected; the grammar allows an IPvFuture host
  (`v<hex>.<chars>`), which `url.Parse` does not accept.

The two false accepts matter more than the false reject: a tool argument that the
reference rejects was accepted, so a schema with `"format": "uri"` was weaker than
upstream's. `uri` now uses `piURIRE`, the reference regex transliterated the same
way `piURIReferenceRE` already was (`\d` becomes `[0-9]` outside a character class
and `0-9` inside one). `iri` keeps `validURIText(value, true)` and `url` keeps
`absoluteURL`, because the reference formats differ there deliberately: `iri`
admits a `"` in the path and non-ASCII text, and `url` follows WHATWG rather than
RFC 3986.

`Test:` `TestPiFormatValidURIUsesTheRFC3986Grammar`.

### D612

**A `contains: ["self"]` mode is the enclosing mode, and a lookahead `end` does not consume.**

Reference: pi v1.7.0 (`fb0fe823`), highlight.js 10.7.3
`lib/languages/latex.js` and `lib/languages/maxima.js`. Both build the enclosing
mode with the string reference `contains: ["self"]`, which highlight.js resolves
to the mode being defined. The port's converter emitted a `Match` for it reading
`function match() { [native code] }` — the text of a JavaScript function coerced
to a regex — which can never match. Latex uses it 29 times (one source occurrence
inside `VERBATIM_DELIMITED_BRACES`, expanded by four factory calls) and maxima
once, for its nested block comment. It is now the `Self` sentinel like every
other `self` in the port.

The effect was a lost nesting level. `\mintinline{go}{a{b{c}d}}` closed its
string at the first nested `{`, and `/* a /* b */ c */` closed its comment at the
inner `*/`:

- `\mintinline{go}{a{b{c}d}}` gave
  `<span class="hljs-string">a{b{c}d</span>` instead of
  `<span class="hljs-string">a{b{c}d}</span>`.
- `\url{a{b{c}d}}` did the same to its `link` span.
- `/* a /* b */ c */` gave one flat comment instead of three nested spans.

Latex has a second mistranslation of the same kind. `VERBATIM_DELIMITED_ENV`
ends on the zero-width lookahead `end: '(?=\\end\\{' + envname + '\\})'`, so
the string closes *before* `\\end` and the outer mode then colors `\\end` as a
keyword. The port matched the terminator with `ExcludeEnd`, which closes the mode
*after* it, so the terminator had already been consumed and `\\end` stayed plain
text. The end now uses `ReturnEnd`, the same translation used for python's
`(?=#)|$`: the mode closes before the match and the scanner resumes there. All 11
verbatim environments (`verbatim`, `Verbatim`, `BVerbatim`, `LVerbatim`, their `*`
forms, `filecontents`, and `minted`) carried the same mistake.

Verified against the reference on 934 inputs: 69 hand-written, 800 random token
sequences, and the 65 brace-nesting cases, for both languages, with zero
mismatches. The 192 checked-in goldens regenerate byte for byte, so the fix only
reaches inputs the goldens did not cover.

`Test:` `TestLanguageParityRegressions`.

### D613

**A header named in several case spellings resolves in a fixed order, not map order.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/api/anthropic-messages.ts`
`getBetaFeatures` walks `[model.headers, options.headers]` with
`Object.entries` and keeps the last `anthropic-beta` it sees. A JSON object keeps
document order, so two spellings in one object have a defined winner: the later
one. The port decodes headers into a Go map, which drops that order, and iterated
the map directly. The same config therefore returned different beta sets on
different runs: with `{"anthropic-beta":"a","Anthropic-Beta":"b"}` the answer was
`[a]` on some runs and `[b]` on others, and a `null` sibling sometimes suppressed
the betas and sometimes did not. `MergeHeaders` had the same flaw one level down:
merging an override that carried two spellings left a different survivor each
run.

Go cannot recover document order from a map, so the port now applies its own
fixed rule and both places use it. In `GetBetaFeatures` the spellings are visited
in ascending byte order with the exact lower-case `anthropic-beta` moved last, so
the canonical spelling wins when a caller wrote both; in `MergeHeaders` the keys
are visited in ascending byte order, which is enough for one stable survivor.
Either way the reply no longer depends on map iteration, which is the property
that matters: a beta set or a credential header must not flap between two runs of
the same request.

This only changes input that names one header several ways. A single spelling,
the ordinary case, resolves exactly as before, and a differently-cased spelling
on its own still applies.

`Test:` `TestGetBetaFeaturesResolvesAFoldedHeaderDeterministically`,
`TestMergeHeadersIsDeterministicAcrossCaseSpellings`.

### D614

**An escape timeout outside the timer's range clamps before it is converted to an integer.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/tui/src/terminal.ts`
`resolveEscapeTimeoutMs` returns `Number(env.PI_TUI_ESC_TIMEOUT)` unchanged, and
that value goes to `setTimeout`. Node rejects a delay outside 1..2^31-1 ms by
clamping it to 1 ms (`TimeoutOverflowWarning: ... does not fit into a 32-bit
signed integer. Timeout duration was set to 1.`), so a fractional delay fires at
~1 ms and a huge one fires at ~1 ms.

The port's `ResolveEscapeTimeoutMs` returns an `int`, and converted the float
before any clamp, which broke two inputs. `PI_TUI_ESC_TIMEOUT=0.5` truncated to
`0`, and the buffer reads a zero `EscapeTimeout` as "not configured", so it fell
back to the 10 ms default; Node fires at ~1 ms. A value past int64 wrapped to a
negative number. The range check now runs on the float, so both land on 1 ms like
Node, and the largest delay the timer honours (`2147483647`) is still honoured
exactly while `2147483648` clamps to 1.

The large-value half was invisible before the fix: the wrapped negative reached
`jsnum.TimeoutDuration`, whose own range check turned it back into 1 ms, so only
the sub-millisecond case changed user-visible behaviour. It is fixed anyway so
the returned value is meaningful rather than a wrapped integer.

A value both engines can represent and that the timer honours, which is every
ordinary setting, resolves exactly as before; `10.5` still reports `10` because
the signature is an integer.

`Test:` `TestResolveEscapeTimeoutMsClampsLikeSetTimeout`.

### D615

**Input listeners are dispatched from a snapshot, so one may unsubscribe itself.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/tui/src/tui.ts` `handleInput`
iterates `for (const listener of this.inputListeners)` over a live `Set`. Node's
`Set` iterator steps to the next entry after the one it is visiting, so a
listener that calls its own unsubscribe during dispatch does not disturb the
others; the reference yields every listener once (`A B C`).

The port ranged the live `[]TuiInputListener` directly, and
`RemoveInputListener` removes in place with
`append(t.inputListeners[:i], t.inputListeners[i+1:]...)`. That shifts every
later listener down one index while the loop still advances, so a
self-unsubscribing listener skipped the next one and called a later one twice:
`A C C`. The comment above that loop already claimed listeners run "from a
snapshot", so the copy was intended and never written.

Extension terminal input handlers are the reachable case: they are user code
(`AddExtensionTerminalInputListener`) and can unsubscribe from inside a handler.

Dispatch copies into a stack array, growing to the heap only past eight
listeners. Copying into a fresh slice on every call was correct but cost an
allocation per keystroke (47 ns -> 78 ns, 0 -> 1 alloc); the stack array keeps
it at 53 ns and 0 allocs, about 5 ns over the unsnapshotted version. A listener
that re-enters `HandleTerminalInput` gets its own copy, because the array is
per-call rather than a shared scratch buffer.

`Test:` `TestRendererInputDispatchSurvivesSelfRemoval`.

### D616

**A branched session recomputes whether it has a conversation.**

Reference: pi v1.7.0 (`fb0fe823`), `core/session-manager.ts`
`createBranchedSession` ends with `if (this._hasConversation()) this._rewriteFile();
else this.flushed = false;`, and `_hasConversation()` is a fresh
`fileEntries.some(...)` scan with no memo, so it always describes the list that
was just installed.

The port memoizes that answer in `hasConversationCached`, refreshed only when
`hasConversationKnown` is cleared. `NewSession` and `loadEntries` clear it;
`CreateBranchedSession` replaced `fileEntries` without clearing it. A source
session that had already answered `true` therefore reported `true` for a branch
whose retained path holds no message, and `hasConversation()` is what decides
whether to write. The branch got a file on disk that a later append would not
have created: measured with `ResetLeaf` and a custom entry, the branch wrote a
350-byte file where the reference leaves none and sets `flushed = false`.

The repopulated entry list now clears the memo before the write decision runs.
The stale answer was only reachable through a detached root (`ResetLeaf`
followed by an append), because every ordinary append chains under the current
leaf and so keeps the source's conversation on the retained path; that is the
arrangement the test builds, and it is also what the session tree's second root
produces after a fork.

`Test:` `TestCreateBranchedSessionRecomputesWhetherItHasAConversation`.

### D617

**A mapped thinking effort is used whenever it is a string, the empty string included.**

Reference: pi v1.7.0 (`fb0fe823`), `api/anthropic-messages.ts`
`mapThinkingLevelToEffort` and `api/bedrock-converse-stream.ts`
`mapThinkingLevelToEffort` both read

```ts
const mapped = level ? model.thinkingLevelMap?.[level] : undefined;
if (typeof mapped === "string") return mapped;
```

`typeof "" === "string"`, so a mapping to the empty string is returned as-is and
the level's default never runs.

The port required a non-empty value (`mapped != nil && *mapped != ""`) at both
sites and fell through to the default. A `models.json` model with
`"thinkingLevelMap": {"high": ""}` therefore sent `"effort": "high"` to Anthropic
and to Bedrock where the reference sends `"effort": ""`. The map is user-editable
through `models.json`, so the empty string is reachable; nothing in the generated
catalog uses one, which is why this never showed in a golden.

A nil entry still means "not mapped" and keeps the level default, which is the
reference's `undefined` case. The neighbouring Bedrock OpenAI reasoning path
already read the value without the emptiness test and was correct.

`Test:` `TestBedrockEmptyMappedEffortMatchesReference`. The Anthropic half is
pinned by `TestMapThinkingLevelToEffort`, which already asserted the wrong
fallback (added without a D-row) and is corrected rather than added.

### D618

**A tree row renders a non-string tool argument the way `String()` does.**

Reference: pi v1.7.0 (`fb0fe823`),
`modes/interactive/components/tree-selector.ts` `formatToolCall` builds every
field from the raw argument object with `String(args.path || args.file_path ||
"")`, `String(args.command || "")`, `String(args.pattern || "")` and
`String(args.path || ".")`. `||` takes the right operand for any falsy value
(`""`, `0`, `false`, `null`), and `String()` then coerces whatever survived: a
number to its digits, an array to its items joined by commas, and an object to
`[object Object]`.

The port asserted a string and printed an empty field otherwise, so a mistyped
argument made the row read `[read: ]` or `[ls: .]` where the reference reads
`[read: a,b]` and `[ls: 0]`. `ToolCall.Arguments` is the model's own JSON and the
tree renders it without executing the tool, so a value of the wrong type reaches
this code; a differential of 252 name/argument pairs disagreed on 40 of them
before the fix and on none after.

The row now goes through `jsOr`, which applies the existing `jsTruthy` to both
candidates and then `ai.JSValueToString`, the package's `String()` port. The
custom-tool default branch keeps one difference that is not addressable here:
`JSON.stringify(args)` sees a Go map whose member order was lost when the
arguments were decoded, so the truncated preview lists keys alphabetically
where the reference keeps the model's order. That is the same map-order
limitation D-row coverage records for map-backed options; the row is display
text and the order is cosmetic.

`Test:` `TestTreeToolLabelTruncatesBashCommandByUTF16Units`, whose table now
covers the coercion and the `||` fallback.

### D619

**The model runtime's error text lists providers in composition order, and in a fixed order otherwise.**

Reference: pi v1.7.0 (`fb0fe823`), `core/model-runtime.ts` `getError` joins
`this.compositionErrors`, a `Map` that `rebuildProviders` fills by walking
`providerIds()` and that `composeProvider` keeps with `delete` followed by `set`.
A `Map` preserves insertion order, so the same failures always print in the same
order, and that order is the one the providers were composed in.

The port joined a Go map, whose iteration order is randomised. Two providers with
a bad `models.json` overlay produced one of three orderings over 30 fresh
runtimes, and the interactive selector stores `GetError()` as its error message,
so a refresh that found the same two problems could change the text the user
reads. `rebuildProviders` now records the order it composed in and `GetError`
walks that order; a provider whose error was recorded outside a rebuild
(`recomposeProvider` on its own) has no position, so those follow in sorted order
rather than being dropped or duplicated.

This is the same situation D613 records for case-folded headers: a Go map cannot
carry the JavaScript insertion order, so the port states its own rule instead of
claiming parity. The rule agrees with the reference for every path that goes
through a rebuild, which is where composition errors come from.

`Test:` `TestModelRuntimeGetErrorListsProvidersDeterministically`.

### D620

**A text signature's `v` is any JSON number equal to 1, and an empty string id is an id.**

Reference: pi v1.7.0 (`fb0fe823`), `api/openai-responses-shared.ts`
`parseTextSignature`:

```ts
const parsed = JSON.parse(signature) as Partial<TextSignatureV1>;
if (parsed.v === 1 && typeof parsed.id === "string") { ... }
```

JSON has one number type, so `"v": 1.0` and `"v": 1e0` both satisfy `v === 1`,
and `typeof "" === "string"`, so `"id": ""` parses to an empty id instead of
falling back to the whole signature string.

The port decoded `v` into an `int`, which rejects `1.0`, and also required the
id to be non-empty. Both made a valid payload fall through to the legacy branch,
where the signature itself becomes the message id. That id reaches the wire: a
replayed assistant message whose signature was `{"v":1.0,"id":"abc"}` was sent
with `"id": "{\"v\":1.0,\"id\":\"abc\"}"` instead of `"abc"`, which is neither
the id the provider issued nor under the 64-character limit OpenAI requires.
Measured through `ConvertResponsesMessages` before and after the change.

The empty-id half is invisible end to end, because the replay site already reads
`parsedSignature?.id` and falls back to `msg_pi_<n>` when it is empty, exactly as
the reference does. It is fixed anyway so the exported `ParseTextSignature`
returns what the reference's parser returns rather than a different value that
happens to be discarded.

`v` is now read as a decoded JSON value and compared with `jsonNumberIs`, which
accepts `1`, `1.0` and `1e0` and rejects `"1"`, `true` and `null`.

`Test:` `TestParseTextSignatureMatchesUpstream`.

### D621

**A reasoning detail is checked by JavaScript shape, not by what a Go decode accepts.**

Reference: pi v1.7.0 (`fb0fe823`), `api/openai-completions-reasoning.ts`
`isOpenAIReasoningDetail`. The payload field is
`typeof detail.text === "string"` (the same for `summary` and `data`), the
signature is `undefined || null || typeof === "string"`, and the shared fields are

```ts
(candidate.id === undefined || candidate.id === null || typeof candidate.id === "string") &&
(candidate.format === undefined || typeof candidate.format === "string") &&
(candidate.index === undefined || typeof candidate.index === "number")
```

`typeof null` is `"object"`, so a null payload is rejected, as is a null
`format` or `index`; a null `id` and a null `signature` are accepted.

The port decoded each field into a Go value and used the decode error as the
validity test. `json.Unmarshal(null, &s)` succeeds and leaves `""`, and `null`
into a `float64` leaves `0`, so every one of those keys passed: a detail with a
null payload entered the reasoning list and then merged into the previous entry
as an empty fragment, and a null `format` or `index` accepted an entry the
reference drops. The `!= "null"` guards that were meant to cover this compared
raw bytes, so a padded `null` slipped past them too.

Each key is now shape-checked before it is decoded: a null is recognised after
trimming whitespace, `id` and `signature` allow it, `format`, `index` and the
payload fields do not. A 25-case table covers the accepted and rejected forms,
including the whitespace-padded nulls.

`Test:` `TestIsOpenAIReasoningDetailRejectsNullPayloads`.

### D622

**A goal snapshot is copied, including the pointers its budget and stop reason hold.**

Reference: pi v1.7.0 (`fb0fe823`) has no equivalent, because the goal machine is
a builtin re-port (D223) and the extension's state is a plain JavaScript object
whose snapshot the caller reads and never writes.

`GoalMachine.Snapshot` copied the `GoalView` struct but kept the machine's own
`*GoalBudget` and `*BlockedReason`, and copying `GoalBudget` still shares its
three limit pointers. The returned view is read on every render frame: the lower
divider's `GoalActive` (`customeditor.go` `renderBottomBorder`) reaches
`GoalController.Snapshot`, so a caller that wrote through a snapshot's
`Budget.TokenLimit` or `BlockedReason` changed the live goal, and the tampered
value reached both the persisted change entry and the `get_goal` payload.

`Snapshot` now copies the reason and runs the budget through `cloneBudget`, which
copies each limit it points at; `ToSnapshot` uses the same helper. Measured, the
copy costs nothing: 5.5 ns/op and 0 allocs before, 3.0 ns plain and 3.9 ns
budgeted after, still 0 allocs, because the snapshot does not escape on the
read-only path. That is why the fix is a copy rather than a documented
read-only contract: the caller that would break it is a future one, and the
guard is free.

`Test:` `TestSnapshotIsolationFromCallerWrites`.

### D623

**A skill block is parsed by a scan, not by the reference's regular expression.**

Reference: pi v1.7.0 (`fb0fe823`) `core/agent-session.ts` `parseSkillBlock` matches

```js
/^<skill name="([^"]+)" location="([^"]+)">\n([\s\S]*?)\n<\/skill>(?:\n\n([\s\S]+))?$/
```

and returns `userMessage: match[4]?.trim() || undefined`.

The port compiled the same pattern with Go's `regexp`. RE2 runs a character-class
repetition at roughly 34 ns/byte, so a skill block's body, which is a real skill
file of 3 to 14 KB, cost 825 us to parse. The reference parses the same 13.7 KB
block in 2 us. The parse runs in `AddMessageToChat` when a user message renders
(`interactive/transcript.go`), so every skill invocation paid it once, and a
resumed session paid it again for each replayed skill message.

`ParseSkillBlock` is now a linear scan: it checks the literal prefix and the two
quoted attributes, then walks `"\n</skill>"` from the head and stops at the first
one whose tail either ends the text or is `"\n\n"` followed by at least one
character. That is exactly where the lazy `[\s\S]*?` stops partnered with the
optional `(?:\n\n([\s\S]+))?$`, so a second closer stays in the content and a
whitespace-only tail still yields no user message.

Measured on the 13.7 KB skill block: 816 us and 3 allocs before, 1.3 us and 1
alloc after, against the reference's 2 us. A 4,000-case randomized differential
against the Node pattern (every match input compared field by field) found no
difference, and the multi-closer, empty-content, empty-attribute and trailing
tail shapes are pinned by table rows. The scan is linear on a pathological input
of 32,000 rejected closers, 1.7 ns/byte.

`Test:` `TestParseSkillBlockExtraction`.

### D624

**A streamed Google text member of any JSON type is coerced the way `+=` coerces it.**

Reference: pi v1.7.0 (`fb0fe823`), `api/google-generative-ai.ts` tests
`part.text !== undefined` and then does `currentBlock.text += part.text` (or
`currentBlock.thinking += part.text`). `+=` string-concatenates, so a text member
that is null, a number, a boolean or a container is added as its `String()`
form: `"null"`, `"7"`, `"7.5"`, `"true"`, `"1,2"`, `"[object Object]"`. The
member is present to the reference whether or not it is a string, because only
`undefined` fails that test.

The port decoded `text` into a Go string, which accepts a JSON string and
nothing else, so every other type left the field empty. A null or numeric text
part therefore produced an empty block where the reference produced `"null"` or
`"7"`, and `{"text":"a"},{"text":null}` produced `"a"` where the reference
produces `"anull"`. The member was already tracked as present
(`GooglePart.textPresent`), so only the value was wrong.

`GooglePart.UnmarshalJSON` now decodes the raw member as `any` when the typed
decode left it empty and renders it with `ai.JSValueToString`, the package's
`String()` port. That function already matches JavaScript on the number
spellings this can carry: `7.5`, `-0` → `"0"`, `1e21` → `"1e+21"`,
`1e-7` → `"1e-7"`, `2^53+1` → `"9007199254740992"`, and a past-float64 integer
to its exponent form. The coercion runs only on the decode path, so a request
part built as a struct literal is unaffected, and an absent member still leaves
the block unopened.

The same `V8`-shaped coercion covers the `thought` text, since the reference
concatenates `part.text` into the thinking block too.

`Test:` `TestGooglePartTextCoercesLikeJavaScript`.

### D625

**A resumed session restores the model its branch selection records, not the model of its last response.**

Reference: pi v1.7.0 (`fb0fe823`), `core/sdk.ts` `createAgentSession` reads

```js
// Assistant messages name the physical model that answered, so a virtual
// selection is only in model_change entries.
const sessionModel = getBranchSelection(sessionManager.getBranch(), (provider, modelId) =>
	modelRuntime.getModel(provider, modelId),
);
```

and restores from `sessionModel`. `getBranchSelection` (`core/virtual-models.ts`)
walks the branch backwards: a `model_change` returns its own reference; an
assistant message returns its provider and model, unless the nearest preceding
`model_change` names a virtual model that is still registered, in which case that
`model_change` holds.

The port read `sessionManager.Projection().Model` instead, which is the last
model reference on the branch. For a session whose router answered, that is the
physical model the router routed to, so resuming silently dropped the router:
the session came back on `anthropic/claude-fable-5` where the reference comes
back on `anthropic/router`, losing the virtual selection and its routing state.
The port already had `GetBranchSelection` and used it elsewhere
(`recordModelSelection`), so only this call site was wrong.

`CreateAgentSession` now resolves `GetBranchSelection(sessionManager.GetBranch(""),
modelRuntime.GetModel)`, which also keeps the reference's rule that a virtual
model which is no longer registered does not hold, so the selection falls back to
the physical response.

A second difference at the same call site was left alone as unreachable: the port
guards the restored thinking level with `existingSession.ThinkingLevel != ""`,
while the reference takes the stored value unconditionally and clamps it. Both
sides append only a clamped, non-empty level (`CreateAgentSession` writes the
level it just resolved, `SetThinkingLevel` writes the effective one), so an empty
durable entry needs a hand-edited session file.

`Test:` `TestRestoreUsesTheBranchSelectionNotTheLastResponse`.

### D626

**A Copilot account's decision models are recorded and gated on their own list.**

Reference: pi v1.7.0 (`fb0fe823`). `auth/oauth/github-copilot.ts` keeps two lists
apart, because a decision model is never picker-enabled and so never appears in
the picker catalog:

```js
const classifierModelIds = accountModels
	.filter((model) => model.type === "decisions" && model.policyState !== "disabled")
	.map((model) => model.id);
```

The login stores it as `availableClassifierModelIds` alongside
`availableModelIds`, and `providers/github-copilot.ts` has a second filter that
uses it:

```js
filterAllModels: (models, credential) => {
	const chat = accountModelIds(credential, "availableModelIds");
	const classifiers = accountModelIds(credential, "availableClassifierModelIds");
	return models.filter((model) => {
		const available = isModelType(model, "classifier") ? classifiers : chat;
		return !available || available.has(model.id);
	});
},
```

The port parsed only `availableModelIds`, stored only that, and set only
`FilterModels`. `GetAllAvailable` therefore fell back to applying the chat list to
every type, which left classifiers unfiltered: an account that recorded
`microsoft-decision-1` was still offered `gpt-6-luna-decisions`. The reference's
own test pins the difference (`expect(await models.getAvailableOfType("classifier",
"github-copilot")).map(m => m.id)).toEqual(["gpt-6-luna-decisions"])`).

`ParseGitHubCopilotModelCatalog` now collects `capabilities.type == "decisions"`
with any state but `disabled` into `CopilotModelCatalog.ClassifierModelIDs`; both
credential paths store it under `CopilotAvailableClassifierModelKey`; and the
Copilot provider sets `FilterAllModels` so chat models keep the picker list while
classifier models use their own, with a list the credential does not carry
leaving that type alone, as `!available ||` does. One helper,
`copilotCredentialModelIDs`, serves both hooks and reads a list the way
`accountModelIds` does, so a malformed or missing list means "no filter" rather
than "nothing available".

Two smaller field-shape differences in the same file were fixed with it, both the
same kind of Go-value test standing in for a JavaScript `typeof`:

- `getBaseUrlFromToken` matches `/proxy-ep=([^;]+)/`, which skips an empty value
  and keeps looking. The port cut at the first `proxy-ep=` and gave up when the
  value was empty, so `"proxy-ep=;proxy-ep=host;"` resolved to nothing and fell
  back to the public or enterprise host instead of `host`.
- `startDeviceFlow` tests `typeof x !== "string"`, so an empty `device_code` or
  `user_code` passes; the port rejected an empty field. Only a missing or
  wrong-typed member is rejected now. An empty `verification_uri` still fails,
  because the trusted-URL check rejects it on both sides.

`Test:` `TestGitHubCopilotGatesClassifiersOnTheirOwnList`; the tables of
`TestParseGitHubCopilotModelCatalog`, `TestGitHubCopilotDeviceFlow` and
`TestGitHubCopilotCredentialExtraFieldsMatchTheReference` gained the classifier
list, the empty device fields and the `proxy-ep` fall-through.

### D627

**A container's cache compares children by identity, and treats an incomparable one as changed.**

Reference: pi v1.7.0 (`fb0fe823`) `tui.ts` compares components with `===`, which
is JavaScript object identity and total for every value.

`Container.Render` reuses its cached frame by comparing each child with the one
the cache was built from. That comparison was a bare Go interface `==`, which
panics when the dynamic type is not comparable. The transcript's
`preparedFrameLines` is exactly that: a `[]string` with a value receiver, added
as a child by `toolframes.go`. Any `Container` holding it panicked on its second
render, with or without `SkipUnchangedChildren`. Two other places already guard
this: `sameComponent` for `RemoveChild` (an `a == b` under a `recover`) and
`renderCached` in `layout.go`, which renders an incomparable component uncached
rather than crash the frame. The container's own cache was the one path left.

`firstChangedChild` and `allChildrenReusable` now share one `recover` for the
whole walk and read a panic as "this child changed", so the frame is rebuilt and
correct. Measured, the guard is free: a warm render of 100 children is 1011 to
1023 ns before and after, 0 allocations, because a `defer`/`recover` that never
fires costs nothing measurable. The obvious alternative, a per-child
`reflect.TypeOf(child).Comparable()`, was rejected on measurement: 1.01 us to
1.29 us on the same frame, 28% slower on the hottest render path, for a panic
that only a slice-backed child triggers.

`Test:` `TestContainerRendersASliceBackedChild`.

### D628

**Every `data:` field of an SSE block is joined, not just the first.**

Reference: pi v1.7.0 (`fb0fe823`), `utils/sse.ts` `SseDecoder.decodeLine` pushes
each `data` value into a list and `flush` returns
`data: this.data.join("\n")`. `api/pi-messages.ts` then parses
`data.trim()` as one JSON payload. A provider is therefore free to split one
JSON document across several `data:` lines, which is legal SSE.

The port's `parsePiMessagesEvent` scanned the block's lines and stopped at the
first one beginning `data:`, decoded only that value as the whole payload, and
reported the block's parse error. A payload split over two `data:` lines failed
with "unexpected end of JSON input", and `readPiMessagesEvents` treats an
`emit` error as terminal, so the whole stream aborted and the turn failed.

The block's `data:` values are now collected in order and joined with `"\n"`
before the decode, one optional space after the colon is dropped per field as
the reference does, and a comment line is skipped. Trailing whitespace is still
trimmed from the joined payload, which matches the reference's `data.trim()` on
the same joined value.

The other three stream readers (Anthropic, OpenAI Completions, Google
Generative AI) go through the shared `SSEDecoder`, which already joins with
`"\n"`; `pi-messages` was the only reader that re-implemented the split.

`Test:` `TestPiMessagesJoinsMultiLineDataFields`.

### D629

**A Kimi device authorization accepts an empty `device_code` or `user_code`.**

Reference: pi v1.7.0 (`fb0fe823`), `auth/oauth/kimi-coding.ts`:

```js
if (typeof deviceCode !== "string" || typeof userCode !== "string" || !verificationUri || !verificationUriComplete) {
	throw new Error(`Invalid Kimi Code device authorization response: ${JSON.stringify(json)}`);
}
```

The two codes are tested only with `typeof`, so `""` passes; the two
verification URIs are the ones that get a truthiness check, through
`trustedHttpUrl(...)` returning null for an empty or non-http(s) value.

The port decoded both codes into Go strings and then required them to be
non-empty, which is the same Go zero-value test standing in for a JavaScript
`typeof` that D621, D624 and D626 each corrected elsewhere. A provider that
returns an empty code was rejected outright with "Invalid Kimi Code device
authorization response" where the reference proceeds and fails later at the
token endpoint.

`StartKimiDeviceAuthorization` now checks the decode's `ok` for each code rather
than comparing to `""`, and reads both verification URIs through
`trustedHTTPURL` directly, so a missing or wrong-typed member is still rejected
and an untrusted URI is still refused.

The asymmetry is deliberate and matches the reference: `parseKimiTokenResponse`
keeps its `!accessToken || !refreshToken` test because upstream has
`!accessToken || !refreshToken` there, and the xAI flow keeps
`oauthRequiredString`'s empty check because `requiredString` upstream has
`value.length === 0`. Only the Kimi device fields lacked it.

Checked alongside this: `oauthPositiveNumber` cannot see a non-finite value
(`1e999` fails the JSON decode before reaching it), and the verification-URI
gate rejects every non-https scheme. Its only difference from WHATWG parsing is
that a backslash in the authority (`https://x\y`) is refused where `new URL`
reads it as a path separator and accepts; refusing is the safe direction.

`Test:` `TestKimiDeviceAuthorizationValidation`.

### D630

**A JWT payload is decoded the way `atob` decodes it, padding included.**

Reference: pi v1.7.0 (`fb0fe823`), `auth/oauth/openai-codex.ts`:

```js
const decoded = atob(payload);
return JSON.parse(decoded) as JwtPayload;
```

`decodeJWT` normalized the payload for Go's stricter `StdEncoding` and then cut
it at the first `=`, on the stated grounds that atob "IGNORES everything after
the padding". That is not what atob does. WHATWG forgiving-base64 tolerates
missing padding, but the padding that is present has to be the last
non-whitespace characters and exactly the count the data length needs, so
`QQ==X`, `QQ===` and `QUJD=` all throw. The port accepted each of them,
so a token the reference refuses to read still yielded a ChatGPT account id,
which is what `OpenAICodexCredentialsFromToken` and `ExtractCodexAccountID`
require before they proceed.

The payload is now stripped of ASCII whitespace, then its padding is dropped and
re-derived from the data length: more than two `=` characters, any non-`=` 
character after the first one, a data length of 1 modulo 4, or padding on a
length that needs none rejects the token, and every other shape decodes. A
504-case differential against node's `atob` + `JSON.parse` now matches exactly,
including every truncation of a real token, the padding and junk suffixes and
embedded whitespace. The base64url alphabet was mapped onto the standard one at
the time, on the belief that `atob` accepted it; D700 corrects that — the
differential's payloads happened to contain no `-` or `_`, so the claim was
never exercised.

One shape stays unobservable: a payload that decodes to a JSON non-object (the
string `"MH"` decodes to `0`) parses upstream and fails the `map[string]any`
decode here, but both callers only index the payload's auth path, which is
`undefined` on a non-object and `nil` on a nil map, so both report "no account
id".

`Test:` `TestDecodeJWTMatchesAtobOnPadding`, and the corrected rows in
`TestGetOpenAICodexAccountID`.

### D631

**A number conversion reads the raw string for its `true`, `false` and `12n`
arms, and respects `Number.MAX_SAFE_INTEGER`.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/schema/src/coerce.ts`:

```js
function tryNumber(value) {
	...
	const coerced = +value;
	if (Number.isFinite(coerced)) return { value: coerced };
	const lowercase = value.toLowerCase();
	if (lowercase === "false") return { value: 0 };
	if (lowercase === "true") return { value: 1 };
	const big = bigIntOfString(value);
	return big !== undefined && big <= MAX_BIGINT && big >= MIN_BIGINT ? { value: Number(big) } : undefined;
}
```

`+value` trims and reads an all-whitespace string as `+0`, but the three
fallbacks that follow it compare the **untrimmed** string. The port trimmed once
and applied every arm to the trimmed text, so `" true "` became `1` and `" 12n "`
became `12` where the reference leaves both as strings and the check then
rejects them.

The `bigIntOfString` result is also bounded by `Number.MAX_SAFE_INTEGER` on both
sides. The port converted a `n`-suffixed string through `int64` and cast it to
`float64` with no bound, so `"9223372036854775807n"` became `9223372036854776000`
and passed a `{"type":"number"}` check: a conversion that silently loses
precision, where the reference refuses the string and reports it.

Two related shapes in the same helper family were wrong too:

- `tryPiNumber` had a `null` arm but no `undefined` arm, though TypeBox writes
  `value === null || value === undefined` as one. A reachable path exists
  through `allOf`, which hands each member the previous member's output: with
  `[{"type":"undefined"},{"type":"number"}]` the reference converts the input to
  undefined and then to `0`. The port left it undefined, so the check reported
  "expected undefined, got undefined" where the reference reports "expected
  undefined, got integer" from the coerced `0`. `tryPiBigInt` needed the same
  arm and yields `0n`.
- `bigIntDigitsOfString` kept the sign of a negated zero, so `"-0n"` and `"-0"`
  produced the digit string `"-0"` and serialized as `"-0n"` for a bigint
  schema. The reference builds a real `BigInt`, which has one zero, so both are
  `0n`. This one reaches the wire.

`Test:` `TestValidateToolArgumentsNumberConversionDoesNotTrim`,
`TestValidateToolArgumentsNumberConversionRespectsMaxSafeInteger`,
`TestValidateToolArgumentsBigIntHasOneZero` and
`TestValidateToolArgumentsNumberConvertsUndefined`.

### D632

**A `Retry-After` date is read the way `Date.parse` reads it, not by
`http.ParseTime` alone.**

Reference: pi v1.7.0 (`fb0fe823`), `utils/provider-retry.ts`:

```js
const seconds = Number.parseFloat(retryAfter);
const delayMs = Number.isNaN(seconds) ? Date.parse(retryAfter) - Date.now() : seconds * 1000;
```

`auth/oauth/github-copilot.ts` and `api/openai-codex-responses.ts` read the same
header with `parseFloat` and fall back to `Date.parse`, so all three sites accept
any HTTP-date form the engine accepts.

The port fell back to `http.ParseTime`, which knows only the three RFC 9110
layouts with a GMT zone. An RFC 1123 date carrying a named or numeric zone
(`Mon, 02 Jan 2006 15:04:05 UTC`) begins with a letter, so `parseFloat` is NaN
and the reference reads it with `Date.parse`, while `http.ParseTime` rejected it.
The header was then dropped: `GetRetryDelayMS` fell through to its 375-500 ms
exponential band, so a server asking for a 20-minute wait was retried within
half a second, and the other two sites abandoned the retry outright.

`parseHTTPDateLikeDateParse` now tries `http.ParseTime` first and then the
RFC 1123, RFC 850 and asctime layouts with a zone, including the `UT` and `Z`
suffixes, which is the set a server can send in this header. It does not
reproduce the wider grammar `Date.parse` accepts: the zone-less forms
(`Mon Jan 21 07:28:00 2026`, `Jan 2, 2006`) shift by the engine's local offset
there, and no provider sends them, so a value the helper still cannot read
falls back exactly as before.

`Test:` `TestRetryDelayParsesHTTPDateFormsLikeDateParse`, with a date-form row in
`TestCodexRetryAfterAcceptsJavaScriptNumberForms` and in
`TestCopilotRetryAfterUsesJavaScriptParseFloat`.

### D633

**A terminal variable is lowercased with the JavaScript mapping, not
`strings.ToLower`.**

Reference: pi v1.7.0 (`fb0fe823`), `tui/src/terminal-image.ts`:

```ts
const termProgram = process.env.TERM_PROGRAM?.toLowerCase() || "";
const terminalEmulator = process.env.TERMINAL_EMULATOR?.toLowerCase() || "";
const term = process.env.TERM?.toLowerCase() || "";
const colorTerm = process.env.COLORTERM?.toLowerCase() || "";
```

`String.prototype.toLowerCase` is the full Unicode mapping. U+0130 (LATIN
CAPITAL LETTER I WITH DOT ABOVE) maps to `"i"` followed by COMBINING DOT ABOVE,
so `"\u0130TERM.APP"` lowercases to `"i\u0307term.app"` and matches no ASCII
keyword. Go's `strings.ToLower` uses the simple mapping, which folds U+0130 to a
bare `"i"`, so the port read that value as `iterm.app` and reported truecolor for
a terminal that upstream does not recognize.

`TerminalDetectsTrueColor` now uses `ai.JSLower` for all four variables, the same
mapping `coding/terminalcaps.go` already used after D603. The two implementations
are twins whose truecolor results must agree, and they do on 10,368 environment
combinations including the U+0130 and Kelvin-sign forms.

The Kelvin sign is the other direction and still matches: JavaScript folds
U+212A to `"k"`, so `"\u212AITTY"` is kitty in both.

`Test:` `TestTerminalDetectsTrueColor`.

### D634

**The stdio framing scan walks its buffer with an offset, and owns the buffer
locally across a callback.**

Reference: pi v1.7.0 (`fb0fe823`), `mcp/src/transports/lines.ts`
`JsonRpcLineReader.readStdout`:

```js
let start = 0;
while (true) {
	const newline = data.indexOf(0x0a, start);
	...
	let line = data.subarray(start, newline);
	...
	start = newline + 1;
```

It scans the incoming chunk with a `start` offset and never copies the
remainder, so one chunk holding many messages costs one pass.

The port removed each consumed line with
`t.stdoutBuffer = append(t.stdoutBuffer[:0], t.stdoutBuffer[newline+1:]...)`,
which memmoves the whole remaining tail for every message. That is quadratic in
the number of messages a single chunk carries: 32,000 small messages in one
chunk spent 622 ms moving bytes alone, against 2.6 ms for 2,000. A server that
answers a burst in one write blocks the reader goroutine, and every message
behind it, for that long. The scan now tracks a consumed offset and compacts
once at the end: 32,000 messages went from 633 ms to 128 ms, and 8x the work
costs 6.0x the time where it cost 20.4x before.

The first version of that change indexed `t.stdoutBuffer` across the unlock
that delivers a message, and a listener that synchronously calls `Close`
(the re-entry `watchExit` names) nils the buffer through `finishClose`, so the
compaction sliced out of range and panicked. The loop now takes the buffer
locally in `buffer` and re-derives the tail from it, so no offset outlives a
callback. `TestStdioHandleStdoutSurvivesAReentrantClose` covers that and fails
with a slice-bounds panic against the intermediate version.

`Test:` `TestStdioHandleStdoutScalesLinearly` and
`TestStdioHandleStdoutSurvivesAReentrantClose`.

### D635

**Three block-lexer predicates follow marked's real regex, not a narrower
tokenizer test.**

Reference: pi v1.7.0 (`fb0fe823`), marked 18.0.11 as configured by
`tui/src/components/markdown.ts`. Three predicates were answered with a Go
helper that reads more strictly than the rule marked matches:

- **A setext underline after a line holding U+2028 or U+2029.** The lheading text
  alternation is `(?:.|\n(?!...))+?`, and JavaScript's `.` stops at U+2028 and
  U+2029 as well as LF, so such a line is not text the rule can carry and the
  underline makes no heading. `lheadingLookahead` had no such check, so
  `"x\u2028\n==="` became `h1` and the character was dropped from the heading
  text, while marked keeps `"x\u2028\n==="` as one paragraph.
- **A paragraph interrupted by a `#` run followed by U+2028 or U+2029.** The
  paragraph rule's heading alternative is ` {0,3}#{1,6}(?:\s|$)` with
  JavaScript's `\s`, which those characters satisfy, so the paragraph ends
  there even though the heading rule's own `(.*)` then cannot match and the line
  lexes as a paragraph. `interruptsParagraph` tested the whole `atxHeading`
  tokenizer, which rejects the line, so it merged it into the preceding
  paragraph.
- **A whitespace-only last line.** The paragraph rule stops at
  `\n(?![ \t]+\n)`, so a whitespace-only line ends a paragraph only when a
  newline follows it. The final line of the input has none and stays inside.
  A blockquote's inner text is built without a trailing newline, so `> b\n>   `
  is one paragraph `"b\n  "`; the port closed the paragraph at the blank line
  and emitted a separate space token.

A 6,000-document differential against the repo's own configured `markdownParser`
found 60 mismatches; these three fixes took it to 6, and none of the 27 fixed
cases regressed. The remaining six are one distinct input
(`"\tb\n    >\n\t\n####### >\n####### \u2028\n-\n"`) that failed before
this change too, where the reference joins two paragraphs the port splits; it is
left recorded rather than guessed at.

`Test:` `TestSetextUnderlineFollowsTheLHeadingLookahead`.

### D636

**An overflow recovery that continues records the failed response for the model
router.**

Reference: pi v1.7.0 (`fb0fe823`), `core/agent-session.ts` `_checkCompaction`:

```ts
this._overflowRecoveryAttempted = true;
this._omitRecoveryAttempt(assistantMessage);
const retry = await this._runAutoCompaction("overflow", willRetry);
if (retry) this._failedResponse = assistantMessage;
return retry;
```

`_failedResponse` is read once by `prepareRequest`, which passes it to the
router as `{ reason: failed ? "retry" : …, failed }`, so a virtual selection can
see which response the retry replaces and why.

The port has the same field (`routeFailure`) and sets it from the retry path, but
the overflow-recovery branch returned `RunAutoCompaction`'s result directly and
dropped it, so a routed selection reported `"continuation"` with no failed
response after an overflow recovery. The branch now records the response when the
recovery continues, mirroring upstream. Only the `willRetry` path records one:
`_runAutoCompaction` also returns true when a queued message must be delivered
after a threshold compaction, and upstream does not touch `_failedResponse`
there.

`Test:` `TestCheckCompactionOverflowError`.

### D637

**An unknown context window skips threshold compaction.**

Reference: pi v1.7.0 (`fb0fe823`), `core/agent-session.ts`. The pre-request
threshold check guards itself:

```ts
private _exceedsCompactionThreshold(model: Model<any>, projection: SessionProjection): boolean {
	if (model.contextWindow <= 0) return false;
```

`_checkCompaction` has no such guard: it reads `const contextWindow =
(messageModel ?? this.model)?.contextWindow ?? 0` and passes that to
`shouldCompact`, which is `contextTokens > contextWindow - settings.reserveTokens`.
With an unknown window the threshold is `-reserveTokens`, so the comparison holds
for any non-empty context and compaction would run at every boundary.

The port applies the guard on this path too, so a selection whose model declares
no window never compacts. The behaviour is the one upstream reaches on the other
path, and compacting on every assistant message would be worse than not
compacting at all; the port keeps the guard.

The comment at the guard and at
`TestCheckCompactionSkipsAnUnknownContextWindow` said the reference compares
against `undefined`, which makes the threshold `NaN` and therefore false. That is
not what `?? 0` does, so both now state the reference's actual arithmetic and the
guard it has elsewhere.

### D638

**An object-level dependency error follows the reference's merged map.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/schema/src/explain.ts`.
`packages/schema/src/explain.ts` builds one object with
`{...node.dependentRequired, ...isSchemaObject(node.dependencies) ? node.dependencies : {}}`
and walks `Object.entries` of it (v1.7.0, `fb0fe823`; D-row verified against
v1.5.0 code reachable from `packages/ai/src/utils/validation.ts`, which is
unchanged in shape at v1.7.0). That single walk decides three things the port
got wrong by keeping four Go maps:

- the error order, because `Object.entries` preserves insertion order and puts
  array-index keys first, while Go map iteration is random, so the same call
  could list `b`, `d`, `f` in any order across runs;
- which entry wins for a key in both keywords, because JS spread assigns an
  existing key in place, so `dependencies` replaces `dependentRequired`'s list
  and keeps `dependentRequired`'s position;
- the interleaving, because lists and schemas are walked in one pass, so a
  `dependencies` schema for a key sorts where that key sits, not after every
  list.

The port keeps both keywords in `dependentReq`, `dependencyLists` and
`dependencies`, because the reference's *check* tests both (a key in both fails
unless both are satisfied), and records the explain walk separately in
`explainDeps`, built in `Object.keys` order with `jsnum.ObjectKeyOrder` and
overridden the way a spread does. `dependentSchemas` is a separate walk and now
keeps its declared order in `dependentSchemaOrder`; the `dependencies` schema
walk and the annotation pass use `dependencyOrder` for the same reason. No
behaviour change to which values validate, only to the order and the reporter of
the messages, which the model reads.

Test: `TestValidateToolArgumentsKeepsObjectEntryOrder`.

### D639

**A loopback callback answers only a GET, and a settled sign-in is not settled twice.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/ai/src/auth/oauth/callback-server.ts`. Its handler starts
`if (request.method !== "GET" || url.pathname !== options.path)`, answering 404
"Callback route not found." before it reads the query, and it checks
`claimed || settled` before the `error` branch so any later callback answers 409
"This sign-in has already been handled.". Its `sendPage` sets
`cache-control: no-store` on every page.

The Anthropic and Radius loopback servers (the two that port this shared helper;
Codex and OpenRouter already matched, and `openai-chatgpt.ts` has its own
handler with no method check, which pier follows) checked only the path. A POST
carrying a valid state and code therefore ran the code exchange and settled the
login, and Anthropic, which tracked no settlement at all, settled a second time
with whatever code the second callback carried. Radius also omitted
`cache-control: no-store`.

Both now check the method and refuse to settle twice, and send the same header.
Radius follows the reference's order exactly: the state check answers 400 before
the `claimed || settled` check answers 409. Anthropic checks the settled flag
*before* the state, so a callback that both names a wrong state and arrives after
settlement answers 409 where the reference answers 400. That ordering is
browser-only: the login has already settled either way, both orders answer 400
before any settlement, and no code reads the status. Recorded here rather than
changed so the difference is not mistaken for the reference's order again.

One deliberate difference stands, kept from the earlier normalisation in
`7d42a2fd`: the ChatGPT page writes the shared "Signed in to OpenAI. You may now
close this page." while `openai-chatgpt.ts` writes "ChatGPT authentication
completed. You can close this window.". The wording is a browser-only string the
terminal never shows, and one shared success line across the OpenAI flows is the
easier contract to keep; `TestOAuthCallbackPagesMatchTheSharedServer` pins it.

Test: `TestRadiusCallbackServerAcceptsOnlyGet`,
`TestAnthropicCallbackServerAcceptsOnlyGetAndHandlesOnce`.

### D640

**A sampling parameter that names a request field keeps that field's slot.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/api/openai-completions.ts`.
The request literal is

```ts
const params: ... = {
    model: model.id,
    messages,
    stream: true,
    prompt_cache_key: ... : undefined,
    prompt_cache_retention: ... : undefined,
};
```

so `prompt_cache_key` and `prompt_cache_retention` are always declared, at
positions 4 and 5, even when this request sets neither. The closing
`Object.assign(params, samplingParams)` only assigns values, and JS keeps an
assigned key where it already sits, so a sampling parameter named
`prompt_cache_key` or `prompt_cache_retention` reaches the wire in slot 4 or 5
rather than at the end. `JSON.stringify` still drops whichever member stays
`undefined`, so only the set one is sent.

The port built the object from the members it had, so an extra with one of those
names was emitted last, after `stream_options` and `store`. `MarshalJSON` now
opens both slots after `stream`; the cache branches fill them as before, the
sampling extras may fill or override them, and `marshalSkippingEmpty` drops a
slot nothing filled. Positions of every other member are unchanged.

Measured: the slotted marshal costs 4645 ns/op and 48 allocs against 4260 ns/op
and 49 allocs for the previous one (20,000 iterations, one request with a
sampling extra), so opening two slots and pre-sizing the key slice is within
9% and saves an allocation. The change is correctness-first, but it does not
buy that correctness with a measurable regression.

Test: `TestBuildOpenAICompletionsParamsKeepsTheCacheKeySlots`.

### D641/D642

**A usage split serializes where its producer wrote it: after `cost` for a stream that assigns onto a finished literal, before `totalTokens` for a provider that builds one.**

Reference: pi v1.7.0 (`fb0fe823`). Two shapes exist upstream.

The Anthropic streams (`anthropic-messages.ts`:710-718 and `:858-866`),
`bedrock-converse-stream.ts`:770 and `mistral-conversations.ts`:598 build

```ts
usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0,
         cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } }
```

and later assign the splits onto that finished object
(`output.usage.cacheWrite1h = ...`, `output.usage.reasoning = ...`). JS keeps an
assigned key where the object already put it and appends a new one, so both land
after `cost`. Running the pinned Anthropic stream prints
`["input","output","cacheRead","cacheWrite","totalTokens","cost","cacheWrite1h","reasoning"]`.

The Google adapters (`google-generative-ai.ts`:242-257, `google-vertex.ts`:257-272),
`openai-completions.ts`:1489-1497, `openai-responses-shared.ts`:681-689 and
`openrouter-images.ts`:245-258 build the whole record as one literal with the
splits inside it, before `totalTokens`:

```ts
const usage = { input, output, cacheRead: ..., cacheWrite: ...,
                reasoning: ..., totalTokens, cost: {...} };
```

so running the pinned Google stream prints
`["input","output","cacheRead","cacheWrite","reasoning","totalTokens","cost"]`,
and the OpenRouter image literal places `imageOutput` right after `reasoning` in
the same slot.

The port declared `CacheWrite1h` and `Reasoning` before `TotalTokens`, so every
persisted assistant message and every wire frame carrying one ordered the
members differently from the reference. One Go struct field order cannot express
both shapes, so `Usage` marshals itself with the splits after `cost` by default,
and carries an unexported `splitOrder` that selects the other one, set through
`UsageWithSplitsBeforeTotal` at the five literal producers above. Decoding never
sets it, and the zero value is the assignment shape, which is also what an
unmarked or loaded usage should serialize as.

`MarshalJSON` also takes a `Usage` fast path, because the hand-built bytes are
already canonical and skipping the reflection encoder plus
`canonicalJavaScriptJSON` is what keeps the change from costing more than it
buys. Measured with `ai.MarshalJSON` on both sides, 30,000 iterations: the
struct the port had before wrote one usage in 2569 ns and 12 allocs, and the
new marshaller writes it in 346 ns and 2 allocs, so a usage is 7.4x faster
rather than slower; a whole `AssistantMessage` went from 5359 ns and 21 allocs
(the first, encoder-based version) to 4436 ns and 18 allocs. The fast path is
also why the field has to stay in `types.go` next to the struct it mirrors.

Both orders were read off the pinned code running, not off the source: a
`testdata` golden cannot show them, because both stream generators sort object
keys (`canonical()` at `generate.mjs`:236-244) before writing the fixture.

Tests: `TestUsageWireOrderAppendsSplitsAfterCost`,
`TestUsageWireOrderWritesSplitsBeforeTotal`.

### D643

**A sparse content list keeps its holes, and a proxy event without `usage` keeps the accumulated one.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/agent/src/proxy.ts`:261-398 and
`packages/ai/src/types.ts`:585-690.

Two findings from the proxy stream, both reachable from an untrusted server
response.

**Sparse content.** `processProxyEvent`'s `text_start` writes
`partial.content[proxyEvent.contentIndex] = {...}` onto a JavaScript array, so an
event that starts at index 3 leaves three holes. `JSON.stringify` writes each
hole as `null`, so the reference persists
`"content":[null,null,null,{"type":"text","text":""}]`. The port grows a Go
slice the same way (`grow`, bounded at 4096 blocks), but
`marshalContentBlock` had no `nil` case and returned
`ai: unknown content block <nil>` for the whole list, so a proxied message with a
sparse index could not be saved or sent at all. `ContentList` now emits `null`
for a nil slot, and `unmarshalContentBlock` decodes a `null` block back to a nil
slot, so a reload followed by a save reproduces the reference's bytes. A block
with no `type` member is still an error: that is malformed rather than a hole
(D554).

**A missing `usage`.** The `done` and `error` branches assign
`partial.usage = proxyEvent.usage` unconditionally. The event type declares
`usage` required, so a conforming server always sends one; pier takes the
defensive branch and keeps the accumulated `Usage` when the member is absent,
which is the safer result for the same protocol violation. That difference is
kept deliberately rather than copied, and is why the port needs no
`usage === undefined` state.

Probed and found matching: SSE framing (a final event with no trailing newline,
CRLF line endings, `data:` without a space, a non-`data:` prefix, empty and
whitespace-only `data:` lines); the negative and over-limit content indexes;
terminal-event handling and post-terminal pushes; the tool-call
accumulator with and without an `end` payload; the request builder's
`options` object for the pointer members.

Non-findings worth recording because they look like divergences: an explicit
`"contentSignature":null` produces `textSignature:null` in the reference while
Go's `*string` cannot tell null from absent, but `contentSignature?: string`
never admits null; and an explicit `""` for `reasoning`, `cacheRetention`,
`sessionId` or `transport` reaches the wire in the reference, but each is a
typed union upstream that excludes `""` and the agent maps `off` to
`undefined`, so the port's `omitempty` is the correct model of "absent" and I
reverted an earlier edit that removed it.

Test: `TestContentListMarshalsANilSlotAsNull`.

### D644

**A classifier result splits cached input out of its token counts, applies OpenRouter's billed cost, and reports the response id.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/api/classifier-shared.ts`:40-58, `packages/ai/src/api/system-one-shared.ts`:229-243 and `packages/ai/src/types.ts`:757-772.

Found by running the reference's `parseClassifierUsage` and `classifySystemOne` over probe bodies and comparing with `parseSystemOneUsage`/`parseOpenAIDecisionsUsage` and `(TypeSafeSystemOne{}).Classify`. Three separate gaps, all in the classifier path, which no earlier pass had audited.

**Cached input was billed at the full input rate.** `parseClassifierUsage` reads
`input_tokens_details.cached_tokens` and `cache_write_tokens` and takes them back out
of `input_tokens`, clamping each in order so the three parts still sum:

```ts
const cacheRead = Math.min(tokenCount(details?.cached_tokens), totalInput);
const cacheWrite = Math.min(tokenCount(details?.cache_write_tokens), totalInput - cacheRead);
const usage = { input: totalInput - cacheRead - cacheWrite, output, cacheRead, cacheWrite, ... };
```

Both Go parsers read `input_tokens` alone, so a classifier that reports cached input
charged every cached token as a fresh one: `{"input_tokens":100,...,"cached_tokens":40}`
came out as input 100 / cacheRead 0 where the reference reports 60 / 40. Both now share
one `classifierUsage` helper. A negative or non-numeric count is 0, as `tokenCount`
does, and `details` that is absent, `null` or not an object leaves the split at zero.
Fractional token counts remain truncated to `int64` (D512), the documented divergence.

**OpenRouter's billed cost was ignored.** `classifySystemOne` applies
`applyOpenRouterReportedCost` whenever `isOpenRouterModel(model)`, exactly as the chat
APIs do. The classifier path skipped it, so an OpenRouter classifier always reported the
catalog estimate: `{"cost":0.5,"is_byok":false}` left `cost.total` at the 0.00012 estimate
instead of the billed 0.5. `TypeSafeSystemOne` and `CloudflareWorkersAISystemOne` now apply
it after the estimate, which is the order the reference uses (the rate split is priced
first, then replaced).

**`responseId` had nowhere to go.** The reference's `ClassifierResult` declares
`responseId?: string` and `classifySystemOne` sets it when the response carries a non-empty
string `id`. The Go struct had no field, so the identifier was dropped. It is now
`ResponseID *string`, and because the reference assigns it *before* `usage` — both after
the object literal that ends with `stopReason` and `timestamp` — `ClassifierResult.MarshalJSON`
writes it between `timestamp` and `usage`. Running the reference confirmed that order twice:
`api,provider,model,answers,stopReason,timestamp,responseId,usage` on success and
`...,responseId,usage,errorMessage` on a malformed answer.

`openai-decisions.ts` reports no `responseId` and does not apply OpenRouter cost, so
`ai/openai_decisions.go` gains only the shared `input_tokens_details` split.

Tests: `TestClassifierUsageSplitsInputTokenDetails`,
`TestSystemOneOpenRouterClassifierAppliesReportedCost`, `TestSystemOneResponseIDKeyOrder`,
`TestSystemOneResponseIDOmitsAnEmptyID`.

### D645

**A code exchange refuses to send a redirect URI the authorization request did not use.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/mcp/src/oauth/flow.ts`:388-404.

`runFlow` checks the redirect URI first, before it decides whether a stored client
exists, because another redirect URI also explains a client that is missing for
the exchange:

```ts
if (options.authorizationCode && options.authorizationRedirectUrl !== undefined &&
    redirectUrl !== options.authorizationRedirectUrl) {
  throw new Error(`The code exchange would use the redirect URI ${redirectUrl}, but the authorization request used ${options.authorizationRedirectUrl}`);
}
```

RFC 6749 section 4.1.3 requires the exchange to send the redirect URI the
authorization request used. `FlowOptions` had no field for it, so pier always
exchanged with the provider's current redirect URI, which after a settings change
is a different URI than the one the authorization server recorded.

`FlowOptions.AuthorizationRedirectURL` now carries it, checked in the reference's
position (before the client lookup, so it wins over `RefreshOnly` and over the
missing-client error) and against the effective redirect URI, which is the client
metadata document's when one is in use. The reference's message is reproduced
verbatim.

Also corrected: the missing-client error stopped after its first clause, reading
`OAuth client information is missing during code exchange`, where the reference
continues `: the authorization request's client was removed, or the client
settings changed` (flow.ts:399-401). Both halves matter: the second names the
settings change that, before this row, was the only visible symptom.

This is separate from D259: the interactive sign-in is still not ported, but the
flow library is, and its checks must match for the refresh and step-up paths that
do run.

Tests: `TestCodeExchangeRejectsAnotherRedirectURI`,
`TestCodeExchangeMissingClientNamesBothCauses`.

### D646

**A faux stream recovers a throwing callback, and concurrent fetches of one deferred handle resolve once.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/providers/faux.ts`:531-606.

Two defects from the same file, both invisible until the scripted provider is driven the
way a parallel tool batch drives it.

**A throwing callback killed the process.** Both entry points wrap their whole
`queueMicrotask` body in `try { ... } catch (error) { outer.push({ type: "error", ... }) }`
(faux.ts:531 for `stream`, :597 for `fetchDeferred`), so a `onResponse` hook or a
scripted factory that throws becomes the stream's error event. The port ran that body
on a bare goroutine with no `recover`, so the same throw escaped the goroutine and
terminated the test binary; a faux provider is test infrastructure, and a hook under
test that throws should fail one response, not the run. Both goroutines now recover and
report the panic through `ai.JSRecoveredError`, the same idiom as D563: the recover sits
where the reference's `try` sits.

**Concurrent fetches of one handle raced.** `fetchDeferred` lazily resolves
`entry.final` and then streams it. Under Go the fetches are goroutines, so the port
wrote `entry.final` under `FauxCore.mu` and read it back outside the lock: the race
detector reports the read at `faux.go:886` against the write at `:898` the moment two
fetches of one handle overlap, and the scripted factory ran once per overlapping fetch
where the reference runs it once. The resolve now happens under a per-entry
`resolveMu`, so it runs once and the field is only touched under the lock.

`FauxCore.mu` cannot be that lock: `resolveResponse` calls a scripted factory that may
call back into the core, so holding the core mutex across it would deadlock.

Each fetch still streams its own copy, because `Push` stamps `DurationMs` onto the
message it ends with and `streamWithDeltas` mutates its content; sharing one
`entry.final` between two consumers would race exactly as the first defect did. The
copy reproduces what upstream's single consumer observes by writing the first stamp
back onto the shared message, so a later fetch of the same handle sees the same
`durationMs` the reference hands back.

Not findings, each probed against the running reference: the `pendingFetches` drain
(`pending=0` streams the response every fetch, `pending=2` returns the handle twice then
the response, and a cancel between fetches makes every later fetch an error), the
`cancelled` flag being read under the core mutex, `cloneMessage`'s re-attribution of
`api`/`provider`/`model`, and the token-size split.

Tests: `TestFauxStreamRecoversAThrowingCallback`,
`TestFauxDeferredConcurrentFetchesResolveOnce`.

### D647

**A Bedrock inference-profile ARN's region is recognised by the reference's pattern, not by splitting on colons.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/api/bedrock-converse-stream.ts`:213:

```ts
const arnRegionMatch = model.id.match(/^arn:aws(?:-[a-z0-9-]+)?:bedrock:([a-z0-9-]+):/);
```

The port split the id on `:` and took part 3 whenever part 2 was `bedrock`, which
accepts far more than the reference. It also wins over the configured region and the
profile, so a bad match pinned `config.region`:

- a truncated id with no colon after the region (`arn:aws:bedrock:us-east-1`)
  matched, where the reference's `:` after the region is required;
- the region was not restricted to `[a-z0-9-]+`, so `arn:aws:bedrock:us_east_1:1:x`,
  `arn:aws:bedrock:us.east:1:x` and `arn:aws:bedrock:us-east-1 extra:1:x` each
  produced a region AWS never accepts, and `arn:aws:bedrock:US-EAST-1:1:x` kept its
  uppercase form (the reference matches nothing, so the configured region applies);
- the partition suffix was not checked at all, so `arn:awsx:bedrock:us-east-1:1:x`
  and `arn:aws-US:bedrock:us-east-1:1:x` matched (the reference needs
  `-[a-z0-9-]+`, lowercase).

`bedrockARNRegion` now uses the reference's pattern verbatim and returns the first
capture group. The greedy partition group reproduces the reference's backtracking,
so `arn:aws-a:bedrock:bedrock:us-east-1:1:x` reads its region as `bedrock` and
`arn:aws--:bedrock:us-east-1:1:x` as `us-east-1`, as the regex does.

Probed and matching, so unchanged: `getStandardBedrockEndpointRegion` (15 hosts
including FIPS, `.com.cn`, an uppercase host, a trailing dot, a port, a path and
`.amazonaws.com.evil.com`), `mapStopReason` against the SDK's `StopReason` enum,
`isReservedHeader` (`x-amz-` prefix plus `authorization`/`host`, case-insensitive),
`getConfiguredBedrockRegion`'s `region || AWS_REGION || AWS_DEFAULT_REGION` order,
`shouldUseExplicitBedrockEndpoint` and the `getProviderEnvValue` precedence. One
apparent gap is not one: `appendBedrockFailureDiagnostic` takes its fallback already
normalised because the reference's only call site normalises first (`:341`), so
pier's normalisation inside the callee has the same effect and the existing
over-long-id assertion is correct.

Test: `TestBedrockARNRegionFollowsTheReferencePattern`.

### D648

**A custom Vertex base URL sends no `projects/<project>/locations/<location>` prefix.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/api/google-vertex.ts`:407-436 with
`@google/genai`'s `constructUrl` and `shouldPrependVertexProjectPath`.

`buildHttpOptions` sets `baseUrlResourceScope = ResourceScope.COLLECTION` whenever the
model's base URL is a custom one (non-empty and not a `{location}` template), and the
SDK then returns `false` from `shouldPrependVertexProjectPath`, so the request path is
just `v1/publishers/google/models/<id>:streamGenerateContent`. It also declines the
prefix when the project or location is unset. The port always inserted
`projects/<p>/locations/<l>/`, so every proxy or VPC endpoint received a path the
reference never sends:

| base URL | reference | port (before) |
| --- | --- | --- |
| `https://proxy.example.com` | `/v1/publishers/...` | `/v1/projects/p/locations/us-central1/publishers/...` |
| `https://proxy.example.com/vertex` | `/vertex/v1/publishers/...` | `/vertex/v1/projects/p/...` |
| `https://{location}-aiplatform.googleapis.com` | `/v1/projects/p/locations/us-central1/publishers/...` | same (correct) |

The prefix now depends on the same conditions: it is emitted only for a generated
`{location}` template (or no base URL) with both a project and a location set. The
`express` path (an API key, no project) already omitted it, matching the reference's
`createClientWithApiKey`.

The no-project-no-base-URL case agreed by accident before and still agrees: the
preflight rejects a missing project before any URL is built, and the SDK throws there
too.

Those three rows in the table are the reference's own URLs, captured by driving
`@google/genai`'s `generateContentStream` with a stub `fetch`, not by reading its
source.

Test: `TestVertexRequestURLLayout`.

### D649

**A token response's `expires_in` is a JSON number, so a fractional lifetime must decode.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/auth/oauth/anthropic.ts`:123-136,
`packages/ai/src/auth/oauth/radius.ts`:121-131 (and `github-copilot.ts`, which the port
already handled).

Every OAuth token response is typed `{ ..., expires_in: number }` and turned into an
expiry with `Date.now() + expires_in * 1000 - skew`, so a fractional lifetime is valid
and exact there. Three Go decoders declared the field `int64`, which makes
`encoding/json` reject the entire document:

- `ExchangeAnthropicAuthorizationCode` reported
  `Token exchange returned invalid JSON. ... cannot unmarshal number 3600.5 into ...
  expires_in of type int64` for a successful exchange, discarding an access and refresh
  token the server had just issued;
- `RefreshAnthropicToken` failed the same way, so a credential whose token endpoint
  reports a fraction could never be refreshed;
- `RequestRadiusOAuthToken` returned the raw unmarshal error.

`cacheVertexToken` had the same `int64` field. It reads the ADC and metadata-server
documents, where Google reports whole seconds, but a proxy in front of them need not,
and a fraction there discarded a working token.

Each field is `float64` now and reaches `oauthExpiryFromLifetime`, which already took a
float; the Vertex cache truncates through `jsnum.ToInt64` like the rest of the port.
Whole-second responses round-trip unchanged.

Probed and matching, so unchanged: `ParseAuthorizationInput` for Anthropic and OpenRouter
(34 and 37 inputs; the only differences are an empty string versus absent, which both
profiles treat as "missing code"), `parseOpenRouterImagesUsage` across 12 usage shapes,
and the loopback callback servers, which stayed race-free under 16 concurrent callbacks
plus 4 concurrent cancels with `-race -count=3`.

Tests: `TestOAuthTokenResponsesAcceptAFractionalExpiresIn`,
`TestRadiusTokenAcceptsAFractionalExpiresIn`.

### D650

**The ChatGPT callback port answers an unknown path with its rendered error page.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/auth/oauth/openai-chatgpt.ts`:94-100.
The flow runs one handler for every request on the loopback port and its first
statement answers any path but `CALLBACK_PATH` with
`sendHtml(response, 404, oauthErrorHtml("Callback route not found."))`, so the
browser sees an HTML page.

The port registered only `CALLBACK_PATH` on an `http.ServeMux`. Any other path was
answered by Go before the handler ran:
`Content-Type: text/plain; charset=utf-8`, body `404 page not found`, no
`cache-control`. A browser that asked the port for a favicon or a stray probe got
a bare text response where the reference renders its page. Every other callback
server in the port already rendered this page (D639); ChatGPT was the last one
that could not, because it had no catch-all pattern.

The mux now registers `/` for the rendered 404, and the more specific
`CALLBACK_PATH` pattern still wins for the callback itself. The two handlers share
one writer, so both set `text/html; charset=utf-8` and `cache-control: no-store`.
Reading the query is unchanged: the 404 is served before any settle, so a stray
request cannot complete a login.

Test: `TestChatGPTCallbackAnswersAnUnknownPathWithItsErrorPage`.

### D651

**A failed token request that sent no body reports the HTTP reason phrase.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/auth/oauth/openai-chatgpt.ts`:139
and `packages/ai/src/auth/oauth/openai-codex.ts`:125. Both build the error as
`... failed (${status}): ${text || response.statusText}`, so an endpoint that
answers with a bare status still names what went wrong. In JavaScript only the
empty string is falsy there, so a whitespace-only body is kept unchanged.

The port dropped that fallback in both readers, which made an empty-bodied
failure unreadable in different ways: `OpenAI OAuth token request failed (500): `
ended at the colon with nothing after it, and
`OpenAI Codex token exchange failed (500): 500 Internal Server Error` repeated the
number because it fell back to `response.Status` instead of the phrase. A
rejected request or a proxy in front of the token endpoint can return an empty
body, so this reached a user through the login path.

Both readers now call `tokenErrorDetail`, which returns the body when there is
one and otherwise the reason phrase from the response status line, falling back to
`http.StatusText` and finally `unknown error`. A body that arrives is reported
byte for byte, so the existing messages are unchanged.

Tests: `TestOpenAITokenErrorsNameTheReasonPhraseWithoutABody`.

### D652

**The OAuth callback pages carry the pinned revision's coloured logo.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/utils/oauth-page.ts` `LOGO_SVG`,
which `233f17440` ("fix(ai): use color Pi logo on OAuth pages") replaced with the
three-path coloured mark: `#F09082`, `#4D9ABF` and `#F1BE58` on one `800 800`
viewBox.

The port copied the earlier white two-path logo (three white fills, a
`fill-rule="evenodd"` compound path and spaced coordinates), so every browser
page a login shows was drawn with the superseded mark. The template, stylesheet
and HTML escaping around it already matched the reference byte for byte; only the
`<svg>` differed, by 10 bytes.

`TestOAuthPageHTML` could not catch it: it compared the page against the port's
own `oauthLogoSVG` constant, which is true for any value of that constant. The
regression test pins the reference's SVG text instead.

Tests: `TestOAuthPageUsesTheColouredLogo`.

### D653

**A failed first session write keeps the file unclaimed, so a later appearance is still seen.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/session-manager.ts`
`_persist`: the first write does `openSync(this.sessionFile, "wx")` and sets
`this.flushed` only after that open and the writes inside its `try` succeed. A
failure therefore leaves the manager still believing it has never created the
file, and the next `_persist` claims the path again.

The port tracks the same fact in `sessionWriteState.absent`, which
`SessionFileAppeared` reads from the replacement path after the queue drains.
`rewrite` cleared it before attempting the write, so the very first failure (a
missing directory, a full disk, a permissions error) left `absent` false for the
lifetime of that state. Two consequences, both silent:

- `SessionFileAppeared` could never report true again, so the rpcmode reopen in
  `rpcmode.go` never ran for that manager even when the outgoing session's last
  append created the path after the open. The comment there explains why that
  reopen exists (`upstream teardownCurrent finishes before createRuntime opens
  the file`, so the reference never sees a stale "absent" decision).
- The next save took the non-exclusive rewrite path instead of the exclusive
  claim, so it would overwrite a file created in the meantime rather than
  refusing it.

`absent` is now cleared only once the file has actually been claimed or written:
a successful exclusive claim, or a successful write on an already-claimed path.
A failed attempt leaves it set, so the next save claims again and
`SessionFileAppeared` stays truthful.

Tests: `TestFailedFirstWriteKeepsTheFileAbsent`.

### D654

**Folding a legacy `oldText`/`newText` into `edits` moves `edits` to the end.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/coding-agent/src/core/tools/edit.ts` `prepareEditArguments`: after
appending the legacy pair it returns `{ ...rest, edits }`. The spread keeps every
remaining key at its original position and then re-adds `edits` last, so the
prepared object's key order depends on the fold, not only on the caller's order.
The prepared JSON is what RPC `tool_execution_start` shows as the call's
arguments, and key order is observable there.

The port rebuilt the ordered key list by overwriting `edits` in place, which kept
it at its original index. Every case in
`TestPrepareEditArgumentsPreservesKeyOrder` happened to have `edits` last
already, so the difference never showed. A caller that sends `edits` before
`path` and also sends the legacy pair produced
`{"edits":[...],"path":"f"}` where the reference produces
`{"path":"f","edits":[...]}`.

The legacy fold now removes `edits` from the order before re-adding it, matching
`{ ...rest, edits }`. The non-legacy paths are unchanged: with no legacy pair
upstream returns `args` untouched, so `edits` keeps its index there, and
`{"edits":{"oldText":…,"newText":…},"path":"f"}` still keeps `edits` first.

Tests: `TestPrepareEditArgumentsMovesEditsLastWhenFoldingLegacyFields`.

### D655

**An invalid Meta device response prints the parsed body, not an empty object.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/auth/oauth/meta.ts`
`startDeviceAuthorization`: when the response lacks a device code, user code or
trusted verification URI it throws
``Invalid Meta device authorization response: ${JSON.stringify(json)}``, where
`json` is `readJson`'s result. `readJson` returns `null` for a body that is not a
JSON object and for one that fails to parse, so `JSON.stringify` renders `null`,
`[]`, `[1,2]` literally, and echoes a partial object's real fields.

The port decoded the body into a `map[string]any` initialised to an empty map,
so every non-object body printed `{}` and a body that parsed as `null` or an
array lost the only diagnostic the user gets for an unexpected response.

`metaDo`/`metaPostForm` now also return the parsed value, and
`metaParsedBodyJSON` renders it with `MarshalJSON` (an unparsed body is `null`,
matching `JSON.stringify(null)`). Callers that only read fields are unchanged.

Tests: `TestMetaInvalidDeviceResponsePrintsTheParsedBody`.

### D656

**A failed import removes the copy it made, so no stray session is left behind.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/coding-agent/src/core/agent-session-runtime.ts` `importFromJsonl`:
after copying the file into the session directory it opens the copy and calls
`assertSessionCwdExists`, and its `catch` does
`if (!sourceAlreadyStored) rmSync(destinationPath, { force: true })` with the
comment "drop the copy so a retry with a cwd override or a fork leaves no stray
file".

The port copied, opened, and then returned the cwd error without removing the
copy, so a session whose stored cwd no longer exists left a fresh JSONL file in
the user's session directory that nothing would ever open. `/import` retries then
took a numbered name (`name-1.jsonl`) where the reference reuses `name.jsonl`,
and the stray file appeared in the session list.

`importSessionWork` now removes the copy on that error, and only when it created
it: a source that was already stored in this session directory is the user's own
file and stays.

Tests: `TestImportCwdFailureRemovesTheCopy`.

### D657

**Every started shell is tracked, and each exit path kills the surviving trees.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/utils/shell.ts`:
`trackDetachedChildPid`/`untrackDetachedChildPid` maintain
`trackedDetachedChildPids`, `createLocalShellOperations` calls the first for
every spawn and the second in its `finally`, and `killTrackedDetachedChildren`
kills what remains. `interactive-mode.ts` calls it on all three exit paths:
`shutdown` (signal and interactive), `emergencyTerminalExit` and `uncaughtCrash`.

The port started each shell detached (its own process group, so a tree kill can
reach a command's background descendants) and killed that tree on abort and
timeout, but never at exit, and it wired no `KillDetachedChildren` hook at all:
`LifecycleOptions.KillDetachedChildren` was only ever set by tests. A `!`
command that left a server or a `sleep` in the background therefore outlived
pier, keeping its port and open files.

`coding` now keeps the same registry (`trackShellChild`/`untrackShellChild`, fed
by both the executor and the bash tool) and exports
`KillTrackedShellChildren`, which `app.go` installs as
`KillDetachedChildren`, so shutdown, emergency exit and an uncaught crash each
sweep it. `TrackedShellChildCount` is the diagnostics and test helper.

Tests: `TestKillTrackedShellChildrenSweepsARunningShell`.

### D658

**A rejected detached slot still applies the settings the reload committed.**

`/reload` reloads settings, keybindings and implicit project trust on the loop,
then asks for a detached slot for the MCP rebuild. `ReloadNow` writes those
changes to disk and into the live managers, so a rejected admission cannot roll
them back; the reference applies the reloaded settings on the same synchronous
path that reloads them, and only defers the extension/MCP half.

The port used to restore the editor and warn without reapplying, so the session
behaved per the new settings while the transcript, theme, output padding and
autocomplete kept the old ones until the next reload. The rejection path now
calls `ApplyReloadedSettings` before restoring, which is the state the reload
already committed.

Test: `TestReloadAppliesCommittedSettingsWhenDetachedWorkIsRejected`.

### D659

**The threads-unsupported check reads the error message, not the error body.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/api/anthropic-messages.ts` `sendThreadRequest` decides that an
endpoint cannot use message threads with
`errorCode === undefined && error.status === 400 && error.message.includes("thread")`.
The SDK builds `APIError`'s message from `error.error.message` alone
(`@anthropic-ai/sdk/core/error.js` `makeMessage`, which also stringifies a
non-string message), so a 400 whose body names the thread anywhere else, such as
`"param": "thread"`, does not turn threads off.

Pier grepped the raw JSON body, so any such body matched: it recorded a
`anthropic_thread_fallback` diagnostic, resent the full request, and turned
threads off for the session from an unrelated rejection. `anthropicErrorMessage`
now decodes `error.message` and applies the same `typeof === "string"` guard, so
a missing, non-string or unparsable message reads as none.

Test: `TestAnthropicMessageThreadsReadTheErrorMessageNotTheBody`.

### D660

**A `required` member must be a JSON string, not a value that decodes as one.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/api/constrained-sampling.ts` `makeJsonSchemaNodeStrict` rejects
`required` with `!Array.isArray(schema.required) || schema.required.some((key) => typeof key !== "string")`,
so a JSON `null` member is rejected whatever the schema's properties are.

Pier decoded the array into `[]string`, and `encoding/json` turns a `null` into
`""` without an error. A schema with a property named `""` therefore accepted
`"required": [null]` and sent it to the provider, which rejects the whole
request; with differently named properties the same input produced "required
contains an unknown property" instead of the real reason. `schemaRequiredMembers`
now requires each member's own JSON type to be a string, as `schemaTypes` does
for `type`, and reports the reference's message. A genuine `""` member is still
valid.

Test: `TestStrictSchemaRejectsANonStringRequiredMember`.

### D661

**A malformed schema is rejected, not a panic and not a hang.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/utils/validation.ts` `validateToolArguments` parses the arguments
and the schema with `JSON.parse`, which throws a catchable `SyntaxError` for
malformed text. The failure is a validation error either way.

Pier's `decodeSchemaValue` asserted the object key token without checking it and
kept looping after a failed `Decode`: `{"a":1,}` panicked with "interface
conversion: json.Token is nil, not string", and `[1,2` never returned, spinning
the calling goroutine forever. It also accepted trailing data, so `{}}` parsed as
`{}`. `decodeTokenValue` now returns an error and the outer loop stops on it,
the closing delimiter and EOF are required, and the caller maps a failure to the
zero value, which the existing "A schema must be an object or a boolean" check
reports.

Today's callers prepare their schemas through `JSON.parse`-equivalent paths
(`mcpToolParameters` re-marshals, and `Finish` reports malformed model arguments
through `ArgumentsError`), so this is a latent defect, not a live one. A panic
or an unbounded loop is still the wrong failure for untrusted bytes, and D563 and
D564 fixed the same class the same way: an error where the reference throws.

Test: `TestValidateToolArgumentsRejectsMalformedSchemas`.

### D662

**A non-object `imageConfig` serializes as an empty config, not an error.**

Reference: pi v1.5.2 (b4afdddf)
`@google/genai` `generateContentConfigToMldev` copies `imageConfig` only
`if (fromImageConfig != null)`, and `imageConfigToMldev` reads each member with
`getValueByPath`, which returns `undefined` when the value is not an object. So
`[]`, `"s"`, `0` and `true` produce `"imageConfig": {}` and send normally, while
`null` is dropped at the call site. Only the five Vertex-only members
(`personGeneration`, `outputMimeType`, `outputCompressionQuality`,
`imageOutputOptions`, `prominentPeople`) are rejected, and only a real object can
carry them.

Pier's decoder failed for every non-object, so an `onPayload` hook returning a
non-object `imageConfig` failed the request with "not an object" where the
reference sent it. `googleDeveloperImageConfig` now copies no members from a
non-object, which serializes as `{}`.

Test: `TestGoogleNonObjectImageConfigSerializesAsNoConfig`.

### D663

**A percent-encoded dot segment collapses like a literal one.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/api/azure-openai-config.ts` `normalizeAzureBaseUrl` serializes with
the WHATWG `URL`, and that parser decodes a percent-encoded dot before applying
the dot-segment rules: `new URL("https://h/a/%2e%2e/b")` is `https://h/b`, and
`/%2e/b` is `/b`.

Pier resolved dot segments on the escaped path, and its fast path skipped the
work when the escaped form held no `/.`, so `%2e%2e` and `%2e` survived into the
request URL. An operator-supplied `AZURE_OPENAI_BASE_URL` therefore sent the
request to a different path than the reference's, with a traversal carried
through to the endpoint. The resolver now runs on the decoded path.

Tests: `TestNormalizeAzureBaseURLResolvesEncodedDotSegments`.

### D664

**A `go` statement is never a loop-blocking finding; its body is a goroutine
finding.**

The package contract in `internal/uiblock/analysis.go` says traversal does not
follow `go` statements, because they run on another goroutine, and that
`FindGoroutines` reports a bare goroutine whose body blocks instead.

`Find` classified the callee before its `isGo` skip, so `go os.ReadFile(...)`
inside a UI-loop root was recorded as a syscall/io loop finding, and
`FindGoroutines` stayed silent: its goroutine check required a pier callee, and a
stdlib call is not pier. The pair was exactly backwards — the loop analysis
flagged work that runs elsewhere, and the advisory that exists for it reported
nothing. No instance exists in the tree today, so the failure was latent, but an
allowlist entry would have hidden the false positive permanently.

`Find` now skips every `go` statement before classification, and
`FindGoroutines` classifies a non-pier callee directly (still excluding Channel
and Sleep, which only block the caller).

Test: `TestGoToABlockingCallIsNotALoopFinding`.

### D665

**A deferred unlock holds its lock past the block it was written in, but not past
the function.**

The `internal/lockcall` contract says a deferred unlock "holds it to the end of
the function", and the fixture already pins the flat case (a `defer Unlock` in
the function body, callback after it, reported). `lockOp` returned the op
`"defer"` for a deferred unlock and `block` handled only `"lock"` and
`"unlock"`, so the deferred unlock was consumed and dropped: a lock taken and
deferred for release inside a nested block, then a callback after that block, was
never reported. Any helper that deferred its unlock inside a block and then ran a
callback after it escaped the gate.

The walker now carries the held set out of each statement and block. Because a
body that cannot fall through (an `if` that returns, a loop stopped by `break`)
must not leak its locks, propagation stops when a block ends in `return`, `goto`
or `panic`.

Probing the first version against the real tree caught the over-approximation
immediately: `(*pendingMessageQueue).drainDeferring` locks, defers, and returns
in its nil-predicate branch, and a later callback there was reported as running
under the lock. The whole-tree gate `TestNoCallbacksUnderLocks` reports no new
finding with the corrected rule.

Test: `TestDeferredUnlockInANestedBlockKeepsTheLockHeld`.

### D666

**A cancellation check runs only where the reference runs one.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/providers/cloudflare-auth.ts` `resolveValue` returns the
credential value before its first `signal.throwIfAborted()`, and `resolve` has no
entry or trailing check. A stored credential carrying the key and the account id
therefore resolves on an already-aborted signal; only a lookup that falls back to
the ambient environment can throw.

Pier checked the signal on entry to `cloudflareResolveValue`, on entry to
`cloudflareResolver`, and after the resolve. So a complete stored credential
failed with `context canceled` where the reference returned working auth, and the
abort also surfaced as an absent result (`nil, nil`) rather than an error.
`cloudflareResolveValue` now checks only on the ambient path and reports the
cancellation as an error, and `cloudflareResolver` has no entry or trailing
check. Verified against the pinned module over 16 combinations: credential
complete, credential missing an env field, empty key, no credential, each live and
aborted, for both providers.

Test: `TestCloudflareAuthResolvesACompleteCredentialDespiteAnAbort`.

### D667

**An explicit `min_prompt_tokens: null` still selects a tier.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/providers/openrouter-api.ts` `openRouterCost` skips an override
only when `override.min_prompt_tokens === undefined`, and the three `utc_*` fields
on `!== undefined`. A wire `null` therefore passes: the tier is kept, and
`calculateCost`'s `inputTokens > tier.inputTokensAbove` coerces `null` to `0`, so
every request matches it and the override rate applies.

Pier decoded the field into a `*int64`, where JSON `null` and an absent key are
both nil, so it dropped the tier and charged the base rate instead. The override
struct now records whether the key appeared; a present-but-null threshold becomes
a tier at `0`, matching the reference. The `utc_*` rejection stays keyed on a
present, non-empty value, which is what the reference's `!== undefined` does for
the non-null values a real document carries.

Test: `TestOpenRouterModelCostKeepsATierWithANullThreshold`.

### D668

**An empty Anthropic env variable counts as absent, because the reference tests
truthiness.**

Reference: pi v1.5.2 (b4afdddf)
`packages/ai/src/providers/anthropic.ts` `anthropicApiKeyAuth` reads each variable
with a truthiness test: `if (authToken)`, `if (apiKey)`, and
`if (!value) return undefined` for the three required federation ids. An empty
`ANTHROPIC_AUTH_TOKEN` therefore sends no `Authorization` header, an empty
`ANTHROPIC_OAUTH_TOKEN` falls through to `ANTHROPIC_API_KEY`, and an empty rule
id, organization id or token-file path abandons federation entirely.

Go's `Env(name)` reports an empty variable as present, so the port accepted all of
them: an empty auth token produced `Authorization: Bearer ` and shadowed a real
`ANTHROPIC_API_KEY` sitting behind it, and an empty federation id resolved
"workload identity federation" with a configuration the SDK cannot exchange. Each
branch now requires a non-empty value, and an empty optional workspace or service
account id is omitted rather than recorded.

Test: `TestAnthropicAPIKeyAuthRequiresNonEmptyFederationIDs`.

### D669

**A background query that timed out leaves the waiter queue, so the next query is
settled by its own reply.**

Reference: pi v1.7.0 (fb0fe823), `packages/tui/src/tui.ts`
`consumeTerminalColorResponse` pairs replies with
`pendingTerminalColorQueries[0]`. Pinned pi has no blocking OSC 11 query at all;
`QueryBackground` is pier's own helper (D307), reached from `tui/render.go`. It
still has to keep that pairing honest.

On timeout the query set its `settled` flag but stayed in
`pendingOSC11Queries`, so the next reply was dequeued to a waiter that had
already given up and discarded. The query that was actually listening then never
settled: it returned `ok=false` with a zero colour and left its own entry behind
in turn, so every query after one silent timeout was offset by one. Two fixes:
the timeout removes its own waiter, and the reply path skips an expired waiter
before pairing.

Test: `TestTimedOutBackgroundQueryLeavesTheQueue`.

### D670

**`GetTerminalTheme` reports the terminal's current classification, not a value
captured when the controller was built.**

Reference: pi v1.7.0 (fb0fe823)
`packages/coding-agent/src/modes/interactive/theme-controller.ts:165`
`getTerminalTheme()` returns the module-level `getTerminalTheme()`, which
`theme.ts:639` computes from the colours and scheme reported so far. Every
caller therefore sees the latest report, whichever path delivered it.

The port kept a `terminalTheme` field that only the auto-theme paths refreshed.
The standalone OSC 11 listener stores a background colour without going through
the controller, so after such a reply the field still held the startup value
while the global had changed: `GetTerminalTheme()` returned `"dark"` while the
terminal reported light. That value becomes `config.TerminalTheme`, which the
settings selector uses to pick the active automatic theme, so the Theme submenu
highlighted the wrong one. The method now reads the global, as upstream does.

Test: `TestGetTerminalThemeFollowsTheTerminalReport`.

### D671

**An ASCII search takes a literal scan instead of a Unicode case-folding
regexp.**

Reference: pi v1.7.0 (fb0fe823) `packages/tui/src/alt-screen-search.ts:118`
builds `new RegExp(escapeRegExp(normalizedQuery), "giu")` and walks
`corpus.text.matchAll(expression)`. JavaScript folds ASCII case with a byte
table, so a 372 KB transcript costs it 1.55 ms for a query with 12 000 hits. Go's
`(?i)` on a non-ASCII pattern is a Unicode fold and cost **13 ms** on the same
corpus, inside the render loop: `updateSearchQuery` sets the query and requests a
render, and `refreshSearchLocked` (`tui/altscreen.go:842`) runs the search from
`doRender` on every frame, so each keystroke that changes the query paid it. That
is ~9x the reference, and 11 ms at 2 000 rows, 55 ms at 10 000.

`findFoldIndexes` now scans literally when both the corpus and the query are pure
ASCII, which is exactly equivalent because ASCII folding is a byte map with no
Unicode special cases, and falls back to the folded pattern otherwise. Any
non-ASCII byte keeps the old path, so the Kelvin sign, dotted I, final sigma,
sharp S and ligature cases behave as before.

Measured on a 2 000-row transcript: per keystroke **5.78 ms → 0.36 ms**, 16x
faster and 4x faster than the reference's 1.55 ms on the equivalent corpus. The
unchanged upstream golden corpus (`tui/testdata/altsearch_golden.txt`, including
its CJK, emoji, wide-column and grapheme cases) and a 23-pair non-ASCII
differential against `(?i)` both pass byte for byte.

Test: `TestAltScreenSearchASCIIQueryUsesALiteralScan`. That test again asserts the
fast path with `foldCompilations`, a counter, after a wall-clock assertion
(`< 2 ms`) failed on a loaded CI runner; the measurement above is this row's
record, so the test checks the mechanism instead of repeating the timing.

### D672

**A failed implicit-trust save after `/reload` reports a warning, not an error.**

Reference: pi v1.7.0 (fb0fe823) `interactive-mode.ts:5592`
`maybeSaveImplicitProjectTrustAfterReload` catches a trust-store failure and
calls `this.showWarning(...)`, which appends `Warning: <message>` in the warning
colour with one column of padding (`interactive-mode.ts:4913`).

`TrustCrashWiring` exposed only `ShowError`, so both failure paths rendered
`Error: Could not save project trust after reload: ...` in the error colour. The
reload itself had succeeded; only the implicit decision was skipped, so labelling
it an error overstated what went wrong. The struct now carries `ShowWarning`,
both paths go through `warnTrustSave`, and `app.go` wires it to
`app.showWarning`. `warnTrustSave` falls back to `ShowError` when no warning seam
is installed, so an embedder that only sets `ShowError` still sees the message.

Test: `TestImplicitTrustSaveFailureIsAWarning`.

### D673

**A model-catalog refresh is reported as a timeout only when this caller's own
deadline expired.**

Reference: pi v1.7.0 (fb0fe823) `interactive-mode.ts:5516` tests
`result.aborted && timedOut`, where `timedOut` is set only by the 15-second timer
it starts around `refreshModelCatalogs`. Any other abort therefore falls through
to the `result.errors.size` branch.

The port folded the abort into the timeout signal
(`timedOut := refreshCtx.Err() == context.DeadlineExceeded || result.Aborted`),
so a refresh aborted for an unrelated reason told the user
"Model refresh timed out; searching cached models." Two such reasons exist:

- `ModelCatalogRefreshCoordinator` runs the shared refresh on its own background
  context and cancels it when the last waiter gives up, so a refresh aborted by
  another caller is reported to every other waiter as `Aborted` with no error.
- `/model` may be invoked with an already-cancelled parent context, which
  `ai.Models.Refresh` reports the same way.

Neither is a timeout, and neither produced a warning upstream. `timedOut` now
tests only `refreshCtx.Err() == context.DeadlineExceeded`, matching the timer.

Test: `TestHandleModelCommandReportsOnlyItsOwnTimeout`.

### D674

**A slice-backed component still compares as the same value, so removing it
works.**

Reference: pi v1.7.0 (fb0fe823) compares components with `===`, which is total
for every value. Go's interface `==` panics when both operands share a
non-comparable dynamic type, and the transcript has exactly one: a
`[]string` with a value receiver (`coding/interactive/toolframes.go`).

D627 gave the container's render cache a `recover` that reads such a panic as
"this child changed", which is the safe answer there: the frame is rebuilt. The
same reading is wrong for identity. `sameComponent` is also what `Container.RemoveChild`,
`Box.RemoveChild`, `Find`, `Contains` and `IsOverlayComponent` use, and they
routinely receive the very component that was added. A dismissed panic made
every one of them miss it. Reproduced through a real caller:
`CustomMessageComponent.rebuild` removes the component an extension's renderer
returned before adding the next, so a renderer returning a slice-backed value
grew the message by one child on every rebuild and again on each expand/collapse
toggle (2, 3, 4 children for one message).

`sameComponent` now checks the interface's dynamic type for comparability and
compares directly when it is, and otherwise falls back to `sameSliceBacked`, which
matches a slice's data pointer, length and capacity. Two slices over the same
array with different lengths or capacities stay distinct, so a prefix is not
confused with its whole.

Measured, the added type check costs 0.9 ns per call on the comparable fast path
(7.9 ns to 8.8 ns), against 1.4 ns for the `defer`/`recover` shape I tried first.
D627's rejection of `reflect` stands for what it measured: that path calls the
comparison once per child per render, and its alternative was a full
`reflect.TypeOf(...).Comparable()` walk, 28% slower. This one runs only on the
identity paths and reads the same type word once per component.

Test: `TestCustomMessageRebuildReplacesASliceBackedComponent`.

### D675

**Every countdown tick repaints the owner loop.**

Reference: pi v1.7.0 (fb0fe823)
`components/countdown-timer.ts` runs, inside its one-second interval:
`this.remainingSeconds--; this.onTick(...); this.tui?.requestRender();`. The
render request is the timer's own, issued after the callback, so a callback that
only stores text still gets its new second painted.

The port posts the tick through its host and never asked for a render. Both real
callers' `onTick` mutate text alone (`Loader.SetMessage` and `Text.SetText`
invalidate their caches but request nothing), so the visible digit stopped
changing: a retry indicator kept "in 15s..." and the extension selector's
"closing in Ns" froze while the count still ran down. Probed with a host that
counts render requests: **0 renders** across the ticks.

`CountdownTimerHost` now optionally exposes `RequestRender`, and the timer calls
it after each tick, in the reference's order. `countdownHostAdapter` gained the
method (its `ui` field is named, not embedded, so it was not promoted), and the
retry path already passes a `tui.TUI`, which has it. A host that cannot request a
render keeps the previous behaviour.

Test: `TestCountdownTimerRequestsARenderOnEveryTick`.

### D676

**`/tree` opens with the saved filter mode and the entry it was re-opened on.**

Reference: pi v1.7.0 (fb0fe823) `interactive-mode.ts` `showTreeSelector` reads
`const initialFilterMode = this.settingsManager.getTreeFilterMode();`, hands it
to `TreeSelectorComponent`, and re-opens with `showTreeSelector(entryId)` after a
cancelled summarization, so the entry the user picked stays selected.

The port's `ShowTreeSelector(ctx, initialSelectedID, hasInitial)` accepted both
inputs and dropped them: the build passed `nil` for the selection and hardcoded
`FilterDefault`. Two user-visible consequences. The `/settings` selector writes
`treeFilterMode` and the setting round-trips through `SettingsManager`, but
`/tree` ignored it, so a saved `no-tools`/`user-only`/`labeled-only` filter was
lost on every open. And after a cancelled summarization the re-open selected the
current leaf instead of the entry the user had picked, losing their place.

Both are now read on the owner loop with the rest of the wiring (not inside the
worker's `build`, which runs off-loop and must describe the session `/tree` was
issued on) and passed to `NewTreeList`. An empty selection keeps the current
leaf, and `hasInitial` gates the override so the production entrances that pass
`""` are unaffected.

Test: `TestTreeSelectorOpensWithTheSavedFilterMode` and
`TestTreeSelectorPreselectsTheRequestedEntry`.

### D677

**A scoped-model toggle keeps the row it was made on selected.**

Reference: pi v1.7.0 (fb0fe823) `components/scoped-models-selector.ts` `refresh()`
ends with `this.selectedIndex = Math.min(this.selectedIndex, Math.max(0,
this.filteredItems.length - 1));` — a clamp, in both branches, whether or not a
search query is typed.

The port reset the index to `0` whenever a query was active, citing a "#12245"
rule it does not implement anywhere else either. `refreshList` runs after every
toggle, enable-all, clear-all and provider toggle, so with a search active the
row the user had just acted on jumped to the top of the filtered list, and the
next `↑`/`↓`/toggle hit a different model than the one on screen.

The index is now clamped, never reset, which is what the reference does. Without
a query the behaviour is unchanged (the clamp was already the other branch).

Test: `TestScopedModelsSelectorKeepsTheToggledRowSelected`.

### D678

**A key repeated in an MCP call's JSON is one argument, not two.**

Reference: pi v1.7.0 (fb0fe823) `core/tools/render-utils.ts`
`formatToolCallWithArgs` renders `Object.entries(args)`, and `args` reaches it
through `JSON.parse`. A parsed JS object cannot hold a repeated key: the last
value wins at the first key's position, so `{"b":"x","a":1,"a":2,"c":true}`
renders `b="x" a=2 c=true`.

The port decoded the call with `json.Decoder`, appended the key once per
occurrence and looked the value up in a map, so the header emitted the same pair
twice: `b="x" a=2 a=2 c=true`. The call's arguments are provider tool-call JSON,
so a server that emits a duplicated key produced a header a user reads as two
distinct arguments. The key is now recorded only on its first occurrence, which
reproduces JS object semantics: the last value at the first position (verified
against Node on nine shapes, including a nested object, an unknown-case
neighbour, an empty key and repeated array-index keys).

Test: `TestMcpToolCallShowsEveryArgument`.

### D679

**A theme palette index may be spelled as a JSON float.**

Reference: pi v1.7.0 (fb0fe823)
`modes/interactive/theme/theme-schema.ts:14-31` declares a color value as
`Type.Union([Type.String(), Type.Integer({minimum: 0, maximum: 255})])`. JSON
Schema's `integer` is any number whose value is integral, so `1.0`, `2.0` and
`1e2` are valid palette indices and `1.5` is not; typebox's compiled check
confirms all four answers.

`ColorValue.UnmarshalJSON` decoded the numeric arm straight into a Go `int`,
which `encoding/json` refuses for any spelling carrying a fraction or an
exponent. A theme written by a JS producer (where `JSON.stringify(1.0)` is `1`
but a hand-edited or generated file may still carry `1.0` or `1e2`) was
therefore rejected, and the failure surfaced as the whole-document error
`Invalid theme "…": expected an object with a "colors" map.` rather than as
anything about the offending value.

The numeric arm now decodes as a `float64` and requires an integral value, so
`1.0`, `2.0`, `1e2`, `1E2` and `0.0` become palette indices while `1.5`, `true`
and `null` are still refused. The `0..255` bound check in `ValidateThemeJSON`
reads the resulting `Index` and is unchanged.

Test: `TestThemeValidationAcceptsIntegralFloatsAsPaletteIndices`.

### D680

**A streaming write preview re-highlights every line after a theme switch.**

Reference: pi v1.7.0 (fb0fe823) `core/tools/renderers/write.ts` keeps no
cross-frame highlight cache: every `render` re-highlights the current content
with the current theme, so a theme switch is simply the next render's input. The
cache is pier's (D238), added because re-highlighting a 2000-line write call cost
31 ms per frame.

`updateWriteHighlightCacheIncremental` extends that cache by re-highlighting only
the first `writePartialFullHighlightLines` (50) lines on each streamed delta,
which is what keeps a streaming call cheap. It invalidated on a language change,
a path change and a non-prefix rewrite, but **not** on a theme change, so every
line past the 50-line prefix kept the previous theme's colors for the rest of the
stream. The complete-args path already compared `cache.theme` to `CurrentTheme()`
(`TestWriteCallRebuildsHighlightAfterAThemeChange`), so the same document could be
correct after completion and wrong while it streamed.

Reproduced with a 60-line `write` call streamed in two deltas across an
`InitTheme("dark")` → `InitTheme("light")` switch: line 55 held
`\x1b[38;5;176mpackage`-family colors from the dark theme while a fresh rebuild
of the same text gave light's. The comparison now treats a theme change as a
cache miss and rebuilds the whole cache, which is what the complete path already
did.

Test: `TestWriteCallStreamingRebuildsHighlightAfterAThemeChange`.

### D681

**A catalog refresh's provisional auth entry is written for a virtual-only provider.**

Reserved: no code change accompanies this row yet. It records the predicate bug
found in pass 85 so the next reader does not have to rediscover it. It is kept
numbered-and-adjacent to D682 only because both were found after D680; neither
cites a test, and `internal/docscheck` accepts a row without a `Test:` line as
long as no Go source cites it.

Reference: pi v1.7.0 (fb0fe823) `core/model-runtime.ts:1016` tests
`!this.recomposeProvider(providerId)`, and `recomposeProvider` (lines 299-306)
returns the **unwrapped** provider, `undefined` when no built-in / models.json /
extension layer defines the id. So the predicate means "is there a real provider
behind this id", and a provider that exists only because of virtual models gets a
provisional `{type: "api_key", source: "virtual"}` entry before its
`void`-ed refresh lands.

`coding/modelruntime_virtual.go` tests `r.models.GetProvider(providerID) != nil`
*after* `recomposeProvider`, which has just installed the virtual-wrapped
provider, so the answer is always true and the block is dead (probed `true` for
`novelrx`, `anthropic` and `openai`). No behaviour is lost today because
`RegisterVirtualModel` then calls `queueAvailabilityRefresh`, which runs
synchronously and rebuilds the same snapshot from a network-free `CheckAuth`; both
predicates converge on `auth` present and `configured` true. If that refresh is
ever made asynchronous to match the reference's `void`, the dead block becomes a
real gap.

### D682

**An oversized OSC color channel becomes a zero channel, not a NaN one.**

Reference: pi v1.7.0 (fb0fe823) `packages/tui/src/terminal-colors.ts:27-33`
computes `Math.round((parseInt(channel, 16) / (16 ** channel.length - 1)) * 255)`.
For a channel of 256 or more hex digits `16 ** len` overflows to `Infinity` and so
does `parseInt`, so the quotient is `NaN`, `Math.round(NaN)` is `NaN`, and the
reference returns that `NaN` as the channel — a reply with a defined `rgb` object,
whose channel `JSON.stringify` renders as `null`.

Pier's `RgbColor` holds `int` channels, so `NaN` is not representable and
`parseOscHexChannel` returns the zero sentinel. The reply still parses, which is
the important half and is pinned. The consequence is only visible one layer up:

| channel length | reference channel | pier channel |
|---|---|---|
| 255 (still finite) | 255 | 255 |
| 256, 320, 400 | `NaN` | 0 |

With a zero background, `coding/interactive.TerminalAppearance` reports `"dark"`;
with the reference's `NaN` every comparison in its contrast chain is false and it
falls through to `"light"`. So a terminal that reports an absurdly long colour
channel gets the opposite detected theme. No single integer is faithful: `255`
reproduces `"light"` for `NaN` in the R or G position but not the B position, and
every other value fails at least one position, while each channel is parsed
independently, so a constant substitute cannot match. Fixing it properly means a
nullable channel type, which is a wider change than the input warrants: a real
terminal sends one to four hex digits per channel, and 256 overflows a double.

Tests: `TestParseOscColorResponseToleratesALongChannel` pins the `(0, true)`
sentinel and the 255-vs-256 boundary; its comment previously claimed the value
was "clamped", which no code did.

### D683

**An empty model id suppresses the read card's image warning.**

Reference: pi v1.7.0 (fb0fe823) `core/tools/renderers/read.ts:118-121` reads
`const unsupportedBy = result.details?.imageUnsupportedByModel` and then tests
`unsupportedBy ? ... : ""`. That is JavaScript string truthiness, so the detail
being present with an **empty** value renders no warning at all.

Pier tested the detail pointer for nil, so a present-but-empty id printed
`[ does not support images; it saw a placeholder instead]` with a blank name.
The port now tests the string as well. The detail itself is still written for an
empty id, because `core/tools/read.ts:293` and `coding/tools_fs.go:270` both store
whatever `model.id`/`model.ID` holds; only the renderer's gate differs.

Reachable: a models.json custom model may carry `"id": ""`. Neither side
validates it (`provider-composer.ts:235` copies `definition.id` straight through,
as does `coding/providercomposer.go:326`), so selecting that model and reading an
image stores `imageUnsupportedByModel: ""`.

Test: `TestReadCardStaysQuietWhenTheModelIDIsEmpty` in
`coding/interactive/toolrenderer_read_test.go`.

### D684

**SIGSTKFLT and SIGPWR keep Node's names by living in a platform-gated map.**

Reference: pi v1.7.0 (fb0fe823) reports a child's death through Node's
`child.signalCode`, which libuv fills by reverse-looking-up its own signal table
(the same one behind `os.constants.signals`). On Linux that table names signal 16
`SIGSTKFLT` and signal 30 `SIGPWR`. Probed a real child on this machine:

```
node -e 'spawnSync("sh",["-c","kill -16 $$"]).signal'  -> "SIGSTKFLT"
node -e 'spawnSync("sh",["-c","kill -30 $$"]).signal'  -> "SIGPWR"
```

Pier's `platformSignalNames` lives in `coding/processsignal_unix.go` under one
`//go:build unix` tag, but `syscall.SIGSTKFLT` and `syscall.SIGPWR` are **not
defined on darwin, freebsd or windows** (verified per target), so neither could be
named there and both fell back to Go's prose:

| signal | reference | pier before |
|---|---|---|
| 16 | `SIGSTKFLT` | `stack fault` |
| 30 | `SIGPWR` | `power failure` |

That string reaches `coding/rpcclient/client.go:663`'s
`Agent process exited (code=null signal=...)` and
`coding/interactive/externaleditor.go:107`. A child killed by either signal
reported prose where upstream reports the Node name.

The fix splits the two names into a tagged pair of twins:
`coding/processsignal_extra_linux.go` (`//go:build linux || android`) holds them,
`coding/processsignal_extra_other.go` (`//go:build !linux && !android`) declares
the map empty, and `ProcessSignalName` consults the second map after the shared
one. Both constants were confirmed to exist on linux/amd64, linux/arm64 and
android/arm64 and to be absent on windows/{amd64,arm64} and darwin/{amd64,arm64};
all six CI targets build.

Test: `TestProcessSignalNameUsesNodeNamesOnLinux` in
`coding/processsignal_linux_test.go` (the file is tagged `linux || android`
because it names the two Linux-only constants; the CI suite runs it on Linux).

### D685

**A web URL's query is percent-encoded with WHATWG's set, not left raw.**

Reference: pi v1.7.0 (fb0fe823) `utils/web-url.ts:9` returns
`new URL(value).href`. The WHATWG serializer runs a component-specific encode
set over the query, which percent-encodes a space, `"`, `<`, `>` and every
non-ASCII rune, while deliberately leaving `|`, `^`, backtick, `+`, `%` and `/`
alone. Probed against the pinned module:

| input | reference | pier before |
|---|---|---|
| `https://x/?q=a b` | `https://x/?q=a%20b` | `https://x/?q=a b` |
| `https://x/?q=é` | `https://x/?q=%C3%A9` | `https://x/?q=é` |
| `` https://x/?q="<>` `` | `` https://x/?q=%22%3C%3E` `` | raw |
| `https://x/?q=a+b` | unchanged | unchanged |
| `https://x/?q=a\|b` | unchanged | unchanged |

Go's `url.Parse` accepts a raw space and a raw non-ASCII byte in the query, so
`WebURL` returned them as-is. That string is what
`coding/interactive/logindialog.go` prints and what
`coding.OpenBrowser`/`xdg-open` receives, so the browser got an unnormalized URL
and the dialog showed one that differed from upstream's.

The fix adds `whatwgEncodeQuery`, applied to `normalized.RawQuery`. `RawQuery` is
the *undecoded* query, so a percent-escape already in the input is never
double-encoded — verified on `%20`, `%C3%A9`, `%25`, `%zz` and `100%`, all of
which the reference also leaves untouched. The fragment needs no change: Go's
`URL.String()` already encodes it, and probed `https://x/#a b` agreed with the
reference on both sides.

The rest of `WebURL`'s documented gaps stand and are unchanged: pier rejects
`https:x/y`, `https:/x/y` and `https://x/%zz`, which the WHATWG parser accepts,
and keeps host case and a default port (`https://x:443/`) where the reference
lowercases and drops them. Every such difference fails closed — the browser opens
nothing where the reference opens something, and on every input both accept the
hosts agree — so it is a strictness gap, not a security one.

Test: `TestWebURLEncodesTheQueryLikeWHATWG` in `coding/weburl_test.go`.

### D686

**A startup timing is the difference of two floored milliseconds.**

Reference: pi v1.7.0 (fb0fe823) `core/timings.ts:84-93`:

```ts
const now = Date.now();          // an integer millisecond
timingNamespace.timings.push({ label, ms: now - timingNamespace.lastTime });
timingNamespace.lastTime = now;
```

Both endpoints are already floored, so each recorded mark is the difference of
two integers. Pier stored a raw `time.Time` and recorded
`now.Sub(lastTime).Milliseconds()`, which truncates the **difference** instead.
The two agree only when both endpoints share a fractional part; otherwise the
floored-of-difference is one short:

| absolute marks | reference | pier before |
|---|---|---|
| 1.2 ms, 10.0 ms, 10.9 ms, 11.0 ms | `[1, 9, 0, 1]`, total 11 | `[1, 8, 0, 0]`, total 9 |

Production reads `time.Now()`, whose nanosecond resolution makes nearly every
mark straddle a millisecond boundary, so the printed `PI_TIMING=1` startup table
was systematically a millisecond or two short per mark.

The fix truncates both endpoints to the millisecond before subtracting, matching
`Date.now()`. `ResetTimings` keeps storing the raw time; the first `Time` truncates
both sides anyway, so the initial mark is still 0.

This is a divergence in the *port's* favour to record rather than a behaviour
copied from upstream: the reference's arithmetic is the correct one here, and
pier now reproduces it. The row exists because the old behaviour was reachable
and someone reading the two implementations side by side would otherwise assume
they agree.

Test: `TestTimingsMatchesDateNowFlooring` in `coding/timings_test.go`.

### D687

**A custom session entry takes the configured output pad.**

Reference: pi v1.7.0 (fb0fe823) `modes/interactive/components/custom-entry.ts:19`
takes `outputPad = 1` as its third constructor argument, stores it, exposes
`setOutputPad` (line 38) and puts it on the panic-fallback `Box` (line 57);
`interactive-mode.ts:4084` passes `this.outputPad`.

Pier's `NewCustomEntryComponent` took only `(entry, renderer)`, so the pad could
not reach it and a custom entry whose renderer threw always drew its
`[<type>] renderer failed: …` box at one space of left margin, whatever the
user's `outputPad` setting was. `outputPad` is a real setting here too
(`coding/settingsmanager.go:570`) and `DisplayOptions.OutputPad` already carried
it to the transcript, so only the component was missing it.

The constructor now takes the pad (a negative value keeps the default of 1), the
component exposes `SetOutputPad`, and the fallback Box uses it —
`coding/interactive/transcript.go:318` passes `r.Display.OutputPad`. The
renderer's own component is unchanged, matching upstream, where `outputPad`
reaches nothing but the fallback box: an earlier version of this fix also tried
to pad the renderer's output and was wrong to.

Test: `TestCustomEntryTakesTheConfiguredOutputPad` in
`coding/interactive/components_test.go`.

### D688

**A tool result that pre-renders nothing leaves no exported member.**

Reference: pi v1.7.0 (fb0fe823) `core/export-html/index.ts:208-224` builds the
pre-rendered map and writes a result entry only inside `if (rendered)`:

```ts
const rendered = toolRenderer.renderResult(...);
if (rendered) {
	renderedTools[msg.toolCallId] = { ...existing, resultHtmlCollapsed: rendered.collapsed, resultHtmlExpanded: rendered.expanded };
}
```

`tool-renderer.ts` catches a throwing renderer and returns `undefined`, so a
result that renders nothing leaves the tool-call id **absent** and the page falls
back to its own structured rendering.

Pier created `rendered[typed.ToolCallID] = &renderedToolHTML{}` first and filled
it afterwards, so an empty result left `"<id>":{}` in the exported JSON — a member
the reference never writes. Verified against a transcription of the reference's
`preRenderCustomTools`: `{"c1":{"callHtml":"<span>call</span>"}}`, no `c1` key at
all when only the result renders nothing.

Reachable without any failure: an MCP result with no text is rendered as an
emptied container (`coding/interactive/toolrenderer_mcp.go:69-71`), whose
`Render` is blank, so `trimBlankRenderedLines` gives `[]` and `AnsiLinesToHTML`
gives `""`. A plain error reply, or a tool that returns nothing, is enough.

The result branch now skips the id when both the collapsed and expanded renders
are empty. A **call-only** entry is still kept — verified that a call with no
result exports its `CallHTML` (341 bytes) with an empty result, and that adding an
empty result afterwards does not drop it.

Test: `TestExportedToolHTMLOmitsAResultThatRendersNothing` in
`coding/interactive/exporthtml_test.go`.

### D689

**The resume command prints the agent directory as an absolute path.**

Reference: pi v1.7.0 (fb0fe823)
`packages/coding-agent/src/modes/interactive/interactive-mode.ts:357-373`
(`getResumeArgs`) pushes `resolvePath(getAgentDir())`. `getAgentDir()` only
expands a tilde, so a relative `PI_CODING_AGENT_DIR` reaches `resolvePath`
still relative and is resolved against the process's cwd.

Pier printed `coding.GetAgentDir()` as-is, so `PI_CODING_AGENT_DIR=rel/agent`
produced `pier --agent-dir rel/agent --session …`. `--agent-dir` on the command
line is already absolutized by `coding.ApplyAgentDirArg`, so only the
environment variable reached this gap. The command is printed for the user to
copy, and a relative `--agent-dir` would open a second profile beside whatever
directory it is pasted in, not the one the session belongs to.

Fixed by resolving the directory with `filepath.Abs` in `resolvedAgentDir`,
leaving the value unchanged if the cwd cannot be determined, which is what
`resolvePath` does in that case.

Test: `TestFormatResumeCommandResolvesARelativeAgentDir` in
`coding/interactive/interactivemode_test.go`.

### D690

**The loop-blocking gate classifies `encoding/json/v2` as CPU-bound JSON.**

`internal/uiblock` decides whether a call blocks by name: a table of blocking
functions plus a map from package path to kind. `encoding/json/v2` is a separate
package path from `encoding/json`, so none of the v1 entries matched it and no
package-level rule covered it. A UI root that decoded with `jsonv2.Unmarshal` and
nothing else produced **zero** findings — verified with a two-line fixture — even
though decoding is exactly the CPU-bound class the package header names.

This was live, not hypothetical: pier reads session lines with
`jsonv2.Unmarshal` (`coding/session_store.go:1040`) and messages with
`jsonv2.Unmarshal` (`ai/messages.go:23`). The one loop path the gate did report
through that code reached `coerceSessionTimestamp`'s *retry* through the v1 API,
not the primary v2 decode above it, so the finding that existed was measuring the
fallback rather than the work. Any v2 decode added directly to the loop would
have passed silently.

Both calls are added, since v2's `Marshal` also returns `(bytes, error)`.
`jsontext.Decode`/`Encode` (the streaming v2 API) are not in the table; pier does
not call them, and adding them without a caller would be unverified.

Test: `TestAnalysisFindsBlockingPaths` in `internal/uiblock/analysis_test.go`,
whose `V2Surface.Invalidate` decodes with `jsonv2.Unmarshal` alone. Without the
two entries the fixture reports 11 findings and the test wants 12.

### D691

**A suspended process ignores SIGINT until it resumes.**

`handleCtrlZ` registers `process.on("SIGINT", ignoreSigint)` before sending
SIGTSTP and removes it in both the SIGCONT handler and the catch
(`modes/interactive/interactive-mode.ts:4727-4737`, v1.7.0 fb0fe823). A Ctrl+C
aimed at a backgrounded job would otherwise terminate it: the whole process
group receives SIGINT, and pier installs no SIGINT handler of its own, so the
default action applied. `suspendProcess` now subscribes a sink to SIGINT for the
duration of the suspension and releases it on resume and on the failed-suspend
path, so Ctrl+C is discarded while stopped and works again after `fg`. Measured
with a real child process in its own session: without the ignore, SIGINT while
suspended ends it with `signal: interrupt`; with it, the process survives and
exits 0.

`Test: TestSuspendIgnoresSigintUntilResumed`

### D692

**The browser launcher detaches on Windows too, unlike the clipboard helper.**

Reference: pi v1.7.0 (`fb0fe823`), `utils/open-browser.ts:24` spawns with
`detached: true` unconditionally, while `utils/clipboard-command.ts:19` passes
`detached: process.platform !== "win32"`. The port ran both through one
`detachHelperCommand`, whose `!unix` twin is a no-op that cites the clipboard's
exemption, so the browser launcher lost its Windows detachment: it shared pier's
console control group, and Node's `detached` also keeps a child alive after the
parent exits, which a login flow that opens the browser and then quits needs.
`OpenBrowser` now calls a dedicated `detachBrowserCommand`: `setsid()` on unix as
before, and `CREATE_NEW_PROCESS_GROUP` on Windows (Node's `detached` sets
`UV_PROCESS_DETACHED`, which libuv turns into that flag; `syscall` exposes no
`CREATE_*` constants on Windows, so the value is written out). The clipboard
helper keeps its exemption, so the two rules are no longer merged. The win32 half
is compiler-verified only, because CI has no Windows runner; the unix twin is
executable.

Test: `TestOpenBrowserDetachesIntoItsOwnSession`

### D693

**The daxnuts easter egg is not ported: the pin removed it.**

Reference: pi v1.7.0 (`fb0fe823`) has no daxnuts reference anywhere —
`git show 1c1e9c0ef` (`feat(coding-agent): remove daxnuts easter egg`) is an
ancestor of the pin, and that commit deletes
`src/modes/interactive/components/daxnuts.ts` (164 lines), its
`components/index.ts` export and the sixteen-line trigger that mounted it from
the model selector. Its CHANGELOG names this exact behaviour: "Removed the
daxnuts easter egg shown when selecting `opencode/kimi-k2.5`". The port still
carried the component, its 32x32 RGB hex payload, the 80 ms / 25-tick scanline
reveal, and two live call sites (`newModelWiring`'s `OnModelSelected` and the
login path's `OnAuthenticated`), so selecting that model still appended a spacer
and a "Powered by daxnuts" card that upstream no longer shows. Everything is
removed: the component and its two animation tests, the `daxnutsRGBHexData`
literal, `HandleDaxnuts` / `CheckDaxnutsEasterEgg`, and both triggers. A stale
comment on `OnModelSelected` had even said "the pin dropped the egg" while the
call beneath it stayed. Armin, the first-time-setup and the announcement eggs are
unchanged; they still exist upstream.

Test: `TestDaxnutsTriggerIsGoneAfterThePin`

### D694

**Every session replacement inherits the outgoing manager's write queue.**

Reference: pi v1.5.0 (`f9a26365`),
`packages/coding-agent/src/modes/interactive/interactive-mode.ts` replaces the
session by constructing a new `SessionManager` and assigning it to the field;
its writes are synchronous, so there is no queue to carry over. Pier's session
writes run on an `offloop.Queue` belonging to the UI owner, and every
replacement path (`switchSession`, `sessionNew`, `/import`, fork) builds a fresh
manager through `OpenSession`/`NewSessionManager`. A fresh manager would start
with a nil queue and silently fall back to synchronous writes on the UI thread,
so each path re-wires the outgoing manager's queue with `SetWriteQueue` before
the replacement runs and drains it first in `teardownCurrentSession`. The drain
happens while the outgoing session is still bound, because a queued write that
ran after the replacement would target a session that is gone.

Reproducer: `TestSwitchSessionKeepsTheWriteQueue` installs a queue on the
starting manager, switches sessions, and fails if the replacement's queue is
not that same queue; `TestSessionNewKeepsTheWriteQueue` covers `sessionNew`,
since the guard is in the shared replacement path rather than in `switchSession`
alone.

Test: `TestSwitchSessionKeepsTheWriteQueue`

### D695

**A fractional `outputPad` is not zero, so it leaves the default padding.**

Reference: pi v1.7.0 (`fb0fe823`), `core/settings-manager.ts` `getOutputPad`
returns `this.settings.outputPad === 0 ? 0 : SETTINGS_DEFAULTS.outputPad`. The
test is exact equality with zero, so a hand-edited `settings.json` holding `0.4`
or `-0.5` is **not** zero and the reference answers with the default `1`.

Pier stores the member in a Go `*int`, and `decodeIntegerAsFloat` accepted any
in-range JSON number by truncating toward zero, so every fraction below 1 became
`0` and the getter then returned the zero padding the user never asked for. The
three D546 members floor deliberately because their getters use the value as a
count; `outputPad` is not one of them and its getter cannot represent a
fraction at all. `outputPad` therefore rejects a fractional number like any
other value the field cannot hold, which leaves the default `1`, while `0`,
`0.0`, `-0` and an integral float still decode to their exact value.

Test: `TestGetOutputPadDoesNotTruncateAFractionToZero`

### D696

**A coerced session timestamp writes ISO 8601's expanded year.**

Reference: pi v1.7.0 (`fb0fe823`), `core/session-manager.ts:619-627` keeps any
line `JSON.parse` accepted, and a stamp's only reader is `new Date(...)`
(`agent-session.ts:3142`), where a number is milliseconds and `null` is 0. Pier
stores the stamp as a string, so `coerceSessionTimestamp` rewrites a numeric
stamp to the text `new Date(ms).toISOString()` would produce.

A year outside 0000-9999 is where that matters: `toISOString` writes an ISO 8601
expanded year, six digits with a **mandatory** sign, so `253402300800000` is
`+010000-01-01T00:00:00.000Z` and `-62167219200001` is
`-000001-12-31T23:59:59.999Z`. Go's `2006` layout renders `10000` and `-1`
instead, which is not a date to `Date.parse` or to RFC 3339: the stamp reads
back as **no time** where the reference reads the instant, so the entry would
sort as if undated. The renderer now emits the sign and six-digit form for a
year outside the four-digit range, and keeps the plain layout inside it.

Test: `TestCoercedTimestampUsesISOExpandedYears`

### D697

**A label stamp that does not format adds no blank column.**

Reference: pi v1.7.0 (`fb0fe823`),
`modes/interactive/components/tree-selector.ts:749-753` renders a labeled row's
timestamp as `theme.fg("muted", \`${this.formatLabelTimestamp(stamp)} \`)`,
gated on the label and its stamp being present. Its formatter always returns
text: a stamp `new Date(...)` cannot read yields `aN/NaN/NaN NaN:NaN`, which
still occupies columns.

Pier parses the stamp with Go's RFC 3339 layouts and answers `""` when neither
accepts it, so the port shows nothing instead of that placeholder — which is the
better line. But the caller appended `" "` to the formatted value
unconditionally, so an unformatted stamp still left a one-column muted blank
between the label and the entry text, shifting every following character right.
The pad is now applied only when a stamp actually formatted. An ISO 8601
expanded year (`10000-01-01T00:00:00.000Z`, valid to `new Date`, rejected by
Go's parser) and a hand-edited stamp both reach it.

Test: `TestTreeLabelTimestampAddsNoBlankWhenTheStampDoesNotFormat`

### D698

**A Bedrock image payload decodes the way `atob` decodes it.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/ai/src/api/bedrock-converse-stream.ts:1432-1461` `createImageBlock`
takes the base64 string and decodes it with `base64ToBytes`, which is
`atob(data)`. WHATWG forgiving-base64 skips ASCII whitespace anywhere in the
input and tolerates **missing** padding, so `AQIDBAUGBwgJCgsMDQ` and
`AQID BAUGBwgJCgsMDQ==` are both valid there and decode to the same 13 bytes.

Pier decoded with `base64.StdEncoding`, which rejects both shapes, so an image
that reaches this path with unpadded or space-separated base64 failed the whole
conversion. Both shapes are reachable from outside the process: an MCP server's
image content block (`mcp/protocol/content.go:143`) and an OpenRouter data URL
(`ai/openrouter_images.go:211`) are copied into `ImageContent.Data` verbatim.
The decoder is now `atobDecode`, the same helper D630 established for the JWT
payload, so both callers share one reading of the format.

Test: `TestBedrockImagePayloadDecodesLikeAtob`

### D699

**Two other base64 fields decode the way Node decodes them, not strictly.**

D698 fixed the Bedrock image payload; sweeping the remaining
`base64.StdEncoding.DecodeString` sites found two more whose reference decoder
is not strict Go.

Reference: pi v1.7.0 (`fb0fe823`),
`packages/ai/src/api/bedrock-converse-stream.ts:1468-1475`
`decodeRedactedContent` and
`packages/coding-agent/src/core/tools/grep.ts:71-75` `decodeRgText` call
`base64ToBytes` (`atob`) and `Buffer.from(data, "base64")` respectively. Both
tolerate **missing** padding; `Buffer.from` additionally ignores characters
outside the alphabet (including whitespace) and accepts either alphabet.

- A stored encrypted-reasoning signature decoded with `StdEncoding` answered
  nil for an unpadded payload, so `ConvertBedrockMessages` silently dropped the
  `reasoningContent` block from the replay instead of sending the bytes.
- A ripgrep `bytes` field decoded with `StdEncoding` answered "" for an
  unpadded or space-separated line, so the match printed with its path and line
  number but no text.

Both now use the port's existing Node-faithful decoders: `atobDecode` (D630) for
the signature, and `DecodeImageBase64` (M290) for the ripgrep field, which was
already verified character for character against `Buffer.from`.

Test: `TestBedrockRedactedContentDecodesLikeAtob`
Test: `TestDecodeRgTextDecodesLikeBufferFromBase64`

### D700

**`atob` rejects the base64url alphabet, so the port does too.**

Reference: pi v1.7.0 (`fb0fe823`), `auth/oauth/openai-codex.ts` decodes the JWT
payload with `atob`. D630 reproduced its padding rules but also mapped the
base64url `-`/`_` onto `+`/`/`, on the stated belief that forgiving-base64
"accepts either alphabet". It does not: the WHATWG alphabet is strictly
`A-Za-z0-9+/` plus `=`, and `atob("AA-A")`, `atob("AA_A")` and
`atob("eyJhIjoiPz8-PiJ9")` all throw `InvalidCharacterError`. D630's 504-case
differential did not catch it because none of its payloads encoded to a byte
that produces `-` or `_`.

The permissiveness was security-relevant: a JWT carried in base64url decoded —
and `GetOpenAICodexAccountID` returned an account id — where the reference
refuses to read the token at all. The mapping is removed, so the alphabet is
enforced by `StdEncoding` and nothing else is normalized. A 21,554-case
differential against node's `atob` (alphabet/whitespace/padding combinations
over every length 1-8, plus a random corpus) now matches exactly: 0 mismatches,
where the same sweep found exactly the 12 inputs containing `-` or `_` before
the fix.

`DecodeImageBase64` is deliberately unaffected: `Buffer.from(data, "base64")`
*does* accept the URL-safe alphabet and ignores other characters, so the two
decoders stay separate (D699).

Test: `TestAtobDecodeRejectsTheURLSafeAlphabet`

### D701

**A zero reasoning count inside the details block falls through to the
top-level count.**

Reference: pi v1.7.0 (`fb0fe823`), `api/openai-completions.ts:1494` selects the
count with an OR chain:

```js
reasoning:
  rawUsage.completion_tokens_details?.reasoning_tokens ||
  rawUsage.reasoning_tokens ||
  0,
```

`||` takes the right operand for **any** falsy value, so a `0` inside
`completion_tokens_details` falls through to the top-level `reasoning_tokens`,
which in turn falls through to `0`. Pier selected with a nullish test
(`ReasoningTokens != nil`), which took the explicit `0` and reported no
reasoning at all.

This is the case v1.6.0's #12110 added the top-level fallback for: GitHub
Copilot's Gemini and Kimi models report `completion_tokens_details.reasoning_tokens`
as `0` and put the real count at the top of `usage`, so the port reported 0
reasoning tokens for exactly the models the upstream fix was written for. The
selection now follows the OR chain for the details member.

The neighbouring cache-read chain keeps its nullish behaviour, because the
reference uses `??` there: probed `{"prompt_tokens_details":{"cached_tokens":0},
"prompt_cache_hit_tokens":30}`, which is `cacheRead: 0` in both.

Test: `TestOpenAICompletionsReadsTopLevelReasoningTokens`

### D702

**An http(s) URL with no host, or a port outside 0-65535, is not a trusted
metadata endpoint.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/mcp/src/oauth/types.ts:130-135`:

```js
function safeUrl(value: unknown, name: string): string {
	const text = requiredString(value, name);
	if (!URL.canParse(text) || !isHttpUrl(new URL(text))) throw new Error(`Invalid ${name}`);
	return text;
}
```

`URL.canParse` is `new URL` in a try/catch, and WHATWG URL parsing **refuses**
`http://` (no host) and `http://host:99999/` (port above 65535), so both throw
and reach the same `Invalid <name>` path as a `file:` or `ftp:` URL. Pier's
`safeUrl` parsed with Go's `url.Parse`, which accepts both: `http://` yields an
empty host and `:99999` is just an opaque string, so the scheme allowlist was the
only test and both passed.

The fields this gates are the ones a token is sent to — `token_endpoint`,
`authorization_endpoint`, `issuer`, plus the resource metadata's `resource` and
`authorization_servers` — so a server could advertise an endpoint no request can
reach and the failure surfaced later as a network error instead of a validation
error. The check now requires a non-empty hostname and a port that fits 0-65535,
matching what WHATWG parsing accepts.

The port is read from the URL's spelling, so an absent port (or the scheme's
elided default) stays valid, and `0` stays valid as WHATWG allows it.

The same reference call also refuses a host that carries a WHATWG **forbidden
host code point** — the C0 and C1 controls, a space, U+00A0, and the delimiters
`# / < > ? @ [ \ ] ^ |` — because `new URL` treats them as syntax or rejects them
outright. Go's `url.Parse` keeps those bytes, so `http://auth\u0080.example/` and
`http://auth\u00a0.example/` were accepted and a request was built against a name
no other client resolves. The host now rejects those bytes too. An IPv6 literal is
exempt: its brackets and colons are syntax, and `Hostname()` strips them anyway.

Only the accept direction is closed. Pier still *rejects* some URLs the reference
accepts (`http:example.com`, `http:////example.com`, `http://host\@evil.com`, a
`%41` in the host, `%zz` in a path), because `url.Parse` refuses a backslash
authority and invalid escapes that WHATWG normalizes. Every one of those is
stricter, so none can send a token to a host the reference would refuse.

Test: `TestParseAuthorizationServerMetadataTrustsOnlyHTTPURLs`

### D703

**`canonicalMcpServerURL` normalizes the host the way `String(new URL(...))` does.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/mcp/src/oauth/provider.ts:66` sets
`this.serverUrl = String(new URL(options.serverUrl))` and `own()` keeps stored
state only when `state.serverUrl === this.serverUrl`, so that key decides which
server a set of OAuth credentials belongs to. WHATWG parsing normalizes the
**host**, and the port's canonicalizer did not:

- an IPv4 address in any legacy spelling collapses to dotted quad, so
  `2130706433`, `0x7f.0.0.1` and `0177.0.0.1` are all `127.0.0.1`;
- a non-ASCII host is IDNA-encoded, so `é.example` is `xn--9ca.example`;
- an IPv6 literal is compressed per RFC 5952, so `[0:0:0:0:0:0:0:1]` is `[::1]`
  and a mapped address uses hex groups (`[::ffff:7f00:1]`).

Pier lowercased the host and did nothing else, so each spelling of one server kept
its own client registration and tokens and the user signed in again — the same
split-brain D543 fixed for path dot segments, on the host half. Probed end to end:
after `p1.SaveClientInformation` for `http://127.0.0.1:8080/mcp`,
`p2.ClientInformation` for `http://2130706433:8080/mcp` returned nothing while
sharing one state store.

`normalizeURLHost` now performs all three. A 4,000-case randomized differential
against real `new URL` over 4 schemes x 25 host spellings x 6 ports x 9 paths x 4
tails found **0 mismatches** outside the percent-encoded-host class below.

One host gap remains and is **not** covered: `parseHTTPURL` rejects any host with a
percent escape (`https://ex%41mple/`), because Go's `url.Parse` refuses `%41` where
WHATWG decodes it to `example`. Such a URL never reaches the canonicalizer, so it
keeps the input unchanged instead of `https://example/`. Closing it means
percent-decoding the authority *before* parsing, which changes `parseHTTPURL` for
its other callers (`secureEndpoint`, `deriveApplicationType`) — a separate change
from this host normalizer, so it is recorded here rather than folded in.

Test: `TestCanonicalMcpServerURLMatchesNewURL`

### D704

**`parseHTTPURL` decodes a percent-escaped host the way WHATWG parsing does.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/mcp/src/oauth/flow.ts:133-136` parses
with `new URL(value)`, which percent-decodes the authority, validates the decoded
bytes, and lowercases the result while parsing. Go's `url.Parse` instead **refuses
any escape in the authority**, so `https://ex%41mple.test/` — a legal host that
WHATWG resolves to `https://example.test/` — failed as `not an HTTP URL`. A user
who wrote an escaped host in `mcp.json` or in a redirect URI was told it was not a
URL at all.

D703 recorded this as the one remaining host gap in the credential keying; this
row is those cases closed. `parseHTTPURL` now decodes the authority before
parsing, applying the same three rules WHATWG does:

- the decoded byte is lowercased, so `%41` is `a` and not `A`;
- a **forbidden host code point** is refused — the C0 controls, space, DEL, `%`
  (a second escape, which is how `%2541` fails), `/ \ # ? [ ] < > ^ | @ :`;
- the decoded host must be valid UTF-8, so `%c3%a9` becomes `é` (and is
  IDNA-encoded by D703's normalizer) while `%ff` and `%a0` are refused like the
  reference.

A malformed escape (`%zz`, a truncated `%4`) is refused. A URL without `://` is
returned unchanged for the existing scheme-repair path to handle.

Probed 112 hostile-host combinations against real `new URL` — escapes of letters,
dots, slashes, NUL, space, DEL, `@`, `:`, `[`, `%ff`, `%a0`, `%c3%a9`, `%zz`, a
truncated `%4`, a doubly-encoded `%2541`, plus plain, IDN, IPv4 and IPv6 hosts
each with four path/port/query tails: **0 mismatches** on accept/reject and on the
resulting host.

Test: `TestParseHTTPURLMatchesWHATWGDiagnostics`

### D705

**`ValidateXaiVerificationURI` returns the WHATWG serialization the reference stores.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/ai/src/auth/oauth/xai.ts:50-60` `validateVerificationUri` parses with
`new URL(raw)`, throws when the protocol is not `https:`, and returns
**`url.href`**. Pier parsed with `net/url`, checked the scheme and returned
`parsed.String()`, which is neither the parser's preprocessing nor its
serialization, so four classes differed:

- **A port above 65535 was accepted.** `new URL` throws, so the reference reports
  an untrusted URI; `net/url` keeps `:99999` and pier stored it.
- **Padded whitespace was rejected.** `new URL` strips leading/trailing C0
  controls and spaces and removes interior tab/CR/LF, so `"  https://x/d  "` and
  `"https://x/d\n"` are valid; pier refused both as untrusted.
- **A percent-escaped host was rejected.** `https://ex%41mple.com/d` is
  `https://example.com/d` to the parser; `net/url` refuses the escape outright
  (the same gap D704 closed for OAuth URLs).
- **The stored string was not normalized.** The host kept its case
  (`HTTPS://EXAMPLE.COM` stayed uppercase), the scheme's default port was kept
  (`:443`), a bare origin had no trailing slash, dot segments survived, an IDN
  host was percent-encoded rather than punycoded, an IPv6 literal was not
  compressed, and an existing `%7e` was re-encoded to `~`.

The URI is opened in the user's browser, so storing a different string than the
reference is also what decides whether two spellings of one URI compare equal.

`normalizeOAuthHTTPURL` now applies the parser's steps: `StripWhitespace`,
`DecodeHostEscapes`, the port range check, IDNA label encoding on a non-ASCII
host, and a new `whatwgurl.Serialize` (lowercased scheme and host, default port
dropped, root path added, dot segments resolved, IPv6 compressed, and an existing
raw path escape preserved). `DecodeHostEscapes`, `Serialize` and `compressIPv6`
live in `internal/whatwgurl`, the package `ai`, `coding` and `mcp` already share.

Note the reference's `trustedHttpUrl` (`trusted-url.ts`) is the OpenAI-Codex and
Kimi helper and accepts `http:` as well; the xAI authority here is the stricter
`https:`-only `validateVerificationUri`, which is what pier's function ports.

Test: `TestValidateXaiVerificationURIReturnsTheWHATWGSerialization`

### D706

**A GitHub Enterprise domain with a port above 65535 is refused.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/auth/oauth/github-copilot.ts:42-50`
`normalizeDomain` builds `new URL(trimmed.includes("://") ? trimmed : "https://" + trimmed)`
and returns `url.hostname`, or `null` when the constructor throws.
`LoginGitHubCopilot` then reads it as
`if (trimmed && !enterpriseDomain) throw new Error("Invalid GitHub Enterprise URL/domain")`.

`new URL` refuses a port above 65535 while parsing, so `https://github.com:99999/`
yields `null` and the reference reports an invalid enterprise URL. Go's
`url.Parse` keeps the port and `Hostname()` drops it, so pier returned
`github.com` and `true` — the login proceeded against the public host, silently
discarding the port the user typed. `copilotEnterpriseDomain` reaches the same
function from a stored credential, so a saved domain is re-validated the same way.

`NormalizeGitHubDomain` now checks the port range before taking the hostname, so
both spellings (`https://github.com:99999/` and a bare `github.com:99999`) report
an invalid domain like the reference.

Four host-spelling differences remain and are deliberately not normalized, because
each still produces a usable URL rather than a wrong one — the port the user typed
is gone, but the host resolves: `https://2130706433/` keeps the integer IPv4 form,
`https://é.com/` keeps the Unicode host (Go's transport IDNA-encodes at dial time),
and `https://[0:0:0:0:0:0:0:1]/` keeps the uncompressed IPv6 literal. The
reference would store `127.0.0.1`, `xn--9ca.com` and `[::1]`; the request reaches
the same host either way, and `D703`/`D705` cover the cases where normalizing the
host actually changes which server answers.

Test: `TestNormalizeGitHubDomain`

### D707

**A loopback redirect URI may spell its host any way the parser canonicalizes.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/mcp/src/config.ts:179,230-234`:

```js
const LOOPBACK_HOSTS = ["localhost", "127.0.0.1", "[::1]"];
function isLoopbackRedirectUri(value) {
	if (!URL.canParse(value)) return false;
	const url = new URL(value);
	return url.protocol === "http:" && LOOPBACK_HOSTS.includes(url.hostname) && url.search === "" && url.hash === "";
}
```

`url.hostname` is the **canonicalized** host, so every spelling WHATWG resolves to
a loopback address compares equal:

| typed | `new URL(...).hostname` |
| --- | --- |
| `127.1`, `2130706433`, `0x7f.0.0.1`, `0177.0.0.1`, `127.0.0.01` | `127.0.0.1` |
| `[0:0:0:0:0:0:0:1]` | `[::1]` |
| `loc%61lhost` | `localhost` |

Pier compared Go's raw `Hostname()` against the same list, so all seven were
refused and the callback the reference serves could not be registered. This is
the same root cause as D703 (`canonicalMcpServerURL` keyed credentials by an
unnormalized host) and D704/D705 (an escaped host was unparsable), on the
`isLoopbackRedirectUri` gate.

`parseMcpHTTPURL` now runs `whatwgurl.DecodeHostEscapes` before parsing (so an
escaped authority is legal at all), and `isMcpLoopbackHost` runs the new
`whatwgurl.CanonicalizeHost` — legacy IPv4 spellings and RFC 5952 IPv6
compression — before the list comparison. `CanonicalizeHost` deliberately stops
short of IDNA, because the A-label encoder lives in `ai` and `ai` imports
`whatwgurl`; no loopback spelling needs it.

Not a security loosening: the canonicalized host is what the browser will
actually connect to, so accepting the canonicalized spelling accepts no host the
list did not already admit. Probed with the near-misses that must stay refused —
`127.0.0.2`, `2130706434`, `0x7f.0.0.2`, `[::2]`, `[0:0:0:0:0:0:0:2]`,
`sub.localhost`, `localhost.`, `localhost.example.com`, `4294967296`,
`1.2.3.4.5`, and a non-http scheme — and all were still refused.

Test: `TestIsLoopbackRedirectURIHostCase`

### D708

**A pasted authorization code with a malformed percent escape is kept.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/ai/src/auth/oauth/anthropic.ts:29-56` `parseAuthorizationInput` reads the
code with `url.searchParams.get("code")` — a real `URLSearchParams`, whose decoder
replaces `+` with a space, decodes each `%XX`, and **passes a malformed escape
through literally** rather than dropping the pair:

```js
new URL("https://x/cb?code=%zz").searchParams.get("code")  // "%zz"
new URLSearchParams("code=a%2").get("code")                // "a%2"
```

Go's `url.ParseQuery` returns an error for a malformed escape, and
`(*url.URL).Query()` **drops the whole pair**, so pier returned an empty code:

| pasted | reference | pier (before) |
| --- | --- | --- |
| `https://x/cb?code=%zz` | `%zz` | `""` (sign-in failed) |
| `https://x/cb?code=a%zzb&state=s` | `a%zzb` | `""` |
| `https://x/cb?code=a%2` | `a%2` | `""` |
| `code=%zz` | `%zz` | `""` |

A user pasting the redirect URL whose code happens to contain a stray `%` got a
silent failure with no explanation, because the code was read as empty.

`urlSearchParamsGet` now reads a query with `URLSearchParams`' own rules — `+` as
space, `%XX` decoded when both bytes are hex, anything else left as written, the
first occurrence winning — and both `ParseAuthorizationInput` (Anthropic) and the
OpenRouter `parseAuthorizationInput` use it for their URL branch and their
`code=` branch.

A `%` followed by two hex digits is decoded even when the result is not valid
UTF-8, which is what `URLSearchParams` does: it works on bytes, not code points.

Test: `TestParseAuthorizationInput`

### D709

**Context usage under a virtual selection is measured against the physical model.**

Reference: pi v1.7.0 (`fb0fe823`), `core/agent-session.ts:4417-4420` reads
`this._limitsModel()`, and `:705-707` defines it as

```ts
private _limitsModel(): Model<any> | undefined {
	return this.routedModel?.model ?? this.model;
}
```

`routedModel` (`:1540-1547`) is set when the selection is virtual: it is the
**physical** model named by the latest successful response, resolved through
`_modelRuntime.getPhysicalModel(latest.provider, latest.model)`. So the reported
window is the one the request actually ran against, not the virtual entry's.

Pier read `s.Model()` directly. A virtual definition may omit `contextWindow`
(the catalog stores `definition.contextWindow ?? 0`), so:

| selection | latest response names | reference window | pier (before) |
| --- | --- | --- | --- |
| virtual, `contextWindow: 0` | `anthropic/claude-haiku-4-5` | that model's window | **no report at all** |
| virtual, `contextWindow: 1000000` | a smaller physical model | the physical window | `1000000` |

With a zero window pier returned `nil`, so the footer and the RPC
`contextUsage` field reported nothing where the reference reported real usage. With
a mismatched non-zero window it reported a percentage against the wrong
denominator.

`GetContextUsage` now starts from `limitsModel`, which returns the selected model
unless it is virtual, then prefers the physical model of the latest successful
response. `FindLatestResponse` already existed with the reference's exact
skip rule (`stopReason !== "error" && !== "aborted"`,
`core/virtual-models.ts:110-118`), and `GetPhysicalModel` already existed in
`modelruntime_virtual.go`, so only the selection step was missing. The fallbacks
match the reference's `??`: an unregistered physical model, no runtime, or no
response each keep the virtual selection.

`maybeAutoCompact` still skips a virtual selection by name, which is a deliberate
difference recorded elsewhere: a virtual model is routed per request, so the
threshold check happens against the routed model in `prepareVirtualRequest`.

Test: `TestGetContextUsageUsesThePhysicalModelForAVirtualSelection`

### D710

**The image resize profile comes from the model the request runs against.**

Reference: pi v1.7.0 (`fb0fe823`), `core/agent-session.ts:771` (in `_afterToolCall`,
normalizing tool-result images) and `:2156` (in `_normalizePromptImages`) both read

```ts
this._limitsModel()?.inputLimits?.images?.resize
```

`_limitsModel()` (`:705-707`) is the physical model of the latest successful
response under a virtual selection (D709). A virtual catalog entry has no
`inputLimits` of its own, so the profile has to come from the routed model.

Pier passed `s.Model()` to `imageResizeOptionsFor` at both sites. Under a virtual
selection that model carries no `inputLimits`, so `imageResizeOptionsFor` fell
through to `DefaultImageResizeOptions` and the routed model's tighter profile was
ignored: a 200x200 attachment the physical model would have shrunk to 20x20 went
out full size, and the provider could reject the whole conversation.

Both sites now use `limitsModel()`, the helper D709 added. Each keeps its own
comment because the two paths fire in different places (_afterToolCall versus
prompt construction).

Probed before and after: with a virtual selection over a physical catalog entry
whose `resize` is 20x20, `Prompt` with a 200x200 PNG sent the image byte-identical
unfixed, and at most 20x20 after. The two sites differ only in where they fire
(_afterToolCall versus prompt construction), and both now call the same
`limitsModel()`, whose selection rule is pinned by
`TestGetContextUsageUsesThePhysicalModelForAVirtualSelection`.

Test: `TestPromptResizeProfileUsesThePhysicalModelForAVirtualSelection`

### D711

**A huge grep `context` count is clamped before the integer conversion.**

Reference: pi v1.7.0 (`fb0fe823`), `core/tools/grep.ts:147-149`:

```ts
// Clamp so String() never yields exponent notation, which rg rejects.
const contextValue =
    context && context > 0 ? Math.min(Math.floor(context), Number.MAX_SAFE_INTEGER) : 0;
```

Pier floored without the `Math.min`:

```go
contextValue = int64(math.Floor(*input.Context))
```

The `context` field is a JSON number, so a finite value beyond the int64 range is
reachable — `{"context": 9.3e18}` passes `json.Unmarshal` into a `float64`. Go's
float→int conversion out of range is implementation-defined and yields the minimum
int on every platform the port targets, so:

| `context` | reference `--context` | pier (before) |
| --- | --- | --- |
| `9.3e18` | `9007199254740991` | **no `--context` at all** |
| `1e308` | `9007199254740991` | **no `--context` at all** |

`contextValue` became `-9223372036854775808`, and because `if contextValue > 0`
gates the flag, the request silently lost every context line the user asked for
rather than sending a bad number. The `--context` argument is also formatted with
`formatToolNumber(float64(contextValue))`, so the overflow would have produced
exponent notation that rg rejects if the gate had let it through.

`contextValue` is now `int64(math.Min(math.Floor(*input.Context),
float64(uncappedLines)))`, reusing the existing `Number.MAX_SAFE_INTEGER` constant
that `truncate.go` already carries for the reference's `uncappedLines`. A value at
or below 2^53-1 converts to int64 exactly, so the conversion is well defined.

`effectiveLimit` next to it deliberately keeps no clamp: upstream does not clamp it
either, and the port compares `float64(matchCount) >= effectiveLimit` in float
space, with the comment explaining that a limit past the int64 range must simply
never fire instead of overflowing.

Test: `TestGrepToolClampsHugeContextToMaxSafeInteger`

### D712

**A frontmatter block with a duplicate key rejects the file.**

Reference: pi v1.7.0 (`fb0fe823`), `utils/frontmatter.ts:32-39` parses the block
with the real `yaml` package:

```ts
const parsed = parse(yamlString);
```

`parse` throws `Map keys must be unique` on a repeated key, and both callers turn
that throw into a rejected file:

- `core/skills.ts:293-302` pushes a warning (only for a declared `SKILL.md`) and
  returns no skill;
- `core/prompt-templates.ts:141-150` pushes a warning and returns no template.

Pier's hand-written parser kept the **last** value for a repeated key, so

```yaml
---
name: a
name: b
description: d
---
```

loaded a skill named `b`, where the reference loads nothing and warns. A prompt
template behaved the same way. The first definition silently won over the second
in the reference and the second over the first here, so the two disagreed about
which skill a file describes.

`ParsedFrontmatter` now carries an `Err` that `ParseFrontmatter` sets on a
duplicate key, and both loaders return no skill/template with a warning when it is
non-empty — matching the reference's throw-and-drop shape. Only a declared
`SKILL.md` reports the diagnostic, exactly as `core/skills.ts` gates it.

Probed 23 block shapes against the pinned `yaml` package (quoted and plain scalars,
`|`/`>`/`|-`/`|+` block scalars, folding continuations, `null`/`~`/numeric/boolean
values, `TRUE` casing, inline comments, `0x1F`/`0o17` radix integers,
`disable-model-invocation` truthiness). After the fix every shape the production
loaders read (`name`, `description`, `disable-model-invocation`) agrees with the
reference; the duplicate-key case was the only observable divergence.

Tests: `TestParseFrontmatterReportsADuplicateKey`,
`TestLoadSkillsRejectsADuplicateKey`

### D713

**A theme menu entry says `automatic`, not `Automatic`.**

Reference: pi v1.7.0 (`fb0fe823`)
`packages/coding-agent/src/modes/interactive/components/settings-selector.ts:262`
(`label: "  automatic"`) and `:344` (`"Select a theme, or choose automatic to
follow terminal appearance."`). Both strings are lowercase in v1.4.0 too (`:232`,
`:315`), so no upstream revision spells them capitalised.

The port capitalised both. The parity golden did not catch it because
`coding/interactive/testdata/golden-reference.mjs` patched the loaded upstream
source — `.replace('label: "  automatic"', 'label: "  Automatic"')` and the same
for the description — to keep the already-committed fixture, so the golden
asserted pier's wording against itself. The loader's patch hid a real difference
in the user-visible menu rather than pinning it.

The two strings now match the pin, and the loader patch is gone; the regenerated
golden carries the lowercase form, so the fixture now comes from the reference
unedited.

Test: `TestSettingsSelectorHelpers`

### D714

**A POSIX bracket expression inside a glob class matches its Unicode class.**

Reference: pi v1.7.0 (`fb0fe823`) reaches `minimatch`, whose parser
(`@isaacs/nonrecursive-glob-match` `dist/commonjs/parse-class.js:7-22`) expands
`[[:alpha:]]` and thirteen sibling names through a table of Unicode property
sets: `alpha` is `\p{L}\p{Nl}`, `digit` is `\p{Nd}`, `punct` is `\p{P}\p{S}`,
`blank` is `\p{Zs}\t`, `word` is `\p{L}\p{Nl}\p{Nd}\p{Pc}`, and `print`/`graph`
are the *negations* of `\p{C}` and `\p{Z}\p{C}`. `Graph`'s table entry is
inverted, which is why it is not simply "print minus space".

Pier's `matchClass` scanned the inner brackets as ordinary members, so
`[[:alpha:]]` stood for the literal set `[`, `:`, `a`, `l`, `p`, `h`, `]` and
matched none of the letters it names. A model-scope pattern is user input
(`modelresolver.go:549` passes any argument containing `*?[` to `MatchGlob`), so
`--model '[[:alpha:]]*'` silently matched nothing instead of matching letters.

The class is now consumed as one member and answered from the same property
sets. Two details follow from `nocase`, which minimatch compiles into a
case-insensitive match rather than into lowercased text: `upper` and `lower`
both accept any cased letter (`\p{Lu}|\p{Ll}|\p{Lt}`), so `[[:upper:]]` matches
`a` and `é` but not `日`, an uncased script. `ascii` covers `\x00-\x7f`.

Test: `TestMatchGlobAgainstMinimatch`

### D715

**A legacy mouse report is complete at six UTF-16 code units, not six runes.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/tui/src/stdin-buffer.ts:56`
(`return data.length >= 6 ? "complete" : "incomplete"`) and
`tui-alt-screen.ts:1664` (`data.length === 6`). `String.prototype.length` counts
UTF-16 code units.

Pier counted runes (`utf8.RuneCountInString(data) >= 6`). For a report whose third
byte is an astral character the two disagree: `ESC [ M 😀 a` is six code units but
five runes, so the reference treats it as a whole report while pier kept waiting for
one more character. The sequence was then held until the 50 ms timeout instead of
being emitted, so an astral coordinate delayed that mouse event and could be merged
with the next keystroke.

`isCompleteSequence` now measures `ai.JSLength`. The `tui-alt-screen.ts`
counterpart is left as it is: `parseWheelEvent` slices the payload with
`[]rune(data[3:])` and reads `payload[0..2]`, so counting units there without also
decoding units would index a surrogate half. That is the astral limitation D49
already records for this package, and it is unchanged by this row.

Test: `TestStdinBufferMouseEvents`

### D716

**An integer-like provider id leads `GetProviderIDs` in ascending order.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/coding-agent/src/core/model-config.ts:213-215`
returns `[...this.providers.keys()]` over a `Map` built from `JSON.parse`. Because
`JSON.parse` produces an ordinary object, JavaScript's own key ordering applies: keys
that are array indices come first in ascending numeric order, whatever their position
in the file, and only then the remaining keys in insertion order.

Pier recovered file order from the raw text (`topLevelJSONOrder`) and used it
unchanged, so `{ "providers": { "10": {}, "9": {}, "b": {}, "0": {} } }` reported
`10,9,b,0` where the reference reports `0,9,10,b`. The order reaches the model list
(`model-runtime.ts:274,292` iterates `getProviderIds()`), so a numeric provider id
appeared in the wrong place. `mcpconfig.go:147` already applied this rule to server
keys; the model path did not.

`LoadModelConfig` now runs the recovered order through `jsnum.ObjectKeyOrder`, the
same helper, before filtering to keys the decoded object actually holds.

Test: `TestModelConfigProviderIDSortOrder`

### D717

**A persisted `compaction.modelOverrides` keeps the file's key order.**

Reference: pi v1.7.0 (`fb0fe823`) serializes settings with
`JSON.stringify(mergedSettings, null, 2)` (`core/settings-manager.ts:641`). The member
is a plain JavaScript object, so its keys are written in JavaScript's own order:
array-index keys first in ascending numeric order, then the rest in insertion order.

Pier holds it as a Go `map[string]SettingsCompactionOverride`, which has no order.
`SettingsCompaction.MarshalJSON` passed that map to the shared field writer, so
`encoding/json` sorted every key, and any settings save rewrote the user's file with
its `modelOverrides` alphabetised — `{"zeta":{},"alpha":{},"mid":{}}` came back as
`{"alpha":{},"mid":{},"zeta":{}}`. The order is content the user wrote, so a save
silently reordered their file and produced a diff on every write. The sibling
`models.json` path already solved this (`modelConfigObjectKeys` →
`jsnum.ObjectKeyOrder`); the settings path had not.

`SettingsCompaction.UnmarshalJSON` now records the member's file order with
`readJSONObjectOrdered` and `jsnum.ObjectKeyOrder`, and `orderedModelOverrides`
writes the map back in that order through `ai.MarshalJSON`, falling back to
`jsnum.ObjectKeyOrder` over the live keys for a map assembled in memory rather than
decoded.

Test: `TestSettingsCompactionModelOverridesKeepFileOrder`

### D718

**A proxy SSE payload is trimmed the way `String.prototype.trim` trims.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/agent/src/proxy.ts:184` reads
`const data = line.slice(6).trim()`. JavaScript's `trim` removes the `\s` class plus
`U+FEFF`, and nothing else.

Pier used `strings.TrimSpace`, which trims `unicode.IsSpace`. The two disagree on
exactly two code points in this class. `U+0085` (NEL) is **not** `\s`, so the reference
keeps it and `JSON.parse` throws, failing the stream; `unicode.IsSpace` includes it, so
pier stripped it and accepted an event the reference rejects. `U+FEFF` (BOM) **is** in
the reference's trim set but not in `unicode.IsSpace`, so a BOM-wrapped payload parsed
in the reference and failed in pier with `invalid character '\ufeff'`.

Both are reachable from any proxy server: a NEL-wrapped `data:` line made pier accept a
malformed event, and a BOM-wrapped one made pier drop a well-formed one, ending the
stream with a spurious error. The payload now runs through `ai.JSTrim`.

Test: `TestProxyTrimsLikeJSTrim`

### D719

**`AWS_CONFIG_FILE` and `AWS_SHARED_CREDENTIALS_FILE` redirect only their own file.**

Reference: pi v1.7.0 (`fb0fe823`) delegates the shared-config chain to the AWS SDK.
`@smithy/core` resolves the two paths independently —
`getCredentialsFilepath` reads `AWS_SHARED_CREDENTIALS_FILE` else
`~/.aws/credentials`, `getConfigFilepath` reads `AWS_CONFIG_FILE` else `~/.aws/config`
— and `loadSharedConfigFiles` always loads **both**.

Pier's `awsConfigPaths` treated the variables as replacing the whole search path.
Setting `AWS_SHARED_CREDENTIALS_FILE` returned `{that file}` alone, so `~/.aws/config`
(or `AWS_CONFIG_FILE`) was never read; setting `AWS_CONFIG_FILE` returned
`{that file, ~/.aws/credentials}`, which happened to keep the credentials file but
only by accident of ordering. A profile whose keys live in the shared config file
therefore resolved to no credentials whenever a credentials-file override was set, and
the request went out unauthenticated.

Both paths now resolve independently and are always both returned, credentials file
first, with the home-directory fallback preserved for the case where only an explicit
path is available.

Tests: `TestAWSCredentialsFileRedirectKeepsTheConfigFile`,
`TestAWSConfigFileRedirectKeepsTheCredentialsFile`

### D720

**An interactive auth prompt is trimmed the way `String.prototype.trim` trims.**

Reference: pi v1.7.0 (`fb0fe823`) `cli/auth-login.ts:216` reads
`(await terminal.question(...)).trim()` and then tests `/^\d+$/u` against the
result, and `cli/auth-command.ts:123-124` reads `args.provider?.trim() || undefined`
for both `--provider` and `--model`.

`String.prototype.trim` removes the `\s` class plus `U+FEFF` and nothing else;
`strings.TrimSpace` removes `unicode.IsSpace`, which agrees on everything except
`U+0085` (NEL, **not** JS whitespace) and `U+FEFF` (BOM, JS whitespace). Three
sites used Go's set, so both characters changed behaviour:

- **The sign-in method prompt** (`selectInTerminal`): an answer of `"\u00851"`
  trimmed to `"1"` and selected the browser sign-in, where the reference keeps the
  NEL, fails `/^\d+$/u` and re-prompts. Answering with a NEL-wrapped digit picked
  the wrong sign-in method; a BOM-prefixed digit re-prompted instead of selecting.
- **`--provider`/`--model`**: a BOM-only `--provider` counted as a provider and an
  api-key lookup ran against it, where the reference trims it to `""` and reports
  the required-argument error; a NEL-only one was dropped where the reference keeps it.

Both now use `ai.JSTrim`, the documented `\s`-class helper.

Tests: `TestSelectInTerminalTrimsTheAnswerLikeStringTrim`,
`TestValidateAuthCommandArgsTrimsLikeStringTrim`

### D721

**An image fallback's `file://` link is the URL Node's `pathToFileURL` builds.**

Reference: pi v1.7.0 (`fb0fe823`) `terminal-image.ts:838` wraps the image
fallback's name in `pathToFileURL(filename).href` from `node:url`. That function
does not append an escaped path to a literal prefix: it runs the path through
the WHATWG URL parser, which percent-encodes `~`, resolves dot segments against
the filesystem root, collapses repeated slashes, and keeps a trailing slash only
when the input had one.

The port appended `"file://" + url.URL{Path: p}.EscapedPath()`, so every
divergence the parser would have applied stayed visible:

- `~` stayed literal, where Node writes `%7E`. This is reachable whenever a home
  directory contains `~`, and `~` is left literal by Go's `EscapedPath`.
- `..` and `.` were never resolved, so `/a/b/../c.png` linked to a path that does
  not exist, where Node links `file:///a/c.png`.
- Repeated slashes were kept, so `//x` gave `file:////x` instead of `file:///x`.

Paths are now encoded, densified, resolved through `whatwgurl.ResolvePath` and
re-rooted under the `file://` authority, matching `node:url` for every probed
input including the trailing-slash and trailing-dot cases.

Test: `TestPathToFileURLMatchesNode`

### D722

**A `file://` URL is built by the shared `node:url` body, not by hand.**

Reference: pi v1.7.0 (`fb0fe823`) uses Node's `pathToFileURL` at every site that
renders a local path as a URL — `core/tools/render-utils.ts:18` (a tool-path
hyperlink), `experimental/source-resolver.ts:54`, and `extensions/mcp/runtime.ts`
(the MCP root URI). That function runs the path through the WHATWG URL parser.

`coding/paths.go`'s `pathToFileURL` had its own body: on the drive and Unix arms it
appended `url.URL{Path: p}.EscapedPath()` to a literal `"file://"`, so none of the
parser's normalization happened. Both reachable callers were wrong for ordinary input:

- `~` stayed literal, where Node writes `%7E` (Go's `EscapedPath` never escapes it).
- Dot segments were never resolved, so a tool result at `/a/b/../c.png` linked to a
  path that does not exist; Node links `file:///a/c.png`.
- A repeated slash was kept, so `//x` gave `file:////x` instead of `file:///x`.

`tui/terminalimage.go` had a second hand-written copy with the same defects, fixed in
D721. Neither package may import the other, so the body now lives in
`whatwgurl.FileURL` and both callers delegate to it; the Windows drive and UNC arms
stay in `coding/paths.go` above it.

Test: `TestPathToFileURLMatchesNodeUnix` (and D721's `TestPathToFileURLMatchesNode`
keeps the `tui` caller pinned)

### D723

**A oneOf/anyOf tie is broken by the first error path's UTF-16 length.**

Reference: pi v1.7.0 (`fb0fe823`) `packages/schema/src/explain.ts:309` picks the
branch to blame with

```ts
declared === best.declared && errors[0].path.length > best.errors[0].path.length
```

`String.prototype.length` is a UTF-16 code-unit count. The port compared
`len(errs[0].path)`, Go **byte** length, so a path holding an astral key counted
twice as deep as the reference counts it. Two branches that declare the same
number of keys therefore resolved the tie differently whenever one blamed an
astral key and the other a BMP key of equal byte length.

Reproduced against the pinned `compile(schema).errors(value)`: for the branches
`properties: {"😀": …}` and `properties: {"aaaa": …}` with both keys present,
upstream blames `/aaaa` (2 units vs 4) while the port blamed `😀` (4 bytes vs
4, so `best` was never replaced). With `{"😀😀": …}` and `properties: {"ab": …}`
the directions invert: upstream blames `/😀😀` (4 units vs 2) where the port
blamed `ab` (8 bytes vs 2).

The tie-break now compares `ai.JSLength`. The choice is user-visible: this path
becomes the `- <path>: <message>` line of the validation error handed to the
model, so the wrong branch told the model to fix the wrong field.

Test: `TestPiUnionTieBreakCountsUTF16Units`

### D724

**A git HEAD file and `symbolic-ref` output are trimmed the way JS `trim` trims.**

Reference: pi v1.7.0 (`fb0fe823`) `core/footer-data-provider.ts` reads
`readFileSync(headPath, "utf8").trim()` (`:242`) and, for the detached-HEAD
fallback, `result.stdout.trim()` (`:57`, `:76`). `String.prototype.trim` removes
the `\s` class plus `U+FEFF` and nothing else; `strings.TrimSpace` removes
`unicode.IsSpace`, which disagrees on exactly `U+0085` (NEL, **not** JS
whitespace) and `U+FEFF` (BOM, JS whitespace).

Both files trimmed with Go's set, and the choice decides the footer's branch:

- A HEAD whose content starts with `U+0085` failed the reference's
  `trimmed.startsWith("ref: refs/heads/")`, so the reference reports `detached`.
  The port stripped the NEL, matched the prefix and reported the branch.
- A HEAD ending in `U+FEFF` kept the BOM inside the port's branch name, where the
  reference strips it.
- A trailing `U+0085` is not whitespace, so it stays part of the branch name in
  both; the port removed it.

`resolveGitBranch` and `ResolveGitBranch` now use `ai.JSTrim`.

Tests: `TestFooterDataProviderTrimsHEALLikeStringTrim`, `TestResolveGitBranchUsesStringTrim`

### D725

**The TruncatedText and Loader rows are a generated fixture, not a hand-committed one.**

`tui/testdata/select_golden.txt` held 30 rows: 18 SelectList renders, 3
`AltScreenFlashContainer` renders and 9 TruncatedText/Loader renders. Its only
provenance was a comment saying it was "generated by running the upstream" with
Node. No generator existed anywhere in the tree, and `just goldens` only walks
`*/testdata/*/generate.mjs`, so nothing could ever check it: an upstream change to
`TruncatedText.render` or `Loader.render` would have left the fixture — and the
tests that compare against it — silently stale.

The select-list and flash halves are already superseded: `tui/testdata/select-list`
regenerates 2,352 row/layout/width combinations through its own `generate.mjs`, and
`tui/testdata/altscreen` drives the flash. Only the 9 TruncatedText/Loader rows were
unique, so they moved to `tui/testdata/truncated-loader/golden.json`, whose
`generate.mjs` reproduces them from the pin (verified 9/9 byte-identical before the
old file was deleted). `just goldens` now covers the fixture and reports
**128/128 regenerate from the pin**.

The retired file's rows were honest: re-running the pinned `SelectList`,
`TruncatedText` and `Loader` reproduced all 18 select rows and all 9 new rows exactly.
The defect was the missing regeneration path, not the recorded values.

Tests: `TestTruncatedTextAgainstUpstreamGolden`, `TestLoaderAgainstUpstreamGolden`

### D726

**A connection close waits for an in-flight MCP token refresh to save.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/mcp/src/oauth/auth-provider.ts:24-26`
declares `McpAuthProvider.settled()` — "Resolves when no refresh is running, so
shutdown does not drop rotated tokens before they are saved" — and
`packages/coding-agent/src/extensions/mcp/runtime.ts:451-454` awaits it in the
server's `close()`, after closing the client, with the comment "A refresh the
server already answered may have rotated the refresh token; exiting before the
new tokens are saved would lose the grant." The reference's own test names the
behaviour: `waits for a running refresh to save the new tokens`
(`packages/coding-agent/test/mcp-oauth-refresh.test.ts:120`).

Pier's adapter had no equivalent, and `McpServerConnection.Close` returned as
soon as the transport and any connect attempt finished. A refresh is started on
a goroutine that the connection did not keep a handle on (`runRefreshLocked` and
`OnUnauthorized` both detach it), so shutdown could exit while `SaveTokens` for a
rotated grant was still in flight. With a refresh token that rotates on use, that
loses the grant and the next request has to sign in again.

`oauthAdapter` now exposes `Settled(timeout)`, which waits on the shared
in-flight `refreshRun` and reports false at the deadline rather than blocking a
shutdown forever. `McpServerConnection` keeps the adapter it hands the transport
in `authAdapter` and `Close` waits on it for at most five seconds after closing
the client and any connect attempt. The five-second bound is pier's own: the
reference awaits the promise with no deadline, which a shutdown cannot afford.

Tests: `TestOAuthAdapterSettledWaitsForAStoredRefresh`,
`TestMcpServerConnectionCloseWaitsForATokenRefresh`

### D727

**A stored empty thinking level is kept and clamped, not replaced by the default.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/sdk.ts:254-260`:

```ts
let thinkingLevel = options.thinkingLevel;
if (thinkingLevel === undefined && hasExistingSession) {
    thinkingLevel = hasThinkingEntry
        ? (existingSession.thinkingLevel as ThinkingLevel)
        : (settingsManager.getDefaultThinkingLevel() ?? DEFAULT_THINKING_LEVEL);
}
```

The arm is chosen by `hasThinkingEntry` **alone**, and the stored value is
assigned as-is. A session whose `thinking_level_change` entry holds an empty
string — a hand-edited or forked file, since `getSessionContextSettings`
(`session-manager.ts:418`) copies `entry.thinkingLevel` verbatim — therefore
reaches `clampThinkingLevel` as `""`, and both later arms skip it because `""`
is not `undefined`. `clampThinkingLevel("")` finds no index in
`EXTENDED_THINKING_LEVELS` and returns `availableLevels[0] ?? "off"`
(`packages/ai/src/models.ts:1337`).

Pier tested the stored value as well (`hasThinkingEntry && existingSession.
ThinkingLevel != ""`), so an empty level looked absent and the global default
was substituted: a session that had recorded `""` on a model supporting
`off…high` came back at the global default (`low`) instead of the clamped first
level (`off`). Go's `""` is the correct spelling of JS `undefined` for an
*absent* level, but here the level is present and empty, which JS distinguishes
and pier did not. The restore arm now chooses by `hasThinkingEntry` alone and a
`set` flag carries "already resolved" so the later `=== undefined` arms do not
re-resolve an empty but present value.

Tests: `TestCreateAgentSessionKeepsAStoredEmptyThinkingLevel`

### D728

**`yankPop` clamps its removal start instead of slicing it negative.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/tui/src/components/input.ts:361-372`:

```ts
const prevText = this.killRing.peek() || "";
this.value = this.value.slice(0, this.cursor - prevText.length) + this.value.slice(this.cursor);
this.cursor -= prevText.length;
```

JS `String.slice` treats a negative end as an offset from the end, so
`"x".slice(0, -1)` is `""` and the call is harmless. Go's slice expression panics
with `slice bounds out of range [:-1]` for the same input, which crashes the
whole process from a keystroke.

The cursor can legitimately fall below `prevText.length` while `lastAction` is
still `"yank"`: `Input.SetValue` clamps the cursor to the new value's length but
does not reset `lastAction`, and production callers reset a dialog's field with
it (`coding/interactive/logindialog.go`, `sessionselector.go`,
`scopedmodelsselector.go`, `treeselector.go`, `modelselector.go`,
`oauthselector.go`). Yanking a long entry, then resetting the field to a short
string, then pressing the yank-pop key reaches it. Every key arm that shortens
the value resets `lastAction` first (`handleBackspace`, the delete-word and
delete-to-line-start arms, `undo`), so the keyboard alone is safe; the exported
`SetValue` is the route.

Pier now computes `max(0, cursor - len(prevText))` for both the slice and the new
cursor, matching `slice(0, n)`'s clamp. When the start is already in range the
two are identical, so every ordinary yank-pop is unchanged.

Test: `TestInputYankPopClampsLikeJSSlice`

### D729

**A non-vision image downgrade keeps a block type it does not know.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/api/transform-messages.ts:42-60`.
`replaceImagesWithPlaceholder` is typed `(TextContent | ImageContent)[]` and its
loop ends with `result.push(block)`, so every non-image block is appended
**unchanged**. Only `block.type === "image"` is rewritten.

The port's parameter is the wider `ContentList`, which also carries
`OpaqueContent` (D554) for a block type this version does not know, and
`OpaqueContent` satisfies `UserContent`, so such a block really does sit in a
user message or a tool result. The loop did `text, _ := block.(TextContent)`
unconditionally and appended that, so an unknown block was silently replaced by
an **empty text block**: `{"type":"futureBlock","v":1}` became
`{"type":"text","text":""}` for any non-vision model. The block's content was
lost from the request, and on the tool-result arm the same rewrite ran through a
`UserContent` filter that would also have dropped a block it could not re-assert.

The loop now appends every non-image block as-is and only reads
`previousWasPlaceholder` from a `TextContent`; a non-text block resets that flag,
which is what `block.text === placeholder` evaluates to when `text` is
`undefined`.

Found by extending `ai/testdata/transform-images/generate.mjs` with a
user-message and a tool-result case that carry a `futureBlock`: the generator
projects every non-text block as `{type: b.type, text: b.text ?? ""}`, and the Go
side of the comparison dropped `OpaqueContent` entirely, so the two projections
had to be made symmetric before the difference was visible. That asymmetry was
its own defect, in the test harness rather than in production.

Tests: `TestTransformImageDowngradeMatchesReference`

### D730

**A context estimate weighs a block type it does not know, and tells a missing
tool argument from a null one.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/utils/estimate.ts:60-68` and
`:22-28`. `estimateMessageTokens` walks an assistant message's blocks with
`if (block.type === "text") … else if (block.type === "thinking") … else
chars += block.name.length + safeJsonStringify(block.arguments).length`. The
last arm is a bare `else`, so **any** block that is neither text nor thinking is
weighed as a tool call. `safeJsonStringify` is `JSON.stringify(value) ??
"undefined"`, so a member that is absent (JavaScript `undefined`) contributes
the nine characters of `"undefined"` while an explicit `null` contributes the
four of `"null"`.

Two divergences came from the port's typed `switch`:

- It had cases only for `TextContent`, `ThinkingContent` and `ToolCall`, so an
  `OpaqueContent` (D554) fell through and added **zero**. An assistant message
  holding `{"type":"futureBlock","name":"abc","arguments":{"a":1}}` plus
  `{"type":"text","text":"hello"}` estimated 2 tokens where the reference
  estimates 5 (3 + 7 + 5 chars, `ceil(15/3.5)`).
- `safeJSONStringify` marshalled a nil argument to `"null"`. A `ToolCall` whose
  stored line omits `arguments` decoded to a nil `json.RawMessage`, which then
  weighed 4 characters instead of 9: 3 tokens where the reference gives 4.

The estimate feeds `ClampMaxTokensToContext`, so an under-count hands the model
more output room than the window allows, and compaction triggers late.

The last arm is now a `default` that reads `name` and `arguments` out of an
opaque block's own bytes, and `safeJSONStringify` spells a nil (or a nil
`json.RawMessage`) as `"undefined"`. The reference **throws** a `TypeError` on an
unknown block with no `name`; pier counts it as an empty name and no arguments,
because crashing a context estimate is not a behaviour worth reproducing.

Tests: `TestEstimateMessageTokensCountsAnUnknownAssistantBlock`,
`TestEstimateMessageTokensDistinguishesAnAbsentArgumentsMember`

### D731

**The tmux capability probe gives up after 250 ms on the clock, not just by
cancelling the child.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/tui/src/terminal-image.ts:55-69`.
`probeTmuxHyperlinks` runs `execSync("tmux display-message -p
'#{client_termfeatures}'", { timeout: 250 })` and catches everything, so the
answer arrives within roughly a quarter second whatever the child does.

The port used `exec.CommandContext(ctx, ...).Output()` with the same 250 ms
deadline. That deadline kills the **direct** child, but `Output` returns only
once the stdout pipe reaches EOF, so any process still holding the write end
keeps the call alive. Measured with a `tmux` stub on `PATH`:

- `sleep 3` as the direct child: **3.0 s**, not 250 ms.
- a child that exits at once but leaves `(sleep 3; echo late) &` behind:
  **3.0 s**.
- Node's `execSync` with the same stub and the same 250 ms timeout throws
  `ETIMEDOUT` at **254 ms**.

`TmuxForwardsHyperlinks` is called from `cmd/main.go:679` through
`DetectTerminalCapabilities`, so this was a startup stall: a wrapper script or a
tmux build that leaves a helper holding stdout held the CLI for as long as that
helper lived. A user could only escape it by unsetting `TMUX`.

The probe now runs `Output` on a goroutine and selects on the result against
`ctx.Done()`, returning "no forwarding" as soon as the deadline passes. The
reader goroutine is left to finish when the writers close, and it holds no state
the caller reads, so nothing is leaked or raced.

Tests: `TestTmuxForwardsHyperlinksGivesUpAtTheTimeout`

### D732

**A row or column percentage divides before multiplying, as the reference
writes it.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/tui/src/tui.ts:1421-1447`:

```js
const maxRow = Math.max(0, availHeight - effectiveHeight);
const percent = parseFloat(match[1]) / 100;
row = marginTop + Math.floor(maxRow * percent);
```

The port computed `math.Floor(maxRow * percent / 100)`. `Math.floor` is not
distributive over those two spellings: `0.29` is a little below the decimal
value, so `100 * 0.29 = 28.999999999999996` floors to **28**, where
`100 * 29 / 100` lands exactly on **29**. Measured 86 differing
(row, percent) pairs over `maxRow` 0-400 and percent 0-100 in tenths; for
example 29% of 100 rows, 58% of 50, 70% of 90, and 5.6% of 125 (reference 6,
port 7). An overlay placed by `row: "29%"` sat one row lower than upstream, and
a `col` percentage one column further right.

`percentOf`, which resolves a width or maxHeight percentage, is **unchanged**:
the reference's `parseSizeValue` (`tui.ts:253-262`) multiplies first there,
`Math.floor((referenceSize * parseFloat(match[1])) / 100)`, so the port's
`floor(reference * percent / 100)` already matches. Only `percentPosition` had
the order reversed.

Reachable through the exported `OverlayOptions.RowPercent`/`ColPercent`, which
`tui/render.go:970,979` resolves for every overlay. No caller inside either tree
passes a row or column percentage today, so no shipped screen changed; the API
promised upstream's placement and now delivers it.

Tests: `TestOverlayPercentPositionMatchesTheReferenceOrder`

### D733

**The PATH lookup gives up after its timeout on the clock, not only when the
context fires.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/utils/shell.ts:66`.
`findExecutableOnPath` runs `spawnSync("which", [executable], { encoding:
"utf-8", timeout: 5000 })` and ignores everything on failure, so the answer
arrives within five seconds whatever the child does.

The port used `exec.CommandContext(ctx, ...).Output()` with the same 5 s
deadline. That deadline kills the **direct** child, but `Output` returns only
once the stdout pipe reaches EOF, and `which` is a shell script on many systems:
it can exit at once and leave a descendant holding the write end. The lookup then
outlives its budget by however long that descendant lives. Measured with a
`which` stub on `PATH` that exits immediately and leaves `( exec sleep 3 ) &`
behind, against a 250 ms budget:

- before the fix: **3.002429632 s**;
- Node's `spawnSync` with the same stub and the same 250 ms timeout:
  `ETIMEDOUT` at **252 ms**;
- after the fix: **0.25 s**.

This is D731's defect in a sibling file. `findExecutableOnPath` is called from
`GetShellConfig`, which every shell-command spawn runs, so the stall delayed
command execution itself rather than one startup probe.

`shellLookupCommand` sets `cmd.WaitDelay` to the same budget. `WaitDelay` bounds
an exited child's unclosed pipes and its timer starts when `Wait` observes that
the child has exited, so it covers this shape without the goroutine-and-select
that D731 needed for a child which does not exit. The behaviour is unchanged:
the reference also returns no path on a timeout, because `result.status` is not 0.

Tests: `TestFindExecutableOnPathGivesUpWhenAGrandchildHoldsStdout`

### D734

**An OAuth scope string is split on JavaScript's `\s`, not on Go's Unicode space
set.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/ai/src/auth/oauth/openai-chatgpt.ts:169`:
`const scopes = scope.trim().split(/\s+/).filter(Boolean)`. The stored `scopes`
array and the direct-token-scope gate both come from that split.

The port used `strings.Fields`, which splits on `unicode.IsSpace`. The two
classes disagree on exactly two code points, in opposite directions, over
U+0000–U+10FFFF:

| code point | Go `unicode.IsSpace` | JavaScript `\s` |
| --- | --- | --- |
| U+0085 (NEL) | separator | **not** a separator |
| U+FEFF (BOM) | not a separator | **separator** |

Both differences reach the gate, in both directions, measured against the
reference's own expression:

- `"openid\u0085chatgpt.tokens.use.direct"`: JavaScript sees one token, so the
  grant is **rejected**; `strings.Fields` split it and the port **accepted**.
- `"openid\ufeffchatgpt.tokens.use.direct"`: JavaScript sees two tokens and
  accepts; `strings.Fields` kept the BOM glued, so the port **rejected** a valid
  grant.

The split also decides the persisted `scopes` entry, so a BOM- or NEL-separated
grant stored a different array than the reference does. A 22-shape differential
against `scope.trim().split(/\s+/).filter(Boolean)` differed on **22 of 22**
before the fix and **0 of 22** after.

The line now uses `ai.JSSplitWhitespace`, the same helper D599 introduced for the
tool-prompt normalizers, so the class is JavaScript's everywhere.

Tests: `TestOpenAIChatGPTCredentialSplitsScopesOnJavaScriptWhitespace`

### D735

**The stored-credential listing sorts provider ids by UTF-16 code units.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/cli/auth-logout.ts:41`:
`stored.map((credential) => credential.providerId).sort()`. `Array.prototype.sort`
with no comparator compares the strings' UTF-16 code units.

The port used `slices.Sort`, which compares UTF-8 bytes. The two orders differ for
any id holding a supplementary scalar or the replacement character, because UTF-8
keeps the surrogate block's encodings high while UTF-16 sorts a surrogate first:
for `["zeta", "\uFFFD", "alpha", "\U0001F600"]` JavaScript emits
`alpha, zeta, 😀, �` and byte order emits `alpha, zeta, �, 😀`.

A provider id is an `auth.json` key, so its text is arbitrary. The listing now
sorts with `compareUTF16`, the helper D473 introduced for the compaction file
lists.

Tests: `TestAuthLogoutListsStoredProviderIDsInUTF16Order`

### D736

**The session listing orders file names by descending locale collation.**

Reference: pi v1.7.0 (`fb0fe823`), `core/session-manager.ts:965`:
`.sort((a, b) => b.localeCompare(a))`. That is descending **root collation**, so an
accented name sorts next to its base letter rather than after every ASCII name,
and a lowercase name sorts after its uppercase partner.

The port did `slices.Sort` then `slices.Reverse`, i.e. descending byte order. For
`a.jsonl, B.jsonl, é.jsonl, z.jsonl, A.jsonl` the reference lists
`z, é, B, A, a` and byte order listed `é, z, a, B, A`, which is the order the
`/resume` list shows.

`scanSessionDirWithProgress` now sorts with `CompareRootCollation`, the helper
D257 introduced so provider and footer ordering use root collation rather than
the host locale.

Tests: `TestScanSessionDirOrdersNamesByDescendingLocaleCollation`

### D737

**The login provider listing sorts ids by UTF-16 code units.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/cli/auth-login.ts:52`:
`.map((candidate) => candidate.id).sort()`. `Array.prototype.sort` with no
comparator compares the strings' UTF-16 code units.

The port used `slices.Sort`, which compares UTF-8 bytes. This is D735 in the
sibling command, and the same configuration reaches both: a provider id is a
`models.json` key, so an id holding a supplementary scalar or U+FFFD orders
differently. For `zeta, U+FFFD, alpha, U+1F600` JavaScript emits
`alpha, zeta, 😀, �` and byte order emitted `… zeta, �, 😀`.

The `Providers:` hint on an unknown provider now sorts with `compareUTF16`, the
helper D473 introduced for the compaction file lists, so both `auth login` and
`auth logout` list ids in the reference's order.

Tests: `TestAuthLoginListsProviderIDsInUTF16Order`

### D738

**The keybinding migration orders extra keys by UTF-16 code units.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/core/keybindings.ts:308-310`:
`Object.keys(config).filter((key) => !Object.hasOwn(ordered, key)).sort()`,
rendered by `JSON.stringify(config, null, 2)`. `Array.prototype.sort` with no
comparator compares the strings' UTF-16 code units.

The port used `slices.Sort`, which compares UTF-8 bytes. For the extra keys
`zeta, U+FFFD, alpha, U+1F600` the reference writes
`alpha, zeta, 😀, �` and byte order wrote `alpha, zeta, �, 😀`.

This reaches disk, not just the screen: `marshalOrderedKeybindings` renders the
migrated config that `MigrateKeybindingsFile` publishes atomically (D454), so a
legacy `keybindings.json` holding such a key was rewritten in an order the
reference would not produce.

Both `orderKeybindingsConfig` and `marshalOrderedKeybindings` now sort with
`coding.CompareUTF16`, newly exported from the helper D473 introduced.

Tests: `TestMarshalKeybindingsSortsExtrasByUTF16Order`

### D739

**A LaTeX bare argument keeps an astral character whole.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/tui/src/latex.ts:1275`:
`const value = this.source[this.position] ?? ""`. Indexing a JavaScript string
yields **one UTF-16 code unit**, so `parseRequiredArgumentValue` consumes half of
a surrogate pair:

| source | reference output | port output |
| --- | --- | --- |
| `\frac😀b` | `(\ud83d)/\ude00b` | `(😀)/b` |
| `\sqrt😀]` | `√(\ud83d)\ude00]` | `√(😀)]` |
| `\frac𝟙a` | `(\ud835)/\udfd9a` | `𝟙/a` |

All three renderings were taken from the compiled pin
(`pi/packages/tui/dist/latex.js`).

A Go string cannot hold an unpaired surrogate, so the split cannot be reproduced:
`string(rune(0xD83D))` encodes as U+FFFD, which would turn the reference's mangled
pair into `(�)/b` — strictly worse than the character it started from. The port
therefore reads the whole rune and renders the argument intact, which is D253 and
D499's rule applied to the LaTeX parser: never emit text a Go string cannot
represent, and never substitute a replacement character where the input was valid.

This reaches the screen: `\frac`, `\sqrt`, `\binom` and every other
`parseRequiredArgument` caller accept a bare single-character argument, so a
document with `$\frac😀b$` renders differently. The difference is that the
reference's output is corrupt and the port's is not; the pin and the parser agree
on every BMP input, which the 2,164-case differential above confirms.

Tests: `TestLatexKeepsAnAstralArgumentWhole`

### D740

**A link label is lowercased before its whitespace is collapsed.**

Reference: pi v1.7.0 (`fb0fe823`), `marked` 18.0.11 as vendored in
`pi/node_modules/marked/lib/marked.esm.js`: `def()` computes
`t[1].toLowerCase().replace(multipleSpaceGlobal, " ")` and `reflink()` computes
`(n[2]||n[1]).replace(multipleSpaceGlobal, " ")` then indexes with
`s.toLowerCase()`, where `multipleSpaceGlobal` is `/\s+/g`. Lowercasing comes
first on both paths.

The port collapsed whitespace first, on the reasoning that an expansion such as
`İ` → `i` + combining dot could otherwise introduce a space. That reasoning holds
— no code point in Unicode lowercases into or out of the `\s` class, checked over
U+0000–U+10FFFF — but the *order is still observable* for a different reason:
Greek sigma lowercases to the final form `ς` only at the end of a word, and
collapsing first turns a whitespace code point into a space, which can make a
sigma look word-final.

| label | reference | port before |
| --- | --- | --- |
| `aΣ\ufeffb` | `aσ b` | `aς b` |
| `İZΣ\ufeffB` | `i̇zσ b` | `i̇zς b` |
| `Σ\ufeffΣ` | `σ ς` | `σ σ` |

The reference sees the original neighbours (BOM is not a word boundary) and gives
`σ`; collapsing first made the sigma word-final and gave `ς`. This reaches
resolution: a definition label and a reference label containing the same text
still match, but a label whose sigma position differs now normalizes the same way
both sides do. A 941-label differential against the reference expression differed
on **3** before the change and **0** after.

Tests: `TestLinkLabelLowercasesBeforeCollapsingWhitespace`

### D741

**A frontmatter block indented with a tab rejects the file.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/coding-agent/src/utils/frontmatter.ts:32`
parses the block with the real `yaml` package, which throws
`Tabs are not allowed as indentation` for a tab used as indentation. Both callers
(`core/skills.ts`, `core/prompt-templates.ts`) turn that throw into a rejected
file with a warning, exactly as D712 records for a duplicate key.

The port's hand-written parser counts indentation with `yamlIndentWidth`, which
only counts spaces, so a tab-led line looked like a **top-level entry at indent
0** and its text was folded into the previous value:

| block | reference | port before |
| --- | --- | --- |
| `\ta: 1` | throws | `{a: "1"}` |
| `a:\n\tb: 1` | throws | `{a: "b: 1"}` |
| `a: v\n\tb: 1` | throws | `{a: "v b: 1"}` |

The second row is the visible one: a malformed skill loaded with a garbled
description instead of being dropped. The loop now reports the reference's
wording as `Err` when a line's leading whitespace contains a tab, so both callers
take their existing reject path.

A tab *inside* a value stays legal (`a: x\ty` is `{a: "x\ty"}` on both sides), and
a tab after the `---` delimiter never reaches the block, because the reference
slices from offset 4.

Tests: `TestParseFrontmatterRejectsTabIndentation`

### D742

**A scheme allowlist folds ASCII case, not Unicode case.**

Reference: pi v1.7.0 (`fb0fe823`). JavaScript's `i` flag without `/u` folds
**ASCII only**; Go's `(?i)` applies Unicode simple folding, which maps U+017F
(LATIN SMALL LETTER LONG S) onto `s`. Four `i`-flagged sites were affected:

- `core/export-html/ansi-to-html.ts:200` `const SAFE_LINK_REGEX = /^(?:https?:|mailto:)/i`
- `utils/changelog.ts:14` `const URL_SCHEME_RE = /^[a-z][a-z0-9+.-]*:/i`
- `utils/paths.ts:114` `filePath.match(/^\/(?:mnt\/|cygdrive\/)?([a-z])(?:\/(.*))?$/i)`
- `packages/ai/src/utils/retry.ts:4` `new RegExp(patterns.join("|"), "i")`

The port wrote all four as Go `(?i)`, so `ſ` matched an `s`:

| input | reference | port before |
| --- | --- | --- |
| `httpſ://evil` (OSC 8 href) | plain text | `<a href="httpſ://evil">` |
| `httpſ://a` (changelog target) | repository path | returned as a URL |
| `/ſ/x` (Windows shell path) | `/ſ/x` | `S:\x` |
| `inſufficient_quota` (error text) | non-retryable | retryable |

The first row is the security-relevant one: `SAFE_LINK_REGEX` is the allowlist
that decides whether an exported page carries a live `<a href>` at all, and it
emitted a link the reference leaves inert. The fourth changes a **retry
decision** on every provider error: a billing exhaustion misread as transient is
retried until the attempt budget runs out.

Every pattern now spells the ASCII pairs out (`[hH][tT][tT][pP][sS]?:`,
`^[a-zA-Z][a-zA-Z0-9+.-]*:`, `([a-zA-Z])`, `[sS]`), the same way
`compileOverflowPattern` already translated its own `/i` sources. Character
classes need the same expansion, not just the literals: dropping `(?i)` on its
own made `[^a-z0-9]` stop excluding `Z`, so `Z503` and `ECONNRESETTING` stopped
being rejected as bounded words. `expandASCIIFolding` rewrites a class body
(`^a-z0-9` to `^a-zA-Z0-9`, a bare `a` to `aA`) and leaves escapes alone. Verified
exhaustive rather than sampled:

- the two scheme patterns: every rune U+0000–U+2FFF in every position of
  `https:` and `mailto:`, **0 divergences over 14 positions × 12,288 runes**;
- the retry patterns: every rune U+0020–U+024F plus U+017F/U+212A/U+1E9E/U+0130
  and the JS whitespace set in every position of five literals **plus** every
  prefix/suffix combination from `{"", Z, a, 1, _, -, " ", é, ſ}` around `429`,
  `500`, `520`, `ECONNRESET` and `EPIPE`, compared against the real
  `new RegExp(..., "i")` in node — **12 differences of 71,175 before; 0 of
  50,405 after**, the second corpus being the one that covers the classes;
- the Windows path pattern agrees on 7/7 shapes, including `/c`, `/c/` and
  `/notadrive/x`.

Tests: `TestAnsiToHTMLRejectsANonASCIISafeScheme`,
`TestNormalizeWindowsShellPathRejectsANonASCIIDriveLetter`,
`TestProviderErrorPatternsFoldASCIIOnly`

### D743

**A reference `\s` means JavaScript's whitespace set, not Go's.**

JavaScript's `\s` is the full Unicode space set (TAB, LF, VT, FF, CR, space,
NBSP, U+1680, U+2000–U+200A, U+2028, U+2029, U+202F, U+205F, U+3000, U+FEFF).
Go's `\s` in RE2 is ASCII only: `[\t\n\f\r ]`. Four patterns were copied from the
reference verbatim and kept Go's meaning.

| reference | pattern | observable |
| --- | --- | --- |
| `utils/changelog.ts:15` | `INLINE_MARKDOWN_LINK_RE` | `[doc](\u00a0foo.go)` was rewritten into a GitHub URL carrying `%C2%A0`; the reference leaves the line untouched |
| `utils/changelog.ts:136` | `/##\s+\[?(\d+)\.(\d+)\.(\d+)\]?/` | `## \u00a01.2.3` produced **no entry at all**; the reference parses it |
| `modes/interactive/interactive-mode.ts:986` | `/##\s+\[?(\d+\.\d+\.\d+)\]?/` | the collapsed "Updated to v…" notice fell back to the running version instead of the release in the changelog |
| `core/export-html/index.ts:52` | `/^rgb\s*\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*\)$/` | `rgb\u00a0(1, 2, 3)` was not recognized as a colour and went unadjusted |
| `packages/ai/src/utils/retry.ts:4` | `new RegExp(patterns.join("|"), "i")` | `{"code"\u00a0:\u00a01308}` and `"type"\u00a0:\u00a0"api_error"` matched neither the non-retryable nor the retryable pattern |

Every pattern now interpolates `ai.JSWhitespaceClass`, the helper the tree
already uses for `String.split(/\s+/)` and the pattern translations.
`buildProviderErrorPattern` gained a `\s` case beside its existing `.`
translation, since it escapes other backslash pairs verbatim.

The `## \u00a0…` row is worth stressing: the caller's `strings.HasPrefix(line,
"## ")` test does **not** mask it, because that prefix consumes only the ASCII
space and leaves the NBSP for the pattern. I checked that rather than assuming
it, and the probe showed `entries=0` against the reference's 1.

Verified exhaustive rather than sampled: every rune U+0000–U+3FFF in three
positions of the changelog version and inline-link shapes (**98,304 cases, 0
divergences**), in five positions of the rgb shape (**61,440 cases, 0
divergences**), and in the retry sources' `\s` positions, each compared against
the real pattern in node.

Tests: `TestNormalizeChangelogLinksRejectsAUnicodeSpacedTarget`,
`TestParseChangelogAcceptsUnicodeSpaceAfterTheHeaderMarker`,
`TestChangelogLatestVersionAcceptsUnicodeSpace`,
`TestAdjustBrightnessAcceptsUnicodeSpacesInAnRGBColor`,
`TestProviderErrorPatternsUseJavaScriptWhitespace`

### D744

**A failed availability pass leaves the snapshot alone.**

Reference: pi v1.7.0 (`fb0fe823`), `core/model-runtime.ts:345-372`.
`runAvailabilityRefresh` awaits one `Promise.all` of three reads — `getAvailable`,
the per-provider `checkAuth` map, and `credentials.list` — and only then assigns
`this.snapshot`. A rejection therefore propagates out of the `await` **before**
the assignment, and `queueAvailabilityRefresh`'s catch records
`availabilityError` and rethrows.

The port awaited the two model reads, then flattened a failed credential list to
`nil` and assigned the snapshot anyway:

```go
credentials, credErr := r.creds.List(ctx)
waitGroup.Wait()
if credErr != nil {
	credentials = nil
}
```

That is not a harmless default. A transient credential-store failure replaced a
good snapshot with one whose `StoredProviders` was empty, so
`GetProviderAuthStatus` returned `{Configured: false, Source: ""}` where it had
returned `{Configured: <resolved>, Source: "stored"}`. The reference's own
comment at `model-runtime.ts:658-661` says the stored credential must still be
visible so "the UI can tell this apart from no credential at all"; the port
erased that distinction, and recorded no error either, so nothing surfaced the
failure.

The port already had this guard for a **cancelled** pass, with a comment
explaining that building a snapshot from nothing replaces a good one with an
empty list. A failed credential read is the same shape and now takes the same
exit, plus `recordFullAvailabilityError`, which mirrors the reference catch by
recording only for the newest pass and only when the context is live.

Tests: `TestModelRuntimeFailedCredentialListKeepsSnapshot`

### D745

**An image model's `imageOutput` rate survives `models.json`.**

Reference: pi v1.7.0 (`fb0fe823`), `core/provider-composer.ts`.
`mergeCompat`'s sibling for cost (`:190-199`) copies six rates:
`input`, `output`, `cacheRead`, `cacheWrite`, **`imageOutput`** and `tiers`, each
as `override.cost.X ?? model.cost.X`. The definition path (`:244`) passes
`definition.cost` straight through. `imageOutput` is a real, priced field
(`packages/ai/src/providers/model-schema.ts:69`, summed into usage by
`core/usage-totals.ts:43-44`): image output tokens bill at that rate and the rest
of output at `output`.

Both pier structs omitted it, so the rate was **silently dropped** in two
directions:

| path | input | port before |
| --- | --- | --- |
| override (`applyModelOverride`) | `cost: {"output": 3, "imageOutput": 55}` over a base of 40 | kept 40 |
| definition (`modelFromJSON`) | `cost: {"input": 1, "output": 2, "imageOutput": 40}` | `ImageOutput` nil |

`ModelsJSONCostOverride` and `ModelsJSONCost` now carry `ImageOutput *float64`,
and `applyModelOverride` merges it beside the other four rates. It is on
`ModelsJSONCost`, **not** on the embedded `ModelsJSONCostRates`, because the
reference puts it on `ModelCostSchema` alone: `ModelCostTierSchema` spreads
`ModelCostRatesProperties` without it (`model-schema.ts:61-66`), so
`cost.tiers[].imageOutput` is not a field. Placing it on the shared rates struct
was my first attempt and would have accepted a tier key the reference rejects. A pointer keeps "unset" distinct from "free": the reference uses `??`, so
an absent override must inherit the base rate rather than become a zero price,
and an absent definition must stay `nil` so `ai.ModelCost`'s documented
"nil prices image output at `output`" rule still applies. The base model is not
mutated (it is copied, and the merge writes only the copy).

Tests: `TestApplyModelOverrideKeepsImageOutputCost`,
`TestModelFromJSONKeepsImageOutputCost`

### D746

**Every reference compat field is settable from `models.json`.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/ai/src/providers/compat-schema.ts`.
The models.json compat union is assembled from seven property blocks —
`OpenAICompletions`, `OpenAIResponses`, `AnthropicMessages`, `Bedrock`,
`MistralConversations`, `Google` and `SystemOne` — giving **47** distinct keys.

The port's `ModelsJSONCompat` struct and its hand-maintained `compatFields`
validation table each carried 44. Three fields were missing from **both**, so a
user could not set them at all:

| field | reference | consumed by |
| --- | --- | --- |
| `supportsReasoningReplay` | `compat-schema.ts:543` | `bedrock-converse-stream.ts:1092`, `ai/bedrock_converse.go:407` |
| `imageInput` (`assets` / `images` / `state-image-urls`) | `compat-schema.ts:585` | `system-one-shared.ts:218` |
| `sendImageOptInHeader` | `compat-schema.ts:591` | System One image requests |

The loss was silent: decoding a compat that set them and re-marshalling produced
`{}`, and — because the fields were also absent from `compatFields` — validation
did not report them either, so `models.json` looked accepted while the setting
went nowhere.

This is the D745 class again, in the sibling structure: a hand-written mirror of
a generated schema drifts when the schema grows, and nothing fails at compile
time. The `ai`-side structs already had all three (`ai.BedrockCompat`,
`ai.SystemOneCompat`), so only the models.json decode layer was short.

Both the struct and the validation table now carry all 47, and the
`imageInput` literal list matches the reference's three values exactly. Verified
by extracting every key from all seven property blocks and diffing both
directions: **47 reference keys, 47 Go fields, 0 missing, 0 extra** on both.

Tests: `TestModelConfigKeepsEveryCompatField`

### D747

**A non-finite quotient is not an integer multiple.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/schema/src/checks.ts:320-322`:

```ts
const q = v / d;
if (Number.isInteger(q)) return true;
if (!Number.isFinite(q)) return v % d === 0;
```

`Number.isInteger` is **false** for `Infinity` and `NaN`. The port tested the
opposite way round:

```go
q := value / divisor
if q == math.Trunc(q) { return true }          // math.Trunc(+Inf) == +Inf
if !isFiniteJSONNumber(q) { return math.Mod(value, divisor) == 0 }
```

`math.Trunc(+Inf)` is `+Inf`, so an **overflowing** quotient satisfied the first
branch and every such value was reported as an exact multiple. A `multipleOf`
constraint whose divisor is far below the value's magnitude lets `v / d`
overflow to `+Inf`:

| value | divisor | reference | port before |
| --- | --- | --- | --- |
| `1e308` | `1e-308` | reject | accept |
| `1e308` | `0.01` | reject | accept |
| `3` | `1e-308` | reject | accept |
| `1` | `1e-320` | reject | accept |

The consequence is a **validation hole**, not a cosmetic one: a tool argument
that violates a `multipleOf` constraint was accepted, and the model's call then
reached the tool with an out-of-contract value.

The fix orders the two tests as the reference does — finiteness first — and
keeps the existing `math.Mod` fallback for the genuinely-separated case
(a finite quotient is now handled by the decimal comparison).

Tests: `TestValidateToolArgumentsMatchesPiSchemaProbes`

### D748

**`format: "regex"` is validated by RE2, so its verdict differs from the reference in both directions.**

Reference: pi v1.7.0 (`fb0fe823`),
`packages/schema/src/formats/typebox/regex.ts`:

```ts
export function IsRegex(value: string): boolean {
	try { new RegExp(value, "u"); return true; } catch { return false; }
}
```

The verdict is "does V8 accept this as an ECMAScript `/u` pattern". The port
answers with Go's `regexp.Compile`, i.e. RE2. The two engines are not the same
language, so `format: "regex"` disagrees wherever they do — measured on a 38-case
corpus, **16 differences, in both directions**:

| pattern | reference | port | why |
| --- | --- | --- | --- |
| `(?=a)b`, `(?!a)b`, `(?<=a)b`, `(?<!a)b` | valid | **rejected** | RE2 has no lookaround |
| `(a)\1` | valid | **rejected** | RE2 has no backreferences |
| `\u{1F600}`, `[^]`, `[]`, `\cA` | valid | **rejected** | escapes RE2 does not know |
| `a{1000000000}` | valid | **rejected** | RE2 caps repetition |
| `[[:alpha:]]` | **invalid** | accepted | POSIX class, not ECMAScript |
| `a{,2}` | **invalid** | accepted | RE2 allows the omitted bound |
| `]` | **invalid** | accepted | literal in RE2, unterminated class in JS |
| `(?i)a`, `(?s)a` | **invalid** | accepted | inline flags, not ECMAScript |
| `\p{Greek}` | **invalid** | accepted | JS needs `\p{Script=Greek}` |

This is **not fixable here**. Closing either direction needs an actual
ECMAScript regex engine, which means a new module dependency; AGENTS.md restricts
static analysis and vendored parsers to the Go toolchain, and the pin's own
`pi-schema` package has no Go equivalent. D303 made the same call for session
search, where the difference only selects fewer sessions. This row records the
same divergence on the tool-argument path, which is the more sensitive of the
two.

The practical asymmetry matters: the **rejected** direction makes a schema accept
*fewer* argument values than upstream, so a tool call the reference allows fails
validation with "expected format regex". The **accepted** direction is the
permissive one, and a pattern a JS runtime would reject can pass. Neither is
reachable from the built-in tools, whose schemas constrain no `format: "regex"`
argument; the keyword exists for custom schemas.

Both directions are pinned by
`TestFormatRegexVerdictsDivergeFromJavaScriptAsRecorded`, which fails if either
side changes, and the constructs both engines agree on (`^a+$`, `a|b`, `(?:a)`,
`\d+`, `a{2,}`, `(?<n>a)`) stay accepted.

### D749

**A coercion's case fold is JavaScript's `toLowerCase`, not Go's `strings.ToLower`.**

Reference: pi v1.7.0 (`fb0fe823`), `packages/schema/src/coerce.ts:458,482,491,499`.
Every string-to-primitive converter tests `value.toLowerCase()` against a pure
ASCII target (`"true"`, `"false"`, `"undefined"`, `"null"`).

Go's `strings.ToLower` and JavaScript's `toLowerCase` agree on ASCII but not on
U+0130 (LATIN CAPITAL LETTER I WITH DOT ABOVE): Go folds it to a single `i`,
while JavaScript produces `i` followed by U+0307 COMBINING DOT ABOVE. So
`"undefİned"` lowercases to `"undefined"` in Go — a match — and to
`"undefi̇ned"` in JavaScript, which is not.

Five converters used `strings.ToLower`: `tryPiBigInt`, `tryPiUndefined`,
`tryPiNumber`, `tryPiBoolean`, and the number path's boolean fallback. All now
use `ai.JSLower`.

| input | reference | port before |
| --- | --- | --- |
| `"undefİned"` for a `type: "undefined"` property | reject (expects undefined, got string) | **accept**, coerced to undefined |

The consequence is on the tool-argument path: a value the reference rejects
satisfied a required `undefined`-typed property, so the coercion silently
accepted a string the model was not supposed to be able to send. The other four
sites cannot diverge, because their targets contain no `i` that U+0130 could
fold into — but they were changed for the same reason the whole class exists:
the fold must be the reference's, not an approximation that happens to work for
today's literals.

Test: `TestValidateToolArgumentsMatchesPiSchemaProbes`

### D750

**A case-insensitive name comparison folds with JavaScript's `toLowerCase` when the folded value selects behaviour.**

Reference: pi v1.7.0 (`fb0fe823`). Two sites fold a caller- or model-supplied
string with `toLowerCase()` and branch on the result:

- `api/anthropic-messages.ts:138-146` — `toClaudeCodeName` and
  `fromClaudeCodeName` match an emitted tool name against the registered tools.
- `api/google-shared.ts:78,229` — `usesGoogleThinkingLevel` and
  `getGeminiMajorVersion` match a model id against ASCII gemini patterns.

Go's `strings.ToLower` folds U+0130 (LATIN CAPITAL I WITH DOT ABOVE) to a single
`i`; JavaScript's `toLowerCase` produces `i` plus U+0307. Any string containing
U+0130 therefore folds differently, and it is not exotic: it is the ordinary
capital form of `i` in Turkish and Azerbaijani text.

| input | reference | port before |
| --- | --- | --- |
| tool `"Wİdget"` registered, model emits `"widget"` | no match, name stays `"widget"` | matched `"Wİdget"` |
| model id `"gemİni-3-pro"` | thinking**Budget** path | thinking**Level** path |

Both change behaviour, not just spelling. The tool-name result becomes
`ToolCall.Name`, which selects the tool, so a false match dispatches the model's
call to the wrong tool. The Google one picks between the discrete `thinkingLevel`
control and the token `thinkingBudget` in the outgoing request, so the two send a
different request shape to the same endpoint.

Five sites now use `ai.JSLower`: both Claude Code name helpers and all three
Google id folds.

The direction of the fix is deliberately *less* permissive for tool names: a
model that emits `"widget"` can no longer reach a tool registered as `"Wİdget"`,
because the reference cannot either.

Tests: `TestClaudeCodeToolNamesFoldLikeJavaScript`,
`TestUsesGoogleThinkingLevelFoldsLikeJavaScript`

### D751

**The models-store read cache is never evicted by a store opened on another path.**

Reference: pi v1.7.0 (`fb0fe823`), `core/models-store.ts:47-56`. A single
process-global slot caches the most recently used path's read state:

```ts
this.readState =
	sharedModelsFileReadState?.path === this.path ? sharedModelsFileReadState.readState : { data: {} };
if (!sharedModelsFileReadState) sharedModelsFileReadState = { path: this.path, readState: this.readState };
```

The comment above it — "Optimize the common path without retaining an unbounded
set of custom paths" — explains the single slot. The `if` fills it **only while it
is empty**, so opening a store on a different path leaves the cached entry alone
and re-opening the first path still gets the cached state.

The port overwrote the slot whenever the path differed:

```go
if sharedModelsFilePath == "" || sharedModelsFilePath != normalized {
	sharedModelsFilePath = normalized
	sharedModelsFileData = store.readState
}
```

Once any store had been opened on a second path, re-opening the first returned a
fresh `modelsFileReadState` with no `revision`. `readLatest`'s fast path —
"same file revision as last read, so serve the snapshot" — could then never
match, and **every** subsequent `Read` took the storage lock and re-parsed the
whole file.

Measured on the same fixture (`{"p":{"models":[{"id":"m1"},{"id":"m2"}]}}`), with
a store opened on another path between reads:

| | before | after |
| --- | --- | --- |
| `Read` after another path opened | **138 µs/op** | **5.6 µs/op** |
| `Read` on a warm cache (control) | 5.4 µs/op | 5.4 µs/op |

So the eviction cost **25×** on every catalog read, and the port paid it whenever
the process had touched a second `models-store.json`. Correctness never broke —
`Read` and `Write` both fall back to the locked storage path and the file is
always read under the lock — but this is a measured stall on a read that the
reference serves from memory, so D751 fixes it as the reference does.

Test: `TestFileModelsStoreKeepsItsSharedReadStateAfterAnotherPath`

### D752

**A slash-separated provider prefix is chosen by the longest raw provider id, not the longest trimmed one.**

Reference: pi v1.7.0 (`fb0fe823`), `core/model-resolver.ts:135-136`. Provider ids
may contain `/` themselves, so `splitProviderPrefix` keeps the longest known id:

```ts
const prefix = provider.trim().toLowerCase();
if (!prefix || (best && best.provider.length >= provider.length)) continue;
```

The guard compares `best.provider.length` with `provider.length` — the **raw**
ids, before `trim()`. The port compared `len(prefix)` against `len(prefix)`, i.e.
the trimmed lowercase forms. The two agree whenever no provider id has
surrounding whitespace, but a padded id (`models.json` keys and virtual-model
providers are stored verbatim; the reference only rejects an id that is blank
*after* trimming) makes the padded entry longer than its neighbour while the two
trimmed prefixes are equal. The port then kept whichever came later in catalog
order, the reference kept the longer raw id.

Observable in both directions. With providers `ab` (model `other`) and
`  ab  ` (model `x`):

| reference text | the reference | the port before D752 |
| --- | --- | --- |
| `ab/x` | resolved to `  ab  `/`x` | not-found |
| `ab/other` | not-found | resolved to `ab`/`other` |

So a padded provider's models were unreachable through `provider/model` while the
neighbour's models were reachable through the padded provider's name — the
opposite of what the catalog contains. Driven against the compiled
`dist/core/model-resolver.js` over 17 references, the port now agrees on all of
them.

Test: `TestSplitProviderPrefixKeepsTheLongestRawProvider`

### D753

**A streamed SSE event is compared and parsed the way the openai SDK does, with no trim.**

Reference: pi v1.7.0 (`fb0fe823`), `openai/core/streaming.mjs:100` and
`:105-109`. pi calls `client.chat.completions.create(...)`, so the SDK's own
`SSEDecoder` is the authority for an openai-completions stream. Its loop is:

```js
for await (const sse of messages) {
    if (sse.data === '[DONE]') { receivedCompletionSentinel = true; break; }
    let data;
    try { data = JSON.parse(sse.data); }
    catch { throw new SyntaxError('Error reading response: malformed server-sent event JSON.'); }
```

Two things follow that the port did not do. `sse.data` is `this.data.join('\n')`
of the values after at most one leading space is stripped
(`streaming.mjs:625-636`), so it carries any trailing whitespace the server sent;
the comparison is exact, and a padded sentinel is *data*, not the end of the
stream. And a payload `JSON.parse` rejects throws, which
`normalizeProviderError` turns into `output.errorMessage`, failing the whole
response.

The port ran both comparisons on `strings.TrimSpace(event.Data)` and handed the
raw bytes on without validating them. So `data: [DONE] ` (one trailing space)
ended the stream silently where the SDK errors, and a malformed payload
mid-stream was skipped by `decodeMembersTolerant` where the SDK throws — a
provider that sent a truncated event produced a short answer with `stop` and no
error at all.

`iterateOpenAIChunks` now compares `[DONE]` exactly, still skips a
whitespace-only event, and returns the SDK's message for a payload `json.Valid`
rejects. A payload that parses but is not an object (`42`, `"text"`, `true`,
`null`, `[]`) is still passed through, because `JSON.parse` accepts it and the
adapter drops it later — the SDK does not throw for those.

Test: `TestOpenAIChunkParserKeepsTheDoneSentinelExact`, `TestOpenAIChunkParserRejectsMalformedJSON`

### D754

**A non-numeric cached-token count reports zero instead of leaking through as a string.**

Reference: pi v1.7.0 (`fb0fe823`), `api/openai-completions.ts:1471-1472`:

```ts
const cacheReadTokens =
  rawUsage.prompt_tokens_details?.cached_tokens ?? rawUsage.prompt_cache_hit_tokens ?? rawUsage.cached_tokens ?? 0;
```

`??` skips only `null` and `undefined`, and unlike its Mistral twin
(`mistral-conversations.ts:547`, which follows the same chain with
`typeof rawCachedTokens === "number" && Number.isFinite(...)`) there is **no**
number test afterwards. A provider that sends `cached_tokens: "9"` therefore
makes the reference build `cacheRead: "9"` and, because the total is a plain
sum, string-concatenate `totalTokens` into `"390"` — two fields its own
`Usage` type declares as `number`, written to the session JSON as strings.
Probed against the extracted `parseChunkUsage` body: `cacheRead` is a `string`
and `totalTokens` is `"390"`.

The port decodes each count as `*float64`, so a wrong-typed member leaves the
pointer nil and the count is 0: `{"prompt_tokens":10,...,"cached_tokens":"9"}`
reports `input: 10, cacheRead: 0, totalTokens: 12`. `Usage.CacheRead` is `int64`
across the whole port, so the reference's state cannot be represented, and
widening it to carry a string would push the corruption into cost arithmetic
(where `(rates.cacheRead / 1e6) * "9"` is `NaN`) and into every session file.
This is the same call as D508: a field only a malformed provider sends is not a
reason to widen the model. A `null` leaf and an absent key still fall through the
chain unchanged, and `0` stops it, both pinned by D701's neighbour note.

Test: `TestParseChunkUsageDoesNotWrapHugeCacheOrTotalCounts`

### D755

**The qwen-token-plan providers are named "... Team ...", as the reference spells them.**

Reference: pi v1.7.0 (`fb0fe823`), `providers/qwen-token-plan.ts:8-12` and
`qwen-token-plan-cn.ts:8-12`:

```ts
id: "qwen-token-plan",
name: "Qwen Token Plan Team",
auth: { apiKey: envApiKeyAuth("Qwen Token Plan Team API key", [...]) },
```

and for the CN variant `name: "Qwen Token Plan Team CN"` with
`"Qwen Token Plan Team CN API key"`. The port dropped the `Team` word from both,
so the model selector and the interactive auth prompt named a product the
reference does not have. The two individual plans
(`qwen-token-plan-individual`, `...-individual-cn`) already matched, which is
what made the omission easy to miss: only the pair with `TEAM` in its environment
variable name differed.

Provider display names and auth names are user-visible (the model selector and
the API-key prompt), so this is a real if cosmetic divergence. Every other thin
spec's name, base URL and auth name was checked against the reference's own
`builtinProviders()` — 31 names/auth names and 35 base URLs, no other difference.

Test: `TestBuiltinProviderSpecs`

### D756

**The RGI ZWJ sequence table is pinned by bisectable count and digest, not a floor.**

Reference: pi v1.7.0 (`fb0fe823`) gets this set from the Node runtime's ICU —
`/\p{RGI_Emoji_ZWJ_Sequence}/v` over ICU 78 (Unicode 17.0). The port pins the
list as data (`tui/emojizwjdata.go`, 1,614 sequences from
`emoji-zwj-sequences.txt`) because Go has no equivalent property, and the table
decides whether a segment is a single wide emoji or its parts.

The table was checked only by `len(rgiZWJSequences) < 1500` plus four hand-picked
sequences. Measured: deleting 90 sequences from the middle of the data block
leaves 1,524, still above the floor and clear of the four spot checks, and the
whole `./tui` suite passes — a missing emoji silently renders at the wrong width
in the editor. Replacing one sequence with another valid one is likewise
invisible. The test now asserts the exact count (1,614) and the SHA-256 of the
data block, so any edit fails and names the generator.

The data itself was verified exact against ICU 78.3 rather than assumed:
1,549,234,323 three-component combinations enumerated (**15** are genuine RGI
sequences, 0 missing), 60,236,288 built from the table's own 392 distinct
components, 78 two-component chains, 26,568 gender/tone variants, 3,900 person
chains — and every one of the 1,614 entries is accepted by
`\p{RGI_Emoji_ZWJ_Sequence}`. No sequence is missing and none is spurious.

Test: `TestRGIEmojiZWJTable`

### D757

**The four hand-enumerated emoji range tables are pinned by a digest of their expanded code-point sets.**

Reference: pi v1.7.0 (`fb0fe823`) reads all four properties from the Node
runtime's ICU 78 (Unicode 17.0) — `\p{Extended_Pictographic}`, `\p{RGI_Emoji}`,
`\p{RGI_Emoji}` again for the skin-tone bases, and `\p{Emoji}`. Go has no
equivalent property API, so `tui/emojitable.go` carries four hand-written range
tables (156 / 80 / 41 / 151 ranges) and `isExtendedPictographic` gates whether a
ZWJ joins, i.e. whether a cluster is one wide cell or several.

`TestEmojiRangeTables` checked each table's **range count**, the sorted and
non-overlapping shape, and boundary code points at the first range only. A range
can be widened by one code point and keep both its length and the count:
measured, editing `{0x26BD, 0x26BE}` to `{0x26BD, 0x26BF}` absorbs U+26BF
SQUARED KEY, which is not Extended_Pictographic, and the whole `./tui` suite
passed — the character then renders at the wrong width wherever a ZWJ follows it.
The test now hashes the expanded code-point set of each table, so any edit to any
range, anywhere, fails and names the table.

The sets themselves were verified exact against ICU 78.3 rather than assumed, by
expanding each table and diffing against the real property: 2,848 / 1,193 / 133 /
1,438 code points, **0 extra and 0 missing** in every table. (The first diff
reported one extra U+26BF in three tables — that was a stale dump taken while the
mutation was still in the tree, not a real difference. Re-dumping from the clean
tree gave zero.)

Test: `TestEmojiRangeTables`

### D758

**The SigV4 canonical query string sorts the encoded names and values, not the decoded ones.**

Reference: AWS "Create a canonical request for AWS Signature Version 4", step 3 —
"Sort the encoded parameter names by character code point (ASCII order)... then
sort by encoded value" — and the library pi actually signs Bedrock with,
`@smithy/signature-v4` `getCanonicalQuery` (`dist-cjs/index.js:176-200`), which
calls `escapeUri` on each key and value *before* sorting. pi has no SigV4 code of
its own (Bedrock goes through the AWS SDK), so the specification and that library
are the oracle.

`canonicalizeAWSQuery` decoded both halves, sorted the **decoded** pairs, then
encoded each for output. Sorting the decoded form agrees with the encoded form
only while every name and value is unreserved. A character whose percent
encoding reorders it breaks that, because `%` (U+0025) sorts below most
printables: `z` is unreserved and `{` encodes to `%7B`, so

```
decoded order:  z=1&%7B=2     (z < {)
encoded order:  %7B=2&z=1     (% < z)
```

The canonical request is part of the signed payload, so the server recomputes a
different `Authorization` header and rejects the request — a Bedrock call that
never reaches the model. Anything signing a query with a brace, a space, a comma
or another reserved character is affected; an unescaped `z` next to it is the
common shape, since model ids and prefixes fill that role.

Probed against the real library, not the prose: `getCanonicalQuery({query:{z:"1",
"{":"2"}})` returns `%7B=2&z=1`, and `{k:["z","{"]}` returns `k=%7B&k=z`, while
the port produced the raw order in both. The fix encodes first, then sorts, so
the two agree for reserved and unreserved characters alike; `a=x+y` still
reaches `a=x%2By` and `b=2&a=1` still becomes `a=1&b=2`.

Test: `TestCanonicalizeAWSQuerySortsEncodedNamesAndValues`

### D759

**A device-code interval keeps its fraction, because the reference multiplies a JavaScript number before flooring.**

Reference: pi v1.7.0 (`fb0fe823`), `auth/oauth/device-code.ts:51-53` and `:81-86`:

```ts
let intervalMs = Math.max(MINIMUM_INTERVAL_MS,
  Math.floor((options.intervalSeconds ?? DEFAULT_POLL_INTERVAL_SECONDS) * 1000));
...
intervalMs = typeof result.intervalSeconds === "number" && Number.isFinite(result.intervalSeconds) &&
  result.intervalSeconds > 0
    ? Math.max(MINIMUM_INTERVAL_MS, Math.floor(result.intervalSeconds * 1000))
    : Math.max(MINIMUM_INTERVAL_MS, intervalMs + SLOW_DOWN_INTERVAL_INCREMENT_MS);
```

`intervalSeconds` is a `number`, and the interface says so (`:13`, `:19`); the
reference goes out of its way to accept any finite non-negative value. The port
modelled it as an `int` end to end — the wire parse called `jsnum.ToInt`, the
device-authorization structs held `*int`, and `deviceCodeIntervalDuration`
multiplied an int by a second — so a fractional interval lost its fraction
*before* the multiply:

| `interval` | reference | port before D759 |
| --- | --- | --- |
| `2.7` | 2700 ms | 2000 ms |
| `1.5` | 1500 ms | 1000 ms |
| `1.999` | 1999 ms | 1000 ms |
| `0.5` | 1000 ms (clamped) | 1000 ms |

A 26 % faster poll loop against a device-code endpoint that uses `slow_down` to
push a client back is the failure mode: the server answers `slow_down`, the error
path fires, and the login fails after the flow has already throttled the device.

The fields are now `*float64` from the wire to the poll loop and the conversion
mirrors the reference exactly — `math.Floor(seconds * 1000)`, clamped up to the
1000 ms minimum, saturating above the setTimeout range instead of overflowing. A
pre-existing test (`TestOpenAICodexDeviceIntervalUsesNumber`) had pinned the
truncation with a `{`1.9`, 1}` row; the reference keeps the raw number
(`openai-codex.ts:213`), so that row now expects `1.9`.

Test: `TestDeviceCodeIntervalKeepsAFractionalInterval`

### D760

**The Kimi device-code interval keeps its fraction, like every other device flow.**

Reference: pi v1.7.0 (`fb0fe823`), `auth/oauth/kimi-coding.ts:84-94`:

```ts
const interval = json?.interval;
...
intervalSeconds:
  typeof interval === "number" && Number.isFinite(interval) && interval > 0
    ? interval
    : DEFAULT_POLL_INTERVAL_SECONDS,
```

The value is stored raw, as `intervalSeconds: number` (`:27`), and the shared poll
loop floors `interval * 1000` (D759). D759 widened five device-authorization
structs to `float64` and fixed the wire parses in `oauthdevice.go`,
`oauthgithubcopilot.go`, `oauthmeta.go` and `oauthradius.go` — but the **Kimi**
parse site kept its truncating local:

```go
intervalSeconds := KimiCodingDefaultPollInterval   // int
if interval, ok := body["interval"].(float64); ok && interval > 0 {
    intervalSeconds = jsnum.ToInt(interval)        // 2.7 -> 2
}
...
IntervalSeconds: float64(intervalSeconds),         // widens a truncation
```

So the field was `float64` and still always an integer: `interval: 2.7` reached
the poll loop as `2`, and the loop slept 2000 ms where the reference sleeps
2700 ms. Every other flow D759 touched was correct; only this one was missed, and
the `float64(...)` cast made it look converted.

The local is now `float64` and takes the raw value, so the interval is fractional
end to end and the poll loop floors it exactly as the reference does.

Test: `TestKimiDeviceAuthorizationValidation`

### D761

**An auth-header name is folded with JavaScript's `toLowerCase`, not Go's `ToLower`.**

Reference: pi v1.7.0 (`fb0fe823`), `api/anthropic-messages.ts:545-552` and the three
copies of the same helper (`api/openai-completions.ts:100-107`,
`api/openai-responses.ts:53-60`):

```ts
const expected = name.toLowerCase();
for (const [key, value] of Object.entries(headers)) {
    if (key.toLowerCase() === expected && value !== null && value.trim().length > 0) return true;
}
```

`String.prototype.toLowerCase` maps U+0130 LATIN CAPITAL LETTER I WITH DOT ABOVE
to `"i"` followed by U+0307 COMBINING DOT ABOVE, so `AUTHOR<U+0130>ZATION` folds to
`authori̇zation` (11 code points) and does **not** equal `authorization`. Go's
`strings.ToLower` applies the simple mapping and produces a plain `i`, so the port
matched a header the reference ignores.

Two sites were affected, and both changed behaviour when a request carried such a
header:

- `ai/anthropic_stream.go:1051` `hasRequestAuth`. Returning true suppressed the
  missing-key error (`anthropic-messages.ts:564`) and made
  `getAnthropicFederation` skip the federation branch (`:593`), so a request with
  no usable credential was sent instead of failing fast.
- `ai/openai_completions_stream.go:867` `getClientAPIKey` (shared with the
  Responses path). Returning `"unused"` let an unauthenticated request through
  where `openai-completions.ts:109-113` throws.

Both now fold with `ai.JSLower`. This is the fifth member of the case-fold class
after D742 (`(?i)`), D743 (`\s`), D749/D750 (`ToLower` on behaviour-selecting
names) and the `EqualFold` sweep; the header-name fold was not covered by any of
them.

Two neighbouring folds were examined and left alone, because their input cannot
carry a non-ASCII name:

- `ai/openai_decisions.go:477` `headersToRecord` reads an `http.Header`, whose keys
  Go canonicalises to ASCII MIME form before they reach the map.
- `ai/streamidle.go:199` strips credentials on a cross-origin redirect from the
  same `http.Header`, so no U+0130 spelling can defeat it.

Test: `TestHasRequestAuthFoldsTheHeaderNameTheJavaScriptWay`,
`TestGetClientAPIKeyFoldsTheHeaderNameTheJavaScriptWay`

### D762

**A capitalized first character uses the full Unicode upper mapping, not a 1:1 rune map.**

Reference: pi v1.7.0 (`fb0fe823`), `modes/interactive/components/keybinding-hints.ts:12-15`
and `tui/src/alt-screen-search.ts:263-270`:

```ts
const displayPart = process.platform === "darwin" && part.toLowerCase() === "alt" ? "option" : part;
return options.capitalize ? displayPart.charAt(0).toUpperCase() + displayPart.slice(1) : displayPart;
```

`String.prototype.toUpperCase` applies the **full** Unicode mapping, so one UTF-16
unit can become several characters: `ß` becomes `SS`, `ﬁ` becomes `FI`, `ﬅ`
becomes `ST`, `ŉ` becomes `ʼN`. Go's `unicode.ToUpper` (and `strings.ToUpper` on a
single rune) is a simple 1:1 map and leaves those unchanged, so a keybinding whose
first character is one of these rendered lowercased where the reference renders it
uppercased and wider.

Two sites, both rendering a keybinding name from user settings:

- `coding/interactive/smallcomponents.go:27` `formatKeyPart`, behind
  `FormatKeyText`/`KeyDisplayText`.
- `tui/altsearch.go:315` `formatAltScreenSearchKey`, the search overlay's footer.

`charAt(0)` has a second consequence the fix also pins: it selects one UTF-16
unit, so a supplementary letter contributes only its **leading surrogate**.
`toUpperCase` leaves a lone surrogate unchanged, so `😀x` stays `😀x` — the port's
rune decode already matched there, and both sites now guard with `first <= 0xffff`
so the full-mapping call is never given a rune that `charAt(0)` would have split.
`ai/identity.go:168` already used this exact shape for the NVIDIA billing header.

Three neighbouring `ToUpper` sites were examined and left alone, because each is
provably ASCII-only:

- `tui/keys.go:1071` (legacy shift+letter) is gated on
  `key >= "a" && key <= "z"`.
- `coding/paths.go:168` (Windows drive letter) captures `[a-zA-Z]`.
- `ai/retry.go:491` slices a 3-byte window of ASCII body bytes.

`ai/bedrock_converse.go:1407` already decodes the rune and slices by its size.

Tests: `TestFormatKeyTextExpandsAFullCaseMapping`,
`TestAltScreenSearchKeyLabelCapitalizesTheFirstRune`

### D763

**An encoded slash is not a path-segment boundary, so a following `..` is not resolved.**

Reference: pi v1.7.0 (`fb0fe823`), `api/azure-openai-config.ts:41-64`:

```ts
url = new URL(trimmed);
const normalizedPath = url.pathname.replace(/\/+$/, "");
...
return url.toString().replace(/\/+$/, "");
```

WHATWG `pathname` is the **serialized** path: the parser resolves `.` and `..`
(including their percent-encoded spellings `%2e` and `%2e%2e`) but it does not
decode `%2F` into a separator. So `/%2F..` serialises as `/%2F..` and is one
ordinary segment named `%2F..`; `/a/%2e%2e/b` serialises as `/b`.

The port decoded the whole escaped path and then split on `/`, which turned `%2F`
into a real boundary:

| input | reference | port (before) |
| --- | --- | --- |
| `/a/%2e%2e/b` | `/b` | `/b` |
| `/%2F..` | `/%2F..` | `/` |
| `/a/%2F..` | `/a/%2F..` | `/` |
| `/a/b/%2F..` | `/a/b/%2F..` | `/a` |
| `/a/%2F%2E%2E` | `/a/%2F%2E%2E` | `/` |
| `/a/%2F.` | `/a/%2F.` | `/a` |
| `/x%2F..%2Fy` | `/x%2F..%2Fy` | `/y` |

`resolveDotSegments` now walks the **escaped** path and decodes each segment only
to classify it as `.` or `..`, keeping the segment text as written. Its cheap
early-return also had to learn about `%2e`, which the previous literal `/.` test
never matched — that guard is why a first attempt looked correct on the encoded-dot
rows while leaving them unresolved.

On an Azure host the resolved path then feeds the `/openai/v1` rewrite, so the
visible effect is a base URL that silently becomes `/openai/v1` (or loses a
segment) instead of the literal endpoint the reference keeps.

Test: `TestNormalizeAzureBaseURLResolvesEncodedDotSegments`

### D764

**A discovery candidate URL is serialized from `issuer.origin`, so the host is lowercased.**

Reference: pi v1.7.0 (`fb0fe823`), `oauth/discovery.ts:107-117`:

```ts
const issuer = new URL(authorizationServerUrl);
const path = pathSuffix(issuer.pathname);
const urls = [
    { url: new URL(`/.well-known/oauth-authorization-server${path}`, issuer.origin), type: "oauth" },
    { url: new URL(`/.well-known/openid-configuration${path}`, issuer.origin), type: "oidc" },
];
```

`issuer.origin` is a **string** in its serialized form, so it carries the
lowercased host and no default port. `parseWHATWGURL` deliberately keeps the
input's spelling for component-only readers (D276), and `joinPath` was built from
`base.Scheme`/`base.Host`, so `HTTPS://H/A` produced

```
https://H/.well-known/oauth-authorization-server/A
```

where the reference requests `https://h/...`. These candidate strings are the
actual discovery request URLs, which is exactly the case D541 already decided: a
URL that feeds a request takes the full WHATWG serialization, and only a
component-only reader may keep the spelling. `joinPath` now serializes the origin
with `whatwgSerialize` before appending the well-known suffix.

The `//`-leading suffix quirk is **not** part of this fix. A path whose suffix
makes the relative candidate protocol-relative (`https://h//x` → host `x`) stays
unfollowed, exactly as D324 records, and D324's row in
`TestBuildAuthorizationServerDiscoveryUrlsNormalizesDotSegments` still pins it.

Test: `TestBuildAuthorizationServerDiscoveryUrlsSerializesLikeWHATWG`

### D765

**The authorization-server fallback URL is the WHATWG serialization of the server's origin.**

Reference: pi v1.7.0 (`fb0fe823`), `oauth/discovery.ts:184`:

```ts
const authorizationServerUrl = resourceMetadata?.authorization_servers?.[0] ?? String(new URL("/", serverUrl));
```

`new URL("/", serverUrl)` is WHATWG parsing: the host is lowercased, the scheme's
default port is dropped, the path becomes `/`, and the query and fragment are
cleared. The result is not a display string — it is stored as
`OAuthServerInfo.authorizationServerUrl` and passed to
`discoverAuthorizationServerMetadata`, whose candidates are the actual discovery
requests (D764).

The port copied the parsed URL and set `Path = "/"`, which kept the input's host
spelling and its explicit default port:

| server URL | reference | port (before) |
| --- | --- | --- |
| `HTTPS://MCP.EXAMPLE/MCP` | `https://mcp.example/` | `https://MCP.EXAMPLE/` |
| `https://mcp.example:443/mcp` | `https://mcp.example/` | `https://mcp.example:443/` |
| `http://mcp.example:80/mcp` | `http://mcp.example/` | `http://mcp.example:80/` |

The fallback now goes through `whatwgSerialize`. That helper and
`whatwgurl.Serialize`/`Origin` each carried their own http-and-https-only port
list, which is D766.

Test: `TestDiscoverOAuthServerInfoSerializesTheOriginFallback`

### D766

**Every WHATWG *special* scheme drops its default port, not only http and https.**

Reference: WHATWG URL, "special schemes"; observed through Node's `new URL`:

```js
new URL("wss://h:443/a").href   // "wss://h/a"
new URL("ws://h:80/a").href     // "ws://h/a"
new URL("ftp://h:21/a").href    // "ftp://h/a"
new URL("gopher://h:21/a").href // "gopher://h:21/a"
```

The special schemes and their default ports are http 80, https 443, ws 80, wss
443 and ftp 21. `gopher`, `foo` and any other non-special scheme keep the port as
written, because their authority is opaque.

Three copies of a two-entry list existed, and all three were wrong in the same
way: `internal/whatwgurl/whatwgurl.go` `defaultPort` (used by `Origin` and
`Serialize`), and `mcp/oauth/url.go` `whatwgSerialize`. So

- `whatwgurl.Serialize("wss://h:443/a")` kept `:443`,
- `Origin("ws://h:80/a")` kept `:80`, and
- a `resource_metadata` of `Bearer resource_metadata="wss://h:443/m"` kept the
  port where the reference serializes `wss://h/m`.

All three now carry the full special-scheme table. A differential run of 21 URLs
through the origin-fallback path (`parseWHATWGURL` + `whatwgSerialize`) against
Node is **0 diffs after, 3 diffs before**. `mcp/oauth.whatwgSerialize` was not
switched to `whatwgurl.Serialize`, because the two differ deliberately elsewhere:
`whatwgSerialize` keeps an IPv6 host unbracketed (its callers compare components)
and does not resolve dot segments (D763's scan owns that separately), so only the
port table was aligned.

Tests: `TestDefaultPortCoversEverySpecialScheme`,
`TestOriginDropsASpecialSchemesDefaultPort`,
`TestWwwAuthenticateDropsASpecialSchemesDefaultPort`

### D767

**The MCP OAuth loopback check compares the canonicalized host, as D707 already required elsewhere.**

Reference: pi v1.7.0 (`fb0fe823`), `oauth/flow.ts:116-118`:

```ts
function loopback(hostname: string): boolean {
	return hostname === "localhost" || hostname === "127.0.0.1" || hostname === "[::1]" || hostname === "::1";
}
```

Every caller passes `url.hostname`, which the WHATWG parser has already
canonicalized, so the comparison is against a resolved address:

| typed | `new URL(...).hostname` |
| --- | --- |
| `127.1`, `2130706433`, `0x7f.0.0.1`, `0177.0.0.1`, `127.0.0.01` | `127.0.0.1` |
| `[0:0:0:0:0:0:0:1]` | `[::1]` |
| `loc%61lhost`, `%6cocalhost` | `localhost` |

D707 fixed exactly this for `isLoopbackRedirectUri` in `coding/mcpservers.go` and
introduced `whatwgurl.CanonicalizeHost` for it, but `mcp/oauth/flow.go` kept
comparing Go's raw `Hostname()`. Two behaviours were wrong for six spellings:

- `deriveApplicationType` returned `web` where the reference sends `native`. A
  server that requires `application_type: native` for a loopback redirect then
  rejects the registration, so the login cannot start.
- `secureEndpoint` refused the URL as non-HTTPS with
  `Refusing to send OAuth credentials to non-HTTPS endpoint`, where the reference
  allows a loopback endpoint over plain HTTP.

`loopback` now runs `whatwgurl.CanonicalizeHost` before the list comparison,
so it accepts exactly the hosts the list already admitted — no new host class.
The near-misses stay refused: `127.0.0.2`, `2130706434`, `0x7f.0.0.2`, `[::2]`,
`[0:0:0:0:0:0:0:2]`, `sub.localhost`, `localhost.`, `localhost.example.com`,
`4294967296`.

`parseWHATWGURL` also now decodes percent-escaped host characters, the same
`whatwgurl.DecodeHostEscapes` step `parseMcpHTTPURL` took in D707. Without it an
escaped loopback spelling was unparsable here and `deriveApplicationType`
skipped the URI rather than resolving it.

Tests: `TestSecureEndpointLoopbackIsCaseInsensitive`,
`TestDeriveApplicationTypeFollowsSEP837`

### D768

**The callback route compares the WHATWG `pathname`, so a dot segment still reaches the handler.**

Reference: pi v1.7.0 (`fb0fe823`), `oauth/callback.ts:131-135`:

```ts
private handle(rawUrl: string, response: ServerResponse): void {
	const url = new URL(rawUrl, this.redirectUrl);
	if (!this.paths.includes(url.pathname)) {
		this.reply(response, 404, { ok: false, message: "Not found" });
```

`URL.pathname` is the parsed path: escapes are retained, but `.` and `..`
segments — including their `%2e` spellings — are resolved while parsing. The port
compared Go's raw `EscapedPath()`, so only the exact spelling matched:

| request path | reference | port (before) |
| --- | --- | --- |
| `/callback` | 200, callback delivered | 200 ✓ |
| `/a/../callback` | 200, callback delivered | **404** |
| `/./callback` | 200, callback delivered | **404** |
| `/%2e/callback` | 200, callback delivered | **404** |
| `/a/%2e%2e/callback` | 200, callback delivered | **404** |
| `/%2E/callback` | 200, callback delivered | **404** |
| `/call%62ack` | 404 | 404 ✓ |
| `/callback/` | 404 | 404 ✓ |

Driven end to end against the real `dist/oauth/callback.js`: `OAuthCallbackServer.listen`
plus `waitForCallback` and a `fetch` for each spelling — 16 paths, all statuses and
delivered codes agreeing after the fix.

The escaped-letter row is the near-miss that keeps this from being "decode the
path": `%62` is `b`, and the reference still answers 404 because `pathname` keeps
the escape. Only dot segments resolve. The handler reuses `normalizeDotSegments`,
the same routine `parseWHATWGURL` applies for D324/D543.

The `WaitForCallback(state, path)` comparison is unaffected: it compares the same
normalized value, so callers passing the documented path still match.

Test: `TestCallbackPagePlainText`

### D769

**A present-but-empty `content-type` renders as empty in the unsupported-type error, not as "missing".**

Reference: pi v1.7.0 (`fb0fe823`), `transports/streamable-http.ts:193-195` and
`:327` (the GET stream is `:536`):

```ts
function contentType(response: Response): string | undefined {
	return response.headers.get("content-type")?.split(";", 1)[0]?.trim().toLowerCase();
}
...
throw new McpHttpError(response.status, `Unsupported MCP response content type: ${type ?? "missing"}`);
```

`headers.get` returns `null` when the header is absent and the **string** when it
is present, so an empty header yields `""` and `"" ?? "missing"` keeps the empty
string. The message then ends at the colon. The port used `cmp.Or`, which treats
`""` as absent:

| content-type | reference | port (before) |
| --- | --- | --- |
| absent | `...content type: missing` | `...content type: missing` ✓ |
| `""` | `...content type: ` | `...content type: missing` |
| `"   "` | `...content type: ` | `...content type: missing` |
| `";"` | `...content type: ` | `...content type: missing` |
| `text/plain` | `...content type: text/plain` | ✓ |

Go's `http.Header.Get` collapses absent and empty to `""`, so the distinction is
only visible by probing the map: `textproto` stores an empty header as a present
key with an empty slice. `contentTypeName` does that probe and both sites use it.

This is the `||` vs `??` class (D701, D702, D754) reached through a map lookup
instead of a pointer. It changes only the error text a user sees on a misbehaving
server, which is why it needs a test rather than a measured stall.

Test: `TestUnsupportedContentTypeMessageDistinguishesAnEmptyHeader`

### D770

**A reasoning-removal diagnostic keeps the reference's member order, not an alphabetical one.**

Reference: pi v1.7.0 (`fb0fe823`), `api/openai-responses-shared.ts:883-900`:

```ts
details: {
    transformations: removals.map(({ type, id, action, reason }) => ({ type, id, action, reason })),
},
```

The object literal fixes the member order, so the persisted diagnostic reads
`{"type":…,"id":…,"action":…,"reason":…}`. The port built a `map[string]any` and
marshaled it, and `encoding/json` sorts map keys, so every removal was written as
`{"action":…,"id":…,"reason":…,"type":…}`:

| field order | reference | port (before) |
| --- | --- | --- |
| one removal | `type, id, action, reason` | `action, id, reason, type` |

This is not a cosmetic detail: the diagnostic's `Details` is a `json.RawMessage`,
so the bytes reach the session file verbatim, and AGENTS.md makes persisted JSON
byte-parity a project rule. The entry is now built as text with the four members in
order and each value encoded through `ai.MarshalJSON`, which reproduces
`JSON.stringify` exactly — verified byte-for-byte against node for quotes,
newlines, non-ASCII text and a literal U+2028.

`coding.marshalOrderedObject` solves the same problem but lives in `coding`, which
`ai` cannot import.

Test: `TestResponsesRecordsReasoningRemovals`

### D771

**An `input_transformations` diagnostic keeps an empty string member, because `??` drops only null.**

Reference: pi v1.7.0 (`fb0fe823`), `api/anthropic-messages.ts:1039-1050`:

```ts
details: {
    transformations: inputTransformations.map((transformation) => ({
        type: transformation.type ?? undefined,
        path: transformation.path ?? undefined,
        reason: transformation.reason ?? undefined,
    })),
},
```

`??` falls back only for `null`/`undefined`, so an **empty string** survives into
the persisted diagnostic:

| entry | reference | port (before) |
| --- | --- | --- |
| `{path:"a", reason:""}` | `{"type":"thinking","path":"a","reason":""}` | `…"path":"a"}` |
| `{path:"", reason:"x"}` | `{"type":"thinking","path":"","reason":"x"}` | `{"type":"thinking","reason":"x"}` |
| `{path:"a", reason:null}` | `{"type":"thinking","path":"a"}` | ✓ |
| `{path:null, reason:"x"}` | `{"type":"thinking","reason":"x"}` | ✓ |

The port's struct used plain `string` fields with `omitempty`, which erases `""`
and cannot tell it from the `null` the reference drops. The fields are now
`*string`: nil is exactly the absent-or-null case, and a non-nil pointer carrying
`""` is kept. This is the third member of the same family — D770 fixed the member
*order* of the OpenAI twin, and this fixes the *presence* rule of the Anthropic
twin. Both diagnostics are `json.RawMessage` in the session file, so both are
persisted bytes.

The SDK types (`BetaThinkingDroppedInputTransformation.path`,
`BetaThinkingMismatchAllowedInputTransformation.reason`) mark both members as
required, so a well-behaved server never sends `""` here. The divergence is still
worth pinning: the mapping is the port's contract with a malformed or proxied
stream, and `??` versus `omitempty` is the same class D701/D702/D754/D769 record.

Test: `TestAnthropicInputTransformationDetailsKeepsAnEmptyString`

### D772

**A completion notice neutralizes parentheses and newlines in the tool name, so it can be parsed back.**

The background-call notice is pier-local: upstream has no backgrounded-tool feature
(pass 150 records that), so this row cites pier's own writer and reader rather than
a pin.

`CompletionNotice` writes `Background call <id> (<tool>) <status>…`, and
`completionNoticePattern` reads the name back with `\(([^()\n]+)\)`. A tool name
containing `(`, `)` or a newline therefore produced a header its own parser rejects:

| tool name | notice parses back |
| --- | --- |
| `bash`, `github_search`, `a b`, `中文` | yes |
| `my(tool)`, `inject) (finished`, `tool\nx` | **no** |

The consequence is not the wrong title. `coding/interactive`'s
`closeBackgroundFrameFromNotice` returns early when `ParseCompletionNotice` fails,
so the background frame for that call **stays mounted after the call has finished**
— the UI keeps showing a running call that is long done.

Reachable: MCP servers name their own tools, and nothing validates the characters
in a server-supplied tool name, so `my(tool)` can arrive from a server or an
extension. The writer now maps `(`, `)`, `\n` and `\r` to `-` through
`noticeToolName`; the substitution is display-only and the handle keeps the real
name. Paths are unaffected — a `)` in the output path already round-trips, because
the pattern's trailing `The full output is in [^\n]*\.` group accepts it.

Test: `TestParseCompletionNoticeRoundTripsEveryToolName`

### D773

**A full-output spill that cannot even be created reports why, instead of leaving the reason unset.**

`finish` (coding/bashexecutor.go) spills the rolling buffer to a temp file when
the tail truncation says the output was cut, and that call site discards the
error (`_ = ensureTempFile()`) because it has no way to return one. The write path
latched its failure through `abandonTempFile`, but the **create** path returned
before doing so:

```go
file, err := createActiveTempOutput(tempFilePath)
if err != nil {
    tempFilePath = ""   // no abandonTempFile call
    return err
}
```

So `tempErr` stayed nil and `FullOutputError` was left empty even though no file
existed. The model was told the output had been saved to a path that was never
created.

Reachable on the tail-truncation-only path: output cut by line count
(`DefaultMaxLines`) whose raw bytes never crossed `DefaultMaxBytes`. That output
spills for the first time inside `finish`, so the create failure lands exactly on
the discarded call. A missing or unwritable `TMPDIR` is the everyday case.

The reference reports it: `core/tools/bash.ts:378-382` renders
`Could not save the full output: ${file.error}` from `{kind:"failed", error}`,
which `utils/output-files.ts` keeps in the stream's `result` even when the open
fails (`createWriteStream` with `flags:"wx"`). Every port consumer already renders
`FullOutputError`: `tools_bash.go:861`, `converttollm.go:119`,
`interactive/toolrenderer_bash.go:115`.

The fix latches the create error into `tempErr` the way a write failure does.

Test: `TestBashExecutorReportsAFailedSpillCreate`

### D774

**A run that left no assistant message still continues a queued message.**

The reference's `_handlePostAgentRun` (`core/agent-session.ts:2063-2071`) takes two
early exits in order:

```ts
if (this._agentRunAbortRequested) { this._finishCancelledRetry(); return false; }
if (!message) return this.agent.hasQueuedMessages();
```

The port checked the cancellation first and then returned nil for the missing
message:

```go
if ctx.Err() != nil { s.finishCancelledRetry(); return nil }
if message == nil { return nil }   // dropped the queued work
```

A run can end without an assistant message — `lastAssistantMessage` is set only on
a `MessageEnd` event for an assistant message — while an `agent_end` listener's
follow-up, or a steer, is still queued. The reference then **continues the agent**;
the port settled and left the message queued forever.

`Agent.HasQueuedMessages` (`agent/agent.go:623`) had no production caller at all:
it was ported for exactly this site and never wired, which is why the callers
looked complete. The loop now continues through `Agent.Continue` when the queue is
non-empty.

Test: `TestPostRunContinuesAQueuedMessageWithoutAnAssistantReply`

### D775

**A reassembled keyboard-protocol reply is forwarded whole, not as its bare tail.**

`readKeyboardProtocolNegotiationSequence` reassembles a split escape sequence from
the buffer. The reference returns the joined text alongside the parse
(`core/terminal.ts:349-355`):

```ts
const bufferedSequence = this.keyboardProtocolNegotiationBuffer + sequence;
if (negotiationSequence) {
    this.clearKeyboardProtocolNegotiationBuffer();
    return { parsed: negotiationSequence, sequence: bufferedSequence };
}
```

and the caller forwards exactly that (`terminal.ts:270`):
`this.forwardInputSequence(negotiation?.sequence ?? sequence)`.

The port returned only `{kind, parsed}`, so the buffered head was dropped and the
bare tail was dispatched as input:

| buffered | fragment | reference forwards | port forwarded |
| --- | --- | --- | --- |
| `\u001b[?1` | `;2c` | `\u001b[?1;2c` | `;2c` |

Reachable whenever a terminal reply straddles two stdin reads, which a 150 ms
`keyboardProtocolResponseFragmentTimeoutMS` exists to handle — the port kept the
buffer but then discarded what it had buffered. A `;2c` fragment reaching the input
handler types stray characters into the prompt.

Only this arm was wrong. The other two are already correct and are pinned in the
same test: a handled kitty reply is consumed, and a head that does not join into a
reply is flushed as its own sequence before the fragment, which is what
`flushKeyboardProtocolNegotiationBufferAsInput` then `:270` do. I first "fixed" both
and reverted them after driving the compiled method with a fake receiver showed the
port already matched.

Test: `TestFilterInputSequenceForwardsAReassembledSplit`

### D776

**The pin is v1.8.0, and three upstream rendering fixes are ported with it.**

The bump from v1.7.0 (`fb0fe823`) to v1.8.0 (`867444aa`) moves 1368 commits. The
pin lives on one line of `AGENTS.md` and `just reference` reads it there, so the
version and commit are updated in `AGENTS.md`, `README.md`, `ARCHITECTURE.md`,
and `ai/identity.go`'s `AIVersion`, which states it tracks the reference release.

Three behaviour changes in that range were reproduced and fixed, each verified
against the upstream commit that made it:

| upstream | change | port |
| --- | --- | --- |
| `be59c5cff` | `renderList` appends `styleContext?.stylePrefix` after the bullet, because a theme closes the bullet with a foreground reset that lost the blockquote colour | `internal/markdown/render.go` `firstPrefix` |
| `35b9817da` | `Input.setValue` puts the cursor **after** the value; clamping left a prefilled field editing from position 0, so `/model son` + `net` gave `netson` | `tui/input.go` `SetValue` |
| `8dfd53c83` | `shift+backspace` and `shift+delete` moved from hard-coded `Editor` checks into the `deleteCharBackward`/`deleteCharForward` defaults | `tui/keybindings.go`, `tui/editor.go` |

`35b9817da` also updated three of upstream's own tests that had asserted the old
cursor position; the port's `TestTreeSelectorLabels` was one of them, and its
clear step now deletes backward because the cursor sits at the end.

`openrouter-images` is **not** ported yet: v1.8.0 replaced the chat-completions
implementation with `POST /images` (`c80b089fb`), a request and response shape
change rather than a fix. It is recorded in `TODO.md`.

Test: `TestMarkdownAgainstUpstreamGolden`

### D777

**A URL-safe base64 thought signature survives replay.**

A Google thought signature is a protobuf `bytes` field, and the proto3 JSON
mapping accepts both standard and URL-safe base64. Some Gemini-compatible hosts
return the URL-safe alphabet (`-` and `_`), but pier's pattern was standard-only:

```go
var base64SignaturePattern = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
```

`resolveThoughtSignature` (`ai/google_shared.go:132`) drops anything the pattern
rejects, so such a signature was silently discarded and the replayed
`functionCall` part went out unsigned. Gemini 3+ then answered **every** follow-up
to that tool call with `400 INVALID_ARGUMENT` (pi v1.8.0 `5531da4d6`,
`google-shared.ts:199-201`, #12637).

Measured before the fix, on the issue's own signature:

| signature | reference | port (before) |
| --- | --- | --- |
| `AY89a18tFAnVDb0ig_7rIyoV` | kept | **dropped** |
| `AY89a18tFAnVDb0ig/7rIyoV` | kept | kept |

The pattern now admits `_` and `-`. The `length % 4` padding check and the
same-provider/model check are unchanged, so an unpadded URL-safe signature is
still dropped, exactly as upstream leaves it.

Found while repairing `TestConvertGoogleMessagesCrossModelThinking`, which had
been red since `acfff0fb` and asserts an impossible drop: it named the fixture's
own model (`gemini-2.5-flash`) while asserting that cross-model thinking is
dropped, but `isSameProviderAndModel` (`google-shared.ts:286`) is then true, so
the thinking is kept. The test names `gemini-3-pro` again and the package is
green.

Test: `TestConvertGoogleMessagesKeepsAURLSafeThoughtSignature`

### D778

**An exported HTML document's embedded assets are inserted literally, so `$$` survives.**

The reference rendered its page with chained
`String.prototype.replace(placeholder, value)` calls. A JS replacement *string*
expands `$$` to `$`, `$&` to the matched text, and `` $` ``/`$'` to the context
before/after the match, so the viewer script's own `$${totalCost…}` template
literals and highlight.js's `$` sequences were inserted **changed**. Upstream now
passes a function (`() => value`), which disables that expansion (pi v1.8.0
`41da1a524`, `core/export-html/index.ts`).

Go's `strings.Replace` has no replacement syntax at all — the value is copied
verbatim — so pier never had this bug. `coding/interactive/template.js` and
`vendor/highlight.min.js` both contain `$$`, and the test drives
`sessionHTMLParts` and requires each asset's `$$` neighbourhood to appear
unchanged in the rendered document. Replacing `"$$"` with `"$"` at the
`{{JS}}` substitution makes it fail with the exact probe, so the pin is not
vacuous.

Test: `TestExportHTMLSubstitutesAssetsLiterally`

### D779

**An OpenCode Go request-body limit is a context overflow, not a transient error.**

OpenCode Go rejects a request body over 48 MiB with **HTTP 400**, not 413:

```
400: {…"message":"Upstream request failed: [invalid_request_error] decoded body exceeds 50331648 bytes (request_id: …)"}
```

No overflow pattern matched it, and `overflowPatterns` already carries the generic
transient match `upstream.?request.?failed` for this prefix. So `IsRetryableError`
classed it retryable and pi resent the same oversized request until the retry
budget ran out, never running overflow compaction, and every later prompt in the
session failed the same way (#12625, pi v1.8.0 `e2e8a4fb2`).

`/decoded body exceeds [0-9]+ bytes/i` is now in `overflowPatterns`, next to the
HTTP-413 entry, because the session checks overflow *before* retryability
(`coding/agent_session_retry.go:26`, mirroring `agent-session.ts`
`_isRetryableError`) — so overflow wins over the transient pattern.

Summarization retries are left alone, as upstream leaves them: `retryAssistantCall`
and the durable harness compaction do not consult overflow, and a summary request
serialises images as placeholders, so it cannot reach the byte cap.

Test: `TestIsContextOverflowRequestSizeStatus`

### D780

**A Bedrock `Throttling error:` message is retryable, and only when the prefix starts it.**

Bedrock reports both its token throttle and its request throttle as the one
`ThrottlingException`, and `FormatBedrockError` renders either with a
`Throttling error:` prefix:

| message | reference | port (before) |
| --- | --- | --- |
| `Throttling error: Too many requests, …` | retried | retried (`too many requests`) |
| `Throttling error: Too many tokens, …` | retried | **not retried** |

Only the request wording happened to match an existing retryable pattern, so the
token throttle reached the user as a hard failure (#12573, pi v1.8.0
`84975815b`).

`retryableProviderErrorPattern` now carries `^throttling error:`. The anchor
matters as much as the text: upstream keeps the mid-message case non-retryable, so
`Validation error: unexpected Throttling error: prefix` — a validation failure
that merely quotes the prefix — must not be retried, and does not.

This does not collide with `nonOverflowPatterns`, which already has
`^(Throttling error|Service unavailable):`. That list suppresses *context
overflow* for the prefix; this one enables *retrying*. Both decisions are asked of
the same text and the answers differ, which is why the two lists stay separate.

Test: `TestRetryableBedrockThrottling`

### D781

**A signature-only `reasoning.text` delta is kept, and reasoning entries merge only within one `index`.**

OpenRouter and Bifrost send Claude's final signature chunk as a `reasoning.text`
delta that carries **no `text` member at all**. The strict validator requires one,
so the delta was dropped and the signature lost. Upstream split validation into
`parseOpenAIReasoningDetail`, which returns the delta with `text: ""` so the
signature survives (pi v1.8.0 `a9ee7a358`, `openai-completions-reasoning.ts`).

Measured on pier before the fix:

| input | reference | pier |
| --- | --- | --- |
| `{"type":"reasoning.text","signature":"c2ln","index":0}` | kept, `text:""` | **dropped** |

The same commit fixed a second defect in the merge: consecutive `reasoning.text`
(and `reasoning.summary`) deltas merged regardless of their `index`, so several
signed entries collapsed into one. An absent index on either side still counts as
the same entry, exactly as upstream's `=== undefined` test does.

| deltas | reference | pier (before) |
| --- | --- | --- |
| `{"text":"aa","index":0}` + `{"text":"bb","index":1}` | 2 entries | **1 entry `aabb`** |

The normalization is deliberately narrow, matching upstream's condition: only
`reasoning.text`, only a present non-empty string signature, and only when `text`
is absent or `null`. The normalized object keeps every original member in place
and appends `text` — `{"type":…,"signature":…,"index":0,"text":""}` — which the
test pins byte for byte, because that payload is stored as the thinking signature
and replayed to the provider.

Tests: `TestParseOpenAIReasoningDetailNormalizesSignatureOnly`,
`TestAppendOpenAIReasoningDetailPreservesKeyOrder`

### D782

**Every Gemini finish reason maps to an outcome, and a transient `MALFORMED_RESPONSE` is retried.**

Two halves of one upstream fix (#12622, pi v1.8.0 `db5ee1b18`).

**The switch was short five members.** `MapGoogleStopReason` listed the SDK's
error reasons but omitted `MISSING_THOUGHT_SIGNATURE`, `MALFORMED_RESPONSE`,
`ESCALATION`, `PUP_LIMITED_DISABLED` and `MODEL_ARMOR`, so the `default` arm
returned `Unhandled stop reason: <reason>` as an **error**, aborting the stream
where the reference records `RawStopReason` and continues with `error`:

| reason | reference | port (before) |
| --- | --- | --- |
| `MALFORMED_RESPONSE` | `error`, raw reason kept | **`Unhandled stop reason`** |
| `SAFETY` | `error` | `error` |

These five predate v1.8.0 — they were already in the v1.7.0 enum, so this is a
gap the port carried, not a regression of the bump.

**Then the retry.** The adapters render the stop as
`Provider stopped with: MALFORMED_RESPONSE`, which matched no retryable pattern,
so a transient malformed response failed instead of being retried as OpenRouter's
is. `retryableProviderErrorPattern` now carries
`provider stopped with: malformed_response`.

The pattern is deliberately narrow. `MALFORMED_FUNCTION_CALL` is the model
misusing a tool, not a transient failure, and upstream keeps it non-retryable —
so a bare `malformed` would start retrying a deterministic error. Both the
retryable and the non-retryable reasons are pinned.

Tests: `TestMapGoogleStopReasonAndToolChoice`,
`TestRetryableGoogleMalformedResponse`

### D783

**An `@` path query reaches `fd` after a `--` separator, and its `./` prefix is dropped.**

`walkDirectoryWithFd` appended the pattern last with no option terminator, and
`escapeAutocompleteRegex` does not escape `-`. So a leading-hyphen query was read
by `fd` as an **option**:

| query | reference | port (before) |
| --- | --- | --- |
| `@-test` | suggests `user-test.ts` | fd exits 2, **no suggestions** |
| `@src/-config` | suggests `src/-config.ts` | **no suggestions** |
| `@--no-ignore` | matches the file literally | runs as an fd flag, **bypasses `.gitignore`** |

The last row is the one that matters: a user typing `@--no-ignore` asked for a
filename and got the tool's ignore rules disabled for that query instead. `--`
now precedes the pattern when the query is non-empty (#12719, pi v1.8.0
`4c13cc004`).

The same commit strips the `./` that `fd` prefixes onto a leading-hyphen path
(`fd` does that so such a path is not read as an option, the same problem one
layer down). Without the strip the suggestion would read `@./-top.ts`.

The separator is added only for a non-empty query, matching upstream: an empty `@`
sends no pattern, so there is nothing to terminate. That is pinned too, and the
port's `find` tool already did this at three sites
(`coding/tools_search.go:260,277,549`) — the autocomplete path was the one missed.

Test: `TestAutocompleteFDTerminatesAFdQueryWithDoubleDash`

### D784

**WSL is one predicate, and it falls back to the kernel release.**

The WSL variables are only set in shells started through `wsl.exe`. A terminal
running as a systemd user service inside WSL (seen with Rex) starts shells without
them, so a check that consults only the environment reports plain Linux. Upstream
had five such checks with two different variable sets; pier had two, both narrower
than the unified predicate (pi v1.8.0 `e4ed3d610`, `utils/wsl.ts`).

Measured on pier before the fix:

| environment | reference | pier |
| --- | --- | --- |
| `WSL_INTEROP` alone | WSL | **not WSL** |
| WSL kernel, no variables | WSL (`/proc/version`) | **not WSL** (keybindings) |

The first matters because `coding/interactive`'s `UseWindowsKeybindings` tested
`WSL_DISTRO_NAME || WSL_INTEROP` while `coding.IsWSL` tested
`WSL_DISTRO_NAME || WSLENV` — each missed what the other caught, and neither had
the kernel fallback. Under a systemd WSL terminal pi kept the plain Linux
keybindings: image paste stayed on `ctrl+v` alone, which the Windows-side terminal
handles as its own paste, so pasting an image did nothing.

`coding.IsWSL` now tests all three variables and keeps its `/proc/version`
fallback, and `UseWindowsKeybindings` routes through it
(`useWindowsKeybindings(goos, env, readFile)`) instead of testing variables by
hand. The reader is injected so a test can supply a WSL kernel string without
touching the host.

Tests: `TestUseWindowsKeybindingsDetectsSystemdWSL`, `TestIsWaylandSessionAndWSL`

### D785

**A session opened by path adopts the current project's default directory, and a resume hint names the file when the ID cannot find it.**

Upstream did not store whether the user chose a custom session directory; it
guessed from paths. `open()` without a `sessionDir` took the opened file's
folder, and `usesDefaultSessionDir()` compared that folder with the default of the
cwd. A session saved in project A's store folder and resumed from project B
therefore looked like a custom `--session-dir` the user never chose (pi v1.8.0
`9063e9d1f`, `session-manager.ts`).

Measured on pier before the fix, with cwd A saved and resumed from cwd B:

| | reference | pier (before) |
| --- | --- | --- |
| session dir | B's default | **A's folder** |
| `UsesDefaultSessionDir` | true | **false** |
| `/new`, `/fork`, `/clone` write to | B's folder | **A's folder** |
| `/resume` All lists | every project | **only A's folder** |
| resume hint | `--session <file>` | **`--session <id>`, which resolves nowhere** |

The last row is the visible failure: `resolveSessionPath` matches a bare ID only
inside a session store, so the printed command opened nothing. Both halves of the
commit are ported, and the hint now names the file whenever
`dirname(sessionFile) != sessionDir` (`interactive-mode.ts:381-383`).

A directory reached by path that is **not** inside pier's own store stays exactly
as it was: it keeps placement and its mode (D289/M73). The new predicate is
`coding.IsDefaultSessionDirOfAnyProject`, which tests that the folder's parent is
the sessions root, so a shared or user-owned directory is still never chmodded.

Tests: `TestOpenedStoreSessionUsesTheCurrentProjectsDefaultDir`,
`TestOpenedArbitraryDirStaysDerived`,
`TestFormatResumeCommandResumesAnotherProjectsSessionByPath`,
`TestFormatResumeCommandUsesTheIDInsideTheSessionDir`

### D786

**OpenRouter's `native_finish_reason` is read: it is recorded, and a lone `MALFORMED_RESPONSE` becomes a retry.**

OpenRouter normalizes the upstream provider's finish reason into the OpenAI-style
`finish_reason` and keeps the original in `native_finish_reason`. When it has no
failure case for a reason it reports `finish_reason: "stop"`, so an upstream
failure arrives as a clean stop and only the native member still names it. Gemini's
transient `MALFORMED_RESPONSE` after streamed reasoning is the case that bites: the
turn ended quietly with nothing but a thinking block. Pier read neither member
(pi v1.8.0 `9b911b409`, `4bd98dd63`, `utils/openrouter-finish-reason.ts`).

Measured on pier before the fix, one `reasoning` delta then
`finish_reason: stop` with a native reason:

| native reason | reference | pier (before) |
| --- | --- | --- |
| `MALFORMED_RESPONSE` | `error`, retried | **`stop`, silent** |
| `MALFORMED_RESPONSE`, visible text present | `stop` | `stop` |
| `SAFETY`, `OTHER`, `STOP`, `end_turn` | `stop` | `stop` |

The native reason is now recorded as `RawStopReason` in the
`stop.MALFORMED_RESPONSE` form used elsewhere, and an error message keeps its
`finish_reason` prefix with the native reason appended — retry matching depends on
that prefix.

**Only `malformed_response` is flagged.** The alternative is an allowlist of clean
stop reasons, which is OpenRouter's unpublished internal mapping: a missing entry
there burns retries on a genuine refusal such as `SAFETY` or Gemini's `OTHER`, and
it has to be maintained against a list nobody publishes. `4bd98dd63` removed that
allowlist for exactly this reason, so the port never had it.

Test: `TestStreamOpenAICompletionsOpenRouterNativeFinishReason`

### D787

**A loopback OAuth callback server is closed outright, because a preconnected socket makes `Shutdown` run out its whole deadline.**

A browser may open a connection ahead of time (a preconnect, or a spare keep-alive
socket) and never send a request on it. `http.Server.Shutdown` stops accepting and
then waits on the connections it tracks; a connection that has sent nothing is
neither idle nor active to it, so it is not closed and `Shutdown` blocks until its
context deadline. Every login that left such a socket stalled a full second on the
way out, and the leftover connection stayed attached to the old server, so a second
`/login` on the same fixed port could have its callback answered by the first with
`State mismatch.` (pi v1.8.0 `268d21d13`, #12724).

Measured on pier before the fix, one silent preconnect and one real callback:

| teardown | time | connection left open |
| --- | --- | --- |
| `Shutdown(1s)` | **1.000 s** | until the deadline expires |
| `Close()` | 0.00 s | no |

Upstream calls `server.close()` and then `server.closeAllConnections()`. In Go the
order has to be the reverse of a naive port: `Shutdown` before `Close` would block
on the very connection that has to go, so `Close` alone is what terminates both
the listener and every connection. A test that only calls `Close` first passed
immediately while the same test against `Shutdown` took 1.000 s, so the ordering is
pinned rather than assumed.

**Rejected**: a per-socket registry with `Connection: close`, the shape of the
superseded #12725. It tracks connections the server can see and needs a write to
each of them; `Close` reaches the same end in one call.

**Checked**: closing does not truncate the callback page. The handler writes the
response before it settles the wait, so the bytes are handed to the kernel first.
A slow reader that sleeps 300 ms after the handler settled still received the whole
page (2197 bytes).

`RadiusCallbackServer` and `OpenRouterCallbackServer` had their own copies of the
`Shutdown` call; all four servers now route through `shutdownCallbackServer`.

Test: `TestShutdownCallbackServerClosesAPreconnectedSocket`

### D788

**A Windows bash takes its command from an environment variable, because the Cygwin runtime truncates a quoted argv.**

Windows bash (Git Bash, MSYS2, Cygwin) parses its command line with the Cygwin
runtime. For a process started by a native parent, that runtime silently cuts a
quoted argument at about 8 KB and splits an unquoted one at newlines. So
`bash -c <command>` runs only part of the command **and exits 0**:

| command | result |
| --- | --- |
| a long script killed mid-way | prints `START`, never `DONE`, exit 0 |
| `true\nfalse` | runs `true` with `$0=false`, exit 0 |

Pier found `Git/bin/bash.exe` on Windows (`coding/shell.go:215-227`) and then passed
the command as an argv argument, so every command over the limit was truncated
(pi v1.8.0 `4b9d057f0`, #12340, `utils/shell.ts`).

Such a shell now gets a third `CommandTransport`, `"env"`: the command goes in
`PI_BASH_COMMAND` and the shell runs

```sh
: "${PI_BASH_COMMAND?pi: the command was not passed in PI_BASH_COMMAND}"; eval -- "unset PI_BASH_COMMAND; $PI_BASH_COMMAND"
```

The environment arrives whole or the spawn fails, with no 32 KB command-line cap.
The variable is unset before the command runs, so children do not inherit it, and
the missing-variable form makes a caller that still appends the command to argv
error instead of running nothing. `unset` shares the command's first line so
`$LINENO` matches `bash -c`, and `--` keeps a command starting with `-` from reading
as an `eval` option.

Launchers under a `WindowsApps` directory start WSL, which does not receive Windows
environment variables, so they keep argv; the System32/Sysnative stub keeps its
`stdin` transport. Other shells and other platforms are unchanged.

The three call sites (`bashexecutor.go`, `tools_bash.go`,
`resolveconfigvalue.go`) each repeated the transport decision and would each have
needed the new arm. They now route through `prepareShellCommand`, which returns the
argv, the stdin reader and the environment for one invocation, so a fourth
transport cannot be added in one place and forgotten in the others.

**Verification note**: this is a Windows-only path and CI has no Windows runner, so
it is verified by the compiler on windows/amd64 and windows/arm64 plus
`TestWindowsBashUsesEnvTransport`, which drives `bashShellConfigFor(goos, shell)`
with the platform passed in. The truncation itself was not reproduced here: there
is no Windows host. The authority is the reference commit's measurements.

Test: `TestWindowsBashUsesEnvTransport`

### D789

**A loaded skill copies its name and description out of the parsed frontmatter.**

The frontmatter parser returns substrings of the decoded file. Go keeps a
substring's whole backing array alive while any slice into it is reachable, so a
`Skill` holding only `name` and `description` still pinned the entire `SKILL.md`
body. Upstream hit the same shape through V8's sliced strings (pi v1.8.0
`fad055892`, `utils/skills.ts`).

Measured on pier, 20 skills with 1 MiB bodies each:

| | retained heap |
| --- | --- |
| before | **20.2 MiB** |
| after | **0.0 MiB** |

The cost is per live session, because each session builds its own resource loader,
so a long-lived process accumulated one copy of every skill file per session.

**Only the skill path copies.** A prompt template keeps the file body in `Content`
by design, so a description that points into it costs nothing extra, and no other
package parses `SKILL.md` frontmatter. `agent_session.go`'s skill-block slice reads
the transcript, which is retained for other reasons.

The regression test measures retained heap rather than a string header, because
there is no way to read a string's real capacity without copying it:
`unsafe.StringData` gives the data pointer, and `unsafe.Slice` over it always
reports capacity equal to its length, so that assertion passed without the fix.
The threshold is a quarter of the aliased size, well above GC noise.

Test: `TestLoadSkillDoesNotRetainTheSkillFile`

### D790

**`auth print-api-key --model` finds a provider whose key is not stored in auth.json.**

With `--model` and no `--provider`, the command restricts candidate providers to
those that could own the model. It filtered on `ListCredentials`, which reports
only credentials **stored** in auth.json. A key from an environment variable such
as `OPENAI_API_KEY`, or an `apiKey` in models.json, is not stored, so that provider
was skipped and the command failed while the same command with `--provider`
printed the key fine (pi v1.8.0 `e1efbcd64`, `cli/credential-print.ts`).

Measured on pier, provider configured from the environment and nothing stored:

| invocation | reference | pier (before) |
| --- | --- | --- |
| `--provider openai` | prints the key | prints the key |
| `--model gpt-5.5` | prints the key | **`Model "gpt-5.5" not found`** |

The candidate filter now also accepts a provider `HasConfiguredAuth` reports as
configured. Two adjacent behaviours are unchanged and pinned:
`print-bearer-token` still skips a provider with no OAuth credential, because the
credential type still comes from `ListCredentials`; and a bare model id matching
several configured providers still asks for `--provider`.

`auth logout` keeps reading `ListCredentials` alone. It removes stored
credentials, so a key from the environment or models.json is not its business —
the same reason upstream left the other callers alone.

Test: `TestResolveCredentialForPrintFindsAnEnvironmentKey`

### D791

**Navigating `/tree` to a user message summarizes that prompt, and returns its text even at the leaf.**

Navigating to a user (or `custom_message`) entry moves the new leaf to that
entry's **parent** and puts its text back in the editor. Two things went wrong when
the entry was not summarized as part of the branch (pi v1.8.0 `12a7ca7ee`,
`agent-session.ts` `resolveTreeNavigationTarget`):

| | reference | pier (before) |
| --- | --- | --- |
| entries summarized when selecting a prompt | old leaf up to the common ancestor with the **new leaf** | old leaf up to the **selected** entry |
| what the summarizer received for `hello` / `hi` / `migrate the parser…` / `Done.`, selecting the third | the branch it leaves, prompt included | **`[Assistant]: Done.` only** |
| editor text when the selected prompt is already the leaf | the prompt's text | **empty** |

The selected prompt left the context and was never summarized, so going back to
it discarded it with no trace in the summary. The second row is a separate
consequence of the same shape: the no-op guard returned early for
`targetID == oldLeafID`, but a user message at the leaf still moves the leaf to its
parent, so it is not a no-op and its text belongs in the editor.

`CollectEntriesForBranchSummary` now takes the **new leaf** and treats an empty
value as the root with an empty path. That last part matters in Go:
`GetBranch("")` returns the *current* branch, so passing the empty root id
directly would have compared the branch against itself; the collection is a
no-op for the root only because the path is empty, not because the id is empty.

Test: `TestNavigateTreeSummarizesTheSelectedPrompt`

### D792

**Under `screen`, 24-bit colour needs `TERM` to end in `-direct`; under `tmux` the inherited hint still counts.**

`screen` drops 24-bit colour unless its own `truecolor` option is on, and an
inherited `COLORTERM` cannot tell whether it is: the variable is set by the outer
terminal and survives into the `screen` session either way. `tmux` does forward
24-bit when its client does, so the same hint is meaningful there. Pier had one
branch for both, so the two terminals answered the same way when they must not
(pi v1.8.0 `d87e3273f`, `terminal-image.ts`).

Measured against the compiled reference and pier, same environment:

| `TERM` | `COLORTERM` | reference | pier (before) |
| --- | --- | --- | --- |
| `screen-256color` | `truecolor` | 256 | **24-bit** |
| `screen` | `24bit` | 256 | **24-bit** |
| `screen-direct` | unset | 24-bit | 24-bit |
| `screen-direct-256color` | `truecolor` | **256** | 24-bit |
| `tmux-256color` | `truecolor` | 24-bit | 24-bit |

So the old branch was wrong in both directions: it enabled 24-bit on `screen` from
a hint that says nothing about it, and it ignored the `-direct` suffix that does.
The rule is now the reference's: `screen` reports true colour only when `TERM` ends
in `-direct`; `tmux` keeps the shared hint.

`coding/terminalcaps.go` carries the same switch for the renderer because `tui`
cannot import `coding`, and the two must agree, so both were fixed together.

Tests: `TestTerminalDetectsTrueColor`, `TestDetectTerminalCapabilities`

### D793

**Printable-key decoding rejects DEL and C1, and every handler uses the one decoder.**

Kitty CSI-u and xterm `modifyOtherKeys` can encode a control key as a codepoint.
`Shift+Backspace` arrives as `\x1b[27;2;127~` or `\x1b[127;2u`, so the decoders
turned it into a literal DEL byte and **inserted it as text**; a C1 codepoint
(0x80–0x9f) did the same. Both decoders only rejected codepoints below 32, while
`Input` and `TreeList` already filtered `< 32`, DEL and C1 after decoding, so the
two halves disagreed (pi v1.8.0 `84eddd7bb`, `keys.ts`).

Measured against the pinned module:

| input | reference | pier (before) |
| --- | --- | --- |
| `\x1b[27;2;127~` (Shift+Backspace) | rejected | **`\x7f` inserted** |
| `\x1b[133;2u` (C1 0x85) | rejected | **`\u0085` inserted** |
| `\x1b[27;2;65~` (Shift+A) | `"A"` | dropped by `Input`, raw bytes by `TreeList` |
| `\x1b[97:65;2u` | `"A"` | `"A"` |

Three defects of one family:

1. `isControlCodepoint` now covers C0, DEL and C1, so both decoders reject what the
   handlers already filtered.
2. `Input.handleInput` used `DecodeKittyPrintable` only, so `modifyOtherKeys` input
   was dropped: a shifted letter typed into `/login`, `/resume`, `/model`,
   `/settings` or a search box never appeared. `Editor` already used the shared
   decoder.
3. `TreeList.handleInput` decoded neither, so the escape bytes were appended to the
   search query and matched nothing.

All three now go through `DecodePrintableKey`, then apply the control-character
filter to the decoded text.

**Golden fixture note**: `tui/testdata/keys_golden.txt` recorded the pre-fix
reference output — two `decode` rows expecting `"\x7f"` for `\x1b[27;1;127~`. There
is no generator for this fixture, so those two rows were corrected by hand against
the pinned module's own `decodePrintableKey`, which now returns `undefined` for
exactly those inputs. Every other row is untouched, and `parseKey` is unchanged.

Tests: `TestDecodePrintableKeyRejectsControlCodepoints`,
`TestInputAcceptsModifyOtherKeysPrintable`,
`TestTreeSelectorSearchDecodesPrintableKeys`

### D794

**An `upstream SSE stream failed` gateway error is retried.**

One OpenAI-compatible gateway relays upstream failures with three wordings. The
retry list matched `upstream request failed` and `HTTP/2 stream failed`, and had
nothing for the SSE wording, so with automatic retry on an
`upstream_error: upstream SSE stream failed` ended the turn instead of being
retried (pi v1.8.0 `e67240c1f`, `utils/retry.ts`, #12605).

Measured against the pinned module:

| message | reference | pier (before) |
| --- | --- | --- |
| `upstream_error: upstream SSE stream failed` | retried | **turn ended** |
| `Upstream SSE stream failed` | retried | **turn ended** |
| `upstream sse stream failed` | retried | **turn ended** |
| `upstream_error: Upstream request failed` | retried | retried |

The pattern is `upstream.?sse.?stream.?failed`, the reference's own expression, not
a narrower literal, so the case and separator variants match exactly as theirs do.
Checked on the boundary inputs: `upstream-sse-stream-failed` and a sentence
containing the wording retry, a double space between words does not, and a
quota or billing prefix still wins over it — all three matching the pinned
module's results exactly.

Tests: `TestRetryableProviderErrorsMatchRelayedGatewayWording`

### D795

**A lost terminal runs the shutdown's cleanup instead of exiting on the spot, and never cuts a running shutdown short.**

Interactive mode exited 129 on the first `EIO`/`EPIPE`/`ENOTCONN`/`ENOTTY` from a
standard stream, which skips every cleanup: the aborted turn is not saved,
extensions never see `session_shutdown`, so a subagent runner stays orphaned, and
pending credential writes are not awaited (pi v1.8.0 `402b2134e`, #12317,
`handleTerminalLost`).

Three defects on the same path, two of them reachable in pier:

| | reference | pier (before) |
| --- | --- | --- |
| cleanup before the terminal-lost exit | the SIGHUP cleanup | **none: exit 129 at once** |
| terminal error during a running SIGHUP shutdown | arms a 5 s deadline, shutdown continues | **hard exit cuts it short** |
| terminal code reaching an uncaught exception | a real crash, recorded | **silently exited 129** |

`HandleTerminalError` now records the loss, and either forces an exit after a 5
second deadline when a shutdown is already running, or runs the shutdown cleanup
and exits 129. The deadline is closed when the shutdown finishes, so a completed
shutdown stands the timer down rather than racing it.

`UncaughtCrash` no longer special-cases a terminal code: genuine terminal errors
go to the stream handler above, so one arriving here came from elsewhere, such as
a write to the exited child's stdin, and is recorded as a crash.

**The extension half has no target in pier.** `DisposeRuntime` is wired by no
production caller because extension mechanics are out of scope (D41). The hook is
now called on the terminal-lost path anyway, so the behaviour is correct the moment
a caller wires it, and the orphaned-subagent half of the upstream bug is
unreachable here rather than fixed.

**A pre-existing test encoded the old `UncaughtCrash` behaviour** — "a dead-terminal
error is not a crash: it takes the emergency exit path without recording". Upstream
changed that deliberately, so the test changed with it rather than the fix bending
to it.

Tests: `TestLifecycleTerminalErrorDuringShutdownDoesNotCutItShort`,
`TestLifecycleTerminalLostExitsAfterCleanup`, `TestLifecycleCrashPaths`

### D796

**`Input.SetValue` ends the edit in progress and is one undo step.**

`SetValue` replaced the value without touching `lastAction` and without recording an
undo snapshot. Three symptoms followed from that one omission (pi v1.8.0
`1baa42441`, `components/input.ts`; `Editor.setText` already did it right):

| | reference | pier (before) |
| --- | --- | --- |
| typing after a programmatic clear | a new typing action | **coalesced with the typing before it, so undo skipped the cleared value** |
| a kill after it | a new kill-ring entry | **appended to the previous entry** |
| yank-pop after it | returns immediately | **deleted characters of the new value** |

Measured: type `abc`, `SetValue("")`, type `xy`, then undo twice. The reference
yields `""` then `"abc"`; pier yielded `""` then `""`, because the cleared value was
never a snapshot. The kill-ring row measured 1 entry where the reference has 2.

`SetValue` now clears `lastAction` and pushes an undo snapshot when the value
actually changes, so a programmatic set is a step of its own.

**A pre-existing test encoded the third symptom.** `TestInputYankPopClampsLikeJSSlice`
asserted that a `yankPop` after `SetValue` produced `"LONGVALUE"`, which only
happened because `lastAction` survived the set. The reference's `setValue` sets it to
null, so `yankPop` returns before touching the value. The test now expects the value
to be untouched, and keeps its original point (the clamp does not panic).

Test: `TestInputSetValueResetsEditHistory`

### D797

**The built-in model defaults track the reference's current catalog.**

Four providers kept a default the reference had already moved off, because both are
still in the catalog: nothing failed, a new user of that provider simply started on
an older model (pi v1.8.0 `a5b95c121`, `core/model-resolver.ts`).

| provider | reference | pier (before) |
| --- | --- | --- |
| `opencode` | `kimi-k3.1-pro` | **`kimi-k2.7-code`** |
| `openai` | `gpt-6.2-sol` | **`gpt-6.1-sol`** |
| `azure` | `gpt-6.2-sol` | **`gpt-6.1-sol`** |
| `openai-codex` | `gpt-6.2-sol` | **`gpt-6.1-sol`** |

Every other provider already matched: a comparison of all 42 defaults against the
pinned source reports no divergence after this change.

**The stale values were invisible to the existing test.**
`TestDefaultModelPerProviderTracksCurrentModels` compares the table against a copy of
itself, so a stale default and a stale expectation agree. The new test argues from
the reference's value and asks the generated catalog whether the default resolves,
which is a fact the table cannot supply.

Test: `TestDefaultModelPerProviderMatchesTheReference`

### D798

**A flash message hides on the render loop's frame deadline, not by its own timer.**

Upstream gives each flash its own `setTimeout` whose callback removes the entry and
calls `requestRender()`, so a flash lives exactly its duration with no cooperation
from the renderer. The port has no per-entry timer: a flash carries an `expiresAt`
deadline and `AnimationFrame` reports when the walk has to wake, so the hide rides
the same clock as every other animation (pi v1.8.0 `components/alt-screen-flash.ts`).

This is a deliberate difference, not a port of the same shape, and it needed work to
keep the behaviour identical:

| | reference | pier |
| --- | --- | --- |
| who hides the flash | its own timer | the animation walk, at the reported deadline |
| what happens on an idle screen | the timer fires anyway | **nothing asked for a frame, so `Copied!` stayed on screen indefinitely** |
| a paint after the deadline | entry already gone | `Render` expires too, so a paint never shows a stale flash |

The middle row was a real bug in the first version: `AltScreen.AnimationFrame`
considered only the selection drag, so nothing woke the walk at a flash's expiry. It
now includes the flash container's deadline, and an expired entry asks for one more
frame so the removal paints.

The deadline rather than a timer keeps the hide on the single render clock, and the
JavaScript timer quirks are reproduced in the deadline instead of a `time.Timer`:
an explicit zero duration becomes the 1 ms timer minimum, and an oversized duration
becomes the 1 ms value `setTimeout` clamps to.

Tests: `TestFlashingScreenAsksForAFrameAtTheFlashExpiry`,
`TestExpiredFlashIsGoneAndRepainted`, `TestExplicitZeroFlashUsesTimerMinimum`,
`TestOversizedFlashDurationUsesJavaScriptTimerClamp`

### D799

**A clipboard file path is rejected when it carries a control character, and bash mode quotes the paths.**

Upstream `handleClipboardPaste` (`interactive-mode.ts:3389-3405`, pi v1.8.0) guards the
copied paths twice before touching the prompt, and the port did neither:

| | reference | pier before |
| --- | --- | --- |
| a control character in any path | `throw new Error("Clipboard file path contains control characters")` → shown as a paste error | inserted literally |
| bash mode | `filePaths.map(quoteIfNeeded).join(" ")` | `strings.Join(paths, "\n")`, the same as prompt mode |

Both are reachable from an ordinary copy: a file name may contain a newline on every
Unix, and the clipboard is whatever another process put there. The newline case is the
one that matters, because in bash mode a newline in the prompt ends the command and
starts a second one, so a copied path could add a command the user never typed. The
guard covers it before the paste, and the quoting keeps a path with a space as one
argument.

`controlCharacterPath` mirrors the reference's `/\p{Cc}/u` test with
`unicode.IsControl`. The bash-mode join uses the existing `QuoteIfNeeded`, which is an
exact port of the reference's `quoteIfNeeded`: verified identical on `/tmp/a.txt`,
`/tmp/a file.txt`, `it's`, the empty string, `a'b` and a non-ASCII path.

The reference also pads a leading and trailing space around the inserted text when the
cursor touches a non-space character. That half is not missing from the port: it lives
in the editor's own `handlePaste` (`tui/editor.go:1100-1111`), which prepends a space
for a `/`, `~` or `.` path after a word character, so the same padding happens one layer
down where upstream's editor also does it.

Test: `TestHandleRightClickPasteRejectsControlCharactersInFilePaths`,
`TestHandleRightClickPasteQuotesPathsInBashMode`

### D800

**A provider's baseline and fetched model catalogs are merged once per publish, not on every read.**

Upstream `createProvider` re-merged `baselineModels` with the fetched catalog on every
`getModels()`/`getAllModels()` call, using a `findIndex` per fetched model, and
`Models.getModel()` calls `getModels()` — so each lookup was quadratic in catalog size.
`073b0bae8` ("merge createProvider model catalog once per publish, not per read",
#12366, closes #12311) moved the merge into the two publish update callbacks and cached
the result; `packages/ai/src/models.ts:1127`. The commit body carries the measurement
the port can be held to: **300 baseline + 5,000 fetched models, 100 `getModel()` calls
take 8 ms.**

That fix is inside the pinned v1.8.0, and pier still had the pre-fix shape: the getter
locked and rebuilt the merged slice on every call. Measured on upstream's own numbers,
before this row:

| | 100 `getModel()` calls, 300 + 5,000 models |
| --- | --- |
| reference (pinned, after `073b0bae8`) | **8 ms** |
| pier before | **8.65 s** |
| pier after | **91 ms** |

`CreateProvider` now merges once and caches, and every path that installs a dynamic
catalog (the stored-restore update and the network-refresh update) resets the cache
through `setDynamicModels`. The merge itself moved to `mergeProviderModels`, unchanged
in semantics: a dynamic entry replaces a baseline entry with the same type and id, and
otherwise appends.

`ModelsGetter` still supplies the baseline on the first read after a publish. Its one
caller (`WrapProviderWithVirtualModels`, `ai/virtualmodels.go:24`) returns a fixed
slice, so a getter that returned a fresh list per call would need the cache invalidated
on every read; the seam is documented as the current model list, and no caller varies it.

Test: `TestCreateProviderMergesModelsOncePerPublish`

### D801

**A session tree with a chain hanging off a parent cycle is still walked in finite time.**

The reference has no cycle handling: `buildSessionTree` (`session-selector.ts:196-240`)
pushes a child under any parent it finds, so a session file whose `parentSessionPath`
points at itself or at a two-node loop makes both of them unreachable from any root,
and the picker silently drops them. The port added a repair (D567) that marks the tree
proper by reachability from the roots and promotes every unmarked cycle member to a
root, cutting each edge into it so the promoted node is not its own descendant.

That cut walked the parent chain until it arrived back at the promoted node. A chain
hanging off the loop never arrives: with `/x -> /a`, `/a -> /b`, `/b -> /a`, the walk
from `/x` visits `/a`, `/b`, `/a`, `/b`, … forever. `buildSessionTree` runs on the
loader-progress path and on every filter change, on the UI thread, so the session
picker hung instead of showing the list.

The walk now stops at the first ancestor it has already cut:

```go
cut := map[*sessionTreeNode]bool{node: true}
for parent := parentOf[node]; parent != nil && !cut[parent]; parent = parentOf[parent] {
```

Verified on six shapes with no session dropped and acyclic chains intact: a three-node
cycle, a chain into a two-node cycle, a chain into a three-node cycle, two disjoint
cycles, a self-parent, and a plain chain (`/r -> /s -> /t` still renders at depths
0/1/2).

Test: `TestBuildSessionTreeTerminatesOnAChainIntoACycle`

### D802

**A bad `models.json` reloads as a warning, not an error.**

Upstream's `handleReloadCommand` reports a `models.json` parse error with
`this.showWarning(\`models.json error: ${modelsJsonError}\`)`
(`interactive-mode.ts:6836-6839`, pi v1.8.0). A broken `models.json` degrades one
input to the reload — it does not fail it — so the message is a yellow notice.

The port routed the same message to `showError`, which renders
`ActiveTheme().Fg("error", "Error: "+text)` instead of
`ActiveTheme().Fg("warning", "Warning: "+text)`
(`interactivemode_run.go:190-211`). The user saw a red failure banner for something
that had loaded, and while `TestHandleReloadCommand` had a case for this path, it
asserted the buggy channel and so could not catch it — the second time a pre-existing
test encoded the behaviour it was meant to pin (cf. D759, D796).

The reload path now calls `showWarning`. `TestHandleReloadCommand` asserts the message
lands in the warning channel and that no `models.json` message reaches the error
channel; it fails with the production file stashed and passes with it.

Test: `TestHandleReloadCommand`

### D804

**A `ModelsGetter` is read live, and only a static baseline is cached.**

D800 moved the baseline+dynamic merge out of the read path, which is right for a
provider whose baseline is a fixed slice. `remoteCatalogProvider`
(`coding/remotecatalog.go:279-293`) is not such a provider: its `ModelsGetter` merges a
persisted overlay onto **another** provider's catalog as it stands at that moment:

```go
ModelsGetter: func() []*ai.Model {
	modelsMu.Lock(); models := dynamicModels; modelsMu.Unlock()
	return mergeCatalogModels(provider.GetAllModels(), models)
}
```

Caching that answer froze the catalog at the first read. Five remote-catalog tests
failed — `TestOpenRouterRefreshUsesTheKeySpecificModelCatalog` reported **413 models
where one was expected**, and `TestCreateModelRuntimeOfflineCreateLoadsTheStoreWithoutNetwork`
found no stored overlay — because a refresh published its overlay and the reader kept
serving the pre-refresh slice. `recomposeProvider` does not help: the new provider's
getter derives from the same stale inner catalog.

`currentModels` now takes the uncached path whenever `input.ModelsGetter != nil`, and
still caches when the baseline is `input.Models`. The measured win D800 bought is
unaffected: `TestCreateProviderMergesModelsOncePerPublish` still passes (8.65 s → 91 ms
for 100 `getModel()` calls over 300 + 5,000 models).

Test: `TestCreateProviderGetterSeesTheCurrentBaseline`

### D805

**The constructor fills an entirely unset compaction block, not one with a zero `reserveTokens`.**

`NewAgentSession` treated `Settings.Compaction.ReserveTokens == 0` as "unset" and
replaced the whole block with `DefaultCompactionSettings`. A user file that disables
compaction and pins the reserve to zero therefore ran with compaction **enabled** at
16384:

```json
{"compaction": {"enabled": false, "reserveTokens": 0}}
```

`GetCompactionSettings` resolves that to `enabled=false, reserveTokens=0`, and pier's
constructor silently turned it into `enabled=true, reserveTokens=16384`. Upstream reads
the two settings independently and substitutes a default only for an absent value
(`settings-manager.ts:899-909`, `getCompactionSetting`), so an explicit 0 stays 0.

Go cannot distinguish an absent `int64` from an explicit 0, but it does not need to:
`compactionSettingsOf` always resolves `keepRecentTokens` to 20000, so a real
configuration never arrives with all three members zero. The constructor now defaults
only `CompactionSettings{}` and leaves every other block alone.

Test: `TestNewAgentSessionKeepsAZeroReserveToken`

### D806

**A malformed Mistral event reports the reference's message, not Go's unmarshal text.**

`parseMistralEvent` decoded straight into `mistralCompletionEvent`, so a payload whose
`choices` was not an array errored inside `encoding/json` and the user saw Go's own text:

```
json: cannot unmarshal number into Go struct field mistralCompletionEvent.choices of
type []struct { FinishReason string "json:\"finish_reason\""; Delta struct { ... } }
```

That names an internal struct and its fields in a message shown in the transcript.
Upstream checks the shape before reading any field
(`api/mistral-conversations.ts:494-496`):

```ts
if (!isMistralRecord(parsed) || !Array.isArray(parsed.choices)) {
    throw new Error("Invalid Mistral streaming event");
}
```

A decode failure for the record shape now reports `Invalid Mistral streaming event` too.
A non-record payload (`5`, `[]`, `"x"`, `null`, `true`) already produced that message on
both sides — verified 5/5 against the compiled module. An empty array is still an array,
so `choices: []` stays a valid event with no choice, not an error.

Test: `TestMistralNonArrayChoicesReportsTheReferenceMessage`

### D807

**The cross-project session warning goes to stderr, like the session-id warning.**

`resumeSession` prints `Session found in different project: …` before prompting to fork.
It used `fmt.Println`, so the line went to stdout. In `--mode json` a consumer parses
every stdout line, so the warning corrupted the protocol stream.

Upstream writes it with `console.log` (`main.ts:442`), which looks like stdout but is
not: `takeOverStdout()` runs at `main.ts:712`, before `createSessionManager` (`:406`),
and `core/output-guard.ts:45-69` rebinds `process.stdout.write` to `rawStderrWrite`. The
line therefore lands on stderr. This is the same rule the neighbouring session-id
warning already follows (D241), and that site kept its own test while this one did not.

The fix is the one already applied beside it: `fmt.Fprintln(os.Stderr, …)`.

Test: `TestResumeSessionCrossProjectWarningGoesToStderr`

### D808

**`LoadModelConfig` strips the file's comments once, not once per scan.**

The pin strips `models.json` once and reads providers from the parsed object
(`core/model-config.ts:183-207`:

```ts
parsed = JSON.parse(stripJsonComments(stripBom(content)));
...
for (const [providerId, provider] of Object.entries(parsed.providers)) { ... }
```

) — one pass, so `providers` keeps `JSON.parse`'s own key order. This port keeps the
file's provider order by scanning the **text** (`topLevelJSONOrder`) and re-reads the
provider objects from the raw text (`modelConfigProperty`) as well, and each of those
three consumers re-ran `StripJSONComments(StripBom(...))` on the whole file. Both
regexes scan every byte, so a load stripped the file three times.

Measured on the same 470 KB file (20 providers × 200 models), five loads:

| | per load |
| --- | --- |
| reference (`ModelConfig.load`) | **22 ms** |
| pier, three strips | **320 ms** |
| pier, one strip | **150 ms** |

The realistic case moves too, which is why this is not a pathological-only win: a 6 KB
hand-written `models.json` (5 providers × 20 models) went **3.51 ms → 2.31 ms** per load.

`LoadModelConfig` now strips once into `stripped` and passes that to all three
consumers. Order, validation and error text are unchanged: `topLevelJSONOrder` and
`modelConfigProperty` only read the text, and the parse still sees the same bytes.

The remaining 150 ms is the two regex scans themselves over 470 KB; they are the pin's
own patterns over `jsWhitespaceClass`, kept as they are.

`stripJSONCommentsCalls` counts the passes so the test asserts the invariant instead of
timing it.

Test: `TestLoadModelConfigStripsTheFileOnce`

### D809

**A spill file that cannot be *created* latches an error, from every caller.**

D773 latched the spill *write* failure and the create failure reached from `finish()`. Two
other callers of `ensureTempFileLocked` discard the error:

```go
if err := o.ensureTempFileLocked(); err != nil { return err }   // Append
_ = o.ensureTempFileLocked()                                    // Finish
_ = o.ensureTempFileLocked()                                    // Snapshot(persistIfTruncated)
```

`createActiveTempOutput` failing (missing or unwritable `TMPDIR`) therefore returned the
error to a caller that dropped it, and `spillErr` stayed nil. The snapshot then reported
`Truncation.Truncated = true` with **no** `FullOutputPath` and **no** `FullOutputError`, so
`formatOutput` told the model nothing was wrong while no full-output file existed. The
reference reports it (`core/tools/bash.ts:378-382`, `Could not save the full output:
${file.error}`).

`ensureTempFileLocked` now sets `spillErr` before returning a create failure, so
`Snapshot` renders the reason however the attempt was reached. The write-failure half
already latched through `abandonSpillLocked`; this closes the other half.

Test: `TestOutputAccumulatorLatchesAFailedSpillCreate`

### D810

**A configured `anthropic-beta` list is trimmed the way `String.prototype.trim` trims.**

`GetBetaFeatures` splits a caller-supplied `anthropic-beta` header on commas and trims
each part. The reference maps `feature.trim()` over them
(`api/anthropic-messages.ts:1267-1276`), which removes JavaScript's `\s` plus `U+FEFF`.
Pier used `strings.TrimSpace`, whose set is `unicode.IsSpace`. The two disagree on exactly
two code points, in opposite directions:

| input | reference | pier before |
| --- | --- | --- |
| `"\uFEFFa\uFEFF,b"` | `["a","b"]` | `["\uFEFFa\uFEFF","b"]` (BOM kept on the wire) |
| `"\u0085a\u0085"` | `["\u0085a\u0085"]` | `["a"]` (NEL stripped) |
| `"\uFEFF"` | `[]` | `["\uFEFF"]` |
| `"\u0085"` | `["\u0085"]` | `[]` |

Both reach the wire: a BOM-wrapped feature sent a beta name with a stray BOM attached, and
a NEL-wrapped one silently dropped the feature the user configured. The split now runs
through `ai.JSTrim`, the same helper D718 uses for a proxy SSE payload.

Test: `TestGetBetaFeaturesTrimsLikeJSTrim`

### D811

**An Anthropic HTTP error re-serializes its body and treats a falsy one as no body.**

`anthropicAPIErrorMessage` reproduced only half of the pinned SDK's `APIError.makeMessage`
(`@anthropic-ai/sdk/core/error.mjs:10-32`):

```js
const msg = error?.message ? (typeof error.message === 'string' ? error.message : JSON.stringify(error.message))
          : error ? JSON.stringify(error) : message;
if (status && msg) return `${status} ${msg}`;
if (status) return `${status} status code (no body)`;
```

Pier appended the trimmed **raw** body, so two things differed:

| body | SDK | pier before |
| --- | --- | --- |
| `{ "error": {"type":"x", "message":"m"} }` | `400 {"error":{"type":"x","message":"m"}}` | `400 { "error": {"type":"x", "message":"m"} }` |
| `0`, `false`, `""`, `null` | `400 status code (no body)` | `400 0` / `400 false` / `400 ""` / `400 null` |

A truthy body is re-serialized, so the raw whitespace is gone; a falsy one makes `msg`
undefined and the message falls back to `"<status> status code (no body)"`. Verified
**16/16 identical** against the real SDK, including `1e10`, `1.5`, a `null` member and
`é`. A non-JSON body still keeps its trimmed text on both sides.

The falsy-body half is separate from the openai-SDK helper: `openAIAPIError`
(`ai/openrouter_images.go`) keeps the raw text for a body with no `error` member,
because the pin renders `403 nope` for a plain-text body
(`ai/testdata/provider-hooks/golden.json`, which regenerates byte for byte). Copying the
openai SDK's own `errorResponse?.["error"]` fallback there broke that golden, so the two
helpers legitimately differ.

Test: `TestAnthropicAPIErrorMessageMatchesTheSDK`

### D812

**`withProgressToken` spreads non-object params into an object, as the reference does.**

Upstream builds request params as a spread (`packages/mcp/dist/client.js:526-528`):

```js
const requestParams = progressToken === undefined ? metaParams
  : { ...metaParams, _meta: { ...(isObject(metaParams?._meta) ? metaParams._meta : {}), progressToken } };
```

Spreading a non-object still yields an object with the value's enumerable keys, so an
array becomes `{"0":…,"1":…}` and a string becomes one entry per **UTF-16 code unit**.
Pier rebuilt the map only from a `map[string]any`, so a slice or string `params` lost
every element and only `_meta` reached the server:

| params | reference | pier before |
| --- | --- | --- |
| `[]int{1,2}` | `{"0":1,"1":2,"_meta":{"progressToken":7}}` | `{"_meta":{"progressToken":7}}` |
| `"abc"` | `{"0":"a","1":"b","2":"c","_meta":…}` | `{"_meta":…}` |
| `"😀"` | two entries (a surrogate pair) | `{"_meta":…}` |

`Client.Request` takes `params any`, so a caller can pass either. `spreadIntoObject` now
reproduces the spread for an object, an array and a string, and contributes nothing for a
number, boolean or null (which the reference also spreads to an empty object). A lone
surrogate still renders as U+FFFD, which is D253's documented normalisation: a Go string
cannot hold one, so the entry count matches the reference even where a single unit's value
cannot.

Test: `TestWithProgressTokenSpreadsParamsLikeTheReference`

### D813

**The agent's `SystemPrompt` is refreshed at every transcript mutation, not only on `message_end`.**

Upstream's state carries the prompt as a live getter over the transcript
(`packages/agent/src/agent.ts:90-92`, v1.8.0):

```js
get systemPrompt() {
  return getCurrentSystemPrompt(messages);
}
```

`getCurrentSystemPrompt` is O(transcript) with a map allocation, so pier stores the
resolved string instead. But it refreshed the stored copy only in `processEvents` on
`message_end`, so every other transcript mutation left it stale:

| mutation | transcript | `State().SystemPrompt` before |
| --- | --- | --- |
| `SetMessages([system])` (`sdk.go:618`, a resume) | `[system]` | `""` |
| `AppendMessages(system)` | `[system]` | `""` |
| `SetMessages(nil)` | `nil` | the previous prompt |
| `Reset()` | `[baseline]` | the previous prompt |

The HTML export is the reader that trusts the stored field: it copies
`state.SystemPrompt` into the payload (`coding/interactive/exporthtml.go:718,728`) rather
than re-deriving it, so a session resumed and then exported lost its system prompt from
the exported file. `AppendMessages`, `SetMessages`, `Reset` and `processEvents` now all go
through `refreshSystemPromptLocked`, so the field is current whenever `Messages` changed,
which is the one rule the live getter states.

A live `State()` getter was rejected: it is read 29 times in production but never per
frame, while `GetCurrentSystemPrompt` scans the whole transcript and allocates a section
map, so re-deriving on every read would cost more than refreshing on every write.

Test: `TestAgentStateSystemPromptFollowsTheTranscript`

### D814

**OpenRouter's `native_finish_reason` is compared the way `String.prototype.toLowerCase` compares it.**

Reference: pi v1.8.0 `packages/ai/src/utils/openrouter-finish-reason.ts:53` flags an empty
OpenRouter stop with

```js
if (message.stopReason !== "stop" || nativeReason.toLowerCase() !== "malformed_response") return;
```

Pier used `strings.EqualFold(nativeReason, "malformed_response")`. Go's case folding and
JavaScript's `toLowerCase` disagree on exactly one code point, in opposite directions, and
this comparison only uses one of them:

| reason | `EqualFold` | JS `toLowerCase` | reference | pier before |
| --- | --- | --- | --- | --- |
| `malformed_response` | match | match | flags | flags |
| `MALFORMED_RESPONSE` | match | match | flags | flags |
| `malformed_re\u017Fponse` (long s) | **match** | no match | keeps `stop` | **flags** |

`"malformed_re\u017Fponse"` therefore became `StopError` with `OpenRouter returned an empty
response (native_finish_reason: …)`, and `ai/retry.go:595` matches that text with
`returned an empty response`, so the turn was **retried** where the reference keeps the
`stop`. Every other code point agrees: sweeping all of U+0020–U+FFFF at each of the
eighteen positions found exactly these two substitutions (`\u017F` for the two `s`
characters) and nothing else.

`JSLower` is the helper D810 uses for the same rule. `MALFORMED_FUNCTION_CALL` still stays
non-retryable, which the sweep confirms is unchanged.

Test: `TestFlagOpenRouterEmptyStopLowercasesLikeJS`

### D815

**A deferred-transcript attach clamps `staleBelow` to the shrunken queue.**

`TranscriptRenderer.staleBelow` counts the oldest deferred components that missed a chat
invalidate (a theme change reaches only attached children), and
`refreshDeferredTail` invalidates them by slicing
`r.deferredComponents[from:stale]` with `from = len(r.deferredComponents) - count`
(`coding/interactive/transcript.go:182-194`). The queue leaves from the tail, so the
invariant is `staleBelow <= len(deferredComponents)`.

Two of the three attach paths re-establish it, because they refresh the tail first:

| path | refreshes first | shrinks the queue |
| --- | --- | --- |
| synchronous fallback (nil `PrerenderQueue`) | yes | `attachDeferredTail` |
| `pre.busy` branch | yes (`refreshDeferredTail(count)`) | later |
| **`pre.ready` branch** | **no** | `attachDeferredTail(count)` |

So a warm that finished under the old theme, attached after an invalidate, left
`staleBelow` at the **old** length. The next beat's `refreshDeferredTail` then sliced past
the end: with 200 deferred components, one invalidate and a 64-component pre-warmed chunk,
`len` became 136 while `staleBelow` stayed 200, and
`deferredComponents[72:200]` dereferenced nil (`transcript.go:194`).

`attachDeferredTail` now clamps `staleBelow` down to the new length before it requests the
next render. That is the same rule `refreshDeferredTail` states when it lowers the counter
before invalidating, applied at the other place the queue shrinks.

The one-line reproduction is the `pre.ready` branch, and it is a real one: a theme change
during the chunked replay of a large session is exactly the case `staleBelow` exists for.
`TestLazyTranscriptPrerenderReadyAttachKeepsStaleBelowInRange` fails with a nil
dereference at `transcript.go:194` with the production file stashed.

Test: `TestLazyTranscriptPrerenderReadyAttachKeepsStaleBelowInRange`

### D816

**A llama.cpp login defers model selection unconditionally.**

Upstream's `deferSelection` is a disjunction, not a conjunction
(`packages/coding-agent/src/modes/interactive/interactive-mode.ts:6422-6429`, v1.8.0):

```js
const deferSelection =
  isUnknownModel(previousModel) &&
  (isLlamaCpp ||
    (hasDefaultModelProvider(providerId) &&
      !session.modelRuntime.getAvailableSnapshot()
        .some((model) => model.provider === providerId && model.id === defaultModelPerProvider[providerId])));
```

Pier dropped the `isLlamaCpp ||` branch and required `HasDefaultModelProvider(providerID)`.
`llama.cpp` has no `DefaultModelPerProvider` entry (`coding/modelresolver.go:20-60`), so the
whole expression was false for it and the post-login guidance ran **before** the catalog
refresh that fills the list it reports on:

| provider | reference | pier before |
| --- | --- | --- |
| `llama.cpp`, unknown previous model | `… Refreshing model catalog…`, guidance from the callback | guidance immediately, no refresh status |
| `anthropic`, unknown previous model | deferred | deferred (unchanged) |
| a provider without a default | not deferred | not deferred (unchanged) |

A llama.cpp catalog is loaded by the model manager rather than by a provider default, which
is exactly why the reference special-cases it. A login therefore told the user "No llama.cpp
models are loaded" while the refresh that would have listed them had not run yet.

Probing `CompleteProviderAuthentication` for the three provider shapes showed the divergence
directly: only `anthropic` produced the `Refreshing model catalog…` status.

Test: `TestAuthLlamaCppDefersSelectionUntilTheCatalogRefresh`

### D817

**The llama.cpp post-login guidance keeps its own wording and error channel.**

Reference: pi v1.8.0 `interactive-mode.ts:415-426`. Upstream's `llamaCppPostLoginGuidance`
returns a **status** for a non-empty catalog and an **error** for an empty one, with
adjacent wording: "No llama.cpp models are **available**. Use /llama to **download or load**
a model" and "Use /model to select a llama.cpp model". Pier's
`LlamaCppPostLoginGuidance` (`coding/interactive/interactivemode.go:210-215`) returns one
string that the caller always shows as an error, and names only "loaded"/"load".

Both differences follow from the same out-of-scope dependency: `/llama` ships in
`packages/coding-agent/src/extensions/llama/` (an extension command, D41), and pier has no
`/llama` handler at all — only these two strings mention it. Copying "download or load" would
name a download step the port does not have, and moving the message to the status channel
would need the extension's model list to describe. The words therefore stay as they are; the
**deferral** they depend on is D816's fix. This row records the difference so a later pass
does not re-open it as a parity bug.

Test: `TestInteractiveModeHelpers` (pins the current guidance wording) and
`TestAuthCompleteAuthentication` (covers the channel and the D816 deferral)

### D818

**The width cache counts an eviction only when the delete actually removed the entry.**

`widthCacheStore` memoizes non-ASCII widths in a `sync.Map` bounded by an approximate
counter (`tui/width.go:735-753`). When the counter passes the cap it evicts a batch:

```go
evicted := 0
widthCache.Range(func(key, _ any) bool {
	widthCache.Delete(key)
	evicted++
	return evicted < widthCacheEvictBatch
})
widthCacheEntries.Add(int64(-evicted))
```

`sync.Map.Delete` "does nothing" when the key is already gone, and under concurrent
insertion two goroutines reach the eviction branch together on the same map. Counting the
**attempt** rather than the removal subtracts more than was added, so the counter goes
negative; once it is negative, `Add(1) <= widthCacheCap` is true forever and the cache stops
evicting. Measured on 16 goroutines × 400 distinct keys with the cap at 64:

| | entries | counter |
| --- | --- | --- |
| single-threaded | 80 | 80 |
| 16 goroutines, before | 1220 | **-25** |
| 16 goroutines, after | ≤ cap+batch | non-negative |

`CompareAndDelete(key, value)` reports whether it removed the entry, so only a matched
delete counts. A serial run was exact before and after, which is why
`TestWidthCacheEvictsInBatches` never saw it: it fills the cache from one goroutine.

This is a bound-monotonicity bug, not a leak with a visible frame cost: the map still
memoizes correct widths, so the numbers it returns are right, but the stated cap is the only
thing keeping a long session from growing the map without limit.

Test: `TestWidthCacheCapHoldsUnderConcurrentEviction`

### D819

**The `set_goal` tool trims `status` like JavaScript, not with Go's space set.**

The goal tools are port-local (D234), so `set_goal`'s arguments are model-authored text and
its trim must match what a JavaScript caller would do. `objective` already used `ai.JSTrim`;
`status` used `strings.TrimSpace` on the adjacent line of the same `switch`, and the two
helpers disagree on exactly two code points, in opposite directions:

| input | `strings.TrimSpace` | `ai.JSTrim` (JS `\s`) | `set_goal` before |
| --- | --- | --- | --- |
| `"\uFEFFcomplete"` | unchanged | trimmed | **rejected** as an unknown status |
| `"\u0085complete"` | trimmed | unchanged | **accepted** as `complete` |

Both are wrong in opposite ways. U+FEFF (zero-width no-break space) is in JavaScript's `\s`
and not in Go's `unicode.IsSpace`, so a status pasted from a JS caller kept its BOM and fell
through to `Unknown status "…"`; U+0085 (NEL) is in Go's set and not JavaScript's, so the
tool silently accepted a status the model never spelled. The fix is `ai.JSTrim`, which makes
the field agree with its sibling and with the goal feature's other parsers
(`internal/goal/command.go:36`, `internal/goal/machine.go:364`).

`TestGoalSetStatusTrimsLikeJavaScript` pins both directions plus the plain and unknown cases.

Test: `TestGoalSetStatusTrimsLikeJavaScript`

### D820

**A GitHub Enterprise domain treats a backslash as a path separator, like `new URL`.**

Reference: pi v1.8.0 (`867444aa`), `packages/ai/src/auth/oauth/github-copilot.ts:42-50`
`normalizeDomain` builds `new URL(trimmed.includes("://") ? trimmed : "https://" + trimmed)`
and returns `url.hostname`. For a "special" scheme (http, https, ws, wss, ftp, file) WHATWG
preprocessing turns every `\` into `/` while scanning the authority, so

| input | `new URL(...).hostname` | pier before |
| --- | --- | --- |
| `https://github.com\` | `github.com` | invalid |
| `https://\github.com` | `github.com` | invalid |
| `github.com\` | `github.com` | invalid |
| `https://evil.com\@github.com` | `evil.com` | invalid |
| `https://github.com\@evil.com` | `github.com` | invalid |
| `https:\\github.com` | `https` (no `://`, so the prefix makes the host `https`) | invalid |

Go's `url.Parse` refuses `\` inside a host ("invalid character \" in host name") and
`LoginGitHubCopilot` turns that into `Invalid GitHub Enterprise URL/domain`, so a URL pasted
with a shell escape or a Windows separator was rejected as unusable rather than accepted.
The fix rewrites `\` to `/` before parsing, which is what WHATWG does for the schemes these
domains use. The scheme-only recovery branch already did this rewrite for its own fallback.

`copilotEnterpriseDomain` reaches the same function from a stored credential, so a saved
domain is repaired on read as well. `TestNormalizeGitHubDomain` gained the six cases; five of
its assertions fail with `ai/oauthgithubcopilot.go` stashed.

The remaining spelling differences are D706's: `https://0x7f.1` stays `0x7f.1` where the
reference stores `127.0.0.1`, and both reach the same server.

Test: `TestNormalizeGitHubDomain`

### D821

**The CDATA HTML-block opener folds case like the rest of the HTML block type.**

Reference: marked 18.0.11 (the pinned renderer pi v1.8.0 packages with), its block-level
`html` rule. The whole alternation is built with one `getRegex(..., "i")`, so every branch
is case-insensitive: `<script|pre|style|textarea`, `<\?`, `<![A-Z]` and
`<!\[CDATA\[` alike. Measured: `marked.lexer("<![cdata[x]]>\nb\n")` is
`["html","paragraph"]`, and so is the `CDATA`, `Cdata` and `CDATa` spelling.

Pier split that rule across two functions. `htmlBlockCloser` (which finds the `]]>` terminator)
used the case-folding helper, but `isHTMLBlockStart` — the gate that decides whether the line
is an HTML block at all — compared `"<![CDATA["` with `strings.HasPrefix`, so a lowercase or
mixed-case opener was not recognized and the whole construct fell through to a paragraph:

| input | reference | pier before |
| --- | --- | --- |
| `<![CDATA[x]]>` | html + paragraph | html + paragraph |
| `<![cdata[x]]>` | html + paragraph | **one paragraph** |
| `<![Cdata[x]]>` | html + paragraph | **one paragraph** |

The sibling branches were already correct (`<SCRIPT>` and `<div>` go through
`strings.ToLower`), so only this one constructor was strict. The fix uses the file's own
`hasPrefixFold`, which is the ASCII-only fold the gate needs and what `htmlBlockCloser`
already used for the same token.

`TestHTMLBlockCDATAOpenerIsCaseInsensitive` covers all four spellings; the lowercase
assertion fails with `internal/markdown/block_rest.go` stashed.

Test: `TestHTMLBlockCDATAOpenerIsCaseInsensitive`

### D822

**A hard break needs content after it, not just whitespace.**

Reference: marked 18.0.11 (the pinned renderer pi v1.8.0 packages with), its inline `br`
rule ends with `(?!\s*$)`:

```js
br: /^( {2,}|\\)\n(?!\s*$)/
```

So a trailing backslash or two trailing spaces only break the line when something other than
whitespace follows. Measured with the reference's configured lexer (`inlineTokens`):
`"a\\\n"`, `"a\\\n "`, `"a\\\n\n"`, `"a  \n"` and `"a  \n\n"` are all a single `text`
token, while `"a\\\nx"` is `["text","br","text"]`.

Pier checked neither guard. The backslash branch consumed `\` and `\n` unconditionally, and
the two-space branch tested only that two spaces preceded the newline, so a break at the end
of the input became a real `br` and the dropped characters vanished from the text run:

| input | reference | pier before |
| --- | --- | --- |
| `a\` + newline | one text | `text`,`br` |
| `a\` + newline + blank line | one text | `text`,`br`,`text` |
| `a` + two spaces + newline | one text | `text`,`br` |
| `a` + two spaces + newline + space | one text | `text`,`br`,`text` |
| `a\` + newline + `x` | `text`,`br`,`text` | `text`,`br`,`text` |

A `br` where the text still flows on is the visible cost: the renderer draws a line break
and the backslash is gone, so a message ending in a shell continuation or a Windows path
gains a blank line the reference does not draw.

`onlyWhitespaceFrom` uses the file's existing JS-whitespace predicate (`isWhitespaceRune`,
`jsnum.Whitespace`), matching `\s`. `TestInlineHardBreakNeedsFollowingContent` covers ten
end-of-input shapes and three content-following ones; ten assertions fail with
`internal/markdown/inline.go` stashed.

Test: `TestInlineHardBreakNeedsFollowingContent`

### D823

**The two Codex retry patterns fold ASCII case, not Unicode case.**

Reference: pi v1.8.0 (`867444aa`), `packages/ai/src/api/openai-codex-responses.ts:119` and
`:131`, both `/i`-flagged with no `/u`:

```js
/GoUsageLimitError|FreeUsageLimitError|Monthly usage limit reached|available balance|insufficient_quota|out of budget|quota exceeded|billing/i
/rate.?limit|overloaded|service.?unavailable|upstream.?connect|connection.?refused/i
```

This is D742's rule, and both patterns were written with Go `(?i)` after that pass — D742
fixed five sites and these two were missed. Sweeping U+0021–U+FFFF in the position of the `s`
in `insufficient_quota` and `service unavailable` found exactly one extra code point on each:
Go folds U+017F (long s) onto `s` and JavaScript's `/i` does not.

| input | reference | pier before |
| --- | --- | --- |
| `in\u017Fufficient_quota` | not terminal → **retried** | terminal → **retry suppressed** |
| `\u017Fervice unavailable` | not retryable | **retryable** |

The first row is the harmful direction: a usage-limit error the reference does not recognize
keeps its normal retry path, while pier stopped retrying. The second is the reverse. Both
patterns now spell their ASCII pairs out. `.?` is a literal optional dot, so the `.` needs no
class expansion, and the character-class caveat D742 records does not arise.

Verified exhaustively at the sweep position and on a 30-needle corpus (case variants,
hyphen/space/`XXX` separators, dotless i, long s at every `s`) against the real
`new RegExp(..., "i")` in node: **2 differences of 30 before, 0 after**.
`TestCodexRetryClassification` grew both assertions.

Test: `TestCodexRetryClassification`

### D824

**A session-search regex folds ASCII case, not Unicode case.**

Reference: pi v1.8.0 (`867444aa`),
`packages/coding-agent/src/modes/interactive/components/session-selector-search.ts:119`
compiles `re:` patterns with `new RegExp(pattern, "i")`. JavaScript's `i` flag without `/u`
folds ASCII only; Go's `(?i)` applies Unicode simple folding, which maps U+017F (LATIN SMALL
LETTER LONG S) onto `s` and back. D303 kept `regexp.Compile("(?i)" + pattern)` and recorded
the *syntax* difference (RE2 has no lookaround or backreferences) while claiming
case-insensitive matching "behaves the same". It does not:

| pattern | subject | reference | pier before |
| --- | --- | --- | --- |
| `re:resume` | `re\u017Fume` | no match | **match** |
| `re:resume` | `RE\u017FUME` | no match | **match** |
| `re:re\u017Fume` | `resume` | no match | **match** |

The visible cost is a search that lists sessions whose text merely contains a long s:
`resume` matched `reſume`, so the filtered list was wrong in the permissive direction, and a
pattern containing a long s matched plain ASCII text.

`foldASCIIOnly` rewrites the pattern the way D742's `compileOverflowPattern` and
`buildProviderErrorPattern` do: each ASCII letter becomes a `[sS]` pair and each character
class body goes through the now-exported `ai.ExpandASCIIFolding`, with escapes copied
verbatim and an unclosed class passed through so `regexp.Compile` still reports the syntax
error the reference reports. Non-ASCII literals keep Go's folding, which is correct: JS folds
`é`/`É` too (`/é/i.test("É")` is `true`), and it does *not* fold `ß`/`SS`.

Verified differentially against node's real `new RegExp(pattern, "i")`: 28 patterns × 37
subjects, **3 differences before the fix and the same 3 after** — `al\pha` and `[[:alpha:]]`
are D303's syntax difference, and the third (`é` matching `É`) is genuine parity, so the
translator introduced none.

Test: `TestSessionSearchRegexFoldsASCIIOnly`

### D825

**The Codex usage-limit code folds ASCII case, not Unicode case.**

Reference: pi v1.8.0 (`867444aa`), `packages/ai/src/api/openai-codex-responses.ts:1632`
tests the error code with
`/usage_limit_reached|usage_not_included|rate_limit_exceeded/i`. No `/u`, so it folds ASCII
only. pier used Go's `(?i)`, which folds U+017F (long s) onto `s`, and
`ParseCodexErrorResponse` uses the match to build the friendly message:

| code | reference | pier before |
| --- | --- | --- |
| `u\u017Fage_limit_reached` | raw message | **"You have hit your ChatGPT usage limit."** |
| `u\u017Fage_not_included` | raw message | **"You have hit your ChatGPT usage limit."** |

So an unrecognized error code was presented to the user as a usage limit. The third site of
the D742/D823 class, and the second in this file. The literals now spell their case pairs out;
sweeping U+0021–U+FFFF at the position of the first `s` gives `[U u]` on both sides.

Test: `TestCodexUsageLimitCodeFoldsASCIIOnly`

### D826

**A `.skillignore` / `.gitignore` rule folds ASCII case, like the pinned node-ignore.**

Reference: pi v1.8.0 (`867444aa`), `packages/coding-agent/src/core/skills.ts` matches paths
through the `ignore` npm package, whose `i` flag folds ASCII only. Measured from the pinned
package: `ignore().add("s").ignores("\u017F")` is `false` and
`ignore().add("[a-z]").ignores("\u017F")` is `false`.

Pier's `parseSkillIgnoreRule` has a comment about not folding the *pattern* (node-ignore
compares raw characters when deciding whether `-` opens a range) but then compiled with
Go's `(?i)` anyway, which folds U+017F:

| rule | path | reference | pier before |
| --- | --- | --- | --- |
| `s` | `\u017F` | not ignored | **ignored** |
| `S` | `\u017F` | not ignored | **ignored** |
| `[a-z]` | `\u017F` | not ignored | **ignored** |
| `[A-Z]` | `\u017F` | not ignored | **ignored** |

The compile now uses `ai.FoldASCIIOnly`, which both this and D824 share. Note the pattern
reaches `regexp` only after `globToRegexp`, and that translation emits RE2 inline flag groups
such as `(?s:.*/)?` for `**/`; `FoldASCIIOnly` copies a `(?…:` group verbatim, because
rewriting its `s` into a `[sS]` class broke globstar matching — caught by
`TestSkillsIgnoreDiscoveryMatchesUpstream`, whose golden fixture failed until the group was
skipped.

Test: `TestSkillIgnoreRulesFoldASCIIOnly`

### D827

**An `insufficient_scope` challenge folds ASCII case.**

Reference: pi v1.8.0 (`867444aa`), `packages/mcp/src/transports/streamable-http.ts`
`needsAuthorization`: `/(?:^|[\s,])error="?insufficient_scope"?/i`. No `/u`. pier's
`insufficientScope` used `(?i)`, so a 403 whose `www-authenticate` merely contained a long s
was read as a step-up authorization request:

| challenge | reference | pier before |
| --- | --- | --- |
| `error="in\u017Fufficient_scope"` | not a step-up | **step-up** |
| `error="insufficient_\u017Fcope"` | not a step-up | **step-up** |

`needsAuthorization` decides whether the MCP client starts the step-up OAuth flow, so an
unrelated 403 could launch it. Fourth site of the D742/D823 class.

Test: `TestInsufficientScopeFoldsASCIIOnly`

### D828

**Two LaTeX and color literals fold ASCII case.**

Reference: pi v1.8.0 (`867444aa`), both `/i` with no `/u`:

- `packages/tui/src/latex.ts:1404` `const conditionPrefix = /^(?:if|when|for|otherwise)\b/i`
- `packages/tui/src/colors.ts:95-98` `OKHSL_PATTERN = new RegExp(`^okhsl\\(…`, "i")`

pier compiled both with Go's `(?i)`, which folds U+017F onto `s`:

| input | reference | pier before |
| --- | --- | --- |
| `Otherwi\u017Fe` cases condition | not a condition word, so the " if " prefix is added | **treated as a condition** |
| `okh\u017Fl(250 60% 55%)` | invalid color | **parsed as an okhsl color** |

Fifth and sixth sites of the class. `oklch` and the hex/rgba patterns beside them have no `s`
in their literals, so pass 428's structural precondition clears them.

Tests: `TestLatexCasesConditionFoldsASCIIOnly`, `TestParseOkhslFoldsASCIIOnly`

### D829

**An aborted autocomplete walk stops reading fd's output at once.**

Reference: pi v1.8.0 (`867444aa`), `packages/tui/src/autocomplete.ts` spawns fd with a
`signal`, kills the child on abort and resolves `[]` from the `close` handler.
`walkDirectoryWithFd` used `exec.CommandContext(ctx, ...)` with a `strings.Builder` as
Stdout. That deadline reaches only the **direct** child, and a Writer makes `Run` return only
once the stdout pipe reaches EOF, so any process still holding the write end kept the walk
alive. Measured with a stub on the fd path:

| stub | budget | before | after |
| --- | --- | --- | --- |
| `sleep 5` as the direct child | 200 ms | **5.00 s** | 0.20 s |
| child exits at once, leaves `( sleep 5; echo late ) &` | 250 ms | **3.01 s** | 0.01 s |

This is the trap D731 records for the tmux probe and D733 for the shell lookup, on the
**per-keystroke** autocomplete path: `editor.go` cancels `autocompleteCancel` on the next
keystroke, but the goroutine stayed blocked in `Run` and could not observe the result anyway.

Two fixes were tried and rejected before this one:

- `WaitDelay` set from inside a `Cancel` wrapper (the `resolveconfigvalue.go` pattern) does
  nothing here, because fd usually exits **before** the context is done: `watchCtx` then hands
  off with no timer and never calls `Cancel`. Probed: still 5.01 s.
- `WaitDelay` set up front does stop the stall (10 ms) but bounds **every** run, so a normal
  fd invocation races the timer for its own output. `TestAutocompleteFDQueryTreatsMetacharactersLiterally`
  went intermittently red against the real binary. Reverted.

The fix holds the read end with `StdoutPipe`, so an aborted walk closes it, which ends both
the copy and `Wait`; an un-aborted walk still collects the whole listing. The first attempt
abandoned the `Wait` goroutine and leaked 4 goroutines into `internal/leakcheck` under
`-count=2`, which is why both goroutines are joined on both paths. `./tui` dropped from 7.2 s
to 4.4 s once nothing leaked.

Test: `TestAutocompleteFDStopsWhenTheContextIsCancelled`,
`TestAutocompleteFDStopsWhenOnlyADescendantHoldsThePipe`

### D830

**A base64 payload decodes the low byte of each UTF-16 code unit, like `Buffer.from`.**

Reference: pi v1.8.0 (`867444aa`), `packages/tui/src/terminal-image.ts:607,628,671,693` read
every image dimension through `Buffer.from(base64Data, "base64")`. Node writes each **UTF-16
code unit's low 8 bits** into the base64 buffer, then applies the usual alphabet: a valid
character contributes, `=` stops the decode, anything else is skipped. So a non-ASCII code
unit is not simply "outside the alphabet":

| code unit | low byte | reference | pier before |
| --- | --- | --- | --- |
| `Ā` U+0100 | `0x00` | skipped, contributes nothing | skipped |
| `Ľ` U+013D | `0x3D` = `=` | **stops the decode** | skipped |
| `😀` U+1F600 | `0x00` | skipped | **skipped** |

The `Ľ` row is the defect: `decodeBase64` walked runes and skipped every non-ASCII one, so a
payload carrying a code unit with low byte `0x3D` decoded past the point the reference stops
at, and reported dimensions read from truncated or shifted bytes.

Verified over the whole BMP in node: predicting "low byte is `=` → stop, low byte is in the
alphabet → contributes, else skip" matched `Buffer.from` on **47,088 characters with 0
mismatches** (`-` and `_` accepted as base64url aliases, as the existing test already pins).
The fix encodes with `utf16.Encode` and takes `byte(unit & 0xFF)`.

`TestImageDimensionsDecodeLikeBufferFrom` gained a `Ľ`-padded PNG (must be refused) and a
`Ā`-inserted PNG (must still measure 1x1).

A 3,000-case randomized differential against node's real `Buffer.from` is **0 diffs on the
2,336 cases without a lone surrogate**. The other 230 all contain a lone `\ud83d`/`\ude00`,
which a Go string cannot represent (D253), so they are not a difference.

Test: `TestImageDimensionsDecodeLikeBufferFrom`

### D831

**An exported link's URL is trimmed before its controls are stripped.**

Reference: pi v1.8.0 (`867444aa`),
`packages/coding-agent/src/core/export-html/ansi-to-html.ts:256`:

```js
const url = hyperlink[1].trim().replace(/[\x00-\x1f\x7f]/g, "");
```

Trim runs **first**, so a control byte before spaces is not removed before the trim sees it.
pier ran the strip first and trimmed afterwards, which is a different function in both
directions:

| OSC 8 URL | reference | pier before |
| --- | --- | --- |
| `\x01  https://x` | trim keeps it whole, strip leaves `" https://x"`, scheme fails → **no link** | strip → `"  https://x"`, trim → **live link** |
| `\uFEFFhttps://x` | JS `trim` removes U+FEFF → **link** | `isSpaceRune` keeps it → **no link** |

The first row is the unsafe direction: the export emitted an `<a href>` the reference leaves as
plain text, on a URL the model produced. The second is the reverse and merely loses a link.

The trim is now `ai.JSTrim` so U+FEFF is removed as JavaScript's `trim` removes it. The
The existing test for this **encoded the bug**: it asserted that
`"\x01  https://…"` yields a link, which the compiled reference does not. It is replaced by
`TestAnsiToHTMLTrimsURLBeforeStrippingControls`, which covers both directions plus the shapes
that were already right.

Verified against the compiled module
(`packages/coding-agent/dist/core/export-html/ansi-to-html.js`) with a 70-case corpus over
control bytes, U+FEFF, U+0085, NBSP, ideographic space, U+2028, DEL, quote-breaking URLs and
`javascript:`/`vbscript:`-lookalikes: **6 diffs before, 0 after**.

Test: `TestAnsiToHTMLTrimsURLBeforeStrippingControls`

### D832

**A CJK grapheme is its own wrap token**

`utils.ts splitIntoTokensWithAnsi` flushes a CJK grapheme as its own token
(`if (!ascii && !segmentIsSpace && cjkBreakRegex.test(segment))`), so CJK prose
packs per character while an ASCII word stays whole, while
`internal/markdown/layout.go` kept the whole space-separated run as one word.
A table cell holding `う 漢字` at width 5 renders `う 漢` / `字` upstream and
`う` / `漢字` here, and the cell grows rows the reference does not.

`cjkBreakRegex` tests `Script_Extensions` for Han, Hiragana, Katakana, Hangul and
Bopomofo, which includes CJK punctuation such as U+3001, so `isCJKBreakRune`
covers `isCJKScriptRune` and `isCJKPunctuationScriptRune`. Both the styled and
the escape-free path now pack that way, and `wrapPlain` was rewritten to do it.

Verified against the compiled `packages/tui/dist/utils.js` `wrapTextWithAnsi`
over 6,000 randomized cases (mixed ASCII, CJK, Hangul, Bopomofo, emoji,
punctuation) at widths 1-20: **569 diffs before, 0 after**. Rendering 360
generated tables at widths 8-140 through the compiled `dist/components/markdown.js`:
**67 diffs before, 0 after** except 13 tables where the reference itself emits
ragged borders (a 1-wide CJK column makes it print a line with no right border
and a bare `│`); pier keeps those well formed on purpose.

Test: `TestWrapStyledBreaksCJKRunsPerGrapheme`

### D833

**A rule whose required literal run is absent can not match**

`utils.ts`/`core.js` has no such test, so this is a port-side fast path, not a
parity difference: it rejects only positions where the reference's own walk could
not have matched either. `internal/highlight/multi.go` `decideAt` settles a
position with the exact walk and falls back to the anchored submatcher regexp
when the walk cannot decide. Markdown's reference-link rule
`\[.+?\]\[.*?\]` needs a `]]`, which ordinary prose does not contain, so its
`.+?` spent the 512-step `exactBudget` and then the regexp scanned the whole
remaining text. With one such candidate per `[`, highlighting was quadratic in
the paragraph length: a 550 KB prose paragraph took **1 m 11 s** where the
reference took 2.45 s, and 137 KB took 4.2 s against its 183 ms.

`exactProgram` now keeps the longest run of ASCII literal bytes that every match
must contain, and a position is rejected in one scan when that run does not occur
at or after it. Only a mandatory element contributes: an optional `@?`, a
starred element, a folded literal (whose runes `Simplify` upper-cases while it
matches either case) and a character class all contribute nothing, and runs are
never joined across elements, because `0[bB]` would otherwise claim `0B` is
required.

The scan is memoised per rule and per text in `jsWorkspace`, because the
highlighter re-enters the matcher once per token with the same string.

### D834

**A consumed line-start answer is not searched for again**

`execDispatch` re-found the next line start from the current search position on
every round, and each highlight re-enters the matcher once per token. A single
line with no terminator has no line start after position 0, so every call
rescanned the whole tail: on the same prose that was 17.6 s at 550 KB with D833
in place. The answer is now carried across the rounds of one call and across the
per-token re-entry in `jsWorkspace.lineStartFrom`.

Verified against the compiled `pi/node_modules/highlight.js` (10.7.3) by
differential over 42 real repository files in 15 languages, 82
resume-shaped cases and 400 randomized cases: **0 diffs**. Prose timing at
550 KB: **71 s before, 61 ms after**, against the reference's 2.45 s.

Test: `TestMarkdownProseScansStayLinear`

### D835

**An SGR mouse button is read through JavaScript's ToInt32**

`tui-alt-screen.ts:988-1000` parses the button with `Number.parseInt` and tests
its bits with `& 64`, `& 3` and `& 8`. A JavaScript `&` converts its operand with
ToInt32: the value is taken modulo 2^32 and read as a signed integer. The port
parsed with `strconv.Atoi` and tested the bits on the full 64-bit int, which
keeps bits ToInt32 drops, and for a value above 2^53 the float64 that
`Number.parseInt` returns has already lost the low bits ToInt32 would keep.

`\x1b[<4611686018427387968;5;5M` is 2^62+64. JavaScript's ToInt32 is 0, so
`& 64` is 0 and the report is a mouse press; the port read `& 64 == 64` and
`& 3 == 0`, so it scrolled the viewport a notch up. `2^62+65` scrolled down.
The legacy `\x1b[M` report is immune: its button is one byte minus 32 and cannot
exceed the int32 range.

`sgrButton` now reproduces ToInt32 exactly (parse as float64, wrap modulo
2^32, sign). Verified against the reference over 320 buttons: every value
0-199, and every value within ±8 of 2^20, 2^31, 2^32, 2^40, 2^52, 2^62 and
2^63-1: **0 diffs** in the wheel decision, its direction and the stored button.

Test: `TestWheelEventTruncatesButtonToInt32`

### D836

**A pi-messages SSE payload is trimmed like JavaScript**

`pi-messages.ts:305` trims the joined `data` with `String.prototype.trim` before
`JSON.parse`. `ai/pi_messages.go` used `strings.TrimSpace`, whose set differs
from JavaScript's on exactly two code points and in opposite directions: it
keeps U+FEFF, which JavaScript strips, and strips U+0085, which JavaScript
keeps. Both divergences were live on the wire:

- `data: \uFEFF{"type":"start"}` failed with `invalid character '\ufeff'`, so a
  BOM before the payload aborted the stream where the reference parses it, and a
  BOM-only block errored where the reference yields no event.
- `data: \u0085` and `data: {"type":"start"}\u0085` were accepted, so a NEL the
  reference rejects with a JSON error silently produced an event or an empty
  block.

The trim now goes through `ai.JSTrim`. Verified against the compiled reference
`pi/packages/ai/dist/utils/sse.js` `SseDecoder` plus its `data.trim()` over 16
SSE cases (BOM and NEL before, after and alone, NBSP, vertical tab, CRLF split
mid-sequence, a chunk boundary inside `data:`, multi-line data, `[DONE]`):
**7 diffs before, 0 after**.

The block-level `strings.TrimSpace` guards in `readPiMessagesEvents` are
pier-only structure, not this rule: the reference's `SseDecoder.flush` already
drops a block with no data, and the guarded cases match the reference.

Test: `TestParsePiMessagesEventTrimsLikeJavaScript`

### D837

**Any numeric spelling a JavaScript number admits loads as a catalog limit**

Reference: pi v1.8.0 (`867444aa`), `packages/ai/src/types.ts:904` declares
`contextWindow: number`. `Model` stores that limit and nine others as `int64`,
and the standard decoder rejects any text an int64 cannot read, failing the
whole model entry. `saturateModelNumbers` exists so a value JavaScript can hold
still loads; its condition tested `math.IsInf(x, 1) || number.IsInt() &&
!fitsInt64(number)`, which missed three shapes:

- a **fraction** outside the range (`-9223372036854775808.5`): it is not an
  integer, so `IsInt` was false and nothing was clamped, yet JavaScript stores
  the value and `jsnum.ToInt64` clamps it to MinInt64;
- a **negative infinity** (`-1e400`): only the positive sign was tested;
- an **integral value written with an exponent or a decimal point** (`1e18`,
  `-0.0`): in range, so `fitsInt64` passed, but the int64 decoder still refuses
  the spelling.

Each failed the whole `Model` decode with `cannot unmarshal number ... of type
int64`, so a catalog holding one such limit was unloadable where the reference
loads it. `saturateModelNumbers` now parses with a 200-bit mantissa
(`big.Float.SetString`'s default 64-bit mantissa rounds
`-9223372036854775808.5` to exactly MinInt64 and hides the fraction) and
rewrites the text when it is infinite, carries a `.` or an exponent, or does not
fit int64.

Verified over 29 spellings (integers, `MinInt64`/`MaxInt64` and their
neighbours, fractions, exponents, signed zero, `1e±300`, `1e±400`, `1e-400`):
**0 failures**. Comparing the decoded values against JavaScript's
float64-then-clamp over the same set gave **1 diff**, `9007199254740993`, where
the port keeps the exact int64 and a float64 rounds to `...992` — that is D313's
documented precision behaviour and is untouched here, because only text the
int64 decoder rejects is rewritten.

Test: `TestModelToleratesOversizedCatalogLimits`

### D838

**A base MIME type is trimmed like JavaScript before it is matched**

`packages/coding-agent/src/utils/image-process.ts:30` computes
`mimeType.split(";")[0]?.trim().toLowerCase()`. `coding/fileprocessor.go` used
`strings.TrimSpace`, whose set differs from `String.prototype.trim` on exactly
two code points, in opposite directions: it keeps U+FEFF, which JavaScript
strips, and strips U+0085, which JavaScript keeps.

The BOM direction is reachable and destructive. `toolresultimages.go` and
`tools_fs.go` pass a MIME type through to `ProcessImage` unchanged, so a tool
result or read result carrying `\uFEFFimage/png` reached `baseMimeType`, matched
no supported type, and the image was omitted with
`[Image omitted: could not be converted to a supported inline image format.]`
where the reference inlines it at full quality. A 4x4 PNG reproduced this:
`ProcessImage(data, "\uFEFFimage/png", nil)` returned `OK=false` before the fix
and `OK=true` with `image/png` after.

The NEL direction went the other way: `image/png\u0085` was accepted here as
`image/png` and is rejected upstream, because JavaScript keeps the NEL inside the
string.

`baseMimeType` now uses `ai.JSTrim` and `ai.JSLower`. Verified against the
reference's own `split(";")[0].trim().toLowerCase()` plus its
`normalizeSupportedImageMimeType` switch over 384 cases (eight MIME bases times
leading/trailing U+FEFF, U+0085, NBSP, vertical tab, U+001C, space, and four
parameter tails): **0 diffs**. `ai.JSLower` was also checked against
`toLowerCase()` on the cases where Go's `strings.ToLower` differs (Turkish
dotted capital I, capital sharp s, final sigma, titlecase digraph): all match.

Test: `TestBaseMimeTypeTrimsLikeJavaScript`

### D839

**An OAuth response body is decoded like `JSON.parse`, so an out-of-range number cannot discard it**

`encoding/json` rejects an entire document that holds a JSON number outside
float64 range (`{"expires_in":1e400}`), while JavaScript's `JSON.parse` returns
`Infinity`/`-Infinity` for that member and the reference rejects it only where it
reads it (`Number.isFinite`, `auth/oauth/xai.ts:41-48`). The OAuth form helpers
silently substituted `{}` on any unmarshal error, so a member the port never
reads could discard a response:

- `oauthPostForm` reported `unexpected` ("invalid JSON") for a token response
  carrying `x_quota: 1e400`, throwing away the access and refresh token the
  server had just issued. Reproduced against a stub server: with the extra member
  the post failed and `xaiCredentialsFromTokenResponse` never ran; without it the
  credential was built.
- `metaDo` had the same shape, so the Meta flow, which reads `access_token`
  (`auth/oauth/meta.ts:112`), lost a live token the same way.

Both now fall back to `parseJavaScriptRecord`, which decodes through the ordered
`JSON.parse` reader the tool-argument port already had: a member past float64
range becomes the ±`Infinity` JavaScript would produce, so every reader's own
finiteness check reports the field instead of the document. `oauthPositiveNumber`
gained the reference's `Number.isFinite` guard, which that value now needs. A
genuinely malformed document (an unterminated object, trailing data, a bare
array or scalar) is still rejected, and a finite value is unchanged.

Verified against `JSON.parse` over 26 documents: the accept/reject split is
identical (18 objects accepted, 8 rejected: array, null, string, number,
truncated object, trailing data, `tru`, trailing comma), and every accepted
member decodes to the same value, including `1e308`, `-0`, `1e-400`,
`9007199254740993` and a duplicated key.

Test: `TestOAuthResponseToleratesOutOfRangeNumbers`

### D840

**An OAuth response body is decoded like `JSON.parse` in every remaining caller, not just the two D839 fixed**

D839 found that `encoding/json` rejects a whole document holding a JSON number
outside float64 range, while `JSON.parse` keeps `Infinity` and the reference
rejects only the member it reads. It fixed `oauthPostForm` and `metaDo`. A sweep
for the same shape found four more, each of which discarded a live credential or
catalogue over a member it never reads:

| caller | document | failure before |
|---|---|---|
| `ExchangeOpenRouterAuthorizationCode` (`ai/oauthopenrouter.go`) | key exchange | `OpenRouter OAuth returned invalid JSON`, key discarded (`auth/oauth/openrouter.ts:81-86`) |
| `LoadRadiusGatewayConfig` (`ai/radiusconfig.go`) | gateway catalogue | `Invalid Radius config from …` (`providers/radius-config.ts:184`) |
| `GetRadiusCredentialConfig` (`ai/radiusconfig.go`) | the same catalogue, from a stored credential's `Extra` | config dropped silently |
| `LoadRadiusOAuthDiscovery` (`ai/oauthradius.go`) | discovery document | `Invalid Radius OAuth config from …` (`auth/oauth/radius.ts:54`) |

Each now falls back to `parseJavaScriptRecord` when `encoding/json` refuses the
document, so the member becomes the ±`Infinity` JavaScript would produce and the
reader ignores it exactly as the reference does; a document that is not one JSON
object is still rejected with the same message.

Two things were *not* changed, because the reference does not reject them either:
`radiusGatewayModelFromMap` keeps a model whose `contextWindow` is `Infinity` and
`jsnum.ToInt64` saturates it to MaxInt64 (D332), and a typed stream event ignores
unknown members entirely, so the SSE decoders never had this problem.

Verified per caller with a stub server, each half falsifying independently (the
regression assertions reproduce `OpenRouter OAuth returned invalid JSON`,
`Invalid Radius config from …`, `stored config = <nil>` and
`Invalid Radius OAuth config from …` against the unfixed tree); `./ai` green.

Tests: `TestOpenRouterExchangeToleratesOutOfRangeNumbers`,
`TestLoadRadiusGatewayConfig`, `TestRadiusOAuthDiscoveryAndToken`

### D841

**A device-flow number is read as a finite positive value, so an out-of-range JSON number cannot become an interval or a lifetime**

`auth/oauth/meta.ts:58-60`, `xai.ts:41-43,113,124,136` and
`kimi-coding.ts:92,96,112` gate every `interval`/`expires_in` on
`typeof value === "number" && Number.isFinite(value) && value > 0`. The port
tested only the `> 0` half.

That was invisible until D839/D840, which made an out-of-range JSON number latch
to `±Infinity` in every OAuth body instead of failing the document. `Infinity > 0`
is true, so the gates then admitted it:

- Meta: `interval: 1e400` reached `AuthEvent.IntervalSeconds` as `+Inf`;
- xAI: `interval: 1e400` reached the poller the same way;
- every `expires_in: 1e400` became `jsnum.ToInt(+Inf) = MaxInt64`.

An infinite interval is not cosmetic: `PollOAuthDeviceCodeFlow` sleeps for
`min(remaining, interval)` scaled from it, and `deviceCodeIntervalDurationFromSeconds`
turns it into the maximum timer, so the loop polls with no wait at all. Probed the
poller with `interval = +Inf` and a cancelled context: three polls back to back
with no sleep.

`oauthFinitePositive` now carries the whole reference predicate and the six gates
that mirror a `positiveNumber` call site use it. Verified against the reference's
own `positiveNumber` over 12 raw values (`1e400`, `-1e400`, `5`, `0`, `-1`,
`1e-400`, `600`, `0.5`, `1e308`, `null`, `"5"`, `true`): **0 diffs**, so a
finite value is read exactly as before and an infinite one is now ignored.

Two gates deliberately keep their looser check, because their reference does:
`auth/oauth/github-copilot.ts:243,336` and `auth/oauth/radius.ts:212,225` test
`typeof value === "number"` only, so an out-of-range value stays accepted there
exactly as upstream accepts it.

Test: `TestMetaDeviceAuthorizationRejectsInfiniteNumbers`

### D842

**A Swift string component scores 1 for relevance, not 0**

`highlight.js` `languages/swift.js:502-523` defines `ESCAPED_CHARACTER`,
`ESCAPED_NEWLINE` and `INTERPOLATION` as plain object literals with **no**
`relevance` key, so `core.js` `compileRelevance` gives each the default 1. Every
other shared submode in that grammar is explicit about its score.

`internal/highlight/lang_swift.go` wrapped all three in `Zero()`, which compiles
`relevance` to 0 instead of leaving it unset. Every Swift string holding an
escape therefore scored one less than the reference:

| Swift source | reference | pier (before) |
|---|---|---|
| `let s = "a \0 b"` | 3 | 2 |
| `let s = "a \\0 b"` | 3 | 2 |
| `let s = "a \t b"` | 3 | 2 |
| `let s = "a \(b) c"` | 3 | 3 (INTERPOLATION was already right) |

The rendered HTML was identical in every case; only the score was low, so Swift
lost auto-detection ties it should win against the surrounding prose.

The three builders now return a plain `&Mode` with no relevance set, and
`compileMode`'s existing `else cmode.relevance = 1` supplies the default.
Verified against the reference's own `highlight()` over nine inputs (plain
string, `\0`, `\\0`, `\t`, interpolation, an escaped newline, `\\n`, a
multiline string and a raw-delimited `#"a \#" b"#`): **0 diffs** on both
`relevance` and rendered HTML.

Test: `TestSwiftStringComponentRelevance`

### D843

**auth.json is decoded like `JSON.parse`, so one provider's out-of-range number cannot discard every credential**

`auth-storage.ts:213` reads the file with `JSON.parse`, which turns a number
outside float64 range (`1e400`) into `Infinity` and keeps the document. The
validator at `:226-253` then rejects **only** a provider whose own fields are
invalid, and a stray extra field is not one of them.

`ReadOnlyAuthStorage.load` decoded with `encoding/json`, which rejects the whole
document with `json: cannot unmarshal number 1e400`. One provider carrying an
unrelated out-of-range number therefore made **every** stored credential
unreadable:

```json
{"p":{"type":"api_key","key":"sk-live","quota":1e400},
 "q":{"type":"api_key","key":"sk-other","env":{"A":"b"}}}
```

The reference reads both keys; pier returned `Failed to read auth.json: json:
cannot unmarshal number 1e400 into Go struct field .p.quota of type float64` and
an empty store, so a live API key was lost because a different provider's record
held a number no reader looks at.

`load` now decodes through the existing ordered `JSON.parse` reader
(`ai.ParseJavaScriptRecord`, the same fallback D839/D840 use) and keeps the two
distinct errors: malformed JSON still reports `Failed to read auth.json:`, while
valid JSON that is not an object still reports `Invalid auth.json: expected an
object`. The `encoding/json` re-encode of each credential now drops non-finite
numbers first, because `encoding/json` cannot marshal `±Infinity` while
`JSON.parse` admits it; every field `ai.Credential` actually reads is already
finite-checked by the validator, so nothing kept is lost.

The read-write path (`parseAuthStorageData`) already handled this: it gates on
`json.Valid`, which accepts `1e400`, and decodes per provider. Verified both
providers and both keys survive there.

Test: `TestAuthStorageToleratesOutOfRangeNumbers`

### D844

**settings.json is decoded like `JSON.parse`, so one unknown out-of-range number cannot discard every setting**

`settings-manager.ts:382` reads settings.json with `JSON.parse`, so a number
outside float64 range becomes `Infinity` and the document is kept. The typed
migration then reads the members it knows and ignores the rest, including a key
from a newer version.

`loadFromStorageWithRejects` decoded the whole document with `encoding/json`,
which rejects it with `json: cannot unmarshal number 1e400`. A single unknown
member therefore discarded **every** real setting:

```json
{"theme":"dark","futureKey":1e400}
```

The reference reads `theme: "dark"` and ignores `futureKey`. Pier returned
`&Settings{}` plus a load error, so the theme, model, queue mode and every other
preference silently reverted to defaults because an unrecognised key held a
number no reader looks at.

A second failure sat behind the first. `migrateSettingsRawWithRejects` re-encodes
the raw map through `ai.MarshalJSON` to reach the typed struct, and
`encoding/json` cannot marshal `±Infinity`, so even after parsing it returned an
empty `&Settings{}`. Both now drop non-finite numbers (`stripNonFiniteNumbers`,
the helper D843 introduced) before the typed decode, and the distinct errors are
kept: malformed JSON still reports the decoder's text, valid non-object reports
`Invalid settings: expected an object`.

`coding/mcpconfig.go` already handled this: `readJSONObjectOrdered` sets
`UseNumber()`, which keeps a number as raw text, so an out-of-range number there
never reaches a float64.

Test: `TestSettingsToleratesOutOfRangeNumbers`

### D845

**A session line is decoded like `JSON.parse`, so an out-of-range number cannot drop the entry**

`session-manager.ts:619` `parseSessionEntryLine` keeps any line `JSON.parse`
accepts, and `JSON.parse` turns a number outside float64 range into `Infinity`.
The reference reads `tokensBefore` and usage totals as plain JavaScript numbers,
so it never rejects an entry over one.

Pier decoded each JSONL line into typed fields (`tokensBefore int64`,
`Usage *ai.Usage`), so a line holding `1e400` failed with `json: cannot unmarshal
JSON number 1e400 into Go int64` and was **dropped from the loaded session**:

```json
{"type":"compaction","id":"a","tokensBefore":1e400,"summary":"keep me"}
```

The reference keeps that entry, including its `summary`. Pier lost the whole
compaction record, so a resumed session silently missed its summary.

`decodeSessionLine` now retries a failed decode with every non-finite number
saturated to the int64 bound it exceeds (`MaxInt64` for `+Infinity`, `MinInt64`
for `-Infinity`), matching the port's positive-total rule (D368). The retry only
runs for a line that already failed, so the measured hot path is untouched:
`BenchmarkOpenSessionLazy` at history=5000 was 23.8–24.2 ms with the change and
24.0–24.1 ms without, three runs each.

The retained raw line keeps the original `1e400` spelling, because saturation
feeds only the typed decode. That matters for round-tripping: a re-export writes
back the bytes the reference would have kept, and `setRawJSONMember` on such a
line was probed to return `{"...","tokensBefore":1e400,"summary":"x"}`, so editing
one member preserves the unknown-range value in another.

Test: `TestSessionEntryToleratesOutOfRangeNumber`

### D846

**A setup cancelled by the request context stops the stream as `aborted`, not `error`**

`api/lazy.ts:83-84` picks the reason before it builds the message:
`const reason = signal?.aborted ? "aborted" : "error"`, then passes it to
`createSetupErrorMessage(model, error, startedAt, reason)`, which writes it to
`stopReason` and to the event's `reason`.

Pier's `lazyStream` overwrote only `ErrorMessage` and always pushed
`Reason: StopError`, so a cancel that landed during auth resolution reported an
**error**. The transcript branches on that field
(`assistant-message.ts:251` against `runEndNotice`): the reference renders
`Operation aborted`, pier rendered `Error: Request was aborted`. The auto-retry
path also keys on `stopReason === "error"` (`agent-session.ts:2105`, pier's
`agent_session_retry.go:193`), so a cancelled setup was retryable as if it were a
provider failure.

`createSetupErrorMessage` now takes the stop reason and `lazyStream` derives it
the reference's way. A setup failure unrelated to the context still reports
`StopError` with the provider's own text, verified both branches directly:
`plain: reason="error" err=provider exploded`, `cancel: reason="aborted"
err=Request was aborted`.

This row also corrects D256, whose parenthetical claimed
`createSetupErrorMessage` "hardcodes `stopReason: \"error\"`". That was false
against the pin and is what let the bug look deliberate. D256's cited test
asserted `StopError`, so it pinned the divergence instead of catching it.

Test: `TestModelsStreamSetupFailureOnCancelReportsAbort`

### D847

**An MCP server URL whose host has a `0o` prefix is a domain name, not an octal address**

WHATWG's `parse_ipv4_number` accepts exactly three bases: decimal, `0x` hex, and
octal written with a bare leading zero. There is **no** `0o` form. So
`new URL("https://0o10/")` keeps `0o10` as a domain name, and
`new URL("https://0o10.0.0.1/")` throws for the same reason.

`parseIPv4Part` accepted a `0o`/`0O` prefix as octal, so `0o10` parsed as the
number 8 and `normalizeURLHost` returned the bogus address `0.0.0.8`:

| host | reference | pier (before) |
|---|---|---|
| `0o10` | `0o10` | `0.0.0.8` |
| `0O10` | `0o10` | `0.0.0.8` |
| `1.0o10` | `1.0o10` | `1.0.0.8` |

`canonicalMcpServerURL` feeds `options.ServerURL` (`provider.go:215`), the key
for the stored MCP OAuth credential, so a server named this way was filed under a
different host than the reference files it under. Colliding with a real
`0.0.0.8` server would also hand it another server's tokens.

The prefix case is removed. Verified against Node's own `URL` over 43 hosts that
parse: legacy decimal (`2130706433`), hex (`0x7f.0.0.1`, `0x7f000001`), octal
with a leading zero (`0177.0.0.1`, `010`), the `0x`/`0o`/`0b`-prefixed
non-numbers, trailing-dot and short forms (`127.1`, `127.0.1`), IDNA hosts
(`é.example.test`, `例子.测试`, `faß.de`) and mixed-case: **0 diffs**. The hosts
where `new URL` throws are unaffected, because `canonicalMcpServerURL` already
returns an unparsable value unchanged.

Test: `TestCanonicalMcpServerURLMatchesNewURL`

### D848

**A default port is recognized by value, so `:0443` on https is the same server as `:443`**

WHATWG parses a port's digits before comparing it to the scheme default, so
`new URL("https://e.test:0443/").href` is `https://e.test/`. Go's `url.Parse`
keeps the text, so `Port()` returns `"0443"`, which never equals `"443"`.

`canonicalMcpServerURL` and `whatwgSerialize` both compared the port **string**
against the default, so a zero-padded default port survived into the stored MCP
OAuth credential key:

| server | reference (`String(new URL(...))`) | pier (before) |
|---|---|---|
| `https://e.test:443/mcp` | `https://e.test/mcp` | `https://e.test/mcp` |
| `https://e.test:0443/mcp` | `https://e.test/mcp` | `https://e.test:0443/mcp` |
| `http://e.test:080/mcp` | `http://e.test/mcp` | `http://e.test:080/mcp` |

The two spellings are one server to the reference and were two to pier, so a
server written with a padded port kept separate tokens from the same server
written without one.

Both sites now share `isDefaultPort`, which compares the parsed number. Verified
against Node's own `URL` over 23 URLs covering `http`/`https`/`ws`/`wss`/`ftp`
defaults, non-default ports, a trailing empty port (`https://e.test:/`), a
non-special scheme (`custom://e.test:99/`), upper-case scheme and host, and the
query/fragment forms: **0 diffs** after the fix.

The one remaining difference in that set, an EMPTY fragment (`https://e.test/#`
kept by the reference, dropped by pier), is not fixable and is not this row's
concern: Go's `url.URL` cannot distinguish `#` from no fragment at all, since
`Fragment` is `""` in both cases and only `ForceQuery` exists for the query half.
It also fails closed, the same accepted strictness gap D-row 13209 records for
`WebURL`.

Test: `TestCanonicalMcpServerURLMatchesNewURL`

### D849

**A numeric brace range too large to expand is tested numerically, so the whole range matches**

`minimatch 11.0.9` does not expand a brace sequence with at least `RANGE_MIN`
(`100`) values. `#expandBraces` (`index.js:1691-1711`) rewrites such a range into
marked text and `new Matcher(..., { rangeMark })` tests it numerically, so
`{1..200000}` matches every value in the range without materialising it.

Pier expanded every sequence and stopped at `globBraceExpansionMax` (100,000),
so the tail of a large range was silently unreachable:

| pattern | value | reference | pier (before) |
|---|---|---|---|
| `{1..200000}` | `99999` | true | true |
| `{1..200000}` | `100000` | true | true |
| `{1..200000}` | `100001` | true | **false** |
| `{1..200000}` | `150000` | true | **false** |
| `{1..200000}` | `200000` | true | **false** |

A model-scope pattern or a file glob written this way matched a prefix of itself
and nothing beyond, with no error.

`matchGlobBody` now falls back to `matchDeferredBraceRanges` when expansion did
not match: a pattern segment holding exactly one numeric sequence whose
`braceSequenceCount` exceeds the cap is matched by splitting the value into
prefix, number and suffix, requiring the produced spelling to equal the input
(so a padded `{001..100000}` still rejects `5`) and checking the value lies on
the sequence's step lattice. Ranges within the cap keep the expansion's exact
answer, so no existing behaviour moves.

Verified against `minimatch` over **1,408 pairs**: the 1,189-pair corpus from
pass 482 plus the three large-range patterns crossed with 34 values including
`150000` and `-50000` — **0 diffs**. A descending `{200000..1}` and a negative
`{-100000..100000}` match too.

Test: `TestMatchGlobLargeBraceRangeBeyondTheExpansionCap`

### D850

**A POSIX class is a Unicode property set, and the cased classes follow `nocase`**

`@isaacs/nonrecursive-glob-match 1.1.0` `parse-class.js` expands each POSIX class
through its own table: `[:alpha:]` is `\p{L}\p{Nl}`, `[:alnum:]` is
`\p{L}\p{Nl}\p{Nd}`, `[:word:]` adds `\p{Pc}`, and `[:upper:]`/`[:lower:]` are
`\p{Lu}`/`\p{Ll}` compiled with the caller's `nocase` flag (`parse-class.js`
returns `new RegExp(comb, nocase ? "iu" : "u")`).

Pier's `posixClassMatches` used `unicode.IsLetter`, which is `L` only, so a
Roman numeral (category `Nl`) was not a letter; and it always accepted either
case for `upper`/`lower`, on the assumption that folding had already happened —
which is true for literal characters but not for a POSIX class, because the
class is tested against the already-folded character and cannot tell.

| pattern | value | nocase | reference | pier (before) |
|---|---|---|---|---|
| `[[:alpha:]]` | U+2160 Ⅰ (Nl) | off | true | **false** |
| `[[:alnum:]]` | U+2160 | off | true | **false** |
| `[[:word:]]` | U+2160 | off | true | **false** |
| `[[:upper:]]` | `a` | off | false | **true** |
| `[[:lower:]]` | `A` | off | false | **true** |
| `[![:alpha:]]` | U+2160 | off | false | **true** |

A negated class owning a Roman numeral inverted wrongly, so a pattern meant to
exclude letters accepted one.

`alpha`, `alnum` and `word` now include `unicode.Nl`; `upper` and `lower` fold
only when `nocase` is set, and under `nocase` they still require a cased letter,
so a Han character or a digit matches neither. `nocase` is threaded through
`matchSegmentHere` to `matchClass` to `posixClassMatches`, and through
`matchGlobExt` into `globExtSim` for a class inside an extglob.

Verified against `minimatch` over **2,408 pairs**: 22 patterns (POSIX classes,
negated variants, classes inside `@()`/`!()`/`*()`, plus the earlier literal,
globstar, brace and extglob corpus) crossed with 27 values spanning `L`, `Nl`,
`Nd`, `Pc`, `Zs`, `Cc`, `P`, `S` and `Mn`, in both `nocase` settings — **0
diffs**.

Test: `TestMatchGlobPosixClassCategories`

### D851

**`nocase` folds by Unicode simple case mapping, not just ASCII**

minimatch compiles a literal and a POSIX class with the `iu` flag
(`@isaacs/nonrecursive-glob-match` `parse-class.js` returns
`new RegExp(comb, nocase ? "iu" : "u")`, and its literals go through
`newFoldRe`), so `nocase` compares by Unicode simple case mapping.

Pier's `toLowerRune` mapped only `A`–`Z`, so with `nocase` on every non-ASCII
letter stayed case-sensitive:

| pattern | value | reference | pier (before) |
|---|---|---|---|
| `É` | `é` | true | **false** |
| `Σ` | `σ` | true | **false** |
| `[é]` | `É` | true | **false** |
| `*é*` | `aÉb` | true | **false** |

This is not a corner: `MatchGlob` has one caller, `coding/modelresolver.go:556`,
and it always passes `nocase: true`, so a model ID with any non-ASCII letter could
not be matched regardless of case.

`toLowerRune` now folds every rune by `unicode.ToLower`, with the two pairs
simple folding does **not** join, both verified against `iu`:

- U+0130 `İ` keeps itself, because `iu` does not equate it with `i` (its full
  folding is `i` + U+0307, which simple mapping cannot express);
- U+03C2 `ς` joins `σ`/`Σ`, because `iu` folds the three sigmas together while
  `ToLower(ς)` is `ς`.

The same rule then had to reach `[[:upper:]]` and `[[:lower:]]`, which the caller
sees already folded to lower case. Under `nocase` a character belongs when
either it or its case pair has the class's case, but a pair that is not a real
folding pair is excluded: U+0131 `ı` uppercases to `I` yet is in neither class,
because its own fold is itself.

Verified against `minimatch` over **2,812 pairs** (37 patterns × 38 values in
both `nocase` settings, spanning ASCII, Latin-1, Greek, Cyrillic, Han, the three
sigmas and both dotted I forms) and **3,600 more** form the case-pair cross
product of 600 cased runes against each other and against both cased classes:
**0 diffs** on both.

Test: `TestMatchGlobNocaseFoldsUnicodeSimply`

### D852

**`dot: true` reaches an ordinary dotfile but never the "." or ".." segments**

minimatch's `dot` option lifts the rule that a wildcard may not match a leading
dot, so with `dot: true` the globstar and `*`/`?`/a class all reach `.a` and
`.git`. It does **not** lift anything for `.` and `..`: those are the relative
segments every globber refuses, in any mode.

Pier threaded `dot` through the globstar's free-segment table, the globstar's
step check and the segment wildcard's leading-dot rule without that exception, so
`MatchGlobDot` crossed them:

| pattern | value | dot | reference | pier (before) |
|---|---|---|---|---|
| `**` | `.` | on | false | **true** |
| `**` | `..` | on | false | **true** |
| `**` | `./a` | on | false | **true** |
| `**` | `a/./b` | on | false | **true** |
| `a/**` | `a/../b` | on | false | **true** |
| `**/*` | `a/./b` | on | false | **true** |

This is the `find` tool's matcher (`findWindowsPathMatcher` builds minimatch with
`dot: true`), so a Windows `find --glob` over a tree containing a `.` or `..`
path matched entries the reference skips.

Three places now share the rule: `dotFreeFrom` marks a `.`/`..` segment
unreachable before consulting `dot`, `globstarMayEnter` is the globstar's single
step predicate, and `matchGlobSegment` keeps `.`/`..` blocked when it lifts the
leading-dot rule for `dot`.

Verified against `minimatch` over **1,508 pairs** (29 patterns × 26 values in
both `dot` settings, covering `**`, `**/a`, `a/**/b`, `**/**`, `**//b`, `***`,
`**/.*`, `.*`, `**/.a` against `.`, `..`, `./a`, `a/./b`, `a/../b`, `a/.`, `a/..`,
`.a`, `.a/.b` and the ordinary paths) — **0 diffs** — and re-ran the pass-485
corpus of **2,376 pairs** across literals, globstar, braces, `{1..200000}`,
extglobs, POSIX classes and Unicode `nocase`: also **0 diffs**.

Test: `TestMatchGlobDotNeverCrossesDotOrDotDot`

### D853

**The cost breakdown really does filter and sort by numeric cost**

Reference: pi v1.8.0 (`867444aa`), `packages/coding-agent/src/core/usage-totals.ts`. D555 and D556
both rested on `UsageTotals.cost` being the `UsageCost` record, which would make
`getUsageCostBreakdown`'s `entry.cost > 0` filter and `b.cost - a.cost` sort into `NaN` no-ops
and `/stats`' `stats.cost > 0` gate always false. It is a plain number: declared `cost: number`
at `:4-10`, initialised `0` at `:12-20`, accumulated with `totals.cost += usage.cost.total` at
`:22-28`. The field was already a number at the v1.6.0 revision those rows cited, so neither
premise was ever true.

Probed the compiled `getUsageCostBreakdown` over four assistant entries with costs 5/0 tokens,
1/10, 2/10 and 2/10: it returns `[{a/costly,5,0},{a/same1,2,10},{a/same2,2,10},{a/cheap,1,10}]`
— it keeps the cost-only bucket and orders by descending numeric cost, which is exactly what
`rankUsageBreakdown` produces. No Go code changed; the port was already right.

Test: `TestUsageCostBreakdownFiltersAndSortsByNumericCost`

### D854

**A Copilot model list with a `null` member is no list at all**

Reference: pi v1.8.0 (`867444aa`), `packages/ai/src/providers/github-copilot.ts:31-40`. `accountModelIds`
requires every member to be a string before it builds a set:

```js
const ids = credential[key];
if (!Array.isArray(ids) || !ids.every((id) => typeof id === "string")) return undefined;
return new Set(ids);
```

`undefined` means "no filter": `FilterModels` returns every model and `FilterAllModels` leaves that
type alone (`!available || available.has(model.id)`). The port decoded the stored JSON straight into
`[]string`, and `encoding/json` turns a JSON `null` member into `""` with no error (the same
`typeof`-versus-Go-zero-value class as D621/D624/D626/D629), so `["claude-fable-5",null]` produced a
set holding `""` and applied it. A stale or hand-edited list narrowed the Copilot picker from 35
models to 3 instead of leaving every model visible.

`copilotCredentialModelIDs` now decodes into `[]json.RawMessage` and requires each member to be a
JSON string, returning nil for the whole list otherwise, which is what `every(typeof === "string")`
does. Probed 11 shapes against the real predicate: a number, a bool, a `null`, an all-`null` list,
a nested array, a non-array object and a bare string all report "no list"; `[]`, `[""]` and
duplicates keep their reference meaning. 0 diffs.

Test: `TestGitHubCopilotGatesClassifiersOnTheirOwnList`

### D855

**A `0o` host is not an octal address, in the shared parser too**

Reference: pi v1.8.0 (`867444aa`), WHATWG `parse_ipv4_number` as url/src/host.rs implements it. The
grammar has exactly three bases: decimal, `0x` hex, and octal written with a bare leading zero.
There is no `0o` form, so `new URL("https://0o177.0.0.1/")` throws `ERR_INVALID_URL` and the host is
never a number.

D847 removed the `0o` branch from `mcp/oauth/urlhost.go`'s own `parseIPv4Part`. The shared
`internal/whatwgurl` parser kept it, and `internal/whatwgurl.CanonicalizeHost` is what the loopback
checks compare against: `coding/mcpservers.go:189` (`isMcpLoopbackHost`) and `mcp/oauth/flow.go:130`
(`loopback`, used by `secureEndpoint`). Reading `0o` as octal made `0o177.0.0.1` canonicalize to
`127.0.0.1`, which is on the loopback list, so `secureEndpoint` returned
`http://0o177.0.0.1/token` unchanged and the OAuth client sent the client secret and the token
request over plain HTTP to a host the reference refuses to parse at all. `0o0177.0.0.1` was admitted
the same way; `0o127.0.0.1` became `87.0.0.1`, a different server than the one named.

The branch is removed, so both parsers now accept the same three bases. Verified against Node's own
`URL` over 35 host shapes that reach these checks (decimal, bare-zero octal, `0x`, `0o`, `0b`,
trailing dot, short forms, `4294967296`, `255.255.255.255`, `000`, plain domains): **0 diffs**,
skipping the shapes where the reference throws, which both callers never see because they reject an
unparsable URL first.

Test: `TestSecureEndpointLoopbackIsCaseInsensitive`

The same pass found D846's cited test still asserting `StopError`: a cancelled
auth resolution leaves `StopReason: aborted`, so
`TestModelRuntimeStreamCancellationReachesOAuthAuthResolution` failed and
`./coding` was red. It now asserts `StopAborted`, which is what D846 says it does.

### D856

**`items: null` is not a tuple schema**

Reference: pi v1.8.0 (`867444aa`), `packages/ai/src/api/constrained-sampling.ts:89-94`. The `items`
branch tests `Array.isArray(schema.items)` before recursing, so a JSON `null` is not a tuple and
falls through to `makeJsonSchemaNodeStrict(null)`, which rejects it as a boolean schema.

The port tested the *decode* instead: `json.Unmarshal(itemsData, &list)` for a `[]json.RawMessage`.
That succeeds for `null` with no error (`null` decodes to a nil slice), so `{"type":"array","items":null}`
reported "tuple schemas are unsupported" where the reference reports "boolean schemas are unsupported".
The difference reaches a model through the error text a provider's strict-mode validation surfaces when a
tool's parameters carry a null `items`.

The branch now tests the raw token's first byte (`[`), which is `Array.isArray` for a decoded value and
false for `null`. Probed 22 schemas against the compiled `makeStrictJsonSchema`, comparing both the
accepting output and the rejection text: **0 diffs**, including `items` as null/object/array/bool/string,
root `array` with and without `items`, nested booleans, and `anyOf`/`properties`/`required`/
`additionalProperties` as null, object and string.

Test: `TestStrictSchemaTreatsNullItemsAsABooleanSchema`

### D857

**An `fd` walk drains its output before it reaps the child**

D829 made `walkDirectoryWithFd` hold the stdout read end with `StdoutPipe` so an
aborted walk could close it and end both the copy and the `Wait`. The rewrite
started the `io.Copy` and the `command.Wait` as peers and selected on `Wait`, so
`Wait` ran while the copy was still reading. `os/exec` documents exactly this:
"`Cmd.Wait` will close the pipe after seeing the command exit ... It is thus
incorrect to call `Wait` before all reads from the pipe have completed."

The visible result was an empty listing. The double-dash fd test failed with `results = []; want the ./ prefix stripped`, and every one
`@`-completion against a real `fd` whose output had not been drained could do the
same: the check runs between keystrokes, so a small result usually won, and CI's
1-CPU run lost reliably (5 of 5 `-race -count=30 -cpu=1` runs locally, 0 of 150
after the fix).

The copy now completes first, with `ctx.Done()` still closing the read end to
unblock a descendant that holds the write end open (D829's case), and `Wait` is
called once the copy is done. Reference: pi v1.8.0 `tools/fd.ts`, which resolves
on the child's `close` after its stdout has ended.

Test: `TestAutocompleteFDTerminatesAFdQueryWithDoubleDash`

### D858

**A callback page is flushed before its login settles, so the stop that follows cannot truncate it**

D787 chose `Close` over `Shutdown` for the loopback OAuth callback servers, because a preconnected socket made `Shutdown` run out its whole deadline. `Close` is prompt, and its comment claimed the page was safe because "the handler has already written the response". It had written into net/http's buffered writer, not to the socket.

Each handler writes the page and then settles the login. Settling stops the server, and OpenRouter's `finish` does it from a goroutine (`go callback.stopListening()`), so the close could land while the handler was still inside its write. The browser then got `EOF` instead of the denial page: CI failed `TestOpenRouterCallbackServerErrors` and `TestOpenRouterCallbackSettlesWithoutWaitingForShutdown` with `Get ".../denied?error=access_denied...": EOF`.

`writeCallbackPage` now renders a callback page and flushes before returning, so the bytes reach the kernel while the handler still owns the connection. The OpenRouter and Anthropic handlers call it. `Close` stays, because `Shutdown` first would reintroduce D787's one-second stall on a preconnected socket, pinned by `TestShutdownCallbackServerClosesAPreconnectedSocket`.

The race is too narrow to reproduce on a quiet machine (0 of 300 runs locally), so the test pins the invariant rather than the timing.

Test: `TestWriteCallbackPageFlushesBeforeReturning`
