## Context

- **CLI flags, host listener wiring & `semengine` HTTP socket (`cmd/bbops/main.go:47-75`, `internal/host/config.go:68-80,262-302,510,606-647`, `internal/host/runtime.go:433-452,483-496,966`, `go.mod:7`):** `-bind-host` couples `telemetry-websocket`, `graph-websocket`, and `mavlink-ingest`. Embedded NATS (`runtime.go:966`) and `output/websocket` (`semengine@v0.1.0-alpha.7/output/websocket/websocket.go:190`, `configs/bbops.json:277,308`) already bind `127.0.0.1`, but `semengine`'s `service-manager` unconditionally executes `net.Listen("tcp", ":"+strconv.Itoa(cfg.HTTPPort))` (`semengine@v0.1.0-alpha.7/service/service_manager.go:155-167,359`, `service/service_manager_http.go:75`), and `service.ManagerConfig` (`service/service_manager_config.go:10-28`) has no `http_host` field in `v0.1.0-alpha.7` through upstream `v0.1.0-alpha.17`. `config.go:510` only builds a client URL.
- **MAVLink UDP peer allowlist (`internal/mavlink/config.go:218-283`, `internal/mavlink/tracker.go:972-1020`, `internal/mavlink/mavlink_test.go:133-150,2703-2733`):** `resolveAllowedPeers` defaults loopback hosts to `127.0.0.0/8` + `::1/128`, but returns `nil, nil` for non-loopback hosts when `allowed_peers` is omitted, causing `Tracker.peerAllowed` (`tracker.go:1010-1012`) to admit all peers. Prefix parsing (`config.go:262-274`) normalizes IPv4-mapped IPv6 prefixes (`bits -= 96` when `bits >= 96`), so `::ffff:0.0.0.0/96` normalizes to `0.0.0.0/0` (and `Is4In6()` with `bits < 96` covers all IPv4).
- **Attitude-gated `#84` teleop (`internal/mavlink/tracker.go:126-155,293,1842,2397-2438`, `internal/control/service.go:1811-1872,2263-2549`, `internal/control/control_test.go:518-548`, `internal/host/control_integration_test.go:94-154`):** `vehicleSession.hasAttitude` is not exposed on `ActuationTarget`, and `validateTeleopTarget` does not check `HasAttitude` for `MAVFrameBodyNED`.
- **UI frame selector & pose state (`ui/src/lib/stores/skg.svelte.ts:170,1043-1046,1102`, `ui/src/lib/hud/view-model.ts:909-911,1034-1037`, `ui/src/lib/control/actuation.svelte.ts:156-175,645-760,836,1555-1631,2063-2067`, `ui/src/lib/components/ControlPanel.svelte:584-596`):** `resolveVehiclePose` already derives `hasAttitude` across `WS #1`/`WS #2`, and `actuation.svelte.ts` defaults `frame` to `"local-ned"`, but neither `ActuationController` nor `ControlPanel.svelte` gates `body-ned` on `hasAttitude`.
- **Playwright fixture & command gates (`internal/e2eharness/harness.go:46-71,872-950`, `internal/e2eharness/cmd/e2eharness/main.go:65-93`, `ui/e2e/fixtures.ts:286-296`, `internal/control/service.go:1919-1951`, `docs/BBSTACK_SITL.md:1-111`):** `validateCommandTarget` locally gates `P1 direct-crsf-override` (`409`) and armed `P4 mcu-failsafe` (`409`, except `Disarm`), while `P2`, `P3`, and disarmed `P4` transmit `#76` on the wire.

## Goals / Non-Goals

- **Goals:** Consume an upstream `C360Studio/semengine` release supporting `http_host` at socket creation so HTTP binds `127.0.0.1:8080` by default; decouple MAVLink LAN UDP bind/peer pinning from loopback HTTP and UI WebSockets and verify actual bound addresses; fail closed on unpinned non-loopback UDP binds and post-normalization `/0` prefixes; enforce attitude-gated `body-ned` refusal in Go and UI; run one real host+browser Bench Gate 4 qualification plus focused Go checks and `docs/BENCH_GATE4_RUNBOOK.md`.
- **Non-Goals:** MAVLink v2 SHA-256 signing or post-connect holdoff (`#113`), Host-header DNS-rebinding hardening (`#106`), interim HTTP middleware request guards, or altering `0xB1` wire formats.

## Decisions

### Decision 1: Decoupled MAVLink LAN UDP Bind, Upstream `semengine` `http_host` Socket Bind & Peer Allowlist (`cmd/bbops/main.go`, `internal/host/config.go`, `internal/mavlink/config.go`, `configs/bbops.json`, `go.mod`)

- **Option 1A (Consume upstream `C360Studio/semengine` `http_host` release + decoupled `-mavlink-bind-host` and repeatable single-value `-mavlink-allow-peer` — Recommended, chosen by OQ1 ruling `#issuecomment-7742476027`):** Consume the upstream `C360Studio/semengine` release with `http_host` support (`service.ManagerConfig.HTTPHost` applied in `service_manager_http.go:75`) and configure the default HTTP listener in `configs/bbops.json` as `127.0.0.1:8080`. Keep the existing scope of `-bind-host` for WebSockets and MAVLink UDP. Set the service-manager HTTP bind from its `http_host` configuration, defaulting to `127.0.0.1`. Apply `-mavlink-bind-host` only to the MAVLink UDP listener. Add repeatable single-value `-mavlink-allow-peer` (`PortOverrides.MAVLinkAllowedPeers`, one IP or CIDR per occurrence, applied to effective `mavlink-ingest` config). In `internal/mavlink/config.go` (`resolveAllowedPeers`), fail closed on any non-loopback `udpHost` without explicit `allowed_peers`, and reject catch-all `/0` prefixes **after** address normalization (`0.0.0.0/0`, `::/0`, and IPv4-mapped `::ffff:0.0.0.0/96` or `Is4In6()` with `bits <= 96`). With the MAVLink LAN override active, verify that the actual HTTP and both UI WebSocket listeners are bound to `127.0.0.1`.
  - *Cost & Blast Radius:* Upstream `C360Studio/semengine` `http_host` release + `go.mod` bump + ~95 LOC in `bbops`; updates 2 legacy wildcard tests (`mavlink_test.go:133-149,2711-2717`). Enforces the loopback requirement once at socket creation with zero interim middleware or retirement debt.
  - *Forecloses:* Implementing Task 2 before the upstream `C360Studio/semengine` `http_host` tag is released, and any wildcard TCP exposure on `:8080`.
- **Option 1B (Rejected per OQ1 ruling `#issuecomment-7742476027` — Keep `v0.1.0-alpha.7` with a `403` `RemoteAddr` middleware guard):** Leaves `:8080` bound to all interfaces at socket creation and adds interim middleware + retirement debt while leaving `#112`'s socket-bind criterion unmet.
  - *Cost & Blast Radius:* Extra middleware, shortcut/runbook caveat, and follow-up retirement work. *Forecloses:* Kernel-level `127.0.0.1` HTTP bind in `#112`.
- **Adopter Seam:** Bench operators run `bbops -mavlink-bind-host <lan-ip> -mavlink-allow-peer <cm5-ip>` (repeating `-mavlink-allow-peer` for extra peers). Default loopback users see no CLI change; non-loopback custom configs without `allowed_peers` now fail offline validation.

### Decision 2: Attitude-Gated `body-ned` Refusal & UI Fallback (`internal/mavlink/tracker.go`, `internal/control/service.go`, `ui/src/lib/control/actuation.svelte.ts`, `ui/src/lib/components/ControlPanel.svelte`)

- **Option 2A (Dual host + UI attitude gate reusing tracker bit and `resolveVehiclePose` — Recommended):** Expose `HasAttitude bool` on `mavlink.ActuationTarget` (`tracker.go:126-155,2408-2437`). In `control.Service.SubmitTeleop` (`validateTeleopTarget`), reject `MAVFrameBodyNED` when `!target.HasAttitude` with `409` (`attitude_unmeasured`, zero UDP frames) while keeping `local-ned` and `Stop` available. In `actuation.svelte.ts`, expose `hasAttitude` on `LiveActuationSafety` (via `resolveVehiclePose`) and `ActuationController` (`reconcileVehicle` + `onKinematicsAccepted`), reverting/locking to `"local-ned"` when `!hasAttitude`, and disable `<option value="body-ned">` in `ControlPanel.svelte:594`.
  - *Cost & Blast Radius:* ~55 LOC + tests; updates 2 existing tests sending `body-ned` without `#31` (`control_test.go:519`, `control_integration_test.go:140`).
  - *Forecloses:* Sending `MAV_FRAME_BODY_NED` setpoints to pre-EKF vehicles with unmeasured attitude.
- **Option 2B (UI-only `<option disabled>` without backend check):** Leaves `/control/teleop` trust boundary unprotected.
  - *Cost & Blast Radius:* Fails Gap #2 defense-in-depth. *Forecloses:* Server-enforced frame safety.
- **Adopter Seam:** `local-ned` stays default; once `#31 ATTITUDE_QUATERNION` arrives, `Body NED` enables automatically. Callers doing nothing stay on `local-ned`.

### Decision 3: Single Host+Browser Bench Gate 4 Qualification, Focused Go Checks & Runbook (`internal/e2eharness`, `ui/e2e/bench-gate4.spec.ts`, `internal/host`, `docs/BENCH_GATE4_RUNBOOK.md`)

- **Option 3A (Single host+browser Playwright pass using existing stack fixture with bench inputs + focused Go boundary checks + runbook — Recommended):** Run the full pose-less `direct-bench` sequence once through the real `bbops` host and Chromium via `ui/e2e/fixtures.ts` (`-bench-gate4` mode in `internal/e2eharness`, `ui/e2e/bench-gate4.spec.ts`), asserting rendered health (`Bench`, domain, `Clock: LOCKED`, `Trunk: OK`, `P2 CompanionTeleop`, mode, `DISARMED`, no `LINK LOST`), RC-override & trunk-pull bursts, disabled `Body NED`, and wire `MAV_RESULT_DENIED` without UI state mutation. Keep Go tests focused on what the browser cannot prove: actual bound socket addresses (HTTP + both WebSockets under `-mavlink-bind-host`), peer allowlist admission/rejection (including normalized `/0`), zero outbound UDP packets on refused `body-ned`, and `#76` -> `#77 (MAV_RESULT_DENIED)` settlement without vehicle mutation. Document physical CM5 + workstation setup and the local-gate vs wire-`DENIED` authority matrix in `docs/BENCH_GATE4_RUNBOOK.md`.
  - *Cost & Blast Radius:* Zero duplicate full-scenario host harness; additive `-bench-gate4` harness mode + `ui/e2e/bench-gate4.spec.ts` + focused Go tests + 1 runbook; zero gate files touched.
  - *Forecloses:* Maintaining two redundant full-sequence Bench Gate 4 replays.
- **Option 3B (Full duplicate host Go replay plus browser E2E):** Duplicates the entire bench sequence across Go and Playwright with extra maintenance cost.
  - *Cost & Blast Radius:* Higher test maintenance with no additional coverage. *Forecloses:* Lean qualification suite.
- **Adopter Seam:** `task test` and `task test:e2e` run the new checks automatically; existing `copStack` E2E specs are unchanged.

## Risks / Trade-offs

- **Upstream `C360Studio/semengine` release prerequisite:** Task 2 cannot complete its `go.mod` bump and runtime HTTP socket-bind verification until a released `C360Studio/semengine` tag with `http_host` support is published by the owner.
- **Existing tests updated:** `mavlink_test.go:133-149,2711-2717`, `control_test.go:519`, and `control_integration_test.go:140` exercise the old permissive defaults and will be updated alongside new negative/positive coverage.

## Migration Plan

1. Obtain approval on the current digest (`proposal.md`, `design.md`, `specs/{host-runtime,mavlink-ingest,uxs-control,cop-ui}/spec.md`).
2. Consume the released `C360Studio/semengine` tag with `http_host` support and implement Tasks 2–5 with independent-oracle tests, `ateam mutate`, and 6-step UI mutation checks; run `task verify`.

## Open Questions

None beyond proposal approval (`OQ1` resolved in `#issuecomment-7742476027` in favor of Option 1A; `Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, and 3A unless another option is named).
