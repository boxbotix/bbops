# Stop refused signed mission requests from sending frames or re-arming the lockout

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a mission download or read-back check runs on a signed vehicle link while an earlier unanswered count or waypoint request is still within the peer signing clock window, refuse that step immediately before sending any packet on the wire, keep the original lockout deadline unchanged instead of restarting it, and report the remaining wait time in the error message.

Track: quick (fails already-latched signed mission count and item steps before outbound transmission inside `internal/control/mission.go` and updates one existing requirement in `openspec/specs/uxs-control/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #176
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

When a signed `#43 MISSION_REQUEST_LIST` or `#51 MISSION_REQUEST_INT(seq)` step retries, cancels, or times out, `recordUnconsumedExit` (`internal/control/mission.go:1320-1335,1491-1506`) latches `hasUnansweredSignedList` or `hasUnansweredSignedItem[seq]` until the peer's verified inbound signing timestamp exceeds the request's outbound timestamp by `> signedPeerMissionClockBoundTicks` (`500,000` `10 µs` ticks = `5 s`, `internal/control/mission.go:57,298-317`) or an eligible single-send fence clears it (`internal/control/mission.go:1045-1062,1820`). Today `requestAttributableCount` (`internal/control/mission.go:1293-1462`) and `requestAttributableItem` (`internal/control/mission.go:1464-1641`) read that latch at step entry (`1314,1485`) yet still transmit a fresh `#43` or `#51(seq)` (`1353,1525`) before failing at `1442-1445` and `1618-1621`, overwriting `unansweredSignedListOutTs` / `unansweredSignedItemOutTs[seq]` with the new timestamp so repeated retries re-arm the `5 s` lockout indefinitely with no wait hint, while `beginMissionTransfer` (`internal/control/mission.go:889-903`) also emits a `#0 HEARTBEAT` datagram before `DownloadMission` reaches `requestAttributableCount`.

## What changes

- Return `504 mission_commit_unknown` immediately before `sendMissionFrame` in `requestAttributableCount` (`internal/control/mission.go:1308-1357`) and `requestAttributableItem` (`internal/control/mission.go:1479-1531`) whenever `signingActive` and `hasUnansweredSignedList` / `hasUnansweredSignedItem[itemSeq]` remain latched after `expireSignedMissionStateLocked`, leaving `unansweredSignedListOutTs` / `unansweredSignedItemOutTs[itemSeq]` unmodified, removing the unreachable post-send `hadPriorUnansweredSigned` branches (`1442-1445,1618-1621`), and formatting ceiling `(%d ms remaining)` until `LastInboundSigTimestamp - outTs > signedPeerMissionClockBoundTicks`.
- Defer `beginMissionTransfer`'s initial GCS `#0 HEARTBEAT` (`internal/control/mission.go:876-903`) to the operation's first outbound mission frame in `sendMissionFrame` (`internal/control/mission.go:940-989`, restoring `lastGCSHB` in `cleanup` if zero mission frames are sent) so a refused `DownloadMission` attempt sends zero UDP datagrams even after `>= 1 s` idle; keep `DefaultMissionRetryInterval = 300 ms` (`internal/control/mission.go:37`) unchanged (`#176` notes link-tier retry scaling as a separate change if `>= 300 ms` reply latency enters the supported envelope).
- Add real signed UDP (`mocksitl.Swarm`) and unit boundary tests in `internal/control/mission_test.go` covering clear -> retried-`#44` upload -> `+2 s`/`+4 s` refused attempts sending zero UDP datagrams without extending the lockout -> `+6 s` recovery, symmetric latched `#51(seq)` `requestAttributableItem` zero-UDP refusal and non-extension, and remaining-wait ms boundary checks, proven via `task mutate` (`ateam mutate` `detection`), and update `openspec/specs/uxs-control/spec.md`.

## Capabilities and impact

Modifies one existing requirement in `openspec/specs/uxs-control/spec.md`; touches `internal/control/{mission.go,mission_test.go}` only, with zero new dependencies, zero exported API changes, and zero gate files.
