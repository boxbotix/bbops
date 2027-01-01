// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { haversineMeters } from "../director/annotations";
import {
  type ResolvedVehiclePose,
  SKG_VEHICLE_FRESH_MS,
  WS1_KINEMATICS_FRESH_MS,
} from "../hud/view-model";
import type { VehicleMissionState } from "../stores/skg.svelte";
import { MAX_MISSION_WAYPOINTS, isFiniteNumber, isValidLatLon } from "../uxs";
import type { MissionWaypoint } from "./survey";

export const MISSION_NON_CLOSING_THRESHOLD_MS = 10_000;
export const MISSION_CLOSING_DEADBAND_M = 0.5;
export const MISSION_MIN_ETA_SPEED_MPS = 0.05;

export const MIN_MISSION_LAT_E7 = -900_000_000;
export const MAX_MISSION_LAT_E7 = 900_000_000;
export const MIN_MISSION_LON_E7 = -1_800_000_000;
export const MAX_MISSION_LON_E7 = 1_800_000_000;

const MIN_COMPARABLE_EPOCH_MS = 946_684_800_000; // 2000-01-01T00:00:00Z
const MAX_DISPLAY_ETA_SEC = 86_400;

export interface MissionClosingTrackerState {
  readonly committedWaypoints: readonly MissionWaypoint[];
  readonly seq: number;
  readonly bestDistanceM: number;
  readonly lastClosingAtMs: number;
}

export interface MissionNonClosingWarning {
  readonly waypointNumber: number;
  readonly elapsedSec: number;
  readonly distanceText: string;
  readonly message: string;
}

export interface EvaluateMissionProgressInput {
  readonly vehicleKey: string | null;
  readonly mission: VehicleMissionState | null | undefined;
  readonly committedWaypoints: readonly MissionWaypoint[] | null;
  readonly committedProgressAttributed: boolean;
  readonly vehicleFresh: boolean;
  readonly pose: ResolvedVehiclePose | null | undefined;
  readonly nowMs: number;
  readonly poseObservationRefMs?: number | null;
  readonly poseReceiptMs?: number | null;
  readonly localPosReceiptMs?: number | null;
  readonly skgIngestedLive?: boolean;
  readonly nonClosingThresholdMs?: number;
  readonly closingDeadbandM?: number;
  readonly minEtaSpeedMps?: number;
}

export interface MissionProgressEvaluation {
  readonly distanceM: number | null;
  readonly distanceText: string;
  readonly etaSec: number | null;
  readonly etaText: string;
  readonly nonClosingWarning: MissionNonClosingWarning | null;
  readonly nextTracker: MissionClosingTrackerState | null;
}

const NOT_APPLICABLE_EVALUATION: MissionProgressEvaluation = {
  distanceM: null,
  distanceText: "—",
  etaSec: null,
  etaText: "—",
  nonClosingWarning: null,
  nextTracker: null,
};

function isValidMissionWaypointCoords(
  wp: MissionWaypoint | undefined,
): wp is MissionWaypoint {
  return (
    wp !== undefined &&
    Number.isInteger(wp.lat_e7) &&
    wp.lat_e7 >= MIN_MISSION_LAT_E7 &&
    wp.lat_e7 <= MAX_MISSION_LAT_E7 &&
    Number.isInteger(wp.lon_e7) &&
    wp.lon_e7 >= MIN_MISSION_LON_E7 &&
    wp.lon_e7 <= MAX_MISSION_LON_E7
  );
}

export function formatMissionDistanceMeters(distanceM: number): string {
  if (!isFiniteNumber(distanceM) || distanceM < 0) {
    return "unknown";
  }
  const roundedTenths = Math.round(distanceM * 10) / 10;
  if (roundedTenths < 100) {
    return `${roundedTenths.toFixed(1)} m`;
  }
  const roundedMeters = Math.round(distanceM);
  if (roundedMeters < 1_000) {
    return `${roundedMeters} m`;
  }
  return `${(distanceM / 1_000).toFixed(2)} km`;
}

export function formatMissionEtaSeconds(etaSec: number): string {
  if (!isFiniteNumber(etaSec) || etaSec < 0) {
    return "unknown";
  }
  if (etaSec === 0) {
    return "0s";
  }
  if (etaSec < 1) {
    return "<1s";
  }
  const totalSec = Math.round(etaSec);
  if (totalSec < 60) {
    return `${totalSec}s`;
  }
  if (totalSec < 3_600) {
    const min = Math.floor(totalSec / 60);
    const sec = totalSec % 60;
    return `${min}m ${sec}s`;
  }
  if (totalSec <= MAX_DISPLAY_ETA_SEC) {
    const hr = Math.floor(totalSec / 3_600);
    const min = Math.floor((totalSec % 3_600) / 60);
    return `${hr}h ${min}m`;
  }
  return ">24h";
}

function isPoseEnvelopeFresh(
  pose: ResolvedVehiclePose,
  nowMs: number,
  poseReceiptMs: number | null | undefined,
): { readonly ok: boolean; readonly thresholdMs: number } {
  const thresholdMs =
    pose.source === "ws1" ? WS1_KINEMATICS_FRESH_MS : SKG_VEHICLE_FRESH_MS;
  if (pose.stale || !isFiniteNumber(nowMs)) {
    return { ok: false, thresholdMs };
  }
  if (isFiniteNumber(poseReceiptMs)) {
    const receiptElapsedMs = nowMs - poseReceiptMs;
    if (receiptElapsedMs > thresholdMs || receiptElapsedMs < -thresholdMs) {
      return { ok: false, thresholdMs };
    }
  }
  return { ok: true, thresholdMs };
}

function isSubstreamTimestampFresh(
  observedAtMs: number | null | undefined,
  poseSource: ResolvedVehiclePose["source"],
  thresholdMs: number,
  nowMs: number,
  poseObservationRefMs: number | null | undefined,
  poseReceiptMs: number | null | undefined,
  substreamReceiptMs: number | null | undefined,
  skgIngestedLive: boolean | undefined,
  requireNonNull: boolean,
): boolean {
  if (observedAtMs === null) {
    return !requireNonNull;
  }
  if (!isFiniteNumber(observedAtMs)) {
    return true;
  }
  let producerLagMs: number | null = null;
  if (isFiniteNumber(poseObservationRefMs)) {
    producerLagMs = poseObservationRefMs - observedAtMs;
    if (producerLagMs > thresholdMs || producerLagMs < -thresholdMs) {
      return false;
    }
  }
  const isLiveSource = poseSource === "ws1" || skgIngestedLive === true;
  const hasSubstreamReceipt = isFiniteNumber(substreamReceiptMs);
  const hasPoseReceipt = isFiniteNumber(poseReceiptMs);
  if (isLiveSource && hasSubstreamReceipt) {
    const subReceiptLagMs = nowMs - (substreamReceiptMs as number);
    if (subReceiptLagMs > thresholdMs || subReceiptLagMs < -thresholdMs) {
      return false;
    }
  }
  if (hasPoseReceipt && producerLagMs !== null) {
    const combinedAgeMs =
      Math.max(0, producerLagMs) +
      Math.max(0, nowMs - (poseReceiptMs as number));
    if (combinedAgeMs > thresholdMs) {
      return false;
    }
  }
  const shouldCheckWallClock =
    poseSource === "skg"
      ? skgIngestedLive !== true
      : !hasSubstreamReceipt &&
        !hasPoseReceipt &&
        nowMs >= MIN_COMPARABLE_EPOCH_MS &&
        observedAtMs >= MIN_COMPARABLE_EPOCH_MS;
  if (shouldCheckWallClock) {
    const wallLagMs = nowMs - observedAtMs;
    if (wallLagMs > thresholdMs || wallLagMs < -thresholdMs) {
      return false;
    }
  }
  return true;
}

/**
 * Pure mission progress evaluator computing active-waypoint spherical distance,
 * measured-ground-speed ETA, `"unknown"` stale fallbacks, and per-vehicle
 * active-leg non-closing warnings keyed by `(committedWaypoints, seq)`.
 */
export function evaluateMissionProgress(
  input: EvaluateMissionProgressInput,
  prevTracker: MissionClosingTrackerState | null = null,
): MissionProgressEvaluation {
  const {
    vehicleKey,
    mission,
    committedWaypoints,
    committedProgressAttributed,
    vehicleFresh,
    pose,
    nowMs,
  } = input;

  if (vehicleKey === null || vehicleKey.length === 0) {
    return NOT_APPLICABLE_EVALUATION;
  }

  const nonClosingThresholdMs =
    input.nonClosingThresholdMs ?? MISSION_NON_CLOSING_THRESHOLD_MS;
  const closingDeadbandM = input.closingDeadbandM ?? MISSION_CLOSING_DEADBAND_M;
  const minEtaSpeedMps = input.minEtaSpeedMps ?? MISSION_MIN_ETA_SPEED_MPS;

  // Require committedProgressAttributed before trusting SKG mission progress
  // against a local committed plan so pre-upload stale SKG snapshots cannot
  // suppress `"unknown"` or misattribute an active waypoint.
  const attributedMission =
    mission?.hasMission === true &&
    (committedWaypoints === null || committedProgressAttributed)
      ? mission
      : null;

  if (committedWaypoints === null) {
    if (
      attributedMission === null ||
      attributedMission.state === "no-mission" ||
      attributedMission.state === "complete" ||
      (attributedMission.state === "unknown" && attributedMission.total === 0)
    ) {
      return NOT_APPLICABLE_EVALUATION;
    }
    return {
      distanceM: null,
      distanceText: "unknown",
      etaSec: null,
      etaText: "unknown",
      nonClosingWarning: null,
      nextTracker: null,
    };
  }

  if (
    attributedMission !== null &&
    (attributedMission.state === "no-mission" ||
      attributedMission.state === "complete")
  ) {
    return NOT_APPLICABLE_EVALUATION;
  }

  if (
    !committedProgressAttributed ||
    attributedMission === null ||
    (attributedMission.state !== "active" &&
      attributedMission.state !== "paused" &&
      attributedMission.state !== "not-started") ||
    !Number.isInteger(attributedMission.total) ||
    attributedMission.total < 1 ||
    attributedMission.total > MAX_MISSION_WAYPOINTS ||
    !Number.isInteger(attributedMission.seq) ||
    attributedMission.seq < 0 ||
    attributedMission.seq >= attributedMission.total ||
    committedWaypoints.length !== attributedMission.total
  ) {
    return {
      distanceM: null,
      distanceText: "unknown",
      etaSec: null,
      etaText: "unknown",
      nonClosingWarning: null,
      nextTracker: null,
    };
  }

  const targetWp = committedWaypoints[attributedMission.seq];
  if (!isValidMissionWaypointCoords(targetWp)) {
    return {
      distanceM: null,
      distanceText: "unknown",
      etaSec: null,
      etaText: "unknown",
      nonClosingWarning: null,
      nextTracker: null,
    };
  }

  const isActiveState = attributedMission.state === "active";
  const sameCommittedLeg =
    isActiveState &&
    prevTracker !== null &&
    prevTracker.committedWaypoints === committedWaypoints &&
    prevTracker.seq === attributedMission.seq;

  let distanceM: number | null = null;
  let distanceText = "unknown";
  let etaSec: number | null = null;
  let etaText = "unknown";

  if (vehicleFresh && pose !== null && pose !== undefined) {
    const env = isPoseEnvelopeFresh(pose, nowMs, input.poseReceiptMs);
    const globalFresh =
      env.ok &&
      pose.lla !== null &&
      isValidLatLon(pose.lla[0], pose.lla[1]) &&
      isSubstreamTimestampFresh(
        pose.globalPosObservedAtMs,
        pose.source,
        env.thresholdMs,
        nowMs,
        input.poseObservationRefMs,
        input.poseReceiptMs,
        undefined,
        input.skgIngestedLive,
        pose.source === "skg",
      );

    if (globalFresh && pose.lla !== null) {
      const rawDistM = haversineMeters(
        { lat: pose.lla[0], lon: pose.lla[1] },
        { lat: targetWp.lat_e7 / 1e7, lon: targetWp.lon_e7 / 1e7 },
      );
      if (isFiniteNumber(rawDistM) && rawDistM >= 0) {
        distanceM = rawDistM;
        distanceText = formatMissionDistanceMeters(rawDistM);

        const localVelFresh =
          pose.hasLocalPos &&
          isFiniteNumber(pose.vel[0]) &&
          isFiniteNumber(pose.vel[1]) &&
          isSubstreamTimestampFresh(
            pose.localPosObservedAtMs,
            pose.source,
            env.thresholdMs,
            nowMs,
            input.poseObservationRefMs,
            input.poseReceiptMs,
            input.localPosReceiptMs,
            input.skgIngestedLive,
            true,
          );

        if (localVelFresh) {
          const groundspeedMps = Math.hypot(pose.vel[0], pose.vel[1]);
          if (isFiniteNumber(groundspeedMps) && groundspeedMps >= 0) {
            if (rawDistM === 0) {
              etaSec = 0;
              etaText = "0s";
            } else if (groundspeedMps < minEtaSpeedMps) {
              etaSec = null;
              etaText = "—";
            } else {
              const computedEtaSec = rawDistM / groundspeedMps;
              if (isFiniteNumber(computedEtaSec) && computedEtaSec >= 0) {
                etaSec = computedEtaSec;
                etaText = formatMissionEtaSeconds(computedEtaSec);
              }
            }
          }
        }
      }
    }
  }

  if (!isActiveState) {
    return {
      distanceM,
      distanceText,
      etaSec,
      etaText,
      nonClosingWarning: null,
      nextTracker: null,
    };
  }

  // Keep stale measurements distinct from confirmed plan or sequence changes:
  // retain the active leg baseline while suppressing warnings when distance is unknown.
  if (distanceM === null) {
    return {
      distanceM: null,
      distanceText,
      etaSec: null,
      etaText,
      nonClosingWarning: null,
      nextTracker: sameCommittedLeg ? prevTracker : null,
    };
  }

  if (
    !sameCommittedLeg ||
    prevTracker === null ||
    !isFiniteNumber(prevTracker.bestDistanceM) ||
    !isFiniteNumber(prevTracker.lastClosingAtMs) ||
    nowMs < prevTracker.lastClosingAtMs
  ) {
    return {
      distanceM,
      distanceText,
      etaSec,
      etaText,
      nonClosingWarning: null,
      nextTracker: {
        committedWaypoints,
        seq: attributedMission.seq,
        bestDistanceM: distanceM,
        lastClosingAtMs: nowMs,
      },
    };
  }

  if (distanceM <= prevTracker.bestDistanceM - closingDeadbandM) {
    return {
      distanceM,
      distanceText,
      etaSec,
      etaText,
      nonClosingWarning: null,
      nextTracker: {
        committedWaypoints,
        seq: attributedMission.seq,
        bestDistanceM: distanceM,
        lastClosingAtMs: nowMs,
      },
    };
  }

  const elapsedMs = nowMs - prevTracker.lastClosingAtMs;
  if (elapsedMs >= nonClosingThresholdMs) {
    const waypointNumber = attributedMission.seq + 1;
    const elapsedSec = Math.floor(elapsedMs / 1_000);
    const nonClosingWarning: MissionNonClosingWarning = {
      waypointNumber,
      elapsedSec,
      distanceText,
      message: `Not closing on WP ${waypointNumber} for ${elapsedSec}s (${distanceText} remaining) — check current, obstacle, or mode, or click Pause.`,
    };
    return {
      distanceM,
      distanceText,
      etaSec,
      etaText,
      nonClosingWarning,
      nextTracker: prevTracker,
    };
  }

  return {
    distanceM,
    distanceText,
    etaSec,
    etaText,
    nonClosingWarning: null,
    nextTracker: prevTracker,
  };
}
