## ADDED Requirements

### Requirement: Attitude-gated ControlPanel frame selection, Bench Gate 4 browser qualification, and operator runbook
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL resolve `hasAttitude` from live `WS #1`/`WS #2` state and disable `Body NED` (defaulting/reverting to `Local NED`) while `!hasAttitude`, and `ui/e2e/bench-gate4.spec.ts` plus `docs/BENCH_GATE4_RUNBOOK.md` SHALL verify and document pose-less `direct-bench` health, instant RC-override/trunk-pull bursts, disabled `Body NED`, and wire `MAV_RESULT_DENIED` display without UI state mutation.

#### Scenario: Pre-EKF direct-bench vehicle disables Body NED, surfaces live bursts, and displays wire DENIED cleanly in browser E2E
- **WHEN** headless Chromium opens `bbops` against a pose-less `direct-bench` vehicle (`#0` + `#1` + `#253` only, disarmed, `clock_sync_locked`, `companion_trunk_healthy`, `companion-teleop`), triggers RC-override and trunk-pull bursts, and issues a discrete command answered with wire `MAV_RESULT_DENIED`
- **THEN** the UI renders `Bench`, domain, `Clock: LOCKED`, `Trunk: OK`, `P2 CompanionTeleop`, mode, and `DISARMED` without `LINK LOST`, disables `Body NED` on `Local NED`, surfaces both bursts, displays `REJECTED` (`MAV_RESULT_DENIED`) without mutating vehicle state, and logs zero console or page errors
