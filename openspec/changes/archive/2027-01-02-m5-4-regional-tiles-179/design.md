# Design: Regional PMTiles Basemap & Terrarium DEM Recipe and Task Targets (`#179`)

Author: provider `agy` (`gemini`), model `gemini-4-carbon`, effort `medium`.

## Context

- **Bundled coastline fallback & local PMTiles classification (`internal/host/pmtiles.go:315-336,412-455`, `internal/host/tiles.go:136-175,734-756,847-967`, `ui/src/lib/viewport/ogc-sources.ts:471-521,953-1083`):** Default cold boot serves `coastline.pmtiles` (`< 2 MB` `z0..z2` continental polygons/lines in `pmtiles.go:421`), which draws no street, water, building, or elevation detail at mission-planning zoom. When `-tiles-dir` points to a readable directory, `discoverLocalPMTiles` (`tiles.go:921-967`) serves regular `[A-Za-z0-9._-]+.pmtiles` archives alongside `coastline.pmtiles`; `InspectPMTilesHeader` (`pmtiles.go:315-327`) classifies raster archives whose filename contains `terrarium` or ends in `-dem.pmtiles`/`_dem.pmtiles` (or whose metadata carries `"encoding": "terrarium"`) as `kind: "raster-dem"`, and `buildOfflineStyleFromManifest` (`ogc-sources.ts:1022-1055`) wires `raster-dem` into MapLibre 3D `terrain` + `queryTerrainElevationM` while rendering discovered `vector_layers` in `bbops`'s dark non-safety tactical palette with zero external glyph/sprite requests.
- **Demo task wiring, SITL geographic origin & `.gitignore` (`Taskfile.yml:73-81`, `scripts/demo-sitl.sh:1-165`, `internal/mocksitl/swarm.go:73-75`, `.gitignore:47`, `README.md:71-72,108,153-177`, `docs/BBSTACK_SITL.md:31-60,84-94`):** Both `bbops-mock-sitl` and `bbnav sitl` center default scenarios at `37.7749, -122.4194` (San Francisco Bay). `.bbops/` is already gitignored (`.gitignore:47`). `scripts/demo-sitl.sh:109` launches `bbops` without `-tiles-dir`, while `Taskfile.yml:73-76` (`demo:mock-sitl`) invokes only `cmd/bbops-mock-sitl` without starting `bbops`.

## Goals / Non-Goals

- **Goals:** Document a reproducible clean-room recipe (`docs/TILES.md`, linked from `README.md` and `docs/BBSTACK_SITL.md`) naming open data sources, licenses, and attribution for a regional street-level vector `.pmtiles` basemap and a `terrarium` DEM `.pmtiles` archive; add `task tiles:fetch` (`scripts/fetch-tiles.sh`) using an external CLI (`pmtiles` / `go-pmtiles` + `curl`) with zero `go.mod` or `ui/package.json` changes to populate gitignored `.bbops/tiles/`; make both `task demo:mock-sitl` and `task demo:sitl` pass `-tiles-dir` when `.bbops/tiles` exists; preserve default zero-network, zero-API-key cold boot (`openspec/specs/host-runtime/spec.md:100-115`).
- **Non-Goals:** Satellite/orthoimagery tiles (owner-selected via `sources.json`), modifying `go.mod` or `ui/package.json`, bundling regional tile archives in Git or the Go binary, or altering `cmd/bbops` default `-tiles-dir ""` cold-boot behavior.

## Decisions

### Decision 1: Rolling Protomaps OSM Basemap + Mapterhorn `terrarium` DEM Extraction via External `pmtiles` CLI (`Taskfile.yml`, `scripts/fetch-tiles.sh`, `docs/TILES.md`)

- **Option 1A (Resolve latest Protomaps OSM vector build via `builds.json` + extract Mapterhorn `terrarium` DEM via external `pmtiles`/`go-pmtiles` CLI into staged `.bbops/tiles/` — Recommended):**
  - Add `tiles:fetch` to `Taskfile.yml` invoking POSIX `scripts/fetch-tiles.sh`. Locate external `PMTILES_BIN` (`pmtiles`, falling back to `go-pmtiles` from `go install github.com/protomaps/go-pmtiles@latest`) and `curl`, failing closed with install instructions (`brew install pmtiles` or `go install`) if absent.
  - Validate `BBOX` (`min_lon,min_lat,max_lon,max_lat`, default `-122.55,37.70,-122.35,37.85` covering the `37.7749, -122.4194` San Francisco Bay SITL origin) for finite numeric bounds (`-180 <= min_lon < max_lon <= 180`, `-85.051129 <= min_lat < max_lat <= 85.051129`) before network execution.
  - When `BASEMAP_URL` is unset, fetch ` ${PROTOMAPS_BUILDS_URL:-https://build-metadata.protomaps.dev/builds.json}` and parse the newest `"key"` matching `^[0-9]{8}\.pmtiles$` (`https://build.protomaps.com/<key>`, OpenStreetMap ODbL Produced Work + Natural Earth Public Domain, Protomaps BSD-3-Clause; attribution `© OpenStreetMap contributors`, `https://www.openstreetmap.org/copyright`); extract `--maxzoom=${BASEMAP_MAXZOOM:-15}` (`--bbox="$BBOX"`). Extract `terrarium` elevation from `${TERRAIN_URL:-https://download.mapterhorn.com/planet.pmtiles}` (`--maxzoom=${TERRAIN_MAXZOOM:-12}`, `--bbox="$BBOX"`, open-data Copernicus GLO-30 + national LiDAR/DEM compilation; attribution `© Mapterhorn`, `https://mapterhorn.com/attribution`).
  - Write both extracts into a `mktemp -d` staging folder, verify non-empty PMTiles v3 magic/version headers (`PMTiles\x03`, `>= 127` bytes), and atomically move them to `${TILES_DIR:-.bbops/tiles}/basemap.pmtiles` and `${TILES_DIR:-.bbops/tiles}/terrarium-dem.pmtiles` (matching `pmtiles.go:317` `-dem.pmtiles` `raster-dem` detection).
  - *Cost & Blast Radius:* 1 additive `Taskfile.yml` target, ~110 lines in `scripts/fetch-tiles.sh`, `docs/TILES.md` + `README.md`/`docs/BBSTACK_SITL.md` links, and offline `httptest` + mock-CLI tests in `internal/host/tiles_test.go`; `0` `go.mod`/`ui/package.json` changes. *Forecloses:* Expiring hardcoded Protomaps daily URLs, half-written `.pmtiles` files on interrupted runs, and repo/binary bloat.
- **Option 1B (Hardcode a single `build.protomaps.com/YYYYMMDD.pmtiles` date, commit regional `.pmtiles` fixtures, or import `go-pmtiles` in `go.mod`):**
  - Hardcoded Protomaps daily dates `404` once pruned, committed archives bloat Git, and `go.mod` imports violate `#179`'s zero-dependency constraint.
  - *Cost & Blast Radius:* Dependency churn or recurring `404` failures. *Forecloses:* Zero-dependency durability.
- **Adopter Seam:** Doing nothing changes nothing (`bbops` boots completely offline on bundled `coastline.pmtiles`). Running `task tiles:fetch` (with optional `BBOX=...`) populates gitignored `.bbops/tiles/{basemap,terrarium-dem}.pmtiles`.

### Decision 2: Full-Stack `demo:mock-sitl` Supervision & Conditional `-tiles-dir` Forwarding Across Both Demo Tasks (`Taskfile.yml`, `scripts/demo-sitl.sh`)

- **Option 2A (Extend `scripts/demo-sitl.sh` with `DEMO_MODE=mock-sitl` so both `demo:mock-sitl` and `demo:sitl` launch `bbops` and pass `-tiles-dir` when `${TILES_DIR:-.bbops/tiles}` exists — Recommended):**
  - Add `DEMO_MODE="${DEMO_MODE:-sitl}"` (`sitl` | `mock-sitl`) to `scripts/demo-sitl.sh` and update `Taskfile.yml`'s `demo:mock-sitl` to invoke `DEMO_MODE=mock-sitl` on `scripts/demo-sitl.sh` (forwarding `VEHICLES`, `HZ`, and optional `HTTP_PORT`/`BBOPS_UDP_PORT`/`TILES_DIR`), reusing its `UI_DIR`/`BBOPS_BIN`/`BRIDGE_BIN` build checks and FIFO process supervision to run `bbops` (`.bbops/mock-sitl-data`) + `bbops-mock-sitl` in one command without Rust.
  - Resolve `-tiles-dir` identically in both modes: if `TILES_DIR` is unset and `[ -d .bbops/tiles ]`, append `-tiles-dir .bbops/tiles` to `bbops`; if `TILES_DIR` is unset and `.bbops/tiles` is absent (or `TILES_DIR=""`), omit `-tiles-dir`; if `TILES_DIR` is explicitly non-empty, pass `-tiles-dir "$TILES_DIR"` so `bbops` fails closed on invalid paths. Update `README.md` and `docs/BBSTACK_SITL.md` to show single-command `task demo:mock-sitl` alongside manual 2-terminal `./bin/bbops` + `go run ./cmd/bbops-mock-sitl` (`-video-config` / duplicate-`sysid`).
  - *Cost & Blast Radius:* ~45 lines in `scripts/demo-sitl.sh`, 4 lines in `Taskfile.yml`, doc updates, and subprocess tests in `internal/host/tiles_test.go`. *Forecloses:* Using `task demo:mock-sitl` as a swarm-only sender against an already-running `:14550` host (`go run ./cmd/bbops-mock-sitl` / `./bin/bbops-mock-sitl` remains the sender-only command).
- **Option 2B (Keep `demo:mock-sitl` swarm-only and pass `-tiles-dir` only in `scripts/demo-sitl.sh`):**
  - `cmd/bbops-mock-sitl` has no `-tiles-dir` flag and starts no HTTP/tile host, failing `#179`'s requirement that both demo tasks pass `-tiles-dir` when `.bbops/tiles` exists.
  - *Cost & Blast Radius:* Smaller diff, **but leaves `task demo:mock-sitl` without `-tiles-dir` or a running map host**. *Forecloses:* Single-command pure-Go regional-map demo.
- **Adopter Seam:** Both `task demo:mock-sitl` and `BBSTACK_DIR=... task demo:sitl` serve `.bbops/tiles` automatically once fetched and boot offline on `coastline.pmtiles` when `.bbops/tiles` is absent.

## Risks / Trade-offs

- **External network availability during `task tiles:fetch`:** Only `task tiles:fetch` performs network I/O; `task verify`, CI, and `bbops` startup make zero external requests, and operators on air-gapped networks can point `BASEMAP_URL` and `TERRAIN_URL` at local files/mirrors or copy `.bbops/tiles/*.pmtiles` onto removable media.
- **Gate-file merge stop (`Taskfile.yml`):** Modifying `Taskfile.yml` requires direct owner confirmation (`gate-change-approved: <sha>`) and `--match-head-commit` merge after cross-provider `APPROVE`.

## Migration Plan

1. Obtain owner proposal approval (`Approved-by:`) clearing `Hold: OPEN-Q proposal awaits owner approval`.
2. Land `scripts/fetch-tiles.sh`, `scripts/demo-sitl.sh`, `Taskfile.yml` (`tiles:fetch`, `demo:mock-sitl`), `docs/TILES.md`, `README.md`, `docs/BBSTACK_SITL.md`, and `internal/host/tiles_test.go`; pass `task verify` and `ateam doctor --check`; complete cross-provider review, OpenSpec archive, and owner `gate-change-approved: <sha>` merge.

## Open Questions

None — both decisions carry recommended options covered by proposal approval.
