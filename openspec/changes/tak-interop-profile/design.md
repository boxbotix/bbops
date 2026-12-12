## Context

- **Clean-room & toolchain (`PROVENANCE.md:7-33`, `THIRD_PARTY_NOTICES:1-51`, `go.mod:3-37`):** `bbops` is MIT (`go 1.26.11`, `semengine v0.1.0-alpha.7`), forbidding GPLv3 and retired `semlink`/`semops` imports. `deptofdefense/AndroidTacticalAssaultKit-CIV` is GPLv3 and `GoATAK` is unapproved, so ATAK-CIV, WinTAK-CIV, iTAK, and OTS TAK Server run strictly as external black-box wire peers (matching QGC in `docs/architecture/comms-topology.md:80-81`), while wire codecs derive solely from MITRE's public-release *Developer's Guide to Cursor on Target* (CoT v2.0 XML), MIL-STD-2525 public-domain type atoms, and Go stdlib `crypto/tls`, `crypto/x509`, and `encoding/xml`.
- **Host & SKG pipeline (`configs/bbops.json:3-29,56-138,254-315`, `cmd/bbops/main.go:33-95`, `internal/host/config.go:52-125`, `internal/host/runtime.go:44-83,143-181,244-296,312-348`):** `bbops` boots embedded NATS/JetStream (`ENTITY` on `entity.>`, `256 MiB`, `discard: "old"`), `ConfigManager` (persisting `baseCfg` to NATS KV), `graph-ingest` (`WriteOwnerOnly` on `ENTITY_STATES` KV + `graph.mutation.>`), `projection.MutationClient` (`runtime.go:74,245`), WS #1 (`bbops.telemetry.>`, `20 Hz` UXS lane), and WS #2 (`ENTITY_STATES` `4 Hz` `kv-watch`).
- **UXS & control isolation (`internal/uxsvocab/entity_id.go:30-52`, `internal/uxsvocab/pack.go:19-148`, `internal/uxsvocab/snapshot.go:48-159`, `internal/mavlink/publisher.go:19-199`, `internal/control/service.go:28-62`, `internal/control/vocab.go:17-60`):** Controllable vehicles use `<org>.<platform>.robotics.uxs.vehicle.<sysid>` (`1..=254`), lower-kebab 3-part predicates (`[a-z][a-z0-9]*(-[a-z0-9]+)*`), non-blocking batch flushes, and UDP-pinned `/control/{command,teleop}` (`runtime.go:259-272,316`).
- **UI COP seam (`ui/src/lib/uxs.ts:53-129`, `ui/src/lib/stores/skg.svelte.ts:41-96,138-149,340-424,718-785`, `ui/src/lib/viewport/adapter.ts:39-48`):** `parseCopEntityState` already classifies 6-part IDs where `sixParts[3] === "cop"` (`skg.svelte.ts:719,763`) as `ExternalContactEntityState` (excluded from `commandableVehicles`, `skg.svelte.ts:194-198`) and reads `dc.terms.title`, `geo.location.*`, `cop.provenance.source`, `cop.time.{observed,received,expires}`, `cop.location.uncertainty-m`, `cop.feed.status`, and `cop.contact.type`.

| Qualified Peer / Artifact | Version / Profile | Role & License / Provenance Stance |
| :--- | :--- | :--- |
| **OTS TAK Server (Docker)** | `5.2`–`5.5` (`:8089` `stdssl` mTLS TCP) | External black-box lab/TOC hub (U.S. Gov/TAK PC dist; zero JAR/source inspection or embedding in `bbops`) |
| **ATAK-CIV / WinTAK-CIV / iTAK** | `5.2`–`5.5` / `5.2`–`5.5` / `2.2+` | External black-box EUD peers via TAK Server (`ATAK-CIV` is **GPLv3** — zero code or `.proto` reuse) |
| **MITRE CoT v2.0 + MIL-STD-2525** | CoT XML v2.0 (TAK Protocol v0) | Approved public-release XML schema & U.S. Gov public-domain symbology type atoms (`a-*`, `b-m-p-*`, `t-x-*`) |
| **Go `1.26` stdlib + `semengine`** | `crypto/tls`, `encoding/xml`, `v0.1.0-alpha.7` | Approved BSD-3-Clause stdlib + Tier-1 MIT SKG (`PROVENANCE.md:10`); zero `GoATAK`, `semlink`, or `semops` reuse |

## Goals / Non-Goals

Qualify the OTS TAK Server / EUD interoperability profile above, clean-room CoT v2.0 XML over mTLS wire rules, host-only PEM credentials, clock-skew and retention bounds, `M5`-compatible provenance and deterministic UID echo/split-horizon invariants, separated `#17` -> `#21` -> `#22` dependencies, and reproducible CI + lab test plans. Non-goals: TAK serving/listeners, `:8446` enrollment, `:8443` Marti REST/packages/mission sync, UDP multicast, chat/polygons/video (`#19`/`#65`), vehicle actuation or `20 Hz` Lane 1 access, new `sem*` services, or `M0`–`M3` changes.

## Decisions

### Decision 1: Outbound mTLS 1.2+ CoT v2.0 XML (Protocol v0) via Go stdlib + PEM files vs Protocol v1 Protobuf + PKCS#12
- **Option A (Recommended):** Connect outbound over TCP/TLS 1.2+ (`:8089` `stdssl`) to OTS **TAK Server `5.2`–`5.5`** using **CoT v2.0 UTF-8 XML (TAK Protocol v0)**. TAK Server starts `:8089` streams in XML v0 and offers `t-x-takp-v` (`TakProtocolSupport version="1"`), never mandating `0xbf` protobuf upgrade; ignoring `t-x-takp-v` preserves bidirectional CoT XML while TAK Server translates for protobuf EUDs, and `30 s` `t-x-c-t` XML keepalives satisfy `pingTimeoutSeconds="600"` without emitting phantom vehicle icons when `#22` sharing is off. Frame on `</event>` with a `64 KiB` pre-decode cap and reject `<!DOCTYPE>`/`<!ENTITY>` before `encoding/xml` tokenizing. Provision filesystem PEMs (`ca_file`, `cert_file`, `key_file`, converted once offline from TAK `.p12` via `openssl pkcs12`), enforcing strict `RootCAs` + SAN `ServerName` verification (never `InsecureSkipVerify`) and keeping paths/keys out of NATS KV, HTTP/WS, and logs.
  - *Cost & blast radius:* ~350 LOC in `internal/tak`; zero new `go.mod` dependencies; zero impact when disabled.
  - *Forecloses:* Direct `0xbf`-only binary links without an XML-v0 server, and loading unextracted `.p12` bundles without `openssl pkcs12`.
- **Option B:** Negotiate TAK Protocol v1 (`t-x-takp-q` -> `0xbf 0x01`) and parse `.p12` bundles directly in Go.
  - *Cost & blast radius:* Adds PKCS#12 + protobuf dependencies and risks GPLv3 `ATAK-CIV` `.proto` provenance taint for zero gain on single-server `:8089` links.
  - *Forecloses:* Pure-stdlib zero-dependency clean-room verification.
- *Adopter seam:* Operators convert `client.p12` + `truststore-root.p12` to `0600` PEM files once and pass host TAK flags/config; doing nothing leaves TAK disabled with zero open sockets or required certs.

### Decision 2: Local-authority 6-part `cop` IDs, `tak:<server-slug>` provenance, and `bbops.` origin UIDs vs raw UID pass-through
- **Option A (Recommended):** In shared `internal/copvocab` (`bbops-cop` pack), mint `<org>.<platform>.situational.cop.<kind>.<slug>` (`kind` in `{"responder","marker"}`, `<slug>` = `<server-slug>-<16-hex-sha256(server-slug || 0x00 || raw-uid)>`, `<= 256` B, matching `skg.svelte.ts:719,763` `sixParts[3] === "cop"` and `semengine/pkg/types.ValidateEntityID`). Stamp `cop.provenance.network = "tak:<server-slug>"`, `cop.provenance.source = "tak:<server-slug>"`, `cop.provenance.external-id = <raw CoT uid>`, and `cop.contact.{type,cot-type}` (`a-*` -> `responder`, `b-m-p-*` and unknown types in valid `<event><point>` -> `marker`; non-positional/control/tasking payloads never enter SKG or `internal/control`). For `#22`, format outbound CoT `uid` deterministically from ADR-102 authority as `bbops.<org>.<platform>.uxs.<sysid>` (reserving `bbops.<org>.<platform>.ann.<id>` for `#19`/`#65`), drop any inbound CoT `uid` prefixed `bbops.`, and refuse outbound export for any entity carrying `cop.provenance.network`.
  - *Cost & blast radius:* ~180 LOC in `internal/copvocab` + `internal/tak`; zero `authority_foreign` rejections; zero UI selector regressions.
  - *Forecloses:* Recovering raw CoT `uid` text from segment 6 without reading `cop.provenance.external-id`.
- **Option B:** Embed sanitized raw CoT `uid` in segment 6 and suppress echoes via per-connection in-memory UID tables.
  - *Cost & blast radius:* Collision/256-byte failures on dotted/long CoT UIDs, plus ghost icons across reconnects and `#65` backup-gateway failover.
  - *Forecloses:* Stateless echo suppression and zero-rework `M5` (`#65`) `leaf` -> `gateway` split-horizon promotion.
- *Adopter seam:* `skg.svelte.ts` consumers read `ExternalContactEntityState` unchanged; `#22` and `#65` enforce `provenance == "tak:<S>"` split-horizon drop and `bbops.` echo drop with no schema migration.

### Decision 3: Source-time preservation, `5 m` clock-skew clamp, bounded queues, and `graph.mutation.delete` eviction vs `now()` re-stamping
- **Option A (Recommended):** Preserve CoT `@time` in `cop.time.observed` (`phenomenonTime`) and host arrival in `cop.time.received` (`resultTime`). Reject `stale < time`, invalid WGS-84 (`lat` outside `[-90,90]`, `lon` outside `[-180,180]`), and per-contact events with `@time` strictly older than accepted `cop.time.observed`. Let `ttl = clamp(stale - time, 5s, 24h)`: when `|received - time| <= 5m`, set `cop.time.expires = time + ttl` (`cop.feed.status = "live"` until expiry); when `|received - time| > 5m`, mark `cop.feed.status = "degraded"` and clamp local expiry to `received + min(ttl, 15m)`. Bound decode queue (`256` events, drop-oldest with counter), coalesce SKG writes (`<= 1 Hz`/contact, `<= 4 Hz` batch `<= 64` onto `entity.cop.upsert`), cap retained TAK contacts at `512` (`1..=2048`), evict expired (`now >= expires + 60s` grace) or oldest-expiry overflow contacts via `projection.MutationClient` (`graph.mutation.delete`), and render responders at last-known position with zero dead reckoning.
  - *Cost & blast radius:* Bounded memory/KV footprint (`<= 512` contacts); zero contention with `bbops.telemetry.>` or `/control/*`.
  - *Forecloses:* Retaining `> 512` simultaneous TAK tracks per server without raising config or keeping expired tracks forever in `ENTITY_STATES`.
- **Option B:** Overwrite skewed `@time` with `now()` and leave expired contacts permanently in `ENTITY_STATES`.
  - *Cost & blast radius:* Falsifies `phenomenonTime` ordering across relays and leaks unbounded `ENTITY_STATES` / WS #2 sync keys.
  - *Forecloses:* Honest observation-time auditing and constant-memory 24h+ operations.
- *Adopter seam:* UI panels display `observedAt`, `receivedAt`, `expiresAt`, and `degraded`/`stale` badges honestly and prune deleted contacts automatically on WS #2 `delete` frames.

### Decision 4: Disabled-by-default `internal/tak` host lifecycle and 3-tier `#17` -> `#21` -> `#22` dependency split vs monolithic service
- **Option A (Recommended):** Keep all TAK logic in `internal/tak` inside `bbops` (outside `semengine` core), `enabled: false` by default with jittered `1 s -> 30 s` reconnect backoff and cancellable host lifecycle (`internal/host/runtime.go`), keeping TLS paths/secrets out of `ConfigManager` KV snapshots. Split delivery into: (1) `#17` shared `internal/copvocab` + `skg.svelte.ts` freshness foundation, (2) `#21` receive-only `internal/tak` mTLS ingress + eviction, and (3) `#22` opt-in `sharing.enabled: false` + explicit `allow_sysids` (`<= 1 Hz`/vehicle, fresh measured `hasGlobalPos` only, field-allowlisted CoT `a-f-A-M-F-Q`/`a-f-G-E-V`/`a-f-S-X` `<point>` + `<contact callsign>` + `<track course speed>`, current-state-only reconnect).
  - *Cost & blast radius:* Clean vertical slices; `#17` unblocks `#21` and `#23` while `#22` remains optional.
  - *Forecloses:* Enabling outbound sharing without first qualifying `#21` mTLS ingress.
- **Option B:** Ship a separate `semtak` daemon or merge `#17`, `#21`, and `#22` into one PR.
  - *Cost & blast radius:* Breaks single-binary `bbops` deployment (`#20` forbids new `sem*` services) or couples CS API, mTLS ingress, and sharing in one diff.
  - *Forecloses:* Single-binary field deployment and incremental qualification.
- *Adopter seam:* Existing `bbops` flags, `StartEphemeral` tests, and offline boots behave identically when TAK is unconfigured (`enabled: false`).

## Risks / Trade-offs

- **Recorded compatibility gaps:** `M4.2b/c` explicitly omits `0xbf` binary protobuf framing, in-process `.p12` decoding (offline `openssl pkcs12` runbook used instead), `:8446` certificate enrollment, `:8443` Marti REST / Mission Packages / Data Sync, UDP multicast (`239.2.3.1:6969`), and `b-t-f` GeoChat / `u-d-*` polygons / `__video` pointers (deferred to `#19` and `#65`).
- **CoT `9999999` unknown sentinels:** MITRE CoT uses `>= 999999` for unknown `hae`/`ce`/`le`; parsers normalize sentinel values to `null` altitude and `null` `uncertaintyMeters` rather than `10,000 km` coordinates.

## Migration Plan

1. **Deterministic CI qualification (`#21`/`#22`, `task verify`):** In-process Go `crypto/tls` loopback mTLS fake TAK Server testing CA/SAN mismatch refusal, `t-x-takp-v` ignore, `t-x-c-t` keepalive, `64 KiB`/DOCTYPE refusal (`testing.F` fuzz + `ateam mutate`), `9999999` sentinel mapping, `> 5 m` clock skew, out-of-order/duplicate histories against a test-owned reference model, `512`-contact eviction, `bbops.` echo drop, split-horizon refusal, current-state-only reconnect, and `20 Hz` UXS telemetry/actuation isolation under flood/outage.
2. **Reproducible OTS lab qualification (`#21`/`#22` runbook):** Start OTS `TAK Server Docker 5.2–5.5` (`:8089` `stdssl`), convert `bbops` client `.p12` to `0600` PEMs via `openssl pkcs12`, connect `ATAK-CIV 5.2–5.5` (or `iTAK 2.2+` / `WinTAK-CIV 5.2–5.5`) and `bbops`: verify EUD responder PLI + point marker render on `bbops` COP with `tak:<server-slug>` provenance and expiry (`#21`), then enable `allow_sysids: [1]` and verify `bbops.<org>.<platform>.uxs.1` updates on the EUD while unselected vehicles and imported TAK contacts never export (`#22`).

## Open Questions

None beyond proposal approval (`Architect/Developer: gemini (gemini-4-carbon, medium)`).
