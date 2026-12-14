## ADDED Requirements

### Requirement: Allowlist dead reckoning with bounded prediction horizons and default responder non-extrapolation
`skg.svelte.ts` and `AuthorityBanner.svelte` SHALL allowlist dead reckoning (`air-traffic` `30 s`, `maritime-ais` `60 s`, non-responder/non-`tak:*` `csapi-system` `30 s`, capped at `min(ttlSec, maxHorizonSec)`), block `"responder"`, static, and untyped extrapolation, and expose source and freshness without vehicle authority badges.

#### Scenario: Moving contacts stop extrapolating at bounded prediction horizons and responders never extrapolate
- **WHEN** `skg.svelte.ts` and `AuthorityBanner.svelte` evaluate long-TTL (`300 s`) `air-traffic` and `maritime-ais` tracks across skew, horizon, and expiry alongside TAK and non-TAK `"responder"`, static, and untyped contacts
- **THEN** `air-traffic` stops extrapolating at `30 s` and `maritime-ais` at `60 s` (position held, freshness `"live"` until TTL, then `"stale"`), responders, static, and untyped contacts never extrapolate, and `AuthorityBanner` shows source and freshness without authority badges
