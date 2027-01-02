// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { untrack } from "svelte";
import { SvelteDate, SvelteMap, SvelteSet } from "svelte/reactivity";
import type {
  DisarmGuardState,
  FleetFreshnessContext,
  VehicleCollisionIndex,
} from "../hud/view-model";
import {
  buildStoreVehicleCollisionIndex,
  getTelemetryVehicleKeysForSysId,
  resolveStoreVehiclePose,
} from "../hud/store-bindings";
import {
  HARDWARE_ARM_SWITCH_REASON,
  buildVehicleCollisionIndex,
  deriveControlButtonEnablement,
  evaluateVehicleFreshness,
  formatAuthorityBadge,
  formatVehicleTargetTag,
  resolveDisarmGuardState,
  resolveVehicleEndpoint,
} from "../hud/view-model";
import type { MissionWaypoint } from "../mission/survey";
import {
  type CopEntityState,
  type SkgStore,
  type SkgTriple,
  type VehicleEntityState,
  parseValidatedRfc3339InstantNs,
} from "../stores/skg.svelte";
import type {
  TelemetryStore,
  TransitionEvent,
} from "../stores/telemetry.svelte";
import {
  type CompanionMode,
  type ControlAuthority,
  type LinkTier,
  MAX_MISSION_WAYPOINTS,
  MAX_TRACKED_VEHICLE_KEYS,
  formatVehicleKey,
  isEndpointVehicleKey,
  isFiniteNumber,
  isRecord,
  isValidVehicleSysId,
  parseEndpointVehicleKey,
  parseSixPartEntityId,
  parseVehicleEntityId,
  parseVehicleKey,
  resolveVehicleKey,
  telemetryLookupKey,
  telemetryLookupKeyFromParts,
} from "../uxs";

export const CONTROL_COMMAND_PATH = "/control/command";
export const CONTROL_TELEOP_PATH = "/control/teleop";
export const CONTROL_STATUS_PATH = "/control/status";
export const CONTROL_MISSION_UPLOAD_PATH = "/control/mission/upload";
export const CONTROL_MISSION_DOWNLOAD_PATH = "/control/mission/download";
export const CONTROL_MISSION_CLEAR_PATH = "/control/mission/clear";
export const MISSION_WIRE_COORDINATE_FRAMES = [
  "global-relative-alt-int",
  "global-int",
] as const;
export type MissionWireCoordinateFrame =
  (typeof MISSION_WIRE_COORDINATE_FRAMES)[number];
export const MIN_MISSION_LAT_E7 = -900_000_000;
export const MAX_MISSION_LAT_E7 = 900_000_000;
export const MIN_MISSION_LON_E7 = -1_800_000_000;
export const MAX_MISSION_LON_E7 = 1_800_000_000;
export const MIN_MISSION_ACCEPT_RADIUS_M = 0.5;
export const MAX_MISSION_ACCEPT_RADIUS_M = 50.0;
export const DEFAULT_SIGNING_HOLDOFF_MS = 5000;
const SIGNING_COUNTDOWN_TICK_MS = 100;
const SIGNING_STATUS_RETRY_MS = 250;

export const DEFAULT_TELEOP_INTERVAL_MS = 50; // 20 Hz within [10..30 Hz] contract
export const DEFAULT_TELEOP_LEASE_TTL_MS = 240; // Conservative match for server 240 ms #84 lease TTL
export const DEFAULT_MAX_LINEAR_MPS = 4.0;
export const DEFAULT_MAX_VERTICAL_MPS = 2.0;
export const DEFAULT_MAX_YAW_RAD_S = 1.2;

export const COMMIT_UNKNOWN_BANNER_TEXT =
  "Command acceptance unknown. Vehicle state is shown separately.";

export const DISCRETE_COMMAND_PHASES = [
  "pending",
  "confirmed",
  "rejected",
  "commit_unknown",
  "preempted",
] as const;
export type DiscreteCommandPhase = (typeof DISCRETE_COMMAND_PHASES)[number];

export const DISCRETE_COMMAND_ACTIONS = [
  "arm",
  "disarm",
  "hold-position",
  "mode-teleop",
  "mode-autonomous",
  "mission-start",
  "mission-pause",
  "mission-continue",
  "sitl-companion-blackout",
  "sitl-crsf-override",
  "sitl-cross-current",
] as const;
export type DiscreteCommandAction = (typeof DISCRETE_COMMAND_ACTIONS)[number];

export const TELEOP_FRAMES = ["local-ned", "body-ned"] as const;
export type TeleopFrame = (typeof TELEOP_FRAMES)[number];

export interface TeleopAxes {
  readonly vx: number;
  readonly vy: number;
  readonly vz: number;
  readonly yawRate: number;
}

export const ZERO_TELEOP_AXES: TeleopAxes = Object.freeze({
  vx: 0,
  vy: 0,
  vz: 0,
  yawRate: 0,
});

export interface ControlCommandRequest {
  readonly sysid: number;
  readonly vehicle_id?: string;
  readonly action: DiscreteCommandAction;
  readonly param1?: number;
  readonly param2?: number;
  readonly param3?: number;
}

export interface ControlCommandWireResult {
  readonly command_id: string;
  readonly sysid: number;
  readonly vehicle_id?: string;
  readonly cmd_id: number;
  readonly action: string;
  readonly phase: DiscreteCommandPhase;
  readonly ack_result?: number;
  readonly detail: string;
  readonly issued_ms: number;
}

export interface ControlTeleopRequest {
  readonly sysid: number;
  readonly vehicle_id?: string;
  readonly session?: string;
  readonly seq?: number;
  readonly frame: TeleopFrame;
  readonly vx: number;
  readonly vy: number;
  readonly vz: number;
  readonly yaw_rate: number;
  readonly engage?: boolean;
  readonly stop?: boolean;
  readonly observed_ms?: number;
  readonly observation_rev?: number;
  readonly authority_incarnation?: string;
  readonly authority_epoch?: number;
}

export interface ControlTeleopWireResult {
  readonly sysid: number;
  readonly vehicle_id?: string;
  readonly lease_active: boolean;
  readonly expires_ms?: number;
}

export interface ControlVehicleStatusWire {
  readonly vehicle_id?: string;
  readonly entity_id?: string;
  readonly endpoint?: string;
  readonly sysid: number;
  readonly signing_active: boolean;
  readonly clock_sync_locked: boolean;
  readonly link_lost: boolean;
  readonly holdoff_remaining_ms: number;
}

export interface ControlStatusWireResult {
  readonly signing_active: boolean;
  readonly holdoff_ms: number;
  readonly server_now_ms: number;
  readonly vehicles: readonly ControlVehicleStatusWire[];
}

export type SigningMotionGateReason =
  "status_pending" | "warmup_holdoff" | "clock_sync_unlocked";

export interface ControlErrorDetail {
  readonly code: string;
  readonly message: string;
  readonly status: number;
}

export type ControlResponse<T> =
  | { readonly ok: true; readonly result: T }
  | { readonly ok: false; readonly error: ControlErrorDetail };

export interface MissionWireWaypoint extends Omit<MissionWaypoint, "frame"> {
  readonly frame: MissionWireCoordinateFrame;
}

export interface ControlMissionUploadRequest {
  readonly sysid?: number;
  readonly vehicle_id?: string;
  readonly items: readonly MissionWaypoint[];
}

export interface ControlMissionUploadWireResult {
  readonly vehicle_id?: string;
  readonly entity_id?: string;
  readonly endpoint?: string;
  readonly sysid: number;
  readonly count: number;
  readonly commit_after: string;
}

export interface ControlMissionDownloadRequest {
  readonly sysid?: number;
  readonly vehicle_id?: string;
}

export interface ControlMissionDownloadWireResult {
  readonly vehicle_id?: string;
  readonly entity_id?: string;
  readonly endpoint?: string;
  readonly sysid: number;
  readonly count: number;
  readonly items: readonly MissionWireWaypoint[];
}

export interface ControlMissionClearRequest {
  readonly sysid?: number;
  readonly vehicle_id?: string;
}

export interface ControlMissionClearWireResult {
  readonly vehicle_id?: string;
  readonly entity_id?: string;
  readonly endpoint?: string;
  readonly sysid: number;
}

export interface ControlClient {
  submitCommand(
    req: ControlCommandRequest,
  ): Promise<ControlResponse<ControlCommandWireResult>>;
  submitTeleop(
    req: ControlTeleopRequest,
    options?: { readonly signal?: AbortSignal },
  ): Promise<ControlResponse<ControlTeleopWireResult>>;
  getStatus?(
    sysid?: number,
    vehicleId?: string,
  ): Promise<ControlResponse<ControlStatusWireResult>>;
  uploadMission?(
    req: ControlMissionUploadRequest,
  ): Promise<ControlResponse<ControlMissionUploadWireResult>>;
  downloadMission?(
    req: ControlMissionDownloadRequest,
  ): Promise<ControlResponse<ControlMissionDownloadWireResult>>;
  clearMission?(
    req: ControlMissionClearRequest,
  ): Promise<ControlResponse<ControlMissionClearWireResult>>;
}

export interface CreateControlClientOptions {
  readonly baseUrl?: string;
  readonly fetchImpl?: typeof fetch;
}

export interface VehicleCommandRecord {
  readonly id: string;
  readonly sysid: number;
  readonly target?: string;
  readonly peer?: string;
  readonly vehicleKey?: string;
  readonly cmdId: number;
  readonly action: string;
  readonly phase: DiscreteCommandPhase;
  readonly ackResult: number;
  readonly detail: string;
  readonly issuedMs: number;
  readonly updatedMs: number;
  readonly kvRevision: number;
}

export interface LiveActuationSafety {
  readonly sysid: number;
  readonly armed: boolean;
  readonly hasAttitude: boolean;
  readonly clockSyncLocked: boolean;
  readonly authority: ControlAuthority;
  readonly companionMode: CompanionMode;
  readonly linkTier: LinkTier;
  readonly linkLost: boolean;
  readonly fresh: boolean;
  readonly ageMs: number | null;
  readonly statusLabel: string;
  readonly stateObservedMs: number | null;
  readonly observationRev?: number;
  readonly authorityIncarnation?: string;
  readonly authorityEpoch?: number;
  readonly isSupervisoryOnly: boolean;
  readonly isSitlLocal: boolean;
  readonly isHardwarePreempted: boolean;
  readonly canEngageTeleop: boolean;
  readonly canIssueStandardCommand: boolean;
  readonly canEmergencyDisarm: boolean;
  readonly disarmGuard: DisarmGuardState;
}

export interface PreemptionLatch {
  readonly sysid: number;
  readonly vehicleKey?: string;
  readonly source: ControlAuthority | "link-lost";
  readonly message: string;
  readonly latchedAtMs: number;
}

export interface PadKeyEventLike {
  readonly key: string;
  readonly code?: string;
  readonly repeat?: boolean;
  readonly ctrlKey?: boolean;
  readonly metaKey?: boolean;
  readonly altKey?: boolean;
  preventDefault?(): void;
  stopPropagation?(): void;
}

export interface CreateActuationControllerOptions {
  readonly telemetryStore: TelemetryStore;
  readonly skgStore: SkgStore;
  readonly client?: ControlClient;
  readonly teleopIntervalMs?: number;
  readonly leaseTtlMs?: number;
  readonly maxLinearMps?: number;
  readonly maxVerticalMps?: number;
  readonly maxYawRadS?: number;
  readonly now?: () => number;
  readonly perfNow?: () => number;
  readonly setIntervalFn?: (
    cb: () => void,
    ms: number,
  ) => ReturnType<typeof setInterval>;
  readonly clearIntervalFn?: (handle: ReturnType<typeof setInterval>) => void;
}

export interface DisengageTeleopOptions {
  readonly sendZero?: boolean;
  readonly vehicleKey?: string;
  readonly sysid?: number;
  readonly session?: string | null;
}

export interface ActuationController {
  readonly activeSysId: number | null;
  readonly activeVehicleKey: string | null;
  readonly engaged: boolean;
  readonly hasTeleopSession: boolean;
  readonly engagedSysId: number | null;
  readonly engagedVehicleKey: string | null;
  readonly engagedSession: string | null;
  readonly leaseRenewalPending: boolean;
  readonly hasAttitude: boolean;
  readonly signingActive: boolean;
  readonly signingStatusPending: boolean;
  readonly signingHoldoffRemainingMs: number;
  readonly signingMotionGateReason: SigningMotionGateReason | null;
  readonly frame: TeleopFrame;
  readonly axes: TeleopAxes;
  readonly padNormX: number;
  readonly padNormY: number;
  readonly pointerDragging: boolean;
  readonly submittingAction: DiscreteCommandAction | null;
  readonly lastError: string | null;
  readonly lastPreemptLatencyMs: number | null;
  readonly teleopPacketsSent: number;
  readonly commandRequestsSent: number;
  readonly trackedPreemptionCount?: number;
  readonly trackedStatusScopeCount?: number;
  readonly trackedOptimisticCount?: number;
  readonly latestCommand: VehicleCommandRecord | null;
  readonly preemptionLatch: PreemptionLatch | null;
  getSubmittingAction?(vkey?: string | null): DiscreteCommandAction | null;
  hasSubmittingAction?(
    vkey: string,
    actions?: readonly DiscreteCommandAction[],
  ): boolean;
  setFrame(nextFrame: TeleopFrame): void;
  reconcileVehicle(
    vehicle: VehicleEntityState | null,
    freshnessContext?: FleetFreshnessContext,
  ): LiveActuationSafety | null;
  engageTeleop(
    vehicle: VehicleEntityState | null,
    freshnessContext?: FleetFreshnessContext,
  ): Promise<boolean>;
  disengageTeleop(options?: DisengageTeleopOptions): Promise<void>;
  setPadVector(normX: number, normY: number, dragging: boolean): void;
  releasePadPointer(): void;
  clearHeldMovement(): void;
  resetStickState(): void;
  handlePadKeyDown(event: PadKeyEventLike): boolean;
  handlePadKeyUp(event: PadKeyEventLike): boolean;
  handleFocusLoss(): void;
  sendDiscreteCommand(
    vehicle: VehicleEntityState | null,
    action: DiscreteCommandAction,
    params?: { param1?: number; param2?: number; param3?: number },
    freshnessContext?: FleetFreshnessContext,
  ): Promise<ControlResponse<ControlCommandWireResult>>;
  refreshSigningStatus(sysidOrVehicleKey?: number | string): Promise<void>;
  clearError(): void;
  dispose(): void;
}

export function isDiscreteCommandPhase(
  value: unknown,
): value is DiscreteCommandPhase {
  return (
    typeof value === "string" &&
    (DISCRETE_COMMAND_PHASES as readonly string[]).includes(value)
  );
}

function clampUnit(v: number): number {
  if (!Number.isFinite(v)) {
    return 0;
  }
  if (v < -1) {
    return -1;
  }
  if (v > 1) {
    return 1;
  }
  return v;
}

function roundAxis(v: number): number {
  if (!Number.isFinite(v) || Math.abs(v) < 1e-6) {
    return 0;
  }
  return Math.round(v * 1000) / 1000;
}

async function parseControlJsonResponse<T>(
  resp: Response,
): Promise<ControlResponse<T>> {
  let parsed: unknown = null;
  try {
    parsed = await resp.json();
  } catch {
    parsed = null;
  }

  if (
    resp.ok &&
    isRecord(parsed) &&
    parsed.ok === true &&
    isRecord(parsed.result)
  ) {
    return {
      ok: true,
      result: parsed.result as unknown as T,
    };
  }

  if (isRecord(parsed) && isRecord(parsed.error)) {
    const code =
      typeof parsed.error.code === "string" && parsed.error.code.length > 0
        ? parsed.error.code
        : `http_${resp.status}`;
    const message =
      typeof parsed.error.message === "string" &&
      parsed.error.message.length > 0
        ? parsed.error.message
        : `Control request failed (${resp.status})`;
    return {
      ok: false,
      error: {
        code,
        message,
        status: resp.status,
      },
    };
  }

  return {
    ok: false,
    error: {
      code: `http_${resp.status}`,
      message: `Control request failed (${resp.status})`,
      status: resp.status,
    },
  };
}

async function postControlJson<T>(
  fetchImpl: typeof fetch,
  url: string,
  payload: unknown,
  signal?: AbortSignal,
): Promise<ControlResponse<T>> {
  let resp: Response;
  try {
    resp = await fetchImpl(url, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(payload),
      ...(signal !== undefined ? { signal } : {}),
    });
  } catch (err) {
    return {
      ok: false,
      error: {
        code: "network_error",
        message:
          err instanceof Error ? err.message : "Control HTTP request failed",
        status: 0,
      },
    };
  }
  return parseControlJsonResponse<T>(resp);
}

async function getControlJson<T>(
  fetchImpl: typeof fetch,
  url: string,
): Promise<ControlResponse<T>> {
  let resp: Response;
  try {
    resp = await fetchImpl(url, {
      method: "GET",
      headers: {
        Accept: "application/json",
      },
    });
  } catch (err) {
    return {
      ok: false,
      error: {
        code: "network_error",
        message:
          err instanceof Error ? err.message : "Control status request failed",
        status: 0,
      },
    };
  }
  return parseControlJsonResponse<T>(resp);
}

function malformedMissionResponse(message: string): {
  readonly ok: false;
  readonly error: ControlErrorDetail;
} {
  return {
    ok: false,
    error: {
      code: "malformed_response",
      message,
      status: 502,
    },
  };
}

function validateMissionWireIdentity(
  raw: unknown,
  req: { readonly sysid?: number; readonly vehicle_id?: string },
):
  | {
      readonly ok: true;
      readonly sysid: number;
      readonly vehicle_id?: string;
      readonly entity_id?: string;
      readonly endpoint?: string;
    }
  | { readonly ok: false; readonly error: ControlErrorDetail } {
  if (!isRecord(raw)) {
    return malformedMissionResponse("Mission response payload is missing.");
  }
  if (!isValidVehicleSysId(raw.sysid)) {
    return malformedMissionResponse(
      "Mission response contains an invalid or missing sysid.",
    );
  }
  const sysid = raw.sysid;
  if (req.sysid !== undefined && sysid !== req.sysid) {
    return malformedMissionResponse(
      `Mission response sysid ${String(sysid)} does not match requested sysid ${String(req.sysid)}.`,
    );
  }

  let resolvedKey: string | null = null;
  let vehicleId: string | undefined;
  let entityId: string | undefined;
  let endpoint: string | undefined;

  if (raw.vehicle_id !== undefined) {
    if (typeof raw.vehicle_id !== "string" || raw.vehicle_id.length === 0) {
      return malformedMissionResponse(
        "Mission response vehicle_id must be a non-empty string.",
      );
    }
    const parsed = parseVehicleKey(raw.vehicle_id);
    if (parsed === null || parsed.sysid !== sysid) {
      return malformedMissionResponse(
        "Mission response vehicle_id is malformed or inconsistent with sysid.",
      );
    }
    resolvedKey = parsed.vehicleKey;
    vehicleId = parsed.vehicleKey;
  }

  if (raw.entity_id !== undefined) {
    if (typeof raw.entity_id !== "string" || raw.entity_id.length === 0) {
      return malformedMissionResponse(
        "Mission response entity_id must be a non-empty string.",
      );
    }
    const parsed = parseVehicleEntityId(raw.entity_id);
    if (
      parsed === null ||
      parsed.sysid !== sysid ||
      (resolvedKey !== null && parsed.vehicleKey !== resolvedKey)
    ) {
      return malformedMissionResponse(
        "Mission response entity_id is malformed or inconsistent with target identity.",
      );
    }
    resolvedKey = parsed.vehicleKey;
    entityId = raw.entity_id;
  }

  if (raw.endpoint !== undefined) {
    if (typeof raw.endpoint !== "string" || raw.endpoint.length === 0) {
      return malformedMissionResponse(
        "Mission response endpoint must be a non-empty string.",
      );
    }
    const fromEp = formatVehicleKey(raw.endpoint, sysid);
    if (fromEp === null || (resolvedKey !== null && fromEp !== resolvedKey)) {
      return malformedMissionResponse(
        "Mission response endpoint is malformed or inconsistent with target identity.",
      );
    }
    resolvedKey = fromEp;
    endpoint = raw.endpoint;
  }

  if (req.vehicle_id !== undefined) {
    const reqParsed = parseVehicleKey(req.vehicle_id);
    if (reqParsed === null) {
      return malformedMissionResponse(
        "Requested vehicle_id is not a canonical vehicle key.",
      );
    }
    if (isEndpointVehicleKey(reqParsed.vehicleKey)) {
      if (resolvedKey === null || resolvedKey !== reqParsed.vehicleKey) {
        return malformedMissionResponse(
          `Mission response target ${String(resolvedKey ?? "missing")} does not match requested vehicle_id ${reqParsed.vehicleKey}.`,
        );
      }
    } else if (resolvedKey !== null && !isEndpointVehicleKey(resolvedKey)) {
      if (resolvedKey !== reqParsed.vehicleKey) {
        return malformedMissionResponse(
          `Mission response target ${resolvedKey} does not match requested vehicle_id ${reqParsed.vehicleKey}.`,
        );
      }
    }
  }

  return {
    ok: true,
    sysid,
    ...(vehicleId !== undefined ? { vehicle_id: vehicleId } : {}),
    ...(entityId !== undefined ? { entity_id: entityId } : {}),
    ...(endpoint !== undefined ? { endpoint } : {}),
  };
}

const NON_MUTATING_MISSION_PREFLIGHT_CODES: ReadonlySet<string> = new Set([
  "invalid_json",
  "request_too_large",
  "method_not_allowed",
  "invalid_request",
  "invalid_vehicle_id",
  "invalid_sysid",
  "ambiguous_vehicle_sysid",
]);

/**
 * Returns true ONLY when a `/control/mission/{upload,clear}` failure is
 * guaranteed to have occurred before mutating the vehicle's committed mission
 * store (pre-flight HTTP decode/validation refusal, concurrent slot busy
 * `mission_transfer_in_flight`, or active-run `mission_denied`).
 *
 * Every other error — including `409 vehicle_link_lost`, `409 authority_preempted`,
 * `409 vehicle_peer_changed`, `409 signing_holdoff_active`, `409 clock_sync_unlocked`,
 * `403 supervisory_link_tier`, `403 unsigned_network_mission_unsupported`,
 * `404 vehicle_not_admitted`, truncated/unreadable `200` bodies (`http_200` /
 * `malformed_response`), `503 transport_unavailable`, `504 mission_commit_unknown`,
 * and `0 network_error` — can arise during post-commit read-back verification and
 * MUST retire prior local route confirmation.
 */
export function isDefinitelyNonMutatingMissionRefusal(
  err: ControlErrorDetail,
): boolean {
  if (
    err.code === "mission_denied" ||
    err.code === "mission_transfer_in_flight"
  ) {
    return true;
  }
  if (NON_MUTATING_MISSION_PREFLIGHT_CODES.has(err.code)) {
    return true;
  }
  if (
    err.status === 400 &&
    typeof err.code === "string" &&
    err.code.startsWith("mission_") &&
    err.code !== "mission_commit_unknown"
  ) {
    return true;
  }
  return false;
}

/**
 * Validates an RFC 3339 timestamp and parses it to exact Unix epoch nanoseconds
 * reusing `skg.svelte.ts` `parseTripleInstantNs` without `Date` sub-millisecond
 * truncation. Returns `null` for missing, non-RFC-3339, invalid-calendar, or
 * non-positive timestamps.
 */
export function parseMissionTimestampNs(value: unknown): bigint | null {
  return parseValidatedRfc3339InstantNs(value);
}

export function validateMissionUploadResponse(
  resp: ControlResponse<ControlMissionUploadWireResult>,
  req: ControlMissionUploadRequest,
): ControlResponse<ControlMissionUploadWireResult> {
  if (!resp.ok) {
    if (resp.error.status >= 200 && resp.error.status < 300) {
      return malformedMissionResponse(
        "Mission upload response body is truncated or missing result envelope.",
      );
    }
    return resp;
  }
  const raw = resp.result as unknown;
  const idCheck = validateMissionWireIdentity(raw, req);
  if (!idCheck.ok) {
    return idCheck;
  }
  const count = isRecord(raw) ? raw.count : undefined;
  if (
    typeof count !== "number" ||
    !Number.isInteger(count) ||
    count < 1 ||
    count > MAX_MISSION_WAYPOINTS ||
    count !== req.items.length
  ) {
    return malformedMissionResponse(
      `Mission upload response count ${String(count)} does not match requested ${String(req.items.length)} waypoints.`,
    );
  }
  const rawCommitAfter = isRecord(raw) ? raw.commit_after : undefined;
  if (
    typeof rawCommitAfter !== "string" ||
    parseMissionTimestampNs(rawCommitAfter) === null
  ) {
    return malformedMissionResponse(
      "Mission upload response contains an invalid or missing commit_after timestamp.",
    );
  }
  return {
    ok: true,
    result: {
      ...(idCheck.vehicle_id !== undefined
        ? { vehicle_id: idCheck.vehicle_id }
        : {}),
      ...(idCheck.entity_id !== undefined
        ? { entity_id: idCheck.entity_id }
        : {}),
      ...(idCheck.endpoint !== undefined ? { endpoint: idCheck.endpoint } : {}),
      sysid: idCheck.sysid,
      count,
      commit_after: rawCommitAfter.trim(),
    },
  };
}

function cleanMissionZero(v: number): number {
  return Object.is(v, -0) ? 0 : v;
}

export function validateMissionDownloadResponse(
  resp: ControlResponse<ControlMissionDownloadWireResult>,
  req: ControlMissionDownloadRequest,
): ControlResponse<ControlMissionDownloadWireResult> {
  if (!resp.ok) {
    if (resp.error.status >= 200 && resp.error.status < 300) {
      return malformedMissionResponse(
        "Mission download response body is truncated or missing result envelope.",
      );
    }
    return resp;
  }
  const raw = resp.result as unknown;
  const idCheck = validateMissionWireIdentity(raw, req);
  if (!idCheck.ok) {
    return idCheck;
  }
  const count = isRecord(raw) ? raw.count : undefined;
  if (
    typeof count !== "number" ||
    !Number.isInteger(count) ||
    count < 0 ||
    count > MAX_MISSION_WAYPOINTS
  ) {
    return malformedMissionResponse(
      `Mission download response count ${String(count)} must be an integer in [0..${MAX_MISSION_WAYPOINTS}].`,
    );
  }
  const rawItems = isRecord(raw) ? raw.items : undefined;
  if (!Array.isArray(rawItems) || rawItems.length !== count) {
    return malformedMissionResponse(
      `Mission download response items length ${Array.isArray(rawItems) ? String(rawItems.length) : "missing"} does not match count ${String(count)}.`,
    );
  }
  const items: MissionWireWaypoint[] = [];
  for (let idx = 0; idx < count; idx += 1) {
    const rawItem: unknown = rawItems[idx];
    if (!isRecord(rawItem)) {
      return malformedMissionResponse(
        `Mission download waypoint ${idx} is not an object.`,
      );
    }
    if (
      typeof rawItem.seq !== "number" ||
      !Number.isInteger(rawItem.seq) ||
      rawItem.seq !== idx
    ) {
      return malformedMissionResponse(
        `Mission download waypoint ${idx} has non-sequential seq ${String(rawItem.seq)}.`,
      );
    }
    if (
      rawItem.frame !== "global-relative-alt-int" &&
      rawItem.frame !== "global-int"
    ) {
      return malformedMissionResponse(
        `Mission download waypoint ${idx} has unsupported frame ${String(rawItem.frame)}.`,
      );
    }
    if (
      typeof rawItem.lat_e7 !== "number" ||
      !Number.isInteger(rawItem.lat_e7) ||
      rawItem.lat_e7 < MIN_MISSION_LAT_E7 ||
      rawItem.lat_e7 > MAX_MISSION_LAT_E7
    ) {
      return malformedMissionResponse(
        `Mission download waypoint ${idx} has out-of-range lat_e7 ${String(rawItem.lat_e7)}.`,
      );
    }
    if (
      typeof rawItem.lon_e7 !== "number" ||
      !Number.isInteger(rawItem.lon_e7) ||
      rawItem.lon_e7 < MIN_MISSION_LON_E7 ||
      rawItem.lon_e7 > MAX_MISSION_LON_E7
    ) {
      return malformedMissionResponse(
        `Mission download waypoint ${idx} has out-of-range lon_e7 ${String(rawItem.lon_e7)}.`,
      );
    }
    if (!isFiniteNumber(rawItem.alt_m)) {
      return malformedMissionResponse(
        `Mission download waypoint ${idx} has non-finite alt_m ${String(rawItem.alt_m)}.`,
      );
    }
    let acceptRadiusM = 0;
    if (rawItem.accept_radius_m !== undefined) {
      if (
        !isFiniteNumber(rawItem.accept_radius_m) ||
        (rawItem.accept_radius_m !== 0 &&
          (rawItem.accept_radius_m < MIN_MISSION_ACCEPT_RADIUS_M ||
            rawItem.accept_radius_m > MAX_MISSION_ACCEPT_RADIUS_M))
      ) {
        return malformedMissionResponse(
          `Mission download waypoint ${idx} has invalid accept_radius_m ${String(rawItem.accept_radius_m)}.`,
        );
      }
      acceptRadiusM = cleanMissionZero(rawItem.accept_radius_m);
    }
    let yawDeg: number | null;
    if (rawItem.yaw_deg === null) {
      yawDeg = null;
    } else if (isFiniteNumber(rawItem.yaw_deg)) {
      yawDeg = cleanMissionZero(rawItem.yaw_deg);
    } else {
      return malformedMissionResponse(
        `Mission download waypoint ${idx} has invalid yaw_deg ${String(rawItem.yaw_deg)}.`,
      );
    }
    items.push({
      seq: idx,
      frame: rawItem.frame,
      lat_e7: rawItem.lat_e7,
      lon_e7: rawItem.lon_e7,
      alt_m: cleanMissionZero(rawItem.alt_m),
      accept_radius_m: acceptRadiusM,
      yaw_deg: yawDeg,
    });
  }
  return {
    ok: true,
    result: {
      ...(idCheck.vehicle_id !== undefined
        ? { vehicle_id: idCheck.vehicle_id }
        : {}),
      ...(idCheck.entity_id !== undefined
        ? { entity_id: idCheck.entity_id }
        : {}),
      ...(idCheck.endpoint !== undefined ? { endpoint: idCheck.endpoint } : {}),
      sysid: idCheck.sysid,
      count,
      items,
    },
  };
}

export function validateMissionClearResponse(
  resp: ControlResponse<ControlMissionClearWireResult>,
  req: ControlMissionClearRequest,
): ControlResponse<ControlMissionClearWireResult> {
  if (!resp.ok) {
    if (resp.error.status >= 200 && resp.error.status < 300) {
      return malformedMissionResponse(
        "Mission clear response body is truncated or missing result envelope.",
      );
    }
    return resp;
  }
  const idCheck = validateMissionWireIdentity(resp.result as unknown, req);
  if (!idCheck.ok) {
    return idCheck;
  }
  return {
    ok: true,
    result: {
      ...(idCheck.vehicle_id !== undefined
        ? { vehicle_id: idCheck.vehicle_id }
        : {}),
      ...(idCheck.entity_id !== undefined
        ? { entity_id: idCheck.entity_id }
        : {}),
      ...(idCheck.endpoint !== undefined ? { endpoint: idCheck.endpoint } : {}),
      sysid: idCheck.sysid,
    },
  };
}

export type MissionTransferKind = "upload" | "download" | "clear";
export type MissionRouteSource = "upload" | "download";

export interface MissionCommittedEntry {
  readonly waypoints: readonly MissionWireWaypoint[];
  readonly commitAfter: string;
  readonly reachedCommitAfter?: string;
  readonly source: MissionRouteSource;
}

export interface MissionCommittedEvaluation {
  readonly keepRoute: boolean;
  readonly attributeProgress: boolean;
  readonly attributeReached: boolean;
}

export function formatMissionTimestampNs(epochNs: bigint): string {
  const clampedNs = epochNs > 0n ? epochNs : 1n;
  const sec = clampedNs / 1_000_000_000n;
  const nanos = clampedNs % 1_000_000_000n;
  const isoSec = new SvelteDate(Number(sec) * 1000).toISOString().slice(0, 19);
  return `${isoSec}.${nanos.toString().padStart(9, "0")}Z`;
}

export function hasStoredSkgMissionPlan(
  vehicle: VehicleEntityState | null | undefined,
): boolean {
  return Boolean(
    vehicle !== null &&
    vehicle !== undefined &&
    !vehicle.poisoned &&
    vehicle.mission?.hasMission === true &&
    vehicle.mission.state !== "no-mission" &&
    vehicle.mission.state !== "unknown" &&
    vehicle.mission.total >= 1 &&
    vehicle.mission.total <= MAX_MISSION_WAYPOINTS,
  );
}

export function isVehicle2DSitlMissionEligible(
  vehicle: VehicleEntityState | null | undefined,
  effectiveLinkTier?: LinkTier | null,
): boolean {
  if (!vehicle || vehicle.poisoned) {
    return false;
  }
  const domainOk =
    vehicle.domain === "rover" || vehicle.domain === "surface-boat";
  const tier = effectiveLinkTier ?? vehicle.linkTier;
  return domainOk && tier === "sitl-local";
}

export function evaluateCommittedMissionEntry(
  committed: MissionCommittedEntry,
  vehicle: VehicleEntityState | null,
): MissionCommittedEvaluation {
  const commitAfterNs = parseMissionTimestampNs(committed.commitAfter);
  if (commitAfterNs === null) {
    return {
      keepRoute: false,
      attributeProgress: false,
      attributeReached: false,
    };
  }
  const reachedFloorNs =
    parseMissionTimestampNs(
      committed.reachedCommitAfter ?? committed.commitAfter,
    ) ?? commitAfterNs;
  if (!vehicle || vehicle.poisoned || vehicle.mission?.hasMission !== true) {
    return {
      keepRoute: true,
      attributeProgress: false,
      attributeReached: false,
    };
  }
  const m = vehicle.mission;
  const obsNs = parseMissionTimestampNs(m.missionObservedAt);
  const isFresh = obsNs !== null && obsNs >= commitAfterNs;
  if (!isFresh) {
    return {
      keepRoute: true,
      attributeProgress: false,
      attributeReached: false,
    };
  }
  if (m.state === "unknown") {
    return {
      keepRoute: true,
      attributeProgress: false,
      attributeReached: false,
    };
  }
  if (m.state === "no-mission" || m.total !== committed.waypoints.length) {
    return {
      keepRoute: false,
      attributeProgress: false,
      attributeReached: false,
    };
  }
  const reachedObsNs =
    m.state !== "not-started" && m.hasMissionReached === true
      ? parseMissionTimestampNs(m.missionReachedObservedAt)
      : null;
  const isReachedFresh =
    reachedObsNs !== null &&
    reachedObsNs >= reachedFloorNs &&
    m.reachedSeq >= 0 &&
    m.reachedSeq < committed.waypoints.length;
  return {
    keepRoute: true,
    attributeProgress: true,
    attributeReached: isReachedFresh,
  };
}

export interface MissionKnownTimestampFloors {
  readonly progressFloorNs?: bigint | null;
  readonly reachedFloorNs?: bigint | null;
}

export interface MissionFloorAttribution {
  readonly attributeProgress: boolean;
  readonly attributeReached: boolean;
}

export function evaluateMissionFloorAttribution(
  vehicle: VehicleEntityState | null | undefined,
  knownFloors?: MissionKnownTimestampFloors | null,
): MissionFloorAttribution {
  const progressFloorNs = knownFloors?.progressFloorNs ?? null;
  const reachedFloorNs = knownFloors?.reachedFloorNs ?? null;
  const m =
    vehicle !== null &&
    vehicle !== undefined &&
    !vehicle.poisoned &&
    vehicle.mission?.hasMission === true
      ? vehicle.mission
      : null;

  let attributeProgress: boolean;
  if (progressFloorNs === null) {
    attributeProgress = true;
  } else if (m === null || m.state === "unknown") {
    attributeProgress = false;
  } else {
    const obsNs = parseMissionTimestampNs(m.missionObservedAt);
    attributeProgress = obsNs !== null && obsNs >= progressFloorNs;
  }

  let attributeReached: boolean;
  if (m !== null && m.state === "not-started" && attributeProgress) {
    attributeReached = false;
  } else if (reachedFloorNs === null) {
    attributeReached = true;
  } else if (m === null || m.hasMissionReached !== true) {
    attributeReached = false;
  } else {
    const reachedObsNs = parseMissionTimestampNs(m.missionReachedObservedAt);
    const withinKnownTotal =
      !attributeProgress ||
      m.total <= 0 ||
      (m.reachedSeq >= 0 && m.reachedSeq < m.total);
    attributeReached =
      reachedObsNs !== null &&
      reachedObsNs >= reachedFloorNs &&
      m.reachedSeq >= 0 &&
      withinKnownTotal;
  }

  return { attributeProgress, attributeReached };
}

export function buildRestoredMissionEntry(
  items: readonly MissionWireWaypoint[],
  startMission: VehicleEntityState["mission"] | null | undefined,
  endMission: VehicleEntityState["mission"] | null | undefined,
  knownFloors?: MissionKnownTimestampFloors,
): MissionCommittedEntry | null {
  const count = items.length;
  if (count <= 0 || count > MAX_MISSION_WAYPOINTS) {
    return null;
  }
  const startObsNs =
    startMission?.hasMission === true &&
    startMission.state !== "no-mission" &&
    startMission.state !== "unknown" &&
    startMission.total === count
      ? parseMissionTimestampNs(startMission.missionObservedAt)
      : null;
  const rawEndObsNs =
    endMission?.hasMission === true
      ? parseMissionTimestampNs(endMission.missionObservedAt)
      : null;
  const effectiveEndMission =
    startObsNs !== null && rawEndObsNs !== null && rawEndObsNs < startObsNs
      ? startMission
      : endMission;
  const endObsNs =
    effectiveEndMission?.hasMission === true
      ? parseMissionTimestampNs(effectiveEndMission.missionObservedAt)
      : null;
  const endMatchesPlan =
    effectiveEndMission?.hasMission === true &&
    effectiveEndMission.state !== "no-mission" &&
    effectiveEndMission.state !== "unknown" &&
    effectiveEndMission.total === count &&
    endObsNs !== null;

  if (!endMatchesPlan || endObsNs === null || !effectiveEndMission) {
    return null;
  }

  const minProgressNs = knownFloors?.progressFloorNs ?? null;
  const minReachedNs = knownFloors?.reachedFloorNs ?? null;

  const finalProgressNs =
    minProgressNs !== null && minProgressNs > endObsNs
      ? minProgressNs
      : endObsNs;

  const endReachedNs =
    effectiveEndMission.state !== "not-started" &&
    effectiveEndMission.hasMissionReached === true &&
    effectiveEndMission.reachedSeq >= 0 &&
    effectiveEndMission.reachedSeq < count
      ? parseMissionTimestampNs(effectiveEndMission.missionReachedObservedAt)
      : null;

  let candidateReachedNs: bigint;
  if (effectiveEndMission.state === "not-started") {
    candidateReachedNs = finalProgressNs;
  } else if (endReachedNs !== null && endReachedNs < endObsNs) {
    candidateReachedNs = endReachedNs;
  } else if (endReachedNs === null && minReachedNs !== null) {
    candidateReachedNs = minReachedNs;
  } else {
    candidateReachedNs = finalProgressNs;
  }

  const finalReachedNs =
    minReachedNs !== null && minReachedNs > candidateReachedNs
      ? minReachedNs
      : candidateReachedNs;

  return {
    waypoints: items,
    commitAfter: formatMissionTimestampNs(finalProgressNs),
    reachedCommitAfter: formatMissionTimestampNs(finalReachedNs),
    source: "download",
  };
}

export interface DownloadVehiclePlanParams {
  readonly vehicle: VehicleEntityState;
  readonly skgStore: SkgStore;
  readonly client: ControlClient;
  readonly manual: boolean;
}

export type MissionControlErrorSource =
  | "upload"
  | "download"
  | "clear"
  | "mission-start"
  | "mission-pause"
  | "mission-continue";

export type MissionNonPauseErrorSource = Exclude<
  MissionControlErrorSource,
  "mission-pause"
>;

export type MissionDiscreteExecutionAction =
  "mission-start" | "mission-pause" | "mission-continue";

export interface RetainedPauseCommandOutcome {
  readonly record: VehicleCommandRecord;
  readonly priorGraphIds: ReadonlySet<string>;
}

export function isCommandRecordOlderThanRetainedPause(
  candidate: VehicleCommandRecord,
  retained: RetainedPauseCommandOutcome,
): boolean {
  if (candidate.id === retained.record.id) {
    return false;
  }
  if (retained.priorGraphIds.has(candidate.id)) {
    return true;
  }
  const candInst = parseCommandEntityInstance(candidate.id);
  const retInst = parseCommandEntityInstance(retained.record.id);
  if (
    candInst !== null &&
    retInst !== null &&
    candInst.nonce === retInst.nonce &&
    candInst.seq !== retInst.seq
  ) {
    return candInst.seq < retInst.seq;
  }
  return compareVehicleCommandRecords(candidate, retained.record) < 0;
}

export interface MissionTransferErrorEntry {
  readonly source: MissionNonPauseErrorSource;
  readonly error: ControlErrorDetail;
}

export interface MissionPlanStore {
  getCommitted(vkey: string): MissionCommittedEntry | null;
  setCommitted(vkey: string, entry: MissionCommittedEntry | null): void;
  getKnownFloors(vkey: string): MissionKnownTimestampFloors;
  getInFlightTransfer(vkey: string): MissionTransferKind | null;
  beginTransfer(vkey: string, kind: MissionTransferKind): number;
  isCurrentTransfer(vkey: string, token: number): boolean;
  endTransfer(vkey: string, token: number): void;
  getTransferNotice(vkey: string): string | null;
  setTransferNotice(vkey: string, notice: string | null): void;
  getTransferError(vkey: string): MissionTransferErrorEntry | null;
  setTransferError(vkey: string, error: MissionTransferErrorEntry | null): void;
  getPauseError(vkey: string): ControlErrorDetail | null;
  setPauseError(
    vkey: string,
    error: ControlErrorDetail | null,
    priorGraphIds?: ReadonlySet<string>,
  ): void;
  getPauseCommandOutcome(vkey: string): RetainedPauseCommandOutcome | null;
  setPauseCommandOutcome(
    vkey: string,
    outcome: RetainedPauseCommandOutcome | null,
  ): void;
  collectVehicleCommandIds(
    skgStore: SkgStore,
    vehicle: VehicleEntityState,
  ): ReadonlySet<string>;
  beginMissionCommand(
    vkey: string,
    action: MissionDiscreteExecutionAction,
  ): number;
  isCurrentMissionCommand(vkey: string, token: number): boolean;
  endMissionCommand(
    vkey: string,
    action: MissionDiscreteExecutionAction,
    token: number,
  ): void;
  isAutoReadLatched(vkey: string): boolean;
  setAutoReadLatched(vkey: string, latched: boolean): void;
  canAutoRead(vehicle: VehicleEntityState | null | undefined): boolean;
  recordUploadCommitAfter(vkey: string, commitAfter: string): void;
  recordClearConfirmed(
    vkey: string,
    preClearMissionObservedAt: string | null | undefined,
    liveVehicle: VehicleEntityState | null,
  ): void;
  reconcileVehicles(vehicles: readonly VehicleEntityState[]): void;
  reconcileCommandEntities(skgStore: SkgStore): void;
  bindSkgStore(skgStore: SkgStore): () => void;
  downloadPlan(params: DownloadVehiclePlanParams): Promise<void>;
}

const CLEARED_CONFIRMED_TRANSFER_NOTICE =
  "Vehicle plan cleared (read-back confirmed)";

export function createMissionPlanStore(): MissionPlanStore {
  let nextTransferToken = 1;
  let nextMissionCommandToken = 1;
  const committedByKey = new SvelteMap<string, MissionCommittedEntry>();
  const activeTransferByKey = new SvelteMap<
    string,
    {
      readonly token: number;
      readonly kind: MissionTransferKind;
      readonly startNoMissionObsNs: bigint | null;
    }
  >();
  const transferNoticeByKey = new SvelteMap<string, string>();
  const transferErrorByKey = new SvelteMap<string, MissionTransferErrorEntry>();
  const pauseErrorByKey = new SvelteMap<string, ControlErrorDetail>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const pauseErrorPriorIdsByKey = new Map<string, ReadonlySet<string>>();
  const retainedPauseCommandByKey = new SvelteMap<
    string,
    RetainedPauseCommandOutcome
  >();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const latestMissionCommandTokenByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const inFlightPauseTokensByKey = new Map<string, Set<number>>();
  const autoReadLatchedByKey = new SvelteSet<string>();
  const knownProgressFloorNsByKey = new SvelteMap<string, bigint>();
  const knownReachedFloorNsByKey = new SvelteMap<string, bigint>();
  const uploadFloorNsByKey = new SvelteMap<string, bigint>();
  const episodePlanObsNsByKey = new SvelteMap<string, bigint>();
  const preClearPlanObsNsByKey = new SvelteMap<string, bigint>();
  const lastClearNoMissionObsNsByKey = new SvelteMap<string, bigint>();
  const lastSeenNonEmptyPlanByKey = new SvelteSet<string>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const boundSkgStores = new Map<
    SkgStore,
    { refs: number; readonly unsub: () => void }
  >();

  function advanceProgressFloor(vkey: string, floorNs: bigint): void {
    const prev = knownProgressFloorNsByKey.get(vkey);
    if (prev === undefined || floorNs > prev) {
      knownProgressFloorNsByKey.set(vkey, floorNs);
    }
  }

  function advanceReachedFloor(vkey: string, floorNs: bigint): void {
    const prev = knownReachedFloorNsByKey.get(vkey);
    if (prev === undefined || floorNs > prev) {
      knownReachedFloorNsByKey.set(vkey, floorNs);
    }
  }

  function advanceEpisodePlanObsFloor(vkey: string, obsNs: bigint): void {
    const prev = episodePlanObsNsByKey.get(vkey);
    if (prev === undefined || obsNs > prev) {
      episodePlanObsNsByKey.set(vkey, obsNs);
    }
  }

  function resolveKnownFloorsForRefresh(
    vkey: string,
  ): MissionKnownTimestampFloors {
    let progressFloorNs = knownProgressFloorNsByKey.get(vkey) ?? null;
    let reachedFloorNs = knownReachedFloorNsByKey.get(vkey) ?? null;
    const existing = committedByKey.get(vkey);
    if (existing !== undefined) {
      const existingCommitNs = parseMissionTimestampNs(existing.commitAfter);
      const existingReachedNs =
        parseMissionTimestampNs(
          existing.reachedCommitAfter ?? existing.commitAfter,
        ) ?? existingCommitNs;
      if (
        existingCommitNs !== null &&
        (progressFloorNs === null || existingCommitNs > progressFloorNs)
      ) {
        progressFloorNs = existingCommitNs;
      }
      if (
        existingReachedNs !== null &&
        (reachedFloorNs === null || existingReachedNs > reachedFloorNs)
      ) {
        reachedFloorNs = existingReachedNs;
      }
    }
    return { progressFloorNs, reachedFloorNs };
  }

  function isClearedStaleMissionSnapshot(
    vkey: string,
    mission: VehicleEntityState["mission"] | null | undefined,
  ): boolean {
    const obsNs = parseMissionTimestampNs(mission?.missionObservedAt);
    const preClearNs = preClearPlanObsNsByKey.get(vkey);
    if (preClearNs !== undefined && (obsNs === null || obsNs <= preClearNs)) {
      return true;
    }
    const clearNoMissionNs = lastClearNoMissionObsNsByKey.get(vkey);
    if (
      clearNoMissionNs !== undefined &&
      (obsNs === null || obsNs < clearNoMissionNs)
    ) {
      return true;
    }
    return false;
  }

  function canAutoRead(
    vehicle: VehicleEntityState | null | undefined,
  ): boolean {
    if (!hasStoredSkgMissionPlan(vehicle) || !vehicle) {
      return false;
    }
    const vkey = resolveVehicleKey(vehicle);
    if (
      committedByKey.has(vkey) ||
      activeTransferByKey.has(vkey) ||
      autoReadLatchedByKey.has(vkey)
    ) {
      return false;
    }
    return !isClearedStaleMissionSnapshot(vkey, vehicle.mission);
  }

  function recordCommittedEntry(
    vkey: string,
    entry: MissionCommittedEntry | null,
  ): void {
    if (entry !== null) {
      const cNs = parseMissionTimestampNs(entry.commitAfter);
      const rNs =
        parseMissionTimestampNs(
          entry.reachedCommitAfter ?? entry.commitAfter,
        ) ?? cNs;
      if (cNs !== null) {
        advanceProgressFloor(vkey, cNs);
        advanceEpisodePlanObsFloor(vkey, cNs);
        if (entry.source === "upload") {
          const prevUp = uploadFloorNsByKey.get(vkey);
          if (prevUp === undefined || cNs > prevUp) {
            uploadFloorNsByKey.set(vkey, cNs);
          }
          preClearPlanObsNsByKey.delete(vkey);
        }
      }
      if (rNs !== null) {
        advanceReachedFloor(vkey, rNs);
      }
      lastSeenNonEmptyPlanByKey.add(vkey);
      committedByKey.set(vkey, entry);
    } else {
      committedByKey.delete(vkey);
    }
  }

  function beginTransfer(
    vkey: string,
    kind: MissionTransferKind,
    startNoMissionObsNs: bigint | null = null,
  ): number {
    const token = nextTransferToken;
    nextTransferToken += 1;
    activeTransferByKey.set(vkey, { token, kind, startNoMissionObsNs });
    return token;
  }

  function isCurrentTransfer(vkey: string, token: number): boolean {
    return activeTransferByKey.get(vkey)?.token === token;
  }

  function endTransfer(vkey: string, token: number): void {
    if (activeTransferByKey.get(vkey)?.token === token) {
      activeTransferByKey.delete(vkey);
    }
  }

  function collectVehicleCommandIds(
    skgStore: SkgStore,
    vehicle: VehicleEntityState,
  ): ReadonlySet<string> {
    const vkey = resolveVehicleKey(vehicle);
    const filter = resolveCommandFilterTarget(vehicle.id) ?? {
      sysid: vehicle.sysid,
      vkey,
      entityId: vehicle.id,
    };
    const entitiesList = Array.from(skgStore.entities.values());
    const collisionIndex = buildVehicleCollisionIndex(entitiesList);
    const sysidCollides = collisionIndex.collidingSysIds.has(vehicle.sysid);
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const ids = new Set<string>();
    for (const entity of entitiesList) {
      const parsed = parseVehicleCommandEntity(entity);
      if (parsed && commandRecordMatchesFilter(parsed, filter, sysidCollides)) {
        ids.add(parsed.id);
      }
    }
    return ids;
  }

  function beginMissionCommand(
    vkey: string,
    action: MissionDiscreteExecutionAction,
  ): number {
    const token = nextMissionCommandToken;
    nextMissionCommandToken += 1;
    latestMissionCommandTokenByKey.set(vkey, token);
    if (action === "mission-pause") {
      let inFlight = inFlightPauseTokensByKey.get(vkey);
      if (!inFlight) {
        // eslint-disable-next-line svelte/prefer-svelte-reactivity
        inFlight = new Set<number>();
        inFlightPauseTokensByKey.set(vkey, inFlight);
      }
      inFlight.add(token);
      pauseErrorByKey.delete(vkey);
      pauseErrorPriorIdsByKey.delete(vkey);
      retainedPauseCommandByKey.delete(vkey);
      const existingTransferErr = transferErrorByKey.get(vkey);
      if (
        existingTransferErr?.source === "mission-start" ||
        existingTransferErr?.source === "mission-continue"
      ) {
        transferErrorByKey.delete(vkey);
      }
    } else {
      const inFlightPauses = inFlightPauseTokensByKey.get(vkey);
      if (!inFlightPauses || inFlightPauses.size === 0) {
        pauseErrorByKey.delete(vkey);
        pauseErrorPriorIdsByKey.delete(vkey);
        retainedPauseCommandByKey.delete(vkey);
      }
    }
    return token;
  }

  function isCurrentMissionCommand(vkey: string, token: number): boolean {
    return latestMissionCommandTokenByKey.get(vkey) === token;
  }

  function endMissionCommand(
    vkey: string,
    action: MissionDiscreteExecutionAction,
    token: number,
  ): void {
    if (action === "mission-pause") {
      const inFlight = inFlightPauseTokensByKey.get(vkey);
      if (inFlight) {
        inFlight.delete(token);
        if (inFlight.size === 0) {
          inFlightPauseTokensByKey.delete(vkey);
        }
      }
    }
  }

  function reconcileVehicles(vehicles: readonly VehicleEntityState[]): void {
    untrack(() => {
      // eslint-disable-next-line svelte/prefer-svelte-reactivity
      const liveKeys = new Set<string>();
      for (const v of vehicles) {
        const vkey = resolveVehicleKey(v);
        liveKeys.add(vkey);
        if (v.poisoned) {
          if (activeTransferByKey.get(vkey)?.kind === "download") {
            activeTransferByKey.delete(vkey);
            autoReadLatchedByKey.add(vkey);
            committedByKey.delete(vkey);
            transferNoticeByKey.set(
              vkey,
              "Vehicle plan read-back indeterminate — not retried automatically",
            );
          }
          continue;
        }
        const committed = committedByKey.get(vkey);
        if (committed !== undefined) {
          if (!evaluateCommittedMissionEntry(committed, v).keepRoute) {
            committedByKey.delete(vkey);
          }
        }
        if (
          v.mission?.hasMission === true &&
          v.mission.state === "no-mission"
        ) {
          const obsNs = parseMissionTimestampNs(v.mission.missionObservedAt);
          const upFloorNs = uploadFloorNsByKey.get(vkey);
          const epPlanObsNs = episodePlanObsNsByKey.get(vkey);
          const prevNoMissionNs = lastClearNoMissionObsNsByKey.get(vkey);
          const hasActiveEpisodeState =
            committed !== undefined ||
            epPlanObsNs !== undefined ||
            upFloorNs !== undefined ||
            autoReadLatchedByKey.has(vkey) ||
            activeTransferByKey.has(vkey) ||
            lastSeenNonEmptyPlanByKey.has(vkey);
          const isStaleNoMission =
            (obsNs === null && hasActiveEpisodeState) ||
            (upFloorNs !== undefined && obsNs !== null && obsNs < upFloorNs) ||
            (epPlanObsNs !== undefined &&
              obsNs !== null &&
              obsNs <= epPlanObsNs);
          const isAlreadyProcessedIdleNoMission =
            prevNoMissionNs !== undefined &&
            obsNs !== null &&
            obsNs <= prevNoMissionNs &&
            committed === undefined &&
            epPlanObsNs === undefined &&
            !lastSeenNonEmptyPlanByKey.has(vkey);

          if (!isStaleNoMission && !isAlreadyProcessedIdleNoMission) {
            const isNewNoMissionObs =
              obsNs !== null &&
              (prevNoMissionNs === undefined || obsNs > prevNoMissionNs);
            const activeTransfer = activeTransferByKey.get(vkey);
            const shouldInvalidateDownload =
              activeTransfer?.kind === "download" &&
              (activeTransfer.startNoMissionObsNs === null ||
                (obsNs !== null && obsNs > activeTransfer.startNoMissionObsNs));
            const hadPriorEpisodeState =
              isNewNoMissionObs ||
              committed !== undefined ||
              epPlanObsNs !== undefined ||
              shouldInvalidateDownload ||
              preClearPlanObsNsByKey.has(vkey) ||
              lastSeenNonEmptyPlanByKey.has(vkey);

            committedByKey.delete(vkey);
            episodePlanObsNsByKey.delete(vkey);
            preClearPlanObsNsByKey.delete(vkey);
            lastSeenNonEmptyPlanByKey.delete(vkey);
            if (obsNs !== null) {
              if (prevNoMissionNs === undefined || obsNs > prevNoMissionNs) {
                lastClearNoMissionObsNsByKey.set(vkey, obsNs);
              }
              advanceProgressFloor(vkey, obsNs);
              advanceReachedFloor(vkey, obsNs);
            }
            if (shouldInvalidateDownload) {
              activeTransferByKey.delete(vkey);
            }
            if (hadPriorEpisodeState) {
              if (transferErrorByKey.get(vkey)?.source === "download") {
                transferErrorByKey.delete(vkey);
              }
              const notice = transferNoticeByKey.get(vkey);
              if (
                notice !== undefined &&
                notice !== CLEARED_CONFIRMED_TRANSFER_NOTICE
              ) {
                transferNoticeByKey.delete(vkey);
              }
            }
            if (!activeTransferByKey.has(vkey)) {
              autoReadLatchedByKey.delete(vkey);
            }
          }
        } else if (hasStoredSkgMissionPlan(v)) {
          if (!isClearedStaleMissionSnapshot(vkey, v.mission)) {
            const planObsNs = parseMissionTimestampNs(
              v.mission?.missionObservedAt,
            );
            if (planObsNs !== null) {
              advanceEpisodePlanObsFloor(vkey, planObsNs);
            }
            lastSeenNonEmptyPlanByKey.add(vkey);
            preClearPlanObsNsByKey.delete(vkey);
          }
        }
      }
      for (const key of committedByKey.keys()) {
        if (!liveKeys.has(key)) {
          committedByKey.delete(key);
        }
      }
      for (const key of activeTransferByKey.keys()) {
        if (!liveKeys.has(key)) {
          activeTransferByKey.delete(key);
        }
      }
      for (const key of transferNoticeByKey.keys()) {
        if (!liveKeys.has(key)) {
          transferNoticeByKey.delete(key);
        }
      }
      for (const key of transferErrorByKey.keys()) {
        if (!liveKeys.has(key)) {
          transferErrorByKey.delete(key);
        }
      }
      for (const key of pauseErrorByKey.keys()) {
        if (!liveKeys.has(key)) {
          pauseErrorByKey.delete(key);
          pauseErrorPriorIdsByKey.delete(key);
        }
      }
      for (const key of retainedPauseCommandByKey.keys()) {
        if (!liveKeys.has(key)) {
          retainedPauseCommandByKey.delete(key);
        }
      }
      for (const key of latestMissionCommandTokenByKey.keys()) {
        if (!liveKeys.has(key)) {
          latestMissionCommandTokenByKey.delete(key);
        }
      }
      for (const key of inFlightPauseTokensByKey.keys()) {
        if (!liveKeys.has(key)) {
          inFlightPauseTokensByKey.delete(key);
        }
      }
      for (const key of autoReadLatchedByKey) {
        if (!liveKeys.has(key)) {
          autoReadLatchedByKey.delete(key);
        }
      }
      for (const key of knownProgressFloorNsByKey.keys()) {
        if (!liveKeys.has(key)) {
          knownProgressFloorNsByKey.delete(key);
        }
      }
      for (const key of knownReachedFloorNsByKey.keys()) {
        if (!liveKeys.has(key)) {
          knownReachedFloorNsByKey.delete(key);
        }
      }
      for (const key of uploadFloorNsByKey.keys()) {
        if (!liveKeys.has(key)) {
          uploadFloorNsByKey.delete(key);
        }
      }
      for (const key of episodePlanObsNsByKey.keys()) {
        if (!liveKeys.has(key)) {
          episodePlanObsNsByKey.delete(key);
        }
      }
      for (const key of preClearPlanObsNsByKey.keys()) {
        if (!liveKeys.has(key)) {
          preClearPlanObsNsByKey.delete(key);
        }
      }
      for (const key of lastClearNoMissionObsNsByKey.keys()) {
        if (!liveKeys.has(key)) {
          lastClearNoMissionObsNsByKey.delete(key);
        }
      }
      for (const key of lastSeenNonEmptyPlanByKey) {
        if (!liveKeys.has(key)) {
          lastSeenNonEmptyPlanByKey.delete(key);
        }
      }
    });
  }

  function reconcileCommandEntities(skgStore: SkgStore): void {
    untrack(() => {
      if (retainedPauseCommandByKey.size === 0 && pauseErrorByKey.size === 0) {
        return;
      }
      const entitiesList = Array.from(skgStore.entities.values());
      const collisionIndex = buildVehicleCollisionIndex(entitiesList);
      const vehicles = skgStore.vehicles;

      for (const [vkey, retained] of Array.from(
        retainedPauseCommandByKey.entries(),
      )) {
        const liveVeh =
          vehicles.find((v) => resolveVehicleKey(v) === vkey) ?? null;
        if (!liveVeh || liveVeh.poisoned) {
          if (!liveVeh) {
            retainedPauseCommandByKey.delete(vkey);
          }
          continue;
        }
        const filter = resolveCommandFilterTarget(liveVeh.id) ?? {
          sysid: liveVeh.sysid,
          vkey,
          entityId: liveVeh.id,
        };
        const sysidCollides = collisionIndex.collidingSysIds.has(filter.sysid);

        const sameEntity = skgStore.entities.get(retained.record.id);
        const rawSame = sameEntity
          ? parseVehicleCommandEntity(sameEntity)
          : null;
        if (rawSame !== null) {
          const sameResolved = resolveCommandRecordEndpoint(rawSame);
          const enrichedSame: VehicleCommandRecord =
            sameResolved.vehicleKey === null &&
            !sameResolved.hasUnparseableScope &&
            rawSame.sysid === retained.record.sysid
              ? {
                  ...rawSame,
                  ...(retained.record.vehicleKey !== undefined
                    ? { vehicleKey: retained.record.vehicleKey }
                    : {}),
                  ...(retained.record.target !== undefined &&
                  rawSame.target === undefined
                    ? { target: retained.record.target }
                    : {}),
                  ...(retained.record.peer !== undefined &&
                  rawSame.peer === undefined
                    ? { peer: retained.record.peer }
                    : {}),
                }
              : rawSame;
          if (commandRecordMatchesFilter(enrichedSame, filter, sysidCollides)) {
            if (enrichedSame.phase === "confirmed") {
              retainedPauseCommandByKey.delete(vkey);
              continue;
            }
            if (
              commandPhaseRank(enrichedSame.phase) >=
                commandPhaseRank(retained.record.phase) &&
              (enrichedSame.phase !== retained.record.phase ||
                enrichedSame.ackResult !== retained.record.ackResult ||
                enrichedSame.detail !== retained.record.detail ||
                enrichedSame.kvRevision !== retained.record.kvRevision)
            ) {
              retainedPauseCommandByKey.set(vkey, {
                ...retained,
                record: enrichedSame,
              });
            }
          }
        }

        let newestMissionCmd: VehicleCommandRecord | null = null;
        for (const entity of entitiesList) {
          const parsed = parseVehicleCommandEntity(entity);
          if (
            !parsed ||
            parsed.id === retained.record.id ||
            (parsed.action !== "mission-pause" &&
              parsed.action !== "mission-start" &&
              parsed.action !== "mission-continue") ||
            !commandRecordMatchesFilter(parsed, filter, sysidCollides) ||
            isCommandRecordOlderThanRetainedPause(parsed, retained)
          ) {
            continue;
          }
          if (
            !newestMissionCmd ||
            compareVehicleCommandRecords(parsed, newestMissionCmd) > 0
          ) {
            newestMissionCmd = parsed;
          }
        }

        if (newestMissionCmd !== null) {
          if (newestMissionCmd.action === "mission-pause") {
            if (newestMissionCmd.phase === "confirmed") {
              retainedPauseCommandByKey.delete(vkey);
              pauseErrorByKey.delete(vkey);
              pauseErrorPriorIdsByKey.delete(vkey);
            } else if (
              newestMissionCmd.phase === "rejected" ||
              newestMissionCmd.phase === "commit_unknown" ||
              newestMissionCmd.phase === "preempted"
            ) {
              retainedPauseCommandByKey.set(vkey, {
                record: isEndpointVehicleKey(vkey)
                  ? { ...newestMissionCmd, vehicleKey: vkey }
                  : newestMissionCmd,
                priorGraphIds: retained.priorGraphIds,
              });
              pauseErrorByKey.delete(vkey);
              pauseErrorPriorIdsByKey.delete(vkey);
            }
          } else {
            const inFlightPauses = inFlightPauseTokensByKey.get(vkey);
            if (
              newestMissionCmd.phase === "confirmed" &&
              (!inFlightPauses || inFlightPauses.size === 0)
            ) {
              retainedPauseCommandByKey.delete(vkey);
            }
          }
        }
      }

      for (const vkey of Array.from(pauseErrorByKey.keys())) {
        const priorIds = pauseErrorPriorIdsByKey.get(vkey);
        if (!priorIds) {
          continue;
        }
        const liveVeh =
          vehicles.find((v) => resolveVehicleKey(v) === vkey) ?? null;
        if (!liveVeh || liveVeh.poisoned) {
          continue;
        }
        const filter = resolveCommandFilterTarget(liveVeh.id) ?? {
          sysid: liveVeh.sysid,
          vkey,
          entityId: liveVeh.id,
        };
        const sysidCollides = collisionIndex.collidingSysIds.has(filter.sysid);
        for (const entity of entitiesList) {
          const parsed = parseVehicleCommandEntity(entity);
          if (
            parsed &&
            !priorIds.has(parsed.id) &&
            parsed.action === "mission-pause" &&
            parsed.phase === "confirmed" &&
            commandRecordMatchesFilter(parsed, filter, sysidCollides)
          ) {
            pauseErrorByKey.delete(vkey);
            pauseErrorPriorIdsByKey.delete(vkey);
            break;
          }
        }
      }
    });
  }

  function bindSkgStore(skgStore: SkgStore): () => void {
    const existing = boundSkgStores.get(skgStore);
    if (existing) {
      existing.refs += 1;
      return () => {
        existing.refs -= 1;
        if (existing.refs <= 0) {
          existing.unsub();
          boundSkgStores.delete(skgStore);
        }
      };
    }
    reconcileVehicles(skgStore.vehicles);
    reconcileCommandEntities(skgStore);
    const unsub =
      typeof skgStore.onEntityUpdated === "function"
        ? skgStore.onEntityUpdated(() => {
            reconcileVehicles(skgStore.vehicles);
            reconcileCommandEntities(skgStore);
          })
        : () => {};
    const entry = { refs: 1, unsub };
    boundSkgStores.set(skgStore, entry);
    return () => {
      entry.refs -= 1;
      if (entry.refs <= 0) {
        entry.unsub();
        boundSkgStores.delete(skgStore);
      }
    };
  }

  return {
    getCommitted(vkey) {
      return committedByKey.get(vkey) ?? null;
    },
    setCommitted: recordCommittedEntry,
    getKnownFloors(vkey) {
      return resolveKnownFloorsForRefresh(vkey);
    },
    getInFlightTransfer(vkey) {
      return activeTransferByKey.get(vkey)?.kind ?? null;
    },
    beginTransfer,
    isCurrentTransfer,
    endTransfer,
    getTransferNotice(vkey) {
      return transferNoticeByKey.get(vkey) ?? null;
    },
    setTransferNotice(vkey, notice) {
      if (notice !== null && notice.length > 0) {
        transferNoticeByKey.set(vkey, notice);
      } else {
        transferNoticeByKey.delete(vkey);
      }
    },
    getTransferError(vkey) {
      return transferErrorByKey.get(vkey) ?? null;
    },
    setTransferError(vkey, error) {
      if (error !== null) {
        transferErrorByKey.set(vkey, error);
      } else {
        transferErrorByKey.delete(vkey);
      }
    },
    getPauseError(vkey) {
      return pauseErrorByKey.get(vkey) ?? null;
    },
    setPauseError(vkey, error, priorGraphIds) {
      if (error !== null) {
        pauseErrorByKey.set(vkey, error);
        if (priorGraphIds !== undefined) {
          pauseErrorPriorIdsByKey.set(vkey, priorGraphIds);
        }
        retainedPauseCommandByKey.delete(vkey);
      } else {
        pauseErrorByKey.delete(vkey);
        pauseErrorPriorIdsByKey.delete(vkey);
      }
    },
    getPauseCommandOutcome(vkey) {
      return retainedPauseCommandByKey.get(vkey) ?? null;
    },
    setPauseCommandOutcome(vkey, outcome) {
      if (outcome !== null) {
        retainedPauseCommandByKey.set(vkey, outcome);
        pauseErrorByKey.delete(vkey);
        pauseErrorPriorIdsByKey.delete(vkey);
      } else {
        retainedPauseCommandByKey.delete(vkey);
      }
    },
    collectVehicleCommandIds,
    beginMissionCommand,
    isCurrentMissionCommand,
    endMissionCommand,
    isAutoReadLatched(vkey) {
      return autoReadLatchedByKey.has(vkey);
    },
    setAutoReadLatched(vkey, latched) {
      if (latched) {
        autoReadLatchedByKey.add(vkey);
      } else {
        autoReadLatchedByKey.delete(vkey);
      }
    },
    canAutoRead,
    recordUploadCommitAfter(vkey, commitAfter) {
      const cNs = parseMissionTimestampNs(commitAfter);
      if (cNs !== null) {
        advanceProgressFloor(vkey, cNs);
        advanceReachedFloor(vkey, cNs);
        advanceEpisodePlanObsFloor(vkey, cNs);
        const prevUp = uploadFloorNsByKey.get(vkey);
        if (prevUp === undefined || cNs > prevUp) {
          uploadFloorNsByKey.set(vkey, cNs);
        }
        preClearPlanObsNsByKey.delete(vkey);
      }
    },
    recordClearConfirmed(vkey, preClearMissionObservedAt, liveVehicle) {
      committedByKey.delete(vkey);
      episodePlanObsNsByKey.delete(vkey);
      lastSeenNonEmptyPlanByKey.delete(vkey);
      if (activeTransferByKey.get(vkey)?.kind === "download") {
        activeTransferByKey.delete(vkey);
      }
      autoReadLatchedByKey.delete(vkey);
      transferNoticeByKey.set(vkey, CLEARED_CONFIRMED_TRANSFER_NOTICE);
      const liveMission = liveVehicle?.mission;
      if (
        liveMission?.hasMission === true &&
        liveMission.state === "no-mission"
      ) {
        const clearNs = parseMissionTimestampNs(liveMission.missionObservedAt);
        preClearPlanObsNsByKey.delete(vkey);
        if (clearNs !== null) {
          const prevClear = lastClearNoMissionObsNsByKey.get(vkey);
          if (prevClear === undefined || clearNs > prevClear) {
            lastClearNoMissionObsNsByKey.set(vkey, clearNs);
          }
          advanceProgressFloor(vkey, clearNs);
          advanceReachedFloor(vkey, clearNs);
        }
      } else {
        const preNs = parseMissionTimestampNs(preClearMissionObservedAt);
        if (preNs !== null) {
          const prevPre = preClearPlanObsNsByKey.get(vkey);
          if (prevPre === undefined || preNs > prevPre) {
            preClearPlanObsNsByKey.set(vkey, preNs);
          }
          advanceProgressFloor(vkey, preNs + 1n);
          advanceReachedFloor(vkey, preNs + 1n);
        }
      }
    },
    reconcileVehicles,
    reconcileCommandEntities,
    bindSkgStore,
    async downloadPlan({ vehicle, skgStore, client, manual }) {
      if (typeof client.downloadMission !== "function" || vehicle.poisoned) {
        return;
      }
      const targetKey = resolveVehicleKey(vehicle);
      if (activeTransferByKey.has(targetKey)) {
        return;
      }
      if (!manual) {
        if (!canAutoRead(vehicle)) {
          return;
        }
        autoReadLatchedByKey.add(targetKey);
      }
      if (
        hasStoredSkgMissionPlan(vehicle) &&
        !isClearedStaleMissionSnapshot(targetKey, vehicle.mission)
      ) {
        const startPlanObsNs = parseMissionTimestampNs(
          vehicle.mission?.missionObservedAt,
        );
        if (startPlanObsNs !== null) {
          advanceEpisodePlanObsFloor(targetKey, startPlanObsNs);
        }
        lastSeenNonEmptyPlanByKey.add(targetKey);
      }
      const targetId = vehicle.id;
      const targetSysId = vehicle.sysid;
      const startMission = vehicle.mission ?? null;
      const startNoMissionObsNs =
        startMission?.hasMission === true && startMission.state === "no-mission"
          ? parseMissionTimestampNs(startMission.missionObservedAt)
          : null;
      const req: ControlMissionDownloadRequest = {
        sysid: targetSysId,
        ...(isEndpointVehicleKey(targetKey) ? { vehicle_id: targetKey } : {}),
      };
      const token = beginTransfer(targetKey, "download", startNoMissionObsNs);
      transferErrorByKey.delete(targetKey);
      try {
        const rawResp = await client.downloadMission(req);
        const resp = validateMissionDownloadResponse(rawResp, req);
        if (!isCurrentTransfer(targetKey, token)) {
          return;
        }
        const liveVehicle = skgStore.getCommandableVehicle(targetId);
        const targetUsable =
          liveVehicle !== null && resolveVehicleKey(liveVehicle) === targetKey;
        if (!targetUsable) {
          autoReadLatchedByKey.add(targetKey);
          committedByKey.delete(targetKey);
          transferNoticeByKey.set(
            targetKey,
            "Vehicle plan read-back indeterminate — not retried automatically",
          );
          if (!resp.ok) {
            transferErrorByKey.set(targetKey, {
              source: "download",
              error: resp.error,
            });
          }
          return;
        }
        if (
          hasStoredSkgMissionPlan(liveVehicle) &&
          !isClearedStaleMissionSnapshot(targetKey, liveVehicle.mission)
        ) {
          const livePlanObsNs = parseMissionTimestampNs(
            liveVehicle.mission?.missionObservedAt,
          );
          if (livePlanObsNs !== null) {
            advanceEpisodePlanObsFloor(targetKey, livePlanObsNs);
          }
          lastSeenNonEmptyPlanByKey.add(targetKey);
        }
        if (resp.ok) {
          if (resp.result.items.length === 0) {
            autoReadLatchedByKey.add(targetKey);
            committedByKey.delete(targetKey);
            transferNoticeByKey.set(
              targetKey,
              hasStoredSkgMissionPlan(liveVehicle)
                ? "Vehicle plan read-back indeterminate (vehicle reported 0 waypoints) — not retried automatically"
                : "Vehicle reported no stored plan (0 waypoints)",
            );
            return;
          }
          const staleCleared = isClearedStaleMissionSnapshot(
            targetKey,
            liveVehicle.mission,
          );
          const knownFloors = resolveKnownFloorsForRefresh(targetKey);
          const nextEntry = staleCleared
            ? null
            : buildRestoredMissionEntry(
                resp.result.items,
                startMission,
                liveVehicle.mission,
                knownFloors,
              );
          if (
            nextEntry !== null &&
            evaluateCommittedMissionEntry(nextEntry, liveVehicle).keepRoute
          ) {
            transferNoticeByKey.delete(targetKey);
            recordCommittedEntry(targetKey, nextEntry);
          } else {
            autoReadLatchedByKey.add(targetKey);
            committedByKey.delete(targetKey);
            transferNoticeByKey.set(
              targetKey,
              "Vehicle plan read-back indeterminate — not retried automatically",
            );
          }
        } else {
          autoReadLatchedByKey.add(targetKey);
          const isIndeterminate =
            resp.error.code === "mission_commit_unknown" ||
            resp.error.code === "malformed_response" ||
            resp.error.status === 502;
          if (
            isIndeterminate ||
            !isDefinitelyNonMutatingMissionRefusal(resp.error)
          ) {
            committedByKey.delete(targetKey);
          }
          transferNoticeByKey.set(
            targetKey,
            isIndeterminate
              ? "Vehicle plan read-back indeterminate — not retried automatically"
              : "Vehicle plan read-back failed — not retried automatically",
          );
          transferErrorByKey.set(targetKey, {
            source: "download",
            error: resp.error,
          });
        }
      } finally {
        endTransfer(targetKey, token);
      }
    },
  };
}

export function createControlClient(
  options: CreateControlClientOptions = {},
): ControlClient {
  const baseUrl = (options.baseUrl ?? "").replace(/\/+$/, "");
  const fetchImpl: typeof fetch =
    options.fetchImpl ?? ((input, init) => fetch(input, init));

  return {
    submitCommand(req) {
      return postControlJson<ControlCommandWireResult>(
        fetchImpl,
        `${baseUrl}${CONTROL_COMMAND_PATH}`,
        req,
      );
    },
    submitTeleop(req, options) {
      return postControlJson<ControlTeleopWireResult>(
        fetchImpl,
        `${baseUrl}${CONTROL_TELEOP_PATH}`,
        req,
        options?.signal,
      );
    },
    getStatus(sysid, vehicleId) {
      const params: string[] = [];
      if (typeof vehicleId === "string" && vehicleId.length > 0) {
        params.push(`vehicle_id=${encodeURIComponent(vehicleId)}`);
      }
      if (sysid !== undefined && Number.isInteger(sysid)) {
        params.push(`sysid=${sysid}`);
      }
      const qs = params.length > 0 ? `?${params.join("&")}` : "";
      return getControlJson<ControlStatusWireResult>(
        fetchImpl,
        `${baseUrl}${CONTROL_STATUS_PATH}${qs}`,
      );
    },
    async uploadMission(req) {
      const resp = await postControlJson<ControlMissionUploadWireResult>(
        fetchImpl,
        `${baseUrl}${CONTROL_MISSION_UPLOAD_PATH}`,
        req,
      );
      return validateMissionUploadResponse(resp, req);
    },
    async downloadMission(req) {
      const resp = await postControlJson<ControlMissionDownloadWireResult>(
        fetchImpl,
        `${baseUrl}${CONTROL_MISSION_DOWNLOAD_PATH}`,
        req,
      );
      return validateMissionDownloadResponse(resp, req);
    },
    async clearMission(req) {
      const resp = await postControlJson<ControlMissionClearWireResult>(
        fetchImpl,
        `${baseUrl}${CONTROL_MISSION_CLEAR_PATH}`,
        req,
      );
      return validateMissionClearResponse(resp, req);
    },
  };
}

function parseCommandTripleMap(
  triples: readonly SkgTriple[],
): Map<string, unknown> {
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const out = new Map<string, unknown>();
  for (const triple of triples) {
    out.set(triple.predicate, triple.object);
  }
  return out;
}

export function parseVehicleCommandEntity(
  entity: CopEntityState,
): VehicleCommandRecord | null {
  if (entity.poisoned) {
    return null;
  }
  const parts = parseSixPartEntityId(entity.id);
  if (
    !parts ||
    parts[2] !== "robotics" ||
    parts[3] !== "uxs" ||
    parts[4] !== "command"
  ) {
    return null;
  }
  const map = parseCommandTripleMap(entity.triples);
  const sysid = map.get("uxs.command.sysid");
  const rawTarget = map.get("uxs.command.target");
  const rawPeer = map.get("uxs.command.peer");
  const cmdId = map.get("uxs.command.cmdid");
  const action = map.get("uxs.command.action");
  const phase = map.get("uxs.command.phase");
  const ackResult = map.get("uxs.command.ackresult");
  const detail = map.get("uxs.command.detail");
  const issuedMs = map.get("uxs.command.issuedms");
  const updatedMs = map.get("uxs.command.updatedms");

  if (
    !isFiniteNumber(sysid) ||
    sysid < 1 ||
    sysid > 254 ||
    !isFiniteNumber(cmdId) ||
    typeof action !== "string" ||
    action.length === 0 ||
    !isDiscreteCommandPhase(phase)
  ) {
    return null;
  }

  const truncSysId = Math.trunc(sysid);
  const target =
    typeof rawTarget === "string" && rawTarget.length > 0
      ? rawTarget
      : undefined;
  const peer =
    typeof rawPeer === "string" && rawPeer.length > 0 ? rawPeer : undefined;
  const resolvedScope = resolveCommandRecordEndpoint({
    sysid: truncSysId,
    target,
    peer,
  });
  let derivedVehicleKey: string | undefined =
    resolvedScope.vehicleKey ?? undefined;
  if (
    derivedVehicleKey === undefined &&
    !resolvedScope.hasUnparseableScope &&
    target !== undefined
  ) {
    const parsedTarget = parseVehicleEntityId(target);
    if (parsedTarget !== null && parsedTarget.sysid === truncSysId) {
      derivedVehicleKey = parsedTarget.vehicleKey;
    }
  }

  return {
    id: entity.id,
    sysid: truncSysId,
    ...(target !== undefined ? { target } : {}),
    ...(peer !== undefined ? { peer } : {}),
    ...(derivedVehicleKey !== undefined
      ? { vehicleKey: derivedVehicleKey }
      : {}),
    cmdId: Math.trunc(cmdId),
    action,
    phase,
    ackResult: isFiniteNumber(ackResult) ? Math.trunc(ackResult) : -1,
    detail:
      typeof detail === "string" && detail.length > 0
        ? detail
        : phase === "commit_unknown"
          ? COMMIT_UNKNOWN_BANNER_TEXT
          : "",
    issuedMs: isFiniteNumber(issuedMs) ? Math.trunc(issuedMs) : 0,
    updatedMs: isFiniteNumber(updatedMs) ? Math.trunc(updatedMs) : 0,
    kvRevision: entity.kvRevision,
  };
}

export interface ResolvedCommandRecordEndpoint {
  readonly vehicleKey: string | null;
  readonly endpoint: string | null;
  readonly targetEntityId: string | null;
  readonly hasUnparseableScope: boolean;
}

/**
 * Resolves a single canonical endpoint/vehicleKey for a discrete command record
 * across filtering, target-tag formatting, and tooltips, matching the Go host
 * `commandVehicleKey` contract (`uxs.command.peer` first when valid for `sysid`,
 * then endpoint-qualified `uxs.command.target` matching `sysid`, then resolved
 * `vehicleKey`) so conflicting `target` and `peer` metadata never split across
 * different endpoints.
 */
export function resolveCommandRecordEndpoint(
  record: Pick<
    VehicleCommandRecord,
    "sysid" | "target" | "peer" | "vehicleKey"
  >,
): ResolvedCommandRecordEndpoint {
  const rawPeer =
    typeof record.peer === "string" && record.peer.trim().length > 0
      ? record.peer.trim()
      : undefined;
  const rawTarget =
    typeof record.target === "string" && record.target.trim().length > 0
      ? record.target.trim()
      : undefined;

  const peerKey =
    rawPeer !== undefined ? formatVehicleKey(rawPeer, record.sysid) : null;
  if (rawPeer !== undefined && peerKey === null) {
    return {
      vehicleKey: null,
      endpoint: null,
      targetEntityId: null,
      hasUnparseableScope: true,
    };
  }

  const parsedTarget =
    rawTarget !== undefined ? parseVehicleEntityId(rawTarget) : null;
  if (
    rawTarget !== undefined &&
    (parsedTarget === null || parsedTarget.sysid !== record.sysid)
  ) {
    return {
      vehicleKey: null,
      endpoint: null,
      targetEntityId: null,
      hasUnparseableScope: true,
    };
  }

  if (rawPeer !== undefined && peerKey !== null) {
    const parsedPeerKey = parseEndpointVehicleKey(peerKey);
    const targetMatchesPeer =
      parsedTarget !== null && parsedTarget.vehicleKey === peerKey;
    return {
      vehicleKey: peerKey,
      endpoint: parsedPeerKey?.endpoint ?? rawPeer,
      targetEntityId: targetMatchesPeer ? rawTarget! : null,
      hasUnparseableScope: false,
    };
  }

  if (
    rawTarget !== undefined &&
    parsedTarget !== null &&
    isEndpointVehicleKey(parsedTarget.vehicleKey)
  ) {
    return {
      vehicleKey: parsedTarget.vehicleKey,
      endpoint:
        parsedTarget.endpoint ??
        parseEndpointVehicleKey(parsedTarget.vehicleKey)?.endpoint ??
        null,
      targetEntityId: rawTarget,
      hasUnparseableScope: false,
    };
  }

  if (
    typeof record.vehicleKey === "string" &&
    isEndpointVehicleKey(record.vehicleKey)
  ) {
    const parsedKey = parseEndpointVehicleKey(record.vehicleKey);
    if (parsedKey === null || parsedKey.sysid !== record.sysid) {
      return {
        vehicleKey: null,
        endpoint: null,
        targetEntityId: null,
        hasUnparseableScope: true,
      };
    }
    const targetMatchesKey =
      parsedTarget !== null && parsedTarget.vehicleKey === record.vehicleKey;
    return {
      vehicleKey: record.vehicleKey,
      endpoint: parsedKey.endpoint,
      targetEntityId: targetMatchesKey ? rawTarget! : null,
      hasUnparseableScope: false,
    };
  }

  return {
    vehicleKey: null,
    endpoint: null,
    targetEntityId: rawTarget ?? null,
    hasUnparseableScope: false,
  };
}

function commandPhaseRank(phase: DiscreteCommandPhase): number {
  switch (phase) {
    case "pending":
      return 0;
    case "commit_unknown":
      return 1;
    case "confirmed":
    case "rejected":
    case "preempted":
      return 2;
  }
}

function parseBase36BigInt(raw: string): bigint | null {
  if (raw.length === 0) {
    return null;
  }
  let negative = false;
  let idx = 0;
  if (raw[0] === "-") {
    negative = true;
    idx = 1;
    if (raw.length === 1) {
      return null;
    }
  }
  let acc = 0n;
  for (; idx < raw.length; idx += 1) {
    const code = raw.charCodeAt(idx);
    let digit: number;
    if (code >= 48 && code <= 57) {
      digit = code - 48;
    } else if (code >= 97 && code <= 122) {
      digit = code - 87;
    } else if (code >= 65 && code <= 90) {
      digit = code - 55;
    } else {
      return null;
    }
    acc = acc * 36n + BigInt(digit);
  }
  return negative ? -acc : acc;
}

function parseCommandEntityInstance(
  entityId: string,
): { nano: bigint; nonce: string; seq: bigint } | null {
  const dot = entityId.lastIndexOf(".");
  const inst = dot >= 0 ? entityId.slice(dot + 1) : entityId;
  if (inst.length < 7 || inst[0] !== "s") {
    return null;
  }
  const tIdx = inst.indexOf("t");
  const cIdx = inst.lastIndexOf("c");
  if (tIdx <= 1 || cIdx <= tIdx + 2 || cIdx >= inst.length - 1) {
    return null;
  }
  const nIdx = inst.slice(0, cIdx).lastIndexOf("n");
  if (nIdx <= tIdx + 1 || nIdx >= cIdx - 1) {
    return null;
  }
  const sysidStr = inst.slice(1, tIdx);
  if (!/^\d+$/.test(sysidStr)) {
    return null;
  }
  const sysidNum = Number(sysidStr);
  if (sysidNum < 1 || sysidNum > 254) {
    return null;
  }
  const nano = parseBase36BigInt(inst.slice(tIdx + 1, nIdx));
  const seqStr = inst.slice(cIdx + 1);
  if (nano === null || !/^\d+$/.test(seqStr)) {
    return null;
  }
  return {
    nano,
    nonce: inst.slice(nIdx + 1, cIdx),
    seq: BigInt(seqStr),
  };
}

function compareVehicleCommandRecords(
  a: VehicleCommandRecord,
  b: VehicleCommandRecord,
): number {
  if (a.issuedMs !== b.issuedMs) {
    return a.issuedMs < b.issuedMs ? -1 : 1;
  }
  const aInst = parseCommandEntityInstance(a.id);
  const bInst = parseCommandEntityInstance(b.id);
  if ((aInst !== null) !== (bInst !== null)) {
    return aInst !== null ? 1 : -1;
  }
  if (aInst !== null && bInst !== null) {
    if (aInst.nano !== bInst.nano) {
      return aInst.nano < bInst.nano ? -1 : 1;
    }
    if (aInst.nonce !== bInst.nonce) {
      return aInst.nonce < bInst.nonce ? -1 : 1;
    }
    if (aInst.seq !== bInst.seq) {
      return aInst.seq < bInst.seq ? -1 : 1;
    }
  }
  if (a.updatedMs !== b.updatedMs) {
    return a.updatedMs < b.updatedMs ? -1 : 1;
  }
  if (a.kvRevision !== b.kvRevision) {
    return a.kvRevision < b.kvRevision ? -1 : 1;
  }
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

function resolveCommandFilterTarget(
  target: number | string | null | undefined,
): { sysid: number; vkey: string | null; entityId: string | null } | null {
  if (target === null || target === undefined) {
    return null;
  }
  if (typeof target === "number") {
    if (!isFiniteNumber(target) || target < 1 || target > 254) {
      return null;
    }
    return { sysid: Math.trunc(target), vkey: null, entityId: null };
  }
  const trimmed = target.trim();
  if (trimmed.length === 0) {
    return null;
  }
  if (trimmed.includes(".")) {
    const parsedEntity = parseVehicleEntityId(trimmed);
    if (!parsedEntity) {
      return null;
    }
    return {
      sysid: parsedEntity.sysid,
      vkey: parsedEntity.vehicleKey,
      entityId: trimmed,
    };
  }
  const parsedKey = parseVehicleKey(trimmed);
  if (!parsedKey) {
    return null;
  }
  return {
    sysid: parsedKey.sysid,
    vkey: parsedKey.vehicleKey,
    entityId: null,
  };
}

export interface ExtractLatestVehicleCommandOptions {
  readonly collisionIndex?: VehicleCollisionIndex | null;
  readonly getTelemetryKeysForSysId?: (
    sysid: number,
  ) => Iterable<string> | undefined;
  readonly enrichRecord?: (
    record: VehicleCommandRecord,
  ) => VehicleCommandRecord;
}

function commandRecordMatchesFilter(
  record: VehicleCommandRecord,
  filter: { sysid: number; vkey: string | null; entityId: string | null },
  sysidCollides = false,
): boolean {
  if (record.sysid !== filter.sysid) {
    return false;
  }
  const resolved = resolveCommandRecordEndpoint(record);
  if (resolved.hasUnparseableScope) {
    return false;
  }
  if (filter.vkey === null || !isEndpointVehicleKey(filter.vkey)) {
    return !sysidCollides;
  }
  if (resolved.vehicleKey !== null) {
    return resolved.vehicleKey === filter.vkey;
  }
  if (sysidCollides) {
    return false;
  }
  if (resolved.targetEntityId !== null && filter.entityId !== null) {
    const parsedTarget = parseVehicleEntityId(resolved.targetEntityId);
    if (
      parsedTarget !== null &&
      isEndpointVehicleKey(parsedTarget.vehicleKey)
    ) {
      return resolved.targetEntityId === filter.entityId;
    }
  }
  return true;
}

export function extractLatestVehicleCommand(
  entities: Iterable<CopEntityState>,
  target: number | string | null | undefined,
  exclude?: ReadonlySet<string> | ((record: VehicleCommandRecord) => boolean),
  options?: ExtractLatestVehicleCommandOptions,
): VehicleCommandRecord | null {
  const filter = resolveCommandFilterTarget(target);
  if (filter === null) {
    return null;
  }
  const entityList = Array.from(entities);
  const resolvedCollisions =
    options?.collisionIndex ??
    buildVehicleCollisionIndex(entityList, options?.getTelemetryKeysForSysId);
  const sysidCollides = resolvedCollisions.collidingSysIds.has(filter.sysid);
  const isExcluded =
    typeof exclude === "function"
      ? exclude
      : exclude
        ? (rec: VehicleCommandRecord) => exclude.has(rec.id)
        : null;
  const candidates: Array<{
    record: VehicleCommandRecord;
    inst: ReturnType<typeof parseCommandEntityInstance>;
  }> = [];
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const maxSeqByNonce = new Map<string, bigint>();
  for (const entity of entityList) {
    const rawParsed = parseVehicleCommandEntity(entity);
    if (!rawParsed) {
      continue;
    }
    const parsed = options?.enrichRecord
      ? options.enrichRecord(rawParsed)
      : rawParsed;
    if (!commandRecordMatchesFilter(parsed, filter, sysidCollides)) {
      continue;
    }
    const inst = parseCommandEntityInstance(parsed.id);
    if (inst !== null) {
      const prevMax = maxSeqByNonce.get(inst.nonce);
      if (prevMax === undefined || inst.seq > prevMax) {
        maxSeqByNonce.set(inst.nonce, inst.seq);
      }
    }
    candidates.push({ record: parsed, inst });
  }
  let best: VehicleCommandRecord | null = null;
  for (const cand of candidates) {
    if (
      cand.inst !== null &&
      cand.inst.seq !== maxSeqByNonce.get(cand.inst.nonce)
    ) {
      continue;
    }
    if (isExcluded?.(cand.record)) {
      continue;
    }
    if (!best || compareVehicleCommandRecords(cand.record, best) > 0) {
      best = cand.record;
    }
  }
  return best;
}

function resolveTransitionEventVehicleKey(ev: TransitionEvent): string {
  if (typeof ev.vehicle_key === "string" && ev.vehicle_key.length > 0) {
    return ev.vehicle_key;
  }
  const parsedEntity = parseVehicleEntityId(ev.entity_id);
  if (parsedEntity !== null) {
    return parsedEntity.vehicleKey;
  }
  if (typeof ev.endpoint === "string" && ev.endpoint.length > 0) {
    const fromEndpoint = formatVehicleKey(ev.endpoint, ev.sysid);
    if (fromEndpoint !== null) {
      return fromEndpoint;
    }
  }
  return String(ev.sysid);
}

function findLatestControlTransitionEvent(
  events: readonly TransitionEvent[],
  vkey: string,
  sysid: number,
): TransitionEvent | null {
  let best: TransitionEvent | null = null;
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    if (!ev || ev.sysid !== sysid) {
      continue;
    }
    if (
      ev.kind !== "heartbeat_edge" &&
      ev.kind !== "failsafe_increment" &&
      ev.kind !== "link_lost" &&
      ev.kind !== "link_restored"
    ) {
      continue;
    }
    const evKey = resolveTransitionEventVehicleKey(ev);
    if (isEndpointVehicleKey(evKey) && evKey !== vkey) {
      continue;
    }
    if (best === null || ev.timestamp >= best.timestamp) {
      best = ev;
    }
  }
  return best;
}

export function resolveLiveActuationSafety(
  vehicle: VehicleEntityState,
  telemetryStore: TelemetryStore,
  skgStore: SkgStore,
  freshnessContext?: FleetFreshnessContext,
  fallbackNowMs?: number,
): LiveActuationSafety {
  const vkey = resolveVehicleKey(vehicle);
  const lookupKey = telemetryLookupKey(vehicle);
  const linkState =
    freshnessContext?.telemetryLink ??
    (freshnessContext?.getTelemetryLinkByKey
      ? freshnessContext.getTelemetryLinkByKey(vkey, vehicle.sysid)
      : freshnessContext?.getTelemetryLink?.(vehicle.sysid)) ??
    telemetryStore.getLinkState(lookupKey);
  const baseFreshness = evaluateVehicleFreshness(vehicle, {
    telemetryLink: linkState,
    telemetryStatus: freshnessContext?.telemetryStatus ?? telemetryStore.status,
    skgStatus: freshnessContext?.skgStatus ?? skgStore.status,
    skgSynced: freshnessContext?.skgSynced ?? skgStore.synced,
    nowMs: freshnessContext?.nowMs ?? fallbackNowMs,
  });
  const fastKin = telemetryStore.getKinematics(lookupKey);
  const effectiveNowMs = fallbackNowMs ?? freshnessContext?.nowMs;
  const pose = resolveStoreVehiclePose(vehicle, telemetryStore, {
    skgStatus: skgStore.status,
    freshnessContext,
    nowMs: effectiveNowMs,
  });
  const hasAttitude = pose.hasAttitude;

  const safetyEvents =
    freshnessContext?.telemetryEvents ??
    telemetryStore.safetyEventsSnapshot?.() ??
    telemetryStore.events;
  const latestEv = findLatestControlTransitionEvent(
    safetyEvents,
    vkey,
    vehicle.sysid,
  );
  const skgStateMs = vehicle.stateObservedAt
    ? Date.parse(vehicle.stateObservedAt)
    : Number.NaN;
  const fallbackObsIso = vehicle.stateObservedAt || vehicle.observedAt;
  const fallbackObsMs = fallbackObsIso
    ? Date.parse(fallbackObsIso)
    : Number.NaN;
  const useEventOverlay =
    latestEv !== null &&
    (Number.isNaN(skgStateMs) || latestEv.timestamp >= skgStateMs);
  const stateObservedMs = useEventOverlay
    ? latestEv.timestamp
    : Number.isFinite(fallbackObsMs)
      ? fallbackObsMs
      : null;
  const authorityIncarnation =
    useEventOverlay &&
    latestEv.authority_incarnation !== undefined &&
    latestEv.authority_incarnation.length > 0
      ? latestEv.authority_incarnation
      : undefined;
  const authorityEpoch =
    useEventOverlay &&
    latestEv.authority_epoch !== undefined &&
    latestEv.authority_epoch > 0
      ? latestEv.authority_epoch
      : undefined;
  const observationRev =
    useEventOverlay &&
    latestEv.observation_rev !== undefined &&
    latestEv.observation_rev > 0
      ? latestEv.observation_rev
      : undefined;

  const armed = useEventOverlay ? latestEv.armed : vehicle.armed;
  const clockSyncLocked = useEventOverlay
    ? latestEv.flags.clock_sync_locked
    : vehicle.healthFlags.clock_sync_locked;
  const authority = useEventOverlay ? latestEv.authority : vehicle.authority;
  const companionMode = useEventOverlay
    ? latestEv.companion_mode
    : vehicle.companionMode;
  const linkTier = useEventOverlay ? latestEv.link_tier : vehicle.linkTier;
  const freshness =
    linkTier === vehicle.linkTier
      ? baseFreshness
      : evaluateVehicleFreshness(
          { ...vehicle, linkTier },
          {
            telemetryLink: linkState,
            telemetryStatus:
              freshnessContext?.telemetryStatus ?? telemetryStore.status,
            skgStatus: freshnessContext?.skgStatus ?? skgStore.status,
            skgSynced: freshnessContext?.skgSynced ?? skgStore.synced,
            nowMs: freshnessContext?.nowMs ?? fallbackNowMs,
          },
        );
  const linkLost =
    Boolean(linkState?.linkLost) ||
    (useEventOverlay && latestEv.kind === "link_lost") ||
    freshness.staleReason === "link_lost" ||
    freshness.staleReason === "fleet_disconnected";

  const isSupervisoryOnly = linkTier === "mesh-supervisory";
  const isSitlLocal =
    !vehicle.poisoned && !linkLost && linkTier === "sitl-local";
  const isHardwarePreempted =
    authority === "direct-crsf-override" || authority === "mcu-failsafe";

  const canEngageTeleop =
    !vehicle.poisoned &&
    !linkLost &&
    freshness.fresh &&
    !isSupervisoryOnly &&
    armed &&
    authority === "companion-teleop";

  const canIssueStandardCommand =
    !vehicle.poisoned &&
    !linkLost &&
    authority !== "direct-crsf-override" &&
    !(authority === "mcu-failsafe" && armed);

  const canEmergencyDisarm =
    !vehicle.poisoned &&
    !linkLost &&
    linkTier === "sitl-local" &&
    armed &&
    authority !== "direct-crsf-override";

  const rawSkgPoseIso =
    vehicle.poseObservedAt !== undefined
      ? vehicle.poseObservedAt
      : vehicle.observedAt;
  const skgPoseRefMs = rawSkgPoseIso ? Date.parse(rawSkgPoseIso) : Number.NaN;
  const skgPoseReceiptMs =
    vehicle.poseIngestedAtMs !== undefined
      ? vehicle.poseIngestedAtMs
      : (vehicle.ingestedAtMs ?? null);
  const disarmGuard = resolveDisarmGuardState(
    vehicle.domain,
    linkTier,
    linkLost ? null : pose,
    {
      poseObservationRefMs:
        pose.source === "ws1"
          ? (fastKin?.timestamp ?? null)
          : Number.isFinite(skgPoseRefMs)
            ? skgPoseRefMs
            : null,
      poseReceiptMs:
        pose.source === "ws1"
          ? (fastKin?.receivedAtMs ?? null)
          : (skgPoseReceiptMs ?? null),
      localPosReceiptMs:
        pose.source === "ws1"
          ? (fastKin?.local_pos_received_at_ms ?? null)
          : (vehicle.localPosIngestedAtMs ?? null),
      skgIngestedLive: vehicle.poseIngestedLive === true,
      nowMs: effectiveNowMs,
    },
  );

  return {
    sysid: vehicle.sysid,
    armed,
    hasAttitude,
    clockSyncLocked,
    authority,
    companionMode,
    linkTier,
    linkLost,
    fresh: freshness.fresh,
    ageMs: freshness.ageMs,
    statusLabel: freshness.statusLabel,
    stateObservedMs,
    ...(observationRev !== undefined ? { observationRev } : {}),
    ...(authorityIncarnation !== undefined ? { authorityIncarnation } : {}),
    ...(authorityEpoch !== undefined ? { authorityEpoch } : {}),
    isSupervisoryOnly,
    isSitlLocal,
    isHardwarePreempted,
    canEngageTeleop,
    canIssueStandardCommand,
    canEmergencyDisarm,
    disarmGuard,
  };
}

type PadHoldKey =
  | "forward"
  | "backward"
  | "left"
  | "right"
  | "yaw_left"
  | "yaw_right"
  | "climb"
  | "descend";

function classifyPadHoldKey(
  event: PadKeyEventLike,
): PadHoldKey | "stop" | null {
  const key = event.key;
  if (key === "Escape" || key === " ") {
    return "stop";
  }
  const lower = key.length === 1 ? key.toLowerCase() : key;
  switch (lower) {
    case "w":
    case "ArrowUp":
      return "forward";
    case "s":
    case "ArrowDown":
      return "backward";
    case "a":
      return "left";
    case "d":
      return "right";
    case "q":
    case "ArrowLeft":
      return "yaw_left";
    case "e":
    case "ArrowRight":
      return "yaw_right";
    case "r":
      return "climb";
    case "f":
      return "descend";
    default:
      return null;
  }
}

export function createActuationController(
  options: CreateActuationControllerOptions,
): ActuationController {
  const telemetryStore = options.telemetryStore;
  const skgStore = options.skgStore;
  const client = options.client ?? createControlClient();
  const teleopIntervalMs =
    options.teleopIntervalMs ?? DEFAULT_TELEOP_INTERVAL_MS;
  const leaseTtlMs = options.leaseTtlMs ?? DEFAULT_TELEOP_LEASE_TTL_MS;
  const maxLinearMps = options.maxLinearMps ?? DEFAULT_MAX_LINEAR_MPS;
  const maxVerticalMps = options.maxVerticalMps ?? DEFAULT_MAX_VERTICAL_MPS;
  const maxYawRadS = options.maxYawRadS ?? DEFAULT_MAX_YAW_RAD_S;
  const now = options.now ?? (() => Date.now());
  const perfNow =
    options.perfNow ??
    (() =>
      typeof performance !== "undefined" &&
      typeof performance.now === "function"
        ? performance.now()
        : Date.now());
  const setIntervalFn =
    options.setIntervalFn ?? ((cb, ms) => setInterval(cb, ms));
  const clearIntervalFn =
    options.clearIntervalFn ?? ((handle) => clearInterval(handle));

  let activeSysId = $state<number | null>(null);
  let activeVehicleKey = $state<string | null>(null);
  let engagedSysId = $state<number | null>(null);
  let engagedVehicleKey = $state<string | null>(null);
  let leaseAccepted = $state(false);
  let leaseConfirmed = $state(false);
  let renewalGraceActive = $state(false);
  let activeHasAttitude = $state(false);
  let activeClockSyncLocked = $state(false);
  let signingActive = $state(false);
  let signingStatusKnown = $state(typeof client.getStatus !== "function");
  let holdoffTickPerf = $state(perfNow());
  interface VehicleSigningStatusEntry {
    readonly holdoffDeadlinePerf: number;
    readonly clockSyncLocked: boolean;
  }
  const vehicleSigningStatusByKey = new SvelteMap<
    string,
    VehicleSigningStatusEntry
  >();
  let holdoffCountdownTimer: ReturnType<typeof setInterval> | null = null;
  type StatusScopeKey = string;
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const statusRetryTimersByScope = new Map<
    StatusScopeKey,
    ReturnType<typeof setTimeout>
  >();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const statusGenByScope = new Map<StatusScopeKey, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const statusInFlightGenByScope = new Map<StatusScopeKey, number>();
  let statusFenceCounter = 1;
  let hostSessionEpoch = 0;
  let lastTelemetryReconnectCount = telemetryStore.reconnectCount;
  let lastSkgStatus = skgStore.status;
  let lastActiveLinkLost = false;
  let disposed = false;
  let frame = $state<TeleopFrame>("local-ned");
  let axes = $state<TeleopAxes>(ZERO_TELEOP_AXES);
  let padNormX = $state(0);
  let padNormY = $state(0);
  let pointerDragging = $state(false);
  let pointerReleaseRequiredAfterFallback = false;
  interface OptimisticCommandEntry {
    record: VehicleCommandRecord;
    inferredRecord: VehicleCommandRecord | null;
    priorGraphIds: SvelteSet<string>;
    priorBootNonces: SvelteSet<string>;
    seq: number;
  }

  let lastError = $state<string | null>(null);
  let lastPreemptLatencyMs = $state<number | null>(null);
  let teleopPacketsSent = $state(0);
  let commandRequestsSent = $state(0);
  let commandSubmitSeq = 0;
  let inFlightSubmits = $state<
    Array<{
      seq: number;
      vkey: string;
      sysid: number;
      action: DiscreteCommandAction;
    }>
  >([]);

  function getSubmittingActionForKey(
    vkey?: string | null,
  ): DiscreteCommandAction | null {
    const key = vkey === undefined ? activeVehicleKey : vkey;
    if (!key) {
      return null;
    }
    for (let i = inFlightSubmits.length - 1; i >= 0; i -= 1) {
      const entry = inFlightSubmits[i]!;
      if (entry.vkey === key) {
        return entry.action;
      }
    }
    return null;
  }

  function hasSubmittingActionForKey(
    vkey: string,
    actions?: readonly DiscreteCommandAction[],
  ): boolean {
    if (!vkey) {
      return false;
    }
    return inFlightSubmits.some(
      (entry) =>
        entry.vkey === vkey &&
        (actions === undefined || actions.includes(entry.action)),
    );
  }

  const submittingAction = $derived<DiscreteCommandAction | null>(
    getSubmittingActionForKey(activeVehicleKey),
  );

  interface KnownCommandIdentity {
    readonly sysid: number;
    readonly vehicleKey: string;
    readonly target?: string;
    readonly peer?: string;
  }

  const optimisticByKey = new SvelteMap<string, OptimisticCommandEntry>();
  const submitSeqByCmdId = new SvelteMap<string, number>();
  const knownCommandTargetById = new SvelteMap<string, KnownCommandIdentity>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const seenCommandIdsByKey = new Map<string, Set<string>>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const latestResolvedSeqByKey = new Map<string, number>();
  const preemptByKey = new SvelteMap<string, PreemptionLatch>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const heldKeys = new Set<PadHoldKey>();
  let teleopTimer: ReturnType<typeof setInterval> | null = null;
  let leaseExpiryTimer: ReturnType<typeof setTimeout> | null = null;
  let confirmedLeaseDeadlinePerf: number | null = null;
  let inFlightRenewals: Array<{ seq: number; sentPerf: number }> = [];
  let timerRenewalsInFlight = 0;
  let timerGen = 0;
  let engageCounter = 0;
  let activeEntityId = $state<string | null>(null);
  let engagedEntityId = $state<string | null>(null);
  let engagedSession = $state<string | null>(null);
  let teleopSeq = 0;
  let lastFreshnessContext: FleetFreshnessContext | undefined;
  let contextCollidingSysIdsCsv = $state("");

  const effectiveCollisionIndex = $derived.by<VehicleCollisionIndex>(() => {
    void telemetryStore.trackedLinkCount;
    const liveIndex = buildStoreVehicleCollisionIndex(skgStore, telemetryStore);
    if (contextCollidingSysIdsCsv.length === 0) {
      return liveIndex;
    }
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const mergedSysIds = new Set<number>(liveIndex.collidingSysIds);
    for (const part of contextCollidingSysIdsCsv.split(",")) {
      const n = Number(part);
      if (Number.isInteger(n) && n > 0) {
        mergedSysIds.add(n);
      }
    }
    return {
      collidingSysIds: mergedSysIds,
      collidingTitles: liveIndex.collidingTitles,
    };
  });

  function sysidFromVehicleKey(
    vkey: string,
    fallbackSysId?: number | null,
  ): number {
    return parseVehicleKey(vkey)?.sysid ?? fallbackSysId ?? 0;
  }

  function resolveScopeVehicleKey(
    sysidOrVehicleKey?: number | string,
  ): string | undefined {
    if (sysidOrVehicleKey === undefined) {
      return undefined;
    }
    if (typeof sysidOrVehicleKey === "number") {
      if (activeVehicleKey !== null && activeSysId === sysidOrVehicleKey) {
        return activeVehicleKey;
      }
      if (engagedVehicleKey !== null && engagedSysId === sysidOrVehicleKey) {
        return engagedVehicleKey;
      }
      return String(sysidOrVehicleKey);
    }
    const trimmed = sysidOrVehicleKey.trim();
    if (trimmed.length === 0) {
      return undefined;
    }
    if (trimmed.includes(".")) {
      return parseVehicleEntityId(trimmed)?.vehicleKey;
    }
    return parseVehicleKey(trimmed)?.vehicleKey;
  }

  function rememberCommandId(vkey: string, id: string): void {
    let seen = seenCommandIdsByKey.get(vkey);
    if (!seen) {
      // eslint-disable-next-line svelte/prefer-svelte-reactivity
      seen = new Set<string>();
      seenCommandIdsByKey.set(vkey, seen);
    }
    if (!seen.has(id) && seen.size >= 128) {
      const oldest = seen.values().next().value;
      if (oldest !== undefined) {
        seen.delete(oldest);
      }
    }
    seen.add(id);
  }

  function recordCommandSubmitSeq(id: string, seq: number): void {
    if (!submitSeqByCmdId.has(id) && submitSeqByCmdId.size >= 256) {
      const oldest = submitSeqByCmdId.keys().next().value;
      if (oldest !== undefined) {
        submitSeqByCmdId.delete(oldest);
      }
    }
    submitSeqByCmdId.set(id, seq);
  }

  function recordKnownCommandIdentity(
    id: string,
    identity: KnownCommandIdentity,
  ): void {
    if (!knownCommandTargetById.has(id) && knownCommandTargetById.size >= 256) {
      for (const candidateId of knownCommandTargetById.keys()) {
        let pinnedByOptimistic = false;
        for (const opt of optimisticByKey.values()) {
          if (opt.record.id === candidateId) {
            pinnedByOptimistic = true;
            break;
          }
        }
        if (!pinnedByOptimistic) {
          knownCommandTargetById.delete(candidateId);
          break;
        }
      }
    }
    knownCommandTargetById.set(id, identity);
  }

  function enrichGraphCommandRecord(
    record: VehicleCommandRecord,
    fallback?: KnownCommandIdentity | null,
  ): VehicleCommandRecord {
    const existingResolved = resolveCommandRecordEndpoint(record);
    if (
      existingResolved.vehicleKey !== null ||
      existingResolved.hasUnparseableScope
    ) {
      return record;
    }
    const known = knownCommandTargetById.get(record.id) ?? fallback ?? null;
    if (!known || known.sysid !== record.sysid) {
      return record;
    }
    return {
      ...record,
      vehicleKey: known.vehicleKey,
      ...(known.target !== undefined && record.target === undefined
        ? { target: known.target }
        : {}),
      ...(known.peer !== undefined && record.peer === undefined
        ? { peer: known.peer }
        : {}),
    };
  }

  function currentCommandExtractOptions(): ExtractLatestVehicleCommandOptions {
    return {
      collisionIndex: effectiveCollisionIndex,
      getTelemetryKeysForSysId: (s) =>
        getTelemetryVehicleKeysForSysId(telemetryStore, s),
      enrichRecord: (rec) => enrichGraphCommandRecord(rec),
    };
  }

  function resolveScopedGraphCommandForTarget(
    commandId: string,
    targetRef: string,
    fallbackIdentity?: KnownCommandIdentity | null,
  ): {
    readonly existsInGraph: boolean;
    readonly scopedRecord: VehicleCommandRecord | null;
  } {
    const matchingEntity = skgStore.entities.get(commandId);
    const rawGraphCmd = matchingEntity
      ? parseVehicleCommandEntity(matchingEntity)
      : null;
    if (!rawGraphCmd) {
      return { existsInGraph: false, scopedRecord: null };
    }
    const filter = resolveCommandFilterTarget(targetRef);
    if (!filter) {
      return { existsInGraph: true, scopedRecord: null };
    }
    const enriched = enrichGraphCommandRecord(rawGraphCmd, fallbackIdentity);
    const sysidCollides = effectiveCollisionIndex.collidingSysIds.has(
      filter.sysid,
    );
    if (!commandRecordMatchesFilter(enriched, filter, sysidCollides)) {
      return { existsInGraph: true, scopedRecord: null };
    }
    return { existsInGraph: true, scopedRecord: enriched };
  }

  function compareCandidateToOptimistic(
    candidate: VehicleCommandRecord,
    vkey: string,
    opt: OptimisticCommandEntry,
  ): number {
    if (candidate.id === opt.record.id) {
      return 0;
    }
    const optInst = parseCommandEntityInstance(opt.record.id);
    const candInst = parseCommandEntityInstance(candidate.id);
    if (
      optInst !== null &&
      candInst !== null &&
      candInst.nonce === optInst.nonce &&
      candInst.seq !== optInst.seq
    ) {
      return candInst.seq < optInst.seq ? -1 : 1;
    }
    if (
      candInst !== null &&
      (optInst === null || candInst.nonce !== optInst.nonce) &&
      opt.priorBootNonces.has(candInst.nonce)
    ) {
      return -1;
    }
    if (opt.priorGraphIds.has(candidate.id)) {
      return -1;
    }
    const candSubmitSeq = submitSeqByCmdId.get(candidate.id);
    if (candSubmitSeq !== undefined && candSubmitSeq !== opt.seq) {
      return candSubmitSeq < opt.seq ? -1 : 1;
    }
    if (
      inFlightSubmits.some(
        (entry) => entry.vkey === vkey && entry.seq < opt.seq,
      )
    ) {
      return -1;
    }
    return compareVehicleCommandRecords(candidate, opt.record);
  }

  function findNewerGraphCommand(
    vkey: string,
    targetRef: string,
    opt: OptimisticCommandEntry,
  ): VehicleCommandRecord | null {
    return extractLatestVehicleCommand(
      skgStore.entities.values(),
      targetRef,
      (rec) => compareCandidateToOptimistic(rec, vkey, opt) <= 0,
      currentCommandExtractOptions(),
    );
  }

  const skgLatestCommand = $derived.by<VehicleCommandRecord | null>(() => {
    const key = activeVehicleKey;
    const entityId = activeEntityId;
    if (key === null && entityId === null) {
      return null;
    }
    return extractLatestVehicleCommand(
      skgStore.entities.values(),
      entityId ?? key,
      undefined,
      currentCommandExtractOptions(),
    );
  });

  const latestCommand = $derived.by<VehicleCommandRecord | null>(() => {
    const key = activeVehicleKey;
    const entityId = activeEntityId;
    if (key === null) {
      return null;
    }
    const opt = optimisticByKey.get(key) ?? null;
    if (!opt) {
      return skgLatestCommand;
    }
    const newerGraphCmd = findNewerGraphCommand(key, entityId ?? key, opt);
    if (newerGraphCmd) {
      return newerGraphCmd;
    }

    const optFallbackIdentity: KnownCommandIdentity | null =
      isEndpointVehicleKey(key)
        ? {
            sysid: opt.record.sysid,
            vehicleKey: key,
            ...(opt.record.target !== undefined
              ? { target: opt.record.target }
              : {}),
            ...(opt.record.peer !== undefined ? { peer: opt.record.peer } : {}),
          }
        : null;
    const sameId = resolveScopedGraphCommandForTarget(
      opt.record.id,
      entityId ?? key,
      optFallbackIdentity,
    );
    if (sameId.existsInGraph && sameId.scopedRecord === null) {
      return extractLatestVehicleCommand(
        skgStore.entities.values(),
        entityId ?? key,
        (rec) => rec.id === opt.record.id,
        currentCommandExtractOptions(),
      );
    }
    const minGraphRank =
      opt.inferredRecord !== null
        ? Math.max(1, commandPhaseRank(opt.record.phase))
        : commandPhaseRank(opt.record.phase);

    if (
      sameId.scopedRecord !== null &&
      commandPhaseRank(sameId.scopedRecord.phase) >= minGraphRank
    ) {
      return sameId.scopedRecord;
    }

    return opt.inferredRecord ?? opt.record;
  });

  const preemptionLatch = $derived(
    activeVehicleKey !== null
      ? (preemptByKey.get(activeVehicleKey) ?? null)
      : null,
  );

  function clearLeaseExpiryTimer(): void {
    if (leaseExpiryTimer !== null) {
      clearTimeout(leaseExpiryTimer);
      leaseExpiryTimer = null;
    }
  }

  function stopTeleopTimer(): void {
    timerGen += 1;
    timerRenewalsInFlight = 0;
    clearLeaseExpiryTimer();
    if (teleopTimer !== null) {
      clearIntervalFn(teleopTimer);
      teleopTimer = null;
    }
  }

  let sessionAbortController: AbortController | null = null;

  function abortSessionRequests(): void {
    if (sessionAbortController !== null) {
      sessionAbortController.abort();
      sessionAbortController = null;
    }
  }

  function clearEngagedSessionLocal(): void {
    abortSessionRequests();
    stopTeleopTimer();
    engagedSysId = null;
    engagedVehicleKey = null;
    engagedEntityId = null;
    engagedSession = null;
    leaseAccepted = false;
    leaseConfirmed = false;
    renewalGraceActive = false;
    confirmedLeaseDeadlinePerf = null;
    inFlightRenewals = [];
    teleopSeq = 0;
    pointerReleaseRequiredAfterFallback = false;
    resetStickState();
  }

  function hasConfirmedLeaseForDispatch(nowPerf = perfNow()): boolean {
    return (
      leaseAccepted &&
      confirmedLeaseDeadlinePerf !== null &&
      nowPerf < confirmedLeaseDeadlinePerf
    );
  }

  function getPendingRenewalDeadlinePerf(): number | null {
    if (!leaseAccepted || confirmedLeaseDeadlinePerf === null) {
      return null;
    }
    let best: number | null = null;
    for (const entry of inFlightRenewals) {
      const cand = entry.sentPerf + leaseTtlMs;
      if (best === null || cand > best) {
        best = cand;
      }
    }
    return best;
  }

  function hasPendingRenewalWindow(nowPerf = perfNow()): boolean {
    const deadline = getPendingRenewalDeadlinePerf();
    return deadline !== null && nowPerf < deadline;
  }

  function hasSessionOrRenewalWindow(nowPerf = perfNow()): boolean {
    return (
      hasConfirmedLeaseForDispatch(nowPerf) || hasPendingRenewalWindow(nowPerf)
    );
  }

  function formatControllerTargetTag(
    sysid: number,
    vkey?: string | null,
    vehicle?: VehicleEntityState | null,
  ): string {
    const resolvedKey =
      vkey ?? engagedVehicleKey ?? activeVehicleKey ?? String(sysid);
    const resolvedVeh = resolveLiveVehicleForKey(resolvedKey, vehicle);
    const collisionIndex =
      lastFreshnessContext?.collisionIndex ??
      buildStoreVehicleCollisionIndex(skgStore, telemetryStore);
    return formatVehicleTargetTag(
      {
        id: resolvedVeh?.id,
        sysid,
        vehicleKey: resolvedKey,
        endpoint: resolvedVeh?.endpoint,
        title: resolvedVeh?.title,
      },
      collisionIndex,
    );
  }

  function expireConfirmedLeaseLocal(sysid: number, vkey?: string): void {
    const targetTag = formatControllerTargetTag(sysid, vkey);
    clearEngagedSessionLocal();
    lastError = `${targetTag} teleop lease expired — click Engage Teleop to resume`;
  }

  function scheduleLeaseExpiryTimer(
    vkey: string,
    sysid: number,
    session: string,
  ): void {
    clearLeaseExpiryTimer();
    if (
      engagedVehicleKey !== vkey ||
      engagedSession !== session ||
      !leaseAccepted ||
      confirmedLeaseDeadlinePerf === null
    ) {
      return;
    }
    const nowPerf = perfNow();
    if (nowPerf < confirmedLeaseDeadlinePerf) {
      leaseConfirmed = true;
      renewalGraceActive = false;
      recomputeKeyboardAxes();
      const delayMs = Math.max(0, confirmedLeaseDeadlinePerf - nowPerf);
      leaseExpiryTimer = setTimeout(() => {
        leaseExpiryTimer = null;
        scheduleLeaseExpiryTimer(vkey, sysid, session);
      }, delayMs);
      return;
    }
    leaseConfirmed = false;
    pointerDragging = false;
    const pendingDeadline = getPendingRenewalDeadlinePerf();
    if (pendingDeadline !== null && nowPerf < pendingDeadline) {
      renewalGraceActive = true;
      const delayMs = Math.max(0, pendingDeadline - nowPerf);
      leaseExpiryTimer = setTimeout(() => {
        leaseExpiryTimer = null;
        scheduleLeaseExpiryTimer(vkey, sysid, session);
      }, delayMs);
      return;
    }
    expireConfirmedLeaseLocal(sysid);
  }

  function resetStickState(): void {
    heldKeys.clear();
    if (pointerDragging) {
      pointerDragging = false;
    }
    if (padNormX !== 0) {
      padNormX = 0;
    }
    if (padNormY !== 0) {
      padNormY = 0;
    }
    if (axes.vx !== 0 || axes.vy !== 0 || axes.vz !== 0 || axes.yawRate !== 0) {
      axes = ZERO_TELEOP_AXES;
    }
  }

  function recomputeKeyboardAxes(): void {
    if (pointerDragging) {
      return;
    }
    const forward =
      (heldKeys.has("forward") ? 1 : 0) - (heldKeys.has("backward") ? 1 : 0);
    const strafe =
      (heldKeys.has("right") ? 1 : 0) - (heldKeys.has("left") ? 1 : 0);
    const yaw =
      (heldKeys.has("yaw_right") ? 1 : 0) - (heldKeys.has("yaw_left") ? 1 : 0);
    // In NED, negative Z is climb (up) and positive Z is descend (down).
    const vzSign =
      (heldKeys.has("descend") ? 1 : 0) - (heldKeys.has("climb") ? 1 : 0);

    padNormX = strafe;
    padNormY = forward;
    axes = {
      vx: roundAxis(forward * maxLinearMps),
      vy: roundAxis(strafe * maxLinearMps),
      vz: roundAxis(vzSign * maxVerticalMps),
      yawRate: roundAxis(yaw * maxYawRadS),
    };
  }

  function resolveLiveVehicleForKey(
    vkey: string,
    vehicle?: VehicleEntityState | null,
  ): VehicleEntityState | null {
    if (vehicle) {
      return vehicle;
    }
    if (activeVehicleKey === vkey && activeEntityId) {
      const found = skgStore.getCommandableVehicle(activeEntityId);
      if (found) {
        return found;
      }
    }
    if (engagedVehicleKey === vkey && engagedEntityId) {
      const found = skgStore.getCommandableVehicle(engagedEntityId);
      if (found) {
        return found;
      }
    }
    const byKey = skgStore.commandableVehicles.find(
      (v) => resolveVehicleKey(v) === vkey,
    );
    if (byKey) {
      return byKey;
    }
    if (!isEndpointVehicleKey(vkey)) {
      const sysid = sysidFromVehicleKey(vkey);
      const bySysId = skgStore.commandableVehicles.filter(
        (v) => v.sysid === sysid,
      );
      if (bySysId.length === 1) {
        return bySysId[0] ?? null;
      }
    }
    return null;
  }

  function resolveActiveSafety(
    vkey: string,
    vehicle?: VehicleEntityState | null,
  ): LiveActuationSafety | null {
    const resolvedVehicle = resolveLiveVehicleForKey(vkey, vehicle);
    if (!resolvedVehicle) {
      return null;
    }
    const currentNow = now();
    return resolveLiveActuationSafety(
      resolvedVehicle,
      telemetryStore,
      skgStore,
      lastFreshnessContext
        ? { ...lastFreshnessContext, nowMs: currentNow }
        : undefined,
      currentNow,
    );
  }

  function verifyEngagedVehicleLive(vkey: string, sysid: number): boolean {
    if (engagedVehicleKey !== vkey) {
      return false;
    }
    if (leaseAccepted && !hasSessionOrRenewalWindow()) {
      expireConfirmedLeaseLocal(sysid);
      return false;
    }
    const liveSafety = resolveActiveSafety(vkey);
    if (!liveSafety) {
      void disengageTeleop({ sendZero: true });
      return false;
    }
    syncActiveAttitudeState(vkey, liveSafety.hasAttitude, false);
    const gateReason = computeSigningMotionGateReasonForKey(vkey, liveSafety);
    if (gateReason !== null) {
      if (activeVehicleKey === vkey) {
        activeClockSyncLocked = liveSafety.clockSyncLocked;
      }
      lastError = signingMotionGateMessage(sysid, gateReason, vkey);
      void disengageTeleop({ sendZero: true });
      return false;
    }
    if (liveSafety.canEngageTeleop) {
      return true;
    }
    if (liveSafety.authority === "direct-crsf-override") {
      applyPreemptionEdge(
        vkey,
        sysid,
        "direct-crsf-override",
        "RC pilot override · ground station locked — click Engage Teleop after manual control returns (P1 DirectCrsfOverride)",
      );
    } else if (liveSafety.authority === "mcu-failsafe") {
      applyPreemptionEdge(
        vkey,
        sysid,
        "mcu-failsafe",
        "Vehicle failsafe active · manual control unavailable — click Engage Teleop after recovery (P4 McuFailsafe)",
        { linkTier: liveSafety.linkTier, linkLost: liveSafety.linkLost },
      );
    } else if (liveSafety.linkLost) {
      const liveTargetTag = formatControllerTargetTag(sysid, vkey);
      applyPreemptionEdge(
        vkey,
        sysid,
        "link-lost",
        `${liveTargetTag} link lost — teleop disengaged`,
      );
    } else if (
      liveSafety.isSupervisoryOnly ||
      !liveSafety.armed ||
      liveSafety.authority !== "companion-teleop"
    ) {
      clearEngagedSessionLocal();
    } else {
      const liveTargetTag = formatControllerTargetTag(sysid, vkey);
      lastError = `${liveTargetTag} telemetry is stale (${liveSafety.statusLabel}) — teleop disengaged`;
      void disengageTeleop({ sendZero: true });
    }
    return false;
  }

  function removeInFlightRenewal(seq: number): void {
    inFlightRenewals = inFlightRenewals.filter((entry) => entry.seq !== seq);
  }

  function dispatchTeleopNudge(
    vkey: string,
    sysid: number,
    engageFlag: boolean,
    engageMeta?: {
      observedMs: number | null;
      observationRev?: number;
      authorityIncarnation?: string;
      authorityEpoch?: number;
    },
    onSettledBeforeFollowup?: () => void,
  ): Promise<boolean> {
    if (engagedVehicleKey !== vkey || engagedSession === null) {
      return Promise.resolve(false);
    }
    const sentPerf = perfNow();
    if (!engageFlag) {
      if (!leaseAccepted || !verifyEngagedVehicleLive(vkey, sysid)) {
        return Promise.resolve(false);
      }
      if (!hasConfirmedLeaseForDispatch(sentPerf)) {
        return Promise.resolve(false);
      }
    }
    const session = engagedSession;
    teleopSeq += 1;
    const seq = teleopSeq;
    teleopPacketsSent += 1;
    let currentAxes = axes;
    let effectiveFrame: TeleopFrame = frame;
    if (effectiveFrame === "body-ned" && !activeHasAttitude) {
      const wasPointerDragging = pointerDragging;
      frame = "local-ned";
      effectiveFrame = "local-ned";
      if (wasPointerDragging) {
        pointerReleaseRequiredAfterFallback = true;
      }
      resetStickState();
      currentAxes = ZERO_TELEOP_AXES;
    }
    if (!engageFlag) {
      inFlightRenewals = [...inFlightRenewals, { seq, sentPerf }];
      scheduleLeaseExpiryTimer(vkey, sysid, session);
    }
    const signal = sessionAbortController?.signal;
    return client
      .submitTeleop(
        {
          sysid,
          ...(isEndpointVehicleKey(vkey) ? { vehicle_id: vkey } : {}),
          session,
          seq,
          frame: effectiveFrame,
          vx: currentAxes.vx,
          vy: currentAxes.vy,
          vz: currentAxes.vz,
          yaw_rate: currentAxes.yawRate,
          engage: engageFlag || undefined,
          ...(engageFlag &&
          engageMeta?.observedMs !== null &&
          engageMeta?.observedMs !== undefined
            ? { observed_ms: Math.trunc(engageMeta.observedMs) }
            : {}),
          ...(engageFlag &&
          engageMeta?.observationRev !== undefined &&
          engageMeta.observationRev > 0
            ? { observation_rev: engageMeta.observationRev }
            : {}),
          ...(engageFlag &&
          engageMeta?.authorityIncarnation !== undefined &&
          engageMeta.authorityIncarnation.length > 0
            ? { authority_incarnation: engageMeta.authorityIncarnation }
            : {}),
          ...(engageFlag && engageMeta?.authorityEpoch !== undefined
            ? { authority_epoch: engageMeta.authorityEpoch }
            : {}),
        },
        signal !== undefined ? { signal } : undefined,
      )
      .then(
        (res) => {
          onSettledBeforeFollowup?.();
          if (engagedSession === session && !engageFlag) {
            removeInFlightRenewal(seq);
          }
          if (!res.ok) {
            if (
              engagedSession !== session ||
              engagedVehicleKey !== vkey ||
              res.error.code === "teleop_seq_superseded"
            ) {
              if (engagedSession === session && engagedVehicleKey === vkey) {
                if (!hasSessionOrRenewalWindow()) {
                  expireConfirmedLeaseLocal(sysid);
                } else {
                  scheduleLeaseExpiryTimer(vkey, sysid, session);
                }
              }
              return false;
            }
            clearEngagedSessionLocal();
            lastError = res.error.message;
            if (
              res.error.code === "preemption_latched" ||
              res.error.code === "authority_not_teleop"
            ) {
              setPreemptionLatchBounded(vkey, {
                sysid,
                ...(isEndpointVehicleKey(vkey) ? { vehicleKey: vkey } : {}),
                source: "direct-crsf-override",
                message: res.error.message,
                latchedAtMs: now(),
              });
            }
            return false;
          }
          if (engagedSession !== session || engagedVehicleKey !== vkey) {
            return false;
          }
          if (!res.result.lease_active) {
            expireConfirmedLeaseLocal(sysid);
            return false;
          }
          if (!engageFlag && !leaseAccepted) {
            return false;
          }
          const candidateDeadline = sentPerf + leaseTtlMs;
          const nextDeadline =
            confirmedLeaseDeadlinePerf === null
              ? candidateDeadline
              : Math.max(confirmedLeaseDeadlinePerf, candidateDeadline);
          if (perfNow() >= nextDeadline && !hasPendingRenewalWindow()) {
            expireConfirmedLeaseLocal(sysid);
            return false;
          }
          if (perfNow() >= candidateDeadline) {
            scheduleLeaseExpiryTimer(vkey, sysid, session);
            return false;
          }
          if (engageFlag) {
            if (!verifyEngagedVehicleLive(vkey, sysid)) {
              return false;
            }
            confirmedLeaseDeadlinePerf = nextDeadline;
            leaseAccepted = true;
            startTeleopTimer(vkey, sysid);
            scheduleLeaseExpiryTimer(vkey, sysid, session);
            if (
              heldKeys.size > 0 ||
              nextDeadline - perfNow() <= teleopIntervalMs * 2
            ) {
              triggerConfirmedTimerRenewal(vkey, sysid);
            }
          } else {
            const wasUnconfirmed = !leaseConfirmed;
            confirmedLeaseDeadlinePerf = nextDeadline;
            scheduleLeaseExpiryTimer(vkey, sysid, session);
            if (
              wasUnconfirmed ||
              nextDeadline - perfNow() <= teleopIntervalMs * 2
            ) {
              triggerConfirmedTimerRenewal(vkey, sysid);
            }
          }
          return true;
        },
        (err: unknown) => {
          onSettledBeforeFollowup?.();
          if (engagedSession === session && !engageFlag) {
            removeInFlightRenewal(seq);
          }
          throw err;
        },
      );
  }

  function triggerConfirmedTimerRenewal(
    vkey: string,
    sysid: number,
    gen = timerGen,
  ): void {
    if (engagedVehicleKey !== vkey) {
      stopTeleopTimer();
      return;
    }
    if (!verifyEngagedVehicleLive(vkey, sysid)) {
      return;
    }
    if (!hasConfirmedLeaseForDispatch()) {
      return;
    }
    if (timerRenewalsInFlight >= 2) {
      return;
    }
    timerRenewalsInFlight += 1;
    let released = false;
    const releaseSlot = (): void => {
      if (released) {
        return;
      }
      released = true;
      if (timerGen === gen && timerRenewalsInFlight > 0) {
        timerRenewalsInFlight -= 1;
      }
    };
    void dispatchTeleopNudge(
      vkey,
      sysid,
      false,
      undefined,
      releaseSlot,
    ).finally(releaseSlot);
  }

  function startTeleopTimer(vkey: string, sysid: number): void {
    stopTeleopTimer();
    const gen = timerGen;
    teleopTimer = setIntervalFn(() => {
      triggerConfirmedTimerRenewal(vkey, sysid, gen);
    }, teleopIntervalMs);
  }

  function setPreemptionLatchBounded(
    vkey: string,
    latch: PreemptionLatch,
  ): void {
    if (!preemptByKey.has(vkey)) {
      while (preemptByKey.size >= MAX_TRACKED_VEHICLE_KEYS) {
        let victim: string | null = null;
        for (const k of preemptByKey.keys()) {
          if (k !== activeVehicleKey && k !== engagedVehicleKey) {
            victim = k;
            break;
          }
        }
        if (victim === null) {
          break;
        }
        preemptByKey.delete(victim);
      }
    }
    preemptByKey.set(vkey, latch);
  }

  function applyPreemptionEdge(
    vkey: string,
    sysid: number,
    source: ControlAuthority | "link-lost",
    message: string,
    p4Snapshot?: { readonly linkTier: LinkTier; readonly linkLost: boolean },
  ): void {
    const startPerf = perfNow();
    const wasEngaged = engagedVehicleKey === vkey;
    let mutated = false;
    if (wasEngaged) {
      clearEngagedSessionLocal();
      mutated = true;
    } else if (activeVehicleKey === vkey) {
      resetStickState();
    }
    if (wasEngaged || source !== "link-lost") {
      const existing = preemptByKey.get(vkey);
      if (!existing || existing.source !== source || wasEngaged) {
        setPreemptionLatchBounded(vkey, {
          sysid,
          ...(isEndpointVehicleKey(vkey) ? { vehicleKey: vkey } : {}),
          source,
          message,
          latchedAtMs: now(),
        });
        mutated = true;
      }
    }
    const existingOpt = optimisticByKey.get(vkey);
    const isExemptNonLossP4Disarm =
      source === "mcu-failsafe" &&
      p4Snapshot !== undefined &&
      !p4Snapshot.linkLost &&
      existingOpt?.record.action === "disarm" &&
      p4Snapshot.linkTier === "sitl-local";
    if (
      existingOpt &&
      existingOpt.record.phase === "pending" &&
      existingOpt.inferredRecord === null &&
      !isExemptNonLossP4Disarm
    ) {
      const targetRef =
        activeVehicleKey === vkey && activeEntityId ? activeEntityId : vkey;
      const optFallbackIdentity: KnownCommandIdentity | null =
        isEndpointVehicleKey(vkey)
          ? {
              sysid: existingOpt.record.sysid,
              vehicleKey: vkey,
              ...(existingOpt.record.target !== undefined
                ? { target: existingOpt.record.target }
                : {}),
              ...(existingOpt.record.peer !== undefined
                ? { peer: existingOpt.record.peer }
                : {}),
            }
          : null;
      const sameId = resolveScopedGraphCommandForTarget(
        existingOpt.record.id,
        targetRef,
        optFallbackIdentity,
      );
      const supersededByNewer =
        findNewerGraphCommand(vkey, targetRef, existingOpt) !== null;
      if (
        !supersededByNewer &&
        (!sameId.existsInGraph ||
          (sameId.scopedRecord !== null &&
            sameId.scopedRecord.phase === "pending"))
      ) {
        optimisticByKey.set(vkey, {
          ...existingOpt,
          inferredRecord: {
            ...existingOpt.record,
            phase: "preempted",
            detail: message,
            updatedMs: now(),
          },
        });
        mutated = true;
      }
    }
    if (mutated || lastPreemptLatencyMs === null) {
      lastPreemptLatencyMs = Math.max(0, perfNow() - startPerf);
    }
  }

  function statusScopeKey(vkey?: string): StatusScopeKey {
    return vkey !== undefined ? `key:${vkey}` : "global";
  }

  function stopHoldoffCountdownTimer(): void {
    if (holdoffCountdownTimer !== null) {
      clearIntervalFn(holdoffCountdownTimer);
      holdoffCountdownTimer = null;
    }
  }

  function clearStatusRetryTimerForScope(scope: StatusScopeKey): void {
    const existing = statusRetryTimersByScope.get(scope);
    if (existing !== undefined) {
      clearTimeout(existing);
      statusRetryTimersByScope.delete(scope);
    }
  }

  function clearAllStatusRetryTimers(): void {
    for (const timer of statusRetryTimersByScope.values()) {
      clearTimeout(timer);
    }
    statusRetryTimersByScope.clear();
  }

  function allocateOrReadStatusGeneration(scope: StatusScopeKey): number {
    const existing = statusGenByScope.get(scope);
    if (existing !== undefined) {
      return existing;
    }
    statusFenceCounter += 1;
    statusGenByScope.set(scope, statusFenceCounter);
    return statusFenceCounter;
  }

  function bumpStatusGeneration(scope: StatusScopeKey): number {
    statusFenceCounter += 1;
    statusGenByScope.set(scope, statusFenceCounter);
    return statusFenceCounter;
  }

  function retireStatusScope(scope: StatusScopeKey): void {
    statusFenceCounter += 1;
    clearStatusRetryTimerForScope(scope);
    statusInFlightGenByScope.delete(scope);
    statusGenByScope.delete(scope);
  }

  function matchStatusVehicleForKey(
    validVehicles: readonly ControlVehicleStatusWire[],
    targetKey: string,
    fallbackSysId?: number,
  ): ControlVehicleStatusWire | null {
    if (isEndpointVehicleKey(targetKey)) {
      for (const cand of validVehicles) {
        const candKey = extractStatusVehicleWireKey(cand);
        if (candKey !== null && candKey === targetKey) {
          return cand;
        }
      }
      if (fallbackSysId !== undefined) {
        const unkeyedMatches = validVehicles.filter(
          (cand) =>
            extractStatusVehicleWireKey(cand) === null &&
            cand.sysid === fallbackSysId,
        );
        if (unkeyedMatches.length === 1) {
          return unkeyedMatches[0] ?? null;
        }
      }
      return null;
    }
    if (fallbackSysId !== undefined) {
      const sysidMatches = validVehicles.filter(
        (cand) => cand.sysid === fallbackSysId,
      );
      if (sysidMatches.length === 1) {
        return sysidMatches[0] ?? null;
      }
    }
    return null;
  }

  function computeSigningMotionGateReasonForKey(
    vkey: string,
    liveSafety: LiveActuationSafety | null,
  ): SigningMotionGateReason | null {
    if (typeof client.getStatus !== "function") {
      return null;
    }
    if (!signingStatusKnown) {
      return "status_pending";
    }
    if (!signingActive) {
      return null;
    }
    const entry = vehicleSigningStatusByKey.get(vkey);
    if (!entry) {
      return "status_pending";
    }
    if (Math.max(0, Math.ceil(entry.holdoffDeadlinePerf - perfNow())) > 0) {
      return "warmup_holdoff";
    }
    const liveClockLocked = liveSafety
      ? liveSafety.clockSyncLocked
      : activeVehicleKey === vkey
        ? activeClockSyncLocked
        : false;
    if (!entry.clockSyncLocked || !liveClockLocked) {
      return "clock_sync_unlocked";
    }
    return null;
  }

  function holdoffRemainingMsForKeyAt(
    vkey: string | null,
    nowPerf: number,
  ): number {
    if (!signingActive || vkey === null) {
      return 0;
    }
    const entry = vehicleSigningStatusByKey.get(vkey);
    if (!entry) {
      return 0;
    }
    return Math.max(0, Math.ceil(entry.holdoffDeadlinePerf - nowPerf));
  }

  function activeHoldoffRemainingMsAt(nowPerf: number): number {
    return holdoffRemainingMsForKeyAt(activeVehicleKey, nowPerf);
  }

  function syncHoldoffCountdownTimer(): void {
    if (disposed || !signingActive || activeVehicleKey === null) {
      stopHoldoffCountdownTimer();
      return;
    }
    const curPerf = perfNow();
    holdoffTickPerf = curPerf;
    if (activeHoldoffRemainingMsAt(curPerf) <= 0) {
      stopHoldoffCountdownTimer();
      return;
    }
    if (holdoffCountdownTimer === null) {
      holdoffCountdownTimer = setIntervalFn(() => {
        if (disposed) {
          stopHoldoffCountdownTimer();
          return;
        }
        const tickPerf = perfNow();
        holdoffTickPerf = tickPerf;
        if (activeHoldoffRemainingMsAt(tickPerf) <= 0) {
          stopHoldoffCountdownTimer();
        }
      }, SIGNING_COUNTDOWN_TICK_MS);
    }
  }

  function scheduleStatusRetry(vkey?: string): void {
    if (disposed || typeof client.getStatus !== "function") {
      return;
    }
    const scope = statusScopeKey(vkey);
    clearStatusRetryTimerForScope(scope);
    const timer = setTimeout(() => {
      statusRetryTimersByScope.delete(scope);
      if (disposed) {
        return;
      }
      if (
        vkey !== undefined &&
        activeVehicleKey !== null &&
        activeVehicleKey !== vkey
      ) {
        return;
      }
      const targetKey = vkey ?? activeVehicleKey ?? undefined;
      void startSigningStatusRead(targetKey);
    }, SIGNING_STATUS_RETRY_MS);
    statusRetryTimersByScope.set(scope, timer);
  }

  function isSigningStatusPendingForActive(): boolean {
    if (typeof client.getStatus !== "function") {
      return false;
    }
    if (!signingStatusKnown) {
      return true;
    }
    if (!signingActive || activeVehicleKey === null) {
      return false;
    }
    return !vehicleSigningStatusByKey.has(activeVehicleKey);
  }

  function computeSigningMotionGateReason(): SigningMotionGateReason | null {
    if (typeof client.getStatus !== "function") {
      return null;
    }
    if (!signingStatusKnown) {
      return "status_pending";
    }
    if (!signingActive || activeVehicleKey === null) {
      return null;
    }
    const entry = vehicleSigningStatusByKey.get(activeVehicleKey);
    if (!entry) {
      return "status_pending";
    }
    if (activeHoldoffRemainingMsAt(holdoffTickPerf) > 0) {
      return "warmup_holdoff";
    }
    if (!entry.clockSyncLocked || !activeClockSyncLocked) {
      return "clock_sync_unlocked";
    }
    return null;
  }

  function formatSigningAvailabilityClause(
    enabledLabels: readonly string[],
  ): string {
    if (enabledLabels.length === 0) {
      return "discrete commands locked";
    }
    if (enabledLabels.length === 1) {
      return `${enabledLabels[0]} remains available`;
    }
    if (enabledLabels.length === 2) {
      return `${enabledLabels[0]} and ${enabledLabels[1]} remain available`;
    }
    return `${enabledLabels.join(", ")} remain available`;
  }

  function signingMotionGateMessage(
    sysid: number,
    reason: SigningMotionGateReason,
    vkey?: string,
  ): string {
    const resolvedKey = vkey ?? activeVehicleKey ?? String(sysid);
    const targetTag = formatControllerTargetTag(sysid, resolvedKey);
    const liveSafety = resolveActiveSafety(resolvedKey);
    const keySubmittingAction = getSubmittingActionForKey(resolvedKey);
    const keyCommandPending =
      hasSubmittingActionForKey(resolvedKey) ||
      (resolvedKey === activeVehicleKey && latestCommand?.phase === "pending");
    const enabledLabels = liveSafety
      ? deriveControlButtonEnablement({
          linkTier: liveSafety.linkTier,
          canIssueStandardCommand: liveSafety.canIssueStandardCommand,
          canEmergencyDisarm: liveSafety.canEmergencyDisarm,
          authorityPreempted: liveSafety.isHardwarePreempted,
          armed: liveSafety.armed,
          isCommandPending: keyCommandPending,
          submittingAction: keySubmittingAction,
          signingMotionBlocked: true,
        }).enabledLabels
      : [];
    const availability = formatSigningAvailabilityClause(enabledLabels);
    switch (reason) {
      case "status_pending":
        return `${targetTag} awaiting current signing warmup status (${availability})`;
      case "warmup_holdoff": {
        const remSec = (
          holdoffRemainingMsForKeyAt(resolvedKey, perfNow()) / 1000
        ).toFixed(1);
        return `${targetTag} signed post-connect warmup active (${remSec}s remaining; ${availability})`;
      }
      case "clock_sync_unlocked":
        return `${targetTag} clock sync is unlocked — signed start, mode, and velocity commands are blocked (${availability})`;
    }
  }

  function isValidControlStatusVehicle(
    v: unknown,
  ): v is ControlVehicleStatusWire {
    if (!isRecord(v)) {
      return false;
    }
    return (
      typeof v.sysid === "number" &&
      Number.isInteger(v.sysid) &&
      v.sysid >= 1 &&
      v.sysid <= 254 &&
      typeof v.clock_sync_locked === "boolean" &&
      typeof v.link_lost === "boolean" &&
      typeof v.holdoff_remaining_ms === "number" &&
      Number.isFinite(v.holdoff_remaining_ms) &&
      v.holdoff_remaining_ms >= 0
    );
  }

  function extractStatusVehicleWireKey(
    v: ControlVehicleStatusWire,
  ): string | null {
    if (typeof v.vehicle_id === "string" && v.vehicle_id.length > 0) {
      const parsed = parseVehicleKey(v.vehicle_id);
      if (parsed !== null) {
        return parsed.vehicleKey;
      }
    }
    if (typeof v.entity_id === "string" && v.entity_id.length > 0) {
      const parsed = parseVehicleEntityId(v.entity_id);
      if (parsed !== null) {
        return parsed.vehicleKey;
      }
    }
    if (typeof v.endpoint === "string" && v.endpoint.length > 0) {
      const fromEp = formatVehicleKey(v.endpoint, v.sysid);
      if (fromEp !== null) {
        return fromEp;
      }
    }
    return null;
  }

  async function startSigningStatusRead(vkey?: string): Promise<void> {
    if (disposed || typeof client.getStatus !== "function") {
      return;
    }
    const scope = statusScopeKey(vkey);
    const reqSysId =
      vkey !== undefined ? sysidFromVehicleKey(vkey, activeSysId) : undefined;
    const reqVehicleId =
      vkey !== undefined && isEndpointVehicleKey(vkey) ? vkey : undefined;
    const epoch = hostSessionEpoch;
    const gen = allocateOrReadStatusGeneration(scope);
    if (statusInFlightGenByScope.get(scope) === gen) {
      return;
    }
    clearStatusRetryTimerForScope(scope);
    statusInFlightGenByScope.set(scope, gen);

    let resp: ControlResponse<ControlStatusWireResult>;
    try {
      resp =
        reqVehicleId !== undefined
          ? await client.getStatus!(reqSysId, reqVehicleId)
          : await client.getStatus!(reqSysId);
    } catch {
      if (
        !disposed &&
        epoch === hostSessionEpoch &&
        statusInFlightGenByScope.get(scope) === gen
      ) {
        statusInFlightGenByScope.delete(scope);
      }
      if (
        !disposed &&
        epoch === hostSessionEpoch &&
        (signingActive || !signingStatusKnown) &&
        (vkey === undefined || activeVehicleKey === vkey)
      ) {
        if (vkey !== undefined) {
          vehicleSigningStatusByKey.delete(vkey);
        }
        scheduleStatusRetry(vkey);
      }
      return;
    }

    if (disposed || epoch !== hostSessionEpoch) {
      return;
    }
    const wasActiveInFlight = statusInFlightGenByScope.get(scope) === gen;
    if (wasActiveInFlight) {
      statusInFlightGenByScope.delete(scope);
    }
    const currentGen = statusGenByScope.get(scope);
    if (currentGen === undefined || gen !== currentGen) {
      if (
        wasActiveInFlight &&
        vkey !== undefined &&
        reqSysId !== undefined &&
        activeVehicleKey === vkey &&
        (signingActive || !signingStatusKnown) &&
        !telemetryStore.getLinkState(
          telemetryLookupKeyFromParts(vkey, reqSysId),
        )?.linkLost &&
        !statusInFlightGenByScope.has(scope) &&
        !statusRetryTimersByScope.has(scope)
      ) {
        void startSigningStatusRead(vkey);
      }
      return;
    }

    if (!resp.ok) {
      if (vkey !== undefined) {
        vehicleSigningStatusByKey.delete(vkey);
      }
      if (
        (signingActive || !signingStatusKnown) &&
        (vkey === undefined || activeVehicleKey === vkey)
      ) {
        scheduleStatusRetry(vkey);
      }
      return;
    }
    const rawResult = resp.result as unknown;
    if (
      !isRecord(rawResult) ||
      typeof rawResult.signing_active !== "boolean" ||
      !Array.isArray(rawResult.vehicles)
    ) {
      if (vkey !== undefined) {
        vehicleSigningStatusByKey.delete(vkey);
      }
      if (vkey === undefined || activeVehicleKey === vkey) {
        scheduleStatusRetry(vkey);
      }
      return;
    }

    const receivedAtPerf = perfNow();
    const nextSigningActive = rawResult.signing_active;
    if (!nextSigningActive) {
      signingStatusKnown = true;
      signingActive = false;
      vehicleSigningStatusByKey.clear();
      statusInFlightGenByScope.clear();
      clearAllStatusRetryTimers();
      stopHoldoffCountdownTimer();
      if (vkey !== undefined && activeVehicleKey !== vkey) {
        statusGenByScope.delete(scope);
      }
      return;
    }

    signingStatusKnown = true;
    signingActive = true;

    // An unfiltered startup/global read only establishes host signing_active without
    // overwriting or clearing per-vehicle status entries or pending requests.
    if (vkey === undefined) {
      let sawMalformed = false;
      for (const rawVehicle of rawResult.vehicles) {
        if (!isValidControlStatusVehicle(rawVehicle)) {
          sawMalformed = true;
        }
      }
      if (sawMalformed) {
        scheduleStatusRetry(undefined);
        return;
      }
      if (
        activeVehicleKey !== null &&
        activeSysId !== null &&
        !vehicleSigningStatusByKey.has(activeVehicleKey) &&
        !statusInFlightGenByScope.has(statusScopeKey(activeVehicleKey)) &&
        !statusRetryTimersByScope.has(statusScopeKey(activeVehicleKey)) &&
        !telemetryStore.getLinkState(
          telemetryLookupKeyFromParts(activeVehicleKey, activeSysId),
        )?.linkLost
      ) {
        void startSigningStatusRead(activeVehicleKey);
      }
      return;
    }

    const validVehicles: ControlVehicleStatusWire[] = [];
    for (const rawVehicle of rawResult.vehicles) {
      if (isValidControlStatusVehicle(rawVehicle)) {
        validVehicles.push(rawVehicle);
      }
    }

    const matchedVehicle = matchStatusVehicleForKey(
      validVehicles,
      vkey,
      reqSysId,
    );

    if (!matchedVehicle) {
      vehicleSigningStatusByKey.delete(vkey);
      if (activeVehicleKey === vkey) {
        scheduleStatusRetry(vkey);
      } else {
        statusGenByScope.delete(scope);
      }
      syncHoldoffCountdownTimer();
      return;
    }

    const hostClockLocked =
      matchedVehicle.clock_sync_locked && !matchedVehicle.link_lost;
    vehicleSigningStatusByKey.set(vkey, {
      holdoffDeadlinePerf: receivedAtPerf + matchedVehicle.holdoff_remaining_ms,
      clockSyncLocked: hostClockLocked,
    });
    if (
      !hostClockLocked &&
      !matchedVehicle.link_lost &&
      activeVehicleKey === vkey
    ) {
      scheduleStatusRetry(vkey);
    }
    syncHoldoffCountdownTimer();
  }

  async function refreshSigningStatus(
    sysidOrVehicleKey?: number | string,
  ): Promise<void> {
    if (disposed || typeof client.getStatus !== "function") {
      return;
    }
    const vkey = resolveScopeVehicleKey(sysidOrVehicleKey);
    const scope = statusScopeKey(vkey);
    clearStatusRetryTimerForScope(scope);
    bumpStatusGeneration(scope);
    await startSigningStatusRead(vkey);
  }

  function invalidateSigningStatusForKey(
    vkey: string,
    clearInFlight = false,
  ): void {
    if (typeof client.getStatus !== "function") {
      return;
    }
    const scope = statusScopeKey(vkey);
    vehicleSigningStatusByKey.delete(vkey);
    if (clearInFlight) {
      retireStatusScope(scope);
      return;
    }
    clearStatusRetryTimerForScope(scope);
    if (
      statusInFlightGenByScope.has(scope) ||
      statusGenByScope.has(scope) ||
      activeVehicleKey === vkey
    ) {
      bumpStatusGeneration(scope);
    }
  }

  function retireControllerKey(evictedKey: string): void {
    if (activeVehicleKey === evictedKey || engagedVehicleKey === evictedKey) {
      return;
    }
    const scope = statusScopeKey(evictedKey);
    retireStatusScope(scope);
    vehicleSigningStatusByKey.delete(evictedKey);
    preemptByKey.delete(evictedKey);
    if (!inFlightSubmits.some((entry) => entry.vkey === evictedKey)) {
      optimisticByKey.delete(evictedKey);
      seenCommandIdsByKey.delete(evictedKey);
      latestResolvedSeqByKey.delete(evictedKey);
      for (const [cmdId, known] of knownCommandTargetById.entries()) {
        if (known.vehicleKey === evictedKey) {
          knownCommandTargetById.delete(cmdId);
        }
      }
    }
  }

  function resetHostSigningSession(refetchKey?: string): void {
    if (typeof client.getStatus !== "function") {
      return;
    }
    hostSessionEpoch += 1;
    statusFenceCounter += 1;
    clearAllStatusRetryTimers();
    statusInFlightGenByScope.clear();
    statusGenByScope.clear();
    stopHoldoffCountdownTimer();
    signingStatusKnown = false;
    signingActive = false;
    vehicleSigningStatusByKey.clear();
    if (refetchKey !== undefined) {
      void startSigningStatusRead(refetchKey);
    } else {
      void startSigningStatusRead();
    }
  }

  if (typeof client.getStatus === "function") {
    void startSigningStatusRead();
  }

  const unsubscribeFeedReset =
    telemetryStore.onFeedReset?.(() => {
      resetHostSigningSession(activeVehicleKey ?? undefined);
    }) ?? null;

  const unsubscribeEvicted =
    telemetryStore.onVehicleEvicted?.((evictedKey) => {
      retireControllerKey(evictedKey);
    }) ?? null;

  function resolveControllerEventVehicleKeys(
    ev: TransitionEvent,
  ): readonly string[] {
    const rawKey = resolveTransitionEventVehicleKey(ev);
    if (isEndpointVehicleKey(rawKey)) {
      return [rawKey];
    }
    // eslint-disable-next-line svelte/prefer-svelte-reactivity
    const matchedKeys = new Set<string>();
    for (const v of skgStore.vehicles) {
      if (v.sysid === ev.sysid) {
        matchedKeys.add(resolveVehicleKey(v));
      }
    }
    if (activeVehicleKey !== null && activeSysId === ev.sysid) {
      matchedKeys.add(activeVehicleKey);
    }
    if (engagedVehicleKey !== null && engagedSysId === ev.sysid) {
      matchedKeys.add(engagedVehicleKey);
    }
    return matchedKeys.size > 0 ? Array.from(matchedKeys) : [rawKey];
  }

  function applyControllerTransitionForKey(
    ev: TransitionEvent,
    evKey: string,
  ): void {
    const evScope = statusScopeKey(evKey);
    // Update signing state first without returning early so base preemption
    // handlers run unchanged for every event on signed and unsigned links.
    if (typeof client.getStatus === "function") {
      if (ev.kind === "link_lost") {
        invalidateSigningStatusForKey(evKey, true);
      } else if (ev.kind === "link_restored") {
        invalidateSigningStatusForKey(evKey, false);
        if (signingActive || !signingStatusKnown) {
          void startSigningStatusRead(evKey);
        }
      } else if (!ev.flags.clock_sync_locked) {
        const existing = vehicleSigningStatusByKey.get(evKey);
        if (existing !== undefined) {
          vehicleSigningStatusByKey.set(evKey, {
            holdoffDeadlinePerf: existing.holdoffDeadlinePerf,
            clockSyncLocked: false,
          });
        }
        if (
          existing !== undefined ||
          statusInFlightGenByScope.has(evScope) ||
          statusGenByScope.has(evScope) ||
          activeVehicleKey === evKey
        ) {
          bumpStatusGeneration(evScope);
        }
        if (
          activeVehicleKey === evKey &&
          signingActive &&
          !statusInFlightGenByScope.has(evScope) &&
          !statusRetryTimersByScope.has(evScope)
        ) {
          scheduleStatusRetry(evKey);
        }
      }
    }
    if (activeVehicleKey === evKey) {
      const liveSafety = resolveActiveSafety(evKey);
      activeClockSyncLocked = liveSafety
        ? liveSafety.clockSyncLocked
        : ev.flags.clock_sync_locked;
    }

    if (ev.kind === "link_lost") {
      const evTargetTag = formatControllerTargetTag(ev.sysid, evKey);
      applyPreemptionEdge(
        evKey,
        ev.sysid,
        "link-lost",
        `${evTargetTag} link lost — teleop disengaged`,
      );
      return;
    }
    if (ev.authority === "direct-crsf-override") {
      applyPreemptionEdge(
        evKey,
        ev.sysid,
        "direct-crsf-override",
        "RC pilot override · ground station locked — click Engage Teleop after manual control returns (P1 DirectCrsfOverride)",
      );
      return;
    }
    if (ev.authority === "mcu-failsafe") {
      applyPreemptionEdge(
        evKey,
        ev.sysid,
        "mcu-failsafe",
        "Vehicle failsafe active · manual control unavailable — click Engage Teleop after recovery (P4 McuFailsafe)",
        { linkTier: ev.link_tier, linkLost: false },
      );
      return;
    }
    if (
      engagedVehicleKey === evKey &&
      (ev.link_tier === "mesh-supervisory" ||
        !ev.armed ||
        ev.authority !== "companion-teleop")
    ) {
      clearEngagedSessionLocal();
    }

    if (engagedVehicleKey === evKey && signingActive) {
      if (ev.kind === "link_restored") {
        lastError = signingMotionGateMessage(ev.sysid, "status_pending", evKey);
        void disengageTeleop({ sendZero: true });
      } else if (!ev.flags.clock_sync_locked) {
        const evTargetTag = formatControllerTargetTag(ev.sysid, evKey);
        lastError = `${evTargetTag} clock sync unlocked — teleop disengaged`;
        void disengageTeleop({ sendZero: true });
      }
    }
  }

  const unsubscribeTransitions =
    telemetryStore.onTransitionEvent?.((ev) => {
      for (const evKey of resolveControllerEventVehicleKeys(ev)) {
        applyControllerTransitionForKey(ev, evKey);
      }
    }) ?? null;

  function syncActiveAttitudeState(
    vkey: string,
    hasAttitude: boolean,
    dispatchZeroOnFallback: boolean,
  ): void {
    if (activeVehicleKey !== vkey) {
      return;
    }
    if (activeHasAttitude !== hasAttitude) {
      activeHasAttitude = hasAttitude;
    }
    if (!hasAttitude && frame === "body-ned") {
      const wasPointerDragging = pointerDragging;
      frame = "local-ned";
      if (wasPointerDragging) {
        pointerReleaseRequiredAfterFallback = true;
      }
      if (dispatchZeroOnFallback) {
        clearHeldMovement();
      } else {
        resetStickState();
      }
    }
  }

  const unsubscribeKinematics =
    telemetryStore.onKinematicsAccepted((kin) => {
      if (
        activeVehicleKey === null ||
        activeSysId === null ||
        kin.sysid !== activeSysId
      ) {
        return;
      }
      if (isEndpointVehicleKey(activeVehicleKey)) {
        const kinKey =
          (typeof kin.vehicle_key === "string" && kin.vehicle_key.length > 0
            ? kin.vehicle_key
            : undefined) ??
          (typeof kin.endpoint === "string" && kin.endpoint.length > 0
            ? (formatVehicleKey(kin.endpoint, kin.sysid) ?? undefined)
            : undefined);
        if (kinKey !== undefined && kinKey !== activeVehicleKey) {
          return;
        }
      }
      const liveSafety = resolveActiveSafety(activeVehicleKey);
      const hasAttitude = liveSafety
        ? liveSafety.hasAttitude
        : (telemetryStore.getKinematics(
            telemetryLookupKeyFromParts(activeVehicleKey, kin.sysid),
          )?.has_attitude ?? false);
      syncActiveAttitudeState(activeVehicleKey, hasAttitude, true);
    }) ?? null;

  async function sendStopRelease(
    vkey: string,
    sysid: number,
    session?: string,
    seq?: number,
  ): Promise<void> {
    teleopPacketsSent += 1;
    await client.submitTeleop({
      sysid,
      ...(isEndpointVehicleKey(vkey) ? { vehicle_id: vkey } : {}),
      ...(session !== undefined ? { session } : {}),
      ...(seq !== undefined ? { seq } : {}),
      frame,
      vx: 0,
      vy: 0,
      vz: 0,
      yaw_rate: 0,
      stop: true,
    });
  }

  async function disengageTeleop(
    opts: DisengageTeleopOptions = {},
  ): Promise<void> {
    const sendZero = opts.sendZero ?? true;
    if (opts.session !== undefined) {
      const targetSession = opts.session;
      if (targetSession === null) {
        return;
      }
      const targetKey =
        opts.vehicleKey ??
        engagedVehicleKey ??
        activeVehicleKey ??
        (opts.sysid !== undefined ? String(opts.sysid) : null);
      const targetSysId =
        opts.sysid ??
        engagedSysId ??
        activeSysId ??
        (targetKey !== null ? sysidFromVehicleKey(targetKey) : null);
      if (
        engagedSession === targetSession &&
        (opts.vehicleKey !== undefined
          ? engagedVehicleKey === opts.vehicleKey
          : opts.sysid === undefined || engagedSysId === opts.sysid)
      ) {
        const stopSeq = teleopSeq + 1;
        clearEngagedSessionLocal();
        if (targetKey !== null && targetSysId !== null && sendZero) {
          await sendStopRelease(targetKey, targetSysId, targetSession, stopSeq);
        }
        return;
      }
      if (targetKey !== null && targetSysId !== null && sendZero) {
        await sendStopRelease(targetKey, targetSysId, targetSession);
      }
      return;
    }
    const prevKey = engagedVehicleKey;
    const prevSysId = engagedSysId;
    const prevSession = engagedSession ?? undefined;
    const stopSeq = prevSession !== undefined ? teleopSeq + 1 : undefined;
    clearEngagedSessionLocal();
    if (prevKey !== null && prevSysId !== null && sendZero) {
      await sendStopRelease(prevKey, prevSysId, prevSession, stopSeq);
    }
  }

  function reconcileVehicle(
    vehicle: VehicleEntityState | null,
    freshnessContext?: FleetFreshnessContext,
  ): LiveActuationSafety | null {
    lastFreshnessContext = freshnessContext;
    const nextCtxSysIdsCsv = freshnessContext?.collisionIndex
      ? Array.from(freshnessContext.collisionIndex.collidingSysIds)
          .sort((a, b) => a - b)
          .join(",")
      : "";
    untrack(() => {
      if (contextCollidingSysIdsCsv !== nextCtxSysIdsCsv) {
        contextCollidingSysIdsCsv = nextCtxSysIdsCsv;
      }
    });
    if (!vehicle || vehicle.poisoned) {
      untrack(() => {
        const prevEngagedKey = engagedVehicleKey;
        if (activeSysId !== null) {
          activeSysId = null;
        }
        if (activeVehicleKey !== null) {
          activeVehicleKey = null;
        }
        activeEntityId = null;
        activeHasAttitude = false;
        if (frame === "body-ned") {
          frame = "local-ned";
        }
        if (prevEngagedKey !== null) {
          void disengageTeleop({ sendZero: true });
        } else {
          resetStickState();
        }
      });
      return null;
    }

    const vkey = resolveVehicleKey(vehicle);
    const safety = resolveLiveActuationSafety(
      vehicle,
      telemetryStore,
      skgStore,
      freshnessContext,
      now(),
    );

    untrack(() => {
      const prevKey = activeVehicleKey;
      const keyChanged = activeVehicleKey !== vkey;
      const telemetryReconnected =
        telemetryStore.reconnectCount !== lastTelemetryReconnectCount;
      const skgReconnected =
        lastSkgStatus !== "connected" && skgStore.status === "connected";
      const linkRestoredEdge =
        !keyChanged && lastActiveLinkLost && !safety.linkLost;
      lastTelemetryReconnectCount = telemetryStore.reconnectCount;
      lastSkgStatus = skgStore.status;
      lastActiveLinkLost = safety.linkLost;

      if (keyChanged) {
        const prevEngagedKey = engagedVehicleKey;
        activeSysId = vehicle.sysid;
        activeVehicleKey = vkey;
        lastError = null;
        if (prevEngagedKey !== null && prevEngagedKey !== vkey) {
          void disengageTeleop({ sendZero: true });
        }
      }
      activeEntityId = vehicle.id;
      activeClockSyncLocked = safety.clockSyncLocked;
      syncActiveAttitudeState(vkey, safety.hasAttitude, true);

      if (typeof client.getStatus === "function") {
        const scope = statusScopeKey(vkey);
        const entry = vehicleSigningStatusByKey.get(vkey);
        const hasOutstanding =
          statusInFlightGenByScope.has(scope) ||
          statusRetryTimersByScope.has(scope);
        if (telemetryReconnected || skgReconnected) {
          resetHostSigningSession(vkey);
        } else if (keyChanged || prevKey === null) {
          invalidateSigningStatusForKey(vkey, false);
          if (!safety.linkLost && (signingActive || !signingStatusKnown)) {
            void startSigningStatusRead(vkey);
          } else {
            syncHoldoffCountdownTimer();
          }
        } else if (linkRestoredEdge) {
          // If onTransitionEvent(link_restored) already invalidated the entry
          // and started a read or retry, do not bump generation or supersede it.
          if (entry !== undefined || !hasOutstanding) {
            invalidateSigningStatusForKey(vkey, false);
            if (signingActive || !signingStatusKnown) {
              void startSigningStatusRead(vkey);
            } else {
              syncHoldoffCountdownTimer();
            }
          } else {
            syncHoldoffCountdownTimer();
          }
        } else if (
          signingActive &&
          !safety.linkLost &&
          !hasOutstanding &&
          (!entry || !entry.clockSyncLocked)
        ) {
          void startSigningStatusRead(vkey);
        } else {
          syncHoldoffCountdownTimer();
        }
      }

      const recTargetTag = formatControllerTargetTag(
        vehicle.sysid,
        vkey,
        vehicle,
      );
      if (safety.authority === "direct-crsf-override") {
        applyPreemptionEdge(
          vkey,
          vehicle.sysid,
          "direct-crsf-override",
          "RC pilot override · ground station locked — click Engage Teleop after manual control returns (P1 DirectCrsfOverride)",
        );
      } else if (safety.authority === "mcu-failsafe") {
        applyPreemptionEdge(
          vkey,
          vehicle.sysid,
          "mcu-failsafe",
          "Vehicle failsafe active · manual control unavailable — click Engage Teleop after recovery (P4 McuFailsafe)",
          { linkTier: safety.linkTier, linkLost: safety.linkLost },
        );
      } else if (safety.linkLost && engagedVehicleKey === vkey) {
        applyPreemptionEdge(
          vkey,
          vehicle.sysid,
          "link-lost",
          `${recTargetTag} link lost — teleop disengaged`,
        );
      } else if (
        engagedVehicleKey === vkey &&
        (safety.isSupervisoryOnly ||
          !safety.armed ||
          safety.authority !== "companion-teleop")
      ) {
        clearEngagedSessionLocal();
      } else if (engagedVehicleKey === vkey && !safety.fresh) {
        lastError = `${recTargetTag} telemetry is stale (${safety.statusLabel}) — teleop disengaged`;
        void disengageTeleop({ sendZero: true });
      } else if (engagedVehicleKey === vkey) {
        const reconcileGateReason = computeSigningMotionGateReasonForKey(
          vkey,
          safety,
        );
        if (reconcileGateReason !== null) {
          lastError = signingMotionGateMessage(
            vehicle.sysid,
            reconcileGateReason,
            vkey,
          );
          void disengageTeleop({ sendZero: true });
        } else if (leaseAccepted && !hasSessionOrRenewalWindow()) {
          expireConfirmedLeaseLocal(vehicle.sysid, vkey);
        }
      }
    });

    return safety;
  }

  async function engageTeleop(
    vehicle: VehicleEntityState | null,
    freshnessContext?: FleetFreshnessContext,
  ): Promise<boolean> {
    if (!vehicle || vehicle.poisoned) {
      lastError = "Selected entity is not a commandable UXS vehicle";
      return false;
    }
    const vkey = resolveVehicleKey(vehicle);
    const safety = reconcileVehicle(vehicle, freshnessContext);
    const targetTag = formatControllerTargetTag(vehicle.sysid, vkey, vehicle);
    if (!safety || !safety.canEngageTeleop) {
      const authView = formatAuthorityBadge(
        safety?.authority ?? vehicle.authority,
      );
      lastError = safety?.isSupervisoryOnly
        ? "Continuous #84 velocity teleop is disabled on mesh-supervisory links"
        : safety?.linkLost
          ? `${targetTag} link is silent (LINK LOST)`
          : safety && !safety.fresh
            ? `${targetTag} telemetry is stale (${safety.statusLabel})`
            : !safety?.armed
              ? `${targetTag} must be ARMED before engaging velocity teleop`
              : `${targetTag} authority is ${authView.label} (${authView.protocolLabel}; manual mode required)`;
      return false;
    }
    const gateReason = computeSigningMotionGateReason();
    if (gateReason !== null) {
      lastError = signingMotionGateMessage(vehicle.sysid, gateReason, vkey);
      return false;
    }

    abortSessionRequests();
    stopTeleopTimer();
    sessionAbortController =
      typeof AbortController === "function" ? new AbortController() : null;
    lastError = null;
    preemptByKey.delete(vkey);
    engageCounter += 1;
    const session = `s${vehicle.sysid}-e${engageCounter}-${now()}`;
    activeSysId = vehicle.sysid;
    activeVehicleKey = vkey;
    activeEntityId = vehicle.id;
    engagedSysId = vehicle.sysid;
    engagedVehicleKey = vkey;
    engagedEntityId = vehicle.id;
    engagedSession = session;
    leaseAccepted = false;
    leaseConfirmed = false;
    renewalGraceActive = false;
    confirmedLeaseDeadlinePerf = null;
    inFlightRenewals = [];
    teleopSeq = 0;
    pointerReleaseRequiredAfterFallback = false;
    resetStickState();

    const ok = await dispatchTeleopNudge(vkey, vehicle.sysid, true, {
      observedMs: safety.stateObservedMs,
      observationRev: safety.observationRev,
      authorityIncarnation: safety.authorityIncarnation,
      authorityEpoch: safety.authorityEpoch,
    });
    if (!ok || engagedVehicleKey !== vkey || engagedSession !== session) {
      if (engagedVehicleKey === vkey && engagedSession === session) {
        clearEngagedSessionLocal();
      }
      return false;
    }
    return true;
  }

  function setPadVector(normX: number, normY: number, dragging: boolean): void {
    if (
      engagedVehicleKey === null ||
      engagedSysId === null ||
      engagedVehicleKey !== activeVehicleKey ||
      !leaseAccepted
    ) {
      return;
    }
    if (!hasConfirmedLeaseForDispatch()) {
      if (!hasPendingRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
      }
      return;
    }
    if (dragging && pointerReleaseRequiredAfterFallback) {
      return;
    }
    if (!dragging) {
      pointerReleaseRequiredAfterFallback = false;
    }
    const clampedX = clampUnit(normX);
    const clampedY = clampUnit(normY);
    pointerDragging = dragging;
    padNormX = clampedX;
    padNormY = clampedY;
    axes = {
      vx: roundAxis(clampedY * maxLinearMps),
      vy: roundAxis(clampedX * maxLinearMps),
      vz: axes.vz,
      yawRate: axes.yawRate,
    };
  }

  function releasePadPointer(): void {
    pointerReleaseRequiredAfterFallback = false;
    if (!pointerDragging && padNormX === 0 && padNormY === 0) {
      return;
    }
    pointerDragging = false;
    padNormX = 0;
    padNormY = 0;
    if (heldKeys.size > 0) {
      recomputeKeyboardAxes();
    } else {
      axes = ZERO_TELEOP_AXES;
    }
    if (engagedVehicleKey !== null && engagedSysId !== null && leaseAccepted) {
      if (hasConfirmedLeaseForDispatch()) {
        void dispatchTeleopNudge(engagedVehicleKey, engagedSysId, false);
      } else if (!hasPendingRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
      }
    }
  }

  function handlePadKeyDown(event: PadKeyEventLike): boolean {
    if (
      engagedVehicleKey === null ||
      engagedSysId === null ||
      engagedVehicleKey !== activeVehicleKey ||
      !leaseAccepted ||
      event.ctrlKey ||
      event.metaKey ||
      event.altKey
    ) {
      return false;
    }
    const classified = classifyPadHoldKey(event);
    if (classified === null) {
      return false;
    }
    if (classified === "stop") {
      if (!hasSessionOrRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
        return false;
      }
      event.preventDefault?.();
      event.stopPropagation?.();
      void disengageTeleop({ sendZero: true });
      return true;
    }
    if (!hasConfirmedLeaseForDispatch()) {
      if (!hasPendingRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
      }
      return false;
    }
    event.preventDefault?.();
    event.stopPropagation?.();

    if (event.repeat) {
      return true;
    }
    heldKeys.add(classified);
    recomputeKeyboardAxes();
    void dispatchTeleopNudge(engagedVehicleKey, engagedSysId, false);
    return true;
  }

  function handlePadKeyUp(event: PadKeyEventLike): boolean {
    const classified = classifyPadHoldKey(event);
    if (classified === null || classified === "stop") {
      return false;
    }
    if (!heldKeys.has(classified)) {
      return false;
    }
    event.preventDefault?.();
    event.stopPropagation?.();
    heldKeys.delete(classified);
    recomputeKeyboardAxes();
    if (engagedVehicleKey !== null && engagedSysId !== null && leaseAccepted) {
      if (hasConfirmedLeaseForDispatch()) {
        void dispatchTeleopNudge(engagedVehicleKey, engagedSysId, false);
      } else if (!hasPendingRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
      }
    }
    return true;
  }

  function clearHeldMovement(): void {
    const hadMovement =
      heldKeys.size > 0 ||
      pointerDragging ||
      padNormX !== 0 ||
      padNormY !== 0 ||
      axes.vx !== 0 ||
      axes.vy !== 0 ||
      axes.vz !== 0 ||
      axes.yawRate !== 0;
    resetStickState();
    if (
      hadMovement &&
      engagedVehicleKey !== null &&
      engagedSysId !== null &&
      leaseAccepted
    ) {
      if (hasConfirmedLeaseForDispatch()) {
        void dispatchTeleopNudge(engagedVehicleKey, engagedSysId, false);
      } else if (!hasPendingRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
      }
    }
  }

  function handleFocusLoss(): void {
    if (engagedVehicleKey !== null) {
      void disengageTeleop({ sendZero: true });
      return;
    }
    resetStickState();
  }

  async function sendDiscreteCommand(
    vehicle: VehicleEntityState | null,
    action: DiscreteCommandAction,
    params: { param1?: number; param2?: number; param3?: number } = {},
    freshnessContext?: FleetFreshnessContext,
  ): Promise<ControlResponse<ControlCommandWireResult>> {
    if (!vehicle || vehicle.poisoned) {
      const errResp: ControlResponse<ControlCommandWireResult> = {
        ok: false,
        error: {
          code: "invalid_vehicle",
          message: "Selected entity is not a commandable UXS vehicle",
          status: 400,
        },
      };
      lastError = errResp.error.message;
      return errResp;
    }

    const vkey = resolveVehicleKey(vehicle);
    const liveSafety = reconcileVehicle(vehicle, freshnessContext);
    const effectiveLinkTier = liveSafety?.linkTier ?? vehicle.linkTier;

    if (
      (action === "arm" || action === "disarm") &&
      effectiveLinkTier !== "sitl-local"
    ) {
      const targetTag = formatControllerTargetTag(vehicle.sysid, vkey, vehicle);
      const message = `${targetTag} ${action} is restricted to sitl-local vehicles (link_tier=${effectiveLinkTier}): ${HARDWARE_ARM_SWITCH_REASON}`;
      lastError = message;
      return {
        ok: false,
        error: {
          code: "sitl_only_action",
          message,
          status: 403,
        },
      };
    }

    if (action === "arm" && liveSafety?.isHardwarePreempted) {
      const targetTag = formatControllerTargetTag(vehicle.sysid, vkey, vehicle);
      const authView = formatAuthorityBadge(liveSafety.authority);
      const message = `${targetTag} arming is blocked while authority is preempted (${authView.protocolLabel})`;
      lastError = message;
      return {
        ok: false,
        error: {
          code: "authority_preempted",
          message,
          status: 409,
        },
      };
    }

    if (
      action === "arm" ||
      action === "mode-teleop" ||
      action === "mode-autonomous" ||
      action === "mission-start" ||
      action === "mission-continue"
    ) {
      const gateReason = computeSigningMotionGateReasonForKey(vkey, liveSafety);
      if (gateReason !== null) {
        const message = signingMotionGateMessage(
          vehicle.sysid,
          gateReason,
          vkey,
        );
        lastError = message;
        return {
          ok: false,
          error: {
            code:
              gateReason === "clock_sync_unlocked"
                ? "clock_sync_unlocked"
                : "signing_holdoff_active",
            message,
            status: 409,
          },
        };
      }
    }

    if (
      engagedVehicleKey === vkey &&
      (action === "disarm" ||
        action === "hold-position" ||
        action === "mode-autonomous" ||
        action === "mission-start" ||
        action === "mission-pause" ||
        action === "mission-continue")
    ) {
      await disengageTeleop({ sendZero: false });
    }

    lastError = null;
    commandSubmitSeq += 1;
    const submitSeq = commandSubmitSeq;
    inFlightSubmits = [
      ...inFlightSubmits,
      { seq: submitSeq, vkey, sysid: vehicle.sysid, action },
    ];
    commandRequestsSent += 1;

    const payload: ControlCommandRequest = {
      sysid: vehicle.sysid,
      ...(isEndpointVehicleKey(vkey) ? { vehicle_id: vkey } : {}),
      action,
      ...(params.param1 !== undefined ? { param1: params.param1 } : {}),
      ...(params.param2 !== undefined ? { param2: params.param2 } : {}),
      ...(params.param3 !== undefined ? { param3: params.param3 } : {}),
    };

    const filter = resolveCommandFilterTarget(vehicle.id) ?? {
      sysid: vehicle.sysid,
      vkey,
      entityId: vehicle.id,
    };
    const priorGraphIds = new SvelteSet<string>();
    const previouslySeen = seenCommandIdsByKey.get(vkey);
    if (previouslySeen) {
      for (const prevId of previouslySeen) {
        priorGraphIds.add(prevId);
      }
    }
    const collisionIndex =
      freshnessContext?.collisionIndex ??
      lastFreshnessContext?.collisionIndex ??
      buildStoreVehicleCollisionIndex(skgStore, telemetryStore);
    const sysidCollides = collisionIndex.collidingSysIds.has(vehicle.sysid);
    for (const entity of skgStore.entities.values()) {
      const rawParsed = parseVehicleCommandEntity(entity);
      if (!rawParsed) {
        continue;
      }
      const parsed = enrichGraphCommandRecord(rawParsed);
      if (commandRecordMatchesFilter(parsed, filter, sysidCollides)) {
        priorGraphIds.add(parsed.id);
      }
    }

    try {
      const resp = await client.submitCommand(payload);
      if (resp.ok) {
        const resolvedSysid = resp.result.sysid;
        const resolvedKey =
          typeof resp.result.vehicle_id === "string" &&
          isEndpointVehicleKey(resp.result.vehicle_id)
            ? resp.result.vehicle_id
            : vkey;
        const resolvedPeer =
          (isEndpointVehicleKey(resolvedKey)
            ? parseEndpointVehicleKey(resolvedKey)?.endpoint
            : undefined) ??
          resolveVehicleEndpoint(vehicle) ??
          undefined;
        const resolvedTargetEntityId =
          isEndpointVehicleKey(resolvedKey) && resolvedKey === vkey
            ? vehicle.id
            : undefined;
        const cmdId = resp.result.command_id;
        const newInst = parseCommandEntityInstance(cmdId);
        rememberCommandId(resolvedKey, cmdId);
        recordCommandSubmitSeq(cmdId, submitSeq);
        if (isEndpointVehicleKey(resolvedKey)) {
          recordKnownCommandIdentity(cmdId, {
            sysid: resolvedSysid,
            vehicleKey: resolvedKey,
            ...(resolvedTargetEntityId !== undefined
              ? { target: resolvedTargetEntityId }
              : {}),
            ...(resolvedPeer !== undefined ? { peer: resolvedPeer } : {}),
          });
        }
        priorGraphIds.delete(cmdId);
        const existingOpt = optimisticByKey.get(resolvedKey);
        const prevResolvedSeq = latestResolvedSeqByKey.get(resolvedKey) ?? 0;
        let isOlderResponse = submitSeq < prevResolvedSeq;
        if (existingOpt && existingOpt.record.id !== cmdId) {
          const curInst = parseCommandEntityInstance(existingOpt.record.id);
          if (
            curInst !== null &&
            newInst !== null &&
            curInst.nonce === newInst.nonce &&
            curInst.seq !== newInst.seq
          ) {
            isOlderResponse = newInst.seq < curInst.seq;
          }
        }
        if (isOlderResponse) {
          if (existingOpt) {
            existingOpt.priorGraphIds.add(cmdId);
            const curInst = parseCommandEntityInstance(existingOpt.record.id);
            if (
              newInst !== null &&
              (curInst === null || newInst.nonce !== curInst.nonce)
            ) {
              existingOpt.priorBootNonces.add(newInst.nonce);
            }
          }
        } else {
          if (submitSeq > prevResolvedSeq) {
            latestResolvedSeqByKey.set(resolvedKey, submitSeq);
          }
          const priorBootNonces = new SvelteSet<string>();
          const addPriorBootFromId = (prevId: string): void => {
            const prevInst = parseCommandEntityInstance(prevId);
            if (
              prevInst !== null &&
              (newInst === null || prevInst.nonce !== newInst.nonce)
            ) {
              priorBootNonces.add(prevInst.nonce);
            }
          };
          if (existingOpt && existingOpt.seq < submitSeq) {
            for (const prevBoot of existingOpt.priorBootNonces) {
              if (newInst === null || prevBoot !== newInst.nonce) {
                priorBootNonces.add(prevBoot);
              }
            }
            addPriorBootFromId(existingOpt.record.id);
          }
          for (const prevId of priorGraphIds) {
            addPriorBootFromId(prevId);
          }
          const wireAckResult =
            typeof resp.result.ack_result === "number" &&
            Number.isFinite(resp.result.ack_result)
              ? Math.trunc(resp.result.ack_result)
              : resp.result.phase === "confirmed"
                ? 0
                : -1;
          const httpRecord: VehicleCommandRecord = {
            id: cmdId,
            sysid: resolvedSysid,
            ...(resolvedTargetEntityId !== undefined
              ? { target: resolvedTargetEntityId }
              : {}),
            ...(resolvedPeer !== undefined ? { peer: resolvedPeer } : {}),
            ...(isEndpointVehicleKey(resolvedKey)
              ? { vehicleKey: resolvedKey }
              : {}),
            cmdId: resp.result.cmd_id,
            action: resp.result.action,
            phase: resp.result.phase,
            ackResult: wireAckResult,
            detail: resp.result.detail,
            issuedMs: resp.result.issued_ms,
            updatedMs: resp.result.issued_ms,
            kvRevision: 0,
          };
          optimisticByKey.set(resolvedKey, {
            record: httpRecord,
            inferredRecord: null,
            priorGraphIds,
            priorBootNonces,
            seq: submitSeq,
          });
        }
      } else {
        lastError = resp.error.message;
      }
      return resp;
    } finally {
      inFlightSubmits = inFlightSubmits.filter(
        (entry) => entry.seq !== submitSeq,
      );
    }
  }

  return {
    get activeSysId() {
      return activeSysId;
    },
    get activeVehicleKey() {
      return activeVehicleKey;
    },
    get engaged() {
      return (
        leaseConfirmed &&
        engagedVehicleKey !== null &&
        engagedVehicleKey === activeVehicleKey &&
        hasConfirmedLeaseForDispatch()
      );
    },
    get hasTeleopSession() {
      return engagedVehicleKey !== null || engagedSession !== null;
    },
    get engagedSysId() {
      return leaseConfirmed && hasConfirmedLeaseForDispatch()
        ? engagedSysId
        : null;
    },
    get engagedVehicleKey() {
      return leaseConfirmed && hasConfirmedLeaseForDispatch()
        ? engagedVehicleKey
        : null;
    },
    get engagedSession() {
      return leaseAccepted &&
        engagedVehicleKey !== null &&
        engagedVehicleKey === activeVehicleKey &&
        hasSessionOrRenewalWindow()
        ? engagedSession
        : null;
    },
    get leaseRenewalPending() {
      return (
        engagedVehicleKey !== null &&
        engagedVehicleKey === activeVehicleKey &&
        leaseAccepted &&
        !hasConfirmedLeaseForDispatch() &&
        (renewalGraceActive || hasPendingRenewalWindow())
      );
    },
    get hasAttitude() {
      return activeHasAttitude;
    },
    get signingActive() {
      return signingActive;
    },
    get signingStatusPending() {
      return isSigningStatusPendingForActive();
    },
    get signingHoldoffRemainingMs() {
      return activeHoldoffRemainingMsAt(holdoffTickPerf);
    },
    get signingMotionGateReason() {
      return computeSigningMotionGateReason();
    },
    get frame() {
      return frame;
    },
    get axes() {
      return leaseConfirmed && hasConfirmedLeaseForDispatch()
        ? axes
        : ZERO_TELEOP_AXES;
    },
    get padNormX() {
      return leaseConfirmed && hasConfirmedLeaseForDispatch() ? padNormX : 0;
    },
    get padNormY() {
      return leaseConfirmed && hasConfirmedLeaseForDispatch() ? padNormY : 0;
    },
    get pointerDragging() {
      return (
        leaseConfirmed && hasConfirmedLeaseForDispatch() && pointerDragging
      );
    },
    get submittingAction() {
      return submittingAction;
    },
    get lastError() {
      return lastError;
    },
    get lastPreemptLatencyMs() {
      return lastPreemptLatencyMs;
    },
    get teleopPacketsSent() {
      return teleopPacketsSent;
    },
    get commandRequestsSent() {
      return commandRequestsSent;
    },
    get trackedPreemptionCount() {
      return preemptByKey.size;
    },
    get trackedStatusScopeCount() {
      return statusGenByScope.size;
    },
    get trackedOptimisticCount() {
      return optimisticByKey.size;
    },
    get latestCommand() {
      return latestCommand;
    },
    get preemptionLatch() {
      return preemptionLatch;
    },
    getSubmittingAction: getSubmittingActionForKey,
    hasSubmittingAction: hasSubmittingActionForKey,
    setFrame(nextFrame: TeleopFrame) {
      if (!(TELEOP_FRAMES as readonly string[]).includes(nextFrame)) {
        return;
      }
      if (activeVehicleKey !== null) {
        const liveSafety = resolveActiveSafety(activeVehicleKey);
        if (liveSafety) {
          syncActiveAttitudeState(
            activeVehicleKey,
            liveSafety.hasAttitude,
            true,
          );
        }
      }
      if (nextFrame === "body-ned" && !activeHasAttitude) {
        frame = "local-ned";
        return;
      }
      frame = nextFrame;
    },
    reconcileVehicle,
    engageTeleop,
    disengageTeleop,
    setPadVector,
    releasePadPointer,
    clearHeldMovement,
    resetStickState,
    handlePadKeyDown,
    handlePadKeyUp,
    handleFocusLoss,
    sendDiscreteCommand,
    refreshSigningStatus,
    clearError() {
      lastError = null;
    },
    dispose() {
      disposed = true;
      stopHoldoffCountdownTimer();
      clearAllStatusRetryTimers();
      statusInFlightGenByScope.clear();
      const prevKey = engagedVehicleKey;
      const prevSysId = engagedSysId;
      const prevSession = engagedSession ?? undefined;
      const stopSeq = prevSession !== undefined ? teleopSeq + 1 : undefined;
      clearEngagedSessionLocal();
      unsubscribeFeedReset?.();
      unsubscribeEvicted?.();
      unsubscribeTransitions?.();
      unsubscribeKinematics?.();
      if (prevKey !== null && prevSysId !== null) {
        void sendStopRelease(prevKey, prevSysId, prevSession, stopSeq);
      }
    },
  };
}
