# uxs-control Specification

## Purpose
Defines the `bbops` non-retrying operator actuation and velocity teleop capability (`internal/control`, `internal/mavlink`, and same-origin HTTP `/control/command` + `/control/teleop` host surfaces), covering pin-on-admission per-`sysid` UDP peer endpoint pinning, `1 Hz` GCS `#0 HEARTBEAT` liveness, `< 250 ms` lease-bound at-most-once `#84 SET_POSITION_TARGET_LOCAL_NED` velocity teleop with `LinkTier`/`ControlAuthority` safety gates, ADR-111 Decision 3 non-retrying `#76 COMMAND_LONG` -> `#77 COMMAND_ACK` execution with `lifecycle.Manager` CAS state transitions (`pending -> confirmed | rejected | commit_unknown | preempted`), `sitl-local`-only `MAV_CMD_USER_1` fault injection, and synchronous hardware preemption revocation.

## Requirements

### Requirement: Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
`internal/mavlink` and `internal/control` SHALL pin each `0xB1` peer `netip.AddrPort` (`sysid 1..=254`, `compid = 1`, `allowed_peers`-gated) on `#0 HEARTBEAT` until `link_lost`, attempt each applicable `DSCP EF` (`0x2E` / TOS `0xB8`) option once at UDP startup (warning per refusal without failing), send `#0`, `#76`, and `#84` frames strictly to that pinned peer, emit `1 Hz` GCS `#0 HEARTBEAT` (`MAV_TYPE_GCS = 6`, `sysid = 255`) while active, and decode `#77 COMMAND_ACK` from the pinned peer.

#### Scenario: Spoofed UDP sender claiming an admitted sysid cannot redirect outbound actuation
- **WHEN** `sysid = 1` is admitted from peer endpoint `A` (`0xB1` `#0 HEARTBEAT`) and while `sysid = 1` remains live (`!linkLost`), a second UDP socket `B != A` sends a valid `0xB1` packet claiming `sysid = 1`, followed by an operator `#76` or `#84` transmission
- **THEN** `bbops` rejects socket `B`'s datagram without mutating `VehicleSnapshot`, refreshing freshness, or redirecting `sysid = 1`'s TX target, and transmits outbound MAVLink v2 frames strictly to `A` (allowing peer re-binding only on a valid `0xB1` `#0 HEARTBEAT` after `link_lost`)

#### Scenario: Active operator control emits 1 Hz GCS HEARTBEAT and stops when idle
- **WHEN** an operator engages teleop or dispatches a discrete `#76` command for an admitted `sysid` across multiple `1 s` ticks and subsequently disengages/completes with zero active sessions
- **THEN** `bbops` transmits `1 Hz` MAVLink v2 `#0 HEARTBEAT` frames (`MAV_TYPE_GCS = 6`, `custom_mode = 0`, `sysid = 255`) to active peer(s) while engaged and halts outbound GCS heartbeats once idle

#### Scenario: MAVLink UDP egress socket applies best-effort DSCP EF marking and warns on each refused option without blocking startup
- **WHEN** `internal/mavlink.Component` binds its MAVLink v2 UDP socket (across IPv4, IPv6, and unspecified `::` dual-stack endpoints where supported) and transmits outbound `#0 HEARTBEAT`, `#76 COMMAND_LONG`, and `#84 SET_POSITION_TARGET_LOCAL_NED` datagrams, and separately when a dual-stack partial refusal or a total refusal occurs on the socket QoS setter
- **THEN** the bound socket attempts each applicable 8-bit TOS / Traffic Class `0xB8` (`DSCP EF` `0x2E`, ECN `0b00`) option once at startup, logs a warning identifying each refused option (both on partial dual-stack refusal and total refusal), and allows `Component.Start` and `SendFrame` egress to succeed normally

### Requirement: Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
`internal/control` and same-origin `POST /control/teleop` SHALL forward `10–30 Hz` `#84 SET_POSITION_TARGET_LOCAL_NED` (`LOCAL_NED` or `BODY_NED`, `type_mask = 0x07C7`) at-most-once over UDP with zero JetStream/`ENTITY_STATES` writes, rejecting non-finite floats (`NaN`/`±Inf`), disarmed or `linkLost` targets, `mesh-supervisory` links, and `ControlAuthority != companion-teleop`, and expiring silent leases within `< 250 ms` with a zero-velocity frame.

#### Scenario: Non-finite velocity inputs and disallowed LinkTier or ControlAuthority states fail closed with zero UDP packets
- **WHEN** a client submits `#84` teleop nudges containing `NaN` or `±Inf` in `vx`, `vy`, `vz`, or `yaw_rate`, or targets a vehicle with `linkTier == "mesh-supervisory"`, `authority` in `{"direct-crsf-override", "mcu-failsafe", "companion-autonomous"}`, `!armed`, or `linkLost == true`
- **THEN** `internal/control` refuses the request with a structured error, transmits zero `#84` UDP datagrams, and writes zero records to JetStream or `ENTITY_STATES`

#### Scenario: Stalled browser teleop nudges expire server lease within 250ms ahead of bbnav's 300ms deadman
- **WHEN** an operator streams valid `20 Hz` `#84` velocity nudges to an armed `companion-teleop` vehicle on `sitl-local`, `direct-bench`, or `mesh-high-rate` and then stops sending nudges without an explicit stop call
- **THEN** `internal/control` expires the active teleop lease within `< 250 ms`, transmits a single zeroed `#84` (`vx=0, vy=0, vz=0, yaw_rate=0`) release datagram, and ceases further `#84` transmissions

### Requirement: ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
`internal/control` and same-origin `POST /control/command` SHALL execute `#76 COMMAND_LONG` (`ARM_DISARM = 400`, `0xB1` mode `176`, loiter `17`, and `sitl-local`-only `MAV_CMD_USER_1 = 31010`) with `Confirmation = 0` and zero retries, projecting `pending -> confirmed | rejected | commit_unknown | preempted` via `lifecycle.Manager` CAS in `ENTITY_STATES`, timing out dropped ACKs to `commit_unknown`, and revoking teleop + preempting `pending` commands on `direct-crsf-override`/`mcu-failsafe`.

#### Scenario: Dropped COMMAND_ACK transitions to commit_unknown with zero blind retries while HEARTBEAT updates vehicle state separately
- **WHEN** an operator dispatches a `#76 COMMAND_LONG` (`ARM_DISARM` or `HoldPosition`), the vehicle's `#77 COMMAND_ACK` is dropped in transit past the ACK timeout, and a subsequent `#0 HEARTBEAT` reports the updated vehicle state without any `#77 COMMAND_ACK`
- **THEN** `bbops` transmits exactly `1` `#76 COMMAND_LONG` UDP datagram (`Confirmation = 0`, zero retries), transitions the command entity in `ENTITY_STATES` from `pending` to `commit_unknown` upon timeout, updates the live vehicle state from `#0 HEARTBEAT`, and keeps the command entity in `commit_unknown` unless an unambiguous `#77 COMMAND_ACK` attributable to that command arrives

#### Scenario: SITL fault injection command MAV_CMD_USER_1 is refused outside sitl-local LinkTier
- **WHEN** a client requests `MAV_CMD_USER_1 (31010)` (companion blackout, synthetic CRSF override, or cross-current injection) against a vehicle whose `linkTier` is `"direct-bench"`, `"mesh-high-rate"`, or `"mesh-supervisory"`
- **THEN** `internal/control` rejects the command before UDP serialization and transmits zero `#76` packets

#### Scenario: Hardware CRSF override or MCU failsafe edge immediately preempts active teleop and pending commands
- **WHEN** a vehicle has an active `#84` teleop lease and an in-flight `pending` `#76` command when `internal/mavlink` ingests a `#0 HEARTBEAT` edge transitioning `ControlAuthority` to `direct-crsf-override` or `mcu-failsafe`
- **THEN** `internal/control` synchronously revokes the `#84` teleop lease on the edge callback, transitions the in-flight command entity in `ENTITY_STATES` to `preempted` via revision-fenced CAS, and blocks new teleop nudges until authority returns to `companion-teleop` and the operator explicitly re-engages

For newly written transitions, `confirmed` and `rejected` SHALL require an attributable `#77 COMMAND_ACK` (on-time or late after timeout while fences remain unambiguous). A matching `#0 HEARTBEAT` SHALL NOT confirm, reject, or clear ACK ambiguity, while live vehicle state continues updating from telemetry.

#### Scenario: Matching disarmed telemetry or wrapped prior ACK does not establish acceptance of Disarm
- **WHEN** `Disarm` times out or encounters a duplicate/wrap-ambiguous prior `Arm` `#77 COMMAND_ACK` and a fresh `#0 HEARTBEAT` reports the vehicle disarmed
- **THEN** live vehicle telemetry updates to disarmed, the `Disarm` command remains `commit_unknown`, and zero `#76` retransmissions occur

#### Scenario: Unambiguous on-time or late COMMAND_ACK resolves command acceptance without claiming physical completion
- **WHEN** an in-flight `pending` or timed-out `commit_unknown` command receives an accepted or negative `#77 COMMAND_ACK` that remains unambiguously attributable under peer continuity, sequence/order, and pool uncertainty fences
- **THEN** `internal/control` transitions the command to `confirmed` or `rejected` respectively with the concrete `MAV_RESULT`, without claiming physical motion or disarm completion

#### Scenario: Restart and peer return preserve open command uncertainty without mutating terminal rows
- **WHEN** unresolved commands recover across a restart (including clock-rollback timestamps, legacy bit-27 fallback rows, or a returning displaced peer) alongside an earlier already-settled terminal command (`confirmed`, `rejected`, or `preempted`)
- **THEN** recovery orders history deterministically without cycles, preserves uncertainty and displacement on open commands so heartbeats or returning peers cannot confirm them, and does not rewrite the settled terminal command's phase or `uxs.command.displaced` predicate

#### Scenario: DO_SET_MODE sends f32-exact 0xB1 custom-mode words and refuses unknown domains or lossy words
- **WHEN** an operator dispatches `mode-teleop` or `mode-autonomous` for a vehicle with a known domain (`Quadcopter`, `Rover`, or `SurfaceBoat`), for a vehicle with an unknown domain, or when encoding a `0xB1` word whose `float32` conversion loses precision
- **THEN** `internal/control` encodes `Param2` from the target snapshot used to register the command (retaining the pre-send domain check) and sends `Param1 = 1`, `Param3 = 0`, and `Param2 = float32(word)` matching the exact per-domain `0xB1` words (`0xB1002100`/`0xB1002200` for `SurfaceBoat`)
- **AND** on an unknown domain or lossy word, `internal/control` returns an error before creating that command or sending its `#76 COMMAND_LONG`

#### Scenario: Simulated harness enforces authority gate and 0xB1 custom-mode word validation on DO_SET_MODE
- **WHEN** `internal/e2eharness` receives `MAV_CMD_DO_SET_MODE` carrying an own-domain non-disarmed `0xB1` word (both when permitted and under direct CRSF override or MCU failsafe), bare `1.0`/`2.0`/`3.0`, a wrong-domain word, or a `Disarmed` word
- **THEN** the harness keeps its CRSF override and MCU failsafe `MAV_RESULT_TEMPORARILY_REJECTED` gate, accepts decoded own-domain non-disarmed `0xB1` words when that gate permits a mode change, and returns `MAV_RESULT_DENIED` while preserving the current mode for invalid inputs

### Requirement: One recovery-capable control persistence contract
`internal/control.Service` SHALL require a non-nil `RecoverableCommandStore` (rejecting untyped and typed `nil`), including atomic displacement transitions, displacement markers, consumed-ACK accounting, and history reads. It SHALL NOT admit write-only or non-atomic displacement modes, SHALL preserve existing persisted-history readers, and SHALL retain open-command peer displacement across every durable cut point.

#### Scenario: Unsupported or nil store cannot enable control
- **WHEN** a caller constructs `control.NewService` with `nil`, a typed-nil `*LifecycleStore`, or a store missing any `RecoverableCommandStore` method
- **THEN** incomplete stores fail to compile against `Options.Store`, `nil` / typed-nil stores return a construction error, and no control egress becomes available

#### Scenario: Open-command peer displacement survives every durable cut point without touching settled commands
- **WHEN** peer replacement displaces one or more open non-terminal commands on `(sysid, peer)` (including mixed `sitl-local` and standard actions or a transient failure on the first write in a flush batch) and the service restarts from any intermediate durable store snapshot
- **THEN** every open command affected by that peer replacement retains its displacement restriction on restart and cannot be confirmed by the displaced peer returning, while previously terminal commands remain unmodified

### Requirement: Attitude-gated Body NED velocity setpoint refusal and focused Bench Gate 4 wire checks
`internal/control` SHALL refuse `body-ned` (`MAV_FRAME_BODY_NED = 8`) `#84` velocity setpoints with `409` (`attitude_unmeasured`) and zero outbound UDP packets whenever `!target.HasAttitude` while preserving `local-ned` and `stop` lease releases, and focused Go integration checks SHALL verify peer admission/rejection, zero outbound packets on refused teleop, and unsigned `#76 COMMAND_LONG` -> wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)` settling to `rejected` without mutating vehicle state.

#### Scenario: Pre-EKF vehicle refuses body-ned teleop with zero UDP packets and settles wire MAV_RESULT_DENIED without vehicle mutation
- **WHEN** `control.Service` and host integration tests evaluate `body-ned` vs `local-ned` and `stop` teleop before and after `#31 ATTITUDE_QUATERNION`, peer allowlist filtering, and an unsigned `#76` answered with wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)`
- **THEN** unlisted peers are rejected, `body-ned` fails with `409 attitude_unmeasured` and zero outbound UDP packets until `#31` arrives while `local-ned` and `stop` succeed, and the unsigned command settles to `rejected` (`MAV_RESULT_DENIED`) without mutating vehicle state

### Requirement: Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
When `target.SigningActive` is true, `internal/control` SHALL reject `arm`, `mode-teleop`, `mode-autonomous`, and non-zero `#84` setpoints with `409` (`signing_holdoff_active` during `< 5 s` warmup or `clock_sync_unlocked` when `!ClockSyncLocked`) and zero UDP packets, add zero delay to eligible `disarm`, `hold-position`, or `stop` requests (preserving lease/peer/authority/ACK rules), expose single-source `GET /control/status`, and keep unsigned links unchanged.

#### Scenario: Signed link gates start/mode/non-zero teleop during 5-second warmup or unlocked clock while preserving immediate eligible disarm, hold-position, and stop semantics
- **WHEN** a signed vehicle connects (or recovers via `link_restored`) and `internal/control` receives `arm`, `mode-teleop`, `mode-autonomous`, non-zero `#84` setpoints, `disarm`, `hold-position`, a no-lease stop, and an eligible lease-release stop across `< 5 s` warmup, the `5 s` boundary with `clock_sync_locked == false`, and `>= 5 s` with `clock_sync_locked == true`
- **THEN** eligible `disarm`, `hold-position`, and stop requests incur zero warmup or clock-lock delay (signing and sending a zero frame immediately on lease release, and completing locally with no active lease), start/mode/non-zero `#84` fail closed with `409` and zero UDP packets until `>= 5 s` and `clock_sync_locked`, `GET /control/status` reports remaining holdoff, and afterward all actuation succeeds
