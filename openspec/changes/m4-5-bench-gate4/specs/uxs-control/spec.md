## ADDED Requirements

### Requirement: Attitude-gated Body NED velocity setpoint refusal and Bench Gate 4 pre-EKF host qualification
`internal/control` SHALL refuse `body-ned` (`MAV_FRAME_BODY_NED = 8`) `#84` velocity setpoints with `409` (`attitude_unmeasured`) and zero UDP packets whenever `!target.HasAttitude` while preserving `local-ned` and `stop` releases, and a host Bench Gate 4 integration test SHALL verify pinned LAN peer gating, pose-less `direct-bench` ingest without `link_lost`, instant RC-override/trunk-pull bursts, and wire `MAV_RESULT_DENIED` without vehicle mutation.

#### Scenario: Pre-EKF vehicle refuses body-ned teleop, admits pose-less direct-bench bursts, and records wire MAV_RESULT_DENIED
- **WHEN** a `bbops` host admits a pose-less `direct-bench` peer (`#0` + `#1` + `#253` only) while rejecting an unlisted peer, receives `body-ned` and `local-ned` teleop requests before and after `#31`, ingests RC-override and trunk-pull transitions, and dispatches an unsigned `#76` answered with wire `MAV_RESULT_DENIED`
- **THEN** unlisted peers are rejected, the pose-less vehicle stays live without `link_lost`, `body-ned` fails with `409 attitude_unmeasured` until `#31` arrives while `local-ned` succeeds when armed, Lane 3 surfaces the bursts immediately, and the command settles to `rejected` without mutating vehicle state
