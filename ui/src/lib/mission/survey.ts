// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix
//
// Clean-room convex boustrophedon (lawnmower) area-coverage generator derived
// from published coverage-planning literature:
// Howie Choset, "Coverage of Known Spaces: The Boustrophedon Cellular
// Decomposition", Autonomous Robots 9(3):247-253, 2000, projected on the
// local WGS-84 tangent plane (ui/src/lib/viewport/ned-grid.ts).

import type { GeoCoord } from "../director/annotations";
import { MAX_MISSION_WAYPOINTS, isFiniteNumber, isValidLatLon } from "../uxs";
import {
  llaToLocalNed,
  localNedToLla,
  wrapAngleSignedRad,
} from "../viewport/ned-grid";

export const SURVEY_DEFAULT_FRAME = "global-relative-alt-int" as const;
export type SurveyMissionFrame = typeof SURVEY_DEFAULT_FRAME;

/**
 * Local-plane wire-quantization coverage allowance (meters) accounting for
 * 1e-7 deg (`degE7`, ~1.11 cm meridional / <= 1.57 cm diagonal) integer
 * waypoint rounding on the final quantized polyline.
 */
export const SURVEY_WIRE_TOLERANCE_M = 0.03;

const DEG_TO_RAD = Math.PI / 180;
const RAD_TO_DEG = 180 / Math.PI;
const TWO_PI = 2 * Math.PI;
const MIN_LAT_E7 = -900_000_000;
const MAX_LAT_E7 = 900_000_000;
const MIN_LON_E7 = -1_800_000_000;
const MAX_LON_E7 = 1_800_000_000;
const DUP_VERTEX_EPS_M = 1e-9;
const COLLINEAR_SIN_EPS = 1e-9;
const TURN_SUM_TOL_RAD = 1e-4;
const INTERVAL_MERGE_EPS = 1e-11;

export interface MissionWaypoint {
  readonly seq: number;
  readonly frame: SurveyMissionFrame;
  readonly lat_e7: number;
  readonly lon_e7: number;
  readonly alt_m: number;
  readonly accept_radius_m: number;
  readonly yaw_deg: number | null;
}

export interface ConvexLawnmowerInput {
  readonly vertices: readonly GeoCoord[];
  readonly spacingM: number;
  readonly headingDeg: number;
}

export type SurveyValidationErrorCode =
  | "invalid_coordinates"
  | "invalid_parameters"
  | "too_few_vertices"
  | "zero_area_polygon"
  | "non_convex_polygon"
  | "infeasible_coverage"
  | "too_many_waypoints";

export type ConvexLawnmowerResult =
  | {
      readonly ok: true;
      readonly waypoints: readonly MissionWaypoint[];
      readonly trackCount: number;
      readonly includesBoundaryCircuit: boolean;
      readonly originLla: readonly [number, number, number];
    }
  | {
      readonly ok: false;
      readonly code: SurveyValidationErrorCode;
      readonly message: string;
    };

interface LocalPoint2D {
  readonly north: number;
  readonly east: number;
}

interface QuantizedPoint {
  readonly latE7: number;
  readonly lonE7: number;
  readonly local: LocalPoint2D;
}

function cleanZero(v: number): number {
  return Object.is(v, -0) ? 0 : v;
}

/**
 * 2D cross product in right-handed (x = east, y = north) coordinates:
 * positive for counter-clockwise turns from `a` to `b`.
 */
function crossEastNorth(a: LocalPoint2D, b: LocalPoint2D): number {
  return a.east * b.north - a.north * b.east;
}

function sub2D(a: LocalPoint2D, b: LocalPoint2D): LocalPoint2D {
  return { north: a.north - b.north, east: a.east - b.east };
}

function dot2D(a: LocalPoint2D, b: LocalPoint2D): number {
  return a.north * b.north + a.east * b.east;
}

function dist2D(a: LocalPoint2D, b: LocalPoint2D): number {
  return Math.hypot(a.north - b.north, a.east - b.east);
}

function computePolygonOriginLla(
  vertices: readonly GeoCoord[],
): [number, number, number] | null {
  if (vertices.length === 0) {
    return null;
  }
  let latSum = 0;
  const baseLonRad = vertices[0]!.lon * DEG_TO_RAD;
  let dLonRadSum = 0;
  for (const v of vertices) {
    if (!isValidLatLon(v.lat, v.lon)) {
      return null;
    }
    latSum += v.lat;
    dLonRadSum += wrapAngleSignedRad(v.lon * DEG_TO_RAD - baseLonRad);
  }
  const meanLat = Math.max(
    -89.999999,
    Math.min(89.999999, latSum / vertices.length),
  );
  const meanLon =
    wrapAngleSignedRad(baseLonRad + dLonRadSum / vertices.length) * RAD_TO_DEG;
  if (!isValidLatLon(meanLat, meanLon)) {
    return null;
  }
  return [cleanZero(meanLat), cleanZero(meanLon), 0];
}

/**
 * Removes only redundant vertices (closing duplicate, consecutive duplicates,
 * and forward-collinear interior edge points) while preserving 180-degree
 * reversals (`dot <= 0`) so spikes/reversals are rejected as non-convex.
 */
function cleanRedundantVertices(rawPts: readonly LocalPoint2D[]):
  | { readonly ok: true; readonly points: LocalPoint2D[] }
  | {
      readonly ok: false;
      readonly code: SurveyValidationErrorCode;
      readonly message: string;
    } {
  let pts = [...rawPts];
  if (
    pts.length > 1 &&
    dist2D(pts[0]!, pts[pts.length - 1]!) <= DUP_VERTEX_EPS_M
  ) {
    pts.pop();
  }

  const collapseDuplicates = (
    input: readonly LocalPoint2D[],
  ): LocalPoint2D[] => {
    const out: LocalPoint2D[] = [];
    for (const pt of input) {
      if (
        out.length === 0 ||
        dist2D(out[out.length - 1]!, pt) > DUP_VERTEX_EPS_M
      ) {
        out.push(pt);
      }
    }
    if (
      out.length > 1 &&
      dist2D(out[0]!, out[out.length - 1]!) <= DUP_VERTEX_EPS_M
    ) {
      out.pop();
    }
    return out;
  };

  pts = collapseDuplicates(pts);
  if (pts.length < 3) {
    return {
      ok: false,
      code: "too_few_vertices",
      message: "Survey area requires at least 3 distinct vertices.",
    };
  }

  // Detect 1D collinear vertex sets up front so zero-area lines report
  // `zero_area_polygon` rather than tripping 180-degree turnaround checks at
  // the line's extreme endpoints, while 2D polygons with 180-degree spikes
  // still report `non_convex_polygon`.
  let anchorA = pts[0]!;
  let anchorB = pts[1]!;
  let maxPairDist = 0;
  for (let i = 0; i < pts.length; i += 1) {
    for (let j = i + 1; j < pts.length; j += 1) {
      const d = dist2D(pts[i]!, pts[j]!);
      if (d > maxPairDist) {
        maxPairDist = d;
        anchorA = pts[i]!;
        anchorB = pts[j]!;
      }
    }
  }
  if (maxPairDist <= DUP_VERTEX_EPS_M) {
    return {
      ok: false,
      code: "zero_area_polygon",
      message: "Survey area vertices collapse to zero enclosed area.",
    };
  }
  const spanVec = sub2D(anchorB, anchorA);
  let maxLineDeviationM = 0;
  for (const pt of pts) {
    const dev =
      Math.abs(crossEastNorth(spanVec, sub2D(pt, anchorA))) / maxPairDist;
    if (dev > maxLineDeviationM) {
      maxLineDeviationM = dev;
    }
  }
  if (maxLineDeviationM <= 1e-6) {
    return {
      ok: false,
      code: "zero_area_polygon",
      message: "Survey area vertices are collinear with zero enclosed area.",
    };
  }

  let changed = true;
  while (changed && pts.length >= 3) {
    changed = false;
    const next: LocalPoint2D[] = [];
    const n = pts.length;
    for (let i = 0; i < n; i += 1) {
      const prev = pts[(i - 1 + n) % n]!;
      const curr = pts[i]!;
      const after = pts[(i + 1) % n]!;
      const e1 = sub2D(curr, prev);
      const e2 = sub2D(after, curr);
      const len1 = Math.hypot(e1.north, e1.east);
      const len2 = Math.hypot(e2.north, e2.east);
      if (len1 <= DUP_VERTEX_EPS_M || len2 <= DUP_VERTEX_EPS_M) {
        changed = true;
        continue;
      }
      const sinTurn = crossEastNorth(e1, e2) / (len1 * len2);
      const cosTurn = dot2D(e1, e2) / (len1 * len2);
      if (Math.abs(sinTurn) <= COLLINEAR_SIN_EPS) {
        if (cosTurn <= 0) {
          return {
            ok: false,
            code: "non_convex_polygon",
            message:
              "Survey area contains a 180-degree edge reversal or self-overlapping spike.",
          };
        }
        // Forward-collinear interior point along a straight edge is redundant.
        changed = true;
        continue;
      }
      next.push(curr);
    }
    pts = collapseDuplicates(next);
  }

  if (pts.length < 3) {
    return {
      ok: false,
      code: "zero_area_polygon",
      message: "Survey area vertices are collinear with zero enclosed area.",
    };
  }
  return { ok: true, points: pts };
}

function validateAndOrientSimpleConvexPolygon(
  cleanedPts: readonly LocalPoint2D[],
):
  | {
      readonly ok: true;
      readonly polyCCW: readonly LocalPoint2D[];
      readonly centroid: LocalPoint2D;
    }
  | {
      readonly ok: false;
      readonly code: SurveyValidationErrorCode;
      readonly message: string;
    } {
  const n = cleanedPts.length;
  let twiceSignedArea = 0;
  for (let i = 0; i < n; i += 1) {
    const a = cleanedPts[i]!;
    const b = cleanedPts[(i + 1) % n]!;
    twiceSignedArea += a.east * b.north - b.east * a.north;
  }
  if (!isFiniteNumber(twiceSignedArea) || Math.abs(twiceSignedArea) <= 1e-12) {
    return {
      ok: false,
      code: "zero_area_polygon",
      message: "Survey area has zero enclosed area.",
    };
  }

  const polyCCW =
    twiceSignedArea > 0 ? [...cleanedPts] : [...cleanedPts].reverse();

  let turnSum = 0;
  for (let i = 0; i < n; i += 1) {
    const prev = polyCCW[(i - 1 + n) % n]!;
    const curr = polyCCW[i]!;
    const next = polyCCW[(i + 1) % n]!;
    const e1 = sub2D(curr, prev);
    const e2 = sub2D(next, curr);
    const cross = crossEastNorth(e1, e2);
    const dot = dot2D(e1, e2);
    if (!(cross > 0)) {
      return {
        ok: false,
        code: "non_convex_polygon",
        message:
          "Survey area must be a convex polygon (concave corners are not supported in M5.3).",
      };
    }
    const turn = Math.atan2(cross, dot);
    if (!(turn > 0 && turn < Math.PI)) {
      return {
        ok: false,
        code: "non_convex_polygon",
        message: "Survey area must be a simple convex polygon.",
      };
    }
    turnSum += turn;
  }

  if (Math.abs(turnSum - TWO_PI) > TURN_SUM_TOL_RAD) {
    return {
      ok: false,
      code: "non_convex_polygon",
      message:
        "Survey area self-intersects; draw a non-overlapping convex polygon.",
    };
  }

  // Compute area centroid (guaranteed strictly interior for any simple convex polygon).
  let cxEast = 0;
  let cyNorth = 0;
  let areaAcc = 0;
  for (let i = 0; i < n; i += 1) {
    const a = polyCCW[i]!;
    const b = polyCCW[(i + 1) % n]!;
    const f = a.east * b.north - b.east * a.north;
    areaAcc += f;
    cxEast += (a.east + b.east) * f;
    cyNorth += (a.north + b.north) * f;
  }
  const centroid: LocalPoint2D =
    Math.abs(areaAcc) > 1e-12
      ? {
          north: cyNorth / (3 * areaAcc),
          east: cxEast / (3 * areaAcc),
        }
      : {
          north: polyCCW.reduce((s, p) => s + p.north, 0) / n,
          east: polyCCW.reduce((s, p) => s + p.east, 0) / n,
        };

  return { ok: true, polyCCW, centroid };
}

export function isPointInsideConvexPolygon(
  pt: LocalPoint2D,
  polyCCW: readonly LocalPoint2D[],
): boolean {
  const n = polyCCW.length;
  if (n < 3) {
    return false;
  }
  for (let i = 0; i < n; i += 1) {
    const a = polyCCW[i]!;
    const b = polyCCW[(i + 1) % n]!;
    const edge = sub2D(b, a);
    const rel = sub2D(pt, a);
    if (crossEastNorth(edge, rel) < 0) {
      return false;
    }
  }
  return true;
}

function searchLatticeNeighborhood(
  probe: LocalPoint2D,
  target: LocalPoint2D,
  polyCCW: readonly LocalPoint2D[],
  originLla: readonly [number, number, number],
  radiusCells: number,
): QuantizedPoint | null {
  const lla = localNedToLla([probe.north, probe.east, 0], originLla);
  if (!lla) {
    return null;
  }
  const baseLatE7 = Math.round(lla[0] * 1e7);
  const baseLonE7 = Math.round(lla[1] * 1e7);
  let best: QuantizedPoint | null = null;
  let bestDistSq = Number.POSITIVE_INFINITY;

  for (let dLat = -radiusCells; dLat <= radiusCells; dLat += 1) {
    const candLatE7 = baseLatE7 + dLat;
    if (candLatE7 < MIN_LAT_E7 || candLatE7 > MAX_LAT_E7) {
      continue;
    }
    for (let dLon = -radiusCells; dLon <= radiusCells; dLon += 1) {
      const candLonE7 = baseLonE7 + dLon;
      if (candLonE7 < MIN_LON_E7 || candLonE7 > MAX_LON_E7) {
        continue;
      }
      const ned = llaToLocalNed(
        [candLatE7 / 1e7, candLonE7 / 1e7, 0],
        originLla,
      );
      if (!ned) {
        continue;
      }
      const local: LocalPoint2D = { north: ned[0], east: ned[1] };
      if (!isPointInsideConvexPolygon(local, polyCCW)) {
        continue;
      }
      const dN = local.north - target.north;
      const dE = local.east - target.east;
      const distSq = dN * dN + dE * dE;
      if (
        distSq < bestDistSq ||
        (distSq === bestDistSq &&
          best !== null &&
          (candLatE7 < best.latE7 ||
            (candLatE7 === best.latE7 && candLonE7 < best.lonE7)))
      ) {
        bestDistSq = distSq;
        best = { latE7: candLatE7, lonE7: candLonE7, local };
      }
    }
  }
  return best;
}

function snapToInteriorDegE7(
  target: LocalPoint2D,
  fallbackAnchor: LocalPoint2D,
  centroid: LocalPoint2D,
  polyCCW: readonly LocalPoint2D[],
  originLla: readonly [number, number, number],
): QuantizedPoint | null {
  const direct = searchLatticeNeighborhood(
    target,
    target,
    polyCCW,
    originLla,
    2,
  );
  if (direct !== null) {
    return direct;
  }

  // Step inward first toward fallbackAnchor (e.g. chord midpoint), then toward polygon centroid.
  for (const anchor of [fallbackAnchor, centroid]) {
    if (dist2D(target, anchor) <= DUP_VERTEX_EPS_M) {
      continue;
    }
    let hiAlpha: number | null = null;
    for (let step = -14; step <= 0; step += 1) {
      const alpha = Math.pow(2, step);
      const probe: LocalPoint2D = {
        north: target.north + (anchor.north - target.north) * alpha,
        east: target.east + (anchor.east - target.east) * alpha,
      };
      if (
        searchLatticeNeighborhood(probe, target, polyCCW, originLla, 2) !== null
      ) {
        hiAlpha = alpha;
        break;
      }
    }
    if (hiAlpha !== null) {
      let lo = 0;
      let hi = hiAlpha;
      let bestFound: QuantizedPoint | null = null;
      for (let iter = 0; iter < 18; iter += 1) {
        const mid = (lo + hi) * 0.5;
        const probe: LocalPoint2D = {
          north: target.north + (anchor.north - target.north) * mid,
          east: target.east + (anchor.east - target.east) * mid,
        };
        const cand = searchLatticeNeighborhood(
          probe,
          target,
          polyCCW,
          originLla,
          2,
        );
        if (cand !== null) {
          bestFound = cand;
          hi = mid;
        } else {
          lo = mid;
        }
      }
      if (bestFound !== null) {
        return bestFound;
      }
      const hiProbe: LocalPoint2D = {
        north: target.north + (anchor.north - target.north) * hiAlpha,
        east: target.east + (anchor.east - target.east) * hiAlpha,
      };
      const fallbackFound = searchLatticeNeighborhood(
        hiProbe,
        target,
        polyCCW,
        originLla,
        2,
      );
      if (fallbackFound !== null) {
        return fallbackFound;
      }
    }
  }
  return null;
}

function clipSweepLineToConvexPolygon(
  polyCCW: readonly LocalPoint2D[],
  dHat: LocalPoint2D,
  nHat: LocalPoint2D,
  vOffset: number,
): [number, number] | null {
  let uMin = Number.POSITIVE_INFINITY;
  let uMax = Number.NEGATIVE_INFINITY;
  let hitCount = 0;
  const n = polyCCW.length;

  for (let i = 0; i < n; i += 1) {
    const a = polyCCW[i]!;
    const b = polyCCW[(i + 1) % n]!;
    const va = dot2D(a, nHat);
    const vb = dot2D(b, nHat);
    const ua = dot2D(a, dHat);
    const ub = dot2D(b, dHat);

    if (Math.abs(vb - va) <= 1e-12) {
      if (Math.abs(vOffset - va) <= 1e-9) {
        uMin = Math.min(uMin, ua, ub);
        uMax = Math.max(uMax, ua, ub);
        hitCount += 2;
      }
      continue;
    }

    const lo = Math.min(va, vb);
    const hi = Math.max(va, vb);
    if (vOffset < lo - 1e-12 || vOffset > hi + 1e-12) {
      continue;
    }
    const t = Math.max(0, Math.min(1, (vOffset - va) / (vb - va)));
    const u = ua + t * (ub - ua);
    uMin = Math.min(uMin, u);
    uMax = Math.max(uMax, u);
    hitCount += 1;
  }

  if (hitCount === 0 || !isFiniteNumber(uMin) || !isFiniteNumber(uMax)) {
    return null;
  }
  return [uMin, uMax];
}

function distSqPointToSegment(
  p: LocalPoint2D,
  a: LocalPoint2D,
  b: LocalPoint2D,
): number {
  const abN = b.north - a.north;
  const abE = b.east - a.east;
  const lenSq = abN * abN + abE * abE;
  if (lenSq <= 1e-18) {
    const dN = p.north - a.north;
    const dE = p.east - a.east;
    return dN * dN + dE * dE;
  }
  const t = Math.max(
    0,
    Math.min(1, ((p.north - a.north) * abN + (p.east - a.east) * abE) / lenSq),
  );
  const projN = a.north + t * abN;
  const projE = a.east + t * abE;
  const dN = p.north - projN;
  const dE = p.east - projE;
  return dN * dN + dE * dE;
}

function minDistSqToPolyline(
  p: LocalPoint2D,
  pts: readonly LocalPoint2D[],
): number {
  if (pts.length === 0) {
    return Number.POSITIVE_INFINITY;
  }
  if (pts.length === 1) {
    const d = dist2D(p, pts[0]!);
    return d * d;
  }
  let best = Number.POSITIVE_INFINITY;
  for (let i = 0; i + 1 < pts.length; i += 1) {
    const dSq = distSqPointToSegment(p, pts[i]!, pts[i + 1]!);
    if (dSq < best) {
      best = dSq;
    }
  }
  return best;
}

interface OrientedSegment2D {
  readonly a: LocalPoint2D;
  readonly b: LocalPoint2D;
  readonly len: number;
  readonly uHat: LocalPoint2D;
  readonly nHat: LocalPoint2D;
}

function clipScalarLinearRange(
  lo: number,
  hi: number,
  base: number,
  slope: number,
  minVal: number,
  maxVal: number,
): [number, number] | null {
  let a = lo;
  let b = hi;
  if (Math.abs(slope) <= 1e-15) {
    return base >= minVal - 1e-12 && base <= maxVal + 1e-12 ? [a, b] : null;
  }
  const t1 = (minVal - base) / slope;
  const t2 = (maxVal - base) / slope;
  const tLo = Math.min(t1, t2);
  const tHi = Math.max(t1, t2);
  if (tLo > a) a = tLo;
  if (tHi < b) b = tHi;
  return a <= b ? [a, b] : null;
}

function segmentDiskInterval(
  p0: LocalPoint2D,
  dP: LocalPoint2D,
  tMin: number,
  tMax: number,
  center: LocalPoint2D,
  radius: number,
): [number, number] | null {
  const relN = p0.north - center.north;
  const relE = p0.east - center.east;
  const quadA = dP.north * dP.north + dP.east * dP.east;
  const halfB = relN * dP.north + relE * dP.east;
  const quadC = relN * relN + relE * relE - radius * radius;
  if (quadA <= 1e-18) {
    return quadC <= 0 ? [tMin, tMax] : null;
  }
  const disc = halfB * halfB - quadA * quadC;
  if (disc < 0) {
    return null;
  }
  const root = Math.sqrt(disc);
  const lo = Math.max(tMin, (-halfB - root) / quadA);
  const hi = Math.min(tMax, (-halfB + root) / quadA);
  return lo <= hi ? [lo, hi] : null;
}

function segmentStripInterval(
  p0: LocalPoint2D,
  dP: LocalPoint2D,
  tMin: number,
  tMax: number,
  seg: OrientedSegment2D,
  radius: number,
): [number, number] | null {
  const rel = sub2D(p0, seg.a);
  const u0 = dot2D(rel, seg.uHat);
  const du = dot2D(dP, seg.uHat);
  const uClip = clipScalarLinearRange(tMin, tMax, u0, du, 0, seg.len);
  if (uClip === null) {
    return null;
  }
  const v0 = dot2D(rel, seg.nHat);
  const dv = dot2D(dP, seg.nHat);
  return clipScalarLinearRange(uClip[0], uClip[1], v0, dv, -radius, radius);
}

function segmentCapsuleInterval(
  p0: LocalPoint2D,
  dP: LocalPoint2D,
  tMin: number,
  tMax: number,
  seg: OrientedSegment2D,
  radius: number,
): [number, number] | null {
  let lo = Number.POSITIVE_INFINITY;
  let hi = Number.NEGATIVE_INFINITY;
  const strip = segmentStripInterval(p0, dP, tMin, tMax, seg, radius);
  if (strip !== null) {
    lo = Math.min(lo, strip[0]);
    hi = Math.max(hi, strip[1]);
  }
  const diskA = segmentDiskInterval(p0, dP, tMin, tMax, seg.a, radius);
  if (diskA !== null) {
    lo = Math.min(lo, diskA[0]);
    hi = Math.max(hi, diskA[1]);
  }
  const diskB = segmentDiskInterval(p0, dP, tMin, tMax, seg.b, radius);
  if (diskB !== null) {
    lo = Math.min(lo, diskB[0]);
    hi = Math.max(hi, diskB[1]);
  }
  return lo <= hi ? [lo, hi] : null;
}

function clipLineSegmentToConvexPolygon(
  p0: LocalPoint2D,
  dP: LocalPoint2D,
  polyCCW: readonly LocalPoint2D[],
): [number, number] | null {
  let tLo = 0;
  let tHi = 1;
  const n = polyCCW.length;
  for (let i = 0; i < n; i += 1) {
    const vA = polyCCW[i]!;
    const vB = polyCCW[(i + 1) % n]!;
    const edge = sub2D(vB, vA);
    const c0 = crossEastNorth(edge, sub2D(p0, vA));
    const dc = crossEastNorth(edge, dP);
    if (Math.abs(dc) <= 1e-15) {
      if (c0 < -1e-12) {
        return null;
      }
      continue;
    }
    const tHit = -c0 / dc;
    if (dc > 0) {
      if (tHit > tLo) tLo = tHit;
    } else {
      if (tHit < tHi) tHi = tHit;
    }
    if (tLo > tHi) {
      return null;
    }
  }
  return tLo <= tHi ? [tLo, tHi] : null;
}

function isClosedIntervalCovered(
  lo: number,
  hi: number,
  intervals: ReadonlyArray<readonly [number, number]>,
): boolean {
  const relevant: Array<[number, number]> = [];
  for (const [a, b] of intervals) {
    if (b < lo - INTERVAL_MERGE_EPS || a > hi + INTERVAL_MERGE_EPS) {
      continue;
    }
    relevant.push([Math.max(lo, a), Math.min(hi, b)]);
  }
  if (relevant.length === 0) {
    return false;
  }
  relevant.sort((a, b) => a[0] - b[0]);
  if (relevant[0]![0] > lo + INTERVAL_MERGE_EPS) {
    return false;
  }
  let reach = relevant[0]![1];
  if (reach >= hi - INTERVAL_MERGE_EPS) {
    return true;
  }
  for (let i = 1; i < relevant.length; i += 1) {
    const [a, b] = relevant[i]!;
    if (a > reach + INTERVAL_MERGE_EPS) {
      return false;
    }
    if (b > reach) {
      reach = b;
      if (reach >= hi - INTERVAL_MERGE_EPS) {
        return true;
      }
    }
  }
  return reach >= hi - INTERVAL_MERGE_EPS;
}

/**
 * Solves `aCos * cos(theta) + bSin * sin(theta) >= rhs` for `theta in [-pi, pi]`,
 * splitting wrapped arcs cleanly at `+/-pi`.
 */
function solveCosSinGeq(
  aCos: number,
  bSin: number,
  rhs: number,
): Array<[number, number]> {
  const rho = Math.hypot(aCos, bSin);
  if (rho <= 1e-15) {
    return rhs <= 0 ? [[-Math.PI, Math.PI]] : [];
  }
  const ratio = rhs / rho;
  if (ratio <= -1) {
    return [[-Math.PI, Math.PI]];
  }
  if (ratio > 1) {
    return [];
  }
  const phi = Math.atan2(bSin, aCos);
  const alpha = Math.acos(Math.max(-1, Math.min(1, ratio)));
  const start = phi - alpha;
  const end = phi + alpha;
  if (start < -Math.PI) {
    return [
      [-Math.PI, end],
      [start + TWO_PI, Math.PI],
    ];
  }
  if (end > Math.PI) {
    return [
      [-Math.PI, end - TWO_PI],
      [start, Math.PI],
    ];
  }
  return [[start, end]];
}

function intersectAngularIntervalLists(
  listA: ReadonlyArray<readonly [number, number]>,
  listB: ReadonlyArray<readonly [number, number]>,
): Array<[number, number]> {
  const out: Array<[number, number]> = [];
  for (const [a0, a1] of listA) {
    for (const [b0, b1] of listB) {
      const lo = Math.max(a0, b0);
      const hi = Math.min(a1, b1);
      if (lo <= hi) {
        out.push([lo, hi]);
      }
    }
  }
  return out;
}

/**
 * Exact analytical 1D interval & circular-arc capsule-boundary coverage
 * certifier (zero uncertified triangle-subdivision cutoffs).
 *
 * By convexity of `polyCCW`, `polyCCW` is covered within `maxRadiusM` of
 * `polylinePts` if every polygon vertex and polygon edge lies within inner
 * radius `rCover < rBoundary < maxRadiusM` of the polyline, every capsule side
 * offset segment at radius `rBoundary` clipped to `polyCCW` is covered at
 * radius `rCover`, and every unique waypoint circle of radius `rBoundary`
 * clipped to `polyCCW` is covered by incident strips and non-incident capsules.
 */
function isPolygonCoveredByPolyline(
  polyCCW: readonly LocalPoint2D[],
  polylinePts: readonly LocalPoint2D[],
  maxRadiusM: number,
): boolean {
  if (polylinePts.length === 0 || !(maxRadiusM > 0)) {
    return false;
  }
  const certDelta = Math.min(1e-6, maxRadiusM * 1e-6);
  const rBoundary = maxRadiusM - certDelta;
  const rCover = maxRadiusM - 2 * certDelta;
  if (!(rCover > 0)) {
    return false;
  }
  const rCoverSq = rCover * rCover;

  const segs: OrientedSegment2D[] = [];
  const uniquePts: LocalPoint2D[] = [];
  for (const pt of polylinePts) {
    if (
      uniquePts.length === 0 ||
      uniquePts.every((u) => dist2D(u, pt) > DUP_VERTEX_EPS_M)
    ) {
      uniquePts.push(pt);
    }
  }
  for (let i = 0; i + 1 < polylinePts.length; i += 1) {
    const a = polylinePts[i]!;
    const b = polylinePts[i + 1]!;
    const len = dist2D(a, b);
    if (len <= DUP_VERTEX_EPS_M) {
      continue;
    }
    const uHat: LocalPoint2D = {
      north: (b.north - a.north) / len,
      east: (b.east - a.east) / len,
    };
    const nHat: LocalPoint2D = {
      north: -uHat.east,
      east: uHat.north,
    };
    segs.push({ a, b, len, uHat, nHat });
  }

  for (const v of polyCCW) {
    if (minDistSqToPolyline(v, polylinePts) > rCoverSq) {
      return false;
    }
  }
  if (segs.length === 0) {
    return true;
  }

  // 1. Certify 100% 1D interval coverage of every polygon boundary edge.
  for (let i = 0; i < polyCCW.length; i += 1) {
    const eA = polyCCW[i]!;
    const eB = polyCCW[(i + 1) % polyCCW.length]!;
    const dE = sub2D(eB, eA);
    const intervals: Array<[number, number]> = [];
    for (const seg of segs) {
      const hit = segmentCapsuleInterval(eA, dE, 0, 1, seg, rCover);
      if (hit !== null) {
        intervals.push(hit);
      }
    }
    if (!isClosedIntervalCovered(0, 1, intervals)) {
      return false;
    }
  }

  // 2. Certify every capsule +/-rBoundary side offset segment clipped to polyCCW.
  for (let i = 0; i < segs.length; i += 1) {
    const seg = segs[i]!;
    const dSeg = sub2D(seg.b, seg.a);
    for (const sign of [-1, 1] as const) {
      const p0: LocalPoint2D = {
        north: seg.a.north + sign * rBoundary * seg.nHat.north,
        east: seg.a.east + sign * rBoundary * seg.nHat.east,
      };
      const clipped = clipLineSegmentToConvexPolygon(p0, dSeg, polyCCW);
      if (clipped === null) {
        continue;
      }
      const [tLo, tHi] = clipped;
      if (tHi - tLo <= INTERVAL_MERGE_EPS) {
        const mid = (tLo + tHi) * 0.5;
        const sample: LocalPoint2D = {
          north: p0.north + mid * dSeg.north,
          east: p0.east + mid * dSeg.east,
        };
        if (minDistSqToPolyline(sample, polylinePts) > rCoverSq) {
          return false;
        }
        continue;
      }
      const intervals: Array<[number, number]> = [];
      for (const other of segs) {
        const hit = segmentCapsuleInterval(p0, dSeg, tLo, tHi, other, rCover);
        if (hit !== null) {
          intervals.push(hit);
        }
      }
      if (!isClosedIntervalCovered(tLo, tHi, intervals)) {
        return false;
      }
    }
  }

  // 3. Certify every unique waypoint circle (center O, radius rBoundary) clipped to polyCCW.
  for (const center of uniquePts) {
    let polyArcs: Array<[number, number]> = [[-Math.PI, Math.PI]];
    for (let k = 0; k < polyCCW.length && polyArcs.length > 0; k += 1) {
      const vA = polyCCW[k]!;
      const vB = polyCCW[(k + 1) % polyCCW.length]!;
      const edge = sub2D(vB, vA);
      const baseCross = crossEastNorth(edge, sub2D(center, vA));
      const halfPlaneArcs = solveCosSinGeq(
        -rBoundary * edge.north,
        rBoundary * edge.east,
        -baseCross,
      );
      polyArcs = intersectAngularIntervalLists(polyArcs, halfPlaneArcs);
    }
    if (polyArcs.length === 0) {
      continue;
    }

    const covArcs: Array<[number, number]> = [];
    for (const otherCenter of uniquePts) {
      if (dist2D(center, otherCenter) <= DUP_VERTEX_EPS_M) {
        continue;
      }
      const rel = sub2D(center, otherCenter);
      const rhs =
        rel.north * rel.north +
        rel.east * rel.east +
        rBoundary * rBoundary -
        rCoverSq;
      for (const arc of solveCosSinGeq(
        -2 * rBoundary * rel.east,
        -2 * rBoundary * rel.north,
        rhs,
      )) {
        covArcs.push(arc);
      }
    }

    for (const seg of segs) {
      if (dist2D(center, seg.a) <= DUP_VERTEX_EPS_M) {
        // Incident start of seg: all circle points with 0 <= u(theta) <= seg.len lie in Strip(rBoundary).
        let inc = solveCosSinGeq(
          rBoundary * seg.uHat.east,
          rBoundary * seg.uHat.north,
          0,
        );
        inc = intersectAngularIntervalLists(
          inc,
          solveCosSinGeq(
            -rBoundary * seg.uHat.east,
            -rBoundary * seg.uHat.north,
            -seg.len,
          ),
        );
        for (const arc of inc) {
          covArcs.push(arc);
        }
        continue;
      }
      if (dist2D(center, seg.b) <= DUP_VERTEX_EPS_M) {
        // Incident end of seg: all circle points with 0 <= -u_from_b(theta) <= seg.len lie in Strip(rBoundary).
        let inc = solveCosSinGeq(
          -rBoundary * seg.uHat.east,
          -rBoundary * seg.uHat.north,
          0,
        );
        inc = intersectAngularIntervalLists(
          inc,
          solveCosSinGeq(
            rBoundary * seg.uHat.east,
            rBoundary * seg.uHat.north,
            -seg.len,
          ),
        );
        for (const arc of inc) {
          covArcs.push(arc);
        }
        continue;
      }

      const rel = sub2D(center, seg.a);
      const u0 = dot2D(rel, seg.uHat);
      const v0 = dot2D(rel, seg.nHat);
      let stripArcs = solveCosSinGeq(
        rBoundary * seg.uHat.east,
        rBoundary * seg.uHat.north,
        -u0,
      );
      if (stripArcs.length === 0) continue;
      stripArcs = intersectAngularIntervalLists(
        stripArcs,
        solveCosSinGeq(
          -rBoundary * seg.uHat.east,
          -rBoundary * seg.uHat.north,
          u0 - seg.len,
        ),
      );
      if (stripArcs.length === 0) continue;
      stripArcs = intersectAngularIntervalLists(
        stripArcs,
        solveCosSinGeq(
          rBoundary * seg.nHat.east,
          rBoundary * seg.nHat.north,
          -rCover - v0,
        ),
      );
      if (stripArcs.length === 0) continue;
      stripArcs = intersectAngularIntervalLists(
        stripArcs,
        solveCosSinGeq(
          -rBoundary * seg.nHat.east,
          -rBoundary * seg.nHat.north,
          v0 - rCover,
        ),
      );
      for (const arc of stripArcs) {
        covArcs.push(arc);
      }
    }

    for (const [arcLo, arcHi] of polyArcs) {
      if (arcHi - arcLo <= INTERVAL_MERGE_EPS) {
        const mid = (arcLo + arcHi) * 0.5;
        const sample: LocalPoint2D = {
          north: center.north + rBoundary * Math.sin(mid),
          east: center.east + rBoundary * Math.cos(mid),
        };
        const coveredByOther = segs.some((seg) => {
          const isIncident =
            dist2D(center, seg.a) <= DUP_VERTEX_EPS_M ||
            dist2D(center, seg.b) <= DUP_VERTEX_EPS_M;
          const limSq = isIncident
            ? (rBoundary - INTERVAL_MERGE_EPS) *
              (rBoundary - INTERVAL_MERGE_EPS)
            : rCoverSq;
          return distSqPointToSegment(sample, seg.a, seg.b) <= limSq;
        });
        if (!coveredByOther) {
          return false;
        }
        continue;
      }
      if (!isClosedIntervalCovered(arcLo, arcHi, covArcs)) {
        return false;
      }
    }
  }

  return true;
}

function appendUniqueQuantized(
  list: QuantizedPoint[],
  cand: QuantizedPoint,
): void {
  const prev = list[list.length - 1];
  if (prev && prev.latE7 === cand.latE7 && prev.lonE7 === cand.lonE7) {
    return;
  }
  list.push(cand);
}

/**
 * Generates a 0xB1 contract-compliant (`1..=128` waypoints) back-and-forth
 * convex boustrophedon survey route covering every point of the input convex
 * polygon in the local tangent plane within `spacingM / 2 + SURVEY_WIRE_TOLERANCE_M`
 * of the final quantized `degE7` polyline while keeping every waypoint inside
 * the polygon.
 */
export function generateConvexLawnmower(
  input: ConvexLawnmowerInput,
): ConvexLawnmowerResult {
  if (!Array.isArray(input.vertices) || input.vertices.length < 3) {
    return {
      ok: false,
      code: "too_few_vertices",
      message: "Survey area requires at least 3 vertices.",
    };
  }
  for (const v of input.vertices) {
    if (!v || !isValidLatLon(v.lat, v.lon)) {
      return {
        ok: false,
        code: "invalid_coordinates",
        message:
          "Survey area vertices must be finite WGS-84 coordinates in [-90..90, -180..180].",
      };
    }
  }

  if (
    !isFiniteNumber(input.spacingM) ||
    !(input.spacingM > 0) ||
    !isFiniteNumber(input.headingDeg)
  ) {
    return {
      ok: false,
      code: "invalid_parameters",
      message:
        "Track spacing must be a positive finite number and sweep heading must be finite.",
    };
  }

  const originLla = computePolygonOriginLla(input.vertices);
  if (!originLla) {
    return {
      ok: false,
      code: "invalid_coordinates",
      message: "Unable to resolve a valid WGS-84 tangent-plane origin.",
    };
  }

  const projected: LocalPoint2D[] = [];
  for (const v of input.vertices) {
    const ned = llaToLocalNed([v.lat, v.lon, 0], originLla);
    if (!ned) {
      return {
        ok: false,
        code: "invalid_coordinates",
        message: "Failed to project survey vertex onto local tangent plane.",
      };
    }
    projected.push({ north: ned[0], east: ned[1] });
  }

  const cleaned = cleanRedundantVertices(projected);
  if (!cleaned.ok) {
    return cleaned;
  }

  const validated = validateAndOrientSimpleConvexPolygon(cleaned.points);
  if (!validated.ok) {
    return validated;
  }
  const { polyCCW, centroid } = validated;

  const normHeadingDeg = ((input.headingDeg % 360) + 360) % 360;
  const psiRad = normHeadingDeg * DEG_TO_RAD;
  const dHat: LocalPoint2D = {
    north: Math.cos(psiRad),
    east: Math.sin(psiRad),
  };
  const nHat: LocalPoint2D = {
    north: -Math.sin(psiRad),
    east: Math.cos(psiRad),
  };

  let vMin = Number.POSITIVE_INFINITY;
  let vMax = Number.NEGATIVE_INFINITY;
  for (const p of polyCCW) {
    const v = dot2D(p, nHat);
    if (v < vMin) vMin = v;
    if (v > vMax) vMax = v;
  }
  const crossWidthM = vMax - vMin;
  if (!(crossWidthM > 0) || !isFiniteNumber(crossWidthM)) {
    return {
      ok: false,
      code: "zero_area_polygon",
      message: "Survey area has zero cross-track width.",
    };
  }

  const rawTrackCount = Math.max(
    1,
    Math.ceil(crossWidthM / input.spacingM - 1e-12),
  );
  if (
    !Number.isFinite(rawTrackCount) ||
    rawTrackCount > MAX_MISSION_WAYPOINTS
  ) {
    return {
      ok: false,
      code: "too_many_waypoints",
      message: `Survey requires at least ${String(rawTrackCount)} tracks, exceeding the ${MAX_MISSION_WAYPOINTS}-waypoint 0xB1 limit; increase track spacing or reduce area.`,
    };
  }

  const passWaypoints: QuantizedPoint[] = [];
  const vMid = (vMin + vMax) * 0.5;
  let emittedTracks = 0;

  for (let j = 0; j < rawTrackCount; j += 1) {
    const vOffset = vMid + (j - (rawTrackCount - 1) * 0.5) * input.spacingM;
    const clipped = clipSweepLineToConvexPolygon(polyCCW, dHat, nHat, vOffset);
    if (!clipped) {
      continue;
    }
    const [uLo, uHi] = clipped;
    const ptLo: LocalPoint2D = {
      north: uLo * dHat.north + vOffset * nHat.north,
      east: uLo * dHat.east + vOffset * nHat.east,
    };
    const ptHi: LocalPoint2D = {
      north: uHi * dHat.north + vOffset * nHat.north,
      east: uHi * dHat.east + vOffset * nHat.east,
    };
    const chordMid: LocalPoint2D = {
      north: (ptLo.north + ptHi.north) * 0.5,
      east: (ptLo.east + ptHi.east) * 0.5,
    };

    const [firstTarget, secondTarget] =
      j % 2 === 0 ? [ptLo, ptHi] : [ptHi, ptLo];
    const snappedFirst = snapToInteriorDegE7(
      firstTarget,
      chordMid,
      centroid,
      polyCCW,
      originLla,
    );
    const snappedSecond = snapToInteriorDegE7(
      secondTarget,
      chordMid,
      centroid,
      polyCCW,
      originLla,
    );
    if (snappedFirst === null && snappedSecond === null) {
      return {
        ok: false,
        code: "infeasible_coverage",
        message:
          "Survey area is too narrow to represent interior degE7 waypoints.",
      };
    }
    emittedTracks += 1;
    if (snappedFirst !== null) {
      appendUniqueQuantized(passWaypoints, snappedFirst);
    }
    if (snappedSecond !== null) {
      appendUniqueQuantized(passWaypoints, snappedSecond);
    }
  }

  if (passWaypoints.length > MAX_MISSION_WAYPOINTS) {
    return {
      ok: false,
      code: "too_many_waypoints",
      message: `Survey generates at least ${String(passWaypoints.length)} waypoints (0xB1 limit is ${MAX_MISSION_WAYPOINTS}); increase track spacing or reduce area.`,
    };
  }

  const coverageLimitM = input.spacingM * 0.5 + SURVEY_WIRE_TOLERANCE_M;
  let finalQuantized = passWaypoints;
  let includesBoundaryCircuit = false;

  const passesCoverAll = isPolygonCoveredByPolyline(
    polyCCW,
    finalQuantized.map((q) => q.local),
    coverageLimitM,
  );

  if (!passesCoverAll) {
    const snappedVertices: QuantizedPoint[] = [];
    for (const vertex of polyCCW) {
      const snappedV = snapToInteriorDegE7(
        vertex,
        centroid,
        centroid,
        polyCCW,
        originLla,
      );
      if (snappedV === null) {
        return {
          ok: false,
          code: "infeasible_coverage",
          message:
            "Survey area corners cannot be represented by interior degE7 waypoints.",
        };
      }
      snappedVertices.push(snappedV);
    }

    const withCircuit = [...passWaypoints];
    const anchor =
      withCircuit.length > 0
        ? withCircuit[withCircuit.length - 1]!.local
        : centroid;
    let startIdx = 0;
    let bestDist = Number.POSITIVE_INFINITY;
    for (let i = 0; i < snappedVertices.length; i += 1) {
      const d = dist2D(anchor, snappedVertices[i]!.local);
      if (d < bestDist) {
        bestDist = d;
        startIdx = i;
      }
    }
    for (let offset = 0; offset <= snappedVertices.length; offset += 1) {
      const vq = snappedVertices[(startIdx + offset) % snappedVertices.length]!;
      appendUniqueQuantized(withCircuit, vq);
    }
    finalQuantized = withCircuit;
    includesBoundaryCircuit = true;

    if (
      !isPolygonCoveredByPolyline(
        polyCCW,
        finalQuantized.map((q) => q.local),
        coverageLimitM,
      )
    ) {
      return {
        ok: false,
        code: "infeasible_coverage",
        message:
          "Survey area has an acute corner narrower than degE7 wire resolution for the requested swath.",
      };
    }
  }

  if (finalQuantized.length === 0) {
    return {
      ok: false,
      code: "infeasible_coverage",
      message: "Survey area produced zero representable interior waypoints.",
    };
  }

  if (finalQuantized.length > MAX_MISSION_WAYPOINTS) {
    return {
      ok: false,
      code: "too_many_waypoints",
      message: `Survey generates ${String(finalQuantized.length)} waypoints (0xB1 limit is ${MAX_MISSION_WAYPOINTS}); increase track spacing or reduce area.`,
    };
  }

  const waypoints: MissionWaypoint[] = finalQuantized.map((q, idx) => ({
    seq: idx,
    frame: SURVEY_DEFAULT_FRAME,
    lat_e7: q.latE7,
    lon_e7: q.lonE7,
    alt_m: 0,
    accept_radius_m: 0,
    yaw_deg: null,
  }));

  return {
    ok: true,
    waypoints,
    trackCount: emittedTracks,
    includesBoundaryCircuit,
    originLla,
  };
}
