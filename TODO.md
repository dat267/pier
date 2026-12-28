# TODO

Reproduced, unresolved findings go here, each with its reproduction, why it is not
fixed, and the tests that must stay green; the file is empty when none are open.

## Sweep position

No reproduced finding is open. The maintenance sweep is partial: 261 files were
inspected in full, 17 were read only in part (unverified), and 1332 remain
pending; the ledger is
`/home/dat/.cache/pier-maintenance-tmp/2026-12-28-ledger.md`. This pass removed
unused helpers and ineffectual assignments, fixed non-default port
serialization in `mcp/oauth` (4a802382), out-of-range numbers in MCP OAuth
metadata/token/registration responses (e459c335, f74f64ea), the ChatGPT token
response shape check (2bd92a32), Codex device authorization decoding
(b7e4790d) and the unreachable MCP rebuild generation guard (fbea7dc7). The
remaining large slices include `coding/interactive`, `ai` providers,
`coding/session_store.go` and the agent loop.
