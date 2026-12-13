// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// TilesFrontDoorPrefix is the reserved HTTP prefix for offline PMTiles and host-allowlisted OGC routes.
	TilesFrontDoorPrefix = "/tiles"
	// TilesManifestPath is the tile/layer discovery endpoint consumed by MapLibreAdapter.
	TilesManifestPath = "/tiles/manifest.json"
	// BundledCoastlineArchiveName is the always-available < 2 MB embedded global coastline archive.
	BundledCoastlineArchiveName = "coastline.pmtiles"

	ogcSourcesFilename   = "sources.json"
	maxOGCProxyBodyBytes = 16 << 20 // 16 MiB cap per proxied OGC tile/feature response
	ogcUpstreamTimeout   = 10 * time.Second
)

// OGCSourceConfig configures a host-allowlisted upstream OGC API - Tiles, WMTS, WMS,
// or OGC API - Features / CS API Part 1 GeoJSON source exposed via /tiles/manifest.json
// and /tiles/ogc/<id>/... without exposing upstream credentials to browser clients.
type OGCSourceConfig struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Protocol      string            `json:"protocol"`
	Kind          string            `json:"kind,omitempty"`
	UpstreamURL   string            `json:"upstream_url"`
	CRS           string            `json:"crs,omitempty"`
	TileMatrixSet string            `json:"tile_matrix_set,omitempty"`
	Layers        string            `json:"layers,omitempty"`
	VectorLayers  []string          `json:"vector_layers,omitempty"`
	Format        string            `json:"format,omitempty"`
	Encoding      string            `json:"encoding,omitempty"`
	Attribution   string            `json:"attribution,omitempty"`
	MinZoom       int               `json:"min_zoom,omitempty"`
	MaxZoom       int               `json:"max_zoom,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
}

// PMTilesManifestEntry describes one servable .pmtiles archive in /tiles/manifest.json.
type PMTilesManifestEntry struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	URL          string   `json:"url"`
	Kind         string   `json:"kind"`
	TileType     string   `json:"tile_type"`
	Bundled      bool     `json:"bundled"`
	SizeBytes    int64    `json:"size_bytes"`
	MinZoom      uint8    `json:"min_zoom"`
	MaxZoom      uint8    `json:"max_zoom"`
	VectorLayers []string `json:"vector_layers,omitempty"`
}

// OGCSourceManifestEntry describes one public OGC layer entry in /tiles/manifest.json
// with upstream URLs and auth headers strictly omitted.
type OGCSourceManifestEntry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Protocol      string   `json:"protocol"`
	Kind          string   `json:"kind"`
	CRS           string   `json:"crs"`
	TileMatrixSet string   `json:"tile_matrix_set,omitempty"`
	Layers        string   `json:"layers,omitempty"`
	VectorLayers  []string `json:"vector_layers,omitempty"`
	Format        string   `json:"format,omitempty"`
	Encoding      string   `json:"encoding,omitempty"`
	Attribution   string   `json:"attribution,omitempty"`
	MinZoom       int      `json:"min_zoom"`
	MaxZoom       int      `json:"max_zoom"`
	ProxyURL      string   `json:"proxy_url"`
	TileTemplate  string   `json:"tile_url_template,omitempty"`
}

// TilesManifest is the JSON payload returned by GET /tiles/manifest.json.
type TilesManifest struct {
	PMTiles    []PMTilesManifestEntry   `json:"pmtiles"`
	OGCSources []OGCSourceManifestEntry `json:"ogc_sources"`
}

// TilesOptions configures NewTilesHandler.
type TilesOptions struct {
	TilesDir              string
	OGCSources            []OGCSourceConfig
	AllowLoopbackUpstream bool
	ShutdownCtx           context.Context
}

type validatedOGCSource struct {
	manifest             OGCSourceManifestEntry
	upstreamURL          *url.URL
	upstreamTileTemplate string
	effectiveTMS         string
	headers              map[string]string
}

type tilesSourceDocument struct {
	OGCSources []OGCSourceConfig `json:"ogc_sources"`
}

var templateTokenReplacements = []string{
	"{TileMatrixSet}", "WebMercatorQuad",
	"{tileMatrixSet}", "WebMercatorQuad",
	"{tileMatrixSetId}", "WebMercatorQuad",
	"{TileMatrix}", "0",
	"{tileMatrix}", "0",
	"{TileRow}", "0",
	"{tileRow}", "0",
	"{TileCol}", "0",
	"{tileCol}", "0",
	"{z}", "0",
	"{Z}", "0",
	"{y}", "0",
	"{Y}", "0",
	"{x}", "0",
	"{X}", "0",
}

// ValidateTilesDir validates optional tilesDir readability, optional tilesDir/sources.json,
// and extraSources offline before any listeners or JetStream directories are created.
func ValidateTilesDir(tilesDir string, extraSources []OGCSourceConfig) error {
	_, err := loadAndValidateOGCSources(tilesDir, extraSources)
	return err
}

func loadAndValidateOGCSources(tilesDir string, extraSources []OGCSourceConfig) ([]validatedOGCSource, error) {
	trimmedDir := strings.TrimSpace(tilesDir)
	var rawSources []OGCSourceConfig
	if trimmedDir != "" {
		info, err := os.Stat(trimmedDir)
		if err != nil {
			return nil, fmt.Errorf("tiles-dir %q: %w", trimmedDir, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("tiles-dir %q is not a directory", trimmedDir)
		}
		if _, err := os.ReadDir(trimmedDir); err != nil {
			return nil, fmt.Errorf("read tiles-dir %q: %w", trimmedDir, err)
		}
		sourcesPath := filepath.Join(trimmedDir, ogcSourcesFilename)
		if srcInfo, statErr := os.Lstat(sourcesPath); statErr == nil {
			if !srcInfo.Mode().IsRegular() {
				return nil, fmt.Errorf("tiles-dir %s must be a regular file", ogcSourcesFilename)
			}
			data, readErr := os.ReadFile(sourcesPath)
			if readErr != nil {
				return nil, fmt.Errorf("read %s: %w", sourcesPath, readErr)
			}
			var doc tilesSourceDocument
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if decErr := dec.Decode(&doc); decErr != nil {
				return nil, fmt.Errorf("decode %s: %w", sourcesPath, decErr)
			}
			rawSources = append(rawSources, doc.OGCSources...)
		} else if !os.IsNotExist(statErr) {
			return nil, fmt.Errorf("stat %s: %w", sourcesPath, statErr)
		}
	}
	rawSources = append(rawSources, extraSources...)

	validated := make([]validatedOGCSource, 0, len(rawSources))
	seenIDs := make(map[string]struct{}, len(rawSources))
	for _, src := range rawSources {
		entry, err := validateSingleOGCSource(src)
		if err != nil {
			return nil, err
		}
		if _, dup := seenIDs[entry.manifest.ID]; dup {
			return nil, fmt.Errorf("duplicate OGC source id %q", entry.manifest.ID)
		}
		seenIDs[entry.manifest.ID] = struct{}{}
		validated = append(validated, entry)
	}
	return validated, nil
}

// ValidateOGCSource validates a single host OGC source configuration at the trust boundary.
func ValidateOGCSource(src OGCSourceConfig) error {
	_, err := validateSingleOGCSource(src)
	return err
}

func parseUpstreamURLAllowingTemplates(id, rawURL string) (*url.URL, bool, error) {
	if rawURL == "" {
		return nil, false, fmt.Errorf("OGC source %q: invalid upstream_url", id)
	}
	hasZ := containsAnyFold(rawURL, "{z}", "{tilematrix}")
	hasY := containsAnyFold(rawURL, "{y}", "{tilerow}")
	hasX := containsAnyFold(rawURL, "{x}", "{tilecol}")
	hasAnyCoord := hasZ || hasY || hasX
	if hasAnyCoord && (!hasZ || !hasY || !hasX) {
		return nil, false, fmt.Errorf("OGC source %q: upstream_url tile template must include all three z/y/x (or TileMatrix/TileRow/TileCol) placeholders", id)
	}

	sanitized := strings.NewReplacer(templateTokenReplacements...).Replace(rawURL)
	if strings.ContainsAny(sanitized, "{}") {
		return nil, false, fmt.Errorf("OGC source %q: unsupported template placeholder in upstream_url", id)
	}
	parsedURL, err := url.Parse(sanitized)
	if err != nil || parsedURL.Scheme == "" {
		return nil, false, fmt.Errorf("OGC source %q: invalid upstream_url", id)
	}
	scheme := strings.ToLower(parsedURL.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, false, fmt.Errorf("OGC source %q: unsupported upstream_url scheme %q (want http or https)", id, parsedURL.Scheme)
	}
	if parsedURL.Host == "" || parsedURL.Hostname() == "" {
		return nil, false, fmt.Errorf("OGC source %q: invalid upstream_url host", id)
	}
	// Ensure template tokens only appear after scheme://host[:port].
	schemeHostPrefix := parsedURL.Scheme + "://" + parsedURL.Host
	if !strings.HasPrefix(strings.ToLower(rawURL), strings.ToLower(schemeHostPrefix)) {
		return nil, false, fmt.Errorf("OGC source %q: template placeholders are forbidden in upstream host", id)
	}
	return parsedURL, hasAnyCoord, nil
}

func containsAnyFold(haystack string, needles ...string) bool {
	lower := strings.ToLower(haystack)
	for _, n := range needles {
		if strings.Contains(lower, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

func validateOGCVectorLayers(id, kind string, raw []string) ([]string, error) {
	if kind != "vector" {
		if len(raw) > 0 {
			return nil, fmt.Errorf("OGC source %q (%s): vector_layers is only supported for kind \"vector\"", id, kind)
		}
		return nil, nil
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("OGC source %q (vector): non-empty vector_layers is required", id)
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if item == "" {
			return nil, fmt.Errorf("OGC source %q (vector): vector_layers entries must be non-empty", id)
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out, nil
}

func resolveOGCFormatAndEncoding(id, kind, rawFormat, rawEncoding, upstreamPath string) (string, string, string, error) {
	enc := strings.ToLower(strings.TrimSpace(rawEncoding))
	fmtTrim := strings.TrimSpace(rawFormat)
	fmtMedia := ""
	if fmtTrim != "" {
		parsed, _, err := mime.ParseMediaType(fmtTrim)
		if err != nil {
			return "", "", "", fmt.Errorf("OGC source %q: malformed format %q", id, rawFormat)
		}
		fmtMedia = strings.ToLower(parsed)
	}

	switch kind {
	case "vector":
		switch enc {
		case "", "mvt", "mlt":
		default:
			return "", "", "", fmt.Errorf("OGC source %q (vector): unsupported encoding %q (want mvt or mlt)", id, rawEncoding)
		}
		if fmtTrim != "" {
			switch fmtMedia {
			case "application/vnd.mapbox-vector-tile", "application/vnd.maplibre-tile",
				"application/x-protobuf", "application/protobuf", "application/octet-stream":
			default:
				return "", "", "", fmt.Errorf("OGC source %q (vector): incompatible format %q", id, rawFormat)
			}
			if enc == "mlt" && fmtMedia == "application/vnd.mapbox-vector-tile" {
				return "", "", "", fmt.Errorf("OGC source %q (vector): encoding mlt conflicts with MVT format %q", id, rawFormat)
			}
			if enc == "mvt" && fmtMedia == "application/vnd.maplibre-tile" {
				return "", "", "", fmt.Errorf("OGC source %q (vector): encoding mvt conflicts with MLT format %q", id, rawFormat)
			}
		}
		if enc == "" {
			switch {
			case fmtMedia == "application/vnd.maplibre-tile":
				enc = "mlt"
			case fmtMedia == "application/vnd.mapbox-vector-tile" || fmtMedia == "application/x-protobuf" || fmtMedia == "application/protobuf":
				enc = "mvt"
			case strings.HasSuffix(strings.ToLower(upstreamPath), ".mlt"):
				enc = "mlt"
			default:
				enc = "mvt"
			}
		}
		defaultReqFmt := fmtTrim
		if defaultReqFmt == "" {
			if enc == "mlt" {
				defaultReqFmt = "application/vnd.maplibre-tile"
			} else {
				defaultReqFmt = "application/vnd.mapbox-vector-tile"
			}
		}
		manifestFmt := fmtTrim
		if manifestFmt == "" && enc == "mlt" {
			manifestFmt = "application/vnd.maplibre-tile"
		}
		return defaultReqFmt, manifestFmt, enc, nil

	case "raster", "raster-dem":
		if kind == "raster-dem" {
			switch enc {
			case "", "terrarium", "mapbox":
			default:
				return "", "", "", fmt.Errorf("OGC source %q (raster-dem): unsupported encoding %q (want terrarium or mapbox)", id, rawEncoding)
			}
		} else if enc != "" {
			return "", "", "", fmt.Errorf("OGC source %q (raster): encoding %q is unsupported", id, rawEncoding)
		}
		if fmtTrim != "" {
			switch fmtMedia {
			case "image/png", "image/jpeg", "image/webp", "image/avif", "image/tiff":
			default:
				return "", "", "", fmt.Errorf("OGC source %q (%s): incompatible format %q", id, kind, rawFormat)
			}
		}
		defaultReqFmt := fmtTrim
		if defaultReqFmt == "" {
			defaultReqFmt = "image/png"
		}
		return defaultReqFmt, fmtTrim, enc, nil

	case "geojson":
		if enc != "" {
			return "", "", "", fmt.Errorf("OGC source %q (geojson): encoding %q is unsupported", id, rawEncoding)
		}
		if fmtTrim != "" {
			switch fmtMedia {
			case "application/geo+json", "application/json":
			default:
				return "", "", "", fmt.Errorf("OGC source %q (geojson): incompatible format %q", id, rawFormat)
			}
		}
		return fmtTrim, fmtTrim, "", nil

	default:
		return "", "", "", fmt.Errorf("OGC source %q: unsupported kind %q", id, kind)
	}
}

func validateSingleOGCSource(src OGCSourceConfig) (validatedOGCSource, error) {
	id := strings.TrimSpace(src.ID)
	if !isValidTileSlug(id) {
		return validatedOGCSource{}, fmt.Errorf("invalid OGC source id %q: want lowercase non-reserved slug [a-z0-9][a-z0-9_-]{0,63}", src.ID)
	}
	name := strings.TrimSpace(src.Name)
	if name == "" {
		name = id
	}
	rawURL := strings.TrimSpace(src.UpstreamURL)
	parsedURL, hasCoordTemplate, err := parseUpstreamURLAllowingTemplates(id, rawURL)
	if err != nil {
		return validatedOGCSource{}, err
	}

	minZoom := src.MinZoom
	maxZoom := src.MaxZoom
	if maxZoom == 0 {
		maxZoom = 18
	}
	if minZoom < 0 || maxZoom > 24 || minZoom > maxZoom {
		return validatedOGCSource{}, fmt.Errorf("OGC source %q: invalid zoom range %d..%d", id, minZoom, maxZoom)
	}

	protocol := strings.ToLower(strings.TrimSpace(src.Protocol))
	kind := strings.ToLower(strings.TrimSpace(src.Kind))
	hasLayers := strings.TrimSpace(src.Layers) != ""
	layers := ""
	if hasLayers {
		layers = src.Layers
	}
	proxyBase := "/tiles/ogc/" + id
	var canonicalCRS, effectiveTMS, tileTemplate, upstreamTileTemplate string
	var reqFormat, manifestFormat, normalizedEnc string
	var vectorLayers []string

	switch protocol {
	case "wmts":
		if kind == "" {
			kind = "raster"
		}
		if kind != "vector" && kind != "raster" && kind != "raster-dem" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wmts): unsupported kind %q", id, src.Kind)
		}
		var vlErr error
		vectorLayers, vlErr = validateOGCVectorLayers(id, kind, src.VectorLayers)
		if vlErr != nil {
			return validatedOGCSource{}, vlErr
		}
		var fmtErr error
		reqFormat, manifestFormat, normalizedEnc, fmtErr = resolveOGCFormatAndEncoding(id, kind, src.Format, src.Encoding, parsedURL.Path)
		if fmtErr != nil {
			return validatedOGCSource{}, fmtErr
		}
		tms, crs, crsErr := normalizeWebMercatorMatrixAndCRS(src.TileMatrixSet, src.CRS)
		if crsErr != nil {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wmts): %w", id, crsErr)
		}
		effectiveTMS = tms
		canonicalCRS = crs
		if hasCoordTemplate {
			tileTemplate = proxyBase + "/tile/{z}/{y}/{x}"
			upstreamTileTemplate = rawURL
		} else {
			if !hasLayers {
				return validatedOGCSource{}, fmt.Errorf("OGC source %q (wmts): layers is required for WMTS KVP GetTile", id)
			}
			q := url.Values{}
			q.Set("SERVICE", "WMTS")
			q.Set("VERSION", "1.0.0")
			q.Set("REQUEST", "GetTile")
			q.Set("LAYER", layers)
			q.Set("STYLE", "default")
			q.Set("TILEMATRIXSET", effectiveTMS)
			q.Set("FORMAT", reqFormat)
			tileTemplate = proxyBase + "/wmts?" + q.Encode() + "&TILEMATRIX={z}&TILEROW={y}&TILECOL={x}"
		}
	case "ogc-tiles":
		if kind == "" {
			kind = "raster"
		}
		if kind != "vector" && kind != "raster" && kind != "raster-dem" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (ogc-tiles): unsupported kind %q", id, src.Kind)
		}
		var vlErr error
		vectorLayers, vlErr = validateOGCVectorLayers(id, kind, src.VectorLayers)
		if vlErr != nil {
			return validatedOGCSource{}, vlErr
		}
		var fmtErr error
		_, manifestFormat, normalizedEnc, fmtErr = resolveOGCFormatAndEncoding(id, kind, src.Format, src.Encoding, parsedURL.Path)
		if fmtErr != nil {
			return validatedOGCSource{}, fmtErr
		}
		tms, crs, crsErr := normalizeWebMercatorMatrixAndCRS(src.TileMatrixSet, src.CRS)
		if crsErr != nil {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (ogc-tiles): %w", id, crsErr)
		}
		effectiveTMS = tms
		canonicalCRS = crs
		tileTemplate = proxyBase + "/tile/{z}/{y}/{x}"
		if hasCoordTemplate {
			upstreamTileTemplate = rawURL
		} else {
			upstreamTileTemplate = buildDefaultOGCTilesUpstreamTemplate(parsedURL, effectiveTMS)
		}
	case "wms":
		if hasCoordTemplate {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wms): z/y/x tile placeholders are invalid for WMS GetMap", id)
		}
		if kind == "" {
			kind = "raster"
		}
		if kind != "raster" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wms): unsupported kind %q (want raster)", id, src.Kind)
		}
		if !hasLayers {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wms): layers is required", id)
		}
		if _, vlErr := validateOGCVectorLayers(id, kind, src.VectorLayers); vlErr != nil {
			return validatedOGCSource{}, vlErr
		}
		var fmtErr error
		reqFormat, manifestFormat, normalizedEnc, fmtErr = resolveOGCFormatAndEncoding(id, kind, src.Format, src.Encoding, parsedURL.Path)
		if fmtErr != nil {
			return validatedOGCSource{}, fmtErr
		}
		crs, crsErr := normalizeWMSCRS(src.CRS)
		if crsErr != nil {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wms): %w", id, crsErr)
		}
		canonicalCRS = crs
		q := url.Values{}
		q.Set("SERVICE", "WMS")
		q.Set("VERSION", "1.3.0")
		q.Set("REQUEST", "GetMap")
		q.Set("LAYERS", layers)
		q.Set("STYLES", "")
		q.Set("CRS", "EPSG:3857")
		q.Set("WIDTH", "256")
		q.Set("HEIGHT", "256")
		q.Set("FORMAT", reqFormat)
		q.Set("TRANSPARENT", "TRUE")
		tileTemplate = proxyBase + "/wms?" + q.Encode() + "&BBOX={bbox-epsg-3857}"
	case "ogc-features":
		if hasCoordTemplate {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (ogc-features): z/y/x tile placeholders are invalid for OGC Features", id)
		}
		if kind == "" {
			kind = "geojson"
		}
		if kind != "geojson" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (ogc-features): unsupported kind %q (want geojson)", id, src.Kind)
		}
		if _, vlErr := validateOGCVectorLayers(id, kind, src.VectorLayers); vlErr != nil {
			return validatedOGCSource{}, vlErr
		}
		var fmtErr error
		_, manifestFormat, normalizedEnc, fmtErr = resolveOGCFormatAndEncoding(id, kind, src.Format, src.Encoding, parsedURL.Path)
		if fmtErr != nil {
			return validatedOGCSource{}, fmtErr
		}
		crs, crsErr := normalizeFeaturesCRS(src.CRS)
		if crsErr != nil {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (ogc-features): %w", id, crsErr)
		}
		canonicalCRS = crs
	default:
		return validatedOGCSource{}, fmt.Errorf("OGC source %q: unsupported protocol %q (want ogc-tiles, wmts, wms, or ogc-features)", id, src.Protocol)
	}

	copiedHeaders := make(map[string]string, len(src.Headers))
	for k, v := range src.Headers {
		trimmedK := strings.TrimSpace(k)
		if trimmedK != "" {
			copiedHeaders[trimmedK] = v
		}
	}

	return validatedOGCSource{
		manifest: OGCSourceManifestEntry{
			ID:            id,
			Name:          name,
			Protocol:      protocol,
			Kind:          kind,
			CRS:           canonicalCRS,
			TileMatrixSet: effectiveTMS,
			Layers:        layers,
			VectorLayers:  vectorLayers,
			Format:        manifestFormat,
			Encoding:      normalizedEnc,
			Attribution:   strings.TrimSpace(src.Attribution),
			MinZoom:       minZoom,
			MaxZoom:       maxZoom,
			ProxyURL:      proxyBase,
			TileTemplate:  tileTemplate,
		},
		upstreamURL:          parsedURL,
		upstreamTileTemplate: upstreamTileTemplate,
		effectiveTMS:         effectiveTMS,
		headers:              copiedHeaders,
	}, nil
}

func buildDefaultOGCTilesUpstreamTemplate(base *url.URL, effectiveTMS string) string {
	escapedPath := strings.TrimRight(base.EscapedPath(), "/")
	lowerPath := strings.ToLower(escapedPath)
	escapedTMS := url.PathEscape(effectiveTMS)
	lowerTMS := strings.ToLower(escapedTMS)

	var suffix string
	switch {
	case strings.HasSuffix(lowerPath, "/tiles/"+lowerTMS):
		suffix = "/{z}/{y}/{x}"
	case strings.HasSuffix(lowerPath, "/tiles"):
		suffix = "/" + escapedTMS + "/{z}/{y}/{x}"
	default:
		suffix = "/tiles/" + escapedTMS + "/{z}/{y}/{x}"
	}
	baseStr := base.Scheme + "://" + base.Host + escapedPath + suffix
	if base.RawQuery != "" {
		baseStr += "?" + base.RawQuery
	}
	return baseStr
}

func expandUpstreamTileTemplate(rawTemplate, effectiveTMS, zStr, yStr, xStr string) (*url.URL, error) {
	escapedTMS := url.PathEscape(effectiveTMS)
	expanded := strings.NewReplacer(
		"{TileMatrixSet}", escapedTMS,
		"{tileMatrixSet}", escapedTMS,
		"{tileMatrixSetId}", escapedTMS,
		"{TileMatrix}", zStr,
		"{tileMatrix}", zStr,
		"{TileRow}", yStr,
		"{tileRow}", yStr,
		"{TileCol}", xStr,
		"{tileCol}", xStr,
		"{z}", zStr,
		"{Z}", zStr,
		"{y}", yStr,
		"{Y}", yStr,
		"{x}", xStr,
		"{X}", xStr,
	).Replace(rawTemplate)
	return url.Parse(expanded)
}

func normalizeWebMercatorMatrixAndCRS(rawTMS, rawCRS string) (string, string, error) {
	tms := strings.TrimSpace(rawTMS)
	crs := strings.TrimSpace(rawCRS)

	// shortcut: reject WorldCRS84Quad (EPSG:4326)-only WMTS/Tiles without server-side raster warping, add EPSG:4326->EPSG:3857 tile reprojection if an operator supplies an endpoint lacking EPSG:3857 and WMS {bbox-epsg-3857}
	var effectiveTMS string
	switch strings.ToLower(tms) {
	case "", "webmercatorquad", "http://www.opengis.net/def/tilematrixset/ogc/1.0/webmercatorquad":
		effectiveTMS = "WebMercatorQuad"
	case "googlemapscompatible", "urn:ogc:def:wkss:ogc:1.0:googlemapscompatible":
		effectiveTMS = "GoogleMapsCompatible"
	case "epsg:3857":
		effectiveTMS = "EPSG:3857"
	default:
		return "", "", fmt.Errorf("unsupported tile_matrix_set %q; WebMercatorQuad (EPSG:3857) or WMS {bbox-epsg-3857} is required", tms)
	}

	switch strings.ToLower(crs) {
	case "", "epsg:3857", "urn:ogc:def:crs:epsg::3857",
		"http://www.opengis.net/def/crs/epsg/0/3857":
	default:
		return "", "", fmt.Errorf("unsupported crs %q; WebMercatorQuad (EPSG:3857) or WMS {bbox-epsg-3857} is required", crs)
	}
	return effectiveTMS, "EPSG:3857", nil
}

func normalizeWMSCRS(rawCRS string) (string, error) {
	crs := strings.TrimSpace(rawCRS)
	switch strings.ToLower(crs) {
	case "", "epsg:3857", "urn:ogc:def:crs:epsg::3857", "http://www.opengis.net/def/crs/epsg/0/3857":
		return "EPSG:3857", nil
	default:
		return "", fmt.Errorf("unsupported WMS crs %q; EPSG:3857 ({bbox-epsg-3857}) is required", crs)
	}
}

func normalizeFeaturesCRS(rawCRS string) (string, error) {
	crs := strings.TrimSpace(rawCRS)
	switch strings.ToLower(crs) {
	case "", "crs84", "ogc:crs84", "epsg:4326",
		"urn:ogc:def:crs:ogc:1.3:crs84",
		"http://www.opengis.net/def/crs/ogc/1.3/crs84":
		return "CRS84", nil
	default:
		return "", fmt.Errorf("unsupported OGC Features crs %q: want CRS84", crs)
	}
}

func isValidTileSlug(s string) bool {
	if len(s) == 0 || len(s) > 64 || s == "none" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// CanonicalizeLayerSlug normalizes any raw filename stem or layer identifier into a
// non-reserved lowercase slug [a-z0-9][a-z0-9_-]{0,55} safe across MapLibre styles,
// Svelte keyed toolbars, and #maplayers=... URL hashes.
func CanonicalizeLayerSlug(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	b.Grow(len(lower))
	lastDash := false
	for i := 0; i < len(lower); i++ {
		c := lower[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			b.WriteByte(c)
			lastDash = false
		} else if c == '_' {
			if b.Len() > 0 {
				b.WriteByte('_')
				lastDash = false
			}
		} else if b.Len() > 0 && !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	slug := strings.TrimRight(b.String(), "-_")
	if len(slug) > 56 {
		slug = strings.TrimRight(slug[:56], "-_")
	}
	if slug == "" {
		return "layer"
	}
	if slug == "none" {
		return "layer-none"
	}
	return slug
}

func allocateUniqueLayerID(rawStem string, used map[string]struct{}) string {
	base := CanonicalizeLayerSlug(rawStem)
	if _, exists := used[base]; !exists {
		used[base] = struct{}{}
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", base, suffix)
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}

func isValidPMTilesFilename(name string) bool {
	if len(name) <= len(".pmtiles") || len(name) > 128 || name[0] == '.' {
		return false
	}
	if !strings.HasSuffix(name, ".pmtiles") {
		return false
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isValid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == '_'
		if !isValid {
			return false
		}
	}
	return true
}

// NewTilesHandler creates the readiness-gated HTTP handler for /tiles/manifest.json,
// /tiles/<archive>.pmtiles (206 Partial Content), and host-allowlisted /tiles/ogc/<id>/... routes.
func NewTilesHandler(opts TilesOptions) (http.Handler, error) {
	ogcList, err := loadAndValidateOGCSources(opts.TilesDir, opts.OGCSources)
	if err != nil {
		return nil, err
	}
	coastlineBytes, err := BundledCoastlinePMTiles()
	if err != nil {
		return nil, err
	}
	coastlineSummary, err := InspectPMTilesHeader(bytes.NewReader(coastlineBytes), int64(len(coastlineBytes)), BundledCoastlineArchiveName)
	if err != nil {
		return nil, err
	}

	ogcByID := make(map[string]validatedOGCSource, len(ogcList))
	ogcManifests := make([]OGCSourceManifestEntry, 0, len(ogcList))
	for _, entry := range ogcList {
		ogcByID[entry.manifest.ID] = entry
		ogcManifests = append(ogcManifests, entry.manifest)
	}

	client := newGuardedOGCHTTPClient(opts.AllowLoopbackUpstream)
	trimmedDir := strings.TrimSpace(opts.TilesDir)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawEscaped := r.URL.EscapedPath()
		if rawEscaped == "" {
			rawEscaped = r.URL.Path
		}
		if hasTraversalSegment(rawEscaped) || hasTraversalSegment(r.URL.Path) {
			http.Error(w, "invalid tiles path", http.StatusBadRequest)
			return
		}

		cleaned := path.Clean("/" + r.URL.Path)
		if cleaned == TilesManifestPath {
			serveTilesManifest(w, r, trimmedDir, coastlineSummary, ogcManifests)
			return
		}
		if strings.HasPrefix(cleaned, "/tiles/ogc/") {
			serveAllowlistedOGC(w, r, cleaned, ogcByID, client, opts.ShutdownCtx)
			return
		}
		if !strings.HasPrefix(cleaned, "/tiles/") {
			http.NotFound(w, r)
			return
		}
		archiveName := strings.TrimPrefix(cleaned, "/tiles/")
		if strings.Contains(archiveName, "/") {
			http.NotFound(w, r)
			return
		}
		if !isValidPMTilesFilename(archiveName) {
			http.NotFound(w, r)
			return
		}
		servePMTilesArchive(w, r, trimmedDir, archiveName, coastlineBytes)
	}), nil
}

func hasTraversalSegment(raw string) bool {
	lower := strings.ToLower(raw)
	if strings.Contains(lower, `%2e`) || strings.Contains(lower, `%2f`) || strings.Contains(lower, `%5c`) || strings.Contains(lower, `\`) {
		return true
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." || seg == "." {
			return true
		}
	}
	return false
}

func isRawTilesRequestPath(r *http.Request) bool {
	for _, candidate := range []string{r.URL.EscapedPath(), r.URL.Path} {
		lower := strings.ToLower(candidate)
		if lower == "/tiles" || strings.HasPrefix(lower, "/tiles/") {
			return true
		}
	}
	cleaned := strings.ToLower(path.Clean("/" + r.URL.Path))
	return cleaned == "/tiles" || strings.HasPrefix(cleaned, "/tiles/")
}

func openVerifiedLocalPMTiles(tilesDir, archiveName string) (*os.File, os.FileInfo, PMTilesHeaderSummary, bool) {
	if tilesDir == "" {
		return nil, nil, PMTilesHeaderSummary{}, false
	}
	root, err := os.OpenRoot(tilesDir)
	if err != nil {
		return nil, nil, PMTilesHeaderSummary{}, false
	}
	defer func() { _ = root.Close() }()

	info, lstatErr := root.Lstat(archiveName)
	if lstatErr != nil || !info.Mode().IsRegular() {
		return nil, nil, PMTilesHeaderSummary{}, false
	}
	f, openErr := root.Open(archiveName)
	if openErr != nil {
		return nil, nil, PMTilesHeaderSummary{}, false
	}
	summary, inspectErr := InspectPMTilesHeader(f, info.Size(), archiveName)
	if inspectErr != nil {
		_ = f.Close()
		return nil, nil, PMTilesHeaderSummary{}, false
	}
	return f, info, summary, true
}

func serveTilesManifest(
	w http.ResponseWriter,
	r *http.Request,
	tilesDir string,
	coastlineSummary PMTilesHeaderSummary,
	ogcManifests []OGCSourceManifestEntry,
) {
	usedIDs := make(map[string]struct{}, len(ogcManifests)+8)
	for _, ogc := range ogcManifests {
		usedIDs[ogc.ID] = struct{}{}
	}

	localRaw, hasValidLocalCoastline := discoverLocalPMTiles(tilesDir)
	entries := make([]PMTilesManifestEntry, 0, len(localRaw)+1)
	if !hasValidLocalCoastline {
		coastID := allocateUniqueLayerID("coastline", usedIDs)
		entries = append(entries, PMTilesManifestEntry{
			ID:           coastID,
			Name:         "Offline Global Coastline",
			URL:          "/tiles/" + BundledCoastlineArchiveName,
			Kind:         coastlineSummary.Kind,
			TileType:     coastlineSummary.TileType,
			Bundled:      true,
			SizeBytes:    coastlineSummary.SizeBytes,
			MinZoom:      coastlineSummary.MinZoom,
			MaxZoom:      coastlineSummary.MaxZoom,
			VectorLayers: coastlineSummary.VectorLayers,
		})
	}
	for _, item := range localRaw {
		item.ID = allocateUniqueLayerID(item.Name, usedIDs)
		entries = append(entries, item)
	}

	payload, err := json.Marshal(TilesManifest{
		PMTiles:    entries,
		OGCSources: ogcManifests,
	})
	if err != nil {
		http.Error(w, "failed to encode tiles manifest", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func discoverLocalPMTiles(tilesDir string) ([]PMTilesManifestEntry, bool) {
	if tilesDir == "" {
		return []PMTilesManifestEntry{}, false
	}
	dirEntries, err := os.ReadDir(tilesDir)
	if err != nil {
		return []PMTilesManifestEntry{}, false
	}

	names := make([]string, 0, len(dirEntries))
	for _, de := range dirEntries {
		if isValidPMTilesFilename(de.Name()) {
			names = append(names, de.Name())
		}
	}
	slices.Sort(names)

	out := make([]PMTilesManifestEntry, 0, len(names))
	hasValidLocalCoastline := false
	for _, name := range names {
		f, _, summary, ok := openVerifiedLocalPMTiles(tilesDir, name)
		if !ok {
			continue
		}
		_ = f.Close()
		if name == BundledCoastlineArchiveName {
			hasValidLocalCoastline = true
		}
		stem := strings.TrimSuffix(name, ".pmtiles")
		out = append(out, PMTilesManifestEntry{
			ID:           stem,
			Name:         stem,
			URL:          "/tiles/" + name,
			Kind:         summary.Kind,
			TileType:     summary.TileType,
			Bundled:      false,
			SizeBytes:    summary.SizeBytes,
			MinZoom:      summary.MinZoom,
			MaxZoom:      summary.MaxZoom,
			VectorLayers: summary.VectorLayers,
		})
	}
	return out, hasValidLocalCoastline
}

func servePMTilesArchive(w http.ResponseWriter, r *http.Request, tilesDir, archiveName string, coastlineBytes []byte) {
	if f, info, _, ok := openVerifiedLocalPMTiles(tilesDir, archiveName); ok {
		defer func() { _ = f.Close() }()
		w.Header().Set("Content-Type", "application/vnd.pmtiles")
		http.ServeContent(w, r, archiveName, info.ModTime(), f)
		return
	}

	if archiveName == BundledCoastlineArchiveName {
		w.Header().Set("Content-Type", "application/vnd.pmtiles")
		http.ServeContent(w, r, BundledCoastlineArchiveName, bundledCoastlineMTime, bytes.NewReader(coastlineBytes))
		return
	}

	http.NotFound(w, r)
}

func writeInertOGCError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(msg + "\n"))
	}
}

func parseStrictTileCoord(seg string, maxExcl int) (string, bool) {
	if len(seg) == 0 || len(seg) > 10 {
		return "", false
	}
	for i := 0; i < len(seg); i++ {
		if seg[i] < '0' || seg[i] > '9' {
			return "", false
		}
	}
	if len(seg) > 1 && seg[0] == '0' {
		return "", false
	}
	v, err := strconv.Atoi(seg)
	if err != nil || v < 0 || v >= maxExcl {
		return "", false
	}
	return strconv.Itoa(v), true
}

func resolveAllowlistedOGCTargetURL(src validatedOGCSource, subPath string, clientQuery url.Values) (*url.URL, int, string) {
	switch src.manifest.Protocol {
	case "wms":
		if subPath != "" && subPath != "/wms" {
			return nil, http.StatusNotFound, "OGC route not found"
		}
		target := *src.upstreamURL
		merged := src.upstreamURL.Query()
		for k, vals := range clientQuery {
			merged.Del(k)
			for _, v := range vals {
				merged.Add(k, v)
			}
		}
		target.RawQuery = merged.Encode()
		return &target, 0, ""

	case "wmts":
		if src.upstreamTileTemplate != "" {
			return resolveTemplatedTileRequest(src, subPath, clientQuery)
		}
		if subPath != "" && subPath != "/wmts" {
			return nil, http.StatusNotFound, "OGC route not found"
		}
		if zRaw := clientQuery.Get("TILEMATRIX"); zRaw != "" {
			zStr, okZ := parseStrictTileCoord(zRaw, 25)
			if !okZ {
				return nil, http.StatusBadRequest, "invalid WMTS TILEMATRIX"
			}
			zVal, _ := strconv.Atoi(zStr)
			limit := 1 << zVal
			if _, okY := parseStrictTileCoord(clientQuery.Get("TILEROW"), limit); !okY {
				return nil, http.StatusBadRequest, "invalid WMTS TILEROW"
			}
			if _, okX := parseStrictTileCoord(clientQuery.Get("TILECOL"), limit); !okX {
				return nil, http.StatusBadRequest, "invalid WMTS TILECOL"
			}
		}
		target := *src.upstreamURL
		merged := src.upstreamURL.Query()
		for k, vals := range clientQuery {
			merged.Del(k)
			for _, v := range vals {
				merged.Add(k, v)
			}
		}
		target.RawQuery = merged.Encode()
		return &target, 0, ""

	case "ogc-tiles":
		return resolveTemplatedTileRequest(src, subPath, clientQuery)

	case "ogc-features":
		target := *src.upstreamURL
		if subPath != "" {
			escapedBase := strings.TrimRight(src.upstreamURL.EscapedPath(), "/")
			subSegs := strings.Split(strings.TrimPrefix(subPath, "/"), "/")
			for i, seg := range subSegs {
				subSegs[i] = url.PathEscape(seg)
			}
			parsedSub, parseErr := url.Parse(src.upstreamURL.Scheme + "://" + src.upstreamURL.Host + escapedBase + "/" + strings.Join(subSegs, "/"))
			if parseErr != nil {
				return nil, http.StatusBadGateway, "invalid OGC Features upstream path"
			}
			target = *parsedSub
		}
		merged := src.upstreamURL.Query()
		for k, vals := range clientQuery {
			merged.Del(k)
			for _, v := range vals {
				merged.Add(k, v)
			}
		}
		target.RawQuery = merged.Encode()
		return &target, 0, ""

	default:
		return nil, http.StatusNotFound, "OGC route not found"
	}
}

func resolveTemplatedTileRequest(src validatedOGCSource, subPath string, clientQuery url.Values) (*url.URL, int, string) {
	var coordTail string
	switch {
	case strings.HasPrefix(subPath, "/tile/"):
		coordTail = strings.TrimPrefix(subPath, "/tile/")
	case strings.HasPrefix(subPath, "/tiles/"):
		coordTail = strings.TrimPrefix(subPath, "/tiles/")
	default:
		return nil, http.StatusNotFound, "OGC tile route expects /tile/{z}/{y}/{x}"
	}
	parts := strings.Split(coordTail, "/")
	if len(parts) != 3 {
		return nil, http.StatusBadRequest, "invalid OGC tile coordinate path"
	}
	zStr, okZ := parseStrictTileCoord(parts[0], 25)
	if !okZ {
		return nil, http.StatusBadRequest, "invalid OGC tile zoom"
	}
	zVal, _ := strconv.Atoi(zStr)
	limit := 1 << zVal
	yStr, okY := parseStrictTileCoord(parts[1], limit)
	xStr, okX := parseStrictTileCoord(parts[2], limit)
	if !okY || !okX {
		return nil, http.StatusBadRequest, "OGC tile coordinate outside zoom bounds"
	}
	target, err := expandUpstreamTileTemplate(src.upstreamTileTemplate, src.effectiveTMS, zStr, yStr, xStr)
	if err != nil {
		return nil, http.StatusBadGateway, "invalid OGC upstream tile template"
	}
	if len(clientQuery) > 0 {
		merged := target.Query()
		for k, vals := range clientQuery {
			merged.Del(k)
			for _, v := range vals {
				merged.Add(k, v)
			}
		}
		target.RawQuery = merged.Encode()
	}
	return target, 0, ""
}

func looksLikeActiveMarkup(sample []byte) bool {
	trimmed := bytes.TrimSpace(sample)
	if bytes.HasPrefix(trimmed, []byte{0xEF, 0xBB, 0xBF}) {
		trimmed = bytes.TrimSpace(trimmed[3:])
	}
	if len(trimmed) > 256 {
		trimmed = trimmed[:256]
	}
	lower := strings.ToLower(string(trimmed))
	for _, prefix := range []string{"<!doctype html", "<html", "<head", "<body", "<script", "<svg", "<?xml"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func validateOGCUpstreamResponseMedia(kind, rawContentType string, body []byte, isHead bool) (string, error) {
	mediaType := ""
	if trimmed := strings.TrimSpace(rawContentType); trimmed != "" {
		parsed, _, err := mime.ParseMediaType(trimmed)
		if err != nil {
			return "", fmt.Errorf("OGC upstream returned malformed Content-Type")
		}
		mediaType = strings.ToLower(parsed)
	}

	switch mediaType {
	case "text/html", "application/xhtml+xml", "image/svg+xml",
		"text/javascript", "application/javascript", "application/x-javascript",
		"text/ecmascript", "application/ecmascript", "text/xml", "application/xml":
		return "", fmt.Errorf("OGC upstream returned disallowed active Content-Type %q", mediaType)
	}
	if !isHead && looksLikeActiveMarkup(body) {
		return "", fmt.Errorf("OGC upstream payload rejected as active markup")
	}

	switch kind {
	case "raster", "raster-dem":
		switch mediaType {
		case "image/png", "image/jpeg", "image/webp", "image/avif", "image/tiff":
			return mediaType, nil
		case "", "application/octet-stream":
			if !isHead && len(body) > 0 {
				sniffed := strings.ToLower(http.DetectContentType(body))
				if semi := strings.IndexByte(sniffed, ';'); semi >= 0 {
					sniffed = strings.TrimSpace(sniffed[:semi])
				}
				switch sniffed {
				case "image/png", "image/jpeg", "image/webp":
					return sniffed, nil
				}
			}
			return "", fmt.Errorf("OGC %s upstream requires raster image Content-Type", kind)
		default:
			return "", fmt.Errorf("OGC %s upstream returned unsupported Content-Type %q", kind, mediaType)
		}

	case "vector":
		switch mediaType {
		case "application/vnd.mapbox-vector-tile", "application/vnd.maplibre-tile",
			"application/x-protobuf", "application/protobuf", "application/octet-stream":
			return mediaType, nil
		default:
			return "", fmt.Errorf("OGC vector upstream returned unsupported Content-Type %q", mediaType)
		}

	case "geojson":
		switch mediaType {
		case "application/geo+json", "application/json":
			if !isHead {
				trimmed := bytes.TrimSpace(body)
				if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
					return "", fmt.Errorf("OGC geojson upstream returned invalid GeoJSON object")
				}
			}
			return mediaType + "; charset=utf-8", nil
		default:
			return "", fmt.Errorf("OGC geojson upstream returned unsupported Content-Type %q", mediaType)
		}

	default:
		return "", fmt.Errorf("unsupported OGC source kind %q", kind)
	}
}

func serveAllowlistedOGC(
	w http.ResponseWriter,
	r *http.Request,
	cleanedPath string,
	ogcByID map[string]validatedOGCSource,
	client *http.Client,
	shutdownCtx context.Context,
) {
	clientQuery := r.URL.Query()
	for key := range clientQuery {
		lowerKey := strings.ToLower(key)
		if lowerKey == "url" || lowerKey == "target" || lowerKey == "upstream" || lowerKey == "endpoint" {
			writeInertOGCError(w, r, http.StatusBadRequest, "arbitrary upstream URL parameter forbidden")
			return
		}
	}

	rest := strings.TrimPrefix(cleanedPath, "/tiles/ogc/")
	sourceID := rest
	subPath := ""
	if slashIdx := strings.IndexByte(rest, '/'); slashIdx >= 0 {
		sourceID = rest[:slashIdx]
		subPath = rest[slashIdx:]
	}
	src, ok := ogcByID[sourceID]
	if !ok {
		writeInertOGCError(w, r, http.StatusNotFound, "OGC source not found")
		return
	}

	targetURL, errStatus, errMsg := resolveAllowlistedOGCTargetURL(src, subPath, clientQuery)
	if errStatus != 0 {
		writeInertOGCError(w, r, errStatus, errMsg)
		return
	}

	reqCtx := r.Context()
	var cancel context.CancelFunc
	reqCtx, cancel = context.WithTimeout(reqCtx, ogcUpstreamTimeout)
	defer cancel()
	if shutdownCtx != nil {
		stopCancel := context.AfterFunc(shutdownCtx, cancel)
		defer stopCancel()
	}

	upReq, err := http.NewRequestWithContext(reqCtx, r.Method, targetURL.String(), nil)
	if err != nil {
		writeInertOGCError(w, r, http.StatusBadGateway, "invalid OGC upstream request")
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		upReq.Header.Set("Range", rng)
	}
	if accept := r.Header.Get("Accept"); accept != "" {
		upReq.Header.Set("Accept", accept)
	}
	for k, v := range src.headers {
		upReq.Header.Set(k, v)
	}

	resp, err := client.Do(upReq)
	if err != nil {
		writeInertOGCError(w, r, http.StatusBadGateway, "OGC upstream unavailable")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		writeInertOGCError(w, r, http.StatusNotFound, "OGC upstream resource not found")
		return
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		writeInertOGCError(w, r, http.StatusBadGateway, fmt.Sprintf("OGC upstream returned status %d", resp.StatusCode))
		return
	}
	if resp.ContentLength > maxOGCProxyBodyBytes {
		writeInertOGCError(w, r, http.StatusBadGateway, "OGC upstream response exceeds 16 MiB limit")
		return
	}

	isHead := r.Method == http.MethodHead
	var body []byte
	if !isHead {
		var readErr error
		body, readErr = io.ReadAll(io.LimitReader(resp.Body, maxOGCProxyBodyBytes+1))
		if readErr != nil {
			writeInertOGCError(w, r, http.StatusBadGateway, "OGC upstream body read failed")
			return
		}
		if len(body) > maxOGCProxyBodyBytes {
			writeInertOGCError(w, r, http.StatusBadGateway, "OGC upstream response exceeds 16 MiB limit")
			return
		}
	}

	safeCT, ctErr := validateOGCUpstreamResponseMedia(src.manifest.Kind, resp.Header.Get("Content-Type"), body, isHead)
	if ctErr != nil {
		writeInertOGCError(w, r, http.StatusBadGateway, ctErr.Error())
		return
	}

	h := w.Header()
	h.Set("Content-Type", safeCT)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	for _, hdr := range []string{"Cache-Control", "ETag", "Content-Range", "Accept-Ranges"} {
		if val := resp.Header.Get(hdr); val != "" {
			h.Set(hdr, val)
		}
	}
	if isHead {
		if resp.ContentLength >= 0 {
			h.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
		}
		w.WriteHeader(resp.StatusCode)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func newGuardedOGCHTTPClient(allowLoopback bool) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			hostStr, portStr, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid OGC upstream host:port %q: %w", addr, err)
			}
			var ips []netip.Addr
			if literalIP, parseErr := netip.ParseAddr(hostStr); parseErr == nil {
				ips = []netip.Addr{literalIP}
			} else {
				var lookupErr error
				ips, lookupErr = net.DefaultResolver.LookupNetIP(ctx, "ip", hostStr)
				if lookupErr != nil || len(ips) == 0 {
					return nil, fmt.Errorf("resolve OGC upstream %q: %w", hostStr, lookupErr)
				}
			}
			for _, ip := range ips {
				unmapped := ip.Unmap()
				if unmapped.IsUnspecified() || unmapped.IsMulticast() || unmapped.IsLinkLocalUnicast() || unmapped.IsLinkLocalMulticast() {
					return nil, fmt.Errorf("blocked OGC upstream address %s", unmapped)
				}
				if unmapped.IsLoopback() && !allowLoopback {
					return nil, fmt.Errorf("blocked loopback OGC upstream address %s", unmapped)
				}
			}
			targetAddr := net.JoinHostPort(netip.Addr(ips[0].Unmap()).String(), portStr)
			return dialer.DialContext(ctx, network, targetAddr)
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   ogcUpstreamTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
