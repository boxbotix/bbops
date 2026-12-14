// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copvocab

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/payloadregistry"
	semtypes "github.com/c360studio/semengine/pkg/types"
	"github.com/c360studio/semengine/vocabulary"
)

func ptrFloat(v float64) *float64 { return &v }
func ptrInt(v int) *int           { return &v }
func ptrBool(v bool) *bool        { return &v }
func ptrTime(v time.Time) *time.Time {
	return &v
}

// spec: cop-ingest / COP consumer vocabulary pack, local-authority ID minting, and ContactSnapshot payload
// spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
func TestVocabularyPackAndPredicates(t *testing.T) {
	wantPredicates := []struct {
		name     string
		dataType string
	}{
		{name: "cop.contact.category", dataType: "string"},
		{name: "cop.source.observedat", dataType: "datetime"},
		{name: "cop.source.resulttime", dataType: "datetime"},
		{name: "cop.source.ttlsec", dataType: "int"},
		{name: "cop.source.stale", dataType: "bool"},
		{name: "cop.source.provider", dataType: "string"},
		{name: "cop.source.externalid", dataType: "string"},
		{name: "cop.source.uri", dataType: "string"},
		{name: "cop.kinematics.course", dataType: "float"},
		{name: "cop.kinematics.speedmps", dataType: "float"},
		{name: "cop.sensor.viewshed", dataType: "json"},
		{name: "cop.contact.type", dataType: "string"},
		{name: "cop.contact.cot-type", dataType: "string"},
		{name: "cop.provenance.network", dataType: "string"},
		{name: "cop.provenance.source", dataType: "string"},
		{name: "cop.provenance.external-id", dataType: "string"},
		{name: "cop.time.observed", dataType: "datetime"},
		{name: "cop.time.received", dataType: "datetime"},
		{name: "cop.time.expires", dataType: "datetime"},
		{name: "cop.location.uncertainty-m", dataType: "float"},
		{name: "cop.location.vertical-uncertainty-m", dataType: "float"},
		{name: "cop.feed.status", dataType: "string"},
		{name: "cop.kinematics.speed-mps", dataType: "float"},
		{name: "cop.annotation.kind", dataType: "string"},
		{name: "cop.annotation.role", dataType: "string"},
		{name: "cop.annotation.geometry", dataType: "json"},
		{name: "cop.annotation.author", dataType: "string"},
		{name: "cop.annotation.notes", dataType: "string"},
		{name: "cop.annotation.createdat", dataType: "datetime"},
		{name: "cop.annotation.updatedat", dataType: "datetime"},
		{name: "cop.annotation.rangem", dataType: "float"},
		{name: "cop.annotation.bearingdeg", dataType: "float"},
	}

	allowedDataTypes := map[string]bool{
		vocabulary.DataTypeString:   true,
		vocabulary.DataTypeEntityID: true,
		vocabulary.DataTypeInt:      true,
		vocabulary.DataTypeFloat:    true,
		vocabulary.DataTypeBool:     true,
		vocabulary.DataTypeDateTime: true,
		vocabulary.DataTypeJSON:     true,
	}

	pack, err := LoadPack()
	if err != nil {
		t.Fatalf("LoadPack: %v", err)
	}
	if pack.Name != PackName {
		t.Fatalf("pack.Name = %q, want %q", pack.Name, PackName)
	}
	if len(pack.Predicates) != len(wantPredicates) {
		t.Fatalf("len(pack.Predicates) = %d, want %d", len(pack.Predicates), len(wantPredicates))
	}

	gotNames := COPPredicates()
	if len(gotNames) != len(wantPredicates) {
		t.Fatalf("len(COPPredicates()) = %d, want %d", len(gotNames), len(wantPredicates))
	}

	for i, want := range wantPredicates {
		spec := pack.Predicates[i]
		if spec.Name != want.name {
			t.Fatalf("pack.Predicates[%d].Name = %q, want %q", i, spec.Name, want.name)
		}
		if gotNames[i] != want.name {
			t.Fatalf("COPPredicates()[%d] = %q, want %q", i, gotNames[i], want.name)
		}
		if spec.DataType != want.dataType {
			t.Fatalf("predicate %q DataType = %q, want %q", spec.Name, spec.DataType, want.dataType)
		}
		if !allowedDataTypes[spec.DataType] {
			t.Fatalf("predicate %q DataType %q outside closed 7-datatype set", spec.Name, spec.DataType)
		}
		if strings.Contains(spec.Name, "_") || spec.Name != strings.ToLower(spec.Name) {
			t.Fatalf("predicate %q contains underscore or uppercase characters", spec.Name)
		}
		if parts := strings.Split(spec.Name, "."); len(parts) != 3 {
			t.Fatalf("predicate %q has %d segments, want 3", spec.Name, len(parts))
		}
	}

	if len(pack.EntityTypes) != 2 || pack.EntityTypes[0].DomainType != EntityTypeContact || pack.EntityTypes[1].DomainType != EntityTypeAnnotation {
		t.Fatalf("pack.EntityTypes = %+v, want [%s, %s]", pack.EntityTypes, EntityTypeContact, EntityTypeAnnotation)
	}
	if ContactDomainDelegation.Producer != "bbops" || ContactDomainDelegation.Domain != "cop" || ContactDomainDelegation.Type != "contact" {
		t.Fatalf("ContactDomainDelegation = %+v, want {bbops cop contact}", ContactDomainDelegation)
	}
	if AnnotationDomainDelegation.Producer != "bbops" || AnnotationDomainDelegation.Domain != "cop" || AnnotationDomainDelegation.Type != "annotation" {
		t.Fatalf("AnnotationDomainDelegation = %+v, want {bbops cop annotation}", AnnotationDomainDelegation)
	}

	if err := Register(); err != nil {
		t.Fatalf("Register (first): %v", err)
	}
	if err := Register(); err != nil {
		t.Fatalf("Register (second idempotent): %v", err)
	}

	for _, want := range wantPredicates {
		meta := vocabulary.GetPredicateMetadata(want.name)
		if meta == nil {
			t.Fatalf("GetPredicateMetadata(%q) returned nil", want.name)
		}
		if meta.DataType != want.dataType {
			t.Fatalf("registered %q DataType = %q, want %q", want.name, meta.DataType, want.dataType)
		}
	}
	entityMeta := vocabulary.GetEntityTypeMetadata(EntityTypeContact)
	if entityMeta == nil || entityMeta.Domain != "cop" || entityMeta.Type != "contact" {
		t.Fatalf("GetEntityTypeMetadata(%q) = %+v, want cop.contact", EntityTypeContact, entityMeta)
	}
	annMeta := vocabulary.GetEntityTypeMetadata(EntityTypeAnnotation)
	if annMeta == nil || annMeta.Domain != "cop" || annMeta.Type != "annotation" {
		t.Fatalf("GetEntityTypeMetadata(%q) = %+v, want cop.annotation", EntityTypeAnnotation, annMeta)
	}

	for _, cat := range []string{
		"csapi-system",
		"air-traffic",
		"maritime-ais",
		"weather-cell",
		"geofence",
		"camera-sensor",
		"infrastructure",
	} {
		if !IsValidCategory(cat) {
			t.Fatalf("IsValidCategory(%q) = false, want true", cat)
		}
	}
	if IsValidCategory("unknown-cat") || IsValidCategory("") {
		t.Fatal("IsValidCategory accepted invalid category")
	}

	invalidPacks := []string{
		"",
		`{"name":"bad","unknown":1}`,
		`{"name":"bad","predicates":[{"name":"cop.source.observed_at","data_type":"datetime"}]}`,
		`{"name":"bad","predicates":[{"name":"cop.kinematics.speed","data_type":"double"}]}`,
	}
	for _, raw := range invalidPacks {
		if _, err := loadPackBytes([]byte(raw)); err == nil {
			t.Fatalf("loadPackBytes(%q) succeeded, want error", raw)
		}
	}
}

// spec: cop-ingest / COP consumer vocabulary pack, local-authority ID minting, and ContactSnapshot payload
func TestContactEntityIDLocalAuthorityMinting(t *testing.T) {
	// Independent SHA-256 oracle for boxbotix.bbops.situational.cop.contact.<provider>-<16hex>.
	sum := sha256.Sum256(append(append([]byte("semconnect-local"), 0x00), []byte("urn:ogc:system:foreign.remote.id/42")...))
	wantID := "boxbotix.bbops.situational.cop.contact.semconnect-local-" + hex.EncodeToString(sum[:8])

	got, err := ContactEntityID("boxbotix", "bbops", "SemConnect_Local", "urn:ogc:system:foreign.remote.id/42")
	if err != nil {
		t.Fatalf("ContactEntityID: %v", err)
	}
	if got != wantID {
		t.Fatalf("ContactEntityID = %q, want %q", got, wantID)
	}
	if err := semtypes.ValidateEntityID(got); err != nil {
		t.Fatalf("ValidateEntityID(%q): %v", got, err)
	}
	parsed, err := semtypes.ParseEntityID(got)
	if err != nil {
		t.Fatalf("ParseEntityID(%q): %v", got, err)
	}
	if parsed.Org != "boxbotix" || parsed.Platform != "bbops" || parsed.System != "situational" || parsed.Domain != "cop" || parsed.Type != "contact" {
		t.Fatalf("parsed = %+v", parsed)
	}

	// Arbitrary foreign UIDs (dotted, Unicode, slashes, >256 bytes) mint valid <=256B local IDs.
	foreignUIDs := []string{
		"foreign.remote.systems.csapi.sensor.alpha",
		"550e8400-e29b-41d4-a716-446655440000",
		"icao/a1b2c3",
		"船舶-366999111",
		strings.Repeat("x", 400),
	}
	seen := make(map[string]struct{}, len(foreignUIDs))
	for _, uid := range foreignUIDs {
		id, err := ContactEntityID("boxbotix", "bbops", "coalition-csapi", uid)
		if err != nil {
			t.Fatalf("ContactEntityID(%q): %v", uid, err)
		}
		if len(id) > semtypes.MaxEntityIDBytes {
			t.Fatalf("len(%q) = %d > %d", id, len(id), semtypes.MaxEntityIDBytes)
		}
		if err := semtypes.ValidateEntityID(id); err != nil {
			t.Fatalf("ValidateEntityID(%q): %v", id, err)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("collision for uid %q -> %q", uid, id)
		}
		seen[id] = struct{}{}
	}

	// Exact 256-byte boundary succeeds; 257 bytes fails.
	// ".bbops.situational.cop.contact.p-" (33 bytes) + 16 hex = 49 bytes suffix -> org up to 207 bytes.
	org207 := strings.Repeat("a", 207)
	id256, err := ContactEntityID(org207, "bbops", "p", "id-1")
	if err != nil {
		t.Fatalf("256-byte boundary ContactEntityID: %v", err)
	}
	if len(id256) != semtypes.MaxEntityIDBytes {
		t.Fatalf("len(id256) = %d, want %d", len(id256), semtypes.MaxEntityIDBytes)
	}
	if _, err := ContactEntityID(org207+"a", "bbops", "p", "id-1"); err == nil {
		t.Fatal("257-byte ContactEntityID succeeded, want error")
	}

	// Invalid inputs fail closed.
	invalidCases := []struct {
		org, platform, provider, extID string
	}{
		{"", "bbops", "adsb", "abc"},
		{"box.botix", "bbops", "adsb", "abc"},
		{"boxbotix", "", "adsb", "abc"},
		{"boxbotix", "bb.ops", "adsb", "abc"},
		{"boxbotix", "bbops", "", "abc"},
		{"boxbotix", "bbops", "!!!", "abc"},
		{"boxbotix", "bbops", "adsb", ""},
		{"boxbotix", "bbops", "adsb", "   "},
	}
	for _, tc := range invalidCases {
		if _, err := ContactEntityID(tc.org, tc.platform, tc.provider, tc.extID); err == nil {
			t.Fatalf("ContactEntityID(%+v) succeeded, want error", tc)
		}
	}
}

// spec: cop-ingest / COP consumer vocabulary pack, local-authority ID minting, and ContactSnapshot payload
func TestContactSnapshotHonestPresenceMeasuredZeroAndValidation(t *testing.T) {
	obs := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	res := time.Date(2026, 12, 13, 14, 0, 2, 0, time.UTC)

	// 1. Sparse 2D [lon, lat] contact without altitude or resultTime omits both (never fabricates 0).
	sparse, err := NewContactSnapshot("boxbotix", "bbops", "local-geojson", "zone-2d", CategoryGeofence)
	if err != nil {
		t.Fatalf("NewContactSnapshot: %v", err)
	}
	sparse.Latitude = ptrFloat(37.7749)
	sparse.Longitude = ptrFloat(-122.4194)
	sparse.ObservedAt = ptrTime(obs)

	sparseTriples := sparse.Triples()
	byPred := make(map[string]any, len(sparseTriples))
	for _, tr := range sparseTriples {
		if tr.Predicate == graph.SourceIndexingProfile {
			t.Fatal("producer must not stamp graph.SourceIndexingProfile")
		}
		byPred[tr.Predicate] = tr.Object
	}
	if _, hasAlt := byPred[vocabulary.GeoLocationAltitude]; hasAlt {
		t.Fatal("2D sparse contact fabricated geo.location.altitude")
	}
	if _, hasRes := byPred[PredicateSourceResultTime]; hasRes {
		t.Fatal("sparse contact without resultTime fabricated cop.source.resulttime")
	}
	if _, hasTTL := byPred[PredicateSourceTTLSec]; hasTTL {
		t.Fatal("sparse contact without ttlSec fabricated cop.source.ttlsec")
	}
	if _, hasStale := byPred[PredicateSourceStale]; hasStale {
		t.Fatal("sparse contact without stale fabricated cop.source.stale")
	}
	if _, hasCourse := byPred[PredicateKinematicsCourse]; hasCourse {
		t.Fatal("sparse contact without course fabricated cop.kinematics.course")
	}
	if _, hasSpeed := byPred[PredicateKinematicsSpeedMps]; hasSpeed {
		t.Fatal("sparse contact without speed fabricated cop.kinematics.speedmps")
	}
	if _, hasView := byPred[PredicateSensorViewshed]; hasView {
		t.Fatal("sparse contact without viewshed fabricated cop.sensor.viewshed")
	}
	if byPred[vocabulary.DCTermsTitle] != "zone-2d" {
		t.Fatalf("default title = %v, want zone-2d", byPred[vocabulary.DCTermsTitle])
	}

	// 2. Measured zero values (altitude=0, course=0, speed=0, ttl=0, stale=false) are preserved verbatim.
	measuredZero, err := NewContactSnapshot("boxbotix", "bbops", "semconnect", "sys-zero", CategoryCSAPISystem)
	if err != nil {
		t.Fatalf("NewContactSnapshot(measuredZero): %v", err)
	}
	measuredZero.Title = "Sea-Level Buoy"
	measuredZero.SourceURI = "http://127.0.0.1:8090/systems/sys-zero"
	measuredZero.ObservedAt = ptrTime(obs)
	measuredZero.ResultTime = ptrTime(res)
	measuredZero.TTLSec = ptrInt(0)
	measuredZero.Stale = ptrBool(false)
	measuredZero.Latitude = ptrFloat(0.0)
	measuredZero.Longitude = ptrFloat(0.0)
	measuredZero.Altitude = ptrFloat(0.0)
	measuredZero.CourseDeg = ptrFloat(0.0)
	measuredZero.SpeedMps = ptrFloat(0.0)
	measuredZero.Viewshed = json.RawMessage(`{"type":"Polygon","coordinates":[[[-122.4,37.7],[-122.3,37.7],[-122.3,37.8],[-122.4,37.7]]]}`)

	fullTriples := measuredZero.Triples()
	wantFullOrder := []string{
		PredicateContactCategory,
		PredicateSourceObservedAt,
		PredicateSourceResultTime,
		PredicateSourceTTLSec,
		PredicateSourceStale,
		PredicateSourceProvider,
		PredicateSourceExternalID,
		PredicateSourceURI,
		PredicateKinematicsCourse,
		PredicateKinematicsSpeedMps,
		PredicateSensorViewshed,
		vocabulary.GeoLocationLatitude,
		vocabulary.GeoLocationLongitude,
		vocabulary.GeoLocationAltitude,
		vocabulary.DCTermsTitle,
	}
	gotOrder := make([]string, 0, len(fullTriples))
	fullByPred := make(map[string]any, len(fullTriples))
	for _, tr := range fullTriples {
		gotOrder = append(gotOrder, tr.Predicate)
		fullByPred[tr.Predicate] = tr.Object
	}
	if !slices.Equal(gotOrder, wantFullOrder) {
		t.Fatalf("full predicate order = %v, want %v", gotOrder, wantFullOrder)
	}
	if fullByPred[vocabulary.GeoLocationAltitude] != 0.0 {
		t.Fatalf("measured zero altitude = %#v, want 0.0", fullByPred[vocabulary.GeoLocationAltitude])
	}
	if fullByPred[PredicateKinematicsCourse] != 0.0 {
		t.Fatalf("measured zero course = %#v, want 0.0", fullByPred[PredicateKinematicsCourse])
	}
	if fullByPred[PredicateKinematicsSpeedMps] != 0.0 {
		t.Fatalf("measured zero speed = %#v, want 0.0", fullByPred[PredicateKinematicsSpeedMps])
	}
	if fullByPred[PredicateSourceTTLSec] != 0 {
		t.Fatalf("measured zero ttl = %#v, want 0", fullByPred[PredicateSourceTTLSec])
	}
	if fullByPred[PredicateSourceStale] != false {
		t.Fatalf("measured false stale = %#v, want false", fullByPred[PredicateSourceStale])
	}
	if fullByPred[PredicateSourceObservedAt] != "2026-12-13T14:00:00Z" {
		t.Fatalf("observedat = %#v", fullByPred[PredicateSourceObservedAt])
	}
	if fullByPred[PredicateSourceResultTime] != "2026-12-13T14:00:02Z" {
		t.Fatalf("resulttime = %#v", fullByPred[PredicateSourceResultTime])
	}
	if _, ok := fullByPred[PredicateSensorViewshed].(map[string]any); !ok {
		t.Fatalf("viewshed triple object type = %T, want map[string]any", fullByPred[PredicateSensorViewshed])
	}

	// JSON round-trip preserves exact pointer presence and measured zero.
	encoded, err := json.Marshal(measuredZero)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var roundTrip ContactSnapshot
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if roundTrip.Altitude == nil || *roundTrip.Altitude != 0.0 || roundTrip.Stale == nil || *roundTrip.Stale != false {
		t.Fatalf("round-trip lost measured zero fields: %+v", roundTrip)
	}
	if err := json.Unmarshal([]byte("null"), &roundTrip); err == nil {
		t.Fatal("Unmarshal(null) succeeded, want error")
	}

	// IndexingProfile and PayloadRegistry registration.
	if measuredZero.IndexingProfile() != vocabulary.IndexingProfileSignal {
		t.Fatalf("IndexingProfile() = %q, want %q", measuredZero.IndexingProfile(), vocabulary.IndexingProfileSignal)
	}
	reg := payloadregistry.New()
	if err := RegisterPayloads(reg); err != nil {
		t.Fatalf("RegisterPayloads: %v", err)
	}
	if err := RegisterPayloads(nil); err == nil {
		t.Fatal("RegisterPayloads(nil) succeeded, want error")
	}

	// Invalid snapshots fail Validate().
	invalidMutations := []struct {
		name   string
		mutate func(c *ContactSnapshot)
	}{
		{"bad category", func(c *ContactSnapshot) { c.Category = "bogus" }},
		{"zero observedAt", func(c *ContactSnapshot) { z := time.Time{}; c.ObservedAt = &z }},
		{"zero resultTime", func(c *ContactSnapshot) { z := time.Time{}; c.ResultTime = &z }},
		{"negative ttl", func(c *ContactSnapshot) { c.TTLSec = ptrInt(-1) }},
		{"lat without lon", func(c *ContactSnapshot) { c.Longitude = nil }},
		{"alt without latlon", func(c *ContactSnapshot) { c.Latitude = nil; c.Longitude = nil; c.Altitude = ptrFloat(10) }},
		{"lat > 90", func(c *ContactSnapshot) { c.Latitude = ptrFloat(90.1) }},
		{"lon < -180", func(c *ContactSnapshot) { c.Longitude = ptrFloat(-180.1) }},
		{"NaN alt", func(c *ContactSnapshot) { c.Altitude = ptrFloat(math.NaN()) }},
		{"Inf speed", func(c *ContactSnapshot) { c.SpeedMps = ptrFloat(math.Inf(1)) }},
		{"negative speed", func(c *ContactSnapshot) { c.SpeedMps = ptrFloat(-0.1) }},
		{"course > 360", func(c *ContactSnapshot) { c.CourseDeg = ptrFloat(360.1) }},
		{"course < 0", func(c *ContactSnapshot) { c.CourseDeg = ptrFloat(-1) }},
		{"bad viewshed type", func(c *ContactSnapshot) {
			c.Viewshed = json.RawMessage(`{"type":"FeatureCollection","coordinates":[]}`)
		}},
		{"viewshed out of bounds lon", func(c *ContactSnapshot) { c.Viewshed = json.RawMessage(`{"type":"Point","coordinates":[181,37]}`) }},
		{"viewshed polygon <4 pts", func(c *ContactSnapshot) {
			c.Viewshed = json.RawMessage(`{"type":"Polygon","coordinates":[[[0,0],[1,0],[0,0]]]}`)
		}},
	}
	for _, tc := range invalidMutations {
		cp := *measuredZero
		tc.mutate(&cp)
		if err := cp.Validate(); err == nil {
			t.Fatalf("Validate(%s) succeeded, want error", tc.name)
		}
		if got := cp.Triples(); got != nil {
			t.Fatalf("Triples(%s) returned %d triples, want nil on invalid snapshot", tc.name, len(got))
		}
	}
}

// spec: cop-ingest / COP consumer vocabulary pack, local-authority ID minting, and ContactSnapshot payload
func FuzzContactEntityID(f *testing.F) {
	f.Add("boxbotix", "bbops", "semconnect", "urn:ogc:sys:1")
	f.Add("org1", "plat1", "ADS-B/local", "a1b2c3")
	f.Add("box.bad", "bbops", "ais", "366000111")
	f.Add("boxbotix", "bbops", "!!!", "track")
	f.Add("boxbotix", "bbops", "weather", strings.Repeat("z", 300))

	f.Fuzz(func(t *testing.T, org, platform, provider, extID string) {
		id, err := ContactEntityID(org, platform, provider, extID)
		if err != nil {
			return
		}
		if len(id) > semtypes.MaxEntityIDBytes {
			t.Fatalf("minted ID %q exceeds %d bytes", id, semtypes.MaxEntityIDBytes)
		}
		parsed, parseErr := semtypes.ParseEntityID(id)
		if parseErr != nil {
			t.Fatalf("minted ID %q failed ParseEntityID: %v", id, parseErr)
		}
		if parsed.Org != org || parsed.Platform != platform || parsed.System != "situational" || parsed.Domain != "cop" || parsed.Type != "contact" {
			t.Fatalf("unexpected parsed segments %+v for %q", parsed, id)
		}
	})
}

// spec: cop-ingest / COP consumer vocabulary pack, local-authority ID minting, and ContactSnapshot payload
func FuzzValidateViewshedJSON(f *testing.F) {
	f.Add([]byte(`{"type":"Point","coordinates":[-122.4,37.7]}`))
	f.Add([]byte(`{"type":"Polygon","coordinates":[[[-122.4,37.7,10],[-122.3,37.7,10],[-122.3,37.8,10],[-122.4,37.7,10]]]}`))
	f.Add([]byte(`{"type":"Polygon","coordinates":[[[999,0],[0,0],[0,1],[999,0]]]}`))
	f.Add([]byte(`{"type":"Invalid"}`))
	f.Add([]byte(`not-json`))

	f.Fuzz(func(t *testing.T, raw []byte) {
		obj, err := ValidateViewshedJSON(raw)
		if err != nil {
			return
		}
		if obj == nil {
			t.Fatal("ValidateViewshedJSON returned nil object with nil error")
		}
		if _, ok := obj["type"].(string); !ok {
			t.Fatalf("validated viewshed missing string type: %+v", obj)
		}
	})
}

// spec: tak-interop / Source-scoped COP entity identity, provenance network tagging, and clock-skew-bounded freshness
func TestTAKContactSnapshotAndProjectionContract(t *testing.T) {
	if err := Register(); err != nil {
		t.Fatalf("Register: %v", err)
	}
	contract := ContactProjectionContract("boxbotix", "bbops")
	if err := contract.Validate(); err != nil {
		t.Fatalf("ContactProjectionContract.Validate: %v", err)
	}

	rawUID := "ANDROID-99.team.alpha/1"
	markerSnap, err := NewTAKContactSnapshot("boxbotix", "bbops", "Lab_Server", rawUID, ContactTypeMarker, "a-u-X-custom")
	if err != nil {
		t.Fatalf("NewTAKContactSnapshot(marker): %v", err)
	}
	respSnap, err := NewTAKContactSnapshot("boxbotix", "bbops", "Lab_Server", rawUID, ContactTypeResponder, "a-f-G-U-C")
	if err != nil {
		t.Fatalf("NewTAKContactSnapshot(responder): %v", err)
	}
	if markerSnap.EntityID() != respSnap.EntityID() {
		t.Fatalf("same-UID marker vs responder IDs differ: %q vs %q", markerSnap.EntityID(), respSnap.EntityID())
	}
	matches, err := semtypes.MatchEntityIDPattern(contract.EntityPattern, respSnap.EntityID())
	if err != nil || !matches {
		t.Fatalf("EntityID %q did not match contract pattern %q (err=%v)", respSnap.EntityID(), contract.EntityPattern, err)
	}

	obs := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	rec := time.Date(2026, 12, 13, 12, 0, 2, 0, time.UTC)
	exp := time.Date(2026, 12, 13, 12, 5, 0, 0, time.UTC)
	respSnap.Title = "ALPHA-1"
	respSnap.Latitude = ptrFloat(37.7749)
	respSnap.Longitude = ptrFloat(-122.4194)
	respSnap.Altitude = ptrFloat(-15.0)
	respSnap.UncertaintyM = ptrFloat(4.5)
	respSnap.VerticalUncertaintyM = ptrFloat(12.0)
	respSnap.TimeObserved = ptrTime(obs)
	respSnap.TimeReceived = ptrTime(rec)
	respSnap.TimeExpires = ptrTime(exp)
	respSnap.FeedStatus = FeedStatusLive
	respSnap.CourseDeg = ptrFloat(180.0)
	respSnap.TrackSpeedMps = ptrFloat(2.5)

	if err := respSnap.Validate(); err != nil {
		t.Fatalf("respSnap.Validate: %v", err)
	}
	byPred := make(map[string]any)
	for _, tr := range respSnap.Triples() {
		byPred[tr.Predicate] = tr.Object
		if !tr.Timestamp.Equal(rec) {
			t.Fatalf("triple %q Timestamp = %v, want TimeReceived %v (must not use raw TimeObserved %v)", tr.Predicate, tr.Timestamp, rec, obs)
		}
	}
	if byPred[PredicateContactType] != ContactTypeResponder {
		t.Fatalf("cop.contact.type = %v, want %q", byPred[PredicateContactType], ContactTypeResponder)
	}
	if byPred[PredicateContactCoTType] != "a-f-G-U-C" {
		t.Fatalf("cop.contact.cot-type = %v, want a-f-G-U-C", byPred[PredicateContactCoTType])
	}
	if byPred[PredicateProvenanceNetwork] != "tak:lab-server" {
		t.Fatalf("cop.provenance.network = %v, want tak:lab-server", byPred[PredicateProvenanceNetwork])
	}
	if byPred[PredicateProvenanceSource] != "tak:lab-server" {
		t.Fatalf("cop.provenance.source = %v, want tak:lab-server", byPred[PredicateProvenanceSource])
	}
	if byPred[PredicateProvenanceExternalID] != rawUID {
		t.Fatalf("cop.provenance.external-id = %v, want %q", byPred[PredicateProvenanceExternalID], rawUID)
	}
	if byPred[PredicateLocationUncertaintyM] != 4.5 {
		t.Fatalf("cop.location.uncertainty-m = %v, want 4.5", byPred[PredicateLocationUncertaintyM])
	}
	if byPred[PredicateLocationVerticalUncertaintyM] != 12.0 {
		t.Fatalf("cop.location.vertical-uncertainty-m = %v, want 12.0", byPred[PredicateLocationVerticalUncertaintyM])
	}
	if byPred[PredicateFeedStatus] != FeedStatusLive {
		t.Fatalf("cop.feed.status = %v, want live", byPred[PredicateFeedStatus])
	}
	if byPred[PredicateKinematicsSpeedMPS] != 2.5 {
		t.Fatalf("cop.kinematics.speed-mps = %v, want 2.5", byPred[PredicateKinematicsSpeedMPS])
	}
	if _, leaked := byPred[PredicateSourceProvider]; leaked {
		t.Fatalf("TAK snapshot unexpectedly emitted %s", PredicateSourceProvider)
	}

	// Verify independent validation failures on TAK fields.
	bad := *respSnap
	bad.UncertaintyM = ptrFloat(-1.0)
	if err := bad.Validate(); err == nil {
		t.Fatal("negative uncertainty_m validated, want error")
	}
	bad2 := *respSnap
	bad2.VerticalUncertaintyM = ptrFloat(math.NaN())
	if err := bad2.Validate(); err == nil {
		t.Fatal("NaN vertical_uncertainty_m validated, want error")
	}
	bad3 := *respSnap
	bad3.FeedStatus = "bogus"
	if err := bad3.Validate(); err == nil {
		t.Fatal("invalid feed_status validated, want error")
	}
	if _, err := NewTAKContactSnapshot("boxbotix", "bbops", "lab", "uid-1", "bogus-type", "a-f-G"); err == nil {
		t.Fatal("NewTAKContactSnapshot accepted bogus contactType")
	}
}
