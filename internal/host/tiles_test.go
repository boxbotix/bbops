// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func testTileIDToZXY(tileID uint64) (int, int, int) {
	z := 0
	for {
		nextBase := ((uint64(1) << (2 * (z + 1))) - 1) / 3
		if tileID < nextBase {
			break
		}
		z++
	}
	acc := ((uint64(1) << (2 * z)) - 1) / 3
	t := int64(tileID - acc)
	x := int64(0)
	y := int64(0)
	n := int64(1) << z
	for s := int64(1); s < n; s <<= 1 {
		rx := s & (t / 2)
		ry := s & (t ^ rx)
		if ry == 0 {
			if rx != 0 {
				x, y = s-1-y, s-1-x
			} else {
				x, y = y, x
			}
		}
		t /= 2
		x += rx
		y += ry
	}
	return z, int(x), int(y)
}

func tinyValidPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 12, G: 24, B: 48, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func TestPMTilesArchiveAndHilbertOracle(t *testing.T) {
	handLiterals := []struct {
		z, x, y int
		wantID  uint64
	}{
		{0, 0, 0, 0},
		{1, 0, 0, 1},
		{1, 0, 1, 2},
		{1, 1, 1, 3},
		{1, 1, 0, 4},
	}
	for _, tc := range handLiterals {
		got, err := ZXYToTileID(tc.z, tc.x, tc.y)
		if err != nil {
			t.Fatalf("ZXYToTileID(%d,%d,%d) unexpected err: %v", tc.z, tc.x, tc.y, err)
		}
		if got != tc.wantID {
			t.Fatalf("ZXYToTileID(%d,%d,%d) = %d, want %d", tc.z, tc.x, tc.y, got, tc.wantID)
		}
	}

	// Exhaustive round-trip against independent Hilbert inverse oracle across z=0..5 (1,365 tiles).
	var prevID uint64
	for z := 0; z <= 5; z++ {
		seenAtZ := make(map[uint64]struct{}, 1<<(2*z))
		dim := 1 << z
		for x := 0; x < dim; x++ {
			for y := 0; y < dim; y++ {
				id, err := ZXYToTileID(z, x, y)
				if err != nil {
					t.Fatalf("ZXYToTileID(%d,%d,%d): %v", z, x, y, err)
				}
				seenAtZ[id] = struct{}{}
				gz, gx, gy := testTileIDToZXY(id)
				if gz != z || gx != x || gy != y {
					t.Fatalf("Hilbert round-trip (%d,%d,%d) -> id=%d -> (%d,%d,%d)", z, x, y, id, gz, gx, gy)
				}
				if id > prevID {
					prevID = id
				}
			}
		}
		if len(seenAtZ) != dim*dim {
			t.Fatalf("zoom %d produced %d distinct Hilbert IDs, want %d", z, len(seenAtZ), dim*dim)
		}
	}

	if _, err := ZXYToTileID(-1, 0, 0); err == nil {
		t.Fatal("expected error for negative zoom")
	}
	if _, err := ZXYToTileID(27, 0, 0); err == nil {
		t.Fatal("expected error for zoom > 26")
	}
	if _, err := ZXYToTileID(2, 4, 0); err == nil {
		t.Fatal("expected error for x outside zoom bounds")
	}

	coastline, err := BundledCoastlinePMTiles()
	if err != nil {
		t.Fatalf("BundledCoastlinePMTiles: %v", err)
	}
	if len(coastline) <= PMTilesHeaderSize || len(coastline) >= MaxBundledCoastlineBytes {
		t.Fatalf("coastline size = %d, want in (%d, %d)", len(coastline), PMTilesHeaderSize, MaxBundledCoastlineBytes)
	}
	summary, err := InspectPMTilesHeader(bytes.NewReader(coastline), int64(len(coastline)), BundledCoastlineArchiveName)
	if err != nil {
		t.Fatalf("InspectPMTilesHeader(coastline): %v", err)
	}
	if summary.SpecVersion != 3 || summary.Kind != "vector" || summary.TileType != "mvt" || summary.MinZoom != 0 || summary.MaxZoom != 2 {
		t.Fatalf("unexpected coastline summary: %+v", summary)
	}
	if !slices.Equal(summary.VectorLayers, []string{"land", "coastline"}) {
		t.Fatalf("coastline VectorLayers = %v, want [land coastline]", summary.VectorLayers)
	}

	// Verify custom operator vector archive metadata discovery (both uncompressed and gzip metadata),
	// preserving exact non-empty layer IDs (including significant trailing spaces) and MLT tile type (6).
	roadsArchive, err := BuildSingleLayerVectorPMTiles("roads ", 0, 1, [][][2]float64{
		{{-122.43, 37.76}, {-122.41, 37.78}},
	})
	if err != nil {
		t.Fatalf("BuildSingleLayerVectorPMTiles: %v", err)
	}
	roadsSummary, err := InspectPMTilesHeader(bytes.NewReader(roadsArchive), int64(len(roadsArchive)), "survey.pmtiles")
	if err != nil {
		t.Fatalf("InspectPMTilesHeader(survey): %v", err)
	}
	if !slices.Equal(roadsSummary.VectorLayers, []string{"roads "}) {
		t.Fatalf("roadsSummary.VectorLayers = %q, want [\"roads \"]", roadsSummary.VectorLayers)
	}

	mltArchive, err := BuildPMTilesArchive(
		pmtilesTileTypeMLT,
		0,
		2,
		1,
		map[string]any{"vector_layers": []map[string]any{{"id": "roads"}, {"id": "roads "}}},
		[]PMTilesTile{{Z: 0, X: 0, Y: 0, Data: []byte("mlt-v1-tile")}},
	)
	if err != nil {
		t.Fatalf("BuildPMTilesArchive(MLT): %v", err)
	}
	mltSummary, err := InspectPMTilesHeader(bytes.NewReader(mltArchive), int64(len(mltArchive)), "tracks.pmtiles")
	if err != nil {
		t.Fatalf("InspectPMTilesHeader(MLT): %v", err)
	}
	if mltSummary.Kind != "vector" || mltSummary.TileType != "mlt" || !slices.Equal(mltSummary.VectorLayers, []string{"roads", "roads "}) {
		t.Fatalf("unexpected MLT summary: %+v", mltSummary)
	}

	// Build a PMTiles v3 header with gzip-compressed JSON metadata (internalComp == 2) and verify verbatim extraction.
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write([]byte(`{"vector_layers":[{"id":"harbors"},{"id":"harbors "},{"id":"lanes"},{"id":"harbors"}]}`))
	_ = gzw.Close()
	gzMeta := gzBuf.Bytes()
	roadsRootLen := binary.LittleEndian.Uint64(roadsArchive[16:24])
	roadsRootBytes := roadsArchive[PMTilesHeaderSize : PMTilesHeaderSize+int(roadsRootLen)]
	var gzArchive [PMTilesHeaderSize]byte
	copy(gzArchive[:], roadsArchive[:PMTilesHeaderSize])
	metaStart := uint64(PMTilesHeaderSize) + roadsRootLen
	tileStart := metaStart + uint64(len(gzMeta))
	binary.LittleEndian.PutUint64(gzArchive[24:32], metaStart)
	binary.LittleEndian.PutUint64(gzArchive[32:40], uint64(len(gzMeta)))
	binary.LittleEndian.PutUint64(gzArchive[40:48], tileStart)
	binary.LittleEndian.PutUint64(gzArchive[48:56], 0)
	binary.LittleEndian.PutUint64(gzArchive[56:64], tileStart)
	binary.LittleEndian.PutUint64(gzArchive[64:72], 4)
	gzArchive[97] = pmtilesCompGzip
	fullGz := append(append(append(gzArchive[:], roadsRootBytes...), gzMeta...), []byte("tile")...)
	gzSummary, err := InspectPMTilesHeader(bytes.NewReader(fullGz), int64(len(fullGz)), "harbor.pmtiles")
	if err != nil {
		t.Fatalf("InspectPMTilesHeader(gzip meta): %v", err)
	}
	if !slices.Equal(gzSummary.VectorLayers, []string{"harbors", "harbors ", "lanes"}) {
		t.Fatalf("gzip VectorLayers = %q, want [\"harbors\" \"harbors \" \"lanes\"]", gzSummary.VectorLayers)
	}

	// Structural header bounds validation: out-of-file section offsets/lengths and invalid compression bytes fail closed.
	structuralCorruptions := []struct {
		name   string
		mutate func([]byte)
	}{
		{
			name: "root directory offset past EOF",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[8:16], uint64(len(b)+512))
			},
		},
		{
			name: "root directory length zero",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[16:24], 0)
			},
		},
		{
			name: "metadata span exceeds EOF",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[32:40], uint64(len(b)))
			},
		},
		{
			name: "leaf directory span exceeds EOF",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[40:48], uint64(PMTilesHeaderSize))
				binary.LittleEndian.PutUint64(b[48:56], uint64(len(b)))
			},
		},
		{
			name: "tile data span exceeds EOF",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint64(b[64:72], uint64(len(b)))
			},
		},
		{
			name: "invalid compression code",
			mutate: func(b []byte) {
				b[98] = 9
			},
		},
	}
	for _, tc := range structuralCorruptions {
		bad := slices.Clone(coastline)
		tc.mutate(bad)
		if _, badErr := InspectPMTilesHeader(bytes.NewReader(bad), int64(len(bad)), "broken.pmtiles"); badErr == nil {
			t.Fatalf("InspectPMTilesHeader accepted %s", tc.name)
		}
	}

	demArchive, err := BuildTerrariumDEMPMTiles(0, 1, 125.5)
	if err != nil {
		t.Fatalf("BuildTerrariumDEMPMTiles: %v", err)
	}
	demSummary, err := InspectPMTilesHeader(bytes.NewReader(demArchive), int64(len(demArchive)), "terrain.pmtiles")
	if err != nil {
		t.Fatalf("InspectPMTilesHeader(dem): %v", err)
	}
	if demSummary.Kind != "raster-dem" || demSummary.TileType != "png" {
		t.Fatalf("demSummary = %+v, want kind=raster-dem tile_type=png", demSummary)
	}
	tileOff := binary.LittleEndian.Uint64(demArchive[56:64])
	tileLen := binary.LittleEndian.Uint64(demArchive[64:72])
	img, err := png.Decode(bytes.NewReader(demArchive[tileOff : tileOff+tileLen]))
	if err != nil {
		t.Fatalf("decode terrarium PNG tile: %v", err)
	}
	r16, g16, b16, _ := img.At(0, 0).RGBA()
	r8, g8, b8 := float64(r16>>8), float64(g16>>8), float64(b16>>8)
	decodedElev := (r8*256.0 + g8 + b8/256.0) - 32768.0
	if math.Abs(decodedElev-125.5) > 0.01 {
		t.Fatalf("decoded Terrarium elevation = %.4f, want 125.5", decodedElev)
	}
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func TestTilesMiddlewareOfflineRangeAndDirectoryValidation(t *testing.T) {
	uiDir := t.TempDir()
	const spaSentinel = "<!doctype html><title>bbops-spa-fallback</title>"
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte(spaSentinel), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	var ready atomic.Bool
	mw, err := NewUIMiddleware(uiDir, ready.Load, WebSocketProxyRoutes{})
	if err != nil {
		t.Fatalf("NewUIMiddleware: %v", err)
	}
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))

	// 1. Pre-ready /tiles/* returns 503 NOT READY; non-GET/HEAD returns 405.
	for _, p := range []string{"/tiles/manifest.json", "/tiles/coastline.pmtiles"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "NOT READY" {
			t.Fatalf("pre-ready GET %s = %d %q, want 503 NOT READY", p, rec.Code, rec.Body.String())
		}
	}
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/tiles/manifest.json", nil))
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /tiles/manifest.json = %d Allow=%q, want 405 GET, HEAD", postRec.Code, postRec.Header().Get("Allow"))
	}

	// 2. Post-ready cold boot serves embedded coastline manifest and HTTP 206 Partial Content.
	ready.Store(true)
	bundledCoastBytes, err := BundledCoastlinePMTiles()
	if err != nil {
		t.Fatalf("BundledCoastlinePMTiles: %v", err)
	}

	manRec := httptest.NewRecorder()
	handler.ServeHTTP(manRec, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
	if manRec.Code != http.StatusOK {
		t.Fatalf("GET /tiles/manifest.json = %d, want 200", manRec.Code)
	}
	var manifest TilesManifest
	if err := json.Unmarshal(manRec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if len(manifest.PMTiles) != 1 || !manifest.PMTiles[0].Bundled || manifest.PMTiles[0].URL != "/tiles/coastline.pmtiles" {
		t.Fatalf("unexpected default manifest PMTiles: %+v", manifest.PMTiles)
	}
	if !slices.Equal(manifest.PMTiles[0].VectorLayers, []string{"land", "coastline"}) {
		t.Fatalf("default coastline VectorLayers = %v, want [land coastline]", manifest.PMTiles[0].VectorLayers)
	}

	rangeReq := httptest.NewRequest(http.MethodGet, "/tiles/coastline.pmtiles", nil)
	rangeReq.Header.Set("Range", "bytes=0-126")
	rangeRec := httptest.NewRecorder()
	handler.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent {
		t.Fatalf("Range GET /tiles/coastline.pmtiles = %d, want 206", rangeRec.Code)
	}
	if rangeRec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want bytes", rangeRec.Header().Get("Accept-Ranges"))
	}
	body := rangeRec.Body.Bytes()
	if !bytes.Equal(body, bundledCoastBytes[:PMTilesHeaderSize]) {
		t.Fatalf("206 header slice mismatch against bundled coastline header")
	}

	// 3. Missing and traversal paths under /tiles/* never fall back to ui/build/index.html.
	badPaths := []struct {
		rawPath  string
		wantCode int
	}{
		{"/tiles/missing.pmtiles", http.StatusNotFound},
		{"/tiles/readme.txt", http.StatusNotFound},
		{"/tiles/../index.html", http.StatusBadRequest},
		{"/tiles/%2e%2e/index.html", http.StatusBadRequest},
		{"/tiles/sub/nested.pmtiles", http.StatusNotFound},
	}
	for _, tc := range badPaths {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.rawPath, nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.wantCode {
			t.Fatalf("GET %s = %d, want %d (body=%q)", tc.rawPath, rec.Code, tc.wantCode, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), spaSentinel) {
			t.Fatalf("GET %s leaked SPA index.html fallback", tc.rawPath)
		}
	}

	// 4. ValidateTilesDir rejects missing/file paths.
	if err := ValidateTilesDir(filepath.Join(t.TempDir(), "does-not-exist"), nil); err == nil {
		t.Fatal("ValidateTilesDir accepted nonexistent directory")
	}
	regularFile := filepath.Join(t.TempDir(), "file.pmtiles")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := ValidateTilesDir(regularFile, nil); err == nil {
		t.Fatal("ValidateTilesDir accepted regular file instead of directory")
	}

	// 5. Unusable local coastline.pmtiles (corrupt, bad-bounds, symlink, directory) never shadows bundled 206 bytes,
	// while ordinary symlinks/corrupt/out-of-bounds archives stay 404.
	demBytes, err := BuildTerrariumDEMPMTiles(0, 1, 240.0)
	if err != nil {
		t.Fatalf("BuildTerrariumDEMPMTiles: %v", err)
	}
	badRootArchive := slices.Clone(bundledCoastBytes)
	binary.LittleEndian.PutUint64(badRootArchive[8:16], uint64(len(bundledCoastBytes)+512))
	for _, shadowMode := range []string{"corrupt", "bad-bounds", "symlink", "directory"} {
		shadowDir := t.TempDir()
		demPath := filepath.Join(shadowDir, "hadr-dem.pmtiles")
		if err := os.WriteFile(demPath, demBytes, 0o600); err != nil {
			t.Fatalf("write hadr-dem.pmtiles: %v", err)
		}
		if err := os.WriteFile(filepath.Join(shadowDir, "corrupt.pmtiles"), []byte("not-a-pmtiles-header"), 0o600); err != nil {
			t.Fatalf("write corrupt.pmtiles: %v", err)
		}
		if err := os.WriteFile(filepath.Join(shadowDir, "bad-root.pmtiles"), badRootArchive, 0o600); err != nil {
			t.Fatalf("write bad-root.pmtiles: %v", err)
		}
		_ = os.Symlink(demPath, filepath.Join(shadowDir, "symlink-dem.pmtiles"))

		coastShadowPath := filepath.Join(shadowDir, BundledCoastlineArchiveName)
		switch shadowMode {
		case "corrupt":
			if err := os.WriteFile(coastShadowPath, []byte("damaged-local-coastline"), 0o600); err != nil {
				t.Fatalf("write corrupt coastline: %v", err)
			}
		case "bad-bounds":
			if err := os.WriteFile(coastShadowPath, badRootArchive, 0o600); err != nil {
				t.Fatalf("write bad-bounds coastline: %v", err)
			}
		case "symlink":
			if err := os.Symlink(demPath, coastShadowPath); err != nil {
				t.Fatalf("symlink coastline: %v", err)
			}
		case "directory":
			if err := os.Mkdir(coastShadowPath, 0o700); err != nil {
				t.Fatalf("mkdir coastline: %v", err)
			}
		}

		shadowMW, mwErr := NewUIMiddleware(uiDir, ready.Load, WebSocketProxyRoutes{TilesDir: shadowDir})
		if mwErr != nil {
			t.Fatalf("%s: NewUIMiddleware: %v", shadowMode, mwErr)
		}
		shadowHandler := shadowMW(http.NotFoundHandler())

		mRec := httptest.NewRecorder()
		shadowHandler.ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
		var m TilesManifest
		if err := json.Unmarshal(mRec.Body.Bytes(), &m); err != nil {
			t.Fatalf("%s: unmarshal manifest: %v", shadowMode, err)
		}
		if len(m.PMTiles) != 2 || m.PMTiles[0].ID != "coastline" || !m.PMTiles[0].Bundled || m.PMTiles[1].ID != "hadr-dem" {
			t.Fatalf("%s: manifest PMTiles = %+v, want [bundled coastline, hadr-dem]", shadowMode, m.PMTiles)
		}

		cReq := httptest.NewRequest(http.MethodGet, "/tiles/coastline.pmtiles", nil)
		cReq.Header.Set("Range", "bytes=0-126")
		cRec := httptest.NewRecorder()
		shadowHandler.ServeHTTP(cRec, cReq)
		if cRec.Code != http.StatusPartialContent || !bytes.Equal(cRec.Body.Bytes(), bundledCoastBytes[:PMTilesHeaderSize]) {
			t.Fatalf("%s: Range /tiles/coastline.pmtiles = %d (match=%v), want 206 matching bundled header", shadowMode, cRec.Code, bytes.Equal(cRec.Body.Bytes(), bundledCoastBytes[:PMTilesHeaderSize]))
		}

		for _, refused := range []string{"/tiles/symlink-dem.pmtiles", "/tiles/corrupt.pmtiles", "/tiles/bad-root.pmtiles"} {
			rec := httptest.NewRecorder()
			shadowHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, refused, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s: GET %s = %d, want 404 refusal", shadowMode, refused, rec.Code)
			}
		}
	}

	// 6. Public layer ID canonicalization & deduplication across mixed-case, leading-underscore,
	// reserved "none", long stems, and PMTiles/OGC stem collisions while preserving exact URLs.
	idDir := t.TempDir()
	roadsBytes, err := BuildSingleLayerVectorPMTiles("roads", 0, 1, [][][2]float64{{{-122.42, 37.77}, {-122.41, 37.78}}})
	if err != nil {
		t.Fatalf("BuildSingleLayerVectorPMTiles: %v", err)
	}
	longStem := strings.Repeat("harborsector", 6) // 72 chars > 64
	testArchives := []string{
		"NorthSea.pmtiles",
		"_survey.pmtiles",
		"survey.pmtiles",
		"none.pmtiles",
		"chart.pmtiles",
		longStem + ".pmtiles",
	}
	for _, fn := range testArchives {
		if err := os.WriteFile(filepath.Join(idDir, fn), roadsBytes, 0o600); err != nil {
			t.Fatalf("write %s: %v", fn, err)
		}
	}
	idHandler, err := NewTilesHandler(TilesOptions{
		TilesDir: idDir,
		OGCSources: []OGCSourceConfig{
			{
				ID:          "chart",
				Name:        "ENC Chart",
				Protocol:    "wms",
				Layers:      "enc",
				UpstreamURL: "https://charts.example.org/wms",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewTilesHandler(idDir): %v", err)
	}
	idManRec := httptest.NewRecorder()
	idHandler.ServeHTTP(idManRec, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
	var idMan TilesManifest
	if err := json.Unmarshal(idManRec.Body.Bytes(), &idMan); err != nil {
		t.Fatalf("unmarshal idMan: %v", err)
	}

	seenAllIDs := make(map[string]struct{})
	for _, ogc := range idMan.OGCSources {
		if !isValidTileSlug(ogc.ID) {
			t.Fatalf("OGC ID %q failed isValidTileSlug", ogc.ID)
		}
		seenAllIDs[ogc.ID] = struct{}{}
	}
	urlByID := make(map[string]string)
	for _, pm := range idMan.PMTiles {
		if !isValidTileSlug(pm.ID) {
			t.Fatalf("PMTiles ID %q (from %s) failed non-reserved lowercase slug check", pm.ID, pm.URL)
		}
		if _, dup := seenAllIDs[pm.ID]; dup {
			t.Fatalf("duplicate public layer ID %q across PMTiles and OGC manifest", pm.ID)
		}
		seenAllIDs[pm.ID] = struct{}{}
		urlByID[pm.ID] = pm.URL
	}
	if urlByID["northsea"] != "/tiles/NorthSea.pmtiles" {
		t.Fatalf("northsea URL = %q, want /tiles/NorthSea.pmtiles", urlByID["northsea"])
	}
	if urlByID["layer-none"] != "/tiles/none.pmtiles" {
		t.Fatalf("layer-none URL = %q, want /tiles/none.pmtiles", urlByID["layer-none"])
	}
	if urlByID["chart-2"] != "/tiles/chart.pmtiles" {
		t.Fatalf("chart-2 URL = %q, want /tiles/chart.pmtiles (deduplicated against OGC chart)", urlByID["chart-2"])
	}
	if urlByID["survey"] != "/tiles/_survey.pmtiles" || urlByID["survey-2"] != "/tiles/survey.pmtiles" {
		t.Fatalf("survey IDs = (%q, %q), want /tiles/_survey.pmtiles and /tiles/survey.pmtiles", urlByID["survey"], urlByID["survey-2"])
	}
	// Verify actual mixed-case and underscore archive URLs serve 206 Partial Content.
	for _, archiveURL := range []string{"/tiles/NorthSea.pmtiles", "/tiles/_survey.pmtiles", "/tiles/none.pmtiles"} {
		rReq := httptest.NewRequest(http.MethodGet, archiveURL, nil)
		rReq.Header.Set("Range", "bytes=0-126")
		rRec := httptest.NewRecorder()
		idHandler.ServeHTTP(rRec, rReq)
		if rRec.Code != http.StatusPartialContent {
			t.Fatalf("Range GET %s = %d, want 206", archiveURL, rRec.Code)
		}
	}

	// 7. PMTiles v3 §3.3 compression codes 0 (Unknown) and 1 (None) across (0,0), (0,1), (1,0), and (1,1)
	// are discovered in /tiles/manifest.json and served via 206 Partial Content, while undefined > 4 stays 404.
	compDir := t.TempDir()
	trailingRoadsBytes, err := BuildSingleLayerVectorPMTiles("roads ", 0, 1, [][][2]float64{{{-122.42, 37.77}, {-122.41, 37.78}}})
	if err != nil {
		t.Fatalf("BuildSingleLayerVectorPMTiles(trailing): %v", err)
	}
	compPairs := []struct {
		name         string
		internalComp uint8
		tileComp     uint8
		valid        bool
	}{
		{"comp-0-0", 0, 0, true},
		{"comp-0-1", 0, 1, true},
		{"comp-1-0", 1, 0, true},
		{"comp-1-1", 1, 1, true},
		{"comp-0-5", 0, 5, false},
		{"comp-5-1", 5, 1, false},
	}
	expectedHeadersByName := make(map[string][]byte, len(compPairs))
	for _, cp := range compPairs {
		archiveCopy := slices.Clone(trailingRoadsBytes)
		archiveCopy[97] = cp.internalComp
		archiveCopy[98] = cp.tileComp
		expectedHeadersByName[cp.name] = slices.Clone(archiveCopy[:PMTilesHeaderSize])
		if err := os.WriteFile(filepath.Join(compDir, cp.name+".pmtiles"), archiveCopy, 0o600); err != nil {
			t.Fatalf("write %s.pmtiles: %v", cp.name, err)
		}
	}
	compHandler, err := NewTilesHandler(TilesOptions{TilesDir: compDir})
	if err != nil {
		t.Fatalf("NewTilesHandler(compDir): %v", err)
	}
	compManRec := httptest.NewRecorder()
	compHandler.ServeHTTP(compManRec, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
	var compMan TilesManifest
	if err := json.Unmarshal(compManRec.Body.Bytes(), &compMan); err != nil {
		t.Fatalf("unmarshal compMan: %v", err)
	}
	manifestByID := make(map[string]PMTilesManifestEntry, len(compMan.PMTiles))
	for _, pm := range compMan.PMTiles {
		manifestByID[pm.ID] = pm
	}
	for _, cp := range compPairs {
		pmEntry, listed := manifestByID[cp.name]
		rReq := httptest.NewRequest(http.MethodGet, "/tiles/"+cp.name+".pmtiles", nil)
		rReq.Header.Set("Range", "bytes=0-126")
		rRec := httptest.NewRecorder()
		compHandler.ServeHTTP(rRec, rReq)
		if cp.valid {
			if !listed {
				t.Fatalf("%s (%d,%d) missing from /tiles/manifest.json", cp.name, cp.internalComp, cp.tileComp)
			}
			if !slices.Equal(pmEntry.VectorLayers, []string{"roads "}) {
				t.Fatalf("%s VectorLayers = %q, want [\"roads \"]", cp.name, pmEntry.VectorLayers)
			}
			if rRec.Code != http.StatusPartialContent || !bytes.Equal(rRec.Body.Bytes(), expectedHeadersByName[cp.name]) {
				t.Fatalf("Range GET /tiles/%s.pmtiles = %d (headerMatch=%v), want 206 matching header", cp.name, rRec.Code, bytes.Equal(rRec.Body.Bytes(), expectedHeadersByName[cp.name]))
			}
		} else {
			if listed {
				t.Fatalf("invalid compression archive %s (%d,%d) was listed in manifest", cp.name, cp.internalComp, cp.tileComp)
			}
			if rRec.Code != http.StatusNotFound {
				t.Fatalf("Range GET /tiles/%s.pmtiles = %d, want 404", cp.name, rRec.Code)
			}
		}
	}
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func TestOGCEdgeValidationAndAllowlistedProxy(t *testing.T) {
	rejected := []struct {
		name string
		cfg  OGCSourceConfig
		want string
	}{
		{
			name: "WorldCRS84Quad WMTS",
			cfg: OGCSourceConfig{
				ID:            "coalition-wmts",
				Protocol:      "wmts",
				UpstreamURL:   "https://maps.example.mil/wmts",
				Layers:        "chart",
				TileMatrixSet: "WorldCRS84Quad",
			},
			want: "WorldCRS84Quad",
		},
		{
			name: "EPSG:4326 OGC API Tiles",
			cfg: OGCSourceConfig{
				ID:          "legacy-ogc-tiles",
				Protocol:    "ogc-tiles",
				UpstreamURL: "https://maps.example.mil/tiles",
				CRS:         "EPSG:4326",
			},
			want: "EPSG:4326",
		},
		{
			name: "EPSG:4326 WMS without 3857",
			cfg: OGCSourceConfig{
				ID:          "legacy-wms",
				Protocol:    "wms",
				UpstreamURL: "https://maps.example.mil/wms",
				Layers:      "ortho",
				CRS:         "EPSG:4326",
			},
			want: "EPSG:4326",
		},
		{
			name: "non-HTTP scheme",
			cfg: OGCSourceConfig{
				ID:          "file-leak",
				Protocol:    "ogc-tiles",
				UpstreamURL: "file:///etc/passwd",
			},
			want: "scheme",
		},
		{
			name: "reserved 'none' source ID",
			cfg: OGCSourceConfig{
				ID:          "none",
				Protocol:    "ogc-tiles",
				UpstreamURL: "https://maps.example.mil/tiles",
			},
			want: "invalid OGC source id",
		},
		{
			name: "WMTS KVP without layers",
			cfg: OGCSourceConfig{
				ID:          "wmts-nolayer",
				Protocol:    "wmts",
				UpstreamURL: "https://maps.example.mil/wmts",
			},
			want: "layers is required",
		},
		{
			name: "partial tile template missing {x}",
			cfg: OGCSourceConfig{
				ID:          "partial-tpl",
				Protocol:    "ogc-tiles",
				UpstreamURL: "https://maps.example.mil/tiles/{z}/{y}.pbf",
			},
			want: "all three",
		},
		{
			name: "vector WMTS with raster image/png format",
			cfg: OGCSourceConfig{
				ID:           "vec-png-wmts",
				Protocol:     "wmts",
				Kind:         "vector",
				Layers:       "roads",
				VectorLayers: []string{"roads"},
				Format:       "image/png",
				UpstreamURL:  "https://maps.example.mil/wmts",
			},
			want: "incompatible format",
		},
		{
			name: "vector OGC Tiles with conflicting mlt encoding and mvt format",
			cfg: OGCSourceConfig{
				ID:           "vec-conflict",
				Protocol:     "ogc-tiles",
				Kind:         "vector",
				VectorLayers: []string{"roads"},
				Encoding:     "mlt",
				Format:       "application/vnd.mapbox-vector-tile",
				UpstreamURL:  "https://maps.example.mil/tiles",
			},
			want: "conflicts",
		},
		{
			name: "vector OGC Tiles without vector_layers",
			cfg: OGCSourceConfig{
				ID:          "vec-missing-layers",
				Protocol:    "ogc-tiles",
				Kind:        "vector",
				UpstreamURL: "https://maps.example.mil/tiles",
			},
			want: "non-empty vector_layers is required",
		},
		{
			name: "vector WMTS with empty vector_layers string",
			cfg: OGCSourceConfig{
				ID:           "vec-empty-layer-entry",
				Protocol:     "wmts",
				Kind:         "vector",
				Layers:       "service_layer",
				VectorLayers: []string{"roads", ""},
				UpstreamURL:  "https://maps.example.mil/wmts",
			},
			want: "vector_layers entries must be non-empty",
		},
		{
			name: "raster OGC Tiles with vector_layers",
			cfg: OGCSourceConfig{
				ID:           "ras-with-veclayers",
				Protocol:     "ogc-tiles",
				Kind:         "raster",
				VectorLayers: []string{"roads"},
				UpstreamURL:  "https://maps.example.mil/tiles",
			},
			want: "vector_layers is only supported for kind \"vector\"",
		},
		{
			name: "raster WMTS with vector MVT format",
			cfg: OGCSourceConfig{
				ID:          "ras-mvt-wmts",
				Protocol:    "wmts",
				Kind:        "raster",
				Layers:      "ortho",
				Format:      "application/vnd.mapbox-vector-tile",
				UpstreamURL: "https://maps.example.mil/wmts",
			},
			want: "incompatible format",
		},
	}
	for _, tc := range rejected {
		err := ValidateOGCSource(tc.cfg)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: ValidateOGCSource err = %v, want diagnostic containing %q", tc.name, err, tc.want)
		}
	}

	const (
		secretBearer = "Bearer secret_ogc_token_774411"
		secretAPIKey = "apikey_secret_992200"
	)
	pngPayload := tinyValidPNGBytes(t)
	var receivedAuth, receivedKey, receivedPath, receivedEscapedPath string
	var receivedQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		receivedKey = r.URL.Query().Get("apikey")
		receivedPath = r.URL.Path
		receivedEscapedPath = r.URL.EscapedPath()
		receivedQuery = r.URL.RawQuery

		switch {
		case r.URL.Path == "/wmts":
			q := r.URL.Query()
			if q.Get("SERVICE") != "WMTS" ||
				q.Get("REQUEST") != "GetTile" ||
				q.Get("VERSION") != "1.0.0" ||
				q.Get("TILEMATRIX") == "" ||
				q.Get("TILEROW") == "" ||
				q.Get("TILECOL") == "" {
				http.Error(w, "<html>invalid WMTS GetTile request</html>", http.StatusBadRequest)
				return
			}
			switch q.Get("FORMAT") {
			case "application/vnd.mapbox-vector-tile":
				if q.Get("LAYER") != "roads " {
					http.Error(w, "unexpected vector WMTS layer", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/vnd.mapbox-vector-tile")
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write([]byte("wmts-mvt-payload"))
				}
			case "application/vnd.maplibre-tile":
				if q.Get("LAYER") != "tracks" {
					http.Error(w, "unexpected MLT WMTS layer", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/vnd.maplibre-tile")
				w.Header().Set("Content-Length", "16")
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write([]byte("wmts-mlt-payload"))
				}
			default:
				if q.Get("LAYER") != "chart" || q.Get("TILEMATRIXSET") != "GoogleMapsCompatible" {
					http.Error(w, "<html>invalid raster WMTS GetTile request</html>", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "image/png")
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(pngPayload)
				}
			}

		case strings.HasPrefix(r.URL.Path, "/wmts-rest/"):
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pngPayload)

		case strings.HasPrefix(r.URL.Path, "/collections/basemap/tiles/WebMercatorQuad/"):
			w.Header().Set("Content-Type", "application/vnd.mapbox-vector-tile")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("mvt-tile-payload"))

		case strings.HasPrefix(r.URL.EscapedPath(), "/collections/north%23survey/tiles/WebMercatorQuad/"):
			w.Header().Set("Content-Type", "application/vnd.maplibre-tile")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte("escaped-mlt-payload"))
			}

		case r.URL.EscapedPath() == "/collections/north%23survey/items":
			w.Header().Set("Content-Type", "application/geo+json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[]}`))

		case strings.HasPrefix(r.URL.Path, "/custom-xyz/"):
			w.Header().Set("Content-Type", "application/vnd.mapbox-vector-tile")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("xyz-mvt-payload"))

		case strings.HasPrefix(r.URL.Path, "/mlt-xyz/") && strings.HasSuffix(r.URL.Path, ".mlt"):
			w.Header().Set("Content-Type", "application/vnd.maplibre-tile")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("xyz-mlt-payload"))

		case strings.HasPrefix(r.URL.Path, "/wmts-rest-mlt/") && strings.HasSuffix(r.URL.Path, ".mlt"):
			w.Header().Set("Content-Type", "application/vnd.maplibre-tile")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("wmts-rest-mlt-payload"))

		case r.URL.Path == "/collections/samplingFeatures/items":
			w.Header().Set("Content-Type", "application/geo+json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[]}`))

		default:
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<html>unexpected upstream path</html>"))
		}
	}))
	defer upstream.Close()

	validSources := []OGCSourceConfig{
		{
			ID:            "tactical-mvt",
			Name:          "Tactical Vector Tiles",
			Protocol:      "ogc-tiles",
			Kind:          "vector",
			VectorLayers:  []string{"roads", "roads "},
			UpstreamURL:   upstream.URL + "/collections/basemap?apikey=" + secretAPIKey,
			TileMatrixSet: "WebMercatorQuad",
			CRS:           "EPSG:3857",
			Headers:       map[string]string{"Authorization": secretBearer},
		},
		{
			ID:            "custom-xyz-mvt",
			Name:          "Custom XYZ OGC Tiles",
			Protocol:      "ogc-tiles",
			Kind:          "vector",
			VectorLayers:  []string{"tracks"},
			UpstreamURL:   upstream.URL + "/custom-xyz/{tileMatrixSetId}/{z}/{x}/{y}.pbf",
			TileMatrixSet: "WebMercatorQuad",
		},
		{
			ID:            "chart-wmts-kvp",
			Name:          "Harbor WMTS KVP",
			Protocol:      "wmts",
			Kind:          "raster",
			Layers:        "chart",
			TileMatrixSet: "GoogleMapsCompatible",
			Format:        "image/png",
			UpstreamURL:   upstream.URL + "/wmts?apikey=" + secretAPIKey,
			Headers:       map[string]string{"Authorization": secretBearer},
		},
		{
			ID:            "chart-wmts-rest",
			Name:          "Harbor WMTS REST",
			Protocol:      "wmts",
			Kind:          "raster",
			UpstreamURL:   upstream.URL + "/wmts-rest/chart/{TileMatrixSet}/{TileMatrix}/{TileRow}/{TileCol}.png",
			TileMatrixSet: "WebMercatorQuad",
		},
		{
			ID:          "noaa-wms",
			Name:        "NOAA Chart WMS",
			Protocol:    "wms",
			Layers:      "enc_chart",
			UpstreamURL: upstream.URL + "/wms?apikey=" + secretAPIKey,
			CRS:         "EPSG:3857",
			Headers:     map[string]string{"Authorization": secretBearer},
		},
		{
			ID:          "csapi-footprints",
			Name:        "CS API SamplingFeatures",
			Protocol:    "ogc-features",
			UpstreamURL: upstream.URL + "/collections/samplingFeatures/items",
			CRS:         "CRS84",
		},
		{
			ID:            "escaped-collection-mlt",
			Name:          "Escaped Collection MLT Tiles",
			Protocol:      "ogc-tiles",
			Kind:          "vector",
			VectorLayers:  []string{"survey"},
			Encoding:      "mlt",
			UpstreamURL:   upstream.URL + "/collections/north%23survey?apikey=" + secretAPIKey,
			TileMatrixSet: "WebMercatorQuad",
		},
		{
			ID:          "escaped-features",
			Name:        "Escaped Collection Features",
			Protocol:    "ogc-features",
			UpstreamURL: upstream.URL + "/collections/north%23survey?apikey=" + secretAPIKey,
			CRS:         "CRS84",
		},
		{
			ID:            "vec-wmts-mvt",
			Name:          "Vector WMTS MVT",
			Protocol:      "wmts",
			Kind:          "vector",
			Layers:        "roads ",
			VectorLayers:  []string{"roads", "roads "},
			TileMatrixSet: "WebMercatorQuad",
			UpstreamURL:   upstream.URL + "/wmts?apikey=" + secretAPIKey,
		},
		{
			ID:            "vec-wmts-mlt",
			Name:          "Vector WMTS MLT",
			Protocol:      "wmts",
			Kind:          "vector",
			Encoding:      "mlt",
			Layers:        "tracks",
			VectorLayers:  []string{"tracks"},
			TileMatrixSet: "WebMercatorQuad",
			UpstreamURL:   upstream.URL + "/wmts?apikey=" + secretAPIKey,
		},
		{
			ID:            "contours-ogc-mlt",
			Name:          "Contours OGC Tiles MLT by Extension",
			Protocol:      "ogc-tiles",
			Kind:          "vector",
			VectorLayers:  []string{"contours", "contours "},
			UpstreamURL:   upstream.URL + "/mlt-xyz/{z}/{x}/{y}.mlt?apikey=" + secretAPIKey,
			TileMatrixSet: "WebMercatorQuad",
		},
		{
			ID:            "contours-wmts-rest-mlt",
			Name:          "Contours RESTful WMTS MLT by Extension",
			Protocol:      "wmts",
			Kind:          "vector",
			VectorLayers:  []string{"contours"},
			UpstreamURL:   upstream.URL + "/wmts-rest-mlt/{TileMatrixSet}/{TileMatrix}/{TileRow}/{TileCol}.mlt?apikey=" + secretAPIKey,
			TileMatrixSet: "WebMercatorQuad",
		},
	}

	// Default SSRF guard blocks loopback upstream when AllowLoopbackUpstream is false.
	blockedHandler, err := NewTilesHandler(TilesOptions{
		OGCSources:            validSources,
		AllowLoopbackUpstream: false,
		ShutdownCtx:           context.Background(),
	})
	if err != nil {
		t.Fatalf("NewTilesHandler(blocked loopback): %v", err)
	}
	blockedRec := httptest.NewRecorder()
	blockedHandler.ServeHTTP(blockedRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/tactical-mvt/tile/2/1/0", nil))
	if blockedRec.Code != http.StatusBadGateway {
		t.Fatalf("loopback upstream with AllowLoopbackUpstream=false returned %d, want 502", blockedRec.Code)
	}

	handler, err := NewTilesHandler(TilesOptions{
		OGCSources:            validSources,
		AllowLoopbackUpstream: true,
		ShutdownCtx:           context.Background(),
	})
	if err != nil {
		t.Fatalf("NewTilesHandler(allow loopback): %v", err)
	}

	manRec := httptest.NewRecorder()
	handler.ServeHTTP(manRec, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
	manRaw := manRec.Body.String()
	if strings.Contains(manRaw, secretBearer) || strings.Contains(manRaw, secretAPIKey) || strings.Contains(manRaw, upstream.URL) {
		t.Fatalf("manifest leaked upstream secret or URL:\n%s", manRaw)
	}
	var man TilesManifest
	if err := json.Unmarshal(manRec.Body.Bytes(), &man); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if len(man.OGCSources) != 12 {
		t.Fatalf("expected 12 OGC manifest entries, got %d", len(man.OGCSources))
	}
	if man.OGCSources[0].Encoding != "mvt" || !slices.Equal(man.OGCSources[0].VectorLayers, []string{"roads", "roads "}) {
		t.Fatalf("tactical-mvt manifest = %+v, want encoding=mvt vector_layers=[roads, \"roads \"]", man.OGCSources[0])
	}

	// 1. Default OGC API - Tiles appends /tiles/{tileMatrixSetId}/{z}/{y}/{x}.
	proxyRec := httptest.NewRecorder()
	handler.ServeHTTP(proxyRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/tactical-mvt/tile/2/1/0", nil))
	if proxyRec.Code != http.StatusOK || proxyRec.Body.String() != "mvt-tile-payload" {
		t.Fatalf("proxied OGC tile = %d %q, want 200 mvt-tile-payload", proxyRec.Code, proxyRec.Body.String())
	}
	if receivedAuth != secretBearer || receivedKey != secretAPIKey || receivedPath != "/collections/basemap/tiles/WebMercatorQuad/2/1/0" {
		t.Fatalf("OGC Tiles upstream received auth=%q key=%q path=%q", receivedAuth, receivedKey, receivedPath)
	}

	// 2. Custom {z}/{x}/{y} OGC API - Tiles template maps /tile/{z}/{y}/{x} (z=2, y=3, x=1) -> /custom-xyz/WebMercatorQuad/2/1/3.pbf.
	xyzRec := httptest.NewRecorder()
	handler.ServeHTTP(xyzRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/custom-xyz-mvt/tile/2/3/1", nil))
	if xyzRec.Code != http.StatusOK || xyzRec.Body.String() != "xyz-mvt-payload" || receivedPath != "/custom-xyz/WebMercatorQuad/2/1/3.pbf" {
		t.Fatalf("custom XYZ OGC tile = %d %q path=%q, want 200 path=/custom-xyz/WebMercatorQuad/2/1/3.pbf", xyzRec.Code, xyzRec.Body.String(), receivedPath)
	}

	// 3. Strict WMTS KVP GetTile template discovered from manifest hits /wmts with full GetTile parameters.
	wmtsKvpTpl := man.OGCSources[2].TileTemplate
	if !strings.Contains(wmtsKvpTpl, "REQUEST=GetTile") || !strings.Contains(wmtsKvpTpl, "LAYER=chart") || !strings.Contains(wmtsKvpTpl, "TILEMATRIXSET=GoogleMapsCompatible") {
		t.Fatalf("WMTS KVP manifest template missing GetTile params: %q", wmtsKvpTpl)
	}
	wmtsReqURL := strings.NewReplacer("{z}", "3", "{y}", "2", "{x}", "1").Replace(wmtsKvpTpl)
	wmtsRec := httptest.NewRecorder()
	handler.ServeHTTP(wmtsRec, httptest.NewRequest(http.MethodGet, wmtsReqURL, nil))
	if wmtsRec.Code != http.StatusOK || !bytes.Equal(wmtsRec.Body.Bytes(), pngPayload) {
		t.Fatalf("WMTS KVP GetTile = %d bodyLen=%d, want 200 PNG (query=%q)", wmtsRec.Code, wmtsRec.Body.Len(), receivedQuery)
	}
	if receivedPath != "/wmts" || receivedKey != secretAPIKey || receivedAuth != secretBearer {
		t.Fatalf("WMTS KVP upstream path=%q key=%q auth=%q", receivedPath, receivedKey, receivedAuth)
	}

	// 4. WMTS RESTful template expands {TileMatrixSet}/{TileMatrix}/{TileRow}/{TileCol}.
	wmtsRestRec := httptest.NewRecorder()
	handler.ServeHTTP(wmtsRestRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/chart-wmts-rest/tile/3/2/1", nil))
	if wmtsRestRec.Code != http.StatusOK || receivedPath != "/wmts-rest/chart/WebMercatorQuad/3/2/1.png" {
		t.Fatalf("WMTS REST = %d path=%q, want 200 /wmts-rest/chart/WebMercatorQuad/3/2/1.png", wmtsRestRec.Code, receivedPath)
	}

	// 4b. Escaped collection paths (%23) on ogc-tiles and ogc-features preserve %23 + configured query,
	// and vector WMTS KVP defaults to MVT (or MLT when encoding=mlt) while preserving trailing-space LAYER verbatim.
	escTileRec := httptest.NewRecorder()
	handler.ServeHTTP(escTileRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/escaped-collection-mlt/tile/2/1/0", nil))
	if escTileRec.Code != http.StatusOK || escTileRec.Body.String() != "escaped-mlt-payload" {
		t.Fatalf("escaped OGC MLT tile = %d %q (escapedPath=%q)", escTileRec.Code, escTileRec.Body.String(), receivedEscapedPath)
	}
	if receivedEscapedPath != "/collections/north%23survey/tiles/WebMercatorQuad/2/1/0" || receivedKey != secretAPIKey {
		t.Fatalf("escaped OGC tile upstream escapedPath=%q key=%q", receivedEscapedPath, receivedKey)
	}
	if ct := escTileRec.Header().Get("Content-Type"); ct != "application/vnd.maplibre-tile" {
		t.Fatalf("escaped MLT Content-Type = %q, want application/vnd.maplibre-tile", ct)
	}

	escFeatRec := httptest.NewRecorder()
	handler.ServeHTTP(escFeatRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/escaped-features/items", nil))
	if escFeatRec.Code != http.StatusOK || receivedEscapedPath != "/collections/north%23survey/items" || receivedKey != secretAPIKey {
		t.Fatalf("escaped OGC features = %d escapedPath=%q key=%q", escFeatRec.Code, receivedEscapedPath, receivedKey)
	}

	vecWmtsMvtEntry := man.OGCSources[8]
	if vecWmtsMvtEntry.Layers != "roads " || vecWmtsMvtEntry.Encoding != "mvt" || !slices.Equal(vecWmtsMvtEntry.VectorLayers, []string{"roads", "roads "}) || !strings.Contains(vecWmtsMvtEntry.TileTemplate, "FORMAT=application%2Fvnd.mapbox-vector-tile") {
		t.Fatalf("vec-wmts-mvt manifest = %+v, want Layers=%q encoding=mvt vector_layers=[roads, \"roads \"] and MVT FORMAT", vecWmtsMvtEntry, "roads ")
	}
	vecWmtsMvtURL := strings.NewReplacer("{z}", "2", "{y}", "1", "{x}", "0").Replace(vecWmtsMvtEntry.TileTemplate)
	vecWmtsMvtRec := httptest.NewRecorder()
	handler.ServeHTTP(vecWmtsMvtRec, httptest.NewRequest(http.MethodGet, vecWmtsMvtURL, nil))
	if vecWmtsMvtRec.Code != http.StatusOK || vecWmtsMvtRec.Body.String() != "wmts-mvt-payload" {
		t.Fatalf("vec-wmts-mvt GetTile = %d %q", vecWmtsMvtRec.Code, vecWmtsMvtRec.Body.String())
	}

	vecWmtsMltEntry := man.OGCSources[9]
	if vecWmtsMltEntry.Encoding != "mlt" || vecWmtsMltEntry.Format != "application/vnd.maplibre-tile" || !slices.Equal(vecWmtsMltEntry.VectorLayers, []string{"tracks"}) || !strings.Contains(vecWmtsMltEntry.TileTemplate, "FORMAT=application%2Fvnd.maplibre-tile") {
		t.Fatalf("vec-wmts-mlt manifest = %+v, want encoding=mlt vector_layers=[tracks] and MLT FORMAT", vecWmtsMltEntry)
	}
	vecWmtsMltURL := strings.NewReplacer("{z}", "2", "{y}", "1", "{x}", "0").Replace(vecWmtsMltEntry.TileTemplate)
	vecWmtsMltRec := httptest.NewRecorder()
	handler.ServeHTTP(vecWmtsMltRec, httptest.NewRequest(http.MethodGet, vecWmtsMltURL, nil))
	if vecWmtsMltRec.Code != http.StatusOK || vecWmtsMltRec.Body.String() != "wmts-mlt-payload" || vecWmtsMltRec.Header().Get("Content-Type") != "application/vnd.maplibre-tile" {
		t.Fatalf("vec-wmts-mlt GetTile = %d ct=%q body=%q", vecWmtsMltRec.Code, vecWmtsMltRec.Header().Get("Content-Type"), vecWmtsMltRec.Body.String())
	}
	vecWmtsMltHeadRec := httptest.NewRecorder()
	handler.ServeHTTP(vecWmtsMltHeadRec, httptest.NewRequest(http.MethodHead, vecWmtsMltURL, nil))
	if vecWmtsMltHeadRec.Code != http.StatusOK || vecWmtsMltHeadRec.Body.Len() != 0 || vecWmtsMltHeadRec.Header().Get("Content-Type") != "application/vnd.maplibre-tile" {
		t.Fatalf("vec-wmts-mlt HEAD GetTile = %d ct=%q len=%d", vecWmtsMltHeadRec.Code, vecWmtsMltHeadRec.Header().Get("Content-Type"), vecWmtsMltHeadRec.Body.Len())
	}

	// 4c. Upstream .mlt path suffix resolves encoding="mlt" before proxy URL replacement across OGC Tiles and RESTful WMTS.
	ogcMltExtEntry := man.OGCSources[10]
	if ogcMltExtEntry.Encoding != "mlt" || ogcMltExtEntry.Format != "application/vnd.maplibre-tile" || ogcMltExtEntry.TileTemplate != "/tiles/ogc/contours-ogc-mlt/tile/{z}/{y}/{x}" || !slices.Equal(ogcMltExtEntry.VectorLayers, []string{"contours", "contours "}) {
		t.Fatalf("contours-ogc-mlt manifest = %+v, want encoding=mlt extensionless proxy template and verbatim vector_layers", ogcMltExtEntry)
	}
	ogcMltExtRec := httptest.NewRecorder()
	handler.ServeHTTP(ogcMltExtRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/contours-ogc-mlt/tile/2/3/1", nil))
	if ogcMltExtRec.Code != http.StatusOK || ogcMltExtRec.Body.String() != "xyz-mlt-payload" || receivedPath != "/mlt-xyz/2/1/3.mlt" {
		t.Fatalf("contours-ogc-mlt proxy = %d %q path=%q", ogcMltExtRec.Code, ogcMltExtRec.Body.String(), receivedPath)
	}

	wmtsRestMltEntry := man.OGCSources[11]
	if wmtsRestMltEntry.Encoding != "mlt" || wmtsRestMltEntry.Format != "application/vnd.maplibre-tile" || wmtsRestMltEntry.TileTemplate != "/tiles/ogc/contours-wmts-rest-mlt/tile/{z}/{y}/{x}" || !slices.Equal(wmtsRestMltEntry.VectorLayers, []string{"contours"}) {
		t.Fatalf("contours-wmts-rest-mlt manifest = %+v, want encoding=mlt extensionless proxy template and vector_layers=[contours]", wmtsRestMltEntry)
	}
	wmtsRestMltRec := httptest.NewRecorder()
	handler.ServeHTTP(wmtsRestMltRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/contours-wmts-rest-mlt/tile/2/3/1", nil))
	if wmtsRestMltRec.Code != http.StatusOK || wmtsRestMltRec.Body.String() != "wmts-rest-mlt-payload" || receivedPath != "/wmts-rest-mlt/WebMercatorQuad/2/3/1.mlt" {
		t.Fatalf("contours-wmts-rest-mlt proxy = %d %q path=%q", wmtsRestMltRec.Code, wmtsRestMltRec.Body.String(), receivedPath)
	}

	// 5. Out-of-bounds tile coordinate (x=5 at z=1) fails closed locally with 400.
	receivedPath = ""
	oobRec := httptest.NewRecorder()
	handler.ServeHTTP(oobRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/tactical-mvt/tile/1/0/5", nil))
	if oobRec.Code != http.StatusBadRequest || receivedPath != "" {
		t.Fatalf("out-of-bounds tile coord = %d receivedPath=%q, want 400 without upstream call", oobRec.Code, receivedPath)
	}

	// 6. Unlisted source ID and arbitrary ?url= SSRF parameters fail closed without dialing upstream.
	unlistedRec := httptest.NewRecorder()
	handler.ServeHTTP(unlistedRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/unlisted/tile/0/0/0", nil))
	if unlistedRec.Code != http.StatusNotFound || receivedPath != "" {
		t.Fatalf("unlisted source = %d receivedPath=%q, want 404 with zero upstream calls", unlistedRec.Code, receivedPath)
	}
	ssrfRec := httptest.NewRecorder()
	handler.ServeHTTP(ssrfRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/tactical-mvt/tile/0/0/0?url=http://169.254.169.254/latest", nil))
	if ssrfRec.Code != http.StatusBadRequest || receivedPath != "" {
		t.Fatalf("?url= injection = %d receivedPath=%q, want 400 with zero upstream calls", ssrfRec.Code, receivedPath)
	}
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func TestOGCProxyResponseTrustBoundaryAndSizeCap(t *testing.T) {
	pngBytes := tinyValidPNGBytes(t)
	var mode atomic.Value
	mode.Store("valid-png")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "valid-png":
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "69")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(pngBytes)
			}
		case "html-200":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<!doctype html><html><body>SSO Sign In<script>evil()</script></body></html>"))
		case "svg-200":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`))
		case "sniffed-html-octet":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("   <html><body>disguised portal</body></html>"))
		case "auth-401-html":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("<html><body>401 Portal Login</body></html>"))
		case "upstream-404-html":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<html><body>404 Upstream HTML</body></html>"))
		case "oversize-known":
			w.Header().Set("Content-Type", "application/geo+json")
			w.Header().Set("Content-Length", "16777217") // 16 MiB + 1
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[]}`))
			}
		case "oversize-chunked":
			w.Header().Set("Content-Type", "application/geo+json")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write([]byte(`{"type":"FeatureCollection","pad":"`))
				chunk := bytes.Repeat([]byte("a"), 64*1024)
				written := 0
				for written <= maxOGCProxyBodyBytes {
					n, err := w.Write(chunk)
					written += n
					if err != nil {
						return
					}
				}
			}
		case "valid-geojson":
			payload := `{"type":"FeatureCollection","features":[]}`
			w.Header().Set("Content-Type", "application/geo+json")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = io.WriteString(w, payload)
			}
		}
	}))
	defer upstream.Close()

	handler, err := NewTilesHandler(TilesOptions{
		AllowLoopbackUpstream: true,
		ShutdownCtx:           context.Background(),
		OGCSources: []OGCSourceConfig{
			{
				ID:          "ras",
				Protocol:    "ogc-tiles",
				Kind:        "raster",
				UpstreamURL: upstream.URL + "/ras",
			},
			{
				ID:           "vec",
				Protocol:     "ogc-tiles",
				Kind:         "vector",
				VectorLayers: []string{"roads"},
				UpstreamURL:  upstream.URL + "/vec",
			},
			{
				ID:          "feat",
				Protocol:    "ogc-features",
				Kind:        "geojson",
				UpstreamURL: upstream.URL + "/feat",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewTilesHandler: %v", err)
	}

	assertInertFailure := func(method, target string, wantStatus int) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
		if rec.Code != wantStatus {
			t.Fatalf("%s %s (mode=%s) status = %d, want %d (body=%q)", method, target, mode.Load(), rec.Code, wantStatus, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
			t.Fatalf("%s %s Content-Type = %q, want text/plain; charset=utf-8", method, target, ct)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s %s missing X-Content-Type-Options: nosniff", method, target)
		}
		lowerBody := strings.ToLower(rec.Body.String())
		if strings.Contains(lowerBody, "<html") || strings.Contains(lowerBody, "<svg") || strings.Contains(lowerBody, "<script") {
			t.Fatalf("%s %s reflected active upstream markup: %q", method, target, rec.Body.String())
		}
		if method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s emitted non-empty body (%d bytes)", target, rec.Body.Len())
		}
	}

	// 1. Active HTML, SVG, disguised octet-stream HTML, and upstream 401/404 HTML never publish onto application origin.
	mode.Store("html-200")
	assertInertFailure(http.MethodGet, "/tiles/ogc/ras/tile/0/0/0", http.StatusBadGateway)
	assertInertFailure(http.MethodHead, "/tiles/ogc/ras/tile/0/0/0", http.StatusBadGateway)
	assertInertFailure(http.MethodGet, "/tiles/ogc/feat", http.StatusBadGateway)

	mode.Store("svg-200")
	assertInertFailure(http.MethodGet, "/tiles/ogc/ras/tile/0/0/0", http.StatusBadGateway)

	mode.Store("sniffed-html-octet")
	assertInertFailure(http.MethodGet, "/tiles/ogc/vec/tile/0/0/0", http.StatusBadGateway)

	mode.Store("auth-401-html")
	assertInertFailure(http.MethodGet, "/tiles/ogc/ras/tile/0/0/0", http.StatusBadGateway)
	assertInertFailure(http.MethodHead, "/tiles/ogc/ras/tile/0/0/0", http.StatusBadGateway)

	mode.Store("upstream-404-html")
	assertInertFailure(http.MethodGet, "/tiles/ogc/ras/tile/0/0/0", http.StatusNotFound)

	// 2. Known and unknown/chunked responses exceeding 16 MiB fail explicitly with 502 instead of truncating 200.
	mode.Store("oversize-known")
	assertInertFailure(http.MethodGet, "/tiles/ogc/feat", http.StatusBadGateway)
	assertInertFailure(http.MethodHead, "/tiles/ogc/feat", http.StatusBadGateway)

	mode.Store("oversize-chunked")
	assertInertFailure(http.MethodGet, "/tiles/ogc/feat", http.StatusBadGateway)

	// 3. Valid GeoJSON and PNG GET/HEAD responses succeed with nosniff and exact payloads.
	mode.Store("valid-geojson")
	getFeatRec := httptest.NewRecorder()
	handler.ServeHTTP(getFeatRec, httptest.NewRequest(http.MethodGet, "/tiles/ogc/feat", nil))
	if getFeatRec.Code != http.StatusOK || getFeatRec.Body.String() != `{"type":"FeatureCollection","features":[]}` {
		t.Fatalf("GET valid-geojson = %d %q", getFeatRec.Code, getFeatRec.Body.String())
	}
	if getFeatRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("valid-geojson missing nosniff")
	}

	headFeatRec := httptest.NewRecorder()
	handler.ServeHTTP(headFeatRec, httptest.NewRequest(http.MethodHead, "/tiles/ogc/feat", nil))
	if headFeatRec.Code != http.StatusOK || headFeatRec.Body.Len() != 0 {
		t.Fatalf("HEAD valid-geojson = %d bodyLen=%d, want 200 len=0", headFeatRec.Code, headFeatRec.Body.Len())
	}
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func FuzzTilesHandlerPathsAndOGCValidation(f *testing.F) {
	f.Add("/tiles/manifest.json", "bytes=0-126", "wmts", "WorldCRS84Quad", "EPSG:4326")
	f.Add("/tiles/coastline.pmtiles", "bytes=127-255", "ogc-tiles", "WebMercatorQuad", "EPSG:3857")
	f.Add("/tiles/../index.html", "", "wms", "", "EPSG:4326")
	f.Add("/tiles/%2e%2e/secret.pmtiles", "bytes=999999-1000000", "ogc-features", "", "CRS84")

	uiDir := f.TempDir()
	const spaSentinel = "<html>fuzz-spa-sentinel</html>"
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte(spaSentinel), 0o600); err != nil {
		f.Fatalf("write index.html: %v", err)
	}
	mw, err := NewUIMiddleware(uiDir, func() bool { return true }, WebSocketProxyRoutes{})
	if err != nil {
		f.Fatalf("NewUIMiddleware: %v", err)
	}
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "NEXT")
	}))

	f.Fuzz(func(t *testing.T, subPath, rangeHdr, proto, tms, crs string) {
		err := ValidateOGCSource(OGCSourceConfig{
			ID:            "fuzz-src",
			Protocol:      proto,
			UpstreamURL:   "https://maps.example.org/ogc",
			Layers:        "layer0",
			TileMatrixSet: tms,
			CRS:           crs,
		})
		pLower := strings.ToLower(strings.TrimSpace(proto))
		tmsLower := strings.ToLower(strings.TrimSpace(tms))
		crsLower := strings.ToLower(strings.TrimSpace(crs))
		if (pLower == "wmts" || pLower == "ogc-tiles") && (strings.Contains(tmsLower, "worldcrs84quad") || crsLower == "epsg:4326") && err == nil {
			t.Fatalf("ValidateOGCSource admitted unsupported CRS84/4326 matrix (%q / %q) on %q", tms, crs, proto)
		}

		reqPath := "/tiles/" + strings.TrimPrefix(subPath, "/")
		req, reqErr := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/", nil)
		if reqErr != nil {
			return
		}
		req.URL.Path = reqPath
		req.URL.RawPath = ""
		if rangeHdr != "" {
			req.Header.Set("Range", rangeHdr)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), spaSentinel) {
			t.Fatalf("request %q leaked SPA index.html on /tiles/* route", reqPath)
		}
	})
}

func repoScriptPath(t *testing.T, rel string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	p := filepath.Join(repoRoot, rel)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("locate %s: %v", p, err)
	}
	return p
}

func makeControlledToolPath(t *testing.T, lookupPath string, extraBins map[string]string) string {
	t.Helper()
	toolDir := t.TempDir()
	for _, util := range []string{"sh", "awk", "mkdir", "mktemp", "mv", "cp", "ln", "rm", "rmdir", "cat", "node"} {
		if _, overridden := extraBins[util]; overridden {
			continue
		}
		var resolved string
		for _, dir := range filepath.SplitList(lookupPath) {
			if dir == "" {
				continue
			}
			cand := filepath.Join(dir, util)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				resolved = cand
				break
			}
		}
		if resolved == "" {
			t.Fatalf("required utility %q not found in base PATH", util)
		}
		if err := os.Symlink(resolved, filepath.Join(toolDir, util)); err != nil {
			t.Fatalf("symlink %s: %v", util, err)
		}
	}
	for name, srcPath := range extraBins {
		if err := os.Symlink(srcPath, filepath.Join(toolDir, name)); err != nil {
			t.Fatalf("symlink extra %s: %v", name, err)
		}
	}
	return toolDir
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func TestFetchTilesScriptStagesVerifiedPMTilesAndFailsClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh script test requires Unix shell")
	}
	scriptPath := repoScriptPath(t, filepath.Join("scripts", "fetch-tiles.sh"))
	docsTilesPath := repoScriptPath(t, filepath.Join("docs", "TILES.md"))
	origPath := os.Getenv("PATH")

	// Prepend poisoned pmtiles and go-pmtiles binaries onto the test process's parent PATH
	// so any unisolated PATH inheritance fails loudly and records the leak (Finding 4).
	poisonDir := t.TempDir()
	poisonLog := filepath.Join(t.TempDir(), "poison-parent-cli.log")
	for _, cliName := range []string{"pmtiles", "go-pmtiles"} {
		poisonBin := filepath.Join(poisonDir, cliName)
		body := "#!/bin/sh\nprintf 'poisoned-" + cliName + "|%s\\n' \"$*\" >> \"" + poisonLog + "\"\nexit 45\n"
		if err := os.WriteFile(poisonBin, []byte(body), 0o700); err != nil {
			t.Fatalf("write poisoned %s: %v", cliName, err)
		}
	}
	t.Setenv("PATH", poisonDir+string(os.PathListSeparator)+origPath)

	// Build genuine independent PMTiles v3 vector, Terrarium DEM, plain PNG raster, and Mapbox-encoded DEM fixtures.
	basemapFixture, err := BuildSingleLayerVectorPMTiles("roads", 0, 2, [][][2]float64{
		{{-122.43, 37.76}, {-122.41, 37.78}},
	})
	if err != nil {
		t.Fatalf("BuildSingleLayerVectorPMTiles: %v", err)
	}
	demFixture, err := BuildTerrariumDEMPMTiles(0, 2, 142.5)
	if err != nil {
		t.Fatalf("BuildTerrariumDEMPMTiles: %v", err)
	}
	plainRasterFixture, err := BuildPMTilesArchive(pmtilesTileTypePNG, 0, 0, 0, map[string]any{
		"name":   "plain-raster",
		"type":   "baselayer",
		"format": "png",
	}, []PMTilesTile{{Z: 0, X: 0, Y: 0, Data: tinyValidPNGBytes(t)}})
	if err != nil {
		t.Fatalf("BuildPMTilesArchive(plain raster): %v", err)
	}
	mapboxDEMFixture, err := BuildPMTilesArchive(pmtilesTileTypePNG, 0, 0, 0, map[string]any{
		"name":     "mapbox-dem",
		"type":     "raster-dem",
		"encoding": "mapbox",
		"format":   "png",
	}, []PMTilesTile{{Z: 0, X: 0, Y: 0, Data: tinyValidPNGBytes(t)}})
	if err != nil {
		t.Fatalf("BuildPMTilesArchive(mapbox dem): %v", err)
	}

	fixtureDir := t.TempDir()
	writeFixture := func(name string, data []byte) string {
		p := filepath.Join(fixtureDir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
		return p
	}
	basemapFixturePath := writeFixture("src-basemap.pmtiles", basemapFixture)
	demFixturePath := writeFixture("src-dem.pmtiles", demFixture)
	plainRasterPath := writeFixture("src-plain-raster.pmtiles", plainRasterFixture)
	mapboxDEMPath := writeFixture("src-mapbox-dem.pmtiles", mapboxDEMFixture)
	trunc127BasemapPath := writeFixture("trunc127-basemap.pmtiles", basemapFixture[:PMTilesHeaderSize])
	trunc127DEMPath := writeFixture("trunc127-dem.pmtiles", demFixture[:PMTilesHeaderSize])
	truncMidTileBasemapPath := writeFixture("trunc-tile-basemap.pmtiles", basemapFixture[:len(basemapFixture)-1])
	truncMidTileDEMPath := writeFixture("trunc-tile-dem.pmtiles", demFixture[:len(demFixture)-1])
	shortMagicPath := writeFixture("short-magic.pmtiles", []byte("PMTiles\x03truncated-short-header"))
	html256Path := writeFixture("html-256.pmtiles", bytes.Repeat([]byte("<html>502 bad gateway</html>"), 10))

	mutateFixtureByte := func(name string, src []byte, idx int, val byte) string {
		cp := slices.Clone(src)
		cp[idx] = val
		if _, inspectErr := InspectPMTilesHeader(bytes.NewReader(cp), int64(len(cp)), name); inspectErr == nil {
			t.Fatalf("InspectPMTilesHeader unexpectedly accepted corrupt fixture %s (byte[%d]=0x%02x)", name, idx, val)
		}
		return writeFixture(name, cp)
	}
	highBitMagic0BasemapPath := mutateFixtureByte("highbit0-basemap.pmtiles", basemapFixture, 0, 'P'|0x80)
	highBitMagic0DEMPath := mutateFixtureByte("highbit0-dem.pmtiles", demFixture, 0, 'P'|0x80)
	highBitMagic6BasemapPath := mutateFixtureByte("highbit6-basemap.pmtiles", basemapFixture, 6, 's'|0x80)
	highBitMagic6DEMPath := mutateFixtureByte("highbit6-dem.pmtiles", demFixture, 6, 's'|0x80)
	badVerBasemapPath := mutateFixtureByte("badver-basemap.pmtiles", basemapFixture, 7, 2)
	badVerDEMPath := mutateFixtureByte("badver-dem.pmtiles", demFixture, 7, 4)

	// Fake pmtiles CLI copies FAKE_BASEMAP_OUT and FAKE_DEM_OUT into the staged target slots.
	binDir := t.TempDir()
	argsLog := filepath.Join(fixtureDir, "pmtiles-args.log")
	fakePMTiles := filepath.Join(binDir, "fake-pmtiles-impl")
	fakeScript := `#!/bin/sh
set -eu
cmd="$1"
src="$2"
dst="$3"
shift 3
printf '%s|%s|%s|%s\n' "$cmd" "$src" "$dst" "$*" >> "$FAKE_ARGS_LOG"
case "$dst" in
  *basemap.pmtiles)
    cp "${FAKE_BASEMAP_OUT:-$FAKE_BASEMAP_SRC}" "$dst"
    ;;
  *terrarium-dem.pmtiles)
    cp "${FAKE_DEM_OUT:-$FAKE_DEM_SRC}" "$dst"
    ;;
  *)
    exit 2
    ;;
esac
`
	if err := os.WriteFile(fakePMTiles, []byte(fakeScript), 0o700); err != nil {
		t.Fatalf("write fake pmtiles: %v", err)
	}

	var realCurl string
	for _, dir := range filepath.SplitList(origPath) {
		cand := filepath.Join(dir, "curl")
		if st, statErr := os.Stat(cand); statErr == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			realCurl = cand
			break
		}
	}
	if realCurl == "" {
		t.Fatal("locate curl in base PATH failed")
	}

	// Unsorted builds.json with both a decoy "monkey" property and a nested metadata.key decoy carrying higher dates (Finding 3).
	buildsJSONPath := writeFixture("builds.json", []byte(`[
		{"key":"20261228.pmtiles","size":100,"metadata":{"key":"20991230.pmtiles"}},
		{"monkey":"20991231.pmtiles","key": "20261231.pmtiles","version":"4.4.0"},
		{"key":"20261230.pmtiles","size":120},
		{"key":"../traversal.pmtiles"}
	]`))
	brokenTrailingBuildsPath := writeFixture("broken-trailing.json", []byte(`[{"key":"20261231.pmtiles"}, BROKEN]`))
	nestedOnlyBuildsPath := writeFixture("nested-only.json", []byte(`[{"metadata":{"key":"20991231.pmtiles"}}]`))
	objectRootBuildsPath := writeFixture("object-root.json", []byte(`{"key":"20261231.pmtiles"}`))
	nonObjectElemBuildsPath := writeFixture("non-object-elem.json", []byte(`[{"key":"20261231.pmtiles"}, "bad-item"]`))
	emptyBuildsJSONPath := writeFixture("empty-builds.json", []byte(`[{"key":"not-a-date.pmtiles"}]`))

	curlLog := filepath.Join(fixtureDir, "curl-calls.log")
	curlWrapper := filepath.Join(binDir, "curl-wrap")
	curlWrapScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$FAKE_CURL_LOG\"\nexec \"" + realCurl + "\" \"$@\"\n"
	if err := os.WriteFile(curlWrapper, []byte(curlWrapScript), 0o700); err != nil {
		t.Fatalf("write curl wrapper: %v", err)
	}
	countCurlCalls := func() int {
		b, readErr := os.ReadFile(curlLog)
		if readErr != nil || len(bytes.TrimSpace(b)) == 0 {
			return 0
		}
		return len(strings.Split(strings.TrimSpace(string(b)), "\n"))
	}

	isolatedPathWithPMTiles := makeControlledToolPath(t, origPath, map[string]string{"pmtiles": fakePMTiles})
	isolatedPathWithGoPMTiles := makeControlledToolPath(t, origPath, map[string]string{"go-pmtiles": fakePMTiles})
	isolatedPathNoCLI := makeControlledToolPath(t, origPath, nil)

	runScript := func(workDir, pathEnv string, extraEnv ...string) (string, error) {
		cmd := exec.Command("sh", scriptPath)
		cmd.Dir = workDir
		baseEnv := []string{
			"PATH=" + pathEnv,
			"TMPDIR=" + os.TempDir(),
			"CURL_BIN=" + curlWrapper,
			"FAKE_CURL_LOG=" + curlLog,
			"FAKE_ARGS_LOG=" + argsLog,
			"FAKE_BASEMAP_SRC=" + basemapFixturePath,
			"FAKE_DEM_SRC=" + demFixturePath,
		}
		cmd.Env = append(baseEnv, extraEnv...)
		out, runErr := cmd.CombinedOutput()
		return string(out), runErr
	}

	// 1. Happy path: discovers pmtiles from isolated PATH, resolves direct 20261231.pmtiles (ignoring nested 20991230 and monkey 20991231),
	// validates full PMTiles v3 bounds + vector/raster-dem kinds, and populates .bbops/tiles.
	workDir := t.TempDir()
	out, err := runScript(workDir, isolatedPathWithPMTiles,
		"PROTOMAPS_BUILDS_URL=file://"+buildsJSONPath,
		"PROTOMAPS_BUILD_BASE=https://builds.example.org/daily/",
		"TERRAIN_URL=https://download.mapterhorn.com/planet.pmtiles",
	)
	if err != nil {
		t.Fatalf("fetch-tiles happy path failed: %v\noutput:\n%s", err, out)
	}
	if gotCalls := countCurlCalls(); gotCalls != 1 {
		t.Fatalf("builds.json curl calls = %d, want 1", gotCalls)
	}

	tilesDir := filepath.Join(workDir, ".bbops", "tiles")
	gotBasemap, err := os.ReadFile(filepath.Join(tilesDir, "basemap.pmtiles"))
	if err != nil || !bytes.Equal(gotBasemap, basemapFixture) {
		t.Fatalf("staged basemap mismatch (err=%v, len=%d vs %d)", err, len(gotBasemap), len(basemapFixture))
	}
	gotDEM, err := os.ReadFile(filepath.Join(tilesDir, "terrarium-dem.pmtiles"))
	if err != nil || !bytes.Equal(gotDEM, demFixture) {
		t.Fatalf("staged terrarium-dem mismatch (err=%v, len=%d vs %d)", err, len(gotDEM), len(demFixture))
	}

	loggedArgsBytes, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	loggedLines := strings.Split(strings.TrimSpace(string(loggedArgsBytes)), "\n")
	if len(loggedLines) != 2 {
		t.Fatalf("pmtiles invocation count = %d (%q), want 2", len(loggedLines), string(loggedArgsBytes))
	}
	if !strings.HasPrefix(loggedLines[0], "extract|https://builds.example.org/daily/20261231.pmtiles|") ||
		!strings.HasSuffix(loggedLines[0], "|--bbox=-122.55,37.70,-122.35,37.85 --maxzoom=15") {
		t.Fatalf("unexpected basemap extract invocation: %q", loggedLines[0])
	}
	if !strings.HasPrefix(loggedLines[1], "extract|https://download.mapterhorn.com/planet.pmtiles|") ||
		!strings.HasSuffix(loggedLines[1], "|--bbox=-122.55,37.70,-122.35,37.85 --maxzoom=12") {
		t.Fatalf("unexpected terrain extract invocation: %q", loggedLines[1])
	}

	// Verify /tiles/manifest.json discovers coastline (bundled), basemap (vector), and terrarium-dem (raster-dem),
	// while default cold-boot NewTilesHandler(TilesOptions{}) remains unchanged.
	withTilesHandler, err := NewTilesHandler(TilesOptions{TilesDir: tilesDir})
	if err != nil {
		t.Fatalf("NewTilesHandler(tilesDir): %v", err)
	}
	rec := httptest.NewRecorder()
	withTilesHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tiles/manifest.json status = %d, want 200", rec.Code)
	}
	var manifest TilesManifest
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if len(manifest.PMTiles) != 3 ||
		manifest.PMTiles[0].ID != "coastline" || !manifest.PMTiles[0].Bundled ||
		manifest.PMTiles[1].ID != "basemap" || manifest.PMTiles[1].Kind != "vector" ||
		manifest.PMTiles[2].ID != "terrarium-dem" || manifest.PMTiles[2].Kind != "raster-dem" {
		t.Fatalf("unexpected manifest entries: %+v", manifest.PMTiles)
	}

	coldHandler, err := NewTilesHandler(TilesOptions{})
	if err != nil {
		t.Fatalf("NewTilesHandler(cold): %v", err)
	}
	coldRec := httptest.NewRecorder()
	coldHandler.ServeHTTP(coldRec, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
	var coldManifest TilesManifest
	if err := json.Unmarshal(coldRec.Body.Bytes(), &coldManifest); err != nil {
		t.Fatalf("decode cold manifest: %v", err)
	}
	if len(coldManifest.PMTiles) != 1 || coldManifest.PMTiles[0].ID != "coastline" || !coldManifest.PMTiles[0].Bundled {
		t.Fatalf("cold boot manifest altered: %+v", coldManifest.PMTiles)
	}

	// Verify the manual JSON selector snippet documented in docs/TILES.md rejects trailing broken JSON and ignores nested metadata.key (Finding 3).
	docsBytes, err := os.ReadFile(docsTilesPath)
	if err != nil {
		t.Fatalf("read docs/TILES.md: %v", err)
	}
	const nodeSnippetPrefix = "| node -e '"
	startIdx := strings.Index(string(docsBytes), nodeSnippetPrefix)
	if startIdx < 0 {
		t.Fatal("docs/TILES.md missing manual node -e JSON selector")
	}
	rem := string(docsBytes)[startIdx+len(nodeSnippetPrefix):]
	endIdx := strings.Index(rem, "')")
	if endIdx < 0 {
		t.Fatal("docs/TILES.md manual node -e JSON selector not terminated")
	}
	manualNodeExpr := rem[:endIdx]
	runManualSelector := func(jsonBody []byte) (string, error) {
		c := exec.Command(filepath.Join(isolatedPathNoCLI, "node"), "-e", manualNodeExpr)
		c.Stdin = bytes.NewReader(jsonBody)
		b, runErr := c.CombinedOutput()
		return string(b), runErr
	}
	validBuildsBytes, _ := os.ReadFile(buildsJSONPath)
	if gotKey, selErr := runManualSelector(validBuildsBytes); selErr != nil || gotKey != "20261231.pmtiles" {
		t.Fatalf("docs/TILES.md manual selector on valid builds.json = %q (err=%v), want 20261231.pmtiles", gotKey, selErr)
	}
	brokenBuildsBytes, _ := os.ReadFile(brokenTrailingBuildsPath)
	if gotKey, selErr := runManualSelector(brokenBuildsBytes); selErr == nil {
		t.Fatalf("docs/TILES.md manual selector accepted broken JSON: %q", gotKey)
	}

	// 2. Isolated go-pmtiles fallback discovery (with poisoned pmtiles on parent PATH) + BASEMAP_URL override (Findings 3 & 4).
	customOutDir := filepath.Join(t.TempDir(), "custom-tiles")
	out, err = runScript(workDir, isolatedPathWithGoPMTiles,
		"TILES_DIR="+customOutDir,
		"BBOX=-105.35,39.95,-105.15,40.10",
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"TERRAIN_URL=https://mirror.example.org/custom-dem.pmtiles",
		"BASEMAP_MAXZOOM=14",
		"TERRAIN_MAXZOOM=11",
		"PROTOMAPS_BUILDS_URL=file:///nonexistent/builds.json",
	)
	if err != nil {
		t.Fatalf("isolated go-pmtiles + BASEMAP_URL override failed: %v\noutput:\n%s", err, out)
	}
	if gotCalls := countCurlCalls(); gotCalls != 1 {
		t.Fatalf("BASEMAP_URL override queried builds.json (%d total curl calls)", gotCalls)
	}

	// 3. Staged InspectPMTilesHeader bounds + required-kind rejections across BOTH slots preserve existing sentinels (Finding 1).
	sentinelBase, err := BuildSingleLayerVectorPMTiles("sentinel_roads", 0, 1, [][][2]float64{
		{{-122.45, 37.75}, {-122.40, 37.80}},
	})
	if err != nil {
		t.Fatalf("build sentinelBasemap: %v", err)
	}
	sentinelDEM, err := BuildTerrariumDEMPMTiles(0, 1, 88.0)
	if err != nil {
		t.Fatalf("build sentinelDEM: %v", err)
	}
	sourcesSentinel := []byte(`{"ogc_sources":[]}`)
	if err := os.WriteFile(filepath.Join(customOutDir, "basemap.pmtiles"), sentinelBase, 0o600); err != nil {
		t.Fatalf("write sentinel basemap: %v", err)
	}
	if err := os.WriteFile(filepath.Join(customOutDir, "terrarium-dem.pmtiles"), sentinelDEM, 0o600); err != nil {
		t.Fatalf("write sentinel dem: %v", err)
	}
	if err := os.WriteFile(filepath.Join(customOutDir, "sources.json"), sourcesSentinel, 0o600); err != nil {
		t.Fatalf("write sentinel sources.json: %v", err)
	}

	assertSentinelsIntact := func(caseLabel string) {
		t.Helper()
		afterBase, errB := os.ReadFile(filepath.Join(customOutDir, "basemap.pmtiles"))
		afterDEM, errD := os.ReadFile(filepath.Join(customOutDir, "terrarium-dem.pmtiles"))
		afterSrc, errS := os.ReadFile(filepath.Join(customOutDir, "sources.json"))
		if errB != nil || !bytes.Equal(afterBase, sentinelBase) {
			t.Fatalf("%s mutated basemap.pmtiles (err=%v, len=%d vs %d)", caseLabel, errB, len(afterBase), len(sentinelBase))
		}
		if errD != nil || !bytes.Equal(afterDEM, sentinelDEM) {
			t.Fatalf("%s mutated terrarium-dem.pmtiles (err=%v, len=%d vs %d)", caseLabel, errD, len(afterDEM), len(sentinelDEM))
		}
		if errS != nil || !bytes.Equal(afterSrc, sourcesSentinel) {
			t.Fatalf("%s mutated sources.json (err=%v)", caseLabel, errS)
		}
		entries, rdErr := os.ReadDir(customOutDir)
		if rdErr != nil {
			t.Fatalf("%s ReadDir: %v", caseLabel, rdErr)
		}
		for _, de := range entries {
			if strings.HasPrefix(de.Name(), ".stage.") {
				t.Fatalf("%s leaked staging directory %q", caseLabel, de.Name())
			}
		}
	}

	for _, badArchiveTC := range []struct {
		name       string
		basemapOut string
		demOut     string
	}{
		{"trunc127-basemap", trunc127BasemapPath, demFixturePath},
		{"trunc127-dem", basemapFixturePath, trunc127DEMPath},
		{"trunc-tile-basemap", truncMidTileBasemapPath, demFixturePath},
		{"trunc-tile-dem", basemapFixturePath, truncMidTileDEMPath},
		{"short-magic-basemap", shortMagicPath, demFixturePath},
		{"short-magic-dem", basemapFixturePath, shortMagicPath},
		{"highbit-magic0-basemap", highBitMagic0BasemapPath, demFixturePath},
		{"highbit-magic0-dem", basemapFixturePath, highBitMagic0DEMPath},
		{"highbit-magic6-basemap", highBitMagic6BasemapPath, demFixturePath},
		{"highbit-magic6-dem", basemapFixturePath, highBitMagic6DEMPath},
		{"bad-version-basemap", badVerBasemapPath, demFixturePath},
		{"bad-version-dem", basemapFixturePath, badVerDEMPath},
		{"html256-basemap", html256Path, demFixturePath},
		{"html256-dem", basemapFixturePath, html256Path},
		{"swapped-dem-in-basemap-slot", demFixturePath, demFixturePath},
		{"swapped-raster-in-basemap-slot", plainRasterPath, demFixturePath},
		{"swapped-vector-in-dem-slot", basemapFixturePath, basemapFixturePath},
		{"mapbox-encoding-in-dem-slot", basemapFixturePath, mapboxDEMPath},
	} {
		if badOut, badErr := runScript(workDir, isolatedPathWithPMTiles,
			"TILES_DIR="+customOutDir,
			"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
			"FAKE_BASEMAP_OUT="+badArchiveTC.basemapOut,
			"FAKE_DEM_OUT="+badArchiveTC.demOut,
		); badErr == nil {
			t.Fatalf("archive validation case %s unexpectedly succeeded:\n%s", badArchiveTC.name, badOut)
		}
		assertSentinelsIntact(badArchiveTC.name)
	}

	// 4. Transactional pair rollback when the second move fails during publication (Finding 2):
	//    (a) Existing install rolls basemap.pmtiles back to sentinelBase while keeping sentinelDEM and sources.json intact.
	//    (b) First-time install removes the first-moved basemap.pmtiles and removes newly created .bbops/tiles.
	//    (c) First-time install into a pre-existing directory with sources.json removes lone basemap.pmtiles and keeps sources.json.
	var realMV string
	for _, dir := range filepath.SplitList(origPath) {
		cand := filepath.Join(dir, "mv")
		if st, statErr := os.Stat(cand); statErr == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			realMV = cand
			break
		}
	}
	if realMV == "" {
		t.Fatal("locate mv in base PATH failed")
	}
	mvFailSecond := filepath.Join(binDir, "mv-fail-second")
	mvShimBody := "#!/bin/sh\n" +
		"count_file=\"$FAKE_MV_COUNT_FILE\"\n" +
		"n=0\n" +
		"if [ -f \"$count_file\" ]; then n=$(cat \"$count_file\"); fi\n" +
		"n=$((n + 1))\n" +
		"printf '%s' \"$n\" > \"$count_file\"\n" +
		"if [ \"$n\" -eq 2 ]; then echo 'simulated second mv failure' >&2; exit 1; fi\n" +
		"exec \"" + realMV + "\" \"$@\"\n"
	if err := os.WriteFile(mvFailSecond, []byte(mvShimBody), 0o700); err != nil {
		t.Fatalf("write mv shim: %v", err)
	}
	pathWithFailingSecondMV := makeControlledToolPath(t, origPath, map[string]string{
		"pmtiles": fakePMTiles,
		"mv":      mvFailSecond,
	})

	mvCountExisting := filepath.Join(t.TempDir(), "mv.count")
	if outMV, errMV := runScript(workDir, pathWithFailingSecondMV,
		"TILES_DIR="+customOutDir,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+mvCountExisting,
	); errMV == nil {
		t.Fatalf("second-mv failure on existing install unexpectedly succeeded:\n%s", outMV)
	}
	assertSentinelsIntact("second-mv-failure-existing-install")

	firstInstallWork := t.TempDir()
	mvCountFirst := filepath.Join(t.TempDir(), "mv-first.count")
	if outMV, errMV := runScript(firstInstallWork, pathWithFailingSecondMV,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+mvCountFirst,
	); errMV == nil {
		t.Fatalf("second-mv failure on first install unexpectedly succeeded:\n%s", outMV)
	}
	if _, statErr := os.Stat(filepath.Join(firstInstallWork, ".bbops", "tiles")); !os.IsNotExist(statErr) {
		t.Fatalf("first-install second-mv failure left .bbops/tiles behind (err=%v)", statErr)
	}

	preExistingWithSources := t.TempDir()
	if err := os.WriteFile(filepath.Join(preExistingWithSources, "sources.json"), sourcesSentinel, 0o600); err != nil {
		t.Fatalf("write preExisting sources.json: %v", err)
	}
	mvCountPre := filepath.Join(t.TempDir(), "mv-pre.count")
	if outMV, errMV := runScript(workDir, pathWithFailingSecondMV,
		"TILES_DIR="+preExistingWithSources,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+mvCountPre,
	); errMV == nil {
		t.Fatalf("second-mv failure on pre-existing dir unexpectedly succeeded:\n%s", outMV)
	}
	if _, statErr := os.Stat(filepath.Join(preExistingWithSources, "basemap.pmtiles")); !os.IsNotExist(statErr) {
		t.Fatalf("pre-existing dir second-mv failure left lone basemap.pmtiles (err=%v)", statErr)
	}
	if gotSrc, readErr := os.ReadFile(filepath.Join(preExistingWithSources, "sources.json")); readErr != nil || !bytes.Equal(gotSrc, sourcesSentinel) {
		t.Fatalf("pre-existing dir second-mv failure altered sources.json (err=%v)", readErr)
	}

	// 4d-4h. Incomplete rollback / failed removal safety (Round-2 Finding 2):
	//        Locate real cp, ln, and rm from base PATH so controlled shims can inject backup/restore/removal faults.
	locateBaseTool := func(tool string) string {
		t.Helper()
		for _, dir := range filepath.SplitList(origPath) {
			cand := filepath.Join(dir, tool)
			if st, statErr := os.Stat(cand); statErr == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
				return cand
			}
		}
		t.Fatalf("locate %s in base PATH failed", tool)
		return ""
	}
	realCP := locateBaseTool("cp")
	realRM := locateBaseTool("rm")

	writeExecutable := func(name, body string) string {
		t.Helper()
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	// Configurable mv/cp/ln/rm shims controlled by FAKE_* env vars per test run:
	// - FAKE_MV_MODE=fail2: mv #2 exits 1; subsequent mv calls fail if destination matches FAKE_FAIL_RESTORE_GLOB.
	// - FAKE_MV_MODE=term2: mv #2 performs real mv then sends SIGTERM to parent shell before PUBLISHED=1;
	//                       subsequent mv calls fail if destination matches FAKE_FAIL_RESTORE_GLOB.
	// - FAKE_MV_MODE=fail2_and_all_restores: mv #2 and all mv calls >= 2 exit 1 (forcing cp -f fallback).
	mvFaultShim := writeExecutable("mv-fault-shim", "#!/bin/sh\n"+
		"count_file=\"$FAKE_MV_COUNT_FILE\"\n"+
		"n=0\n"+
		"if [ -f \"$count_file\" ]; then n=$(cat \"$count_file\"); fi\n"+
		"n=$((n + 1))\n"+
		"printf '%s' \"$n\" > \"$count_file\"\n"+
		"last_arg=\"\"\n"+
		"for a in \"$@\"; do last_arg=\"$a\"; done\n"+
		"mode=\"${FAKE_MV_MODE:-}\"\n"+
		"if [ \"$mode\" = \"fail2\" ] && [ \"$n\" -eq 2 ]; then\n"+
		"  echo 'simulated second mv failure' >&2\n"+
		"  exit 1\n"+
		"fi\n"+
		"if [ \"$mode\" = \"fail2_and_all_restores\" ] && [ \"$n\" -ge 2 ]; then\n"+
		"  exit 1\n"+
		"fi\n"+
		"if [ \"$n\" -gt 2 ] && [ -n \"${FAKE_FAIL_RESTORE_SUFFIX:-}\" ]; then\n"+
		"  case \"$last_arg\" in\n"+
		"    *\"$FAKE_FAIL_RESTORE_SUFFIX\") exit 1 ;;\n"+
		"  esac\n"+
		"fi\n"+
		"if [ \"$mode\" = \"term2\" ] && [ \"$n\" -eq 2 ]; then\n"+
		"  \""+realMV+"\" \"$@\"\n"+
		"  kill -TERM \"$PPID\"\n"+
		"  exit 0\n"+
		"fi\n"+
		"exec \""+realMV+"\" \"$@\"\n")

	cpFaultShim := writeExecutable("cp-fault-shim", "#!/bin/sh\n"+
		"if [ \"$1\" = \"-f\" ] && [ -n \"${FAKE_FAIL_RESTORE_SUFFIX:-}\" ]; then\n"+
		"  last_arg=\"\"\n"+
		"  for a in \"$@\"; do last_arg=\"$a\"; done\n"+
		"  case \"$last_arg\" in\n"+
		"    *\"$FAKE_FAIL_RESTORE_SUFFIX\") exit 1 ;;\n"+
		"  esac\n"+
		"fi\n"+
		"exec \""+realCP+"\" \"$@\"\n")

	lnAlwaysFailShim := writeExecutable("ln-fail-shim", "#!/bin/sh\nexit 1\n")

	rmFaultShim := writeExecutable("rm-fault-shim", "#!/bin/sh\n"+
		"if [ -n \"${FAKE_FAIL_RM_EXACT:-}\" ]; then\n"+
		"  for a in \"$@\"; do\n"+
		"    if [ \"$a\" = \"$FAKE_FAIL_RM_EXACT\" ]; then exit 1; fi\n"+
		"  done\n"+
		"fi\n"+
		"exec \""+realRM+"\" \"$@\"\n")

	pathFaultRestore := makeControlledToolPath(t, origPath, map[string]string{
		"pmtiles": fakePMTiles,
		"mv":      mvFaultShim,
		"cp":      cpFaultShim,
	})
	pathCopyFallback := makeControlledToolPath(t, origPath, map[string]string{
		"pmtiles": fakePMTiles,
		"mv":      mvFaultShim,
		"ln":      lnAlwaysFailShim,
	})
	pathFaultRemove := makeControlledToolPath(t, origPath, map[string]string{
		"pmtiles": fakePMTiles,
		"mv":      mvFaultShim,
		"rm":      rmFaultShim,
	})

	seedPairDir := func() string {
		t.Helper()
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "basemap.pmtiles"), sentinelBase, 0o600); err != nil {
			t.Fatalf("seed basemap: %v", err)
		}
		if err := os.WriteFile(filepath.Join(d, "terrarium-dem.pmtiles"), sentinelDEM, 0o600); err != nil {
			t.Fatalf("seed dem: %v", err)
		}
		if err := os.WriteFile(filepath.Join(d, "sources.json"), sourcesSentinel, 0o600); err != nil {
			t.Fatalf("seed sources.json: %v", err)
		}
		return d
	}

	findRetainedBackupDir := func(caseLabel, dir string) string {
		t.Helper()
		entries, rdErr := os.ReadDir(dir)
		if rdErr != nil {
			t.Fatalf("%s ReadDir(%s): %v", caseLabel, dir, rdErr)
		}
		var stageDirs []string
		for _, de := range entries {
			if strings.HasPrefix(de.Name(), ".stage.") && de.IsDir() {
				stageDirs = append(stageDirs, filepath.Join(dir, de.Name()))
			}
		}
		if len(stageDirs) != 1 {
			t.Fatalf("%s found %d .stage.* dirs (%v), want 1 retained backup stage", caseLabel, len(stageDirs), stageDirs)
		}
		// Non-backup staged files must have been removed so only backup/ remains.
		stageEntries, stErr := os.ReadDir(stageDirs[0])
		if stErr != nil {
			t.Fatalf("%s ReadDir(stage): %v", caseLabel, stErr)
		}
		if len(stageEntries) != 1 || stageEntries[0].Name() != "backup" {
			var names []string
			for _, e := range stageEntries {
				names = append(names, e.Name())
			}
			t.Fatalf("%s retained unexpected non-backup stage files: %v", caseLabel, names)
		}
		return filepath.Join(stageDirs[0], "backup")
	}

	// 4d. Second-mv failure + failed basemap restore (both mv and cp fail): preserves backup/basemap.pmtiles and reports path + filename.
	dir4d := seedPairDir()
	out4d, err4d := runScript(workDir, pathFaultRestore,
		"TILES_DIR="+dir4d,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+filepath.Join(t.TempDir(), "mv4d.count"),
		"FAKE_MV_MODE=fail2",
		"FAKE_FAIL_RESTORE_SUFFIX=/basemap.pmtiles",
	)
	if err4d == nil {
		t.Fatalf("case 4d unexpectedly succeeded:\n%s", out4d)
	}
	backupDir4d := findRetainedBackupDir("4d", dir4d)
	if !strings.Contains(out4d, "failed to restore basemap.pmtiles") ||
		strings.Contains(out4d, "terrarium-dem.pmtiles") ||
		!strings.Contains(out4d, backupDir4d) {
		t.Fatalf("case 4d missing expected diagnostic naming basemap.pmtiles and %s:\n%s", backupDir4d, out4d)
	}
	if gotBackupBase, rErr := os.ReadFile(filepath.Join(backupDir4d, "basemap.pmtiles")); rErr != nil || !bytes.Equal(gotBackupBase, sentinelBase) {
		t.Fatalf("case 4d retained basemap backup mismatch (err=%v)", rErr)
	}
	if _, statErr := os.Stat(filepath.Join(backupDir4d, "terrarium-dem.pmtiles")); !os.IsNotExist(statErr) {
		t.Fatalf("case 4d unnecessarily retained untouched terrarium-dem backup (err=%v)", statErr)
	}
	if gotDEM4d, rErr := os.ReadFile(filepath.Join(dir4d, "terrarium-dem.pmtiles")); rErr != nil || !bytes.Equal(gotDEM4d, sentinelDEM) {
		t.Fatalf("case 4d altered untouched terrarium-dem.pmtiles (err=%v)", rErr)
	}

	// 4e. SIGTERM immediately after second mv + failed basemap restore ONLY:
	//     exits non-zero (143), restores sibling terrarium-dem.pmtiles, retains backup/basemap.pmtiles, and reports error on stderr.
	dir4e := seedPairDir()
	out4e, err4e := runScript(workDir, pathFaultRestore,
		"TILES_DIR="+dir4e,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+filepath.Join(t.TempDir(), "mv4e.count"),
		"FAKE_MV_MODE=term2",
		"FAKE_FAIL_RESTORE_SUFFIX=/basemap.pmtiles",
	)
	if err4e == nil {
		t.Fatalf("case 4e unexpectedly succeeded:\n%s", out4e)
	}
	backupDir4e := findRetainedBackupDir("4e", dir4e)
	if !strings.Contains(out4e, "failed to restore basemap.pmtiles") ||
		strings.Contains(out4e, "terrarium-dem.pmtiles") ||
		!strings.Contains(out4e, backupDir4e) {
		t.Fatalf("case 4e missing expected diagnostic naming basemap.pmtiles and %s:\n%s", backupDir4e, out4e)
	}
	if gotRestoredDEM, rErr := os.ReadFile(filepath.Join(dir4e, "terrarium-dem.pmtiles")); rErr != nil || !bytes.Equal(gotRestoredDEM, sentinelDEM) {
		t.Fatalf("case 4e failed to restore sibling terrarium-dem.pmtiles after basemap restore failed (err=%v)", rErr)
	}
	if gotBackupBase, rErr := os.ReadFile(filepath.Join(backupDir4e, "basemap.pmtiles")); rErr != nil || !bytes.Equal(gotBackupBase, sentinelBase) {
		t.Fatalf("case 4e retained basemap backup mismatch (err=%v)", rErr)
	}

	// 4f. SIGTERM immediately after second mv + failed terrarium-dem restore ONLY:
	//     exits non-zero (143), restores sibling basemap.pmtiles, retains backup/terrarium-dem.pmtiles, reports error,
	//     and hidden .stage.* directory is ignored by NewTilesHandler(/tiles/manifest.json).
	dir4f := seedPairDir()
	out4f, err4f := runScript(workDir, pathFaultRestore,
		"TILES_DIR="+dir4f,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+filepath.Join(t.TempDir(), "mv4f.count"),
		"FAKE_MV_MODE=term2",
		"FAKE_FAIL_RESTORE_SUFFIX=/terrarium-dem.pmtiles",
	)
	if err4f == nil {
		t.Fatalf("case 4f unexpectedly succeeded:\n%s", out4f)
	}
	backupDir4f := findRetainedBackupDir("4f", dir4f)
	if !strings.Contains(out4f, "failed to restore terrarium-dem.pmtiles") ||
		strings.Contains(out4f, "basemap.pmtiles") ||
		!strings.Contains(out4f, backupDir4f) {
		t.Fatalf("case 4f missing expected diagnostic naming terrarium-dem.pmtiles and %s:\n%s", backupDir4f, out4f)
	}
	if gotRestoredBase, rErr := os.ReadFile(filepath.Join(dir4f, "basemap.pmtiles")); rErr != nil || !bytes.Equal(gotRestoredBase, sentinelBase) {
		t.Fatalf("case 4f failed to restore sibling basemap.pmtiles (err=%v)", rErr)
	}
	if gotBackupDEM, rErr := os.ReadFile(filepath.Join(backupDir4f, "terrarium-dem.pmtiles")); rErr != nil || !bytes.Equal(gotBackupDEM, sentinelDEM) {
		t.Fatalf("case 4f retained terrarium-dem backup mismatch (err=%v)", rErr)
	}
	handler4f, hErr := NewTilesHandler(TilesOptions{TilesDir: dir4f})
	if hErr != nil {
		t.Fatalf("NewTilesHandler(dir4f): %v", hErr)
	}
	rec4f := httptest.NewRecorder()
	handler4f.ServeHTTP(rec4f, httptest.NewRequest(http.MethodGet, "/tiles/manifest.json", nil))
	if rec4f.Code != http.StatusOK || strings.Contains(rec4f.Body.String(), ".stage.") {
		t.Fatalf("manifest with retained .stage.* backup = %d %s", rec4f.Code, rec4f.Body.String())
	}

	// 4g. Hard-link backup fallback (cp -p) + restore copy fallback (cp -f when backup mv fails): restores cleanly and removes .stage.*.
	dir4g := seedPairDir()
	out4g, err4g := runScript(workDir, pathCopyFallback,
		"TILES_DIR="+dir4g,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+filepath.Join(t.TempDir(), "mv4g.count"),
		"FAKE_MV_MODE=fail2_and_all_restores",
	)
	if err4g == nil {
		t.Fatalf("case 4g unexpectedly succeeded:\n%s", out4g)
	}
	if strings.Contains(out4g, "failed to restore") {
		t.Fatalf("case 4g reported restore failure despite cp -f fallback succeeding:\n%s", out4g)
	}
	if gotBase4g, rErr := os.ReadFile(filepath.Join(dir4g, "basemap.pmtiles")); rErr != nil || !bytes.Equal(gotBase4g, sentinelBase) {
		t.Fatalf("case 4g failed cp -f fallback restore of basemap.pmtiles (err=%v)", rErr)
	}
	if gotDEM4g, rErr := os.ReadFile(filepath.Join(dir4g, "terrarium-dem.pmtiles")); rErr != nil || !bytes.Equal(gotDEM4g, sentinelDEM) {
		t.Fatalf("case 4g failed cp -f fallback restore of terrarium-dem.pmtiles (err=%v)", rErr)
	}
	entries4g, _ := os.ReadDir(dir4g)
	for _, de := range entries4g {
		if strings.HasPrefix(de.Name(), ".stage.") {
			t.Fatalf("case 4g leaked .stage.* after successful cp -f recovery: %s", de.Name())
		}
	}

	// 4h. First-install second-mv failure + failed removal of lone basemap.pmtiles: reports removal failure and cleans .stage.*.
	dir4h := filepath.Join(t.TempDir(), "first-install-rm-fail")
	out4h, err4h := runScript(workDir, pathFaultRemove,
		"TILES_DIR="+dir4h,
		"BASEMAP_URL=https://mirror.example.org/custom-base.pmtiles",
		"FAKE_MV_COUNT_FILE="+filepath.Join(t.TempDir(), "mv4h.count"),
		"FAKE_MV_MODE=fail2",
		"FAKE_FAIL_RM_EXACT="+filepath.Join(dir4h, "basemap.pmtiles"),
	)
	if err4h == nil {
		t.Fatalf("case 4h unexpectedly succeeded:\n%s", out4h)
	}
	if !strings.Contains(out4h, "failed to remove incomplete first-install file(s)") ||
		!strings.Contains(out4h, "basemap.pmtiles") ||
		!strings.Contains(out4h, dir4h) {
		t.Fatalf("case 4h missing failed first-install removal diagnostic:\n%s", out4h)
	}
	entries4h, rdErr := os.ReadDir(dir4h)
	if rdErr != nil {
		t.Fatalf("case 4h ReadDir: %v", rdErr)
	}
	for _, de := range entries4h {
		if strings.HasPrefix(de.Name(), ".stage.") {
			t.Fatalf("case 4h leaked .stage.* dir %s when no backup existed", de.Name())
		}
	}

	// 5. Invalid BBOX, zoom (including 64-bit shell-overflow digit strings on both zoom vars), malformed JSON catalogs,
	//    and isolated missing-CLI discovery fail closed without creating .bbops/tiles or invoking parent PATH tools.
	beforeFailArgsBytes, _ := os.ReadFile(argsLog)
	for _, tc := range []struct {
		name    string
		pathEnv string
		env     []string
	}{
		{"missing-cli-isolated", isolatedPathNoCLI, []string{"PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"explicit-bad-cli", isolatedPathNoCLI, []string{"PMTILES_BIN=/nonexistent/pmtiles", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"inverted-lon-bbox", isolatedPathWithPMTiles, []string{"BBOX=-122.35,37.70,-122.55,37.85", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"out-of-range-lat-bbox", isolatedPathWithPMTiles, []string{"BBOX=-122.55,37.70,-122.35,89.0", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"three-part-bbox", isolatedPathWithPMTiles, []string{"BBOX=-122.55,37.70,-122.35", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"basemap-zoom-27", isolatedPathWithPMTiles, []string{"BASEMAP_MAXZOOM=27", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"terrain-zoom-27", isolatedPathWithPMTiles, []string{"TERRAIN_MAXZOOM=27", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"basemap-zoom-overflow", isolatedPathWithPMTiles, []string{"BASEMAP_MAXZOOM=99999999999999999999999", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"terrain-zoom-overflow", isolatedPathWithPMTiles, []string{"TERRAIN_MAXZOOM=99999999999999999999999", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"basemap-zoom-leading-zero", isolatedPathWithPMTiles, []string{"BASEMAP_MAXZOOM=01", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"empty-tiles-dir", isolatedPathWithPMTiles, []string{"TILES_DIR=   ", "PROTOMAPS_BUILDS_URL=file://" + buildsJSONPath}},
		{"broken-trailing-builds-json", isolatedPathWithPMTiles, []string{"PROTOMAPS_BUILDS_URL=file://" + brokenTrailingBuildsPath}},
		{"nested-only-builds-json", isolatedPathWithPMTiles, []string{"PROTOMAPS_BUILDS_URL=file://" + nestedOnlyBuildsPath}},
		{"object-root-builds-json", isolatedPathWithPMTiles, []string{"PROTOMAPS_BUILDS_URL=file://" + objectRootBuildsPath}},
		{"non-object-elem-builds-json", isolatedPathWithPMTiles, []string{"PROTOMAPS_BUILDS_URL=file://" + nonObjectElemBuildsPath}},
		{"no-matching-key-builds-json", isolatedPathWithPMTiles, []string{"PROTOMAPS_BUILDS_URL=file://" + emptyBuildsJSONPath}},
	} {
		freshWork := t.TempDir()
		failOut, runErr := runScript(freshWork, tc.pathEnv, tc.env...)
		if runErr == nil {
			t.Fatalf("case %s unexpectedly succeeded:\n%s", tc.name, failOut)
		}
		if strings.Contains(failOut, "integer expression expected") {
			t.Fatalf("case %s triggered shell integer overflow:\n%s", tc.name, failOut)
		}
		if _, statErr := os.Stat(filepath.Join(freshWork, ".bbops", "tiles")); !os.IsNotExist(statErr) {
			t.Fatalf("case %s left .bbops/tiles behind (err=%v)", tc.name, statErr)
		}
	}
	afterFailArgsBytes, _ := os.ReadFile(argsLog)
	if !bytes.Equal(beforeFailArgsBytes, afterFailArgsBytes) {
		t.Fatalf("negative validation/JSON cases invoked pmtiles CLI:\nbefore=%q\nafter=%q", string(beforeFailArgsBytes), string(afterFailArgsBytes))
	}
	if poisonBytes, readErr := os.ReadFile(poisonLog); readErr == nil && len(poisonBytes) > 0 {
		t.Fatalf("parent PATH pmtiles/go-pmtiles leaked into isolated tests:\n%s", string(poisonBytes))
	}
}

// spec: host-runtime / Offline PMTiles HTTP Range serving, bundled coastline fallback, and host-allowlisted OGC edge routes
func TestDemoSITLScriptModesAndConditionalTilesDirForwarding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh script test requires Unix shell")
	}
	scriptPath := repoScriptPath(t, filepath.Join("scripts", "demo-sitl.sh"))
	taskfilePath := repoScriptPath(t, "Taskfile.yml")

	stubDir := t.TempDir()
	writeStub := func(name, body string) string {
		p := filepath.Join(stubDir, name)
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
		return p
	}

	// BBOPS_BIN records its exact CLI args and exits 0 cleanly (stopping the supervised demo).
	bbopsStub := writeStub("fake-bbops", `#!/bin/sh
printf '%s\n' "$*" > "$FAKE_BBOPS_LOG"
sleep 0.1
exit 0
`)
	// Long-lived peer stubs stay alive until demo-sitl.sh cleanup terminates them on bbops exit.
	bridgeStub := writeStub("fake-bridge", `#!/bin/sh
printf '%s\n' "$*" > "$FAKE_BRIDGE_LOG"
if [ "${FAKE_BRIDGE_FAIL:-0}" = "1" ]; then
  exit 0
fi
trap 'exit 0' INT TERM
while :; do sleep 0.05; done
`)
	sitlStub := writeStub("fake-bbnav", `#!/bin/sh
printf '%s\n' "$*" > "$FAKE_SITL_LOG"
trap 'exit 0' INT TERM
while :; do sleep 0.05; done
`)

	prepareWorkDir := func(workDir string) {
		t.Helper()
		uiDir := filepath.Join(workDir, "ui", "build")
		if err := os.MkdirAll(uiDir, 0o755); err != nil {
			t.Fatalf("mkdir ui/build: %v", err)
		}
		if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html>"), 0o600); err != nil {
			t.Fatalf("write index.html: %v", err)
		}
	}

	runDemo := func(workDir string, extraEnv ...string) (string, string, string, error) {
		prepareWorkDir(workDir)
		logDir := t.TempDir()
		bbopsLog := filepath.Join(logDir, "bbops.args")
		bridgeLog := filepath.Join(logDir, "bridge.args")
		sitlLog := filepath.Join(logDir, "sitl.args")

		cmd := exec.Command("sh", scriptPath)
		cmd.Dir = workDir
		cmd.Env = append([]string{
			"PATH=" + os.Getenv("PATH"),
			"TMPDIR=" + os.TempDir(),
			"BBOPS_BIN=" + bbopsStub,
			"BRIDGE_BIN=" + bridgeStub,
			"FAKE_BBOPS_LOG=" + bbopsLog,
			"FAKE_BRIDGE_LOG=" + bridgeLog,
			"FAKE_SITL_LOG=" + sitlLog,
		}, extraEnv...)
		out, err := cmd.CombinedOutput()
		readOpt := func(p string) string {
			b, _ := os.ReadFile(p)
			return strings.TrimSpace(string(b))
		}
		return string(out), readOpt(bbopsLog), readOpt(bridgeLog), err
	}

	// 1. DEMO_MODE=mock-sitl default ports without .bbops/tiles omits -tiles-dir and -http-port, agreeing on UDP 14550.
	w1 := t.TempDir()
	out, bbopsArgs, bridgeArgs, err := runDemo(w1, "DEMO_MODE=mock-sitl", "VEHICLES=4", "HZ=15")
	if err != nil {
		t.Fatalf("mock-sitl without tiles failed: %v\nout:\n%s", err, out)
	}
	if strings.Contains(bbopsArgs, "-tiles-dir") || strings.Contains(bbopsArgs, "-http-port") {
		t.Fatalf("mock-sitl default flags unexpectedly included -tiles-dir or -http-port: %q", bbopsArgs)
	}
	if !strings.Contains(bbopsArgs, "-mavlink-udp-port 14550") {
		t.Fatalf("mock-sitl default host args missing -mavlink-udp-port 14550: %q", bbopsArgs)
	}
	if bridgeArgs != "-vehicles 4 -start-sysid 1 -hz 15 -target 127.0.0.1:14550" {
		t.Fatalf("unexpected mock-sitl swarm args: %q", bridgeArgs)
	}

	// 2. DEMO_MODE=mock-sitl with .bbops/tiles and custom HTTP_PORT + BBOPS_UDP_PORT forwards both and passes -tiles-dir.
	w2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(w2, ".bbops", "tiles"), 0o755); err != nil {
		t.Fatalf("mkdir .bbops/tiles: %v", err)
	}
	out, bbopsArgs, bridgeArgs, err = runDemo(w2, "DEMO_MODE=mock-sitl", "HTTP_PORT=18888", "BBOPS_UDP_PORT=15515")
	if err != nil {
		t.Fatalf("mock-sitl with tiles + custom ports failed: %v\nout:\n%s", err, out)
	}
	if bbopsArgs != "-ui-dir ui/build -data-dir .bbops/mock-sitl-data -mavlink-udp-port 15515 -http-port 18888 -tiles-dir .bbops/tiles" {
		t.Fatalf("unexpected mock-sitl custom host args: %q", bbopsArgs)
	}
	if bridgeArgs != "-vehicles 3 -start-sysid 1 -hz 20 -target 127.0.0.1:15515" {
		t.Fatalf("unexpected mock-sitl custom swarm args: %q", bridgeArgs)
	}

	// 3. Explicit TILES_DIR="" suppresses -tiles-dir even when .bbops/tiles exists; symlink .bbops/tiles is not auto-mounted.
	_, bbopsArgsEmpty, _, err := runDemo(w2, "DEMO_MODE=mock-sitl", "TILES_DIR=")
	if err != nil || strings.Contains(bbopsArgsEmpty, "-tiles-dir") {
		t.Fatalf("TILES_DIR='' should omit -tiles-dir (err=%v, args=%q)", err, bbopsArgsEmpty)
	}
	wSymlink := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wSymlink, ".bbops"), 0o755); err != nil {
		t.Fatalf("mkdir .bbops: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(wSymlink, ".bbops", "tiles")); err != nil {
		t.Fatalf("symlink .bbops/tiles: %v", err)
	}
	_, bbopsArgsSym, _, err := runDemo(wSymlink, "DEMO_MODE=mock-sitl")
	if err != nil || strings.Contains(bbopsArgsSym, "-tiles-dir") {
		t.Fatalf("symlink .bbops/tiles should not be auto-mounted (err=%v, args=%q)", err, bbopsArgsSym)
	}

	// 4. DEMO_MODE=sitl passes -tiles-dir .bbops/tiles, HTTP_PORT, BBOPS_UDP_PORT, and explicit TILES_DIR verbatim.
	out, bbopsArgsSitl, bridgeArgsSitl, err := runDemo(w2, "BBNAV_BIN="+sitlStub, "HTTP_PORT=18890", "BBOPS_UDP_PORT=15520")
	if err != nil {
		t.Fatalf("sitl with .bbops/tiles + custom ports failed: %v\nout:\n%s", err, out)
	}
	if bbopsArgsSitl != "-ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 15520 -http-port 18890 -tiles-dir .bbops/tiles" {
		t.Fatalf("unexpected sitl host args: %q", bbopsArgsSitl)
	}
	if bridgeArgsSitl != "-bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:15520" {
		t.Fatalf("unexpected sitl bridge args: %q", bridgeArgsSitl)
	}
	_, bbopsArgsExplicit, _, err := runDemo(w1, "BBNAV_BIN="+sitlStub, "TILES_DIR=/custom/explicit-tiles")
	if err != nil || !strings.HasSuffix(bbopsArgsExplicit, "-tiles-dir /custom/explicit-tiles") {
		t.Fatalf("explicit TILES_DIR not forwarded (err=%v, args=%q)", err, bbopsArgsExplicit)
	}

	// 5. End-to-end Taskfile.yml forwarding for both demo:mock-sitl and demo:sitl across default, env, and trailing Task CLI vars (Finding 5).
	taskBin, taskLookErr := exec.LookPath("task")
	if taskLookErr != nil {
		t.Fatalf("task binary required in test environment: %v", taskLookErr)
	}
	taskWork := t.TempDir()
	prepareWorkDir(taskWork)
	if err := os.MkdirAll(filepath.Join(taskWork, "scripts"), 0o755); err != nil {
		t.Fatalf("mkdir taskWork/scripts: %v", err)
	}
	scriptBytes, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read demo-sitl.sh: %v", err)
	}
	if err := os.WriteFile(filepath.Join(taskWork, "scripts", "demo-sitl.sh"), scriptBytes, 0o755); err != nil {
		t.Fatalf("copy demo-sitl.sh: %v", err)
	}
	taskfileBytes, err := os.ReadFile(taskfilePath)
	if err != nil {
		t.Fatalf("read Taskfile.yml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(taskWork, "Taskfile.yml"), taskfileBytes, 0o600); err != nil {
		t.Fatalf("copy Taskfile.yml: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(taskWork, ".bbops", "tiles"), 0o755); err != nil {
		t.Fatalf("mkdir taskWork .bbops/tiles: %v", err)
	}

	runTaskTarget := func(extraEnv []string, taskArgs ...string) (string, string, string) {
		t.Helper()
		logDir := t.TempDir()
		bbopsLog := filepath.Join(logDir, "bbops.args")
		bridgeLog := filepath.Join(logDir, "bridge.args")
		sitlLog := filepath.Join(logDir, "sitl.args")

		cmd := exec.Command(taskBin, taskArgs...)
		cmd.Dir = taskWork
		cmd.Env = append([]string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + os.Getenv("HOME"),
			"TMPDIR=" + os.TempDir(),
			"BBOPS_BIN=" + bbopsStub,
			"BRIDGE_BIN=" + bridgeStub,
			"BBNAV_BIN=" + sitlStub,
			"FAKE_BBOPS_LOG=" + bbopsLog,
			"FAKE_BRIDGE_LOG=" + bridgeLog,
			"FAKE_SITL_LOG=" + sitlLog,
		}, extraEnv...)
		taskOut, runErr := cmd.CombinedOutput()
		if runErr != nil {
			t.Fatalf("task %v (env=%v) failed: %v\nout:\n%s", taskArgs, extraEnv, runErr, string(taskOut))
		}
		bHost, _ := os.ReadFile(bbopsLog)
		bPeer, _ := os.ReadFile(bridgeLog)
		return string(taskOut), strings.TrimSpace(string(bHost)), strings.TrimSpace(string(bPeer))
	}

	// Default ports via task demo:mock-sitl
	_, defHost, defPeer := runTaskTarget(nil, "demo:mock-sitl")
	if defHost != "-ui-dir ui/build -data-dir .bbops/mock-sitl-data -mavlink-udp-port 14550 -tiles-dir .bbops/tiles" ||
		defPeer != "-vehicles 3 -start-sysid 1 -hz 20 -target 127.0.0.1:14550" {
		t.Fatalf("task demo:mock-sitl defaults mismatch: host=%q peer=%q", defHost, defPeer)
	}
	// Environment overrides via task demo:mock-sitl and task demo:sitl
	_, envMockHost, envMockPeer := runTaskTarget([]string{"HTTP_PORT=18888", "BBOPS_UDP_PORT=15515"}, "demo:mock-sitl")
	if envMockHost != "-ui-dir ui/build -data-dir .bbops/mock-sitl-data -mavlink-udp-port 15515 -http-port 18888 -tiles-dir .bbops/tiles" ||
		envMockPeer != "-vehicles 3 -start-sysid 1 -hz 20 -target 127.0.0.1:15515" {
		t.Fatalf("task demo:mock-sitl env ports mismatch: host=%q peer=%q", envMockHost, envMockPeer)
	}
	_, envSitlHost, envSitlPeer := runTaskTarget([]string{"HTTP_PORT=18887", "BBOPS_UDP_PORT=15514"}, "demo:sitl")
	if envSitlHost != "-ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 15514 -http-port 18887 -tiles-dir .bbops/tiles" ||
		envSitlPeer != "-bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:15514" {
		t.Fatalf("task demo:sitl env ports mismatch: host=%q peer=%q", envSitlHost, envSitlPeer)
	}
	// Trailing Task CLI variables via task demo:mock-sitl and task demo:sitl
	_, cliMockHost, cliMockPeer := runTaskTarget(nil, "demo:mock-sitl", "HTTP_PORT=18889", "BBOPS_UDP_PORT=15516")
	if cliMockHost != "-ui-dir ui/build -data-dir .bbops/mock-sitl-data -mavlink-udp-port 15516 -http-port 18889 -tiles-dir .bbops/tiles" ||
		cliMockPeer != "-vehicles 3 -start-sysid 1 -hz 20 -target 127.0.0.1:15516" {
		t.Fatalf("task demo:mock-sitl trailing CLI ports mismatch: host=%q peer=%q", cliMockHost, cliMockPeer)
	}
	_, cliSitlHost, cliSitlPeer := runTaskTarget(nil, "demo:sitl", "HTTP_PORT=18891", "BBOPS_UDP_PORT=15517")
	if cliSitlHost != "-ui-dir ui/build -data-dir .bbops/sitl-data -mavlink-udp-port 15517 -http-port 18891 -tiles-dir .bbops/tiles" ||
		cliSitlPeer != "-bridge-sitl 127.0.0.1:14551 -target 127.0.0.1:15517" {
		t.Fatalf("task demo:sitl trailing CLI ports mismatch: host=%q peer=%q", cliSitlHost, cliSitlPeer)
	}

	// 6. Unexpected mock-sitl worker exit and invalid DEMO_MODE fail closed with non-zero exit code.
	if _, _, _, err := runDemo(w1, "DEMO_MODE=mock-sitl", "FAKE_BRIDGE_FAIL=1"); err == nil {
		t.Fatal("unexpected mock-sitl exit should propagate non-zero failure")
	}
	if _, _, _, err := runDemo(w1, "DEMO_MODE=bogus"); err == nil {
		t.Fatal("unsupported DEMO_MODE should fail closed")
	}
}
