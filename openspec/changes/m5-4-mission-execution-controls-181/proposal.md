# Separate paused mission resume from restart and explain execution state in plain English

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a mission is paused, present resume as the single primary continuation button in the execution row and move restarting from the first waypoint into a separate secondary row gated by an explicit inline confirmation step, while keeping pause as a prominent single-click stop control separated visually and spatially from plan-clearing and survey-editing buttons.
- Whenever any mission execution or plan-clearing button is disabled, state its plain-English reason both visibly below the execution controls and on the button itself, and replace raw wire action, phase, and error tokens in mission status and denial banners with plain-English guidance that tells the operator what happened and what to do next.

Track: quick (refines internal `MissionPlannerDrawer.svelte` execution layout, confirmation flow, disabled-reason copy, and status/denial copy and updates two existing scenarios in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #181
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

- When a mission is paused (`ui/src/lib/components/MissionPlannerDrawer.svelte:413-442,938-967`), `Start` (`.ms-primary`) and `Resume` (`.ms-chip`) sit enabled side-by-side at `24 px` height with no confirmation, while `internal/mocksitl/mission.go:357-400` accepts `mission-start` from any state and resets execution to waypoint `0`.
- `Pause` (`MissionPlannerDrawer.svelte:949-957,1118-1127`) uses the same compact `.ms-chip` weight as `Clear Plan` right next to it, and disabled execution controls (`Start` while disarmed, during signing warm-up, without a plan, while a command is pending, or on link/authority blocks) provide no visible or accessible reason.
- `mission-command-status` renders raw wire slugs (`mission-start: confirmed`, `MissionPlannerDrawer.svelte:987`) and `mission-error-banner` renders raw protocol strings (`mission transfer denied by vehicle (MAV_MISSION_DENIED) (mission_denied)`, `lines 617,677,696`) without telling the operator what to do next.

## What changes

- In `ui/src/lib/components/MissionPlannerDrawer.svelte`, give instant stop-exempt `Pause` dedicated prominent supervisory-stop styling (`>= 32 px` desktop / `>= 44 px` coarse or `<= 480 px`, bold warning-amber border/fill) and move `Clear Plan` into a separated secondary plan-management row; when paused on the current plan, make `Resume` (`.ms-primary`) the sole primary continue action in the execution row and move `Restart from WP 1` (`mission-start-btn`) into a separate secondary row requiring explicit inline confirmation (`Confirm Restart` / `Cancel`, auto-resetting on vehicle, drawer, state, or eligibility changes) before sending `mission-start`.
- Derive `canStart`, `canPause`, `canResume`, and `canClearPlan` from single-source plain-English reason helpers (`reason === null`) covering arm state, signing warm-up/clock lock, missing plan, pending command/transfer, link/tier/domain/preemption state, and current run state, attaching `title` and `aria-describedby` to each disabled button and rendering a compact deduplicated visible reason list (`mission-disabled-reasons`).
- Format `mission-command-status` and `mission-error-banner` (including active-run `mission_denied` clear/upload refusals and wire `COMMAND_ACK` rejections) in plain English with explicit next-step guidance while keeping raw wire codes in `title`, and cover paused state, disabled reasons, and plain-English copy in `ui/src/lib/components/workspaces.test.ts` and `ui/e2e/operator-journeys.spec.ts`.

## Capabilities and impact

Modifies two existing scenarios in `openspec/specs/cop-ui/spec.md`; touches `ui/src/lib/components/MissionPlannerDrawer.svelte`, `ui/src/lib/components/workspaces.test.ts`, and `ui/e2e/operator-journeys.spec.ts` only, with zero new dependencies and zero gate files.
