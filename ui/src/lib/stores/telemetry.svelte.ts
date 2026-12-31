// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Complete 360 Studio
// Copyright (c) 2026 boxbotix
//
// Provenance: Adapted from latest-wins WebSocket telemetry store pattern in
// C360Studio/semboids ui/src/lib/stores/flock.svelte.ts
// @ 37dbdb088438a2601c8556d012ab2c33bec85da2 (MIT).

import {
  type CompanionMode,
  type ControlAuthority,
  type HealthFlags,
  type LinkTier,
  MAX_MISSION_WIRE_SEQ,
  MAX_TRACKED_VEHICLE_KEYS,
  MISSION_UNREACHED_SEQ,
  type UxsDomainKind,
  type UxsMissionState,
  formatVehicleKey,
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
  isValidVehicleSysId,
  parseFiniteTuple3,
  parseFiniteTuple4,
  parseHealthFlags,
  parseVehicleEntityId,
  parseVehicleKey,
} from "../uxs";
import {
  ManagedWebSocketClient,
  type WebSocketLike,
  type WsConnectionStatus,
} from "./ws-client";

export const DEFAULT_TELEMETRY_WS_PATH = "/ws/telemetry";
export const DEFAULT_EVENT_RING_CAPACITY = 100;

const EMPTY_VEHICLE_KEY_SET: ReadonlySet<string> = new Set<string>();

export const TRANSITION_EVENT_KINDS = [
  "heartbeat_edge",
  "failsafe_increment",
  "statustext",
  "mission_current_edge",
  "mission_item_reached",
  "link_lost",
  "link_restored",
] as const;
export type TransitionEventKind = (typeof TRANSITION_EVENT_KINDS)[number];

export interface VehicleKinematics {
  vehicle_key?: string;
  endpoint?: string;
  sysid: number;
  domain: UxsDomainKind;
  seq: number;
  msg_id: number;
  quat_wxyz: [number, number, number, number];
  has_attitude: boolean;
  body_rates: [number, number, number];
  ned_xyz: [number, number, number];
  has_local_pos: boolean;
  has_explicit_local_pos?: boolean;
  local_pos_confirmed_at_ms?: number | null;
  local_pos_observed_at_ms?: number | null;
  local_pos_received_at_ms?: number | null;
  ned_vel: [number, number, number];
  lat_lon_alt: [number, number, number];
  has_global_pos: boolean;
  global_pos_observed_at_ms?: number | null;
  hdg_deg: number;
  has_heading: boolean;
  timestamp: number;
  receivedAtMs: number;
}

export interface StatusTextPayload {
  severity: number;
  text: string;
  id: number;
  chunk_seq: number;
}

export interface MissionEventPayload {
  state: UxsMissionState;
  seq: number;
  total: number;
  reached_seq: number;
}

export interface TransitionEvent {
  vehicle_key?: string;
  endpoint?: string;
  sysid: number;
  entity_id: string;
  domain: UxsDomainKind;
  seq: number;
  msg_id: number;
  kind: TransitionEventKind;
  reasons: readonly string[];
  armed: boolean;
  authority: ControlAuthority;
  prev_authority?: ControlAuthority;
  authority_incarnation?: string;
  authority_epoch?: number;
  observation_rev?: number;
  companion_mode: CompanionMode;
  link_tier: LinkTier;
  flags: HealthFlags;
  failsafes: number;
  status_text?: StatusTextPayload;
  mission?: MissionEventPayload;
  timestamp: number;
}

export interface VehicleTelemetryLinkState {
  readonly vehicleKey?: string;
  readonly endpoint?: string;
  readonly sysid: number;
  readonly linkLost: boolean;
  readonly linkLostAtMs: number | null;
  readonly linkLostTimestamp: number | null;
  readonly lastPacketTimestamp: number | null;
  readonly lastPacketReceivedAtMs: number | null;
}

export interface TelemetryStoreOptions {
  url?: string;
  maxEvents?: number;
  maxVehicles?: number;
  keepaliveIntervalMs?: number;
  initialBackoffMs?: number;
  maxBackoffMs?: number;
  now?: () => number;
  createSocket?: (url: string) => WebSocketLike;
}

export interface TelemetryStore {
  readonly status: WsConnectionStatus;
  readonly url: string;
  readonly vehicleCount: number;
  readonly trackedLinkCount?: number;
  readonly events: readonly TransitionEvent[];
  readonly reconnectCount: number;
  readonly lastDisconnectedAt: number | null;
  readonly droppedOutOfOrderCount: number;
  readonly malformedFrameCount: number;
  connect(overrideUrl?: string): void;
  disconnect(): void;
  getKinematics(keyOrSysId: number | string): VehicleKinematics | undefined;
  getLinkState(
    keyOrSysId: number | string,
  ): VehicleTelemetryLinkState | undefined;
  kinematicsEntries(): IterableIterator<[number, VehicleKinematics]>;
  kinematicsByKeyEntries?(): IterableIterator<[string, VehicleKinematics]>;
  getVehicleKeysForSysId?(sysid: number): ReadonlySet<string>;
  hasCurrentSessionSample?(keyOrSysId: number | string): boolean;
  hasCurrentSessionKinematics?(keyOrSysId: number | string): boolean;
  hasCurrentSessionLinkReceipt?(keyOrSysId: number | string): boolean;
  safetyEventsSnapshot?(): readonly TransitionEvent[];
  getLatestSafetyEvent?(
    keyOrSysId: number | string,
  ): TransitionEvent | undefined;
  onKinematicsAccepted(
    listener: (frame: VehicleKinematics) => void,
  ): () => void;
  onTransitionEvent?(listener: (event: TransitionEvent) => void): () => void;
  onVehicleEvicted?(listener: (vehicleKey: string) => void): () => void;
  onFeedReset?(listener: () => void): () => void;
  ingestRawFrame(rawText: string): void;
  clearEvents(): void;
  reset(): void;
}

function isTransitionEventKind(value: unknown): value is TransitionEventKind {
  return (
    typeof value === "string" &&
    (TRANSITION_EVENT_KINDS as readonly string[]).includes(value)
  );
}

function parseStatusText(value: unknown): StatusTextPayload | null {
  if (!isRecord(value)) {
    return null;
  }
  if (
    !isNonNegativeInt(value.severity) ||
    value.severity > 255 ||
    typeof value.text !== "string" ||
    !isNonNegativeInt(value.id) ||
    value.id > 65535 ||
    !isNonNegativeInt(value.chunk_seq) ||
    value.chunk_seq > 255
  ) {
    return null;
  }
  return {
    severity: value.severity,
    text: value.text,
    id: value.id,
    chunk_seq: value.chunk_seq,
  };
}

function parseMissionEvent(value: unknown): MissionEventPayload | null {
  if (!isRecord(value)) {
    return null;
  }
  if (
    !isUxsMissionState(value.state) ||
    !isNonNegativeInt(value.seq) ||
    value.seq > MAX_MISSION_WIRE_SEQ ||
    !isNonNegativeInt(value.total) ||
    value.total > MAX_MISSION_WIRE_SEQ ||
    typeof value.reached_seq !== "number" ||
    !Number.isInteger(value.reached_seq) ||
    !Number.isFinite(value.reached_seq) ||
    value.reached_seq < MISSION_UNREACHED_SEQ ||
    value.reached_seq > MAX_MISSION_WIRE_SEQ
  ) {
    return null;
  }
  return {
    state: value.state,
    seq: value.seq,
    total: value.total,
    reached_seq: value.reached_seq,
  };
}

function validateTelemetryIdentityFields(
  payload: Record<string, unknown>,
  expectedKey: string,
  expectedEndpoint: string | undefined,
  expectedSysId: number,
  expectedHasEndpoint: boolean,
  requireEntityId: boolean,
): boolean {
  if (payload.sysid !== expectedSysId) {
    return false;
  }
  if (payload.vehicle_key !== undefined) {
    if (
      typeof payload.vehicle_key !== "string" ||
      payload.vehicle_key !== expectedKey
    ) {
      return false;
    }
  }
  if (payload.endpoint !== undefined) {
    if (!expectedHasEndpoint || typeof payload.endpoint !== "string") {
      return false;
    }
    if (
      payload.endpoint !== expectedEndpoint ||
      formatVehicleKey(payload.endpoint, expectedSysId) !== expectedKey
    ) {
      return false;
    }
  }
  if (requireEntityId || payload.entity_id !== undefined) {
    if (!isValidEntityIdString(payload.entity_id)) {
      return false;
    }
    const parsedEntity = parseVehicleEntityId(payload.entity_id);
    if (parsedEntity === null || parsedEntity.vehicleKey !== expectedKey) {
      return false;
    }
  }
  return true;
}

function parseTelemetryPayload(
  payload: unknown,
  expectedKey: string,
  expectedEndpoint: string | undefined,
  expectedSysId: number,
  expectedHasEndpoint: boolean,
  receivedAtMs: number,
  priorLegacyAttitudeLatched: boolean,
  priorLegacyLocalPosConfirmedAtMs: number | null,
  priorLocalPosObservedAtMs: number | null,
  priorLocalPosReceivedAtMs: number | null,
  priorGlobalPosObservedAtMs: number | null,
): VehicleKinematics | null {
  if (!isRecord(payload)) {
    return null;
  }
  if (
    !validateTelemetryIdentityFields(
      payload,
      expectedKey,
      expectedEndpoint,
      expectedSysId,
      expectedHasEndpoint,
      false,
    ) ||
    !isUxsDomainKind(payload.domain) ||
    !isNonNegativeInt(payload.seq) ||
    payload.seq > 255 ||
    !isNonNegativeInt(payload.msg_id) ||
    (payload.has_attitude !== undefined &&
      typeof payload.has_attitude !== "boolean") ||
    (payload.has_local_pos !== undefined &&
      typeof payload.has_local_pos !== "boolean") ||
    (payload.has_heading !== undefined &&
      typeof payload.has_heading !== "boolean") ||
    typeof payload.has_global_pos !== "boolean" ||
    !isValidHeadingDeg(payload.hdg_deg) ||
    !isFiniteNumber(payload.timestamp)
  ) {
    return null;
  }
  const quat = parseFiniteTuple4(payload.quat_wxyz);
  const rates = parseFiniteTuple3(payload.body_rates);
  const ned = parseFiniteTuple3(payload.ned_xyz);
  const vel = parseFiniteTuple3(payload.ned_vel);
  const lla = parseFiniteTuple3(payload.lat_lon_alt);
  if (!quat || !rates || !ned || !vel || !lla) {
    return null;
  }
  if (!isValidLatLon(lla[0], lla[1])) {
    return null;
  }
  const quatNormSq =
    quat[0] * quat[0] +
    quat[1] * quat[1] +
    quat[2] * quat[2] +
    quat[3] * quat[3];
  const wrappedHdg = ((payload.hdg_deg % 360) + 360) % 360;
  const hdgDistFromNorth = Math.min(wrappedHdg, 360 - wrappedHdg);
  const hasNonZeroRates = rates[0] !== 0 || rates[1] !== 0 || rates[2] !== 0;
  const isLegacyUnmeasuredBirthQuat =
    payload.msg_id !== 31 &&
    Math.abs(quat[0] - 1) < 1e-9 &&
    Math.abs(quat[1]) < 1e-9 &&
    Math.abs(quat[2]) < 1e-9 &&
    Math.abs(quat[3]) < 1e-9 &&
    (hdgDistFromNorth > 0.5 ||
      (!hasNonZeroRates && !priorLegacyAttitudeLatched));
  const hasAttitude =
    typeof payload.has_attitude === "boolean"
      ? payload.has_attitude && quatNormSq >= 1e-6
      : quatNormSq >= 1e-6 && !isLegacyUnmeasuredBirthQuat;
  const hasExplicitLocalPos = typeof payload.has_local_pos === "boolean";
  const hasLocalPos = hasExplicitLocalPos
    ? (payload.has_local_pos as boolean)
    : payload.msg_id === 32 || priorLegacyLocalPosConfirmedAtMs !== null;
  const localPosConfirmedAtMs = hasExplicitLocalPos
    ? payload.has_local_pos
      ? payload.timestamp
      : null
    : payload.msg_id === 32
      ? payload.timestamp
      : priorLegacyLocalPosConfirmedAtMs;
  const localPosObservedAtMs = !hasLocalPos
    ? null
    : payload.msg_id === 32
      ? payload.timestamp
      : priorLocalPosObservedAtMs;
  const localPosReceivedAtMs = !hasLocalPos
    ? null
    : payload.msg_id === 32
      ? receivedAtMs
      : priorLocalPosReceivedAtMs;
  const globalPosObservedAtMs = !payload.has_global_pos
    ? null
    : payload.msg_id === 33
      ? payload.timestamp
      : priorGlobalPosObservedAtMs;
  const hasHeading =
    typeof payload.has_heading === "boolean"
      ? payload.has_heading || hasAttitude
      : hasAttitude || payload.hdg_deg !== 0;
  return {
    ...(expectedHasEndpoint ? { vehicle_key: expectedKey } : {}),
    ...(expectedEndpoint !== undefined ? { endpoint: expectedEndpoint } : {}),
    sysid: expectedSysId,
    domain: payload.domain,
    seq: payload.seq,
    msg_id: payload.msg_id,
    quat_wxyz: quat,
    has_attitude: hasAttitude,
    body_rates: rates,
    ned_xyz: ned,
    has_local_pos: hasLocalPos,
    has_explicit_local_pos: hasExplicitLocalPos,
    local_pos_confirmed_at_ms: localPosConfirmedAtMs,
    local_pos_observed_at_ms: localPosObservedAtMs,
    local_pos_received_at_ms: localPosReceivedAtMs,
    ned_vel: vel,
    lat_lon_alt: lla,
    has_global_pos: payload.has_global_pos,
    global_pos_observed_at_ms: globalPosObservedAtMs,
    hdg_deg: payload.hdg_deg,
    has_heading: hasHeading,
    timestamp: payload.timestamp,
    receivedAtMs,
  };
}

function overwriteKinematicsInPlace(
  target: VehicleKinematics,
  next: VehicleKinematics,
): void {
  target.vehicle_key = next.vehicle_key;
  target.endpoint = next.endpoint;
  target.domain = next.domain;
  target.seq = next.seq;
  target.msg_id = next.msg_id;
  target.quat_wxyz[0] = next.quat_wxyz[0];
  target.quat_wxyz[1] = next.quat_wxyz[1];
  target.quat_wxyz[2] = next.quat_wxyz[2];
  target.quat_wxyz[3] = next.quat_wxyz[3];
  target.has_attitude = next.has_attitude;
  target.body_rates[0] = next.body_rates[0];
  target.body_rates[1] = next.body_rates[1];
  target.body_rates[2] = next.body_rates[2];
  target.ned_xyz[0] = next.ned_xyz[0];
  target.ned_xyz[1] = next.ned_xyz[1];
  target.ned_xyz[2] = next.ned_xyz[2];
  target.has_local_pos = next.has_local_pos;
  target.has_explicit_local_pos = next.has_explicit_local_pos;
  target.local_pos_confirmed_at_ms = next.local_pos_confirmed_at_ms;
  target.local_pos_observed_at_ms = next.local_pos_observed_at_ms;
  target.local_pos_received_at_ms = next.local_pos_received_at_ms;
  target.ned_vel[0] = next.ned_vel[0];
  target.ned_vel[1] = next.ned_vel[1];
  target.ned_vel[2] = next.ned_vel[2];
  target.lat_lon_alt[0] = next.lat_lon_alt[0];
  target.lat_lon_alt[1] = next.lat_lon_alt[1];
  target.lat_lon_alt[2] = next.lat_lon_alt[2];
  target.has_global_pos = next.has_global_pos;
  target.global_pos_observed_at_ms = next.global_pos_observed_at_ms;
  target.hdg_deg = next.hdg_deg;
  target.has_heading = next.has_heading;
  target.timestamp = next.timestamp;
  target.receivedAtMs = next.receivedAtMs;
}

function parseTransitionEventPayload(
  payload: unknown,
  expectedKey: string,
  expectedEndpoint: string | undefined,
  expectedSysId: number,
  expectedHasEndpoint: boolean,
): TransitionEvent | null {
  if (!isRecord(payload)) {
    return null;
  }
  if (
    !validateTelemetryIdentityFields(
      payload,
      expectedKey,
      expectedEndpoint,
      expectedSysId,
      expectedHasEndpoint,
      true,
    ) ||
    !isValidEntityIdString(payload.entity_id) ||
    !isUxsDomainKind(payload.domain) ||
    !isNonNegativeInt(payload.seq) ||
    payload.seq > 255 ||
    !isNonNegativeInt(payload.msg_id) ||
    !isTransitionEventKind(payload.kind) ||
    typeof payload.armed !== "boolean" ||
    !isControlAuthority(payload.authority) ||
    !isCompanionMode(payload.companion_mode) ||
    !isLinkTier(payload.link_tier) ||
    !isNonNegativeInt(payload.failsafes) ||
    !isFiniteNumber(payload.timestamp)
  ) {
    return null;
  }
  const flags = parseHealthFlags(payload.flags);
  if (!flags) {
    return null;
  }

  let reasons: string[] = [];
  if (payload.reasons !== undefined && payload.reasons !== null) {
    if (
      !Array.isArray(payload.reasons) ||
      !payload.reasons.every((item) => typeof item === "string")
    ) {
      return null;
    }
    reasons = [...payload.reasons];
  }

  let prevAuthority: ControlAuthority | undefined;
  if (
    payload.prev_authority !== undefined &&
    payload.prev_authority !== null &&
    payload.prev_authority !== ""
  ) {
    if (!isControlAuthority(payload.prev_authority)) {
      return null;
    }
    prevAuthority = payload.prev_authority;
  }

  let authorityIncarnation: string | undefined;
  if (
    payload.authority_incarnation !== undefined &&
    payload.authority_incarnation !== null &&
    payload.authority_incarnation !== ""
  ) {
    if (typeof payload.authority_incarnation !== "string") {
      return null;
    }
    authorityIncarnation = payload.authority_incarnation;
  }

  let authorityEpoch: number | undefined;
  if (
    payload.authority_epoch !== undefined &&
    payload.authority_epoch !== null
  ) {
    if (!isNonNegativeInt(payload.authority_epoch)) {
      return null;
    }
    if (payload.authority_epoch > 0) {
      authorityEpoch = payload.authority_epoch;
    }
  }

  let observationRev: number | undefined;
  if (
    payload.observation_rev !== undefined &&
    payload.observation_rev !== null
  ) {
    if (!isNonNegativeInt(payload.observation_rev)) {
      return null;
    }
    if (payload.observation_rev > 0) {
      observationRev = payload.observation_rev;
    }
  }

  let statusText: StatusTextPayload | undefined;
  if (payload.status_text !== undefined && payload.status_text !== null) {
    const parsedStatus = parseStatusText(payload.status_text);
    if (!parsedStatus) {
      return null;
    }
    statusText = parsedStatus;
  }

  let mission: MissionEventPayload | undefined;
  if (payload.mission !== undefined) {
    const parsedMission = parseMissionEvent(payload.mission);
    if (!parsedMission) {
      return null;
    }
    mission = parsedMission;
  } else if (
    payload.kind === "mission_current_edge" ||
    payload.kind === "mission_item_reached"
  ) {
    return null;
  }

  const event: TransitionEvent = {
    ...(expectedHasEndpoint ? { vehicle_key: expectedKey } : {}),
    ...(expectedEndpoint !== undefined ? { endpoint: expectedEndpoint } : {}),
    sysid: expectedSysId,
    entity_id: payload.entity_id,
    domain: payload.domain,
    seq: payload.seq,
    msg_id: payload.msg_id,
    kind: payload.kind,
    reasons,
    armed: payload.armed,
    authority: payload.authority,
    companion_mode: payload.companion_mode,
    link_tier: payload.link_tier,
    flags,
    failsafes: payload.failsafes,
    timestamp: payload.timestamp,
  };
  if (prevAuthority !== undefined) {
    event.prev_authority = prevAuthority;
  }
  if (authorityIncarnation !== undefined) {
    event.authority_incarnation = authorityIncarnation;
  }
  if (authorityEpoch !== undefined) {
    event.authority_epoch = authorityEpoch;
  }
  if (observationRev !== undefined) {
    event.observation_rev = observationRev;
  }
  if (statusText !== undefined) {
    event.status_text = statusText;
  }
  if (mission !== undefined) {
    event.mission = mission;
  }
  return event;
}

export function createTelemetryStore(
  options: TelemetryStoreOptions = {},
): TelemetryStore {
  const maxEvents = options.maxEvents ?? DEFAULT_EVENT_RING_CAPACITY;
  if (!Number.isInteger(maxEvents) || maxEvents < 1) {
    throw new RangeError(`maxEvents (${maxEvents}) must be an integer >= 1`);
  }
  const maxVehicles = options.maxVehicles ?? MAX_TRACKED_VEHICLE_KEYS;
  if (!Number.isInteger(maxVehicles) || maxVehicles < 1) {
    throw new RangeError(
      `maxVehicles (${maxVehicles}) must be an integer >= 1`,
    );
  }
  const now = options.now ?? (() => Date.now());
  const envUrl =
    typeof import.meta !== "undefined" && import.meta.env
      ? (import.meta.env.VITE_TELEMETRY_WS_URL as string | undefined)
      : undefined;

  interface MutableTelemetryLinkState {
    vehicleKey?: string;
    endpoint?: string;
    sysid: number;
    linkLost: boolean;
    linkLostAtMs: number | null;
    linkLostTimestamp: number | null;
    lastPacketTimestamp: number | null;
    lastPacketReceivedAtMs: number | null;
  }

  // D1 Option A: non-reactive Map mutated in place so 20 Hz frames never trigger DOM $state thrash.
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const kinematicsByKey = new Map<string, VehicleKinematics>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const linkStateByKey = new Map<string, MutableTelemetryLinkState>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const keysBySysId = new Map<number, Set<string>>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const lastLinkTransitionTsByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const legacyAttitudeLatchedByKey = new Set<string>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const legacyLocalPosLatchedAtByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const localPosObservedAtByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const localPosReceivedAtByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const globalPosObservedAtByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const kinematicsAcceptedListeners = new Set<
    (frame: VehicleKinematics) => void
  >();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const transitionEventListeners = new Set<(event: TransitionEvent) => void>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const vehicleEvictedListeners = new Set<(vehicleKey: string) => void>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const feedResetListeners = new Set<() => void>();
  const eventRing = new Array<TransitionEvent | undefined>(maxEvents);
  let ringWriteIdx = 0;
  let ringSize = 0;
  let droppedOutOfOrder = 0;
  let malformedFrames = 0;
  let hasEstablishedOnce = false;
  let connectionEpoch = 0;
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const kinematicsConnectionEpochByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const linkConnectionEpochByKey = new Map<string, number>();
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const latestSafetyEventByKey = new Map<string, TransitionEvent>();

  let status = $state<WsConnectionStatus>("disconnected");
  let vehicleCount = $state(0);
  let linkStateVersion = $state(0);
  let sessionEpochVersion = $state(0);
  let safetyEventVersion = $state(0);
  let events = $state.raw<readonly TransitionEvent[]>([]);
  let reconnectCount = $state(0);
  let lastDisconnectedAt = $state<number | null>(null);

  function registerVehicleKey(vkey: string, sysid: number): void {
    let set = keysBySysId.get(sysid);
    if (!set) {
      // eslint-disable-next-line svelte/prefer-svelte-reactivity
      set = new Set<string>();
      keysBySysId.set(sysid, set);
    }
    if (!set.has(vkey)) {
      set.add(vkey);
      linkStateVersion += 1;
    }
  }

  function evictTrackedKey(victimKey: string): void {
    const victimSysId =
      linkStateByKey.get(victimKey)?.sysid ??
      kinematicsByKey.get(victimKey)?.sysid ??
      parseVehicleKey(victimKey)?.sysid;
    const hadKinematics = kinematicsByKey.delete(victimKey);
    const hadLink = linkStateByKey.delete(victimKey);
    const hadSafetyEvent = latestSafetyEventByKey.delete(victimKey);
    lastLinkTransitionTsByKey.delete(victimKey);
    kinematicsConnectionEpochByKey.delete(victimKey);
    linkConnectionEpochByKey.delete(victimKey);
    clearKeySessionLatches(victimKey);
    let removedKey = false;
    if (victimSysId !== undefined) {
      const set = keysBySysId.get(victimSysId);
      if (set) {
        removedKey = set.delete(victimKey);
        if (set.size === 0) {
          keysBySysId.delete(victimSysId);
        }
      }
    }
    if (hadKinematics) {
      vehicleCount = kinematicsByKey.size;
    }
    if (hadLink || removedKey) {
      linkStateVersion += 1;
    }
    if (hadSafetyEvent) {
      safetyEventVersion += 1;
    }
    for (const listener of vehicleEvictedListeners) {
      listener(victimKey);
    }
  }

  function ensureVehicleCapacityFor(incomingKey: string): void {
    if (linkStateByKey.has(incomingKey) || kinematicsByKey.has(incomingKey)) {
      return;
    }
    while (linkStateByKey.size >= maxVehicles) {
      let bestLostKey: string | null = null;
      let bestLostTs = Number.POSITIVE_INFINITY;
      for (const [k, st] of linkStateByKey.entries()) {
        if (!st.linkLost) {
          continue;
        }
        const ts = st.linkLostTimestamp ?? Number.NEGATIVE_INFINITY;
        if (bestLostKey === null || ts < bestLostTs) {
          bestLostKey = k;
          bestLostTs = ts;
        }
      }
      if (bestLostKey !== null) {
        evictTrackedKey(bestLostKey);
        continue;
      }
      let oldestLiveKey: string | null = null;
      let oldestRecvMs = Number.POSITIVE_INFINITY;
      let oldestPktTs = Number.POSITIVE_INFINITY;
      for (const [k, st] of linkStateByKey.entries()) {
        const recvMs = st.lastPacketReceivedAtMs ?? Number.NEGATIVE_INFINITY;
        const pktTs = st.lastPacketTimestamp ?? Number.NEGATIVE_INFINITY;
        if (
          oldestLiveKey === null ||
          recvMs < oldestRecvMs ||
          (recvMs === oldestRecvMs && pktTs < oldestPktTs)
        ) {
          oldestLiveKey = k;
          oldestRecvMs = recvMs;
          oldestPktTs = pktTs;
        }
      }
      if (oldestLiveKey === null) {
        break;
      }
      evictTrackedKey(oldestLiveKey);
    }
  }

  function resolveStoredVehicleKey(
    keyOrSysId: number | string,
  ): string | undefined {
    if (typeof keyOrSysId === "number") {
      if (!isValidVehicleSysId(keyOrSysId)) {
        return undefined;
      }
      const set = keysBySysId.get(keyOrSysId);
      if (!set || set.size !== 1) {
        return undefined;
      }
      return set.values().next().value;
    }
    const trimmed = keyOrSysId.trim();
    if (trimmed.length === 0) {
      return undefined;
    }
    if (
      kinematicsByKey.has(trimmed) ||
      linkStateByKey.has(trimmed) ||
      latestSafetyEventByKey.has(trimmed)
    ) {
      const parsedDirect = parseVehicleKey(trimmed);
      if (parsedDirect && !parsedDirect.hasEndpoint) {
        const set = keysBySysId.get(parsedDirect.sysid);
        if (set && set.size > 1) {
          return undefined;
        }
      }
      return trimmed;
    }
    if (trimmed.includes(".")) {
      const parsedEntity = parseVehicleEntityId(trimmed);
      if (!parsedEntity) {
        return undefined;
      }
      if (parsedEntity.endpoint !== undefined) {
        return parsedEntity.vehicleKey;
      }
      const set = keysBySysId.get(parsedEntity.sysid);
      return set && set.size === 1 ? set.values().next().value : undefined;
    }
    const parsedKey = parseVehicleKey(trimmed);
    if (!parsedKey) {
      return undefined;
    }
    if (parsedKey.hasEndpoint) {
      return parsedKey.vehicleKey;
    }
    const set = keysBySysId.get(parsedKey.sysid);
    return set && set.size === 1 ? set.values().next().value : undefined;
  }

  function latestLinkWatermark(vkey: string): number | null {
    let maxTs: number | null = null;
    const kin = kinematicsByKey.get(vkey);
    if (kin !== undefined) {
      maxTs = kin.timestamp;
    }
    const entry = linkStateByKey.get(vkey);
    if (entry !== undefined) {
      if (
        entry.lastPacketTimestamp !== null &&
        (maxTs === null || entry.lastPacketTimestamp > maxTs)
      ) {
        maxTs = entry.lastPacketTimestamp;
      }
      if (
        entry.linkLostTimestamp !== null &&
        (maxTs === null || entry.linkLostTimestamp > maxTs)
      ) {
        maxTs = entry.linkLostTimestamp;
      }
    }
    const lastTransitionTs = lastLinkTransitionTsByKey.get(vkey);
    if (
      lastTransitionTs !== undefined &&
      (maxTs === null || lastTransitionTs > maxTs)
    ) {
      maxTs = lastTransitionTs;
    }
    return maxTs;
  }

  function stampKinematicsSessionEpoch(vkey: string): void {
    if (kinematicsConnectionEpochByKey.get(vkey) !== connectionEpoch) {
      kinematicsConnectionEpochByKey.set(vkey, connectionEpoch);
      sessionEpochVersion += 1;
    }
  }

  function stampLinkSessionEpoch(vkey: string): boolean {
    if (linkConnectionEpochByKey.get(vkey) !== connectionEpoch) {
      linkConnectionEpochByKey.set(vkey, connectionEpoch);
      return true;
    }
    return false;
  }

  function recordPacketLinkReceipt(
    vkey: string,
    endpoint: string | undefined,
    sysid: number,
    packetTimestamp: number,
    receivedAtMs: number,
  ): void {
    registerVehicleKey(vkey, sysid);
    const entry = linkStateByKey.get(vkey);
    if (entry === undefined) {
      linkConnectionEpochByKey.set(vkey, connectionEpoch);
      sessionEpochVersion += 1;
      linkStateByKey.set(vkey, {
        ...(endpoint !== undefined ? { vehicleKey: vkey, endpoint } : {}),
        sysid,
        linkLost: false,
        linkLostAtMs: null,
        linkLostTimestamp: null,
        lastPacketTimestamp: packetTimestamp,
        lastPacketReceivedAtMs: receivedAtMs,
      });
      linkStateVersion += 1;
      return;
    }
    if (endpoint !== undefined && entry.endpoint === undefined) {
      entry.vehicleKey = vkey;
      entry.endpoint = endpoint;
    }
    let bumpedEpoch = false;
    const predatesActiveLoss =
      entry.linkLost &&
      entry.linkLostTimestamp !== null &&
      packetTimestamp < entry.linkLostTimestamp;
    if (
      !predatesActiveLoss &&
      (entry.lastPacketTimestamp === null ||
        packetTimestamp >= entry.lastPacketTimestamp)
    ) {
      entry.lastPacketTimestamp = packetTimestamp;
      entry.lastPacketReceivedAtMs = receivedAtMs;
      bumpedEpoch = stampLinkSessionEpoch(vkey);
    }
    if (bumpedEpoch) {
      sessionEpochVersion += 1;
    }
    if (
      entry.linkLost &&
      (entry.linkLostTimestamp === null ||
        packetTimestamp >= entry.linkLostTimestamp)
    ) {
      entry.linkLost = false;
      entry.linkLostAtMs = null;
      entry.linkLostTimestamp = null;
      linkStateVersion += 1;
    }
  }

  function recordLinkLostTransition(
    vkey: string,
    endpoint: string | undefined,
    sysid: number,
    lossTimestamp: number,
    receivedAtMs: number,
  ): void {
    registerVehicleKey(vkey, sysid);
    const entry = linkStateByKey.get(vkey);
    if (
      entry !== undefined &&
      entry.lastPacketTimestamp !== null &&
      lossTimestamp < entry.lastPacketTimestamp
    ) {
      return;
    }
    if (
      entry !== undefined &&
      entry.linkLostTimestamp !== null &&
      lossTimestamp < entry.linkLostTimestamp
    ) {
      return;
    }
    if (entry === undefined) {
      linkStateByKey.set(vkey, {
        ...(endpoint !== undefined ? { vehicleKey: vkey, endpoint } : {}),
        sysid,
        linkLost: true,
        linkLostAtMs: receivedAtMs,
        linkLostTimestamp: lossTimestamp,
        lastPacketTimestamp: null,
        lastPacketReceivedAtMs: null,
      });
      linkStateVersion += 1;
      return;
    }
    if (endpoint !== undefined && entry.endpoint === undefined) {
      entry.vehicleKey = vkey;
      entry.endpoint = endpoint;
    }
    const wasLost = entry.linkLost;
    entry.linkLost = true;
    entry.linkLostAtMs = receivedAtMs;
    entry.linkLostTimestamp = lossTimestamp;
    if (!wasLost) {
      linkStateVersion += 1;
    }
  }

  function clearAllSessionLatches(): void {
    legacyAttitudeLatchedByKey.clear();
    legacyLocalPosLatchedAtByKey.clear();
    localPosObservedAtByKey.clear();
    localPosReceivedAtByKey.clear();
    globalPosObservedAtByKey.clear();
  }

  function clearKeySessionLatches(vkey: string): void {
    legacyAttitudeLatchedByKey.delete(vkey);
    legacyLocalPosLatchedAtByKey.delete(vkey);
    localPosObservedAtByKey.delete(vkey);
    localPosReceivedAtByKey.delete(vkey);
    globalPosObservedAtByKey.delete(vkey);
  }

  function snapshotEventRing(): readonly TransitionEvent[] {
    if (ringSize === 0) {
      return [];
    }
    const ordered = new Array<TransitionEvent>(ringSize);
    const startIdx = ringSize < maxEvents ? 0 : ringWriteIdx;
    for (let i = 0; i < ringSize; i += 1) {
      ordered[i] = eventRing[(startIdx + i) % maxEvents] as TransitionEvent;
    }
    return ordered;
  }

  function pushTransitionEvent(ev: TransitionEvent): void {
    eventRing[ringWriteIdx] = ev;
    ringWriteIdx = (ringWriteIdx + 1) % maxEvents;
    if (ringSize < maxEvents) {
      ringSize += 1;
    }
    events = snapshotEventRing();
  }

  function ingestRawFrame(rawText: string): void {
    let parsed: unknown;
    try {
      parsed = JSON.parse(rawText);
    } catch {
      malformedFrames += 1;
      return;
    }
    if (
      !isRecord(parsed) ||
      parsed.type !== "data" ||
      typeof parsed.subject !== "string"
    ) {
      malformedFrames += 1;
      return;
    }

    // Stamp local arrival time from the browser clock so WS1 staleness timeout
    // never depends on server and browser clocks agreeing; producer timestamps
    // on payload.timestamp remain authoritative for cross-lane ordering.
    const receivedAtMs = now();
    const segments = parsed.subject.split(".");
    if (segments[0] !== "bbops" || segments[1] !== "telemetry") {
      malformedFrames += 1;
      return;
    }

    if (segments.length === 3) {
      const parsedKey = parseVehicleKey(segments[2] ?? "");
      if (parsedKey === null) {
        malformedFrames += 1;
        return;
      }
      const vkey = parsedKey.vehicleKey;
      const sysid = parsedKey.sysid;
      const frame = parseTelemetryPayload(
        parsed.payload,
        vkey,
        parsedKey.endpoint,
        sysid,
        parsedKey.hasEndpoint,
        receivedAtMs,
        legacyAttitudeLatchedByKey.has(vkey),
        legacyLocalPosLatchedAtByKey.get(vkey) ?? null,
        localPosObservedAtByKey.get(vkey) ?? null,
        localPosReceivedAtByKey.get(vkey) ?? null,
        globalPosObservedAtByKey.get(vkey) ?? null,
      );
      if (!frame) {
        malformedFrames += 1;
        return;
      }
      const existing = kinematicsByKey.get(vkey);
      if (existing !== undefined && frame.timestamp < existing.timestamp) {
        droppedOutOfOrder += 1;
        return;
      }
      ensureVehicleCapacityFor(vkey);
      registerVehicleKey(vkey, sysid);
      stampKinematicsSessionEpoch(vkey);
      recordPacketLinkReceipt(
        vkey,
        frame.endpoint,
        sysid,
        frame.timestamp,
        receivedAtMs,
      );
      if (frame.has_attitude) {
        legacyAttitudeLatchedByKey.add(vkey);
      } else {
        legacyAttitudeLatchedByKey.delete(vkey);
      }
      if (
        frame.has_local_pos &&
        frame.local_pos_confirmed_at_ms !== null &&
        frame.local_pos_confirmed_at_ms !== undefined
      ) {
        legacyLocalPosLatchedAtByKey.set(vkey, frame.local_pos_confirmed_at_ms);
      } else {
        legacyLocalPosLatchedAtByKey.delete(vkey);
      }
      if (
        frame.has_local_pos &&
        frame.local_pos_observed_at_ms !== null &&
        frame.local_pos_observed_at_ms !== undefined
      ) {
        localPosObservedAtByKey.set(vkey, frame.local_pos_observed_at_ms);
      } else {
        localPosObservedAtByKey.delete(vkey);
      }
      if (
        frame.has_local_pos &&
        frame.local_pos_received_at_ms !== null &&
        frame.local_pos_received_at_ms !== undefined
      ) {
        localPosReceivedAtByKey.set(vkey, frame.local_pos_received_at_ms);
      } else {
        localPosReceivedAtByKey.delete(vkey);
      }
      if (
        frame.has_global_pos &&
        frame.global_pos_observed_at_ms !== null &&
        frame.global_pos_observed_at_ms !== undefined
      ) {
        globalPosObservedAtByKey.set(vkey, frame.global_pos_observed_at_ms);
      } else {
        globalPosObservedAtByKey.delete(vkey);
      }
      if (existing !== undefined) {
        overwriteKinematicsInPlace(existing, frame);
        for (const listener of kinematicsAcceptedListeners) {
          listener(existing);
        }
        return;
      }
      kinematicsByKey.set(vkey, frame);
      vehicleCount = kinematicsByKey.size;
      for (const listener of kinematicsAcceptedListeners) {
        listener(frame);
      }
      return;
    }

    if (segments.length === 4 && segments[2] === "events") {
      const parsedKey = parseVehicleKey(segments[3] ?? "");
      if (parsedKey === null) {
        malformedFrames += 1;
        return;
      }
      const vkey = parsedKey.vehicleKey;
      const sysid = parsedKey.sysid;
      const transition = parseTransitionEventPayload(
        parsed.payload,
        vkey,
        parsedKey.endpoint,
        sysid,
        parsedKey.hasEndpoint,
      );
      if (!transition) {
        malformedFrames += 1;
        return;
      }
      ensureVehicleCapacityFor(vkey);
      registerVehicleKey(vkey, sysid);
      const watermark = latestLinkWatermark(vkey);
      const notOlderThanLinkState =
        watermark === null || transition.timestamp >= watermark;
      if (
        (transition.kind === "link_lost" ||
          transition.kind === "link_restored") &&
        notOlderThanLinkState
      ) {
        lastLinkTransitionTsByKey.set(vkey, transition.timestamp);
        clearKeySessionLatches(vkey);
      }
      if (transition.kind === "link_lost") {
        if (notOlderThanLinkState) {
          recordLinkLostTransition(
            vkey,
            transition.endpoint,
            sysid,
            transition.timestamp,
            receivedAtMs,
          );
        }
      } else if (transition.kind === "link_restored") {
        if (notOlderThanLinkState) {
          recordPacketLinkReceipt(
            vkey,
            transition.endpoint,
            sysid,
            transition.timestamp,
            receivedAtMs,
          );
        }
      } else {
        recordPacketLinkReceipt(
          vkey,
          transition.endpoint,
          sysid,
          transition.timestamp,
          receivedAtMs,
        );
      }
      if (
        transition.kind === "heartbeat_edge" ||
        transition.kind === "failsafe_increment" ||
        transition.kind === "link_lost" ||
        transition.kind === "link_restored"
      ) {
        const existingSafety = latestSafetyEventByKey.get(vkey);
        if (
          existingSafety === undefined ||
          transition.timestamp >= existingSafety.timestamp
        ) {
          latestSafetyEventByKey.set(vkey, transition);
          safetyEventVersion += 1;
        }
      }
      pushTransitionEvent(transition);
      for (const listener of transitionEventListeners) {
        listener(transition);
      }
      return;
    }

    malformedFrames += 1;
  }

  function clearFeedState(): void {
    const hadLinkState = linkStateByKey.size > 0 || keysBySysId.size > 0;
    const hadSafetyEvents = latestSafetyEventByKey.size > 0;
    kinematicsByKey.clear();
    linkStateByKey.clear();
    keysBySysId.clear();
    lastLinkTransitionTsByKey.clear();
    kinematicsConnectionEpochByKey.clear();
    linkConnectionEpochByKey.clear();
    latestSafetyEventByKey.clear();
    clearAllSessionLatches();
    eventRing.fill(undefined);
    ringWriteIdx = 0;
    ringSize = 0;
    droppedOutOfOrder = 0;
    malformedFrames = 0;
    hasEstablishedOnce = false;
    connectionEpoch = 0;
    vehicleCount = 0;
    if (hadLinkState) {
      linkStateVersion += 1;
    }
    if (hadSafetyEvents) {
      safetyEventVersion += 1;
    }
    events = [];
    reconnectCount = 0;
    lastDisconnectedAt = null;
    for (const listener of feedResetListeners) {
      listener();
    }
  }

  const wsClient = new ManagedWebSocketClient({
    url: options.url,
    envUrl,
    defaultPath: DEFAULT_TELEMETRY_WS_PATH,
    keepaliveIntervalMs: options.keepaliveIntervalMs,
    initialBackoffMs: options.initialBackoffMs,
    maxBackoffMs: options.maxBackoffMs,
    now,
    createSocket: options.createSocket,
    onStatusChange(nextStatus) {
      status = nextStatus;
    },
    onOpen() {
      clearAllSessionLatches();
      if (hasEstablishedOnce) {
        reconnectCount += 1;
      }
      hasEstablishedOnce = true;
    },
    onMessage: ingestRawFrame,
    onDisconnect(info) {
      clearAllSessionLatches();
      if (info.wasConnected) {
        connectionEpoch += 1;
        lastDisconnectedAt = info.timestamp;
      }
    },
    onEndpointChange(nextUrl) {
      currentUrl = nextUrl;
      clearFeedState();
    },
  });
  let currentUrl = $state(wsClient.url);

  function* unambiguousSysIdKinematicsEntries(): IterableIterator<
    [number, VehicleKinematics]
  > {
    for (const [sysid, set] of keysBySysId.entries()) {
      if (set.size !== 1) {
        continue;
      }
      const onlyKey = set.values().next().value;
      if (onlyKey === undefined) {
        continue;
      }
      const kin = kinematicsByKey.get(onlyKey);
      if (kin !== undefined) {
        yield [sysid, kin];
      }
    }
  }

  return {
    get status() {
      return status;
    },
    get url() {
      return currentUrl;
    },
    get vehicleCount() {
      return vehicleCount;
    },
    get trackedLinkCount() {
      void linkStateVersion;
      return linkStateByKey.size;
    },
    get events() {
      return events;
    },
    get reconnectCount() {
      return reconnectCount;
    },
    get lastDisconnectedAt() {
      return lastDisconnectedAt;
    },
    get droppedOutOfOrderCount() {
      return droppedOutOfOrder;
    },
    get malformedFrameCount() {
      return malformedFrames;
    },
    connect(overrideUrl?: string) {
      wsClient.connect(overrideUrl);
    },
    disconnect() {
      wsClient.disconnect();
      clearAllSessionLatches();
    },
    getKinematics(keyOrSysId: number | string) {
      const resolved = resolveStoredVehicleKey(keyOrSysId);
      return resolved !== undefined ? kinematicsByKey.get(resolved) : undefined;
    },
    getLinkState(keyOrSysId: number | string) {
      void linkStateVersion;
      const resolved = resolveStoredVehicleKey(keyOrSysId);
      return resolved !== undefined ? linkStateByKey.get(resolved) : undefined;
    },
    kinematicsEntries() {
      return unambiguousSysIdKinematicsEntries();
    },
    kinematicsByKeyEntries() {
      return kinematicsByKey.entries();
    },
    hasCurrentSessionSample(keyOrSysId: number | string) {
      void sessionEpochVersion;
      const resolved = resolveStoredVehicleKey(keyOrSysId);
      return (
        resolved !== undefined &&
        (kinematicsConnectionEpochByKey.get(resolved) === connectionEpoch ||
          linkConnectionEpochByKey.get(resolved) === connectionEpoch)
      );
    },
    hasCurrentSessionKinematics(keyOrSysId: number | string) {
      void sessionEpochVersion;
      const resolved = resolveStoredVehicleKey(keyOrSysId);
      return (
        resolved !== undefined &&
        kinematicsConnectionEpochByKey.get(resolved) === connectionEpoch
      );
    },
    hasCurrentSessionLinkReceipt(keyOrSysId: number | string) {
      void sessionEpochVersion;
      const resolved = resolveStoredVehicleKey(keyOrSysId);
      return (
        resolved !== undefined &&
        linkConnectionEpochByKey.get(resolved) === connectionEpoch
      );
    },
    safetyEventsSnapshot(): readonly TransitionEvent[] {
      void safetyEventVersion;
      return Array.from(latestSafetyEventByKey.values());
    },
    getLatestSafetyEvent(keyOrSysId: number | string) {
      void safetyEventVersion;
      const resolved = resolveStoredVehicleKey(keyOrSysId);
      return resolved !== undefined
        ? latestSafetyEventByKey.get(resolved)
        : undefined;
    },
    getVehicleKeysForSysId(sysid: number): ReadonlySet<string> {
      void linkStateVersion;
      if (!isValidVehicleSysId(sysid)) {
        return EMPTY_VEHICLE_KEY_SET;
      }
      const set = keysBySysId.get(sysid);
      if (!set || set.size === 0) {
        return EMPTY_VEHICLE_KEY_SET;
      }
      // eslint-disable-next-line svelte/prefer-svelte-reactivity
      return new Set(set);
    },
    onKinematicsAccepted(listener: (frame: VehicleKinematics) => void) {
      kinematicsAcceptedListeners.add(listener);
      return () => {
        kinematicsAcceptedListeners.delete(listener);
      };
    },
    onTransitionEvent(listener: (event: TransitionEvent) => void) {
      transitionEventListeners.add(listener);
      return () => {
        transitionEventListeners.delete(listener);
      };
    },
    onVehicleEvicted(listener: (vehicleKey: string) => void) {
      vehicleEvictedListeners.add(listener);
      return () => {
        vehicleEvictedListeners.delete(listener);
      };
    },
    onFeedReset(listener: () => void) {
      feedResetListeners.add(listener);
      return () => {
        feedResetListeners.delete(listener);
      };
    },
    ingestRawFrame,
    clearEvents() {
      eventRing.fill(undefined);
      ringWriteIdx = 0;
      ringSize = 0;
      events = [];
    },
    reset() {
      wsClient.disconnect();
      clearFeedState();
    },
  };
}
