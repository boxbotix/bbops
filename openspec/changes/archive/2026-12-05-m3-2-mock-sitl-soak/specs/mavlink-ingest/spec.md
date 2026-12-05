## ADDED Requirements

### Requirement: Runtime SKG snapshot rate dial and Lane 1 ingest observability
`internal/mavlink.Component` SHALL support live runtime adjustment of the Lane 2 SKG snapshot rate in `[1.0, 5.0]` Hz (`SetSKGHz`) without restarting the UDP socket or dropping active sessions (rejecting `NaN`, `±Inf`, and out-of-range rates while keeping the active rate), and SHALL expose non-blocking `Stats()` counters for accepted UDP datagrams, total and per-`sysid` Lane 1 frames, and read-loop processing nanoseconds.

#### Scenario: SetSKGHz steps periodic SKG cadence live from 1 Hz to 5 Hz and rejects invalid rates
- **WHEN** a running `internal/mavlink.Component` starts at `1 Hz` (`skg_hz = 1`), rejects invalid `SetSKGHz` inputs (`0`, `0.5`, `5.5`, `NaN`, `+Inf`), and then receives `SetSKGHz(5.0)` while vehicle telemetry is streaming
- **THEN** invalid calls return an error without altering the active ticker cadence, `SetSKGHz(5.0)` re-arms the periodic SKG ticker to `200 ms` without closing the UDP listener or dropping vehicle state, and `Stats()` reports accepted datagrams, total and per-`sysid` Lane 1 `TelemetryFrame` counts, and non-zero cumulative read-loop processing time
