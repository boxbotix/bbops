# Add COP 2D SITL mission planning drawer, live mission progress overlay, and clean-room convex lawnmower survey generator

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator defines a survey area, track spacing, and sweep heading on the map, generate a back-and-forth parallel-track waypoint list directly in the browser from published coverage-planning geometry using the map's local earth tangent plane, snapping each rounded integer coordinate to an interior lattice point of the polygon so every track and turn stays strictly inside the area, rejecting concave, self-intersecting, degenerate, or over-capacity shapes with an explicit reason instead of silently truncating coverage.
- When a vehicle reports mission progress or waypoint arrival over the live event stream and knowledge graph, accept and display those updates across both streams with independent measurement tracking for active progress versus reached waypoints, and pair retrying plan upload, read-back, and clear transfers with single-shot non-retrying start, pause, resume, and current-waypoint commands that automatically release manual stick control on transition and keep pause immediately available during signed-link warmup or unacknowledged resume commands.
- When an operator opens mission planning from the tactical map toolbar across fleet and vehicle views, present a non-modal map drawer and non-safety-colored route overlay that enable two-dimensional survey authoring, upload, progress tracking, pause, resume, and clear on local-simulator ground rovers and surface boats, disable aerial quadcopters and non-simulator links with explicit plain-language reasons while withholding external contacts and damaged records, and surface vehicle or transport rejections clearly without automatic command retries.

Track: design (adds a new Requirement and modifies existing store and browser E2E requirements under `openspec/specs/cop-ui/spec.md`, per `#165`).
Issue: #165
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

`#166` (`f7c4138`) landed the 17-message MIT `common.xml` `0xB1` integer `MISSION_*` codecs and `internal/mocksitl` 2D Pure Pursuit `Rover`/`SurfaceBoat` store pinned to `boxbotix/bbstack @ c3227154686a562c3871e92086ff9cd938d947a9`, and `#167` (`6b1a285`) added `uxs.mission.*` SKG/Lane 3 ingest, guarded `POST /control/mission/{upload,download,clear}`, and ADR-111 non-retrying `mission-{start,pause,continue,set-current}` APIs with `control.Service -> mocksitl.Swarm` wire tests (`internal/control/mission_test.go`). However, `ui/` still drops WS #1 `mission_current_edge`/`mission_item_reached` frames as malformed, ignores `uxs.mission.*` triples, has no convex lawnmower generator, and offers no UI to draw an area, upload/clear plans, start/pause/resume execution, or watch progress.

## What changes

- Add clean-room pure TypeScript convex boustrophedon generator (`ui/src/lib/mission/survey.ts`, Choset 2000) projecting WGS-84 polygons via `llaToLocalNed`/`localNedToLla`, verifying simple CCW convexity (`2*pi` exterior turn sum), placing centered `spacingM`-spaced transects along `headingDeg`, snapping `degE7` waypoints onto interior `3x3` lattice points, and enforcing `1..=128` `0xB1` bounds with Vitest property/generated and copy-typecheck-test-restore mutation checks.
- Extend `ui/src/lib/uxs.ts`, `telemetry.svelte.ts`, `skg.svelte.ts`, `graphology-adapter.ts`, and `actuation.svelte.ts` to ingest WS #1 `mission_current_edge`/`mission_item_reached` (ring-eviction-immune per-`<vkey>` state) and WS #2 `uxs.mission.{state,seq,total,reachedseq}`, call `POST /control/mission/{upload,download,clear}`, and dispatch non-retrying `mission-{start,pause,continue,set-current}` with stop-exempt superseding `mission-pause` and active-teleop disengagement.
- Add non-modal `MissionPlannerDrawer.svelte` and non-safety route/polygon overlay on `TacticalCanvas.svelte` (wired through `PilotWorkspace.svelte` and `CopWorkspace.svelte`), enforcing `Rover`/`SurfaceBoat` `sitl-local` gating, explicit `Quadcopter`/tier/wire denial banners, and a full-stack Chromium journey in `ui/e2e/operator-journeys.spec.ts`.

## Capabilities

- **Modified capabilities:** `cop-ui` (`openspec/specs/cop-ui/spec.md` — WS #1/#2 mission progress reconciliation, convex boustrophedon survey planner, non-modal `Mission` drawer + non-safety route overlay, and Playwright survey journey).
- **New capabilities:** None.

## Impact

- **Code:** `ui/src/lib/uxs.ts`, `ui/src/lib/mission/survey.ts`, `ui/src/lib/stores/{telemetry,skg}.svelte.ts`, `ui/src/lib/skg/graphology-adapter.ts`, `ui/src/lib/control/actuation.svelte.ts`, `ui/src/lib/components/{MissionPlannerDrawer,TacticalCanvas,PilotWorkspace,CopWorkspace}.svelte`, and Vitest + Playwright tests (`ui/e2e/operator-journeys.spec.ts`).
- **Dependencies & Gates:** Zero new `go.mod` or `ui/package.json` dependencies; zero Tier-2/Tier-3 reads; touches zero gate files.
