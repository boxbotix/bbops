## ADDED Requirements

### Requirement: Non-extrapolated TAK responder rendering, provenance badges, and clock-skew freshness indicators
`ui/src/lib/stores/skg.svelte.ts` and COP views SHALL reconcile `bbops-cop` contacts (`<org>.<platform>.situational.cop.contact.<slug>`, `cop.provenance.network = "tak:<server-slug>"`) from `ENTITY_STATES` at last-known WGS-84 coordinates without dead reckoning, show `tak:<server-slug>` provenance, callsign, `cop.contact.type` (`responder`/`marker`), timestamps, uncertainty, and `live`/`stale`/`degraded` status, prune on `delete`, and exclude TAK contacts from `commandableVehicles`.

#### Scenario: TAK responder and marker contacts render last-known positions with provenance/freshness badges and prune on eviction without entering vehicle selectors
- **WHEN** `ENTITY_STATES` delivers `put` frames for a `tak:lab` contact (`<org>.<platform>.situational.cop.contact.<slug>`, `cop.contact.type = "responder"`, `cop.time.expires` transitioning past `now`, and another contact marked `cop.feed.status = "degraded"` under sender clock skew) followed by a `delete` frame on contact expiry/eviction
- **THEN** `skgStore.externalContacts` exposes both contacts at their exact last-known coordinates with zero dead-reckoning drift, surfaces `tak:lab` provenance, `contactType`, and stale/degraded freshness badges, removes the evicted contact upon `delete`, and returns `null` from `getCommandableVehicle` with zero actuation controls shown
