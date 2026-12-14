// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const (
	aisSourceTag           = "bbops-copfeeds-ais"
	aisCOGUnavailableDeg   = 360.0
	aisSOGUnavailableKnots = 102.3
)

func parseAISCourseDeg(props map[string]any) (float64, bool) {
	for _, key := range []string{"cog", "course", "course_deg"} {
		if v, ok := floatFromAny(props[key]); ok {
			if v >= 0 && v < aisCOGUnavailableDeg {
				return v, true
			}
		}
	}
	if hdg, ok := floatFromAny(props["heading"]); ok {
		// ITU-R M.1371 true heading is [0, 359]; 511 (and >= 360) is "not available".
		if hdg >= 0 && hdg < aisCOGUnavailableDeg {
			return hdg, true
		}
	}
	return 0, false
}

// ParseAISJSON normalizes a clean-room AIS JSON vessel feed (JSON array,
// `{"vessels":[...]}`, or GeoJSON `FeatureCollection` in CRS84) into
// local-authority `maritime-ais` ContactSnapshots.
func ParseAISJSON(
	org, platform, provider, sourceURI string,
	defaultTTL *int,
	body []byte,
) ([]*copvocab.ContactSnapshot, error) {
	items, err := decodeAISItems(body)
	if err != nil {
		return nil, fmt.Errorf("copfeeds: decode AIS JSON: %w", err)
	}
	publicOrigin := ScrubURI(sourceURI)
	if publicOrigin == "<redacted>" {
		publicOrigin = ""
	}
	out := make([]*copvocab.ContactSnapshot, 0, len(items))
	for _, item := range items {
		props := extractPropertiesMap(item)
		mmsi := stringFromAny(firstNonNil(props["mmsi"], item["mmsi"], item["id"]))
		if mmsi == "" {
			continue
		}
		var lat, lon float64
		var alt *float64
		hasPos := false

		if geomRaw := rawGeometryField(item); len(geomRaw) > 0 {
			if anchor, _, gErr := extractCRS84Anchor(geomRaw); gErr == nil {
				lat = anchor.lat
				lon = anchor.lon
				alt = anchor.alt
				hasPos = true
			}
		}
		if !hasPos {
			if la, okLat := floatFromAny(firstNonNil(props["lat"], props["latitude"], item["lat"])); okLat {
				if lo, okLon := floatFromAny(firstNonNil(props["lon"], props["longitude"], item["lon"])); okLon && la >= -90 && la <= 90 && lo >= -180 && lo <= 180 {
					lat = la
					lon = lo
					hasPos = true
					if a, okAlt := floatFromAny(firstNonNil(props["alt"], props["altitude"])); okAlt {
						alt = floatPtr(a)
					}
				}
			}
		}
		if !hasPos {
			continue
		}

		snap, sErr := copvocab.NewContactSnapshot(org, platform, provider, mmsi, copvocab.CategoryMaritimeAIS)
		if sErr != nil {
			continue
		}
		name := stringFromAny(firstNonNil(props["name"], props["vessel_name"], props["shipname"], item["name"]))
		if name != "" {
			snap.Title = name
		} else {
			snap.Title = "MMSI " + mmsi
		}
		snap.SourceURI = publicOrigin
		snap.TTLSec = copyIntPtr(defaultTTL)
		snap.Source = aisSourceTag
		snap.Latitude = floatPtr(lat)
		snap.Longitude = floatPtr(lon)
		snap.Altitude = alt

		// ITU-R M.1371 unavailable sentinels: COG >= 360.0 (360.0 = not available),
		// True Heading == 511 (outside [0, 360)), and SOG >= 102.3 kn (102.3 = not available).
		if cog, ok := parseAISCourseDeg(props); ok {
			snap.CourseDeg = floatPtr(cog)
		}
		if spdMps, ok := floatFromAny(firstNonNil(props["speed_mps"], props["speedMps"])); ok && spdMps >= 0 {
			snap.SpeedMps = floatPtr(spdMps)
		} else if sog, ok := floatFromAny(firstNonNil(props["sog"], props["speed_kn"])); ok && sog >= 0 && sog < aisSOGUnavailableKnots {
			snap.SpeedMps = floatPtr(sog * knotsToMps)
		}

		if obs := parseFlexibleTimestamp(firstNonNil(props["observed_at"], props["observedAt"], props["timestamp"], item["timestamp"])); obs != nil {
			snap.ObservedAt = obs
		}
		if res := parseFlexibleTimestamp(firstNonNil(props["result_time"], props["resultTime"], item["result_time"])); res != nil {
			snap.ResultTime = res
		}
		if ttl, ok := floatFromAny(firstNonNil(props["ttl_sec"], props["ttlSec"])); ok && ttl >= 0 {
			snap.TTLSec = intPtr(int(ttl))
		}
		if stale, ok := props["stale"].(bool); ok {
			snap.Stale = boolPtr(stale)
		}

		if err := snap.Validate(); err != nil {
			continue
		}
		out = append(out, snap)
	}
	return out, nil
}

func decodeAISItems(body []byte) ([]map[string]any, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty AIS payload")
	}
	if trimmed[0] == '[' {
		var list []map[string]any
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, err
	}
	for _, key := range []string{"vessels", "features", "items"} {
		if rawList, ok := doc[key]; ok {
			arr, isArr := rawList.([]any)
			if !isArr {
				return nil, fmt.Errorf("AIS field %q is not an array", key)
			}
			out := make([]map[string]any, 0, len(arr))
			for _, elem := range arr {
				if m, ok := elem.(map[string]any); ok {
					out = append(out, m)
				}
			}
			return out, nil
		}
	}
	if strings.TrimSpace(stringFromAny(firstNonNil(doc["mmsi"], doc["id"]))) != "" {
		return []map[string]any{doc}, nil
	}
	return nil, fmt.Errorf("unrecognized AIS JSON structure")
}
