// SPDX-License-Identifier: MIT
// Copyright (c) 2026 C360Studio
// Copyright (c) 2026 boxbotix
// Sans-I/O 0xB1 integer waypoint mission store, candidate-staged upload/download/clear
// handshakes, and single-shot 300/193/224 execution state machine adapted from
// boxbotix/bbstack (Apache-2.0 OR MIT, elected under MIT):
// crates/bbnav/src/mission.rs and crates/bbnav/src/mavlink.rs
// @ c3227154686a562c3871e92086ff9cd938d947a9, with wire schemas from MIT-licensed
// mavlink/mavlink message_definitions/v1.0/common.xml
// @ b864fb4d6da1ca9edf41ca23669e9a1b5543329c and 2D planar line-segment Pure Pursuit
// geometry from R. Craig Coulter, "Implementation of the Pure Pursuit Path Tracking
// Algorithm", CMU-RI-TR-92-01, 1992.

package mocksitl

import (
	"math"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
)

const (
	// MaxMissionItems bounds the 0xB1 vehicle waypoint store (1..=128).
	MaxMissionItems = 128
	// MissionUploadTimeout is the per-item candidate upload deadline (1,500 ms -> MAV_MISSION_OPERATION_CANCELLED).
	MissionUploadTimeout = 1500 * time.Millisecond
	// MissionUploadRetryInterval is the periodic #51 MISSION_REQUEST_INT retry cadence inside MissionUploadTimeout.
	MissionUploadRetryInterval = 500 * time.Millisecond
	// MissionCurrentInterval is the periodic #42 MISSION_CURRENT telemetry cadence (1 Hz) on direct UDP tiers.
	MissionCurrentInterval = time.Second

	// RoverDefaultCruiseSpeedMPS and RoverDefaultAcceptRadiusM match bbstack § 6 Rover 2D defaults.
	RoverDefaultCruiseSpeedMPS = 2.0
	RoverDefaultAcceptRadiusM  = 2.0
	// BoatDefaultCruiseSpeedMPS and BoatDefaultAcceptRadiusM match bbstack § 6 SurfaceBoat 2D defaults.
	BoatDefaultCruiseSpeedMPS = 1.5
	BoatDefaultAcceptRadiusM  = 3.0
	// MinAcceptRadiusOverrideM and MaxAcceptRadiusOverrideM bound per-waypoint param2 overrides.
	MinAcceptRadiusOverrideM = 0.5
	MaxAcceptRadiusOverrideM = 50.0

	// SigningStartCommandMaxOffset is the 5-second (500,000 * 10 µs) MAVLink v2 signing clock bound
	// and startup watermark margin enforced on IngressNetworkSigned non-exempt frames.
	SigningStartCommandMaxOffset uint64 = 500_000

	maxLatDegE7           int32   = 900_000_000
	maxLonDegE7           int32   = 1_800_000_000
	degenerateDistM       float64 = 1.0e-6
	purePursuitMaxStepSec float64 = 0.05
)

// EdgeIngress models bbnav MavlinkEdgeAdapter's fixed socket trust classification.
type EdgeIngress uint8

const (
	// IngressLoopbackTrusted is the default loopback trust mode (including keyed loopback when Config.SigningKey is set).
	IngressLoopbackTrusted EdgeIngress = 0
	// IngressNetworkSigned requires Config.SigningKey, enforces the 5 s clock bound and startup watermark
	// on every non-exempt inbound frame before committing replay state, and denies MAV_CMD_USER_1.
	IngressNetworkSigned EdgeIngress = 1
	// IngressUntrustedNetworkTelemetryOnly denies addressed #76 COMMAND_LONG with MAV_RESULT_DENIED
	// and drops all other inbound frames (including MISSION_* and #84) silently without state change.
	IngressUntrustedNetworkTelemetryOnly EdgeIngress = 2
)

type missionRunnerState uint8

const (
	missionRunnerIdle missionRunnerState = iota
	missionRunnerRunning
	missionRunnerPaused
	missionRunnerCompleted
)

type missionPeer struct {
	sysID  uint8
	compID uint8
}

type storedWaypoint struct {
	wire  mavcodec.MissionItemInt
	posNE [2]float64
}

type uploadStaging struct {
	peer          missionPeer
	expectedCount uint16
	items         []storedWaypoint
	itemStartedAt time.Time
	lastRequestAt time.Time
}

type missionController struct {
	store              []storedWaypoint
	runnerState        missionRunnerState
	currentSeq         uint16
	lastSeq            uint16
	hasLegStart        bool
	legStartNE         [2]float64
	staging            *uploadStaging
	hasRepeatAckPeer   bool
	repeatAckPeer      missionPeer
	lastCurrentTxAt    time.Time
	hasEmittedCurrent  bool
	lastEmittedCurrent [3]uint32
}

func (m *missionController) missionCurrentMsg() mavcodec.MissionCurrent {
	if len(m.store) == 0 {
		return mavcodec.MissionCurrent{
			Seq:          0,
			Total:        mavcodec.MissionCurrentEmptyTotal,
			MissionState: mavcodec.MissionStateNoMission,
		}
	}
	var state uint8
	switch m.runnerState {
	case missionRunnerIdle:
		state = mavcodec.MissionStateNotStarted
	case missionRunnerRunning:
		state = mavcodec.MissionStateActive
	case missionRunnerPaused:
		state = mavcodec.MissionStatePaused
	case missionRunnerCompleted:
		state = mavcodec.MissionStateComplete
	default:
		state = mavcodec.MissionStateUnknown
	}
	return mavcodec.MissionCurrent{
		Seq:          m.currentSeq,
		Total:        uint16(len(m.store)),
		MissionState: state,
	}
}

func (m *missionController) burstMissionCurrent(now time.Time) mavcodec.MissionCurrent {
	msg := m.missionCurrentMsg()
	m.lastEmittedCurrent = [3]uint32{uint32(msg.Seq), uint32(msg.Total), uint32(msg.MissionState)}
	m.hasEmittedCurrent = true
	m.lastCurrentTxAt = now
	return msg
}

func (m *missionController) pollPeriodicCurrent(now time.Time) (mavcodec.MissionCurrent, bool) {
	msg := m.missionCurrentMsg()
	key := [3]uint32{uint32(msg.Seq), uint32(msg.Total), uint32(msg.MissionState)}
	changed := m.hasEmittedCurrent && m.lastEmittedCurrent != key
	periodicDue := m.lastCurrentTxAt.IsZero() || !now.Before(m.lastCurrentTxAt.Add(MissionCurrentInterval))
	if changed || periodicDue {
		m.lastEmittedCurrent = key
		m.hasEmittedCurrent = true
		m.lastCurrentTxAt = now
		return msg, true
	}
	return mavcodec.MissionCurrent{}, false
}

func (m *missionController) nextUploadDeadline() (time.Time, bool) {
	if m.staging == nil {
		return time.Time{}, false
	}
	timeoutAt := m.staging.itemStartedAt.Add(MissionUploadTimeout)
	retryAt := m.staging.lastRequestAt.Add(MissionUploadRetryInterval)
	if retryAt.Before(timeoutAt) {
		return retryAt, true
	}
	return timeoutAt, true
}

func (m *missionController) pollUploadTimers(now time.Time) []mavcodec.Message {
	if m.staging == nil {
		return nil
	}
	if !now.Before(m.staging.itemStartedAt.Add(MissionUploadTimeout)) {
		peer := m.staging.peer
		m.staging = nil
		return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionOperationCancelled)}
	}
	if !now.Before(m.staging.lastRequestAt.Add(MissionUploadRetryInterval)) {
		m.staging.lastRequestAt = now
		nextSeq := uint16(len(m.staging.items))
		return []mavcodec.Message{buildMissionRequestInt(m.staging.peer, nextSeq)}
	}
	return nil
}

func (m *missionController) expireUploadIfTimedOut(now time.Time) (mavcodec.Message, bool) {
	if m.staging != nil && !now.Before(m.staging.itemStartedAt.Add(MissionUploadTimeout)) {
		peer := m.staging.peer
		m.staging = nil
		return buildMissionAck(peer, mavcodec.MAVMissionOperationCancelled), true
	}
	return nil, false
}

func (m *missionController) handleMissionCount(now time.Time, peer missionPeer, msg mavcodec.MissionCount) []mavcodec.Message {
	var out []mavcodec.Message
	if cancelMsg, expired := m.expireUploadIfTimedOut(now); expired {
		out = append(out, cancelMsg)
	}
	if msg.MissionType != mavcodec.MAVMissionTypeMission {
		return append(out, buildMissionAck(peer, mavcodec.MAVMissionUnsupported))
	}
	if m.runnerState == missionRunnerRunning {
		return append(out, buildMissionAck(peer, mavcodec.MAVMissionDenied))
	}
	if msg.Count == 0 {
		return append(out, buildMissionAck(peer, mavcodec.MAVMissionInvalid))
	}
	if int(msg.Count) > MaxMissionItems {
		return append(out, buildMissionAck(peer, mavcodec.MAVMissionNoSpace))
	}
	m.hasRepeatAckPeer = false
	m.repeatAckPeer = missionPeer{}
	m.staging = &uploadStaging{
		peer:          peer,
		expectedCount: msg.Count,
		items:         make([]storedWaypoint, 0, msg.Count),
		itemStartedAt: now,
		lastRequestAt: now,
	}
	return append(out, buildMissionRequestInt(peer, 0))
}

func (m *missionController) handleMissionItemInt(
	now time.Time,
	peer missionPeer,
	item mavcodec.MissionItemInt,
	originLLA [3]float64,
) []mavcodec.Message {
	if cancelMsg, expired := m.expireUploadIfTimedOut(now); expired {
		return []mavcodec.Message{cancelMsg}
	}
	if m.staging != nil {
		if m.staging.peer != peer {
			return nil
		}
		if item.MissionType != mavcodec.MAVMissionTypeMission {
			m.staging = nil
			return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionUnsupported)}
		}
		nextSeq := uint16(len(m.staging.items))
		if item.Seq < nextSeq {
			// Idempotent duplicate of an already-accepted item: ignore silently while preserving
			// staged bytes and the existing 1,500 ms deadline for nextSeq.
			return nil
		}
		if errCode, ok := validateMissionItem(nextSeq, item); !ok {
			m.staging = nil
			return []mavcodec.Message{buildMissionAck(peer, errCode)}
		}
		normalized := item
		normalized.Current = 0
		m.staging.items = append(m.staging.items, storedWaypoint{
			wire:  normalized,
			posNE: unprojectWaypointNE(item.X, item.Y, originLLA),
		})
		newNextSeq := uint16(len(m.staging.items))
		if newNextSeq < m.staging.expectedCount {
			m.staging.itemStartedAt = now
			m.staging.lastRequestAt = now
			return []mavcodec.Message{buildMissionRequestInt(peer, newNextSeq)}
		}
		finished := m.staging
		m.staging = nil
		if m.runnerState == missionRunnerRunning {
			return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionDenied)}
		}
		m.store = finished.items
		m.runnerState = missionRunnerIdle
		m.currentSeq = 0
		m.lastSeq = uint16(len(m.store) - 1)
		m.hasLegStart = false
		m.legStartNE = [2]float64{}
		m.hasRepeatAckPeer = true
		m.repeatAckPeer = peer
		return []mavcodec.Message{
			buildMissionAck(peer, mavcodec.MAVMissionAccepted),
			m.burstMissionCurrent(now),
		}
	}

	// No active upload staging: check lost final MISSION_ACK(ACCEPTED) recovery for the
	// eligible peer while stopped.
	if m.runnerState != missionRunnerRunning &&
		m.hasRepeatAckPeer &&
		m.repeatAckPeer == peer &&
		item.MissionType == mavcodec.MAVMissionTypeMission &&
		len(m.store) > 0 &&
		missionItemMatchesCommitted(item, m.store[len(m.store)-1].wire) {
		return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionAccepted)}
	}
	return nil
}

func (m *missionController) handleMissionRequestList(peer missionPeer, msg mavcodec.MissionRequestList) []mavcodec.Message {
	if msg.MissionType != mavcodec.MAVMissionTypeMission {
		return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionUnsupported)}
	}
	return []mavcodec.Message{mavcodec.MissionCount{
		Count:           uint16(len(m.store)),
		TargetSystem:    peer.sysID,
		TargetComponent: peer.compID,
		MissionType:     mavcodec.MAVMissionTypeMission,
		OpaqueID:        0,
	}}
}

func (m *missionController) handleMissionRequestInt(peer missionPeer, msg mavcodec.MissionRequestInt) []mavcodec.Message {
	if msg.MissionType != mavcodec.MAVMissionTypeMission {
		return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionUnsupported)}
	}
	if int(msg.Seq) >= len(m.store) {
		return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionInvalidSequence)}
	}
	wire := m.store[msg.Seq].wire
	wire.TargetSystem = peer.sysID
	wire.TargetComponent = peer.compID
	wire.Current = 0
	return []mavcodec.Message{wire}
}

func (m *missionController) handleMissionClearAll(now time.Time, peer missionPeer, msg mavcodec.MissionClearAll) ([]mavcodec.Message, bool) {
	if msg.MissionType != mavcodec.MAVMissionTypeMission {
		return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionUnsupported)}, false
	}
	if m.runnerState == missionRunnerRunning {
		return []mavcodec.Message{buildMissionAck(peer, mavcodec.MAVMissionDenied)}, false
	}
	m.staging = nil
	m.hasRepeatAckPeer = false
	m.repeatAckPeer = missionPeer{}
	m.store = nil
	m.runnerState = missionRunnerIdle
	m.currentSeq = 0
	m.lastSeq = 0
	m.hasLegStart = false
	m.legStartNE = [2]float64{}
	return []mavcodec.Message{
		buildMissionAck(peer, mavcodec.MAVMissionAccepted),
		m.burstMissionCurrent(now),
	}, true
}

func (m *missionController) cancelStagingForRun() (mavcodec.Message, bool) {
	m.hasRepeatAckPeer = false
	m.repeatAckPeer = missionPeer{}
	if m.staging == nil {
		return nil, false
	}
	peer := m.staging.peer
	m.staging = nil
	return buildMissionAck(peer, mavcodec.MAVMissionOperationCancelled), true
}

func (m *missionController) start(
	now time.Time,
	firstParam, lastParam float32,
	extraParams [5]float32,
	poseNE [2]float64,
	domain mavcodec.VehicleDomain,
) ([2]float64, []mavcodec.Message, uint8) {
	for _, p := range extraParams {
		if p != 0.0 {
			return [2]float64{}, nil, mavcodec.MAVResultDenied
		}
	}
	if len(m.store) == 0 {
		return [2]float64{}, nil, mavcodec.MAVResultDenied
	}
	count := uint16(len(m.store))
	first, ok := exactU16(firstParam)
	if !ok || first >= count {
		return [2]float64{}, nil, mavcodec.MAVResultDenied
	}
	var last uint16
	if lastParam == 0.0 {
		last = count - 1
	} else {
		l, ok := exactU16(lastParam)
		if !ok || l < first || l >= count {
			return [2]float64{}, nil, mavcodec.MAVResultDenied
		}
		last = l
	}

	var extra []mavcodec.Message
	if cancelMsg, hadStaging := m.cancelStagingForRun(); hadStaging {
		extra = append(extra, cancelMsg)
	}
	m.runnerState = missionRunnerRunning
	m.currentSeq = first
	m.lastSeq = last
	m.hasLegStart = true
	m.legStartNE = poseNE
	velNE := m.computeInitialVelocity(poseNE, domain)
	extra = append(extra, m.burstMissionCurrent(now))
	return velNE, extra, mavcodec.MAVResultAccepted
}

func (m *missionController) pause(now time.Time) ([]mavcodec.Message, uint8) {
	switch m.runnerState {
	case missionRunnerRunning:
		m.runnerState = missionRunnerPaused
		return []mavcodec.Message{m.burstMissionCurrent(now)}, mavcodec.MAVResultAccepted
	case missionRunnerPaused:
		return nil, mavcodec.MAVResultAccepted
	default:
		return nil, mavcodec.MAVResultDenied
	}
}

func (m *missionController) resume(
	now time.Time,
	poseNE [2]float64,
	domain mavcodec.VehicleDomain,
) ([2]float64, []mavcodec.Message, uint8) {
	if m.runnerState != missionRunnerPaused || len(m.store) == 0 {
		return [2]float64{}, nil, mavcodec.MAVResultDenied
	}
	var extra []mavcodec.Message
	if cancelMsg, hadStaging := m.cancelStagingForRun(); hadStaging {
		extra = append(extra, cancelMsg)
	}
	m.runnerState = missionRunnerRunning
	m.hasLegStart = true
	m.legStartNE = poseNE
	velNE := m.computeInitialVelocity(poseNE, domain)
	extra = append(extra, m.burstMissionCurrent(now))
	return velNE, extra, mavcodec.MAVResultAccepted
}

func (m *missionController) setCurrent(
	now time.Time,
	seqParam, resetParam float32,
	hasPose bool,
	poseNE [2]float64,
	domain mavcodec.VehicleDomain,
) ([2]float64, bool, []mavcodec.Message, uint8) {
	if !(resetParam == 0.0 || resetParam == 1.0) {
		return [2]float64{}, false, nil, mavcodec.MAVResultDenied
	}
	seqF64 := float64(seqParam)
	if math.IsNaN(seqF64) || math.IsInf(seqF64, 0) || math.Trunc(seqF64) != seqF64 {
		return [2]float64{}, false, nil, mavcodec.MAVResultDenied
	}
	maxValid := float64(len(m.store))
	if len(m.store) == 0 || seqF64 < -1.0 || seqF64 >= maxValid {
		return [2]float64{}, false, nil, mavcodec.MAVResultFailed
	}
	seqInt := int(seqF64)
	if seqInt >= 0 {
		selected := uint16(seqInt)
		m.currentSeq = selected
		if selected > m.lastSeq {
			m.lastSeq = selected
		}
		m.hasLegStart = hasPose
		if hasPose {
			m.legStartNE = poseNE
		} else {
			m.legStartNE = [2]float64{}
		}
	}
	if resetParam == 1.0 && m.runnerState == missionRunnerCompleted {
		m.runnerState = missionRunnerPaused
	}
	var (
		velNE      [2]float64
		updateMode bool
	)
	if m.runnerState == missionRunnerRunning && hasPose {
		velNE = m.computeInitialVelocity(poseNE, domain)
		updateMode = true
	}
	return velNE, updateMode, []mavcodec.Message{m.burstMissionCurrent(now)}, mavcodec.MAVResultAccepted
}

func (m *missionController) pauseFromTakeover(now time.Time) (mavcodec.MissionCurrent, bool) {
	if m.runnerState == missionRunnerRunning {
		m.runnerState = missionRunnerPaused
		return m.burstMissionCurrent(now), true
	}
	return mavcodec.MissionCurrent{}, false
}

func (m *missionController) disarmToIdle(now time.Time) (bool, mavcodec.MissionCurrent, bool) {
	wasRunning := m.runnerState == missionRunnerRunning
	var defaultLast uint16
	if len(m.store) > 0 {
		defaultLast = uint16(len(m.store) - 1)
	}
	changed := m.runnerState != missionRunnerIdle ||
		m.currentSeq != 0 ||
		m.lastSeq != defaultLast ||
		m.hasLegStart
	if changed {
		m.runnerState = missionRunnerIdle
		m.currentSeq = 0
		m.lastSeq = defaultLast
		m.hasLegStart = false
		m.legStartNE = [2]float64{}
		return wasRunning, m.burstMissionCurrent(now), true
	}
	return false, mavcodec.MissionCurrent{}, false
}

// stepGuidance evaluates 2D Pure Pursuit arrival and commanded North-East propulsion
// velocity while Running. completed reports whether the run transitioned to HoldPosition.
func (m *missionController) stepGuidance(
	now time.Time,
	poseNE [2]float64,
	domain mavcodec.VehicleDomain,
) (velNE [2]float64, completed bool, active bool, msgs []mavcodec.Message) {
	if m.runnerState != missionRunnerRunning || len(m.store) == 0 {
		return [2]float64{}, false, false, nil
	}
	cruiseSpeed, defaultAcceptR, ok := domainGuidanceDefaults(domain)
	if !ok {
		return [2]float64{}, false, false, nil
	}
	for iter := 0; iter <= len(m.store); iter++ {
		if int(m.currentSeq) >= len(m.store) {
			break
		}
		wp := m.store[m.currentSeq]
		targetNE := wp.posNE
		acceptR := effectiveAcceptRadiusM(defaultAcceptR, wp.wire.Param2)
		dist := math.Hypot(targetNE[0]-poseNE[0], targetNE[1]-poseNE[1])
		if dist <= acceptR {
			msgs = append(msgs, mavcodec.MissionItemReached{Seq: m.currentSeq})
			if m.currentSeq >= m.lastSeq {
				m.runnerState = missionRunnerCompleted
				m.hasLegStart = false
				m.legStartNE = [2]float64{}
				msgs = append(msgs, m.burstMissionCurrent(now))
				return [2]float64{}, true, false, msgs
			}
			m.hasLegStart = true
			m.legStartNE = targetNE
			m.currentSeq++
			msgs = append(msgs, m.burstMissionCurrent(now))
			continue
		}
		legStart := poseNE
		if m.hasLegStart {
			legStart = m.legStartNE
		}
		v := purePursuitVelocityNE(legStart, targetNE, poseNE, cruiseSpeed, acceptR)
		return v, false, true, msgs
	}
	return [2]float64{}, true, false, msgs
}

func (m *missionController) computeInitialVelocity(poseNE [2]float64, domain mavcodec.VehicleDomain) [2]float64 {
	cruiseSpeed, defaultAcceptR, ok := domainGuidanceDefaults(domain)
	if !ok || int(m.currentSeq) >= len(m.store) {
		return [2]float64{}
	}
	wp := m.store[m.currentSeq]
	acceptR := effectiveAcceptRadiusM(defaultAcceptR, wp.wire.Param2)
	if math.Hypot(wp.posNE[0]-poseNE[0], wp.posNE[1]-poseNE[1]) <= acceptR {
		return [2]float64{}
	}
	legStart := poseNE
	if m.hasLegStart {
		legStart = m.legStartNE
	}
	return purePursuitVelocityNE(legStart, wp.posNE, poseNE, cruiseSpeed, acceptR)
}

// validateMissionItem validates a #73 MISSION_ITEM_INT in exact bbstack contract § 2 field order.
func validateMissionItem(expectedSeq uint16, item mavcodec.MissionItemInt) (uint8, bool) {
	if item.MissionType != mavcodec.MAVMissionTypeMission {
		return mavcodec.MAVMissionUnsupported, false
	}
	if item.Seq != expectedSeq {
		return mavcodec.MAVMissionInvalidSequence, false
	}
	if item.Command != mavcodec.MAVCmdNavWaypoint {
		return mavcodec.MAVMissionUnsupported, false
	}
	if item.Frame != mavcodec.MAVFrameGlobalRelativeAltInt && item.Frame != mavcodec.MAVFrameGlobalInt {
		return mavcodec.MAVMissionUnsupportedFrame, false
	}
	if item.X < -maxLatDegE7 || item.X > maxLatDegE7 {
		return mavcodec.MAVMissionInvalidParam5X, false
	}
	if item.Y < -maxLonDegE7 || item.Y > maxLonDegE7 {
		return mavcodec.MAVMissionInvalidParam6Y, false
	}
	if !isFiniteF32(item.Z) {
		return mavcodec.MAVMissionInvalidParam7, false
	}
	if !(isFiniteF32(item.Param1) && item.Param1 == 0.0) {
		return mavcodec.MAVMissionInvalidParam1, false
	}
	if !(isFiniteF32(item.Param2) &&
		(item.Param2 == 0.0 || (item.Param2 >= MinAcceptRadiusOverrideM && item.Param2 <= MaxAcceptRadiusOverrideM))) {
		return mavcodec.MAVMissionInvalidParam2, false
	}
	if !(isFiniteF32(item.Param3) && item.Param3 == 0.0) {
		return mavcodec.MAVMissionInvalidParam3, false
	}
	if math.IsInf(float64(item.Param4), 0) {
		return mavcodec.MAVMissionInvalidParam4, false
	}
	if item.Autocontinue != 1 {
		return mavcodec.MAVMissionInvalid, false
	}
	return mavcodec.MAVMissionAccepted, true
}

func domainGuidanceDefaults(domain mavcodec.VehicleDomain) (float64, float64, bool) {
	switch domain {
	case mavcodec.DomainRover:
		return RoverDefaultCruiseSpeedMPS, RoverDefaultAcceptRadiusM, true
	case mavcodec.DomainSurfaceBoat:
		return BoatDefaultCruiseSpeedMPS, BoatDefaultAcceptRadiusM, true
	default:
		return 0, 0, false
	}
}

func effectiveAcceptRadiusM(defaultRadiusM float64, param2 float32) float64 {
	if param2 > 0.0 && isFiniteF32(param2) {
		return float64(param2)
	}
	return defaultRadiusM
}

// purePursuitVelocityNE implements first-principles 2D planar line-segment Pure Pursuit
// velocity generation (Coulter 1992), projecting posNE onto segment legStartNE -> targetNE
// and intersecting lookahead circle L_d = max(2*cruiseSpeed, max(acceptRadius, 0.5)) forward
// along [0, segLen] (or aiming at the closest segment point when e_perp > L_d).
func purePursuitVelocityNE(
	legStartNE, targetNE, posNE [2]float64,
	cruiseSpeedMPS, acceptRadiusM float64,
) [2]float64 {
	for _, v := range [8]float64{
		legStartNE[0], legStartNE[1],
		targetNE[0], targetNE[1],
		posNE[0], posNE[1],
		cruiseSpeedMPS, acceptRadiusM,
	} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return [2]float64{}
		}
	}
	if cruiseSpeedMPS <= 0.0 {
		return [2]float64{}
	}

	lookaheadM := math.Max(2.0*cruiseSpeedMPS, math.Max(acceptRadiusM, 0.5))
	abN := targetNE[0] - legStartNE[0]
	abE := targetNE[1] - legStartNE[1]
	segLen := math.Hypot(abN, abE)

	var lookaheadPt [2]float64
	if segLen <= degenerateDistM {
		lookaheadPt = targetNE
	} else {
		uN := abN / segLen
		uE := abE / segLen
		sLine := (posNE[0]-legStartNE[0])*uN + (posNE[1]-legStartNE[1])*uE
		footN := legStartNE[0] + sLine*uN
		footE := legStartNE[1] + sLine*uE
		ePerp := math.Hypot(posNE[0]-footN, posNE[1]-footE)
		if ePerp <= lookaheadM {
			along := math.Sqrt(math.Max(0.0, lookaheadM*lookaheadM-ePerp*ePerp))
			sLook := clampF64(sLine+along, 0.0, segLen)
			lookaheadPt = [2]float64{
				legStartNE[0] + sLook*uN,
				legStartNE[1] + sLook*uE,
			}
		} else {
			sClamped := clampF64(sLine, 0.0, segLen)
			lookaheadPt = [2]float64{
				legStartNE[0] + sClamped*uN,
				legStartNE[1] + sClamped*uE,
			}
		}
	}

	dN := lookaheadPt[0] - posNE[0]
	dE := lookaheadPt[1] - posNE[1]
	dNorm := math.Hypot(dN, dE)
	if dNorm > degenerateDistM {
		vx := cleanZero(float64(float32(cruiseSpeedMPS * dN / dNorm)))
		vy := cleanZero(float64(float32(cruiseSpeedMPS * dE / dNorm)))
		return [2]float64{vx, vy}
	}
	return [2]float64{}
}

// unprojectWaypointNE converts integer WGS-84 (latE7, lonE7) into local tangent-plane
// [northM, eastM] meters relative to originLLA (inverse of LocalNEDToLLA / bbsim Wgs84Origin).
func unprojectWaypointNE(latE7, lonE7 int32, originLLA [3]float64) [2]float64 {
	lat0Deg, lon0Deg, alt0M := originLLA[0], originLLA[1], originLLA[2]
	lat0Rad := lat0Deg * math.Pi / 180.0
	sinLat := math.Sin(lat0Rad)
	denomSq := 1.0 - wgs84EccentricitySq*sinLat*sinLat
	denom := math.Sqrt(denomSq)
	primeVerticalM := wgs84SemiMajorM / denom
	meridionalM := (wgs84SemiMajorM * (1.0 - wgs84EccentricitySq)) / (denomSq * denom)
	cosLat0 := math.Max(math.Cos(lat0Rad), 1e-9)

	latDeg := float64(latE7) * 1.0e-7
	lonDeg := float64(lonE7) * 1.0e-7
	dLatRad := (latDeg - lat0Deg) * (math.Pi / 180.0)
	dLonRad := math.Remainder((lonDeg-lon0Deg)*(math.Pi/180.0), 2.0*math.Pi)

	northM := dLatRad * (meridionalM + alt0M)
	eastM := dLonRad * (primeVerticalM + alt0M) * cosLat0
	return [2]float64{cleanZero(northM), cleanZero(eastM)}
}

func buildMissionAck(peer missionPeer, ackType uint8) mavcodec.MissionAck {
	return mavcodec.MissionAck{
		TargetSystem:    peer.sysID,
		TargetComponent: peer.compID,
		Type:            ackType,
		MissionType:     mavcodec.MAVMissionTypeMission,
		OpaqueID:        0,
	}
}

func buildMissionRequestInt(peer missionPeer, seq uint16) mavcodec.MissionRequestInt {
	return mavcodec.MissionRequestInt{
		Seq:             seq,
		TargetSystem:    peer.sysID,
		TargetComponent: peer.compID,
		MissionType:     mavcodec.MAVMissionTypeMission,
	}
}

func missionItemMatchesCommitted(incoming, committed mavcodec.MissionItemInt) bool {
	return incoming.Seq == committed.Seq &&
		incoming.MissionType == committed.MissionType &&
		incoming.Command == committed.Command &&
		incoming.Frame == committed.Frame &&
		incoming.TargetSystem == committed.TargetSystem &&
		incoming.TargetComponent == committed.TargetComponent &&
		incoming.Autocontinue == committed.Autocontinue &&
		incoming.X == committed.X &&
		incoming.Y == committed.Y &&
		math.Float32bits(incoming.Z) == math.Float32bits(committed.Z) &&
		math.Float32bits(incoming.Param1) == math.Float32bits(committed.Param1) &&
		math.Float32bits(incoming.Param2) == math.Float32bits(committed.Param2) &&
		math.Float32bits(incoming.Param3) == math.Float32bits(committed.Param3) &&
		math.Float32bits(incoming.Param4) == math.Float32bits(committed.Param4)
}

func exactU16(val float32) (uint16, bool) {
	v := float64(val)
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0.0 || v > float64(math.MaxUint16) || math.Trunc(v) != v {
		return 0, false
	}
	return uint16(v), true
}

func isFiniteF32(val float32) bool {
	v := float64(val)
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func clampF64(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func absDiffU64(a, b uint64) uint64 {
	if a >= b {
		return a - b
	}
	return b - a
}

// exemptFromStartClockBound matches bbnav MavlinkEdgeAdapter::exempt_from_start_clock_bound:
// stop commands and heartbeats skip the 5 s start-command clock bound and startup watermark;
// every other frame (including #84, non-stop DO_SET_MODE, 300, 193(1), 224, and MISSION_*) is held to it.
func exemptFromStartClockBound(domain mavcodec.VehicleDomain, msg mavcodec.Message) bool {
	switch m := msg.(type) {
	case mavcodec.Heartbeat:
		return true
	case mavcodec.CommandLong:
		switch m.Command {
		case mavcodec.MAVCmdNavLoiterUnlim:
			return true
		case mavcodec.MAVCmdComponentArmDisarm:
			return m.Param1 == 0.0
		case mavcodec.MAVCmdDoPauseContinue:
			return allCommandParamsFinite(m) && m.Param1 == 0.0
		case mavcodec.MAVCmdDoSetMode:
			cmKind, ok := decodeSetModeParam2(m.Param2, domain)
			return ok && cmKind == mavcodec.ModeHoldPosition
		default:
			return false
		}
	default:
		return false
	}
}

func decodeSetModeParam2(param2 float32, expectedDomain mavcodec.VehicleDomain) (mavcodec.CompanionMode, bool) {
	p2 := float64(param2)
	if math.IsNaN(p2) || math.IsInf(p2, 0) || p2 < 1.0 || p2 >= 4_294_967_296.0 || math.Trunc(p2) != p2 {
		return 0, false
	}
	word := uint32(p2)
	if float32(word) != param2 {
		return 0, false
	}
	cm, err := mavcodec.DecodeCustomMode(word)
	if err != nil || cm.Domain != expectedDomain || cm.CompanionMode == mavcodec.ModeDisarmed {
		return 0, false
	}
	return cm.CompanionMode, true
}
