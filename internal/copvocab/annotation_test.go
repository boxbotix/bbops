// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copvocab

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/c360studio/semengine/payloadregistry"
	semtypes "github.com/c360studio/semengine/pkg/types"
	"github.com/c360studio/semengine/vocabulary"
)

// spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
func TestAnnotationEntityIDAndScope(t *testing.T) {
	id1, err := AnnotationEntityID("boxbotix", "bbops", "ROZ Alpha/North #1")
	if err != nil {
		t.Fatalf("AnnotationEntityID: %v", err)
	}
	if !strings.HasPrefix(id1, "boxbotix.bbops.situational.cop.annotation.roz-alpha-north-1-") {
		t.Fatalf("unexpected id1 = %q", id1)
	}
	if _, err := semtypes.ParseEntityID(id1); err != nil {
		t.Fatalf("ParseEntityID(%q): %v", id1, err)
	}
	if !IsLocalAnnotationEntityID("boxbotix", "bbops", id1) {
		t.Fatalf("IsLocalAnnotationEntityID(%q) = false, want true", id1)
	}
	// Passing an already-canonical local annotation ID returns it verbatim.
	idSame, err := AnnotationEntityID("boxbotix", "bbops", id1)
	if err != nil || idSame != id1 {
		t.Fatalf("canonical round-trip = (%q, %v), want (%q, nil)", idSame, err, id1)
	}
	// Non-ASCII / punctuation-only ID falls back cleanly to ann-<hex>.
	idFallback, err := AnnotationEntityID("boxbotix", "bbops", "///")
	if err != nil {
		t.Fatalf("AnnotationEntityID(///): %v", err)
	}
	if !strings.HasPrefix(idFallback, "boxbotix.bbops.situational.cop.annotation.ann-") {
		t.Fatalf("fallback ID = %q, want ann- prefix", idFallback)
	}
	// Reject non-annotation or foreign-authority entity IDs.
	for _, foreign := range []string{
		"boxbotix.bbops.uxs.vehicle.quadcopter.1",
		"boxbotix.bbops.situational.cop.contact.adsb-0123456789abcdef",
		"otherorg.bbops.situational.cop.annotation.zone-0123456789abcdef",
		"boxbotix.otherplat.situational.cop.annotation.zone-0123456789abcdef",
		"not-six-parts",
		"",
	} {
		if IsLocalAnnotationEntityID("boxbotix", "bbops", foreign) {
			t.Fatalf("IsLocalAnnotationEntityID accepted %q", foreign)
		}
	}
	if _, err := AnnotationEntityID("", "bbops", "x"); err == nil {
		t.Fatal("expected error for empty org")
	}
	if _, err := AnnotationEntityID("boxbotix", "bad.plat", "x"); err == nil {
		t.Fatal("expected error for dotted platform")
	}
	if _, err := AnnotationEntityID("boxbotix", "bbops", "   "); err == nil {
		t.Fatal("expected error for empty annotationID")
	}
}

// spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
func TestAnnotationSnapshotKindsOraclesAndBounds(t *testing.T) {
	created := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 14, 10, 5, 0, 0, time.UTC)

	// 1. Measure arrow due East along the equator: 0 -> 1 deg lon = ~111,195.08 m, bearing = 90 deg.
	measure := &AnnotationSnapshot{
		Org:          "boxbotix",
		Platform:     "bbops",
		AnnotationID: "measure-eq",
		Kind:         AnnotationKindMeasure,
		Title:        "East Leg",
		Role:         "range-bearing",
		Author:       AnnotationAuthorOperator,
		Notes:        "1 deg east along equator",
		Geometry:     json.RawMessage(`{"type":"LineString","coordinates":[[0,0],[1,0]]}`),
		CreatedAt:    &created,
		UpdatedAt:    &updated,
	}
	if err := measure.Validate(); err != nil {
		t.Fatalf("measure.Validate: %v", err)
	}
	if measure.IndexingProfile() != vocabulary.IndexingProfileSignal {
		t.Fatalf("IndexingProfile = %q, want signal", measure.IndexingProfile())
	}
	triples := measure.Triples()
	byPred := make(map[string]any, len(triples))
	for _, tr := range triples {
		byPred[tr.Predicate] = tr.Object
	}
	gotRange, ok := byPred[PredicateAnnotationRangeM].(float64)
	if !ok || math.Abs(gotRange-111195.08) > 1.0 {
		t.Fatalf("measure rangeM = %v, want ~111195.08", byPred[PredicateAnnotationRangeM])
	}
	gotBearing, ok := byPred[PredicateAnnotationBearingDeg].(float64)
	if !ok || math.Abs(gotBearing-90.0) > 1e-6 {
		t.Fatalf("measure bearingDeg = %v, want 90.0", byPred[PredicateAnnotationBearingDeg])
	}
	if gotLat := byPred[vocabulary.GeoLocationLatitude].(float64); math.Abs(gotLat-0.0) > 1e-9 {
		t.Fatalf("measure anchor lat = %v, want 0", gotLat)
	}
	if gotLon := byPred[vocabulary.GeoLocationLongitude].(float64); math.Abs(gotLon-0.5) > 1e-9 {
		t.Fatalf("measure anchor lon = %v, want 0.5", gotLon)
	}
	if byPred[PredicateAnnotationKind] != AnnotationKindMeasure || byPred[PredicateAnnotationAuthor] != AnnotationAuthorOperator {
		t.Fatalf("unexpected kind/author triples: %+v", byPred)
	}

	// 2. Pin annotation: exact anchor, zero range/bearing emitted, empty role/notes explicitly emitted,
	// and extra top-level GeoJSON keys stripped from stored geometry object.
	pin := &AnnotationSnapshot{
		Org:          "boxbotix",
		Platform:     "bbops",
		AnnotationID: "lz-alpha",
		Kind:         AnnotationKindPin,
		Title:        "LZ Alpha",
		Author:       AnnotationAuthorMCP,
		Geometry:     json.RawMessage(`{"type":"Point","coordinates":[-122.4194,37.7749],"extra_untrusted":"drop-me"}`),
		CreatedAt:    &created,
	}
	if err := pin.Validate(); err != nil {
		t.Fatalf("pin.Validate: %v", err)
	}
	pinPreds := make(map[string]any)
	for _, tr := range pin.Triples() {
		pinPreds[tr.Predicate] = tr.Object
	}
	if _, hasRange := pinPreds[PredicateAnnotationRangeM]; hasRange {
		t.Fatal("pin should not emit cop.annotation.rangem")
	}
	if _, hasBearing := pinPreds[PredicateAnnotationBearingDeg]; hasBearing {
		t.Fatal("pin should not emit cop.annotation.bearingdeg")
	}
	if roleVal, hasRole := pinPreds[PredicateAnnotationRole]; !hasRole || roleVal != "" {
		t.Fatalf("pin should always emit empty cop.annotation.role to clear prior values on upsert, got (%v, %v)", roleVal, hasRole)
	}
	if notesVal, hasNotes := pinPreds[PredicateAnnotationNotes]; !hasNotes || notesVal != "" {
		t.Fatalf("pin should always emit empty cop.annotation.notes to clear prior values on upsert, got (%v, %v)", notesVal, hasNotes)
	}
	geomObj, ok := pinPreds[PredicateAnnotationGeometry].(map[string]any)
	if !ok || len(geomObj) != 2 {
		t.Fatalf("stored geometry should contain only canonical type and coordinates keys, got %+v", pinPreds[PredicateAnnotationGeometry])
	}
	if _, hasExtra := geomObj["extra_untrusted"]; hasExtra {
		t.Fatalf("stored geometry retained unexpected extra key: %+v", geomObj)
	}
	if math.Abs(pinPreds[vocabulary.GeoLocationLatitude].(float64)-37.7749) > 1e-9 {
		t.Fatalf("pin lat = %v, want 37.7749", pinPreds[vocabulary.GeoLocationLatitude])
	}

	// 3. Polygon geofence (closed ring, centroid is average of 4 distinct corners).
	poly := &AnnotationSnapshot{
		Org:          "boxbotix",
		Platform:     "bbops",
		AnnotationID: "roz-north",
		Kind:         AnnotationKindPolygon,
		Title:        "ROZ North",
		Role:         "roz",
		Author:       AnnotationAuthorCopilot,
		Geometry:     json.RawMessage(`{"type":"Polygon","coordinates":[[[0,0],[2,0],[2,2],[0,2],[0,0]]]}`),
	}
	if err := poly.Validate(); err != nil {
		t.Fatalf("poly.Validate: %v", err)
	}
	polyPreds := make(map[string]any)
	for _, tr := range poly.Triples() {
		polyPreds[tr.Predicate] = tr.Object
	}
	if math.Abs(polyPreds[vocabulary.GeoLocationLatitude].(float64)-1.0) > 1e-9 ||
		math.Abs(polyPreds[vocabulary.GeoLocationLongitude].(float64)-1.0) > 1e-9 {
		t.Fatalf("polygon centroid = (%v, %v), want (1, 1)", polyPreds[vocabulary.GeoLocationLatitude], polyPreds[vocabulary.GeoLocationLongitude])
	}

	// 4. Polyline route emits total rangeM without bearingDeg.
	route := &AnnotationSnapshot{
		Org:          "boxbotix",
		Platform:     "bbops",
		AnnotationID: "route-1",
		Kind:         AnnotationKindPolyline,
		Title:        "Ingress Route",
		Author:       AnnotationAuthorOperator,
		Geometry:     json.RawMessage(`{"type":"LineString","coordinates":[[0,0],[0,1],[0,2]]}`),
	}
	if err := route.Validate(); err != nil {
		t.Fatalf("route.Validate: %v", err)
	}
	routePreds := make(map[string]any)
	for _, tr := range route.Triples() {
		routePreds[tr.Predicate] = tr.Object
	}
	if got := routePreds[PredicateAnnotationRangeM].(float64); math.Abs(got-2*111195.08) > 2.0 {
		t.Fatalf("route rangeM = %v, want ~222390.16", got)
	}
	if _, hasBearing := routePreds[PredicateAnnotationBearingDeg]; hasBearing {
		t.Fatal("polyline should not emit cop.annotation.bearingdeg")
	}

	// 5. Boundary checks: reject unclosed polygon (lat or lon mismatch), >256 vertices, >64 KiB geometry, mismatched type, bad author/title.
	unclosed := *poly
	unclosed.Geometry = json.RawMessage(`{"type":"Polygon","coordinates":[[[0,0],[2,0],[2,2],[0,2]]]}`)
	if err := unclosed.Validate(); err == nil {
		t.Fatal("expected unclosed polygon to fail Validate")
	}
	unclosedLon := *poly
	unclosedLon.Geometry = json.RawMessage(`{"type":"Polygon","coordinates":[[[0,0],[2,0],[2,2],[1,0]]]}`)
	if err := unclosedLon.Validate(); err == nil {
		t.Fatal("expected unclosed polygon to fail Validate")
	}

	// Build 257-vertex LineString (exceeds MaxAnnotationVertices = 256).
	var pts257 [][2]float64
	for i := 0; i < MaxAnnotationVertices+1; i++ {
		pts257 = append(pts257, [2]float64{float64(i) * 0.001, 0})
	}
	raw257, _ := json.Marshal(map[string]any{"type": "LineString", "coordinates": pts257})
	tooMany := *route
	tooMany.Geometry = raw257
	if err := tooMany.Validate(); err == nil {
		t.Fatal("expected 257-vertex polyline to fail Validate")
	}

	// Exactly 256 vertices succeeds.
	raw256, _ := json.Marshal(map[string]any{"type": "LineString", "coordinates": pts257[:MaxAnnotationVertices]})
	atLimit := *route
	atLimit.Geometry = raw256
	if err := atLimit.Validate(); err != nil {
		t.Fatalf("expected 256-vertex polyline to pass Validate: %v", err)
	}

	// Measure with 3 positions must fail.
	badMeasure := *measure
	badMeasure.Geometry = json.RawMessage(`{"type":"LineString","coordinates":[[0,0],[1,0],[2,0]]}`)
	if err := badMeasure.Validate(); err == nil {
		t.Fatal("expected 3-vertex measure to fail Validate")
	}

	// Oversized >64 KiB geometry fails closed.
	oversized := *pin
	oversized.Geometry = json.RawMessage(`{"type":"Point","coordinates":[0,0],"pad":"` + strings.Repeat("a", MaxAnnotationGeometryBytes) + `"}`)
	if err := oversized.Validate(); err == nil {
		t.Fatal("expected >64 KiB geometry to fail Validate")
	}

	// RegisterPayloads registers both cop.contact.v1 and cop.annotation.v1 with signal profile.
	reg := payloadregistry.New()
	if err := RegisterPayloads(reg); err != nil {
		t.Fatalf("RegisterPayloads: %v", err)
	}
	if _, ok := reg.GetRegistration(AnnotationPayloadType); !ok {
		t.Fatalf("payload %q not registered", AnnotationPayloadType.String())
	}
	if prof, ok := reg.IndexingProfileFor(AnnotationPayloadType); !ok || prof != vocabulary.IndexingProfileSignal {
		t.Fatalf("IndexingProfileFor(%q) = (%q, %v), want (%q, true)", AnnotationPayloadType.String(), prof, ok, vocabulary.IndexingProfileSignal)
	}
	contract := AnnotationProjectionContract("boxbotix", "bbops")
	if contract.EntityPattern != "boxbotix.bbops.situational.cop.annotation.*" || contract.IndexingProfile != vocabulary.IndexingProfileSignal {
		t.Fatalf("unexpected AnnotationProjectionContract: %+v", contract)
	}
}

// spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
func FuzzAnnotationGeometryValidate(f *testing.F) {
	f.Add(AnnotationKindPin, []byte(`{"type":"Point","coordinates":[-122.4,37.7]}`))
	f.Add(AnnotationKindMeasure, []byte(`{"type":"LineString","coordinates":[[0,0],[0,1]]}`))
	f.Add(AnnotationKindPolygon, []byte(`{"type":"Polygon","coordinates":[[[0,0],[1,0],[1,1],[0,0]]]}`))
	f.Add(AnnotationKindPolyline, []byte(`{"type":"LineString","coordinates":[[0,0],[1,1],[2,1]]}`))
	f.Add("unknown", []byte(`{}`))
	f.Fuzz(func(t *testing.T, kind string, raw []byte) {
		metrics, err := ValidateAnnotationGeometry(kind, raw)
		if err != nil {
			return
		}
		if metrics.VertexCount < 1 || metrics.VertexCount > MaxAnnotationVertices {
			t.Fatalf("vertex count %d out of [1, %d]", metrics.VertexCount, MaxAnnotationVertices)
		}
		if math.IsNaN(metrics.AnchorLat) || metrics.AnchorLat < -90 || metrics.AnchorLat > 90 {
			t.Fatalf("invalid anchor lat %v", metrics.AnchorLat)
		}
		if math.IsNaN(metrics.AnchorLon) || metrics.AnchorLon < -180 || metrics.AnchorLon > 180 {
			t.Fatalf("invalid anchor lon %v", metrics.AnchorLon)
		}
		if metrics.HasBearing && (math.IsNaN(metrics.BearingDeg) || metrics.BearingDeg < 0 || metrics.BearingDeg >= 360) {
			t.Fatalf("invalid bearing %v", metrics.BearingDeg)
		}
		if metrics.HasRangeM && (math.IsNaN(metrics.RangeM) || metrics.RangeM < 0) {
			t.Fatalf("invalid range %v", metrics.RangeM)
		}
	})
}
