# Make mocksitl takeover matrix and Playwright mission journey able to fail

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When the synthetic simulator test suite exercises mission pause, resume, fault, and disarm takeovers, require every step to verify its awaited wire response and active motion transition before checking the next stop state, and compare the simulator's upstream contract pin against the repository's third-party notices, runbook, and provenance headers under a pin-neutral test name so broken resume handling or provenance drift fails the test suite.
- When the headless browser mission journey tests survey planning and execution, verify the exact generated waypoint count and check with an independent geometric calculation that the uploaded route stays inside the drawn survey polygon, run the rover survey all the way to completion before clearing, and fly a complete surface-boat survey at its default water current as well.

Track: quick (strengthens test assertions and independent oracles in `internal/mocksitl/swarm_test.go` and `ui/e2e/operator-journeys.spec.ts` and updates one existing scenario in `openspec/specs/cop-ui/spec.md` without adding a new spec Requirement, touching a second capability, adding exported surface, or changing boot, durability/ack, or gate files).
Issue: #174
Author: gemini (gemini-4-carbon, medium)
Approved-by:

## Why

- `internal/mocksitl/swarm_test.go:6313-6413` discards seven `awaitMatching` results (`6315, 6323, 6333, 6348, 6364, 6376, 6400`), leaving the takeover matrix unable to detect `193(1)` (`MAVCmdDoPauseContinue` resume) always returning `MAV_RESULT_DENIED` because Rover #2 was already in `ModeHoldPosition` with zero velocity.
- `ui/e2e/operator-journeys.spec.ts:2251-2308` matches `"waypoints staged"` for any count, never verifies uploaded waypoint positions against the drawn polygon, pauses and clears Rover #2 before `Complete`, and never executes a `SurfaceBoat #3` mission.
- `internal/mocksitl/swarm_test.go:3844` compares `UpstreamBBStackCommit` against a duplicate literal of itself, and `internal/mocksitl/swarm_test.go:74` retains the stale pin `327a2f15` in `TestUpstreamBBStack327a2f15LiteralContractFixtures`.

## What changes

- In `internal/mocksitl/swarm_test.go:6313-6413`, assert `ok` on all seven `awaitMatching` calls (plus `SetVehicleLinkTier` error at `6374` and zero velocity at `6383`) and assert `ModeAutonomousVelocity` with non-zero velocity after each `193(1)` resume before injecting the next takeover or fault, proving `detection` via `ateam mutate` with `193(1)` resume mutated to `MAVResultDenied` in `internal/mocksitl/swarm.go:2348-2359`.
- In `internal/mocksitl/swarm_test.go:74,3843-3846`, rename `TestUpstreamBBStack327a2f15LiteralContractFixtures` to `TestUpstreamBBStackLiteralContractFixtures` and compare `UpstreamBBStackCommit` against the recorded `boxbotix/bbstack` provenance SHA in `THIRD_PARTY_NOTICES:18`, `internal/mocksitl/{swarm.go,mission.go}` SPDX headers, and `docs/BBSTACK_SITL.md:5-6,19,239` instead of a self-literal.
- In `ui/e2e/operator-journeys.spec.ts:2204-2314` (and `openspec/specs/cop-ui/spec.md:124-128`), assert exact staged and read-back waypoint counts, verify via a standalone geometric oracle (zero `survey.ts` imports) against `POST /control/mission/download` read-back that every route waypoint and segment lies inside the drawn convex polygon, run Rover #2 through `MAV_MISSION_DENIED` active-clear, pause, resume, `Complete`, and `Clear Plan`, and fly a default-current `SurfaceBoat #3` survey to `Complete`.

## Capabilities and impact

Modifies one existing scenario in `openspec/specs/cop-ui/spec.md`; touches `internal/mocksitl/swarm_test.go` and `ui/e2e/operator-journeys.spec.ts` only, with zero new dependencies, zero exported API changes, and zero gate files.
