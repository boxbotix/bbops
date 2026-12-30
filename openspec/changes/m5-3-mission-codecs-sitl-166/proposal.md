# Implement 0xB1 integer MISSION_* codecs, candidate-staged mission store, and 2D Pure Pursuit Rover/SurfaceBoat execution

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the ground station or simulated vehicles encode and decode waypoint mission packets over unsigned or signed links, extend the clean-room standard message codec from nine to seventeen messages by adding the eight integer waypoint mission messages and mission command, frame, state, and result definitions while rejecting legacy floating-point or partial-list mission packets and enforcing each message's exact maximum payload length on decode.
- When the synthetic vehicle simulator runs against the updated upstream stack baseline, add per-vehicle candidate-staged mission upload, read-only download, clear, periodic and transition progress telemetry, optional untrusted and network-signed ingress modes that check the clock window and startup watermark on every non-exempt packet (including velocity nudges and flight-mode changes) before recording replay state while keeping stop exceptions and leaving keyed loopback unchanged, single-shot start, pause, continue, and set-current actuation checking all vehicle readiness and parameter preconditions before canceling active staging or revoking repeat final acknowledgement eligibility, planar line-segment path-following guidance for local simulated ground rovers and surface boats, and manual or failsafe takeover that pauses active runs into stationary hold without automatic resume while keeping default no-mission autonomous orbit behavior unchanged.

Track: design (modifies requirements across two capabilities under `openspec/specs/`: `mavlink-ingest` and `host-runtime`, and adds exported `internal/mavcodec` and `internal/mocksitl` contract surface).
Issue: #166
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:a6cb1704a3d1

## Why

`internal/mavcodec` currently frames only the 9 base `0xB1` messages (`#0`, `#1`, `#31`, `#32`, `#33`, `#76`, `#77`, `#84`, `#253`) without enforcing per-message maximum MAVLink v2 payload lengths above `gomavlib`'s zero-extension reader, and `internal/mocksitl` remains pinned to pre-M2.5 `boxbotix/bbstack` (`327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b`) with no waypoint mission store or 2D Pure Pursuit guidance. Without the binding 17-message `0xB1` integer mission wire codecs and simulator parity pinned to `boxbotix/bbstack` M2.5 (`c3227154686a562c3871e92086ff9cd938d947a9`), downstream GCS mission ingest/actuation (`#167`) and survey planning (`#165`) cannot encode, decode, or qualify `Rover` and `SurfaceBoat` waypoint missions.

## What changes

- Repin `mocksitl.UpstreamBBStackCommit` in `internal/mocksitl/swarm.go` (and provenance notices in `THIRD_PARTY_NOTICES` and `docs/BBSTACK_SITL.md`) to `boxbotix/bbstack` M2.5 `c3227154686a562c3871e92086ff9cd938d947a9`.
- Extend `internal/mavcodec` to the closed 17-message MIT `common.xml` (`b864fb4d6da1ca9edf41ca23669e9a1b5543329c`) `0xB1` contract by adding `#42 MISSION_CURRENT`, `#43 MISSION_REQUEST_LIST`, `#44 MISSION_COUNT`, `#45 MISSION_CLEAR_ALL`, `#46 MISSION_ITEM_REACHED`, `#47 MISSION_ACK`, `#51 MISSION_REQUEST_INT`, and `#73 MISSION_ITEM_INT` (keeping `#37/#38/#39/#40/#41` rejected with `ErrUnsupportedMessage` and enforcing `1..=maxPayloadLen` on `DecodeFrame` and `DecodeVerifiedFrame`), plus mission `MAV_CMD`, `MAV_FRAME`, `MAV_MISSION_TYPE`, `MAV_MISSION_RESULT`, and `MISSION_STATE` constants, golden X.25 wire-oracle tests, and `FuzzDecodeFrame` coverage.
- Implement `bbstack` `c3227154`'s sans-I/O candidate-staged `1..=128` mission store, upload/download/clear handshakes (`500 ms` `#51` retry, `1,500 ms` timeout -> `MAV_MISSION_OPERATION_CANCELLED`, `seq < next_seq` duplicate preservation without deadline reset, distinct failure/timeout vs accepted `300`/`193(1)` vs accepted `#45` cancellation outcomes, accepted-only `#44`/`#45`/`300`/`193(1)` repeat-ACK eligibility invalidation, and `NO_MISSION` `total = 65535` vs empty download `count = 0`), optional `PeerSpec.Ingress` modes (`LoopbackTrusted` default leaving keyed loopback unchanged, `NetworkSigned` 5 s clock bound & startup watermark on every non-exempt frame including `#84` and mode changes before replay commit with stop-exempt `#0`/`17`/`400(0)`/`193(0)`/`176(Hold)`, `UntrustedNetworkTelemetryOnly` denial/drop), single-shot `#76 -> #77` `300`/`193`/`224` commands (full § 4 parameter & armed/authority/trunk/pose readiness checks before staging cancellation, `Rover`/`SurfaceBoat` `SitlLocal` allowlist, `Running` as `P3 AutonomousVelocity`, `224` `MAV_RESULT_FAILED` on empty/out-of-range and `Completed -> Paused` on `param2 == 1.0`), 2D Pure Pursuit `Rover` (`2.0 m/s`, `2.0 m`) & `SurfaceBoat` (`1.5 m/s`, `3.0 m`, `param2` `[0.5, 50.0] m` override) guidance, and `P1`/`P2` teleop takeover (`-> P3 HoldPosition` on release)/`P3` Hold/`P4`/disarm/lost-GCS-continuation laws in `internal/mocksitl`, backed by reference-model history tests and `ateam mutate` detections.

## Capabilities and impact

Modifies `openspec/specs/mavlink-ingest/spec.md` and `openspec/specs/host-runtime/spec.md`; adds zero external dependencies and touches zero gate files.
