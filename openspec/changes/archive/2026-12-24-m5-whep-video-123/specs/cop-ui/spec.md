## MODIFIED Requirements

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

## ADDED Requirements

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
