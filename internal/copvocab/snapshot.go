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
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/vocabulary"
)

const (
	// PayloadDomain is the message.Type domain for external COP contact SKG snapshots.
	PayloadDomain = "cop"
	// PayloadCategory is the message.Type category for external COP contact SKG snapshots.
	PayloadCategory = "contact"
	// PayloadVersion is the message.Type schema version for external COP contact SKG snapshots.
	PayloadVersion = "v1"
	// TripleSource identifies bbops's multi-source COP ingest pipeline as the default triple producer.
	TripleSource = "bbops-cop-ingest"

	maxViewshedBytes = 1 << 20 // 1 MiB cap on single contact viewshed GeoJSON geometry
)

// ContactPayloadType is the canonical `cop.contact.v1` message schema registered
// in SemEngine's PayloadRegistry.
var ContactPayloadType = message.Type{
	Domain:   PayloadDomain,
	Category: PayloadCategory,
	Version:  PayloadVersion,
}

// ContactSnapshot is the honest-presence Graphable SKG entity payload for an
// external COP contact. Required predicates plus only supplied optional values
// are emitted: genuine measured zero values (e.g. altitude == 0, course == 0,
// speed == 0, stale == false) are preserved, while unknown/absent optional
// fields (such as altitude on a 2D [lon, lat] GeoJSON point or an absent
// resultTime) are omitted rather than fabricated.
type ContactSnapshot struct {
	Org        string `json:"org"`
	Platform   string `json:"platform"`
	Provider   string `json:"provider"`
	ExternalID string `json:"external_id"`
	Category   string `json:"category"`
	Title      string `json:"title,omitempty"`
	SourceURI  string `json:"source_uri,omitempty"`

	ObservedAt *time.Time `json:"observed_at,omitempty"`
	ResultTime *time.Time `json:"result_time,omitempty"`
	TTLSec     *int       `json:"ttl_sec,omitempty"`
	Stale      *bool      `json:"stale,omitempty"`

	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`
	Altitude  *float64 `json:"altitude,omitempty"`

	CourseDeg *float64 `json:"course_deg,omitempty"`
	SpeedMps  *float64 `json:"speed_mps,omitempty"`

	Viewshed json.RawMessage `json:"viewshed,omitempty"`
	Source   string          `json:"source,omitempty"`

	// Optional TAK / source-scoped provenance & bounded freshness fields.
	ContactType          string     `json:"contact_type,omitempty"`
	CoTType              string     `json:"cot_type,omitempty"`
	ProvenanceNetwork    string     `json:"provenance_network,omitempty"`
	ProvenanceSource     string     `json:"provenance_source,omitempty"`
	ProvenanceExternalID string     `json:"provenance_external_id,omitempty"`
	TimeObserved         *time.Time `json:"time_observed,omitempty"`
	TimeReceived         *time.Time `json:"time_received,omitempty"`
	TimeExpires          *time.Time `json:"time_expires,omitempty"`
	UncertaintyM         *float64   `json:"uncertainty_m,omitempty"`
	VerticalUncertaintyM *float64   `json:"vertical_uncertainty_m,omitempty"`
	FeedStatus           string     `json:"feed_status,omitempty"`
	TrackSpeedMps        *float64   `json:"track_speed_mps,omitempty"`
}

var (
	_ message.Payload          = (*ContactSnapshot)(nil)
	_ message.IndexingProfiler = (*ContactSnapshot)(nil)
	_ graph.Graphable          = (*ContactSnapshot)(nil)
)

// NewContactSnapshot constructs a validated ContactSnapshot carrying required
// local-authority identity and contact category fields, with optional fields
// left unset until genuinely measured.
func NewContactSnapshot(org, platform, provider, externalID, category string) (*ContactSnapshot, error) {
	if _, err := ContactEntityID(org, platform, provider, externalID); err != nil {
		return nil, err
	}
	if !IsValidCategory(category) {
		return nil, fmt.Errorf("copvocab: invalid contact category %q", category)
	}
	normProvider, err := NormalizeProviderSlug(provider)
	if err != nil {
		return nil, err
	}
	return &ContactSnapshot{
		Org:        org,
		Platform:   platform,
		Provider:   normProvider,
		ExternalID: externalID,
		Category:   category,
	}, nil
}

// NewTAKContactSnapshot constructs a validated ContactSnapshot for a TAK contact
// with local-authority identity `<org>.<platform>.situational.cop.contact.<server-slug>-<16hex>`,
// `cop.provenance.network` and `cop.provenance.source` set to `"tak:<server-slug>"`,
// lossless raw CoT UID in `cop.provenance.external-id`, and `cop.contact.type`
// (`"responder"` or `"marker"`).
func NewTAKContactSnapshot(org, platform, serverSlug, rawUID, contactType, cotType string) (*ContactSnapshot, error) {
	if _, err := ContactEntityID(org, platform, serverSlug, rawUID); err != nil {
		return nil, err
	}
	if !IsValidContactType(contactType) {
		return nil, fmt.Errorf("copvocab: invalid contact type %q", contactType)
	}
	normSlug, err := NormalizeProviderSlug(serverSlug)
	if err != nil {
		return nil, err
	}
	prov := "tak:" + normSlug
	return &ContactSnapshot{
		Org:                  org,
		Platform:             platform,
		Provider:             normSlug,
		ExternalID:           rawUID,
		ContactType:          contactType,
		CoTType:              strings.TrimSpace(cotType),
		ProvenanceNetwork:    prov,
		ProvenanceSource:     prov,
		ProvenanceExternalID: rawUID,
		Source:               "bbops-tak-ingest",
	}, nil
}

// Schema implements message.Payload.
func (s *ContactSnapshot) Schema() message.Type {
	return ContactPayloadType
}

// IndexingProfile implements message.IndexingProfiler so Graphable extraction
// and PayloadRegistry both stamp `entity.indexing.profile = "signal"`.
func (s *ContactSnapshot) IndexingProfile() string {
	return vocabulary.IndexingProfileSignal
}

// Validate checks local-authority entity identity, closed category enum,
// paired WGS-84 coordinates, finite non-negative kinematics/TTL bounds,
// non-zero timestamps when supplied, and GeoJSON CRS84 viewshed geometry.
func (s *ContactSnapshot) Validate() error {
	if s == nil {
		return errors.New("copvocab: nil contact snapshot")
	}
	if _, err := ContactEntityID(s.Org, s.Platform, s.Provider, s.ExternalID); err != nil {
		return err
	}
	if s.Category == "" && s.ContactType == "" {
		return fmt.Errorf("copvocab: invalid category %q", s.Category)
	}
	if s.Category != "" && !IsValidCategory(s.Category) {
		return fmt.Errorf("copvocab: invalid category %q", s.Category)
	}
	if s.ContactType != "" && !IsValidContactType(s.ContactType) {
		return fmt.Errorf("copvocab: invalid contact type %q", s.ContactType)
	}
	if s.FeedStatus != "" && !IsValidFeedStatus(s.FeedStatus) {
		return fmt.Errorf("copvocab: invalid feed status %q", s.FeedStatus)
	}
	if s.ObservedAt != nil && s.ObservedAt.IsZero() {
		return errors.New("copvocab: observed_at is zero time; omit when unknown")
	}
	if s.ResultTime != nil && s.ResultTime.IsZero() {
		return errors.New("copvocab: result_time is zero time; omit when unknown")
	}
	if s.TimeObserved != nil && s.TimeObserved.IsZero() {
		return errors.New("copvocab: time_observed is zero time; omit when unknown")
	}
	if s.TimeReceived != nil && s.TimeReceived.IsZero() {
		return errors.New("copvocab: time_received is zero time; omit when unknown")
	}
	if s.TimeExpires != nil && s.TimeExpires.IsZero() {
		return errors.New("copvocab: time_expires is zero time; omit when unknown")
	}
	if s.TTLSec != nil && *s.TTLSec < 0 {
		return fmt.Errorf("copvocab: ttl_sec %d must be non-negative", *s.TTLSec)
	}

	if (s.Latitude == nil) != (s.Longitude == nil) {
		return errors.New("copvocab: latitude and longitude must both be present or both omitted")
	}
	if s.Latitude != nil {
		lat := *s.Latitude
		lon := *s.Longitude
		if !isFinite(lat) || lat < -90 || lat > 90 {
			return fmt.Errorf("copvocab: latitude %v out of [-90, 90]", lat)
		}
		if !isFinite(lon) || lon < -180 || lon > 180 {
			return fmt.Errorf("copvocab: longitude %v out of [-180, 180]", lon)
		}
	}
	if s.Altitude != nil {
		if s.Latitude == nil {
			return errors.New("copvocab: altitude requires latitude and longitude")
		}
		if !isFinite(*s.Altitude) {
			return fmt.Errorf("copvocab: non-finite altitude %v", *s.Altitude)
		}
	}
	if s.UncertaintyM != nil {
		if s.Latitude == nil {
			return errors.New("copvocab: uncertainty_m requires latitude and longitude")
		}
		if !isFinite(*s.UncertaintyM) || *s.UncertaintyM < 0 {
			return fmt.Errorf("copvocab: uncertainty_m %v must be finite and non-negative", *s.UncertaintyM)
		}
	}
	if s.VerticalUncertaintyM != nil {
		if s.Latitude == nil {
			return errors.New("copvocab: vertical_uncertainty_m requires latitude and longitude")
		}
		if !isFinite(*s.VerticalUncertaintyM) || *s.VerticalUncertaintyM < 0 {
			return fmt.Errorf("copvocab: vertical_uncertainty_m %v must be finite and non-negative", *s.VerticalUncertaintyM)
		}
	}
	if s.CourseDeg != nil {
		if !isFinite(*s.CourseDeg) || *s.CourseDeg < 0 || *s.CourseDeg > 360 {
			return fmt.Errorf("copvocab: course_deg %v out of [0, 360]", *s.CourseDeg)
		}
	}
	if s.SpeedMps != nil {
		if !isFinite(*s.SpeedMps) || *s.SpeedMps < 0 {
			return fmt.Errorf("copvocab: speed_mps %v must be finite and non-negative", *s.SpeedMps)
		}
	}
	if s.TrackSpeedMps != nil {
		if !isFinite(*s.TrackSpeedMps) || *s.TrackSpeedMps < 0 {
			return fmt.Errorf("copvocab: track_speed_mps %v must be finite and non-negative", *s.TrackSpeedMps)
		}
	}
	if len(bytes.TrimSpace(s.Viewshed)) > 0 && !bytes.Equal(bytes.TrimSpace(s.Viewshed), []byte("null")) {
		if _, err := ValidateViewshedJSON(s.Viewshed); err != nil {
			return err
		}
	}
	return nil
}

// MarshalJSON implements json.Marshaler for message.Payload.
func (s *ContactSnapshot) MarshalJSON() ([]byte, error) {
	type alias ContactSnapshot
	return json.Marshal((*alias)(s))
}

// UnmarshalJSON implements json.Unmarshaler for message.Payload.
func (s *ContactSnapshot) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("copvocab: null contact snapshot")
	}
	type alias ContactSnapshot
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(decoded.Viewshed), []byte("null")) {
		decoded.Viewshed = nil
	}
	*s = ContactSnapshot(decoded)
	return nil
}

// EntityID implements graph.Graphable, returning
// `<org>.<platform>.situational.cop.contact.<slug>` or empty string if invalid.
func (s *ContactSnapshot) EntityID() string {
	if s == nil {
		return ""
	}
	id, err := ContactEntityID(s.Org, s.Platform, s.Provider, s.ExternalID)
	if err != nil {
		return ""
	}
	return id
}

// Triples implements graph.Graphable, emitting required contact predicates plus
// only supplied optional measurements in deterministic order without stamping
// reserved graph.SourceIndexingProfile. Measured zeros are preserved verbatim;
// absent optional fields are omitted.
func (s *ContactSnapshot) Triples() []message.Triple {
	if err := s.Validate(); err != nil {
		return nil
	}
	entityID := s.EntityID()
	if entityID == "" {
		return nil
	}
	normProvider, err := NormalizeProviderSlug(s.Provider)
	if err != nil {
		return nil
	}

	tripleSource := strings.TrimSpace(s.Source)
	if tripleSource == "" {
		tripleSource = TripleSource
	}

	// SemEngine graph-ingest replaces a (predicate, source) triple set only when
	// the arriving Timestamp is not older than the stored set. For TAK contacts,
	// stamp triple write Timestamps with host receipt time (TimeReceived) ahead
	// of raw CoT @time (TimeObserved) so clock-corrected or expired-incumbent
	// updates carrying an older raw @time (and subsequent status republishes)
	// apply cleanly while raw @time stays verbatim in cop.time.observed.
	ts := time.Unix(0, 0).UTC()
	switch {
	case s.ObservedAt != nil && !s.ObservedAt.IsZero():
		ts = s.ObservedAt.UTC()
	case s.TimeReceived != nil && !s.TimeReceived.IsZero():
		ts = s.TimeReceived.UTC()
	case s.TimeObserved != nil && !s.TimeObserved.IsZero():
		ts = s.TimeObserved.UTC()
	case s.ResultTime != nil && !s.ResultTime.IsZero():
		ts = s.ResultTime.UTC()
	}

	title := strings.TrimSpace(s.Title)
	if title == "" {
		title = strings.TrimSpace(s.ExternalID)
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

	triples := make([]message.Triple, 0, 20)
	if s.Category != "" {
		triples = append(triples, makeTriple(PredicateContactCategory, s.Category))
	}
	if s.ContactType != "" {
		triples = append(triples, makeTriple(PredicateContactType, s.ContactType))
	}
	if cotType := strings.TrimSpace(s.CoTType); cotType != "" {
		triples = append(triples, makeTriple(PredicateContactCoTType, cotType))
	}
	if net := strings.TrimSpace(s.ProvenanceNetwork); net != "" {
		triples = append(triples, makeTriple(PredicateProvenanceNetwork, net))
	}
	if src := strings.TrimSpace(s.ProvenanceSource); src != "" {
		triples = append(triples, makeTriple(PredicateProvenanceSource, src))
	}
	if extID := s.ProvenanceExternalID; extID != "" {
		triples = append(triples, makeTriple(PredicateProvenanceExternalID, extID))
	}
	if s.ObservedAt != nil {
		triples = append(triples, makeTriple(PredicateSourceObservedAt, s.ObservedAt.UTC().Format(time.RFC3339Nano)))
	}
	if s.ResultTime != nil {
		triples = append(triples, makeTriple(PredicateSourceResultTime, s.ResultTime.UTC().Format(time.RFC3339Nano)))
	}
	if s.TTLSec != nil {
		triples = append(triples, makeTriple(PredicateSourceTTLSec, *s.TTLSec))
	}
	if s.Stale != nil {
		triples = append(triples, makeTriple(PredicateSourceStale, *s.Stale))
	}
	if s.Category != "" {
		triples = append(triples,
			makeTriple(PredicateSourceProvider, normProvider),
			makeTriple(PredicateSourceExternalID, s.ExternalID),
		)
	}
	if uri := strings.TrimSpace(s.SourceURI); uri != "" {
		triples = append(triples, makeTriple(PredicateSourceURI, uri))
	}
	if s.TimeObserved != nil {
		triples = append(triples, makeTriple(PredicateTimeObserved, s.TimeObserved.UTC().Format(time.RFC3339Nano)))
	}
	if s.TimeReceived != nil {
		triples = append(triples, makeTriple(PredicateTimeReceived, s.TimeReceived.UTC().Format(time.RFC3339Nano)))
	}
	if s.TimeExpires != nil {
		triples = append(triples, makeTriple(PredicateTimeExpires, s.TimeExpires.UTC().Format(time.RFC3339Nano)))
	}
	if s.FeedStatus != "" {
		triples = append(triples, makeTriple(PredicateFeedStatus, s.FeedStatus))
	}
	if s.CourseDeg != nil {
		triples = append(triples, makeTriple(PredicateKinematicsCourse, *s.CourseDeg))
	}
	if s.SpeedMps != nil {
		triples = append(triples, makeTriple(PredicateKinematicsSpeedMps, *s.SpeedMps))
	}
	if s.TrackSpeedMps != nil {
		triples = append(triples, makeTriple(PredicateKinematicsSpeedMPS, *s.TrackSpeedMps))
	}
	if len(bytes.TrimSpace(s.Viewshed)) > 0 && !bytes.Equal(bytes.TrimSpace(s.Viewshed), []byte("null")) {
		if parsed, vErr := ValidateViewshedJSON(s.Viewshed); vErr == nil {
			triples = append(triples, makeTriple(PredicateSensorViewshed, parsed))
		}
	}
	if s.Latitude != nil && s.Longitude != nil {
		triples = append(triples,
			makeTriple(vocabulary.GeoLocationLatitude, *s.Latitude),
			makeTriple(vocabulary.GeoLocationLongitude, *s.Longitude),
		)
		if s.Altitude != nil {
			triples = append(triples, makeTriple(vocabulary.GeoLocationAltitude, *s.Altitude))
		}
		if s.UncertaintyM != nil {
			triples = append(triples, makeTriple(PredicateLocationUncertaintyM, *s.UncertaintyM))
		}
		if s.VerticalUncertaintyM != nil {
			triples = append(triples, makeTriple(PredicateLocationVerticalUncertaintyM, *s.VerticalUncertaintyM))
		}
	}
	triples = append(triples, makeTriple(vocabulary.DCTermsTitle, title))
	return triples
}

// ValidateViewshedJSON validates a GeoJSON Geometry object (`Point`,
// `LineString`, `Polygon`, `MultiPoint`, `MultiLineString`, `MultiPolygon`)
// carrying finite CRS84 `[lon, lat]` or `[lon, lat, alt]` coordinates and
// returns a normalized native map suitable for Triple.Object JSON storage.
func ValidateViewshedJSON(raw []byte) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("copvocab: empty viewshed geometry")
	}
	if len(trimmed) > maxViewshedBytes {
		return nil, fmt.Errorf("copvocab: viewshed geometry exceeds %d bytes", maxViewshedBytes)
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("copvocab: invalid viewshed JSON: %w", err)
	}
	if obj == nil {
		return nil, errors.New("copvocab: null viewshed geometry")
	}
	geomType, ok := obj["type"].(string)
	if !ok {
		return nil, errors.New("copvocab: viewshed missing string type")
	}
	coords, hasCoords := obj["coordinates"]
	if !hasCoords {
		return nil, fmt.Errorf("copvocab: viewshed %q missing coordinates", geomType)
	}
	switch geomType {
	case "Point":
		if err := validateGeoJSONPosition(coords); err != nil {
			return nil, err
		}
	case "LineString", "MultiPoint":
		if err := validateGeoJSONPositionList(coords, 1); err != nil {
			return nil, err
		}
	case "Polygon", "MultiLineString":
		minRing := 1
		if geomType == "Polygon" {
			minRing = 4
		}
		if err := validateGeoJSONRingList(coords, minRing); err != nil {
			return nil, err
		}
	case "MultiPolygon":
		polys, ok := coords.([]any)
		if !ok || len(polys) == 0 {
			return nil, errors.New("copvocab: MultiPolygon requires non-empty polygon array")
		}
		for i, poly := range polys {
			if err := validateGeoJSONRingList(poly, 4); err != nil {
				return nil, fmt.Errorf("copvocab: MultiPolygon[%d]: %w", i, err)
			}
		}
	default:
		return nil, fmt.Errorf("copvocab: unsupported viewshed geometry type %q", geomType)
	}
	return obj, nil
}

func validateGeoJSONPosition(raw any) error {
	pos, ok := raw.([]any)
	if !ok || (len(pos) != 2 && len(pos) != 3) {
		return errors.New("copvocab: GeoJSON position must be [lon, lat] or [lon, lat, alt]")
	}
	lon, okLon := pos[0].(float64)
	lat, okLat := pos[1].(float64)
	if !okLon || !okLat || !isFinite(lon) || !isFinite(lat) {
		return errors.New("copvocab: GeoJSON position requires finite numeric lon/lat")
	}
	if lon < -180 || lon > 180 || lat < -90 || lat > 90 {
		return fmt.Errorf("copvocab: GeoJSON CRS84 position [%v, %v] out of bounds", lon, lat)
	}
	if len(pos) == 3 {
		alt, okAlt := pos[2].(float64)
		if !okAlt || !isFinite(alt) {
			return errors.New("copvocab: GeoJSON position altitude must be finite numeric")
		}
	}
	return nil
}

func validateGeoJSONPositionList(raw any, minLen int) error {
	list, ok := raw.([]any)
	if !ok || len(list) < minLen {
		return fmt.Errorf("copvocab: GeoJSON coordinate list requires at least %d positions", minLen)
	}
	for i, elem := range list {
		if err := validateGeoJSONPosition(elem); err != nil {
			return fmt.Errorf("position[%d]: %w", i, err)
		}
	}
	return nil
}

func validateGeoJSONRingList(raw any, minPositions int) error {
	rings, ok := raw.([]any)
	if !ok || len(rings) == 0 {
		return errors.New("copvocab: GeoJSON ring list must be non-empty")
	}
	for i, ring := range rings {
		if err := validateGeoJSONPositionList(ring, minPositions); err != nil {
			return fmt.Errorf("ring[%d]: %w", i, err)
		}
	}
	return nil
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// RegisterPayloads registers the `cop.contact.v1` ContactSnapshot and
// `cop.annotation.v1` AnnotationSnapshot payloads with `IndexingProfileSignal`
// ("signal") so `processor/graph-ingest` stamps `entity.indexing.profile = "signal"`
// at entity birth.
func RegisterPayloads(reg *payloadregistry.Registry) error {
	if reg == nil {
		return errors.New("copvocab: nil payload registry")
	}
	if err := reg.Register(&payloadregistry.Registration{
		Factory:         func() any { return &ContactSnapshot{} },
		Domain:          PayloadDomain,
		Category:        PayloadCategory,
		Version:         PayloadVersion,
		Description:     "Honest-presence external COP contact live SKG snapshot",
		IndexingProfile: vocabulary.IndexingProfileSignal,
	}); err != nil {
		return err
	}
	return reg.Register(&payloadregistry.Registration{
		Factory:         func() any { return &AnnotationSnapshot{} },
		Domain:          PayloadDomain,
		Category:        AnnotationPayloadCategory,
		Version:         PayloadVersion,
		Description:     "Tactical geo-whiteboard COP annotation SKG snapshot",
		IndexingProfile: vocabulary.IndexingProfileSignal,
	})
}
