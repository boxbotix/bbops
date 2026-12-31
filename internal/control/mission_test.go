package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/uxsvocab"
)

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionPreValidationSafetyGatesAndNonBlockingTransferSlot(t *testing.T) {
	baseNow := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curNow := baseNow
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advanceClock := func(d time.Duration) time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		curNow = curNow.Add(d)
		return curNow
	}

	targets := newFakeTargetSource()
	sender := &fakeFrameSender{}
	store := newFakeCommandStore()

	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              targets,
		Sender:               sender,
		Store:                store,
		Now:                  nowFn,
		TeleopLeaseTTL:       200 * time.Millisecond,
		GCSHeartbeatInterval: time.Second,
		MissionRetryInterval: 50 * time.Millisecond,
		MissionStepTimeout:   250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	loopPeer := netip.MustParseAddrPort("127.0.0.1:19462")
	vkey2, err := uxsvocab.FormatVehicleKey(loopPeer, 2)
	if err != nil {
		t.Fatalf("FormatVehicleKey: %v", err)
	}
	healthyRover := mavlink.ActuationTarget{
		VehicleKey:              vkey2,
		SessionGen:              1,
		SysID:                   2,
		EntityID:                "boxbotix.bbops.robotics.uxs.vehicle." + vkey2,
		Domain:                  uxsvocab.DomainRover,
		Authority:               uxsvocab.AuthorityCompanionTeleop,
		CompanionMode:           uxsvocab.ModeTeleopVelocity,
		LinkTier:                uxsvocab.LinkTierSITLLocal,
		Armed:                   true,
		HasAttitude:             true,
		PeerAddr:                loopPeer,
		LinkEpoch:               1,
		PacketOrder:             10,
		HeartbeatObservedUnixNs: baseNow.UnixNano(),
	}
	targets.set(healthyRover)

	// 1. bbstack § 2 upload pre-validation rejects malformed/out-of-range JSON payloads with 400 naming MAV_MISSION_RESULT and 0 UDP frames.
	overCapItems := make([]string, 0, MaxMissionWaypoints+1)
	for i := 0; i < MaxMissionWaypoints+1; i++ {
		overCapItems = append(overCapItems, `{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0}`)
	}
	badPayloads := []struct {
		name     string
		body     string
		wantCode string
		wantMAV  string
	}{
		{"empty_items", `{"sysid":2,"items":[]}`, "mission_invalid", "MAV_MISSION_INVALID"},
		{"over_128_items", `{"sysid":2,"items":[` + strings.Join(overCapItems, ",") + `]}`, "mission_no_space", "MAV_MISSION_NO_SPACE"},
		{"wrong_seq", `{"sysid":2,"items":[{"seq":1,"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0}]}`, "mission_invalid_sequence", "MAV_MISSION_INVALID_SEQUENCE"},
		{"fractional_seq", `{"sysid":2,"items":[{"seq":0.5,"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0}]}`, "mission_invalid_sequence", "MAV_MISSION_INVALID_SEQUENCE"},
		{"unsupported_frame", `{"sysid":2,"items":[{"frame":"local-ned","lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0}]}`, "mission_unsupported_frame", "MAV_MISSION_UNSUPPORTED_FRAME"},
		{"lat_above_90deg", `{"sysid":2,"items":[{"lat_e7":900000001,"lon_e7":-1224194000,"alt_m":0}]}`, "mission_invalid_param5_x", "MAV_MISSION_INVALID_PARAM5_X"},
		{"lat_below_minus90deg", `{"sysid":2,"items":[{"lat_e7":-900000001,"lon_e7":-1224194000,"alt_m":0}]}`, "mission_invalid_param5_x", "MAV_MISSION_INVALID_PARAM5_X"},
		{"fractional_lat", `{"sysid":2,"items":[{"lat_e7":377749000.25,"lon_e7":-1224194000,"alt_m":0}]}`, "mission_invalid_param5_x", "MAV_MISSION_INVALID_PARAM5_X"},
		{"lon_above_180deg", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":1800000001,"alt_m":0}]}`, "mission_invalid_param6_y", "MAV_MISSION_INVALID_PARAM6_Y"},
		{"lon_below_minus180deg", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1800000001,"alt_m":0}]}`, "mission_invalid_param6_y", "MAV_MISSION_INVALID_PARAM6_Y"},
		{"fractional_lon", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000.5,"alt_m":0}]}`, "mission_invalid_param6_y", "MAV_MISSION_INVALID_PARAM6_Y"},
		{"overflow_alt_f32", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":1e39}]}`, "mission_invalid_param7", "MAV_MISSION_INVALID_PARAM7"},
		{"radius_below_min", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0,"accept_radius_m":0.49}]}`, "mission_invalid_param2", "MAV_MISSION_INVALID_PARAM2"},
		{"radius_above_max", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0,"accept_radius_m":50.01}]}`, "mission_invalid_param2", "MAV_MISSION_INVALID_PARAM2"},
		{"negative_radius", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0,"accept_radius_m":-1}]}`, "mission_invalid_param2", "MAV_MISSION_INVALID_PARAM2"},
		{"overflow_yaw_f32", `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0,"yaw_deg":1e39}]}`, "mission_invalid_param4", "MAV_MISSION_INVALID_PARAM4"},
	}
	for _, tc := range badPayloads {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, MissionUploadFrontDoorPath, strings.NewReader(tc.body))
		svc.ServeMissionUpload(rec, req, context.Background())
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: HTTP status = %d body=%s, want 400", tc.name, rec.Code, rec.Body.String())
		}
		var env Envelope[MissionUploadResult]
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.OK || env.Error == nil {
			t.Fatalf("%s: decode error envelope: err=%v body=%s", tc.name, err, rec.Body.String())
		}
		if env.Error.Code != tc.wantCode || !strings.Contains(env.Error.Message, tc.wantMAV) {
			t.Fatalf("%s: error = %+v, want code=%q containing %q", tc.name, env.Error, tc.wantCode, tc.wantMAV)
		}
	}
	// Programmatic non-JSON non-finite validation (+Inf/NaN alt_m, ±Inf yaw_deg).
	inf := math.Inf(1)
	if _, err := svc.UploadMission(context.Background(), MissionUploadRequest{
		SysID: 2,
		Items: []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: math.NaN()}},
	}); err == nil {
		t.Fatal("expected NaN AltM to fail validation")
	}
	if _, err := svc.UploadMission(context.Background(), MissionUploadRequest{
		SysID: 2,
		Items: []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 0, YawDeg: &inf}},
	}); err == nil {
		t.Fatal("expected +Inf YawDeg to fail validation")
	}
	if len(sender.snapshot()) != 0 {
		t.Fatalf("pre-validation rejections transmitted %d UDP frames, want 0", len(sender.snapshot()))
	}

	// 2. Body size caps: > 64 KiB rejected on upload; > 16 KiB rejected on download and clear.
	big64 := `{"sysid":2,"vehicle_id":"` + strings.Repeat("a", MaxMissionUploadBodyBytes) + `","items":[]}`
	recBigUp := httptest.NewRecorder()
	svc.ServeMissionUpload(recBigUp, httptest.NewRequest(http.MethodPost, MissionUploadFrontDoorPath, strings.NewReader(big64)), context.Background())
	if recBigUp.Code != http.StatusBadRequest || !strings.Contains(recBigUp.Body.String(), "request_too_large") {
		t.Fatalf(">64 KiB upload = (%d, %s), want 400 request_too_large", recBigUp.Code, recBigUp.Body.String())
	}
	big16 := `{"sysid":2,"vehicle_id":"` + strings.Repeat("a", MaxControlBodyBytes) + `"}`
	for _, fn := range []func(http.ResponseWriter, *http.Request, context.Context){svc.ServeMissionDownload, svc.ServeMissionClear} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodPost, MissionDownloadFrontDoorPath, strings.NewReader(big16)), context.Background())
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "request_too_large") {
			t.Fatalf(">16 KiB download/clear = (%d, %s), want 400 request_too_large", rec.Code, rec.Body.String())
		}
	}

	// 3. Safety gates: mesh-supervisory (403), unsigned non-loopback (403), P1/P4 (409), link_lost (409), unadmitted (404).
	validPlan := []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 0}}
	assertGate := func(label string, tgt mavlink.ActuationTarget, wantStatus int, wantCode string) {
		t.Helper()
		targets.set(tgt)
		before := len(sender.snapshot())
		for _, call := range []func() error{
			func() error {
				_, err := svc.UploadMission(context.Background(), MissionUploadRequest{SysID: tgt.SysID, Items: validPlan})
				return err
			},
			func() error {
				_, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: tgt.SysID})
				return err
			},
			func() error {
				_, err := svc.ClearMission(context.Background(), MissionClearRequest{SysID: tgt.SysID})
				return err
			},
		} {
			err := call()
			var ce *ControlError
			if !errors.As(err, &ce) || ce.Status != wantStatus || ce.Code != wantCode {
				t.Fatalf("%s: err = %v, want %d %s", label, err, wantStatus, wantCode)
			}
		}
		if got := len(sender.snapshot()) - before; got != 0 {
			t.Fatalf("%s: transmitted %d UDP frames, want 0", label, got)
		}
	}

	supTgt := healthyRover
	supTgt.LinkTier = uxsvocab.LinkTierMeshSupervisory
	assertGate("mesh-supervisory", supTgt, http.StatusForbidden, "supervisory_link_tier")

	uncSupTgt := healthyRover
	uncSupTgt.UncertainLinkTier = uxsvocab.LinkTierMeshSupervisory
	assertGate("uncertain-mesh-supervisory", uncSupTgt, http.StatusForbidden, "supervisory_link_tier")

	lanPeer := netip.MustParseAddrPort("192.168.10.20:14550")
	lanKey, _ := uxsvocab.FormatVehicleKey(lanPeer, 2)
	unsignedLAN := healthyRover
	unsignedLAN.PeerAddr = lanPeer
	unsignedLAN.VehicleKey = lanKey
	unsignedLAN.SigningActive = false
	assertGate("unsigned-non-loopback", unsignedLAN, http.StatusForbidden, "unsigned_network_mission_unsupported")

	p1Tgt := healthyRover
	p1Tgt.Authority = uxsvocab.AuthorityDirectCRSFOverride
	assertGate("P1-crsf-override", p1Tgt, http.StatusConflict, "authority_preempted")

	p4Tgt := healthyRover
	p4Tgt.Authority = uxsvocab.AuthorityMCUFailsafe
	assertGate("P4-mcu-failsafe", p4Tgt, http.StatusConflict, "authority_preempted")

	lostTgt := healthyRover
	lostTgt.LinkLost = true
	assertGate("link-lost", lostTgt, http.StatusConflict, "vehicle_link_lost")

	if _, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 99}); err == nil {
		t.Fatal("expected unadmitted sysid 99 to fail")
	}

	// 4. Deterministic MAV_MISSION_RESULT 1..=15 error mapping.
	for code, want := range map[uint8]struct {
		status int
		errID  string
	}{
		mavcodec.MAVMissionError:              {http.StatusUnprocessableEntity, "mission_error"},
		mavcodec.MAVMissionUnsupportedFrame:   {http.StatusUnprocessableEntity, "mission_unsupported_frame"},
		mavcodec.MAVMissionUnsupported:        {http.StatusUnprocessableEntity, "mission_unsupported"},
		mavcodec.MAVMissionNoSpace:            {http.StatusUnprocessableEntity, "mission_no_space"},
		mavcodec.MAVMissionInvalid:            {http.StatusUnprocessableEntity, "mission_invalid"},
		mavcodec.MAVMissionInvalidParam1:      {http.StatusUnprocessableEntity, "mission_invalid_param1"},
		mavcodec.MAVMissionInvalidParam2:      {http.StatusUnprocessableEntity, "mission_invalid_param2"},
		mavcodec.MAVMissionInvalidParam3:      {http.StatusUnprocessableEntity, "mission_invalid_param3"},
		mavcodec.MAVMissionInvalidParam4:      {http.StatusUnprocessableEntity, "mission_invalid_param4"},
		mavcodec.MAVMissionInvalidParam5X:     {http.StatusUnprocessableEntity, "mission_invalid_param5_x"},
		mavcodec.MAVMissionInvalidParam6Y:     {http.StatusUnprocessableEntity, "mission_invalid_param6_y"},
		mavcodec.MAVMissionInvalidParam7:      {http.StatusUnprocessableEntity, "mission_invalid_param7"},
		mavcodec.MAVMissionInvalidSequence:    {http.StatusUnprocessableEntity, "mission_invalid_sequence"},
		mavcodec.MAVMissionDenied:             {http.StatusConflict, "mission_denied"},
		mavcodec.MAVMissionOperationCancelled: {http.StatusConflict, "mission_cancelled"},
	} {
		ce := mapMissionAckError(code)
		if ce.Status != want.status || ce.Code != want.errID {
			t.Fatalf("mapMissionAckError(%d) = %+v, want (%d, %s)", code, ce, want.status, want.errID)
		}
	}

	// 5. Rogue #44.Count > 128 fails closed with 502 mission_count_exceeds_limit and 0 #51 item requests.
	targets.set(healthyRover)
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey:  vkey2,
				SessionGen:  1,
				PeerAddr:    loopPeer,
				SysID:       2,
				Seq:         11,
				LinkEpoch:   1,
				PacketOrder: 11,
				Message: mavcodec.MissionCount{
					Count:           129,
					TargetSystem:    mavcodec.GCSSystemID,
					TargetComponent: mavcodec.CompIDMissionPlanner,
					MissionType:     mavcodec.MAVMissionTypeMission,
				},
			})
		}
		return nil
	}
	sender.mu.Unlock()
	_, rogueErr := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2})
	var rogueCE *ControlError
	if !errors.As(rogueErr, &rogueCE) || rogueCE.Status != http.StatusBadGateway || rogueCE.Code != "mission_count_exceeds_limit" {
		t.Fatalf("rogue Count=129 err = %v, want 502 mission_count_exceeds_limit", rogueErr)
	}
	if gotReqInt := sender.countByMsgID(mavcodec.MsgIDMissionRequestInt); gotReqInt != 0 {
		t.Fatalf("rogue Count=129 sent %d #51 requests, want 0", gotReqInt)
	}

	// 6. Single-flight per-<vkey> slot does NOT block < 250 ms #84 deadman expiry, stop commands, or 1 Hz GCS #0 liveness,
	//    rejects a concurrent same-<vkey> transfer with 409 mission_transfer_in_flight, and aborts immediately on P1 edge.
	firstListSent := make(chan struct{}, 1)
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			select {
			case firstListSent <- struct{}{}:
			default:
			}
		}
		return nil
	}
	sender.mu.Unlock()

	// Engage active teleop lease before starting blocking download.
	if _, err := svc.SubmitTeleop(context.Background(), TeleopRequest{
		SysID: 2, Session: "s-live", Seq: 1, Frame: FrameLocalNED, Vx: 1.0, Engage: true,
	}); err != nil {
		t.Fatalf("SubmitTeleop before download: %v", err)
	}

	dlErrCh := make(chan error, 1)
	go func() {
		_, dErr := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2})
		dlErrCh <- dErr
	}()
	select {
	case <-firstListSent:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first #43 MISSION_REQUEST_LIST")
	}

	// Second concurrent transfer on the same vehicle fails closed immediately with 409 mission_transfer_in_flight.
	_, dupErr := svc.ClearMission(context.Background(), MissionClearRequest{SysID: 2})
	var dupCE *ControlError
	if !errors.As(dupErr, &dupCE) || dupCE.Status != http.StatusConflict || dupCE.Code != "mission_transfer_in_flight" {
		t.Fatalf("concurrent ClearMission err = %v, want 409 mission_transfer_in_flight", dupErr)
	}

	// Advance clock by 220 ms (< 250 ms deadman bound) while mission transfer is awaiting RTT:
	// teleop deadman clamp (zero-velocity #84) and hold-position #76 execute without waiting on the transfer!
	before84 := sender.countByMsgID(mavcodec.MsgIDSetPositionTargetLocalNED)
	now220 := advanceClock(220 * time.Millisecond)
	svc.Advance(context.Background(), now220)
	if after84 := sender.countByMsgID(mavcodec.MsgIDSetPositionTargetLocalNED); after84 != before84+1 {
		t.Fatalf("teleop deadman zero-#84 blocked during mission wait: before=%d after=%d", before84, after84)
	}
	if _, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 2, Action: ActionHoldPosition}); err != nil {
		t.Fatalf("HoldPosition blocked during mission wait: %v", err)
	}

	// Advance past 1 s while transfer is still active: 1 Hz GCS #0 liveness heartbeat fires for activeMissions!
	hbBefore1s := sender.countByMsgID(mavcodec.MsgIDHeartbeat)
	now1250 := advanceClock(1050 * time.Millisecond)
	svc.Advance(context.Background(), now1250)
	if hbAfter1s := sender.countByMsgID(mavcodec.MsgIDHeartbeat); hbAfter1s <= hbBefore1s {
		t.Fatalf("1 Hz GCS #0 heartbeat did not fire for active mission transfer: before=%d after=%d", hbBefore1s, hbAfter1s)
	}

	// P1 preemption edge immediately aborts the in-flight mission transfer without waiting for step timeout.
	p1Now := healthyRover
	p1Now.Authority = uxsvocab.AuthorityDirectCRSFOverride
	targets.set(p1Now)
	svc.OnTransitionEvent(mavlink.TransitionEvent{
		SysID:      2,
		VehicleKey: vkey2,
		SessionGen: 1,
		Kind:       mavlink.EventKindHeartbeatEdge,
		Authority:  uxsvocab.AuthorityDirectCRSFOverride,
	})
	select {
	case abortErr := <-dlErrCh:
		var ce *ControlError
		if !errors.As(abortErr, &ce) || ce.Status != http.StatusConflict || ce.Code != "authority_preempted" {
			t.Fatalf("aborted DownloadMission err = %v, want 409 authority_preempted", abortErr)
		}
	case <-time.After(time.Second):
		t.Fatal("in-flight DownloadMission did not abort promptly on P1 preemption")
	}
}

type testPacketSigner struct {
	key    mavcodec.SigningKey
	linkID uint8
	nowFn  func() time.Time

	mu         sync.Mutex
	lastOutTs  uint64
	inReplayTs map[mavlink.ReplayStreamKey]uint64
}

func newTestPacketSigner(key mavcodec.SigningKey, linkID uint8, nowFn func() time.Time) *testPacketSigner {
	return &testPacketSigner{
		key:        key,
		linkID:     linkID,
		nowFn:      nowFn,
		inReplayTs: make(map[mavlink.ReplayStreamKey]uint64),
	}
}

func (s *testPacketSigner) active() bool { return s != nil && !s.key.IsZero() }

func (s *testPacketSigner) nextOutTs() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ticks, err := mavcodec.SigningTimestampFromTime(s.nowFn().UTC())
	if err != nil {
		return 0, err
	}
	next := s.lastOutTs + 1
	if ticks > next {
		next = ticks
	}
	s.lastOutTs = next
	return next, nil
}

func (s *testPacketSigner) encodeOutbound(frame mavcodec.Frame) ([]byte, uint64, error) {
	outTs, err := s.nextOutTs()
	if err != nil {
		return nil, 0, err
	}
	raw, err := mavcodec.EncodeSignedFrame(frame, s.key, s.linkID, outTs)
	if err != nil {
		return nil, 0, err
	}
	return raw, outTs, nil
}

func (s *testPacketSigner) checkInbound(sysID, compID, linkID uint8, ts uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := mavlink.ReplayStreamKey{LinkID: linkID, SysID: sysID, CompID: compID}
	if prev, seen := s.inReplayTs[k]; seen && ts <= prev {
		return false
	}
	return ts > 0
}

func (s *testPacketSigner) commitInbound(sysID, compID, linkID uint8, ts uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := mavlink.ReplayStreamKey{LinkID: linkID, SysID: sysID, CompID: compID}
	if ts > s.inReplayTs[k] {
		s.inReplayTs[k] = ts
	}
}

type interceptingMissionUDPProxy struct {
	conn *net.UDPConn

	mu        sync.Mutex
	sent      []sentFrameRecord
	outFilter func(frame mavcodec.Frame, peer netip.AddrPort) (drop bool, extraAfter []mavcodec.Frame)

	signer *testPacketSigner
}

func (p *interceptingMissionUDPProxy) writeRaw(frame mavcodec.Frame, peer netip.AddrPort) (uint64, bool, error) {
	if p.signer.active() {
		raw, outTs, err := p.signer.encodeOutbound(frame)
		if err != nil {
			return 0, false, err
		}
		_, err = p.conn.WriteToUDPAddrPort(raw, peer)
		return outTs, true, err
	}
	raw, err := mavcodec.EncodeFrame(frame)
	if err != nil {
		return 0, false, err
	}
	_, err = p.conn.WriteToUDPAddrPort(raw, peer)
	return 0, false, err
}

func (p *interceptingMissionUDPProxy) SendFrame(frame mavcodec.Frame, peer netip.AddrPort) error {
	_, _, err := p.SendFrameWithTimestamp(frame, peer)
	return err
}

func (p *interceptingMissionUDPProxy) SendFrameWithTimestamp(frame mavcodec.Frame, peer netip.AddrPort) (uint64, bool, error) {
	p.mu.Lock()
	p.sent = append(p.sent, sentFrameRecord{frame: frame, peer: peer})
	filter := p.outFilter
	p.mu.Unlock()

	var drop bool
	var extras []mavcodec.Frame
	if filter != nil {
		drop, extras = filter(frame, peer)
	}
	if drop {
		if p.signer.active() {
			outTs, err := p.signer.nextOutTs()
			return outTs, true, err
		}
		return 0, false, nil
	}
	outTs, signed, err := p.writeRaw(frame, peer)
	if err != nil {
		return 0, false, err
	}
	for _, ex := range extras {
		_, _, _ = p.writeRaw(ex, peer)
	}
	return outTs, signed, nil
}

func (p *interceptingMissionUDPProxy) setOutFilter(fn func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame)) {
	p.mu.Lock()
	p.outFilter = fn
	p.mu.Unlock()
}

func (p *interceptingMissionUDPProxy) sentSnapshot() []sentFrameRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := make([]sentFrameRecord, len(p.sent))
	copy(cp, p.sent)
	return cp
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionUnsignedLoopbackWireParityRetriesAndAdversarialAttributionWithMockSITL(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	tracker, err := mavlink.NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	proxy := &interceptingMissionUDPProxy{conn: sink}
	store := newFakeCommandStore()
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              tracker,
		Sender:               proxy,
		Store:                store,
		CommandAckTimeout:    1500 * time.Millisecond,
		MissionRetryInterval: 80 * time.Millisecond,
		MissionStepTimeout:   450 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var inMu sync.Mutex
	var inFilter func(frame mavcodec.Frame, addr netip.AddrPort) (drop bool, injectAfter []mavcodec.Frame)
	setInFilter := func(fn func(frame mavcodec.Frame, addr netip.AddrPort) (bool, []mavcodec.Frame)) {
		inMu.Lock()
		inFilter = fn
		inMu.Unlock()
	}
	ingestInbound := func(f mavcodec.Frame, addr netip.AddrPort) {
		now := time.Now().UTC()
		out := tracker.IngestFrame(f, addr, now)
		deliverTrackerOutcome(svc, out, now)
	}

	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		buf := make([]byte, 1024)
		for {
			n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
			if rErr != nil {
				return
			}
			frame, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			inMu.Lock()
			flt := inFilter
			inMu.Unlock()
			var drop bool
			var extras []mavcodec.Frame
			if flt != nil {
				drop, extras = flt(frame, addr)
			}
			if !drop {
				ingestInbound(frame, addr)
			}
			for _, ex := range extras {
				ingestInbound(ex, addr)
			}
		}
	}()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   sink.LocalAddr().String(),
		Vehicles:     3,
		KinematicsHz: 50.0,
		HeartbeatHz:  10.0,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	defer func() {
		_ = swarm.Stop(context.Background())
		_ = sink.Close()
		<-rxDone
	}()

	waitAdmitted := func(sysid uint8) mavlink.ActuationTarget {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if tgt, ok := tracker.ActuationTarget(sysid); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.PeerAddr.IsValid() {
				return tgt
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for admitted sysid %d", sysid)
		return mavlink.ActuationTarget{}
	}
	waitAdmitted(1)
	roverTgt := waitAdmitted(2)
	waitAdmitted(3)

	// 1. Initial empty store download returns count=0, items=[].
	emptyDL, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	if err != nil || emptyDL.Count != 0 || len(emptyDL.Items) != 0 {
		t.Fatalf("initial empty DownloadMission = (%+v, %v), want count=0 items=[]", emptyDL, err)
	}

	// 2. Full 128-waypoint upload + lossless download round-trip (covering nil<->NaN yaw, finite yaw, both frames, accept_radius_m) + clear.
	yawHeading := 135.5
	maxPlan := make([]MissionWaypoint, MaxMissionWaypoints)
	for i := 0; i < MaxMissionWaypoints; i++ {
		frame := MissionFrameGlobalRelativeAltInt
		var yaw *float64
		var rad float64
		if i%2 == 1 {
			frame = MissionFrameGlobalInt
			y := yawHeading
			yaw = &y
			rad = 2.5
		}
		maxPlan[i] = MissionWaypoint{
			Frame:         frame,
			LatE7:         377749000 + int32(i*100),
			LonE7:         -1224194000 - int32(i*100),
			AltM:          float64(i % 15),
			AcceptRadiusM: rad,
			YawDeg:        yaw,
		}
	}
	up128, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: maxPlan})
	if err != nil || up128.Count != MaxMissionWaypoints {
		t.Fatalf("128-item UploadMission = (%+v, %v)", up128, err)
	}
	dl128, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	if err != nil || dl128.Count != MaxMissionWaypoints || len(dl128.Items) != MaxMissionWaypoints {
		t.Fatalf("128-item DownloadMission = (%+v, %v)", dl128, err)
	}
	for i, got := range dl128.Items {
		want := maxPlan[i]
		if got.Seq == nil || int(*got.Seq) != i || got.Frame != want.Frame ||
			got.LatE7 != want.LatE7 || got.LonE7 != want.LonE7 ||
			got.AltM != want.AltM || got.AcceptRadiusM != want.AcceptRadiusM {
			t.Fatalf("item[%d] mismatch: got %+v want %+v", i, got, want)
		}
		if (want.YawDeg == nil) != (got.YawDeg == nil) || (want.YawDeg != nil && *got.YawDeg != *want.YawDeg) {
			t.Fatalf("item[%d] yaw mismatch: got %v want %v", i, got.YawDeg, want.YawDeg)
		}
	}
	if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
		t.Fatalf("ClearMission after 128-item upload: %v", err)
	}

	// 3. Packet-loss recovery: lost initial #44, lost #51(1), lost intermediate #73(1) (recovered by vehicle's 500 ms timer
	//    with ZERO periodic GCS intermediate resends), and lost final #47.
	threeItemPlan := []MissionWaypoint{
		{LatE7: 377750000, LonE7: -1224190000, AltM: 0},
		{LatE7: 377751000, LonE7: -1224191000, AltM: 0, AcceptRadiusM: 3.0},
		{LatE7: 377752000, LonE7: -1224192000, AltM: 0, YawDeg: &yawHeading},
	}
	var droppedCount44, droppedInter73, sentInter73 atomic.Int32
	var droppedReqInt0, droppedFinalAck47 atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if peer != roverTgt.PeerAddr {
			return false, nil
		}
		switch m := frame.Message.(type) {
		case mavcodec.MissionCount:
			if droppedCount44.CompareAndSwap(0, 1) {
				return true, nil
			}
		case mavcodec.MissionItemInt:
			if m.Seq == 1 {
				sentInter73.Add(1)
				if droppedInter73.CompareAndSwap(0, 1) {
					return true, nil
				}
			}
		}
		return false, nil
	})
	setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if frame.SystemID != 2 {
			return false, nil
		}
		switch m := frame.Message.(type) {
		case mavcodec.MissionRequestInt:
			if m.Seq == 0 && droppedReqInt0.CompareAndSwap(0, 1) {
				return true, nil
			}
		case mavcodec.MissionAck:
			if m.Type == mavcodec.MAVMissionAccepted && droppedFinalAck47.CompareAndSwap(0, 1) {
				return true, nil
			}
		}
		return false, nil
	})
	// Temporarily raise step timeout above mocksitl's 500 ms #51 retry cadence for intermediate #73 drop recovery.
	svc.missionStepTimeout = 1200 * time.Millisecond
	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: threeItemPlan}); err != nil {
		t.Fatalf("lossy UploadMission failed: %v", err)
	}
	svc.missionStepTimeout = 450 * time.Millisecond
	proxy.setOutFilter(nil)
	setInFilter(nil)
	// Intermediate #73(1) MUST be sent exactly twice: once for initial #51(1) (dropped) and once for vehicle's 500 ms #51(1) retry!
	if droppedCount44.Load() != 1 || droppedInter73.Load() != 1 || droppedReqInt0.Load() != 1 || droppedFinalAck47.Load() != 1 {
		t.Fatalf("lossy upload hook counters = (c44=%d i73=%d r51=%d ack47=%d), want all 1",
			droppedCount44.Load(), droppedInter73.Load(), droppedReqInt0.Load(), droppedFinalAck47.Load())
	}
	if got := sentInter73.Load(); got != 2 {
		t.Fatalf("intermediate #73(1) send count = %d, want 2 (1 initial + 1 vehicle-driven retry; zero GCS periodic resends)", got)
	}

	// 4. Ordinary repeated unsigned loopback operations across >= 256-packet sequence wraps succeed cleanly.
	startTgt, _ := tracker.ActuationTarget(2)
	wrapDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(wrapDeadline) {
		if cur, ok := tracker.ActuationTarget(2); ok && cur.PacketOrder >= startTgt.PacketOrder+270 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cur, _ := tracker.ActuationTarget(2); cur.PacketOrder < startTgt.PacketOrder+260 {
		t.Fatalf("did not advance >= 256 packets for wrap check: start=%d cur=%d", startTgt.PacketOrder, cur.PacketOrder)
	}
	if dlWrap, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlWrap.Count != 3 {
		t.Fatalf("post-256-wrap DownloadMission = (%+v, %v), want count=3", dlWrap, err)
	}

	// 5. Wire denials & cancellations:
	//    a) Start mission on Rover #2 -> Running denies ClearMission with 409 mission_denied; pause stops it.
	awaitCmdConfirmed := func(label, cmdID string) {
		t.Helper()
		dl := time.Now().Add(2500 * time.Millisecond)
		for time.Now().Before(dl) {
			svc.Advance(ctx, time.Now().UTC())
			if ent, ok := store.get(cmdID); ok && ent.PhaseState == PhaseConfirmed {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		ent, _ := store.get(cmdID)
		t.Fatalf("timed out waiting for %s (%s) PhaseConfirmed: got %+v", label, cmdID, ent)
	}
	startCmd, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionStart})
	if err != nil {
		t.Fatalf("SubmitCommand mission-start: %v", err)
	}
	awaitCmdConfirmed("mission-start", startCmd.CommandID)
	_, runningClearErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
	var rcCE *ControlError
	if !errors.As(runningClearErr, &rcCE) || rcCE.Status != http.StatusConflict || rcCE.Code != "mission_denied" {
		t.Fatalf("Running ClearMission err = %v, want 409 mission_denied", runningClearErr)
	}
	pauseCmd, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionPause})
	if err != nil {
		t.Fatalf("SubmitCommand mission-pause: %v", err)
	}
	awaitCmdConfirmed("mission-pause #1", pauseCmd.CommandID)

	//    b) mission-start (300) issued while a multi-item upload is staged cancels the staged upload with 409 mission_cancelled!
	stageReady := make(chan struct{}, 1)
	proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if peer == roverTgt.PeerAddr {
			if it, ok := frame.Message.(mavcodec.MissionItemInt); ok && it.Seq == 1 {
				select {
				case stageReady <- struct{}{}:
				default:
				}
				return true, nil
			}
		}
		return false, nil
	})
	upCancelCh := make(chan error, 1)
	go func() {
		_, uErr := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: threeItemPlan})
		upCancelCh <- uErr
	}()
	select {
	case <-stageReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for staged upload #73(1)")
	}
	if _, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionStart}); err != nil {
		t.Fatalf("SubmitCommand mission-start during staged upload: %v", err)
	}
	var cancelErr error
	select {
	case cancelErr = <-upCancelCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for staged upload cancellation")
	}
	proxy.setOutFilter(nil)
	var cancelCE *ControlError
	if !errors.As(cancelErr, &cancelCE) || cancelCE.Status != http.StatusConflict || cancelCE.Code != "mission_cancelled" {
		t.Fatalf("mission-start staged upload cancellation err = %v, want 409 mission_cancelled", cancelErr)
	}
	// Pause again so Rover #2 is stopped for adversarial transfer histories.
	pauseCmd2, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionPause})
	if err != nil {
		t.Fatalf("SubmitCommand mission-pause #2: %v", err)
	}
	awaitCmdConfirmed("mission-pause #2", pauseCmd2.CommandID)

	// 6. Zero-retry UDP-duplicated #47(ACCEPTED) across:
	//    (a) upload A -> clear where all #45 packets are dropped and a duplicate #47(ACCEPTED) arrives: MUST fail 504 (never false 200)!
	planA := []MissionWaypoint{
		{LatE7: 377760000, LonE7: -1224200000, AltM: 0},
		{LatE7: 377761000, LonE7: -1224210000, AltM: 0},
	}
	planB := []MissionWaypoint{
		{LatE7: 377770000, LonE7: -1224300000, AltM: 0},
		{LatE7: 377771000, LonE7: -1224310000, AltM: 0},
	}
	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planA}); err != nil {
		t.Fatalf("UploadMission planA: %v", err)
	}
	var injectedClearDupAck atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if peer == roverTgt.PeerAddr {
			if _, isClear := frame.Message.(mavcodec.MissionClearAll); isClear {
				return true, nil // Drop every #45!
			}
		}
		return false, nil
	})
	setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if frame.SystemID == 2 && injectedClearDupAck.CompareAndSwap(0, 1) {
			dupAck := mavcodec.Frame{
				Sequence:    frame.Sequence,
				SystemID:    2,
				ComponentID: mavcodec.CompIDAutopilot1,
				Message: mavcodec.MissionAck{
					TargetSystem:    mavcodec.GCSSystemID,
					TargetComponent: mavcodec.CompIDMissionPlanner,
					Type:            mavcodec.MAVMissionAccepted,
					MissionType:     mavcodec.MAVMissionTypeMission,
				},
			}
			return false, []mavcodec.Frame{dupAck}
		}
		return false, nil
	})
	_, dupClearErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
	proxy.setOutFilter(nil)
	setInFilter(nil)
	if injectedClearDupAck.Load() != 1 {
		t.Fatalf("injectedClearDupAck = %d, want 1", injectedClearDupAck.Load())
	}
	var dupClearCE *ControlError
	if !errors.As(dupClearErr, &dupClearCE) || dupClearCE.Status != http.StatusGatewayTimeout || dupClearCE.Code != "mission_commit_unknown" {
		t.Fatalf("upload A -> lost-#45 clear with duplicate #47(ACCEPTED) err = %v, want 504 mission_commit_unknown", dupClearErr)
	}

	//    (b) upload A -> equal-length upload B where final #73(1) of B is dropped and duplicate #47(ACCEPTED) from A arrives:
	//        same-slot read-back detects A != B and fails 504 (never false 200 claiming B committed)!
	var injectedEqUploadDupAck atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if peer == roverTgt.PeerAddr {
			if it, isItem := frame.Message.(mavcodec.MissionItemInt); isItem && it.Seq == 1 {
				return true, nil // Drop final #73(1) of planB!
			}
		}
		return false, nil
	})
	setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if frame.SystemID == 2 {
			if req, isReq := frame.Message.(mavcodec.MissionRequestInt); isReq && req.Seq == 1 && injectedEqUploadDupAck.CompareAndSwap(0, 1) {
				dupAck := mavcodec.Frame{
					Sequence:    frame.Sequence,
					SystemID:    2,
					ComponentID: mavcodec.CompIDAutopilot1,
					Message: mavcodec.MissionAck{
						TargetSystem:    mavcodec.GCSSystemID,
						TargetComponent: mavcodec.CompIDMissionPlanner,
						Type:            mavcodec.MAVMissionAccepted,
						MissionType:     mavcodec.MAVMissionTypeMission,
					},
				}
				return false, []mavcodec.Frame{dupAck}
			}
		}
		return false, nil
	})
	_, dupEqErr := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planB})
	proxy.setOutFilter(nil)
	setInFilter(nil)
	if injectedEqUploadDupAck.Load() != 1 {
		t.Fatalf("injectedEqUploadDupAck = %d, want 1", injectedEqUploadDupAck.Load())
	}
	var dupEqCE *ControlError
	if !errors.As(dupEqErr, &dupEqCE) || dupEqCE.Status != http.StatusGatewayTimeout || dupEqCE.Code != "mission_commit_unknown" {
		t.Fatalf("upload A -> lost-final-#73 equal-length upload B with duplicate #47(ACCEPTED) err = %v, want 504 mission_commit_unknown", dupEqErr)
	}
	// Let mocksitl's 1.5s staging timeout clear before next operation, or clear store cleanly.
	if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
		t.Fatalf("ClearMission before clear->upload dup check: %v", err)
	}

	//    (c) clear -> upload B where final #73(1) of B is dropped once and duplicate #47(ACCEPTED) from clear arrives:
	//        same-slot read-back detects Count=0 != 2, immediately resends final #73(1), and commits planB!
	var droppedOnceFinalB, injectedPostClearDupAck atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if peer == roverTgt.PeerAddr {
			if it, isItem := frame.Message.(mavcodec.MissionItemInt); isItem && it.Seq == 1 && droppedOnceFinalB.CompareAndSwap(0, 1) {
				return true, nil // Drop ONLY first final #73(1)!
			}
		}
		return false, nil
	})
	setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if frame.SystemID == 2 {
			if req, isReq := frame.Message.(mavcodec.MissionRequestInt); isReq && req.Seq == 1 && injectedPostClearDupAck.CompareAndSwap(0, 1) {
				dupAck := mavcodec.Frame{
					Sequence:    frame.Sequence,
					SystemID:    2,
					ComponentID: mavcodec.CompIDAutopilot1,
					Message: mavcodec.MissionAck{
						TargetSystem:    mavcodec.GCSSystemID,
						TargetComponent: mavcodec.CompIDMissionPlanner,
						Type:            mavcodec.MAVMissionAccepted,
						MissionType:     mavcodec.MAVMissionTypeMission,
					},
				}
				return false, []mavcodec.Frame{dupAck}
			}
		}
		return false, nil
	})
	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planB}); err != nil {
		t.Fatalf("clear -> upload B recovery after duplicate #47(ACCEPTED): %v", err)
	}
	proxy.setOutFilter(nil)
	setInFilter(nil)
	if droppedOnceFinalB.Load() != 1 || injectedPostClearDupAck.Load() != 1 {
		t.Fatalf("clear->upload hooks = (drop=%d dupAck=%d), want (1, 1)", droppedOnceFinalB.Load(), injectedPostClearDupAck.Load())
	}
	dlB, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	if err != nil || dlB.Count != 2 || dlB.Items[0].LatE7 != planB[0].LatE7 {
		t.Fatalf("verified planB after clear->upload recovery = (%+v, %v)", dlB, err)
	}

	// 7. Pre-step < 256-window delayed #44(0) (genuinely held unconsumed sequence slot reordered by <= 4 packets)
	//    is discarded via PacketOrder <= stepStartOrder!
	var heldSeq atomic.Uint32
	var capturedHeld, afterHeldCount, injectedOldPreStep atomic.Int32
	readyAfterHeld := make(chan struct{}, 1)
	setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if frame.SystemID != 2 {
			return false, nil
		}
		// Hold back one real non-heartbeat telemetry sequence slot before DownloadMission starts
		// so seenSeqOrder[heldSeq] remains unconsumed across a 2-packet reorder!
		if _, isHB := frame.Message.(mavcodec.Heartbeat); !isHB && capturedHeld.CompareAndSwap(0, 1) {
			heldSeq.Store(uint32(frame.Sequence))
			return true, nil
		}
		if capturedHeld.Load() == 1 && afterHeldCount.Add(1) == 2 {
			select {
			case readyAfterHeld <- struct{}{}:
			default:
			}
		}
		if mc, isCount := frame.Message.(mavcodec.MissionCount); isCount && mc.Count == 2 && injectedOldPreStep.CompareAndSwap(0, 1) {
			staleZero := mavcodec.Frame{
				Sequence:    uint8(heldSeq.Load()),
				SystemID:    2,
				ComponentID: mavcodec.CompIDAutopilot1,
				Message: mavcodec.MissionCount{
					Count:           0,
					TargetSystem:    mavcodec.GCSSystemID,
					TargetComponent: mavcodec.CompIDMissionPlanner,
					MissionType:     mavcodec.MAVMissionTypeMission,
				},
			}
			ingestInbound(staleZero, roverTgt.PeerAddr)
			return false, nil
		}
		return false, nil
	})
	select {
	case <-readyAfterHeld:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for 2 post-held telemetry packets")
	}
	dlPreStep, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	setInFilter(nil)
	if injectedOldPreStep.Load() != 1 {
		t.Fatalf("injectedOldPreStep = %d, want 1", injectedOldPreStep.Load())
	}
	if err != nil || dlPreStep.Count != 2 {
		t.Fatalf("pre-step <256-window stale #44(0) was not discarded: (%+v, %v)", dlPreStep, err)
	}

	// 8. Unanswered prior unsigned #43 retry across a sequence gap + >= 256-packet wrap returns 504 mission_commit_unknown!
	var capturedFirst44Seq atomic.Uint32
	var droppedFirst44 atomic.Int32
	setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if frame.SystemID == 2 {
			if _, isCount := frame.Message.(mavcodec.MissionCount); isCount && droppedFirst44.CompareAndSwap(0, 1) {
				capturedFirst44Seq.Store(uint32(frame.Sequence))
				return true, nil // Drop first #44, creating a real vehicle sequence gap and GCS #43 retry!
			}
		}
		return false, nil
	})
	if _, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil {
		t.Fatalf("DownloadMission with 1 dropped #44 should recover within step: %v", err)
	}
	setInFilter(nil)
	if droppedFirst44.Load() != 1 {
		t.Fatalf("droppedFirst44 = %d, want 1", droppedFirst44.Load())
	}

	// Advance >= 256 vehicle packets so the delayed/missing sequence number wraps around!
	gapStart, _ := tracker.ActuationTarget(2)
	gapDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(gapDeadline) {
		if cur, ok := tracker.ActuationTarget(2); ok && cur.PacketOrder >= gapStart.PacketOrder+260 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cur, _ := tracker.ActuationTarget(2); cur.PacketOrder < gapStart.PacketOrder+260 {
		t.Fatalf("did not advance >= 256 packets after dropped #44: start=%d cur=%d", gapStart.PacketOrder, cur.PacketOrder)
	}
	delayedSeq := uint8(capturedFirst44Seq.Load())
	// Hold real #44 on next download and inject the 256-wrapped delayed #44(0) carrying delayedSeq!
	setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if frame.SystemID == 2 {
			if _, isCount := frame.Message.(mavcodec.MissionCount); isCount {
				wrappedStale := mavcodec.Frame{
					Sequence:    delayedSeq,
					SystemID:    2,
					ComponentID: mavcodec.CompIDAutopilot1,
					Message: mavcodec.MissionCount{
						Count:           0,
						TargetSystem:    mavcodec.GCSSystemID,
						TargetComponent: mavcodec.CompIDMissionPlanner,
						MissionType:     mavcodec.MAVMissionTypeMission,
					},
				}
				return true, []mavcodec.Frame{wrappedStale}
			}
		}
		return false, nil
	})
	_, wrapAmbigErr := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	setInFilter(nil)
	var wrapCE *ControlError
	if !errors.As(wrapAmbigErr, &wrapCE) || wrapCE.Status != http.StatusGatewayTimeout || wrapCE.Code != "mission_commit_unknown" {
		t.Fatalf("256-wrapped delayed #44 after unanswered #43 retry err = %v, want 504 mission_commit_unknown", wrapAmbigErr)
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionSignedNetworkWireParityDuplicateRequestAndReplayAttributionWithMockSITL(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	rawKey := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(0x31 + i)
	}
	sigKey, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}

	var clockMu sync.Mutex
	var wallOffset time.Duration
	nowFn := func() time.Time {
		clockMu.Lock()
		off := wallOffset
		clockMu.Unlock()
		return time.Now().UTC().Add(off)
	}
	advanceWall := func(d time.Duration) {
		clockMu.Lock()
		wallOffset += d
		clockMu.Unlock()
	}

	signer := newTestPacketSigner(sigKey, 7, nowFn)
	tracker, err := mavlink.NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	tracker.SetSigningActive(true)

	proxy := &interceptingMissionUDPProxy{conn: sink, signer: signer}
	store := newFakeCommandStore()
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              tracker,
		Sender:               proxy,
		Store:                store,
		Now:                  nowFn,
		MonoNow:              nowFn,
		MissionRetryInterval: 80 * time.Millisecond,
		MissionStepTimeout:   400 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var inMu sync.Mutex
	var rawInHook func(raw []byte, frame mavcodec.Frame, sig mavcodec.Signature) (replayBefore [][]byte, drop bool, replayAfter [][]byte)
	setRawInHook := func(fn func(raw []byte, frame mavcodec.Frame, sig mavcodec.Signature) ([][]byte, bool, [][]byte)) {
		inMu.Lock()
		rawInHook = fn
		inMu.Unlock()
	}

	processRawDatagram := func(pkt []byte, addr netip.AddrPort) {
		frame, sig, decErr := mavcodec.DecodeVerifiedFrame(pkt, sigKey)
		if decErr != nil {
			return
		}
		normAddr := netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
		if !signer.checkInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp) {
			return
		}
		now := nowFn()
		out := tracker.IngestSignedFrameWithClock(frame, normAddr, now, now, true, sig.Timestamp)
		if out.Accepted {
			signer.commitInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp)
			deliverTrackerOutcome(svc, out, now)
		}
	}

	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		buf := make([]byte, 1024)
		for {
			n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
			if rErr != nil {
				return
			}
			pkt := append([]byte(nil), buf[:n]...)
			frame, sig, decErr := mavcodec.DecodeVerifiedFrame(pkt, sigKey)
			if decErr != nil {
				continue
			}
			inMu.Lock()
			hook := rawInHook
			inMu.Unlock()
			var replayBefore, replayAfter [][]byte
			var drop bool
			if hook != nil {
				replayBefore, drop, replayAfter = hook(pkt, frame, sig)
			}
			for _, rp := range replayBefore {
				processRawDatagram(rp, addr)
			}
			if !drop {
				processRawDatagram(pkt, addr)
			}
			for _, rp := range replayAfter {
				processRawDatagram(rp, addr)
			}
		}
	}()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   sink.LocalAddr().String(),
		SigningKey:   sigKey,
		KinematicsHz: 50.0,
		HeartbeatHz:  10.0,
		Now:          nowFn,
		Peers: []mocksitl.PeerSpec{
			{
				SysID:    2,
				Domain:   mavcodec.DomainRover,
				LinkTier: mavcodec.LinkTierDirectBench,
				Mode:     mavcodec.ModeHoldPosition,
				Ingress:  mocksitl.IngressNetworkSigned,
			},
		},
	})
	if err != nil {
		t.Fatalf("mocksitl.Start signed: %v", err)
	}
	defer func() {
		_ = swarm.Stop(context.Background())
		_ = sink.Close()
		<-rxDone
	}()

	admittedSigned := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.ClockSyncLocked {
			admittedSigned = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !admittedSigned {
		t.Fatal("timed out waiting for signed Rover #2 admission with ClockSyncLocked")
	}
	// Advance >= 5 s past post-connect signing holdoff so signed mission transfers are authorized.
	advanceWall(5500 * time.Millisecond)

	// 1. Capture a real signed #44(0) reply while store is empty AND verify IngressNetworkSigned drops a network-duplicated
	//    copy of the exact same signed #43 UDP datagram (sig.Timestamp <= inSigningTs -> 0 duplicate replies!).
	var savedSignedCount0 []byte
	var count0Replies atomic.Int32
	var dupSent43 atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			raw, _, encErr := signer.encodeOutbound(frame)
			if encErr == nil {
				dupSent43.Add(1)
				// Deliver TWO identical byte-for-byte network copies of the signed #43 datagram!
				_, _ = sink.WriteToUDPAddrPort(raw, peer)
				_, _ = sink.WriteToUDPAddrPort(raw, peer)
			}
			return true, nil
		}
		return false, nil
	})
	setRawInHook(func(raw []byte, frame mavcodec.Frame, _ mavcodec.Signature) ([][]byte, bool, [][]byte) {
		if mc, ok := frame.Message.(mavcodec.MissionCount); ok && mc.Count == 0 {
			count0Replies.Add(1)
			if len(savedSignedCount0) == 0 {
				savedSignedCount0 = append([]byte(nil), raw...)
			}
		}
		return nil, false, nil
	})
	if dl0, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dl0.Count != 0 {
		t.Fatalf("signed empty DownloadMission = (%+v, %v)", dl0, err)
	}
	proxy.setOutFilter(nil)
	// Keep rawInHook attached across settle dwell so any late duplicate #44(0) would be counted!
	time.Sleep(80 * time.Millisecond)
	setRawInHook(nil)
	if dupSent43.Load() == 0 || count0Replies.Load() != 1 {
		t.Fatalf("network-duplicated signed #43 (dupSent=%d) produced %d #44(0) replies from IngressNetworkSigned peer, want 1", dupSent43.Load(), count0Replies.Load())
	}

	// 2. Upload Plan A (2 items), verify IngressNetworkSigned ALSO drops a network-duplicated copy of signed #51(0),
	//    capture Plan A's signed #73(0), upload equal-length Plan B (2 items), advance >= 256 packets, and prove:
	//    (a) Replaying savedSignedCount0 BEFORE genuine #44 across a 256-packet wrap is rejected (never observing Count = 0)!
	//    (b) Replaying Plan A's signed #73(0) BEFORE genuine #73(0) across a 256-packet wrap is rejected, returning exact Plan B!
	planA := []MissionWaypoint{
		{LatE7: 377751111, LonE7: -1224191111, AltM: 1},
		{LatE7: 377752222, LonE7: -1224192222, AltM: 2},
	}
	planB := []MissionWaypoint{
		{LatE7: 377763333, LonE7: -1224293333, AltM: 3},
		{LatE7: 377764444, LonE7: -1224294444, AltM: 4},
	}
	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planA}); err != nil {
		t.Fatalf("signed UploadMission planA: %v", err)
	}
	var savedPlanAItem0 []byte
	var item0Replies, dupSent51 atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if reqInt, isReq := frame.Message.(mavcodec.MissionRequestInt); isReq && reqInt.Seq == 0 {
			raw, _, encErr := signer.encodeOutbound(frame)
			if encErr == nil {
				dupSent51.Add(1)
				_, _ = sink.WriteToUDPAddrPort(raw, peer)
				_, _ = sink.WriteToUDPAddrPort(raw, peer)
			}
			return true, nil
		}
		return false, nil
	})
	setRawInHook(func(raw []byte, frame mavcodec.Frame, _ mavcodec.Signature) ([][]byte, bool, [][]byte) {
		if it, ok := frame.Message.(mavcodec.MissionItemInt); ok && it.Seq == 0 {
			item0Replies.Add(1)
			if len(savedPlanAItem0) == 0 {
				savedPlanAItem0 = append([]byte(nil), raw...)
			}
		}
		return nil, false, nil
	})
	if dlA, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlA.Count != 2 {
		t.Fatalf("signed DownloadMission planA = (%+v, %v)", dlA, err)
	}
	proxy.setOutFilter(nil)
	time.Sleep(80 * time.Millisecond)
	setRawInHook(nil)
	if dupSent51.Load() == 0 || item0Replies.Load() != 1 {
		t.Fatalf("network-duplicated signed #51(0) (dupSent=%d) produced %d #73(0) replies, want 1", dupSent51.Load(), item0Replies.Load())
	}

	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planB}); err != nil {
		t.Fatalf("signed UploadMission planB: %v", err)
	}

	// Wait >= 256 signed telemetry frames with a fixed deadline.
	preWrap, _ := tracker.ActuationTarget(2)
	wrapSigDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(wrapSigDeadline) {
		if cur, ok := tracker.ActuationTarget(2); ok && cur.PacketOrder >= preWrap.PacketOrder+260 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if cur, _ := tracker.ActuationTarget(2); cur.PacketOrder < preWrap.PacketOrder+260 {
		t.Fatalf("did not advance >= 256 signed packets: start=%d cur=%d", preWrap.PacketOrder, cur.PacketOrder)
	}

	// Inject 256-wrapped savedSignedCount0 AND savedPlanAItem0 BEFORE genuine replies during standalone DownloadMission:
	// both stale signed packets are dropped and DownloadMission returns exact Plan B!
	var replayedBeforeCount, replayedBeforeItem0 atomic.Int32
	setRawInHook(func(_ []byte, frame mavcodec.Frame, _ mavcodec.Signature) ([][]byte, bool, [][]byte) {
		switch m := frame.Message.(type) {
		case mavcodec.MissionCount:
			replayedBeforeCount.Add(1)
			return [][]byte{savedSignedCount0}, false, nil
		case mavcodec.MissionItemInt:
			if m.Seq == 0 {
				replayedBeforeItem0.Add(1)
				return [][]byte{savedPlanAItem0}, false, nil
			}
		}
		return nil, false, nil
	})
	dlSignedB, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	setRawInHook(nil)
	if replayedBeforeCount.Load() == 0 || replayedBeforeItem0.Load() == 0 {
		t.Fatalf("pre-reply replay hooks did not fire: count=%d item0=%d", replayedBeforeCount.Load(), replayedBeforeItem0.Load())
	}
	if err != nil || dlSignedB.Count != 2 || dlSignedB.Items[0].LatE7 != planB[0].LatE7 {
		t.Fatalf("signed DownloadMission with 256-wrapped replayed #44(0)/#73(0) = (%+v, %v), want planB", dlSignedB, err)
	}

	// Lost-#45 ClearMission with injected savedSignedCount0 MUST fail 504 (never falsely confirming clear!).
	var injectedSignedClearCount0 atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if _, isClear := frame.Message.(mavcodec.MissionClearAll); isClear {
			return true, nil
		}
		return false, nil
	})
	setRawInHook(func(_ []byte, frame mavcodec.Frame, _ mavcodec.Signature) ([][]byte, bool, [][]byte) {
		if injectedSignedClearCount0.CompareAndSwap(0, 1) {
			return [][]byte{savedSignedCount0}, false, nil
		}
		if _, isCount := frame.Message.(mavcodec.MissionCount); isCount {
			return [][]byte{savedSignedCount0}, true, nil
		}
		return nil, false, nil
	})
	_, lostSignedClearErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
	proxy.setOutFilter(nil)
	setRawInHook(nil)
	if injectedSignedClearCount0.Load() != 1 {
		t.Fatalf("injectedSignedClearCount0 = %d, want 1", injectedSignedClearCount0.Load())
	}
	var lscCE *ControlError
	if !errors.As(lostSignedClearErr, &lscCE) || lscCE.Status != http.StatusGatewayTimeout || lscCE.Code != "mission_commit_unknown" {
		t.Fatalf("signed lost-#45 ClearMission with replayed #44(0) err = %v, want 504 mission_commit_unknown", lostSignedClearErr)
	}

	// 3. Unfenced unanswered signed #43 retry returns 504 mission_commit_unknown on the next DownloadMission AND is NOT
	//    cleared by ClearMission's #47(ACCEPTED); a clean single-send UploadMission (#44 -> #51(0)) fences it cleanly,
	//    and similarly #43 -> #44 fences a prior unanswered signed #51(0) item retry!
	proxy.setOutFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			return true, nil // Drop all #43 so signed list request remains unanswered!
		}
		return false, nil
	})
	if _, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err == nil {
		t.Fatal("expected dropped signed #43 DownloadMission to time out")
	}
	proxy.setOutFilter(nil)

	// Next DownloadMission sees unfenced prior unanswered signed #43 and fails closed with 504 mission_commit_unknown!
	_, unfencedErr := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	var unfCE *ControlError
	if !errors.As(unfencedErr, &unfCE) || unfCE.Status != http.StatusGatewayTimeout || unfCE.Code != "mission_commit_unknown" {
		t.Fatalf("unfenced prior signed #43 DownloadMission err = %v, want 504 mission_commit_unknown", unfencedErr)
	}

	// ClearMission's #47(ACCEPTED) MUST NOT clear hasUnansweredSignedList, so ClearMission's verification read-back ALSO fails 504!
	_, clearUnfencedErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
	var cuCE *ControlError
	if !errors.As(clearUnfencedErr, &cuCE) || cuCE.Status != http.StatusGatewayTimeout || cuCE.Code != "mission_commit_unknown" {
		t.Fatalf("signed ClearMission #47 falsely fenced unanswered #43: err=%v, want 504 mission_commit_unknown", clearUnfencedErr)
	}

	// Single-send UploadMission sends #44 (sentCount44 == 1, !hasUnclosedSignedUpload) and receives #51(0),
	// which provably fences prior unanswered #43 so same-slot verification and subsequent DownloadMission succeed!
	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planB}); err != nil {
		t.Fatalf("signed single-send UploadMission fencing prior unanswered #43 failed: %v", err)
	}
	if dlAfterUploadFence, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlAfterUploadFence.Count != 2 {
		t.Fatalf("signed DownloadMission after UploadMission fence = (%+v, %v), want count=2", dlAfterUploadFence, err)
	}

	// Symmetric #51(0) item retry case: drop #51(0) so signed item 0 read times out (hasUnansweredSignedItem[0] = true),
	// then run a fresh DownloadMission whose step 1 (#43 -> #44 with zero unanswered #43) fences hasUnansweredSignedItem[0]
	// before step 2 (#51(0) -> #73(0)) reads the items!
	proxy.setOutFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if reqInt, isReq := frame.Message.(mavcodec.MissionRequestInt); isReq && reqInt.Seq == 0 {
			return true, nil
		}
		return false, nil
	})
	if _, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err == nil {
		t.Fatal("expected dropped signed #51(0) DownloadMission to time out")
	}
	proxy.setOutFilter(nil)
	if dlAfterCountFence, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlAfterCountFence.Count != 2 {
		t.Fatalf("signed DownloadMission fencing prior unanswered #51(0) via #43->#44 = (%+v, %v), want count=2", dlAfterCountFence, err)
	}
	if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
		t.Fatalf("final signed ClearMission failed: %v", err)
	}
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestMissionExecutionCommandsValidationDomainDenialAndPauseSupersessionWithMockSITL(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	tracker, err := mavlink.NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	proxy := &interceptingMissionUDPProxy{conn: sink}
	store := newFakeCommandStore()
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              tracker,
		Sender:               proxy,
		Store:                store,
		CommandAckTimeout:    1200 * time.Millisecond,
		MissionRetryInterval: 80 * time.Millisecond,
		MissionStepTimeout:   450 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var dropPauseContinueAck atomic.Bool
	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		buf := make([]byte, 1024)
		for {
			n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
			if rErr != nil {
				return
			}
			frame, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			if ack, isAck := frame.Message.(mavcodec.CommandAck); isAck &&
				ack.Command == mavcodec.MAVCmdDoPauseContinue && dropPauseContinueAck.Load() {
				continue
			}
			now := time.Now().UTC()
			out := tracker.IngestFrame(frame, addr, now)
			deliverTrackerOutcome(svc, out, now)
		}
	}()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   sink.LocalAddr().String(),
		Vehicles:     3,
		KinematicsHz: 20.0,
		HeartbeatHz:  10.0,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	defer func() {
		_ = swarm.Stop(context.Background())
		_ = sink.Close()
		<-rxDone
	}()

	for _, sysid := range []uint8{1, 2, 3} {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if tgt, ok := tracker.ActuationTarget(sysid); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.PeerAddr.IsValid() {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	}

	countCmdLongs := func() int {
		n := 0
		for _, rec := range proxy.sentSnapshot() {
			if _, ok := rec.frame.Message.(mavcodec.CommandLong); ok {
				n++
			}
		}
		return n
	}

	// 1. Exact RFC 8259 JSON token & programmatic parameter validation for 300, 193, and 224 (400 invalid_command_param, 0 UDP frames).
	beforeInvalid := countCmdLongs()
	invalidCmdJSONs := []string{
		`{"sysid":2,"action":"mission-start","param1":-1}`,
		`{"sysid":2,"action":"mission-start","param1":128}`,
		`{"sysid":2,"action":"mission-start","param1":0.5}`,
		`{"sysid":2,"action":"mission-start","param2":1.25}`,
		`{"sysid":2,"action":"mission-start","param1":5,"param2":3}`,
		`{"sysid":2,"action":"mission-start","param3":1}`,
		`{"sysid":2,"action":"mission-pause","param1":1}`,
		`{"sysid":2,"action":"mission-continue","param1":1}`,
		`{"sysid":2,"action":"mission-continue","param1":0.5}`,
		`{"sysid":2,"action":"mission-set-current"}`,
		`{"sysid":2,"action":"mission-set-current","param1":-2}`,
		`{"sysid":2,"action":"mission-set-current","param1":128}`,
		`{"sysid":2,"action":"mission-set-current","param1":0.5}`,
		`{"sysid":2,"action":"mission-set-current","param1":0,"param2":2}`,
		`{"sysid":2,"action":"mission-set-current","param1":0,"param2":0.5}`,
		`{"sysid":2,"action":"mission-set-current","param1":0,"param3":1}`,
	}
	for _, body := range invalidCmdJSONs {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, CommandFrontDoorPath, bytes.NewBufferString(body))
		svc.ServeCommand(rec, req, ctx)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_command_param") {
			t.Fatalf("invalid command JSON %s = (%d, %s), want 400 invalid_command_param", body, rec.Code, rec.Body.String())
		}
	}
	if got := countCmdLongs() - beforeInvalid; got != 0 {
		t.Fatalf("invalid 300/193/224 requests transmitted %d #76 frames, want 0", got)
	}

	// 2. Upload a valid 2-waypoint plan to armed healthy sitl-local Quadcopter #1, then issue mission-start (300):
	//    Quadcopter #1 holds a valid loaded plan (len(store) == 2 > 0), so wire MAV_RESULT_DENIED proves 3D domain denial
	//    and settles to PhaseRejected with zero #76 retries!
	twoItemPlan := []MissionWaypoint{
		{LatE7: 377750000, LonE7: -1224190000, AltM: 10},
		{LatE7: 377751000, LonE7: -1224191000, AltM: 10},
	}
	if upQ, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 1, Items: twoItemPlan}); err != nil || upQ.Count != 2 {
		t.Fatalf("Quadcopter #1 UploadMission = (%+v, %v)", upQ, err)
	}
	beforeQuadStart := countCmdLongs()
	quadStartRes, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 1, Action: ActionMissionStart})
	if err != nil {
		t.Fatalf("Quadcopter #1 SubmitCommand mission-start: %v", err)
	}
	awaitPhase := func(cmdID, wantPhase string, wantAck int) CommandEntity {
		t.Helper()
		dl := time.Now().Add(2500 * time.Millisecond)
		for time.Now().Before(dl) {
			svc.Advance(ctx, time.Now().UTC())
			if ent, ok := store.get(cmdID); ok && ent.PhaseState == wantPhase {
				if wantAck >= 0 && ent.AckResult != wantAck {
					t.Fatalf("command %s AckResult = %d, want %d", cmdID, ent.AckResult, wantAck)
				}
				return ent
			}
			time.Sleep(15 * time.Millisecond)
		}
		ent, _ := store.get(cmdID)
		t.Fatalf("command %s did not reach phase %s: got %+v", cmdID, wantPhase, ent)
		return CommandEntity{}
	}
	awaitPhase(quadStartRes.CommandID, PhaseRejected, int(mavcodec.MAVResultDenied))
	if sent := countCmdLongs() - beforeQuadStart; sent != 1 {
		t.Fatalf("Quadcopter mission-start sent %d #76 frames, want 1 (zero retries)", sent)
	}

	// 3. Upload a valid 2-waypoint plan to armed Rover #2:
	//    - Out-of-range mission-set-current (seq=5 on 2-item store) -> wire MAV_RESULT_FAILED (PhaseRejected, AckResult=4).
	//    - Accepted mission-start (300) -> PhaseConfirmed.
	//    - Drop #77 (193) ACK of mission-continue (leaving mission-continue pending on shared cmdID=193), then issue
	//      mission-pause (193, Param1=0): mission-pause transmits immediately without 409 command_in_flight, moves
	//      pending mission-continue to commit_unknown with pool ambiguity accounting so an ambiguous #77(193) cannot
	//      falsely confirm either command, and stops Rover #2!
	if upR, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: twoItemPlan}); err != nil || upR.Count != 2 {
		t.Fatalf("Rover #2 UploadMission = (%+v, %v)", upR, err)
	}
	oobRes, err := svc.SubmitCommand(ctx, CommandRequest{
		SysID: 2, Action: ActionMissionSetCurrent, Param1: 5, Param2: 0, hasParam1: true,
	})
	if err != nil {
		t.Fatalf("Rover #2 out-of-range mission-set-current: %v", err)
	}
	awaitPhase(oobRes.CommandID, PhaseRejected, int(mavcodec.MAVResultFailed))

	startRover, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionStart})
	if err != nil {
		t.Fatalf("Rover #2 mission-start: %v", err)
	}
	awaitPhase(startRover.CommandID, PhaseConfirmed, int(mavcodec.MAVResultAccepted))

	pauseInitial, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionPause})
	if err != nil {
		t.Fatalf("Rover #2 initial mission-pause: %v", err)
	}
	awaitPhase(pauseInitial.CommandID, PhaseConfirmed, int(mavcodec.MAVResultAccepted))

	// Now drop #77 (193) ACKs and submit mission-continue -> stays pending on shared cmdID=193.
	dropPauseContinueAck.Store(true)
	contRes, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionContinue})
	if err != nil {
		t.Fatalf("Rover #2 mission-continue (with dropped ACK): %v", err)
	}
	// Immediately supersede with mission-pause while mission-continue is still pending!
	pauseSuperRes, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionPause})
	if err != nil {
		t.Fatalf("mission-pause failed to supersede pending mission-continue on shared cmdID=193: %v", err)
	}
	contEnt, ok := store.get(contRes.CommandID)
	if !ok || contEnt.PhaseState != PhaseCommitUnknown {
		t.Fatalf("superseded mission-continue phase = %+v, want commit_unknown", contEnt)
	}
	// Re-enable #77 (193) ACKs and inject a late #77 (193, ACCEPTED): pool ambiguity (2 open commands on cmdID=193)
	// MUST keep BOTH contRes and pauseSuperRes in commit_unknown rather than falsely confirming either!
	dropPauseContinueAck.Store(false)
	roverTgt, _ := tracker.ActuationTarget(2)
	svc.OnKeyCommandAckFrame(roverTgt.VehicleKey, roverTgt.PeerAddr, 2, 250, mavcodec.CommandAck{
		Command:      mavcodec.MAVCmdDoPauseContinue,
		Result:       mavcodec.MAVResultAccepted,
		TargetSystem: mavcodec.GCSSystemID,
	}, time.Now().UTC())
	awaitPhase(pauseSuperRes.CommandID, PhaseCommitUnknown, -1)
	if contAfter, _ := store.get(contRes.CommandID); contAfter.PhaseState != PhaseCommitUnknown {
		t.Fatalf("ambiguous #77(193) falsely settled mission-continue: %+v", contAfter)
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionRound1UnsignedWrapRetriesLagBoundariesAndTimeoutRetirement(t *testing.T) {
	// Part A: Live unsigned mocksitl.Swarm reproductions (Finding 1):
	//  1) Post-first-reply #43 retry held across ~224-lag wrap (both normal and reverse reply arrival order)
	//     followed by UploadMission(1 item) and either lost-#45 ClearMission or standalone DownloadMission -> 504.
	//  2) Equal-length #51/#73 Plan A (377740000) vs Plan B (377750000) item-read sibling (both normal and reverse
	//     reply arrival order) across ~224-lag wrap -> 504 (never returning stale Plan A).
	runSwarmCountRepro := func(t *testing.T, reverseArrival, checkClear bool) {
		t.Helper()
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		tracker, err := mavlink.NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		proxy := &interceptingMissionUDPProxy{conn: sink}
		svc, err := NewService(Options{
			Org:                  "boxbotix",
			Platform:             "bbops",
			Targets:              tracker,
			Sender:               proxy,
			Store:                newFakeCommandStore(),
			MissionRetryInterval: 70 * time.Millisecond,
			MissionStepTimeout:   450 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}

		var inMu sync.Mutex
		var inFilter func(frame mavcodec.Frame, addr netip.AddrPort) (before []mavcodec.Frame, drop bool)
		setInFilter := func(fn func(frame mavcodec.Frame, addr netip.AddrPort) ([]mavcodec.Frame, bool)) {
			inMu.Lock()
			inFilter = fn
			inMu.Unlock()
		}
		ingest := func(f mavcodec.Frame, addr netip.AddrPort) {
			now := time.Now().UTC()
			out := tracker.IngestFrame(f, addr, now)
			deliverTrackerOutcome(svc, out, now)
		}

		rxDone := make(chan struct{})
		go func() {
			defer close(rxDone)
			buf := make([]byte, 1024)
			for {
				n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
				if rErr != nil {
					return
				}
				frame, dErr := mavcodec.DecodeFrame(buf[:n])
				if dErr != nil {
					continue
				}
				inMu.Lock()
				flt := inFilter
				inMu.Unlock()
				var before []mavcodec.Frame
				var drop bool
				if flt != nil {
					before, drop = flt(frame, addr)
				}
				for _, bf := range before {
					ingest(bf, addr)
				}
				if !drop {
					ingest(frame, addr)
				}
			}
		}()

		swarm, err := mocksitl.Start(ctx, mocksitl.Config{
			TargetAddr:   sink.LocalAddr().String(),
			Vehicles:     3,
			KinematicsHz: 50.0,
			HeartbeatHz:  10.0,
		})
		if err != nil {
			t.Fatalf("mocksitl.Start: %v", err)
		}
		defer func() {
			_ = swarm.Stop(context.Background())
			_ = sink.Close()
			<-rxDone
		}()

		admitted := false
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.PeerAddr.IsValid() {
				admitted = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !admitted {
			t.Fatal("Rover #2 did not admit")
		}

		// Hold first empty #44, drop intervening telemetry until retry #43 produces second empty #44,
		// then deliver one and retain the other!
		var heldMu sync.Mutex
		var seenCounts []mavcodec.Frame
		var holdActive atomic.Bool
		holdActive.Store(true)
		setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) ([]mavcodec.Frame, bool) {
			if frame.SystemID != 2 || !holdActive.Load() {
				return nil, false
			}
			if mc, isCount := frame.Message.(mavcodec.MissionCount); isCount && mc.Count == 0 {
				heldMu.Lock()
				seenCounts = append(seenCounts, frame)
				n := len(seenCounts)
				var first mavcodec.Frame
				if n >= 2 {
					first = seenCounts[0]
					holdActive.Store(false)
				}
				heldMu.Unlock()
				if n == 1 {
					return nil, true
				}
				if n == 2 {
					if reverseArrival {
						// Deliver second empty #44 (frame) and keep first empty #44 held!
						return nil, false
					}
					// Deliver first empty #44 and keep second empty #44 (frame) held!
					return []mavcodec.Frame{first}, true
				}
			}
			// Drop intervening Rover #2 telemetry between the two empty #44s so delta stays <= 64.
			heldMu.Lock()
			holding := len(seenCounts) == 1
			heldMu.Unlock()
			if holding {
				return nil, true
			}
			return nil, false
		})

		dl0, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
		setInFilter(nil)
		if err != nil || dl0.Count != 0 {
			t.Fatalf("empty DownloadMission with 2 #43 sends = (%+v, %v)", dl0, err)
		}
		heldMu.Lock()
		if len(seenCounts) < 2 {
			heldMu.Unlock()
			t.Fatalf("captured %d empty #44 replies, want >= 2", len(seenCounts))
		}
		retainedEmpty := seenCounts[1]
		if reverseArrival {
			retainedEmpty = seenCounts[0]
		}
		heldMu.Unlock()

		// Upload and verify 1-waypoint mission (Count == 1 on live peer!).
		oneItem := []MissionWaypoint{{LatE7: 377750000, LonE7: -1224190000, AltM: 2}}
		if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: oneItem}); err != nil {
			t.Fatalf("UploadMission(1 item): %v", err)
		}

		// Advance Rover #2 to ~220 packets after upload (~224 lag behind retainedEmpty, inside 192..255 wrap window!).
		postUp, _ := tracker.ActuationTarget(2)
		lagDL := time.Now().Add(4 * time.Second)
		for time.Now().Before(lagDL) {
			if cur, ok := tracker.ActuationTarget(2); ok && cur.PacketOrder >= postUp.PacketOrder+218 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if cur, _ := tracker.ActuationTarget(2); cur.PacketOrder < postUp.PacketOrder+215 || cur.PacketOrder > postUp.PacketOrder+245 {
			t.Fatalf("unexpected lag window before test: postUp=%d cur=%d", postUp.PacketOrder, cur.PacketOrder)
		}

		var injectedHeld atomic.Int32
		setInFilter(func(frame mavcodec.Frame, _ netip.AddrPort) ([]mavcodec.Frame, bool) {
			if frame.SystemID == 2 {
				if _, isCount := frame.Message.(mavcodec.MissionCount); isCount && injectedHeld.CompareAndSwap(0, 1) {
					return []mavcodec.Frame{retainedEmpty}, false
				}
			}
			return nil, false
		})

		if checkClear {
			proxy.setOutFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
				if _, isClear := frame.Message.(mavcodec.MissionClearAll); isClear {
					return true, nil // Drop all #45 so live peer retains Count == 1!
				}
				return false, nil
			})
			_, clearErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
			proxy.setOutFilter(nil)
			setInFilter(nil)
			if injectedHeld.Load() != 1 {
				t.Fatalf("injectedHeld = %d, want 1", injectedHeld.Load())
			}
			var ce *ControlError
			if !errors.As(clearErr, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" {
				t.Fatalf("ClearMission(reverse=%v) with ~224-lagged empty #44 err = %v, want 504 mission_commit_unknown", reverseArrival, clearErr)
			}
			// Wait for periodic #42 MISSION_CURRENT to confirm live peer still holds MissionTotal == 1!
			snapDL := time.Now().Add(2 * time.Second)
			confirmedTotal1 := false
			for time.Now().Before(snapDL) {
				if snap, ok := tracker.Snapshot(2); ok && snap.HasMission && snap.MissionTotal == 1 {
					confirmedTotal1 = true
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !confirmedTotal1 {
				snap, _ := tracker.Snapshot(2)
				t.Fatalf("live peer Snapshot(2) MissionTotal = %+v, want 1 still committed", snap)
			}
		} else {
			gotDL, dlErr := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
			setInFilter(nil)
			if injectedHeld.Load() != 1 {
				t.Fatalf("injectedHeld = %d, want 1", injectedHeld.Load())
			}
			var ce *ControlError
			if !errors.As(dlErr, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" {
				t.Fatalf("DownloadMission(reverse=%v) with ~224-lagged empty #44 = (%+v, %v), want 504 mission_commit_unknown", reverseArrival, gotDL, dlErr)
			}
		}
	}

	t.Run("swarm_count_normal_clear", func(t *testing.T) { runSwarmCountRepro(t, false, true) })
	t.Run("swarm_count_reverse_clear", func(t *testing.T) { runSwarmCountRepro(t, true, true) })
	t.Run("swarm_count_normal_download", func(t *testing.T) { runSwarmCountRepro(t, false, false) })
	t.Run("swarm_count_reverse_download", func(t *testing.T) { runSwarmCountRepro(t, true, false) })

	// Equal-length #51/#73 Plan A (377740000) vs Plan B (377750000) item-read sibling across both arrival orders!
	for _, reverseItemArrival := range []bool{false, true} {
		name := "swarm_item_normal_order"
		if reverseItemArrival {
			name = "swarm_item_reverse_order"
		}
		t.Run(name, func(t *testing.T) {
			sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
			if err != nil {
				t.Fatalf("ListenUDP: %v", err)
			}
			defer func() { _ = sink.Close() }()

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()

			tracker, err := mavlink.NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker: %v", err)
			}
			proxy := &interceptingMissionUDPProxy{conn: sink}
			svc, err := NewService(Options{
				Org:                  "boxbotix",
				Platform:             "bbops",
				Targets:              tracker,
				Sender:               proxy,
				Store:                newFakeCommandStore(),
				MissionRetryInterval: 70 * time.Millisecond,
				MissionStepTimeout:   450 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}

			var inMu sync.Mutex
			var inFilter func(frame mavcodec.Frame) ([]mavcodec.Frame, bool)
			setInFilter := func(fn func(frame mavcodec.Frame) ([]mavcodec.Frame, bool)) {
				inMu.Lock()
				inFilter = fn
				inMu.Unlock()
			}
			ingest := func(f mavcodec.Frame, addr netip.AddrPort) {
				now := time.Now().UTC()
				out := tracker.IngestFrame(f, addr, now)
				deliverTrackerOutcome(svc, out, now)
			}

			rxDone := make(chan struct{})
			go func() {
				defer close(rxDone)
				buf := make([]byte, 1024)
				for {
					n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
					if rErr != nil {
						return
					}
					frame, dErr := mavcodec.DecodeFrame(buf[:n])
					if dErr != nil {
						continue
					}
					inMu.Lock()
					flt := inFilter
					inMu.Unlock()
					var before []mavcodec.Frame
					var drop bool
					if flt != nil {
						before, drop = flt(frame)
					}
					for _, bf := range before {
						ingest(bf, addr)
					}
					if !drop {
						ingest(frame, addr)
					}
				}
			}()

			swarm, err := mocksitl.Start(ctx, mocksitl.Config{
				TargetAddr:   sink.LocalAddr().String(),
				Vehicles:     3,
				KinematicsHz: 50.0,
				HeartbeatHz:  10.0,
			})
			if err != nil {
				t.Fatalf("mocksitl.Start: %v", err)
			}
			defer func() {
				_ = swarm.Stop(context.Background())
				_ = sink.Close()
				<-rxDone
			}()

			admitted := false
			dl := time.Now().Add(3 * time.Second)
			for time.Now().Before(dl) {
				if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.PeerAddr.IsValid() {
					admitted = true
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !admitted {
				t.Fatal("Rover #2 did not admit")
			}

			planA := []MissionWaypoint{{LatE7: 377740000, LonE7: -1224190000, AltM: 1}}
			planB := []MissionWaypoint{{LatE7: 377750000, LonE7: -1224190000, AltM: 2}}
			if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planA}); err != nil {
				t.Fatalf("UploadMission(planA): %v", err)
			}

			var heldMu sync.Mutex
			var seenItems []mavcodec.Frame
			var holdItemActive atomic.Bool
			holdItemActive.Store(true)
			setInFilter(func(frame mavcodec.Frame) ([]mavcodec.Frame, bool) {
				if frame.SystemID != 2 || !holdItemActive.Load() {
					return nil, false
				}
				if it, isItem := frame.Message.(mavcodec.MissionItemInt); isItem && it.Seq == 0 {
					heldMu.Lock()
					seenItems = append(seenItems, frame)
					n := len(seenItems)
					var first mavcodec.Frame
					if n >= 2 {
						first = seenItems[0]
						holdItemActive.Store(false)
					}
					heldMu.Unlock()
					if n == 1 {
						return nil, true
					}
					if n == 2 {
						if reverseItemArrival {
							return nil, false
						}
						return []mavcodec.Frame{first}, true
					}
				}
				heldMu.Lock()
				holding := len(seenItems) == 1
				heldMu.Unlock()
				if holding {
					return nil, true
				}
				return nil, false
			})
			dlA, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
			setInFilter(nil)
			if err != nil || dlA.Count != 1 || dlA.Items[0].LatE7 != 377740000 {
				t.Fatalf("DownloadMission(planA) = (%+v, %v)", dlA, err)
			}
			heldMu.Lock()
			if len(seenItems) < 2 {
				heldMu.Unlock()
				t.Fatalf("captured %d #73(0) replies, want >= 2", len(seenItems))
			}
			retainedItemA := seenItems[1]
			if reverseItemArrival {
				retainedItemA = seenItems[0]
			}
			heldMu.Unlock()

			if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planB}); err != nil {
				t.Fatalf("UploadMission(planB): %v", err)
			}

			postUpB, _ := tracker.ActuationTarget(2)
			lagDL := time.Now().Add(4 * time.Second)
			for time.Now().Before(lagDL) {
				if cur, ok := tracker.ActuationTarget(2); ok && cur.PacketOrder >= postUpB.PacketOrder+218 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}

			var injectedItemA atomic.Int32
			setInFilter(func(frame mavcodec.Frame) ([]mavcodec.Frame, bool) {
				if frame.SystemID == 2 {
					if it, isItem := frame.Message.(mavcodec.MissionItemInt); isItem && it.Seq == 0 && injectedItemA.CompareAndSwap(0, 1) {
						return []mavcodec.Frame{retainedItemA}, false
					}
				}
				return nil, false
			})
			gotB, errB := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
			setInFilter(nil)
			if injectedItemA.Load() != 1 {
				t.Fatalf("injectedItemA = %d, want 1", injectedItemA.Load())
			}
			var ce *ControlError
			if !errors.As(errB, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" {
				t.Fatalf("DownloadMission(planB, reverse=%v) with ~224-lagged #73(0) = (%+v, %v), want 504 mission_commit_unknown", reverseItemArrival, gotB, errB)
			}
		})
	}

	// Part B: Exact 191/192 and 255/256 lag boundaries driven through real mavlink.Tracker + Service:
	//  - lag 191 (delta=65 -> OrderUncertain), lag 192 (delta=64 -> HasUnseenPriorWrap), and lag 255 (delta=1 -> HasUnseenPriorWrap) -> 504;
	//  - lag 256 (outside <256 loopback delivery bound -> retired / preStep) -> 200 OK returning actual 1-waypoint store!
	for _, lag := range []int{191, 192, 255, 256} {
		t.Run("exact_lag_boundary_"+strings.TrimSpace(string(rune('0'+lag/100)))+string(rune('0'+(lag/10)%10))+string(rune('0'+lag%10)), func(t *testing.T) {
			tracker, err := mavlink.NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker: %v", err)
			}
			loopPeer := netip.MustParseAddrPort("127.0.0.1:19502")
			sender := &fakeFrameSender{}
			svc, err := NewService(Options{
				Org:                  "boxbotix",
				Platform:             "bbops",
				Targets:              tracker,
				Sender:               sender,
				Store:                newFakeCommandStore(),
				MissionRetryInterval: 40 * time.Millisecond,
				MissionStepTimeout:   250 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}
			curT := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
			ingest := func(seq uint8, msg mavcodec.Message) {
				curT = curT.Add(5 * time.Millisecond)
				out := tracker.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: msg,
				}, loopPeer, curT, curT)
				deliverTrackerOutcome(svc, out, curT)
			}
			hb, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
				Armed: true,
				Custom: mavcodec.CustomMode{
					Domain:           mavcodec.DomainRover,
					CompanionMode:    mavcodec.ModeHoldPosition,
					ControlAuthority: mavcodec.AuthorityCompanionAutonomous,
					LinkTier:         mavcodec.LinkTierSITLLocal,
					HealthFlags:      mavcodec.HealthFlags{CompanionTrunkHealthy: true},
				},
			})
			if err != nil {
				t.Fatalf("EncodeVehicleHeartbeat: %v", err)
			}
			// Positions 1..6: admit Rover #2.
			ingest(1, hb)
			for s := uint8(2); s <= 6; s++ {
				ingest(s, mavcodec.AttitudeQuaternion{Q1: 1})
			}

			// Step 1: DownloadMission sends #43 #1 at order=6, retries #43 #2 after 40ms;
			// reply seq=7 arrives after retry #2 was sent while seq=35 (emitted at pos=35) remains unseen!
			var listSends atomic.Int32
			sender.mu.Lock()
			sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
				if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
					if listSends.Add(1) == 2 {
						go func() {
							ingest(7, mavcodec.MissionCount{
								Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
							})
						}()
					}
				}
				return nil
			}
			sender.mu.Unlock()
			if dl0, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); err != nil || dl0.Count != 0 {
				t.Fatalf("step 1 empty DownloadMission = (%+v, %v)", dl0, err)
			}

			// Positions 8..34 arrive, position 35 (seq=35) is the held delayed empty #44(0) (unseen!),
			// and position 36 (seq=36) is UploadMission's #51(0) reply fencing maxEmitOrder = 35!
			for s := uint8(8); s <= 34; s++ {
				ingest(s, mavcodec.AttitudeQuaternion{Q1: 1})
			}
			committedItem := mavcodec.MissionItemInt{
				Seq:             0,
				Command:         mavcodec.MAVCmdNavWaypoint,
				Frame:           mavcodec.MAVFrameGlobalRelativeAltInt,
				X:               377750000,
				Y:               -1224190000,
				Z:               5,
				Param4:          float32(math.NaN()),
				Autocontinue:    1,
				TargetSystem:    mavcodec.GCSSystemID,
				TargetComponent: mavcodec.CompIDMissionPlanner,
			}
			sender.mu.Lock()
			sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
				switch frame.Message.(type) {
				case mavcodec.MissionCount:
					go ingest(36, mavcodec.MissionRequestInt{
						Seq: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					})
				case mavcodec.MissionItemInt:
					go ingest(37, mavcodec.MissionAck{
						Type: mavcodec.MAVMissionAccepted, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					})
				case mavcodec.MissionRequestList:
					go ingest(38, mavcodec.MissionCount{
						Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					})
				case mavcodec.MissionRequestInt:
					go ingest(39, committedItem)
				}
				return nil
			}
			sender.mu.Unlock()
			if _, err := svc.UploadMission(context.Background(), MissionUploadRequest{
				SysID: 2,
				Items: []MissionWaypoint{{LatE7: 377750000, LonE7: -1224190000, AltM: 5}},
			}); err != nil {
				t.Fatalf("UploadMission fencing at pos=36: %v", err)
			}
			// Advance stream head to targetPos = 35 + lag!
			targetPos := 35 + lag
			tgtCur, _ := tracker.ActuationTarget(2)
			for pos := int(tgtCur.PacketOrder) + 1; pos <= targetPos; pos++ {
				ingest(uint8(pos), mavcodec.AttitudeQuaternion{Q1: 1})
			}
			if tgtCheck, _ := tracker.ActuationTarget(2); int(tgtCheck.PacketOrder) != targetPos {
				t.Fatalf("PacketOrder = %d, want %d", tgtCheck.PacketOrder, targetPos)
			}

			// Now run standalone DownloadMission at stream head = 35 + lag:
			// inject held seq=35 (Count=0) BEFORE real Count=1 (at targetPos+1) and real Item 0 (at targetPos+2)!
			sender.mu.Lock()
			sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
				switch frame.Message.(type) {
				case mavcodec.MissionRequestList:
					go func() {
						ingest(35, mavcodec.MissionCount{
							Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
						})
						ingest(uint8(targetPos+1), mavcodec.MissionCount{
							Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
						})
					}()
				case mavcodec.MissionRequestInt:
					go ingest(uint8(targetPos+2), committedItem)
				}
				return nil
			}
			sender.mu.Unlock()

			gotDL, dlErr := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2})
			if lag < 256 {
				var ce *ControlError
				if !errors.As(dlErr, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" {
					t.Fatalf("lag=%d: DownloadMission = (%+v, %v), want 504 mission_commit_unknown", lag, gotDL, dlErr)
				}
			} else {
				if dlErr != nil || gotDL.Count != 1 || gotDL.Items[0].LatE7 != 377750000 {
					t.Fatalf("lag=256: DownloadMission = (%+v, %v), want 200 OK with committed 1-item store", gotDL, dlErr)
				}
			}
		})
	}

	// Part C: Timeout & pre-step retirement on fakeTargetSource:
	//  1) Timeout at PacketOrder=10, advance PacketOrder 10 -> 600 (>= 256 progress), verify THREE successive fresh counts
	//     plus ClearMission and UploadMission all succeed (200 OK).
	//  2) Timeout at PacketOrder=10, deliver pre-step reply at PacketOrder=15 (< 256 packets!), verify next DownloadMission
	//     at PacketOrder=20 immediately succeeds (200 OK).
	t.Run("timeout_at_10_retires_at_600_and_on_pre_step_reply", func(t *testing.T) {
		targets := newFakeTargetSource()
		sender := &fakeFrameSender{}
		svc, err := NewService(Options{
			Org:                  "boxbotix",
			Platform:             "bbops",
			Targets:              targets,
			Sender:               sender,
			Store:                newFakeCommandStore(),
			MissionRetryInterval: 35 * time.Millisecond,
			MissionStepTimeout:   90 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		loopPeer := netip.MustParseAddrPort("127.0.0.1:19512")
		vkey2, _ := uxsvocab.FormatVehicleKey(loopPeer, 2)
		baseTgt := mavlink.ActuationTarget{
			VehicleKey:  vkey2,
			SessionGen:  1,
			SysID:       2,
			EntityID:    "boxbotix.bbops.robotics.uxs.vehicle." + vkey2,
			Domain:      uxsvocab.DomainRover,
			Authority:   uxsvocab.AuthorityCompanionAutonomous,
			LinkTier:    uxsvocab.LinkTierSITLLocal,
			Armed:       true,
			HasAttitude: true,
			PeerAddr:    loopPeer,
			LinkEpoch:   1,
			PacketOrder: 10,
		}
		targets.set(baseTgt)

		// 1. Timeout at PacketOrder = 10 -> 504 mission_commit_unknown.
		if _, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); err == nil {
			t.Fatal("expected timeout at PacketOrder=10")
		}
		// Immediately at PacketOrder = 20 (< 256 and no pre-step reply), fresh #44(0) is still rejected with 504.
		tgt20 := baseTgt
		tgt20.PacketOrder = 20
		targets.set(tgt20)
		var curOrder atomic.Uint64
		curOrder.Store(20)
		sender.mu.Lock()
		sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
			switch frame.Message.(type) {
			case mavcodec.MissionRequestList:
				ord := curOrder.Add(1)
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey:       vkey2,
					SessionGen:       1,
					PeerAddr:         loopPeer,
					SysID:            2,
					LinkEpoch:        1,
					StreamHeadBefore: ord - 1,
					PacketOrder:      ord,
					Message: mavcodec.MissionCount{
						Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			case mavcodec.MissionClearAll:
				ord := curOrder.Add(1)
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey:       vkey2,
					SessionGen:       1,
					PeerAddr:         loopPeer,
					SysID:            2,
					LinkEpoch:        1,
					StreamHeadBefore: ord - 1,
					PacketOrder:      ord,
					Message: mavcodec.MissionAck{
						Type: mavcodec.MAVMissionAccepted, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			}
			return nil
		}
		sender.mu.Unlock()
		if _, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); err == nil {
			t.Fatal("expected unfenced open-ended send at PacketOrder=20 (< 256) to fail 504")
		}

		// Advance PacketOrder from 20 -> 600 (>= 256 packets past all timed-out sends):
		// THREE successive DownloadMissions AND ClearMission all succeed cleanly!
		tgt600 := baseTgt
		tgt600.PacketOrder = 600
		targets.set(tgt600)
		curOrder.Store(600)
		for round := 1; round <= 3; round++ {
			tCur := tgt600
			tCur.PacketOrder = curOrder.Load()
			targets.set(tCur)
			res, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2})
			if err != nil || res.Count != 0 {
				t.Fatalf("post-600 DownloadMission #%d = (%+v, %v), want 200 OK count=0", round, res, err)
			}
		}
		tClr := tgt600
		tClr.PacketOrder = curOrder.Load()
		targets.set(tClr)
		if _, err := svc.ClearMission(context.Background(), MissionClearRequest{SysID: 2}); err != nil {
			t.Fatalf("post-600 ClearMission failed: %v", err)
		}

		// 2. Timeout at PacketOrder = 700 (single send: retry interval > step timeout so exactly 1 #43 is sent),
		//    then deliver its delayed #44 pre-step at PacketOrder = 705 (< 256!):
		//    next DownloadMission at PacketOrder = 710 immediately succeeds!
		svc.missionRetryInterval = 200 * time.Millisecond
		svc.missionStepTimeout = 60 * time.Millisecond
		sender.mu.Lock()
		sender.onSend = nil
		sender.mu.Unlock()
		t700 := baseTgt
		t700.PacketOrder = 700
		targets.set(t700)
		if _, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); err == nil {
			t.Fatal("expected single-send timeout at PacketOrder=700")
		}
		// Pre-step delayed reply arrives while idle at PacketOrder = 705!
		svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
			VehicleKey:       vkey2,
			SessionGen:       1,
			PeerAddr:         loopPeer,
			SysID:            2,
			LinkEpoch:        1,
			StreamHeadBefore: 704,
			PacketOrder:      705,
			Message: mavcodec.MissionCount{
				Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
			},
		})
		t710 := baseTgt
		t710.PacketOrder = 710
		targets.set(t710)
		curOrder.Store(710)
		sender.mu.Lock()
		sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
			if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
				ord := curOrder.Add(1)
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey:       vkey2,
					SessionGen:       1,
					PeerAddr:         loopPeer,
					SysID:            2,
					LinkEpoch:        1,
					StreamHeadBefore: ord - 1,
					PacketOrder:      ord,
					Message: mavcodec.MissionCount{
						Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			}
			return nil
		}
		sender.mu.Unlock()
		if res, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); err != nil || res.Count != 0 {
			t.Fatalf("post-preStep-retirement DownloadMission at PacketOrder=710 = (%+v, %v), want 200 OK", res, err)
		}
	})
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionRound1SignedFencingClearAttackAndNegativeAckPreservation(t *testing.T) {
	// Part A: Live signed mocksitl.Swarm Clear A -> Clear B attack (Finding 2):
	//  - Clear A holds signed #47(ACCEPTED, T_v1) and timeout-verification signed #44(count=0, T_v2) while withholding
	//    telemetry, then times out with 504 (recording hasUnansweredSignedList = true).
	//  - An external signed link (linkID=8) commits a 1-item mission onto the live Swarm peer (count == 1).
	//  - Clear B drops all outbound traffic and releases T_v1 (plus T_v2) on Clear B's #45:
	//    Clear B's verification requestAttributableCount refuses before sending any #43 and fails closed with
	//    504 mission_commit_unknown while the live peer still holds count == 1!
	t.Run("signed_swarm_clear_a_to_clear_b_attack_fails_closed_504", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()

		sigKey, err := mavcodec.NewSigningKey(bytes.Repeat([]byte{0x5A}, mavcodec.SigningKeySize))
		if err != nil {
			t.Fatalf("NewSigningKey: %v", err)
		}

		var clockMu sync.Mutex
		var wallOffset time.Duration
		nowFn := func() time.Time {
			clockMu.Lock()
			off := wallOffset
			clockMu.Unlock()
			return time.Now().UTC().Add(off)
		}
		advanceWall := func(d time.Duration) {
			clockMu.Lock()
			wallOffset += d
			clockMu.Unlock()
		}

		signer := newTestPacketSigner(sigKey, 7, nowFn)
		tracker, err := mavlink.NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		tracker.SetSigningActive(true)
		proxy := &interceptingMissionUDPProxy{conn: sink, signer: signer}
		svc, err := NewService(Options{
			Org:                  "boxbotix",
			Platform:             "bbops",
			Targets:              tracker,
			Sender:               proxy,
			Store:                newFakeCommandStore(),
			Now:                  nowFn,
			MonoNow:              nowFn,
			MissionRetryInterval: 200 * time.Millisecond,
			MissionStepTimeout:   140 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}

		var inMu sync.Mutex
		var rawInHook func(pkt []byte, frame mavcodec.Frame) bool
		setRawInHook := func(fn func(pkt []byte, frame mavcodec.Frame) bool) {
			inMu.Lock()
			rawInHook = fn
			inMu.Unlock()
		}
		processRawDatagram := func(pkt []byte, addr netip.AddrPort) {
			frame, sig, decErr := mavcodec.DecodeVerifiedFrame(pkt, sigKey)
			if decErr != nil {
				return
			}
			normAddr := netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
			if !signer.checkInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp) {
				return
			}
			now := nowFn()
			out := tracker.IngestSignedFrameWithClock(frame, normAddr, now, now, true, sig.Timestamp)
			if out.Accepted {
				signer.commitInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp)
				deliverTrackerOutcome(svc, out, now)
			}
		}

		rxDone := make(chan struct{})
		go func() {
			defer close(rxDone)
			buf := make([]byte, 1024)
			for {
				n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
				if rErr != nil {
					return
				}
				pkt := append([]byte(nil), buf[:n]...)
				frame, _, decErr := mavcodec.DecodeVerifiedFrame(pkt, sigKey)
				if decErr != nil {
					continue
				}
				inMu.Lock()
				hook := rawInHook
				inMu.Unlock()
				if hook != nil && hook(pkt, frame) {
					continue
				}
				processRawDatagram(pkt, addr)
			}
		}()

		swarm, err := mocksitl.Start(ctx, mocksitl.Config{
			TargetAddr:   sink.LocalAddr().String(),
			SigningKey:   sigKey,
			KinematicsHz: 50.0,
			HeartbeatHz:  10.0,
			Now:          nowFn,
			Peers: []mocksitl.PeerSpec{
				{
					SysID:    2,
					Domain:   mavcodec.DomainRover,
					LinkTier: mavcodec.LinkTierDirectBench,
					Mode:     mavcodec.ModeHoldPosition,
					Ingress:  mocksitl.IngressNetworkSigned,
				},
			},
		})
		if err != nil {
			t.Fatalf("mocksitl.Start signed: %v", err)
		}
		defer func() {
			_ = swarm.Stop(context.Background())
			_ = sink.Close()
			<-rxDone
		}()

		var roverPeer netip.AddrPort
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.ClockSyncLocked && tgt.PeerAddr.IsValid() {
				roverPeer = tgt.PeerAddr
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !roverPeer.IsValid() {
			t.Fatal("signed Rover #2 did not admit")
		}
		advanceWall(5500 * time.Millisecond)

		// Step 1 (Clear A): withhold telemetry and hold Clear A's signed #47(ACCEPTED, T_v1) and verification #44(0, T_v2).
		var heldMu sync.Mutex
		var heldAckT1, heldCount0T2 []byte
		setRawInHook(func(pkt []byte, frame mavcodec.Frame) bool {
			if frame.SystemID != 2 {
				return false
			}
			heldMu.Lock()
			defer heldMu.Unlock()
			switch m := frame.Message.(type) {
			case mavcodec.MissionAck:
				if m.Type == mavcodec.MAVMissionAccepted && len(heldAckT1) == 0 {
					heldAckT1 = append([]byte(nil), pkt...)
				}
				return true
			case mavcodec.MissionCount:
				if m.Count == 0 && len(heldCount0T2) == 0 {
					heldCount0T2 = append([]byte(nil), pkt...)
				}
				return true
			default:
				return true // Withhold telemetry so LastInboundSigTimestamp stays T_v0 < T_v1 < T_v2!
			}
		})
		_, clearAErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
		if clearAErr == nil {
			t.Fatal("expected Clear A with held replies to time out")
		}
		heldMu.Lock()
		hasBothHeld := len(heldAckT1) > 0 && len(heldCount0T2) > 0
		heldMu.Unlock()
		if !hasBothHeld {
			t.Fatalf("Clear A failed to capture both held signed packets: ack=%d count0=%d", len(heldAckT1), len(heldCount0T2))
		}

		// Step 2: Commit a 1-item mission onto the live Swarm peer via an independent signed link (linkID=8, sysID=254)
		// while telemetry remains withheld from svc so LastInboundSigTimestamp stays T_v0 < T_v1 < T_v2!
		extSigner := newTestPacketSigner(sigKey, 8, nowFn)
		var extCommitted atomic.Bool
		setRawInHook(func(pkt []byte, frame mavcodec.Frame) bool {
			if frame.SystemID != 2 {
				return false
			}
			if ack, isAck := frame.Message.(mavcodec.MissionAck); isAck && ack.TargetSystem == 254 && ack.Type == mavcodec.MAVMissionAccepted {
				extCommitted.Store(true)
			}
			return true // Keep withholding all Rover #2 frames from svc until Clear B finishes!
		})
		sendExt := func(seq uint8, msg mavcodec.Message) {
			raw, _, eErr := extSigner.encodeOutbound(mavcodec.Frame{
				Sequence: seq, SystemID: 254, ComponentID: mavcodec.CompIDMissionPlanner, Message: msg,
			})
			if eErr != nil {
				t.Fatalf("extSigner.encodeOutbound: %v", eErr)
			}
			if _, wErr := sink.WriteToUDPAddrPort(raw, roverPeer); wErr != nil {
				t.Fatalf("sink.WriteToUDPAddrPort: %v", wErr)
			}
		}
		sendExt(1, mavcodec.MissionCount{
			Count: 1, TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1, MissionType: mavcodec.MAVMissionTypeMission,
		})
		time.Sleep(25 * time.Millisecond)
		sendExt(2, mavcodec.MissionItemInt{
			Seq: 0, Command: mavcodec.MAVCmdNavWaypoint, Frame: mavcodec.MAVFrameGlobalRelativeAltInt,
			X: 377751000, Y: -1224190000, Z: 3, Param4: float32(math.NaN()), Autocontinue: 1,
			TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1, MissionType: mavcodec.MAVMissionTypeMission,
		})
		extDL := time.Now().Add(2 * time.Second)
		for time.Now().Before(extDL) {
			if extCommitted.Load() {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !extCommitted.Load() {
			t.Fatal("external signed 1-item upload to live Swarm peer did not commit before Clear B")
		}

		// Step 3 (Clear B): drop ALL outbound frames from svc and release heldAckT1 + heldCount0T2 on #45;
		// because Clear A latched hasUnansweredSignedList, Clear B's verification count step MUST fail before sending #43!
		var releasedHeld, sentListB atomic.Int32
		proxy.setOutFilter(func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
			switch frame.Message.(type) {
			case mavcodec.MissionClearAll:
				if releasedHeld.CompareAndSwap(0, 1) {
					go func() {
						processRawDatagram(heldAckT1, peer)
						processRawDatagram(heldCount0T2, peer)
					}()
				}
			case mavcodec.MissionRequestList:
				sentListB.Add(1)
			}
			return true, nil // Drop ALL Clear B outbound frames!
		})
		_, clearBErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
		proxy.setOutFilter(nil)
		setRawInHook(nil)
		if releasedHeld.Load() != 1 || sentListB.Load() != 0 {
			t.Fatalf("Clear B counters = (released=%d sentListB=%d), want (1, 0)", releasedHeld.Load(), sentListB.Load())
		}
		var cbCE *ControlError
		if !errors.As(clearBErr, &cbCE) || cbCE.Status != http.StatusGatewayTimeout || cbCE.Code != "mission_commit_unknown" {
			t.Fatalf("Clear B with Clear A's held signed #47 + #44(0) err = %v, want 504 mission_commit_unknown", clearBErr)
		}
		_ = parseLockoutRemainingMs(t, cbCE.Message)
		// Once telemetry resumes, periodic #42 MISSION_CURRENT confirms the live Swarm peer still holds MissionTotal == 1!
		postClearBDL := time.Now().Add(2 * time.Second)
		stillTotal1 := false
		for time.Now().Before(postClearBDL) {
			if snap, ok := tracker.Snapshot(2); ok && snap.HasMission && snap.MissionTotal == 1 {
				stillTotal1 = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !stillTotal1 {
			snap, _ := tracker.Snapshot(2)
			t.Fatalf("live signed peer Snapshot(2) after failed Clear B = %+v, want MissionTotal == 1", snap)
		}
	})

	// Part B: Negative #47 and unclosed-upload repeatable #51(0) preserve signed read-back uncertainty:
	//  1) Negative #47 during requestAttributableCount / requestAttributableItem does NOT consume the sent #43 / #51(0);
	//  2) Negative #47 during ClearMission does NOT fence prior unanswered #43;
	//  3) Cancelled/unclosed signed UploadMission latches hasUnclosedSignedUpload so a subsequent UploadMission's
	//     repeatable #51(0) cannot clear prior unanswered #43.
	t.Run("negative_ack_and_unclosed_upload_preserve_signed_uncertainty", func(t *testing.T) {
		baseNow := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
		targets := newFakeTargetSource()
		var outTsSeq atomic.Uint64
		outTsSeq.Store(1000)
		sender := &fakeSignedFrameSender{
			nextTs: func() uint64 { return outTsSeq.Add(10) },
		}
		svc, err := NewService(Options{
			Org:                  "boxbotix",
			Platform:             "bbops",
			Targets:              targets,
			Sender:               sender,
			Store:                newFakeCommandStore(),
			Now:                  func() time.Time { return baseNow.Add(10 * time.Second) },
			MonoNow:              func() time.Time { return baseNow.Add(10 * time.Second) },
			MissionRetryInterval: 200 * time.Millisecond,
			MissionStepTimeout:   120 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		peer := netip.MustParseAddrPort("192.168.50.2:14550")
		vkey, _ := uxsvocab.FormatVehicleKey(peer, 2)
		var inSigSeq atomic.Uint64
		inSigSeq.Store(5000)
		setTarget := func() {
			targets.set(mavlink.ActuationTarget{
				VehicleKey:              vkey,
				SessionGen:              1,
				SysID:                   2,
				EntityID:                "boxbotix.bbops.robotics.uxs.vehicle." + vkey,
				Domain:                  uxsvocab.DomainRover,
				Authority:               uxsvocab.AuthorityCompanionAutonomous,
				LinkTier:                uxsvocab.LinkTierDirectBench,
				Armed:                   true,
				HasAttitude:             true,
				SigningActive:           true,
				ClockSyncLocked:         true,
				LinkConnectedAt:         baseNow,
				LastInboundSigTimestamp: inSigSeq.Load(),
				PeerAddr:                peer,
				LinkEpoch:               1,
				PacketOrder:             10,
			})
		}
		setTarget()
		deliverSigned := func(msg mavcodec.Message) {
			ts := inSigSeq.Add(10)
			setTarget()
			svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey:   vkey,
				SessionGen:   1,
				PeerAddr:     peer,
				SysID:        2,
				LinkEpoch:    1,
				PacketOrder:  11,
				Signed:       true,
				SigTimestamp: ts,
				Message:      msg,
			})
		}

		// 1. DownloadMission receives negative #47(MAV_MISSION_OPERATION_CANCELLED) while awaiting #44:
		//    returns 409 mission_cancelled AND records the sent #43 as unanswered!
		sender.setOnSend(func(frame mavcodec.Frame) {
			if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
				go deliverSigned(mavcodec.MissionAck{
					Type: mavcodec.MAVMissionOperationCancelled, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				})
			}
		})
		_, negListErr := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2})
		var nlCE *ControlError
		if !errors.As(negListErr, &nlCE) || nlCE.Status != http.StatusConflict || nlCE.Code != "mission_cancelled" {
			t.Fatalf("negative #47 during count read err = %v, want 409 mission_cancelled", negListErr)
		}

		// 2. ClearMission receiving negative #47(MAV_MISSION_DENIED) MUST NOT fence that unanswered #43!
		sender.setOnSend(func(frame mavcodec.Frame) {
			if _, isClear := frame.Message.(mavcodec.MissionClearAll); isClear {
				go deliverSigned(mavcodec.MissionAck{
					Type: mavcodec.MAVMissionDenied, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				})
			}
		})
		if _, err := svc.ClearMission(context.Background(), MissionClearRequest{SysID: 2}); err == nil {
			t.Fatal("expected ClearMission negative #47 to return 409")
		}

		// Next DownloadMission receiving signed #44(0) MUST still fail closed with 504 mission_commit_unknown!
		sender.setOnSend(func(frame mavcodec.Frame) {
			if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
				go deliverSigned(mavcodec.MissionCount{
					Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				})
			}
		})
		_, afterNegClearErr := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2})
		var ancCE *ControlError
		if !errors.As(afterNegClearErr, &ancCE) || ancCE.Status != http.StatusGatewayTimeout || ancCE.Code != "mission_commit_unknown" {
			t.Fatalf("DownloadMission after negative #47s err = %v, want 504 mission_commit_unknown", afterNegClearErr)
		}

		// 3. Unclosed signed UploadMission (cancelled after sending #44) latches hasUnclosedSignedUpload = true,
		//    so a subsequent UploadMission's repeatable #51(0) does NOT clear hasUnansweredSignedList!
		upCtx, upCancel := context.WithCancel(context.Background())
		sender.setOnSend(func(frame mavcodec.Frame) {
			if _, isCount := frame.Message.(mavcodec.MissionCount); isCount {
				upCancel()
			}
		})
		_, _ = svc.UploadMission(upCtx, MissionUploadRequest{
			SysID: 2,
			Items: []MissionWaypoint{{LatE7: 377750000, LonE7: -1224190000, AltM: 1}},
		})

		sender.setOnSend(func(frame mavcodec.Frame) {
			switch frame.Message.(type) {
			case mavcodec.MissionCount:
				go deliverSigned(mavcodec.MissionRequestInt{
					Seq: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				})
			case mavcodec.MissionItemInt:
				go deliverSigned(mavcodec.MissionAck{
					Type: mavcodec.MAVMissionAccepted, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				})
			case mavcodec.MissionRequestList:
				go deliverSigned(mavcodec.MissionCount{
					Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				})
			case mavcodec.MissionRequestInt:
				go deliverSigned(mavcodec.MissionItemInt{
					Seq:             0,
					Command:         mavcodec.MAVCmdNavWaypoint,
					Frame:           mavcodec.MAVFrameGlobalRelativeAltInt,
					X:               377750000,
					Y:               -1224190000,
					Z:               1,
					Param4:          float32(math.NaN()),
					Autocontinue:    1,
					TargetSystem:    mavcodec.GCSSystemID,
					TargetComponent: mavcodec.CompIDMissionPlanner,
				})
			}
		})
		_, unclosedUpErr := svc.UploadMission(context.Background(), MissionUploadRequest{
			SysID: 2,
			Items: []MissionWaypoint{{LatE7: 377750000, LonE7: -1224190000, AltM: 1}},
		})
		var uuCE *ControlError
		if !errors.As(unclosedUpErr, &uuCE) ||
			uuCE.Status != http.StatusGatewayTimeout ||
			uuCE.Code != "mission_commit_unknown" ||
			!strings.Contains(uuCE.Message, "prior unanswered signed #43") {
			t.Fatalf("UploadMission after unclosed prior signed upload err = %v, want 504 mission_commit_unknown naming prior unanswered signed #43", unclosedUpErr)
		}

		// Once the vehicle signing clock advances > 6.5 s (650,000 ticks) past the unclosed upload and unanswered #43,
		// both latches expire cleanly and UploadMission + DownloadMission recover!
		inSigSeq.Add(700_000)
		setTarget()
		if upRec, recErr := svc.UploadMission(context.Background(), MissionUploadRequest{
			SysID: 2,
			Items: []MissionWaypoint{{LatE7: 377750000, LonE7: -1224190000, AltM: 1}},
		}); recErr != nil || upRec.Count != 1 {
			t.Fatalf("UploadMission after >6.5s peer clock bound = (%+v, %v), want 200 OK count=1", upRec, recErr)
		}
	})
}

type fakeSignedFrameSender struct {
	fakeFrameSender
	nextTs func() uint64
	muHook sync.Mutex
	hook   func(mavcodec.Frame)
}

func (f *fakeSignedFrameSender) setOnSend(fn func(mavcodec.Frame)) {
	f.muHook.Lock()
	f.hook = fn
	f.muHook.Unlock()
}

func (f *fakeSignedFrameSender) SendFrameWithTimestamp(frame mavcodec.Frame, peer netip.AddrPort) (uint64, bool, error) {
	if err := f.SendFrame(frame, peer); err != nil {
		return 0, false, err
	}
	f.muHook.Lock()
	fn := f.hook
	f.muHook.Unlock()
	if fn != nil {
		fn(frame)
	}
	return f.nextTs(), true, nil
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionRound1DownloadedWireItemValidationAndResponseEncodeFailClosed(t *testing.T) {
	// 1. Direct writeControlJSON fail-closed check when json.Marshal fails (e.g., NaN float64):
	//    returns HTTP 500 structured JSON response_encode_error instead of 200 OK with empty body!
	nanVal := math.NaN()
	recEncode := httptest.NewRecorder()
	writeControlJSON(recEncode, http.StatusOK, Envelope[float64]{
		OK:     true,
		Result: &nanVal,
	})
	if recEncode.Code != http.StatusInternalServerError {
		t.Fatalf("writeControlJSON(NaN) status = %d body=%q, want 500", recEncode.Code, recEncode.Body.String())
	}
	var encEnv Envelope[struct{}]
	if err := json.Unmarshal(recEncode.Body.Bytes(), &encEnv); err != nil || encEnv.OK || encEnv.Error == nil || encEnv.Error.Code != "response_encode_error" {
		t.Fatalf("writeControlJSON(NaN) body = %q (err=%v), want response_encode_error envelope", recEncode.Body.String(), err)
	}

	// 2. Peer returning malformed/non-0xB1 #73 MISSION_ITEM_INT frames during ServeMissionDownload (502 structured error,
	//    0 #47 ACCEPTED frames) and ServeMissionUpload verification (504 mission_commit_unknown, 0 #47 ACCEPTED frames),
	//    while valid NaN Param4 (yaw_deg: null) and Current=1 (active waypoint) succeed cleanly!
	targets := newFakeTargetSource()
	sender := &fakeFrameSender{}
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              targets,
		Sender:               sender,
		Store:                newFakeCommandStore(),
		MissionRetryInterval: 50 * time.Millisecond,
		MissionStepTimeout:   200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	loopPeer := netip.MustParseAddrPort("127.0.0.1:19522")
	vkey2, _ := uxsvocab.FormatVehicleKey(loopPeer, 2)
	var pktOrd atomic.Uint64
	pktOrd.Store(10)
	refreshTarget := func() {
		targets.set(mavlink.ActuationTarget{
			VehicleKey:  vkey2,
			SessionGen:  1,
			SysID:       2,
			EntityID:    "boxbotix.bbops.robotics.uxs.vehicle." + vkey2,
			Domain:      uxsvocab.DomainRover,
			Authority:   uxsvocab.AuthorityCompanionAutonomous,
			LinkTier:    uxsvocab.LinkTierSITLLocal,
			Armed:       true,
			HasAttitude: true,
			PeerAddr:    loopPeer,
			LinkEpoch:   1,
			PacketOrder: pktOrd.Load(),
		})
	}
	refreshTarget()

	validWireItem := mavcodec.MissionItemInt{
		Param1:          0,
		Param2:          2.0,
		Param3:          0,
		Param4:          float32(math.NaN()),
		X:               377749000,
		Y:               -1224194000,
		Z:               10.5,
		Seq:             0,
		Command:         mavcodec.MAVCmdNavWaypoint,
		TargetSystem:    mavcodec.GCSSystemID,
		TargetComponent: mavcodec.CompIDMissionPlanner,
		Frame:           mavcodec.MAVFrameGlobalRelativeAltInt,
		Current:         0,
		Autocontinue:    1,
		MissionType:     mavcodec.MAVMissionTypeMission,
	}

	mutateCases := []struct {
		name     string
		mutate   func(it *mavcodec.MissionItemInt)
		wantCode string
	}{
		{"nan_alt_z", func(it *mavcodec.MissionItemInt) { it.Z = float32(math.NaN()) }, "mission_invalid_param7"},
		{"inf_alt_z", func(it *mavcodec.MissionItemInt) { it.Z = float32(math.Inf(1)) }, "mission_invalid_param7"},
		{"unsupported_cmd_123", func(it *mavcodec.MissionItemInt) { it.Command = 123 }, "mission_unsupported"},
		{"unsupported_frame_1", func(it *mavcodec.MissionItemInt) { it.Frame = 1 }, "mission_unsupported_frame"},
		{"lat_out_of_range", func(it *mavcodec.MissionItemInt) { it.X = 999_999_999 }, "mission_invalid_param5_x"},
		{"lon_out_of_range", func(it *mavcodec.MissionItemInt) { it.Y = -1_900_000_000 }, "mission_invalid_param6_y"},
		{"nonzero_param1", func(it *mavcodec.MissionItemInt) { it.Param1 = 1.0 }, "mission_invalid_param1"},
		{"nan_param1", func(it *mavcodec.MissionItemInt) { it.Param1 = float32(math.NaN()) }, "mission_invalid_param1"},
		{"small_radius_param2", func(it *mavcodec.MissionItemInt) { it.Param2 = 0.4 }, "mission_invalid_param2"},
		{"large_radius_param2", func(it *mavcodec.MissionItemInt) { it.Param2 = 55.0 }, "mission_invalid_param2"},
		{"nan_radius_param2", func(it *mavcodec.MissionItemInt) { it.Param2 = float32(math.NaN()) }, "mission_invalid_param2"},
		{"nonzero_param3", func(it *mavcodec.MissionItemInt) { it.Param3 = 0.5 }, "mission_invalid_param3"},
		{"inf_yaw_param4", func(it *mavcodec.MissionItemInt) { it.Param4 = float32(math.Inf(-1)) }, "mission_invalid_param4"},
		{"autocontinue_zero", func(it *mavcodec.MissionItemInt) { it.Autocontinue = 0 }, "mission_invalid"},
		{"current_two", func(it *mavcodec.MissionItemInt) { it.Current = 2 }, "mission_invalid"},
	}

	for _, tc := range mutateCases {
		badItem := validWireItem
		tc.mutate(&badItem)

		// a) Standalone ServeMissionDownload -> HTTP 502 structured JSON error, 0 #47(ACCEPTED) sent!
		refreshTarget()
		beforeAcks := sender.countByMsgID(mavcodec.MsgIDMissionAck)
		sender.mu.Lock()
		sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
			switch frame.Message.(type) {
			case mavcodec.MissionRequestList:
				ord := pktOrd.Add(1)
				refreshTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
					LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
					Message: mavcodec.MissionCount{
						Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			case mavcodec.MissionRequestInt:
				ord := pktOrd.Add(1)
				refreshTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
					LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
					Message: badItem,
				})
			}
			return nil
		}
		sender.mu.Unlock()

		recDL := httptest.NewRecorder()
		reqDL := httptest.NewRequest(http.MethodPost, MissionDownloadFrontDoorPath, strings.NewReader(`{"sysid":2}`))
		svc.ServeMissionDownload(recDL, reqDL, context.Background())
		if recDL.Code != http.StatusBadGateway {
			t.Fatalf("%s download: status = %d body=%q, want 502", tc.name, recDL.Code, recDL.Body.String())
		}
		var dlEnv Envelope[MissionDownloadResult]
		if err := json.Unmarshal(recDL.Body.Bytes(), &dlEnv); err != nil || dlEnv.OK || dlEnv.Error == nil || dlEnv.Error.Code != tc.wantCode {
			t.Fatalf("%s download envelope = (%+v, err=%v), want code=%q", tc.name, dlEnv, err, tc.wantCode)
		}
		if gotAcks := sender.countByMsgID(mavcodec.MsgIDMissionAck) - beforeAcks; gotAcks != 0 {
			t.Fatalf("%s download sent %d #47 MISSION_ACK frames on invalid #73, want 0", tc.name, gotAcks)
		}

		// b) ServeMissionUpload read-back verification -> HTTP 504 mission_commit_unknown, 0 #47(ACCEPTED) sent!
		refreshTarget()
		beforeUpAcks := sender.countByMsgID(mavcodec.MsgIDMissionAck)
		sender.mu.Lock()
		sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
			switch frame.Message.(type) {
			case mavcodec.MissionCount:
				ord := pktOrd.Add(1)
				refreshTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
					LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
					Message: mavcodec.MissionRequestInt{
						Seq: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			case mavcodec.MissionItemInt:
				ord := pktOrd.Add(1)
				refreshTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
					LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
					Message: mavcodec.MissionAck{
						Type: mavcodec.MAVMissionAccepted, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			case mavcodec.MissionRequestList:
				ord := pktOrd.Add(1)
				refreshTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
					LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
					Message: mavcodec.MissionCount{
						Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			case mavcodec.MissionRequestInt:
				ord := pktOrd.Add(1)
				refreshTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
					LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
					Message: badItem,
				})
			}
			return nil
		}
		sender.mu.Unlock()

		recUp := httptest.NewRecorder()
		reqUp := httptest.NewRequest(http.MethodPost, MissionUploadFrontDoorPath,
			strings.NewReader(`{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":10.5,"accept_radius_m":2.0}]}`))
		svc.ServeMissionUpload(recUp, reqUp, context.Background())
		if recUp.Code != http.StatusGatewayTimeout || !strings.Contains(recUp.Body.String(), "mission_commit_unknown") {
			t.Fatalf("%s upload verification: status = %d body=%q, want 504 mission_commit_unknown", tc.name, recUp.Code, recUp.Body.String())
		}
		if gotAcks := sender.countByMsgID(mavcodec.MsgIDMissionAck) - beforeUpAcks; gotAcks != 0 {
			t.Fatalf("%s upload verification sent %d #47 MISSION_ACK frames on invalid #73, want 0", tc.name, gotAcks)
		}
	}

	// Valid item with Current=1 and Param4=NaN (yaw_deg: null) succeeds on standalone download and sends 1 #47(ACCEPTED)!
	goodCurrentItem := validWireItem
	goodCurrentItem.Current = 1
	refreshTarget()
	beforeGoodAcks := sender.countByMsgID(mavcodec.MsgIDMissionAck)
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		switch frame.Message.(type) {
		case mavcodec.MissionRequestList:
			ord := pktOrd.Add(1)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
				Message: mavcodec.MissionCount{
					Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		case mavcodec.MissionRequestInt:
			ord := pktOrd.Add(1)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
				Message: goodCurrentItem,
			})
		}
		return nil
	}
	sender.mu.Unlock()
	recGood := httptest.NewRecorder()
	svc.ServeMissionDownload(recGood, httptest.NewRequest(http.MethodPost, MissionDownloadFrontDoorPath, strings.NewReader(`{"sysid":2}`)), context.Background())
	if recGood.Code != http.StatusOK || sender.countByMsgID(mavcodec.MsgIDMissionAck)-beforeGoodAcks != 1 {
		t.Fatalf("valid Current=1 NaN-yaw download = (%d, %s), want 200 OK with 1 #47(ACCEPTED)", recGood.Code, recGood.Body.String())
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionRound1ContextCancellationPreSendAndEgressGate(t *testing.T) {
	targets := newFakeTargetSource()
	sender := &fakeFrameSender{}
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              targets,
		Sender:               sender,
		Store:                newFakeCommandStore(),
		GCSHeartbeatInterval: time.Second,
		MissionRetryInterval: 45 * time.Millisecond,
		MissionStepTimeout:   400 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	loopPeer := netip.MustParseAddrPort("127.0.0.1:19532")
	vkey2, _ := uxsvocab.FormatVehicleKey(loopPeer, 2)
	var pktOrd atomic.Uint64
	pktOrd.Store(10)
	refreshTarget := func() {
		targets.set(mavlink.ActuationTarget{
			VehicleKey:  vkey2,
			SessionGen:  1,
			SysID:       2,
			EntityID:    "boxbotix.bbops.robotics.uxs.vehicle." + vkey2,
			Domain:      uxsvocab.DomainRover,
			Authority:   uxsvocab.AuthorityCompanionAutonomous,
			LinkTier:    uxsvocab.LinkTierSITLLocal,
			Armed:       true,
			HasAttitude: true,
			PeerAddr:    loopPeer,
			LinkEpoch:   1,
			PacketOrder: pktOrd.Load(),
		})
	}
	refreshTarget()

	// 1. Pre-cancelled ctx across UploadMission, DownloadMission, ClearMission, and ServeMission* HTTP handlers:
	//    returns 504 mission_commit_unknown with ZERO UDP frames (zero #0, zero #44/#43/#45) and zero unanswered pollution.
	preCanceled, preCancel := context.WithCancel(context.Background())
	preCancel()

	boundCtx, boundCleanup := bindShutdownContext(context.Background(), preCanceled)
	boundErr := boundCtx.Err()
	boundCleanup()
	if !errors.Is(boundErr, context.Canceled) {
		t.Fatalf("bindShutdownContext(preCanceled).Err() = %v, want synchronous context.Canceled", boundErr)
	}

	for _, call := range []struct {
		name string
		fn   func() error
	}{
		{
			name: "UploadMission",
			fn: func() error {
				_, err := svc.UploadMission(preCanceled, MissionUploadRequest{
					SysID: 2,
					Items: []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 1}},
				})
				return err
			},
		},
		{
			name: "DownloadMission",
			fn: func() error {
				_, err := svc.DownloadMission(preCanceled, MissionDownloadRequest{SysID: 2})
				return err
			},
		},
		{
			name: "ClearMission",
			fn: func() error {
				_, err := svc.ClearMission(preCanceled, MissionClearRequest{SysID: 2})
				return err
			},
		},
	} {
		err := call.fn()
		var ce *ControlError
		if !errors.As(err, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" {
			t.Fatalf("pre-cancelled %s err = %v, want 504 mission_commit_unknown", call.name, err)
		}
	}
	// Also test ServeMissionUpload, ServeMissionDownload, and ServeMissionClear with a pre-cancelled shutdownCtx!
	for _, htc := range []struct {
		name string
		path string
		body string
		fn   func(http.ResponseWriter, *http.Request, context.Context)
	}{
		{"ServeMissionUpload", MissionUploadFrontDoorPath, `{"sysid":2,"items":[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":1}]}`, svc.ServeMissionUpload},
		{"ServeMissionDownload", MissionDownloadFrontDoorPath, `{"sysid":2}`, svc.ServeMissionDownload},
		{"ServeMissionClear", MissionClearFrontDoorPath, `{"sysid":2}`, svc.ServeMissionClear},
	} {
		recShut := httptest.NewRecorder()
		htc.fn(recShut, httptest.NewRequest(http.MethodPost, htc.path, strings.NewReader(htc.body)), preCanceled)
		if recShut.Code != http.StatusGatewayTimeout || !strings.Contains(recShut.Body.String(), "mission_commit_unknown") {
			t.Fatalf("pre-cancelled shutdownCtx %s = (%d, %s), want 504 mission_commit_unknown", htc.name, recShut.Code, recShut.Body.String())
		}
	}
	if got := len(sender.snapshot()); got != 0 {
		t.Fatalf("pre-cancelled mission calls transmitted %d UDP frames, want 0", got)
	}

	// 2. Context cancelled while blocked waiting on sessionEgressGate BEFORE initial send
	//    (tested both when GCS #0 heartbeat is due and when lastGCSHB is already warm so it blocks in sendMissionFrame!):
	for _, warmGCSHB := range []bool{false, true} {
		if warmGCSHB {
			svc.mu.Lock()
			svc.lastGCSHB[vkey2] = svc.nowFn()
			svc.mu.Unlock()
		}
		for _, opName := range []string{"upload", "download", "clear"} {
			beforeFrames := len(sender.snapshot())
			releaseGate := svc.acquireEgressGate(vkey2)

			opCtx, opCancel := context.WithCancel(context.Background())
			errCh := make(chan error, 1)
			go func(kind string) {
				var cErr error
				switch kind {
				case "upload":
					_, cErr = svc.UploadMission(opCtx, MissionUploadRequest{
						SysID: 2,
						Items: []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 1}},
					})
				case "download":
					_, cErr = svc.DownloadMission(opCtx, MissionDownloadRequest{SysID: 2})
				case "clear":
					_, cErr = svc.ClearMission(opCtx, MissionClearRequest{SysID: 2})
				}
				errCh <- cErr
			}(opName)

			// Allow goroutine to reach sessionEgressGate wait, then cancel opCtx WHILE gate is still held!
			time.Sleep(25 * time.Millisecond)
			opCancel()

			select {
			case gErr := <-errCh:
				var ce *ControlError
				if !errors.As(gErr, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" {
					releaseGate()
					t.Fatalf("warmHB=%v %s cancelled on egress gate err = %v, want 504 mission_commit_unknown", warmGCSHB, opName, gErr)
				}
			case <-time.After(time.Second):
				releaseGate()
				t.Fatalf("warmHB=%v %s did not return promptly when cancelled on sessionEgressGate", warmGCSHB, opName)
			}
			releaseGate()
			if sent := len(sender.snapshot()) - beforeFrames; sent != 0 {
				t.Fatalf("warmHB=%v %s cancelled on egress gate sent %d frames after release, want 0", warmGCSHB, opName, sent)
			}
		}
	}

	// Because zero #43/#51 frames were sent in any pre-send cancellation above, an immediate live DownloadMission succeeds!
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			ord := pktOrd.Add(1)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
				Message: mavcodec.MissionCount{
					Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		}
		return nil
	}
	sender.mu.Unlock()
	if dlClean, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); err != nil || dlClean.Count != 0 {
		t.Fatalf("live DownloadMission after pre-send cancellations = (%+v, %v), want 200 OK count=0", dlClean, err)
	}

	// 3. Mid-step cancellation while retry sendMissionFrame is blocked on sessionEgressGate AFTER initial #43 WAS sent:
	//    emits zero post-cancel retry frames (total #43 sent == 1) while preserving unanswered-read uncertainty for the 1 sent #43!
	firstSent := make(chan struct{}, 1)
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			select {
			case firstSent <- struct{}{}:
			default:
			}
		}
		return nil
	}
	sender.mu.Unlock()

	beforeList := sender.countByMsgID(mavcodec.MsgIDMissionRequestList)
	midCtx, midCancel := context.WithCancel(context.Background())
	midErrCh := make(chan error, 1)
	go func() {
		_, mErr := svc.DownloadMission(midCtx, MissionDownloadRequest{SysID: 2})
		midErrCh <- mErr
	}()
	select {
	case <-firstSent:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for initial #43 before holding egress gate")
	}

	// Acquire egress gate so the 45 ms retry #43 blocks inside sendMissionFrame's acquireEgressGateWithContext!
	releaseMidGate := svc.acquireEgressGate(vkey2)
	time.Sleep(70 * time.Millisecond)
	midCancel()
	select {
	case mErr := <-midErrCh:
		var ce *ControlError
		if !errors.As(mErr, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" {
			releaseMidGate()
			t.Fatalf("mid-retry cancelled DownloadMission err = %v, want 504 mission_commit_unknown", mErr)
		}
	case <-time.After(time.Second):
		releaseMidGate()
		t.Fatal("mid-retry DownloadMission did not abort promptly on sessionEgressGate cancellation")
	}
	releaseMidGate()
	if sentList := sender.countByMsgID(mavcodec.MsgIDMissionRequestList) - beforeList; sentList != 1 {
		t.Fatalf("mid-retry cancelled DownloadMission sent %d #43 frames, want 1 (0 post-cancel retries)", sentList)
	}

	// And because 1 #43 WAS genuinely transmitted before midCancel(), an immediate unfenced DownloadMission (< 256 packets)
	// preserves uncertainty and returns 504 mission_commit_unknown!
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			ord := pktOrd.Add(1)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
				Message: mavcodec.MissionCount{
					Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		}
		return nil
	}
	sender.mu.Unlock()
	if _, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); err == nil {
		t.Fatal("expected preserved unanswered #43 from pre-cancel initial send to fail 504 before 256 packets")
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionRound2SignedClockBoundLatchExpiryAndRetriedUploadRecovery(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	sigKey, err := mavcodec.NewSigningKey(bytes.Repeat([]byte{0x6C}, mavcodec.SigningKeySize))
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}

	var clockMu sync.Mutex
	var wallOffset time.Duration
	nowFn := func() time.Time {
		clockMu.Lock()
		off := wallOffset
		clockMu.Unlock()
		return time.Now().UTC().Add(off)
	}
	advanceWall := func(d time.Duration) {
		clockMu.Lock()
		wallOffset += d
		clockMu.Unlock()
	}

	signer := newTestPacketSigner(sigKey, 9, nowFn)
	tracker, err := mavlink.NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	tracker.SetSigningActive(true)
	proxy := &interceptingMissionUDPProxy{conn: sink, signer: signer}
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              tracker,
		Sender:               proxy,
		Store:                newFakeCommandStore(),
		Now:                  nowFn,
		MonoNow:              nowFn,
		MissionRetryInterval: 90 * time.Millisecond,
		MissionStepTimeout:   450 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var inMu sync.Mutex
	var dropInFilter func(frame mavcodec.Frame) bool
	setDropInFilter := func(fn func(frame mavcodec.Frame) bool) {
		inMu.Lock()
		dropInFilter = fn
		inMu.Unlock()
	}

	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		buf := make([]byte, 1024)
		for {
			n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
			if rErr != nil {
				return
			}
			pkt := append([]byte(nil), buf[:n]...)
			frame, sig, decErr := mavcodec.DecodeVerifiedFrame(pkt, sigKey)
			if decErr != nil {
				continue
			}
			inMu.Lock()
			flt := dropInFilter
			inMu.Unlock()
			if flt != nil && flt(frame) {
				continue
			}
			normAddr := netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
			if !signer.checkInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp) {
				continue
			}
			now := nowFn()
			out := tracker.IngestSignedFrameWithClock(frame, normAddr, now, now, true, sig.Timestamp)
			if out.Accepted {
				signer.commitInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp)
				deliverTrackerOutcome(svc, out, now)
			}
		}
	}()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   sink.LocalAddr().String(),
		SigningKey:   sigKey,
		KinematicsHz: 50.0,
		HeartbeatHz:  10.0,
		Now:          nowFn,
		Peers: []mocksitl.PeerSpec{
			{
				SysID:    2,
				Domain:   mavcodec.DomainRover,
				LinkTier: mavcodec.LinkTierDirectBench,
				Mode:     mavcodec.ModeHoldPosition,
				Ingress:  mocksitl.IngressNetworkSigned,
			},
		},
	})
	if err != nil {
		t.Fatalf("mocksitl.Start signed: %v", err)
	}
	defer func() {
		_ = swarm.Stop(context.Background())
		_ = sink.Close()
		<-rxDone
	}()

	admitted := false
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.ClockSyncLocked {
			admitted = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !admitted {
		t.Fatal("signed Rover #2 did not admit")
	}
	advanceWallAndWaitInboundSig := func(d time.Duration) {
		t.Helper()
		advanceWall(d)
		minTicks, tsErr := mavcodec.SigningTimestampFromTime(nowFn().UTC())
		if tsErr != nil {
			t.Fatalf("SigningTimestampFromTime: %v", tsErr)
		}
		waitDL := time.Now().Add(3 * time.Second)
		for time.Now().Before(waitDL) {
			if cur, ok := tracker.ActuationTarget(2); ok && cur.LastInboundSigTimestamp >= minTicks {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		cur, _ := tracker.ActuationTarget(2)
		t.Fatalf("timed out waiting for LastInboundSigTimestamp >= %d (got %d)", minTicks, cur.LastInboundSigTimestamp)
	}
	advanceWallAndWaitInboundSig(5500 * time.Millisecond)

	// 1. Reproduction A (Cancelled download, no packet lost -> recovery past 5 s / 500,000-tick peer clock bound):
	//    Upload 2 items, cancel one download right after #43 leaves (and also test cancelling right after #51(0) leaves!),
	//    advance > 5 s so signed telemetry advances LastInboundSigTimestamp past unansweredOutTs + 500,000,
	//    and verify 3 downloads + ClearMission all succeed!
	twoItems := []MissionWaypoint{
		{LatE7: 377751000, LonE7: -1224191000, AltM: 2},
		{LatE7: 377752000, LonE7: -1224192000, AltM: 4},
	}
	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: twoItems}); err != nil {
		t.Fatalf("initial UploadMission(2 items): %v", err)
	}

	cancelListCtx, cancelList := context.WithCancel(ctx)
	proxy.setOutFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			go cancelList()
		}
		return false, nil
	})
	_, _ = svc.DownloadMission(cancelListCtx, MissionDownloadRequest{SysID: 2})
	proxy.setOutFilter(nil)

	// Within < 5 s, an immediate download fails closed with 504; once > 5 s elapses on the peer clock,
	// three successive downloads AND ClearMission all succeed!
	advanceWallAndWaitInboundSig(6 * time.Second)
	for i := 1; i <= 3; i++ {
		got, dErr := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
		if dErr != nil || got.Count != 2 {
			t.Fatalf("post-5s DownloadMission #%d after cancelled #43 = (%+v, %v), want 200 OK count=2", i, got, dErr)
		}
		if i < 3 {
			advanceWallAndWaitInboundSig(6 * time.Second)
		}
	}

	// Symmetric item latch check: cancel one DownloadMission right after #51(1) leaves, advance > 5 s, verify Download + Clear succeed!
	cancelItemCtx, cancelItem := context.WithCancel(ctx)
	proxy.setOutFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if reqInt, isReq := frame.Message.(mavcodec.MissionRequestInt); isReq && reqInt.Seq == 1 {
			go cancelItem()
		}
		return false, nil
	})
	_, _ = svc.DownloadMission(cancelItemCtx, MissionDownloadRequest{SysID: 2})
	proxy.setOutFilter(nil)
	advanceWallAndWaitInboundSig(6 * time.Second)
	if got, dErr := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); dErr != nil || got.Count != 2 {
		t.Fatalf("post-5s DownloadMission after cancelled #51(1) = (%+v, %v), want 200 OK count=2", got, dErr)
	}
	if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
		t.Fatalf("post-5s ClearMission after cancelled downloads failed: %v", err)
	}

	// 2. Reproduction B (Retried-#44 upload -> clear -> retried-#43 empty download -> 3 immediate lossless rounds of upload/download/clear):
	//    Drop one #51(0) so UploadMission retries #44 once and succeeds; ClearMission; drop one #44(0) so empty DownloadMission
	//    retries #43 once and succeeds; then immediately (with zero 5 s wait) run 3 full rounds (9 calls) of upload, download, and clear!
	var droppedOne51 atomic.Int32
	setDropInFilter(func(frame mavcodec.Frame) bool {
		if reqInt, isReq := frame.Message.(mavcodec.MissionRequestInt); isReq && reqInt.Seq == 0 && droppedOne51.CompareAndSwap(0, 1) {
			return true
		}
		return false
	})
	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: twoItems}); err != nil {
		t.Fatalf("UploadMission with 1 dropped #51(0) failed: %v", err)
	}
	setDropInFilter(nil)
	if droppedOne51.Load() != 1 {
		t.Fatalf("droppedOne51 = %d, want 1", droppedOne51.Load())
	}

	if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
		t.Fatalf("ClearMission after retried-#44 upload failed: %v", err)
	}

	var droppedOne44Zero atomic.Int32
	setDropInFilter(func(frame mavcodec.Frame) bool {
		if mc, isCount := frame.Message.(mavcodec.MissionCount); isCount && mc.Count == 0 && droppedOne44Zero.CompareAndSwap(0, 1) {
			return true
		}
		return false
	})
	if dlEmpty, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlEmpty.Count != 0 {
		t.Fatalf("empty DownloadMission with 1 dropped #44(0) = (%+v, %v)", dlEmpty, err)
	}
	setDropInFilter(nil)
	if droppedOne44Zero.Load() != 1 {
		t.Fatalf("droppedOne44Zero = %d, want 1", droppedOne44Zero.Load())
	}

	for round := 1; round <= 3; round++ {
		if upR, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: twoItems}); err != nil || upR.Count != 2 {
			t.Fatalf("lossless round %d UploadMission = (%+v, %v), want 200 OK count=2", round, upR, err)
		}
		if dlR, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlR.Count != 2 {
			t.Fatalf("lossless round %d DownloadMission = (%+v, %v), want 200 OK count=2", round, dlR, err)
		}
		if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
			t.Fatalf("lossless round %d ClearMission failed: %v", round, err)
		}
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionRound2UnsignedUnclosedUploadSkipsRequest0Fence(t *testing.T) {
	baseMono := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curMono := baseMono
	monoFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curMono
	}
	advanceMono := func(d time.Duration) {
		clockMu.Lock()
		curMono = curMono.Add(d)
		clockMu.Unlock()
	}

	targets := newFakeTargetSource()
	sender := &fakeFrameSender{}
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              targets,
		Sender:               sender,
		Store:                newFakeCommandStore(),
		Now:                  monoFn,
		MonoNow:              monoFn,
		MissionRetryInterval: 200 * time.Millisecond,
		MissionStepTimeout:   150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	loopPeer := netip.MustParseAddrPort("127.0.0.1:19542")
	vkey2, _ := uxsvocab.FormatVehicleKey(loopPeer, 2)
	var pktOrd atomic.Uint64
	pktOrd.Store(10)
	refreshTarget := func() {
		targets.set(mavlink.ActuationTarget{
			VehicleKey:  vkey2,
			SessionGen:  1,
			SysID:       2,
			EntityID:    "boxbotix.bbops.robotics.uxs.vehicle." + vkey2,
			Domain:      uxsvocab.DomainRover,
			Authority:   uxsvocab.AuthorityCompanionAutonomous,
			LinkTier:    uxsvocab.LinkTierSITLLocal,
			Armed:       true,
			HasAttitude: true,
			PeerAddr:    loopPeer,
			LinkEpoch:   1,
			PacketOrder: pktOrd.Load(),
		})
	}
	refreshTarget()

	// 1. Cancel unsigned UploadMission A right after #44 leaves at order=10 (leaving vehicle staging open!).
	upACtx, cancelUpA := context.WithCancel(context.Background())
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		if _, isCount := frame.Message.(mavcodec.MissionCount); isCount {
			cancelUpA()
		}
		return nil
	}
	sender.mu.Unlock()
	_, _ = svc.UploadMission(upACtx, MissionUploadRequest{
		SysID: 2,
		Items: []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 1}},
	})

	// 2. Cancel unsigned DownloadMission right after #43 leaves at order=10 (recording open-ended unanswered #43!).
	dlCtx, cancelDL := context.WithCancel(context.Background())
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			cancelDL()
		}
		return nil
	}
	sender.mu.Unlock()
	_, _ = svc.DownloadMission(dlCtx, MissionDownloadRequest{SysID: 2})

	// 3. Start unsigned UploadMission B (1 item): deliver Upload A's staging-timer #51(0) at order=11
	//    (while the queued #43's #44(0) at order=12 is held!). Because Upload A was unclosed, Upload B
	//    MUST NOT bound unansweredUnsignedList on #51(0) at order=11, so B's read-back fails 504!
	committedItem := mavcodec.MissionItemInt{
		Seq:             0,
		Command:         mavcodec.MAVCmdNavWaypoint,
		Frame:           mavcodec.MAVFrameGlobalRelativeAltInt,
		X:               377755000,
		Y:               -1224195000,
		Z:               2,
		Param4:          float32(math.NaN()),
		Autocontinue:    1,
		TargetSystem:    mavcodec.GCSSystemID,
		TargetComponent: mavcodec.CompIDMissionPlanner,
	}
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		switch frame.Message.(type) {
		case mavcodec.MissionCount:
			// Upload A's 500ms staging timer emits #51(0) at order=11 BEFORE queued #43 emits #44(0) at order=12!
			pktOrd.Store(11)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: 10, PacketOrder: 11,
				Message: mavcodec.MissionRequestInt{
					Seq: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		case mavcodec.MissionItemInt:
			pktOrd.Store(13)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: 12, PacketOrder: 13,
				Message: mavcodec.MissionAck{
					Type: mavcodec.MAVMissionAccepted, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		case mavcodec.MissionRequestList:
			pktOrd.Store(14)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: 13, PacketOrder: 14,
				Message: mavcodec.MissionCount{
					Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		case mavcodec.MissionRequestInt:
			pktOrd.Store(15)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: 14, PacketOrder: 15,
				Message: committedItem,
			})
		}
		return nil
	}
	sender.mu.Unlock()
	_, upBErr := svc.UploadMission(context.Background(), MissionUploadRequest{
		SysID: 2,
		Items: []MissionWaypoint{{LatE7: 377755000, LonE7: -1224195000, AltM: 2}},
	})
	var upBCE *ControlError
	if !errors.As(upBErr, &upBCE) || upBCE.Status != http.StatusGatewayTimeout || upBCE.Code != "mission_commit_unknown" {
		t.Fatalf("unsigned UploadMission B after unclosed Upload A err = %v, want 504 mission_commit_unknown", upBErr)
	}

	// 4. Advance to order=212 (lag 200 < 256 behind held #44(0) from order=12):
	//    drop every #45 on ClearMission and deliver held #44(0) (PriorWrapOrder=12, HasUnseenPriorWrap=true):
	//    ClearMission MUST fail closed with 504 mission_commit_unknown (never returning 200 OK while peer holds 1 item)!
	pktOrd.Store(212)
	refreshTarget()
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		switch frame.Message.(type) {
		case mavcodec.MissionClearAll:
			// All #45 packets dropped; deliver stale/duplicated #47(ACCEPTED) to trigger read-back verification!
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: 212, PacketOrder: 213,
				Message: mavcodec.MissionAck{
					Type: mavcodec.MAVMissionAccepted, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		case mavcodec.MissionRequestList:
			// Deliver the held #44(0) originally emitted at order=12 (lag 200 -> HasUnseenPriorWrap=true, PriorWrapOrder=12)!
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey:         vkey2,
				SessionGen:         1,
				PeerAddr:           loopPeer,
				SysID:              2,
				LinkEpoch:          1,
				StreamHeadBefore:   212,
				PacketOrder:        268,
				HasUnseenPriorWrap: true,
				PriorWrapOrder:     12,
				Message: mavcodec.MissionCount{
					Count: 0, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		}
		return nil
	}
	sender.mu.Unlock()
	_, clrErr := svc.ClearMission(context.Background(), MissionClearRequest{SysID: 2})
	var clrCE *ControlError
	if !errors.As(clrErr, &clrCE) || clrCE.Status != http.StatusGatewayTimeout || clrCE.Code != "mission_commit_unknown" {
		t.Fatalf("ClearMission at lag=200 after unclosed unsigned upload err = %v, want 504 mission_commit_unknown", clrErr)
	}

	// 5. Once >= 256 packets past all open sends AND >= 2 s monotonic time past vehicle staging timeout elapse,
	//    both unansweredUnsignedList and hasUnclosedUnsignedUpload expire cleanly and operations succeed!
	advanceMono(2500 * time.Millisecond)
	pktOrd.Store(600)
	refreshTarget()
	sender.mu.Lock()
	sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
		switch frame.Message.(type) {
		case mavcodec.MissionRequestList:
			ord := pktOrd.Add(1)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
				Message: mavcodec.MissionCount{
					Count: 1, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
				},
			})
		case mavcodec.MissionRequestInt:
			ord := pktOrd.Add(1)
			refreshTarget()
			go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
				VehicleKey: vkey2, SessionGen: 1, PeerAddr: loopPeer, SysID: 2,
				LinkEpoch: 1, StreamHeadBefore: ord - 1, PacketOrder: ord,
				Message: committedItem,
			})
		}
		return nil
	}
	sender.mu.Unlock()
	if dlRec, recErr := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2}); recErr != nil || dlRec.Count != 1 {
		t.Fatalf("post-expiry unsigned DownloadMission = (%+v, %v), want 200 OK count=1", dlRec, recErr)
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionUploadCommitAfterAllPathsAndTrackerOrdering(t *testing.T) {
	// 1. Deterministic matrix across all three MissionUploadResult success paths
	//    ("ack", "lost_ack_select_timeout", "lost_ack_pre_loop_deadline") x {1 item, 3 items},
	//    proving commit_after is captured immediately before the FIRST send of wireItems[count-1]
	//    (never earlier on intermediate items, never overwritten on Phase-3 final-item retries,
	//    and serialized on HTTP POST /control/mission/upload).
	type successMode string
	const (
		modeAck            successMode = "ack"
		modeSelectTimedOut successMode = "lost_ack_select_timeout"
		modePreLoopExpired successMode = "lost_ack_pre_loop_deadline"
	)

	for _, count := range []int{1, 3} {
		for _, mode := range []successMode{modeAck, modeSelectTimedOut, modePreLoopExpired} {
			var clockMu sync.Mutex
			curWall := time.Date(2026, 12, 30, 19, 0, 0, 123_456_789, time.FixedZone("CST", -6*3600))
			monoBase := time.Now()
			var extraMono time.Duration
			wallFn := func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return curWall
			}
			monoFn := func() time.Time {
				clockMu.Lock()
				extra := extraMono
				clockMu.Unlock()
				return monoBase.Add(time.Since(monoBase) + extra)
			}
			advanceWall := func(d time.Duration) time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				curWall = curWall.Add(d)
				return curWall
			}
			advanceMono := func(d time.Duration) {
				clockMu.Lock()
				extraMono += d
				clockMu.Unlock()
			}

			targets := newFakeTargetSource()
			sender := &fakeFrameSender{}
			svc, err := NewService(Options{
				Org:                  "boxbotix",
				Platform:             "bbops",
				Targets:              targets,
				Sender:               sender,
				Store:                newFakeCommandStore(),
				Now:                  wallFn,
				MonoNow:              monoFn,
				MissionRetryInterval: 15 * time.Millisecond,
				MissionStepTimeout:   45 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("count=%d mode=%s NewService: %v", count, mode, err)
			}

			loopPeer := netip.MustParseAddrPort("127.0.0.1:19562")
			vkey2, _ := uxsvocab.FormatVehicleKey(loopPeer, 2)
			var pktOrd atomic.Uint64
			pktOrd.Store(20)
			refreshTarget := func() {
				targets.set(mavlink.ActuationTarget{
					VehicleKey:              vkey2,
					SessionGen:              1,
					SysID:                   2,
					EntityID:                "boxbotix.bbops.robotics.uxs.vehicle." + vkey2,
					Domain:                  uxsvocab.DomainRover,
					Authority:               uxsvocab.AuthorityCompanionTeleop,
					CompanionMode:           uxsvocab.ModeTeleopVelocity,
					LinkTier:                uxsvocab.LinkTierSITLLocal,
					Armed:                   true,
					HasAttitude:             true,
					PeerAddr:                loopPeer,
					LinkEpoch:               1,
					PacketOrder:             pktOrd.Load(),
					HeartbeatObservedUnixNs: wallFn().UTC().UnixNano(),
				})
			}
			refreshTarget()

			items := make([]MissionWaypoint, count)
			wireExpect := make([]mavcodec.MissionItemInt, count)
			for i := 0; i < count; i++ {
				items[i] = MissionWaypoint{
					LatE7: 377749000 + int32(i*1000),
					LonE7: -1224194000 - int32(i*1000),
					AltM:  0,
				}
				wireExpect[i] = mavcodec.MissionItemInt{
					Seq:             uint16(i),
					Command:         mavcodec.MAVCmdNavWaypoint,
					Frame:           mavcodec.MAVFrameGlobalRelativeAltInt,
					X:               items[i].LatE7,
					Y:               items[i].LonE7,
					Z:               0,
					Param4:          float32(math.NaN()),
					Autocontinue:    1,
					TargetSystem:    mavcodec.GCSSystemID,
					TargetComponent: mavcodec.CompIDMissionPlanner,
				}
			}

			var wantFirstFinalSendUTC time.Time
			var finalSendCalls atomic.Int32
			var inReadback atomic.Bool

			emitReply := func(msg mavcodec.Message) {
				ord := pktOrd.Add(1)
				refreshTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey:       vkey2,
					SessionGen:       1,
					PeerAddr:         loopPeer,
					SysID:            2,
					LinkEpoch:        1,
					StreamHeadBefore: ord - 1,
					PacketOrder:      ord,
					Message:          msg,
				})
			}

			sender.mu.Lock()
			sender.onSend = func(frame mavcodec.Frame, _ netip.AddrPort) error {
				switch m := frame.Message.(type) {
				case mavcodec.MissionCount:
					// Advance wall clock by 11ms after #44 so item 0 is at a distinct instant from #44.
					advanceWall(11 * time.Millisecond)
					emitReply(mavcodec.MissionRequestInt{
						Seq:             0,
						TargetSystem:    mavcodec.GCSSystemID,
						TargetComponent: mavcodec.CompIDMissionPlanner,
					})
				case mavcodec.MissionItemInt:
					seq := int(m.Seq)
					if seq < count-1 {
						// Advance wall clock by 13ms between intermediate #73 items so each item send has a unique timestamp.
						advanceWall(13 * time.Millisecond)
						emitReply(mavcodec.MissionRequestInt{
							Seq:             uint16(seq + 1),
							TargetSystem:    mavcodec.GCSSystemID,
							TargetComponent: mavcodec.CompIDMissionPlanner,
						})
						return nil
					}
					callNum := finalSendCalls.Add(1)
					if callNum == 1 {
						// Snapshot exact wall clock at the moment the FIRST final #73(count-1) is transmitted,
						// then advance wall clock by 17ms so any Phase-3 retry or read-back timestamp is strictly later.
						wantFirstFinalSendUTC = wallFn().UTC()
						advanceWall(17 * time.Millisecond)
						switch mode {
						case modeAck:
							emitReply(mavcodec.MissionAck{
								Type:            mavcodec.MAVMissionAccepted,
								TargetSystem:    mavcodec.GCSSystemID,
								TargetComponent: mavcodec.CompIDMissionPlanner,
							})
						case modeSelectTimedOut:
							// Drop #47 so Phase-3 finalRetry resends wireItems[count-1] and <-timer.C fires!
						case modePreLoopExpired:
							// Advance monotonic clock past finalDeadline right after finalDeadline is set?
							// Note: finalDeadline is computed right after Phase 2 returns from sendMissionFrame;
							// for count==1 and count>1, finalDeadline uses s.monoNowFn() AFTER sendMissionFrame,
							// so we trigger rem <= 0 on the second loop iteration after 1 finalRetry tick!
						}
					} else {
						advanceWall(19 * time.Millisecond)
						if mode == modePreLoopExpired {
							// Jump monotonic clock past finalDeadline during finalRetry's sendMissionFrame so the
							// very next loop head hits `if rem <= 0`!
							advanceMono(svc.missionStepTimeout + 5*time.Millisecond)
						}
					}
				case mavcodec.MissionRequestList:
					inReadback.Store(true)
					advanceWall(23 * time.Millisecond)
					emitReply(mavcodec.MissionCount{
						Count:           uint16(count),
						TargetSystem:    mavcodec.GCSSystemID,
						TargetComponent: mavcodec.CompIDMissionPlanner,
					})
				case mavcodec.MissionRequestInt:
					if inReadback.Load() {
						idx := int(m.Seq)
						emitReply(wireExpect[idx])
					}
				}
				return nil
			}
			sender.mu.Unlock()

			bodyBytes, err := json.Marshal(MissionUploadRequest{
				SysID: 2,
				Items: items,
			})
			if err != nil {
				t.Fatalf("Marshal request: %v", err)
			}
			rec := httptest.NewRecorder()
			httpReq := httptest.NewRequest(http.MethodPost, MissionUploadFrontDoorPath, bytes.NewReader(bodyBytes))
			svc.ServeMissionUpload(rec, httpReq, context.Background())
			if rec.Code != http.StatusOK {
				t.Fatalf("count=%d mode=%s status=%d body=%s, want 200", count, mode, rec.Code, rec.Body.String())
			}
			var env Envelope[MissionUploadResult]
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || !env.OK || env.Result == nil {
				t.Fatalf("count=%d mode=%s unmarshal envelope: err=%v body=%s", count, mode, err, rec.Body.String())
			}
			res := *env.Result
			if res.Count != count {
				t.Fatalf("count=%d mode=%s res.Count=%d, want %d", count, mode, res.Count, count)
			}
			if !strings.HasSuffix(res.CommitAfter, "Z") {
				t.Fatalf("count=%d mode=%s res.CommitAfter=%q must be UTC RFC3339Nano ending with Z", count, mode, res.CommitAfter)
			}
			gotCommitAfter, err := time.Parse(time.RFC3339Nano, res.CommitAfter)
			if err != nil {
				t.Fatalf("count=%d mode=%s time.Parse(RFC3339Nano, %q): %v", count, mode, res.CommitAfter, err)
			}
			if !gotCommitAfter.Equal(wantFirstFinalSendUTC) {
				t.Fatalf("count=%d mode=%s CommitAfter=%s, want exact pre-first-final-#73 instant %s (finalSendCalls=%d)",
					count, mode, gotCommitAfter.Format(time.RFC3339Nano), wantFirstFinalSendUTC.Format(time.RFC3339Nano), finalSendCalls.Load())
			}
			if (mode == modeSelectTimedOut || mode == modePreLoopExpired) && finalSendCalls.Load() < 2 {
				t.Fatalf("count=%d mode=%s expected >=2 final #73 sends to prove retry preserves initial CommitAfter, got %d",
					count, mode, finalSendCalls.Load())
			}
		}
	}

	// 2. Live mocksitl.Start + mavlink.Tracker integration:
	//    commit_after is strictly after prior #42 observations and <= the replacement's #42 observation
	//    whenever that #42 observation changed, across 1-item upload, 4-item lost-ACK replacement, and
	//    Start->Pause->4-item equal-count replacement.
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	tracker, err := mavlink.NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	proxy := &interceptingMissionUDPProxy{conn: sink}
	store := newFakeCommandStore()
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              tracker,
		Sender:               proxy,
		Store:                store,
		CommandAckTimeout:    1500 * time.Millisecond,
		MissionRetryInterval: 60 * time.Millisecond,
		MissionStepTimeout:   350 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var dropNextAcceptedAck atomic.Bool
	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		buf := make([]byte, 1024)
		for {
			n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
			if rErr != nil {
				return
			}
			frame, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil || frame.SystemID != 2 {
				continue
			}
			if ack, isAck := frame.Message.(mavcodec.MissionAck); isAck &&
				ack.Type == mavcodec.MAVMissionAccepted &&
				dropNextAcceptedAck.CompareAndSwap(true, false) {
				continue
			}
			now := time.Now().UTC()
			out := tracker.IngestFrame(frame, addr, now)
			deliverTrackerOutcome(svc, out, now)
		}
	}()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   sink.LocalAddr().String(),
		Vehicles:     3,
		KinematicsHz: 50.0,
		HeartbeatHz:  10.0,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	defer func() {
		_ = swarm.Stop(context.Background())
		_ = sink.Close()
		<-rxDone
	}()

	awaitRoverMission := func(label string, pred func(uxsvocab.VehicleSnapshot) bool) uxsvocab.VehicleSnapshot {
		t.Helper()
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.PeerAddr.IsValid() {
				if snap, sOK := tracker.Snapshot(2); sOK && snap.HasAttitude && snap.HasMission && pred(snap) {
					return snap
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for Rover #2 mission snapshot (%s)", label)
		return uxsvocab.VehicleSnapshot{}
	}

	initSnap := awaitRoverMission("initial no-mission", func(s uxsvocab.VehicleSnapshot) bool {
		return s.MissionState == "no-mission"
	})

	armRes, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionArm})
	if err != nil {
		t.Fatalf("Arm Rover #2: %v", err)
	}
	awaitConfirmed := func(label, cmdID string) {
		t.Helper()
		dl := time.Now().Add(2500 * time.Millisecond)
		for time.Now().Before(dl) {
			svc.Advance(ctx, time.Now().UTC())
			if ent, ok := store.get(cmdID); ok && ent.PhaseState == PhaseConfirmed {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s confirmation", label)
	}
	awaitConfirmed("arm", armRes.CommandID)

	oneItem := []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 0}}
	fourItems := []MissionWaypoint{
		{LatE7: 377749000, LonE7: -1224194000, AltM: 0},
		{LatE7: 377750000, LonE7: -1224194000, AltM: 0},
		{LatE7: 377750000, LonE7: -1224193000, AltM: 0},
		{LatE7: 377749000, LonE7: -1224193000, AltM: 0},
	}

	assertCommitAfterOrdered := func(label string, prevObsNs int64, res MissionUploadResult, wantTotal int) uxsvocab.VehicleSnapshot {
		t.Helper()
		ca, pErr := time.Parse(time.RFC3339Nano, res.CommitAfter)
		if pErr != nil {
			t.Fatalf("%s: parse CommitAfter %q: %v", label, res.CommitAfter, pErr)
		}
		if ca.UnixNano() <= prevObsNs {
			t.Fatalf("%s: CommitAfter (%d) <= prior #42 MissionObservedUnixNs (%d)", label, ca.UnixNano(), prevObsNs)
		}
		nextSnap := awaitRoverMission(label, func(s uxsvocab.VehicleSnapshot) bool {
			return s.MissionState == "not-started" && s.MissionTotal == wantTotal && s.MissionObservedUnixNs > prevObsNs
		})
		if ca.UnixNano() > nextSnap.MissionObservedUnixNs {
			t.Fatalf("%s: CommitAfter (%d) > replacement #42 MissionObservedUnixNs (%d)", label, ca.UnixNano(), nextSnap.MissionObservedUnixNs)
		}
		return nextSnap
	}

	// (a) 1-item upload replacing no-mission (zero artificial sleeps).
	up1, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: oneItem})
	if err != nil {
		t.Fatalf("1-item UploadMission: %v", err)
	}
	snap1 := assertCommitAfterOrdered("1-item upload", initSnap.MissionObservedUnixNs, up1, 1)

	// (b) 4-item upload with dropped final #47 replacing 1-item Ready (zero artificial sleeps).
	dropNextAcceptedAck.Store(true)
	up4LostAck, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: fourItems})
	if err != nil {
		t.Fatalf("4-item lost-ACK UploadMission: %v", err)
	}
	snap4 := assertCommitAfterOrdered("4-item lost-ACK upload", snap1.MissionObservedUnixNs, up4LostAck, 4)

	// (c) Start -> Pause (changing state to "paused") -> equal-count 4-item replacement upload (zero artificial sleeps).
	startCmd, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionStart})
	if err != nil {
		t.Fatalf("mission-start: %v", err)
	}
	awaitConfirmed("mission-start", startCmd.CommandID)
	_ = awaitRoverMission("active 4-item", func(s uxsvocab.VehicleSnapshot) bool {
		return s.MissionState == "active" && s.MissionTotal == 4 && s.MissionObservedUnixNs > snap4.MissionObservedUnixNs
	})
	pauseCmd, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionPause})
	if err != nil {
		t.Fatalf("mission-pause: %v", err)
	}
	awaitConfirmed("mission-pause", pauseCmd.CommandID)
	pausedSnap := awaitRoverMission("paused 4-item", func(s uxsvocab.VehicleSnapshot) bool {
		return s.MissionState == "paused" && s.MissionTotal == 4
	})

	up4Eq, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: fourItems})
	if err != nil {
		t.Fatalf("equal-count 4-item replacement UploadMission: %v", err)
	}
	snap4Eq := assertCommitAfterOrdered("equal-count 4-item replacement after pause", pausedSnap.MissionObservedUnixNs, up4Eq, 4)

	// (d) Immediate back-to-back ClearMission -> UploadMission with zero sleeps.
	if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
		t.Fatalf("ClearMission before immediate replacement: %v", err)
	}
	clearedSnap := awaitRoverMission("cleared no-mission", func(s uxsvocab.VehicleSnapshot) bool {
		return s.MissionState == "no-mission" && s.MissionObservedUnixNs > snap4Eq.MissionObservedUnixNs
	})
	upBackToBack, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: fourItems})
	if err != nil {
		t.Fatalf("back-to-back UploadMission after ClearMission: %v", err)
	}
	_ = assertCommitAfterOrdered("back-to-back 4-item upload after clear", clearedSnap.MissionObservedUnixNs, upBackToBack, 4)
}

func parseLockoutRemainingMs(t *testing.T, msg string) uint64 {
	t.Helper()
	const suffix = " ms remaining)"
	end := strings.LastIndex(msg, suffix)
	if end < 0 {
		t.Fatalf("error message %q lacks %q wait hint", msg, suffix)
	}
	start := strings.LastIndex(msg[:end], "(")
	if start < 0 {
		t.Fatalf("error message %q lacks opening '(' before %q", msg, suffix)
	}
	var ms uint64
	raw := msg[start+1 : end]
	if raw == "" {
		t.Fatalf("error message %q has empty ms value", msg)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			t.Fatalf("error message %q has non-digit remaining wait %q", msg, raw)
		}
		ms = ms*10 + uint64(raw[i]-'0')
	}
	return ms
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestSignedMissionLockoutRemainingMsBoundaries(t *testing.T) {
	// Protocol § 3.3 generated-check record:
	// Decision: named boundary examples here + real signed UDP sequence history in
	// TestSignedMissionRefusedCountAndItemSendZeroUDPAndDoNotExtendLockout (no fuzz loop).
	// Rationale: signedMissionLockoutRemainingMs is a total 2-integer piecewise subtraction over
	// signedPeerMissionClockBoundTicks (500,000 * 10 µs = 5 s) with 4 branches whose exact partition
	// edges (0, stepStartSigTs < outTs, stepStartSigTs == outTs, 1..500,000-tick ceiling rounding,
	// and > 500,000 expiry) are exhaustively exercised against hand-derived literal expectations
	// and cross-checked with expireSignedMissionStateLocked.
	cases := []struct {
		name           string
		outTs          uint64
		stepStartSigTs uint64
		wantMs         uint64
		wantExpired    bool
	}{
		{name: "zero_out_ts_fallback", outTs: 0, stepStartSigTs: 900_000, wantMs: 5001, wantExpired: false},
		{name: "zero_inbound_ts_fallback", outTs: 900_000, stepStartSigTs: 0, wantMs: 5001, wantExpired: false},
		{name: "outbound_ahead_by_50ms", outTs: 1_005_000, stepStartSigTs: 1_000_000, wantMs: 5051, wantExpired: false},
		{name: "equal_timestamps_zero_elapsed", outTs: 1_000_000, stepStartSigTs: 1_000_000, wantMs: 5001, wantExpired: false},
		{name: "one_tick_elapsed_exact_5000ms", outTs: 1_000_000, stepStartSigTs: 1_000_001, wantMs: 5000, wantExpired: false},
		{name: "two_seconds_elapsed_3001ms", outTs: 1_000_000, stepStartSigTs: 1_200_000, wantMs: 3001, wantExpired: false},
		{name: "four_seconds_elapsed_1001ms", outTs: 1_000_000, stepStartSigTs: 1_400_000, wantMs: 1001, wantExpired: false},
		{name: "exact_500000_tick_bound_still_locked_1ms", outTs: 1_000_000, stepStartSigTs: 1_500_000, wantMs: 1, wantExpired: false},
		{name: "strict_500001_tick_expired_0ms", outTs: 1_000_000, stepStartSigTs: 1_500_001, wantMs: 0, wantExpired: true},
	}

	for _, tc := range cases {
		if got := signedMissionLockoutRemainingMs(tc.outTs, tc.stepStartSigTs); got != tc.wantMs {
			t.Fatalf("%s: signedMissionLockoutRemainingMs(%d, %d) = %d, want %d", tc.name, tc.outTs, tc.stepStartSigTs, got, tc.wantMs)
		}
		st := &missionSessionState{
			hasUnansweredSignedList:   true,
			unansweredSignedListOutTs: tc.outTs,
		}
		expireSignedMissionStateLocked(st, tc.stepStartSigTs)
		if expired := !st.hasUnansweredSignedList; expired != tc.wantExpired {
			t.Fatalf("%s: expireSignedMissionStateLocked expired=%v, want %v", tc.name, expired, tc.wantExpired)
		}
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestSignedMissionRefusedCountAndItemSendZeroUDPAndDoNotExtendLockout(t *testing.T) {
	t.Run("real_signed_udp_clear_retried_upload_refused_downloads_and_lease_loop_zero_udp", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()

		sigKey, err := mavcodec.NewSigningKey(bytes.Repeat([]byte{0x6C}, mavcodec.SigningKeySize))
		if err != nil {
			t.Fatalf("NewSigningKey: %v", err)
		}

		var clockMu sync.Mutex
		var wallOffset time.Duration
		nowFn := func() time.Time {
			clockMu.Lock()
			off := wallOffset
			clockMu.Unlock()
			return time.Now().UTC().Add(off)
		}
		advanceWall := func(d time.Duration) {
			clockMu.Lock()
			wallOffset += d
			clockMu.Unlock()
		}

		signer := newTestPacketSigner(sigKey, 9, nowFn)
		tracker, err := mavlink.NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		tracker.SetSigningActive(true)
		proxy := &interceptingMissionUDPProxy{conn: sink, signer: signer}
		svc, err := NewService(Options{
			Org:                  "boxbotix",
			Platform:             "bbops",
			Targets:              tracker,
			Sender:               proxy,
			Store:                newFakeCommandStore(),
			Now:                  nowFn,
			MonoNow:              nowFn,
			TickInterval:         10 * time.Millisecond,
			GCSHeartbeatInterval: time.Second,
			MissionRetryInterval: 50 * time.Millisecond,
			MissionStepTimeout:   450 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		if err := svc.Start(ctx); err != nil {
			t.Fatalf("svc.Start: %v", err)
		}
		defer func() { _ = svc.Stop(context.Background()) }()

		var inMu sync.Mutex
		var dropInFilter func(frame mavcodec.Frame) bool
		setDropInFilter := func(fn func(frame mavcodec.Frame) bool) {
			inMu.Lock()
			dropInFilter = fn
			inMu.Unlock()
		}

		rxDone := make(chan struct{})
		go func() {
			defer close(rxDone)
			buf := make([]byte, 1024)
			for {
				n, addr, rErr := sink.ReadFromUDPAddrPort(buf)
				if rErr != nil {
					return
				}
				pkt := append([]byte(nil), buf[:n]...)
				frame, sig, decErr := mavcodec.DecodeVerifiedFrame(pkt, sigKey)
				if decErr != nil {
					continue
				}
				inMu.Lock()
				flt := dropInFilter
				inMu.Unlock()
				if flt != nil && flt(frame) {
					continue
				}
				normAddr := netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
				if !signer.checkInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp) {
					continue
				}
				now := nowFn()
				out := tracker.IngestSignedFrameWithClock(frame, normAddr, now, now, true, sig.Timestamp)
				if out.Accepted {
					signer.commitInbound(frame.SystemID, frame.ComponentID, sig.LinkID, sig.Timestamp)
					deliverTrackerOutcome(svc, out, now)
				}
			}
		}()

		swarm, err := mocksitl.Start(ctx, mocksitl.Config{
			TargetAddr:   sink.LocalAddr().String(),
			SigningKey:   sigKey,
			KinematicsHz: 50.0,
			HeartbeatHz:  10.0,
			Now:          nowFn,
			Peers: []mocksitl.PeerSpec{
				{
					SysID:    2,
					Domain:   mavcodec.DomainRover,
					LinkTier: mavcodec.LinkTierDirectBench,
					Mode:     mavcodec.ModeHoldPosition,
					Ingress:  mocksitl.IngressNetworkSigned,
				},
			},
		})
		if err != nil {
			t.Fatalf("mocksitl.Start signed: %v", err)
		}
		defer func() {
			_ = swarm.Stop(context.Background())
			_ = sink.Close()
			<-rxDone
		}()

		dl := time.Now().Add(3 * time.Second)
		admitted := false
		for time.Now().Before(dl) {
			if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.ClockSyncLocked {
				admitted = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !admitted {
			t.Fatal("signed Rover #2 did not admit")
		}
		advanceWallAndWaitInboundSig := func(d time.Duration) {
			t.Helper()
			advanceWall(d)
			minTicks, tsErr := mavcodec.SigningTimestampFromTime(nowFn().UTC())
			if tsErr != nil {
				t.Fatalf("SigningTimestampFromTime: %v", tsErr)
			}
			waitDL := time.Now().Add(3 * time.Second)
			for time.Now().Before(waitDL) {
				if cur, ok := tracker.ActuationTarget(2); ok && cur.LastInboundSigTimestamp >= minTicks {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			cur, _ := tracker.ActuationTarget(2)
			t.Fatalf("timed out waiting for LastInboundSigTimestamp >= %d (got %d)", minTicks, cur.LastInboundSigTimestamp)
		}
		advanceWallAndWaitInboundSig(5500 * time.Millisecond)

		tgt0, ok := tracker.ActuationTarget(2)
		if !ok {
			t.Fatal("expected admitted Rover #2 target")
		}
		vkey := tgt0.VehicleKey

		// 1. ClearMission with 1 dropped #44(0) retries #43 on an empty store and latches hasUnansweredSignedList at t0.
		var droppedClear44 atomic.Int32
		setDropInFilter(func(frame mavcodec.Frame) bool {
			if mc, isCount := frame.Message.(mavcodec.MissionCount); isCount && mc.Count == 0 && droppedClear44.CompareAndSwap(0, 1) {
				return true
			}
			return false
		})
		if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
			t.Fatalf("ClearMission with 1 dropped #44(0): %v", err)
		}
		setDropInFilter(nil)

		svc.mu.Lock()
		st0 := svc.missionSessions[vkey]
		if st0 == nil || !st0.hasUnansweredSignedList || st0.unansweredSignedListOutTs == 0 {
			svc.mu.Unlock()
			t.Fatalf("expected hasUnansweredSignedList latched after retried-#43 clear, got %+v", st0)
		}
		latchedOutTs0 := st0.unansweredSignedListOutTs
		svc.mu.Unlock()

		// 2. UploadMission with 1 dropped #51(0) retries #44 (skipping Phase-1 single-#44 fence), commits 2 items on
		//    the vehicle, and fails Phase-3 verification before sending any #43 without extending latchedOutTs0.
		twoItems := []MissionWaypoint{
			{LatE7: 377751000, LonE7: -1224191000, AltM: 2},
			{LatE7: 377752000, LonE7: -1224192000, AltM: 4},
		}
		var droppedUpload51 atomic.Int32
		setDropInFilter(func(frame mavcodec.Frame) bool {
			if reqInt, isReq := frame.Message.(mavcodec.MissionRequestInt); isReq && reqInt.Seq == 0 && droppedUpload51.CompareAndSwap(0, 1) {
				return true
			}
			return false
		})
		beforeUploadIdx := len(proxy.sentSnapshot())
		_, upErr := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: twoItems})
		setDropInFilter(nil)

		var upCE *ControlError
		if !errors.As(upErr, &upCE) || upCE.Status != http.StatusGatewayTimeout || upCE.Code != "mission_commit_unknown" ||
			!strings.Contains(upCE.Message, "prior unanswered signed #43 MISSION_REQUEST_LIST remains unfenced") {
			t.Fatalf("retried-#44 UploadMission after latched clear err = %v, want 504 mission_commit_unknown naming prior unanswered signed #43", upErr)
		}
		remUploadMs := parseLockoutRemainingMs(t, upCE.Message)
		if remUploadMs == 0 || remUploadMs > 5100 {
			t.Fatalf("UploadMission verification remaining wait = %d ms, want 1..5100", remUploadMs)
		}
		for _, rec := range proxy.sentSnapshot()[beforeUploadIdx:] {
			if _, isList := rec.frame.Message.(mavcodec.MissionRequestList); isList {
				t.Fatal("UploadMission verification sent #43 MISSION_REQUEST_LIST while signed list latch was active")
			}
		}
		svc.mu.Lock()
		if gotOutTs := svc.missionSessions[vkey].unansweredSignedListOutTs; gotOutTs != latchedOutTs0 {
			svc.mu.Unlock()
			t.Fatalf("UploadMission verification mutated unansweredSignedListOutTs = %d, want %d", gotOutTs, latchedOutTs0)
		}
		// Seed an overdue lastGCSHB timestamp prior to +2 s to prove overdue heartbeat + active lease loop emits zero UDP.
		svc.lastGCSHB[vkey] = nowFn().Add(-2 * time.Second)
		svc.mu.Unlock()

		// 3. At +2 s (overdue lastGCSHB, active 10 ms lease loop, zero other active traffic):
		//    standalone DownloadMission fails before activeMissions registration or heartbeat work with zero UDP datagrams.
		advanceWallAndWaitInboundSig(2 * time.Second)
		// Allow lease loop to settle idle cleanup before measuring the refused DownloadMission attempt.
		time.Sleep(25 * time.Millisecond)
		svc.mu.Lock()
		svc.lastGCSHB[vkey] = nowFn().Add(-2 * time.Second)
		svc.mu.Unlock()

		before2s := len(proxy.sentSnapshot())
		_, dl2Err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
		time.Sleep(35 * time.Millisecond)
		after2s := len(proxy.sentSnapshot())
		if after2s != before2s {
			t.Fatalf("overdue-heartbeat refused DownloadMission at +2 s sent %d UDP frames (%+v), want 0", after2s-before2s, proxy.sentSnapshot()[before2s:])
		}
		var dl2CE *ControlError
		if !errors.As(dl2Err, &dl2CE) || dl2CE.Status != http.StatusGatewayTimeout || dl2CE.Code != "mission_commit_unknown" {
			t.Fatalf("+2 s DownloadMission err = %v, want 504 mission_commit_unknown", dl2Err)
		}
		rem2sMs := parseLockoutRemainingMs(t, dl2CE.Message)
		if rem2sMs >= remUploadMs || rem2sMs < 2000 || rem2sMs > 3500 {
			t.Fatalf("+2 s remaining wait = %d ms (after %d ms), want strictly decreasing in 2000..3500", rem2sMs, remUploadMs)
		}

		// 4. At +4 s (cold lastGCSHB deleted, active 10 ms lease loop, zero other active traffic):
		//    standalone DownloadMission AND direct requestAttributableCount send zero UDP datagrams and keep latchedOutTs0.
		advanceWallAndWaitInboundSig(2 * time.Second)
		time.Sleep(25 * time.Millisecond)
		svc.mu.Lock()
		delete(svc.lastGCSHB, vkey)
		svc.mu.Unlock()

		before4s := len(proxy.sentSnapshot())
		_, dl4Err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
		time.Sleep(35 * time.Millisecond)
		after4s := len(proxy.sentSnapshot())
		if after4s != before4s {
			t.Fatalf("cold-heartbeat refused DownloadMission at +4 s sent %d UDP frames (%+v), want 0", after4s-before4s, proxy.sentSnapshot()[before4s:])
		}
		var dl4CE *ControlError
		if !errors.As(dl4Err, &dl4CE) || dl4CE.Status != http.StatusGatewayTimeout || dl4CE.Code != "mission_commit_unknown" {
			t.Fatalf("+4 s DownloadMission err = %v, want 504 mission_commit_unknown", dl4Err)
		}
		rem4sMs := parseLockoutRemainingMs(t, dl4CE.Message)
		if rem4sMs >= rem2sMs || rem4sMs < 200 || rem4sMs > 1500 {
			t.Fatalf("+4 s remaining wait = %d ms (after %d ms), want strictly decreasing in 200..1500", rem4sMs, rem2sMs)
		}

		curTgt4s, _ := tracker.ActuationTarget(2)
		directOp := newMissionTransferOp(vkey, 2, curTgt4s.SessionGen, normalizeControlPeer(curTgt4s.PeerAddr))
		beforeDirect := len(proxy.sentSnapshot())
		_, directCountErr := svc.requestAttributableCount(ctx, directOp)
		if len(proxy.sentSnapshot()) != beforeDirect {
			t.Fatalf("direct requestAttributableCount at +4 s sent %d UDP frames, want 0", len(proxy.sentSnapshot())-beforeDirect)
		}
		var dcCE *ControlError
		if !errors.As(directCountErr, &dcCE) || dcCE.Status != http.StatusGatewayTimeout || dcCE.Code != "mission_commit_unknown" {
			t.Fatalf("direct requestAttributableCount at +4 s err = %v, want 504 mission_commit_unknown", directCountErr)
		}
		_ = parseLockoutRemainingMs(t, dcCE.Message)

		svc.mu.Lock()
		if gotOutTs := svc.missionSessions[vkey].unansweredSignedListOutTs; gotOutTs != latchedOutTs0 {
			svc.mu.Unlock()
			t.Fatalf("+4 s refused attempts mutated unansweredSignedListOutTs = %d, want %d", gotOutTs, latchedOutTs0)
		}
		svc.mu.Unlock()

		// 5. At +6 s from t0 (only 2 s after the +4 s refused attempts, which previously re-armed the 5 s lockout):
		//    the original latch has expired past 500,000 ticks and DownloadMission immediately reads back the 2 committed items!
		advanceWallAndWaitInboundSig(2 * time.Second)
		got6s, dl6Err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
		if dl6Err != nil || got6s.Count != 2 {
			t.Fatalf("+6 s DownloadMission after +2 s/+4 s refused attempts = (%+v, %v), want 200 OK count=2", got6s, dl6Err)
		}
	})

	t.Run("latched_signed_item_step_sends_zero_udp_without_extending_lockout_and_count_still_fences_item_latch", func(t *testing.T) {
		baseNow := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
		targets := newFakeTargetSource()
		var outTsSeq atomic.Uint64
		outTsSeq.Store(10_000)
		var sentCount atomic.Int32
		sender := &fakeSignedFrameSender{
			nextTs: func() uint64 { return outTsSeq.Add(100) },
		}
		svc, err := NewService(Options{
			Org:                  "boxbotix",
			Platform:             "bbops",
			Targets:              targets,
			Sender:               sender,
			Store:                newFakeCommandStore(),
			Now:                  func() time.Time { return baseNow.Add(10 * time.Second) },
			MonoNow:              func() time.Time { return baseNow.Add(10 * time.Second) },
			MissionRetryInterval: 200 * time.Millisecond,
			MissionStepTimeout:   80 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}

		peer := netip.MustParseAddrPort("192.168.50.9:14550")
		vkey, _ := uxsvocab.FormatVehicleKey(peer, 2)
		var inSigTs atomic.Uint64
		inSigTs.Store(10_000)
		setTarget := func() {
			targets.set(mavlink.ActuationTarget{
				VehicleKey:              vkey,
				SessionGen:              1,
				SysID:                   2,
				EntityID:                "boxbotix.bbops.robotics.uxs.vehicle." + vkey,
				Domain:                  uxsvocab.DomainRover,
				Authority:               uxsvocab.AuthorityCompanionAutonomous,
				LinkTier:                uxsvocab.LinkTierDirectBench,
				Armed:                   true,
				HasAttitude:             true,
				SigningActive:           true,
				ClockSyncLocked:         true,
				LinkConnectedAt:         baseNow,
				LastInboundSigTimestamp: inSigTs.Load(),
				PeerAddr:                peer,
				LinkEpoch:               1,
				PacketOrder:             10,
			})
		}
		setTarget()

		sender.setOnSend(func(_ mavcodec.Frame) {
			sentCount.Add(1)
		})

		// 1. Time out requestAttributableItem(seq=1) once so hasUnansweredSignedItem[1] latches at outTs = 10,100.
		op := newMissionTransferOp(vkey, 2, 1, peer)
		if _, err := svc.requestAttributableItem(context.Background(), op, 1); err == nil {
			t.Fatal("expected unanswered signed #51(1) step to time out")
		}
		svc.mu.Lock()
		latchedItemTs := svc.missionSessions[vkey].unansweredSignedItemOutTs[1]
		if !svc.missionSessions[vkey].hasUnansweredSignedItem[1] || latchedItemTs != 10_100 {
			svc.mu.Unlock()
			t.Fatalf("expected hasUnansweredSignedItem[1] latched at 10100, got %+v", svc.missionSessions[vkey])
		}
		svc.mu.Unlock()

		// 2. Refused requestAttributableItem(seq=1) attempts at +2 s (210,100 -> 3001 ms) and +4 s (410,100 -> 1001 ms)
		//    send zero UDP frames and do not extend latchedItemTs (10,100).
		for _, probe := range []struct {
			inTs   uint64
			wantMs string
		}{
			{inTs: 210_100, wantMs: "(3001 ms remaining)"},
			{inTs: 410_100, wantMs: "(1001 ms remaining)"},
		} {
			inSigTs.Store(probe.inTs)
			setTarget()
			before := sentCount.Load()
			_, itemErr := svc.requestAttributableItem(context.Background(), op, 1)
			if got := sentCount.Load() - before; got != 0 {
				t.Fatalf("inTs=%d refused requestAttributableItem sent %d UDP frames, want 0", probe.inTs, got)
			}
			var ce *ControlError
			if !errors.As(itemErr, &ce) || ce.Status != http.StatusGatewayTimeout || ce.Code != "mission_commit_unknown" ||
				!strings.Contains(ce.Message, "prior unanswered signed #51 MISSION_REQUEST_INT(1) remains unfenced "+probe.wantMs) {
				t.Fatalf("inTs=%d requestAttributableItem err = %v, want 504 naming %s", probe.inTs, itemErr, probe.wantMs)
			}
			svc.mu.Lock()
			if gotTs := svc.missionSessions[vkey].unansweredSignedItemOutTs[1]; gotTs != latchedItemTs {
				svc.mu.Unlock()
				t.Fatalf("inTs=%d refused requestAttributableItem mutated latch ts = %d, want %d", probe.inTs, gotTs, latchedItemTs)
			}
			svc.mu.Unlock()
		}

		// 3. Advancing to latchedItemTs + 500,001 (510,201) expires the item latch without waiting 5 s from the +4 s probe.
		inSigTs.Store(latchedItemTs + signedPeerMissionClockBoundTicks + 1)
		setTarget()
		svc.mu.Lock()
		svc.activeMissions[vkey] = op
		svc.mu.Unlock()
		sender.setOnSend(func(frame mavcodec.Frame) {
			sentCount.Add(1)
			if req, ok := frame.Message.(mavcodec.MissionRequestInt); ok && req.Seq == 1 {
				ts := inSigTs.Add(10)
				setTarget()
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey, SessionGen: 1, PeerAddr: peer, SysID: 2,
					LinkEpoch: 1, PacketOrder: 11, Signed: true, SigTimestamp: ts,
					Message: mavcodec.MissionItemInt{
						Seq: 1, Command: mavcodec.MAVCmdNavWaypoint, Frame: mavcodec.MAVFrameGlobalRelativeAltInt,
						X: 377752000, Y: -1224192000, Z: 4, Param4: float32(math.NaN()), Autocontinue: 1,
						TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			}
		})
		gotItem, recErr := svc.requestAttributableItem(context.Background(), op, 1)
		svc.mu.Lock()
		delete(svc.activeMissions, vkey)
		svc.mu.Unlock()
		if recErr != nil || gotItem.Seq != 1 {
			t.Fatalf("post-expiry requestAttributableItem(1) = (%+v, %v), want seq=1", gotItem, recErr)
		}

		// 4. A #51 item latch alone MUST NOT block standalone DownloadMission at entry:
		//    its earlier #43 -> #44 exchange fences and clears the item latch so the 2-item download succeeds.
		svc.mu.Lock()
		st := svc.missionSessionLocked(vkey, 1, peer)
		st.hasUnansweredSignedItem[1] = true
		st.unansweredSignedItemOutTs[1] = outTsSeq.Load()
		svc.mu.Unlock()

		sender.setOnSend(func(frame mavcodec.Frame) {
			sentCount.Add(1)
			ts := inSigTs.Add(10)
			setTarget()
			switch m := frame.Message.(type) {
			case mavcodec.MissionRequestList:
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey, SessionGen: 1, PeerAddr: peer, SysID: 2,
					LinkEpoch: 1, PacketOrder: 12, Signed: true, SigTimestamp: ts,
					Message: mavcodec.MissionCount{
						Count: 2, TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			case mavcodec.MissionRequestInt:
				go svc.OnMissionReplyFrame(mavlink.MissionReplyFrame{
					VehicleKey: vkey, SessionGen: 1, PeerAddr: peer, SysID: 2,
					LinkEpoch: 1, PacketOrder: 13 + uint64(m.Seq), Signed: true, SigTimestamp: ts,
					Message: mavcodec.MissionItemInt{
						Seq: m.Seq, Command: mavcodec.MAVCmdNavWaypoint, Frame: mavcodec.MAVFrameGlobalRelativeAltInt,
						X: 377751000 + int32(m.Seq)*1000, Y: -1224191000, Z: 2, Param4: float32(math.NaN()), Autocontinue: 1,
						TargetSystem: mavcodec.GCSSystemID, TargetComponent: mavcodec.CompIDMissionPlanner,
					},
				})
			}
		})
		dlRes, dlErr := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 2})
		if dlErr != nil || dlRes.Count != 2 {
			t.Fatalf("standalone DownloadMission with only #51(1) latched = (%+v, %v), want 200 OK count=2", dlRes, dlErr)
		}
	})
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestMissionUploadTokenBoundsRepeatedItemsAndSizeCapLatency(t *testing.T) {
	// 1. Exact int64 token byte-length (32 vs 33) and signed decimal exponent (±19 vs ±20) boundaries.
	acceptedInt64 := []struct {
		tok  string
		want int64
	}{
		{"-9223372036854775808.00000000000", math.MinInt64}, // exact len == 32
		{"9223372036854775807.000000000000", math.MaxInt64}, // exact len == 32
		{"0.1e19", 1_000_000_000_000_000_000},               // exact exp == +19, lowercase 'e'
		{"0.1E+19", 1_000_000_000_000_000_000},              // exact exp == +19, uppercase 'E' and '+'
		{"-0.9e19", -9_000_000_000_000_000_000},             // exact exp == +19, negative mantissa
		{"10000000000000000000e-19", 1},                     // exact exp == -19
		{"0e-19", 0},                                        // exact exp == -19 on zero
		{"0E+10", 0},                                        // '0' digit in exponent
	}
	for _, tc := range acceptedInt64 {
		got, ok := parseExactJSONInt64Token(tc.tok, math.MinInt64, math.MaxInt64)
		if !ok || got != tc.want {
			t.Fatalf("parseExactJSONInt64Token(%q) = (%d, %v), want (%d, true)", tc.tok, got, ok, tc.want)
		}
	}
	rejectedInt64 := []string{
		"-9223372036854775808.000000000000", // len == 33 (> 32)
		"0.0000000000000000000000000000000", // len == 33 (> 32), mathematically 0 if Rat.SetString ran
		"0e20",                              // exp == +20 (> 19), mathematically 0 if Rat.SetString ran
		"0E+20",                             // exp == +20 with uppercase 'E' and '+'
		"0e-20",                             // exp == -20 (< -19), mathematically 0 if Rat.SetString ran
		"0e29",                              // '9' digit in rejected exponent
		"1e999999999",
		"1e-999999999",
	}
	for _, tok := range rejectedInt64 {
		if got, ok := parseExactJSONInt64Token(tok, math.MinInt64, math.MaxInt64); ok || got != 0 {
			t.Fatalf("parseExactJSONInt64Token(%q) = (%d, %v), want (0, false)", tok, got, ok)
		}
	}

	// Set up an admitted healthy Rover target so any upload escaping validation would transmit #44 UDP frames.
	baseNow := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
	targets := newFakeTargetSource()
	sender := &fakeFrameSender{}
	store := newFakeCommandStore()
	svc, err := NewService(Options{
		Org:                  "boxbotix",
		Platform:             "bbops",
		Targets:              targets,
		Sender:               sender,
		Store:                store,
		Now:                  func() time.Time { return baseNow },
		TeleopLeaseTTL:       200 * time.Millisecond,
		GCSHeartbeatInterval: time.Second,
		MissionRetryInterval: 50 * time.Millisecond,
		MissionStepTimeout:   250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	loopPeer := netip.MustParseAddrPort("127.0.0.1:19475")
	vkey2, err := uxsvocab.FormatVehicleKey(loopPeer, 2)
	if err != nil {
		t.Fatalf("FormatVehicleKey: %v", err)
	}
	targets.set(mavlink.ActuationTarget{
		VehicleKey:              vkey2,
		SessionGen:              1,
		SysID:                   2,
		EntityID:                "boxbotix.bbops.robotics.uxs.vehicle." + vkey2,
		Domain:                  uxsvocab.DomainRover,
		Authority:               uxsvocab.AuthorityCompanionTeleop,
		CompanionMode:           uxsvocab.ModeTeleopVelocity,
		LinkTier:                uxsvocab.LinkTierSITLLocal,
		Armed:                   true,
		HasAttitude:             true,
		PeerAddr:                loopPeer,
		LinkEpoch:               1,
		PacketOrder:             10,
		HeartbeatObservedUnixNs: baseNow.UnixNano(),
	})

	assertUploadError := func(name, body, wantCode, wantSubstr string, maxElapsed time.Duration) {
		t.Helper()
		before := len(sender.snapshot())
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, MissionUploadFrontDoorPath, strings.NewReader(body))
		start := time.Now()
		svc.ServeMissionUpload(rec, req, context.Background())
		elapsed := time.Since(start)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: HTTP status = %d body=%s, want 400", name, rec.Code, rec.Body.String())
		}
		var env Envelope[MissionUploadResult]
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.OK || env.Error == nil {
			t.Fatalf("%s: decode error envelope: err=%v body=%s", name, err, rec.Body.String())
		}
		if env.Error.Code != wantCode || (wantSubstr != "" && !strings.Contains(env.Error.Message, wantSubstr)) {
			t.Fatalf("%s: error = %+v, want code=%q containing %q", name, env.Error, wantCode, wantSubstr)
		}
		if maxElapsed > 0 && elapsed >= maxElapsed {
			t.Fatalf("%s: elapsed = %v, want < %v", name, elapsed, maxElapsed)
		}
		if sent := len(sender.snapshot()) - before; sent != 0 {
			t.Fatalf("%s: transmitted %d UDP frames, want 0", name, sent)
		}
	}

	// 2. Pre-decode 128-item cap and null/non-array items handling:
	//    129 null elements fail with 400 mission_no_space BEFORE MissionWaypoint.UnmarshalJSON runs
	//    (whereas 1 null element fails MissionWaypoint.UnmarshalJSON with 400 invalid_json).
	null129 := make([]string, MaxMissionWaypoints+1)
	for i := range null129 {
		null129[i] = "null"
	}
	assertUploadError("null_items_field", `{"sysid":2,"items":null}`, "mission_invalid", "MAV_MISSION_INVALID", 0)
	assertUploadError("non_array_items_field", `{"sysid":2,"items":"not-an-array"}`, "invalid_json", "", 0)
	assertUploadError("single_null_waypoint", `{"sysid":2,"items":[null]}`, "invalid_json", "expected JSON waypoint object", 0)
	assertUploadError("over_128_null_elements_before_item_decode", `{"sysid":2,"items":[`+strings.Join(null129, ",")+`]}`, "mission_no_space", "MAV_MISSION_NO_SPACE", 0)

	// 3. Repeated "items" fields: strict error from the first occurrence is preserved even when a valid "items" follows.
	validPlanJSON := `[{"lat_e7":377749000,"lon_e7":-1224194000,"alt_m":0}]`
	assertUploadError(
		"repeated_items_null_then_valid",
		`{"sysid":2,"items":[null],"items":`+validPlanJSON+`}`,
		"invalid_json",
		"expected JSON waypoint object",
		0,
	)
	assertUploadError(
		"repeated_items_129_then_valid",
		`{"sysid":2,"items":[`+strings.Join(null129, ",")+`],"items":`+validPlanJSON+`}`,
		"mission_no_space",
		"MAV_MISSION_NO_SPACE",
		0,
	)

	// 4. Exact 64 KiB size-cap (MaxMissionUploadBodyBytes == 65,536) oversized-exponent bodies (< 50 ms):
	//    (a) > 128 items packed with oversized exponents up to 65,536 bytes -> 400 mission_no_space in < 50 ms.
	const overCapItem = `{"seq":1e999999999,"lat_e7":1e999999999,"lon_e7":-1e999999999,"alt_m":0}`
	const prefix = `{"sysid":2,"items":[`
	const suffix = `]}`
	var bOver strings.Builder
	bOver.Grow(MaxMissionUploadBodyBytes)
	bOver.WriteString(prefix)
	overCount := 0
	for {
		sep := ""
		if overCount > 0 {
			sep = ","
		}
		if bOver.Len()+len(sep)+len(overCapItem)+len(suffix) > MaxMissionUploadBodyBytes {
			break
		}
		bOver.WriteString(sep)
		bOver.WriteString(overCapItem)
		overCount++
	}
	if overCount <= MaxMissionWaypoints {
		t.Fatalf("over-cap 64 KiB builder packed %d items, want > %d", overCount, MaxMissionWaypoints)
	}
	bOver.WriteString(strings.Repeat(" ", MaxMissionUploadBodyBytes-bOver.Len()-len(suffix)))
	bOver.WriteString(suffix)
	overCapBody64 := bOver.String()
	if len(overCapBody64) != MaxMissionUploadBodyBytes {
		t.Fatalf("len(overCapBody64) = %d, want exact %d", len(overCapBody64), MaxMissionUploadBodyBytes)
	}
	assertUploadError("size_cap_64kib_over_128_huge_exp", overCapBody64, "mission_no_space", "MAV_MISSION_NO_SPACE", 50*time.Millisecond)

	//    (b) <= 128 items (exact 128 items -> per-item UnmarshalJSON runs on all 384 integer tokens)
	//        carrying huge exponents and oversized digit runs at exact 65,536 bytes -> 400 in < 50 ms.
	const withinCapExpItem = `{"seq":1e500000,"lat_e7":1e999999999,"lon_e7":-1e-999999999,"alt_m":0}`
	longDigits := "1" + strings.Repeat("0", 4096)
	withinCapLongItem := `{"seq":` + longDigits + `,"lat_e7":` + longDigits + `,"lon_e7":-` + longDigits + `,"alt_m":0}`
	withinItems := make([]string, MaxMissionWaypoints)
	withinItems[0] = withinCapLongItem
	for i := 1; i < MaxMissionWaypoints; i++ {
		withinItems[i] = withinCapExpItem
	}
	rawWithin := prefix + strings.Join(withinItems, ",")
	if len(rawWithin)+len(suffix) > MaxMissionUploadBodyBytes {
		t.Fatalf("within-cap payload length %d exceeds %d", len(rawWithin)+len(suffix), MaxMissionUploadBodyBytes)
	}
	withinCapBody64 := rawWithin + strings.Repeat(" ", MaxMissionUploadBodyBytes-len(rawWithin)-len(suffix)) + suffix
	if len(withinCapBody64) != MaxMissionUploadBodyBytes {
		t.Fatalf("len(withinCapBody64) = %d, want exact %d", len(withinCapBody64), MaxMissionUploadBodyBytes)
	}
	assertUploadError("size_cap_64kib_128_items_huge_exp", withinCapBody64, "mission_invalid_sequence", "MAV_MISSION_INVALID_SEQUENCE", 50*time.Millisecond)
}
