## Context

- **CLI flags & host listener wiring (`cmd/bbops/main.go:47-75`, `internal/host/config.go:68-80,262-302,606-647`, `internal/host/runtime.go:483-496`, `internal/host/config_test.go:1529-1554`):** `-bind-host` (`PortOverrides.BindHost`) overrides `telemetry-websocket`, `graph-websocket`, and `mavlink-ingest` together. There are no MAVLink-specific bind-host or peer-allowlist overrides on `cmd/bbops` or `PortOverrides`.
- **MAVLink UDP peer allowlist (`internal/mavlink/config.go:218-283`, `internal/mavlink/tracker.go:972-1020`, `internal/mavlink/mavlink_test.go:133-150,2703-2733`):** `resolveAllowedPeers` defaults loopback hosts (`127.0.0.0/8`, `::1`, `localhost`) to loopback prefixes, but returns `nil, nil` for non-loopback hosts (`""`, `0.0.0.0`, `::`, LAN IPs) when `allowed_peers` is omitted, which causes `Tracker.peerAllowed` (`tracker.go:1010-1012`) to accept every UDP sender.
- **Attitude-gated `#84` teleop (`internal/mavlink/tracker.go:126-155,293,1842,2397-2438`, `internal/control/service.go:1811-1872,2263-2549`, `internal/control/control_test.go:518-548`, `internal/host/control_integration_test.go:94-154`):** `vehicleSession.hasAttitude` is tracked in `internal/mavlink` but not exposed on `ActuationTarget`; `validateTeleopTarget` does not check `HasAttitude` when `coordFrame == MAVFrameBodyNED`. Existing tests `control_test.go:519` and `control_integration_test.go:140` send `body-ned` without setting `HasAttitude` / sending `#31`.
- **UI frame selector & pre-EKF state (`ui/src/lib/stores/skg.svelte.ts:170,1043-1046,1102`, `ui/src/lib/hud/view-model.ts:909-911,1034-1037`, `ui/src/lib/control/actuation.svelte.ts:156-175,645-760,836,1555-1631,2063-2067`, `ui/src/lib/components/ControlPanel.svelte:584-596`):** `resolveVehiclePose` already derives `hasAttitude` across `WS #1` and `WS #2`, and `actuation.svelte.ts` defaults `frame` to `"local-ned"`, but `LiveActuationSafety`, `ActuationController.setFrame`, and `ControlPanel.svelte` `<option value="body-ned">` do not gate on `hasAttitude`.
- **Qualification harness & docs (`internal/e2eharness/harness.go:46-71,872-950`, `internal/e2eharness/cmd/e2eharness/main.go:65-93`, `ui/e2e/fixtures.ts:286-296`, `internal/control/service.go:1919-1951`, `docs/BBSTACK_SITL.md:1-111`):** `e2eharness` only seeds 3 full-pose `sitl-local` vehicles; `validateCommandTarget` locally gates `P1 direct-crsf-override` (`409`) and armed `P4 mcu-failsafe` (`409`, except `Disarm`), while `P2 companion-teleop`, `P3 companion-autonomous`, and disarmed `P4` transmit `#76` on the wire. `docs/BENCH_GATE4_RUNBOOK.md` does not yet exist.

## Goals / Non-Goals

- **Goals:** Decouple MAVLink UDP LAN binding and explicit peer pinning from loopback HTTP/WS listeners and fail closed on unpinned non-loopback UDP binds; refuse `body-ned` `#84` setpoints when `!HasAttitude` in Go and disable/revert `Body NED` in the UI; prove pre-EKF Bench Gate 4 readiness end-to-end across host and browser tests; document exact workstation + CM5 invocation and local-gate vs wire-`DENIED` behavior in `docs/BENCH_GATE4_RUNBOOK.md`.
- **Non-Goals:** MAVLink v2 SHA-256 signing or post-connect actuation holdoff (`#113`), loopback `Host`-header DNS-rebinding hardening (`#106`), changing default `127.0.0.1` HTTP/WebSocket binds, or altering `0xB1` wire formats.

## Decisions

### Decision 1: Decoupled MAVLink LAN UDP Bind & Fail-Closed Peer Allowlist (`cmd/bbops/main.go`, `internal/host/config.go`, `internal/mavlink/config.go`)

- **Option A (Add `-mavlink-bind-host` + `-mavlink-allow-peer` and fail closed on unpinned non-loopback UDP binds — Recommended):** Add `-mavlink-bind-host` (`PortOverrides.MAVLinkBindHost`) and repeatable/comma-separated `-mavlink-allow-peer` (`PortOverrides.MAVLinkAllowedPeers`). Keep `-bind-host` backward-compatible for explicit WebSocket+UDP overrides, with `-mavlink-bind-host` taking precedence for `mavlink-ingest` so HTTP (`:8080`) and both UI WebSockets (`:8081`, `:8082`) remain on `127.0.0.1` by default. In `internal/mavlink/config.go` (`resolveAllowedPeers`), return an error whenever `udpHost` is non-loopback (`""`, `0.0.0.0`, `::`, LAN IP, or non-`localhost` host) and `allowed_peers` is empty, and reject `/0` catch-all CIDRs (`0.0.0.0/0`, `::/0`).
  - *Cost & Blast Radius:* ~90 LOC across 3 files plus tests; updates 2 existing wide-open `0.0.0.0` unit assertions in `internal/mavlink/mavlink_test.go:133-149,2711-2717`.
  - *Forecloses:* Unpinned wide-open non-loopback MAVLink UDP listeners without an explicit peer IP or non-`/0` CIDR.
- **Option B (Keep `-bind-host` coupled and add only `-mavlink-allow-peer`):** Forces operators to expose unauthenticated `:8081`/`:8082` UI WebSockets on the bench LAN whenever listening for the CM5.
  - *Cost & Blast Radius:* Directly leaves Gap #1 open.
  - *Forecloses:* Loopback-only UI WebSocket isolation on a bench LAN.
- **Adopter Seam:** Bench operators run `bbops -mavlink-bind-host <workstation-lan-ip> -mavlink-allow-peer <cm5-ip>` (or CIDR). If adopters do nothing on default loopback (`127.0.0.1`), existing behavior is unchanged; existing custom configs binding a non-loopback MAVLink UDP host without `allowed_peers` now fail validation offline (`-validate`) until an explicit peer/CIDR is supplied.

### Decision 2: Attitude-Gated `body-ned` Refusal & UI Fallback (`internal/mavlink/tracker.go`, `internal/control/service.go`, `ui/src/lib/control/actuation.svelte.ts`, `ui/src/lib/components/ControlPanel.svelte`)

- **Option A (Expose `ActuationTarget.HasAttitude`, refuse `body-ned` with `409 attitude_unmeasured` when `!HasAttitude`, and disable/revert `Body NED` in UI — Recommended):** Add `HasAttitude bool` to `mavlink.ActuationTarget` (`tracker.go:126-155,2408-2437`). In `control.Service.SubmitTeleop` (`validateTeleopTarget` at both initial and egress-locked checks), reject `MAVFrameBodyNED` when `!target.HasAttitude` with `409` (`attitude_unmeasured`, zero UDP frames), while allowing `local-ned` and `Stop` lease releases. In `actuation.svelte.ts`, expose `hasAttitude` on `LiveActuationSafety` (reusing `resolveVehiclePose(...).hasAttitude`) and on `ActuationController` (tracking `reconcileVehicle` + `onKinematicsAccepted`), auto-reverting `frame` to `"local-ned"` and refusing `setFrame("body-ned")` while `!hasAttitude`; disable `<option value="body-ned">` in `ControlPanel.svelte:594`.
  - *Cost & Blast Radius:* ~55 LOC across Go and UI plus tests; requires setting `HasAttitude: true` / sending `#31` in the 2 existing `body-ned` positive tests (`control_test.go:519`, `control_integration_test.go:140`).
  - *Forecloses:* Sending `MAV_FRAME_BODY_NED` setpoints to a pre-EKF vehicle with unmeasured orientation.
- **Option B (UI-only `<option disabled>` without backend enforcement):** Direct `/control/teleop` callers or race windows could still emit `MAV_FRAME_BODY_NED` without measured attitude, violating defense-in-depth at the Go trust boundary.
  - *Cost & Blast Radius:* Fails Gap #2 and DoD bullet 2.
  - *Forecloses:* Server-enforced frame safety.
- **Adopter Seam:** `local-ned` remains the default frame; once `#31 ATTITUDE_QUATERNION` arrives, `Body NED` enables automatically in UI and backend without re-selecting the vehicle. Callers doing nothing stay on `local-ned`.

### Decision 3: Host + Browser Bench Gate 4 Qualification & Operator Runbook (`internal/host/bench_gate4_integration_test.go`, `internal/e2eharness`, `ui/e2e/bench-gate4.spec.ts`, `docs/BENCH_GATE4_RUNBOOK.md`)

- **Option A (Dedicated Go host integration test + Playwright Chromium E2E spec via `-bench-gate4` harness mode + `docs/BENCH_GATE4_RUNBOOK.md` — Recommended):** Add `internal/host/bench_gate4_integration_test.go` covering decoupled UDP bind/allowlist, pose-less `direct-bench` ingest (`#0`+`#1`+`#253` only), instant RC-override & trunk-pull Lane 3 bursts, `body-ned` refusal vs `local-ned` acceptance, and unsigned `#76` -> wire `MAV_RESULT_DENIED` (`rejected` without vehicle mutation). Add additive `-bench-gate4` mode in `internal/e2eharness` + `benchGate4Stack` fixture in `ui/e2e/fixtures.ts` + `ui/e2e/bench-gate4.spec.ts` verifying the compiled UI renders all Bench Gate 4 telemetry, disabled `Body NED`, instant bursts, and wire `MAV_RESULT_DENIED` cleanly in Chromium. Add `docs/BENCH_GATE4_RUNBOOK.md` with exact workstation + CM5 commands and the local-gate vs wire-`DENIED` authority table.
  - *Cost & Blast Radius:* Additive test files, small `-bench-gate4` flag branch in `e2eharness`, and one markdown runbook; zero impact on existing `copStack` E2E specs or gate files (`Taskfile.yml` discovers `ui/e2e/*.spec.ts` automatically).
  - *Forecloses:* Regressions slipping through between host WebSockets and compiled Svelte 5 components.
- **Option B (Go integration test + jsdom Vitest only, no browser E2E):** Leaves real Chromium rendering, `ui/build` hydration, and dual-WebSocket live bursts untested for Bench Gate 4.
  - *Cost & Blast Radius:* Misses real-browser verification of `AuthorityBanner`, `ControlPanel`, and `TacticalCanvas` on pose-less `direct-bench` telemetry.
  - *Forecloses:* Full-stack browser proof for Gate 4.
- **Adopter Seam:** `task test` and `task test:e2e` automatically run the new qualification tests; existing `e2eharness` callers without `-bench-gate4` see zero behavior change.

## Risks / Trade-offs

- **Existing tests sending `body-ned` without `#31` or binding `0.0.0.0` without `allowed_peers`:** `internal/mavlink/mavlink_test.go:133-149,2711-2717`, `internal/control/control_test.go:519`, and `internal/host/control_integration_test.go:140` explicitly exercise the old permissive behavior and will be updated alongside new negative/positive tests for both boundaries.

## Migration Plan

1. Obtain proposal/design approval at the current digest (`proposal.md`, `design.md`, `specs/{host-runtime,mavlink-ingest,uxs-control,cop-ui}/spec.md`).
2. Implement Decision 1 (decoupled MAVLink LAN bind flags + fail-closed `allowed_peers`) and Decision 2 (`HasAttitude` backend + UI `body-ned` gating) with unit tests, `ateam mutate`, and 6-step UI mutation checks.
3. Implement Decision 3 (`bench_gate4_integration_test.go`, `-bench-gate4` harness mode + `ui/e2e/bench-gate4.spec.ts`, `docs/BENCH_GATE4_RUNBOOK.md`), run `task verify`, and archive after approving review.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, and 3A unless another option is named).
