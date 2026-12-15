# Add M1b Bench Gate 4 pre-EKF LAN UDP bind, attitude-gated frame selection, and wire DENIED qualification

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When listening for telemetry from a vehicle on a bench local network, add separate telemetry bind-address and peer-allowlist startup options so the ground station keeps its web interface and browser streams on the local machine by default, and refuse any off-machine telemetry bind that omits an explicit peer allowlist or supplies an all-addresses wildcard, rather than exposing browser streams on the local network or allowing unpinned network peers.
- When an operator selects a velocity reference frame before the vehicle reports measured orientation, block body-frame velocity commands on the host with zero outbound packets and disable body-frame selection in the control panel while defaulting and reverting to earth-fixed velocity commands, rather than allowing body-frame commands with unmeasured heading or hiding velocity controls entirely.
- When qualifying pre-estimator bench readiness, verify pose-less health, instant override and trunk-fault bursts, disabled body-frame selection, and unsigned command wire denial in both an automated host integration test and a headless browser test alongside an operator runbook documenting which vehicle authority states block locally versus transmit for wire denial, rather than relying only on unit tests without browser coverage.

Track: design (adds requirements across `host-runtime`, `mavlink-ingest`, `uxs-control`, and `cop-ui`, updates CLI/boot configuration in `cmd/bbops/main.go` and `internal/host/config.go`, and adds attitude-gated actuation and Bench Gate 4 qualification).
Issue: #112
Author: gemini (gemini-4-neon, high)
Approved-by:

## Why

Closing `bbstack` M1b Bench Gate 4 against a physical CM5 + ARK FPV trunk sending `0xB1` MAVLink v2 UDP telemetry over a bench LAN (`bbnav --mavlink-peer <workstation-ip>:14550`) currently hits three gaps: `-bind-host` couples MAVLink UDP `:14550` with unauthenticated UI WebSockets and leaves non-loopback `allowed_peers` wide open; `ControlPanel.svelte` and `internal/control` still allow `body-ned` (`MAV_FRAME_BODY_NED = 8`) velocity setpoints when `!HasAttitude`; and `bbops` lacks a dedicated host + browser pre-EKF Bench Gate 4 qualification test and operator runbook.

## What changes

- Add `-mavlink-bind-host` and repeatable/comma-separated `-mavlink-allow-peer` CLI flags (`cmd/bbops/main.go`, `internal/host/config.go`), keeping HTTP and both UI WebSockets on `127.0.0.1` by default, and fail closed in `internal/mavlink/config.go` when a non-loopback UDP bind lacks explicit non-`/0` `allowed_peers`.
- Expose `HasAttitude` on `mavlink.ActuationTarget` (`internal/mavlink/tracker.go`), refuse `body-ned` `#84` setpoints in `internal/control/service.go` with `409 attitude_unmeasured` (zero UDP frames) when `!HasAttitude`, and disable `Body NED` (defaulting/reverting to `Local NED`) in `ui/src/lib/control/actuation.svelte.ts` and `ui/src/lib/components/ControlPanel.svelte` whenever attitude is unmeasured.
- Add Go host integration (`internal/host/bench_gate4_integration_test.go`) and Playwright browser (`ui/e2e/bench-gate4.spec.ts` + `-bench-gate4` mode in `internal/e2eharness`) Bench Gate 4 qualification tests plus `docs/BENCH_GATE4_RUNBOOK.md`.

## Capabilities and impact

Extends `openspec/specs/host-runtime/spec.md`, `openspec/specs/mavlink-ingest/spec.md`, `openspec/specs/uxs-control/spec.md`, and `openspec/specs/cop-ui/spec.md`. Zero new Go or npm dependencies, zero gate files modified, zero MAVLink signing scope (`#113`), and full `PROVENANCE.md` clean-room compliance.
