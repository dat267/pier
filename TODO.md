# TODO

Reproduced, unresolved findings go here, each with its reproduction, why it is not
fixed, and the tests that must stay green; the file is empty when none are open.

## Sweep position

No reproduced finding is open. The maintenance sweep is partial: 35 files were
inspected in full, 23 were read only in part (unverified), and 1552 remain
pending; the ledger is
`/home/dat/.cache/pier-maintenance-tmp/2026-12-28-ledger.md`. This pass removed
unused helpers and ineffectual assignments. The remaining large slices include
`coding/interactive`, `ai` providers, `coding/session_store.go` and the agent
loop.
