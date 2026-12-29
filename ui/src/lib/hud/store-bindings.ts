// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import type {
  CopEntityState,
  SkgStore,
  VehicleEntityState,
} from "../stores/skg.svelte";
import type { TelemetryStore } from "../stores/telemetry.svelte";
import type { WsConnectionStatus } from "../stores/ws-client";
import { resolveVehicleKey, telemetryLookupKey } from "../uxs";
import {
  type FleetFreshnessContext,
  type ResolvedVehiclePose,
  type VehicleCollisionIndex,
  buildVehicleCollisionIndex,
  resolveLiveVehiclePose,
} from "./view-model";

export interface StoreEntitySource {
  readonly entities: {
    values(): Iterable<CopEntityState>;
  };
}

export interface ResolveStoreVehiclePoseOptions {
  readonly skgStatus?: WsConnectionStatus;
  readonly freshnessContext?: FleetFreshnessContext;
  readonly nowMs?: number;
}

/**
 * Resolves known WS #1 vehicle keys for a MAVLink sysid, preferring the store's
 * direct index and falling back to scanning per-key kinematic entries on stores
 * or test doubles that omit `getVehicleKeysForSysId`.
 */
export function getTelemetryVehicleKeysForSysId(
  telemetryStore: TelemetryStore | null | undefined,
  sysid: number,
): ReadonlySet<string> | undefined {
  if (!telemetryStore) {
    return undefined;
  }
  if (telemetryStore.getVehicleKeysForSysId) {
    return telemetryStore.getVehicleKeysForSysId(sysid);
  }
  if (!telemetryStore.kinematicsByKeyEntries) {
    return undefined;
  }
  const keys = new Set<string>();
  for (const [k, snap] of telemetryStore.kinematicsByKeyEntries()) {
    if (snap.sysid === sysid) {
      keys.add(k);
    }
  }
  return keys;
}

/**
 * Builds the fleet `<host:port>` endpoint and display-title collision index
 * from an SKG entity store and optional WS #1 telemetry store without
 * introducing a second reactive store layer.
 */
export function buildStoreVehicleCollisionIndex(
  skgStore: StoreEntitySource | Pick<SkgStore, "entities">,
  telemetryStore?: TelemetryStore | null,
): VehicleCollisionIndex {
  return buildVehicleCollisionIndex(
    skgStore.entities.values(),
    telemetryStore
      ? (sysid) => getTelemetryVehicleKeysForSysId(telemetryStore, sysid)
      : undefined,
  );
}

/**
 * Resolves the freshest per-vehicle pose across WS #1 kinematics and WS #2 SKG
 * state, unifying link lookup and `hasCurrentSessionKinematics` ->
 * `hasCurrentSessionSample` session-freshness fallback across all UI surfaces.
 */
export function resolveStoreVehiclePose(
  vehicle: VehicleEntityState,
  telemetryStore: TelemetryStore,
  options: ResolveStoreVehiclePoseOptions = {},
): ResolvedVehiclePose {
  const { freshnessContext } = options;
  const vkey = resolveVehicleKey(vehicle);
  const lookupKey = telemetryLookupKey(vehicle);
  const telemetryLink =
    freshnessContext?.telemetryLink ??
    (freshnessContext?.getTelemetryLinkByKey
      ? freshnessContext.getTelemetryLinkByKey(vkey, vehicle.sysid)
      : freshnessContext?.getTelemetryLink?.(vehicle.sysid)) ??
    telemetryStore.getLinkState(lookupKey);
  const telemetryKinematicsSessionFresh =
    freshnessContext?.hasCurrentTelemetryKinematicsSample
      ? freshnessContext.hasCurrentTelemetryKinematicsSample(lookupKey)
      : telemetryStore.hasCurrentSessionKinematics
        ? telemetryStore.hasCurrentSessionKinematics(lookupKey)
        : freshnessContext?.hasCurrentTelemetrySessionSample
          ? freshnessContext.hasCurrentTelemetrySessionSample(lookupKey)
          : telemetryStore.hasCurrentSessionSample?.(lookupKey);

  return resolveLiveVehiclePose(vehicle, {
    fast: telemetryStore.getKinematics(lookupKey),
    telemetryLink,
    telemetryStatus: freshnessContext?.telemetryStatus ?? telemetryStore.status,
    telemetryLastDisconnectedAt:
      freshnessContext?.telemetryLastDisconnectedAt ??
      telemetryStore.lastDisconnectedAt,
    telemetryKinematicsSessionFresh,
    skgStatus: freshnessContext?.skgStatus ?? options.skgStatus,
    nowMs: options.nowMs ?? freshnessContext?.nowMs,
  });
}
