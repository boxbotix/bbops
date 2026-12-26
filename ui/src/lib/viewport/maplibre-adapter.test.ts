// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { PMTiles, type RangeResponse, type Source, zxyToTileId } from "pmtiles";
import { flushSync, mount, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import TacticalCanvas from "../components/TacticalCanvas.svelte";
import { createSkgStore } from "../stores/skg.svelte";
import { createTelemetryStore } from "../stores/telemetry.svelte";
import {
  MockWebSocketRig,
  buildVehicleStoredPayload,
  makeTriple,
} from "../stores/test-helpers";
import { createViewportStore } from "../stores/viewport.svelte";
import {
  MapLibreAdapter,
  type MapLibreMapLike,
  type TerrainDemSampleState,
  hydrateMissingVectorLayers,
  probeWebGL2Support,
  pxPerMFromZoomLevel,
  zoomLevelFromPxPerM,
} from "./maplibre-adapter";
import {
  COCKPIT_CAMERA_PITCH_DEG,
  NedGridAdapter,
  OBLIQUE_CAMERA_PITCH_DEG,
  WGS84_SEMI_MAJOR_M,
  anchorSharedFrameOrigin,
  computeCrabAngleVectors,
  computeTerrainClearance,
  decodeTerrariumRgbElevationM,
  llaToLocalNed,
  localNedToLla,
  shouldClampDomainToGround,
  wrapAngleSignedRad,
} from "./ned-grid";
import {
  type GeoJsonObjectLike,
  type HostTilesManifest,
  UnsupportedOgcCrsError,
  buildOfflineStyleFromManifest,
  buildOgcMapLibreSource,
  crs84ToLla,
  llaToCrs84,
  parseOgcCrs84Footprints,
} from "./ogc-sources";

function createXorShift32(seed: number): () => number {
  let state = seed >>> 0 || 1;
  return () => {
    state ^= state << 13;
    state ^= state >>> 17;
    state ^= state << 5;
    return (state >>> 0) / 0x1_0000_0000;
  };
}

function encodeUvarint(val: number): number[] {
  const out: number[] = [];
  let v = Math.trunc(val);
  while (v >= 0x80) {
    out.push((v & 0x7f) | 0x80);
    v = Math.floor(v / 128);
  }
  out.push(v);
  return out;
}

/**
 * Builds a minimal uncompressed PMTiles v3 binary fixture matching internal/host/pmtiles.go
 * so pmtiles v4.5.0 decodes header, directory, metadata, and tile bytes end-to-end.
 */
function buildTestPMTilesV3Bytes(customMetaJson?: string): Uint8Array {
  const tilePayload = new TextEncoder().encode("mvt-coastline-z0");
  const tileId = zxyToTileId(0, 0, 0);
  const dirBytes = new Uint8Array([
    ...encodeUvarint(1),
    ...encodeUvarint(tileId),
    ...encodeUvarint(1),
    ...encodeUvarint(tilePayload.byteLength),
    ...encodeUvarint(1),
  ]);
  const metaBytes = new TextEncoder().encode(
    customMetaJson ??
      JSON.stringify({
        name: "bbops-offline-coastline",
        vector_layers: [{ id: "land" }, { id: "coastline" }],
      }),
  );

  const rootOff = 127;
  const rootLen = dirBytes.byteLength;
  const metaOff = rootOff + rootLen;
  const metaLen = metaBytes.byteLength;
  const tileOff = metaOff + metaLen;
  const tileLen = tilePayload.byteLength;

  const total = new Uint8Array(tileOff + tileLen);
  total.set(new TextEncoder().encode("PMTiles"), 0);
  const dv = new DataView(total.buffer);
  dv.setUint8(7, 3);
  dv.setBigUint64(8, BigInt(rootOff), true);
  dv.setBigUint64(16, BigInt(rootLen), true);
  dv.setBigUint64(24, BigInt(metaOff), true);
  dv.setBigUint64(32, BigInt(metaLen), true);
  dv.setBigUint64(40, BigInt(tileOff), true);
  dv.setBigUint64(48, 0n, true);
  dv.setBigUint64(56, BigInt(tileOff), true);
  dv.setBigUint64(64, BigInt(tileLen), true);
  dv.setBigUint64(72, 1n, true);
  dv.setBigUint64(80, 1n, true);
  dv.setBigUint64(88, 1n, true);
  dv.setUint8(96, 1); // clustered
  dv.setUint8(97, 1); // Compression.None
  dv.setUint8(98, 1); // Compression.None
  dv.setUint8(99, 1); // TileType.Mvt
  dv.setUint8(100, 0);
  dv.setUint8(101, 2);
  dv.setInt32(102, -1800000000, true);
  dv.setInt32(106, -850511287, true);
  dv.setInt32(110, 1800000000, true);
  dv.setInt32(114, 850511287, true);
  dv.setUint8(118, 1);
  dv.setInt32(119, 0, true);
  dv.setInt32(123, 0, true);

  total.set(dirBytes, rootOff);
  total.set(metaBytes, metaOff);
  total.set(tilePayload, tileOff);
  return total;
}

/**
 * Independent Web Mercator + tilted screen-plane mock implementing MapLibreMapLike
 * from open geodesy equations so MapLibreAdapter projection, unprojection, DEM
 * queries, and pitched tangent-step screenCourseRad are verified without WebGL2 in jsdom.
 */
function createAnalyticalMapLibreMock(options?: {
  widthPx?: number;
  heightPx?: number;
  terrainElevationM?: number | null;
  demState?: TerrainDemSampleState;
}): MapLibreMapLike & {
  center: [number, number];
  zoom: number;
  bearingDeg: number;
  pitchDeg: number;
  removed: boolean;
  styleCount: number;
  jumpToCount: number;
  demElevationM: number | null;
  demState: TerrainDemSampleState;
  terrainEnabled: boolean;
} {
  const widthPx = options?.widthPx ?? 800;
  const heightPx = options?.heightPx ?? 600;
  const degToRad = Math.PI / 180;
  const radToDeg = 180 / Math.PI;

  const lonToMercX = (lonDeg: number): number => (lonDeg + 180) / 360;
  const latToMercY = (latDeg: number): number => {
    const clamped = Math.max(-85.05112878, Math.min(85.05112878, latDeg));
    const phi = clamped * degToRad;
    return (1 - Math.log(Math.tan(phi) + 1 / Math.cos(phi)) / Math.PI) * 0.5;
  };
  const mercXToLon = (mx: number): number => mx * 360 - 180;
  const mercYToLat = (my: number): number =>
    Math.atan(Math.sinh(Math.PI * (1 - 2 * my))) * radToDeg;

  const initialElev = options?.terrainElevationM ?? null;
  const initialDemState: TerrainDemSampleState =
    options?.demState ?? (initialElev !== null ? "loaded" : "none");

  const mock = {
    center: [0, 0] as [number, number],
    zoom: 15,
    bearingDeg: 0,
    pitchDeg: 0,
    removed: false,
    styleCount: 0,
    jumpToCount: 0,
    demElevationM: initialElev,
    demState: initialDemState,
    terrainEnabled: initialElev !== null || options?.demState !== undefined,
    jumpTo(patch: {
      center?: [number, number];
      zoom?: number;
      bearing?: number;
      pitch?: number;
    }) {
      mock.jumpToCount += 1;
      if (patch.center) mock.center = [patch.center[0], patch.center[1]];
      if (patch.zoom !== undefined) mock.zoom = patch.zoom;
      if (patch.bearing !== undefined) mock.bearingDeg = patch.bearing;
      if (patch.pitch !== undefined) mock.pitchDeg = patch.pitch;
    },
    project([lon, lat]: [number, number]) {
      const worldPx = 512 * Math.pow(2, mock.zoom);
      let dMercX = lonToMercX(lon) - lonToMercX(mock.center[0]);
      dMercX -= Math.round(dMercX);
      const dxWorld = dMercX * worldPx;
      const dyWorld = (latToMercY(lat) - latToMercY(mock.center[1])) * worldPx;
      const bRad = mock.bearingDeg * degToRad;
      const cosB = Math.cos(bRad);
      const sinB = Math.sin(bRad);
      // North is -dyWorld, East is +dxWorld
      const northPx = -dyWorld;
      const eastPx = dxWorld;
      const upPx = northPx * cosB + eastPx * sinB;
      const rightPx = -northPx * sinB + eastPx * cosB;
      const pRad = mock.pitchDeg * degToRad;
      const cosP = Math.cos(pRad);
      const sinP = Math.sin(pRad);
      const camDist = 1.5 * heightPx;
      const depth = Math.max(24, camDist + upPx * sinP);
      const persp = camDist / depth;
      return {
        x: widthPx * 0.5 + rightPx * persp,
        y: heightPx * 0.5 - upPx * cosP * persp,
      };
    },
    unproject([x, y]: [number, number]) {
      const worldPx = 512 * Math.pow(2, mock.zoom);
      const pRad = mock.pitchDeg * degToRad;
      const cosP = Math.max(Math.cos(pRad), 0.25);
      const sinP = Math.sin(pRad);
      const camDist = 1.5 * heightPx;
      const dx = x - widthPx * 0.5;
      const dy = heightPx * 0.5 - y;
      const denom = Math.max(24, cosP * camDist - dy * sinP);
      const upPx = (dy * camDist) / denom;
      const depth = Math.max(24, camDist + upPx * sinP);
      const rightPx = dx * (depth / camDist);
      const bRad = mock.bearingDeg * degToRad;
      const cosB = Math.cos(bRad);
      const sinB = Math.sin(bRad);
      const northPx = upPx * cosB - rightPx * sinB;
      const eastPx = upPx * sinB + rightPx * cosB;
      const mx = lonToMercX(mock.center[0]) + eastPx / worldPx;
      const wrappedMx = ((mx % 1) + 1) % 1;
      const my = latToMercY(mock.center[1]) - northPx / worldPx;
      return { lng: mercXToLon(wrappedMx), lat: mercYToLat(my) };
    },
    resize() {},
    setStyle(style: { terrain?: unknown }) {
      mock.styleCount += 1;
      mock.terrainEnabled = Boolean(style?.terrain);
    },
    getZoom() {
      return mock.zoom;
    },
    get terrain() {
      if (!mock.terrainEnabled) {
        return null;
      }
      return {
        getElevationAndDEMStateForLngLat(lnglat: {
          wrap(): { lng: number; lat: number };
        }) {
          // Exercise MapLibre Mercator wraps=true path requiring LngLat.wrap().
          const wrapped = lnglat.wrap();
          if (!Number.isFinite(wrapped.lng) || !Number.isFinite(wrapped.lat)) {
            return { elevation: 0, demState: "none" as const };
          }
          return {
            elevation:
              mock.demState === "loaded" ? (mock.demElevationM ?? 0) : 0,
            demState: mock.demState,
          };
        },
      };
    },
    // Mirrors MapLibre 6.22.0 src/ui/map.ts & src/render/terrain.ts: returns 0 when terrain
    // is enabled even before DEM tiles finish loading ("loading" / "none").
    queryTerrainElevation() {
      if (!mock.terrainEnabled) {
        return null;
      }
      return mock.demState === "loaded" ? (mock.demElevationM ?? 0) : 0;
    },
    remove() {
      mock.removed = true;
    },
  };
  return mock;
}

describe("MapLibreAdapter, PMTiles v3 decoding, OGC edge builders, and pitched terrain geodesy", () => {
  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  it("builds offline globe styles and OGC Tiles/WMTS/WMS/CRS84 GeoJSON descriptors while rejecting WorldCRS84Quad-only WMTS", async () => {
    // 1. Verify pmtiles v4.5.0 decodes our PMTiles v3 binary archive format directly.
    const rawArchive = buildTestPMTilesV3Bytes();
    const memSource: Source = {
      getKey: () => "mem://coastline.pmtiles",
      getBytes: async (
        offset: number,
        length: number,
      ): Promise<RangeResponse> => ({
        data: rawArchive.slice(offset, offset + length).buffer,
      }),
    };
    const pmtilesReader = new PMTiles(memSource);
    const header = await pmtilesReader.getHeader();
    expect(header.specVersion).toBe(3);
    expect(header.minZoom).toBe(0);
    expect(header.maxZoom).toBe(2);
    const z0Tile = await pmtilesReader.getZxy(0, 0, 0);
    expect(z0Tile).toBeDefined();
    expect(new TextDecoder().decode(z0Tile!.data)).toBe("mvt-coastline-z0");

    // 2. Offline manifest style builder emits globe projection, terrarium DEM terrain, and zero remote glyphs/sprites.
    const manifest: HostTilesManifest = {
      pmtiles: [
        {
          id: "coastline",
          name: "Offline Global Coastline",
          url: "/tiles/coastline.pmtiles",
          kind: "vector",
          tile_type: "mvt",
          bundled: true,
          size_bytes: rawArchive.byteLength,
          min_zoom: 0,
          max_zoom: 2,
        },
        {
          id: "hadr-dem",
          name: "HADR Terrarium DEM",
          url: "/tiles/hadr-dem.pmtiles",
          kind: "raster-dem",
          tile_type: "png",
          bundled: false,
          size_bytes: 2048,
          min_zoom: 0,
          max_zoom: 12,
        },
      ],
      ogc_sources: [
        {
          id: "tactical-mvt",
          protocol: "ogc-tiles",
          kind: "vector",
          encoding: "mvt",
          crs: "EPSG:3857",
          tile_matrix_set: "WebMercatorQuad",
          vector_layers: ["roads"],
          tile_url_template: "/tiles/ogc/tactical-mvt/tiles/{z}/{y}/{x}",
        },
        {
          id: "coalition-wmts",
          protocol: "wmts",
          kind: "raster",
          crs: "EPSG:3857",
          tile_matrix_set: "GoogleMapsCompatible",
          layers: "chart",
          urlTemplate: "/tiles/ogc/coalition-wmts",
        },
        {
          id: "noaa-wms",
          protocol: "wms",
          crs: "EPSG:3857",
          layers: "enc_coastal",
          urlTemplate: "/tiles/ogc/noaa-wms",
        },
      ],
    };

    const built = buildOfflineStyleFromManifest(manifest, {
      baseOrigin: "http://127.0.0.1:8080",
    });
    expect(built.style.projection).toEqual({ type: "globe" });
    expect(built.style.glyphs).toBeUndefined();
    expect(built.style.sprite).toBeUndefined();
    expect(built.terrainSourceId).toBe("pmtiles-hadr-dem");
    expect(built.style.terrain).toEqual({
      source: "pmtiles-hadr-dem",
      exaggeration: 1,
    });
    expect(built.availableLayerIds).toEqual([
      "coastline",
      "hadr-dem",
      "tactical-mvt",
      "coalition-wmts",
      "noaa-wms",
    ]);

    const wmsSrc = built.style.sources["ogc-noaa-wms"] as { tiles: string[] };
    expect(wmsSrc.tiles[0]).toContain("CRS=EPSG:3857");
    expect(wmsSrc.tiles[0]).toContain("BBOX={bbox-epsg-3857}");

    // 3. OGC CS API Part 1 / OGC API - Features CRS84 [lon, lat, altEllipsoid] footprints translate without mutating stores.
    const skgStore = createSkgStore();
    const csApiDoc: GeoJsonObjectLike = {
      type: "FeatureCollection",
      crs: {
        type: "name",
        properties: {
          name: "http://www.opengis.net/def/crs/OGC/1.3/CRS84",
        },
      },
      features: [
        {
          type: "Feature",
          id: "sf-eo-frustum-1",
          properties: {
            featureType: "SamplingFeature",
            kind: "viewing-frustum",
          },
          geometry: {
            type: "Polygon",
            coordinates: [
              [
                [-122.42, 37.77, 15.5],
                [-122.41, 37.77, 15.5],
                [-122.415, 37.78, 120.0],
                [-122.42, 37.77, 15.5],
              ],
            ],
          },
        },
        {
          type: "Feature",
          id: "sys-radar-1",
          properties: { featureType: "System" },
          geometry: {
            type: "Point",
            coordinates: [-122.4194, 37.7749, 42.0],
          },
        },
      ],
    };
    const footprints = parseOgcCrs84Footprints(csApiDoc);
    expect(footprints).toHaveLength(2);
    expect(footprints[0]!.kind).toBe("sampling-feature");
    // CRS84 [-122.42, 37.77, 15.5] -> LLA [37.77, -122.42, 15.5]
    expect(footprints[0]!.pointsLla[0]).toEqual([37.77, -122.42, 15.5]);
    expect(footprints[1]!.kind).toBe("system");
    expect(footprints[1]!.pointsLla[0]).toEqual([37.7749, -122.4194, 42.0]);
    expect(llaToCrs84(footprints[1]!.pointsLla[0]!)).toEqual([
      -122.4194, 37.7749, 42.0,
    ]);
    expect(skgStore.entities.size).toBe(0);

    const featSource = buildOgcMapLibreSource({
      id: "eo-viewshed",
      protocol: "ogc-features",
      data: csApiDoc,
    });
    expect(featSource.source.type).toBe("geojson");
    expect(featSource.layers.map((l) => l.id)).toEqual([
      "ogc-eo-viewshed-footprint-fill",
      "ogc-eo-viewshed-footprint-line",
    ]);

    // 4. Reject WorldCRS84Quad / EPSG:4326 WMTS, EPSG:4326 WMS, and non-CRS84 GeoJSON explicitly.
    expect(() =>
      buildOgcMapLibreSource({
        id: "legacy-wmts",
        protocol: "wmts",
        tile_matrix_set: "WorldCRS84Quad",
        urlTemplate: "/tiles/ogc/legacy-wmts",
      }),
    ).toThrowError(UnsupportedOgcCrsError);
    expect(() =>
      buildOgcMapLibreSource({
        id: "legacy-wms",
        protocol: "wms",
        crs: "EPSG:4326",
        layers: "ortho",
        urlTemplate: "/tiles/ogc/legacy-wms",
      }),
    ).toThrowError(UnsupportedOgcCrsError);
    expect(() =>
      parseOgcCrs84Footprints({
        type: "FeatureCollection",
        crs: { properties: { name: "EPSG:3857" } },
        features: [],
      }),
    ).toThrowError(UnsupportedOgcCrsError);
  });

  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("preserves WGS-84 <-> CRS84 <-> NED <-> screen-space parity, terrain clamping, DEM-gated AGL, and pitched screenCourseRad across seeded camera states", () => {
    const rng = createXorShift32(0x4d34_0016);
    const pitches = [0, OBLIQUE_CAMERA_PITCH_DEG, COCKPIT_CAMERA_PITCH_DEG];
    let pitchSixtyHits = 0;
    let assertionsActivated = 0;

    // Terrarium RGB oracle: (128 * 256 + 125 + 128 / 256) - 32768 = 125.5 m MSL.
    expect(decodeTerrariumRgbElevationM(128, 125, 128)).toBeCloseTo(125.5, 6);
    expect(decodeTerrariumRgbElevationM(300, 0, 0)).toBeNull();

    // DEM-gated AGL clearance never fabricates 0 m when DEM is absent.
    expect(
      computeTerrainClearance({
        altMslM: 185.5,
        relAltM: 60,
        terrainElevationM: 125.5,
      }),
    ).toEqual({
      kind: "dem-agl",
      aglM: 60,
      terrainElevationM: 125.5,
      label: "AGL 60.0m",
    });
    expect(
      computeTerrainClearance({
        altMslM: 185.5,
        relAltM: 60,
        terrainElevationM: null,
      }),
    ).toEqual({
      kind: "relative-only",
      aglM: null,
      terrainElevationM: null,
      label: "REL 60.0m · AGL N/A",
    });
    expect(
      computeTerrainClearance({
        altMslM: null,
        relAltM: null,
        terrainElevationM: null,
      }).label,
    ).toBe("AGL N/A");

    expect(shouldClampDomainToGround("rover")).toBe(true);
    expect(shouldClampDomainToGround("surface-boat")).toBe(true);
    expect(shouldClampDomainToGround("quadcopter")).toBe(false);

    for (let i = 0; i < 180; i += 1) {
      const originLat = (rng() - 0.5) * 110;
      const originLon = (rng() - 0.5) * 320;
      const originAlt = 125.5;
      const originLla: [number, number, number] = [
        originLat,
        originLon,
        originAlt,
      ];

      const zoomPxPerM = 0.5 + rng() * 12;
      const zLevel = zoomLevelFromPxPerM(zoomPxPerM, originLat);
      expect(pxPerMFromZoomLevel(zLevel, originLat)).toBeCloseTo(zoomPxPerM, 6);

      const pitchDeg =
        i < pitches.length ? pitches[i]! : Math.floor(rng() * 61);
      if (pitchDeg === COCKPIT_CAMERA_PITCH_DEG) {
        pitchSixtyHits += 1;
      }
      const bearingRad = (rng() * 2 - 1) * Math.PI;
      const centerN = (rng() - 0.5) * 300;
      const centerE = (rng() - 0.5) * 300;

      const mapMock = createAnalyticalMapLibreMock({
        widthPx: 800,
        heightPx: 600,
        terrainElevationM: 125.5,
      });
      const mapAdapter = new MapLibreAdapter({
        widthPx: 800,
        heightPx: 600,
        zoomPxPerM,
        centerNed: [centerN, centerE],
        bearingRad,
        pitchDeg,
        originLla,
        map: mapMock,
      });
      mapAdapter.applyManifest({
        pmtiles: [
          {
            id: "dem",
            name: "dem",
            url: "/tiles/dem.pmtiles",
            kind: "raster-dem",
            tile_type: "png",
            bundled: false,
            size_bytes: 512,
            min_zoom: 0,
            max_zoom: 4,
          },
        ],
        ogc_sources: [],
      });

      const nedAdapter = new NedGridAdapter({
        widthPx: 800,
        heightPx: 600,
        zoomPxPerM,
        centerNed: [centerN, centerE],
        bearingRad,
        pitchDeg,
        originLla,
      });

      // Surface entity (Rover / SurfaceBoat): WGS-84 <-> CRS84 <-> NED <-> screen-space round-trip.
      const ptNed: [number, number, number] = [
        centerN + (rng() - 0.5) * 160,
        centerE + (rng() - 0.5) * 160,
        -40,
      ];
      const ptLla = localNedToLla(ptNed, originLla)!;
      const crs84 = llaToCrs84(ptLla)!;
      const roundLla = crs84ToLla(crs84)!;
      expect(roundLla[0]).toBeCloseTo(ptLla[0], 9);
      expect(roundLla[1]).toBeCloseTo(ptLla[1], 9);
      expect(roundLla[2]).toBeCloseTo(ptLla[2], 9);
      const roundNed = llaToLocalNed(roundLla, originLla)!;
      expect(roundNed[0]).toBeCloseTo(ptNed[0], 6);
      expect(roundNed[1]).toBeCloseTo(ptNed[1], 6);
      expect(roundNed[2]).toBeCloseTo(ptNed[2], 6);

      const clampedA = mapAdapter.project({
        ned: [ptNed[0], ptNed[1], 0],
        clampToGround: true,
      });
      const clampedB = mapAdapter.project({
        ned: ptNed,
        clampToGround: true,
      });
      // Surface-clamped projection stays invariant to vertical NED offset under pitch.
      expect(clampedB.x).toBeCloseTo(clampedA.x, 7);
      expect(clampedB.y).toBeCloseTo(clampedA.y, 7);

      const unprojMap = mapAdapter.unproject(clampedA.x, clampedA.y);
      expect(unprojMap.ned[0]).toBeCloseTo(ptNed[0], 1);
      expect(unprojMap.ned[1]).toBeCloseTo(ptNed[1], 1);

      const unprojNed = nedAdapter.unproject(
        nedAdapter.project({ ned: ptNed, clampToGround: true }).x,
        nedAdapter.project({ ned: ptNed, clampToGround: true }).y,
      );
      expect(unprojNed.ned[0]).toBeCloseTo(ptNed[0], 6);
      expect(unprojNed.ned[1]).toBeCloseTo(ptNed[1], 6);

      // Airborne Quadcopter shifts upward on screen when pitchDeg > 0.
      const airborne = mapAdapter.project({
        ned: ptNed,
        clampToGround: false,
      });
      if (pitchDeg > 0) {
        expect(airborne.y).toBeLessThan(clampedA.y);
      } else {
        expect(airborne.y).toBeCloseTo(clampedA.y, 7);
      }

      // Independent geometric tangent-step oracle for pitched screenCourseRad (including SurfaceBoat crab course).
      const crab = computeCrabAngleVectors(
        (rng() * 2 - 1) * Math.PI,
        3.2,
        -1.9,
      );
      for (const courseRad of [crab.bowRad, crab.courseOverGroundRad]) {
        const stepP0 = nedAdapter.project({
          ned: [ptNed[0], ptNed[1], 0],
          clampToGround: true,
        });
        const stepP1 = nedAdapter.project({
          ned: [
            ptNed[0] + Math.cos(courseRad) * 10,
            ptNed[1] + Math.sin(courseRad) * 10,
            0,
          ],
          clampToGround: true,
        });
        const expectedCourse = wrapAngleSignedRad(
          Math.atan2(stepP1.x - stepP0.x, stepP0.y - stepP1.y),
        );
        expect(nedAdapter.screenCourseRad(courseRad)).toBeCloseTo(
          expectedCourse,
          8,
        );

        const mapP0 = mapAdapter.project({
          ned: [ptNed[0], ptNed[1], 0],
          clampToGround: true,
        });
        const mapP1 = mapAdapter.project({
          ned: [
            ptNed[0] + Math.cos(courseRad) * 10,
            ptNed[1] + Math.sin(courseRad) * 10,
            0,
          ],
          clampToGround: true,
        });
        const expectedMapCourse = wrapAngleSignedRad(
          Math.atan2(mapP1.x - mapP0.x, mapP0.y - mapP1.y),
        );
        expect(
          mapAdapter.screenCourseRad(courseRad, {
            ned: [ptNed[0], ptNed[1], 0],
            clampToGround: true,
          }),
        ).toBeCloseTo(expectedMapCourse, 4);
      }
      assertionsActivated += 1;
    }

    expect(pitchSixtyHits).toBeGreaterThanOrEqual(1);
    expect(assertionsActivated).toBe(180);
    expect(WGS84_SEMI_MAJOR_M).toBe(6_378_137);
  });

  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("mounts TacticalCanvas cleanly on NedGridAdapter fallback in jsdom, exercises Cockpit/35°/North-Up and DEM AGL, and disposes MapLibre on unmount", () => {
    expect(probeWebGL2Support()).toBe(false);

    const nowMs = Date.now();
    const isoNow = new Date(nowMs).toISOString();
    const skgRig = new MockWebSocketRig();
    const skgStore = createSkgStore({
      url: "ws://127.0.0.1:8080/ws/graph",
      createSocket: skgRig.createSocket,
    });
    skgStore.connect();
    skgRig.latest.serverOpen();

    const telemetryStore = createTelemetryStore();
    const viewportStore = createViewportStore({ skgStore });
    const quad = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "geo.location.latitude": 37.7749,
        "geo.location.longitude": -122.4194,
        "geo.location.altitude": 165.0,
        "uxs.kinematics.ned": [10, -5, -45],
        "uxs.kinematics.headingdeg": 90,
      },
      { observedAt: isoNow, updatedAt: isoNow },
    );
    skgStore.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: quad.id,
        revision: 1,
        payload: quad,
      }),
    );
    skgStore.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );

    const mapMock = createAnalyticalMapLibreMock({ terrainElevationM: 120.0 });
    const mapAdapter = new MapLibreAdapter({ map: mapMock });
    mapAdapter.applyManifest({
      pmtiles: [
        {
          id: "local-dem",
          name: "local-dem",
          url: "/tiles/local-dem.pmtiles",
          kind: "raster-dem",
          tile_type: "png",
          bundled: false,
          size_bytes: 1024,
          min_zoom: 0,
          max_zoom: 4,
        },
      ],
      ogc_sources: [],
    });

    const syncedHashes: string[] = [];
    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(TacticalCanvas, {
      target: host,
      props: {
        telemetryStore,
        skgStore,
        viewportStore,
        adapter: mapAdapter,
        now: () => nowMs,
        onSyncHash: (h: string) => syncedHashes.push(h),
      },
    });
    flushSync();

    // Verify surface host sits strictly inside .viewport-surface and separate from .safety-hud-canvas.
    const surfaceEl = host.querySelector('[data-layer="viewport-surface"]')!;
    const mapHostEl = host.querySelector(
      '[data-testid="maplibre-surface-host"]',
    )!;
    const hudCanvasEl = host.querySelector(".safety-hud-canvas")!;
    expect(surfaceEl.contains(mapHostEl)).toBe(true);
    expect(surfaceEl.contains(hudCanvasEl)).toBe(false);

    viewportStore.selectEntity(quad.id);
    flushSync();

    // DEM terrain elevation (120 m) + Quadcopter MSL (165 m) -> AGL 45.0m.
    const clearanceEl = host.querySelector(
      '[data-testid="terrain-clearance-pill"]',
    );
    expect(clearanceEl?.getAttribute("data-clearance-kind")).toBe("dem-agl");
    expect(clearanceEl?.textContent?.trim()).toBe("AGL 45.0m");

    // Cockpit lock auto-tethers selected entity, sets 60° pitch, and aligns bearing to 90° heading.
    const cockpitBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="cockpit-lock-btn"]',
    )!;
    const northUpBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="north-up-btn"]',
    )!;

    cockpitBtn.click();
    flushSync();
    expect(viewportStore.cockpitLock).toBe(true);
    expect(viewportStore.tetheredEntityId).toBe(quad.id);
    expect(mapAdapter.getCamera().pitchDeg).toBe(COCKPIT_CAMERA_PITCH_DEG);
    expect(mapMock.pitchDeg).toBe(COCKPIT_CAMERA_PITCH_DEG);
    expect(syncedHashes.at(-1)).toContain("cockpit=1");

    // 35° Tilt inside Layers & View exits cockpit lock into 35° oblique tilt.
    host
      .querySelector<HTMLButtonElement>('[data-testid="layers-view-toggle"]')!
      .click();
    flushSync();
    const obliqueBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="oblique-pitch-btn"]',
    )!;
    obliqueBtn.click();
    flushSync();
    expect(viewportStore.cockpitLock).toBe(false);
    expect(viewportStore.pitchDeg).toBe(OBLIQUE_CAMERA_PITCH_DEG);
    expect(mapAdapter.getCamera().pitchDeg).toBe(OBLIQUE_CAMERA_PITCH_DEG);
    expect(syncedHashes.at(-1)).toContain("pitch=35");

    // North-Up button resets pitch and bearing to 0°.
    northUpBtn.click();
    flushSync();
    expect(viewportStore.pitchDeg).toBe(0);
    expect(mapAdapter.getCamera().pitchDeg).toBe(0);
    expect(mapAdapter.getCamera().bearingRad).toBe(0);

    // Unmounting TacticalCanvas disposes MapLibre WebGL context cleanly.
    const removeSpy = vi.spyOn(mapMock, "remove");
    unmount(app);
    expect(removeSpy).toHaveBeenCalledTimes(1);
    expect(mapMock.removed).toBe(true);
    host.remove();

    // Shared origin helper works identically on MapLibreAdapter.
    const freshAdapter = new MapLibreAdapter();
    expect(
      anchorSharedFrameOrigin(freshAdapter, [
        {
          ned: [0, 0, -10],
          lla: [37.7749, -122.4194, 20],
          hasLocalPos: true,
          hasVerifiedFrameReference: true,
          stale: false,
          localPosObservedAtMs: 1000,
          globalPosObservedAtMs: 1000,
        },
      ]),
    ).toBe(true);
    expect(freshAdapter.getCamera().originLla).not.toBeNull();
  });

  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("withholds geographic map on unreferenced or revoked local poses, requires positive DEM sample evidence, and preserves tethered wheel-zoom and in-flight layer selections", () => {
    vi.useFakeTimers();
    try {
      let currentNowMs = Date.parse("2026-12-12T15:00:00.000Z");
      vi.setSystemTime(currentNowMs);

      const skgRig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8080/ws/graph",
        createSocket: skgRig.createSocket,
      });
      skgStore.connect();
      skgRig.latest.serverOpen();

      const telemetryStore = createTelemetryStore();
      const viewportStore = createViewportStore({ skgStore });

      // Start with DEM configured but tile data still loading (queryTerrainElevation returns 0 in MapLibre 6.22.0).
      const mapMock = createAnalyticalMapLibreMock({
        terrainElevationM: 120.0,
        demState: "loading",
      });
      const mapAdapter = new MapLibreAdapter({ map: mapMock });
      const manifestWithDem: HostTilesManifest = {
        pmtiles: [
          {
            id: "coastline",
            name: "coastline",
            url: "/tiles/coastline.pmtiles",
            kind: "vector",
            tile_type: "mvt",
            bundled: true,
            size_bytes: 512,
            min_zoom: 0,
            max_zoom: 2,
          },
          {
            id: "local-dem",
            name: "local-dem",
            url: "/tiles/local-dem.pmtiles",
            kind: "raster-dem",
            tile_type: "png",
            bundled: false,
            size_bytes: 1024,
            min_zoom: 0,
            max_zoom: 4,
          },
        ],
        ogc_sources: [],
      };
      mapAdapter.applyManifest(manifestWithDem);
      mapMock.jumpToCount = 0;

      // 1. Initial local-only vehicle (NED without LLA): geographic map MUST stay hidden and never jump to [0, 15].
      const rawLocalQuad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "uxs.kinematics.ned": [0, 0, -45],
          "uxs.kinematics.headingdeg": 45,
        },
        {
          observedAt: new Date(currentNowMs).toISOString(),
          updatedAt: new Date(currentNowMs).toISOString(),
        },
      );
      const localOnlyQuad = {
        ...rawLocalQuad,
        triples: rawLocalQuad.triples.filter(
          (t) => !t.predicate.startsWith("geo.location."),
        ),
      };
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: localOnlyQuad.id,
          revision: 1,
          payload: localOnlyQuad,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const syncedHashes: string[] = [];
      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter: mapAdapter,
          now: () => currentNowMs,
          onSyncHash: (h: string) => syncedHashes.push(h),
        },
      });
      flushSync();

      const viewportEl = host.querySelector(
        '[data-testid="tactical-viewport"]',
      )!;
      const mapHostEl = host.querySelector(
        '[data-testid="maplibre-surface-host"]',
      )!;
      expect(viewportEl.getAttribute("data-origin-anchored")).toBe("false");
      expect(mapHostEl.getAttribute("data-webgl-active")).toBe("true");
      expect(mapHostEl.getAttribute("data-geo-visible")).toBe("false");
      expect(mapMock.jumpToCount).toBe(0);

      // 2. Anchor verified (NED, LLA) origin at 165 m MSL while DEM is "loading" and "none":
      // MapLibre queryTerrainElevation() returns 0, yet clearance MUST remain relative-only (AGL N/A)
      // and MapLibreAdapter.project() MUST use local -ned[2] (45 m) rather than 165 - 0 = 165 m.
      const anchoredQuad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 165.0,
          "uxs.kinematics.ned": [0, 0, -45],
          "uxs.kinematics.headingdeg": 90,
        },
        {
          observedAt: new Date(currentNowMs).toISOString(),
          updatedAt: new Date(currentNowMs).toISOString(),
        },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: anchoredQuad.id,
          revision: 2,
          payload: anchoredQuad,
        }),
      );
      viewportStore.selectEntity(anchoredQuad.id);
      viewportStore.setPitchDeg(35);
      flushSync();

      expect(viewportEl.getAttribute("data-origin-anchored")).toBe("true");
      expect(mapHostEl.getAttribute("data-geo-visible")).toBe("true");
      expect(mapMock.queryTerrainElevation?.([0, 0])).toBe(0);
      expect(
        mapAdapter.queryTerrainElevationM({ ned: [0, 0, -45] }),
      ).toBeNull();
      const clearancePill = host.querySelector(
        '[data-testid="terrain-clearance-pill"]',
      )!;
      expect(clearancePill.getAttribute("data-clearance-kind")).toBe(
        "relative-only",
      );
      expect(clearancePill.textContent?.trim()).toBe("REL 45.0m · AGL N/A");

      const surfaceScreen = mapAdapter.project({
        ned: [0, 0, 0],
        clampToGround: true,
      });
      const airScreenWhileLoading = mapAdapter.project({ ned: [0, 0, -45] });
      const expectedRelOffsetPx =
        45 * mapAdapter.getCamera().zoomPxPerM * Math.sin((35 * Math.PI) / 180);
      expect(surfaceScreen.y - airScreenWhileLoading.y).toBeCloseTo(
        expectedRelOffsetPx,
        5,
      );

      // Missing DEM coverage ("none") also stays unavailable rather than fabricating 0 m.
      mapMock.demState = "none";
      expect(
        mapAdapter.queryTerrainElevationM({ ned: [0, 0, -45] }),
      ).toBeNull();

      // Genuine sea-level 0 m DEM tile ("loaded", elevation 0) produces true AGL 165.0m!
      mapMock.demState = "loaded";
      mapMock.demElevationM = 0;
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: anchoredQuad.id,
          revision: 3,
          payload: anchoredQuad,
        }),
      );
      flushSync();
      expect(mapAdapter.queryTerrainElevationM({ ned: [0, 0, -45] })).toBe(0);
      expect(clearancePill.getAttribute("data-clearance-kind")).toBe("dem-agl");
      expect(clearancePill.textContent?.trim()).toBe("AGL 165.0m");

      // Nonzero 120 m DEM ("loaded") -> AGL 45.0m, and toggling DEM layer off invalidates back to AGL N/A.
      mapMock.demElevationM = 120.0;
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: anchoredQuad.id,
          revision: 4,
          payload: anchoredQuad,
        }),
      );
      flushSync();
      expect(clearancePill.textContent?.trim()).toBe("AGL 45.0m");

      viewportStore.toggleMapLayer(
        "local-dem",
        ["coastline", "local-dem"],
        false,
      );
      flushSync();
      expect(
        mapAdapter.queryTerrainElevationM({ ned: [0, 0, -45] }),
      ).toBeNull();
      expect(clearancePill.getAttribute("data-clearance-kind")).toBe(
        "relative-only",
      );

      // 3. Tethered wheel-zoom persists on settle and round-trips scale on a fresh reload.
      viewportStore.setCockpitLock(true);
      flushSync();
      const hudCanvas =
        host.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      hudCanvas.dispatchEvent(
        new WheelEvent("wheel", {
          deltaY: -120,
          bubbles: true,
          cancelable: true,
        }),
      );
      vi.advanceTimersByTime(220);
      flushSync();

      const zoomedScale = mapAdapter.getCamera().zoomPxPerM;
      expect(zoomedScale).toBeCloseTo(4 * 1.15, 3);
      const tetheredZoomHash = viewportStore.toUrlHash();
      expect(tetheredZoomHash).toContain("cockpit=1");
      expect(tetheredZoomHash).toContain("4.6");

      const reloadedViewport = createViewportStore({
        skgStore,
        initialHash: tetheredZoomHash,
      });
      const reloadedMock = createAnalyticalMapLibreMock();
      const reloadedAdapter = new MapLibreAdapter({ map: reloadedMock });
      const reloadHost = document.createElement("div");
      document.body.appendChild(reloadHost);
      const reloadApp = mount(TacticalCanvas, {
        target: reloadHost,
        props: {
          telemetryStore,
          skgStore,
          viewportStore: reloadedViewport,
          adapter: reloadedAdapter,
          now: () => currentNowMs,
        },
      });
      flushSync();
      expect(reloadedAdapter.getCamera().zoomPxPerM).toBeCloseTo(4.6, 3);
      unmount(reloadApp);
      reloadHost.remove();

      // 4. Loss/revocation of previously verified (NED, LLA) reference on a live vehicle hides geographic backdrop.
      currentNowMs += 500;
      vi.setSystemTime(currentNowMs);
      const revokedLocalOnly = {
        ...buildVehicleStoredPayload(
          1,
          {
            "uxs.domain.kind": "quadcopter",
            "uxs.kinematics.ned": [12, -8, -45],
            "uxs.kinematics.headingdeg": 90,
          },
          {
            observedAt: new Date(currentNowMs).toISOString(),
            updatedAt: new Date(currentNowMs).toISOString(),
          },
        ),
      };
      revokedLocalOnly.triples = revokedLocalOnly.triples.filter(
        (t) => !t.predicate.startsWith("geo.location."),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: revokedLocalOnly.id,
          revision: 5,
          payload: revokedLocalOnly,
        }),
      );
      flushSync();
      expect(mapAdapter.getCamera().originLla).toBeNull();
      expect(viewportEl.getAttribute("data-origin-anchored")).toBe("false");
      expect(mapHostEl.getAttribute("data-geo-visible")).toBe("false");

      unmount(app);
      host.remove();

      // 5. Delayed manifest arrival preserves in-flight activeMapLayers changes rather than overwriting with stale initial snapshot.
      const delayedAdapter = new MapLibreAdapter();
      delayedAdapter.setActiveLayers(new Set(["coastline", "local-dem"]));
      // Simulate hash change updating store & adapter while manifest.json fetch is still pending:
      delayedAdapter.setActiveLayers(new Set(["coastline"]));
      const delayedStyle = delayedAdapter.applyManifest(manifestWithDem);
      expect(Object.keys(delayedStyle.sources)).toEqual(["pmtiles-coastline"]);
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("normalizes mixed-case/underscore/reserved/colliding layer IDs, styles custom vector_layers and strict WMTS/OGC Tiles URLs, and matches installed BSD-2-Clause/3-Clause/ISC package notices", () => {
    const longStem = "harborsector".repeat(6);
    const trickyManifest: HostTilesManifest = {
      pmtiles: [
        {
          id: "NorthSea",
          name: "NorthSea",
          url: "/tiles/NorthSea.pmtiles",
          kind: "vector",
          tile_type: "mvt",
          bundled: false,
          size_bytes: 1024,
          min_zoom: 0,
          max_zoom: 6,
          vector_layers: ["fairways", "buoys"],
        },
        {
          id: "_survey",
          name: "_survey",
          url: "/tiles/_survey.pmtiles",
          kind: "vector",
          tile_type: "mvt",
          bundled: false,
          size_bytes: 1024,
          min_zoom: 0,
          max_zoom: 12,
          vector_layers: ["roads"],
        },
        {
          id: "none",
          name: "none",
          url: "/tiles/none.pmtiles",
          kind: "raster",
          tile_type: "png",
          bundled: false,
          size_bytes: 512,
          min_zoom: 0,
          max_zoom: 4,
        },
        {
          id: "chart",
          name: "chart",
          url: "/tiles/chart.pmtiles",
          kind: "raster",
          tile_type: "png",
          bundled: false,
          size_bytes: 512,
          min_zoom: 0,
          max_zoom: 8,
        },
        {
          id: longStem,
          name: longStem,
          url: `/tiles/${longStem}.pmtiles`,
          kind: "raster",
          tile_type: "png",
          bundled: false,
          size_bytes: 512,
          min_zoom: 0,
          max_zoom: 4,
        },
      ],
      ogc_sources: [
        {
          id: "chart",
          protocol: "wmts",
          kind: "raster",
          crs: "EPSG:3857",
          tile_matrix_set: "GoogleMapsCompatible",
          layers: "enc_harbor",
          format: "image/png",
          proxy_url: "/tiles/ogc/chart",
        },
        {
          id: "basemap",
          protocol: "ogc-tiles",
          kind: "vector",
          encoding: "mvt",
          crs: "EPSG:3857",
          tile_matrix_set: "WebMercatorQuad",
          vector_layers: ["roads"],
          urlTemplate: "/tiles/ogc/basemap",
        },
      ],
    };

    // Hydrate from a shared link containing canonicalized NorthSea, _survey, OGC chart, and an unknown retired ID.
    const viewportStore = createViewportStore({
      initialHash: "#maplayers=NorthSea,survey,chart,retired-unknown-layer",
    });
    const mapMock = createAnalyticalMapLibreMock();
    const mapAdapter = new MapLibreAdapter({ map: mapMock });
    const style = mapAdapter.applyManifest(
      trickyManifest,
      new Set(viewportStore.activeMapLayers ?? []),
      "http://127.0.0.1:8080",
    );

    const ids = mapAdapter.getAvailableLayerIds();
    expect(new Set(ids).size).toBe(ids.length);
    expect(ids).toContain("northsea");
    expect(ids).toContain("survey");
    expect(ids).toContain("layer-none");
    expect(ids).toContain("chart");
    expect(ids).toContain("chart-2");
    expect(ids).toContain("basemap");
    expect(ids.every((id) => id !== "none" && id.length <= 64)).toBe(true);

    // Active sources match #maplayers=northsea,survey,chart (pmtiles-chart-2 and layer-none stay off).
    expect(Object.keys(style.sources).sort()).toEqual([
      "ogc-chart",
      "pmtiles-northsea",
      "pmtiles-survey",
    ]);

    // Custom vector archive _survey.pmtiles targets its actual "roads" source-layer rather than "land"/"coastline".
    const surveySourceLayers = style.layers
      .filter(
        (l) =>
          "source" in l && l.source === "pmtiles-survey" && "source-layer" in l,
      )
      .map((l) => (l as { "source-layer": string })["source-layer"]);
    expect(surveySourceLayers).toEqual(["roads", "roads", "roads"]);

    // WMTS proxy_url-only descriptor produces protocol-accurate GetTile KVP parameters.
    const wmtsTiles = (style.sources["ogc-chart"] as { tiles: string[] }).tiles;
    expect(wmtsTiles[0]).toContain("SERVICE=WMTS");
    expect(wmtsTiles[0]).toContain("REQUEST=GetTile");
    expect(wmtsTiles[0]).toContain("LAYER=enc_harbor");
    expect(wmtsTiles[0]).toContain("TILEMATRIXSET=GoogleMapsCompatible");
    expect(wmtsTiles[0]).toContain("TILEMATRIX={z}&TILEROW={y}&TILECOL={x}");

    // Untemplated OGC API - Tiles base URL expands to /tiles/WebMercatorQuad/{z}/{y}/{x}.
    const ogcTilesBuilt = buildOgcMapLibreSource(
      trickyManifest.ogc_sources[1]!,
    );
    expect((ogcTilesBuilt.source as { tiles: string[] }).tiles[0]).toBe(
      "/tiles/ogc/basemap/tiles/WebMercatorQuad/{z}/{y}/{x}",
    );

    // Mount TacticalCanvas toolbar to confirm unique keyed chips render and toggle cleanly together.
    const host = document.createElement("div");
    document.body.appendChild(host);
    const app = mount(TacticalCanvas, {
      target: host,
      props: {
        telemetryStore: createTelemetryStore(),
        skgStore: createSkgStore(),
        viewportStore,
        adapter: mapAdapter,
      },
    });
    flushSync();

    host
      .querySelector<HTMLButtonElement>('[data-testid="layers-view-toggle"]')!
      .click();
    flushSync();
    const chipButtons = Array.from(
      host.querySelectorAll<HTMLButtonElement>(
        '[data-testid="map-layers-group"] button',
      ),
    );
    expect(chipButtons.map((b) => b.textContent?.trim())).toEqual([...ids]);
    unmount(app);
    host.remove();

    // Verify THIRD_PARTY_NOTICES carries actual BSD-2-Clause conditions, Apple & Mapbox disclaimers, and pinned package years.
    const hereDir = path.dirname(fileURLToPath(import.meta.url));
    const uiDir = path.resolve(hereDir, "../../..");
    const noticesText = fs.readFileSync(
      path.resolve(uiDir, "../THIRD_PARTY_NOTICES"),
      "utf8",
    );
    const tinySdfLic = fs.readFileSync(
      path.resolve(uiDir, "node_modules/@mapbox/tiny-sdf/LICENSE.txt"),
      "utf8",
    );
    const unitBezierLic = fs.readFileSync(
      path.resolve(uiDir, "node_modules/@mapbox/unitbezier/LICENSE"),
      "utf8",
    );
    const fflateLic = fs.readFileSync(
      path.resolve(uiDir, "node_modules/fflate/LICENSE"),
      "utf8",
    );
    const pbfLic = fs.readFileSync(
      path.resolve(uiDir, "node_modules/pbf/LICENSE"),
      "utf8",
    );

    expect(tinySdfLic).toContain("Copyright (c) 2016-2024 Mapbox, Inc.");
    expect(noticesText).toContain("Copyright (c) 2016-2024 Mapbox, Inc.");
    expect(unitBezierLic).toContain(
      "Copyright (C) 2008 Apple Inc. All Rights Reserved.",
    );
    expect(noticesText).toContain(
      "Copyright (C) 2008 Apple Inc. All Rights Reserved.",
    );
    expect(noticesText).toContain("THIS SOFTWARE IS PROVIDED BY APPLE INC.");
    expect(noticesText).toContain("UnitBezier.h");
    expect(fflateLic).toContain("Copyright (c) 2026 Arjun Barrett");
    expect(noticesText).toContain("Copyright (c) 2026 Arjun Barrett");
    expect(pbfLic).toContain("Copyright (c) 2026, Mapbox");
    expect(noticesText).toContain("Copyright (c) 2026, Mapbox");
    expect(noticesText).toContain("### BSD 2-Clause License Texts");
    expect(noticesText).toContain("### ISC License Text");
  });

  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("hydrates cold-boot zoom scale before fleet or origin arrival, avoids MapLibre style teardown on fleet/clearance updates, preserves exact host public layer IDs, and supports MLT + verbatim vector source-layers", async () => {
    const nowMs = Date.parse("2026-12-12T16:00:00.000Z");
    const isoNow = new Date(nowMs).toISOString();

    const delayedQuad = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "geo.location.latitude": 37.7749,
        "geo.location.longitude": -122.4194,
        "geo.location.altitude": 160.0,
        "uxs.kinematics.ned": [25, -15, -60],
        "uxs.kinematics.headingdeg": 90,
      },
      { observedAt: isoNow, updatedAt: isoNow },
    );

    // 1a. Cold-mounted TacticalCanvas with EMPTY fleet and tethered #ned=0,0,6.996,0&cockpit=1:
    // adapter zoomPxPerM (6.996) and 60° cockpit pitch apply on Tick 0 and survive delayed vehicle arrival.
    const makeLiveSkg = () => {
      const rig = new MockWebSocketRig();
      const store = createSkgStore({
        url: "ws://127.0.0.1:8080/ws/graph",
        createSocket: rig.createSocket,
        now: () => nowMs,
      });
      store.connect();
      rig.latest.serverOpen();
      return store;
    };

    const coldSkg = makeLiveSkg();
    const coldTelemetry = createTelemetryStore();
    const coldViewport = createViewportStore({
      skgStore: coldSkg,
      initialHash: `#sel=${delayedQuad.id}&tether=${delayedQuad.id}&cockpit=1&ned=0%2C0%2C6.996%2C0`,
    });
    const coldMapMock = createAnalyticalMapLibreMock({
      terrainElevationM: 100.0,
      demState: "loaded",
    });
    const coldAdapter = new MapLibreAdapter({ map: coldMapMock });
    const coldManifest: HostTilesManifest = {
      pmtiles: [
        {
          id: "coastline",
          name: "coastline",
          url: "/tiles/coastline.pmtiles",
          kind: "vector",
          tile_type: "mvt",
          bundled: true,
          size_bytes: 512,
          min_zoom: 0,
          max_zoom: 2,
        },
        {
          id: "local-dem",
          name: "local-dem",
          url: "/tiles/local-dem.pmtiles",
          kind: "raster-dem",
          tile_type: "png",
          bundled: false,
          size_bytes: 1024,
          min_zoom: 0,
          max_zoom: 4,
        },
      ],
      ogc_sources: [],
    };
    coldAdapter.applyManifest(coldManifest);

    const coldHost = document.createElement("div");
    document.body.appendChild(coldHost);
    const coldApp = mount(TacticalCanvas, {
      target: coldHost,
      props: {
        telemetryStore: coldTelemetry,
        skgStore: coldSkg,
        viewportStore: coldViewport,
        adapter: coldAdapter,
        now: () => nowMs,
      },
    });
    flushSync();

    // Before ANY vehicle arrives, tether + cockpitLock are active and zoomPxPerM + cockpit pitch are already applied!
    expect(coldSkg.vehicles).toHaveLength(0);
    expect(coldViewport.tetheredEntityId).toBe(delayedQuad.id);
    expect(coldViewport.cockpitLock).toBe(true);
    expect(coldAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
    expect(coldAdapter.getCamera().pitchDeg).toBe(COCKPIT_CAMERA_PITCH_DEG);

    const baselineStyleCount = coldMapMock.styleCount;

    // Delayed arrival of delayedQuad anchors originLla, centers camera, aligns heading, AND keeps zoomPxPerM = 6.996.
    coldSkg.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: delayedQuad.id,
        revision: 1,
        payload: delayedQuad,
      }),
    );
    coldSkg.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    flushSync();

    expect(coldAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
    expect(coldAdapter.getCamera().centerNed).toEqual([25, -15]);
    expect(coldAdapter.getCamera().bearingRad).toBeCloseTo(Math.PI / 2, 6);

    // 2. Regression guard: consecutive 4 Hz fleet & DEM clearance updates NEVER rebuild MapLibre style.
    for (let step = 1; step <= 4; step += 1) {
      coldMapMock.demElevationM = 100 - step * 5;
      const movedQuad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": 37.7749 + step * 0.0001,
          "geo.location.longitude": -122.4194 + step * 0.0001,
          "geo.location.altitude": 160.0 + step * 3,
          "uxs.kinematics.ned": [25 + step * 5, -15 + step * 2, -60 - step * 3],
          "uxs.kinematics.headingdeg": 90 + step * 5,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      coldSkg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: movedQuad.id,
          revision: 1 + step,
          payload: movedQuad,
        }),
      );
      flushSync();
    }
    expect(coldMapMock.styleCount).toBe(baselineStyleCount);

    // Unchanged setActiveLayers calls also short-circuit without map.setStyle teardown.
    coldAdapter.setActiveLayers(null);
    expect(coldMapMock.styleCount).toBe(baselineStyleCount);

    // Actual operator layer toggle increments styleCount strictly by 1.
    coldViewport.toggleMapLayer("local-dem", ["coastline", "local-dem"], false);
    flushSync();
    expect(coldMapMock.styleCount).toBe(baselineStyleCount + 1);

    unmount(coldApp);
    coldHost.remove();

    // 1b. Cold-mounted tethered external contact arriving BEFORE originLla preserves zoomPxPerM = 6.996 once originLla anchors.
    const aisContactId = "boxbotix.local.maritime.cop.contact.366999111";
    const contactSkg = makeLiveSkg();
    contactSkg.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: aisContactId,
        revision: 1,
        payload: {
          id: aisContactId,
          triples: [
            makeTriple(aisContactId, "cop.contact.type", "ais", {
              source: "ais",
              timestamp: isoNow,
            }),
            makeTriple(aisContactId, "geo.location.latitude", 37.78, {
              source: "ais",
              timestamp: isoNow,
            }),
            makeTriple(aisContactId, "geo.location.longitude", -122.41, {
              source: "ais",
              timestamp: isoNow,
            }),
          ],
          updated_at: isoNow,
        },
      }),
    );
    contactSkg.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    const contactViewport = createViewportStore({
      skgStore: contactSkg,
      initialHash: `#tether=${aisContactId}&ned=0%2C0%2C6.996%2C0`,
    });
    const contactAdapter = new MapLibreAdapter();
    const contactHost = document.createElement("div");
    document.body.appendChild(contactHost);
    const contactApp = mount(TacticalCanvas, {
      target: contactHost,
      props: {
        telemetryStore: createTelemetryStore(),
        skgStore: contactSkg,
        viewportStore: contactViewport,
        adapter: contactAdapter,
        now: () => nowMs,
      },
    });
    flushSync();
    expect(contactViewport.tetheredEntityId).toBe(aisContactId);
    expect(contactAdapter.getCamera().originLla).toBeNull();
    expect(contactAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);

    contactSkg.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: delayedQuad.id,
        revision: 2,
        payload: delayedQuad,
      }),
    );
    flushSync();
    expect(contactAdapter.getCamera().originLla).not.toBeNull();
    expect(contactAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
    expect(
      Math.hypot(
        contactAdapter.getCamera().centerNed[0],
        contactAdapter.getCamera().centerNed[1],
      ),
    ).toBeGreaterThan(100);
    unmount(contactApp);
    contactHost.remove();

    // 1c. Cold-mounted untethered geographic #cam=lat,lon,6.996,45&pitch=35 applies scale/bearing/pitch immediately,
    // then resolves centerNed when originLla arrives.
    const geoSkg = makeLiveSkg();
    const geoViewport = createViewportStore({
      skgStore: geoSkg,
      initialHash: "#cam=37.78%2C-122.41%2C6.996%2C45&pitch=35",
    });
    const geoAdapter = new MapLibreAdapter();
    const geoHost = document.createElement("div");
    document.body.appendChild(geoHost);
    const geoApp = mount(TacticalCanvas, {
      target: geoHost,
      props: {
        telemetryStore: createTelemetryStore(),
        skgStore: geoSkg,
        viewportStore: geoViewport,
        adapter: geoAdapter,
        now: () => nowMs,
      },
    });
    flushSync();
    expect(geoAdapter.getCamera().originLla).toBeNull();
    expect(geoAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
    expect(geoAdapter.getCamera().bearingRad).toBeCloseTo(Math.PI / 4, 6);
    expect(geoAdapter.getCamera().pitchDeg).toBe(OBLIQUE_CAMERA_PITCH_DEG);

    geoSkg.ingestRawFrame(
      JSON.stringify({
        type: "put",
        bucket: "ENTITY_STATES",
        key: delayedQuad.id,
        revision: 1,
        payload: delayedQuad,
      }),
    );
    geoSkg.ingestRawFrame(
      JSON.stringify({ type: "synced", bucket: "ENTITY_STATES", revision: 1 }),
    );
    flushSync();
    expect(geoAdapter.getCamera().originLla).not.toBeNull();
    expect(geoAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
    expect(
      Math.hypot(
        geoAdapter.getCamera().centerNed[0],
        geoAdapter.getCamera().centerNed[1],
      ),
    ).toBeGreaterThan(100);
    unmount(geoApp);
    geoHost.remove();

    // 3. Exact Go-host public layer ID fidelity: valid OGC IDs ("chart-", "a--b", 64-char slug) never shift sibling "chart".
    const maxLenOgcId = `s${"x".repeat(63)}`;
    const hostFidelityManifest: HostTilesManifest = {
      pmtiles: [
        {
          id: "chart",
          name: "chart",
          url: "/tiles/chart.pmtiles",
          kind: "raster",
          tile_type: "png",
          bundled: false,
          size_bytes: 512,
          min_zoom: 0,
          max_zoom: 8,
        },
      ],
      ogc_sources: [
        {
          id: "chart-",
          protocol: "wms",
          layers: "enc",
          proxy_url: "/tiles/ogc/chart-",
        },
        {
          id: "a--b",
          protocol: "ogc-tiles",
          kind: "raster",
          proxy_url: "/tiles/ogc/a--b",
        },
        {
          id: maxLenOgcId,
          protocol: "ogc-tiles",
          kind: "raster",
          proxy_url: `/tiles/ogc/${maxLenOgcId}`,
        },
      ],
    };

    const pmChartSelect = buildOfflineStyleFromManifest(hostFidelityManifest, {
      baseOrigin: "http://127.0.0.1:8080",
      activeMapLayers: new Set(["chart"]),
    });
    expect(pmChartSelect.availableLayerIds).toEqual([
      "chart",
      "chart-",
      "a--b",
      maxLenOgcId,
    ]);
    expect(Object.keys(pmChartSelect.style.sources)).toEqual(["pmtiles-chart"]);
    expect(
      (pmChartSelect.style.sources["pmtiles-chart"] as { url: string }).url,
    ).toBe("pmtiles://http://127.0.0.1:8080/tiles/chart.pmtiles");

    const ogcTrailingSelect = buildOfflineStyleFromManifest(
      hostFidelityManifest,
      {
        baseOrigin: "http://127.0.0.1:8080",
        activeMapLayers: new Set(["chart-"]),
      },
    );
    expect(Object.keys(ogcTrailingSelect.style.sources)).toEqual([
      "ogc-chart-",
    ]);

    // 4. Vector WMTS default FORMAT (MVT & MLT), MLT encoding: "mlt", and verbatim vector_layers ("roads" vs "roads ") independent of WMTS LAYER.
    const vecWmtsDefault = buildOgcMapLibreSource({
      id: "vec-wmts",
      protocol: "wmts",
      kind: "vector",
      encoding: "mvt",
      layers: "service_layer ",
      vector_layers: ["roads", "roads "],
      proxy_url: "/tiles/ogc/vec-wmts",
    });
    const vecWmtsUrl = (vecWmtsDefault.source as { tiles: string[] }).tiles[0]!;
    expect(vecWmtsUrl).toContain("FORMAT=application%2Fvnd.mapbox-vector-tile");
    expect(vecWmtsUrl).toContain("LAYER=service_layer%20");
    expect((vecWmtsDefault.source as { encoding?: string }).encoding).toBe(
      "mvt",
    );
    expect(
      vecWmtsDefault.layers.map(
        (l) => (l as { "source-layer": string })["source-layer"],
      ),
    ).toEqual(["roads", "roads", "roads", "roads ", "roads ", "roads "]);

    const vecWmtsMlt = buildOgcMapLibreSource({
      id: "mlt-wmts",
      protocol: "wmts",
      kind: "vector",
      encoding: "mlt",
      vector_layers: ["roads", "roads "],
      proxy_url: "/tiles/ogc/mlt-wmts",
    });
    expect((vecWmtsMlt.source as { encoding?: string }).encoding).toBe("mlt");
    expect((vecWmtsMlt.source as { tiles: string[] }).tiles[0]).toContain(
      "FORMAT=application%2Fvnd.maplibre-tile",
    );
    const mltStyleLayers = vecWmtsMlt.layers.map((l) => ({
      id: l.id,
      sourceLayer: (l as { "source-layer": string })["source-layer"],
    }));
    expect(new Set(mltStyleLayers.map((l) => l.id)).size).toBe(6);
    expect(mltStyleLayers.map((l) => l.sourceLayer)).toEqual([
      "roads",
      "roads",
      "roads",
      "roads ",
      "roads ",
      "roads ",
    ]);

    expect(() =>
      buildOgcMapLibreSource({
        id: "bad-vec-png",
        protocol: "wmts",
        kind: "vector",
        encoding: "mvt",
        format: "image/png",
        layers: "roads",
        vector_layers: ["roads"],
        proxy_url: "/tiles/ogc/bad-vec-png",
      }),
    ).toThrow(/incompatible format/i);

    const mltPmStyle = buildOfflineStyleFromManifest({
      pmtiles: [
        {
          id: "mlt-archive",
          name: "mlt-archive",
          url: "/tiles/mlt-archive.pmtiles",
          kind: "vector",
          tile_type: "mlt",
          bundled: false,
          size_bytes: 1024,
          min_zoom: 0,
          max_zoom: 6,
          vector_layers: ["roads", "roads "],
        },
      ],
      ogc_sources: [],
    });
    expect(
      (mltPmStyle.style.sources["pmtiles-mlt-archive"] as { encoding?: string })
        .encoding,
    ).toBe("mlt");
    expect(
      mltPmStyle.style.layers
        .filter((l) => "source-layer" in l)
        .map((l) => (l as { "source-layer": string })["source-layer"]),
    ).toEqual(["roads", "roads", "roads", "roads ", "roads ", "roads "]);

    // Verify hydrateMissingVectorLayers fallback against PMTiles.getMetadata() preserves trailing spaces verbatim.
    const trailingArchiveBytes = buildTestPMTilesV3Bytes(
      '{"vector_layers":[{"id":"roads"},{"id":"roads "}]}',
    );
    const rangeFetch: typeof fetch = (async (
      _input: RequestInfo | URL,
      init?: RequestInit,
    ) => {
      const hdrs = init?.headers as
        | { get?(name: string): string | null; Range?: string; range?: string }
        | undefined;
      const rangeHeader =
        typeof hdrs?.get === "function"
          ? (hdrs.get("range") ?? hdrs.get("Range"))
          : (hdrs?.Range ?? hdrs?.range);
      const m = /^bytes=(\d+)-(\d+)$/.exec(rangeHeader ?? "");
      if (m) {
        const start = Number(m[1]);
        const end = Math.min(Number(m[2]), trailingArchiveBytes.byteLength - 1);
        const slice = trailingArchiveBytes.slice(start, end + 1);
        return new Response(slice, {
          status: 206,
          headers: {
            "Accept-Ranges": "bytes",
            "Content-Range": `bytes ${start}-${end}/${trailingArchiveBytes.byteLength}`,
          },
        });
      }
      return new Response(trailingArchiveBytes.slice(), { status: 200 });
    }) as typeof fetch;

    const hydrated = await hydrateMissingVectorLayers(
      [
        {
          id: "trailing",
          name: "trailing",
          url: "http://127.0.0.1:8080/tiles/trailing.pmtiles",
          kind: "vector",
          tile_type: "mvt",
          bundled: false,
          size_bytes: trailingArchiveBytes.byteLength,
          min_zoom: 0,
          max_zoom: 2,
        },
      ],
      rangeFetch,
    );
    expect(hydrated[0]?.vector_layers).toEqual(["roads", "roads "]);
  });

  // spec: cop-ui / MapLibre GL and PMTiles ViewportAdapter, OGC edge source builders, and zero-WebGL fallback
  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("preserves wheel -> rAF -> settle -> origin arrival across vehicle, contact, and free-camera views (keeping pending cam= across zoom/pitch/bearing and clearing on pan), consumes host-resolved OGC vector_layers + MLT encoding verbatim, and decodes (0,0) PMTiles archives", async () => {
    // 1. Pinned pmtiles v4.5.0 reads (0,0) Unknown compression headers, metadata, and tile payloads.
    const unknownCompArchive = buildTestPMTilesV3Bytes(
      '{"vector_layers":[{"id":"roads"},{"id":"roads "}]}',
    );
    unknownCompArchive[97] = 0;
    unknownCompArchive[98] = 0;
    const unknownCompReader = new PMTiles({
      getKey: () => "mem://comp-0-0.pmtiles",
      getBytes: async (
        offset: number,
        length: number,
      ): Promise<RangeResponse> => ({
        data: unknownCompArchive.slice(offset, offset + length).buffer,
      }),
    });
    const unknownMeta = (await unknownCompReader.getMetadata()) as {
      vector_layers?: Array<{ id: string }>;
    };
    expect(unknownMeta.vector_layers?.map((v) => v.id)).toEqual([
      "roads",
      "roads ",
    ]);
    const unknownTile = await unknownCompReader.getZxy(0, 0, 0);
    expect(new TextDecoder().decode(unknownTile!.data)).toBe(
      "mvt-coastline-z0",
    );

    // 2. Host-resolved /tiles/manifest.json OGC Tiles & RESTful WMTS .mlt entries (extensionless proxy URLs)
    // select encoding: "mlt" and verbatim vector_layers, while vector sources without vector_layers fail closed.
    const hostPublishedManifest: HostTilesManifest = {
      pmtiles: [],
      ogc_sources: [
        {
          id: "contours-ogc-mlt",
          name: "Contours OGC Tiles MLT by Extension",
          protocol: "ogc-tiles",
          kind: "vector",
          crs: "EPSG:3857",
          tile_matrix_set: "WebMercatorQuad",
          vector_layers: ["contours", "contours "],
          format: "application/vnd.maplibre-tile",
          encoding: "mlt",
          min_zoom: 0,
          max_zoom: 18,
          proxy_url: "/tiles/ogc/contours-ogc-mlt",
          tile_url_template: "/tiles/ogc/contours-ogc-mlt/tile/{z}/{y}/{x}",
        },
        {
          id: "contours-wmts-rest-mlt",
          name: "Contours RESTful WMTS MLT by Extension",
          protocol: "wmts",
          kind: "vector",
          crs: "EPSG:3857",
          tile_matrix_set: "WebMercatorQuad",
          vector_layers: ["contours"],
          format: "application/vnd.maplibre-tile",
          encoding: "mlt",
          min_zoom: 0,
          max_zoom: 18,
          proxy_url: "/tiles/ogc/contours-wmts-rest-mlt",
          tile_url_template:
            "/tiles/ogc/contours-wmts-rest-mlt/tile/{z}/{y}/{x}",
        },
        {
          id: "vec-wmts-mvt",
          name: "Vector WMTS KVP MVT",
          protocol: "wmts",
          kind: "vector",
          crs: "EPSG:3857",
          tile_matrix_set: "WebMercatorQuad",
          layers: "wmts_service_layer ",
          vector_layers: ["roads", "roads "],
          encoding: "mvt",
          min_zoom: 0,
          max_zoom: 18,
          proxy_url: "/tiles/ogc/vec-wmts-mvt",
          tile_url_template:
            "/tiles/ogc/vec-wmts-mvt/wmts?FORMAT=application%2Fvnd.mapbox-vector-tile&LAYER=wmts_service_layer+&REQUEST=GetTile&SERVICE=WMTS&STYLE=default&TILEMATRIXSET=WebMercatorQuad&VERSION=1.0.0&TILEMATRIX={z}&TILEROW={y}&TILECOL={x}",
        },
      ],
    };

    const hostBuilt = buildOfflineStyleFromManifest(hostPublishedManifest);
    expect(
      (
        hostBuilt.style.sources["ogc-contours-ogc-mlt"] as {
          encoding?: string;
          tiles: string[];
        }
      ).encoding,
    ).toBe("mlt");
    expect(
      (
        hostBuilt.style.sources["ogc-contours-wmts-rest-mlt"] as {
          encoding?: string;
          tiles: string[];
        }
      ).encoding,
    ).toBe("mlt");
    expect(
      (
        hostBuilt.style.sources["ogc-vec-wmts-mvt"] as {
          encoding?: string;
          tiles: string[];
        }
      ).encoding,
    ).toBe("mvt");
    expect(
      hostBuilt.style.layers
        .filter((l) => "source" in l && l.source === "ogc-contours-ogc-mlt")
        .map((l) => (l as { "source-layer": string })["source-layer"]),
    ).toEqual([
      "contours",
      "contours",
      "contours",
      "contours ",
      "contours ",
      "contours ",
    ]);
    expect(
      hostBuilt.style.layers
        .filter((l) => "source" in l && l.source === "ogc-vec-wmts-mvt")
        .map((l) => (l as { "source-layer": string })["source-layer"]),
    ).toEqual(["roads", "roads", "roads", "roads ", "roads ", "roads "]);

    // Browser never splits desc.layers into source-layers or falls back to ["default"] when vector_layers is missing.
    expect(() =>
      buildOgcMapLibreSource({
        id: "no-vec-layers",
        protocol: "ogc-tiles",
        kind: "vector",
        encoding: "mvt",
        layers: "roads, buildings",
        proxy_url: "/tiles/ogc/no-vec-layers",
      }),
    ).toThrow(/vector_layers/i);

    // 3. Verify wheel -> animation frame -> settle -> origin arrival across free-camera, vehicle, and contact branches.
    vi.useFakeTimers();
    try {
      const nowMs = Date.parse("2026-12-12T17:00:00.000Z");
      vi.setSystemTime(nowMs);
      const isoNow = new Date(nowMs).toISOString();

      const makeLiveSkg = () => {
        const rig = new MockWebSocketRig();
        const store = createSkgStore({
          url: "ws://127.0.0.1:8080/ws/graph",
          createSocket: rig.createSocket,
          now: () => nowMs,
        });
        store.connect();
        rig.latest.serverOpen();
        return store;
      };

      const attachSurfaceRingRecorder = (
        hostEl: HTMLElement,
      ): { firstRingRadiusPx: () => number | null } => {
        const surfaceCanvas = hostEl.querySelector<HTMLCanvasElement>(
          ".surface-grid-canvas",
        )!;
        let frameRadii: number[] = [];
        const stubCtx = {
          clearRect: () => {
            frameRadii = [];
          },
          fillRect: () => {},
          save: () => {},
          restore: () => {},
          beginPath: () => {},
          arc: (_x: number, _y: number, r: number) => {
            frameRadii.push(r);
          },
          stroke: () => {},
          fillText: () => {},
          moveTo: () => {},
          lineTo: () => {},
          setTransform: () => {},
          strokeStyle: "",
          fillStyle: "",
          lineWidth: 1,
          font: "",
        } as unknown as CanvasRenderingContext2D;
        vi.spyOn(surfaceCanvas, "getContext").mockReturnValue(stubCtx as never);
        return {
          firstRingRadiusPx: () => frameRadii[0] ?? null,
        };
      };

      const quad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 160.0,
          "uxs.kinematics.ned": [25, -15, -60],
          "uxs.kinematics.headingdeg": 90,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );

      // (a) Free-camera branch with pending geographic cam= center:
      // wheel -> rAF -> pitch/bearing edits -> settle (writes pending cam=, never ned=0,0,...) -> origin arrival.
      const freeSkg = makeLiveSkg();
      const freeViewport = createViewportStore({
        skgStore: freeSkg,
        initialHash: "#cam=37.78%2C-122.41%2C6.996%2C45&pitch=35",
      });
      const freeAdapter = new MapLibreAdapter();
      const freeHashes: string[] = [];
      const freeHost = document.createElement("div");
      document.body.appendChild(freeHost);
      const freeApp = mount(TacticalCanvas, {
        target: freeHost,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: freeSkg,
          viewportStore: freeViewport,
          adapter: freeAdapter,
          now: () => nowMs,
          onSyncHash: (h: string) => freeHashes.push(h),
        },
      });
      flushSync();
      const freeRings = attachSurfaceRingRecorder(freeHost);
      vi.advanceTimersByTime(32);
      expect(freeAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
      expect(freeRings.firstRingRadiusPx()!).toBeCloseTo(69.96, 2);
      expect(freeAdapter.getCamera().bearingRad).toBeCloseTo(Math.PI / 4, 6);
      expect(freeAdapter.getCamera().pitchDeg).toBe(OBLIQUE_CAMERA_PITCH_DEG);

      const freeHud =
        freeHost.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      freeHud.dispatchEvent(
        new WheelEvent("wheel", {
          deltaY: -120,
          bubbles: true,
          cancelable: true,
        }),
      );
      expect(freeAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);

      // Advance animation frames BEFORE settle and BEFORE originLla arrives: displayed ring scale MUST remain 80.454 px (8.0454 px/m)!
      vi.advanceTimersByTime(48);
      flushSync();
      expect(freeAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);
      expect(freeRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);

      // Pitch edit and North-Up bearing edit also preserve the pending geographic center!
      freeViewport.toggleObliquePitch();
      flushSync();
      expect(freeAdapter.getCamera().pitchDeg).toBe(0);
      freeViewport.toggleObliquePitch();
      flushSync();
      expect(freeAdapter.getCamera().pitchDeg).toBe(OBLIQUE_CAMERA_PITCH_DEG);

      // Advance past 180ms settle while originLla is STILL null: hash writes pending cam=37.78,-122.41,8.0454,45, never ned=0,0,...!
      vi.advanceTimersByTime(200);
      flushSync();
      expect(freeAdapter.getCamera().originLla).toBeNull();
      expect(freeAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);
      expect(freeViewport.toUrlHash()).toBe(
        "#pitch=35&cam=37.78%2C-122.41%2C8.0454%2C45",
      );
      expect(freeHashes.at(-1)).toBe(
        "#pitch=35&cam=37.78%2C-122.41%2C8.0454%2C45",
      );

      // North-Up bearing edit also preserves pending geographic center before originLla arrives!
      freeViewport.resetNorthUp();
      flushSync();
      expect(freeAdapter.getCamera().bearingRad).toBe(0);
      expect(freeAdapter.getCamera().pitchDeg).toBe(0);
      expect(freeViewport.toUrlHash()).toBe(
        "#cam=37.78%2C-122.41%2C8.0454%2C0",
      );

      // Now verified originLla arrives: pending cam= center resolves once while zoom (8.0454), bearing (0°), and hash persist!
      freeSkg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad.id,
          revision: 1,
          payload: quad,
        }),
      );
      freeSkg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();
      vi.advanceTimersByTime(32);
      flushSync();
      expect(freeAdapter.getCamera().originLla).not.toBeNull();
      expect(freeAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);
      expect(freeRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);
      expect(freeAdapter.getCamera().bearingRad).toBe(0);
      const expectedFreeNed = llaToLocalNed(
        [37.78, -122.41, freeAdapter.getCamera().originLla![2]],
        freeAdapter.getCamera().originLla!,
      )!;
      expect(freeAdapter.getCamera().centerNed[0]).toBeCloseTo(
        expectedFreeNed[0],
        4,
      );
      expect(freeAdapter.getCamera().centerNed[1]).toBeCloseTo(
        expectedFreeNed[1],
        4,
      );
      expect(freeViewport.toUrlHash()).toBe(
        "#cam=37.78%2C-122.41%2C8.0454%2C0",
      );
      unmount(freeApp);
      freeHost.remove();

      // (a2) Panning while pendingGeoCenter is held clears pendingGeoCenter so settle writes panned ned= and later origin arrival never snaps back.
      const panSkg = makeLiveSkg();
      const panViewport = createViewportStore({
        skgStore: panSkg,
        initialHash: "#cam=37.78%2C-122.41%2C6.996%2C0",
      });
      const panAdapter = new MapLibreAdapter();
      const panHost = document.createElement("div");
      document.body.appendChild(panHost);
      const panApp = mount(TacticalCanvas, {
        target: panHost,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: panSkg,
          viewportStore: panViewport,
          adapter: panAdapter,
          now: () => nowMs,
        },
      });
      flushSync();
      const panHud =
        panHost.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      panHud.dispatchEvent(
        new PointerEvent("pointerdown", {
          button: 0,
          clientX: 200,
          clientY: 200,
          pointerId: 1,
          bubbles: true,
        }),
      );
      panHud.dispatchEvent(
        new PointerEvent("pointermove", {
          clientX: 240,
          clientY: 165,
          pointerId: 1,
          bubbles: true,
        }),
      );
      panHud.dispatchEvent(
        new PointerEvent("pointerup", {
          button: 0,
          clientX: 240,
          clientY: 165,
          pointerId: 1,
          bubbles: true,
        }),
      );
      flushSync();
      const pannedNedBeforeOrigin = [...panAdapter.getCamera().centerNed];
      expect(panViewport.toUrlHash()).toContain("ned=");
      expect(panViewport.toUrlHash()).not.toContain("cam=");

      panSkg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad.id,
          revision: 1,
          payload: quad,
        }),
      );
      panSkg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();
      expect(panAdapter.getCamera().centerNed).toEqual(pannedNedBeforeOrigin);
      unmount(panApp);
      panHost.remove();

      // (b) Tethered vehicle branch: wheel -> rAF -> settle -> vehicle/origin arrival preserves 8.0454 px/m and hash.
      const vehSkg = makeLiveSkg();
      const vehViewport = createViewportStore({
        skgStore: vehSkg,
        initialHash: `#sel=${quad.id}&tether=${quad.id}&cockpit=1&ned=0%2C0%2C6.996%2C0`,
      });
      const vehAdapter = new MapLibreAdapter();
      const vehHost = document.createElement("div");
      document.body.appendChild(vehHost);
      const vehApp = mount(TacticalCanvas, {
        target: vehHost,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: vehSkg,
          viewportStore: vehViewport,
          adapter: vehAdapter,
          now: () => nowMs,
        },
      });
      flushSync();
      const vehRings = attachSurfaceRingRecorder(vehHost);
      vi.advanceTimersByTime(32);
      expect(vehAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
      expect(vehRings.firstRingRadiusPx()!).toBeCloseTo(69.96, 2);

      const vehHud =
        vehHost.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      vehHud.dispatchEvent(
        new WheelEvent("wheel", {
          deltaY: -120,
          bubbles: true,
          cancelable: true,
        }),
      );
      vi.advanceTimersByTime(48);
      flushSync();
      expect(vehAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);
      expect(vehRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);

      vi.advanceTimersByTime(200);
      flushSync();
      expect(vehRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);
      expect(vehViewport.toUrlHash()).toContain("ned=0%2C0%2C8.0454%2C0");

      vehSkg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad.id,
          revision: 1,
          payload: quad,
        }),
      );
      vehSkg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();
      vi.advanceTimersByTime(32);
      flushSync();
      expect(vehAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);
      expect(vehRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);
      expect(vehAdapter.getCamera().centerNed).toEqual([25, -15]);
      expect(vehAdapter.getCamera().bearingRad).toBeCloseTo(Math.PI / 2, 6);
      expect(vehViewport.toUrlHash()).toContain("ned=0%2C0%2C8.0454%2C0");
      unmount(vehApp);
      vehHost.remove();

      // (c) Tethered external contact branch: wheel -> rAF -> settle -> origin arrival preserves 8.0454 px/m and hash.
      const contactId = "boxbotix.local.maritime.cop.contact.366999222";
      const ctSkg = makeLiveSkg();
      ctSkg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: contactId,
          revision: 1,
          payload: {
            id: contactId,
            triples: [
              makeTriple(contactId, "cop.contact.type", "ais", {
                source: "ais",
                timestamp: isoNow,
              }),
              makeTriple(contactId, "geo.location.latitude", 37.78, {
                source: "ais",
                timestamp: isoNow,
              }),
              makeTriple(contactId, "geo.location.longitude", -122.41, {
                source: "ais",
                timestamp: isoNow,
              }),
            ],
            updated_at: isoNow,
          },
        }),
      );
      ctSkg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const ctViewport = createViewportStore({
        skgStore: ctSkg,
        initialHash: `#tether=${contactId}&ned=0%2C0%2C6.996%2C0`,
      });
      const ctAdapter = new MapLibreAdapter();
      const ctHost = document.createElement("div");
      document.body.appendChild(ctHost);
      const ctApp = mount(TacticalCanvas, {
        target: ctHost,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: ctSkg,
          viewportStore: ctViewport,
          adapter: ctAdapter,
          now: () => nowMs,
        },
      });
      flushSync();
      const ctRings = attachSurfaceRingRecorder(ctHost);
      vi.advanceTimersByTime(32);
      expect(ctAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996, 3);
      expect(ctRings.firstRingRadiusPx()!).toBeCloseTo(69.96, 2);

      const ctHud =
        ctHost.querySelector<HTMLCanvasElement>(".safety-hud-canvas")!;
      ctHud.dispatchEvent(
        new WheelEvent("wheel", {
          deltaY: -120,
          bubbles: true,
          cancelable: true,
        }),
      );
      vi.advanceTimersByTime(48);
      flushSync();
      expect(ctAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);
      expect(ctRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);

      vi.advanceTimersByTime(200);
      flushSync();
      expect(ctRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);
      expect(ctViewport.toUrlHash()).toContain("ned=0%2C0%2C8.0454%2C0");

      ctSkg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad.id,
          revision: 2,
          payload: quad,
        }),
      );
      flushSync();
      vi.advanceTimersByTime(32);
      flushSync();
      expect(ctAdapter.getCamera().originLla).not.toBeNull();
      expect(ctAdapter.getCamera().zoomPxPerM).toBeCloseTo(6.996 * 1.15, 4);
      expect(ctRings.firstRingRadiusPx()!).toBeCloseTo(69.96 * 1.15, 2);
      expect(
        Math.hypot(
          ctAdapter.getCamera().centerNed[0],
          ctAdapter.getCamera().centerNed[1],
        ),
      ).toBeGreaterThan(100);
      expect(ctViewport.toUrlHash()).toContain("ned=0%2C0%2C8.0454%2C0");
      unmount(ctApp);
      ctHost.remove();
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("displays identical free-view bearing as a fresh mount for both cam= and ned= share links across Chase, Cockpit, North-Up, remount, and pan-out-of-lock transitions with zero repeat camera writes once settled", () => {
    vi.useFakeTimers();
    try {
      const nowMs = Date.parse("2026-12-13T05:30:00Z");
      const isoNow = new Date(nowMs).toISOString();

      const makeSkg = (populated: boolean) => {
        const rig = new MockWebSocketRig();
        const store = createSkgStore({
          url: "ws://127.0.0.1:8080/ws/graph",
          createSocket: rig.createSocket,
          now: () => nowMs,
        });
        store.connect();
        rig.latest.serverOpen();
        if (populated) {
          const quad = buildVehicleStoredPayload(
            1,
            {
              "uxs.domain.kind": "quadcopter",
              "geo.location.latitude": 37.7749,
              "geo.location.longitude": -122.4194,
              "geo.location.altitude": 160.0,
              "uxs.kinematics.ned": [25, -15, -60],
              "uxs.kinematics.headingdeg": 90,
            },
            { observedAt: isoNow, updatedAt: isoNow },
          );
          store.ingestRawFrame(
            JSON.stringify({
              type: "put",
              bucket: "ENTITY_STATES",
              key: quad.id,
              revision: 1,
              payload: quad,
            }),
          );
          store.ingestRawFrame(
            JSON.stringify({
              type: "synced",
              bucket: "ENTITY_STATES",
              revision: 1,
            }),
          );
        }
        return store;
      };

      const quadId = "boxbotix.local.robotics.uxs.vehicle.1";
      const shareLinks = [
        "#pitch=35&cam=37.78,-122.41,6.996,45",
        "#pitch=35&ned=18.5,-12.25,6.996,45",
      ];

      for (const populated of [false, true]) {
        for (const shareHash of shareLinks) {
          // Measure fresh mount baseline on NedGridAdapter with identical fleet and link.
          const freshSkg = makeSkg(populated);
          const freshViewport = createViewportStore({
            skgStore: freshSkg,
            initialHash: shareHash,
          });
          const freshAdapter = new NedGridAdapter();
          const freshHost = document.createElement("div");
          document.body.appendChild(freshHost);
          const freshApp = mount(TacticalCanvas, {
            target: freshHost,
            props: {
              telemetryStore: createTelemetryStore(),
              skgStore: freshSkg,
              viewportStore: freshViewport,
              adapter: freshAdapter,
              now: () => nowMs,
            },
          });
          flushSync();
          vi.advanceTimersByTime(32);
          flushSync();
          const freshCam = freshAdapter.getCamera();
          expect(freshCam.bearingRad).toBeCloseTo(Math.PI / 4, 6);
          expect(freshCam.pitchDeg).toBe(OBLIQUE_CAMERA_PITCH_DEG);
          unmount(freshApp);
          freshHost.remove();

          // 1. Same mounted canvas, applying shareHash from Chase lock -> must match fresh mount (45°).
          const chaseSkg = makeSkg(populated);
          const chaseViewport = createViewportStore({ skgStore: chaseSkg });
          const chaseAdapter = new NedGridAdapter();
          const chaseHost = document.createElement("div");
          document.body.appendChild(chaseHost);
          const chaseApp = mount(TacticalCanvas, {
            target: chaseHost,
            props: {
              telemetryStore: createTelemetryStore(),
              skgStore: chaseSkg,
              viewportStore: chaseViewport,
              adapter: chaseAdapter,
              now: () => nowMs,
            },
          });
          flushSync();
          chaseViewport.selectEntity(quadId);
          chaseViewport.setChaseLock(true);
          flushSync();
          vi.advanceTimersByTime(32);
          flushSync();
          if (populated) {
            expect(chaseAdapter.getCamera().bearingRad).toBeCloseTo(
              Math.PI / 2,
              6,
            );
          }

          chaseViewport.applyUrlHash(shareHash);
          flushSync();
          vi.advanceTimersByTime(32);
          flushSync();
          expect(chaseAdapter.getCamera().bearingRad).toBeCloseTo(
            freshCam.bearingRad,
            6,
          );
          expect(chaseAdapter.getCamera().pitchDeg).toBe(freshCam.pitchDeg);
          unmount(chaseApp);
          chaseHost.remove();

          // 2. Same mounted canvas, applying shareHash from Cockpit lock -> must match fresh mount (45°, 35°).
          const cockpitSkg = makeSkg(populated);
          const cockpitViewport = createViewportStore({ skgStore: cockpitSkg });
          const cockpitAdapter = new NedGridAdapter();
          const cockpitHost = document.createElement("div");
          document.body.appendChild(cockpitHost);
          const cockpitApp = mount(TacticalCanvas, {
            target: cockpitHost,
            props: {
              telemetryStore: createTelemetryStore(),
              skgStore: cockpitSkg,
              viewportStore: cockpitViewport,
              adapter: cockpitAdapter,
              now: () => nowMs,
            },
          });
          flushSync();
          cockpitViewport.selectEntity(quadId);
          cockpitViewport.setCockpitLock(true);
          flushSync();
          vi.advanceTimersByTime(32);
          flushSync();
          if (populated) {
            expect(cockpitAdapter.getCamera().bearingRad).toBeCloseTo(
              Math.PI / 2,
              6,
            );
          }
          expect(cockpitAdapter.getCamera().pitchDeg).toBe(
            COCKPIT_CAMERA_PITCH_DEG,
          );

          cockpitViewport.applyUrlHash(shareHash);
          flushSync();
          vi.advanceTimersByTime(32);
          flushSync();
          expect(cockpitAdapter.getCamera().bearingRad).toBeCloseTo(
            freshCam.bearingRad,
            6,
          );
          expect(cockpitAdapter.getCamera().pitchDeg).toBe(freshCam.pitchDeg);
          unmount(cockpitApp);
          cockpitHost.remove();

          // 3. North-Up button used earlier, then 45° shareHash applied, then canvas remounted with same store -> must match fresh mount (45°).
          const remountSkg = makeSkg(populated);
          const remountViewport = createViewportStore({ skgStore: remountSkg });
          const firstAdapter = new NedGridAdapter();
          const firstHost = document.createElement("div");
          document.body.appendChild(firstHost);
          const firstApp = mount(TacticalCanvas, {
            target: firstHost,
            props: {
              telemetryStore: createTelemetryStore(),
              skgStore: remountSkg,
              viewportStore: remountViewport,
              adapter: firstAdapter,
              now: () => nowMs,
            },
          });
          flushSync();
          remountViewport.selectEntity(quadId);
          remountViewport.setCockpitLock(true);
          flushSync();
          firstHost
            .querySelector<HTMLButtonElement>('[data-testid="north-up-btn"]')!
            .click();
          flushSync();
          expect(firstAdapter.getCamera().bearingRad).toBe(0);
          expect(firstAdapter.getCamera().pitchDeg).toBe(0);

          remountViewport.applyUrlHash(shareHash);
          flushSync();
          expect(firstAdapter.getCamera().bearingRad).toBeCloseTo(
            freshCam.bearingRad,
            6,
          );
          unmount(firstApp);
          firstHost.remove();

          const secondAdapter = new NedGridAdapter();
          const secondHost = document.createElement("div");
          document.body.appendChild(secondHost);
          const secondApp = mount(TacticalCanvas, {
            target: secondHost,
            props: {
              telemetryStore: createTelemetryStore(),
              skgStore: remountSkg,
              viewportStore: remountViewport,
              adapter: secondAdapter,
              now: () => nowMs,
            },
          });
          flushSync();
          vi.advanceTimersByTime(32);
          flushSync();
          expect(secondAdapter.getCamera().bearingRad).toBeCloseTo(
            freshCam.bearingRad,
            6,
          );
          expect(secondAdapter.getCamera().pitchDeg).toBe(freshCam.pitchDeg);
          expect(secondAdapter.getCamera().zoomPxPerM).toBeCloseTo(
            freshCam.zoomPxPerM,
            4,
          );
          expect(secondAdapter.getCamera().centerNed[0]).toBeCloseTo(
            freshCam.centerNed[0],
            4,
          );
          expect(secondAdapter.getCamera().centerNed[1]).toBeCloseTo(
            freshCam.centerNed[1],
            4,
          );

          // Settled orientation emits zero repeat adapter.setCamera calls across idle render frames.
          const setCameraSpy = vi.spyOn(secondAdapter, "setCamera");
          vi.advanceTimersByTime(64);
          flushSync();
          expect(setCameraSpy).toHaveBeenCalledTimes(0);

          // Also verify ±180° wrapped 0.01° boundary (-179.999° rounds/wraps to 180° without repeat writes).
          remountViewport.applyUrlHash("#ned=10,-5,5,-179.999");
          flushSync();
          vi.advanceTimersByTime(32);
          flushSync();
          expect(Math.abs(secondAdapter.getCamera().bearingRad)).toBeCloseTo(
            Math.PI,
            6,
          );
          setCameraSpy.mockClear();
          vi.advanceTimersByTime(64);
          flushSync();
          expect(setCameraSpy).toHaveBeenCalledTimes(0);

          // Dragging out of Chase lock synchronously (pointerdown -> pointermove -> pointerup before rAF)
          // keeps stored free bearing (45°) authoritative rather than snapshotting vehicle Chase heading (90°).
          if (populated) {
            remountViewport.applyUrlHash(shareHash);
            flushSync();
            remountViewport.selectEntity(quadId);
            remountViewport.setChaseLock(true);
            flushSync();
            expect(secondAdapter.getCamera().bearingRad).toBeCloseTo(
              Math.PI / 2,
              6,
            );
            const hud =
              secondHost.querySelector<HTMLCanvasElement>(
                ".safety-hud-canvas",
              )!;
            hud.dispatchEvent(
              new PointerEvent("pointerdown", {
                button: 0,
                clientX: 200,
                clientY: 200,
                pointerId: 1,
                bubbles: true,
              }),
            );
            hud.dispatchEvent(
              new PointerEvent("pointermove", {
                clientX: 245,
                clientY: 165,
                pointerId: 1,
                bubbles: true,
              }),
            );
            hud.dispatchEvent(
              new PointerEvent("pointerup", {
                button: 0,
                clientX: 245,
                clientY: 165,
                pointerId: 1,
                bubbles: true,
              }),
            );
            flushSync();
            expect(remountViewport.cameraPose?.bearingDeg).toBe(45);
            expect(secondAdapter.getCamera().bearingRad).toBeCloseTo(
              Math.PI / 4,
              6,
            );
          }

          unmount(secondApp);
          secondHost.remove();
        }
      }
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("matches an independent reference model and fresh-mount parity across a 400-step multi-seed component history of cam=/ned= hashes, Chase/Cockpit locks, North-Up, pan/wheel settle, and remounts", () => {
    vi.useFakeTimers();
    try {
      const nowMs = Date.parse("2026-12-13T05:35:00Z");
      const isoNow = new Date(nowMs).toISOString();
      const quadHeadingDeg = 112.5;
      const quadHeadingRad = (quadHeadingDeg * Math.PI) / 180;

      const rig = new MockWebSocketRig();
      const skgStore = createSkgStore({
        url: "ws://127.0.0.1:8080/ws/graph",
        createSocket: rig.createSocket,
        now: () => nowMs,
      });
      skgStore.connect();
      rig.latest.serverOpen();

      const quad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": 37.7749,
          "geo.location.longitude": -122.4194,
          "geo.location.altitude": 140.0,
          "uxs.kinematics.ned": [30, -20, -40],
          "uxs.kinematics.headingdeg": quadHeadingDeg,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: quad.id,
          revision: 1,
          payload: quad,
        }),
      );
      skgStore.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );

      const telemetryStore = createTelemetryStore();
      const viewportStore = createViewportStore({ skgStore });

      let activeAdapter = new NedGridAdapter();
      let activeHost = document.createElement("div");
      document.body.appendChild(activeHost);
      let activeApp = mount(TacticalCanvas, {
        target: activeHost,
        props: {
          telemetryStore,
          skgStore,
          viewportStore,
          adapter: activeAdapter,
          now: () => nowMs,
        },
      });
      flushSync();

      const wrapDeg = (deg: number): number => {
        let w = ((((deg + 180) % 360) + 360) % 360) - 180;
        if (w <= -180) w += 360;
        return Object.is(w, -0) ? 0 : w;
      };
      const round2 = (v: number): number => {
        const r = Math.round(v * 100) / 100;
        return Object.is(r, -0) ? 0 : r;
      };
      const round3 = (v: number): number => {
        const r = Math.round(v * 1000) / 1000;
        return Object.is(r, -0) ? 0 : r;
      };

      // Independent requirement-derived reference model for camera orientation.
      interface OrientationRef {
        selected: boolean;
        tethered: boolean;
        chase: boolean;
        cockpit: boolean;
        pitchDeg: number;
        freeBearingDeg: number;
        hasNonDefaultPose: boolean;
      }
      const ref: OrientationRef = {
        selected: false,
        tethered: false,
        chase: false,
        cockpit: false,
        pitchDeg: 0,
        freeBearingDeg: 0,
        hasNonDefaultPose: false,
      };

      const seeds = [0x4d345f31, 0x9e3779b9];
      const sampleBearings = [
        0, 45, -45, 135, -120.75, 179.99, -179.99, 180, 12.34, -0.04,
      ];
      const samplePitches = [0, 15, 35, 48.5, 60];

      let reachedChaseToFreeCamHash = 0;
      let reachedCockpitToFreeNedHash = 0;
      let reachedNorthUpThenFreeHashThenRemount = 0;
      let reachedUntetherRestoresStoredBearing = 0;
      let reachedBoundary180Deg = 0;
      let reachedWheelSettleFree = 0;
      let reachedPanOutOfLock = 0;
      let reachedRemount = 0;
      let sawNorthUpBeforeFreeHash = false;
      let pendingFreeHashBeforeRemount = false;

      const verifyFreshMountParity = (): void => {
        const freshAdapter = new NedGridAdapter();
        const freshHost = document.createElement("div");
        document.body.appendChild(freshHost);
        const freshApp = mount(TacticalCanvas, {
          target: freshHost,
          props: {
            telemetryStore,
            skgStore,
            viewportStore,
            adapter: freshAdapter,
            now: () => nowMs,
          },
        });
        flushSync();
        vi.advanceTimersByTime(16);
        flushSync();
        const diffRad = wrapAngleSignedRad(
          activeAdapter.getCamera().bearingRad -
            freshAdapter.getCamera().bearingRad,
        );
        expect(Math.abs(diffRad)).toBeLessThan(1e-4);
        expect(activeAdapter.getCamera().pitchDeg).toBe(
          freshAdapter.getCamera().pitchDeg,
        );
        unmount(freshApp);
        freshHost.remove();
      };

      try {
        for (const seed of seeds) {
          const nextRand = createXorShift32(seed);
          const pick = (mod: number): number => Math.floor(nextRand() * mod);
          for (let step = 0; step < 200; step += 1) {
            const action = pick(12);
            const prevWasChase = ref.tethered && ref.chase;
            const prevWasCockpit = ref.tethered && ref.cockpit;

            if (action === 0) {
              // Free geographic cam= share link
              const rawB = sampleBearings[pick(sampleBearings.length)]!;
              const pitch = samplePitches[pick(samplePitches.length)]!;
              const zoom = round3(2 + pick(900) / 100);
              const hash = `#cam=37.78,-122.41,${zoom},${rawB}${pitch > 0 ? `&pitch=${pitch}` : ""}`;
              viewportStore.applyUrlHash(hash);
              ref.selected = false;
              ref.tethered = false;
              ref.chase = false;
              ref.cockpit = false;
              ref.pitchDeg = pitch;
              ref.freeBearingDeg = round2(wrapDeg(rawB));
              ref.hasNonDefaultPose = true;
              if (prevWasChase && ref.freeBearingDeg !== 0) {
                reachedChaseToFreeCamHash += 1;
              }
              if (Math.abs(ref.freeBearingDeg) >= 179.99) {
                reachedBoundary180Deg += 1;
              }
              if (sawNorthUpBeforeFreeHash && ref.freeBearingDeg !== 0) {
                pendingFreeHashBeforeRemount = true;
              }
            } else if (action === 1) {
              // Free local ned= share link
              const rawB = sampleBearings[pick(sampleBearings.length)]!;
              const pitch = samplePitches[pick(samplePitches.length)]!;
              const north = round2((pick(200) - 100) * 0.5);
              const east = round2((pick(200) - 100) * 0.5);
              const zoom = round3(2 + pick(900) / 100);
              const normB = round2(wrapDeg(rawB));
              const isDefaultPose =
                north === 0 && east === 0 && zoom === 4 && normB === 0;
              const hash = `#ned=${north},${east},${zoom},${rawB}${pitch > 0 ? `&pitch=${pitch}` : ""}`;
              viewportStore.applyUrlHash(hash);
              ref.selected = false;
              ref.tethered = false;
              ref.chase = false;
              ref.cockpit = false;
              ref.pitchDeg = pitch;
              ref.freeBearingDeg = isDefaultPose ? 0 : normB;
              ref.hasNonDefaultPose = !isDefaultPose;
              if (prevWasCockpit && ref.freeBearingDeg !== 0) {
                reachedCockpitToFreeNedHash += 1;
              }
              if (sawNorthUpBeforeFreeHash && ref.freeBearingDeg !== 0) {
                pendingFreeHashBeforeRemount = true;
              }
            } else if (action === 2) {
              // Tethered Chase or Cockpit share link carrying a stored free bearing
              const useCockpit = pick(2) === 1;
              const rawB = sampleBearings[pick(sampleBearings.length)]!;
              const normB = round2(wrapDeg(rawB));
              const hash = `#sel=${quad.id}&tether=${quad.id}&${useCockpit ? "cockpit=1" : "chase=1"}&cam=37.78,-122.41,6.5,${rawB}`;
              viewportStore.applyUrlHash(hash);
              ref.selected = true;
              ref.tethered = true;
              ref.cockpit = useCockpit;
              ref.chase = !useCockpit;
              ref.pitchDeg = 0;
              ref.freeBearingDeg = normB;
              ref.hasNonDefaultPose = true;
            } else if (action === 3) {
              // Select + enter/toggle Chase lock
              if (!ref.selected && !ref.tethered) {
                viewportStore.selectEntity(quad.id);
                ref.selected = true;
              }
              const enable = !ref.chase;
              viewportStore.setChaseLock(enable);
              if (enable && (ref.tethered || ref.selected)) {
                ref.tethered = true;
                ref.cockpit = false;
                ref.chase = true;
              } else {
                ref.chase = false;
              }
            } else if (action === 4) {
              // Select + enter/toggle Cockpit lock
              if (!ref.selected && !ref.tethered) {
                viewportStore.selectEntity(quad.id);
                ref.selected = true;
              }
              const enable = !ref.cockpit;
              viewportStore.setCockpitLock(enable);
              if (enable && (ref.tethered || ref.selected)) {
                ref.tethered = true;
                ref.chase = false;
                ref.cockpit = true;
              } else {
                ref.cockpit = false;
              }
            } else if (action === 5) {
              // Untether -> returns to stored free bearing!
              const wasLockedWithNonZeroFree =
                ref.tethered &&
                (ref.chase || ref.cockpit) &&
                ref.freeBearingDeg !== 0;
              viewportStore.tetherEntity(null);
              ref.tethered = false;
              ref.chase = false;
              ref.cockpit = false;
              if (wasLockedWithNonZeroFree) {
                reachedUntetherRestoresStoredBearing += 1;
              }
            } else if (action === 6) {
              // Click actual North-Up toolbar button
              activeHost
                .querySelector<HTMLButtonElement>(
                  '[data-testid="north-up-btn"]',
                )!
                .click();
              ref.chase = false;
              ref.cockpit = false;
              ref.pitchDeg = 0;
              ref.freeBearingDeg = 0;
              sawNorthUpBeforeFreeHash = true;
              pendingFreeHashBeforeRemount = false;
            } else if (action === 7) {
              // Click Oblique 35° Tilt button inside Layers & View
              if (
                !activeHost.querySelector('[data-testid="oblique-pitch-btn"]')
              ) {
                activeHost
                  .querySelector<HTMLButtonElement>(
                    '[data-testid="layers-view-toggle"]',
                  )!
                  .click();
                flushSync();
              }
              activeHost
                .querySelector<HTMLButtonElement>(
                  '[data-testid="oblique-pitch-btn"]',
                )!
                .click();
              if (ref.cockpit) {
                ref.cockpit = false;
                ref.pitchDeg = OBLIQUE_CAMERA_PITCH_DEG;
              } else {
                ref.pitchDeg =
                  ref.pitchDeg === OBLIQUE_CAMERA_PITCH_DEG
                    ? 0
                    : OBLIQUE_CAMERA_PITCH_DEG;
              }
            } else if (action === 8) {
              // Wheel zoom + rAF + 180ms settle
              const hud =
                activeHost.querySelector<HTMLCanvasElement>(
                  ".safety-hud-canvas",
                )!;
              hud.dispatchEvent(
                new WheelEvent("wheel", {
                  deltaY: pick(2) === 0 ? -120 : 120,
                  bubbles: true,
                  cancelable: true,
                }),
              );
              vi.advanceTimersByTime(240);
              if (ref.tethered) {
                ref.freeBearingDeg = 0;
              } else if (ref.freeBearingDeg !== 0) {
                reachedWheelSettleFree += 1;
              }
            } else if (action === 9) {
              // Pointer drag pan (exits tether/lock if tethered; preserves stored free bearing)
              const wasLocked = ref.tethered && (ref.chase || ref.cockpit);
              const hud =
                activeHost.querySelector<HTMLCanvasElement>(
                  ".safety-hud-canvas",
                )!;
              hud.dispatchEvent(
                new PointerEvent("pointerdown", {
                  button: 0,
                  clientX: 180,
                  clientY: 180,
                  pointerId: 1,
                  bubbles: true,
                }),
              );
              hud.dispatchEvent(
                new PointerEvent("pointermove", {
                  clientX: 215,
                  clientY: 155,
                  pointerId: 1,
                  bubbles: true,
                }),
              );
              hud.dispatchEvent(
                new PointerEvent("pointerup", {
                  button: 0,
                  clientX: 215,
                  clientY: 155,
                  pointerId: 1,
                  bubbles: true,
                }),
              );
              ref.tethered = false;
              ref.chase = false;
              ref.cockpit = false;
              if (wasLocked) {
                reachedPanOutOfLock += 1;
              }
            } else if (action === 10) {
              // Remount TacticalCanvas with a brand-new NedGridAdapter and the same viewportStore!
              unmount(activeApp);
              activeHost.remove();
              activeAdapter = new NedGridAdapter();
              activeHost = document.createElement("div");
              document.body.appendChild(activeHost);
              activeApp = mount(TacticalCanvas, {
                target: activeHost,
                props: {
                  telemetryStore,
                  skgStore,
                  viewportStore,
                  adapter: activeAdapter,
                  now: () => nowMs,
                },
              });
              reachedRemount += 1;
              if (pendingFreeHashBeforeRemount && !ref.tethered) {
                reachedNorthUpThenFreeHashThenRemount += 1;
                pendingFreeHashBeforeRemount = false;
              }
            } else {
              // Store reset()
              viewportStore.reset();
              ref.selected = false;
              ref.tethered = false;
              ref.chase = false;
              ref.cockpit = false;
              ref.pitchDeg = 0;
              ref.freeBearingDeg = 0;
              ref.hasNonDefaultPose = false;
            }

            flushSync();
            vi.advanceTimersByTime(32);
            flushSync();

            const cam = activeAdapter.getCamera();
            const expectedPitchDeg = ref.cockpit
              ? COCKPIT_CAMERA_PITCH_DEG
              : ref.pitchDeg;
            expect(cam.pitchDeg).toBe(expectedPitchDeg);

            if (!ref.tethered) {
              const actualDeg = (cam.bearingRad * 180) / Math.PI;
              const deltaDeg = wrapDeg(actualDeg - ref.freeBearingDeg);
              expect(Math.abs(deltaDeg)).toBeLessThan(0.015);
            } else {
              const expectedTetherRad =
                ref.chase || ref.cockpit ? quadHeadingRad : 0;
              const deltaRad = wrapAngleSignedRad(
                cam.bearingRad - expectedTetherRad,
              );
              expect(Math.abs(deltaRad)).toBeLessThan(1e-5);
            }

            if (
              step % 12 === 0 ||
              action === 0 ||
              action === 1 ||
              action === 10
            ) {
              verifyFreshMountParity();
            }
          }
        }

        // Non-vacuous boundary-reach assertions (protocol § 3).
        expect(reachedChaseToFreeCamHash).toBeGreaterThan(0);
        expect(reachedCockpitToFreeNedHash).toBeGreaterThan(0);
        expect(reachedNorthUpThenFreeHashThenRemount).toBeGreaterThan(0);
        expect(reachedUntetherRestoresStoredBearing).toBeGreaterThan(0);
        expect(reachedBoundary180Deg).toBeGreaterThan(0);
        expect(reachedWheelSettleFree).toBeGreaterThan(0);
        expect(reachedPanOutOfLock).toBeGreaterThan(0);
        expect(reachedRemount).toBeGreaterThan(10);
      } finally {
        unmount(activeApp);
        activeHost.remove();
        skgStore.disconnect();
      }
    } finally {
      vi.useRealTimers();
    }
  });

  // spec: cop-ui / Terrain-clamped geodesy, chase and cockpit camera choreography, and shareable URL view-state handoff
  it("auto-fits initial positioned fleet once without dirtying empty URL hash, respects #ned=0,0,4,0 and manual gestures, and Show fleet untethers and round-trips wide 25 km views", () => {
    const nowMs = Date.parse("2026-12-26T12:00:00.000Z");
    const isoNow = new Date(nowMs).toISOString();
    const originLla: [number, number, number] = [37.7749, -122.4194, 15];

    const makeSkg = () => {
      const rig = new MockWebSocketRig();
      const store = createSkgStore({
        url: "ws://127.0.0.1:8080/ws/graph",
        createSocket: rig.createSocket,
        now: () => nowMs,
      });
      store.connect();
      rig.latest.serverOpen();
      return store;
    };

    const southQuad = buildVehicleStoredPayload(
      1,
      {
        "uxs.domain.kind": "quadcopter",
        "geo.location.latitude": originLla[0],
        "geo.location.longitude": originLla[1],
        "geo.location.altitude": 40.0,
        "uxs.kinematics.ned": [-70, 20, -25],
        "uxs.kinematics.headingdeg": 0,
      },
      { observedAt: isoNow, updatedAt: isoNow },
    );

    // 1. Cold boot on empty hash "": Show fleet starts disabled, initial arrival fits [-70, 20] once without dirtying URL hash, and later motion leaves camera stationary.
    {
      const skg = makeSkg();
      const viewport = createViewportStore({ skgStore: skg });
      const adapter = new NedGridAdapter();
      const synced: string[] = [];
      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: skg,
          viewportStore: viewport,
          adapter,
          now: () => nowMs,
          onSyncHash: (h: string) => synced.push(h),
        },
      });
      flushSync();

      const showFleetBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="show-fleet-btn"]',
      )!;
      expect(showFleetBtn.disabled).toBe(true);

      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: southQuad.id,
          revision: 1,
          payload: southQuad,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();

      expect(showFleetBtn.disabled).toBe(false);
      expect(adapter.getCamera().centerNed[0]).toBeCloseTo(-70, 4);
      expect(adapter.getCamera().centerNed[1]).toBeCloseTo(20, 4);
      expect(adapter.getCamera().zoomPxPerM).toBe(4);
      expect(viewport.toUrlHash()).toBe("");
      expect(synced).toHaveLength(0);

      // Subsequent vehicle motion must NOT re-trigger auto-fit.
      const anchoredOrigin = adapter.getCamera().originLla!;
      expect(anchoredOrigin).not.toBeNull();
      const movedLla = localNedToLla([180, -250, -25], anchoredOrigin)!;
      const movedQuad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": movedLla[0],
          "geo.location.longitude": movedLla[1],
          "geo.location.altitude": movedLla[2],
          "uxs.kinematics.ned": [180, -250, -25],
          "uxs.kinematics.headingdeg": 0,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: movedQuad.id,
          revision: 2,
          payload: movedQuad,
        }),
      );
      flushSync();
      expect(adapter.getCamera().centerNed[0]).toBeCloseTo(-70, 4);
      expect(adapter.getCamera().centerNed[1]).toBeCloseTo(20, 4);

      // Tether to movedQuad + add a 25 km external contact, then click Show fleet:
      // untethers (preserving selectedEntityId), zooms below 0.05 px/m to fit both endpoints, and writes settled #cam= hash.
      const contactId = "boxbotix.local.maritime.cop.contact.25km";
      const contact25KmLla = localNedToLla(
        [15_000, 20_000, 0],
        adapter.getCamera().originLla!,
      )!;
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: contactId,
          revision: 3,
          payload: {
            id: contactId,
            triples: [
              makeTriple(contactId, "cop.contact.type", "ais", {
                source: "ais",
                timestamp: isoNow,
              }),
              makeTriple(
                contactId,
                "geo.location.latitude",
                contact25KmLla[0],
                { source: "ais", timestamp: isoNow },
              ),
              makeTriple(
                contactId,
                "geo.location.longitude",
                contact25KmLla[1],
                { source: "ais", timestamp: isoNow },
              ),
            ],
            updated_at: isoNow,
          },
        }),
      );
      viewport.selectEntity(movedQuad.id);
      viewport.tetherEntity(movedQuad.id);
      flushSync();
      expect(viewport.tetheredEntityId).toBe(movedQuad.id);

      showFleetBtn.click();
      flushSync();

      expect(viewport.tetheredEntityId).toBeNull();
      expect(viewport.selectedEntityId).toBe(movedQuad.id);
      expect(adapter.getCamera().zoomPxPerM).toBeLessThan(0.05);
      expect(synced.at(-1)).toContain("cam=");
      const vehProj = adapter.project({ ned: [180, -250, -25] });
      const ctProj = adapter.project({
        lla: contact25KmLla,
        clampToGround: true,
      });
      const { widthPx, heightPx } = adapter.getViewportSize();
      for (const p of [vehProj, ctProj]) {
        expect(p.visible).toBe(true);
        expect(p.x).toBeGreaterThanOrEqual(40);
        expect(p.x).toBeLessThanOrEqual(widthPx - 40);
        expect(p.y).toBeGreaterThanOrEqual(70);
        expect(p.y).toBeLessThanOrEqual(heightPx - 40);
      }

      unmount(app);
      host.remove();
      skg.disconnect();
    }

    // 2. Explicit #ned=0,0,4,0 suppresses initial auto-fit even though cameraPose normalizes to null.
    {
      const skg = makeSkg();
      const viewport = createViewportStore({
        skgStore: skg,
        initialHash: "#ned=0,0,4,0",
      });
      const adapter = new NedGridAdapter();
      const host = document.createElement("div");
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: skg,
          viewportStore: viewport,
          adapter,
          now: () => nowMs,
        },
      });
      flushSync();
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: southQuad.id,
          revision: 1,
          payload: southQuad,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();
      expect(adapter.getCamera().centerNed).toEqual([0, 0]);
      expect(adapter.getCamera().zoomPxPerM).toBe(4);
      unmount(app);
      host.remove();
      skg.disconnect();
    }

    // 3. Elevated single aircraft [0, 0, -250] under 35 deg and 60 deg tilt stays inside usable bounds
    // across initial grid fit -> async MapLibre WebGL mount (including DEM terrain) -> Show fleet -> #cam= reload.
    for (const pitchDeg of [35, 60] as const) {
      const highQuadLla = localNedToLla(
        [0, 0, -250],
        [37.7749, -122.4194, 15],
      )!;
      const highQuad = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": highQuadLla[0],
          "geo.location.longitude": highQuadLla[1],
          "geo.location.altitude": highQuadLla[2],
          "uxs.kinematics.ned": [0, 0, -250],
          "uxs.kinematics.headingdeg": 0,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      const skg = makeSkg();
      const viewport = createViewportStore({
        skgStore: skg,
        initialHash: `#pitch=${pitchDeg}`,
      });
      const mockMap = createAnalyticalMapLibreMock({
        widthPx: 700,
        heightPx: 540,
        terrainElevationM: 90,
        demState: "loaded",
      });
      const adapter = new MapLibreAdapter({
        widthPx: 700,
        heightPx: 540,
      });
      const settledHashes: string[] = [];
      const host = document.createElement("div");
      Object.defineProperty(host, "clientWidth", { value: 700 });
      Object.defineProperty(host, "clientHeight", { value: 540 });
      document.body.appendChild(host);
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: skg,
          viewportStore: viewport,
          adapter,
          now: () => nowMs,
          onSyncHash: (h) => settledHashes.push(h),
        },
      });
      flushSync();
      adapter.setViewportSize(700, 540);

      // Initial data arrives while WebGL map is still unmounted (grid fallback active).
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: highQuad.id,
          revision: 1,
          payload: highQuad,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();

      // Now attach perspective + DEM MapLibre double and click Show fleet: point must stay visible & inside padded bounds.
      adapter.attachMap(mockMap);
      const showBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="show-fleet-btn"]',
      )!;
      showBtn.click();
      flushSync();

      const projLive = adapter.project({
        ned: [0, 0, -250],
        lla: highQuadLla,
        clampToGround: false,
      });
      expect(projLive.visible).toBe(true);
      expect(projLive.x).toBeGreaterThanOrEqual(48);
      expect(projLive.x).toBeLessThanOrEqual(700 - 48);
      expect(projLive.y).toBeGreaterThanOrEqual(76);
      expect(projLive.y).toBeLessThanOrEqual(540 - 48);
      expect(settledHashes.at(-1)).toContain("cam=");

      unmount(app);
      host.remove();
      skg.disconnect();
    }

    // 4. Delayed map attachment AFTER vehicle motion/membership change keeps initial [-70, 20] anchor stationary
    // (never jumping to moved [180, -250] or newly arrived vehicle 2, while keeping URL hash empty "").
    {
      const skg = makeSkg();
      const viewport = createViewportStore({ skgStore: skg, initialHash: "" });
      const mockMap = createAnalyticalMapLibreMock({
        widthPx: 700,
        heightPx: 540,
      });
      const adapter = new MapLibreAdapter({ widthPx: 700, heightPx: 540 });
      const settledHashes: string[] = [];
      const host = document.createElement("div");
      Object.defineProperty(host, "clientWidth", { value: 700 });
      Object.defineProperty(host, "clientHeight", { value: 540 });
      document.body.appendChild(host);
      const rafCallbacks: FrameRequestCallback[] = [];
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation((cb) => {
          rafCallbacks.push(cb);
          return rafCallbacks.length;
        });
      const stepRaf = () => {
        const batch = rafCallbacks.splice(0, rafCallbacks.length);
        for (const cb of batch) {
          cb(nowMs);
        }
        flushSync();
      };

      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: skg,
          viewportStore: viewport,
          adapter,
          now: () => nowMs,
          onSyncHash: (h) => settledHashes.push(h),
        },
      });
      flushSync();
      adapter.setViewportSize(700, 540);

      const initLla = localNedToLla([-70, 20, 0], [37.7749, -122.4194, 15])!;
      const veh1Init = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "rover",
          "geo.location.latitude": initLla[0],
          "geo.location.longitude": initLla[1],
          "geo.location.altitude": initLla[2],
          "uxs.kinematics.ned": [-70, 20, 0],
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh1Init.id,
          revision: 1,
          payload: veh1Init,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();
      expect(adapter.getCamera().centerNed[0]).toBeCloseTo(-70, 4);
      expect(adapter.getCamera().centerNed[1]).toBeCloseTo(20, 4);
      expect(adapter.getCamera().zoomPxPerM).toBe(4);

      // Vehicle 1 moves to [180, -250] and Vehicle 2 joins BEFORE MapLibre WebGL attaches!
      const movedLla = localNedToLla([180, -250, 0], [37.7749, -122.4194, 15])!;
      const veh1Moved = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "rover",
          "geo.location.latitude": movedLla[0],
          "geo.location.longitude": movedLla[1],
          "geo.location.altitude": movedLla[2],
          "uxs.kinematics.ned": [180, -250, 0],
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      const veh2Lla = localNedToLla([420, 310, 0], [37.7749, -122.4194, 15])!;
      const veh2 = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "rover",
          "geo.location.latitude": veh2Lla[0],
          "geo.location.longitude": veh2Lla[1],
          "geo.location.altitude": veh2Lla[2],
          "uxs.kinematics.ned": [420, 310, 0],
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh1Moved.id,
          revision: 2,
          payload: veh1Moved,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: veh2.id,
          revision: 3,
          payload: veh2,
        }),
      );
      flushSync();

      // Now attach MapLibre WebGL and step RAF: camera MUST stay anchored at [-70, 20], 4 px/m with empty hash!
      adapter.attachMap(mockMap);
      stepRaf();
      expect(adapter.getCamera().centerNed[0]).toBeCloseTo(-70, 4);
      expect(adapter.getCamera().centerNed[1]).toBeCloseTo(20, 4);
      expect(adapter.getCamera().zoomPxPerM).toBe(4);
      expect(settledHashes).toEqual([]);
      expect(viewport.toUrlHash()).toBe("");

      rafSpy.mockRestore();
      unmount(app);
      host.remove();
      skg.disconnect();
    }

    // 5. Delayed DEM terrain tile load (origin [37.7749, -122.4194, 515], NED [5000, 0, -100], terrain 100 m, loading -> loaded)
    // revalidates original fit anchors on BOTH automatic fit and Show fleet at 35° and 60° tilt, settles Show fleet #cam= reload,
    // and cancels if user/director camera intent or explicit incoming #cam= hash is active!
    const demManifest: HostTilesManifest = {
      pmtiles: [
        {
          id: "dem",
          name: "dem",
          url: "/tiles/dem.pmtiles",
          kind: "raster-dem",
          tile_type: "png",
          bundled: false,
          size_bytes: 512,
          min_zoom: 0,
          max_zoom: 4,
        },
      ],
      ogc_sources: [],
    };
    const demOrigin: [number, number, number] = [37.7749, -122.4194, 515];
    const originAnchorLla = demOrigin;
    const farAirNed: [number, number, number] = [5000, 0, -100];
    const farAirLla = localNedToLla(farAirNed, demOrigin)!;

    for (const pitchDeg of [35, 60] as const) {
      for (const singleVehicleOnly of [true, false] as const) {
        for (const mode of [
          "autofit",
          "show-fleet",
          "director-cancel",
        ] as const) {
          if (!singleVehicleOnly && mode === "director-cancel") {
            continue;
          }
          const skg = makeSkg();
          const viewport = createViewportStore({
            skgStore: skg,
            initialHash: `#pitch=${pitchDeg}`,
          });
          const mockMap = createAnalyticalMapLibreMock({
            widthPx: 700,
            heightPx: 540,
            terrainElevationM: 100,
            demState: "loading",
          });
          const adapter = new MapLibreAdapter({
            widthPx: 700,
            heightPx: 540,
            map: mockMap,
          });
          adapter.applyManifest(demManifest, null, "http://127.0.0.1:8080");
          const settledHashes: string[] = [];
          const host = document.createElement("div");
          Object.defineProperty(host, "clientWidth", { value: 700 });
          Object.defineProperty(host, "clientHeight", { value: 540 });
          document.body.appendChild(host);
          const rafCallbacks: FrameRequestCallback[] = [];
          const rafSpy = vi
            .spyOn(window, "requestAnimationFrame")
            .mockImplementation((cb) => {
              rafCallbacks.push(cb);
              return rafCallbacks.length;
            });
          const stepRaf = () => {
            const batch = rafCallbacks.splice(0, rafCallbacks.length);
            for (const cb of batch) {
              cb(nowMs);
            }
            flushSync();
          };

          const app = mount(TacticalCanvas, {
            target: host,
            props: {
              telemetryStore: createTelemetryStore(),
              skgStore: skg,
              viewportStore: viewport,
              adapter,
              now: () => nowMs,
              onSyncHash: (h) => settledHashes.push(h),
            },
          });
          flushSync();
          adapter.setViewportSize(700, 540);

          if (!singleVehicleOnly) {
            const anchorRover = buildVehicleStoredPayload(
              1,
              {
                "uxs.domain.kind": "rover",
                "geo.location.latitude": originAnchorLla[0],
                "geo.location.longitude": originAnchorLla[1],
                "geo.location.altitude": originAnchorLla[2],
                "uxs.kinematics.ned": [0, 0, 0],
              },
              { observedAt: isoNow, updatedAt: isoNow },
            );
            skg.ingestRawFrame(
              JSON.stringify({
                type: "put",
                bucket: "ENTITY_STATES",
                key: anchorRover.id,
                revision: 1,
                payload: anchorRover,
              }),
            );
          }
          const farQuad = buildVehicleStoredPayload(
            2,
            {
              "uxs.domain.kind": "quadcopter",
              "geo.location.latitude": farAirLla[0],
              "geo.location.longitude": farAirLla[1],
              "geo.location.altitude": farAirLla[2],
              "uxs.kinematics.ned": farAirNed,
            },
            { observedAt: isoNow, updatedAt: isoNow },
          );
          skg.ingestRawFrame(
            JSON.stringify({
              type: "put",
              bucket: "ENTITY_STATES",
              key: farQuad.id,
              revision: 2,
              payload: farQuad,
            }),
          );
          skg.ingestRawFrame(
            JSON.stringify({
              type: "synced",
              bucket: "ENTITY_STATES",
              revision: 2,
            }),
          );
          flushSync();

          // Confirm DEM query is null while tile is loading.
          expect(
            adapter.queryTerrainElevationM({
              ned: farAirNed,
              lla: farAirLla,
              clampToGround: false,
            }),
          ).toBeNull();

          if (mode === "show-fleet") {
            host
              .querySelector<HTMLButtonElement>(
                '[data-testid="show-fleet-btn"]',
              )!
              .click();
            flushSync();
          } else if (mode === "director-cancel") {
            viewport.setCameraPose({
              latDeg: demOrigin[0],
              lonDeg: demOrigin[1],
              zoomPxPerM: 2,
              bearingDeg: 0,
            });
            flushSync();
          }

          const camBeforeDem = adapter.getCamera();

          // DEM tile finishes loading (null -> 100 m)!
          mockMap.demState = "loaded";
          expect(
            adapter.queryTerrainElevationM({
              ned: farAirNed,
              lla: farAirLla,
              clampToGround: false,
            }),
          ).toBe(100);
          stepRaf();

          if (mode === "director-cancel") {
            // Explicit director/user camera intent cancelled pending fit verification!
            expect(adapter.getCamera().zoomPxPerM).toBeCloseTo(
              camBeforeDem.zoomPxPerM,
              6,
            );
          } else {
            const projAfterDem = adapter.project({
              ned: farAirNed,
              lla: farAirLla,
              clampToGround: false,
            });
            expect(projAfterDem.visible).toBe(true);
            expect(projAfterDem.x).toBeGreaterThanOrEqual(48);
            expect(projAfterDem.x).toBeLessThanOrEqual(700 - 48);
            expect(projAfterDem.y).toBeGreaterThanOrEqual(76);
            expect(projAfterDem.y).toBeLessThanOrEqual(540 - 48);

            if (mode === "autofit") {
              expect(settledHashes).toEqual([]);
              expect(viewport.toUrlHash()).toBe(`#pitch=${pitchDeg}`);
            } else {
              const finalHash = settledHashes.at(-1)!;
              expect(finalHash).toContain("cam=");
              // Reload settled #cam= URL in a fresh ViewportStore + loaded-DEM MapLibreAdapter:
              // must preserve explicit camera (no rewrite) AND project farQuad inside bounds!
              const reloadVp = createViewportStore({
                skgStore: skg,
                initialHash: finalHash,
              });
              expect(reloadVp.hasExplicitCamera).toBe(true);
              const reloadMap = createAnalyticalMapLibreMock({
                widthPx: 700,
                heightPx: 540,
                terrainElevationM: 100,
                demState: "loaded",
              });
              const reloadAdapter = new MapLibreAdapter({
                widthPx: 700,
                heightPx: 540,
                map: reloadMap,
                originLla: demOrigin,
                pitchDeg,
              });
              reloadAdapter.applyManifest(
                demManifest,
                null,
                "http://127.0.0.1:8080",
              );
              const reloadNed = llaToLocalNed(
                [
                  reloadVp.cameraPose!.latDeg!,
                  reloadVp.cameraPose!.lonDeg!,
                  demOrigin[2],
                ],
                demOrigin,
              )!;
              reloadAdapter.setCamera({
                centerNed: [reloadNed[0], reloadNed[1]],
                zoomPxPerM: reloadVp.cameraPose!.zoomPxPerM,
                pitchDeg,
              });
              const reloadProj = reloadAdapter.project({
                ned: farAirNed,
                lla: farAirLla,
                clampToGround: false,
              });
              expect(reloadProj.visible).toBe(true);
              expect(reloadProj.x).toBeGreaterThanOrEqual(48);
              expect(reloadProj.x).toBeLessThanOrEqual(700 - 48);
              expect(reloadProj.y).toBeGreaterThanOrEqual(76);
              expect(reloadProj.y).toBeLessThanOrEqual(540 - 48);
            }
          }

          rafSpy.mockRestore();
          unmount(app);
          host.remove();
          skg.disconnect();
        }
      }
    }

    // 6. Mixed-height 1024x768 desktop reload (502x678 with Roster+Inspector open and deltas +196/-114 -> reload into 698x575 with Roster closed):
    // pitch 60°, bearing 0°, origin [37.7749, -122.4194, 515], DEM 400 m, Quadcopter NED [5000, 0, -150] and ground-clamped Rover NED [5225, 0, 115].
    // Exercises BOTH DEM already loaded before clicking Show fleet AND DEM arriving after clicking Show fleet, asserting BOTH points inside bounds after reload at 698x575,
    // plus confirming a view that still passes doesFleetCameraFit at both heights does not move when DEM finishes loading!
    const mixedOrigin: [number, number, number] = [37.7749, -122.4194, 515];
    const mixedQuadNed: [number, number, number] = [5000, 0, -150];
    const mixedQuadLla = localNedToLla(mixedQuadNed, mixedOrigin)!;
    const mixedRoverNed: [number, number, number] = [5225, 0, 115];
    const mixedRoverLla = localNedToLla(mixedRoverNed, mixedOrigin)!;

    for (const initialDemState of ["loaded", "loading"] as const) {
      const skg = makeSkg();
      const viewport = createViewportStore({
        skgStore: skg,
        initialHash: "#pitch=60",
      });
      const mockMap = createAnalyticalMapLibreMock({
        widthPx: 502,
        heightPx: 678,
        terrainElevationM: 400,
        demState: initialDemState,
      });
      const adapter = new MapLibreAdapter({
        widthPx: 502,
        heightPx: 678,
        map: mockMap,
      });
      adapter.applyManifest(demManifest, null, "http://127.0.0.1:8080");
      const settledHashes: string[] = [];
      const host = document.createElement("div");
      Object.defineProperty(host, "clientWidth", { value: 502 });
      Object.defineProperty(host, "clientHeight", { value: 678 });
      document.body.appendChild(host);
      const rafCallbacks: FrameRequestCallback[] = [];
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation((cb) => {
          rafCallbacks.push(cb);
          return rafCallbacks.length;
        });
      const stepRaf = () => {
        const batch = rafCallbacks.splice(0, rafCallbacks.length);
        for (const cb of batch) {
          cb(nowMs);
        }
        flushSync();
      };

      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: skg,
          viewportStore: viewport,
          adapter,
          now: () => nowMs,
          freshLoadWidthDeltaPx: 196,
          freshLoadHeightDeltaPx: -114,
          onSyncHash: (h) => settledHashes.push(h),
        },
      });
      flushSync();
      adapter.setViewportSize(502, 678);

      const anchorOriginVeh = buildVehicleStoredPayload(
        1,
        {
          "uxs.domain.kind": "rover",
          "geo.location.latitude": mixedRoverLla[0],
          "geo.location.longitude": mixedRoverLla[1],
          "geo.location.altitude": mixedRoverLla[2],
          "uxs.kinematics.ned": mixedRoverNed,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      const elevatedQuadVeh = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": mixedQuadLla[0],
          "geo.location.longitude": mixedQuadLla[1],
          "geo.location.altitude": mixedQuadLla[2],
          "uxs.kinematics.ned": mixedQuadNed,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: anchorOriginVeh.id,
          revision: 1,
          payload: anchorOriginVeh,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: elevatedQuadVeh.id,
          revision: 2,
          payload: elevatedQuadVeh,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 2,
        }),
      );
      flushSync();

      host
        .querySelector<HTMLButtonElement>('[data-testid="show-fleet-btn"]')!
        .click();
      flushSync();

      if (initialDemState === "loading") {
        mockMap.demState = "loaded";
        stepRaf();
      }

      const emittedHash = settledHashes.at(-1)!;
      expect(emittedHash).toContain("pitch=60");
      expect(emittedHash).toContain("cam=");

      // Restore emitted hash into fresh 698x575 canvas (Roster closed by default) with 400 m DEM loaded!
      const reloadVp = createViewportStore({
        skgStore: skg,
        initialHash: emittedHash,
      });
      expect(reloadVp.hasExplicitCamera).toBe(true);
      const reloadMap = createAnalyticalMapLibreMock({
        widthPx: 698,
        heightPx: 575,
        terrainElevationM: 400,
        demState: "loaded",
      });
      const reloadAdapter = new MapLibreAdapter({
        widthPx: 698,
        heightPx: 575,
        map: reloadMap,
      });
      reloadAdapter.applyManifest(demManifest, null, "http://127.0.0.1:8080");
      const reloadHost = document.createElement("div");
      Object.defineProperty(reloadHost, "clientWidth", { value: 698 });
      Object.defineProperty(reloadHost, "clientHeight", { value: 575 });
      document.body.appendChild(reloadHost);
      const reloadHashes: string[] = [];
      const reloadApp = mount(TacticalCanvas, {
        target: reloadHost,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: skg,
          viewportStore: reloadVp,
          adapter: reloadAdapter,
          now: () => nowMs,
          onSyncHash: (h) => reloadHashes.push(h),
        },
      });
      flushSync();
      reloadAdapter.setViewportSize(698, 575);
      stepRaf();

      expect(reloadHashes).toEqual([]);
      expect(reloadVp.toUrlHash()).toBe(emittedHash);

      const reloadQuadProj = reloadAdapter.project({
        ned: mixedQuadNed,
        lla: mixedQuadLla,
        clampToGround: false,
      });
      const reloadRoverProj = reloadAdapter.project({
        ned: mixedRoverNed,
        lla: mixedRoverLla,
        clampToGround: true,
      });
      for (const proj of [reloadQuadProj, reloadRoverProj]) {
        expect(proj.visible).toBe(true);
        expect(proj.x).toBeGreaterThanOrEqual(48 - 0.5);
        expect(proj.x).toBeLessThanOrEqual(698 - 48 + 0.5);
        expect(proj.y).toBeGreaterThanOrEqual(76 - 0.5);
        expect(proj.y).toBeLessThanOrEqual(575 - 48 + 0.5);
      }

      unmount(reloadApp);
      reloadHost.remove();
      rafSpy.mockRestore();
      unmount(app);
      host.remove();
      skg.disconnect();
    }

    // 7. A view that still passes doesFleetCameraFit at both current (502x678) and fresh-load (502x564) heights
    // MUST NOT move when delayed DEM terrain finishes loading!
    {
      const skg = makeSkg();
      const viewport = createViewportStore({
        skgStore: skg,
        initialHash: "#pitch=60",
      });
      const mockMap = createAnalyticalMapLibreMock({
        widthPx: 502,
        heightPx: 678,
        terrainElevationM: 515,
        demState: "loading",
      });
      const adapter = new MapLibreAdapter({
        widthPx: 502,
        heightPx: 678,
        map: mockMap,
      });
      adapter.applyManifest(demManifest, null, "http://127.0.0.1:8080");
      const settledHashes: string[] = [];
      const host = document.createElement("div");
      Object.defineProperty(host, "clientWidth", { value: 502 });
      Object.defineProperty(host, "clientHeight", { value: 678 });
      document.body.appendChild(host);
      const rafCallbacks: FrameRequestCallback[] = [];
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation((cb) => {
          rafCallbacks.push(cb);
          return rafCallbacks.length;
        });
      const stepRaf = () => {
        const batch = rafCallbacks.splice(0, rafCallbacks.length);
        for (const cb of batch) {
          cb(nowMs);
        }
        flushSync();
      };
      const app = mount(TacticalCanvas, {
        target: host,
        props: {
          telemetryStore: createTelemetryStore(),
          skgStore: skg,
          viewportStore: viewport,
          adapter,
          now: () => nowMs,
          freshLoadWidthDeltaPx: 196,
          freshLoadHeightDeltaPx: -114,
          onSyncHash: (h) => settledHashes.push(h),
        },
      });
      flushSync();
      adapter.setViewportSize(502, 678);

      const singleQuad = buildVehicleStoredPayload(
        2,
        {
          "uxs.domain.kind": "quadcopter",
          "geo.location.latitude": mixedQuadLla[0],
          "geo.location.longitude": mixedQuadLla[1],
          "geo.location.altitude": mixedQuadLla[2],
          "uxs.kinematics.ned": mixedQuadNed,
        },
        { observedAt: isoNow, updatedAt: isoNow },
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "put",
          bucket: "ENTITY_STATES",
          key: singleQuad.id,
          revision: 1,
          payload: singleQuad,
        }),
      );
      skg.ingestRawFrame(
        JSON.stringify({
          type: "synced",
          bucket: "ENTITY_STATES",
          revision: 1,
        }),
      );
      flushSync();

      host
        .querySelector<HTMLButtonElement>('[data-testid="show-fleet-btn"]')!
        .click();
      flushSync();
      const camBeforeLoad = adapter.getCamera();
      const hashCountBeforeLoad = settledHashes.length;
      expect(hashCountBeforeLoad).toBe(1);

      mockMap.demState = "loaded";
      stepRaf();

      const camAfterLoad = adapter.getCamera();
      expect(camAfterLoad.centerNed[0]).toBe(camBeforeLoad.centerNed[0]);
      expect(camAfterLoad.centerNed[1]).toBe(camBeforeLoad.centerNed[1]);
      expect(camAfterLoad.zoomPxPerM).toBe(camBeforeLoad.zoomPxPerM);
      expect(settledHashes).toHaveLength(hashCountBeforeLoad);

      rafSpy.mockRestore();
      unmount(app);
      host.remove();
      skg.disconnect();
    }
  });
});
