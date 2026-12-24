## ADDED Requirements

### Requirement: Optional per-vehicle WHEP stream configuration, offline URL and origin validation, and same-origin metadata route
`cmd/bbops` and `internal/host` SHALL validate optional `-video-config <path>` through one shared offline path in `-validate` and `host.Start` (regular JSON `<= 1 MiB`, internal parsed config, stream IDs derived from unique `#114` vehicle targets, credential/query/fragment-free `http`/`https` `whep_url`, unsafe-IP blocks, `allowed_origins` for non-loopback signaling origins, zero KV writes) and serve readiness-gated (`503`), Host/Origin-guarded (`403`) `GET /video/streams` metadata.

#### Scenario: Shared offline validate and startup path enforces unique vehicle targets, credential-free URLs, and signaling origin allowlisting
- **WHEN** `bbops -validate` and `host.Start` evaluate omitted `-video-config`, empty `-video-config ""`, symlink/oversized/unknown-field files, invalid or duplicate `vehicle_id` targets, `whep_url` values with `user:secret@`, `?token=secret`, `#frag`, non-`http(s)` schemes, or unsafe IPs, an unallowlisted non-loopback signaling origin, versus valid loopback and allowlisted `<vkey>` and bare-`<sysid>` entries
- **THEN** omitted `-video-config` succeeds with zero configured streams, and every malformed, credential-bearing, unsafe-IP, duplicate-target, or unallowlisted non-loopback entry fails closed offline before binding any listener without leaking raw URL credentials in diagnostics
- **AND** valid files derive deterministic stream IDs directly from each unique canonical `vehicle_key` without extra user slugs or programmatic inputs, trusting configured peers for SDP/ICE destinations while persisting zero video entries in `ConfigManager` KV

#### Scenario: Readiness-gated and same-origin-guarded video streams endpoint exposes read-only metadata with zero media relay
- **WHEN** `bbops` boots with and without `-video-config` and clients issue pre-ready, non-`GET`/`HEAD`, cross-origin or unallowlisted-`Host` (`evil.example`), and valid same-origin `GET` and `HEAD /video/streams` (plus unknown `/video/unknown`) requests
- **THEN** pre-ready requests return `503 Service Unavailable`, disallowed `Host` or `Origin` requests return `403 Forbidden`, non-`GET`/`HEAD` requests return `405 Method Not Allowed` (`Allow: GET, HEAD`), and unknown `/video/*` subpaths return `404` without SPA fallback
- **AND** post-ready `GET /video/streams` returns `200 OK` (`Cache-Control: no-store`) with `{"streams":[]}` when unconfigured or deterministic OGC CS API-aligned `whep` descriptors derived from canonical `vehicle_key` and `sysid` with zero Go media relay
