# Add M4 follow-on COP feeds hardening, credential brokering, bounded prediction, and layer controls

## Decisions you are making by approving

Approving accepts the recommended option of each decision unless you name another.

- When external situational feeds require authentication headers, let operators reference host environment variables instead of storing credentials in configuration files, and automatically redact every configured feed secret from ground-station logs while keeping existing local header configs working, rather than breaking existing local configurations or leaving feed secrets unredacted in logs.
- When ingesting local aircraft, vessel, weather, and static sensor feeds, keep local aircraft reception on standard local JSON endpoints while documenting how raw receivers feed into it, omit unknown altitudes for aircraft on the ground, ignore standard maritime unavailable motion markers, avoid treating wind origin direction as storm travel bearing, and accept sensor footprint shapes attached to point cameras in static map packs, rather than adding a raw binary aircraft radio decoder inside the ground station or keeping known measurement distortions.
- When animating moving external contacts on the tactical map, extrapolate only explicitly supported moving aircraft, vessel, and non-responder connected-system tracks within bounded per-type time caps, never extrapolate responders or untyped contacts by default, and display active or frozen prediction status alongside source and freshness in the contact banner, rather than keeping an open-ended denylist or drifting long-lived tracks without a cap.
- When operators view multiple situational feeds on the tactical map, provide independent toggle controls for aircraft, maritime vessels, weather advisories, static zones, and sensor footprints that save into shareable links only when changed from all-visible defaults, rather than forcing an all-or-nothing toggle across every external contact.

Track: design (extends `openspec/specs/cop-ingest/spec.md`, `openspec/specs/host-runtime/spec.md`, and `openspec/specs/cop-ui/spec.md`, updates host log secret redaction in `internal/host/runtime.go`, and hardens COP feed adapters and UI dead-reckoning/layer controls).
Issue: #23
Author: gemini (gemini-4-neon, high)
Approved-by:

## Why

Issue `#17` established the `cop.*` vocabulary pack (`internal/copvocab`), OGC CS API client, and initial ADS-B/AIS/weather/static adapters (`internal/copfeeds`). Issue `#23` completes the M4 follow-on non-TAK COP feed layers after TAK receive (`#21`) and sharing (`#22`): adding server-side environment-variable credential brokering and host log redaction, hardening ADS-B/AIS/weather/static viewshed semantics, tightening UI dead reckoning to an explicit moving-contact allowlist with bounded prediction horizons and responder non-extrapolation, adding per-layer COP contact controls, documenting schemas/provenance/bounds with representative fixtures, and proving offline/failing optional feeds never impair GCS or TAK.

## What changes

- Extend `internal/copfeeds` and `internal/host` with server-side `header_env` credential brokering and `SecretStrings()` log redaction; harden `adsb-dump1090` (omit unknown `"ground"` altitude), `ais-json` (omit ITU-R M.1371 unavailable COG/heading/SOG sentinels), `weather-geojson` (do not map wind-from `wind_direction` to travel `course`), and `static-geojson` (`properties.viewshed` on `Point` camera sensors); add `docs/COP_FEEDS.md` and representative fixtures under `internal/copfeeds/testdata/` verified by Go unit/fuzz/property tests and a combined failing-feeds + live-GCS + live-TAK host integration test.
- Extend `ui/src/lib/` (`skg.svelte.ts`, `viewport.svelte.ts`, `view-model.ts`, `TacticalCanvas.svelte`, `AuthorityBanner.svelte`) with an allowlist-based dead-reckoning gate and per-category bounded prediction horizons (`air-traffic` `30 s`, `maritime-ais` `60 s`, non-responder `csapi-system` `30 s`), default non-extrapolation for all responders, exposed prediction/freshness/source banner state, per-layer COP contact filters (`#copcats=...`, empty default hash), and spec-derived independent-oracle freshness/prediction boundary tests.

## Capabilities and impact

Extends `openspec/specs/cop-ingest/spec.md`, `openspec/specs/host-runtime/spec.md`, and `openspec/specs/cop-ui/spec.md`. Zero new Go or npm dependencies, zero gate files modified, zero vehicle actuation or cross-source identity fusion, and full `PROVENANCE.md` clean-room compliance.
