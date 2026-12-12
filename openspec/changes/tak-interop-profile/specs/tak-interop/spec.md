## ADDED Requirements

### Requirement: Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
`internal/tak` SHALL act strictly as a disabled-by-default outbound TLS 1.2+ CoT v2.0 XML client (`:8089`, MITRE Case `#06-0249` `event.xsd` v2.0) using Go stdlib `crypto/tls` + `encoding/xml`, loading host-only PEM `ca_file`/`cert_file`/`key_file` with strict CA + SAN checks, ignoring non-positional `t-*` control offers without `0xbf` upgrade or unestablished CoT heartbeats, backing off `1 s -> 30 s`, and never serving TAK, reusing GPLv3/`GoATAK`/`semlink`/`semops`, or leaking secrets.

#### Scenario: Verified mTLS connection stays in CoT v2.0 XML past non-positional t-x-takp-v control offer without unrequested heartbeats
- **WHEN** `internal/tak` connects to a TLS 1.2+ `:8089` peer presenting a server certificate signed by `ca_file` matching `ServerName`, receives a `t-x-takp-v` control event followed by CoT v2.0 `<event>` XML frames, and remains idle with outbound sharing disabled
- **THEN** the client completes mutual TLS authentication, ignores the `t-x-takp-v` control frame without emitting `0xbf` protobuf bytes or unestablished CoT heartbeat/vehicle markers, and decodes subsequent CoT v2.0 XML positional events normally

#### Scenario: Untrusted CA, mismatched SAN, missing client PEM, or secret-surface probe fails closed without leaking credentials
- **WHEN** `internal/tak` is configured against a server with an untrusted CA, expired cert, or wrong SAN `ServerName`, or with unreadable PEM paths, and callers inspect `ConfigManager` KV snapshots, `ENTITY_STATES`, GraphQL, WebSocket streams, and log output
- **THEN** the TLS handshake or startup validation fails closed with bounded retry backoff, zero CoT frames are read or sent, and zero PEM contents, private keys, or credential paths appear in NATS KV, HTTP/WS payloads, or logs

### Requirement: Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
`internal/copvocab` and `internal/tak` SHALL mint local 6-part `<org>.<platform>.situational.cop.<kind>.<slug>` IDs for valid WGS-84 CoT `<point>` events, map recognized responder types (`a-{f,n,u,h}-{A,G,S}*`) to `responder` and unknown positional types to generic `marker` while dropping control/tasking payloads, stamp `cop.provenance.{network,source,external-id}` (`"tak:<server-slug>"`), clamp `> 5m` skew to `degraded` (`<= 15m` TTL), and recover on timely clock correction.

#### Scenario: Recognized responder PLI, point marker, unknown positional CoT type, and sentinel HAE/CE map consistently without foreign-authority errors
- **WHEN** the mTLS CoT XML stream delivers a recognized `a-f-G-U-C` responder PLI (with dotted/punctuated `uid`, `<contact callsign="ALPHA-1"/>`, valid `lat`/`lon`, `hae="124.5"`, `ce="8.0"`), a `b-m-p-s-m` spot marker, an unknown positional type `a-u-X-custom` with `hae="9999999.0"` and `ce="9999999.0"`, and a `t-x-d-d` / tasking control payload
- **THEN** `bbops` ingests `ALPHA-1` as `kind = "responder"` and both `b-m-p-s-m` and `a-u-X-custom` as generic `kind = "marker"` contacts under local `<org>.<platform>.situational.cop.<kind>.<slug>` IDs with zero `authority_foreign` rejections, preserves raw `uid` in `cop.provenance.external-id` and `"tak:<server-slug>"` in `cop.provenance.network`, maps `>= 999999` sentinels to null altitude/uncertainty, and drops the control/tasking payload without creating entities or invoking `internal/control`

#### Scenario: Out-of-order timely observations are rejected while a future-skewed sender correcting its clock recovers preserving raw timestamps
- **WHEN** timely contact `A` ingests `@time = T2` followed by a delayed packet with `@time = T1 < T2`, while contact `B` arrives at host receipt `R1` with `@time` `+2 hours` ahead (`stale - time = 10m`) and subsequently corrects its clock at `R2 >= R1` and transmits a timely packet (`|R2 - @time2| <= 5m`)
- **THEN** contact `A` drops the older `T1` packet without overwriting `T2`, while contact `B` initially records raw `+2h` `@time` in `cop.time.observed` with `cop.feed.status = "degraded"` and expiry clamped to `R1 + 10m` (`<= 15m`) and, upon `R2`, accepts the corrected observation, updates `cop.time.observed` to raw `@time2`, and restores `cop.feed.status = "live"`

### Requirement: Bounded CoT XML framing, SKG write governance, fixed-cap earliest-expiry eviction, and GCS isolation
`internal/tak` SHALL enforce a `64 KiB` per-`<event>` cap before XML decoding, reject `<!DOCTYPE>`/`<!ENTITY>` declarations, decouple reads via a `256`-event drop-oldest queue, coalesce writes to `<= 1 Hz`/contact and `<= 4 Hz` (`<= 64`) batches on `entity.cop.upsert`, enforce a fixed `512`-contact cap, evict expired (`expires + 60s`) and earliest-expiry overflow contacts via `graph.mutation.delete`, and isolate `bbops.telemetry.>` and `internal/control`.

#### Scenario: Oversized frames, XML entity declarations, contact floods, and server outages evict earliest-expiry contacts without stalling 20 Hz UXS control
- **WHEN** a peer streams `> 64 KiB` unclosed XML chunks, `<!DOCTYPE>` entity bombs, `> 1,000` distinct CoT contacts with varying `cop.time.expires` values at flood rates, and abrupt TCP resets while `0xB1` UXS vehicles stream `20 Hz` kinematics and execute `/control/command` + `/control/teleop`
- **THEN** `internal/tak` rejects oversized and `<!DOCTYPE>`/`<!ENTITY>` payloads without panicking or unbounded allocation, caps active `ENTITY_STATES` TAK contacts at `512` by evicting the contact with the earliest `cop.time.expires` (tie-broken by oldest `cop.time.received`) and sweeping expired keys via `graph.mutation.delete`, and UXS `20 Hz` WS #1 streaming and `< 250 ms` teleop leases proceed unimpaired

### Requirement: Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
Outbound sharing SHALL default to `sharing.enabled = false` with empty `allow_sysids`; when enabled, `internal/tak` SHALL export only allowlisted UXS vehicles with fresh valid `hasGlobalPos` fixes at `<= 1 Hz` using `uid="bbops.<org>.<platform>.uxs.<sysid>"`, domain types (`a-f-A-M-F-Q`, `a-f-G-E-V`, `a-f-S-X`), and allowlisted `<point>`/`<contact>`/`<track>` fields, drop inbound `bbops.` echoes, refuse `cop.provenance.network` entities, and send current state only on reconnect.

#### Scenario: Allowlisted fresh ownship vehicle exports deterministic bbops UID while echoes, unselected vehicles, stale fixes, and imported contacts are suppressed
- **WHEN** `sharing.enabled` is `true` with `allow_sysids = [1]`, `UXS #1` (`quadcopter`, fresh `hasGlobalPos`) and `UXS #2` (unlisted) are active alongside an imported `cop.provenance.network = "tak:alpha"` responder, the TAK Server echoes `uid="bbops.<org>.<platform>.uxs.1"` back on `:8089`, and the `:8089` link disconnects across 10 position updates before reconnecting
- **THEN** `bbops` exports only `UXS #1` at `<= 1 Hz` with `uid="bbops.<org>.<platform>.uxs.1"`, ignores the echoed `bbops.` event without creating an external contact, never exports `UXS #2`, imported TAK contacts, or stale/unmeasured GPS states, and after reconnect emits only `UXS #1`'s current live position without replaying intermediate fixes
