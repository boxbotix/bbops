// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { type ViewportStore, isCopLayer } from "../stores/viewport.svelte";
import {
  isFiniteNumber,
  isRecord,
  isValidEntityIdString,
  isValidLatLon,
} from "../uxs";
import { MAX_ZOOM_PX_PER_M, MIN_ZOOM_PX_PER_M } from "../viewport/ned-grid";
import { isFlirRamp, isOpticsPreset } from "../viewport/optics/shaders";

export const DEFAULT_DIRECTOR_EVENTS_PATH = "/cop/director/events";

export type ViewportDirectiveKind =
  "flyTo" | "tetherEntity" | "toggleLayer" | "setOpticsPreset";

export interface AppliedDirectiveResult {
  readonly applied: boolean;
  readonly kind?: ViewportDirectiveKind;
  readonly reason?: string;
}

/**
 * Strictly validates and applies a viewport-only SSE directive to viewportStore.
 * Drops malformed, out-of-bounds, unknown, or actuation-named payloads safely
 * without throwing or mutating store state.
 */
export function applyViewportDirective(
  raw: unknown,
  viewportStore: ViewportStore,
  onSyncHash?: (hash: string) => void,
): AppliedDirectiveResult {
  let candidate: unknown = raw;
  if (typeof candidate === "string") {
    try {
      candidate = JSON.parse(candidate);
    } catch {
      return { applied: false, reason: "invalid_json" };
    }
  }
  if (
    !isRecord(candidate) ||
    typeof candidate.kind !== "string" ||
    !isRecord(candidate.payload)
  ) {
    return { applied: false, reason: "invalid_envelope" };
  }

  const payload = candidate.payload;
  switch (candidate.kind) {
    case "flyTo": {
      const lat = payload.lat;
      const lon = payload.lon;
      if (
        typeof lat !== "number" ||
        typeof lon !== "number" ||
        !isValidLatLon(lat, lon)
      ) {
        return { applied: false, reason: "invalid_coordinates" };
      }
      const zoom = payload.zoom_px_per_m;
      if (
        zoom !== undefined &&
        (!isFiniteNumber(zoom) ||
          zoom < MIN_ZOOM_PX_PER_M ||
          zoom > MAX_ZOOM_PX_PER_M)
      ) {
        return { applied: false, reason: "invalid_zoom" };
      }
      const bearing = payload.bearing_deg;
      if (
        bearing !== undefined &&
        (!isFiniteNumber(bearing) || bearing < -180 || bearing > 180)
      ) {
        return { applied: false, reason: "invalid_bearing" };
      }
      const pitch = payload.pitch_deg;
      if (
        pitch !== undefined &&
        (!isFiniteNumber(pitch) || pitch < 0 || pitch > 60)
      ) {
        return { applied: false, reason: "invalid_pitch" };
      }
      viewportStore.tetherEntity(null);
      viewportStore.setCameraPose({
        latDeg: lat,
        lonDeg: lon,
        zoomPxPerM: zoom ?? viewportStore.cameraPose?.zoomPxPerM,
        bearingDeg: bearing ?? viewportStore.cameraPose?.bearingDeg ?? 0,
      });
      if (pitch !== undefined) {
        viewportStore.setPitchDeg(pitch);
      }
      onSyncHash?.(viewportStore.toUrlHash());
      return { applied: true, kind: "flyTo" };
    }

    case "tetherEntity": {
      const rawId = payload.entity_id;
      if (rawId !== null && rawId !== undefined) {
        if (typeof rawId !== "string" || !isValidEntityIdString(rawId.trim())) {
          return { applied: false, reason: "invalid_entity_id" };
        }
      }
      const entityId =
        typeof rawId === "string" && rawId.trim().length > 0
          ? rawId.trim()
          : null;
      if (payload.chase_lock === true && payload.cockpit_lock === true) {
        return { applied: false, reason: "conflicting_locks" };
      }
      // Camera tether MUST NOT mutate selectedEntityId or selectedCommandableVehicle,
      // which drives PilotWorkspace/ControlPanel actuation and teleop reconciliation.
      viewportStore.tetherEntity(entityId);
      if (entityId !== null) {
        if (payload.cockpit_lock === true) {
          viewportStore.setCockpitLock(true);
        } else if (payload.chase_lock === true) {
          viewportStore.setChaseLock(true);
        } else if (payload.chase_lock === false) {
          viewportStore.setChaseLock(false);
        }
      }
      onSyncHash?.(viewportStore.toUrlHash());
      return { applied: true, kind: "tetherEntity" };
    }

    case "toggleLayer": {
      if (!isCopLayer(payload.layer)) {
        return { applied: false, reason: "invalid_layer" };
      }
      if (
        payload.enabled !== undefined &&
        typeof payload.enabled !== "boolean"
      ) {
        return { applied: false, reason: "invalid_enabled" };
      }
      viewportStore.toggleLayer(payload.layer, payload.enabled);
      onSyncHash?.(viewportStore.toUrlHash());
      return { applied: true, kind: "toggleLayer" };
    }

    case "setOpticsPreset": {
      if (!isOpticsPreset(payload.preset)) {
        return { applied: false, reason: "invalid_preset" };
      }
      if (payload.flir_ramp !== undefined && !isFlirRamp(payload.flir_ramp)) {
        return { applied: false, reason: "invalid_flir_ramp" };
      }
      if (
        payload.contrast !== undefined &&
        (!isFiniteNumber(payload.contrast) ||
          payload.contrast < 0.5 ||
          payload.contrast > 2.0)
      ) {
        return { applied: false, reason: "invalid_contrast" };
      }
      if (
        payload.gain !== undefined &&
        (!isFiniteNumber(payload.gain) ||
          payload.gain < 0.5 ||
          payload.gain > 2.0)
      ) {
        return { applied: false, reason: "invalid_gain" };
      }
      viewportStore.setOpticsPreset(payload.preset);
      if (payload.flir_ramp !== undefined) {
        viewportStore.setFlirRamp(payload.flir_ramp);
      }
      if (payload.contrast !== undefined) {
        viewportStore.setOpticsContrast(payload.contrast);
      }
      if (payload.gain !== undefined) {
        viewportStore.setOpticsGain(payload.gain);
      }
      onSyncHash?.(viewportStore.toUrlHash());
      return { applied: true, kind: "setOpticsPreset" };
    }

    default:
      return { applied: false, reason: "unsupported_directive" };
  }
}

export interface EventSourceLike {
  addEventListener(
    type: string,
    listener: (ev: { data: string }) => void,
  ): void;
  close(): void;
}

export interface DirectorConnectionOptions {
  readonly url?: string;
  readonly onSyncHash?: (hash: string) => void;
  readonly onDirectiveApplied?: (result: AppliedDirectiveResult) => void;
  readonly createEventSource?: (url: string) => EventSourceLike;
}

export interface DirectorConnection {
  close(): void;
}

/**
 * Connects to GET /cop/director/events (viewport-only SSE) and dispatches
 * validated directives onto viewportStore. Returns a clean close() handle.
 */
export function connectDirectorEvents(
  viewportStore: ViewportStore,
  options: DirectorConnectionOptions = {},
): DirectorConnection {
  const url = options.url ?? DEFAULT_DIRECTOR_EVENTS_PATH;
  const factory =
    options.createEventSource ??
    (typeof EventSource !== "undefined"
      ? (u: string) => new EventSource(u) as unknown as EventSourceLike
      : null);
  if (!factory) {
    return { close: () => {} };
  }
  let source: EventSourceLike | null = null;
  try {
    source = factory(url);
    source.addEventListener("directive", (ev) => {
      const result = applyViewportDirective(
        ev.data,
        viewportStore,
        options.onSyncHash,
      );
      if (result.applied) {
        options.onDirectiveApplied?.(result);
      }
    });
  } catch {
    return { close: () => {} };
  }
  return {
    close() {
      source?.close();
      source = null;
    },
  };
}
