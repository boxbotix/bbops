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
import type {
  CopEntityState,
  SkgStore,
  VehicleEntityState,
} from "./skg.svelte";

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
] as const;
export type CopLayer = (typeof COP_LAYERS)[number];

export const DECLUTTER_LEVELS = ["none", "minimal", "tactical"] as const;
export type DeclutterLevel = (typeof DECLUTTER_LEVELS)[number];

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
}

export interface ViewportStore {
  readonly workspace: WorkspaceMode;
  readonly pilotLayout: PilotLayout;
  readonly lightsOut: boolean;
  readonly characterShortcutsEnabled: boolean;
  readonly selectedEntityId: string | null;
  readonly tetheredEntityId: string | null;
  readonly chaseLock: boolean;
  readonly cockpitLock: boolean;
  readonly pitchDeg: number;
  readonly cameraPose: ViewportCameraPose | null;
  readonly domainFilter: readonly UxsDomainKind[];
  readonly visibleLayers: readonly CopLayer[];
  readonly activeMapLayers: readonly string[] | null;
  readonly declutter: DeclutterLevel;
  readonly hashRevision: number;
  readonly northUpRevision: number;
  readonly selectedEntity: CopEntityState | null;
  readonly selectedCommandableVehicle: VehicleEntityState | null;
  setWorkspace(mode: WorkspaceMode): void;
  setPilotLayout(layout: PilotLayout): void;
  togglePilotLayout(): void;
  setLightsOut(enabled?: boolean): void;
  setCharacterShortcutsEnabled(enabled?: boolean): void;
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

function normalizeCameraPose(
  pose: Partial<ViewportCameraPose> | null | undefined,
): ViewportCameraPose | null {
  if (!pose) {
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
    if (!isValidLatLon(pose.latDeg, pose.lonDeg)) {
      return null;
    }
    latDeg = roundDecimals(pose.latDeg, 6);
    lonDeg = roundDecimals(pose.lonDeg, 6);
  }
  const rawNorth = pose.northM ?? 0;
  const rawEast = pose.eastM ?? 0;
  if (!isFiniteNumber(rawNorth) || !isFiniteNumber(rawEast)) {
    return null;
  }
  const northM = roundDecimals(
    Math.max(-MAX_NED_COORD_ABS_M, Math.min(MAX_NED_COORD_ABS_M, rawNorth)),
    2,
  );
  const eastM = roundDecimals(
    Math.max(-MAX_NED_COORD_ABS_M, Math.min(MAX_NED_COORD_ABS_M, rawEast)),
    2,
  );
  const rawZoom = pose.zoomPxPerM ?? DEFAULT_ZOOM_PX_PER_M;
  if (!isFiniteNumber(rawZoom) || rawZoom <= 0) {
    return null;
  }
  const zoomPxPerM = roundDecimals(
    Math.max(MIN_ZOOM_PX_PER_M, Math.min(MAX_ZOOM_PX_PER_M, rawZoom)),
    3,
  );
  const rawBearing = pose.bearingDeg ?? 0;
  if (!isFiniteNumber(rawBearing)) {
    return null;
  }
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

  if (isDeclutterLevel(state.declutter) && state.declutter !== "none") {
    params.set("declutter", state.declutter);
  }

  const encoded = params.toString();
  return encoded.length > 0 ? `#${encoded}` : "";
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
  const declutter: DeclutterLevel = isDeclutterLevel(rawDeclutter)
    ? rawDeclutter
    : "none";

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
  };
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
  let selectedEntityId = $state<string | null>(initial.selectedEntityId);
  let tetheredEntityId = $state<string | null>(initial.tetheredEntityId);
  let chaseLock = $state(initial.chaseLock);
  let cockpitLock = $state(initial.cockpitLock);
  let pitchDeg = $state<number>(initial.pitchDeg);
  let cameraPose = $state.raw<ViewportCameraPose | null>(initial.cameraPose);
  let domainFilter = $state.raw<readonly UxsDomainKind[]>(initial.domainFilter);
  let visibleLayers = $state.raw<readonly CopLayer[]>(initial.visibleLayers);
  let activeMapLayers = $state.raw<readonly string[] | null>(
    initial.activeMapLayers,
  );
  let declutter = $state<DeclutterLevel>(initial.declutter);
  let hashRevision = $state<number>(options.initialHash !== undefined ? 1 : 0);
  let northUpRevision = $state<number>(0);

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
    declutter = next.declutter;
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
    get hashRevision() {
      return hashRevision;
    },
    get northUpRevision() {
      return northUpRevision;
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

    selectEntity(entityId: string | null) {
      selectedEntityId = sanitizeEntityIdInput(entityId);
    },

    tetherEntity(entityId: string | null) {
      const sanitized = sanitizeEntityIdInput(entityId);
      tetheredEntityId = sanitized;
      if (sanitized === null) {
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
        cockpitLock = false;
        chaseLock = true;
        return;
      }
      if (selectedEntityId !== null) {
        tetheredEntityId = selectedEntityId;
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
        chaseLock = false;
        cockpitLock = true;
        return;
      }
      if (selectedEntityId !== null) {
        tetheredEntityId = selectedEntityId;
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
      northUpRevision += 1;
    },

    setCameraPose(pose: Partial<ViewportCameraPose> | null) {
      cameraPose = normalizeCameraPose(pose);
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
        declutter = level;
      }
    },

    snapshot,

    toUrlHash() {
      return serializeViewportHash(snapshot());
    },

    applyUrlHash(hash: string) {
      applySnapshot(parseViewportHash(hash));
      hashRevision += 1;
    },

    reset() {
      applySnapshot(defaultViewportSnapshot());
      hashRevision += 1;
    },
  };
}
