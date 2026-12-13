// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

type crs84Point struct {
	lat float64
	lon float64
	alt *float64
}

// extractCRS84Anchor validates a GeoJSON geometry in OGC CRS84 ([lon, lat] or
// [lon, lat, altEllipsoid]) axis order and returns its WGS-84 anchor point
// (exact coordinates for Point; validated vertex mean for LineString/Polygon/Multi*)
// plus the optional normalized viewshed geometry bytes for non-Point or explicit shapes.
func extractCRS84Anchor(geomRaw json.RawMessage) (crs84Point, json.RawMessage, error) {
	trimmed := bytes.TrimSpace(geomRaw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return crs84Point{}, nil, errors.New("empty geometry")
	}
	obj, err := copvocab.ValidateViewshedJSON(trimmed)
	if err != nil {
		return crs84Point{}, nil, err
	}
	geomType, _ := obj["type"].(string)
	coords := obj["coordinates"]

	var positions [][]float64
	if err := collectGeoJSONPositions(geomType, coords, &positions); err != nil {
		return crs84Point{}, nil, err
	}
	if len(positions) == 0 {
		return crs84Point{}, nil, errors.New("geometry has zero positions")
	}

	var sumLat, sumLon, sumAlt float64
	allHaveAlt := true
	for _, pos := range positions {
		lon := pos[0]
		lat := pos[1]
		sumLon += lon
		sumLat += lat
		if len(pos) == 3 {
			sumAlt += pos[2]
		} else {
			allHaveAlt = false
		}
	}
	n := float64(len(positions))
	anchor := crs84Point{
		lat: sumLat / n,
		lon: sumLon / n,
	}
	if allHaveAlt {
		alt := sumAlt / n
		anchor.alt = &alt
	}

	canonical, err := json.Marshal(obj)
	if err != nil {
		return crs84Point{}, nil, err
	}
	return anchor, json.RawMessage(canonical), nil
}

func collectGeoJSONPositions(geomType string, coords any, out *[][]float64) error {
	switch geomType {
	case "Point":
		pos, err := decodeCRS84Position(coords)
		if err != nil {
			return err
		}
		*out = append(*out, pos)
		return nil
	case "LineString", "MultiPoint":
		return collectPositionList(coords, out)
	case "Polygon", "MultiLineString":
		rings, ok := coords.([]any)
		if !ok {
			return errors.New("invalid ring list")
		}
		for i, ring := range rings {
			// For Polygon, compute centroid from outer ring only (dropping closing duplicate vertex).
			if geomType == "Polygon" && i > 0 {
				continue
			}
			var ringPts [][]float64
			if err := collectPositionList(ring, &ringPts); err != nil {
				return err
			}
			if geomType == "Polygon" && len(ringPts) >= 4 && positionsEqual(ringPts[0], ringPts[len(ringPts)-1]) {
				ringPts = ringPts[:len(ringPts)-1]
			}
			*out = append(*out, ringPts...)
		}
		return nil
	case "MultiPolygon":
		polys, ok := coords.([]any)
		if !ok {
			return errors.New("invalid multipolygon")
		}
		for _, poly := range polys {
			if err := collectGeoJSONPositions("Polygon", poly, out); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported geometry type %q", geomType)
	}
}

func collectPositionList(raw any, out *[][]float64) error {
	list, ok := raw.([]any)
	if !ok {
		return errors.New("invalid position list")
	}
	for _, elem := range list {
		pos, err := decodeCRS84Position(elem)
		if err != nil {
			return err
		}
		*out = append(*out, pos)
	}
	return nil
}

func decodeCRS84Position(raw any) ([]float64, error) {
	arr, ok := raw.([]any)
	if !ok || (len(arr) != 2 && len(arr) != 3) {
		return nil, errors.New("invalid CRS84 position")
	}
	lon, ok0 := arr[0].(float64)
	lat, ok1 := arr[1].(float64)
	if !ok0 || !ok1 || !isFiniteFloat(lon) || !isFiniteFloat(lat) || lon < -180 || lon > 180 || lat < -90 || lat > 90 {
		return nil, errors.New("invalid CRS84 lon/lat")
	}
	if len(arr) == 3 {
		alt, ok2 := arr[2].(float64)
		if !ok2 || !isFiniteFloat(alt) {
			return nil, errors.New("invalid CRS84 altitude")
		}
		return []float64{lon, lat, alt}, nil
	}
	return []float64{lon, lat}, nil
}

func positionsEqual(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func isFiniteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func normalizeCourseDeg(raw float64) (float64, bool) {
	if !isFiniteFloat(raw) {
		return 0, false
	}
	wrapped := math.Mod(raw, 360)
	if wrapped < 0 {
		wrapped += 360
	}
	if wrapped == 360 {
		wrapped = 0
	}
	return wrapped, true
}

func parseFlexibleTimestamp(raw any) *time.Time {
	switch v := raw.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return nil
		}
		if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil && !t.IsZero() {
			utc := t.UTC()
			return &utc
		}
		if t, err := time.Parse(time.RFC3339, trimmed); err == nil && !t.IsZero() {
			utc := t.UTC()
			return &utc
		}
	case float64:
		if isFiniteFloat(v) && v > 0 {
			sec, frac := math.Modf(v)
			utc := time.Unix(int64(sec), int64(frac*1e9)).UTC()
			return &utc
		}
	case []any:
		// OGC CS API interval ["start", "end"] -> take the latest valid endpoint.
		for i := len(v) - 1; i >= 0; i-- {
			if t := parseFlexibleTimestamp(v[i]); t != nil {
				return t
			}
		}
	}
	return nil
}

func copyIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func floatPtr(v float64) *float64 { return &v }
func intPtr(v int) *int           { return &v }
func boolPtr(v bool) *bool        { return &v }

func stringFromAny(v any) string {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	case float64:
		if isFiniteFloat(s) && math.Trunc(s) == s {
			return fmt.Sprintf("%.0f", s)
		}
	}
	return ""
}

func floatFromAny(v any) (float64, bool) {
	f, ok := v.(float64)
	if !ok || !isFiniteFloat(f) {
		return 0, false
	}
	return f, true
}
