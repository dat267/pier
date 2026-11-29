# TODO

Reproduced, unresolved findings go here, each with its reproduction, why it is not
fixed, and the tests that must stay green; the file is empty when none are open.

## internal/markdown/incremental.go: Document.Update disagrees with Lex around a pending `$$` block

`FirstUnstable` only walks back through a chain of extendable blocks, so a
pending display-math opener (`$$`/`\[` unclosed to the end of the source) that
is separated from the tail by a non-extendable block (heading, html, code) is
never re-lexed. The rule swallows or releases everything after it as the source
grows. Random probe: ~0.1% of random block soups (57 of 60000 with chunks of 1-6
bytes) give `Document.Update` blocks that differ from `Lex`. Repros (first
update, then the full text):

- `"$$\n# h\ntext \n"` then `"$$\n# h\ntext \n\n\n["`: got kinds [0 1 0 10 0], want [9]
- `"<!--\n- a\n-->\n$$$$\n\n"` then `"...\n$$$$\n\n\n-"`: got [8 0 10 4], want [8 9]

A fix needs the earliest pending-latex block clamped into FirstUnstable without
a per-update rescan of every block (track it on the Document), so it is not a
one-run change.

## coding/printmode.go: exitCode written by the drain goroutine after a repeated signal

`RunPrintMode`'s deferred shutdown runs `drain()` in a goroutine and stops
waiting for it when `cancelDrain` closes (a second signal). `drain` assigns the
named result `exitCode = 1` when `FlushWrites` fails, while the deferred function
goes on to write `exitCode = signalCode` and then returns. If the drain finishes
late with a write error, both goroutines write `exitCode` with no ordering (a data
race under `-race`, and the late `1` can land after the return value is read).
Not reproduced: it needs a second signal and a session whose `FlushWrites` fails
after the run has already returned; `TestPrintModeRepeatedSignalSkipsTheDrain`
in `coding/printmode_signal_test.go` covers the signal path but not a failing
flush. Fix sketch: have `drain` record the failure in a local read only on the
`<-finished` branch.

## coding/interactive/catalogrefresh.go: a joiner can inherit a cancellation it did not ask for

`releaseWaiter` drops the waiter count with `waiters.Add(-1)`, and only later
sets `canceled` and calls `active.cancel()`. A caller in `join` that runs
between those two steps does `waiters.Add(1)`, sees `canceled` still false in
its re-validation and returns the entry. The last releaser then cancels the
shared refresh, so the live joiner receives `context canceled` from a refresh it
still wanted. Not reproduced: the window is a few instructions and needs gap
injection between the decrement and the compare-and-swap. Fix sketch: make the
last-waiter decision and the `canceled` flag one atomic step (for example a
CAS on a packed waiter count, or a small mutex held by `join`'s claim and
`releaseWaiter`); setting `canceled` first and then rechecking the count would
leave a published but cancelled entry that makes `join` spin, so it needs the
unpublish in the same step.

## coding/agent_session_virtual.go: a virtual selection never auto-compacts on the threshold

Upstream `prepareRequest` (agent-session.ts, after `resolveModel`) runs
`_exceedsCompactionThreshold(route.model, projection)` against the routed
physical model and, when crossed, calls `_runAutoCompaction("threshold", false)`
and re-prepares the context. `prepareVirtualRequest` has no such step, and
`maybeAutoCompact` returns early for `IsVirtualModel(model)`, so under a virtual
selection nothing compacts on the threshold; only overflow recovery after the
provider rejects a request can shrink the context. Found by reading, not
reproduced: it needs a router fixture and a context near the routed model's
window. Fix sketch: after `ResolveVirtualModel`, test `ShouldCompact` against
`route.Model.ContextWindow`, run the compaction, and return an update that
carries the rebuilt context (the `AgentRequestUpdate` would need a context
field, which is why this is not a one-file change).
