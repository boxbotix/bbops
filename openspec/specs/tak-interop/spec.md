# tak-interop Specification

## Purpose
Defines `bbops`'s clean-room MIT outbound mTLS CoT v2.0 XML (`:8089`) TAK client interoperability profile (`internal/tak`, `internal/copvocab`), covering strict TLS 1.2+ credential isolation, source-scoped `cop.contact.<slug>` identity and clock-skew-bounded freshness, bounded element framing and revision-fenced `MutationClient.Delete` eviction, and opt-in allowlisted vehicle position sharing with deterministic `bbops.` origin UIDs and split-horizon echo suppression.

## Requirements

### Requirement: Clean-room CoT v2.0 XML over mTLS client profile and TLS credential isolation
`internal/tak` SHALL act strictly as a disabled-by-default outbound TLS 1.2+ CoT v2.0 XML client (`:8089`, MITRE Case `#06-0249` `event.xsd` v2.0) using Go stdlib `crypto/tls` + `encoding/xml`, loading host-only PEM `ca_file`/`cert_file`/`key_file` with strict CA + SAN checks, ignoring non-positional `t-*` control offers without `0xbf` upgrade or unestablished CoT heartbeats, backing off `1 s -> 30 s`, and never serving TAK, reusing GPLv3/`GoATAK`/`semlink`/`semops`, or leaking secrets.

#### Scenario: Verified mTLS connection stays in CoT v2.0 XML past non-positional t-x-takp-v control offer without unrequested heartbeats
- **WHEN** `internal/tak` connects to a TLS 1.2+ `:8089` peer presenting a server certificate signed by `ca_file` matching `ServerName`, receives a `t-x-takp-v` control event followed by CoT v2.0 `<event>` XML frames, and remains idle with outbound sharing disabled
- **THEN** the client completes mutual TLS authentication, ignores the `t-x-takp-v` control frame without emitting `0xbf` protobuf bytes or unestablished CoT heartbeat/vehicle markers, and decodes subsequent CoT v2.0 XML positional events normally

#### Scenario: Untrusted CA, mismatched SAN, missing client PEM, or secret-surface probe fails closed without leaking credentials
- **WHEN** `internal/tak` is configured against a server with an untrusted CA, expired cert, or wrong SAN `ServerName`, or with unreadable PEM paths, and callers inspect `ConfigManager` KV snapshots, `ENTITY_STATES`, GraphQL, WebSocket streams, and log output
- **THEN** the TLS handshake or startup validation fails closed with bounded retry backoff, zero CoT frames are read or sent, and zero PEM contents, private keys, or credential paths appear in NATS KV, HTTP/WS payloads, or logs

### Requirement: Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
`internal/copvocab` and `internal/tak` SHALL reuse one `<org>.<platform>.situational.cop.contact.<slug>` ID per `(server-slug, uid)` for valid WGS-84 `<point>` events, set `cop.contact.type` (`"responder"` for `a-{f,n,u,h}-{A,G,S}*`, else `"marker"`), drop control/tasking events, omit `== 9999999.0` per `hae`/`ce`/`le`, set `cop.provenance.network` and `cop.provenance.source` to `"tak:<server-slug>"` and `cop.provenance.external-id` to raw `uid`, and mark `live` only while `now < expires`.

#### Scenario: Responder PLI, generic markers, same-UID type updates, and independent per-field 9999999.0 sentinels reconcile accurately
- **WHEN** the stream delivers an `a-f-G-U-C` responder (dotted `uid`, `hae="9999998.0"`, `ce="9999999.0"`, `le="10000000.0"`), a `b-m-p-s-m` marker (`hae="9999999.0"`, `ce="10000000.0"`, `le="9999998.0"`), an `a-u-X-custom` event (`uid="track-9"`, `hae="10000000.0"`, `ce="9999998.0"`, `le="9999999.0"`) later updated as `a-f-G-U-C` (`hae="-15.0"`), and a `t-x-d-d` control payload
- **THEN** each sender reuses one `<org>.<platform>.situational.cop.contact.<slug>` ID (`0` `authority_foreign` errors) with `track-9` updating `cop.contact.type` from `"marker"` to `"responder"`, `cop.provenance.network` and `cop.provenance.source` store `"tak:<server-slug>"` with raw `uid` in `cop.provenance.external-id`, `hae`/`ce`/`le` retain `9999998.0`, `10000000.0`, and `-15.0` while omitting only `== 9999999.0`, and control payloads drop

#### Scenario: Ordinary and clock-corrected observations evaluate arrivals before, at, and after expiry without marking expired data live
- **WHEN** ordinary contact `A` receives timely reports before `expires`, at `received == expires`, after `expires` (`received > expires`), plus an older `@time < incumbent`, while contact `B` arrives `+2h` future-skewed at `11:59` (`degraded`) and corrects its clock with `time=12:00, stale=12:01` arriving at `12:04` (after expiry), at `12:05` (`time=12:04, stale=12:05`, at expiry), and at `12:05:30` (`time=12:05:20, stale=12:10`, before expiry)
- **THEN** contact `A` drops the older `@time` report and marks arrivals `< expires` as `"live"` and arrivals `==` or `>` `expires` as `"stale"`, while contact `B` accepts each clock-corrected raw `@time` (clearing future-skew `degraded` state) but marks `12:04` (after `12:01` expiry) and `12:05` (at `12:05` expiry) as `"stale"` and marks only `12:05:30` (`< 12:10` expiry) as `"live"`

### Requirement: Bounded CoT XML element framing, SKG write governance, and revision-fenced MutationClient.Delete eviction
`internal/tak` SHALL use XML element boundaries to recognize each complete `<event>` under a `64 KiB` read cap, reject `<!DOCTYPE>`/`<!ENTITY>`, buffer `256` events (drop-oldest), coalesce writes (`<= 1 Hz`/contact, `<= 4 Hz` `<= 64` batches on `entity.cop.upsert`), enforce a fixed `512`-contact cap, delete expired (`expires + 60s`) and earliest-expiry overflow contacts via revision-fenced `projection.MutationClient.Delete`, and isolate `bbops.telemetry.>` and `internal/control`.

#### Scenario: XML comments, tag whitespace, oversized frames, and floods evict expired and overflow keys via MutationClient.Delete without stalling 20 Hz control
- **WHEN** a peer streams `<event>` elements with `<!-- </event> -->` comments and `</event >` whitespace alongside `> 64 KiB` unclosed elements, `<!DOCTYPE>` bombs, `> 1,000` distinct CoT contacts with varying `cop.time.expires` values (some crossing `expires + 60s`), and TCP resets while UXS vehicles stream `20 Hz` kinematics and execute `/control/*`
- **THEN** `internal/tak` parses complete `<event>` elements across comments and whitespace, rejects `> 64 KiB` elements and `<!DOCTYPE>`/`<!ENTITY>` while reading, removes both post-expiry (`now >= expires + 60s`) keys and `512`-cap earliest-`cop.time.expires` overflow keys from `ENTITY_STATES` via `projection.MutationClient.ReadAuthoritative` + `projection.MutationClient.Delete`, and leaves `20 Hz` WS #1 and `< 250 ms` teleop unimpaired

### Requirement: Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
Outbound sharing SHALL default to `sharing.enabled = false` with empty `allow_sysids`; when enabled, `internal/tak` SHALL export only allowlisted UXS vehicles with `hasGlobalPos` (`age < max_export_age`) at `<= 1 Hz` using `uid="bbops.<org>.<platform>.uxs.<sysid>"`, types `a-f-A-M-F-Q`/`a-f-G-E-V`/`a-f-S-X`, and `<point>`/`<contact>`/`<track>` (`9999999.0` unmeasured `ce`/`le`), drop inbound `bbops.` echoes, refuse `cop.provenance.network` entities, and send current state only on reconnect.

#### Scenario: Allowlisted fresh ownship vehicle exports deterministic bbops UID while echoes, unselected vehicles, stale fixes, and imported contacts are suppressed
- **WHEN** `sharing.enabled` is `true` with `allow_sysids = [1]`, `UXS #1` (`quadcopter`, fresh `hasGlobalPos`) and `UXS #2` (unlisted) are active alongside an imported `cop.provenance.network = "tak:alpha"` responder, the TAK Server echoes `uid="bbops.<org>.<platform>.uxs.1"` back on `:8089`, and the `:8089` link disconnects across 10 position updates before reconnecting
- **THEN** `bbops` exports only `UXS #1` at `<= 1 Hz` with `uid="bbops.<org>.<platform>.uxs.1"` and `ce="9999999.0" le="9999999.0"`, ignores the echoed `bbops.` event without creating an external contact, never exports `UXS #2`, imported TAK contacts, or fixes at/after `max_export_age` (`3s` bench / `10s` `mesh-supervisory`), and on reconnect emits only current state
