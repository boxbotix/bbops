# Frame initial fleet positions with Show fleet, lock a single-row topbar, separate live camera video from map markers, and collapse Layers & View

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When positioned vehicles or external contacts first appear on a map opened without an explicit shared camera address or prior manual camera move, fit the projected extent of every visible positioned vehicle and contact inside the measured padded map area once without zooming closer than the standard default scale or dirtying a clean page address, allow wide multi-kilometer spreads to zoom out as needed and restore accurately from shared links, and provide an always-visible button to re-frame the visible fleet and release camera follow on demand, rather than clipping wide fleets at an arbitrary zoom floor or overriding manual camera moves.
- When rendering the top safety header and fleet status lists on desktop screens, lock the header to one fixed-height row with short product branding and full details in hover tooltips so selecting any vehicle or contact never shifts the map downward, default the side roster collapsed while hiding the bottom strip whenever the side roster is expanded, and omit repeated arming lines from the fleet summary and roster subtitles so arming text never repeats eight times or truncates, rather than wrapping the header across multiple shifting rows or showing duplicate fleet lists at once.
- When live full-pane vehicle camera video leads in the vehicle workspace, clear both map canvases and hit targets on video entry, suppress unaligned two-dimensional geographic map markers, map grid lines, map drag or zoom gestures, and map-only filter buttons with safe keyboard focus recovery while keeping sensor optics available, update the workspace heading to state that video leads, and restore map rendering and gestures on return to the map, rather than floating draggable geographic icons over fixed camera video under a map-primary heading.
- When presenting map filtering, label density, and camera tilt on the map toolbar, collapse vehicle domain filters, tactical and basemap layer toggles, plain-language label density presets, and oblique camera tilt into one labeled non-modal popover whose toggle exposes its expanded state and controlled region and whose open panel shows current selections under visible group headings with complete tooltips, natural tab order, and escape-to-close focus return that preserves camera follow, rather than spreading twenty unlabeled pills across multiple toolbar rows.

Track: design (modifies four requirements in `openspec/specs/cop-ui/spec.md` governing first-data fleet auto-fit and `"Show fleet"`, fixed-height single-row topbar and deduplicated arming/status, full-surface `Vehicle` WHEP video vs 2D geographic symbol separation, and the collapsed non-modal `Layers & View` control).
Issue: #139
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:0191ffe7be0f

## Why

From the `#136` human-operator UX review (Claude `#issuecomment-8069142577` `#1`, `#4`, `#6`, Codex `#issuecomment-8069329093` `#3`, `#5`, and owner decision `#issuecomment-8071795251`):
1. Initial vehicles sit clipped at the bottom edge of `TacticalCanvas` (or off-screen at `1024×768`) with no initial auto-fit or `"Show fleet"` button, and the current `0.05 px/m` zoom floor + `3`-decimal URL zoom rounding clip wide (`25 km`+) vehicle/contact spreads.
2. Long topbar branding and multi-row wrapping grow `.invariant-topbar` by ~`30–37 px` on selection (shifting the map down), repeat `ARMED` across up to eight surfaces on `Fleet`, and truncate `surface-boat · ARMED` to `A…` in `Roster`.
3. Full-surface `Vehicle` WHEP video renders underneath `.safety-hud-canvas` 2D map symbols so panning drags vehicle and AIS icons across fixed video like false camera detections while `.pilot-mode-label` still says `"MAP-PRIMARY"`.
4. Twenty inline toolbar pills (`none`/`minimal`/`tactical`, `35°`, domains, layers) crowd `1280×720` map height without visible group headings or complete tooltips.

## What changes

- Add pure `computeFleetFitCamera` in `ui/src/lib/viewport/ned-grid.ts` fitting every eligible point inside the measured padded viewport at `<= 4 px/m`, reconcile `MIN_ZOOM_PX_PER_M` (`1e-5 px/m`) and `6`-decimal `normalizeCameraPose` zoom serialization across `ned-grid.ts`, `viewport.svelte.ts`, and `sse-director.ts` so wide (`25 km`+) `"Show fleet"` views fit and round-trip cleanly through settled `#cam=`/`#ned=` URLs, track `hasExplicitCamera` in `viewport.svelte.ts`, run one-shot initial auto-fit after `TacticalCanvas` layout measurement, and add a labeled `"Show fleet"` button (`data-testid="show-fleet-btn"`).
- Lock desktop `.invariant-topbar` (`WorkspaceShell.svelte`, `AuthorityBanner.svelte`) to one fixed-height row (`0 px` canvas top-offset shift across standby/vehicle/poisoned/contact selection) with concise `"bbops"` branding (`title` preserving `formatShellBanner`), collapse desktop `Roster` by default while hiding `FleetFilmstrip` on `Fleet` when `Roster` is open, remove duplicate domain text in `Roster` rows so `ARMED`/`DISARMED` never truncates, and omit the duplicate `Propulsion` row from `CopWorkspace` `Summary`.
- Pass `videoPrimary={showPilotLiveVideoSurface}` from `PilotWorkspace.svelte` to `TacticalCanvas.svelte` to clear both map canvases and `hitTargets` on video entry, suppress 2D map rendering, map drag/zoom/hit-picking gestures, and map-only toolbar controls (with focus recovery to `opticsToggleEl ?? overlayCanvasEl`) while keeping WebGL2 `Optics` active, update `.pilot-mode-label` to `VIDEO-PRIMARY + ATTITUDE PIP` / `50/50 PFD + VIDEO SPLIT`, and restore map rendering and gestures on return to map.
- Collapse domain, tactical/basemap layer, plain-English declutter (`All labels` / `Key labels` / `Minimal labels`), and `35° Tilt` controls into a non-modal `Layers & View` popover (`TacticalCanvas.svelte`, `aria-expanded` + `aria-controls` on the toggle, current selections shown inside) with visible group headings, complete tooltips/accessible names across all toolbar controls, `Tab` traversal, and tether-preserving `Escape` close.

## Capabilities

- Modified: `cop-ui` (`openspec/specs/cop-ui/spec.md`)
- Unchanged: `host-runtime` (`formatShellBanner` in `ui/src/lib/bootstrap.ts` unchanged), `/control/*`, `/video/streams`, and `#105` `#layers=` / `#140` theme & typography scope.

## Impact

- Code & specs: `ui/src/lib/viewport/ned-grid.ts`, `ui/src/lib/stores/viewport.svelte.ts`, `ui/src/lib/director/sse-director.ts`, `ui/src/lib/hud/view-model.ts`, `ui/src/lib/components/{WorkspaceShell,AuthorityBanner,CopWorkspace,PilotWorkspace,TacticalCanvas}.svelte`, `openspec/specs/cop-ui/spec.md`, Vitest suites, and Playwright E2E suites.
- Verification: Vitest unit/component suites (including `25 km` in `1024 px` fit + `#cam=`/`#ned=` URL restore), 6-step UI mutation `detection`, Playwright Chromium E2E, `ateam test-spec`, and `task verify` exit `0`.
