## Context

- **Toolchain & provenance (`go.mod:3,7`, `THIRD_PARTY_NOTICES:25-28`, `AGENTS.md:7`, `internal/host/config.go:98`, `openspec/specs/host-runtime/spec.md:4`):** `bbops` upgraded from `go 1.26.11` / `semengine v0.1.0-alpha.7` to `go 1.26.12` / `semengine v0.1.0-alpha.17.1` (`18b72f8cdee46f8142549ad7306c28183625e047`, resolving `C360Studio/semengine#1018`). CI reads `go-version-file: go.mod`, so zero gate files change.
- **Runtime boot & `BootConfig` boundary (`internal/host/runtime.go:181-265,355-462`, `internal/host/config_test.go:1180-1285`):** `bbops` enforces immutable CLI listener overrides even when KV edits or bucket wipes arrive after snapshot capture while keeping live `cfgMgr` on `ServiceManager` for `/health` watch-loss detection and `/services` desired state. `semengine v0.1.0-alpha.17.1` supplies `service.Dependencies.BootConfig *config.Config`, letting `NewComponentManager` and `NewMetrics` read the detached boot snapshot while verifying `deps.Manager.Started()` and matching `Platform` with zero second storage arbitration or KV writes.
- **Offline validation (`internal/host/config.go`, `internal/host/config_test.go`):** `validateServiceCompositionOffline` runs without NATS or sockets, so `cfgMgr.Started()` is always `false`. Reusing `service.ResolveServiceConfigs`, `service.RegisterAll`, `service.Manager.ConfigureFromServices` (non-`component-manager`), strict `ComponentManagerConfig` decoding, and `compReg.CreateComponent` with `component.AsLifecycleComponent(comp).Initialize()` mirrors live startup admission offline.
- **Graph component outputs & greenfield pre-beta scope (`configs/bbops.json`, `internal/host/{runtime,config}.go`):** `v0.1.0-alpha.13+` rejects `ports.outputs` on `graph-ingest` and `graph-index`. Per the owner's explicit greenfield ruling (`#issuecomment-7770732328`, `#issuecomment-7770732849`: *"we are greenfield and can break and fix when semengine changes. no migration support is expected until we get to beta."*), pre-beta persisted-KV and legacy flow-file rewriting machinery is removed rather than maintained.
- **Built-in services & embedded NATS (`internal/host/runtime.go`):** Registering built-in services via `service.RegisterAll` enables `max-delivery-observer` by default over fixed stream `MAX_DELIVERY_EVENTS` (preserving opt-out), and `startEmbeddedNATS` sets `MaxPending` to `512 MiB` (`docs/boot.md:64-76`).

## Goals / Non-Goals

- **Goals:** Upgrade `bbops` to `semengine v0.1.0-alpha.17.1` and `go 1.26.12`; pass the captured effective boot snapshot via `service.Dependencies.BootConfig` while keeping live `cfgMgr` active with zero second storage arbitration or KV writes; run full offline service and component factory/`Initialize` validation without sockets; remove `ports.outputs` from `configs/bbops.json` and delete all pre-beta persisted-KV / legacy-flow migration shims so stale stores or files fail closed under standard validation; enable `max-delivery-observer` and `512 MiB` `MaxPending`; pass `ateam mutate` and `task verify`.
- **Non-Goals:** Pre-beta persisted-KV or legacy flow-file migration/rewriting shims (deferred until beta per owner ruling); adding `http_host` socket binding (`#112`); adopting optional `composition/cli` verbs or spatial/temporal/rule processors; modifying gate files or UI code.

## Decisions

### Decision 1: Upstream Boot-Snapshot Consumption & Offline Validation with Lifecycle Admission (`internal/host/{runtime,config}.go`)

- **Option A (Consume `service.Dependencies.BootConfig` on `v0.1.0-alpha.17.1` — Recommended, ruled in OQ1 `#issuecomment-7749045066`):**
  - *Runtime (`internal/host/runtime.go`):* Start `cfgMgr` once, capture `effectiveCfg := cfgMgr.GetConfig().Get()` once after identity arbitration, apply process-only CLI `PortOverrides` and server version solely to `effectiveCfg`, validate offline, call `EnsureStreams(ctx, effectiveCfg)`, register all built-in services via `service.RegisterAll`, and pass `BootConfig: effectiveCfg.Clone()` alongside live `Manager: cfgMgr` in `service.Dependencies` (removing `bootCfgMgr` and `newBootServiceRegistry`). Constructing services performs zero storage arbitration or KV writes.
  - *Offline (`internal/host/config.go`):* Reuse `service.ResolveServiceConfigs`, `service.RegisterAll`, and `service.Manager.ConfigureFromServices` for non-`component-manager` services, strictly decode `service.ComponentManagerConfig`, and verify every enabled component in sorted order via `compReg.CreateComponent` with configured platform, shared `newHostPayloadRegistry()`, and the `component.AsLifecycleComponent(comp).Initialize()` callback plus `composition.Analyze` — without starting services or opening sockets.
  - *Cost & Blast Radius:* Minimal, zero-race override immutability and live `/health`/`/services` supervision with zero second storage arbitration.
  - *Forecloses:* Running a second `config.Manager.Start`, watcher races on CLI overrides, or local `ComponentManager` forks.
- **Option B (Fork `ComponentManager` locally in `bbops`):** Duplicates upstream lifecycle, composition, HTTP, and OpenAPI wiring and breaks `Runtime.checkLiveReadiness`'s `*service.ComponentManager` contract.
- **Adopter Seam:** `host.Start`, `host.StartEphemeral`, `host.PrepareConfig`, and `host.ValidateOffline` keep identical signatures and `-validate` exit contracts.

### Decision 2: Greenfield `ports.outputs` Cleanup & Removal of Pre-Beta Migration Machinery (`configs/bbops.json`, `internal/host/{runtime,config}.go`)

- **Option A (Update `configs/bbops.json` and delete all pre-beta persisted-KV / legacy-flow migration machinery — Recommended, per owner greenfield ruling `#issuecomment-7770732328`, `#issuecomment-7770732849`):** Remove `ports.outputs` from `graph-ingest` and `graph-index` in `configs/bbops.json` (keeping `"version": "1.0.0"`). Delete `migratePersistedFlow`, `reconcileMigratedComponentsAtSnapshot`, `upgradeLegacyFlowInMemory`, `stripLegacyGraphOutputs`, `validateLegacyGraphOutputs`, `patchLegacyGraphOutputsEnvelope`, and all raw-JSON legacy migration shims and test hooks (`beforeMigrationRead`, `beforeMigrationCreate`, `beforeMigrationUpdate`). Standard `LoadConfig` / `PrepareConfig` / `ValidateOffline` / `Start` admit valid `v0.1.0-alpha.17.1` configs and persisted stores directly, while stale pre-`v0.1.0-alpha.17.1` stores or legacy `-config` files fail closed with SemEngine's validation errors without rewriting KV entries or disk files in place.
  - *Cost & Blast Radius:* Deletes ~450 LOC of complex pre-beta JSON rewriting shims from `internal/host/{runtime,config}.go` and aligns strictly with the owner's greenfield pre-beta policy; eliminates persistent-KV rewrite data-loss surface entirely.
  - *Forecloses:* Automatic in-place upgrade of pre-`v0.1.0-alpha.17.1` data directories or saved legacy flow files (expected to be reset/updated pre-beta).
- **Option B (Maintain and recursively harden pre-beta KV and file JSON-rewriting migration shims):** Rejected by the owner's greenfield ruling; adds high maintenance and recursive duplicate-key rewrite risk before beta schema stability.
- **Adopter Seam:** Fresh boots and valid `v0.1.0-alpha.17.1` stores/files boot cleanly preserving operator settings; stale pre-`v0.1.0-alpha.17.1` data directories or flow files fail closed cleanly without modifying KV or disk.

### Decision 3: `max-delivery-observer` Default Activation, Embedded NATS `MaxPending`, and Toolchain Sync (`internal/host/runtime.go`, `go.mod`, `THIRD_PARTY_NOTICES`)

- **Option A (Keep `"max-delivery-observer"` enabled by default via `service.RegisterAll` + `MaxPending: 512 MiB` + `go 1.26.12` — Recommended):** Register all built-in services via `service.RegisterAll` (keeping `max-delivery-observer` enabled over fixed `MAX_DELIVERY_EVENTS` while honoring `"max-delivery-observer": {"enabled": false}` opt-out), set `MaxPending: 512 * 1024 * 1024` in `startEmbeddedNATS`, and bump `go 1.26.12` + `semengine v0.1.0-alpha.17.1` with zero gate file edits.
  - *Cost & Blast Radius:* ~10 LOC in `internal/host/runtime.go` plus dependency/notice updates.
  - *Forecloses:* Silent JetStream message parking and `64 MiB` slow-consumer drops on warm restarts.
- **Option B (Disable `"max-delivery-observer"` in `configs/bbops.json`):** Blinds operators to parked JetStream messages by default.
- **Adopter Seam:** Embedded-NATS deployments get `512 MiB` replay headroom and parked-message observability automatically; external `-nats-url` operators can opt out via `"max-delivery-observer": {"enabled": false}`.

## Risks / Trade-offs

- **Pre-beta breaking upgrade on stale data dirs:** Operators with pre-`v0.1.0-alpha.17.1` local JetStream data directories or saved `-config` files receive a fail-closed startup error until they remove obsolete `ports.outputs` or reset the pre-beta data directory (explicitly accepted by the owner's greenfield ruling until beta).

## Migration Plan

1. Obtain proposal/design judge approval at the revised greenfield digest (`proposal.md`, `design.md`, `specs/host-runtime/spec.md`).
2. Delete the pre-beta migration shims and hooks from `internal/host/{runtime,config}.go`, replace migration tests with focused fail-closed and `BootConfig` tests, verify with `ateam mutate` (`detection`) and full `task verify`, and archive after approving review.

## Open Questions

None beyond proposal approval (`OQ1` ruled in `#issuecomment-7749045066`; greenfield pre-beta scope ruled by owner in `#issuecomment-7770732328` / `#issuecomment-7770732849`; `Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, and 3A unless another option is named).
