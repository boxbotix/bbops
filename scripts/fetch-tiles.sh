#!/bin/sh
# SPDX-License-Identifier: MIT
# Copyright (c) 2026 boxbotix
#
# Fetches a regional street-level vector basemap (.pmtiles) from Protomaps daily
# OpenStreetMap builds and a regional Terrarium RGB elevation (.pmtiles) archive
# from Mapterhorn into gitignored .bbops/tiles/ using the external pmtiles CLI.
# See docs/TILES.md for data sources, licenses, and attribution requirements.
set -eu

if [ "${PMTILES_BIN+x}" = "x" ]; then
  if [ -z "$PMTILES_BIN" ] || ! command -v "$PMTILES_BIN" >/dev/null 2>&1; then
    echo "fetch-tiles: configured PMTILES_BIN '${PMTILES_BIN}' was not found or is not executable." >&2
    exit 1
  fi
else
  if command -v pmtiles >/dev/null 2>&1; then
    PMTILES_BIN="pmtiles"
  elif command -v go-pmtiles >/dev/null 2>&1; then
    PMTILES_BIN="go-pmtiles"
  else
    echo "fetch-tiles: external 'pmtiles' (or 'go-pmtiles') CLI not found in PATH." >&2
    echo "Install with 'brew install pmtiles' or 'go install github.com/protomaps/go-pmtiles@latest' (see docs/TILES.md)." >&2
    exit 1
  fi
fi

NODE_BIN="${NODE_BIN:-node}"
if [ -z "$NODE_BIN" ] || ! command -v "$NODE_BIN" >/dev/null 2>&1; then
  echo "fetch-tiles: '$NODE_BIN' not found in PATH (required for JSON catalog parsing and PMTiles v3 archive verification)." >&2
  exit 1
fi

if [ "${TILES_DIR+x}" = "x" ]; then
  case "$TILES_DIR" in
    *[![:space:]]*) ;;
    *)
      echo "fetch-tiles: TILES_DIR must not be empty or whitespace-only." >&2
      exit 1
      ;;
  esac
else
  TILES_DIR=".bbops/tiles"
fi

if [ -L "$TILES_DIR" ] || { [ -e "$TILES_DIR" ] && [ ! -d "$TILES_DIR" ]; }; then
  echo "fetch-tiles: TILES_DIR '$TILES_DIR' must be a regular directory (not a file or symlink)." >&2
  exit 1
fi

for target_name in basemap.pmtiles terrarium-dem.pmtiles; do
  target_path="$TILES_DIR/$target_name"
  if [ -L "$target_path" ] || [ -d "$target_path" ]; then
    echo "fetch-tiles: refusing to overwrite non-regular target '$target_path'." >&2
    exit 1
  fi
done

BBOX="${BBOX:--122.55,37.70,-122.35,37.85}"
if ! awk -v bbox="$BBOX" '
BEGIN {
  n = split(bbox, parts, ",")
  if (n != 4) exit 1
  for (i = 1; i <= 4; i++) {
    gsub(/^[[:space:]]+|[[:space:]]+$/, "", parts[i])
    if (parts[i] !~ /^[+-]?([0-9]+(\.[0-9]+)?|\.[0-9]+)$/) exit 1
    vals[i] = parts[i] + 0.0
  }
  min_lon = vals[1]; min_lat = vals[2]; max_lon = vals[3]; max_lat = vals[4]
  if (min_lon < -180.0 || max_lon > 180.0 || min_lon >= max_lon) exit 1
  if (min_lat < -85.051129 || max_lat > 85.051129 || min_lat >= max_lat) exit 1
  exit 0
}' </dev/null; then
  echo "fetch-tiles: invalid BBOX '$BBOX': expected min_lon,min_lat,max_lon,max_lat within [-180,180] and [-85.051129,85.051129] with min < max." >&2
  exit 1
fi

validate_zoom() {
  var_name="$1"
  val="$2"
  case "$val" in
    [0-9]|1[0-9]|2[0-6]) ;;
    *)
      echo "fetch-tiles: invalid $var_name '$val': must be an integer in 0..26." >&2
      exit 1
      ;;
  esac
}

BASEMAP_MAXZOOM="${BASEMAP_MAXZOOM:-15}"
TERRAIN_MAXZOOM="${TERRAIN_MAXZOOM:-12}"
validate_zoom "BASEMAP_MAXZOOM" "$BASEMAP_MAXZOOM"
validate_zoom "TERRAIN_MAXZOOM" "$TERRAIN_MAXZOOM"

if [ "${BASEMAP_URL+x}" = "x" ] && [ -z "$BASEMAP_URL" ]; then
  echo "fetch-tiles: BASEMAP_URL must not be empty when set." >&2
  exit 1
fi
if [ "${TERRAIN_URL+x}" = "x" ] && [ -z "$TERRAIN_URL" ]; then
  echo "fetch-tiles: TERRAIN_URL must not be empty when set." >&2
  exit 1
fi
TERRAIN_URL="${TERRAIN_URL:-https://download.mapterhorn.com/planet.pmtiles}"

CREATED_TILES_DIR=0
if [ ! -d "$TILES_DIR" ]; then
  mkdir -p "$TILES_DIR"
  CREATED_TILES_DIR=1
fi

STAGE_DIR=$(mktemp -d "$TILES_DIR/.stage.XXXXXX")
BACKUP_DIR="$STAGE_DIR/backup"
HAD_OLD_BASE=0
HAD_OLD_DEM=0
PUBLISH_STARTED=0
PUBLISHED=0
CLEANED=0
ROLLBACK_FAILED=0
RETAIN_BACKUP_DIR=0
FAILED_RESTORES=""
FAILED_REMOVALS=""

rollback_slot() {
  slot_name="$1"
  had_old="$2"
  target_path="$TILES_DIR/$slot_name"
  backup_path="$BACKUP_DIR/$slot_name"

  if [ "$had_old" -eq 1 ]; then
    if [ -f "$backup_path" ] && [ -f "$target_path" ] && [ "$backup_path" -ef "$target_path" ]; then
      rm -f "$backup_path" 2>/dev/null || true
      return
    fi
    if [ -f "$backup_path" ] && {
      mv -f "$backup_path" "$target_path" 2>/dev/null ||
      cp -f "$backup_path" "$target_path" 2>/dev/null
    }; then
      rm -f "$backup_path" 2>/dev/null || true
      return
    fi
    ROLLBACK_FAILED=1
    if [ -f "$backup_path" ]; then
      RETAIN_BACKUP_DIR=1
    fi
    FAILED_RESTORES="${FAILED_RESTORES:+$FAILED_RESTORES, }$slot_name"
  else
    if [ -e "$target_path" ] || [ -L "$target_path" ]; then
      rm -f "$target_path" 2>/dev/null || true
      if [ -e "$target_path" ] || [ -L "$target_path" ]; then
        ROLLBACK_FAILED=1
        FAILED_REMOVALS="${FAILED_REMOVALS:+$FAILED_REMOVALS, }$slot_name"
      fi
    fi
  fi
}

rollback_publish() {
  if [ "$PUBLISH_STARTED" -ne 1 ] || [ "$PUBLISHED" -eq 1 ]; then
    return
  fi
  rollback_slot "basemap.pmtiles" "$HAD_OLD_BASE"
  rollback_slot "terrarium-dem.pmtiles" "$HAD_OLD_DEM"
}

cleanup() {
  exit_rc=$?
  from_signal="${1:-0}"
  if [ "$CLEANED" -eq 1 ]; then
    return
  fi
  CLEANED=1
  rollback_publish
  if [ "$ROLLBACK_FAILED" -eq 0 ]; then
    rm -rf "$STAGE_DIR" || true
    if [ "$CREATED_TILES_DIR" -eq 1 ] && [ "$PUBLISHED" -eq 0 ]; then
      rmdir "$TILES_DIR" 2>/dev/null || true
    fi
  else
    rm -f \
      "$STAGE_DIR/basemap.pmtiles" \
      "$STAGE_DIR/terrarium-dem.pmtiles" \
      "$STAGE_DIR/builds.json" \
      "$STAGE_DIR/verify.err" 2>/dev/null || true
    if [ "$RETAIN_BACKUP_DIR" -eq 1 ]; then
      echo "fetch-tiles: failed to restore $FAILED_RESTORES in '$TILES_DIR'; recoverable backup(s) preserved in '$BACKUP_DIR'." >&2
    else
      rm -rf "$STAGE_DIR" 2>/dev/null || true
    fi
    if [ -n "$FAILED_REMOVALS" ]; then
      echo "fetch-tiles: failed to remove incomplete first-install file(s) in '$TILES_DIR': $FAILED_REMOVALS." >&2
    fi
  fi
  if [ "$ROLLBACK_FAILED" -ne 0 ] && [ "$from_signal" -eq 0 ] && [ "$exit_rc" -eq 0 ]; then
    exit 1
  fi
}
trap 'cleanup 0' EXIT
trap 'cleanup 1; exit 130' INT
trap 'cleanup 1; exit 143' TERM

if [ "${BASEMAP_URL+x}" != "x" ]; then
  CURL_BIN="${CURL_BIN:-curl}"
  if [ -z "$CURL_BIN" ] || ! command -v "$CURL_BIN" >/dev/null 2>&1; then
    echo "fetch-tiles: '$CURL_BIN' not found in PATH (required to resolve Protomaps builds.json when BASEMAP_URL is unset)." >&2
    exit 1
  fi
  PROTOMAPS_BUILDS_URL="${PROTOMAPS_BUILDS_URL:-https://build-metadata.protomaps.dev/builds.json}"
  PROTOMAPS_BUILD_BASE="${PROTOMAPS_BUILD_BASE:-https://build.protomaps.com}"
  PROTOMAPS_BUILD_BASE="${PROTOMAPS_BUILD_BASE%/}"

  echo "Resolving latest Protomaps OpenStreetMap daily build from $PROTOMAPS_BUILDS_URL ..."
  "$CURL_BIN" -fsSL --max-time 30 "$PROTOMAPS_BUILDS_URL" -o "$STAGE_DIR/builds.json"

  LATEST_KEY=$("$NODE_BIN" -e '
const fs = require("node:fs");
let doc;
try {
  doc = JSON.parse(fs.readFileSync(process.argv[1], "utf8"));
} catch {
  process.exit(1);
}
if (!Array.isArray(doc)) {
  process.exit(1);
}
let best = "";
for (const entry of doc) {
  if (entry === null || typeof entry !== "object" || Array.isArray(entry)) {
    process.exit(1);
  }
  if (!Object.prototype.hasOwnProperty.call(entry, "key")) {
    continue;
  }
  const k = entry.key;
  if (typeof k === "string" && /^[0-9]{8}\.pmtiles$/.test(k)) {
    if (best === "" || k > best) {
      best = k;
    }
  }
}
if (best === "") {
  process.exit(1);
}
process.stdout.write(best);
' "$STAGE_DIR/builds.json") || {
    echo "fetch-tiles: failed to parse a valid YYYYMMDD.pmtiles build key from $PROTOMAPS_BUILDS_URL." >&2
    exit 1
  }
  BASEMAP_URL="$PROTOMAPS_BUILD_BASE/$LATEST_KEY"
fi

verify_pmtiles_v3() {
  archive_path="$1"
  want_kind="$2"
  label="$3"
  if ! "$NODE_BIN" -e '
const fs = require("node:fs");
const path = require("node:path");
const zlib = require("node:zlib");

const [archivePath, wantKind] = process.argv.slice(1);
let st;
try {
  st = fs.lstatSync(archivePath);
} catch (err) {
  console.error(err.message);
  process.exit(1);
}
if (!st.isFile() || st.size < 127) {
  console.error(`archive shorter than 127-byte header or not a regular file (${st.size} bytes)`);
  process.exit(1);
}
const fd = fs.openSync(archivePath, "r");
try {
  const hdr = Buffer.alloc(127);
  if (fs.readSync(fd, hdr, 0, 127, 0) !== 127) {
    throw new Error("short header read");
  }
  if (!hdr.subarray(0, 7).equals(Buffer.from("PMTiles", "utf8"))) {
    throw new Error("invalid magic bytes");
  }
  if (hdr[7] !== 3) {
    throw new Error(`unsupported spec version ${hdr[7]}`);
  }
  const uSize = BigInt(st.size);
  const HDR = 127n;
  const dv = new DataView(hdr.buffer, hdr.byteOffset, 127);
  const rootOff = dv.getBigUint64(8, true);
  const rootLen = dv.getBigUint64(16, true);
  if (rootLen === 0n || rootOff < HDR || rootOff > uSize || rootLen > uSize - rootOff) {
    throw new Error("root directory bounds invalid or exceed file size");
  }
  const metaOff = dv.getBigUint64(24, true);
  const metaLen = dv.getBigUint64(32, true);
  if (metaOff > uSize || metaLen > uSize - metaOff || (metaLen > 0n && metaOff < HDR)) {
    throw new Error("metadata bounds invalid or exceed file size");
  }
  const leafOff = dv.getBigUint64(40, true);
  const leafLen = dv.getBigUint64(48, true);
  if (leafOff > uSize || leafLen > uSize - leafOff || (leafLen > 0n && leafOff < HDR)) {
    throw new Error("leaf directory bounds invalid or exceed file size");
  }
  const tileOff = dv.getBigUint64(56, true);
  const tileLen = dv.getBigUint64(64, true);
  if (tileLen === 0n || tileOff < HDR || tileOff > uSize || tileLen > uSize - tileOff) {
    throw new Error("tile data bounds invalid or exceed file size");
  }
  const internalComp = hdr[97];
  const tileComp = hdr[98];
  if (internalComp > 4 || tileComp > 4) {
    throw new Error(`invalid compression codes (${internalComp}, ${tileComp})`);
  }
  const rawType = hdr[99];
  const minZoom = hdr[100];
  const maxZoom = hdr[101];
  if (minZoom > maxZoom || maxZoom > 26) {
    throw new Error(`invalid header zoom range ${minZoom}..${maxZoom}`);
  }
  let kind = "";
  if (rawType === 1 || rawType === 6) {
    kind = "vector";
  } else if (rawType >= 2 && rawType <= 5) {
    kind = "raster";
  } else {
    throw new Error(`unsupported header tile type ${rawType}`);
  }

  let metaDoc = null;
  if (metaLen > 0n && metaLen <= 65536n && metaOff <= uSize && metaLen <= uSize - metaOff) {
    const rawMeta = Buffer.alloc(Number(metaLen));
    if (fs.readSync(fd, rawMeta, 0, rawMeta.length, Number(metaOff)) === rawMeta.length) {
      let jsonBytes = null;
      if (internalComp === 0 || internalComp === 1) {
        jsonBytes = rawMeta;
      } else if (internalComp === 2) {
        try {
          jsonBytes = zlib.gunzipSync(rawMeta, { maxOutputLength: 262144 });
        } catch {
          jsonBytes = null;
        }
      }
      if (jsonBytes !== null) {
        try {
          const parsed = JSON.parse(jsonBytes.toString("utf8"));
          if (parsed !== null && typeof parsed === "object" && !Array.isArray(parsed)) {
            metaDoc = parsed;
          }
        } catch {
          metaDoc = null;
        }
      }
    }
  }

  if (kind === "raster") {
    if (metaDoc && typeof metaDoc.encoding === "string" && metaDoc.encoding.trim() !== "" &&
        metaDoc.encoding.toLowerCase() !== "terrarium") {
      throw new Error(`unsupported DEM metadata encoding "${metaDoc.encoding}" (want "terrarium")`);
    }
    const lowerName = path.basename(archivePath).toLowerCase();
    if (lowerName.includes("terrarium") || lowerName.endsWith("-dem.pmtiles") || lowerName.endsWith("_dem.pmtiles")) {
      kind = "raster-dem";
    } else if (metaDoc) {
      if (typeof metaDoc.encoding === "string" && metaDoc.encoding.toLowerCase() === "terrarium") {
        kind = "raster-dem";
      } else if (typeof metaDoc.type === "string" && metaDoc.type.toLowerCase() === "raster-dem") {
        kind = "raster-dem";
      }
    }
  }
  if (kind !== wantKind) {
    throw new Error(`archive kind "${kind}" does not match required "${wantKind}"`);
  }
} finally {
  fs.closeSync(fd);
}
' "$archive_path" "$want_kind" 2>"$STAGE_DIR/verify.err"; then
    reason=$(cat "$STAGE_DIR/verify.err" 2>/dev/null || true)
    echo "fetch-tiles: extracted $label archive '$archive_path' failed PMTiles v3 $want_kind verification${reason:+: $reason}" >&2
    exit 1
  fi
}

echo "Extracting street-level basemap (BBOX=$BBOX, maxzoom=$BASEMAP_MAXZOOM) from $BASEMAP_URL ..."
"$PMTILES_BIN" extract "$BASEMAP_URL" "$STAGE_DIR/basemap.pmtiles" --bbox="$BBOX" --maxzoom="$BASEMAP_MAXZOOM"
verify_pmtiles_v3 "$STAGE_DIR/basemap.pmtiles" "vector" "basemap"

echo "Extracting Terrarium DEM elevation (BBOX=$BBOX, maxzoom=$TERRAIN_MAXZOOM) from $TERRAIN_URL ..."
"$PMTILES_BIN" extract "$TERRAIN_URL" "$STAGE_DIR/terrarium-dem.pmtiles" --bbox="$BBOX" --maxzoom="$TERRAIN_MAXZOOM"
verify_pmtiles_v3 "$STAGE_DIR/terrarium-dem.pmtiles" "raster-dem" "terrarium-dem"

mkdir -p "$BACKUP_DIR"
if [ -f "$TILES_DIR/basemap.pmtiles" ]; then
  ln "$TILES_DIR/basemap.pmtiles" "$BACKUP_DIR/basemap.pmtiles" 2>/dev/null || \
    cp -p "$TILES_DIR/basemap.pmtiles" "$BACKUP_DIR/basemap.pmtiles"
  HAD_OLD_BASE=1
fi
if [ -f "$TILES_DIR/terrarium-dem.pmtiles" ]; then
  ln "$TILES_DIR/terrarium-dem.pmtiles" "$BACKUP_DIR/terrarium-dem.pmtiles" 2>/dev/null || \
    cp -p "$TILES_DIR/terrarium-dem.pmtiles" "$BACKUP_DIR/terrarium-dem.pmtiles"
  HAD_OLD_DEM=1
fi

PUBLISH_STARTED=1
mv -f "$STAGE_DIR/basemap.pmtiles" "$TILES_DIR/basemap.pmtiles"
mv -f "$STAGE_DIR/terrarium-dem.pmtiles" "$TILES_DIR/terrarium-dem.pmtiles"
PUBLISHED=1
CREATED_TILES_DIR=0

echo "Regional PMTiles archives ready in $TILES_DIR:"
echo "  - $TILES_DIR/basemap.pmtiles (Attribution: © OpenStreetMap contributors — https://www.openstreetmap.org/copyright)"
echo "  - $TILES_DIR/terrarium-dem.pmtiles (Attribution: © Mapterhorn — https://mapterhorn.com/attribution)"
