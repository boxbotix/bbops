# Frame initial fleet positions with Show fleet, lock a single-row topbar, separate live camera video from map markers, and collapse Layers & View

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When positioned vehicles or external contacts first appear on a map opened without an explicit shared camera address or prior manual camera move, frame all currently visible positioned vehicles and contacts into view once without dirtying the clean page address, and provide an always-visible button to re-frame the visible fleet and release camera follow on demand, rather than leaving initial vehicles clipped off-screen or continuously overriding manual panning and zooming.
- When rendering the top safety header and fleet status lists on desktop screens, lock the header to one fixed-height row with short product branding and full details in hover tooltips so selecting any vehicle or contact never shifts the map downward, default the side roster collapsed while hiding the bottom strip whenever the side roster is expanded, and omit repeated arming lines from the fleet summary and roster subtitles so arming text never repeats eight times or truncates, rather than wrapping the header across multiple shifting rows or showing duplicate fleet lists at once.
- When live full-pane vehicle camera video leads in the vehicle workspace, suppress unaligned two-dimensional geographic map markers, map grid lines, map drag or zoom gestures, and map-only filter buttons with safe keyboard focus recovery while keeping sensor optics available and updating the workspace heading to state that video leads until the operator switches back to the map or pauses video, rather than floating draggable geographic icons over fixed camera video under a map-primary heading or adding a second map engine over the video feed.
- When presenting map filtering, label density, and camera tilt on the map toolbar, collapse vehicle domain filters, tactical and basemap layer toggles, plain-language label density presets, and oblique camera tilt into one labeled non-modal popover with visible group headings, complete tooltips, active-override indication, natural tab order, and escape-to-close focus return that preserves camera follow, rather than spreading twenty unlabeled pills across multiple toolbar rows.

Track: design (modifies four requirements in `openspec/specs/cop-ui/spec.md` governing first-data fleet auto-fit and `"Show fleet"`, fixed-height single-row topbar and deduplicated arming/status, full-surface `Vehicle` WHEP video vs 2D geographic symbol separation, and the collapsed non-modal `Layers & View` control).
Issue: #139
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

From the `#136` human-operator UX review (Claude `#issuecomment-8069142577` `#1`, `#4`, `#6`, Codex `#issuecomment-8069329093` `#3`, `#5`, and owner decision `#issuecomment-8071795251`):
1. Initial vehicles sit clipped at the bottom edge of `TacticalCanvas` (or off-screen at `1024×768`) with no initial auto-fit or `"Show fleet"` button.
2. Long topbar branding and multi-row wrapping grow `.invariant-topbar` by ~`30–37 px` on selection (shifting the map down), repeat `ARMED` across up to eight surfaces on `Fleet`, and truncate `surface-boat · ARMED` to `A…` in `Roster`.
3. Full-surface `Vehicle` WHEP video renders underneath `.safety-hud-canvas` 2D map symbols so panning drags vehicle and AIS icons across fixed video like false camera detections while `.pilot-mode-label` still says `"MAP-PRIMARY"`.
4. Twenty inline toolbar pills (`none`/`minimal`/`tactical`, `35°`, domains, layers) crowd `1280×720` map height without visible group headings or complete tooltips.

## What changes

- Add pure `computeFleetFitCamera` in `ui/src/lib/viewport/ned-grid.ts`, explicit URL camera-intent tracking (`hasExplicitCamera`) in `ui/src/lib/stores/viewport.svelte.ts`, one-shot initial fleet auto-fit after `TacticalCanvas` layout measurement, and a labeled `"Show fleet"` toolbar button (`data-testid="show-fleet-btn"`).
- Lock desktop `.invariant-topbar` (`WorkspaceShell.svelte`, `AuthorityBanner.svelte`) to one fixed-height row (`0 px` canvas top-offset shift across standby/vehicle/poisoned/contact selection) with concise `"bbops"` branding (`title` preserving `formatShellBanner`), collapse desktop `Roster` by default while hiding `FleetFilmstrip` on `Fleet` when `Roster` is open, remove duplicate domain text in `Roster` rows so `ARMED`/`DISARMED` never truncates, and omit the duplicate `Propulsion` row from `CopWorkspace` `Summary`.
- Pass `videoPrimary={showPilotLiveVideoSurface}` from `PilotWorkspace.svelte` to `TacticalCanvas.svelte`, suppressing 2D `.safety-hud-canvas` markers, `.surface-grid-canvas` rings, map pan/zoom/hit-picking, and map-only toolbar controls (with focus recovery to `opticsToggleEl ?? overlayCanvasEl`) while keeping WebGL2 optics active and updating `.pilot-mode-label` to `VIDEO-PRIMARY + ATTITUDE PIP` / `50/50 PFD + VIDEO SPLIT` when video leads.
- Collapse domain, tactical/basemap layer, plain-English declutter (`All labels` / `Key labels` / `Minimal labels`), and `35° Tilt` controls into a non-modal `Layers & View` popover (`TacticalCanvas.svelte`) with visible group headings, complete tooltips/accessible names across all toolbar controls, `Tab` traversal, and drawer-scoped `Escape` close.

## Capabilities

- Modified: `cop-ui` (`openspec/specs/cop-ui/spec.md`)
- Unchanged: `host-runtime` (`formatShellBanner` in `ui/src/lib/bootstrap.ts` unchanged), `/control/*`, `/video/streams`, and `#105` `#layers=` / `#140` theme & typography scope.

## Impact

- Code & specs: `ui/src/lib/viewport/ned-grid.ts`, `ui/src/lib/stores/viewport.svelte.ts`, `ui/src/lib/hud/view-model.ts`, `ui/src/lib/components/{WorkspaceShell,AuthorityBanner,CopWorkspace,PilotWorkspace,TacticalCanvas}.svelte`, `openspec/specs/cop-ui/spec.md`, Vitest suites, and Playwright E2E suites.
- Verification: Vitest unit/component suites, 6-step UI copy-typecheck-test-restore mutation `detection`, Playwright Chromium E2E, `ateam test-spec`, and `task verify` exit `0`.
