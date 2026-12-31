# Design: m5-4-arm-seq-wrap-178

## Context

- **Sequence-wrap `wrapAmbiguous` latch & `#77` gap counting (`internal/control/service.go:441-580,602-631,725,4527-4582,4709-4935`, `internal/mavlink/component.go:655-675,714-730`, `internal/mavlink/tracker.go:199-206,819-842,887-925,1001,1321-1333,1523-1565,2458-2485,3385-3392`, `internal/mavcodec/frame.go:316-341`):** MIT `common.xml` `#76`/`#77` carry no correlation nonce. `Tracker.evaluateCommandAckSeq` suppresses `< 256`-frame duplicates (`candPos - prevSlot.packetOrder < 256`), advances `sess.seqStreamPos` (`target.PacketOrder`) only when `advanceHead` is true (`delta in 1..64`), and stages `delta in 65..128` jumps on `sess.hasPendingGap` (`setGap = true`, `advanceHead = false`, leaving `PacketOrder < LastAckOrder`, with `LastAckUncertain = true` only if `prevSlot.ack == msg`). `recordAcceptedPacket` (`tracker.go:1001`) skips `advanceTelemetrySeq` for `MsgIDCommandAck`, so `applyCommandAck` (`tracker.go:2458-2485`) does not yet increment `sess.seqGapCount` (`target.SeqGapCount`) when a `#77` frame itself skips `1..63` sequence numbers (`candPos > prevStreamPos + 1`) or opens a new pending gap. In `processDedupedCommandAck` (`service.go:4709-4726,4798`), `seenAckResultMaskBySeq[key][seq]` stays set across the link epoch, forcing `wrapAmbiguous = true` (`PhaseCommitUnknown`) on any `>= 256`-frame wrapped `#77` matching an earlier result for `key` — even after verified signed replay rejection (`component.go:721`) or gap-free OS loopback delivery.
- **Transport boundary & PR #58 duplicate-wrap fixtures (`internal/control/mission.go:788-795`, `internal/mocksitl/mission.go:53-65`, `internal/mocksitl/swarm.go:2405`, `docs/BBSTACK_SITL.md:249`, `internal/control/control_test.go:4671,5289,6310,6763,8673`):** Signed ingress (`Component.readLoop` + `CheckInboundReplay`) rejects any previously accepted signed packet per `(link_id, sysid, compid)` stream before `Tracker` runs, while direct OS loopback (`127.0.0.1` / `::1`, `#167` `OPEN-Q-1 Option A` / `#170`) provides non-duplicating `< 256`-packet FIFO delivery when no gap occurred. Five PR #58 network-duplicate wrap tests in `control_test.go` currently use `127.0.0.1` fixture addresses to simulate duplicating unsigned network links.
- **Emergency `P4` `Disarm` preemption (`internal/control/service.go:2968-2996,4144-4146,4366-4381,5011-5016,5174-5219`, `internal/mocksitl/swarm.go:2103-2117`, `ui/e2e/operator-journeys.spec.ts:148,162,1304,1327,1676,1775,1830,1884,1958,1967,2010`, `ui/e2e/mavlink-signing.spec.ts:203-209`):** `validateCommandTargetAt` (`service.go:2977-2995`) permits eligible `ActionDisarm` under `AuthorityMCUFailsafe` (`P4`) while blocking it under `AuthorityDirectCRSFOverride` (`P1`), whereas `epochRevoked` (`service.go:4144`) and `OnTransitionEvent` (`service.go:5175`) still preempt `ActionDisarm` on non-`link_lost` `P4` heartbeat edges (including the `Armed=false, Authority=mcu-failsafe` heartbeat `mocksitl` sends right after `#77(ACCEPTED)`).

## Goals / Non-Goals

- **Goals:** Reproduce the `>= 256`-frame wrapped `Arm` false-`commit_unknown` and `P4` `Disarm` false-`preempted` bugs in Go tests; clear `wrapAmbiguous` strictly for a sole otherwise-attributable command on the same continuous link under verified signed replay rejection or gap-free direct-loopback forward stream advancement; exempt eligible `ActionDisarm` solely from non-`link_lost` `P4` preemption; and assert `"confirmed"` only across browser journeys (retaining the intentional dropped-ACK `commit_unknown` check).
- **Non-Goals:** Changing `couldBeAccountedDuplicate` for unmatched or otherwise-ambiguous receipts, reordering `earlyAcks` ahead of `releaseEgress()`, adding timestamp comparisons against `LastInboundSigTimestamp`, or touching gate files.

## Decisions

### Decision 1: Clear `wrapAmbiguous` Solely for One Eligible Match on the Same Continuous Link Under Signed Replay Rejection or Gap-Free Direct Loopback (`internal/mavlink/tracker.go`, `internal/control/service.go`)

- **Option 1A (Limit the exception to `wrapAmbiguous` when `!nonWrapAmbiguous && len(matches) == 1`, using verified signed replay rejection or gap-free confirmed-head forward loopback order, and leave `couldBeAccountedDuplicate` unchanged — Recommended):**
  - In `Tracker.applyCommandAck` (`tracker.go:2458-2480`), increment `sess.seqGapCount` when `!wasLost && hadSeqStream` and either `(advanceHead && candPos > prevStreamPos+1)` or `(setGap && !hadPendingGap)`, matching `advanceTelemetrySeq` (`tracker.go:827-837`).
  - Record dispatch-time `(issuedFromTracker, issuedLinkEpoch, issuedPacketOrder, issuedSeqGapCount, issuedSigningActive)` on `inFlightCommand` when entering `dispatchSending`, and snapshot receipt `(fromTracker, linkEpoch, packetOrder, ackOrder, seqGapCount, signingActive)` in `handleCommandAck` / `earlyCommandAck`.
  - Leave `couldBeAccountedDuplicate` completely unchanged (preserving detached-debt `wrapAckCredit` reservation on `len(matches) == 0` unmatched receipts and all `nonWrapAmbiguous` cases). Clear `wrapAmbiguous` **only** when `!nonWrapAmbiguous && len(matches) == 1` and `cmd.issuedFromTracker && ackFromTracker && cmd.issuedLinkEpoch > 0 && ackLinkEpoch == cmd.issuedLinkEpoch` (same continuous link, no zero-epoch wildcard) under either:
    1. **Verified signed link (`signingActive && cmd.issuedSigningActive`):** rely on `Component.ingestDecodedFrame`'s verified HMAC-SHA256 + `signing.CheckInboundReplay` rejection to exclude any previously accepted signed packet on that continuous link (no second comparison against session-maximum `LastInboundSigTimestamp`), retaining all prior-command, reset, and continuity fences in `nonWrapAmbiguous`; OR
    2. **Gap-free direct OS loopback (`!signingActive && !cmd.issuedSigningActive && ackPeer.Addr().IsLoopback()`):** require `!ackOrderUncertain`, forward order (`cmd.issuedPacketOrder > 0 && ackOrder > cmd.issuedPacketOrder`), confirmed stream-head advancement excluding pending gaps (`ackPacketOrder == ackOrder`), and zero sequence gaps since dispatch (`ackSeqGapCount == cmd.issuedSeqGapCount`), tagged `// shortcut:` to `#170`.
  - Keep `wrapAmbiguous` (`PhaseCommitUnknown`) on unsigned non-loopback peers (moving the 5 PR #58 network-duplicate wrap unit tests to allowed `192.0.2.x` peers) and on any loopback gap or pending gap.
  - *Cost & Blast Radius:* ~5 lines in `tracker.go` + ~45 lines in `service.go` + Go/E2E tests and `uxs-control` spec delta. *Forecloses:* Confirming wrapped loopback ACKs across any post-dispatch sequence gap or unconfirmed pending gap, or altering idle duplicate-debt accounting.
- **Option 1B (Rely only on `!ackOrderUncertain`, compare `LastInboundSigTimestamp`, or clear `couldBeAccountedDuplicate` on idle receipts):**
  - *Cost & Blast Radius:* Comparable line count, **but falsely confirms loopback wraps across `1..63` post-dispatch drops or changed-slot `65..128` pending gaps, overclaims session-max timestamp causality, and consumes preempted detached debt without `wrapAckCredit`**. *Forecloses:* Sound gap and detached-debt invariants.
- **Option 1C (Clear `wrapAmbiguous` on signed links only):**
  - *Cost & Blast Radius:* ~20 lines, **but leaves unsigned `127.0.0.1` SITL (`bbnav sitl @ c3227154` and `operator-journeys.spec.ts`) failing `#178` with false `commit_unknown`**. *Forecloses:* `"confirmed"`-only journeys before M6 `#170`.
- **Adopter Seam:** Signed links and gap-free direct-loopback SITL settle repeated commands to `confirmed`/`rejected` across arbitrary `256`-frame wraps without API or config changes; any loopback gap, pending gap, unresolved prior command, or unsigned non-loopback wrap stays conservative in `commit_unknown`.

### Decision 2: Exempt Eligible `ActionDisarm` Strictly from Non-`link_lost` `AuthorityMCUFailsafe` (`P4`) Preemption (`internal/control/service.go`)

- **Option 2A (Exempt eligible `ActionDisarm` at reservation and in flight from non-`link_lost` `P4` preemption while keeping `earlyAcks` ordering and all other preemption unchanged — Recommended):**
  - In `OnTransitionEvent` (`service.go:5175`), skip preempting `cmd` when `ev.Kind != mavlink.EventKindLinkLost && ev.Authority == uxsvocab.AuthorityMCUFailsafe && cmd.action == ActionDisarm && (!targetForObsOK || isApplicableCommandLinkTier(cmd, targetForObs))` (covering both `dispatchReserved` and `dispatchSent`), and in `SubmitCommand` (`service.go:4144`), do not set `epochRevoked` for `actionSlug == ActionDisarm` when `inflight.abortedNote == ""` and `targetErr == nil`.
  - Keep `earlyAcks` processing after `releaseEgress()` (`service.go:4369-4381`) unchanged, and preserve `AuthorityDirectCRSFOverride` (`P1`) and `EventKindLinkLost` preemption (including on `ActionDisarm`), `#84` teleop revocation, and `P4` preemption of all non-`Disarm` commands.
  - *Cost & Blast Radius:* ~12 lines in `service.go` + Go arrival-order/preemption tests and tightening `operator-journeys.spec.ts:148,162,2010`. *Forecloses:* Preempting an eligible emergency `P4` `Disarm` on `mcu-failsafe` heartbeats in either `#0`/`#77` arrival order.
- **Option 2B (Also move `earlyAcks` ahead of `releaseEgress()`):**
  - *Cost & Blast Radius:* +20 lines, **changing `earlyAcks` vs queued `P1` and `link_lost` precedence for unrelated commands without `#178` need**. *Forecloses:* Existing `P1`/`link_lost` gate precedence.
- **Adopter Seam:** Eligible emergency `Disarm` under `P4` settles via `#77` (`confirmed`/`rejected`) or timeout (`commit_unknown`) regardless of `#0`/`#77` order, while `P1`, `link_lost`, teleop revocation, and other commands behave identically to `main`.

## Risks / Trade-offs

- **Gap-sensitive loopback wrap hold (`#170`):** Any dropped packet or pending gap between dispatch and a wrapped loopback `#77` retains `commit_unknown`; lossless OS loopback and replay-verified signed links confirm deterministically.

## Migration Plan

1. Obtain approval at `Hold: OPEN-Q proposal awaits owner approval` on the revised `proposal.md`, `design.md`, and `specs/uxs-control/spec.md`.
2. Implement Decisions 1 and 2, add all required Go tests and `ateam mutate` `detection` checks, tighten Playwright journeys to `"confirmed"`, pass `task verify`, and archive after cross-provider `APPROVE`.

## Open Questions

None — touches zero gate files.
