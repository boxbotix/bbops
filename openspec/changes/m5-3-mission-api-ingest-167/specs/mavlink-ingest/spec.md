## MODIFIED Requirements

### Requirement: UXS consumer vocabulary pack and ADR-102 vehicle entity identity
`internal/uxsvocab` SHALL register `uxs.vehicle`, `EntityDomainDelegation` (`Producer: "bbops"`, `Domain: "uxs"`, `Type: "vehicle"`), and 22 lowercase 3-part underscore-free `uxs.*` predicates in `semengine`'s 7-datatype set, reuse `geo.location.{latitude,longitude,altitude}`, `dc.terms.title`, and `entity.indexing.profile`, and mint/parse 6-part `<org>.<platform>.robotics.uxs.vehicle.<instance>` IDs (`<= 256` B, `sysid 1..=254`) across bijective `<vkey>` and legacy `<sysid>` tokens.

#### Scenario: Registered UXS predicates satisfy SemEngine 3-part grammar and closed datatype set
- **WHEN** the `uxsvocab` pack is validated and registered with `semengine/vocabulary` alongside `EntityDomainDelegation` (`Producer: "bbops"`, `Domain: "uxs"`, `Type: "vehicle"`) and built-ins (`geo.location.{latitude,longitude,altitude}`, `dc.terms.title`, `entity.indexing.profile`)
- **THEN** `uxs.vehicle` and all 22 `uxs.*` predicates (`uxs.domain.kind`, `uxs.authority.state`, `uxs.mode.companion`, `uxs.link.tier`, `uxs.health.{armed,flags,failsafes,crcerrors,loopdtus,maxloopdtus,rttus}`, `uxs.attitude.{quaternion,rates}`, `uxs.kinematics.{ned,vx,vy,vz,headingdeg}`, `uxs.mission.{state,seq,total,reachedseq}`) resolve without error
- **AND** zero predicate segments contain uppercase characters or underscores, and every declared datatype belongs to `{string, entity_id, int, float, bool, datetime, json}`

#### Scenario: Vehicle entity ID builder formats valid sysids and rejects invalid inputs
- **WHEN** `VehicleEntityID(org, platform, sysid)` is called with valid `org`/`platform` tokens and `sysid` in `1..=254`, and called again with `sysid` `0`, `255`, empty/invalid segments, or inputs exceeding `256` total bytes
- **THEN** valid inputs return `<org>.<platform>.robotics.uxs.vehicle.<sysid>` passing `semengine/pkg/types.ValidateEntityID`, and invalid inputs return a non-nil validation error

#### Scenario: Endpoint-keyed vehicle keys round-trip losslessly across IPv4, IPv4-mapped IPv6, and IPv6 peers and reject malformed inputs
- **WHEN** `FormatVehicleKey`, `ParseVehicleKey`, `VehicleEntityIDForEndpoint`, and `ParseVehicleEntityID` evaluate IPv4, IPv4-mapped IPv6 (`::ffff:127.0.0.1`), pure IPv6 (with and without zones `<= 32` B), and legacy `<sysid>` IDs alongside unspecified IPs, port `0`, `sysid` `0`/`255`, mapped `v6-` tokens, uppercase/leading-zero tokens, or `> 256`-byte IDs
- **THEN** IPv4 and IPv4-mapped IPv6 peers normalize to the identical `v4-<a>-<b>-<c>-<d>-p<port>-s<sysid>` token and pure IPv6 peers round-trip losslessly through `v6-<32hex>[-z<zonehex>]-p<port>-s<sysid>`
- **AND** valid 6-part IDs pass `semengine/pkg/types.ParseEntityID` while every non-canonical or out-of-range input returns a validation error

### Requirement: Constant-predicate Graphable vehicle snapshot payload
`internal/uxsvocab` SHALL register `graph.Graphable` `VehicleSnapshot` (`uxs.vehicle.v1`, `IndexingProfileSignal`, wired at `internal/host` startup) emitting a constant 26-predicate set (22 `uxs.*`, `geo.location.{latitude,longitude,altitude}`, `dc.terms.title`) with finite sentinel defaults, rejecting `NaN`/`±Inf`, bad mission fields, or bad `Endpoint` in `Validate()`, minting `.<vkey>` (else `.<sysid>`), and avoiding post-birth `PREDICATE_INDEX` rewrites.

#### Scenario: Uninitialized and populated vehicle snapshots emit identical predicate sets
- **WHEN** `Triples()` is evaluated on a newly initialized `VehicleSnapshot` (prior to `#1 SYS_STATUS`, `#33 GLOBAL_POSITION_INT`, or `#42 MISSION_CURRENT` arrival, as well as pre-upgrade JSON payloads omitting mission fields) and on a fully populated `VehicleSnapshot` for `Quadcopter`, `Rover`, and `SurfaceBoat` (with and without `Endpoint` set)
- **THEN** all snapshots emit the exact same 26 canonical predicate names in deterministic order (defaulting unmeasured mission triples to `"unknown"`, `0`, `0`, `-1` at `Confidence = 0.0` and marking measured mission triples `Confidence = 1.0, Context = "measured"`) and omit producer-stamped `graph.SourceIndexingProfile`
- **AND** `Validate()` rejects non-finite (`NaN`/`±Inf`) floats, out-of-range mission sequence/total/reached bounds, malformed `Endpoint` values, or unknown enum strings

#### Scenario: Host runtime ingests VehicleSnapshot into ENTITY_STATES with signal indexing profile
- **WHEN** a running `bbops` host publishes a `uxs.vehicle.v1` `VehicleSnapshot` onto `entity.uxs.upsert`
- **THEN** `ENTITY_STATES` and `POST /graph-gateway/graphql` materialize `<org>.<platform>.robotics.uxs.vehicle.<instance>` (`<vkey>` when `Endpoint` is set, `<sysid>` otherwise) carrying all 26 producer triples plus `entity.indexing.profile = "signal"`

### Requirement: Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
`internal/mavlink` SHALL ingest `0xFD` `#0/#1/#31/#32/#33/#42/#46/#253` and route `#44/#47/#51/#73` (`sysid 1..=254`, `compid = 1`) via `DatagramTransport` (`127.0.0.1:14550` default, `1–5 Hz` SKG, silence timeout, `[256]` stripes, `MaxVehicleSessions = 512` retiring transient state on `linkLost` eviction with generation fencing, zero `bblink` IPC) per `<vkey>`: Lane 1 `bbops.telemetry.<vkey>`, Lane 2 `entity.uxs.upsert`, and Lane 3 `bbops.telemetry.events.<vkey>`.

#### Scenario: Lane 1 streams multi-sysid kinematics uncoalesced to WebSocket #1
- **WHEN** `Quadcopter`, `Rover`, and `SurfaceBoat` peers (`sysid` `1..=254`, `compid = 1`) transmit `0xB1` `#0 HEARTBEAT` followed by `#31 ATTITUDE_QUATERNION`, `#32 LOCAL_POSITION_NED`, and `#33 GLOBAL_POSITION_INT` datagrams to `bbops`
- **THEN** `output/websocket` instance #1 delivers uncoalesced `at-most-once` `data` frames on `bbops.telemetry.<vkey>` carrying each vehicle's `vehicle_key`, `sysid`, fused quaternion, body rates, local NED position/velocity, global lat/lon/alt, and heading in `[0, 360]`

#### Scenario: Lane 2 builds constant-predicate VehicleSnapshot batches at flush time and halts silent re-upserts
- **WHEN** active vehicle sessions accumulate `#0 HEARTBEAT`, `#1 SYS_STATUS`, `#31`, `#32`, optional `#33`, and `#42/#46` telemetry across periodic `1–5 Hz` snapshot ticks (including prior to first `#33` GPS fix or `#42` progress packet) and subsequently go silent with zero new packets
- **THEN** `internal/mavlink` builds `uxs.vehicle.v1` `VehicleSnapshot` batches (`IndexingProfileSignal`) at flush time via `natsclient.PublishBatchToStream` on `entity.uxs.upsert` (`ENTITY` -> `processor/graph-ingest` -> `ENTITY_STATES`) without blocking datagram reads under JetStream backpressure
- **AND** `ENTITY_STATES`, `output/websocket` instance #2, and `POST /graph-gateway/graphql` materialize `<org>.<platform>.robotics.uxs.vehicle.<vkey>` with the constant 26-predicate set and stop re-upserting unchanged snapshots while retaining last-known state

#### Scenario: Lane 3 flushes instant authority, failsafe, and deadman transitions while keeping STATUSTEXT event-only
- **WHEN** a vehicle's consecutive `#0 HEARTBEAT` flips `ControlAuthority` (such as `CompanionTeleop` -> `DirectCrsfOverride` or `McuFailsafe`), `armed`, `CompanionMode`, `LinkTier`, or `HealthFlags` (`teleop_deadman_clamped`) or `#1 SYS_STATUS` increments `failsafes`, and subsequently `#253 STATUSTEXT` arrives without changing `VehicleSnapshot` predicates
- **THEN** `internal/mavlink` immediately publishes transition events for all edges (including `statustext`) on `bbops.telemetry.events.<vkey>` (received on WebSocket #1)
- **AND** it triggers an out-of-band `VehicleSnapshot` flush to `entity.uxs.upsert` ahead of periodic flushes for `#0`/`#1` state edges while skipping any SKG flush for `#253 STATUSTEXT`

#### Scenario: Mission progress #42 and #46 project constant-predicate SKG state and edge-only Lane 3 events while routing #44/#47/#51/#73 replies
- **WHEN** an admitted `(endpoint, sysid)` session transmits `#42 MISSION_CURRENT` (`NO_MISSION` with `total = 65535`, repeated steady-state `1 Hz` `#42` with unchanged `(state, seq, total)`, and transitions across `NOT_STARTED`, `ACTIVE`, `PAUSED`, and `COMPLETE`), `#46 MISSION_ITEM_REACHED`, out-of-range `#42` (`mission_state > 5`), echoed `#43/#45`, and `#44/#47/#51/#73` replies targeting `gcs_sysid` versus another station ID
- **THEN** `internal/mavlink` projects `uxs.mission.{state,seq,total,reachedseq}` onto `VehicleSnapshot` (preserving `total = 65535` on `no-mission`, resetting `reachedseq = -1` on `no-mission`, `not-started`, and `complete -> active` while retaining `reachedseq` across `paused <-> active`, and freezing `MissionObservedUnixNs` across non-mission packets)
- **AND** `#42` state/seq/total/reachedseq edges and every `#46` arrival emit `mission_current_edge` and `mission_item_reached` on `bbops.telemetry.events.<vkey>` with urgent SKG flushes, whereas unchanged `1 Hz` `#42` packets refresh link liveness with zero Lane 1 frames, zero Lane 3 events, and zero SKG revision increments
- **AND** out-of-range `#42` (`mission_state > 5`) fails closed (`CountedError: true`) without mutating `VehicleSnapshot`, echoed `#43/#45` and other-station `#44/#47/#51/#73` frames are ignored cleanly, and `gcs_sysid`-addressed `#44/#47/#51/#73` frames forward to the registered keyed mission callback

#### Scenario: Per-sysid silence emits a single link_lost edge and next accepted packet emits link_restored
- **WHEN** an admitted `(endpoint, sysid)` session stops sending valid MAVLink v2 packets across multiple SKG ticks past the configured silence threshold (evaluated on the existing SKG tick without extra goroutines or per-vehicle timers) and later transmits a valid packet
- **THEN** `internal/mavlink` emits exactly one `link_lost` transition event on `bbops.telemetry.events.<vkey>` upon crossing the silence threshold while preserving the vehicle's last-known state in `ENTITY_STATES` and zero duplicate `link_lost` events on subsequent silent ticks
- **AND** it emits `link_restored` on `bbops.telemetry.events.<vkey>` alongside refreshing SKG state when valid packets resume

#### Scenario: Non-0xB1 heartbeats, invalid sender IDs, and non-finite kinematic packets are rejected without poisoning vehicle state
- **WHEN** the listener receives a peer GCS `#0 HEARTBEAT` (`MAV_TYPE_GCS = 6`, `custom_mode = 0`), a packet with `sysid = 255` or `compid != 1`, a corrupted/non-v2 datagram, or a `#31/#32/#33` packet with `NaN`/`±Inf` or out-of-bounds coordinates
- **THEN** the adapter drops the offending datagram without panicking, creating a bogus entity, refreshing link-loss timers, or corrupting an existing session's last valid `VehicleSnapshot`

#### Scenario: Simultaneous multi-vehicle peers sharing identical sysid on distinct endpoints stream isolated 3-lane telemetry and SKG entities over DatagramTransport
- **WHEN** multiple peers sharing `sysid = 1` (`compid = 1`) on distinct endpoints stream `0xB1` telemetry over startup-bound `UDPDatagramTransport` or a directly package-test-injected in-memory `DatagramTransport`, silent peer `A` is evicted across `512`-peer churn while an old `publishBatch` for `A` completes late, and `A` re-admits
- **THEN** `bbops` materializes distinct `.<vkey>` entities, isolates `bbops.telemetry.<vkey>` and `bbops.telemetry.events.<vkey>` frames and `link_lost` edges, and refuses `513`th admission only when all `512` sessions are live
- **AND** eviction retires transient `Publisher` and control session state (preserving replay protection and durable commands), prevents old `A`'s late publish completion from suppressing re-admitted `A`'s snapshots, and fails closed on ambiguous `ActuationTarget(1)`
