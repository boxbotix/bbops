# Confirm accepted Arm and repeated discrete commands across 256-frame sequence wraps

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a sole eligible discrete command with no unresolved earlier command, link reset, or target change receives a receipt whose wrapping packet counter matches an earlier settled result on the same continuous link, confirm or reject it when verified cryptographic replay rejection accepted the signed receipt or when direct local loopback order advanced past send with no packet gap since send and no unconfirmed pending gap, while keeping duplicate accounting for unmatched or otherwise ambiguous receipts and unauthenticated network links unchanged.
- When a companion failsafe heartbeat arrives while an eligible emergency disarm command is reserved or in flight, keep the disarm command active instead of preempting it while preserving existing early-receipt ordering, teleop revocation, link-loss preemption, manual radio override preemption, and preemption of all other operator commands.

Track: design (modifies `#76 -> #77` sequence-wrap ACK attribution and emergency `P4` `Disarm` preemption in `internal/control/service.go` and `#77` gap counting in `internal/mavlink/tracker.go`, updating `openspec/specs/uxs-control/spec.md`).
Issue: #178
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:c901b92360b4

## Why

`internal/control.Service` permanently sets `seenAckResultMaskBySeq[key][seq]` on every `#77 COMMAND_ACK` for the life of a link epoch (`internal/control/service.go:4709-4726,4798`). Once `>= 256` vehicle frames pass (`~3.12 s` at `82 fps`), any subsequent command sharing `(sysid, cmdID, peer)` — such as an `Arm` after `Disarm` or a SITL fault toggle on `MAV_CMD_USER_1 (31010)` — whose genuine `#77` lands on a previously used `uint8` `seq` slot is marked `wrapAmbiguous` and settles permanently as `commit_unknown` even on replay-protected signed links and gap-free local OS loopback, growing toward `100%` false `commit_unknown` as the 256 slots fill. In addition, `OnTransitionEvent` and `epochRevoked` preempt `ActionDisarm` on non-`link_lost` `AuthorityMCUFailsafe` (`P4`) edges (`service.go:4144,5175`) even though emergency `P4` `Disarm` is explicitly allowed (`service.go:2977`). Browser journeys masked both defects with `/^(confirmed|commit_unknown)$/` and `/^(confirmed|commit_unknown|preempted)$/` (`ui/e2e/operator-journeys.spec.ts:148,2010`, `ui/e2e/mavlink-signing.spec.ts:205`).

## What changes

- Count sequence gaps on `#77 COMMAND_ACK` frames in `internal/mavlink/tracker.go` matching `advanceTelemetrySeq`, record dispatch-time `(LinkEpoch, PacketOrder, SeqGapCount, SigningActive)` on `inFlightCommand` (and receipt tracker metadata on `earlyCommandAck`), and clear `wrapAmbiguous` **only** for a sole otherwise-attributable match (`!nonWrapAmbiguous && len(matches) == 1`) on the same continuous link (`issuedLinkEpoch > 0 && ackLinkEpoch == issuedLinkEpoch`) when either verified signed replay rejection accepted the receipt or direct OS loopback advanced the confirmed stream head past dispatch (`ackStreamOrder > issuedPacketOrder && ackPacketOrder == ackStreamOrder`) with zero gaps since dispatch (`ackSeqGapCount == issuedSeqGapCount`, tagged `// shortcut:` to `#170`), leaving `couldBeAccountedDuplicate` and unsigned non-loopback peers unchanged.
- Exempt eligible `ActionDisarm` strictly from non-`link_lost` `AuthorityMCUFailsafe` (`P4`) preemption at reservation and in flight while preserving existing `earlyAcks` processing after `releaseEgress()`, `P1` and `link_lost` preemption, `#84` teleop revocation, and preemption of all other commands.
- Add Go tests for lossless/gapped/pending-gap loopback wraps, signed wraps and signed-ingress replay rejection, preemption-to-unmatched-wrap credit accounting, unsigned non-loopback wraps, and both `P4` `Disarm` arrival orders plus `P1`/`link_lost` with `ateam mutate` `detection`, update `openspec/specs/uxs-control/spec.md`, and assert `"confirmed"` only across `ui/e2e/operator-journeys.spec.ts` and `ui/e2e/mavlink-signing.spec.ts` (keeping the intentional dropped-ACK `commit_unknown` check).

## Capabilities and impact

Modifies `openspec/specs/uxs-control/spec.md`, `internal/mavlink/tracker.go`, `internal/control/service.go`, `internal/control/control_test.go`, `ui/e2e/operator-journeys.spec.ts`, and `ui/e2e/mavlink-signing.spec.ts`; touches zero gate files and adds zero Go or npm dependencies.
