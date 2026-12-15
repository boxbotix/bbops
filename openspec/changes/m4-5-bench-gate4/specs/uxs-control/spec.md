## ADDED Requirements

### Requirement: Attitude-gated Body NED velocity setpoint refusal and focused Bench Gate 4 wire checks
`internal/control` SHALL refuse `body-ned` (`MAV_FRAME_BODY_NED = 8`) `#84` velocity setpoints with `409` (`attitude_unmeasured`) and zero outbound UDP packets whenever `!target.HasAttitude` while preserving `local-ned` and `stop` lease releases, and focused Go integration checks SHALL verify peer admission/rejection, zero outbound packets on refused teleop, and unsigned `#76 COMMAND_LONG` -> wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)` settling to `rejected` without mutating vehicle state.

#### Scenario: Pre-EKF vehicle refuses body-ned teleop with zero UDP packets and settles wire MAV_RESULT_DENIED without vehicle mutation
- **WHEN** `control.Service` and host integration tests evaluate `body-ned` vs `local-ned` and `stop` teleop before and after `#31 ATTITUDE_QUATERNION`, peer allowlist filtering, and an unsigned `#76` answered with wire `#77 COMMAND_ACK (MAV_RESULT_DENIED)`
- **THEN** unlisted peers are rejected, `body-ned` fails with `409 attitude_unmeasured` and zero outbound UDP packets until `#31` arrives while `local-ned` and `stop` succeed, and the unsigned command settles to `rejected` (`MAV_RESULT_DENIED`) without mutating vehicle state
