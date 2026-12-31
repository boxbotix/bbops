# Confirm accepted Arm and repeated discrete commands across 256-frame sequence wraps

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When a discrete operator command receives an acceptance or rejection receipt whose wrapping packet counter matches an earlier already-settled command on the same continuous link, confirm or reject the command directly whenever cryptographic packet signing proves the receipt was emitted after the command was sent or local loopback socket ordering places the receipt after the command with no packet-loss gap or unanswered earlier command, while keeping unauthenticated network links conservative in unknown acceptance.
- When an operator sends an emergency disarm command during a companion failsafe or a vehicle receipt arrives during packet transmission ahead of a state-change heartbeat, apply the already-received receipt in arrival order before releasing the per-vehicle send gate and exempt emergency disarm from companion-failsafe command preemption while keeping link loss and manual radio override preemption intact.

Track: design (modifies `#76 -> #77` sequence-wrap ACK correlation and emergency failsafe disarm preemption in `internal/control/service.go` and updates `openspec/specs/uxs-control/spec.md`).
Issue: #178
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

`internal/control.Service` permanently sets `seenAckResultMaskBySeq[key][seq]` on every `#77 COMMAND_ACK` for the life of a link epoch (`internal/control/service.go:4709-4726,4798`). Once `>= 256` vehicle frames pass (`~3.12 s` at `82 fps`), any subsequent command sharing `(sysid, cmdID, peer)` — such as an `Arm` after `Disarm` or a SITL fault toggle on `MAV_CMD_USER_1 (31010)` — whose genuine `#77` lands on a previously used `uint8` `seq` slot is marked `wrapAmbiguous` and settles permanently as `commit_unknown` even on replay-protected signed links and lossless local OS loopback, growing toward `100%` false `commit_unknown` as the 256 slots fill. In addition, `SubmitCommand` releases `egressGate` before reconciling `earlyAcks` (`service.go:4369-4381`) and `OnTransitionEvent` / `epochRevoked` preempt `ActionDisarm` on `AuthorityMCUFailsafe` edges (`service.go:4144,5175`) even though emergency `P4` `Disarm` is explicitly allowed (`service.go:2977`). Browser journeys masked both defects with `/^(confirmed|commit_unknown)$/` and `/^(confirmed|commit_unknown|preempted)$/` (`ui/e2e/operator-journeys.spec.ts:148,2010`, `ui/e2e/mavlink-signing.spec.ts:205`).

## What changes

- Record dispatch-time `LinkEpoch`, `PacketOrder`, `SigningActive`, and `LastInboundSigTimestamp` on `inFlightCommand` (and arrival metadata on `earlyCommandAck`), and clear `seenSameSeqResultBefore` wrap ambiguity (plus `ackOrderUncertain` on signed links) when `nonWrapAmbiguous` is false and either signed replay watermarks (`LastInboundSigTimestamp > issuedSigTimestamp`) or non-gap (`!ackOrderUncertain`) direct OS loopback stream ordering (`ackStreamOrder > issuedPacketOrder`, tagged with `// shortcut:` to `#170`) exclude a delayed duplicate, preserving `seenSameSeqResultBefore` wrap holds on unsigned non-loopback peers.
- Reconcile `earlyAcks` in memory under `s.mu` before `releaseEgress()` (flushing store writes after `releaseEgress()`) and exempt `ActionDisarm` from `AuthorityMCUFailsafe` (`P4`) preemption while preserving `EventKindLinkLost` and `AuthorityDirectCRSFOverride` (`P1`) preemption.
- Add Go sequence-wrap (`256`/`512`-frame signed, loopback, and unsigned non-loopback) and emergency-`P4` `Disarm` arrival-race tests with `ateam mutate` `detection`, update `openspec/specs/uxs-control/spec.md`, and tighten `ui/e2e/operator-journeys.spec.ts` and `ui/e2e/mavlink-signing.spec.ts` to assert `"confirmed"` only on accepted commands.

## Capabilities and impact

Modifies `openspec/specs/uxs-control/spec.md`, `internal/control/service.go`, `internal/control/control_test.go`, `ui/e2e/operator-journeys.spec.ts`, and `ui/e2e/mavlink-signing.spec.ts`; touches zero gate files and adds zero Go or npm dependencies.
