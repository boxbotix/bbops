## ADDED Requirements

### Requirement: Fail-closed non-loopback MAVLink UDP peer allowlist and measured-attitude actuation state
`internal/mavlink` SHALL fail closed in `resolveConfig` when the resolved UDP bind host is non-loopback and `allowed_peers` is empty or normalizes to a `/0` catch-all prefix (`0.0.0.0/0`, `::/0`, or IPv4-mapped prefixes with `bits <= 96` such as `::ffff:0.0.0.0/96`), while keeping loopback defaults (`127.0.0.0/8`, `::1`, `localhost`), and `Tracker.ActuationTarget` SHALL expose `HasAttitude` reflecting whether a valid `#31 ATTITUDE_QUATERNION` has been measured for that session.

#### Scenario: Non-loopback UDP bind rejects omitted or post-normalization catch-all allowed_peers and ActuationTarget tracks HasAttitude
- **WHEN** `resolveConfig` evaluates loopback defaults, unpinned or normalized `/0` non-loopback hosts (including `0.0.0.0/0`, `::/0`, and `::ffff:0.0.0.0/96`), and explicitly pinned non-loopback hosts, and `Tracker` admits a vehicle on `#0 HEARTBEAT` before and after a valid `#31 ATTITUDE_QUATERNION`
- **THEN** unpinned or catch-all non-loopback configs fail validation, pinned configs admit only matching peers, and `ActuationTarget(sysid).HasAttitude` flips from `false` to `true` only after `#31` arrives
