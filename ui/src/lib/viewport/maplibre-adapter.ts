// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import type { StyleSpecification } from "maplibre-gl";
import { PMTiles, Protocol, type RangeResponse, type Source } from "pmtiles";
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
  type PMTilesManifestDescriptor,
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

export type TerrainDemSampleState = "loaded" | "loading" | "none";

export interface TerrainElevationSample {
  readonly elevation: number;
  readonly demState: TerrainDemSampleState;
}

export interface MapLibreLngLatInputLike {
  readonly lng: number;
  readonly lat: number;
  wrap(): MapLibreLngLatInputLike;
}

export interface MapLibreTerrainInternalLike {
  getElevationAndDEMStateForLngLat?(
    lnglat: MapLibreLngLatInputLike,
    tileZoom: number,
  ): TerrainElevationSample;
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
  queryTerrainSample?(lngLat: [number, number]): TerrainElevationSample | null;
  queryTerrainElevation?(lngLat: [number, number]): number | null;
  getTerrain?(): unknown;
  getZoom?(): number;
  getCanvas?(): HTMLCanvasElement;
  readonly terrain?: MapLibreTerrainInternalLike | null;
  readonly _camera?: {
    readonly projectedCamera?: {
      readonly tileZoom?: number;
    };
  };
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
 * Delegates smoothly to NedGridAdapter kinematics whenever detached or whenever no
 * verified geographic `(NED, LLA)` origin is anchored.
 */
function computeLayerFilterSignature(
  activeLayers: ReadonlySet<string> | null,
  baseOrigin?: string,
): string {
  const originPart = baseOrigin ?? "";
  if (activeLayers === null) {
    return `${originPart}|*`;
  }
  const normalized = new Set<string>();
  for (const token of activeLayers) {
    if (typeof token === "string") {
      const lower = token.trim().toLowerCase();
      if (lower.length > 0 && lower !== "none") {
        normalized.add(lower);
      }
    }
  }
  return `${originPart}|${Array.from(normalized).sort().join(",")}`;
}

export class MapLibreAdapter implements ViewportAdapter {
  private readonly fallback: NedGridAdapter;
  private map: MapLibreMapLike | null;
  private hasDemTerrain = false;
  private availableLayerIds: readonly string[] = [];
  private activeManifest: HostTilesManifest | null = null;
  private activeLayerFilter: ReadonlySet<string> | null = null;
  private lastAppliedLayerSig: string | null = null;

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

  getCanvas(): HTMLCanvasElement | null {
    return this.map?.getCanvas?.() ?? null;
  }

  hasGeographicOrigin(): boolean {
    return this.fallback.getCamera().originLla !== null;
  }

  hasTerrainDemLoaded(): boolean {
    return this.hasDemTerrain && this.map !== null;
  }

  getAvailableLayerIds(): readonly string[] {
    return this.availableLayerIds;
  }

  getActiveLayerFilter(): ReadonlySet<string> | null {
    return this.activeLayerFilter;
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
    if (activeLayers !== undefined) {
      this.activeLayerFilter = activeLayers;
    }
    this.lastAppliedLayerSig = computeLayerFilterSignature(
      this.activeLayerFilter,
      baseOrigin,
    );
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
    const nextSig = computeLayerFilterSignature(activeLayers, baseOrigin);
    this.activeLayerFilter = activeLayers;
    if (this.activeManifest && nextSig !== this.lastAppliedLayerSig) {
      this.applyManifest(this.activeManifest, activeLayers, baseOrigin);
    }
  }

  /**
   * Queries DEM terrain elevation (meters MSL) at `point` strictly when a
   * Raster-DEM terrain source is active AND positive DEM tile coverage (`demState === "loaded"`)
   * is confirmed at that `(lng, lat)` location.
   * Never treats MapLibre's unloaded `0` fallback as `0 m` ground elevation, while
   * preserving genuine `0 m` sea-level DEM tiles (`demState === "loaded"`).
   */
  queryTerrainElevationM(point: WorldPoint): number | null {
    if (!this.map || !this.hasDemTerrain) {
      return null;
    }
    const resolved = this.resolvePointLlaAndNed(point);
    if (!resolved) {
      return null;
    }
    const lng = resolved.lla[1];
    const lat = resolved.lla[0];

    if (typeof this.map.queryTerrainSample === "function") {
      const sample = this.map.queryTerrainSample([lng, lat]);
      if (
        sample !== null &&
        sample.demState === "loaded" &&
        isFiniteNumber(sample.elevation)
      ) {
        return sample.elevation;
      }
      return null;
    }

    const terrainObj = this.map.terrain;
    if (
      terrainObj &&
      typeof terrainObj.getElevationAndDEMStateForLngLat === "function"
    ) {
      const camTileZoom = this.map._camera?.projectedCamera?.tileZoom;
      const fallbackZoom =
        typeof this.map.getZoom === "function"
          ? Math.floor(this.map.getZoom())
          : Math.floor(
              zoomLevelFromPxPerM(
                this.fallback.getCamera().zoomPxPerM,
                resolved.lla[0],
              ),
            );
      const tileZoom = isFiniteNumber(camTileZoom) ? camTileZoom : fallbackZoom;
      const wrappedLng = ((((lng + 180) % 360) + 360) % 360) - 180;
      const makeLngLat = (lonVal: number): MapLibreLngLatInputLike => ({
        lng: lonVal,
        lat,
        wrap: () => makeLngLat(wrappedLng),
      });
      const sample = terrainObj.getElevationAndDEMStateForLngLat(
        makeLngLat(lng),
        tileZoom,
      );
      if (
        sample &&
        sample.demState === "loaded" &&
        isFiniteNumber(sample.elevation)
      ) {
        return sample.elevation;
      }
    }

    return null;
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
    if (!cam.originLla) {
      // Never center an unreferenced local-only frame over an arbitrary geographic coordinate.
      return;
    }
    const pitch = clampCameraPitchDeg(cam.pitchDeg ?? 0);
    const bearingDeg = cam.bearingRad * RAD_TO_DEG;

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

export async function hydrateMissingVectorLayers(
  entries: readonly PMTilesManifestDescriptor[],
  fetchImpl?: typeof fetch,
): Promise<readonly PMTilesManifestDescriptor[]> {
  const origin =
    typeof window !== "undefined" && window.location?.origin
      ? window.location.origin
      : "http://127.0.0.1:8080";
  const out: PMTilesManifestDescriptor[] = [];
  for (const pm of entries) {
    if (
      pm.kind !== "vector" ||
      pm.bundled ||
      (Array.isArray(pm.vector_layers) && pm.vector_layers.length > 0)
    ) {
      out.push(pm);
      continue;
    }
    try {
      const httpUrl = /^https?:\/\//i.test(pm.url)
        ? pm.url
        : `${origin}${pm.url.startsWith("/") ? pm.url : `/${pm.url}`}`;
      const sourceOrUrl: string | Source = fetchImpl
        ? {
            getKey: () => httpUrl,
            getBytes: async (
              offset: number,
              length: number,
            ): Promise<RangeResponse> => {
              const resp = await fetchImpl(httpUrl, {
                headers: {
                  Range: `bytes=${offset}-${offset + length - 1}`,
                },
              });
              if (!resp.ok) {
                throw new Error(`PMTiles range status ${resp.status}`);
              }
              return { data: await resp.arrayBuffer() };
            },
          }
        : httpUrl;
      const archive = new PMTiles(sourceOrUrl);
      const meta = (await archive.getMetadata()) as {
        vector_layers?: Array<{ id?: unknown }>;
      } | null;
      const seenIds = new Set<string>();
      const ids: string[] = [];
      if (Array.isArray(meta?.vector_layers)) {
        for (const item of meta.vector_layers) {
          if (
            typeof item?.id === "string" &&
            item.id.length > 0 &&
            !seenIds.has(item.id)
          ) {
            seenIds.add(item.id);
            ids.push(item.id);
          }
        }
      }
      out.push(ids.length > 0 ? { ...pm, vector_layers: ids } : pm);
    } catch {
      out.push(pm);
    }
  }
  return out;
}

/**
 * Dynamically imports `maplibre-gl`, registers the `pmtiles://` byte-range protocol,
 * fetches `/tiles/manifest.json` offline, and mounts the WebGL2 globe surface inside
 * `.viewport-surface` strictly beneath `.safety-hud-canvas`.
 * Preserves any active-layer filter changes that occur while the manifest fetch is in flight,
 * and falls back cleanly to `NedGridAdapter` whenever WebGL2 is unavailable.
 */
export async function mountMapLibreSurface(
  options: MountMapLibreSurfaceOptions,
): Promise<(() => void) | null> {
  if (options.activeMapLayers !== undefined) {
    options.adapter.setActiveLayers(options.activeMapLayers);
  }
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
      const rawPmtiles = Array.isArray(parsed.pmtiles) ? parsed.pmtiles : [];
      const hydratedPmtiles = await hydrateMissingVectorLayers(
        rawPmtiles,
        options.fetchImpl,
      );
      manifest = {
        pmtiles: hydratedPmtiles,
        ogc_sources: Array.isArray(parsed.ogc_sources)
          ? parsed.ogc_sources
          : [],
      };
    }
  } catch {
    // Offline fallback with empty manifest still renders dark globe background cleanly.
  }

  // Pass undefined for activeLayers so any setActiveLayers() call triggered by a
  // hash change while manifest.json was loading is preserved rather than overwritten.
  const style = options.adapter.applyManifest(manifest);

  const map = new maplibregl.Map({
    container: options.container,
    style,
    interactive: false,
    attributionControl: false,
    fadeDuration: 0,
    maxPitch: 60,
    canvasContextAttributes: {
      antialias: true,
      preserveDrawingBuffer: true,
    },
  });

  options.adapter.attachMap(map);
  return () => {
    options.adapter.dispose();
  };
}
