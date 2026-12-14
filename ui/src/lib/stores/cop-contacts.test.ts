// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { flushSync, mount, unmount } from "svelte";
import { describe, expect, it } from "vitest";
import AuthorityBanner from "../components/AuthorityBanner.svelte";
import { buildExternalContactSummary } from "../hud/view-model";
import {
  type CopContactCategory,
  type ExternalContactEntityState,
  createSkgStore,
  deadReckonExternalContact,
  evaluateExternalContactFreshness,
} from "./skg.svelte";
import { makeTriple } from "./test-helpers";

const WGS84_A = 6_378_137.0;
const WGS84_E2 = 6.69437999014e-3;

/**
 * Independent analytical reference model derived strictly from the cop-ui spec
 * (WGS-84 meridian/prime-vertical radii + phenomenonTime TTL staleness rules).
 */
function referenceDeadReckon(
  contact: ExternalContactEntityState,
  nowMs: number,
): {
  stale: boolean;
  extrapolated: boolean;
  latDeg: number;
  lonDeg: number;
  dtSec: number;
} {
  const obsMs = contact.observedAt ? Date.parse(contact.observedAt) : NaN;
  const ttlSec = contact.ttlSec ?? null;
  const stale =
    contact.staleFlag === true ||
    contact.feedStatus === "stale" ||
    (Number.isFinite(obsMs) &&
      ttlSec !== null &&
      nowMs - obsMs > ttlSec * 1000);

  const staticCategories = new Set([
    "geofence",
    "infrastructure",
    "camera-sensor",
    "weather-cell",
  ]);
  const isStatic =
    contact.category !== undefined &&
    contact.category !== null &&
    staticCategories.has(contact.category);
  const isTak =
    (contact.provenanceNetwork ?? "").toLowerCase().startsWith("tak:") ||
    (contact.source ?? "").toLowerCase().startsWith("tak:");

  const loc = contact.location!;
  if (
    isStatic ||
    isTak ||
    contact.staleFlag === true ||
    contact.feedStatus === "stale" ||
    !Number.isFinite(obsMs) ||
    ttlSec === null ||
    ttlSec <= 0 ||
    contact.courseDeg === undefined ||
    contact.courseDeg === null ||
    contact.speedMps === undefined ||
    contact.speedMps === null ||
    contact.speedMps <= 0
  ) {
    return {
      stale,
      extrapolated: false,
      latDeg: loc.latitude,
      lonDeg: loc.longitude,
      dtSec: 0,
    };
  }

  const rawDt = (nowMs - obsMs) / 1000;
  if (rawDt <= 0) {
    return {
      stale,
      extrapolated: false,
      latDeg: loc.latitude,
      lonDeg: loc.longitude,
      dtSec: 0,
    };
  }

  const dtSec = Math.min(rawDt, ttlSec);
  const rad = (contact.courseDeg * Math.PI) / 180;
  const dNorth = contact.speedMps * dtSec * Math.cos(rad);
  const dEast = contact.speedMps * dtSec * Math.sin(rad);
  const lat0Rad = (loc.latitude * Math.PI) / 180;
  const sinLat = Math.sin(lat0Rad);
  const denom = Math.sqrt(1 - WGS84_E2 * sinLat * sinLat);
  const rn = WGS84_A / denom;
  const rm = (WGS84_A * (1 - WGS84_E2)) / (denom * denom * denom);
  const alt0 = loc.altitude ?? 0;

  return {
    stale,
    extrapolated: dtSec > 0,
    latDeg: loc.latitude + (dNorth / (rm + alt0)) * (180 / Math.PI),
    lonDeg:
      loc.longitude +
      (dEast / ((rn + alt0) * Math.cos(lat0Rad))) * (180 / Math.PI),
    dtSec,
  };
}

function makeAirTrafficContact(
  overrides: Partial<ExternalContactEntityState> = {},
): ExternalContactEntityState {
  return {
    id: "boxbotix.bbops.situational.cop.contact.adsb-0123456789abcdef",
    kind: "external-contact",
    contactType: "air-traffic",
    category: "air-traffic",
    provider: "adsb",
    externalId: "a1b2c3",
    sourceUri: "http://127.0.0.1:8080/data/aircraft.json",
    title: "N12345",
    location: { latitude: 37.75, longitude: -122.4, altitude: 1500 },
    kvRevision: 1,
    updatedAt: "2026-12-13T12:00:00.000Z",
    poisoned: false,
    poisonError: null,
    poisonedAtMs: null,
    indexingProfile: "signal",
    source: "adsb",
    observedAt: "2026-12-13T12:00:00.000Z",
    resultTime: "2026-12-13T12:00:12.000Z",
    receivedAt: null,
    expiresAt: null,
    ttlSec: 10,
    staleFlag: false,
    courseDeg: 90,
    speedMps: 20,
    viewshed: null,
    provenanceNetwork: null,
    uncertaintyMeters: null,
    feedStatus: "unknown",
    triples: [],
    ...overrides,
  };
}

describe("Canonical cop.* contact reconciliation, TTL-bounded DR, and staleness UX", () => {
  // spec: cop-ui / Canonical cop.* contact reconciliation, TTL-bounded rAF dead-reckoning, viewshed rendering, and honest staleness UX
  it("parses all 11 canonical cop.* predicates, preserves 2D omitted altitude and measured zero, and excludes contacts from commandableVehicles", () => {
    const store = createSkgStore();
    const airId =
      "boxbotix.bbops.situational.cop.contact.adsb-1111222233334444";
    const viewshedObj = {
      type: "Polygon",
      coordinates: [
        [
          [-122.4, 37.7],
          [-122.39, 37.71],
          [-122.38, 37.7],
          [-122.4, 37.7],
        ],
      ],
    };

    store.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: airId,
        revision: 1,
        payload: {
          id: airId,
          updated_at: "2026-12-13T12:00:02Z",
          triples: [
            makeTriple(airId, "cop.contact.category", "air-traffic"),
            makeTriple(airId, "cop.source.observedat", "2026-12-13T12:00:00Z"),
            makeTriple(airId, "cop.source.resulttime", "2026-12-13T12:00:02Z"),
            makeTriple(airId, "cop.source.ttlsec", 10),
            makeTriple(airId, "cop.source.stale", false),
            makeTriple(airId, "cop.source.provider", "adsb-local"),
            makeTriple(airId, "cop.source.externalid", "a1b2c3"),
            makeTriple(
              airId,
              "cop.source.uri",
              "http://127.0.0.1:8080/aircraft.json",
            ),
            makeTriple(airId, "cop.kinematics.course", 90),
            makeTriple(airId, "cop.kinematics.speedmps", 20),
            makeTriple(airId, "cop.sensor.viewshed", viewshedObj),
            makeTriple(airId, "geo.location.latitude", 37.75),
            makeTriple(airId, "geo.location.longitude", -122.4),
            makeTriple(airId, "dc.terms.title", "N12345"),
          ],
        },
      }),
    );
    store.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    expect(store.commandableVehicles).toHaveLength(0);
    expect(store.getCommandableVehicle(airId)).toBeNull();
    expect(store.externalContacts).toHaveLength(1);

    const contact = store.externalContacts[0]!;
    expect(contact.category).toBe("air-traffic");
    expect(contact.contactType).toBe("air-traffic");
    expect(contact.provider).toBe("adsb-local");
    expect(contact.source).toBe("adsb-local");
    expect(contact.externalId).toBe("a1b2c3");
    expect(contact.sourceUri).toBe("http://127.0.0.1:8080/aircraft.json");
    expect(contact.observedAt).toBe("2026-12-13T12:00:00.000Z");
    expect(contact.resultTime).toBe("2026-12-13T12:00:02.000Z");
    expect(contact.ttlSec).toBe(10);
    expect(contact.staleFlag).toBe(false);
    expect(contact.courseDeg).toBe(90);
    expect(contact.speedMps).toBe(20);
    expect(contact.viewshed).toEqual(viewshedObj);
    // 2D contact omits altitude -> null (never fabricated 0).
    expect(contact.location).toEqual({
      latitude: 37.75,
      longitude: -122.4,
      altitude: null,
    });
  });

  // spec: cop-ui / Canonical cop.* contact reconciliation, TTL-bounded rAF dead-reckoning, viewshed rendering, and honest staleness UX
  it("dead-reckons moving contacts within TTL, clamps future skew to 0, freezes past TTL despite recent resultTime, and never extrapolates static or tak:* contacts", () => {
    const obsMs = Date.parse("2026-12-13T12:00:00.000Z");
    // Notice resultTime is 12:00:12 (recent!), while observedAt is 12:00:00 with ttlSec=10.
    const moving = makeAirTrafficContact({
      observedAt: "2026-12-13T12:00:00.000Z",
      resultTime: "2026-12-13T12:00:12.000Z",
      ttlSec: 10,
      courseDeg: 90,
      speedMps: 20,
    });

    // 1. Clock skew (now < observedAt): clamps dt=0, never jumps backward.
    const skewed = deadReckonExternalContact(moving, obsMs - 3000);
    expect(skewed.dtSec).toBe(0);
    expect(skewed.extrapolated).toBe(false);
    expect(skewed.freshness.stale).toBe(false);
    expect(skewed.location).toEqual(moving.location);

    // 2. Halfway through TTL (dt=5s -> 100 m east).
    const mid = deadReckonExternalContact(moving, obsMs + 5000);
    const refMid = referenceDeadReckon(moving, obsMs + 5000);
    expect(mid.dtSec).toBe(5);
    expect(mid.extrapolated).toBe(true);
    expect(mid.freshness.stale).toBe(false);
    expect(mid.freshness.status).toBe("live");
    expect(mid.location!.longitude).toBeGreaterThan(moving.location!.longitude);
    expect(Math.abs(mid.location!.longitude - refMid.lonDeg)).toBeLessThan(
      1e-7,
    );
    expect(Math.abs(mid.location!.latitude - refMid.latDeg)).toBeLessThan(1e-7);

    // 3. Past TTL (12:00:15 -> 15s past observedAt, EVEN THOUGH resultTime was 12:00:12 = 3s ago!):
    // Must be stale and frozen at dt=10s position (200 m east), NOT 300 m east.
    const pastTtl = deadReckonExternalContact(moving, obsMs + 15000);
    const atTtl = deadReckonExternalContact(moving, obsMs + 10000);
    expect(pastTtl.freshness.stale).toBe(true);
    expect(pastTtl.freshness.status).toBe("stale");
    expect(pastTtl.dtSec).toBe(10);
    expect(pastTtl.location).toEqual(atTtl.location);

    // 4. Static geofence never extrapolates even if kinematics fields were present.
    const geofence = makeAirTrafficContact({
      category: "geofence",
      contactType: "geofence",
      courseDeg: 90,
      speedMps: 50,
    });
    const geoDr = deadReckonExternalContact(geofence, obsMs + 5000);
    expect(geoDr.extrapolated).toBe(false);
    expect(geoDr.location).toEqual(geofence.location);

    // 5. TAK responder provenance (tak:lab) never extrapolates (#20 invariant).
    const takResponder = makeAirTrafficContact({
      category: "csapi-system",
      source: "tak:lab",
      provenanceNetwork: "tak:lab",
      courseDeg: 45,
      speedMps: 15,
    });
    const takDr = deadReckonExternalContact(takResponder, obsMs + 5000);
    expect(takDr.extrapolated).toBe(false);
    expect(takDr.location).toEqual(takResponder.location);

    // 6. AuthorityBanner renders STALE badge & resultTime with zero UXS authority elements.
    const summary = buildExternalContactSummary(moving, obsMs + 15000);
    expect(summary.stale).toBe(true);
    expect(summary.feedStatus).toBe("stale");
    expect(summary.resultTime).toBe("2026-12-13T12:00:12.000Z");

    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(AuthorityBanner, {
      target: host,
      props: {
        entity: moving,
        freshnessContext: {
          nowMs: obsMs + 15000,
          telemetryStatus: "connected",
          graphStatus: "connected",
          graphSynced: true,
        },
      },
    });
    flushSync();
    expect(
      host.querySelector('[data-testid="contact-stale-badge"]')?.textContent,
    ).toBe("STALE");
    expect(host.textContent).toContain("2026-12-13T12:00:12.000Z");
    expect(host.querySelector('[data-testid="authority-badge"]')).toBeNull();
    expect(host.querySelector('[data-testid="armed-badge"]')).toBeNull();
    unmount(app);
    host.remove();
  });

  // spec: cop-ui / Canonical cop.* contact reconciliation, TTL-bounded rAF dead-reckoning, viewshed rendering, and honest staleness UX
  it("matches the independent kinematic and freshness reference model across 200 seeded trials with full boundary reach", () => {
    // Deterministic xorshift32 PRNG.
    let seed = 0x51a7_4201;
    const nextRand = (): number => {
      seed ^= seed << 13;
      seed ^= seed >>> 17;
      seed ^= seed << 5;
      return (seed >>> 0) / 0x1_0000_0000;
    };

    const categories: readonly CopContactCategory[] = [
      "air-traffic",
      "maritime-ais",
      "csapi-system",
      "geofence",
      "infrastructure",
      "camera-sensor",
      "weather-cell",
    ];
    const baseObsMs = Date.parse("2026-12-13T12:00:00.000Z");

    let sawSkew = 0;
    let sawInTtlDr = 0;
    let sawPastTtlFreeze = 0;
    let sawStaticNonDr = 0;
    let sawTakNonDr = 0;
    let sawExplicitStale = 0;

    for (let i = 0; i < 200; i += 1) {
      const cat = categories[i % categories.length]!;
      const isTak = i % 11 === 0;
      const explicitStale = i % 13 === 0;
      const ttlSec = 5 + Math.floor(nextRand() * 25);
      const speedMps = i % 9 === 0 ? 0 : 1 + nextRand() * 80;
      const courseDeg = nextRand() * 360;
      const lat = -60 + nextRand() * 120;
      const lon = -170 + nextRand() * 340;
      const dtOffsetSec = -5 + nextRand() * (ttlSec + 15);
      const nowMs = baseObsMs + Math.round(dtOffsetSec * 1000);

      const contact = makeAirTrafficContact({
        category: cat,
        contactType: cat,
        source: isTak ? "tak:alpha" : "feed-prop",
        provenanceNetwork: isTak ? "tak:alpha" : null,
        location: { latitude: lat, longitude: lon, altitude: null },
        observedAt: new Date(baseObsMs).toISOString(),
        resultTime: new Date(nowMs).toISOString(),
        ttlSec,
        staleFlag: explicitStale,
        courseDeg,
        speedMps,
      });

      const actual = deadReckonExternalContact(contact, nowMs);
      const ref = referenceDeadReckon(contact, nowMs);
      const freshOnly = evaluateExternalContactFreshness(contact, nowMs);

      expect(actual.freshness.stale).toBe(ref.stale);
      expect(freshOnly.stale).toBe(ref.stale);
      expect(actual.extrapolated).toBe(ref.extrapolated);
      expect(actual.dtSec).toBeCloseTo(ref.dtSec, 9);
      expect(actual.location!.latitude).toBeCloseTo(ref.latDeg, 7);
      expect(actual.location!.longitude).toBeCloseTo(ref.lonDeg, 7);
      expect(actual.location!.altitude).toBeNull();

      if (dtOffsetSec < 0) sawSkew += 1;
      if (actual.extrapolated && !actual.freshness.stale) sawInTtlDr += 1;
      if (actual.extrapolated && actual.freshness.stale) sawPastTtlFreeze += 1;
      if (
        (cat === "geofence" ||
          cat === "infrastructure" ||
          cat === "camera-sensor" ||
          cat === "weather-cell") &&
        !actual.extrapolated
      ) {
        sawStaticNonDr += 1;
      }
      if (isTak && !actual.extrapolated) sawTakNonDr += 1;
      if (explicitStale && actual.freshness.stale) sawExplicitStale += 1;
    }

    // Prove every boundary class was actively reached.
    expect(sawSkew).toBeGreaterThan(0);
    expect(sawInTtlDr).toBeGreaterThan(0);
    expect(sawPastTtlFreeze).toBeGreaterThan(0);
    expect(sawStaticNonDr).toBeGreaterThan(0);
    expect(sawTakNonDr).toBeGreaterThan(0);
    expect(sawExplicitStale).toBeGreaterThan(0);
  });

  // spec: cop-ui / Non-extrapolated TAK responder rendering, provenance badges, and clock-skew freshness indicators
  it("reconciles TAK responder/marker contacts with last-known coordinates, expiry boundaries, vertical uncertainty, type updates, and delete eviction", () => {
    const store = createSkgStore();
    const takId = "boxbotix.bbops.situational.cop.contact.lab-0123456789abcdef";

    // Initial arrival as unknown-type marker (a-u-X-custom), timely before expiresAt.
    store.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: takId,
        revision: 1,
        payload: {
          id: takId,
          updated_at: "2026-12-13T12:00:02Z",
          triples: [
            makeTriple(takId, "dc.terms.title", "TRACK-9"),
            makeTriple(takId, "cop.contact.type", "marker"),
            makeTriple(takId, "cop.contact.cot-type", "a-u-X-custom"),
            makeTriple(takId, "cop.provenance.network", "tak:lab"),
            makeTriple(takId, "cop.provenance.source", "tak:lab"),
            makeTriple(takId, "cop.provenance.external-id", "track-9"),
            makeTriple(takId, "cop.time.observed", "2026-12-13T12:00:00Z"),
            makeTriple(takId, "cop.time.received", "2026-12-13T12:00:02Z"),
            makeTriple(takId, "cop.time.expires", "2026-12-13T12:05:00Z"),
            makeTriple(takId, "cop.feed.status", "live"),
            makeTriple(takId, "geo.location.latitude", 37.7749),
            makeTriple(takId, "geo.location.longitude", -122.4194),
            makeTriple(takId, "geo.location.altitude", 10000000.0),
            makeTriple(takId, "cop.location.uncertainty-m", 9999998.0),
            makeTriple(takId, "cop.kinematics.course", 90),
            makeTriple(takId, "cop.kinematics.speed-mps", 15),
          ],
        },
      }),
    );
    store.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: 1,
      }),
    );

    expect(store.getCommandableVehicle(takId)).toBeNull();
    expect(store.commandableVehicles).toHaveLength(0);
    expect(store.externalContacts).toHaveLength(1);

    const marker = store.externalContacts[0]!;
    expect(marker.contactType).toBe("marker");
    expect(marker.cotType).toBe("a-u-X-custom");
    expect(marker.provenanceNetwork).toBe("tak:lab");
    expect(marker.source).toBe("tak:lab");
    expect(marker.externalId).toBe("track-9");
    expect(marker.uncertaintyMeters).toBe(9999998.0);
    expect(marker.verticalUncertaintyMeters).toBeNull();
    expect(marker.speedMps).toBe(15);

    // Same-ID update transitions marker -> responder with vertical uncertainty.
    store.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: takId,
        revision: 2,
        payload: {
          id: takId,
          updated_at: "2026-12-13T12:01:01Z",
          triples: [
            makeTriple(takId, "dc.terms.title", "RESPONDER-9"),
            makeTriple(takId, "cop.contact.type", "responder"),
            makeTriple(takId, "cop.contact.cot-type", "a-f-G-U-C"),
            makeTriple(takId, "cop.provenance.network", "tak:lab"),
            makeTriple(takId, "cop.provenance.source", "tak:lab"),
            makeTriple(takId, "cop.provenance.external-id", "track-9"),
            makeTriple(takId, "cop.time.observed", "2026-12-13T12:01:00Z"),
            makeTriple(takId, "cop.time.received", "2026-12-13T12:01:01Z"),
            makeTriple(takId, "cop.time.expires", "2026-12-13T12:06:00Z"),
            makeTriple(takId, "cop.feed.status", "live"),
            makeTriple(takId, "geo.location.latitude", 37.775),
            makeTriple(takId, "geo.location.longitude", -122.419),
            makeTriple(takId, "geo.location.altitude", -15.0),
            makeTriple(takId, "cop.location.uncertainty-m", 4.5),
            makeTriple(takId, "cop.location.vertical-uncertainty-m", 12.0),
            makeTriple(takId, "cop.kinematics.course", 90),
            makeTriple(takId, "cop.kinematics.speed-mps", 15),
          ],
        },
      }),
    );

    expect(store.externalContacts).toHaveLength(1);
    const responder = store.externalContacts[0]!;
    expect(responder.contactType).toBe("responder");
    expect(responder.cotType).toBe("a-f-G-U-C");
    expect(responder.location?.altitude).toBe(-15.0);
    expect(responder.verticalUncertaintyMeters).toBe(12.0);

    // Non-extrapolated last-known coordinates even with non-zero course/speed.
    const beforeExpMs = Date.parse("2026-12-13T12:05:59.000Z");
    const exactExpMs = Date.parse("2026-12-13T12:06:00.000Z");
    const afterExpMs = Date.parse("2026-12-13T12:06:01.000Z");

    const drBefore = deadReckonExternalContact(responder, beforeExpMs);
    expect(drBefore.extrapolated).toBe(false);
    expect(drBefore.location).toEqual({
      latitude: 37.775,
      longitude: -122.419,
      altitude: -15.0,
    });
    expect(drBefore.freshness.status).toBe("live");
    expect(drBefore.freshness.stale).toBe(false);

    // Exact expiry boundary (now === expiresAt) and after expiry must be "stale".
    const atExp = evaluateExternalContactFreshness(responder, exactExpMs);
    expect(atExp.status).toBe("stale");
    expect(atExp.stale).toBe(true);

    const afterExp = evaluateExternalContactFreshness(responder, afterExpMs);
    expect(afterExp.status).toBe("stale");
    expect(afterExp.stale).toBe(true);

    const summary = buildExternalContactSummary(responder, beforeExpMs);
    expect(summary.source).toBe("tak:lab");
    expect(summary.contactType).toBe("responder");
    expect(summary.feedStatus).toBe("live");
    expect(summary.uncertaintyLabel).toBe("±4.5 m H / ±12.0 m V");

    // Future-skewed contact stays "degraded" strictly while now < clamped expiresAt, then "stale".
    const skewed: ExternalContactEntityState = {
      ...responder,
      observedAt: "2026-12-13T14:00:00.000Z",
      receivedAt: "2026-12-13T12:00:00.000Z",
      expiresAt: "2026-12-13T12:15:00.000Z",
      feedStatus: "degraded",
    };
    expect(
      evaluateExternalContactFreshness(
        skewed,
        Date.parse("2026-12-13T12:14:59.000Z"),
      ).status,
    ).toBe("degraded");
    expect(
      evaluateExternalContactFreshness(
        skewed,
        Date.parse("2026-12-13T12:15:00.000Z"),
      ).status,
    ).toBe("stale");

    // Clock-corrected contact arriving already past expiresAt stays "stale", never "live".
    const correctedExpired: ExternalContactEntityState = {
      ...responder,
      observedAt: "2026-12-13T12:00:00.000Z",
      receivedAt: "2026-12-13T12:04:00.000Z",
      expiresAt: "2026-12-13T12:01:00.000Z",
      feedStatus: "stale",
    };
    expect(
      evaluateExternalContactFreshness(
        correctedExpired,
        Date.parse("2026-12-13T12:04:00.000Z"),
      ).status,
    ).toBe("stale");

    // Eviction delete frame removes the contact cleanly.
    store.ingestRawFrame(
      JSON.stringify({
        type: "delete",
        bucket: "ENTITY_STATES",
        key: takId,
        revision: 3,
      }),
    );
    expect(store.externalContacts).toHaveLength(0);
    expect(store.getEntity(takId)).toBeNull();
  });

  // spec: cop-ui / Allowlist dead reckoning with bounded prediction horizons and default responder non-extrapolation
  it("caps long-TTL moving contacts at per-category prediction horizons, blocks responders and untyped contacts, and preserves source/freshness banner display", () => {
    const obsMs = Date.parse("2026-12-13T12:00:00.000Z");

    // 1. Long-TTL (300 s) air-traffic contact (100 m/s due North from equator/prime meridian):
    // Hand-derived WGS-84 meridian radius at lat=0: Rm = a*(1-e^2) = 6_335_439.327 m -> 1 deg lat = 110_574.276 m.
    const airLong = makeAirTrafficContact({
      category: "air-traffic",
      contactType: "air-traffic",
      source: "adsb-local",
      location: { latitude: 0, longitude: 0, altitude: 0 },
      observedAt: "2026-12-13T12:00:00.000Z",
      ttlSec: 300,
      courseDeg: 0,
      speedMps: 100,
    });
    // Skewed before observedAt -> dt=0, raw fix, live.
    const airSkew = deadReckonExternalContact(airLong, obsMs - 5_000);
    expect(airSkew.dtSec).toBe(0);
    expect(airSkew.extrapolated).toBe(false);
    expect(airSkew.location).toEqual({
      latitude: 0,
      longitude: 0,
      altitude: 0,
    });
    expect(airSkew.freshness.status).toBe("live");

    // Inside 30 s horizon (t = +15 s -> 1500 m North -> +0.01356554 deg lat).
    const airMid = deadReckonExternalContact(airLong, obsMs + 15_000);
    expect(airMid.dtSec).toBe(15);
    expect(airMid.extrapolated).toBe(true);
    expect(airMid.freshness.status).toBe("live");
    expect(airMid.location!.latitude).toBeCloseTo(1500 / 110_574.276, 6);

    // Past 30 s horizon but still before 300 s TTL (t = +120 s):
    // MUST hold position at 30 s (3000 m North = +0.02713108 deg lat), staying "live".
    const airAt30 = deadReckonExternalContact(airLong, obsMs + 30_000);
    const airAt120 = deadReckonExternalContact(airLong, obsMs + 120_000);
    expect(airAt30.dtSec).toBe(30);
    expect(airAt120.dtSec).toBe(30);
    expect(airAt120.location).toEqual(airAt30.location);
    expect(airAt120.location!.latitude).toBeCloseTo(3000 / 110_574.276, 6);
    expect(airAt120.freshness.status).toBe("live");
    expect(airAt120.freshness.stale).toBe(false);

    // Past 300 s TTL (t = +350 s): still held at 30 s position, now "stale".
    const airPastTtl = deadReckonExternalContact(airLong, obsMs + 350_000);
    expect(airPastTtl.dtSec).toBe(30);
    expect(airPastTtl.location).toEqual(airAt30.location);
    expect(airPastTtl.freshness.status).toBe("stale");
    expect(airPastTtl.freshness.stale).toBe(true);

    // 2. Long-TTL (300 s) maritime-ais contact (10 m/s due North from equator):
    // Capped at 60 s (600 m North), NOT 30 s and NOT 300 s.
    const aisLong = makeAirTrafficContact({
      category: "maritime-ais",
      contactType: "maritime-ais",
      source: "ais-local",
      location: { latitude: 0, longitude: 0, altitude: null },
      observedAt: "2026-12-13T12:00:00.000Z",
      ttlSec: 300,
      courseDeg: 0,
      speedMps: 10,
    });
    const aisAt45 = deadReckonExternalContact(aisLong, obsMs + 45_000);
    const aisAt60 = deadReckonExternalContact(aisLong, obsMs + 60_000);
    const aisAt180 = deadReckonExternalContact(aisLong, obsMs + 180_000);
    const aisPastTtl = deadReckonExternalContact(aisLong, obsMs + 360_000);
    expect(aisAt45.dtSec).toBe(45);
    expect(aisAt60.dtSec).toBe(60);
    expect(aisAt180.dtSec).toBe(60);
    expect(aisAt180.location).toEqual(aisAt60.location);
    expect(aisAt180.location!.latitude).toBeCloseTo(600 / 110_574.276, 6);
    expect(aisAt180.freshness.status).toBe("live");
    expect(aisPastTtl.dtSec).toBe(60);
    expect(aisPastTtl.location).toEqual(aisAt60.location);
    expect(aisPastTtl.freshness.status).toBe("stale");

    // 3. Non-responder csapi-system caps at 30 s; wire-ingested responders and markers
    // NEVER extrapolate regardless of category (csapi-system, air-traffic, maritime-ais)
    // or whether typed via cop.contact.type or cop.marker.type.
    const csapiMoving = makeAirTrafficContact({
      category: "csapi-system",
      contactType: "csapi-system",
      source: "semconnect-local",
      provenanceNetwork: null,
      ttlSec: 120,
      courseDeg: 90,
      speedMps: 10,
    });
    expect(deadReckonExternalContact(csapiMoving, obsMs + 20_000).dtSec).toBe(
      20,
    );
    expect(deadReckonExternalContact(csapiMoving, obsMs + 90_000).dtSec).toBe(
      30,
    );

    // Drive real createSkgStore().ingestRawFrame parsing (initial snapshot + live update + poisoned).
    const wireStore = createSkgStore();
    const wireCases: Array<{
      label: string;
      id: string;
      category: CopContactCategory;
      typePredicates: Array<{ predicate: string; value: string }>;
      provenanceNetwork?: string;
    }> = [
      {
        label: "non-TAK csapi-system with cop.contact.type=responder",
        id: "boxbotix.bbops.situational.cop.contact.csapi-resp-0001",
        category: "csapi-system",
        typePredicates: [{ predicate: "cop.contact.type", value: "responder" }],
      },
      {
        label: "non-TAK air-traffic with cop.contact.type=responder",
        id: "boxbotix.bbops.situational.cop.contact.air-resp-0002",
        category: "air-traffic",
        typePredicates: [{ predicate: "cop.contact.type", value: "responder" }],
      },
      {
        label: "non-TAK maritime-ais with cop.contact.type=responder",
        id: "boxbotix.bbops.situational.cop.contact.ais-resp-0003",
        category: "maritime-ais",
        typePredicates: [{ predicate: "cop.contact.type", value: "responder" }],
      },
      {
        label: "non-TAK csapi-system with cop.contact.type=marker",
        id: "boxbotix.bbops.situational.cop.contact.csapi-mark-0004",
        category: "csapi-system",
        typePredicates: [{ predicate: "cop.contact.type", value: "marker" }],
      },
      {
        label: "non-TAK csapi-system with cop.marker.type=responder",
        id: "boxbotix.bbops.situational.cop.contact.mkr-resp-0005",
        category: "csapi-system",
        typePredicates: [{ predicate: "cop.marker.type", value: "responder" }],
      },
      {
        label: "non-TAK air-traffic with cop.marker.type=marker",
        id: "boxbotix.bbops.situational.cop.contact.mkr-mark-0006",
        category: "air-traffic",
        typePredicates: [{ predicate: "cop.marker.type", value: "marker" }],
      },
      {
        label:
          "non-TAK air-traffic with custom cop.contact.type + cop.marker.type=responder",
        id: "boxbotix.bbops.situational.cop.contact.both-resp-0007",
        category: "air-traffic",
        typePredicates: [
          { predicate: "cop.contact.type", value: "custom-unit" },
          { predicate: "cop.marker.type", value: "responder" },
        ],
      },
      {
        label: "TAK air-traffic responder",
        id: "boxbotix.bbops.situational.cop.contact.tak-resp-0008",
        category: "air-traffic",
        typePredicates: [{ predicate: "cop.contact.type", value: "responder" }],
        provenanceNetwork: "tak:lab",
      },
    ];

    for (let i = 0; i < wireCases.length; i += 1) {
      const wc = wireCases[i]!;
      const triples = [
        makeTriple(wc.id, "cop.contact.category", wc.category),
        ...wc.typePredicates.map((tp) =>
          makeTriple(wc.id, tp.predicate, tp.value),
        ),
        makeTriple(
          wc.id,
          "cop.source.provider",
          wc.provenanceNetwork ?? "csapi-ems",
        ),
        makeTriple(wc.id, "cop.source.observedat", "2026-12-13T12:00:00.000Z"),
        makeTriple(wc.id, "cop.source.ttlsec", 120),
        makeTriple(wc.id, "cop.kinematics.course", 90),
        makeTriple(wc.id, "cop.kinematics.speedmps", 15),
        makeTriple(wc.id, "geo.location.latitude", 37.75),
        makeTriple(wc.id, "geo.location.longitude", -122.4),
        makeTriple(wc.id, "dc.terms.title", wc.label),
      ];
      if (wc.provenanceNetwork) {
        triples.push(
          makeTriple(wc.id, "cop.provenance.network", wc.provenanceNetwork),
        );
      }
      wireStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: wc.id,
          revision: i + 1,
          payload: {
            id: wc.id,
            updated_at: "2026-12-13T12:00:00.000Z",
            triples,
          },
        }),
      );
    }
    wireStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: wireCases.length,
      }),
    );

    for (const wc of wireCases) {
      const entity = wireStore.getEntity(wc.id);
      expect(entity?.kind, wc.label).toBe("external-contact");
      if (!entity || entity.kind !== "external-contact") {
        continue;
      }
      expect(entity.category, wc.label).toBe(wc.category);
      const dr = deadReckonExternalContact(entity, obsMs + 15_000);
      expect(dr.extrapolated, wc.label).toBe(false);
      expect(dr.dtSec, wc.label).toBe(0);
      expect(dr.location, wc.label).toEqual({
        latitude: 37.75,
        longitude: -122.4,
        altitude: null,
      });
    }

    // Live post-synced put reclassifying a moving csapi-system to responder stops extrapolation,
    // and a subsequent poisoned frame preserves non-extrapolation.
    const liveId = "boxbotix.bbops.situational.cop.contact.csapi-live-0009";
    wireStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: liveId,
        revision: 20,
        payload: {
          id: liveId,
          updated_at: "2026-12-13T12:00:00.000Z",
          triples: [
            makeTriple(liveId, "cop.contact.category", "csapi-system"),
            makeTriple(liveId, "cop.source.provider", "csapi-ems"),
            makeTriple(
              liveId,
              "cop.source.observedat",
              "2026-12-13T12:00:00.000Z",
            ),
            makeTriple(liveId, "cop.source.ttlsec", 120),
            makeTriple(liveId, "cop.kinematics.course", 90),
            makeTriple(liveId, "cop.kinematics.speedmps", 15),
            makeTriple(liveId, "geo.location.latitude", 37.75),
            makeTriple(liveId, "geo.location.longitude", -122.4),
          ],
        },
      }),
    );
    const liveBefore = wireStore.getEntity(liveId);
    expect(liveBefore?.kind).toBe("external-contact");
    if (liveBefore?.kind === "external-contact") {
      expect(deadReckonExternalContact(liveBefore, obsMs + 15_000).dtSec).toBe(
        15,
      );
    }
    wireStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: liveId,
        revision: 21,
        payload: {
          id: liveId,
          updated_at: "2026-12-13T12:00:01.000Z",
          triples: [
            makeTriple(liveId, "cop.contact.category", "csapi-system"),
            makeTriple(liveId, "cop.contact.type", "responder"),
            makeTriple(liveId, "cop.source.provider", "csapi-ems"),
            makeTriple(
              liveId,
              "cop.source.observedat",
              "2026-12-13T12:00:00.000Z",
            ),
            makeTriple(liveId, "cop.source.ttlsec", 120),
            makeTriple(liveId, "cop.kinematics.course", 90),
            makeTriple(liveId, "cop.kinematics.speedmps", 15),
            makeTriple(liveId, "geo.location.latitude", 37.75),
            makeTriple(liveId, "geo.location.longitude", -122.4),
          ],
        },
      }),
    );
    const liveAfter = wireStore.getEntity(liveId);
    expect(liveAfter?.kind).toBe("external-contact");
    if (liveAfter?.kind === "external-contact") {
      const dr = deadReckonExternalContact(liveAfter, obsMs + 15_000);
      expect(dr.extrapolated).toBe(false);
      expect(dr.dtSec).toBe(0);
    }
    wireStore.ingestRawFrame(
      JSON.stringify({
        type: "poisoned",
        bucket: "ENTITY_STATES",
        key: liveId,
        revision: 22,
        error: "corrupt kv frame",
      }),
    );
    const livePoisoned = wireStore.getEntity(liveId);
    expect(livePoisoned?.kind).toBe("external-contact");
    if (livePoisoned?.kind === "external-contact") {
      const dr = deadReckonExternalContact(livePoisoned, obsMs + 15_000);
      expect(dr.extrapolated).toBe(false);
      expect(dr.dtSec).toBe(0);
    }

    // Entity-ID-typed responders and markers (sixParts[3]==="cop" and legacy sixParts[2]==="cop")
    // NEVER extrapolate across staged snapshot, live updates (csapi-system, air-traffic, maritime-ais),
    // or poisoned-retained state, while keeping display contactType independent (e.g. "landing-zone")
    // and keeping an ordinary moving contact (.cop.contact.) extrapolating as positive control.
    const idKindStore = createSkgStore();
    const idKindStagedCases: Array<{
      label: string;
      id: string;
      category: CopContactCategory;
      explicitType?: string;
      wantDisplayType: string;
    }> = [
      {
        label:
          "staged ID responder bravo2 with csapi-system and no type predicate",
        id: "boxbotix.local.tak.cop.responder.bravo2",
        category: "csapi-system",
        wantDisplayType: "csapi-system",
      },
      {
        label: "staged ID marker lz1 with landing-zone type and csapi-system",
        id: "boxbotix.local.ogc.cop.marker.lz1",
        category: "csapi-system",
        explicitType: "landing-zone",
        wantDisplayType: "landing-zone",
      },
      {
        label:
          "staged legacy sixParts[2]=cop responder alpha1 with csapi-system",
        id: "boxbotix.local.cop.ground.responder.alpha1",
        category: "csapi-system",
        wantDisplayType: "csapi-system",
      },
      {
        label:
          "staged legacy sixParts[2]=cop marker lz2 with custom display type",
        id: "boxbotix.local.cop.ground.marker.lz2",
        category: "air-traffic",
        explicitType: "drop-zone",
        wantDisplayType: "drop-zone",
      },
    ];
    const positiveControlId =
      "boxbotix.bbops.situational.cop.contact.move-ctrl-0001";

    const buildMovingContactTriples = (
      id: string,
      category: CopContactCategory,
      explicitType?: string,
    ) => {
      const t = [
        makeTriple(id, "cop.contact.category", category),
        makeTriple(id, "cop.source.provider", "csapi-ems"),
        makeTriple(id, "cop.source.observedat", "2026-12-13T12:00:00.000Z"),
        makeTriple(id, "cop.source.ttlsec", 120),
        makeTriple(id, "cop.kinematics.course", 90),
        makeTriple(id, "cop.kinematics.speedmps", 15),
        makeTriple(id, "geo.location.latitude", 37.75),
        makeTriple(id, "geo.location.longitude", -122.4),
        makeTriple(id, "dc.terms.title", id),
      ];
      if (explicitType) {
        t.push(makeTriple(id, "cop.contact.type", explicitType));
      }
      return t;
    };

    let rev = 1;
    for (const ic of idKindStagedCases) {
      idKindStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: ic.id,
          revision: rev++,
          payload: {
            id: ic.id,
            updated_at: "2026-12-13T12:00:00.000Z",
            triples: buildMovingContactTriples(
              ic.id,
              ic.category,
              ic.explicitType,
            ),
          },
        }),
      );
    }
    idKindStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: positiveControlId,
        revision: rev++,
        payload: {
          id: positiveControlId,
          updated_at: "2026-12-13T12:00:00.000Z",
          triples: buildMovingContactTriples(positiveControlId, "csapi-system"),
        },
      }),
    );
    idKindStore.ingestRawFrame(
      JSON.stringify({
        type: "synced",
        bucket: "ENTITY_STATES",
        revision: rev,
      }),
    );

    // Positive control extrapolates 15 s eastward from -122.4.
    const posCtrl = idKindStore.getEntity(positiveControlId);
    expect(posCtrl?.kind).toBe("external-contact");
    if (posCtrl?.kind === "external-contact") {
      const dr = deadReckonExternalContact(posCtrl, obsMs + 15_000);
      expect(dr.extrapolated).toBe(true);
      expect(dr.dtSec).toBe(15);
      expect(dr.location!.longitude).toBeGreaterThan(-122.4);
    }

    // Staged snapshot assertions for ID-typed responders/markers.
    for (const ic of idKindStagedCases) {
      const entity = idKindStore.getEntity(ic.id);
      expect(entity?.kind, ic.label).toBe("external-contact");
      if (entity?.kind !== "external-contact") {
        continue;
      }
      expect(entity.contactType, ic.label).toBe(ic.wantDisplayType);
      const dr = deadReckonExternalContact(entity, obsMs + 15_000);
      expect(dr.extrapolated, ic.label).toBe(false);
      expect(dr.dtSec, ic.label).toBe(0);
      expect(dr.location, ic.label).toEqual({
        latitude: 37.75,
        longitude: -122.4,
        altitude: null,
      });
    }

    // Live-update path across all 3 allowlisted moving categories + poisoned-retained state.
    for (const cat of [
      "csapi-system",
      "air-traffic",
      "maritime-ais",
    ] as const) {
      for (const ic of idKindStagedCases.slice(0, 2)) {
        idKindStore.ingestRawFrame(
          JSON.stringify({
            type: "put",
            bucket: "ENTITY_STATES",
            key: ic.id,
            revision: rev++,
            payload: {
              id: ic.id,
              updated_at: "2026-12-13T12:00:01.000Z",
              triples: buildMovingContactTriples(ic.id, cat, ic.explicitType),
            },
          }),
        );
        const liveEnt = idKindStore.getEntity(ic.id);
        expect(liveEnt?.kind, `live ${ic.id} (${cat})`).toBe(
          "external-contact",
        );
        if (liveEnt?.kind === "external-contact") {
          if (ic.explicitType) {
            expect(liveEnt.contactType, `live display ${ic.id} (${cat})`).toBe(
              ic.explicitType,
            );
          }
          const dr = deadReckonExternalContact(liveEnt, obsMs + 15_000);
          expect(dr.extrapolated, `live ${ic.id} (${cat})`).toBe(false);
          expect(dr.dtSec, `live ${ic.id} (${cat})`).toBe(0);
          expect(dr.location, `live ${ic.id} (${cat})`).toEqual({
            latitude: 37.75,
            longitude: -122.4,
            altitude: null,
          });
        }
      }
    }

    for (const ic of idKindStagedCases.slice(0, 2)) {
      idKindStore.ingestRawFrame(
        JSON.stringify({
          type: "poisoned",
          bucket: "ENTITY_STATES",
          key: ic.id,
          revision: rev++,
          error: "corrupt kv frame",
        }),
      );
      const poisEnt = idKindStore.getEntity(ic.id);
      expect(poisEnt?.kind, `poisoned ${ic.id}`).toBe("external-contact");
      if (poisEnt?.kind === "external-contact") {
        if (ic.explicitType) {
          expect(poisEnt.contactType, `poisoned display ${ic.id}`).toBe(
            ic.explicitType,
          );
        }
        const dr = deadReckonExternalContact(poisEnt, obsMs + 15_000);
        expect(dr.extrapolated, `poisoned ${ic.id}`).toBe(false);
        expect(dr.dtSec, `poisoned ${ic.id}`).toBe(0);
        expect(dr.location, `poisoned ${ic.id}`).toEqual({
          latitude: 37.75,
          longitude: -122.4,
          altitude: null,
        });
      }
    }

    const nonExtrapolatingCases: Array<{
      label: string;
      contact: ExternalContactEntityState;
    }> = [
      {
        label: "untyped contact (category null)",
        contact: makeAirTrafficContact({
          category: null,
          contactType: "custom-track",
          source: "generic-feed",
          provenanceNetwork: null,
          ttlSec: 120,
          courseDeg: 90,
          speedMps: 25,
        }),
      },
      {
        label: "static geofence",
        contact: makeAirTrafficContact({
          category: "geofence",
          contactType: "geofence",
          ttlSec: 120,
          courseDeg: 90,
          speedMps: 25,
        }),
      },
      {
        label: "static infrastructure",
        contact: makeAirTrafficContact({
          category: "infrastructure",
          contactType: "infrastructure",
          ttlSec: 120,
          courseDeg: 90,
          speedMps: 25,
        }),
      },
      {
        label: "static camera-sensor",
        contact: makeAirTrafficContact({
          category: "camera-sensor",
          contactType: "camera-sensor",
          ttlSec: 120,
          courseDeg: 90,
          speedMps: 25,
        }),
      },
      {
        label: "weather-cell",
        contact: makeAirTrafficContact({
          category: "weather-cell",
          contactType: "weather-cell",
          ttlSec: 300,
          courseDeg: 75,
          speedMps: 12,
        }),
      },
    ];

    for (const tc of nonExtrapolatingCases) {
      const dr = deadReckonExternalContact(tc.contact, obsMs + 15_000);
      expect(dr.extrapolated, tc.label).toBe(false);
      expect(dr.dtSec, tc.label).toBe(0);
      expect(dr.location, tc.label).toEqual(tc.contact.location);
    }

    // 4. AuthorityBanner continues showing source and freshness without authority badges
    // both while horizon-held ("live") and once past TTL ("stale").
    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(AuthorityBanner, {
      target: host,
      props: {
        entity: airLong,
        freshnessContext: {
          nowMs: obsMs + 120_000,
          telemetryStatus: "connected",
          graphStatus: "connected",
          graphSynced: true,
        },
      },
    });
    flushSync();
    expect(host.textContent).toContain("adsb-local");
    expect(host.textContent).toContain("feed: live");
    expect(
      host.querySelector('[data-testid="contact-stale-badge"]'),
    ).toBeNull();
    expect(host.querySelector('[data-testid="authority-badge"]')).toBeNull();
    expect(host.querySelector('[data-testid="armed-badge"]')).toBeNull();
    unmount(app);
    host.remove();
  });
});
