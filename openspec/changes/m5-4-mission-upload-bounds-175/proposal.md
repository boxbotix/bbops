# Bound exact JSON integer tokens and pre-decode mission upload item count

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a local client submits a mission upload or control command containing oversized numeric tokens or more waypoints than a vehicle mission slot can hold, reject out-of-bounds number tokens before arbitrary-precision parsing and reject over-capacity waypoint arrays before decoding individual waypoint objects, so malformed or oversized control payloads fail immediately without stalling live telemetry, vehicle heartbeats, or operator safety timers.

Track: quick (adds unexported JSON number token length/exponent pre-checks and per-occurrence pre-decode `items` count enforcement inside `internal/control` and updates one existing requirement in `openspec/specs/uxs-control/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #175
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:2a91b44901d6

## Why

`POST /control/mission/upload` (`internal/control/mission.go:2249-2265`) currently decodes the entire `items` slice into `[]MissionWaypoint` before `validateMissionWaypoints` (`internal/control/mission.go:403-408`) enforces `MaxMissionWaypoints = 128`, and `MissionWaypoint.UnmarshalJSON` (`internal/control/mission.go:135,151,165`) passes raw client number tokens for `seq`, `lat_e7`, and `lon_e7` unconditionally into `parseExactJSONInt64Token` (`internal/control/mission.go:181-191`, `new(big.Rat).SetString(s)`). `parseExactJSONUint32Token` (`internal/control/http.go:106-112`, called by `internal/control/service.go:1744,1787`) has the same unbounded `big.Rat.SetString` cost per token. Inside the `64 KiB` upload body cap, large-exponent numeric tokens cause tens of seconds of CPU work in the host process that also drives the `< 250 ms` `#84` teleop deadman and `1 Hz` GCS `#0 HEARTBEAT` loops before returning `400`.

## What changes

- In `parseExactJSONInt64Token` (`internal/control/mission.go:181-191`) and `parseExactJSONUint32Token` (`internal/control/http.go:106-112`), for already validated JSON number tokens, check byte length first, then bound the signed decimal exponent after `e`/`E` before `Rat.SetString` (`int64`: `32` bytes and `±19`; `uint32`: `24` bytes and `±10`), retaining exact integer and caller range checks (`1.0`, `-0`, `1e0`, `0.1e1`, `10e-1`, `3.5e2`).
- In `ServeMissionUpload` (`internal/control/mission.go:2249-2265`, `internal/control/http.go:242-274`), check each supplied `items` array against `MaxMissionWaypoints` before decoding its waypoints via an unexported slice type with `UnmarshalJSON`, returning `400 mission_no_space` (`MAV_MISSION_NO_SPACE`) on excess and preserving strict waypoint errors even if a later `items` field replaces the array, while keeping `MissionUploadRequest` and direct `UploadMission` / `validateMissionWaypoints` validation intact.
- Add unit and HTTP handler tests in `internal/control/mission_test.go` and `internal/control/control_test.go` covering exact target-width length/exponent boundaries in both helpers, pre-decode `> 128` item rejection, both repeated-`items`-field cases (`"items":[null]` and `129`-element `"items"` followed by a valid `"items"`) with zero UDP, and `64 KiB`-cap oversized-exponent upload bodies (`> 128` and `<= 128` items) returning `400` in well under `50 ms`, proven with `task mutate` (`ateam mutate` `detection`), and update `openspec/specs/uxs-control/spec.md`.

## Capabilities and impact

Modifies one existing requirement in `openspec/specs/uxs-control/spec.md`; touches `internal/control/{http.go,mission.go,mission_test.go,control_test.go}` with zero new dependencies, zero exported API changes, and zero gate files.
