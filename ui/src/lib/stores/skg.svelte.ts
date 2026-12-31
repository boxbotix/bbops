// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Complete 360 Studio
// Copyright (c) 2026 boxbotix
//
// Provenance: Adapted from ENTITY_STATES kv-watch store pattern in
// C360Studio/semboids ui/src/lib/stores/graph.svelte.ts
// @ 37dbdb088438a2601c8556d012ab2c33bec85da2 (MIT).

import { SvelteMap } from "svelte/reactivity";
import {
  type AnnotationGeometry,
  type AnnotationKind,
  isAnnotationKind,
  parseAnnotationGeometry,
} from "../director/annotations";
import { localNedToLla } from "../viewport/ned-grid";
import {
  type CompanionMode,
  type ControlAuthority,
  type HealthFlags,
  type LinkTier,
  MAX_MISSION_WIRE_SEQ,
  MISSION_UNREACHED_SEQ,
  type UxsDomainKind,
  type UxsMissionState,
  isCompanionMode,
  isControlAuthority,
  isFiniteNumber,
  isLinkTier,
  isNonNegativeInt,
  isRecord,
  isUxsDomainKind,
  isUxsMissionState,
  isValidEntityIdString,
  isValidHeadingDeg,
  isValidLatLon,
  parseFiniteTuple3,
  parseFiniteTuple4,
  parseHealthFlags,
  parseSixPartEntityId,
  parseVehicleEntityId,
} from "../uxs";
import {
  ManagedWebSocketClient,
  type WebSocketLike,
  type WsConnectionStatus,
} from "./ws-client";

export const DEFAULT_GRAPH_WS_PATH = "/ws/graph";
export const ENTITY_STATES_BUCKET = "ENTITY_STATES";

export const COP_FEED_STATUSES = [
  "live",
  "stale",
  "degraded",
  "disconnected",
  "unknown",
] as const;
export type CopFeedStatus = (typeof COP_FEED_STATUSES)[number];

export const COP_CONTACT_CATEGORIES = [
  "csapi-system",
  "air-traffic",
  "maritime-ais",
  "weather-cell",
  "geofence",
  "camera-sensor",
  "infrastructure",
] as const;
export type CopContactCategory = (typeof COP_CONTACT_CATEGORIES)[number];

export const COP_VIEWSHED_GEOMETRY_TYPES = [
  "Point",
  "LineString",
  "Polygon",
  "MultiPoint",
  "MultiLineString",
  "MultiPolygon",
] as const;
export type CopViewshedGeometryType =
  (typeof COP_VIEWSHED_GEOMETRY_TYPES)[number];

export interface CopViewshedGeometry {
  readonly type: CopViewshedGeometryType;
  readonly coordinates: unknown;
}

export interface ExternalContactFreshness {
  readonly status: CopFeedStatus;
  readonly stale: boolean;
  readonly ageSec: number | null;
  readonly ttlSec: number | null;
  readonly observedAtMs: number | null;
}

export interface DeadReckonedContactPose {
  readonly location: GeoLocation | null;
  readonly extrapolated: boolean;
  readonly dtSec: number;
  readonly freshness: ExternalContactFreshness;
}

export interface SkgTriple {
  subject: string;
  predicate: string;
  object: unknown;
  source: string;
  timestamp: string;
  confidence: number;
  context?: string;
  datatype?: string;
  expires_at?: string;
}

export interface GeoLocation {
  latitude: number;
  longitude: number;
  altitude: number | null;
}

export interface VehicleSysStatus {
  failsafes: number;
  crcErrors: number;
  loopDtUs: number;
  maxLoopDtUs: number;
  rttUs: number;
  hasSysStatus?: boolean;
}

export interface CopEntityBase {
  id: string;
  kind: "uxs-vehicle" | "external-contact" | "annotation" | "generic";
  title: string | null;
  location: GeoLocation | null;
  kvRevision: number;
  updatedAt: string | null;
  poisoned: boolean;
  poisonError: string | null;
  indexingProfile: string | null;
  source: string | null;
  observedAt: string | null;
  receivedAt: string | null;
  expiresAt: string | null;
  uncertaintyMeters: number | null;
  feedStatus: CopFeedStatus;
  ingestedAtMs?: number;
  poisonedAtMs?: number | null;
  triples: readonly SkgTriple[];
}

export interface VehicleMissionState {
  readonly hasMission: boolean;
  readonly state: UxsMissionState;
  readonly seq: number;
  readonly total: number;
  readonly hasMissionReached: boolean;
  readonly reachedSeq: number;
  readonly missionObservedAt: string | null;
  readonly missionReachedObservedAt: string | null;
}

export interface VehicleEntityState extends CopEntityBase {
  kind: "uxs-vehicle";
  org: string;
  platform: string;
  vehicleKey?: string;
  endpoint?: string;
  sysid: number;
  domain: UxsDomainKind;
  authority: ControlAuthority;
  companionMode: CompanionMode;
  linkTier: LinkTier;
  armed: boolean;
  healthFlags: HealthFlags;
  sysStatus: VehicleSysStatus;
  attitudeQuaternion: [number, number, number, number];
  attitudeRates: [number, number, number];
  ned: [number, number, number];
  velocityNed: [number, number, number];
  headingDeg: number;
  location: {
    latitude: number;
    longitude: number;
    altitude: number;
  };
  mission?: VehicleMissionState;
  hasSysStatus?: boolean;
  hasAttitude?: boolean;
  hasLocalPos?: boolean;
  hasGlobalPos?: boolean;
  hasHeading?: boolean;
  poseObservedAt?: string | null;
  localPosObservedAt?: string | null;
  localPosIngestedAtMs?: number | null;
  globalPosObservedAt?: string | null;
  poseIngestedAtMs?: number | null;
  poseIngestedLive?: boolean;
  hasMeasuredSafetyState?: boolean;
  stateObservedAt?: string | null;
  stateIngestedAtMs?: number | null;
  stateIngestedLive?: boolean;
  stateReplayedUnchanged?: boolean;
  stateProducerAgeMs?: number;
}

export interface ExternalContactEntityState extends CopEntityBase {
  kind: "external-contact";
  contactType: string | null;
  cotType?: string | null;
  category?: CopContactCategory | null;
  provider?: string | null;
  externalId?: string | null;
  sourceUri?: string | null;
  resultTime?: string | null;
  ttlSec?: number | null;
  staleFlag?: boolean | null;
  courseDeg?: number | null;
  speedMps?: number | null;
  verticalUncertaintyMeters?: number | null;
  viewshed?: CopViewshedGeometry | null;
  provenanceNetwork?: string | null;
}

export interface AnnotationEntityState extends CopEntityBase {
  kind: "annotation";
  annotationKind: AnnotationKind;
  role: string | null;
  author: string | null;
  notes: string | null;
  createdAt: string | null;
  geometry: AnnotationGeometry | null;
  rangeMeters: number | null;
  bearingDeg: number | null;
}

export interface GenericEntityState extends CopEntityBase {
  kind: "generic";
}

export type CopEntityState =
  | VehicleEntityState
  | ExternalContactEntityState
  | AnnotationEntityState
  | GenericEntityState;

export interface StoredEntityStateWire {
  id: string;
  triples: unknown[];
  updated_at?: string;
}

export interface SkgStoreOptions {
  url?: string;
  keepaliveIntervalMs?: number;
  initialBackoffMs?: number;
  maxBackoffMs?: number;
  now?: () => number;
  createSocket?: (url: string) => WebSocketLike;
}

export interface SkgStore {
  readonly status: WsConnectionStatus;
  readonly url: string;
  readonly synced: boolean;
  readonly lastSyncedRevision: number | null;
  readonly entities: SvelteMap<string, CopEntityState>;
  readonly vehicles: readonly VehicleEntityState[];
  readonly commandableVehicles: readonly VehicleEntityState[];
  readonly externalContacts: readonly ExternalContactEntityState[];
  readonly annotations: readonly AnnotationEntityState[];
  readonly malformedFrameCount: number;
  connect(overrideUrl?: string): void;
  disconnect(): void;
  getEntity(entityId: string | null | undefined): CopEntityState | null;
  getVehicle(entityId: string | null | undefined): VehicleEntityState | null;
  getCommandableVehicle(
    entityId: string | null | undefined,
  ): VehicleEntityState | null;
  onEntityUpdated?(
    listener: (entity: CopEntityState | null, entityId: string) => void,
  ): () => void;
  ingestRawFrame(rawText: string): void;
  reset(): void;
}

export function isVehicleEntity(
  entity: CopEntityState | null | undefined,
): entity is VehicleEntityState {
  return (
    entity !== null && entity !== undefined && entity.kind === "uxs-vehicle"
  );
}

export function isCommandableVehicle(
  entity: CopEntityState | null | undefined,
): entity is VehicleEntityState & { poisoned: false } {
  return isVehicleEntity(entity) && !entity.poisoned;
}

export function isExternalContactEntity(
  entity: CopEntityState | null | undefined,
): entity is ExternalContactEntityState {
  return (
    entity !== null &&
    entity !== undefined &&
    entity.kind === "external-contact"
  );
}

export function isAnnotationEntity(
  entity: CopEntityState | null | undefined,
): entity is AnnotationEntityState {
  return (
    entity !== null && entity !== undefined && entity.kind === "annotation"
  );
}

function normalizeKnownTimestamp(value: unknown): string | null {
  if (typeof value !== "string") {
    return null;
  }
  const trimmed = value.trim();
  if (trimmed.length === 0) {
    return null;
  }
  const epochMs = Date.parse(trimmed);
  if (Number.isNaN(epochMs) || epochMs <= 0) {
    return null;
  }
  return new Date(epochMs).toISOString();
}

function normalizeNonEmptyString(value: unknown): string | null {
  if (typeof value !== "string") {
    return null;
  }
  const trimmed = value.trim();
  return trimmed.length > 0 ? trimmed : null;
}

function parseFeedStatus(value: unknown): CopFeedStatus {
  if (
    typeof value === "string" &&
    (COP_FEED_STATUSES as readonly string[]).includes(value)
  ) {
    return value as CopFeedStatus;
  }
  return "unknown";
}

function parseCopContactCategory(value: unknown): CopContactCategory | null {
  if (
    typeof value === "string" &&
    (COP_CONTACT_CATEGORIES as readonly string[]).includes(value)
  ) {
    return value as CopContactCategory;
  }
  return null;
}

function isValidGeoJsonPosition(value: unknown): boolean {
  if (!Array.isArray(value) || (value.length !== 2 && value.length !== 3)) {
    return false;
  }
  const lon = value[0];
  const lat = value[1];
  if (!isValidLatLon(lat, lon)) {
    return false;
  }
  if (value.length === 3 && !isFiniteNumber(value[2])) {
    return false;
  }
  return true;
}

function isValidGeoJsonPositionList(value: unknown, minLen: number): boolean {
  if (!Array.isArray(value) || value.length < minLen) {
    return false;
  }
  return value.every((pt) => isValidGeoJsonPosition(pt));
}

function isValidGeoJsonRingList(value: unknown, minRingLen: number): boolean {
  if (!Array.isArray(value) || value.length === 0) {
    return false;
  }
  return value.every((ring) => isValidGeoJsonPositionList(ring, minRingLen));
}

function parseCopViewshedGeometry(value: unknown): CopViewshedGeometry | null {
  let candidate: unknown = value;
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
  if (
    !(COP_VIEWSHED_GEOMETRY_TYPES as readonly string[]).includes(candidate.type)
  ) {
    return null;
  }
  const coords = candidate.coordinates;
  let valid = false;
  switch (candidate.type as CopViewshedGeometryType) {
    case "Point":
      valid = isValidGeoJsonPosition(coords);
      break;
    case "LineString":
    case "MultiPoint":
      valid = isValidGeoJsonPositionList(coords, 1);
      break;
    case "Polygon":
      valid = isValidGeoJsonRingList(coords, 4);
      break;
    case "MultiLineString":
      valid = isValidGeoJsonRingList(coords, 1);
      break;
    case "MultiPolygon":
      valid =
        Array.isArray(coords) &&
        coords.length > 0 &&
        coords.every((poly) => isValidGeoJsonRingList(poly, 4));
      break;
  }
  if (!valid) {
    return null;
  }
  return {
    type: candidate.type as CopViewshedGeometryType,
    coordinates: coords,
  };
}

function isNonExtrapolatingContactType(
  value: string | null | undefined,
): boolean {
  const norm = value?.trim().toLowerCase() ?? "";
  return norm === "responder" || norm === "marker";
}

function hasNonExtrapolatingCopEntityIdKind(entityId: string): boolean {
  const sixParts = parseSixPartEntityId(entityId);
  if (sixParts === null) {
    return false;
  }
  const hasCopDomain = sixParts[3] === "cop" || sixParts[2] === "cop";
  return hasCopDomain && isNonExtrapolatingContactType(sixParts[4]);
}

/**
 * Explicit moving-contact dead-reckoning allowlist and per-category bounded
 * prediction horizon caps (seconds). Categories absent from this map (static
 * geofence, infrastructure, camera-sensor, weather-cell, or untyped contacts)
 * never extrapolate.
 */
export const MAX_DEAD_RECKONING_HORIZON_SEC: Readonly<
  Partial<Record<CopContactCategory, number>>
> = {
  "air-traffic": 30,
  "maritime-ais": 60,
  "csapi-system": 30,
};

/**
 * Evaluates external COP contact staleness strictly from source observation time
 * (`observedAt` = `sosa:phenomenonTime`) against `ttlSec`, `expiresAt`, or explicit
 * `staleFlag`, never treating `resultTime` or reconnect time as observation freshness.
 */
export function evaluateExternalContactFreshness(
  contact: ExternalContactEntityState,
  nowMs: number,
): ExternalContactFreshness {
  const observedAtMs =
    contact.observedAt !== null ? Date.parse(contact.observedAt) : Number.NaN;
  const validObservedMs = Number.isFinite(observedAtMs) ? observedAtMs : null;
  const ageSec =
    validObservedMs !== null && isFiniteNumber(nowMs)
      ? (nowMs - validObservedMs) / 1000
      : null;
  const ttlSec =
    contact.ttlSec !== undefined &&
    contact.ttlSec !== null &&
    isNonNegativeInt(contact.ttlSec)
      ? contact.ttlSec
      : null;

  if (contact.staleFlag === true || contact.feedStatus === "stale") {
    return {
      status: "stale",
      stale: true,
      ageSec,
      ttlSec,
      observedAtMs: validObservedMs,
    };
  }

  const expiresAtMs =
    contact.expiresAt !== null ? Date.parse(contact.expiresAt) : Number.NaN;
  if (Number.isFinite(expiresAtMs) && isFiniteNumber(nowMs)) {
    if (nowMs >= expiresAtMs) {
      return {
        status: "stale",
        stale: true,
        ageSec,
        ttlSec,
        observedAtMs: validObservedMs,
      };
    }
    const nonStaleStatus: CopFeedStatus =
      contact.feedStatus === "degraded" || contact.feedStatus === "disconnected"
        ? contact.feedStatus
        : "live";
    return {
      status: nonStaleStatus,
      stale: false,
      ageSec,
      ttlSec,
      observedAtMs: validObservedMs,
    };
  }

  if (validObservedMs !== null && ttlSec !== null && isFiniteNumber(nowMs)) {
    const elapsedMs = nowMs - validObservedMs;
    if (elapsedMs > ttlSec * 1000) {
      return {
        status: "stale",
        stale: true,
        ageSec,
        ttlSec,
        observedAtMs: validObservedMs,
      };
    }
    const nonStaleStatus: CopFeedStatus =
      contact.feedStatus === "degraded" || contact.feedStatus === "disconnected"
        ? contact.feedStatus
        : "live";
    return {
      status: nonStaleStatus,
      stale: false,
      ageSec,
      ttlSec,
      observedAtMs: validObservedMs,
    };
  }

  if (contact.staleFlag === false) {
    return {
      status: contact.feedStatus !== "unknown" ? contact.feedStatus : "live",
      stale: false,
      ageSec,
      ttlSec,
      observedAtMs: validObservedMs,
    };
  }

  return {
    status: contact.feedStatus,
    stale: false,
    ageSec,
    ttlSec,
    observedAtMs: validObservedMs,
  };
}

/**
 * Computes smoothly dead-reckoned WGS-84 position for allowlisted live moving
 * external contacts (`air-traffic` <= 30 s, `maritime-ais` <= 60 s, non-responder
 * `csapi-system` <= 30 s) in `rAF`, bounded strictly to `[0, min(ttlSec, maxHorizonSec)]`.
 * Future-skewed timestamps clamp to `0`, contacts hold position at the horizon
 * without jumping backward, and responders (TAK or non-TAK), markers, untyped
 * contacts, static categories, zero-speed contacts, and explicitly stale tracks
 * never extrapolate.
 */
export function deadReckonExternalContact(
  contact: ExternalContactEntityState,
  nowMs: number,
): DeadReckonedContactPose {
  const freshness = evaluateExternalContactFreshness(contact, nowMs);
  if (!contact.location) {
    return {
      location: null,
      extrapolated: false,
      dtSec: 0,
      freshness,
    };
  }

  const maxHorizonSec =
    contact.category !== undefined && contact.category !== null
      ? MAX_DEAD_RECKONING_HORIZON_SEC[contact.category]
      : undefined;
  const isResponderOrMarker =
    isNonExtrapolatingContactType(contact.contactType) ||
    hasNonExtrapolatingCopEntityIdKind(contact.id);
  const isTakProvenance =
    (contact.provenanceNetwork !== undefined &&
      contact.provenanceNetwork !== null &&
      contact.provenanceNetwork.toLowerCase().startsWith("tak:")) ||
    (contact.source !== null &&
      contact.source.toLowerCase().startsWith("tak:"));

  const courseDeg =
    contact.courseDeg !== undefined &&
    contact.courseDeg !== null &&
    isValidHeadingDeg(contact.courseDeg)
      ? contact.courseDeg
      : null;
  const speedMps =
    contact.speedMps !== undefined &&
    contact.speedMps !== null &&
    isFiniteNumber(contact.speedMps) &&
    contact.speedMps > 0
      ? contact.speedMps
      : null;

  if (
    maxHorizonSec === undefined ||
    isResponderOrMarker ||
    isTakProvenance ||
    contact.staleFlag === true ||
    contact.feedStatus === "stale" ||
    freshness.observedAtMs === null ||
    freshness.ttlSec === null ||
    freshness.ttlSec <= 0 ||
    courseDeg === null ||
    speedMps === null ||
    !isFiniteNumber(nowMs)
  ) {
    return {
      location: contact.location,
      extrapolated: false,
      dtSec: 0,
      freshness,
    };
  }

  const rawDtSec = (nowMs - freshness.observedAtMs) / 1000;
  if (rawDtSec <= 0) {
    return {
      location: contact.location,
      extrapolated: false,
      dtSec: 0,
      freshness,
    };
  }

  const horizonSec = Math.min(freshness.ttlSec, maxHorizonSec);
  const dtSec = Math.min(rawDtSec, horizonSec);
  const courseRad = (courseDeg * Math.PI) / 180;
  const distM = speedMps * dtSec;
  const northM = distM * Math.cos(courseRad);
  const eastM = distM * Math.sin(courseRad);
  const baseAlt = contact.location.altitude ?? 0;
  const moved = localNedToLla(
    [northM, eastM, 0],
    [contact.location.latitude, contact.location.longitude, baseAlt],
  );
  if (!moved) {
    return {
      location: contact.location,
      extrapolated: false,
      dtSec: 0,
      freshness,
    };
  }
  return {
    location: {
      latitude: moved[0],
      longitude: moved[1],
      altitude: contact.location.altitude,
    },
    extrapolated: dtSec > 0,
    dtSec,
    freshness,
  };
}

const GO_ZERO_TIME_NS = -62_135_596_800_000_000_000n; // 0001-01-01T00:00:00Z
const RFC3339_NANO_RE =
  /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/i;
const utf8Encoder = new TextEncoder();

export function parseTripleInstantNs(raw: string): bigint {
  const trimmed = raw.trim();
  if (trimmed.length === 0) {
    return GO_ZERO_TIME_NS;
  }
  const match = RFC3339_NANO_RE.exec(trimmed);
  if (match) {
    const frac = (match[7] ?? "").padEnd(9, "0");
    const tz = match[8]!.toUpperCase();
    const wholeSecIso = `${match[1]}-${match[2]}-${match[3]}T${match[4]}:${match[5]}:${match[6]}${tz}`;
    const utcMs = Date.parse(wholeSecIso);
    if (Number.isNaN(utcMs)) {
      return GO_ZERO_TIME_NS;
    }
    return BigInt(utcMs) * 1_000_000n + BigInt(frac);
  }
  const fallbackMs = Date.parse(trimmed);
  if (Number.isNaN(fallbackMs)) {
    return GO_ZERO_TIME_NS;
  }
  return BigInt(fallbackMs) * 1_000_000n;
}

const STRICT_VALIDATED_RFC3339_RE =
  /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d{1,9})?(Z|([+-])(\d{2}):(\d{2}))$/i;

/**
 * Validates strict RFC 3339 calendar/time syntax and parses to exact Unix epoch
 * nanoseconds via `parseTripleInstantNs` without `Date` millisecond truncation.
 * Returns `null` for missing, non-RFC-3339, invalid-calendar, or non-positive instants.
 */
export function parseValidatedRfc3339InstantNs(value: unknown): bigint | null {
  if (typeof value !== "string") {
    return null;
  }
  const trimmed = value.trim();
  const match = STRICT_VALIDATED_RFC3339_RE.exec(trimmed);
  if (!match) {
    return null;
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = Number(match[6]);
  if (
    month < 1 ||
    month > 12 ||
    day < 1 ||
    day > 31 ||
    hour > 23 ||
    minute > 59 ||
    second > 60
  ) {
    return null;
  }
  if (match[8] !== undefined) {
    const tzHour = Number(match[9]);
    const tzMin = Number(match[10]);
    if (tzHour > 23 || tzMin > 59) {
      return null;
    }
  }
  const isLeapYear = (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0;
  const maxDayInMonth =
    month === 2
      ? isLeapYear
        ? 29
        : 28
      : month === 4 || month === 6 || month === 9 || month === 11
        ? 30
        : 31;
  if (day > maxDayInMonth) {
    return null;
  }
  const instantNs = parseTripleInstantNs(trimmed);
  if (instantNs <= 0n) {
    return null;
  }
  return instantNs;
}

function normalizeKnownMissionTimestamp(value: unknown): string | null {
  if (typeof value !== "string") {
    return null;
  }
  const trimmed = value.trim();
  return parseValidatedRfc3339InstantNs(trimmed) !== null ? trimmed : null;
}

function compareUtf8Lexicographic(a: string, b: string): number {
  if (a === b) {
    return 0;
  }
  const bytesA = utf8Encoder.encode(a);
  const bytesB = utf8Encoder.encode(b);
  const limit = Math.min(bytesA.length, bytesB.length);
  for (let i = 0; i < limit; i += 1) {
    const diff = bytesA[i]! - bytesB[i]!;
    if (diff !== 0) {
      return diff;
    }
  }
  return bytesA.length - bytesB.length;
}

/**
 * Mirrors SemEngine alpha.7 `graph.EntityState.GetTriple` (`pickLatest`):
 * latest Timestamp wins; on equal Timestamp, lexicographically smaller Source
 * wins; on equal Timestamp and Source, the first stored assertion wins.
 */
function selectWinningTriple(
  incumbent: SkgTriple | undefined,
  candidate: SkgTriple,
): SkgTriple {
  if (incumbent === undefined) {
    return candidate;
  }
  const candTs = parseTripleInstantNs(candidate.timestamp);
  const bestTs = parseTripleInstantNs(incumbent.timestamp);
  if (candTs > bestTs) {
    return candidate;
  }
  if (
    candTs === bestTs &&
    compareUtf8Lexicographic(candidate.source, incumbent.source) < 0
  ) {
    return candidate;
  }
  return incumbent;
}

function parseSkgTriple(raw: unknown): SkgTriple | null {
  if (!isRecord(raw)) {
    return null;
  }
  if (typeof raw.subject !== "string" || typeof raw.predicate !== "string") {
    return null;
  }
  const triple: SkgTriple = {
    subject: raw.subject,
    predicate: raw.predicate,
    object: raw.object,
    source: typeof raw.source === "string" ? raw.source : "",
    timestamp: typeof raw.timestamp === "string" ? raw.timestamp : "",
    confidence: isFiniteNumber(raw.confidence) ? raw.confidence : 1.0,
  };
  if (typeof raw.context === "string" && raw.context.length > 0) {
    triple.context = raw.context;
  }
  if (typeof raw.datatype === "string" && raw.datatype.length > 0) {
    triple.datatype = raw.datatype;
  }
  if (typeof raw.expires_at === "string" && raw.expires_at.length > 0) {
    triple.expires_at = raw.expires_at;
  }
  return triple;
}

function extractCommonMetadata(
  id: string,
  triples: readonly SkgTriple[],
  byPredicate: Record<string, SkgTriple | undefined>,
  updatedAtRaw: unknown,
  kvRevision: number,
): Omit<CopEntityBase, "kind"> {
  const title = normalizeNonEmptyString(byPredicate["dc.terms.title"]?.object);
  const indexingProfile = normalizeNonEmptyString(
    byPredicate["entity.indexing.profile"]?.object,
  );
  const updatedAt = normalizeKnownTimestamp(updatedAtRaw);

  const latObj = byPredicate["geo.location.latitude"]?.object;
  const lonObj = byPredicate["geo.location.longitude"]?.object;
  const altObj = byPredicate["geo.location.altitude"]?.object;
  let location: GeoLocation | null = null;
  if (
    isFiniteNumber(latObj) &&
    isFiniteNumber(lonObj) &&
    isValidLatLon(latObj, lonObj)
  ) {
    location = {
      latitude: latObj,
      longitude: lonObj,
      altitude: isFiniteNumber(altObj) ? altObj : null,
    };
  }

  const explicitSource =
    normalizeNonEmptyString(byPredicate["cop.source.provider"]?.object) ??
    normalizeNonEmptyString(byPredicate["cop.contact.source"]?.object) ??
    normalizeNonEmptyString(byPredicate["cop.provenance.source"]?.object) ??
    normalizeNonEmptyString(byPredicate["prov.wasAttributedTo"]?.object);

  const explicitObserved =
    normalizeKnownTimestamp(byPredicate["cop.source.observedat"]?.object) ??
    normalizeKnownTimestamp(byPredicate["cop.time.observed"]?.object) ??
    normalizeKnownTimestamp(byPredicate["cop.contact.observed-at"]?.object) ??
    normalizeKnownTimestamp(byPredicate["cop.contact.observed_at"]?.object);

  const receivedAt =
    normalizeKnownTimestamp(byPredicate["cop.time.received"]?.object) ??
    normalizeKnownTimestamp(byPredicate["cop.contact.received-at"]?.object) ??
    normalizeKnownTimestamp(byPredicate["cop.contact.received_at"]?.object);

  const expiresAt =
    normalizeKnownTimestamp(byPredicate["cop.time.expires"]?.object) ??
    normalizeKnownTimestamp(byPredicate["cop.contact.expires-at"]?.object) ??
    normalizeKnownTimestamp(byPredicate["cop.contact.expires_at"]?.object);

  const rawUncertainty =
    byPredicate["cop.location.uncertainty-m"]?.object ??
    byPredicate["cop.location.uncertainty_m"]?.object ??
    byPredicate["geo.location.uncertainty-m"]?.object ??
    byPredicate["geo.location.uncertainty_m"]?.object ??
    byPredicate["cop.contact.ce-m"]?.object ??
    byPredicate["cop.contact.ce_m"]?.object;
  const uncertaintyMeters =
    isFiniteNumber(rawUncertainty) && rawUncertainty >= 0
      ? rawUncertainty
      : null;

  const rawFeedStatus =
    byPredicate["cop.feed.status"]?.object ??
    byPredicate["cop.contact.feed-status"]?.object ??
    byPredicate["cop.contact.feed_status"]?.object;

  return {
    id,
    title,
    location,
    kvRevision,
    updatedAt,
    poisoned: false,
    poisonError: null,
    poisonedAtMs: null,
    indexingProfile,
    source: explicitSource,
    observedAt: explicitObserved,
    receivedAt,
    expiresAt,
    uncertaintyMeters,
    feedStatus: parseFeedStatus(rawFeedStatus),
    triples,
  };
}

export function parseCopEntityState(
  stored: unknown,
  kvRevision: number,
  expectedKey?: string,
  ingestedAtMs?: number,
): CopEntityState | null {
  if (!isRecord(stored) || !isValidEntityIdString(stored.id)) {
    return null;
  }
  if (expectedKey !== undefined && stored.id !== expectedKey) {
    return null;
  }
  if (!Array.isArray(stored.triples)) {
    return null;
  }

  const triples: SkgTriple[] = [];
  const byPredicate: Record<string, SkgTriple | undefined> = Object.create(
    null,
  ) as Record<string, SkgTriple | undefined>;
  for (const rawTriple of stored.triples) {
    const parsed = parseSkgTriple(rawTriple);
    if (!parsed) {
      return null;
    }
    triples.push(parsed);
    byPredicate[parsed.predicate] = selectWinningTriple(
      byPredicate[parsed.predicate],
      parsed,
    );
  }

  const base = extractCommonMetadata(
    stored.id,
    triples,
    byPredicate,
    stored.updated_at,
    kvRevision,
  );
  if (ingestedAtMs !== undefined && isFiniteNumber(ingestedAtMs)) {
    base.ingestedAtMs = ingestedAtMs;
  }

  const vehicleIdentity = parseVehicleEntityId(stored.id);
  if (vehicleIdentity !== null) {
    const domain = byPredicate["uxs.domain.kind"]?.object;
    const authority = byPredicate["uxs.authority.state"]?.object;
    const companionMode = byPredicate["uxs.mode.companion"]?.object;
    const linkTier = byPredicate["uxs.link.tier"]?.object;
    const armed = byPredicate["uxs.health.armed"]?.object;
    const healthFlags = parseHealthFlags(
      byPredicate["uxs.health.flags"]?.object,
    );
    const failsafes = byPredicate["uxs.health.failsafes"]?.object;
    const crcErrors = byPredicate["uxs.health.crcerrors"]?.object;
    const loopDtUs = byPredicate["uxs.health.loopdtus"]?.object;
    const maxLoopDtUs = byPredicate["uxs.health.maxloopdtus"]?.object;
    const rttUs = byPredicate["uxs.health.rttus"]?.object;
    const quat = parseFiniteTuple4(
      byPredicate["uxs.attitude.quaternion"]?.object,
    );
    const rates = parseFiniteTuple3(byPredicate["uxs.attitude.rates"]?.object);
    const ned = parseFiniteTuple3(byPredicate["uxs.kinematics.ned"]?.object);
    const vx = byPredicate["uxs.kinematics.vx"]?.object;
    const vy = byPredicate["uxs.kinematics.vy"]?.object;
    const vz = byPredicate["uxs.kinematics.vz"]?.object;
    const headingDeg = byPredicate["uxs.kinematics.headingdeg"]?.object;
    const lat = byPredicate["geo.location.latitude"]?.object;
    const lon = byPredicate["geo.location.longitude"]?.object;
    const alt = byPredicate["geo.location.altitude"]?.object;

    if (
      isUxsDomainKind(domain) &&
      isControlAuthority(authority) &&
      isCompanionMode(companionMode) &&
      isLinkTier(linkTier) &&
      typeof armed === "boolean" &&
      healthFlags !== null &&
      isNonNegativeInt(failsafes) &&
      isNonNegativeInt(crcErrors) &&
      isNonNegativeInt(loopDtUs) &&
      isNonNegativeInt(maxLoopDtUs) &&
      isNonNegativeInt(rttUs) &&
      quat !== null &&
      rates !== null &&
      ned !== null &&
      isFiniteNumber(vx) &&
      isFiniteNumber(vy) &&
      isFiniteNumber(vz) &&
      isValidHeadingDeg(headingDeg) &&
      isFiniteNumber(lat) &&
      isFiniteNumber(lon) &&
      isValidLatLon(lat, lon) &&
      isFiniteNumber(alt)
    ) {
      let latestUxsTriple: SkgTriple | undefined;
      let latestMeasuredUxsTriple: SkgTriple | undefined;
      for (const triple of triples) {
        if (triple.predicate.startsWith("uxs.")) {
          latestUxsTriple = selectWinningTriple(latestUxsTriple, triple);
          if (
            triple.confidence > 0 &&
            normalizeKnownTimestamp(triple.timestamp) !== null
          ) {
            latestMeasuredUxsTriple = selectWinningTriple(
              latestMeasuredUxsTriple,
              triple,
            );
          }
        }
      }
      const posePredicates = [
        "uxs.attitude.quaternion",
        "uxs.attitude.rates",
        "uxs.kinematics.ned",
        "uxs.kinematics.vx",
        "uxs.kinematics.vy",
        "uxs.kinematics.vz",
        "uxs.kinematics.headingdeg",
        "geo.location.latitude",
        "geo.location.longitude",
        "geo.location.altitude",
      ] as const;

      const latestBySource = collectLatestTimestampNsBySource(triples);
      let hasMeasuredSafetyState = true;
      let oldestMeasuredSafetyTriple: SkgTriple | undefined;
      let maxSafetyProducerLagMs = 0;
      for (const pred of REQUIRED_SAFETY_PREDICATES) {
        const candidate = byPredicate[pred];
        if (!isMeasuredSkgAssertion(candidate)) {
          hasMeasuredSafetyState = false;
          oldestMeasuredSafetyTriple = undefined;
          maxSafetyProducerLagMs = 0;
          break;
        }
        const candNs = parseTripleInstantNs(candidate.timestamp);
        const latestSourceNs = latestBySource[candidate.source] ?? candNs;
        if (latestSourceNs > candNs) {
          const lagMs = Math.floor(Number(latestSourceNs - candNs) / 1_000_000);
          if (lagMs > maxSafetyProducerLagMs) {
            maxSafetyProducerLagMs = lagMs;
          }
        }
        if (
          oldestMeasuredSafetyTriple === undefined ||
          candNs < parseTripleInstantNs(oldestMeasuredSafetyTriple.timestamp)
        ) {
          oldestMeasuredSafetyTriple = candidate;
        }
      }

      let latestPoseTriple: SkgTriple | undefined;
      for (const pred of posePredicates) {
        const candidate = byPredicate[pred];
        if (isMeasuredSkgAssertion(candidate)) {
          latestPoseTriple = selectWinningTriple(latestPoseTriple, candidate);
        }
      }

      const loopDtTriple = byPredicate["uxs.health.loopdtus"];
      const maxLoopDtTriple = byPredicate["uxs.health.maxloopdtus"];
      const rttTriple = byPredicate["uxs.health.rttus"];
      const quatTriple = byPredicate["uxs.attitude.quaternion"];
      const nedTriple = byPredicate["uxs.kinematics.ned"];
      const hdgTriple = byPredicate["uxs.kinematics.headingdeg"];
      const latTriple = byPredicate["geo.location.latitude"];
      const lonTriple = byPredicate["geo.location.longitude"];
      const hasNonZeroTiming =
        loopDtUs !== 0 || maxLoopDtUs !== 0 || rttUs !== 0;
      const hasSysStatus =
        isMeasuredSkgAssertion(loopDtTriple) &&
        isMeasuredSkgAssertion(maxLoopDtTriple) &&
        isMeasuredSkgAssertion(rttTriple) &&
        (loopDtTriple.context === "measured" ||
          maxLoopDtTriple.context === "measured" ||
          rttTriple.context === "measured" ||
          hasNonZeroTiming);
      const quatNormSq =
        quat[0] * quat[0] +
        quat[1] * quat[1] +
        quat[2] * quat[2] +
        quat[3] * quat[3];
      const wrappedHeading = ((headingDeg % 360) + 360) % 360;
      const headingDistFromNorth = Math.min(
        wrappedHeading,
        360 - wrappedHeading,
      );
      const hasNonZeroRates =
        rates[0] !== 0 || rates[1] !== 0 || rates[2] !== 0;
      const isUnmeasuredIdentityQuat =
        quatTriple?.context !== "measured" &&
        Math.abs(quat[0] - 1) < 1e-9 &&
        Math.abs(quat[1]) < 1e-9 &&
        Math.abs(quat[2]) < 1e-9 &&
        Math.abs(quat[3]) < 1e-9 &&
        (headingDistFromNorth > 0.5 || !hasNonZeroRates);
      const hasAttitude =
        isMeasuredSkgAssertion(quatTriple) &&
        quatNormSq >= 1e-6 &&
        !isUnmeasuredIdentityQuat;
      const hasNonZeroLocalKinematics =
        ned[0] !== 0 ||
        ned[1] !== 0 ||
        ned[2] !== 0 ||
        vx !== 0 ||
        vy !== 0 ||
        vz !== 0;
      const hasLocalPos =
        isMeasuredSkgAssertion(nedTriple) &&
        (nedTriple.context === "measured" || hasNonZeroLocalKinematics);
      const hasGlobalPos =
        isMeasuredSkgAssertion(latTriple) &&
        isMeasuredSkgAssertion(lonTriple) &&
        (latTriple.context === "measured" ||
          lat !== 0 ||
          lon !== 0 ||
          alt !== 0);
      const hasHeading =
        isMeasuredSkgAssertion(hdgTriple) &&
        (hdgTriple.context === "measured" || headingDeg !== 0 || hasAttitude);

      const missionStateTriple = byPredicate["uxs.mission.state"];
      const missionSeqTriple = byPredicate["uxs.mission.seq"];
      const missionTotalTriple = byPredicate["uxs.mission.total"];
      const missionReachedTriple = byPredicate["uxs.mission.reachedseq"];
      const rawMissionState = missionStateTriple?.object;
      const rawMissionSeq = missionSeqTriple?.object;
      const rawMissionTotal = missionTotalTriple?.object;
      const hasMission =
        isMeasuredSkgAssertion(missionStateTriple) &&
        isMeasuredSkgAssertion(missionSeqTriple) &&
        isMeasuredSkgAssertion(missionTotalTriple) &&
        isUxsMissionState(rawMissionState) &&
        isNonNegativeInt(rawMissionSeq) &&
        rawMissionSeq <= MAX_MISSION_WIRE_SEQ &&
        isNonNegativeInt(rawMissionTotal) &&
        rawMissionTotal <= MAX_MISSION_WIRE_SEQ;
      const latestMissionTriple = hasMission
        ? selectWinningTriple(
            selectWinningTriple(missionStateTriple, missionSeqTriple),
            missionTotalTriple,
          )
        : undefined;
      const missionObservedAt = hasMission
        ? normalizeKnownMissionTimestamp(latestMissionTriple?.timestamp)
        : null;

      const rawReachedSeq = missionReachedTriple?.object;
      const hasMissionReached =
        isMeasuredSkgAssertion(missionReachedTriple) &&
        isNonNegativeInt(rawReachedSeq) &&
        rawReachedSeq <= MAX_MISSION_WIRE_SEQ;
      const missionReachedObservedAt = hasMissionReached
        ? normalizeKnownMissionTimestamp(missionReachedTriple?.timestamp)
        : null;

      const mission: VehicleMissionState = {
        hasMission,
        state: hasMission ? rawMissionState : "unknown",
        seq: hasMission ? rawMissionSeq : 0,
        total: hasMission ? rawMissionTotal : 0,
        hasMissionReached,
        reachedSeq: hasMissionReached ? rawReachedSeq : MISSION_UNREACHED_SEQ,
        missionObservedAt,
        missionReachedObservedAt,
      };

      const poseObservedAt = normalizeKnownTimestamp(
        latestPoseTriple?.timestamp,
      );
      const localPosObservedAt = hasLocalPos
        ? normalizeKnownTimestamp(nedTriple?.timestamp)
        : null;
      const latestGlobalPosTriple =
        latTriple !== undefined && lonTriple !== undefined
          ? selectWinningTriple(latTriple, lonTriple)
          : (latTriple ?? lonTriple);
      const globalPosObservedAt = hasGlobalPos
        ? normalizeKnownTimestamp(latestGlobalPosTriple?.timestamp)
        : null;
      const stateObservedAt = hasMeasuredSafetyState
        ? (oldestMeasuredSafetyTriple?.timestamp.trim() ?? null)
        : null;
      const vehicleObservedAt =
        base.observedAt ??
        normalizeKnownTimestamp(
          latestMeasuredUxsTriple?.timestamp ?? latestUxsTriple?.timestamp,
        );
      const vehicleSource =
        base.source ?? normalizeNonEmptyString(latestUxsTriple?.source);
      return {
        ...base,
        source: vehicleSource,
        observedAt: vehicleObservedAt,
        hasMeasuredSafetyState,
        stateObservedAt,
        stateProducerAgeMs: maxSafetyProducerLagMs,
        poseObservedAt,
        localPosObservedAt,
        globalPosObservedAt,
        hasSysStatus,
        hasAttitude,
        hasLocalPos,
        hasGlobalPos,
        hasHeading,
        kind: "uxs-vehicle",
        org: vehicleIdentity.org,
        platform: vehicleIdentity.platform,
        vehicleKey: vehicleIdentity.vehicleKey,
        ...(vehicleIdentity.endpoint !== undefined
          ? { endpoint: vehicleIdentity.endpoint }
          : {}),
        sysid: vehicleIdentity.sysid,
        domain,
        authority,
        companionMode,
        linkTier,
        armed,
        healthFlags,
        sysStatus: {
          failsafes,
          crcErrors,
          loopDtUs,
          maxLoopDtUs,
          rttUs,
          hasSysStatus,
        },
        attitudeQuaternion: quat,
        attitudeRates: rates,
        ned,
        velocityNed: [vx, vy, vz],
        headingDeg,
        location: {
          latitude: lat,
          longitude: lon,
          altitude: alt,
        },
        mission,
      };
    }
  }

  const sixParts = parseSixPartEntityId(stored.id);
  const rawAnnKind = byPredicate["cop.annotation.kind"]?.object;
  const isAnnotationId =
    sixParts !== null && sixParts[3] === "cop" && sixParts[4] === "annotation";
  if (isAnnotationId || rawAnnKind !== undefined) {
    const annotationKind: AnnotationKind = isAnnotationKind(rawAnnKind)
      ? rawAnnKind
      : "pin";
    const geometry = parseAnnotationGeometry(
      byPredicate["cop.annotation.geometry"]?.object,
    );
    const rawRange = byPredicate["cop.annotation.rangem"]?.object;
    const rangeMeters =
      isFiniteNumber(rawRange) && rawRange >= 0 ? rawRange : null;
    const rawBearing = byPredicate["cop.annotation.bearingdeg"]?.object;
    const bearingDeg = isValidHeadingDeg(rawBearing) ? rawBearing : null;
    return {
      ...base,
      kind: "annotation",
      annotationKind,
      role: normalizeNonEmptyString(byPredicate["cop.annotation.role"]?.object),
      author: normalizeNonEmptyString(
        byPredicate["cop.annotation.author"]?.object,
      ),
      notes: normalizeNonEmptyString(
        byPredicate["cop.annotation.notes"]?.object,
      ),
      createdAt: normalizeKnownTimestamp(
        byPredicate["cop.annotation.createdat"]?.object,
      ),
      updatedAt:
        normalizeKnownTimestamp(
          byPredicate["cop.annotation.updatedat"]?.object,
        ) ?? base.updatedAt,
      geometry,
      rangeMeters,
      bearingDeg,
    };
  }

  const hasCopDomain =
    sixParts !== null && (sixParts[3] === "cop" || sixParts[2] === "cop");
  const hasCopPredicate = triples.some((t) => t.predicate.startsWith("cop."));
  if (hasCopDomain || hasCopPredicate) {
    const category = parseCopContactCategory(
      byPredicate["cop.contact.category"]?.object,
    );
    const provider = normalizeNonEmptyString(
      byPredicate["cop.source.provider"]?.object,
    );
    const externalId =
      normalizeNonEmptyString(byPredicate["cop.source.externalid"]?.object) ??
      normalizeNonEmptyString(
        byPredicate["cop.provenance.external-id"]?.object,
      );
    const sourceUri = normalizeNonEmptyString(
      byPredicate["cop.source.uri"]?.object,
    );
    const resultTime = normalizeKnownTimestamp(
      byPredicate["cop.source.resulttime"]?.object,
    );
    const rawTtl = byPredicate["cop.source.ttlsec"]?.object;
    const ttlSec = isNonNegativeInt(rawTtl) ? rawTtl : null;
    const rawStale = byPredicate["cop.source.stale"]?.object;
    const staleFlag = typeof rawStale === "boolean" ? rawStale : null;
    const rawCourse = byPredicate["cop.kinematics.course"]?.object;
    const courseDeg = isValidHeadingDeg(rawCourse) ? rawCourse : null;
    const rawSpeed =
      byPredicate["cop.kinematics.speed-mps"]?.object ??
      byPredicate["cop.kinematics.speedmps"]?.object;
    const speedMps =
      isFiniteNumber(rawSpeed) && rawSpeed >= 0 ? rawSpeed : null;
    const rawVertUnc =
      byPredicate["cop.location.vertical-uncertainty-m"]?.object;
    const verticalUncertaintyMeters =
      isFiniteNumber(rawVertUnc) && rawVertUnc >= 0 ? rawVertUnc : null;
    const cotType = normalizeNonEmptyString(
      byPredicate["cop.contact.cot-type"]?.object,
    );
    const viewshed = parseCopViewshedGeometry(
      byPredicate["cop.sensor.viewshed"]?.object,
    );
    const provenanceNetwork = normalizeNonEmptyString(
      byPredicate["cop.provenance.network"]?.object,
    );
    const rawContactType = normalizeNonEmptyString(
      byPredicate["cop.contact.type"]?.object,
    );
    const rawMarkerType = normalizeNonEmptyString(
      byPredicate["cop.marker.type"]?.object,
    );
    const contactType = isNonExtrapolatingContactType(rawContactType)
      ? rawContactType
      : isNonExtrapolatingContactType(rawMarkerType)
        ? rawMarkerType
        : (rawContactType ??
          rawMarkerType ??
          category ??
          (hasCopDomain && sixParts ? sixParts[4] : null));
    return {
      ...base,
      kind: "external-contact",
      contactType,
      cotType,
      category,
      provider,
      externalId,
      sourceUri,
      resultTime,
      ttlSec,
      staleFlag,
      courseDeg,
      speedMps,
      verticalUncertaintyMeters,
      viewshed,
      provenanceNetwork,
    };
  }

  return {
    ...base,
    kind: "generic",
  };
}

function buildPoisonedEntity(
  key: string,
  prior: CopEntityState | undefined,
  revision: number,
  errorMessage: string,
  ingestedAtMs?: number,
): CopEntityState {
  const poisonedAtMs =
    prior?.poisoned &&
    prior.kvRevision === revision &&
    prior.poisonedAtMs !== undefined
      ? prior.poisonedAtMs
      : (ingestedAtMs ?? null);
  if (prior !== undefined) {
    return {
      ...prior,
      kvRevision: revision,
      poisoned: true,
      poisonError: errorMessage,
      poisonedAtMs,
      ...(ingestedAtMs !== undefined ? { ingestedAtMs } : {}),
    };
  }
  const sixParts = parseSixPartEntityId(key);
  if (
    sixParts !== null &&
    sixParts[3] === "cop" &&
    sixParts[4] === "annotation"
  ) {
    return {
      id: key,
      kind: "annotation",
      annotationKind: "pin",
      role: null,
      author: null,
      notes: null,
      createdAt: null,
      geometry: null,
      rangeMeters: null,
      bearingDeg: null,
      title: null,
      location: null,
      kvRevision: revision,
      updatedAt: null,
      poisoned: true,
      poisonError: errorMessage,
      poisonedAtMs,
      indexingProfile: null,
      source: null,
      observedAt: null,
      receivedAt: null,
      expiresAt: null,
      uncertaintyMeters: null,
      feedStatus: "unknown",
      ...(ingestedAtMs !== undefined ? { ingestedAtMs } : {}),
      triples: [],
    };
  }
  if (sixParts !== null && (sixParts[3] === "cop" || sixParts[2] === "cop")) {
    return {
      id: key,
      kind: "external-contact",
      contactType: sixParts[4],
      title: null,
      location: null,
      kvRevision: revision,
      updatedAt: null,
      poisoned: true,
      poisonError: errorMessage,
      poisonedAtMs,
      indexingProfile: null,
      source: null,
      observedAt: null,
      receivedAt: null,
      expiresAt: null,
      uncertaintyMeters: null,
      feedStatus: "unknown",
      ...(ingestedAtMs !== undefined ? { ingestedAtMs } : {}),
      triples: [],
    };
  }
  return {
    id: key,
    kind: "generic",
    title: null,
    location: null,
    kvRevision: revision,
    updatedAt: null,
    poisoned: true,
    poisonError: errorMessage,
    poisonedAtMs,
    indexingProfile: null,
    source: null,
    observedAt: null,
    receivedAt: null,
    expiresAt: null,
    uncertaintyMeters: null,
    feedStatus: "unknown",
    ...(ingestedAtMs !== undefined ? { ingestedAtMs } : {}),
    triples: [],
  };
}

function tuplesEqual(a: readonly number[], b: readonly number[]): boolean {
  if (a.length !== b.length) {
    return false;
  }
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) {
      return false;
    }
  }
  return true;
}

const EXPIRED_POSE_RECEIPT_MS = -1e15;

function didVehiclePoseAdvance(
  prior: CopEntityState | undefined,
  next: VehicleEntityState,
): boolean {
  if (!next.poseObservedAt) {
    return false;
  }
  if (
    prior === undefined ||
    prior.kind !== "uxs-vehicle" ||
    !prior.poseObservedAt
  ) {
    return true;
  }
  const nextNs = parseTripleInstantNs(next.poseObservedAt);
  const priorNs = parseTripleInstantNs(prior.poseObservedAt);
  if (nextNs > priorNs) {
    return true;
  }
  if (nextNs < priorNs) {
    return false;
  }
  return (
    next.hasAttitude !== prior.hasAttitude ||
    next.hasLocalPos !== prior.hasLocalPos ||
    next.hasGlobalPos !== prior.hasGlobalPos ||
    next.hasHeading !== prior.hasHeading ||
    next.headingDeg !== prior.headingDeg ||
    next.location.latitude !== prior.location.latitude ||
    next.location.longitude !== prior.location.longitude ||
    next.location.altitude !== prior.location.altitude ||
    !tuplesEqual(next.attitudeQuaternion, prior.attitudeQuaternion) ||
    !tuplesEqual(next.attitudeRates, prior.attitudeRates) ||
    !tuplesEqual(next.ned, prior.ned) ||
    !tuplesEqual(next.velocityNed, prior.velocityNed)
  );
}

interface VehiclePoseHighWater {
  observedNs: bigint;
  pose: VehicleEntityState;
  ingestedAtMs: number | null;
  ingestedLive: boolean;
  localObservedNs?: bigint;
  localIngestedAtMs?: number | null;
}

function applyVehiclePoseReceipt(
  highWater: VehiclePoseHighWater | undefined,
  next: VehicleEntityState,
  receiptMs: number,
  isLivePostSync: boolean,
): VehiclePoseHighWater | undefined {
  const nextPoseObs = next.poseObservedAt;
  const hasMeasuredLocal =
    next.hasLocalPos === true &&
    typeof next.localPosObservedAt === "string" &&
    next.localPosObservedAt.length > 0;
  if (!nextPoseObs) {
    next.poseIngestedAtMs =
      highWater !== undefined ? EXPIRED_POSE_RECEIPT_MS : null;
    next.poseIngestedLive = false;
    next.localPosIngestedAtMs =
      highWater?.localObservedNs !== undefined ? EXPIRED_POSE_RECEIPT_MS : null;
    return highWater;
  }

  const nextNs = parseTripleInstantNs(nextPoseObs);
  let nextLocalObservedNs = highWater?.localObservedNs;
  let nextLocalIngestedAtMs = highWater?.localIngestedAtMs ?? null;
  if (!hasMeasuredLocal) {
    next.localPosIngestedAtMs =
      highWater?.localObservedNs !== undefined ? EXPIRED_POSE_RECEIPT_MS : null;
  } else {
    const localNs = parseTripleInstantNs(next.localPosObservedAt!);
    const localProducerLagMs =
      nextNs > localNs ? Math.floor(Number(nextNs - localNs) / 1_000_000) : 0;
    const projectedLocalReceiptMs = receiptMs - localProducerLagMs;
    if (
      highWater?.localObservedNs === undefined ||
      localNs > highWater.localObservedNs
    ) {
      next.localPosIngestedAtMs = projectedLocalReceiptMs;
      nextLocalObservedNs = localNs;
      nextLocalIngestedAtMs = projectedLocalReceiptMs;
    } else if (localNs < highWater.localObservedNs) {
      next.localPosIngestedAtMs = EXPIRED_POSE_RECEIPT_MS;
    } else if (
      highWater !== undefined &&
      (!tuplesEqual(next.ned, highWater.pose.ned) ||
        !tuplesEqual(next.velocityNed, highWater.pose.velocityNed))
    ) {
      next.localPosIngestedAtMs = projectedLocalReceiptMs;
      nextLocalObservedNs = localNs;
      nextLocalIngestedAtMs = projectedLocalReceiptMs;
    } else {
      next.localPosIngestedAtMs =
        isLivePostSync &&
        highWater?.localIngestedAtMs !== null &&
        highWater?.localIngestedAtMs !== undefined
          ? Math.min(highWater.localIngestedAtMs, projectedLocalReceiptMs)
          : (highWater?.localIngestedAtMs ??
            (isLivePostSync ? null : EXPIRED_POSE_RECEIPT_MS));
      nextLocalObservedNs = localNs;
      nextLocalIngestedAtMs = next.localPosIngestedAtMs;
    }
  }

  if (highWater === undefined || nextNs > highWater.observedNs) {
    next.poseIngestedAtMs = receiptMs;
    next.poseIngestedLive = isLivePostSync;
    return {
      observedNs: nextNs,
      pose: next,
      ingestedAtMs: next.poseIngestedAtMs,
      ingestedLive: next.poseIngestedLive,
      localObservedNs: nextLocalObservedNs,
      localIngestedAtMs: nextLocalIngestedAtMs,
    };
  }

  if (nextNs < highWater.observedNs) {
    next.poseIngestedAtMs = EXPIRED_POSE_RECEIPT_MS;
    next.poseIngestedLive = false;
    return {
      ...highWater,
      localObservedNs: nextLocalObservedNs,
      localIngestedAtMs: nextLocalIngestedAtMs,
    };
  }

  if (didVehiclePoseAdvance(highWater.pose, next)) {
    next.poseIngestedAtMs = receiptMs;
    next.poseIngestedLive = isLivePostSync;
    return {
      observedNs: nextNs,
      pose: next,
      ingestedAtMs: next.poseIngestedAtMs,
      ingestedLive: next.poseIngestedLive,
      localObservedNs: nextLocalObservedNs,
      localIngestedAtMs: nextLocalIngestedAtMs,
    };
  }

  next.poseIngestedAtMs =
    highWater.ingestedAtMs ?? (isLivePostSync ? null : EXPIRED_POSE_RECEIPT_MS);
  next.poseIngestedLive = isLivePostSync ? highWater.ingestedLive : false;
  if (!isLivePostSync) {
    return {
      observedNs: highWater.observedNs,
      pose: next,
      ingestedAtMs: next.poseIngestedAtMs,
      ingestedLive: false,
      localObservedNs: nextLocalObservedNs,
      localIngestedAtMs: nextLocalIngestedAtMs,
    };
  }
  return {
    ...highWater,
    localObservedNs: nextLocalObservedNs,
    localIngestedAtMs: nextLocalIngestedAtMs,
  };
}

const REQUIRED_SAFETY_PREDICATES = [
  "uxs.domain.kind",
  "uxs.authority.state",
  "uxs.mode.companion",
  "uxs.link.tier",
  "uxs.health.armed",
  "uxs.health.flags",
] as const;

type RequiredSafetyPredicate = (typeof REQUIRED_SAFETY_PREDICATES)[number];

function isMeasuredSkgAssertion(
  triple: SkgTriple | undefined,
): triple is SkgTriple {
  return (
    triple !== undefined &&
    triple.confidence > 0 &&
    normalizeKnownTimestamp(triple.timestamp) !== null
  );
}

function collectLatestTimestampNsBySource(
  triples: readonly SkgTriple[],
): Record<string, bigint | undefined> {
  const latestBySource: Record<string, bigint | undefined> = Object.create(
    null,
  ) as Record<string, bigint | undefined>;
  for (const triple of triples) {
    if (normalizeKnownTimestamp(triple.timestamp) === null) {
      continue;
    }
    const tsNs = parseTripleInstantNs(triple.timestamp);
    const prevNs = latestBySource[triple.source];
    if (prevNs === undefined || tsNs > prevNs) {
      latestBySource[triple.source] = tsNs;
    }
  }
  return latestBySource;
}

interface SafetyPredicateReceipt {
  observedNs: bigint;
  ingestedAtMs: number;
  ingestedLive: boolean;
  replayedUnchanged: boolean;
}

interface VehicleStateHighWater {
  predicates: Record<RequiredSafetyPredicate, SafetyPredicateReceipt>;
  disconnectedSinceAdvance: boolean;
}

function applyVehicleStateReceipt(
  highWater: VehicleStateHighWater | undefined,
  next: VehicleEntityState,
  receiptMs: number,
  isLivePostSync: boolean,
  hasPriorSyncedSession: boolean,
): VehicleStateHighWater | undefined {
  const nextStateObs =
    next.stateObservedAt !== undefined ? next.stateObservedAt : next.observedAt;
  if (next.hasMeasuredSafetyState === false || !nextStateObs) {
    next.stateIngestedAtMs =
      highWater !== undefined ? EXPIRED_POSE_RECEIPT_MS : null;
    next.stateIngestedLive = false;
    next.stateReplayedUnchanged = false;
    next.stateProducerAgeMs = 0;
    if (
      hasPriorSyncedSession &&
      highWater !== undefined &&
      !highWater.disconnectedSinceAdvance
    ) {
      return {
        ...highWater,
        disconnectedSinceAdvance: true,
      };
    }
    return highWater;
  }

  const winningByPredicate: Record<string, SkgTriple | undefined> =
    Object.create(null) as Record<string, SkgTriple | undefined>;
  for (const triple of next.triples) {
    winningByPredicate[triple.predicate] = selectWinningTriple(
      winningByPredicate[triple.predicate],
      triple,
    );
  }
  for (const pred of REQUIRED_SAFETY_PREDICATES) {
    if (!isMeasuredSkgAssertion(winningByPredicate[pred])) {
      next.stateIngestedAtMs =
        highWater !== undefined ? EXPIRED_POSE_RECEIPT_MS : null;
      next.stateIngestedLive = false;
      next.stateReplayedUnchanged = false;
      next.stateProducerAgeMs = 0;
      return highWater;
    }
  }

  const latestBySource = collectLatestTimestampNsBySource(next.triples);
  const crossedDisconnect =
    hasPriorSyncedSession || Boolean(highWater?.disconnectedSinceAdvance);

  const nextHighWaterPredicates = {} as Record<
    RequiredSafetyPredicate,
    SafetyPredicateReceipt
  >;
  let minIngestedAtMs = Number.POSITIVE_INFINITY;
  let allIngestedLive = true;
  let anyReplayedUnchanged = false;
  let maxProducerLagMs = 0;

  for (const pred of REQUIRED_SAFETY_PREDICATES) {
    const candidate = winningByPredicate[pred]!;
    const candNs = parseTripleInstantNs(candidate.timestamp);
    const latestProducerNs = latestBySource[candidate.source] ?? candNs;
    const producerLagMs =
      latestProducerNs > candNs
        ? Math.floor(Number(latestProducerNs - candNs) / 1_000_000)
        : 0;
    if (producerLagMs > maxProducerLagMs) {
      maxProducerLagMs = producerLagMs;
    }
    const projectedReceiptMs = receiptMs - producerLagMs;
    const priorPred = highWater?.predicates[pred];

    let effectivePred: SafetyPredicateReceipt;
    if (priorPred === undefined || candNs > priorPred.observedNs) {
      effectivePred = {
        observedNs: candNs,
        ingestedAtMs: projectedReceiptMs,
        ingestedLive: isLivePostSync,
        replayedUnchanged: false,
      };
      nextHighWaterPredicates[pred] = effectivePred;
    } else if (candNs < priorPred.observedNs) {
      effectivePred = {
        observedNs: candNs,
        ingestedAtMs: EXPIRED_POSE_RECEIPT_MS,
        ingestedLive: false,
        replayedUnchanged: crossedDisconnect || priorPred.replayedUnchanged,
      };
      nextHighWaterPredicates[pred] = crossedDisconnect
        ? {
            ...priorPred,
            ingestedLive: false,
            replayedUnchanged: true,
          }
        : priorPred;
    } else {
      const replayed = crossedDisconnect || priorPred.replayedUnchanged;
      effectivePred = {
        observedNs: priorPred.observedNs,
        ingestedAtMs:
          isLivePostSync && !replayed
            ? Math.min(priorPred.ingestedAtMs, projectedReceiptMs)
            : priorPred.ingestedAtMs,
        ingestedLive: replayed ? false : priorPred.ingestedLive,
        replayedUnchanged: replayed,
      };
      nextHighWaterPredicates[pred] = effectivePred;
    }

    if (effectivePred.ingestedAtMs < minIngestedAtMs) {
      minIngestedAtMs = effectivePred.ingestedAtMs;
    }
    if (!effectivePred.ingestedLive) {
      allIngestedLive = false;
    }
    if (effectivePred.replayedUnchanged) {
      anyReplayedUnchanged = true;
    }
  }

  next.stateIngestedAtMs = minIngestedAtMs;
  next.stateIngestedLive = allIngestedLive;
  next.stateReplayedUnchanged = anyReplayedUnchanged;
  next.stateProducerAgeMs = maxProducerLagMs;
  return {
    predicates: nextHighWaterPredicates,
    disconnectedSinceAdvance: false,
  };
}

export function createSkgStore(options: SkgStoreOptions = {}): SkgStore {
  const now = options.now ?? (() => Date.now());
  const envUrl =
    typeof import.meta !== "undefined" && import.meta.env
      ? (import.meta.env.VITE_GRAPH_WS_URL as string | undefined)
      : undefined;

  const entities = new SvelteMap<string, CopEntityState>();
  // D2 Option A: pre-synced shadow buffer intentionally stays off Svelte reactive tracking.
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const stagedSnapshot = new Map<string, CopEntityState>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const maxPoseByKey = new Map<string, VehiclePoseHighWater>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const stagedMaxPoseByKey = new Map<string, VehiclePoseHighWater>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const maxStateByKey = new Map<string, VehicleStateHighWater>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const stagedMaxStateByKey = new Map<string, VehicleStateHighWater>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const entityUpdatedListeners = new Set<
    (entity: CopEntityState | null, entityId: string) => void
  >();
  let malformedFrames = 0;

  function notifyEntityUpdated(
    entity: CopEntityState | null,
    entityId: string,
  ): void {
    for (const listener of entityUpdatedListeners) {
      listener(entity, entityId);
    }
  }

  let status = $state<WsConnectionStatus>("disconnected");
  let synced = $state(false);
  let lastSyncedRevision = $state<number | null>(null);

  const vehicles = $derived.by(() => {
    const list: VehicleEntityState[] = [];
    for (const entity of entities.values()) {
      if (entity.kind === "uxs-vehicle") {
        list.push(entity);
      }
    }
    list.sort((a, b) => a.sysid - b.sysid || a.id.localeCompare(b.id));
    return list;
  });

  const commandableVehicles = $derived.by(() =>
    vehicles.filter((v) => !v.poisoned),
  );

  const externalContacts = $derived.by(() => {
    const list: ExternalContactEntityState[] = [];
    for (const entity of entities.values()) {
      if (entity.kind === "external-contact") {
        list.push(entity);
      }
    }
    list.sort((a, b) => a.id.localeCompare(b.id));
    return list;
  });

  const annotations = $derived.by(() => {
    const list: AnnotationEntityState[] = [];
    for (const entity of entities.values()) {
      if (entity.kind === "annotation") {
        list.push(entity);
      }
    }
    list.sort((a, b) => a.id.localeCompare(b.id));
    return list;
  });

  function clearFeedState(): void {
    entities.clear();
    stagedSnapshot.clear();
    maxPoseByKey.clear();
    stagedMaxPoseByKey.clear();
    maxStateByKey.clear();
    stagedMaxStateByKey.clear();
    synced = false;
    lastSyncedRevision = null;
    malformedFrames = 0;
  }

  function commitStagedSnapshot(syncRevision: number): void {
    for (const existingKey of Array.from(entities.keys())) {
      if (!stagedSnapshot.has(existingKey)) {
        entities.delete(existingKey);
        maxPoseByKey.delete(existingKey);
        maxStateByKey.delete(existingKey);
        notifyEntityUpdated(null, existingKey);
      }
    }
    for (const trackedKey of Array.from(maxPoseByKey.keys())) {
      const stagedEntity = stagedSnapshot.get(trackedKey);
      if (!stagedEntity || stagedEntity.kind !== "uxs-vehicle") {
        maxPoseByKey.delete(trackedKey);
      }
    }
    for (const trackedKey of Array.from(maxStateByKey.keys())) {
      const stagedEntity = stagedSnapshot.get(trackedKey);
      if (!stagedEntity || stagedEntity.kind !== "uxs-vehicle") {
        maxStateByKey.delete(trackedKey);
      }
    }
    for (const [key, entity] of stagedSnapshot.entries()) {
      entities.set(key, entity);
      if (entity.kind === "uxs-vehicle") {
        const nextHighWater = stagedMaxPoseByKey.get(key);
        if (nextHighWater !== undefined) {
          maxPoseByKey.set(key, nextHighWater);
        }
        const nextStateHighWater = stagedMaxStateByKey.get(key);
        if (nextStateHighWater !== undefined) {
          maxStateByKey.set(key, nextStateHighWater);
        }
      } else {
        maxPoseByKey.delete(key);
        maxStateByKey.delete(key);
      }
      notifyEntityUpdated(entity, key);
    }
    stagedSnapshot.clear();
    stagedMaxPoseByKey.clear();
    stagedMaxStateByKey.clear();
    synced = true;
    lastSyncedRevision = syncRevision;
  }

  function ingestRawFrame(rawText: string): void {
    let parsed: unknown;
    try {
      parsed = JSON.parse(rawText);
    } catch {
      malformedFrames += 1;
      return;
    }
    if (!isRecord(parsed) || typeof parsed.type !== "string") {
      malformedFrames += 1;
      return;
    }
    if (parsed.bucket !== undefined && parsed.bucket !== ENTITY_STATES_BUCKET) {
      return;
    }

    const revision = isNonNegativeInt(parsed.revision) ? parsed.revision : 0;

    if (parsed.type === "synced") {
      commitStagedSnapshot(revision);
      return;
    }

    if (!isValidEntityIdString(parsed.key)) {
      malformedFrames += 1;
      return;
    }
    const key = parsed.key;

    if (parsed.type === "put") {
      const receiptMs = now();
      const entity = parseCopEntityState(
        parsed.payload,
        revision,
        key,
        receiptMs,
      );
      if (!entity) {
        malformedFrames += 1;
        return;
      }
      if (!synced) {
        const prevStaged = stagedSnapshot.get(key);
        if (prevStaged && revision > 0 && revision < prevStaged.kvRevision) {
          return;
        }
        if (entity.kind === "uxs-vehicle") {
          const priorHighWater =
            stagedMaxPoseByKey.get(key) ?? maxPoseByKey.get(key);
          const nextHighWater = applyVehiclePoseReceipt(
            priorHighWater,
            entity,
            receiptMs,
            false,
          );
          if (nextHighWater !== undefined) {
            stagedMaxPoseByKey.set(key, nextHighWater);
          }
          const priorStateHighWater =
            stagedMaxStateByKey.get(key) ?? maxStateByKey.get(key);
          const nextStateHighWater = applyVehicleStateReceipt(
            priorStateHighWater,
            entity,
            receiptMs,
            false,
            maxStateByKey.has(key),
          );
          if (nextStateHighWater !== undefined) {
            stagedMaxStateByKey.set(key, nextStateHighWater);
          }
        } else {
          stagedMaxPoseByKey.delete(key);
          stagedMaxStateByKey.delete(key);
        }
        stagedSnapshot.set(key, entity);
        return;
      }
      const prevLive = entities.get(key);
      if (prevLive && revision > 0 && revision < prevLive.kvRevision) {
        return;
      }
      if (entity.kind === "uxs-vehicle") {
        const nextHighWater = applyVehiclePoseReceipt(
          maxPoseByKey.get(key),
          entity,
          receiptMs,
          true,
        );
        if (nextHighWater !== undefined) {
          maxPoseByKey.set(key, nextHighWater);
        }
        const nextStateHighWater = applyVehicleStateReceipt(
          maxStateByKey.get(key),
          entity,
          receiptMs,
          true,
          false,
        );
        if (nextStateHighWater !== undefined) {
          maxStateByKey.set(key, nextStateHighWater);
        }
      } else {
        maxPoseByKey.delete(key);
        maxStateByKey.delete(key);
      }
      entities.set(key, entity);
      notifyEntityUpdated(entity, key);
      return;
    }

    if (parsed.type === "delete") {
      if (!synced) {
        const prevStaged = stagedSnapshot.get(key);
        if (prevStaged && revision > 0 && revision < prevStaged.kvRevision) {
          return;
        }
        stagedSnapshot.delete(key);
        stagedMaxPoseByKey.delete(key);
        stagedMaxStateByKey.delete(key);
        return;
      }
      const prevLive = entities.get(key);
      if (prevLive && revision > 0 && revision < prevLive.kvRevision) {
        return;
      }
      entities.delete(key);
      maxPoseByKey.delete(key);
      maxStateByKey.delete(key);
      notifyEntityUpdated(null, key);
      return;
    }

    if (parsed.type === "poisoned") {
      const errorMsg =
        typeof parsed.error === "string" && parsed.error.length > 0
          ? parsed.error
          : "entity state decode error";
      const receiptMs = now();
      if (!synced) {
        const prevStaged = stagedSnapshot.get(key);
        if (prevStaged && revision > 0 && revision < prevStaged.kvRevision) {
          return;
        }
        const diagnosticPrior = prevStaged ?? entities.get(key);
        stagedSnapshot.set(
          key,
          buildPoisonedEntity(
            key,
            diagnosticPrior,
            revision,
            errorMsg,
            receiptMs,
          ),
        );
        return;
      }
      const priorLive = entities.get(key);
      if (priorLive && revision > 0 && revision < priorLive.kvRevision) {
        return;
      }
      const poisonedEntity = buildPoisonedEntity(
        key,
        priorLive,
        revision,
        errorMsg,
        receiptMs,
      );
      entities.set(key, poisonedEntity);
      notifyEntityUpdated(poisonedEntity, key);
      return;
    }

    malformedFrames += 1;
  }

  function markSessionBoundary(): void {
    synced = false;
    stagedSnapshot.clear();
    stagedMaxPoseByKey.clear();
    stagedMaxStateByKey.clear();
    for (const hw of maxStateByKey.values()) {
      hw.disconnectedSinceAdvance = true;
    }
  }

  const wsClient = new ManagedWebSocketClient({
    url: options.url,
    envUrl,
    defaultPath: DEFAULT_GRAPH_WS_PATH,
    keepaliveIntervalMs: options.keepaliveIntervalMs,
    initialBackoffMs: options.initialBackoffMs,
    maxBackoffMs: options.maxBackoffMs,
    now,
    createSocket: options.createSocket,
    onStatusChange(nextStatus) {
      status = nextStatus;
    },
    onOpen() {
      // Begin staging pre-synced snapshot without clearing live `entities` (gapless reconnect).
      markSessionBoundary();
    },
    onMessage: ingestRawFrame,
    onDisconnect() {
      markSessionBoundary();
    },
    onEndpointChange(nextUrl) {
      currentUrl = nextUrl;
      clearFeedState();
    },
  });
  let currentUrl = $state(wsClient.url);

  return {
    get status() {
      return status;
    },
    get url() {
      return currentUrl;
    },
    get synced() {
      return synced;
    },
    get lastSyncedRevision() {
      return lastSyncedRevision;
    },
    get entities() {
      return entities;
    },
    get vehicles() {
      return vehicles;
    },
    get commandableVehicles() {
      return commandableVehicles;
    },
    get externalContacts() {
      return externalContacts;
    },
    get annotations() {
      return annotations;
    },
    get malformedFrameCount() {
      return malformedFrames;
    },
    connect(overrideUrl?: string) {
      wsClient.connect(overrideUrl);
    },
    disconnect() {
      wsClient.disconnect();
      markSessionBoundary();
    },
    getEntity(entityId: string | null | undefined) {
      if (!entityId) {
        return null;
      }
      return entities.get(entityId) ?? null;
    },
    getVehicle(entityId: string | null | undefined) {
      const entity = entityId ? entities.get(entityId) : undefined;
      return isVehicleEntity(entity) ? entity : null;
    },
    getCommandableVehicle(entityId: string | null | undefined) {
      const entity = entityId ? entities.get(entityId) : undefined;
      return isCommandableVehicle(entity) ? entity : null;
    },
    onEntityUpdated(
      listener: (entity: CopEntityState | null, entityId: string) => void,
    ) {
      entityUpdatedListeners.add(listener);
      return () => {
        entityUpdatedListeners.delete(listener);
      };
    },
    ingestRawFrame,
    reset() {
      wsClient.disconnect();
      clearFeedState();
    },
  };
}
