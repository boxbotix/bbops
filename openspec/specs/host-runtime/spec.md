# host-runtime Specification

## Purpose
Defines the `bbops` standalone Go host binary CLI contract, embedded NATS/JetStream and `semengine` (`v0.1.0-alpha.17.1`) SKG runtime lifecycle, ADR-115 GraphQL and dual `output/websocket` streaming planes, and Svelte 5 COP/GCS shell bootstrap invariants.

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

### Requirement: Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
`internal/mocksitl` and `cmd/bbops-mock-sitl` SHALL provide a deterministic pure-Go `1..=25` vehicle `0xB1` MAVLink v2 (`0xFD`) UDP swarm (`Quadcopter`, `Rover`, `SurfaceBoat` with startup current `< 1.5 m/s` cruise) pinned to `bbstack` `c3227154686a562c3871e92086ff9cd938d947a9` covering `#0/#1/#31/#32/#33/#253`, `#42..#47/#51/#73` (`1..=128`), `#84` (`300 ms`), and `#76/#77` (`17`, `176`, `300`/`193`/`224`, `400` denial, `31010`), passing race and `20`-vehicle `20 Hz` soak checks.

#### Scenario: Synthetic swarm generator validates flags and runs closed-loop telemetry and actuation with bbops
- **WHEN** `internal/mocksitl` / `cmd/bbops-mock-sitl` spawns `1..=25` deterministic `Quadcopter`, `Rover`, and crabbing `SurfaceBoat` (`[0.5, 0.0] m/s` startup North current) peers against `bbops` and exercises WS #1, WS #2 `ENTITY_STATES`, GraphQL, `#84` teleop + `300 ms` deadman, raw `ARM_DISARM` `400` denial, `NAV_LOITER_UNLIM`, `0xB1` `DO_SET_MODE`, and `control.Service` positional `MAV_CMD_USER_1` (blackout, CRSF `1`/`0`, session-commanded drift, `disarm`/`arm`)
- **THEN** invalid vehicle counts (`< 1` or `> 25`) or malformed flags fail closed without panicking, spawned vehicles materialize `uxs.*` triples in `ENTITY_STATES` and GraphQL, `#84` setpoints move the vehicle and clamp after `300 ms` silence, and `#76` commands (`NAV_LOITER_UNLIM`, `0xB1` `DO_SET_MODE`, raw `400` denial, and `control.Service` `31010`) return attributable `#77` transitions without unintended disarm or commanded-drift loss (`#160`)
- **AND** cruising peers boot armed in `ModeAutonomousVelocity` (`AuthorityCompanionAutonomous`) on anchored orbits, transition to `ModeTeleopVelocity` (`AuthorityCompanionTeleop`) on `DO_SET_MODE` (`mode-teleop`) or authorized `#84` (reporting `#84` mode/clamp edges immediately), hold stationary (`vel == [0, 0, 0]`, retaining `crossCurrentNED`) on every `ModeHoldPosition` entry including blackout recovery, and re-anchor closed-form orbit from current `NED` on `DO_SET_MODE` (`mode-autonomous`) without `homeNED` jumps

#### Scenario: Explicit E2E peer overrides, MAVLink v2 signing, and test-control hooks unify e2eharness onto Swarm
- **WHEN** `internal/mocksitl` starts with `Config.Peers`, `Config.SigningKey`, or `Swarm.AddPeer` (`PeerSpec` specifying `SysID`, `Domain`, `LinkTier`, `Mode`, optional `NED`, `PoseLess`, and optional `Ingress`, alongside invalid IDs/counts/enums/coordinates, `PoseLess` vs disarmed colliding peers, and unsigned/wrong-key/replayed frames) and exercises link-tier, clock-lock, periodic-pause, dropped-ACK, local-kinematics, CRSF-override, and trunk-pull hooks
- **THEN** invalid creation inputs fail closed, startup derives `armed` (`Mode != ModeDisarmed`) and `authority` (`P3` autonomous, `P2` otherwise), `PoseLess` requires disarmed startup, omits `#31/#32/#33`, and denies targeted `#76` without state change while ordinary disarmed colliding `AddPeer` sockets remain command-capable, and signed peers count only verified accepted disarms and non-zero `#84` setpoints
- **AND** CRSF-override and trunk-pull bursts preserve `linkTier` and stationary `Hold` invariants, `SetDropCommandAck` applies the command once, omits `#77`, and withholds `#0` through the ACK timeout so the existing heartbeat cadence reports the update afterward, and pause/unpause plus `SetVehicleLocalKinematics` keep motion coherent with zero `#76`/`#84` handlers in `internal/e2eharness`

#### Scenario: Candidate-staged 0xB1 mission store enforces validation order, retries, timeouts, repeat-ACK eligibility, and staging cancellation
- **WHEN** `internal/mocksitl` peers evaluate `#44` (`0`, `1..=128`, `129`, non-zero `mission_type`, or `Running`), `#73` (§ 2 validation order, `seq < next_seq` duplicates, `500 ms` `#51` retry, `1,500 ms` timeout, and repeat final `#73`), read-only `#43 -> #44 -> #51/#73` downloads (`count = 0` vs `#42 total = 65535`), and accepted or rejected `300`, `193(1)`, and `#45` during staging `B` over `A`
- **THEN** validation failure or timeout discards only candidate `B`, while accepted `300` or `193(1)` runs `A` and sends `B`'s peer `#47 OPERATION_CANCELLED` alongside `#77 ACCEPTED`
- **AND** accepted `#45` discards staging, empties `A` to `Idle`, and sends only `#47 ACCEPTED` and `#42 NO_MISSION`, while late `B` items are ignored silently
- **AND** atomic commit swaps `0..count-1` items while stopped (normalizing `current = 0` and bursting `#42 NOT_STARTED`), only accepted `#44`, `#45`, `300`, or `193(1)` invalidate prior repeat-ACK eligibility while rejected commands leave runner, staging, and eligibility intact, and all histories match an independent reference model

#### Scenario: Single-shot 300/193/224 commands, EdgeIngress signing bounds, 2D Pure Pursuit sweeps, and authority takeovers match bbstack M2.5
- **WHEN** `internal/mocksitl` evaluates § 4 parameters and readiness (`300`/`193(1)` requiring `SitlLocal` `Rover|SurfaceBoat`, non-empty store, `armed`, neither `P1` nor `P4`, healthy trunk, and fresh finite 2D pose, including denials during staging and post-recovery retries), `224`, `IngressUntrustedNetworkTelemetryOnly`, and `IngressNetworkSigned` (`5 s` bound and startup watermark on non-exempt frames including `#84` and mode changes vs stop-exempt `#0`/`17`/`400(0)`/`193(0)`/`176(Hold)`)
- **THEN** denied commands (`Quadcopter`, non-`SitlLocal`, untrusted ingress, disarmed, `P1`/`P4`, trunk fault, or bad params) mutate neither runner, active staging, nor repeat-ACK eligibility, and keyed loopback remains unchanged
- **AND** `IngressNetworkSigned` drops non-exempt frames (including `#84`/`176` takeovers) that fail the `5 s` clock bound or startup watermark before committing replay state so `Running` and replay watermarks stay intact, while `224` returns `MAV_RESULT_FAILED` on empty/out-of-range integral sequences, extends `last_seq`, resets `Completed -> Paused` on `param2 == 1.0`, and bursts `#42` without starting motion
- **AND** accepted `300`/`193(1)` report `Running` as `P3 ModeAutonomousVelocity`, while `Rover` hairpins (`2.0 m/s`, `2.0 m`) and crabbing `SurfaceBoat` sweeps (`1.5 m/s`, `3.0 m`, `param2` `[0.5, 50.0] m`, including multi-leg surveys across cross-current and head-current legs at the default `[0.5, 0.0] m/s` startup current without manual current overrides) emit `#46` and `#42` through `Completed -> P3 ModeHoldPosition` even under GCS silence
- **AND** `#84`/`DO_SET_MODE(Teleop)` takeover steers live `P2` then settles to `P3 ModeHoldPosition` (`Paused`) after `300 ms` release, `P1`/`P4`/`Hold`/`DO_SET_MODE(Auto)` pause without auto-resume, and disarm resets the runner to `Idle` preserving stored items

#### Scenario: Twenty-vehicle 20 Hz soak across 1 Hz to 5 Hz SKG dial holds bounded KV state and zero WebSocket drops
- **WHEN** `20` synthetic `0xB1` vehicles stream `20 Hz` kinematics into `bbops` while `mavlink-ingest` dials `skg_hz` live from `1 Hz` to `5 Hz` alongside passive receive-only WebSocket #1 and WebSocket #2 clients (including a `>= 65 s` qualification run recorded in `docs/perf/`)
- **THEN** `ENTITY_STATES` key count stays bounded at the active entity set (`History: 1`), `PREDICATE_INDEX` key revisions remain unchanged after initial creation, passive WebSocket clients sustain zero `1006` disconnects across `ping_interval` cycles, and the harness reports Lane 1 msg/s (per vehicle and total), read-loop CPU, kernel and loopback UDP drops, and WebSocket #1 bytes/s

### Requirement: Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
`cmd/bbops` and `internal/host` SHALL validate `-tiles-dir` offline and serve readiness-gated (`503`; `GET`/`HEAD`) `/tiles/*` routes ahead of SPA fallback (`/tiles/manifest.json` omitting secrets, `/tiles/<name>.pmtiles` `206` ranges with `< 2 MB` coastline fallback, and allowlisted `EPSG:3857` `/tiles/ogc/<id>/...` rejecting `WorldCRS84Quad`), while `scripts/` SHALL stage and conditionally forward `.bbops/tiles/` without altering cold boot.

#### Scenario: Cold offline boot without tiles-dir serves embedded coastline manifest and HTTP 206 byte ranges
- **WHEN** `bbops` boots with default flags (no `-tiles-dir`, zero API keys, and zero external internet access) and a client requests `/tiles/manifest.json` and byte ranges (`Range: bytes=0-126`) on the bundled coastline `.pmtiles` archive before and after runtime readiness (plus a non-`GET`/`HEAD` request, a nonexistent `/tiles/missing.pmtiles`, and traversal `/tiles/../secret.pmtiles`)
- **THEN** pre-ready `/tiles/*` requests return `503 Service Unavailable`, non-`GET`/`HEAD` requests return `405 Method Not Allowed`, post-ready `GET /tiles/manifest.json` lists the `< 2 MB` embedded coastline archive, `Range` requests return `206 Partial Content` with exact PMTiles header bytes and `Accept-Ranges: bytes`, and missing or traversal `/tiles/*` paths return `404`/`400` without falling back to `ui/build/index.html`

#### Scenario: Custom tiles-dir serves operator PMTiles archives and rejects invalid directories or symlinks
- **WHEN** `bbops` is invoked with `-tiles-dir` pointing to a nonexistent path or file versus a readable directory containing valid `.pmtiles` archives (vector, raster, or `terrarium` DEM) alongside a symlink or non-`.pmtiles` file
- **THEN** invalid non-empty `-tiles-dir` paths fail closed before listener startup with a non-zero exit status and stderr diagnostic, while a valid `-tiles-dir` lists and serves regular `.pmtiles` archives with `206 Partial Content` alongside the coastline fallback and refuses symlink or non-`.pmtiles` entries

#### Scenario: Host OGC source validation accepts WebMercatorQuad and EPSG:3857 WMS while rejecting WorldCRS84Quad-only WMTS and credential leaks
- **WHEN** host tile configuration registers `WebMercatorQuad` (`EPSG:3857`) OGC API – Tiles / WMTS and `{bbox-epsg-3857}` WMS sources carrying upstream auth headers versus a `WorldCRS84Quad`-only (`EPSG:4326`) WMTS source or an unlisted `/tiles/ogc/<unknown>` request
- **THEN** `EPSG:3857` sources admit cleanly with upstream credentials omitted from `/tiles/manifest.json`, unlisted source IDs or arbitrary client-supplied URL parameters return `404`/`400` without outbound dialing, and `WorldCRS84Quad`-only (`EPSG:4326`) WMTS sources fail validation with an explicit CRS diagnostic

#### Scenario: Regional PMTiles fetch script stages verified basemap and terrarium DEM archives and demo launchers forward tiles-dir when present
- **WHEN** `scripts/fetch-tiles.sh` runs across valid `builds.json` and `BASEMAP_URL` inputs versus missing external CLI, invalid `BBOX` bounds, malformed build metadata, or corrupt non-PMTiles output, and `scripts/demo-sitl.sh` runs in `sitl` and `mock-sitl` modes with `.bbops/tiles` absent, `.bbops/tiles` present, `TILES_DIR=""`, and explicit `TILES_DIR`
- **THEN** `scripts/fetch-tiles.sh` stages `basemap.pmtiles` and `terrarium-dem.pmtiles` atomically into `${TILES_DIR:-.bbops/tiles}` only after verifying PMTiles v3 headers (discoverable as `vector` and `raster-dem` in `/tiles/manifest.json`) and fails closed without overwriting existing files on invalid inputs
- **AND** both `demo:mock-sitl` and `demo:sitl` launch `bbops` with `-tiles-dir .bbops/tiles` when `.bbops/tiles` exists, omit `-tiles-dir` when absent or `TILES_DIR=""` so default offline coastline cold boot stays unchanged, and forward explicit non-empty `TILES_DIR` values verbatim

### Requirement: Optional host COP feed configuration validation, vocabulary registration, and lifecycle management
`cmd/bbops` and `internal/host` SHALL register `copvocab.Register` and `copvocab.RegisterPayloads` on every offline validation and runtime boot, support an optional `-cop-feeds <path>` CLI flag validated before listener startup to run `internal/copfeeds` inside `host.Runtime` (`Start`/`Stop`) with zero outbound pollers when omitted and zero feed credentials persisted in `ConfigManager` KV, and isolate `bbops.telemetry.>` and `/control/*` from external COP feeds.

#### Scenario: Offline validation, zero-flag boot, and configured cop-feeds lifecycle enforce clean isolation and ENTITY_STATES materialization
- **WHEN** `bbops -validate` runs without `-cop-feeds` and with an invalid `-cop-feeds` file, `host.StartEphemeral` performs a zero-flag boot (with no `-cop-feeds`) and receives a direct `cop.contact.v1` upsert, and `host.StartEphemeral` boots with a loopback mock OGC CS API and static GeoJSON `-cop-feeds` config
- **THEN** zero-flag `-validate` and zero-flag boot succeed with zero outbound pollers while materializing direct `cop.contact.v1` upserts, invalid `-cop-feeds` files fail closed before binding listeners, and configured feeds materialize `cop.*` entities in `ENTITY_STATES` and GraphQL with `IndexingProfileSignal` and clean shutdown on `Stop`

### Requirement: Optional Copilot configuration validation, annotation projection wiring, and COP director HTTP routes
`cmd/bbops` and `internal/host` SHALL wire `copvocab.AnnotationProjectionContract` on every boot, validate optional `-copilot-config <path>` offline in `-validate` and `host.Start` (scrubbing secrets and storing zero credentials in KV), reserve `/cop` and `/cop/` ahead of SPA fallback (`503` pre-ready), and mount same-origin `/cop/{annotations,director/events,mcp,copilot/*}` routes isolated from `/control/*` and `bbops.telemetry.>`.

#### Scenario: Zero-flag offline boot and configured copilot validation enforce readiness gating, route reservation, and clean shutdown
- **WHEN** `bbops -validate` checks absent and invalid `-copilot-config` files, and `host.StartEphemeral` boots without `-copilot-config` while clients probe `/cop/mcp`, `/cop/annotations`, `/cop/director/events`, and `/cop/copilot/status` before readiness, after readiness, and across `Runtime.Stop`
- **THEN** invalid `-copilot-config` fails closed before listener bind, zero-flag boot starts zero outbound copilot traffic, pre-ready `/cop/*` probes return `503` without SPA fallback, post-ready routes serve annotations/MCP/SSE while copilot reports disabled, and active SSE clients disconnect cleanly on `Runtime.Stop`

### Requirement: Disabled-by-default TAK client host composition and offline validation
The `bbops` host runtime (`configs/bbops.json`, `cmd/bbops`, `internal/host`) SHALL keep `internal/tak` disabled by default (`enabled: false`) with zero sockets or required certs, validate enabled TAK settings offline under `bbops -validate` without dialing TCP, decouple TAK reconnect/outage lifecycles from local HTTP/WebSocket readiness and `StartEphemeral`, and cancel active TAK sessions cleanly within `-shutdown-timeout` on shutdown.

#### Scenario: Default host boot and offline validate preserve zero-TAK baseline while enabled TAK config validates offline and shuts down cleanly
- **WHEN** `bbops` runs with default configuration (and `StartEphemeral`), runs `bbops -validate` against both disabled and valid/invalid enabled TAK configurations, and boots with TAK enabled against an unreachable `:8089` peer before context cancellation
- **THEN** default boot opens zero outbound `:8089` sockets, `-validate` accepts valid TAK settings and rejects malformed bounds/endpoints offline without dialing TCP, host readiness (`200`) and GCS WebSockets come up without waiting on the unreachable TAK Server, and context cancellation stops the TAK client loop cleanly within `-shutdown-timeout`

### Requirement: Host COP feed secret redaction and fault isolation from GCS and TAK
`internal/host` SHALL wire `copfeeds.Config.SecretStrings()` into the runtime redacting logger and SHALL isolate offline, erroring, malformed, or oversized optional `-cop-feeds` adapters so they never block readiness (`200`), impair `20 Hz` `0xB1` MAVLink GCS telemetry (`WS #1`/`WS #2`), or disrupt mTLS TAK receive and opt-in vehicle sharing.

#### Scenario: Offline and failing optional COP feeds redact secrets and leave live GCS telemetry and TAK receive/sharing unimpaired
- **WHEN** `host.StartEphemeral` boots with failing optional COP feeds (unreachable loopback port, HTTP `500`, malformed JSON, oversized body, and `header_env` credentials) alongside a live synthetic `0xB1` MAVLink v2 vehicle and a live loopback mTLS TAK mock server with opt-in sharing enabled
- **THEN** readiness reaches `200`, `WS #1` delivers `0xB1` telemetry with zero COP frames, `ENTITY_STATES` / GraphQL materialize the vehicle and inbound TAK responder while outbound TAK sharing emits CoT XML, `FeedStatuses` reports honest `offline`/`stale` status with zero leaked secrets, and `Runtime.Stop` exits cleanly

### Requirement: DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
`internal/host` and `cmd/bbops` SHALL run one Host admission check at the HTTP front door before dispatching `/control/*`, all `/cop/*` routes (including status and events), and middleware-handled `/ws/*` routes (optional direct-output `ui/Caddyfile` routes bypass it), then reuse single-`Origin`, scheme, hostname, and effective-port checks when `Origin` is present. Allowed hosts SHALL include loopback, validated `TelemetryWS`/`GraphWS` endpoint hosts, and repeatable `-allowed-host HOST`.

#### Scenario: DNS-rebinding, wildcard, and cross-origin requests fail closed across control, COP, and front-door WebSocket routes
- **WHEN** `bbops` receives `/control/*`, `/cop/*`, or front-door `/ws/*` requests with matching attacker `Host` and `Origin` (`evil.example:8080`), attacker `Host` with no `Origin`, wildcard/mapped/trailing-dot hosts (`0.0.0.0`, `[::]`, `[::ffff:127.0.0.1]`, `localhost.`), or cross-origin/cross-port `Origin` headers
- **THEN** every unauthorized request returns `403 Forbidden` before reaching actuation, COP director, or WebSocket upstreams

#### Scenario: Loopback, resolved WebSocket hosts, and repeatable allowed-host entries succeed while port-bearing or malformed flags fail closed
- **WHEN** `bbops` runs with loopback defaults, resolved non-wildcard `TelemetryWS`/`GraphWS` hosts, or repeatable `-allowed-host HOST` (one host per occurrence) versus port-bearing or malformed flags
- **THEN** with `-allowed-host gcs.boxbotix.local`, a request with Host `gcs.boxbotix.local` and Origin `http://GCS.BOXBOTIX.LOCAL:80` passes the guard on HTTP (alongside loopback and resolved WebSocket hosts), while supplying `-allowed-host gcs.boxbotix.local:80` or other malformed/wildcard entries fails offline validation and startup before bind

### Requirement: SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
`internal/host` and `configs/bbops.json` SHALL run `semengine` `v0.1.0-alpha.17.1` with embedded NATS `MaxPending >= 512 MiB`, pass the boot snapshot via `BootConfig` without re-arbitrating storage while keeping live `ConfigManager` active, run offline service and `Initialize` checks without sockets, run `max-delivery-observer` (opt-out) over `MAX_DELIVERY_EVENTS`, omit `graph-ingest`/`graph-index` `ports.outputs`, and fail closed on incompatible configurations selected for validation.

#### Scenario: Cold boot consumes frozen snapshot across bucket wipes and concurrent edits, enforces offline lifecycle admission, and runs observer with 512 MiB NATS
- **WHEN** `bbops` runs offline `-validate` (including a component whose `Initialize` fails) and boots with embedded NATS, CLI listener overrides, and either a bucket wipe or concurrent KV version/listener edit after snapshot capture
- **THEN** offline validation catches `Initialize` failures without sockets, embedded NATS sets `MaxPending` to `512 MiB`, service construction neither mints a new identity nor overwrites KV while boot listeners bind captured overrides and live watches stay active, and `max-delivery-observer` runs on `MAX_DELIVERY_EVENTS` unless disabled

#### Scenario: Stale pre-alpha.17.1 configs follow SemEngine version arbitration without custom JSON rewriting
- **WHEN** `bbops` validates an explicit `-config` file or boots over a persisted KV store with obsolete `graph-ingest`/`graph-index` `ports.outputs` or missing `mavlink-ingest` (at equal/higher stored version versus a lower stored version than the shipped file) or over a valid `v0.1.0-alpha.17.1` store
- **THEN** An incompatible explicit flow file fails validation with its bytes intact. When the stored flow version is equal to or higher than the file version, a valid stored configuration boots with its operator settings, and an incompatible one refuses boot with stored bytes and revisions intact.
- **AND** When the file version is higher, SemEngine replaces the older stored configuration during startup arbitration, including any settings that differ from the file. With the valid shipped file, the host reaches ready (200).

### Requirement: Decoupled MAVLink UDP LAN bind host, loopback HTTP default, and repeatable peer allowlist CLI overrides
`cmd/bbops` and `internal/host` SHALL provide `-mavlink-bind-host` (`PortOverrides.MAVLinkBindHost`) and repeatable single-entry `-mavlink-allow-peer` (`PortOverrides.MAVLinkAllowedPeers`, one IP or CIDR per occurrence) flags so `mavlink-ingest` binds a pinned bench LAN interface while `service-manager` HTTP and both UI WebSockets remain bound strictly to `127.0.0.1` by default (verified via actual bound socket addresses), failing closed on unpinned or normalized `/0` non-loopback UDP binds.

#### Scenario: MAVLink LAN bind flags isolate loopback HTTP and WebSocket sockets while enforcing explicit peer pinning
- **WHEN** `bbops` validates or boots with `-mavlink-bind-host 192.168.50.10 -mavlink-allow-peer 192.168.50.2` (repeating `-mavlink-allow-peer` for additional peers) versus omitting `-mavlink-allow-peer` or passing `0.0.0.0/0` or `::ffff:0.0.0.0/96`
- **THEN** the pinned invocation binds `mavlink-ingest` to `192.168.50.10` with explicit `allowed_peers` while actual bound addresses of `service-manager` HTTP, `telemetry-websocket`, and `graph-websocket` remain loopback (`127.0.0.1`), and unpinned or normalized `/0` invocations fail closed before binding listeners

### Requirement: Local-only MAVLink signing key file provisioning, offline validation, and runtime secret redaction
`cmd/bbops` and `internal/host` SHALL provide CLI-only `-mavlink-signing-key-file <path>` (`host.Options.MAVLinkSigningKeyFile`) validating a regular 32-byte key file with owner-only permissions (`mode & 0o077 == 0`) offline before socket bind, keeping key bytes/paths out of `ConfigManager` KV, redacting key tokens in `host.Runtime` logs, wiring `DataDir` watermark persistence, and serving same-origin `GET /control/status`.

#### Scenario: Invalid signing key files fail offline validation before socket bind and valid keys stay redacted across logs and KV
- **WHEN** `bbops -validate` and `host.Start` evaluate missing, non-regular, 31-byte, 33-byte, and group/world-readable (`0o644`) signing key files versus a valid 32-byte `0o600` key file, and inspect runtime logs, formatted errors, `ConfigManager` KV, and `GET /control/status` Host/Origin checks
- **THEN** every invalid or overly permissive key file fails closed before binding any listener, the valid 32-byte `0o600` key enables signed `mavlink-ingest` with durable outbound watermark persistence under `DataDir`, zero key bytes appear in logs or KV, and `GET /control/status` enforces same-origin allowlist checks

### Requirement: Configurable station MAVLink signing link_id and outbound GCS sysid offline validation
`cmd/bbops`, `internal/host`, `internal/mavlink`, and `internal/control` SHALL support configurable station MAVLink v2 signing `link_id` (`-mavlink-signing-link-id <0..255>` and `mavlink-ingest` `signing_link_id`, default `1`) and outbound GCS `sysid` (`-mavlink-gcs-sysid <1..255>` and `mavlink-ingest` `gcs_sysid`, default `255`), validating bounds offline in `-validate` and `host.Start`, stamping outbound `#0/#76/#84` frames, matching `#77` `TargetSystem`, and isolating watermark keys.

#### Scenario: Station signing link_id and outbound gcs_sysid flags validate bounds offline and stamp outbound signed C2 without watermark collisions
- **WHEN** `bbops -validate` and `host.Start` evaluate default omission, link-only `-mavlink-signing-link-id 0`, paired `-mavlink-gcs-sysid 250 -mavlink-signing-link-id 7` (plus `-config` JSON equivalents), and out-of-range `-mavlink-gcs-sysid 0`/`256` or `-mavlink-signing-link-id -1`/`256`, then send signed `#0`/`#76`/`#84` frames answered by `#77 COMMAND_ACK`
- **THEN** out-of-range or malformed flags and config values fail closed offline before binding listeners, while default `gcs_sysid = 255` preserves `<fingerprint>:<link_id>` watermark keys and non-default `gcs_sysid` isolates `<fingerprint>:<link_id>:sys<gcs_sysid>`
- **AND** outbound frames stamp `(SystemID, LinkID)` of `(255, 1)` for omission, `(255, 0)` for link-only zero, and `(250, 7)` for the paired override, correlating `#77 COMMAND_ACK` targeting the effective station `SystemID` (`255`, `255`, and `250` respectively) to `confirmed` or `rejected` in each case

### Requirement: Optional per-vehicle WHEP stream configuration, offline URL and origin validation, and same-origin metadata route
`cmd/bbops` and `internal/host` SHALL validate optional `-video-config <path>` through one shared offline path in `-validate` and `host.Start` (regular JSON `<= 1 MiB`, internal parsed config, stream IDs derived from unique `#114` vehicle targets, credential/query/fragment-free `http`/`https` `whep_url`, unsafe-IP blocks, `allowed_origins` for non-loopback signaling origins, zero KV writes) and serve readiness-gated (`503`), Host/Origin-guarded (`403`) `GET /video/streams` metadata.

#### Scenario: Shared offline validate and startup path enforces unique vehicle targets, credential-free URLs, and signaling origin allowlisting
- **WHEN** `bbops -validate` and `host.Start` evaluate omitted `-video-config`, empty `-video-config ""`, symlink/oversized/unknown-field files, invalid or duplicate `vehicle_id` targets, `whep_url` values with `user:secret@`, `?token=secret`, `#frag`, non-`http(s)` schemes, or unsafe IPs, an unallowlisted non-loopback signaling origin, versus valid loopback and allowlisted `<vkey>` and bare-`<sysid>` entries
- **THEN** omitted `-video-config` succeeds with zero configured streams, and every malformed, credential-bearing, unsafe-IP, duplicate-target, or unallowlisted non-loopback entry fails closed offline before binding any listener without leaking raw URL credentials in diagnostics
- **AND** valid files derive deterministic stream IDs directly from each unique canonical `vehicle_key` without extra user slugs or programmatic inputs, trusting configured peers for SDP/ICE destinations while persisting zero video entries in `ConfigManager` KV

#### Scenario: Readiness-gated and same-origin-guarded video streams endpoint exposes read-only metadata with zero media relay
- **WHEN** `bbops` boots with and without `-video-config` and clients issue pre-ready, non-`GET`/`HEAD`, cross-origin or unallowlisted-`Host` (`evil.example`), and valid same-origin `GET` and `HEAD /video/streams` (plus unknown `/video/unknown`) requests
- **THEN** pre-ready requests return `503 Service Unavailable`, disallowed `Host` or `Origin` requests return `403 Forbidden`, non-`GET`/`HEAD` requests return `405 Method Not Allowed` (`Allow: GET, HEAD`), and unknown `/video/*` subpaths return `404` without SPA fallback
- **AND** post-ready `GET /video/streams` returns `200 OK` (`Cache-Control: no-store`) with `{"streams":[]}` when unconfigured or deterministic OGC CS API-aligned `whep` descriptors derived from canonical `vehicle_key` and `sysid` with zero Go media relay

### Requirement: Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
`.github/workflows/bbstack-sitl-drift.yml` and `internal/sitldrift` SHALL run a non-required `schedule` and `workflow_dispatch` workflow (never `pull_request` or `push`) authenticating `boxbotix/bbstack` via `BBSTACK_READ_TOKEN` across independent `pinned` (`mocksitl.UpstreamBBStackCommit`) and `main` legs, building `bbnav`, `bbops`, and `bbops-mock-sitl` to verify 3-domain `0xB1` closed-loop C2 and 2D `Rover`/`SurfaceBoat` mission parity without gating PR merges.

#### Scenario: Workflow enforces non-PR triggers, secret-safe preflight, and non-canceling pinned-versus-main matrix
- **WHEN** `.github/workflows/bbstack-sitl-drift.yml` is evaluated for workflow triggers, permissions, secret handling, and target matrix selection
- **THEN** it triggers strictly on `schedule` and `workflow_dispatch` (excluding `pull_request`, `pull_request_target`, and `push`), declares `contents: read` permissions with job names disjoint from `Required` and `Merge check`, and fails fast with a non-secret-leaking diagnostic before checkout when `BBSTACK_READ_TOKEN` is unset
- **AND** when `BBSTACK_READ_TOKEN` is set, it checks out `boxbotix/bbstack` with `persist-credentials: false` and executes `pinned` (resolved from `mocksitl.UpstreamBBStackCommit`) and `main` in independent `fail-fast: false` legs writing `$GITHUB_STEP_SUMMARY` drift attribution

#### Scenario: Closed-loop qualification verifies three-domain 0xB1 admission, MAV_CMD_USER_1 arming and faults, #84 deadman teleop, and #76 mode transitions
- **WHEN** `internal/sitldrift` executes against a passive-discovery 3-domain `0xB1` SITL stack (`bbnav sitl` subprocesses under `BBOPS_REQUIRE_LIVE_SITL=1` or an in-process passive-discovery `mocksitl` peer during `task verify`) alongside missing-binary and contract-drift failure checks
- **THEN** `BBOPS_REQUIRE_LIVE_SITL=1` fails closed without skipping when `BBNAV_BIN`, `BBOPS_BIN`, or `BRIDGE_BIN` is missing or invalid, and a valid stack admits `Quadcopter (#1)`, `Rover (#2)`, and `SurfaceBoat (#3)` via `-bridge-sitl` onto `/ws/telemetry`, `/ws/graph`, `GET /control/status`, and GraphQL (`27` `signal` triples on `sitl-local`)
- **AND** it verifies positional `MAV_CMD_USER_1 (31010)` `arm`/`disarm` and `SurfaceBoat` cross-current, `350 ms` blackout (`P4 -> P2` preserving drift), and `P1`/`P2` CRSF override, `#84` `Quadcopter` velocity teleop plus stalled-nudge deadman clamp, and `confirmed` `#76` `DO_SET_MODE` and `NAV_LOITER_UNLIM` transitions across all three domains with clean child teardown

#### Scenario: Closed-loop qualification verifies 2D Rover and SurfaceBoat 0xB1 mission upload, execution, pause, active-run teleop takeover, resume, completion, and clear
- **WHEN** `internal/sitldrift` qualifies the 17-message `0xB1` mission lifecycle on `Rover (#2)` and `SurfaceBoat (#3)` across both the passive fixture and live `bbnav sitl` (`c3227154686a562c3871e92086ff9cd938d947a9`)
- **THEN** both 2D peers upload a 2-waypoint plan (`not-started`), start (`active`), progress across `#42/#46`, resume (`mission-continue`), complete (`complete` + `hold-position`), and clear (`no-mission`, `total = 65535`)
- **AND** `Rover (#2)` verifies lossless download round-trip, `Running` `#45` clear denial (`MAV_MISSION_DENIED`), manual `mission-pause` (`paused` + rest), and post-clear empty read-back (`count = 0`), while `SurfaceBoat (#3)` executes `mode-teleop` + `#84` takeover directly from `active`, holds stationary `hold-position / companion-autonomous` (`paused`, no auto-resume) after `> 300 ms` release, and verifies `mission-set-current` `complete -> paused` reset
