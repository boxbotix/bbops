## ADDED Requirements

### Requirement: SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
`internal/host` and `configs/bbops.json` SHALL run `semengine` `v0.1.0-alpha.17.1` with `MaxPending >= 512 MiB` on embedded NATS, pass the captured effective boot snapshot via `BootConfig` without re-arbitrating storage while keeping live `ConfigManager` active, run offline service and factory/`Initialize` checks without sockets, run `max-delivery-observer` (opt-out) over `MAX_DELIVERY_EVENTS`, omit `ports.outputs` on `graph-ingest`/`graph-index`, and fail closed on stale pre-alpha.17.1 configs.

#### Scenario: Cold boot consumes frozen snapshot across bucket wipes and concurrent edits, enforces offline lifecycle admission, and runs observer with 512 MiB NATS
- **WHEN** `bbops` runs offline `-validate` (including a component whose `Initialize` fails) and boots with embedded NATS, CLI listener overrides, and either a bucket wipe or concurrent KV version/listener edit after snapshot capture
- **THEN** offline validation catches `Initialize` failures without sockets, embedded NATS sets `MaxPending` to `512 MiB`, service construction neither mints a new identity nor overwrites KV while boot listeners bind captured overrides and live watches stay active, and `max-delivery-observer` runs on `MAX_DELIVERY_EVENTS` unless disabled

#### Scenario: Stale pre-alpha.17.1 persisted stores and legacy flow files fail closed without in-place JSON rewriting
- **WHEN** `bbops` boots over a persisted KV store or validates an explicit `-config` file carrying obsolete `graph-ingest`/`graph-index` `ports.outputs` or missing `mavlink-ingest`, versus a valid `v0.1.0-alpha.17.1` persisted store with operator settings
- **THEN** stale pre-`v0.1.0-alpha.17.1` stores and explicit `-config` files fail closed under standard validation without rewriting KV entries or disk files in place, while valid `v0.1.0-alpha.17.1` persisted stores preserve operator settings and boot to ready (`200`)
