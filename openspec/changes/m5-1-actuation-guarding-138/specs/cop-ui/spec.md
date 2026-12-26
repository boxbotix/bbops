## MODIFIED Requirements

### Requirement: Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
`ControlPanel.svelte`, `view-model.ts`, and `actuation.svelte.ts` SHALL guard eligible `Arm` with a `600 ms` `<host:port>`-disambiguated target hold (hiding/blocking preempted `Arm`), isolate `>= 36 px` / `>= 44 px` state-aware `Disarm` from `Flight Mode` and `Engage Teleop` (`"Manual control active · Esc to release"`, single-release `Escape`), keep `Hold Position` instant, collapse teleop on `mesh-supervisory`, gate SITL lab, latch `P1`/`P4` (`P0` retired), and distinguish `#77` ACK states.

#### Scenario: MeshSupervisory LinkTier collapses continuous velocity pad into discrete supervisory buttons
- **WHEN** a selected commandable UXS vehicle reports `linkTier === "mesh-supervisory"` (or transitions from `"mesh-high-rate"` to `"mesh-supervisory"` mid-session)
- **THEN** `ControlPanel.svelte` hides/disables the `10–30 Hz` velocity pad (`#84`), ceases any active velocity nudge timer immediately, and presents only discrete `1 Hz` supervisory controls (prominent instant `Hold Position`, eligible `600 ms` `Hold to Arm <targetTag>`, visually separated `Flight Mode` buttons, and the spatially isolated `Disarm` hazard slot)

#### Scenario: DirectCrsfOverride or McuFailsafe transition immediately zeroes teleop sticks and requires explicit re-engagement
- **WHEN** an operator streams teleop nudges (`"Manual control active · Esc to release"`, unmodified `Escape` releasing once even inside `#sitl-lab-drawer` while preserving drawer close and `padEl` movement-key scope) and encounters `P1` `direct-crsf-override`, `P4` `mcu-failsafe` (`P0` retired), or `observation_timeout` before `link_lost` with a `pending` command and `#77` ACK, then `P2` recovery
- **THEN** `P1`, `P4`, and `link_lost` preemption edges zero sticks, disengage teleop, hide and block `Arm` (recovering focus cleanly), mark `pending` commands `PREEMPTED`, and lead banners in plain English (`"Vehicle failsafe active · manual control unavailable"`, `"RC pilot override · ground station locked"`, zero `P0`), requiring explicit `Engage Teleop` after `P2` returns
- **AND** `observation_timeout` before `link_lost` zeros and disengages teleop, requires explicit re-engagement, and preserves discrete command `pending` -> `#77` ACK evidence independently without fabricating `PREEMPTED`
- **AND** under live video, stale telemetry derives its action list from the `Arm`, `Hold Position`, mode, and `Disarm` button conditions (preemption, pending submission, signing, and armed state: `"controls locked"` when empty, else `"manual control locked"` naming only enabled actions)

#### Scenario: Eligible Arm requires 600 ms target-named hold, preempted Arm hides cleanly, Disarm isolates in a state-aware hazard slot, and flight modes separate from manual teleop
- **WHEN** an operator exercises `ControlPanel.svelte` across unique and colliding `<host:port>` vehicles covering disarmed `P2`/`P3` vs preempted `P1`/`P4`, `direct-bench`, `Rover`, `SurfaceBoat`, grounded `Quadcopter` (`alt <= 0.5 m`, 3D speed `<= 0.2 m/s`, fresh local pose), and airborne, moving, or stale/unknown-altitude `Quadcopter`s across pointer and `Enter`/`Space` holds, early release, blur, `Escape`, vehicle switch, and preemption
- **THEN** eligible `Arm` renders `"Hold to Arm <targetTag>"` (`<host:port>` on collision) with a visible progress fill, sends `arm` strictly once after `600 ms` across auto-repeats, cancels with `0` requests on early release, pointer exit/cancel, blur, `Escape`, vehicle switch, or preemption, and hides/blocks `Arm` whenever `P1` or `P4` authority preemption is active
- **AND** `Disarm` sits in a dedicated hazard slot (`>= 36 px` desktop, `>= 44 px` coarse pointer, separated from mode and teleop buttons across all tiers), firing on single click for `direct-bench`, `Rover`, `SurfaceBoat`, and fresh-pose grounded `Quadcopter`s
- **AND** airborne/moving `Quadcopter`s and armed `Quadcopter`s with stale or unknown local altitude require a `600 ms` `"Hold to Disarm (Cuts Motors)"` hold with visible progress fill, syncing on discrete WS #1 liftoff/touchdown edges without `20 Hz` DOM thrash
- **AND** `Hold Position` and `Escape` teleop release remain prominent and immediate, while `Flight Mode` selection (`Teleop Mode`, `Auto Mode`) renders in its own labeled group visually distinct from `Manual Velocity Teleop` engagement (`Engage Teleop` and velocity pad) with zero horizontal overflow at `1024×768`, `1440×900`, and `200%` zoom

#### Scenario: Indeterminate COMMAND_ACK timeout surfaces commit_unknown status without UI auto-retry while SITL lab stays gated to sitl-local
- **WHEN** a discrete command (`Arm`, `Disarm`, or `Hold Position`) times out without `#77 COMMAND_ACK` (`commit_unknown`), and the operator inspects `ControlPanel.svelte` across `sitl-local` versus non-SITL (`direct-bench`, `mesh-high-rate`, `mesh-supervisory`) vehicles and switches to `Diagnostics`
- **THEN** `ControlPanel.svelte` renders `Command acceptance unknown. Vehicle state is shown separately.` naming the target vehicle (`<host:port>` on collision) without re-sending, gates `SITL Fault & Current Lab` to `sitl-local`, fires zero actuation from unengaged `#41` hotkeys, and keeps `Diagnostics` drafts local

#### Scenario: Vehicle state updates alongside unknown command acceptance and attributable ACK renders COMMAND ACCEPTED
- **WHEN** a fresh disarmed heartbeat arrives while a `Disarm` command is in `commit_unknown`, and separately when an attributable accepted `#77 COMMAND_ACK` (`ackResult === 0`) resolves a command to `confirmed`
- **THEN** live vehicle state displays disarmed while the unacknowledged `Disarm` command remains explicitly `commit_unknown` without promising eventual confirmation, and the ACK-resolved command renders `COMMAND ACCEPTED` with the disambiguated target vehicle identity on collision

#### Scenario: Historical heartbeat confirmation is not relabelled as ACK acceptance
- **WHEN** `ControlPanel.svelte` renders a persisted `confirmed` command entity whose `uxs.command.ackresult` is not `0` (such as `-1` with heartbeat-reconciled detail)
- **THEN** it renders `CONFIRMED` together with the stored evidence `detail`, and does not relabel the row as `COMMAND ACCEPTED`

### Requirement: Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL resolve `hasAttitude` from live `WS #1`/`WS #2` pose state and disable `Body NED` (reverting to `Local NED`) while `!hasAttitude`, hide/block `Arm` during `P1`/`P4` bench preemption while keeping instant `Hold Position` wire-`DENIED` checks available on disarmed `P2`/`P3`/`P4`, and qualify in `ui/e2e/bench-gate4.spec.ts` and `docs/BENCH_GATE4_RUNBOOK.md`.

#### Scenario: Pre-EKF direct-bench vehicle disables Body NED, surfaces live bursts, and displays wire DENIED cleanly in browser E2E
- **WHEN** headless Chromium connects via the existing Playwright stack fixture with pose-less `direct-bench` bench inputs (`#0` + `#1` + `#253` only, disarmed, `clock_sync_locked`, `companion_trunk_healthy`, `companion-teleop`), triggers RC-override (`P1`) and trunk-pull (`P4`) bursts, and issues a discrete command answered with wire `MAV_RESULT_DENIED`
- **THEN** the UI renders `Bench`, domain, `Clock: LOCKED`, `Trunk: OK`, gated disarmed `P2` authority (`"Manual mode selected · disarmed"` rather than `"Manual control ready"`, with `P2 CompanionTeleop` in tooltip/`data-authority`), mode, and `DISARMED` without `LINK LOST`, exposes `"Hold to Arm UXS #1"` while `P2` is active and hides `Arm` during `P1` and `P4` preemption, and disables `Body NED` on `Local NED`
- **AND** it surfaces plain-English `P1` (`"RC pilot override · ground station locked"`) and `P4` (`"Vehicle failsafe active · manual control unavailable"`) bursts, displays `REJECTED` (`MAV_RESULT_DENIED`) on instant `Hold Position` without mutating vehicle state, and logs zero console or page errors

### Requirement: ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL read holdoff remaining time solely from `GET /control/status` on admission, selection, reconnect, and `link_restored` events, use heartbeat `clock_sync_locked` for clock lock, gate signed motion controls (keeping eligible stops available) until status and warmup/clock lock clear, and qualify signed telemetry, forgery/replay rejection, and `600 ms` hold-to-arm in `ui/e2e/mavlink-signing.spec.ts`.

#### Scenario: Signed ControlPanel enforces single-source warmup and clock-sync gating in Vitest and live signed Chromium E2E while keeping eligible stop controls available
- **WHEN** `ControlPanel.svelte` and `actuation.svelte.ts` open before first vehicle admission, admit or select a signed vehicle during 5-second warmup, refresh after reconnect or `link_restored`, observe `clock_sync_locked == false` (including dropping mid-teleop), and pass warmup with `clock_sync_locked == true` alongside wrong-key and replay injection
- **THEN** forged and replayed datagrams never corrupt UI state, and signed motion controls stay gated until current `GET /control/status` clears warmup and `clock_sync_locked` is `true` (clearing active motion on clock unlock)
- **AND** otherwise eligible instant `Hold Position`, state-aware `Disarm` (instant on `direct-bench` / `Rover`), and `Disengage Teleop` stay available immediately without extra restoration-event fields, while post-warmup controls (including `600 ms` `Hold to Arm`) enable cleanly with zero console or page errors
