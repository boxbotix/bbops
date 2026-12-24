## MODIFIED Requirements

### Requirement: Latest-wins kinematic store and bounded transition event ring buffer
`ui/src/lib/stores/telemetry.svelte.ts` SHALL keep a WS #1 (`bbops.telemetry.>`) store (`25 s` `< 30 s` keepalive, `500 ms -> 30 s` backoff) overwriting per-vehicle (`<vkey>` or legacy `<sysid>`) kinematics in place without growth or `20 Hz` `$state` thrash, dropping older out-of-order timestamps, buffering `100` `TransitionEvent`s (`heartbeat_edge`, `failsafe_increment`, `statustext`, `link_lost`, `link_restored`) with ring-eviction-immune liveness, and refusing ambiguous bare `sysid` reads.

#### Scenario: Per-sysid kinematic frames overwrite in place and drop older out-of-order timestamps
- **WHEN** WebSocket #1 delivers rapid `20 Hz` `data` frames on `bbops.telemetry.<vkey>` (or legacy `bbops.telemetry.<sysid>`, `sysid 1..=254`) carrying `quat_wxyz`, `body_rates`, `ned_xyz`, `ned_vel`, `lat_lon_alt`, `has_global_pos`, `hdg_deg`, and `timestamp`, including a delayed packet older than that vehicle's current snapshot
- **THEN** the store updates each vehicle's latest kinematic snapshot in place without growing history arrays or firing per-frame DOM `$state` reactivity, and discards the stale out-of-order packet without regressing `quat_wxyz`, `ned_xyz`, `ned_vel`, or `hdg_deg`

#### Scenario: Discrete Lane 3 transition events append to a bounded ring buffer and maintain per-sysid link-loss state
- **WHEN** WebSocket #1 delivers `link_lost` for vehicle `A` (`sysid = 1`) followed by more than `100` discrete `bbops.telemetry.events.<vkeyB>` frames (`statustext`, `DirectCrsfOverride`, `McuFailsafe`, failsafe increments) and later `link_restored` (or a newer kinematic/event packet) for vehicle `A`
- **THEN** the store retains the newest `100` transition events in arrival order while preserving vehicle `A`'s per-vehicle `linkLost` state across ring eviction until vehicle `A` receives `link_restored` or newer valid telemetry

#### Scenario: Telemetry WebSocket sends sub-30s keepalive frames and reconnects with exponential backoff
- **WHEN** the telemetry WebSocket remains open without outbound traffic across `25 s` intervals and later closes unexpectedly (`1006`) across consecutive retry failures
- **THEN** the client transmits a keepalive frame every `25 s` (`< 30 s`) so `output/websocket`'s `60 s` `ReadMessage` deadline never expires on idle links, schedules reconnect attempts along `500 ms -> 30 s` capped exponential backoff, and resets backoff to `500 ms` after a clean connection is established

#### Scenario: Simultaneous vehicles sharing sysid on distinct endpoints remain isolated across kinematics, link loss, and ring eviction
- **WHEN** WebSocket #1 streams `bbops.telemetry.v4-127-0-0-1-p14561-s1` and `bbops.telemetry.v4-127-0-0-1-p14562-s1` (both `sysid = 1`) with distinct attitudes and positions, and emits `link_lost` on `v4-127-0-0-1-p14561-s1` while `v4-127-0-0-1-p14562-s1` stays live across `> 100` event ring entries
- **THEN** `getKinematics` and `getLinkState` by `vehicleKey` (or 6-part entity ID) return each endpoint's independent pose and `linkLost` state without cross-talk, while ambiguous numeric `getKinematics(1)` and `getLinkState(1)` return `undefined`

### Requirement: Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
`skg.svelte.ts` and `graphql.ts` SHALL keep a WS #2 `ENTITY_STATES` `kv-watch` (`< 30 s` keepalive, `500 ms -> 30 s` backoff) reconciling `put`/`synced`/`delete`/`poisoned` into `SvelteMap<string, CopEntityState>`, narrowing `...uxs.vehicle.<instance>` (`<vkey>` or `<sysid>`) into `VehicleEntityState` (high-water `poseObservedAt`/`observedAt` freshness, `vehicleKey`/`vehicle_id` routing), isolating unknown-preserving external contacts from command selectors, and serving single-root GraphQL.

#### Scenario: Initial snapshot and reconnect stage updates until the synced barrier without blanking live state or refreshing stale observations
- **WHEN** WebSocket #2 connects initially or reconnects after a disconnect, delivering a burst of `put` snapshot frames (including an unchanged snapshot for an already-silent UXS vehicle) followed by `{"type":"synced","bucket":"ENTITY_STATES"}` where one previously cached entity was deleted while offline
- **THEN** prior live `CopEntityState` entries remain readable without blanking during reconnect until `synced` arrives, at which point the store atomically swaps in the reconciled snapshot, prunes the vanished entity key, and preserves the silent vehicle's original stale observation age rather than treating snapshot receipt as a fresh vehicle update

#### Scenario: Live put, delete, and poisoned frames reconcile UXS vehicle selectors accurately
- **WHEN** post-`synced` `put`, `delete`, and `poisoned` frames arrive for `<org>.<platform>.robotics.uxs.vehicle.<instance>` (`sysid 1..=254`) entities carrying `uxs.*` and `geo.location.*` triples
- **THEN** `put` parses strongly typed `vehicleKey`, `endpoint`, `sysid`, `domain`, `authority`, `companionMode`, `linkTier`, `armed`, `healthFlags`, `sysStatus`, kinematics, coordinates, and high-water `poseObservedAt`/`observedAt` metadata into `VehicleEntityState`
- **AND** `delete` removes the entity from both `entities` and vehicle selectors, while `poisoned` flags `poisoned` error metadata and withholds the entity from healthy commandable vehicle selection

#### Scenario: External COP contacts coexist with unknown-preserving metadata and never enter vehicle command selectors
- **WHEN** `ENTITY_STATES` delivers non-UXS / external contact entities (such as `cop.*` tracks with partial or absent `source`, `observedAt`, `receivedAt`, `expiresAt`, `uncertaintyMeters`, or `feedStatus` triples) and the operator selects one of those external contacts
- **THEN** the store retains the external contact in `entities` with absent provenance/staleness fields left `null` or `"unknown"` (never fabricated defaults), and commandable `VehicleEntityState` selectors return `null` so external contacts never enter vehicle actuation paths

#### Scenario: GraphQL client executes single-root-field inspector queries and surfaces damaged entity extensions
- **WHEN** the UI invokes `entity`, `entitiesByPrefix`, `entitiesByPredicate`, or `pathSearch` against `POST /graph-gateway/graphql`
- **THEN** `graphql.ts` sends a single-root-field GraphQL document per request, parses typed entity/triple/edge payloads alongside optional `extensions.damagedEntities`, and surfaces HTTP or GraphQL `errors` deterministically

#### Scenario: Multi-vehicle ENTITY_STATES records sharing sysid on distinct endpoints materialize distinct commandable vehicles and isolated actuation requests
- **WHEN** `ENTITY_STATES` delivers `boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1` and `boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s1` alongside `uxs.command` entities targeting each vehicle, and the operator selects and actuates each vehicle across `FleetFilmstrip`, `ControlPanel`, and `Diagnostics`
- **THEN** `skgStore.commandableVehicles` exposes both `sysid = 1` vehicles with `endpoint` metadata, `FleetFilmstrip` disambiguates duplicate-`sysid` secondary labels with `127.0.0.1:14561` vs `127.0.0.1:14562`, and `TelemetryTraceBook` + `actuation.svelte.ts` isolate traces, `vehicle_id`-scoped `/control/*` calls, and `uxs.command.target` status per endpoint
