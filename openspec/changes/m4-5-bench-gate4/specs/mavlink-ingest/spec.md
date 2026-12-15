## ADDED Requirements

### Requirement: Fail-closed non-loopback MAVLink UDP peer allowlist and measured-attitude actuation state
`internal/mavlink` SHALL fail closed in `resolveConfig` when the resolved UDP bind host is non-loopback and `allowed_peers` is empty or contains a `/0` catch-all prefix (`0.0.0.0/0`, `::/0`), while keeping loopback defaults (`127.0.0.0/8`, `::1`, `localhost`), and `Tracker.ActuationTarget` SHALL expose `HasAttitude` reflecting whether a valid `#31 ATTITUDE_QUATERNION` has been measured for that session.

#### Scenario: Non-loopback UDP bind without explicit non-zero-mask allowed_peers fails closed and ActuationTarget tracks HasAttitude
- **WHEN** `resolveConfig` evaluates loopback defaults, unpinned or `/0` non-loopback hosts, and explicitly pinned non-loopback hosts, and `Tracker` admits a vehicle on `#0 HEARTBEAT` before and after a valid `#31 ATTITUDE_QUATERNION`
- **THEN** unpinned or `/0` non-loopback configs fail validation, pinned configs admit only matching peers, and `ActuationTarget(sysid).HasAttitude` flips from `false` to `true` only after `#31` arrives
