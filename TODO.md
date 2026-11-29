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
