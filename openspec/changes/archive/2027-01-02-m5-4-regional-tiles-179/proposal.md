# Document regional PMTiles basemap and terrain recipe with fetch and demo task wiring

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator runs the map data fetch task, use an external archive extraction tool to pull a regional street-level vector basemap from the rolling open-street-map build catalog and a regional elevation archive from the global open terrain dataset into an untracked local folder with atomic staging and documented source licensing and attribution, rather than hardcoding an expiring build date, checking map archives into version control, or adding library dependencies.
- When an operator runs either the standalone simulated fleet demo task or the live firmware simulator demo task, start the station host together with the simulator and automatically pass the local map folder whenever that folder exists while keeping cold startup without map files, network access, or credentials unchanged, rather than leaving the standalone demo task without a station host or requiring manual tile flags on demo runs.

Track: design (modifies gate file `Taskfile.yml` and updates `openspec/specs/host-runtime/spec.md`).
Issue: #179
Author: gemini (gemini-4-carbon, medium)
Approved-by: cglusky (2026-12-31) sha256:5a013998fe8c

## Why

`bbops` ships `MapLibreAdapter`, `/tiles/*` HTTP `206` PMTiles serving, `-tiles-dir`, and `sources.json`, but default cold boot serves only a `z0..z2` continental outline (`internal/host/pmtiles.go:421`) that renders nothing at mission-planning zoom (`z14+`). Today `-tiles-dir` has only a single CLI flag row (`README.md:108`), no `Taskfile.yml` target fetches a regional street-level basemap + `terrarium` DEM extract, `scripts/demo-sitl.sh:109` never passes `-tiles-dir`, and `demo:mock-sitl` (`Taskfile.yml:73-76`) runs only `cmd/bbops-mock-sitl` without launching `bbops`.

## What changes

- Add `docs/TILES.md` (linked from `README.md` and `docs/BBSTACK_SITL.md`) documenting the regional `.pmtiles` basemap + `terrarium` DEM extraction recipe, `BBOX` customization, offline validation, `sources.json` boundary note, and full data source, license, and attribution details for Protomaps OpenStreetMap daily builds (ODbL / Natural Earth / BSD-3-Clause; `© OpenStreetMap contributors`) and Mapterhorn global Terrarium DEM (`© Mapterhorn`, Copernicus GLO-30 + regional open elevation sources).
- Add POSIX `scripts/fetch-tiles.sh` and `task tiles:fetch` in `Taskfile.yml` (gate file) using the external `pmtiles` (`go-pmtiles`) CLI and `curl` (zero `go.mod` or `ui/package.json` changes) to validate `BBOX` (default `-122.55,37.70,-122.35,37.85` around the `37.7749, -122.4194` SITL origin), resolve the latest Protomaps build from `build-metadata.protomaps.dev/builds.json` (or `BASEMAP_URL`), extract `basemap.pmtiles` and `terrarium-dem.pmtiles` into a temporary staging directory, verify PMTiles v3 headers, and atomically move both into gitignored `.bbops/tiles/`.
- Update `Taskfile.yml` (`demo:mock-sitl`) and `scripts/demo-sitl.sh` (`DEMO_MODE=sitl|mock-sitl`) so both demo tasks launch `bbops` and pass `-tiles-dir .bbops/tiles` whenever `.bbops/tiles` exists (leaving default cold boot without `-tiles-dir` unchanged), verified by spec-attributed Go subprocess tests in `internal/host/tiles_test.go`.

## Capabilities and impact

Modifies `openspec/specs/host-runtime/spec.md`, gate file `Taskfile.yml`, `scripts/demo-sitl.sh`, `internal/host/tiles_test.go`, `README.md`, and `docs/BBSTACK_SITL.md`, and adds `scripts/fetch-tiles.sh` and `docs/TILES.md`; adds zero `go.mod` or `ui/package.json` dependencies and leaves default offline cold boot unchanged.
