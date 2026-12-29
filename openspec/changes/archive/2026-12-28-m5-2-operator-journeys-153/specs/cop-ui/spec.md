## MODIFIED Requirements

### Requirement: Gapless ENTITY_STATES SKG store, external contact separation, and GraphQL client
`skg.svelte.ts`, `graphql.ts`, `view-model.ts`, `store-bindings.ts`, and workspace views SHALL keep a WS #2 `ENTITY_STATES` `kv-watch` (`< 30 s` keepalive, `500 ms -> 30 s` backoff) reconciling `put`/`synced`/`delete`/`poisoned` into `VehicleEntityState` (high-water freshness, `vehicleKey`/`vehicle_id` routing, shared `<host:port>` collision disambiguation across roster, headers, control, confirmations, and `Analysis`), isolating external contacts, and serving single-root GraphQL.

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
- **WHEN** `ENTITY_STATES` delivers `v4-127-0-0-1-p14561-s1` and `v4-127-0-0-1-p14562-s1` (or a vehicle whose `sysid` collides with a second WS #1 endpoint in `telemetryStore`, or distinct endpoints sharing `title`) alongside `uxs.command` entities versus unique vehicles across `FleetFilmstrip`, Roster, headers, `ControlPanel`, `Diagnostics`, and `Analysis`
- **THEN** `skgStore.commandableVehicles` exposes `endpoint` metadata, and `store-bindings.ts` resolves colliding `<host:port>` endpoints across `WorkspaceShell` (passing its cached `collisionIndex` alone to `CortexWorkspace`), `Fleet`, `Vehicle`, `Diagnostics`, standalone `CortexWorkspace` (using optional `telemetryStore` with `kinematicsByKeyEntries` fallback when `collisionIndex` is omitted), `TacticalCanvas`, `ControlPanel`, and `actuation.svelte.ts`
- **AND** non-colliding vehicles keep compact labels with `<host:port>` in tooltips, while `TelemetryTraceBook` and `actuation.svelte.ts` isolate traces, `vehicle_id`-scoped `/control/*` calls, and command status per endpoint

### Requirement: Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
`ui/src/lib/hud/`, `VehicleHud.svelte`, and `AuthorityBanner.svelte` SHALL resolve live pose via `store-bindings.ts` (`hasCurrentSessionKinematics` -> `hasCurrentSessionSample` fallback), extract ZYX (`3-2-1`, NED-to-FRD) Euler angles from `quat_wxyz` for the horizon and heading tape with speed and `LinkTier` (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), lead 4-state `ControlAuthority` (`P1`–`P4`, `P2` vs `Engage`) in plain English with ownship-only safety hues, and isolate contacts.

#### Scenario: Quaternion attitude extraction and authority/health badges map 0xB1 vehicle state deterministically
- **WHEN** the HUD view-model and `VehicleHud.svelte` evaluate unit quaternions (level, banked/pitched, near-`+/-90 deg` gimbal-lock, and pre-reconnect WS #1 samples under `hasCurrentSessionKinematics` or `hasCurrentSessionSample`) across `P1`–`P4` (`P0` retired, `P2` engaged/ready/gated/unknown), 4 `LinkTier` values, `armed`, and `HealthFlags` / `sysStatus` counters
- **THEN** roll, pitch, and `[0, 360)` yaw for the artificial horizon and heading tape alongside groundspeed and vertical speed match ZYX NED-to-FRD equations without `NaN` at pitch singularities, and pre-reconnect WS #1 samples fail session freshness consistently across `VehicleHud` and sibling views
- **AND** `P1`, `P3`, and `P4` badges lead with `"RC pilot override · ground station locked"`, `"Autonomous mode active"`, and `"Vehicle failsafe active · manual control unavailable"`
- **AND** `P2` shows `"Manual control active · Esc to release"` for the confirmed engaged target, `"Manual control ready"` strictly when `Engage Teleop` is available, `"Manual mode selected"` with the lock/pending reason when gated, and neutral `"Manual mode selected"` where eligibility is unknown
- **AND** raw `P1`–`P4` / `0xB1` tokens stay in secondary tooltips/`data-*` attributes alongside `LinkTier` (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), `armed`, deadman-clamp, and MCU/trunk health chips using reserved safety colors only on ownship vehicles

#### Scenario: Selecting an external COP contact displays unknown-preserving provenance without vehicle authority affordances
- **WHEN** the operator selects an `ExternalContactEntityState` (with partial or unknown `source`, `observedAt`, `receivedAt`, `expiresAt`, `uncertaintyMeters`, and `feedStatus`) instead of a `VehicleEntityState`
- **THEN** the workspace presents an isolated external-contact view (`source`, freshness timestamps, `uncertaintyMeters`, `feedStatus`) preserving unknown fields as `"unknown"`/`null` and omits all UXS `ControlAuthority`, `armed`, and vehicle control or actuation affordances

### Requirement: Full-stack headless browser COP end-to-end verification and visual legibility
`ui/e2e/` and COP workspaces SHALL verify `ui/build` on a live `bbops` loopback runtime against `0xB1` UDP streams (including colliding `<host:port>` peers and WHEP video), external contacts, and empty/disconnected startups in Chromium with zero `pageerror`/console faults, `// spec:` citations, multi-vehicle UI operator journeys, polled layout/canvas readiness, desktop/`200%`/`390×844` legibility (`>= 4.5:1` contrast, `>= 24/44 px` targets), zero unintended commands, and plain-English labels.

#### Scenario: Live browser COP connects dual WebSockets, renders Canvas2D and WebGL Sigma, and syncs selection across canvas, graph, and URL hash
- **WHEN** headless Chromium opens `bbops` under explicit `2x` device scale (while allowing `1x` default display density across non-DPR CI software-WebGL suites and preserving failure/cancellation trace artifacts) while `Quadcopter`, `Rover`, and crabbing `SurfaceBoat` `0xB1` peers stream autonomous-orbit UDP telemetry from `internal/mocksitl` and emit Lane 3 `DirectCrsfOverride` or `STATUSTEXT` transitions
- **THEN** `Telemetry` and `Fleet data` reach live/synced with `0` console/`pageerror` faults, `Fleet`/`Vehicle`/`Diagnostics`/`Analysis` render unclipped with `aria-current="page"` and plain-English headings, and `TacticalCanvas`/`VehicleHud`/`Sigma` render DPR-scaled frames with `>= 4.5:1` painted canvas copy and zero white-on-white pills across Dark and Daylight themes
- **AND** plain-English `P1`–`P4` authority badges expose raw protocol tokens in secondary tooltips/`data-*`, while selection, `Related Entities (2-Hop)` `pathSearch`, and enabled hotkeys (`G`, `D`, `B`, `K`, `M`, `L`, `T`, `C`, `H`, `1`–`9`, `Escape`) sync deterministically
- **AND** `internal/e2eharness` delegates all `0xB1` vehicle simulation (default orbiting fleet, pose-less Bench Gate 4, signed C2, and colliding peers) to `internal/mocksitl.Swarm` while retaining `host.StartEphemeral`, external COP contact/corridor fixtures, and PMTiles/WHEP fixtures

#### Scenario: Human-operator multi-vehicle Playwright journeys verify manual takeover, mode continuity, Option-B Arm and Disarm, SITL Fault Lab controls, and degraded-link resilience
- **WHEN** Chromium runs `ui/e2e/operator-journeys.spec.ts` on `copStack` via UI controls across multi-vehicle takeover/stop/switch, `Auto <-> Hold <-> Teleop` continuity, `sitl-local` vs non-SITL Option-B `Arm`/`Disarm` (`pointer: coarse` included), `SITL Fault & Current Lab` drawer controls (paired with mounted `ControlPanel` held-input `P1` testing), and wire-only dropped-ACK, `mesh-supervisory`, and `P4` trunk-pull checks
- **THEN** cruising vehicles boot armed in `Auto Mode` (never `Teleop Mode`), manual takeover and `Hold Position` stop the first vehicle at `0.0 m/s` while switching to a second orbiting vehicle shows `from #<id>` (`from #<id> (<host:port>)` on collision) callouts without self-range, and `Auto Mode` resumes orbit smoothly without teleporting
- **AND** `sitl-local` exercises `600 ms` `Hold to Arm` and state-aware airborne/grounded `Disarm` while non-`sitl-local` links disable `Arm`/`Disarm` with `"Use RC hardware arm switch"`, and wire-fault checks verify zero-retry `commit_unknown`, `1 Hz` supervisory collapse, and mid-hold `P4` cancellation
- **AND** `SITL Fault & Current Lab` keeps the vehicle `ARMED` after `[1.8, -2.4]` (`3.0 m/s`), holds `0.0 m/s` after `P4 -> P2` blackout until explicit `Teleop Mode` restores `3.0 m/s` without reapplying current, enters `0.0 m/s` `Hold` + disengage on `P1` (`1`), restores `3.0 m/s` without auto-re-engage on `P2` (`0`), and zeroes on `[0, 0]`

#### Scenario: Browser keyboard navigation preserves Tab order, WAI-ARIA inspector tabs, shortcut disablement, and workspace focus
- **WHEN** headless Chromium traverses controls with `Tab`/`Shift+Tab` from page entry and pointer-focused canvases, uses `ArrowLeft`/`ArrowRight` in the `Fleet` inspector `tablist`, types in search/range/numeric inputs, toggles character shortcuts off, and switches workspaces
- **THEN** `Tab`/`Shift+Tab` never toggle `Lights-Out`, `Fleet` inspector tabs expose one `Tab` stop and `tabpanel` links, editable controls and disabled character shortcuts suppress single-key hotkeys while preserving pointer controls and `Escape`, workspace switches leave focus on a mounted element, and `:focus-visible` outlines remain unobstructed

#### Scenario: Browser workspace round trips preserve per-vehicle Diagnostics drafts and Analysis query/result context
- **WHEN** headless Chromium opens `Diagnostics` on `UXS #1` (verifying live health leads while `Parameter Drafts` defaults closed with visible staged count and baseline, expanding it to edit `UXS #1` and `UXS #2` and collapsing/expanding with drafts), runs an `Analysis` query, switches through `Fleet` and `Vehicle`, returns, and reverts `UXS #1`
- **THEN** `Diagnostics` defaults `Parameter Drafts` closed while letting the operator expand or collapse freely even with active drafts, preserving sample-default provenance, validation feedback, diff summary, and isolated per-vehicle edits (`UXS #1` reverted to `0 staged`; `UXS #2` intact) while withholding external contacts
- **AND** `Analysis` restores query, tier, matches/relationship graph, inspection context, and recorded state fields, with zero console/`pageerror` faults or outbound command frames

#### Scenario: Browser compact desktop viewports (1024x768, 1440x900) and 200% zoom preserve visible safety status, reachable fleet switching, and non-modal panel focus
- **WHEN** headless Chromium exercises `bbops` across `1440×900`, `1280×720`, and `1024×768` (`100%` zoom), `200%` zoom (`720×450`, `512×384`), and narrow/coarse-pointer `390×844` across Dark and session-toggled `Daylight` themes (`prefers-contrast: more`, `forced-colors`, `prefers-reduced-motion: reduce`), populated, multi-fault, empty, growing-roster, colliding-endpoint, and long-name fixtures while operating panels and map drawers
- **THEN** desktop selection reveals `UXS #<sysid>` (`<host:port>` on collision), plain-English `ControlAuthority`, `ARMED`/`DISARMED`, and freshness without page scrolling (`0 px` topbar height shift), visible DOM and painted canvas text meet `>= 4.5:1` Dark/Daylight contrast, and interactive controls measure `>= 24 px` on fine-pointer desktop and `>= 44 px` under coarse-pointer / `390×844`
- **AND** `200%` zoom keeps controls unclipped via scroll with non-modal focus return, while `390×844` single-task panes use available pane height with unclipped drawers, label narrow `Vehicle` surfaces `Vehicle · Map` or `Vehicle · Live Video` (`VehicleHud` in `Controls`, wide layout/heading restored above `480 px`), and keep `Hold Position` and `Disarm` reachable with zero horizontal overflow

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
