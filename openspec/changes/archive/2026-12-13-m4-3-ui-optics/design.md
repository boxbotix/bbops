## Context

- **Viewport layering & `rAF` loop (`ui/src/lib/components/TacticalCanvas.svelte:64-73,643-681,683-1099,1118-1140,1191-1264,1382-1420,1630-1676`):** `.viewport-surface` (`z-index: 1`, holding `.maplibre-host`, `.surface-grid-canvas`, and optional `{@render surfaceSlot()}`) sits strictly beneath `.safety-hud-canvas` (`z-index: 2`, `data-layer="safety-hud-overlay"`) and `.viewport-toolbar` (`z-index: 3`, `:1443-1615`). `drawSafetyHudOverlay` renders viewsheds, contacts, UXS glyphs, crab vectors, and selection reticles without `20 Hz` Svelte `$state` churn.
- **MapLibre & `ViewportAdapter` seam (`ui/src/lib/viewport/adapter.ts:4-56`, `ui/src/lib/viewport/maplibre-adapter.ts:99-114,186-228,531-542,684-696`):** `ViewportAdapter` intentionally carries zero optics hooks (`M4.1` Decision 4). `MapLibreAdapter` mounts WebGL2 with `canvasContextAttributes: { antialias: true }` (`:691-693`, lacking `preserveDrawingBuffer: true` needed for external `texImage2D` reads) and falls back cleanly to `NedGridAdapter` when `probeWebGL2Support()` is false.
- **Safety palette & geodesy helpers (`ui/src/styles/colors.css:34-55`, `ui/src/lib/viewport/ned-grid.ts:44-94,1291-1350,1422-1487`):** Reserves `#ef4444`/`#f59e0b`/`#22c55e` strictly for UXS vehicle alerts (`TACTICAL_TONE_PALETTE`); non-safety cyan/slate for contacts; `resolveRangeRingLabelPosition` keeps range labels clear of `.viewport-toolbar`.
- **Store, hotkeys & URL hash (`ui/src/lib/stores/viewport.svelte.ts:41-67,84-131,366-620`, `ui/src/lib/viewport/hotkeys.ts:10-86,96-247`, `ui/src/lib/components/WorkspaceShell.svelte:154-174`, `ui/src/routes/+page.svelte:71-88`):** Unmodified `1`–`9` are already bound to `FleetFilmstrip` selection (`hotkeys.ts:191-209`, `WorkspaceShell.svelte:163`, `openspec/specs/cop-ui/spec.md:122,175`). `declutter` is currently discrete `"none" | "minimal" | "tactical"` (`H` cycles); `defaultViewportSnapshot()` serializes to `""`.
- **Browser E2E WebGL2 (`ui/playwright.config.ts:28-35`):** Chromium launches with `--enable-webgl --use-gl=angle --use-angle=swiftshader`, enabling real GLSL ES 3.00 pixel verification.

## Goals / Non-Goals

- **Goals:** Isolate clean-room GLSL ES 3.00 sensor optics (`Normal`, `NVG`, `FLIR` white-hot/black-hot/ironbow, `High-Contrast Noir`, `500 ms` `intensity` cross-fade, `contrast`/`gain`) strictly inside `.viewport-surface` (supporting basemap, NED grid, and optional `<video>` surfaces); preserve bit-exact reserved safety hues on `.safety-hud-canvas` and GCS panels; add zero-ML screen-space reticles, range/bearing callouts, `< 3 km`/zoom LOD switching, and `0–100%` priority-ordered AABB occlusion/density declutter.
- **Non-Goals:** Adding optics methods to `ViewportAdapter`, adding video ingestion/WebRTC servers in Go, adding npm dependencies, or altering `M3.1` actuation or `M4.2` `cop.*` ingestion.

## Decisions

### Decision 1: Basemap & Video WebGL2 Optics Pipeline (`ui/src/lib/viewport/optics/`)

- **Option A (Lazy standalone WebGL2 blit canvas inside `.viewport-surface` — Recommended):** Mount an optics `<canvas>` inside `.viewport-surface` (above `.maplibre-host`/`.surface-grid-canvas`/`<video>`, strictly beneath `.safety-hud-canvas`), enable `preserveDrawingBuffer: true` + `getCanvas()` on `MapLibreAdapter`, and lazily create its WebGL2 context only when a non-`normal` preset (or active `500 ms` fade) runs. Upload the active `HTMLCanvasElement | HTMLVideoElement` via `texImage2D` (catching cross-origin `SecurityError` gracefully), run a single clean-room GLSL ES 3.00 fragment pass (`u_fromPreset`, `u_toPreset`, `u_fromRamp`, `u_toRamp`, `u_intensity`, `u_contrast`, `u_gain`, `u_timeSec`) using BT.601 luminance (`0.299R + 0.587G + 0.114B`), hide the optics canvas at idle `Normal` (zero optics-canvas GPU work; MapLibre keeps `preserveDrawingBuffer: true`), fall back cleanly when WebGL2 is absent, and dispose all GL resources on unmount.
  - *Cost & Blast Radius:* ~350 LOC in `ui/src/lib/viewport/optics/` + ~20 LOC in `maplibre-adapter.ts`/`TacticalCanvas.svelte`; zero npm deps; zero extra WebGL context in default `Normal` mode.
  - *Forecloses:* MapLibre-internal depth-buffer shader access (intentionally deferred per `M4.1` Decision 4).
- **Option B (MapLibre `CustomLayerInterface` hook inside MapLibre's WebGL context):** Couples optics to MapLibre internals, cannot filter optional `<video>` or `NedGridAdapter` 2D surfaces, and violates `M4.1` Decision 4. *Forecloses:* engine-agnostic basemap + video reuse.
- **Option C (CSS `filter` / SVG `<feColorMatrix>` on `.viewport-surface`):** Zero WebGL context cost, but cannot run GLSL `NVG` phosphor grain, BT.601 `ironbow` thermal ramp, or uniform `intensity` cross-fade deterministically across compositors. *Forecloses:* shader-grade FLIR/NVG optics.
- **Adopter Seam:** `ViewportAdapter` stays unchanged; callers mounting `TacticalCanvas` get optics automatically over whatever `.viewport-surface` renders, including a `<video>` placed in the existing `surfaceSlot`; no new prop is added. Doing nothing runs `Normal` with zero optics WebGL2 context allocated.

### Decision 2: Optics Preset Hotkeys vs Existing `1`–`9` `FleetFilmstrip` Selection

- **Option A (`O` cycles presets + `Shift+1`–`Shift+4` (`Shift+Digit1..4`) direct select, preserving `1`–`9` for `FleetFilmstrip` — Recommended):** Keep unmodified `1`–`9` bound to `FleetFilmstrip` (`openspec/specs/cop-ui/spec.md:122,175`, `hotkeys.ts:191-209`, `WorkspaceShell.svelte:154-174`). Add `O` to cycle `normal -> nvg -> flir -> noir -> normal` and `Shift+Digit1..4` (checked via `event.code` forwarded from `+page.svelte:73-83`, with `key` fallback, gated by `characterShortcutsEnabled` and `isEditableHotkeyTarget`, while keeping `Shift+letter` ignored) to jump directly to presets `1`–`4`.
  - *Cost & Blast Radius:* ~35 LOC in `hotkeys.ts` and `+page.svelte`; zero regressions to `M2.4`/`M2.5` specs or E2E tests.
  - *Forecloses:* Unmodified `1`–`4` optics shortcuts (preventing silent collision with vehicle switching).
- **Option B (Rebind unmodified `1`–`4` to optics per `#18` draft text):** Breaks `FleetFilmstrip` `1`–`9` spec (`spec.md:122,175`), `hotkeys.test.ts:85-92`, `WorkspaceShell.svelte:163`, and E2E tests. *Forecloses:* 1-key access to vehicles #1–#4.
- **Option C (Focus-modal `1`–`4` when `.safety-hud-canvas` is focused):** Same digit performs two unrelated actions depending on focus, violating `#41` predictable keyboard UX. *Forecloses:* non-modal shortcut predictability.
- **Adopter Seam:** Existing `handleViewportHotkey` callers without `code` keep working via `key` fallback; disabling character shortcuts suppresses `O` and `Shift+1..4` and hides their hints.

### Decision 3: Unified `0–100%` Density Declutter, `< 3 km`/Zoom LOD & Screen-Space Reticles (`reticle-lod.ts`)

- **Option A (Unified `declutterDensity` `0..100` mapped to existing `none`/`minimal`/`tactical` + pure `reticle-lod.ts` planner — Recommended):** Store `declutterDensity` (`0..100`, default `0`) in `viewport.svelte.ts`, mapping `setDeclutter("none"|"minimal"|"tactical")` to `0`/`50`/`100` (preserving `#declutter=minimal|tactical` hashes while serializing intermediate ints as `#declutter=<n>`). `declutter` reports the highest preset at or below `declutterDensity` (`0..49` → `none`, `50..99` → `minimal`, `100` → `tactical`), and `H` moves to the next preset above the current density (wrapping from `tactical` to `none`). Implement `ui/src/lib/viewport/reticle-lod.ts` for frustum culling (`visible === false` dropped), distance+zoom LOD (`articulated` when `rangeM < 3000 && zoomPxPerM >= 0.08`, else `compact` tactical symbol), screen-space corner-bracket bounding boxes + range/bearing callouts (referenced to tethered/selected ownship else camera center), and priority-ordered AABB callout occlusion culling that never hides selected, tethered, or `error`/`warning` UXS vehicles.
  - *Cost & Blast Radius:* ~280 LOC in `reticle-lod.ts` + `TacticalCanvas.svelte` `rAF` draw integration; zero `20 Hz` `$state` invalidation.
  - *Forecloses:* Conflicting dual declutter controls or hiding faulted ownship under high density declutter.
- **Option B (Separate `declutterDensity` state independent of `declutter` enum):** Creates contradictory toolbar states (`tactical` + `0%`) and doubles toolbar footprint. *Forecloses:* single declutter model.
- **Adopter Seam:** Existing `viewportStore.declutter`, `setDeclutter()`, and `M2` hash tests remain backwards-compatible; callers reading `declutterDensity` get `0..100` continuous control.

### Decision 4: Compact Expandable Optics/LOD Toolbar Drawer & `#...` URL Persistence

- **Option A (Single `Optics` toggle chip + non-modal popover drawer + `#...` URL hash sync — Recommended):** Add one compact `Optics: <Preset>` toggle (`aria-expanded`, `aria-controls`, `Escape` focus return) to `.viewport-toolbar`, expanding a non-modal drawer containing preset chips, FLIR ramp chips (`white-hot`, `black-hot`, `ironbow`), `Contrast` (`0.5–2.0`) & `Gain` (`0.5–2.0`) sliders, and the `0–100%` `Declutter` slider. Persist non-default `optics`, `ramp`, `contrast`, `gain`, and `declutter` in `#...` URL hash (omitting defaults so default hash stays `""`).
  - *Cost & Blast Radius:* Preserves `1024×768` / `1440×900` / `200%` zoom headroom and unobstructed northern range-ring labels (`spec.md:115,233`).
  - *Forecloses:* Always-visible inline sliders consuming 2–3 extra toolbar rows at `1024×768`.
- **Option B (Always-expanded inline preset/ramp buttons and sliders in `.viewport-toolbar` without URL sync):** Crowds compact viewports and drops optics mode across shared links. *Forecloses:* compact desktop headroom and shareable optics links.
- **Adopter Seam:** Operators doing nothing see a single collapsed `Optics: Normal` chip and unchanged default `#...` URLs.

## Risks / Trade-offs

- **WebGL Context Budget:** Lazy allocation on non-`normal` activation + explicit `loseContext()` / buffer teardown on unmount prevents exhausting Chromium's per-tab context limit alongside MapLibre and Sigma.
- **Cross-Origin Video Tainting:** `texImage2D` on an untrusted `<video>` throws `SecurityError`; `OpticsSurfaceRenderer` catches and falls back cleanly without breaking the `rAF` loop.
- **Compact Layout & Range-Ring Clearance:** Drawer opens as a non-modal overlay inside `.tactical-viewport` with `Escape` focus return and zero horizontal overflow at `1024×768` and `200%` zoom.

## Migration Plan

1. Obtain proposal approval on `proposal.md`, `design.md`, and `specs/cop-ui/spec.md`.
2. Land `ui/src/lib/viewport/optics/` (GLSL ES 3.00 shaders, `OpticsCrossfadeMachine`, `OpticsSurfaceRenderer`, math oracle + Vitest tests) and `MapLibreAdapter` `preserveDrawingBuffer`/`getCanvas()`.
3. Land `ui/src/lib/viewport/reticle-lod.ts`, `viewport.svelte.ts`, `hotkeys.ts`, `+page.svelte`, and `TacticalCanvas.svelte` integration with Vitest unit/property tests, UI copy-typecheck-test-restore mutation checks, and headless Chromium Playwright E2E WebGL pixel/HUD-isolation tests; pass `task verify`.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, 3A, and 4A—including 2A's `O` cycle + `Shift+1..4` preset hotkeys preserving existing `1`–`9` `FleetFilmstrip` selection over `#18`'s draft `1–4` wording—unless another option is named).
