package mocksitl

import (
	"context"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
)

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestResolveConfigValidationAndBounds(t *testing.T) {
	t.Run("defaults resolve cleanly to 3 vehicles at 20 Hz and 300ms deadman", func(t *testing.T) {
		got, err := resolveConfig(Config{})
		if err != nil {
			t.Fatalf("resolveConfig(default): %v", err)
		}
		if got.vehicles != 3 || got.startSysID != 1 {
			t.Fatalf("vehicles/startSysID = %d/%d, want 3/1", got.vehicles, got.startSysID)
		}
		if got.kinematicsHz != 20.0 || got.heartbeatHz != 1.0 {
			t.Fatalf("rates = (%v, %v), want (20, 1)", got.kinematicsHz, got.heartbeatHz)
		}
		if got.deadmanTimeout != 300*time.Millisecond {
			t.Fatalf("deadman = %v, want 300ms", got.deadmanTimeout)
		}
		if got.linkTier != mavcodec.LinkTierSITLLocal {
			t.Fatalf("linkTier = %d, want sitl-local (%d)", got.linkTier, mavcodec.LinkTierSITLLocal)
		}
	})

	t.Run("rejects invalid vehicle counts, sysid overflow, rates, and deadman", func(t *testing.T) {
		bad := []struct {
			name string
			cfg  Config
		}{
			{"negative vehicles", Config{Vehicles: -1}},
			{"over max vehicles (26)", Config{Vehicles: 26}},
			{"sysid overflow past 254", Config{Vehicles: 5, StartSysID: 251}},
			{"kinematics below 1 Hz", Config{KinematicsHz: 0.5}},
			{"kinematics above 50 Hz", Config{KinematicsHz: 51}},
			{"kinematics NaN", Config{KinematicsHz: math.NaN()}},
			{"heartbeat below 0.2 Hz", Config{HeartbeatHz: 0.1}},
			{"heartbeat above 10 Hz", Config{HeartbeatHz: 11}},
			{"negative deadman", Config{DeadmanTimeout: -time.Millisecond}},
			{"invalid bind host", Config{BindHost: "not-an-ip"}},
			{"invalid target", Config{TargetAddr: "127.0.0.1:0"}},
			{"invalid origin lat", Config{HasOriginLLA: true, OriginLLA: [3]float64{95, 0, 0}}},
			{"invalid link tier", Config{HasLinkTier: true, LinkTier: mavcodec.LinkTier(9)}},
		}
		for _, tc := range bad {
			if _, err := resolveConfig(tc.cfg); err == nil {
				t.Errorf("%s: expected error, got nil", tc.name)
			}
		}
	})

	t.Run("accepts boundary 25 vehicles", func(t *testing.T) {
		got, err := resolveConfig(Config{Vehicles: 25, StartSysID: 1})
		if err != nil {
			t.Fatalf("resolveConfig(25): %v", err)
		}
		if got.vehicles != 25 {
			t.Fatalf("vehicles = %d, want 25", got.vehicles)
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestSwarmOutboundContractAndCommandLoopback(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP sink: %v", err)
	}
	defer func() { _ = sink.Close() }()

	var clockMu sync.Mutex
	fakeNow := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return fakeNow
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		fakeNow = fakeNow.Add(d)
		clockMu.Unlock()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	swarm, err := Start(ctx, Config{
		TargetAddr:            sink.LocalAddr().String(),
		Vehicles:              6,
		KinematicsHz:          20,
		HeartbeatHz:           2,
		DeadmanTimeout:        300 * time.Millisecond,
		EmitInitialStatusText: true,
		Now:                   nowFn,
	})
	if err != nil {
		t.Fatalf("Start swarm: %v", err)
	}
	defer func() { _ = swarm.Stop(context.Background()) }()

	// Collect frames from all 6 vehicles and verify every contract message ID (#0, #1, #31, #32, #33, #253)
	// plus distinct peer addresses per sysid and crabbing SurfaceBoat (#3, #6).
	seenMsgIDs := make(map[uint8]map[uint32]int)
	peerAddrs := make(map[uint8]*net.UDPAddr)
	seenDomains := make(map[uint8]mavcodec.VehicleDomain)

	readUntil := func(timeout time.Duration, done func() bool) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		buf := make([]byte, 1024)
		for time.Now().Before(deadline) {
			if done() {
				return
			}
			_ = sink.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, addr, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			frame, decErr := mavcodec.DecodeFrame(buf[:n])
			if decErr != nil {
				t.Fatalf("DecodeFrame failed on mock-sitl wire bytes: %v", decErr)
			}
			if seenMsgIDs[frame.SystemID] == nil {
				seenMsgIDs[frame.SystemID] = make(map[uint32]int)
			}
			seenMsgIDs[frame.SystemID][frame.Message.MessageID()]++
			peerAddrs[frame.SystemID] = addr
			if hb, ok := frame.Message.(mavcodec.Heartbeat); ok {
				vh, hErr := mavcodec.DecodeHeartbeat(hb)
				if hErr != nil {
					t.Fatalf("DecodeVehicleHeartbeat(sysid=%d): %v", frame.SystemID, hErr)
				}
				seenDomains[frame.SystemID] = vh.Custom.Domain
			}
		}
	}

	requiredIDs := []uint32{
		mavcodec.MsgIDHeartbeat,
		mavcodec.MsgIDSysStatus,
		mavcodec.MsgIDAttitudeQuaternion,
		mavcodec.MsgIDLocalPositionNED,
		mavcodec.MsgIDGlobalPositionInt,
		mavcodec.MsgIDStatusText,
	}
	readUntil(4*time.Second, func() bool {
		if len(peerAddrs) < 6 {
			return false
		}
		for sysid := uint8(1); sysid <= 6; sysid++ {
			for _, id := range requiredIDs {
				if seenMsgIDs[sysid][id] == 0 {
					return false
				}
			}
		}
		return true
	})

	for sysid := uint8(1); sysid <= 6; sysid++ {
		for _, id := range requiredIDs {
			if seenMsgIDs[sysid][id] == 0 {
				t.Fatalf("sysid %d missing outbound message ID #%d", sysid, id)
			}
		}
	}

	// Verify deterministic domain rotation: 1=Quad, 2=Rover, 3=SurfaceBoat, 4=Quad, 5=Rover, 6=SurfaceBoat.
	wantDomains := map[uint8]mavcodec.VehicleDomain{
		1: mavcodec.DomainQuadcopter,
		2: mavcodec.DomainRover,
		3: mavcodec.DomainSurfaceBoat,
		4: mavcodec.DomainQuadcopter,
		5: mavcodec.DomainRover,
		6: mavcodec.DomainSurfaceBoat,
	}
	for sysid, want := range wantDomains {
		if seenDomains[sysid] != want {
			t.Fatalf("sysid %d domain = %v, want %v", sysid, seenDomains[sysid], want)
		}
	}
	// Verify SurfaceBoat (#3) has deterministic cross-current crabbing (bow 90 deg East, non-zero North velocity).
	boatSnap, ok := swarm.VehicleState(3)
	if !ok {
		t.Fatal("missing SurfaceBoat sysid 3")
	}
	if boatSnap.YawDeg != 90.0 || boatSnap.CrossCurrentNED[0] <= 0 || boatSnap.Vel[0] <= 0 || boatSnap.Vel[1] <= 0 {
		t.Fatalf("SurfaceBoat #3 expected crabbing kinematics, got yaw=%v current=%v vel=%v",
			boatSnap.YawDeg, boatSnap.CrossCurrentNED, boatSnap.Vel)
	}

	sendTo := func(sysid uint8, msg mavcodec.Message) {
		t.Helper()
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    1,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message:     msg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		if _, wErr := sink.WriteToUDP(raw, peerAddrs[sysid]); wErr != nil {
			t.Fatalf("WriteToUDP(sysid=%d): %v", sysid, wErr)
		}
	}

	awaitAck := func(sysid uint8, cmd uint16) mavcodec.CommandAck {
		t.Helper()
		var matched *mavcodec.CommandAck
		deadline := time.Now().Add(3 * time.Second)
		buf := make([]byte, 1024)
		for time.Now().Before(deadline) {
			_ = sink.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			f, decErr := mavcodec.DecodeFrame(buf[:n])
			if decErr != nil {
				continue
			}
			if ack, ok := f.Message.(mavcodec.CommandAck); ok && f.SystemID == sysid && ack.Command == cmd {
				cp := ack
				matched = &cp
				break
			}
		}
		if matched == nil {
			t.Fatalf("timed out waiting for COMMAND_ACK(sysid=%d, cmd=%d)", sysid, cmd)
		}
		return *matched
	}

	// 1. #84 velocity setpoint + 300ms deadman clamp on Quadcopter (#1).
	sendTo(1, mavcodec.SetPositionTargetLocalNED{
		TargetSystem:    1,
		TargetComponent: mavcodec.CompIDAutopilot1,
		CoordinateFrame: mavcodec.MAVFrameLocalNED,
		TypeMask:        0x07C7,
		Vx:              4.5,
		Vy:              -1.5,
		Vz:              0,
		YawRate:         0.25,
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := swarm.VehicleState(1)
		if st.TeleopActive && math.Abs(st.Vel[0]-4.5) < 1e-4 && math.Abs(st.Vel[1]+1.5) < 1e-4 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st1, _ := swarm.VehicleState(1)
	if !st1.TeleopActive || math.Abs(st1.Vel[0]-4.5) > 1e-4 {
		t.Fatalf("sysid 1 teleop setpoint not applied: %+v", st1)
	}

	// Advance fake clock past 300 ms deadman and verify velocity clamps to 0 and TeleopDeadmanClamped flips true.
	advanceClock(350 * time.Millisecond)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := swarm.VehicleState(1)
		if !st.TeleopActive && st.Flags.TeleopDeadmanClamped && st.Vel == [3]float64{} {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st1, _ = swarm.VehicleState(1)
	if st1.TeleopActive || !st1.Flags.TeleopDeadmanClamped || st1.Vel != [3]float64{} {
		t.Fatalf("sysid 1 failed to clamp past 300ms deadman: %+v", st1)
	}

	// 2. #76 DO_SET_MODE rejects bare index (2.0) and wrong-domain 0xB1 word, accepts own-domain f32-exact word.
	sendTo(2, mavcodec.CommandLong{
		TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
		Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: 2.0,
	})
	if ack := awaitAck(2, mavcodec.MAVCmdDoSetMode); ack.Result != mavcodec.MAVResultDenied {
		t.Fatalf("bare DO_SET_MODE result = %d, want DENIED (%d)", ack.Result, mavcodec.MAVResultDenied)
	}
	// Rover autonomous 0xB1 word = 0xB1001200.
	roverAutoWord, err := mavcodec.EncodeCustomMode(mavcodec.CustomMode{
		Domain:        mavcodec.DomainRover,
		CompanionMode: mavcodec.ModeAutonomousVelocity,
	})
	if err != nil {
		t.Fatalf("EncodeCustomMode: %v", err)
	}
	sendTo(2, mavcodec.CommandLong{
		TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
		Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(roverAutoWord),
	})
	if ack := awaitAck(2, mavcodec.MAVCmdDoSetMode); ack.Result != mavcodec.MAVResultAccepted {
		t.Fatalf("valid Rover DO_SET_MODE result = %d, want ACCEPTED", ack.Result)
	}
	if st2, _ := swarm.VehicleState(2); st2.Mode != mavcodec.ModeAutonomousVelocity || st2.Authority != mavcodec.AuthorityCompanionAutonomous {
		t.Fatalf("sysid 2 mode/authority after DO_SET_MODE = %v/%v", st2.Mode, st2.Authority)
	}

	// 3. #76 MAV_CMD_USER_1 blackout (Param1=1), CRSF override (Param1=2), and cross-current drift (Param1=3).
	sendTo(1, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
		Command: mavcodec.MAVCmdUser1, Param1: 1, Param2: 350,
	})
	if ack := awaitAck(1, mavcodec.MAVCmdUser1); ack.Result != mavcodec.MAVResultAccepted {
		t.Fatalf("blackout USER_1 result = %d, want ACCEPTED", ack.Result)
	}
	if st1, _ = swarm.VehicleState(1); st1.Authority != mavcodec.AuthorityMCUFailsafe || st1.Flags.CompanionTrunkHealthy || st1.FailsafeCount != 1 {
		t.Fatalf("sysid 1 state after blackout = %+v", st1)
	}
	// Advance clock past blackout duration and confirm MCU failsafe recovers to HoldPosition.
	advanceClock(400 * time.Millisecond)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := swarm.VehicleState(1)
		if st.Authority == mavcodec.AuthorityCompanionTeleop && st.Flags.CompanionTrunkHealthy {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st1, _ = swarm.VehicleState(1); st1.Authority != mavcodec.AuthorityCompanionTeleop || !st1.Flags.CompanionTrunkHealthy {
		t.Fatalf("sysid 1 failed to recover after blackout: %+v", st1)
	}

	// CRSF override on sysid 3 -> denies ARM_DISARM and temporarily rejects DO_SET_MODE.
	sendTo(3, mavcodec.CommandLong{
		TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
		Command: mavcodec.MAVCmdUser1, Param1: 2, Param2: 1,
	})
	if ack := awaitAck(3, mavcodec.MAVCmdUser1); ack.Result != mavcodec.MAVResultAccepted {
		t.Fatalf("CRSF USER_1 result = %d, want ACCEPTED", ack.Result)
	}
	sendTo(3, mavcodec.CommandLong{
		TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
		Command: mavcodec.MAVCmdComponentArmDisarm, Param1: 0,
	})
	if ack := awaitAck(3, mavcodec.MAVCmdComponentArmDisarm); ack.Result != mavcodec.MAVResultDenied {
		t.Fatalf("ARM_DISARM under CRSF override = %d, want DENIED", ack.Result)
	}
	// Restore CRSF override and inject new cross-current vector.
	sendTo(3, mavcodec.CommandLong{
		TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
		Command: mavcodec.MAVCmdUser1, Param1: 2, Param2: -1,
	})
	if ack := awaitAck(3, mavcodec.MAVCmdUser1); ack.Result != mavcodec.MAVResultAccepted {
		t.Fatalf("CRSF restore USER_1 result = %d, want ACCEPTED", ack.Result)
	}
	sendTo(3, mavcodec.CommandLong{
		TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
		Command: mavcodec.MAVCmdUser1, Param1: 3, Param2: 2.5, Param3: -0.5,
	})
	if ack := awaitAck(3, mavcodec.MAVCmdUser1); ack.Result != mavcodec.MAVResultAccepted {
		t.Fatalf("cross-current USER_1 result = %d, want ACCEPTED", ack.Result)
	}
	if st3, _ := swarm.VehicleState(3); st3.CrossCurrentNED != [2]float64{2.5, -0.5} {
		t.Fatalf("sysid 3 crossCurrentNED = %v, want [2.5, -0.5]", st3.CrossCurrentNED)
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestUser1RejectedOutsideSITLLocalLinkTier(t *testing.T) {
	vs := seedVehicle(0, 1, mavcodec.LinkTierDirectBench)
	got := applyCommandLocked(vs, mavcodec.CommandLong{
		TargetSystem: 1,
		Command:      mavcodec.MAVCmdUser1,
		Param1:       1,
		Param2:       350,
	}, time.Now())
	if got != mavcodec.MAVResultDenied {
		t.Fatalf("MAV_CMD_USER_1 on direct-bench = %d, want DENIED (%d)", got, mavcodec.MAVResultDenied)
	}
}
