## ADDED Requirements

### Requirement: Server-side feed credential brokering, measurement-honest adapter hardening, and documented representative fixtures
`internal/copfeeds` and `docs/COP_FEEDS.md` SHALL broker env-var headers (`header_env`) with `SecretStrings()` redaction, omit unknown `"ground"` ADS-B altitude, AIS unavailable sentinels (`cog >= 360`, `heading == 511`, `sog >= 102.3`), and weather `wind_direction` course mapping, parse `properties.viewshed` on static `Point` features, and document schemas, provenance, bounds, and `internal/copfeeds/testdata/` fixtures.

#### Scenario: Credential brokering, hardened ADS-B/AIS/weather/static viewshed parsers, and representative fixtures uphold honesty and redaction bounds
- **WHEN** `internal/copfeeds` resolves `header_env` and `SecretStrings()`, parses all `internal/copfeeds/testdata/` fixtures (`adsb-dump1090` `"ground"`, `adsb-opensky`, `ais-json` sentinels, `weather-geojson` `wind_direction`, `static-geojson` geofence/infrastructure and `Point` `camera-sensor` `properties.viewshed`, CS API bundles), and runs fuzz/property inputs
- **THEN** resolved env-var headers authenticate requests with zero secret leaks in `cop.source.uri`, SKG snapshots, errors, or logs, unknown ground altitude, AIS sentinels, and `wind_direction` are omitted, `Point` viewsheds emit `cop.sensor.viewshed`, and every fixture and fuzz input yields valid `ContactSnapshot` records
