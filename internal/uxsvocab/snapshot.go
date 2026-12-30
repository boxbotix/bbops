package uxsvocab

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"time"

	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/vocabulary"
)

const (
	// PayloadDomain is the message.Type domain for UXS vehicle SKG snapshots.
	PayloadDomain = "uxs"
	// PayloadCategory is the message.Type category for UXS vehicle SKG snapshots.
	PayloadCategory = "vehicle"
	// PayloadVersion is the message.Type schema version for UXS vehicle SKG snapshots.
	PayloadVersion = "v1"
	// TripleSource identifies bbops's MAVLink SKG adapter as the triple producer.
	TripleSource = "bbops-mavlink-ingest"
)

// VehiclePayloadType is the canonical `uxs.vehicle.v1` message schema registered
// in SemEngine's PayloadRegistry.
var VehiclePayloadType = message.Type{
	Domain:   PayloadDomain,
	Category: PayloadCategory,
	Version:  PayloadVersion,
}

// HealthFlags holds the 4 structured boolean flags unpacked from bits [19:16]
// of the bbstack 0xB1 HEARTBEAT.custom_mode word. Stored directly as a native
// struct in Triple.Object (`D2 Option A`) so WS #2 (ENTITY_STATES) and GraphQL
// serialize structured JSON objects without double-encoding.
type HealthFlags struct {
	ClockSyncLocked       bool `json:"clock_sync_locked"`
	TeleopDeadmanClamped  bool `json:"teleop_deadman_clamped"`
	CRSFLinkHealthy       bool `json:"crsf_link_healthy"`
	CompanionTrunkHealthy bool `json:"companion_trunk_healthy"`
}

// VehicleSnapshot is the constant-predicate Graphable SKG entity payload for a
// controllable UXS vehicle. Every snapshot emits the exact same 26 producer
// predicates so `processor/graph-index` skips PREDICATE_INDEX rewrites after
// initial entity birth, while `processor/graph-ingest` stamps
// `entity.indexing.profile = "signal"` from the payload registration.
type VehicleSnapshot struct {
	Org      string `json:"org"`
	Platform string `json:"platform"`
	SysID    uint8  `json:"sysid"`
	Endpoint string `json:"endpoint,omitempty"`
	Title    string `json:"title"`

	Domain        string `json:"domain"`
	Authority     string `json:"authority"`
	CompanionMode string `json:"companion_mode"`
	LinkTier      string `json:"link_tier"`

	Armed       bool        `json:"armed"`
	Flags       HealthFlags `json:"flags"`
	Failsafes   int         `json:"failsafes"`
	CRCErrors   int         `json:"crc_errors"`
	LoopDtUs    int         `json:"loop_dt_us"`
	MaxLoopDtUs int         `json:"max_loop_dt_us"`
	RTTUs       int         `json:"rtt_us"`

	Quaternion [4]float64 `json:"quaternion"`
	BodyRates  [3]float64 `json:"body_rates"`
	NED        [3]float64 `json:"ned"`
	Vx         float64    `json:"vx"`
	Vy         float64    `json:"vy"`
	Vz         float64    `json:"vz"`
	HeadingDeg float64    `json:"heading_deg"`

	MissionState      string `json:"mission_state,omitempty"`
	MissionSeq        int    `json:"mission_seq"`
	MissionTotal      int    `json:"mission_total"`
	MissionReachedSeq int    `json:"mission_reached_seq"`

	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Altitude  float64 `json:"altitude"`

	ObservedAt time.Time `json:"observed_at"`

	PoseMetadata                 bool  `json:"pose_metadata,omitempty"`
	HasSysStatus                 bool  `json:"has_sys_status,omitempty"`
	HasAttitude                  bool  `json:"has_attitude,omitempty"`
	HasLocalPos                  bool  `json:"has_local_pos,omitempty"`
	HasGlobalPos                 bool  `json:"has_global_pos,omitempty"`
	HasHeading                   bool  `json:"has_heading,omitempty"`
	HasMission                   bool  `json:"has_mission,omitempty"`
	HasMissionReached            bool  `json:"has_mission_reached,omitempty"`
	HeartbeatObservedUnixNs      int64 `json:"heartbeat_observed_unix_ns,omitempty"`
	SysStatusObservedUnixNs      int64 `json:"sys_status_observed_unix_ns,omitempty"`
	AttitudeObservedUnixNs       int64 `json:"attitude_observed_unix_ns,omitempty"`
	LocalPosObservedUnixNs       int64 `json:"local_pos_observed_unix_ns,omitempty"`
	GlobalPosObservedUnixNs      int64 `json:"global_pos_observed_unix_ns,omitempty"`
	HeadingObservedUnixNs        int64 `json:"heading_observed_unix_ns,omitempty"`
	MissionObservedUnixNs        int64 `json:"mission_observed_unix_ns,omitempty"`
	MissionReachedObservedUnixNs int64 `json:"mission_reached_observed_unix_ns,omitempty"`
}

var (
	_ message.Payload          = (*VehicleSnapshot)(nil)
	_ message.IndexingProfiler = (*VehicleSnapshot)(nil)
	_ graph.Graphable          = (*VehicleSnapshot)(nil)
)

// NewVehicleSnapshot constructs a VehicleSnapshot initialized with neutral
// finite defaults (PoseMetadata=true with Has*=false indicating no #1/#31/#32/#33
// measurements yet, zero-norm quaternion [0, 0, 0, 0], zero kinematics/GPS/counters,
// disarmed mode, mcu-failsafe authority, sitl-local link tier) so snapshots
// emitted before SYS_STATUS (#1), ATTITUDE_QUATERNION (#31), LOCAL_POSITION_NED
// (#32), or GLOBAL_POSITION_INT (#33) arrive carry the full 22-predicate set
// without claiming unverified pose or MCU timing measurements.
func NewVehicleSnapshot(org, platform string, sysid uint8, domain string) (*VehicleSnapshot, error) {
	if _, err := VehicleEntityID(org, platform, sysid); err != nil {
		return nil, err
	}
	if !IsValidDomain(domain) {
		return nil, fmt.Errorf("uxsvocab: invalid vehicle domain %q", domain)
	}
	return &VehicleSnapshot{
		Org:               org,
		Platform:          platform,
		SysID:             sysid,
		Title:             defaultVehicleTitle(sysid),
		Domain:            domain,
		Authority:         AuthorityMCUFailsafe,
		CompanionMode:     ModeDisarmed,
		LinkTier:          LinkTierSITLLocal,
		MissionState:      MissionStateUnknown,
		MissionReachedSeq: MissionUnreachedSeq,
		PoseMetadata:      true,
	}, nil
}

// NewVehicleSnapshotForEndpoint constructs an endpoint-keyed VehicleSnapshot initialized
// with neutral finite defaults and canonicalized Endpoint (`<addr>:<port>`), minting
// `<org>.<platform>.robotics.uxs.vehicle.<vkey>` while keeping the constant 26-predicate set.
func NewVehicleSnapshotForEndpoint(org, platform string, peer netip.AddrPort, sysid uint8, domain string) (*VehicleSnapshot, error) {
	normPeer, err := NormalizeVehicleEndpoint(peer)
	if err != nil {
		return nil, err
	}
	if _, err := VehicleEntityIDForEndpoint(org, platform, normPeer, sysid); err != nil {
		return nil, err
	}
	if !IsValidDomain(domain) {
		return nil, fmt.Errorf("uxsvocab: invalid vehicle domain %q", domain)
	}
	return &VehicleSnapshot{
		Org:               org,
		Platform:          platform,
		SysID:             sysid,
		Endpoint:          normPeer.String(),
		Title:             defaultVehicleTitle(sysid),
		Domain:            domain,
		Authority:         AuthorityMCUFailsafe,
		CompanionMode:     ModeDisarmed,
		LinkTier:          LinkTierSITLLocal,
		MissionState:      MissionStateUnknown,
		MissionReachedSeq: MissionUnreachedSeq,
		PoseMetadata:      true,
	}, nil
}

func defaultVehicleTitle(sysid uint8) string {
	return fmt.Sprintf("UXS-%d", sysid)
}

// Schema implements message.Payload.
func (s *VehicleSnapshot) Schema() message.Type {
	return VehiclePayloadType
}

// IndexingProfile implements message.IndexingProfiler so both Graphable
// extraction and PayloadRegistry agree on the "signal" telemetry profile.
func (s *VehicleSnapshot) IndexingProfile() string {
	return vocabulary.IndexingProfileSignal
}

// Validate checks entity identity, closed enum strings, non-negative health
// counters, and finite float invariants across all kinematic and geodetic fields.
func (s *VehicleSnapshot) Validate() error {
	if s == nil {
		return errors.New("uxsvocab: nil vehicle snapshot")
	}
	if _, err := s.validatedEntityID(); err != nil {
		return err
	}
	if !IsValidDomain(s.Domain) {
		return fmt.Errorf("uxsvocab: invalid domain %q", s.Domain)
	}
	if !IsValidAuthority(s.Authority) {
		return fmt.Errorf("uxsvocab: invalid authority %q", s.Authority)
	}
	if !IsValidCompanionMode(s.CompanionMode) {
		return fmt.Errorf("uxsvocab: invalid companion mode %q", s.CompanionMode)
	}
	if !IsValidLinkTier(s.LinkTier) {
		return fmt.Errorf("uxsvocab: invalid link tier %q", s.LinkTier)
	}
	if s.Failsafes < 0 || s.CRCErrors < 0 || s.LoopDtUs < 0 || s.MaxLoopDtUs < 0 || s.RTTUs < 0 {
		return errors.New("uxsvocab: health counters and durations must be non-negative")
	}
	if s.HeartbeatObservedUnixNs < 0 ||
		s.SysStatusObservedUnixNs < 0 ||
		s.AttitudeObservedUnixNs < 0 ||
		s.LocalPosObservedUnixNs < 0 ||
		s.GlobalPosObservedUnixNs < 0 ||
		s.HeadingObservedUnixNs < 0 ||
		s.MissionObservedUnixNs < 0 ||
		s.MissionReachedObservedUnixNs < 0 {
		return errors.New("uxsvocab: domain observation timestamps must be non-negative")
	}
	if s.HasMission {
		if !IsValidMissionState(s.MissionState) {
			return fmt.Errorf("uxsvocab: invalid mission state %q", s.MissionState)
		}
	} else {
		if s.MissionState != "" && s.MissionState != MissionStateUnknown {
			return fmt.Errorf("uxsvocab: unmeasured mission state %q must be empty or %q", s.MissionState, MissionStateUnknown)
		}
		if s.MissionSeq != 0 || s.MissionTotal != 0 {
			return fmt.Errorf("uxsvocab: unmeasured mission seq/total (%d, %d) must be (0, 0)", s.MissionSeq, s.MissionTotal)
		}
	}
	if s.MissionSeq < 0 || s.MissionSeq > MaxMissionWireSeq {
		return fmt.Errorf("uxsvocab: mission_seq %d out of [0, %d]", s.MissionSeq, MaxMissionWireSeq)
	}
	if s.MissionTotal < 0 || s.MissionTotal > MaxMissionWireSeq {
		return fmt.Errorf("uxsvocab: mission_total %d out of [0, %d]", s.MissionTotal, MaxMissionWireSeq)
	}
	if s.MissionReachedSeq < MissionUnreachedSeq || s.MissionReachedSeq > MaxMissionWireSeq {
		return fmt.Errorf("uxsvocab: mission_reached_seq %d out of [%d, %d]", s.MissionReachedSeq, MissionUnreachedSeq, MaxMissionWireSeq)
	}
	if s.HasMissionReached {
		if s.MissionReachedSeq < 0 {
			return fmt.Errorf("uxsvocab: measured mission_reached_seq %d must be >= 0", s.MissionReachedSeq)
		}
	} else if s.MissionReachedSeq > 0 {
		return fmt.Errorf("uxsvocab: unmeasured mission_reached_seq %d must be %d (or zero-value 0)", s.MissionReachedSeq, MissionUnreachedSeq)
	}

	for i, v := range s.Quaternion {
		if !isFinite(v) {
			return fmt.Errorf("uxsvocab: non-finite quaternion[%d]", i)
		}
	}
	for i, v := range s.BodyRates {
		if !isFinite(v) {
			return fmt.Errorf("uxsvocab: non-finite body_rates[%d]", i)
		}
	}
	for i, v := range s.NED {
		if !isFinite(v) {
			return fmt.Errorf("uxsvocab: non-finite ned[%d]", i)
		}
	}
	namedFloats := []struct {
		name string
		val  float64
	}{
		{name: "vx", val: s.Vx},
		{name: "vy", val: s.Vy},
		{name: "vz", val: s.Vz},
		{name: "heading_deg", val: s.HeadingDeg},
		{name: "latitude", val: s.Latitude},
		{name: "longitude", val: s.Longitude},
		{name: "altitude", val: s.Altitude},
	}
	for _, f := range namedFloats {
		if !isFinite(f.val) {
			return fmt.Errorf("uxsvocab: non-finite %s", f.name)
		}
	}
	if s.HeadingDeg < 0 || s.HeadingDeg > 360 {
		return fmt.Errorf("uxsvocab: heading_deg %v out of [0, 360]", s.HeadingDeg)
	}
	if s.Latitude < -90 || s.Latitude > 90 {
		return fmt.Errorf("uxsvocab: latitude %v out of [-90, 90]", s.Latitude)
	}
	if s.Longitude < -180 || s.Longitude > 180 {
		return fmt.Errorf("uxsvocab: longitude %v out of [-180, 180]", s.Longitude)
	}
	return nil
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// MarshalJSON implements json.Marshaler for message.Payload.
func (s *VehicleSnapshot) MarshalJSON() ([]byte, error) {
	type alias VehicleSnapshot
	return json.Marshal((*alias)(s))
}

// UnmarshalJSON implements json.Unmarshaler for message.Payload, validating
// exact vector lengths and non-null numeric elements for quaternion (4),
// body_rates (3), and ned (3) before copying into fixed arrays so encoding/json
// never zero-pads, truncates, or coerces null elements to 0.
func (s *VehicleSnapshot) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("uxsvocab: null vehicle snapshot")
	}
	type alias VehicleSnapshot
	var base alias
	aux := struct {
		*alias
		Quaternion        []*float64 `json:"quaternion"`
		BodyRates         []*float64 `json:"body_rates"`
		NED               []*float64 `json:"ned"`
		MissionReachedSeq *int       `json:"mission_reached_seq"`
	}{
		alias: &base,
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	next := VehicleSnapshot(base)
	if !next.HasMission && next.MissionState == "" {
		next.MissionState = MissionStateUnknown
	}
	if aux.MissionReachedSeq != nil {
		next.MissionReachedSeq = *aux.MissionReachedSeq
	} else if !next.HasMissionReached {
		next.MissionReachedSeq = MissionUnreachedSeq
	}
	if err := copyStrictFloat64Vector("quaternion", aux.Quaternion, next.Quaternion[:]); err != nil {
		return err
	}
	if err := copyStrictFloat64Vector("body_rates", aux.BodyRates, next.BodyRates[:]); err != nil {
		return err
	}
	if err := copyStrictFloat64Vector("ned", aux.NED, next.NED[:]); err != nil {
		return err
	}
	*s = next
	return nil
}

func copyStrictFloat64Vector(name string, elems []*float64, dst []float64) error {
	if len(elems) != len(dst) {
		return fmt.Errorf("uxsvocab: %s array length %d, want %d", name, len(elems), len(dst))
	}
	for i, elem := range elems {
		if elem == nil {
			return fmt.Errorf("uxsvocab: %s[%d] is null", name, i)
		}
		dst[i] = *elem
	}
	return nil
}

func (s *VehicleSnapshot) validatedEntityID() (string, error) {
	if s == nil {
		return "", errors.New("uxsvocab: nil vehicle snapshot")
	}
	if s.Endpoint != "" {
		if strings.TrimSpace(s.Endpoint) != s.Endpoint {
			return "", fmt.Errorf("uxsvocab: invalid padded endpoint %q", s.Endpoint)
		}
		peer, err := netip.ParseAddrPort(s.Endpoint)
		if err != nil {
			return "", fmt.Errorf("uxsvocab: invalid endpoint %q: %w", s.Endpoint, err)
		}
		return VehicleEntityIDForEndpoint(s.Org, s.Platform, peer, s.SysID)
	}
	return VehicleEntityID(s.Org, s.Platform, s.SysID)
}

// EntityID implements graph.Graphable, returning `<org>.<platform>.robotics.uxs.vehicle.<vkey>`
// when Endpoint is set (or `.<sysid>` when Endpoint is empty), or the empty string if invalid.
func (s *VehicleSnapshot) EntityID() string {
	id, err := s.validatedEntityID()
	if err != nil {
		return ""
	}
	return id
}

// Triples implements graph.Graphable, emitting the constant 26-predicate producer
// set in deterministic order without stamping reserved graph.SourceIndexingProfile.
func (s *VehicleSnapshot) Triples() []message.Triple {
	entityID := s.EntityID()
	if entityID == "" {
		return nil
	}
	epochZero := time.Unix(0, 0).UTC()
	ts := s.ObservedAt
	if ts.IsZero() {
		ts = epochZero
	} else {
		ts = ts.UTC()
	}
	title := strings.TrimSpace(s.Title)
	if title == "" {
		title = defaultVehicleTitle(s.SysID)
	}

	hbTS := ts
	if s.HeartbeatObservedUnixNs > 0 {
		hbTS = time.Unix(0, s.HeartbeatObservedUnixNs).UTC()
	}
	sysCounterTS := hbTS
	if s.HasSysStatus && s.SysStatusObservedUnixNs > 0 {
		sysCounterTS = time.Unix(0, s.SysStatusObservedUnixNs).UTC()
	}

	tripleAt := func(predicate string, obj any, tripleTS time.Time) message.Triple {
		return message.Triple{
			Subject:    entityID,
			Predicate:  predicate,
			Object:     obj,
			Source:     TripleSource,
			Timestamp:  tripleTS,
			Confidence: 1.0,
		}
	}

	hasSysStatusMeta := s.HasSysStatus || s.SysStatusObservedUnixNs > 0
	hasPoseMeta := s.PoseMetadata ||
		s.HasAttitude ||
		s.HasLocalPos ||
		s.HasGlobalPos ||
		s.HasHeading ||
		s.AttitudeObservedUnixNs > 0 ||
		s.LocalPosObservedUnixNs > 0 ||
		s.GlobalPosObservedUnixNs > 0 ||
		s.HeadingObservedUnixNs > 0

	legacySysStatus := s.LoopDtUs != 0 || s.MaxLoopDtUs != 0 || s.RTTUs != 0
	quatNormSq := s.Quaternion[0]*s.Quaternion[0] +
		s.Quaternion[1]*s.Quaternion[1] +
		s.Quaternion[2]*s.Quaternion[2] +
		s.Quaternion[3]*s.Quaternion[3]
	legacyAtt := quatNormSq >= 1e-6 &&
		!(s.Quaternion == ([4]float64{1, 0, 0, 0}) && s.BodyRates == ([3]float64{}))
	legacyLocal := s.NED != ([3]float64{}) || s.Vx != 0 || s.Vy != 0 || s.Vz != 0
	legacyHdg := s.HeadingDeg != 0 || legacyAtt
	legacyGlobal := s.Latitude != 0 || s.Longitude != 0 || s.Altitude != 0

	domainTriple := func(predicate string, obj any, hasMeta, hasDomain bool, observedUnixNs int64, legacyPresent bool) message.Triple {
		if hasMeta {
			if !hasDomain {
				unmeasuredTS := epochZero
				if observedUnixNs > 0 {
					unmeasuredTS = time.Unix(0, observedUnixNs).UTC()
				}
				return message.Triple{
					Subject:    entityID,
					Predicate:  predicate,
					Object:     obj,
					Source:     TripleSource,
					Timestamp:  unmeasuredTS,
					Confidence: 0.0,
				}
			}
			obsTS := ts
			if observedUnixNs > 0 {
				obsTS = time.Unix(0, observedUnixNs).UTC()
			}
			return message.Triple{
				Subject:    entityID,
				Predicate:  predicate,
				Object:     obj,
				Source:     TripleSource,
				Timestamp:  obsTS,
				Confidence: 1.0,
				Context:    "measured",
			}
		}
		if !legacyPresent {
			return message.Triple{
				Subject:    entityID,
				Predicate:  predicate,
				Object:     obj,
				Source:     TripleSource,
				Timestamp:  epochZero,
				Confidence: 0.0,
			}
		}
		return tripleAt(predicate, obj, ts)
	}

	return []message.Triple{
		tripleAt(PredicateDomainKind, s.Domain, hbTS),
		tripleAt(PredicateAuthorityState, s.Authority, hbTS),
		tripleAt(PredicateModeCompanion, s.CompanionMode, hbTS),
		tripleAt(PredicateLinkTier, s.LinkTier, hbTS),
		tripleAt(PredicateHealthArmed, s.Armed, hbTS),
		tripleAt(PredicateHealthFlags, s.Flags, hbTS),
		tripleAt(PredicateHealthFailsafes, s.Failsafes, sysCounterTS),
		tripleAt(PredicateHealthCRCErrors, s.CRCErrors, sysCounterTS),
		domainTriple(PredicateHealthLoopDtUs, s.LoopDtUs, hasSysStatusMeta, s.HasSysStatus, s.SysStatusObservedUnixNs, legacySysStatus),
		domainTriple(PredicateHealthMaxLoopDtUs, s.MaxLoopDtUs, hasSysStatusMeta, s.HasSysStatus, s.SysStatusObservedUnixNs, legacySysStatus),
		domainTriple(PredicateHealthRTTUs, s.RTTUs, hasSysStatusMeta, s.HasSysStatus, s.SysStatusObservedUnixNs, legacySysStatus),
		domainTriple(PredicateAttitudeQuaternion, s.Quaternion, hasPoseMeta, s.HasAttitude, s.AttitudeObservedUnixNs, legacyAtt),
		domainTriple(PredicateAttitudeRates, s.BodyRates, hasPoseMeta, s.HasAttitude, s.AttitudeObservedUnixNs, legacyAtt),
		domainTriple(PredicateKinematicsNED, s.NED, hasPoseMeta, s.HasLocalPos, s.LocalPosObservedUnixNs, legacyLocal),
		domainTriple(PredicateKinematicsVx, s.Vx, hasPoseMeta, s.HasLocalPos, s.LocalPosObservedUnixNs, legacyLocal),
		domainTriple(PredicateKinematicsVy, s.Vy, hasPoseMeta, s.HasLocalPos, s.LocalPosObservedUnixNs, legacyLocal),
		domainTriple(PredicateKinematicsVz, s.Vz, hasPoseMeta, s.HasLocalPos, s.LocalPosObservedUnixNs, legacyLocal),
		domainTriple(PredicateKinematicsHeadingDeg, s.HeadingDeg, hasPoseMeta, s.HasHeading, s.HeadingObservedUnixNs, legacyHdg),
		domainTriple(PredicateMissionState, normalizedMissionState(s.HasMission, s.MissionState), true, s.HasMission, s.MissionObservedUnixNs, false),
		domainTriple(PredicateMissionSeq, normalizedMissionSeq(s.HasMission, s.MissionSeq), true, s.HasMission, s.MissionObservedUnixNs, false),
		domainTriple(PredicateMissionTotal, normalizedMissionTotal(s.HasMission, s.MissionTotal), true, s.HasMission, s.MissionObservedUnixNs, false),
		domainTriple(PredicateMissionReachedSeq, normalizedMissionReachedSeq(s.HasMissionReached, s.MissionReachedSeq), true, s.HasMissionReached, s.MissionReachedObservedUnixNs, false),
		domainTriple(vocabulary.GeoLocationLatitude, s.Latitude, hasPoseMeta, s.HasGlobalPos, s.GlobalPosObservedUnixNs, legacyGlobal),
		domainTriple(vocabulary.GeoLocationLongitude, s.Longitude, hasPoseMeta, s.HasGlobalPos, s.GlobalPosObservedUnixNs, legacyGlobal),
		domainTriple(vocabulary.GeoLocationAltitude, s.Altitude, hasPoseMeta, s.HasGlobalPos, s.GlobalPosObservedUnixNs, legacyGlobal),
		tripleAt(vocabulary.DCTermsTitle, title, hbTS),
	}
}

func normalizedMissionState(hasMission bool, state string) string {
	if !hasMission || state == "" {
		return MissionStateUnknown
	}
	return state
}

func normalizedMissionSeq(hasMission bool, seq int) int {
	if !hasMission {
		return 0
	}
	return seq
}

func normalizedMissionTotal(hasMission bool, total int) int {
	if !hasMission {
		return 0
	}
	return total
}

func normalizedMissionReachedSeq(hasReached bool, seq int) int {
	if !hasReached {
		return MissionUnreachedSeq
	}
	return seq
}

// RegisterPayloads registers the `uxs.vehicle.v1` VehicleSnapshot payload with
// `IndexingProfileSignal` ("signal") so `processor/graph-ingest` stamps
// `entity.indexing.profile = "signal"` at entity birth.
func RegisterPayloads(reg *payloadregistry.Registry) error {
	if reg == nil {
		return errors.New("uxsvocab: nil payload registry")
	}
	return reg.Register(&payloadregistry.Registration{
		Factory:         func() any { return &VehicleSnapshot{} },
		Domain:          PayloadDomain,
		Category:        PayloadCategory,
		Version:         PayloadVersion,
		Description:     "Constant-predicate UXS vehicle live SKG snapshot",
		IndexingProfile: vocabulary.IndexingProfileSignal,
	})
}
