## MODIFIED Requirements

### Requirement: Full-stack headless browser COP end-to-end verification and visual legibility
`ui/e2e/` and COP workspaces SHALL verify `ui/build` on a live `bbops` loopback runtime against `0xB1` UDP streams (including colliding `<host:port>` peers and WHEP video), external contacts, and empty/disconnected startups in headless Chromium with zero `pageerror`/console faults, `// spec:` citations, desktop, `200%` zoom, and `390×844` legibility (`>= 4.5:1` DOM/canvas contrast, `>= 24/44 px` targets), keyboard focus, session state, zero unintended commands, and plain-English labels.

#### Scenario: Live browser COP connects dual WebSockets, renders Canvas2D and WebGL Sigma, and syncs selection across canvas, graph, and URL hash
- **WHEN** headless Chromium opens `bbops` under explicit `2x` device scale (while allowing `1x` default display density across non-DPR CI software-WebGL suites and preserving failure/cancellation trace artifacts) while `Quadcopter`, `Rover`, and crabbing `SurfaceBoat` `0xB1` peers stream autonomous-orbit UDP telemetry from `internal/mocksitl` and emit Lane 3 `DirectCrsfOverride` or `STATUSTEXT` transitions
- **THEN** `Telemetry` and `Fleet data` reach live/synced with `0` console/`pageerror` faults, `Fleet`/`Vehicle`/`Diagnostics`/`Analysis` render unclipped with `aria-current="page"` and plain-English headings, and `TacticalCanvas`/`VehicleHud`/`Sigma` render DPR-scaled frames with `>= 4.5:1` painted canvas copy and zero white-on-white pills across Dark and Daylight themes
- **AND** plain-English `P1`–`P4` authority badges expose raw protocol tokens in secondary tooltips/`data-*`, while selection, `Related Entities (2-Hop)` `pathSearch`, and enabled hotkeys (`G`, `D`, `B`, `K`, `M`, `L`, `T`, `C`, `H`, `1`–`9`, `Escape`) sync deterministically
- **AND** `internal/e2eharness` delegates all `0xB1` vehicle simulation (default orbiting fleet, pose-less Bench Gate 4, signed C2, and colliding peers) to `internal/mocksitl.Swarm` while retaining `host.StartEphemeral`, external COP contact/corridor fixtures, and PMTiles/WHEP fixtures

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
