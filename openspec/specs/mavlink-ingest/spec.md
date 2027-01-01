# mavlink-ingest Specification

## Purpose
Defines the `bbops` UXS consumer vocabulary pack (`internal/uxsvocab`), SemEngine ADR-102 6-part vehicle entity identity, constant-predicate `Graphable` vehicle SKG snapshot (`uxs.vehicle.v1`), `bbstack` `0xB1` `HEARTBEAT.custom_mode` bitfield codec, clean-room `common.xml` MAVLink v2 (`0xFD`) frame codec (`internal/mavcodec`), and external 3-lane hybrid MAVLink v2 UDP telemetry & SKG ingest component (`internal/mavlink`).

## Requirements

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
`internal/uxsvocab` SHALL register `graph.Graphable` `VehicleSnapshot` (`uxs.vehicle.v1`, `IndexingProfileSignal`, wired at `internal/host` startup) emitting a constant 26-predicate set (22 `uxs.*`, `geo.location.{latitude,longitude,altitude}`, `dc.terms.title`) with independent `HasMission`/`HasMissionReached` confidence, rejecting `NaN`/`±Inf`, bad mission fields, or bad `Endpoint` in `Validate()`, minting `.<vkey>` (else `.<sysid>`), and avoiding post-birth `PREDICATE_INDEX` rewrites.

#### Scenario: Uninitialized and populated vehicle snapshots emit identical predicate sets
- **WHEN** `Triples()` is evaluated on an uninitialized `VehicleSnapshot`, on pre-upgrade JSON omitting mission fields, on `#42`-only (`HasMission && !HasMissionReached`) and `#46`-only (`!HasMission && HasMissionReached`) snapshots, and on fully populated `Quadcopter`, `Rover`, and `SurfaceBoat` snapshots
- **THEN** all snapshots emit the exact same 26 canonical predicate names in deterministic order, using `HasMission` strictly for `uxs.mission.{state,seq,total}` and `HasMissionReached` strictly for `uxs.mission.reachedseq` so unobserved or reset fields retain sentinel values (`"unknown"`, `0`, `0`, `-1`) at `Confidence = 0.0`
- **AND** `Validate()` rejects non-finite (`NaN`/`±Inf`) floats, out-of-range mission sequence/total/reached bounds, malformed `Endpoint` values, or unknown enum strings while omitting producer-stamped `graph.SourceIndexingProfile`

#### Scenario: Host runtime ingests VehicleSnapshot into ENTITY_STATES with signal indexing profile
- **WHEN** a running `bbops` host publishes a `uxs.vehicle.v1` `VehicleSnapshot` onto `entity.uxs.upsert`
- **THEN** `ENTITY_STATES` and `POST /graph-gateway/graphql` materialize `<org>.<platform>.robotics.uxs.vehicle.<instance>` (`<vkey>` when `Endpoint` is set, `<sysid>` otherwise) carrying all 26 producer triples plus `entity.indexing.profile = "signal"`

### Requirement: bbstack 0xB1 HEARTBEAT custom_mode bitfield codec
The `internal/mavcodec` package SHALL deterministically pack and unpack the 32-bit `bbstack` `0xB1` `HEARTBEAT.custom_mode` bitfield (`[31:24] = 0xB1`, `[23:20] = LinkTier` `{0..3}`, `[19:16] = HealthFlags` `{clock_sync_locked, teleop_deadman_clamped, crsf_link_healthy, companion_trunk_healthy}`, `[15:12] = VehicleDomain` `{0..2}`, `[11:8] = CompanionMode` `{0..3}`, `[7:0] = ControlAuthority` `{0..3}`), returning typed errors rather than panicking on non-`0xB1` magic bytes, out-of-range enum nibbles, or invalid `HEARTBEAT` envelopes.

#### Scenario: 0xB1 custom_mode packs and unpacks losslessly across all valid domains, modes, tiers, authorities, and flags
- **WHEN** every valid combination of `LinkTier`, `HealthFlags` (`4`-bit mask), `VehicleDomain`, `CompanionMode`, and `ControlAuthority` is encoded with `EncodeCustomMode` and decoded with `DecodeCustomMode`
- **THEN** `DecodeCustomMode(EncodeCustomMode(s))` equals `s` with `[31:24] == 0xB1` and maps cleanly onto `uxsvocab` kebab-case domain, mode, link-tier, and authority strings

#### Scenario: Malformed or non-0xB1 custom_mode words and fuzz inputs return typed errors without panicking
- **WHEN** `DecodeCustomMode` or `DecodeHeartbeat` receives arbitrary `uint32` words (`FuzzDecodeCustomMode`), non-`0xB1` magic bytes (including GCS `custom_mode = 0`), or out-of-range enum nibbles (`LinkTier > 3`, `VehicleDomain > 2`, `CompanionMode > 3`, `ControlAuthority > 3`)
- **THEN** it never panics and returns a typed error distinguishable via `errors.Is` / `errors.As`

### Requirement: Clean-room common.xml MAVLink v2 frame codec and zero-GPLv3 dependency guard
`internal/mavcodec` SHALL encode and decode MAVLink v2 (`0xFD`) frames restricted strictly to MIT `minimal.xml` and `common.xml` for the 17-message `0xB1` contract (`#0`, `#1`, `#31`, `#32`, `#33`, `#42..#47`, `#51`, `#73`, `#76`, `#77`, `#84`, `#253`) and mission constants, enforcing `1..=maxPayloadLen` and returning typed errors without panicking on bad frames, CRCs, or excluded IDs (`#37..#41`), while tests forbid GPLv3/`ardupilotmega` and `semlink`/`semops` imports.

#### Scenario: All nine contract messages round-trip through MAVLink v2 0xFD wire bytes
- **WHEN** representative frames for `#0`, `#1`, `#31`, `#32`, `#33`, `#76`, `#77`, `#84`, and `#253` (`sysid` `1..=254`, `compid = 1`) are encoded to bytes and decoded back
- **THEN** every frame starts with MAVLink v2 magic `0xFD`, preserves `sysid`, `compid`, sequence number, and all contract payload fields, and round-trips losslessly

#### Scenario: Eight 0xB1 integer mission messages match MIT common.xml X.25 wire oracles and v2 zero-trimming across unsigned and signed frames
- **WHEN** `#42` (`CRC_EXTRA = 28`, `18 B`, `total = 65535`), `#43` (`132`, `2..3 B`), `#44` (`221`, `9 B`), `#45` (`232`, `3 B`), `#46` (`11`, `2 B`), `#47` (`153`, `8 B`), `#51` (`196`, `5 B`), and `#73` (`38`, `38 B`, `NaN` `param4`) round-trip unsigned and signed
- **THEN** all 8 integer mission messages match independent little-endian + X.25 CRC wire-byte oracles in both value and pointer forms
- **AND** encoders strip trailing `0x00` bytes down to a minimum of `1` byte while decoders zero-extend shorter valid payloads in `1..=Full v2 Len`

#### Scenario: Corrupted CRC, non-v2 magic, truncated bytes, or unsupported message IDs fail cleanly
- **WHEN** `DecodeFrame` and `DecodeVerifiedFrame` receive truncated slices, `0`-byte or `> Full v2 Len` payloads, MAVLink v1 `0xFE` frames, bad X.25 CRCs, or IDs outside `{0, 1, 31, 32, 33, 42..47, 51, 73, 76, 77, 84, 253}` (including `#37`, `#38`, `#39`, `#40`, `#41`)
- **THEN** they return a non-nil typed `*DecodeError` (`ErrInvalidFrame` on `0`-byte or `> Full v2 Len` payloads; `ErrUnsupportedMessage` with matching `MessageID` on `#37..#41` and non-contract IDs) and never panic

#### Scenario: Dependency graph and module manifest exclude ardupilotmega and GPLv3 dialects
- **WHEN** the repository dependency guard inspects `go.mod`, `go.sum`, and `go list -deps ./...`
- **THEN** zero packages or modules match `ardupilotmega`, `ardupilot`, `betaflight`, `inav`, `cleanflight`, `semlink`, or `semops`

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

### Requirement: Runtime SKG snapshot rate dial and Lane 1 ingest observability
`internal/mavlink.Component` SHALL support live runtime adjustment of the Lane 2 SKG snapshot rate in `[1.0, 5.0]` Hz (`SetSKGHz`) without restarting the UDP socket or dropping active sessions (rejecting `NaN`, `±Inf`, and out-of-range rates while keeping the active rate), and SHALL expose non-blocking `Stats()` counters for accepted UDP datagrams, total and per-`sysid` Lane 1 frames, and read-loop processing nanoseconds.

#### Scenario: SetSKGHz steps periodic SKG cadence live from 1 Hz to 5 Hz and rejects invalid rates
- **WHEN** a running `internal/mavlink.Component` starts at `1 Hz` (`skg_hz = 1`), rejects invalid `SetSKGHz` inputs (`0`, `0.5`, `5.5`, `NaN`, `+Inf`), and then receives `SetSKGHz(5.0)` while vehicle telemetry is streaming
- **THEN** invalid calls return an error without altering the active ticker cadence, `SetSKGHz(5.0)` re-arms the periodic SKG ticker to `200 ms` without closing the UDP listener or dropping vehicle state, and `Stats()` reports accepted datagrams, total and per-`sysid` Lane 1 `TelemetryFrame` counts, and non-zero cumulative read-loop processing time

### Requirement: Fail-closed non-loopback MAVLink UDP peer allowlist and measured-attitude actuation state
`internal/mavlink` SHALL fail closed in `resolveConfig` when the resolved UDP bind host is non-loopback and `allowed_peers` is empty or normalizes to a `/0` catch-all prefix (`0.0.0.0/0`, `::/0`, or IPv4-mapped prefixes with `bits <= 96` such as `::ffff:0.0.0.0/96`), while keeping loopback defaults (`127.0.0.0/8`, `::1`, `localhost`), and `Tracker.ActuationTarget` SHALL expose `HasAttitude` reflecting whether a valid `#31 ATTITUDE_QUATERNION` has been measured for that session.

#### Scenario: Non-loopback UDP bind rejects omitted or post-normalization catch-all allowed_peers and ActuationTarget tracks HasAttitude
- **WHEN** `resolveConfig` evaluates loopback defaults, unpinned or normalized `/0` non-loopback hosts (including `0.0.0.0/0`, `::/0`, and `::ffff:0.0.0.0/96`), and explicitly pinned non-loopback hosts, and `Tracker` admits a vehicle on `#0 HEARTBEAT` before and after a valid `#31 ATTITUDE_QUATERNION`
- **THEN** unpinned or catch-all non-loopback configs fail validation, pinned configs admit only matching peers, and `ActuationTarget(sysid).HasAttitude` flips from `false` to `true` only after `#31` arrives

### Requirement: Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
`internal/mavcodec` and `internal/mavlink` SHALL implement clean-room MIT MAVLink v2 signing (`0x01` flag, `crypto/sha256` 48-bit tag, `crypto/subtle` compare, `2015-01-01T00:00:00Z` `10 µs` epoch, zero Tier-2/3 deps), retain per-`(link_id, sysid, compid)` watermarks across `sysid 1..=254, compid 1` allocated only post-auth/admission, durably publish outbound upper bounds (`0o600` + parent-dir `fsync`, unchanged on shutdown), and expose signing state on `ActuationTarget`.

#### Scenario: Signed MAVLink v2 frames verify against independent SHA-256 vectors and reject single-bit tampering or exhaustion
- **WHEN** `internal/mavcodec` encodes and verifies signed contract frames (`secret_key_32B || raw_header_payload_crc || link_id || timestamp_6B_LE`) against an independent SHA-256 oracle, mutates each covered region (header, payload, CRC, `link_id`, timestamp, tag, key) and arbitrary fuzz inputs, and tests `0xFFFF_FFFF_FFFF` timestamp exhaustion while keeping unsigned `DecodeFrame` rejecting `incompat_flags != 0`
- **THEN** golden signed frames verify losslessly, every tampered/unsigned/unsupported-flag packet fails with a typed error without panicking, and out-of-range 48-bit timestamps fail closed without emitting a frame

#### Scenario: Signed ingest preserves full vehicle range replay watermarks without forged mutation and resumes above durable outbound bounds across restarts
- **WHEN** `internal/mavlink` runs with a configured 32-byte signing key and receives unsigned packets, wrong-key packets (including far-future timestamps), valid signed telemetry across 65 legitimate `(link_id, sysid, compid)` streams, replayed timestamps (`<= last_ts`), and `> 60 s`-old new streams, and transmits signed outbound `#0`/`#76`/`#84` frames across normal and abrupt restarts with a stationary or rolled-back clock
- **THEN** unsigned, forged, replayed, and stale new-stream packets are rejected without allocating or advancing replay watermarks or mutating vehicle state, the 65th legitimate stream is admitted while earlier stream watermarks still hold, post-restart outbound timestamps resume strictly above the stored upper bound without shutdown downgrade, and unconfigured unsigned links preserve existing behavior
