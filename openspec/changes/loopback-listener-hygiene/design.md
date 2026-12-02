## Context

- `configs/bbops.json:10-13` and `configs/bbops.json:71-73` bind embedded NATS (`127.0.0.1:4222`) and `mavlink-ingest` (`127.0.0.1:14550`) to loopback, whereas `configs/bbops.json:277-279` (`telemetry-websocket`) and `configs/bbops.json:308-310` (`graph-websocket`) set `"host": "0.0.0.0"`, exposing unauthenticated `output/websocket` streams on all interfaces (`C360Studio/semengine#822`).
- `internal/host/ui.go:43-55` already reverse-proxies same-origin `/ws/telemetry` and `/ws/graph` on `service-manager` (`:8080`) using `ResolvedEndpoints` (`internal/host/config.go:675-679`), so browser clients never dial `:8081` or `:8082` directly.
- `configs/bbops.json:47-53` sets `"metrics": {"enabled": true, "config": {"port": 9090, "path": "/metrics"}}`. In `semengine v0.1.0-alpha.7`, `metric.Server` binds `":<port>"` (`0.0.0.0`) with no `host` option (`C360Studio/semengine#861`).
- `internal/host/config.go:245-259` (`ApplyPortOverrides`) disables `metrics` when `MetricsPort < 0` and calls `patchJSONField(cfg.Services, "metrics", "port", overrides.MetricsPort, true)` (`internal/host/config.go:538-560`) when `MetricsPort > 0`, which sets `entry.Enabled = true` (`forceEnable: true`).
- `internal/host/runtime.go:354-389` (`StartEphemeral`) currently sets `tryOpts.Overrides.MetricsPort = ports[3]` whenever `tryOpts.Overrides.MetricsPort == 0` (`internal/host/runtime.go:369-371`), which silently force-enables `metrics` on `0.0.0.0:<ephemeral>` even if `configs/bbops.json` disables `metrics`.
- `configs/bbops.json:2` sets `"version": "1.0.0"`, and `internal/host/runtime.go:147-181` preserves existing operator KV customizations in `.bbops/data/jetstream` when `file.Version == kv.Version` (tested in `internal/host/runtime_integration_test.go:1778-1865`).

## Goals / Non-Goals

**Goals:**
- Bind `telemetry-websocket` (`:8081`) and `graph-websocket` (`:8082`) to `"127.0.0.1"` by default in `configs/bbops.json` while keeping `-bind-host` overrides functional.
- Disable `metrics` (`:9090`) by default in `configs/bbops.json` (`"enabled": false`) while keeping `-metrics-port <port>` (`1024..65535`) as one-flag opt-in enablement.
- Make `StartEphemeral` honor `metrics.enabled` when `Overrides.MetricsPort == 0` so integration tests exercise real default listener exposure.

**Non-Goals:**
- Patching `semengine`'s `service-manager` (`:8080`) or `metric.Server` (`:9090`) bind-host schemas in this repo (tracked upstream in `C360Studio/semengine#861`).
- Adding custom WebSocket authentication wrappers ahead of `C360Studio/semengine#822`.

## Decisions

### Decision 1: Lock default `configs/bbops.json` listeners without bumping `version` or rewriting persisted KV stores

- **Option A (Recommended): Set `"host": "127.0.0.1"` on both WebSocket outputs (`configs/bbops.json:277,308`) and `"enabled": false` on `metrics` (`configs/bbops.json:48`) while keeping `"version": "1.0.0"` (`configs/bbops.json:2`).**
  - *Cost:* 3 lines in `configs/bbops.json`; zero KV migration code in `internal/host/runtime.go:851-920`.
  - *Blast radius:* Fresh `.bbops/data` directories, stateless runs, and `-validate`; existing persisted `.bbops/data` KV stores keep their saved settings intact (`internal/host/runtime_integration_test.go:1778-1865`) and can pass `-bind-host 127.0.0.1 -metrics-port -1` or clear `.bbops/data`.
  - *Forecloses:* Automatically rewriting `services.metrics` or `components.*-websocket` inside pre-existing `1.0.0` JetStream KV directories on restart.
- **Option B: Bump `"version"` in `configs/bbops.json:2` to `"1.0.1"` or add heuristic KV mutation in `migratePersistedFlow`.**
  - *Cost:* Extra migration state/fingerprinting in `internal/host/runtime.go` plus upgrade race tests.
  - *Blast radius:* Risks clobbering legitimate operator KV customizations (`metrics.config.path`, custom WS paths/ports) on warm restart.
  - *Forecloses:* Zero-touch preservation of operator-edited `1.0.0` KV entries.

### Decision 2: Keep `StartEphemeral` neutral on `MetricsPort == 0`

- **Option A (Recommended): Remove the unconditional `if tryOpts.Overrides.MetricsPort == 0 { tryOpts.Overrides.MetricsPort = ports[3] }` override in `internal/host/runtime.go:369-371` (allocating 3 loopback TCP ports unless `MetricsPort` needs allocation) and pass an explicit ephemeral `MetricsPort` in the two tests that scrape `/metrics` (`internal/host/runtime_integration_test.go:828,1820`).**
  - *Cost:* Small edit in `internal/host/runtime.go:360-372` and explicit `MetricsPort` in 2 integration tests (`internal/host/runtime_integration_test.go:828,1820`).
  - *Blast radius:* Test/E2E callers of `StartEphemeral` (`internal/host/*_test.go`, `internal/e2eharness/harness.go:378`); production `cmd/bbops/main.go:83` calls `host.Start` directly.
  - *Forecloses:* Calling `StartEphemeral` with a custom `-config` that sets `metrics.enabled = true` on fixed `:9090` concurrently without specifying `Overrides.MetricsPort`.
- **Option B: Keep `StartEphemeral` force-setting `MetricsPort = ports[3]` whenever `MetricsPort == 0`.**
  - *Cost:* Zero edits in `internal/host/runtime.go` or existing integration tests.
  - *Blast radius:* `StartEphemeral(ctx, Options{}, ...)` diverges from `host.Start(ctx, Options{})` and continues binding `0.0.0.0:<ephemeral>` during tests unless callers pass `MetricsPort: -1`.
  - *Forecloses:* Verifying default disabled-metrics behavior directly via `StartEphemeral(ctx, Options{}, ...)`.

**Adopter seam:** Operators booting `bbops` with no flags get loopback-only `:8081/:8082` (`127.0.0.1`), same-origin UI + `/ws/*` on `:8080`, and no `:9090` listener; operators wanting Prometheus scraping pass `-metrics-port 9090` (or set `"metrics": {"enabled": true}` in `-config`), and operators wanting LAN raw WS access pass `-bind-host 0.0.0.0`. Callers doing nothing stay protected from LAN `:8081/:8082/:9090` exposure.

## Risks / Trade-offs

- **`:8080` and opt-in `:9090` still bind `0.0.0.0` in `semengine v0.1.0-alpha.7`:** Mitigated by disabling `:9090` by default here and tracking optional `host` config in `C360Studio/semengine#861`.
- **Existing local `.bbops/data` dev directories:** Retain previously persisted `1.0.0` KV entries until `-bind-host 127.0.0.1 -metrics-port -1` is passed or `.bbops/data` is recreated.

## Migration Plan

1. Obtain owner `Approved-by:` digest on `proposal.md` + `design.md` (`task spec:queue`) and clear `Hold: OPEN-Q` in `tasks.md`.
2. Update `configs/bbops.json`, `internal/host/runtime.go`, `cmd/bbops/main.go` flag help text if needed, `openspec/specs/host-runtime/spec.md`, and Go unit/integration tests; run `ateam mutate` and `task verify`.
3. After cross-provider `Verdict: APPROVE`, archive `openspec/changes/loopback-listener-hygiene/` in one docs-only commit and arm squash auto-merge.

## Open Questions

- **Q1 [Owner Ruling Required]:** Approve Decision 1 Option A (loopback `:8081/:8082` + disabled `:9090` in `configs/bbops.json` without bumping `version`) and Decision 2 Option A (`StartEphemeral` preserves `MetricsPort == 0` disabled state)? **Recommended:** Yes — approve Option A for both decisions at the `task spec:queue` digest.
