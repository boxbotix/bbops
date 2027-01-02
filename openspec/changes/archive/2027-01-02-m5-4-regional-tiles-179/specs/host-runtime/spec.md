## MODIFIED Requirements

### Requirement: Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
`cmd/bbops` and `internal/host` SHALL validate `-tiles-dir` offline and serve readiness-gated (`503`; `GET`/`HEAD`) `/tiles/*` routes ahead of SPA fallback (`/tiles/manifest.json` omitting secrets, `/tiles/<name>.pmtiles` `206` ranges with `< 2 MB` coastline fallback, and allowlisted `EPSG:3857` `/tiles/ogc/<id>/...` rejecting `WorldCRS84Quad`), while `scripts/` SHALL stage and conditionally forward `.bbops/tiles/` without altering cold boot.

#### Scenario: Cold offline boot without tiles-dir serves embedded coastline manifest and HTTP 206 byte ranges
- **WHEN** `bbops` boots with default flags (no `-tiles-dir`, zero API keys, and zero external internet access) and a client requests `/tiles/manifest.json` and byte ranges (`Range: bytes=0-126`) on the bundled coastline `.pmtiles` archive before and after runtime readiness (plus a non-`GET`/`HEAD` request, a nonexistent `/tiles/missing.pmtiles`, and traversal `/tiles/../secret.pmtiles`)
- **THEN** pre-ready `/tiles/*` requests return `503 Service Unavailable`, non-`GET`/`HEAD` requests return `405 Method Not Allowed`, post-ready `GET /tiles/manifest.json` lists the `< 2 MB` embedded coastline archive, `Range` requests return `206 Partial Content` with exact PMTiles header bytes and `Accept-Ranges: bytes`, and missing or traversal `/tiles/*` paths return `404`/`400` without falling back to `ui/build/index.html`

#### Scenario: Custom tiles-dir serves operator PMTiles archives and rejects invalid directories or symlinks
- **WHEN** `bbops` is invoked with `-tiles-dir` pointing to a nonexistent path or file versus a readable directory containing valid `.pmtiles` archives (vector, raster, or `terrarium` DEM) alongside a symlink or non-`.pmtiles` file
- **THEN** invalid non-empty `-tiles-dir` paths fail closed before listener startup with a non-zero exit status and stderr diagnostic, while a valid `-tiles-dir` lists and serves regular `.pmtiles` archives with `206 Partial Content` alongside the coastline fallback and refuses symlink or non-`.pmtiles` entries

#### Scenario: Host OGC source validation accepts WebMercatorQuad and EPSG:3857 WMS while rejecting WorldCRS84Quad-only WMTS and credential leaks
- **WHEN** host tile configuration registers `WebMercatorQuad` (`EPSG:3857`) OGC API – Tiles / WMTS and `{bbox-epsg-3857}` WMS sources carrying upstream auth headers versus a `WorldCRS84Quad`-only (`EPSG:4326`) WMTS source or an unlisted `/tiles/ogc/<unknown>` request
- **THEN** `EPSG:3857` sources admit cleanly with upstream credentials omitted from `/tiles/manifest.json`, unlisted source IDs or arbitrary client-supplied URL parameters return `404`/`400` without outbound dialing, and `WorldCRS84Quad`-only (`EPSG:4326`) WMTS sources fail validation with an explicit CRS diagnostic

#### Scenario: Regional PMTiles fetch script stages verified basemap and terrarium DEM archives and demo launchers forward tiles-dir when present
- **WHEN** `scripts/fetch-tiles.sh` runs across valid `builds.json` and `BASEMAP_URL` inputs versus missing external CLI, invalid `BBOX` bounds, malformed build metadata, or corrupt non-PMTiles output, and `scripts/demo-sitl.sh` runs in `sitl` and `mock-sitl` modes with `.bbops/tiles` absent, `.bbops/tiles` present, `TILES_DIR=""`, and explicit `TILES_DIR`
- **THEN** `scripts/fetch-tiles.sh` stages `basemap.pmtiles` and `terrarium-dem.pmtiles` atomically into `${TILES_DIR:-.bbops/tiles}` only after verifying PMTiles v3 headers (discoverable as `vector` and `raster-dem` in `/tiles/manifest.json`) and fails closed without overwriting existing files on invalid inputs
- **AND** both `demo:mock-sitl` and `demo:sitl` launch `bbops` with `-tiles-dir .bbops/tiles` when `.bbops/tiles` exists, omit `-tiles-dir` when absent or `TILES_DIR=""` so default offline coastline cold boot stays unchanged, and forward explicit non-empty `TILES_DIR` values verbatim
