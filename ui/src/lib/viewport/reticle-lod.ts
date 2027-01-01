// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import { isFiniteNumber } from "../uxs";
import type { TacticalSafetyTone } from "./ned-grid";

export const CLOSE_RANGE_LOD_THRESHOLD_M = 3_000;
export const COMPACT_ZOOM_THRESHOLD_PX_PER_M = 0.08;

export const DECLUTTER_DENSITY_MIN = 0;
export const DECLUTTER_DENSITY_MAX = 100;
export const DECLUTTER_DENSITY_DEFAULT = 0;

export type DeclutterPreset = "none" | "minimal" | "tactical";
export type EntityLodTier = "articulated" | "compact" | "culled";

export function clampDeclutterDensity(value: number): number {
  if (!isFiniteNumber(value)) {
    return DECLUTTER_DENSITY_DEFAULT;
  }
  const rounded = Math.round(value);
  return Math.max(
    DECLUTTER_DENSITY_MIN,
    Math.min(DECLUTTER_DENSITY_MAX, rounded),
  );
}

/**
 * Maps continuous 0..100 declutter density to the highest preset at or below
 * the density (0..49 -> none, 50..99 -> minimal, 100 -> tactical).
 */
export function declutterPresetFromDensity(
  densityPct: number,
): DeclutterPreset {
  const clamped = clampDeclutterDensity(densityPct);
  if (clamped >= 100) {
    return "tactical";
  }
  if (clamped >= 50) {
    return "minimal";
  }
  return "none";
}

export function declutterDensityFromPreset(preset: DeclutterPreset): number {
  if (preset === "tactical") {
    return 100;
  }
  if (preset === "minimal") {
    return 50;
  }
  return 0;
}

/**
 * Advances `H` to the next preset above the current density, wrapping from
 * `tactical` (100) back to `none` (0).
 */
export function nextDeclutterDensity(currentDensityPct: number): number {
  const clamped = clampDeclutterDensity(currentDensityPct);
  if (clamped < 50) {
    return 50;
  }
  if (clamped < 100) {
    return 100;
  }
  return 0;
}

export interface LodEvaluationInput {
  readonly rangeM: number;
  readonly zoomPxPerM: number;
  readonly visible: boolean;
}

export function resolveEntityLod(input: LodEvaluationInput): EntityLodTier {
  if (
    !input.visible ||
    !isFiniteNumber(input.rangeM) ||
    input.rangeM < 0 ||
    !isFiniteNumber(input.zoomPxPerM) ||
    input.zoomPxPerM <= 0
  ) {
    return "culled";
  }
  if (
    input.rangeM < CLOSE_RANGE_LOD_THRESHOLD_M &&
    input.zoomPxPerM >= COMPACT_ZOOM_THRESHOLD_PX_PER_M
  ) {
    return "articulated";
  }
  return "compact";
}

export interface RangeAndBearing {
  readonly rangeM: number;
  readonly bearingDeg: number;
}

/**
 * Computes horizontal range (meters) and true bearing ([0, 360) deg clockwise
 * from North) from `fromNed` [northM, eastM] to `toNed` [northM, eastM].
 */
export function computeRangeAndBearing(
  fromNed: readonly [number, number],
  toNed: readonly [number, number],
): RangeAndBearing {
  if (
    !isFiniteNumber(fromNed[0]) ||
    !isFiniteNumber(fromNed[1]) ||
    !isFiniteNumber(toNed[0]) ||
    !isFiniteNumber(toNed[1])
  ) {
    return { rangeM: 0, bearingDeg: 0 };
  }
  const dNorth = toNed[0] - fromNed[0];
  const dEast = toNed[1] - fromNed[1];
  const rangeM = Math.hypot(dNorth, dEast);
  if (rangeM < 1e-6) {
    return { rangeM: 0, bearingDeg: 0 };
  }
  const rawDeg = (Math.atan2(dEast, dNorth) * 180) / Math.PI;
  const bearingDeg = ((rawDeg % 360) + 360) % 360;
  return {
    rangeM,
    bearingDeg: Object.is(bearingDeg, -0) ? 0 : bearingDeg,
  };
}

export function formatRangeBearingCallout(
  rangeM: number,
  bearingDeg: number,
): string {
  const safeRange = isFiniteNumber(rangeM) && rangeM >= 0 ? rangeM : 0;
  const safeBearing = isFiniteNumber(bearingDeg)
    ? ((Math.round(bearingDeg) % 360) + 360) % 360
    : 0;
  const brgStr = String(safeBearing).padStart(3, "0");
  if (safeRange < 1_000) {
    return `${Math.round(safeRange)}m ${brgStr}°`;
  }
  return `${(safeRange / 1_000).toFixed(1)}km ${brgStr}°`;
}

export function computeReticleBoxHalfPx(
  lod: Exclude<EntityLodTier, "culled">,
  physicalRadiusM: number,
  zoomPxPerM: number,
): number {
  const safeRadius =
    isFiniteNumber(physicalRadiusM) && physicalRadiusM > 0
      ? physicalRadiusM
      : 3;
  const safeZoom =
    isFiniteNumber(zoomPxPerM) && zoomPxPerM > 0 ? zoomPxPerM : 1;
  const projectedHalf = safeRadius * safeZoom;
  if (lod === "compact") {
    return Math.max(8, Math.min(12, Math.round(projectedHalf)));
  }
  return Math.max(15, Math.min(32, Math.round(projectedHalf)));
}

export interface ScreenRect {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

export function rectsOverlap(a: ScreenRect, b: ScreenRect, padPx = 0): boolean {
  return (
    a.x - padPx < b.x + b.width &&
    a.x + a.width + padPx > b.x &&
    a.y - padPx < b.y + b.height &&
    a.y + a.height + padPx > b.y
  );
}

export interface PlaceMissionRouteLabelInput {
  readonly anchorX: number;
  readonly anchorY: number;
  readonly boxWidthPx: number;
  readonly boxHeightPx?: number;
  readonly calloutObstacles: readonly ScreenRect[];
  readonly symbolObstacles?: readonly ScreenRect[];
  readonly viewportWidthPx?: number;
  readonly viewportHeightPx?: number;
  readonly minTopPx?: number;
  readonly padPx?: number;
}

export interface PlacedMissionRouteLabel {
  readonly x: number;
  readonly baselineY: number;
  readonly rect: ScreenRect;
}

const MISSION_LABEL_RADIAL_STEPS_PX = [
  8, 22, 36, 52, 68, 86, 108, 132, 164, 204,
] as const;

/**
 * Places a backed mission route pill (`START`, `END`, `WP <k>`) around
 * `(anchorX, anchorY)` so its `drawHudTextBacking` rectangle never overlaps
 * visible vehicle/contact callout rectangles or previously placed route pills,
 * preferring in-bounds positions that also clear vehicle reticle boxes.
 */
export function placeMissionRouteLabel(
  input: PlaceMissionRouteLabelInput,
): PlacedMissionRouteLabel {
  const w = Math.max(
    16,
    isFiniteNumber(input.boxWidthPx) ? Math.ceil(input.boxWidthPx) : 48,
  );
  const h = Math.max(
    12,
    isFiniteNumber(input.boxHeightPx) ? Math.ceil(input.boxHeightPx) : 14,
  );
  const pad = isFiniteNumber(input.padPx) && input.padPx >= 0 ? input.padPx : 2;
  const ax = isFiniteNumber(input.anchorX) ? input.anchorX : 0;
  const ay = isFiniteNumber(input.anchorY) ? input.anchorY : 0;
  const symbolObstacles = input.symbolObstacles ?? [];

  const minTop =
    isFiniteNumber(input.minTopPx) && input.minTopPx >= 0 ? input.minTopPx : 4;
  const hasViewport =
    isFiniteNumber(input.viewportWidthPx) &&
    isFiniteNumber(input.viewportHeightPx) &&
    input.viewportWidthPx >= w + 8 &&
    input.viewportHeightPx >= minTop + h + 4;
  const maxLeft = hasViewport ? input.viewportWidthPx! - 4 - w : 0;
  const maxTop = hasViewport ? input.viewportHeightPx! - 4 - h : 0;

  const isInBounds = (rect: ScreenRect): boolean =>
    !hasViewport ||
    (rect.x >= 4 && rect.y >= minTop && rect.x <= maxLeft && rect.y <= maxTop);

  const candidates: ScreenRect[] = [];
  const pushCandidate = (rawX: number, rawY: number): void => {
    const rx = Math.round(rawX);
    const ry = Math.round(rawY);
    candidates.push({ x: rx, y: ry, width: w, height: h });
    if (hasViewport) {
      const cx = Math.max(4, Math.min(maxLeft, rx));
      const cy = Math.max(minTop, Math.min(maxTop, ry));
      if (cx !== rx || cy !== ry) {
        candidates.push({ x: cx, y: cy, width: w, height: h });
      }
    }
  };

  for (const d of MISSION_LABEL_RADIAL_STEPS_PX) {
    pushCandidate(ax + d, ay - h - 3);
    pushCandidate(ax + d, ay - h * 0.5);
    pushCandidate(ax - w * 0.5, ay - d - h);
    pushCandidate(ax - d - w, ay - h * 0.5);
    pushCandidate(ax - w * 0.5, ay + d);
    pushCandidate(ax - d - w, ay - d - h);
    pushCandidate(ax - d - w, ay + d);
    pushCandidate(ax + d, ay - d - h);
    pushCandidate(ax + d, ay + d);
  }

  const clearsCallouts = (rect: ScreenRect): boolean =>
    !input.calloutObstacles.some((obs) => rectsOverlap(rect, obs, pad));
  const clearsSymbols = (rect: ScreenRect): boolean =>
    !symbolObstacles.some((sym) => rectsOverlap(rect, sym, pad));

  const toPlaced = (rect: ScreenRect): PlacedMissionRouteLabel => ({
    x: rect.x + 3,
    baselineY: rect.y + 11,
    rect,
  });

  for (const rect of candidates) {
    if (isInBounds(rect) && clearsCallouts(rect) && clearsSymbols(rect)) {
      return toPlaced(rect);
    }
  }
  for (const rect of candidates) {
    if (isInBounds(rect) && clearsCallouts(rect)) {
      return toPlaced(rect);
    }
  }
  for (const rect of candidates) {
    if (clearsCallouts(rect)) {
      return toPlaced(rect);
    }
  }
  return toPlaced(candidates[0]!);
}

export interface OverlayCandidate {
  readonly entityId: string;
  readonly isOwnship: boolean;
  readonly safetyTone: TacticalSafetyTone;
  readonly isSelected: boolean;
  readonly isTethered: boolean;
  readonly isStale: boolean;
  readonly x: number;
  readonly y: number;
  readonly visible: boolean;
  readonly rangeM: number;
  readonly bearingDeg: number;
  readonly physicalRadiusM?: number;
  readonly primaryLabel: string;
  readonly secondaryLabel?: string;
  readonly rangeBearingLabel?: string;
}

export interface PlannedOverlayItem {
  readonly entityId: string;
  readonly priorityTier: number;
  readonly protected: boolean;
  readonly lod: Exclude<EntityLodTier, "culled">;
  readonly boxHalfPx: number;
  readonly showReticleBox: boolean;
  readonly showCallout: boolean;
  readonly showSecondaryLine: boolean;
  readonly showVectors: boolean;
  readonly rangeBearingLabel: string;
  readonly calloutRect: ScreenRect;
}

export interface ScreenSpaceOverlayPlan {
  readonly items: readonly PlannedOverlayItem[];
  readonly byEntityId: ReadonlyMap<string, PlannedOverlayItem>;
  readonly culledCount: number;
  readonly occludedCalloutCount: number;
}

export interface PlanScreenSpaceOverlaysOptions {
  readonly declutterDensity: number;
  readonly zoomPxPerM: number;
}

const CALLOUT_BASE_PAD_PX = 4;

function resolvePriorityTier(candidate: OverlayCandidate): number {
  if (candidate.isSelected || candidate.isTethered) {
    return 0;
  }
  if (candidate.isOwnship && candidate.safetyTone === "error") {
    return 1;
  }
  if (candidate.isOwnship && candidate.safetyTone === "warning") {
    return 2;
  }
  if (candidate.isOwnship) {
    return 3;
  }
  if (!candidate.isStale) {
    return 4;
  }
  return 5;
}

function estimateCalloutRect(
  x: number,
  y: number,
  boxHalfPx: number,
  isOwnship: boolean,
  primaryLabel: string,
  secondaryLabel: string | undefined,
  rangeBearingLabel: string,
): ScreenRect {
  const maxChars = Math.max(
    primaryLabel.length,
    secondaryLabel?.length ?? 0,
    rangeBearingLabel.length,
    8,
  );
  const width = Math.max(64, Math.ceil(maxChars * 7) + 8);
  // shortcut: width estimates 7 px per UTF-16 code unit (11 px monospace Latin advance), so wide glyphs (e.g. CJK) can paint past this rect; measure with the canvas font when issue #102 lands.
  // Heights are density-invariant so Pass 1 AABB occlusion preserves strict monotonicity across 0..100 declutter:
  // - Vehicles paint up to 3 lines: y-4 (ascender y-14), y+10, y+23 (descender y+26) -> height 40 (or 2 lines -> height 27 when self omits separation).
  // - Contacts paint up to 2 lines: y-2 (ascender y-12), y+11 (descender y+14) -> height 26.
  if (isOwnship) {
    return {
      x: x + boxHalfPx + 5,
      y: y - 14,
      width,
      height: rangeBearingLabel === "" ? 27 : 40,
    };
  }
  return {
    x: x + boxHalfPx + 5,
    y: y - 12,
    width,
    height: 26,
  };
}

/**
 * Computes frustum culling, distance+zoom LOD, screen-space bounding boxes,
 * range/bearing callouts, and monotonic priority-ordered AABB occlusion
 * declutter for tracked `uxs.*` and `cop.*` entities in a single rAF frame.
 *
 * Selected, tethered, and `error`/`warning` ownship UXS vehicles are always
 * protected from density/occlusion suppression.
 */
export function planScreenSpaceOverlays(
  candidates: readonly OverlayCandidate[],
  options: PlanScreenSpaceOverlaysOptions,
): ScreenSpaceOverlayPlan {
  const density = clampDeclutterDensity(options.declutterDensity);
  const preset = declutterPresetFromDensity(density);
  const showSecondaryDefault = preset === "none";

  interface WorkingItem {
    readonly candidate: OverlayCandidate;
    readonly priorityTier: number;
    readonly isProtected: boolean;
    readonly lod: Exclude<EntityLodTier, "culled">;
    readonly boxHalfPx: number;
    readonly rangeBearingLabel: string;
    readonly calloutRect: ScreenRect;
  }

  const visibleItems: WorkingItem[] = [];
  let culledCount = 0;

  for (const candidate of candidates) {
    if (
      !candidate.visible ||
      !isFiniteNumber(candidate.x) ||
      !isFiniteNumber(candidate.y)
    ) {
      culledCount += 1;
      continue;
    }
    const lod = resolveEntityLod({
      rangeM: candidate.rangeM,
      zoomPxPerM: options.zoomPxPerM,
      visible: candidate.visible,
    });
    if (lod === "culled") {
      culledCount += 1;
      continue;
    }
    const priorityTier = resolvePriorityTier(candidate);
    const isProtected = priorityTier <= 2;
    const boxHalfPx = computeReticleBoxHalfPx(
      lod,
      candidate.physicalRadiusM ?? (candidate.isOwnship ? 4 : 6),
      options.zoomPxPerM,
    );
    const rangeBearingLabel =
      candidate.rangeBearingLabel ??
      formatRangeBearingCallout(candidate.rangeM, candidate.bearingDeg);
    const calloutRect = estimateCalloutRect(
      candidate.x,
      candidate.y,
      boxHalfPx,
      candidate.isOwnship,
      candidate.primaryLabel,
      candidate.secondaryLabel,
      rangeBearingLabel,
    );
    visibleItems.push({
      candidate,
      priorityTier,
      isProtected,
      lod,
      boxHalfPx,
      rangeBearingLabel,
      calloutRect,
    });
  }

  visibleItems.sort((a, b) => {
    if (a.priorityTier !== b.priorityTier) {
      return a.priorityTier - b.priorityTier;
    }
    if (a.candidate.rangeM !== b.candidate.rangeM) {
      return a.candidate.rangeM - b.candidate.rangeM;
    }
    return a.candidate.entityId.localeCompare(b.candidate.entityId);
  });

  // Pass 1: priority-ordered base AABB occlusion applied whenever declutter
  // density > 0 so no lower-priority callout overlaps a higher-priority
  // callout (density === 0 renders all visible callouts unfiltered).
  const occupiedRects: ScreenRect[] = [];
  const unobstructedNonProtectedIds = new Set<string>();
  for (const item of visibleItems) {
    if (item.isProtected) {
      occupiedRects.push(item.calloutRect);
      continue;
    }
    const collides = occupiedRects.some((rect) =>
      rectsOverlap(rect, item.calloutRect, CALLOUT_BASE_PAD_PX),
    );
    if (!collides) {
      occupiedRects.push(item.calloutRect);
      unobstructedNonProtectedIds.add(item.candidate.entityId);
    }
  }

  // Pass 2: monotonic density budget over unobstructed non-protected callouts
  // (density = 0 -> 100%, 50 -> 50%, 75 -> 25%, 100 -> 0%).
  const unobstructedCount = unobstructedNonProtectedIds.size;
  const allowedNonProtectedCallouts = Math.round(
    unobstructedCount * (1 - density / 100),
  );

  let nonProtectedKept = 0;
  let occludedCalloutCount = 0;
  const planned: PlannedOverlayItem[] = [];
  const byEntityId = new Map<string, PlannedOverlayItem>();

  for (const item of visibleItems) {
    let showCallout: boolean;
    if (item.isProtected || density === 0) {
      showCallout = true;
    } else if (
      unobstructedNonProtectedIds.has(item.candidate.entityId) &&
      nonProtectedKept < allowedNonProtectedCallouts
    ) {
      showCallout = true;
      nonProtectedKept += 1;
    } else {
      showCallout = false;
      occludedCalloutCount += 1;
    }

    const showReticleBox =
      item.isProtected || (item.lod === "articulated" && showCallout);
    const showVectors = item.lod === "articulated" || item.isProtected;
    const isSelfReference =
      item.candidate.isOwnship && item.rangeBearingLabel === "";
    const showSecondaryLine =
      showCallout &&
      (showSecondaryDefault || item.candidate.isSelected || isSelfReference);

    const plannedItem: PlannedOverlayItem = {
      entityId: item.candidate.entityId,
      priorityTier: item.priorityTier,
      protected: item.isProtected,
      lod: item.lod,
      boxHalfPx: item.boxHalfPx,
      showReticleBox,
      showCallout,
      showSecondaryLine,
      showVectors,
      rangeBearingLabel: item.rangeBearingLabel,
      calloutRect: item.calloutRect,
    };
    planned.push(plannedItem);
    byEntityId.set(item.candidate.entityId, plannedItem);
  }

  return {
    items: planned,
    byEntityId,
    culledCount,
    occludedCalloutCount,
  };
}
