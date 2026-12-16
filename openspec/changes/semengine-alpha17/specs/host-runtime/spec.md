## ADDED Requirements

### Requirement: SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
`internal/host` and `configs/bbops.json` SHALL run `semengine` `v0.1.0-alpha.17.1` with `MaxPending >= 512 MiB` on embedded NATS, pass the captured effective boot snapshot via `BootConfig` without re-arbitrating storage while keeping live `ConfigManager` active, run offline service and factory/`Initialize` checks without sockets, run `max-delivery-observer` (opt-out) over `MAX_DELIVERY_EVENTS`, omit `ports.outputs` on `graph-ingest`/`graph-index`, and fail closed on stale pre-alpha.17.1 configs.

#### Scenario: Cold boot consumes frozen snapshot across bucket wipes and concurrent edits, enforces offline lifecycle admission, and runs observer with 512 MiB NATS
- **WHEN** `bbops` runs offline `-validate` (including a component whose `Initialize` fails) and boots with embedded NATS, CLI listener overrides, and either a bucket wipe or concurrent KV version/listener edit after snapshot capture
- **THEN** offline validation catches `Initialize` failures without sockets, embedded NATS sets `MaxPending` to `512 MiB`, service construction neither mints a new identity nor overwrites KV while boot listeners bind captured overrides and live watches stay active, and `max-delivery-observer` runs on `MAX_DELIVERY_EVENTS` unless disabled

#### Scenario: Stale pre-alpha.17.1 configs follow SemEngine version arbitration without custom JSON rewriting
- **WHEN** `bbops` validates an explicit `-config` file or boots over a persisted KV store with obsolete `graph-ingest`/`graph-index` `ports.outputs` or missing `mavlink-ingest` (at equal/higher stored version versus a lower stored version than the shipped file) or over a valid `v0.1.0-alpha.17.1` store
- **THEN** explicit `-config` files fail validation without writing to disk, incompatible stores selected by version arbitration (equal or higher stored version) fail closed retaining stored bytes and revisions, a newer flow file replaces lower-version stored entries during SemEngine startup arbitration and boots to ready (`200`), and valid stores preserve operator settings
