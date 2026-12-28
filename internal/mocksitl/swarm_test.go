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

		// Invalid blackout duration (-5, 0.5) and invalid CRSF/arm switches (0.5, 2.0) MUST be DENIED without partial mutation.
		res, _ = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: -5, Param2: 1, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultDenied || boat.authority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("negative blackout_ms mutated state: res=%d auth=%v", res, boat.authority)
		}
		res, _ = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 200, Param2: 0.5, Param5: 0,
		}, now)
		if res != mavcodec.MAVResultDenied || boat.failsafeCount != 0 || !boat.armed {
			t.Fatalf("invalid param2=0.5 mutated state: res=%d failsafes=%d armed=%v", res, boat.failsafeCount, boat.armed)
		}
		res, _ = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 200, Param2: -1, Param5: 2.0,
		}, now)
		if res != mavcodec.MAVResultDenied || boat.failsafeCount != 0 {
			t.Fatalf("invalid param5=2.0 mutated failsafes: res=%d failsafes=%d", res, boat.failsafeCount)
		}
		res, _ = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 200, Param2: 1, Param5: 0.5,
		}, now)
		if res != mavcodec.MAVResultDenied || boat.failsafeCount != 0 || boat.authority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("invalid param5=0.5 mutated state: res=%d failsafes=%d auth=%v", res, boat.failsafeCount, boat.authority)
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

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestZeroVelocityAndTeleopModeDeadmanExpiryAndSubTickMotion(t *testing.T) {
	t.Run("all-zero #84 setpoint and DO_SET_MODE(TeleopVelocity) both expire TeleopDeadmanClamped after silence", func(t *testing.T) {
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
			KinematicsHz:   1.0,
			HeartbeatHz:    1.0,
			DeadmanTimeout: 150 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = swarm.Stop(context.Background()) }()

		buf := make([]byte, 512)
		var peerAddr *net.UDPAddr
		_ = sink.SetReadDeadline(time.Now().Add(time.Second))
		for peerAddr == nil {
			n, addr, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				t.Fatalf("ReadFromUDP: %v", rErr)
			}
			if _, dErr := mavcodec.DecodeFrame(buf[:n]); dErr == nil {
				peerAddr = addr
			}
		}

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

		awaitHeartbeatClamped := func(want bool, label string) {
			t.Helper()
			deadline := time.Now().Add(900 * time.Millisecond)
			for time.Now().Before(deadline) {
				_ = sink.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
				n, _, rErr := sink.ReadFromUDP(buf)
				if rErr != nil {
					continue
				}
				f, dErr := mavcodec.DecodeFrame(buf[:n])
				if dErr != nil {
					continue
				}
				if hb, ok := f.Message.(mavcodec.Heartbeat); ok {
					vh, hErr := mavcodec.DecodeHeartbeat(hb)
					if hErr == nil && vh.Custom.HealthFlags.TeleopDeadmanClamped == want {
						return
					}
				}
			}
			t.Fatalf("%s: timed out waiting for HEARTBEAT TeleopDeadmanClamped=%v", label, want)
		}

		// 1. All-zero #84 velocity setpoint clears TeleopDeadmanClamped, then clamps after 150ms silence.
		send(mavcodec.SetPositionTargetLocalNED{
			TargetSystem: 1, TargetComponent: 1,
			CoordinateFrame: mavcodec.MAVFrameLocalNED,
			TypeMask:        0x07C7,
			Vx:              0, Vy: 0, Vz: 0, YawRate: 0,
		})
		awaitHeartbeatClamped(true, "all-zero #84 setpoint")

		// 2. DO_SET_MODE(TeleopVelocity, 0xB1000100) clears TeleopDeadmanClamped, then clamps after 150ms silence.
		const quadTeleopWord uint32 = 0xB1000100
		send(mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1,
			Command: mavcodec.MAVCmdDoSetMode,
			Param1:  1, Param2: float32(quadTeleopWord),
		})
		awaitHeartbeatClamped(false, "DO_SET_MODE(TeleopVelocity) immediate clear")
		awaitHeartbeatClamped(true, "DO_SET_MODE(TeleopVelocity) deadman expiry")

		// 3. Raw MAV_CMD_COMPONENT_ARM_DISARM (400) over UDP emits attributable #77 COMMAND_ACK
		//    with MAV_RESULT_DENIED from peerAddr/sysid=1 without mutating armed state.
		send(mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1,
			Command: mavcodec.MAVCmdComponentArmDisarm,
			Param1:  0,
		})
		sawDenied400 := false
		ackDeadline := time.Now().Add(900 * time.Millisecond)
		for time.Now().Before(ackDeadline) {
			_ = sink.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, from, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			if ack, ok := f.Message.(mavcodec.CommandAck); ok && ack.Command == mavcodec.MAVCmdComponentArmDisarm {
				if from.AddrPort() != peerAddr.AddrPort() ||
					f.SystemID != 1 ||
					f.ComponentID != mavcodec.CompIDAutopilot1 ||
					ack.Result != mavcodec.MAVResultDenied ||
					ack.TargetSystem != mavcodec.GCSSystemID ||
					ack.TargetComponent != mavcodec.CompIDMissionPlanner {
					t.Fatalf("unexpected raw 400 COMMAND_ACK from=%s sysid=%d comp=%d ack=%+v",
						from, f.SystemID, f.ComponentID, ack)
				}
				sawDenied400 = true
				break
			}
		}
		if !sawDenied400 {
			t.Fatal("timed out waiting for wire #77 COMMAND_ACK (MAV_RESULT_DENIED) on raw ARM_DISARM(400)")
		}
		if st, ok := swarm.VehicleState(1); !ok || !st.Armed {
			t.Fatalf("raw ARM_DISARM(400) mutated armed state: ok=%v st=%+v", ok, st)
		}
	})

	t.Run("sub-tick pulse wholly between ticks and pulse straddling a tick integrate exact displacement", func(t *testing.T) {
		t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()
		peer, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP peer: %v", err)
		}
		defer func() { _ = peer.Close() }()

		s := &Swarm{
			cfg: resolvedConfig{
				targetAddr:     sink.LocalAddr().(*net.UDPAddr),
				deadmanTimeout: 300 * time.Millisecond,
				originLLA:      [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM},
			},
			sysids:    []uint8{1},
			vehicles:  make(map[uint8]*simVehicle, 1),
			startedAt: t0,
		}
		vs := seedVehicle(0, 1, mavcodec.LinkTierSITLLocal)
		vs.conn = peer
		vs.teleopControlled = true
		vs.cmdVel = [3]float64{}
		vs.vel = [3]float64{}
		vs.ned = [3]float64{0, 0, -30}
		vs.lastMotionAt = t0
		s.vehicles[1] = vs

		// Case A: 1.0 m/s North pulse wholly between t=0s and t=1s ticks (t=0.1s..0.4s -> +0.30m).
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 1, TargetComponent: 1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        0x07C7,
				Vx:              1.0,
			},
		}, t0.Add(100*time.Millisecond))
		s.checkDeadlinesLocked(t0.Add(400 * time.Millisecond))
		s.advanceAllMotionLocked(t0.Add(1000 * time.Millisecond))
		if math.Abs(vs.ned[0]-0.30) > 1e-6 {
			t.Fatalf("between-tick 300ms pulse displacement = %.6f m, want 0.30 m", vs.ned[0])
		}

		// Case B: 1.0 m/s North pulse straddling the t=2.0s tick (t=1.85s..2.15s -> +0.30m more, total 0.60m).
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 1, TargetComponent: 1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        0x07C7,
				Vx:              1.0,
			},
		}, t0.Add(1850*time.Millisecond))
		// Tick at t=2.0s integrates 150ms (+0.15m -> 0.45m).
		s.checkDeadlinesLocked(t0.Add(2000 * time.Millisecond))
		s.advanceAllMotionLocked(t0.Add(2000 * time.Millisecond))
		if math.Abs(vs.ned[0]-0.45) > 1e-6 {
			t.Fatalf("mid-pulse tick displacement = %.6f m, want 0.45 m", vs.ned[0])
		}
		// Deadman expires at t=2.15s (+0.15m -> 0.60m), then tick at t=3.0s adds 0.0m.
		s.checkDeadlinesLocked(t0.Add(2150 * time.Millisecond))
		s.advanceAllMotionLocked(t0.Add(3000 * time.Millisecond))
		if math.Abs(vs.ned[0]-0.60) > 1e-6 {
			t.Fatalf("straddling-tick 300ms pulse total displacement = %.6f m, want 0.60 m", vs.ned[0])
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestSITLBridgeDiscoveryAndBidirectionalForwarding(t *testing.T) {
	bbopsSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP bbopsSink: %v", err)
	}
	defer func() { _ = bbopsSink.Close() }()

	sitlSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP sitlSink: %v", err)
	}
	defer func() { _ = sitlSink.Close() }()

	// Reject equal endpoints.
	if _, err := StartBridge(context.Background(), BridgeConfig{
		BBopsAddr: bbopsSink.LocalAddr().String(),
		SITLAddr:  bbopsSink.LocalAddr().String(),
	}); err == nil {
		t.Fatal("expected error when bbops and sitl addresses are identical")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	bridge, err := StartBridge(ctx, BridgeConfig{
		BBopsAddr:      bbopsSink.LocalAddr().String(),
		SITLAddr:       sitlSink.LocalAddr().String(),
		ProbeInterval:  50 * time.Millisecond,
		SilenceTimeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StartBridge: %v", err)
	}
	defer func() { _ = bridge.Stop(context.Background()) }()

	// 1. Passive SITL socket receives GCS #0 HEARTBEAT probe from Bridge's ephemeral socket.
	buf := make([]byte, 512)
	_ = sitlSink.SetReadDeadline(time.Now().Add(time.Second))
	n, bridgeAddr, err := sitlSink.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("sitlSink did not receive discovery probe: %v", err)
	}
	frame, err := mavcodec.DecodeFrame(buf[:n])
	if err != nil {
		t.Fatalf("DecodeFrame probe: %v", err)
	}
	if hb, ok := frame.Message.(mavcodec.Heartbeat); !ok || frame.SystemID != mavcodec.GCSSystemID || hb.Type != mavcodec.MAVTypeGCS {
		t.Fatalf("probe = %+v, want GCS #0 HEARTBEAT", frame)
	}

	// 2. SITL sends telemetry -> forwarded to bbopsSink from bridgeAddr; probes pause.
	payload := []byte("sitl-to-bbops-frame")
	if _, err := sitlSink.WriteToUDP(payload, bridgeAddr); err != nil {
		t.Fatalf("WriteToUDP sitl->bridge: %v", err)
	}
	_ = bbopsSink.SetReadDeadline(time.Now().Add(time.Second))
	rn, fromBridge, err := bbopsSink.ReadFromUDP(buf)
	if err != nil || string(buf[:rn]) != string(payload) {
		t.Fatalf("bbopsSink read = %q err=%v, want %q", string(buf[:rn]), err, string(payload))
	}

	// 3. bbops sends actuation -> forwarded to sitlSink.
	cmdBytes := []byte("bbops-to-sitl-cmd")
	if _, err := bbopsSink.WriteToUDP(cmdBytes, fromBridge); err != nil {
		t.Fatalf("WriteToUDP bbops->bridge: %v", err)
	}
	_ = sitlSink.SetReadDeadline(time.Now().Add(time.Second))
	cn, _, err := sitlSink.ReadFromUDP(buf)
	if err != nil || string(buf[:cn]) != string(cmdBytes) {
		t.Fatalf("sitlSink cmd read = %q err=%v, want %q", string(buf[:cn]), err, string(cmdBytes))
	}

	// 4. Discovery probes stay paused across multiple ProbeInterval ticks once SITL telemetry arrived.
	probesAfterLive := bridge.Stats().ProbesSent
	time.Sleep(130 * time.Millisecond)
	if got := bridge.Stats().ProbesSent; got != probesAfterLive {
		t.Fatalf("bridge emitted unexpected probes while SITL live: probes %d -> %d", probesAfterLive, got)
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestInboundEventReconcilesDeadlinesAndMotionBeforeInterpreting(t *testing.T) {
	newUnitSwarm := func(t *testing.T, base time.Time) (*Swarm, *simVehicle) {
		t.Helper()
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP sink: %v", err)
		}
		t.Cleanup(func() { _ = sink.Close() })
		txConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP tx: %v", err)
		}
		t.Cleanup(func() { _ = txConn.Close() })

		vs := seedVehicle(1, 2, mavcodec.LinkTierSITLLocal) // Rover: zero cross-current
		vs.conn = txConn
		vs.ned = [3]float64{0, 0, 0}
		vs.yawDeg = 0
		vs.teleopControlled = true
		vs.vel = [3]float64{}
		vs.lastMotionAt = base
		s := &Swarm{
			cfg: resolvedConfig{
				targetAddr:     sink.LocalAddr().(*net.UDPAddr),
				deadmanTimeout: 300 * time.Millisecond,
			},
			sysids:    []uint8{2},
			vehicles:  map[uint8]*simVehicle{2: vs},
			startedAt: base,
		}
		return s, vs
	}

	t.Run("LOCAL_NED inbound after deadman expiry clamps at 300ms without prior deadline timer", func(t *testing.T) {
		base := time.Unix(1_700_000_000, 0)
		s, vs := newUnitSwarm(t, base)

		// 1 m/s North pulse starting at t=0 (deadman expires at t=300ms).
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              1.0,
			},
		}, base)

		// Zero setpoint arrives at t=450ms BEFORE any external deadline handler ran.
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
			},
		}, base.Add(450*time.Millisecond))

		// Independent oracle: active window [0, 300ms] at 1.0 m/s = 0.300 m (NOT 0.450 m).
		if math.Abs(vs.ned[0]-0.300) > 1e-6 {
			t.Fatalf("post-expiry LOCAL_NED displacement = %.6f m, want 0.300000 m", vs.ned[0])
		}
	})

	t.Run("BODY_NED setpoint mid-turn and post-expiry rotates using yaw integrated to receipt time", func(t *testing.T) {
		base := time.Unix(1_700_000_000, 0)
		s, vs := newUnitSwarm(t, base)

		// Command 90 deg/s (pi/2 rad/s) turn at t=0, starting from yaw=0 deg.
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				YawRate:         float32(math.Pi / 2.0),
			},
		}, base)

		// At t=200ms (before any kinematics tick), send BODY_NED vx=1.0 m/s forward.
		// Independent oracle: yaw = 90 deg/s * 0.2 s = 18.0 deg; vN = cos(18 deg), vE = sin(18 deg) = 0.309017.
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameBodyNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              1.0,
			},
		}, base.Add(200*time.Millisecond))

		wantYaw := 18.0
		wantVN := math.Cos(wantYaw * math.Pi / 180.0)
		wantVE := math.Sin(wantYaw * math.Pi / 180.0)
		if math.Abs(vs.yawDeg-wantYaw) > 1e-4 {
			t.Fatalf("mid-turn yaw = %.6f deg, want %.6f deg", vs.yawDeg, wantYaw)
		}
		if math.Abs(vs.vel[0]-wantVN) > 1e-5 || math.Abs(vs.vel[1]-wantVE) > 1e-5 {
			t.Fatalf("mid-turn BODY_NED vel = (%.6f, %.6f), want (%.6f, %.6f)", vs.vel[0], vs.vel[1], wantVN, wantVE)
		}

		// Now test BODY_NED arriving AFTER deadman expiry (450ms after a 90 deg/s turn from yaw=0).
		// Yaw must clamp at 300ms -> 27.0 deg (NOT 40.5 deg).
		s2, vs2 := newUnitSwarm(t, base)
		s2.handleInboundFrameLocked(vs2, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				YawRate:         float32(math.Pi / 2.0),
			},
		}, base)
		s2.handleInboundFrameLocked(vs2, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameBodyNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              1.0,
			},
		}, base.Add(450*time.Millisecond))

		wantExpiredYaw := 27.0
		wantExpiredVE := math.Sin(wantExpiredYaw * math.Pi / 180.0)
		if math.Abs(vs2.yawDeg-wantExpiredYaw) > 1e-4 || math.Abs(vs2.vel[1]-wantExpiredVE) > 1e-5 {
			t.Fatalf("post-expiry BODY_NED yaw=%.6f vE=%.6f, want yaw=%.6f vE=%.6f", vs2.yawDeg, vs2.vel[1], wantExpiredYaw, wantExpiredVE)
		}
	})

	t.Run("hold, mode switch, fault/arm, and post-blackout inbound events reconcile deadlines and motion first", func(t *testing.T) {
		base := time.Unix(1_700_000_000, 0)
		autoWord, err := mavcodec.EncodeCustomMode(mavcodec.CustomMode{
			Domain:        mavcodec.DomainRover,
			CompanionMode: mavcodec.ModeAutonomousVelocity,
		})
		if err != nil {
			t.Fatalf("EncodeCustomMode: %v", err)
		}

		cases := []struct {
			name string
			cmd  mavcodec.CommandLong
		}{
			{
				name: "hold-position (NAV_LOITER_UNLIM)",
				cmd: mavcodec.CommandLong{
					TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
					Command: mavcodec.MAVCmdNavLoiterUnlim,
				},
			},
			{
				name: "mode switch (DO_SET_MODE autonomous)",
				cmd: mavcodec.CommandLong{
					TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
					Command: mavcodec.MAVCmdDoSetMode,
					Param1:  float32(mavcodec.ModeFlagCustomModeEnabled),
					Param2:  float32(autoWord),
				},
			},
			{
				name: "fault/arm switch (MAV_CMD_USER_1 disarm)",
				cmd: mavcodec.CommandLong{
					TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
					Command: mavcodec.MAVCmdUser1,
					Param1:  0, Param2: -1, Param5: 0,
				},
			},
		}

		for _, tc := range cases {
			s, vs := newUnitSwarm(t, base)
			s.handleInboundFrameLocked(vs, mavcodec.Frame{
				SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
				Message: mavcodec.SetPositionTargetLocalNED{
					TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
					CoordinateFrame: mavcodec.MAVFrameLocalNED,
					TypeMask:        PositionTargetVelocityYawRateMask,
					Vx:              1.0,
				},
			}, base)
			s.handleInboundFrameLocked(vs, mavcodec.Frame{
				SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
				Message: tc.cmd,
			}, base.Add(450*time.Millisecond))

			if math.Abs(vs.ned[0]-0.300) > 1e-6 {
				t.Errorf("%s: post-expiry displacement = %.6f m, want 0.300000 m", tc.name, vs.ned[0])
			}
			if vs.vel != [3]float64{} {
				t.Errorf("%s: vel after transition = %v, want zero", tc.name, vs.vel)
			}
		}

		// Mid-pulse disarm at 150ms integrates 0.150 m and 13.5 deg before stopping.
		sDis, vsDis := newUnitSwarm(t, base)
		sDis.handleInboundFrameLocked(vsDis, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              1.0, YawRate: float32(math.Pi / 2.0),
			},
		}, base)
		sDis.handleInboundFrameLocked(vsDis, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0,
			},
		}, base.Add(150*time.Millisecond))
		if math.Abs(vsDis.ned[0]-0.150) > 1e-6 || math.Abs(vsDis.yawDeg-13.5) > 1e-4 || vsDis.armed {
			t.Fatalf("mid-pulse disarm state: ned[0]=%.6f yaw=%.6f armed=%v, want 0.150 / 13.5 / false", vsDis.ned[0], vsDis.yawDeg, vsDis.armed)
		}

		// Post-blackout #84 arriving after blackout expiry (300ms > 250ms) reconciles failsafe first and accepts teleop.
		sBlk, vsBlk := newUnitSwarm(t, base)
		sBlk.handleInboundFrameLocked(vsBlk, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: -1, Param5: -1,
			},
		}, base)
		sBlk.handleInboundFrameLocked(vsBlk, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              2.0,
			},
		}, base.Add(300*time.Millisecond))
		if vsBlk.authority != mavcodec.AuthorityCompanionTeleop || math.Abs(vsBlk.cmdVel[0]-2.0) > 1e-6 {
			t.Fatalf("post-blackout #84 state: authority=%v cmdVel=%v, want companion-teleop / 2.0", vsBlk.authority, vsBlk.cmdVel)
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestSITLBridgeLoopbackBoundaryAndContextCancellation(t *testing.T) {
	t.Run("rejects non-loopback, wildcard, invalid-port, and family-mismatched addresses across all 3 roles without probing", func(t *testing.T) {
		localSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP localSink: %v", err)
		}
		defer func() { _ = localSink.Close() }()
		localOther, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP localOther: %v", err)
		}
		defer func() { _ = localOther.Close() }()

		validBBops := localOther.LocalAddr().String()
		validSITL := localSink.LocalAddr().String()

		badCases := []struct {
			name string
			cfg  BridgeConfig
		}{
			// BBopsAddr role
			{"bbops wildcard ipv4", BridgeConfig{BBopsAddr: "0.0.0.0:14550", SITLAddr: validSITL}},
			{"bbops wildcard ipv6", BridgeConfig{BBopsAddr: "[::]:14550", SITLAddr: validSITL}},
			{"bbops off-host ipv4", BridgeConfig{BBopsAddr: "192.0.2.10:14550", SITLAddr: validSITL}},
			{"bbops off-host ipv6", BridgeConfig{BBopsAddr: "[2001:db8::1]:14550", SITLAddr: validSITL}},
			{"bbops ipv4-mapped off-host", BridgeConfig{BBopsAddr: "[::ffff:192.0.2.10]:14550", SITLAddr: validSITL}},
			{"bbops zero port", BridgeConfig{BBopsAddr: "127.0.0.1:0", SITLAddr: validSITL}},
			// SITLAddr role
			{"sitl empty", BridgeConfig{BBopsAddr: validBBops, SITLAddr: ""}},
			{"sitl wildcard ipv4", BridgeConfig{BBopsAddr: validBBops, SITLAddr: "0.0.0.0:14551"}},
			{"sitl wildcard ipv6", BridgeConfig{BBopsAddr: validBBops, SITLAddr: "[::]:14551"}},
			{"sitl off-host ipv4", BridgeConfig{BBopsAddr: validBBops, SITLAddr: "192.0.2.11:14551"}},
			{"sitl off-host ipv6", BridgeConfig{BBopsAddr: validBBops, SITLAddr: "[2001:db8::2]:14551"}},
			{"sitl ipv4-mapped off-host", BridgeConfig{BBopsAddr: validBBops, SITLAddr: "[::ffff:192.0.2.11]:14551"}},
			{"sitl zero port", BridgeConfig{BBopsAddr: validBBops, SITLAddr: "127.0.0.1:0"}},
			// BindHost role
			{"bind wildcard ipv4", BridgeConfig{BBopsAddr: validBBops, SITLAddr: validSITL, BindHost: "0.0.0.0"}},
			{"bind wildcard ipv6", BridgeConfig{BBopsAddr: validBBops, SITLAddr: validSITL, BindHost: "::"}},
			{"bind off-host ipv4", BridgeConfig{BBopsAddr: validBBops, SITLAddr: validSITL, BindHost: "192.0.2.12"}},
			{"bind off-host ipv6", BridgeConfig{BBopsAddr: validBBops, SITLAddr: validSITL, BindHost: "2001:db8::3"}},
			{"bind ipv4-mapped off-host", BridgeConfig{BBopsAddr: validBBops, SITLAddr: validSITL, BindHost: "::ffff:192.0.2.12"}},
			{"bind invalid literal", BridgeConfig{BBopsAddr: validBBops, SITLAddr: validSITL, BindHost: "not-an-ip"}},
			// Family mismatch
			{"bind ipv6 loopback with ipv4 peers", BridgeConfig{BBopsAddr: validBBops, SITLAddr: validSITL, BindHost: "::1"}},
		}

		for _, tc := range badCases {
			b, startErr := StartBridge(context.Background(), tc.cfg)
			if startErr == nil {
				_ = b.Stop(context.Background())
				t.Errorf("%s: StartBridge succeeded unexpectedly", tc.name)
			}
		}

		// Confirm zero probes leaked to localSink from any rejected configuration.
		buf := make([]byte, 256)
		_ = localSink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
		if n, _, rErr := localSink.ReadFromUDP(buf); rErr == nil && n > 0 {
			t.Fatalf("rejected bridge configs sent %d unexpected bytes to sitl sink", n)
		}
	})

	t.Run("parent context cancellation alone closes socket, stops forwarding, releases port, and allows safe Stop", func(t *testing.T) {
		bbopsSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP bbopsSink: %v", err)
		}
		defer func() { _ = bbopsSink.Close() }()
		sitlSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP sitlSink: %v", err)
		}
		defer func() { _ = sitlSink.Close() }()

		// Already-canceled parent context fails closed without opening a socket.
		preCanceled, preCancel := context.WithCancel(context.Background())
		preCancel()
		if b, err := StartBridge(preCanceled, BridgeConfig{
			BBopsAddr: bbopsSink.LocalAddr().String(),
			SITLAddr:  sitlSink.LocalAddr().String(),
		}); err == nil {
			_ = b.Stop(context.Background())
			t.Fatal("StartBridge with already-canceled context succeeded, want error")
		}

		parentCtx, cancelParent := context.WithCancel(context.Background())
		bridge, err := StartBridge(parentCtx, BridgeConfig{
			BBopsAddr:      bbopsSink.LocalAddr().String(),
			SITLAddr:       sitlSink.LocalAddr().String(),
			ProbeInterval:  40 * time.Millisecond,
			SilenceTimeout: 500 * time.Millisecond,
		})
		if err != nil {
			t.Fatalf("StartBridge: %v", err)
		}
		localAddr := bridge.LocalAddr()

		// Confirm bridge is live and forwarding before cancellation.
		buf := make([]byte, 256)
		_ = sitlSink.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := sitlSink.ReadFromUDP(buf); err != nil {
			t.Fatalf("initial probe read failed: %v", err)
		}
		if _, err := sitlSink.WriteToUDP([]byte("before-cancel"), net.UDPAddrFromAddrPort(localAddr)); err != nil {
			t.Fatalf("WriteToUDP before cancel: %v", err)
		}
		_ = bbopsSink.SetReadDeadline(time.Now().Add(time.Second))
		if n, _, err := bbopsSink.ReadFromUDP(buf); err != nil || string(buf[:n]) != "before-cancel" {
			t.Fatalf("bbopsSink before cancel = %q err=%v", string(buf[:n]), err)
		}

		// Cancel parent context WITHOUT calling Stop().
		cancelParent()
		select {
		case <-bridge.doneCh:
		case <-time.After(2 * time.Second):
			t.Fatal("bridge did not finish workers after parent context cancellation")
		}

		// Local UDP port MUST be released immediately by cancellation alone.
		rebound, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(localAddr))
		if err != nil {
			t.Fatalf("bridge port %s remained bound after parent cancellation: %v", localAddr, err)
		}
		_ = rebound.Close()

		// Confirm forwarding stopped, worker-synchronized counter equals the single pre-cancel delivery,
		// and subsequent Stop() is safe and idempotent.
		_, _ = sitlSink.WriteToUDP([]byte("after-cancel"), net.UDPAddrFromAddrPort(localAddr))
		_ = bbopsSink.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
		if n, _, rErr := bbopsSink.ReadFromUDP(buf); rErr == nil && n > 0 {
			t.Fatalf("bridge forwarded %q after parent cancellation", string(buf[:n]))
		}
		if got := bridge.Stats().SITLToBBops; got != 1 {
			t.Fatalf("SITLToBBops after cancel and worker exit = %d, want 1", got)
		}
		if err := bridge.Stop(context.Background()); err != nil {
			t.Fatalf("Stop after parent cancellation returned error: %v", err)
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestDualTimerChronologicalOrderingPunctualVsBatched(t *testing.T) {
	// Reachable rover history with both blackout expiry and teleop deadman expiry pending:
	//   t=0ms:  MAV_CMD_USER_1(param1=blackoutMs, param2=1 [CRSF override], param5=-1)
	//   t=5ms:  MAV_CMD_USER_1(param1=0, param2=0 [release CRSF override], param5=-1)
	//   t=10ms: #84 LOCAL_NED vx=1.0 m/s, yawRate=pi/2 rad/s (90 deg/s) -> deadmanAt = 310ms
	// Independent hand-derived oracle at t=320ms:
	//   active commanded interval = [10ms, 310ms] = 0.300s -> ned[0] = 0.300 m, yaw = 27.0 deg.
	base := time.Unix(1_700_000_000, 0)
	const (
		deadmanMs = 300
		pulseAtMs = 10
		deadmanAt = pulseAtMs + deadmanMs // 310ms
		serviceAt = 320                   // 320ms
		wantDistM = 0.300
		wantYawD  = 27.0
	)

	buildScenario := func(t *testing.T, blackoutMs float32) (*Swarm, *simVehicle) {
		t.Helper()
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP sink: %v", err)
		}
		t.Cleanup(func() { _ = sink.Close() })
		txConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP tx: %v", err)
		}
		t.Cleanup(func() { _ = txConn.Close() })

		vs := seedVehicle(1, 2, mavcodec.LinkTierSITLLocal) // Rover: zero cross-current
		vs.conn = txConn
		vs.ned = [3]float64{0, 0, 0}
		vs.yawDeg = 0
		vs.teleopControlled = true
		vs.vel = [3]float64{}
		vs.lastMotionAt = base
		s := &Swarm{
			cfg: resolvedConfig{
				targetAddr:     sink.LocalAddr().(*net.UDPAddr),
				deadmanTimeout: deadmanMs * time.Millisecond,
			},
			sysids:    []uint8{2},
			vehicles:  map[uint8]*simVehicle{2: vs},
			startedAt: base,
		}

		// t=0ms: inject blackout + CRSF override
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  blackoutMs, Param2: 1.0, Param5: -1.0,
			},
		}, base)

		// t=5ms: release CRSF override while blackout timer remains pending
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: 0.0, Param5: -1.0,
			},
		}, base.Add(5*time.Millisecond))

		// t=10ms: 1.0 m/s North + 90 deg/s turn pulse (expires at 310ms)
		s.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              1.0,
				YawRate:         float32(math.Pi / 2.0),
			},
		}, base.Add(pulseAtMs*time.Millisecond))

		return s, vs
	}

	gcsHB := mavcodec.Frame{
		SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.Heartbeat{
			Type:           mavcodec.MAVTypeGCS,
			Autopilot:      mavcodec.AutopilotGeneric,
			SystemStatus:   mavcodec.MAVStateActive,
			MAVLinkVersion: mavcodec.MAVLinkVersionV2,
		},
	}

	orders := []struct {
		name       string
		blackoutMs int
	}{
		{"blackout_before_deadman (305ms < 310ms)", 305},
		{"blackout_equal_deadman (310ms == 310ms)", 310},
		{"blackout_after_deadman (315ms > 310ms)", 315},
	}

	callers := []struct {
		name     string
		dispatch func(s *Swarm, vs *simVehicle, at time.Time)
	}{
		{
			name: "timer_loop (checkDeadlinesLocked)",
			dispatch: func(s *Swarm, _ *simVehicle, at time.Time) {
				s.checkDeadlinesLocked(at)
			},
		},
		{
			name: "inbound_path (handleInboundFrameLocked heartbeat)",
			dispatch: func(s *Swarm, vs *simVehicle, at time.Time) {
				s.handleInboundFrameLocked(vs, gcsHB, at)
			},
		},
	}

	for _, ord := range orders {
		for _, caller := range callers {
			t.Run(ord.name+"/"+caller.name, func(t *testing.T) {
				// 1. Punctual servicing at each expiry timestamp in chronological order, then at 320ms.
				sPunc, vsPunc := buildScenario(t, float32(ord.blackoutMs))
				firstMs, secondMs := ord.blackoutMs, deadmanAt
				if secondMs < firstMs {
					firstMs, secondMs = secondMs, firstMs
				}
				caller.dispatch(sPunc, vsPunc, base.Add(time.Duration(firstMs)*time.Millisecond))
				if secondMs != firstMs {
					caller.dispatch(sPunc, vsPunc, base.Add(time.Duration(secondMs)*time.Millisecond))
				}
				caller.dispatch(sPunc, vsPunc, base.Add(serviceAt*time.Millisecond))

				// 2. Batched servicing: single dispatch at 320ms when both timers are already due.
				sBatch, vsBatch := buildScenario(t, float32(ord.blackoutMs))
				caller.dispatch(sBatch, vsBatch, base.Add(serviceAt*time.Millisecond))

				// Verify both punctual and batched match the independent 0.300 m / 27.0 deg oracle and each other.
				for label, vs := range map[string]*simVehicle{"punctual": vsPunc, "batched": vsBatch} {
					if math.Abs(vs.ned[0]-wantDistM) > 1e-6 {
						t.Fatalf("%s displacement = %.6f m, want %.6f m", label, vs.ned[0], wantDistM)
					}
					if math.Abs(vs.yawDeg-wantYawD) > 1e-4 {
						t.Fatalf("%s yaw = %.6f deg, want %.6f deg", label, vs.yawDeg, wantYawD)
					}
					if !vs.flags.CompanionTrunkHealthy || !vs.flags.TeleopDeadmanClamped {
						t.Fatalf("%s flags = %+v, want CompanionTrunkHealthy=true TeleopDeadmanClamped=true", label, vs.flags)
					}
					if !vs.blackoutUntil.IsZero() || vs.vel != [3]float64{} {
						t.Fatalf("%s post-expiry state: blackoutUntil=%v vel=%v, want zero", label, vs.blackoutUntil, vs.vel)
					}
				}
				if math.Abs(vsPunc.ned[0]-vsBatch.ned[0]) > 1e-9 || math.Abs(vsPunc.yawDeg-vsBatch.yawDeg) > 1e-9 {
					t.Fatalf("punctual (%v, %v) != batched (%v, %v)", vsPunc.ned[0], vsPunc.yawDeg, vsBatch.ned[0], vsBatch.yawDeg)
				}
			})
		}
	}
}
