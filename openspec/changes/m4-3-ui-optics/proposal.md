# Add basemap/video WebGL sensor optics shaders and screen-space contact reticle/LOD overlay

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator turns on night-vision, thermal, or dark high-contrast viewing modes, apply the visual filter only to the map or optional camera video layer underneath using a separate graphics pass that starts on demand and degrades cleanly when graphics acceleration is absent, rather than hooking into map engine internals or letting filters alter vehicle safety alerts and panels.
- When an operator switches viewing modes from the keyboard, use a single key to cycle modes and shifted number keys for direct mode selection so unmodified number keys keep switching between fleet vehicles as before, instead of replacing vehicle number shortcuts or changing what number keys do depending on click focus.
- When an operator adjusts clutter from zero to one hundred percent or zooms across regional and close-up views, unify the continuous slider with the existing clutter presets and automatically simplify distant contacts into compact symbols while keeping close-range vehicles articulated and never hiding selected or faulted vehicles, instead of adding a second competing clutter control.
- When an operator configures viewing modes, thermal color ramps, contrast, gain, or clutter density on compact desktop screens, place the detailed sliders inside a compact expandable toolbar drawer and save non-default settings in the shareable page link, instead of permanently crowding the top map toolbar or losing settings on reload.

Track: design (adds two new requirements to `openspec/specs/cop-ui/spec.md` covering WebGL2 sensor optics shaders, safety HUD color invariance, and screen-space reticle/LOD/declutter projection).
Issue: #18
Author: gemini (gemini-4-neon, high)
Approved-by:
Judged-by: claude (claude-opus-5-5, medium) sha256:9cb5b8c77892

## Why

`M4.1` (`#16`) mounted `MapLibreAdapter` inside `.viewport-surface` strictly beneath `.safety-hud-canvas`, and `M4.2` (`#17`) added multi-source `cop.*` contacts with TTL-bounded dead-reckoning and viewsheds. Operators conducting low-light, thermal-contrast, or dense multi-contact HADR missions now need tactical basemap/video sensor optics (`Normal`, `NVG`, `FLIR`, `High-Contrast Noir`) that let reserved red/amber/green safety alerts pop without distorting HUD colors, plus zero-ML screen-space reticles, range/bearing callouts, and scale-aware LOD/density declutter so close-range craft remain articulated while dense regional tracks stay legible.

## What changes

- Add clean-room GLSL ES 3.00 post-process optics (`ui/src/lib/viewport/optics/`) applied strictly inside `.viewport-surface` (WebGL basemap, NED fallback grid, or optional `<video>` surface), with `Normal`, `NVG` (monochrome phosphor + subtle grain/vignette), `FLIR` (`0.299R + 0.587G + 0.114B` luminance mapped to `white-hot`, `black-hot`, and `ironbow` ramps), `High-Contrast Noir`, smooth `500 ms` `intensity` cross-fade, and `contrast`/`gain` uniforms.
- Add pure-TypeScript screen-space frustum culling, bounding-box reticles, range/bearing callouts, `< 3 km`/zoom LOD switching, and priority-ordered `0–100%` AABB occlusion/density declutter (`ui/src/lib/viewport/reticle-lod.ts`) wired into `TacticalCanvas.svelte`'s `rAF` 2D overlay.
- Extend `viewport.svelte.ts`, `hotkeys.ts`, and `TacticalCanvas.svelte` with optics/density state, `#...` URL hash persistence, compact expandable Optics/LOD toolbar drawer, and `O` / `Shift+1..4` hotkeys (preserving `1`–`9` `FleetFilmstrip` selection).

## Capabilities and impact

Extends `cop-ui` only (`ui/src/lib/viewport/`, `ui/src/lib/stores/viewport.svelte.ts`, `ui/src/lib/components/TacticalCanvas.svelte`, `ui/src/routes/+page.svelte`, and `ui/e2e/`). Zero new Go changes, zero new npm dependencies, zero `ViewportAdapter` optics hooks, zero gate files modified, and full compliance with `PROVENANCE.md` §2.3 clean-room graphics math.
