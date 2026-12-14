## Context

- **COP feed config, credential scrubbing, and polling (`internal/copfeeds/config.go:27-70,121-238,338-356`, `internal/copfeeds/http_client.go:25-158`, `internal/copfeeds/service.go:46-55,156-217,304-431`):** `FeedConfig` already enforces `MinPollInterval` (`250 ms` = `<= 4 Hz`), `4 MiB`/`8 MiB` byte caps, loopback-default SSRF allowlists, redirect refusal, and `ScrubURI`, but only accepts literal `headers` (no `header_env` brokering and no `SecretStrings()` helper). `internal/copmcp/copilot.go:60-97` establishes the host `*_env` + `SecretStrings()` pattern.
- **Follow-on adapters & fixtures (`internal/copfeeds/adsb.go:40-127,136-208`, `internal/copfeeds/ais.go:20-115`, `internal/copfeeds/weather.go:17-97`, `internal/copfeeds/static_geojson.go:18-89`, `internal/copfeeds/copfeeds_test.go:249-367,1112-1147`):** All 5 adapter families exist, with four concrete gaps: `adsb.go:121-125` maps `"ground"` to `0.0 m`; `ais.go:85-94` accepts ITU-R M.1371 unavailable sentinels (`cog == 360`, `heading == 511`, `sog >= 102.3`); `weather.go:82` maps meteorological `wind_direction` ("from") to `CourseDeg` ("travel"); `static_geojson.go:38-68` ignores `properties.viewshed` on `Point` camera features. Neither `docs/COP_FEEDS.md` nor `internal/copfeeds/testdata/` exists.
- **Host wiring & failure isolation (`internal/host/runtime.go:124-127,160-164,373-399,650-660,714-728`, `internal/host/copfeeds_integration_test.go:192-393`):** `runtime.go:161-164` passes NATS, TAK, and Copilot secrets to `newRedactingLogger` but omits `copfeeds`; no integration test yet verifies simultaneous offline/failing optional COP feeds alongside active `0xB1` GCS telemetry and live mTLS TAK receive/sharing.
- **UI dead reckoning, freshness, and COP layers (`ui/src/lib/stores/skg.svelte.ts:57-66,84-97,417-629`, `ui/src/lib/stores/viewport.svelte.ts:52-60,407-724,800-1136`, `ui/src/lib/hud/view-model.ts:1169-1225`, `ui/src/lib/components/TacticalCanvas.svelte:860-1001,2091-2128`, `ui/src/lib/components/AuthorityBanner.svelte:123-179`, `ui/src/lib/stores/cop-contacts.test.ts:24-112,236-420`):** `deadReckonExternalContact` currently uses a denylist (`STATIC_NON_DR_CATEGORIES` + `tak:*`) rather than an allowlist, omits a per-category prediction horizon cap (allowing long-TTL tracks to drift indefinitely until TTL), does not block non-TAK `"responder"` contacts, does not expose prediction status in `AuthorityBanner`, and `TacticalCanvas` has only one monolithic `"contacts"` toggle.

## Goals / Non-Goals

- **Goals:** Add server-side `header_env` credential brokering and host log redaction for `copfeeds`; harden ADS-B, AIS, weather, and static camera viewshed parsing; document adapter schemas, provenance, bounds, and representative fixtures (`docs/COP_FEEDS.md` + `internal/copfeeds/testdata/`); switch UI dead reckoning to an allowlist with per-category bounded prediction horizons, default responder non-extrapolation, exposed prediction/freshness/source UX, and per-layer COP toggles; prove offline/failed optional feeds never impair GCS or TAK; verify with fuzz/property tests, independent-oracle UI boundary tests, mutation checks, and `task verify`.
- **Non-Goals:** Vehicle actuation from external contacts, automatic cross-source identity fusion, raw TCP Mode-S Beast binary decoding inside `bbops`, or altering `bbops.telemetry.>` ownship 20 Hz transport.

## Decisions

### Decision 1: Server-Side Credential Brokering & Host Log Redaction (`internal/copfeeds/config.go`, `internal/host/runtime.go`)

- **Option A (Add `header_env` env-var brokering + `Config.SecretStrings()` wired into `host.Runtime`, keeping backward-compatible `headers` — Recommended):** Add `HeaderEnv map[string]string` (`json:"header_env,omitempty"`) to `FeedConfig` (`config.go:59-70`) validating header names (non-empty, no CR/LF) and env-var names (`^[A-Za-z_][A-Za-z0-9_]*$`), resolving non-empty values on the host (merging over `Headers`, never serializing into KV, `cop.source.uri`, or GraphQL). Add `Config.SecretStrings()` returning resolved `HeaderEnv` values, `Headers` values, and URL userinfo/query values, and append `copfeeds.Config{Feeds: resolvedCOPFeeds}.SecretStrings()` at `internal/host/runtime.go:161-164`.
  - *Cost & Blast Radius:* ~65 LOC in `internal/copfeeds` and 1 line in `internal/host/runtime.go`; zero `go.mod` changes; preserves existing loopback tests and `-cop-feeds` files.
  - *Forecloses:* Forcing a breaking config migration on existing loopback test fixtures.
- **Option B (Remove plaintext `headers` and forbid URL userinfo completely):** Breaks existing `-cop-feeds` configs and `copfeeds_test.go:132,148` / `copfeeds_integration_test.go:248,257`.
  - *Cost & Blast Radius:* Unnecessary churn across existing M4.2 tests for no extra runtime isolation beyond `SecretStrings()` + `ScrubURI()`.
  - *Forecloses:* Backward-compatible `-cop-feeds` JSON configs.
- **Adopter Seam:** Operators set `header_env: {"Authorization": "OPENSKY_AUTH_HEADER"}` in `-cop-feeds`; unset env vars stay omitted offline under `-validate` matching `copmcp` (`copilot.go:180-183`). Existing `headers`-only callers continue unchanged and gain automatic host-log redaction.

### Decision 2: Follow-On Adapter Scope & Measurement Honesty (`internal/copfeeds/{adsb,ais,weather,static_geojson}.go`)

- **Option A (Keep HTTP/JSON ADS-B + document local Beast-to-JSON bridge; fix 4 semantic gaps in ADS-B/AIS/weather/static viewsheds — Recommended):** Keep `adsb-dump1090` and `adsb-opensky` on HTTP/JSON (documenting `readsb`/`dump1090` as the local Beast-to-JSON bridge in `docs/COP_FEEDS.md`). Fix: (1) `adsb.go:121-125` omit unknown altitude on `alt_baro: "ground"` instead of fabricating `0.0 m`; (2) `ais.go:85-94` omit ITU-R M.1371 unavailable sentinels (`cog >= 360`, `heading == 511`, `sog >= 102.3` kn); (3) `weather.go:82-89` map only explicit storm-cell `course` to `CourseDeg` (never raw meteorological `wind_direction`); (4) `static_geojson.go:38-68` parse optional `properties.viewshed` GeoJSON geometry on `Point` features (e.g., `camera-sensor` masts) via `copvocab.ValidateViewshedJSON`.
  - *Cost & Blast Radius:* ~60 LOC across 4 parser files + fixture/doc files + tests; zero new deps; aligns with `#88`/`#89` honesty fixes.
  - *Forecloses:* Direct raw TCP Beast binary ingestion inside `bbops` without a local `readsb`/`dump1090` decoder.
- **Option B (Implement a raw TCP Mode-S Beast binary + CPR decoder in `internal/copfeeds`):** Adds binary escape framing (`0x1A`), Mode-S CRC-24, odd/even CPR decoding, and stateful track caches (~600+ LOC and parser attack surface) duplicating standard `readsb`/`dump1090` edge daemons.
  - *Cost & Blast Radius:* High complexity, stateful TCP lifecycle, and fuzz/security surface.
  - *Forecloses:* Lean HTTP/JSON adapter surface.
- **Adopter Seam:** Existing `FeedType*` tokens stay identical; operators with Beast hardware point `adsb-dump1090` at local `readsb`/`dump1090` `aircraft.json`. If adopters do nothing, existing valid feeds work while invalid sentinels/ground zeros stop fabricating bogus kinematics.

### Decision 3: Allowlist Dead Reckoning, Bounded Prediction Horizons & Banner Exposure (`ui/src/lib/stores/skg.svelte.ts`, `view-model.ts`, `AuthorityBanner.svelte`)

- **Option A (Explicit moving-category allowlist + responder guard + per-category horizon cap + prediction banner readout — Recommended):** Replace `STATIC_NON_DR_CATEGORIES` denylist (`skg.svelte.ts:417-422,546-589`) with an explicit moving-contact allowlist: `air-traffic` (`30 s` max horizon), `maritime-ais` (`60 s` max horizon), and `csapi-system` (`30 s` max horizon, strictly when `contactType` is not `"responder"`/`"marker"` and provenance is not `tak:*`). Block any `"responder"` contact (TAK or non-TAK), unknown/null category, static category, invalid/zero motion, or stale contact from extrapolating. Clamp `dtSec = Math.min(rawDtSec, Math.min(ttlSec, maxHorizonSec))`, add `horizonSec` and `predictionState` (`"observed" | "predicted" | "frozen"`) to `DeadReckonedContactPose`, and render prediction status alongside source and freshness in `view-model.ts:1169-1225` and `AuthorityBanner.svelte:123-179`.
  - *Cost & Blast Radius:* ~100 LOC across `skg.svelte.ts`, `view-model.ts`, `AuthorityBanner.svelte`, and `cop-contacts.test.ts`; keeps existing `ttlSec <= 30` M4.2 tests green while bounding long-TTL tracks.
  - *Forecloses:* Extrapolating untyped contacts, responders by default, or tracks past their category prediction cap.
- **Option B (Keep existing denylist and unbounded-by-horizon `ttlSec` cap):** Allows non-TAK responders and untyped contacts to extrapolate and permits multi-minute drift on long-TTL feeds.
  - *Cost & Blast Radius:* Directly violates `#23` bounded-horizon and responder non-extrapolation requirements.
  - *Forecloses:* Predictable kinematic error bounds on slow feeds.
- **Adopter Seam:** `deadReckonExternalContact(contact, nowMs)` keeps its signature and existing return fields while adding `horizonSec` and `predictionState`; existing callers continue unchanged.

### Decision 4: Per-Layer COP Contact Controls (`ui/src/lib/stores/viewport.svelte.ts`, `TacticalCanvas.svelte`)

- **Option A (Add `COP_CONTACT_LAYERS` filter on `viewportStore` + conditional compact toolbar chips — Recommended):** Add `COP_CONTACT_LAYERS = ["air", "maritime", "weather", "static", "viewsheds"] as const` (all enabled by default) with `contactLayerFilter`, `toggleContactLayer`, and `isContactLayerVisible` in `viewport.svelte.ts`, serialized as `#copcats=...` only when non-default (preserving empty `""` default hash and existing `COP_LAYERS` tests). In `TacticalCanvas.svelte`, map each external contact's category to its layer (`air-traffic` -> `air`, `maritime-ais` -> `maritime`, `weather-cell` -> `weather`, `geofence`/`infrastructure`/`camera-sensor` -> `static`, `contact.viewshed` gated by `viewsheds`; `csapi-system` and `tak:*` responders stay controlled by top-level `"contacts"`), rendering compact filter chips only when `skgStore.externalContacts.length > 0` (matching `availableMapLayers` at `TacticalCanvas.svelte:2107-2128` so `1024×768` and `200%` zoom stay overflow-free).
  - *Cost & Blast Radius:* ~110 LOC across `viewport.svelte.ts` and `TacticalCanvas.svelte`; zero breaking changes to `COP_LAYERS` or `M2`–`M4.4` URL hashes.
  - *Forecloses:* Splitting `"contacts"` itself out of `COP_LAYERS`.
- **Option B (Keep single monolithic `"contacts"` toggle):** Operators cannot hide noisy ADS-B/weather/viewshed layers while keeping geofences or TAK responders visible.
  - *Cost & Blast Radius:* Misses `#23` per-layer COP control UX.
  - *Forecloses:* Independent situational layer decluttering.
- **Adopter Seam:** Default `ViewportSnapshot` has all `COP_CONTACT_LAYERS` visible and serializes `""`; callers using only `visibleLayers` see zero behavioral change.

## Risks / Trade-offs

- **Existing ADS-B `"ground"` test assertion (`copfeeds_test.go:272`):** Changing `alt_baro: "ground"` from `0.0 m` to omitted `nil` requires updating that assertion in `copfeeds_test.go:272-274`; no other caller depends on fabricated `0.0 m`.
- **Compact viewport headroom (`1024×768` / `200%` zoom):** Rendering COP category filter chips conditionally (only when external contacts exist) and wrapping cleanly preserves baseline zero-overflow layout invariants.

## Migration Plan

1. Obtain proposal/design approval at the current digest (`proposal.md`, `design.md`, `specs/{cop-ingest,host-runtime,cop-ui}/spec.md`).
2. Implement `internal/copfeeds` (`header_env`, `SecretStrings()`, ADS-B/AIS/weather/static viewshed hardening, `testdata/` fixtures) + `docs/COP_FEEDS.md` + `internal/host/runtime.go` redaction and combined failing-feeds + GCS + TAK integration test with `ateam mutate`.
3. Implement `ui/` allowlist DR + bounded prediction horizons + banner prediction status + `COP_CONTACT_LAYERS` filter with independent-oracle boundary tests and 6-step UI mutation checks; run `task verify`.

## Open Questions

None beyond proposal approval (`Author: gemini (gemini-4-neon, high)`; approving accepts Options 1A, 2A, 3A, and 4A unless another option is named).
