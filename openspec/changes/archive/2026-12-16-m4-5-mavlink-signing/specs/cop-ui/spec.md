## ADDED Requirements

### Requirement: ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL read holdoff remaining time solely from `GET /control/status` on admission, selection, reconnect, and existing `link_restored` events, use the heartbeat `clock_sync_locked` flag for clock lock, gate signed motion controls (keeping eligible stops available) until current status and warmup/clock lock clear, and qualify signed telemetry, forgery/replay rejection, and warmup-to-actuation in `ui/e2e/mavlink-signing.spec.ts`.

#### Scenario: Signed ControlPanel enforces single-source warmup and clock-sync gating in Vitest and live signed Chromium E2E while keeping eligible stop controls available
- **WHEN** `ControlPanel.svelte` and `actuation.svelte.ts` open before first vehicle admission, admit or select a signed vehicle during 5-second warmup, refresh after reconnect or `link_restored`, observe `clock_sync_locked == false` (including dropping mid-teleop), and pass warmup with `clock_sync_locked == true` alongside wrong-key and replay injection
- **THEN** forged and replayed datagrams never corrupt UI state, signed motion controls stay gated until current `GET /control/status` clears warmup and `clock_sync_locked` is `true` (clearing active motion on clock unlock), otherwise eligible `Hold Position`, `Disarm`, and `Disengage Teleop` stay available immediately without extra restoration-event fields, and post-warmup controls enable cleanly with zero console or page errors
