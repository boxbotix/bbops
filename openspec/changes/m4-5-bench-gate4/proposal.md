# Add M1b Bench Gate 4 pre-EKF LAN UDP bind, attitude-gated frame selection, and wire DENIED qualification

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When listening for telemetry from a vehicle on a bench local network, add separate telemetry bind-address and repeatable single-entry peer-allowlist startup options, consume an upstream engine release that binds the web server to the local machine at socket creation, verify the actual bound addresses of the web server and both browser streams, and refuse any off-machine telemetry bind without an explicit peer allowlist or with an all-addresses wildcard after address normalization, rather than exposing web or browser listeners on the local network or allowing unpinned peers.
- When an operator selects a velocity reference frame before the vehicle reports measured orientation, block body-frame velocity commands on the host with zero outbound packets while keeping stop releases working, and disable body-frame selection in the control panel while defaulting and reverting to earth-fixed velocity commands, rather than allowing body-frame commands with unmeasured heading or hiding velocity controls entirely.
- When qualifying pre-estimator bench readiness, run the full pose-less bench sequence once through the real ground station and headless browser using the existing browser stack fixture for rendered health, override and trunk-fault transitions, frame selection, and wire denial, pair it with focused host checks for socket bindings, peer admission, zero outbound packets, and command acknowledgement settlement, and document the physical bench procedure in a dedicated runbook, rather than duplicating the entire sequence in two separate harnesses or omitting real browser checks.

Track: design (adds requirements across `host-runtime`, `mavlink-ingest`, `uxs-control`, and `cop-ui`, bumps `github.com/c360studio/semengine` for socket-level loopback HTTP binding, updates CLI/boot listener wiring, and adds attitude-gated teleop and Bench Gate 4 qualification).
Issue: #112
Author: gemini (gemini-4-neon, high)
Approved-by:
Judged-by: codex (gpt-6.2-astra, high) sha256:768b20b3fcc4

## Why

Closing `bbstack` M1b Bench Gate 4 against a physical CM5 + ARK FPV trunk sending `0xB1` MAVLink v2 UDP telemetry over a bench LAN (`bbnav --mavlink-peer <workstation-ip>:14550`) hits three gaps: `-bind-host` couples MAVLink UDP `:14550` with unauthenticated UI WebSockets while `semengine`'s `service-manager` HTTP socket binds wildcard `:<port>` and non-loopback `allowed_peers` defaults wide open; `ControlPanel.svelte` and `internal/control` still allow `body-ned` (`MAV_FRAME_BODY_NED = 8`) velocity setpoints when `!HasAttitude`; and `bbops` lacks a pre-EKF Bench Gate 4 qualification suite and operator runbook.

## What changes

- Consume a released `C360Studio/semengine` version supporting `http_host` at socket creation so the default HTTP listener binds `127.0.0.1:8080`, add `-mavlink-bind-host` and repeatable single-value `-mavlink-allow-peer` CLI flags (`cmd/bbops/main.go`, `internal/host/config.go`), verify actual bound addresses of HTTP and both UI WebSockets under `-mavlink-bind-host`, and fail closed in `internal/mavlink/config.go` on unpinned non-loopback UDP binds or post-normalization `/0` prefixes (including `::ffff:0.0.0.0/96`).
- Expose `HasAttitude` on `mavlink.ActuationTarget` (`internal/mavlink/tracker.go`), refuse `body-ned` `#84` setpoints in `internal/control/service.go` (`409 attitude_unmeasured`, zero UDP frames) when `!HasAttitude` while preserving `local-ned` and `Stop`, and disable `Body NED` (defaulting/reverting to `Local NED`) in `actuation.svelte.ts` and `ControlPanel.svelte` while `!hasAttitude`.
- Run one pose-less Bench Gate 4 qualification sequence through the real host and Playwright browser (`internal/e2eharness` + `ui/e2e/fixtures.ts` + `ui/e2e/bench-gate4.spec.ts`), add focused Go checks for socket binds, peer admission, zero outbound packets, and command/ACK `DENIED` settlement, and add `docs/BENCH_GATE4_RUNBOOK.md`.

## Capabilities and impact

Extends `openspec/specs/host-runtime/spec.md`, `openspec/specs/mavlink-ingest/spec.md`, `openspec/specs/uxs-control/spec.md`, and `openspec/specs/cop-ui/spec.md`. Bumps existing `github.com/c360studio/semengine` for `http_host` support with zero new third-party dependencies, zero gate files modified, zero MAVLink signing scope (`#113`), and full `PROVENANCE.md` clean-room compliance.
