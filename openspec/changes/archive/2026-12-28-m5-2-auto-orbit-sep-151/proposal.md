# Boot cruising mock-SITL vehicles in Autonomous mode, resume orbit without teleporting, and label ownship-relative map separation

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the synthetic multi-domain simulator starts, processes flight commands, or services fault and deadman timers, start cruising vehicles in autonomous velocity mode under autonomous companion authority, integrate motion to the event time and apply the final mode and authority before clearing commanded motion and recomputing zero ground velocity on every position-hold entry including blackout recovery while retaining configured environmental drift for subsequent motion, use the single velocity recomputation path across all modes, report mode and clamp transitions immediately on connected loopback sockets without adding a disconnected-socket transport branch, and subtract the closed-form orbit offset at startup and whenever autonomous mode resumes so the vehicle orbits smoothly from its current position without jumping back to its startup origin.
- When the tactical map plans and draws vehicle and contact callouts, resolve the positioned followed or selected ownship reference once for both coordinates and identity, pass a single optional separation-label override per candidate (empty for the reference ownship itself, prefixed with the reference ownship tag including endpoint disambiguation on identifier collisions for relative targets, and omitted on camera-center or unanchored-contact fallbacks), keep the reference ownship's callsign and steady speed/altitude line visible with a two-line bounding box and no empty third-line backing even when reduced label detail suppresses secondary lines elsewhere, and display prefixed separation lines strictly where existing distance, zoom, and declutter rules show them.

Track: design (modifies requirements across two capabilities under `openspec/specs/`: `host-runtime` and `cop-ui`).
Issue: #151
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:a9f835706707

## Why

1. `internal/mocksitl/swarm.go` seeds cruising demo vehicles (`Quadcopter`, `Rover`, `SurfaceBoat`) reporting `ModeTeleopVelocity` (`AuthorityCompanionTeleop`) while flying autonomous orbits whenever `!teleopControlled`, highlighting `Teleop Mode` during automatic cruise; once manual teleop, `Hold Position`, or a fault runs, `clearCommandedMotionLocked` latches `teleopControlled = true` permanently (leaving `Auto Mode` stationary, while `ModeHoldPosition` and post-`P4` blackout recovery with an intervening mode command can retain non-zero `crossCurrentNED` velocity).
2. `ui/src/lib/viewport/reticle-lod.ts` and `ui/src/lib/components/TacticalCanvas.svelte` render an unlabeled separation line (`74m 118°`, and `0m 000°` on the reference ownship itself), making a stopped vehicle appear to have ticking telemetry when another moving vehicle is selected or followed.

## What changes

- Seed `internal/mocksitl/swarm.go` cruising vehicles in `ModeAutonomousVelocity` (`AuthorityCompanionAutonomous`) anchored at their initial grid coordinates, remove `teleopControlled`, integrate to event time and apply final `mode`/`authority` before clearing commanded motion and recomputing `vel = [0, 0, 0]` on every `ModeHoldPosition` entry (including blackout recovery, retaining `crossCurrentNED` for subsequent `Teleop`/`Auto` motion) through the single `recomputeEffectiveVelLocked` dispatcher, emit immediate `#0 HEARTBEAT` frames on `#84` mode/clamp edges over connected peers without modifying `sendFrameLocked`, re-anchor `homeNED` to `(ned, phaseRad)` on `ModeAutonomousVelocity` entry, and align Go callers/docs.
- Resolve the positioned ownship reference once in `TacticalCanvas.svelte` and pass a single optional `rangeBearingLabel?: string` override on `OverlayCandidate` (`""` for self, `` `from ${refLabel} · ${formatRangeBearingCallout(...)}` `` for relative targets using unmodified `formatRangeBearingCallout`, and `undefined` for camera/unanchored fallbacks) so `planScreenSpaceOverlays` uses `candidate.rangeBearingLabel ?? formatRangeBearingCallout(...)` for sizing (`height: 27` 2-line self AABB) and painting, keeping self callsign + telemetry visible at reduced detail with zero empty backing.

## Capabilities and impact

Modifies `openspec/specs/host-runtime/spec.md`, `openspec/specs/cop-ui/spec.md`, and `docs/BBSTACK_SITL.md`; adds zero dependencies and touches zero gate files.
