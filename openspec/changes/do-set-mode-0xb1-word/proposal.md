# Send DO_SET_MODE param2 as the f32-exact 0xB1 custom-mode word

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator switches a vehicle to teleop or autonomous mode, send the vehicle's own domain inside the encoded mode word instead of a bare mode index, and refuse locally without transmitting if the vehicle's domain is unknown or the encoded word would round when packed into a 32-bit float.
- When the simulated test vehicle receives a mode-switch command, accept only a valid encoded mode word matching its own domain and a non-disarmed mode, and deny bare mode indices, wrong-domain words, and disarmed words so the simulator matches the live vehicle edge.

Track: quick (tightens the existing `uxs-control` `MAV_CMD_DO_SET_MODE` encoding without adding a spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #60
Author: gemini (gemini-4-neon, high)
Approved-by:

## Why

The `bbstack` MAVLink edge (`boxbotix/bbstack#101`, `boxbotix/bbstack#102`) dropped the bare `CompanionMode` index form (`1.0`, `2.0`, `3.0`) of `MAV_CMD_DO_SET_MODE` (`176`) `param2` because PX4/RAS-A IOP v1.2 `main_mode` values (`MANUAL=1`, `ALTCTL=2`, `POSCTL=3`) alias those indices and stage the wrong mode. `bbops` still sends bare indices in `internal/control/service.go:999-1008` and accepts bare indices in `internal/e2eharness/harness.go:975-1000`.

## What changes

- Update `internal/control/service.go` (`ActionModeTeleop`, `ActionModeAutonomous`) to parse `ActuationTarget.Domain` into `mavcodec.VehicleDomain`, build the `0xB1` word with `mavcodec.EncodeCustomMode` (zero `LinkTier`, `HealthFlags`, and `ControlAuthority`), assert `uint32(float32(word)) == word` before sending, and refuse locally without persisting or sending if the domain is unknown or the float32 round-trip fails. Keep `Param1 = ModeFlagCustomModeEnabled (1)`, `Param3 = 0`, and `ActionHoldPosition` (`MAV_CMD_NAV_LOITER_UNLIM`) unchanged.
- Update `internal/e2eharness/harness.go` (`MAVCmdDoSetMode`) to require a finite integral `f32`-exact `uint32` `Param2`, decode it with `mavcodec.DecodeCustomMode`, require `cm.Domain == vs.domain` and `cm.CompanionMode != ModeDisarmed`, and return `MAVResultDenied` for anything else (including bare `1.0`, `2.0`, `3.0`).
- Add spec-attributed Go tests covering literal per-domain words (including `SurfaceBoat` `0xB1002100` / `0xB1002200`), unknown-domain refusal, failing `f32` round-trip (nonzero authority byte), harness denial/acceptance cases, and `task mutate:check` verification.

## Capabilities and impact

Modifies the existing `uxs-control` command execution requirement (`openspec/specs/uxs-control/spec.md`) with a scenario for `0xB1` `DO_SET_MODE` encoding and harness validation. Affects `internal/control` and `internal/e2eharness` only; zero gate files are modified. Cross-repo links from `boxbotix/bbstack#101` and `boxbotix/bbstack#102` to `boxbotix/bbops#60` are already present.
