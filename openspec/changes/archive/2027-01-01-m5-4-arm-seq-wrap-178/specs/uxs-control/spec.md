## MODIFIED Requirements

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
