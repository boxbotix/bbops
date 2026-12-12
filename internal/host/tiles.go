// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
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
	Format        string            `json:"format,omitempty"`
	Encoding      string            `json:"encoding,omitempty"`
	Attribution   string            `json:"attribution,omitempty"`
	MinZoom       int               `json:"min_zoom,omitempty"`
	MaxZoom       int               `json:"max_zoom,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
}

// PMTilesManifestEntry describes one servable .pmtiles archive in /tiles/manifest.json.
type PMTilesManifestEntry struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Kind      string `json:"kind"`
	TileType  string `json:"tile_type"`
	Bundled   bool   `json:"bundled"`
	SizeBytes int64  `json:"size_bytes"`
	MinZoom   uint8  `json:"min_zoom"`
	MaxZoom   uint8  `json:"max_zoom"`
}

// OGCSourceManifestEntry describes one public OGC layer entry in /tiles/manifest.json
// with upstream URLs and auth headers strictly omitted.
type OGCSourceManifestEntry struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Protocol      string `json:"protocol"`
	Kind          string `json:"kind"`
	CRS           string `json:"crs"`
	TileMatrixSet string `json:"tile_matrix_set,omitempty"`
	Layers        string `json:"layers,omitempty"`
	Format        string `json:"format,omitempty"`
	Encoding      string `json:"encoding,omitempty"`
	Attribution   string `json:"attribution,omitempty"`
	MinZoom       int    `json:"min_zoom"`
	MaxZoom       int    `json:"max_zoom"`
	ProxyURL      string `json:"proxy_url"`
	TileTemplate  string `json:"tile_url_template,omitempty"`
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
	manifest    OGCSourceManifestEntry
	upstreamURL *url.URL
	headers     map[string]string
}

type tilesSourceDocument struct {
	OGCSources []OGCSourceConfig `json:"ogc_sources"`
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

func validateSingleOGCSource(src OGCSourceConfig) (validatedOGCSource, error) {
	id := strings.TrimSpace(src.ID)
	if !isValidTileSlug(id) {
		return validatedOGCSource{}, fmt.Errorf("invalid OGC source id %q: want lowercase slug [a-z0-9][a-z0-9_-]{0,63}", src.ID)
	}
	name := strings.TrimSpace(src.Name)
	if name == "" {
		name = id
	}
	rawURL := strings.TrimSpace(src.UpstreamURL)
	parsedURL, err := url.Parse(rawURL)
	if err != nil || parsedURL.Scheme == "" {
		return validatedOGCSource{}, fmt.Errorf("OGC source %q: invalid upstream_url", id)
	}
	scheme := strings.ToLower(parsedURL.Scheme)
	if scheme != "http" && scheme != "https" {
		return validatedOGCSource{}, fmt.Errorf("OGC source %q: unsupported upstream_url scheme %q (want http or https)", id, parsedURL.Scheme)
	}
	if parsedURL.Host == "" || parsedURL.Hostname() == "" {
		return validatedOGCSource{}, fmt.Errorf("OGC source %q: invalid upstream_url host", id)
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
	proxyBase := "/tiles/ogc/" + id
	var canonicalCRS, canonicalTMS, tileTemplate string

	switch protocol {
	case "ogc-tiles", "wmts":
		if kind == "" {
			kind = "raster"
		}
		if kind != "vector" && kind != "raster" && kind != "raster-dem" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (%s): unsupported kind %q", id, protocol, src.Kind)
		}
		tms, crs, crsErr := normalizeWebMercatorMatrixAndCRS(src.TileMatrixSet, src.CRS)
		if crsErr != nil {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (%s): %w", id, protocol, crsErr)
		}
		canonicalTMS = tms
		canonicalCRS = crs
		tileTemplate = proxyBase + "/tiles/{z}/{y}/{x}"
		if protocol == "ogc-tiles" && kind == "vector" {
			tileTemplate = proxyBase + "/tiles/{z}/{y}/{x}"
		}
	case "wms":
		if kind == "" {
			kind = "raster"
		}
		if kind != "raster" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wms): unsupported kind %q (want raster)", id, src.Kind)
		}
		if strings.TrimSpace(src.Layers) == "" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wms): layers is required", id)
		}
		crs, crsErr := normalizeWMSCRS(src.CRS)
		if crsErr != nil {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (wms): %w", id, crsErr)
		}
		canonicalCRS = crs
		format := strings.TrimSpace(src.Format)
		if format == "" {
			format = "image/png"
		}
		q := url.Values{}
		q.Set("SERVICE", "WMS")
		q.Set("VERSION", "1.3.0")
		q.Set("REQUEST", "GetMap")
		q.Set("LAYERS", strings.TrimSpace(src.Layers))
		q.Set("STYLES", "")
		q.Set("CRS", "EPSG:3857")
		q.Set("WIDTH", "256")
		q.Set("HEIGHT", "256")
		q.Set("FORMAT", format)
		q.Set("TRANSPARENT", "TRUE")
		tileTemplate = proxyBase + "/wms?" + q.Encode() + "&BBOX={bbox-epsg-3857}"
	case "ogc-features":
		if kind == "" {
			kind = "geojson"
		}
		if kind != "geojson" {
			return validatedOGCSource{}, fmt.Errorf("OGC source %q (ogc-features): unsupported kind %q (want geojson)", id, src.Kind)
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
			TileMatrixSet: canonicalTMS,
			Layers:        strings.TrimSpace(src.Layers),
			Format:        strings.TrimSpace(src.Format),
			Encoding:      strings.TrimSpace(src.Encoding),
			Attribution:   strings.TrimSpace(src.Attribution),
			MinZoom:       minZoom,
			MaxZoom:       maxZoom,
			ProxyURL:      proxyBase,
			TileTemplate:  tileTemplate,
		},
		upstreamURL: parsedURL,
		headers:     copiedHeaders,
	}, nil
}

func normalizeWebMercatorMatrixAndCRS(rawTMS, rawCRS string) (string, string, error) {
	tms := strings.TrimSpace(rawTMS)
	crs := strings.TrimSpace(rawCRS)

	// shortcut: reject WorldCRS84Quad (EPSG:4326)-only WMTS/Tiles without server-side raster warping, add EPSG:4326->EPSG:3857 tile reprojection if an operator supplies an endpoint lacking EPSG:3857 and WMS {bbox-epsg-3857}
	switch strings.ToLower(tms) {
	case "", "webmercatorquad", "googlemapscompatible", "epsg:3857",
		"http://www.opengis.net/def/tilematrixset/ogc/1.0/webmercatorquad",
		"urn:ogc:def:wkss:ogc:1.0:googlemapscompatible":
	default:
		return "", "", fmt.Errorf("unsupported tile_matrix_set %q; WebMercatorQuad (EPSG:3857) or WMS {bbox-epsg-3857} is required", tms)
	}

	switch strings.ToLower(crs) {
	case "", "epsg:3857", "urn:ogc:def:crs:epsg::3857",
		"http://www.opengis.net/def/crs/epsg/0/3857":
	default:
		return "", "", fmt.Errorf("unsupported crs %q; WebMercatorQuad (EPSG:3857) or WMS {bbox-epsg-3857} is required", crs)
	}
	return "WebMercatorQuad", "EPSG:3857", nil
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
	if len(s) == 0 || len(s) > 64 {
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

func serveTilesManifest(
	w http.ResponseWriter,
	r *http.Request,
	tilesDir string,
	coastlineSummary PMTilesHeaderSummary,
	ogcManifests []OGCSourceManifestEntry,
) {
	entries, hasCustomCoastline := discoverLocalPMTiles(tilesDir)
	if !hasCustomCoastline {
		entries = append([]PMTilesManifestEntry{
			{
				ID:        "coastline",
				Name:      "Offline Global Coastline",
				URL:       "/tiles/" + BundledCoastlineArchiveName,
				Kind:      coastlineSummary.Kind,
				TileType:  coastlineSummary.TileType,
				Bundled:   true,
				SizeBytes: coastlineSummary.SizeBytes,
				MinZoom:   coastlineSummary.MinZoom,
				MaxZoom:   coastlineSummary.MaxZoom,
			},
		}, entries...)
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
	root, err := os.OpenRoot(tilesDir)
	if err != nil {
		return []PMTilesManifestEntry{}, false
	}
	defer func() { _ = root.Close() }()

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
	hasCustomCoastline := false
	for _, name := range names {
		info, lstatErr := root.Lstat(name)
		if lstatErr != nil || !info.Mode().IsRegular() {
			continue
		}
		f, openErr := root.Open(name)
		if openErr != nil {
			continue
		}
		summary, inspectErr := InspectPMTilesHeader(f, info.Size(), name)
		_ = f.Close()
		if inspectErr != nil {
			continue
		}
		if name == BundledCoastlineArchiveName {
			hasCustomCoastline = true
		}
		baseID := strings.TrimSuffix(name, ".pmtiles")
		out = append(out, PMTilesManifestEntry{
			ID:        baseID,
			Name:      baseID,
			URL:       "/tiles/" + name,
			Kind:      summary.Kind,
			TileType:  summary.TileType,
			Bundled:   false,
			SizeBytes: summary.SizeBytes,
			MinZoom:   summary.MinZoom,
			MaxZoom:   summary.MaxZoom,
		})
	}
	return out, hasCustomCoastline
}

func servePMTilesArchive(w http.ResponseWriter, r *http.Request, tilesDir, archiveName string, coastlineBytes []byte) {
	if tilesDir != "" {
		if root, err := os.OpenRoot(tilesDir); err == nil {
			defer func() { _ = root.Close() }()
			if info, lstatErr := root.Lstat(archiveName); lstatErr == nil {
				if !info.Mode().IsRegular() {
					http.NotFound(w, r)
					return
				}
				f, openErr := root.Open(archiveName)
				if openErr != nil {
					http.NotFound(w, r)
					return
				}
				defer func() { _ = f.Close() }()
				if _, hdrErr := InspectPMTilesHeader(f, info.Size(), archiveName); hdrErr != nil {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/vnd.pmtiles")
				http.ServeContent(w, r, archiveName, info.ModTime(), f)
				return
			}
		}
	}

	if archiveName == BundledCoastlineArchiveName {
		w.Header().Set("Content-Type", "application/vnd.pmtiles")
		http.ServeContent(w, r, BundledCoastlineArchiveName, bundledCoastlineMTime, bytes.NewReader(coastlineBytes))
		return
	}

	http.NotFound(w, r)
}

func serveAllowlistedOGC(
	w http.ResponseWriter,
	r *http.Request,
	cleanedPath string,
	ogcByID map[string]validatedOGCSource,
	client *http.Client,
	shutdownCtx context.Context,
) {
	for key := range r.URL.Query() {
		lowerKey := strings.ToLower(key)
		if lowerKey == "url" || lowerKey == "target" || lowerKey == "upstream" || lowerKey == "endpoint" {
			http.Error(w, "arbitrary upstream URL parameter forbidden", http.StatusBadRequest)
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
		http.NotFound(w, r)
		return
	}

	targetURL := *src.upstreamURL
	if subPath != "" && subPath != "/wms" {
		targetURL.Path = strings.TrimRight(src.upstreamURL.Path, "/") + subPath
	}
	mergedQuery := src.upstreamURL.Query()
	for k, vals := range r.URL.Query() {
		mergedQuery.Del(k)
		for _, v := range vals {
			mergedQuery.Add(k, v)
		}
	}
	targetURL.RawQuery = mergedQuery.Encode()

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
		http.Error(w, "invalid OGC upstream request", http.StatusBadGateway)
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
		http.Error(w, "OGC upstream unavailable", http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	for _, hdr := range []string{"Content-Type", "Cache-Control", "ETag", "Content-Range", "Accept-Ranges"} {
		if val := resp.Header.Get(hdr); val != "" {
			w.Header().Set(hdr, val)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, io.LimitReader(resp.Body, maxOGCProxyBodyBytes))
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
