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
    ""|*[!0-9]*)
      echo "fetch-tiles: invalid $var_name '$val': must be an integer in 0..26." >&2
      exit 1
      ;;
  esac
  if [ "$val" -gt 26 ]; then
    echo "fetch-tiles: invalid $var_name '$val': must be in 0..26." >&2
    exit 1
  fi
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
cleanup() {
  rm -rf "$STAGE_DIR"
  if [ "$CREATED_TILES_DIR" -eq 1 ]; then
    rmdir "$TILES_DIR" 2>/dev/null || true
  fi
}
trap cleanup EXIT INT TERM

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

  LATEST_KEY=$(awk '
  BEGIN { RS = "\0"; content = "" }
  { content = content $0 }
  END {
    trimmed = content
    sub(/^[[:space:]]+/, "", trimmed)
    sub(/[[:space:]]+$/, "", trimmed)
    if (substr(trimmed, 1, 1) != "[" || substr(trimmed, length(trimmed), 1) != "]") {
      exit 1
    }
    best = ""
    s = trimmed
    while (match(s, /"key"[[:space:]]*:[[:space:]]*"[^"]*"/)) {
      tok = substr(s, RSTART, RLENGTH)
      s = substr(s, RSTART + RLENGTH)
      sub(/^"key"[[:space:]]*:[[:space:]]*"/, "", tok)
      sub(/"$/, "", tok)
      if (tok ~ /^[0-9]{8}\.pmtiles$/) {
        if (best == "" || tok > best) {
          best = tok
        }
      }
    }
    if (best == "") exit 1
    print best
  }' "$STAGE_DIR/builds.json") || {
    echo "fetch-tiles: failed to parse a valid YYYYMMDD.pmtiles build key from $PROTOMAPS_BUILDS_URL." >&2
    exit 1
  }
  BASEMAP_URL="$PROTOMAPS_BUILD_BASE/$LATEST_KEY"
fi

verify_pmtiles_v3() {
  archive_path="$1"
  label="$2"
  if [ ! -f "$archive_path" ] || [ -L "$archive_path" ]; then
    echo "fetch-tiles: extracted $label archive '$archive_path' is missing or not a regular file." >&2
    exit 1
  fi
  size_bytes=$(wc -c < "$archive_path" | tr -d '[:space:]')
  if [ -z "$size_bytes" ] || [ "$size_bytes" -lt 127 ]; then
    echo "fetch-tiles: extracted $label archive '$archive_path' is shorter than 127-byte PMTiles v3 header (${size_bytes:-0} bytes)." >&2
    exit 1
  fi
  magic_hex=$(od -An -tx1 -N8 "$archive_path" | tr -d '[:space:]')
  if [ "$magic_hex" != "504d54696c657303" ]; then
    echo "fetch-tiles: extracted $label archive '$archive_path' does not carry a valid PMTiles v3 header." >&2
    exit 1
  fi
}

echo "Extracting street-level basemap (BBOX=$BBOX, maxzoom=$BASEMAP_MAXZOOM) from $BASEMAP_URL ..."
"$PMTILES_BIN" extract "$BASEMAP_URL" "$STAGE_DIR/basemap.pmtiles" --bbox="$BBOX" --maxzoom="$BASEMAP_MAXZOOM"
verify_pmtiles_v3 "$STAGE_DIR/basemap.pmtiles" "basemap"

echo "Extracting Terrarium DEM elevation (BBOX=$BBOX, maxzoom=$TERRAIN_MAXZOOM) from $TERRAIN_URL ..."
"$PMTILES_BIN" extract "$TERRAIN_URL" "$STAGE_DIR/terrarium-dem.pmtiles" --bbox="$BBOX" --maxzoom="$TERRAIN_MAXZOOM"
verify_pmtiles_v3 "$STAGE_DIR/terrarium-dem.pmtiles" "terrarium-dem"

mv -f "$STAGE_DIR/basemap.pmtiles" "$TILES_DIR/basemap.pmtiles"
mv -f "$STAGE_DIR/terrarium-dem.pmtiles" "$TILES_DIR/terrarium-dem.pmtiles"
CREATED_TILES_DIR=0

echo "Regional PMTiles archives ready in $TILES_DIR:"
echo "  - $TILES_DIR/basemap.pmtiles (Attribution: © OpenStreetMap contributors — https://www.openstreetmap.org/copyright)"
echo "  - $TILES_DIR/terrarium-dem.pmtiles (Attribution: © Mapterhorn — https://mapterhorn.com/attribution)"
