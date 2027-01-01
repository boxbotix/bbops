# uxs-control Specification

## Purpose
Defines the `bbops` non-retrying operator actuation and velocity teleop capability (`internal/control`, `internal/mavlink`, and same-origin HTTP `/control/command` + `/control/teleop` host surfaces), covering pin-on-admission per-`sysid` UDP peer endpoint pinning, `1 Hz` GCS `#0 HEARTBEAT` liveness, `< 250 ms` lease-bound at-most-once `#84 SET_POSITION_TARGET_LOCAL_NED` velocity teleop with `LinkTier`/`ControlAuthority` safety gates, ADR-111 Decision 3 non-retrying `#76 COMMAND_LONG` -> `#77 COMMAND_ACK` execution with `lifecycle.Manager` CAS state transitions (`pending -> confirmed | rejected | commit_unknown | preempted`), `sitl-local`-only `MAV_CMD_USER_1` fault injection, and synchronous hardware preemption revocation.

## Requirements

### Requirement: Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
`internal/mavlink` and `internal/control` SHALL pin each `allowed_peers`-gated `0xB1` session (`<vkey>`, `sysid 1..=254`, `compid = 1`) to its `netip.AddrPort` via internal 4-method `DatagramTransport` (`DSCP EF` `0x2E`/TOS `0xB8` UDP at startup), retire transient control state on eviction, resolve bare `sysid` only on new requests (pinning target; `409` if `>= 2` peers), send `#0/#76/#84` (`1 Hz` GCS `#0` while active) with `gcs_sysid`, and match `#77` per session.

#### Scenario: Spoofed UDP sender claiming an admitted sysid cannot redirect outbound actuation
- **WHEN** `(A, sysid = 1)` is admitted from peer `A` (`0xB1` `#0 HEARTBEAT`), an unlisted peer or unadmitted non-`#0` datagram arrives, and a second allowed peer `B != A` sends a `0xB1` `#0 HEARTBEAT` claiming `sysid = 1`
- **THEN** unlisted and unadmitted non-`#0` datagrams are rejected, and `(B, 1)` admits as a separate session without mutating `(A, 1)`'s `VehicleSnapshot` or freshness, redirecting `(A, 1)`'s TX target, or confirming `(A, 1)`'s `#76` commands
- **AND** bare-`sysid` `/control/*` calls fail closed with `409 ambiguous_vehicle_sysid` and zero outbound datagrams, unambiguous single-session bare-`sysid` calls apply only to new requests and keep the resolved target pinned, and `vehicle_id`-targeted frames transmit strictly to `A` or `B`

#### Scenario: Active operator control emits 1 Hz GCS HEARTBEAT and stops when idle
- **WHEN** an operator engages teleop or dispatches a discrete `#76` command for an admitted `(endpoint, sysid)` vehicle across multiple `1 s` ticks and subsequently disengages/completes with zero active sessions
- **THEN** `bbops` transmits `1 Hz` MAVLink v2 `#0 HEARTBEAT` frames (`MAV_TYPE_GCS = 6`, `custom_mode = 0`, `SystemID = gcs_sysid` defaulting to `255`) to active peer(s) while engaged and halts outbound GCS heartbeats once idle

#### Scenario: MAVLink UDP egress socket applies best-effort DSCP EF marking and warns on each refused option without blocking startup
- **WHEN** `internal/mavlink.Component` binds its default `UDPDatagramTransport` socket at startup (across IPv4, IPv6, and unspecified `::` dual-stack endpoints, using `LocalAddr` for addressing and retaining `UDPConn` only for existing socket callers) and sends `#0`, `#76`, and `#84` datagrams across partial or total QoS refusals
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
`internal/control` and `POST /control/command` SHALL send `#76` (`176`, `17`, `300`, `193`, `224`, and `sitl-local`-only `31010` preserving SITL drift; `Confirmation = 0`, zero retries), project `pending -> confirmed | rejected | commit_unknown | preempted` via `lifecycle.Manager` CAS from attributable `#77`, fence continuity (`31010` vs `400`), allow `disarm` and `mission-pause` supersession, and preempt operator commands on `P1`/`P4`.

#### Scenario: Dropped COMMAND_ACK transitions to commit_unknown with zero blind retries while HEARTBEAT updates vehicle state separately
- **WHEN** an operator dispatches a `#76 COMMAND_LONG` (`sitl-local` `Arm`/`Disarm` or `HoldPosition`), the vehicle's `#77 COMMAND_ACK` is dropped in transit past the ACK timeout, and a subsequent `#0 HEARTBEAT` reports the updated vehicle state without any `#77 COMMAND_ACK`
- **THEN** `bbops` transmits exactly `1` `#76 COMMAND_LONG` UDP datagram (`Confirmation = 0`, zero retries), transitions the command entity in `ENTITY_STATES` from `pending` to `commit_unknown` upon timeout, updates the live vehicle state from `#0 HEARTBEAT`, and keeps the command entity in `commit_unknown` unless an unambiguous `#77 COMMAND_ACK` attributable to that command arrives

#### Scenario: SITL fault injection command MAV_CMD_USER_1 is refused outside sitl-local LinkTier
- **WHEN** a client requests `arm`, `disarm`, `sitl-companion-blackout`, `sitl-crsf-override`, or `sitl-cross-current` (`MAV_CMD_USER_1 (31010)`) against a vehicle whose `linkTier` is `"direct-bench"`, `"mesh-high-rate"`, or `"mesh-supervisory"` (or whose `sitl-local` heartbeat is unconfirmed or uncertain)
- **THEN** `internal/control` rejects the command with `403 sitl_only_action` before UDP serialization (naming `"Use RC hardware arm switch"` for `arm` and `disarm`) and transmits zero `#76` packets

#### Scenario: Positional MAV_CMD_USER_1 SITL Fault Lab and Option-B SITL Arm and Disarm preserve commanded session drift and wire parity with mocksitl
- **WHEN** `control.Service` dispatches `sitl-cross-current` (non-zero `[north, east]` and explicit `[0, 0]`), `sitl-companion-blackout` (default `350 ms` or exact integer `1..=16_777_216`), `sitl-crsf-override` (`1` or `0`), `disarm` (`param5 = 0`), and `arm` (`param5 = 1`) to `sitl-local` `internal/mocksitl` peers, alongside invalid blackout/CRSF parameters and `P1`/`P4` preemption checks
- **THEN** invalid blackout or CRSF switch parameters fail closed locally (`400`) with zero UDP packets, while `P1` blocks `arm`/`disarm` and `P4` blocks `arm` (armed or disarmed) while keeping armed `P4` emergency `disarm` available
- **AND** outbound `#76` frames use `bbstack`'s positional `MAV_CMD_USER_1 (31010)` layout (`-1` on untouched `param2`/`param5`, resending each vehicle's `[0, 0]`-initialized post-send commanded `[param3, param4]` drift across blackout, CRSF, arm, and disarm within the session; `#160`) so `mocksitl` returns `MAV_RESULT_ACCEPTED` without unintended disarm or commanded-drift loss

#### Scenario: Non-retrying 300/193/224 mission execution commands enforce exact integer bounds, loaded Quadcopter domain denial, wire MAV_RESULT_FAILED parity, and immediate mission-pause supersession
- **WHEN** `control.Service` evaluates `mission-start` (`300`), `mission-pause` (`193`, `Param1 = 0`), `mission-continue` (`193`, `Param1 = 1`), and `mission-set-current` (`224`) across invalid/fractional JSON tokens, an armed healthy `sitl-local` `Quadcopter` holding a valid uploaded plan (`MAV_RESULT_DENIED`), out-of-range `224` (`MAV_RESULT_FAILED`), accepted 2D runs, and `mission-pause` issued while `mission-continue` is `pending`
- **THEN** invalid or fractional parameter tokens fail closed locally (`400 invalid_command_param`) with zero UDP packets, while wire `MAV_RESULT_ACCEPTED`, loaded-`Quadcopter` `MAV_RESULT_DENIED`, and `MAV_RESULT_FAILED` replies settle to `confirmed` and `rejected` respectively with zero `#76` retries
- **AND** `mission-pause` transmits immediately when `mission-continue` is `pending` on shared `cmdID = 193`, moving the unacknowledged `mission-continue` to `commit_unknown` with pool ambiguity accounting so neither command falsely confirms from an ambiguous `#77 (193)` while stopping the vehicle

#### Scenario: Hardware CRSF override or MCU failsafe edge immediately preempts active teleop and pending commands
- **WHEN** a vehicle has an active `#84` teleop lease and a reserved or in-flight `pending` operator `#76` command (including eligible emergency `disarm` versus non-`disarm` commands) when `internal/mavlink` ingests a `#0 HEARTBEAT` edge for `direct-crsf-override`, `mcu-failsafe`, or `link_lost`
- **THEN** `internal/control` synchronously revokes the `#84` teleop lease, preserves existing early-ACK processing and `direct-crsf-override`/`link_lost` preemption, transitions operator commands to `preempted` via CAS except eligible `disarm` on non-`link_lost` `mcu-failsafe` edges, and blocks new teleop nudges until explicit `companion-teleop` re-engagement

#### Scenario: Matching disarmed telemetry or wrapped prior ACK does not establish acceptance of Disarm
- **WHEN** `Disarm` times out, or encounters a wrapped `#77 COMMAND_ACK` on an unsigned non-loopback peer, after a sequence gap or unconfirmed pending gap since dispatch, or with unresolved prior-command/credit debt (including after preemption plus an unmatched wrapped receipt), and a fresh `#0 HEARTBEAT` reports disarmed
- **THEN** live vehicle telemetry updates to disarmed, duplicate/wrap-credit accounting stays intact, the `Disarm` command remains `commit_unknown`, and zero `#76` retransmissions occur

#### Scenario: Unambiguous on-time or late COMMAND_ACK resolves command acceptance without claiming physical completion
- **WHEN** a sole eligible `pending` or timed-out `commit_unknown` command with intact continuity, reset, and prior-command fences receives `#77 COMMAND_ACK` (including `>= 256`-frame wraps on the same continuous link excluded from replay by verified signed ingress or by forward, confirmed-head, zero-gap direct-loopback `SeqGapCount` continuity)
- **THEN** `internal/control` transitions the command to `confirmed` or `rejected` respectively with the concrete `MAV_RESULT`, without claiming physical motion or disarm completion

#### Scenario: Restart and peer return preserve open command uncertainty without mutating terminal rows
- **WHEN** unresolved commands recover across a restart (including clock-rollback timestamps, legacy bit-27 fallback rows, pre-upgrade bench `cmdID = 400` `arm`/`disarm` rows versus `sitl-local` `cmdID = 31010` `arm`/`disarm` rows, or a returning same-key continuity-displaced peer) alongside an earlier already-settled terminal command (`confirmed`, `rejected`, or `preempted`)
- **THEN** recovery orders history deterministically without cycles, derives `sitl-local` tier continuity from `cmdID == 31010` so pre-upgrade bench `400` rows retain their original `400` ACK pool and non-SITL continuity while `31010` rows displace off `sitl-local`, and does not rewrite the settled terminal command's phase or `uxs.command.displaced` predicate

#### Scenario: DO_SET_MODE sends f32-exact 0xB1 custom-mode words and refuses unknown domains or lossy words
- **WHEN** an operator dispatches `mode-teleop` or `mode-autonomous` for a vehicle with a known domain (`Quadcopter`, `Rover`, or `SurfaceBoat`), for a vehicle with an unknown domain, or when encoding a `0xB1` word whose `float32` conversion loses precision
- **THEN** `internal/control` encodes `Param2` from the target snapshot used to register the command (retaining the pre-send domain check) and sends `Param1 = 1`, `Param3 = 0`, and `Param2 = float32(word)` matching the exact per-domain `0xB1` words (`0xB1002100`/`0xB1002200` for `SurfaceBoat`)
- **AND** on an unknown domain or lossy word, `internal/control` returns an error before creating that command or sending its `#76 COMMAND_LONG`

#### Scenario: Simulated harness enforces authority gate and 0xB1 custom-mode word validation on DO_SET_MODE
- **WHEN** a command-capable (`!PoseLess`) `internal/mocksitl` peer (including disarmed colliding peers) versus a `PoseLess` bench peer receives `MAV_CMD_DO_SET_MODE` carrying `Param1` (`MAV_MODE_FLAG_CUSTOM_MODE_ENABLED`) and an own-domain non-disarmed `0xB1` word (under companion authority and under `P1`/`P4`), missing `Param1` flag, bare `1.0`/`2.0`/`3.0`, a wrong-domain word, or a `Disarmed` word
- **THEN** command-capable (`!PoseLess`) peers enforce `bbstack @ 327a2f15` `Param1` custom-mode flag and f32-exact own-domain non-disarmed `0xB1` word validation, accepting valid words while preserving `P1`/`P4` hardware authority and denying invalid inputs without mutation, whereas `PoseLess` bench peers return `MAV_RESULT_DENIED` on every targeted `#76` without state change

#### Scenario: Silent or post-restart open commands remain isolated from same-sysid activity and ACKs on other vehicle keys
- **WHEN** vehicle `A` (`sysid = 1`) has an open `pending` or `commit_unknown` command and either goes silent (`link_lost`) or the host restarts (`Recover`), vehicle `B != A` (`sysid = 1`) sends `#0 HEARTBEAT` and `#77 COMMAND_ACK` first, and `A` subsequently returns (alongside session eviction and re-admission checks)
- **THEN** admission, heartbeats, and `#77 COMMAND_ACK` frames from `B` never mark `A`'s command `DisplacedBroken` and never settle `A`'s command, while `A`'s command reconciles strictly against `A`'s recorded target and peer preserving existing expiry, ACK-fence, and same-key continuity/safety gates
- **AND** eviction retires transient per-session control state while preserving durable commands and replay protection so late work from an evicted session cannot authorize a re-admitted one

### Requirement: One recovery-capable control persistence contract
`internal/control.Service` SHALL require a non-nil `RecoverableCommandStore` (rejecting untyped and typed `nil`), including atomic displacement transitions, displacement markers, consumed-ACK accounting, and history reads. It SHALL NOT admit write-only or non-atomic displacement modes, SHALL preserve existing persisted-history readers, and SHALL retain open-command same-key target-continuity displacement across every durable cut point without cross-key displacement.

#### Scenario: Unsupported or nil store cannot enable control
- **WHEN** a caller constructs `control.NewService` with `nil`, a typed-nil `*LifecycleStore`, or a store missing any `RecoverableCommandStore` method
- **THEN** incomplete stores fail to compile against `Options.Store`, `nil` / typed-nil stores return a construction error, and no control egress becomes available

#### Scenario: Open-command peer displacement survives every durable cut point without touching settled commands
- **WHEN** a same-key target-continuity break (such as domain, authority-incarnation, or `sitl-local` link-tier change on that vehicle key, or a missing recorded peer) displaces open non-terminal commands (including mixed `sitl-local`/standard actions or transient first-write flush failures) and the service restarts from any intermediate snapshot
- **THEN** every open command affected by that continuity break retains `DisplacedBroken` on restart and cannot be confirmed when that peer returns, while previously terminal commands and commands belonging to other vehicle keys remain unmodified

### Requirement: Attitude-gated Body NED velocity setpoint refusal and focused Bench Gate 4 wire checks
`internal/control` SHALL refuse `body-ned` (`MAV_FRAME_BODY_NED = 8`) `#84` velocity setpoints with `409` (`attitude_unmeasured`) and zero outbound UDP packets whenever `!target.HasAttitude` while preserving `local-ned` and `stop` lease releases, and focused Go integration checks SHALL verify peer admission/rejection, zero outbound packets on refused teleop, and unsigned `#76 COMMAND_LONG` -> wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)` settling to `rejected` without mutating vehicle state.

#### Scenario: Pre-EKF vehicle refuses body-ned teleop with zero UDP packets and settles wire MAV_RESULT_DENIED without vehicle mutation
- **WHEN** `control.Service` and host integration tests evaluate `body-ned` vs `local-ned` and `stop` teleop before and after `#31 ATTITUDE_QUATERNION`, peer allowlist filtering, and an unsigned `#76` answered with wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)`
- **THEN** unlisted peers are rejected, `body-ned` fails with `409 attitude_unmeasured` and zero outbound UDP packets until `#31` arrives while `local-ned` and `stop` succeed, and the unsigned command settles to `rejected` (`MAV_RESULT_DENIED`) without mutating vehicle state

### Requirement: Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
When `target.SigningActive` is true, `internal/control` SHALL reject `arm`, `mode-{teleop,autonomous}`, `mission-{start,continue,set-current}`, `/control/mission/*`, and non-zero `#84` with `409` (`signing_holdoff_active` `< 5 s` or `clock_sync_unlocked`) and zero UDP packets, add zero delay to eligible `disarm`, `hold-position`, `mission-pause`, or `stop` (keeping `403 sitl_only_action` on non-SITL `arm`/`disarm`), serve `GET /control/status`, and keep unsigned links unchanged.

#### Scenario: Signed link gates start/mode/non-zero teleop during 5-second warmup or unlocked clock while preserving immediate eligible disarm, hold-position, and stop semantics
- **WHEN** a signed vehicle connects or recovers and `internal/control` receives `arm`, `mode-{teleop,autonomous}`, `mission-{start,continue,set-current}`, `/control/mission/*`, non-zero `#84`, `disarm`, `hold-position`, `mission-pause`, and `stop` across `< 5 s` warmup, `>= 5 s` with `!clock_sync_locked`, and `>= 5 s` with `clock_sync_locked`
- **THEN** non-`sitl-local` `arm` and `disarm` fail closed with `403 sitl_only_action` and zero UDP packets, while eligible `sitl-local` `disarm`, `hold-position`, `mission-pause`, and stop requests incur zero warmup or clock-lock delay
- **AND** `arm`, `mode-{teleop,autonomous}`, `mission-{start,continue,set-current}`, `/control/mission/*`, and non-zero `#84` fail closed with `409` and zero UDP packets until `>= 5 s` and `clock_sync_locked`, `GET /control/status` reports remaining per-vehicle holdoff, and afterward eligible calls succeed

### Requirement: Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
`internal/control` and `internal/host` SHALL serve readiness-gated (`503`), Host/Origin (`403`), `POST`-only (`405`) `/control/mission/{upload,download,clear}` (`64`/`16`/`16 KiB`) under `<vkey>`, non-supervisory, `P1`/`P4`, signing (`403` off loopback), and `1`-per-`<vkey>` gates, bounding JSON ints/`128` items pre-decode, retrying `#44`/final `#73`, confirming via read-back (`504` with wait pre-send on latched signed `#43`/`#51` or prior reply), and mapping `MAV_MISSION_RESULT`.

#### Scenario: Candidate mission upload and clear pre-validate 0xB1 bounds, treat acceptance ACKs as ambiguous, and enforce signed or loopback-bounded read-back attribution
- **WHEN** `POST /control/mission/{upload,clear,download}` evaluate disallowed, unsigned non-loopback, or invalid-§2 calls, valid `1..=128` plans across dropped frames and `256`-packet wraps, zero-retry duplicated `#47(ACCEPTED)` ACKs, network-duplicated `#43/#51` requests with `256`-wrapped second `#44(0)` or equal-length `#73` replies, unanswered prior retries, active `Running`, and `mission-start` cancellation
- **THEN** disallowed, unsigned non-loopback (`403`), or invalid § 2 requests fail closed (`403`/`405`/`409`/`400` naming `MAV_MISSION_RESULT`) with zero UDP datagrams without blocking `< 250 ms` deadman expiry or stop commands, while upload retries `#44` until first `#51`, answers expected/repeated `#51` without periodic intermediate `#73` resends, and retries only final `#73`
- **AND** upload and clear treat `#47(ACCEPTED)` as ambiguous even on first attempt and reuse same-slot download, accepting `#44` and each `#73` in standalone download and verification only when signed replay watermarks or trusted loopback delivery with zero unresolved prior retries exclude any prior response (else returning `504 mission_commit_unknown`, and `409` on wire denials/cancellations)

#### Scenario: Oversized-exponent and over-capacity mission upload and command integer tokens fail closed before big-number parsing or per-item decode
- **WHEN** `POST /control/mission/upload` (up to the `64 KiB` cap across `> 128` and `<= 128` items, including repeated `items` fields) and `POST /control/command` exact-integer actions evaluate numeric tokens whose byte length or signed decimal exponent exceeds `int64` (`32` bytes, `±19`) or `uint32` (`24` bytes, `±10`) bounds alongside `> 128`-item upload arrays
- **THEN** both exact JSON integer helpers reject out-of-bounds token lengths and signed decimal exponents before `math/big` parsing while preserving exact integer and caller range checks within bounds
- **AND** `POST /control/mission/upload` checks each supplied `items` array against `128` (`400 mission_no_space`, `MAV_MISSION_NO_SPACE`) before decoding its waypoints, preserves strict waypoint errors when a later `items` field follows, and returns `400` in `< 50 ms` on `64 KiB`-cap oversized-exponent bodies with zero outbound UDP datagrams

#### Scenario: Latched unanswered signed count and item requests fail before sending without extending the 5-second lockout
- **WHEN** a signed `#43` or `#51(seq)` step latches an unanswered outbound timestamp within the `5 s` (`500,000`-tick) peer clock bound and standalone `POST /control/mission/download` (including cold/overdue heartbeat with active lease loop), verification `requestAttributableCount`, or `requestAttributableItem` runs before `LastInboundSigTimestamp > outTs + 500,000`
- **THEN** standalone `DownloadMission` refused at entry on a latched `#43` returns `504 mission_commit_unknown` naming remaining wait in ms before `activeMissions` registration or heartbeat work with zero UDP datagrams
- **AND** `requestAttributableCount` and `requestAttributableItem` return `504 mission_commit_unknown` naming remaining wait with zero UDP datagrams from the refused step, preserving `UploadMission`/`ClearMission` pre-verification sends, standalone `DownloadMission` `#43 -> #44` `#51`-latch fencing, and the original latch timestamp until `LastInboundSigTimestamp > outTs + 500,000`

#### Scenario: Read-only mission download and clear round-trip integer coordinates and NaN yaw losslessly and enforce 128-item peer bounds
- **WHEN** `POST /control/mission/download` and `POST /control/mission/clear` run against `internal/mocksitl` peers with empty stores (`count = 0`), `1..=128` waypoints carrying `nil` (`NaN`) and finite `yaw_deg` across dropped `#43/#51/#45` packets, active `Running` (`MAV_MISSION_DENIED`), and a rogue `#44.Count > 128` peer
- **THEN** `download` transmits `#43 -> #44 -> #51/#73 -> #47(ACCEPTED)` and returns exact `int32` `lat_e7`/`lon_e7`, `frame`, `alt_m`, `accept_radius_m`, and `nil`/finite `yaw_deg` (`count = 0` returning `[]`, and `Count > 128` failing closed without unbounded requests)
- **AND** `clear` transmits `#45 -> #47`, succeeding on stopped stores (`no-mission`, `total = 65535`) and returning `409 mission_denied` (`MAV_MISSION_DENIED`) when `Running`
