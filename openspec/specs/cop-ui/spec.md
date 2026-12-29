# cop-ui Specification

## Purpose
Defines the `bbops` Svelte 5 Runes Common Operating Picture (COP) client state stores (`telemetry.svelte.ts`, `skg.svelte.ts`, `viewport.svelte.ts`) and ADR-115 single-root-field GraphQL client (`graphql.ts`), covering 20 Hz latest-wins kinematic streaming, bounded Lane 3 transition event buffering, gapless `ENTITY_STATES` `kv-watch` reconciliation with strict ownship UXS vehicle vs. external contact separation, sub-30s WebSocket keepalive and capped exponential reconnect backoff, and deterministic controller verbs with URL hash serialization.

## Requirements

### Requirement: Latest-wins kinematic store and bounded transition event ring buffer
`ui/src/lib/stores/telemetry.svelte.ts` SHALL keep a WS #1 (`bbops.telemetry.>`) store (`25 s` `< 30 s` keepalive, `500 ms -> 30 s` backoff) overwriting per-vehicle (`<vkey>` or legacy `<sysid>`) kinematics in place without growth or `20 Hz` `$state` thrash, dropping older out-of-order timestamps, buffering `100` `TransitionEvent`s (`heartbeat_edge`, `failsafe_increment`, `statustext`, `link_lost`, `link_restored`) with ring-eviction-immune liveness, and refusing ambiguous bare `sysid` reads.

#### Scenario: Per-sysid kinematic frames overwrite in place and drop older out-of-order timestamps
- **WHEN** WebSocket #1 delivers rapid `20 Hz` `data` frames on `bbops.telemetry.<vkey>` (or legacy `bbops.telemetry.<sysid>`, `sysid 1..=254`) carrying `quat_wxyz`, `body_rates`, `ned_xyz`, `ned_vel`, `lat_lon_alt`, `has_global_pos`, `hdg_deg`, and `timestamp`, including a delayed packet older than that vehicle's current snapshot
- **THEN** the store updates each vehicle's latest kinematic snapshot in place without growing history arrays or firing per-frame DOM `$state` reactivity, and discards the stale out-of-order packet without regressing `quat_wxyz`, `ned_xyz`, `ned_vel`, or `hdg_deg`

#### Scenario: Discrete Lane 3 transition events append to a bounded ring buffer and maintain per-sysid link-loss state
- **WHEN** WebSocket #1 delivers `link_lost` for vehicle `A` (`sysid = 1`) followed by more than `100` discrete `bbops.telemetry.events.<vkeyB>` frames (`statustext`, `DirectCrsfOverride`, `McuFailsafe`, failsafe increments) and later `link_restored` (or a newer kinematic/event packet) for vehicle `A`
- **THEN** the store retains the newest `100` transition events in arrival order while preserving vehicle `A`'s per-vehicle `linkLost` state across ring eviction until vehicle `A` receives `link_restored` or newer valid telemetry

#### Scenario: Telemetry WebSocket sends sub-30s keepalive frames and reconnects with exponential backoff
- **WHEN** the telemetry WebSocket remains open without outbound traffic across `25 s` intervals and later closes unexpectedly (`1006`) across consecutive retry failures
- **THEN** the client transmits a keepalive frame every `25 s` (`< 30 s`) so `output/websocket`'s `60 s` `ReadMessage` deadline never expires on idle links, schedules reconnect attempts along `500 ms -> 30 s` capped exponential backoff, and resets backoff to `500 ms` after a clean connection is established

#### Scenario: Simultaneous vehicles sharing sysid on distinct endpoints remain isolated across kinematics, link loss, and ring eviction
- **WHEN** WebSocket #1 streams `bbops.telemetry.v4-127-0-0-1-p14561-s1` and `bbops.telemetry.v4-127-0-0-1-p14562-s1` (both `sysid = 1`) with distinct attitudes and positions, and emits `link_lost` on `v4-127-0-0-1-p14561-s1` while `v4-127-0-0-1-p14562-s1` stays live across `> 100` event ring entries
- **THEN** `getKinematics` and `getLinkState` by `vehicleKey` (or 6-part entity ID) return each endpoint's independent pose and `linkLost` state without cross-talk, while ambiguous numeric `getKinematics(1)` and `getLinkState(1)` return `undefined`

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

### Requirement: Deterministic COP viewport controller verbs and URL hash serialization
`ui/src/lib/stores/viewport.svelte.ts` SHALL expose pure TypeScript controller verbs (`selectEntity`, `tetherEntity`, `setChaseLock`, `setDomainFilter`, `toggleLayer`, `setDeclutter`) decoupled from DOM handlers and serialize/hydrate viewport state deterministically via `#...` URL hashes, defaulting all `COP_LAYERS` visible when `layers` is omitted while enforcing strict opt-in visibility on explicit `#layers=` hashes aligned with `Layers & View`.

#### Scenario: Controller verbs mutate selection, tether, chase lock, domain filters, layers, and declutter deterministically
- **WHEN** callers invoke `selectEntity`, `tetherEntity`, `setChaseLock`, `setDomainFilter`, `toggleLayer`, and `setDeclutter` programmatically without DOM events (as shared by keyboard hotkeys and MCP/copilot tools)
- **THEN** reactive viewport state transitions deterministically (including clearing chase lock when camera tether is cleared and preserving domain/layer set invariants)

#### Scenario: Viewport state round-trips through URL hash serialization and sanitizes invalid fragments
- **WHEN** non-default viewport state is serialized to a URL hash string and applied to a fresh viewport store, or a malformed URL hash containing unknown domains, bogus booleans, or unrecognized keys is parsed
- **THEN** valid viewport state round-trips losslessly while unknown or malformed hash parameters fall back safely to canonical defaults without throwing

#### Scenario: Explicit #layers= URL hashes enforce strict opt-in visibility aligned with Layers & View while empty hashes default all layers on
- **WHEN** `viewport.svelte.ts` and `TacticalCanvas.svelte` hydrate empty or non-`layers` hashes (`""`, `"#"`, `#sel=...`), pre-M4.4 explicit `#layers=` lists omitting `"annotations"` (`#layers=vehicles,contacts,alerts`, `#layers=vehicles,contacts,trails,grid,alerts`), `#layers=none`, mixed known-and-unknown lists (`#layers=alerts,bogus,vehicles`), and malformed values (`#layers=`, `#layers=radar`) alongside persisted `cop.annotation.*` entities, and toggle `Annotations` in `Layers & View`
- **THEN** empty, non-`layers`, and malformed/all-unknown `layers` hashes default all `COP_LAYERS` including `"annotations"` visible and omit `layers=` when serialized, `#layers=none` hides all `COP_LAYERS`, and explicit `#layers=` lists with known `COP_LAYERS` tokens enable strictly those known layers in canonical order without auto-enabling `"annotations"` or rewriting the hash on load
- **AND** When the hydrated visible set excludes annotations, persisted annotations remain in Draw, are absent from the safety HUD, and the Annotations button reports aria-pressed=false. Enabling Annotations sets aria-pressed=true, shows in-view annotations, and syncs the URL. With all layers active, omit only the layers parameter, preserving other viewport state. The five-layer example with no other state becomes the empty hash.

### Requirement: Renderer-agnostic ViewportAdapter, surface-vs-safety-HUD layer split, and multi-domain tactical canvas
The `ui/src/lib/viewport/` and `TacticalCanvas.svelte` modules SHALL implement `ViewportAdapter` (`NedGridAdapter`), render `Quadcopter`/`Rover`/`SurfaceBoat` glyphs, external contacts, reticles, wake trails, USV crab-angle split vectors, and reserved safety hues (`red`, `amber`, `green`) on a DPR-aware `rAF` 2D canvas above `.viewport-surface`, and bind `T`, `C`, `H` (when character shortcuts are enabled) and `Escape` to `viewport.svelte.ts` without `20 Hz` DOM thrash or `Tab` capture.

#### Scenario: NedGridAdapter projects local coordinates and preserves world-course angles across camera rotation
- **WHEN** `NedGridAdapter` projects and unprojects world positions across pan, zoom, and camera rotation states (including chase heading rotation and tangent-plane `WGS-84` contact offsets when anchored)
- **THEN** `project` and `unproject` round-trip within floating-point tolerance, `rangeM` reflects horizontal distance from camera center, and `screenCourseRad` maps North-referenced world course radians to the rotated screen-space bearing deterministically

#### Scenario: SurfaceBoat crab-angle split distinguishes bow heading from cross-current velocity over ground
- **WHEN** a `SurfaceBoat` entity reports bow heading (`quat_wxyz` / `hdg_deg`) diverging from horizontal velocity-over-ground (`vx, vy`) above the stationary speed deadband versus below the deadband
- **THEN** the tactical view-model emits distinct bow-heading and course-over-ground vectors with signed crab angle wrapped to `(-pi, pi]` when moving above the deadband, and suppresses phantom velocity-vector divergence when stationary below the deadband

#### Scenario: Tactical canvas hotkeys drive viewport controller verbs while respecting editable targets, modifier chords, and character-shortcut gating
- **WHEN** keydown events fire for `T`, `C`, `H`, and `Escape` on the workspace window (with `characterShortcutsEnabled` `true` vs. `false`) versus inside editable/ARIA-widget elements or with `Ctrl`/`Meta`/`Alt`/`Shift` modifiers held
- **THEN** unmodified `T`, `C`, and `H` invoke `viewport.svelte.ts` tether, chase-lock, and declutter transitions synced to the URL hash strictly when `characterShortcutsEnabled` is `true`, `Escape` clears tether/chase lock even when character shortcuts are off, and editable or modified keys are ignored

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

### Requirement: Live SKG topology graph, triple inspector, and transition event timeline
The `ui/src/lib/skg/` and `SkgPane.svelte` modules SHALL project live `skgStore.entities` and on-demand `POST /graph-gateway/graphql` `pathSearch` neighborhoods into an interactive topology graph whose node/edge styling preserves reserved safety colors (`red`, `amber`, `green` never used for decorative community coloring), display a selected-entity `uxs.*` / `cop.*` triple inspector table, and render a bounded scrolling timeline of Lane 3 `TransitionEvent`s (`STATUSTEXT`, authority edges, failsafe increments, link loss/recovery).

#### Scenario: SKG topology model projects entities and pathSearch edges without consuming reserved safety colors
- **WHEN** `skgStore.entities` contains UXS vehicles, external COP contacts, and generic SKG entities alongside `pathSearch` edge lists
- **THEN** the topology builder produces deterministic deduplicated node and directed-edge records using non-safety palette tokens and selects the corresponding COP entity when a graph node is activated

#### Scenario: Triple inspector and transition timeline reflect selected entity triples and Lane 3 alerts
- **WHEN** an entity is selected in `viewportStore` and `telemetryStore.events` receives `STATUSTEXT`, `DirectCrsfOverride` / `McuFailsafe` authority edges, and failsafe transitions
- **THEN** the inspector lists the selected entity's `SkgTriple` assertions sorted deterministically with source/timestamp metadata and formats each transition event with severity, `sysid`, and reason summary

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

### Requirement: Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
`+page.svelte`, `viewport.svelte.ts`, session stores, and workspace components SHALL present `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` (`aria-current="page"` on active) with plain-English headings while preserving stage tokens (`cop`, `pilot`, `bench`, `cortex`), `Vehicle` `map`/`split` layouts, dual-WebSocket connections, session drafts/queries, fleet fault counts, safety/contact banners, `Daylight`/`Lights-Out`/`Shortcuts` toggles, `FleetFilmstrip` (`1`–`9`), and `#...` URL hash sync.

#### Scenario: Switching across Fleet, Vehicle, Diagnostics, and Analysis preserves live streams, selection, session drafts, URL compatibility, and non-modal fleet fault visibility
- **WHEN** `skgStore` holds ownship UXS vehicles (including an unselected `P4 McuFailsafe` or `poisoned` vehicle) and an external contact while the operator switches across `Fleet`, `Vehicle`, `Diagnostics`, `Analysis`, `pilotLayout`, `uiTheme`, and `lightsOut` via buttons, links, verbs, enabled hotkeys (`G`, `D`, `B`, `K`, `M`, `L`, `1`–`9`), or `#...` URL hashes
- **THEN** controls expose `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` (`aria-current="page"` on active) while preserving domain `COP`/`Bench` `LinkTier` labels, both WebSockets stay connected without churn, per-vehicle `Diagnostics` drafts and `Analysis` session context persist across switches, unselected fleet fault counts and `FleetFilmstrip` selection persist, and `ViewportSnapshot` round-trips `#...` URL hashes losslessly

#### Scenario: Vehicle Map-Primary swap and Fleet Solo-Mode rail enforce external-contact isolation and scroll-free focus
- **WHEN** the `Fleet` workspace switches right-rail sections (`summary`, `alerts`, `skg` labeled `Summary`, `Exceptions`, and `Details`) or the `Vehicle` workspace toggles `[M]` between `Map + Horizon Inset` (chase-capable `TacticalCanvas` with floating corner `VehicleHud`) and `Split Horizon + Map` across both a `VehicleEntityState` with abnormal `HealthFlags` and an `ExternalContactEntityState`
- **THEN** `Fleet` expands strictly one Solo-Mode `role="tabpanel"` at a time and labels cross-workspace jump actions for `Vehicle`, `Diagnostics`, and `Analysis`, `Vehicle` promotes abnormal vehicle health chips (`severity !== "nominal"`) while rendering guarded action slots exclusively for commandable UXS vehicles, and selecting an `ExternalContactEntityState` withholds all `P1`–`P4` `ControlAuthority`, `armed`, and guarded actuation surfaces

#### Scenario: Diagnostics 20 Hz telemetry ring buffer and staged tuning rack operate without per-frame Svelte reactivity thrash
- **WHEN** `Diagnostics` (`BenchWorkspace.svelte`) receives `20 Hz` `WS #1` `VehicleKinematics` frames across partial startup, irregular, gapped, and out-of-order timestamps and an engineer inspects live health, scaled charts, and event logs and operates `Parameter Drafts (Local Sample Only)` across workspace switches before reverting
- **THEN** the bounded `300`-sample per-`sysid` ring buffer records monotonically newer samples for `rAF` 2D stripcharts using one `15 s` timestamp window for `-15s`/`-10s`/`-5s`/`0s` ticks, trace `x` positions, and visible `min`/`mid`/`max` Y-amplitude bounds (leaving missing history and null gaps blank) without memory growth or `20 Hz` DOM `$state` invalidation
- **AND** `Diagnostics` leads with `Controller & Link Health`, full-width `Live Telemetry Charts`, and `Vehicle Event & Status Log` ahead of the default-closed operator-expandable/collapsible parameter draft disclosure while preserving per-vehicle staged diffs locally without unconfirmed outbound packets

#### Scenario: Analysis executes lexical, semantic, and neural SKG queries with a non-safety causal evidence subgraph and triple citations
- **WHEN** an analyst queries the `Analysis` workspace (`CortexWorkspace.svelte`) via `POST /graph-gateway/search` (`globalSearch`, `localSearch`, `semantic`, `similar`) and `POST /graph-gateway/graphql` (`pathSearch`) across UXS vehicles, external COP contacts, and multi-hop relationships (including when `embedding_enabled` is `false`)
- **THEN** `Analysis` renders `Search Matches` (and surfaces `not_enabled` neural status cleanly without throwing when embeddings are disabled), projects the matched 2-hop `pathSearch` neighborhood into `Relationship Graph` using strictly non-safety palette tokens (`red`, `amber`, `green` reserved for vehicle safety badges), cites `Recorded State Fields` (`SkgTriple` assertions with `indexedRevision`/`kvRevision` and submission provenance metadata), and exposes zero vehicle actuation affordances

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

### Requirement: Conventional keyboard traversal, WAI-ARIA tablist navigation, focus management, and character-key shortcut gating
The `ui/src/lib/` stores, hotkey controller, styles, and workspace components SHALL preserve native `Tab`/`Shift+Tab` focus order (never toggling `Lights-Out`), expose a labeled `Lights-Out` button and non-conflicting shortcut (`OQ1`), implement a single-stop WAI-ARIA `tablist` with `tabpanel` links and focus recovery in `Fleet` (`OQ3`), allow disabling global character-only shortcuts with synced hints (`OQ2`), and maintain `aria-current="page"` and unobstructed `:focus-visible` outlines.

#### Scenario: Tab and Shift+Tab traverse controls in logical order without toggling Lights-Out
- **WHEN** an operator presses `Tab` and `Shift+Tab` from page entry, across toolbar controls, and immediately after pointer focus on `TacticalCanvas`, `BenchWorkspace` oscilloscope, or `CortexWorkspace` Sigma host, and then triggers `Lights-Out` via its button or dedicated shortcut (`L`)
- **THEN** `Tab` and `Shift+Tab` move focus forward and backward through mounted controls without mutating `viewportStore.lightsOut`, while the `Lights-Out` button and dedicated shortcut toggle `lightsOut` deterministically with synchronized shortcut labels

#### Scenario: Fleet inspector tablist enforces single tab stop, arrow navigation, panel associations, and focus recovery
- **WHEN** keyboard focus enters the `Fleet` inspector `role="tablist"`, presses `ArrowRight`, `ArrowLeft`, `Home`, `End`, and `Tab`, and a focused control inside the active `role="tabpanel"` later unmounts on entity or fault changes
- **THEN** strictly the active `role="tab"` has `tabindex="0"` (`-1` on inactive tabs), arrow/home/end keys cycle tabs with matching `aria-selected` and `aria-controls`/`aria-labelledby` panel links, `Tab` advances directly into panel content, and unmounting a focused panel child restores focus to the active tab

#### Scenario: Global character-key shortcuts can be disabled and never fire inside editable controls
- **WHEN** keys fire inside `<input>`, `<textarea>`, `<select>`, `[contenteditable]`, or ARIA editable/slider widgets, or the operator disables character-only shortcuts via the topbar toggle and presses character keys (`G`, `D`, `B`, `K`, `M`, `L`, `1`–`9`, `T`, `C`, `H`) versus `Escape` or pointer buttons
- **THEN** editable and widget targets never trigger global hotkeys, disabling character shortcuts suppresses all single-character hotkeys and hides inactive `<kbd>` / `[X]` hints from visible and accessible labels while keeping pointer controls and `Escape` untether active, and re-enabling restores them

#### Scenario: Workspace switches preserve predictable focus, programmatic active state, and unobstructed focus visibility
- **WHEN** the operator switches across `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` via topbar navigation buttons, cross-workspace jump buttons, or enabled hotkeys (`G`, `D`, `B`, `K`) and traverses controls with `Tab`
- **THEN** strictly the active workspace button exposes `aria-current="page"`, focus lands on a predictable mounted element rather than `document.body` when outgoing controls unmount, and focused elements display a high-contrast `:focus-visible` ring unobstructed by headers, toolbars, or HUD overlays

### Requirement: Session-scoped Diagnostics parameter draft and Analysis investigation continuity across workspace switches
The `+page.svelte` shell, `WorkspaceShell.svelte`, `tuning-rack.ts`, `BenchWorkspace.svelte`, `ui/src/lib/cortex/`, and `CortexWorkspace.svelte` modules SHALL preserve per-vehicle Diagnostics parameter drafts (`{ entityId, domain, baselineSource, baseline, staged }`, `1..=254` canonical 6-part IDs) and Analysis query, tier, results, provenance, and inspection context across workspace switches with stale-result refusal, unavailable-entity explanations, and zero navigation actuation.

#### Scenario: Diagnostics staged parameter values, baselines, and per-vehicle reverts survive workspace and vehicle switches without actuation
- **WHEN** an operator in `Diagnostics` adjusts `Heading P Gain` (`3.20 -> 3.30`, `1 staged`) on `UXS #1` and a distinct parameter on `UXS #2`, switches through `Fleet` and `Vehicle`, returns to `Diagnostics` across `UXS #1` and `UXS #2`, clicks `Revert Draft` on `UXS #1`, and switches workspaces again
- **THEN** each vehicle's staged value, baseline, `baselineSource`, and staged count survive in strict isolation, reverting `UXS #1` clears only `UXS #1` (`0 staged`) while preserving `UXS #2`'s draft across subsequent switches, and zero parameter-write or actuation calls fire during workspace or entity navigation

#### Scenario: Removed, invalid, poisoned, and non-commandable entities never inherit drafts and explain unavailable state
- **WHEN** `UXS #1` holds a staged `Diagnostics` draft and `viewportStore.selectedEntityId` transitions to an `ExternalContactEntityState`, a `generic` SKG node, a removed/unindexed canonical entity ID (`selectedEntity === null`), or `UXS #1` after an `ENTITY_STATES` `poisoned` / `delete` frame or domain change
- **THEN** non-vehicle, invalid, removed, and `poisoned` selections never inherit another entity's draft or expose editable tuning/apply controls, `Diagnostics` renders an explicit explanation for the unavailable or non-commandable entity, and existing commandability guards remain intact

#### Scenario: Analysis query, tier, results, provenance, and inspection context survive workspace round trips and selection changes
- **WHEN** an operator in `Analysis` selects a retrieval tier, enters query text, views completed ranked hits, 2-hop `pathSearch` causal subgraph, and grounded triple citations scoped to `UXS #1`, switches to `Fleet`, selects `UXS #2` (or edits query text without submitting), and returns to `Analysis`
- **THEN** `Analysis` restores the entered query text, active tier, completed hits, causal subgraph, and inspection context while displaying submission provenance (`submittedQuery`, `submittedTier`, `scopeEntityId`) that distinguishes results captured for `UXS #1` from the newly selected `UXS #2`

#### Scenario: Overlapping and navigation-spanning Analysis searches enforce stale-result refusal and defined return status
- **WHEN** an operator starts an `Analysis` search scoped to `UXS #1` and switches workspaces before or while a newer search or explicit cancel occurs across deterministic out-of-order network completions
- **THEN** older completions never overwrite a newer search, attach hits or subgraph edges to the wrong query or vehicle, or mutate `Fleet`/`Vehicle` selection while away, and returning to `Analysis` renders a defined `running`, `completed`, `cancelled`, or `error` state

### Requirement: Diagnostics sample baseline provenance, exact numeric staging, and non-actuating offline readiness
`tuning-rack.ts` and `BenchWorkspace.svelte` SHALL default `Parameter Drafts (Local Sample Only)` closed with count and baseline badges visible (operator-expandable/collapsible even with drafts while preserving per-vehicle edits) so live health leads, distinguish `"domain-default"` from `"vehicle-reported"` baselines, state edits are local-only, pair numeric inputs with sliders (`OQ1`) and diff summaries, explain unavailable apply, and emit zero commands (`OQ2`).

#### Scenario: First-view Diagnostics rack identifies sample domain defaults and plain-language local-only staging before editing
- **WHEN** an operator selects a commandable `VehicleEntityState` (`UXS #<sysid>`) and opens `Diagnostics` (both at `0 staged` and when returning with `> 0` staged edits, or when a test fixture seeds `baselineSource: "vehicle-reported"`) and expands or collapses `bench-tuning-toggle`
- **THEN** `Diagnostics` leads with `Controller & Link Health`, full-width `Live Telemetry Charts`, and `Vehicle Event & Status Log` while `bench-tuning-toggle` defaults closed (`aria-expanded="false"`) with `"SAMPLE DOMAIN DEFAULTS"` (or `"VEHICLE-REPORTED BASELINE"`) and staged-count badges visible, and lets the operator expand or collapse freely even when drafts exist while preserving per-vehicle edits
- **AND** expanding the disclosure states in plain language without ADR/milestone/UDP jargon that editing creates a local draft only and cannot change the vehicle, and shows each parameter's baseline, value, units, and `[min, max]`/`step` bounds

#### Scenario: Exact numeric entry and range sliders enforce shared bounds, increments, and validation feedback without hotkey capture
- **WHEN** an operator expands `Parameter Drafts` and enters exact numeric values (in-range step-aligned, out-of-bounds, off-step, and non-numeric/empty) alongside dial/slider `<input type="range">` controls while character shortcuts are enabled
- **THEN** valid numeric entries and slider drags stage identical step-aligned values and deltas without firing single-character hotkeys, invalid/out-of-bounds/off-step entries follow the approved `OQ1` validation contract with visible bounds/step feedback, and `Revert Draft` clears both staged diffs and transient input state for that vehicle

#### Scenario: Edited parameters surface a target-vehicle baseline-to-draft summary, nearby unavailable-apply explanation, and zero outbound commands
- **WHEN** an operator stages edits on `UXS #1`, inspects the change summary and apply footer, switches across `UXS #2`, an external contact, and a `poisoned`/removed entity, and interacts with every tuning control
- **THEN** a compact summary names `UXS #1` (`domain`) and each edited parameter's baseline, draft, delta, and units, nearby text explains that vehicle application is unavailable with zero `"Applied"`/`"Confirmed"` labels, switching preserves per-vehicle `baselineSource` and isolated drafts while withholding non-commandable entities, and zero outbound commands fire (`OQ2`)

### Requirement: Compact desktop viewport layout, persistent safety header, and non-modal Fleet panel controls
`WorkspaceShell.svelte`, `CopWorkspace.svelte`, `FleetFilmstrip.svelte`, `AuthorityBanner.svelte`, and `view-model.ts` SHALL lock desktop `invariant-safety-topbar` to one fixed-height row with concise `"bbops"` branding and deduplicated `Fleet` list/arming status (`0 px` canvas top-offset shift on selection), reveal selected safety status without page scroll at `1024×768` and `1440×900`, avoid focus occlusion or `200%`-zoom clipping/overflow, and preserve non-modal panel focus.

#### Scenario: Selecting a vehicle at 1024x768 and 1440x900 reveals identity, authority, arming, and freshness without page scroll
- **WHEN** `WorkspaceShell` renders in `Fleet` or `Vehicle` at `1024×768`, `1280×720`, and `1440×900` (`100%` zoom) and transitions across unselected standby, selecting a UXS vehicle (`TacticalCanvas`, `FleetFilmstrip` `1`–`9`/click, or `Roster`), and selecting an external COP contact
- **THEN** `invariant-safety-topbar` remains locked to a single fixed-height row (`0 px` topbar height delta and `0 px` `TacticalCanvas` top-offset shift across selections) with concise `"bbops"` visible branding and full release/domain metadata in its tooltip
- **AND** a single fleet switcher renders on `Fleet` (`Roster` collapsed by default so `FleetFilmstrip` leads; `FleetFilmstrip` hidden on `Fleet` while `Roster` is open, with unclipped `ARMED`/`DISARMED` labels and no duplicate `Summary` `Propulsion` row)
- **AND** `TacticalCanvas`, `invariant-safety-topbar`, the active switcher, and the selected vehicle's `UXS #<sysid>`, `ControlAuthority`, `ARMED`/`DISARMED`, and `LIVE`/`LAST KNOWN` freshness appear in-viewport (`window.scrollY === 0`) without document scrolling

#### Scenario: Global safety status stays visible across long content scrolling without obscuring focused controls
- **WHEN** `Fleet` (or another workspace) contains a growing vehicle/contact roster, multiple active fault chips, or long SKG triple lists and the operator scrolls panel/page content and traverses controls with `Tab` / `Shift+Tab`
- **THEN** `invariant-safety-topbar` remains visible in the viewport (`OQ2`) and focused controls maintain unobstructed `:focus-visible` visibility clear of sticky chrome

#### Scenario: Non-modal panel open, close, and resize preserve selection and workspace context with keyboard focus return
- **WHEN** an operator opens, closes, or resizes `Fleet` `Roster` / `Inspector` panels via keyboard (`Enter`/`Space` and `OQ3` `Escape` rules) or pointer across `1024×768` <-> `1440×900` while holding a selected entity, staged `Diagnostics` draft, and `Analysis` session
- **THEN** panels expose non-modal `aria-expanded` and `aria-controls` state (never `aria-modal` unless genuinely modal), closing a panel containing focus returns focus to its toggle control (never `document.body`), a clear control returns focus/view to `TacticalCanvas`, and `selectedEntityId` plus `#40` session state remain intact

#### Scenario: Long names, multiple active faults, empty data, growing rosters, and 200% zoom avoid horizontal overflow and clipped controls
- **WHEN** `WorkspaceShell` renders empty-fleet, multi-fault, growing-roster, and overlong vehicle/contact name fixtures across `1024×768`, `1440×900`, and `200%` zoom (`512×384` and `720×450` effective CSS px)
- **THEN** baseline desktop sizes exhibit zero horizontal document overflow (`documentElement.scrollWidth <= innerWidth`) or control overlap, and `200%` zoom allows vertical scrolling to reach topbar navigation, safety status, workspace stage controls, inspector details, and fleet selection without clipping interactive controls

### Requirement: Guarded Vehicle ControlPanel, LinkTier supervisory collapse, sub-2ms hardware preemption release, and SITL fault lab
`ControlPanel.svelte`, `view-model.ts`, and `actuation.svelte.ts` SHALL guard `sitl-local` `Arm` with a `600 ms` `<host:port>`-disambiguated hold (hiding/blocking on `P1`/`P4`), isolate `>= 36/44 px` `sitl-local` state-aware `Disarm` from `Flight Mode` and `Engage Teleop`, disable non-SITL `Arm`/`Disarm` via `linkTier` with `"Use RC hardware arm switch"`, keep `Hold Position` instant, collapse teleop on `mesh-supervisory`, gate positional SITL lab, latch `P1`/`P4`, and distinguish `#77` states.

#### Scenario: MeshSupervisory LinkTier collapses continuous velocity pad into discrete supervisory buttons
- **WHEN** a selected commandable UXS vehicle reports `linkTier === "mesh-supervisory"` (or transitions from `"mesh-high-rate"` to `"mesh-supervisory"` mid-session)
- **THEN** `ControlPanel.svelte` hides/disables the `10–30 Hz` velocity pad (`#84`), ceases any active velocity nudge timer immediately, and presents discrete `1 Hz` supervisory controls (prominent instant `Hold Position`, visually separated `Flight Mode` buttons, and disabled `Arm`/`Disarm` with visible `"Use RC hardware arm switch"` reason)

#### Scenario: DirectCrsfOverride or McuFailsafe transition immediately zeroes teleop sticks and requires explicit re-engagement
- **WHEN** an operator streams teleop nudges (`"Manual control active · Esc to release"`, unmodified `Escape` releasing once even inside `#sitl-lab-drawer` while preserving drawer close and `padEl` movement-key scope) and encounters `P1` `direct-crsf-override`, `P4` `mcu-failsafe` (`P0` retired), `link_lost`, or `observation_timeout` before `link_lost` with a `pending` command and `#77` ACK, then `P2` recovery
- **THEN** `P1`, `P4`, and `link_lost` preemption edges zero sticks, disengage teleop, block `Arm` on all three edges and hide it with focus recovery on `P1`/`P4`, mark `pending` commands `PREEMPTED`, and lead plain-English banners (advertising armed-`P4` emergency `Disarm` strictly on `sitl-local`, zero `P0`), requiring explicit `Engage Teleop` on `P2` return
- **AND** `observation_timeout` before `link_lost` zeros and disengages teleop, requires explicit re-engagement, and preserves discrete command `pending` -> `#77` ACK evidence independently without fabricating `PREEMPTED`
- **AND** under live video, stale telemetry derives its action list from the `Arm`, `Hold Position`, mode, and `Disarm` button conditions (link tier, preemption, pending submission, signing, and armed state: `"controls locked"` when empty, else `"manual control locked"` naming only enabled actions)

#### Scenario: Eligible Arm requires 600 ms target-named hold, preempted Arm hides cleanly, Disarm isolates in a state-aware hazard slot, and flight modes separate from manual teleop
- **WHEN** an operator exercises `ControlPanel.svelte` across unique and colliding `<host:port>` vehicles on `sitl-local` (disarmed `P2`/`P3`, `link_lost` on `P2`, `P1`/`P4`, `Rover`, `SurfaceBoat`, grounded `Quadcopter` with `alt <= 0.5 m` and 3D speed `<= 0.2 m/s`, and airborne or stale `Quadcopter`s) versus non-`sitl-local` links (`direct-bench`, `mesh-high-rate`, `mesh-supervisory`)
- **AND** the operator tests pointer, `Space`, and `Enter` presses across `hold <-> instant` transitions, early release, touch slide-outside under implicit capture, blur, `Escape`, target replacement, `sitl-local -> non-SITL` link-tier transitions, and preemption
- **THEN** passing `linkTier` to `deriveControlButtonEnablement` disables `Arm` (when not hidden by `P1`/`P4`) and `Disarm` on non-`sitl-local` links (keeping `sitl-local` `link_lost` distinct from hardware tier), renders `"Use RC hardware arm switch"` (`data-testid="control-arm-switch-reason"`, `title`, `aria-describedby`), omits `"Arm"`/`"Disarm"` from `enabledLabels`, and fails non-SITL `sendDiscreteCommand` `arm`/`disarm` locally (`403`, `0` HTTP requests)
- **AND** on `sitl-local`, each press binds to its starting target and action so a guarded press owns its release and synthesized click across `hold <-> instant` transitions, cancellation, completion, and target replacement, while only a fresh instant press still eligible and instant at dispatch clicks through
- **AND** eligible `sitl-local` `Arm` (`"Hold to Arm <targetTag>"`) and guarded `sitl-local` `Disarm` (`"Hold to Disarm (Cuts Motors)"`) prevent native key activation (including repeats), ignore repeat starts, and animate visible progress fill independently (including under `prefers-reduced-motion`) with one cancellable `600 ms` deadline
- **AND** guarded holds cancel with `0` requests on early release, initiating pointer moving outside the button under touch capture, blur, `Escape`, target or non-SITL tier switch, or authority loss, while `link_lost` blocks `Arm` and `P1`/`P4` hides and blocks `Arm` with focus recovery
- **AND** `Disarm` sits in a dedicated hazard slot (`>= 36 px` desktop, `>= 44 px` coarse pointer, separated from mode/teleop controls) classifying `sitl-local` `Rover`, `SurfaceBoat`, and fresh-pose grounded `Quadcopter`s as instant `"Disarm"` and other `sitl-local` `Quadcopter` states as `600 ms` `"Hold to Disarm (Cuts Motors)"` without `20 Hz` DOM thrash
- **AND** `Hold Position` and `Escape` release stay prominent and instant, and `Flight Mode` separates visually from `Manual Velocity Teleop` with zero overflow at `1024×768`, `1440×900`, `200%` zoom, and `390×844`

#### Scenario: Indeterminate COMMAND_ACK timeout surfaces commit_unknown status without UI auto-retry while SITL lab stays gated to sitl-local
- **WHEN** a discrete command (`sitl-local` `Arm`, `Disarm`, or `Hold Position`) times out without `#77 COMMAND_ACK` (`commit_unknown`), and the operator exercises `ControlPanel.svelte` across `sitl-local` (`350 ms Blackout`, `1`/`0` CRSF toggle, `Apply Current`) versus non-SITL (`direct-bench`, `mesh-high-rate`, `mesh-supervisory`) vehicles and switches to `Diagnostics`
- **THEN** `ControlPanel.svelte` renders `Command acceptance unknown. Vehicle state is shown separately.` naming the target vehicle (`<host:port>` on collision) without re-sending, gates `SITL Fault & Current Lab` strictly to `sitl-local` emitting explicit `1`/`0` CRSF toggle payloads, fires zero actuation from unengaged `#41` hotkeys, and keeps `Diagnostics` drafts local

#### Scenario: Vehicle state updates alongside unknown command acceptance and attributable ACK renders COMMAND ACCEPTED
- **WHEN** a fresh disarmed heartbeat arrives while a `Disarm` command is in `commit_unknown`, and separately when an attributable accepted `#77 COMMAND_ACK` (`ackResult === 0`) resolves a command to `confirmed`
- **THEN** live vehicle state displays disarmed while the unacknowledged `Disarm` command remains explicitly `commit_unknown` without promising eventual confirmation, and the ACK-resolved command renders `COMMAND ACCEPTED` with the disambiguated target vehicle identity on collision

#### Scenario: Historical heartbeat confirmation is not relabelled as ACK acceptance
- **WHEN** `ControlPanel.svelte` renders a persisted `confirmed` command entity whose `uxs.command.ackresult` is not `0` (such as `-1` with heartbeat-reconciled detail)
- **THEN** it renders `CONFIRMED` together with the stored evidence `detail`, and does not relabel the row as `COMMAND ACCEPTED`

### Requirement: MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
`ui/src/lib/viewport/` and `TacticalCanvas.svelte` SHALL mount `MapLibreAdapter` (`maplibre-gl` + `pmtiles`, `BSD-3-Clause` in `THIRD_PARTY_NOTICES`) inside `.viewport-surface` beneath `.safety-hud-canvas` with zero `ViewportAdapter` optics hooks, supporting `globe`/Mercator projection, `.pmtiles` (`terrarium` DEM), `EPSG:3857` OGC Tiles/WMTS/WMS, and `CRS84` GeoJSON while rejecting `WorldCRS84Quad`-only WMTS and falling back to `NedGridAdapter`.

#### Scenario: OGC source builders normalize WebMercatorQuad, WMS EPSG:3857, and CRS84 GeoJSON while rejecting WorldCRS84Quad-only WMTS
- **WHEN** `ui/src/lib/viewport/` builds MapLibre source/layer specifications from `/tiles/manifest.json` `.pmtiles` archives, `WebMercatorQuad` (`EPSG:3857`) OGC API – Tiles (vector `MVT` and raster/`terrarium` DEM), `{bbox-epsg-3857}` WMS, `EPSG:3857` WMTS, `CRS84` `[lon, lat, altEllipsoid]` OGC API – Features / CS API Part 1 GeoJSON (`Systems`, `Deployments`, `SamplingFeatures` viewing-frustum / viewing-sector footprints), and a `WorldCRS84Quad`-only (`EPSG:4326`) WMTS endpoint
- **THEN** `.pmtiles` and `EPSG:3857` OGC sources emit deterministic MapLibre style descriptors, `CRS84` `[lon, lat, altEllipsoid]` coordinates translate cleanly against `[lat, lon, altM]` viewport points without mutating `skg.svelte.ts` / `telemetry.svelte.ts`, and `WorldCRS84Quad`-only (`EPSG:4326`) WMTS inputs fail closed with an explicit unsupported-CRS error

#### Scenario: MapLibreAdapter mounts beneath the safety HUD and falls back cleanly to NedGridAdapter when WebGL2 is unavailable
- **WHEN** `TacticalCanvas.svelte` mounts in a WebGL2-capable browser with `/tiles/manifest.json` offline `.pmtiles` versus in `jsdom` or a browser context where WebGL2 creation is unavailable, and subsequently unmounts
- **THEN** WebGL2 environments mount `MapLibreAdapter`'s `<canvas>` inside `.viewport-surface` strictly below `.safety-hud-canvas` (keeping reserved `red`/`amber`/`green` safety HUD rendering untouched above it) and release the map WebGL context on unmount, while WebGL2-unavailable environments run on `NedGridAdapter` with zero unhandled exceptions or `pageerror` faults

### Requirement: Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
`ui/src/lib/viewport/`, `viewport.svelte.ts`, and `TacticalCanvas.svelte` SHALL clamp surface entities to terrain/MSL, report `Quadcopter` `AGL` strictly when DEM data is loaded (never fabricated `0 m`), compute pitch-compensated `screenCourseRad` across `0°..60°` tilt, fit all eligible positioned entities (`<= 4 px/m`) once on initial arrival absent camera intent, expose `"Show fleet"`, tether, Chase, Cockpit, `35° Tilt`, and North-Up, and sync `#...` camera hashes.

#### Scenario: Terrain clamping, DEM-gated AGL clearance, and pitched world-course projection preserve multi-domain geodesy invariants
- **WHEN** `Quadcopter`, `Rover`, `SurfaceBoat` (with cross-current crab split), and external contact points project across `WGS-84 <-> CRS84 <-> NED <-> screen-space` under `0°`, `35°` oblique, and `60°` chase/cockpit camera pitches both with `terrarium` DEM elevation loaded and without DEM elevation
- **THEN** `WGS-84`, `CRS84`, `NED`, and screen projections satisfy round-trip parity within floating-point tolerance, `Rover` and `SurfaceBoat` clamp to surface elevation while `Quadcopter` reports `altMsl - terrainElevationM` `AGL` only when DEM data is present (falling back to explicit relative/`AGL N/A` labeling when absent), and `screenCourseRad` aligns glyph and crab vectors with projected horizontal world-course steps across all camera pitches

#### Scenario: First-data fleet auto-fit frames initial positions once without overriding manual pan/zoom/tether or URL camera hashes and Show fleet re-frames on demand
- **WHEN** `TacticalCanvas` finishes layout measurement and initial vehicle/contact positions (including wide `25 km` spreads in a `1024 px` window) arrive on an empty or non-camera URL hash (`""` or `#mode=pilot&sel=...`) versus after manual drag/wheel-zoom/tether, SSE director camera verbs, or `#cam=`/`#ned=` (including `#ned=0,0,4,0`)/`#tether=` hashes, and the operator later clicks `"Show fleet"` and restores the settled URL
- **THEN** initial arrival without prior camera intent fits the projected extent of every visible positioned vehicle and anchored contact inside the measured padded viewport once using at most `4 px/m`, keeping an empty URL hash `""` clean and leaving the map stationary across subsequent vehicle motion
- **AND** prior manual pan/zoom/tether or explicit `#cam=`/`#ned=`/`#tether=` URL camera hashes suppress initial auto-fit, while clicking `"Show fleet"` releases any camera tether (preserving `selectedEntityId`), fits every eligible point inside usable padded bounds (including wide `25 km`+ extents), and preserves those bounds after restoring the settled `#cam=`/`#ned=` URL hash

#### Scenario: Chase, Cockpit, Oblique, North-Up, and camera/layer URL hash handoff round-trip losslessly and sanitize malformed fragments
- **WHEN** an operator toggles entity tether, `Chase` lock, `Cockpit` lock, `35° Tilt` (`Oblique` `35°`), `North-Up` (`0°`), free-camera pan/zoom/bearing/pitch, and active COP/map layers, serializes the state to a `#...` URL hash and hydrates a fresh store (and separately parses malformed coordinates, out-of-range pitches/bearings, or unknown layer tokens)
- **THEN** canonical defaults serialize to `""` preserving existing `M2` hash compatibility, non-default camera pose, follow mode (`chase`/`cockpit`), tracked entity ID, and active layers round-trip losslessly without per-`rAF` `history.replaceState` churn, manual map drag releases tether/follow lock cleanly, and malformed hash parameters clamp or fall back safely to canonical defaults without throwing

### Requirement: Canonical cop.* contact reconciliation, TTL-bounded rAF dead-reckoning, viewshed rendering, and honest staleness UX
`skg.svelte.ts`, `view-model.ts`, `TacticalCanvas.svelte`, and `AuthorityBanner.svelte` SHALL parse all 11 `cop.*` predicates onto `ExternalContactEntityState` (excluding them from `commandableVehicles`), evaluate staleness strictly from `observedAt` (`phenomenonTime`) vs `ttlSec`/`stale`/`expiresAt`, dead-reckon fresh moving contacts in `rAF` up to `ttlSec` (never static or `tak:*` contacts), and render viewsheds and faded `STALE` badges in non-safety hues with zero actuation controls.

#### Scenario: Moving external contact smoothly dead-reckons within TTL, freezes with stale symbology past TTL, and preserves phenomenonTime vs resultTime
- **WHEN** `ENTITY_STATES` delivers a moving `air-traffic` or `maritime-ais` contact (`observedAt`, later `resultTime`, `ttlSec = 10`, `course = 90`, `speedMps = 20`, and `viewshed` polygon) alongside a static `geofence` and a `tak:lab` responder across `now < observedAt`, `[0, 10 s]`, and `now > observedAt + 10 s`
- **THEN** the moving contact clamps future-skewed `dt` to `0`, advances eastward by `speedMps * dt` inside `[0, 10 s]`, freezes at the `10 s` position with faded styling and a `STALE` badge past TTL despite recent `resultTime`, static and `tak:lab` contacts never extrapolate, viewsheds use non-safety hues, and `getCommandableVehicle` returns `null`

### Requirement: Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
`ui/src/lib/viewport/optics/`, `viewport.svelte.ts`, `hotkeys.ts`, and `TacticalCanvas.svelte` SHALL run clean-room GLSL ES 3.00 optics (`normal`, `nvg`, `flir` ramps, `noir`, `500 ms` normal-motion cross-fade settling on the first reduced-motion frame, `contrast`/`gain`) inside `.viewport-surface` (basemap, NED grid, or aspect-preserving `<video>`), keeping `.safety-hud-canvas` safety hues and panels invariant, binding `O`/`Shift+1..4`, syncing `#...` hashes, and falling back safely.

#### Scenario: Optics uniform cross-fade state machine and luminance ramps compute deterministic transitions and clamp bounds
- **WHEN** `OpticsCrossfadeMachine` transitions across `normal`, `nvg`, `flir` (`white-hot`, `black-hot`, `ironbow`), and `noir` (including mid-transition retargeting) under normal motion versus reduced motion (including a same-timestamp `step`) with `contrast` and `gain` adjustments (`0.5..2.0`, plus out-of-range/non-finite sanitization)
- **THEN** normal motion advances `intensity` monotonically along the `500 ms` smoothstep ramp (`0 -> 1`, reversing cleanly on mid-fade return) while reduced motion settles directly on the target on the first frame (including a same-timestamp `step`), both set `active === false` once settled on `normal` to stop idle blits, and BT.601 luminance ramps and `contrast`/`gain` clamping evaluate deterministically

#### Scenario: WebGL2 optics pass isolates .viewport-surface from .safety-hud-canvas and degrades safely without WebGL2 or on tainted video
- **WHEN** `TacticalCanvas.svelte` activates `nvg`, `flir`, and `noir` presets over MapLibre basemap, NED grid, or a playable `<video>` surface (including `texImage2D` `SecurityError` on playable media and zero-WebGL2 environments) while an armed or faulted UXS vehicle renders on `.safety-hud-canvas` alongside `AuthorityBanner`
- **THEN** the optics `<canvas>` mounts strictly inside `.viewport-surface` (`z-index: 1`) beneath `.safety-hud-canvas` (`z-index: 2`) and filters only `.viewport-surface` pixels while leaving `#ef4444`/`#f59e0b`/`#22c55e` HUD colors and Svelte panels invariant
- **AND** `texImage2D` failure on playable `<video>` scissor-clears the video box transparent so unfiltered video remains visible (whereas signaling/CORS failures report `Unavailable`), WebGL2-absent hosts degrade safely, and unmount disposes GL resources

#### Scenario: Optics hotkeys, compact drawer, and URL hash preserve 1-9 FleetFilmstrip and compact desktop headroom
- **WHEN** an operator presses `O` or `Shift+1..4` (versus unmodified `1`–`9`, editable targets, or disabled character shortcuts), toggles the non-modal `.viewport-toolbar` Optics drawer (`Escape` focus return), and serializes/hydrates non-default optics state through `#...` URL hashes
- **THEN** unmodified `1`–`9` keep selecting `FleetFilmstrip` entities, `O` cycles optics and `Shift+1..4` jumps to presets `1`–`4` when shortcuts are enabled on non-editable targets, non-default `optics`/`ramp`/`contrast`/`gain` values round-trip while defaults serialize to `""`, and `1024×768`/`200%` zoom keep zero overflow or range-ring occlusion

#### Scenario: Full-surface and non-full-bleed surfaceSlot video elements preserve native aspect ratio and bounding boxes across Normal, NVG, FLIR, and Noir optics
- **WHEN** a caller mounts either a full-surface `object-fit: contain` `<video>` (`16:9` inside a non-`16:9` viewport) or a non-full-bleed inset `<video>` box alongside a basemap canvas inside `TacticalCanvas`'s `surfaceSlot` across `normal`, `nvg`, `flir`, and `noir` presets
- **THEN** `OpticsSurfaceRenderer` preserves both the `<video>` element's CSS bounding box and its native `videoWidth / videoHeight` aspect ratio with opaque letterbox framing without stretching across the full optics canvas
- **AND** active optics retain the inset backdrop pass so uncovered basemap pixels around a non-full-bleed `<video>` are filtered while suppressing map grid lines above a full-surface `<video>`

### Requirement: Screen-space contact reticle, range/bearing callouts, and scale-aware LOD/density declutter overlay
`ui/src/lib/viewport/reticle-lod.ts`, `viewport.svelte.ts`, and `TacticalCanvas.svelte` SHALL project tracked `uxs.*` and `cop.*` positions in `rAF` into frustum-culled 2D reticles, range/bearing callouts, and viewsheds with `< 3 km`/zoom LOD and `0–100%` AABB occlusion declutter (protecting selected, tethered, and `error`/`warning` ownship), and collapse domain, layer, declutter (`All labels`/`Key labels`/`Minimal labels`), and `35° Tilt` controls into non-modal `Layers & View`.

#### Scenario: Distance and zoom LOD thresholds switch between articulated close-range silhouettes and compact distant symbols with frustum culling
- **WHEN** `reticle-lod.ts` evaluates tracked `Quadcopter`, `Rover`, `SurfaceBoat`, and external `cop.*` contacts across close range (`< 3000 m`), boundary (`3000 m`), far range (`> 3000 m`), wide zoom (`< 0.08 px/m`), and off-screen frustum positions
- **THEN** off-screen entities are frustum-culled (`visible === false`, zero draw/hit entries), entities at `< 3000 m` and `>= 0.08 px/m` resolve to `articulated` LOD (silhouette, velocity/crab vectors, corner-bracket box, range/bearing callout), and entities at `>= 3000 m` or `< 0.08 px/m` swap to `compact` symbols while keeping fault halos

#### Scenario: Unified 0-100% density declutter and AABB occlusion culling protect selected and faulted ownship while syncing H and URL hash
- **WHEN** dense `uxs.*` vehicles (including selected and faulted `P4`/`P1` vehicles) and `cop.*` contacts are evaluated across `0%`, `50%`, `75%`, and `100%` density while exercising `.viewport-toolbar`, non-modal `Layers & View` (`Vehicle Domains`, `Map Layers`, `Basemap & OGC Layers`, `Label Declutter`, `Camera Tilt`), slider, `[H]`, `Tab`, and `Escape`
- **THEN** `.viewport-toolbar` keeps camera actions and drawer toggles on one row with complete tooltips and accessible names (gating shortcut hints on `characterShortcutsEnabled`), while the collapsed `Layers & View` toggle exposes `aria-expanded` and `aria-controls` and opening it in natural `Tab` order shows current filter, density, and `35° Tilt` selections (`zero` `aria-modal`)
- **AND** `All labels` (`none`), `Key labels` (`minimal`), and `Minimal labels` (`tactical`) map monotonically to `0%`, `50%`, and `100%` density while protecting selected/tethered/`error`/`warning` ownship, `[H]` and `#declutter=...` round-trip unchanged, and `Escape` closes `Layers & View` and focuses its toggle without clearing camera tether

#### Scenario: Ownship-relative map separation prefixes shown callouts and preserves reference ownship telemetry at reduced detail
- **WHEN** `TacticalCanvas.svelte` and `reticle-lod.ts` evaluate positioned ownship `uxs.*` vehicles (stopped Vehicle A, moving Vehicle B, and colliding `<host:port>` `sysid` peers) and external `cop.*` contacts (`originLla` anchored and unanchored) across camera-center reference, selecting Vehicle A or B, and tethering Vehicle A while Vehicle B is selected across `0..100%` declutter density
- **THEN** resolving the positioned ownship reference (`tetheredEntityId ?? selectedEntityId`) once supplies `rangeBearingLabel: ""` on that reference ownship (omitting self-referential `0m 000°` with a 2-line `height: 27` AABB, zero empty backing, and visible callsign plus steady speed/altitude telemetry even at `>= 50%` reduced detail)
- **AND** separation lines shown under existing `< 3 km`/zoom LOD and `0–100%` density/AABB rules on relative positioned vehicles and anchored contacts render `from #<sysid> · <range> <brg>°` (`from #<sysid> (<host:port>) · <range> <brg>°` on collision) sized before Pass 1 culling, while camera-center and unanchored-contact fallbacks remain unprefixed `<range> <brg>°`

### Requirement: Tactical geo-whiteboard overlays, SSE viewport director consumer, and compact Copilot drawer
`skg.svelte.ts`, `viewport.svelte.ts`, `ui/src/lib/director/`, `WhiteboardTools.svelte`, `CopilotPanel.svelte`, and `TacticalCanvas.svelte` SHALL parse `cop.annotation.*` onto `AnnotationEntityState` (never `commandableVehicles`), toggle `"annotations"` in `COP_LAYERS` with empty default hash, render annotations in non-safety hues, dispatch validated SSE director verbs, and mount compact non-modal drawers preserving `1024×768` / `200%` layout and hotkey isolation.

#### Scenario: Whiteboard annotations render in non-safety hues, SSE director verbs update viewport state, and compact drawers stay overflow-free
- **WHEN** `ENTITY_STATES` delivers `cop.annotation.*` entities, `WhiteboardTools.svelte` draws and saves/deletes an annotation, `GET /cop/director/events` emits valid viewport verbs plus malformed/actuation payloads, and `CopilotPanel.svelte` opens offline and online at `1024×768` and `200%` zoom
- **THEN** annotations populate `skgStore.annotations` (never `commandableVehicles`) and render in non-safety hues under `"annotations"`, valid SSE verbs update `viewportStore` while bad/actuation payloads drop safely, drawer inputs block single-character hotkeys, offline copilot disables cleanly, and `1024×768` / `200%` stay overflow-free with `Escape` focus return

### Requirement: Non-extrapolated TAK responder rendering, provenance badges, and clock-skew freshness indicators
`ui/src/lib/stores/skg.svelte.ts` and COP views SHALL reconcile `bbops-cop` contacts (`<org>.<platform>.situational.cop.contact.<slug>`, `cop.provenance.network = "tak:<server-slug>"`) at last-known WGS-84 coordinates without dead reckoning, show `tak:<server-slug>` provenance, callsign, `cop.contact.type`, timestamps, uncertainty, and `live` (`now < expiresAt`) vs `stale` (`now >= expiresAt`) or `degraded` status, prune on `delete`, and exclude TAK contacts from `commandableVehicles`.

#### Scenario: TAK responder and marker contacts render last-known positions, enforce expiry boundaries, and prune on eviction without entering vehicle selectors
- **WHEN** `ENTITY_STATES` delivers `put` frames for `tak:lab` contacts (`<org>.<platform>.situational.cop.contact.<slug>`) covering `now < expiresAt`, `now == expiresAt`, `now > expiresAt` (including a clock-corrected update arriving already past `expiresAt`), and future-skewed `cop.feed.status = "degraded"`, followed by a `delete` frame from `projection.MutationClient.Delete` eviction
- **THEN** `skgStore.externalContacts` exposes each contact at its exact last-known coordinates with zero dead-reckoning drift, displays `"live"` only while `now < expiresAt` (`"stale"` at and after `expiresAt`, `"degraded"` while future-skewed before clamped expiry), removes the evicted contact on `delete`, and returns `null` from `getCommandableVehicle` with zero actuation controls shown

### Requirement: Allowlist dead reckoning with bounded prediction horizons and default responder non-extrapolation
`skg.svelte.ts` and `AuthorityBanner.svelte` SHALL allowlist dead reckoning (`air-traffic` `30 s`, `maritime-ais` `60 s`, non-responder/non-`tak:*` `csapi-system` `30 s`, capped at `min(ttlSec, maxHorizonSec)`), block `"responder"`, static, and untyped extrapolation, and expose source and freshness without vehicle authority badges.

#### Scenario: Moving contacts stop extrapolating at bounded prediction horizons and responders never extrapolate
- **WHEN** `skg.svelte.ts` and `AuthorityBanner.svelte` evaluate long-TTL (`300 s`) `air-traffic` and `maritime-ais` tracks across skew, horizon, and expiry alongside TAK and non-TAK `"responder"`, static, and untyped contacts
- **THEN** `air-traffic` stops extrapolating at `30 s` and `maritime-ais` at `60 s` (position held, freshness `"live"` until TTL, then `"stale"`), responders, static, and untyped contacts never extrapolate, and `AuthorityBanner` shows source and freshness without authority badges

### Requirement: Attitude-gated ControlPanel frame selection, single host+browser Bench Gate 4 qualification, and operator runbook
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL resolve `hasAttitude` from live `WS #1`/`WS #2` pose state and disable `Body NED` (reverting to `Local NED`) while `!hasAttitude`, keep `Arm` (visible while `P2`, hidden on `P1`/`P4`) and `Disarm` disabled on `direct-bench` with `"Use RC hardware arm switch"` while keeping instant `Hold Position` wire-`DENIED` checks available on disarmed `P2`/`P3`/`P4`, and qualify in `ui/e2e/bench-gate4.spec.ts` and `docs/BENCH_GATE4_RUNBOOK.md`.

#### Scenario: Pre-EKF direct-bench vehicle disables Body NED, surfaces live bursts, and displays wire DENIED cleanly in browser E2E
- **WHEN** headless Chromium connects via the existing Playwright stack fixture with pose-less `direct-bench` bench inputs (`#0` + `#1` + `#253` only, disarmed, `clock_sync_locked`, `companion_trunk_healthy`, `companion-teleop`), triggers RC-override (`P1`) and trunk-pull (`P4`) bursts, and issues a discrete command answered with wire `MAV_RESULT_DENIED`
- **THEN** the UI renders `Bench`, domain, `Clock: LOCKED`, `Trunk: OK`, gated disarmed `P2` authority (`"Manual mode selected · disarmed"` with `P2 CompanionTeleop` in tooltip/`data-authority`), mode, and `DISARMED` without `LINK LOST`, and disables `Body NED` on `Local NED`
- **AND** it renders disabled `"Hold to Arm UXS #1"` and disabled `"Disarm"` with visible `"Use RC hardware arm switch"` while `P2` is active, hides `Arm` during `P1` and `P4`, surfaces plain-English `P1`/`P4` bursts, displays `REJECTED` (`MAV_RESULT_DENIED`) on instant `Hold Position` without mutating state, and logs zero console or page errors

### Requirement: ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL read holdoff remaining time solely from `GET /control/status` on admission, selection, reconnect, and `link_restored` events, use heartbeat `clock_sync_locked` for clock lock, gate signed motion controls (keeping eligible stops open and non-SITL `Arm`/`Disarm` disabled with `"Use RC hardware arm switch"`) until warmup/clock lock clear, and qualify signed C2 and `sitl-local` `Disarm`/`Hold to Arm` in `ui/e2e/mavlink-signing.spec.ts`.

#### Scenario: Signed ControlPanel enforces single-source warmup and clock-sync gating in Vitest and live signed Chromium E2E while keeping eligible stop controls available
- **WHEN** `ControlPanel.svelte` and `actuation.svelte.ts` open before first vehicle admission, admit or select a signed vehicle (`direct-bench` and `sitl-local`) during 5-second warmup, refresh after reconnect or `link_restored`, observe `clock_sync_locked == false` (including dropping mid-teleop), and pass warmup with `clock_sync_locked == true` alongside wrong-key and replay injection
- **THEN** forged and replayed datagrams never corrupt UI state, non-`sitl-local` `Arm`/`Disarm` remain disabled with visible `"Use RC hardware arm switch"` (and direct non-SITL `POST /control/command` `arm`/`disarm` is rejected with `403`), and signed motion controls stay gated until current `GET /control/status` clears warmup and `clock_sync_locked` is `true` (clearing active motion on clock unlock)
- **AND** otherwise eligible instant `Hold Position`, `sitl-local` state-aware `Disarm` (instant on `sitl-local` `Rover`), and `Disengage Teleop` stay available immediately without extra restoration-event fields, while post-warmup controls (including `sitl-local` `600 ms` `Hold to Arm`, mode switches, and non-zero `#84` velocity teleop) enable cleanly with zero console or page errors

### Requirement: Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
`whep.svelte.ts` and workspace views (`PilotWorkspace.svelte`, `CopWorkspace.svelte`, `TacticalCanvas.svelte`, `WorkspaceShell.svelte`, `+page.svelte`) SHALL run zero-dependency `RTCPeerConnection` (`recvonly`) WHEP signaling rejecting `POST`/`DELETE` redirects, requiring validated same-origin `Location` before accepting answers, mounting one status/pause control group per workspace with contact isolation, and separating full-surface `Vehicle` video from 2D map markers.

#### Scenario: WHEP signaling rejects POST and DELETE redirects and requires readable credential-free same-origin Location before accepting answers
- **WHEN** `createVideoStreamStore` negotiates ownship streams (exact `<vkey>`, single-vehicle bare `<sysid>`, duplicate-`sysid` peers against bare `<sysid>`, and unconfigured vehicles) across redirected `POST` or `DELETE` calls, missing, CORS-hidden, credential-bearing, or foreign-origin `Location` headers, valid same-origin `Location` headers, mid-handshake pause/vehicle switches, `Diagnostics`/`Analysis` suspension, and HTTP/CORS/SDP/ICE/track-end failures using test doubles and fake timers
- **THEN** redirected `POST` and `DELETE` requests fail closed without following redirects, and any answer lacking a readable credential-free HTTP(S) `Location` resolved against the configured endpoint and matching its origin closes locally and reports `unavailable` before accepting the answer
- **AND** valid streams transition `connecting -> live`, ambiguous bare-`<sysid>` bindings (`>= 2` peers sharing `sysid`) and signaling/ICE/track failures report `unavailable`, `Fleet <-> Vehicle` switches reuse active `mediaStream`, and `Diagnostics`/`Analysis` close active peer connections

#### Scenario: Pause closes locally immediately and best-effort deletes known validated sessions while keeping one control group per workspace and isolating contacts
- **WHEN** an operator views live full-surface WHEP video in `Vehicle` (wide `map`/`split` and narrow `<= 480 px`), drags/wheels over video, toggles `Show Map`/`Show Video`, resizes across `<= 480 px`, invokes `pause()`, switches across `1`–`9` vehicles and external/poisoned entities, checks `Fleet`, issues `/control/*` actions, and invokes `resume()`
- **THEN** entering full-surface `Vehicle` video clears both map canvases and hit targets, suppresses map rendering, gestures, and map-only controls (recovering focus while keeping `Optics`), and restores map rendering on return
- **AND** `.pilot-mode-label` updates to `Vehicle · Live Video + Horizon Inset` or `Vehicle · Split Horizon + Live Video` above `480 px` and `Vehicle · Live Video` at `<= 480 px`, restoring `Map + Horizon Inset`, `Split Horizon + Map`, or `Vehicle · Map` on return to map
- **AND** `pause()` closes local WebRTC state immediately (`status === "paused"`) and best-effort `DELETE`s (rejecting redirects) any validated session URL without disturbing `0xB1` telemetry or `/control/*` C2, each workspace renders one video control group, external contacts and `poisoned` entities withhold video UI, and `resume()` negotiates a fresh `connecting -> live` stream

#### Scenario: Headless Chromium E2E streams synthetic WebRTC loopback video through Pilot and COP workspaces across Normal, NVG, FLIR, and Noir optics
- **WHEN** headless Chromium opens `bbops` with a loopback `-video-config` WHEP stream for `Quadcopter` (`UXS #1`, `16:9` WebRTC video) alongside unconfigured `Rover` (`UXS #2`) and an external contact, exercises `Fleet` PiP and `Vehicle` full-surface video (including pointer drag) + `Show Map` across `Normal`/`NVG`/`FLIR`/`Noir`, toggles **Pause Video**/**Resume Video**, and checks `1024×768`/`200%` zoom/`390×844`
- **THEN** `UXS #1` streams aspect-preserved `16:9` letterboxed video across `NVG`, `FLIR`, and `Noir` inside `.viewport-surface`, keeping `.safety-hud-canvas` `#22c55e` pixels active in `Fleet` PiP and `Vehicle` `Show Map` while clearing both map canvases and ignoring map drag gestures over full-surface `Vehicle` video under `Live Video + Horizon Inset`, `Split Horizon + Live Video`, or narrow `Vehicle · Live Video` headings
- **AND** **Pause Video** closes locally immediately, issues `DELETE`, and transitions to `Paused` before **Resume Video** restores `Live`, `UXS #2` displays `Unavailable`, the external contact withholds all video/authority UI, and zero console/`pageerror` faults or horizontal overflow occur

### Requirement: Three-step sans/mono typography, control-role grammar, WCAG 2.2 AA Dark and Daylight themes, target sizing, and single-task narrow layout
`colors.css`, `viewport.svelte.ts`, and workspace components SHALL apply a 3-step sans-serif UI scale reserving monospace for numeric telemetry, coordinates, IDs, and `<kbd>`, separate passive badges, `aria-pressed` toggles, tabs, and action buttons, meet `>= 4.5:1` DOM and canvas contrast across Dark and a toggleable Daylight theme (`prefers-contrast`, `forced-colors`, `prefers-reduced-motion`), enforce `>= 24/44 px` targets, and use single-task `<= 480 px` panes.

#### Scenario: Three-step sans/mono hierarchy and four-role visual grammar distinguish labels, numeric readouts, passive badges, off/on toggles, tabs, and actions
- **WHEN** `WorkspaceShell` and `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` render status pills, `aria-pressed` filter and preference toggles (`"false"` and `"true"`), `tablist` tabs, action buttons, live numeric readouts, entity or revision IDs, and `<kbd>` keycaps
- **THEN** UI headings, labels, status copy, and prose resolve to system sans-serif along the 3-step scale (`>= 12 px`) while numeric telemetry, coordinates, IDs, and `<kbd>` keycaps resolve to tabular monospace
- **AND** passive status badges carry non-interactive borders without button hover styling, `aria-pressed="false"` toggles retain a solid resting border and state marker distinct from plain text and filled `"true"` toggles, tabs sit inside segmented tracks, and action buttons render as raised controls

#### Scenario: Dark and Daylight High-Contrast themes meet WCAG 2.2 AA DOM and canvas contrast while honoring prefers-contrast, forced-colors, and prefers-reduced-motion
- **WHEN** the UI mounts under default Dark mode, under `prefers-contrast: more`, after toggling the session `Daylight` override (`data-testid="theme-toggle"`), under `forced-colors: active`, and under `prefers-reduced-motion: reduce` across waiting, missing-data, and active canvases, WebGL2 optics presets, Sigma zoom, ForceAtlas2 layout, and `600 ms` `Hold to Arm` / `Hold to Disarm` presses
- **THEN** safety stroke hues (`#ef4444`, `#f59e0b`, `#22c55e`) stay preserved while all visible DOM text and painted canvas text/background pairs (including waiting and missing-data notices) meet `>= 4.5:1` contrast in both Dark and Daylight themes, defaulting to `prefers-contrast: more` with an in-session `ViewportStore` override (`#...` hashes unchanged) and respecting `forced-colors` independently
- **AND** `prefers-reduced-motion: reduce` suppresses decorative CSS transitions, stops or skips the ForceAtlas2 layout worker while retaining existing or seeded node positions in both graph views, snaps Sigma camera zoom and settles WebGL2 optics changes on the first frame (with `normal` inactive), and preserves the `600 ms` `Hold to Arm` / `Hold to Disarm` progress fill

#### Scenario: Fine-pointer desktop and coarse-pointer or narrow-mobile viewports enforce >=24px and >=44px interactive target heights and single-task 390x844 reachability
- **WHEN** the operator exercises `Fleet`, `Vehicle` (across `map` and `split` wide layouts, live WHEP video and map switches, controls, and resize across `<= 480 px`), `Diagnostics`, and `Analysis` across fine-pointer desktop (`1440×900`, `1280×720`, `1024×768`), `200%` zoom (`720×450`, `512×384`), and narrow or coarse-pointer `390×844`, including opening map drawers
- **THEN** visible interactive controls measure `>= 24 px` tall on fine-pointer desktop (keeping `.invariant-topbar` locked to one `60 px` row with `0 px` selection shift) and `>= 44 px` tall under `pointer: coarse` and `<= 480 px` width without control clipping or horizontal overflow
- **AND** at `<= 480 px`, `Fleet`, `Vehicle`, and `Analysis` show one active task pane at a time using available pane height with full-width scrollable drawers while `200%` zoom preserves stacked scroll
- **AND** narrow `Vehicle` labels the active surface `Vehicle · Map` or `Vehicle · Live Video`, places `VehicleHud` in `Controls`, keeps `Hold Position`, eligible `Hold to Arm`, and `Disarm` reachable on the single `ControlPanel` (releasing teleop on leaving `Controls`), and restores the selected wide layout and heading above `480 px`
