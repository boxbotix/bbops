# Align SITL Fault Lab and Option-B SITL Arm/Disarm onto positional MAV_CMD_USER_1

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator triggers a simulated fault, radio override switch toggle, environmental drift vector, or simulated arm or disarm action on a local simulator vehicle, encode every simulator directive using positional fields that leave untouched switch positions unchanged, toggle simulated radio override explicitly off or on, validate blackout duration and switch inputs before sending, preserve each vehicle's host-commanded environmental drift from zero initialization across blackout, override, arm, and disarm commands within the session including explicit resets to zero, and disclose in the simulator operator runbook with an open follow-up issue that uncommanded startup or pre-restart simulator drift resets on the first simulator directive until an upstream unchanged-drift wire flag lands, rather than using selector numbers that zero the arm switch or adding a status-text drift side-channel.
- When an operator or client submits an arm or disarm command, route local simulator vehicles through the simulated hardware arm switch, derive local-simulator link-tier eligibility and restart continuity directly from the simulator command identifier so pre-upgrade bench arm and disarm history keeps its existing continuity and acknowledgment rules while simulator arm and disarm history stays fenced to local simulator links, restrict operator preemption and signed-link exemptions strictly to the three fault-injection actions, and refuse arm and disarm requests on bench and radio mesh links cleanly before sending any packet.
- When the vehicle command panel renders, pass the vehicle's link tier into button enablement so arm and disarm are enabled only on local simulator links while keeping link loss distinct from hardware link tier, render a visible plain-English notice on bench and radio mesh links telling the operator to use the radio controller hardware arm switch without adding a redundant reason field, refuse non-simulator programmatic arm and disarm calls locally, and keep target-named press-and-hold arming and domain- and flight-state-aware disarming intact on local simulator links.

Track: design (modifies requirements across three capabilities under `openspec/specs/`: `uxs-control`, `cop-ui`, and `host-runtime`).
Issue: #150
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:81921e1725e4

## Why

1. `internal/control/service.go` (`ActionSITLCompanionBlackout`, `ActionSITLCRSFOverride`, `ActionSITLCrossCurrent`) and `internal/e2eharness/harness.go` still use selector-based `MAV_CMD_USER_1 (31010)` parameters (`param1 = 1|2|3`, leaving `param5 = 0`), whereas `internal/mocksitl/swarm.go` and pinned `boxbotix/bbstack` (`crates/bbnav/src/mavlink.rs:2822-2863`) use positional parameters (`param1` blackout ms, `param2` CRSF switch, `param3`/`param4` `[north, east]` drift, `param5` arm switch): against `bbops-mock-sitl` and `bbnav sitl`, blackout and cross-current are denied while CRSF override injects a `2 ms` blackout and disarms the vehicle (`param5 = 0`).
2. Current `bbstack` firmware denies `MAV_CMD_COMPONENT_ARM_DISARM (400)` until `boxbotix/bbstack#90` lands, making enabled `Arm`/`Disarm` buttons on `direct-bench`, `mesh-high-rate`, and `mesh-supervisory` links a false motor-cut affordance while `sitl-local` (`bbops-mock-sitl` and cold-start-disarmed `bbnav sitl`) arms and disarms via `MAV_CMD_USER_1` `param5`.

## What changes

- Switch `internal/control/service.go`, `internal/e2eharness/harness.go`, and `ui/src/lib/components/ControlPanel.svelte` (`sitl-companion-blackout`, `sitl-crsf-override`, `sitl-cross-current`) onto `bbstack`'s positional `MAV_CMD_USER_1 (31010)` schema (`-1` on untouched `param2`/`param5`, explicit `0`/`1` on CRSF toggle), tracking `[0, 0]`-initialized per-`vkey` session-commanded SITL drift (`param3`/`param4`, including explicit `[0, 0]` resets) across blackout, CRSF, arm, and disarm per the owner's `OQ1` ruling (`"option 1"` -> Option OQ1-A) and disclosing uncommanded `mock-sitl` startup / pre-restart drift reset in `docs/BBSTACK_SITL.md` §6 (with a `// shortcut:` marker) citing `#160`.
- Route `ActionArm` (`param5 = 1.0`) and `ActionDisarm` (`param5 = 0.0`) on `sitl-local` vehicles through positional `MAV_CMD_USER_1` (`param1 = 0`, `param2 = -1`), deriving `sitl-local` LinkTier eligibility and recovery continuity from `cmdID == 31010` (preserving pre-upgrade `400` continuity/ACK pools) while scoping preemption/signing exemptions strictly to `isSITLFaultAction`, and rejecting non-`sitl-local` `POST /control/command` `arm`/`disarm` requests cleanly (`403 sitl_only_action`) before UDP transmit.
- Pass `linkTier` to `deriveControlButtonEnablement` in `ui/src/lib/hud/view-model.ts` to gate `Arm`/`Disarm` on `sitl-local` (keeping `link_lost` distinct from hardware tier), render shared `HARDWARE_ARM_SWITCH_REASON` (`"Use RC hardware arm switch"`) from `safety.linkTier !== "sitl-local"` in `ControlPanel.svelte`, refuse non-SITL `arm`/`disarm` locally in `actuation.svelte.ts`, add a direct `control.Service` -> `internal/mocksitl` wire-parity Go test, and sync specs, docs, Vitest, mutation checks, and Playwright E2E.

## Capabilities and impact

Modifies `openspec/specs/uxs-control/spec.md`, `openspec/specs/cop-ui/spec.md`, `openspec/specs/host-runtime/spec.md`, `docs/BBSTACK_SITL.md` (citing `#160`), and `docs/BENCH_GATE4_RUNBOOK.md`; adds zero dependencies and touches zero gate files.
