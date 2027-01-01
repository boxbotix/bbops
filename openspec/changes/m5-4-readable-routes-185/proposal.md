# Make planned mission routes readable and survey area drawing easier

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a staged or uploaded survey route is shown on the map, mark its start and end waypoints with distinct geometric symbols and text badges, draw direction arrows along route legs, draw a dashed approach line from the selected vehicle to the start waypoint whenever the route is staged or the uploaded mission has not yet reached that start waypoint or finished, and offset mission route badges clear of visible vehicle and contact callouts and earlier route badges so labels never overlap.
- When a mission upload to a vehicle is confirmed by read-back, clear that vehicle's staged polygon outline, staged sweep preview, and staged waypoint summary while keeping staged drafts intact on refused or failed uploads; while survey area drawing is active on an anchored map, show a crosshair cursor for corner clicks and offer an undo button in the mission drawer that removes the last placed corner and clears any stale generated sweep without leaving drawing mode or adding separate corner-drag handles.
- Resolve all mission overlay strokes, fills, markers, and backed route labels from the active dark or daylight canvas theme palette in non-safety sky, indigo, and violet hues so painted text and route strokes stay high-contrast across both themes without using reserved red, amber, or green safety colors.

Track: quick (updates mission route rendering, screen-space label placement, canvas theme tokens, and survey area drawing controls within `cop-ui` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #185
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

- `drawMissionOverlay` (`ui/src/lib/components/TacticalCanvas.svelte:2176-2367`) renders staged and uploaded routes without start/end markers, direction chevrons, or a lead-in approach line from the selected vehicle to `waypoints[0]`.
- `drawMissionOverlay` runs before `planScreenSpaceOverlays` (`ui/src/lib/components/TacticalCanvas.svelte:2348-2374`) and pins `WP <k>` at `p.x + 11, p.y - 6`, colliding directly with the right-hand vehicle callout (`ui/src/lib/components/TacticalCanvas.svelte:2690-2723`) when the vehicle is near a waypoint, while hardcoded Dark-only pastel hexes (`#38bdf8`, `#a78bfa`, `#818cf8` at `0.72` alpha, `TacticalCanvas.svelte:2181-2186,2312`) drop below WCAG contrast on Daylight `#f1f5f9`/`#ffffff` canvases (`ui/src/lib/viewport/theme-palette.ts:144-209`).
- Confirmed upload (`ui/src/lib/components/MissionPlannerDrawer.svelte:566-573`, `TacticalCanvas.svelte:4158-4187`) leaves `missionDraftByKey` and `missionCandidateByKey` on screen underneath the uploaded route and leaves `"N waypoints staged"` in `mission-draft-summary` (`MissionPlannerDrawer.svelte:866-874`).
- Survey area drawing keeps `.safety-hud-canvas`'s `cursor: grab` (`TacticalCanvas.svelte:4266-4287`) and `MissionPlannerDrawer.svelte:828-864` offers only `Clear Area` with no undo for the last placed corner.

## What changes

- Add Dark and Daylight non-safety mission tokens (`>= 4.5:1` contrast against `gridSurfaceFill` and `hudCalloutBg`, zero `#ef4444`/`#f59e0b`/`#22c55e` or red/amber/green hues) to `CanvasThemePalette` (`ui/src/lib/viewport/theme-palette.ts`) and add pure non-overlapping mission-label placement (`placeMissionRouteLabel`, reusing `ScreenRect` and `rectsOverlap`) in `ui/src/lib/viewport/reticle-lod.ts`.
- Compute `overlayPlan` ahead of `drawMissionOverlay` in `ui/src/lib/components/TacticalCanvas.svelte` (keeping mission strokes painted beneath vehicle safety symbols), draw dashed vehicle-to-start lead-in lines (on staged routes and on uploaded routes while `highestReached < 0 && !isComplete`), solid segment midpoint direction chevrons, distinct start diamond and end square markers, and non-overlapping `START`, `END`, and `WP <k>` (`WP 1 · START`, `WP <N> · END`, `START/END`) backed labels.
- Clear `<vkey>`-scoped `missionDraftByKey` and `missionCandidateByKey` (and active draw mode on that `<vkey>`) in `TacticalCanvas.svelte` when `onCommittedUpdate` receives confirmed `meta.kind === "upload"` (preserving staged drafts on refused/failed uploads), apply `.draw-cursor` (`cursor: crosshair`, switching to `grabbing` only while drag-panning) during active anchored survey area drawing, and add `Undo Corner` (`data-testid="mission-undo-corner-btn"`, `onUndoDraftCorner`) to `ui/src/lib/components/MissionPlannerDrawer.svelte`.
- Add unit, reference-oracle non-overlap, contrast/hue, component, and Playwright E2E tests across `ui/src/lib/viewport/reticle-lod.test.ts`, `ui/src/lib/stores/viewport.test.ts`, `ui/src/lib/components/workspaces.test.ts`, and `ui/e2e/operator-journeys.spec.ts`, prove `.agents/protocol.md` § 3.2 `mktemp` UI mutation `detection`, and update `openspec/specs/cop-ui/spec.md`.

## Capabilities and impact

Modifies one existing requirement in `openspec/specs/cop-ui/spec.md`; touches `ui/src/lib/viewport/{theme-palette.ts,reticle-lod.ts,reticle-lod.test.ts}`, `ui/src/lib/stores/viewport.test.ts`, `ui/src/lib/components/{TacticalCanvas.svelte,MissionPlannerDrawer.svelte,workspaces.test.ts}`, and `ui/e2e/operator-journeys.spec.ts` only, with zero Go changes, zero new dependencies, and zero gate files.
