# Unify Playwright vehicle simulation in internal/e2eharness onto internal/mocksitl

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the synthetic vehicle swarm starts, communicates over signed or unsigned loopback sockets, or runs automated test controls, configure explicit vehicle peers, pose-less pre-alignment bench peers, dynamic colliding-endpoint peers, message signing with replay watermarks and verified actuation counters, link-tier and clock-lock transitions, telemetry pause and acknowledgement-drop fault hooks, and hardware radio-override or trunk-disconnect bursts inside the shared mock simulator while preserving its single command, velocity, and orbit state machine.
- When the browser test harness and end-to-end qualification suites run, remove the duplicate vehicle simulator, geodesy math, and command state machine from the harness so it delegates all simulated vehicles to the shared mock simulator while keeping external contact seeding, offline map tile fixtures, and loopback video signaling in the harness, and align browser and harness expectations with live autonomous orbiting vehicles and the shared mode-command authority contract.

Track: design (modifies requirements across three capabilities under `openspec/specs/`: `host-runtime`, `uxs-control`, and `cop-ui`).
Issue: #152
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

`internal/e2eharness/harness.go` (~1,762 lines) maintains a second MAVLink v2 UDP vehicle simulator—duplicating WGS-84 geodesy, quaternion helpers, per-vehicle socket loops, motion integration, and `#76` / `#84` command state machines separately from `internal/mocksitl/swarm.go` (for example booting frozen `ModeTeleopVelocity` stub vehicles, omitting `MAV_MODE_FLAG_CUSTOM_MODE_ENABLED` checks on `DO_SET_MODE`, rejecting `P1`/`P4` `NAV_LOITER_UNLIM` / `DO_SET_MODE` with `MAV_RESULT_TEMPORARILY_REJECTED` instead of `bbstack @ 327a2f15` authority-preserving acceptance, and mutating `LinkTier` on `PulseCRSFOverride`). Those simulator divergences repeatedly allowed green Playwright runs while live `cmd/bbops-mock-sitl` operator workflows differed.

## What changes

- Extend `internal/mocksitl` (`Config.SigningKey`, `Config.Peers` / `PeerSpec`, `Swarm.AddPeer`, `PeerStats`, `InjectForgedAndReplay`, and explicit test-control hooks `SetVehicleLinkTier`, `SetClockSyncLocked`, `SetPeriodicTelemetryPaused`, `SetDropCommandAck`, `SetVehicleLocalKinematics`, `PulseCRSFOverride`, `RestoreCompanionTeleop`, `TriggerTrunkPull`, and `RestoreTrunkHealth`) using `Swarm`'s single command, deadline, and velocity dispatcher while keeping default `cmd/bbops-mock-sitl` behavior unchanged.
- Delete `vehicleSimState`, duplicate WGS-84/Euler math, UDP peer loops, and all `#76` / `#84` handlers from `internal/e2eharness/harness.go` (~1,300 lines removed), keeping `host.StartEphemeral` composition, `ExternalContactSeed` / `missionNodeSeed` SKG fixtures, `-seed-demo-tiles` PMTiles fixtures, and `fixtures.ts` WHEP loopback signaling in `e2eharness` / `ui/e2e`.
- Reconcile `internal/e2eharness` Go tests, all 7 Playwright E2E suites (`cop-workspace.spec.ts`, `bench-gate4.spec.ts`, `mavlink-signing.spec.ts`, `whep-video.spec.ts`, `viewport-globe.spec.ts`, `ui-optics.spec.ts`, `cop-director.spec.ts`), and canonical `host-runtime`, `uxs-control`, and `cop-ui` specs onto the unified `mocksitl`-backed harness.

## Capabilities and impact

Modifies `openspec/specs/host-runtime/spec.md`, `openspec/specs/uxs-control/spec.md`, and `openspec/specs/cop-ui/spec.md`; adds zero dependencies and touches zero gate files.
