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
} from "../stores/test-helpers";
import { createViewportStore } from "../stores/viewport.svelte";
import {
  MapLibreAdapter,
  type MapLibreMapLike,
  type TerrainDemSampleState,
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
function buildTestPMTilesV3Bytes(): Uint8Array {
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
      const dxWorld = (lonToMercX(lon) - lonToMercX(mock.center[0])) * worldPx;
      const dyWorld = (latToMercY(lat) - latToMercY(mock.center[1])) * worldPx;
      const bRad = mock.bearingDeg * degToRad;
      const cosB = Math.cos(bRad);
      const sinB = Math.sin(bRad);
      // North is -dyWorld, East is +dxWorld
      const northPx = -dyWorld;
      const eastPx = dxWorld;
      const upPx = northPx * cosB + eastPx * sinB;
      const rightPx = -northPx * sinB + eastPx * cosB;
      const cosP = Math.cos(mock.pitchDeg * degToRad);
      return {
        x: widthPx * 0.5 + rightPx,
        y: heightPx * 0.5 - upPx * cosP,
      };
    },
    unproject([x, y]: [number, number]) {
      const worldPx = 512 * Math.pow(2, mock.zoom);
      const cosP = Math.max(Math.cos(mock.pitchDeg * degToRad), 0.25);
      const rightPx = x - widthPx * 0.5;
      const upPx = (heightPx * 0.5 - y) / cosP;
      const bRad = mock.bearingDeg * degToRad;
      const cosB = Math.cos(bRad);
      const sinB = Math.sin(bRad);
      const northPx = upPx * cosB - rightPx * sinB;
      const eastPx = upPx * sinB + rightPx * cosB;
      const mx = lonToMercX(mock.center[0]) + eastPx / worldPx;
      const my = latToMercY(mock.center[1]) - northPx / worldPx;
      return { lng: mercXToLon(mx), lat: mercYToLat(my) };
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
          crs: "EPSG:3857",
          tile_matrix_set: "WebMercatorQuad",
          layers: "roads",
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
    const obliqueBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="oblique-pitch-btn"]',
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

    // 35° Oblique button exits cockpit lock into 35° oblique tilt.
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
          crs: "EPSG:3857",
          tile_matrix_set: "WebMercatorQuad",
          layers: "roads",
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
});
