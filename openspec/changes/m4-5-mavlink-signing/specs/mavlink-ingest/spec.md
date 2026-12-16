## ADDED Requirements

### Requirement: Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
`internal/mavcodec` and `internal/mavlink` SHALL implement clean-room MIT MAVLink v2 signing (`0x01` incompat flag, `crypto/sha256` 48-bit tag, `crypto/subtle` compare, `2015-01-01T00:00:00Z` `10 µs` epoch, zero Tier-2/3 deps), enforce post-verify 64-stream `(link_id, sysid, compid)` replay checks and persisted atomic `0o600` outbound monotonic watermarks in `DataDir` when configured, and expose `SigningActive`, `ClockSyncLocked`, and `LinkConnectedAt` on `ActuationTarget`.

#### Scenario: Signed MAVLink v2 frames verify against independent SHA-256 vectors and reject single-bit tampering or exhaustion
- **WHEN** `internal/mavcodec` encodes and verifies signed contract frames (`secret_key_32B || raw_header_payload_crc || link_id || timestamp_6B_LE`) against an independent SHA-256 oracle, mutates each covered region (header, payload, CRC, `link_id`, timestamp, tag, key) and arbitrary fuzz inputs, and tests `0xFFFF_FFFF_FFFF` timestamp exhaustion while keeping unsigned `DecodeFrame` rejecting `incompat_flags != 0`
- **THEN** golden signed frames verify losslessly, every tampered/unsigned/unsupported-flag packet fails with a typed error without panicking, and out-of-range 48-bit timestamps fail closed without emitting a frame

#### Scenario: Signed ingest rejects unsigned, wrong-key, replayed, and table-full streams without mutating state while persisting monotonic outbound watermarks across restarts
- **WHEN** `internal/mavlink` runs with a configured 32-byte signing key and receives unsigned packets, wrong-key packets (including far-future timestamps), valid signed telemetry, replayed timestamps (`<= last_ts`), `> 60 s`-old new streams, and a 65th stream at table capacity, and transmits signed outbound `#0`/`#76`/`#84` frames across both a clean stop and a simulated crash restart
- **THEN** unsigned, forged, replayed, stale new-stream, and over-capacity packets are rejected without advancing replay watermarks or mutating vehicle state, accepted telemetry updates state normally, post-restart outbound timestamps remain strictly greater than every pre-restart signed frame, and unconfigured unsigned links preserve existing behavior
