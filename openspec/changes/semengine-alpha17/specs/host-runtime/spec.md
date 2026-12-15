## ADDED Requirements

### Requirement: SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
`internal/host` and `configs/bbops.json` SHALL run `semengine` `v0.1.0-alpha.17+` with `MaxPending >= 512 MiB` on embedded NATS, pass the captured effective boot snapshot via the upstream boot-snapshot input without re-arbitrating storage while keeping the live manager active, run offline service and factory/`Initialize` checks without sockets, run `max-delivery-observer` (opt-out) over `MAX_DELIVERY_EVENTS`, omit `ports.outputs` on `graph-ingest`/`graph-index`, and migrate legacy KV via CAS.

#### Scenario: Cold boot consumes frozen snapshot across bucket wipes and concurrent edits, enforces offline lifecycle admission, and runs observer with 512 MiB NATS
- **WHEN** `bbops` runs offline `-validate` (including a component whose `Initialize` fails) and boots with embedded NATS, CLI listener overrides, and either a bucket wipe or concurrent KV version/listener edit after snapshot capture
- **THEN** offline validation catches `Initialize` failures without sockets, embedded NATS sets `MaxPending` to `512 MiB`, service construction neither mints a new identity nor overwrites KV while boot listeners bind captured overrides and live watches stay active, and `max-delivery-observer` runs on `MAX_DELIVERY_EVENTS` unless disabled

#### Scenario: Warm restart migrates legacy graph-ingest and graph-index ports.outputs via per-entry idempotent CAS
- **WHEN** `bbops` restarts over a persisted KV store or loads an explicit `-config` file carrying legacy `graph-ingest`/`graph-index` `ports.outputs` alongside unrelated settings, including a concurrent edit conflict on the second KV write followed by a fresh restart
- **THEN** explicit `-config` files stay intact on disk, pre-validated per-entry CAS stops boot on the second-write conflict preserving the winning operator edit, and a fresh restart skips completed keys, finishes migrating the remainder, and boots to ready (`200`)
