## ADDED Requirements

### Requirement: Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
`internal/tak` SHALL act strictly as a disabled-by-default outbound TLS 1.2+ CoT v2.0 XML client (`:8089` TAK Server `5.2`–`5.5`) using Go stdlib `crypto/tls` + `encoding/xml` and public MITRE CoT specs, loading host-only PEM `ca_file`/`cert_file`/`key_file` with strict CA + SAN checks, ignoring `t-x-takp-v`, sending `30 s` `t-x-c-t` keepalives, backing off `1 s -> 30 s`, and never serving TAK, reusing GPLv3/`GoATAK`/`semlink`/`semops`, or leaking secrets.

#### Scenario: Verified mTLS connection stays in CoT v2.0 XML past t-x-takp-v offer and maintains keepalive
- **WHEN** `internal/tak` connects to a TLS 1.2+ `:8089` peer presenting a server certificate signed by `ca_file` matching `ServerName`, receives a `t-x-takp-v` `<TakControl><TakProtocolSupport version="1"/></TakControl>` event followed by CoT v2.0 `<event>` XML frames, and idles across `30 s` intervals
- **THEN** the client completes mutual TLS authentication, ignores the `t-x-takp-v` protobuf upgrade without emitting `0xbf` frames, decodes subsequent CoT v2.0 XML events normally, and transmits `t-x-c-t` XML keepalive events without publishing phantom ownship vehicle markers

#### Scenario: Untrusted CA, mismatched SAN, missing client PEM, or secret-surface probe fails closed without leaking credentials
- **WHEN** `internal/tak` is configured against a server with an untrusted CA, expired cert, or wrong SAN `ServerName`, or with unreadable PEM paths, and callers inspect `ConfigManager` KV snapshots, `ENTITY_STATES`, GraphQL, WebSocket streams, and log output
- **THEN** the TLS handshake or startup validation fails closed with bounded retry backoff, zero CoT frames are read or sent, and zero PEM contents, private keys, or credential paths appear in NATS KV, HTTP/WS payloads, or logs

### Requirement: Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
`internal/copvocab` and `internal/tak` SHALL mint local 6-part `<org>.<platform>.situational.cop.<kind>.<slug>` IDs (`responder` or `marker`, `<server-slug>-<16-hex-sha256>`) for valid WGS-84 CoT `<point>` events, stamp `cop.provenance.{network,source,external-id}` (`"tak:<server-slug>"`), map unknown positional types to generic `marker`s while dropping control/tasking payloads, reject `stale < time` or older `@time`, and clamp `> 5m` skew to `degraded` (`<= 15m` TTL).

#### Scenario: Responder PLI, point marker, unknown positional CoT type, and sentinel HAE/CE map cleanly without foreign-authority errors
- **WHEN** the mTLS CoT XML stream delivers an `a-f-G-U-C` responder PLI (with dotted/punctuated `uid`, `<contact callsign="ALPHA-1"/>`, valid `lat`/`lon`, `hae="124.5"`, `ce="8.0"`), a `b-m-p-s-m` spot marker, an unknown `a-u-X-custom` positional event with `hae="9999999.0"` and `ce="9999999.0"`, and a `t-x-d-d` / tasking control payload
- **THEN** `bbops` ingests `ALPHA-1` (`responder`) and both markers (`marker`) under local `<org>.<platform>.situational.cop.<kind>.<slug>` IDs with zero `authority_foreign` rejections, preserves raw `uid` in `cop.provenance.external-id` and `"tak:<server-slug>"` in `cop.provenance.network`, maps `>= 999999` sentinels to null altitude/uncertainty, and drops the control/tasking payload without creating entities or invoking `internal/control`

#### Scenario: Out-of-order observations are rejected and skewed sender clocks clamp local retention while preserving phenomenonTime
- **WHEN** a TAK contact ingests an observation at `T2`, subsequently receives a delayed packet for the same `(server-slug, uid)` with `@time = T1 < T2`, and another contact arrives with `@time` `+2 hours` ahead of host `received` and `stale - time = 10m`
- **THEN** the older `T1` observation is dropped without overwriting `T2`'s coordinates or callsign, and the skewed contact preserves raw `@time` in `cop.time.observed`, stamps `cop.feed.status = "degraded"`, and clamps local retention expiry to `received + 10m` (`<= 15m`)

### Requirement: Bounded CoT XML framing, SKG write governance, contact eviction, and GCS telemetry isolation
`internal/tak` SHALL enforce a `64 KiB` per-`<event>` byte cap prior to XML decoding, reject `<!DOCTYPE>` and `<!ENTITY>` declarations, decouple socket reads with a `256`-event drop-oldest queue, coalesce writes to `<= 1 Hz` per contact and `<= 4 Hz` (`<= 64` entities) batch flushes onto `entity.cop.upsert`, cap retained contacts at `512` (`1..=2048`), evict expired (`expires + 60s` grace) and overflow contacts via `graph.mutation.delete`, and isolate `bbops.telemetry.>` and `internal/control`.

#### Scenario: Oversized frames, XML entity declarations, contact floods, and server outages never stall 20 Hz UXS telemetry or actuation
- **WHEN** a peer streams `> 64 KiB` unclosed XML chunks, `<!DOCTYPE>` entity bombs, `> 1,000` distinct CoT contacts at flood rates, and abrupt TCP resets while `0xB1` UXS vehicles stream `20 Hz` kinematics and execute `/control/command` + `/control/teleop`
- **THEN** `internal/tak` rejects oversized and `<!DOCTYPE>`/`<!ENTITY>` payloads without panicking or unbounded allocation, caps active `ENTITY_STATES` TAK contacts at `512` by deleting evicted/expired keys via `graph.mutation.delete`, and UXS `20 Hz` WS #1 streaming and `< 250 ms` teleop leases proceed unimpaired

### Requirement: Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
Outbound sharing SHALL default to `sharing.enabled = false` with empty `allow_sysids`; when enabled, `internal/tak` SHALL export only allowlisted UXS vehicles with fresh valid `hasGlobalPos` fixes at `<= 1 Hz` using `uid="bbops.<org>.<platform>.uxs.<sysid>"`, domain types (`a-f-A-M-F-Q`, `a-f-G-E-V`, `a-f-S-X`), and allowlisted `<point>`/`<contact>`/`<track>` fields, drop inbound `bbops.` echoes, refuse `cop.provenance.network` entities, and send current state only on reconnect.

#### Scenario: Allowlisted fresh ownship vehicle exports deterministic bbops UID while echoes, unselected vehicles, stale fixes, and imported contacts are suppressed
- **WHEN** `sharing.enabled` is `true` with `allow_sysids = [1]`, `UXS #1` (`quadcopter`, fresh `hasGlobalPos`) and `UXS #2` (unlisted) are active alongside an imported `cop.provenance.network = "tak:alpha"` responder, the TAK Server echoes `uid="bbops.<org>.<platform>.uxs.1"` back on `:8089`, and the `:8089` link disconnects across 10 position updates before reconnecting
- **THEN** `bbops` exports only `UXS #1` at `<= 1 Hz` with `uid="bbops.<org>.<platform>.uxs.1"`, ignores the echoed `bbops.` event without creating an external contact, never exports `UXS #2`, imported TAK contacts, or stale/unmeasured GPS states, and after reconnect emits only `UXS #1`'s current live position without replaying intermediate fixes
