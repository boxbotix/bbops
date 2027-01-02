# Separate paused mission resume from restart and explain execution state in plain English

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a mission is paused on the current plan, present resume as the single primary continuation button in the execution row and move restarting from the first waypoint into a separate secondary row behind a native expandable disclosure when eligible or as a disabled button with its reason when unavailable, while keeping ordinary start for a newly uploaded replacement plan and keeping pause as a prominent single-click stop control separated from plan-clearing and survey-editing buttons.
- Whenever any mission execution or plan-clearing button is disabled, state its plain-English reason both visibly below the execution controls and on the button itself, and replace raw wire action, phase, and error tokens in mission status and alert banners with plain-English guidance that tells the operator what happened and what to do next while keeping protocol details in tooltips.

Track: quick (refines internal `MissionPlannerDrawer.svelte` execution layout, native paused-restart disclosure, disabled-reason copy, and status/alert denial copy, hardens one flaky unfaked wall-clock test in `actuation.test.ts`, and updates two existing scenarios in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #181
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:fb80b36a0eef

## Why

- When a mission is paused (`ui/src/lib/components/MissionPlannerDrawer.svelte:413-442,938-967`), `Start` (`.ms-primary`) and `Resume` (`.ms-chip`) sit enabled side-by-side at `24 px` height with no confirmation, while `internal/mocksitl/mission.go:357-400` accepts `mission-start` from any state and resets execution to waypoint `0`.
- `Pause` (`MissionPlannerDrawer.svelte:949-957,1118-1127`) uses the same compact `.ms-chip` weight as `Clear Plan` right next to it, and disabled execution controls (`Start` while disarmed, during signing warm-up, without a plan, while a command is pending, or on link/authority blocks) provide no visible or accessible reason.
- `mission-command-status` renders raw wire slugs (`mission-start: confirmed`, `MissionPlannerDrawer.svelte:987`) and `mission-error-banner` renders raw protocol strings (`mission transfer denied by vehicle (MAV_MISSION_DENIED) (mission_denied)`, `lines 617,677,696`) without telling the operator what to do next.

## What changes

- In `ui/src/lib/components/MissionPlannerDrawer.svelte`, give instant stop-exempt `Pause` dedicated prominent supervisory-stop styling (`>= 32 px` desktop / `>= 44 px` coarse or `<= 480 px`, bold warning-amber border/fill) and move `Clear Plan` into a separated secondary plan-management row; while paused on the current plan, keep `Resume` (`.ms-primary`) primary in the execution row and render in a separate secondary row a closed vehicle-keyed native `<details>/<summary>` disclosure labelled `Restart mission…` (opening sends nothing, closing cancels, only its `Restart from WP 1` button sends `mission-start`, removed on drawer close or eligibility loss in favor of the disabled action with its reason, preserving ordinary `Start` for a replacement plan with stale paused progress).
- Derive `canStart`, `canPause`, `canResume`, and `canClearPlan` from single-source plain-English reason helpers (`reason === null`) covering arm state, signing warm-up/clock lock, missing plan, pending command/transfer, link/tier/domain/preemption state, and current run state, attaching `title` and `aria-describedby` to each disabled button and rendering a compact deduplicated visible reason list (`mission-disabled-reasons`).
- Format `mission-command-status` (`role="status"`) and `mission-error-banner` (`role="alert"`, including active-run `mission_denied` clear/upload refusals and wire `COMMAND_ACK` rejections) in plain English with explicit next-step guidance while keeping raw wire codes in `title`, cover paused disclosure transitions, disabled reasons, and plain-English copy in `ui/src/lib/components/workspaces.test.ts` and `ui/e2e/operator-journeys.spec.ts`, and in `ui/src/lib/control/actuation.test.ts:1083-1100`: on the first override, assert disengagement and zero sticks immediately when `ingestRawFrame` returns, before any `await` or flush; check that `lastPreemptLatencyMs` from unfaked `performance.now()` is finite; use the existing injected `perfNow` to check the controller's reported latency and budget below `2 ms` and at or above `2 ms`, including exactly `2 ms`; and remove both real-clock budget assertions.

## Capabilities and impact

Modifies two existing scenarios in `openspec/specs/cop-ui/spec.md`; touches `ui/src/lib/components/MissionPlannerDrawer.svelte`, `ui/src/lib/components/workspaces.test.ts`, `ui/e2e/operator-journeys.spec.ts`, and `ui/src/lib/control/actuation.test.ts` only, with zero new dependencies and zero gate files.
