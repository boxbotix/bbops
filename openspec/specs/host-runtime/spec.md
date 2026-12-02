# host-runtime Specification

## Purpose
Defines the `bbops` standalone Go host binary CLI contract, embedded NATS/JetStream and `semengine` (`v0.1.0-alpha.7`) SKG runtime lifecycle, ADR-115 GraphQL and dual `output/websocket` streaming planes, and Svelte 5 COP/GCS shell bootstrap invariants.
## Requirements
### Requirement: Host CLI version and flag entrypoint
The `bbops` host binary SHALL parse CLI flags cleanly without panicking, print a deterministic `bbops <version> (<commit>)` line to stdout and return exit code `0` when `-version` is passed, validate the resolved `semengine` configuration and component composition offline and return exit code `0` without binding network listeners when `-validate` is passed, boot the host runtime until context cancellation or termination signal when invoked for execution, and return exit code `2` with diagnostic output on stderr when unknown flags or unexpected positional arguments are supplied.

#### Scenario: Version flag prints release identity and exits zero
- **WHEN** `run` is invoked with `["-version"]`
- **THEN** it writes `bbops <version> (<commit>)\n` to stdout, writes nothing to stderr, and returns exit code `0`

#### Scenario: Validate flag checks SemEngine configuration and composition offline
- **WHEN** `run` is invoked with `["-validate"]`
- **THEN** it validates the default or `-config` flow document and `semengine/composition` graph without starting NATS or HTTP listeners and returns exit code `0`

#### Scenario: Unknown CLI flag or positional argument returns exit code two
- **WHEN** `run` is invoked with an unknown flag such as `["-unknown-flag"]` or an unexpected positional argument such as `["extra"]`
- **THEN** it writes diagnostic output to stderr, writes nothing to stdout, and returns exit code `2`

### Requirement: Svelte 5 COP shell bootstrap metadata
The `ui/` SvelteKit 2 + Svelte 5 Runes shell SHALL expose typed multi-domain UXS vehicle descriptors (`Quadcopter`, `Rover`, `SurfaceBoat`) and deterministic banner formatting without runtime dependencies on legacy `semlink` or `semops` packages.

#### Scenario: Supported UXS domains enumerate Quadcopter, Rover, and SurfaceBoat
- **WHEN** the UI bootstrap module enumerates supported UXS domains and formats the shell banner for a release string
- **THEN** it returns the ordered tuple `["Quadcopter", "Rover", "SurfaceBoat"]` and formats `bbops COP/GCS (<version>) — Quadcopter · Rover · SurfaceBoat`

### Requirement: Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
The `bbops` host runtime SHALL start an embedded NATS server with JetStream enabled (unless an external `-nats-url` is configured), ensure the `ENTITY` stream on `entity.>` with explicit finite `max_age`, `max_bytes`, and `discard: "old"` retention, enforce `ENTITY_STATES` KV single-revision compaction (`History: 1`, `RetentionNoLifecycle`), compose the external MAVLink v2 UDP ingest adapter alongside `processor/graph-ingest` (`WriteOwnerOnly`), `processor/graph-index` (`coalesce_ms: 500`), `processor/graph-query`, and `processor/graph-lexical` (with CLI and ephemeral loopback UDP port override support so concurrent host instances never collide on `:14550`), gate readiness on startup completion so `graph-ingest`, query responders, and enabled ingest listeners are active before ready probes succeed, and shut down all services, UDP/WebSocket listeners, and embedded NATS cleanly on context cancellation.

#### Scenario: Readiness succeeds only after embedded NATS and graph-ingest pipeline boot
- **WHEN** `bbops` boots in-process on ephemeral loopback TCP/UDP ports (`1024..65535`) with a temporary JetStream data directory
- **THEN** readiness and health probes report ready (`200`), `ENTITY` stream carries finite `max_age`/`max_bytes` with `discard: "old"`, `ENTITY_STATES` KV is configured with `History: 1`, the resolved MAVLink UDP endpoint is bound without colliding across concurrent instances, and canceling the host context stops `ServiceManager`, the UDP ingest adapter, and embedded NATS cleanly

### Requirement: ADR-115 GraphQL front door and dual output/websocket streaming planes
The `bbops` host runtime SHALL mount `gateway/graph-gateway` at `POST /graph-gateway/graphql` on the `ServiceManager` HTTP front door (serving `entity`, `entitiesByPrefix`, `entitiesByPredicate`, and `pathSearch`), expose `output/websocket` instance #1 (`kind: "nats"`, `bbops.telemetry.>`) delivering uncoalesced frames with 256-frame drop-oldest per-client buffering, expose `output/websocket` instance #2 (`kind: "kv-watch"`, `ENTITY_STATES`) sharing a single `pkg/graphview.View` (`250 ms` = 4 Hz coalesced `put` snapshot followed by `synced` and live deltas) without using `/message-logger/kv/{bucket}/watch` debug SSE, route same-origin WebSocket upgrades on `/ws/telemetry` and `/ws/graph` at the HTTP front door once runtime readiness is admitted (`503` prior to readiness) so compiled `ui/build` assets connect without external proxy processes, and serve static `ui/build` assets without shadowing reserved SemEngine or `/ws/*` routes.

#### Scenario: Entity ingest flows to SKG WebSocket snapshot/sync and GraphQL query while telemetry streams uncoalesced
- **WHEN** a running `bbops` instance ingests a test entity on `entity.>` and receives a JSON frame on `bbops.telemetry.test`
- **THEN** WebSocket #2 (`ENTITY_STATES`) delivers `put` and `synced` frames for the entity, `POST /graph-gateway/graphql` returns the entity state, and WebSocket #1 (`bbops.telemetry.>`) delivers the uncoalesced `data` frame for `bbops.telemetry.test`

#### Scenario: Standalone HTTP front door serves compiled COP UI and upgrades same-origin WebSocket routes when ready
- **WHEN** `bbops` boots with a compiled `ui/build` directory and clients request `/ws/telemetry` and `/ws/graph` on the `ServiceManager` HTTP front door before and after readiness
- **THEN** pre-ready requests to `/`, `/ws/telemetry`, and `/ws/graph` return `503 Service Unavailable`, and post-ready WebSocket upgrades on `ws://<http-host>/ws/telemetry` and `ws://<http-host>/ws/graph` stream `bbops.telemetry.>` frames and `ENTITY_STATES` `put`/`synced` frames identically to the underlying `output/websocket` listeners while `/` serves `ui/build/index.html`

### Requirement: Read-only SKG lexical and neural search HTTP bridge
The `bbops` host runtime SHALL expose `POST /graph-gateway/search` on the `ServiceManager` HTTP front door gated on runtime readiness (`503 Service Unavailable` prior to readiness; `405 Method Not Allowed` on non-`POST`), strictly decoding bounded JSON requests (`<= 64 KiB`, unknown fields rejected) for only the four read-only `semengine` query verbs (`globalSearch`, `localSearch`, `semantic`, and `similar`) and forwarding them over NATS `graph.query.<verb>` using `semengine/graph` request/response contracts with zero reachability to `graph.mutation.>` or MAVLink actuation subjects.

#### Scenario: Lexical globalSearch and localSearch return indexed SKG matches while pre-ready and malformed requests fail closed
- **WHEN** `bbops` ingests UXS vehicle and external contact entities into `ENTITY_STATES` and clients send `POST /graph-gateway/search` before readiness, with non-`POST` methods or unknown verbs/fields, and after readiness with valid `globalSearch` and `localSearch` payloads
- **THEN** pre-ready calls return `503 Service Unavailable`, non-`POST` calls return `405 Method Not Allowed`, unknown verbs or fields return `400 Bad Request` without publishing to NATS, and valid post-ready `globalSearch`/`localSearch` requests return the `graph.QueryResponse` lexical matches, `indexed_revision`, and `damaged_entities` metadata from `graph-query` / `graph-lexical`

#### Scenario: Neural semantic and similar requests surface structured not_enabled refusals when embeddings are disabled
- **WHEN** `bbops` runs with `graph-query.config.embedding_enabled: false` and a client sends a valid `POST /graph-gateway/search` request for `semantic` or `similar`
- **THEN** the bridge forwards the typed request to `graph.query.semantic` or `graph.query.similar` and returns `graph-query`'s structured `not_enabled` refusal deterministically without `500` panics or connection drops

### Requirement: Default loopback WebSocket binds and opt-in Prometheus metrics listener
In the embedded default configuration (`configs/bbops.json`), `telemetry-websocket` (`:8081`) and `graph-websocket` (`:8082`) SHALL bind strictly to `127.0.0.1` unless overridden via `-bind-host` or `-config`, and `services.metrics` (`:9090`) SHALL be disabled (`enabled: false`) unless opted into via `-metrics-port <port>` (`1024..65535`) or `-config`. `host.StartEphemeral` SHALL preserve a disabled `services.metrics` state when `Overrides.MetricsPort == 0`.

#### Scenario: Default configuration binds internal WebSockets on loopback and leaves metrics off
- **WHEN** `bbops` loads or boots the embedded default configuration without `-bind-host` or `-metrics-port` overrides
- **THEN** `telemetry-websocket` and `graph-websocket` bind on `127.0.0.1` (not `0.0.0.0` or `::`), same-origin `/ws/telemetry` and `/ws/graph` on `:8080` (directly and via `ui/Caddyfile` default `BACKEND_HOST` routing) stream normally once ready, `Endpoints().MetricsPort` is `0`, and zero listener binds `:9090`

#### Scenario: Explicit metrics-port and bind-host flags opt into metrics and custom WebSocket binds
- **WHEN** `bbops` is configured or booted with `-metrics-port <port>` (`1024..65535`) and optional `-bind-host <host>`
- **THEN** `ApplyPortOverrides` enables `services.metrics` on `<port>`, `StartEphemeral` excludes `<port>` when selecting ephemeral TCP ports, `GET http://127.0.0.1:<port>/metrics` serves Prometheus metrics until shutdown, and `telemetry-websocket`, `graph-websocket`, and `mavlink-ingest` apply `<host>`
