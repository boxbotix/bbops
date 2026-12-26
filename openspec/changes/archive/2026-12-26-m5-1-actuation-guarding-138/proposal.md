# Guard eligible Arm with 600 ms target-named hold, isolate state-aware Disarm, and separate flight modes from manual teleop

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an eligible disarmed vehicle can be armed or a guarded disarm starts, bind each press to its starting vehicle and action so a guarded press owns its release and synthesized click across mode changes, cancellation, completion, or vehicle switches while only a fresh instant press still eligible and instant at dispatch clicks through, drive confirmation from one cancellable deadline with an independently animated progress bar that stays visible under reduced motion and names the target vehicle and any colliding network address, cancel with no command sent on early release, sliding the initiating pointer outside the button even under touch capture, focus loss, escape, vehicle switch, or authority loss, and block arm on link loss while both hiding and blocking arm with focus recovery during radio override or controller failsafe, rather than arming on a single click, polling progress on a timer, or leaking release clicks after mode transitions.
- When classifying disarm guarding, classify strictly by link tier, vehicle domain, and current grounded evidence while letting existing button enablement govern armed state: keep disarm immediate on a single press for bench links regardless of flight state and for ground rovers, surface boats, and grounded multirotors whose current local position and three-dimensional velocity confirm the aircraft is resting on the ground, while requiring a short press-and-hold warning that disarming cuts motors on any other multirotor state, rather than delaying emergency ground or bench stops or cutting airborne multirotor motors on an accidental single click.
- When the vehicle command panel renders supervisory and manual controls, place hold position prominently at the top as an immediate single-press stop alongside any visible arm control, group routine flight mode selection in its own labeled section visually separate from the manual velocity control and escape-to-release pad section, and isolate disarm in a dedicated full-width hazard slot sized for desktop and touch pointers well clear of routine mode buttons, rather than placing a small disarm button directly beside routine mode buttons or blending flight mode selection with live manual control engagement.

Track: design (modifies three requirements in `openspec/specs/cop-ui/spec.md` governing `ControlPanel` actuation confirmation, preempted `Arm` gating, domain/flight-state `Disarm` guarding, and mode-vs-teleop layout separation).
Issue: #138
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:4c90ac7b684b

## Why

From the `#136` human-operator UX review (Claude `#issuecomment-8069142577` `#7`, Codex `#issuecomment-8069329093` `#2` and `#4`, and owner decision `#issuecomment-8071795251`):
1. `Arm` and `Disarm` fire on a single click, with `Disarm` measuring ~`57×22 px` directly adjacent to `Auto Mode` even when a `Quadcopter` is airborne at `30 m`.
2. Ineligible `Arm` still appears enabled on a disarmed panel while `P4 McuFailsafe` authority preemption is active (`!(authority === "mcu-failsafe" && armed)`).
3. Routine flight-mode selection (`Teleop Mode`, `Auto Mode`) sits visually entangled with manual velocity teleop engagement (`Engage Teleop`).

## What changes

- Bind every `Arm`/`Disarm` press in `ControlPanel.svelte` to its starting target (`vehicleKey`), action, and guard mode so a guarded press owns its release and synthesized click even after cancellation, completion, `hold <-> instant` transitions, or target replacement (only a fresh `instant` activation still eligible and `instant` at dispatch clicks through; a switch to `hold` requires a fresh hold); prevent native activation for guarded `Enter`/`Space` keys including repeats, ignore repeat starts, animate the visible `"Hold to Arm <targetTag>"` / `"Hold to Disarm (Cuts Motors)"` progress fill independently (preserving visible progress under `prefers-reduced-motion`) with one cancellable `600 ms` deadline, cancel with `0` outbound requests on early release, initiating pointer moving outside button bounds even under implicit touch capture, `blur`, `Escape`, vehicle switch, or preemption, block `Arm` on `link_lost`, and both hide and block `Arm` (with focus recovery and local `sendDiscreteCommand` `409 authority_preempted`) on `P1`/`P4`.
- Add pure `resolveDisarmGuardState` in `ui/src/lib/hud/view-model.ts` classifying strictly by overlaid `linkTier`, `domain`, and fresh grounded evidence (existing `deriveControlButtonEnablement` handles `armed`): instant `"Disarm"` on `direct-bench` (winning over flight state), `rover`, `surface-boat`, and grounded `quadcopter` (`alt <= 0.5 m` and 3D speed `<= 0.2 m/s` with fresh pose and fresh `localPosObservedAtMs`), and `600 ms` `"Hold to Disarm (Cuts Motors)"` otherwise, synced on discrete WS #1 `onKinematicsAccepted` edges without `20 Hz` DOM thrash.
- Restructure `ControlPanel.svelte` into (1) prominent instant `Hold Position` + visible `Hold to Arm <targetTag>`, (2) a distinct `Flight Mode` card (`Teleop Mode`, `Auto Mode`) visually separated from (3) the `Manual Velocity Teleop` card (`Frame`, `Engage Teleop`, `"Manual control active · Esc to release"`, velocity pad), and (4) a spatially isolated full-width `Disarm` hazard slot (`>= 36 px` desktop / `>= 44 px` `@media (pointer: coarse)`), updating `openspec/specs/cop-ui/spec.md`, `docs/BENCH_GATE4_RUNBOOK.md`, Vitest, 6-step UI mutation checks, and Playwright E2E.

## Capabilities and impact

Modifies `openspec/specs/cop-ui/spec.md` and `docs/BENCH_GATE4_RUNBOOK.md`, adds zero Go runtime changes or npm dependencies, and touches zero gate files.
