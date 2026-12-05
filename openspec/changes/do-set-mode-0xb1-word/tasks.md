## Approval

- [ ] 1.1 Approve the `quick`-track proposal at the current `task spec:queue` digest. Hold: OPEN-Q proposal awaits owner approval
  Premise: `.agents/protocol.md:23`, `openspec/config.yaml:4-8`. Acceptance: `Approved-by:` (or `Judged-by:` under `hold_my_beer`) carries the current `task spec:queue` digest, this hold is removed in the same commit, and `task spec:check` passes. Gate files this change will modify: none.

## Implementation and verification

- [ ] 2.1 Update `DO_SET_MODE` (`ActionModeTeleop`, `ActionModeAutonomous`) in `internal/control/service.go` to map `ActuationTarget.Domain` to `mavcodec.VehicleDomain`, encode the `0xB1` word via `mavcodec.EncodeCustomMode` with zero `LinkTier`, `HealthFlags`, and `ControlAuthority`, assert `uint32(float32(word)) == word`, and keep `Param1 = 1`, `Param3 = 0`, and `ActionHoldPosition` (`MAV_CMD_NAV_LOITER_UNLIM`) unchanged.
  Premise: `internal/control/service.go:970-1036`, `internal/control/service.go:2567-2725`, `internal/mavcodec/custom_mode.go:212-247`, `internal/mavlink/tracker.go:126-155`. Acceptance: Encode from the target snapshot used to register the command, retaining the existing pre-send domain check. On an unknown domain or a lossy word, return an error before creating this command or sending its `COMMAND_LONG`. `ActionModeTeleop` and `ActionModeAutonomous` transmit `Param2 = float32(word)` matching literal per-domain hex words (`0xB1000100`/`0xB1000200`, `0xB1001100`/`0xB1001200`, `0xB1002100`/`0xB1002200`).

- [ ] 2.2 Update `applyVehicleCommandLocked` (`MAVCmdDoSetMode`) in `internal/e2eharness/harness.go` to validate `Param2` as an `f32`-exact `uint32`, decode via `mavcodec.DecodeCustomMode`, require `cm.Domain == vs.domain` and `cm.CompanionMode != mavcodec.ModeDisarmed`, and return `mavcodec.MAVResultDenied` for invalid input.
  Premise: `internal/e2eharness/harness.go:299-306`, `internal/e2eharness/harness.go:975-1000`, `internal/mavcodec/custom_mode.go:252-296`. Acceptance: Keep the existing authority gate (`internal/e2eharness/harness.go:976`, returning `MAVResultTemporarilyRejected` on direct CRSF override or MCU failsafe). When it permits a mode change, accept a decoded own-domain, non-disarmed word and apply the existing mode transition. Deny invalid input (including bare `1.0`/`2.0`/`3.0`, non-finite/out-of-range floats, wrong-domain words, and `ModeDisarmed` words) and preserve the current mode.

- [ ] 2.3 Add spec-attributed unit tests in `internal/control/control_test.go` and `internal/e2eharness/harness_test.go` using literal hex oracles (`0xB1002100`/`0xB1002200` for `SurfaceBoat`, plus `Quadcopter` and `Rover`), testing unknown-domain refusal through `SubmitCommand`, exercising the lossy word (nonzero authority byte such as `0xB10021FF`/`0xB1002101`) directly at the sender's conversion check, and exercising the harness acceptance/denial matrix plus a valid word under direct CRSF override or MCU failsafe; run `task mutate:check` and `task verify`.
  Premise: `internal/control/control_test.go:570-755`, `internal/e2eharness/harness_test.go:495-615`, `openspec/specs/uxs-control/spec.md:28-56`. Acceptance: `task verify` exits 0 on a clean tree and `task mutate:check` reports `detection` on the new sender and harness guards.

## Close

- [ ] 3.1 Obtain cross-provider `Verdict: APPROVE`, promote the `uxs-control` spec delta and archive `openspec/changes/do-set-mode-0xb1-word/` in one document-only commit, wait for coordinator release, merge `main` if behind, and arm squash auto-merge once required checks pass.
  Premise: `.agents/protocol.md:29`, `.agents/contracts/developer.md:23`. Acceptance: `task merge:check -- <pr>` passes, squash merge lands on `main`, and worktree plus remote branch are pruned.
