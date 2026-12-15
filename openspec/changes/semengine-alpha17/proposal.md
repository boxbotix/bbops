# Upgrade embedded SemEngine from v0.1.0-alpha.7 to v0.1.0-alpha.17

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the host starts with command-line overrides or runs offline configuration validation, establish deployment identity and stored-configuration arbitration once on a single live configuration manager that stays active for health and desired state, re-apply command-line overrides immediately before service construction (recording the narrow concurrent-watcher window as a tracked shortcut until an upstream snapshot option exists rather than blocking this upgrade on a new engine release or running a second storage arbitration), and run full framework service and component validation including lifecycle initialization offline without starting services or opening sockets.
- When an existing deployment restarts over a persisted store or loads an older flow file containing legacy graph component output blocks, validate the whole candidate before writing, apply per-entry compare-and-swap updates derived from each validated revision, stop boot on conflict while preserving the winning operator edit so a fresh restart skips completed entries and finishes the rest, and apply the same in-memory removal to explicit flow files without altering disk, rather than overwriting the entire persisted store or breaking restarts on older data directories.
- When the host boots with the upgraded engine, register and keep the built-in dead-letter observer enabled by default alongside a larger embedded broker pending buffer for warm restarts, rather than disabling parked-message visibility by default and requiring operators to opt back in manually.

Track: design (touches the host boot path, persisted JetStream KV upgrade path, offline composition validation, and `openspec/specs/host-runtime/spec.md`).
Issue: #117
Author: gemini (gemini-4-neon, high)
Approved-by:

## Why

`bbops` pins `github.com/c360studio/semengine v0.1.0-alpha.7` (`go 1.26.11`), while `#112` (PR `#115`) requires socket-level `http_host` binding scheduled upstream as `v0.1.0-alpha.17.1`. Upgrading directly from `v0.1.0-alpha.7` to `v0.1.0-alpha.17` fails boot and offline validation due to `ConfigManager.Started()` enforcement, `ports.outputs` rejection in `graph-ingest`/`graph-index`, default-on `max-delivery-observer`, embedded NATS `MaxPending` headroom, and `go 1.26.12`. Landing this migration on `main` isolates the engine upgrade from `#112`.

## What changes

- Bump Go to `1.26.12` and `github.com/c360studio/semengine` to `v0.1.0-alpha.17` (`ab14cda4fedca50758d6353bac5638661f53ab4f`) in `go.mod`, `go.sum`, `THIRD_PARTY_NOTICES`, and version prose while touching zero gate files.
- Satisfy `v0.1.0-alpha.10+` `ConfigManager` startup checks in `internal/host/runtime.go` (establishing identity once with zero second storage arbitration while keeping live `cfgMgr` active, registering built-in services via `service.RegisterAll`, and aligning `EnsureStreams` with effective config — see `design.md` § Open Questions `OQ1`) and `internal/host/config.go` (reusing framework service checks and component factories including lifecycle `Initialize` offline without sockets).
- Remove `ports.outputs` from `graph-ingest` and `graph-index` in `configs/bbops.json` and extend `migratePersistedFlow` (pre-validated per-entry idempotent CAS stopping on conflict) and `upgradeLegacyFlowInMemory` (explicit `-config` files intact on disk).
- Enable `max-delivery-observer` by default (preserving opt-out), set `MaxPending` to `512 MiB` in `startEmbeddedNATS`, and add independent-oracle, conflict-recovery, and `ateam mutate` tests under `task verify`.

## Capabilities and impact

Updates `openspec/specs/host-runtime/spec.md`. Zero new third-party dependencies beyond the `semengine` upgrade and transitive Go updates, zero gate files modified, zero UI changes, and full `PROVENANCE.md` clean-room compliance.
