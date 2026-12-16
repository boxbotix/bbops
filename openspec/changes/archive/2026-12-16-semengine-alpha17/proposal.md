# Upgrade embedded SemEngine from v0.1.0-alpha.7 to v0.1.0-alpha.17.1

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the host starts with command-line overrides or runs offline configuration validation, capture the effective boot configuration once after identity arbitration and pass that snapshot to service constructors through the upstream engine boot-snapshot input (preserving started-manager and identity checks, keeping the live manager active for health and desired state, and performing no extra storage arbitration or writes), and run full framework service and component validation including lifecycle initialization offline without starting services or opening sockets.
- Because the project is greenfield before beta, remove the obsolete graph component output blocks from the shipped default flow configuration and delete all pre-beta persisted-store and legacy flow-file migration code so that when startup version arbitration selects an incompatible stored configuration (equal or higher stored flow version), startup refuses boot leaving stored entries intact, while a newer flow file replaces older stored entries during startup arbitration and invalid explicit flow files fail validation without writing to disk.
- When the host boots with the upgraded engine, register and keep the built-in dead-letter observer enabled by default alongside a larger embedded broker pending buffer for warm restarts, rather than disabling parked-message visibility by default and requiring operators to opt back in manually.

Track: design (touches the host boot path, configuration validation, and `openspec/specs/host-runtime/spec.md`).
Issue: #117
Author: gemini (gemini-4-neon, high)
Approved-by: cglusky (2026-12-16) sha256:bf64b2d4f4a9

## Why

`bbops` pinned `github.com/c360studio/semengine v0.1.0-alpha.7` (`go 1.26.11`), while `#112` (PR `#115`) needs socket-level `http_host` binding shipped in `v0.1.0-alpha.17.1` alongside the upstream `BootConfig` snapshot input (`C360Studio/semengine#1018`). Upgrading requires consuming `BootConfig`, removing obsolete `ports.outputs` from `graph-ingest`/`graph-index` in `configs/bbops.json`, enabling default-on `max-delivery-observer`, raising embedded NATS `MaxPending` to `512 MiB`, and bumping to `go 1.26.12`. Per the owner's greenfield pre-beta ruling (`#issuecomment-7770732328`, `#issuecomment-7770732849`), no pre-beta migration shims are expected until beta.

## What changes

- Bump Go to `1.26.12` and `github.com/c360studio/semengine` to `v0.1.0-alpha.17.1` (`18b72f8cdee46f8142549ad7306c28183625e047`) in `go.mod`, `go.sum`, `THIRD_PARTY_NOTICES`, and version prose while touching zero gate files.
- Capture the effective boot configuration after identity arbitration in `internal/host/runtime.go`, pass `BootConfig: effectiveCfg.Clone()` alongside live `Manager: cfgMgr` (zero second storage arbitration or KV writes), call `service.RegisterAll`, align `EnsureStreams` with effective config, and reuse framework service checks plus component factory and lifecycle `Initialize` checks offline without sockets in `internal/host/config.go`.
- Remove `ports.outputs` from `graph-ingest` and `graph-index` in `configs/bbops.json` and delete all pre-beta persisted-KV and legacy-flow migration machinery (`migratePersistedFlow`, `reconcileMigratedComponentsAtSnapshot`, `upgradeLegacyFlowInMemory`, and raw-JSON legacy migration shims): incompatible stores selected by version arbitration (equal or higher stored version) fail closed leaving KV untouched, newer flow files replace lower-version stored entries during SemEngine startup arbitration, and explicit `-config` files fail validation without writing to disk.
- Enable `max-delivery-observer` by default (preserving opt-out), set `MaxPending` to `512 MiB` in `startEmbeddedNATS`, and keep focused independent-oracle, bucket-wipe, fail-closed, and `ateam mutate` tests under `task verify`.

## Capabilities and impact

Updates `openspec/specs/host-runtime/spec.md`. Zero new third-party dependencies beyond the `semengine` upgrade and transitive Go updates, zero gate files modified, zero UI changes, and full `PROVENANCE.md` clean-room compliance.
