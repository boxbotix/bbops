// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package tak

import (
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/uxsvocab"
)

const (
	// CoTTypeQuadcopter is the MIL-STD-2525C/D CoT type for a friendly quadcopter UXS.
	CoTTypeQuadcopter = "a-f-A-M-F-Q"
	// CoTTypeRover is the MIL-STD-2525C/D CoT type for a friendly ground rover UXS.
	CoTTypeRover = "a-f-G-E-V"
	// CoTTypeSurfaceBoat is the MIL-STD-2525C/D CoT type for a friendly surface vessel UXS.
	CoTTypeSurfaceBoat = "a-f-S-X"

	// cotHowMachineGPS is the MITRE Case #06-0249 §3 "how" atom for machine-generated GPS.
	cotHowMachineGPS = "m-g"

	// cotUnknownSentinelAttr formats the exact MITRE 9999999.0 unknown sentinel for unmeasured hae/ce/le.
	cotUnknownSentinelAttr = "9999999.0"

	cotTimestampLayout = "2006-01-02T15:04:05.000Z"

	minTrackCourseSpeedMps = 0.05
)

// ShareOutcome classifies the exporter's decision for one candidate vehicle state.
type ShareOutcome int

const (
	// ShareEmit indicates a valid, fresh, allowlisted ownship CoT XML frame is ready to send.
	ShareEmit ShareOutcome = iota
	// ShareSkipDisabled indicates outbound sharing is disabled.
	ShareSkipDisabled
	// ShareSkipImported indicates an external/imported contact carrying cop.provenance.network was refused.
	ShareSkipImported
	// ShareSkipUnlisted indicates the vehicle sysid is not in sharing.allow_sysids.
	ShareSkipUnlisted
	// ShareSkipNoGlobalPos indicates the vehicle has no measured global position fix.
	ShareSkipNoGlobalPos
	// ShareSkipStale indicates the vehicle's global position age is >= max_export_age (or in the future).
	ShareSkipStale
	// ShareSkipInvalid indicates invalid coordinates, domain, entity identity, or encoding error.
	ShareSkipInvalid
	// ShareSkipRateLimited indicates per-vehicle <= 1 Hz rate limiting suppressed emission.
	ShareSkipRateLimited
	// ShareSkipUnchanged indicates this exact observation was already emitted on the active connection.
	ShareSkipUnchanged
)

// ShareCandidate holds the read-only ownship state evaluated for opt-in CoT
// export. Only allowlisted fields are encoded into outbound CoT XML.
type ShareCandidate struct {
	EntityID                string
	Org                     string
	Platform                string
	SysID                   uint8
	Domain                  string
	Title                   string
	LinkTier                string
	MaxExportAge            time.Duration
	HasGlobalPos            bool
	GlobalPosObservedUnixNs int64
	Latitude                float64
	Longitude               float64
	// HasHAE indicates HAEMeters is a true WGS-84 ellipsoidal height above the
	// ellipsoid (CoT hae). MAVLink GLOBAL_POSITION_INT.alt is MSL, not HAE, so
	// MAVLink-sourced candidates leave HasHAE=false and emit hae="9999999.0".
	HasHAE    bool
	HAEMeters float64
	// HasLocalPos and LocalPosObservedUnixNs carry the measured NED horizontal
	// ground velocity (Vx north, Vy east, m/s) and its own observation timestamp.
	// Optional CoT <track course speed> is emitted strictly when this ground
	// velocity is measured, fresh (< max_export_age), and moving (> 0.05 m/s).
	HasLocalPos            bool
	LocalPosObservedUnixNs int64
	Vx                     float64
	Vy                     float64
	// ProvenanceNetwork carries cop.provenance.network for imported external
	// contacts (e.g. "tak:alpha"). Any non-empty value is unconditionally
	// refused for outbound sharing (split-horizon invariant).
	ProvenanceNetwork string
}

// ShareCandidateFromSnapshot builds a local-origin ShareCandidate from a live
// MAVLink VehicleSnapshot and its active link-tier freshness timeout.
// MAVLink GLOBAL_POSITION_INT.alt is MSL (not WGS-84 ellipsoidal HAE), so
// HasHAE is intentionally false and EncodeVehicleCoT emits hae="9999999.0".
func ShareCandidateFromSnapshot(snap uxsvocab.VehicleSnapshot, activeLinkTimeout time.Duration) ShareCandidate {
	return ShareCandidate{
		EntityID:                snap.EntityID(),
		Org:                     snap.Org,
		Platform:                snap.Platform,
		SysID:                   snap.SysID,
		Domain:                  snap.Domain,
		Title:                   snap.Title,
		LinkTier:                snap.LinkTier,
		MaxExportAge:            activeLinkTimeout,
		HasGlobalPos:            snap.HasGlobalPos,
		GlobalPosObservedUnixNs: snap.GlobalPosObservedUnixNs,
		Latitude:                snap.Latitude,
		Longitude:               snap.Longitude,
		HasHAE:                  false,
		HAEMeters:               0,
		HasLocalPos:             snap.HasLocalPos,
		LocalPosObservedUnixNs:  snap.LocalPosObservedUnixNs,
		Vx:                      snap.Vx,
		Vy:                      snap.Vy,
		ProvenanceNetwork:       "",
	}
}

// VehicleSource supplies read-only live ownship vehicle candidates for opt-in
// outbound CoT sharing without touching MAVLink ingest or actuation hot paths.
type VehicleSource interface {
	ShareCandidate(sysid uint8) (ShareCandidate, bool)
}

// ShareDecision captures the pure evaluation outcome for one ShareCandidate.
type ShareDecision struct {
	Outcome        ShareOutcome
	SysID          uint8
	UID            string
	ObservedUnixNs int64
	Domain         string
	Callsign       string
	EvaluatedAt    time.Time
	Payload        []byte
}

type sessionSentKey struct {
	obsNs    int64
	domain   string
	callsign string
}

// Exporter enforces opt-in allowlisting, split-horizon refusal of imported
// contacts, fresh measured hasGlobalPos bounds, <= 1 Hz per-vehicle rate
// capping anchored to successful write completion, and current-state-only
// reconnect semantics. All methods are pure with respect to supplied timestamps
// (not concurrency-safe; owned by one loop).
type Exporter struct {
	org           string
	platform      string
	cfg           ResolvedSharingConfig
	maxEventBytes int
	allowSet      map[uint8]struct{}

	lastSent       map[uint8]time.Time
	lastSessionObs map[uint8]sessionSentKey
}

// NewExporter constructs a validated deterministic vehicle CoT exporter.
func NewExporter(org, platform string, cfg ResolvedSharingConfig, maxEventBytes int) (*Exporter, error) {
	if org == "" || strings.Contains(org, ".") {
		return nil, fmt.Errorf("tak: invalid exporter org %q", org)
	}
	if platform == "" || strings.Contains(platform, ".") {
		return nil, fmt.Errorf("tak: invalid exporter platform %q", platform)
	}
	if maxEventBytes <= 0 {
		maxEventBytes = DefaultMaxEventBytes
	}
	if cfg.MinInterval <= 0 {
		cfg.MinInterval = DefaultShareMinInterval
	}
	if cfg.MinInterval < DefaultShareMinInterval {
		return nil, fmt.Errorf("tak: exporter min interval %v must be >= %v", cfg.MinInterval, DefaultShareMinInterval)
	}
	if cfg.StaleHorizon <= 0 {
		cfg.StaleHorizon = DefaultShareStaleHorizon
	}
	if cfg.StaleHorizon < DefaultMinTTL || cfg.StaleHorizon > DefaultMaxTTL {
		return nil, fmt.Errorf("tak: exporter stale horizon %v out of [%v, %v]", cfg.StaleHorizon, DefaultMinTTL, DefaultMaxTTL)
	}

	allowSet := make(map[uint8]struct{}, len(cfg.AllowSysIDs))
	for _, id := range cfg.AllowSysIDs {
		if err := uxsvocab.ValidateSysID(id); err != nil {
			return nil, fmt.Errorf("tak: invalid allow_sysids entry: %w", err)
		}
		allowSet[id] = struct{}{}
	}

	return &Exporter{
		org:            org,
		platform:       platform,
		cfg:            cfg,
		maxEventBytes:  maxEventBytes,
		allowSet:       allowSet,
		lastSent:       make(map[uint8]time.Time, len(allowSet)),
		lastSessionObs: make(map[uint8]sessionSentKey, len(allowSet)),
	}, nil
}

// ResetSession clears per-connection deduplication state when a new mTLS
// session opens so the current fresh eligible state is published once without
// replaying any historical backlog. Per-vehicle rate limits (lastSent) remain
// enforced across reconnect flaps.
func (e *Exporter) ResetSession() {
	if e == nil {
		return
	}
	clear(e.lastSessionObs)
}

// Evaluate checks all sharing invariants for cand at host time now (sampled
// after fetching cand) and, when eligible, encodes the clean-room CoT v2.0 XML
// frame without mutating exporter send state. Call Commit with the post-write
// completion timestamp only after the socket write succeeds.
func (e *Exporter) Evaluate(cand ShareCandidate, now time.Time) (ShareDecision, error) {
	if e == nil || !e.cfg.Enabled {
		return ShareDecision{Outcome: ShareSkipDisabled, SysID: cand.SysID}, nil
	}
	if strings.TrimSpace(cand.ProvenanceNetwork) != "" {
		return ShareDecision{Outcome: ShareSkipImported, SysID: cand.SysID}, nil
	}
	if isExternalCOPContactID(cand.EntityID) {
		return ShareDecision{Outcome: ShareSkipImported, SysID: cand.SysID}, nil
	}

	if _, allowed := e.allowSet[cand.SysID]; !allowed {
		return ShareDecision{Outcome: ShareSkipUnlisted, SysID: cand.SysID}, nil
	}

	if err := validateCandidateIdentity(e.org, e.platform, cand); err != nil {
		return ShareDecision{Outcome: ShareSkipInvalid, SysID: cand.SysID}, err
	}

	if !cand.HasGlobalPos || cand.GlobalPosObservedUnixNs <= 0 {
		return ShareDecision{Outcome: ShareSkipNoGlobalPos, SysID: cand.SysID}, nil
	}

	nowUTC := now.UTC()
	obs := time.Unix(0, cand.GlobalPosObservedUnixNs).UTC()
	maxAge := e.resolveMaxExportAge(cand)
	age := nowUTC.Sub(obs)
	if age < 0 || age >= maxAge {
		return ShareDecision{Outcome: ShareSkipStale, SysID: cand.SysID}, nil
	}

	callsign := sanitizeCallsign(cand.Title, cand.SysID)
	uid, payload, err := EncodeVehicleCoT(e.org, e.platform, cand, nowUTC, maxAge, e.cfg.StaleHorizon, e.maxEventBytes)
	if err != nil {
		return ShareDecision{Outcome: ShareSkipInvalid, SysID: cand.SysID}, err
	}

	key := sessionSentKey{
		obsNs:    cand.GlobalPosObservedUnixNs,
		domain:   cand.Domain,
		callsign: callsign,
	}
	if prev, seen := e.lastSessionObs[cand.SysID]; seen && prev == key {
		return ShareDecision{Outcome: ShareSkipUnchanged, SysID: cand.SysID, UID: uid}, nil
	}
	if last, sent := e.lastSent[cand.SysID]; sent && nowUTC.Sub(last) < e.cfg.MinInterval {
		return ShareDecision{Outcome: ShareSkipRateLimited, SysID: cand.SysID, UID: uid}, nil
	}

	return ShareDecision{
		Outcome:        ShareEmit,
		SysID:          cand.SysID,
		UID:            uid,
		ObservedUnixNs: cand.GlobalPosObservedUnixNs,
		Domain:         cand.Domain,
		Callsign:       callsign,
		EvaluatedAt:    nowUTC,
		Payload:        payload,
	}, nil
}

// Commit records that an evaluated ShareEmit decision completed writing to the
// peer at completedAt, anchoring the per-vehicle <= 1 Hz rate limit to write
// completion rather than pre-write pass start.
func (e *Exporter) Commit(d ShareDecision, completedAt time.Time) {
	if e == nil || d.Outcome != ShareEmit {
		return
	}
	if completedAt.IsZero() {
		completedAt = d.EvaluatedAt
	}
	e.lastSent[d.SysID] = completedAt.UTC()
	e.lastSessionObs[d.SysID] = sessionSentKey{
		obsNs:    d.ObservedUnixNs,
		domain:   d.Domain,
		callsign: d.Callsign,
	}
}

// Export evaluates cand at now and commits write completion at now on ShareEmit.
func (e *Exporter) Export(cand ShareCandidate, now time.Time) (ShareDecision, error) {
	d, err := e.Evaluate(cand, now)
	if err != nil || d.Outcome != ShareEmit {
		return d, err
	}
	e.Commit(d, now)
	return d, nil
}

func (e *Exporter) resolveMaxExportAge(cand ShareCandidate) time.Duration {
	if e.cfg.MaxExportAge > 0 {
		return e.cfg.MaxExportAge
	}
	if cand.MaxExportAge > 0 {
		return cand.MaxExportAge
	}
	return DefaultMaxExportAgeForLinkTier(cand.LinkTier)
}

// DefaultMaxExportAgeForLinkTier returns the default freshness timeout for a
// vehicle's active mavlink link tier (10s on mesh-supervisory, 3s otherwise).
func DefaultMaxExportAgeForLinkTier(linkTier string) time.Duration {
	if linkTier == uxsvocab.LinkTierMeshSupervisory {
		return DefaultSupervisoryMaxExportAge
	}
	return DefaultBenchMaxExportAge
}

// FormatVehicleCoTUID formats the deterministic local-authority outbound CoT
// UID ("bbops.<org>.<platform>.uxs.<sysid>") for a controllable UXS vehicle.
func FormatVehicleCoTUID(org, platform string, sysid uint8) (string, error) {
	if _, err := uxsvocab.VehicleEntityID(org, platform, sysid); err != nil {
		return "", fmt.Errorf("tak: invalid vehicle CoT UID inputs: %w", err)
	}
	return fmt.Sprintf("%s%s.%s.uxs.%d", bbopsOriginUIDPrefix, org, platform, sysid), nil
}

// VehicleDomainCoTType maps a canonical UXS domain to its MIL-STD-2525C/D CoT
// affiliation/dimension type atom.
func VehicleDomainCoTType(domain string) (string, error) {
	switch domain {
	case uxsvocab.DomainQuadcopter:
		return CoTTypeQuadcopter, nil
	case uxsvocab.DomainRover:
		return CoTTypeRover, nil
	case uxsvocab.DomainSurfaceBoat:
		return CoTTypeSurfaceBoat, nil
	default:
		return "", fmt.Errorf("tak: unsupported vehicle domain %q", domain)
	}
}

// isExternalCOPContactID checks the canonical SemEngine 6-part domain segment
// (parts[3] == "cop") rather than a raw substring match so a valid local
// platform named "cop" (e.g. acme.cop.robotics.uxs.vehicle.1) is never
// mistaken for an external COP contact.
func isExternalCOPContactID(entityID string) bool {
	if entityID == "" {
		return false
	}
	parts := strings.Split(entityID, ".")
	return len(parts) == 6 && parts[3] == "cop"
}

type cotEventXML struct {
	XMLName xml.Name     `xml:"event"`
	Version string       `xml:"version,attr"`
	UID     string       `xml:"uid,attr"`
	Type    string       `xml:"type,attr"`
	How     string       `xml:"how,attr"`
	Time    string       `xml:"time,attr"`
	Start   string       `xml:"start,attr"`
	Stale   string       `xml:"stale,attr"`
	Point   cotPointXML  `xml:"point"`
	Detail  cotDetailXML `xml:"detail"`
}

type cotPointXML struct {
	Lat string `xml:"lat,attr"`
	Lon string `xml:"lon,attr"`
	HAE string `xml:"hae,attr"`
	CE  string `xml:"ce,attr"`
	LE  string `xml:"le,attr"`
}

type cotDetailXML struct {
	Contact cotContactXML `xml:"contact"`
	Track   *cotTrackXML  `xml:"track,omitempty"`
}

type cotContactXML struct {
	Callsign string `xml:"callsign,attr"`
}

type cotTrackXML struct {
	Course string `xml:"course,attr"`
	Speed  string `xml:"speed,attr"`
}

// EncodeVehicleCoT serializes one allowlisted ownship vehicle position into a
// clean-room MITRE CoT v2.0 UTF-8 XML <event> element terminated by '\n'.
// Only allowlisted fields (<point>, <contact callsign>, optional <track>) are
// emitted: hae emits "9999999.0" unless cand.HasHAE attests a WGS-84 ellipsoidal
// height, ce/le emit "9999999.0" for unmeasured 1-sigma bounds, and <track> is
// emitted strictly when fresh measured ground velocity (< maxVelocityAge) has
// nonzero horizontal motion (> 0.05 m/s).
func EncodeVehicleCoT(org, platform string, cand ShareCandidate, now time.Time, maxVelocityAge, staleHorizon time.Duration, maxEventBytes int) (string, []byte, error) {
	if strings.TrimSpace(cand.ProvenanceNetwork) != "" {
		return "", nil, errors.New("tak: refusing to export entity with cop.provenance.network")
	}
	if isExternalCOPContactID(cand.EntityID) {
		return "", nil, errors.New("tak: refusing to export external cop domain entity")
	}
	if err := validateCandidateIdentity(org, platform, cand); err != nil {
		return "", nil, err
	}
	uid, err := FormatVehicleCoTUID(org, platform, cand.SysID)
	if err != nil {
		return "", nil, err
	}
	cotType, err := VehicleDomainCoTType(cand.Domain)
	if err != nil {
		return "", nil, err
	}
	if !cand.HasGlobalPos || cand.GlobalPosObservedUnixNs <= 0 {
		return "", nil, errors.New("tak: vehicle lacks measured global position")
	}
	if !isValidLatitude(cand.Latitude) {
		return "", nil, errors.New("tak: invalid vehicle latitude")
	}
	if !isValidLongitude(cand.Longitude) {
		return "", nil, errors.New("tak: invalid vehicle longitude")
	}
	haeAttr := cotUnknownSentinelAttr
	if cand.HasHAE {
		if !isFiniteFloat(cand.HAEMeters) {
			return "", nil, errors.New("tak: non-finite vehicle HAE")
		}
		haeAttr = strconv.FormatFloat(cand.HAEMeters, 'f', 2, 64)
	}
	if staleHorizon < DefaultMinTTL || staleHorizon > DefaultMaxTTL {
		return "", nil, fmt.Errorf("tak: stale horizon %v out of [%v, %v]", staleHorizon, DefaultMinTTL, DefaultMaxTTL)
	}
	if maxEventBytes <= 0 {
		maxEventBytes = DefaultMaxEventBytes
	}

	obs := time.Unix(0, cand.GlobalPosObservedUnixNs).UTC()
	stale := obs.Add(staleHorizon)
	obsStr := obs.Format(cotTimestampLayout)
	staleStr := stale.Format(cotTimestampLayout)

	var track *cotTrackXML
	if course, speed, ok := deriveFreshGroundTrack(cand, now, maxVelocityAge); ok {
		track = &cotTrackXML{
			Course: strconv.FormatFloat(course, 'f', 2, 64),
			Speed:  strconv.FormatFloat(speed, 'f', 2, 64),
		}
	}

	ev := cotEventXML{
		Version: "2.0",
		UID:     uid,
		Type:    cotType,
		How:     cotHowMachineGPS,
		Time:    obsStr,
		Start:   obsStr,
		Stale:   staleStr,
		Point: cotPointXML{
			Lat: strconv.FormatFloat(cand.Latitude, 'f', 7, 64),
			Lon: strconv.FormatFloat(cand.Longitude, 'f', 7, 64),
			HAE: haeAttr,
			CE:  cotUnknownSentinelAttr,
			LE:  cotUnknownSentinelAttr,
		},
		Detail: cotDetailXML{
			Contact: cotContactXML{
				Callsign: sanitizeCallsign(cand.Title, cand.SysID),
			},
			Track: track,
		},
	}

	raw, err := xml.Marshal(ev)
	if err != nil {
		return "", nil, fmt.Errorf("tak: marshal CoT XML: %w", err)
	}
	raw = append(raw, '\n')
	if len(raw) > maxEventBytes {
		return "", nil, ErrEventTooLarge
	}
	return uid, raw, nil
}

func validateCandidateIdentity(org, platform string, cand ShareCandidate) error {
	if _, err := uxsvocab.VehicleEntityID(org, platform, cand.SysID); err != nil {
		return fmt.Errorf("tak: invalid vehicle identity: %w", err)
	}
	if cand.Org != "" && cand.Org != org {
		return errors.New("tak: candidate org does not match local authority")
	}
	if cand.Platform != "" && cand.Platform != platform {
		return errors.New("tak: candidate platform does not match local authority")
	}
	if cand.EntityID != "" {
		parsed, err := uxsvocab.ParseVehicleEntityID(cand.EntityID)
		if err != nil || parsed.Org != org || parsed.Platform != platform || parsed.SysID != cand.SysID {
			return errors.New("tak: candidate entity_id does not match local uxs.vehicle identity")
		}
	}
	return nil
}

// deriveFreshGroundTrack computes CoT ground-track course and speed strictly
// from a fresh measured horizontal velocity vector (Vx north, Vy east). Missing,
// stale, non-finite, or stationary (<= 0.05 m/s) velocity omits <track> rather
// than inventing speed="0.00" or substituting body heading for ground course.
func deriveFreshGroundTrack(cand ShareCandidate, now time.Time, maxVelocityAge time.Duration) (courseDeg, speedMps float64, ok bool) {
	if !cand.HasLocalPos || cand.LocalPosObservedUnixNs <= 0 || maxVelocityAge <= 0 {
		return 0, 0, false
	}
	if !isFiniteFloat(cand.Vx) || !isFiniteFloat(cand.Vy) {
		return 0, 0, false
	}
	velObs := time.Unix(0, cand.LocalPosObservedUnixNs).UTC()
	velAge := now.UTC().Sub(velObs)
	if velAge < 0 || velAge >= maxVelocityAge {
		return 0, 0, false
	}
	speedMps = math.Hypot(cand.Vx, cand.Vy)
	if !isFiniteFloat(speedMps) || speedMps <= minTrackCourseSpeedMps {
		return 0, 0, false
	}
	courseDeg = normalizeCourseDeg(math.Atan2(cand.Vy, cand.Vx) * (180.0 / math.Pi))
	return courseDeg, speedMps, true
}

func normalizeCourseDeg(deg float64) float64 {
	norm := math.Mod(deg, 360.0)
	if norm < 0 {
		norm += 360.0
	}
	if norm >= 360.0 || norm == 0 {
		return 0
	}
	return norm
}

func sanitizeCallsign(title string, sysid uint8) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(title) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return fmt.Sprintf("UXS-%d", sysid)
	}
	return out
}

func isValidLatitude(v float64) bool {
	return isFiniteFloat(v) && v >= -90 && v <= 90
}

func isValidLongitude(v float64) bool {
	return isFiniteFloat(v) && v >= -180 && v <= 180
}

func isFiniteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
