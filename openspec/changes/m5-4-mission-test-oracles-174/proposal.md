# Make mocksitl takeover matrix and Playwright mission journey able to fail

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the synthetic simulator test suite exercises mission pause, resume, fault, and disarm takeovers, require every step to verify its awaited wire response and active motion transition before checking the next stop state, drop the redundant self-comparison on the simulator's upstream contract pin while retaining its peer ingress validation checks, and give the literal contract fixture test a pin-neutral name so broken resume handling fails the test suite without leaving stale pin names behind.
- When the headless browser mission journey tests survey planning and execution, capture each vehicle's mission upload request and verify the exact expected waypoint count across staging, submitted waypoints, and confirmed read-back upload status alongside ready state, check with an independent half-plane geometric calculation allowing for coordinate rounding that every submitted waypoint lies inside the drawn convex polygon, run the rover survey all the way to completion before clearing, and fly a complete surface-boat survey at its default water current as well.

Track: quick (strengthens test assertions and independent oracles in `internal/mocksitl/swarm_test.go` and `ui/e2e/operator-journeys.spec.ts` and updates one existing scenario in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #174
Author: gemini (gemini-4-carbon, medium)
Approved-by:
Judged-by: codex (gpt-6.3-astra, medium) sha256:0ac5192ac37f

## Why

- `internal/mocksitl/swarm_test.go:6313-6413` discards seven `awaitMatching` results (`6315, 6323, 6333, 6348, 6364, 6376, 6400`), leaving the takeover matrix unable to detect `193(1)` (`MAVCmdDoPauseContinue` resume) always returning `MAV_RESULT_DENIED` because Rover #2 was already in `ModeHoldPosition` with zero velocity.
- `ui/e2e/operator-journeys.spec.ts:2251-2308` matches `"waypoints staged"` for any count, never verifies submitted waypoint positions against the drawn polygon, pauses and clears Rover #2 before `Complete`, and never executes a `SurfaceBoat #3` mission.
- `internal/mocksitl/swarm_test.go:3844` compares `UpstreamBBStackCommit` against a duplicate literal of itself, and `internal/mocksitl/swarm_test.go:74` retains the stale pin `327a2f15` in `TestUpstreamBBStack327a2f15LiteralContractFixtures`.

## What changes

- In `internal/mocksitl/swarm_test.go:6313-6413`, assert `ok` on all seven `awaitMatching` calls (plus `SetVehicleLinkTier` error at `6374` and zero velocity at `6383`) and assert `ModeAutonomousVelocity` with non-zero velocity after each `193(1)` resume before injecting the next takeover or fault, proving `detection` via `ateam mutate` with `193(1)` resume mutated to `MAVResultDenied` in `internal/mocksitl/swarm.go:2348-2359`.
- In `internal/mocksitl/swarm_test.go:74,3843-3846`, remove the duplicate `UpstreamBBStackCommit` literal assertion, retain the peer ingress checks as `TestPeerIngressConfigValidation`, and rename `TestUpstreamBBStack327a2f15LiteralContractFixtures` to `TestUpstreamBBStackLiteralContractFixtures`.
- In `ui/e2e/operator-journeys.spec.ts:2204-2314` (and `openspec/specs/cop-ui/spec.md:124-128`), capture each vehicle's `POST /control/mission/upload` request in Playwright, assert the exact expected waypoint count across staging (`mission-draft-summary`), request `items`, and confirmed upload status (`mission-transfer-status`) alongside `Ready`, verify each submitted waypoint against the independently derived clicked convex polygon (zero `survey.ts` imports, including an oblique convex quadrilateral) via a half-plane test allowing for coordinate rounding (where convexity covers every straight leg), run Rover #2 through `MAV_MISSION_DENIED` active-clear, pause, resume, `Complete`, and `Clear Plan`, and fly a default-current `SurfaceBoat #3` survey to `Complete`.

## Capabilities and impact

Modifies one existing scenario in `openspec/specs/cop-ui/spec.md`; touches `internal/mocksitl/swarm_test.go` and `ui/e2e/operator-journeys.spec.ts` only, with zero new dependencies, zero exported API changes, and zero gate files.
