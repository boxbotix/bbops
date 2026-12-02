# Proposal: Bind internal WebSocket listeners to loopback and disable LAN metrics by default

Track: `design` (adds a `host-runtime` Requirement and touches embedded boot configuration `configs/bbops.json` and boot helper `internal/host/runtime.go`)
Addresses: #64
Author: `gemini` (`gemini-4-carbon`, `default`)
Approved-by: coby (2026-12-02) sha256:c5b60a7043e9

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **When starting the host with default settings or opening an existing local data directory:** raw internal streaming listeners bind only to the local machine and the unauthenticated diagnostics telemetry listener stays off unless requested by a startup flag, while existing saved operator settings in a prior data directory remain untouched rather than overwritten.
- **When starting an ephemeral test or harness instance without an explicit diagnostics port override:** the helper preserves the configured enabled state of the diagnostics listener instead of turning it on implicitly, while tests that scrape diagnostics counters opt in with an explicit port.

## Why

While `mavlink-ingest` (`127.0.0.1:14550`) and embedded NATS (`127.0.0.1:4222`) default to loopback, `configs/bbops.json` currently binds unauthenticated `telemetry-websocket` (`:8081`) and `graph-websocket` (`:8082`) on `0.0.0.0` (`C360Studio/semengine#822`) and enables Prometheus `metrics` (`:9090`), which `semengine/metric` binds on `0.0.0.0:9090` (`C360Studio/semengine#861`). Because `service-manager` (`:8080`) already proxies `/ws/telemetry` and `/ws/graph` same-origin (`internal/host/ui.go:43-55`), neither raw WebSocket port nor `:9090` should be LAN-exposed on default boot.

## What Changes

- Default `telemetry-websocket` (`:8081`) and `graph-websocket` (`:8082`) output `host` in `configs/bbops.json:277,308` to `"127.0.0.1"` while preserving `-bind-host` overrides (`internal/host/config.go:261-281`).
- Default `services.metrics.enabled` in `configs/bbops.json:48` to `false`, preserving opt-in enablement via `-metrics-port <port>` (`internal/host/config.go:252-259`, `forceEnable: true`).
- Update `host.StartEphemeral` (`internal/host/runtime.go:354-389`) so `Overrides.MetricsPort == 0` no longer silently force-enables `metrics` when disabled in base/KV config, updating the two metrics-scraping integration tests (`internal/host/runtime_integration_test.go:828,1820`) and default-endpoint assertions (`internal/host/config_test.go:67-69,145-186`, `cmd/bbops/main_test.go:292-335`).
- Add spec-attributed unit/integration tests proving default loopback WebSocket binds, disabled default `:9090` metrics, `-bind-host` overrides, and `-metrics-port` opt-in.

Out of scope: Adding `http_host` / `metrics.host` inside `semengine` (`C360Studio/semengine#861`) or WebSocket auth hooks (`C360Studio/semengine#822`).

## Capabilities

### Modified Capabilities
- `host-runtime`: locks default `output/websocket` binds (`:8081`, `:8082`) to `127.0.0.1` and keeps Prometheus `metrics` (`:9090`) disabled by default unless enabled via config or `-metrics-port <port>`.

## Impact

- `configs/bbops.json`, `internal/host/runtime.go`, `internal/host/config_test.go`, `internal/host/runtime_integration_test.go`, `cmd/bbops/main_test.go`, `openspec/specs/host-runtime/spec.md`.
