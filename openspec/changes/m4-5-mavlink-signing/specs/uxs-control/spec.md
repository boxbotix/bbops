## ADDED Requirements

### Requirement: Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
When `target.SigningActive` is true, `internal/control` SHALL reject `arm`, `mode-teleop`, `mode-autonomous`, and non-zero `#84` setpoints with `409` (`signing_holdoff_active` during `< 5 s` warmup or `clock_sync_unlocked` when `!ClockSyncLocked`) and zero UDP packets, add zero delay to eligible `disarm`, `hold-position`, or `stop` requests (preserving lease/peer/authority/ACK rules), expose single-source `GET /control/status`, and keep unsigned links unchanged.

#### Scenario: Signed link gates start/mode/non-zero teleop during 5-second warmup or unlocked clock while preserving immediate eligible disarm, hold-position, and stop semantics
- **WHEN** a signed vehicle connects (or recovers via `link_restored`) and `internal/control` receives `arm`, `mode-teleop`, `mode-autonomous`, non-zero `#84` setpoints, `disarm`, `hold-position`, a no-lease stop, and an eligible lease-release stop across `< 5 s` warmup, the `5 s` boundary with `clock_sync_locked == false`, and `>= 5 s` with `clock_sync_locked == true`
- **THEN** eligible `disarm`, `hold-position`, and stop requests incur zero warmup or clock-lock delay (signing and sending a zero frame immediately on lease release, and completing locally with no active lease), start/mode/non-zero `#84` fail closed with `409` and zero UDP packets until `>= 5 s` and `clock_sync_locked`, `GET /control/status` reports remaining holdoff, and afterward all actuation succeeds
