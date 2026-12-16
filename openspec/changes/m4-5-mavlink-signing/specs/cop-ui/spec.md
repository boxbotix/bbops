## ADDED Requirements

### Requirement: ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL consume `GET /control/status` and `link_restored` holdoff metadata to enforce the signing 5-second warmup countdown and `clock_sync_locked` gate on `Arm`, `Teleop Mode`, `Auto Mode`, and `Engage Teleop` while keeping `Hold Position`, `Disarm`, and `Disengage Teleop` immediate, and `ui/e2e/mavlink-signing.spec.ts` SHALL qualify signed telemetry, forgery/replay rejection, and warmup-to-actuation in Chromium.

#### Scenario: Signed ControlPanel enforces 5-second warmup and clock-sync lock in Vitest and live signed Chromium E2E while keeping Hold Position and Disarm immediate
- **WHEN** `ControlPanel.svelte` and `actuation.svelte.ts` run against a signed vehicle during initial 5-second warmup, after `link_restored`, with `clock_sync_locked == false` (including dropping mid-teleop), and after warmup completes with `clock_sync_locked == true` alongside wrong-key and replay injection
- **THEN** forged and replayed datagrams never corrupt UI state, `Hold Position` and `Disarm` remain immediately clickable and settle signed ACKs, start/mode/engage controls stay disabled with a status notice (clearing active motion on clock unlock) until warmup expires and `clock_sync_locked` is `true`, and all controls enable cleanly afterward with zero console or page errors
