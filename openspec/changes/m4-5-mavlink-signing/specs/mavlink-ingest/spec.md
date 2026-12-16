## ADDED Requirements

### Requirement: Clean-room MAVLink v2 SHA-256 frame signing, verification, and replay protection
`internal/mavcodec` and `internal/mavlink` SHALL implement clean-room MIT MAVLink v2 signing (`0x01` flag, `crypto/sha256` 48-bit tag, `crypto/subtle` compare, `2015-01-01T00:00:00Z` `10 µs` epoch, zero Tier-2/3 deps), retain per-`(link_id, sysid, compid)` watermarks across `sysid 1..=254, compid 1` allocated only post-auth/admission, durably publish outbound upper bounds (`0o600` + parent-dir `fsync`, unchanged on shutdown), and expose signing state on `ActuationTarget`.

#### Scenario: Signed MAVLink v2 frames verify against independent SHA-256 vectors and reject single-bit tampering or exhaustion
- **WHEN** `internal/mavcodec` encodes and verifies signed contract frames (`secret_key_32B || raw_header_payload_crc || link_id || timestamp_6B_LE`) against an independent SHA-256 oracle, mutates each covered region (header, payload, CRC, `link_id`, timestamp, tag, key) and arbitrary fuzz inputs, and tests `0xFFFF_FFFF_FFFF` timestamp exhaustion while keeping unsigned `DecodeFrame` rejecting `incompat_flags != 0`
- **THEN** golden signed frames verify losslessly, every tampered/unsigned/unsupported-flag packet fails with a typed error without panicking, and out-of-range 48-bit timestamps fail closed without emitting a frame

#### Scenario: Signed ingest preserves full vehicle range replay watermarks without forged mutation and resumes above durable outbound bounds across restarts
- **WHEN** `internal/mavlink` runs with a configured 32-byte signing key and receives unsigned packets, wrong-key packets (including far-future timestamps), valid signed telemetry across 65 legitimate `(link_id, sysid, compid)` streams, replayed timestamps (`<= last_ts`), and `> 60 s`-old new streams, and transmits signed outbound `#0`/`#76`/`#84` frames across normal and abrupt restarts with a stationary or rolled-back clock
- **THEN** unsigned, forged, replayed, and stale new-stream packets are rejected without allocating or advancing replay watermarks or mutating vehicle state, the 65th legitimate stream is admitted while earlier stream watermarks still hold, post-restart outbound timestamps resume strictly above the stored upper bound without shutdown downgrade, and unconfigured unsigned links preserve existing behavior
