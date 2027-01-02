# Show on-mission state in the fleet strip and de-emphasised routes for unselected vehicles

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When any ownship vehicle reports an active, paused, or completed mission, show that plain-English mission state on its fleet strip card in a non-safety informational tone across dark and daylight themes while leaving idle, unstarted, unknown, decode-error, and external-contact cards unchanged and preserving reserved safety colors strictly for vehicle health and arming.
- When an unselected ownship vehicle already has a known committed plan in the current session, draw its route de-emphasised beneath the selected vehicle route using thinner dashed non-safety strokes and compact progress markers without waypoint text labels, hiding it whenever the vehicles layer or that vehicle domain filter is turned off and issuing no background plan downloads for unselected vehicles.

Track: quick (extends `view-model.ts`, `FleetFilmstrip.svelte`, `theme-palette.ts`, and `TacticalCanvas.svelte` in `ui/` and updates three existing scenarios in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #183
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

- `drawMissionOverlay` exits early when `activeMissionVkey === null` and only renders `activeMissionCommitted` for the selected vehicle (`ui/src/lib/components/TacticalCanvas.svelte:2163-2166,2265-2270`), using hardcoded Dark-only hex constants (`TacticalCanvas.svelte:2168-2173`) and omitting `viewportStore.isDomainVisible(vehicle.domain)`, so an operator watching another vehicle or the full fleet cannot see known routes of unselected vehicles on a mission.
- `buildFilmstripItems` formats every decoded ownship card's secondary line as `#<sysid> · <authority> · <ARMED|DISARMED>` (`ui/src/lib/hud/view-model.ts:3174-3211`; `ui/src/lib/components/FleetFilmstrip.svelte:75-78`), making a vehicle actively running, paused on, or finished with a mission indistinguishable from an idle vehicle unless selected.

## What changes

- In `ui/src/lib/hud/view-model.ts` and `ui/src/lib/components/FleetFilmstrip.svelte`, derive `missionState` (`"active" | "paused" | "complete" | null`) and plain-English `missionLabel` (`"Mission active" | "Mission paused" | "Mission complete" | null`) when a decoded ownship vehicle reports `mission.hasMission === true` in one of those three states (leaving `"no-mission"`, `"not-started"`, `"unknown"`, `poisoned`, and external contacts `null`), append `missionLabel` to `secondaryLabel` (ahead of any `LAST KNOWN` suffix) and `tooltipLabel`, and style the mission segment in non-safety `--status-info-text` (`>= 4.5:1` Dark/Daylight contrast, zero reserved red/amber/green hues, `0 px` strip height shift).
- In `ui/src/lib/viewport/theme-palette.ts` and `ui/src/lib/components/TacticalCanvas.svelte`, add Dark and Daylight non-safety mission palette tokens (`>= 4.5:1` contrast against `surfacePrimary`/`surfaceSecondary`, HSL hues strictly outside red/amber/green) for draft, candidate, selected committed, and de-emphasised unselected committed routes; draw unselected commandable vehicles' known committed plans (`resolvedMissionPlanStore.getCommitted(vkey)` passing `evaluateCommittedMissionEntry` and `evaluateMissionFloorAttribution`) beneath the selected vehicle's overlay with thinner `[4, 4]` dashed legs, compact waypoint/active-ring markers, and no `WP <k>` text pills, gated on both `viewportStore.isLayerVisible("vehicles")` and `viewportStore.isDomainVisible(vehicle.domain)` with zero background downloads.
- Add spec-attributed Vitest tests in `ui/src/lib/hud/view-model.test.ts`, `ui/src/lib/stores/viewport.test.ts`, and `ui/src/lib/components/workspaces.test.ts`, pass `.agents/protocol.md` § 3.2 `mktemp` UI mutation checks, extend `ui/e2e/operator-journeys.spec.ts` to verify fleet-strip mission states and unselected route rendering, and update `openspec/specs/cop-ui/spec.md`.

## Capabilities and impact

Modifies three existing scenarios in `openspec/specs/cop-ui/spec.md`; touches `ui/src/lib/hud/{view-model.ts,view-model.test.ts}`, `ui/src/lib/components/{FleetFilmstrip.svelte,TacticalCanvas.svelte,workspaces.test.ts}`, `ui/src/lib/viewport/theme-palette.ts`, `ui/src/lib/stores/viewport.test.ts`, and `ui/e2e/operator-journeys.spec.ts` only, with zero Go changes, zero new dependencies, and zero gate files.
