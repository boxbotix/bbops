# Proposal: pr58-control-simplification
Approved-by: coby (2026-11-28) sha256:c623e9ccaa20
Author: codex (drafted); gemini (reconciled onto PR #58 head 6cddcdf)

## Track
`design` — narrows persistence support, separates command acceptance from telemetry observation, and preserves stored history on PR #58; affects uxs-control and cop-ui.

## Why
PR #58 repeatedly fixes individual ambiguity histories without one explicit boundary between command acceptance and observed vehicle state, while review `#issuecomment-7239245010` at `6cddcdf151f8544ec782b73e1d42e843e16973fa` also exposed cyclic recovery ordering, partial-write displacement gaps across open commands, and restart mutation of settled terminal rows.
Baseline: main `2454bd08201db67fed4042022d0092b4352a98a4`; implementation inventory: PR #58 `6cddcdf151f8544ec782b73e1d42e843e16973fa`.
Reuse `6cddcdf`'s atomic displacement methods; remove the remaining write-only store mode, stop using matching heartbeats as proof of command acceptance, and fix the three recovery invariants cleanly.

## What Changes
- Require one complete recovery-capable store contract for the control service, including test stores and typed-nil rejection; remove write-only admission and method-by-method compatibility probing.
- Reserve command confirmation/rejection for a `#77` receipt attributable to that command (including a late receipt after timeout when all peer/order/history fences remain unambiguous). Matching heartbeat state never supplies missing attribution or clears ambiguity.
- Keep an unacknowledged or ambiguous command unknown while showing live vehicle state separately. Label attributable acceptance as command acceptance, not proof of completed motion or disarm, and keep historical non-receipt confirmations distinct.
- Preserve existing persisted-row readers and terminal-row immutability across restart while enforcing a strict total recovery order, open-command peer-displacement propagation across partial writes, and conservative bit-27 fallback uncertainty.

## Decisions you are making by approving
- When control starts, require storage that can recover command history and save safety restrictions atomically; unsupported or empty adapters fail before control becomes available.
- When telemetry shows the requested vehicle state without an attributable command receipt, show the vehicle state and keep the command outcome unknown unless an unambiguous late receipt arrives; never resend automatically.
- When opening existing stored command history across a restart, keep compatibility readers and never rewrite already settled commands, while keeping older ambiguous fallback records and displaced open commands conservative without resetting stored data.

## Scope / Non-goals
Deliverable after approval: one narrow follow-up on PR #58 covering the store contract, acceptance-vs-observation semantics, `#7239245010` recovery fixes, operator wording, affected specifications, and focused regressions.
Preserve unique command IDs, per-vehicle egress fencing, session ordering, hardware preemption, and deadman timing independent of persistence.
No semengine bump, `#60` mode-word change, ACK/heartbeat tracker rewrite, new command phase, retention policy, new transport, or broad test rewrite.

## Acceptance
- Incomplete, write-only, or typed-nil stores cannot start control; production `LifecycleStore` and full test stores satisfy the same interface.
- A matched vehicle state, duplicate/wrapped ACK, reconnect, restart, partial displacement write, or returning displaced peer cannot turn uncertainty into command acceptance or rejection, while an unambiguous receipt (including after timeout) still resolves it.
- Restart recovery uses a strict total order, propagates peer displacement across open non-terminal commands across partial writes, keeps legacy bit-27 fallback rows conservative, and leaves terminal rows untouched.
- Existing safety regressions remain valid; any changed expected outcome cites the approved uncertainty rule rather than weakening a safety assertion.
- Independent cross-provider review and required repository gates pass on the implementation head, with this OpenSpec change archived before merge.

## Stop Boundary
Owner approval covers `proposal.md` and `design.md` together via `Approved-by:` digest sign-off and removal of task `1.1`'s `Hold: OPEN-Q proposal awaits owner approval`. No production or test code is modified before that edit.

## Risks
Commands whose `#77` receipt is lost or ambiguous remain `commit_unknown` indefinitely even after vehicle state updates. Operators see live vehicle state alongside unknown command acceptance rather than inferred confirmation.
