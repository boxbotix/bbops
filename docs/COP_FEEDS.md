<!-- SPDX-License-Identifier: MIT
Copyright (c) 2026 boxbotix -->

# COP External Feeds (`-cop-feeds`)

`bbops` ingests external situational-awareness feeds strictly inside the Go host (`internal/copfeeds`) onto JetStream `entity.cop.upsert` (`cop.contact.v1`, `IndexingProfileSignal`). The `20 Hz` core-NATS lane (`bbops.telemetry.>`) and `/control/*` actuation paths remain strictly reserved for `0xB1` UXS vehicles, and external contacts never perform automatic cross-source identity fusion.

External feeds are **disabled by default** on zero-flag offline boot. Enable them with `-cop-feeds <path>` (validated offline under `bbops -validate` and before binding listeners). Offline, unreachable, malformed, or oversized optional feeds degrade only their own `FeedStatuses()` entry and never impair `0xB1` GCS telemetry or mTLS TAK receive/sharing.

## Security, Provenance, and Governance Bounds

| Boundary | Enforcement |
| :--- | :--- |
| **Endpoint allowlist (SSRF)** | Loopback (`127.0.0.1`, `::1`, `localhost`) allowed by default; remote hosts require an explicit `allowed_hosts` entry. Unspecified, multicast, and link-local IPs (`169.254.0.0/16`, `fe80::/10`, `0.0.0.0`, `::`) are unconditionally blocked even if allowlisted. HTTP proxies are disabled (`Proxy: nil`) and HTTP redirects (`3xx`) are refused (`http.ErrUseLastResponse`). |
| **Server-side credential brokering** | Use `header_env` (`{"Authorization": "ENV_VAR_NAME"}`) so secrets stay in host process environment variables rather than JSON files. Literal `headers` remains supported for loopback test fixtures. All `header_env` values, `headers` values, URL credentials, and URL query values are registered via `copfeeds.Config.SecretStrings()` in the host redacting logger and never stored in `ConfigManager` KV or emitted in `cop.source.uri`. |
| **Provenance scrubbing** | `cop.source.uri` stores strictly the public origin (`scheme://host[:port]` or `file://<basename>`), discarding userinfo, opaque path tokens, query parameters, and fragments. Transport errors discard `*url.Error.URL`. |
| **Rate & size caps** | `poll_interval >= 250ms` (`<= 4 Hz` per-feed floor). HTTP response bodies capped at `4 MiB` (`max_body_bytes` may tighten, never exceed). Local static files opened atomically via `os.OpenRoot` + `O_NOFOLLOW` (symlinks/directories refused) and capped at `8 MiB`. Config files capped at `1 MiB` with `DisallowUnknownFields()`. |
| **Local-authority SKG identity** | Every contact mints `<org>.<platform>.situational.cop.contact.<provider>-<16hex>` (`<= 256 B`), preserving the raw upstream ID in `cop.source.externalid` with zero `authority_foreign` rejections. |
| **Honest presence** | Genuine measured zeros (`altitude == 0`, `course == 0`, `speed_mps == 0`, `stale == false`) emit verbatim; unknown/unavailable optional values are omitted rather than fabricated. |

## Enabled Adapters, Schemas, and Representative Fixtures

All fixtures below live in `internal/copfeeds/testdata/` and are continuously verified by `internal/copfeeds/copfeeds_test.go`.

### 1. Local ADS-B (`adsb-dump1090`)
- **Category:** `air-traffic` | **Default poll:** `2s` | **Default TTL:** `30s`
- **Schema:** Standard `dump1090` / `readsb` `aircraft.json` (`now` Unix seconds, `aircraft[]` entries with `hex`, `flight`, `lat`, `lon`, `alt_geom` ft, `alt_baro` ft or `"ground"`, `gs` knots, `track` degrees, `seen_pos` / `seen` age seconds).
- **Local Beast receivers:** Run a standard local Mode-S Beast receiver (`readsb` or `dump1090` on loopback) and point `adsb-dump1090` at its `http://127.0.0.1:<port>/data/aircraft.json` endpoint; `bbops` keeps raw binary Beast/CPR framing outside the host process.
- **Normalization & honesty:** Converts feet to meters (`* 0.3048`, preferring `alt_geom` over `alt_baro`) and knots to m/s (`* 0.514444`). `alt_baro: "ground"` omits `geo.location.altitude` rather than fabricating `0 m` MSL. `cop.source.observedat = now - seen_pos` (falling back to `seen`), `cop.source.resulttime = now`.
- **Fixture:** `internal/copfeeds/testdata/adsb-dump1090.json`

### 2. Optional OpenSky ADS-B Fallback (`adsb-opensky`)
- **Category:** `air-traffic` | **Default poll:** `2s` | **Default TTL:** `30s`
- **Schema:** OpenSky Network `/api/states/all` JSON (`time` Unix seconds, `states[][]` rows: `[0]` ICAO24 hex, `[1]` callsign, `[3]` `time_position`, `[4]` `last_contact`, `[5]` lon, `[6]` lat, `[7]` baro alt m, `[9]` velocity m/s, `[10]` true track deg, `[13]` geo alt m).
- **Normalization & honesty:** Prefers geometric altitude (`[13]`) over barometric (`[7]`); omits altitude when both are `null`. Remote host `opensky-network.org` must be listed in `allowed_hosts` with credentials supplied via `header_env`.
- **Fixture:** `internal/copfeeds/testdata/adsb-opensky.json`

### 3. Maritime AIS JSON (`ais-json`)
- **Category:** `maritime-ais` | **Default poll:** `2s` | **Default TTL:** `30s`
- **Schema:** JSON array, `{"vessels":[...]}`, `{"items":[...]}`, or GeoJSON `FeatureCollection` (`CRS84` `[lon, lat]`) with `mmsi` (or `id`), `name`/`vessel_name`/`shipname`, coordinates, `cog`/`course`/`course_deg`/`heading`, `speed_mps`/`sog`/`speed_kn`, `observed_at`/`timestamp`, `result_time`, `ttl_sec`, `stale`.
- **Normalization & honesty:** Enforces ITU-R M.1371 unavailable sentinels: `cog >= 360.0`, `heading == 511` (outside `[0, 360)`), and `sog >= 102.3` kn are omitted as unknown rather than wrapped or accepted. Measured zero (`cog = 0`, `sog = 0`) is preserved.
- **Fixture:** `internal/copfeeds/testdata/ais-vessels.json`

### 4. Weather & Wind Advisories (`weather-geojson`)
- **Category:** `weather-cell` | **Default poll:** `30s` | **Default TTL:** `300s` (or `expires - observed_at` when supplied)
- **Schema:** GeoJSON `FeatureCollection`, `Feature`, or `{"items":[...]}` in `CRS84` (`[lon, lat]`) with `id`/`event_id`, `headline`/`event`/`title`/`name`, `observed_at`/`onset`/`effective`, `result_time`/`sent`, `expires`, `ttl_sec`, `stale`, optional storm-cell `course`, and `speed_mps`/`wind_speed_mps`.
- **Normalization & honesty:** Area/line polygons emit both centroid anchor and `cop.sensor.viewshed`. Meteorological `wind_direction` ("blowing from") is never mapped directly into travel `cop.kinematics.course`; only explicit storm-cell travel `course` sets `cop.kinematics.course`.
- **Fixture:** `internal/copfeeds/testdata/weather-advisories.geojson`

### 5. Static Geofence, Infrastructure & Camera Viewshed Packs (`static-geojson`)
- **Categories:** `geofence` (default), `infrastructure`, `camera-sensor` (per-feature `properties.category` overrides feed `category`) | **Default poll:** `60s` | **Default TTL:** omitted (static)
- **Schema:** Local regular GeoJSON file (`file_path`, non-symlink, `<= 8 MiB`, `headers`/`header_env` disallowed) in `CRS84`. Feature IDs resolve from `feature.id`, `properties.id`, `properties.uid`, falling back to `feature-<index>`.
- **Viewsheds:** Area/line feature geometries populate `cop.sensor.viewshed` automatically. `Point` features (such as `camera-sensor` masts) may attach a validated GeoJSON Polygon/MultiPolygon/LineString/MultiLineString in `properties.viewshed`, emitted on `cop.sensor.viewshed`.
- **Fixtures:** `internal/copfeeds/testdata/static-geofence-infra.geojson`, `internal/copfeeds/testdata/static-camera-viewshed.geojson`

### 6. OGC API – Connected Systems Parts 1 & 2 (`csapi`)
- **Categories:** `csapi-system` (default) or `camera-sensor` / explicit `properties.category` | **Default poll:** `2s` | **Default TTL:** `30s`
- **Schema:** Standard OGC CS API Part 1 (`/systems`, `/deployments`, `/samplingFeatures`) and Part 2 (`/datastreams`, `/observations`, `/systemEvents`) over HTTP/JSON and GeoJSON (`CRS84`), preserving `phenomenonTime` vs `resultTime` and `viewing-frustum` / `viewing-sector` viewsheds.
- **Fixtures:** `internal/copfeeds/testdata/csapi-{systems.geojson,sampling-features.geojson,datastreams.json,observations.json}`

### Example Configuration
See `internal/copfeeds/testdata/example-cop-feeds.json`.

## UI Dead-Reckoning & Freshness Bounds (`ui/src/lib/stores/skg.svelte.ts`)

Client animation (`deadReckonExternalContact`) uses an **explicit moving-contact allowlist** with per-category bounded prediction horizons (`dtSec = min(rawDtSec, min(ttlSec, maxHorizonSec))`):

| Contact Type / Category | Dead Reckoning | Max Prediction Horizon | Notes |
| :--- | :--- | :--- | :--- |
| `air-traffic` | Allowed (valid `course`, `speedMps > 0`, `ttlSec > 0`, fresh) | `30 s` | Position held at `min(ttlSec, 30 s)`; stays `"live"` until `ttlSec`, then `"stale"`. |
| `maritime-ais` | Allowed (valid `course`, `speedMps > 0`, `ttlSec > 0`, fresh) | `60 s` | Position held at `min(ttlSec, 60 s)`; stays `"live"` until `ttlSec`, then `"stale"`. |
| `csapi-system` | Allowed **only** when not `"responder"`, `"marker"`, or `tak:*` | `30 s` | Position held at `min(ttlSec, 30 s)`. |
| `contactType == "responder"` (TAK or non-TAK) | **Disabled by default** | `0 s` | Always renders raw last-known coordinates. |
| `geofence`, `infrastructure`, `camera-sensor`, `weather-cell`, `marker`, or untyped (`category == null`) | **Disabled** | `0 s` | Never extrapolates. |

Future-skewed timestamps (`now < observedAt`) clamp `dtSec` to `0`, `AuthorityBanner.svelte` always displays source and freshness without UXS vehicle authority or actuation affordances, and external contacts never enter `commandableVehicles`.
