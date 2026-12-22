## MODIFIED Requirements

### Requirement: Primary attitude HUD, 4-state ControlAuthority banner, and external contact UI isolation
`ui/src/lib/hud/`, `VehicleHud.svelte`, and `AuthorityBanner.svelte` SHALL extract ZYX (`3-2-1`, NED-to-FRD) roll, pitch, and yaw from `quat_wxyz` alongside groundspeed, climb rate, and `LinkTier` badge (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), render 4-state `ControlAuthority` (`P1`–`P4`), `armed`, and MCU/trunk health chips using reserved safety colors exclusively for UXS vehicles, and isolate selected external contacts to unknown-preserving provenance with zero vehicle control UI.

#### Scenario: Quaternion attitude extraction and authority/health badges map 0xB1 vehicle state deterministically
- **WHEN** the HUD view-model evaluates unit quaternions (including level, banked/pitched, and near-`+/-90 deg` pitch gimbal-lock inputs) and maps all 4 `ControlAuthority` states (`P1 DirectCrsfOverride`, `P2 CompanionTeleop`, `P3 CompanionAutonomous`, `P4 McuFailsafe`), 4 `LinkTier` tiers (`sitl-local`, `direct-bench`, `mesh-high-rate`, `mesh-supervisory`), `armed` states, and `HealthFlags` / `sysStatus` counters (`loop_dt_us`, `max_loop_dt_us`, `rtt_us`, `failsafes`, `crc_errors`, `clock_sync_locked`, `teleop_deadman_clamped`, `crsf_link_healthy`, `companion_trunk_healthy`)
- **THEN** roll, pitch, and `[0, 360)` yaw match the ZYX NED-to-FRD reference equations without `NaN` at pitch singularities, and `P1`–`P4` authority, `LinkTier` (`SITL`, `Bench`, `HaLow 30Hz`, `Supervisory`), arming, deadman-clamp, and failsafe indicators map exclusively to their reserved safety severities while preserving all four `0xB1` `LinkTier` wire enum values unchanged

#### Scenario: Selecting an external COP contact displays unknown-preserving provenance without vehicle authority affordances
- **WHEN** the operator selects an `ExternalContactEntityState` (with partial or unknown `source`, `observedAt`, `receivedAt`, `expiresAt`, `uncertaintyMeters`, and `feedStatus`) instead of a `VehicleEntityState`
- **THEN** the workspace renders the external-contact provenance/freshness summary preserving unknown fields as `"unknown"`/`null` and omits all UXS `ControlAuthority`, `armed`, and vehicle actuation indicators
