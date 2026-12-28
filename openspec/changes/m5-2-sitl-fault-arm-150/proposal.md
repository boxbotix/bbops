# Align SITL Fault Lab and Option-B SITL Arm/Disarm onto positional MAV_CMD_USER_1

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator triggers a simulated fault, radio override switch toggle, environmental drift vector, or simulated arm or disarm action on a local simulator vehicle, encode every simulator directive using positional fields that leave untouched switch positions unchanged, toggle simulated radio override explicitly off or on, validate blackout duration and switch inputs before sending, and remember each vehicle's active commanded environmental drift across blackout, override, arm, and disarm commands, rather than using selector numbers that leave the arm switch zeroed or wipe active wind and current drift.
- When an operator or client submits an arm or disarm command, route local simulator vehicles through the simulated hardware arm switch while preserving operator authority preemption, emergency disarm precedence, link-tier continuity checks, and signed-link warmup and clock-lock rules, and refuse arm and disarm requests on bench and radio mesh links cleanly before sending any packet, rather than transmitting unsupported arm or disarm packets that current vehicle firmware denies or letting simulated arm bypass controller failsafe checks.
- When the vehicle command panel renders on bench or radio mesh links, disable both arm and disarm controls with a visible plain-English notice telling the operator to use the radio controller hardware arm switch while omitting arm and disarm from available-action summaries and refusing programmatic calls locally, and keep target-named press-and-hold arming and domain- and flight-state-aware disarming intact on local simulator links, rather than offering enabled arm or disarm buttons that cannot cut motors on physical links.

Track: design (modifies requirements across three capabilities under `openspec/specs/`: `uxs-control`, `cop-ui`, and `host-runtime`).
Issue: #150
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

1. `internal/control/service.go` (`ActionSITLCompanionBlackout`, `ActionSITLCRSFOverride`, `ActionSITLCrossCurrent`) and `internal/e2eharness/harness.go` still use selector-based `MAV_CMD_USER_1 (31010)` parameters (`param1 = 1|2|3`, leaving `param5 = 0`), whereas `internal/mocksitl/swarm.go` and pinned `boxbotix/bbstack` (`crates/bbnav/src/mavlink.rs:2822-2863`) use positional parameters (`param1` blackout ms, `param2` CRSF switch, `param3`/`param4` `[north, east]` drift, `param5` arm switch): against `bbops-mock-sitl` and `bbnav sitl`, blackout and cross-current are denied while CRSF override injects a `2 ms` blackout and disarms the vehicle (`param5 = 0`).
2. Current `bbstack` firmware denies `MAV_CMD_COMPONENT_ARM_DISARM (400)` until `boxbotix/bbstack#90` lands, making enabled `Arm`/`Disarm` buttons on `direct-bench`, `mesh-high-rate`, and `mesh-supervisory` links a false motor-cut affordance while `sitl-local` (`bbops-mock-sitl` and cold-start-disarmed `bbnav sitl`) arms and disarms via `MAV_CMD_USER_1` `param5`.

## What changes

- Switch `internal/control/service.go`, `internal/e2eharness/harness.go`, and `ui/src/lib/components/ControlPanel.svelte` (`sitl-companion-blackout`, `sitl-crsf-override`, `sitl-cross-current`) onto `bbstack`'s positional `MAV_CMD_USER_1 (31010)` schema (`-1` on untouched `param2`/`param5`, explicit `0`/`1` on CRSF toggle), tracking and resending per-`vkey` commanded SITL drift (`param3`/`param4`) across blackout, CRSF, arm, and disarm commands.
- Route `ActionArm` (`param5 = 1.0`) and `ActionDisarm` (`param5 = 0.0`) on `sitl-local` vehicles through positional `MAV_CMD_USER_1` (`param1 = 0`, `param2 = -1`, preserving active drift and full operator preemption, emergency-disarm supersession, continuity, and signing gates), and reject non-`sitl-local` `POST /control/command` `arm`/`disarm` requests cleanly (`403 sitl_only_action`) before UDP transmit.
- Disable `Arm` and `Disarm` on non-`sitl-local` links in `ui/src/lib/hud/view-model.ts`, `ui/src/lib/control/actuation.svelte.ts`, and `ui/src/lib/components/ControlPanel.svelte` with visible `"Use RC hardware arm switch"` copy (keeping `sitl-local` `600 ms` `Hold to Arm` and state-aware `Disarm` intact), add a direct `control.Service` -> `internal/mocksitl` wire-parity Go test, and sync specs, SITL/Bench Gate 4 docs, Vitest, mutation checks, and Playwright E2E.

## Capabilities and impact

Modifies `openspec/specs/uxs-control/spec.md`, `openspec/specs/cop-ui/spec.md`, `openspec/specs/host-runtime/spec.md`, `docs/BBSTACK_SITL.md`, and `docs/BENCH_GATE4_RUNBOOK.md`; adds zero dependencies and touches zero gate files.
