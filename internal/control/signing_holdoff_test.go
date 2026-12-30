package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/uxsvocab"
)

type fakeSigningTargetSource struct {
	mu            sync.Mutex
	signingActive bool
	targets       map[uint8]mavlink.ActuationTarget
}

func newFakeSigningTargetSource(signingActive bool) *fakeSigningTargetSource {
	return &fakeSigningTargetSource{
		signingActive: signingActive,
		targets:       make(map[uint8]mavlink.ActuationTarget),
	}
}

func (f *fakeSigningTargetSource) set(t mavlink.ActuationTarget) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.targets[t.SysID] = t
}

func (f *fakeSigningTargetSource) ActuationTarget(sysid uint8) (mavlink.ActuationTarget, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.targets[sysid]
	return t, ok
}

func (f *fakeSigningTargetSource) SigningActive() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.signingActive
}

func (f *fakeSigningTargetSource) ActuationTargets() []mavlink.ActuationTarget {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]mavlink.ActuationTarget, 0, len(f.targets))
	for _, t := range f.targets {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b mavlink.ActuationTarget) int {
		return int(a.SysID) - int(b.SysID)
	})
	return out
}

// spec: uxs-control / Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
func TestSigningHoldoffClockSyncAndImmediateEligibleStops(t *testing.T) {
	baseTime := time.Date(2026, time.December, 16, 18, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	now := baseTime
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	setNow := func(next time.Time) {
		clockMu.Lock()
		now = next
		clockMu.Unlock()
	}

	targets := newFakeSigningTargetSource(true)
	sender := &fakeFrameSender{}
	store := newFakeCommandStore()

	svc, err := NewService(Options{
		Org:      "boxbotix",
		Platform: "bbops",
		Targets:  targets,
		Sender:   sender,
		Store:    store,
		Now:      nowFn,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	peer := netip.MustParseAddrPort("127.0.0.1:14551")

	// Pre-admission: GET /control/status still reports signing_active=true with empty vehicles.
	preStatus := svc.Status(nil)
	if !preStatus.SigningActive || preStatus.HoldoffMs != 5000 || len(preStatus.Vehicles) != 0 {
		t.Fatalf("pre-admission Status = %+v, want signing_active=true holdoff_ms=5000 vehicles=[]", preStatus)
	}

	baseTarget := mavlink.ActuationTarget{
		SysID:           1,
		EntityID:        "boxbotix.bbops.robotics.uxs.vehicle.1",
		PeerAddr:        peer,
		Domain:          uxsvocab.DomainRover,
		Armed:           true,
		HasAttitude:     true,
		SigningActive:   true,
		ClockSyncLocked: true,
		LinkConnectedAt: baseTime,
		Authority:       uxsvocab.AuthorityCompanionTeleop,
		CompanionMode:   uxsvocab.ModeTeleopVelocity,
		LinkTier:        uxsvocab.LinkTierDirectBench,
	}
	targets.set(baseTarget)

	// Non-sitl-local (direct-bench) arm and disarm MUST fail closed with 403 sitl_only_action naming "Use RC hardware arm switch" and zero packets.
	for _, action := range []string{ActionArm, ActionDisarm} {
		_, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: action})
		var ce *ControlError
		if !errors.As(err, &ce) || ce.Status != http.StatusForbidden || ce.Code != "sitl_only_action" {
			t.Fatalf("direct-bench %s err=%v, want 403 sitl_only_action", action, err)
		}
	}
	if len(sender.snapshot()) != 0 {
		t.Fatalf("direct-bench arm/disarm transmitted %d packets, want 0", len(sender.snapshot()))
	}

	baseTarget.LinkTier = uxsvocab.LinkTierSITLLocal
	targets.set(baseTarget)

	// At t = 0 and t = 4999 ms on sitl-local: start/mode commands and non-zero #84 MUST fail with 409 signing_holdoff_active and zero packets.
	for _, offset := range []time.Duration{0, 4999 * time.Millisecond} {
		setNow(baseTime.Add(offset))
		for _, action := range []string{ActionArm, ActionModeTeleop, ActionModeAutonomous, ActionMissionStart, ActionMissionContinue, ActionMissionSetCurrent} {
			req := CommandRequest{SysID: 1, Action: action}
			if action == ActionMissionSetCurrent {
				req.Param1 = 0
				req.hasParam1 = true
			}
			_, err := svc.SubmitCommand(context.Background(), req)
			var ce *ControlError
			if !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != "signing_holdoff_active" {
				t.Fatalf("offset=%v action=%s err=%v, want 409 signing_holdoff_active", offset, action, err)
			}
		}
		if _, err := svc.UploadMission(context.Background(), MissionUploadRequest{
			SysID: 1,
			Items: []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 0}},
		}); !errors.As(err, new(*ControlError)) {
			t.Fatalf("offset=%v UploadMission err=%v, want 409 signing_holdoff_active", offset, err)
		}
		if _, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 1}); !errors.As(err, new(*ControlError)) {
			t.Fatalf("offset=%v DownloadMission err=%v, want 409 signing_holdoff_active", offset, err)
		}
		if _, err := svc.ClearMission(context.Background(), MissionClearRequest{SysID: 1}); !errors.As(err, new(*ControlError)) {
			t.Fatalf("offset=%v ClearMission err=%v, want 409 signing_holdoff_active", offset, err)
		}
		for _, req := range []TeleopRequest{
			{SysID: 1, Frame: FrameLocalNED, Vx: 1.0, Engage: true},
			{SysID: 1, Frame: FrameLocalNED, Vy: -0.5, Engage: true},
			{SysID: 1, Frame: FrameLocalNED, Vz: 0.2, Engage: true},
			{SysID: 1, Frame: FrameLocalNED, YawRate: 0.4, Engage: true},
		} {
			_, err := svc.SubmitTeleop(context.Background(), req)
			var ce *ControlError
			if !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != "signing_holdoff_active" {
				t.Fatalf("offset=%v non-zero teleop %+v err=%v, want 409 signing_holdoff_active", offset, req, err)
			}
		}
	}
	if len(sender.snapshot()) != 0 {
		t.Fatalf("refused warmup actions transmitted %d packets, want 0", len(sender.snapshot()))
	}

	// Explicit Stop with NO active lease during warmup MUST complete locally with zero packets.
	setNow(baseTime.Add(100 * time.Millisecond))
	noLeaseRes, err := svc.SubmitTeleop(context.Background(), TeleopRequest{
		SysID: 1, Frame: FrameLocalNED, Stop: true,
	})
	if err != nil || noLeaseRes.LeaseActive {
		t.Fatalf("no-lease Stop = (%+v, %v), want LeaseActive=false, nil", noLeaseRes, err)
	}
	if len(sender.snapshot()) != 0 {
		t.Fatalf("no-lease Stop transmitted %d packets, want 0", len(sender.snapshot()))
	}

	// Eligible hold-position and disarm MUST transmit immediately at t = 100 ms even with clock_sync_locked == false.
	unlockedTarget := baseTarget
	unlockedTarget.ClockSyncLocked = false
	targets.set(unlockedTarget)

	if _, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionHoldPosition}); err != nil {
		t.Fatalf("immediate HoldPosition during warmup+unlocked failed: %v", err)
	}
	if _, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionDisarm}); err != nil {
		t.Fatalf("immediate Disarm during warmup+unlocked failed: %v", err)
	}
	if _, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionMissionPause}); err != nil {
		t.Fatalf("immediate MissionPause during warmup+unlocked failed: %v", err)
	}
	if got := sender.countByMsgID(mavcodec.MsgIDCommandLong); got != 3 {
		t.Fatalf("sent #76 commands = %d, want 3 (hold-position + disarm + mission-pause)", got)
	}

	// Existing authority preemption MUST still block hold-position, disarm, and mission-pause on direct-crsf-override.
	preempted := unlockedTarget
	preempted.Authority = uxsvocab.AuthorityDirectCRSFOverride
	targets.set(preempted)
	for _, action := range []string{ActionHoldPosition, ActionDisarm, ActionMissionPause} {
		_, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: action})
		var ce *ControlError
		if !errors.As(err, &ce) || ce.Code != "authority_preempted" {
			t.Fatalf("preempted %s err = %v, want authority_preempted", action, err)
		}
	}

	// At exact 5 s boundary with clock_sync_locked == false: start/mode/non-zero #84 fail with 409 clock_sync_unlocked and zero new packets.
	setNow(baseTime.Add(5 * time.Second))
	targets.set(unlockedTarget)
	beforeUnlockedSent := len(sender.snapshot())
	for _, action := range []string{ActionArm, ActionModeTeleop, ActionModeAutonomous, ActionMissionStart, ActionMissionContinue, ActionMissionSetCurrent} {
		req := CommandRequest{SysID: 1, Action: action}
		if action == ActionMissionSetCurrent {
			req.Param1 = 0
			req.hasParam1 = true
		}
		_, err := svc.SubmitCommand(context.Background(), req)
		var ce *ControlError
		if !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != "clock_sync_unlocked" {
			t.Fatalf("5s unlocked %s err = %v, want 409 clock_sync_unlocked", action, err)
		}
	}
	for _, fn := range []func() error{
		func() error {
			_, err := svc.UploadMission(context.Background(), MissionUploadRequest{
				SysID: 1, Items: []MissionWaypoint{{LatE7: 377749000, LonE7: -1224194000, AltM: 0}},
			})
			return err
		},
		func() error {
			_, err := svc.DownloadMission(context.Background(), MissionDownloadRequest{SysID: 1})
			return err
		},
		func() error {
			_, err := svc.ClearMission(context.Background(), MissionClearRequest{SysID: 1})
			return err
		},
	} {
		var ce *ControlError
		if err := fn(); !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != "clock_sync_unlocked" {
			t.Fatalf("5s unlocked /control/mission/* err = %v, want 409 clock_sync_unlocked", err)
		}
	}
	if _, err := svc.SubmitTeleop(context.Background(), TeleopRequest{
		SysID: 1, Frame: FrameLocalNED, Vx: 1.5, Engage: true,
	}); err == nil {
		t.Fatal("expected non-zero #84 to fail while clock_sync_locked == false")
	}
	if len(sender.snapshot()) != beforeUnlockedSent {
		t.Fatalf("clock_sync_unlocked refusals emitted extra UDP packets")
	}

	// At exact 5 s boundary with clock_sync_locked == true: start/mode and non-zero #84 succeed!
	targets.set(baseTarget)
	if _, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionModeTeleop}); err != nil {
		t.Fatalf("post-5s locked mode-teleop failed: %v", err)
	}
	if _, err := svc.SubmitTeleop(context.Background(), TeleopRequest{
		SysID: 1, Session: "sess-1", Seq: 1, Frame: FrameLocalNED, Vx: 1.2, Engage: true,
	}); err != nil {
		t.Fatalf("post-5s locked non-zero #84 failed: %v", err)
	}

	// While lease is active, if clock_sync_locked drops to false, an explicit Stop releasing the eligible lease
	// MUST immediately transmit a zero-velocity #84 release frame!
	targets.set(unlockedTarget)
	beforeRelease84 := sender.countByMsgID(mavcodec.MsgIDSetPositionTargetLocalNED)
	stopRes, err := svc.SubmitTeleop(context.Background(), TeleopRequest{
		SysID: 1, Session: "sess-1", Seq: 2, Frame: FrameLocalNED, Stop: true,
	})
	if err != nil || stopRes.LeaseActive {
		t.Fatalf("eligible lease-release Stop while clock unlocked = (%+v, %v)", stopRes, err)
	}
	if got := sender.countByMsgID(mavcodec.MsgIDSetPositionTargetLocalNED); got != beforeRelease84+1 {
		t.Fatalf("eligible lease-release Stop #84 count = %d, want %d", got, beforeRelease84+1)
	}
	lastRec := sender.snapshot()[len(sender.snapshot())-1]
	zeroMsg, ok := lastRec.frame.Message.(mavcodec.SetPositionTargetLocalNED)
	if !ok || zeroMsg.Vx != 0 || zeroMsg.Vy != 0 || zeroMsg.Vz != 0 || zeroMsg.YawRate != 0 {
		t.Fatalf("expected zero-velocity #84 release frame, got %+v", lastRec.frame.Message)
	}

	// Unsigned link MUST remain completely unaffected (no 5s delay, no clock_sync_locked gate).
	unsignedTargets := newFakeSigningTargetSource(false)
	unsignedTarget := baseTarget
	unsignedTarget.SigningActive = false
	unsignedTarget.ClockSyncLocked = false
	unsignedTarget.LinkConnectedAt = baseTime.Add(5 * time.Second) // 0 ms elapsed
	unsignedTargets.set(unsignedTarget)
	unsignedSvc, err := NewService(Options{
		Org: "boxbotix", Platform: "bbops", Targets: unsignedTargets, Sender: &fakeFrameSender{}, Store: newFakeCommandStore(), Now: nowFn,
	})
	if err != nil {
		t.Fatalf("NewService(unsigned): %v", err)
	}
	if _, err := unsignedSvc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionArm}); err != nil {
		t.Fatalf("unsigned link arm at 0ms failed: %v", err)
	}
}

// spec: uxs-control / Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
func TestServeStatusCeilingRoundingAndValidation(t *testing.T) {
	baseTime := time.Date(2026, time.December, 16, 18, 0, 0, 0, time.UTC)
	now := baseTime.Add(4999*time.Millisecond + 500*time.Microsecond) // 0.5 ms left -> rounds UP to 1 ms!

	targets := newFakeSigningTargetSource(true)
	targets.set(mavlink.ActuationTarget{
		SysID:           2,
		PeerAddr:        netip.MustParseAddrPort("127.0.0.1:14552"),
		SigningActive:   true,
		ClockSyncLocked: true,
		LinkConnectedAt: baseTime,
	})
	svc, err := NewService(Options{
		Org: "boxbotix", Platform: "bbops", Targets: targets, Sender: &fakeFrameSender{}, Store: newFakeCommandStore(),
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Ceiling check: 0.5 ms remaining MUST report 1 ms (never prematurely 0 ms).
	rec := httptest.NewRecorder()
	svc.ServeStatus(rec, httptest.NewRequest(http.MethodGet, "/control/status?sysid=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /control/status?sysid=2 status = %d", rec.Code)
	}
	var env Envelope[StatusResult]
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || !env.OK || env.Result == nil {
		t.Fatalf("decode /control/status: err=%v body=%s", err, rec.Body.String())
	}
	if len(env.Result.Vehicles) != 1 || env.Result.Vehicles[0].HoldoffRemainingMs != 1 {
		t.Fatalf("expected 1 ms remaining at 4999.5 ms, got %+v", env.Result)
	}

	// Invalid sysid returns 400 invalid_sysid.
	badRec := httptest.NewRecorder()
	svc.ServeStatus(badRec, httptest.NewRequest(http.MethodGet, "/control/status?sysid=255", nil))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("GET /control/status?sysid=255 status = %d, want 400", badRec.Code)
	}
}

// spec: uxs-control / Signing 5-second post-connect and link-restoration holdoff and clock_sync_locked actuation gate
func TestSigningHoldoffMonotonicClockImmunityAndTelemetryRestoreClockLock(t *testing.T) {
	monoBase := time.Date(2026, time.December, 16, 18, 0, 0, 0, time.UTC)
	wallNow := monoBase
	monoNow := monoBase.Add(1 * time.Second) // Fixed at 1s elapsed -> 4000ms remaining!

	targets := newFakeSigningTargetSource(true)
	targets.set(mavlink.ActuationTarget{
		SysID:           1,
		EntityID:        "boxbotix.bbops.robotics.uxs.vehicle.1",
		Domain:          uxsvocab.DomainRover,
		PeerAddr:        netip.MustParseAddrPort("127.0.0.1:14550"),
		Armed:           true,
		SigningActive:   true,
		ClockSyncLocked: true,
		LinkConnectedAt: monoBase,
		Authority:       uxsvocab.AuthorityCompanionTeleop,
		CompanionMode:   uxsvocab.ModeHoldPosition,
		LinkTier:        uxsvocab.LinkTierSITLLocal,
	})
	sender := &fakeFrameSender{}
	svc, err := NewService(Options{
		Org:      "boxbotix",
		Platform: "bbops",
		Targets:  targets,
		Sender:   sender,
		Store:    newFakeCommandStore(),
		Now:      func() time.Time { return wallNow },
		MonoNow:  func() time.Time { return monoNow },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Jump wall clock forward +60s and backward -60s while monotonic elapsed stays fixed at 1s:
	// GET /control/status and all motion paths MUST remain gated at 4000ms remaining!
	for _, jumpedWall := range []time.Time{monoBase.Add(60 * time.Second), monoBase.Add(-60 * time.Second)} {
		wallNow = jumpedWall
		st := svc.Status(nil)
		if len(st.Vehicles) != 1 || st.Vehicles[0].HoldoffRemainingMs != 4000 {
			t.Fatalf("wall=%v: HoldoffRemainingMs = %+v, want 4000", jumpedWall, st.Vehicles)
		}
		for _, action := range []string{ActionArm, ActionModeTeleop, ActionModeAutonomous} {
			_, cmdErr := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: action})
			var ce *ControlError
			if !errors.As(cmdErr, &ce) || ce.Status != http.StatusConflict || ce.Code != "signing_holdoff_active" {
				t.Fatalf("wall=%v action=%s err=%v, want 409 signing_holdoff_active", jumpedWall, action, cmdErr)
			}
		}
		_, teleopErr := svc.SubmitTeleop(context.Background(), TeleopRequest{
			SysID: 1, Session: "wall-jump", Seq: 1, Frame: FrameLocalNED, Vx: 1.0, Engage: true,
		})
		var ce *ControlError
		if !errors.As(teleopErr, &ce) || ce.Status != http.StatusConflict || ce.Code != "signing_holdoff_active" {
			t.Fatalf("wall=%v nonzero teleop err=%v, want 409 signing_holdoff_active", jumpedWall, teleopErr)
		}
		if len(sender.snapshot()) != 0 {
			t.Fatalf("wall=%v: gated commands emitted %d UDP frames, want 0", jumpedWall, len(sender.snapshot()))
		}
	}

	// Advance monotonic clock past 5s (even with wall clock still -60s behind): holdoff clears!
	monoNow = monoBase.Add(5 * time.Second)
	if st := svc.Status(nil); len(st.Vehicles) != 1 || st.Vehicles[0].HoldoffRemainingMs != 0 {
		t.Fatalf("after 5s monotonic elapsed: status = %+v, want 0 ms remaining", st.Vehicles)
	}
	if _, err := svc.SubmitTeleop(context.Background(), TeleopRequest{
		SysID: 1, Session: "post-mono", Seq: 1, Frame: FrameLocalNED, Vx: 1.0, Engage: true,
	}); err != nil {
		t.Fatalf("post-5s monotonic nonzero teleop failed: %v", err)
	}

	// Telemetry-restored link without confirmed current-link heartbeat reports ClockSyncLocked=false:
	// mode commands MUST fail with 409 clock_sync_unlocked, HoldPosition stays immediate, and sitl-local
	// arm/disarm require a confirmed current-link sitl-local heartbeat (403 sitl_only_action while unconfirmed;
	// once current-link heartbeat is confirmed with ClockSyncLocked=false, Arm fails 409 clock_sync_unlocked and Disarm stays immediate).
	targets.set(mavlink.ActuationTarget{
		SysID:                    1,
		EntityID:                 "boxbotix.bbops.robotics.uxs.vehicle.1",
		Domain:                   uxsvocab.DomainRover,
		PeerAddr:                 netip.MustParseAddrPort("127.0.0.1:14550"),
		Armed:                    true,
		SigningActive:            true,
		ClockSyncLocked:          false,
		CurrentLinkHbUnconfirmed: true,
		LinkConnectedAt:          monoBase,
		Authority:                uxsvocab.AuthorityCompanionTeleop,
		CompanionMode:            uxsvocab.ModeHoldPosition,
		LinkTier:                 uxsvocab.LinkTierSITLLocal,
	})
	if st := svc.Status(nil); len(st.Vehicles) != 1 || st.Vehicles[0].ClockSyncLocked {
		t.Fatalf("telemetry-restored status = %+v, want ClockSyncLocked=false", st.Vehicles)
	}
	for _, action := range []string{ActionModeTeleop, ActionModeAutonomous} {
		_, cmdErr := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: action})
		var ce *ControlError
		if !errors.As(cmdErr, &ce) || ce.Status != http.StatusConflict || ce.Code != "clock_sync_unlocked" {
			t.Fatalf("telemetry-restored action=%s err=%v, want 409 clock_sync_unlocked", action, cmdErr)
		}
	}
	for _, action := range []string{ActionArm, ActionDisarm} {
		_, cmdErr := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: action})
		var ce *ControlError
		if !errors.As(cmdErr, &ce) || ce.Status != http.StatusForbidden || ce.Code != "sitl_only_action" {
			t.Fatalf("unconfirmed-hb sitl-local action=%s err=%v, want 403 sitl_only_action", action, cmdErr)
		}
	}
	if _, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionHoldPosition}); err != nil {
		t.Fatalf("telemetry-restored hold-position failed: %v", err)
	}
	targets.set(mavlink.ActuationTarget{
		SysID:                    1,
		EntityID:                 "boxbotix.bbops.robotics.uxs.vehicle.1",
		Domain:                   uxsvocab.DomainRover,
		PeerAddr:                 netip.MustParseAddrPort("127.0.0.1:14550"),
		Armed:                    true,
		SigningActive:            true,
		ClockSyncLocked:          false,
		CurrentLinkHbUnconfirmed: false,
		LinkConnectedAt:          monoBase,
		Authority:                uxsvocab.AuthorityCompanionTeleop,
		CompanionMode:            uxsvocab.ModeHoldPosition,
		LinkTier:                 uxsvocab.LinkTierSITLLocal,
	})
	if _, cmdErr := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionArm}); cmdErr == nil {
		t.Fatal("expected sitl-local Arm with ClockSyncLocked=false to fail")
	} else {
		var ce *ControlError
		if !errors.As(cmdErr, &ce) || ce.Status != http.StatusConflict || ce.Code != "clock_sync_unlocked" {
			t.Fatalf("confirmed-hb unlocked sitl-local Arm err=%v, want 409 clock_sync_unlocked", cmdErr)
		}
	}
	if _, err := svc.SubmitCommand(context.Background(), CommandRequest{SysID: 1, Action: ActionDisarm}); err != nil {
		t.Fatalf("confirmed-hb unlocked sitl-local disarm failed: %v", err)
	}
}
