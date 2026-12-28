## MODIFIED Requirements

### Requirement: ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
`internal/control` and `POST /control/command` SHALL send `#76` (`0xB1` `176`, `17`, and `sitl-local`-only positional `31010` for `arm`, `disarm`, and `sitl-*` preserving commanded SITL drift and rejecting non-SITL calls before send; `Confirmation = 0`, zero retries), project `pending -> confirmed | rejected | commit_unknown | preempted` via `lifecycle.Manager` CAS (requiring attributable `#77`, never `#0`), fence continuity per key (`31010` vs `400`), and preempt operator commands on `P1`/`P4`.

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

#### Scenario: Hardware CRSF override or MCU failsafe edge immediately preempts active teleop and pending commands
- **WHEN** a vehicle has an active `#84` teleop lease and an in-flight `pending` operator `#76` command when `internal/mavlink` ingests a `#0 HEARTBEAT` edge transitioning `ControlAuthority` to `direct-crsf-override` or `mcu-failsafe`
- **THEN** `internal/control` synchronously revokes the `#84` teleop lease on the edge callback, transitions the in-flight operator command entity in `ENTITY_STATES` to `preempted` via revision-fenced CAS, and blocks new teleop nudges until authority returns to `companion-teleop` and the operator explicitly re-engages

#### Scenario: Matching disarmed telemetry or wrapped prior ACK does not establish acceptance of Disarm
- **WHEN** `Disarm` times out or encounters a duplicate/wrap-ambiguous prior `Arm` `#77 COMMAND_ACK` and a fresh `#0 HEARTBEAT` reports the vehicle disarmed
- **THEN** live vehicle telemetry updates to disarmed, the `Disarm` command remains `commit_unknown`, and zero `#76` retransmissions occur

#### Scenario: Unambiguous on-time or late COMMAND_ACK resolves command acceptance without claiming physical completion
- **WHEN** an in-flight `pending` or timed-out `commit_unknown` command receives an accepted or negative `#77 COMMAND_ACK` that remains unambiguously attributable under recorded target/peer continuity, sequence/order, and pool uncertainty fences
- **THEN** `internal/control` transitions the command to `confirmed` or `rejected` respectively with the concrete `MAV_RESULT`, without claiming physical motion or disarm completion

#### Scenario: Restart and peer return preserve open command uncertainty without mutating terminal rows
- **WHEN** unresolved commands recover across a restart (including clock-rollback timestamps, legacy bit-27 fallback rows, pre-upgrade bench `cmdID = 400` `arm`/`disarm` rows versus `sitl-local` `cmdID = 31010` `arm`/`disarm` rows, or a returning same-key continuity-displaced peer) alongside an earlier already-settled terminal command (`confirmed`, `rejected`, or `preempted`)
- **THEN** recovery orders history deterministically without cycles, derives `sitl-local` tier continuity from `cmdID == 31010` so pre-upgrade bench `400` rows retain their original `400` ACK pool and non-SITL continuity while `31010` rows displace off `sitl-local`, and does not rewrite the settled terminal command's phase or `uxs.command.displaced` predicate

#### Scenario: DO_SET_MODE sends f32-exact 0xB1 custom-mode words and refuses unknown domains or lossy words
- **WHEN** an operator dispatches `mode-teleop` or `mode-autonomous` for a vehicle with a known domain (`Quadcopter`, `Rover`, or `SurfaceBoat`), for a vehicle with an unknown domain, or when encoding a `0xB1` word whose `float32` conversion loses precision
- **THEN** `internal/control` encodes `Param2` from the target snapshot used to register the command (retaining the pre-send domain check) and sends `Param1 = 1`, `Param3 = 0`, and `Param2 = float32(word)` matching the exact per-domain `0xB1` words (`0xB1002100`/`0xB1002200` for `SurfaceBoat`)
- **AND** on an unknown domain or lossy word, `internal/control` returns an error before creating that command or sending its `#76 COMMAND_LONG`

#### Scenario: Simulated harness enforces authority gate and 0xB1 custom-mode word validation on DO_SET_MODE
- **WHEN** the unified `internal/mocksitl`-backed simulated peer (`internal/e2eharness` / `internal/mocksitl`) receives `MAV_CMD_DO_SET_MODE` carrying `Param1` (`MAV_MODE_FLAG_CUSTOM_MODE_ENABLED`) and an own-domain non-disarmed `0xB1` word (both under companion authority and under direct CRSF override or MCU failsafe), missing `Param1` custom-mode flag, bare `1.0`/`2.0`/`3.0`, a wrong-domain word, or a `Disarmed` word
- **THEN** the simulator enforces `bbstack @ 327a2f15` `Param1` custom-mode flag and f32-exact own-domain non-disarmed `0xB1` word validation, accepts valid own-domain non-disarmed `0xB1` words while preserving `AuthorityDirectCRSFOverride` (`P1`) and `AuthorityMCUFailsafe` (`P4`) hardware authority without overwriting them to companion authority, and returns `MAV_RESULT_DENIED` with zero state mutation for invalid inputs

#### Scenario: Silent or post-restart open commands remain isolated from same-sysid activity and ACKs on other vehicle keys
- **WHEN** vehicle `A` (`sysid = 1`) has an open `pending` or `commit_unknown` command and either goes silent (`link_lost`) or the host restarts (`Recover`), vehicle `B != A` (`sysid = 1`) sends `#0 HEARTBEAT` and `#77 COMMAND_ACK` first, and `A` subsequently returns (alongside session eviction and re-admission checks)
- **THEN** admission, heartbeats, and `#77 COMMAND_ACK` frames from `B` never mark `A`'s command `DisplacedBroken` and never settle `A`'s command, while `A`'s command reconciles strictly against `A`'s recorded target and peer preserving existing expiry, ACK-fence, and same-key continuity/safety gates
- **AND** eviction retires transient per-session control state while preserving durable commands and replay protection so late work from an evicted session cannot authorize a re-admitted one
