# Make Vehicle Mission toggle and drawer reachable across compact desktop and 390×844 touch

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator opens the vehicle tactical map on compact or split desktop screens and narrow touch screens, move only the mission toggle to the front of the existing single-row map toolbar so it is visible at the initial horizontal scroll position while preserving fleet toolbar order, native single-row scrolling and focus access to remaining tools, and the mounted mission drawer state across live video switches.
- When an operator uses the mission drawer, let the map fill its available pane height, place mission status and execution actions ahead of the survey form with the unanchored map notice beside the drawing controls, keep pause visible without scrolling throughout active missions even if map anchoring is lost or area drawing is entered while active, and compact the drawer during area drawing on narrow or short maps with the drawing toggle kept in view, the page stationary, uncovered map space for tapping corners, and remaining controls reachable by drawer scrolling.

Track: quick (adjusts internal `TacticalCanvas.svelte` and `MissionPlannerDrawer.svelte` layout and extends `cop-ui` Vitest/Playwright reachability coverage without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #180
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:ca11f9ddefc3

## Why

- In `Vehicle` default split layout at `1440×900` (and `1280×720` / `1024×768`), `mission-drawer-toggle` sits at the trailing end of `.optics-group` (`ui/src/lib/components/TacticalCanvas.svelte:3930-3958`), past the map pane's right edge (`x = 1538` vs `1430`) at initial horizontal scroll position.
- At `390×844` touch, `.tactical-viewport` lacks `flex: 1 1 auto` inside `.pilot-canvas-fill` (`TacticalCanvas.svelte:4218-4223`, `PilotWorkspace.svelte:1001-1004,1068-1075`) so it collapses to `374×240`, `.mission-drawer` (`TacticalCanvas.svelte:4487-4513`, `MissionPlannerDrawer.svelte:988-1009`) covers `360×168` of it while `drawMissionOverlay` (`TacticalCanvas.svelte:2193,2232`) requires `missionDrawerOpen` and closing cancels `missionDrawActive` (`TacticalCanvas.svelte:3307-3311`), leaving no uncovered map to tap corners, and `Pause` (`MissionPlannerDrawer.svelte:944-985`) sits below the drawer scroll fold (or scrolls out of view when entering `Draw Area` while active, `MissionPlannerDrawer.svelte:209-218`).
- `ui/e2e/cop-workspace.spec.ts` checks desktop target sizes (`2948-3056`) only in `Fleet` with drawers closed and omits `mission-drawer` from `verifyMobileDrawersContainedAndScrollable` (`3481-3529`).

## What changes

- In `ui/src/lib/components/TacticalCanvas.svelte`, move only `mission-drawer-toggle` to the front of `.viewport-toolbar-row` when `!videoPrimary && actuationController` (so `Mission` is visible at initial horizontal scroll position across `1440×900` split, `1280×720`, `1024×768`, and `390×844` while preserving `Fleet` `Show fleet` order, native single-row scrolling and `handleToolbarRowFocusIn` focus access to `Draw` and `Copilot`, and `MissionPlannerDrawer`'s existing `{#if actuationController}` mount, `open={missionDrawerOpen && !videoPrimary}` predicate, and `videoPrimary` draw cancellation), and add `flex: 1 1 auto` to `.tactical-viewport`.
- In `ui/src/lib/components/MissionPlannerDrawer.svelte` and `ui/src/lib/components/TacticalCanvas.svelte`, place progress and `Mission Execution` (`Start`, `Pause`, `Resume`, `Clear Plan`) ahead of `Convex Lawnmower Area` (moving `mission-origin-reason` alongside the drawing controls) and compact `.mission-drawer` during active `Draw Area` on narrow/short maps, keeping `Draw Area` in view on entry with the page stationary and other controls reachable by drawer scrolling while keeping `Pause` visible without scrolling when `Active` follows `Start` (including with origin lost) and when entering `Draw Area` while `Active`.
- Add Vitest tests (`ui/src/lib/components/workspaces.test.ts`, including `map -> video -> map` round-trip preservation of edited survey inputs and an in-flight transfer plus resulting notice), pass `.agents/protocol.md` § 3.2 `mktemp` UI mutation checks, extend `ui/e2e/cop-workspace.spec.ts` desktop (`1440×900`, `1280×720`, `1024×768` split) and `390×844` touch containment, `>= 24/44 px` target-size, corner-drawing, and active `Pause` visibility checks to `mission-drawer`, and update `openspec/specs/cop-ui/spec.md`.

## Capabilities and impact

Modifies two existing scenarios in `openspec/specs/cop-ui/spec.md`; touches `ui/src/lib/components/{TacticalCanvas,MissionPlannerDrawer}.svelte`, `ui/src/lib/components/workspaces.test.ts`, and `ui/e2e/cop-workspace.spec.ts` only, with zero new dependencies and zero gate files.
