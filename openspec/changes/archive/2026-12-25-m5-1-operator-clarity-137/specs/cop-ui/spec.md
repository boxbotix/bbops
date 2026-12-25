## MODIFIED Requirements

### Requirement: Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
`skg.svelte.ts`, `graphql.ts`, `view-model.ts`, and workspace views SHALL keep a WS #2 `ENTITY_STATES` `kv-watch` (`< 30 s` keepalive, `500 ms -> 30 s` backoff) reconciling `put`/`synced`/`delete`/`poisoned` into `VehicleEntityState` (high-water freshness, `vehicleKey`/`vehicle_id` routing, `<host:port>` collision disambiguation across roster, headers, control, and confirmations), isolating external contacts, and serving single-root GraphQL.

#### Scenario: Initial snapshot and reconnect stage updates until the synced barrier without blanking live state or refreshing stale observations
- **WHEN** WebSocket #2 connects initially or reconnects after a disconnect, delivering a burst of `put` snapshot frames (including an unchanged snapshot for an already-silent UXS vehicle) followed by `{"type":"synced","bucket":"ENTITY_STATES"}` where one previously cached entity was deleted while offline
- **THEN** prior live `CopEntityState` entries remain readable without blanking during reconnect until `synced` arrives, at which point the store atomically swaps in the reconciled snapshot, prunes the vanished entity key, and preserves the silent vehicle's original stale observation age rather than treating snapshot receipt as a fresh vehicle update

#### Scenario: Live put, delete, and poisoned frames reconcile UXS vehicle selectors accurately
- **WHEN** post-`synced` `put`, `delete`, and `poisoned` frames arrive for `<org>.<platform>.robotics.uxs.vehicle.<instance>` (`sysid 1..=254`) entities carrying `uxs.*` and `geo.location.*` triples
- **THEN** `put` parses strongly typed `vehicleKey`, `endpoint`, `sysid`, `domain`, `authority`, `companionMode`, `linkTier`, `armed`, `healthFlags`, `sysStatus`, kinematics, coordinates, and high-water `poseObservedAt`/`observedAt` metadata into `VehicleEntityState`
- **AND** `delete` removes the entity from both `entities` and vehicle selectors, while `poisoned` flags `poisoned` error metadata and withholds the entity from healthy commandable vehicle selection

#### Scenario: External COP contacts coexist with unknown-preserving metadata and never enter vehicle command selectors
- **WHEN** `ENTITY_STATES` delivers non-UXS / external contact entities (such as `cop.*` tracks with partial or absent `source`, `observedAt`, `receivedAt`, `expiresAt`, `uncertaintyMeters`, or `feedStatus` triples) and the operator selects one of those external contacts
- **THEN** the store retains the external contact in `entities` with absent provenance/staleness fields left `null` or `"unknown"` (never fabricated defaults), and commandable `VehicleEntityState` selectors return `null` so external contacts never enter vehicle actuation paths

#### Scenario: GraphQL client executes single-root-field inspector queries and surfaces damaged entity extensions
- **WHEN** the UI invokes `entity`, `entitiesByPrefix`, `entitiesByPredicate`, or `pathSearch` against `POST /graph-gateway/graphql`
- **THEN** `graphql.ts` sends a single-root-field GraphQL document per request, parses typed entity/triple/edge payloads alongside optional `extensions.damagedEntities`, and surfaces HTTP or GraphQL `errors` deterministically

#### Scenario: Multi-vehicle ENTITY_STATES records sharing sysid on distinct endpoints materialize distinct commandable vehicles and isolated actuation requests
- **WHEN** `ENTITY_STATES` delivers `boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1` and `boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s1` (or two distinct endpoints sharing a display `title`) alongside `uxs.command` entities targeting each vehicle, versus unique non-colliding `sysid` and `title` vehicles, and the operator selects and actuates each vehicle across `FleetFilmstrip`, Fleet Roster, workspace headers, `ControlPanel`, and `Diagnostics`
- **THEN** `skgStore.commandableVehicles` exposes each vehicle with `endpoint` metadata, colliding vehicles carry `<host:port>` (`127.0.0.1:14561` vs `127.0.0.1:14562`) across `FleetFilmstrip`, Fleet Roster/Summary/Exceptions, workspace headers (`AuthorityBanner`, topbar fault summary, `VehicleHud`, `Diagnostics`, `Analysis`), `ControlPanel` header, and `control-command-status` confirmations (while non-colliding vehicles keep compact labels with `<host:port>` in tooltips), and `TelemetryTraceBook` + `actuation.svelte.ts` isolate traces, `vehicle_id`-scoped `/control/*` calls, and command status per endpoint

### Requirement: Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
`ui/src/lib/hud/`, `VehicleHud.svelte`, and `AuthorityBanner.svelte` SHALL extract ZYX (`3-2-1`, NED-to-FRD) Euler angles from `quat_wxyz` for the horizon and heading tape with speed and `LinkTier` (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), lead 4-state `ControlAuthority` (`P1`–`P4`, `P4` failsafe, `P2` authority separated from `Engage` readiness) in plain English with protocol tooltips and safety colors for ownship vehicles only, and isolate contacts.

#### Scenario: Quaternion attitude extraction and authority/health badges map 0xB1 vehicle state deterministically
- **WHEN** the HUD view-model evaluates unit quaternions (level, banked/pitched, and near-`+/-90 deg` gimbal-lock inputs) across `P1`–`P4` (`P0` retired, `P2` across confirmed engaged, `Engage`-available, gated disarmed/supervisory/signing/renewal/stale, and unknown-eligibility states), 4 `LinkTier` values, `armed`, and `HealthFlags` / `sysStatus` counters
- **THEN** roll, pitch, and `[0, 360)` yaw for the artificial horizon and heading tape alongside groundspeed and vertical speed match the ZYX NED-to-FRD reference equations without `NaN` at pitch singularities
- **AND** `P1`, `P3`, and `P4` badges lead with `"RC pilot override · ground station locked"`, `"Autonomous mode active"`, and `"Vehicle failsafe active · manual control unavailable"`
- **AND** `P2` shows `"Manual control active · Esc to release"` for the confirmed engaged target, `"Manual control ready"` strictly when `Engage Teleop` is available, `"Manual mode selected"` with the lock/pending reason when gated, and neutral `"Manual mode selected"` where eligibility is unknown
- **AND** raw `P1`–`P4` / `0xB1` tokens stay in secondary tooltips/`data-*` attributes alongside `LinkTier` (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), `armed`, deadman-clamp, and MCU/trunk health chips using reserved safety colors only on ownship vehicles

#### Scenario: Selecting an external COP contact displays unknown-preserving provenance without vehicle authority affordances
- **WHEN** the operator selects an `ExternalContactEntityState` (with partial or unknown `source`, `observedAt`, `receivedAt`, `expiresAt`, `uncertaintyMeters`, and `feedStatus`) instead of a `VehicleEntityState`
- **THEN** the workspace presents an isolated external-contact view (`source`, freshness timestamps, `uncertaintyMeters`, `feedStatus`) preserving unknown fields as `"unknown"`/`null` and omits all UXS `ControlAuthority`, `armed`, and vehicle control or actuation affordances

### Requirement: Full-stack headless browser COP end-to-end verification and visual legibility
The `ui/e2e/` harness and COP workspace SHALL verify `ui/build` on a live `bbops` loopback runtime against `0xB1` UDP streams (including colliding `<host:port>` peers and WHEP video), external contacts, and empty/disconnected startups in headless Chromium with zero `pageerror`/console faults, `// spec:` citations, `1024×768`/`1440×900` and `200%` zoom layout, keyboard focus, persistent session state, zero unintended commands, and plain-English status.

#### Scenario: Live browser COP connects dual WebSockets, renders Canvas2D and WebGL Sigma, and syncs selection across canvas, graph, and URL hash
- **WHEN** headless Chromium opens `bbops` while `Quadcopter`, `Rover`, and crabbing `SurfaceBoat` `0xB1` peers stream UDP telemetry and emit Lane 3 `DirectCrsfOverride` or `STATUSTEXT` transitions
- **THEN** `Telemetry` and `Fleet data` reach live/synced with `0` console/`pageerror` faults, `Fleet`/`Vehicle`/`Diagnostics`/`Analysis` render unclipped with `aria-current="page"`, `TacticalCanvas`/`VehicleHud`/`Sigma` render DPR-scaled frames without white-on-white pills, plain-English `P1`–`P4` authority badges expose raw protocol tokens in secondary tooltips/`data-*`, and selection, `2-Hop` `pathSearch`, and enabled hotkeys (`G`, `D`, `B`, `K`, `M`, `L`, `T`, `C`, `H`, `1`–`9`, `Escape`) sync deterministically

#### Scenario: Browser keyboard navigation preserves Tab order, WAI-ARIA inspector tabs, shortcut disablement, and workspace focus
- **WHEN** headless Chromium traverses controls with `Tab`/`Shift+Tab` from page entry and pointer-focused canvases, uses `ArrowLeft`/`ArrowRight` in the `Fleet` inspector `tablist`, types in search/range/numeric inputs, toggles character shortcuts off, and switches workspaces
- **THEN** `Tab`/`Shift+Tab` never toggle `Lights-Out`, `Fleet` inspector tabs expose one `Tab` stop and `tabpanel` links, editable controls and disabled character shortcuts suppress single-key hotkeys while preserving pointer controls and `Escape`, workspace switches leave focus on a mounted element, and `:focus-visible` outlines remain unobstructed

#### Scenario: Browser workspace round trips preserve per-vehicle Diagnostics drafts and Analysis query/result context
- **WHEN** headless Chromium opens `Diagnostics` on `UXS #1` (checking first-view sample-default provenance and unavailable-apply copy), enters exact numeric and slider values (including invalid/bounds checks) on `UXS #1` and `UXS #2`, runs a non-default `Analysis` query, switches through `Fleet` (including an external contact) and `Vehicle`, returns, and reverts `UXS #1`
- **THEN** `Diagnostics` preserves sample-default provenance, bounds/validation feedback, target-vehicle diff summary, and isolated drafts (`UXS #1` reverted to `0 staged`; `UXS #2` intact) while withholding external contacts, `Analysis` restores query, tier, hits/subgraph, inspection context, and provenance, and zero console/`pageerror` faults or outbound command frames occur

#### Scenario: Browser compact desktop viewports (1024x768, 1440x900) and 200% zoom preserve visible safety status, reachable fleet switching, and non-modal panel focus
- **WHEN** headless Chromium exercises `bbops` at `1024×768` and `1440×900` (`100%` zoom) and `200%` zoom equivalents (`512×384`, `720×450`) across populated, multi-fault, empty, growing-roster, colliding-endpoint, and long-name fixtures while opening, closing, and resizing `Fleet` panels via keyboard and pointer
- **THEN** baseline selection reveals `UXS #<sysid>` (with `<host:port>` on collision), plain-English `ControlAuthority`, `ARMED`/`DISARMED`, and freshness without page scrolling alongside `TacticalCanvas` and a reachable switcher, `invariant-safety-topbar` stays visible without `:focus-visible` occlusion, baseline sizes incur zero horizontal overflow or overlap, `200%` zoom keeps controls unclipped via scroll, and non-modal panel toggles preserve context and return focus

#### Scenario: Disconnected browser startup withholds nominal fleet health claims
- **WHEN** headless Chromium loads the compiled `bbops` UI while WebSocket connections are blocked or pending initial `ENTITY_STATES` sync, and subsequently syncs with zero ownship UXS vehicles
- **THEN** pre-sync states render waiting/unavailable status, synced zero-vehicle startup renders `"Connected · waiting for vehicles"` (never `"Live (0)"` or `"FLEET NOMINAL"`), and nominal fleet health is withheld until fresh ownship vehicles arrive

#### Scenario: VehicleHud readouts, USV crab-angle indicator, and TacticalCanvas range labels remain non-overlapping at inspector column widths
- **WHEN** a `Quadcopter` or crabbing `SurfaceBoat` reports multi-digit altitude, groundspeed, and signed roll/pitch/yaw (`+/-180 deg`) inside the `360px` desktop inspector column alongside `.viewport-toolbar` on `TacticalCanvas`
- **THEN** `VehicleHud` renders `GS`, `VS`, `ALT`, `R/P/Y`, and active `SurfaceBoat` signed crab-angle readouts in a `4 Hz`-throttled semantic HTML strip beneath the `60 fps` horizon `<canvas>` with zero horizontal `boundingBox()` overlap or clipping, and northern range-ring labels remain unobstructed below `.viewport-toolbar`

#### Scenario: Selecting an external COP contact in the live browser preserves strict vehicle authority isolation
- **WHEN** `ENTITY_STATES` delivers a non-UXS external contact record and the operator selects it in the live browser workspace
- **THEN** `AuthorityBanner` renders only the unknown-preserving external-contact provenance card, the `Vehicle` workspace (`PilotWorkspace.svelte` / `VehicleHud`) withholds vehicle attitude/link-tier controls, and zero UXS `ControlAuthority` or `armed` badges appear in the DOM

#### Scenario: Colliding-endpoint target identity, active teleop Escape release, P4 failsafe copy, and live-video telemetry aging verify in Chromium E2E
- **WHEN** headless Chromium exercises a live `bbops` stack across colliding `sysid = 1` `<host:port>` peers, active `Engage Teleop` -> unmodified `Escape` release (including inside the open SITL drawer), a fresh `P4` trunk-loss burst, and paused vehicle telemetry while loopback WebRTC WHEP video remains `Live`
- **THEN** colliding vehicles render `<host:port>` across `FleetFilmstrip`, Fleet Roster, topbar `AuthorityBanner`, `VehicleHud`, `ControlPanel`, and command confirmations, and active teleop displays `"Manual control active · Esc to release"` and releases once on `Escape` while preserving SITL drawer close and focus return
- **AND** a fresh `P4` burst keeps `Telemetry` `Live` while surfacing `"Vehicle failsafe active · manual control unavailable"` (`P4` in tooltips, zero `P0`), and silent telemetry under live video degrades `Telemetry`, retains last-known faults, and shows `"Video live · vehicle data <N>s old · controls locked"` once all controls lock

### Requirement: Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
`view-model.ts`, `telemetry.svelte.ts`, `skg.svelte.ts`, and workspace views SHALL take required distinct-key fresh and known counts (never inferring freshness from retained counts) to separate socket state, `LinkTier`-scaled `uxs.*` freshness, and faults: pre-sync withholds `Nominal`, empty sync shows `"Connected · waiting for vehicles"`, fresh faults keep `Telemetry` `Live`, silence degrades `Telemetry`, and last-known faults persist with or without video.

#### Scenario: Disconnected startup and empty fleet snapshot never claim nominal fleet health
- **WHEN** `WorkspaceShell` mounts before WebSocket #2 completes its first `ENTITY_STATES` `synced` barrier (across `connecting`, `reconnecting`, and `disconnected` states), and subsequently receives `{"type":"synced","bucket":"ENTITY_STATES"}` with zero ownship UXS vehicles (with or without external COP contacts, while WebSocket #1 is connected with zero known vehicles)
- **THEN** pre-sync states render waiting/connecting or fleet-data-unavailable status with zero `FLEET NOMINAL` text or badge, and the connected/synced empty fleet renders `"Connected · waiting for vehicles"` (never `"Live (0)"` or `"FLEET NOMINAL"`), keeping `WS1`/`WS2` technical details in secondary tooltips

#### Scenario: Confirmed nominal health requires fresh fleet observations and zero active faults
- **WHEN** WebSocket #1 and WebSocket #2 are `connected` and `synced` across fresh fault-free ownship vehicles, a fresh `P4` failsafe burst (`LinkTier` threshold `4 s` default; `11 s` `mesh-supervisory`), and subsequent vehicle silence (both without video and under `live` WHEP video before and after all controls lock)
- **THEN** `FLEET NOMINAL (N)` requires all `N > 0` ownship vehicles to be both fresh and fault-free, while a fresh `P4` fault keeps `Telemetry: Live (N)` and transitions fleet health immediately to fault status
- **AND** vehicle silence degrades `Telemetry` from `Live (N)` and downgrades fleet health while retaining last-known faults with or without video, and live video on a stale vehicle derives its action list from the enabled discrete command buttons (`"controls locked"` when none are enabled else `"manual control locked"` naming only the enabled actions)

#### Scenario: Partial stream loss preserves usable fallbacks while representing degraded freshness accurately
- **WHEN** WebSocket #1 (`Telemetry`) disconnects while WebSocket #2 (`Fleet data`) stays `connected · synced` with fresh `HEARTBEAT` snapshots, and conversely when WebSocket #2 disconnects after initial sync while WebSocket #1 continues streaming fresh `20 Hz` `VehicleKinematics`
- **THEN** operator-facing pills identify `Telemetry` vs. `Fleet data` degradation explicitly (confining `WS1`/`WS2` to secondary details/tooltips), `WS #1` loss falls back to fresh `WS #2` fleet health and pose without falsely declaring vehicles unavailable, and `WS #2` loss preserves `Telemetry: Live (N)` and live `WS #1` HUD/canvas pose while downgrading fleet health from `FLEET NOMINAL` to stale/last-known

#### Scenario: Retained faults survive link loss with age metadata and reconnect waits for fresh data
- **WHEN** an armed or faulted (`P4 McuFailsafe` / `CRSF FAULT`) UXS vehicle goes silent (`link_lost` or WebSocket disconnect, with or without live WHEP video) across controlled clock advances, followed first by bare WebSocket `onopen` + replay of the unchanged stale `ENTITY_STATES` snapshot and only later by a newly observed vehicle packet (`link_restored` / advancing `observedAt`)
- **THEN** active faults remain visible throughout silence and disconnect with `LAST KNOWN` qualification and advancing observation age, stale fault-free `ARMED` vehicles drop live safety-green styling while keeping explicit `ARMED` / `DISARMED` labels across banner, roster, and filmstrip surfaces, bare socket open or unchanged snapshot replay keeps the vehicle stale, and live status resumes only after fresh vehicle data arrives

### Requirement: Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
`ControlPanel.svelte` SHALL gate commandable UXS actuation behind `Engage Teleop` (`"Manual control active · Esc to release"`, single-release `Escape`, plain-English pad locks, `<host:port>` collision labels/confirmations), collapse teleop on `mesh-supervisory`, gate SITL lab to `sitl-local`, zero sticks + latch `P1`/`P4` preemption (retiring `P0`, keeping timeout unpreempted), keep `Diagnostics` offline, and separate `#77` `COMMAND ACCEPTED` from `CONFIRMED`/`commit_unknown`.

#### Scenario: MeshSupervisory LinkTier collapses continuous velocity pad into discrete supervisory buttons
- **WHEN** a selected commandable UXS vehicle reports `linkTier === "mesh-supervisory"` (or transitions from `"mesh-high-rate"` to `"mesh-supervisory"` mid-session)
- **THEN** `ControlPanel.svelte` hides/disables the `10–30 Hz` velocity pad (`#84`), ceases any active velocity nudge timer immediately, and presents only discrete `1 Hz` supervisory buttons (`Hold Position`, `Disarm`, and mode selection)

#### Scenario: DirectCrsfOverride or McuFailsafe transition immediately zeroes teleop sticks and requires explicit re-engagement
- **WHEN** an operator streams teleop nudges (`"Manual control active · Esc to release"`, unmodified `Escape` releasing once even inside `#sitl-lab-drawer` while preserving drawer close, focus return, and `padEl` movement-key scope) and encounters `P1` `direct-crsf-override`, `P4` `mcu-failsafe` (`P0` retired), or `observation_timeout` before `link_lost` with a `pending` discrete command and later `#77` ACK, followed by `P2` recovery
- **THEN** `P1`, `P4`, and `link_lost` preemption edges zero sticks, disengage teleop, mark in-flight `pending` commands `PREEMPTED`, and lead banners in plain English (`"Vehicle failsafe active · manual control unavailable"` for `P4`, `"RC pilot override · ground station locked"` for `P1`, never `"P0 MCU FAILSAFE"`), requiring explicit `Engage Teleop` after `P2` returns
- **AND** `observation_timeout` before `link_lost` zeros and disengages teleop, requires explicit re-engagement, preserves discrete command `pending` -> `#77` ACK evidence independently without fabricating `PREEMPTED`, and under live video derives the action list from the `Arm`, `Hold Position`, mode, and `Disarm` button conditions (pending submission, signing, and armed state: `"controls locked"` when empty, else `"manual control locked"` naming only enabled actions)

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
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL resolve `hasAttitude` from live `WS #1`/`WS #2` pose state and disable `Body NED` (reverting to `Local NED`) while `!hasAttitude`, and `ui/e2e/bench-gate4.spec.ts` plus `docs/BENCH_GATE4_RUNBOOK.md` SHALL verify and document pose-less `direct-bench` health, instant plain-English `P1`/`P4` transition bursts, disabled `Body NED`, and wire `MAV_RESULT_DENIED` without UI state mutation.

#### Scenario: Pre-EKF direct-bench vehicle disables Body NED, surfaces live bursts, and displays wire DENIED cleanly in browser E2E
- **WHEN** headless Chromium connects via the existing Playwright stack fixture with pose-less `direct-bench` bench inputs (`#0` + `#1` + `#253` only, disarmed, `clock_sync_locked`, `companion_trunk_healthy`, `companion-teleop`), triggers RC-override (`P1`) and trunk-pull (`P4`) bursts, and issues a discrete command answered with wire `MAV_RESULT_DENIED`
- **THEN** the UI renders `Bench`, domain, `Clock: LOCKED`, `Trunk: OK`, gated disarmed `P2` authority (`"Manual mode selected · disarmed"` rather than `"Manual control ready"`, with `P2 CompanionTeleop` in tooltip/`data-authority`), mode, and `DISARMED` without `LINK LOST`, and disables `Body NED` on `Local NED`
- **AND** it surfaces plain-English `P1` (`"RC pilot override · ground station locked"`) and `P4` (`"Vehicle failsafe active · manual control unavailable"`) bursts, displays `REJECTED` (`MAV_RESULT_DENIED`) without mutating vehicle state, and logs zero console or page errors
