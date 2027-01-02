# Restore committed vehicle mission route after reload or on a second station

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator selects an eligible ground or surface simulation vehicle whose live graph state reports a stored mission plan and the browser session holds no confirmed local route for that vehicle, automatically read the committed plan from the vehicle once, draw the restored route across fleet and vehicle maps with active and reached waypoint progress attributed under the existing observation-freshness rules, and show in the mission drawer that the route was restored from the vehicle.
- When reading a stored plan from the vehicle fails or returns an uncertain result, keep the map free of unverified route geometry, show the failed or uncertain read-back state in the mission drawer without retrying automatically across live updates or layout and workspace switches, and provide a manual read-plan button in the mission drawer so the operator can request a fresh read-back on demand.

Track: quick (adds client-side `POST /control/mission/download` validation, session-shared one-shot route restoration, manual `Read Plan` recovery, and observation-freshness attribution in `ui/` and updates two existing scenarios in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #182
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:de9f962dbb6f

## Why

- Confirmed mission routes live only in component-local `missionCommittedByKey` (`ui/src/lib/components/TacticalCanvas.svelte:284`), so after a page reload mid-run, on a second station, or across `Fleet <-> Vehicle` / `map <-> split` remounts (`ui/src/lib/components/WorkspaceShell.svelte:724-759`, `ui/src/lib/components/PilotWorkspace.svelte:577,646,725`), the drawer shows `Active` and `WP <k> / <n>` with `"No local plan upload in this session"` (`ui/src/lib/components/MissionPlannerDrawer.svelte:312-324`) while the map draws no route (`TacticalCanvas.svelte:2274-2361`).
- The Go host already serves guarded read-only `POST /control/mission/download` (`internal/control/mission.go:24,2073-2104,2268-2285`; `internal/host/ui.go:168`), and on 2026-12-31 the owner reversed M5.3's `"zero Read Plan"` UI restriction (#182) so stations can restore a route from the vehicle.
- Steady `1 Hz` `#42` suppression and independent `#46` reached timestamps (`internal/mavlink/tracker.go:2707-2709`, `ui/src/lib/stores/skg.svelte.ts:1165-1200`) leave valid pre-reload `missionObservedAt` and `missionReachedObservedAt` instants earlier than download wall time, requiring restored entries to anchor freshness against the matching live SKG observation rather than `Date.now()`.

## What changes

- In `ui/src/lib/control/actuation.svelte.ts`, add `CONTROL_MISSION_DOWNLOAD_PATH` (`/control/mission/download`), `ControlMissionDownloadRequest`, `ControlMissionDownloadWireResult`, strict `validateMissionDownloadResponse` (`0..=128` sequential `0xB1` `MissionWaypoint` validation with integer `lat_e7` in `[-900000000, 900000000]` and integer `lon_e7` in `[-1800000000, 1800000000]`, inclusive, plus target identity check), `createControlClient().downloadMission`, and a session-scoped per-`<vkey>` mission plan store sharing only committed routes and freshness/source, active transfer tokens, transfer notices and transfer errors, and the one-shot read latch across `WorkspaceShell`, `CopWorkspace`, `PilotWorkspace`, `TacticalCanvas`, and `MissionPlannerDrawer` (keeping draft vertices and generated candidates in `TacticalCanvas` and survey inputs and local editing errors in `MissionPlannerDrawer`, with local fallback for standalone mounts).
- When a selected commandable `sitl-local` `Rover` or `SurfaceBoat` reports a stored SKG plan (`hasMission && state !== "no-mission" && state !== "unknown" && 1 <= total <= 128`) with no local route, no in-flight transfer, and no prior auto-read latch for that stored-plan episode, invoke `downloadMission` once (`(vkey, token)`-fenced, keeping stop-exempt `Pause` unblocked), record restored routes with matching-total SKG `commitAfter` and `reachedCommitAfter` floors (fencing older or mismatched SKG snapshots and withholding reached attribution on `"not-started"`), clear the auto-read latch only on SKG `"no-mission"` or vehicle eviction, and never auto-retry failed, empty-store, or indeterminate read-backs while exposing manual `Read Plan` (`mission-read-btn`) in `MissionPlannerDrawer.svelte`.
- Add spec-attributed Vitest tests in `ui/src/lib/control/actuation.test.ts` and `ui/src/lib/components/workspaces.test.ts` (including inclusive `lat_e7`/`lon_e7` boundaries and one unit outside each rejected before route publication), pass `.agents/protocol.md` § 3.2 `mktemp` UI mutation checks, add a mid-run page reload restoration step to `ui/e2e/operator-journeys.spec.ts`, and update `openspec/specs/cop-ui/spec.md`.

## Capabilities and impact

Modifies two existing scenarios in `openspec/specs/cop-ui/spec.md`; touches `ui/src/lib/control/{actuation.svelte.ts,actuation.test.ts}`, `ui/src/lib/components/{WorkspaceShell,CopWorkspace,PilotWorkspace,TacticalCanvas,MissionPlannerDrawer}.svelte`, `ui/src/lib/components/workspaces.test.ts`, and `ui/e2e/operator-journeys.spec.ts` only, with zero Go changes, zero new dependencies, and zero gate files.
