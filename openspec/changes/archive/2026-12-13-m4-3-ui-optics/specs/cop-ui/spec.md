## ADDED Requirements

### Requirement: Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
`ui/src/lib/viewport/optics/`, `viewport.svelte.ts`, `hotkeys.ts`, and `TacticalCanvas.svelte` SHALL run clean-room GLSL ES 3.00 optics (`normal`, `nvg`, `flir` ramps, `noir`, `500 ms` `intensity` cross-fade, `contrast`/`gain`) strictly inside `.viewport-surface` (basemap, NED grid, or `<video>`), keeping `.safety-hud-canvas` safety hues and panels invariant, binding `O`/`Shift+1..4` without breaking `1`–`9` filmstrip, syncing `#...` hashes, and falling back safely.

#### Scenario: Optics uniform cross-fade state machine and luminance ramps compute deterministic transitions and clamp bounds
- **WHEN** `OpticsCrossfadeMachine` transitions across `normal`, `nvg`, `flir` (`white-hot`, `black-hot`, `ironbow`), and `noir` (including mid-transition retargeting) with operator `contrast` and `gain` adjustments (`0.5..2.0`, plus out-of-range/non-finite sanitization)
- **THEN** `intensity` advances monotonically along the `500 ms` smoothstep ramp (`0 -> 1`, reversing cleanly on mid-fade return), sets `active === false` once settled on `normal` to stop idle optics-canvas blits, evaluates BT.601 (`0.299R + 0.587G + 0.114B`) luminance ramps deterministically in `[0, 1]`, and clamps invalid `contrast`/`gain` inputs

#### Scenario: WebGL2 optics pass isolates .viewport-surface from .safety-hud-canvas and degrades safely without WebGL2 or on tainted video
- **WHEN** `TacticalCanvas.svelte` activates `nvg`, `flir`, and `noir` presets over MapLibre basemap, NED grid, or an optional `<video>` surface (including cross-origin `SecurityError` and zero-WebGL2 environments) while an armed or faulted UXS vehicle renders on `.safety-hud-canvas` alongside `AuthorityBanner`
- **THEN** the optics `<canvas>` mounts strictly inside `.viewport-surface` (`z-index: 1`) beneath `.safety-hud-canvas` (`z-index: 2`), filters only `.viewport-surface` pixels while leaving `#ef4444`/`#f59e0b`/`#22c55e` HUD colors and Svelte panels invariant, degrades gracefully on `SecurityError` or absent WebGL2, and disposes GL resources on unmount

#### Scenario: Optics hotkeys, compact drawer, and URL hash preserve 1-9 FleetFilmstrip and compact desktop headroom
- **WHEN** an operator presses `O` or `Shift+1..4` (versus unmodified `1`–`9`, editable targets, or disabled character shortcuts), toggles the non-modal `.viewport-toolbar` Optics drawer (`Escape` focus return), and serializes/hydrates non-default optics state through `#...` URL hashes
- **THEN** unmodified `1`–`9` keep selecting `FleetFilmstrip` entities, `O` cycles optics and `Shift+1..4` jumps to presets `1`–`4` when shortcuts are enabled on non-editable targets, non-default `optics`/`ramp`/`contrast`/`gain` values round-trip while defaults serialize to `""`, and `1024×768`/`200%` zoom keep zero overflow or range-ring occlusion

### Requirement: Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
`ui/src/lib/viewport/reticle-lod.ts`, `viewport.svelte.ts`, and `TacticalCanvas.svelte` SHALL project tracked `uxs.*` and `cop.*` positions in `rAF` into frustum-culled 2D bounding-box reticles, range/bearing callouts, and viewsheds with `< 3 km`/zoom LOD switching (articulated silhouettes + velocity/crab vectors close-range vs compact symbols far/zoomed-out) and `0–100%` priority-ordered AABB occlusion declutter that never hides selected, tethered, or `error`/`warning` ownship UXS vehicles.

#### Scenario: Distance and zoom LOD thresholds switch between articulated close-range silhouettes and compact distant symbols with frustum culling
- **WHEN** `reticle-lod.ts` evaluates tracked `Quadcopter`, `Rover`, `SurfaceBoat`, and external `cop.*` contacts across close range (`< 3000 m`), boundary (`3000 m`), far range (`> 3000 m`), wide zoom (`< 0.08 px/m`), and off-screen frustum positions
- **THEN** off-screen entities are frustum-culled (`visible === false`, zero draw/hit entries), entities at `< 3000 m` and `>= 0.08 px/m` resolve to `articulated` LOD (silhouette, velocity/crab vectors, corner-bracket box, range/bearing callout), and entities at `>= 3000 m` or `< 0.08 px/m` swap to `compact` symbols while keeping fault halos

#### Scenario: Unified 0-100% density declutter and AABB occlusion culling protect selected and faulted ownship while syncing H and URL hash
- **WHEN** dense overlapping `uxs.*` vehicles (including a selected vehicle and an unselected `P4 McuFailsafe` / `P1 DirectCrsfOverride` faulted vehicle) and external `cop.*` contacts are evaluated across `declutterDensity` `0%`, `50%`, `75%`, and `100%`, and toggled via slider, chips, `[H]`, and `#declutter=...`
- **THEN** AABB occlusion suppresses lower-priority callouts monotonically with density, selected/tethered/`error`/`warning` ownship stay visible in safety tones, `declutter` reports the highest preset at or below `declutterDensity` (`0..49` → `none`, `50..99` → `minimal`, `100` → `tactical`), `H` moves to the next preset above current density (wrapping `tactical` → `none`), and `#declutter=...` round-trips
