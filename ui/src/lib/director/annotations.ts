// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { isFiniteNumber, isRecord, isValidLatLon } from "../uxs";

export const ANNOTATION_KINDS = [
  "polygon",
  "polyline",
  "pin",
  "measure",
] as const;
export type AnnotationKind = (typeof ANNOTATION_KINDS)[number];

export const MAX_ANNOTATION_VERTICES = 256;
export const MAX_ANNOTATION_TITLE_LEN = 160;
export const MAX_ANNOTATION_NOTES_LEN = 1024;

export interface GeoCoord {
  readonly lat: number;
  readonly lon: number;
}

export interface AnnotationGeoJSONPoint {
  readonly type: "Point";
  readonly coordinates:
    readonly [number, number] | readonly [number, number, number];
}

export interface AnnotationGeoJSONLineString {
  readonly type: "LineString";
  readonly coordinates: readonly (
    readonly [number, number] | readonly [number, number, number]
  )[];
}

export interface AnnotationGeoJSONPolygon {
  readonly type: "Polygon";
  readonly coordinates: readonly (readonly (
    readonly [number, number] | readonly [number, number, number]
  )[])[];
}

export type AnnotationGeometry =
  | AnnotationGeoJSONPoint
  | AnnotationGeoJSONLineString
  | AnnotationGeoJSONPolygon;

/**
 * Strictly non-safety hues for tactical geo-whiteboard overlays so annotations
 * never mimic reserved UXS safety red (#ef4444), amber (#f59e0b), or green (#22c55e).
 */
export const ANNOTATION_PALETTE: Readonly<
  Record<
    AnnotationKind,
    {
      readonly strokeHex: string;
      readonly fillRgba: string;
      readonly labelHex: string;
    }
  >
> = {
  polygon: {
    strokeHex: "#818cf8",
    fillRgba: "rgba(129, 140, 248, 0.16)",
    labelHex: "#c7d2fe",
  },
  polyline: {
    strokeHex: "#38bdf8",
    fillRgba: "rgba(56, 189, 248, 0.14)",
    labelHex: "#bae6fd",
  },
  pin: {
    strokeHex: "#38bdf8",
    fillRgba: "rgba(56, 189, 248, 0.24)",
    labelHex: "#e0f2fe",
  },
  measure: {
    strokeHex: "#a78bfa",
    fillRgba: "rgba(167, 139, 250, 0.2)",
    labelHex: "#ddd6fe",
  },
};

export const RESERVED_SAFETY_HEXES = new Set(["#ef4444", "#f59e0b", "#22c55e"]);

const MEAN_EARTH_RADIUS_M = 6371008.8;

export function isAnnotationKind(value: unknown): value is AnnotationKind {
  return (
    typeof value === "string" &&
    (ANNOTATION_KINDS as readonly string[]).includes(value)
  );
}

export function haversineMeters(a: GeoCoord, b: GeoCoord): number {
  const lat1 = (a.lat * Math.PI) / 180;
  const lat2 = (b.lat * Math.PI) / 180;
  const dLat = ((b.lat - a.lat) * Math.PI) / 180;
  const dLon = ((b.lon - a.lon) * Math.PI) / 180;
  const sLat = Math.sin(dLat / 2);
  const sLon = Math.sin(dLon / 2);
  const h = Math.min(
    1,
    Math.max(0, sLat * sLat + Math.cos(lat1) * Math.cos(lat2) * sLon * sLon),
  );
  return 2 * MEAN_EARTH_RADIUS_M * Math.asin(Math.sqrt(h));
}

export function initialBearingDeg(a: GeoCoord, b: GeoCoord): number {
  const lat1 = (a.lat * Math.PI) / 180;
  const lat2 = (b.lat * Math.PI) / 180;
  const dLon = ((b.lon - a.lon) * Math.PI) / 180;
  const y = Math.sin(dLon) * Math.cos(lat2);
  const x =
    Math.cos(lat1) * Math.sin(lat2) -
    Math.sin(lat1) * Math.cos(lat2) * Math.cos(dLon);
  if (x === 0 && y === 0) {
    return 0;
  }
  const deg = ((Math.atan2(y, x) * 180) / Math.PI + 360) % 360;
  return deg >= 360 || Object.is(deg, -0) ? 0 : deg;
}

export function polylineLengthMeters(points: readonly GeoCoord[]): number {
  let total = 0;
  for (let i = 1; i < points.length; i += 1) {
    total += haversineMeters(points[i - 1]!, points[i]!);
  }
  return total;
}

export function formatRangeMeters(meters: number): string {
  if (!isFiniteNumber(meters) || meters < 0) {
    return "0 m";
  }
  if (meters >= 1000) {
    return `${(meters / 1000).toFixed(2)} km`;
  }
  return `${Math.round(meters)} m`;
}

export function formatBearingDeg(deg: number): string {
  if (!isFiniteNumber(deg)) {
    return "000°T";
  }
  const norm = ((Math.round(deg) % 360) + 360) % 360;
  return `${String(norm).padStart(3, "0")}°T`;
}

export function buildAnnotationGeoJSON(
  kind: AnnotationKind,
  points: readonly GeoCoord[],
): AnnotationGeometry | null {
  for (const pt of points) {
    if (!isValidLatLon(pt.lat, pt.lon)) {
      return null;
    }
  }
  if (kind === "pin") {
    if (points.length !== 1) {
      return null;
    }
    const p = points[0]!;
    return { type: "Point", coordinates: [p.lon, p.lat] };
  }
  if (kind === "measure") {
    if (points.length !== 2) {
      return null;
    }
    return {
      type: "LineString",
      coordinates: [
        [points[0]!.lon, points[0]!.lat],
        [points[1]!.lon, points[1]!.lat],
      ],
    };
  }
  if (kind === "polyline") {
    if (points.length < 2 || points.length > MAX_ANNOTATION_VERTICES) {
      return null;
    }
    return {
      type: "LineString",
      coordinates: points.map((p) => [p.lon, p.lat] as const),
    };
  }
  // polygon: requires >= 3 distinct vertices, auto-closed to >= 4 positions (<= 256).
  if (points.length < 3) {
    return null;
  }
  const first = points[0]!;
  const last = points[points.length - 1]!;
  const needsClose = first.lat !== last.lat || first.lon !== last.lon;
  const ring = points.map((p) => [p.lon, p.lat] as const);
  if (needsClose) {
    ring.push([first.lon, first.lat]);
  }
  if (ring.length < 4 || ring.length > MAX_ANNOTATION_VERTICES) {
    return null;
  }
  return {
    type: "Polygon",
    coordinates: [ring],
  };
}

export function parseAnnotationGeometry(
  raw: unknown,
): AnnotationGeometry | null {
  let candidate: unknown = raw;
  if (typeof candidate === "string") {
    try {
      candidate = JSON.parse(candidate);
    } catch {
      return null;
    }
  }
  if (!isRecord(candidate) || typeof candidate.type !== "string") {
    return null;
  }
  const coords = candidate.coordinates;
  const isPos = (
    p: unknown,
  ): p is [number, number] | [number, number, number] => {
    if (!Array.isArray(p) || (p.length !== 2 && p.length !== 3)) {
      return false;
    }
    if (!isValidLatLon(p[1], p[0])) {
      return false;
    }
    if (p.length === 3 && !isFiniteNumber(p[2])) {
      return false;
    }
    return true;
  };
  if (candidate.type === "Point") {
    if (!isPos(coords)) {
      return null;
    }
    return { type: "Point", coordinates: coords };
  }
  if (candidate.type === "LineString") {
    if (
      !Array.isArray(coords) ||
      coords.length < 2 ||
      coords.length > MAX_ANNOTATION_VERTICES ||
      !coords.every(isPos)
    ) {
      return null;
    }
    return { type: "LineString", coordinates: coords };
  }
  if (candidate.type === "Polygon") {
    if (!Array.isArray(coords) || coords.length === 0) {
      return null;
    }
    let total = 0;
    for (const ring of coords) {
      if (!Array.isArray(ring) || ring.length < 4 || !ring.every(isPos)) {
        return null;
      }
      total += ring.length;
      if (total > MAX_ANNOTATION_VERTICES) {
        return null;
      }
    }
    return {
      type: "Polygon",
      coordinates: coords as AnnotationGeoJSONPolygon["coordinates"],
    };
  }
  return null;
}

export interface SaveAnnotationRequest {
  readonly id?: string;
  readonly kind: AnnotationKind;
  readonly title: string;
  readonly role?: string;
  readonly notes?: string;
  readonly geometry: AnnotationGeometry;
}

export interface SaveAnnotationResult {
  readonly entity_id: string;
  readonly kind: AnnotationKind;
  readonly title: string;
  readonly anchor_lat: number;
  readonly anchor_lon: number;
  readonly range_m?: number;
  readonly bearing_deg?: number;
}

export interface AnnotationClient {
  save(req: SaveAnnotationRequest): Promise<SaveAnnotationResult>;
  remove(entityId: string): Promise<void>;
}

export function createAnnotationClient(
  fetchImpl: typeof fetch = (input, init) => globalThis.fetch(input, init),
): AnnotationClient {
  return {
    async save(req) {
      const resp = await fetchImpl("/cop/annotations", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Accept: "application/json",
        },
        body: JSON.stringify(req),
      });
      const body = (await resp.json().catch(() => null)) as {
        ok?: boolean;
        result?: SaveAnnotationResult;
        error?: { message?: string };
      } | null;
      if (!resp.ok || !body?.ok || !body.result) {
        throw new Error(
          body?.error?.message ??
            `Annotation save failed (HTTP ${resp.status})`,
        );
      }
      return body.result;
    },

    async remove(entityId) {
      const resp = await fetchImpl(
        `/cop/annotations/${encodeURIComponent(entityId)}`,
        {
          method: "DELETE",
          headers: { Accept: "application/json" },
        },
      );
      const body = (await resp.json().catch(() => null)) as {
        ok?: boolean;
        error?: { message?: string };
      } | null;
      if (!resp.ok || !body?.ok) {
        throw new Error(
          body?.error?.message ??
            `Annotation delete failed (HTTP ${resp.status})`,
        );
      }
    },
  };
}
