package mocksitl

import (
	"context"
	"math"
	"net"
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
func TestUpstreamBBStack327a2f15LiteralContractFixtures(t *testing.T) {
	// Independent literal wire/ACK fixtures pinned to boxbotix/bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b
	// (crates/bbnav/src/mavlink.rs:2725-2863, crates/bbnav/src/sitl.rs:149-181).
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	t.Run("targetsThisNode enforces both target_system and target_component", func(t *testing.T) {
		if !targetsThisNode(2, 2, 1) || !targetsThisNode(2, 0, 1) || !targetsThisNode(2, 2, 0) || !targetsThisNode(2, 0, 0) {
			t.Fatal("expected exact and broadcast (0) system/component targets to match")
		}
		if targetsThisNode(2, 3, 1) || targetsThisNode(2, 2, 2) || targetsThisNode(2, 2, 190) {
			t.Fatal("expected mismatched system or component targets to be ignored")
		}
	})

	t.Run("#84 velocity enforces type_mask 0x07C7, LOCAL/BODY_NED frame, target_component, and supervisory gate", func(t *testing.T) {
		s := &Swarm{}
		vs := seedVehicle(0, 1, mavcodec.LinkTierSITLLocal)
		vs.teleopControlled = true
		vs.cmdVel = [3]float64{}
		vs.vel = [3]float64{}

		ignoredCases := []struct {
			name string
			msg  mavcodec.SetPositionTargetLocalNED
		}{
			{"wrong type_mask 0x0000", mavcodec.SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED, TypeMask: 0x0000, Vx: 2.0}},
			{"wrong type_mask 0x0DF8", mavcodec.SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED, TypeMask: 0x0DF8, Vx: 2.0}},
			{"unsupported frame 0 (GLOBAL)", mavcodec.SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 1, CoordinateFrame: 0, TypeMask: 0x07C7, Vx: 2.0}},
			{"unsupported frame 9", mavcodec.SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 1, CoordinateFrame: 9, TypeMask: 0x07C7, Vx: 2.0}},
			{"wrong target_component 2", mavcodec.SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 2, CoordinateFrame: mavcodec.MAVFrameLocalNED, TypeMask: 0x07C7, Vx: 2.0}},
			{"NaN velocity", mavcodec.SetPositionTargetLocalNED{TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED, TypeMask: 0x07C7, Vx: float32(math.NaN())}},
		}
		for _, tc := range ignoredCases {
			wake := s.handleInboundFrameLocked(vs, mavcodec.Frame{SystemID: 255, ComponentID: 190, Message: tc.msg}, now)
			if wake || vs.teleopActive || vs.cmdVel != [3]float64{} || vs.vel != [3]float64{} {
				t.Fatalf("%s mutated state: wake=%v active=%v cmdVel=%v vel=%v", tc.name, wake, vs.teleopActive, vs.cmdVel, vs.vel)
			}
		}

		// Valid tiny non-zero velocity (1e-5 m/s) MUST arm deadman expiry (teleopActive=true).
		wake := s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask: 0x07C7, Vx: 1e-5,
			},
		}, now)
		if !wake || !vs.teleopActive || math.Abs(vs.cmdVel[0]-1e-5) > 1e-8 {
			t.Fatalf("tiny valid velocity failed to arm deadman: wake=%v active=%v cmdVel=%v", wake, vs.teleopActive, vs.cmdVel)
		}

		// Supervisory link tier ignores valid #84 frames.
		vsSup := seedVehicle(0, 1, mavcodec.LinkTierMeshSupervisory)
		vsSup.cmdVel = [3]float64{}
		if s.handleInboundFrameLocked(vsSup, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask: 0x07C7, Vx: 2.0,
			},
		}, now) || vsSup.teleopActive || vsSup.cmdVel != [3]float64{} {
			t.Fatal("mesh-supervisory link applied #84 velocity")
		}
	})

	t.Run("ARM_DISARM denied per bbstack#90 preserving armed state", func(t *testing.T) {
		vs := seedVehicle(0, 1, mavcodec.LinkTierSITLLocal)
		for _, p1 := range []float32{0.0, 1.0} {
			res, wake := applyCommandLocked(vs, mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: 1,
				Command: mavcodec.MAVCmdComponentArmDisarm, Param1: p1,
			}, now)
			if res != mavcodec.MAVResultDenied || wake || !vs.armed {
				t.Fatalf("ARM_DISARM(%v): res=%d wake=%v armed=%v, want DENIED/false/true", p1, res, wake, vs.armed)
			}
		}
	})

	t.Run("DO_SET_MODE enforces base_flags bit 0, literal 0xB1 word, and zeros stale motion", func(t *testing.T) {
		vs := seedVehicle(1, 2, mavcodec.LinkTierSITLLocal) // Rover sysid 2
		vs.teleopControlled = true
		vs.teleopActive = true
		vs.cmdVel = [3]float64{2.5, -1.0, 0}
		vs.yawRateDegS = 18.0
		recomputeEffectiveVelLocked(vs)

		// Literal Rover autonomous custom-mode word: 0xB1001200.
		const roverAutoWord uint32 = 0xB1001200
		// Literal Quadcopter autonomous word (wrong domain for Rover): 0xB1000200.
		const quadAutoWord uint32 = 0xB1000200
		// Literal Rover disarmed word: 0xB1001000.
		const roverDisarmedWord uint32 = 0xB1001000

		deniedCases := []struct {
			name string
			p1   float32
			p2   float32
		}{
			{"missing custom-mode base flag (param1=0)", 0, float32(roverAutoWord)},
			{"non-integral base flag (param1=1.5)", 1.5, float32(roverAutoWord)},
			{"overflow base flag (param1=256)", 256, float32(roverAutoWord)},
			{"bare index param2=2.0", 1, 2.0},
			{"wrong domain word 0xB1000200", 1, float32(quadAutoWord)},
			{"disarmed word 0xB1001000", 1, float32(roverDisarmedWord)},
			{"NaN param3", 1, float32(roverAutoWord)},
		}
		for _, tc := range deniedCases {
			cmd := mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1,
				Command: mavcodec.MAVCmdDoSetMode, Param1: tc.p1, Param2: tc.p2,
			}
			if tc.name == "NaN param3" {
				cmd.Param3 = float32(math.NaN())
			}
			res, _ := applyCommandLocked(vs, cmd, now)
			if res != mavcodec.MAVResultDenied || vs.mode != mavcodec.ModeTeleopVelocity || vs.cmdVel[0] != 2.5 || vs.yawRateDegS != 18.0 {
				t.Fatalf("%s: res=%d mode=%v cmdVel=%v yawRate=%v (should deny and preserve state)", tc.name, res, vs.mode, vs.cmdVel, vs.yawRateDegS)
			}
		}

		// Valid own-domain word with base_flags=1 (or 0x81 = armed|custom) succeeds AND clears stale motion.
		res, _ := applyCommandLocked(vs, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1,
			Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(roverAutoWord),
		}, now)
		if res != mavcodec.MAVResultAccepted {
			t.Fatalf("valid Rover DO_SET_MODE res = %d, want ACCEPTED", res)
		}
		if vs.mode != mavcodec.ModeAutonomousVelocity || vs.authority != mavcodec.AuthorityCompanionAutonomous {
			t.Fatalf("mode/auth = %v/%v, want autonomous", vs.mode, vs.authority)
		}
		if vs.teleopActive || vs.cmdVel != [3]float64{} || vs.yawRateDegS != 0 || vs.vel != [3]float64{} {
			t.Fatalf("mode switch retained stale motion: active=%v cmdVel=%v yawRate=%v vel=%v", vs.teleopActive, vs.cmdVel, vs.yawRateDegS, vs.vel)
		}
	})

	t.Run("MAV_CMD_USER_1 enforces positional bbstack@327a2f15 fault parameters", func(t *testing.T) {
		boat := seedVehicle(2, 3, mavcodec.LinkTierSITLLocal)
		rover := seedVehicle(1, 2, mavcodec.LinkTierSITLLocal)
		bench := seedVehicle(0, 1, mavcodec.LinkTierDirectBench)

		// Selector-style legacy bbops payload (param1=1, param2=350) MUST be DENIED upstream (param2=350 invalid switch).
		res, wake := applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 1, Param2: 350,
		}, now)
		if res != mavcodec.MAVResultDenied || wake || boat.failsafeCount != 0 || boat.authority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("legacy selector payload (1,350): res=%d wake=%v failsafes=%d auth=%v, want DENIED/unchanged",
				res, wake, boat.failsafeCount, boat.authority)
		}

		// Outside sitl-local MUST be DENIED.
		res, _ = applyCommandLocked(bench, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 350, Param2: -1, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultDenied || bench.failsafeCount != 0 {
			t.Fatalf("USER_1 on direct-bench: res=%d failsafes=%d, want DENIED/0", res, bench.failsafeCount)
		}

		// Invalid blackout duration (-5) and invalid arm switch (2.0) MUST be DENIED without partial mutation.
		res, _ = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: -5, Param2: 1, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultDenied || boat.authority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("negative blackout_ms mutated state: res=%d auth=%v", res, boat.authority)
		}
		res, _ = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 200, Param2: -1, Param5: 2.0,
		}, now)
		if res != mavcodec.MAVResultDenied || boat.failsafeCount != 0 {
			t.Fatalf("invalid param5=2.0 mutated failsafes: res=%d failsafes=%d", res, boat.failsafeCount)
		}

		// Valid positional blackout (350ms), unchanged switches (-1), drift [2.5, -0.5] on SurfaceBoat.
		res, wake = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 350, Param2: -1, Param3: 2.5, Param4: -0.5, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted || !wake || boat.authority != mavcodec.AuthorityMCUFailsafe ||
			boat.failsafeCount != 1 || boat.flags.CompanionTrunkHealthy || boat.crossCurrentNED != [2]float64{2.5, -0.5} {
			t.Fatalf("valid blackout+drift: res=%d wake=%v auth=%v failsafes=%d drift=%v",
				res, wake, boat.authority, boat.failsafeCount, boat.crossCurrentNED)
		}

		// Drift on Rover is a no-op (sitl.rs:179).
		res, _ = applyCommandLocked(rover, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param3: 3.0, Param4: 4.0, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted || rover.crossCurrentNED != [2]float64{0, 0} {
			t.Fatalf("rover drift should stay [0,0], got res=%d drift=%v", res, rover.crossCurrentNED)
		}

		// CRSF override on (param2=1) -> off (param2=0), and arm switch off (param5=0) -> on (param5=1).
		res, _ = applyCommandLocked(rover, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: 1, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted || rover.authority != mavcodec.AuthorityDirectCRSFOverride {
			t.Fatalf("CRSF on failed: res=%d auth=%v", res, rover.authority)
		}
		res, _ = applyCommandLocked(rover, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: 0, Param5: 0,
		}, now)
		if res != mavcodec.MAVResultAccepted || rover.authority != mavcodec.AuthorityCompanionTeleop || rover.armed {
			t.Fatalf("CRSF off + disarm failed: res=%d auth=%v armed=%v", res, rover.authority, rover.armed)
		}
		res, _ = applyCommandLocked(rover, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param5: 1,
		}, now)
		if res != mavcodec.MAVResultAccepted || !rover.armed {
			t.Fatalf("arm switch on failed: res=%d armed=%v", res, rover.armed)
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestIndependentHeartbeatDeadlinesAndNonDivisibleRates(t *testing.T) {
	t.Run("1 Hz kinematics with 10 Hz heartbeat and 300ms/200ms deadlines run independently", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		swarm, err := Start(ctx, Config{
			TargetAddr:     sink.LocalAddr().String(),
			Vehicles:       1,
			KinematicsHz:   1.0,  // 1000 ms kinematics period
			HeartbeatHz:    10.0, // 100 ms heartbeat period
			DeadmanTimeout: 200 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = swarm.Stop(context.Background()) }()

		// Capture peer address from initial burst.
		buf := make([]byte, 512)
		var peerAddr *net.UDPAddr
		_ = sink.SetReadDeadline(time.Now().Add(time.Second))
		for peerAddr == nil {
			n, addr, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				t.Fatalf("ReadFromUDP initial: %v", rErr)
			}
			if _, dErr := mavcodec.DecodeFrame(buf[:n]); dErr == nil {
				peerAddr = addr
			}
		}

		// Send tiny non-zero #84 velocity (1e-5 m/s) right after startup and verify deadman clamps
		// well before the 1000ms kinematics tick!
		send := func(msg mavcodec.Message) {
			t.Helper()
			raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
				Sequence: 1, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner, Message: msg,
			})
			if encErr != nil {
				t.Fatalf("EncodeFrame: %v", encErr)
			}
			if _, wErr := sink.WriteToUDP(raw, peerAddr); wErr != nil {
				t.Fatalf("WriteToUDP: %v", wErr)
			}
		}

		send(mavcodec.SetPositionTargetLocalNED{
			TargetSystem: 1, TargetComponent: 1,
			CoordinateFrame: mavcodec.MAVFrameLocalNED,
			TypeMask:        0x07C7,
			Vx:              1e-5,
		})
		waitStart := time.Now()
		clampedAt := time.Time{}
		for time.Since(waitStart) < 700*time.Millisecond {
			st, _ := swarm.VehicleState(1)
			if st.Flags.TeleopDeadmanClamped && !st.TeleopActive && st.CmdVel == [3]float64{} {
				clampedAt = time.Now()
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if clampedAt.IsZero() {
			t.Fatal("200ms deadman did not clamp within 700ms at 1 Hz kinematics")
		}

		// Trigger a 180ms blackout via positional USER_1 and verify recovery well ahead of 1000ms kinematics tick.
		send(mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 180, Param2: -1, Param5: -1,
		})
		blackoutStart := time.Now()
		sawFailsafe := false
		recovered := false
		for time.Since(blackoutStart) < 750*time.Millisecond {
			st, _ := swarm.VehicleState(1)
			if st.Authority == mavcodec.AuthorityMCUFailsafe {
				sawFailsafe = true
			} else if sawFailsafe && st.Authority == mavcodec.AuthorityCompanionTeleop && st.Flags.CompanionTrunkHealthy {
				recovered = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !sawFailsafe || !recovered {
			t.Fatalf("180ms blackout at 1 Hz kinematics: sawFailsafe=%v recovered=%v", sawFailsafe, recovered)
		}

		// Measure 1.05s window and verify 10 Hz heartbeat runs independently of 1 Hz kinematics.
		hbBefore := swarm.Stats().SentHeartbeats
		kinBefore := swarm.Stats().SentKinematics
		time.Sleep(1050 * time.Millisecond)
		hbDelta := swarm.Stats().SentHeartbeats - hbBefore
		kinDelta := swarm.Stats().SentKinematics - kinBefore
		if hbDelta < 8 {
			t.Fatalf("10 Hz heartbeat at 1 Hz kinematics emitted only %d heartbeats in 1.05s, want >= 8", hbDelta)
		}
		if kinDelta > 9 { // at 1 Hz, <= 2 ticks * 3 kinematic msgs = 6 (allow margin <= 9)
			t.Fatalf("1 Hz kinematics emitted %d kinematic frames in 1.05s, want <= 9", kinDelta)
		}
	})

	t.Run("non-divisible 7 Hz kinematics and 3 Hz heartbeat run at independent rates", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		swarm, err := Start(ctx, Config{
			TargetAddr:   sink.LocalAddr().String(),
			Vehicles:     1,
			KinematicsHz: 7.0,
			HeartbeatHz:  3.0,
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = swarm.Stop(context.Background()) }()

		hbBefore := swarm.Stats().SentHeartbeats
		sysBefore := swarm.Stats().SentSysStatus
		time.Sleep(1050 * time.Millisecond)
		hbDelta := swarm.Stats().SentHeartbeats - hbBefore
		sysDelta := swarm.Stats().SentSysStatus - sysBefore
		if hbDelta < 2 || hbDelta > 5 {
			t.Fatalf("3 Hz heartbeat delta in 1.05s = %d, want 2..5", hbDelta)
		}
		if sysDelta < 5 || sysDelta > 9 {
			t.Fatalf("7 Hz kinematics tick delta in 1.05s = %d, want 5..9", sysDelta)
		}
	})
}
