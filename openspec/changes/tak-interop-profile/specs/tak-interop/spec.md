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
`internal/copvocab` and `internal/tak` SHALL mint one `<org>.<platform>.situational.cop.contact.<slug>` ID per `(server-slug, uid)` for valid WGS-84 `<point>` events across updates and freshness checks, setting `cop.contact.type` (`"responder"` for `a-{f,n,u,h}-{A,G,S}*`, else `"marker"`), dropping control/tasking events, setting `cop.provenance.network` and `cop.provenance.source` to `"tak:<server-slug>"` and `cop.provenance.external-id` to raw `uid`, and clamping `> 5m` skew with recovery.

#### Scenario: Recognized responder PLI, point marker, unknown positional CoT type, and same-UID type updates reconcile on one contact ID
- **WHEN** the mTLS CoT XML stream delivers an `a-f-G-U-C` responder PLI (dotted `uid`, `<contact callsign="ALPHA-1"/>`, valid `lat`/`lon`, `hae="124.5"`, `ce="8.0"`), a `b-m-p-s-m` marker, an unknown positional `a-u-X-custom` event (`uid="track-9"`, `hae="9999999.0"`, `ce="9999999.0"`) later updated as `a-f-G-U-C`, and a `t-x-d-d` control payload
- **THEN** each sender uses one fixed `<org>.<platform>.situational.cop.contact.<slug>` ID (`0` `authority_foreign` errors), `track-9` updates `cop.contact.type` from `"marker"` to `"responder"` in place against its prior freshness state, `cop.provenance.network` and `cop.provenance.source` hold `"tak:<server-slug>"` while `cop.provenance.external-id` holds raw `uid`, `>= 999999` sentinels map to null, and control payloads drop

#### Scenario: Out-of-order timely observations are rejected while a future-skewed sender correcting its clock recovers preserving raw timestamps
- **WHEN** timely contact `A` ingests `@time = T2` followed by a delayed packet with `@time = T1 < T2`, while contact `B` arrives at host receipt `R1` with `@time` `+2 hours` ahead (`stale - time = 10m`) and subsequently corrects its clock at `R2 >= R1` and transmits a timely packet (`|R2 - @time2| <= 5m`)
- **THEN** contact `A` drops the older `T1` packet without overwriting `T2`, while contact `B` initially records raw `+2h` `@time` in `cop.time.observed` with `cop.feed.status = "degraded"` and expiry clamped to `R1 + 10m` (`<= 15m`) and, upon `R2`, accepts the corrected observation, updates `cop.time.observed` to raw `@time2`, and restores `cop.feed.status = "live"`

### Requirement: Bounded CoT XML element framing, SKG write governance, fixed-cap earliest-expiry eviction, and GCS isolation
`internal/tak` SHALL use XML element boundaries to recognize each complete `<event>` under a `64 KiB` read cap, reject `<!DOCTYPE>`/`<!ENTITY>`, buffer `256` events (drop-oldest), coalesce writes (`<= 1 Hz`/contact, `<= 4 Hz` `<= 64` batches on `entity.cop.upsert`), enforce a `512`-contact cap, evict expired (`expires + 60s`) and earliest-expiry overflow keys via `graph.mutation.delete`, and isolate `bbops.telemetry.>` and `internal/control`.

#### Scenario: XML comments, closing-tag whitespace, oversized frames, entity declarations, and floods preserve framing and 20 Hz UXS control
- **WHEN** a peer streams `<event>` elements containing `<!-- </event> -->` comments and `</event >` whitespace alongside `> 64 KiB` unclosed elements, `<!DOCTYPE>` bombs, `> 1,000` distinct CoT contacts with varying `cop.time.expires` at flood rates, and TCP resets while UXS vehicles stream `20 Hz` kinematics and execute `/control/*`
- **THEN** `internal/tak` parses complete `<event>` elements across comments and tag whitespace, rejects `> 64 KiB` elements and `<!DOCTYPE>`/`<!ENTITY>` while reading, caps `ENTITY_STATES` TAK contacts at `512` by evicting earliest-`cop.time.expires` (tie-broken by oldest `cop.time.received`) and expired keys via `graph.mutation.delete`, and leaves `20 Hz` WS #1 and `< 250 ms` teleop unimpaired

### Requirement: Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
Outbound sharing SHALL default to `sharing.enabled = false` with empty `allow_sysids`; when enabled, `internal/tak` SHALL export only allowlisted UXS vehicles with fresh valid `hasGlobalPos` fixes at `<= 1 Hz` using `uid="bbops.<org>.<platform>.uxs.<sysid>"`, domain types (`a-f-A-M-F-Q`, `a-f-G-E-V`, `a-f-S-X`), and allowlisted `<point>`/`<contact>`/`<track>` fields, drop inbound `bbops.` echoes, refuse `cop.provenance.network` entities, and send current state only on reconnect.

#### Scenario: Allowlisted fresh ownship vehicle exports deterministic bbops UID while echoes, unselected vehicles, stale fixes, and imported contacts are suppressed
- **WHEN** `sharing.enabled` is `true` with `allow_sysids = [1]`, `UXS #1` (`quadcopter`, fresh `hasGlobalPos`) and `UXS #2` (unlisted) are active alongside an imported `cop.provenance.network = "tak:alpha"` responder, the TAK Server echoes `uid="bbops.<org>.<platform>.uxs.1"` back on `:8089`, and the `:8089` link disconnects across 10 position updates before reconnecting
- **THEN** `bbops` exports only `UXS #1` at `<= 1 Hz` with `uid="bbops.<org>.<platform>.uxs.1"`, ignores the echoed `bbops.` event without creating an external contact, never exports `UXS #2`, imported TAK contacts, or stale/unmeasured GPS states, and after reconnect emits only `UXS #1`'s current live position without replaying intermediate fixes
