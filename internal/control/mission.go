package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/uxsvocab"
)

const (
	// MissionUploadFrontDoorPath is the guarded same-origin HTTP POST endpoint for 1..=128 0xB1 mission uploads.
	MissionUploadFrontDoorPath = "/control/mission/upload"
	// MissionDownloadFrontDoorPath is the guarded same-origin HTTP POST endpoint for read-only 0xB1 mission downloads.
	MissionDownloadFrontDoorPath = "/control/mission/download"
	// MissionClearFrontDoorPath is the guarded same-origin HTTP POST endpoint for #45 MISSION_CLEAR_ALL.
	MissionClearFrontDoorPath = "/control/mission/clear"

	// MaxMissionUploadBodyBytes caps inbound JSON request bodies on POST /control/mission/upload at 64 KiB.
	MaxMissionUploadBodyBytes = 64 * 1024

	// MaxMissionWaypoints is the maximum stored 0xB1 mission waypoint count (1..=128).
	MaxMissionWaypoints = 128

	// DefaultMissionRetryInterval is the GCS retry cadence for #44/#43/#51/#45 and final #73.
	DefaultMissionRetryInterval = 300 * time.Millisecond
	// DefaultMissionStepTimeout bounds each mission transfer handshake step from last forward progress.
	DefaultMissionStepTimeout = 1500 * time.Millisecond

	// MissionFrameGlobalRelativeAltInt selects MIT common.xml MAV_FRAME_GLOBAL_RELATIVE_ALT_INT (6, default).
	MissionFrameGlobalRelativeAltInt = "global-relative-alt-int"
	// MissionFrameGlobalInt selects MIT common.xml MAV_FRAME_GLOBAL_INT (5).
	MissionFrameGlobalInt = "global-int"

	minMissionLatE7          int64   = -900_000_000
	maxMissionLatE7          int64   = 900_000_000
	minMissionLonE7          int64   = -1_800_000_000
	maxMissionLonE7          int64   = 1_800_000_000
	minMissionAcceptRadiusM  float32 = 0.5
	maxMissionAcceptRadiusM  float32 = 50.0
	unsignedLoopbackDelivery uint64  = 256
	// signedPeerMissionClockBoundTicks is the 5-second (500,000 * 10 µs) MAVLink v2 signing clock
	// bound enforced by 0xB1 IngressNetworkSigned peers on MISSION_* frames: once a verified peer
	// timestamp exceeds an unanswered request's outbound timestamp by > 500,000 ticks, the peer
	// refuses that request and any earlier reply has SigTimestamp <= stepStartSigTs.
	signedPeerMissionClockBoundTicks uint64 = 500_000
	// signedPeerUploadTimeoutTicks is the 1.5-second (150,000 * 10 µs) 0xB1 vehicle upload staging
	// timeout (MissionUploadTimeout) after which an unclosed upload staging session expires.
	signedPeerUploadTimeoutTicks uint64 = 150_000
)

// SignedFrameSender optionally returns the outbound MAVLink v2 signing timestamp stamped on frame.
type SignedFrameSender interface {
	FrameSender
	SendFrameWithTimestamp(frame mavcodec.Frame, peer netip.AddrPort) (uint64, bool, error)
}

// MissionWaypoint encodes one 0xB1 integer-coordinate waypoint on /control/mission/{upload,download}.
type MissionWaypoint struct {
	Seq           *uint16  `json:"seq,omitempty"`
	Frame         string   `json:"frame,omitempty"`
	LatE7         int32    `json:"lat_e7"`
	LonE7         int32    `json:"lon_e7"`
	AltM          float64  `json:"alt_m"`
	AcceptRadiusM float64  `json:"accept_radius_m,omitempty"`
	YawDeg        *float64 `json:"yaw_deg"`

	decodedFromJSON bool
	hasSeq          bool
	rawSeq          string
	hasLat          bool
	rawLat          string
	hasLon          bool
	rawLon          string
}

// UnmarshalJSON decodes MissionWaypoint while preserving exact RFC 8259 numeric tokens
// for seq, lat_e7, and lon_e7 so bbstack § 2 validation reports deterministic MAV_MISSION_RESULT codes.
func (w *MissionWaypoint) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON waypoint object")
	}
	type wireWaypoint struct {
		Seq           json.RawMessage `json:"seq"`
		Frame         string          `json:"frame"`
		LatE7         json.RawMessage `json:"lat_e7"`
		LonE7         json.RawMessage `json:"lon_e7"`
		AltM          *float64        `json:"alt_m"`
		AcceptRadiusM *float64        `json:"accept_radius_m"`
		YawDeg        *float64        `json:"yaw_deg"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var wire wireWaypoint
	if err := dec.Decode(&wire); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON content in waypoint")
	}

	out := MissionWaypoint{
		Frame:           wire.Frame,
		YawDeg:          wire.YawDeg,
		decodedFromJSON: true,
	}
	if wire.AltM != nil {
		out.AltM = *wire.AltM
	}
	if wire.AcceptRadiusM != nil {
		out.AcceptRadiusM = *wire.AcceptRadiusM
	}

	rawSeq := bytes.TrimSpace(wire.Seq)
	if len(rawSeq) > 0 && !bytes.Equal(rawSeq, []byte("null")) {
		tok := string(rawSeq)
		if !isJSONNumberStart(tok) {
			return errors.New("waypoint seq must be a JSON number")
		}
		out.hasSeq = true
		out.rawSeq = tok
		if v, ok := parseExactJSONInt64Token(tok, 0, math.MaxUint16); ok {
			u16 := uint16(v)
			out.Seq = &u16
		}
	}

	rawLat := bytes.TrimSpace(wire.LatE7)
	if len(rawLat) == 0 || bytes.Equal(rawLat, []byte("null")) {
		return errors.New("waypoint lat_e7 is required")
	}
	latTok := string(rawLat)
	if !isJSONNumberStart(latTok) {
		return errors.New("waypoint lat_e7 must be a JSON number")
	}
	out.hasLat = true
	out.rawLat = latTok
	if v, ok := parseExactJSONInt64Token(latTok, math.MinInt32, math.MaxInt32); ok {
		out.LatE7 = int32(v)
	}

	rawLon := bytes.TrimSpace(wire.LonE7)
	if len(rawLon) == 0 || bytes.Equal(rawLon, []byte("null")) {
		return errors.New("waypoint lon_e7 is required")
	}
	lonTok := string(rawLon)
	if !isJSONNumberStart(lonTok) {
		return errors.New("waypoint lon_e7 must be a JSON number")
	}
	out.hasLon = true
	out.rawLon = lonTok
	if v, ok := parseExactJSONInt64Token(lonTok, math.MinInt32, math.MaxInt32); ok {
		out.LonE7 = int32(v)
	}

	*w = out
	return nil
}

func isJSONNumberStart(tok string) bool {
	if len(tok) == 0 {
		return false
	}
	c := tok[0]
	return c == '-' || (c >= '0' && c <= '9')
}

func parseExactJSONInt64Token(s string, minVal, maxVal int64) (int64, bool) {
	if exceedsJSONIntTokenBounds(s, maxInt64JSONTokenLen, maxInt64JSONTokenExp) {
		return 0, false
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || !r.IsInt() || !r.Num().IsInt64() {
		return 0, false
	}
	v := r.Num().Int64()
	if v < minVal || v > maxVal {
		return 0, false
	}
	return v, true
}

func missionNoSpaceError(count int) *ControlError {
	return &ControlError{
		Status:  http.StatusBadRequest,
		Code:    "mission_no_space",
		Message: fmt.Sprintf("mission upload waypoint count %d exceeds %d (MAV_MISSION_NO_SPACE)", count, MaxMissionWaypoints),
	}
}

type wireMissionWaypoints []MissionWaypoint

func (s *wireMissionWaypoints) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		*s = nil
		return nil
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(trimmed, &rawItems); err != nil {
		return err
	}
	if len(rawItems) > MaxMissionWaypoints {
		return missionNoSpaceError(len(rawItems))
	}
	decoded := make([]MissionWaypoint, len(rawItems))
	for i, rawItem := range rawItems {
		if err := json.Unmarshal(rawItem, &decoded[i]); err != nil {
			return err
		}
	}
	*s = decoded
	return nil
}

type wireMissionUploadRequest struct {
	VehicleID string               `json:"vehicle_id,omitempty"`
	SysID     uint8                `json:"sysid,omitempty"`
	Items     wireMissionWaypoints `json:"items"`
}

// MissionUploadRequest is the JSON payload for POST /control/mission/upload.
type MissionUploadRequest struct {
	VehicleID string            `json:"vehicle_id,omitempty"`
	SysID     uint8             `json:"sysid,omitempty"`
	Items     []MissionWaypoint `json:"items"`
}

// MissionUploadResult is returned by UploadMission after same-slot read-back confirms the committed plan.
type MissionUploadResult struct {
	VehicleID   string `json:"vehicle_id,omitempty"`
	EntityID    string `json:"entity_id,omitempty"`
	Endpoint    string `json:"endpoint,omitempty"`
	SysID       uint8  `json:"sysid"`
	Count       int    `json:"count"`
	CommitAfter string `json:"commit_after"`
}

// MissionDownloadRequest is the JSON payload for POST /control/mission/download.
type MissionDownloadRequest struct {
	VehicleID string `json:"vehicle_id,omitempty"`
	SysID     uint8  `json:"sysid,omitempty"`
}

// MissionDownloadResult is returned by DownloadMission with the vehicle's committed 0..=128 waypoints.
type MissionDownloadResult struct {
	VehicleID string            `json:"vehicle_id,omitempty"`
	EntityID  string            `json:"entity_id,omitempty"`
	Endpoint  string            `json:"endpoint,omitempty"`
	SysID     uint8             `json:"sysid"`
	Count     int               `json:"count"`
	Items     []MissionWaypoint `json:"items"`
}

// MissionClearRequest is the JSON payload for POST /control/mission/clear.
type MissionClearRequest struct {
	VehicleID string `json:"vehicle_id,omitempty"`
	SysID     uint8  `json:"sysid,omitempty"`
}

// MissionClearResult is returned by ClearMission after same-slot read-back confirms an empty store.
type MissionClearResult struct {
	VehicleID string `json:"vehicle_id,omitempty"`
	EntityID  string `json:"entity_id,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	SysID     uint8  `json:"sysid"`
}

type missionTransferOp struct {
	vkey       string
	sysid      uint8
	sessionGen uint64
	peer       netip.AddrPort
	inbox      chan mavlink.MissionReplyFrame
	abortOnce  chan error
}

func newMissionTransferOp(vkey string, sysid uint8, sessionGen uint64, peer netip.AddrPort) *missionTransferOp {
	return &missionTransferOp{
		vkey:       vkey,
		sysid:      sysid,
		sessionGen: sessionGen,
		peer:       peer,
		inbox:      make(chan mavlink.MissionReplyFrame, 64),
		abortOnce:  make(chan error, 1),
	}
}

func (op *missionTransferOp) abort(err error) {
	if op == nil || err == nil {
		return
	}
	select {
	case op.abortOnce <- err:
	default:
	}
}

type unsignedOutstandingSend struct {
	linkEpoch    uint64
	minSendOrder uint64
	maxSendOrder uint64
	hasEmitBound bool
	maxEmitOrder uint64
}

type missionSessionState struct {
	sessionGen uint64
	peer       netip.AddrPort

	hasUnansweredSignedList   bool
	unansweredSignedListOutTs uint64
	hasUnansweredSignedItem   [MaxMissionWaypoints]bool
	unansweredSignedItemOutTs [MaxMissionWaypoints]uint64
	hasUnclosedSignedUpload   bool
	unclosedSignedUploadOutTs uint64

	hasUnclosedUnsignedUpload      bool
	unclosedUnsignedUploadEpoch    uint64
	unclosedUnsignedUploadOrder    uint64
	unclosedUnsignedUploadExpireAt time.Time

	unansweredUnsignedList []unsignedOutstandingSend
	unansweredUnsignedItem [MaxMissionWaypoints][]unsignedOutstandingSend
}

func expireSignedMissionStateLocked(st *missionSessionState, stepStartSigTs uint64) {
	if st == nil || stepStartSigTs == 0 {
		return
	}
	if st.hasUnansweredSignedList &&
		st.unansweredSignedListOutTs > 0 &&
		stepStartSigTs > st.unansweredSignedListOutTs &&
		stepStartSigTs-st.unansweredSignedListOutTs > signedPeerMissionClockBoundTicks {
		st.hasUnansweredSignedList = false
		st.unansweredSignedListOutTs = 0
	}
	for i := range st.hasUnansweredSignedItem {
		if st.hasUnansweredSignedItem[i] &&
			st.unansweredSignedItemOutTs[i] > 0 &&
			stepStartSigTs > st.unansweredSignedItemOutTs[i] &&
			stepStartSigTs-st.unansweredSignedItemOutTs[i] > signedPeerMissionClockBoundTicks {
			st.hasUnansweredSignedItem[i] = false
			st.unansweredSignedItemOutTs[i] = 0
		}
	}
	if st.hasUnclosedSignedUpload &&
		st.unclosedSignedUploadOutTs > 0 &&
		stepStartSigTs > st.unclosedSignedUploadOutTs &&
		stepStartSigTs-st.unclosedSignedUploadOutTs > signedPeerMissionClockBoundTicks+signedPeerUploadTimeoutTicks {
		st.hasUnclosedSignedUpload = false
		st.unclosedSignedUploadOutTs = 0
	}
}

const signedMissionTicksPerMs uint64 = 100 // 100 * 10 µs MAVLink v2 signing ticks = 1 ms

func signedMissionLockoutRemainingMs(outTs, stepStartSigTs uint64) uint64 {
	const minClearTicks = signedPeerMissionClockBoundTicks + 1
	if outTs == 0 || stepStartSigTs == 0 {
		return (minClearTicks + signedMissionTicksPerMs - 1) / signedMissionTicksPerMs
	}
	if stepStartSigTs > outTs {
		elapsed := stepStartSigTs - outTs
		if elapsed > signedPeerMissionClockBoundTicks {
			return 0
		}
		return (minClearTicks - elapsed + signedMissionTicksPerMs - 1) / signedMissionTicksPerMs
	}
	return (outTs - stepStartSigTs + minClearTicks + signedMissionTicksPerMs - 1) / signedMissionTicksPerMs
}

func checkSignedListLatchLocked(st *missionSessionState, stepStartSigTs uint64) error {
	expireSignedMissionStateLocked(st, stepStartSigTs)
	if !st.hasUnansweredSignedList {
		return nil
	}
	remMs := signedMissionLockoutRemainingMs(st.unansweredSignedListOutTs, stepStartSigTs)
	return missionCommitUnknownErr(fmt.Sprintf("prior unanswered signed #43 MISSION_REQUEST_LIST remains unfenced (%d ms remaining)", remMs))
}

func checkSignedItemLatchLocked(st *missionSessionState, itemSeq uint16, stepStartSigTs uint64) error {
	expireSignedMissionStateLocked(st, stepStartSigTs)
	if !st.hasUnansweredSignedItem[itemSeq] {
		return nil
	}
	remMs := signedMissionLockoutRemainingMs(st.unansweredSignedItemOutTs[itemSeq], stepStartSigTs)
	return missionCommitUnknownErr(fmt.Sprintf("prior unanswered signed #51 MISSION_REQUEST_INT(%d) remains unfenced (%d ms remaining)", itemSeq, remMs))
}

func expireUnsignedUploadStateLocked(st *missionSessionState, linkEpoch, stepStartOrder uint64, monoNow time.Time) {
	if st == nil || !st.hasUnclosedUnsignedUpload {
		return
	}
	if st.unclosedUnsignedUploadEpoch != linkEpoch ||
		(stepStartOrder >= st.unclosedUnsignedUploadOrder+unsignedLoopbackDelivery &&
			!monoNow.Before(st.unclosedUnsignedUploadExpireAt)) {
		st.hasUnclosedUnsignedUpload = false
		st.unclosedUnsignedUploadEpoch = 0
		st.unclosedUnsignedUploadOrder = 0
		st.unclosedUnsignedUploadExpireAt = time.Time{}
	}
}

// OnMissionReplyFrame delivers an admitted station-addressed #44/#47/#51/#73 reply from mavlink.Component
// to the active per-<vkey> mission transfer operation without blocking the UDP read loop.
func (s *Service) OnMissionReplyFrame(reply mavlink.MissionReplyFrame) {
	vkey := strings.TrimSpace(reply.VehicleKey)
	normPeer := normalizeControlPeer(reply.PeerAddr)
	if vkey == "" && normPeer.IsValid() && isValidVehicleSysID(reply.SysID) {
		if vk, err := uxsvocab.FormatVehicleKey(normPeer, reply.SysID); err == nil {
			vkey = vk
		}
	}
	if vkey == "" {
		return
	}

	s.mu.Lock()
	if reply.SessionGen > 0 {
		if s.isRetiredSessionLocked(vkey, reply.SessionGen) {
			s.mu.Unlock()
			return
		}
		s.observeSessionGenLocked(vkey, reply.SessionGen)
	}
	op := s.activeMissions[vkey]
	if op == nil ||
		op.sysid != reply.SysID ||
		(op.sessionGen > 0 && reply.SessionGen > 0 && op.sessionGen != reply.SessionGen) ||
		(op.peer.IsValid() && normPeer.IsValid() && op.peer != normPeer) {
		if !reply.Signed && !reply.OrderUncertain {
			if st := s.missionSessions[vkey]; st != nil &&
				(st.sessionGen == 0 || reply.SessionGen == 0 || st.sessionGen == reply.SessionGen) &&
				(!st.peer.IsValid() || !normPeer.IsValid() || st.peer == normPeer) {
				switch m := reply.Message.(type) {
				case mavcodec.MissionCount:
					if m.MissionType == mavcodec.MAVMissionTypeMission {
						accountPreStepUnsignedReply(&st.unansweredUnsignedList, reply)
					}
				case mavcodec.MissionItemInt:
					if m.MissionType == mavcodec.MAVMissionTypeMission && int(m.Seq) < MaxMissionWaypoints {
						accountPreStepUnsignedReply(&st.unansweredUnsignedItem[m.Seq], reply)
					}
				}
			}
		}
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	select {
	case op.inbox <- reply:
	default:
	}
}

func validateMissionWaypoints(sysid uint8, items []MissionWaypoint) ([]mavcodec.MissionItemInt, error) {
	if len(items) == 0 {
		return nil, &ControlError{
			Status:  http.StatusBadRequest,
			Code:    "mission_invalid",
			Message: "mission upload requires 1..128 waypoints (MAV_MISSION_INVALID); use /control/mission/clear to clear",
		}
	}
	if len(items) > MaxMissionWaypoints {
		return nil, missionNoSpaceError(len(items))
	}

	out := make([]mavcodec.MissionItemInt, 0, len(items))
	for i, wp := range items {
		// 1. seq == expected index (MAV_MISSION_INVALID_SEQUENCE).
		if wp.decodedFromJSON && wp.hasSeq {
			seqVal, ok := parseExactJSONInt64Token(wp.rawSeq, 0, math.MaxUint16)
			if !ok || int(seqVal) != i {
				return nil, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "mission_invalid_sequence",
					Message: fmt.Sprintf("waypoint[%d] seq (%s) does not match expected index %d (MAV_MISSION_INVALID_SEQUENCE)", i, wp.rawSeq, i),
				}
			}
		} else if wp.Seq != nil && int(*wp.Seq) != i {
			return nil, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "mission_invalid_sequence",
				Message: fmt.Sprintf("waypoint[%d] seq (%d) does not match expected index %d (MAV_MISSION_INVALID_SEQUENCE)", i, *wp.Seq, i),
			}
		}

		// 2. frame in {global-relative-alt-int (default), global-int} (MAV_MISSION_UNSUPPORTED_FRAME).
		var wireFrame uint8
		switch strings.ToLower(strings.TrimSpace(wp.Frame)) {
		case "", MissionFrameGlobalRelativeAltInt:
			wireFrame = mavcodec.MAVFrameGlobalRelativeAltInt
		case MissionFrameGlobalInt:
			wireFrame = mavcodec.MAVFrameGlobalInt
		default:
			return nil, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "mission_unsupported_frame",
				Message: fmt.Sprintf("waypoint[%d] frame %q is unsupported (MAV_MISSION_UNSUPPORTED_FRAME)", i, wp.Frame),
			}
		}

		// 3. x / lat_e7 in [-900_000_000, 900_000_000] (MAV_MISSION_INVALID_PARAM5_X).
		var latE7 int32
		if wp.decodedFromJSON {
			v, ok := parseExactJSONInt64Token(wp.rawLat, minMissionLatE7, maxMissionLatE7)
			if !ok {
				return nil, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "mission_invalid_param5_x",
					Message: fmt.Sprintf("waypoint[%d] lat_e7 (%s) must be an exact integer in [-900000000..900000000] (MAV_MISSION_INVALID_PARAM5_X)", i, wp.rawLat),
				}
			}
			latE7 = int32(v)
		} else {
			if int64(wp.LatE7) < minMissionLatE7 || int64(wp.LatE7) > maxMissionLatE7 {
				return nil, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "mission_invalid_param5_x",
					Message: fmt.Sprintf("waypoint[%d] lat_e7 (%d) out of [-900000000..900000000] (MAV_MISSION_INVALID_PARAM5_X)", i, wp.LatE7),
				}
			}
			latE7 = wp.LatE7
		}

		// 4. y / lon_e7 in [-1_800_000_000, 1_800_000_000] (MAV_MISSION_INVALID_PARAM6_Y).
		var lonE7 int32
		if wp.decodedFromJSON {
			v, ok := parseExactJSONInt64Token(wp.rawLon, minMissionLonE7, maxMissionLonE7)
			if !ok {
				return nil, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "mission_invalid_param6_y",
					Message: fmt.Sprintf("waypoint[%d] lon_e7 (%s) must be an exact integer in [-1800000000..1800000000] (MAV_MISSION_INVALID_PARAM6_Y)", i, wp.rawLon),
				}
			}
			lonE7 = int32(v)
		} else {
			if int64(wp.LonE7) < minMissionLonE7 || int64(wp.LonE7) > maxMissionLonE7 {
				return nil, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "mission_invalid_param6_y",
					Message: fmt.Sprintf("waypoint[%d] lon_e7 (%d) out of [-1800000000..1800000000] (MAV_MISSION_INVALID_PARAM6_Y)", i, wp.LonE7),
				}
			}
			lonE7 = wp.LonE7
		}

		// 5. z / alt_m finite f32 (MAV_MISSION_INVALID_PARAM7).
		alt32, okAlt := narrowFiniteFloat32(wp.AltM)
		if !okAlt {
			return nil, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "mission_invalid_param7",
				Message: fmt.Sprintf("waypoint[%d] alt_m must be a finite float32 (MAV_MISSION_INVALID_PARAM7)", i),
			}
		}

		// 6. param2 / accept_radius_m == 0 or in [0.5, 50.0] (MAV_MISSION_INVALID_PARAM2).
		rad32, okRad := narrowFiniteFloat32(wp.AcceptRadiusM)
		if !okRad || (rad32 != 0.0 && (rad32 < minMissionAcceptRadiusM || rad32 > maxMissionAcceptRadiusM)) {
			return nil, &ControlError{
				Status:  http.StatusBadRequest,
				Code:    "mission_invalid_param2",
				Message: fmt.Sprintf("waypoint[%d] accept_radius_m (%v) must be 0 or in [0.5..50.0] (MAV_MISSION_INVALID_PARAM2)", i, wp.AcceptRadiusM),
			}
		}

		// 7. param4 / yaw_deg: nil (or NaN) -> NaN, finite f32 -> f32, ±Inf/overflow -> MAV_MISSION_INVALID_PARAM4.
		yaw32 := float32(math.NaN())
		if wp.YawDeg != nil && !math.IsNaN(*wp.YawDeg) {
			y, okYaw := narrowFiniteFloat32(*wp.YawDeg)
			if !okYaw {
				return nil, &ControlError{
					Status:  http.StatusBadRequest,
					Code:    "mission_invalid_param4",
					Message: fmt.Sprintf("waypoint[%d] yaw_deg must be null or a finite float32 (MAV_MISSION_INVALID_PARAM4)", i),
				}
			}
			yaw32 = cleanZero32(y)
		}

		out = append(out, mavcodec.MissionItemInt{
			Param1:          0,
			Param2:          cleanZero32(rad32),
			Param3:          0,
			Param4:          yaw32,
			X:               latE7,
			Y:               lonE7,
			Z:               cleanZero32(alt32),
			Seq:             uint16(i),
			Command:         mavcodec.MAVCmdNavWaypoint,
			TargetSystem:    sysid,
			TargetComponent: mavcodec.CompIDAutopilot1,
			Frame:           wireFrame,
			Current:         0,
			Autocontinue:    1,
			MissionType:     mavcodec.MAVMissionTypeMission,
		})
	}
	return out, nil
}

func validateReceivedWireMissionItem(expectedSeq uint16, item mavcodec.MissionItemInt, forVerification bool) error {
	failItem := func(code, detail string) error {
		if forVerification {
			return missionCommitUnknownErr(detail)
		}
		return &ControlError{
			Status:  http.StatusBadGateway,
			Code:    code,
			Message: detail,
		}
	}
	if item.Seq != expectedSeq {
		return failItem("mission_invalid_sequence", fmt.Sprintf("vehicle returned out-of-order mission item seq %d (want %d, MAV_MISSION_INVALID_SEQUENCE)", item.Seq, expectedSeq))
	}
	if item.MissionType != mavcodec.MAVMissionTypeMission {
		return failItem("mission_unsupported", fmt.Sprintf("vehicle returned unsupported mission_type %d (MAV_MISSION_UNSUPPORTED)", item.MissionType))
	}
	if item.Command != mavcodec.MAVCmdNavWaypoint {
		return failItem("mission_unsupported", fmt.Sprintf("vehicle returned unsupported mission command %d (MAV_MISSION_UNSUPPORTED)", item.Command))
	}
	if item.Frame != mavcodec.MAVFrameGlobalRelativeAltInt && item.Frame != mavcodec.MAVFrameGlobalInt {
		return failItem("mission_unsupported_frame", fmt.Sprintf("vehicle returned unsupported mission frame %d (MAV_MISSION_UNSUPPORTED_FRAME)", item.Frame))
	}
	if int64(item.X) < minMissionLatE7 || int64(item.X) > maxMissionLatE7 {
		return failItem("mission_invalid_param5_x", fmt.Sprintf("vehicle returned out-of-range mission lat_e7 %d (MAV_MISSION_INVALID_PARAM5_X)", item.X))
	}
	if int64(item.Y) < minMissionLonE7 || int64(item.Y) > maxMissionLonE7 {
		return failItem("mission_invalid_param6_y", fmt.Sprintf("vehicle returned out-of-range mission lon_e7 %d (MAV_MISSION_INVALID_PARAM6_Y)", item.Y))
	}
	if math.IsNaN(float64(item.Z)) || math.IsInf(float64(item.Z), 0) {
		return failItem("mission_invalid_param7", "vehicle returned non-finite mission alt_m (MAV_MISSION_INVALID_PARAM7)")
	}
	if math.IsNaN(float64(item.Param1)) || math.IsInf(float64(item.Param1), 0) || item.Param1 != 0.0 {
		return failItem("mission_invalid_param1", fmt.Sprintf("vehicle returned non-zero or non-finite mission param1 %v (MAV_MISSION_INVALID_PARAM1)", item.Param1))
	}
	if math.IsNaN(float64(item.Param2)) || math.IsInf(float64(item.Param2), 0) ||
		(item.Param2 != 0.0 && (item.Param2 < minMissionAcceptRadiusM || item.Param2 > maxMissionAcceptRadiusM)) {
		return failItem("mission_invalid_param2", fmt.Sprintf("vehicle returned invalid mission accept_radius_m %v (MAV_MISSION_INVALID_PARAM2)", item.Param2))
	}
	if math.IsNaN(float64(item.Param3)) || math.IsInf(float64(item.Param3), 0) || item.Param3 != 0.0 {
		return failItem("mission_invalid_param3", fmt.Sprintf("vehicle returned non-zero or non-finite mission param3 %v (MAV_MISSION_INVALID_PARAM3)", item.Param3))
	}
	if math.IsInf(float64(item.Param4), 0) {
		return failItem("mission_invalid_param4", "vehicle returned non-finite mission yaw_deg (MAV_MISSION_INVALID_PARAM4)")
	}
	if item.Autocontinue != 1 || item.Current > 1 {
		return failItem("mission_invalid", fmt.Sprintf("vehicle returned invalid mission autocontinue=%d current=%d (MAV_MISSION_INVALID)", item.Autocontinue, item.Current))
	}
	return nil
}

func wireItemToWaypoint(item mavcodec.MissionItemInt) (MissionWaypoint, error) {
	if err := validateReceivedWireMissionItem(item.Seq, item, false); err != nil {
		return MissionWaypoint{}, err
	}
	var frameStr string
	switch item.Frame {
	case mavcodec.MAVFrameGlobalRelativeAltInt:
		frameStr = MissionFrameGlobalRelativeAltInt
	case mavcodec.MAVFrameGlobalInt:
		frameStr = MissionFrameGlobalInt
	}
	seq := item.Seq
	var yawPtr *float64
	if !math.IsNaN(float64(item.Param4)) {
		v := float64(cleanZero32(item.Param4))
		yawPtr = &v
	}
	return MissionWaypoint{
		Seq:           &seq,
		Frame:         frameStr,
		LatE7:         item.X,
		LonE7:         item.Y,
		AltM:          float64(cleanZero32(item.Z)),
		AcceptRadiusM: float64(cleanZero32(item.Param2)),
		YawDeg:        yawPtr,
	}, nil
}

func float32EqualOrBothNaN(a, b float32) bool {
	if math.IsNaN(float64(a)) && math.IsNaN(float64(b)) {
		return true
	}
	return math.Float32bits(a) == math.Float32bits(b)
}

func normalizedMissionItemsEqual(want, got []mavcodec.MissionItemInt) bool {
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		a := want[i]
		b := got[i]
		if a.Seq != b.Seq ||
			a.MissionType != b.MissionType ||
			a.Command != b.Command ||
			a.Frame != b.Frame ||
			a.Autocontinue != b.Autocontinue ||
			b.Current != 0 ||
			a.X != b.X ||
			a.Y != b.Y ||
			!float32EqualOrBothNaN(a.Z, b.Z) ||
			!float32EqualOrBothNaN(a.Param1, b.Param1) ||
			!float32EqualOrBothNaN(a.Param2, b.Param2) ||
			!float32EqualOrBothNaN(a.Param3, b.Param3) ||
			!float32EqualOrBothNaN(a.Param4, b.Param4) {
			return false
		}
	}
	return true
}

func mapMissionAckError(ackType uint8) *ControlError {
	switch ackType {
	case mavcodec.MAVMissionDenied:
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "mission_denied",
			Message: "mission transfer denied by vehicle (MAV_MISSION_DENIED)",
		}
	case mavcodec.MAVMissionOperationCancelled:
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "mission_cancelled",
			Message: "mission transfer cancelled on vehicle (MAV_MISSION_OPERATION_CANCELLED)",
		}
	case mavcodec.MAVMissionUnsupportedFrame:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_unsupported_frame",
			Message: "vehicle rejected mission coordinate frame (MAV_MISSION_UNSUPPORTED_FRAME)",
		}
	case mavcodec.MAVMissionUnsupported:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_unsupported",
			Message: "vehicle rejected unsupported mission command or type (MAV_MISSION_UNSUPPORTED)",
		}
	case mavcodec.MAVMissionNoSpace:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_no_space",
			Message: "vehicle mission capacity exceeded (MAV_MISSION_NO_SPACE)",
		}
	case mavcodec.MAVMissionInvalid:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid",
			Message: "vehicle rejected invalid mission payload (MAV_MISSION_INVALID)",
		}
	case mavcodec.MAVMissionInvalidParam1:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_param1",
			Message: "vehicle rejected waypoint param1 (MAV_MISSION_INVALID_PARAM1)",
		}
	case mavcodec.MAVMissionInvalidParam2:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_param2",
			Message: "vehicle rejected waypoint accept_radius_m (MAV_MISSION_INVALID_PARAM2)",
		}
	case mavcodec.MAVMissionInvalidParam3:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_param3",
			Message: "vehicle rejected waypoint param3 (MAV_MISSION_INVALID_PARAM3)",
		}
	case mavcodec.MAVMissionInvalidParam4:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_param4",
			Message: "vehicle rejected waypoint yaw_deg (MAV_MISSION_INVALID_PARAM4)",
		}
	case mavcodec.MAVMissionInvalidParam5X:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_param5_x",
			Message: "vehicle rejected waypoint lat_e7 (MAV_MISSION_INVALID_PARAM5_X)",
		}
	case mavcodec.MAVMissionInvalidParam6Y:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_param6_y",
			Message: "vehicle rejected waypoint lon_e7 (MAV_MISSION_INVALID_PARAM6_Y)",
		}
	case mavcodec.MAVMissionInvalidParam7:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_param7",
			Message: "vehicle rejected waypoint alt_m (MAV_MISSION_INVALID_PARAM7)",
		}
	case mavcodec.MAVMissionInvalidSequence:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_invalid_sequence",
			Message: "vehicle rejected out-of-order waypoint sequence (MAV_MISSION_INVALID_SEQUENCE)",
		}
	default:
		return &ControlError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "mission_error",
			Message: fmt.Sprintf("vehicle rejected mission transfer (MAV_MISSION_ERROR=%d)", ackType),
		}
	}
}

func missionCommitUnknownErr(detail string) *ControlError {
	return &ControlError{
		Status:  http.StatusGatewayTimeout,
		Code:    "mission_commit_unknown",
		Message: detail,
	}
}

func validateMissionTargetAt(sysid uint8, target mavlink.ActuationTarget, ok bool, now time.Time) error {
	if !ok || !target.PeerAddr.IsValid() {
		return &ControlError{
			Status:  http.StatusNotFound,
			Code:    "vehicle_not_admitted",
			Message: fmt.Sprintf("vehicle sysid %d is not admitted", sysid),
		}
	}
	if target.LinkLost {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "vehicle_link_lost",
			Message: fmt.Sprintf("vehicle sysid %d link is silent (LINK LOST)", sysid),
		}
	}
	if target.LinkTier == uxsvocab.LinkTierMeshSupervisory ||
		target.UncertainLinkTier == uxsvocab.LinkTierMeshSupervisory ||
		(target.TeleopUncertain &&
			(target.TeleopUncertainReason == "supervisory_link_only" ||
				target.TeleopUncertainReason == "supervisory_link_tier")) {
		return &ControlError{
			Status:  http.StatusForbidden,
			Code:    "supervisory_link_tier",
			Message: "0xB1 mission transfers are prohibited on mesh-supervisory links",
		}
	}
	normPeer := normalizeControlPeer(target.PeerAddr)
	// shortcut: unsigned /control/mission/* relies on local OS loopback non-duplicating <256-packet delivery because bbnav sitl@c3227154 lacks --mavlink-signing-key-file, upgrade when #170 lands
	if !target.SigningActive && !normPeer.Addr().IsLoopback() {
		return &ControlError{
			Status:  http.StatusForbidden,
			Code:    "unsigned_network_mission_unsupported",
			Message: fmt.Sprintf("vehicle sysid %d peer %s requires MAVLink v2 signing (-mavlink-signing-key-file) for non-loopback mission transfers", sysid, normPeer),
		}
	}
	if target.Authority == uxsvocab.AuthorityDirectCRSFOverride ||
		(target.TeleopUncertain && target.UncertainAuthority == uxsvocab.AuthorityDirectCRSFOverride) {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "authority_preempted",
			Message: "hardware RC pilot override (direct-crsf-override) holds actuator authority",
		}
	}
	if target.Authority == uxsvocab.AuthorityMCUFailsafe ||
		(target.TeleopUncertain &&
			(target.UncertainAuthority == uxsvocab.AuthorityMCUFailsafe ||
				target.TeleopUncertainReason == "authority_preempted")) {
		return &ControlError{
			Status:  http.StatusConflict,
			Code:    "authority_preempted",
			Message: "MCU hardware failsafe (mcu-failsafe) holds actuator authority",
		}
	}
	return validateSigningMotionGate(sysid, target, now)
}

func (s *Service) missionSessionLocked(vkey string, sessionGen uint64, peer netip.AddrPort) *missionSessionState {
	st := s.missionSessions[vkey]
	if st == nil || (sessionGen > 0 && st.sessionGen != sessionGen) || (peer.IsValid() && st.peer.IsValid() && st.peer != peer) {
		st = &missionSessionState{
			sessionGen: sessionGen,
			peer:       peer,
		}
		s.missionSessions[vkey] = st
	}
	return st
}

func (s *Service) beginMissionTransfer(ctx context.Context, reqVehicleID string, reqSysID uint8, checkSignedListLatch bool) (string, uint8, mavlink.ActuationTarget, *missionTransferOp, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", 0, mavlink.ActuationTarget{}, nil, nil, missionCommitUnknownErr("mission transfer cancelled before send")
	}
	resolvedSysID, err := s.validateRequestIdentity(reqVehicleID, reqSysID)
	if err != nil {
		return "", 0, mavlink.ActuationTarget{}, nil, nil, err
	}
	vkey, sysid, target, ok, err := s.resolveNewRequestTarget(reqVehicleID, resolvedSysID, false)
	if err != nil {
		return "", 0, mavlink.ActuationTarget{}, nil, nil, err
	}
	monoNow := s.monoNowFn()
	if err := validateMissionTargetAt(sysid, target, ok, monoNow); err != nil {
		return "", 0, mavlink.ActuationTarget{}, nil, nil, err
	}
	normPeer := normalizeControlPeer(target.PeerAddr)

	now := s.nowFn()
	s.mu.Lock()
	if ctx != nil && ctx.Err() != nil {
		s.mu.Unlock()
		return "", 0, mavlink.ActuationTarget{}, nil, nil, missionCommitUnknownErr("mission transfer cancelled before send")
	}
	if target.SessionGen > 0 {
		if s.isRetiredSessionLocked(vkey, target.SessionGen) {
			s.mu.Unlock()
			return "", 0, mavlink.ActuationTarget{}, nil, nil, &ControlError{
				Status:  http.StatusNotFound,
				Code:    "vehicle_not_admitted",
				Message: fmt.Sprintf("vehicle sysid %d session was evicted", sysid),
			}
		}
		s.observeSessionGenLocked(vkey, target.SessionGen)
	}
	if s.activeMissions[vkey] != nil {
		s.mu.Unlock()
		return "", 0, mavlink.ActuationTarget{}, nil, nil, &ControlError{
			Status:  http.StatusConflict,
			Code:    "mission_transfer_in_flight",
			Message: fmt.Sprintf("a mission transfer is already in flight on vehicle sysid %d", sysid),
		}
	}
	st := s.missionSessionLocked(vkey, target.SessionGen, normPeer)
	if checkSignedListLatch && target.SigningActive {
		if latchErr := checkSignedListLatchLocked(st, target.LastInboundSigTimestamp); latchErr != nil {
			s.mu.Unlock()
			return "", 0, mavlink.ActuationTarget{}, nil, nil, latchErr
		}
	}
	op := newMissionTransferOp(vkey, sysid, target.SessionGen, normPeer)
	s.activeMissions[vkey] = op
	lastHB, seenHB := s.lastGCSHB[vkey]
	shouldSendGCSHB := !seenHB || now.Before(lastHB) || !now.Before(lastHB.Add(s.gcsHeartbeatInterval))
	s.mu.Unlock()

	cleanup := func() {
		s.mu.Lock()
		if s.activeMissions[vkey] == op {
			delete(s.activeMissions, vkey)
		}
		s.mu.Unlock()
		s.signalLeaseWake()
	}

	if shouldSendGCSHB {
		release, gateErr := s.acquireEgressGateWithContext(ctx, vkey, op.abortOnce)
		if gateErr != nil {
			cleanup()
			if ctx != nil && errors.Is(gateErr, ctx.Err()) {
				return "", 0, mavlink.ActuationTarget{}, nil, nil, missionCommitUnknownErr("mission transfer cancelled while awaiting egress gate")
			}
			return "", 0, mavlink.ActuationTarget{}, nil, nil, gateErr
		}
		s.mu.Lock()
		s.lastGCSHB[vkey] = now
		s.mu.Unlock()
		_ = s.sendGCSHeartbeat(target.PeerAddr)
		release()
	}
	s.signalLeaseWake()

	return vkey, sysid, target, op, cleanup, nil
}

func (s *Service) verifyLiveMissionTarget(op *missionTransferOp) (mavlink.ActuationTarget, error) {
	select {
	case err := <-op.abortOnce:
		return mavlink.ActuationTarget{}, err
	default:
	}
	cur, ok := s.lookupPinnedRequestTarget(op.vkey, op.sysid)
	s.mu.Lock()
	retired := op.sessionGen > 0 && s.isSessionGenRetiredLocked(op.vkey, op.sessionGen, cur, ok)
	s.mu.Unlock()
	if retired {
		return mavlink.ActuationTarget{}, &ControlError{
			Status:  http.StatusNotFound,
			Code:    "vehicle_not_admitted",
			Message: fmt.Sprintf("vehicle sysid %d session was evicted during mission transfer", op.sysid),
		}
	}
	if err := validateMissionTargetAt(op.sysid, cur, ok, s.monoNowFn()); err != nil {
		return mavlink.ActuationTarget{}, err
	}
	if normalizeControlPeer(cur.PeerAddr) != op.peer ||
		(op.sessionGen > 0 && cur.SessionGen != op.sessionGen) {
		return mavlink.ActuationTarget{}, &ControlError{
			Status:  http.StatusConflict,
			Code:    "vehicle_peer_changed",
			Message: fmt.Sprintf("vehicle sysid %d pinned peer changed during mission transfer", op.sysid),
		}
	}
	return cur, nil
}

func (s *Service) sendMissionFrame(ctx context.Context, op *missionTransferOp, msg mavcodec.Message) (mavlink.ActuationTarget, uint64, bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return mavlink.ActuationTarget{}, 0, false, missionCommitUnknownErr("mission transfer cancelled before send")
	}
	cur, err := s.verifyLiveMissionTarget(op)
	if err != nil {
		return mavlink.ActuationTarget{}, 0, false, err
	}
	releaseEgress, gateErr := s.acquireEgressGateWithContext(ctx, op.vkey, op.abortOnce)
	if gateErr != nil {
		if ctx != nil && errors.Is(gateErr, ctx.Err()) {
			return mavlink.ActuationTarget{}, 0, false, missionCommitUnknownErr("mission transfer cancelled while awaiting egress gate")
		}
		return mavlink.ActuationTarget{}, 0, false, gateErr
	}
	defer releaseEgress()

	if ctx != nil && ctx.Err() != nil {
		return mavlink.ActuationTarget{}, 0, false, missionCommitUnknownErr("mission transfer cancelled before send")
	}
	cur, err = s.verifyLiveMissionTarget(op)
	if err != nil {
		return mavlink.ActuationTarget{}, 0, false, err
	}
	frame := mavcodec.Frame{
		Sequence:    s.nextSeq(),
		SystemID:    s.effectiveGCSSysID(),
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message:     msg,
	}
	if signedSender, ok := s.sender.(SignedFrameSender); ok {
		outSigTs, signed, sendErr := signedSender.SendFrameWithTimestamp(frame, cur.PeerAddr)
		if sendErr != nil {
			return mavlink.ActuationTarget{}, 0, false, &ControlError{
				Status:  http.StatusServiceUnavailable,
				Code:    "transport_unavailable",
				Message: sendErr.Error(),
			}
		}
		return cur, outSigTs, signed, nil
	}
	if sendErr := s.sender.SendFrame(frame, cur.PeerAddr); sendErr != nil {
		return mavlink.ActuationTarget{}, 0, false, &ControlError{
			Status:  http.StatusServiceUnavailable,
			Code:    "transport_unavailable",
			Message: sendErr.Error(),
		}
	}
	return cur, 0, false, nil
}

func drainMissionInbox(op *missionTransferOp) {
	for {
		select {
		case <-op.inbox:
		default:
			return
		}
	}
}

func missionReplyMissionType(msg mavcodec.Message) (uint8, bool) {
	switch m := msg.(type) {
	case mavcodec.MissionCount:
		return m.MissionType, true
	case mavcodec.MissionAck:
		return m.MissionType, true
	case mavcodec.MissionRequestInt:
		return m.MissionType, true
	case mavcodec.MissionItemInt:
		return m.MissionType, true
	default:
		return 0, false
	}
}

func isFreshStepReply(reply mavlink.MissionReplyFrame, linkEpoch, startOrder, startSigTs uint64, signingActive bool) (fresh, preStep, uncertain bool) {
	if reply.VehicleKey == "" {
		return false, false, true
	}
	mType, ok := missionReplyMissionType(reply.Message)
	if !ok || mType != mavcodec.MAVMissionTypeMission {
		return false, true, false
	}
	if signingActive {
		if !reply.Signed || reply.SigTimestamp == 0 {
			return false, false, true
		}
		if reply.SigTimestamp <= startSigTs {
			return false, true, false
		}
		return true, false, false
	}
	if reply.LinkEpoch != linkEpoch || reply.OrderUncertain {
		return false, false, true
	}
	if reply.PacketOrder <= startOrder {
		return false, true, false
	}
	return true, false, false
}

func (s *Service) fenceSignedUnansweredOnReply(op *missionTransferOp, reqOutSigTs, startVehicleSigTs uint64, reply mavlink.MissionReplyFrame) {
	if !reply.Signed || reqOutSigTs == 0 || reply.SigTimestamp <= startVehicleSigTs {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
	if st.hasUnansweredSignedList && reqOutSigTs > st.unansweredSignedListOutTs {
		st.hasUnansweredSignedList = false
		st.unansweredSignedListOutTs = 0
	}
	for i := range st.hasUnansweredSignedItem {
		if st.hasUnansweredSignedItem[i] && reqOutSigTs > st.unansweredSignedItemOutTs[i] {
			st.hasUnansweredSignedItem[i] = false
			st.unansweredSignedItemOutTs[i] = 0
		}
	}
}

func retireExpiredUnsignedSends(sends []unsignedOutstandingSend, linkEpoch, confirmedHead uint64) []unsignedOutstandingSend {
	if len(sends) == 0 {
		return nil
	}
	dst := sends[:0]
	for _, u := range sends {
		if u.linkEpoch != linkEpoch {
			continue
		}
		retireAt := u.maxSendOrder + unsignedLoopbackDelivery
		if u.hasEmitBound && u.maxEmitOrder > u.maxSendOrder {
			retireAt = u.maxEmitOrder + unsignedLoopbackDelivery
		}
		if confirmedHead >= retireAt {
			continue
		}
		dst = append(dst, u)
	}
	for i := len(dst); i < len(sends); i++ {
		sends[i] = unsignedOutstandingSend{}
	}
	if len(dst) == 0 {
		return nil
	}
	return dst
}

func recordUnconsumedUnsignedSends(
	existing []unsignedOutstandingSend,
	linkEpoch uint64,
	stepSendOrders []uint64,
	consumedReply bool,
	consumedReplyOrder uint64,
	consumedHasPriorWrap bool,
) []unsignedOutstandingSend {
	if len(stepSendOrders) == 0 {
		return existing
	}
	out := existing
	if !consumedReply {
		for _, ord := range stepSendOrders {
			out = append(out, unsignedOutstandingSend{
				linkEpoch:    linkEpoch,
				minSendOrder: ord,
				maxSendOrder: ord,
			})
		}
		return out
	}
	if len(stepSendOrders) <= 1 {
		return out
	}
	if !consumedHasPriorWrap && consumedReplyOrder <= stepSendOrders[1] {
		for _, ord := range stepSendOrders[1:] {
			out = append(out, unsignedOutstandingSend{
				linkEpoch:    linkEpoch,
				minSendOrder: ord,
				maxSendOrder: ord,
			})
		}
		return out
	}
	minOrd := stepSendOrders[0]
	maxOrd := stepSendOrders[len(stepSendOrders)-1]
	for range stepSendOrders[1:] {
		out = append(out, unsignedOutstandingSend{
			linkEpoch:    linkEpoch,
			minSendOrder: minOrd,
			maxSendOrder: maxOrd,
		})
	}
	return out
}

func boundUnsignedSendsBeforeFence(sends []unsignedOutstandingSend, linkEpoch, fenceSendOrder, fenceReplyOrder uint64) {
	if fenceReplyOrder == 0 {
		return
	}
	bound := fenceReplyOrder - 1
	for i := range sends {
		u := &sends[i]
		if u.linkEpoch == linkEpoch && !u.hasEmitBound && u.maxSendOrder <= fenceSendOrder && fenceReplyOrder > u.maxSendOrder {
			u.hasEmitBound = true
			u.maxEmitOrder = bound
		}
	}
}

func (s *Service) fenceUnsignedOnOrderedReply(op *missionTransferOp, linkEpoch, fenceSendOrder uint64, reply mavlink.MissionReplyFrame, skipList bool, skipItem int) {
	if reply.Signed || reply.OrderUncertain || reply.HasUnseenPriorWrap || reply.LinkEpoch != linkEpoch || reply.PacketOrder <= fenceSendOrder {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
	if !skipList {
		boundUnsignedSendsBeforeFence(ms.unansweredUnsignedList, linkEpoch, fenceSendOrder, reply.PacketOrder)
	}
	for idx := range ms.unansweredUnsignedItem {
		if idx == skipItem {
			continue
		}
		boundUnsignedSendsBeforeFence(ms.unansweredUnsignedItem[idx], linkEpoch, fenceSendOrder, reply.PacketOrder)
	}
}

func checkUnsignedPriorPossible(sends *[]unsignedOutstandingSend, stepStartOrder uint64, reply mavlink.MissionReplyFrame) bool {
	if sends == nil || len(*sends) == 0 {
		return false
	}
	if reply.OrderUncertain {
		return true
	}
	confirmedHead := stepStartOrder
	if reply.StreamHeadBefore > confirmedHead {
		confirmedHead = reply.StreamHeadBefore
	}
	*sends = retireExpiredUnsignedSends(*sends, reply.LinkEpoch, confirmedHead)
	if len(*sends) == 0 {
		return false
	}
	for _, u := range *sends {
		if reply.LinkEpoch != u.linkEpoch {
			return true
		}
		if !u.hasEmitBound {
			return true
		}
		if reply.PacketOrder > u.minSendOrder && reply.PacketOrder <= u.maxEmitOrder {
			return true
		}
		if reply.HasUnseenPriorWrap && reply.PriorWrapOrder > u.minSendOrder && reply.PriorWrapOrder <= u.maxEmitOrder {
			return true
		}
	}
	return false
}

func accountPreStepUnsignedReply(sends *[]unsignedOutstandingSend, reply mavlink.MissionReplyFrame) {
	if sends == nil || len(*sends) == 0 || reply.OrderUncertain {
		return
	}
	confirmedHead := reply.StreamHeadBefore
	if !reply.HasUnseenPriorWrap && reply.PacketOrder > confirmedHead {
		confirmedHead = reply.PacketOrder
	}
	*sends = retireExpiredUnsignedSends(*sends, reply.LinkEpoch, confirmedHead)
	list := *sends
	obsPos := reply.PacketOrder
	if reply.HasUnseenPriorWrap {
		obsPos = reply.PriorWrapOrder
	}
	firstMatch := -1
	for i, u := range list {
		if u.linkEpoch != reply.LinkEpoch {
			continue
		}
		if obsPos > u.minSendOrder && (!u.hasEmitBound || obsPos <= u.maxEmitOrder) {
			if firstMatch < 0 {
				firstMatch = i
			} else {
				if list[firstMatch].minSendOrder < list[i].minSendOrder {
					list[i].minSendOrder = list[firstMatch].minSendOrder
				}
				if list[firstMatch].maxSendOrder > list[i].maxSendOrder {
					list[i].maxSendOrder = list[firstMatch].maxSendOrder
				}
			}
		}
	}
	if firstMatch < 0 {
		return
	}
	copy(list[firstMatch:], list[firstMatch+1:])
	list[len(list)-1] = unsignedOutstandingSend{}
	list = list[:len(list)-1]
	if len(list) == 0 {
		*sends = nil
	} else {
		*sends = list
	}
}

// runSameSlotDownload executes #43 -> #44 -> #51/#73 -> #47 under an already-held missionTransferOp,
// enforcing signed and loopback-bounded unsigned attribution and § 2 item validation before #47(ACCEPTED).
func (s *Service) runSameSlotDownload(ctx context.Context, op *missionTransferOp, forVerification bool) ([]mavcodec.MissionItemInt, error) {
	drainMissionInbox(op)

	// Step 1: #43 MISSION_REQUEST_LIST -> attributable #44 MISSION_COUNT.
	countMsg, err := s.requestAttributableCount(ctx, op)
	if err != nil {
		return nil, err
	}
	if int(countMsg.Count) > MaxMissionWaypoints {
		if forVerification {
			return nil, missionCommitUnknownErr(fmt.Sprintf("vehicle reported mission count %d > %d during verification", countMsg.Count, MaxMissionWaypoints))
		}
		return nil, &ControlError{
			Status:  http.StatusBadGateway,
			Code:    "mission_count_exceeds_limit",
			Message: fmt.Sprintf("vehicle reported mission count %d exceeding %d limit (MAV_MISSION_NO_SPACE)", countMsg.Count, MaxMissionWaypoints),
		}
	}

	items := make([]mavcodec.MissionItemInt, 0, countMsg.Count)
	for seq := uint16(0); seq < countMsg.Count; seq++ {
		item, itemErr := s.requestAttributableItem(ctx, op, seq)
		if itemErr != nil {
			return nil, itemErr
		}
		if valErr := validateReceivedWireMissionItem(seq, item, forVerification); valErr != nil {
			return nil, valErr
		}
		items = append(items, item)
	}

	// Concluding #47 MISSION_ACK(MAV_MISSION_ACCEPTED) to peer per § 3.2.4, sent only after all items pass § 2 validation.
	if _, _, _, ackErr := s.sendMissionFrame(ctx, op, mavcodec.MissionAck{
		TargetSystem:    op.sysid,
		TargetComponent: mavcodec.CompIDAutopilot1,
		Type:            mavcodec.MAVMissionAccepted,
		MissionType:     mavcodec.MAVMissionTypeMission,
		OpaqueID:        0,
	}); ackErr != nil {
		return nil, ackErr
	}
	return items, nil
}

func (s *Service) requestAttributableCount(ctx context.Context, op *missionTransferOp) (mavcodec.MissionCount, error) {
	stepDeadline := s.monoNowFn().Add(s.missionStepTimeout)

	preTarget, err := s.verifyLiveMissionTarget(op)
	if err != nil {
		return mavcodec.MissionCount{}, err
	}
	stepLinkEpoch := preTarget.LinkEpoch
	stepStartOrder := preTarget.PacketOrder
	stepStartSigTs := preTarget.LastInboundSigTimestamp
	signingActive := preTarget.SigningActive

	monoStart := s.monoNowFn()
	s.mu.Lock()
	st := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
	if signingActive {
		if latchErr := checkSignedListLatchLocked(st, stepStartSigTs); latchErr != nil {
			s.mu.Unlock()
			return mavcodec.MissionCount{}, latchErr
		}
	} else {
		st.unansweredUnsignedList = retireExpiredUnsignedSends(st.unansweredUnsignedList, stepLinkEpoch, stepStartOrder)
		expireUnsignedUploadStateLocked(st, stepLinkEpoch, stepStartOrder, monoStart)
	}
	s.mu.Unlock()

	var stepSendOrders []uint64
	var firstOutSigTs, lastOutSigTs uint64

	recordUnconsumedExit := func(consumedCountReply bool, consumedReply mavlink.MissionReplyFrame) {
		if len(stepSendOrders) == 0 {
			return
		}
		if signingActive {
			if consumedCountReply && len(stepSendOrders) <= 1 {
				return
			}
			s.mu.Lock()
			ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
			ms.hasUnansweredSignedList = true
			if lastOutSigTs > ms.unansweredSignedListOutTs {
				ms.unansweredSignedListOutTs = lastOutSigTs
			}
			s.mu.Unlock()
			return
		}
		if consumedCountReply && len(stepSendOrders) <= 1 {
			return
		}
		s.mu.Lock()
		ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
		ms.unansweredUnsignedList = recordUnconsumedUnsignedSends(
			ms.unansweredUnsignedList,
			stepLinkEpoch,
			stepSendOrders,
			consumedCountReply,
			consumedReply.PacketOrder,
			consumedReply.HasUnseenPriorWrap,
		)
		s.mu.Unlock()
	}

	sentTarget, outTs0, _, err := s.sendMissionFrame(ctx, op, mavcodec.MissionRequestList{
		TargetSystem:    op.sysid,
		TargetComponent: mavcodec.CompIDAutopilot1,
		MissionType:     mavcodec.MAVMissionTypeMission,
	})
	if err != nil {
		return mavcodec.MissionCount{}, err
	}
	if sentTarget.SigningActive {
		signingActive = true
	}
	firstOutSigTs = outTs0
	lastOutSigTs = outTs0
	stepSendOrders = append(stepSendOrders, sentTarget.PacketOrder)

	retryTicker := time.NewTicker(s.missionRetryInterval)
	defer retryTicker.Stop()

	for {
		rem := stepDeadline.Sub(s.monoNowFn())
		if rem <= 0 {
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionCount{}, missionCommitUnknownErr("timed out awaiting attributable #44 MISSION_COUNT")
		}
		timer := time.NewTimer(rem)
		var reply mavlink.MissionReplyFrame
		gotReply := false
		select {
		case <-ctx.Done():
			timer.Stop()
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionCount{}, missionCommitUnknownErr("mission count request cancelled before completion")
		case abortErr := <-op.abortOnce:
			timer.Stop()
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionCount{}, abortErr
		case <-timer.C:
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionCount{}, missionCommitUnknownErr("timed out awaiting attributable #44 MISSION_COUNT")
		case <-retryTicker.C:
			timer.Stop()
			retryTgt, outTs, _, sendErr := s.sendMissionFrame(ctx, op, mavcodec.MissionRequestList{
				TargetSystem:    op.sysid,
				TargetComponent: mavcodec.CompIDAutopilot1,
				MissionType:     mavcodec.MAVMissionTypeMission,
			})
			if sendErr != nil {
				recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
				return mavcodec.MissionCount{}, sendErr
			}
			stepSendOrders = append(stepSendOrders, retryTgt.PacketOrder)
			if outTs > lastOutSigTs {
				lastOutSigTs = outTs
			}
		case reply = <-op.inbox:
			timer.Stop()
			gotReply = true
		}
		if !gotReply {
			continue
		}

		fresh, preStep, uncertain := isFreshStepReply(reply, stepLinkEpoch, stepStartOrder, stepStartSigTs, signingActive)
		if preStep {
			if _, isCount := reply.Message.(mavcodec.MissionCount); isCount && !signingActive {
				s.mu.Lock()
				ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
				accountPreStepUnsignedReply(&ms.unansweredUnsignedList, reply)
				s.mu.Unlock()
			}
			continue
		}
		if uncertain {
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionCount{}, missionCommitUnknownErr("mission count reply sequence/signing order is uncertain")
		}
		if !fresh {
			continue
		}

		switch m := reply.Message.(type) {
		case mavcodec.MissionAck:
			if m.Type != mavcodec.MAVMissionAccepted {
				// A negative #47 from another step does not consume any #43 request sent in this step.
				recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
				return mavcodec.MissionCount{}, mapMissionAckError(m.Type)
			}
		case mavcodec.MissionCount:
			if signingActive {
				s.fenceSignedUnansweredOnReply(op, firstOutSigTs, stepStartSigTs, reply)
			} else {
				s.mu.Lock()
				ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
				priorPossible := checkUnsignedPriorPossible(&ms.unansweredUnsignedList, stepStartOrder, reply)
				s.mu.Unlock()
				if priorPossible {
					recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
					return mavcodec.MissionCount{}, missionCommitUnknownErr("prior unanswered #43 MISSION_REQUEST_LIST response remains possible across sequence wrap/gap")
				}
				s.fenceUnsignedOnOrderedReply(op, stepLinkEpoch, stepSendOrders[0], reply, true, -1)
			}
			recordUnconsumedExit(true, reply)
			return m, nil
		}
	}
}

func (s *Service) requestAttributableItem(ctx context.Context, op *missionTransferOp, itemSeq uint16) (mavcodec.MissionItemInt, error) {
	stepDeadline := s.monoNowFn().Add(s.missionStepTimeout)

	preTarget, err := s.verifyLiveMissionTarget(op)
	if err != nil {
		return mavcodec.MissionItemInt{}, err
	}
	stepLinkEpoch := preTarget.LinkEpoch
	stepStartOrder := preTarget.PacketOrder
	stepStartSigTs := preTarget.LastInboundSigTimestamp
	signingActive := preTarget.SigningActive

	monoStart := s.monoNowFn()
	s.mu.Lock()
	st := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
	if signingActive {
		if latchErr := checkSignedItemLatchLocked(st, itemSeq, stepStartSigTs); latchErr != nil {
			s.mu.Unlock()
			return mavcodec.MissionItemInt{}, latchErr
		}
	} else {
		st.unansweredUnsignedItem[itemSeq] = retireExpiredUnsignedSends(st.unansweredUnsignedItem[itemSeq], stepLinkEpoch, stepStartOrder)
		expireUnsignedUploadStateLocked(st, stepLinkEpoch, stepStartOrder, monoStart)
	}
	s.mu.Unlock()

	var stepSendOrders []uint64
	var firstOutSigTs, lastOutSigTs uint64

	recordUnconsumedExit := func(consumedItemReply bool, consumedReply mavlink.MissionReplyFrame) {
		if len(stepSendOrders) == 0 {
			return
		}
		if signingActive {
			if consumedItemReply && len(stepSendOrders) <= 1 {
				return
			}
			s.mu.Lock()
			ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
			ms.hasUnansweredSignedItem[itemSeq] = true
			if lastOutSigTs > ms.unansweredSignedItemOutTs[itemSeq] {
				ms.unansweredSignedItemOutTs[itemSeq] = lastOutSigTs
			}
			s.mu.Unlock()
			return
		}
		if consumedItemReply && len(stepSendOrders) <= 1 {
			return
		}
		s.mu.Lock()
		ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
		ms.unansweredUnsignedItem[itemSeq] = recordUnconsumedUnsignedSends(
			ms.unansweredUnsignedItem[itemSeq],
			stepLinkEpoch,
			stepSendOrders,
			consumedItemReply,
			consumedReply.PacketOrder,
			consumedReply.HasUnseenPriorWrap,
		)
		s.mu.Unlock()
	}

	sentTarget, outTs0, _, err := s.sendMissionFrame(ctx, op, mavcodec.MissionRequestInt{
		Seq:             itemSeq,
		TargetSystem:    op.sysid,
		TargetComponent: mavcodec.CompIDAutopilot1,
		MissionType:     mavcodec.MAVMissionTypeMission,
	})
	if err != nil {
		return mavcodec.MissionItemInt{}, err
	}
	if sentTarget.SigningActive {
		signingActive = true
	}
	firstOutSigTs = outTs0
	lastOutSigTs = outTs0
	stepSendOrders = append(stepSendOrders, sentTarget.PacketOrder)

	retryTicker := time.NewTicker(s.missionRetryInterval)
	defer retryTicker.Stop()

	for {
		rem := stepDeadline.Sub(s.monoNowFn())
		if rem <= 0 {
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionItemInt{}, missionCommitUnknownErr(fmt.Sprintf("timed out awaiting attributable #73 MISSION_ITEM_INT(%d)", itemSeq))
		}
		timer := time.NewTimer(rem)
		var reply mavlink.MissionReplyFrame
		gotReply := false
		select {
		case <-ctx.Done():
			timer.Stop()
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionItemInt{}, missionCommitUnknownErr("mission item request cancelled before completion")
		case abortErr := <-op.abortOnce:
			timer.Stop()
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionItemInt{}, abortErr
		case <-timer.C:
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionItemInt{}, missionCommitUnknownErr(fmt.Sprintf("timed out awaiting attributable #73 MISSION_ITEM_INT(%d)", itemSeq))
		case <-retryTicker.C:
			timer.Stop()
			retryTgt, outTs, _, sendErr := s.sendMissionFrame(ctx, op, mavcodec.MissionRequestInt{
				Seq:             itemSeq,
				TargetSystem:    op.sysid,
				TargetComponent: mavcodec.CompIDAutopilot1,
				MissionType:     mavcodec.MAVMissionTypeMission,
			})
			if sendErr != nil {
				recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
				return mavcodec.MissionItemInt{}, sendErr
			}
			stepSendOrders = append(stepSendOrders, retryTgt.PacketOrder)
			if outTs > lastOutSigTs {
				lastOutSigTs = outTs
			}
		case reply = <-op.inbox:
			timer.Stop()
			gotReply = true
		}
		if !gotReply {
			continue
		}

		fresh, preStep, uncertain := isFreshStepReply(reply, stepLinkEpoch, stepStartOrder, stepStartSigTs, signingActive)
		if preStep {
			if prevItem, isItem := reply.Message.(mavcodec.MissionItemInt); isItem && prevItem.Seq == itemSeq && !signingActive {
				s.mu.Lock()
				ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
				accountPreStepUnsignedReply(&ms.unansweredUnsignedItem[itemSeq], reply)
				s.mu.Unlock()
			}
			continue
		}
		if uncertain {
			recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
			return mavcodec.MissionItemInt{}, missionCommitUnknownErr("mission item reply sequence/signing order is uncertain")
		}
		if !fresh {
			continue
		}

		switch m := reply.Message.(type) {
		case mavcodec.MissionAck:
			if m.Type != mavcodec.MAVMissionAccepted {
				// A negative #47 does not consume any #51(itemSeq) request sent in this step.
				recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
				return mavcodec.MissionItemInt{}, mapMissionAckError(m.Type)
			}
		case mavcodec.MissionItemInt:
			if m.Seq != itemSeq {
				continue
			}
			if signingActive {
				// Verified #73(itemSeq) answering #51(itemSeq) (with zero prior unanswered #51(itemSeq))
				// fences earlier unanswered requests with outTs < firstOutSigTs.
				s.fenceSignedUnansweredOnReply(op, firstOutSigTs, stepStartSigTs, reply)
			} else {
				s.mu.Lock()
				ms := s.missionSessionLocked(op.vkey, op.sessionGen, op.peer)
				priorPossible := checkUnsignedPriorPossible(&ms.unansweredUnsignedItem[itemSeq], stepStartOrder, reply)
				s.mu.Unlock()
				if priorPossible {
					recordUnconsumedExit(false, mavlink.MissionReplyFrame{})
					return mavcodec.MissionItemInt{}, missionCommitUnknownErr(fmt.Sprintf("prior unanswered #51 MISSION_REQUEST_INT(%d) response remains possible across sequence wrap/gap", itemSeq))
				}
				s.fenceUnsignedOnOrderedReply(op, stepLinkEpoch, stepSendOrders[0], reply, false, int(itemSeq))
			}
			recordUnconsumedExit(true, reply)
			return m, nil
		}
	}
}

// UploadMission pre-validates 1..=128 0xB1 integer waypoints in bbstack § 2 order, streams them
// with vehicle-driven intermediate retries and bounded #44/final-#73 retries, and confirms commit
// strictly via attributable same-slot read-back download.
func (s *Service) UploadMission(ctx context.Context, req MissionUploadRequest) (MissionUploadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return MissionUploadResult{}, missionCommitUnknownErr("mission upload cancelled before send")
	}
	resolvedSysID, err := s.validateRequestIdentity(req.VehicleID, req.SysID)
	if err != nil {
		return MissionUploadResult{}, err
	}
	wireItems, err := validateMissionWaypoints(resolvedSysID, req.Items)
	if err != nil {
		return MissionUploadResult{}, err
	}

	vkey, sysid, target, op, cleanup, err := s.beginMissionTransfer(ctx, req.VehicleID, resolvedSysID, false)
	if err != nil {
		return MissionUploadResult{}, err
	}
	defer cleanup()

	for i := range wireItems {
		wireItems[i].TargetSystem = sysid
	}
	count := len(wireItems)
	drainMissionInbox(op)

	// Phase 1: Send #44 MISSION_COUNT and retry until first #51(seq = 0) or negative #47.
	stepLinkEpoch := target.LinkEpoch
	stepStartOrder := target.PacketOrder
	stepStartSigTs := target.LastInboundSigTimestamp
	signingActive := target.SigningActive

	monoStart := s.monoNowFn()
	s.mu.Lock()
	msInit := s.missionSessionLocked(vkey, target.SessionGen, op.peer)
	if signingActive {
		expireSignedMissionStateLocked(msInit, stepStartSigTs)
	} else {
		expireUnsignedUploadStateLocked(msInit, stepLinkEpoch, stepStartOrder, monoStart)
	}
	hadPriorUnclosedSignedUpload := msInit.hasUnclosedSignedUpload
	hadPriorUnclosedUnsignedUpload := msInit.hasUnclosedUnsignedUpload
	s.mu.Unlock()

	sentAnyUploadFrame := false
	uploadStagingClosed := false
	var lastUploadOutTs uint64
	lastUploadOrder := stepStartOrder
	recordUploadSend := func(tgt mavlink.ActuationTarget, outTs uint64) {
		if outTs > lastUploadOutTs {
			lastUploadOutTs = outTs
		}
		if tgt.PacketOrder > lastUploadOrder {
			lastUploadOrder = tgt.PacketOrder
		}
	}
	defer func() {
		if !sentAnyUploadFrame {
			return
		}
		s.mu.Lock()
		ms := s.missionSessionLocked(vkey, target.SessionGen, op.peer)
		if signingActive {
			if uploadStagingClosed {
				ms.hasUnclosedSignedUpload = false
				ms.unclosedSignedUploadOutTs = 0
			} else {
				ms.hasUnclosedSignedUpload = true
				if lastUploadOutTs > ms.unclosedSignedUploadOutTs {
					ms.unclosedSignedUploadOutTs = lastUploadOutTs
				}
			}
		} else {
			if uploadStagingClosed {
				ms.hasUnclosedUnsignedUpload = false
				ms.unclosedUnsignedUploadEpoch = 0
				ms.unclosedUnsignedUploadOrder = 0
				ms.unclosedUnsignedUploadExpireAt = time.Time{}
			} else {
				ms.hasUnclosedUnsignedUpload = true
				ms.unclosedUnsignedUploadEpoch = stepLinkEpoch
				if lastUploadOrder > ms.unclosedUnsignedUploadOrder {
					ms.unclosedUnsignedUploadOrder = lastUploadOrder
				}
				stagingHold := max(2*s.missionStepTimeout, 2*time.Second)
				exp := s.monoNowFn().Add(stagingHold)
				if exp.After(ms.unclosedUnsignedUploadExpireAt) {
					ms.unclosedUnsignedUploadExpireAt = exp
				}
			}
		}
		s.mu.Unlock()
	}()

	countFrame := mavcodec.MissionCount{
		Count:           uint16(count),
		TargetSystem:    sysid,
		TargetComponent: mavcodec.CompIDAutopilot1,
		MissionType:     mavcodec.MAVMissionTypeMission,
		OpaqueID:        0,
	}
	sentTarget, firstCountOutTs, _, err := s.sendMissionFrame(ctx, op, countFrame)
	if err != nil {
		return MissionUploadResult{}, err
	}
	sentAnyUploadFrame = true
	if sentTarget.SigningActive {
		signingActive = true
	}
	recordUploadSend(sentTarget, firstCountOutTs)
	firstCountSendOrder := sentTarget.PacketOrder
	sentCount44 := 1

	phase1Deadline := s.monoNowFn().Add(s.missionStepTimeout)
	retryTicker := time.NewTicker(s.missionRetryInterval)
	gotFirstReq := false
	for !gotFirstReq {
		rem := phase1Deadline.Sub(s.monoNowFn())
		if rem <= 0 {
			retryTicker.Stop()
			return MissionUploadResult{}, missionCommitUnknownErr("timed out awaiting initial #51 MISSION_REQUEST_INT(0)")
		}
		timer := time.NewTimer(rem)
		var reply mavlink.MissionReplyFrame
		gotReply := false
		select {
		case <-ctx.Done():
			timer.Stop()
			retryTicker.Stop()
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload cancelled before completion")
		case abortErr := <-op.abortOnce:
			timer.Stop()
			retryTicker.Stop()
			return MissionUploadResult{}, abortErr
		case <-timer.C:
			retryTicker.Stop()
			return MissionUploadResult{}, missionCommitUnknownErr("timed out awaiting initial #51 MISSION_REQUEST_INT(0)")
		case <-retryTicker.C:
			timer.Stop()
			retryTgt, outTs, _, sendErr := s.sendMissionFrame(ctx, op, countFrame)
			if sendErr != nil {
				retryTicker.Stop()
				return MissionUploadResult{}, sendErr
			}
			recordUploadSend(retryTgt, outTs)
			sentCount44++
		case reply = <-op.inbox:
			timer.Stop()
			gotReply = true
		}
		if !gotReply {
			continue
		}
		fresh, preStep, uncertain := isFreshStepReply(reply, stepLinkEpoch, stepStartOrder, stepStartSigTs, signingActive)
		if preStep {
			continue
		}
		if uncertain {
			retryTicker.Stop()
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload reply order is uncertain")
		}
		if !fresh {
			continue
		}
		switch m := reply.Message.(type) {
		case mavcodec.MissionAck:
			if m.Type != mavcodec.MAVMissionAccepted {
				retryTicker.Stop()
				return MissionUploadResult{}, mapMissionAckError(m.Type)
			}
		case mavcodec.MissionRequestInt:
			if m.Seq == 0 {
				if signingActive {
					if !hadPriorUnclosedSignedUpload && sentCount44 == 1 {
						s.fenceSignedUnansweredOnReply(op, firstCountOutTs, stepStartSigTs, reply)
					}
				} else {
					if !hadPriorUnclosedUnsignedUpload && sentCount44 == 1 {
						s.fenceUnsignedOnOrderedReply(op, stepLinkEpoch, firstCountSendOrder, reply, false, -1)
					}
				}
				gotFirstReq = true
			}
		}
	}
	retryTicker.Stop()

	// Answer #51(0) immediately with #73(0). Capture commit_after immediately before
	// the first send of wireItems[count-1] so the vehicle's commit-time #42 observation
	// stamped by Tracker from the same host clock is never earlier than commit_after.
	var commitAfter string
	if count == 1 {
		commitAfter = s.nowFn().UTC().Format(time.RFC3339Nano)
	}
	item0Tgt, item0Ts, _, err := s.sendMissionFrame(ctx, op, wireItems[0])
	if err != nil {
		return MissionUploadResult{}, err
	}
	recordUploadSend(item0Tgt, item0Ts)
	maxSentSeq := 0
	sentFinalItemCount := 0
	if count == 1 {
		sentFinalItemCount = 1
	}

	// Phase 2 (when count > 1): vehicle-driven intermediate #51(seq) -> #73(seq) without periodic GCS resends.
	lastProgress := s.monoNowFn()
	for maxSentSeq < count-1 {
		rem := lastProgress.Add(s.missionStepTimeout).Sub(s.monoNowFn())
		if rem <= 0 {
			return MissionUploadResult{}, missionCommitUnknownErr(fmt.Sprintf("timed out awaiting #51 MISSION_REQUEST_INT(%d)", maxSentSeq+1))
		}
		timer := time.NewTimer(rem)
		var reply mavlink.MissionReplyFrame
		select {
		case <-ctx.Done():
			timer.Stop()
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload cancelled during item transfer")
		case abortErr := <-op.abortOnce:
			timer.Stop()
			return MissionUploadResult{}, abortErr
		case <-timer.C:
			return MissionUploadResult{}, missionCommitUnknownErr(fmt.Sprintf("timed out awaiting #51 MISSION_REQUEST_INT(%d)", maxSentSeq+1))
		case reply = <-op.inbox:
			timer.Stop()
		}
		fresh, preStep, uncertain := isFreshStepReply(reply, stepLinkEpoch, stepStartOrder, stepStartSigTs, signingActive)
		if preStep {
			continue
		}
		if uncertain {
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload item request order is uncertain")
		}
		if !fresh {
			continue
		}
		switch m := reply.Message.(type) {
		case mavcodec.MissionAck:
			if m.Type != mavcodec.MAVMissionAccepted {
				return MissionUploadResult{}, mapMissionAckError(m.Type)
			}
		case mavcodec.MissionRequestInt:
			reqIdx := int(m.Seq)
			if reqIdx < 0 || reqIdx >= count || reqIdx > maxSentSeq+1 {
				continue
			}
			if reqIdx == count-1 && commitAfter == "" {
				commitAfter = s.nowFn().UTC().Format(time.RFC3339Nano)
			}
			itTgt, itTs, _, sendErr := s.sendMissionFrame(ctx, op, wireItems[reqIdx])
			if sendErr != nil {
				return MissionUploadResult{}, sendErr
			}
			recordUploadSend(itTgt, itTs)
			if reqIdx == maxSentSeq+1 {
				maxSentSeq = reqIdx
				lastProgress = s.monoNowFn()
				if reqIdx == count-1 {
					sentFinalItemCount = 1
				}
			}
		}
	}

	// Phase 3: Final item wireItems[count-1] has been sent. Retry ONLY final #73(count-1),
	// treat every #47(MAV_MISSION_ACCEPTED) as ambiguous (never using #47 to fence signed read-back uncertainty),
	// and confirm strictly via same-slot read-back.
	finalDeadline := s.monoNowFn().Add(s.missionStepTimeout)
	finalRetry := time.NewTicker(s.missionRetryInterval)
	defer finalRetry.Stop()

	verifyCommittedPlan := func() (bool, error) {
		readback, rbErr := s.runSameSlotDownload(ctx, op, true)
		if rbErr != nil {
			return false, rbErr
		}
		return normalizedMissionItemsEqual(wireItems, readback), nil
	}

	markStagingClosedOnTimeoutVerify := func() {
		if signingActive {
			if !hadPriorUnclosedSignedUpload && sentCount44 == 1 && sentFinalItemCount == 1 {
				uploadStagingClosed = true
			}
		} else if !hadPriorUnclosedUnsignedUpload && sentCount44 == 1 && sentFinalItemCount == 1 {
			uploadStagingClosed = true
		}
	}
	markStagingClosedOnAckVerify := func() {
		if signingActive {
			// On a signed link, verifyCommittedPlan's #43 carries outTs > every Phase-1 #44 retry,
			// proving inSigningTs >= outTs_list > lastCountOutTs so no #44 retry can open staging later.
			if !hadPriorUnclosedSignedUpload && sentFinalItemCount == 1 {
				uploadStagingClosed = true
			}
		} else if !hadPriorUnclosedUnsignedUpload && sentCount44 == 1 && sentFinalItemCount == 1 {
			uploadStagingClosed = true
		}
	}

	for {
		rem := finalDeadline.Sub(s.monoNowFn())
		if rem <= 0 {
			matched, rbErr := verifyCommittedPlan()
			if rbErr != nil {
				return MissionUploadResult{}, rbErr
			}
			if matched {
				markStagingClosedOnTimeoutVerify()
				return MissionUploadResult{
					VehicleID:   vkey,
					EntityID:    target.EntityID,
					Endpoint:    op.peer.String(),
					SysID:       sysid,
					Count:       count,
					CommitAfter: commitAfter,
				}, nil
			}
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload final ACK timed out and read-back did not match candidate plan")
		}

		timer := time.NewTimer(rem)
		var reply mavlink.MissionReplyFrame
		gotReply := false
		timedOut := false
		select {
		case <-ctx.Done():
			timer.Stop()
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload cancelled while awaiting commit verification")
		case abortErr := <-op.abortOnce:
			timer.Stop()
			return MissionUploadResult{}, abortErr
		case <-timer.C:
			timedOut = true
		case <-finalRetry.C:
			timer.Stop()
			finTgt, finTs, _, sendErr := s.sendMissionFrame(ctx, op, wireItems[count-1])
			if sendErr != nil {
				return MissionUploadResult{}, sendErr
			}
			recordUploadSend(finTgt, finTs)
			sentFinalItemCount++
		case reply = <-op.inbox:
			timer.Stop()
			gotReply = true
		}

		if timedOut {
			matched, rbErr := verifyCommittedPlan()
			if rbErr != nil {
				return MissionUploadResult{}, rbErr
			}
			if matched {
				markStagingClosedOnTimeoutVerify()
				return MissionUploadResult{
					VehicleID:   vkey,
					EntityID:    target.EntityID,
					Endpoint:    op.peer.String(),
					SysID:       sysid,
					Count:       count,
					CommitAfter: commitAfter,
				}, nil
			}
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload final ACK timed out and read-back did not match candidate plan")
		}
		if !gotReply {
			continue
		}

		fresh, preStep, uncertain := isFreshStepReply(reply, stepLinkEpoch, stepStartOrder, stepStartSigTs, signingActive)
		if preStep {
			continue
		}
		if uncertain {
			return MissionUploadResult{}, missionCommitUnknownErr("mission upload final reply order is uncertain")
		}
		if !fresh {
			continue
		}

		switch m := reply.Message.(type) {
		case mavcodec.MissionRequestInt:
			reqIdx := int(m.Seq)
			if reqIdx >= 0 && reqIdx < count {
				rTgt, rTs, _, sendErr := s.sendMissionFrame(ctx, op, wireItems[reqIdx])
				if sendErr != nil {
					return MissionUploadResult{}, sendErr
				}
				recordUploadSend(rTgt, rTs)
				if reqIdx == count-1 {
					sentFinalItemCount++
				}
			}
		case mavcodec.MissionAck:
			if m.Type != mavcodec.MAVMissionAccepted {
				return MissionUploadResult{}, mapMissionAckError(m.Type)
			}
			matched, rbErr := verifyCommittedPlan()
			if rbErr != nil {
				return MissionUploadResult{}, rbErr
			}
			if matched {
				markStagingClosedOnAckVerify()
				return MissionUploadResult{
					VehicleID:   vkey,
					EntityID:    target.EntityID,
					Endpoint:    op.peer.String(),
					SysID:       sysid,
					Count:       count,
					CommitAfter: commitAfter,
				}, nil
			}
			// Stale/duplicated #47(ACCEPTED) arrived before final #73(count-1) committed:
			// resend final #73(count-1) immediately while budget remains.
			if s.monoNowFn().Before(finalDeadline) {
				rsTgt, rsTs, _, sendErr := s.sendMissionFrame(ctx, op, wireItems[count-1])
				if sendErr != nil {
					return MissionUploadResult{}, sendErr
				}
				recordUploadSend(rsTgt, rsTs)
				sentFinalItemCount++
			}
		}
	}
}

// DownloadMission reads back 0..=128 committed waypoints from the vehicle (#43 -> #44 -> #51/#73 -> #47)
// enforcing signed or loopback-bounded unsigned freshness attribution and § 2 item validation.
func (s *Service) DownloadMission(ctx context.Context, req MissionDownloadRequest) (MissionDownloadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	vkey, sysid, target, op, cleanup, err := s.beginMissionTransfer(ctx, req.VehicleID, req.SysID, true)
	if err != nil {
		return MissionDownloadResult{}, err
	}
	defer cleanup()

	wireItems, err := s.runSameSlotDownload(ctx, op, false)
	if err != nil {
		return MissionDownloadResult{}, err
	}
	waypoints := make([]MissionWaypoint, 0, len(wireItems))
	for _, item := range wireItems {
		wp, convErr := wireItemToWaypoint(item)
		if convErr != nil {
			return MissionDownloadResult{}, convErr
		}
		waypoints = append(waypoints, wp)
	}
	return MissionDownloadResult{
		VehicleID: vkey,
		EntityID:  target.EntityID,
		Endpoint:  op.peer.String(),
		SysID:     sysid,
		Count:     len(waypoints),
		Items:     waypoints,
	}, nil
}

// ClearMission transmits #45 MISSION_CLEAR_ALL, treats every #47(MAV_MISSION_ACCEPTED) as ambiguous,
// and confirms an empty vehicle store (Count == 0) via attributable same-slot read-back download.
func (s *Service) ClearMission(ctx context.Context, req MissionClearRequest) (MissionClearResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	vkey, sysid, target, op, cleanup, err := s.beginMissionTransfer(ctx, req.VehicleID, req.SysID, false)
	if err != nil {
		return MissionClearResult{}, err
	}
	defer cleanup()

	drainMissionInbox(op)
	stepLinkEpoch := target.LinkEpoch
	stepStartOrder := target.PacketOrder
	stepStartSigTs := target.LastInboundSigTimestamp
	signingActive := target.SigningActive

	clearMsg := mavcodec.MissionClearAll{
		TargetSystem:    sysid,
		TargetComponent: mavcodec.CompIDAutopilot1,
		MissionType:     mavcodec.MAVMissionTypeMission,
	}
	sentTarget, _, _, err := s.sendMissionFrame(ctx, op, clearMsg)
	if err != nil {
		return MissionClearResult{}, err
	}
	if sentTarget.SigningActive {
		signingActive = true
	}

	clearDeadline := s.monoNowFn().Add(s.missionStepTimeout)
	retryTicker := time.NewTicker(s.missionRetryInterval)
	defer retryTicker.Stop()

	verifyEmptyStore := func() (bool, error) {
		readback, rbErr := s.runSameSlotDownload(ctx, op, true)
		if rbErr != nil {
			return false, rbErr
		}
		return len(readback) == 0, nil
	}

	for {
		rem := clearDeadline.Sub(s.monoNowFn())
		if rem <= 0 {
			empty, rbErr := verifyEmptyStore()
			if rbErr != nil {
				return MissionClearResult{}, rbErr
			}
			if empty {
				return MissionClearResult{
					VehicleID: vkey,
					EntityID:  target.EntityID,
					Endpoint:  op.peer.String(),
					SysID:     sysid,
				}, nil
			}
			return MissionClearResult{}, missionCommitUnknownErr("mission clear ACK timed out and read-back store is non-empty")
		}

		timer := time.NewTimer(rem)
		var reply mavlink.MissionReplyFrame
		gotReply := false
		timedOut := false
		select {
		case <-ctx.Done():
			timer.Stop()
			return MissionClearResult{}, missionCommitUnknownErr("mission clear cancelled before completion")
		case abortErr := <-op.abortOnce:
			timer.Stop()
			return MissionClearResult{}, abortErr
		case <-timer.C:
			timedOut = true
		case <-retryTicker.C:
			timer.Stop()
			if _, _, _, sendErr := s.sendMissionFrame(ctx, op, clearMsg); sendErr != nil {
				return MissionClearResult{}, sendErr
			}
		case reply = <-op.inbox:
			timer.Stop()
			gotReply = true
		}

		if timedOut {
			empty, rbErr := verifyEmptyStore()
			if rbErr != nil {
				return MissionClearResult{}, rbErr
			}
			if empty {
				return MissionClearResult{
					VehicleID: vkey,
					EntityID:  target.EntityID,
					Endpoint:  op.peer.String(),
					SysID:     sysid,
				}, nil
			}
			return MissionClearResult{}, missionCommitUnknownErr("mission clear ACK timed out and read-back store is non-empty")
		}
		if !gotReply {
			continue
		}

		fresh, preStep, uncertain := isFreshStepReply(reply, stepLinkEpoch, stepStartOrder, stepStartSigTs, signingActive)
		if preStep {
			continue
		}
		if uncertain {
			return MissionClearResult{}, missionCommitUnknownErr("mission clear reply order is uncertain")
		}
		if !fresh {
			continue
		}

		ack, isAck := reply.Message.(mavcodec.MissionAck)
		if !isAck {
			continue
		}
		if ack.Type != mavcodec.MAVMissionAccepted {
			return MissionClearResult{}, mapMissionAckError(ack.Type)
		}
		empty, rbErr := verifyEmptyStore()
		if rbErr != nil {
			return MissionClearResult{}, rbErr
		}
		if empty {
			return MissionClearResult{
				VehicleID: vkey,
				EntityID:  target.EntityID,
				Endpoint:  op.peer.String(),
				SysID:     sysid,
			}, nil
		}
		if s.monoNowFn().Before(clearDeadline) {
			if _, _, _, sendErr := s.sendMissionFrame(ctx, op, clearMsg); sendErr != nil {
				return MissionClearResult{}, sendErr
			}
		}
	}
}

// ServeMissionUpload handles POST /control/mission/upload (<= 64 KiB JSON body).
func (s *Service) ServeMissionUpload(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	var wire wireMissionUploadRequest
	if !decodeStrictBodyWithLimit(w, r, MaxMissionUploadBodyBytes, "64 KiB", &wire) {
		return
	}
	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	res, err := s.UploadMission(reqCtx, MissionUploadRequest{
		VehicleID: wire.VehicleID,
		SysID:     wire.SysID,
		Items:     []MissionWaypoint(wire.Items),
	})
	if err != nil {
		writeControlFailure[MissionUploadResult](w, err)
		return
	}
	writeControlJSON(w, http.StatusOK, Envelope[MissionUploadResult]{
		OK:     true,
		Result: &res,
	})
}

// ServeMissionDownload handles POST /control/mission/download (<= 16 KiB JSON body).
func (s *Service) ServeMissionDownload(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	var req MissionDownloadRequest
	if !decodeStrictBodyWithLimit(w, r, MaxControlBodyBytes, "16 KiB", &req) {
		return
	}
	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	res, err := s.DownloadMission(reqCtx, req)
	if err != nil {
		writeControlFailure[MissionDownloadResult](w, err)
		return
	}
	writeControlJSON(w, http.StatusOK, Envelope[MissionDownloadResult]{
		OK:     true,
		Result: &res,
	})
}

// ServeMissionClear handles POST /control/mission/clear (<= 16 KiB JSON body).
func (s *Service) ServeMissionClear(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	var req MissionClearRequest
	if !decodeStrictBodyWithLimit(w, r, MaxControlBodyBytes, "16 KiB", &req) {
		return
	}
	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	res, err := s.ClearMission(reqCtx, req)
	if err != nil {
		writeControlFailure[MissionClearResult](w, err)
		return
	}
	writeControlJSON(w, http.StatusOK, Envelope[MissionClearResult]{
		OK:     true,
		Result: &res,
	})
}
