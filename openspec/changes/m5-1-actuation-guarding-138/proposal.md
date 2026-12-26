# Guard eligible Arm with 600 ms target-named hold, isolate state-aware Disarm, and separate flight modes from manual teleop

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an eligible disarmed vehicle can be armed, require a short press-and-hold by pointer or keyboard with a visible progress bar that names the target vehicle and its network address whenever vehicle names or numbers collide, cancel immediately with no command sent if the operator releases early, moves pointer or focus away, presses escape, switches vehicles, or loses control authority, and hide and block the arm control whenever radio override or vehicle controller failsafe holds authority, rather than arming on a single click or offering an arm button while authority is preempted.
- When an operator activates disarm, keep disarm immediate on a single press for bench links, ground rovers, surface boats, and grounded multirotors whose current local position and three-dimensional velocity confirm the aircraft is resting on the ground, while requiring a short press-and-hold labeled to warn that disarming cuts motors whenever a multirotor is airborne, moving, or has aged or unknown local altitude, rather than delaying emergency ground stops or cutting airborne multirotor motors on an accidental single click.
- When the vehicle command panel renders supervisory and manual controls, place hold position prominently at the top as an immediate single-press stop alongside any eligible arm control, group routine flight mode selection in its own labeled section visually separate from the manual velocity control and escape-to-release pad section, and isolate disarm in a dedicated full-width hazard slot sized for desktop and touch pointers well clear of routine mode buttons, rather than placing a small disarm button directly beside routine mode buttons or blending flight mode selection with live manual control engagement.

Track: design (modifies three requirements in `openspec/specs/cop-ui/spec.md` governing `ControlPanel` actuation confirmation, preempted `Arm` gating, domain/flight-state `Disarm` guarding, and mode-vs-teleop layout separation).
Issue: #138
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

From the `#136` human-operator UX review (Claude `#issuecomment-8069142577` `#7`, Codex `#issuecomment-8069329093` `#2` and `#4`, and owner decision `#issuecomment-8071795251`):
1. `Arm` and `Disarm` fire on a single click, with `Disarm` measuring ~`57×22 px` directly adjacent to `Auto Mode` even when a `Quadcopter` is airborne at `30 m`.
2. Ineligible `Arm` still appears enabled on a disarmed panel while `P4 McuFailsafe` authority preemption is active (`!(authority === "mcu-failsafe" && armed)`).
3. Routine flight-mode selection (`Teleop Mode`, `Auto Mode`) sits visually entangled with manual velocity teleop engagement (`Engage Teleop`).

## What changes

- Add a `600 ms` hold-to-confirm interaction in `ControlPanel.svelte` (primary pointer hold or focused unmodified `Enter`/`Space` hold with visible progress fill naming the `#137`-disambiguated target `"Hold to Arm <targetTag>"`; `0` outbound requests on early release, `pointerleave`/`pointercancel`, `blur`, `Escape`, vehicle switch, or authority preemption, and `1` dispatch per hold across key auto-repeats), hide `Arm` (`{#if !safety.isHardwarePreempted}`, recovering focus cleanly) while blocking `Arm` in `deriveControlButtonEnablement` and `sendDiscreteCommand` whenever authority is preempted (`P1`/`P4`).
- Add a pure domain- and flight-state-aware `resolveDisarmGuardState` classifier in `ui/src/lib/hud/view-model.ts` (synced on discrete WS #1 `onKinematicsAccepted` edges without `20 Hz` DOM thrash): instant single-click `"Disarm"` on `direct-bench`, `rover`, `surface-boat`, and grounded `quadcopter` (`alt <= 0.5 m` and 3D speed `<= 0.2 m/s` with fresh pose and fresh `localPosObservedAtMs`), and `600 ms` hold `"Hold to Disarm (Cuts Motors)"` on airborne/moving `quadcopter`s or armed `quadcopter`s with stale/unknown local altitude.
- Restructure `ControlPanel.svelte` into (1) prominent instant `Hold Position` + eligible `Hold to Arm <targetTag>`, (2) a distinct `Flight Mode` card (`Teleop Mode`, `Auto Mode`) visually separated from (3) the `Manual Velocity Teleop` card (`Frame`, `Engage Teleop`, `"Manual control active · Esc to release"`, velocity pad), and (4) a spatially isolated full-width `Disarm` hazard slot (`>= 36 px` desktop / `>= 44 px` `@media (pointer: coarse)`), updating `openspec/specs/cop-ui/spec.md`, `docs/BENCH_GATE4_RUNBOOK.md`, Vitest, 6-step UI mutation checks, and Playwright E2E.

## Capabilities and impact

Modifies `openspec/specs/cop-ui/spec.md` and `docs/BENCH_GATE4_RUNBOOK.md`, adds zero Go runtime changes or npm dependencies, and touches zero gate files.
