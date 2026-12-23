// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { untrack } from "svelte";
import { SvelteMap, SvelteSet } from "svelte/reactivity";
import type { FleetFreshnessContext } from "../hud/view-model";
import {
  evaluateVehicleFreshness,
  resolveLiveVehiclePose,
} from "../hud/view-model";
import type {
  CopEntityState,
  SkgStore,
  SkgTriple,
  VehicleEntityState,
} from "../stores/skg.svelte";
import type {
  TelemetryStore,
  TransitionEvent,
} from "../stores/telemetry.svelte";
import {
  type CompanionMode,
  type ControlAuthority,
  type LinkTier,
  MAX_TRACKED_VEHICLE_KEYS,
  formatVehicleKey,
  isEndpointVehicleKey,
  isFiniteNumber,
  isRecord,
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
  readonly authority_incarnation?: string;
  readonly authority_epoch?: number;
  readonly observation_rev?: number;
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
  readonly statusLabel: string;
  readonly stateObservedMs: number | null;
  readonly observationRev?: number;
  readonly observationRevMatchesObservedMs?: boolean;
  readonly authorityIncarnation?: string;
  readonly authorityEpoch?: number;
  readonly isSupervisoryOnly: boolean;
  readonly isSitlLocal: boolean;
  readonly isHardwarePreempted: boolean;
  readonly canEngageTeleop: boolean;
  readonly canIssueStandardCommand: boolean;
  readonly canEmergencyDisarm: boolean;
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
  let derivedVehicleKey: string | undefined;
  if (target !== undefined) {
    const parsedTarget = parseVehicleEntityId(target);
    if (
      parsedTarget !== null &&
      isEndpointVehicleKey(parsedTarget.vehicleKey)
    ) {
      derivedVehicleKey = parsedTarget.vehicleKey;
    }
  }
  if (derivedVehicleKey === undefined && peer !== undefined) {
    const fromPeer = formatVehicleKey(peer, truncSysId);
    if (fromPeer !== null) {
      derivedVehicleKey = fromPeer;
    }
  }
  if (derivedVehicleKey === undefined && target !== undefined) {
    const parsedTarget = parseVehicleEntityId(target);
    if (parsedTarget !== null) {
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

function commandRecordMatchesFilter(
  record: VehicleCommandRecord,
  filter: { sysid: number; vkey: string | null; entityId: string | null },
): boolean {
  if (record.sysid !== filter.sysid) {
    return false;
  }
  if (filter.vkey === null || !isEndpointVehicleKey(filter.vkey)) {
    return true;
  }
  if (
    record.vehicleKey !== undefined &&
    isEndpointVehicleKey(record.vehicleKey)
  ) {
    return record.vehicleKey === filter.vkey;
  }
  if (filter.entityId !== null && record.target !== undefined) {
    const parsedTarget = parseVehicleEntityId(record.target);
    if (
      parsedTarget !== null &&
      isEndpointVehicleKey(parsedTarget.vehicleKey)
    ) {
      return record.target === filter.entityId;
    }
  }
  return record.target === undefined && record.peer === undefined;
}

export function extractLatestVehicleCommand(
  entities: Iterable<CopEntityState>,
  target: number | string | null | undefined,
  exclude?: ReadonlySet<string> | ((record: VehicleCommandRecord) => boolean),
): VehicleCommandRecord | null {
  const filter = resolveCommandFilterTarget(target);
  if (filter === null) {
    return null;
  }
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
  for (const entity of entities) {
    const parsed = parseVehicleCommandEntity(entity);
    if (!parsed || !commandRecordMatchesFilter(parsed, filter)) {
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
  const endpointKeyed = isEndpointVehicleKey(vkey);
  for (let i = events.length - 1; i >= 0; i -= 1) {
    const ev = events[i];
    if (!ev || ev.sysid !== sysid) {
      continue;
    }
    if (endpointKeyed) {
      const evKey = resolveTransitionEventVehicleKey(ev);
      if (isEndpointVehicleKey(evKey) && evKey !== vkey) {
        continue;
      }
    }
    if (
      ev.kind === "heartbeat_edge" ||
      ev.kind === "failsafe_increment" ||
      ev.kind === "link_lost" ||
      ev.kind === "link_restored"
    ) {
      return ev;
    }
  }
  return null;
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
  const freshness = evaluateVehicleFreshness(vehicle, {
    telemetryLink: linkState,
    telemetryStatus: freshnessContext?.telemetryStatus ?? telemetryStore.status,
    skgStatus: freshnessContext?.skgStatus ?? skgStore.status,
    skgSynced: freshnessContext?.skgSynced ?? skgStore.synced,
    nowMs: freshnessContext?.nowMs ?? fallbackNowMs,
  });
  const fastKin = telemetryStore.getKinematics(lookupKey);
  const pose = resolveLiveVehiclePose(vehicle, {
    fast: fastKin,
    telemetryLink: linkState,
    telemetryStatus: freshnessContext?.telemetryStatus ?? telemetryStore.status,
    skgStatus: freshnessContext?.skgStatus ?? skgStore.status,
    nowMs: fallbackNowMs ?? freshnessContext?.nowMs,
  });
  const hasAttitude = pose.hasAttitude;

  const latestEv = findLatestControlTransitionEvent(
    telemetryStore.events,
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
  const fastNewerThanEvent =
    !linkState?.linkLost &&
    fastKin?.observation_rev !== undefined &&
    fastKin.observation_rev > 0 &&
    latestEv !== null &&
    latestEv.observation_rev !== undefined &&
    fastKin.observation_rev > latestEv.observation_rev;
  const useEventOverlay =
    latestEv !== null &&
    !fastNewerThanEvent &&
    (Number.isNaN(skgStateMs) || latestEv.timestamp >= skgStateMs);
  const stateObservedMs = useEventOverlay
    ? latestEv.timestamp
    : Number.isFinite(fallbackObsMs)
      ? fallbackObsMs
      : null;
  const useFastEvidence =
    !linkState?.linkLost &&
    fastKin !== undefined &&
    (fastNewerThanEvent ||
      !useEventOverlay ||
      (fastKin.observation_rev ?? 0) > (latestEv?.observation_rev ?? 0));
  const authorityIncarnation =
    useEventOverlay &&
    !fastNewerThanEvent &&
    latestEv.authority_incarnation !== undefined &&
    latestEv.authority_incarnation.length > 0
      ? latestEv.authority_incarnation
      : useFastEvidence &&
          fastKin.authority_incarnation !== undefined &&
          fastKin.authority_incarnation.length > 0
        ? fastKin.authority_incarnation
        : undefined;
  const authorityEpoch =
    useEventOverlay &&
    !fastNewerThanEvent &&
    latestEv.authority_epoch !== undefined &&
    latestEv.authority_epoch > 0
      ? latestEv.authority_epoch
      : useFastEvidence &&
          fastKin.authority_epoch !== undefined &&
          fastKin.authority_epoch > 0
        ? fastKin.authority_epoch
        : undefined;
  const obsRevFromEventOverlay =
    useEventOverlay &&
    !fastNewerThanEvent &&
    latestEv.observation_rev !== undefined &&
    latestEv.observation_rev > 0;
  const observationRev = obsRevFromEventOverlay
    ? latestEv.observation_rev
    : useFastEvidence &&
        fastKin.observation_rev !== undefined &&
        fastKin.observation_rev > 0
      ? fastKin.observation_rev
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
    armed &&
    authority !== "direct-crsf-override";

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
    statusLabel: freshness.statusLabel,
    stateObservedMs,
    ...(observationRev !== undefined
      ? {
          observationRev,
          observationRevMatchesObservedMs: obsRevFromEventOverlay,
        }
      : {}),
    ...(authorityIncarnation !== undefined ? { authorityIncarnation } : {}),
    ...(authorityEpoch !== undefined ? { authorityEpoch } : {}),
    isSupervisoryOnly,
    isSitlLocal,
    isHardwarePreempted,
    canEngageTeleop,
    canIssueStandardCommand,
    canEmergencyDisarm,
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
  interface VehicleAdmissionEvidenceEntry {
    readonly fetched: boolean;
    readonly authorityIncarnation?: string;
    readonly authorityEpoch?: number;
    readonly observationRev?: number;
  }
  const vehicleSigningStatusByKey = new SvelteMap<
    string,
    VehicleSigningStatusEntry
  >();
  const vehicleAdmissionEvidenceByKey = new SvelteMap<
    string,
    VehicleAdmissionEvidenceEntry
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
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const statusInFlightPromiseByScope = new Map<StatusScopeKey, Promise<void>>();
  let statusFenceCounter = 1;
  let disengageCounter = 0;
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

  let submittingAction = $state<DiscreteCommandAction | null>(null);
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

  const optimisticByKey = new SvelteMap<string, OptimisticCommandEntry>();
  const submitSeqByCmdId = new SvelteMap<string, number>();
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

    const matchingEntity = skgStore.entities.get(opt.record.id);
    const matchingGraphCmd = matchingEntity
      ? parseVehicleCommandEntity(matchingEntity)
      : null;
    const minGraphRank =
      opt.inferredRecord !== null
        ? Math.max(1, commandPhaseRank(opt.record.phase))
        : commandPhaseRank(opt.record.phase);

    if (
      matchingGraphCmd &&
      commandPhaseRank(matchingGraphCmd.phase) >= minGraphRank
    ) {
      return matchingGraphCmd;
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
    disengageCounter += 1;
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

  function expireConfirmedLeaseLocal(sysid: number): void {
    clearEngagedSessionLocal();
    lastError = `UXS #${sysid} teleop lease expired — click Engage Teleop to resume`;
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
      lastError = signingMotionGateMessage(sysid, gateReason);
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
        "P1 RC PILOT OVERRIDE preempted teleop — click Engage Teleop after P2 returns",
      );
    } else if (liveSafety.authority === "mcu-failsafe") {
      applyPreemptionEdge(
        vkey,
        sysid,
        "mcu-failsafe",
        "P0 MCU FAILSAFE preempted teleop — click Engage Teleop after recovery",
      );
    } else if (liveSafety.linkLost) {
      applyPreemptionEdge(
        vkey,
        sysid,
        "link-lost",
        `UXS #${sysid} link lost — teleop disengaged`,
      );
    } else if (
      liveSafety.isSupervisoryOnly ||
      !liveSafety.armed ||
      liveSafety.authority !== "companion-teleop"
    ) {
      clearEngagedSessionLocal();
    } else {
      lastError = `UXS #${sysid} telemetry is stale (${liveSafety.statusLabel}) — teleop disengaged`;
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
    if (
      existingOpt &&
      existingOpt.record.phase === "pending" &&
      existingOpt.inferredRecord === null
    ) {
      const matchingEntity = skgStore.entities.get(existingOpt.record.id);
      const matchingGraphCmd = matchingEntity
        ? parseVehicleCommandEntity(matchingEntity)
        : null;
      const targetRef =
        activeVehicleKey === vkey && activeEntityId ? activeEntityId : vkey;
      const supersededByNewer =
        findNewerGraphCommand(vkey, targetRef, existingOpt) !== null;
      if (
        !supersededByNewer &&
        (!matchingGraphCmd || matchingGraphCmd.phase === "pending")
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
    statusInFlightPromiseByScope.delete(scope);
    statusGenByScope.delete(scope);
  }

  function extractStatusAdmissionEvidence(
    v: ControlVehicleStatusWire,
  ): VehicleAdmissionEvidenceEntry {
    const inc =
      typeof v.authority_incarnation === "string" &&
      v.authority_incarnation.length > 0
        ? v.authority_incarnation
        : undefined;
    const epoch =
      typeof v.authority_epoch === "number" &&
      Number.isInteger(v.authority_epoch) &&
      v.authority_epoch > 0
        ? v.authority_epoch
        : undefined;
    const rev =
      typeof v.observation_rev === "number" &&
      Number.isInteger(v.observation_rev) &&
      v.observation_rev > 0
        ? v.observation_rev
        : undefined;
    return {
      fetched: true,
      ...(inc !== undefined ? { authorityIncarnation: inc } : {}),
      ...(epoch !== undefined ? { authorityEpoch: epoch } : {}),
      ...(rev !== undefined ? { observationRev: rev } : {}),
    };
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

  function activeHoldoffRemainingMsAt(nowPerf: number): number {
    if (!signingActive || activeVehicleKey === null) {
      return 0;
    }
    const entry = vehicleSigningStatusByKey.get(activeVehicleKey);
    if (!entry) {
      return 0;
    }
    return Math.max(0, Math.ceil(entry.holdoffDeadlinePerf - nowPerf));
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

  function signingMotionGateMessage(
    sysid: number,
    reason: SigningMotionGateReason,
  ): string {
    switch (reason) {
      case "status_pending":
        return `UXS #${sysid} awaiting current signing warmup status (Hold Position and Disarm remain available)`;
      case "warmup_holdoff": {
        const remSec = (activeHoldoffRemainingMsAt(perfNow()) / 1000).toFixed(
          1,
        );
        return `UXS #${sysid} signed post-connect warmup active (${remSec}s remaining; Hold Position and Disarm remain available)`;
      }
      case "clock_sync_unlocked":
        return `UXS #${sysid} clock sync is unlocked — signed start, mode, and velocity commands are blocked (Hold Position and Disarm remain available)`;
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
      const existingPromise = statusInFlightPromiseByScope.get(scope);
      if (existingPromise !== undefined) {
        await existingPromise;
      }
      return;
    }
    clearStatusRetryTimerForScope(scope);
    statusInFlightGenByScope.set(scope, gen);

    const runPromise = (async (): Promise<void> => {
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
          statusInFlightPromiseByScope.delete(scope);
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
        statusInFlightPromiseByScope.delete(scope);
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
          vehicleAdmissionEvidenceByKey.set(vkey, { fetched: true });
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

      const validVehicles: ControlVehicleStatusWire[] = [];
      let sawMalformed = false;
      for (const rawVehicle of rawResult.vehicles) {
        if (isValidControlStatusVehicle(rawVehicle)) {
          validVehicles.push(rawVehicle);
        } else {
          sawMalformed = true;
        }
      }

      if (vkey !== undefined) {
        const matched = matchStatusVehicleForKey(validVehicles, vkey, reqSysId);
        if (matched && !matched.link_lost) {
          vehicleAdmissionEvidenceByKey.set(
            vkey,
            extractStatusAdmissionEvidence(matched),
          );
        } else {
          vehicleAdmissionEvidenceByKey.set(vkey, { fetched: true });
        }
      } else if (
        !sawMalformed &&
        activeVehicleKey !== null &&
        activeSysId !== null &&
        !vehicleAdmissionEvidenceByKey.has(activeVehicleKey)
      ) {
        const matchedActive = matchStatusVehicleForKey(
          validVehicles,
          activeVehicleKey,
          activeSysId,
        );
        if (matchedActive && !matchedActive.link_lost) {
          vehicleAdmissionEvidenceByKey.set(
            activeVehicleKey,
            extractStatusAdmissionEvidence(matchedActive),
          );
        }
      }

      const receivedAtPerf = perfNow();
      const nextSigningActive = rawResult.signing_active;
      if (!nextSigningActive) {
        signingStatusKnown = true;
        signingActive = false;
        vehicleSigningStatusByKey.clear();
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
        holdoffDeadlinePerf:
          receivedAtPerf + matchedVehicle.holdoff_remaining_ms,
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
    })();
    statusInFlightPromiseByScope.set(scope, runPromise);
    await runPromise;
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
    vehicleAdmissionEvidenceByKey.delete(vkey);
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
    vehicleAdmissionEvidenceByKey.delete(evictedKey);
    preemptByKey.delete(evictedKey);
    if (!inFlightSubmits.some((entry) => entry.vkey === evictedKey)) {
      optimisticByKey.delete(evictedKey);
      seenCommandIdsByKey.delete(evictedKey);
      latestResolvedSeqByKey.delete(evictedKey);
    }
  }

  function resetHostSigningSession(refetchKey?: string): void {
    vehicleAdmissionEvidenceByKey.clear();
    if (typeof client.getStatus !== "function") {
      return;
    }
    hostSessionEpoch += 1;
    statusFenceCounter += 1;
    clearAllStatusRetryTimers();
    statusInFlightGenByScope.clear();
    statusInFlightPromiseByScope.clear();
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

  function resolveControllerEventVehicleKey(ev: TransitionEvent): string {
    const rawKey = resolveTransitionEventVehicleKey(ev);
    if (isEndpointVehicleKey(rawKey)) {
      return rawKey;
    }
    const sameSysIdVehicles = skgStore.commandableVehicles.filter(
      (v) => v.sysid === ev.sysid,
    );
    if (sameSysIdVehicles.length === 1 && sameSysIdVehicles[0] !== undefined) {
      return resolveVehicleKey(sameSysIdVehicles[0]);
    }
    return rawKey;
  }

  const unsubscribeTransitions =
    telemetryStore.onTransitionEvent?.((ev) => {
      const evKey = resolveControllerEventVehicleKey(ev);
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
        applyPreemptionEdge(
          evKey,
          ev.sysid,
          "link-lost",
          `UXS #${ev.sysid} link lost — teleop disengaged`,
        );
        return;
      }
      if (ev.authority === "direct-crsf-override") {
        applyPreemptionEdge(
          evKey,
          ev.sysid,
          "direct-crsf-override",
          "P1 RC PILOT OVERRIDE preempted teleop — click Engage Teleop after P2 returns",
        );
        return;
      }
      if (ev.authority === "mcu-failsafe") {
        applyPreemptionEdge(
          evKey,
          ev.sysid,
          "mcu-failsafe",
          "P0 MCU FAILSAFE preempted teleop — click Engage Teleop after recovery",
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
          lastError = signingMotionGateMessage(ev.sysid, "status_pending");
          void disengageTeleop({ sendZero: true });
        } else if (!ev.flags.clock_sync_locked) {
          lastError = `UXS #${ev.sysid} clock sync unlocked — teleop disengaged`;
          void disengageTeleop({ sendZero: true });
        }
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

      if (safety.authority === "direct-crsf-override") {
        applyPreemptionEdge(
          vkey,
          vehicle.sysid,
          "direct-crsf-override",
          "P1 RC PILOT OVERRIDE preempted teleop — click Engage Teleop after P2 returns",
        );
      } else if (safety.authority === "mcu-failsafe") {
        applyPreemptionEdge(
          vkey,
          vehicle.sysid,
          "mcu-failsafe",
          "P0 MCU FAILSAFE preempted teleop — click Engage Teleop after recovery",
        );
      } else if (safety.linkLost && engagedVehicleKey === vkey) {
        applyPreemptionEdge(
          vkey,
          vehicle.sysid,
          "link-lost",
          `UXS #${vehicle.sysid} link lost — teleop disengaged`,
        );
      } else if (
        engagedVehicleKey === vkey &&
        (safety.isSupervisoryOnly ||
          !safety.armed ||
          safety.authority !== "companion-teleop")
      ) {
        clearEngagedSessionLocal();
      } else if (engagedVehicleKey === vkey && !safety.fresh) {
        lastError = `UXS #${vehicle.sysid} telemetry is stale (${safety.statusLabel}) — teleop disengaged`;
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
          );
          void disengageTeleop({ sendZero: true });
        } else if (leaseAccepted && !hasSessionOrRenewalWindow()) {
          expireConfirmedLeaseLocal(vehicle.sysid);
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
    if (!safety || !safety.canEngageTeleop) {
      lastError = safety?.isSupervisoryOnly
        ? "Continuous #84 velocity teleop is disabled on mesh-supervisory links"
        : safety?.linkLost
          ? `UXS #${vehicle.sysid} link is silent (LINK LOST)`
          : safety && !safety.fresh
            ? `UXS #${vehicle.sysid} telemetry is stale (${safety.statusLabel})`
            : !safety?.armed
              ? `UXS #${vehicle.sysid} must be ARMED before engaging velocity teleop`
              : `UXS #${vehicle.sysid} authority is ${safety?.authority ?? vehicle.authority} (companion-teleop required)`;
      return false;
    }
    const gateReason = computeSigningMotionGateReason();
    if (gateReason !== null) {
      lastError = signingMotionGateMessage(vehicle.sysid, gateReason);
      return false;
    }

    let engageObsRev = safety.observationRev;
    let engageObsRevMatchesMs = safety.observationRevMatchesObservedMs === true;
    let engageIncarnation = safety.authorityIncarnation;
    let engageEpoch = safety.authorityEpoch;
    const applyCachedAdmissionEvidence = (
      cached: VehicleAdmissionEvidenceEntry | undefined,
    ): void => {
      if (!cached) {
        return;
      }
      const cachedNewer =
        cached.observationRev !== undefined &&
        (engageObsRev === undefined || cached.observationRev > engageObsRev);
      if (engageIncarnation === undefined || cachedNewer) {
        if (cached.authorityIncarnation !== undefined) {
          engageIncarnation = cached.authorityIncarnation;
        }
        if (cached.authorityEpoch !== undefined) {
          engageEpoch = cached.authorityEpoch;
        }
        if (cached.observationRev !== undefined) {
          if (cached.observationRev !== engageObsRev) {
            engageObsRevMatchesMs = false;
          }
          engageObsRev = cached.observationRev;
        }
      }
    };
    applyCachedAdmissionEvidence(vehicleAdmissionEvidenceByKey.get(vkey));

    engageCounter += 1;
    const thisEngageId = engageCounter;
    const startDisengageSeq = disengageCounter;
    if (
      engageIncarnation === undefined &&
      engageObsRev === undefined &&
      typeof client.getStatus === "function" &&
      !vehicleAdmissionEvidenceByKey.get(vkey)?.fetched
    ) {
      await startSigningStatusRead(vkey);
      if (
        disposed ||
        engageCounter !== thisEngageId ||
        disengageCounter !== startDisengageSeq ||
        activeVehicleKey !== vkey
      ) {
        return false;
      }
      const postStatusGate = computeSigningMotionGateReason();
      if (postStatusGate !== null) {
        lastError = signingMotionGateMessage(vehicle.sysid, postStatusGate);
        return false;
      }
      applyCachedAdmissionEvidence(vehicleAdmissionEvidenceByKey.get(vkey));
    }

    abortSessionRequests();
    stopTeleopTimer();
    sessionAbortController =
      typeof AbortController === "function" ? new AbortController() : null;
    lastError = null;
    preemptByKey.delete(vkey);
    const session = `s${vehicle.sysid}-e${thisEngageId}-${now()}`;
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

    const engageObservedMs =
      engageObsRev === undefined || engageObsRevMatchesMs
        ? safety.stateObservedMs
        : null;
    const ok = await dispatchTeleopNudge(vkey, vehicle.sysid, true, {
      observedMs: engageObservedMs,
      observationRev: engageObsRev,
      authorityIncarnation: engageIncarnation,
      authorityEpoch: engageEpoch,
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
    reconcileVehicle(vehicle, freshnessContext);

    if (
      action === "arm" ||
      action === "mode-teleop" ||
      action === "mode-autonomous"
    ) {
      const gateReason = computeSigningMotionGateReason();
      if (gateReason !== null) {
        const message = signingMotionGateMessage(vehicle.sysid, gateReason);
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
        action === "mode-autonomous")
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
    submittingAction = action;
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
    for (const entity of skgStore.entities.values()) {
      const parsed = parseVehicleCommandEntity(entity);
      if (parsed && commandRecordMatchesFilter(parsed, filter)) {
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
        const cmdId = resp.result.command_id;
        const newInst = parseCommandEntityInstance(cmdId);
        rememberCommandId(resolvedKey, cmdId);
        recordCommandSubmitSeq(cmdId, submitSeq);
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
            ...(isEndpointVehicleKey(resolvedKey)
              ? { target: vehicle.id, vehicleKey: resolvedKey }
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
      submittingAction = inFlightSubmits.at(-1)?.action ?? null;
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
      statusInFlightPromiseByScope.clear();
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
