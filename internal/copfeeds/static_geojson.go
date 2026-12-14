// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const staticGeoJSONSourceTag = "bbops-copfeeds-geojson"

// ParseStaticGeoJSON normalizes a local static GeoJSON FeatureCollection or
// Feature pack (geofences, infrastructure, camera sensors) into local-authority
// ContactSnapshots, processing every valid feature in the accepted payload.
func ParseStaticGeoJSON(
	org, platform, provider, sourceURI, defaultCategory string,
	defaultTTL *int,
	body []byte,
) ([]*copvocab.ContactSnapshot, error) {
	if !copvocab.IsValidCategory(defaultCategory) {
		defaultCategory = copvocab.CategoryGeofence
	}
	items, err := decodeCSAPICollection(body)
	if err != nil {
		return nil, fmt.Errorf("copfeeds: decode static GeoJSON: %w", err)
	}

	out := make([]*copvocab.ContactSnapshot, 0, len(items))
	for i, item := range items {
		props := extractPropertiesMap(item)
		extID := stringFromAny(firstNonNil(item["id"], props["id"], props["uid"]))
		if extID == "" {
			extID = fmt.Sprintf("feature-%d", i+1)
		}
		geomRaw := rawGeometryField(item)
		if len(geomRaw) == 0 {
			continue
		}
		anchor, viewshed, gErr := extractCRS84Anchor(geomRaw)
		if gErr != nil {
			continue
		}

		cat := defaultCategory
		if rawCat := strings.ToLower(stringFromAny(props["category"])); copvocab.IsValidCategory(rawCat) {
			cat = rawCat
		}

		snap, sErr := copvocab.NewContactSnapshot(org, platform, provider, extID, cat)
		if sErr != nil {
			continue
		}
		title := stringFromAny(firstNonNil(props["title"], props["name"], props["label"]))
		if title == "" {
			title = extID
		}
		snap.Title = title
		snap.SourceURI = sourceURI
		snap.Source = staticGeoJSONSourceTag
		snap.Latitude = floatPtr(anchor.lat)
		snap.Longitude = floatPtr(anchor.lon)
		snap.Altitude = anchor.alt
		if isAreaOrLineGeometry(viewshed) {
			snap.Viewshed = viewshed
		} else if propViewshed := extractPropertyViewshed(props); len(propViewshed) > 0 {
			snap.Viewshed = propViewshed
		}
		if obs := parseFlexibleTimestamp(firstNonNil(props["observed_at"], props["observedAt"], props["phenomenonTime"])); obs != nil {
			snap.ObservedAt = obs
		}
		if res := parseFlexibleTimestamp(firstNonNil(props["result_time"], props["resultTime"])); res != nil {
			snap.ResultTime = res
		}
		if ttl, ok := floatFromAny(firstNonNil(props["ttl_sec"], props["ttlSec"])); ok && ttl >= 0 {
			snap.TTLSec = intPtr(int(ttl))
		} else {
			snap.TTLSec = copyIntPtr(defaultTTL)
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

func extractPropertyViewshed(props map[string]any) json.RawMessage {
	raw, ok := props["viewshed"]
	if !ok || raw == nil {
		return nil
	}
	var encoded []byte
	switch v := raw.(type) {
	case string:
		encoded = []byte(strings.TrimSpace(v))
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		encoded = b
	}
	if len(encoded) == 0 {
		return nil
	}
	obj, err := copvocab.ValidateViewshedJSON(encoded)
	if err != nil {
		return nil
	}
	canonical, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	if !isAreaOrLineGeometry(canonical) {
		return nil
	}
	return json.RawMessage(canonical)
}
