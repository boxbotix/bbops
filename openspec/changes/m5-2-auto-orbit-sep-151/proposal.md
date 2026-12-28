# Boot cruising mock-SITL vehicles in Autonomous mode, resume orbit without teleporting, and label ownship-relative map separation

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the synthetic multi-domain simulator starts or switches vehicle flight modes, start cruising vehicles in autonomous velocity mode under autonomous companion authority, derive active autonomous orbit directly from armed autonomous mode and authority rather than a permanent manual-control latch, stop both commanded and cruise velocity cleanly during position hold while preserving configured environmental drift, and re-anchor the closed-form orbit offset to the vehicle's current horizontal coordinates whenever autonomous mode resumes so the vehicle continues orbiting smoothly from where it sits without jumping back to its startup origin.
- When the tactical map plans and draws vehicle and contact callouts around an active selected or camera-tethered ownship vehicle, format every other positioned entity's separation line with an explicit reference prefix naming that ownship vehicle (including endpoint disambiguation when vehicles share the same identifier), omit the self-referential zero-distance separation line and tighten the occupied callout height on the reference ownship vehicle itself, and leave camera-center distance lines unprefixed when no positioned ownship reference is active.

Track: design (modifies requirements across two capabilities under `openspec/specs/`: `host-runtime` and `cop-ui`).
Issue: #151
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

1. `internal/mocksitl/swarm.go` seeds all cruising demo vehicles (`Quadcopter`, `Rover`, `SurfaceBoat`) reporting `ModeTeleopVelocity` (`AuthorityCompanionTeleop`) in `#0 HEARTBEAT` while flying scripted autonomous orbits whenever `!teleopControlled`, causing `ControlPanel.svelte` to highlight `Teleop Mode` during automatic cruise; once manual teleop or `Hold Position` runs, `clearCommandedMotionLocked` sets `teleopControlled = true` permanently, so switching to `Auto Mode` (`DO_SET_MODE` `ModeAutonomousVelocity`) leaves the vehicle stationary (and simply clearing the latch would snap `ned` back to startup `homeNED`).
2. `ui/src/lib/viewport/reticle-lod.ts` and `ui/src/lib/components/TacticalCanvas.svelte` render an unlabeled third callout line (`74m 118°`, and `0m 000°` on the reference vehicle itself) relative to the tethered or selected ownship, so stopping Vehicle A and selecting moving Vehicle B makes stationary Vehicle A's unlabeled numbers keep ticking continuously on the map.

## What changes

- Seed `internal/mocksitl/swarm.go` cruising vehicles in `ModeAutonomousVelocity` (`AuthorityCompanionAutonomous`) anchored at their initial grid coordinates, remove the one-way `teleopControlled` latch so autonomous orbit derives directly from `armed && mode == ModeAutonomousVelocity && authority == AuthorityCompanionAutonomous`, transition cleanly across `DO_SET_MODE` (`mode-teleop`), authorized `#84` teleop intake (emitting an immediate `#0 HEARTBEAT` on mode/clamp edges), `Hold Position` (`NAV_LOITER_UNLIM` / `ModeHoldPosition`, zeroing ground velocity while preserving `crossCurrentNED` and releasing non-`P1`/`P4` autonomous authority to `AuthorityCompanionTeleop`), and `DO_SET_MODE` (`mode-autonomous`, re-anchoring `homeNED` to `(ned, phaseRad)` for jump-free orbit resumption), and align Go callers/docs.
- Extend `formatRangeBearingCallout` and `OverlayCandidate` (`referenceLabel`, `isReferenceEntity`) in `ui/src/lib/viewport/reticle-lod.ts` and wire active ownship reference resolution in `ui/src/lib/components/TacticalCanvas.svelte` so ownship-relative separation renders `from #<sysid> · <range> <brg>°` (`from #<sysid> (<host:port>) · <range> <brg>°` on collision) with matching AABB width, while the reference ownship itself omits the `0m 000°` line (`rangeBearingLabel = ""`, 2-line `height: 27` AABB, zero empty HUD text backing).

## Capabilities and impact

Modifies `openspec/specs/host-runtime/spec.md`, `openspec/specs/cop-ui/spec.md`, and `docs/BBSTACK_SITL.md`; adds zero dependencies and touches zero gate files.
