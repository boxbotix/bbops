## ADDED Requirements

### Requirement: SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
`internal/host` and `configs/bbops.json` SHALL run `semengine` `v0.1.0-alpha.17.1` with embedded NATS `MaxPending >= 512 MiB`, pass the boot snapshot via `BootConfig` without re-arbitrating storage while keeping live `ConfigManager` active, run offline service and `Initialize` checks without sockets, run `max-delivery-observer` (opt-out) over `MAX_DELIVERY_EVENTS`, omit `graph-ingest`/`graph-index` `ports.outputs`, and fail closed on incompatible configurations selected for validation.

#### Scenario: Cold boot consumes frozen snapshot across bucket wipes and concurrent edits, enforces offline lifecycle admission, and runs observer with 512 MiB NATS
- **WHEN** `bbops` runs offline `-validate` (including a component whose `Initialize` fails) and boots with embedded NATS, CLI listener overrides, and either a bucket wipe or concurrent KV version/listener edit after snapshot capture
- **THEN** offline validation catches `Initialize` failures without sockets, embedded NATS sets `MaxPending` to `512 MiB`, service construction neither mints a new identity nor overwrites KV while boot listeners bind captured overrides and live watches stay active, and `max-delivery-observer` runs on `MAX_DELIVERY_EVENTS` unless disabled

#### Scenario: Stale pre-alpha.17.1 configs follow SemEngine version arbitration without custom JSON rewriting
- **WHEN** `bbops` validates an explicit `-config` file or boots over a persisted KV store with obsolete `graph-ingest`/`graph-index` `ports.outputs` or missing `mavlink-ingest` (at equal/higher stored version versus a lower stored version than the shipped file) or over a valid `v0.1.0-alpha.17.1` store
- **THEN** An incompatible explicit flow file fails validation with its bytes intact. When the stored flow version is equal to or higher than the file version, a valid stored configuration boots with its operator settings, and an incompatible one refuses boot with stored bytes and revisions intact.
- **AND** When the file version is higher, SemEngine replaces the older stored configuration during startup arbitration, including any settings that differ from the file. With the valid shipped file, the host reaches ready (200).
