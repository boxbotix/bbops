## ADDED Requirements

### Requirement: Non-extrapolated TAK responder rendering, provenance badges, and clock-skew freshness indicators
`ui/src/lib/stores/skg.svelte.ts` and COP views SHALL reconcile `bbops-cop` contacts (`<org>.<platform>.situational.cop.contact.<slug>`, `cop.provenance.network = "tak:<server-slug>"`) at last-known WGS-84 coordinates without dead reckoning, show `tak:<server-slug>` provenance, callsign, `cop.contact.type`, timestamps, uncertainty, and `live` (`now < expiresAt`) vs `stale` (`now >= expiresAt`) or `degraded` status, prune on `delete`, and exclude TAK contacts from `commandableVehicles`.

#### Scenario: TAK responder and marker contacts render last-known positions, enforce expiry boundaries, and prune on eviction without entering vehicle selectors
- **WHEN** `ENTITY_STATES` delivers `put` frames for `tak:lab` contacts (`<org>.<platform>.situational.cop.contact.<slug>`) covering `now < expiresAt`, `now == expiresAt`, `now > expiresAt` (including a clock-corrected update arriving already past `expiresAt`), and future-skewed `cop.feed.status = "degraded"`, followed by a `delete` frame from `projection.MutationClient.Delete` eviction
- **THEN** `skgStore.externalContacts` exposes each contact at its exact last-known coordinates with zero dead-reckoning drift, displays `"live"` only while `now < expiresAt` (`"stale"` at and after `expiresAt`, `"degraded"` while future-skewed before clamped expiry), removes the evicted contact on `delete`, and returns `null` from `getCommandableVehicle` with zero actuation controls shown
