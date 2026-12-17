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
  isFiniteNumber,
  isRecord,
  parseSixPartEntityId,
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
  readonly action: DiscreteCommandAction;
  readonly param1?: number;
  readonly param2?: number;
  readonly param3?: number;
}

export interface ControlCommandWireResult {
  readonly command_id: string;
  readonly sysid: number;
  readonly cmd_id: number;
  readonly action: string;
  readonly phase: DiscreteCommandPhase;
  readonly ack_result?: number;
  readonly detail: string;
  readonly issued_ms: number;
}

export interface ControlTeleopRequest {
  readonly sysid: number;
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
  readonly lease_active: boolean;
  readonly expires_ms?: number;
}

export interface ControlVehicleStatusWire {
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

export interface ControlClient {
  submitCommand(
    req: ControlCommandRequest,
  ): Promise<ControlResponse<ControlCommandWireResult>>;
  submitTeleop(
    req: ControlTeleopRequest,
  ): Promise<ControlResponse<ControlTeleopWireResult>>;
  getStatus?(sysid?: number): Promise<ControlResponse<ControlStatusWireResult>>;
}

export interface CreateControlClientOptions {
  readonly baseUrl?: string;
  readonly fetchImpl?: typeof fetch;
}

export interface VehicleCommandRecord {
  readonly id: string;
  readonly sysid: number;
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
  readonly sysid?: number;
  readonly session?: string | null;
}

export interface ActuationController {
  readonly activeSysId: number | null;
  readonly engaged: boolean;
  readonly engagedSysId: number | null;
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
  refreshSigningStatus(sysid?: number): Promise<void>;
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
): Promise<ControlResponse<T>> {
  let resp: Response;
  try {
    resp = await fetchImpl(url, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify(payload),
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
    submitTeleop(req) {
      return postControlJson<ControlTeleopWireResult>(
        fetchImpl,
        `${baseUrl}${CONTROL_TELEOP_PATH}`,
        req,
      );
    },
    getStatus(sysid) {
      const qs =
        sysid !== undefined && Number.isInteger(sysid) ? `?sysid=${sysid}` : "";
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

  return {
    id: entity.id,
    sysid: Math.trunc(sysid),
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

export function extractLatestVehicleCommand(
  entities: Iterable<CopEntityState>,
  sysid: number | null | undefined,
  exclude?: ReadonlySet<string> | ((record: VehicleCommandRecord) => boolean),
): VehicleCommandRecord | null {
  if (!isFiniteNumber(sysid) || sysid < 1 || sysid > 254) {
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
    if (!parsed || parsed.sysid !== sysid) {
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

function hasValidObsRev(ev: TransitionEvent): boolean {
  return (
    typeof ev.authority_incarnation === "string" &&
    ev.authority_incarnation.length > 0 &&
    typeof ev.observation_rev === "number" &&
    Number.isFinite(ev.observation_rev) &&
    ev.observation_rev > 0
  );
}

function isControlEventNewerOrEqual(
  cand: TransitionEvent,
  current: TransitionEvent,
): boolean {
  if (
    hasValidObsRev(cand) &&
    hasValidObsRev(current) &&
    cand.authority_incarnation === current.authority_incarnation
  ) {
    if (cand.observation_rev! !== current.observation_rev!) {
      return cand.observation_rev! > current.observation_rev!;
    }
    return cand.timestamp >= current.timestamp;
  }
  return cand.timestamp >= current.timestamp;
}

function effectiveEventTimestampMs(
  events: readonly TransitionEvent[],
  target: TransitionEvent,
): number {
  let maxMs = target.timestamp;
  if (!hasValidObsRev(target)) {
    return maxMs;
  }
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    if (!ev || ev.sysid !== target.sysid || !hasValidObsRev(ev)) {
      continue;
    }
    if (
      ev.authority_incarnation === target.authority_incarnation &&
      ev.observation_rev! <= target.observation_rev! &&
      ev.timestamp > maxMs
    ) {
      maxMs = ev.timestamp;
    }
  }
  return maxMs;
}

function findLatestControlTransitionEvent(
  events: readonly TransitionEvent[],
  sysid: number,
): TransitionEvent | null {
  let latest: TransitionEvent | null = null;
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    if (!ev || ev.sysid !== sysid) {
      continue;
    }
    if (
      ev.kind === "heartbeat_edge" ||
      ev.kind === "failsafe_increment" ||
      ev.kind === "link_lost" ||
      ev.kind === "link_restored"
    ) {
      if (latest === null || isControlEventNewerOrEqual(ev, latest)) {
        latest = ev;
      }
    }
  }
  return latest;
}

export function resolveLiveActuationSafety(
  vehicle: VehicleEntityState,
  telemetryStore: TelemetryStore,
  skgStore: SkgStore,
  freshnessContext?: FleetFreshnessContext,
  fallbackNowMs?: number,
): LiveActuationSafety {
  const linkState =
    freshnessContext?.telemetryLink ??
    freshnessContext?.getTelemetryLink?.(vehicle.sysid) ??
    telemetryStore.getLinkState(vehicle.sysid);
  const freshness = evaluateVehicleFreshness(vehicle, {
    telemetryLink: linkState,
    telemetryStatus: freshnessContext?.telemetryStatus ?? telemetryStore.status,
    skgStatus: freshnessContext?.skgStatus ?? skgStore.status,
    skgSynced: freshnessContext?.skgSynced ?? skgStore.synced,
    nowMs: freshnessContext?.nowMs ?? fallbackNowMs,
  });
  const pose = resolveLiveVehiclePose(vehicle, {
    fast: telemetryStore.getKinematics(vehicle.sysid),
    telemetryLink: linkState,
    telemetryStatus: freshnessContext?.telemetryStatus ?? telemetryStore.status,
    skgStatus: freshnessContext?.skgStatus ?? skgStore.status,
    nowMs: fallbackNowMs ?? freshnessContext?.nowMs,
  });
  const hasAttitude = pose.hasAttitude;

  const latestEv = findLatestControlTransitionEvent(
    telemetryStore.events,
    vehicle.sysid,
  );
  const skgStateMs = vehicle.stateObservedAt
    ? Date.parse(vehicle.stateObservedAt)
    : Number.NaN;
  const fallbackObsIso = vehicle.stateObservedAt || vehicle.observedAt;
  const fallbackObsMs = fallbackObsIso
    ? Date.parse(fallbackObsIso)
    : Number.NaN;
  const latestEvObsMs =
    latestEv !== null
      ? effectiveEventTimestampMs(telemetryStore.events, latestEv)
      : Number.NaN;
  const useEventOverlay =
    latestEv !== null &&
    (Number.isNaN(skgStateMs) || latestEvObsMs >= skgStateMs);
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
  const restoredWithoutHeartbeat =
    useEventOverlay &&
    latestEv.kind === "link_restored" &&
    latestEv.msg_id !== 0;
  const clockSyncLocked = restoredWithoutHeartbeat
    ? false
    : useEventOverlay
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
    ...(observationRev !== undefined ? { observationRev } : {}),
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
  let engagedSysId = $state<number | null>(null);
  let leaseAccepted = $state(false);
  let leaseConfirmed = $state(false);
  let renewalGraceActive = $state(false);
  let activeHasAttitude = $state(false);
  let activeClockSyncLocked = $state(false);
  let signingActive = $state(false);
  let signingStatusKnown = $state(typeof client.getStatus !== "function");
  let holdoffTickPerf = $state(perfNow());
  const holdoffDeadlinePerfBySysId = new SvelteMap<number, number>();
  const statusKnownSysIds = new SvelteSet<number>();
  const statusPendingSysIds = new SvelteSet<number>();
  const unconfirmedClockSysIds = new SvelteSet<number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const hostConfirmedClockLockMsBySysId = new Map<number, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const lastConfirmedLockedPerfBySysId = new Map<number, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const lastSeenLockedSkgStateMsBySysId = new Map<number, number>();
  let holdoffCountdownTimer: ReturnType<typeof setInterval> | null = null;
  type StatusScopeKey = number | "global";
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const statusRetryTimersByScope = new Map<
    StatusScopeKey,
    ReturnType<typeof setTimeout>
  >();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const statusFetchSeqByScope = new Map<StatusScopeKey, number>();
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
    Array<{ seq: number; sysid: number; action: DiscreteCommandAction }>
  >([]);

  const optimisticBySysId = new SvelteMap<number, OptimisticCommandEntry>();
  const submitSeqByCmdId = new SvelteMap<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const seenCommandIdsBySysId = new Map<number, Set<string>>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const latestResolvedSeqBySysId = new Map<number, number>();
  const preemptBySysId = new SvelteMap<number, PreemptionLatch>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const heldKeys = new Set<PadHoldKey>();
  let teleopTimer: ReturnType<typeof setInterval> | null = null;
  let leaseExpiryTimer: ReturnType<typeof setTimeout> | null = null;
  let confirmedLeaseDeadlinePerf: number | null = null;
  let inFlightRenewals: Array<{ seq: number; sentPerf: number }> = [];
  let timerRenewalsInFlight = 0;
  let timerGen = 0;
  let engageCounter = 0;
  let activeEntityId: string | null = null;
  let engagedEntityId: string | null = null;
  let engagedSession = $state<string | null>(null);
  let teleopSeq = 0;
  let lastFreshnessContext: FleetFreshnessContext | undefined;

  function rememberCommandId(sysid: number, id: string): void {
    let seen = seenCommandIdsBySysId.get(sysid);
    if (!seen) {
      // eslint-disable-next-line svelte/prefer-svelte-reactivity
      seen = new Set<string>();
      seenCommandIdsBySysId.set(sysid, seen);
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
        (entry) => entry.sysid === opt.record.sysid && entry.seq < opt.seq,
      )
    ) {
      return -1;
    }
    return compareVehicleCommandRecords(candidate, opt.record);
  }

  function findNewerGraphCommand(
    sysid: number,
    opt: OptimisticCommandEntry,
  ): VehicleCommandRecord | null {
    return extractLatestVehicleCommand(
      skgStore.entities.values(),
      sysid,
      (rec) => compareCandidateToOptimistic(rec, opt) <= 0,
    );
  }

  const skgLatestCommand = $derived(
    extractLatestVehicleCommand(skgStore.entities.values(), activeSysId),
  );

  const latestCommand = $derived.by<VehicleCommandRecord | null>(() => {
    if (activeSysId === null) {
      return null;
    }
    const opt = optimisticBySysId.get(activeSysId) ?? null;
    if (!opt) {
      return skgLatestCommand;
    }
    const newerGraphCmd = findNewerGraphCommand(activeSysId, opt);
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
    activeSysId !== null ? (preemptBySysId.get(activeSysId) ?? null) : null,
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

  function clearEngagedSessionLocal(): void {
    stopTeleopTimer();
    engagedSysId = null;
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

  function scheduleLeaseExpiryTimer(sysid: number, session: string): void {
    clearLeaseExpiryTimer();
    if (
      engagedSysId !== sysid ||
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
        scheduleLeaseExpiryTimer(sysid, session);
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
        scheduleLeaseExpiryTimer(sysid, session);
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

  function resolveLiveVehicleForSysId(
    sysid: number,
    vehicle?: VehicleEntityState | null,
  ): VehicleEntityState | null {
    return (
      vehicle ??
      (activeSysId === sysid && activeEntityId
        ? skgStore.getCommandableVehicle(activeEntityId)
        : null) ??
      (engagedSysId === sysid && engagedEntityId
        ? skgStore.getCommandableVehicle(engagedEntityId)
        : null) ??
      skgStore.commandableVehicles.find((v) => v.sysid === sysid) ??
      null
    );
  }

  function resolveActiveSafety(
    sysid: number,
    vehicle?: VehicleEntityState | null,
  ): LiveActuationSafety | null {
    const resolvedVehicle = resolveLiveVehicleForSysId(sysid, vehicle);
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

  function verifyEngagedVehicleLive(sysid: number): boolean {
    if (engagedSysId !== sysid) {
      return false;
    }
    if (leaseAccepted && !hasSessionOrRenewalWindow()) {
      expireConfirmedLeaseLocal(sysid);
      return false;
    }
    const liveSafety = resolveActiveSafety(sysid);
    if (!liveSafety) {
      void disengageTeleop({ sendZero: true });
      return false;
    }
    syncActiveAttitudeState(sysid, liveSafety.hasAttitude, false);
    const gateReason = computeSigningMotionGateReasonForSysId(
      sysid,
      liveSafety,
    );
    if (gateReason !== null) {
      if (activeSysId === sysid && gateReason === "clock_sync_unlocked") {
        activeClockSyncLocked = false;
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
        sysid,
        "direct-crsf-override",
        "P1 RC PILOT OVERRIDE preempted teleop — click Engage Teleop after P2 returns",
      );
    } else if (liveSafety.authority === "mcu-failsafe") {
      applyPreemptionEdge(
        sysid,
        "mcu-failsafe",
        "P0 MCU FAILSAFE preempted teleop — click Engage Teleop after recovery",
      );
    } else if (liveSafety.linkLost) {
      applyPreemptionEdge(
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
    if (engagedSysId !== sysid || engagedSession === null) {
      return Promise.resolve(false);
    }
    const sentPerf = perfNow();
    if (!engageFlag) {
      if (!leaseAccepted || !verifyEngagedVehicleLive(sysid)) {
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
      scheduleLeaseExpiryTimer(sysid, session);
    }
    return client
      .submitTeleop({
        sysid,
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
      })
      .then(
        (res) => {
          onSettledBeforeFollowup?.();
          if (engagedSession === session && !engageFlag) {
            removeInFlightRenewal(seq);
          }
          if (!res.ok) {
            if (
              engagedSession !== session ||
              engagedSysId !== sysid ||
              res.error.code === "teleop_seq_superseded"
            ) {
              if (engagedSession === session && engagedSysId === sysid) {
                if (!hasSessionOrRenewalWindow()) {
                  expireConfirmedLeaseLocal(sysid);
                } else {
                  scheduleLeaseExpiryTimer(sysid, session);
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
              preemptBySysId.set(sysid, {
                sysid,
                source: "direct-crsf-override",
                message: res.error.message,
                latchedAtMs: now(),
              });
            }
            return false;
          }
          if (engagedSession !== session || engagedSysId !== sysid) {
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
            scheduleLeaseExpiryTimer(sysid, session);
            return false;
          }
          if (engageFlag) {
            if (!verifyEngagedVehicleLive(sysid)) {
              return false;
            }
            confirmedLeaseDeadlinePerf = nextDeadline;
            leaseAccepted = true;
            startTeleopTimer(sysid);
            scheduleLeaseExpiryTimer(sysid, session);
            if (
              heldKeys.size > 0 ||
              nextDeadline - perfNow() <= teleopIntervalMs * 2
            ) {
              triggerConfirmedTimerRenewal(sysid);
            }
          } else {
            const wasUnconfirmed = !leaseConfirmed;
            confirmedLeaseDeadlinePerf = nextDeadline;
            scheduleLeaseExpiryTimer(sysid, session);
            if (
              wasUnconfirmed ||
              nextDeadline - perfNow() <= teleopIntervalMs * 2
            ) {
              triggerConfirmedTimerRenewal(sysid);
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

  function triggerConfirmedTimerRenewal(sysid: number, gen = timerGen): void {
    if (engagedSysId !== sysid) {
      stopTeleopTimer();
      return;
    }
    if (!verifyEngagedVehicleLive(sysid)) {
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
    void dispatchTeleopNudge(sysid, false, undefined, releaseSlot).finally(
      releaseSlot,
    );
  }

  function startTeleopTimer(sysid: number): void {
    stopTeleopTimer();
    const gen = timerGen;
    teleopTimer = setIntervalFn(() => {
      triggerConfirmedTimerRenewal(sysid, gen);
    }, teleopIntervalMs);
  }

  function applyPreemptionEdge(
    sysid: number,
    source: ControlAuthority | "link-lost",
    message: string,
  ): void {
    const startPerf = perfNow();
    const wasEngaged = engagedSysId === sysid;
    let mutated = false;
    if (wasEngaged) {
      clearEngagedSessionLocal();
      mutated = true;
    } else if (activeSysId === sysid) {
      resetStickState();
    }
    if (wasEngaged || source !== "link-lost") {
      const existing = preemptBySysId.get(sysid);
      if (!existing || existing.source !== source || wasEngaged) {
        preemptBySysId.set(sysid, {
          sysid,
          source,
          message,
          latchedAtMs: now(),
        });
        mutated = true;
      }
    }
    const existingOpt = optimisticBySysId.get(sysid);
    if (
      existingOpt &&
      existingOpt.record.phase === "pending" &&
      existingOpt.inferredRecord === null
    ) {
      const matchingEntity = skgStore.entities.get(existingOpt.record.id);
      const matchingGraphCmd = matchingEntity
        ? parseVehicleCommandEntity(matchingEntity)
        : null;
      const supersededByNewer =
        findNewerGraphCommand(sysid, existingOpt) !== null;
      if (
        !supersededByNewer &&
        (!matchingGraphCmd || matchingGraphCmd.phase === "pending")
      ) {
        optimisticBySysId.set(sysid, {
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

  function statusScopeKey(sysid?: number): StatusScopeKey {
    return sysid !== undefined ? sysid : "global";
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

  function isEffectiveClockSyncLocked(
    sysid: number,
    safety: LiveActuationSafety | null,
  ): boolean {
    if (unconfirmedClockSysIds.has(sysid)) {
      return false;
    }
    if (!safety) {
      return activeSysId === sysid ? activeClockSyncLocked : false;
    }
    if (safety.clockSyncLocked) {
      return true;
    }
    // If a non-heartbeat link_restored event still overlays an older SKG snapshot,
    // allow an authoritative host GET /control/status clock_sync_locked=true sampled
    // at or after that restoration to confirm lock without overriding any newer unlock.
    const latestEv = findLatestControlTransitionEvent(
      telemetryStore.events,
      sysid,
    );
    const hostConfirmedMs = hostConfirmedClockLockMsBySysId.get(sysid);
    if (
      latestEv !== null &&
      latestEv.kind === "link_restored" &&
      latestEv.msg_id !== 0 &&
      hostConfirmedMs !== undefined &&
      hostConfirmedMs >= latestEv.timestamp
    ) {
      return true;
    }
    return false;
  }

  function computeSigningMotionGateReasonForSysId(
    sysid: number,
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
    if (statusPendingSysIds.has(sysid) || !statusKnownSysIds.has(sysid)) {
      return "status_pending";
    }
    const deadline = holdoffDeadlinePerfBySysId.get(sysid);
    if (
      deadline !== undefined &&
      Math.max(0, Math.ceil(deadline - perfNow())) > 0
    ) {
      return "warmup_holdoff";
    }
    if (!isEffectiveClockSyncLocked(sysid, liveSafety)) {
      return "clock_sync_unlocked";
    }
    return null;
  }

  function isTransitionEventCurrent(ev: TransitionEvent): boolean {
    const latestEv = findLatestControlTransitionEvent(
      telemetryStore.events,
      ev.sysid,
    );
    if (latestEv !== null && !isControlEventNewerOrEqual(ev, latestEv)) {
      return false;
    }
    const vehicle = resolveLiveVehicleForSysId(ev.sysid);
    if (vehicle) {
      const skgStateMs = vehicle.stateObservedAt
        ? Date.parse(vehicle.stateObservedAt)
        : Number.NaN;
      if (Number.isFinite(skgStateMs)) {
        const effMs = effectiveEventTimestampMs(telemetryStore.events, ev);
        if (effMs < skgStateMs) {
          return false;
        }
      }
    }
    return true;
  }

  function activeHoldoffRemainingMsAt(nowPerf: number): number {
    if (!signingActive || activeSysId === null) {
      return 0;
    }
    const deadline = holdoffDeadlinePerfBySysId.get(activeSysId);
    if (deadline === undefined) {
      return 0;
    }
    return Math.max(0, Math.ceil(deadline - nowPerf));
  }

  function syncHoldoffCountdownTimer(): void {
    if (disposed || !signingActive || activeSysId === null) {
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

  function scheduleStatusRetry(sysid?: number): void {
    if (disposed || typeof client.getStatus !== "function") {
      return;
    }
    const scope = statusScopeKey(sysid);
    clearStatusRetryTimerForScope(scope);
    const timer = setTimeout(() => {
      statusRetryTimersByScope.delete(scope);
      if (disposed) {
        return;
      }
      if (
        sysid !== undefined &&
        activeSysId !== null &&
        activeSysId !== sysid
      ) {
        return;
      }
      const targetSysId = sysid ?? activeSysId ?? undefined;
      void refreshSigningStatus(targetSysId);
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
    if (!signingActive || activeSysId === null) {
      return false;
    }
    return (
      statusPendingSysIds.has(activeSysId) ||
      !statusKnownSysIds.has(activeSysId)
    );
  }

  function computeSigningMotionGateReason(): SigningMotionGateReason | null {
    if (typeof client.getStatus !== "function") {
      return null;
    }
    if (!signingStatusKnown) {
      return "status_pending";
    }
    if (!signingActive || activeSysId === null) {
      return null;
    }
    if (isSigningStatusPendingForActive()) {
      return "status_pending";
    }
    if (activeHoldoffRemainingMsAt(holdoffTickPerf) > 0) {
      return "warmup_holdoff";
    }
    if (unconfirmedClockSysIds.has(activeSysId) || !activeClockSyncLocked) {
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

  async function refreshSigningStatus(sysid?: number): Promise<void> {
    if (disposed || typeof client.getStatus !== "function") {
      return;
    }
    const scope = statusScopeKey(sysid);
    clearStatusRetryTimerForScope(scope);
    const epoch = hostSessionEpoch;
    const reqStartedPerf = perfNow();
    const seq = (statusFetchSeqByScope.get(scope) ?? 0) + 1;
    statusFetchSeqByScope.set(scope, seq);
    if (sysid !== undefined && (signingActive || !signingStatusKnown)) {
      statusPendingSysIds.add(sysid);
    }
    const resp = await client.getStatus(sysid);
    if (
      disposed ||
      epoch !== hostSessionEpoch ||
      seq < (statusFetchSeqByScope.get(scope) ?? 0)
    ) {
      return;
    }
    if (!resp.ok) {
      if (
        (signingActive || !signingStatusKnown) &&
        (sysid === undefined || activeSysId === sysid)
      ) {
        scheduleStatusRetry(sysid);
      }
      return;
    }
    const rawResult = resp.result as unknown;
    if (
      !isRecord(rawResult) ||
      typeof rawResult.signing_active !== "boolean" ||
      !Array.isArray(rawResult.vehicles)
    ) {
      if (sysid !== undefined) {
        statusKnownSysIds.delete(sysid);
        statusPendingSysIds.add(sysid);
      }
      if (sysid === undefined || activeSysId === sysid) {
        scheduleStatusRetry(sysid);
      }
      return;
    }

    const receivedAtPerf = perfNow();
    const serverNowMs =
      typeof rawResult.server_now_ms === "number" &&
      Number.isFinite(rawResult.server_now_ms)
        ? rawResult.server_now_ms
        : null;
    const nextSigningActive = rawResult.signing_active;
    if (!nextSigningActive) {
      signingStatusKnown = true;
      signingActive = false;
      statusPendingSysIds.clear();
      statusKnownSysIds.clear();
      holdoffDeadlinePerfBySysId.clear();
      unconfirmedClockSysIds.clear();
      hostConfirmedClockLockMsBySysId.clear();
      clearAllStatusRetryTimers();
      stopHoldoffCountdownTimer();
      return;
    }

    signingStatusKnown = true;
    signingActive = true;

    // An unfiltered startup/global read only establishes host signing_active without
    // overwriting or clearing per-vehicle holdoff deadlines or pending requests.
    if (sysid === undefined) {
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
        activeSysId !== null &&
        !statusKnownSysIds.has(activeSysId) &&
        !statusPendingSysIds.has(activeSysId)
      ) {
        void refreshSigningStatus(activeSysId);
      }
      return;
    }

    let matchedRequested = false;
    for (const rawVehicle of rawResult.vehicles) {
      if (!isValidControlStatusVehicle(rawVehicle)) {
        continue;
      }
      if (rawVehicle.sysid !== sysid) {
        continue;
      }
      matchedRequested = true;
      holdoffDeadlinePerfBySysId.set(
        rawVehicle.sysid,
        receivedAtPerf + rawVehicle.holdoff_remaining_ms,
      );
      statusKnownSysIds.add(rawVehicle.sysid);
      statusPendingSysIds.delete(rawVehicle.sysid);
      if (rawVehicle.clock_sync_locked) {
        unconfirmedClockSysIds.delete(rawVehicle.sysid);
        hostConfirmedClockLockMsBySysId.set(
          rawVehicle.sysid,
          serverNowMs ?? now(),
        );
        if (activeSysId === rawVehicle.sysid) {
          const liveSafety = resolveActiveSafety(rawVehicle.sysid);
          activeClockSyncLocked = isEffectiveClockSyncLocked(
            rawVehicle.sysid,
            liveSafety,
          );
        }
      } else if (!rawVehicle.link_lost) {
        // Guard against a delayed HTTP status response sampled before a newer
        // confirmed locked heartbeat or fleet snapshot arrived.
        const liveSafety = resolveActiveSafety(rawVehicle.sysid);
        const newerLockedSinceReq =
          (lastConfirmedLockedPerfBySysId.get(rawVehicle.sysid) ?? -Infinity) >
          reqStartedPerf;
        const newerLockedByWall =
          serverNowMs !== null &&
          liveSafety !== null &&
          liveSafety.clockSyncLocked &&
          liveSafety.stateObservedMs !== null &&
          liveSafety.stateObservedMs > serverNowMs;
        if (!newerLockedSinceReq && !newerLockedByWall) {
          unconfirmedClockSysIds.add(rawVehicle.sysid);
          if (activeSysId === rawVehicle.sysid) {
            activeClockSyncLocked = false;
          }
        }
      }
    }

    if (!matchedRequested) {
      statusKnownSysIds.delete(sysid);
      statusPendingSysIds.add(sysid);
      if (activeSysId === sysid) {
        scheduleStatusRetry(sysid);
      }
    } else if (activeSysId === sysid && unconfirmedClockSysIds.has(sysid)) {
      // Keep the selected vehicle's status refresh alive until the host confirms
      // a current-link locked heartbeat (including when heartbeat flags are unchanged).
      scheduleStatusRetry(sysid);
    }
    syncHoldoffCountdownTimer();
  }

  function invalidateSigningStatusForSysId(sysid: number): void {
    if (typeof client.getStatus !== "function") {
      return;
    }
    clearStatusRetryTimerForScope(sysid);
    statusKnownSysIds.delete(sysid);
    holdoffDeadlinePerfBySysId.delete(sysid);
    hostConfirmedClockLockMsBySysId.delete(sysid);
    if (signingActive || !signingStatusKnown) {
      statusPendingSysIds.add(sysid);
    }
  }

  function resetHostSigningSession(refetchSysId?: number): void {
    if (typeof client.getStatus !== "function") {
      return;
    }
    hostSessionEpoch += 1;
    clearAllStatusRetryTimers();
    stopHoldoffCountdownTimer();
    signingStatusKnown = false;
    signingActive = false;
    statusKnownSysIds.clear();
    statusPendingSysIds.clear();
    holdoffDeadlinePerfBySysId.clear();
    unconfirmedClockSysIds.clear();
    hostConfirmedClockLockMsBySysId.clear();
    lastConfirmedLockedPerfBySysId.clear();
    lastSeenLockedSkgStateMsBySysId.clear();
    if (refetchSysId !== undefined) {
      statusPendingSysIds.add(refetchSysId);
      void refreshSigningStatus(refetchSysId);
    } else {
      void refreshSigningStatus();
    }
  }

  if (typeof client.getStatus === "function") {
    void refreshSigningStatus();
  }

  const unsubscribeFeedReset =
    telemetryStore.onFeedReset?.(() => {
      resetHostSigningSession(activeSysId ?? undefined);
    }) ?? null;

  const unsubscribeTransitions =
    telemetryStore.onTransitionEvent?.((ev) => {
      if (!isTransitionEventCurrent(ev)) {
        return;
      }
      if (ev.kind === "link_lost") {
        applyPreemptionEdge(
          ev.sysid,
          "link-lost",
          `UXS #${ev.sysid} link lost — teleop disengaged`,
        );
        unconfirmedClockSysIds.delete(ev.sysid);
        invalidateSigningStatusForSysId(ev.sysid);
        return;
      }
      if (ev.kind === "link_restored") {
        if (ev.msg_id !== 0) {
          unconfirmedClockSysIds.add(ev.sysid);
        } else if (ev.flags.clock_sync_locked) {
          unconfirmedClockSysIds.delete(ev.sysid);
          lastConfirmedLockedPerfBySysId.set(ev.sysid, perfNow());
        }
        invalidateSigningStatusForSysId(ev.sysid);
        if (typeof client.getStatus === "function") {
          void refreshSigningStatus(ev.sysid);
        }
      } else if (ev.kind === "heartbeat_edge" && ev.msg_id === 0) {
        unconfirmedClockSysIds.delete(ev.sysid);
        if (ev.flags.clock_sync_locked) {
          lastConfirmedLockedPerfBySysId.set(ev.sysid, perfNow());
        }
      }

      const liveSafety = resolveActiveSafety(ev.sysid);
      const resolvedClockLocked = liveSafety
        ? isEffectiveClockSyncLocked(ev.sysid, liveSafety)
        : !unconfirmedClockSysIds.has(ev.sysid) && ev.flags.clock_sync_locked;
      if (activeSysId === ev.sysid) {
        activeClockSyncLocked = resolvedClockLocked;
      }
      if (engagedSysId === ev.sysid && signingActive && !resolvedClockLocked) {
        lastError = `UXS #${ev.sysid} clock sync unlocked — teleop disengaged`;
        void disengageTeleop({ sendZero: true });
      }
      if (ev.authority === "direct-crsf-override") {
        applyPreemptionEdge(
          ev.sysid,
          "direct-crsf-override",
          "P1 RC PILOT OVERRIDE preempted teleop — click Engage Teleop after P2 returns",
        );
        return;
      }
      if (ev.authority === "mcu-failsafe") {
        applyPreemptionEdge(
          ev.sysid,
          "mcu-failsafe",
          "P0 MCU FAILSAFE preempted teleop — click Engage Teleop after recovery",
        );
        return;
      }
      if (
        engagedSysId === ev.sysid &&
        (ev.link_tier === "mesh-supervisory" ||
          !ev.armed ||
          ev.authority !== "companion-teleop")
      ) {
        clearEngagedSessionLocal();
      }
    }) ?? null;

  function syncActiveAttitudeState(
    sysid: number,
    hasAttitude: boolean,
    dispatchZeroOnFallback: boolean,
  ): void {
    if (activeSysId !== sysid) {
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
      if (kin.sysid !== activeSysId) {
        return;
      }
      const liveSafety = resolveActiveSafety(kin.sysid);
      const hasAttitude = liveSafety
        ? liveSafety.hasAttitude
        : (telemetryStore.getKinematics(kin.sysid)?.has_attitude ?? false);
      syncActiveAttitudeState(kin.sysid, hasAttitude, true);
    }) ?? null;

  async function sendStopRelease(
    sysid: number,
    session?: string,
    seq?: number,
  ): Promise<void> {
    teleopPacketsSent += 1;
    await client.submitTeleop({
      sysid,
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
      const targetSysId = opts.sysid ?? engagedSysId ?? activeSysId;
      if (
        engagedSession === targetSession &&
        (opts.sysid === undefined || engagedSysId === opts.sysid)
      ) {
        const stopSeq = teleopSeq + 1;
        clearEngagedSessionLocal();
        if (targetSysId !== null && sendZero) {
          await sendStopRelease(targetSysId, targetSession, stopSeq);
        }
        return;
      }
      if (targetSysId !== null && sendZero) {
        await sendStopRelease(targetSysId, targetSession);
      }
      return;
    }
    const prevSysId = engagedSysId;
    const prevSession = engagedSession ?? undefined;
    const stopSeq = prevSession !== undefined ? teleopSeq + 1 : undefined;
    clearEngagedSessionLocal();
    if (prevSysId !== null && sendZero) {
      await sendStopRelease(prevSysId, prevSession, stopSeq);
    }
  }

  function reconcileVehicle(
    vehicle: VehicleEntityState | null,
    freshnessContext?: FleetFreshnessContext,
  ): LiveActuationSafety | null {
    lastFreshnessContext = freshnessContext;
    if (!vehicle || vehicle.poisoned) {
      untrack(() => {
        const prevEngaged = engagedSysId;
        if (activeSysId !== null) {
          activeSysId = null;
        }
        activeEntityId = null;
        activeHasAttitude = false;
        if (frame === "body-ned") {
          frame = "local-ned";
        }
        if (prevEngaged !== null) {
          void disengageTeleop({ sendZero: true });
        } else {
          resetStickState();
        }
      });
      return null;
    }

    const safety = resolveLiveActuationSafety(
      vehicle,
      telemetryStore,
      skgStore,
      freshnessContext,
      now(),
    );

    untrack(() => {
      const prevSysId = activeSysId;
      const sysIdChanged = activeSysId !== vehicle.sysid;
      const telemetryReconnected =
        telemetryStore.reconnectCount !== lastTelemetryReconnectCount;
      const skgReconnected =
        lastSkgStatus !== "connected" && skgStore.status === "connected";
      const linkRestoredEdge =
        !sysIdChanged && lastActiveLinkLost && !safety.linkLost;
      lastTelemetryReconnectCount = telemetryStore.reconnectCount;
      lastSkgStatus = skgStore.status;
      lastActiveLinkLost = safety.linkLost;

      if (sysIdChanged) {
        const prevEngaged = engagedSysId;
        activeSysId = vehicle.sysid;
        lastError = null;
        if (prevEngaged !== null && prevEngaged !== vehicle.sysid) {
          void disengageTeleop({ sendZero: true });
        }
      }
      activeEntityId = vehicle.id;
      const skgObsMs = vehicle.stateObservedAt
        ? Date.parse(vehicle.stateObservedAt)
        : Number.NaN;
      if (
        vehicle.healthFlags.clock_sync_locked &&
        Number.isFinite(skgObsMs) &&
        skgObsMs >
          (lastSeenLockedSkgStateMsBySysId.get(vehicle.sysid) ?? -Infinity)
      ) {
        lastSeenLockedSkgStateMsBySysId.set(vehicle.sysid, skgObsMs);
        lastConfirmedLockedPerfBySysId.set(vehicle.sysid, perfNow());
      }
      activeClockSyncLocked = isEffectiveClockSyncLocked(vehicle.sysid, safety);
      syncActiveAttitudeState(vehicle.sysid, safety.hasAttitude, true);

      if (typeof client.getStatus === "function") {
        if (telemetryReconnected || skgReconnected) {
          resetHostSigningSession(vehicle.sysid);
        } else {
          const needsAdmissionFetch =
            signingActive &&
            !statusKnownSysIds.has(vehicle.sysid) &&
            !statusPendingSysIds.has(vehicle.sysid);
          const needsUnconfirmedPoll =
            signingActive &&
            unconfirmedClockSysIds.has(vehicle.sysid) &&
            !statusRetryTimersByScope.has(vehicle.sysid);
          if (
            sysIdChanged ||
            prevSysId === null ||
            linkRestoredEdge ||
            needsAdmissionFetch ||
            needsUnconfirmedPoll
          ) {
            if (linkRestoredEdge) {
              invalidateSigningStatusForSysId(vehicle.sysid);
            }
            void refreshSigningStatus(vehicle.sysid);
          } else {
            syncHoldoffCountdownTimer();
          }
        }
      }

      if (safety.authority === "direct-crsf-override") {
        applyPreemptionEdge(
          vehicle.sysid,
          "direct-crsf-override",
          "P1 RC PILOT OVERRIDE preempted teleop — click Engage Teleop after P2 returns",
        );
      } else if (safety.authority === "mcu-failsafe") {
        applyPreemptionEdge(
          vehicle.sysid,
          "mcu-failsafe",
          "P0 MCU FAILSAFE preempted teleop — click Engage Teleop after recovery",
        );
      } else if (safety.linkLost && engagedSysId === vehicle.sysid) {
        applyPreemptionEdge(
          vehicle.sysid,
          "link-lost",
          `UXS #${vehicle.sysid} link lost — teleop disengaged`,
        );
      } else if (
        engagedSysId === vehicle.sysid &&
        (safety.isSupervisoryOnly ||
          !safety.armed ||
          safety.authority !== "companion-teleop")
      ) {
        clearEngagedSessionLocal();
      } else if (engagedSysId === vehicle.sysid && !safety.fresh) {
        lastError = `UXS #${vehicle.sysid} telemetry is stale (${safety.statusLabel}) — teleop disengaged`;
        void disengageTeleop({ sendZero: true });
      } else if (engagedSysId === vehicle.sysid) {
        const reconcileGateReason = computeSigningMotionGateReasonForSysId(
          vehicle.sysid,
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

    stopTeleopTimer();
    lastError = null;
    preemptBySysId.delete(vehicle.sysid);
    engageCounter += 1;
    const session = `s${vehicle.sysid}-e${engageCounter}-${now()}`;
    activeSysId = vehicle.sysid;
    activeEntityId = vehicle.id;
    engagedSysId = vehicle.sysid;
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

    const ok = await dispatchTeleopNudge(vehicle.sysid, true, {
      observedMs: safety.stateObservedMs,
      observationRev: safety.observationRev,
      authorityIncarnation: safety.authorityIncarnation,
      authorityEpoch: safety.authorityEpoch,
    });
    if (!ok || engagedSysId !== vehicle.sysid || engagedSession !== session) {
      if (engagedSysId === vehicle.sysid && engagedSession === session) {
        clearEngagedSessionLocal();
      }
      return false;
    }
    return true;
  }

  function setPadVector(normX: number, normY: number, dragging: boolean): void {
    if (
      engagedSysId === null ||
      engagedSysId !== activeSysId ||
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
    if (engagedSysId !== null && leaseAccepted) {
      if (hasConfirmedLeaseForDispatch()) {
        void dispatchTeleopNudge(engagedSysId, false);
      } else if (!hasPendingRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
      }
    }
  }

  function handlePadKeyDown(event: PadKeyEventLike): boolean {
    if (
      engagedSysId === null ||
      engagedSysId !== activeSysId ||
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
    void dispatchTeleopNudge(engagedSysId, false);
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
    if (engagedSysId !== null && leaseAccepted) {
      if (hasConfirmedLeaseForDispatch()) {
        void dispatchTeleopNudge(engagedSysId, false);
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
    if (hadMovement && engagedSysId !== null && leaseAccepted) {
      if (hasConfirmedLeaseForDispatch()) {
        void dispatchTeleopNudge(engagedSysId, false);
      } else if (!hasPendingRenewalWindow()) {
        expireConfirmedLeaseLocal(engagedSysId);
      }
    }
  }

  function handleFocusLoss(): void {
    if (engagedSysId !== null) {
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
      engagedSysId === vehicle.sysid &&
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
      { seq: submitSeq, sysid: vehicle.sysid, action },
    ];
    submittingAction = action;
    commandRequestsSent += 1;

    const payload: ControlCommandRequest = {
      sysid: vehicle.sysid,
      action,
      ...(params.param1 !== undefined ? { param1: params.param1 } : {}),
      ...(params.param2 !== undefined ? { param2: params.param2 } : {}),
      ...(params.param3 !== undefined ? { param3: params.param3 } : {}),
    };

    const priorGraphIds = new SvelteSet<string>();
    const previouslySeen = seenCommandIdsBySysId.get(vehicle.sysid);
    if (previouslySeen) {
      for (const prevId of previouslySeen) {
        priorGraphIds.add(prevId);
      }
    }
    for (const entity of skgStore.entities.values()) {
      const parsed = parseVehicleCommandEntity(entity);
      if (parsed && parsed.sysid === vehicle.sysid) {
        priorGraphIds.add(parsed.id);
      }
    }

    try {
      const resp = await client.submitCommand(payload);
      if (resp.ok) {
        const resolvedSysid = resp.result.sysid;
        const cmdId = resp.result.command_id;
        const newInst = parseCommandEntityInstance(cmdId);
        rememberCommandId(resolvedSysid, cmdId);
        recordCommandSubmitSeq(cmdId, submitSeq);
        priorGraphIds.delete(cmdId);
        const existingOpt = optimisticBySysId.get(resolvedSysid);
        const prevResolvedSeq =
          latestResolvedSeqBySysId.get(resolvedSysid) ?? 0;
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
            latestResolvedSeqBySysId.set(resolvedSysid, submitSeq);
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
            cmdId: resp.result.cmd_id,
            action: resp.result.action,
            phase: resp.result.phase,
            ackResult: wireAckResult,
            detail: resp.result.detail,
            issuedMs: resp.result.issued_ms,
            updatedMs: resp.result.issued_ms,
            kvRevision: 0,
          };
          optimisticBySysId.set(resolvedSysid, {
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
    get engaged() {
      return (
        leaseConfirmed &&
        engagedSysId !== null &&
        engagedSysId === activeSysId &&
        hasConfirmedLeaseForDispatch()
      );
    },
    get engagedSysId() {
      return leaseConfirmed && hasConfirmedLeaseForDispatch()
        ? engagedSysId
        : null;
    },
    get engagedSession() {
      return leaseAccepted &&
        engagedSysId !== null &&
        engagedSysId === activeSysId &&
        hasSessionOrRenewalWindow()
        ? engagedSession
        : null;
    },
    get leaseRenewalPending() {
      return (
        engagedSysId !== null &&
        engagedSysId === activeSysId &&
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
      if (activeSysId !== null) {
        const liveSafety = resolveActiveSafety(activeSysId);
        if (liveSafety) {
          syncActiveAttitudeState(activeSysId, liveSafety.hasAttitude, true);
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
      const prevSysId = engagedSysId;
      const prevSession = engagedSession ?? undefined;
      const stopSeq = prevSession !== undefined ? teleopSeq + 1 : undefined;
      clearEngagedSessionLocal();
      unsubscribeFeedReset?.();
      unsubscribeTransitions?.();
      unsubscribeKinematics?.();
      if (prevSysId !== null) {
        void sendStopRelease(prevSysId, prevSession, stopSeq);
      }
    },
  };
}
