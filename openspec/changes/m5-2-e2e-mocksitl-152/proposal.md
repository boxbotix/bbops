# Unify Playwright vehicle simulation in internal/e2eharness onto internal/mocksitl

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the synthetic vehicle swarm starts, communicates over signed or unsigned loopback sockets, or runs automated test controls, keep existing swarm defaults while allowing explicit peers to declare system identifier, domain, link tier, initial flight mode, optional starting position, and pose-less bench mode (deriving initial armed state and control authority from the initial flight mode, while pose-less mode requires disarmed startup, omits pose frames, and denies incoming commands without changing state), and support dynamic colliding-endpoint peers, message signing with replay watermarks and verified actuation counters, link-tier and clock-lock transitions, periodic telemetry pause, acknowledgement-drop ordering that withholds the state heartbeat through the acknowledgement timeout and then reports on the regular heartbeat cadence, and hardware radio-override or trunk-disconnect bursts inside the shared mock simulator.
- When the browser test harness and end-to-end qualification suites run, remove the duplicate vehicle simulator, geodesy math, and command state machine from the harness so it delegates all simulated vehicles to the shared mock simulator while keeping external contact seeding, offline map tile fixtures, and loopback video signaling in the harness, and align browser and harness expectations with live autonomous orbiting vehicles and command-capable mode acceptance.

Track: design (modifies requirements across three capabilities under `openspec/specs/`: `host-runtime`, `uxs-control`, and `cop-ui`).
Issue: #152
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:1d4f4adbe044

## Why

`internal/e2eharness/harness.go` (~1,762 lines) maintains a second MAVLink v2 UDP vehicle simulator—duplicating WGS-84 geodesy, quaternion helpers, per-vehicle socket loops, motion integration, and `#76` / `#84` command state machines separately from `internal/mocksitl/swarm.go` (for example booting frozen `ModeTeleopVelocity` stub vehicles, omitting `MAV_MODE_FLAG_CUSTOM_MODE_ENABLED` checks on `DO_SET_MODE`, rejecting `P1`/`P4` `NAV_LOITER_UNLIM` / `DO_SET_MODE` with `MAV_RESULT_TEMPORARILY_REJECTED` instead of `bbstack @ 327a2f15` authority-preserving acceptance, and mutating `LinkTier` on `PulseCRSFOverride`). Those simulator divergences repeatedly allowed green Playwright runs while live `cmd/bbops-mock-sitl` operator workflows differed.

## What changes

- Extend `internal/mocksitl` (`Config.SigningKey`, `Config.Peers` / `PeerSpec` deriving startup armed state and authority from `Mode` with `PoseLess` enforcing disarmed pose-free `#76` denial, `Swarm.AddPeer`, `PeerStats`, `InjectForgedAndReplay`, and explicit test-control hooks `SetVehicleLinkTier`, `SetClockSyncLocked`, `SetPeriodicTelemetryPaused`, `SetDropCommandAck`, `SetVehicleLocalKinematics`, `PulseCRSFOverride`, `RestoreCompanionTeleop`, `TriggerTrunkPull`, and `RestoreTrunkHealth`) using `Swarm`'s single command, deadline, and velocity dispatcher while keeping default `cmd/bbops-mock-sitl` behavior unchanged.
- Delete `vehicleSimState`, duplicate WGS-84/Euler math, UDP peer loops, and all `#76` / `#84` handlers from `internal/e2eharness/harness.go` (~1,300 lines removed), keeping `host.StartEphemeral` composition, `ExternalContactSeed` / `missionNodeSeed` SKG fixtures, `-seed-demo-tiles` PMTiles fixtures, and `fixtures.ts` WHEP loopback signaling in `e2eharness` / `ui/e2e`.
- Reconcile `internal/e2eharness` Go tests, all 7 Playwright E2E suites (`cop-workspace.spec.ts`, `bench-gate4.spec.ts`, `mavlink-signing.spec.ts`, `whep-video.spec.ts`, `viewport-globe.spec.ts`, `ui-optics.spec.ts`, `cop-director.spec.ts`), and canonical `host-runtime`, `uxs-control`, and `cop-ui` specs onto the unified `mocksitl`-backed harness.

## Capabilities and impact

Modifies `openspec/specs/host-runtime/spec.md`, `openspec/specs/uxs-control/spec.md`, and `openspec/specs/cop-ui/spec.md`; adds zero dependencies and touches zero gate files.
