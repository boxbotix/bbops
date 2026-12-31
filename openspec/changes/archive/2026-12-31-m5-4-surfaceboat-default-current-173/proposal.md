# Lower default mock-SITL SurfaceBoat startup current below 2D mission cruise speed

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the synthetic vehicle simulator or browser test harness starts a simulated surface boat without a custom environmental current command, seed its default northward water current well below the boat's autonomous waypoint cruise speed while keeping uncompensated environmental drift physics unchanged, so a freshly started surface boat both shows visible cross-current crab drift during autonomous orbit and completes multi-leg waypoint surveys across all headings instead of drifting away from the survey area.

Track: quick (lowers the unexported synthetic `SurfaceBoat` startup cross-current default in `internal/mocksitl/swarm.go` and updates literal fixtures and one existing scenario in `openspec/specs/host-runtime/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #173
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:00077df9d535

## Why

`internal/mocksitl/swarm.go:683` seeds `SurfaceBoat` peers with `crossCurrentNED = [1.8, 0.0]` m/s while `BoatDefaultCruiseSpeedMPS` is `1.5` m/s (`internal/mocksitl/mission.go:37`), and `recomputeEffectiveVelLocked` (`internal/mocksitl/swarm.go:1694-1697,1822-1826`) adds `crossCurrentNED` uncompensated to Pure Pursuit's water-relative `cmdVel` (`internal/mocksitl/mission.go:654-706`, matching `boxbotix/bbstack` `c3227154686a562c3871e92086ff9cd938d947a9` where companion guidance does not observe ambient drift). Because `1.8 m/s > 1.5 m/s`, the default `SurfaceBoat` in `task demo:mock-sitl` (`cmd/bbops-mock-sitl/main.go:127-136`) and `internal/e2eharness` (`internal/e2eharness/harness.go:447-465`) cannot make southward progress or complete a 2D survey without a manual `MAV_CMD_USER_1` current override (`internal/mocksitl/swarm_test.go:6158`).

## What changes

- Lower default `SurfaceBoat` startup `crossCurrentNED` in `internal/mocksitl/swarm.go:683` from `[1.8, 0.0]` to `[0.5, 0.0]` m/s (`< 1.5 m/s` `BoatDefaultCruiseSpeedMPS`, preserving `vel = [0.5, 3.2, 0.0]` / `-8.9°` Fossen Ch. 2 crab split in autonomous demo orbit and uncompensated `bbstack` `c3227154` drift physics while maintaining `1.0 m/s` net head-current groundspeed and `1.0 m < 3.0 m` cross-track equilibrium offset during 2D surveys), and sync `docs/BBSTACK_SITL.md:242` and `openspec/specs/host-runtime/spec.md`.
- Remove the manual `[0.5, 0.0]` `MAV_CMD_USER_1` override in `internal/mocksitl/swarm_test.go:6158-6167`, update literal startup-current and autonomous-orbit crab fixtures in `internal/mocksitl/swarm_test.go:1547-1567,2786,7157-7301`, `internal/host/soak_integration_test.go:519`, and `ui/e2e/cop-workspace.spec.ts:645,656`, add a multi-leg default-current `SurfaceBoat` survey completion test in `internal/mocksitl/swarm_test.go` proven with `task mutate` (`ateam mutate` `detection`), and verify default-current `SurfaceBoat` survey completion on `e2eharness.StartStack` in `internal/e2eharness/harness_test.go`.

## Capabilities and impact

Modifies one existing requirement in `openspec/specs/host-runtime/spec.md`; touches `internal/mocksitl`, `internal/host/soak_integration_test.go`, `internal/e2eharness/harness_test.go`, `ui/e2e/cop-workspace.spec.ts`, and `docs/BBSTACK_SITL.md` with zero new dependencies, zero exported API additions, and zero gate files.
