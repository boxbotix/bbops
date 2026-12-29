## ADDED Requirements

### Requirement: Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
`.github/workflows/bbstack-sitl-drift.yml` and `internal/sitldrift` SHALL run a non-required `schedule` and `workflow_dispatch` workflow (never `pull_request` or `push`) authenticating `boxbotix/bbstack` via `BBSTACK_READ_TOKEN` across independent `pinned` (`mocksitl.UpstreamBBStackCommit`) and `main` legs, building `bbnav`, `bbops`, and `bbops-mock-sitl` to verify 3-domain `0xB1` closed-loop SITL parity without gating PR merges.

#### Scenario: Workflow enforces non-PR triggers, secret-safe preflight, and non-canceling pinned-versus-main matrix
- **WHEN** `.github/workflows/bbstack-sitl-drift.yml` is evaluated for workflow triggers, permissions, secret handling, and target matrix selection
- **THEN** it triggers strictly on `schedule` and `workflow_dispatch` (excluding `pull_request`, `pull_request_target`, and `push`), declares `contents: read` permissions with job names disjoint from `Required` and `Merge check`, and fails fast with a non-secret-leaking diagnostic before checkout when `BBSTACK_READ_TOKEN` is unset
- **AND** when `BBSTACK_READ_TOKEN` is set, it checks out `boxbotix/bbstack` with `persist-credentials: false` and executes `pinned` (resolved from `mocksitl.UpstreamBBStackCommit`) and `main` in independent `fail-fast: false` legs writing `$GITHUB_STEP_SUMMARY` drift attribution

#### Scenario: Closed-loop qualification verifies three-domain 0xB1 admission, MAV_CMD_USER_1 arming and faults, #84 deadman teleop, and #76 mode transitions
- **WHEN** `internal/sitldrift` executes against a passive-discovery 3-domain `0xB1` SITL stack (`bbnav sitl` subprocesses under `BBOPS_REQUIRE_LIVE_SITL=1` or an in-process passive-discovery `mocksitl` peer during `task verify`) alongside missing-binary and contract-drift failure checks
- **THEN** `BBOPS_REQUIRE_LIVE_SITL=1` fails closed without skipping when `BBNAV_BIN`, `BBOPS_BIN`, or `BRIDGE_BIN` is missing or invalid, and a valid stack admits `Quadcopter (#1)`, `Rover (#2)`, and `SurfaceBoat (#3)` via `-bridge-sitl` onto `/ws/telemetry`, `/ws/graph`, `GET /control/status`, and GraphQL (`23` `signal` triples on `sitl-local`)
- **AND** it verifies positional `MAV_CMD_USER_1 (31010)` `arm`/`disarm` and `SurfaceBoat` cross-current, `350 ms` blackout (`P4 -> P2` preserving drift), and `P1`/`P2` CRSF override, `#84` `Quadcopter` velocity teleop plus stalled-nudge deadman clamp, and `confirmed` `#76` `DO_SET_MODE` and `NAV_LOITER_UNLIM` transitions across all three domains with clean child teardown
