# Add MapLibre GL + PMTiles/OGC ViewportAdapter, chase/cockpit camera lock, and shareable view state

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator opens the tactical map on a browser with graphics acceleration, render a lightweight interactive globe and terrain basemap beneath the tactical symbols using two permissive mapping libraries while falling back automatically to the flat local grid when graphics acceleration is unavailable, instead of bundling a heavy earth engine or speculative photogrammetry plugins.
- When the ground station runs offline or on a tactical network, serve local map archives and a small built-in coastline map directly from the host binary alongside optional host-configured standard web map, tile, and feature layers, while rejecting incompatible legacy geographic tile grids with a clear diagnostic instead of shipping an unused server-side image warping layer.
- When an operator tilts the camera, locks onto a vehicle in chase or cockpit view, or copies a shareable link, keep ground and surface craft anchored to surface height, report terrain clearance only when elevation data is loaded, keep heading vectors aligned with true world course under tilt, and round-trip camera view and active layers in the browser link without rewriting history on every animation frame.
- When rendering the geospatial map beneath tactical symbols and vehicle status banners, isolate the map surface strictly under the safety overlay with no premature night-vision or thermal shader hooks so warning colors stay crisp and unaltered.
- When an operator opens a shared link, switches between free view and heading-locked follow views, resets the compass to north, or reopens the map pane, drive the displayed map rotation and tilt directly from the current view state on every update while applying link zoom and link center once per link load (holding any geographic link center until a verified map origin arrives), rather than tracking local transition latches or dropping shared free-view rotation.

Track: design (touches `cmd/bbops` boot flags and `internal/host` HTTP routes, adds `BSD-3-Clause` UI runtime dependencies, and adds requirements across `openspec/specs/cop-ui/` and `openspec/specs/host-runtime/`).
Issue: #16
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.2-astra, high) sha256:8b85e6582ebc

## Why

`M2.2` (`#9`) established the renderer-agnostic `ViewportAdapter` contract and upper `2D` `requestAnimationFrame` safety HUD backed by `NedGridAdapter`, and `M3.2` (`#12`) qualified multi-vehicle `0xB1` SITL and `20`-vehicle soak operation. Operators running field HADR and coalition missions now need an offline-first `2.5D`/`3D` geospatial globe and terrain basemap with standard OGC tile, map, and feature overlays, terrain-clamped surface projection, chase/cockpit camera tracking with terrain clearance, and shareable view-state URLs—without cloud API keys, bloated WASM earth engines, or coupling `M3.1` actuation and reserved safety HUD colors to WebGL map shaders.

## What changes

- Add `MapLibreAdapter` (`maplibre-gl` `^6.22.0` + `pmtiles` `^4.5.0`, `BSD-3-Clause`) inside `ui/src/lib/viewport/` behind `ViewportAdapter` (spherical `globe` projection, Mercator zoom transition, `terrarium` Raster-DEM terrain, and automatic `NedGridAdapter` fallback when WebGL2 is unavailable), plus `THIRD_PARTY_NOTICES` attribution.
- Add `-tiles-dir` and `/tiles/*` routes in `cmd/bbops` and `internal/host` serving local `.pmtiles` archives and an embedded `< 2 MB` offline coastline fallback via Go stdlib `http.ServeContent` (`206 Partial Content`), paired with host-allowlisted `WebMercatorQuad` (`EPSG:3857`) OGC API – Tiles / WMTS, `{bbox-epsg-3857}` WMS, and `CRS84` OGC API – Features / CS API Part 1 GeoJSON edge loaders (explicitly rejecting `WorldCRS84Quad`-only `EPSG:4326` WMTS at the boundary).
- Add terrain-clamped ground/surface projection, DEM-backed `AGL` clearance readouts (with explicit unverified/relative fallback when no DEM is loaded), pitch-compensated `screenCourseRad` world-course projection, Chase / Cockpit / Oblique (`35°`) / North-Up camera choreography, and backwards-compatible `#...` URL hash serialization.

## Capabilities and impact

Extends `host-runtime` (`-tiles-dir`, `/tiles/manifest.json`, `/tiles/<archive>.pmtiles` `206` byte-range serving, embedded `< 2 MB` coastline fallback, and host-allowlisted `EPSG:3857` OGC proxy validation) and `cop-ui` (`MapLibreAdapter`, OGC `CRS84` / `WebMercatorQuad` / WMS source builders, terrain-clamped geodesy, pitched world-course stability, chase/cockpit/oblique/North-Up choreography, and URL hash handoff). Preserves `PROVENANCE.md` clean-room rules, `NedGridAdapter` `jsdom` compatibility, `20 Hz` Lane 1 / `4 Hz` Lane 2 store separation, and `M3.1` actuation isolation.
