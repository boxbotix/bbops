# Proposal: M3.2 synthetic 0xB1 MAVLink swarm generator, throughput soak, and bbstack SITL qualification

Track: `design` (adds requirements to `mavlink-ingest` and `host-runtime`, adds a new CLI generator entrypoint, and proposes adding developer tasks to gate file `Taskfile.yml`)
Addresses: #12
Author: `gemini` (`gemini-4-neon`, `high`)
Approved-by: coby (2026-12-05) sha256:3097d0d182ac

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- **When developers or automated checks launch the synthetic swarm vehicle simulator:** it runs as a separate standalone command-line tool backed by a shared internal simulation library rather than as a new subcommand on the main ground-control binary, leaving the production host command interface and existing browser end-to-end harness untouched.
- **When automated soak checks step the graph snapshot rate up from slow to fast and gather per-packet streaming metrics:** the ingest component exposes an internal in-process rate adjustment method and read-only counters instead of adding a new web endpoint or splitting the run across restarts.
- **When running the regular test suite versus the full minute-plus stability soak:** every pull request runs the full multi-vehicle closed-loop integration test plus a brief swarm compaction and stability check so regular runs stay fast, while the full sixty-five-second WebSocket stability soak runs via an explicit task trigger and records its measured report in the repository.
- **When adding the live simulator launch shortcut and soak shortcut for operators:** they are added as new convenience tasks in the repository task runner alongside the written runbook (which touches a protected task file and requires your final commit confirmation before merging) rather than placed only in standalone shell scripts.

## Why

`bbops` has an embedded 3-vehicle E2E harness (`internal/e2eharness/harness.go`), but lacks a standalone `1..=25` vehicle `0xB1` MAVLink v2 swarm generator, a live `1 Hz -> 5 Hz` SKG soak harness measuring Lane 1 throughput (`#12` measurement request: Lane 1 msg/s per vehicle and total, read-loop CPU, kernel UDP drops, and WS #1 bytes/s), and a repeatable runbook connecting `bbops` to live `boxbotix/bbstack` SITL (`bbsim` + `bbnav`).

## What Changes

- Add `internal/mocksitl` and `cmd/bbops-mock-sitl` implementing a deterministic pure-Go `1..=25` vehicle `0xB1` MAVLink v2 UDP swarm peer (`Quadcopter`, `Rover`, crabbing `SurfaceBoat`) covering `#0`, `#1`, `#31`, `#32`, `#33`, `#253`, `#84` (`300 ms` deadman), and `#76` / `#77` (`ARM_DISARM`, `NAV_LOITER_UNLIM`, f32-exact `0xB1` `DO_SET_MODE`, `MAV_CMD_USER_1` blackout / CRSF override / cross-current).
- Add `SetSKGHz(float64) error` (`[1, 5]` Hz live ticker reset) and non-blocking `Stats()` ingest counters to `internal/mavlink.Component` for live `1 Hz -> 5 Hz` soak dialing and Lane 1 profiling without adding HTTP endpoints.
- Add deterministic `go test -race` integration + swarm soak tests (`internal/host/`), record `>= 65 s` 20-vehicle soak metrics in `docs/perf/`, and publish `docs/BBSTACK_SITL.md` + additive `demo:sitl` / `soak` tasks in `Taskfile.yml`.

Out of scope: Changing Lane 1 coalescing/wire schema (measurements in `docs/perf/` inform any follow-up), refactoring `internal/e2eharness`, or adding Rust/`bbstack` builds to `bbops` CI.

## Capabilities

### Modified Capabilities
- `mavlink-ingest`: adds runtime `1–5 Hz` SKG rate dialing (`SetSKGHz`) and read-only Lane 1 / read-loop ingest counters (`Stats()`).
- `host-runtime`: adds the standalone `1..=25` vehicle `0xB1` synthetic swarm generator (`internal/mocksitl`, `cmd/bbops-mock-sitl`) and SKG/WebSocket soak qualification contract.

## Impact

- `internal/mocksitl/`, `cmd/bbops-mock-sitl/`, `internal/mavlink/component.go`, `internal/host/` (integration + soak tests), `docs/perf/`, `docs/BBSTACK_SITL.md`, `Taskfile.yml` (gate file: additive `demo:sitl`, `demo:mock-sitl`, `soak` tasks only), `openspec/specs/{mavlink-ingest,host-runtime}/spec.md`.
