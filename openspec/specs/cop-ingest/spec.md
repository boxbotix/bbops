# cop-ingest Specification

## Purpose
TBD - created by archiving change m4-2-cop-ingest. Update Purpose after archive.

## Requirements

### Requirement: COP consumer vocabulary pack, local-authority ID minting, and ContactSnapshot payload
`internal/copvocab` SHALL register `bbops-cop` (`cop.contact`, `EntityDomainDelegation{Producer: "bbops", Domain: "cop", Type: "contact"}`) with 11 lowercase 3-part `cop.*` predicates (`cop.contact.category`, `cop.source.{observedat,resulttime,ttlsec,stale,provider,externalid,uri}`, `cop.kinematics.{course,speedmps}`, `cop.sensor.viewshed`), mint local `<org>.<platform>.situational.cop.contact.<slug>` IDs, and emit `cop.contact.v1` preserving measured zero and omitting unknown optionals.

#### Scenario: Registered COP predicates obey 3-part lowercase grammar and local-authority IDs prevent authority_foreign writes
- **WHEN** `copvocab` registers `bbops-cop` and mints local-authority IDs from arbitrary foreign UIDs (dotted URNs, UUIDs, slashes, Unicode, overlong strings) alongside invalid `org`/`platform`/`provider`/`externalID` inputs
- **THEN** all 11 `cop.*` predicates resolve with lowercase underscore-free 3-part names in `semengine`'s closed 7-datatype set, valid IDs match `<org>.<platform>.situational.cop.contact.<slug>` (`<= 256` B, passing `semtypes.ValidateEntityID`) with raw UIDs in `cop.source.externalid`, and invalid inputs return an error

#### Scenario: ContactSnapshot emits supplied values, preserves measured zero, omits unknown optionals, and keeps PREDICATE_INDEX stable on repeat same-set updates
- **WHEN** `ContactSnapshot.Triples()` and `Validate()` evaluate 2D `[lon, lat]` contacts without altitude or `resultTime`, measured-zero contacts (`altitude = 0`, `course = 0`, `speedMps = 0`, `stale = false`), repeated same-predicate-set updates across all 7 categories, and invalid fields (`NaN`/`±Inf`, bad coordinates, negative speed/TTL, course outside `[0, 360]`, malformed GeoJSON viewshed)
- **THEN** sparse contacts omit unknown `geo.location.altitude`/`cop.source.resulttime` without fabricating zero, measured zero values emit verbatim, repeated observations with the same predicate set leave `PREDICATE_INDEX` revisions unchanged under `IndexingProfileSignal`, and invalid inputs fail `Validate()` cleanly

### Requirement: OGC API - Connected Systems (Parts 1 & 2) edge adapter
`internal/copfeeds` SHALL consume OGC CS API Part 1 (`/systems`, `/deployments`, `/samplingFeatures`) and Part 2 (`/datastreams`, `/observations`, `/systemEvents`) over standard HTTP/JSON and GeoJSON (`application/json`, `application/om+json`) without importing `semconnect` or hosting a CS API server, normalizing `CRS84` `[lon, lat, altEllipsoid]` at the edge, separating `phenomenonTime` vs `resultTime`, and mapping `viewing-frustum`/`viewing-sector` footprints to `cop.sensor.viewshed`.

#### Scenario: OGC CS API Parts 1 and 2 normalize CRS84 coordinates, dual timestamps, and SamplingFeature viewsheds into ENTITY_STATES
- **WHEN** the OGC CS API adapter polls a loopback mock server serving `/systems`, `/deployments`, `/samplingFeatures` (`viewing-frustum`/`viewing-sector` `CRS84` polygons), `/datastreams`, `/observations`, and `/systemEvents` with distinct `phenomenonTime` and `resultTime` values
- **THEN** `internal/copfeeds` converts `CRS84` `[lon, lat, alt]` into `geo.location.{latitude,longitude,altitude}` (omitting altitude on 2D `[lon, lat]`), maps `phenomenonTime` to `cop.source.observedat` and `resultTime` to `cop.source.resulttime`, preserves viewsheds in `cop.sensor.viewshed`, and mints local-authority IDs into `ENTITY_STATES` with zero `authority_foreign` errors or `bbops.telemetry.>` frames

### Requirement: Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
`internal/copfeeds` SHALL provide clean-room ADS-B (`dump1090`/OpenSky), AIS JSON, weather GeoJSON, and local GeoJSON (`os.OpenRoot`) adapters brokered on loopback by default with explicit `allowed_hosts` for remote hosts, blocking unspecified/multicast/link-local IPs and redirects, scrubbing credentials from `cop.source.uri`/logs, enforcing `4 MiB`/`8 MiB` byte caps and `<= 4 Hz` governance, processing every valid contact in an accepted payload, and publishing only to `entity.cop.upsert`.

#### Scenario: ADS-B, AIS, weather, and static GeoJSON adapters normalize multi-source tracks under SSRF, byte-cap, and rate-governor bounds
- **WHEN** `internal/copfeeds` processes valid `dump1090`/OpenSky ADS-B, AIS, weather, and local GeoJSON packs (including `> 512` small valid features within the `8 MiB` cap) alongside unlisted remote URLs, link-local IPs, HTTP redirects, `> 4 MiB` HTTP bodies, symlink files, `< 250 ms` rates, embedded credentials, and fuzzed JSON
- **THEN** every valid contact in accepted payloads publishes to `entity.cop.upsert` at `<= 4 Hz` with canonical `cop.contact.category` and scrubbed `cop.source.uri` (zero `bbops.telemetry.>` or actuation traffic), while disallowed hosts, redirects, symlinks, oversized payloads, and malformed inputs fail closed without panicking or leaking credentials

### Requirement: Server-side feed credential brokering, measurement-honest adapter hardening, and documented representative fixtures
`internal/copfeeds` and `docs/COP_FEEDS.md` SHALL broker env-var headers (`header_env`) with `SecretStrings()` redaction, omit unknown `"ground"` ADS-B altitude, AIS unavailable sentinels (`cog >= 360`, `heading == 511`, `sog >= 102.3`), and weather `wind_direction` course mapping, parse `properties.viewshed` on static `Point` features, and document schemas, provenance, bounds, and `internal/copfeeds/testdata/` fixtures.

#### Scenario: Credential brokering, hardened ADS-B/AIS/weather/static viewshed parsers, and representative fixtures uphold honesty and redaction bounds
- **WHEN** `internal/copfeeds` resolves `header_env` and `SecretStrings()`, parses all `internal/copfeeds/testdata/` fixtures (`adsb-dump1090` `"ground"`, `adsb-opensky`, `ais-json` sentinels, `weather-geojson` `wind_direction`, `static-geojson` geofence/infrastructure and `Point` `camera-sensor` `properties.viewshed`, CS API bundles), and runs fuzz/property inputs
- **THEN** resolved env-var headers authenticate requests with zero secret leaks in `cop.source.uri`, SKG snapshots, errors, or logs, unknown ground altitude, AIS sentinels, and `wind_direction` are omitted, `Point` viewsheds emit `cop.sensor.viewshed`, and every fixture and fuzz input yields valid `ContactSnapshot` records
