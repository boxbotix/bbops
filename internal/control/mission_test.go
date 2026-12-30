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
	<-firstListSent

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
	startCmd, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionStart})
	if err != nil {
		t.Fatalf("SubmitCommand mission-start: %v", err)
	}
	ackDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(ackDeadline) {
		svc.Advance(ctx, time.Now().UTC())
		if ent, ok := store.get(startCmd.CommandID); ok && ent.PhaseState == PhaseConfirmed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, runningClearErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
	var rcCE *ControlError
	if !errors.As(runningClearErr, &rcCE) || rcCE.Status != http.StatusConflict || rcCE.Code != "mission_denied" {
		t.Fatalf("Running ClearMission err = %v, want 409 mission_denied", runningClearErr)
	}
	pauseCmd, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionPause})
	if err != nil {
		t.Fatalf("SubmitCommand mission-pause: %v", err)
	}
	for time.Now().Before(time.Now().Add(2 * time.Second)) {
		svc.Advance(ctx, time.Now().UTC())
		if ent, ok := store.get(pauseCmd.CommandID); ok && ent.PhaseState == PhaseConfirmed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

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
	<-stageReady
	if _, err := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionStart}); err != nil {
		t.Fatalf("SubmitCommand mission-start during staged upload: %v", err)
	}
	cancelErr := <-upCancelCh
	proxy.setOutFilter(nil)
	var cancelCE *ControlError
	if !errors.As(cancelErr, &cancelCE) || cancelCE.Status != http.StatusConflict || cancelCE.Code != "mission_cancelled" {
		t.Fatalf("mission-start staged upload cancellation err = %v, want 409 mission_cancelled", cancelErr)
	}
	// Pause again so Rover #2 is stopped for adversarial transfer histories.
	pauseCmd2, _ := svc.SubmitCommand(ctx, CommandRequest{SysID: 2, Action: ActionMissionPause})
	for time.Now().Before(time.Now().Add(2 * time.Second)) {
		svc.Advance(ctx, time.Now().UTC())
		if ent, ok := store.get(pauseCmd2.CommandID); ok && ent.PhaseState == PhaseConfirmed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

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
	<-readyAfterHeld
	dlPreStep, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	setInFilter(nil)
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

	// Advance >= 256 vehicle packets so the delayed/missing sequence number wraps around!
	gapStart, _ := tracker.ActuationTarget(2)
	for time.Now().Before(time.Now().Add(4 * time.Second)) {
		if cur, ok := tracker.ActuationTarget(2); ok && cur.PacketOrder >= gapStart.PacketOrder+260 {
			break
		}
		time.Sleep(15 * time.Millisecond)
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
	var rawInHook func(raw []byte, frame mavcodec.Frame, sig mavcodec.Signature) (drop bool, replayAfter [][]byte)
	setRawInHook := func(fn func(raw []byte, frame mavcodec.Frame, sig mavcodec.Signature) (bool, [][]byte)) {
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
			var drop bool
			var replays [][]byte
			if hook != nil {
				drop, replays = hook(pkt, frame, sig)
			}
			if !drop {
				processRawDatagram(pkt, addr)
			}
			for _, rp := range replays {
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

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if tgt, ok := tracker.ActuationTarget(2); ok && !tgt.CurrentLinkHbUnconfirmed && tgt.ClockSyncLocked {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Advance >= 5 s past post-connect signing holdoff so signed mission transfers are authorized.
	advanceWall(5500 * time.Millisecond)

	// 1. Capture a real signed #44(0) reply while store is empty AND verify IngressNetworkSigned drops a network-duplicated
	//    copy of the exact same signed #43 UDP datagram (sig.Timestamp <= inSigningTs -> 0 duplicate replies!).
	var savedSignedCount0 []byte
	var count0Replies atomic.Int32
	proxy.mu.Lock()
	proxy.outFilter = func(frame mavcodec.Frame, peer netip.AddrPort) (bool, []mavcodec.Frame) {
		if _, isList := frame.Message.(mavcodec.MissionRequestList); isList {
			raw, _, encErr := signer.encodeOutbound(frame)
			if encErr == nil {
				// Deliver TWO identical byte-for-byte network copies of the signed #43 datagram!
				_, _ = sink.WriteToUDPAddrPort(raw, peer)
				_, _ = sink.WriteToUDPAddrPort(raw, peer)
			}
			return true, nil
		}
		return false, nil
	}
	proxy.mu.Unlock()
	setRawInHook(func(raw []byte, frame mavcodec.Frame, _ mavcodec.Signature) (bool, [][]byte) {
		if mc, ok := frame.Message.(mavcodec.MissionCount); ok && mc.Count == 0 {
			count0Replies.Add(1)
			if len(savedSignedCount0) == 0 {
				savedSignedCount0 = append([]byte(nil), raw...)
			}
		}
		return false, nil
	})
	if dl0, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dl0.Count != 0 {
		t.Fatalf("signed empty DownloadMission = (%+v, %v)", dl0, err)
	}
	proxy.setOutFilter(nil)
	setRawInHook(nil)
	time.Sleep(60 * time.Millisecond)
	if got := count0Replies.Load(); got != 1 {
		t.Fatalf("network-duplicated signed #43 produced %d #44(0) replies from IngressNetworkSigned peer, want 1", got)
	}

	// 2. Upload Plan A (2 items), capture its signed #73(0), advance >= 256 packets, upload equal-length Plan B (2 items),
	//    and prove:
	//    (a) Replaying savedSignedCount0 across a 256-packet wrap before standalone DownloadMission or lost-#45 ClearMission
	//        is rejected by CheckInboundReplay / sig.Timestamp <= stepStartSigTs (never observing Count = 0)!
	//    (b) Replaying Plan A's signed #73(0) across a 256-packet wrap during Plan B's DownloadMission is rejected, returning exact Plan B!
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
	setRawInHook(func(raw []byte, frame mavcodec.Frame, _ mavcodec.Signature) (bool, [][]byte) {
		if it, ok := frame.Message.(mavcodec.MissionItemInt); ok && it.Seq == 0 && len(savedPlanAItem0) == 0 {
			savedPlanAItem0 = append([]byte(nil), raw...)
		}
		return false, nil
	})
	if dlA, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlA.Count != 2 {
		t.Fatalf("signed DownloadMission planA = (%+v, %v)", dlA, err)
	}
	setRawInHook(nil)

	if _, err := svc.UploadMission(ctx, MissionUploadRequest{SysID: 2, Items: planB}); err != nil {
		t.Fatalf("signed UploadMission planB: %v", err)
	}

	// Wait >= 256 signed telemetry frames.
	preWrap, _ := tracker.ActuationTarget(2)
	for time.Now().Before(time.Now().Add(4 * time.Second)) {
		if cur, ok := tracker.ActuationTarget(2); ok && cur.PacketOrder >= preWrap.PacketOrder+260 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Inject 256-wrapped savedSignedCount0 AND savedPlanAItem0 ahead of genuine replies during standalone DownloadMission:
	// both stale signed packets are dropped and DownloadMission returns exact Plan B!
	setRawInHook(func(_ []byte, frame mavcodec.Frame, _ mavcodec.Signature) (bool, [][]byte) {
		switch frame.Message.(type) {
		case mavcodec.MissionCount:
			return false, [][]byte{savedSignedCount0}
		case mavcodec.MissionItemInt:
			return false, [][]byte{savedPlanAItem0}
		}
		return false, nil
	})
	dlSignedB, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2})
	setRawInHook(nil)
	if err != nil || dlSignedB.Count != 2 || dlSignedB.Items[0].LatE7 != planB[0].LatE7 {
		t.Fatalf("signed DownloadMission with 256-wrapped replayed #44(0)/#73(0) = (%+v, %v), want planB", dlSignedB, err)
	}

	// Lost-#45 ClearMission with injected savedSignedCount0 + duplicate #47(ACCEPTED) MUST fail 504 (never falsely confirming clear!).
	var injectedSignedClearAck atomic.Int32
	proxy.setOutFilter(func(frame mavcodec.Frame, _ netip.AddrPort) (bool, []mavcodec.Frame) {
		if _, isClear := frame.Message.(mavcodec.MissionClearAll); isClear {
			return true, nil
		}
		return false, nil
	})
	setRawInHook(func(_ []byte, frame mavcodec.Frame, _ mavcodec.Signature) (bool, [][]byte) {
		if injectedSignedClearAck.CompareAndSwap(0, 1) {
			// Inject savedSignedCount0 while #45 is lost.
			return false, [][]byte{savedSignedCount0}
		}
		if _, isCount := frame.Message.(mavcodec.MissionCount); isCount {
			return true, [][]byte{savedSignedCount0}
		}
		return false, nil
	})
	_, lostSignedClearErr := svc.ClearMission(ctx, MissionClearRequest{SysID: 2})
	proxy.setOutFilter(nil)
	setRawInHook(nil)
	var lscCE *ControlError
	if !errors.As(lostSignedClearErr, &lscCE) || lscCE.Status != http.StatusGatewayTimeout || lscCE.Code != "mission_commit_unknown" {
		t.Fatalf("signed lost-#45 ClearMission with replayed #44(0) err = %v, want 504 mission_commit_unknown", lostSignedClearErr)
	}

	// 3. Unfenced unanswered signed #43 retry returns 504 mission_commit_unknown on the next DownloadMission,
	//    and once a newer signed request (#45 ClearMission -> verified #47) fences it, DownloadMission succeeds again!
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

	// Now ClearMission sends a newer signed #45 (T_fence > T_unanswered) and receives verified signed #47,
	// which fences the prior unanswered signed #43 so same-slot verification and subsequent DownloadMission succeed!
	if _, err := svc.ClearMission(ctx, MissionClearRequest{SysID: 2}); err != nil {
		t.Fatalf("signed ClearMission fencing prior unanswered #43 failed: %v", err)
	}
	if dlAfterFence, err := svc.DownloadMission(ctx, MissionDownloadRequest{SysID: 2}); err != nil || dlAfterFence.Count != 0 {
		t.Fatalf("signed DownloadMission after fence = (%+v, %v), want count=0", dlAfterFence, err)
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
