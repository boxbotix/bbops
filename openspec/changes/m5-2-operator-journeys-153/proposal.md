# Add human-operator multi-vehicle Playwright journeys and consolidate UI store-binding helpers

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When workspace views, the attitude instrument, the tactical map, the relationship analysis view, and the command controller combine live high-rate vehicle motion with graph state or check whether multiple vehicles share a number across different network addresses, route those lookups through one stateless shared helper module that preserves session-freshness fallback in the attitude instrument and supports optional live telemetry address lookup in standalone mounts of the relationship analysis view while the main shell passes its existing shared address index alone, rather than repeating drifted expressions across components, wiring duplicate shell inputs, or adding a second reactive store layer.
- When browser end-to-end tests qualify multi-vehicle operator control and workspace layout readiness, replace redundant monolithic stub-era actuation scripts and in-test binary compilations with concise human-perspective multi-vehicle operator journeys driven through real browser controls against the shared simulator harness (verifying fault-drawer blackout holds stationary before manual mode restores configured drift without reapplying it, radio-override drawer toggles hold stationary then restore drift without automatic re-engagement while a mounted control test proves preemption clears actively held movement, and non-interface link and acknowledgement fault checks remain covered), scan video-suite map canvases across every pixel with early return on presence or absence checks, and poll transient layout and canvas-clear frames without relaxing any safety, color, non-clipping, or command-outcome assertions.

Track: design (modifies three requirements in `openspec/specs/cop-ui/spec.md` across live-pose/collision store bindings, multi-vehicle operator E2E journeys, and layout/canvas readiness verification).
Issue: #153
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:c090a124c1c2

## Why

1. Nine UI modules repeat `buildVehicleCollisionIndex` and `resolveLiveVehiclePose` store-binding expressions around `ui/src/lib/hud/view-model.ts`, and two call sites have drifted: `VehicleHud.svelte:143-144` omits the `hasCurrentSessionSample` fallback when `hasCurrentSessionKinematics` is absent, and standalone `CortexWorkspace.svelte:199-202` mounts lack optional `telemetryStore` endpoint-key collision lookup (while only `WorkspaceShell.svelte:232-243` includes the `kinematicsByKeyEntries` fallback).
2. `ui/e2e/cop-workspace.spec.ts` (`5,614` lines) still carries a `1,142`-line stub-era actuation monolith (`3011-4153`, using `pulseCrsfOverride` / `restoreCompanionTeleop` stdin backdoors where `ControlPanel` UI controls exist) and a `785`-line standalone test (`4828-5614`) that runs `go build` on `cmd/bbops` and `cmd/bbops-mock-sitl` mid-test even though `#152` unified `e2eharness` (`copStack`) onto `internal/mocksitl`.
3. Recent CI runs failed repeatedly on unpolled post-resize/post-transition layout snapshots and multi-pixel sampling strides in `ui/e2e/whep-video.spec.ts` (`103-165,317-382,479,857,992,1110-1150`) and `ui/e2e/cop-workspace.spec.ts` (`35-61`).

## What changes

- Add stateless `ui/src/lib/hud/store-bindings.ts` (`getTelemetryVehicleKeysForSysId`, `buildStoreVehicleCollisionIndex`, `resolveStoreVehiclePose`) and consolidate all 9 UI callers (`VehicleHud`, `CortexWorkspace` using optional `telemetryStore` only when no `collisionIndex` is supplied while `WorkspaceShell` passes `collisionIndex` alone, `CopWorkspace`, `ControlPanel`, `PilotWorkspace`, `BenchWorkspace`, `WorkspaceShell`, `TacticalCanvas`, `actuation.svelte.ts`) with Vitest unit/mount tests and 6-step UI mutation checks.
- Replace `cop-workspace.spec.ts:3007-4153,4826-5614` (`~1,925` lines removed) with 5 concise `copStack`-backed Playwright journeys in `ui/e2e/operator-journeys.spec.ts` (pairing Journey 4's real UI drawer toggle sequence with mounted `ControlPanel` held-input `P1` preemption verification in `ui/src/lib/control/actuation.test.ts`).
- Harden transient layout/canvas readiness polls in `ui/e2e/whep-video.spec.ts` (scanning RGBA pixels at stride 4 with early return on presence/absence checks) and `ui/e2e/cop-workspace.spec.ts`, and sync `openspec/specs/cop-ui/spec.md`.

## Capabilities and impact

Modifies `openspec/specs/cop-ui/spec.md` only; touches `ui/src/lib/` and `ui/e2e/` with zero Go changes, zero new dependencies, and zero gate files.
