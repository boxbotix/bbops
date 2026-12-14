// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"fmt"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const weatherSourceTag = "bbops-copfeeds-weather"

// ParseWeatherGeoJSON normalizes a clean-room GeoJSON weather advisory / storm
// cell feed (such as NWS GeoJSON alerts or local weather cell GeoJSON) into
// local-authority `weather-cell` ContactSnapshots.
func ParseWeatherGeoJSON(
	org, platform, provider, sourceURI string,
	defaultTTL *int,
	body []byte,
) ([]*copvocab.ContactSnapshot, error) {
	items, err := decodeCSAPICollection(body)
	if err != nil {
		return nil, fmt.Errorf("copfeeds: decode weather GeoJSON: %w", err)
	}
	publicOrigin := ScrubURI(sourceURI)
	if publicOrigin == "<redacted>" {
		publicOrigin = ""
	}
	out := make([]*copvocab.ContactSnapshot, 0, len(items))
	for i, item := range items {
		props := extractPropertiesMap(item)
		extID := stringFromAny(firstNonNil(item["id"], props["id"], props["event_id"]))
		if extID == "" {
			extID = fmt.Sprintf("cell-%d", i+1)
		}
		geomRaw := rawGeometryField(item)
		if len(geomRaw) == 0 {
			continue
		}
		anchor, viewshed, gErr := extractCRS84Anchor(geomRaw)
		if gErr != nil {
			continue
		}
		snap, sErr := copvocab.NewContactSnapshot(org, platform, provider, extID, copvocab.CategoryWeatherCell)
		if sErr != nil {
			continue
		}
		title := stringFromAny(firstNonNil(props["headline"], props["event"], props["title"], props["name"]))
		if title == "" {
			title = extID
		}
		snap.Title = title
		snap.SourceURI = publicOrigin
		snap.Source = weatherSourceTag
		snap.Latitude = floatPtr(anchor.lat)
		snap.Longitude = floatPtr(anchor.lon)
		snap.Altitude = anchor.alt
		if isAreaOrLineGeometry(viewshed) {
			snap.Viewshed = viewshed
		}

		obs := parseFlexibleTimestamp(firstNonNil(props["observed_at"], props["onset"], props["effective"]))
		res := parseFlexibleTimestamp(firstNonNil(props["result_time"], props["sent"]))
		exp := parseFlexibleTimestamp(props["expires"])
		if obs != nil {
			snap.ObservedAt = obs
		}
		if res != nil {
			snap.ResultTime = res
		}
		if ttl, ok := floatFromAny(firstNonNil(props["ttl_sec"], props["ttlSec"])); ok && ttl >= 0 {
			snap.TTLSec = intPtr(int(ttl))
		} else if obs != nil && exp != nil && exp.After(*obs) {
			snap.TTLSec = intPtr(int(exp.Sub(*obs).Seconds()))
		} else {
			snap.TTLSec = copyIntPtr(defaultTTL)
		}
		if stale, ok := props["stale"].(bool); ok {
			snap.Stale = boolPtr(stale)
		}
		// Map only explicit storm-cell travel course; never map meteorological
		// wind_direction ("blowing from") directly into travel cop.kinematics.course.
		if dir, ok := floatFromAny(props["course"]); ok {
			if norm, valid := normalizeCourseDeg(dir); valid {
				snap.CourseDeg = floatPtr(norm)
			}
		}
		if spd, ok := floatFromAny(firstNonNil(props["speed_mps"], props["wind_speed_mps"])); ok && spd >= 0 {
			snap.SpeedMps = floatPtr(spd)
		}

		if err := snap.Validate(); err != nil {
			continue
		}
		out = append(out, snap)
	}
	return out, nil
}
