// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// PMTilesHeaderSize is the fixed 127-byte PMTiles v3 binary header length.
	PMTilesHeaderSize = 127
	// PMTilesSpecVersion is the PMTiles v3 binary archive specification version.
	PMTilesSpecVersion = 3
	// MaxBundledCoastlineBytes enforces the < 2 MB embedded coastline fallback budget.
	MaxBundledCoastlineBytes = 2 * 1024 * 1024

	pmtilesMagic       = "PMTiles"
	pmtilesCompNone    = 1
	pmtilesCompGzip    = 2
	pmtilesTileTypeMVT = 1
	pmtilesTileTypePNG = 2
	pmtilesTileTypeMLT = 6
	mvtExtent          = 4096
)

var (
	bundledCoastlineOnce  sync.Once
	bundledCoastlineBytes []byte
	bundledCoastlineErr   error
	bundledCoastlineMTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

// PMTilesTile is a single Z/X/Y tile payload for BuildPMTilesArchive.
type PMTilesTile struct {
	Z    int
	X    int
	Y    int
	Data []byte
}

// PMTilesHeaderSummary holds validated archive header and metadata properties.
type PMTilesHeaderSummary struct {
	SpecVersion  uint8
	TileType     string
	Kind         string
	MinZoom      uint8
	MaxZoom      uint8
	SizeBytes    int64
	VectorLayers []string
}

// ZXYToTileID maps a WebMercatorQuad (z, x, y) coordinate to its PMTiles v3 64-bit Hilbert TileID.
func ZXYToTileID(z, x, y int) (uint64, error) {
	if z < 0 || z > 26 {
		return 0, fmt.Errorf("pmtiles: zoom %d outside 0..26", z)
	}
	limit := 1 << z
	if x < 0 || x >= limit || y < 0 || y >= limit {
		return 0, fmt.Errorf("pmtiles: tile %d/%d/%d outside zoom bounds", z, x, y)
	}
	acc := ((uint64(1)<<(2*z) - 1) / 3)
	tx := int64(x)
	ty := int64(y)
	for a := z - 1; a >= 0; a-- {
		s := int64(1) << a
		rx := tx & s
		ry := ty & s
		acc += uint64(((3 * rx) ^ ry) * s)
		if ry == 0 {
			if rx != 0 {
				tx, ty = s-1-ty, s-1-tx
			} else {
				tx, ty = ty, tx
			}
		}
	}
	return acc, nil
}

type pmtilesDirEntry struct {
	tileID    uint64
	offset    uint64
	length    uint64
	runLength uint64
	data      []byte
}

// BuildPMTilesArchive encodes a deterministic, clustered, uncompressed PMTiles v3 archive.
func BuildPMTilesArchive(tileType uint8, minZoom, maxZoom, centerZoom uint8, metadata map[string]any, tiles []PMTilesTile) ([]byte, error) {
	if tileType == 0 || tileType > 6 {
		return nil, fmt.Errorf("pmtiles: unsupported tile type %d", tileType)
	}
	if minZoom > maxZoom || maxZoom > 26 {
		return nil, fmt.Errorf("pmtiles: invalid zoom range %d..%d", minZoom, maxZoom)
	}
	if len(tiles) == 0 {
		return nil, errors.New("pmtiles: at least one tile is required")
	}

	entries := make([]pmtilesDirEntry, 0, len(tiles))
	seen := make(map[uint64]struct{}, len(tiles))
	for _, t := range tiles {
		if len(t.Data) == 0 {
			return nil, fmt.Errorf("pmtiles: empty payload for tile %d/%d/%d", t.Z, t.X, t.Y)
		}
		id, err := ZXYToTileID(t.Z, t.X, t.Y)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[id]; dup {
			return nil, fmt.Errorf("pmtiles: duplicate tile %d/%d/%d", t.Z, t.X, t.Y)
		}
		seen[id] = struct{}{}
		entries = append(entries, pmtilesDirEntry{
			tileID:    id,
			length:    uint64(len(t.Data)),
			runLength: 1,
			data:      t.Data,
		})
	}

	slices.SortFunc(entries, func(a, b pmtilesDirEntry) int {
		if a.tileID < b.tileID {
			return -1
		}
		if a.tileID > b.tileID {
			return 1
		}
		return 0
	})

	var tileData bytes.Buffer
	dedupOffsets := make(map[string]uint64, len(entries))
	uniqueContents := uint64(0)
	for i := range entries {
		key := string(entries[i].data)
		if existingOff, ok := dedupOffsets[key]; ok {
			entries[i].offset = existingOff
			continue
		}
		off := uint64(tileData.Len())
		_, _ = tileData.Write(entries[i].data)
		dedupOffsets[key] = off
		entries[i].offset = off
		uniqueContents++
	}

	rootDir := encodePMTilesDirectory(entries)
	if PMTilesHeaderSize+len(rootDir) > 16384 {
		return nil, fmt.Errorf("pmtiles: header + root directory (%d bytes) exceeds 16 KiB initial range budget", PMTilesHeaderSize+len(rootDir))
	}

	if metadata == nil {
		metadata = map[string]any{}
	}
	metaBytes, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("pmtiles: marshal metadata: %w", err)
	}

	rootOff := uint64(PMTilesHeaderSize)
	rootLen := uint64(len(rootDir))
	metaOff := rootOff + rootLen
	metaLen := uint64(len(metaBytes))
	leafOff := metaOff + metaLen
	tileOff := leafOff
	tileLen := uint64(tileData.Len())

	var header [PMTilesHeaderSize]byte
	copy(header[0:7], pmtilesMagic)
	header[7] = PMTilesSpecVersion
	binary.LittleEndian.PutUint64(header[8:16], rootOff)
	binary.LittleEndian.PutUint64(header[16:24], rootLen)
	binary.LittleEndian.PutUint64(header[24:32], metaOff)
	binary.LittleEndian.PutUint64(header[32:40], metaLen)
	binary.LittleEndian.PutUint64(header[40:48], leafOff)
	binary.LittleEndian.PutUint64(header[48:56], 0)
	binary.LittleEndian.PutUint64(header[56:64], tileOff)
	binary.LittleEndian.PutUint64(header[64:72], tileLen)
	binary.LittleEndian.PutUint64(header[72:80], uint64(len(entries)))
	binary.LittleEndian.PutUint64(header[80:88], uint64(len(entries)))
	binary.LittleEndian.PutUint64(header[88:96], uniqueContents)
	header[96] = 1 // clustered
	header[97] = pmtilesCompNone
	header[98] = pmtilesCompNone
	header[99] = tileType
	header[100] = minZoom
	header[101] = maxZoom
	putInt32LE(header[102:106], -1800000000)
	putInt32LE(header[106:110], -850511287)
	putInt32LE(header[110:114], 1800000000)
	putInt32LE(header[114:118], 850511287)
	header[118] = centerZoom
	putInt32LE(header[119:123], 0)
	putInt32LE(header[123:127], 0)

	out := make([]byte, 0, int(tileOff+tileLen))
	out = append(out, header[:]...)
	out = append(out, rootDir...)
	out = append(out, metaBytes...)
	out = append(out, tileData.Bytes()...)
	return out, nil
}

func putInt32LE(dst []byte, v int32) {
	binary.LittleEndian.PutUint32(dst, uint32(v))
}

func encodePMTilesDirectory(entries []pmtilesDirEntry) []byte {
	var out []byte
	out = binary.AppendUvarint(out, uint64(len(entries)))
	var lastID uint64
	for _, e := range entries {
		out = binary.AppendUvarint(out, e.tileID-lastID)
		lastID = e.tileID
	}
	for _, e := range entries {
		out = binary.AppendUvarint(out, e.runLength)
	}
	for _, e := range entries {
		out = binary.AppendUvarint(out, e.length)
	}
	for i, e := range entries {
		if i > 0 && e.offset == entries[i-1].offset+entries[i-1].length {
			out = binary.AppendUvarint(out, 0)
		} else {
			out = binary.AppendUvarint(out, e.offset+1)
		}
	}
	return out
}

// InspectPMTilesHeader validates a PMTiles v3 header and classifies the archive as vector, raster, or raster-dem.
func InspectPMTilesHeader(r io.ReaderAt, size int64, filenameHint string) (PMTilesHeaderSummary, error) {
	if size < PMTilesHeaderSize {
		return PMTilesHeaderSummary{}, fmt.Errorf("pmtiles: archive shorter than %d-byte header (%d bytes)", PMTilesHeaderSize, size)
	}
	var hdr [PMTilesHeaderSize]byte
	if _, err := r.ReadAt(hdr[:], 0); err != nil {
		return PMTilesHeaderSummary{}, fmt.Errorf("pmtiles: read header: %w", err)
	}
	if string(hdr[0:7]) != pmtilesMagic {
		return PMTilesHeaderSummary{}, errors.New("pmtiles: invalid magic bytes")
	}
	ver := hdr[7]
	if ver != PMTilesSpecVersion {
		return PMTilesHeaderSummary{}, fmt.Errorf("pmtiles: unsupported spec version %d", ver)
	}
	uSize := uint64(size)
	rootOff := binary.LittleEndian.Uint64(hdr[8:16])
	rootLen := binary.LittleEndian.Uint64(hdr[16:24])
	if rootLen == 0 || rootOff < PMTilesHeaderSize || rootOff > uSize || rootLen > uSize-rootOff {
		return PMTilesHeaderSummary{}, errors.New("pmtiles: root directory bounds invalid or exceed file size")
	}
	metaOff := binary.LittleEndian.Uint64(hdr[24:32])
	metaLen := binary.LittleEndian.Uint64(hdr[32:40])
	if metaOff > uSize || metaLen > uSize-metaOff || (metaLen > 0 && metaOff < PMTilesHeaderSize) {
		return PMTilesHeaderSummary{}, errors.New("pmtiles: metadata bounds invalid or exceed file size")
	}
	leafOff := binary.LittleEndian.Uint64(hdr[40:48])
	leafLen := binary.LittleEndian.Uint64(hdr[48:56])
	if leafOff > uSize || leafLen > uSize-leafOff || (leafLen > 0 && leafOff < PMTilesHeaderSize) {
		return PMTilesHeaderSummary{}, errors.New("pmtiles: leaf directory bounds invalid or exceed file size")
	}
	tileOff := binary.LittleEndian.Uint64(hdr[56:64])
	tileLen := binary.LittleEndian.Uint64(hdr[64:72])
	if tileLen == 0 || tileOff < PMTilesHeaderSize || tileOff > uSize || tileLen > uSize-tileOff {
		return PMTilesHeaderSummary{}, errors.New("pmtiles: tile data bounds invalid or exceed file size")
	}

	internalComp := hdr[97]
	tileComp := hdr[98]
	if internalComp < 1 || internalComp > 4 || tileComp < 1 || tileComp > 4 {
		return PMTilesHeaderSummary{}, fmt.Errorf("pmtiles: invalid compression codes (%d, %d)", internalComp, tileComp)
	}
	rawType := hdr[99]
	minZoom := hdr[100]
	maxZoom := hdr[101]
	if minZoom > maxZoom || maxZoom > 26 {
		return PMTilesHeaderSummary{}, fmt.Errorf("pmtiles: invalid header zoom range %d..%d", minZoom, maxZoom)
	}

	var tileType, kind string
	switch rawType {
	case pmtilesTileTypeMVT:
		tileType = "mvt"
		kind = "vector"
	case pmtilesTileTypePNG:
		tileType = "png"
		kind = "raster"
	case 3:
		tileType = "jpeg"
		kind = "raster"
	case 4:
		tileType = "webp"
		kind = "raster"
	case 5:
		tileType = "avif"
		kind = "raster"
	case pmtilesTileTypeMLT:
		tileType = "mlt"
		kind = "vector"
	default:
		return PMTilesHeaderSummary{}, fmt.Errorf("pmtiles: unsupported header tile type %d", rawType)
	}

	metaDoc := readPMTilesJSONMetadata(r, size, metaOff, metaLen, internalComp)
	var vectorLayers []string
	if kind == "vector" && metaDoc != nil {
		vectorLayers = extractPMTilesVectorLayers(metaDoc)
	}
	if kind == "raster" {
		lowerName := strings.ToLower(filenameHint)
		if strings.Contains(lowerName, "terrarium") || strings.HasSuffix(lowerName, "-dem.pmtiles") || strings.HasSuffix(lowerName, "_dem.pmtiles") {
			kind = "raster-dem"
		} else if metaDoc != nil {
			if enc, _ := metaDoc["encoding"].(string); strings.EqualFold(enc, "terrarium") {
				kind = "raster-dem"
			} else if typ, _ := metaDoc["type"].(string); strings.EqualFold(typ, "raster-dem") {
				kind = "raster-dem"
			}
		}
	}

	return PMTilesHeaderSummary{
		SpecVersion:  ver,
		TileType:     tileType,
		Kind:         kind,
		MinZoom:      minZoom,
		MaxZoom:      maxZoom,
		SizeBytes:    size,
		VectorLayers: vectorLayers,
	}, nil
}

func readPMTilesJSONMetadata(r io.ReaderAt, size int64, metaOff, metaLen uint64, internalComp uint8) map[string]any {
	const (
		maxCompressedMetaBytes   = 64 * 1024
		maxDecompressedMetaBytes = 256 * 1024
	)
	if metaLen == 0 || metaLen > maxCompressedMetaBytes || metaOff > uint64(size) || metaLen > uint64(size)-metaOff {
		return nil
	}
	rawBuf := make([]byte, metaLen)
	if _, err := r.ReadAt(rawBuf, int64(metaOff)); err != nil {
		return nil
	}
	var jsonBytes []byte
	switch internalComp {
	case pmtilesCompNone:
		jsonBytes = rawBuf
	case pmtilesCompGzip:
		gz, err := gzip.NewReader(bytes.NewReader(rawBuf))
		if err != nil {
			return nil
		}
		defer func() { _ = gz.Close() }()
		decoded, readErr := io.ReadAll(io.LimitReader(gz, maxDecompressedMetaBytes+1))
		if readErr != nil || len(decoded) > maxDecompressedMetaBytes {
			return nil
		}
		jsonBytes = decoded
	default:
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(jsonBytes, &doc); err != nil {
		return nil
	}
	return doc
}

func extractPMTilesVectorLayers(metaDoc map[string]any) []string {
	rawList, ok := metaDoc["vector_layers"].([]any)
	if !ok || len(rawList) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(rawList))
	out := make([]string, 0, len(rawList))
	for _, item := range rawList {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, ok := obj["id"].(string)
		if !ok || id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// BundledCoastlinePMTiles returns the deterministic < 2 MB embedded global coastline MVT PMTiles v3 archive.
func BundledCoastlinePMTiles() ([]byte, error) {
	bundledCoastlineOnce.Do(func() {
		bundledCoastlineBytes, bundledCoastlineErr = buildBundledCoastlineArchive()
	})
	return bundledCoastlineBytes, bundledCoastlineErr
}

// continentalOutlines holds clean-room simplified [lonDeg, latDeg] continental coastline rings.
var continentalOutlines = [][][2]float64{
	// North America
	{{-168, 66}, {-140, 70}, {-95, 72}, {-62, 66}, {-53, 47}, {-75, 35}, {-81, 25}, {-90, 21}, {-84, 9}, {-97, 16}, {-105, 20}, {-117, 32}, {-124, 48}, {-140, 60}, {-168, 66}},
	// South America
	{{-80, 9}, {-62, 11}, {-50, 1}, {-35, -6}, {-39, -18}, {-53, -33}, {-68, -55}, {-75, -52}, {-71, -30}, {-77, -12}, {-81, -4}, {-80, 9}},
	// Greenland
	{{-53, 60}, {-42, 60}, {-22, 70}, {-18, 82}, {-55, 82}, {-72, 77}, {-53, 60}},
	// Eurasia
	{{-10, 36}, {-9, 43}, {-2, 48}, {8, 54}, {10, 63}, {28, 71}, {60, 70}, {105, 77}, {178, 66}, {142, 54}, {130, 42}, {122, 31}, {108, 20}, {103, 1}, {96, 16}, {88, 22}, {77, 8}, {68, 24}, {56, 26}, {44, 12}, {34, 30}, {26, 36}, {14, 38}, {5, 43}, {-5, 36}, {-10, 36}},
	// Africa
	{{-17, 15}, {-6, 36}, {10, 37}, {32, 31}, {43, 12}, {51, 12}, {40, -11}, {33, -26}, {20, -35}, {18, -34}, {12, -17}, {9, 4}, {-8, 4}, {-17, 15}},
	// Australia
	{{114, -22}, {129, -14}, {142, -11}, {153, -28}, {147, -39}, {131, -32}, {115, -34}, {114, -22}},
	// Antarctica
	{{-180, -84}, {-180, -68}, {-120, -73}, {-60, -64}, {0, -70}, {70, -68}, {140, -66}, {180, -72}, {180, -84}, {-180, -84}},
}

func buildBundledCoastlineArchive() ([]byte, error) {
	const (
		minZ = 0
		maxZ = 2
	)
	var tiles []PMTilesTile
	for z := minZ; z <= maxZ; z++ {
		dim := 1 << z
		for x := 0; x < dim; x++ {
			for y := 0; y < dim; y++ {
				mvt := encodeCoastlineMVTTile(z, x, y)
				tiles = append(tiles, PMTilesTile{Z: z, X: x, Y: y, Data: mvt})
			}
		}
	}
	metadata := map[string]any{
		"name":        "bbops-offline-coastline",
		"description": "Clean-room bundled <2 MB global vector coastline fallback",
		"format":      "pbf",
		"type":        "baselayer",
		"vector_layers": []map[string]any{
			{"id": "land", "minzoom": minZ, "maxzoom": maxZ},
			{"id": "coastline", "minzoom": minZ, "maxzoom": maxZ},
		},
	}
	archive, err := BuildPMTilesArchive(pmtilesTileTypeMVT, minZ, maxZ, 1, metadata, tiles)
	if err != nil {
		return nil, err
	}
	if len(archive) >= MaxBundledCoastlineBytes {
		return nil, fmt.Errorf("pmtiles: bundled coastline size %d exceeds %d-byte limit", len(archive), MaxBundledCoastlineBytes)
	}
	return archive, nil
}

func lonLatToTileExtent(lonDeg, latDeg float64, z, tileX, tileY int) (int32, int32) {
	clampedLat := math.Max(-85.05112878, math.Min(85.05112878, latDeg))
	latRad := clampedLat * math.Pi / 180.0
	n := float64(int(1) << z)
	worldX := ((lonDeg + 180.0) / 360.0) * n
	worldY := ((1.0 - math.Log(math.Tan(latRad)+1.0/math.Cos(latRad))/math.Pi) * 0.5) * n
	localX := int32(math.Round((worldX - float64(tileX)) * mvtExtent))
	localY := int32(math.Round((worldY - float64(tileY)) * mvtExtent))
	return localX, localY
}

func encodeCoastlineMVTTile(z, tileX, tileY int) []byte {
	const margin = 512
	var landFeatures [][]byte
	var lineFeatures [][]byte

	for idx, ring := range continentalOutlines {
		pts := make([][2]int32, 0, len(ring))
		inTileBounds := false
		for _, ll := range ring {
			px, py := lonLatToTileExtent(ll[0], ll[1], z, tileX, tileY)
			if len(pts) > 0 && pts[len(pts)-1][0] == px && pts[len(pts)-1][1] == py {
				continue
			}
			if px >= -margin && px <= mvtExtent+margin && py >= -margin && py <= mvtExtent+margin {
				inTileBounds = true
			}
			pts = append(pts, [2]int32{px, py})
		}
		if !inTileBounds || len(pts) < 3 {
			continue
		}
		lineGeom := encodeMVTLineString(pts)
		if len(lineGeom) > 0 {
			lineFeatures = append(lineFeatures, encodeMVTFeature(uint64(idx+1), 2, lineGeom))
		}
		polyPts := ensureClockwiseRing(pts)
		if len(polyPts) >= 3 {
			polyGeom := encodeMVTPolygonRing(polyPts)
			if len(polyGeom) > 0 {
				landFeatures = append(landFeatures, encodeMVTFeature(uint64(idx+1), 3, polyGeom))
			}
		}
	}

	var tileBuf []byte
	landLayer := encodeMVTLayer("land", landFeatures)
	tileBuf = appendProtoBytes(tileBuf, 3, landLayer)
	coastLayer := encodeMVTLayer("coastline", lineFeatures)
	tileBuf = appendProtoBytes(tileBuf, 3, coastLayer)
	return tileBuf
}

func ensureClockwiseRing(pts [][2]int32) [][2]int32 {
	open := pts
	if len(open) > 1 && open[0] == open[len(open)-1] {
		open = open[:len(open)-1]
	}
	if len(open) < 3 {
		return nil
	}
	var area2 int64
	for i := range open {
		next := open[(i+1)%len(open)]
		area2 += int64(open[i][0])*int64(next[1]) - int64(next[0])*int64(open[i][1])
	}
	if area2 == 0 {
		return nil
	}
	out := make([][2]int32, len(open))
	if area2 > 0 {
		copy(out, open)
	} else {
		for i := range open {
			out[i] = open[len(open)-1-i]
		}
	}
	return out
}

func zigZag32(v int32) uint64 {
	return uint64(uint32((v << 1) ^ (v >> 31)))
}

func encodeMVTLineString(pts [][2]int32) []byte {
	if len(pts) < 2 {
		return nil
	}
	var geom []byte
	geom = binary.AppendUvarint(geom, (1&0x7)|(1<<3)) // MoveTo(1)
	geom = binary.AppendUvarint(geom, zigZag32(pts[0][0]))
	geom = binary.AppendUvarint(geom, zigZag32(pts[0][1]))
	lineCount := uint64(len(pts) - 1)
	geom = binary.AppendUvarint(geom, (2&0x7)|(lineCount<<3)) // LineTo(N)
	cx, cy := pts[0][0], pts[0][1]
	for i := 1; i < len(pts); i++ {
		dx := pts[i][0] - cx
		dy := pts[i][1] - cy
		geom = binary.AppendUvarint(geom, zigZag32(dx))
		geom = binary.AppendUvarint(geom, zigZag32(dy))
		cx, cy = pts[i][0], pts[i][1]
	}
	return geom
}

func encodeMVTPolygonRing(openPts [][2]int32) []byte {
	if len(openPts) < 3 {
		return nil
	}
	var geom []byte
	geom = binary.AppendUvarint(geom, (1&0x7)|(1<<3)) // MoveTo(1)
	geom = binary.AppendUvarint(geom, zigZag32(openPts[0][0]))
	geom = binary.AppendUvarint(geom, zigZag32(openPts[0][1]))
	lineCount := uint64(len(openPts) - 1)
	geom = binary.AppendUvarint(geom, (2&0x7)|(lineCount<<3)) // LineTo(N)
	cx, cy := openPts[0][0], openPts[0][1]
	for i := 1; i < len(openPts); i++ {
		dx := openPts[i][0] - cx
		dy := openPts[i][1] - cy
		geom = binary.AppendUvarint(geom, zigZag32(dx))
		geom = binary.AppendUvarint(geom, zigZag32(dy))
		cx, cy = openPts[i][0], openPts[i][1]
	}
	geom = binary.AppendUvarint(geom, (7&0x7)|(1<<3)) // ClosePath(1)
	return geom
}

func encodeMVTFeature(id uint64, geomType uint64, packedGeom []byte) []byte {
	var f []byte
	f = appendProtoVarint(f, 1, id)
	f = appendProtoVarint(f, 3, geomType)
	f = appendProtoBytes(f, 4, packedGeom)
	return f
}

func encodeMVTLayer(name string, features [][]byte) []byte {
	var l []byte
	l = appendProtoVarint(l, 15, 2) // MVT version 2
	l = appendProtoBytes(l, 1, []byte(name))
	for _, feat := range features {
		l = appendProtoBytes(l, 2, feat)
	}
	l = appendProtoVarint(l, 5, mvtExtent)
	return l
}

func appendProtoVarint(dst []byte, fieldNum uint64, val uint64) []byte {
	dst = binary.AppendUvarint(dst, fieldNum<<3)
	dst = binary.AppendUvarint(dst, val)
	return dst
}

func appendProtoBytes(dst []byte, fieldNum uint64, payload []byte) []byte {
	dst = binary.AppendUvarint(dst, (fieldNum<<3)|2)
	dst = binary.AppendUvarint(dst, uint64(len(payload)))
	dst = append(dst, payload...)
	return dst
}

// BuildTerrariumDEMPMTiles builds a compact Terrarium RGB Raster-DEM PMTiles v3 archive
// encoding uniform elevationM meters (`(R*256 + G + B/256) - 32768`) across minZoom..maxZoom.
func BuildTerrariumDEMPMTiles(minZoom, maxZoom uint8, elevationM float64) ([]byte, error) {
	shifted := math.Max(0, math.Min(65535.996, elevationM+32768.0))
	whole := math.Floor(shifted)
	rByte := uint8(int(whole) / 256)
	gByte := uint8(int(whole) % 256)
	bByte := uint8(math.Round((shifted - whole) * 256.0))

	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	px := color.NRGBA{R: rByte, G: gByte, B: bByte, A: 255}
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetNRGBA(x, y, px)
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return nil, fmt.Errorf("pmtiles: encode terrarium PNG: %w", err)
	}
	pngBytes := pngBuf.Bytes()

	var tiles []PMTilesTile
	for z := int(minZoom); z <= int(maxZoom); z++ {
		dim := 1 << z
		for x := 0; x < dim; x++ {
			for y := 0; y < dim; y++ {
				tiles = append(tiles, PMTilesTile{Z: z, X: x, Y: y, Data: pngBytes})
			}
		}
	}
	metadata := map[string]any{
		"name":     "bbops-terrarium-dem",
		"type":     "raster-dem",
		"encoding": "terrarium",
		"format":   "png",
	}
	return BuildPMTilesArchive(pmtilesTileTypePNG, minZoom, maxZoom, minZoom, metadata, tiles)
}

func lonLatToTileXY(lonDeg, latDeg float64, z int) (int, int) {
	clampedLat := math.Max(-85.05112878, math.Min(85.05112878, latDeg))
	latRad := clampedLat * math.Pi / 180.0
	dim := 1 << z
	n := float64(dim)
	tx := int(math.Floor(((lonDeg + 180.0) / 360.0) * n))
	ty := int(math.Floor(((1.0 - math.Log(math.Tan(latRad)+1.0/math.Cos(latRad))/math.Pi) * 0.5) * n))
	if tx < 0 {
		tx = 0
	} else if tx >= dim {
		tx = dim - 1
	}
	if ty < 0 {
		ty = 0
	} else if ty >= dim {
		ty = dim - 1
	}
	return tx, ty
}

// BuildSingleLayerVectorPMTiles builds a deterministic MVT PMTiles v3 archive carrying a custom
// vector_layers[].id (for example "roads") across minZoom..maxZoom from [lonDeg, latDeg] polylines.
func BuildSingleLayerVectorPMTiles(layerName string, minZoom, maxZoom uint8, polylines [][][2]float64) ([]byte, error) {
	if layerName == "" {
		return nil, errors.New("pmtiles: vector layer name is required")
	}
	trimmedLayer := layerName
	if len(polylines) == 0 {
		return nil, errors.New("pmtiles: at least one polyline is required")
	}
	minLon, maxLon := 180.0, -180.0
	minLat, maxLat := 90.0, -90.0
	hasVertex := false
	for _, line := range polylines {
		for _, ll := range line {
			hasVertex = true
			if ll[0] < minLon {
				minLon = ll[0]
			}
			if ll[0] > maxLon {
				maxLon = ll[0]
			}
			if ll[1] < minLat {
				minLat = ll[1]
			}
			if ll[1] > maxLat {
				maxLat = ll[1]
			}
		}
	}
	if !hasVertex {
		return nil, errors.New("pmtiles: polylines contain no vertices")
	}

	var tiles []PMTilesTile
	for z := int(minZoom); z <= int(maxZoom); z++ {
		x0, y0 := lonLatToTileXY(minLon, maxLat, z)
		x1, y1 := lonLatToTileXY(maxLon, minLat, z)
		for x := x0; x <= x1; x++ {
			for y := y0; y <= y1; y++ {
				var feats [][]byte
				for idx, line := range polylines {
					pts := make([][2]int32, 0, len(line))
					for _, ll := range line {
						px, py := lonLatToTileExtent(ll[0], ll[1], z, x, y)
						if len(pts) > 0 && pts[len(pts)-1][0] == px && pts[len(pts)-1][1] == py {
							continue
						}
						pts = append(pts, [2]int32{px, py})
					}
					if len(pts) >= 2 {
						if geom := encodeMVTLineString(pts); len(geom) > 0 {
							feats = append(feats, encodeMVTFeature(uint64(idx+1), 2, geom))
						}
					}
				}
				var tileBytes []byte
				if len(feats) > 0 {
					tileBytes = appendProtoBytes(tileBytes, 3, encodeMVTLayer(trimmedLayer, feats))
				} else {
					tileBytes = appendProtoBytes(tileBytes, 3, encodeMVTLayer(trimmedLayer, nil))
				}
				tiles = append(tiles, PMTilesTile{Z: z, X: x, Y: y, Data: tileBytes})
			}
		}
	}
	metadata := map[string]any{
		"name":   trimmedLayer,
		"format": "pbf",
		"type":   "overlay",
		"vector_layers": []map[string]any{
			{"id": trimmedLayer, "minzoom": minZoom, "maxzoom": maxZoom},
		},
	}
	return BuildPMTilesArchive(pmtilesTileTypeMVT, minZoom, maxZoom, minZoom, metadata, tiles)
}
