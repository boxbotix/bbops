## ADDED Requirements

### Requirement: Default loopback WebSocket binds and opt-in Prometheus metrics listener
In the embedded default configuration (`configs/bbops.json`), `telemetry-websocket` (`:8081`) and `graph-websocket` (`:8082`) SHALL bind strictly to `127.0.0.1` unless overridden via `-bind-host` or `-config`, and `services.metrics` (`:9090`) SHALL be disabled (`enabled: false`) unless opted into via `-metrics-port <port>` (`1024..65535`) or `-config`. `host.StartEphemeral` SHALL preserve a disabled `services.metrics` state when `Overrides.MetricsPort == 0`.

#### Scenario: Default configuration binds internal WebSockets on loopback and leaves metrics off
- **WHEN** `bbops` loads or boots the embedded default configuration without `-bind-host` or `-metrics-port` overrides
- **THEN** `telemetry-websocket` and `graph-websocket` bind on `127.0.0.1` (not `0.0.0.0` or `::`), same-origin `/ws/telemetry` and `/ws/graph` on `:8080` (directly and via `ui/Caddyfile` default `BACKEND_HOST` routing) stream normally once ready, `Endpoints().MetricsPort` is `0`, and zero listener binds `:9090`

#### Scenario: Explicit metrics-port and bind-host flags opt into metrics and custom WebSocket binds
- **WHEN** `bbops` is configured or booted with `-metrics-port <port>` (`1024..65535`) and optional `-bind-host <host>`
- **THEN** `ApplyPortOverrides` enables `services.metrics` on `<port>`, `StartEphemeral` excludes `<port>` when selecting ephemeral TCP ports, `GET http://127.0.0.1:<port>/metrics` serves Prometheus metrics until shutdown, and `telemetry-websocket`, `graph-websocket`, and `mavlink-ingest` apply `<host>`

