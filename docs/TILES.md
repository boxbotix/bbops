# Regional Offline Basemap & Terrarium Terrain Recipe (`-tiles-dir` / `task tiles:fetch`)

By default (when `-tiles-dir` is omitted), `bbops` boots completely offline with zero network calls and zero API keys, serving its `< 2 MB` embedded global coastline archive (`coastline.pmtiles`, `z0..z2` continental outlines) via HTTP `206 Partial Content` at `/tiles/*`.

For street-level mission planning (`z14+` roads, buildings, waterbodies, survey polygon context) and 3D terrain elevation (`terrarium` Raster-DEM relief and DEM-verified `Quadcopter` `AGL` clearance), `task tiles:fetch` (`scripts/fetch-tiles.sh`) extracts a regional vector basemap and a regional `terrarium` DEM archive into gitignored `.bbops/tiles/` using the external `pmtiles` CLI—adding **zero** `go.mod` or `ui/package.json` dependencies and leaving default offline cold boot unchanged.

---

## 1. Prerequisites (Preparation Machine)

On the internet-connected preparation machine running `task tiles:fetch`, ensure:

- **Node.js `22.13+` LTS (or `24+`)** (`node` in `PATH` or `NODE_BIN=/path/to/node`; see [README.md § 2 Build & Test Prerequisites](../README.md#2-build--test-prerequisites)) — required before download for JSON catalog parsing and PMTiles v3 archive verification even when both `BASEMAP_URL` and `TERRAIN_URL` are pinned.
- **`curl`** (`curl` in `PATH` or `CURL_BIN=/path/to/curl`) — required when `BASEMAP_URL` is unset to resolve Protomaps `builds.json`.
- **Protomaps `pmtiles` external CLI** (`go-pmtiles`, `BSD-3-Clause`; air-gapped target workstations serving pre-fetched archives via `bbops -tiles-dir` need only `./bin/bbops`):

- **Homebrew (macOS / Linux):**
  ```sh
  brew install pmtiles
  ```
- **Go toolchain (installs `go-pmtiles` into `$(go env GOPATH)/bin` without touching `go.mod`):**
  ```sh
  GOTOOLCHAIN=auto go install github.com/protomaps/go-pmtiles@latest
  ```
  *(Ensure `$(go env GOPATH)/bin` — typically `~/go/bin` — is on `PATH`, or pass `PMTILES_BIN=/path/to/go-pmtiles`. `scripts/fetch-tiles.sh` checks `PMTILES_BIN`, then `pmtiles`, then `go-pmtiles`.)*
- **Precompiled binaries:** Download from [`protomaps/go-pmtiles` Releases](https://github.com/protomaps/go-pmtiles/releases).

---

## 2. Quick Fetch (`task tiles:fetch`)

### Default San Francisco Bay SITL Region

Both `bbops-mock-sitl` and `boxbotix/bbstack` `bbnav sitl` spawn default simulated fleets around **`37.7749, -122.4194`** (San Francisco Bay). Fetch street-level vector tiles (`z0..15`) and `terrarium` elevation tiles (`z0..12`) for the default bounding box (`-122.55,37.70,-122.35,37.85`):

```sh
task tiles:fetch
```

This stages and verifies PMTiles v3 headers in a temporary directory before atomically writing:

- `.bbops/tiles/basemap.pmtiles` (`kind: "vector"`, `tile_type: "mvt"`)
- `.bbops/tiles/terrarium-dem.pmtiles` (`kind: "raster-dem"`, `encoding: "terrarium"`)

### Custom Field-Site Bounding Box (`BBOX`)

Pass `BBOX=min_lon,min_lat,max_lon,max_lat` in WGS-84 decimal degrees (`-180 <= min_lon < max_lon <= 180`, `-85.051129 <= min_lat < max_lat <= 85.051129`):

```sh
# Example: Boulder / Front Range test area
BBOX=-105.35,39.95,-105.15,40.10 task tiles:fetch
# Or as a trailing Task variable:
task tiles:fetch BBOX=-105.35,39.95,-105.15,40.10
```

### Configuration Variables

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| `BBOX` | `-122.55,37.70,-122.35,37.85` | WGS-84 bounding box `min_lon,min_lat,max_lon,max_lat`. |
| `TILES_DIR` | `.bbops/tiles` | Output directory (gitignored under `.bbops/`; must be a regular directory, never a symlink). |
| `PMTILES_BIN` | `pmtiles` *(or `go-pmtiles`)* | Path or binary name of the external `pmtiles` CLI. |
| `NODE_BIN` | `node` | Path or binary name of Node.js used for `builds.json` parsing and PMTiles v3 header/kind verification. |
| `CURL_BIN` | `curl` | Path or binary name of `curl` used when `BASEMAP_URL` is unset. |
| `BASEMAP_URL` | *(resolved from `builds.json`)* | Optional pinned `.pmtiles` URL or local file path for the vector basemap extract. |
| `BASEMAP_MAXZOOM` | `15` | Maximum zoom (`0..26`) extracted into `basemap.pmtiles` (MapLibre overzooms vector geometry cleanly to `z22`). |
| `TERRAIN_URL` | `https://download.mapterhorn.com/planet.pmtiles` | Source `.pmtiles` URL or local file path for `terrarium`-encoded DEM tiles (for higher-zoom regional LiDAR `z13..17`, point `TERRAIN_URL` at a regional Mapterhorn archive and raise `TERRAIN_MAXZOOM`). |
| `TERRAIN_MAXZOOM` | `12` | Maximum zoom (`0..26`) extracted into `terrarium-dem.pmtiles`. |

---

## 3. Data Sources, Licenses & Required Attribution

### Street-Level Vector Basemap (`basemap.pmtiles`)

- **Upstream Data & Build Pipeline:** [Protomaps Daily OpenStreetMap Builds](https://maps.protomaps.com/builds/) (indexed dynamically via `https://build-metadata.protomaps.dev/builds.json` → `https://build.protomaps.com/<YYYYMMDD>.pmtiles` so rolling retention pruning never breaks fetches), compiled from [OpenStreetMap](https://www.openstreetmap.org/) and [Natural Earth](https://www.naturalearthdata.com/).
- **Licenses:**
  - OpenStreetMap geodata: **[Open Database License (ODbL 1.0)](https://opendatacommons.org/licenses/odbl/1-0/)** (Produced Work).
  - Natural Earth low-zoom physical/cultural data: **Public Domain ([CC0](https://www.naturalearthdata.com/about/terms-of-use/))**.
  - Protomaps Basemaps schema & tiling software: **BSD-3-Clause** ([`protomaps/basemaps`](https://github.com/protomaps/basemaps)).
- **Required Attribution:**
  ```text
  © OpenStreetMap contributors (https://www.openstreetmap.org/copyright)
  ```

### Terrarium RGB Elevation DEM (`terrarium-dem.pmtiles`)

- **Upstream Data & Build Pipeline:** [Mapterhorn Open Terrain Project](https://mapterhorn.com/) (`https://download.mapterhorn.com/planet.pmtiles` global `z0..12`, plus regional `z13..17` archives on Source Cooperative / `download.mapterhorn.com`), storing elevation in Mapzen Terrarium RGB (`elevation_m = (R * 256 + G + B / 256) - 32768`).
- **Licenses:** Open-data terrain compilation aggregating **ESA Copernicus DEM GLO-30** and national/regional open-access government LiDAR and DEM datasets. Individual source terms by region are cataloged at **[https://mapterhorn.com/attribution](https://mapterhorn.com/attribution)**.
- **Required Attribution:**
  ```text
  © Mapterhorn (https://mapterhorn.com/attribution)
  ```
  *(When redistributing extracted DEM archives or rendered maps externally, include the applicable regional elevation agency credits listed at `https://mapterhorn.com/attribution`.)*

---

## 4. Manual `pmtiles extract` Equivalent & Naming Rules

If you prefer running `pmtiles` directly without `task tiles:fetch`:

```sh
mkdir -p .bbops/tiles

# 1. Resolve the newest direct YYYYMMDD.pmtiles entry key from https://build-metadata.protomaps.dev/builds.json
LATEST_KEY=$(curl -fsSL https://build-metadata.protomaps.dev/builds.json \
  | node -e 'const d=JSON.parse(require("node:fs").readFileSync(0,"utf8"));if(!Array.isArray(d))process.exit(1);let b="";for(const e of d){if(!e||typeof e!=="object"||Array.isArray(e))process.exit(1);if(Object.prototype.hasOwnProperty.call(e,"key")&&typeof e.key==="string"&&/^[0-9]{8}\.pmtiles$/.test(e.key)&&(b===""||e.key>b))b=e.key;}if(!b)process.exit(1);process.stdout.write(b);')

# 2. Extract street-level vector basemap (z0..15)
pmtiles extract "https://build.protomaps.com/${LATEST_KEY}" .bbops/tiles/basemap.pmtiles \
  --bbox=-122.55,37.70,-122.35,37.85 --maxzoom=15

# 3. Extract Terrarium RGB DEM (z0..12) — keep 'terrarium' or '-dem.pmtiles' in the filename
pmtiles extract https://download.mapterhorn.com/planet.pmtiles .bbops/tiles/terrarium-dem.pmtiles \
  --bbox=-122.55,37.70,-122.35,37.85 --maxzoom=12
```

> **Filename & Symlink Rules (`internal/host/pmtiles.go`, `internal/host/tiles.go`):**
> - Archive filenames in `-tiles-dir` must be **regular files** (never symlinks) matching `[A-Za-z0-9._-]+\.pmtiles` without leading dots.
> - To ensure raster elevation archives whose embedded JSON metadata omits `"encoding": "terrarium"` are classified as `kind: "raster-dem"` (enabling MapLibre 3D terrain relief and `Quadcopter` DEM `AGL` queries rather than a flat raster overlay), keep `terrarium`, `-dem.pmtiles`, or `_dem.pmtiles` in the output filename (for example `terrarium-dem.pmtiles`).

---

## 5. Serving Tiles in `demo:*` Tasks, Standalone `bbops`, and Air-Gapped Stations

### Demo Tasks (`task demo:mock-sitl` and `task demo:sitl`)

Both demo tasks automatically pass `-tiles-dir .bbops/tiles` to `bbops` whenever `.bbops/tiles` exists:

```sh
# Pure-Go 3-vehicle mock swarm + bbops host (no Rust toolchain required):
task demo:mock-sitl

# Live boxbotix/bbstack bbnav sitl + discovery bridge + bbops host:
BBSTACK_DIR=/path/to/bbstack task demo:sitl

# Temporarily test cold-boot bundled coastline fallback without deleting .bbops/tiles:
TILES_DIR="" task demo:mock-sitl

# Optional custom HTTP and MAVLink UDP ports (forwarded across host and peer):
HTTP_PORT=18080 BBOPS_UDP_PORT=15550 task demo:mock-sitl
```

Once `http://127.0.0.1:8080` is open, `/tiles/manifest.json` lists `coastline` (bundled `z0..z2` global fallback), `basemap` (`vector`), and `terrarium-dem` (`raster-dem`), controllable in the **Fleet (`G`) → Layers & View** drawer.

### Standalone `bbops` Validation, Air-Gapped Copy & `sources.json` Imagery Boundary

1. **Validate directory/config and boot standalone `bbops`:**
   ```sh
   # Validates -tiles-dir readability and any sources.json offline (archive headers/bounds/kinds are verified by task tiles:fetch and GET /tiles/manifest.json):
   ./bin/bbops -validate -tiles-dir .bbops/tiles
   ./bin/bbops -ui-dir ui/build -data-dir .bbops/data -tiles-dir .bbops/tiles
   ```
2. **Air-gapped field stations:** Run `task tiles:fetch` on an internet-connected preparation machine, copy `.bbops/tiles/basemap.pmtiles` and `.bbops/tiles/terrarium-dem.pmtiles` as regular files onto the air-gapped GCS workstation, and launch `bbops` with `-tiles-dir .bbops/tiles` (zero runtime internet access or API keys required).
3. **Satellite / orthoimagery (`sources.json`):** `task tiles:fetch` intentionally fetches only open vector basemap and `terrarium` elevation archives. Operators who have an approved `WebMercatorQuad` (`EPSG:3857`) OGC API – Tiles / WMTS or `{bbox-epsg-3857}` WMS satellite/orthoimagery server configure it in `.bbops/tiles/sources.json` (`{"ogc_sources":[...]}`), which `bbops` validates offline (`-validate`) and proxies via `/tiles/ogc/<id>/...` while stripping upstream auth headers from `/tiles/manifest.json`.
