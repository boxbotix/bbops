// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const (
	feetToMeters  = 0.3048
	knotsToMps    = 0.514444
	adsbSourceTag = "bbops-copfeeds-adsb"
)

type dump1090Document struct {
	Now      float64            `json:"now"`
	Aircraft []dump1090Aircraft `json:"aircraft"`
}

type dump1090Aircraft struct {
	Hex     string   `json:"hex"`
	Flight  string   `json:"flight"`
	Lat     *float64 `json:"lat"`
	Lon     *float64 `json:"lon"`
	AltBaro any      `json:"alt_baro"`
	AltGeom *float64 `json:"alt_geom"`
	GS      *float64 `json:"gs"`
	Track   *float64 `json:"track"`
	SeenPos *float64 `json:"seen_pos"`
	Seen    *float64 `json:"seen"`
}

// ParseADSBDump1090 normalizes a local dump1090/readsb `aircraft.json` payload
// into local-authority `air-traffic` ContactSnapshots.
func ParseADSBDump1090(
	org, platform, provider, sourceURI string,
	defaultTTL *int,
	body []byte,
) ([]*copvocab.ContactSnapshot, error) {
	var doc dump1090Document
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("copfeeds: decode dump1090 JSON: %w", err)
	}
	resTime := unixTimePtr(doc.Now)
	publicOrigin := ScrubURI(sourceURI)
	if publicOrigin == "<redacted>" {
		publicOrigin = ""
	}

	out := make([]*copvocab.ContactSnapshot, 0, len(doc.Aircraft))
	for _, ac := range doc.Aircraft {
		hexID := strings.ToLower(strings.TrimSpace(ac.Hex))
		if hexID == "" || ac.Lat == nil || ac.Lon == nil {
			continue
		}
		if !isFiniteFloat(*ac.Lat) || !isFiniteFloat(*ac.Lon) || *ac.Lat < -90 || *ac.Lat > 90 || *ac.Lon < -180 || *ac.Lon > 180 {
			continue
		}
		snap, err := copvocab.NewContactSnapshot(org, platform, provider, hexID, copvocab.CategoryAirTraffic)
		if err != nil {
			continue
		}
		if callsign := strings.TrimSpace(ac.Flight); callsign != "" {
			snap.Title = callsign
		} else {
			snap.Title = strings.ToUpper(hexID)
		}
		snap.SourceURI = publicOrigin
		snap.TTLSec = copyIntPtr(defaultTTL)
		snap.Source = adsbSourceTag
		snap.Latitude = floatPtr(*ac.Lat)
		snap.Longitude = floatPtr(*ac.Lon)

		if ac.AltGeom != nil && isFiniteFloat(*ac.AltGeom) {
			snap.Altitude = floatPtr(*ac.AltGeom * feetToMeters)
		} else if altM, hasAlt := parseDump1090AltBaro(ac.AltBaro); hasAlt {
			snap.Altitude = floatPtr(altM)
		}

		if ac.GS != nil && isFiniteFloat(*ac.GS) && *ac.GS >= 0 {
			snap.SpeedMps = floatPtr(*ac.GS * knotsToMps)
		}
		if ac.Track != nil {
			if norm, ok := normalizeCourseDeg(*ac.Track); ok {
				snap.CourseDeg = floatPtr(norm)
			}
		}

		if doc.Now > 0 && isFiniteFloat(doc.Now) {
			ageSec := 0.0
			if ac.SeenPos != nil && isFiniteFloat(*ac.SeenPos) && *ac.SeenPos >= 0 {
				ageSec = *ac.SeenPos
			} else if ac.Seen != nil && isFiniteFloat(*ac.Seen) && *ac.Seen >= 0 {
				ageSec = *ac.Seen
			}
			if obs := unixTimePtr(doc.Now - ageSec); obs != nil {
				snap.ObservedAt = obs
			}
			snap.ResultTime = resTime
		}

		if err := snap.Validate(); err != nil {
			continue
		}
		out = append(out, snap)
	}
	return out, nil
}

func parseDump1090AltBaro(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		if isFiniteFloat(v) {
			return v * feetToMeters, true
		}
	case string:
		// "ground" indicates the aircraft is on the surface, not at 0 m MSL.
		// Omit unknown altitude per honest-presence semantics.
		return 0, false
	}
	return 0, false
}

type openSkyDocument struct {
	Time   float64 `json:"time"`
	States [][]any `json:"states"`
}

// ParseADSBOpenSky normalizes an OpenSky Network `/api/states/all` JSON payload
// into local-authority `air-traffic` ContactSnapshots.
func ParseADSBOpenSky(
	org, platform, provider, sourceURI string,
	defaultTTL *int,
	body []byte,
) ([]*copvocab.ContactSnapshot, error) {
	var doc openSkyDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("copfeeds: decode OpenSky JSON: %w", err)
	}
	resTime := unixTimePtr(doc.Time)
	publicOrigin := ScrubURI(sourceURI)
	if publicOrigin == "<redacted>" {
		publicOrigin = ""
	}

	out := make([]*copvocab.ContactSnapshot, 0, len(doc.States))
	for _, row := range doc.States {
		if len(row) < 11 {
			continue
		}
		icao := strings.ToLower(stringFromAny(row[0]))
		lon, okLon := floatFromAny(row[5])
		lat, okLat := floatFromAny(row[6])
		if icao == "" || !okLon || !okLat || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
			continue
		}
		snap, err := copvocab.NewContactSnapshot(org, platform, provider, icao, copvocab.CategoryAirTraffic)
		if err != nil {
			continue
		}
		if cs := stringFromAny(row[1]); cs != "" {
			snap.Title = cs
		} else {
			snap.Title = strings.ToUpper(icao)
		}
		snap.SourceURI = publicOrigin
		snap.TTLSec = copyIntPtr(defaultTTL)
		snap.Source = adsbSourceTag
		snap.Latitude = floatPtr(lat)
		snap.Longitude = floatPtr(lon)

		if len(row) > 13 {
			if geoAlt, ok := floatFromAny(row[13]); ok {
				snap.Altitude = floatPtr(geoAlt)
			}
		}
		if snap.Altitude == nil {
			if baroAlt, ok := floatFromAny(row[7]); ok {
				snap.Altitude = floatPtr(baroAlt)
			}
		}
		if vel, ok := floatFromAny(row[9]); ok && vel >= 0 {
			snap.SpeedMps = floatPtr(vel)
		}
		if track, ok := floatFromAny(row[10]); ok {
			if norm, valid := normalizeCourseDeg(track); valid {
				snap.CourseDeg = floatPtr(norm)
			}
		}
		if tp, ok := floatFromAny(row[3]); ok && tp > 0 {
			snap.ObservedAt = unixTimePtr(tp)
		} else if lc, ok := floatFromAny(row[4]); ok && lc > 0 {
			snap.ObservedAt = unixTimePtr(lc)
		}
		snap.ResultTime = resTime

		if err := snap.Validate(); err != nil {
			continue
		}
		out = append(out, snap)
	}
	return out, nil
}
