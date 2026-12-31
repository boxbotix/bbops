# Expire stale mission progress and reset last-reached on re-runs

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a live vehicle stops sending periodic mission progress updates for three seconds while other vehicle traffic continues, clear its reported mission state, active waypoint, and waypoint total back to unmeasured instead of continuing to show old progress as current.
- When a mission leaves completion into a paused or active re-run or rewinds its target waypoint at or before the last-reached waypoint, clear the last-reached waypoint immediately, and ignore any waypoint-reached update whose index falls outside the vehicle's currently reported mission count.

Track: quick (updates unexported per-session `#42`/`#46` tracking inside `internal/mavlink/tracker.go` and one existing scenario in `openspec/specs/mavlink-ingest/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #177
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

- `applyMissionCurrent` (`internal/mavlink/tracker.go:2718-2746`) records no `#42` arrival timestamp when `(state, seq, total)` is unchanged, and nothing lowers `HasMission` when `#42` stops while heartbeats or telemetry continue. Because `mocksitl` (matching `bbstack`) emits periodic `1 Hz` `#42` (`internal/mocksitl/mission.go:30-31`) only on `sitl-local` and `direct-bench` (`internal/mocksitl/swarm.go:750-755`), a vehicle that drops to a mesh tier mid-run keeps projecting stale `active` / `seq` / `total` triples at `Confidence = 1.0`.
- `uxs.mission.reachedseq` (`internal/mavlink/tracker.go:2703-2705`, `openspec/specs/mavlink-ingest/spec.md:87`) resets only on `no-mission`, `not-started`, and `complete -> active`. Across `complete -> mission-set-current(reset) -> paused -> mission-continue` or `paused -> mission-start`, `reachedseq` retains the prior run's waypoint until the first new `#46`.
- `applyMissionItemReached` (`internal/mavlink/tracker.go:2771-2800`) accepts `#46` without checking `0..total-1` or `no-mission` (`total = 65535`).

## What changes

- Track monotonic `#42` liveness (`lastMissionCurrentAt`) on every accepted `#42` (changed or unchanged, preserving zero Lane 1/3 events, zero SKG revision increments, and unchanged `MissionObservedUnixNs` on steady-state `1 Hz` `#42`), and lower `HasMission = false` (`"unknown"`, `0`, `0` at `Confidence = 0.0` with monotonic `MissionObservedUnixNs` and `sess.rev++`, no synthetic Lane 3 event) after `missionCurrentTimeout = 3 * time.Second` (`3x` the `1 Hz` `#42` cadence, independent of configurable `link_timeout_ms`) on live `EvaluateSilence` sweeps (`internal/mavlink/tracker.go:3183-3193`) and accepted non-`#42` frames (`internal/mavlink/tracker.go:1801-2588,2771-2923`), while preserving frozen last-known `VehicleSnapshot` across total `link_lost` silence.
- In `applyMissionCurrent` (`internal/mavlink/tracker.go:2703-2716`), also reset `HasMissionReached = false` (`reachedseq = -1` with monotonic `MissionReachedObservedUnixNs`) on `unknown`, `complete -> non-complete` (`paused` or `active`), `#42.seq < reachedseq`, and non-`complete` `#42` tuple changes where `#42.seq <= reachedseq` (covering `1`- and `2`-waypoint re-runs where `reachedseq == 0` while preserving `paused <-> active` and reordered identical `#42` frames).
- In `applyMissionItemReached` (`internal/mavlink/tracker.go:2771-2821`), when `HasMission` is live, ignore `#46` cleanly (`IngestOutcome{}`) whenever `MissionState == "no-mission"`, `MissionTotal <= 0`, `MissionTotal == 65535`, or `int(msg.Seq) >= MissionTotal`, while keeping `#46` accepted when `!HasMission`.
- Add deterministic `Tracker` boundary, `ReplaceBySource` / reference-model history, and live `mocksitl.Swarm` UDP run tests in `internal/mavlink/mavlink_test.go`, prove `detection` with `task mutate` (`ateam mutate`), and update `openspec/specs/mavlink-ingest/spec.md`.

## Capabilities and impact

Modifies one existing scenario in `openspec/specs/mavlink-ingest/spec.md`; touches `internal/mavlink/{tracker.go,mavlink_test.go}` only, with zero new dependencies, zero exported API changes, and zero gate files.
