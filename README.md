# pier, a Go coding agent

pier is a terminal-based AI coding agent and a from-scratch Go port of
[Mario Zechner's pi](https://github.com/earendil-works/pi). It is pinned to pi
v1.11.0 (`968e93846`); use `git log` for release/change history,
[ARCHITECTURE.md](ARCHITECTURE.md) for design and [DECISIONS.md](DECISIONS.md)
for deliberate differences. It is MIT licensed.

There is no built-in filesystem sandbox: shell, write and edit tools use your OS
permissions, including outside the workspace. Use external confinement.

## Build and install

Requires Go 1.27+. The `just` recipes only wrap the Go commands, so `go build .`,
`go install .` and `go test ./...` work the same.

```sh
just build       # creates bin/pier
just check       # format, vet, tests
./bin/pier --help
```

Install with `just install` or download a release and its `.sha256` file from
[GitHub Releases](https://github.com/dat267/pier/releases). Verify the checksum
with `sha256sum` or `Get-FileHash`. Assets cover Linux (amd64/arm64), Android
(arm64), Windows (amd64/arm64), and macOS (amd64/arm64). Run `pier update` to
update. macOS binaries are not notarized: arm64 is ad-hoc signed; amd64 is
unsigned. A downloaded binary may require `xattr -d com.apple.quarantine`.

## Use

Run `pier` for interactive mode. `pier -c` continues the latest session,
`pier -r` selects a session, `pier -p` prints, and `pier --mode json` emits JSON
events. Options include `--model`, `--provider`, `--offline` and `--help`.
`/login` opens provider authorization in a browser; `pier auth check` reports
provider readiness without one.

State lives in `~/.pi/agent`: settings in `settings.json`, MCP servers in
`mcp.json` (a trusted project adds `.pi/mcp.json`), sessions in `sessions/`.
Move it with `--agent-dir`, `--session-dir` or `PI_CODING_AGENT_DIR`.

A shell call the agent starts without a `timeout` stops after 10 minutes, so a
hung command hands control back to the agent with its output so far.

`/features` holds the pier-only toggles, off until you enable them:

- **Goal**: `/goal` tracks multi-round objectives in session history, and the
  agent manages them with `get_goal` and `set_goal`; the line under the editor
  names an armed goal beside a running loop.
- **Loop**: the agent schedules with `set_loop` and reads the armed loop with
  `get_loop`. `/loop start [interval] <prompt>` repeats a prompt every interval for
  as long as the session is open, at exactly the interval given (`5m`, `2h`,
  `1d`, at least a minute), and `start` with no interval begins a loop that
  re-arms itself. A run that comes due while the agent is busy is never queued
  as a message: an interval loop skips that run, and a self-paced one starts
  once the agent is idle. One loop runs at a time, so a second `start` retunes
  the one that is running or replaces a paused one. `/loop pause` stops it firing
  and keeps its prompt, `/loop resume` re-arms it one interval from now, and
  `/loop status` describes it; the line under the editor shows whether a loop is
  running, and Tab completes the subcommands. Escape pauses it: interrupting a run
  or pressing Escape on the empty editor holds the loop, and `/loop resume` starts
  it again.
- **Background tools**: off by default; at the chosen threshold a running tool
  call moves to the background instead of freezing the turn. The agent gets a
  handle, the call keeps running with its output in a temporary file, and it is
  told once when the call ends. `/tasks` opens a selector for the calls still
  running, with a summary of each call's arguments and live elapsed times;
  Enter scrolls the transcript back to its tool call frame, `x` cancels the
  selected call, and `y` copies its output path. The agent can manage those
  calls without a shell with `get_background_task` (list active handles or read
  one call's current output) and `cancel_background_task`; `/tools` can turn
  both off.

`/tools` turns each of the agent's tools on or off for the session, and typing
there filters the list. Stdio RPC (`pier --mode rpc`) is documented in
[the RPC contract](ARCHITECTURE.md#stdio-rpc).

## Development

Packages follow pi's layout. [AGENTS.md](AGENTS.md) holds the contributor
rules, [ARCHITECTURE.md](ARCHITECTURE.md) the design and
[DECISIONS.md](DECISIONS.md) the D-rows; use `git log` for change history.
