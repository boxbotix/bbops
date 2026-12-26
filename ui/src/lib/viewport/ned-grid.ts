// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { type UxsDomainKind, isFiniteNumber, isValidLatLon } from "../uxs";
import {
  type ResolvedVehiclePose,
  evaluateVehicleSafetySeverity,
} from "../hud/view-model";
import type { CopFeedStatus, VehicleEntityState } from "../stores/skg.svelte";
import type {
  ScreenProjection,
  UnprojectedWorldPoint,
  ViewportAdapter,
  ViewportCameraState,
  ViewportSize,
  WorldPoint,
} from "./adapter";

// Standard WGS-84 ellipsoid constants (open geodesy / Fossen Ch. 2).
export const WGS84_SEMI_MAJOR_M = 6_378_137.0;
export const WGS84_FLATTENING = 1 / 298.257223563;
const WGS84_ECCENTRICITY_SQ = WGS84_FLATTENING * (2 - WGS84_FLATTENING);

export const MIN_ZOOM_PX_PER_M = 0.00001;
export const MAX_ZOOM_PX_PER_M = 80;
export const DEFAULT_ZOOM_PX_PER_M = 4;

export const MIN_CAMERA_PITCH_DEG = 0;
export const MAX_CAMERA_PITCH_DEG = 60;
export const OBLIQUE_CAMERA_PITCH_DEG = 35;
export const CHASE_CAMERA_PITCH_DEG = 45;
export const COCKPIT_CAMERA_PITCH_DEG = 60;

// Stationary speed deadband suppressing noisy atan2(ve, vn) course jitter (D2 Option A).
export const USV_CRAB_SPEED_DEADBAND_MPS = 0.15;

export const DEFAULT_WAKE_RING_CAPACITY = 64;
export const DEFAULT_WAKE_MIN_STEP_M = 0.25;

const DEG_TO_RAD = Math.PI / 180;
const RAD_TO_DEG = 180 / Math.PI;
const TWO_PI = 2 * Math.PI;

export type TacticalGlyphKind =
  "quadcopter" | "rover" | "surface-boat" | "external-contact";

export type TacticalSafetyTone =
  | "error"
  | "warning"
  | "success"
  | "nominal"
  | "contact-live"
  | "contact-muted";

export interface TacticalPaletteColors {
  readonly tone: TacticalSafetyTone;
  readonly strokeHex: string;
  readonly fillHex: string;
}

export const TACTICAL_TONE_PALETTE: Readonly<
  Record<TacticalSafetyTone, TacticalPaletteColors>
> = {
  error: {
    tone: "error",
    strokeHex: "#ef4444",
    fillHex: "rgba(239, 68, 68, 0.24)",
  },
  warning: {
    tone: "warning",
    strokeHex: "#f59e0b",
    fillHex: "rgba(245, 158, 11, 0.24)",
  },
  success: {
    tone: "success",
    strokeHex: "#22c55e",
    fillHex: "rgba(34, 197, 94, 0.22)",
  },
  nominal: {
    tone: "nominal",
    strokeHex: "#60a5fa",
    fillHex: "rgba(96, 165, 250, 0.20)",
  },
  "contact-live": {
    tone: "contact-live",
    strokeHex: "#22d3ee",
    fillHex: "rgba(34, 211, 238, 0.18)",
  },
  "contact-muted": {
    tone: "contact-muted",
    strokeHex: "#94a3b8",
    fillHex: "rgba(148, 163, 184, 0.16)",
  },
};

export interface CrabAngleVectors {
  readonly bowRad: number;
  readonly courseOverGroundRad: number;
  readonly crabAngleRad: number;
  readonly groundspeedMps: number;
  readonly hasCourseSplit: boolean;
}

export interface NedSample {
  readonly northM: number;
  readonly eastM: number;
  readonly downM: number;
}

/**
 * Wraps any finite angle in radians into (-pi, pi], mapping -pi to +pi.
 */
export function wrapAngleSignedRad(rad: number): number {
  if (!isFiniteNumber(rad)) {
    return 0;
  }
  let wrapped = ((((rad + Math.PI) % TWO_PI) + TWO_PI) % TWO_PI) - Math.PI;
  if (wrapped <= -Math.PI) {
    wrapped += TWO_PI;
  }
  return Object.is(wrapped, -0) ? 0 : wrapped;
}

function wgs84RadiiAtLatRad(lat0Rad: number): {
  meridionalM: number;
  primeVerticalM: number;
} {
  const sinLat = Math.sin(lat0Rad);
  const denomSq = 1 - WGS84_ECCENTRICITY_SQ * sinLat * sinLat;
  const denom = Math.sqrt(denomSq);
  return {
    primeVerticalM: WGS84_SEMI_MAJOR_M / denom,
    meridionalM:
      (WGS84_SEMI_MAJOR_M * (1 - WGS84_ECCENTRICITY_SQ)) / (denomSq * denom),
  };
}

/**
 * Projects a WGS-84 [latDeg, lonDeg, altM] coordinate onto the local tangent
 * NED plane anchored at originLla ([lat0Deg, lon0Deg, alt0M]).
 */
export function llaToLocalNed(
  lla: readonly [number, number, number | null],
  originLla: readonly [number, number, number],
): [number, number, number] | null {
  const [latDeg, lonDeg, altM] = lla;
  const [lat0Deg, lon0Deg, alt0M] = originLla;
  if (
    !isValidLatLon(latDeg, lonDeg) ||
    !isValidLatLon(lat0Deg, lon0Deg) ||
    !isFiniteNumber(alt0M)
  ) {
    return null;
  }
  const resolvedAlt = altM !== null && isFiniteNumber(altM) ? altM : alt0M;
  const lat0Rad = lat0Deg * DEG_TO_RAD;
  const { meridionalM, primeVerticalM } = wgs84RadiiAtLatRad(lat0Rad);
  const cosLat0 = Math.max(Math.cos(lat0Rad), 1e-9);

  const dLatRad = (latDeg - lat0Deg) * DEG_TO_RAD;
  const dLonRad = wrapAngleSignedRad((lonDeg - lon0Deg) * DEG_TO_RAD);

  const northM = dLatRad * (meridionalM + alt0M);
  const eastM = dLonRad * (primeVerticalM + alt0M) * cosLat0;
  const downM = -(resolvedAlt - alt0M);
  return [northM, eastM, downM];
}

/**
 * Inverse of llaToLocalNed on the local tangent plane anchored at originLla.
 */
export function localNedToLla(
  ned: readonly [number, number, number],
  originLla: readonly [number, number, number],
): [number, number, number] | null {
  const [northM, eastM, downM] = ned;
  const [lat0Deg, lon0Deg, alt0M] = originLla;
  if (
    !isFiniteNumber(northM) ||
    !isFiniteNumber(eastM) ||
    !isFiniteNumber(downM) ||
    !isValidLatLon(lat0Deg, lon0Deg) ||
    !isFiniteNumber(alt0M)
  ) {
    return null;
  }
  const lat0Rad = lat0Deg * DEG_TO_RAD;
  const { meridionalM, primeVerticalM } = wgs84RadiiAtLatRad(lat0Rad);
  const cosLat0 = Math.max(Math.cos(lat0Rad), 1e-9);

  const dLatDeg = (northM / (meridionalM + alt0M)) * RAD_TO_DEG;
  const dLonDeg = (eastM / ((primeVerticalM + alt0M) * cosLat0)) * RAD_TO_DEG;
  const latDeg = Math.max(-90, Math.min(90, lat0Deg + dLatDeg));
  const lonDeg =
    wrapAngleSignedRad((lon0Deg + dLonDeg) * DEG_TO_RAD) * RAD_TO_DEG;
  const altM = alt0M - downM;
  return [latDeg, lonDeg, altM];
}

/**
 * Solves for the WGS-84 tangent-plane origin [lat0Deg, lon0Deg, alt0M] at
 * local NED = [0, 0, 0] from a verified co-registered (ned, lla) vehicle pair
 * so llaToLocalNed(lla, originLla) == ned even when initial vehicle NED is
 * nonzero (e.g. [100, -45, -20]).
 */
export function deriveNedOriginLla(
  ned: readonly [number, number, number],
  lla: readonly [number, number, number],
): [number, number, number] | null {
  const [northM, eastM, downM] = ned;
  const [latDeg, lonDeg, altM] = lla;
  if (
    !isFiniteNumber(northM) ||
    !isFiniteNumber(eastM) ||
    !isFiniteNumber(downM) ||
    !isValidLatLon(latDeg, lonDeg) ||
    !isFiniteNumber(altM) ||
    (latDeg === 0 && lonDeg === 0 && altM === 0)
  ) {
    return null;
  }

  const alt0M = altM + downM;
  if (!isFiniteNumber(alt0M) || alt0M <= -WGS84_SEMI_MAJOR_M * 0.5) {
    return null;
  }

  let lat0Deg = latDeg;
  for (let i = 0; i < 4; i += 1) {
    const { meridionalM } = wgs84RadiiAtLatRad(lat0Deg * DEG_TO_RAD);
    const nextLat0Deg = latDeg - (northM / (meridionalM + alt0M)) * RAD_TO_DEG;
    if (!isFiniteNumber(nextLat0Deg) || nextLat0Deg < -90 || nextLat0Deg > 90) {
      return null;
    }
    lat0Deg = nextLat0Deg;
  }

  const lat0Rad = lat0Deg * DEG_TO_RAD;
  const { primeVerticalM } = wgs84RadiiAtLatRad(lat0Rad);
  const cosLat0 = Math.max(Math.cos(lat0Rad), 1e-9);
  const dLonRad = eastM / ((primeVerticalM + alt0M) * cosLat0);
  if (!isFiniteNumber(dLonRad) || Math.abs(dLonRad) >= Math.PI) {
    return null;
  }
  const lon0Deg =
    wrapAngleSignedRad(lonDeg * DEG_TO_RAD - dLonRad) * RAD_TO_DEG;
  if (!isValidLatLon(lat0Deg, lon0Deg)) {
    return null;
  }

  return [lat0Deg, lon0Deg, alt0M];
}

export const SHARED_ORIGIN_MAX_DRIFT_M = 25;
export const MAX_FRAME_PAIR_SKEW_MS = 500;
export const MAX_ASYNC_MOTION_SPEED_MPS = 60;

interface VerifiedOriginBaseline {
  readonly ned: readonly [number, number, number];
  readonly lla: readonly [number, number, number];
  readonly localPosObservedAtMs: number | null | undefined;
  readonly globalPosObservedAtMs: number | null | undefined;
}

export interface SharedFrameOriginOptions {
  readonly sessionKey?: string;
}

interface VerifiedOriginCandidate extends VerifiedOriginBaseline {
  readonly originLla: [number, number, number];
}

interface AdapterOriginState {
  sessionKey: string | null;
  consistentMaxLocalMs: number | null;
  consistentMaxGlobalMs: number | null;
  consistentSnapshots: VerifiedOriginBaseline[];
  isWithheld: boolean;
  withheldFromOriginLla: [number, number, number] | null;
  holdMaxLocalMs: number | null;
  holdMaxGlobalMs: number | null;
  holdOriginSnapshots: VerifiedOriginBaseline[];
  holdSnapshots: VerifiedOriginBaseline[];
}

const adapterOriginStates = new WeakMap<ViewportAdapter, AdapterOriginState>();

function createEmptyOriginState(): AdapterOriginState {
  return {
    sessionKey: null,
    consistentMaxLocalMs: null,
    consistentMaxGlobalMs: null,
    consistentSnapshots: [],
    isWithheld: false,
    withheldFromOriginLla: null,
    holdMaxLocalMs: null,
    holdMaxGlobalMs: null,
    holdOriginSnapshots: [],
    holdSnapshots: [],
  };
}

function getOrCreateOriginState(adapter: ViewportAdapter): AdapterOriginState {
  let state = adapterOriginStates.get(adapter);
  if (!state) {
    state = createEmptyOriginState();
    adapterOriginStates.set(adapter, state);
  }
  return state;
}

function resetOriginState(state: AdapterOriginState): void {
  state.consistentMaxLocalMs = null;
  state.consistentMaxGlobalMs = null;
  state.consistentSnapshots = [];
  state.isWithheld = false;
  state.withheldFromOriginLla = null;
  state.holdMaxLocalMs = null;
  state.holdMaxGlobalMs = null;
  state.holdOriginSnapshots = [];
  state.holdSnapshots = [];
}

/**
 * Clears cached shared-frame origin watermarks, hold state, and camera origin
 * for an adapter when switching feeds or tearing down an active session.
 */
export function resetSharedFrameOrigin(adapter: ViewportAdapter): void {
  const state = adapterOriginStates.get(adapter);
  if (state) {
    resetOriginState(state);
    state.sessionKey = null;
  }
  if (adapter.getCamera().originLla !== null) {
    adapter.setCamera({ originLla: null });
  }
}

function tuple3Equals(
  a: readonly [number, number, number],
  b: readonly [number, number, number],
  eps = 1e-9,
): boolean {
  return (
    Math.abs(a[0] - b[0]) <= eps &&
    Math.abs(a[1] - b[1]) <= eps &&
    Math.abs(a[2] - b[2]) <= eps
  );
}

function maxObservedMs(
  current: number | null,
  candidate: number | null | undefined,
): number | null {
  if (!isFiniteNumber(candidate)) {
    return current;
  }
  return current === null ? candidate : Math.max(current, candidate);
}

function hasContemporaneousObservations(
  localPosObservedAtMs: number | null | undefined,
  globalPosObservedAtMs: number | null | undefined,
): boolean {
  if (
    localPosObservedAtMs === undefined &&
    globalPosObservedAtMs === undefined
  ) {
    return true;
  }
  if (
    !isFiniteNumber(localPosObservedAtMs) ||
    !isFiniteNumber(globalPosObservedAtMs)
  ) {
    return false;
  }
  return (
    Math.abs(localPosObservedAtMs - globalPosObservedAtMs) <=
    MAX_FRAME_PAIR_SKEW_MS
  );
}

function toOriginBaseline(
  candidate: VerifiedOriginBaseline,
): VerifiedOriginBaseline {
  return {
    ned: [candidate.ned[0], candidate.ned[1], candidate.ned[2]],
    lla: [candidate.lla[0], candidate.lla[1], candidate.lla[2]],
    localPosObservedAtMs: candidate.localPosObservedAtMs,
    globalPosObservedAtMs: candidate.globalPosObservedAtMs,
  };
}

function originDisagreementMeters(
  ned: readonly [number, number, number],
  lla: readonly [number, number, number],
  originLla: readonly [number, number, number],
): number {
  const projectedNed = llaToLocalNed(lla, originLla);
  if (!projectedNed) {
    return Number.POSITIVE_INFINITY;
  }
  return Math.hypot(
    projectedNed[0] - ned[0],
    projectedNed[1] - ned[1],
    projectedNed[2] - ned[2],
  );
}

function poseAgreesWithOrigin(
  ned: readonly [number, number, number],
  lla: readonly [number, number, number],
  originLla: readonly [number, number, number],
  maxDriftM = SHARED_ORIGIN_MAX_DRIFT_M,
): boolean {
  return originDisagreementMeters(ned, lla, originLla) <= maxDriftM;
}

function compareOriginCandidates(
  a: VerifiedOriginCandidate,
  b: VerifiedOriginCandidate,
): number {
  const aHasTs =
    isFiniteNumber(a.localPosObservedAtMs) &&
    isFiniteNumber(a.globalPosObservedAtMs);
  const bHasTs =
    isFiniteNumber(b.localPosObservedAtMs) &&
    isFiniteNumber(b.globalPosObservedAtMs);
  if (aHasTs !== bHasTs) {
    return aHasTs ? -1 : 1;
  }
  if (aHasTs && bHasTs) {
    const aPairMin = Math.min(
      a.localPosObservedAtMs!,
      a.globalPosObservedAtMs!,
    );
    const bPairMin = Math.min(
      b.localPosObservedAtMs!,
      b.globalPosObservedAtMs!,
    );
    if (aPairMin !== bPairMin) {
      return bPairMin - aPairMin;
    }
    const aSkew = Math.abs(a.localPosObservedAtMs! - a.globalPosObservedAtMs!);
    const bSkew = Math.abs(b.localPosObservedAtMs! - b.globalPosObservedAtMs!);
    if (aSkew !== bSkew) {
      return aSkew - bSkew;
    }
  }
  for (let i = 0; i < 3; i += 1) {
    if (a.originLla[i] !== b.originLla[i]) {
      return a.originLla[i]! - b.originLla[i]!;
    }
  }
  for (let i = 0; i < 3; i += 1) {
    if (a.ned[i] !== b.ned[i]) {
      return a.ned[i]! - b.ned[i]!;
    }
  }
  return 0;
}

function selectCanonicalOriginCandidate(
  candidates: readonly VerifiedOriginCandidate[],
): VerifiedOriginCandidate | null {
  if (candidates.length === 0) {
    return null;
  }
  let best = candidates[0]!;
  for (let i = 1; i < candidates.length; i += 1) {
    const candidate = candidates[i]!;
    if (compareOriginCandidates(candidate, best) < 0) {
      best = candidate;
    }
  }
  return best;
}

function hasAdvancedPastWatermarks(
  candidate: VerifiedOriginBaseline,
  maxLocalMs: number | null,
  maxGlobalMs: number | null,
  priorSnapshots: readonly VerifiedOriginBaseline[],
): boolean {
  const hasCandidateTimestamps =
    isFiniteNumber(candidate.localPosObservedAtMs) &&
    isFiniteNumber(candidate.globalPosObservedAtMs);

  if (hasCandidateTimestamps && (maxLocalMs !== null || maxGlobalMs !== null)) {
    const localNewer =
      maxLocalMs === null || candidate.localPosObservedAtMs > maxLocalMs;
    const globalNewer =
      maxGlobalMs === null || candidate.globalPosObservedAtMs > maxGlobalMs;
    return localNewer && globalNewer;
  }

  for (const snap of priorSnapshots) {
    if (
      tuple3Equals(candidate.ned, snap.ned) &&
      tuple3Equals(candidate.lla, snap.lla)
    ) {
      return false;
    }
  }
  return true;
}

function isConfirmedRelocation(
  candidate: VerifiedOriginBaseline,
  referenceOriginLla: readonly [number, number, number],
  maxLocalMs: number | null,
  maxGlobalMs: number | null,
  referenceSnapshots: readonly VerifiedOriginBaseline[],
): boolean {
  if (poseAgreesWithOrigin(candidate.ned, candidate.lla, referenceOriginLla)) {
    return false;
  }
  if (
    !hasContemporaneousObservations(
      candidate.localPosObservedAtMs,
      candidate.globalPosObservedAtMs,
    )
  ) {
    return false;
  }
  if (
    !hasAdvancedPastWatermarks(
      candidate,
      maxLocalMs,
      maxGlobalMs,
      referenceSnapshots,
    )
  ) {
    return false;
  }

  const driftM = originDisagreementMeters(
    candidate.ned,
    candidate.lla,
    referenceOriginLla,
  );
  if (
    isFiniteNumber(candidate.localPosObservedAtMs) &&
    isFiniteNumber(candidate.globalPosObservedAtMs)
  ) {
    const skewMs = Math.abs(
      candidate.localPosObservedAtMs - candidate.globalPosObservedAtMs,
    );
    if (skewMs > 0) {
      const maxAsyncExplainableM =
        SHARED_ORIGIN_MAX_DRIFT_M +
        (skewMs / 1_000) * MAX_ASYNC_MOTION_SPEED_MPS;
      if (driftM <= maxAsyncExplainableM) {
        return false;
      }
      for (const snap of referenceSnapshots) {
        if (
          candidate.localPosObservedAtMs > candidate.globalPosObservedAtMs &&
          tuple3Equals(candidate.lla, snap.lla)
        ) {
          return false;
        }
        if (
          candidate.globalPosObservedAtMs > candidate.localPosObservedAtMs &&
          tuple3Equals(candidate.ned, snap.ned)
        ) {
          return false;
        }
      }
    }
    return true;
  }

  for (const snap of referenceSnapshots) {
    if (tuple3Equals(candidate.lla, snap.lla)) {
      return false;
    }
    if (tuple3Equals(candidate.ned, snap.ned) && driftM <= 1_000) {
      return false;
    }
  }
  return true;
}

function recordConsistentPoses(
  state: AdapterOriginState,
  poses: readonly VerifiedOriginBaseline[],
): void {
  for (const pose of poses) {
    if (
      isFiniteNumber(pose.localPosObservedAtMs) &&
      isFiniteNumber(pose.globalPosObservedAtMs)
    ) {
      state.consistentMaxLocalMs = maxObservedMs(
        state.consistentMaxLocalMs,
        pose.localPosObservedAtMs,
      );
      state.consistentMaxGlobalMs = maxObservedMs(
        state.consistentMaxGlobalMs,
        pose.globalPosObservedAtMs,
      );
    }
  }
  state.consistentSnapshots = poses.map(toOriginBaseline);
  state.isWithheld = false;
  state.withheldFromOriginLla = null;
  state.holdMaxLocalMs = null;
  state.holdMaxGlobalMs = null;
  state.holdOriginSnapshots = [];
  state.holdSnapshots = [];
}

function enterHoldState(
  state: AdapterOriginState,
  blockedPoses: readonly VerifiedOriginBaseline[],
): void {
  let nextMaxLocalMs = maxObservedMs(
    state.holdMaxLocalMs,
    state.consistentMaxLocalMs,
  );
  let nextMaxGlobalMs = maxObservedMs(
    state.holdMaxGlobalMs,
    state.consistentMaxGlobalMs,
  );
  for (const pose of blockedPoses) {
    nextMaxLocalMs = maxObservedMs(nextMaxLocalMs, pose.localPosObservedAtMs);
    nextMaxGlobalMs = maxObservedMs(
      nextMaxGlobalMs,
      pose.globalPosObservedAtMs,
    );
  }
  const mergedSnapshots = [
    ...state.holdSnapshots,
    ...state.consistentSnapshots,
    ...blockedPoses.map(toOriginBaseline),
  ];
  state.isWithheld = true;
  state.withheldFromOriginLla = null;
  state.holdMaxLocalMs = nextMaxLocalMs;
  state.holdMaxGlobalMs = nextMaxGlobalMs;
  state.holdOriginSnapshots = [];
  state.holdSnapshots = mergedSnapshots.slice(-16);
  state.consistentMaxLocalMs = null;
  state.consistentMaxGlobalMs = null;
  state.consistentSnapshots = [];
}

function enterDivergenceHoldState(
  state: AdapterOriginState,
  candidatePoses: readonly VerifiedOriginBaseline[],
  priorOriginLla: readonly [number, number, number],
): void {
  const divergedOnly = candidatePoses.filter(
    (pose) => !poseAgreesWithOrigin(pose.ned, pose.lla, priorOriginLla),
  );
  state.isWithheld = true;
  state.withheldFromOriginLla = [
    priorOriginLla[0],
    priorOriginLla[1],
    priorOriginLla[2],
  ];
  state.holdMaxLocalMs = maxObservedMs(
    state.holdMaxLocalMs,
    state.consistentMaxLocalMs,
  );
  state.holdMaxGlobalMs = maxObservedMs(
    state.holdMaxGlobalMs,
    state.consistentMaxGlobalMs,
  );
  state.holdOriginSnapshots = [...state.consistentSnapshots];
  state.holdSnapshots = [
    ...state.consistentSnapshots,
    ...divergedOnly.map(toOriginBaseline),
  ].slice(-16);
  state.consistentMaxLocalMs = null;
  state.consistentMaxGlobalMs = null;
  state.consistentSnapshots = [];
}

function canRestorePriorOrigin(
  candidate: VerifiedOriginBaseline,
  priorOriginLla: readonly [number, number, number],
  state: AdapterOriginState,
): boolean {
  return (
    poseAgreesWithOrigin(candidate.ned, candidate.lla, priorOriginLla) &&
    hasContemporaneousObservations(
      candidate.localPosObservedAtMs,
      candidate.globalPosObservedAtMs,
    ) &&
    hasAdvancedPastWatermarks(
      candidate,
      state.holdMaxLocalMs,
      state.holdMaxGlobalMs,
      state.holdSnapshots,
    )
  );
}

function canRelocateFromPriorHold(
  candidate: VerifiedOriginBaseline,
  priorOriginLla: readonly [number, number, number],
  state: AdapterOriginState,
): boolean {
  if (
    !hasAdvancedPastWatermarks(
      candidate,
      state.holdMaxLocalMs,
      state.holdMaxGlobalMs,
      state.holdSnapshots,
    )
  ) {
    return false;
  }
  return isConfirmedRelocation(
    candidate,
    priorOriginLla,
    state.holdMaxLocalMs,
    state.holdMaxGlobalMs,
    state.holdOriginSnapshots,
  );
}

function canLiftConflictHold(
  candidate: VerifiedOriginBaseline,
  state: AdapterOriginState,
): boolean {
  return (
    hasContemporaneousObservations(
      candidate.localPosObservedAtMs,
      candidate.globalPosObservedAtMs,
    ) &&
    hasAdvancedPastWatermarks(
      candidate,
      state.holdMaxLocalMs,
      state.holdMaxGlobalMs,
      state.holdSnapshots,
    )
  );
}

function collectVerifiedBaselines(
  poses: ReadonlyArray<{
    readonly ned: readonly [number, number, number];
    readonly lla: readonly [number, number, number] | null;
    readonly hasLocalPos?: boolean;
    readonly hasVerifiedFrameReference?: boolean;
    readonly localPosObservedAtMs?: number | null;
    readonly globalPosObservedAtMs?: number | null;
  }>,
): VerifiedOriginCandidate[] {
  const out: VerifiedOriginCandidate[] = [];
  for (const pose of poses) {
    if (
      pose.hasVerifiedFrameReference === false ||
      pose.hasLocalPos === false ||
      pose.lla === null
    ) {
      continue;
    }
    const originLla = deriveNedOriginLla(pose.ned, pose.lla);
    if (originLla !== null) {
      out.push({
        ned: pose.ned,
        lla: pose.lla,
        localPosObservedAtMs: pose.localPosObservedAtMs,
        globalPosObservedAtMs: pose.globalPosObservedAtMs,
        originLla,
      });
    }
  }
  return out;
}

/**
 * Reconciles the viewport's shared NED<->LLA reference against live vehicle
 * poses that carry both local NED and a verified geographic fix.
 * Keeps an established reference steady across ordinary asynchronous local or
 * global updates, requires the candidate supplying any displayed reference to
 * qualify individually in deterministic order, clears session state when the
 * entity set is empty or the endpoint changes, and preserves holds across
 * timeouts when entities remain present until new confirming observations arrive.
 */
export function anchorSharedFrameOrigin(
  adapter: ViewportAdapter,
  vehiclePoses: Iterable<
    Pick<ResolvedVehiclePose, "ned" | "lla"> & {
      readonly hasLocalPos?: boolean;
      readonly hasVerifiedFrameReference?: boolean;
      readonly stale?: boolean;
      readonly localPosObservedAtMs?: number | null;
      readonly globalPosObservedAtMs?: number | null;
    }
  >,
  options?: SharedFrameOriginOptions,
): boolean {
  const state = getOrCreateOriginState(adapter);
  let currentOrigin = adapter.getCamera().originLla;
  if (options?.sessionKey !== undefined) {
    if (state.sessionKey !== null && state.sessionKey !== options.sessionKey) {
      if (currentOrigin !== null) {
        adapter.setCamera({ originLla: null });
        currentOrigin = null;
      }
      resetOriginState(state);
    }
    state.sessionKey = options.sessionKey;
  }

  if (
    currentOrigin === null &&
    (state.consistentMaxLocalMs !== null ||
      state.consistentMaxGlobalMs !== null ||
      state.consistentSnapshots.length > 0)
  ) {
    state.consistentMaxLocalMs = null;
    state.consistentMaxGlobalMs = null;
    state.consistentSnapshots = [];
  }
  if (currentOrigin !== null && state.isWithheld) {
    state.isWithheld = false;
    state.withheldFromOriginLla = null;
    state.holdMaxLocalMs = null;
    state.holdMaxGlobalMs = null;
    state.holdOriginSnapshots = [];
    state.holdSnapshots = [];
  }

  const allPoses = Array.from(vehiclePoses);
  if (allPoses.length === 0) {
    if (currentOrigin !== null) {
      adapter.setCamera({ originLla: null });
    }
    resetOriginState(state);
    return false;
  }

  const livePoses = allPoses.filter((pose) => pose.stale !== true);

  if (livePoses.length === 0) {
    if (currentOrigin === null) {
      return false;
    }
    const staleStillConsistent = allPoses.every(
      (pose) =>
        pose.hasVerifiedFrameReference !== false &&
        pose.hasLocalPos !== false &&
        pose.lla !== null &&
        poseAgreesWithOrigin(pose.ned, pose.lla, currentOrigin),
    );
    if (!staleStillConsistent) {
      adapter.setCamera({ originLla: null });
      enterHoldState(state, collectVerifiedBaselines(allPoses));
      return false;
    }
    return true;
  }

  const verified = collectVerifiedBaselines(livePoses);

  if (verified.length === 0) {
    const staleVerified = collectVerifiedBaselines(allPoses);
    if (currentOrigin !== null) {
      adapter.setCamera({ originLla: null });
      enterHoldState(state, staleVerified);
    } else if (state.isWithheld || staleVerified.length > 0) {
      enterHoldState(state, staleVerified);
    }
    return false;
  }

  for (let i = 0; i < verified.length; i += 1) {
    const base = verified[i]!;
    for (let j = i + 1; j < verified.length; j += 1) {
      const peer = verified[j]!;
      if (
        !poseAgreesWithOrigin(peer.ned, peer.lla, base.originLla) ||
        !poseAgreesWithOrigin(base.ned, base.lla, peer.originLla)
      ) {
        if (currentOrigin !== null) {
          adapter.setCamera({ originLla: null });
        }
        enterHoldState(state, verified);
        return false;
      }
    }
  }

  if (currentOrigin !== null) {
    const allAgreeWithCurrent = verified.every((item) =>
      poseAgreesWithOrigin(item.ned, item.lla, currentOrigin),
    );
    if (allAgreeWithCurrent) {
      recordConsistentPoses(state, verified);
      return true;
    }

    const relocatingCandidates = verified.filter((item) =>
      isConfirmedRelocation(
        item,
        currentOrigin,
        state.consistentMaxLocalMs,
        state.consistentMaxGlobalMs,
        state.consistentSnapshots,
      ),
    );
    const chosenRelocation =
      selectCanonicalOriginCandidate(relocatingCandidates);
    if (chosenRelocation === null) {
      adapter.setCamera({ originLla: null });
      enterDivergenceHoldState(state, verified, currentOrigin);
      return false;
    }

    adapter.setCamera({ originLla: chosenRelocation.originLla });
    recordConsistentPoses(state, verified);
    return true;
  }

  if (state.isWithheld) {
    if (state.withheldFromOriginLla !== null) {
      const priorOrigin = state.withheldFromOriginLla;
      const allAgreeWithPrior = verified.every((item) =>
        poseAgreesWithOrigin(item.ned, item.lla, priorOrigin),
      );
      if (allAgreeWithPrior) {
        const restoreConfirmed = verified.some((item) =>
          canRestorePriorOrigin(item, priorOrigin, state),
        );
        if (!restoreConfirmed) {
          return false;
        }
        adapter.setCamera({ originLla: priorOrigin });
        recordConsistentPoses(state, verified);
        return true;
      }

      const relocatingFromHold = verified.filter((item) =>
        canRelocateFromPriorHold(item, priorOrigin, state),
      );
      const chosenHoldRelocation =
        selectCanonicalOriginCandidate(relocatingFromHold);
      if (chosenHoldRelocation === null) {
        return false;
      }
      adapter.setCamera({ originLla: chosenHoldRelocation.originLla });
      recordConsistentPoses(state, verified);
      return true;
    }

    const conflictRecoveryCandidates = verified.filter((item) =>
      canLiftConflictHold(item, state),
    );
    const chosenRecovery = selectCanonicalOriginCandidate(
      conflictRecoveryCandidates,
    );
    if (chosenRecovery === null) {
      return false;
    }
    adapter.setCamera({ originLla: chosenRecovery.originLla });
    recordConsistentPoses(state, verified);
    return true;
  }

  const initialCandidates = verified.filter((item) =>
    hasContemporaneousObservations(
      item.localPosObservedAtMs,
      item.globalPosObservedAtMs,
    ),
  );
  const chosenInitial = selectCanonicalOriginCandidate(initialCandidates);
  if (chosenInitial === null) {
    return false;
  }

  adapter.setCamera({ originLla: chosenInitial.originLla });
  recordConsistentPoses(state, verified);
  return true;
}

function clampZoom(zoomPxPerM: number): number {
  if (!isFiniteNumber(zoomPxPerM)) {
    return DEFAULT_ZOOM_PX_PER_M;
  }
  return Math.max(MIN_ZOOM_PX_PER_M, Math.min(MAX_ZOOM_PX_PER_M, zoomPxPerM));
}

export function clampCameraPitchDeg(pitchDeg: number): number {
  if (!isFiniteNumber(pitchDeg)) {
    return MIN_CAMERA_PITCH_DEG;
  }
  return Math.max(
    MIN_CAMERA_PITCH_DEG,
    Math.min(MAX_CAMERA_PITCH_DEG, pitchDeg),
  );
}

/**
 * Computes the screen-space angle (radians clockwise from -Y screen-up) of a
 * horizontal North-referenced world course vector under camera bearing and pitch.
 * At pitchDeg = 0, reduces identically to wrapAngleSignedRad(worldHeadingRad - bearingRad).
 */
export function computePitchedScreenCourseRad(
  worldHeadingRad: number,
  bearingRad: number,
  pitchDeg = 0,
): number {
  if (!isFiniteNumber(worldHeadingRad)) {
    return 0;
  }
  const safeBearing = isFiniteNumber(bearingRad) ? bearingRad : 0;
  const clampedPitch = clampCameraPitchDeg(pitchDeg);
  const delta = wrapAngleSignedRad(worldHeadingRad - safeBearing);
  if (clampedPitch === 0) {
    return delta;
  }
  const cosPitch = Math.cos(clampedPitch * DEG_TO_RAD);
  return wrapAngleSignedRad(
    Math.atan2(Math.sin(delta), Math.cos(delta) * cosPitch),
  );
}

export function shouldClampDomainToGround(domain: UxsDomainKind): boolean {
  return domain === "rover" || domain === "surface-boat";
}

/**
 * Decodes a Terrarium RGB DEM pixel `[R, G, B]` (0..255) into elevation meters MSL:
 * `(R * 256 + G + B / 256) - 32768`.
 */
export function decodeTerrariumRgbElevationM(
  r: number,
  g: number,
  b: number,
): number | null {
  if (
    !isFiniteNumber(r) ||
    !isFiniteNumber(g) ||
    !isFiniteNumber(b) ||
    r < 0 ||
    r > 255 ||
    g < 0 ||
    g > 255 ||
    b < 0 ||
    b > 255
  ) {
    return null;
  }
  return r * 256 + g + b / 256 - 32768;
}

export interface TerrainClearanceInput {
  readonly altMslM: number | null;
  readonly relAltM: number | null;
  readonly terrainElevationM: number | null;
}

export interface TerrainClearanceReading {
  readonly kind: "dem-agl" | "relative-only" | "unavailable";
  readonly aglM: number | null;
  readonly terrainElevationM: number | null;
  readonly label: string;
}

/**
 * Computes terrain clearance (`AGL`) strictly when DEM elevation and MSL altitude
 * are both finite, falling back to explicit relative (`REL`) or `AGL N/A` without
 * ever fabricating a 0 m terrain elevation.
 */
export function computeTerrainClearance(
  input: TerrainClearanceInput,
): TerrainClearanceReading {
  if (
    input.terrainElevationM !== null &&
    isFiniteNumber(input.terrainElevationM) &&
    input.altMslM !== null &&
    isFiniteNumber(input.altMslM)
  ) {
    const aglM = input.altMslM - input.terrainElevationM;
    return {
      kind: "dem-agl",
      aglM,
      terrainElevationM: input.terrainElevationM,
      label: `AGL ${aglM.toFixed(1)}m`,
    };
  }
  if (input.relAltM !== null && isFiniteNumber(input.relAltM)) {
    return {
      kind: "relative-only",
      aglM: null,
      terrainElevationM: null,
      label: `REL ${input.relAltM.toFixed(1)}m · AGL N/A`,
    };
  }
  return {
    kind: "unavailable",
    aglM: null,
    terrainElevationM: null,
    label: "AGL N/A",
  };
}

export interface FleetFitPoint {
  readonly ned?: readonly [number, number, number] | null;
  readonly lla?: readonly [number, number, number | null] | null;
  readonly clampToGround?: boolean;
  readonly terrainElevationM?: number | null;
}

export interface FleetFitInsets {
  readonly topPx?: number;
  readonly rightPx?: number;
  readonly bottomPx?: number;
  readonly leftPx?: number;
}

export interface FleetFitAdapterEvaluator {
  readonly adapterWidthPx: number;
  readonly adapterHeightPx: number;
  readonly project: (
    camera: {
      readonly centerNed: [number, number];
      readonly zoomPxPerM: number;
    },
    point: WorldPoint,
  ) => ScreenProjection;
}

export interface ComputeFleetFitOptions {
  readonly points: readonly FleetFitPoint[];
  readonly widthPx: number;
  readonly heightPx: number;
  readonly bearingRad?: number;
  readonly pitchDeg?: number;
  readonly originLla?: readonly [number, number, number] | null;
  readonly insets?: FleetFitInsets;
  readonly adapterEvaluator?: FleetFitAdapterEvaluator;
}

export interface FleetFitResult {
  readonly centerNed: [number, number];
  readonly zoomPxPerM: number;
  readonly usableBounds: {
    readonly leftPx: number;
    readonly rightPx: number;
    readonly topPx: number;
    readonly bottomPx: number;
  };
}

function lonDegToMercatorNormX(lonDeg: number): number {
  return (lonDeg + 180) / 360;
}

function latDegToMercatorNormY(latDeg: number): number {
  const clamped = Math.max(-85.05112878, Math.min(85.05112878, latDeg));
  const phi = clamped * DEG_TO_RAD;
  return (1 - Math.log(Math.tan(phi) + 1 / Math.cos(phi)) / Math.PI) * 0.5;
}

interface PreparedFleetFitModel {
  readonly usableBounds: {
    readonly leftPx: number;
    readonly rightPx: number;
    readonly topPx: number;
    readonly bottomPx: number;
  };
  readonly targetLeft: number;
  readonly targetRight: number;
  readonly targetTop: number;
  readonly targetBottom: number;
  readonly halfFitW: number;
  readonly halfFitH: number;
  readonly cx: number;
  readonly cy: number;
  readonly camDistPx: number;
  readonly cosB: number;
  readonly sinB: number;
  readonly cosP: number;
  readonly sinP: number;
  readonly minU: number;
  readonly maxU: number;
  readonly minW: number;
  readonly maxW: number;
  readonly rotatedItems: ReadonlyArray<{
    readonly point: WorldPoint;
    readonly ned: [number, number, number];
    readonly lla: [number, number, number] | null;
    readonly clampToGround: boolean;
    readonly u: number;
    readonly w: number;
    readonly elev: number;
  }>;
  readonly toCenterNed: (uC: number, wC: number) => [number, number];
  readonly evaluateAt: (
    uC: number,
    wC: number,
    z: number,
  ) => {
    readonly valid: boolean;
    readonly minX: number;
    readonly maxX: number;
    readonly minY: number;
    readonly maxY: number;
  };
}

function prepareFleetFitModel(
  options: ComputeFleetFitOptions,
): PreparedFleetFitModel | null {
  if (
    !isFiniteNumber(options.widthPx) ||
    options.widthPx <= 0 ||
    !isFiniteNumber(options.heightPx) ||
    options.heightPx <= 0
  ) {
    return null;
  }

  const validOrigin: [number, number, number] | null =
    options.originLla &&
    isValidLatLon(options.originLla[0], options.originLla[1]) &&
    isFiniteNumber(options.originLla[2])
      ? [options.originLla[0], options.originLla[1], options.originLla[2]]
      : null;

  const resolved: Array<{
    readonly point: WorldPoint;
    readonly ned: [number, number, number];
    readonly lla: [number, number, number] | null;
    readonly clampToGround: boolean;
    readonly terrainM: number | null;
  }> = [];

  for (const pt of options.points) {
    const terrainM =
      pt.terrainElevationM !== undefined &&
      pt.terrainElevationM !== null &&
      isFiniteNumber(pt.terrainElevationM)
        ? pt.terrainElevationM
        : null;
    if (
      pt.ned &&
      isFiniteNumber(pt.ned[0]) &&
      isFiniteNumber(pt.ned[1]) &&
      isFiniteNumber(pt.ned[2])
    ) {
      const ned: [number, number, number] = [pt.ned[0], pt.ned[1], pt.ned[2]];
      const clampToGround = Boolean(pt.clampToGround);
      const lla = validOrigin
        ? localNedToLla(ned, validOrigin)
        : pt.lla &&
            isValidLatLon(pt.lla[0], pt.lla[1]) &&
            pt.lla[2] !== null &&
            isFiniteNumber(pt.lla[2])
          ? ([pt.lla[0], pt.lla[1], pt.lla[2]] as [number, number, number])
          : null;
      resolved.push({
        point: { ned, ...(lla ? { lla } : {}), clampToGround },
        ned,
        lla,
        clampToGround,
        terrainM,
      });
    } else if (
      pt.lla &&
      validOrigin !== null &&
      isValidLatLon(pt.lla[0], pt.lla[1])
    ) {
      const alt =
        pt.lla[2] !== null && isFiniteNumber(pt.lla[2])
          ? pt.lla[2]
          : validOrigin[2];
      const lla: [number, number, number] = [pt.lla[0], pt.lla[1], alt];
      const ned = llaToLocalNed(lla, validOrigin);
      if (ned) {
        const clampToGround = pt.clampToGround ?? pt.lla[2] === null;
        resolved.push({
          point: { lla, ned, clampToGround },
          ned,
          lla,
          clampToGround,
          terrainM,
        });
      }
    }
  }

  if (resolved.length === 0) {
    return null;
  }

  const rawTop =
    options.insets?.topPx !== undefined &&
    isFiniteNumber(options.insets.topPx) &&
    options.insets.topPx >= 0
      ? options.insets.topPx
      : 84;
  const rawRight =
    options.insets?.rightPx !== undefined &&
    isFiniteNumber(options.insets.rightPx) &&
    options.insets.rightPx >= 0
      ? options.insets.rightPx
      : 48;
  const rawBottom =
    options.insets?.bottomPx !== undefined &&
    isFiniteNumber(options.insets.bottomPx) &&
    options.insets.bottomPx >= 0
      ? options.insets.bottomPx
      : 48;
  const rawLeft =
    options.insets?.leftPx !== undefined &&
    isFiniteNumber(options.insets.leftPx) &&
    options.insets.leftPx >= 0
      ? options.insets.leftPx
      : 48;

  const rawHoriz = Math.max(rawLeft, rawRight);
  const padX = Math.min(rawHoriz, options.widthPx * 0.3);
  const rawVert = Math.max(rawTop, rawBottom);
  const padY = Math.min(rawVert, options.heightPx * 0.3);

  const usableBounds = {
    leftPx: padX,
    rightPx: options.widthPx - padX,
    topPx: padY,
    bottomPx: options.heightPx - padY,
  };
  const usableW = Math.max(16, usableBounds.rightPx - usableBounds.leftPx);
  const usableH = Math.max(16, usableBounds.bottomPx - usableBounds.topPx);

  const bearingRad = wrapAngleSignedRad(options.bearingRad ?? 0);
  const pitchDeg = clampCameraPitchDeg(options.pitchDeg ?? 0);
  const pitchRad = pitchDeg * DEG_TO_RAD;
  const cosB = Math.cos(bearingRad);
  const sinB = Math.sin(bearingRad);
  const cosP = Math.max(Math.cos(pitchRad), 0.25);
  const sinP = Math.sin(pitchRad);

  const innerMarginX = Math.min(16, usableW * 0.04);
  const innerMarginY = Math.min(16, usableH * 0.04);
  const targetLeft = usableBounds.leftPx + innerMarginX;
  const targetRight = usableBounds.rightPx - innerMarginX;
  const targetTop = usableBounds.topPx + innerMarginY;
  const targetBottom = usableBounds.bottomPx - innerMarginY;
  const fitW = Math.max(8, targetRight - targetLeft);
  const fitH = Math.max(8, targetBottom - targetTop);
  const halfFitW = fitW * 0.5;
  const halfFitH = fitH * 0.5;
  const cx = options.widthPx * 0.5;
  const cy = options.heightPx * 0.5;
  // MapLibre GL JS default vertical FOV (~36.87 deg, tan(fov/2) = 1/3) puts the camera eye at 1.5 * heightPx.
  const camDistPx = Math.max(24, 1.5 * options.heightPx);

  let minU = Number.POSITIVE_INFINITY;
  let maxU = Number.NEGATIVE_INFINITY;
  let minW = Number.POSITIVE_INFINITY;
  let maxW = Number.NEGATIVE_INFINITY;

  const rotatedItems = resolved.map((item) => {
    const [n, e, d] = item.ned;
    const u = -n * sinB + e * cosB;
    const w = n * cosB + e * sinB;
    const elev = item.clampToGround
      ? 0
      : item.terrainM !== null && item.lla !== null
        ? item.lla[2] - item.terrainM
        : -d;
    if (u < minU) minU = u;
    if (u > maxU) maxU = u;
    if (w < minW) minW = w;
    if (w > maxW) maxW = w;
    return { ...item, u, w, elev };
  });

  const toCenterNed = (uC: number, wC: number): [number, number] => [
    wC * cosB - uC * sinB,
    wC * sinB + uC * cosB,
  ];

  const evaluateAt = (
    uC: number,
    wC: number,
    z: number,
  ): {
    readonly valid: boolean;
    readonly minX: number;
    readonly maxX: number;
    readonly minY: number;
    readonly maxY: number;
  } => {
    if (
      !isFiniteNumber(uC) ||
      !isFiniteNumber(wC) ||
      !isFiniteNumber(z) ||
      z <= 0
    ) {
      return { valid: false, minX: 0, maxX: 0, minY: 0, maxY: 0 };
    }
    const centerNed = toCenterNed(uC, wC);
    const centerLla =
      validOrigin !== null
        ? localNedToLla([centerNed[0], centerNed[1], 0], validOrigin)
        : null;
    const mercWorldPx =
      centerLla !== null
        ? z *
          2 *
          Math.PI *
          WGS84_SEMI_MAJOR_M *
          Math.max(1e-4, Math.cos(centerLla[0] * DEG_TO_RAD))
        : null;
    const centerMercX =
      centerLla !== null ? lonDegToMercatorNormX(centerLla[1]) : 0;
    const centerMercY =
      centerLla !== null ? latDegToMercatorNormY(centerLla[0]) : 0;

    let bMinX = Number.POSITIVE_INFINITY;
    let bMaxX = Number.NEGATIVE_INFINITY;
    let bMinY = Number.POSITIVE_INFINITY;
    let bMaxY = Number.NEGATIVE_INFINITY;

    const recordXY = (px: number, py: number): boolean => {
      if (!isFiniteNumber(px) || !isFiniteNumber(py)) {
        return false;
      }
      if (px < bMinX) bMinX = px;
      if (px > bMaxX) bMaxX = px;
      if (py < bMinY) bMinY = py;
      if (py > bMaxY) bMaxY = py;
      return true;
    };

    for (const item of rotatedItems) {
      const rightM = item.u - uC;
      const upM = item.w - wC;
      // 1. Orthographic projection (NedGridAdapter).
      const orthoX = cx + rightM * z;
      const orthoY = cy - (upM * cosP + item.elev * sinP) * z;
      if (!recordXY(orthoX, orthoY)) {
        return { valid: false, minX: 0, maxX: 0, minY: 0, maxY: 0 };
      }

      // 2. Tilted pinhole-perspective ground + vertical altitude projection (MapLibreAdapter).
      let rightPx = rightM * z;
      let upPx = upM * z;
      if (mercWorldPx !== null && item.lla !== null) {
        const northPx =
          -(latDegToMercatorNormY(item.lla[0]) - centerMercY) * mercWorldPx;
        let dMercX = lonDegToMercatorNormX(item.lla[1]) - centerMercX;
        dMercX -= Math.round(dMercX);
        const eastPx = dMercX * mercWorldPx;
        upPx = northPx * cosB + eastPx * sinB;
        rightPx = -northPx * sinB + eastPx * cosB;
      }
      const depth = camDistPx + upPx * sinP;
      if (depth <= 0.25 * camDistPx) {
        return { valid: false, minX: 0, maxX: 0, minY: 0, maxY: 0 };
      }
      const perspScale = camDistPx / depth;
      const perspX = cx + rightPx * perspScale;
      const perspY = cy - upPx * cosP * perspScale - item.elev * z * sinP;
      if (!recordXY(perspX, perspY)) {
        return { valid: false, minX: 0, maxX: 0, minY: 0, maxY: 0 };
      }

      // 3. Live active-adapter projection (includes loaded DEM terrain clearance & live viewport state).
      if (options.adapterEvaluator) {
        const evalAdapter = options.adapterEvaluator;
        const proj = evalAdapter.project(
          { centerNed, zoomPxPerM: z },
          item.point,
        );
        if (
          !proj.visible ||
          !isFiniteNumber(proj.x) ||
          !isFiniteNumber(proj.y)
        ) {
          return { valid: false, minX: 0, maxX: 0, minY: 0, maxY: 0 };
        }
        const normX = cx + (proj.x - evalAdapter.adapterWidthPx * 0.5);
        const normY = cy + (proj.y - evalAdapter.adapterHeightPx * 0.5);
        if (!recordXY(normX, normY)) {
          return { valid: false, minX: 0, maxX: 0, minY: 0, maxY: 0 };
        }
      }
    }

    return {
      valid: true,
      minX: bMinX,
      maxX: bMaxX,
      minY: bMinY,
      maxY: bMaxY,
    };
  };

  return {
    usableBounds,
    targetLeft,
    targetRight,
    targetTop,
    targetBottom,
    halfFitW,
    halfFitH,
    cx,
    cy,
    camDistPx,
    cosB,
    sinB,
    cosP,
    sinP,
    minU,
    maxU,
    minW,
    maxW,
    rotatedItems,
    toCenterNed,
    evaluateAt,
  };
}

/**
 * Evaluates whether `camera` still frames every point in `options` inside usable
 * padded bounds across the analytic orthographic/perspective models (at `options.widthPx`
 * × `options.heightPx`) and any live `adapterEvaluator`.
 */
export function doesFleetCameraFit(
  options: ComputeFleetFitOptions,
  camera: {
    readonly centerNed: readonly [number, number];
    readonly zoomPxPerM: number;
  },
): boolean {
  const model = prepareFleetFitModel(options);
  if (!model) {
    return false;
  }
  const [cN, cE] = camera.centerNed;
  if (!isFiniteNumber(cN) || !isFiniteNumber(cE)) {
    return false;
  }
  const uC = -cN * model.sinB + cE * model.cosB;
  const wC = cN * model.cosB + cE * model.sinB;
  const ev = model.evaluateAt(uC, wC, camera.zoomPxPerM);
  return (
    ev.valid &&
    ev.minX >= model.usableBounds.leftPx - 0.5 &&
    ev.maxX <= model.usableBounds.rightPx + 0.5 &&
    ev.minY >= model.usableBounds.topPx - 0.5 &&
    ev.maxY <= model.usableBounds.bottomPx + 0.5
  );
}

/**
 * Computes a bearing- and pitch-aware camera center and zoom (`<= DEFAULT_ZOOM_PX_PER_M`,
 * floored to 6 decimals) fitting the projected extent of every eligible positioned
 * point inside the measured padded viewport across both orthographic (`NedGridAdapter`)
 * and tilted pinhole-perspective (`MapLibreAdapter`) projections, or returns `null`
 * when no eligible positioned point is available.
 */
export function computeFleetFitCamera(
  options: ComputeFleetFitOptions,
): FleetFitResult | null {
  const model = prepareFleetFitModel(options);
  if (!model) {
    return null;
  }
  const {
    usableBounds,
    targetLeft,
    targetRight,
    targetTop,
    targetBottom,
    halfFitW,
    halfFitH,
    cx,
    cy,
    camDistPx,
    cosP,
    sinP,
    minU,
    maxU,
    minW,
    maxW,
    rotatedItems,
    toCenterNed,
    evaluateAt,
  } = model;

  let uCenter = (minU + maxU) * 0.5;
  let wCenter = (minW + maxW) * 0.5;
  let zoom = DEFAULT_ZOOM_PX_PER_M;

  for (const item of rotatedItems) {
    const du = Math.abs(item.u - uCenter);
    const dw = item.w - wCenter;
    const dyOrtho = Math.abs(dw * cosP + item.elev * sinP);
    if (du > 1e-6) {
      zoom = Math.min(zoom, halfFitW / du);
    }
    if (dyOrtho > 1e-6) {
      zoom = Math.min(zoom, halfFitH / dyOrtho);
    }
    if (sinP > 1e-4 && Math.abs(dw) > 1e-6) {
      zoom = Math.min(zoom, (0.35 * camDistPx) / (Math.abs(dw) * sinP));
    }
  }
  zoom = Math.max(MIN_ZOOM_PX_PER_M, Math.min(DEFAULT_ZOOM_PX_PER_M, zoom));

  const clampWCenterForPerspective = (
    candidateW: number,
    z: number,
  ): number => {
    if (sinP <= 1e-4 || z <= 0) {
      return candidateW;
    }
    // Only upM < 0 (wCenter > minW) approaches the tilted camera eye plane; bound wCenter so depth >= 0.32 * camDistPx.
    const maxForwardPanM = (0.68 * camDistPx) / (z * sinP);
    return Math.min(minW + maxForwardPanM, candidateW);
  };

  const isInsideTarget = (ev: ReturnType<typeof evaluateAt>): boolean =>
    ev.valid &&
    ev.minX >= targetLeft &&
    ev.maxX <= targetRight &&
    ev.minY >= targetTop &&
    ev.maxY <= targetBottom;

  for (let step = 0; step < 16; step += 1) {
    let ev = evaluateAt(uCenter, wCenter, zoom);
    if (!ev.valid) {
      if (zoom <= MIN_ZOOM_PX_PER_M) {
        break;
      }
      zoom = Math.max(MIN_ZOOM_PX_PER_M, zoom * 0.5);
      continue;
    }

    const errX = (ev.minX + ev.maxX) * 0.5 - cx;
    const errY = (ev.minY + ev.maxY) * 0.5 - cy;
    if (Math.abs(errX) > 0.5 || Math.abs(errY) > 0.5) {
      const nextU = uCenter + errX / zoom;
      const nextW = clampWCenterForPerspective(
        wCenter - errY / (zoom * cosP),
        zoom,
      );
      const shiftedEv = evaluateAt(nextU, nextW, zoom);
      if (shiftedEv.valid) {
        const prevExcess = Math.max(
          0,
          targetLeft - ev.minX,
          ev.maxX - targetRight,
          targetTop - ev.minY,
          ev.maxY - targetBottom,
        );
        const nextExcess = Math.max(
          0,
          targetLeft - shiftedEv.minX,
          shiftedEv.maxX - targetRight,
          targetTop - shiftedEv.minY,
          shiftedEv.maxY - targetBottom,
        );
        if (nextExcess <= prevExcess + 0.5) {
          uCenter = nextU;
          wCenter = nextW;
          ev = shiftedEv;
        }
      }
    }

    if (isInsideTarget(ev)) {
      break;
    }
    if (zoom <= MIN_ZOOM_PX_PER_M) {
      break;
    }

    const needHalfW = Math.max(Math.abs(ev.minX - cx), Math.abs(ev.maxX - cx));
    const needHalfH = Math.max(Math.abs(ev.minY - cy), Math.abs(ev.maxY - cy));
    const ratioW = needHalfW > halfFitW ? halfFitW / needHalfW : 1;
    const ratioH = needHalfH > halfFitH ? halfFitH / needHalfH : 1;
    const shrink = Math.min(ratioW, ratioH, 0.94) * 0.98;
    zoom = Math.max(MIN_ZOOM_PX_PER_M, zoom * Math.max(0.25, shrink));
  }

  let zoomPxPerM = Math.max(
    MIN_ZOOM_PX_PER_M,
    Math.min(DEFAULT_ZOOM_PX_PER_M, Math.floor(zoom * 1_000_000) / 1_000_000),
  );
  // Confirm floored 6-decimal zoom satisfies all evaluators (recentering and stepping down if needed).
  for (let guard = 0; guard < 24; guard += 1) {
    const checkEv = evaluateAt(uCenter, wCenter, zoomPxPerM);
    if (
      checkEv.valid &&
      checkEv.minX >= usableBounds.leftPx + 0.5 &&
      checkEv.maxX <= usableBounds.rightPx - 0.5 &&
      checkEv.minY >= usableBounds.topPx + 0.5 &&
      checkEv.maxY <= usableBounds.bottomPx - 0.5
    ) {
      break;
    }
    if (checkEv.valid) {
      const errX = (checkEv.minX + checkEv.maxX) * 0.5 - cx;
      const errY = (checkEv.minY + checkEv.maxY) * 0.5 - cy;
      if (Math.abs(errX) > 0.25 || Math.abs(errY) > 0.25) {
        const candU = uCenter + errX / zoomPxPerM;
        const candW = clampWCenterForPerspective(
          wCenter - errY / (zoomPxPerM * cosP),
          zoomPxPerM,
        );
        const recenteredEv = evaluateAt(candU, candW, zoomPxPerM);
        if (recenteredEv.valid) {
          uCenter = candU;
          wCenter = candW;
          if (
            recenteredEv.minX >= usableBounds.leftPx + 0.5 &&
            recenteredEv.maxX <= usableBounds.rightPx - 0.5 &&
            recenteredEv.minY >= usableBounds.topPx + 0.5 &&
            recenteredEv.maxY <= usableBounds.bottomPx - 0.5
          ) {
            break;
          }
        }
      }
    }
    if (zoomPxPerM <= MIN_ZOOM_PX_PER_M) {
      break;
    }
    zoomPxPerM = Math.max(
      MIN_ZOOM_PX_PER_M,
      Math.floor(zoomPxPerM * 0.88 * 1_000_000) / 1_000_000,
    );
  }

  const finalEv = evaluateAt(uCenter, wCenter, zoomPxPerM);
  if (
    !finalEv.valid ||
    finalEv.minX < usableBounds.leftPx - 0.5 ||
    finalEv.maxX > usableBounds.rightPx + 0.5 ||
    finalEv.minY < usableBounds.topPx - 0.5 ||
    finalEv.maxY > usableBounds.bottomPx + 0.5
  ) {
    return null;
  }

  const [centerNorthM, centerEastM] = toCenterNed(uCenter, wCenter);

  return {
    centerNed: [centerNorthM, centerEastM],
    zoomPxPerM,
    usableBounds,
  };
}

export interface NedGridAdapterOptions {
  widthPx?: number;
  heightPx?: number;
  zoomPxPerM?: number;
  centerNed?: [number, number];
  bearingRad?: number;
  pitchDeg?: number;
  originLla?: [number, number, number] | null;
}

export class NedGridAdapter implements ViewportAdapter {
  private widthPx: number;
  private heightPx: number;
  private centerNorthM: number;
  private centerEastM: number;
  private zoomPxPerM: number;
  private bearingRad: number;
  private pitchDeg: number;
  private originLla: [number, number, number] | null;

  constructor(options: NedGridAdapterOptions = {}) {
    this.widthPx = Math.max(1, options.widthPx ?? 800);
    this.heightPx = Math.max(1, options.heightPx ?? 600);
    this.centerNorthM = options.centerNed?.[0] ?? 0;
    this.centerEastM = options.centerNed?.[1] ?? 0;
    this.zoomPxPerM = clampZoom(options.zoomPxPerM ?? DEFAULT_ZOOM_PX_PER_M);
    this.bearingRad = wrapAngleSignedRad(options.bearingRad ?? 0);
    this.pitchDeg = clampCameraPitchDeg(options.pitchDeg ?? 0);
    this.originLla = options.originLla ? [...options.originLla] : null;
  }

  private resolveWorldPointNed(
    point: WorldPoint,
  ): [number, number, number] | null {
    if (
      point.ned &&
      isFiniteNumber(point.ned[0]) &&
      isFiniteNumber(point.ned[1]) &&
      isFiniteNumber(point.ned[2])
    ) {
      return [point.ned[0], point.ned[1], point.ned[2]];
    }
    if (point.lla && this.originLla) {
      return llaToLocalNed(point.lla, this.originLla);
    }
    return null;
  }

  project(point: WorldPoint): ScreenProjection {
    const ned = this.resolveWorldPointNed(point);
    if (!ned) {
      return { x: 0, y: 0, visible: false, rangeM: Number.NaN };
    }
    const dNorth = ned[0] - this.centerNorthM;
    const dEast = ned[1] - this.centerEastM;
    const rangeM = Math.hypot(dNorth, dEast);

    const cosB = Math.cos(this.bearingRad);
    const sinB = Math.sin(this.bearingRad);
    const upM = dNorth * cosB + dEast * sinB;
    const rightM = -dNorth * sinB + dEast * cosB;

    const pitchRad = this.pitchDeg * DEG_TO_RAD;
    const cosP = Math.cos(pitchRad);
    const sinP = Math.sin(pitchRad);
    const elevAboveGroundM = point.clampToGround ? 0 : -ned[2];

    const x = this.widthPx * 0.5 + rightM * this.zoomPxPerM;
    const y =
      this.heightPx * 0.5 -
      (upM * cosP + elevAboveGroundM * sinP) * this.zoomPxPerM;
    const marginPx = 64;
    const visible =
      x >= -marginPx &&
      x <= this.widthPx + marginPx &&
      y >= -marginPx &&
      y <= this.heightPx + marginPx;

    return { x, y, visible, rangeM };
  }

  unproject(xPx: number, yPx: number): UnprojectedWorldPoint {
    const safeX = isFiniteNumber(xPx) ? xPx : this.widthPx * 0.5;
    const safeY = isFiniteNumber(yPx) ? yPx : this.heightPx * 0.5;
    const cosP = Math.max(Math.cos(this.pitchDeg * DEG_TO_RAD), 0.25);
    const rightM = (safeX - this.widthPx * 0.5) / this.zoomPxPerM;
    const upM = (this.heightPx * 0.5 - safeY) / (this.zoomPxPerM * cosP);

    const cosB = Math.cos(this.bearingRad);
    const sinB = Math.sin(this.bearingRad);
    const dNorth = upM * cosB - rightM * sinB;
    const dEast = upM * sinB + rightM * cosB;

    const ned: [number, number, number] = [
      this.centerNorthM + dNorth,
      this.centerEastM + dEast,
      0,
    ];
    const lla = this.originLla ? localNedToLla(ned, this.originLla) : null;
    return { ned, lla };
  }

  screenCourseRad(worldHeadingRad: number, _anchor?: WorldPoint): number {
    void _anchor;
    return computePitchedScreenCourseRad(
      worldHeadingRad,
      this.bearingRad,
      this.pitchDeg,
    );
  }

  flyTo(point: WorldPoint, zoomPxPerM?: number): boolean {
    const ned = this.resolveWorldPointNed(point);
    if (!ned) {
      return false;
    }
    this.centerNorthM = ned[0];
    this.centerEastM = ned[1];
    if (zoomPxPerM !== undefined) {
      this.zoomPxPerM = clampZoom(zoomPxPerM);
    }
    return true;
  }

  setCamera(patch: Partial<ViewportCameraState>): void {
    if (
      patch.centerNed &&
      isFiniteNumber(patch.centerNed[0]) &&
      isFiniteNumber(patch.centerNed[1])
    ) {
      this.centerNorthM = patch.centerNed[0];
      this.centerEastM = patch.centerNed[1];
    }
    if (patch.zoomPxPerM !== undefined) {
      this.zoomPxPerM = clampZoom(patch.zoomPxPerM);
    }
    if (patch.bearingRad !== undefined) {
      this.bearingRad = wrapAngleSignedRad(patch.bearingRad);
    }
    if (patch.pitchDeg !== undefined) {
      this.pitchDeg = clampCameraPitchDeg(patch.pitchDeg);
    }
    if (patch.originLla !== undefined) {
      if (
        patch.originLla !== null &&
        isValidLatLon(patch.originLla[0], patch.originLla[1]) &&
        isFiniteNumber(patch.originLla[2])
      ) {
        this.originLla = [
          patch.originLla[0],
          patch.originLla[1],
          patch.originLla[2],
        ];
      } else if (patch.originLla === null) {
        this.originLla = null;
      }
    }
  }

  setViewportSize(widthPx: number, heightPx: number): void {
    if (isFiniteNumber(widthPx) && widthPx > 0) {
      this.widthPx = widthPx;
    }
    if (isFiniteNumber(heightPx) && heightPx > 0) {
      this.heightPx = heightPx;
    }
  }

  getCamera(): ViewportCameraState {
    return {
      centerNed: [this.centerNorthM, this.centerEastM],
      zoomPxPerM: this.zoomPxPerM,
      bearingRad: this.bearingRad,
      pitchDeg: this.pitchDeg,
      originLla: this.originLla ? [...this.originLla] : null,
    };
  }

  getViewportSize(): ViewportSize {
    return { widthPx: this.widthPx, heightPx: this.heightPx };
  }
}

/**
 * Computes USV / UXS bow heading versus velocity-over-ground course vectors
 * (Thor I. Fossen Ch. 2 crab-angle beta = chi - psi), suppressing course-split
 * jitter below USV_CRAB_SPEED_DEADBAND_MPS (0.15 m/s).
 */
export function computeCrabAngleVectors(
  headingRad: number,
  vnMps: number,
  veMps: number,
  deadbandMps = USV_CRAB_SPEED_DEADBAND_MPS,
): CrabAngleVectors {
  const bowRad = wrapAngleSignedRad(headingRad);
  const rawSpeed =
    isFiniteNumber(vnMps) && isFiniteNumber(veMps)
      ? Math.hypot(vnMps, veMps)
      : 0;
  const safeDeadband =
    isFiniteNumber(deadbandMps) && deadbandMps >= 0
      ? deadbandMps
      : USV_CRAB_SPEED_DEADBAND_MPS;

  if (rawSpeed < safeDeadband) {
    return {
      bowRad,
      courseOverGroundRad: bowRad,
      crabAngleRad: 0,
      groundspeedMps: rawSpeed,
      hasCourseSplit: false,
    };
  }

  const courseOverGroundRad = Math.atan2(veMps, vnMps);
  const crabAngleRad = wrapAngleSignedRad(courseOverGroundRad - bowRad);
  return {
    bowRad,
    courseOverGroundRad,
    crabAngleRad,
    groundspeedMps: rawSpeed,
    hasCourseSplit: true,
  };
}

export function resolveDomainGlyphKind(
  domain: UxsDomainKind,
): TacticalGlyphKind {
  return domain;
}

export function resolveVehicleSafetyTone(
  vehicle: Pick<
    VehicleEntityState,
    "poisoned" | "authority" | "armed" | "healthFlags" | "sysStatus"
  >,
  options?: { isStale?: boolean },
): TacticalPaletteColors {
  return TACTICAL_TONE_PALETTE[evaluateVehicleSafetySeverity(vehicle, options)];
}

export function resolveContactPalette(
  feedStatus: CopFeedStatus,
): TacticalPaletteColors {
  return feedStatus === "live"
    ? TACTICAL_TONE_PALETTE["contact-live"]
    : TACTICAL_TONE_PALETTE["contact-muted"];
}

/**
 * Bounded per-entity breadcrumb wake buffer sampled on significant horizontal
 * motion so stationary hover/idle frames do not evict historical wake trails.
 */
export class WakeTrailBook {
  private readonly capacity: number;
  private readonly minStepM: number;
  private readonly trails = new Map<string, NedSample[]>();

  constructor(
    capacity = DEFAULT_WAKE_RING_CAPACITY,
    minStepM = DEFAULT_WAKE_MIN_STEP_M,
  ) {
    this.capacity = Math.max(2, Math.trunc(capacity));
    this.minStepM = Math.max(0, minStepM);
  }

  record(entityId: string, ned: readonly [number, number, number]): void {
    if (
      !isFiniteNumber(ned[0]) ||
      !isFiniteNumber(ned[1]) ||
      !isFiniteNumber(ned[2])
    ) {
      return;
    }
    let samples = this.trails.get(entityId);
    if (!samples) {
      samples = [];
      this.trails.set(entityId, samples);
    }
    const last = samples[samples.length - 1];
    if (last) {
      const dist = Math.hypot(ned[0] - last.northM, ned[1] - last.eastM);
      if (dist < this.minStepM) {
        return;
      }
    }
    if (samples.length >= this.capacity) {
      samples.shift();
    }
    samples.push({ northM: ned[0], eastM: ned[1], downM: ned[2] });
  }

  getTrail(entityId: string): readonly NedSample[] {
    return this.trails.get(entityId) ?? [];
  }

  pruneExcept(activeIds: ReadonlySet<string>): void {
    for (const key of this.trails.keys()) {
      if (!activeIds.has(key)) {
        this.trails.delete(key);
      }
    }
  }

  clear(): void {
    this.trails.clear();
  }
}

export interface RangeRingLabelPosition {
  readonly x: number;
  readonly y: number;
  readonly placement: "north" | "east" | "southeast" | "south";
}

/**
 * Resolves an unobstructed screen coordinate for a concentric range-ring label
 * so northern ring arcs never collide with the floating .viewport-toolbar band.
 */
export function resolveRangeRingLabelPosition(
  cx: number,
  cy: number,
  radiusPx: number,
  widthPx: number,
  heightPx: number,
  toolbarBottomPx: number,
): RangeRingLabelPosition | null {
  if (
    !isFiniteNumber(cx) ||
    !isFiniteNumber(cy) ||
    !isFiniteNumber(radiusPx) ||
    radiusPx <= 0
  ) {
    return null;
  }
  const safeToolbarBottom = isFiniteNumber(toolbarBottomPx)
    ? Math.max(0, toolbarBottomPx)
    : 0;
  // 11px monospace ascenders + 5px breathing room beneath toolbar bottom.
  const safeBaselineMinY = safeToolbarBottom + 16;
  const maxLabelX = widthPx - 44;
  const maxBaselineY = heightPx - 8;

  const northX = cx + 6;
  const northY = cy - radiusPx + 13;
  if (
    northY >= safeBaselineMinY &&
    northY <= maxBaselineY &&
    northX >= 6 &&
    northX <= maxLabelX
  ) {
    return { x: northX, y: northY, placement: "north" };
  }

  const eastX = cx + radiusPx + 6;
  const eastY = Math.max(safeBaselineMinY, cy - 5);
  if (eastX >= 6 && eastX <= maxLabelX && eastY <= maxBaselineY) {
    return { x: eastX, y: eastY, placement: "east" };
  }

  const diagOffset = radiusPx * Math.SQRT1_2;
  const seX = cx + diagOffset + 5;
  const seY = cy + diagOffset - 4;
  if (
    seX >= 6 &&
    seX <= maxLabelX &&
    seY >= safeBaselineMinY &&
    seY <= maxBaselineY
  ) {
    return { x: seX, y: seY, placement: "southeast" };
  }

  const southX = cx + 6;
  const southY = cy + radiusPx - 6;
  if (
    southY >= safeBaselineMinY &&
    southY <= maxBaselineY &&
    southX >= 6 &&
    southX <= maxLabelX
  ) {
    return { x: southX, y: southY, placement: "south" };
  }

  return null;
}
