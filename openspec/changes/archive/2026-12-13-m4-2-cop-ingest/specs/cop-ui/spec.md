## ADDED Requirements

### Requirement: Canonical cop.* contact reconciliation, TTL-bounded rAF dead-reckoning, viewshed rendering, and honest staleness UX
`skg.svelte.ts`, `view-model.ts`, `TacticalCanvas.svelte`, and `AuthorityBanner.svelte` SHALL parse all 11 `cop.*` predicates onto `ExternalContactEntityState` (excluding them from `commandableVehicles`), evaluate staleness strictly from `observedAt` (`phenomenonTime`) vs `ttlSec`/`stale`/`expiresAt`, dead-reckon fresh moving contacts in `rAF` up to `ttlSec` (never static or `tak:*` contacts), and render viewsheds and faded `STALE` badges in non-safety hues with zero actuation controls.

#### Scenario: Moving external contact smoothly dead-reckons within TTL, freezes with stale symbology past TTL, and preserves phenomenonTime vs resultTime
- **WHEN** `ENTITY_STATES` delivers a moving `air-traffic` or `maritime-ais` contact (`observedAt`, later `resultTime`, `ttlSec = 10`, `course = 90`, `speedMps = 20`, and `viewshed` polygon) alongside a static `geofence` and a `tak:lab` responder across `now < observedAt`, `[0, 10 s]`, and `now > observedAt + 10 s`
- **THEN** the moving contact clamps future-skewed `dt` to `0`, advances eastward by `speedMps * dt` inside `[0, 10 s]`, freezes at the `10 s` position with faded styling and a `STALE` badge past TTL despite recent `resultTime`, static and `tak:lab` contacts never extrapolate, viewsheds use non-safety hues, and `getCommandableVehicle` returns `null`
