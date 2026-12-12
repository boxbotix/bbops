// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

import type {
  GeoJSONSourceSpecification,
  LayerSpecification,
  SourceSpecification,
  StyleSpecification,
} from "maplibre-gl";
import { isFiniteNumber, isValidLatLon } from "../uxs";

export interface PMTilesManifestDescriptor {
  readonly id: string;
  readonly name: string;
  readonly url: string;
  readonly kind: "vector" | "raster" | "raster-dem";
  readonly tile_type: string;
  readonly bundled: boolean;
  readonly size_bytes: number;
  readonly min_zoom: number;
  readonly max_zoom: number;
  readonly vector_layers?: readonly string[];
  readonly layers?: readonly string[];
}

export type OgcEdgeProtocol = "ogc-tiles" | "wmts" | "wms" | "ogc-features";

export interface OgcSourceDescriptor {
  readonly id: string;
  readonly name?: string;
  readonly protocol: OgcEdgeProtocol;
  readonly kind?: "vector" | "raster" | "raster-dem" | "geojson";
  readonly urlTemplate?: string;
  readonly proxy_url?: string;
  readonly tile_url_template?: string;
  readonly crs?: string;
  readonly tile_matrix_set?: string;
  readonly layers?: string;
  readonly vector_layers?: readonly string[];
  readonly format?: string;
  readonly encoding?: "terrarium" | "mapbox" | "mvt" | "mlt";
  readonly attribution?: string;
  readonly min_zoom?: number;
  readonly max_zoom?: number;
  readonly data?: GeoJsonObjectLike;
}

export interface HostTilesManifest {
  readonly pmtiles: readonly PMTilesManifestDescriptor[];
  readonly ogc_sources: readonly OgcSourceDescriptor[];
}

export interface GeoJsonObjectLike {
  readonly type: string;
  readonly crs?: {
    readonly type?: string;
    readonly properties?: { readonly name?: string };
  };
  readonly id?: string | number;
  readonly properties?: Readonly<Record<string, unknown>> | null;
  readonly geometry?: {
    readonly type: string;
    readonly coordinates: unknown;
  } | null;
  readonly features?: readonly GeoJsonObjectLike[];
}

export type CsApiFootprintKind =
  "system" | "deployment" | "sampling-feature" | "feature";

export interface NormalizedFootprintFeature {
  readonly id: string;
  readonly kind: CsApiFootprintKind;
  readonly pointsLla: ReadonlyArray<readonly [number, number, number | null]>;
}

export class UnsupportedOgcCrsError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "UnsupportedOgcCrsError";
  }
}

const VALID_SOURCE_ID_RE = /^[a-z0-9][a-z0-9._-]{0,63}$/i;
const VALID_PUBLIC_LAYER_ID_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/;

export function isValidPublicLayerId(id: string): boolean {
  return (
    typeof id === "string" && VALID_PUBLIC_LAYER_ID_RE.test(id) && id !== "none"
  );
}

function deduplicateExactNonEmptyStrings(items: readonly unknown[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const item of items) {
    if (typeof item === "string" && item.length > 0 && !seen.has(item)) {
      seen.add(item);
      out.push(item);
    }
  }
  return out;
}

function assertValidSourceId(id: string): string {
  const trimmed = typeof id === "string" ? id.trim() : "";
  if (!VALID_SOURCE_ID_RE.test(trimmed) || trimmed.toLowerCase() === "none") {
    throw new Error(`Invalid OGC/map source id "${id}"`);
  }
  return trimmed;
}

/**
 * Normalizes any raw filename stem or manifest layer identifier into a lowercase,
 * non-reserved slug `[a-z0-9][a-z0-9_-]{0,55}` matching the Go host's
 * `CanonicalizeLayerSlug` across MapLibre styles, Svelte keyed toolbars, and `#maplayers=...` URLs.
 */
export function canonicalizeManifestLayerSlug(raw: string): string {
  const lower = typeof raw === "string" ? raw.trim().toLowerCase() : "";
  let out = "";
  let lastDash = false;
  for (let i = 0; i < lower.length; i += 1) {
    const c = lower[i]!;
    const code = c.charCodeAt(0);
    const isAlphaNum =
      (code >= 97 && code <= 122) || (code >= 48 && code <= 57);
    if (isAlphaNum) {
      out += c;
      lastDash = false;
    } else if (c === "_") {
      if (out.length > 0) {
        out += "_";
        lastDash = false;
      }
    } else if (out.length > 0 && !lastDash) {
      out += "-";
      lastDash = true;
    }
  }
  out = out.replace(/[-_]+$/g, "");
  if (out.length > 56) {
    out = out.slice(0, 56).replace(/[-_]+$/g, "");
  }
  if (out.length === 0) {
    return "layer";
  }
  if (out === "none") {
    return "layer-none";
  }
  return out;
}

export function allocateUniqueManifestLayerId(
  rawStem: string,
  used: Set<string>,
): string {
  const base = canonicalizeManifestLayerSlug(rawStem);
  if (!used.has(base)) {
    used.add(base);
    return base;
  }
  for (let suffix = 2; ; suffix += 1) {
    const candidate = `${base}-${suffix}`;
    if (!used.has(candidate)) {
      used.add(candidate);
      return candidate;
    }
  }
}

/**
 * Translates an OGC CRS84 coordinate tuple `[lonDeg, latDeg, altEllipsoidM?]`
 * into bbops `[latDeg, lonDeg, altM | null]`. Never mutates SKG or telemetry stores.
 */
export function crs84ToLla(
  crs84: readonly number[],
): [number, number, number | null] | null {
  if (!Array.isArray(crs84) || crs84.length < 2) {
    return null;
  }
  const lonDeg = crs84[0];
  const latDeg = crs84[1];
  if (!isValidLatLon(latDeg, lonDeg)) {
    return null;
  }
  if (crs84.length >= 3 && crs84[2] !== undefined && crs84[2] !== null) {
    if (!isFiniteNumber(crs84[2])) {
      return null;
    }
    return [latDeg, lonDeg, crs84[2]];
  }
  return [latDeg, lonDeg, null];
}

/**
 * Inverse of crs84ToLla: translates `[latDeg, lonDeg, altM | null]` into OGC CRS84 `[lonDeg, latDeg, alt?]`.
 */
export function llaToCrs84(
  lla: readonly [number, number, number | null],
): [number, number] | [number, number, number] | null {
  if (!Array.isArray(lla) || lla.length < 2) {
    return null;
  }
  const [latDeg, lonDeg, altM] = lla;
  if (!isValidLatLon(latDeg, lonDeg)) {
    return null;
  }
  if (altM !== null && altM !== undefined) {
    if (!isFiniteNumber(altM)) {
      return null;
    }
    return [lonDeg, latDeg, altM];
  }
  return [lonDeg, latDeg];
}

export type SupportedWebMercatorTileMatrixSet =
  "WebMercatorQuad" | "GoogleMapsCompatible" | "EPSG:3857";

/**
 * Validates tile-matrix and CRS identifiers for OGC API - Tiles and WMTS at the viewport boundary,
 * preserving the configured WebMercator matrix identifier while rejecting WorldCRS84Quad / EPSG:4326.
 */
export function validateWebMercatorTileMatrix(
  tileMatrixSet?: string,
  crs?: string,
): {
  readonly tileMatrixSet: SupportedWebMercatorTileMatrixSet;
  readonly crs: "EPSG:3857";
} {
  const tms = (tileMatrixSet ?? "").trim();
  const rawCrs = (crs ?? "").trim();

  // shortcut: reject WorldCRS84Quad (EPSG:4326)-only WMTS/Tiles at the viewport boundary, add edge raster reprojection only if an operator supplies an endpoint lacking EPSG:3857 and WMS {bbox-epsg-3857}
  let effectiveTms: SupportedWebMercatorTileMatrixSet = "WebMercatorQuad";
  switch (tms.toLowerCase()) {
    case "":
    case "webmercatorquad":
    case "http://www.opengis.net/def/tilematrixset/ogc/1.0/webmercatorquad":
      effectiveTms = "WebMercatorQuad";
      break;
    case "googlemapscompatible":
    case "urn:ogc:def:wkss:ogc:1.0:googlemapscompatible":
      effectiveTms = "GoogleMapsCompatible";
      break;
    case "epsg:3857":
      effectiveTms = "EPSG:3857";
      break;
    default:
      throw new UnsupportedOgcCrsError(
        `Unsupported OGC tileMatrixSet "${tms}"; WebMercatorQuad (EPSG:3857) or WMS {bbox-epsg-3857} is required`,
      );
  }

  const allowedCrs = new Set([
    "",
    "epsg:3857",
    "urn:ogc:def:crs:epsg::3857",
    "http://www.opengis.net/def/crs/epsg/0/3857",
  ]);
  if (!allowedCrs.has(rawCrs.toLowerCase())) {
    throw new UnsupportedOgcCrsError(
      `Unsupported OGC tile CRS "${rawCrs}"; EPSG:3857 (WebMercatorQuad) is required`,
    );
  }

  return { tileMatrixSet: effectiveTms, crs: "EPSG:3857" };
}

export function validateWmsCrs(crs?: string): "EPSG:3857" {
  const rawCrs = (crs ?? "").trim();
  const allowed = new Set([
    "",
    "epsg:3857",
    "urn:ogc:def:crs:epsg::3857",
    "http://www.opengis.net/def/crs/epsg/0/3857",
  ]);
  if (!allowed.has(rawCrs.toLowerCase())) {
    throw new UnsupportedOgcCrsError(
      `Unsupported OGC WMS CRS "${rawCrs}"; EPSG:3857 ({bbox-epsg-3857}) is required`,
    );
  }
  return "EPSG:3857";
}

export function validateCrs84GeoJsonCrs(crsName?: string): "CRS84" {
  const raw = (crsName ?? "").trim();
  const allowed = new Set([
    "",
    "crs84",
    "ogc:crs84",
    "epsg:4326",
    "urn:ogc:def:crs:ogc:1.3:crs84",
    "http://www.opengis.net/def/crs/ogc/1.3/crs84",
  ]);
  if (!allowed.has(raw.toLowerCase())) {
    throw new UnsupportedOgcCrsError(
      `Unsupported GeoJSON CRS "${raw}"; OGC CRS84 ([lon, lat, altEllipsoid]) is required`,
    );
  }
  return "CRS84";
}

function classifyCsApiFeatureKind(
  props: Readonly<Record<string, unknown>> | null | undefined,
): CsApiFootprintKind {
  const rawType = String(
    props?.featureType ?? props?.type ?? props?.csapiType ?? "",
  ).toLowerCase();
  if (rawType.includes("system")) return "system";
  if (rawType.includes("deployment")) return "deployment";
  if (
    rawType.includes("sampling") ||
    rawType.includes("frustum") ||
    rawType.includes("sector") ||
    rawType.includes("viewshed")
  ) {
    return "sampling-feature";
  }
  return "feature";
}

function collectCoordinatesAsLla(
  geomType: string,
  coords: unknown,
  out: Array<readonly [number, number, number | null]>,
): void {
  if (!Array.isArray(coords)) {
    return;
  }
  if (geomType === "Point") {
    const lla = crs84ToLla(coords as number[]);
    if (lla) out.push(lla);
    return;
  }
  if (geomType === "LineString" || geomType === "MultiPoint") {
    for (const pt of coords) {
      if (Array.isArray(pt)) {
        const lla = crs84ToLla(pt as number[]);
        if (lla) out.push(lla);
      }
    }
    return;
  }
  if (geomType === "Polygon" || geomType === "MultiLineString") {
    for (const ring of coords) {
      if (Array.isArray(ring)) {
        for (const pt of ring) {
          if (Array.isArray(pt)) {
            const lla = crs84ToLla(pt as number[]);
            if (lla) out.push(lla);
          }
        }
      }
    }
    return;
  }
  if (geomType === "MultiPolygon") {
    for (const poly of coords) {
      if (Array.isArray(poly)) {
        collectCoordinatesAsLla("Polygon", poly, out);
      }
    }
  }
}

/**
 * Extracts and validates OGC API - Features & OGC CS API Part 1 GeoJSON
 * (`Systems`, `Deployments`, and `SamplingFeatures` viewing-frustum / viewing-sector
 * footprints), translating OGC CRS84 `[lon, lat, altEllipsoid]` into `[lat, lon, altM]`.
 */
export function parseOgcCrs84Footprints(
  doc: GeoJsonObjectLike,
): NormalizedFootprintFeature[] {
  if (!doc || typeof doc !== "object") {
    throw new Error("Invalid GeoJSON document");
  }
  validateCrs84GeoJsonCrs(doc.crs?.properties?.name);

  const features: readonly GeoJsonObjectLike[] =
    doc.type === "FeatureCollection" && Array.isArray(doc.features)
      ? doc.features
      : doc.type === "Feature"
        ? [doc]
        : [];

  const normalized: NormalizedFootprintFeature[] = [];
  for (let i = 0; i < features.length; i += 1) {
    const feat = features[i]!;
    validateCrs84GeoJsonCrs(feat.crs?.properties?.name);
    const geom = feat.geometry;
    if (!geom || typeof geom.type !== "string") {
      continue;
    }
    const pts: Array<readonly [number, number, number | null]> = [];
    collectCoordinatesAsLla(geom.type, geom.coordinates, pts);
    if (pts.length === 0) {
      continue;
    }
    const rawId =
      feat.id !== undefined && feat.id !== null
        ? String(feat.id)
        : typeof feat.properties?.uid === "string"
          ? feat.properties.uid
          : `feature-${i}`;
    normalized.push({
      id: rawId,
      kind: classifyCsApiFeatureKind(feat.properties),
      pointsLla: pts,
    });
  }
  return normalized;
}

export interface BuiltMapLibreSource {
  readonly sourceId: string;
  readonly source: SourceSpecification;
  readonly layers: LayerSpecification[];
  readonly isTerrainDem: boolean;
}

function buildCustomVectorStyleLayers(
  sourceId: string,
  sourceLayers: readonly string[],
): LayerSpecification[] {
  const out: LayerSpecification[] = [];
  for (let idx = 0; idx < sourceLayers.length; idx += 1) {
    const sourceLayer = sourceLayers[idx]!;
    const layerSlug = `${sourceId}-v${idx}-${canonicalizeManifestLayerSlug(sourceLayer)}`;
    out.push(
      {
        id: `${layerSlug}-fill`,
        type: "fill",
        source: sourceId,
        "source-layer": sourceLayer,
        filter: ["==", ["geometry-type"], "Polygon"],
        paint: {
          "fill-color": "#162338",
          "fill-opacity": 0.42,
        },
      },
      {
        id: `${layerSlug}-line`,
        type: "line",
        source: sourceId,
        "source-layer": sourceLayer,
        paint: {
          "line-color": "#3b82f6",
          "line-width": 1.3,
          "line-opacity": 0.72,
        },
      },
      {
        id: `${layerSlug}-point`,
        type: "circle",
        source: sourceId,
        "source-layer": sourceLayer,
        filter: ["==", ["geometry-type"], "Point"],
        paint: {
          "circle-color": "#60a5fa",
          "circle-radius": 3.5,
          "circle-opacity": 0.78,
        },
      },
    );
  }
  return out;
}

function validateOgcMediaAndEncoding(
  desc: OgcSourceDescriptor,
  id: string,
  kind: "vector" | "raster" | "raster-dem",
): {
  readonly rawEnc: string;
  readonly rawFormat: string;
  readonly lowerFormat: string;
} {
  const rawEnc = (desc.encoding ?? "").trim().toLowerCase();
  const rawFormat = (desc.format ?? "").trim();
  const lowerFormat = (rawFormat.split(";")[0] ?? "").trim().toLowerCase();

  if (kind === "vector") {
    if (rawEnc !== "" && rawEnc !== "mvt" && rawEnc !== "mlt") {
      throw new Error(
        `OGC vector source "${id}" has unsupported encoding "${desc.encoding}" (want "mvt" or "mlt")`,
      );
    }
    if (
      lowerFormat !== "" &&
      lowerFormat !== "application/vnd.mapbox-vector-tile" &&
      lowerFormat !== "application/vnd.maplibre-tile" &&
      lowerFormat !== "application/x-protobuf" &&
      lowerFormat !== "application/protobuf" &&
      lowerFormat !== "application/octet-stream"
    ) {
      throw new Error(
        `OGC vector source "${id}" has incompatible format "${rawFormat}"`,
      );
    }
    if (
      rawEnc === "mlt" &&
      lowerFormat === "application/vnd.mapbox-vector-tile"
    ) {
      throw new Error(
        `OGC vector source "${id}" has conflicting encoding "mlt" and MVT format "${rawFormat}"`,
      );
    }
    if (rawEnc === "mvt" && lowerFormat === "application/vnd.maplibre-tile") {
      throw new Error(
        `OGC vector source "${id}" has conflicting encoding "mvt" and MLT format "${rawFormat}"`,
      );
    }
  } else if (kind === "raster-dem") {
    if (rawEnc !== "" && rawEnc !== "terrarium" && rawEnc !== "mapbox") {
      throw new Error(
        `OGC raster-dem source "${id}" has unsupported encoding "${desc.encoding}" (want "terrarium" or "mapbox")`,
      );
    }
    if (
      lowerFormat !== "" &&
      lowerFormat !== "image/png" &&
      lowerFormat !== "image/jpeg" &&
      lowerFormat !== "image/webp" &&
      lowerFormat !== "image/avif" &&
      lowerFormat !== "image/tiff"
    ) {
      throw new Error(
        `OGC raster-dem source "${id}" has incompatible format "${rawFormat}"`,
      );
    }
  } else {
    if (rawEnc !== "") {
      throw new Error(
        `OGC raster source "${id}" does not support encoding "${desc.encoding}"`,
      );
    }
    if (
      lowerFormat !== "" &&
      lowerFormat !== "image/png" &&
      lowerFormat !== "image/jpeg" &&
      lowerFormat !== "image/webp" &&
      lowerFormat !== "image/avif" &&
      lowerFormat !== "image/tiff"
    ) {
      throw new Error(
        `OGC raster source "${id}" has incompatible format "${rawFormat}"`,
      );
    }
  }

  return { rawEnc, rawFormat, lowerFormat };
}

function resolveTileUrlForOgcProtocol(
  desc: OgcSourceDescriptor,
  id: string,
  effectiveTms: SupportedWebMercatorTileMatrixSet,
  kind: "vector" | "raster" | "raster-dem",
  rawEnc: string,
  rawFormat: string,
  lowerFormat: string,
): string {
  const rawCandidate = (
    desc.tile_url_template ??
    desc.urlTemplate ??
    (desc.proxy_url
      ? desc.protocol === "wmts"
        ? `${desc.proxy_url}/wmts`
        : `${desc.proxy_url}/tile/{z}/{y}/{x}`
      : "")
  ).trim();

  if (!rawCandidate) {
    throw new Error(
      `OGC source "${id}" requires tile_url_template, urlTemplate, or proxy_url`,
    );
  }

  const hasZ = /\{(?:z|tilematrix)\}/i.test(rawCandidate);
  if (desc.protocol === "wmts") {
    if (!hasZ) {
      const hasLayers =
        typeof desc.layers === "string" && desc.layers.trim().length > 0;
      const layerName = hasLayers ? desc.layers! : id;
      const defaultFormat =
        kind === "vector"
          ? rawEnc === "mlt" || lowerFormat === "application/vnd.maplibre-tile"
            ? "application/vnd.maplibre-tile"
            : "application/vnd.mapbox-vector-tile"
          : "image/png";
      const format = rawFormat || defaultFormat;
      const sep = rawCandidate.includes("?") ? "&" : "?";
      return `${rawCandidate}${sep}SERVICE=WMTS&REQUEST=GetTile&VERSION=1.0.0&LAYER=${encodeURIComponent(layerName)}&STYLE=default&TILEMATRIXSET=${encodeURIComponent(effectiveTms)}&TILEMATRIX={z}&TILEROW={y}&TILECOL={x}&FORMAT=${encodeURIComponent(format)}`;
    }
    return rawCandidate
      .replace(
        /\{TileMatrixSet\}|\{tileMatrixSetId\}/gi,
        encodeURIComponent(effectiveTms),
      )
      .replace(/\{TileMatrix\}/gi, "{z}")
      .replace(/\{TileRow\}/gi, "{y}")
      .replace(/\{TileCol\}/gi, "{x}");
  }

  // protocol === "ogc-tiles"
  if (!hasZ) {
    const [pathPart, queryPart] = rawCandidate.split("?", 2);
    const trimmedPath = (pathPart ?? "").replace(/\/+$/g, "");
    const lowerPath = trimmedPath.toLowerCase();
    const lowerTms = effectiveTms.toLowerCase();
    const escapedTms = encodeURIComponent(effectiveTms);
    let suffix = `/tiles/${escapedTms}/{z}/{y}/{x}`;
    if (lowerPath.endsWith(`/tiles/${lowerTms}`)) {
      suffix = "/{z}/{y}/{x}";
    } else if (lowerPath.endsWith("/tiles")) {
      suffix = `/${escapedTms}/{z}/{y}/{x}`;
    }
    return queryPart
      ? `${trimmedPath}${suffix}?${queryPart}`
      : `${trimmedPath}${suffix}`;
  }

  return rawCandidate
    .replace(
      /\{TileMatrixSet\}|\{tileMatrixSetId\}/gi,
      encodeURIComponent(effectiveTms),
    )
    .replace(/\{TileMatrix\}/gi, "{z}")
    .replace(/\{TileRow\}/gi, "{y}")
    .replace(/\{TileCol\}/gi, "{x}");
}

/**
 * Builds a validated MapLibre source + non-safety-palette layer set from an
 * OGC API - Tiles, WMTS, WMS, or OGC API - Features / CS API Part 1 GeoJSON descriptor.
 */
export function buildOgcMapLibreSource(
  desc: OgcSourceDescriptor,
): BuiltMapLibreSource {
  const id = assertValidSourceId(desc.id);
  const sourceId = `ogc-${id}`;
  const minzoom = Math.max(0, Math.min(22, Math.trunc(desc.min_zoom ?? 0)));
  const maxzoom = Math.max(
    minzoom,
    Math.min(22, Math.trunc(desc.max_zoom ?? 18)),
  );

  if (desc.protocol === "ogc-tiles" || desc.protocol === "wmts") {
    const { tileMatrixSet: effectiveTms } = validateWebMercatorTileMatrix(
      desc.tile_matrix_set,
      desc.crs,
    );
    const rawKind = desc.kind ?? "raster";
    if (
      rawKind !== "vector" &&
      rawKind !== "raster" &&
      rawKind !== "raster-dem"
    ) {
      throw new Error(
        `OGC ${desc.protocol} source "${id}" has unsupported kind "${String(rawKind)}"`,
      );
    }
    const { rawEnc, rawFormat, lowerFormat } = validateOgcMediaAndEncoding(
      desc,
      id,
      rawKind,
    );
    const tileUrl = resolveTileUrlForOgcProtocol(
      desc,
      id,
      effectiveTms,
      rawKind,
      rawEnc,
      rawFormat,
      lowerFormat,
    );

    if (rawKind === "raster-dem") {
      const demEncoding: "terrarium" | "mapbox" =
        rawEnc === "mapbox" ? "mapbox" : "terrarium";
      return {
        sourceId,
        source: {
          type: "raster-dem",
          tiles: [tileUrl],
          tileSize: 256,
          minzoom,
          maxzoom,
          encoding: demEncoding,
        },
        layers: [],
        isTerrainDem: true,
      };
    }
    if (rawKind === "vector") {
      const explicitVecLayers = Array.isArray(desc.vector_layers)
        ? deduplicateExactNonEmptyStrings(desc.vector_layers)
        : [];
      const csvLayers =
        explicitVecLayers.length === 0 &&
        typeof desc.layers === "string" &&
        desc.layers.trim().length > 0
          ? deduplicateExactNonEmptyStrings(desc.layers.split(","))
          : [];
      const vectorLayers =
        explicitVecLayers.length > 0
          ? explicitVecLayers
          : csvLayers.length > 0
            ? csvLayers
            : ["default"];
      const vectorEncoding: "mvt" | "mlt" | undefined =
        rawEnc === "mlt" ||
        lowerFormat === "application/vnd.maplibre-tile" ||
        /\.mlt(?:$|\?)/i.test(tileUrl)
          ? "mlt"
          : rawEnc === "mvt"
            ? "mvt"
            : undefined;
      return {
        sourceId,
        source: {
          type: "vector",
          tiles: [tileUrl],
          minzoom,
          maxzoom,
          ...(vectorEncoding ? { encoding: vectorEncoding } : {}),
        },
        layers: buildCustomVectorStyleLayers(sourceId, vectorLayers),
        isTerrainDem: false,
      };
    }
    return {
      sourceId,
      source: {
        type: "raster",
        tiles: [tileUrl],
        tileSize: 256,
        minzoom,
        maxzoom,
      },
      layers: [
        {
          id: `${sourceId}-raster`,
          type: "raster",
          source: sourceId,
          paint: { "raster-opacity": 0.82 },
        },
      ],
      isTerrainDem: false,
    };
  }

  if (desc.protocol === "wms") {
    validateWmsCrs(desc.crs);
    const rawUrl = (
      desc.tile_url_template ??
      desc.urlTemplate ??
      (desc.proxy_url ? `${desc.proxy_url}/wms` : "")
    ).trim();
    if (!rawUrl) {
      throw new Error(
        `OGC WMS source "${id}" requires urlTemplate or proxy_url`,
      );
    }
    let wmsTemplate = rawUrl;
    if (!wmsTemplate.includes("{bbox-epsg-3857}")) {
      const layers = (desc.layers ?? "").trim();
      if (!layers) {
        throw new Error(`OGC WMS source "${id}" requires layers`);
      }
      const sep = wmsTemplate.includes("?") ? "&" : "?";
      wmsTemplate = `${wmsTemplate}${sep}SERVICE=WMS&VERSION=1.3.0&REQUEST=GetMap&LAYERS=${encodeURIComponent(layers)}&STYLES=&CRS=EPSG:3857&WIDTH=256&HEIGHT=256&FORMAT=${encodeURIComponent(desc.format ?? "image/png")}&TRANSPARENT=TRUE&BBOX={bbox-epsg-3857}`;
    }
    return {
      sourceId,
      source: {
        type: "raster",
        tiles: [wmsTemplate],
        tileSize: 256,
        minzoom,
        maxzoom,
      },
      layers: [
        {
          id: `${sourceId}-wms`,
          type: "raster",
          source: sourceId,
          paint: { "raster-opacity": 0.8 },
        },
      ],
      isTerrainDem: false,
    };
  }

  if (desc.protocol === "ogc-features") {
    validateCrs84GeoJsonCrs(desc.crs);
    if (desc.data) {
      parseOgcCrs84Footprints(desc.data);
    }
    const dataSource =
      desc.data ?? (desc.urlTemplate ?? desc.proxy_url ?? "").trim();
    if (!dataSource) {
      throw new Error(
        `OGC Features source "${id}" requires GeoJSON data or endpoint URL`,
      );
    }
    return {
      sourceId,
      source: {
        type: "geojson",
        data: dataSource as GeoJSONSourceSpecification["data"],
      },
      // Non-safety cyan/blue footprint palette (never red/amber/green safety hues).
      layers: [
        {
          id: `${sourceId}-footprint-fill`,
          type: "fill",
          source: sourceId,
          filter: ["==", ["geometry-type"], "Polygon"],
          paint: {
            "fill-color": "#38bdf8",
            "fill-opacity": 0.14,
          },
        },
        {
          id: `${sourceId}-footprint-line`,
          type: "line",
          source: sourceId,
          paint: {
            "line-color": "#38bdf8",
            "line-width": 1.4,
            "line-opacity": 0.72,
          },
        },
      ],
      isTerrainDem: false,
    };
  }

  throw new Error(`Unsupported OGC protocol "${String(desc.protocol)}"`);
}

export interface OfflineStyleOptions {
  readonly baseOrigin?: string;
  readonly activeMapLayers?: ReadonlySet<string> | null;
}

function resolvePmtilesProtocolUrl(
  rawUrl: string,
  baseOrigin?: string,
): string {
  if (rawUrl.startsWith("pmtiles://")) {
    return rawUrl;
  }
  if (/^https?:\/\//i.test(rawUrl)) {
    return `pmtiles://${rawUrl}`;
  }
  const origin =
    baseOrigin ??
    (typeof window !== "undefined" && window.location?.origin
      ? window.location.origin
      : "http://127.0.0.1:8080");
  const pathPart = rawUrl.startsWith("/") ? rawUrl : `/${rawUrl}`;
  return `pmtiles://${origin}${pathPart}`;
}

function resolvePmtilesVectorStyleLayers(
  sourceId: string,
  pm: PMTilesManifestDescriptor,
  cleanId: string,
): LayerSpecification[] {
  const rawLayers = pm.vector_layers ?? pm.layers ?? [];
  const discovered = deduplicateExactNonEmptyStrings(rawLayers);

  if (discovered.length === 0) {
    if (pm.bundled || cleanId === "coastline") {
      return [
        {
          id: `${sourceId}-land`,
          type: "fill",
          source: sourceId,
          "source-layer": "land",
          paint: {
            "fill-color": "#0d1524",
            "fill-opacity": 0.95,
          },
        },
        {
          id: `${sourceId}-coastline`,
          type: "line",
          source: sourceId,
          "source-layer": "coastline",
          paint: {
            "line-color": "#1e3a5f",
            "line-width": 1.3,
            "line-opacity": 0.85,
          },
        },
      ];
    }
    return buildCustomVectorStyleLayers(sourceId, [cleanId]);
  }

  const out: LayerSpecification[] = [];
  const customLayers: string[] = [];
  for (const layerName of discovered) {
    if (layerName === "land" && (pm.bundled || cleanId === "coastline")) {
      out.push({
        id: `${sourceId}-land`,
        type: "fill",
        source: sourceId,
        "source-layer": "land",
        paint: {
          "fill-color": "#0d1524",
          "fill-opacity": 0.95,
        },
      });
    } else if (
      layerName === "coastline" &&
      (pm.bundled || cleanId === "coastline")
    ) {
      out.push({
        id: `${sourceId}-coastline`,
        type: "line",
        source: sourceId,
        "source-layer": "coastline",
        paint: {
          "line-color": "#1e3a5f",
          "line-width": 1.3,
          "line-opacity": 0.85,
        },
      });
    } else {
      customLayers.push(layerName);
    }
  }
  if (customLayers.length > 0) {
    out.push(...buildCustomVectorStyleLayers(sourceId, customLayers));
  }
  return out;
}

/**
 * Builds a zero-external-network MapLibre v8 style (`projection: { type: "globe" }`)
 * from `/tiles/manifest.json` `.pmtiles` archives and validated OGC sources.
 * Canonicalizes and deduplicates layer IDs identically across style, toolbar, and URL hash,
 * uses dark tactical ocean/land tones (`< rgb(70,80,*)`), and omits remote glyphs/sprites.
 */
export function buildOfflineStyleFromManifest(
  manifest: HostTilesManifest,
  options: OfflineStyleOptions = {},
): {
  readonly style: StyleSpecification;
  readonly terrainSourceId: string | null;
  readonly availableLayerIds: readonly string[];
} {
  const sources: Record<string, SourceSpecification> = {};
  const layers: LayerSpecification[] = [
    {
      id: "bbops-ocean-bg",
      type: "background",
      paint: {
        "background-color": "#090d16",
      },
    },
  ];

  let normalizedActiveSet: Set<string> | null = null;
  if (
    options.activeMapLayers !== undefined &&
    options.activeMapLayers !== null
  ) {
    normalizedActiveSet = new Set<string>();
    for (const token of options.activeMapLayers) {
      if (typeof token === "string") {
        const lower = token.trim().toLowerCase();
        if (lower.length > 0 && lower !== "none") {
          normalizedActiveSet.add(lower);
        }
      }
    }
  }

  const isLayerActive = (id: string): boolean =>
    normalizedActiveSet === null || normalizedActiveSet.has(id);

  // Two-pass public layer ID reservation:
  // Pass 1 preserves every already-valid, unique public ID published by /tiles/manifest.json
  // verbatim (including trailing dashes, double hyphens, and 64-char OGC slugs) so #maplayers=...
  // never shifts onto a sibling source. Pass 2 canonicalizes and deduplicates any non-canonical
  // or colliding stems in Go-host priority order (OGC sources first, then PMTiles archives).
  const usedPublicIds = new Set<string>();
  const preclaimedOgcIds = manifest.ogc_sources.map((ogc) => {
    const raw = typeof ogc.id === "string" ? ogc.id.trim() : "";
    if (isValidPublicLayerId(raw) && !usedPublicIds.has(raw)) {
      usedPublicIds.add(raw);
      return raw;
    }
    return null;
  });
  const preclaimedPmIds = manifest.pmtiles.map((pm) => {
    const raw = typeof pm.id === "string" ? pm.id.trim() : "";
    if (isValidPublicLayerId(raw) && !usedPublicIds.has(raw)) {
      usedPublicIds.add(raw);
      return raw;
    }
    return null;
  });

  const resolvedOgcEntries = manifest.ogc_sources.map((ogc, idx) => ({
    ogc,
    cleanId:
      preclaimedOgcIds[idx] ??
      allocateUniqueManifestLayerId(ogc.id, usedPublicIds),
  }));
  const resolvedPmEntries = manifest.pmtiles.map((pm, idx) => ({
    pm,
    cleanId:
      preclaimedPmIds[idx] ??
      allocateUniqueManifestLayerId(pm.id, usedPublicIds),
  }));

  const availableLayerIds: string[] = [];
  let terrainSourceId: string | null = null;

  for (const { pm, cleanId } of resolvedPmEntries) {
    availableLayerIds.push(cleanId);
    if (!isLayerActive(cleanId)) {
      continue;
    }
    const sourceId = `pmtiles-${cleanId}`;
    const pmtilesUrl = resolvePmtilesProtocolUrl(pm.url, options.baseOrigin);
    if (pm.kind === "raster-dem") {
      sources[sourceId] = {
        type: "raster-dem",
        url: pmtilesUrl,
        tileSize: 256,
        minzoom: pm.min_zoom,
        maxzoom: pm.max_zoom,
        encoding: "terrarium",
      };
      if (terrainSourceId === null) {
        terrainSourceId = sourceId;
      }
    } else if (pm.kind === "raster") {
      sources[sourceId] = {
        type: "raster",
        url: pmtilesUrl,
        tileSize: 256,
        minzoom: pm.min_zoom,
        maxzoom: pm.max_zoom,
      };
      layers.push({
        id: `${sourceId}-raster`,
        type: "raster",
        source: sourceId,
        paint: { "raster-opacity": 0.78 },
      });
    } else {
      const pmTileType = (pm.tile_type ?? "").trim().toLowerCase();
      sources[sourceId] = {
        type: "vector",
        url: pmtilesUrl,
        minzoom: pm.min_zoom,
        maxzoom: pm.max_zoom,
        ...(pmTileType === "mlt" ? { encoding: "mlt" } : {}),
      };
      layers.push(...resolvePmtilesVectorStyleLayers(sourceId, pm, cleanId));
    }
  }

  for (const { ogc, cleanId } of resolvedOgcEntries) {
    availableLayerIds.push(cleanId);
    if (!isLayerActive(cleanId)) {
      continue;
    }
    const built = buildOgcMapLibreSource({ ...ogc, id: cleanId });
    sources[built.sourceId] = built.source;
    layers.push(...built.layers);
    if (built.isTerrainDem && terrainSourceId === null) {
      terrainSourceId = built.sourceId;
    }
  }

  const style: StyleSpecification = {
    version: 8,
    name: "bbops-offline-globe",
    projection: { type: "globe" },
    sources,
    layers,
    ...(terrainSourceId
      ? { terrain: { source: terrainSourceId, exaggeration: 1 } }
      : {}),
  };

  return { style, terrainSourceId, availableLayerIds };
}
