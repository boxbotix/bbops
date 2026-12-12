// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import type { StyleSpecification } from "maplibre-gl";
import { Protocol } from "pmtiles";
import { isFiniteNumber, isValidLatLon } from "../uxs";
import type {
  ScreenProjection,
  UnprojectedWorldPoint,
  ViewportAdapter,
  ViewportCameraState,
  ViewportSize,
  WorldPoint,
} from "./adapter";
import {
  DEFAULT_ZOOM_PX_PER_M,
  NedGridAdapter,
  type NedGridAdapterOptions,
  WGS84_SEMI_MAJOR_M,
  clampCameraPitchDeg,
  llaToLocalNed,
  localNedToLla,
  wrapAngleSignedRad,
} from "./ned-grid";
import {
  type HostTilesManifest,
  buildOfflineStyleFromManifest,
} from "./ogc-sources";

const DEG_TO_RAD = Math.PI / 180;
const RAD_TO_DEG = 180 / Math.PI;
const EARTH_CIRCUMFERENCE_M = 2 * Math.PI * WGS84_SEMI_MAJOR_M;
const MAPLIBRE_WORLD_SIZE_Z0_PX = 512;
const MIN_MAPLIBRE_ZOOM = 0;
const MAX_MAPLIBRE_ZOOM = 22;

export interface MapLibrePointLike {
  readonly x: number;
  readonly y: number;
}

export interface MapLibreLngLatLike {
  readonly lng: number;
  readonly lat: number;
}

export interface MapLibreMapLike {
  project(lnglat: [number, number]): MapLibrePointLike;
  unproject(point: [number, number]): MapLibreLngLatLike;
  jumpTo(options: {
    center?: [number, number];
    zoom?: number;
    bearing?: number;
    pitch?: number;
  }): unknown;
  resize(): unknown;
  setStyle(style: StyleSpecification, options?: { diff?: boolean }): unknown;
  queryTerrainElevation?(lngLat: [number, number]): number | null;
  getTerrain?(): unknown;
  remove(): void;
}

let pmtilesProtocolSingleton: Protocol | null = null;
let pmtilesProtocolRegistered = false;

/**
 * Probes whether WebGL2 context creation is supported in the current browser environment.
 * Always returns false in jsdom or server-side rendering so NedGridAdapter runs cleanly.
 */
export function probeWebGL2Support(): boolean {
  if (
    typeof document === "undefined" ||
    typeof WebGL2RenderingContext === "undefined" ||
    (typeof navigator !== "undefined" && /jsdom/i.test(navigator.userAgent))
  ) {
    return false;
  }
  try {
    const probe = document.createElement("canvas");
    const gl = probe.getContext("webgl2");
    return gl !== null;
  } catch {
    return false;
  }
}

/**
 * Converts a local tactical zoom scale (`px / m`) at `latDeg` into MapLibre's
 * 512-px-base Web Mercator zoom level (`0..22`).
 */
export function zoomLevelFromPxPerM(
  zoomPxPerM: number,
  latDeg: number,
): number {
  const safePxPerM =
    isFiniteNumber(zoomPxPerM) && zoomPxPerM > 0
      ? zoomPxPerM
      : DEFAULT_ZOOM_PX_PER_M;
  const safeLat = isFiniteNumber(latDeg)
    ? Math.max(-85, Math.min(85, latDeg))
    : 0;
  const cosLat = Math.max(Math.cos(safeLat * DEG_TO_RAD), 1e-6);
  const rawZoom = Math.log2(
    (safePxPerM * EARTH_CIRCUMFERENCE_M * cosLat) / MAPLIBRE_WORLD_SIZE_Z0_PX,
  );
  return Math.max(MIN_MAPLIBRE_ZOOM, Math.min(MAX_MAPLIBRE_ZOOM, rawZoom));
}

/**
 * Inverse of zoomLevelFromPxPerM: converts MapLibre zoom (`0..22`) at `latDeg`
 * into local tactical scale (`px / m`).
 */
export function pxPerMFromZoomLevel(zoomLevel: number, latDeg: number): number {
  const safeZoom = isFiniteNumber(zoomLevel)
    ? Math.max(MIN_MAPLIBRE_ZOOM, Math.min(MAX_MAPLIBRE_ZOOM, zoomLevel))
    : 15;
  const safeLat = isFiniteNumber(latDeg)
    ? Math.max(-85, Math.min(85, latDeg))
    : 0;
  const cosLat = Math.max(Math.cos(safeLat * DEG_TO_RAD), 1e-6);
  return (
    (MAPLIBRE_WORLD_SIZE_Z0_PX * Math.pow(2, safeZoom)) /
    (EARTH_CIRCUMFERENCE_M * cosLat)
  );
}

export interface MapLibreAdapterOptions extends NedGridAdapterOptions {
  map?: MapLibreMapLike | null;
}

/**
 * MapLibre GL JS + PMTiles ViewportAdapter mounting inside `.viewport-surface`
 * strictly beneath `.safety-hud-canvas` with zero optics hooks on ViewportAdapter.
 * Delegates smoothly to NedGridAdapter kinematics whenever detached or before a
 * verified geographic `(NED, LLA)` origin is anchored.
 */
export class MapLibreAdapter implements ViewportAdapter {
  private readonly fallback: NedGridAdapter;
  private map: MapLibreMapLike | null;
  private hasDemTerrain = false;
  private availableLayerIds: readonly string[] = [];
  private activeManifest: HostTilesManifest | null = null;
  private activeLayerFilter: ReadonlySet<string> | null = null;

  constructor(options: MapLibreAdapterOptions = {}) {
    this.fallback = new NedGridAdapter(options);
    this.map = options.map ?? null;
    if (this.map) {
      this.syncMapCamera();
    }
  }

  isWebGLMounted(): boolean {
    return this.map !== null;
  }

  hasTerrainDemLoaded(): boolean {
    return this.hasDemTerrain && this.map !== null;
  }

  getAvailableLayerIds(): readonly string[] {
    return this.availableLayerIds;
  }

  attachMap(map: MapLibreMapLike | null): void {
    this.map = map;
    if (this.map) {
      this.syncMapCamera();
    }
  }

  applyManifest(
    manifest: HostTilesManifest,
    activeLayers?: ReadonlySet<string> | null,
    baseOrigin?: string,
  ): StyleSpecification {
    this.activeManifest = manifest;
    this.activeLayerFilter = activeLayers ?? null;
    const built = buildOfflineStyleFromManifest(manifest, {
      baseOrigin,
      activeMapLayers: this.activeLayerFilter,
    });
    this.hasDemTerrain = built.terrainSourceId !== null;
    this.availableLayerIds = built.availableLayerIds;
    if (this.map) {
      this.map.setStyle(built.style, { diff: false });
      this.syncMapCamera();
    }
    return built.style;
  }

  setActiveLayers(
    activeLayers: ReadonlySet<string> | null,
    baseOrigin?: string,
  ): void {
    this.activeLayerFilter = activeLayers;
    if (this.activeManifest) {
      this.applyManifest(this.activeManifest, activeLayers, baseOrigin);
    }
  }

  /**
   * Queries DEM terrain elevation (meters MSL) at `point` strictly when a
   * Raster-DEM terrain source is active on the mounted MapLibre instance.
   * Returns `null` when no DEM is loaded or elevation tiles are unavailable.
   */
  queryTerrainElevationM(point: WorldPoint): number | null {
    if (!this.map || !this.hasDemTerrain || !this.map.queryTerrainElevation) {
      return null;
    }
    const resolved = this.resolvePointLlaAndNed(point);
    if (!resolved) {
      return null;
    }
    const elev = this.map.queryTerrainElevation([
      resolved.lla[1],
      resolved.lla[0],
    ]);
    return elev !== null && isFiniteNumber(elev) ? elev : null;
  }

  private resolvePointLlaAndNed(point: WorldPoint): {
    readonly ned: [number, number, number];
    readonly lla: [number, number, number];
  } | null {
    const cam = this.fallback.getCamera();
    if (!cam.originLla) {
      return null;
    }
    if (
      point.ned &&
      isFiniteNumber(point.ned[0]) &&
      isFiniteNumber(point.ned[1]) &&
      isFiniteNumber(point.ned[2])
    ) {
      const lla = localNedToLla(point.ned, cam.originLla);
      if (!lla) {
        return null;
      }
      return {
        ned: [point.ned[0], point.ned[1], point.ned[2]],
        lla,
      };
    }
    if (point.lla && isValidLatLon(point.lla[0], point.lla[1])) {
      const ned = llaToLocalNed(point.lla, cam.originLla);
      if (!ned) {
        return null;
      }
      const resolvedAlt =
        point.lla[2] !== null && isFiniteNumber(point.lla[2])
          ? point.lla[2]
          : cam.originLla[2];
      return {
        ned,
        lla: [point.lla[0], point.lla[1], resolvedAlt],
      };
    }
    return null;
  }

  private syncMapCamera(): void {
    if (!this.map) {
      return;
    }
    const cam = this.fallback.getCamera();
    const pitch = clampCameraPitchDeg(cam.pitchDeg ?? 0);
    const bearingDeg = cam.bearingRad * RAD_TO_DEG;

    if (!cam.originLla) {
      this.map.jumpTo({
        center: [0, 15],
        zoom: 1.5,
        bearing: bearingDeg,
        pitch,
      });
      return;
    }

    const centerLla = localNedToLla(
      [cam.centerNed[0], cam.centerNed[1], 0],
      cam.originLla,
    );
    if (!centerLla) {
      return;
    }
    const zoom = zoomLevelFromPxPerM(cam.zoomPxPerM, centerLla[0]);
    this.map.jumpTo({
      center: [centerLla[1], centerLla[0]],
      zoom,
      bearing: bearingDeg,
      pitch,
    });
  }

  project(point: WorldPoint): ScreenProjection {
    const cam = this.fallback.getCamera();
    if (!this.map || !cam.originLla) {
      return this.fallback.project(point);
    }
    const resolved = this.resolvePointLlaAndNed(point);
    if (!resolved) {
      return { x: 0, y: 0, visible: false, rangeM: Number.NaN };
    }

    const dNorth = resolved.ned[0] - cam.centerNed[0];
    const dEast = resolved.ned[1] - cam.centerNed[1];
    const rangeM = Math.hypot(dNorth, dEast);

    const surfacePx = this.map.project([resolved.lla[1], resolved.lla[0]]);
    const pitchDeg = clampCameraPitchDeg(cam.pitchDeg ?? 0);
    let y = surfacePx.y;
    if (!point.clampToGround && pitchDeg > 0) {
      const terrainM = this.queryTerrainElevationM(point);
      const clearanceM =
        terrainM !== null ? resolved.lla[2] - terrainM : -resolved.ned[2];
      y -= clearanceM * cam.zoomPxPerM * Math.sin(pitchDeg * DEG_TO_RAD);
    }

    const { widthPx, heightPx } = this.fallback.getViewportSize();
    const marginPx = 64;
    const visible =
      isFiniteNumber(surfacePx.x) &&
      isFiniteNumber(y) &&
      surfacePx.x >= -marginPx &&
      surfacePx.x <= widthPx + marginPx &&
      y >= -marginPx &&
      y <= heightPx + marginPx;

    return {
      x: surfacePx.x,
      y,
      visible,
      rangeM,
    };
  }

  unproject(xPx: number, yPx: number): UnprojectedWorldPoint {
    const cam = this.fallback.getCamera();
    if (!this.map || !cam.originLla) {
      return this.fallback.unproject(xPx, yPx);
    }
    const { widthPx, heightPx } = this.fallback.getViewportSize();
    const safeX = isFiniteNumber(xPx) ? xPx : widthPx * 0.5;
    const safeY = isFiniteNumber(yPx) ? yPx : heightPx * 0.5;
    const lngLat = this.map.unproject([safeX, safeY]);
    if (!isValidLatLon(lngLat.lat, lngLat.lng)) {
      return this.fallback.unproject(safeX, safeY);
    }
    const lla: [number, number, number] = [
      lngLat.lat,
      lngLat.lng,
      cam.originLla[2],
    ];
    const ned = llaToLocalNed(lla, cam.originLla) ?? [0, 0, 0];
    return { ned: [ned[0], ned[1], 0], lla };
  }

  screenCourseRad(worldHeadingRad: number, anchor?: WorldPoint): number {
    if (!isFiniteNumber(worldHeadingRad)) {
      return 0;
    }
    const cam = this.fallback.getCamera();
    if (!this.map || !cam.originLla) {
      return this.fallback.screenCourseRad(worldHeadingRad, anchor);
    }

    const anchorResolved = anchor
      ? this.resolvePointLlaAndNed(anchor)
      : this.resolvePointLlaAndNed({
          ned: [cam.centerNed[0], cam.centerNed[1], 0],
        });
    if (!anchorResolved) {
      return this.fallback.screenCourseRad(worldHeadingRad, anchor);
    }

    const stepM = 10;
    const aheadNed: [number, number, number] = [
      anchorResolved.ned[0] + Math.cos(worldHeadingRad) * stepM,
      anchorResolved.ned[1] + Math.sin(worldHeadingRad) * stepM,
      anchorResolved.ned[2],
    ];
    const aheadLla = localNedToLla(aheadNed, cam.originLla);
    if (!aheadLla) {
      return this.fallback.screenCourseRad(worldHeadingRad, anchor);
    }

    const p0 = this.map.project([anchorResolved.lla[1], anchorResolved.lla[0]]);
    const p1 = this.map.project([aheadLla[1], aheadLla[0]]);
    const dx = p1.x - p0.x;
    const dy = p0.y - p1.y;
    if (Math.hypot(dx, dy) < 1e-6) {
      return this.fallback.screenCourseRad(worldHeadingRad, anchor);
    }
    return wrapAngleSignedRad(Math.atan2(dx, dy));
  }

  flyTo(point: WorldPoint, zoomPxPerM?: number): boolean {
    const ok = this.fallback.flyTo(point, zoomPxPerM);
    if (ok) {
      this.syncMapCamera();
    }
    return ok;
  }

  setCamera(patch: Partial<ViewportCameraState>): void {
    this.fallback.setCamera(patch);
    this.syncMapCamera();
  }

  setViewportSize(widthPx: number, heightPx: number): void {
    this.fallback.setViewportSize(widthPx, heightPx);
    this.map?.resize();
  }

  getCamera(): ViewportCameraState {
    return this.fallback.getCamera();
  }

  getViewportSize(): ViewportSize {
    return this.fallback.getViewportSize();
  }

  dispose(): void {
    if (this.map) {
      const target = this.map;
      this.map = null;
      this.hasDemTerrain = false;
      try {
        target.remove();
      } catch {
        // Ignore WebGL context teardown errors on already-detached DOM containers.
      }
    }
  }
}

export interface MountMapLibreSurfaceOptions {
  readonly container: HTMLElement;
  readonly adapter: MapLibreAdapter;
  readonly manifestUrl?: string;
  readonly activeMapLayers?: ReadonlySet<string> | null;
  readonly fetchImpl?: typeof fetch;
}

/**
 * Dynamically imports `maplibre-gl`, registers the `pmtiles://` byte-range protocol,
 * fetches `/tiles/manifest.json` offline, and mounts the WebGL2 globe surface inside
 * `.viewport-surface` strictly beneath `.safety-hud-canvas`.
 * Falls back cleanly to `NedGridAdapter` whenever WebGL2 is unavailable.
 */
export async function mountMapLibreSurface(
  options: MountMapLibreSurfaceOptions,
): Promise<(() => void) | null> {
  if (!probeWebGL2Support()) {
    return null;
  }
  const fetchFn =
    options.fetchImpl ??
    (typeof fetch === "function" ? fetch.bind(globalThis) : null);
  if (!fetchFn) {
    return null;
  }

  const [maplibregl, workerModule] = await Promise.all([
    import("maplibre-gl"),
    import("maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url"),
  ]);
  if (
    typeof workerModule.default === "string" &&
    workerModule.default.length > 0
  ) {
    maplibregl.setWorkerUrl(workerModule.default);
  }
  if (!pmtilesProtocolRegistered) {
    pmtilesProtocolSingleton = new Protocol();
    maplibregl.addProtocol("pmtiles", pmtilesProtocolSingleton.tile);
    pmtilesProtocolRegistered = true;
  }

  let manifest: HostTilesManifest = { pmtiles: [], ogc_sources: [] };
  try {
    const res = await fetchFn(options.manifestUrl ?? "/tiles/manifest.json");
    if (res.ok) {
      const parsed = (await res.json()) as Partial<HostTilesManifest>;
      manifest = {
        pmtiles: Array.isArray(parsed.pmtiles) ? parsed.pmtiles : [],
        ogc_sources: Array.isArray(parsed.ogc_sources)
          ? parsed.ogc_sources
          : [],
      };
    }
  } catch {
    // Offline fallback with empty manifest still renders dark globe background cleanly.
  }

  const style = options.adapter.applyManifest(
    manifest,
    options.activeMapLayers ?? null,
  );

  const map = new maplibregl.Map({
    container: options.container,
    style,
    interactive: false,
    attributionControl: false,
    fadeDuration: 0,
    maxPitch: 60,
    canvasContextAttributes: {
      antialias: true,
    },
  });

  options.adapter.attachMap(map);
  return () => {
    options.adapter.dispose();
  };
}
