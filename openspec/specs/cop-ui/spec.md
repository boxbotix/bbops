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
`skg.svelte.ts` and `graphql.ts` SHALL keep a WS #2 `ENTITY_STATES` `kv-watch` (`< 30 s` keepalive, `500 ms -> 30 s` backoff) reconciling `put`/`synced`/`delete`/`poisoned` into `SvelteMap<string, CopEntityState>`, narrowing `...uxs.vehicle.<instance>` (`<vkey>` or `<sysid>`) into `VehicleEntityState` (high-water `poseObservedAt`/`observedAt` freshness, `vehicleKey`/`vehicle_id` routing), isolating unknown-preserving external contacts from command selectors, and serving single-root GraphQL.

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
- **WHEN** `ENTITY_STATES` delivers `boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1` and `boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14562-s1` alongside `uxs.command` entities targeting each vehicle, and the operator selects and actuates each vehicle across `FleetFilmstrip`, `ControlPanel`, and `Diagnostics`
- **THEN** `skgStore.commandableVehicles` exposes both `sysid = 1` vehicles with `endpoint` metadata, `FleetFilmstrip` disambiguates duplicate-`sysid` secondary labels with `127.0.0.1:14561` vs `127.0.0.1:14562`, and `TelemetryTraceBook` + `actuation.svelte.ts` isolate traces, `vehicle_id`-scoped `/control/*` calls, and `uxs.command.target` status per endpoint

### Requirement: Deterministic COP viewport controller verbs and URL hash serialization
The `ui/src/lib/stores/viewport.svelte.ts` module SHALL expose pure TypeScript controller verbs (`selectEntity`, `tetherEntity`, `setChaseLock`, `setDomainFilter`, `toggleLayer`, `setDeclutter`) decoupled from DOM event handlers and serialize/hydrate viewport state deterministically via URL hash fragments (`#...`).

#### Scenario: Controller verbs mutate selection, tether, chase lock, domain filters, layers, and declutter deterministically
- **WHEN** callers invoke `selectEntity`, `tetherEntity`, `setChaseLock`, `setDomainFilter`, `toggleLayer`, and `setDeclutter` programmatically without DOM events (as shared by keyboard hotkeys and MCP/copilot tools)
- **THEN** reactive viewport state transitions deterministically (including clearing chase lock when camera tether is cleared and preserving domain/layer set invariants)

#### Scenario: Viewport state round-trips through URL hash serialization and sanitizes invalid fragments
- **WHEN** non-default viewport state is serialized to a URL hash string and applied to a fresh viewport store, or a malformed URL hash containing unknown domains, bogus booleans, or unrecognized keys is parsed
- **THEN** valid viewport state round-trips losslessly while unknown or malformed hash parameters fall back safely to canonical defaults without throwing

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
`ui/src/lib/hud/`, `VehicleHud.svelte`, and `AuthorityBanner.svelte` SHALL extract ZYX (`3-2-1`, NED-to-FRD) roll, pitch, and yaw from `quat_wxyz` for the artificial horizon and heading tape with groundspeed, vertical speed, and `LinkTier` badge (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), render high-contrast 4-state `ControlAuthority` (`P1`–`P4`), `armed`, and MCU/trunk health strip with reserved safety colors exclusively for controllable UXS vehicles, and isolate external contacts.

#### Scenario: Quaternion attitude extraction and authority/health badges map 0xB1 vehicle state deterministically
- **WHEN** the HUD view-model evaluates unit quaternions (including level, banked/pitched, and near-`+/-90 deg` pitch gimbal-lock inputs) and maps all 4 `ControlAuthority` states (`P1 DirectCrsfOverride`, `P2 CompanionTeleop`, `P3 CompanionAutonomous`, `P4 McuFailsafe`), 4 `LinkTier` tiers (`sitl-local`, `direct-bench`, `mesh-high-rate`, `mesh-supervisory`), `armed` states, and `HealthFlags` / `sysStatus` counters (`loop_dt_us`, `max_loop_dt_us`, `rtt_us`, `failsafes`, `crc_errors`, `clock_sync_locked`, `teleop_deadman_clamped`, `crsf_link_healthy`, `companion_trunk_healthy`)
- **THEN** roll, pitch, and `[0, 360)` yaw for the artificial horizon and heading tape alongside groundspeed and vertical speed match the ZYX NED-to-FRD reference equations without `NaN` at pitch singularities
- **AND** high-contrast `P1`–`P4` `ControlAuthority` (`P1 DirectCrsfOverride`, `P2 CompanionTeleop`, `P3 CompanionAutonomous`, `P4 McuFailsafe`), active `LinkTier` badge (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), `armed` status, deadman-clamp, and MCU/trunk health strip indicators render using reserved safety colors and severities exclusively for controllable UXS vehicles while preserving all four `0xB1` `LinkTier` wire enum values unchanged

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
The `ui/e2e/` harness and COP workspace SHALL verify `ui/build` assets on a live `bbops` loopback runtime against synthetic `0xB1` UDP streams, external contacts, and disconnected startups in headless Chromium with zero `pageerror`/console faults, `// spec:` citations, compact desktop (`1024×768`, `1440×900`) and `200%` zoom layout accessibility, keyboard/focus controls, persistent `Diagnostics`/`Analysis` state, sample-parameter provenance, zero outbound commands, and legible labels.

#### Scenario: Live browser COP connects dual WebSockets, renders Canvas2D and WebGL Sigma, and syncs selection across canvas, graph, and URL hash
- **WHEN** headless Chromium opens `bbops` while `Quadcopter`, `Rover`, and crabbing `SurfaceBoat` `0xB1` peers stream UDP telemetry and emit Lane 3 `DirectCrsfOverride` or `STATUSTEXT` transitions
- **THEN** `Telemetry` and `Fleet data` reach live/synced with `0` console/`pageerror` faults, `Fleet`/`Vehicle`/`Diagnostics`/`Analysis` render unclipped with `aria-current="page"`, `TacticalCanvas`/`VehicleHud`/`Sigma` render DPR-scaled frames without white-on-white pills, and selection, `2-Hop` `pathSearch`, and enabled hotkeys (`G`, `D`, `B`, `K`, `M`, `L`, `T`, `C`, `H`, `1`–`9`, `Escape`) sync deterministically

#### Scenario: Browser keyboard navigation preserves Tab order, WAI-ARIA inspector tabs, shortcut disablement, and workspace focus
- **WHEN** headless Chromium traverses controls with `Tab`/`Shift+Tab` from page entry and pointer-focused canvases, uses `ArrowLeft`/`ArrowRight` in the `Fleet` inspector `tablist`, types in search/range/numeric inputs, toggles character shortcuts off, and switches workspaces
- **THEN** `Tab`/`Shift+Tab` never toggle `Lights-Out`, `Fleet` inspector tabs expose one `Tab` stop and `tabpanel` links, editable controls and disabled character shortcuts suppress single-key hotkeys while preserving pointer controls and `Escape`, workspace switches leave focus on a mounted element, and `:focus-visible` outlines remain unobstructed

#### Scenario: Browser workspace round trips preserve per-vehicle Diagnostics drafts and Analysis query/result context
- **WHEN** headless Chromium opens `Diagnostics` on `UXS #1` (checking first-view sample-default provenance and unavailable-apply copy), enters exact numeric and slider values (including invalid/bounds checks) on `UXS #1` and `UXS #2`, runs a non-default `Analysis` query, switches through `Fleet` (including an external contact) and `Vehicle`, returns, and reverts `UXS #1`
- **THEN** `Diagnostics` preserves sample-default provenance, bounds/validation feedback, target-vehicle diff summary, and isolated drafts (`UXS #1` reverted to `0 staged`; `UXS #2` intact) while withholding external contacts, `Analysis` restores query, tier, hits/subgraph, inspection context, and provenance, and zero console/`pageerror` faults or outbound command frames occur

#### Scenario: Browser compact desktop viewports (1024x768, 1440x900) and 200% zoom preserve visible safety status, reachable fleet switching, and non-modal panel focus
- **WHEN** headless Chromium exercises `bbops` at `1024×768` and `1440×900` (`100%` zoom) and `200%` zoom equivalents (`512×384`, `720×450`) across populated, multi-fault, empty, growing-roster, and long-name fixtures while opening, closing, and resizing `Fleet` panels via keyboard and pointer
- **THEN** baseline selection reveals `UXS #<sysid>`, `ControlAuthority`, `ARMED`/`DISARMED`, and freshness without page scrolling alongside `TacticalCanvas` and a reachable switcher, `invariant-safety-topbar` stays visible without `:focus-visible` occlusion, baseline sizes incur zero horizontal overflow or overlap, `200%` zoom keeps controls unclipped via scroll, and non-modal panel toggles preserve context and return focus

#### Scenario: Disconnected browser startup withholds nominal fleet health claims
- **WHEN** headless Chromium loads the compiled `bbops` UI while WebSocket connections are blocked or pending initial `ENTITY_STATES` sync (or synced with zero UXS vehicles)
- **THEN** the topbar renders waiting/unavailable or `No vehicles detected` status and never renders `FLEET NOMINAL`

#### Scenario: VehicleHud readouts, USV crab-angle indicator, and TacticalCanvas range labels remain non-overlapping at inspector column widths
- **WHEN** a `Quadcopter` or crabbing `SurfaceBoat` reports multi-digit altitude, groundspeed, and signed roll/pitch/yaw (`+/-180 deg`) inside the `360px` desktop inspector column alongside `.viewport-toolbar` on `TacticalCanvas`
- **THEN** `VehicleHud` renders `GS`, `VS`, `ALT`, `R/P/Y`, and active `SurfaceBoat` signed crab-angle readouts in a `4 Hz`-throttled semantic HTML strip beneath the `60 fps` horizon `<canvas>` with zero horizontal `boundingBox()` overlap or clipping, and northern range-ring labels remain unobstructed below `.viewport-toolbar`

#### Scenario: Selecting an external COP contact in the live browser preserves strict vehicle authority isolation
- **WHEN** `ENTITY_STATES` delivers a non-UXS external contact record and the operator selects it in the live browser workspace
- **THEN** `AuthorityBanner` renders only the unknown-preserving external-contact provenance card, the `Vehicle` workspace (`PilotWorkspace.svelte` / `VehicleHud`) withholds vehicle attitude/link-tier controls, and zero UXS `ControlAuthority` or `armed` badges appear in the DOM

### Requirement: Task-modal 4-workspace shell, invariant safety topbar, and Fleet Filmstrip
The `+page.svelte` shell, `viewport.svelte.ts`, session stores, and workspace components SHALL present `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` in order (`aria-current="page"` on active) while preserving internal stage tokens (`cop`, `pilot`, `bench`, `cortex`), `Vehicle` `map`/`split` layouts, live dual-WebSocket connections, session-scoped drafts/investigation state, global fleet fault counts, safety/contact banners, `FleetFilmstrip` (`1`–`9`), and lossless `#...` URL hash sync.

#### Scenario: Switching across Fleet, Vehicle, Diagnostics, and Analysis preserves live streams, selection, session drafts, URL compatibility, and non-modal fleet fault visibility
- **WHEN** `skgStore` holds ownship UXS vehicles (including an unselected `P4 McuFailsafe` or `poisoned` vehicle) and an external contact while the operator switches across `Fleet`, `Vehicle`, `Diagnostics`, `Analysis`, `pilotLayout`, and `lightsOut` via buttons, links, verbs, enabled hotkeys (`G`, `D`, `B`, `K`, `M`, `L`, `1`–`9`), or `#...` URL hashes
- **THEN** controls expose `Fleet`, `Vehicle`, `Diagnostics`, and `Analysis` (`aria-current="page"` on active) while preserving domain `COP`/`Bench` `LinkTier` labels, both WebSockets stay connected without churn, per-vehicle `Diagnostics` drafts and `Analysis` session context persist across switches, unselected fleet fault counts and `FleetFilmstrip` selection persist, and `ViewportSnapshot` round-trips `#...` URL hashes losslessly

#### Scenario: Vehicle Map-Primary swap and Fleet Solo-Mode rail enforce external-contact isolation and scroll-free focus
- **WHEN** the `Fleet` workspace switches right-rail sections (`summary`, `alerts`, `skg`) or the `Vehicle` workspace toggles `[M]` between `Map-Primary` (chase-capable `TacticalCanvas` with floating corner `VehicleHud` PiP) and `50/50 Split` across both a `VehicleEntityState` with abnormal `HealthFlags` and an `ExternalContactEntityState`
- **THEN** `Fleet` expands strictly one Solo-Mode `role="tabpanel"` at a time and labels cross-workspace jump actions for `Vehicle`, `Diagnostics`, and `Analysis`, `Vehicle` promotes abnormal vehicle health chips (`severity !== "nominal"`) while rendering guarded action slots exclusively for commandable UXS vehicles, and selecting an `ExternalContactEntityState` withholds all `P1`–`P4` `ControlAuthority`, `armed`, and guarded actuation surfaces

#### Scenario: Diagnostics 20 Hz telemetry ring buffer and staged tuning rack operate without per-frame Svelte reactivity thrash
- **WHEN** the `Diagnostics` workspace (`BenchWorkspace.svelte`) receives rapid `20 Hz` `WS #1` `VehicleKinematics` frames across `sysid`s (including out-of-order timestamps) and an engineer adjusts staged tuning dial/slider values across workspace switches before reverting or applying
- **THEN** the bounded `300`-sample per-`sysid` ring buffer records monotonically newer kinematic samples for `rAF` 2D stripchart rendering without unbounded memory growth or `20 Hz` DOM `$state` invalidation, renders `0xB1` MCU/trunk timing counters and Lane 3 events, and preserves per-vehicle staged parameter diffs locally across switches without unconfirmed outbound packets

#### Scenario: Analysis executes lexical, semantic, and neural SKG queries with a non-safety causal evidence subgraph and triple citations
- **WHEN** an analyst queries the `Analysis` workspace (`CortexWorkspace.svelte`) via `POST /graph-gateway/search` (`globalSearch`, `localSearch`, `semantic`, `similar`) and `POST /graph-gateway/graphql` (`pathSearch`) across UXS vehicles, external COP contacts, and multi-hop relationships (including when `embedding_enabled` is `false`)
- **THEN** `Analysis` renders ranked lexical/predicate matches (and surfaces `not_enabled` neural status cleanly without throwing when embeddings are disabled), projects the matched 2-hop `pathSearch` neighborhood into a focused causal evidence subgraph using strictly non-safety palette tokens (`red`, `amber`, `green` reserved for vehicle safety badges), cites grounding `SkgTriple` assertions with `indexedRevision`/`kvRevision` and submission provenance metadata, and exposes zero vehicle actuation affordances

### Requirement: Fleet health readiness, per-vehicle observation freshness, and last-known fault retention
The `ui/src/lib/hud/view-model.ts`, `ui/src/lib/stores/telemetry.svelte.ts`, `ui/src/lib/stores/skg.svelte.ts`, and workspace UI components (`WorkspaceShell.svelte`, `AuthorityBanner.svelte`, `CopWorkspace.svelte`, `PilotWorkspace.svelte`, `VehicleHud.svelte`, `FleetFilmstrip.svelte`) SHALL distinguish stream connection readiness, per-vehicle observation freshness, and observed vehicle safety health without ever equating missing, empty, stale, or disconnected state with confirmed nominal health:
1. **Pre-sync & empty-fleet gating:** Before the first valid `ENTITY_STATES` `synced` snapshot arrives, the fleet summary SHALL display a waiting/connecting state while connecting/reconnecting and an unavailable state when disconnected—never `Nominal`. When `ENTITY_STATES` syncs with zero ownship UXS vehicles, the fleet summary SHALL display `No vehicles detected` rather than a nominal vehicle health claim.
2. **Per-vehicle observation freshness & reconnection discipline:** Vehicle observation freshness SHALL combine per-`sysid` Lane 3 `link_lost`/`link_restored` state on WebSocket #1 with `LinkTier`-scaled `uxs.*` observation timestamps (`observedAt` high-water receipt tracking on WebSocket #2), ensuring neither socket connection/reconnection alone nor replay of unchanged `ENTITY_STATES` snapshots restores live status until fresh vehicle observations arrive.
3. **Partial stream degradation & usable fallbacks:** Operator-facing stream status controls SHALL name the affected information (`Telemetry` and `Fleet data`, with technical identifiers `WS1`/`WS2` confined to secondary details/tooltips). Degrading one stream SHALL accurately reflect its freshness impact without hiding missing required health data or declaring a usable live pose/health fallback unavailable.
4. **Retained last-known faults & explicit arming status:** Disconnected or silent vehicles SHALL remain visible with `LAST KNOWN` / `STALE` status and observation age (or last-update timestamp), retaining all last-known safety faults (`P4 McuFailsafe`, `P1 DirectCrsfOverride`, `HealthFlags` faults, `POISONED`) without clearing them on link loss, withholding live safety-green (`success`) styling on stale `ARMED` vehicles, and displaying explicit `ARMED` / `DISARMED` labels consistently across banner, roster, and filmstrip surfaces.

#### Scenario: Disconnected startup and empty fleet snapshot never claim nominal fleet health
- **WHEN** `WorkspaceShell` mounts before WebSocket #2 completes its first `ENTITY_STATES` `synced` barrier (across `connecting`, `reconnecting`, and `disconnected` states), and subsequently receives `{"type":"synced","bucket":"ENTITY_STATES"}` with zero ownship UXS vehicles (with or without external COP contacts)
- **THEN** pre-sync states render waiting/connecting or fleet-data-unavailable status with zero `FLEET NOMINAL` text or badge, and the synced empty fleet renders `No vehicles detected` without implying healthy vehicles

#### Scenario: Confirmed nominal health requires fresh fleet observations and zero active faults
- **WHEN** WebSocket #2 is `connected` and `synced` with one or more ownship UXS vehicles whose observations are within their `LinkTier` freshness threshold (`4 s` bench/SITL/high-rate; `11 s` `mesh-supervisory`) and carry zero active safety faults, versus when any vehicle reports an active fault or ages past its freshness threshold (or emits `link_lost`)
- **THEN** `FLEET NOMINAL (N)` renders strictly while all `N > 0` ownship vehicles are fresh and fault-free, transitions immediately to fault status on any active fault, and downgrades to stale/last-known status once any vehicle's observation goes silent or `link_lost`

#### Scenario: Partial stream loss preserves usable fallbacks while representing degraded freshness accurately
- **WHEN** WebSocket #1 (`Telemetry`) disconnects while WebSocket #2 (`Fleet data`) stays `connected · synced` with fresh `HEARTBEAT` snapshots, and conversely when WebSocket #2 disconnects after initial sync while WebSocket #1 continues streaming fresh `20 Hz` `VehicleKinematics`
- **THEN** operator-facing pills identify `Telemetry` vs. `Fleet data` degradation explicitly, `WS #1` loss falls back to fresh `WS #2` fleet health and pose without falsely declaring vehicles unavailable, and `WS #2` loss preserves live `WS #1` HUD/canvas pose while downgrading fleet health from `FLEET NOMINAL` to stale/last-known

#### Scenario: Retained faults survive link loss with age metadata and reconnect waits for fresh data
- **WHEN** an armed or faulted (`P4 McuFailsafe` / `CRSF FAULT`) UXS vehicle goes silent (`link_lost` or WebSocket disconnect) across controlled clock advances, followed first by bare WebSocket `onopen` + replay of the unchanged stale `ENTITY_STATES` snapshot and only later by a newly observed vehicle packet (`link_restored` / advancing `observedAt`)
- **THEN** active faults remain visible throughout silence and disconnect with `LAST KNOWN` qualification and advancing observation age, stale fault-free `ARMED` vehicles drop live safety-green styling while keeping explicit `ARMED` / `DISARMED` labels, bare socket open or unchanged snapshot replay keeps the vehicle stale, and live status resumes only after fresh vehicle data arrives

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
`tuning-rack.ts` and `BenchWorkspace.svelte` (plus `WorkspaceShell.svelte` per `OQ2`) SHALL distinguish `"domain-default"` baselines from `"vehicle-reported"` fixtures, state in plain language that edits stage a local draft only, expose per-parameter baseline, draft, units, and bounds plus a target-vehicle diff summary, pair exact numeric inputs with sliders (`OQ1`), explain unavailable apply nearby without `"Applied"`/`"Confirmed"` claims, and emit zero outbound commands (`OQ2`).

#### Scenario: First-view Diagnostics rack identifies sample domain defaults and plain-language local-only staging before editing
- **WHEN** an operator selects a commandable `VehicleEntityState` (`UXS #<sysid>`) and opens `Diagnostics` at `0 staged`, versus when a test fixture seeds `baselineSource: "vehicle-reported"`
- **THEN** the rack identifies `"domain-default"` values as sample domain defaults rather than vehicle-reported parameters (distinct from `"vehicle-reported"` fixtures), states in plain language without ADR/milestone/UDP jargon that editing creates a local draft only and cannot change the vehicle, and shows each parameter's baseline, value, units, and `[min, max]`/`step` bounds

#### Scenario: Exact numeric entry and range sliders enforce shared bounds, increments, and validation feedback without hotkey capture
- **WHEN** an operator enters exact numeric values (in-range step-aligned, out-of-bounds, off-step, and non-numeric/empty) alongside dial/slider `<input type="range">` controls while character shortcuts are enabled
- **THEN** valid numeric entries and slider drags stage identical step-aligned values and deltas without firing single-character hotkeys, invalid/out-of-bounds/off-step entries follow the approved `OQ1` validation contract with visible bounds/step feedback, and `Revert Draft` clears both staged diffs and transient input state for that vehicle

#### Scenario: Edited parameters surface a target-vehicle baseline-to-draft summary, nearby unavailable-apply explanation, and zero outbound commands
- **WHEN** an operator stages edits on `UXS #1`, inspects the change summary and apply footer, switches across `UXS #2`, an external contact, and a `poisoned`/removed entity, and interacts with every tuning control
- **THEN** a compact summary names `UXS #1` (`domain`) and each edited parameter's baseline, draft, delta, and units, nearby text explains that vehicle application is unavailable with zero `"Applied"`/`"Confirmed"` labels, switching preserves per-vehicle `baselineSource` and isolated drafts while withholding non-commandable entities, and zero outbound commands fire (`OQ2`)

### Requirement: Compact desktop viewport layout, persistent safety header, and non-modal Fleet panel controls
`WorkspaceShell.svelte`, `CopWorkspace.svelte`, `FleetFilmstrip.svelte`, `AuthorityBanner.svelte`, `view-model.ts`, and layout styles SHALL reveal selected-vehicle identity, `ControlAuthority`, `ARMED`/`DISARMED`, and freshness without page scroll at `1024×768` and `1440×900` (`OQ1`), keep `invariant-safety-topbar` visible without focus occlusion (`OQ2`), remain reachable at `200%` zoom without clipping or horizontal overflow, and preserve context and focus across non-modal panels (`OQ3`).

#### Scenario: Selecting a vehicle at 1024x768 and 1440x900 reveals identity, authority, arming, and freshness without page scroll
- **WHEN** `WorkspaceShell` renders in `Fleet` at `1024×768` and `1440×900` (`100%` zoom) with a populated fleet and the operator selects a UXS vehicle via `TacticalCanvas`, `FleetFilmstrip` (`1`–`9` or click), or `Roster`
- **THEN** `TacticalCanvas`, `invariant-safety-topbar`, a reachable fleet switcher (`OQ1` deduplicating permanent `Roster` + `FleetFilmstrip` space at compact widths), and the selected vehicle's `UXS #<sysid>`, `ControlAuthority`, `ARMED`/`DISARMED`, and `LIVE`/`LAST KNOWN` freshness appear in-viewport (`window.scrollY === 0`) without document scrolling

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
`ControlPanel.svelte` in `PilotWorkspace.svelte` (`Vehicle`) SHALL expose actuation only for commandable `VehicleEntityState`s behind an explicit `Engage Teleop` gate (pointer pad + focus-scoped pad-only hold keys, honoring `#39` freshness and `#41` hotkeys), collapse `10–30 Hz` teleop on `mesh-supervisory`, gate `SITL Fault & Current Lab` to `sitl-local`, zero sticks + latch preemption on `direct-crsf-override`/`mcu-failsafe`, and keep `#43` `Diagnostics` offline.

#### Scenario: MeshSupervisory LinkTier collapses continuous velocity pad into discrete supervisory buttons
- **WHEN** a selected commandable UXS vehicle reports `linkTier === "mesh-supervisory"` (or transitions from `"mesh-high-rate"` to `"mesh-supervisory"` mid-session)
- **THEN** `ControlPanel.svelte` hides/disables the `10–30 Hz` velocity pad (`#84`), ceases any active velocity nudge timer immediately, and presents only discrete `1 Hz` supervisory buttons (`Hold Position`, `Disarm`, and mode selection)

#### Scenario: DirectCrsfOverride or McuFailsafe transition immediately zeroes teleop sticks and requires explicit re-engagement
- **WHEN** an operator is actively streaming velocity teleop nudges in `ControlPanel.svelte` and WebSocket #1 / #2 delivers a `direct-crsf-override` (`P1`) or `mcu-failsafe` (`P0`) authority transition, followed later by authority returning to `companion-teleop` (`P2`)
- **THEN** active UI velocity sticks zero and disengage on the transition frame, any in-flight discrete command badge updates to `PREEMPTED`, the preemption banner highlights ownership loss, and zero `#84` nudges resume after `P2` returns until the operator explicitly activates `Engage Teleop` again

#### Scenario: Indeterminate COMMAND_ACK timeout surfaces commit_unknown status without UI auto-retry while SITL lab stays gated to sitl-local
- **WHEN** a discrete command (`Arm`, `Disarm`, or `Hold Position`) times out without `#77 COMMAND_ACK` (`commit_unknown`), and the operator inspects `ControlPanel.svelte` across `sitl-local` versus non-SITL (`direct-bench`, `mesh-high-rate`, `mesh-supervisory`) vehicles and switches to `Diagnostics`
- **THEN** `ControlPanel.svelte` renders an explicit indeterminate `Command acceptance unknown. Vehicle state is shown separately.` state without re-sending the command, renders the `SITL Fault & Current Lab` drawer only on `sitl-local` vehicles, never fires actuation from global `#41` workspace hotkeys, and keeps `"domain-default"` `Diagnostics` drafts strictly local and non-actuating

`ControlPanel.svelte` SHALL label `confirmed` commands carrying an accepted `#77 COMMAND_ACK` (`ackResult === 0`) as `COMMAND ACCEPTED`, keep historical non-ACK confirmations (`ackResult !== 0`) as `CONFIRMED` with their stored detail, and show live vehicle telemetry separately from `commit_unknown`.

#### Scenario: Vehicle state updates alongside unknown command acceptance and attributable ACK renders COMMAND ACCEPTED
- **WHEN** a fresh disarmed heartbeat arrives while a `Disarm` command is in `commit_unknown`, and separately when an attributable accepted `#77 COMMAND_ACK` (`ackResult === 0`) resolves a command to `confirmed`
- **THEN** live vehicle state displays disarmed while the unacknowledged `Disarm` command remains explicitly `commit_unknown` without promising eventual confirmation, and the ACK-resolved command renders `COMMAND ACCEPTED`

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
`ui/src/lib/viewport/`, `viewport.svelte.ts`, and `TacticalCanvas.svelte` SHALL clamp surface entities (`Rover`, `SurfaceBoat`, surface contacts) to terrain/MSL, report `Quadcopter` `AGL` strictly when DEM data is loaded (never fabricated `0 m`), compute pitch-compensated `screenCourseRad` across `0°..60°` tilt, expose tether, Chase, Cockpit, Oblique (`35°`), and North-Up (`0°`) controls, and round-trip camera, follow, and layer state in settle-synced `#...` URL hashes.

#### Scenario: Terrain clamping, DEM-gated AGL clearance, and pitched world-course projection preserve multi-domain geodesy invariants
- **WHEN** `Quadcopter`, `Rover`, `SurfaceBoat` (with cross-current crab split), and external contact points project across `WGS-84 <-> CRS84 <-> NED <-> screen-space` under `0°`, `35°` oblique, and `60°` chase/cockpit camera pitches both with `terrarium` DEM elevation loaded and without DEM elevation
- **THEN** `WGS-84`, `CRS84`, `NED`, and screen projections satisfy round-trip parity within floating-point tolerance, `Rover` and `SurfaceBoat` clamp to surface elevation while `Quadcopter` reports `altMsl - terrainElevationM` `AGL` only when DEM data is present (falling back to explicit relative/`AGL N/A` labeling when absent), and `screenCourseRad` aligns glyph and crab vectors with projected horizontal world-course steps across all camera pitches

#### Scenario: Chase, Cockpit, Oblique, North-Up, and camera/layer URL hash handoff round-trip losslessly and sanitize malformed fragments
- **WHEN** an operator toggles entity tether, `Chase` lock, `Cockpit` lock, `Oblique` (`35°`), `North-Up` (`0°`), free-camera pan/zoom/bearing/pitch, and active COP/map layers, serializes the state to a `#...` URL hash and hydrates a fresh store (and separately parses malformed coordinates, out-of-range pitches/bearings, or unknown layer tokens)
- **THEN** canonical defaults serialize to `""` preserving existing `M2` hash compatibility, non-default camera pose, follow mode (`chase`/`cockpit`), tracked entity ID, and active layers round-trip losslessly without per-`rAF` `history.replaceState` churn, manual map drag releases tether/follow lock cleanly, and malformed hash parameters clamp or fall back safely to canonical defaults without throwing

### Requirement: Canonical cop.* contact reconciliation, TTL-bounded rAF dead-reckoning, viewshed rendering, and honest staleness UX
`skg.svelte.ts`, `view-model.ts`, `TacticalCanvas.svelte`, and `AuthorityBanner.svelte` SHALL parse all 11 `cop.*` predicates onto `ExternalContactEntityState` (excluding them from `commandableVehicles`), evaluate staleness strictly from `observedAt` (`phenomenonTime`) vs `ttlSec`/`stale`/`expiresAt`, dead-reckon fresh moving contacts in `rAF` up to `ttlSec` (never static or `tak:*` contacts), and render viewsheds and faded `STALE` badges in non-safety hues with zero actuation controls.

#### Scenario: Moving external contact smoothly dead-reckons within TTL, freezes with stale symbology past TTL, and preserves phenomenonTime vs resultTime
- **WHEN** `ENTITY_STATES` delivers a moving `air-traffic` or `maritime-ais` contact (`observedAt`, later `resultTime`, `ttlSec = 10`, `course = 90`, `speedMps = 20`, and `viewshed` polygon) alongside a static `geofence` and a `tak:lab` responder across `now < observedAt`, `[0, 10 s]`, and `now > observedAt + 10 s`
- **THEN** the moving contact clamps future-skewed `dt` to `0`, advances eastward by `speedMps * dt` inside `[0, 10 s]`, freezes at the `10 s` position with faded styling and a `STALE` badge past TTL despite recent `resultTime`, static and `tak:lab` contacts never extrapolate, viewsheds use non-safety hues, and `getCommandableVehicle` returns `null`

### Requirement: Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
`ui/src/lib/viewport/optics/`, `viewport.svelte.ts`, `hotkeys.ts`, and `TacticalCanvas.svelte` SHALL run clean-room GLSL ES 3.00 optics (`normal`, `nvg`, `flir` ramps, `noir`, `500 ms` `intensity` cross-fade, `contrast`/`gain`) strictly inside `.viewport-surface` (basemap, NED grid, or layout-box and aspect-ratio preserving `<video>`), keeping `.safety-hud-canvas` safety hues and panels invariant, binding `O`/`Shift+1..4` without breaking `1`–`9`, syncing `#...` hashes, and falling back safely.

#### Scenario: Optics uniform cross-fade state machine and luminance ramps compute deterministic transitions and clamp bounds
- **WHEN** `OpticsCrossfadeMachine` transitions across `normal`, `nvg`, `flir` (`white-hot`, `black-hot`, `ironbow`), and `noir` (including mid-transition retargeting) with operator `contrast` and `gain` adjustments (`0.5..2.0`, plus out-of-range/non-finite sanitization)
- **THEN** `intensity` advances monotonically along the `500 ms` smoothstep ramp (`0 -> 1`, reversing cleanly on mid-fade return), sets `active === false` once settled on `normal` to stop idle optics-canvas blits, evaluates BT.601 (`0.299R + 0.587G + 0.114B`) luminance ramps deterministically in `[0, 1]`, and clamps invalid `contrast`/`gain` inputs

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
`ui/src/lib/viewport/reticle-lod.ts`, `viewport.svelte.ts`, and `TacticalCanvas.svelte` SHALL project tracked `uxs.*` and `cop.*` positions in `rAF` into frustum-culled 2D bounding-box reticles, range/bearing callouts, and viewsheds with `< 3 km`/zoom LOD switching (articulated silhouettes + velocity/crab vectors close-range vs compact symbols far/zoomed-out) and `0–100%` priority-ordered AABB occlusion declutter that never hides selected, tethered, or `error`/`warning` ownship UXS vehicles.

#### Scenario: Distance and zoom LOD thresholds switch between articulated close-range silhouettes and compact distant symbols with frustum culling
- **WHEN** `reticle-lod.ts` evaluates tracked `Quadcopter`, `Rover`, `SurfaceBoat`, and external `cop.*` contacts across close range (`< 3000 m`), boundary (`3000 m`), far range (`> 3000 m`), wide zoom (`< 0.08 px/m`), and off-screen frustum positions
- **THEN** off-screen entities are frustum-culled (`visible === false`, zero draw/hit entries), entities at `< 3000 m` and `>= 0.08 px/m` resolve to `articulated` LOD (silhouette, velocity/crab vectors, corner-bracket box, range/bearing callout), and entities at `>= 3000 m` or `< 0.08 px/m` swap to `compact` symbols while keeping fault halos

#### Scenario: Unified 0-100% density declutter and AABB occlusion culling protect selected and faulted ownship while syncing H and URL hash
- **WHEN** dense overlapping `uxs.*` vehicles (including a selected vehicle and an unselected `P4 McuFailsafe` / `P1 DirectCrsfOverride` faulted vehicle) and external `cop.*` contacts are evaluated across `declutterDensity` `0%`, `50%`, `75%`, and `100%`, and toggled via slider, chips, `[H]`, and `#declutter=...`
- **THEN** AABB occlusion suppresses lower-priority callouts monotonically with density, selected/tethered/`error`/`warning` ownship stay visible in safety tones, `declutter` reports the highest preset at or below `declutterDensity` (`0..49` → `none`, `50..99` → `minimal`, `100` → `tactical`), `H` moves to the next preset above current density (wrapping `tactical` → `none`), and `#declutter=...` round-trips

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
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL resolve `hasAttitude` from live `WS #1`/`WS #2` pose state and disable `Body NED` (defaulting/reverting to `Local NED`) while `!hasAttitude`, and one real host+browser Playwright qualification (`ui/e2e/bench-gate4.spec.ts`) plus `docs/BENCH_GATE4_RUNBOOK.md` SHALL verify and document pose-less `direct-bench` health, instant RC-override/trunk-pull bursts, disabled `Body NED`, and wire `MAV_RESULT_DENIED` without UI state mutation.

#### Scenario: Pre-EKF direct-bench vehicle disables Body NED, surfaces live bursts, and displays wire DENIED cleanly in browser E2E
- **WHEN** headless Chromium connects via the existing Playwright stack fixture with pose-less `direct-bench` bench inputs (`#0` + `#1` + `#253` only, disarmed, `clock_sync_locked`, `companion_trunk_healthy`, `companion-teleop`), triggers RC-override and trunk-pull bursts, and issues a discrete command answered with wire `MAV_RESULT_DENIED`
- **THEN** the UI renders `Bench`, domain, `Clock: LOCKED`, `Trunk: OK`, `P2 CompanionTeleop`, mode, and `DISARMED` without `LINK LOST`, disables `Body NED` on `Local NED`, surfaces both bursts, displays `REJECTED` (`MAV_RESULT_DENIED`) without mutating vehicle state, and logs zero console or page errors

### Requirement: ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
`actuation.svelte.ts` and `ControlPanel.svelte` SHALL read holdoff remaining time solely from `GET /control/status` on admission, selection, reconnect, and existing `link_restored` events, use the heartbeat `clock_sync_locked` flag for clock lock, gate signed motion controls (keeping eligible stops available) until current status and warmup/clock lock clear, and qualify signed telemetry, forgery/replay rejection, and warmup-to-actuation in `ui/e2e/mavlink-signing.spec.ts`.

#### Scenario: Signed ControlPanel enforces single-source warmup and clock-sync gating in Vitest and live signed Chromium E2E while keeping eligible stop controls available
- **WHEN** `ControlPanel.svelte` and `actuation.svelte.ts` open before first vehicle admission, admit or select a signed vehicle during 5-second warmup, refresh after reconnect or `link_restored`, observe `clock_sync_locked == false` (including dropping mid-teleop), and pass warmup with `clock_sync_locked == true` alongside wrong-key and replay injection
- **THEN** forged and replayed datagrams never corrupt UI state, signed motion controls stay gated until current `GET /control/status` clears warmup and `clock_sync_locked` is `true` (clearing active motion on clock unlock), otherwise eligible `Hold Position`, `Disarm`, and `Disengage Teleop` stay available immediately without extra restoration-event fields, and post-warmup controls enable cleanly with zero console or page errors

### Requirement: Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
`ui/src/lib/video/whep.svelte.ts` and workspace views (`PilotWorkspace.svelte`, `CopWorkspace.svelte`, `TacticalCanvas.svelte`, `WorkspaceShell.svelte`, `+page.svelte`) SHALL run zero-dependency `RTCPeerConnection` (`recvonly`) WHEP signaling rejecting `POST`/`DELETE` redirects, requiring validated same-origin `Location` before accepting answers, exposing one `status` value, selected media, and `pause`/`resume` actions, and mounting one control group per workspace with contact isolation.

#### Scenario: WHEP signaling rejects POST and DELETE redirects and requires readable credential-free same-origin Location before accepting answers
- **WHEN** `createVideoStreamStore` negotiates ownship streams (exact `<vkey>`, single-vehicle bare `<sysid>`, duplicate-`sysid` peers against bare `<sysid>`, and unconfigured vehicles) across redirected `POST` or `DELETE` calls, missing, CORS-hidden, credential-bearing, or foreign-origin `Location` headers, valid same-origin `Location` headers, mid-handshake pause/vehicle switches, `Diagnostics`/`Analysis` suspension, and HTTP/CORS/SDP/ICE/track-end failures using test doubles and fake timers
- **THEN** redirected `POST` and `DELETE` requests fail closed without following redirects, and any answer lacking a readable credential-free HTTP(S) `Location` resolved against the configured endpoint and matching its origin closes locally and reports `unavailable` before accepting the answer
- **AND** valid streams transition `connecting -> live`, ambiguous bare-`<sysid>` bindings (`>= 2` peers sharing `sysid`) and signaling/ICE/track failures report `unavailable`, `Fleet <-> Vehicle` switches reuse active `mediaStream`, and `Diagnostics`/`Analysis` close active peer connections

#### Scenario: Pause closes locally immediately and best-effort deletes known validated sessions while keeping one control group per workspace and isolating contacts
- **WHEN** an operator invokes `pause()` on a `live` or in-flight `connecting` stream (including when a validated `Location` arrives late after pause), switches across `1`–`9` ownship vehicles and an `ExternalContactEntityState` (or `poisoned` entity), inspects `Fleet` (`CopWorkspace`) and `Vehicle` (`PilotWorkspace`), issues `/control/*` C2 actions, and later invokes `resume()`
- **THEN** `pause()` closes the local `RTCPeerConnection` and media tracks immediately (`status === "paused"`) and best-effort `DELETE`s (rejecting redirects) any known validated session URL including late responses across vehicle switches while `0xB1` telemetry and `/control/*` C2 continue undisturbed
- **AND** each workspace renders one UI-labeled status and pause/resume control group (`Fleet` in ownship `Summary` with no `.viewport-toolbar` chip; `Vehicle` in `.pilot-toolbar` preserving Pilot map access) over a non-interactive `<video>` surface, external contacts and `poisoned` entities withhold all video UI, and `resume()` starts a fresh `connecting -> live` handshake

#### Scenario: Headless Chromium E2E streams synthetic WebRTC loopback video through Pilot and COP workspaces across Normal, NVG, FLIR, and Noir optics
- **WHEN** headless Chromium opens `bbops` with a loopback `-video-config` WHEP stream exposing `Location` for `Quadcopter` (`UXS #1`, synthetic `16:9` WebRTC video track) alongside unconfigured `Rover` (`UXS #2`) and an external contact, exercises `Fleet` Summary + inset PiP and `Vehicle` letterbox + Pilot map switch across `Normal`/`NVG`/`FLIR`/`Noir`, toggles **Pause Video** and **Resume Video**, and checks `1024×768` / `200%` zoom
- **THEN** `UXS #1` reaches `Live` over browser WebRTC and renders aspect-preserved `16:9` letterboxed video (plus filtered uncovered map backdrop in `Fleet` PiP and reachable Pilot map in `Vehicle`) across `NVG`, `FLIR`, and `Noir` inside `.viewport-surface` while `.safety-hud-canvas` `#22c55e` safety pixels remain invariant
- **AND** **Pause Video** closes locally immediately, issues `DELETE`, and transitions to `Paused` before **Resume Video** restores `Live`, `UXS #2` displays `Unavailable`, the external contact withholds all video/authority UI, and zero console/`pageerror` faults or horizontal overflow occur
