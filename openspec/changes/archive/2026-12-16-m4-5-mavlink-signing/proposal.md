# Add clean-room MAVLink v2 message signing and 5-second post-connect actuation holdoff

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When authenticating vehicle telemetry and operator commands over a local network, sign and verify packets with standard library hashing inside the ground station frame codec and load the shared secret only from an owner-readable local key file supplied at startup with full log redaction, rather than delegating signing to a framing dependency or storing key settings in shared configuration storage.
- When protecting signed traffic against replay and restarts, allocate per-stream replay watermarks only after authentication and admission across the full supported vehicle range without an artificial fleet cap, and keep outbound command timestamps strictly increasing across normal and abrupt restarts by durably publishing each forward-reserved upper bound (including parent directory sync) in an owner-only file in the local data directory without rewriting it on shutdown, rather than writing to the message broker on every velocity command.
- When a signed vehicle connects, reconnects, or reports an unlocked clock, keep otherwise eligible disarm, position hold, and stop requests free of warmup or clock-lock delay while preserving existing lease-release, peer, authority, and acknowledgement behavior, block arming, mode changes, and moving velocity commands in both the host and control panel during the five-second warmup and while clock synchronization is unlocked, and read remaining holdoff duration from one local control status route on admission, selection, reconnect, and link restoration while keeping signed motion gated until current status arrives, rather than adding extra event fields, altering the fixed vehicle graph schema, or delaying unsigned local simulations.
- When verifying signed operation, combine focused host unit, fuzz, and restart-persistence checks with control panel tests and one live signed browser end-to-end test covering signed telemetry, forgery and replay rejection, immediate eligible hold, disarm, and stop handling, and post-warmup actuation, rather than relying on host-only tests without live browser verification.

Track: design (adds requirements across `host-runtime`, `mavlink-ingest`, `uxs-control`, and `cop-ui`, adds CLI startup key provisioning and local watermark durability, and enforces signing-gated actuation holdoff and clock-sync checks).
Issue: #113
Author: gemini (gemini-4-neon, high)
Approved-by:
Judged-by: codex (gpt-6.2-astra, high) sha256:cece0f1c9081

## Why

`internal/mavcodec/frame.go` currently rejects every MAVLink v2 packet with `incompat_flags != 0` (`MAVLINK_IFLAG_SIGNED = 0x01`), preventing `bbops` from verifying signed telemetry from `bbnav` (`NetworkSigned`) or sending signed actuation over an operator bench LAN. `bbnav`'s authenticated LAN edge requires a 32-byte local key file, 13-byte SHA-256 trailers, per-stream replay protection, strictly monotonic outbound `10 µs` timestamps across restarts, and a 5-second post-connect / link-restoration holdoff plus `clock_sync_locked` gating on start/mode/velocity commands while adding zero delay to otherwise eligible `disarm`, `hold-position`, and stop requests.

## What changes

- Implement clean-room MIT MAVLink v2 signing and verification in `internal/mavcodec` using Go stdlib `crypto/sha256` and `crypto/subtle` (`2015-01-01T00:00:00Z` epoch in `10 µs` units, 48-bit truncated SHA-256 over `secret_key_32B || header || payload || crc || link_id || timestamp_6B`, zero Tier-2/Tier-3 dependencies).
- Add CLI-only `-mavlink-signing-key-file` (32-byte `0o600` loader wired into `host.Runtime` secret log redaction, zero KV persistence), strict inbound signature + per-`(link_id, sysid, compid)` replay verification across the full `sysid 1..=254, compid 1` range, and crash-safe durable outbound `10 µs` watermark bounds under `DataDir` (parent-dir `fsync` after atomic rename, unchanged on shutdown).
- Enforce the 5-second post-connect / link-restoration holdoff and `clock_sync_locked` check in `internal/control` and `ControlPanel.svelte` (backed by single-source same-origin `GET /control/status` and existing `clock_sync_locked` heartbeat health flag) for `arm`, `mode-teleop`, `mode-autonomous`, and non-zero `#84` velocity setpoints, while adding zero delay to otherwise eligible `disarm`, `hold-position`, and stop requests.
- Add Go unit/fuzz/host-integration tests, Vitest tests, one signed Playwright E2E spec, and Go/UI mutation checks.

## Capabilities and impact

Extends `openspec/specs/mavlink-ingest/spec.md`, `openspec/specs/host-runtime/spec.md`, `openspec/specs/uxs-control/spec.md`, and `openspec/specs/cop-ui/spec.md`. Adds zero new third-party dependencies, touches zero gate files, preserves existing unsigned loopback SITL and keyless Bench Gate 4 behavior, preserves `VehicleSnapshot`'s constant 22-predicate SKG schema, and maintains full `PROVENANCE.md` clean-room compliance.
