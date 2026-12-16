## Context

- **MAVLink v2 frame codec (`internal/mavcodec/frame.go:65-72,223-268,274-334`, `internal/mavcodec/errors.go:10-37`, `internal/mavcodec/cleanroom_test.go:48-56`):** `DecodeFrame` rejects any `data[2] != 0` (`frame.go:284-286`), `Frame` carries no signing metadata, and `EncodeFrame` emits only unsigned v2 packets. `cleanroom_test.go` restricts `gomavlib` to `internal/mavcodec` and bans Tier-2/Tier-3 imports.
- **CLI flags, secret redaction & control HTTP front door (`cmd/bbops/main.go:53-147`, `internal/host/runtime.go:52-76,121-173,294-318,930-972,1222-1306`, `internal/host/ui.go:117-146`):** Optional local secret configs (`-cop-feeds`, `-tak-config`, `-copilot-config`) stay CLI/options-only (never persisted in SemEngine `ConfigManager` KV), validate offline before socket bind, and register secret tokens in `newRedactingLogger`. `ui.go:117-146` already enforces `allowlist.allowsSameOriginRequest` on `/control/*`.
- **MAVLink UDP ingest & tracker (`internal/mavlink/config.go:58-64,218-297`, `internal/mavlink/component.go:28-64,112-151,231-247,344-358,435-520`, `internal/mavlink/tracker.go:93-156,236-299,1414-1460,1548-1591,2413-2455`):** `readLoop` calls `mavcodec.DecodeFrame` and `SendFrame` calls `mavcodec.EncodeFrame`. `ActuationTarget` exposes `HasAttitude` and `LinkLost`, but not `SigningActive`, `ClockSyncLocked`, or `LinkConnectedAt`. `uxsvocab.VehicleSnapshot` (`internal/uxsvocab/snapshot.go:48-53,291-419`) has a strict constant 22-predicate SKG contract.
- **Control service & UI actuation (`internal/control/http.go:12-78`, `internal/control/service.go:1811-1960,2320-2618,2623-2800`, `ui/src/lib/stores/telemetry.svelte.ts:78-107,542-582`, `ui/src/lib/control/actuation.svelte.ts:132-179,650-774,1517-1551,1644-1720,1933-1960`, `ui/src/lib/components/ControlPanel.svelte:56-70,500-554,611-646`):** `SubmitTeleop` already handles `req.Stop` ahead of `validateTeleopTarget`; neither `internal/control` nor `ControlPanel.svelte` enforces signing holdoff or `clock_sync_locked`. `internal/e2eharness/harness.go:46-55` owns the live E2E stack options.

## Goals / Non-Goals

- **Goals:** Clean-room MIT stdlib `crypto/sha256` + `crypto/subtle` MAVLink v2 signing/verification; CLI-only `-mavlink-signing-key-file` (32-byte `0o600` validation + `host.Runtime` redaction); strict inbound verification + bounded 64-stream `(link_id, sysid, compid)` replay protection; crash-safe persisted monotonic outbound `10 µs` watermarks; signing-scoped 5-second post-connect / link-restoration holdoff and `clock_sync_locked` gating in `internal/control` and `ControlPanel.svelte` with immediate `disarm`/`hold-position`/zero-velocity stops; full Go/Vitest/Playwright verification and mutation checks.
- **Non-Goals:** Transport encryption, MAVLink `SETUP_SIGNING` (#256) key exchange, altering `VehicleSnapshot`'s 22-predicate schema, delaying unsigned loopback SITL or keyless Bench Gate 4, or modifying gate files.

## Decisions

### Decision 1: Clean-Room Stdlib MAVLink v2 Signing Codec & Key Provisioning (`internal/mavcodec`, `cmd/bbops`, `internal/host`)

- **Option 1A (Clean-room `crypto/sha256` + `crypto/subtle` in `internal/mavcodec` + CLI-only `-mavlink-signing-key-file` 32-byte `0o600` loader with redaction — Recommended):** Implement MAVLink v2 signing (`IncompatFlagSigned = 0x01`, 13-byte trailer `[link_id (1B) | 48-bit LE 10 µs timestamp since 2015-01-01T00:00:00Z (6B) | 48-bit truncated SHA-256 (6B)]` over `secret_key_32B || raw_header_payload_crc || link_id || timestamp_6B`, constant-time tag check) in `internal/mavcodec`. Keep `DecodeFrame` rejecting `incompat_flags != 0`; add `EncodeSignedFrame` and `DecodeVerifiedFrame` (`ErrSignatureRequired`, `ErrBadSignature`, `ErrTimestampExhausted`). Load `-mavlink-signing-key-file` via `host.Options.MAVLinkSigningKeyFile` (never persisted in SemEngine KV), enforcing regular file, exact 32 bytes, and Unix mode `mode & 0o077 == 0` offline in `-validate` and `host.Start`, with a redacted `SigningKey` wrapper and secret tokens registered in `newRedactingLogger`.
  - *Cost & Blast Radius:* ~220 LOC across `internal/mavcodec`, `cmd/bbops`, `internal/host`; zero new dependencies; unsigned flows unchanged.
  - *Forecloses:* Hex/passphrase key files and storing key paths in `ConfigManager` KV.
- **Option 1B (Delegate signing to `gomavlib` `V2Key` and store key path in `configs/bbops.json` / KV):** Persists secret config into KV, couples raw-byte signing coverage to upstream `gomavlib` internals, and misses the stdlib `crypto/sha256` requirement.
  - *Cost & Blast Radius:* KV secret exposure and external framing coupling. *Forecloses:* Clean-room stdlib verification and zero-KV secret isolation.
- **Adopter Seam:** Operators pass `-mavlink-signing-key-file <path>` (32 raw bytes, `0o600`) alongside LAN bind flags; omitting the flag preserves existing unsigned SITL and Bench Gate 4 behavior.

### Decision 2: Inbound Replay Protection & Persisted Outbound Timestamp Watermark (`internal/mavlink`, `internal/host`)

- **Option 2A (64-stream post-verify inbound replay table + atomic `0o600` local watermark file in `DataDir` with 200 ms forward lease and exact `Stop` flush — Recommended):** When signing is configured, `internal/mavlink.Component` drops unsigned, wrong-key, or disallowed-peer datagrams before mutating replay or tracker state, and enforces a fixed 64-stream `(link_id, sysid, compid)` replay table (strictly `ts > last_ts` for existing streams; `ts > 0` and `ts >= localSigningTime - 60 s` for new streams; refuses new streams when full without evicting active streams; commits replay watermark only on accepted frames). Outbound `#0`/`#76`/`#84` frames sign with `DefaultSigningLinkID = 1` and strictly increasing 48-bit `10 µs` timestamps (`max(localSigningTime, lastSent+1)`, failing closed past `0xFFFF_FFFF_FFFF`). Persist the watermark in `<data-dir>/mavlink-signing-watermark.json` (`0o600`, temp+`fsync`+rename, keyed by SHA-256 key fingerprint + `link_id`) reserving `+200 ms` (`20,000` ticks) before sending past the reserved floor (crash-safe monotonicity well inside `bbnav`'s `5 s` skew bound, zero JetStream writes on `20 Hz` `#84`) and flushing exact `lastSent` on clean `Stop`.
  - *Cost & Blast Radius:* ~200 LOC in `internal/mavlink` + `internal/host`; works with embedded or external NATS; zero `#84` JetStream overhead.
  - *Forecloses:* Concurrent `bbops` instances sharing one `link_id` and key without isolated `DataDir`s.
- **Option 2B (Persist outbound watermark in JetStream KV on every outbound packet):** Violates `uxs-control`'s zero-JetStream-write `#84` invariant and ties outbound signing to NATS latency.
  - *Cost & Blast Radius:* Adds NATS round-trips to `20 Hz` teleop. *Forecloses:* JetStream-free `#84` egress.
- **Adopter Seam:** Watermark persistence is automatic under `-data-dir`; rotating keys allocates a fresh fingerprint entry automatically.

### Decision 3: 5-Second Post-Connect / Link-Restoration Holdoff & `clock_sync_locked` Gating (`internal/mavlink`, `internal/control`, `internal/host/ui.go`, `ui/`)

- **Option 3A (Signing-scoped host + UI gate via `ActuationTarget`, same-origin `GET /control/status`, and `link_restored` event metadata — Recommended):** Expose `SigningActive`, `ClockSyncLocked`, and `LinkConnectedAt` (set on initial `#0` admission and reset on `link_restored`/peer rebind using injected/monotonic clock) on `ActuationTarget`. When `SigningActive`, `internal/control` rejects `arm`, `mode-teleop`, `mode-autonomous`, and non-zero `#84` velocity setpoints with `409` (`signing_holdoff_active` while `elapsed < 5s`, `clock_sync_unlocked` when `!ClockSyncLocked`, zero UDP packets), while allowing `disarm`, `hold-position`, and zero-velocity `#84` stop frames immediately. Serve read-only same-origin `GET /control/status` (`signing_active`, `holdoff_ms`, per-vehicle `holdoff_remaining_ms`) and attach `signing_active` / `holdoff_remaining_ms` to `link_restored` `TransitionEvent`s so `actuation.svelte.ts` and `ControlPanel.svelte` anchor a skew-immune local countdown, disable start/mode/engage controls (and clear/disengage motion if `clock_sync_locked` drops) with a clear banner, keep `Hold Position`/`Disarm`/`Disengage Teleop` immediate, and leave `VehicleSnapshot` at 22 predicates.
  - *Cost & Blast Radius:* ~180 LOC across Go and UI; zero SKG predicate churn; optional `getStatus?()` keeps existing Vitest mocks compatible.
  - *Forecloses:* Adding a 5-second holdoff to unsigned loopback SITL sessions.
- **Option 3B (Add a 23rd SKG predicate and enforce holdoff unconditionally on unsigned SITL):** Breaks the constant 22-predicate `uxs.vehicle.v1` contract and delays unsigned SITL tests/bring-up.
  - *Cost & Blast Radius:* High churn across `uxsvocab` and existing tests. *Forecloses:* Constant 22-predicate stability and instant SITL startup.
- **Adopter Seam:** Signed LAN operators see a `5 s` warmup banner (or clock-unlock notice) with `Hold Position` and `Disarm` immediately usable; unsigned callers see no change.

### Decision 4: Verification Matrix & Live Signed Browser Qualification (`internal/mavcodec`, `internal/mavlink`, `internal/control`, `internal/host`, `internal/e2eharness`, `ui/`)

- **Option 4A (Unit/fuzz/host-integration + Vitest + additive signed Playwright E2E spec — Recommended):** Add independent-oracle unit + `testing.F` fuzz tests in `internal/mavcodec`, Go integration tests covering key validation/redaction, wrong-key/unsigned/replay/table-full rejection, restart watermark monotonicity, and injected-clock 5 s holdoff vs immediate stop/hold/disarm, Vitest tests in `actuation.test.ts`, and one additive signed Playwright E2E spec (`ui/e2e/mavlink-signing.spec.ts` via `-signing` mode in `e2eharness`), plus Go (`ateam mutate`) and UI mutation checks (`detection`) and `// spec:` citations.
  - *Cost & Blast Radius:* Reuses existing harness/fixtures; zero gate files touched; fast deterministic Go tests plus real browser proof.
  - *Forecloses:* Shipping signed UI warmup wiring without live browser E2E verification.
- **Option 4B (Host-only Go integration tests without signed browser E2E):** Leaves `GET /control/status`, `WS #1` `link_restored`, and `ControlPanel.svelte` warmup integration untested in Chromium.
  - *Cost & Blast Radius:* Unverified browser path. *Forecloses:* End-to-end signed host+UI qualification.
- **Adopter Seam:** `task verify` runs all new checks automatically while existing unsigned E2E specs remain unchanged.

## Risks / Trade-offs

- **System wall-clock backward step on crash recovery:** The `200 ms` forward reservation guarantees strict monotonicity even on `SIGKILL`; if the host clock steps backward by `> 5 s` across restarts, persisted watermarks keep outbound timestamps monotonic (avoiding replay) while operators fix NTP to satisfy `bbnav`'s `5 s` skew window.
- **Clock skew between workstation and CM5:** `bbops` checks `clock_sync_locked` and its own `5 s` connect/restore holdoff; if workstation and CM5 NTP clocks drift by `> 5 s`, `bbnav` still drops signed starts while honoring signed `Hold Position` and `Disarm`.

## Migration Plan

1. Obtain approval on `proposal.md`, `design.md`, and delta `specs/{mavlink-ingest,host-runtime,uxs-control,cop-ui}/spec.md`.
2. Implement Tasks 2–6 with independent-oracle unit/fuzz/integration/E2E tests, Go `ateam mutate` and UI mutation checks (`detection`), `// spec:` citations, and full `task verify`.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, 3A, and 4A unless another option is named).
