# Add per-vehicle WHEP WebRTC live video stream, Pilot/COP video pane, and aspect-preserving WebGL2 optics

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When an operator configures live camera streams for vehicles on the ground station, validate the optional stream configuration file offline before binding network sockets by checking canonical vehicle identities, rejecting embedded credentials, query tokens, fragments, and unsafe network addresses, requiring explicit origin allowlisting for non-local camera servers, and serving read-only stream discovery metadata on a same-origin host route with zero media transcoding or packet relay in the host binary, rather than relaying video through the server or deferring address checks until a browser connects.
- When an operator views a vehicle with a configured camera stream or sheds video bandwidth over a degraded wireless link, negotiate a direct receive-only browser peer connection to the camera endpoint with explicit live, connecting, paused, and unavailable states, refuse ambiguous single-number stream bindings when multiple vehicles share a system number, pin session teardown requests to the camera origin, and make pausing immediately close the peer connection and remote session without disturbing telemetry or vehicle control, rather than pausing only local playback while media packets keep traversing the radio link.
- When an operator views live vehicle video in the vehicle workspace or the fleet tactical map across normal, night-vision, thermal, and high-contrast optical presets, mount the non-interactive video surface inside the viewport surface beneath the safety overlay, preserve both the video element layout box and its native aspect ratio with letterbox framing alongside any uncovered basemap backdrop, degrade cleanly to unfiltered playback if cross-origin texture access is blocked, and withhold all video controls on external contacts, rather than stretching video across the full canvas or altering reserved safety colors.

Track: design (adds Requirements to `openspec/specs/host-runtime` and `openspec/specs/cop-ui`, modifies `cop-ui` WebGL2 optics `<video>` layout preservation, and touches `cmd/bbops` and `internal/host` `-validate` and startup paths).
Issue: #123
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

With the `M5` pure-IP boundary behind the per-node Gateworks router (`#122`) and canonical `(endpoint, sysid)` vehicle identity (`#114`), operators need low-latency live vehicle camera feeds in `bbops` without embedding media codecs or RTP relays in the Go binary. Although `TacticalCanvas.svelte` (`#18`) already compiles WebGL2 `normal`, `nvg`, `flir`, and `noir` shaders inside `.viewport-surface`, `bbops` currently lacks per-vehicle WHEP stream configuration and offline `-validate` URL/origin checks, a browser WHEP `RTCPeerConnection` client store with radio bandwidth-shedding **Pause / Resume Video**, and aspect-ratio / bounding-box preserving `<video>` rendering (`#99` item 5).

## What changes

- Add optional set-tracked `-video-config <path>` (`host.ValidateVideoConfig`, `host.Options.VideoConfigPath` / `VideoConfig`) in `cmd/bbops` and `internal/host` validating `#114` vehicle identities (`<vkey>`, 6-part `robotics.uxs.vehicle` entity ID, or unambiguous bare `<sysid>`), credential/query/fragment-free `http`/`https` `whep_url` endpoints, unconditional unsafe-IP blocking, and `allowed_origins` for non-loopback camera origins offline before socket bind, plus readiness-gated (`503`), Host/Origin-allowlisted (`403`) `GET /video/streams` read-only metadata (`ui/Caddyfile` `/video` & `/video/*`) shaped for OGC CS API Part 2 `Datastreams` exposure with zero Go media relay or KV persistence.
- Add a zero-dependency Svelte 5 Runes WHEP client store (`ui/src/lib/video/whep.svelte.ts`) driving `RTCPeerConnection` (`recvonly`) SDP offer/answer (`POST` `application/sdp`) and same-origin-pinned `Location` session `DELETE` teardown with explicit `Live`, `Connecting`, `Paused`, and `Unavailable` states, generation-fenced async handshakes, `#114` duplicate-`sysid` ambiguity refusal on bare-`sysid` configs, seamless `Fleet <-> Vehicle` `MediaStream` handoff, automatic suspension in `Diagnostics`/`Analysis`, and a persistent operator **Pause / Resume Video** latch that closes WebRTC media transport over degraded HaLow/5G links without disturbing `0xB1` telemetry or `/control/*` C2.
- Preserve `<video>` CSS bounding boxes and intrinsic `videoWidth / videoHeight` aspect-ratio letterboxing (`#99` item 5, plus two-pass backdrop + inset PiP optics compositing and `SecurityError` transparent scissor fallback) in `OpticsSurfaceRenderer` and `TacticalCanvas.svelte`, mount live `<video>` into `PilotWorkspace` (`Vehicle`) and `CopWorkspace` (`Fleet`) via `surfaceSlot` beneath `.safety-hud-canvas` while keeping safety hues, keyboard `Tab` order, external-contact isolation, and `1024×768` / `200%` zoom layout invariant, and qualify with Go/Vitest unit + mutation checks (`detection`) and Playwright Chromium synthetic WebRTC loopback E2E (`ui/e2e/whep-video.spec.ts`).

## Capabilities and impact

Modifies `openspec/specs/{host-runtime,cop-ui}/spec.md` and `ui/Caddyfile`, adds zero Go or npm dependencies, touches zero gate files, and adds zero media transcoding or packet relay to `bbops`.
