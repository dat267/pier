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
