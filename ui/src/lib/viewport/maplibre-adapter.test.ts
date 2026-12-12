// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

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
}): MapLibreMapLike & {
  center: [number, number];
  zoom: number;
  bearingDeg: number;
  pitchDeg: number;
  removed: boolean;
  styleCount: number;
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

  const mock = {
    center: [0, 0] as [number, number],
    zoom: 15,
    bearingDeg: 0,
    pitchDeg: 0,
    removed: false,
    styleCount: 0,
    jumpTo(patch: {
      center?: [number, number];
      zoom?: number;
      bearing?: number;
      pitch?: number;
    }) {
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
    setStyle() {
      mock.styleCount += 1;
    },
    queryTerrainElevation() {
      return options?.terrainElevationM ?? null;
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
});
