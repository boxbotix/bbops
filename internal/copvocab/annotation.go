// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copvocab

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/vocabulary"
)

const (
	// AnnotationPayloadCategory is the message.Type category for tactical whiteboard annotations.
	AnnotationPayloadCategory = "annotation"
	// AnnotationUpsertSubject is the JetStream subject under ENTITY (`entity.>`) used for annotations.
	AnnotationUpsertSubject = "entity.cop.annotation.upsert"
	// AnnotationTripleSource identifies bbops's tactical geo-whiteboard pipeline as triple source.
	AnnotationTripleSource = "bbops-cop-whiteboard"

	// MaxAnnotationGeometryBytes caps a single annotation's GeoJSON geometry at 64 KiB.
	MaxAnnotationGeometryBytes = 64 * 1024
	// MaxAnnotationVertices caps total coordinate positions across a single annotation geometry.
	MaxAnnotationVertices = 256
	// MaxAnnotationTitleBytes caps annotation title length.
	MaxAnnotationTitleBytes = 160
	// MaxAnnotationRoleBytes caps optional tactical role length.
	MaxAnnotationRoleBytes = 64
	// MaxAnnotationNotesBytes caps optional plain-text notes length.
	MaxAnnotationNotesBytes = 1024

	meanEarthRadiusM = 6371008.8
)

// AnnotationPayloadType is the canonical `cop.annotation.v1` message schema
// registered in SemEngine's PayloadRegistry.
var AnnotationPayloadType = message.Type{
	Domain:   PayloadDomain,
	Category: AnnotationPayloadCategory,
	Version:  PayloadVersion,
}

// AnnotationGeometryMetrics summarizes validated CRS84 annotation geometry bounds
// and geodesic metrics derived from first-principles spherical WGS-84 math.
type AnnotationGeometryMetrics struct {
	Object      map[string]any
	AnchorLat   float64
	AnchorLon   float64
	VertexCount int
	HasRangeM   bool
	RangeM      float64
	HasBearing  bool
	BearingDeg  float64
}

// AnnotationSnapshot is the Graphable SKG entity payload for a persistent
// tactical geo-whiteboard annotation (`polygon`, `polyline`, `pin`, or `measure`).
type AnnotationSnapshot struct {
	Org          string          `json:"org"`
	Platform     string          `json:"platform"`
	AnnotationID string          `json:"annotation_id"`
	Kind         string          `json:"kind"`
	Title        string          `json:"title"`
	Role         string          `json:"role,omitempty"`
	Author       string          `json:"author"`
	Notes        string          `json:"notes,omitempty"`
	Geometry     json.RawMessage `json:"geometry"`
	CreatedAt    *time.Time      `json:"created_at,omitempty"`
	UpdatedAt    *time.Time      `json:"updated_at,omitempty"`
	Source       string          `json:"source,omitempty"`
}

var (
	_ message.Payload          = (*AnnotationSnapshot)(nil)
	_ message.IndexingProfiler = (*AnnotationSnapshot)(nil)
	_ graph.Graphable          = (*AnnotationSnapshot)(nil)
)

// Schema implements message.Payload.
func (a *AnnotationSnapshot) Schema() message.Type {
	return AnnotationPayloadType
}

// IndexingProfile implements message.IndexingProfiler.
func (a *AnnotationSnapshot) IndexingProfile() string {
	return vocabulary.IndexingProfileSignal
}

// Validate checks local-authority identity, closed annotation kind/author enums,
// bounded text fields, non-zero timestamps when supplied, and bounded CRS84
// GeoJSON geometry matching kind (<= 256 vertices, <= 64 KiB).
func (a *AnnotationSnapshot) Validate() error {
	_, err := a.validateAndMeasure()
	return err
}

func (a *AnnotationSnapshot) validateAndMeasure() (AnnotationGeometryMetrics, error) {
	if a == nil {
		return AnnotationGeometryMetrics{}, errors.New("copvocab: nil annotation snapshot")
	}
	if _, err := AnnotationEntityID(a.Org, a.Platform, a.AnnotationID); err != nil {
		return AnnotationGeometryMetrics{}, err
	}
	if !IsValidAnnotationKind(a.Kind) {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: invalid annotation kind %q", a.Kind)
	}
	title := strings.TrimSpace(a.Title)
	if title == "" {
		return AnnotationGeometryMetrics{}, errors.New("copvocab: annotation title is required")
	}
	if len(title) > MaxAnnotationTitleBytes {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: annotation title exceeds %d bytes", MaxAnnotationTitleBytes)
	}
	if len(strings.TrimSpace(a.Role)) > MaxAnnotationRoleBytes {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: annotation role exceeds %d bytes", MaxAnnotationRoleBytes)
	}
	if !IsValidAnnotationAuthor(a.Author) {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: invalid annotation author %q", a.Author)
	}
	if len(a.Notes) > MaxAnnotationNotesBytes {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: annotation notes exceed %d bytes", MaxAnnotationNotesBytes)
	}
	if a.CreatedAt != nil && a.CreatedAt.IsZero() {
		return AnnotationGeometryMetrics{}, errors.New("copvocab: created_at is zero time; omit when unknown")
	}
	if a.UpdatedAt != nil && a.UpdatedAt.IsZero() {
		return AnnotationGeometryMetrics{}, errors.New("copvocab: updated_at is zero time; omit when unknown")
	}
	return ValidateAnnotationGeometry(a.Kind, a.Geometry)
}

// MarshalJSON implements json.Marshaler for message.Payload.
func (a *AnnotationSnapshot) MarshalJSON() ([]byte, error) {
	type alias AnnotationSnapshot
	return json.Marshal((*alias)(a))
}

// UnmarshalJSON implements json.Unmarshaler for message.Payload.
func (a *AnnotationSnapshot) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("copvocab: null annotation snapshot")
	}
	type alias AnnotationSnapshot
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*a = AnnotationSnapshot(decoded)
	return nil
}

// EntityID implements graph.Graphable.
func (a *AnnotationSnapshot) EntityID() string {
	if a == nil {
		return ""
	}
	id, err := AnnotationEntityID(a.Org, a.Platform, a.AnnotationID)
	if err != nil {
		return ""
	}
	return id
}

// Triples implements graph.Graphable, emitting deterministic cop.annotation.*,
// geo.location.{latitude,longitude}, and dcterms.title triples.
func (a *AnnotationSnapshot) Triples() []message.Triple {
	metrics, err := a.validateAndMeasure()
	if err != nil {
		return nil
	}
	entityID := a.EntityID()
	if entityID == "" {
		return nil
	}

	tripleSource := strings.TrimSpace(a.Source)
	if tripleSource == "" {
		tripleSource = AnnotationTripleSource
	}

	ts := time.Unix(0, 0).UTC()
	switch {
	case a.UpdatedAt != nil && !a.UpdatedAt.IsZero():
		ts = a.UpdatedAt.UTC()
	case a.CreatedAt != nil && !a.CreatedAt.IsZero():
		ts = a.CreatedAt.UTC()
	}

	makeTriple := func(predicate string, obj any) message.Triple {
		return message.Triple{
			Subject:    entityID,
			Predicate:  predicate,
			Object:     obj,
			Source:     tripleSource,
			Timestamp:  ts,
			Confidence: 1.0,
		}
	}

	triples := make([]message.Triple, 0, 12)
	triples = append(triples,
		makeTriple(PredicateAnnotationKind, a.Kind),
		makeTriple(PredicateAnnotationGeometry, metrics.Object),
		makeTriple(PredicateAnnotationAuthor, a.Author),
		// Always emit role and notes (empty string clears any prior value on upsert).
		makeTriple(PredicateAnnotationRole, strings.TrimSpace(a.Role)),
		makeTriple(PredicateAnnotationNotes, strings.TrimSpace(a.Notes)),
	)
	if a.CreatedAt != nil {
		triples = append(triples, makeTriple(PredicateAnnotationCreatedAt, a.CreatedAt.UTC().Format(time.RFC3339Nano)))
	}
	if a.UpdatedAt != nil {
		triples = append(triples, makeTriple(PredicateAnnotationUpdatedAt, a.UpdatedAt.UTC().Format(time.RFC3339Nano)))
	}
	if metrics.HasRangeM {
		triples = append(triples, makeTriple(PredicateAnnotationRangeM, metrics.RangeM))
	}
	if metrics.HasBearing {
		triples = append(triples, makeTriple(PredicateAnnotationBearingDeg, metrics.BearingDeg))
	}
	triples = append(triples,
		makeTriple(vocabulary.GeoLocationLatitude, metrics.AnchorLat),
		makeTriple(vocabulary.GeoLocationLongitude, metrics.AnchorLon),
		makeTriple(vocabulary.DCTermsTitle, strings.TrimSpace(a.Title)),
	)
	return triples
}

type geoPosition struct {
	lon float64
	lat float64
}

// ValidateAnnotationGeometry validates a GeoJSON CRS84 geometry for the given
// annotation kind, enforcing <= 64 KiB byte size, <= 256 vertices, closed
// polygon rings, finite WGS-84 coordinates, and computes anchor and geodesic
// range/bearing metrics.
func ValidateAnnotationGeometry(kind string, raw []byte) (AnnotationGeometryMetrics, error) {
	if !IsValidAnnotationKind(kind) {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: invalid annotation kind %q", kind)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return AnnotationGeometryMetrics{}, errors.New("copvocab: empty annotation geometry")
	}
	if len(trimmed) > MaxAnnotationGeometryBytes {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: annotation geometry exceeds %d bytes", MaxAnnotationGeometryBytes)
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: invalid annotation geometry JSON: %w", err)
	}
	if obj == nil {
		return AnnotationGeometryMetrics{}, errors.New("copvocab: null annotation geometry")
	}
	geomType, ok := obj["type"].(string)
	if !ok {
		return AnnotationGeometryMetrics{}, errors.New("copvocab: annotation geometry missing string type")
	}
	coords, hasCoords := obj["coordinates"]
	if !hasCoords {
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: annotation geometry %q missing coordinates", geomType)
	}
	canonicalObj := map[string]any{
		"type":        geomType,
		"coordinates": coords,
	}

	switch kind {
	case AnnotationKindPin:
		if geomType != "Point" {
			return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: pin annotation requires Point geometry, got %q", geomType)
		}
		pt, err := parseAnnotationPosition(coords)
		if err != nil {
			return AnnotationGeometryMetrics{}, err
		}
		return AnnotationGeometryMetrics{
			Object:      canonicalObj,
			AnchorLat:   pt.lat,
			AnchorLon:   pt.lon,
			VertexCount: 1,
		}, nil

	case AnnotationKindPolyline:
		if geomType != "LineString" {
			return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: polyline annotation requires LineString geometry, got %q", geomType)
		}
		pts, err := parseAnnotationPositionList(coords, 2, MaxAnnotationVertices)
		if err != nil {
			return AnnotationGeometryMetrics{}, err
		}
		anchorLat, anchorLon := averagePositions(pts)
		return AnnotationGeometryMetrics{
			Object:      canonicalObj,
			AnchorLat:   anchorLat,
			AnchorLon:   anchorLon,
			VertexCount: len(pts),
			HasRangeM:   true,
			RangeM:      polylineLengthMeters(pts),
		}, nil

	case AnnotationKindMeasure:
		if geomType != "LineString" {
			return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: measure annotation requires LineString geometry, got %q", geomType)
		}
		pts, err := parseAnnotationPositionList(coords, 2, 2)
		if err != nil {
			return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: measure annotation requires exactly 2 positions: %w", err)
		}
		anchorLat, anchorLon := averagePositions(pts)
		return AnnotationGeometryMetrics{
			Object:      canonicalObj,
			AnchorLat:   anchorLat,
			AnchorLon:   anchorLon,
			VertexCount: 2,
			HasRangeM:   true,
			RangeM:      HaversineMeters(pts[0].lat, pts[0].lon, pts[1].lat, pts[1].lon),
			HasBearing:  true,
			BearingDeg:  InitialBearingDeg(pts[0].lat, pts[0].lon, pts[1].lat, pts[1].lon),
		}, nil

	case AnnotationKindPolygon:
		if geomType != "Polygon" {
			return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: polygon annotation requires Polygon geometry, got %q", geomType)
		}
		rings, ok := coords.([]any)
		if !ok || len(rings) == 0 {
			return AnnotationGeometryMetrics{}, errors.New("copvocab: polygon geometry requires at least one linear ring")
		}
		totalVertices := 0
		var outer []geoPosition
		for i, rawRing := range rings {
			ring, err := parseAnnotationPositionList(rawRing, 4, MaxAnnotationVertices-totalVertices)
			if err != nil {
				return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: polygon ring[%d]: %w", i, err)
			}
			first, last := ring[0], ring[len(ring)-1]
			if first.lon != last.lon || first.lat != last.lat {
				return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: polygon ring[%d] must be closed (first position must equal last)", i)
			}
			totalVertices += len(ring)
			if i == 0 {
				outer = ring[:len(ring)-1]
			}
		}
		anchorLat, anchorLon := averagePositions(outer)
		return AnnotationGeometryMetrics{
			Object:      canonicalObj,
			AnchorLat:   anchorLat,
			AnchorLon:   anchorLon,
			VertexCount: totalVertices,
		}, nil

	default:
		return AnnotationGeometryMetrics{}, fmt.Errorf("copvocab: unsupported annotation kind %q", kind)
	}
}

func parseAnnotationPosition(raw any) (geoPosition, error) {
	if err := validateGeoJSONPosition(raw); err != nil {
		return geoPosition{}, err
	}
	pos := raw.([]any)
	return geoPosition{
		lon: pos[0].(float64),
		lat: pos[1].(float64),
	}, nil
}

func parseAnnotationPositionList(raw any, minLen, maxLen int) ([]geoPosition, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("copvocab: GeoJSON coordinate list must be an array")
	}
	if len(list) < minLen {
		return nil, fmt.Errorf("copvocab: GeoJSON coordinate list requires at least %d positions", minLen)
	}
	if len(list) > maxLen {
		return nil, fmt.Errorf("copvocab: GeoJSON coordinate list has %d positions, exceeding limit %d", len(list), maxLen)
	}
	out := make([]geoPosition, len(list))
	for i, elem := range list {
		pt, err := parseAnnotationPosition(elem)
		if err != nil {
			return nil, fmt.Errorf("position[%d]: %w", i, err)
		}
		out[i] = pt
	}
	return out, nil
}

func averagePositions(pts []geoPosition) (lat, lon float64) {
	if len(pts) == 0 {
		return 0, 0
	}
	var sumLat, sumLon float64
	for _, p := range pts {
		sumLat += p.lat
		sumLon += p.lon
	}
	n := float64(len(pts))
	return sumLat / n, sumLon / n
}

func polylineLengthMeters(pts []geoPosition) float64 {
	var total float64
	for i := 1; i < len(pts); i++ {
		total += HaversineMeters(pts[i-1].lat, pts[i-1].lon, pts[i].lat, pts[i].lon)
	}
	return total
}

// HaversineMeters returns the great-circle distance in meters between two
// WGS-84 latitude/longitude coordinates on the mean Earth sphere (6371008.8 m).
func HaversineMeters(lat1Deg, lon1Deg, lat2Deg, lon2Deg float64) float64 {
	lat1 := lat1Deg * math.Pi / 180
	lat2 := lat2Deg * math.Pi / 180
	dLat := (lat2Deg - lat1Deg) * math.Pi / 180
	dLon := (lon2Deg - lon1Deg) * math.Pi / 180
	sinDLat := math.Sin(dLat / 2)
	sinDLon := math.Sin(dLon / 2)
	a := sinDLat*sinDLat + math.Cos(lat1)*math.Cos(lat2)*sinDLon*sinDLon
	if a > 1 {
		a = 1
	}
	if a < 0 {
		a = 0
	}
	return 2 * meanEarthRadiusM * math.Asin(math.Sqrt(a))
}

// InitialBearingDeg returns the initial true forward bearing in degrees [0, 360)
// from (lat1Deg, lon1Deg) to (lat2Deg, lon2Deg).
func InitialBearingDeg(lat1Deg, lon1Deg, lat2Deg, lon2Deg float64) float64 {
	lat1 := lat1Deg * math.Pi / 180
	lat2 := lat2Deg * math.Pi / 180
	dLon := (lon2Deg - lon1Deg) * math.Pi / 180
	y := math.Sin(dLon) * math.Cos(lat2)
	x := math.Cos(lat1)*math.Sin(lat2) - math.Sin(lat1)*math.Cos(lat2)*math.Cos(dLon)
	if x == 0 && y == 0 {
		return 0
	}
	deg := math.Atan2(y, x) * 180 / math.Pi
	deg = math.Mod(deg+360, 360)
	if deg >= 360 || deg == 0 {
		return 0
	}
	return deg
}
