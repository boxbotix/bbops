## Context

- `ui/package.json:42-47` ships 4 runtime dependencies (`graphology*`, `sigma` from `M2.2` `#9`); `ui/svelte.config.js:15-21` emits static SPA `ui/build` (`Taskfile.yml:58-64`), and `ui/vite.config.ts:13-47` proxies backend routes to `127.0.0.1:8080` (`ui/Caddyfile:49-106`) and runs `jsdom` Vitest (`:42`) with zero WASM copy plugins.
- `ui/src/lib/viewport/adapter.ts:4-48` defines `ViewportAdapter` and documents the `M4.1` surface seam (`:34-38`), implemented by `NedGridAdapter` and `WGS-84 <-> NED` helpers in `ui/src/lib/viewport/ned-grid.ts:19-36,136-246,778-1146`.
- `ui/src/lib/components/TacticalCanvas.svelte:48-66,135-190,407-751,850-1033` mounts `.viewport-surface` (`z-index: 1`) strictly beneath `.safety-hud-canvas` (`z-index: 2`), `AuthorityBanner.svelte:25-173`, and `PilotWorkspace.svelte:264-357`; `SkgPane.svelte:83-98,221-228` probes WebGL and disposes `sigma` on unmount.
- `ui/src/lib/stores/viewport.svelte.ts:22-91,195-339,438-538`, `ui/src/lib/viewport/hotkeys.ts:96-243`, and `ui/src/routes/+page.svelte:54-105` manage selection, tether, chase lock, layers, declutter, and `#...` URL hash sync (`window.history.replaceState`).
- `cmd/bbops/main.go:33-95`, `internal/host/runtime.go:44-59,307-325`, and `internal/host/ui.go:27-33,46-191,314-336` parse CLI flags and serve readiness-gated (`503`) HTTP/WS routes ahead of SPA `index.html` fallback (`http.ServeContent` at `ui.go:311`).
- `PROVENANCE.md:7-34` and `THIRD_PARTY_NOTICES:1-72` enforce `MIT` clean-room attribution; `C360Studio/semconnect` owns OGC CS API (`23-001`/`23-002`) server conformance externally (not imported in `go.mod`).

## Goals / Non-Goals

- **Goals:** Land an offline-first `2.5D`/`3D` geospatial basemap behind `ViewportAdapter`, serve local `-tiles-dir` `.pmtiles` + `< 2 MB` embedded coastline fallback from `cmd/bbops`, consume standard OGC tile/map/feature sources at the edge, clamp surface entities to terrain/MSL, keep world-course glyphs accurate across camera pitch, and support chase/cockpit/oblique/North-Up choreography with lossless `#...` URL view-state handoff.
- **Non-Goals:** Reimplementing `C360Studio/semconnect`'s OGC CS API server, external feed ingestion into `ENTITY_STATES` (`M4.2` `#17`), `NVG`/`FLIR`/`Noir` post-process shaders (`M4.3` `#18`), OGC 3D Tiles photogrammetry plugins without an upstream dataset, or changing `M3.1` actuation (`#11`).

## Decisions

### Decision 1: Geospatial Engine & OGC Edge Projection (`ViewportAdapter`)

- **Option A (`maplibre-gl` `^6.22.0` + `pmtiles` `^4.5.0`, `BSD-3-Clause` — Recommended):** ~300 KB gzipped ESM behind `MapLibreAdapter` in `ui/src/lib/viewport/`, supporting WebGL2 `projection: { type: "globe" }` + Mercator zoom transition, `terrarium` Raster-DEM terrain, `.pmtiles` archives, OGC API – Tiles (`WebMercatorQuad` MVT/raster/DEM), OGC API – Features & CS API Part 1 GeoJSON (`Systems`, `Deployments`, `SamplingFeatures` frustums/sectors, translating `CRS84` `[lon, lat, altEllipsoid]` at the edge), `{bbox-epsg-3857}` WMS, and `EPSG:3857` WMTS, retaining `NedGridAdapter` as zero-WebGL fallback.
  - *Cost & Blast Radius:* 2 `BSD-3-Clause` runtime npm packages; isolated to `ui/package.json`, `ui/src/lib/viewport/`, `TacticalCanvas.svelte`, and `THIRD_PARTY_NOTICES`.
  - *Forecloses:* Built-in OGC 3D Tiles photogrammetry without later mounting a lazy overlay, and polar Web Mercator tiles past `±85.0511°`.
- **Option B (`@cesium/engine`, `Apache-2.0`):** ~890 KB–1.3 MB+ gzipped bundle plus Draco/LERC/KTX2 WASM workers in `ui/vite.config.ts:11-38`, higher GPU/RAM floor, and no native `.pmtiles` MVT reader. *Forecloses:* sub-350 KB geospatial bundle and zero-conversion `.pmtiles` vector basemaps.
- **Option C (Option A + eager `@deck.gl/maplibre` / `@loaders.gl/3d-tiles`):** Ships unused lazy `Tile3DLayer` chunks now. *Cost & Blast Radius:* larger dependency tree and cross-major version coupling with zero `M4.1` caller. *Forecloses:* minimal two-package dependency footprint until a 3D Tiles dataset arrives.
- **Adopter Seam:** `ui/src/lib/components/` and `ui/src/lib/stores/` call `ViewportAdapter` in `[lat, lon, altMsl]` / `NED`; `CRS84` `[lon, lat, altEllipsoid]` stays confined to `ui/src/lib/viewport/`. Callers doing nothing run on `NedGridAdapter` in `jsdom` Vitest and WebGL-disabled browsers.

### Decision 2: Offline `.pmtiles`, Coastline Fallback & Loopback-Guarded OGC Edge (`cmd/bbops` + `internal/host`)

- **Option A (Go stdlib `http.ServeContent` `.pmtiles` + `< 2 MB` embedded coastline + host-allowlisted `EPSG:3857` OGC proxy — Recommended):** Serve local `-tiles-dir` `.pmtiles` archives via Go stdlib `http.ServeContent` (`206 Partial Content`) with a `< 2 MB` embedded coastline fallback (`/tiles/manifest.json`, `/tiles/<archive>.pmtiles`, reserved in `internal/host/ui.go:314-336` so missing archives return `404` rather than SPA `index.html`) alongside a host-allowlisted `/tiles/ogc/<source-id>/...` proxy/loader (never arbitrary client URLs; credentials withheld from browser) for `WebMercatorQuad` (`EPSG:3857`) OGC API – Tiles / WMTS and `{bbox-epsg-3857}` WMS; validate tile-matrix CRS at the boundary, reject unsupported `WorldCRS84Quad`-only (`EPSG:4326`) WMTS endpoints with an explicit diagnostic, and defer server-side `EPSG:4326 -> EPSG:3857` raster tile reprojection via `// shortcut:` until an operator supplies an endpoint lacking `EPSG:3857` and WMS `{bbox-epsg-3857}`.
  - *Cost & Blast Radius:* ~140 lines of Go stdlib HTTP handler + config validation code; zero SQLite/CGO or image-warping dependencies.
  - *Forecloses:* Unlisted browser-supplied proxy URLs (preventing SSRF) and first-cut `WorldCRS84Quad`-only WMTS raster warping.
- **Option B (`MBTiles` SQLite store + eager Go `EPSG:4326 -> EPSG:3857` raster warp):** Adds `modernc.org/sqlite` and server-side raster decode/re-encode CPU overhead in `go.mod` with no active caller. *Forecloses:* zero-dependency Go tile serving.
- **Adopter Seam:** Operators run `bbops` offline with zero flags (serving the embedded coastline `.pmtiles`) or pass `-tiles-dir` / host OGC source definitions; doing nothing boots offline with zero API keys or external requests.

### Decision 3: Terrain-Clamped Geodesy, Pitched Course Projection & URL View-State Handoff

- **Option A (Surface clamping, DEM-verified `AGL`, tangent-step `screenCourseRad`, and settle-synced `#...` URL state — Recommended):** Clamp `Rover`, `SurfaceBoat`, and surface contacts to terrain/MSL while projecting `Quadcopter` altitude in 3D; report numeric `AGL` strictly when `terrarium` DEM elevation is loaded at `[lat, lon]` (displaying relative `-ned[2]` / `AGL N/A` otherwise, never fabricated `0 m`); project a horizontal North-referenced tangent step so `screenCourseRad` preserves true world course across `0°..60°` camera pitch; and extend `viewport.svelte.ts` with Chase, Cockpit, Oblique (`35°`), North-Up (`0°`), camera pose, and OGC/map layer tokens that emit `""` at defaults and sync `window.history.replaceState` on discrete transitions / `moveend`.
  - *Cost & Blast Radius:* Pure geodesy/projection and hash codec updates in `ui/src/lib/viewport/` and `viewport.svelte.ts`; preserves all `M2` hash tests.
  - *Forecloses:* Per-`rAF` URL mutations (avoiding browser `replaceState` rate-limit exceptions) and unverified `AGL` claims without DEM data.
- **Option B (Planar `heading - bearing` under pitch, zero-elevation `AGL` default, and per-frame hash sync):** Misaligns bow/crab vectors under perspective tilt, fabricates `AGL == MSL` when DEM is absent, and triggers `replaceState` throttling. *Forecloses:* accurate pitched tactical vectors and honest flight clearance telemetry.
- **Adopter Seam:** Existing `ViewportAdapter.screenCourseRad(headingRad)` and `M2` `#...` hashes remain 100% compatible; callers passing an anchor point get pitch-exact screen course at off-center positions.

### Decision 4: `M4.3` Sensor Optics Seam Compatibility (`TacticalCanvas.svelte`)

- **Option A (Isolated `.viewport-surface` WebGL2 mount with zero premature `M4.1` optics hooks — Recommended):** `MapLibreAdapter` mounts its WebGL2 `<canvas>` inside `.viewport-surface` strictly beneath `M2.2`'s upper 2D `rAF` safety HUD (`TacticalCanvas.svelte`, `AuthorityBanner.svelte`) with zero engine-specific shader hooks or new `ViewportAdapter` optics methods in `M4.1`; `M4.3` (`#18`) binds its standalone WebGL2 blit pass to `.viewport-surface` when optics land.
  - *Cost & Blast Radius:* 0 dead `M4.1` optics methods; preserves `openspec/specs/cop-ui/spec.md:51-53` safety-hue isolation.
  - *Forecloses:* MapLibre-internal depth-buffer shader coupling unless explicitly introduced in a future change.
- **Option B (MapLibre CustomLayer post-process hooks in `M4.1`):** Couples `#18` to MapLibre internals and ships dead `M4.1` code. *Forecloses:* engine-agnostic map + `<video>` optics reuse.
- **Adopter Seam:** `TacticalCanvas.svelte` draws reserved safety colors (`red`, `amber`, `green`) on `.safety-hud-canvas` unchanged; callers doing nothing keep un-post-processed safety symbology.

## Risks / Trade-offs

- **`WorldCRS84Quad`-Only WMTS Deferral:** Boundary CRS validation fails closed with an explicit diagnostic (`// shortcut:`) until an operator supplies an endpoint lacking `EPSG:3857` WMTS and `{bbox-epsg-3857}` WMS.
- **WebGL Context Lifecycle:** `MapLibreAdapter.dispose()` must release its WebGL2 map instance on unmount/fallback alongside `SkgPane.svelte:225`.
- **`semconnect` Boundary:** Keep `M4.1` GeoJSON footprints purely standard GeoJSON so `M4.2` (`#17`) consumes CS API over HTTP/GeoJSON without `semstreams` imports or `authority_foreign` ID traps.

## Migration Plan

1. Obtain proposal approval on `proposal.md`, `design.md`, and `specs/{cop-ui,host-runtime}/spec.md`.
2. Land `-tiles-dir`, embedded `< 2 MB` coastline `.pmtiles`, and `/tiles/*` Range + OGC validation routes in `cmd/bbops` / `internal/host` (+ Vite/Caddy proxies).
3. Land `maplibre-gl` + `pmtiles`, `MapLibreAdapter`, OGC edge builders, pitched geodesy/AGL, camera choreography, URL hash extensions, `THIRD_PARTY_NOTICES`, and Go/Vitest/Playwright E2E tests; pass `task verify`.

## Open Questions

None beyond proposal approval (`Architect/Developer: gemini (gemini-4-carbon, medium)`).

## Round-limit read

Outside design read after the fourth `REQUEST CHANGES` on PR #85 (records 7659109313, 7660414449, 7661096898, 7661765020; judge ruling 7661217746; invariant notes 7660181239, 7660868902, 7661540507), at head `995e4ef` against merge base `43727ff`. Architect: claude (claude-opus-5-5, high). Implementer: gemini (gemini-4-carbon, medium). Reviewer: codex (gpt-6.2-astra, high). All three are launch attestations. This section carries no verdict and the merge gate does not read it.

### Do the open findings share a mechanism?

- One finding is open. A shared view's 45° bearing displays as 0° when the link is applied from Chase or Cockpit, or on a remount after an earlier North-Up (`specs/cop-ui/spec.md:21-23`). The round-4 record closes the PMTiles, pending-center, OGC layer-name and MLT findings, so the OGC and PMTiles families have nothing open.
- It is the fourth instance of one mechanism. `TacticalCanvas.svelte` copies store state onto the adapter through component-local edge memory, and each round moved an edge: a pre-mount layer snapshot (round 1 #8), an early-consumed zoom signature (round 2 #1), per-tick signature reapplication (round 3 #2), and now a lock latch and a North-Up counter.
- Trace at head: the effect (`TacticalCanvas.svelte:437-451`) runs `hydrateParsedHashOnce`, which writes the link's bearing (`:289-318`). In the same run `wasHeadingLocked` still holds the pre-link lock (`:90,349-350`), so `exitedHeadingLock` writes 0 (`:366-376`). On remount `appliedNorthUpRevision` restarts at 0 (`:84`) while the store's `northUpRevision` does not (`viewport.svelte.ts:652,860`), so `:339-344` replays a past North-Up after the hydrated pose.

### Is that mechanism needed?

- Edge memory is needed only for a field the adapter changes before the store does: zoom (wheel `:1176-1188`, written back on settle) and center (drag `:1117-1143`, follow, and the pending geographic center held until origin arrival). Those keep the round-3 ruling's once-per-parse rule.
- Bearing and pitch have no such writer. MapLibre mounts with `interactive: false` (`maplibre-adapter.ts:687`), no canvas pointer or wheel handler writes bearing, and the store applies every bearing and pitch change itself: `resetNorthUp` clears both locks and zeroes pitch and bearing (`viewport.svelte.ts:850-861`), and a lock cannot outlive its tether (`:670-672`). `wasHeadingLocked`, `appliedNorthUpRevision` and `northUpRevision` all arrived in the round-3 commit (`git log -S`). `northUpRevision` has one writer (`viewport.svelte.ts:860`) and one reader (`TacticalCanvas.svelte:339,443`), and the North-Up button already writes the adapter itself (`:1390-1392`). None of the three is needed.
- Pitch is already derived from the store on every run at head (`:366,424-432`), so the ruling's "apply bearing and pitch once" already does not hold for pitch. The base derives bearing the same way (base `TacticalCanvas.svelte:139-143,147-161`: untethered and unlocked means 0) and has no camera pose in its hash.

### Simplest design never worse than the base

Decision R1: how the displayed bearing follows the store.

- **Option A: baseline the latches (the reviewer's smallest correction).** Set `wasHeadingLocked` and `appliedNorthUpRevision` from the store whenever a hash is applied or an adapter mounts. *Cost:* about three lines in `TacticalCanvas.svelte`. *Forecloses:* nothing now, but every later camera field and mount path (WebGL fallback swap, remount, `reset()`) must baseline each latch, which is how rounds 1-4 kept reopening.
- **Option B: derive bearing and pitch from the store on every run (recommended).** Untethered: the stored pose's bearing, or 0 without one. Tethered: keep the current rules (`:389,394,416,430`). Pitch stays `resolveEffectivePitchDeg()`. Delete `wasHeadingLocked`, `exitedHeadingLock`, `appliedNorthUpRevision`, the `:339-344` replay and the store's `northUpRevision`; the hash rule keeps only zoom and the pending center. Compare at the store's 0.01° rounding (`viewport.svelte.ts:212`) so a settled value causes no repeat camera writes. *Cost:* a net deletion of about 20 lines in `TacticalCanvas.svelte` and `viewport.svelte.ts`; no test reads the removed counter. *Forecloses:* a rotate gesture that edits the adapter before the store; one must write the store first or join zoom under the once-per-parse rule. When a tether ends, the view returns to the stored free bearing rather than head's 0, which matches the link.
- **Option C: drop free-camera bearing from links.** No control produces a non-zero free bearing; only a hand-edited link does. Ignore it on parse and show 0 when untethered, as the base does. *Cost:* the least code. *Blast radius:* edits the approved scenario, which names free-camera bearing (`specs/cop-ui/spec.md:22-23`), so the spec delta changes and needs re-approval. *Forecloses:* sharing a rotated free view until a rotate control exists.
- **Adopter seam:** `resetNorthUp()`, `applyUrlHash()` and the lock setters keep their signatures; under B nothing reads `northUpRevision`. Doing nothing keeps the round-4 defect.
- **Never worse than the base:** under B a link without `cam=` has no stored bearing, so untethered shows 0 and Chase shows the heading, as at base `:141-143,153-159`. Under A that holds only while every latch is baselined.
- **Verification for the developer run:** for the three histories in the round-4 record, plus a remount with the same store, assert that the adapter bearing equals a fresh mount's with that store. Add a component-level generated history of hash, lock, North-Up and remount steps, checked against a reference model where the untethered displayed bearing equals the stored bearing (protocol § 3).

### Decision R1 ruling

- **Selected Option B** (Hold-my-beer judge `codex (gpt-6.2-astra, high)` ruling on PR #85 `#issuecomment-7671273000` at `235018c01335521e0d9245f2824004e325975005`): in untethered free view, display the current stored pose bearing for both geographic `cam=` and local `ned=` links (defaulting to `0°` without a pose) and compare as a wrapped angle at `0.01°` precision so an already-settled orientation emits no camera write; keep existing tethered bearing rules and `resolveEffectivePitchDeg()`; keep once-per-parse hash hydration strictly for zoom and center (holding any pending geographic `cam=` center until verified origin arrival); and delete `wasHeadingLocked`/`exitedHeadingLock`, both sides of `northUpRevision`/`appliedNorthUpRevision`, bearing/pitch writes in `hydrateParsedHashOnce()`, and the redundant direct `adapter.setCamera({ bearingRad: 0, pitchDeg: 0 })` in the North-Up button handler. Proposal approval at the resulting digest remains pending before code changes resume.
