# TODO

Reproduced, unresolved findings go here, each with its reproduction, why it is not
fixed, and the tests that must stay green; the file is empty when none are open.

## Sweep position

No reproduced finding is open. The maintenance sweep is partial: 382 files were
inspected in full, 17 were read only in part (unverified), and 1211 remain
pending; the ledger is
`/home/dat/.cache/pier-maintenance-tmp/2026-12-28-ledger.md`. The remaining
large slices include `coding/interactive`, `ai` providers,
`coding/session_store.go` and the agent loop.
