## Context

- `cmd/bbops/main.go:32-58` parses flags with `flag.NewFlagSet("bbops", ...)` and rejects any positional argument (`fs.NArg() > 0` returns exit code `2`), enforced by `openspec/specs/host-runtime/spec.md:7,17-19` and `cmd/bbops/main_test.go:43-91`.
- `internal/e2eharness/harness.go:299-326,468-532,778-1175` implements a fixed 3-vehicle (`sysid` 1..3) `0xB1` simulator coupled to `StartStack` (`internal/e2eharness/harness.go:347-582`) and Playwright E2E IPC (`internal/e2eharness/cmd/e2eharness/main.go:34-126`).
- `internal/mavlink/config.go:28-33,99-105,223-228` validates `skg_hz` in `[1.0, 5.0]` (`configs/bbops.json:61` defaults to `1`), but `internal/mavlink/component.go:423-434` (`tickLoop`) uses a fixed `time.NewTicker(c.settings.skgInterval)` with no runtime adjustment.
- `internal/mavlink/tracker.go:1847,1912,1997,2194-2212` emits a full fused `TelemetryFrame` on every accepted `#31`, `#32`, and `#33` packet, serialized and published on Core NATS by `readLoop` -> `ingestDecodedFrame` -> `publishCoreJSON` (`internal/mavlink/component.go:353-405,457-466`) with no per-`sysid` Lane 1 counter or read-loop timing telemetry.
- `configs/bbops.json:260,291` sets `ping_interval: "30s"` on `telemetry-websocket` and `graph-websocket`; `internal/host/runtime_integration_test.go:882-1015` shows the `ENTITY_STATES` / `PREDICATE_INDEX` revision and `/metrics` check pattern, and `internal/host/control_integration_test.go:24-160` shows same-origin `/control/command` + `/control/teleop` loopback testing.
- `Taskfile.yml:18,25,42-46,99-117` runs `gofmt` over `./cmd ./internal ./configs` and `go test -race -count=1 ./...` in `task verify` (`.github/workflows/ci.yml:29,65`, `timeout-minutes: 20`); `Taskfile.yml` is a gate file per `.agents/protocol.md:59-65`.

## Goals / Non-Goals

**Goals:**
- Ship a deterministic pure-Go `1..=25` vehicle `0xB1` MAVLink v2 UDP swarm generator (`internal/mocksitl` + `cmd/bbops-mock-sitl`) usable in CI, `go test -race`, and local demos without Rust.
- Enable live `1 Hz -> 5 Hz` SKG rate dialing (`SetSKGHz`) and non-blocking ingest measurement (`Stats()`) on `internal/mavlink.Component`.
- Qualify 20 vehicles × 20 Hz kinematics (`1 Hz -> 5 Hz` SKG dial, `> 65 s` passive WS soak) and record `docs/perf/` metrics covering `ENTITY_STATES` compaction, zero steady-state `PREDICATE_INDEX` rewrites, zero WS `1006` drops, Lane 1 msg/s (per vehicle and total), read-loop CPU, kernel + end-to-end UDP drops, and WS #1 bytes/s.
- Document side-by-side `boxbotix/bbstack` (`bbsim` + `bbnav --mavlink-udp 127.0.0.1:14550`) and mock-SITL demos in `docs/BBSTACK_SITL.md` and `Taskfile.yml`.

**Non-Goals:**
- Changing Lane 1 coalescing or frame encoding before reviewing the soak measurements.
- Refactoring `internal/e2eharness` or adding unauthenticated HTTP admin endpoints for `skg_hz`.
- Running Rust `bbstack` builds inside `bbops` CI.

## Decisions

### Decision 1: Standalone `internal/mocksitl` + `cmd/bbops-mock-sitl` binary (leaving `cmd/bbops` and `e2eharness` untouched)
- **Option A (Recommended):** Build `internal/mocksitl` as a clean-room `1..=25` vehicle library and wrap it in a separate `cmd/bbops-mock-sitl` CLI binary; keep `cmd/bbops/main.go:55-58` rejecting positional args and leave `internal/e2eharness` intact.
  - *Cost:* ~400 LOC across `internal/mocksitl` and `cmd/bbops-mock-sitl`; zero edits to `cmd/bbops` or `internal/e2eharness`.
  - *Blast radius:* Isolated to new packages and tests; zero risk to production CLI contract or existing 8 Playwright E2E tests.
  - *Forecloses:* Running `bbops mock-sitl` as a subcommand of `./bin/bbops` without building `cmd/bbops-mock-sitl`.
- **Option B:** Add a `mock-sitl` subcommand to `cmd/bbops/main.go` and refactor `internal/e2eharness/harness.go` onto `internal/mocksitl`.
  - *Cost:* Modifies `cmd/bbops/main.go`, `cmd/bbops/main_test.go`, `host-runtime` CLI spec, and 1,259-LOC `internal/e2eharness/harness.go`.
  - *Blast radius:* Production GCS binary CLI contract and all 8 Playwright E2E harness codepaths.
  - *Forecloses:* Keeping `cmd/bbops` strictly a single-purpose GCS binary free of synthetic generator code.

### Decision 2: In-process `Component.SetSKGHz` + atomic `Stats()` counters (zero new HTTP surface)
- **Option A (Recommended):** Add `SetSKGHz(hz float64) error` (validating `[1.0, 5.0]` and resetting `tickLoop`'s ticker via a buffered channel without restarting UDP/sessions) and atomic read-only `Stats()` counters (accepted datagrams, total + per-`sysid` Lane 1 frames, cumulative `readLoop` decode/ingest/publish nanoseconds) on `internal/mavlink.Component`.
  - *Cost:* ~50 LOC in `internal/mavlink/component.go`; negligible atomic increment overhead per packet.
  - *Blast radius:* `internal/mavlink/component.go` only; existing callers and default `skg_hz: 1` unchanged.
  - *Forecloses:* Dialing `skg_hz` over HTTP from a browser/CLI without restarting `bbops`.
- **Option B:** Expose an HTTP endpoint (`POST /admin/skg-hz`) or split soak runs across separate config restarts (`skg_hz: 1` then `5`).
  - *Cost:* Either adds an unrequested HTTP mutation trust boundary (`internal/host/ui.go`) or loses continuous zero-reconnect `1 -> 5 Hz` soak verification.
  - *Blast radius:* `internal/host/ui.go` security surface or incomplete soak coverage.
  - *Forecloses:* Minimal HTTP surface (endpoint) or continuous live transition proof (restart).

### Decision 3: Fast deterministic `go test -race` gate + opt-in `>= 65 s` soak qualification
- **Option A (Recommended):** Run the full `mock-sitl <-> bbops` E2E loopback test plus a short (`~5 s`) 20-vehicle compaction / `PREDICATE_INDEX` / `1 -> 5 Hz` / passive-WS test in default `go test -race ./...`; run the full `>= 65 s` soak (crossing `> 2x` `30 s` `ping_interval`) via `BBOPS_SOAK_DURATION=65s` / `task soak` and check in the measured `docs/perf/` report.
  - *Cost:* Default `task test` adds ~6–10 s under `-race`; full `65 s+` qualification is reproducible on demand via `task soak`.
  - *Blast radius:* `internal/host/` soak test, `Taskfile.yml`, `docs/perf/`.
  - *Forecloses:* Running a `65 s` wall-clock soak on every future PR's `task verify`.
- **Option B:** Run the `65 s` soak unconditionally in `go test -race ./...`.
  - *Cost:* Adds `>= 65 s` wall-clock and sustained `-race` CPU load to every local `task test` and CI run.
  - *Blast radius:* Every PR verification and `ateam mutate` iteration touching `internal/host`.
  - *Forecloses:* Fast local TDD and mutation feedback loops.

### Decision 4: Additive `Taskfile.yml` tasks (`demo:sitl`, `demo:mock-sitl`, `soak`) vs. standalone scripts
- **Option A (Recommended):** Add `demo:sitl`, `demo:mock-sitl`, and `soak` to `Taskfile.yml` without modifying any existing verification task (`fmt:check`, `lint`, `test`, `test:e2e`, `spec:check`, `test:spec`, `doctor`, `merge:check`, `verify`), paired with `docs/BBSTACK_SITL.md`.
  - *Cost:* ~25 lines in `Taskfile.yml`; triggers `.agents/protocol.md:59-65` gate-file owner confirmation on the final head SHA before merge.
  - *Blast radius:* Additive tasks in `Taskfile.yml` + `docs/BBSTACK_SITL.md`; zero changes to CI `Required` gates.
  - *Forecloses:* Auto-merging without explicit owner gate-file SHA confirmation.
- **Option B:** Keep `Taskfile.yml` untouched and place launch scripts under `scripts/demo-sitl.sh` + `docs/BBSTACK_SITL.md`.
  - *Cost:* Zero gate-file diff.
  - *Blast radius:* `scripts/` and `docs/` only.
  - *Forecloses:* Providing `task demo:sitl` as named in `#12`.

**Adopter seam:** Existing `cmd/bbops` callers, `configs/bbops.json`, `internal/e2eharness`, and `task verify` gates keep identical behavior if callers do nothing. Operators or test authors adopting the swarm generator run `go run ./cmd/bbops-mock-sitl -vehicles 20 -target 127.0.0.1:14550` (or `task demo:mock-sitl` / `task demo:sitl`), and soak harnesses call `rt.MAVLinkIngest().SetSKGHz(5)` and `rt.MAVLinkIngest().Stats()`.

## Risks / Trade-offs

- **Loopback UDP buffer drops under `-race`:** At 20 vehicles × 20 Hz × 3 kinematic packets (`#31/#32/#33`) = `1,200` kinematic packets/s (+ `#0`/`#1`), kernel `SO_RCVBUF` limits on macOS/Linux can drop bursts if a single test pauses; reporting both OS UDP buffer drop counters (`/proc/net/snmp` on Linux, `netstat -s -p udp` on macOS) and exact loopback `sent - received` deltas exposes any drop honestly rather than masking it.
- **Gate-file merge discipline (`Taskfile.yml`):** Under Decision 4 Option A, touching `Taskfile.yml` requires owner approval on this proposal (no judge override) and owner confirmation on the final live head SHA at merge time (`.agents/protocol.md:65`).

## Migration Plan

1. Obtain owner `Approved-by:` digest on `proposal.md` + `design.md` (`task spec:queue`) and clear `Hold: OPEN-Q` in `tasks.md`.
2. Implement `internal/mocksitl` + `cmd/bbops-mock-sitl`, `mavlink.Component.SetSKGHz`/`Stats()`, deterministic integration + soak tests, `docs/perf/` 65 s soak report, `docs/BBSTACK_SITL.md`, and `Taskfile.yml` tasks; run `ateam mutate` and `task verify`.
3. After cross-provider `Verdict: APPROVE`, archive `openspec/changes/m3-2-mock-sitl-soak/` in one docs-only commit, obtain owner gate-file SHA confirmation (if `Taskfile.yml` is touched), and squash-merge pinned to that SHA.

## Open Questions

- **Q1 [Owner Ruling Required]:** Approve Decisions 1–3 Option A (`cmd/bbops-mock-sitl` + `internal/mocksitl` without altering `cmd/bbops`/`e2eharness`; in-process `SetSKGHz` + atomic `Stats()` with no HTTP endpoint; fast 5 s CI soak + `task soak` / `BBOPS_SOAK_DURATION=65s` full qualification)? **Recommended:** Yes — approve Option A for Decisions 1–3.
- **Q2 [Owner Ruling Required]:** Approve Decision 4 Option A (add `demo:sitl`, `demo:mock-sitl`, and `soak` to `Taskfile.yml`, triggering gate-file owner SHA confirmation at merge), or prefer Option B (`scripts/demo-sitl.sh` with zero `Taskfile.yml` changes)? **Recommended:** Option A (`Taskfile.yml` additive tasks matching `#12`'s `task demo:sitl` scope).
