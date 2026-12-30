// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { describe, expect, it } from "vitest";
import type { GeoCoord } from "../director/annotations";
import { llaToLocalNed, localNedToLla } from "../viewport/ned-grid";
import {
  SURVEY_WIRE_TOLERANCE_M,
  type MissionWaypoint,
  generateConvexLawnmower,
} from "./survey";

const TEST_ORIGIN: readonly [number, number, number] = [37.7749, -122.4194, 0];

interface Pt2 {
  readonly north: number;
  readonly east: number;
}

function nedPolygonToGeo(
  pts: readonly Pt2[],
  origin: readonly [number, number, number] = TEST_ORIGIN,
): GeoCoord[] {
  return pts.map((p) => {
    const lla = localNedToLla([p.north, p.east, 0], origin);
    if (!lla) {
      throw new Error("failed to convert local NED fixture to LLA");
    }
    return { lat: lla[0], lon: lla[1] };
  });
}

function waypointsToLocalPts(
  waypoints: readonly MissionWaypoint[],
  origin: readonly [number, number, number],
): Pt2[] {
  return waypoints.map((wp) => {
    const ned = llaToLocalNed([wp.lat_e7 / 1e7, wp.lon_e7 / 1e7, 0], origin);
    if (!ned) {
      throw new Error("failed to project waypoint to local NED");
    }
    return { north: ned[0], east: ned[1] };
  });
}

/**
 * Independent test-owned 2D geometry oracle (hand-derived point-to-finite-segment
 * Euclidean distance and signed half-plane containment) used to evaluate full
 * finite-route swath coverage and interior containment without sharing any
 * production helper from survey.ts.
 */
function oracleCrossEN(a: Pt2, b: Pt2): number {
  return a.east * b.north - a.north * b.east;
}

function oracleOrientCCW(poly: readonly Pt2[]): Pt2[] {
  let area2 = 0;
  for (let i = 0; i < poly.length; i += 1) {
    const a = poly[i]!;
    const b = poly[(i + 1) % poly.length]!;
    area2 += a.east * b.north - b.east * a.north;
  }
  return area2 >= 0 ? [...poly] : [...poly].reverse();
}

function oraclePointInsideConvex(
  pt: Pt2,
  polyCCW: readonly Pt2[],
  tolM = 1e-6,
): boolean {
  for (let i = 0; i < polyCCW.length; i += 1) {
    const a = polyCCW[i]!;
    const b = polyCCW[(i + 1) % polyCCW.length]!;
    const edge: Pt2 = { north: b.north - a.north, east: b.east - a.east };
    const len = Math.hypot(edge.north, edge.east);
    const signed =
      oracleCrossEN(edge, {
        north: pt.north - a.north,
        east: pt.east - a.east,
      }) / Math.max(len, 1e-12);
    if (signed < -tolM) {
      return false;
    }
  }
  return true;
}

function oraclePointToFinitePolylineDistanceM(
  pt: Pt2,
  route: readonly Pt2[],
): number {
  if (route.length === 0) {
    return Number.POSITIVE_INFINITY;
  }
  if (route.length === 1) {
    return Math.hypot(pt.north - route[0]!.north, pt.east - route[0]!.east);
  }
  let best = Number.POSITIVE_INFINITY;
  for (let i = 0; i + 1 < route.length; i += 1) {
    const a = route[i]!;
    const b = route[i + 1]!;
    const dn = b.north - a.north;
    const de = b.east - a.east;
    const lenSq = dn * dn + de * de;
    let dist: number;
    if (lenSq === 0) {
      dist = Math.hypot(pt.north - a.north, pt.east - a.east);
    } else {
      const u = Math.max(
        0,
        Math.min(
          1,
          ((pt.north - a.north) * dn + (pt.east - a.east) * de) / lenSq,
        ),
      );
      const qn = a.north + u * dn;
      const qe = a.east + u * de;
      dist = Math.hypot(pt.north - qn, pt.east - qe);
    }
    if (dist < best) {
      best = dist;
    }
  }
  return best;
}

/**
 * Exact 1D capsule-boundary root finder along a polygon edge `a -> b`:
 * collects `t in [0, 1]` where the edge crosses any disk of radius `checkRadiusM`
 * around a route vertex or any parallel `+/-checkRadiusM` strip boundary of a
 * route segment, then tests every sorted sub-interval endpoint & midpoint so
 * narrow boundary coverage gaps cannot slip between uniform samples.
 */
function oracleExactEdgeCriticalTs(
  a: Pt2,
  b: Pt2,
  route: readonly Pt2[],
  checkRadiusM: number,
): number[] {
  const ts: number[] = [0, 1];
  const dn = b.north - a.north;
  const de = b.east - a.east;
  const lenSq = dn * dn + de * de;
  if (lenSq <= 1e-18 || route.length === 0) {
    return ts;
  }

  for (const w of route) {
    const rn = a.north - w.north;
    const re = a.east - w.east;
    const halfB = rn * dn + re * de;
    const c = rn * rn + re * re - checkRadiusM * checkRadiusM;
    const disc = halfB * halfB - lenSq * c;
    if (disc >= 0) {
      const root = Math.sqrt(disc);
      for (const cand of [(-halfB - root) / lenSq, (-halfB + root) / lenSq]) {
        if (cand >= 0 && cand <= 1) {
          ts.push(cand);
        }
      }
    }
  }

  for (let i = 0; i + 1 < route.length; i += 1) {
    const p = route[i]!;
    const q = route[i + 1]!;
    const sn = q.north - p.north;
    const se = q.east - p.east;
    const sLen = Math.hypot(sn, se);
    if (sLen <= 1e-12) continue;
    const nn = -se / sLen;
    const ne = sn / sLen;
    const baseOff = (a.north - p.north) * nn + (a.east - p.east) * ne;
    const slopeOff = dn * nn + de * ne;
    if (Math.abs(slopeOff) > 1e-12) {
      for (const target of [-checkRadiusM, checkRadiusM]) {
        const cand = (target - baseOff) / slopeOff;
        if (cand >= 0 && cand <= 1) {
          ts.push(cand);
        }
      }
    }
  }

  ts.sort((x, y) => x - y);
  const out: number[] = [];
  for (let i = 0; i < ts.length; i += 1) {
    out.push(ts[i]!);
    if (i + 1 < ts.length) {
      out.push((ts[i]! + ts[i + 1]!) * 0.5);
    }
  }
  return out;
}

/**
 * Evaluates exact 1D capsule-crossing intervals + dense samples along every
 * polygon edge alongside barycentric triangle interior points across `polyCCW`
 * to measure the worst-case distance from any point of the polygon to the
 * finite route polyline.
 */
function oracleMaxUncoveredDistanceM(
  polyCCW: readonly Pt2[],
  route: readonly Pt2[],
  barySteps = 22,
  checkRadiusM?: number,
): number {
  let maxDist = 0;
  for (const v of polyCCW) {
    maxDist = Math.max(maxDist, oraclePointToFinitePolylineDistanceM(v, route));
  }
  for (let i = 0; i < polyCCW.length; i += 1) {
    const a = polyCCW[i]!;
    const b = polyCCW[(i + 1) % polyCCW.length]!;
    for (let s = 1; s < 40; s += 1) {
      const t = s / 40;
      const p: Pt2 = {
        north: a.north + (b.north - a.north) * t,
        east: a.east + (b.east - a.east) * t,
      };
      maxDist = Math.max(
        maxDist,
        oraclePointToFinitePolylineDistanceM(p, route),
      );
    }
    if (checkRadiusM !== undefined && checkRadiusM > 0) {
      for (const t of oracleExactEdgeCriticalTs(a, b, route, checkRadiusM)) {
        const p: Pt2 = {
          north: a.north + (b.north - a.north) * t,
          east: a.east + (b.east - a.east) * t,
        };
        maxDist = Math.max(
          maxDist,
          oraclePointToFinitePolylineDistanceM(p, route),
        );
      }
    }
  }
  const p0 = polyCCW[0]!;
  for (let tri = 1; tri + 1 < polyCCW.length; tri += 1) {
    const p1 = polyCCW[tri]!;
    const p2 = polyCCW[tri + 1]!;
    for (let i = 0; i <= barySteps; i += 1) {
      for (let j = 0; i + j <= barySteps; j += 1) {
        const u = i / barySteps;
        const v = j / barySteps;
        const w = 1 - u - v;
        const pt: Pt2 = {
          north: w * p0.north + u * p1.north + v * p2.north,
          east: w * p0.east + u * p1.east + v * p2.east,
        };
        maxDist = Math.max(
          maxDist,
          oraclePointToFinitePolylineDistanceM(pt, route),
        );
      }
    }
  }
  return maxDist;
}

/**
 * Deterministic xorshift32 PRNG for reproducible property-based convex polygon generation.
 */
function createPrng(seed: number): () => number {
  let s = seed | 0 || 1;
  return () => {
    s ^= s << 13;
    s ^= s >>> 17;
    s ^= s << 5;
    return (s >>> 0) / 4_294_967_296;
  };
}

describe("generateConvexLawnmower", () => {
  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("covers the acute right triangle (0,0),(100,0),(0,20) at heading 0 deg and 10 m spacing within half-swath of the final quantized polyline", () => {
    const triNed: readonly Pt2[] = [
      { north: 0, east: 0 },
      { north: 100, east: 0 },
      { north: 0, east: 20 },
    ];
    const res = generateConvexLawnmower({
      vertices: nedPolygonToGeo(triNed),
      spacingM: 10,
      headingDeg: 0,
    });
    expect(res.ok).toBe(true);
    if (!res.ok) return;

    expect(res.trackCount).toBe(2);
    expect(res.includesBoundaryCircuit).toBe(true);
    expect(res.waypoints.length).toBeGreaterThanOrEqual(6);
    expect(res.waypoints.length).toBeLessThanOrEqual(128);

    // Project both polygon and quantized degE7 waypoints in the generator's local plane.
    const polyInOrigin = oracleOrientCCW(
      nedPolygonToGeo(triNed).map((g) => {
        const ned = llaToLocalNed([g.lat, g.lon, 0], res.originLla)!;
        return { north: ned[0], east: ned[1] };
      }),
    );
    const routePts = waypointsToLocalPts(res.waypoints, res.originLla);

    // Every quantized waypoint (and by convexity every segment) lies inside the triangle.
    for (const pt of routePts) {
      expect(oraclePointInsideConvex(pt, polyInOrigin, 0)).toBe(true);
    }

    // Specifically check the acute northern tip (100, 0) that centered passes at East 5 and 15 miss by >= 25 m without boundary coverage.
    const tipInOrigin = llaToLocalNed(
      localNedToLla([100, 0, 0], TEST_ORIGIN)!,
      res.originLla,
    )!;
    const tipDistM = oraclePointToFinitePolylineDistanceM(
      { north: tipInOrigin[0], east: tipInOrigin[1] },
      routePts,
    );
    expect(tipDistM).toBeLessThanOrEqual(5 + SURVEY_WIRE_TOLERANCE_M);

    // Full triangle area coverage against independent dense point-to-finite-segment oracle.
    const maxUncoveredM = oracleMaxUncoveredDistanceM(
      polyInOrigin,
      routePts,
      32,
    );
    expect(maxUncoveredM).toBeLessThanOrEqual(5 + SURVEY_WIRE_TOLERANCE_M);
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("keeps heading-aligned rectangles free of unneeded boundary circuits while honoring exact centered track spacing", () => {
    const rectNed: readonly Pt2[] = [
      { north: -20, east: -14.9 },
      { north: 20, east: -14.9 },
      { north: 20, east: 14.9 },
      { north: -20, east: 14.9 },
    ];
    // Closing duplicate + redundant forward-collinear midpoint on the western edge.
    const withRedundant: readonly Pt2[] = [
      rectNed[0]!,
      { north: 0, east: -14.9 },
      rectNed[1]!,
      rectNed[2]!,
      rectNed[3]!,
      rectNed[0]!,
    ];
    const res = generateConvexLawnmower({
      vertices: nedPolygonToGeo(withRedundant),
      spacingM: 10,
      headingDeg: 0,
    });
    expect(res.ok).toBe(true);
    if (!res.ok) return;

    // Cross-track width = 29.8 m, spacing = 10 m => 3 centered tracks at East -10, 0, +10 (6 waypoints, no boundary circuit needed).
    expect(res.trackCount).toBe(3);
    expect(res.includesBoundaryCircuit).toBe(false);
    expect(res.waypoints.length).toBe(6);

    const routePts = waypointsToLocalPts(res.waypoints, res.originLla);
    const polyInOrigin = oracleOrientCCW(
      nedPolygonToGeo(rectNed).map((g) => {
        const ned = llaToLocalNed([g.lat, g.lon, 0], res.originLla)!;
        return { north: ned[0], east: ned[1] };
      }),
    );
    for (const pt of routePts) {
      expect(oraclePointInsideConvex(pt, polyInOrigin, 0)).toBe(true);
    }

    // Check boustrophedon alternation and 10 m spacing between track 0, 1, and 2.
    expect(routePts[1]!.north - routePts[0]!.north).toBeGreaterThan(39.9);
    expect(routePts[2]!.north - routePts[3]!.north).toBeGreaterThan(39.9);
    expect(routePts[5]!.north - routePts[4]!.north).toBeGreaterThan(39.9);
    expect(Math.abs(routePts[2]!.east - routePts[0]!.east - 10)).toBeLessThan(
      SURVEY_WIRE_TOLERANCE_M,
    );
    expect(Math.abs(routePts[4]!.east - routePts[2]!.east - 10)).toBeLessThan(
      SURVEY_WIRE_TOLERANCE_M,
    );

    const maxUncoveredM = oracleMaxUncoveredDistanceM(
      polyInOrigin,
      routePts,
      28,
    );
    expect(maxUncoveredM).toBeLessThanOrEqual(5 + SURVEY_WIRE_TOLERANCE_M);
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("satisfies interior containment, contract bounds, and half-swath finite-polyline coverage across 120 generated convex polygons including acute triangles and antimeridian crossings", () => {
    const rand = createPrng(0x51a7e165);
    const origins: ReadonlyArray<readonly [number, number, number]> = [
      [37.7749, -122.4194, 0],
      [-33.8568, 151.2153, 0],
      [0.0012, 179.9996, 0], // Straddles the +-180 deg antimeridian!
      [64.1466, -21.9426, 0],
    ];

    let boundaryCircuitActivated = 0;
    let passesOnlyActivated = 0;

    for (let trial = 0; trial < 150; trial += 1) {
      const origin = origins[trial % origins.length]!;
      const vertexCount = 3 + (trial % 8); // 3..10 vertices
      const angles: number[] = [];
      for (let k = 0; k < vertexCount; k += 1) {
        // Mix uniform angles with clustered acute triangles every 5th trial.
        if (vertexCount === 3 && trial % 5 === 0) {
          angles.push(
            k === 0
              ? 0
              : k === 1
                ? 0.14 + rand() * 0.12
                : Math.PI * (0.65 + rand() * 0.4),
          );
        } else {
          angles.push(rand() * Math.PI * 2);
        }
      }
      angles.sort((a, b) => a - b);
      // Ensure distinct sorted angles.
      let minGap = Number.POSITIVE_INFINITY;
      for (let k = 0; k < angles.length; k += 1) {
        const next =
          k + 1 < angles.length ? angles[k + 1]! : angles[0]! + Math.PI * 2;
        minGap = Math.min(minGap, next - angles[k]!);
      }
      if (minGap < 0.08) {
        continue;
      }

      const radiusN = 12 + rand() * 75;
      const radiusE = 10 + rand() * 65;
      let pts: Pt2[] = angles.map((ang) => ({
        north: Math.sin(ang) * radiusN,
        east: Math.cos(ang) * radiusE,
      }));
      // Reverse half of trials to exercise CW input normalization.
      if (trial % 2 === 1) {
        pts = pts.reverse();
      }

      const spacingM = 8 + rand() * 24;
      const headingDeg = rand() * 720 - 180;
      const geoVertices = nedPolygonToGeo(pts, origin);

      const res = generateConvexLawnmower({
        vertices: geoVertices,
        spacingM,
        headingDeg,
      });
      expect(res.ok).toBe(true);
      if (!res.ok) continue;

      if (res.includesBoundaryCircuit) {
        boundaryCircuitActivated += 1;
      } else {
        passesOnlyActivated += 1;
      }

      expect(res.waypoints.length).toBeGreaterThanOrEqual(1);
      expect(res.waypoints.length).toBeLessThanOrEqual(128);

      // Verify 0xB1 wire contract fields on every emitted waypoint.
      res.waypoints.forEach((wp, idx) => {
        expect(wp.seq).toBe(idx);
        expect(wp.frame).toBe("global-relative-alt-int");
        expect(Number.isInteger(wp.lat_e7)).toBe(true);
        expect(Number.isInteger(wp.lon_e7)).toBe(true);
        expect(wp.lat_e7).toBeGreaterThanOrEqual(-900_000_000);
        expect(wp.lat_e7).toBeLessThanOrEqual(900_000_000);
        expect(wp.lon_e7).toBeGreaterThanOrEqual(-1_800_000_000);
        expect(wp.lon_e7).toBeLessThanOrEqual(1_800_000_000);
        expect(wp.alt_m).toBe(0);
        expect(wp.accept_radius_m).toBe(0);
        expect(wp.yaw_deg).toBeNull();
      });

      const polyInOrigin = oracleOrientCCW(
        geoVertices.map((g) => {
          const ned = llaToLocalNed([g.lat, g.lon, 0], res.originLla)!;
          return { north: ned[0], east: ned[1] };
        }),
      );
      const routePts = waypointsToLocalPts(res.waypoints, res.originLla);

      for (const pt of routePts) {
        expect(oraclePointInsideConvex(pt, polyInOrigin, 0)).toBe(true);
      }

      const maxUncoveredM = oracleMaxUncoveredDistanceM(
        polyInOrigin,
        routePts,
        20,
        spacingM * 0.5 + SURVEY_WIRE_TOLERANCE_M,
      );
      expect(maxUncoveredM).toBeLessThanOrEqual(
        spacingM * 0.5 + SURVEY_WIRE_TOLERANCE_M,
      );
    }

    expect(passesOnlyActivated).toBeGreaterThan(10);
    expect(boundaryCircuitActivated).toBeGreaterThan(10);
    expect(passesOnlyActivated + boundaryCircuitActivated).toBeGreaterThan(95);
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("fails closed on reversal spikes, concave polygons, self-intersecting stars, zero-area lines, invalid parameters, infeasible sub-lattice needles, and >128-waypoint plans", () => {
    // 1. 180-degree reversal spike on an otherwise convex square MUST be rejected, never stripped.
    const reversalSpike = nedPolygonToGeo([
      { north: 0, east: 0 },
      { north: 20, east: 0 },
      { north: 35, east: 0 }, // projects out
      { north: 20, east: 0 }, // 180-deg reversal back!
      { north: 20, east: 20 },
      { north: 0, east: 20 },
    ]);
    const spikeRes = generateConvexLawnmower({
      vertices: reversalSpike,
      spacingM: 8,
      headingDeg: 0,
    });
    expect(spikeRes).toMatchObject({ ok: false, code: "non_convex_polygon" });

    // 2. Concave L-shaped / chevron polygon.
    const concave = nedPolygonToGeo([
      { north: 0, east: 0 },
      { north: 30, east: 0 },
      { north: 30, east: 30 },
      { north: 15, east: 10 }, // inward dent
      { north: 0, east: 30 },
    ]);
    expect(
      generateConvexLawnmower({
        vertices: concave,
        spacingM: 8,
        headingDeg: 45,
      }),
    ).toMatchObject({ ok: false, code: "non_convex_polygon" });

    // 3. Self-intersecting 5-point pentagram (all turns positive, turn sum = 4*pi != 2*pi).
    const pentagram: Pt2[] = [];
    for (const k of [0, 2, 4, 1, 3]) {
      const a = (k * 2 * Math.PI) / 5;
      pentagram.push({ north: Math.sin(a) * 25, east: Math.cos(a) * 25 });
    }
    expect(
      generateConvexLawnmower({
        vertices: nedPolygonToGeo(pentagram),
        spacingM: 10,
        headingDeg: 0,
      }),
    ).toMatchObject({ ok: false, code: "non_convex_polygon" });

    // 4. Collinear zero-area polygon.
    const collinear = nedPolygonToGeo([
      { north: 0, east: 0 },
      { north: 10, east: 10 },
      { north: 20, east: 20 },
    ]);
    expect(
      generateConvexLawnmower({
        vertices: collinear,
        spacingM: 5,
        headingDeg: 0,
      }),
    ).toMatchObject({ ok: false, code: "zero_area_polygon" });

    // 5. Too few vertices & invalid coordinates/parameters.
    expect(
      generateConvexLawnmower({
        vertices: nedPolygonToGeo([
          { north: 0, east: 0 },
          { north: 10, east: 0 },
        ]),
        spacingM: 5,
        headingDeg: 0,
      }),
    ).toMatchObject({ ok: false, code: "too_few_vertices" });
    expect(
      generateConvexLawnmower({
        vertices: [
          { lat: 95, lon: 0 },
          { lat: 0, lon: 0 },
          { lat: 0, lon: 1 },
        ],
        spacingM: 5,
        headingDeg: 0,
      }),
    ).toMatchObject({ ok: false, code: "invalid_coordinates" });
    expect(
      generateConvexLawnmower({
        vertices: nedPolygonToGeo([
          { north: 0, east: 0 },
          { north: 10, east: 0 },
          { north: 0, east: 10 },
        ]),
        spacingM: 0,
        headingDeg: 0,
      }),
    ).toMatchObject({ ok: false, code: "invalid_parameters" });

    // 6. Over-capacity (>128 waypoints) fails closed without truncating.
    const largeBox = nedPolygonToGeo([
      { north: 0, east: 0 },
      { north: 200, east: 0 },
      { north: 200, east: 200 },
      { north: 0, east: 200 },
    ]);
    expect(
      generateConvexLawnmower({
        vertices: largeBox,
        spacingM: 2, // 100 tracks => 200 waypoints > 128
        headingDeg: 0,
      }),
    ).toMatchObject({ ok: false, code: "too_many_waypoints" });

    // 7. Diagonal ultra-thin needle corner whose interior degE7 lattice cannot reach within s/2 + 0.03 m of the tip, plus a sub-lattice cell triangle containing zero degE7 points.
    const diagonalNeedle = nedPolygonToGeo([
      { north: 0, east: 0 },
      { north: 20, east: 11.42 }, // tilted across both lat_e7 and lon_e7 axes with ~0.03 deg apex
      { north: 0, east: 0.015 },
    ]);
    expect(
      generateConvexLawnmower({
        vertices: diagonalNeedle,
        spacingM: 0.8,
        headingDeg: 30,
      }),
    ).toMatchObject({ ok: false, code: "infeasible_coverage" });

    const subLatticeTriangle: GeoCoord[] = [
      { lat: 37.77490002, lon: -122.41940002 },
      { lat: 37.77490004, lon: -122.41940002 },
      { lat: 37.77490002, lon: -122.41940004 },
    ];
    expect(
      generateConvexLawnmower({
        vertices: subLatticeTriangle,
        spacingM: 1,
        headingDeg: 0,
      }),
    ).toMatchObject({ ok: false, code: "infeasible_coverage" });
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("closes sub-decimeter boundary gaps on slanted trapezoids without uncertified leaf cutoffs and completes 100-120 waypoint surveys without stalling 50 ms teleop leases", async () => {
    // 1. Slanted trapezoid at [0, 0, 0] with spacing = 1000 m where 2 centered passes alone leave
    //    t = 0.5000293254852295 along v0 -> v3 at 500.050097 m > 500.03 m.
    const eqOrigin: readonly [number, number, number] = [0, 0, 0];
    const trapezoidNed: readonly Pt2[] = [
      { north: 0, east: 0 },
      { north: 2000, east: 0 },
      { north: 2000, east: 1700 },
      { north: 33.15, east: 1700 },
    ];
    const trapGeo = nedPolygonToGeo(trapezoidNed, eqOrigin);
    const trapRes = generateConvexLawnmower({
      vertices: trapGeo,
      spacingM: 1000,
      headingDeg: 0,
    });
    expect(trapRes.ok).toBe(true);
    if (!trapRes.ok) return;

    expect(trapRes.includesBoundaryCircuit).toBe(true);
    const trapPolyInOrigin = trapGeo.map((g) => {
      const ned = llaToLocalNed([g.lat, g.lon, 0], trapRes.originLla)!;
      return { north: ned[0], east: ned[1] };
    });
    const trapRoutePts = waypointsToLocalPts(
      trapRes.waypoints,
      trapRes.originLla,
    );
    const v0 = trapPolyInOrigin[0]!;
    const v3 = trapPolyInOrigin[3]!;
    const tGap = 0.5000293254852295;
    const gapPoint: Pt2 = {
      north: v0.north + (v3.north - v0.north) * tGap,
      east: v0.east + (v3.east - v0.east) * tGap,
    };
    const limit1000 = 500 + SURVEY_WIRE_TOLERANCE_M;
    expect(
      oraclePointToFinitePolylineDistanceM(gapPoint, trapRoutePts),
    ).toBeLessThanOrEqual(limit1000);
    expect(
      oracleMaxUncoveredDistanceM(
        oracleOrientCCW(trapPolyInOrigin),
        trapRoutePts,
        28,
        limit1000,
      ),
    ).toBeLessThanOrEqual(limit1000);

    // 2. Near-capacity 500x499 m (100 waypoints) and 1000x599 m (120 waypoints) at 10 m spacing:
    //    must finish well inside a single 240 ms #84 teleop lease window so 50 ms renewals and
    //    immediate Hold / Escape / Pause dispatch never stall.
    let renewalCount = 0;
    let maxRenewalGapMs = 0;
    let lastTickMs = performance.now();
    const timer = setInterval(() => {
      const cur = performance.now();
      maxRenewalGapMs = Math.max(maxRenewalGapMs, cur - lastTickMs);
      lastTickMs = cur;
      renewalCount += 1;
    }, 20);

    try {
      for (const [northSpanM, eastSpanM, expectedWps] of [
        [500, 499, 100],
        [1000, 599, 120],
      ] as const) {
        const boxGeo = nedPolygonToGeo([
          { north: 0, east: 0 },
          { north: northSpanM, east: 0 },
          { north: northSpanM, east: eastSpanM },
          { north: 0, east: eastSpanM },
        ]);
        const t0 = performance.now();
        const res = generateConvexLawnmower({
          vertices: boxGeo,
          spacingM: 10,
          headingDeg: 0,
        });
        const elapsedMs = performance.now() - t0;

        expect(res.ok).toBe(true);
        if (!res.ok) continue;
        expect(res.waypoints).toHaveLength(expectedWps);
        expect(elapsedMs).toBeLessThan(120);

        const polyInOrigin = oracleOrientCCW(
          boxGeo.map((g) => {
            const ned = llaToLocalNed([g.lat, g.lon, 0], res.originLla)!;
            return { north: ned[0], east: ned[1] };
          }),
        );
        const routePts = waypointsToLocalPts(res.waypoints, res.originLla);
        for (const pt of routePts) {
          expect(oraclePointInsideConvex(pt, polyInOrigin, 0)).toBe(true);
        }
        expect(
          oracleMaxUncoveredDistanceM(
            polyInOrigin,
            routePts,
            18,
            5 + SURVEY_WIRE_TOLERANCE_M,
          ),
        ).toBeLessThanOrEqual(5 + SURVEY_WIRE_TOLERANCE_M);

        await new Promise((r) => setTimeout(r, 25));
      }
    } finally {
      clearInterval(timer);
    }

    expect(renewalCount).toBeGreaterThanOrEqual(2);
    expect(maxRenewalGapMs).toBeLessThan(240);
  });
});
