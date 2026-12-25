# Disambiguate colliding vehicle targets by endpoint, reconcile P1-P4 authority, and lead status banners with plain English

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When two or more vehicles share the same vehicle number or display name across different network addresses, show each vehicle's network address and port alongside its name across the fleet roster, filmstrip, workspace headers, control panel, and command confirmation messages while keeping single-address unique vehicles uncluttered with network addresses in hover details, rather than showing raw network addresses on every label unconditionally or leaving colliding vehicles indistinguishable outside the filmstrip.
- When a vehicle reports its active control authority or an operator engages manual control, reconcile every specification, banner, and control panel message onto one consistent four-level priority order that assigns vehicle controller failsafe to the fourth priority level and retires the conflicting zero-numbered label, lead visible status and preemption banners with plain operator language including clear active manual control status and how to release it with the escape key, and keep raw protocol names in hover details, rather than mixing conflicting priority numbers or showing internal protocol names that look identical before, during, and after manual control engagement.
- When the ground station connects before any vehicle appears or when vehicle data stops updating while a live camera feed continues playing, display plain waiting copy at zero-vehicle startup instead of a zero live counter, degrade the header telemetry summary whenever known vehicles stop sending fresh updates, and state clearly across workspace freshness banners and the locked control pad that video is live while vehicle data is aged and controls are locked, while preserving last-known fault retention when no live video feed is active, rather than claiming telemetry is live on silent vehicles or showing internal authority names on a stale locked control pad.

Track: design (modifies six requirements in `openspec/specs/cop-ui/spec.md` reconciling the 4-state `P1`–`P4` authority model and operator-facing target identity, engagement, freshness, and startup contracts).
Issue: #137
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

The `M5` human-operator UX review (`#136`, Claude first pass and Codex live multi-vehicle pass) identified three command-clarity gaps at the point of selection and actuation:
1. Two live vehicles sharing a `sysid` (or display title) across distinct UDP endpoints show `<host:port>` only in `FleetFilmstrip`, looking identical (`#1 UXS-1`, `UXS #1 · quadcopter`) in the Fleet Roster, workspace headers, `ControlPanel`, and command confirmations.
2. Simulated trunk loss renders `P4 McuFailsafe` in headers/HUD and `P0 MCU FAILSAFE` in `ControlPanel` (mirroring a `P4` vs `P0` split in `openspec/specs/cop-ui/spec.md`), while `P2 CompanionTeleop` reads identically before, during, and after manual teleop engagement.
3. When vehicle updates stop while WHEP video remains live, the topbar still claims `Telemetry: Live (N)` and the velocity pad reads `Teleop locked (companion-teleop)`; at zero-vehicle synced startup, `Live (0)` and `No vehicles detected` lack plain operator explanation.

## What changes

- Add collision-aware `<host:port>` vehicle target formatting in `ui/src/lib/hud/view-model.ts` (keyed off duplicate `sysid` or normalized display `title` across SKG ownship entities and reactive WS #1 `getVehicleKeysForSysId` keys) and carry `<host:port>` across `FleetFilmstrip`, Fleet Roster/Summary/Exceptions, workspace headers (`AuthorityBanner`, topbar fault summary, `VehicleHud`, `BenchWorkspace` / `tuning-rack.ts`, `CortexWorkspace` / `cortex/view-model.ts`), `ControlPanel` header, command confirmations (`control-command-status`), and actuation status/error copy while keeping unique non-colliding labels compact with `<host:port>` in tooltips.
- Reconcile `P1`–`P4` (`P4` for `mcu-failsafe` everywhere, retiring `P0`) across `openspec/specs/cop-ui/spec.md`, `ControlPanel.svelte`, `actuation.svelte.ts`, and `docs/BENCH_GATE4_RUNBOOK.md`, lead authority and preemption banners with plain operator English (`"RC pilot override · ground station locked"`, `"Manual control ready"` vs `"Manual control active · Esc to release"` while engaged with window `Escape` release, `"Autonomous mode active"`, and `"Vehicle failsafe active · manual control unavailable"`), and preserve `P1`–`P4` / `0xB1` protocol tokens in `title` tooltips and `data-*` attributes.
- Replace misleading freshness and startup copy in `view-model.ts`, `WorkspaceShell.svelte`, `AuthorityBanner.svelte`, `PilotWorkspace.svelte`, `CopWorkspace.svelte`, and `ControlPanel.svelte`: show `"Connected · waiting for vehicles"` when connected/synced with zero ownship vehicles (never `"Live (0)"` or `"FLEET NOMINAL"`), degrade `Telemetry` when known vehicles stop updating, display `"Video live · vehicle data <N>s old · controls locked"` across banner/toolbar freshness and the velocity pad when vehicle telemetry ages under live WHEP video, replace `"Teleop locked (<authority>)"` with plain-English lock reasons, and verify with Vitest tests, 6-step UI mutation `detection`, Playwright E2E, and `task verify`.

## Capabilities and impact

Modifies `openspec/specs/cop-ui/spec.md` and `docs/BENCH_GATE4_RUNBOOK.md`, adds zero Go runtime changes or npm dependencies, and touches zero gate files.
