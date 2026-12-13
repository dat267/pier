# AGENTS.md

Project rules for coding agents. Where things live:

- [README.md](README.md): user help.
- [ARCHITECTURE.md](ARCHITECTURE.md): design, the stdio RPC contract and the
  lock inventory.
- [DECISIONS.md](DECISIONS.md): D-rows, the deliberate differences from upstream.
- `TODO.md`: reproduced, unresolved findings; empty when none are open.
- `git log`: release and change history.

## Upstream parity

- `./pi` is the pinned upstream implementation (v1.10.0, `23b38e60d`); pier is a
  near-identical Go port. To preserve behavior, read its TypeScript, not an
  installed bundle; `just reference` verifies the pin. D-rows and test comments
  cite the revision they were verified against, so older ones name v1.4.0 on
  purpose.
- JSON is byte-parity: persist and send final bytes through `ai.MarshalJSON`.
  `encoding/json` is fine for internal parsing, round-trips and `MarshalJSON`
  method internals, never for final persisted or wire bytes. Preserve
  JavaScript key order, stringify behavior and truthiness where upstream
  depends on them.
- Parity never outranks responsiveness. If an upstream behavior would add a
  measured stall, a per-keystroke or per-frame cost, or worse UX, keep the port
  fast and record the difference as a D-row instead of copying it. A cache or
  fast path needs a measured baseline, not a guess.
- When the port is measurably slower than the reference on the same input (a
  benchmark, profile or supplied workload), iterate until a repeatable
  same-workload benchmark shows it beating the reference, with behavior pinned
  by tests. Do not keep a patch that wins only on a pathological input while
  regressing representative workloads; keep optimizing or revert it. Record the
  baseline, reference result, final result and approach in a D-row.
- Every behavior change needs a test citing the upstream source, and a
  `type(scope): summary` commit message citing the upstream file/commit. An
  intentional difference also needs a D-row comment at its reproducing test and
  a `DECISIONS.md` entry, in numeric order, that names the test.

## Structure

Packages mirror upstream: `ai`, `agent`, `coding` (including `interactive`),
`tui`, `mcp`, and `coding/rpcclient`. `ai`/`agent` must not import `coding` or
`tui`; `tui` must not import `coding`. The root `main.go` only calls
`cmd.Execute`; helpers live in `internal/`.

## Tests

- One unit test file per production unit, named after it: `tui/render.go` gets
  `tui/render_test.go`, and a sibling scenario or parity case becomes a table
  entry or a subtest there instead of a new `_test.go` file. Fuzz targets,
  benchmarks, build-tagged tests and `testdata/` keep their own files, and a
  package keeps one `TestMain`.
- `internal/docscheck/testfiles.txt` lists every `*_test.go` file; the docs
  check compares it exactly, so adding a file needs its line and a merge or
  deletion drops one. A new file is therefore a reviewed decision, not a
  byproduct. `scripts/test_inventory.sh` reports files, tests and lines per
  package, and `just testfiles` rewrites the manifest.
- Keep a unit test file near 700 lines and split a grown one by production unit,
  not at an arbitrary offset. No file-count target outranks a parity pin: fold
  cases, never delete a pin to reach a number. Keep test names stable, because
  `DECISIONS.md` rows cite them.

## Build and verification

```sh
go test -count=1 ./coding -run TestName     # targeted: the local default
just testfiles                              # rewrite the test-file manifest
go test -short ./...                        # skips the PTY tests and the lockcall/uiblock scans
just check                                  # CI: gofmt, go mod tidy, vet, go fix, whole-tree tests
just cross                                  # CI: cross-build and vet every CI target
just fetch-reference                        # clone the pinned ./pi plus the pre-pin commit the easter fixtures render (gitignored)
just goldens                                # regenerate every node golden from ./pi, or name the gap
```

`internal/docscheck` tests the root documents: D-rows unique, ascending and
inside the title range, each row naming an existing test or cited by number from
Go source, every named test defined, `FILE.md#anchor` links resolving, and the
pin matching. It also holds the test-file manifest to the tree. Fix the
document, not the check.

Static analysis uses only the Go toolchain: `gofmt`, `go vet` and `go fix`
(`just fmt`, `just vet`, `just fix`, all in `just check`). Do not add a
third-party linter, its config or its suppression comments.

Go 1.27 is required. Builds and releases set `CGO_ENABLED=0`; the race gate
needs cgo enabled (CI runs `go test -race -count=2 ./...`). CI runs the race gate
on linux/amd64 and cross-builds `windows/{amd64,arm64}`, `linux/arm64`,
`android/arm64`, and `darwin/{amd64,arm64}`. CI also runs the same commands as
`just test-stress` (the most concurrent packages shuffled, on one CPU and four)
and `just test-isolated` (every test alone and twice in its process, so none
relies on global state such as the theme that another test set, or leaves state
that breaks its own rerun). Treat race-only failures as bugs, and
call no func value with a mutex held (`internal/lockcall`). PTY tests use
`$PIER_TEST_BIN`, then `bin/pier`, then a temporary build. The goldens
generators import the reference's packages, so `just goldens` needs `npm ci` and
`npm run build` inside `./pi` once. CI runs `just fetch-reference`, those two
commands and then `just goldens`, so a fixture that no longer regenerates from
the pin fails the push and not just a local run.

Windows-only files (`//go:build windows`) are cross-built and cross-vetted by
`just cross`, but CI never runs their tests: no runner and no wine. A change to
`coding/process_windows.go`, `coding/clipboard_window_windows.go`,
`mcp/processgroup_windows.go` or another `windows` file is therefore verified by
the compiler and by any non-`windows` twin of the same predicate, not by
execution. A predicate that both platforms share lives in a pair of tagged twins
(`ai/netaddr_windows.go` and `ai/netaddr_other.go`, both tagged), so the linux
twin's test covers the shared half; only the Windows-only extra is untested.

Do not run the long suites during local development: skip `just check`,
`just cross`, `just test-race` and `just test-stress` and let CI enforce them.
Verify a change with the targeted package only —
`go test -count=1 ./<pkg> [-run TestName]` — and run `just testfiles` when a
`*_test.go` file is added or removed. Add `-race` to a focused `-run` when the
change touches concurrency, cancellation, or shutdown, because those take
seconds rather than minutes. Run the full gate yourself only when CI cannot see
the change, or when a failure needs the whole-tree context to reproduce.

A behaviour only the screen shows (a frame that keeps ticking, a notice block, a footer line) is checked live, not argued from code: `tmux` is installed, so run the real binary in a detached session, drive it with `tmux send-keys`, read the screen with `tmux capture-pane -p -S -200`, and kill the session afterwards. Put `TMUX_TMPDIR` in a private `chmod 700` directory first: a shared `/tmp/tmux-<uid>` that another user created makes every command except `new-session` fail. Point `PI_CODING_AGENT_DIR` at a temp directory, so a live check leaves no session behind in the real agent directory. That is how a backgrounded tool call's frame was confirmed to keep ticking with live output and then stop; no unit test shows it, because the tick lives in the render loop. CI has no tmux, so a live check supplements the tests and never replaces one.

Keep tests quick: small fixtures, allocation checks instead of loops, fake
sleeps, and never launch the developer's editor. Tests must use temporary agent
state (`t.TempDir`/`t.Setenv`), not the real agent directory. Package `TestMain`s
pin relevant environment and golden timezone; test file-reporting stubs should
write then rename so readers never see partial files. `TestMain`s run the tests
through `internal/leakcheck`, which fails a package that leaves goroutines
running: stop what a test starts (Dispose, Close, `offloop.Queue.Stop`).
`GODEBUG=tracebackancestors=20` names the test that started a leak.

## UI ownership

The interactive UI is single-writer. Producers enqueue; workers do blocking
work off-loop and never mutate attached UI state. Audit ownership, shutdown and
callback re-entrancy when adding workers, handoffs or locks. Never run user code
under a retained mutex; snapshot callbacks under lock and deliver after unlock.
See the lock inventory in `ARCHITECTURE.md` and the D-rows in `DECISIONS.md`.

Optimize only with a reproducible test, benchmark or report. Avoid speculative
caches and fast paths, hand-built session projections, per-message rescans, or
value-shaped loops on the UI thread.

## Gotchas

- `NewAgentSession` installs its collaborators; an empty control block disables
  auto-compaction and retry.
- `filepath.Rel` returns `"."` for equal paths (Node returns `""`); `path.Clean`
  drops trailing slashes; render tests distinguish nil from empty slices.
- Go 1.27 may require explicit result types on function-literal arguments. RE2
  has no lookaround and no `\s` inside character classes.
- Catalog JSON is generated, not hand-edited. Regenerate in a scratch copy of
  `./pi`: from `<scratch-pi>/packages/ai`, run
  `node catalog/generate.ts --strict --data-only`. Then, from this repo, run:

  ```sh
  python3 scripts/gen_catalog.py <scratch-pi> > ai/models_catalog.json
  python3 scripts/gen_image_catalog.py <scratch-pi> > ai/image_catalog.json
  python3 scripts/gen_classifier_catalog.py <scratch-pi> openai-decisions \
    > ai/classifier_catalog.json
  python3 scripts/gen_classifier_catalog.py <scratch-pi> typesafe-system-one \
    > ai/typesafe_classifier_catalog.json
  python3 scripts/gen_classifier_catalog.py <scratch-pi> cloudflare-workers-ai-system-one \
    > ai/cloudflare_classifier_catalog.json
  ```

  The upstream generator fetches models.dev and rewrites its checkout.
- Upstream goldens in `*/testdata/` are Node-generated; regenerate as each
  fixture instructs and never hand-edit them.
  A fixture must regenerate byte for byte: when the pinned code stamps a clock,
  a random id or a temp path, freeze it in the generator (`coding/testdata/
  session-roundtrip/generate.mjs` patches `Date` and redirects `node:crypto`),
  so a diff means a real change.
  `just goldens` runs every generator: one whose fixture is named `golden.json`
  is invoked with `./pi` and its stdout compared to that file, one named
  otherwise is run without arguments and must leave the tree unchanged (its
  stdout is compared too when it is JSON), and one that cannot run offline is
  named as uncovered. A fixture whose reference implementation changed shape
  before the port caught up is named the same way, from the `unported` list in
  the recipe, so the gap is visible instead of failing every run:
  `openrouter-images` is the only entry, and removing it is the last step of
  that port (`TODO.md`).
  A `scripts/gen_*.mjs` whose output is a committed Go source rather
  than a testdata fixture is compared the same way, so a hand-edited table
  (`ai/bedrock_wire_schema.go`, `internal/highlight/lang_order.go`) fails the gate.
  The catalog generators run the same way, so `ai/models_catalog.json` and the
  three classifier catalogs cannot drift from the pin; `ai/image_catalog.json`
  stays out until the `/images` port lands (`TODO.md`).
  `scripts/gen_wordbreak.py` writes `tui/wordbreak_table.go` from a Unicode 17.0.0
  UCD directory this repo does not vendor, so `just goldens` lists it as not
  covered; set `WORD_BREAK_UCD` to that directory to check it. Its table is
  sampled by `tui/wordbreak_test.go`, not pinned byte for byte, so a hand edit
  outside the sampled scripts passes the tests and would pass an unconfigured gate.
  Generators that need the reference's npm packages resolve them from
  `./pi/node_modules` (after `npm ci`), not from a temporary install.

## Out of scope

Native (Bun FFI) clipboard, Photon image formats, extension mechanics and the
package manager, full upstream stdio-RPC compatibility (the supported subset is
documented in `ARCHITECTURE.md`), Mermaid rendering, and `/share` (uploading a
session to Radius or a gist). See `DECISIONS.md` for rationale.
