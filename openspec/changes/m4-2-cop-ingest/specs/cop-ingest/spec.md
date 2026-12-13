## ADDED Requirements

### Requirement: COP consumer vocabulary pack, local-authority ID minting, and constant-predicate ContactSnapshot
`internal/copvocab` SHALL register `bbops-cop` (`cop.contact`, `EntityDomainDelegation{Producer: "bbops", Domain: "cop", Type: "contact"}`) with all 11 lowercase 3-part `cop.*` predicates (`cop.contact.category`, `cop.source.{observedat,resulttime,ttlsec,stale,provider,externalid,uri}`, `cop.kinematics.{course,speedmps}`, `cop.sensor.viewshed`), mint local `<org>.<platform>.situational.cop.contact.<slug>` IDs (`<= 256` B), and emit constant 15-predicate `cop.contact.v1` snapshots.

#### Scenario: Registered COP predicates obey 3-part lowercase grammar and local-authority IDs prevent authority_foreign writes
- **WHEN** `copvocab` registers `bbops-cop` and mints local-authority IDs from arbitrary foreign UIDs (dotted URNs, UUIDs, slashes, Unicode, overlong strings) alongside invalid `org`/`platform`/`provider`/`externalID` inputs
- **THEN** all 11 `cop.*` predicates resolve with lowercase underscore-free 3-part names in `semengine`'s closed 7-datatype set, valid IDs match `<org>.<platform>.situational.cop.contact.<slug>` (`<= 256` B, passing `semtypes.ValidateEntityID`) with raw UIDs in `cop.source.externalid`, and invalid inputs return an error

#### Scenario: ContactSnapshot emits a constant 15-predicate set with signal indexing profile and rejects invalid fields
- **WHEN** `ContactSnapshot.Triples()` and `Validate()` evaluate sparse and full contacts across all 7 categories (`csapi-system`, `air-traffic`, `maritime-ais`, `weather-cell`, `geofence`, `camera-sensor`, `infrastructure`) and invalid inputs (`NaN`/`±Inf`, bad coordinates, negative speed/TTL, course outside `[0, 360]`, malformed GeoJSON viewshed)
- **THEN** valid sparse and populated snapshots emit the exact same 15 producer predicates in deterministic order with `IndexingProfileSignal` (zero steady-state `PREDICATE_INDEX` rewrites), and invalid inputs fail `Validate()` cleanly

### Requirement: OGC API - Connected Systems (Parts 1 & 2) edge adapter
`internal/copfeeds` SHALL consume OGC CS API Part 1 (`/systems`, `/deployments`, `/samplingFeatures`) and Part 2 (`/datastreams`, `/observations`, `/systemEvents`) over standard HTTP/JSON and GeoJSON (`application/json`, `application/om+json`) without importing `semconnect` or hosting a CS API server, normalizing `CRS84` `[lon, lat, altEllipsoid]` at the edge, separating `phenomenonTime` vs `resultTime`, and mapping `viewing-frustum`/`viewing-sector` footprints to `cop.sensor.viewshed`.

#### Scenario: OGC CS API Parts 1 and 2 normalize CRS84 coordinates, dual timestamps, and SamplingFeature viewsheds into ENTITY_STATES
- **WHEN** the OGC CS API adapter polls a loopback mock server serving `/systems`, `/deployments`, `/samplingFeatures` (`viewing-frustum`/`viewing-sector` `CRS84` polygons), `/datastreams`, `/observations`, and `/systemEvents` with distinct `phenomenonTime` and `resultTime` values
- **THEN** `internal/copfeeds` converts `CRS84` `[lon, lat, alt]` into `geo.location.{latitude,longitude,altitude}`, maps `phenomenonTime` to `cop.source.observedat` and `resultTime` to `cop.source.resulttime`, preserves viewsheds in `cop.sensor.viewshed`, and mints local-authority IDs into `ENTITY_STATES` with zero `authority_foreign` errors or `bbops.telemetry.>` frames

### Requirement: Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
`internal/copfeeds` SHALL provide clean-room ADS-B (`dump1090`/OpenSky), AIS JSON, weather GeoJSON, and local GeoJSON (`os.OpenRoot`) adapters brokered on loopback by default with explicit `allowed_hosts` for remote hosts, blocking unspecified/multicast/link-local IPs and redirects, scrubbing credentials from `cop.source.uri`/logs, and enforcing `4 MiB`/`8 MiB` byte caps, `<= 4 Hz` governance, `512`-contact bounds, and `entity.cop.upsert`-only publishing.

#### Scenario: ADS-B, AIS, weather, and static GeoJSON adapters normalize multi-source tracks under SSRF, byte-cap, and rate-governor bounds
- **WHEN** `internal/copfeeds` processes valid `dump1090`/OpenSky ADS-B, AIS, weather, and local GeoJSON packs alongside unlisted remote URLs, link-local IPs, HTTP redirects, `> 4 MiB` bodies, symlink files, `< 250 ms` rates, embedded credentials, and fuzzed JSON
- **THEN** valid contacts publish to `entity.cop.upsert` at `<= 4 Hz` with canonical `cop.contact.category` and scrubbed `cop.source.uri` (zero `bbops.telemetry.>` or actuation traffic), while disallowed hosts, redirects, symlinks, oversized payloads, and malformed inputs fail closed without panicking or leaking credentials
