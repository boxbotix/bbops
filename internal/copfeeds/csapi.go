// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const (
	csapiGeoJSONAccept = "application/geo+json, application/json"
	csapiOMJSONAccept  = "application/om+json, application/json"
)

// CSAPIBundle holds raw JSON responses fetched from an upstream OGC API -
// Connected Systems server (Part 1 23-001 & Part 2 23-002).
type CSAPIBundle struct {
	Systems          []byte
	Deployments      []byte
	SamplingFeatures []byte
	Datastreams      []byte
	Observations     []byte
	SystemEvents     []byte
}

func appendCSAPIPath(rawBase, suffix string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawBase))
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + suffix
	u.RawPath = ""
	return u.String(), nil
}

func pollCSAPI(
	ctx context.Context,
	client *http.Client,
	feed resolvedFeed,
	org, platform string,
) ([]*copvocab.ContactSnapshot, error) {
	systemsURL, err := appendCSAPIPath(feed.raw.URL, "/systems")
	if err != nil {
		return nil, errors.New("copfeeds: invalid csapi base url")
	}
	systems, err := fetchBoundedJSON(ctx, client, systemsURL, feed.raw.Headers, csapiGeoJSONAccept, feed.maxBodyBytes)
	if err != nil {
		return nil, err
	}

	fetchOptional := func(suffix, accept string) ([]byte, error) {
		targetURL, pErr := appendCSAPIPath(feed.raw.URL, suffix)
		if pErr != nil {
			return nil, errors.New("copfeeds: invalid csapi base url")
		}
		body, fErr := fetchBoundedJSON(ctx, client, targetURL, feed.raw.Headers, accept, feed.maxBodyBytes)
		if errors.Is(fErr, ErrHTTPNotFound) {
			return nil, nil
		}
		return body, fErr
	}

	deployments, err := fetchOptional("/deployments", csapiGeoJSONAccept)
	if err != nil {
		return nil, err
	}
	samplingFeatures, err := fetchOptional("/samplingFeatures", csapiGeoJSONAccept)
	if err != nil {
		return nil, err
	}
	datastreams, err := fetchOptional("/datastreams", csapiOMJSONAccept)
	if err != nil {
		return nil, err
	}
	observations, err := fetchOptional("/observations", csapiOMJSONAccept)
	if err != nil {
		return nil, err
	}
	systemEvents, err := fetchOptional("/systemEvents", csapiOMJSONAccept)
	if err != nil {
		return nil, err
	}

	return ParseCSAPIBundle(org, platform, feed.providerSlug, feed.scrubbedURI, feed.defaultTTL, CSAPIBundle{
		Systems:          systems,
		Deployments:      deployments,
		SamplingFeatures: samplingFeatures,
		Datastreams:      datastreams,
		Observations:     observations,
		SystemEvents:     systemEvents,
	})
}

// ParseCSAPIBundle normalizes OGC API - Connected Systems Part 1 (/systems,
// /deployments, /samplingFeatures) and Part 2 (/datastreams, /observations,
// /systemEvents) payloads into local-authority ContactSnapshots.
func ParseCSAPIBundle(
	org, platform, provider, sourceURI string,
	defaultTTL *int,
	bundle CSAPIBundle,
) ([]*copvocab.ContactSnapshot, error) {
	sysItems, err := decodeCSAPICollection(bundle.Systems)
	if err != nil {
		return nil, fmt.Errorf("copfeeds: csapi /systems: %w", err)
	}
	publicOrigin := ScrubURI(sourceURI)

	type contactRecord struct {
		snap *copvocab.ContactSnapshot
	}
	byID := make(map[string]*contactRecord, len(sysItems))
	byUID := make(map[string]*contactRecord, len(sysItems))
	order := make([]string, 0, len(sysItems))

	for _, item := range sysItems {
		sysID, extID, title, props := extractCSAPIIdentity(item)
		if extID == "" {
			continue
		}
		cat := resolveCSAPICategory(props)
		snap, sErr := copvocab.NewContactSnapshot(org, platform, provider, extID, cat)
		if sErr != nil {
			continue
		}
		snap.Title = title
		if publicOrigin != "" && publicOrigin != "<redacted>" {
			snap.SourceURI = publicOrigin + "/systems/" + sysID
		}
		snap.TTLSec = copyIntPtr(defaultTTL)
		snap.Source = "bbops-copfeeds-csapi"

		if geomRaw := rawGeometryField(item); len(geomRaw) > 0 {
			if anchor, viewshed, gErr := extractCRS84Anchor(geomRaw); gErr == nil {
				snap.Latitude = floatPtr(anchor.lat)
				snap.Longitude = floatPtr(anchor.lon)
				snap.Altitude = anchor.alt
				if isAreaOrLineGeometry(viewshed) {
					snap.Viewshed = viewshed
				}
			}
		}
		applyCSAPIProperties(snap, props)

		rec := &contactRecord{snap: snap}
		if _, exists := byUID[extID]; !exists {
			order = append(order, extID)
		}
		byUID[extID] = rec
		if sysID != "" {
			byID[sysID] = rec
		}
	}

	// Enrich from Part 1 /deployments.
	if len(bytes.TrimSpace(bundle.Deployments)) > 0 {
		depItems, dErr := decodeCSAPICollection(bundle.Deployments)
		if dErr != nil {
			return nil, fmt.Errorf("copfeeds: csapi /deployments: %w", dErr)
		}
		for _, dep := range depItems {
			props := extractPropertiesMap(dep)
			targets := extractLinkedSystemRefs(dep, props)
			geomRaw := rawGeometryField(dep)
			var anchor crs84Point
			var viewshed json.RawMessage
			hasGeom := false
			if len(geomRaw) > 0 {
				if a, v, gErr := extractCRS84Anchor(geomRaw); gErr == nil {
					anchor = a
					viewshed = v
					hasGeom = true
				}
			}
			for _, ref := range targets {
				rec := lookupCSAPIRecord(ref, byID, byUID)
				if rec == nil {
					continue
				}
				if hasGeom && rec.snap.Latitude == nil {
					rec.snap.Latitude = floatPtr(anchor.lat)
					rec.snap.Longitude = floatPtr(anchor.lon)
					rec.snap.Altitude = anchor.alt
				}
				if hasGeom && len(rec.snap.Viewshed) == 0 && isAreaOrLineGeometry(viewshed) {
					rec.snap.Viewshed = viewshed
				}
			}
		}
	}

	// Enrich from Part 1 /samplingFeatures (viewing-frustum, viewing-sector, KLV footprints).
	if len(bytes.TrimSpace(bundle.SamplingFeatures)) > 0 {
		sfItems, sfErr := decodeCSAPICollection(bundle.SamplingFeatures)
		if sfErr != nil {
			return nil, fmt.Errorf("copfeeds: csapi /samplingFeatures: %w", sfErr)
		}
		for _, sf := range sfItems {
			sfID, sfExtID, sfTitle, props := extractCSAPIIdentity(sf)
			geomRaw := rawGeometryField(sf)
			if len(geomRaw) == 0 {
				continue
			}
			anchor, viewshed, gErr := extractCRS84Anchor(geomRaw)
			if gErr != nil {
				continue
			}
			attached := false
			for _, ref := range extractLinkedSystemRefs(sf, props) {
				if rec := lookupCSAPIRecord(ref, byID, byUID); rec != nil {
					rec.snap.Viewshed = viewshed
					if rec.snap.Latitude == nil {
						rec.snap.Latitude = floatPtr(anchor.lat)
						rec.snap.Longitude = floatPtr(anchor.lon)
						rec.snap.Altitude = anchor.alt
					}
					attached = true
				}
			}
			if !attached && sfExtID != "" {
				cat := copvocab.CategoryCameraSensor
				if c := resolveCSAPICategory(props); c != copvocab.CategoryCSAPISystem {
					cat = c
				}
				snap, sErr := copvocab.NewContactSnapshot(org, platform, provider, sfExtID, cat)
				if sErr != nil {
					continue
				}
				snap.Title = sfTitle
				if publicOrigin != "" && publicOrigin != "<redacted>" {
					snap.SourceURI = publicOrigin + "/samplingFeatures/" + sfID
				}
				snap.TTLSec = copyIntPtr(defaultTTL)
				snap.Source = "bbops-copfeeds-csapi"
				snap.Latitude = floatPtr(anchor.lat)
				snap.Longitude = floatPtr(anchor.lon)
				snap.Altitude = anchor.alt
				snap.Viewshed = viewshed
				if _, exists := byUID[sfExtID]; !exists {
					order = append(order, sfExtID)
				}
				byUID[sfExtID] = &contactRecord{snap: snap}
			}
		}
	}

	// Map Part 2 /datastreams -> system refs.
	dsToSystem := make(map[string]string)
	if len(bytes.TrimSpace(bundle.Datastreams)) > 0 {
		dsItems, dsErr := decodeCSAPICollection(bundle.Datastreams)
		if dsErr != nil {
			return nil, fmt.Errorf("copfeeds: csapi /datastreams: %w", dsErr)
		}
		for _, ds := range dsItems {
			dsID, _, _, props := extractCSAPIIdentity(ds)
			if dsID == "" {
				continue
			}
			refs := extractLinkedSystemRefs(ds, props)
			if len(refs) > 0 {
				dsToSystem[dsID] = refs[0]
			}
		}
	}

	// Apply Part 2 /observations (single winning position-bearing timed observation per contact).
	if len(bytes.TrimSpace(bundle.Observations)) > 0 {
		obsItems, oErr := decodeCSAPICollection(bundle.Observations)
		if oErr != nil {
			return nil, fmt.Errorf("copfeeds: csapi /observations: %w", oErr)
		}
		type obsWinner struct {
			phenTime  time.Time
			resTime   *time.Time
			pos       crs84Point
			viewshed  json.RawMessage
			resultObj map[string]any
		}
		winners := make(map[*contactRecord]obsWinner)
		for _, obs := range obsItems {
			props := extractPropertiesMap(obs)
			rec := resolveObservationTarget(obs, props, dsToSystem, byID, byUID)
			if rec == nil {
				continue
			}
			phenTime := parseFlexibleTimestamp(firstNonNil(obs["phenomenonTime"], props["phenomenonTime"]))
			if phenTime == nil {
				continue
			}
			resultObj, _ := firstNonNil(obs["result"], props["result"]).(map[string]any)
			if resultObj == nil {
				continue
			}
			pos, viewshed, hasPos := extractCSAPIResultPosition(resultObj)
			if !hasPos {
				continue
			}
			if prev, hasPrev := winners[rec]; hasPrev && phenTime.Before(prev.phenTime) {
				continue
			}
			resTime := parseFlexibleTimestamp(firstNonNil(obs["resultTime"], props["resultTime"]))
			winners[rec] = obsWinner{
				phenTime:  *phenTime,
				resTime:   resTime,
				pos:       pos,
				viewshed:  viewshed,
				resultObj: resultObj,
			}
		}
		for rec, win := range winners {
			t := win.phenTime
			rec.snap.ObservedAt = &t
			rec.snap.ResultTime = win.resTime
			rec.snap.Latitude = floatPtr(win.pos.lat)
			rec.snap.Longitude = floatPtr(win.pos.lon)
			rec.snap.Altitude = win.pos.alt
			if isAreaOrLineGeometry(win.viewshed) {
				rec.snap.Viewshed = win.viewshed
			}
			applyCSAPIResultMetadata(rec.snap, win.resultObj)
		}
	}

	// Apply Part 2 /systemEvents (explicit stale flag only from the latest stale-bearing event).
	if len(bytes.TrimSpace(bundle.SystemEvents)) > 0 {
		evItems, eErr := decodeCSAPICollection(bundle.SystemEvents)
		if eErr != nil {
			return nil, fmt.Errorf("copfeeds: csapi /systemEvents: %w", eErr)
		}
		type staleWinner struct {
			evTime *time.Time
			stale  bool
		}
		staleWinners := make(map[*contactRecord]staleWinner)
		for _, ev := range evItems {
			props := extractPropertiesMap(ev)
			var rec *contactRecord
			for _, ref := range extractLinkedSystemRefs(ev, props) {
				if found := lookupCSAPIRecord(ref, byID, byUID); found != nil {
					rec = found
					break
				}
			}
			if rec == nil {
				continue
			}
			stale, ok := firstNonNil(ev["stale"], props["stale"]).(bool)
			if !ok {
				continue
			}
			evTime := parseFlexibleTimestamp(firstNonNil(ev["time"], props["time"], ev["phenomenonTime"]))
			if prev, hasPrev := staleWinners[rec]; hasPrev {
				if prev.evTime != nil && evTime == nil {
					continue
				}
				if prev.evTime != nil && evTime != nil && evTime.Before(*prev.evTime) {
					continue
				}
			}
			staleWinners[rec] = staleWinner{evTime: evTime, stale: stale}
		}
		for rec, win := range staleWinners {
			rec.snap.Stale = boolPtr(win.stale)
		}
	}

	out := make([]*copvocab.ContactSnapshot, 0, len(order))
	for _, uid := range order {
		rec := byUID[uid]
		if rec == nil || rec.snap == nil {
			continue
		}
		if err := rec.snap.Validate(); err != nil {
			continue
		}
		out = append(out, rec.snap)
	}
	return out, nil
}

func decodeCSAPICollection(raw []byte) ([]map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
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
	for _, key := range []string{"features", "items"} {
		if rawList, ok := doc[key]; ok {
			arr, isArr := rawList.([]any)
			if !isArr {
				return nil, fmt.Errorf("field %q is not an array", key)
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
	// Single Feature or single resource object.
	return []map[string]any{doc}, nil
}

func extractPropertiesMap(obj map[string]any) map[string]any {
	if p, ok := obj["properties"].(map[string]any); ok && p != nil {
		return p
	}
	return obj
}

func extractCSAPIIdentity(obj map[string]any) (id, extID, title string, props map[string]any) {
	props = extractPropertiesMap(obj)
	id = stringFromAny(firstNonNil(obj["id"], props["id"]))
	uid := stringFromAny(firstNonNil(props["uid"], obj["uid"]))
	if uid != "" {
		extID = uid
	} else {
		extID = id
	}
	if id == "" {
		id = extID
	}
	title = stringFromAny(firstNonNil(props["name"], props["title"], obj["name"], obj["title"]))
	if title == "" {
		title = extID
	}
	return id, extID, title, props
}

func rawGeometryField(obj map[string]any) json.RawMessage {
	g := firstNonNil(obj["geometry"], extractPropertiesMap(obj)["geometry"])
	if g == nil {
		return nil
	}
	b, err := json.Marshal(g)
	if err != nil {
		return nil
	}
	return json.RawMessage(b)
}

func isAreaOrLineGeometry(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var g struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		return false
	}
	return g.Type != "" && g.Type != "Point" && g.Type != "MultiPoint"
}

func resolveCSAPICategory(props map[string]any) string {
	for _, key := range []string{"category", "cop_category"} {
		if raw := strings.ToLower(stringFromAny(props[key])); copvocab.IsValidCategory(raw) {
			return raw
		}
	}
	hint := strings.ToLower(stringFromAny(firstNonNil(props["featureType"], props["systemType"], props["assetType"])))
	switch {
	case strings.Contains(hint, "camera"), strings.Contains(hint, "optic"), strings.Contains(hint, "frustum"), strings.Contains(hint, "klv"):
		return copvocab.CategoryCameraSensor
	case strings.Contains(hint, "aircraft"), strings.Contains(hint, "adsb"), strings.Contains(hint, "air"):
		return copvocab.CategoryAirTraffic
	case strings.Contains(hint, "vessel"), strings.Contains(hint, "ais"), strings.Contains(hint, "maritime"):
		return copvocab.CategoryMaritimeAIS
	case strings.Contains(hint, "weather"), strings.Contains(hint, "storm"):
		return copvocab.CategoryWeatherCell
	case strings.Contains(hint, "geofence"), strings.Contains(hint, "zone"):
		return copvocab.CategoryGeofence
	case strings.Contains(hint, "infra"), strings.Contains(hint, "station"), strings.Contains(hint, "tower"):
		return copvocab.CategoryInfrastructure
	default:
		return copvocab.CategoryCSAPISystem
	}
}

func extractLinkedSystemRefs(obj, props map[string]any) []string {
	var refs []string
	addRef := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		// Extract trailing segment if href-style "/systems/<id>".
		if idx := strings.LastIndex(trimmed, "/systems/"); idx >= 0 {
			seg := strings.Trim(trimmed[idx+len("/systems/"):], "/")
			if slash := strings.IndexByte(seg, '/'); slash >= 0 {
				seg = seg[:slash]
			}
			if seg != "" && !slices.Contains(refs, seg) {
				refs = append(refs, seg)
			}
		}
		if !slices.Contains(refs, trimmed) {
			refs = append(refs, trimmed)
		}
	}

	for _, key := range []string{"system@id", "systemId", "system", "parentSystem", "sampledFeature", "sampledFeature@id"} {
		for _, m := range []map[string]any{obj, props} {
			switch v := m[key].(type) {
			case string:
				addRef(v)
			case map[string]any:
				addRef(stringFromAny(firstNonNil(v["id"], v["uid"], v["href"])))
			}
		}
	}
	for _, key := range []string{"system@link", "sampledFeature@link"} {
		for _, m := range []map[string]any{obj, props} {
			if link, ok := m[key].(map[string]any); ok {
				addRef(stringFromAny(firstNonNil(link["id"], link["uid"], link["href"])))
			}
		}
	}
	for _, key := range []string{"deployedSystems", "links"} {
		for _, m := range []map[string]any{obj, props} {
			arr, ok := m[key].([]any)
			if !ok {
				continue
			}
			for _, elem := range arr {
				switch e := elem.(type) {
				case string:
					addRef(e)
				case map[string]any:
					if key == "links" {
						rel := strings.ToLower(stringFromAny(e["rel"]))
						if rel != "" && !strings.Contains(rel, "system") && !strings.Contains(rel, "sampled") {
							continue
						}
					}
					addRef(stringFromAny(firstNonNil(e["id"], e["uid"], e["href"])))
				}
			}
		}
	}
	return refs
}

func lookupCSAPIRecord[T any](ref string, byID, byUID map[string]*T) *T {
	if r, ok := byID[ref]; ok {
		return r
	}
	if r, ok := byUID[ref]; ok {
		return r
	}
	return nil
}

func resolveObservationTarget[T any](
	obs, props map[string]any,
	dsToSystem map[string]string,
	byID, byUID map[string]*T,
) *T {
	dsID := stringFromAny(firstNonNil(obs["datastream@id"], obs["datastreamId"], props["datastream@id"], props["datastreamId"]))
	if dsID != "" {
		if sysRef, ok := dsToSystem[dsID]; ok {
			if rec := lookupCSAPIRecord(sysRef, byID, byUID); rec != nil {
				return rec
			}
		}
	}
	for _, ref := range extractLinkedSystemRefs(obs, props) {
		if rec := lookupCSAPIRecord(ref, byID, byUID); rec != nil {
			return rec
		}
	}
	return nil
}

func applyCSAPIProperties(snap *copvocab.ContactSnapshot, props map[string]any) {
	if ttl, ok := floatFromAny(firstNonNil(props["ttl_sec"], props["ttlSec"])); ok && ttl >= 0 {
		snap.TTLSec = intPtr(int(ttl))
	}
	if stale, ok := props["stale"].(bool); ok {
		snap.Stale = boolPtr(stale)
	}
	if course, ok := floatFromAny(firstNonNil(props["course"], props["course_deg"], props["heading"])); ok {
		if norm, valid := normalizeCourseDeg(course); valid {
			snap.CourseDeg = floatPtr(norm)
		}
	}
	if spd, ok := floatFromAny(firstNonNil(props["speed_mps"], props["speed"])); ok && spd >= 0 {
		snap.SpeedMps = floatPtr(spd)
	}
}

func extractCSAPIResultPosition(res map[string]any) (crs84Point, json.RawMessage, bool) {
	// Support GeoJSON geometry under result.location / result.geometry, or CRS84 array [lon, lat, alt?], or explicit lat/lon.
	if locObj, ok := firstNonNil(res["location"], res["geometry"]).(map[string]any); ok {
		if raw, err := json.Marshal(locObj); err == nil {
			if anchor, viewshed, gErr := extractCRS84Anchor(raw); gErr == nil {
				return anchor, viewshed, true
			}
		}
		return crs84Point{}, nil, false
	}
	if coords, ok := res["location"].([]any); ok {
		if pos, err := decodeCRS84Position(coords); err == nil {
			anchor := crs84Point{lon: pos[0], lat: pos[1]}
			if len(pos) == 3 {
				anchor.alt = floatPtr(pos[2])
			}
			return anchor, nil, true
		}
		return crs84Point{}, nil, false
	}
	if lat, okLat := floatFromAny(firstNonNil(res["lat"], res["latitude"])); okLat {
		if lon, okLon := floatFromAny(firstNonNil(res["lon"], res["longitude"])); okLon && lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 {
			anchor := crs84Point{lon: lon, lat: lat}
			if alt, okAlt := floatFromAny(firstNonNil(res["alt"], res["altitude"])); okAlt {
				anchor.alt = floatPtr(alt)
			}
			return anchor, nil, true
		}
	}
	return crs84Point{}, nil, false
}

func applyCSAPIResultMetadata(snap *copvocab.ContactSnapshot, res map[string]any) {
	if vs, ok := res["viewshed"].(map[string]any); ok {
		if raw, err := json.Marshal(vs); err == nil {
			if _, vErr := copvocab.ValidateViewshedJSON(raw); vErr == nil {
				snap.Viewshed = json.RawMessage(raw)
			}
		}
	}
	applyCSAPIProperties(snap, res)
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func unixTimePtr(unixSec float64) *time.Time {
	if !isFiniteFloat(unixSec) || unixSec <= 0 {
		return nil
	}
	sec := int64(unixSec)
	nsec := int64((unixSec - float64(sec)) * 1e9)
	t := time.Unix(sec, nsec).UTC()
	return &t
}
