## MODIFIED Requirements

### Requirement: ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
`internal/control` and same-origin `POST /control/command` SHALL execute `#76 COMMAND_LONG` (`ARM_DISARM = 400`, mode/loiter `176`/`17`, and `sitl-local`-only `MAV_CMD_USER_1 = 31010`) with `Confirmation = 0` and zero retries, projecting `pending -> confirmed | rejected | commit_unknown | preempted` via `lifecycle.Manager` CAS in `ENTITY_STATES`, timing out dropped ACKs to `commit_unknown`, and revoking teleop + preempting `pending` commands on `direct-crsf-override`/`mcu-failsafe`.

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

## ADDED Requirements

### Requirement: One recovery-capable control persistence contract
`internal/control.Service` SHALL require a non-nil `RecoverableCommandStore` (rejecting untyped and typed `nil`), including atomic displacement transitions, displacement markers, consumed-ACK accounting, and history reads. It SHALL NOT admit write-only or non-atomic displacement modes, SHALL preserve existing persisted-history readers, and SHALL retain open-command peer displacement across every durable cut point.

#### Scenario: Unsupported or nil store cannot enable control
- **WHEN** a caller constructs `control.NewService` with `nil`, a typed-nil `*LifecycleStore`, or a store missing any `RecoverableCommandStore` method
- **THEN** incomplete stores fail to compile against `Options.Store`, `nil` / typed-nil stores return a construction error, and no control egress becomes available

#### Scenario: Open-command peer displacement survives every durable cut point without touching settled commands
- **WHEN** peer replacement displaces one or more open non-terminal commands on `(sysid, peer)` (including mixed `sitl-local` and standard actions or a transient failure on the first write in a flush batch) and the service restarts from any intermediate durable store snapshot
- **THEN** every open command affected by that peer replacement retains its displacement restriction on restart and cannot be confirmed by the displaced peer returning, while previously terminal commands remain unmodified
