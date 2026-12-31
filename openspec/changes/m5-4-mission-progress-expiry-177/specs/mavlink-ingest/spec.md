## MODIFIED Requirements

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

#### Scenario: Mission progress #42 and #46 project independent SKG observations and edge-only Lane 3 events while routing #44/#47/#51/#73 replies
- **WHEN** an admitted session sends `#42` and `#46` (`#42`-first and `#46`-first) across `UNKNOWN`, `NO_MISSION` (`65535`), `NOT_STARTED`, `ACTIVE`, `PAUSED`, `COMPLETE`, re-runs (`COMPLETE -> PAUSED -> ACTIVE`, `PAUSED -> ACTIVE`), unchanged `1 Hz` `#42`, `>= 3 s` live `#42` silence, out-of-bounds `#46`, invalid `#42` (`> 5`), `#43/#45`, and `#44/#47/#51/#73`
- **THEN** `#42` updates only `HasMission` (`state/seq/total`), refreshes `#42` liveness on changed and unchanged frames, and lowers `HasMission = false` (`"unknown"`, `0`, `0` at `Confidence = 0.0`, monotonic `MissionObservedUnixNs`, `rev++`, no Lane 3 event) after `3 s` without `#42` while live
- **AND** total `link_lost` silence preserves frozen `VehicleSnapshot` state until non-`#42` restoration `>= 3 s` after the last `#42` expires `HasMission`, while `#46` updates only `HasMissionReached` (`reachedseq`), preserving `reachedseq` across `paused <-> active` when `#42.seq > reachedseq`
- **AND** `#42` keeps the `no-mission` and `not-started` resets and resets `HasMissionReached = false` (`reachedseq = -1` at `Confidence = 0.0`, monotonic timestamp) on `complete -> active` or `paused`, `seq < reachedseq`, or changed tuples at `seq == reachedseq` targeting `active` or `paused` (`unknown` alone does not reset last-reached)
- **AND** tuple changes, real `HasMissionReached` resets, and valid `#46` publish `mission_current_edge` / `mission_item_reached` with urgent SKG flushes once, unchanged `#42` after `link_lost` emits only `link_restored`, and subsequent steady `1 Hz` `#42` repeats refresh liveness with zero Lane 1/3 messages and zero SKG revision increments
- **AND** live-`HasMission` `#46` outside `0..total-1` (including `no-mission`, `total = 0`, `total = 65535`) is ignored cleanly (`!HasMission` `#46` stays accepted), `#42` `mission_state > 5` fails closed (`CountedError: true`), `#43/#45` and off-station `#44/#47/#51/#73` are ignored, and `gcs_sysid` `#44/#47/#51/#73` route to the mission callback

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
