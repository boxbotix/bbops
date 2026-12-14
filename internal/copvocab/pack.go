// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

// Package copvocab defines the bbops multi-source COP consumer vocabulary pack,
// ADR-102/104 local-authority 6-part contact entity identity minting, and
// honest-presence Graphable contact snapshot payload registered with SemEngine.
package copvocab

import (
	"bytes"
	_ "embed"
	"fmt"
	"sync"

	"github.com/c360studio/semengine/pkg/projection"
	semtypes "github.com/c360studio/semengine/pkg/types"
	"github.com/c360studio/semengine/vocabulary"
)

//go:embed cop_pack.json
var embeddedPackJSON []byte

const (
	// PackName is the declarative vocabulary pack identifier registered with SemEngine.
	PackName = "bbops-cop"

	// EntityTypeContact is the canonical <domain>.<type> key for external COP contacts.
	EntityTypeContact = "cop.contact"
	// EntityTypeAnnotation is the canonical <domain>.<type> key for tactical geo-whiteboard annotations.
	EntityTypeAnnotation = "cop.annotation"

	// PredicateContactCategory records the external contact category string.
	PredicateContactCategory = "cop.contact.category"

	// PredicateSourceObservedAt records sosa:phenomenonTime (RFC3339 UTC).
	PredicateSourceObservedAt = "cop.source.observedat"
	// PredicateSourceResultTime records sosa:resultTime (RFC3339 UTC).
	PredicateSourceResultTime = "cop.source.resulttime"
	// PredicateSourceTTLSec records freshness time-to-live in seconds.
	PredicateSourceTTLSec = "cop.source.ttlsec"
	// PredicateSourceStale records explicit staleness boolean status.
	PredicateSourceStale = "cop.source.stale"
	// PredicateSourceProvider records the feed provider identifier.
	PredicateSourceProvider = "cop.source.provider"
	// PredicateSourceExternalID records the raw upstream external identifier (CS API uid, ICAO hex, MMSI).
	PredicateSourceExternalID = "cop.source.externalid"
	// PredicateSourceURI records the credential-scrubbed upstream URI or pack reference.
	PredicateSourceURI = "cop.source.uri"

	// PredicateKinematicsCourse records contact course over ground in degrees [0, 360].
	PredicateKinematicsCourse = "cop.kinematics.course"
	// PredicateKinematicsSpeedMps records contact groundspeed in meters per second.
	PredicateKinematicsSpeedMps = "cop.kinematics.speedmps"

	// PredicateSensorViewshed records a GeoJSON viewing-frustum, viewing-sector, or area geometry.
	PredicateSensorViewshed = "cop.sensor.viewshed"

	// PredicateContactType records external contact classification ("responder" or "marker").
	PredicateContactType = "cop.contact.type"
	// PredicateContactCoTType records the raw Cursor on Target @type atom string.
	PredicateContactCoTType = "cop.contact.cot-type"
	// PredicateProvenanceNetwork records the originating external network (e.g. "tak:<server-slug>").
	PredicateProvenanceNetwork = "cop.provenance.network"
	// PredicateProvenanceSource records the originating external source (e.g. "tak:<server-slug>").
	PredicateProvenanceSource = "cop.provenance.source"
	// PredicateProvenanceExternalID records the lossless raw external UID (e.g. raw CoT uid).
	PredicateProvenanceExternalID = "cop.provenance.external-id"
	// PredicateTimeObserved records raw source observation time (RFC3339 UTC).
	PredicateTimeObserved = "cop.time.observed"
	// PredicateTimeReceived records host arrival receipt time (RFC3339 UTC).
	PredicateTimeReceived = "cop.time.received"
	// PredicateTimeExpires records computed contact freshness expiry time (RFC3339 UTC).
	PredicateTimeExpires = "cop.time.expires"
	// PredicateLocationUncertaintyM records horizontal 1-sigma circular error in meters.
	PredicateLocationUncertaintyM = "cop.location.uncertainty-m"
	// PredicateLocationVerticalUncertaintyM records vertical 1-sigma linear error in meters.
	PredicateLocationVerticalUncertaintyM = "cop.location.vertical-uncertainty-m"
	// PredicateFeedStatus records contact feed freshness status ("live", "stale", "degraded", "disconnected", "unknown").
	PredicateFeedStatus = "cop.feed.status"
	// PredicateKinematicsSpeedMPS records contact groundspeed in meters per second (lower-kebab COP track form).
	PredicateKinematicsSpeedMPS = "cop.kinematics.speed-mps"

	// PredicateAnnotationKind records the tactical whiteboard annotation geometry kind.
	PredicateAnnotationKind = "cop.annotation.kind"
	// PredicateAnnotationRole records an optional tactical role (geofence, roz, route, pin, range-bearing).
	PredicateAnnotationRole = "cop.annotation.role"
	// PredicateAnnotationGeometry records the bounded GeoJSON CRS84 geometry object.
	PredicateAnnotationGeometry = "cop.annotation.geometry"
	// PredicateAnnotationAuthor records the originating actor class (operator, mcp, copilot).
	PredicateAnnotationAuthor = "cop.annotation.author"
	// PredicateAnnotationNotes records optional bounded plain-text notes.
	PredicateAnnotationNotes = "cop.annotation.notes"
	// PredicateAnnotationCreatedAt records the RFC3339 UTC creation timestamp.
	PredicateAnnotationCreatedAt = "cop.annotation.createdat"
	// PredicateAnnotationUpdatedAt records the RFC3339 UTC last-update timestamp.
	PredicateAnnotationUpdatedAt = "cop.annotation.updatedat"
	// PredicateAnnotationRangeM records the computed geodesic length/range in meters.
	PredicateAnnotationRangeM = "cop.annotation.rangem"
	// PredicateAnnotationBearingDeg records the computed initial true bearing in degrees [0, 360).
	PredicateAnnotationBearingDeg = "cop.annotation.bearingdeg"
)

const (
	// AnnotationKindPolygon identifies a closed boundary polygon (geofence/ROZ).
	AnnotationKindPolygon = "polygon"
	// AnnotationKindPolyline identifies a multi-vertex route polyline.
	AnnotationKindPolyline = "polyline"
	// AnnotationKindPin identifies a single point-of-interest pin.
	AnnotationKindPin = "pin"
	// AnnotationKindMeasure identifies a two-point range/bearing measurement arrow.
	AnnotationKindMeasure = "measure"

	// AnnotationAuthorOperator identifies an annotation authored directly by the GCS operator.
	AnnotationAuthorOperator = "operator"
	// AnnotationAuthorMCP identifies an annotation created via the MCP draw_annotation tool.
	AnnotationAuthorMCP = "mcp"
	// AnnotationAuthorCopilot identifies an annotation created via the Copilot broker.
	AnnotationAuthorCopilot = "copilot"
)

const (
	// ContactTypeResponder identifies a recognized tactical responder PLI contact.
	ContactTypeResponder = "responder"
	// ContactTypeMarker identifies a generic or point-marker contact.
	ContactTypeMarker = "marker"

	// FeedStatusLive indicates a timely, unexpired observation.
	FeedStatusLive = "live"
	// FeedStatusStale indicates an expired observation (now >= expires).
	FeedStatusStale = "stale"
	// FeedStatusDegraded indicates a clock-skewed observation clamped before expiry.
	FeedStatusDegraded = "degraded"
	// FeedStatusDisconnected indicates a disconnected feed.
	FeedStatusDisconnected = "disconnected"
	// FeedStatusUnknown indicates an unknown feed status.
	FeedStatusUnknown = "unknown"
)

const (
	// CategoryCSAPISystem identifies an OGC API - Connected Systems system/platform contact.
	CategoryCSAPISystem = "csapi-system"
	// CategoryAirTraffic identifies an ADS-B or airspace traffic contact.
	CategoryAirTraffic = "air-traffic"
	// CategoryMaritimeAIS identifies a maritime AIS vessel contact.
	CategoryMaritimeAIS = "maritime-ais"
	// CategoryWeatherCell identifies a weather advisory or storm cell contact.
	CategoryWeatherCell = "weather-cell"
	// CategoryGeofence identifies a geofence or airspace/operational zone polygon.
	CategoryGeofence = "geofence"
	// CategoryCameraSensor identifies an optical/camera sensor or KLV footprint contact.
	CategoryCameraSensor = "camera-sensor"
	// CategoryInfrastructure identifies a static ground/maritime infrastructure contact.
	CategoryInfrastructure = "infrastructure"
)

// ContactDomainDelegation declares bbops's local-authority entity-ID minting
// delegation for SemEngine ADR-102 corpus auditing (shared with #20/#21).
var ContactDomainDelegation = semtypes.EntityDomainDelegation{
	Producer: "bbops",
	Domain:   "cop",
	Type:     "contact",
}

// AnnotationDomainDelegation declares bbops's local-authority entity-ID minting
// delegation for tactical geo-whiteboard annotations in ENTITY_STATES.
var AnnotationDomainDelegation = semtypes.EntityDomainDelegation{
	Producer: "bbops",
	Domain:   "cop",
	Type:     "annotation",
}

// AnnotationPredicates returns a fresh copy of the 9 canonical cop.annotation.*
// predicates in deterministic order.
func AnnotationPredicates() []string {
	return []string{
		PredicateAnnotationKind,
		PredicateAnnotationRole,
		PredicateAnnotationGeometry,
		PredicateAnnotationAuthor,
		PredicateAnnotationNotes,
		PredicateAnnotationCreatedAt,
		PredicateAnnotationUpdatedAt,
		PredicateAnnotationRangeM,
		PredicateAnnotationBearingDeg,
	}
}

// COPPredicates returns a fresh copy of all 32 canonical cop.* predicates in
// deterministic order.
func COPPredicates() []string {
	preds := []string{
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
		PredicateContactType,
		PredicateContactCoTType,
		PredicateProvenanceNetwork,
		PredicateProvenanceSource,
		PredicateProvenanceExternalID,
		PredicateTimeObserved,
		PredicateTimeReceived,
		PredicateTimeExpires,
		PredicateLocationUncertaintyM,
		PredicateLocationVerticalUncertaintyM,
		PredicateFeedStatus,
		PredicateKinematicsSpeedMPS,
	}
	return append(preds, AnnotationPredicates()...)
}

// AnnotationProjectionContract returns the SemEngine projection.Contract
// covering local-authority tactical geo-whiteboard annotations so host runtimes
// can execute revision-fenced ReadAuthoritative and Delete mutations.
func AnnotationProjectionContract(org, platform string) projection.Contract {
	return projection.Contract{
		Name:            "bbops-cop-annotation",
		MessageType:     AnnotationPayloadType,
		EntityPattern:   org + "." + platform + "." + contactSystemSegment + "." + contactDomainSegment + "." + annotationTypeSegment + ".*",
		BirthPredicates: []string{PredicateAnnotationKind},
		IndexingProfile: vocabulary.IndexingProfileSignal,
	}
}

// ContactProjectionContract returns the SemEngine projection.Contract covering
// local-authority COP contacts so host runtimes can wire a revision-fenced
// projection.MutationClient (for ReadAuthoritative and Delete eviction).
func ContactProjectionContract(org, platform string) projection.Contract {
	return projection.Contract{
		Name:            "bbops-cop-contact",
		MessageType:     ContactPayloadType,
		EntityPattern:   org + "." + platform + "." + contactSystemSegment + "." + contactDomainSegment + "." + contactTypeSegment + ".*",
		BirthPredicates: []string{PredicateProvenanceNetwork},
		IndexingProfile: vocabulary.IndexingProfileSignal,
	}
}

// LoadPack parses and validates the embedded cop_pack.json without mutating
// global SemEngine vocabulary registries.
func LoadPack() (vocabulary.PackSpec, error) {
	return loadPackBytes(embeddedPackJSON)
}

func loadPackBytes(raw []byte) (vocabulary.PackSpec, error) {
	pack, err := vocabulary.LoadPackJSON(bytes.NewReader(raw))
	if err != nil {
		return vocabulary.PackSpec{}, fmt.Errorf("copvocab: %w", err)
	}
	if err := pack.Validate(); err != nil {
		return vocabulary.PackSpec{}, fmt.Errorf("copvocab: validate pack %q: %w", pack.Name, err)
	}
	return pack, nil
}

var (
	registerOnce sync.Once
	registerErr  error
)

// Register loads and atomically registers the bbops-cop vocabulary pack into
// SemEngine's process-global vocabulary registry once.
func Register() error {
	registerOnce.Do(func() {
		pack, err := LoadPack()
		if err != nil {
			registerErr = err
			return
		}
		if err := vocabulary.RegisterPack(pack); err != nil {
			registerErr = fmt.Errorf("copvocab: register pack %q: %w", pack.Name, err)
		}
	})
	return registerErr
}

// IsValidCategory reports whether v is one of the 7 canonical COP contact categories.
func IsValidCategory(v string) bool {
	switch v {
	case CategoryCSAPISystem,
		CategoryAirTraffic,
		CategoryMaritimeAIS,
		CategoryWeatherCell,
		CategoryGeofence,
		CategoryCameraSensor,
		CategoryInfrastructure:
		return true
	default:
		return false
	}
}

// IsValidContactType reports whether v is a canonical COP contact type ("responder" or "marker").
func IsValidContactType(v string) bool {
	return v == ContactTypeResponder || v == ContactTypeMarker
}

// IsValidFeedStatus reports whether v is a canonical COP feed freshness status.
func IsValidFeedStatus(v string) bool {
	switch v {
	case FeedStatusLive,
		FeedStatusStale,
		FeedStatusDegraded,
		FeedStatusDisconnected,
		FeedStatusUnknown:
		return true
	default:
		return false
	}
}

// IsValidAnnotationKind reports whether v is one of the 4 canonical tactical
// geo-whiteboard annotation kinds (polygon, polyline, pin, measure).
func IsValidAnnotationKind(v string) bool {
	switch v {
	case AnnotationKindPolygon,
		AnnotationKindPolyline,
		AnnotationKindPin,
		AnnotationKindMeasure:
		return true
	default:
		return false
	}
}

// IsValidAnnotationAuthor reports whether v is a canonical annotation author class.
func IsValidAnnotationAuthor(v string) bool {
	switch v {
	case AnnotationAuthorOperator,
		AnnotationAuthorMCP,
		AnnotationAuthorCopilot:
		return true
	default:
		return false
	}
}
