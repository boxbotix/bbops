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
