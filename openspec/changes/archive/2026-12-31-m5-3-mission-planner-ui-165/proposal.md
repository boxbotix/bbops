# Add Vehicle 2D SITL mission planning drawer, SKG mission progress overlay, and full-swath convex lawnmower survey generator

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator supplies a survey polygon, track spacing, and sweep heading, generate a back-and-forth parallel-track route in the map's local tangent plane that covers every point of the polygon within half the requested swath of the final rounded route (adding an interior boundary circuit where needed to cover clipped ends and slanted edges and counting all waypoints toward vehicle capacity) while keeping every rounded waypoint inside the polygon, stripping only redundant vertices while preserving reversals for rejection, and rejecting non-convex, self-intersecting, zero-area, infeasible, or over-capacity outputs with an explicit reason.
- When a vehicle reports mission progress or waypoint arrival, validate live mission event frames into the existing bounded event timeline while driving persistent mission progress from one source — the vehicle's measured knowledge-graph mission assertions keyed by vehicle endpoint, honoring reached-waypoint resets independently of current mission state and safety freshness and keeping confirmed upload and clear state separate from progress — and use server-verified upload and clear transfers alongside single-shot non-retrying start, pause, and resume commands through the existing control controller without adding extra read-back or set-current buttons.
- When an operator plans and runs a mission, mount the non-modal mission drawer and non-safety-colored route overlay on the vehicle workspace tactical map reusing that workspace's existing control controller, isolating plans per vehicle endpoint, enabling local-simulator ground rovers and surface boats while disabling aerial quadcopters and non-simulator links with explicit reasons and withholding external contacts and damaged records, requiring an anchored map origin strictly for drawing vertices so losing map anchoring never disables pause, and surfacing vehicle or transport denials clearly without automatic command retries.

Track: design (adds a new Requirement and modifies existing store and browser E2E requirements under `openspec/specs/cop-ui/spec.md`, per `#165`).
Issue: #165
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:d9ff27b0fd53

## Why

`#166` (`f7c4138`) landed the 17-message MIT `common.xml` `0xB1` integer `MISSION_*` codecs and `internal/mocksitl` 2D Pure Pursuit `Rover`/`SurfaceBoat` store pinned to `boxbotix/bbstack @ c3227154686a562c3871e92086ff9cd938d947a9`, and `#167` (`6b1a285`) added `uxs.mission.*` SKG/Lane 3 ingest, guarded `POST /control/mission/{upload,download,clear}`, and ADR-111 non-retrying `mission-{start,pause,continue,set-current}` APIs (`internal/control/mission_test.go`). However, `ui/` still drops WS #1 `mission_current_edge`/`mission_item_reached` timeline frames as malformed, ignores WS #2 `uxs.mission.*` triples, has no convex lawnmower generator, and offers no UI in `Vehicle` (`PilotWorkspace`) to draw an area, upload/clear plans, start/pause/resume execution, or watch progress.

## What changes

- Add clean-room pure TypeScript convex boustrophedon generator (`ui/src/lib/mission/survey.ts`, Choset 2000) in the local WGS-84 tangent plane (`llaToLocalNed`/`localNedToLla`), stripping only redundant vertices (preserving `180°` reversals for rejection), keeping centered `spacingM` passes plus an interior boundary circuit where needed so every point of the polygon lies within `spacingM / 2 + eps_wire` of the final quantized `1..=128` `degE7` polyline, verified against an independent point-to-finite-segment coverage oracle (including the `(0,0),(100,0),(0,20)` triangle) and § 3 `mktemp` UI mutation check.
- Extend `ui/src/lib/uxs.ts`, `telemetry.svelte.ts` (validating `mission_current_edge`/`mission_item_reached` into the `100`-event timeline), `graphology-adapter.ts` (`nominal` timeline rows), `skg.svelte.ts` (single persistent `VehicleEntityState.mission` source by `<vkey>` honoring independent `uxs.mission.reachedseq` resets), and `actuation.svelte.ts` (`uploadMission`, `clearMission`, and non-retrying `mission-{start,pause,continue}` with teleop release, signing gates, and stop-exempt superseding `mission-pause`).
- Mount non-modal `MissionPlannerDrawer.svelte` and non-safety route/polygon overlay on `Vehicle`'s tactical map (`PilotWorkspace.svelte` -> `TacticalCanvas.svelte`) sharing `PilotWorkspace`'s `ActuationController`, enabling `sitl-local` `Rover`/`SurfaceBoat`, gating `originAnchored` strictly on vertex drawing (never disabling `Pause`), surfacing domain/tier/wire denials, and qualifying in `ui/e2e/operator-journeys.spec.ts`.

## Capabilities

- **Modified capabilities:** `cop-ui` (`openspec/specs/cop-ui/spec.md` — WS #1 timeline validation, single-source WS #2 SKG mission progress, full-swath convex lawnmower generator, `Vehicle`-map `Mission` drawer + non-safety overlay, and Playwright journey).
- **New capabilities:** None.

## Impact

- **Code:** `ui/src/lib/uxs.ts`, `ui/src/lib/mission/survey.ts`, `ui/src/lib/stores/{telemetry,skg}.svelte.ts`, `ui/src/lib/skg/graphology-adapter.ts`, `ui/src/lib/control/actuation.svelte.ts`, `ui/src/lib/components/{MissionPlannerDrawer,TacticalCanvas,PilotWorkspace}.svelte`, and Vitest + Playwright tests (`ui/e2e/operator-journeys.spec.ts`).
- **Dependencies & Gates:** Zero new `go.mod` or `ui/package.json` dependencies; zero Tier-2/Tier-3 reads; touches zero gate files.
