// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { describe, expect, it } from "vitest";
import type { ResolvedVehiclePose } from "../hud/view-model";
import type { VehicleMissionState } from "../stores/skg.svelte";
import {
  type EvaluateMissionProgressInput,
  MAX_MISSION_LAT_E7,
  MAX_MISSION_LON_E7,
  MIN_MISSION_LAT_E7,
  MIN_MISSION_LON_E7,
  MISSION_CLOSING_DEADBAND_M,
  MISSION_MIN_ETA_SPEED_MPS,
  MISSION_NON_CLOSING_THRESHOLD_MS,
  type MissionClosingTrackerState,
  type MissionProgressEvaluation,
  evaluateMissionProgress,
  formatMissionDistanceMeters,
  formatMissionEtaSeconds,
} from "./progress";
import type { MissionWaypoint } from "./survey";

const SPHERE_RADIUS_M = 6_371_008.8;
const BASE_EPOCH_MS = Date.parse("2026-12-31T12:00:00.000Z");

function makeWaypoint(
  seq: number,
  latE7: number,
  lonE7: number,
): MissionWaypoint {
  return {
    seq,
    frame: "global-relative-alt-int",
    lat_e7: latE7,
    lon_e7: lonE7,
    alt_m: 0,
    accept_radius_m: 0,
    yaw_deg: null,
  };
}

function makeMission(
  overrides: Partial<VehicleMissionState> = {},
): VehicleMissionState {
  return {
    hasMission: true,
    state: "active",
    seq: 0,
    total: 3,
    hasMissionReached: false,
    reachedSeq: -1,
    missionObservedAt: "2026-12-31T12:00:00.000Z",
    missionReachedObservedAt: null,
    ...overrides,
  };
}

function makePose(
  latDeg: number,
  lonDeg: number,
  velNorthMps: number,
  velEastMps: number,
  nowMs: number,
  overrides: Partial<ResolvedVehiclePose> = {},
): ResolvedVehiclePose {
  return {
    source: "ws1",
    stale: false,
    hasAttitude: true,
    hasHeading: true,
    hasLocalPos: true,
    hasVerifiedFrameReference: true,
    quat: [1, 0, 0, 0],
    ned: [0, 0, 0],
    vel: [velNorthMps, velEastMps, 0],
    headingDeg: 0,
    headingRad: 0,
    lla: [latDeg, lonDeg, 0],
    localPosObservedAtMs: nowMs,
    globalPosObservedAtMs: nowMs,
    ...overrides,
  };
}

/**
 * Independent spherical great-circle oracle using 3D unit-vector chord norm
 * `2 * R * asin(||u_a - u_b|| / 2)` in ECEF Cartesian space (algebraically
 * distinct from haversine's `sin^2(dLat/2) + cos(lat1)cos(lat2)sin^2(dLon/2)`).
 */
function chordGreatCircleMeters(
  lat1Deg: number,
  lon1Deg: number,
  lat2Deg: number,
  lon2Deg: number,
): number {
  const toRad = Math.PI / 180;
  const p1 = lat1Deg * toRad;
  const l1 = lon1Deg * toRad;
  const p2 = lat2Deg * toRad;
  const l2 = lon2Deg * toRad;
  const x1 = Math.cos(p1) * Math.cos(l1);
  const y1 = Math.cos(p1) * Math.sin(l1);
  const z1 = Math.sin(p1);
  const x2 = Math.cos(p2) * Math.cos(l2);
  const y2 = Math.cos(p2) * Math.sin(l2);
  const z2 = Math.sin(p2);
  const halfChord = Math.min(1, 0.5 * Math.hypot(x2 - x1, y2 - y1, z2 - z1));
  return 2 * SPHERE_RADIUS_M * Math.asin(halfChord);
}

interface ReferenceLegState {
  readonly planRef: readonly MissionWaypoint[];
  readonly seq: number;
  readonly bestDistM: number;
  readonly lastClosedMs: number;
}

interface ReferenceStepOutput {
  readonly distanceText: string;
  readonly etaText: string;
  readonly warningActive: boolean;
  readonly warningWp: number | null;
  readonly warningElapsedSec: number | null;
  readonly nextState: ReferenceLegState | null;
}

/**
 * Independent test-owned reference model derived directly from the #184
 * specification contract.
 */
function stepReferenceModel(
  input: EvaluateMissionProgressInput,
  prev: ReferenceLegState | null,
): ReferenceStepOutput {
  if (!input.vehicleKey) {
    return {
      distanceText: "—",
      etaText: "—",
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: null,
    };
  }

  const m =
    input.mission?.hasMission === true &&
    (input.committedWaypoints === null || input.committedProgressAttributed)
      ? input.mission
      : null;

  if (input.committedWaypoints === null) {
    if (
      m === null ||
      m.state === "no-mission" ||
      m.state === "complete" ||
      (m.state === "unknown" && m.total === 0)
    ) {
      return {
        distanceText: "—",
        etaText: "—",
        warningActive: false,
        warningWp: null,
        warningElapsedSec: null,
        nextState: null,
      };
    }
    return {
      distanceText: "unknown",
      etaText: "unknown",
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: null,
    };
  }

  if (m !== null && (m.state === "no-mission" || m.state === "complete")) {
    return {
      distanceText: "—",
      etaText: "—",
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: null,
    };
  }

  const validTarget =
    input.committedProgressAttributed &&
    m !== null &&
    (m.state === "active" ||
      m.state === "paused" ||
      m.state === "not-started") &&
    Number.isInteger(m.total) &&
    m.total >= 1 &&
    m.total <= 128 &&
    Number.isInteger(m.seq) &&
    m.seq >= 0 &&
    m.seq < m.total &&
    input.committedWaypoints.length === m.total
      ? input.committedWaypoints[m.seq]
      : undefined;

  if (
    validTarget === undefined ||
    !Number.isInteger(validTarget.lat_e7) ||
    validTarget.lat_e7 < -900_000_000 ||
    validTarget.lat_e7 > 900_000_000 ||
    !Number.isInteger(validTarget.lon_e7) ||
    validTarget.lon_e7 < -1_800_000_000 ||
    validTarget.lon_e7 > 1_800_000_000
  ) {
    return {
      distanceText: "unknown",
      etaText: "unknown",
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: null,
    };
  }

  const poseLimitMs = input.pose?.source === "skg" ? 2_500 : 1_000;
  const poseEnvelopeOk =
    input.vehicleFresh &&
    input.pose !== null &&
    input.pose !== undefined &&
    !input.pose.stale &&
    Number.isFinite(input.nowMs) &&
    (input.poseReceiptMs === undefined ||
      input.poseReceiptMs === null ||
      Math.abs(input.nowMs - input.poseReceiptMs) <= poseLimitMs);

  const globalSubstreamOk =
    poseEnvelopeOk &&
    input.pose?.lla !== null &&
    input.pose?.lla !== undefined &&
    Math.abs(input.pose.lla[0]) <= 90 &&
    Math.abs(input.pose.lla[1]) <= 180 &&
    !(
      input.pose.source === "skg" && input.pose.globalPosObservedAtMs === null
    ) &&
    (typeof input.pose.globalPosObservedAtMs !== "number" ||
      input.poseObservationRefMs === undefined ||
      input.poseObservationRefMs === null ||
      Math.abs(input.poseObservationRefMs - input.pose.globalPosObservedAtMs) <=
        poseLimitMs);

  let distM: number | null = null;
  let distanceText = "unknown";
  let etaText = "unknown";

  if (globalSubstreamOk && input.pose?.lla) {
    distM = chordGreatCircleMeters(
      input.pose.lla[0],
      input.pose.lla[1],
      validTarget.lat_e7 / 1e7,
      validTarget.lon_e7 / 1e7,
    );
    const tenths = Math.round(distM * 10) / 10;
    distanceText =
      tenths < 100
        ? `${tenths.toFixed(1)} m`
        : Math.round(distM) < 1_000
          ? `${Math.round(distM)} m`
          : `${(distM / 1_000).toFixed(2)} km`;

    const localSubstreamOk =
      input.pose.hasLocalPos &&
      input.pose.localPosObservedAtMs !== null &&
      (typeof input.pose.localPosObservedAtMs !== "number" ||
        input.poseObservationRefMs === undefined ||
        input.poseObservationRefMs === null ||
        Math.abs(
          input.poseObservationRefMs - input.pose.localPosObservedAtMs,
        ) <= poseLimitMs);

    if (localSubstreamOk) {
      const speed = Math.hypot(input.pose.vel[0], input.pose.vel[1]);
      if (distM === 0) {
        etaText = "0s";
      } else if (speed < MISSION_MIN_ETA_SPEED_MPS) {
        etaText = "—";
      } else {
        const rawEta = distM / speed;
        if (rawEta < 1) {
          etaText = "<1s";
        } else {
          const s = Math.round(rawEta);
          etaText =
            s < 60
              ? `${s}s`
              : s < 3_600
                ? `${Math.floor(s / 60)}m ${s % 60}s`
                : s <= 86_400
                  ? `${Math.floor(s / 3_600)}h ${Math.floor((s % 3_600) / 60)}m`
                  : ">24h";
        }
      }
    }
  }

  if (m!.state !== "active") {
    return {
      distanceText,
      etaText,
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: null,
    };
  }

  const sameLeg =
    prev !== null &&
    prev.planRef === input.committedWaypoints &&
    prev.seq === m!.seq;

  if (distM === null) {
    return {
      distanceText,
      etaText,
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: sameLeg ? prev : null,
    };
  }

  if (!sameLeg || prev === null || input.nowMs < prev.lastClosedMs) {
    return {
      distanceText,
      etaText,
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: {
        planRef: input.committedWaypoints,
        seq: m!.seq,
        bestDistM: distM,
        lastClosedMs: input.nowMs,
      },
    };
  }

  if (distM <= prev.bestDistM - MISSION_CLOSING_DEADBAND_M) {
    return {
      distanceText,
      etaText,
      warningActive: false,
      warningWp: null,
      warningElapsedSec: null,
      nextState: {
        planRef: input.committedWaypoints,
        seq: m!.seq,
        bestDistM: distM,
        lastClosedMs: input.nowMs,
      },
    };
  }

  const elapsedMs = input.nowMs - prev.lastClosedMs;
  if (elapsedMs >= MISSION_NON_CLOSING_THRESHOLD_MS) {
    return {
      distanceText,
      etaText,
      warningActive: true,
      warningWp: m!.seq + 1,
      warningElapsedSec: Math.floor(elapsedMs / 1_000),
      nextState: prev,
    };
  }

  return {
    distanceText,
    etaText,
    warningActive: false,
    warningWp: null,
    warningElapsedSec: null,
    nextState: prev,
  };
}

describe("evaluateMissionProgress", () => {
  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("computes hand-derived spherical distance, ground-speed ETA, stationary em-dash ETA, and formatting crossover boundaries", () => {
    // Hand derivation on prime meridian (lon = 0):
    // dLat = 0.0005 deg -> arc = 6,371,008.8 * (0.0005 * pi / 180) = 55.5975401 m -> "55.6 m"
    // At speed = 2.0 m/s -> ETA = 27.79877 s -> "28s"
    const plan = [
      makeWaypoint(0, 5_000, 0),
      makeWaypoint(1, 10_000, 0),
    ] as const;

    const moving = evaluateMissionProgress({
      vehicleKey: "v4-127-0-0-1-p14562-s2",
      mission: makeMission({ state: "active", seq: 0, total: 2 }),
      committedWaypoints: plan,
      committedProgressAttributed: true,
      vehicleFresh: true,
      pose: makePose(0, 0, 2.0, 0, BASE_EPOCH_MS),
      nowMs: BASE_EPOCH_MS,
      poseObservationRefMs: BASE_EPOCH_MS,
      poseReceiptMs: BASE_EPOCH_MS,
      localPosReceiptMs: BASE_EPOCH_MS,
    });
    expect(moving.distanceM).toBeCloseTo(55.59754, 4);
    expect(moving.distanceText).toBe("55.6 m");
    expect(moving.etaSec).toBeCloseTo(27.79877, 4);
    expect(moving.etaText).toBe("28s");
    expect(moving.nonClosingWarning).toBeNull();

    // Stationary (< 0.05 m/s) with fresh pose and distance > 0 displays finite Distance and "—" ETA (distinct from "unknown").
    const stationaryReady = evaluateMissionProgress({
      vehicleKey: "v4-127-0-0-1-p14562-s2",
      mission: makeMission({ state: "not-started", seq: 0, total: 2 }),
      committedWaypoints: plan,
      committedProgressAttributed: true,
      vehicleFresh: true,
      pose: makePose(0, 0, 0.03, 0.03, BASE_EPOCH_MS), // hypot = 0.0424 < 0.05 m/s
      nowMs: BASE_EPOCH_MS,
    });
    expect(stationaryReady.distanceText).toBe("55.6 m");
    expect(stationaryReady.etaSec).toBeNull();
    expect(stationaryReady.etaText).toBe("—");
    expect(stationaryReady.nextTracker).toBeNull();

    // Exact 0 m distance displays "0.0 m" and "0s" even while stationary.
    const atTarget = evaluateMissionProgress({
      vehicleKey: "v4-127-0-0-1-p14562-s2",
      mission: makeMission({ state: "paused", seq: 0, total: 2 }),
      committedWaypoints: plan,
      committedProgressAttributed: true,
      vehicleFresh: true,
      pose: makePose(0.0005, 0, 0, 0, BASE_EPOCH_MS),
      nowMs: BASE_EPOCH_MS,
    });
    expect(atTarget.distanceText).toBe("0.0 m");
    expect(atTarget.etaSec).toBe(0);
    expect(atTarget.etaText).toBe("0s");

    // Formatting boundaries (rounding crossovers never produce "100.0 m", "1000 m", or "0m 60s").
    expect(formatMissionDistanceMeters(99.94)).toBe("99.9 m");
    expect(formatMissionDistanceMeters(99.96)).toBe("100 m");
    expect(formatMissionDistanceMeters(999.4)).toBe("999 m");
    expect(formatMissionDistanceMeters(999.6)).toBe("1.00 km");
    expect(formatMissionEtaSeconds(0.4)).toBe("<1s");
    expect(formatMissionEtaSeconds(59.4)).toBe("59s");
    expect(formatMissionEtaSeconds(59.6)).toBe("1m 0s");
    expect(formatMissionEtaSeconds(3_599.6)).toBe("1h 0m");
    expect(formatMissionEtaSeconds(86_400)).toBe("24h 0m");
    expect(formatMissionEtaSeconds(86_401)).toBe(">24h");
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("reproduces the 0.3 m/s SurfaceBoat drift-away walkthrough, enforces the 0.5 m deadband and 10 s boundary, and resets on replacement plans sharing WP 1", () => {
    // Walkthrough: 6-waypoint plan, boat starts 20.0 m from WP 1 (seq = 0) and drifts away at 0.3 m/s.
    // Along prime meridian: 1 m = (180 / (pi * 6,371,008.8)) deg.
    const degPerMeter = 180 / (Math.PI * SPHERE_RADIUS_M);
    const wp1LatE7 = Math.round(20 * degPerMeter * 1e7);
    const planA: readonly MissionWaypoint[] = [
      makeWaypoint(0, wp1LatE7, 0),
      makeWaypoint(1, wp1LatE7 + 1_000, 1_000),
      makeWaypoint(2, wp1LatE7 + 2_000, 1_000),
      makeWaypoint(3, wp1LatE7 + 2_000, 2_000),
      makeWaypoint(4, wp1LatE7 + 1_000, 2_000),
      makeWaypoint(5, wp1LatE7, 2_000),
    ];
    const vkey = "v4-127-0-0-1-p14563-s3";
    const activeWp1 = makeMission({ state: "active", seq: 0, total: 6 });

    // t = 0 s: 20.0 m from WP 1, drifting South (away) at -0.3 m/s.
    let step = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planA,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(0, 0, -0.3, 0, BASE_EPOCH_MS),
        nowMs: BASE_EPOCH_MS,
      },
      null,
    );
    expect(step.distanceText).toBe("20.0 m");
    expect(step.etaText).toBe("1m 7s"); // 20.0 / 0.3 = 66.67 s -> 1m 7s
    expect(step.nonClosingWarning).toBeNull();

    // t = 5 s: < 0.5 m inward GPS jitter (19.55 m, only 0.45 m closer) MUST NOT reset lastClosingAtMs!
    step = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planA,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(0.45 * degPerMeter, 0, 0, 0.3, BASE_EPOCH_MS + 5_000),
        nowMs: BASE_EPOCH_MS + 5_000,
      },
      step.nextTracker,
    );
    expect(step.nonClosingWarning).toBeNull();

    // t = 9,999 ms (drifted out to 23.0 m): 1 ms short of 10 s threshold -> still no warning.
    step = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planA,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(-3.0 * degPerMeter, 0, -0.3, 0, BASE_EPOCH_MS + 9_999),
        nowMs: BASE_EPOCH_MS + 9_999,
      },
      step.nextTracker,
    );
    expect(step.distanceText).toBe("23.0 m");
    expect(step.nonClosingWarning).toBeNull();

    // t = 10,000 ms (exact 10 s boundary at 23.0 m): warning fires naming WP 1 and 10s!
    step = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planA,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(-3.0 * degPerMeter, 0, -0.3, 0, BASE_EPOCH_MS + 10_000),
        nowMs: BASE_EPOCH_MS + 10_000,
      },
      step.nextTracker,
    );
    expect(step.nonClosingWarning).not.toBeNull();
    expect(step.nonClosingWarning?.waypointNumber).toBe(1);
    expect(step.nonClosingWarning?.elapsedSec).toBe(10);
    expect(step.nonClosingWarning?.message).toContain(
      "Not closing on WP 1 for 10s",
    );

    // t = 30,000 ms (drifted out to 29.0 m at 0.3 m/s): warning updates to 30s and 29.0 m!
    step = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planA,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(-9.0 * degPerMeter, 0, -0.3, 0, BASE_EPOCH_MS + 30_000),
        nowMs: BASE_EPOCH_MS + 30_000,
      },
      step.nextTracker,
    );
    expect(step.distanceText).toBe("29.0 m");
    expect(step.etaText).toBe("1m 37s"); // 29.0 / 0.3 = 96.67 s -> 1m 37s
    expect(step.nonClosingWarning?.elapsedSec).toBe(30);

    // Replacement 6-point plan sharing exact count = 6, seq = 0, and identical WP 1 coordinates,
    // differing ONLY at WP 2: committedWaypoints array identity change MUST start a fresh baseline
    // (no inherited 30s warning from planA!).
    const planB: readonly MissionWaypoint[] = [
      makeWaypoint(0, wp1LatE7, 0), // identical WP 1!
      makeWaypoint(1, wp1LatE7 + 9_500, 4_200), // changed WP 2!
      planA[2]!,
      planA[3]!,
      planA[4]!,
      planA[5]!,
    ];
    const onReplacedPlan = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planB,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(-9.0 * degPerMeter, 0, -0.3, 0, BASE_EPOCH_MS + 31_000),
        nowMs: BASE_EPOCH_MS + 31_000,
      },
      step.nextTracker,
    );
    expect(onReplacedPlan.nonClosingWarning).toBeNull();
    expect(onReplacedPlan.nextTracker?.committedWaypoints).toBe(planB);
    expect(onReplacedPlan.nextTracker?.lastClosingAtMs).toBe(
      BASE_EPOCH_MS + 31_000,
    );

    // Conversely, closing by >= 0.5 m (from 29.0 m to 28.45 m) resets baseline and clears any warning.
    const drifted9s = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planB,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(-9.0 * degPerMeter, 0, -0.3, 0, BASE_EPOCH_MS + 41_500),
        nowMs: BASE_EPOCH_MS + 41_500,
      },
      onReplacedPlan.nextTracker,
    );
    expect(drifted9s.nonClosingWarning?.elapsedSec).toBe(10);

    const closedHalfMeter = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeWp1,
        committedWaypoints: planB,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(-8.45 * degPerMeter, 0, 1.5, 0, BASE_EPOCH_MS + 42_000),
        nowMs: BASE_EPOCH_MS + 42_000,
      },
      drifted9s.nextTracker,
    );
    expect(closedHalfMeter.nonClosingWarning).toBeNull();
    expect(closedHalfMeter.nextTracker?.lastClosingAtMs).toBe(
      BASE_EPOCH_MS + 42_000,
    );
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("reports unknown on stale or unattributed inputs, preserves active leg baselines across transient stale samples, and validates inclusive degE7 limits", () => {
    const degPerMeter = 180 / (Math.PI * SPHERE_RADIUS_M);
    const wp1LatE7 = Math.round(25 * degPerMeter * 1e7);
    const plan = [makeWaypoint(0, wp1LatE7, 0)] as const;
    const vkey = "v4-127-0-0-1-p14562-s2";
    const activeMission = makeMission({ state: "active", seq: 0, total: 1 });

    // 1. No plan and no mission -> "—"; Complete or No Plan -> "—".
    expect(
      evaluateMissionProgress({
        vehicleKey: vkey,
        mission: makeMission({ hasMission: false, state: "unknown", total: 0 }),
        committedWaypoints: null,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(0, 0, 1, 0, BASE_EPOCH_MS),
        nowMs: BASE_EPOCH_MS,
      }),
    ).toMatchObject({ distanceText: "—", etaText: "—" });
    expect(
      evaluateMissionProgress({
        vehicleKey: vkey,
        mission: makeMission({ state: "complete", seq: 0, total: 1 }),
        committedWaypoints: plan,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(0, 0, 0, 0, BASE_EPOCH_MS),
        nowMs: BASE_EPOCH_MS,
      }),
    ).toMatchObject({ distanceText: "—", etaText: "—", nextTracker: null });

    // 2. Newly uploaded plan awaiting fresh #42 attribution (!committedProgressAttributed) even if stale SKG says "complete": MUST report "unknown", never "—"!
    expect(
      evaluateMissionProgress({
        vehicleKey: vkey,
        mission: makeMission({ state: "complete", seq: 0, total: 1 }),
        committedWaypoints: plan,
        committedProgressAttributed: false,
        vehicleFresh: true,
        pose: makePose(0, 0, 1, 0, BASE_EPOCH_MS),
        nowMs: BASE_EPOCH_MS,
      }),
    ).toMatchObject({ distanceText: "unknown", etaText: "unknown" });

    // 3. Initial fresh sample on Active leg at t = 0:
    const t0 = evaluateMissionProgress({
      vehicleKey: vkey,
      mission: activeMission,
      committedWaypoints: plan,
      committedProgressAttributed: true,
      vehicleFresh: true,
      pose: makePose(0, 0, 0, 0.2, BASE_EPOCH_MS),
      nowMs: BASE_EPOCH_MS,
      poseObservationRefMs: BASE_EPOCH_MS,
      poseReceiptMs: BASE_EPOCH_MS,
      localPosReceiptMs: BASE_EPOCH_MS,
    });
    expect(t0.distanceText).toBe("25.0 m");
    expect(t0.nextTracker?.lastClosingAtMs).toBe(BASE_EPOCH_MS);

    // 4. Transient stale gap at t = 6 s (!vehicleFresh or pose.stale): reports "unknown", suppresses warning, and RETAINS t0 baseline!
    const t6Stale = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeMission,
        committedWaypoints: plan,
        committedProgressAttributed: true,
        vehicleFresh: false,
        pose: makePose(0, 0, 0, 0.2, BASE_EPOCH_MS + 6_000, { stale: true }),
        nowMs: BASE_EPOCH_MS + 6_000,
      },
      t0.nextTracker,
    );
    expect(t6Stale.distanceText).toBe("unknown");
    expect(t6Stale.etaText).toBe("unknown");
    expect(t6Stale.nonClosingWarning).toBeNull();
    expect(t6Stale.nextTracker).toBe(t0.nextTracker);

    // 5. Telemetry recovers at t = 11 s still at 25.0 m -> warns immediately at 11s because t0 baseline survived the transient dropout!
    const t11Recovered = evaluateMissionProgress(
      {
        vehicleKey: vkey,
        mission: activeMission,
        committedWaypoints: plan,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(0, 0, 0, 0.2, BASE_EPOCH_MS + 11_000),
        nowMs: BASE_EPOCH_MS + 11_000,
      },
      t6Stale.nextTracker,
    );
    expect(t11Recovered.distanceText).toBe("25.0 m");
    expect(t11Recovered.nonClosingWarning?.elapsedSec).toBe(11);

    // 6. Sub-stream #32 velocity stale while #33 global position stays fresh: Distance is live, ETA is "unknown"!
    const velStaleOnly = evaluateMissionProgress({
      vehicleKey: vkey,
      mission: activeMission,
      committedWaypoints: plan,
      committedProgressAttributed: true,
      vehicleFresh: true,
      pose: makePose(0, 0, 2.0, 0, BASE_EPOCH_MS + 12_000, {
        localPosObservedAtMs: BASE_EPOCH_MS + 10_500, // 1,500 ms behind #33 > 1,000 ms WS1 threshold
        globalPosObservedAtMs: BASE_EPOCH_MS + 12_000,
      }),
      nowMs: BASE_EPOCH_MS + 12_000,
      poseObservationRefMs: BASE_EPOCH_MS + 12_000,
      poseReceiptMs: BASE_EPOCH_MS + 12_000,
    });
    expect(velStaleOnly.distanceText).toBe("25.0 m");
    expect(velStaleOnly.etaText).toBe("unknown");

    // 7. Sub-stream #33 global position stale while #32 keeps streaming: BOTH Distance and ETA are "unknown"!
    const globalStale = evaluateMissionProgress({
      vehicleKey: vkey,
      mission: activeMission,
      committedWaypoints: plan,
      committedProgressAttributed: true,
      vehicleFresh: true,
      pose: makePose(0, 0, 2.0, 0, BASE_EPOCH_MS + 12_000, {
        localPosObservedAtMs: BASE_EPOCH_MS + 12_000,
        globalPosObservedAtMs: BASE_EPOCH_MS + 10_500,
      }),
      nowMs: BASE_EPOCH_MS + 12_000,
      poseObservationRefMs: BASE_EPOCH_MS + 12_000,
      poseReceiptMs: BASE_EPOCH_MS + 12_000,
    });
    expect(globalStale.distanceText).toBe("unknown");
    expect(globalStale.etaText).toBe("unknown");

    // 8. Inclusive geographic degE7 bounds (+/-900_000_000, +/-1_800_000_000) accepted; +/-1 outside rejected as "unknown".
    for (const [latE7, lonE7, shouldPass] of [
      [MIN_MISSION_LAT_E7, MIN_MISSION_LON_E7, true],
      [MAX_MISSION_LAT_E7, MAX_MISSION_LON_E7, true],
      [MIN_MISSION_LAT_E7 - 1, 0, false],
      [MAX_MISSION_LAT_E7 + 1, 0, false],
      [0, MIN_MISSION_LON_E7 - 1, false],
      [0, MAX_MISSION_LON_E7 + 1, false],
    ] as const) {
      const boundPlan = [makeWaypoint(0, latE7, lonE7)] as const;
      const res = evaluateMissionProgress({
        vehicleKey: vkey,
        mission: makeMission({ state: "not-started", seq: 0, total: 1 }),
        committedWaypoints: boundPlan,
        committedProgressAttributed: true,
        vehicleFresh: true,
        pose: makePose(0, 0, 1, 0, BASE_EPOCH_MS),
        nowMs: BASE_EPOCH_MS,
      });
      if (shouldPass) {
        expect(res.distanceText).not.toBe("unknown");
        expect(res.distanceText).not.toBe("—");
      } else {
        expect(res.distanceText).toBe("unknown");
        expect(res.etaText).toBe("unknown");
      }
    }
  });

  // spec: cop-ui / Convex boustrophedon survey generation, 2D SITL mission planning drawer, and live progress overlay
  it("matches the independent reference model across 150 deterministic generated multi-step trajectory histories", () => {
    // Seeded xorshift32 PRNG for reproducible property/history generation.
    let seed = 0x184c0ffee;
    const nextUint32 = (): number => {
      seed ^= seed << 13;
      seed ^= seed >>> 17;
      seed ^= seed << 5;
      return seed >>> 0;
    };
    const nextFloat = (): number => nextUint32() / 0x1_0000_0000;
    const pick = <T>(items: readonly T[]): T =>
      items[nextUint32() % items.length]!;

    const degPerMeter = 180 / (Math.PI * SPHERE_RADIUS_M);

    let sawClosingReset = 0;
    let sawJitterHold = 0;
    let sawWarningFire = 0;
    let sawStaleGapPreserved = 0;
    let sawSameWp1ReplacementReset = 0;
    let sawPausedOrCompleteClear = 0;
    let sawStationaryDashEta = 0;
    let sawLocalVelOnlyUnknownEta = 0;

    for (let run = 0; run < 150; run += 1) {
      let plan: readonly MissionWaypoint[] = [
        makeWaypoint(0, Math.round(40 * degPerMeter * 1e7), 0),
        makeWaypoint(
          1,
          Math.round(80 * degPerMeter * 1e7),
          Math.round(30 * degPerMeter * 1e7),
        ),
        makeWaypoint(
          2,
          Math.round(20 * degPerMeter * 1e7),
          Math.round(60 * degPerMeter * 1e7),
        ),
      ];
      let seq = 0;
      let state: VehicleMissionState["state"] = "active";
      let attributed = true;
      let hasCommitted = true;
      let vehNorthM = 0;
      let nowMs = BASE_EPOCH_MS + run * 100_000;

      let prodTracker: MissionClosingTrackerState | null = null;
      let refTracker: ReferenceLegState | null = null;

      for (let stepIdx = 0; stepIdx < 32; stepIdx += 1) {
        nowMs += 1_000 + Math.floor(nextFloat() * 3_500);
        const kind = nextUint32() % 10;

        let vehicleFresh = true;
        let poseStale = false;
        let localObsMs: number | null = nowMs;
        let globalObsMs: number | null = nowMs;
        let velN = 1.2;
        let velE = 0.0;

        if (kind === 0) {
          // Close significantly (>= 0.6 m .. 4.0 m) toward active waypoint.
          const targetLatM = plan[seq]!.lat_e7 / 1e7 / degPerMeter;
          const dir = targetLatM >= vehNorthM ? 1 : -1;
          vehNorthM += dir * (0.7 + nextFloat() * 3.0);
          velN = dir * 1.5;
        } else if (kind === 1 || kind === 2 || kind === 3) {
          // Drift away at 0.3 m/s.
          const targetLatM = plan[seq]!.lat_e7 / 1e7 / degPerMeter;
          const dir = targetLatM >= vehNorthM ? -1 : 1;
          vehNorthM += dir * (0.3 + nextFloat() * 1.2);
          velN = dir * 0.3;
        } else if (kind === 4) {
          // Small GPS jitter (< 0.4 m) that must not reset closing baseline.
          const targetLatM = plan[seq]!.lat_e7 / 1e7 / degPerMeter;
          const dir = targetLatM >= vehNorthM ? 1 : -1;
          vehNorthM += dir * (0.05 + nextFloat() * 0.3);
          velN = 0.08;
        } else if (kind === 5) {
          // Stationary (< 0.05 m/s).
          velN = 0.01;
          velE = 0.01;
        } else if (kind === 6) {
          // Transient stale telemetry sample on same active leg.
          vehicleFresh = nextFloat() < 0.5;
          poseStale = !vehicleFresh ? false : true;
        } else if (kind === 7) {
          // #32 velocity stale while #33 global position stays fresh.
          localObsMs = nowMs - 1_500;
        } else if (kind === 8) {
          // Replace plan with identical count, seq, and WP 0/1/2 target coords except later WP!
          const changedIdx = (seq + 1) % plan.length;
          plan = plan.map((wp, idx) =>
            idx === changedIdx
              ? makeWaypoint(idx, wp.lat_e7 + 2_500, wp.lon_e7 - 1_500)
              : wp,
          );
          state = "active";
          attributed = true;
          hasCommitted = true;
        } else {
          // Transition state or sequence.
          const choice = pick([
            "advance-seq",
            "paused",
            "not-started",
            "complete",
            "no-mission",
            "unattributed",
            "resume-active",
          ] as const);
          if (choice === "advance-seq") {
            seq = (seq + 1) % plan.length;
            state = "active";
            attributed = true;
            hasCommitted = true;
          } else if (choice === "unattributed") {
            attributed = false;
            hasCommitted = true;
          } else if (choice === "resume-active") {
            state = "active";
            attributed = true;
            hasCommitted = true;
          } else {
            state = choice;
            attributed = true;
            hasCommitted = choice !== "no-mission" || nextFloat() < 0.5;
          }
        }

        const input: EvaluateMissionProgressInput = {
          vehicleKey: "v4-127-0-0-1-p14563-s3",
          mission: makeMission({
            hasMission: true,
            state,
            seq,
            total: plan.length,
          }),
          committedWaypoints: hasCommitted ? plan : null,
          committedProgressAttributed: attributed,
          vehicleFresh,
          pose: makePose(vehNorthM * degPerMeter, 0, velN, velE, nowMs, {
            stale: poseStale,
            localPosObservedAtMs: localObsMs,
            globalPosObservedAtMs: globalObsMs,
          }),
          nowMs,
          poseObservationRefMs: nowMs,
          poseReceiptMs: nowMs,
        };

        const prevProd: MissionClosingTrackerState | null = prodTracker;
        const prodOut: MissionProgressEvaluation = evaluateMissionProgress(
          input,
          prodTracker,
        );
        const refOut = stepReferenceModel(input, refTracker);

        expect(prodOut.distanceText).toBe(refOut.distanceText);
        expect(prodOut.etaText).toBe(refOut.etaText);
        expect(prodOut.nonClosingWarning !== null).toBe(refOut.warningActive);
        if (refOut.warningActive) {
          expect(prodOut.nonClosingWarning?.waypointNumber).toBe(
            refOut.warningWp,
          );
          expect(prodOut.nonClosingWarning?.elapsedSec).toBe(
            refOut.warningElapsedSec,
          );
          sawWarningFire += 1;
        }

        if (
          prevProd !== null &&
          prodOut.nextTracker !== null &&
          prevProd.committedWaypoints ===
            prodOut.nextTracker.committedWaypoints &&
          prevProd.seq === prodOut.nextTracker.seq &&
          prodOut.distanceM !== null &&
          prodOut.nextTracker.lastClosingAtMs === nowMs
        ) {
          sawClosingReset += 1;
        }
        if (
          kind === 4 &&
          prevProd !== null &&
          prodOut.nextTracker === prevProd &&
          prodOut.distanceM !== null
        ) {
          sawJitterHold += 1;
        }
        if (
          kind === 6 &&
          prevProd !== null &&
          state === "active" &&
          attributed &&
          hasCommitted &&
          prodOut.nextTracker === prevProd &&
          prodOut.nonClosingWarning === null
        ) {
          sawStaleGapPreserved += 1;
        }
        if (
          kind === 8 &&
          prevProd !== null &&
          prodOut.nextTracker !== null &&
          prodOut.nextTracker.committedWaypoints !==
            prevProd.committedWaypoints &&
          prodOut.nextTracker.lastClosingAtMs === nowMs &&
          prodOut.nonClosingWarning === null
        ) {
          sawSameWp1ReplacementReset += 1;
        }
        if (
          prevProd !== null &&
          (state === "paused" || state === "complete") &&
          prodOut.nextTracker === null &&
          prodOut.nonClosingWarning === null
        ) {
          sawPausedOrCompleteClear += 1;
        }
        if (
          prodOut.distanceText !== "—" &&
          prodOut.distanceText !== "unknown" &&
          prodOut.etaText === "—"
        ) {
          sawStationaryDashEta += 1;
        }
        if (
          prodOut.distanceText !== "—" &&
          prodOut.distanceText !== "unknown" &&
          prodOut.etaText === "unknown"
        ) {
          sawLocalVelOnlyUnknownEta += 1;
        }

        prodTracker = prodOut.nextTracker;
        refTracker = refOut.nextState;
      }
    }

    // Prove boundary reach and assertion activation across every distinct transition family.
    expect(sawClosingReset).toBeGreaterThan(20);
    expect(sawJitterHold).toBeGreaterThan(20);
    expect(sawWarningFire).toBeGreaterThan(20);
    expect(sawStaleGapPreserved).toBeGreaterThan(15);
    expect(sawSameWp1ReplacementReset).toBeGreaterThan(15);
    expect(sawPausedOrCompleteClear).toBeGreaterThan(15);
    expect(sawStationaryDashEta).toBeGreaterThan(15);
    expect(sawLocalVelOnlyUnknownEta).toBeGreaterThan(15);
  });
});
