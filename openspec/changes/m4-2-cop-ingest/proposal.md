# Add OGC API - Connected Systems and multi-source COP edge ingest into ENTITY_STATES

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When external tracking feeds enter the ground station, store every external contact under one stable local identity scheme shared with the approved tactical interop profile, recording required contact attributes plus only supplied optional measurements (preserving genuine zero values while omitting unknown fields) so updates never trigger foreign-authority rejections, fabricate missing elevations or timestamps, orphan records on reclassification, or rewrite search indexes across repeated updates with the same attribute set, rather than encoding mutable categories into identifiers or fabricating placeholder values for unknown fields.
- When connecting to external connected-systems servers, aircraft, vessel, weather, or static zone feeds, poll and normalize them strictly inside the ground-station host using standard web protocols on local loopback addresses by default (requiring explicit host allowlisting for remote servers, capping payload sizes and update rates while processing every valid contact in an accepted payload, and keeping credentials off the browser), rather than importing an incompatible upstream server library, fetching feeds directly from the browser, or imposing an extra contact-count cutoff.
- When starting the ground station, enable external contact feeds only through an optional host configuration file checked before startup while leaving the default offline boot completely quiet with zero outbound polling, rather than adding a mandatory component to the persisted flow configuration.
- When displaying slow-updating external tracks on the tactical map, smoothly move live kinematic contacts between updates in the animation loop up to their time-to-live limit, freeze motion with faded styling and a stale badge once observation time expires, render sensor footprints in neutral colors, and never extrapolate static zones or tactical responder tracks, rather than extrapolating past expiry or running periodic reactive page updates.
- When normalizing OGC Connected Systems feeds, take a contact's observation time, result time, position, and kinematics together from the single newest timed observation that carries a valid position (on equal times taking the later item in the response, ignoring resource validity windows, non-position observations, and non-position event timestamps for freshness while still honoring explicit stale flags from the latest stale-bearing system event), rather than merging separate datastreams under one shared observation timestamp or letting future validity periods or non-position telemetry overwrite a position fix.
- When ingesting static GeoJSON packs whose features omit explicit identifiers, derive local contact identities from explicit feature or property identifiers first and fall back to positional feature indices (keeping display names strictly for titles so two id-less zones sharing a display name never overwrite each other), rather than hashing geometry coordinates and metadata.

Track: design (adds `openspec/specs/cop-ingest/spec.md`, extends `openspec/specs/host-runtime/spec.md` and `openspec/specs/cop-ui/spec.md`, and touches `cmd/bbops` boot flags and `internal/host` runtime lifecycle).
Issue: #17
Author: gemini (gemini-4-neon, high)
Approved-by:
Judged-by: claude (claude-opus-5-5, high) sha256:ac9fa3c16336

## Why

`M4.1` (`#16`) delivered the offline MapLibre globe and OGC tile/feature viewport, while `M1`–`M3` established `0xB1` ownship UXS tracking and lease-bound actuation. Coalition and HADR missions now need multi-source situational awareness—ingesting OGC API – Connected Systems (`23-001` Part 1 & `23-002` Part 2) servers (including `C360Studio/semconnect` and DoW/NATO brokers), local ADS-B, AIS, weather advisories, and static GeoJSON geofence/infrastructure packs into `ENTITY_STATES`—while keeping the `20 Hz` core-NATS lane and `/control/*` actuation strictly reserved for `0xB1` UXS vehicles.

## What changes

- Add `internal/copvocab` (`bbops-cop` vocabulary pack, 11 `cop.*` predicates, local-authority 6-part ID minting, and `cop.contact.v1` `ContactSnapshot` with `IndexingProfileSignal` that emits required predicates plus supplied optional values, preserves measured zero, and omits unknown optional values).
- Add `internal/copfeeds` clean-room edge adapters (OGC CS API Parts 1 & 2 HTTP/JSON + GeoJSON `CRS84` normalization and `SamplingFeature` viewsheds, ADS-B `dump1090`/OpenSky, AIS vessels, weather cells, static GeoJSON packs) with loopback-default SSRF allowlists, byte caps, `<= 4 Hz` rate governors (processing every valid contact in an accepted payload), and JetStream `entity.cop.upsert` batch publishing, wired via optional `-cop-feeds` in `cmd/bbops` and `internal/host`.
- Extend `ui/src/lib/stores/skg.svelte.ts`, `TacticalCanvas.svelte`, `view-model.ts`, and `AuthorityBanner.svelte` to parse `cop.*` predicates (distinguishing `phenomenonTime` from `resultTime`), smoothly dead-reckon live moving contacts in `rAF` bounded by TTL, render `cop.sensor.viewshed` footprints, and show honest staleness badges/faded symbology while keeping external contacts strictly isolated from vehicle actuation.

## Capabilities and impact

Adds `openspec/specs/cop-ingest/spec.md` and extends `host-runtime` (`-cop-feeds` offline validation, zero-flag boot check, and lifecycle) and `cop-ui` (`cop.*` parsing, TTL-bounded `rAF` dead-reckoning, viewshed rendering, and staleness UX). Preserves `PROVENANCE.md` clean-room rules (zero `semconnect` Go imports, zero GPLv3/semlink/semops), `20 Hz` Lane 1 UXS isolation, and `#20` TAK responder compatibility.
