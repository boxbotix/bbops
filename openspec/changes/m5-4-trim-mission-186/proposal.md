# Remove unused mission mechanism and merge duplicated request paths

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- Keep all operator-facing mission upload, download, and clear behavior, validation rules, wire frames, and error responses unchanged while removing unread internal waypoint, reply, and vehicle-gap tracking fields (retaining session sequence-gap counters only if an earlier milestone change has already wired a live command-attribution reader to them) and consolidating duplicated read-back steps, timeout verification branches, acknowledgment error mapping, context normalization, and exact integer token parsing.

Track: quick (removes unread internal fields and consolidates duplicated mission transfer, error-mapping, context, and JSON integer helpers in `internal/control` and `internal/mavlink` while updating one existing scenario in `openspec/specs/uxs-control/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #186
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:66364c6535b8

## Why

- `MissionWaypoint.{hasLat,hasLon}` (`internal/control/mission.go:82,84,149,163`), `MissionReplyFrame.{Seq,SeqGapCount,ObservedAt}` (`internal/mavlink/tracker.go:113,117,124,3014,3018,3025`), and on `origin/main` `vehicleSession.seqGapCount` / `ActuationTarget.SeqGapCount` (`internal/mavlink/tracker.go:205,344,836,844,1002,3315,3491`) have no production reader.
- `requestAttributableCount` (`internal/control/mission.go:1372-1539`) and `requestAttributableItem` (`1541-1715`) duplicate ~170 lines differing only in outbound message, ledger slot, and reply match (mirrored by `checkSignedListLatchLocked` / `checkSignedItemLatchLocked` at `386-402`).
- `UploadMission` (`internal/control/mission.go:2024-2041` vs `2069-2086`) and `ClearMission` (`2227-2241` vs `2266-2280`) duplicate timeout verification branches; `mapMissionAckError` (`732-825`) uses a 94-line `switch`; and `wireItemToWaypoint` (`671-674`, called only at `2166`) re-runs `validateReceivedWireMissionItem` after `runSameSlotDownload` (`1353`).
- `OnMissionReplyFrame`'s empty-`VehicleKey` fallback (`internal/control/mission.go:423-427`) leaves `reply.VehicleKey` empty so `isFreshStepReply` (`1099`) would abort; `beginMissionTransfer` (`904-906,926,975`) and `sendMissionFrame` (`1023,1032,1039`) repeat nil-context checks after entry normalization (`1721,2151,2185`); and `isJSONNumberStart` / `parseExactJSONInt64Token` (`173-194`) repeat `internal/control/http.go:82,93,144-153`.

## What changes

- Remove `MissionWaypoint.{hasLat,hasLon}` and `MissionReplyFrame.{Seq,SeqGapCount,ObservedAt}`, and remove `vehicleSession.seqGapCount` and `ActuationTarget.SeqGapCount` while unread in production (retaining those two fields only if `#178` / PR #192 merges its `internal/control/service.go` `ActuationTarget.SeqGapCount` wrap-gap reader ahead of `#186`).
- Merge `requestAttributableCount` and `requestAttributableItem` (removing both old methods without compatibility wrappers, and merging `checkSignedListLatchLocked` / `checkSignedItemLatchLocked`) into shared `itemSeq`-parameterized read-back helpers (`itemSeq < 0` for `#43 -> #44`, `0..127` for `#51(seq) -> #73(seq)`); collapse duplicated timeout verification branches in `UploadMission` and `ClearMission`; replace `mapMissionAckError`'s `switch` with a table lookup returning fresh `*ControlError` values; make `wireItemToWaypoint` a pure conversion without redundant re-validation; drop `OnMissionReplyFrame`'s dead empty-`VehicleKey` fallback; normalize `nil` `ctx` once at `UploadMission`/`DownloadMission`/`ClearMission` entry and drop internal `ctx == nil` / `ctx != nil` repeats; and move `isJSONNumberStart` and `parseExactJSONInt64Token` into `internal/control/http.go` sharing one bounded `big.Rat` integer parser with `parseExactJSONUint32Token` and reusing `isJSONNumberStart` in `CommandRequest.UnmarshalJSON`.
- Keep existing tests and assertions unchanged except for references to deleted fields (`internal/control/mission_test.go:262`, `internal/mavlink/mavlink_test.go:6079-6094`) and the mechanical migration of the four direct read-back calls in `internal/control/mission_test.go` (`4637` using the count selector and `4719,4742,4781` using item sequence `1`, preserving the zero-send, remaining-wait, latch timestamp, and `4785` recovered item sequence checks) to the shared helper, prove `detection` via `task mutate` (`ateam mutate`) across refactored branches, and update `openspec/specs/uxs-control/spec.md:126,128` to drop the removed internal function names.

## Capabilities and impact

Modifies one existing scenario in `openspec/specs/uxs-control/spec.md`; touches `internal/control/{http.go,mission.go,mission_test.go}` and `internal/mavlink/{tracker.go,mavlink_test.go}` only, with zero behavior changes, zero new dependencies, zero exported API additions, and zero gate files.
