## MODIFIED Requirements

### Requirement: Basemap and video-only WebGL2 sensor optics shaders and safety HUD color invariance
`ui/src/lib/viewport/optics/`, `viewport.svelte.ts`, `hotkeys.ts`, and `TacticalCanvas.svelte` SHALL run clean-room GLSL ES 3.00 optics (`normal`, `nvg`, `flir` ramps, `noir`, `500 ms` `intensity` cross-fade, `contrast`/`gain`) strictly inside `.viewport-surface` (basemap, NED grid, or layout-box and aspect-ratio preserving `<video>`), keeping `.safety-hud-canvas` safety hues and panels invariant, binding `O`/`Shift+1..4` without breaking `1`–`9`, syncing `#...` hashes, and falling back safely.

#### Scenario: Optics uniform cross-fade state machine and luminance ramps compute deterministic transitions and clamp bounds
- **WHEN** `OpticsCrossfadeMachine` transitions across `normal`, `nvg`, `flir` (`white-hot`, `black-hot`, `ironbow`), and `noir` (including mid-transition retargeting) with operator `contrast` and `gain` adjustments (`0.5..2.0`, plus out-of-range/non-finite sanitization)
- **THEN** `intensity` advances monotonically along the `500 ms` smoothstep ramp (`0 -> 1`, reversing cleanly on mid-fade return), sets `active === false` once settled on `normal` to stop idle optics-canvas blits, evaluates BT.601 (`0.299R + 0.587G + 0.114B`) luminance ramps deterministically in `[0, 1]`, and clamps invalid `contrast`/`gain` inputs

#### Scenario: WebGL2 optics pass isolates .viewport-surface from .safety-hud-canvas and degrades safely without WebGL2 or on tainted video
- **WHEN** `TacticalCanvas.svelte` activates `nvg`, `flir`, and `noir` presets over MapLibre basemap, NED grid, or an optional `<video>` surface (including cross-origin `SecurityError` and zero-WebGL2 environments) while an armed or faulted UXS vehicle renders on `.safety-hud-canvas` alongside `AuthorityBanner`
- **THEN** the optics `<canvas>` mounts strictly inside `.viewport-surface` (`z-index: 1`) beneath `.safety-hud-canvas` (`z-index: 2`), filters only `.viewport-surface` pixels while leaving `#ef4444`/`#f59e0b`/`#22c55e` HUD colors and Svelte panels invariant, scissor-clears tainted `<video>` boxes transparent on `SecurityError` (or degrades without WebGL2), and disposes GL resources on unmount

#### Scenario: Optics hotkeys, compact drawer, and URL hash preserve 1-9 FleetFilmstrip and compact desktop headroom
- **WHEN** an operator presses `O` or `Shift+1..4` (versus unmodified `1`–`9`, editable targets, or disabled character shortcuts), toggles the non-modal `.viewport-toolbar` Optics drawer (`Escape` focus return), and serializes/hydrates non-default optics state through `#...` URL hashes
- **THEN** unmodified `1`–`9` keep selecting `FleetFilmstrip` entities, `O` cycles optics and `Shift+1..4` jumps to presets `1`–`4` when shortcuts are enabled on non-editable targets, non-default `optics`/`ramp`/`contrast`/`gain` values round-trip while defaults serialize to `""`, and `1024×768`/`200%` zoom keep zero overflow or range-ring occlusion

#### Scenario: Full-surface and non-full-bleed surfaceSlot video elements preserve native aspect ratio and bounding boxes across Normal, NVG, FLIR, and Noir optics
- **WHEN** a caller mounts either a full-surface `object-fit: contain` `<video>` (`16:9` inside a non-`16:9` viewport) or a non-full-bleed inset `<video>` box alongside a basemap canvas inside `TacticalCanvas`'s `surfaceSlot` across `normal`, `nvg`, `flir`, and `noir` presets
- **THEN** `OpticsSurfaceRenderer` preserves both the `<video>` element's CSS bounding box and its native `videoWidth / videoHeight` aspect ratio with opaque letterbox framing without stretching across the full optics canvas
- **AND** active optics filter any uncovered basemap backdrop around a non-full-bleed `<video>` while suppressing map grid lines above a full-surface `<video>`

## ADDED Requirements

### Requirement: Zero-dependency browser WHEP live video store, bandwidth-shedding pause control, and Pilot/COP workspace integration
`ui/src/lib/video/whep.svelte.ts` and workspace components (`PilotWorkspace.svelte`, `CopWorkspace.svelte`, `TacticalCanvas.svelte`, `WorkspaceShell.svelte`, `+page.svelte`) SHALL negotiate zero-dependency `RTCPeerConnection` (`recvonly`) WHEP video from `GET /video/streams` keyed to `#114` vehicle identity with `Live`/`Connecting`/`Paused`/`Unavailable` states, same-origin `Location` `DELETE` teardown, generation fencing, bandwidth-shedding **Pause / Resume Video**, and contact isolation.

#### Scenario: WHEP recvonly state machine transitions across Connecting, Live, Paused, and Unavailable with generation fencing, same-origin Location pinning, and same-sysid ambiguity refusal
- **WHEN** `createVideoStreamStore` reconciles ownship vehicles (exact `<vkey>`, single-vehicle bare `<sysid>`, duplicate-`sysid` peers against bare `<sysid>`, and unconfigured vehicles) across `POST` `application/sdp`, cross-origin vs same-origin `Location` headers, mid-handshake pause/vehicle switches, `Diagnostics`/`Analysis` stage switches, and HTTP/SDP/ICE/track-end failures
- **THEN** matching streams transition `Connecting -> Live` once remote video track and peer connectivity succeed, superseded handshakes abort and immediately `DELETE` any late same-origin `Location` session without mutating state, and cross-origin `Location` headers are never dialed on teardown
- **AND** ambiguous bare-`<sysid>` bindings (`>= 2` peers sharing `sysid`) and failed/ended sessions report `Unavailable`, `Fleet <-> Vehicle` switches reuse the active `MediaStream`, and `Diagnostics`/`Analysis` suspend active peer connections cleanly

#### Scenario: Pause Video closes RTCPeerConnection and deletes the remote WHEP session across vehicle switches without disturbing C2 while external contacts stay isolated
- **WHEN** an operator clicks **Pause Video** on a `Live` or `Connecting` vehicle stream, switches across `1`–`9` ownship vehicles and an `ExternalContactEntityState` (or `poisoned` entity), issues `/control/*` C2 actions, and subsequently clicks **Resume Video** on a configured ownship vehicle
- **THEN** **Pause Video** immediately transitions to `Paused`, closes `RTCPeerConnection`, stops media tracks, and sends same-origin `HTTP DELETE` to shed radio video bandwidth across subsequent vehicle switches while `0xB1` telemetry and `/control/*` actuation proceed undisturbed
- **AND** external contacts and `poisoned` entities withhold all video controls and connections, while **Resume Video** establishes a fresh `Connecting -> Live` session

#### Scenario: Headless Chromium E2E streams synthetic WebRTC loopback video through Pilot and COP workspaces across Normal, NVG, FLIR, and Noir optics
- **WHEN** headless Chromium opens `bbops` with a loopback `-video-config` WHEP stream for `Quadcopter` (`UXS #1`, synthetic `16:9` animated WebRTC video track) alongside unconfigured `Rover` (`UXS #2`) and an external contact, exercises `Fleet` PiP and `Vehicle` letterbox across `Normal`/`NVG`/`FLIR`/`Noir`, toggles **Pause Video** and **Resume Video**, and checks `1024×768` / `200%` zoom layout
- **THEN** `UXS #1` reaches `Video: Live` over browser WebRTC and renders aspect-preserved `16:9` letterboxed video filtered by `NVG`, `FLIR`, and `Noir` inside `.viewport-surface` while `.safety-hud-canvas` `#22c55e` safety pixels remain invariant
- **AND** **Pause Video** issues `DELETE` and transitions to `Paused` before **Resume Video** restores `Live`, `UXS #2` displays `Unavailable`, the external contact withholds all video/authority UI, and zero console/`pageerror` faults or horizontal overflow occur
