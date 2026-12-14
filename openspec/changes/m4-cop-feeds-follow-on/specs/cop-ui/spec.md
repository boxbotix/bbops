## ADDED Requirements

### Requirement: Allowlist dead reckoning with bounded prediction horizons, default responder non-extrapolation, and per-layer COP contact controls
`skg.svelte.ts`, `viewport.svelte.ts`, `view-model.ts`, `TacticalCanvas.svelte`, and `AuthorityBanner.svelte` SHALL allowlist dead reckoning (`air-traffic` `30 s`, `maritime-ais` `60 s`, non-responder/non-`tak:*` `csapi-system` `30 s`, capped at `min(ttlSec, maxHorizonSec)`), block `"responder"`, static, and untyped extrapolation, expose source, freshness, and prediction state, and toggle `COP_CONTACT_LAYERS` (`#copcats=...`, empty default hash).

#### Scenario: Moving contacts freeze at bounded prediction horizons, responders never extrapolate, and per-layer COP toggles filter map contacts cleanly
- **WHEN** `skg.svelte.ts` and `AuthorityBanner.svelte` evaluate long-TTL (`300 s`) `air-traffic` and `maritime-ais` tracks across skew, horizon, and expiry alongside TAK and non-TAK `"responder"`, static, and untyped contacts, while toggling `COP_CONTACT_LAYERS` (`air`, `maritime`, `weather`, `static`, `viewsheds`) and round-tripping `#copcats=...`
- **THEN** `air-traffic` freezes at `30 s` and `maritime-ais` at `60 s` (staying `"live"` with `frozen` prediction until TTL, then `"stale"`), responders, static, and untyped contacts never extrapolate, `AuthorityBanner` shows source, freshness, and prediction without authority badges, and `COP_CONTACT_LAYERS` filter contacts cleanly with empty default hash
