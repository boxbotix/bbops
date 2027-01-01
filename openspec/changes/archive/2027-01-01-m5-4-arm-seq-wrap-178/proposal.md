# Confirm accepted Arm and repeated discrete commands across 256-frame sequence wraps

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a sole eligible discrete command with no unresolved earlier command, link reset, or target change receives a receipt whose wrapping packet counter matches an earlier settled result on the same continuous link, confirm or reject it when verified cryptographic replay rejection accepted the signed receipt or when direct local loopback order advanced past send with no packet gap since send and no unconfirmed pending gap, while keeping duplicate accounting for unmatched or otherwise ambiguous receipts and unauthenticated network links unchanged.
- When a companion failsafe heartbeat arrives while an eligible emergency disarm command is reserved or in flight, keep the disarm command active instead of preempting it while preserving existing early-receipt ordering, teleop revocation, link-loss preemption, manual radio override preemption, and preemption of all other operator commands.
- When a companion failsafe transition or vehicle reconciliation runs in the control panel while an eligible local simulator emergency disarm command is pending without link loss, keep the panel command status pending until its receipt or timeout instead of announcing inferred preemption while preserving teleop stop, the failsafe latch, manual radio override preemption, link-loss preemption, and preemption of all other pending commands.

Track: design (touches two OpenSpec capabilities — `openspec/specs/uxs-control/spec.md` and `openspec/specs/cop-ui/spec.md` — across `#76 -> #77` sequence-wrap ACK attribution and service/UI emergency `P4` `Disarm` preemption handling).
Issue: #178
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:656e9fe47321

## Why

`internal/control.Service` permanently sets `seenAckResultMaskBySeq[key][seq]` on every `#77 COMMAND_ACK` for the life of a link epoch (`internal/control/service.go:4709-4726,4798`). Once `>= 256` vehicle frames pass (`~3.12 s` at `82 fps`), any subsequent command sharing `(sysid, cmdID, peer)` — such as an `Arm` after `Disarm` or a SITL fault toggle on `MAV_CMD_USER_1 (31010)` — whose genuine `#77` lands on a previously used `uint8` `seq` slot is marked `wrapAmbiguous` and settles permanently as `commit_unknown` even on replay-protected signed links and gap-free local OS loopback. In addition, both `internal/control` (`service.go:4144,5175`) and frontend optimistic preemption inference (`ui/src/lib/control/actuation.svelte.ts:2640-2685`, callers at `2335,3371,3656`) preempt pending `sitl-local` `Disarm` on non-`link_lost` `AuthorityMCUFailsafe` (`P4`) edges even though emergency `P4` `Disarm` is explicitly allowed (`service.go:2977`). Browser journeys masked both defects with regex phase matchers (`ui/e2e/operator-journeys.spec.ts:148,2010`) and by checking `data-phase="confirmed"` before binding the new command or exact `.cmd-action` text in `ui/e2e/mavlink-signing.spec.ts:159-243` (where `"disarm"` contains `"arm"`).

## What changes

- Count sequence gaps on `#77 COMMAND_ACK` frames in `internal/mavlink/tracker.go` matching `advanceTelemetrySeq`, record dispatch-time `(LinkEpoch, PacketOrder, SeqGapCount, SigningActive)` on `inFlightCommand` (and receipt tracker metadata on `earlyCommandAck`), and clear `wrapAmbiguous` **only** for a sole otherwise-attributable match (`!nonWrapAmbiguous && len(matches) == 1`) on the same continuous link (`issuedLinkEpoch > 0 && ackLinkEpoch == issuedLinkEpoch`) when either verified signed replay rejection accepted the receipt or direct OS loopback advanced the confirmed stream head past dispatch (`ackStreamOrder > issuedPacketOrder && ackPacketOrder == ackStreamOrder`) with zero gaps since dispatch (`ackSeqGapCount == issuedSeqGapCount`, tagged `// shortcut:` to `#170`), leaving `couldBeAccountedDuplicate` and unsigned non-loopback peers unchanged.
- Exempt eligible `sitl-local` `Disarm` strictly from non-`link_lost` `AuthorityMCUFailsafe` (`P4`) preemption in both `internal/control/service.go` (at reservation and in flight) and `ui/src/lib/control/actuation.svelte.ts` (`applyPreemptionEdge` across transition, reconcile, and teleop-check callers), preserving `earlyAcks` ordering, teleop disengagement, `preemptByKey` latching, `P1` and `link_lost` precedence, tier-transition preemption, and preemption of all other commands.
- Add Go and Vitest tests (with Go `ateam mutate` and UI mutation `detection`), raise `control_test.go`'s signed-wrap fixture `link_timeout_ms` above its `5.5 s` holdoff jump, update `openspec/specs/uxs-control/spec.md` and `openspec/specs/cop-ui/spec.md`, and assert `"confirmed"` only across `ui/e2e/operator-journeys.spec.ts` and `ui/e2e/mavlink-signing.spec.ts` after binding fresh command ID and exact `.cmd-action` text (keeping the intentional dropped-ACK `commit_unknown` check).

## Capabilities and impact

Modifies `openspec/specs/uxs-control/spec.md`, `openspec/specs/cop-ui/spec.md`, `internal/mavlink/tracker.go`, `internal/control/service.go`, `internal/control/control_test.go`, `ui/src/lib/control/actuation.svelte.ts`, `ui/src/lib/control/actuation.test.ts`, `ui/e2e/operator-journeys.spec.ts`, and `ui/e2e/mavlink-signing.spec.ts`; touches zero gate files and adds zero Go or npm dependencies.
