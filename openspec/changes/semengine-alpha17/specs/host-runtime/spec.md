## ADDED Requirements

### Requirement: SemEngine v0.1.0-alpha.17 host lifecycle, observer, and legacy KV migration
`internal/host` and `configs/bbops.json` SHALL run `semengine` `v0.1.0-alpha.17` with `MaxPending >= 512 MiB` on embedded NATS, start `ConfigManager` before `ComponentManager` while preserving immutable CLI overrides and socket-free offline validation, compose `max-delivery-observer` (enabled by default, disableable via config) over `MAX_DELIVERY_EVENTS`, omit `ports.outputs` on `graph-ingest`/`graph-index`, and upgrade legacy persisted KV entries via CAS without clobbering custom settings.

#### Scenario: Cold boot satisfies v0.1.0-alpha.17 ConfigManager, observer, and embedded NATS requirements
- **WHEN** `bbops` runs offline `-validate` and boots in-process with embedded NATS and explicit CLI listener overrides
- **THEN** offline validation succeeds without sockets, embedded NATS sets `MaxPending` to `512 MiB`, `ConfigManager` starts before `ComponentManager` while CLI overrides stay immune to delayed KV replays, and `max-delivery-observer` runs on `MAX_DELIVERY_EVENTS` unless explicitly disabled

#### Scenario: Warm restart upgrades legacy graph-ingest and graph-index ports.outputs without clobbering custom settings
- **WHEN** `bbops` restarts over a persisted JetStream KV store or loads an explicit `-config` file containing legacy `graph-ingest`/`graph-index` `ports.outputs` entries alongside unrelated custom settings
- **THEN** `bbops` strips only `ports.outputs` (via pre-validated CAS for KV and in-memory without touching disk for `-config`), preserves unrelated settings, fails closed on corrupt stores or CAS conflicts, and boots to ready (`200`)
