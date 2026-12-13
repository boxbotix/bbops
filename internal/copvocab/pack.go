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

// COPPredicates returns a fresh copy of all 11 canonical cop.* predicates in
// deterministic order.
func COPPredicates() []string {
	return []string{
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
