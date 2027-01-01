# Add active waypoint distance, ground-speed ETA, and non-closing mission warning

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- In the mission drawer progress card, display the horizontal distance to the active target waypoint and the estimated arrival time from measured ground speed whenever an attributed active, paused, or ready waypoint and fresh position and velocity telemetry are present, display an em dash when no target waypoint applies or when estimated arrival time is undefined because the vehicle is stationary with fresh telemetry, and display unknown whenever vehicle liveness, mission state, route attribution, position, or ground speed is missing or out of date.
- While a mission is active on an attributed committed plan, track for each vehicle the closest fresh distance reached on that exact committed plan and waypoint sequence and display a warning banner near the top of the mission drawer naming the waypoint and elapsed time whenever the vehicle fails to close meaningfully closer to that waypoint over a sustained window, starting a fresh baseline whenever the committed plan or sequence changes even at identical target coordinates and clearing the warning immediately when the vehicle closes toward the waypoint, advances to another waypoint, replaces or clears the plan, pauses, completes, or loses fresh distance measurements.

Track: quick (adds pure mission waypoint distance, ground-speed ETA, and non-closing warning evaluation in `ui/src/lib/mission/progress.ts`, wires throttled progress readouts and warning banner into `MissionPlannerDrawer.svelte`, and updates one existing requirement in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #184
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:a9eb753e3955

## Why

- `MissionPlannerDrawer.svelte` (`ui/src/lib/components/MissionPlannerDrawer.svelte:241-292,805-824`) renders only `Vehicle State`, `Active Waypoint`, and `Last Reached`, so an `Active` vehicle drifting away from a survey area (such as a boat pushed downstream at `0.3 m/s` on `WP 1 / 6` for `30 s`) shows no remaining distance, no ground-speed ETA, and no warning that it is failing to close on the target waypoint.
- Vehicle pose (`ui/src/lib/hud/store-bindings.ts:75-115`), freshness (`ui/src/lib/hud/view-model.ts:987-993,1185-1737`), `WorkspaceShell`'s `1 s` `freshnessContext.nowMs` clock (`ui/src/lib/components/WorkspaceShell.svelte:215,349`), and `haversineMeters` spherical distance (`ui/src/lib/director/annotations.ts:95-106`) already exist in `ui/src/lib/`, while WS #1 kinematics mutate in place without `$state` churn (`ui/src/lib/stores/telemetry.svelte.ts:640-641`).

## What changes

- Add pure, store-free `ui/src/lib/mission/progress.ts` (`evaluateMissionProgress`, `MISSION_NON_CLOSING_THRESHOLD_MS = 10_000`, `MISSION_CLOSING_DEADBAND_M = 0.5`, `MISSION_MIN_ETA_SPEED_MPS = 0.05`) using `haversineMeters` for horizontal distance between validated coordinates at every span and `Math.hypot(vel[0], vel[1])` for ground-speed ETA (`"—"` when `no-mission`/`complete` or no plan and no mission, `"—"` for `etaText` when fresh ground speed `< 0.05 m/s` at `distanceM > 0`, and `"unknown"` whenever vehicle liveness, `#42` mission state, `committedProgressAttributed` route attribution, `#33` global position, or `#32` local velocity is missing or stale). For each vehicle, compare `committedWaypoints` array identity and current `seq` (requiring `committedProgressAttributed` before using the target), starting a new baseline on a different committed plan or sequence even at identical target coordinates, keeping stale measurements distinct from confirmed plan changes, and emitting a warning naming `WP <seq + 1>` and elapsed seconds once `Active` fails to close by `>= 0.5 m` for `>= 10 s`.
- Wire `Distance` (`mission-waypoint-distance`), `ETA` (`mission-waypoint-eta`), and `mission-non-closing-warning` (`role="status"`, `.ms-warning`) into `ui/src/lib/components/MissionPlannerDrawer.svelte`, using `freshnessContext.nowMs` for the `1 s` age and elapsed-time tick when supplied (falling back to a local `FLEET_FRESHNESS_TICK_MS` tick only without a ticking context) alongside `4 Hz`-throttled (`HUD_READOUT_THROTTLE_MS = 250`) kinematic updates while preserving closed-drawer tracking for active legs and zero `20 Hz` DOM thrash.
- Add reference-model unit and generated-history tests in `ui/src/lib/mission/progress.test.ts` (including replacement with equal count, sequence, and target coordinates but a changed later waypoint), component tests in `ui/src/lib/components/workspaces.test.ts` (including silent aging and closed-drawer tracking), browser E2E checks in `ui/e2e/operator-journeys.spec.ts`, and `.agents/protocol.md` § 3.2 `mktemp` UI mutation checks.

## Capabilities and impact

Modifies one existing requirement in `openspec/specs/cop-ui/spec.md`; touches `ui/src/lib/mission/{progress.ts,progress.test.ts}`, `ui/src/lib/components/{MissionPlannerDrawer.svelte,workspaces.test.ts}`, and `ui/e2e/operator-journeys.spec.ts` only, with zero Go changes, zero new dependencies, and zero gate files.
