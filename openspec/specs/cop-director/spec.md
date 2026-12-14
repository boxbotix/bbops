# cop-director Specification

## Purpose
Specifies bbops's read-only MCP COP analyst surface, viewport-only SSE director, tactical geo-whiteboard annotation vocabulary and CRUD surface, Hard Actuation Firewall, and optional loopback-brokered Copilot adapter.

## Requirements

### Requirement: Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
`internal/copvocab`, `internal/copmcp`, and `internal/host` SHALL extend `bbops-cop` with `cop.annotation` and 9 lowercase `cop.annotation.*` predicates, mint local `<org>.<platform>.situational.cop.annotation.<slug>` IDs, validate bounded CRS84 geometries (`<= 256` vertices, `<= 64 KiB`), persist `cop.annotation.v1` (`IndexingProfileSignal`) into `ENTITY_STATES` via `entity.cop.annotation.upsert`, and support operator revision-fenced deletes via same-origin `/cop/annotations`.

#### Scenario: Operator and programmatic geo-whiteboard annotations round-trip through ENTITY_STATES and support revision-fenced deletion
- **WHEN** `copvocab` and `/cop/annotations` create and delete `polygon` (geofence/ROZ), `polyline`, `pin`, and range/bearing `measure` annotations, and separately receive caller-supplied IDs, invalid geometries, `> 256` vertices, `> 64 KiB` bodies, non-annotation delete IDs (`uxs.vehicle`), or cross-origin requests
- **THEN** valid annotations materialize as local `<org>.<platform>.situational.cop.annotation.<slug>` entities in `ENTITY_STATES` and GraphQL with computed range/bearing metadata and delete cleanly via revision-fenced mutations, while invalid, oversized, cross-origin, or non-annotation requests fail closed without touching vehicles or contacts

### Requirement: Read-only MCP COP analyst and viewport director surface with hard actuation firewall
`internal/copmcp` SHALL expose a stdlib MCP JSON-RPC 2.0 server (`POST /cop/mcp` only) with a closed 8-tool catalog—3 bounded GraphQL analyst tools (`query_entities_by_prefix`, `query_entities_by_predicate`, `query_path_search`) with spatial/freshness filters and feed staleness/offline attribution, plus 5 view/whiteboard tools (`fly_to`, `tether_entity`, `toggle_layer`, `set_optics_preset`, `draw_annotation`)—viewport-only SSE (`GET /cop/director/events`), and a Hard Actuation Firewall.

#### Scenario: Bounded SKG analyst MCP tools enforce query limits and report feed source and staleness or offline fallback state
- **WHEN** an MCP client calls `initialize`, `tools/list`, `query_entities_by_prefix`, `query_entities_by_predicate`, and `query_path_search` on a host with fresh UXS vehicles, stale ADS-B/AIS contacts, annotations, and an offline/unconfigured feed (plus out-of-bounds limits, depths, or unknown fields)
- **THEN** valid queries return bounded spatially and freshness-filtered results with explicit `attribution` reporting per-contact source/age and per-feed `live`/`stale`/`offline`/`unconfigured` fallback status, while out-of-bounds parameters and unknown fields fail closed with structured JSON-RPC errors

#### Scenario: Viewport director MCP tools broadcast typed directives over SSE and hard-firewall all vehicle actuation attempts
- **WHEN** an MCP client invokes `fly_to`, `tether_entity`, `toggle_layer`, `set_optics_preset`, and `draw_annotation`, and separately sends actuation calls (`arm`, `disarm`, `command_long`, `set_position_target_local_ned`, `teleop`, `set_mode`) or inspects `internal/copmcp`'s package imports
- **THEN** valid viewport calls emit typed directives on `GET /cop/director/events` while `draw_annotation` persists only `cop.annotation.*` into `ENTITY_STATES`, every actuation call fails closed with `actuation_forbidden` without reaching `/control/*` or MAVLink UDP, and `internal/copmcp` has zero imports of `internal/{control,mavlink,mavcodec,tak}`

### Requirement: Optional loopback-brokered copilot session adapter and push-to-talk panel
`internal/copmcp`, `cmd/bbops`, `internal/host`, and `ui/` SHALL gate Copilot behind optional `-copilot-config <path>` (disabled cleanly with zero outbound traffic on default offline boot), validate config offline without persisting secrets in KV, mint short-lived loopback session tokens (`60..900 s`) for one `openai-compatible-http` adapter calling only `copmcp.Server`'s firewalled tools, and render a compact typed/Push-to-Talk drawer (`CopilotPanel.svelte`) degrading cleanly offline.

#### Scenario: Copilot disables cleanly on offline default boot and brokers short-lived firewalled sessions when configured
- **WHEN** `bbops` boots without `-copilot-config` versus with a valid loopback `-copilot-config` (`openai-compatible-http` backed by a mock HTTP server), and clients call `/cop/copilot/{status,session,turn}` with valid prompts, expired/missing tokens, and actuation requests such as "arm vehicle 1"
- **THEN** default boot reports `enabled: false` and refuses session/turn calls with `503` and zero outbound I/O; configured boot mints short-lived tokens keeping keys off the browser, runs safe analyst/viewport turns via `copmcp` with staleness attribution, rejects bad tokens (`401`), and blocks all actuation
