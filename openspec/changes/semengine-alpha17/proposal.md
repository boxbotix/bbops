# Upgrade embedded SemEngine from v0.1.0-alpha.7 to v0.1.0-alpha.17+

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the host starts with command-line overrides or runs offline configuration validation, capture the effective boot configuration once after identity arbitration and pass that snapshot to service constructors through an upstream engine boot-snapshot input (preserving started-manager and identity checks, keeping the live manager active for health and desired state, and performing no extra storage arbitration or writes; awaiting that upstream engine release before completing runtime wiring), and run full framework service and component validation including lifecycle initialization offline without starting services or opening sockets.
- When an existing deployment restarts over a persisted store or loads an older flow file containing legacy graph component output blocks, validate the whole candidate before writing, apply per-entry compare-and-swap updates derived from each validated revision, stop boot on conflict while preserving the winning operator edit so a fresh restart skips completed entries and finishes the rest, and apply the same in-memory removal to explicit flow files without altering disk, rather than overwriting the entire persisted store or breaking restarts on older data directories.
- When the host boots with the upgraded engine, register and keep the built-in dead-letter observer enabled by default alongside a larger embedded broker pending buffer for warm restarts, rather than disabling parked-message visibility by default and requiring operators to opt back in manually.

Track: design (touches the host boot path, persisted JetStream KV upgrade path, offline composition validation, and `openspec/specs/host-runtime/spec.md`).
Issue: #117
Author: gemini (gemini-4-neon, high)
Approved-by:
Judged-by: codex (gpt-6.2-astra, high) sha256:aed8e7623157

## Why

`bbops` pins `github.com/c360studio/semengine v0.1.0-alpha.7` (`go 1.26.11`), while `#112` (PR `#115`) requires socket-level `http_host` binding scheduled upstream as `v0.1.0-alpha.17.1`. Upgrading past `v0.1.0-alpha.17` requires addressing `ConfigManager.Started()` enforcement (consuming a released upstream boot-snapshot API per OQ1 ruling `#issuecomment-7749045066`), `ports.outputs` rejection in `graph-ingest`/`graph-index`, default-on `max-delivery-observer`, embedded NATS `MaxPending` headroom, and `go 1.26.12`. Landing this migration on `main` isolates the engine upgrade from `#112`.

## What changes

- Bump Go to `1.26.12` and `github.com/c360studio/semengine` to the released `v0.1.0-alpha.17+` tag providing the upstream boot-snapshot API in `go.mod`, `go.sum`, `THIRD_PARTY_NOTICES`, and version prose while touching zero gate files.
- Capture the effective boot configuration after identity arbitration in `internal/host/runtime.go`, pass it to constructors through the upstream boot-snapshot input while keeping live `cfgMgr` for health and desired state (zero second storage arbitration or KV writes), call `service.RegisterAll`, align `EnsureStreams` with effective config, and reuse framework service checks plus component factory and lifecycle `Initialize` checks offline without sockets in `internal/host/config.go`.
- Remove `ports.outputs` from `graph-ingest` and `graph-index` in `configs/bbops.json` and extend `migratePersistedFlow` (pre-validated per-entry idempotent CAS stopping on conflict) and `upgradeLegacyFlowInMemory` (explicit `-config` files intact on disk).
- Enable `max-delivery-observer` by default (preserving opt-out), set `MaxPending` to `512 MiB` in `startEmbeddedNATS`, and add independent-oracle, bucket-wipe, conflict-recovery, and `ateam mutate` tests under `task verify`.

## Capabilities and impact

Updates `openspec/specs/host-runtime/spec.md`. Zero new third-party dependencies beyond the `semengine` upgrade and transitive Go updates, zero gate files modified, zero UI changes, and full `PROVENANCE.md` clean-room compliance.
