# Upgrade embedded SemEngine from v0.1.0-alpha.7 to v0.1.0-alpha.17

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the host starts with command-line overrides or runs offline configuration validation, keep overrides protected from delayed stored-configuration replays using a started-then-stopped snapshot manager at runtime and run full component construction checks offline without opening sockets, rather than exposing startup to watcher races or skipping component validation until live boot.
- When an existing deployment restarts over a persisted store or loads an older flow file containing legacy graph component output blocks, remove those obsolete output entries automatically during startup migration using compare-and-swap updates while preserving all unrelated customized settings and keeping the configuration version unchanged, rather than overwriting the entire persisted store or breaking restarts on older data directories.
- When the host boots with the upgraded engine, register and keep the built-in dead-letter observer enabled by default alongside a larger embedded broker pending buffer for warm restarts, rather than disabling parked-message visibility by default and requiring operators to opt back in manually.

Track: design (touches the host boot path, persisted JetStream KV upgrade path, offline composition validation, and `openspec/specs/host-runtime/spec.md`).
Issue: #117
Author: gemini (gemini-4-neon, high)
Approved-by:

## Why

`bbops` pins `github.com/c360studio/semengine v0.1.0-alpha.7` (`go 1.26.11`), while `#112` (PR `#115`) requires socket-level `http_host` binding scheduled upstream as `v0.1.0-alpha.17.1`. Upgrading directly from `v0.1.0-alpha.7` to the already-published `v0.1.0-alpha.17` fails runtime boot and offline validation due to engine changes across `v0.1.0-alpha.8..v0.1.0-alpha.17`: `ConfigManager.Started()` enforcement in `ComponentManager`, `ports.outputs` rejection in `graph-ingest` and `graph-index`, the default-on `max-delivery-observer` service, embedded NATS `MaxPending` headroom, and `go 1.26.12`. Landing this migration on `main` isolates the engine upgrade from `#112`.

## What changes

- Bump Go to `1.26.12` and `github.com/c360studio/semengine` to `v0.1.0-alpha.17` (`ab14cda4fedca50758d6353bac5638661f53ab4f`) in `go.mod`, `go.sum`, `THIRD_PARTY_NOTICES`, and version prose while modifying zero gate files.
- Satisfy `v0.1.0-alpha.10+` `ConfigManager` startup checks in `internal/host/runtime.go` (preserving immutable CLI listener overrides and aligning `EnsureStreams` with effective config) and `internal/host/config.go` (keeping offline `-validate` socket-free with full component validation).
- Remove `ports.outputs` from `graph-ingest` and `graph-index` in `configs/bbops.json` and extend `migratePersistedFlow` and `upgradeLegacyFlowInMemory` so legacy persisted KV stores and `-config` files upgrade cleanly without clobbering unrelated settings.
- Register `max-delivery-observer` in `newBootServiceRegistry`, set `MaxPending` to `512 MiB` in `startEmbeddedNATS`, and add independent-oracle unit, persisted-KV upgrade, and `ateam mutate` tests under `task verify`.

## Capabilities and impact

Updates `openspec/specs/host-runtime/spec.md`. Zero new third-party dependencies beyond the `semengine` upgrade and its transitive Go updates, zero gate files modified, zero UI changes, and full `PROVENANCE.md` clean-room compliance.
