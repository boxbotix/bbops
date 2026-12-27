// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import {
  MAX_TRACKED_VEHICLE_KEYS,
  isFiniteNumber,
  isValidVehicleSysId,
  parseVehicleEntityId,
  parseVehicleKey,
  resolveVehicleKey,
} from "../uxs";
import type { SkgStore, VehicleSysStatus } from "../stores/skg.svelte";
import type { VehicleKinematics } from "../stores/telemetry.svelte";

const RAD_TO_DEG = 180 / Math.PI;

/** 15 seconds at 20 Hz fast-lane WS #1 telemetry. */
export const DEFAULT_TRACE_CAPACITY = 300;

/** Rolling 15-second (15,000 ms) timestamp window for Diagnostics stripcharts (#140). */
export const STRIPCHART_WINDOW_MS = 15_000;

export interface StripchartAxisTick {
  readonly norm: number;
  readonly value: number;
  readonly label: string;
}

export interface StripchartVisibleSample {
  readonly sample: TelemetrySample;
  readonly xNorm: number;
}

export interface StripchartWindowPlan {
  readonly state: "waiting" | "unmeasured" | "ready";
  readonly windowStartMs: number;
  readonly windowEndMs: number;
  readonly visibleSamples: readonly StripchartVisibleSample[];
  readonly minVal: number;
  readonly midVal: number;
  readonly maxVal: number;
  readonly yTicks: readonly StripchartAxisTick[];
  readonly xTicks: readonly StripchartAxisTick[];
}

function formatStripchartAmplitudeLabel(
  value: number,
  unit: string,
  symmetricZero: boolean,
): string {
  const clean = Object.is(value, -0) || Math.abs(value) < 1e-9 ? 0 : value;
  const absVal = Math.abs(clean);
  const digits = absVal >= 100 || Number.isInteger(clean) ? 0 : 1;
  const numText = clean.toFixed(digits);
  const signed = symmetricZero && clean > 0 ? `+${numText}` : numText;
  return unit.length > 0 ? `${signed} ${unit}` : signed;
}

export const STRIPCHART_X_TICKS: readonly StripchartAxisTick[] = [
  { norm: 0, value: -15, label: "-15s" },
  { norm: 1 / 3, value: -10, label: "-10s" },
  { norm: 2 / 3, value: -5, label: "-5s" },
  { norm: 1, value: 0, label: "0s" },
] as const;

/**
 * Computes a single coherent 15-second ([t_max - 15_000, t_max]) timestamp window
 * governing X-axis time ticks (-15s..-0s), horizontal sample xNorm coordinates, and
 * visible Y-axis amplitude bounds (min/mid/max), leaving unrecorded history blank.
 */
export function computeStripchartWindow(
  samples: readonly TelemetrySample[],
  picks: ReadonlyArray<(s: TelemetrySample) => number | null>,
  options: {
    readonly symmetricZero: boolean;
    readonly unit?: string;
    readonly windowMs?: number;
  },
): StripchartWindowPlan {
  const windowMs =
    isFiniteNumber(options.windowMs) && options.windowMs > 0
      ? options.windowMs
      : STRIPCHART_WINDOW_MS;
  const unit = options.unit ?? "";
  const { symmetricZero } = options;

  if (samples.length === 0) {
    const minVal = symmetricZero ? -1 : 0;
    const maxVal = 1;
    const midVal = symmetricZero ? 0 : 0.5;
    return {
      state: "waiting",
      windowStartMs: 0,
      windowEndMs: 0,
      visibleSamples: [],
      minVal,
      midVal,
      maxVal,
      yTicks: [],
      xTicks: STRIPCHART_X_TICKS,
    };
  }

  const windowEndMs = samples[samples.length - 1]!.timestamp;
  const windowStartMs = windowEndMs - windowMs;

  const visibleSamples: StripchartVisibleSample[] = [];
  let measuredCount = 0;
  let rawMin = symmetricZero ? -1 : 0;
  let rawMax = 1;

  for (const sample of samples) {
    if (
      !isFiniteNumber(sample.timestamp) ||
      sample.timestamp < windowStartMs ||
      sample.timestamp > windowEndMs
    ) {
      continue;
    }
    const xNorm = Math.max(
      0,
      Math.min(1, (sample.timestamp - windowStartMs) / windowMs),
    );
    visibleSamples.push({ sample, xNorm });
    for (const pick of picks) {
      const v = pick(sample);
      if (v === null || !isFiniteNumber(v)) {
        continue;
      }
      if (measuredCount === 0) {
        rawMin = v;
        rawMax = v;
      } else {
        if (v < rawMin) rawMin = v;
        if (v > rawMax) rawMax = v;
      }
      measuredCount += 1;
    }
  }

  if (measuredCount === 0) {
    const minVal = symmetricZero ? -1 : 0;
    const maxVal = 1;
    const midVal = symmetricZero ? 0 : 0.5;
    return {
      state: "unmeasured",
      windowStartMs,
      windowEndMs,
      visibleSamples,
      minVal,
      midVal,
      maxVal,
      yTicks: [],
      xTicks: STRIPCHART_X_TICKS,
    };
  }

  let minVal: number;
  let maxVal: number;
  let midVal: number;
  if (symmetricZero) {
    const bound = Math.max(Math.abs(rawMin), Math.abs(rawMax), 1);
    minVal = -bound;
    midVal = 0;
    maxVal = bound;
  } else {
    minVal = Math.min(0, rawMin);
    maxVal = rawMax - minVal < 1e-3 ? minVal + 1 : rawMax;
    midVal = (minVal + maxVal) * 0.5;
  }

  const yTicks: readonly StripchartAxisTick[] = [
    {
      norm: 1,
      value: maxVal,
      label: formatStripchartAmplitudeLabel(maxVal, unit, symmetricZero),
    },
    {
      norm: 0.5,
      value: midVal,
      label: formatStripchartAmplitudeLabel(midVal, "", symmetricZero),
    },
    {
      norm: 0,
      value: minVal,
      label: formatStripchartAmplitudeLabel(minVal, unit, symmetricZero),
    },
  ];

  return {
    state: "ready",
    windowStartMs,
    windowEndMs,
    visibleSamples,
    minVal,
    midVal,
    maxVal,
    yTicks,
    xTicks: STRIPCHART_X_TICKS,
  };
}

export interface TelemetrySample {
  readonly timestamp: number;
  readonly rollRateDegS: number | null;
  readonly pitchRateDegS: number | null;
  readonly yawRateDegS: number | null;
  readonly groundspeedMps: number | null;
  readonly climbRateMps: number | null;
  readonly loopDtUs: number | null;
  readonly rttUs: number | null;
}

function encodeOptionalFinite(
  value: number | null | undefined,
  clampNonNegative = false,
): number {
  if (value === null || value === undefined || !isFiniteNumber(value)) {
    return Number.NaN;
  }
  const cleaned = Object.is(value, -0) ? 0 : value;
  return clampNonNegative ? Math.max(0, cleaned) : cleaned;
}

function decodeOptionalFinite(stored: number | undefined): number | null {
  return stored !== undefined && Number.isFinite(stored) ? stored : null;
}

/**
 * Fixed-capacity typed-array circular buffer for a single UXS vehicle's 20 Hz
 * telemetry traces. Mutates pre-allocated Float64Arrays outside Svelte $state
 * so 20 Hz WS #1 frames never trigger reactive DOM diffing. Unavailable
 * channels are stored in-place as IEEE-754 NaN and decoded as `null`.
 */
export class VehicleRingBuffer {
  readonly capacity: number;
  private readonly timestamps: Float64Array;
  private readonly rollRates: Float64Array;
  private readonly pitchRates: Float64Array;
  private readonly yawRates: Float64Array;
  private readonly groundspeeds: Float64Array;
  private readonly climbRates: Float64Array;
  private readonly loopDts: Float64Array;
  private readonly rtts: Float64Array;

  private head = 0;
  private count = 0;
  private latestTimestamp = -Infinity;
  private droppedCount = 0;

  constructor(capacity: number = DEFAULT_TRACE_CAPACITY) {
    if (!Number.isInteger(capacity) || capacity < 1) {
      throw new RangeError(`invalid ring buffer capacity ${capacity}`);
    }
    this.capacity = capacity;
    this.timestamps = new Float64Array(capacity);
    this.rollRates = new Float64Array(capacity);
    this.pitchRates = new Float64Array(capacity);
    this.yawRates = new Float64Array(capacity);
    this.groundspeeds = new Float64Array(capacity);
    this.climbRates = new Float64Array(capacity);
    this.loopDts = new Float64Array(capacity);
    this.rtts = new Float64Array(capacity);
  }

  get size(): number {
    return this.count;
  }

  get lastTimestamp(): number | null {
    return this.count > 0 ? this.latestTimestamp : null;
  }

  get droppedOutOfOrderCount(): number {
    return this.droppedCount;
  }

  push(sample: TelemetrySample): boolean {
    if (!isFiniteNumber(sample.timestamp)) {
      this.droppedCount += 1;
      return false;
    }
    if (this.count > 0 && sample.timestamp <= this.latestTimestamp) {
      this.droppedCount += 1;
      return false;
    }

    const slot = this.head;
    this.timestamps[slot] = sample.timestamp;
    this.rollRates[slot] = encodeOptionalFinite(sample.rollRateDegS);
    this.pitchRates[slot] = encodeOptionalFinite(sample.pitchRateDegS);
    this.yawRates[slot] = encodeOptionalFinite(sample.yawRateDegS);
    this.groundspeeds[slot] = encodeOptionalFinite(sample.groundspeedMps, true);
    this.climbRates[slot] = encodeOptionalFinite(sample.climbRateMps);
    this.loopDts[slot] = encodeOptionalFinite(sample.loopDtUs, true);
    this.rtts[slot] = encodeOptionalFinite(sample.rttUs, true);

    this.head = (slot + 1) % this.capacity;
    if (this.count < this.capacity) {
      this.count += 1;
    }
    this.latestTimestamp = sample.timestamp;
    return true;
  }

  forEachSample(
    visitor: (sample: TelemetrySample, index: number, total: number) => void,
  ): void {
    const total = this.count;
    if (total === 0) {
      return;
    }
    const start = total < this.capacity ? 0 : this.head;
    for (let i = 0; i < total; i += 1) {
      const slot = (start + i) % this.capacity;
      visitor(
        {
          timestamp: this.timestamps[slot] ?? 0,
          rollRateDegS: decodeOptionalFinite(this.rollRates[slot]),
          pitchRateDegS: decodeOptionalFinite(this.pitchRates[slot]),
          yawRateDegS: decodeOptionalFinite(this.yawRates[slot]),
          groundspeedMps: decodeOptionalFinite(this.groundspeeds[slot]),
          climbRateMps: decodeOptionalFinite(this.climbRates[slot]),
          loopDtUs: decodeOptionalFinite(this.loopDts[slot]),
          rttUs: decodeOptionalFinite(this.rtts[slot]),
        },
        i,
        total,
      );
    }
  }

  toChronologicalSamples(): TelemetrySample[] {
    const out: TelemetrySample[] = [];
    this.forEachSample((sample) => {
      out.push(sample);
    });
    return out;
  }

  clear(): void {
    this.head = 0;
    this.count = 0;
    this.latestTimestamp = -Infinity;
  }
}

export interface TelemetryIngressSource {
  kinematicsEntries(): IterableIterator<[number, VehicleKinematics]>;
  kinematicsByKeyEntries?(): IterableIterator<[string, VehicleKinematics]>;
  onKinematicsAccepted(
    listener: (frame: VehicleKinematics) => void,
  ): () => void;
  onVehicleEvicted?(listener: (vehicleKey: string) => void): () => void;
  onFeedReset?(listener: () => void): () => void;
}

export type MeasuredSysStatusSlice = Pick<
  VehicleSysStatus,
  "loopDtUs" | "rttUs" | "hasSysStatus"
>;

type SysStatusLookup = (
  sysid: number,
  vehicleKey?: string,
) => MeasuredSysStatusSlice | null;

/**
 * Resolves measured, non-poisoned 0xB1 MCU loop/RTT timing for a UXS vehicle key
 * (or unambiguous single-vehicle sysid). Excludes poisoned vehicle entities and
 * vehicles that have not yet reported `#1 SYS_STATUS` (`hasSysStatus === false`).
 */
export function lookupMeasuredSysStatus(
  skgStore: Pick<SkgStore, "commandableVehicles">,
  keyOrSysId: number | string,
): VehicleSysStatus | null {
  if (typeof keyOrSysId === "string") {
    const trimmed = keyOrSysId.trim();
    const targetKey = trimmed.includes(".")
      ? parseVehicleEntityId(trimmed)?.vehicleKey
      : parseVehicleKey(trimmed)?.vehicleKey;
    if (!targetKey) {
      return null;
    }
    const parsedTarget = parseVehicleKey(targetKey);
    if (parsedTarget && !parsedTarget.hasEndpoint) {
      const matches = skgStore.commandableVehicles.filter(
        (v) => v.sysid === parsedTarget.sysid,
      );
      if (
        matches.length !== 1 ||
        matches[0]!.sysStatus.hasSysStatus === false
      ) {
        return null;
      }
      return matches[0]!.sysStatus;
    }
    const vehicle = skgStore.commandableVehicles.find(
      (v) => resolveVehicleKey(v) === targetKey || v.id === trimmed,
    );
    if (!vehicle || vehicle.sysStatus.hasSysStatus === false) {
      return null;
    }
    return vehicle.sysStatus;
  }
  const matches = skgStore.commandableVehicles.filter(
    (v) => v.sysid === keyOrSysId,
  );
  if (matches.length !== 1 || matches[0]!.sysStatus.hasSysStatus === false) {
    return null;
  }
  return matches[0]!.sysStatus;
}

export class TelemetryTraceBook {
  readonly capacityPerVehicle: number;
  readonly maxVehicles: number;
  private readonly buffers = new Map<string, VehicleRingBuffer>();
  private readonly keysBySysId = new Map<number, Set<string>>();
  private readonly attachments = new Map<
    TelemetryIngressSource,
    {
      refCount: number;
      lookupSysStatus?: SysStatusLookup;
      unsubscribe: () => void;
    }
  >();

  constructor(
    capacityPerVehicle: number = DEFAULT_TRACE_CAPACITY,
    maxVehicles: number = MAX_TRACKED_VEHICLE_KEYS,
  ) {
    this.capacityPerVehicle = capacityPerVehicle;
    if (!Number.isInteger(maxVehicles) || maxVehicles < 1) {
      throw new RangeError(
        `maxVehicles (${maxVehicles}) must be an integer >= 1`,
      );
    }
    this.maxVehicles = maxVehicles;
  }

  get trackedVehicleCount(): number {
    return this.buffers.size;
  }

  get trackedSysIdIndexCount(): number {
    return this.keysBySysId.size;
  }

  private registerKey(vkey: string, sysid: number): void {
    let set = this.keysBySysId.get(sysid);
    if (!set) {
      set = new Set<string>();
      this.keysBySysId.set(sysid, set);
    }
    set.add(vkey);
  }

  private normalizeCreateKey(keyOrSysId: number | string): {
    vkey: string;
    sysid: number | null;
  } {
    if (typeof keyOrSysId === "number") {
      return {
        vkey: String(keyOrSysId),
        sysid: isValidVehicleSysId(keyOrSysId) ? keyOrSysId : null,
      };
    }
    const trimmed = keyOrSysId.trim();
    if (trimmed.includes(".")) {
      const parsed = parseVehicleEntityId(trimmed);
      if (parsed) {
        return { vkey: parsed.vehicleKey, sysid: parsed.sysid };
      }
    } else {
      const parsed = parseVehicleKey(trimmed);
      if (parsed) {
        return { vkey: parsed.vehicleKey, sysid: parsed.sysid };
      }
    }
    return { vkey: trimmed, sysid: null };
  }

  private resolveReadKey(keyOrSysId: number | string): string | undefined {
    if (typeof keyOrSysId === "number") {
      const set = this.keysBySysId.get(keyOrSysId);
      if (set) {
        return set.size === 1 ? set.values().next().value : undefined;
      }
      const fallback = String(keyOrSysId);
      return this.buffers.has(fallback) ? fallback : undefined;
    }
    const trimmed = keyOrSysId.trim();
    if (this.buffers.has(trimmed)) {
      const parsed = parseVehicleKey(trimmed);
      if (parsed && !parsed.hasEndpoint) {
        const set = this.keysBySysId.get(parsed.sysid);
        if (set && set.size > 1) {
          return undefined;
        }
      }
      return trimmed;
    }
    if (trimmed.includes(".")) {
      const parsed = parseVehicleEntityId(trimmed);
      if (!parsed) {
        return undefined;
      }
      if (parsed.endpoint !== undefined) {
        return parsed.vehicleKey;
      }
      const set = this.keysBySysId.get(parsed.sysid);
      return set && set.size === 1 ? set.values().next().value : undefined;
    }
    const parsed = parseVehicleKey(trimmed);
    if (!parsed) {
      return undefined;
    }
    if (parsed.hasEndpoint) {
      return parsed.vehicleKey;
    }
    const set = this.keysBySysId.get(parsed.sysid);
    return set && set.size === 1 ? set.values().next().value : undefined;
  }

  deleteBuffer(keyOrSysId: number | string): boolean {
    const { vkey, sysid } = this.normalizeCreateKey(keyOrSysId);
    const removed = this.buffers.delete(vkey);
    const cleanSysId = sysid ?? parseVehicleKey(vkey)?.sysid ?? null;
    if (cleanSysId !== null) {
      const set = this.keysBySysId.get(cleanSysId);
      if (set) {
        set.delete(vkey);
        if (set.size === 0) {
          this.keysBySysId.delete(cleanSysId);
        }
      }
    }
    return removed;
  }

  getOrCreateBuffer(keyOrSysId: number | string): VehicleRingBuffer {
    const { vkey, sysid } = this.normalizeCreateKey(keyOrSysId);
    const existing = this.buffers.get(vkey);
    if (existing) {
      if (sysid !== null) {
        this.registerKey(vkey, sysid);
      }
      // Refresh insertion-order recency for standalone LRU eviction.
      this.buffers.delete(vkey);
      this.buffers.set(vkey, existing);
      return existing;
    }
    while (this.buffers.size >= this.maxVehicles) {
      const oldestKey = this.buffers.keys().next().value;
      if (oldestKey === undefined) {
        break;
      }
      this.deleteBuffer(oldestKey);
    }
    if (sysid !== null) {
      this.registerKey(vkey, sysid);
    }
    const buf = new VehicleRingBuffer(this.capacityPerVehicle);
    this.buffers.set(vkey, buf);
    return buf;
  }

  getBuffer(keyOrSysId: number | string): VehicleRingBuffer | undefined {
    const resolved = this.resolveReadKey(keyOrSysId);
    return resolved !== undefined ? this.buffers.get(resolved) : undefined;
  }

  recordKinematics(
    kinematics: VehicleKinematics,
    sysStatus?: MeasuredSysStatusSlice | null,
  ): boolean {
    const vkey =
      typeof kinematics.vehicle_key === "string" &&
      kinematics.vehicle_key.length > 0
        ? kinematics.vehicle_key
        : String(kinematics.sysid);
    const buf = this.getOrCreateBuffer(vkey);
    const hasLocal = kinematics.has_local_pos === true;
    const hasAtt = kinematics.has_attitude === true;
    const hasTiming =
      sysStatus !== null &&
      sysStatus !== undefined &&
      sysStatus.hasSysStatus !== false &&
      isFiniteNumber(sysStatus.loopDtUs) &&
      isFiniteNumber(sysStatus.rttUs);

    return buf.push({
      timestamp: kinematics.timestamp,
      rollRateDegS:
        hasAtt && isFiniteNumber(kinematics.body_rates[0])
          ? kinematics.body_rates[0] * RAD_TO_DEG
          : null,
      pitchRateDegS:
        hasAtt && isFiniteNumber(kinematics.body_rates[1])
          ? kinematics.body_rates[1] * RAD_TO_DEG
          : null,
      yawRateDegS:
        hasAtt && isFiniteNumber(kinematics.body_rates[2])
          ? kinematics.body_rates[2] * RAD_TO_DEG
          : null,
      groundspeedMps:
        hasLocal &&
        isFiniteNumber(kinematics.ned_vel[0]) &&
        isFiniteNumber(kinematics.ned_vel[1])
          ? Math.hypot(kinematics.ned_vel[0], kinematics.ned_vel[1])
          : null,
      climbRateMps:
        hasLocal && isFiniteNumber(kinematics.ned_vel[2])
          ? -kinematics.ned_vel[2]
          : null,
      loopDtUs: hasTiming ? sysStatus.loopDtUs : null,
      rttUs: hasTiming ? sysStatus.rttUs : null,
    });
  }

  /**
   * Subscribes idempotently (reference-counted per TelemetryStore) to accepted
   * WS #1 kinematics frames at ingress so animation frames never sample or drop
   * intermediate arrivals.
   */
  attach(
    source: TelemetryIngressSource,
    lookupSysStatus?: SysStatusLookup,
  ): () => void {
    const existing = this.attachments.get(source);
    if (existing) {
      existing.refCount += 1;
      if (lookupSysStatus) {
        existing.lookupSysStatus = lookupSysStatus;
      }
      let detached = false;
      return () => {
        if (detached) return;
        detached = true;
        existing.refCount -= 1;
        if (existing.refCount <= 0) {
          this.attachments.delete(source);
          existing.unsubscribe();
        }
      };
    }

    const entry: {
      refCount: number;
      lookupSysStatus?: SysStatusLookup;
      unsubscribe: () => void;
    } = {
      refCount: 1,
      lookupSysStatus,
      unsubscribe: () => {},
    };

    if (typeof source.kinematicsByKeyEntries === "function") {
      for (const [vkey, kin] of source.kinematicsByKeyEntries()) {
        if ((this.buffers.get(vkey)?.size ?? 0) === 0) {
          this.recordKinematics(
            kin,
            entry.lookupSysStatus?.(kin.sysid, vkey) ?? null,
          );
        }
      }
    } else {
      for (const [sysid, kin] of source.kinematicsEntries()) {
        const vkey = kin.vehicle_key ?? String(sysid);
        if ((this.buffers.get(vkey)?.size ?? 0) === 0) {
          this.recordKinematics(
            kin,
            entry.lookupSysStatus?.(sysid, kin.vehicle_key) ?? null,
          );
        }
      }
    }

    const offAccepted = source.onKinematicsAccepted((frame) => {
      this.recordKinematics(
        frame,
        entry.lookupSysStatus?.(frame.sysid, frame.vehicle_key) ?? null,
      );
    });
    const offEvicted = source.onVehicleEvicted?.((vkey) => {
      this.deleteBuffer(vkey);
    });
    const offReset = source.onFeedReset?.(() => {
      this.clear();
    });
    entry.unsubscribe = () => {
      offAccepted();
      offEvicted?.();
      offReset?.();
    };
    this.attachments.set(source, entry);

    let detached = false;
    return () => {
      if (detached) return;
      detached = true;
      entry.refCount -= 1;
      if (entry.refCount <= 0) {
        this.attachments.delete(source);
        entry.unsubscribe();
      }
    };
  }

  clear(): void {
    this.buffers.clear();
    this.keysBySysId.clear();
  }
}
