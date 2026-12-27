// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import {
  UXS_DOMAIN_KINDS,
  type UxsDomainKind,
  isFiniteNumber,
  isUxsDomainKind,
  isValidEntityIdString,
  isValidLatLon,
} from "../uxs";
import {
  DEFAULT_ZOOM_PX_PER_M,
  MAX_CAMERA_PITCH_DEG,
  MAX_ZOOM_PX_PER_M,
  MIN_CAMERA_PITCH_DEG,
  MIN_ZOOM_PX_PER_M,
  OBLIQUE_CAMERA_PITCH_DEG,
} from "../viewport/ned-grid";
import {
  FLIR_RAMPS,
  type FlirRamp,
  OPTICS_CONTRAST_DEFAULT,
  OPTICS_GAIN_DEFAULT,
  OPTICS_PRESETS,
  type OpticsPreset,
  clampOpticsContrast,
  clampOpticsGain,
  isFlirRamp,
  isOpticsPreset,
  nextOpticsPreset,
} from "../viewport/optics/shaders";
import {
  DECLUTTER_DENSITY_DEFAULT,
  clampDeclutterDensity,
  declutterDensityFromPreset,
  declutterPresetFromDensity,
  nextDeclutterDensity,
} from "../viewport/reticle-lod";
import { UI_THEMES, type UiTheme, isUiTheme } from "../viewport/theme-palette";
import type {
  CopEntityState,
  SkgStore,
  VehicleEntityState,
} from "./skg.svelte";

export { UI_THEMES };
export type { UiTheme };
export { isUiTheme };

export const WORKSPACE_MODES = ["cop", "pilot", "bench", "cortex"] as const;
export type WorkspaceMode = (typeof WORKSPACE_MODES)[number];

export const PILOT_LAYOUTS = ["map", "split"] as const;
export type PilotLayout = (typeof PILOT_LAYOUTS)[number];

export const COP_LAYERS = [
  "vehicles",
  "contacts",
  "trails",
  "grid",
  "alerts",
  "annotations",
] as const;
export type CopLayer = (typeof COP_LAYERS)[number];

export const DECLUTTER_LEVELS = ["none", "minimal", "tactical"] as const;
export type DeclutterLevel = (typeof DECLUTTER_LEVELS)[number];

export { FLIR_RAMPS, OPTICS_PRESETS };
export type { FlirRamp, OpticsPreset };

export interface ViewportCameraPose {
  readonly latDeg: number | null;
  readonly lonDeg: number | null;
  readonly northM: number;
  readonly eastM: number;
  readonly zoomPxPerM: number;
  readonly bearingDeg: number;
}

export interface ViewportSnapshot {
  workspace: WorkspaceMode;
  pilotLayout: PilotLayout;
  lightsOut: boolean;
  selectedEntityId: string | null;
  tetheredEntityId: string | null;
  chaseLock: boolean;
  cockpitLock: boolean;
  pitchDeg: number;
  cameraPose: ViewportCameraPose | null;
  domainFilter: readonly UxsDomainKind[];
  visibleLayers: readonly CopLayer[];
  activeMapLayers: readonly string[] | null;
  declutter: DeclutterLevel;
  declutterDensity: number;
  opticsPreset: OpticsPreset;
  flirRamp: FlirRamp;
  opticsContrast: number;
  opticsGain: number;
}

export interface ShortcutStorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

export const CHARACTER_SHORTCUTS_STORAGE_KEY =
  "bbops.characterShortcutsEnabled";

export interface ViewportStoreOptions {
  skgStore?: Pick<SkgStore, "getEntity" | "getCommandableVehicle">;
  initialHash?: string;
  storage?: ShortcutStorageLike | null;
  initialCharacterShortcutsEnabled?: boolean;
  initialSystemPrefersHighContrast?: boolean;
  initialUiThemeOverride?: UiTheme | null;
  initialPrefersReducedMotion?: boolean;
}

export interface ViewportStore {
  readonly workspace: WorkspaceMode;
  readonly pilotLayout: PilotLayout;
  readonly lightsOut: boolean;
  readonly characterShortcutsEnabled: boolean;
  readonly uiTheme: UiTheme;
  readonly uiThemeOverride: UiTheme | null;
  readonly prefersReducedMotion: boolean;
  readonly selectedEntityId: string | null;
  readonly tetheredEntityId: string | null;
  readonly chaseLock: boolean;
  readonly cockpitLock: boolean;
  readonly pitchDeg: number;
  readonly cameraPose: ViewportCameraPose | null;
  readonly hasExplicitCamera: boolean;
  readonly domainFilter: readonly UxsDomainKind[];
  readonly visibleLayers: readonly CopLayer[];
  readonly activeMapLayers: readonly string[] | null;
  readonly declutter: DeclutterLevel;
  readonly declutterDensity: number;
  readonly opticsPreset: OpticsPreset;
  readonly flirRamp: FlirRamp;
  readonly opticsContrast: number;
  readonly opticsGain: number;
  readonly hashRevision: number;
  readonly selectedEntity: CopEntityState | null;
  readonly selectedCommandableVehicle: VehicleEntityState | null;
  setWorkspace(mode: WorkspaceMode): void;
  setPilotLayout(layout: PilotLayout): void;
  togglePilotLayout(): void;
  setLightsOut(enabled?: boolean): void;
  setCharacterShortcutsEnabled(enabled?: boolean): void;
  setUiTheme(theme: UiTheme | null): void;
  toggleUiTheme(): void;
  setSystemPrefersHighContrast(prefersMore: boolean): void;
  setPrefersReducedMotion(reduced: boolean): void;
  selectEntity(entityId: string | null): void;
  tetherEntity(entityId: string | null): void;
  setChaseLock(enabled: boolean): void;
  setCockpitLock(enabled: boolean): void;
  setPitchDeg(pitchDeg: number): void;
  toggleObliquePitch(): void;
  resetNorthUp(): void;
  setCameraPose(pose: Partial<ViewportCameraPose> | null): void;
  setDomainFilter(domains: Iterable<UxsDomainKind>): void;
  toggleLayer(layer: CopLayer, enabled?: boolean): void;
  setActiveMapLayers(layerIds: Iterable<string> | null): void;
  toggleMapLayer(
    layerId: string,
    allKnownLayerIds: readonly string[],
    enabled?: boolean,
  ): void;
  isDomainVisible(domain: UxsDomainKind): boolean;
  isLayerVisible(layer: CopLayer): boolean;
  isMapLayerVisible(layerId: string): boolean;
  setDeclutter(level: DeclutterLevel): void;
  setDeclutterDensity(densityPct: number): void;
  cycleDeclutter(): void;
  setOpticsPreset(preset: OpticsPreset): void;
  cycleOpticsPreset(): void;
  setFlirRamp(ramp: FlirRamp): void;
  setOpticsContrast(contrast: number): void;
  setOpticsGain(gain: number): void;
  snapshot(): ViewportSnapshot;
  toUrlHash(): string;
  applyUrlHash(hash: string): void;
  reset(): void;
}

const EMPTY_SET_SENTINEL = "none";
const LIGHTS_OUT_CHROME_TOKEN = "lights-out";
const MAP_LAYER_ID_RE = /^[a-z0-9][a-z0-9._-]{0,63}$/i;
const MAX_NED_COORD_ABS_M = 10_000_000;

function roundDecimals(val: number, decimals: number): number {
  const factor = Math.pow(10, decimals);
  const rounded = Math.round(val * factor) / factor;
  return Object.is(rounded, -0) ? 0 : rounded;
}

function wrapSignedDeg(deg: number): number {
  if (!isFiniteNumber(deg)) {
    return 0;
  }
  let wrapped = ((((deg + 180) % 360) + 360) % 360) - 180;
  if (wrapped <= -180) {
    wrapped += 360;
  }
  return Object.is(wrapped, -0) ? 0 : wrapped;
}

function normalizePitchDeg(raw: number): number {
  if (!isFiniteNumber(raw)) {
    return MIN_CAMERA_PITCH_DEG;
  }
  const clamped = Math.max(
    MIN_CAMERA_PITCH_DEG,
    Math.min(MAX_CAMERA_PITCH_DEG, raw),
  );
  return roundDecimals(clamped, 1);
}

function isValidCameraPoseInput(
  pose: Partial<ViewportCameraPose> | null | undefined,
): boolean {
  if (!pose) {
    return false;
  }
  if (
    pose.latDeg !== null &&
    pose.latDeg !== undefined &&
    pose.lonDeg !== null &&
    pose.lonDeg !== undefined &&
    !isValidLatLon(pose.latDeg, pose.lonDeg)
  ) {
    return false;
  }
  const rawNorth = pose.northM ?? 0;
  const rawEast = pose.eastM ?? 0;
  if (!isFiniteNumber(rawNorth) || !isFiniteNumber(rawEast)) {
    return false;
  }
  const rawZoom = pose.zoomPxPerM ?? DEFAULT_ZOOM_PX_PER_M;
  if (!isFiniteNumber(rawZoom) || rawZoom <= 0) {
    return false;
  }
  const rawBearing = pose.bearingDeg ?? 0;
  return isFiniteNumber(rawBearing);
}

function normalizeCameraPose(
  pose: Partial<ViewportCameraPose> | null | undefined,
): ViewportCameraPose | null {
  if (!pose || !isValidCameraPoseInput(pose)) {
    return null;
  }
  let latDeg: number | null = null;
  let lonDeg: number | null = null;
  if (
    pose.latDeg !== null &&
    pose.latDeg !== undefined &&
    pose.lonDeg !== null &&
    pose.lonDeg !== undefined
  ) {
    latDeg = roundDecimals(pose.latDeg, 6);
    lonDeg = roundDecimals(pose.lonDeg, 6);
  }
  const rawNorth = pose.northM ?? 0;
  const rawEast = pose.eastM ?? 0;
  const northM = roundDecimals(
    Math.max(-MAX_NED_COORD_ABS_M, Math.min(MAX_NED_COORD_ABS_M, rawNorth)),
    2,
  );
  const eastM = roundDecimals(
    Math.max(-MAX_NED_COORD_ABS_M, Math.min(MAX_NED_COORD_ABS_M, rawEast)),
    2,
  );
  const rawZoom = pose.zoomPxPerM ?? DEFAULT_ZOOM_PX_PER_M;
  const zoomPxPerM = roundDecimals(
    Math.max(MIN_ZOOM_PX_PER_M, Math.min(MAX_ZOOM_PX_PER_M, rawZoom)),
    6,
  );
  const rawBearing = pose.bearingDeg ?? 0;
  const bearingDeg = roundDecimals(wrapSignedDeg(rawBearing), 2);

  if (
    latDeg === null &&
    lonDeg === null &&
    northM === 0 &&
    eastM === 0 &&
    zoomPxPerM === DEFAULT_ZOOM_PX_PER_M &&
    bearingDeg === 0
  ) {
    return null;
  }
  return {
    latDeg,
    lonDeg,
    northM: latDeg !== null ? 0 : northM,
    eastM: latDeg !== null ? 0 : eastM,
    zoomPxPerM,
    bearingDeg,
  };
}

function sanitizeMapLayerToken(token: unknown): string | null {
  if (typeof token !== "string") {
    return null;
  }
  const trimmed = token.trim().toLowerCase();
  return MAP_LAYER_ID_RE.test(trimmed) && trimmed !== EMPTY_SET_SENTINEL
    ? trimmed
    : null;
}

function canonicalizeMapLayers(layers: Iterable<string>): string[] {
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const unique = new Set<string>();
  for (const item of layers) {
    const clean = sanitizeMapLayerToken(item);
    if (clean !== null) {
      unique.add(clean);
    }
  }
  return Array.from(unique).sort();
}

function parseStrictFiniteNumber(raw: string | undefined): number | null {
  if (typeof raw !== "string") {
    return null;
  }
  const trimmed = raw.trim();
  if (trimmed.length === 0) {
    return null;
  }
  const num = Number(trimmed);
  return Number.isFinite(num) ? num : null;
}

function readStoredCharacterShortcutsEnabled(
  storage: ShortcutStorageLike | null | undefined,
): boolean {
  if (!storage) {
    return true;
  }
  try {
    const raw = storage.getItem(CHARACTER_SHORTCUTS_STORAGE_KEY)?.trim();
    if (raw === "false" || raw === "0") {
      return false;
    }
    if (raw === "true" || raw === "1") {
      return true;
    }
  } catch {
    // Ignore storage read failures in restricted browser contexts.
  }
  return true;
}

function writeStoredCharacterShortcutsEnabled(
  storage: ShortcutStorageLike | null | undefined,
  enabled: boolean,
): void {
  if (!storage) {
    return;
  }
  try {
    storage.setItem(
      CHARACTER_SHORTCUTS_STORAGE_KEY,
      enabled ? "true" : "false",
    );
  } catch {
    // Ignore storage write failures in restricted browser contexts.
  }
}

export function isWorkspaceMode(value: unknown): value is WorkspaceMode {
  return (
    typeof value === "string" &&
    (WORKSPACE_MODES as readonly string[]).includes(value)
  );
}

export function isPilotLayout(value: unknown): value is PilotLayout {
  return (
    typeof value === "string" &&
    (PILOT_LAYOUTS as readonly string[]).includes(value)
  );
}

export function isCopLayer(value: unknown): value is CopLayer {
  return (
    typeof value === "string" &&
    (COP_LAYERS as readonly string[]).includes(value)
  );
}

export function isDeclutterLevel(value: unknown): value is DeclutterLevel {
  return (
    typeof value === "string" &&
    (DECLUTTER_LEVELS as readonly string[]).includes(value)
  );
}

function sanitizeEntityIdInput(
  value: string | null | undefined,
): string | null {
  if (typeof value !== "string") {
    return null;
  }
  const trimmed = value.trim();
  return isValidEntityIdString(trimmed) ? trimmed : null;
}

function canonicalizeDomains(
  domains: Iterable<UxsDomainKind>,
): UxsDomainKind[] {
  const input = Array.from(domains);
  return UXS_DOMAIN_KINDS.filter((domain) => input.includes(domain));
}

function canonicalizeLayers(layers: Iterable<CopLayer>): CopLayer[] {
  const input = Array.from(layers);
  return COP_LAYERS.filter((layer) => input.includes(layer));
}

function sameOrderedList<T>(a: readonly T[], b: readonly T[]): boolean {
  if (a.length !== b.length) {
    return false;
  }
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) {
      return false;
    }
  }
  return true;
}

export function defaultViewportSnapshot(): ViewportSnapshot {
  return {
    workspace: "cop",
    pilotLayout: "map",
    lightsOut: false,
    selectedEntityId: null,
    tetheredEntityId: null,
    chaseLock: false,
    cockpitLock: false,
    pitchDeg: 0,
    cameraPose: null,
    domainFilter: [...UXS_DOMAIN_KINDS],
    visibleLayers: [...COP_LAYERS],
    activeMapLayers: null,
    declutter: "none",
    declutterDensity: DECLUTTER_DENSITY_DEFAULT,
    opticsPreset: "normal",
    flirRamp: "white-hot",
    opticsContrast: OPTICS_CONTRAST_DEFAULT,
    opticsGain: OPTICS_GAIN_DEFAULT,
  };
}

export function serializeViewportHash(state: ViewportSnapshot): string {
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const params = new URLSearchParams();

  if (isWorkspaceMode(state.workspace) && state.workspace !== "cop") {
    params.set("mode", state.workspace);
  }
  if (isPilotLayout(state.pilotLayout) && state.pilotLayout !== "map") {
    params.set("pilot", state.pilotLayout);
  }
  if (state.lightsOut === true) {
    params.set("chrome", LIGHTS_OUT_CHROME_TOKEN);
  }

  const sel = sanitizeEntityIdInput(state.selectedEntityId);
  const tether = sanitizeEntityIdInput(state.tetheredEntityId);

  if (sel !== null) {
    params.set("sel", sel);
  }
  if (tether !== null) {
    params.set("tether", tether);
    if (state.cockpitLock) {
      params.set("cockpit", "1");
    } else if (state.chaseLock) {
      params.set("chase", "1");
    }
  }

  const pitch = normalizePitchDeg(state.pitchDeg);
  if (pitch > 0) {
    params.set("pitch", String(pitch));
  }

  const pose = normalizeCameraPose(state.cameraPose);
  if (pose !== null) {
    if (pose.latDeg !== null && pose.lonDeg !== null) {
      params.set(
        "cam",
        `${pose.latDeg},${pose.lonDeg},${pose.zoomPxPerM},${pose.bearingDeg}`,
      );
    } else {
      params.set(
        "ned",
        `${pose.northM},${pose.eastM},${pose.zoomPxPerM},${pose.bearingDeg}`,
      );
    }
  }

  const domains = canonicalizeDomains(state.domainFilter);
  if (!sameOrderedList(domains, UXS_DOMAIN_KINDS)) {
    params.set(
      "domains",
      domains.length === 0 ? EMPTY_SET_SENTINEL : domains.join(","),
    );
  }

  const layers = canonicalizeLayers(state.visibleLayers);
  if (!sameOrderedList(layers, COP_LAYERS)) {
    params.set(
      "layers",
      layers.length === 0 ? EMPTY_SET_SENTINEL : layers.join(","),
    );
  }

  if (state.activeMapLayers !== null && state.activeMapLayers !== undefined) {
    const mapLayers = canonicalizeMapLayers(state.activeMapLayers);
    params.set(
      "maplayers",
      mapLayers.length === 0 ? EMPTY_SET_SENTINEL : mapLayers.join(","),
    );
  }

  const density =
    typeof state.declutterDensity === "number" &&
    Number.isFinite(state.declutterDensity)
      ? clampDeclutterDensity(state.declutterDensity)
      : isDeclutterLevel(state.declutter)
        ? declutterDensityFromPreset(state.declutter)
        : DECLUTTER_DENSITY_DEFAULT;
  if (density === 50) {
    params.set("declutter", "minimal");
  } else if (density === 100) {
    params.set("declutter", "tactical");
  } else if (density > 0) {
    params.set("declutter", String(density));
  }

  if (isOpticsPreset(state.opticsPreset) && state.opticsPreset !== "normal") {
    params.set("optics", state.opticsPreset);
  }
  if (isFlirRamp(state.flirRamp) && state.flirRamp !== "white-hot") {
    params.set("ramp", state.flirRamp);
  }
  const contrast = clampOpticsContrast(state.opticsContrast);
  if (contrast !== OPTICS_CONTRAST_DEFAULT) {
    params.set("contrast", String(contrast));
  }
  const gain = clampOpticsGain(state.opticsGain);
  if (gain !== OPTICS_GAIN_DEFAULT) {
    params.set("gain", String(gain));
  }

  const encoded = params.toString();
  return encoded.length > 0 ? `#${encoded}` : "";
}

export function hasExplicitCameraInHash(hash: string): boolean {
  if (typeof hash !== "string") {
    return false;
  }
  const stripped = hash.trim().replace(/^#/, "");
  if (stripped.length === 0) {
    return false;
  }
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const params = new URLSearchParams(stripped);
  if (sanitizeEntityIdInput(params.get("tether")) !== null) {
    return true;
  }
  const rawCam = params.get("cam");
  const rawNed = params.get("ned");
  if (rawCam !== null) {
    const parts = rawCam.split(",");
    if (parts.length === 4) {
      const lat = parseStrictFiniteNumber(parts[0]);
      const lon = parseStrictFiniteNumber(parts[1]);
      const zoom = parseStrictFiniteNumber(parts[2]);
      const bearing = parseStrictFiniteNumber(parts[3]);
      if (
        lat !== null &&
        lon !== null &&
        zoom !== null &&
        bearing !== null &&
        zoom > 0 &&
        isValidLatLon(lat, lon)
      ) {
        return true;
      }
    }
  } else if (rawNed !== null) {
    const parts = rawNed.split(",");
    if (parts.length === 4) {
      const north = parseStrictFiniteNumber(parts[0]);
      const east = parseStrictFiniteNumber(parts[1]);
      const zoom = parseStrictFiniteNumber(parts[2]);
      const bearing = parseStrictFiniteNumber(parts[3]);
      if (
        north !== null &&
        east !== null &&
        zoom !== null &&
        bearing !== null &&
        zoom > 0
      ) {
        return true;
      }
    }
  }
  return false;
}

export function parseViewportHash(hash: string): ViewportSnapshot {
  const defaults = defaultViewportSnapshot();
  if (typeof hash !== "string") {
    return defaults;
  }
  const stripped = hash.trim().replace(/^#/, "");
  if (stripped.length === 0) {
    return defaults;
  }

  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const params = new URLSearchParams(stripped);

  const rawMode = params.get("mode")?.trim();
  const workspace: WorkspaceMode = isWorkspaceMode(rawMode) ? rawMode : "cop";

  const rawPilot = params.get("pilot")?.trim();
  const pilotLayout: PilotLayout = isPilotLayout(rawPilot) ? rawPilot : "map";

  const rawChrome = params.get("chrome")?.trim();
  const lightsOut = rawChrome === LIGHTS_OUT_CHROME_TOKEN || rawChrome === "1";

  const selectedEntityId = sanitizeEntityIdInput(params.get("sel"));
  const tetheredEntityId = sanitizeEntityIdInput(params.get("tether"));

  const rawCockpit = params.get("cockpit");
  const cockpitLock =
    tetheredEntityId !== null && (rawCockpit === "1" || rawCockpit === "true");

  const rawChase = params.get("chase");
  const chaseLock =
    tetheredEntityId !== null &&
    !cockpitLock &&
    (rawChase === "1" || rawChase === "true");

  const parsedPitch = parseStrictFiniteNumber(params.get("pitch") ?? undefined);
  const pitchDeg = parsedPitch !== null ? normalizePitchDeg(parsedPitch) : 0;

  let cameraPose: ViewportCameraPose | null = null;
  const rawCam = params.get("cam");
  const rawNed = params.get("ned");
  if (rawCam !== null) {
    const parts = rawCam.split(",");
    if (parts.length === 4) {
      const lat = parseStrictFiniteNumber(parts[0]);
      const lon = parseStrictFiniteNumber(parts[1]);
      const zoom = parseStrictFiniteNumber(parts[2]);
      const bearing = parseStrictFiniteNumber(parts[3]);
      if (
        lat !== null &&
        lon !== null &&
        zoom !== null &&
        bearing !== null &&
        zoom > 0
      ) {
        cameraPose = normalizeCameraPose({
          latDeg: lat,
          lonDeg: lon,
          zoomPxPerM: zoom,
          bearingDeg: bearing,
        });
      }
    }
  } else if (rawNed !== null) {
    const parts = rawNed.split(",");
    if (parts.length === 4) {
      const north = parseStrictFiniteNumber(parts[0]);
      const east = parseStrictFiniteNumber(parts[1]);
      const zoom = parseStrictFiniteNumber(parts[2]);
      const bearing = parseStrictFiniteNumber(parts[3]);
      if (
        north !== null &&
        east !== null &&
        zoom !== null &&
        bearing !== null &&
        zoom > 0
      ) {
        cameraPose = normalizeCameraPose({
          northM: north,
          eastM: east,
          zoomPxPerM: zoom,
          bearingDeg: bearing,
        });
      }
    }
  }

  let domainFilter: UxsDomainKind[] = [...UXS_DOMAIN_KINDS];
  const rawDomains = params.get("domains");
  if (rawDomains !== null) {
    const trimmed = rawDomains.trim();
    if (trimmed === EMPTY_SET_SENTINEL) {
      domainFilter = [];
    } else if (trimmed.length > 0) {
      const validTokens = trimmed
        .split(",")
        .map((token) => token.trim())
        .filter(isUxsDomainKind);
      if (validTokens.length > 0) {
        domainFilter = canonicalizeDomains(validTokens);
      }
    }
  }

  // Empty/omitted `layers` (and all-unknown values) default all COP_LAYERS on;
  // explicit `#layers=` lists are strict opt-in with zero implicit migration for
  // omitted or newly introduced layers such as `"annotations"` (#105).
  let visibleLayers: CopLayer[] = [...COP_LAYERS];
  const rawLayers = params.get("layers");
  if (rawLayers !== null) {
    const trimmed = rawLayers.trim();
    if (trimmed === EMPTY_SET_SENTINEL) {
      visibleLayers = [];
    } else if (trimmed.length > 0) {
      const validTokens = trimmed
        .split(",")
        .map((token) => token.trim())
        .filter(isCopLayer);
      if (validTokens.length > 0) {
        visibleLayers = canonicalizeLayers(validTokens);
      }
    }
  }

  let activeMapLayers: string[] | null = null;
  const rawMapLayers = params.get("maplayers");
  if (rawMapLayers !== null) {
    const trimmed = rawMapLayers.trim();
    if (trimmed === EMPTY_SET_SENTINEL) {
      activeMapLayers = [];
    } else if (trimmed.length > 0) {
      const cleanTokens = canonicalizeMapLayers(trimmed.split(","));
      if (cleanTokens.length > 0) {
        activeMapLayers = cleanTokens;
      }
    }
  }

  const rawDeclutter = params.get("declutter")?.trim();
  let declutterDensity = DECLUTTER_DENSITY_DEFAULT;
  if (rawDeclutter !== undefined) {
    if (isDeclutterLevel(rawDeclutter)) {
      declutterDensity = declutterDensityFromPreset(rawDeclutter);
    } else if (/^(?:0|[1-9][0-9]?|100)$/.test(rawDeclutter)) {
      declutterDensity = clampDeclutterDensity(Number(rawDeclutter));
    }
  }
  const declutter: DeclutterLevel =
    declutterPresetFromDensity(declutterDensity);

  const rawOptics = params.get("optics")?.trim();
  const opticsPreset: OpticsPreset = isOpticsPreset(rawOptics)
    ? rawOptics
    : "normal";

  const rawRamp = params.get("ramp")?.trim();
  const flirRamp: FlirRamp = isFlirRamp(rawRamp) ? rawRamp : "white-hot";

  const parsedContrast = parseStrictFiniteNumber(
    params.get("contrast") ?? undefined,
  );
  const opticsContrast =
    parsedContrast !== null
      ? clampOpticsContrast(parsedContrast)
      : OPTICS_CONTRAST_DEFAULT;

  const parsedGain = parseStrictFiniteNumber(params.get("gain") ?? undefined);
  const opticsGain =
    parsedGain !== null ? clampOpticsGain(parsedGain) : OPTICS_GAIN_DEFAULT;

  return {
    workspace,
    pilotLayout,
    lightsOut,
    selectedEntityId,
    tetheredEntityId,
    chaseLock,
    cockpitLock,
    pitchDeg,
    cameraPose,
    domainFilter,
    visibleLayers,
    activeMapLayers,
    declutter,
    declutterDensity,
    opticsPreset,
    flirRamp,
    opticsContrast,
    opticsGain,
  };
}

function detectMediaQueryMatch(query: string): boolean {
  if (
    typeof window === "undefined" ||
    typeof window.matchMedia !== "function"
  ) {
    return false;
  }
  try {
    return Boolean(window.matchMedia(query)?.matches);
  } catch {
    return false;
  }
}

export function createViewportStore(
  options: ViewportStoreOptions = {},
): ViewportStore {
  const initial =
    options.initialHash !== undefined
      ? parseViewportHash(options.initialHash)
      : defaultViewportSnapshot();

  let workspace = $state<WorkspaceMode>(initial.workspace);
  let pilotLayout = $state<PilotLayout>(initial.pilotLayout);
  let lightsOut = $state<boolean>(initial.lightsOut);
  let characterShortcutsEnabled = $state<boolean>(
    options.initialCharacterShortcutsEnabled !== undefined
      ? Boolean(options.initialCharacterShortcutsEnabled)
      : readStoredCharacterShortcutsEnabled(options.storage),
  );
  let systemPrefersHighContrast = $state<boolean>(
    options.initialSystemPrefersHighContrast !== undefined
      ? Boolean(options.initialSystemPrefersHighContrast)
      : detectMediaQueryMatch("(prefers-contrast: more)"),
  );
  let uiThemeOverride = $state<UiTheme | null>(
    isUiTheme(options.initialUiThemeOverride)
      ? options.initialUiThemeOverride
      : null,
  );
  let prefersReducedMotion = $state<boolean>(
    options.initialPrefersReducedMotion !== undefined
      ? Boolean(options.initialPrefersReducedMotion)
      : detectMediaQueryMatch("(prefers-reduced-motion: reduce)"),
  );
  const uiTheme = $derived<UiTheme>(
    uiThemeOverride ?? (systemPrefersHighContrast ? "daylight" : "dark"),
  );
  let selectedEntityId = $state<string | null>(initial.selectedEntityId);
  let tetheredEntityId = $state<string | null>(initial.tetheredEntityId);
  let chaseLock = $state(initial.chaseLock);
  let cockpitLock = $state(initial.cockpitLock);
  let pitchDeg = $state<number>(initial.pitchDeg);
  let cameraPose = $state.raw<ViewportCameraPose | null>(initial.cameraPose);
  let hasExplicitCamera = $state<boolean>(
    options.initialHash !== undefined
      ? hasExplicitCameraInHash(options.initialHash)
      : false,
  );
  let domainFilter = $state.raw<readonly UxsDomainKind[]>(initial.domainFilter);
  let visibleLayers = $state.raw<readonly CopLayer[]>(initial.visibleLayers);
  let activeMapLayers = $state.raw<readonly string[] | null>(
    initial.activeMapLayers,
  );
  let declutterDensity = $state<number>(initial.declutterDensity);
  let opticsPreset = $state<OpticsPreset>(initial.opticsPreset);
  let flirRamp = $state<FlirRamp>(initial.flirRamp);
  let opticsContrast = $state<number>(initial.opticsContrast);
  let opticsGain = $state<number>(initial.opticsGain);
  let hashRevision = $state<number>(options.initialHash !== undefined ? 1 : 0);

  const declutter = $derived<DeclutterLevel>(
    declutterPresetFromDensity(declutterDensity),
  );

  const selectedEntity = $derived.by(() =>
    options.skgStore ? options.skgStore.getEntity(selectedEntityId) : null,
  );

  const selectedCommandableVehicle = $derived.by(() =>
    options.skgStore
      ? options.skgStore.getCommandableVehicle(selectedEntityId)
      : null,
  );

  function applySnapshot(next: ViewportSnapshot): void {
    workspace = isWorkspaceMode(next.workspace) ? next.workspace : "cop";
    pilotLayout = isPilotLayout(next.pilotLayout) ? next.pilotLayout : "map";
    lightsOut = Boolean(next.lightsOut);
    selectedEntityId = next.selectedEntityId;
    tetheredEntityId = next.tetheredEntityId;
    cockpitLock = next.tetheredEntityId !== null ? next.cockpitLock : false;
    chaseLock =
      next.tetheredEntityId !== null && !cockpitLock ? next.chaseLock : false;
    pitchDeg = normalizePitchDeg(next.pitchDeg);
    cameraPose = normalizeCameraPose(next.cameraPose);
    domainFilter = [...next.domainFilter];
    visibleLayers = [...next.visibleLayers];
    activeMapLayers =
      next.activeMapLayers !== null && next.activeMapLayers !== undefined
        ? canonicalizeMapLayers(next.activeMapLayers)
        : null;
    declutterDensity =
      typeof next.declutterDensity === "number" &&
      Number.isFinite(next.declutterDensity)
        ? clampDeclutterDensity(next.declutterDensity)
        : isDeclutterLevel(next.declutter)
          ? declutterDensityFromPreset(next.declutter)
          : DECLUTTER_DENSITY_DEFAULT;
    opticsPreset = isOpticsPreset(next.opticsPreset)
      ? next.opticsPreset
      : "normal";
    flirRamp = isFlirRamp(next.flirRamp) ? next.flirRamp : "white-hot";
    opticsContrast = clampOpticsContrast(next.opticsContrast);
    opticsGain = clampOpticsGain(next.opticsGain);
  }

  function snapshot(): ViewportSnapshot {
    return {
      workspace,
      pilotLayout,
      lightsOut,
      selectedEntityId,
      tetheredEntityId,
      chaseLock,
      cockpitLock,
      pitchDeg,
      cameraPose: cameraPose ? { ...cameraPose } : null,
      domainFilter: [...domainFilter],
      visibleLayers: [...visibleLayers],
      activeMapLayers: activeMapLayers ? [...activeMapLayers] : null,
      declutter,
      declutterDensity,
      opticsPreset,
      flirRamp,
      opticsContrast,
      opticsGain,
    };
  }

  return {
    get workspace() {
      return workspace;
    },
    get pilotLayout() {
      return pilotLayout;
    },
    get lightsOut() {
      return lightsOut;
    },
    get characterShortcutsEnabled() {
      return characterShortcutsEnabled;
    },
    get uiTheme() {
      return uiTheme;
    },
    get uiThemeOverride() {
      return uiThemeOverride;
    },
    get prefersReducedMotion() {
      return prefersReducedMotion;
    },
    get selectedEntityId() {
      return selectedEntityId;
    },
    get tetheredEntityId() {
      return tetheredEntityId;
    },
    get chaseLock() {
      return chaseLock;
    },
    get cockpitLock() {
      return cockpitLock;
    },
    get pitchDeg() {
      return pitchDeg;
    },
    get cameraPose() {
      return cameraPose;
    },
    get hasExplicitCamera() {
      return hasExplicitCamera;
    },
    get domainFilter() {
      return domainFilter;
    },
    get visibleLayers() {
      return visibleLayers;
    },
    get activeMapLayers() {
      return activeMapLayers;
    },
    get declutter() {
      return declutter;
    },
    get declutterDensity() {
      return declutterDensity;
    },
    get opticsPreset() {
      return opticsPreset;
    },
    get flirRamp() {
      return flirRamp;
    },
    get opticsContrast() {
      return opticsContrast;
    },
    get opticsGain() {
      return opticsGain;
    },
    get hashRevision() {
      return hashRevision;
    },
    get selectedEntity() {
      return selectedEntity;
    },
    get selectedCommandableVehicle() {
      return selectedCommandableVehicle;
    },

    setWorkspace(mode: WorkspaceMode) {
      if (isWorkspaceMode(mode)) {
        workspace = mode;
      }
    },

    setPilotLayout(layout: PilotLayout) {
      if (isPilotLayout(layout)) {
        pilotLayout = layout;
      }
    },

    togglePilotLayout() {
      pilotLayout = pilotLayout === "map" ? "split" : "map";
    },

    setLightsOut(enabled?: boolean) {
      lightsOut = enabled !== undefined ? Boolean(enabled) : !lightsOut;
    },

    setCharacterShortcutsEnabled(enabled?: boolean) {
      const next =
        enabled !== undefined ? Boolean(enabled) : !characterShortcutsEnabled;
      characterShortcutsEnabled = next;
      writeStoredCharacterShortcutsEnabled(options.storage, next);
    },

    setUiTheme(theme: UiTheme | null) {
      if (theme === null) {
        uiThemeOverride = null;
        return;
      }
      if (isUiTheme(theme)) {
        uiThemeOverride = theme;
      }
    },

    toggleUiTheme() {
      uiThemeOverride = uiTheme === "daylight" ? "dark" : "daylight";
    },

    setSystemPrefersHighContrast(prefersMore: boolean) {
      systemPrefersHighContrast = Boolean(prefersMore);
    },

    setPrefersReducedMotion(reduced: boolean) {
      prefersReducedMotion = Boolean(reduced);
    },

    selectEntity(entityId: string | null) {
      selectedEntityId = sanitizeEntityIdInput(entityId);
    },

    tetherEntity(entityId: string | null) {
      const sanitized = sanitizeEntityIdInput(entityId);
      tetheredEntityId = sanitized;
      if (sanitized !== null) {
        hasExplicitCamera = true;
      } else {
        chaseLock = false;
        cockpitLock = false;
      }
    },

    setChaseLock(enabled: boolean) {
      if (!enabled) {
        chaseLock = false;
        return;
      }
      if (tetheredEntityId !== null) {
        hasExplicitCamera = true;
        cockpitLock = false;
        chaseLock = true;
        return;
      }
      if (selectedEntityId !== null) {
        tetheredEntityId = selectedEntityId;
        hasExplicitCamera = true;
        cockpitLock = false;
        chaseLock = true;
        return;
      }
      chaseLock = false;
    },

    setCockpitLock(enabled: boolean) {
      if (!enabled) {
        cockpitLock = false;
        return;
      }
      if (tetheredEntityId !== null) {
        hasExplicitCamera = true;
        chaseLock = false;
        cockpitLock = true;
        return;
      }
      if (selectedEntityId !== null) {
        tetheredEntityId = selectedEntityId;
        hasExplicitCamera = true;
        chaseLock = false;
        cockpitLock = true;
        return;
      }
      cockpitLock = false;
    },

    setPitchDeg(nextPitchDeg: number) {
      pitchDeg = normalizePitchDeg(nextPitchDeg);
    },

    toggleObliquePitch() {
      if (cockpitLock) {
        cockpitLock = false;
        pitchDeg = OBLIQUE_CAMERA_PITCH_DEG;
        return;
      }
      pitchDeg =
        pitchDeg === OBLIQUE_CAMERA_PITCH_DEG ? 0 : OBLIQUE_CAMERA_PITCH_DEG;
    },

    resetNorthUp() {
      chaseLock = false;
      cockpitLock = false;
      pitchDeg = 0;
      if (cameraPose !== null) {
        cameraPose = normalizeCameraPose({
          ...cameraPose,
          bearingDeg: 0,
        });
      }
    },

    setCameraPose(pose: Partial<ViewportCameraPose> | null) {
      cameraPose = normalizeCameraPose(pose);
      if (pose === null) {
        hasExplicitCamera = tetheredEntityId !== null;
      } else if (isValidCameraPoseInput(pose)) {
        hasExplicitCamera = true;
      }
    },

    setDomainFilter(domains: Iterable<UxsDomainKind>) {
      domainFilter = canonicalizeDomains(domains);
    },

    toggleLayer(layer: CopLayer, enabled?: boolean) {
      if (!isCopLayer(layer)) {
        return;
      }
      const currentlyEnabled = visibleLayers.includes(layer);
      const shouldEnable =
        enabled !== undefined ? Boolean(enabled) : !currentlyEnabled;
      const next = shouldEnable
        ? [...visibleLayers, layer]
        : visibleLayers.filter((item) => item !== layer);
      visibleLayers = canonicalizeLayers(next);
    },

    setActiveMapLayers(layerIds: Iterable<string> | null) {
      if (layerIds === null) {
        activeMapLayers = null;
        return;
      }
      activeMapLayers = canonicalizeMapLayers(layerIds);
    },

    toggleMapLayer(
      layerId: string,
      allKnownLayerIds: readonly string[],
      enabled?: boolean,
    ) {
      const cleanId = sanitizeMapLayerToken(layerId);
      if (cleanId === null) {
        return;
      }
      const canonicalAll = canonicalizeMapLayers(allKnownLayerIds);
      const rawCurrent =
        activeMapLayers !== null
          ? canonicalizeMapLayers(activeMapLayers)
          : canonicalAll;
      const currentSet =
        canonicalAll.length > 0
          ? rawCurrent.filter((item) => canonicalAll.includes(item))
          : rawCurrent;
      if (!canonicalAll.includes(cleanId) && canonicalAll.length > 0) {
        return;
      }
      const currentlyEnabled = currentSet.includes(cleanId);
      const shouldEnable =
        enabled !== undefined ? Boolean(enabled) : !currentlyEnabled;
      const next = shouldEnable
        ? canonicalizeMapLayers([...currentSet, cleanId])
        : currentSet.filter((item) => item !== cleanId);
      activeMapLayers =
        canonicalAll.length > 0 && sameOrderedList(next, canonicalAll)
          ? null
          : next;
    },

    isDomainVisible(domain: UxsDomainKind) {
      return domainFilter.includes(domain);
    },

    isLayerVisible(layer: CopLayer) {
      return visibleLayers.includes(layer);
    },

    isMapLayerVisible(layerId: string) {
      const cleanId = sanitizeMapLayerToken(layerId);
      if (cleanId === null) {
        return false;
      }
      if (activeMapLayers === null) {
        return true;
      }
      return activeMapLayers.includes(cleanId);
    },

    setDeclutter(level: DeclutterLevel) {
      if (isDeclutterLevel(level)) {
        declutterDensity = declutterDensityFromPreset(level);
      }
    },

    setDeclutterDensity(densityPct: number) {
      declutterDensity = clampDeclutterDensity(densityPct);
    },

    cycleDeclutter() {
      declutterDensity = nextDeclutterDensity(declutterDensity);
    },

    setOpticsPreset(preset: OpticsPreset) {
      if (isOpticsPreset(preset)) {
        opticsPreset = preset;
      }
    },

    cycleOpticsPreset() {
      opticsPreset = nextOpticsPreset(opticsPreset);
    },

    setFlirRamp(ramp: FlirRamp) {
      if (isFlirRamp(ramp)) {
        flirRamp = ramp;
      }
    },

    setOpticsContrast(contrast: number) {
      opticsContrast = clampOpticsContrast(contrast);
    },

    setOpticsGain(gain: number) {
      opticsGain = clampOpticsGain(gain);
    },

    snapshot,

    toUrlHash() {
      return serializeViewportHash(snapshot());
    },

    applyUrlHash(hash: string) {
      applySnapshot(parseViewportHash(hash));
      hasExplicitCamera = hasExplicitCameraInHash(hash);
      hashRevision += 1;
    },

    reset() {
      applySnapshot(defaultViewportSnapshot());
      uiThemeOverride = null;
      hasExplicitCamera = false;
      hashRevision += 1;
    },
  };
}
