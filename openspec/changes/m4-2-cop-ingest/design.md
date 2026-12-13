## Context

- **Vocabulary & `Graphable` pattern (`internal/uxsvocab/entity_id.go:30-52`, `internal/uxsvocab/pack.go:19-187`, `internal/uxsvocab/snapshot.go:48-159,291-436`):** `bbops` registers declarative JSON vocabulary packs with `semengine/vocabulary`, mints validated `<= 256`-byte 6-part IDs (`<org>.<platform>.<system>.<domain>.<type>.<instance>`), and publishes `Graphable` payloads (`IndexingProfileSignal`) where repeated observations with an unchanged predicate set avoid `PREDICATE_INDEX` rewrites after entity birth.
- **Approved `#20` shared COP identity (`openspec/changes/tak-interop-profile/design.md:31-38,49-56`):** Reserves `internal/copvocab` (`bbops-cop` pack, `EntityDomainDelegation{Producer: "bbops", Domain: "cop", Type: "contact"}`) with `<org>.<platform>.situational.cop.contact.<slug>` and requires zero dead reckoning for `tak:*` responder contacts.
- **Host boot, SSRF & batch ingest (`cmd/bbops/main.go:36-101`, `internal/host/config.go:307-317`, `internal/host/runtime.go:44-62,104-111,260-303,349-357,662-678`, `internal/host/tiles.go:138-195,1349-1388`, `internal/mavlink/publisher.go:19-199`):** `ValidateOffline` registers vocab packs, `Start` registers `PayloadRegistry` entries and manages `control.Service` alongside `ServiceManager` without KV flow migration, `tiles.go` validates offline config and enforces SSRF-guarded HTTP dialing, and `mavlink` batches `entity.*` JetStream writes without blocking.
- **UI external contacts (`ui/src/lib/stores/skg.svelte.ts:77-96,138-149,194-208,340-424,718-785`, `ui/src/lib/viewport/ned-grid.ts:172-198,1344-1350`, `ui/src/lib/components/TacticalCanvas.svelte:699-769`, `ui/src/lib/hud/view-model.ts:1165-1217`, `ui/src/lib/components/AuthorityBanner.svelte:123-163`):** `skg.svelte.ts` already isolates `ExternalContactEntityState` (`sixParts[3] === "cop"` or `cop.*` triples) from `commandableVehicles`; `ned-grid.ts` provides `localNedToLla`; `TacticalCanvas.svelte` draws contacts in `rAF`.
- **Clean-room boundary (`PROVENANCE.md:7-34`, `go.mod:3-37`):** Zero GPLv3 or `semlink`/`semops` imports; `C360Studio/semconnect` pins `semstreams` and is not in Tier 1, so CS API is consumed strictly over standard HTTP/JSON & GeoJSON.

## Goals / Non-Goals

- **Goals:** Register `cop.*` vocabulary and local-authority ID minting (`internal/copvocab`); implement clean-room OGC CS API Parts 1 & 2 (`23-001`/`23-002`) + ADS-B + AIS + weather + static GeoJSON edge adapters with loopback-default SSRF allowlists, byte caps, and `<= 4 Hz` governance (`internal/copfeeds`); wire `-cop-feeds` into `cmd/bbops`/`internal/host`; add TTL-bounded `rAF` dead-reckoning, viewshed rendering, dual timestamps, and honest staleness UX in `ui/`.
- **Non-Goals:** Hosting a northbound OGC CS API server inside `bbops`, importing `C360Studio/semconnect` Go packages, publishing external contacts on `20 Hz` `bbops.telemetry.>`, or exposing actuation to non-`0xB1` contacts.

## Decisions

### Decision 1: `bbops-cop` Vocabulary Pack, Honest-Presence `ContactSnapshot` & Local-Authority Entity Identity (`internal/copvocab`)

- **Option A (Unified `situational.cop.contact.<slug>` + honest-presence `ContactSnapshot` — Recommended):** Register `bbops-cop` (`EntityType = "cop.contact"`, `EntityDomainDelegation{Producer: "bbops", Domain: "cop", Type: "contact"}`) with all 11 lowercase underscore-free `cop.*` predicates (`cop.contact.category`, `cop.source.{observedat,resulttime,ttlsec,stale,provider,externalid,uri}`, `cop.kinematics.{course,speedmps}`, `cop.sensor.viewshed`) plus reused `geo.location.*` and `dc.terms.title` in `cop.contact.v1` (`IndexingProfileSignal`). Emit required contact predicates plus supplied optional values, preserve genuine measured zero values (`altitude == 0`, `course == 0`, `speedMps == 0`, `stale == false`), and omit unknown/absent optional values (so 2D `[lon, lat]` points omit `geo.location.altitude` and observations without `resultTime` omit `cop.source.resulttime`); repeated observations with the same predicate set leave `PREDICATE_INDEX` revisions unchanged. Mint `<org>.<platform>.situational.cop.contact.<slug>` (`<slug> = "<provider-slug>-<16-hex-sha256(provider-slug || 0x00 || external-id)>"`, `<= 256` B), storing upstream UIDs in `cop.source.externalid` to prevent `authority_foreign` rejections and aligning with `#20` (`tak-interop-profile/design.md:31-38`) and `skg.svelte.ts:719,763`.
  - *Cost & Blast Radius:* ~280 LOC in `internal/copvocab`; zero `go.mod` changes; shared foundation for `#17` and `#21` with lossless sparse-contact semantics.
  - *Forecloses:* Encoding mutable contact kind/category into segment 5 of the entity ID or fabricating synthetic zeros for absent optional measurements.
- **Option B (`<org>.<platform>.cop.<domain>.<kind>.<slug>` literal draft layout or forced fixed 15-predicate zero-padding):** Conflicts with approved `#20` (`tak-interop-profile/design.md:32`), orphans keys on reclassification, or fabricates `geo.location.altitude = 0` and bogus timestamps for 2D/sparse contacts.
  - *Cost & Blast Radius:* Misrepresents unknown elevation/timestamps as measured zero or requires per-kind `EntityDomainDelegation` entries and dual segment matching in `skg.svelte.ts:719,763`.
  - *Forecloses:* Unified `#17`/`#20`/`#21` `bbops-cop` identity and honest unknown-vs-zero semantics.
- **Adopter Seam:** Producers call `copvocab.ContactEntityID(org, platform, providerSlug, externalID)` and emit `cop.contact.v1` on `entity.cop.upsert`; existing `uxs.vehicle.v1` callers are unaffected.

### Decision 2: Clean-Room OGC CS API (Parts 1 & 2) + Multi-Source Edge Adapters & Loopback-Default SSRF Policy (`internal/copfeeds`)

- **Option A (Pure-Go stdlib HTTP/JSON + GeoJSON edge adapters with loopback-default SSRF allowlist — Recommended):** Build pluggable adapters in `internal/copfeeds`: OGC CS API Part 1 (`/systems`, `/deployments`, `/samplingFeatures` frustum/sector viewsheds) & Part 2 (`/datastreams`, `/observations`, `/systemEvents` via `application/json` / `application/om+json`, separating `phenomenonTime` vs `resultTime`, normalizing `CRS84` `[lon, lat]` and `[lon, lat, altEllipsoid]` at the edge), ADS-B (`dump1090` `aircraft.json` + OpenSky `/api/states/all`), AIS vessel JSON, weather cell GeoJSON, and static local GeoJSON geofence/infrastructure packs (`os.OpenRoot`). Allow loopback (`127.0.0.1`, `::1`, `localhost`) by default; require explicit `allowed_hosts` for remote hosts while always blocking unspecified, multicast, link-local, and HTTP redirects (`Proxy: nil`, `http.ErrUseLastResponse`); scrub credentials from `cop.source.uri`/logs. Apply `4 MiB` HTTP / `8 MiB` file byte caps and `<= 4 Hz` (`>= 250 ms`) rate governors, process every valid contact in an accepted payload (no extra arbitrary contact-count cutoff), and publish via non-blocking `PublishBatchToStream` strictly onto `entity.cop.upsert`.
  - *Cost & Blast Radius:* ~900 LOC in `internal/copfeeds`; zero new `go.mod` deps; preserves `bbops.telemetry.>` strictly for `0xB1` UXS vehicles.
  - *Forecloses:* Northbound CS API server hosting in `bbops`, un-allowlisted remote dialing, and browser-exposed credentials.
- **Option B (Import `C360Studio/semconnect` Go packages or fetch external feeds from the browser):** Pulls `semstreams` into `go.mod` (violating `PROVENANCE.md` Tier 1) or exposes auth tokens and unthrottled fetches in the browser.
  - *Cost & Blast Radius:* Dependency graph conflict or security/governance bypass.
  - *Forecloses:* Single-engine clean-room dependency hygiene and host-enforced SSRF/rate limits.
- **Adopter Seam:** Feed adapters implement a narrow `Adapter` interface returning `[]*copvocab.ContactSnapshot`; booting without feed config starts zero pollers and makes zero outbound calls.

### Decision 3: Host Runtime Wiring & Optional `-cop-feeds` CLI Flag (`cmd/bbops` + `internal/host`)

- **Option A (Unconditional `copvocab` registration + optional `-cop-feeds <path>` service in `host.Runtime` — Recommended):** Register `copvocab.Register()` in `internal/host/config.go:311-317` and `copvocab.RegisterPayloads(payloadReg)` in `internal/host/runtime.go:291-302` unconditionally; add `-cop-feeds` in `cmd/bbops/main.go:36-85` (validated offline in `-validate` and before listener startup) and manage `copfeeds.Service` in `host.Runtime` (`Start`/`Stop`, matching `control.Service` at `runtime.go:266-278,352-354,663-669`) with zero `configs/bbops.json` changes.
  - *Cost & Blast Radius:* ~60 LOC in `cmd/bbops` and `internal/host`; zero KV migration risk and keeps feed credentials out of `ConfigManager` KV snapshots.
  - *Forecloses:* Persisting external feed auth headers inside NATS KV flow configs.
- **Option B (Mandatory `cop-feeds` component in `configs/bbops.json`):** Requires `upgradeLegacyFlowInMemory`/`migratePersistedFlow` updates and stores feed config in KV.
  - *Cost & Blast Radius:* Higher boot/migration blast radius across all existing host tests.
  - *Forecloses:* Zero-migration offline cold start and KV secret isolation.
- **Adopter Seam:** Zero-flag boot runs identically to `M4.1` with zero pollers while ready to ingest `cop.contact.v1` over `entity.cop.upsert`; operators opt in via `-cop-feeds`.

### Decision 4: Client TTL-Bounded `rAF` Dead-Reckoning, Viewshed Overlay & Staleness UX (`ui/src/lib/`)

- **Option A (Pure freshness + `rAF` tangent-plane DR clamped at TTL + non-safety viewshed/stale styling — Recommended):** Extend `ExternalContactEntityState` in `ui/src/lib/stores/skg.svelte.ts:138-141,340-424,718-785` to parse all 11 `cop.*` predicates (preferring canonical predicates while preserving `M2`/`#20` fallbacks and `sixParts[2] === "cop" || sixParts[3] === "cop"`, never admitting external contacts to `commandableVehicles`). Add `evaluateExternalContactFreshness(contact, nowMs)` (evaluating staleness strictly from `observedAt` (`phenomenonTime`) vs `ttlSec` / explicit `stale` / `expiresAt`, never `resultTime`) and `deadReckonExternalContact(contact, nowMs)` (advancing position in `TacticalCanvas.svelte`'s `rAF` loop via `ned-grid.ts:172-198` `localNedToLla` strictly for fresh moving contacts with `0 <= dtSec <= ttlSec`, clamping `dtSec < 0` to `0`, halting/clamping at `dtSec = ttlSec` once stale without backward jump, and never extrapolating static categories `geofence`/`infrastructure`/`camera-sensor`/`weather-cell`, `staleFlag === true`, zero speed, or `tak:*` provenance per `#20`). Render `viewshed` polygons/sectors in non-safety cyan/slate tones, fade stale contacts with a `STALE` badge, and show `observedAt`/`resultTime`/`provider` in `AuthorityBanner.svelte` with zero vehicle authority affordances.
  - *Cost & Blast Radius:* ~250 LOC across `skg.svelte.ts`, `view-model.ts`, `TacticalCanvas.svelte`, and `AuthorityBanner.svelte`; zero new npm deps; zero reactive `$state` churn per animation frame.
  - *Forecloses:* Unbounded past-TTL extrapolation, TAK responder dead-reckoning, or decorative use of reserved vehicle safety hues.
- **Option B (Svelte `$state` interval interpolation or unbounded dead-reckoning):** Causes reactive DOM churn or drifts stale tracks off-map indefinitely.
  - *Cost & Blast Radius:* Violates `rAF` canvas discipline and misrepresents stale observations.
  - *Forecloses:* Smooth 60 fps motion with honest staleness boundaries.
- **Adopter Seam:** Existing `ExternalContactEntityState` consumers and `M2`/`#20` tests keep working unchanged; new `cop.*` contacts automatically gain viewsheds, bounded DR, and staleness UX.

## Risks / Trade-offs

- **`#17` vs `#20` Entity ID Shape:** Decision 1A uses `<org>.<platform>.situational.cop.contact.<slug>` (matching approved `#20` and `semengine`'s `domain.type` slot) rather than `#17`'s draft `<org>.<platform>.cop.<domain>.<kind>.<slug>`.
- **CS API Dialect Variance:** Real-world CS API servers vary between GeoJSON `FeatureCollection` and bare JSON arrays (`items`); parsers must accept both bounded forms and reject malformed/non-finite coordinates cleanly.
- **Clock Skew:** Future-dated `observedAt` (`nowMs < observedAtMs`) clamps DR elapsed time to `0` so contacts never jump backwards.

## Migration Plan

1. Obtain proposal/design approval at current digest (`proposal.md`, `design.md`, `specs/{cop-ingest,host-runtime,cop-ui}/spec.md`).
2. Implement `internal/copvocab`, `internal/copfeeds`, and `cmd/bbops` + `internal/host` wiring with unit/fuzz/integration tests and `ateam mutate`.
3. Implement `ui/` `cop.*` parsing, TTL-bounded `rAF` DR, viewsheds, and staleness UX with Vitest + property tests + UI copy-typecheck-test-restore mutation check, and pass `task verify`.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, 3A, and 4A—including 1A's `<org>.<platform>.situational.cop.contact.<slug>` alignment with approved `#20` over `#17`'s draft segment order—unless another option is named).
