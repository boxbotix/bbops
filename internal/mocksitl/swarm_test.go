package mocksitl

import (
	"context"
	"math"
	"math/rand"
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
		vs.authority = mavcodec.AuthorityCompanionTeleop
		vs.mode = mavcodec.ModeTeleopVelocity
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
		vsSup.authority = mavcodec.AuthorityCompanionTeleop
		vsSup.mode = mavcodec.ModeTeleopVelocity
		vsSup.cmdVel = [3]float64{}
		vsSup.vel = [3]float64{}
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
		vs.authority = mavcodec.AuthorityCompanionTeleop
		vs.mode = mavcodec.ModeTeleopVelocity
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
		if vs.teleopActive || vs.cmdVel != [3]float64{} || vs.yawRateDegS != 0 || math.Hypot(vs.vel[0], vs.vel[1]) < 1.5 {
			t.Fatalf("mode switch retained stale teleop or failed to restore cruise vel: active=%v cmdVel=%v yawRate=%v vel=%v", vs.teleopActive, vs.cmdVel, vs.yawRateDegS, vs.vel)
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
		if res != mavcodec.MAVResultDenied || wake || boat.failsafeCount != 0 || boat.authority != mavcodec.AuthorityCompanionAutonomous {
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

		// Invalid blackout durations (-5, 0.5, 350.25, 16_777_218) and invalid CRSF/arm switches (0.5, 2.0) MUST be DENIED without partial mutation.
		for _, badDur := range []float32{-5, 0.5, 350.25, 16_777_218} {
			res, wake = applyCommandLocked(boat, mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
				Param1: badDur, Param2: 1, Param5: -1,
			}, now)
			if res != mavcodec.MAVResultDenied || wake || boat.authority != mavcodec.AuthorityCompanionAutonomous ||
				boat.failsafeCount != 0 || !boat.blackoutUntil.IsZero() {
				t.Fatalf("invalid blackout_ms=%v mutated state: res=%d wake=%v auth=%v failsafes=%d until=%v",
					badDur, res, wake, boat.authority, boat.failsafeCount, boat.blackoutUntil)
			}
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
		if res != mavcodec.MAVResultDenied || boat.failsafeCount != 0 || boat.authority != mavcodec.AuthorityCompanionAutonomous {
			t.Fatalf("invalid param5=0.5 mutated state: res=%d failsafes=%d auth=%v", res, boat.failsafeCount, boat.authority)
		}

		// Zero blackout_ms (Param1=0) with untouched switches leaves trunk health and authority unchanged.
		res, wake = applyCommandLocked(boat, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param3: 1.8, Param4: 0, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted || wake || boat.authority != mavcodec.AuthorityCompanionAutonomous ||
			!boat.flags.CompanionTrunkHealthy || boat.failsafeCount != 0 || !boat.blackoutUntil.IsZero() {
			t.Fatalf("zero blackout_ms unexpectedly triggered failsafe: res=%d wake=%v auth=%v healthy=%v failsafes=%d",
				res, wake, boat.authority, boat.flags.CompanionTrunkHealthy, boat.failsafeCount)
		}

		// Both exact blackout boundary endpoints (1 ms and 16,777,216 ms) with untouched switches enter P4 on entry
		// and recover to CompanionTeleop + HoldPosition strictly at their exact deadlines.
		boundarySwarm := &Swarm{
			cfg:       resolvedConfig{deadmanTimeout: DefaultDeadmanTimeout},
			sysids:    []uint8{1},
			vehicles:  make(map[uint8]*simVehicle, 1),
			startedAt: now,
		}
		for idx, durMs := range []uint32{1, 16_777_216} {
			quad := seedVehicle(0, 1, mavcodec.LinkTierSITLLocal)
			quad.lastMotionAt = now
			boundarySwarm.vehicles[1] = quad

			bRes, bWake := applyCommandLocked(quad, mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
				Param1: float32(durMs), Param2: -1, Param5: -1,
			}, now)
			wantUntil := now.Add(time.Duration(durMs) * time.Millisecond)
			if bRes != mavcodec.MAVResultAccepted || !bWake ||
				quad.authority != mavcodec.AuthorityMCUFailsafe ||
				quad.mode != mavcodec.ModeHoldPosition ||
				quad.flags.CompanionTrunkHealthy ||
				!quad.flags.TeleopDeadmanClamped ||
				quad.failsafeCount != 1 ||
				!quad.blackoutUntil.Equal(wantUntil) {
				t.Fatalf("boundary blackout[%d] (%d ms) entry failed: res=%d wake=%v auth=%v mode=%v healthy=%v clamped=%v failsafes=%d until=%v",
					idx, durMs, bRes, bWake, quad.authority, quad.mode, quad.flags.CompanionTrunkHealthy, quad.flags.TeleopDeadmanClamped, quad.failsafeCount, quad.blackoutUntil)
			}
			// 1 ns before exact deadline: remains in P4 MCUFailsafe.
			boundarySwarm.checkDeadlinesLocked(wantUntil.Add(-time.Nanosecond))
			if quad.authority != mavcodec.AuthorityMCUFailsafe || quad.flags.CompanionTrunkHealthy || quad.blackoutUntil.IsZero() {
				t.Fatalf("boundary blackout[%d] (%d ms) expired 1ns early: auth=%v healthy=%v until=%v",
					idx, durMs, quad.authority, quad.flags.CompanionTrunkHealthy, quad.blackoutUntil)
			}
			// At exact deadline: recovers to CompanionTeleop + stationary HoldPosition + CompanionTrunkHealthy=true.
			boundarySwarm.checkDeadlinesLocked(wantUntil)
			if quad.authority != mavcodec.AuthorityCompanionTeleop ||
				quad.mode != mavcodec.ModeHoldPosition ||
				!quad.flags.CompanionTrunkHealthy ||
				!quad.blackoutUntil.IsZero() ||
				quad.vel != ([3]float64{}) {
				t.Fatalf("boundary blackout[%d] (%d ms) failed exact recovery at %v: auth=%v mode=%v healthy=%v until=%v vel=%v",
					idx, durMs, wantUntil, quad.authority, quad.mode, quad.flags.CompanionTrunkHealthy, quad.blackoutUntil, quad.vel)
			}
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

		// Transition from default CompanionAutonomous boot into CompanionTeleop via Hold Position before #84 intake.
		send(mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1,
			Command: mavcodec.MAVCmdNavLoiterUnlim,
		})
		holdWait := time.Now()
		for time.Since(holdWait) < 500*time.Millisecond {
			if st, ok := swarm.VehicleState(1); ok && st.Authority == mavcodec.AuthorityCompanionTeleop {
				break
			}
			time.Sleep(10 * time.Millisecond)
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

		// Enter CompanionTeleop via Hold Position first, then verify all-zero #84 velocity transitions
		// ModeHoldPosition -> ModeTeleopVelocity with immediate HEARTBEAT and clamps after 150ms silence.
		send(mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1,
			Command: mavcodec.MAVCmdNavLoiterUnlim,
		})
		holdWait := time.Now()
		for time.Since(holdWait) < 500*time.Millisecond {
			if st, ok := swarm.VehicleState(1); ok && st.Authority == mavcodec.AuthorityCompanionTeleop && st.Mode == mavcodec.ModeHoldPosition {
				break
			}
			time.Sleep(10 * time.Millisecond)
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
		vs.authority = mavcodec.AuthorityCompanionTeleop
		vs.mode = mavcodec.ModeTeleopVelocity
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
		vs.authority = mavcodec.AuthorityCompanionTeleop
		vs.mode = mavcodec.ModeTeleopVelocity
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
			if vs.cmdVel != [3]float64{} {
				t.Errorf("%s: cmdVel after transition = %v, want zero", tc.name, vs.cmdVel)
			}
			if tc.cmd.Command == mavcodec.MAVCmdDoSetMode {
				if math.Hypot(vs.vel[0], vs.vel[1]) < 1.5 {
					t.Errorf("%s: autonomous cruise vel = %v, want active Rover cruise", tc.name, vs.vel)
				}
			} else if vs.vel != [3]float64{} {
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
		vs.authority = mavcodec.AuthorityCompanionTeleop
		vs.mode = mavcodec.ModeTeleopVelocity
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

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestAutonomousBootHoldStationarityOnEveryEntryAndReanchoredOrbitResumption(t *testing.T) {
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	newConnectedPeer := func(t *testing.T, index int, sysid uint8) (*Swarm, *simVehicle, *net.UDPConn) {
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

		vs := seedVehicle(index, sysid, mavcodec.LinkTierSITLLocal)
		vs.conn = txConn
		vs.lastMotionAt = base
		s := &Swarm{
			cfg: resolvedConfig{
				targetAddr:     sink.LocalAddr().(*net.UDPAddr),
				deadmanTimeout: 300 * time.Millisecond,
				originLLA:      [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM},
			},
			sysids:    []uint8{sysid},
			vehicles:  map[uint8]*simVehicle{sysid: vs},
			startedAt: base,
		}
		return s, vs, sink
	}

	t.Run("all three domains boot armed in CompanionAutonomous without tick-1 position jump and ignore unauthorized #84", func(t *testing.T) {
		for idx, wantDomain := range []mavcodec.VehicleDomain{
			mavcodec.DomainQuadcopter,
			mavcodec.DomainRover,
			mavcodec.DomainSurfaceBoat,
		} {
			sysid := uint8(idx + 1)
			s, vs, _ := newConnectedPeer(t, idx, sysid)
			if !vs.armed || vs.domain != wantDomain || vs.mode != mavcodec.ModeAutonomousVelocity || vs.authority != mavcodec.AuthorityCompanionAutonomous {
				t.Fatalf("seedVehicle(%d): armed=%v domain=%v mode=%v auth=%v", idx, vs.armed, vs.domain, vs.mode, vs.authority)
			}
			bootNED := vs.ned
			// Unauthorized #84 while in CompanionAutonomous must be ignored with zero wake or mutation.
			if wake := s.handleInboundFrameLocked(vs, mavcodec.Frame{
				SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
				Message: mavcodec.SetPositionTargetLocalNED{
					TargetSystem: sysid, TargetComponent: mavcodec.CompIDAutopilot1,
					CoordinateFrame: mavcodec.MAVFrameLocalNED,
					TypeMask:        PositionTargetVelocityYawRateMask,
					Vx:              9.0, Vy: -9.0,
				},
			}, base); wake || vs.mode != mavcodec.ModeAutonomousVelocity || vs.authority != mavcodec.AuthorityCompanionAutonomous || vs.cmdVel != [3]float64{} {
				t.Fatalf("domain %v accepted #84 in CompanionAutonomous: wake=%v mode=%v auth=%v cmdVel=%v",
					wantDomain, wake, vs.mode, vs.authority, vs.cmdVel)
			}
			// First 50ms tick advances smoothly (< 0.35 m), never jumping 15..18 m to unanchored homeNED.
			advanceVehicleMotionLocked(vs, base.Add(50*time.Millisecond))
			stepM := math.Hypot(vs.ned[0]-bootNED[0], vs.ned[1]-bootNED[1])
			if stepM <= 0.01 || stepM > 0.35 {
				t.Fatalf("domain %v first 50ms orbit step = %.6f m (boot=%v -> %v), want smooth (0.01..0.35 m)",
					wantDomain, stepM, bootNED, vs.ned)
			}
		}
	})

	t.Run("blackout with nonzero drift plus DO_SET_MODE(Teleop) during P4 recovers to stationary Hold with zero vel and retained drift", func(t *testing.T) {
		s, boat, _ := newConnectedPeer(t, 2, 3) // SurfaceBoat #3
		const boatTeleopWord uint32 = 0xB1002100
		const boatAutoWord uint32 = 0xB1002200

		// t=0ms: 300ms blackout with commanded drift [2.25, -0.75].
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  300, Param2: -1, Param3: 2.25, Param4: -0.75, Param5: -1,
			},
		}, base)
		if boat.authority != mavcodec.AuthorityMCUFailsafe || boat.mode != mavcodec.ModeHoldPosition || boat.vel != [3]float64{} {
			t.Fatalf("boat at P4 entry: auth=%v mode=%v vel=%v", boat.authority, boat.mode, boat.vel)
		}

		// t=100ms (during P4): direct wire DO_SET_MODE(ModeTeleopVelocity) arrives.
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatTeleopWord),
			},
		}, base.Add(100*time.Millisecond))
		if boat.authority != mavcodec.AuthorityMCUFailsafe || boat.mode != mavcodec.ModeTeleopVelocity {
			t.Fatalf("boat during P4 DO_SET_MODE: auth=%v mode=%v, want AuthorityMCUFailsafe / ModeTeleopVelocity",
				boat.authority, boat.mode)
		}
		if boat.vel != [3]float64{2.25, -0.75, 0} {
			t.Fatalf("boat vel during P4 ModeTeleopVelocity = %v, want active drift [2.25 -0.75 0]", boat.vel)
		}
		nedAt100ms := boat.ned

		// t=200ms (still inside P4 before 300ms expiry): boat actively drifts by [0.225, -0.075, 0].
		s.advanceAllMotionLocked(base.Add(200 * time.Millisecond))
		if math.Abs(boat.ned[0]-(nedAt100ms[0]+0.225)) > 1e-6 || math.Abs(boat.ned[1]-(nedAt100ms[1]-0.075)) > 1e-6 {
			t.Fatalf("boat P4 pre-expiry drift at 200ms = %v (from %v), want [+0.225, -0.075] offset", boat.ned, nedAt100ms)
		}

		// t=300ms: blackout expires into AuthorityCompanionTeleop + ModeHoldPosition after integrating full 200ms P4 drift.
		s.checkDeadlinesLocked(base.Add(300 * time.Millisecond))
		if math.Abs(boat.ned[0]-(nedAt100ms[0]+0.45)) > 1e-6 || math.Abs(boat.ned[1]-(nedAt100ms[1]-0.15)) > 1e-6 {
			t.Fatalf("boat NED at 300ms P4 expiry = %v (from %v), want [+0.45, -0.15] offset", boat.ned, nedAt100ms)
		}
		if boat.authority != mavcodec.AuthorityCompanionTeleop || boat.mode != mavcodec.ModeHoldPosition {
			t.Fatalf("boat at P4 expiry: auth=%v mode=%v, want CompanionTeleop / ModeHoldPosition", boat.authority, boat.mode)
		}
		if boat.vel != [3]float64{} || boat.hasTeleopRx || boat.teleopActive {
			t.Fatalf("boat at P4 expiry leaked motion: vel=%v hasTeleopRx=%v teleopActive=%v",
				boat.vel, boat.hasTeleopRx, boat.teleopActive)
		}
		nedAtExpiry := boat.ned

		// t=800ms: subsequent kinematics tick MUST keep NED unchanged and velocity zero while retaining configured drift [2.25, -0.75].
		s.checkDeadlinesLocked(base.Add(800 * time.Millisecond))
		s.advanceAllMotionLocked(base.Add(800 * time.Millisecond))
		if boat.ned != nedAtExpiry || boat.vel != [3]float64{} {
			t.Fatalf("boat moved in post-expiry Hold: ned %v -> %v, vel=%v", nedAtExpiry, boat.ned, boat.vel)
		}
		if boat.crossCurrentNED != [2]float64{2.25, -0.75} {
			t.Fatalf("boat lost configured drift across Hold: got %v, want [2.25 -0.75]", boat.crossCurrentNED)
		}

		// Switching back to Teleop Mode re-applies retained [2.25, -0.75] drift; switching to Auto Mode applies surge [0, 3.2] + [2.25, -0.75].
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatTeleopWord),
			},
		}, base.Add(900*time.Millisecond))
		if math.Abs(boat.vel[0]-2.25) > 1e-6 || math.Abs(boat.vel[1]+0.75) > 1e-6 {
			t.Fatalf("boat Teleop vel after Hold = %v, want [2.25 -0.75 0]", boat.vel)
		}
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatAutoWord),
			},
		}, base.Add(1000*time.Millisecond))
		if math.Abs(boat.vel[0]-2.25) > 1e-6 || math.Abs(boat.vel[1]-2.45) > 1e-5 {
			t.Fatalf("boat Auto vel after Hold = %v, want [2.25 2.45 0]", boat.vel)
		}
	})

	t.Run("DO_SET_MODE(Hold) and CRSF-on with nonzero current stop autonomous and teleop motion cleanly while retaining current", func(t *testing.T) {
		s, boat, _ := newConnectedPeer(t, 2, 3) // SurfaceBoat #3 (startup current [0.5, 0])
		const boatTeleopWord uint32 = 0xB1002100
		const boatAutoWord uint32 = 0xB1002200
		const boatHoldWord uint32 = 0xB1002300

		// 1a. Cruising boat with startup current [0.5, 0] receives DO_SET_MODE(ModeHoldPosition).
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatHoldWord),
			},
		}, base.Add(100*time.Millisecond))
		if boat.mode != mavcodec.ModeHoldPosition || boat.authority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("DO_SET_MODE(Hold) from Auto: mode=%v auth=%v, want ModeHoldPosition / AuthorityCompanionTeleop",
				boat.mode, boat.authority)
		}
		if boat.vel != [3]float64{} || boat.crossCurrentNED != [2]float64{0.5, 0.0} {
			t.Fatalf("DO_SET_MODE(Hold) from Auto: vel=%v current=%v, want [0 0 0] and [0.5 0]",
				boat.vel, boat.crossCurrentNED)
		}
		autoHeldNED := boat.ned
		s.checkDeadlinesLocked(base.Add(600 * time.Millisecond))
		s.advanceAllMotionLocked(base.Add(600 * time.Millisecond))
		if boat.ned != autoHeldNED || boat.vel != [3]float64{} {
			t.Fatalf("boat drifted after DO_SET_MODE(Hold) from Auto: ned %v -> %v, vel=%v",
				autoHeldNED, boat.ned, boat.vel)
		}

		// 1b. Active #84 teleop + yaw rate + nonzero current [2.25, -0.75] stopped by DO_SET_MODE(ModeHoldPosition).
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 2.25, Param4: -0.75, Param5: -1,
			},
		}, base.Add(650*time.Millisecond))
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              3.5, Vy: 1.25, YawRate: 0.5,
			},
		}, base.Add(700*time.Millisecond))
		if boat.mode != mavcodec.ModeTeleopVelocity || boat.vel != [3]float64{5.75, 0.5, 0} || !boat.teleopActive || !boat.hasTeleopRx {
			t.Fatalf("boat active teleop setup: mode=%v vel=%v teleopActive=%v hasTeleopRx=%v",
				boat.mode, boat.vel, boat.teleopActive, boat.hasTeleopRx)
		}
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatHoldWord),
			},
		}, base.Add(800*time.Millisecond))
		if boat.mode != mavcodec.ModeHoldPosition || boat.authority != mavcodec.AuthorityCompanionTeleop ||
			boat.vel != [3]float64{} || boat.cmdVel != [3]float64{} || boat.yawRateDegS != 0 ||
			boat.teleopActive || boat.hasTeleopRx || boat.crossCurrentNED != [2]float64{2.25, -0.75} {
			t.Fatalf("DO_SET_MODE(Hold) from Teleop: mode=%v auth=%v vel=%v cmdVel=%v yawRate=%v active=%v rx=%v current=%v",
				boat.mode, boat.authority, boat.vel, boat.cmdVel, boat.yawRateDegS, boat.teleopActive, boat.hasTeleopRx, boat.crossCurrentNED)
		}
		teleopHeldNED := boat.ned
		teleopHeldYaw := boat.yawDeg
		s.checkDeadlinesLocked(base.Add(1300 * time.Millisecond))
		s.advanceAllMotionLocked(base.Add(1300 * time.Millisecond))
		if boat.ned != teleopHeldNED || boat.yawDeg != teleopHeldYaw || boat.vel != [3]float64{} {
			t.Fatalf("boat moved after DO_SET_MODE(Hold) from Teleop: ned %v -> %v, yaw %v -> %v, vel=%v",
				teleopHeldNED, boat.ned, teleopHeldYaw, boat.yawDeg, boat.vel)
		}

		// 2. Moving boat (active #84 teleop and Auto cruise) stopped by MAVCmdUser1 CRSF-on (Param2=1) with nonzero current [2.25, -0.75].
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatTeleopWord),
			},
		}, base.Add(1350*time.Millisecond))
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              4.0, Vy: -1.25, YawRate: 0.25,
			},
		}, base.Add(1400*time.Millisecond))
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: 1, Param3: 2.25, Param4: -0.75, Param5: -1,
			},
		}, base.Add(1500*time.Millisecond))
		if boat.authority != mavcodec.AuthorityDirectCRSFOverride || boat.mode != mavcodec.ModeHoldPosition ||
			!boat.flags.TeleopDeadmanClamped || boat.vel != [3]float64{} || boat.cmdVel != [3]float64{} ||
			boat.teleopActive || boat.hasTeleopRx || boat.crossCurrentNED != [2]float64{2.25, -0.75} {
			t.Fatalf("CRSF-on state: auth=%v mode=%v clamped=%v vel=%v cmdVel=%v active=%v rx=%v current=%v",
				boat.authority, boat.mode, boat.flags.TeleopDeadmanClamped, boat.vel, boat.cmdVel, boat.teleopActive, boat.hasTeleopRx, boat.crossCurrentNED)
		}
		crsfHeldNED := boat.ned
		s.checkDeadlinesLocked(base.Add(2000 * time.Millisecond))
		s.advanceAllMotionLocked(base.Add(2000 * time.Millisecond))
		if boat.ned != crsfHeldNED || boat.vel != [3]float64{} || boat.crossCurrentNED != [2]float64{2.25, -0.75} {
			t.Fatalf("boat moved during CRSF-on Hold: ned %v -> %v, vel=%v, current=%v",
				crsfHeldNED, boat.ned, boat.vel, boat.crossCurrentNED)
		}
		// DO_SET_MODE(Hold) during P1 preserves AuthorityDirectCRSFOverride and stationary Hold; CRSF release restores drift in Teleop/Auto.
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatHoldWord),
			},
		}, base.Add(2050*time.Millisecond))
		if boat.authority != mavcodec.AuthorityDirectCRSFOverride || boat.mode != mavcodec.ModeHoldPosition || boat.vel != [3]float64{} {
			t.Fatalf("DO_SET_MODE(Hold) under P1: auth=%v mode=%v vel=%v", boat.authority, boat.mode, boat.vel)
		}
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: 0, Param3: 2.25, Param4: -0.75, Param5: -1,
			},
		}, base.Add(2100*time.Millisecond))
		if boat.authority != mavcodec.AuthorityCompanionTeleop || boat.mode != mavcodec.ModeTeleopVelocity ||
			boat.vel != [3]float64{2.25, -0.75, 0} {
			t.Fatalf("CRSF-off while armed: auth=%v mode=%v vel=%v", boat.authority, boat.mode, boat.vel)
		}
		s.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(boatAutoWord),
			},
		}, base.Add(2150*time.Millisecond))
		if math.Abs(boat.vel[0]-2.25) > 1e-6 || math.Abs(boat.vel[1]-2.45) > 1e-5 {
			t.Fatalf("Auto after CRSF-off vel = %v, want [2.25 2.45 0]", boat.vel)
		}
	})

	t.Run("Auto disarm/arm restores Teleop authority and #84 intake, staged Auto while disarmed resumes anchored cruise, and disarmed CRSF release restores ModeDisarmed", func(t *testing.T) {
		// 1. Auto -> disarm -> arm on Quadcopter #1 restores ModeTeleopVelocity + AuthorityCompanionTeleop and accepts #84.
		sQ, quad, _ := newConnectedPeer(t, 0, 1)
		const quadAutoWord uint32 = 0xB1000200
		sQ.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 1.5, Param4: -0.5, Param5: 0,
			},
		}, base.Add(200*time.Millisecond))
		if quad.armed || quad.mode != mavcodec.ModeDisarmed || quad.vel != [3]float64{} {
			t.Fatalf("Quad disarm from Auto: armed=%v mode=%v vel=%v", quad.armed, quad.mode, quad.vel)
		}
		quadDisarmedNED := quad.ned
		sQ.advanceAllMotionLocked(base.Add(700 * time.Millisecond))
		if quad.ned != quadDisarmedNED || quad.vel != [3]float64{} {
			t.Fatalf("Quad moved while disarmed: ned %v -> %v, vel=%v", quadDisarmedNED, quad.ned, quad.vel)
		}

		sQ.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 1.5, Param4: -0.5, Param5: 1,
			},
		}, base.Add(700*time.Millisecond))
		if !quad.armed || quad.mode != mavcodec.ModeTeleopVelocity || quad.authority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("Quad re-arm after Auto disarm: armed=%v mode=%v auth=%v, want true / ModeTeleopVelocity / AuthorityCompanionTeleop",
				quad.armed, quad.mode, quad.authority)
		}
		if quad.vel != [3]float64{1.5, -0.5, 0} {
			t.Fatalf("Quad re-arm vel = %v, want drift-only [1.5 -0.5 0]", quad.vel)
		}
		sQ.advanceAllMotionLocked(base.Add(800 * time.Millisecond))
		if math.Abs(quad.ned[0]-(quadDisarmedNED[0]+0.15)) > 1e-6 || math.Abs(quad.ned[1]-(quadDisarmedNED[1]-0.05)) > 1e-6 {
			t.Fatalf("Quad 100ms step after re-arm = %v (from %v), want [+0.15, -0.05]", quad.ned, quadDisarmedNED)
		}
		if wake := sQ.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              4.0, Vy: 2.5,
			},
		}, base.Add(800*time.Millisecond)); !wake || quad.cmdVel != [3]float64{4.0, 2.5, 0} || quad.vel != [3]float64{5.5, 2.0, 0} {
			t.Fatalf("Quad #84 after Auto->disarm->arm refused: wake=%v cmdVel=%v vel=%v", wake, quad.cmdVel, quad.vel)
		}

		// 2a. Pure-wire Auto -> disarm -> stage DO_SET_MODE(Auto) -> arm on Quadcopter #1 resumes continuous orbit.
		sQ.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(quadAutoWord),
			},
		}, base.Add(900*time.Millisecond))
		sQ.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 0, Param4: 0, Param5: 0,
			},
		}, base.Add(1100*time.Millisecond))
		stagedWireNED := quad.ned
		sQ.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(quadAutoWord),
			},
		}, base.Add(1200*time.Millisecond))
		if quad.armed || quad.mode != mavcodec.ModeAutonomousVelocity || quad.authority != mavcodec.AuthorityCompanionAutonomous || quad.vel != [3]float64{} {
			t.Fatalf("Quad disarmed Auto stage: armed=%v mode=%v auth=%v vel=%v",
				quad.armed, quad.mode, quad.authority, quad.vel)
		}
		sQ.advanceAllMotionLocked(base.Add(1500 * time.Millisecond))
		if quad.ned != stagedWireNED || quad.vel != [3]float64{} {
			t.Fatalf("Quad moved while disarmed with staged Auto: ned %v -> %v, vel=%v", stagedWireNED, quad.ned, quad.vel)
		}
		sQ.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 0, Param4: 0, Param5: 1,
			},
		}, base.Add(1500*time.Millisecond))
		quadPhase := quad.phaseRad
		if !quad.armed || quad.mode != mavcodec.ModeAutonomousVelocity || quad.authority != mavcodec.AuthorityCompanionAutonomous ||
			quad.ned != stagedWireNED || math.Abs(math.Hypot(quad.vel[0], quad.vel[1])-math.Sqrt(12.20)) > 1e-6 {
			t.Fatalf("Quad arm from staged Auto: armed=%v mode=%v auth=%v ned=%v vel=%v",
				quad.armed, quad.mode, quad.authority, quad.ned, quad.vel)
		}
		sQ.advanceAllMotionLocked(base.Add(1600 * time.Millisecond))
		wantQP := quadPhase + 0.25*0.1
		wantQN := stagedWireNED[0] + 20.0*(math.Sin(wantQP)-math.Sin(quadPhase))
		wantQE := stagedWireNED[1] + 20.0*(math.Cos(quadPhase)-math.Cos(wantQP))
		if math.Abs(quad.ned[0]-wantQN) > 1e-5 || math.Abs(quad.ned[1]-wantQE) > 1e-5 {
			t.Fatalf("Quad 100ms orbit step after staged Auto arm = %v, want [%.6f %.6f %.6f]",
				quad.ned, wantQN, wantQE, stagedWireNED[2])
		}

		// 2b. Rover #2 Auto -> disarm -> stage DO_SET_MODE(Auto) -> disarmed reposition -> arm proves both reanchorOrbitLocked and Rover recomputeEffectiveVelLocked on arm.
		sR, rover, _ := newConnectedPeer(t, 1, 2)
		const roverAutoWord uint32 = 0xB1001200
		sR.handleInboundFrameLocked(rover, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 0, Param4: 0, Param5: 0,
			},
		}, base.Add(400*time.Millisecond))
		sR.handleInboundFrameLocked(rover, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(roverAutoWord),
			},
		}, base.Add(500*time.Millisecond))
		benchShiftedNED := [3]float64{85.0, -55.0, 0.0}
		rover.ned = benchShiftedNED
		sR.handleInboundFrameLocked(rover, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 0, Param4: 0, Param5: 1,
			},
		}, base.Add(600*time.Millisecond))
		roverPhase := rover.phaseRad
		if !rover.armed || rover.mode != mavcodec.ModeAutonomousVelocity || rover.authority != mavcodec.AuthorityCompanionAutonomous ||
			rover.ned != benchShiftedNED || math.Abs(math.Hypot(rover.vel[0], rover.vel[1])-math.Sqrt(4.05)) > 1e-6 {
			t.Fatalf("Rover arm from staged Auto: armed=%v mode=%v auth=%v ned=%v vel=%v",
				rover.armed, rover.mode, rover.authority, rover.ned, rover.vel)
		}
		sR.advanceAllMotionLocked(base.Add(700 * time.Millisecond))
		wantRP := roverPhase + 0.25*0.1
		wantRN := benchShiftedNED[0] + 20.0*(math.Sin(wantRP)-math.Sin(roverPhase))
		wantRE := benchShiftedNED[1] + 20.0*(math.Cos(roverPhase)-math.Cos(wantRP))
		if math.Abs(rover.ned[0]-wantRN) > 1e-5 || math.Abs(rover.ned[1]-wantRE) > 1e-5 {
			t.Fatalf("Rover 100ms orbit step after bench-shifted staged Auto arm = %v, want [%.6f %.6f 0]",
				rover.ned, wantRN, wantRE)
		}

		// 3. CRSF release while already disarmed restores AuthorityCompanionTeleop + ModeDisarmed with zero motion, then arms cleanly into Teleop.
		sB, boat, _ := newConnectedPeer(t, 2, 3)
		sB.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 2.25, Param4: -0.75, Param5: 0,
			},
		}, base.Add(100*time.Millisecond))
		sB.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: 1, Param3: 2.25, Param4: -0.75, Param5: -1,
			},
		}, base.Add(200*time.Millisecond))
		if boat.armed || boat.authority != mavcodec.AuthorityDirectCRSFOverride || boat.mode != mavcodec.ModeHoldPosition {
			t.Fatalf("disarmed CRSF-on: armed=%v auth=%v mode=%v", boat.armed, boat.authority, boat.mode)
		}
		sB.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: 0, Param3: 2.25, Param4: -0.75, Param5: -1,
			},
		}, base.Add(300*time.Millisecond))
		if boat.armed || boat.authority != mavcodec.AuthorityCompanionTeleop || boat.mode != mavcodec.ModeDisarmed ||
			boat.flags.TeleopDeadmanClamped || boat.vel != [3]float64{} || boat.crossCurrentNED != [2]float64{2.25, -0.75} {
			t.Fatalf("disarmed CRSF-off: armed=%v auth=%v mode=%v clamped=%v vel=%v current=%v, want false / CompanionTeleop / ModeDisarmed / false / [0 0 0] / [2.25 -0.75]",
				boat.armed, boat.authority, boat.mode, boat.flags.TeleopDeadmanClamped, boat.vel, boat.crossCurrentNED)
		}
		disarmedRelNED := boat.ned
		sB.advanceAllMotionLocked(base.Add(800 * time.Millisecond))
		if boat.ned != disarmedRelNED || boat.vel != [3]float64{} {
			t.Fatalf("boat moved after disarmed CRSF release: ned %v -> %v, vel=%v", disarmedRelNED, boat.ned, boat.vel)
		}
		sB.handleInboundFrameLocked(boat, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdUser1,
				Param1:  0, Param2: -1, Param3: 2.25, Param4: -0.75, Param5: 1,
			},
		}, base.Add(900*time.Millisecond))
		if !boat.armed || boat.mode != mavcodec.ModeTeleopVelocity || boat.authority != mavcodec.AuthorityCompanionTeleop ||
			boat.vel != [3]float64{2.25, -0.75, 0} {
			t.Fatalf("arm after disarmed CRSF release: armed=%v mode=%v auth=%v vel=%v",
				boat.armed, boat.mode, boat.authority, boat.vel)
		}
	})

	t.Run("connected peer emits immediate #0 HEARTBEAT on #84 mode and deadman-clamp edges without steady-state heartbeat spam and resumes orbit from arbitrary displaced NED", func(t *testing.T) {
		s, quad, sink := newConnectedPeer(t, 0, 1) // Quadcopter #1
		const quadAutoWord uint32 = 0xB1000200
		bootHome := quad.homeNED

		readHeartbeats := func() []mavcodec.VehicleHeartbeat {
			t.Helper()
			var out []mavcodec.VehicleHeartbeat
			buf := make([]byte, 512)
			for {
				_ = sink.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
				n, _, err := sink.ReadFromUDP(buf)
				if err != nil {
					return out
				}
				f, dErr := mavcodec.DecodeFrame(buf[:n])
				if dErr != nil {
					continue
				}
				if hb, ok := f.Message.(mavcodec.Heartbeat); ok {
					vh, hErr := mavcodec.DecodeHeartbeat(hb)
					if hErr == nil {
						out = append(out, vh)
					}
				}
			}
		}

		// 1. NAV_LOITER_UNLIM stops autonomous cruise and enters CompanionTeleop + ModeHoldPosition.
		s.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdNavLoiterUnlim,
			},
		}, base.Add(200*time.Millisecond))
		_ = readHeartbeats() // drain command heartbeat

		// 2. First authorized #84 frame from ModeHoldPosition transitions to ModeTeleopVelocity and emits 1 immediate HEARTBEAT.
		hbBeforeFirst84 := s.sentHeartbeats.Load()
		s.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              120.0, Vy: -95.0, Vz: -15.0,
			},
		}, base.Add(300*time.Millisecond))
		hbsAfterFirst84 := readHeartbeats()
		if s.sentHeartbeats.Load() != hbBeforeFirst84+1 || len(hbsAfterFirst84) != 1 ||
			hbsAfterFirst84[0].Custom.CompanionMode != mavcodec.ModeTeleopVelocity ||
			hbsAfterFirst84[0].Custom.ControlAuthority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("first #84 from Hold heartbeats = %+v (count delta=%d), want 1 ModeTeleopVelocity HEARTBEAT",
				hbsAfterFirst84, s.sentHeartbeats.Load()-hbBeforeFirst84)
		}

		// Steady-state #84 stream every 100ms (< 300ms deadman) emits ZERO extra heartbeats while displacing >180m from startup homeNED.
		hbBeforeSteady84 := s.sentHeartbeats.Load()
		for stepMs := 400; stepMs <= 1300; stepMs += 100 {
			s.handleInboundFrameLocked(quad, mavcodec.Frame{
				SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
				Message: mavcodec.SetPositionTargetLocalNED{
					TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
					CoordinateFrame: mavcodec.MAVFrameLocalNED,
					TypeMask:        PositionTargetVelocityYawRateMask,
					Vx:              120.0, Vy: -95.0, Vz: -15.0,
				},
			}, base.Add(time.Duration(stepMs)*time.Millisecond))
		}
		if s.sentHeartbeats.Load() != hbBeforeSteady84 {
			t.Fatalf("steady-state #84 emitted unexpected heartbeat (%d -> %d)", hbBeforeSteady84, s.sentHeartbeats.Load())
		}

		// Let deadman clamp at t=1600ms, then send #84 at t=1700ms and confirm 1 immediate clamp-clear HEARTBEAT.
		s.checkDeadlinesLocked(base.Add(1600 * time.Millisecond))
		_ = readHeartbeats()
		hbBeforeUnclamp := s.sentHeartbeats.Load()
		s.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask:        PositionTargetVelocityYawRateMask,
				Vx:              10.0,
			},
		}, base.Add(1700*time.Millisecond))
		hbsAfterUnclamp := readHeartbeats()
		if s.sentHeartbeats.Load() != hbBeforeUnclamp+1 || len(hbsAfterUnclamp) != 1 || hbsAfterUnclamp[0].Custom.HealthFlags.TeleopDeadmanClamped {
			t.Fatalf("post-clamp #84 heartbeats = %+v (delta=%d), want 1 unclamped HEARTBEAT",
				hbsAfterUnclamp, s.sentHeartbeats.Load()-hbBeforeUnclamp)
		}

		// 3. Hold Position at t=1900ms far outside initial 20m orbit radius, then DO_SET_MODE(ModeAutonomousVelocity) at t=2000ms.
		s.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdNavLoiterUnlim,
			},
		}, base.Add(1900*time.Millisecond))
		displacedNED := quad.ned
		if math.Hypot(displacedNED[0]-bootHome[0], displacedNED[1]-bootHome[1]) < 150.0 || math.Abs(displacedNED[2]-(-49.5)) > 1.0 {
			t.Fatalf("expected large 3D displacement from bootHome=%v, got %v", bootHome, displacedNED)
		}

		s.handleInboundFrameLocked(quad, mavcodec.Frame{
			SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(quadAutoWord),
			},
		}, base.Add(2000*time.Millisecond))
		phaseAtResume := quad.phaseRad
		if quad.ned != displacedNED {
			t.Fatalf("DO_SET_MODE(Autonomous) jumped at resume: got %v, want %v", quad.ned, displacedNED)
		}

		// Independent closed-form parametric orbit oracle:
		// ned(dt) = displacedNED + [20*(sin(p0 + 0.25*dt) - sin(p0)), 20*(cos(p0) - cos(p0 + 0.25*dt)), 0].
		tResume := base.Add(2000 * time.Millisecond)
		for _, dtSec := range []float64{0.05, 1.0, (2.0 * math.Pi) / 0.25} {
			at := tResume.Add(time.Duration(math.Round(dtSec * float64(time.Second))))
			effDt := at.Sub(tResume).Seconds()
			advanceVehicleMotionLocked(quad, at)
			p := phaseAtResume + 0.25*effDt
			wantN := displacedNED[0] + 20.0*(math.Sin(p)-math.Sin(phaseAtResume))
			wantE := displacedNED[1] + 20.0*(math.Cos(phaseAtResume)-math.Cos(p))
			if math.Abs(quad.ned[0]-wantN) > 1e-4 || math.Abs(quad.ned[1]-wantE) > 1e-4 || math.Abs(quad.ned[2]-displacedNED[2]) > 1e-6 {
				t.Fatalf("orbit at dt=%.4fs: got %v, want [%.6f %.6f %.6f]",
					effDt, quad.ned, wantN, wantE, displacedNED[2])
			}
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestPeerSpecValidationStartupDerivationAndCapacity(t *testing.T) {
	nan := math.NaN()
	posInf := math.Inf(1)

	t.Run("rejects invalid PeerSpec IDs counts enums coordinates and non-disarmed PoseLess", func(t *testing.T) {
		overMax := make([]PeerSpec, MaxVehicles+1)
		for i := range overMax {
			overMax[i] = PeerSpec{
				SysID:    uint8(i + 1),
				Domain:   mavcodec.DomainQuadcopter,
				LinkTier: mavcodec.LinkTierSITLLocal,
				Mode:     mavcodec.ModeAutonomousVelocity,
			}
		}
		badConfigs := []struct {
			name string
			cfg  Config
		}{
			{"sysid 0", Config{Peers: []PeerSpec{{SysID: 0, Mode: mavcodec.ModeDisarmed}}}},
			{"sysid 255", Config{Peers: []PeerSpec{{SysID: 255, Mode: mavcodec.ModeDisarmed}}}},
			{"duplicate initial sysids", Config{Peers: []PeerSpec{
				{SysID: 1, Mode: mavcodec.ModeDisarmed},
				{SysID: 1, Mode: mavcodec.ModeAutonomousVelocity},
			}}},
			{"vehicles mismatch with peers len", Config{Vehicles: 2, Peers: []PeerSpec{{SysID: 1, Mode: mavcodec.ModeDisarmed}}}},
			{"peers above MaxVehicles", Config{Peers: overMax}},
			{"invalid domain", Config{Peers: []PeerSpec{{SysID: 1, Domain: mavcodec.VehicleDomain(9), Mode: mavcodec.ModeDisarmed}}}},
			{"invalid link tier", Config{Peers: []PeerSpec{{SysID: 1, LinkTier: mavcodec.LinkTier(9), Mode: mavcodec.ModeDisarmed}}}},
			{"invalid mode", Config{Peers: []PeerSpec{{SysID: 1, Mode: mavcodec.CompanionMode(9)}}}},
			{"PoseLess with ModeTeleopVelocity", Config{Peers: []PeerSpec{{SysID: 1, Mode: mavcodec.ModeTeleopVelocity, PoseLess: true}}}},
			{"PoseLess with ModeAutonomousVelocity", Config{Peers: []PeerSpec{{SysID: 1, Mode: mavcodec.ModeAutonomousVelocity, PoseLess: true}}}},
			{"PoseLess with ModeHoldPosition", Config{Peers: []PeerSpec{{SysID: 1, Mode: mavcodec.ModeHoldPosition, PoseLess: true}}}},
			{"NaN NED", Config{Peers: []PeerSpec{{SysID: 1, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{nan, 0, 0}}}}},
			{"Inf NED", Config{Peers: []PeerSpec{{SysID: 1, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, posInf, 0}}}}},
		}
		for _, tc := range badConfigs {
			if _, err := resolveConfig(tc.cfg); err == nil {
				t.Fatalf("%s: expected resolveConfig error, got nil", tc.name)
			}
		}
	})

	t.Run("derives startup Armed and Authority from Mode and enforces AddPeer capacity and post-Stop refusal", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		customNED := [3]float64{12.0, -8.0, 0.0}
		peers := make([]PeerSpec, 0, MaxVehicles)
		peers = append(peers,
			PeerSpec{SysID: 1, Domain: mavcodec.DomainQuadcopter, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeAutonomousVelocity},
			PeerSpec{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierDirectBench, Mode: mavcodec.ModeTeleopVelocity, NED: &customNED},
			PeerSpec{SysID: 3, Domain: mavcodec.DomainSurfaceBoat, LinkTier: mavcodec.LinkTierMeshHighRate, Mode: mavcodec.ModeHoldPosition},
			PeerSpec{SysID: 4, Domain: mavcodec.DomainQuadcopter, LinkTier: mavcodec.LinkTierDirectBench, Mode: mavcodec.ModeDisarmed, PoseLess: true},
		)
		for id := uint8(5); id <= uint8(MaxVehicles-1); id++ {
			peers = append(peers, PeerSpec{
				SysID:    id,
				Domain:   mavcodec.DomainRover,
				LinkTier: mavcodec.LinkTierSITLLocal,
				Mode:     mavcodec.ModeDisarmed,
			})
		}

		swarm, err := Start(context.Background(), Config{
			TargetAddr: sink.LocalAddr().String(),
			Peers:      peers,
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = swarm.Stop(context.Background()) }()

		// Verify caller mutation of customNED slice after Start does not alias internal state.
		customNED[0] = 999.0

		st1, ok := swarm.VehicleState(1)
		if !ok || !st1.Armed || st1.Authority != mavcodec.AuthorityCompanionAutonomous || st1.Mode != mavcodec.ModeAutonomousVelocity || st1.PoseLess {
			t.Fatalf("sysid 1 startup = %+v", st1)
		}
		st2, ok := swarm.VehicleState(2)
		if !ok || !st2.Armed || st2.Authority != mavcodec.AuthorityCompanionTeleop || st2.Mode != mavcodec.ModeTeleopVelocity || st2.NED != ([3]float64{12, -8, 0}) {
			t.Fatalf("sysid 2 startup = %+v", st2)
		}
		st3, ok := swarm.VehicleState(3)
		if !ok || !st3.Armed || st3.Authority != mavcodec.AuthorityCompanionTeleop || st3.Mode != mavcodec.ModeHoldPosition || st3.Vel != ([3]float64{}) {
			t.Fatalf("sysid 3 startup = %+v", st3)
		}
		st4, ok := swarm.VehicleState(4)
		if !ok || st4.Armed || st4.Authority != mavcodec.AuthorityCompanionTeleop || st4.Mode != mavcodec.ModeDisarmed || !st4.PoseLess {
			t.Fatalf("sysid 4 startup = %+v", st4)
		}

		// Invalid AddPeer spec fails closed without consuming the 25th capacity slot.
		if _, err := swarm.AddPeer(PeerSpec{SysID: 1, Mode: mavcodec.ModeTeleopVelocity, PoseLess: true}); err == nil {
			t.Fatal("expected AddPeer(PoseLess+Teleop) to fail")
		}
		// 25th peer (colliding sysid=1) succeeds; 26th peer fails capacity check.
		ap, err := swarm.AddPeer(PeerSpec{
			SysID:    1,
			Domain:   mavcodec.DomainQuadcopter,
			LinkTier: mavcodec.LinkTierDirectBench,
			Mode:     mavcodec.ModeDisarmed,
			NED:      &[3]float64{10, 14, -45},
		})
		if err != nil || !ap.IsValid() {
			t.Fatalf("AddPeer(25th): ap=%v err=%v", ap, err)
		}
		if _, err := swarm.AddPeer(PeerSpec{
			SysID:    1,
			Domain:   mavcodec.DomainQuadcopter,
			LinkTier: mavcodec.LinkTierDirectBench,
			Mode:     mavcodec.ModeDisarmed,
		}); err == nil {
			t.Fatal("expected 26th AddPeer past MaxVehicles to fail")
		}

		if err := swarm.Stop(context.Background()); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if _, err := swarm.AddPeer(PeerSpec{SysID: 1, Mode: mavcodec.ModeDisarmed}); err == nil {
			t.Fatal("expected AddPeer after Stop to fail")
		}
	})
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestPoseLessBenchDenialVersusDisarmedCollidingPeerModeAcceptance(t *testing.T) {
	t.Run("PoseLess bench peer omits #31/#32/#33 pose frames and denies all #76 commands including valid 0xB1 mode words", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		swarm, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 20.0,
			HeartbeatHz:  10.0,
			Peers: []PeerSpec{{
				SysID:    1,
				Domain:   mavcodec.DomainQuadcopter,
				LinkTier: mavcodec.LinkTierDirectBench,
				Mode:     mavcodec.ModeDisarmed,
				PoseLess: true,
			}},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = swarm.Stop(context.Background()) }()

		peerAP, ok := swarm.VehicleLocalAddr(1)
		if !ok {
			t.Fatal("VehicleLocalAddr(1) missing")
		}
		peerUDP := net.UDPAddrFromAddrPort(peerAP)

		if err := swarm.SetVehicleLocalKinematics(1, [3]float64{1, 2, -3}, [3]float64{}); err == nil {
			t.Fatal("expected SetVehicleLocalKinematics to reject PoseLess peer")
		}

		// Observe 160 ms of periodic traffic: #0 HEARTBEAT and #1 SYS_STATUS arrive, zero #31/#32/#33 arrive.
		buf := make([]byte, 512)
		sawHB := false
		sawSys := false
		observeUntil := time.Now().Add(160 * time.Millisecond)
		for time.Now().Before(observeUntil) {
			_ = sink.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			switch f.Message.(type) {
			case mavcodec.Heartbeat:
				sawHB = true
			case mavcodec.SysStatus:
				sawSys = true
			case mavcodec.AttitudeQuaternion, mavcodec.LocalPositionNED, mavcodec.GlobalPositionInt:
				t.Fatalf("PoseLess peer emitted unexpected pose message %T", f.Message)
			}
		}
		if !sawHB || !sawSys || swarm.Stats().SentKinematics != 0 {
			t.Fatalf("PoseLess telemetry: sawHB=%v sawSys=%v sentKinematics=%d", sawHB, sawSys, swarm.Stats().SentKinematics)
		}

		// Every targeted #76 command (including valid own-domain 0xB1 mode words and Hold Position)
		// MUST return wire MAV_RESULT_DENIED without mutating vehicle state.
		deniedCmds := []mavcodec.CommandLong{
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdComponentArmDisarm, Param1: 1},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1000100))},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1000200))},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1000300))},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 1},
		}
		for idx, cmd := range deniedCmds {
			raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
				Sequence:    uint8(idx + 1),
				SystemID:    mavcodec.GCSSystemID,
				ComponentID: mavcodec.CompIDMissionPlanner,
				Message:     cmd,
			})
			if encErr != nil {
				t.Fatalf("EncodeFrame(%d): %v", idx, encErr)
			}
			if _, wErr := sink.WriteToUDP(raw, peerUDP); wErr != nil {
				t.Fatalf("WriteToUDP(%d): %v", idx, wErr)
			}
			gotAck := false
			deadline := time.Now().Add(600 * time.Millisecond)
			for time.Now().Before(deadline) {
				_ = sink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
				n, from, rErr := sink.ReadFromUDP(buf)
				if rErr != nil {
					continue
				}
				f, dErr := mavcodec.DecodeFrame(buf[:n])
				if dErr != nil {
					continue
				}
				if ack, isAck := f.Message.(mavcodec.CommandAck); isAck && ack.Command == cmd.Command {
					if normalizeUDPAddrPort(from) != peerAP || ack.Result != mavcodec.MAVResultDenied {
						t.Fatalf("cmd[%d] (%d) ack=%+v from=%v, want DENIED from %v", idx, cmd.Command, ack, from, peerAP)
					}
					gotAck = true
					break
				}
			}
			if !gotAck {
				t.Fatalf("cmd[%d] (%d): timed out waiting for DENIED #77 COMMAND_ACK", idx, cmd.Command)
			}
			st, _ := swarm.VehicleState(1)
			if st.Armed || st.Mode != mavcodec.ModeDisarmed || st.Authority != mavcodec.AuthorityCompanionTeleop {
				t.Fatalf("PoseLess peer mutated after cmd[%d]: %+v", idx, st)
			}
		}
	})

	t.Run("ordinary disarmed PoseLess=false colliding peer emits pose frames and accepts Hold and valid own-domain 0xB1 mode words without mutating primary sysid", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		swarm, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			Vehicles:     1,
			KinematicsHz: 10.0,
			HeartbeatHz:  2.0,
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = swarm.Stop(context.Background()) }()

		primaryAP, ok := swarm.VehicleLocalAddr(1)
		if !ok {
			t.Fatal("VehicleLocalAddr(1) missing")
		}
		collideAP, err := swarm.AddPeer(PeerSpec{
			SysID:    1,
			Domain:   mavcodec.DomainQuadcopter,
			LinkTier: mavcodec.LinkTierDirectBench,
			Mode:     mavcodec.ModeDisarmed,
			NED:      &[3]float64{10.0, 14.0, -45.0},
			PoseLess: false,
		})
		if err != nil {
			t.Fatalf("AddPeer colliding sysid=1: %v", err)
		}
		if collideAP == primaryAP {
			t.Fatalf("colliding peer reused primary UDP address %v", primaryAP)
		}
		collideUDP := net.UDPAddrFromAddrPort(collideAP)

		// Confirm colliding peer emits #32 LOCAL_POSITION_NED at [10, 14, -45] from collideAP.
		buf := make([]byte, 512)
		sawCollidePose := false
		poseDeadline := time.Now().Add(800 * time.Millisecond)
		for time.Now().Before(poseDeadline) && !sawCollidePose {
			_ = sink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
			n, from, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			if normalizeUDPAddrPort(from) != collideAP {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			if lp, isLP := f.Message.(mavcodec.LocalPositionNED); isLP {
				if math.Abs(float64(lp.X)-10.0) < 1e-4 && math.Abs(float64(lp.Y)-14.0) < 1e-4 && math.Abs(float64(lp.Z)+45.0) < 1e-4 {
					sawCollidePose = true
				}
			}
		}
		if !sawCollidePose {
			t.Fatalf("did not observe #32 LOCAL_POSITION_NED from colliding peer %v", collideAP)
		}

		sendToCollidingAndAwait := func(seq uint8, cmd mavcodec.CommandLong, wantRes uint8, wantMode mavcodec.CompanionMode, hasWantMode bool) {
			t.Helper()
			raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
				Sequence:    seq,
				SystemID:    mavcodec.GCSSystemID,
				ComponentID: mavcodec.CompIDMissionPlanner,
				Message:     cmd,
			})
			if encErr != nil {
				t.Fatalf("EncodeFrame: %v", encErr)
			}
			if _, wErr := sink.WriteToUDP(raw, collideUDP); wErr != nil {
				t.Fatalf("WriteToUDP collide: %v", wErr)
			}
			sawAck := false
			sawModeHB := !hasWantMode
			deadline := time.Now().Add(800 * time.Millisecond)
			for time.Now().Before(deadline) && (!sawAck || !sawModeHB) {
				_ = sink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
				n, from, rErr := sink.ReadFromUDP(buf)
				if rErr != nil {
					continue
				}
				if normalizeUDPAddrPort(from) != collideAP {
					continue
				}
				f, dErr := mavcodec.DecodeFrame(buf[:n])
				if dErr != nil {
					continue
				}
				switch m := f.Message.(type) {
				case mavcodec.CommandAck:
					if m.Command == cmd.Command {
						if m.Result != wantRes {
							t.Fatalf("colliding peer ack for cmd %d = %d, want %d", cmd.Command, m.Result, wantRes)
						}
						sawAck = true
					}
				case mavcodec.Heartbeat:
					if vh, hErr := mavcodec.DecodeHeartbeat(m); hErr == nil && hasWantMode && vh.Custom.CompanionMode == wantMode && !vh.Armed {
						sawModeHB = true
					}
				}
			}
			if !sawAck || !sawModeHB {
				t.Fatalf("colliding cmd %d: sawAck=%v sawModeHB=%v", cmd.Command, sawAck, sawModeHB)
			}
		}

		// Hold Position and valid own-domain non-disarmed 0xB1 mode words succeed on the colliding peer,
		// while disarmed/wrong-domain mode words are denied, and primary sysid=1 stays armed in Autonomous mode!
		sendToCollidingAndAwait(1, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim,
		}, mavcodec.MAVResultAccepted, mavcodec.ModeHoldPosition, true)

		sendToCollidingAndAwait(2, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1000100)),
		}, mavcodec.MAVResultAccepted, mavcodec.ModeTeleopVelocity, true)

		sendToCollidingAndAwait(3, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1000200)),
		}, mavcodec.MAVResultAccepted, mavcodec.ModeAutonomousVelocity, true)

		sendToCollidingAndAwait(4, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1000000)),
		}, mavcodec.MAVResultDenied, 0, false)

		sendToCollidingAndAwait(5, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1001100)),
		}, mavcodec.MAVResultDenied, 0, false)

		primaryState, ok := swarm.VehicleState(1)
		if !ok || !primaryState.Armed || primaryState.Mode != mavcodec.ModeAutonomousVelocity || primaryState.Authority != mavcodec.AuthorityCompanionAutonomous {
			t.Fatalf("primary sysid=1 mutated by colliding peer commands: %+v", primaryState)
		}
	})
}

// spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestSignedSwarmWireVerificationWatermarksPeerStatsAndInjection(t *testing.T) {
	rawKey := make([]byte, mavcodec.SigningKeySize)
	rawWrong := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(0x21 + i)
		rawWrong[i] = byte(0x71 + i)
	}
	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	wrongKey, err := mavcodec.NewSigningKey(rawWrong)
	if err != nil {
		t.Fatalf("NewSigningKey wrong: %v", err)
	}

	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	// 1. Unsigned Swarm refuses PeerStats and InjectForgedAndReplay.
	unsignedSwarm, err := Start(context.Background(), Config{
		TargetAddr: sink.LocalAddr().String(),
		Vehicles:   1,
	})
	if err != nil {
		t.Fatalf("Start unsigned: %v", err)
	}
	if _, err := unsignedSwarm.PeerStats(1); err == nil {
		_ = unsignedSwarm.Stop(context.Background())
		t.Fatal("expected unsigned PeerStats to fail")
	}
	if err := unsignedSwarm.InjectForgedAndReplay(1, wrongKey); err == nil {
		_ = unsignedSwarm.Stop(context.Background())
		t.Fatal("expected unsigned InjectForgedAndReplay to fail")
	}
	_ = unsignedSwarm.Stop(context.Background())

	// 2. Signed Swarm verifies outbound frames, rejects unsigned/wrong-key/replayed inbound packets,
	//    tracks per-(link_id, sysid, compid) watermarks, and counts only verified Disarm and non-zero #84.
	sink2, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP sink2: %v", err)
	}
	defer func() { _ = sink2.Close() }()

	swarm, err := Start(context.Background(), Config{
		TargetAddr:   sink2.LocalAddr().String(),
		SigningKey:   key,
		KinematicsHz: 5.0,
		HeartbeatHz:  2.0,
		Peers: []PeerSpec{{
			SysID:    1,
			Domain:   mavcodec.DomainRover,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeTeleopVelocity,
			NED:      &[3]float64{12, -8, 0},
		}},
	})
	if err != nil {
		t.Fatalf("Start signed: %v", err)
	}
	defer func() { _ = swarm.Stop(context.Background()) }()

	peerAP, ok := swarm.VehicleLocalAddr(1)
	if !ok {
		t.Fatal("VehicleLocalAddr(1) missing")
	}
	peerUDP := net.UDPAddrFromAddrPort(peerAP)

	// Verify initial outbound signed datagrams decode cleanly with monotonic timestamps.
	buf := make([]byte, 512)
	var lastOutTs uint64
	verifiedOut := 0
	outDeadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(outDeadline) && verifiedOut < 3 {
		_ = sink2.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		n, _, rErr := sink2.ReadFromUDP(buf)
		if rErr != nil {
			continue
		}
		_, sig, dErr := mavcodec.DecodeVerifiedFrame(buf[:n], key)
		if dErr != nil {
			t.Fatalf("outbound frame failed signature verification: %v", dErr)
		}
		if sig.Timestamp <= lastOutTs {
			t.Fatalf("non-monotonic outbound signing timestamp %d <= %d", sig.Timestamp, lastOutTs)
		}
		lastOutTs = sig.Timestamp
		verifiedOut++
	}
	if verifiedOut < 3 {
		t.Fatalf("verified only %d outbound signed frames, want >= 3", verifiedOut)
	}

	baseTs, err := mavcodec.SigningTimestampFromTime(time.Now().UTC())
	if err != nil {
		t.Fatalf("SigningTimestampFromTime: %v", err)
	}

	// Send unsigned disarm + wrong-key signed disarm: both must be dropped with 0 ReceivedFrames and Armed=true.
	unsignedDisarm, _ := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence: 1, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.CommandLong{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0},
	})
	_, _ = sink2.WriteToUDP(unsignedDisarm, peerUDP)

	wrongSignedDisarm, _ := mavcodec.EncodeSignedFrame(mavcodec.Frame{
		Sequence: 2, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.CommandLong{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0},
	}, wrongKey, 1, baseTs+100)
	_, _ = sink2.WriteToUDP(wrongSignedDisarm, peerUDP)

	time.Sleep(80 * time.Millisecond)
	if swarm.Stats().ReceivedFrames != 0 {
		t.Fatalf("unsigned/wrong-key packets incremented ReceivedFrames to %d", swarm.Stats().ReceivedFrames)
	}
	if st, _ := swarm.VehicleState(1); !st.Armed {
		t.Fatal("unsigned/wrong-key packet disarmed signed vehicle")
	}

	sendSigned := func(seq uint8, linkID uint8, ts uint64, msg mavcodec.Message) {
		t.Helper()
		raw, encErr := mavcodec.EncodeSignedFrame(mavcodec.Frame{
			Sequence: seq, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner, Message: msg,
		}, key, linkID, ts)
		if encErr != nil {
			t.Fatalf("EncodeSignedFrame: %v", encErr)
		}
		if _, wErr := sink2.WriteToUDP(raw, peerUDP); wErr != nil {
			t.Fatalf("WriteToUDP signed: %v", wErr)
		}
	}

	awaitRxCount := func(want uint64, label string) {
		t.Helper()
		deadline := time.Now().Add(600 * time.Millisecond)
		for time.Now().Before(deadline) {
			if swarm.Stats().ReceivedFrames == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s: ReceivedFrames = %d, want %d", label, swarm.Stats().ReceivedFrames, want)
	}

	// Signed all-zero #84 + signed non-zero #84 on linkID=1:
	sendSigned(3, 1, baseTs+200, mavcodec.SetPositionTargetLocalNED{
		TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
		TypeMask: PositionTargetVelocityYawRateMask, Vx: 0, Vy: 0, Vz: 0,
	})
	awaitRxCount(1, "signed zero #84")
	ps, err := swarm.PeerStats(1)
	if err != nil || ps.VerifiedNonZeroTeleopCount != 0 {
		t.Fatalf("zero #84 PeerStats = %+v err=%v", ps, err)
	}

	sendSigned(4, 1, baseTs+300, mavcodec.SetPositionTargetLocalNED{
		TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
		TypeMask: PositionTargetVelocityYawRateMask, Vx: 2.25, Vy: -1.5, Vz: 0,
	})
	awaitRxCount(2, "signed non-zero #84")
	ps, _ = swarm.PeerStats(1)
	if ps.VerifiedNonZeroTeleopCount != 1 || ps.LastVerifiedNonZeroVel != ([3]float64{2.25, -1.5, 0}) {
		t.Fatalf("non-zero #84 PeerStats = %+v", ps)
	}

	// Replayed/equal timestamp on linkID=1 MUST be dropped, whereas lower timestamp on distinct linkID=2 is accepted!
	sendSigned(5, 1, baseTs+300, mavcodec.SetPositionTargetLocalNED{
		TargetSystem: 1, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
		TypeMask: PositionTargetVelocityYawRateMask, Vx: 4.0,
	})
	time.Sleep(60 * time.Millisecond)
	if swarm.Stats().ReceivedFrames != 2 {
		t.Fatalf("replayed timestamp accepted: ReceivedFrames=%d", swarm.Stats().ReceivedFrames)
	}
	sendSigned(6, 2, baseTs+250, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim,
	})
	awaitRxCount(3, "distinct linkID=2 Hold Position")

	// Signed ARM_DISARM(400) (DENIED) and signed USER_1(Param5=-1) (ACCEPTED without disarm) keep VerifiedDisarmCount == 0.
	sendSigned(7, 1, baseTs+400, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdComponentArmDisarm, Param1: 0,
	})
	awaitRxCount(4, "signed ARM_DISARM(400)")
	sendSigned(8, 1, baseTs+500, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: -1,
	})
	awaitRxCount(5, "signed USER_1(Param5=-1)")
	ps, _ = swarm.PeerStats(1)
	if ps.VerifiedDisarmCount != 0 {
		t.Fatalf("non-disarm commands incremented VerifiedDisarmCount: %+v", ps)
	}

	// Signed USER_1(Param5=0) increments VerifiedDisarmCount by +1; signed re-arm (Param5=1) keeps it at 1.
	sendSigned(9, 1, baseTs+600, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0,
	})
	awaitRxCount(6, "signed USER_1(Param5=0) disarm")
	ps, _ = swarm.PeerStats(1)
	if st, _ := swarm.VehicleState(1); st.Armed || ps.VerifiedDisarmCount != 1 {
		t.Fatalf("signed disarm failed: armed=%v ps=%+v", st.Armed, ps)
	}
	sendSigned(10, 1, baseTs+700, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 1,
	})
	awaitRxCount(7, "signed USER_1(Param5=1) arm")
	ps, _ = swarm.PeerStats(1)
	if st, _ := swarm.VehicleState(1); !st.Armed || ps.VerifiedDisarmCount != 1 {
		t.Fatalf("signed re-arm unexpected state: armed=%v ps=%+v", st.Armed, ps)
	}

	// InjectForgedAndReplay validation + emission check:
	if err := swarm.InjectForgedAndReplay(1, mavcodec.SigningKey{}); err == nil {
		t.Fatal("expected InjectForgedAndReplay with zero wrongKey to fail")
	}
	if err := swarm.InjectForgedAndReplay(1, key); err == nil {
		t.Fatal("expected InjectForgedAndReplay with identical key to fail")
	}
	if err := swarm.SetPeriodicTelemetryPaused(1, true); err != nil {
		t.Fatalf("SetPeriodicTelemetryPaused: %v", err)
	}
	// Drain buffered outbound packets before injection.
	for {
		_ = sink2.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if _, _, rErr := sink2.ReadFromUDP(buf); rErr != nil {
			break
		}
	}
	if err := swarm.InjectForgedAndReplay(1, wrongKey); err != nil {
		t.Fatalf("InjectForgedAndReplay: %v", err)
	}
	sawWrongKeyP1 := false
	sawReplayP4 := false
	var replayTs uint64
	for range 2 {
		_ = sink2.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, _, rErr := sink2.ReadFromUDP(buf)
		if rErr != nil {
			t.Fatalf("read injected packet: %v", rErr)
		}
		if f, sig, dErr := mavcodec.DecodeVerifiedFrame(buf[:n], key); dErr == nil {
			if hb, isHB := f.Message.(mavcodec.Heartbeat); isHB {
				vh, _ := mavcodec.DecodeHeartbeat(hb)
				if vh.Custom.ControlAuthority == mavcodec.AuthorityMCUFailsafe {
					sawReplayP4 = true
					replayTs = sig.Timestamp
				}
			}
		} else if fWrong, _, wErr := mavcodec.DecodeVerifiedFrame(buf[:n], wrongKey); wErr == nil {
			if hb, isHB := fWrong.Message.(mavcodec.Heartbeat); isHB {
				vh, _ := mavcodec.DecodeHeartbeat(hb)
				if vh.Custom.ControlAuthority == mavcodec.AuthorityDirectCRSFOverride {
					sawWrongKeyP1 = true
				}
			}
		}
	}
	if !sawWrongKeyP1 || !sawReplayP4 {
		t.Fatalf("InjectForgedAndReplay packets: sawWrongKeyP1=%v sawReplayP4=%v", sawWrongKeyP1, sawReplayP4)
	}
	// Unpausing emits an immediate legitimate HEARTBEAT whose timestamp strictly exceeds replayTs.
	if err := swarm.SetPeriodicTelemetryPaused(1, false); err != nil {
		t.Fatalf("SetPeriodicTelemetryPaused(false): %v", err)
	}
	_ = sink2.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	n, _, rErr := sink2.ReadFromUDP(buf)
	if rErr != nil {
		t.Fatalf("read post-unpause signed heartbeat: %v", rErr)
	}
	if _, sig, dErr := mavcodec.DecodeVerifiedFrame(buf[:n], key); dErr != nil || sig.Timestamp <= replayTs {
		t.Fatalf("post-injection legitimate heartbeat sig.Timestamp=%d replayTs=%d err=%v", sig.Timestamp, replayTs, dErr)
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestTestControlHooksPauseContinuityKinematicsAndHardwareBursts(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	swarm, err := Start(context.Background(), Config{
		TargetAddr:   sink.LocalAddr().String(),
		Vehicles:     3,
		KinematicsHz: 20.0,
		HeartbeatHz:  10.0,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = swarm.Stop(context.Background()) }()

	// Fail-closed hook validations:
	if err := swarm.SetDropCommandAck(1, -1); err == nil {
		t.Fatal("expected negative SetDropCommandAck to fail")
	}
	if err := swarm.SetVehicleLinkTier(1, mavcodec.LinkTier(9)); err == nil {
		t.Fatal("expected invalid SetVehicleLinkTier to fail")
	}
	if err := swarm.SetVehicleLocalKinematics(1, [3]float64{math.NaN(), 0, 0}, [3]float64{}); err == nil {
		t.Fatal("expected NaN NED in SetVehicleLocalKinematics to fail")
	}
	if err := swarm.SetVehicleLocalKinematics(1, [3]float64{}, [3]float64{math.Inf(1), 0, 0}); err == nil {
		t.Fatal("expected Inf vel in SetVehicleLocalKinematics to fail")
	}
	if err := swarm.PulseCRSFOverride(99); err == nil {
		t.Fatal("expected unknown sysid to fail")
	}

	// 1. SetPeriodicTelemetryPaused suppresses periodic emissions and prevents dt orbit jumps across pause/unpause.
	if err := swarm.SetPeriodicTelemetryPaused(1, true); err != nil {
		t.Fatalf("SetPeriodicTelemetryPaused(1, true): %v", err)
	}
	pausedState, _ := swarm.VehicleState(1)
	time.Sleep(240 * time.Millisecond)
	duringPauseState, _ := swarm.VehicleState(1)
	if duringPauseState.NED != pausedState.NED {
		t.Fatalf("paused vehicle moved from %v to %v", pausedState.NED, duringPauseState.NED)
	}
	hbBeforeUnpause := swarm.Stats().SentHeartbeats
	if err := swarm.SetPeriodicTelemetryPaused(1, false); err != nil {
		t.Fatalf("SetPeriodicTelemetryPaused(1, false): %v", err)
	}
	if swarm.Stats().SentHeartbeats <= hbBeforeUnpause {
		t.Fatal("unpausing periodic telemetry did not emit immediate current-state #0 HEARTBEAT")
	}
	afterUnpauseImmediate, _ := swarm.VehicleState(1)
	if math.Hypot(afterUnpauseImmediate.NED[0]-pausedState.NED[0], afterUnpauseImmediate.NED[1]-pausedState.NED[1]) > 0.35 {
		t.Fatalf("unpause caused position jump: %v -> %v", pausedState.NED, afterUnpauseImmediate.NED)
	}

	// 2. PulseCRSFOverride on SurfaceBoat #3 (after switching link tier to direct-bench) preserves LinkTier and CrossCurrentNED while zeroing Vel!
	if err := swarm.SetVehicleLinkTier(3, mavcodec.LinkTierDirectBench); err != nil {
		t.Fatalf("SetVehicleLinkTier(3, DirectBench): %v", err)
	}
	if err := swarm.PulseCRSFOverride(3); err != nil {
		t.Fatalf("PulseCRSFOverride(3): %v", err)
	}
	boatCRSF, _ := swarm.VehicleState(3)
	if boatCRSF.Authority != mavcodec.AuthorityDirectCRSFOverride ||
		boatCRSF.Mode != mavcodec.ModeHoldPosition ||
		boatCRSF.LinkTier != mavcodec.LinkTierDirectBench ||
		boatCRSF.Vel != ([3]float64{}) ||
		boatCRSF.CrossCurrentNED != ([2]float64{0.5, 0}) {
		t.Fatalf("PulseCRSFOverride(3) state = %+v", boatCRSF)
	}
	if err := swarm.RestoreCompanionTeleop(3); err != nil {
		t.Fatalf("RestoreCompanionTeleop(3): %v", err)
	}
	boatRestored, _ := swarm.VehicleState(3)
	if boatRestored.Authority != mavcodec.AuthorityCompanionTeleop ||
		boatRestored.Mode != mavcodec.ModeTeleopVelocity ||
		boatRestored.LinkTier != mavcodec.LinkTierDirectBench {
		t.Fatalf("RestoreCompanionTeleop(3) state = %+v", boatRestored)
	}

	// 3. TriggerTrunkPull + RestoreTrunkHealth + SetClockSyncLocked:
	sysBeforeTrunk := swarm.Stats().SentSysStatus
	if err := swarm.TriggerTrunkPull(2); err != nil {
		t.Fatalf("TriggerTrunkPull(2): %v", err)
	}
	roverFault, _ := swarm.VehicleState(2)
	if roverFault.Authority != mavcodec.AuthorityMCUFailsafe ||
		roverFault.Flags.CompanionTrunkHealthy ||
		roverFault.FailsafeCount != 1 ||
		swarm.Stats().SentSysStatus <= sysBeforeTrunk {
		t.Fatalf("TriggerTrunkPull(2) state = %+v", roverFault)
	}
	if err := swarm.RestoreTrunkHealth(2); err != nil {
		t.Fatalf("RestoreTrunkHealth(2): %v", err)
	}
	roverHealthy, _ := swarm.VehicleState(2)
	if roverHealthy.Authority != mavcodec.AuthorityCompanionTeleop ||
		roverHealthy.Mode != mavcodec.ModeHoldPosition ||
		!roverHealthy.Flags.CompanionTrunkHealthy {
		t.Fatalf("RestoreTrunkHealth(2) state = %+v", roverHealthy)
	}
	if err := swarm.SetClockSyncLocked(2, false); err != nil {
		t.Fatalf("SetClockSyncLocked(2, false): %v", err)
	}
	if st, _ := swarm.VehicleState(2); st.Flags.ClockSyncLocked {
		t.Fatal("SetClockSyncLocked(2, false) left ClockSyncLocked=true")
	}

	// 4. SetVehicleLocalKinematics exits autonomous orbit cleanly without arming 300ms teleop deadman,
	//    and SetVehicleLinkTier(MeshSupervisory) clears commanded velocity.
	if err := swarm.SetVehicleLocalKinematics(1, [3]float64{24, -14, -30}, [3]float64{2, 0, 0}); err != nil {
		t.Fatalf("SetVehicleLocalKinematics(1, moving): %v", err)
	}
	time.Sleep(380 * time.Millisecond) // strictly past 300 ms DefaultDeadmanTimeout
	quadMoving, _ := swarm.VehicleState(1)
	if quadMoving.Vel != ([3]float64{2, 0, 0}) || quadMoving.Flags.TeleopDeadmanClamped || quadMoving.NED[0] <= 24.4 {
		t.Fatalf("SetVehicleLocalKinematics moving clamped prematurely: %+v", quadMoving)
	}
	if err := swarm.SetVehicleLinkTier(1, mavcodec.LinkTierMeshSupervisory); err != nil {
		t.Fatalf("SetVehicleLinkTier(1, MeshSupervisory): %v", err)
	}
	if st, _ := swarm.VehicleState(1); st.Vel != ([3]float64{}) || st.LinkTier != mavcodec.LinkTierMeshSupervisory {
		t.Fatalf("MeshSupervisory failed to clear motion: %+v", st)
	}
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestDroppedAckHoldoffAcrossOrdinaryBurstsAndHardwarePreemptionPrecedence(t *testing.T) {
	newHoldoffFixture := func(t *testing.T, tier mavcodec.LinkTier) (*Swarm, *net.UDPConn, *net.UDPAddr, time.Time, func(time.Duration)) {
		t.Helper()
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		t.Cleanup(func() { _ = sink.Close() })

		t0 := time.Date(2026, 12, 28, 19, 0, 0, 0, time.UTC)
		cur := t0
		var clockMu sync.Mutex
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return cur
		}
		setClock := func(d time.Duration) {
			clockMu.Lock()
			cur = t0.Add(d)
			clockMu.Unlock()
		}

		sw, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 1.0,
			HeartbeatHz:  0.2, // 5s real wall-clock ticker so tests control exact emission timing deterministically
			Now:          nowFn,
			Peers: []PeerSpec{{
				SysID:    1,
				Domain:   mavcodec.DomainQuadcopter,
				LinkTier: tier,
				Mode:     mavcodec.ModeAutonomousVelocity,
			}},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = sw.Stop(context.Background()) })

		ap, ok := sw.VehicleLocalAddr(1)
		if !ok {
			t.Fatal("VehicleLocalAddr(1) missing")
		}
		// Drain initial startup burst.
		buf := make([]byte, 512)
		for {
			_ = sink.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
			if _, _, rErr := sink.ReadFromUDP(buf); rErr != nil {
				break
			}
		}
		return sw, sink, net.UDPAddrFromAddrPort(ap), t0, setClock
	}

	readDecodedMessages := func(t *testing.T, sink *net.UDPConn) []mavcodec.Message {
		t.Helper()
		var msgs []mavcodec.Message
		buf := make([]byte, 512)
		for {
			_ = sink.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				return msgs
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr == nil && f.Message != nil {
				msgs = append(msgs, f.Message)
			}
		}
	}

	sendCmd := func(t *testing.T, sink *net.UDPConn, peer *net.UDPAddr, seq uint8, cmd mavcodec.CommandLong) {
		t.Helper()
		raw, err := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence: seq, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner, Message: cmd,
		})
		if err != nil {
			t.Fatalf("EncodeFrame: %v", err)
		}
		if _, err := sink.WriteToUDP(raw, peer); err != nil {
			t.Fatalf("WriteToUDP: %v", err)
		}
	}

	t.Run("pause/unpause, later accepted #76, tier/clock changes, and mode-changing kinematics withhold #0 HEARTBEAT until deadline", func(t *testing.T) {
		sw, sink, peer, t0, setClock := newHoldoffFixture(t, mavcodec.LinkTierSITLLocal)

		// Drop ACK on Disarm at t=0 -> holdoff until t+1600ms.
		if err := sw.SetDropCommandAck(1, 1); err != nil {
			t.Fatalf("SetDropCommandAck: %v", err)
		}
		sendCmd(t, sink, peer, 1, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param5: 0,
		})
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if st, _ := sw.VehicleState(1); !st.Armed {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		hbBaseline := sw.Stats().SentHeartbeats

		// 1. Pause at +50ms and unpause at +100ms: MUST NOT clear deadline or leak #0 HEARTBEAT!
		setClock(50 * time.Millisecond)
		if err := sw.SetPeriodicTelemetryPaused(1, true); err != nil {
			t.Fatalf("pause: %v", err)
		}
		setClock(100 * time.Millisecond)
		if err := sw.SetPeriodicTelemetryPaused(1, false); err != nil {
			t.Fatalf("unpause: %v", err)
		}

		// 2. Subsequent accepted Hold (#76 NAV_LOITER_UNLIM) at +500ms: emits #77 COMMAND_ACK for Hold,
		//    but withholds its accompanying #0 HEARTBEAT so the disarmed state is NOT revealed at +500ms!
		setClock(500 * time.Millisecond)
		acksBeforeHold := sw.Stats().SentAcks
		sendCmd(t, sink, peer, 2, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim,
		})
		waitHoldAck := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(waitHoldAck) && sw.Stats().SentAcks == acksBeforeHold {
			time.Sleep(5 * time.Millisecond)
		}
		if sw.Stats().SentAcks == acksBeforeHold {
			t.Fatal("timed out waiting for Hold COMMAND_ACK during holdoff")
		}

		// 3. Link-tier change, clock-sync toggle, and mode-changing local kinematics at +700..+1100ms:
		//    all update internal state / #32/#33 position, while withholding #0 HEARTBEAT!
		setClock(700 * time.Millisecond)
		if err := sw.SetClockSyncLocked(1, false); err != nil {
			t.Fatalf("SetClockSyncLocked: %v", err)
		}
		setClock(900 * time.Millisecond)
		if err := sw.SetVehicleLinkTier(1, mavcodec.LinkTierDirectBench); err != nil {
			t.Fatalf("SetVehicleLinkTier: %v", err)
		}
		// Re-arm via sitl-local before testing armed mode-changing SetVehicleLocalKinematics under active holdoff:
		if err := sw.SetVehicleLinkTier(1, mavcodec.LinkTierSITLLocal); err != nil {
			t.Fatalf("SetVehicleLinkTier sitl: %v", err)
		}
		acksBeforeArm := sw.Stats().SentAcks
		sendCmd(t, sink, peer, 3, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param5: 1,
		})
		waitArmAck := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(waitArmAck) && sw.Stats().SentAcks == acksBeforeArm {
			time.Sleep(5 * time.Millisecond)
		}
		if sw.Stats().SentAcks == acksBeforeArm {
			t.Fatal("timed out waiting for Arm COMMAND_ACK during holdoff")
		}
		acksBeforeAuto := sw.Stats().SentAcks
		sendCmd(t, sink, peer, 4, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1000200)),
		})
		waitAutoAck := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(waitAutoAck) && sw.Stats().SentAcks == acksBeforeAuto {
			time.Sleep(5 * time.Millisecond)
		}
		if sw.Stats().SentAcks == acksBeforeAuto {
			t.Fatal("timed out waiting for Auto DO_SET_MODE COMMAND_ACK during holdoff")
		}
		setClock(1100 * time.Millisecond)
		if err := sw.SetVehicleLocalKinematics(1, [3]float64{5, -5, -20}, [3]float64{}); err != nil {
			t.Fatalf("SetVehicleLocalKinematics: %v", err)
		}

		// Verify zero #0 HEARTBEATs were emitted across all +50..+1599ms operations!
		setClock(1599 * time.Millisecond)
		sw.mu.Lock()
		_ = sw.sendAllHeartbeatsLocked(t0.Add(1599 * time.Millisecond))
		sw.mu.Unlock()
		if sw.Stats().SentHeartbeats != hbBaseline {
			t.Fatalf("leaked %d #0 HEARTBEAT(s) before 1600ms holdoff", sw.Stats().SentHeartbeats-hbBaseline)
		}
		for _, m := range readDecodedMessages(t, sink) {
			if _, isHB := m.(mavcodec.Heartbeat); isHB {
				t.Fatalf("decoded unexpected wire #0 HEARTBEAT during holdoff: %+v", m)
			}
		}

		// At exact +1600ms deadline, periodic sendAllHeartbeatsLocked clears holdoff and emits the updated #0 HEARTBEAT!
		setClock(1600 * time.Millisecond)
		sw.mu.Lock()
		_ = sw.sendAllHeartbeatsLocked(t0.Add(1600 * time.Millisecond))
		sw.mu.Unlock()
		if sw.Stats().SentHeartbeats != hbBaseline+1 {
			t.Fatalf("SentHeartbeats at +1600ms = %d, want %d", sw.Stats().SentHeartbeats, hbBaseline+1)
		}
	})

	t.Run("hardware preemption and hardware restores override active holdoff immediately and clear deadline", func(t *testing.T) {
		hooks := []struct {
			name string
			call func(*Swarm) error
			auth mavcodec.ControlAuthority
		}{
			{"PulseCRSFOverride", func(s *Swarm) error { return s.PulseCRSFOverride(1) }, mavcodec.AuthorityDirectCRSFOverride},
			{"RestoreCompanionTeleop", func(s *Swarm) error { return s.RestoreCompanionTeleop(1) }, mavcodec.AuthorityCompanionTeleop},
			{"TriggerTrunkPull", func(s *Swarm) error { return s.TriggerTrunkPull(1) }, mavcodec.AuthorityMCUFailsafe},
			{"RestoreTrunkHealth", func(s *Swarm) error { return s.RestoreTrunkHealth(1) }, mavcodec.AuthorityCompanionTeleop},
		}
		for _, tc := range hooks {
			t.Run(tc.name, func(t *testing.T) {
				sw, sink, peer, _, setClock := newHoldoffFixture(t, mavcodec.LinkTierMeshSupervisory)
				if err := sw.SetDropCommandAck(1, 1); err != nil {
					t.Fatalf("SetDropCommandAck: %v", err)
				}
				sendCmd(t, sink, peer, 1, mavcodec.CommandLong{
					TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim,
				})
				waitHoldMode := time.Now().Add(500 * time.Millisecond)
				for time.Now().Before(waitHoldMode) {
					if st, _ := sw.VehicleState(1); st.Mode == mavcodec.ModeHoldPosition {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				if st, _ := sw.VehicleState(1); st.Mode != mavcodec.ModeHoldPosition {
					t.Fatalf("%s: timed out waiting for dropped-ACK Hold mode: %+v", tc.name, st)
				}
				hbBefore := sw.Stats().SentHeartbeats
				setClock(200 * time.Millisecond) // well inside 3600ms supervisory holdoff

				if err := tc.call(sw); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				if sw.Stats().SentHeartbeats != hbBefore+1 {
					t.Fatalf("%s did not emit immediate hardware #0 HEARTBEAT during holdoff (%d -> %d)",
						tc.name, hbBefore, sw.Stats().SentHeartbeats)
				}
				sawAuthHB := false
				for _, m := range readDecodedMessages(t, sink) {
					if hb, isHB := m.(mavcodec.Heartbeat); isHB {
						if vh, hErr := mavcodec.DecodeHeartbeat(hb); hErr == nil && vh.Custom.ControlAuthority == tc.auth {
							sawAuthHB = true
						}
					}
				}
				if !sawAuthHB {
					t.Fatalf("%s: did not decode wire HEARTBEAT with authority %v", tc.name, tc.auth)
				}
				// Verify deadline was cleared so a subsequent ordinary burst at +300ms also emits a HEARTBEAT!
				setClock(300 * time.Millisecond)
				hbAfterPreempt := sw.Stats().SentHeartbeats
				if err := sw.SetClockSyncLocked(1, false); err != nil {
					t.Fatalf("SetClockSyncLocked after %s: %v", tc.name, err)
				}
				if sw.Stats().SentHeartbeats != hbAfterPreempt+1 {
					t.Fatalf("%s failed to clear suppressHeartbeatUntil for subsequent updates", tc.name)
				}
			})
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestPausedVehicleRemainsStationaryAcrossBetweenTickControlChangesOrbitAndLinearMotion(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	t0 := time.Date(2026, 12, 28, 20, 0, 0, 0, time.UTC)
	cur := t0
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return cur
	}
	advanceClock := func(d time.Duration) time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		cur = cur.Add(d)
		return cur
	}

	sw, err := Start(context.Background(), Config{
		TargetAddr:   sink.LocalAddr().String(),
		KinematicsHz: 1.0,
		HeartbeatHz:  1.0,
		Now:          nowFn,
		Peers: []PeerSpec{
			{SysID: 1, Domain: mavcodec.DomainQuadcopter, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeAutonomousVelocity},
			{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeTeleopVelocity, NED: &[3]float64{10, -5, 0}},
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sw.Stop(context.Background()) }()

	// Put Rover #2 into linear motion [3.0, -1.5, 0] m/s before pausing both vehicles at t=0.
	if err := sw.SetVehicleLocalKinematics(2, [3]float64{10, -5, 0}, [3]float64{3.0, -1.5, 0}); err != nil {
		t.Fatalf("SetVehicleLocalKinematics(2): %v", err)
	}
	if err := sw.SetPeriodicTelemetryPaused(1, true); err != nil {
		t.Fatalf("pause(1): %v", err)
	}
	if err := sw.SetPeriodicTelemetryPaused(2, true); err != nil {
		t.Fatalf("pause(2): %v", err)
	}

	quadStart, _ := sw.VehicleState(1)
	roverStart, _ := sw.VehicleState(2)
	if quadStart.NED != ([3]float64{-70, -70, -30}) || roverStart.NED != ([3]float64{10, -5, 0}) {
		t.Fatalf("unexpected initial NEDs: quad=%v rover=%v", quadStart.NED, roverStart.NED)
	}

	// Exercise every between-tick control & hardware hook across +500ms increments while paused:
	// neither autonomous-orbit Quadcopter #1 nor linear-velocity Rover #2 may move!
	steps := []struct {
		name string
		fn   func() error
	}{
		{"SetVehicleLinkTier(mesh-high-rate)", func() error {
			if err := sw.SetVehicleLinkTier(1, mavcodec.LinkTierMeshHighRate); err != nil {
				return err
			}
			return sw.SetVehicleLinkTier(2, mavcodec.LinkTierMeshHighRate)
		}},
		{"SetClockSyncLocked(false)", func() error {
			if err := sw.SetClockSyncLocked(1, false); err != nil {
				return err
			}
			return sw.SetClockSyncLocked(2, false)
		}},
		{"PulseCRSFOverride", func() error {
			if err := sw.PulseCRSFOverride(1); err != nil {
				return err
			}
			return sw.PulseCRSFOverride(2)
		}},
		{"RestoreCompanionTeleop", func() error {
			if err := sw.RestoreCompanionTeleop(1); err != nil {
				return err
			}
			return sw.RestoreCompanionTeleop(2)
		}},
		{"TriggerTrunkPull", func() error {
			if err := sw.TriggerTrunkPull(1); err != nil {
				return err
			}
			return sw.TriggerTrunkPull(2)
		}},
		{"RestoreTrunkHealth", func() error {
			if err := sw.RestoreTrunkHealth(1); err != nil {
				return err
			}
			return sw.RestoreTrunkHealth(2)
		}},
	}
	for _, step := range steps {
		advanceClock(500 * time.Millisecond)
		if err := step.fn(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		qNow, _ := sw.VehicleState(1)
		rNow, _ := sw.VehicleState(2)
		if qNow.NED != quadStart.NED || rNow.NED != roverStart.NED {
			t.Fatalf("paused vehicle moved during %s: quad %v->%v, rover %v->%v",
				step.name, quadStart.NED, qNow.NED, roverStart.NED, rNow.NED)
		}
	}

	// Re-enter autonomous orbit on #1 and linear motion [3.0, -1.5, 0] on #2 while STILL paused,
	// advance +600ms while paused, then unpause and advance +200ms after unpause:
	// displacement MUST equal strictly the +200ms post-unpause window!
	sw.mu.Lock()
	v1 := sw.vehicles[1]
	_, _ = applyCommandLocked(v1, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
		Param1: 1, Param2: float32(uint32(0xB1000200)),
	}, nowFn())
	sw.mu.Unlock()
	if err := sw.SetVehicleLocalKinematics(2, [3]float64{10, -5, 0}, [3]float64{3.0, -1.5, 0}); err != nil {
		t.Fatalf("SetVehicleLocalKinematics(2, linear while paused): %v", err)
	}
	advanceClock(600 * time.Millisecond)
	if err := sw.SetPeriodicTelemetryPaused(1, false); err != nil {
		t.Fatalf("unpause(1): %v", err)
	}
	if err := sw.SetPeriodicTelemetryPaused(2, false); err != nil {
		t.Fatalf("unpause(2): %v", err)
	}
	qAtUnpause, _ := sw.VehicleState(1)
	rAtUnpause, _ := sw.VehicleState(2)
	if qAtUnpause.NED != quadStart.NED || rAtUnpause.NED != roverStart.NED {
		t.Fatalf("vehicle moved across paused window before unpause: quad=%v rover=%v", qAtUnpause.NED, rAtUnpause.NED)
	}

	// Advance +200ms while unpaused and integrate motion explicitly:
	tAfter200 := advanceClock(200 * time.Millisecond)
	sw.mu.Lock()
	sw.advanceAllMotionLocked(tAfter200)
	sw.mu.Unlock()

	qResumed, _ := sw.VehicleState(1)
	rResumed, _ := sw.VehicleState(2)
	// Exact 200ms closed-form orbit step from phase=0: dN = 20*sin(0.05), dE = 20*(1-cos(0.05)).
	wantQuadN := -70.0 + 20.0*math.Sin(0.25*0.2)
	wantQuadE := -70.0 + 20.0*(1.0-math.Cos(0.25*0.2))
	if math.Abs(qResumed.NED[0]-wantQuadN) > 1e-6 || math.Abs(qResumed.NED[1]-wantQuadE) > 1e-6 {
		t.Fatalf("resumed orbit after 200ms = %v, want [%.6f %.6f -30]", qResumed.NED, wantQuadN, wantQuadE)
	}
	// Exact 200ms linear step at [3.0, -1.5, 0] m/s: [10 + 0.6, -5 - 0.3, 0] = [10.6, -5.3, 0].
	if math.Abs(rResumed.NED[0]-10.6) > 1e-6 || math.Abs(rResumed.NED[1]+5.3) > 1e-6 || rResumed.NED[2] != 0 {
		t.Fatalf("resumed linear motion after 200ms = %v, want [10.6 -5.3 0]", rResumed.NED)
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestWireProjectionBoundsAcrossStartAddPeerAndSetVehicleLocalKinematics(t *testing.T) {
	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	// 1. Start / resolveConfig rejects out-of-range OriginLLA altitude and PeerSpec float32 / int32 mm overflows,
	//    and accepts exact boundary values on the valid side.
	badStartConfigs := []struct {
		name string
		cfg  Config
	}{
		{
			name: "OriginLLA altitude > MaxInt32 mm",
			cfg:  Config{TargetAddr: sink.LocalAddr().String(), HasOriginLLA: true, OriginLLA: [3]float64{37.7749, -122.4194, 2_147_483.648}},
		},
		{
			name: "OriginLLA altitude + default Quadcopter +30m > MaxInt32 mm",
			cfg:  Config{TargetAddr: sink.LocalAddr().String(), HasOriginLLA: true, OriginLLA: [3]float64{37.7749, -122.4194, 2_147_460.0}},
		},
		{
			name: "PeerSpec down=-2,200,000m overflows int32 mm",
			cfg: Config{TargetAddr: sink.LocalAddr().String(), Peers: []PeerSpec{{
				SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, -2_200_000},
			}}},
		},
		{
			name: "PeerSpec MSL alt 2,147,483.648m (down=-2,147,473.648m at +10m origin) overflows MaxInt32 mm",
			cfg: Config{TargetAddr: sink.LocalAddr().String(), Peers: []PeerSpec{{
				SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, -2_147_473.648},
			}}},
		},
		{
			name: "PeerSpec RelativeAlt 2,147,483.648m at -20m origin overflows MaxInt32 mm",
			cfg: Config{
				TargetAddr: sink.LocalAddr().String(), HasOriginLLA: true, OriginLLA: [3]float64{37.7749, -122.4194, -20.0},
				Peers: []PeerSpec{{SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, -2_147_483.648}}},
			},
		},
		{
			name: "PeerSpec RelativeAlt -2,147,483.649m (down=+2,147,483.649m at +10m origin) overflows MinInt32 mm",
			cfg: Config{TargetAddr: sink.LocalAddr().String(), Peers: []PeerSpec{{
				SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, 2_147_483.649},
			}}},
		},
		{
			name: "PeerSpec north=1e39 overflows float32",
			cfg: Config{TargetAddr: sink.LocalAddr().String(), Peers: []PeerSpec{{
				SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{1e39, 0, 0},
			}}},
		},
		{
			name: "PeerSpec east=-1e39 overflows float32",
			cfg: Config{TargetAddr: sink.LocalAddr().String(), Peers: []PeerSpec{{
				SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, -1e39, 0},
			}}},
		},
	}
	for _, tc := range badStartConfigs {
		if _, err := resolveConfig(tc.cfg); err == nil {
			t.Fatalf("%s: expected resolveConfig error, got nil", tc.name)
		}
	}

	// Valid adjacent boundaries in resolveConfig MUST succeed:
	validStartBoundaries := []Config{
		{
			TargetAddr: sink.LocalAddr().String(),
			Peers:      []PeerSpec{{SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, -2_147_473.647}}},
		},
		{
			TargetAddr: sink.LocalAddr().String(), HasOriginLLA: true, OriginLLA: [3]float64{37.7749, -122.4194, -20.0},
			Peers: []PeerSpec{{SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, -2_147_483.647}}},
		},
		{
			TargetAddr: sink.LocalAddr().String(),
			Peers:      []PeerSpec{{SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, 2_147_483.648}}},
		},
		{
			TargetAddr: sink.LocalAddr().String(),
			Peers:      []PeerSpec{{SysID: 1, Domain: mavcodec.DomainQuadcopter, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{math.MaxFloat32, -math.MaxFloat32, 0}}},
		},
	}
	for i, cfg := range validStartBoundaries {
		if _, err := resolveConfig(cfg); err != nil {
			t.Fatalf("validStartBoundaries[%d] unexpectedly failed: %v", i, err)
		}
	}

	// 2. Live Swarm: verify AddPeer and SetVehicleLocalKinematics reject out-of-range inputs with ZERO partial
	//    datagrams and ZERO state mutation (even from ModeAutonomousVelocity where a valid call emits #0 + #32 + #33),
	//    and accept adjacent in-range boundaries with matching #32 and #33 wire values!
	sw, err := Start(context.Background(), Config{
		TargetAddr:   sink.LocalAddr().String(),
		KinematicsHz: 1.0,
		HeartbeatHz:  0.2,
		Peers: []PeerSpec{{
			SysID:    1,
			Domain:   mavcodec.DomainQuadcopter,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeAutonomousVelocity,
		}},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sw.Stop(context.Background()) }()
	if err := sw.SetPeriodicTelemetryPaused(1, true); err != nil {
		t.Fatalf("pause(1): %v", err)
	}

	// Drain initial burst.
	buf := make([]byte, 512)
	for {
		_ = sink.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
		if _, _, rErr := sink.ReadFromUDP(buf); rErr != nil {
			break
		}
	}

	statsBefore := sw.Stats()
	stateBefore, _ := sw.VehicleState(1)

	for _, badAdd := range []PeerSpec{
		{SysID: 2, Domain: mavcodec.DomainRover, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{1e39, 0, 0}},
		{SysID: 2, Domain: mavcodec.DomainRover, Mode: mavcodec.ModeDisarmed, NED: &[3]float64{0, 0, -2_200_000}},
	} {
		if _, err := sw.AddPeer(badAdd); err == nil {
			t.Fatalf("expected AddPeer(%+v) to fail", badAdd)
		}
	}
	for _, badKin := range []struct {
		name string
		ned  [3]float64
		vel  [3]float64
	}{
		{"Vx=+327.68 (>MaxInt16 cm/s)", [3]float64{10, 20, -30}, [3]float64{327.68, 0, 0}},
		{"Vy=-327.69 (<MinInt16 cm/s)", [3]float64{10, 20, -30}, [3]float64{0, -327.69, 0}},
		{"Vz=+400 (>MaxInt16 cm/s)", [3]float64{10, 20, -30}, [3]float64{0, 0, 400}},
		{"reviewer triple [327.68,-327.69,400]", [3]float64{10, 20, -30}, [3]float64{327.68, -327.69, 400}},
		{"north=1e39 (>MaxFloat32)", [3]float64{1e39, 0, -30}, [3]float64{0, 0, 0}},
		{"down=-2,200,000m (>MaxInt32 mm)", [3]float64{0, 0, -2_200_000}, [3]float64{0, 0, 0}},
		{"down=+2,147,483.649m (<MinInt32 mm)", [3]float64{0, 0, 2_147_483.649}, [3]float64{0, 0, 0}},
	} {
		if err := sw.SetVehicleLocalKinematics(1, badKin.ned, badKin.vel); err == nil {
			t.Fatalf("%s: expected SetVehicleLocalKinematics error, got nil", badKin.name)
		}
	}

	// Confirm zero datagrams emitted and zero state mutation across all rejected AddPeer & SetVehicleLocalKinematics calls!
	if sw.Stats() != statsBefore {
		t.Fatalf("rejected inputs emitted partial packets: stats %+v -> %+v", statsBefore, sw.Stats())
	}
	if gotState, _ := sw.VehicleState(1); gotState != stateBefore {
		t.Fatalf("rejected inputs mutated vehicle state: %+v -> %+v", stateBefore, gotState)
	}

	// Adjacent in-range boundary velocity [327.67, -327.68, -123.45] m/s and NED [125.5, -250.25, -450.75] m
	// MUST succeed and emit agreeing #32 LOCAL_POSITION_NED and #33 GLOBAL_POSITION_INT frames!
	if err := sw.SetVehicleLocalKinematics(1, [3]float64{125.5, -250.25, -450.75}, [3]float64{327.67, -327.68, -123.45}); err != nil {
		t.Fatalf("valid boundary SetVehicleLocalKinematics failed: %v", err)
	}
	var (
		gotLP *mavcodec.LocalPositionNED
		gotGP *mavcodec.GlobalPositionInt
	)
	readDeadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(readDeadline) && (gotLP == nil || gotGP == nil) {
		_ = sink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
		n, _, rErr := sink.ReadFromUDP(buf)
		if rErr != nil {
			continue
		}
		f, dErr := mavcodec.DecodeFrame(buf[:n])
		if dErr != nil {
			continue
		}
		switch m := f.Message.(type) {
		case mavcodec.LocalPositionNED:
			cp := m
			gotLP = &cp
		case mavcodec.GlobalPositionInt:
			cp := m
			gotGP = &cp
		}
	}
	if gotLP == nil || gotGP == nil {
		t.Fatalf("missing #32/#33 frames for valid boundary override: lp=%v gp=%v", gotLP, gotGP)
	}
	if gotGP.Vx != 32767 || gotGP.Vy != -32768 || gotGP.Vz != -12345 {
		t.Fatalf("#33 GLOBAL_POSITION_INT velocities = [%d, %d, %d] cm/s, want [32767, -32768, -12345]",
			gotGP.Vx, gotGP.Vy, gotGP.Vz)
	}
	if math.Abs(float64(gotLP.Vx)-float64(gotGP.Vx)/100.0) > 0.01 ||
		math.Abs(float64(gotLP.Vy)-float64(gotGP.Vy)/100.0) > 0.01 ||
		math.Abs(float64(gotLP.Vz)-float64(gotGP.Vz)/100.0) > 0.01 {
		t.Fatalf("#32 vel [%v,%v,%v] disagrees with #33 vel [%d,%d,%d] cm/s",
			gotLP.Vx, gotLP.Vy, gotLP.Vz, gotGP.Vx, gotGP.Vy, gotGP.Vz)
	}
	if gotGP.RelativeAlt != 450_750 || gotGP.Alt != 460_750 || math.Abs(float64(-gotLP.Z)*1000.0-float64(gotGP.RelativeAlt)) > 1.0 {
		t.Fatalf("#32 Z=%v vs #33 Alt=%d RelativeAlt=%d mm", gotLP.Z, gotGP.Alt, gotGP.RelativeAlt)
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestPeriodicWireBoundsSkipEvolvedOverflowContinueHealthyPeersAndResume(t *testing.T) {
	type peerFrameCounts struct {
		sysStatus int
		attitude  int
		localPos  int
		globalPos int
		lastLP    mavcodec.LocalPositionNED
		lastGP    mavcodec.GlobalPositionInt
	}

	drainBySender := func(t *testing.T, sink *net.UDPConn) map[string]peerFrameCounts {
		t.Helper()
		out := make(map[string]peerFrameCounts)
		buf := make([]byte, 512)
		for {
			_ = sink.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
			n, from, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				return out
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			key := normalizeUDPAddrPort(from).String()
			c := out[key]
			switch m := f.Message.(type) {
			case mavcodec.SysStatus:
				c.sysStatus++
			case mavcodec.AttitudeQuaternion:
				c.attitude++
			case mavcodec.LocalPositionNED:
				c.localPos++
				c.lastLP = m
			case mavcodec.GlobalPositionInt:
				c.globalPos++
				c.lastGP = m
			}
			out[key] = c
		}
	}

	sendCmdAwaitAck := func(t *testing.T, sink *net.UDPConn, peer *net.UDPAddr, seq uint8, cmd mavcodec.CommandLong) {
		t.Helper()
		raw, err := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence: seq, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner, Message: cmd,
		})
		if err != nil {
			t.Fatalf("EncodeFrame: %v", err)
		}
		if _, err := sink.WriteToUDP(raw, peer); err != nil {
			t.Fatalf("WriteToUDP: %v", err)
		}
		buf := make([]byte, 512)
		deadline := time.Now().Add(600 * time.Millisecond)
		for time.Now().Before(deadline) {
			_ = sink.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
			n, from, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			if normalizeUDPAddrPort(from) != normalizeUDPAddrPort(peer) {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			if ack, ok := f.Message.(mavcodec.CommandAck); ok && ack.Command == cmd.Command {
				if ack.Result != mavcodec.MAVResultAccepted {
					t.Fatalf("cmd %d Result = %d, want ACCEPTED", cmd.Command, ack.Result)
				}
				return
			}
		}
		t.Fatalf("timed out waiting for ACCEPTED ACK on cmd %d from %v", cmd.Command, peer)
	}

	t.Run("evolved drift velocity and integrated altitude overflow skip #32/#33 pair with SendErrors++, continue primary and added peers, and resume on valid update", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		t0 := time.Date(2026, 12, 28, 22, 0, 0, 0, time.UTC)
		cur := t0
		var clockMu sync.Mutex
		nowFn := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return cur
		}
		advanceClock := func(d time.Duration) time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			cur = cur.Add(d)
			return cur
		}

		// Use MinKinematicsHz (1 Hz) and pause/tick deterministically under lock so real wall-clock
		// tickers cannot interleave with controlled-clock progression.
		sw, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 1.0,
			HeartbeatHz:  0.2,
			Now:          nowFn,
			Peers: []PeerSpec{
				{SysID: 1, Domain: mavcodec.DomainQuadcopter, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeAutonomousVelocity},
				{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeAutonomousVelocity},
				{SysID: 3, Domain: mavcodec.DomainSurfaceBoat, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeAutonomousVelocity},
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sw.Stop(context.Background()) }()

		addedAP, err := sw.AddPeer(PeerSpec{
			SysID:    4,
			Domain:   mavcodec.DomainSurfaceBoat,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeTeleopVelocity,
			NED:      &[3]float64{5, 5, 0},
		})
		if err != nil {
			t.Fatalf("AddPeer(4): %v", err)
		}
		p1AP, _ := sw.VehicleLocalAddr(1)
		p2AP, _ := sw.VehicleLocalAddr(2)
		p3AP, _ := sw.VehicleLocalAddr(3)
		p1Key, p2Key, p3Key, p4Key := p1AP.String(), p2AP.String(), p3AP.String(), addedAP.String()
		p1UDP := net.UDPAddrFromAddrPort(p1AP)
		p4UDP := net.UDPAddrFromAddrPort(addedAP)
		_ = drainBySender(t, sink)

		// History A (continuous): Quadcopter #1 admitted at Vx=+327.67 m/s, then USER_1 adds +1.0 m/s North wind -> +328.67 m/s.
		if err := sw.SetVehicleLocalKinematics(1, [3]float64{0, 0, -30}, [3]float64{327.67, 0, 0}); err != nil {
			t.Fatalf("SetVehicleLocalKinematics(1, 327.67): %v", err)
		}
		_ = drainBySender(t, sink)
		if sw.Stats().SendErrors != 0 {
			t.Fatalf("unexpected SendErrors after valid override: %d", sw.Stats().SendErrors)
		}
		sendCmdAwaitAck(t, sink, p1UDP, 1, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param3: 1.0, Param4: 0, Param5: -1,
		})
		_ = drainBySender(t, sink)

		tAt1s := advanceClock(time.Second)
		errsBeforeA := sw.Stats().SendErrors
		sw.mu.Lock()
		sw.advanceAllMotionLocked(tAt1s)
		_ = sw.sendAllKinematicsLocked(tAt1s)
		sw.mu.Unlock()

		byPeerA := drainBySender(t, sink)
		if sw.Stats().SendErrors != errsBeforeA+1 {
			t.Fatalf("History A SendErrors = %d, want %d", sw.Stats().SendErrors, errsBeforeA+1)
		}
		if byPeerA[p1Key].sysStatus != 1 || byPeerA[p1Key].attitude != 1 || byPeerA[p1Key].localPos != 0 || byPeerA[p1Key].globalPos != 0 {
			t.Fatalf("History A peer 1 counts = %+v, want #1/#31 emitted and #32/#33 skipped", byPeerA[p1Key])
		}
		for _, healthyKey := range []string{p2Key, p3Key, p4Key} {
			if byPeerA[healthyKey].localPos < 1 || byPeerA[healthyKey].globalPos < 1 {
				t.Fatalf("History A healthy peer %s starved by peer 1 error: %+v", healthyKey, byPeerA[healthyKey])
			}
		}

		// History A2 (pause/resume + added peer negative velocity overflow):
		// Clear drift on #1 -> #1 immediately resumes #32/#33; meanwhile push added peer #4 to Vy=-327.68 m/s via #84
		// + USER_1 East current -1.0 m/s -> -328.68 m/s, pause/resume #1, and verify #1 emits #32/#33 while #4 skips #32/#33!
		if err := sw.SetPeriodicTelemetryPaused(1, true); err != nil {
			t.Fatalf("pause(1): %v", err)
		}
		_ = advanceClock(400 * time.Millisecond)
		if err := sw.SetPeriodicTelemetryPaused(1, false); err != nil {
			t.Fatalf("unpause(1): %v", err)
		}
		sendCmdAwaitAck(t, sink, p1UDP, 2, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param3: 0, Param4: 0, Param5: -1,
		})

		raw84, err := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence: 3, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TargetSystem: 4, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
				TypeMask: PositionTargetVelocityYawRateMask, Vy: -327.68,
			},
		})
		if err != nil {
			t.Fatalf("EncodeFrame #84: %v", err)
		}
		_, _ = sink.WriteToUDP(raw84, p4UDP)
		sendCmdAwaitAck(t, sink, p4UDP, 4, mavcodec.CommandLong{
			TargetSystem: 4, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param3: 0, Param4: -1.0, Param5: -1,
		})
		_ = drainBySender(t, sink)

		tAtA2 := advanceClock(100 * time.Millisecond)
		errsBeforeA2 := sw.Stats().SendErrors
		sw.mu.Lock()
		sw.advanceAllMotionLocked(tAtA2)
		_ = sw.sendAllKinematicsLocked(tAtA2)
		sw.mu.Unlock()

		byPeerA2 := drainBySender(t, sink)
		if sw.Stats().SendErrors != errsBeforeA2+1 {
			t.Fatalf("History A2 SendErrors = %d, want %d", sw.Stats().SendErrors, errsBeforeA2+1)
		}
		if byPeerA2[p1Key].localPos != 1 || byPeerA2[p1Key].globalPos != 1 || byPeerA2[p1Key].lastGP.Vx != 32767 {
			t.Fatalf("History A2 peer 1 did not resume agreeing #32/#33 after drift clear: %+v", byPeerA2[p1Key])
		}
		if byPeerA2[p4Key].sysStatus != 1 || byPeerA2[p4Key].attitude != 1 || byPeerA2[p4Key].localPos != 0 || byPeerA2[p4Key].globalPos != 0 {
			t.Fatalf("History A2 added peer 4 counts = %+v, want #32/#33 skipped", byPeerA2[p4Key])
		}
		// Restore added peer 4 via Hold Position -> added peer 4 resumes #32/#33 on next tick!
		sendCmdAwaitAck(t, sink, p4UDP, 5, mavcodec.CommandLong{
			TargetSystem: 4, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim,
		})

		// History B (altitude integration past MaxInt32 mm, both continuous and after pause/resume, then recovery):
		if err := sw.SetVehicleLocalKinematics(1, [3]float64{0, 0, -2_147_473.647}, [3]float64{0, 0, -10}); err != nil {
			t.Fatalf("SetVehicleLocalKinematics(1, MaxInt32 edge): %v", err)
		}
		if err := sw.SetPeriodicTelemetryPaused(1, true); err != nil {
			t.Fatalf("pause(1) before alt evolution: %v", err)
		}
		_ = advanceClock(300 * time.Millisecond)
		if err := sw.SetPeriodicTelemetryPaused(1, false); err != nil {
			t.Fatalf("unpause(1) before alt evolution: %v", err)
		}
		_ = drainBySender(t, sink)

		tAtAlt := advanceClock(time.Second)
		errsBeforeB := sw.Stats().SendErrors
		sw.mu.Lock()
		sw.advanceAllMotionLocked(tAtAlt)
		_ = sw.sendAllKinematicsLocked(tAtAlt)
		sw.mu.Unlock()

		byPeerB := drainBySender(t, sink)
		if sw.Stats().SendErrors != errsBeforeB+1 {
			t.Fatalf("History B SendErrors = %d, want %d", sw.Stats().SendErrors, errsBeforeB+1)
		}
		if byPeerB[p1Key].localPos != 0 || byPeerB[p1Key].globalPos != 0 {
			t.Fatalf("History B peer 1 emitted clipped altitude #32/#33: %+v", byPeerB[p1Key])
		}
		for _, healthyKey := range []string{p2Key, p3Key, p4Key} {
			if byPeerB[healthyKey].localPos < 1 || byPeerB[healthyKey].globalPos < 1 {
				t.Fatalf("History B healthy peer %s missing #32/#33: %+v", healthyKey, byPeerB[healthyKey])
			}
		}

		// Recovery via valid SetVehicleLocalKinematics restores #1 immediately AND on subsequent periodic ticks:
		errsBeforeRecover := sw.Stats().SendErrors
		if err := sw.SetVehicleLocalKinematics(1, [3]float64{15, -25, -80}, [3]float64{4.5, -2.25, 1.0}); err != nil {
			t.Fatalf("recovery SetVehicleLocalKinematics: %v", err)
		}
		tAfterRecover := advanceClock(100 * time.Millisecond)
		sw.mu.Lock()
		sw.advanceAllMotionLocked(tAfterRecover)
		_ = sw.sendAllKinematicsLocked(tAfterRecover)
		sw.mu.Unlock()

		byPeerRec := drainBySender(t, sink)
		if sw.Stats().SendErrors != errsBeforeRecover {
			t.Fatalf("unexpected SendErrors after valid recovery: %d -> %d", errsBeforeRecover, sw.Stats().SendErrors)
		}
		if byPeerRec[p1Key].localPos < 2 || byPeerRec[p1Key].globalPos < 2 || byPeerRec[p1Key].lastGP.Alt != 90_000-100 || byPeerRec[p1Key].lastGP.RelativeAlt != 80_000-100 {
			t.Fatalf("peer 1 failed to resume agreeing #32/#33 after recovery: %+v", byPeerRec[p1Key])
		}
	})

	t.Run("positive and negative evolved wire bounds on all 6 components skip #32/#33 without starving siblings", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		t0 := time.Date(2026, 12, 28, 22, 30, 0, 0, time.UTC)
		sw, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 1.0,
			HeartbeatHz:  0.2,
			Now:          func() time.Time { return t0 },
			Peers: []PeerSpec{
				{SysID: 1, Domain: mavcodec.DomainQuadcopter, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition},
				{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition},
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sw.Stop(context.Background()) }()

		p1AP, _ := sw.VehicleLocalAddr(1)
		p2AP, _ := sw.VehicleLocalAddr(2)
		p1Key, p2Key := p1AP.String(), p2AP.String()
		_ = drainBySender(t, sink)

		componentOverflows := []struct {
			name string
			ned  [3]float64
			vel  [3]float64
		}{
			{"+North > MaxFloat32", [3]float64{3.5e38, 0, -10}, [3]float64{}},
			{"-North < -MaxFloat32", [3]float64{-3.5e38, 0, -10}, [3]float64{}},
			{"+East > MaxFloat32", [3]float64{0, 3.5e38, -10}, [3]float64{}},
			{"-East < -MaxFloat32", [3]float64{0, -3.5e38, -10}, [3]float64{}},
			{"+Alt/-Down > MaxInt32 mm", [3]float64{0, 0, -2_147_473.648}, [3]float64{}},
			{"-RelativeAlt/+Down < MinInt32 mm", [3]float64{0, 0, 2_147_483.649}, [3]float64{}},
			{"+Vx > MaxInt16 cm/s", [3]float64{0, 0, -10}, [3]float64{327.68, 0, 0}},
			{"-Vx < MinInt16 cm/s", [3]float64{0, 0, -10}, [3]float64{-327.69, 0, 0}},
			{"+Vy > MaxInt16 cm/s", [3]float64{0, 0, -10}, [3]float64{0, 327.68, 0}},
			{"-Vy < MinInt16 cm/s", [3]float64{0, 0, -10}, [3]float64{0, -327.69, 0}},
			{"+Vz > MaxInt16 cm/s", [3]float64{0, 0, -10}, [3]float64{0, 0, 327.68}},
			{"-Vz < MinInt16 cm/s", [3]float64{0, 0, -10}, [3]float64{0, 0, -327.69}},
		}
		for _, tc := range componentOverflows {
			errsBefore := sw.Stats().SendErrors
			sw.mu.Lock()
			sw.vehicles[1].ned = tc.ned
			sw.vehicles[1].vel = tc.vel
			_ = sw.sendAllKinematicsLocked(t0)
			sw.mu.Unlock()

			byPeer := drainBySender(t, sink)
			if sw.Stats().SendErrors != errsBefore+1 {
				t.Fatalf("%s: SendErrors = %d, want %d", tc.name, sw.Stats().SendErrors, errsBefore+1)
			}
			if byPeer[p1Key].localPos != 0 || byPeer[p1Key].globalPos != 0 {
				t.Fatalf("%s: peer 1 emitted out-of-range #32/#33: %+v", tc.name, byPeer[p1Key])
			}
			if byPeer[p2Key].localPos != 1 || byPeer[p2Key].globalPos != 1 {
				t.Fatalf("%s: sibling peer 2 did not emit #32/#33: %+v", tc.name, byPeer[p2Key])
			}
		}
	})
}

func makeWaypointItem(seq uint16, northM, eastM float64, originLLA [3]float64) mavcodec.MissionItemInt {
	lla, err := LocalNEDToLLA([3]float64{northM, eastM, 0}, originLLA)
	if err != nil {
		panic(err)
	}
	return mavcodec.MissionItemInt{
		TargetSystem:    2,
		TargetComponent: mavcodec.CompIDAutopilot1,
		Seq:             seq,
		Frame:           mavcodec.MAVFrameGlobalRelativeAltInt,
		Command:         mavcodec.MAVCmdNavWaypoint,
		Current:         0,
		Autocontinue:    1,
		Param1:          0,
		Param2:          0,
		Param3:          0,
		Param4:          0,
		X:               int32(math.Round(lla[0] * 1e7)),
		Y:               int32(math.Round(lla[1] * 1e7)),
		Z:               0,
		MissionType:     mavcodec.MAVMissionTypeMission,
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestUpstreamBBStackPinAndPeerIngressConfigValidation(t *testing.T) {
	if UpstreamBBStackCommit != "c3227154686a562c3871e92086ff9cd938d947a9" {
		t.Fatalf("UpstreamBBStackCommit = %q, want M2.5 c3227154686a562c3871e92086ff9cd938d947a9", UpstreamBBStackCommit)
	}

	rawKey := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(0x31 + i)
	}
	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}

	if _, err := resolveConfig(Config{
		Peers: []PeerSpec{{
			SysID:    2,
			Domain:   mavcodec.DomainRover,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeHoldPosition,
			Ingress:  IngressNetworkSigned,
		}},
	}); err == nil {
		t.Fatal("expected IngressNetworkSigned without Config.SigningKey to fail closed")
	}

	if _, err := resolveConfig(Config{
		SigningKey: key,
		Peers: []PeerSpec{{
			SysID:    2,
			Domain:   mavcodec.DomainRover,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeHoldPosition,
			Ingress:  EdgeIngress(3),
		}},
	}); err == nil {
		t.Fatal("expected out-of-range PeerSpec.Ingress=3 to fail closed")
	}

	for _, ing := range []EdgeIngress{
		IngressLoopbackTrusted,
		IngressNetworkSigned,
		IngressUntrustedNetworkTelemetryOnly,
	} {
		got, err := resolveConfig(Config{
			SigningKey: key,
			Peers: []PeerSpec{{
				SysID:    2,
				Domain:   mavcodec.DomainRover,
				LinkTier: mavcodec.LinkTierSITLLocal,
				Mode:     mavcodec.ModeHoldPosition,
				Ingress:  ing,
			}},
		})
		if err != nil || got.peers[0].Ingress != ing {
			t.Fatalf("resolveConfig(ingress=%d) = (%v, %v), want valid", ing, got, err)
		}
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestMissionValidationOrderUploadTimersRepeatAckAndCancellationBoundaries(t *testing.T) {
	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}
	t0 := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	peerA := missionPeer{sysID: mavcodec.GCSSystemID, compID: mavcodec.CompIDMissionPlanner}
	peerB := missionPeer{sysID: 254, compID: mavcodec.CompIDMissionPlanner}

	t.Run("exact §2 field validation order across all 12 rejection codes and boundary acceptance", func(t *testing.T) {
		base := makeWaypointItem(0, 10, 5, origin)

		// Each case corrupts field K AND field K+1 so swapping validation order returns the wrong error code.
		badOrderCases := []struct {
			name   string
			mutate func(*mavcodec.MissionItemInt)
			want   uint8
		}{
			{
				name: "1_mission_type_before_seq",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.MissionType = mavcodec.MAVMissionTypeFence
					it.Seq = 9
				},
				want: mavcodec.MAVMissionUnsupported,
			},
			{
				name: "2_seq_before_command",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Seq = 1
					it.Command = 999
				},
				want: mavcodec.MAVMissionInvalidSequence,
			},
			{
				name: "3_command_before_frame",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Command = 22
					it.Frame = 0
				},
				want: mavcodec.MAVMissionUnsupported,
			},
			{
				name: "4_frame_before_x_lat",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Frame = mavcodec.MAVFrameLocalNED
					it.X = 900_000_001
				},
				want: mavcodec.MAVMissionUnsupportedFrame,
			},
			{
				name: "5a_x_lat_above_90deg_before_y_lon",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.X = 900_000_001
					it.Y = 1_800_000_001
				},
				want: mavcodec.MAVMissionInvalidParam5X,
			},
			{
				name: "5b_x_lat_below_neg90deg_before_y_lon",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.X = -900_000_001
					it.Y = -1_800_000_001
				},
				want: mavcodec.MAVMissionInvalidParam5X,
			},
			{
				name: "6a_y_lon_above_180deg_before_z",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Y = 1_800_000_001
					it.Z = float32(math.NaN())
				},
				want: mavcodec.MAVMissionInvalidParam6Y,
			},
			{
				name: "6b_y_lon_below_neg180deg_before_z",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Y = -1_800_000_001
					it.Z = float32(math.Inf(1))
				},
				want: mavcodec.MAVMissionInvalidParam6Y,
			},
			{
				name: "7_z_nonfinite_before_param1",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Z = float32(math.NaN())
					it.Param1 = 1.0
				},
				want: mavcodec.MAVMissionInvalidParam7,
			},
			{
				name: "8a_param1_nonzero_before_param2",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param1 = 0.25
					it.Param2 = 0.25
				},
				want: mavcodec.MAVMissionInvalidParam1,
			},
			{
				name: "8b_param1_nan_before_param2",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param1 = float32(math.NaN())
					it.Param2 = -1.0
				},
				want: mavcodec.MAVMissionInvalidParam1,
			},
			{
				name: "9a_param2_below_0_5_before_param3",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param2 = 0.499
					it.Param3 = 1.0
				},
				want: mavcodec.MAVMissionInvalidParam2,
			},
			{
				name: "9b_param2_above_50_before_param3",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param2 = 50.001
					it.Param3 = 1.0
				},
				want: mavcodec.MAVMissionInvalidParam2,
			},
			{
				name: "9c_param2_negative_before_param3",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param2 = -0.5
					it.Param3 = 1.0
				},
				want: mavcodec.MAVMissionInvalidParam2,
			},
			{
				name: "10_param3_nonzero_before_param4",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param3 = 1.0
					it.Param4 = float32(math.Inf(1))
				},
				want: mavcodec.MAVMissionInvalidParam3,
			},
			{
				name: "11a_param4_pos_inf_before_autocontinue",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param4 = float32(math.Inf(1))
					it.Autocontinue = 0
				},
				want: mavcodec.MAVMissionInvalidParam4,
			},
			{
				name: "11b_param4_neg_inf_before_autocontinue",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Param4 = float32(math.Inf(-1))
					it.Autocontinue = 0
				},
				want: mavcodec.MAVMissionInvalidParam4,
			},
			{
				name: "12_autocontinue_not_one",
				mutate: func(it *mavcodec.MissionItemInt) {
					it.Autocontinue = 0
				},
				want: mavcodec.MAVMissionInvalid,
			},
		}
		for _, tc := range badOrderCases {
			var mc missionController
			_ = mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 1})
			it := base
			tc.mutate(&it)
			replies := mc.handleMissionItemInt(t0, peerA, it, origin)
			if len(replies) != 1 {
				t.Fatalf("%s: replies = %v, want 1 MISSION_ACK", tc.name, replies)
			}
			ack, ok := replies[0].(mavcodec.MissionAck)
			if !ok || ack.Type != tc.want {
				t.Fatalf("%s: ack = %+v, want Type=%d", tc.name, replies[0], tc.want)
			}
			if mc.staging != nil || len(mc.store) != 0 {
				t.Fatalf("%s: staging=%v store=%d, want discarded", tc.name, mc.staging, len(mc.store))
			}
		}

		// Boundary valid items: GLOBAL_INT (5) & GLOBAL_RELATIVE_ALT_INT (6), exact ±90°/±180°,
		// Param2 in {0.0, 0.5, 50.0}, Param4 = NaN, Current = 1 (normalized to 0 on commit).
		validBoundary := []mavcodec.MissionItemInt{
			func() mavcodec.MissionItemInt {
				it := base
				it.Seq = 0
				it.Frame = mavcodec.MAVFrameGlobalInt
				it.X = -900_000_000
				it.Y = -1_800_000_000
				it.Param2 = 0.5
				it.Param4 = float32(math.NaN())
				it.Current = 1
				return it
			}(),
			func() mavcodec.MissionItemInt {
				it := base
				it.Seq = 1
				it.Frame = mavcodec.MAVFrameGlobalRelativeAltInt
				it.X = 900_000_000
				it.Y = 1_800_000_000
				it.Param2 = 50.0
				it.Param4 = 180.0
				it.Current = 1
				return it
			}(),
		}
		var mc missionController
		_ = mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 2})
		r0 := mc.handleMissionItemInt(t0, peerA, validBoundary[0], origin)
		if len(r0) != 1 || r0[0].(mavcodec.MissionRequestInt).Seq != 1 {
			t.Fatalf("item 0 reply = %+v, want REQUEST_INT(1)", r0)
		}
		r1 := mc.handleMissionItemInt(t0, peerA, validBoundary[1], origin)
		if len(r1) != 2 || r1[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
			t.Fatalf("item 1 commit replies = %+v, want ACCEPTED + MISSION_CURRENT", r1)
		}
		curr := r1[1].(mavcodec.MissionCurrent)
		if curr.Seq != 0 || curr.Total != 2 || curr.MissionState != mavcodec.MissionStateNotStarted {
			t.Fatalf("commit MISSION_CURRENT = %+v, want seq=0 total=2 NOT_STARTED", curr)
		}
		// Readback confirms Current normalized to 0 and NaN Param4 preserved bitwise.
		dl0 := mc.handleMissionRequestInt(peerA, mavcodec.MissionRequestInt{Seq: 0})[0].(mavcodec.MissionItemInt)
		dl1 := mc.handleMissionRequestInt(peerA, mavcodec.MissionRequestInt{Seq: 1})[0].(mavcodec.MissionItemInt)
		if dl0.Current != 0 || !math.IsNaN(float64(dl0.Param4)) || dl1.Current != 0 || dl1.Param2 != 50.0 {
			t.Fatalf("readback normalization failed: dl0=%+v dl1=%+v", dl0, dl1)
		}
	})

	t.Run("count boundaries (0, 128, 129, non-zero mission_type, Running) and empty download vs #42 65535", func(t *testing.T) {
		var mc missionController
		if emptyCurr := mc.missionCurrentMsg(); emptyCurr.Total != mavcodec.MissionCurrentEmptyTotal ||
			emptyCurr.MissionState != mavcodec.MissionStateNoMission || emptyCurr.Seq != 0 {
			t.Fatalf("empty #42 = %+v, want seq=0 total=65535 NO_MISSION", emptyCurr)
		}
		if listReply := mc.handleMissionRequestList(peerA, mavcodec.MissionRequestList{}); len(listReply) != 1 ||
			listReply[0].(mavcodec.MissionCount).Count != 0 {
			t.Fatalf("empty #43 reply = %+v, want MISSION_COUNT(0)", listReply)
		}
		if oob := mc.handleMissionRequestInt(peerA, mavcodec.MissionRequestInt{Seq: 0}); len(oob) != 1 ||
			oob[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionInvalidSequence {
			t.Fatalf("empty #51(0) = %+v, want INVALID_SEQUENCE", oob)
		}
		if badList := mc.handleMissionRequestList(peerA, mavcodec.MissionRequestList{MissionType: 1}); badList[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionUnsupported {
			t.Fatalf("fence #43 = %+v, want UNSUPPORTED", badList)
		}
		if badReq := mc.handleMissionRequestInt(peerA, mavcodec.MissionRequestInt{MissionType: 1}); badReq[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionUnsupported {
			t.Fatalf("fence #51 = %+v, want UNSUPPORTED", badReq)
		}
		if badClr, ok := mc.handleMissionClearAll(t0, peerA, mavcodec.MissionClearAll{MissionType: 1}); ok || badClr[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionUnsupported {
			t.Fatalf("fence #45 = %+v, want UNSUPPORTED", badClr)
		}
		if badType := mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 1, MissionType: mavcodec.MAVMissionTypeRally}); badType[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionUnsupported {
			t.Fatalf("rally #44 = %+v, want UNSUPPORTED", badType)
		}
		if zeroCnt := mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 0}); zeroCnt[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionInvalid {
			t.Fatalf("count=0 #44 = %+v, want INVALID", zeroCnt)
		}
		if overCnt := mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 129}); overCnt[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionNoSpace {
			t.Fatalf("count=129 #44 = %+v, want NO_SPACE", overCnt)
		}

		// Max 128-waypoint upload commits atomically.
		req0 := mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: MaxMissionItems})
		if len(req0) != 1 || req0[0].(mavcodec.MissionRequestInt).Seq != 0 {
			t.Fatalf("count=128 initial reply = %+v", req0)
		}
		for i := 0; i < MaxMissionItems; i++ {
			it := makeWaypointItem(uint16(i), float64(i*4), 0, origin)
			rep := mc.handleMissionItemInt(t0, peerA, it, origin)
			if i < MaxMissionItems-1 {
				if len(rep) != 1 || rep[0].(mavcodec.MissionRequestInt).Seq != uint16(i+1) {
					t.Fatalf("item %d reply = %+v", i, rep)
				}
			} else {
				if len(rep) != 2 || rep[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted ||
					rep[1].(mavcodec.MissionCurrent).Total != MaxMissionItems {
					t.Fatalf("final 128th item reply = %+v", rep)
				}
			}
		}

		// While Running, both #44 upload and #45 clear return MAV_MISSION_DENIED without altering store.
		_, _, startRes := mc.start(t0, 0, 0, [5]float32{}, [2]float64{0, 0}, mavcodec.DomainRover)
		if startRes != mavcodec.MAVResultAccepted {
			t.Fatalf("start 128-item mission: %d", startRes)
		}
		if upRun := mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 1}); upRun[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionDenied {
			t.Fatalf("#44 while Running = %+v, want DENIED", upRun)
		}
		if clrRun, cleared := mc.handleMissionClearAll(t0, peerA, mavcodec.MissionClearAll{}); cleared ||
			clrRun[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionDenied || len(mc.store) != MaxMissionItems {
			t.Fatalf("#45 while Running = (%+v, %v) store=%d, want DENIED", clrRun, cleared, len(mc.store))
		}
	})

	t.Run("500ms #51 retry, seq < next_seq duplicate preservation without deadline reset, and 1500ms timeout preserving mission A", func(t *testing.T) {
		var mc missionController
		// Commit mission A (1 waypoint at North=25m).
		_ = mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 1})
		wpA := makeWaypointItem(0, 25, 0, origin)
		_ = mc.handleMissionItemInt(t0, peerA, wpA, origin)

		// Begin staging candidate B (2 waypoints) at t0.
		_ = mc.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 2})
		if out := mc.pollUploadTimers(t0.Add(499 * time.Millisecond)); len(out) != 0 {
			t.Fatalf("499ms early retry: %+v", out)
		}
		retry0 := mc.pollUploadTimers(t0.Add(500 * time.Millisecond))
		if len(retry0) != 1 || retry0[0].(mavcodec.MissionRequestInt).Seq != 0 {
			t.Fatalf("500ms retry = %+v, want REQUEST_INT(0)", retry0)
		}

		// Deliver seq=0 at t0+600ms -> deadline for seq=1 is now t0+2100ms.
		tItem0 := t0.Add(600 * time.Millisecond)
		wpB0 := makeWaypointItem(0, 40, 10, origin)
		rep := mc.handleMissionItemInt(tItem0, peerA, wpB0, origin)
		if len(rep) != 1 || rep[0].(mavcodec.MissionRequestInt).Seq != 1 {
			t.Fatalf("seq=0 reply = %+v, want REQUEST_INT(1)", rep)
		}

		// Wrong peer sending seq=1 is ignored silently.
		if wrong := mc.handleMissionItemInt(tItem0.Add(100*time.Millisecond), peerB, makeWaypointItem(1, 50, 10, origin), origin); len(wrong) != 0 {
			t.Fatalf("wrong peer mutated staging: %+v", wrong)
		}

		// Duplicate seq=0 at t0+1400ms with mutated X/Y must be ignored silently, preserving wpB0 AND keeping t0+2100ms timeout!
		dupB0 := makeWaypointItem(0, -99, -99, origin)
		if dupOut := mc.handleMissionItemInt(t0.Add(1400*time.Millisecond), peerA, dupB0, origin); len(dupOut) != 0 {
			t.Fatalf("duplicate seq=0 emitted unexpected frames: %+v", dupOut)
		}
		if mc.staging == nil || mc.staging.items[0].wire.X != wpB0.X || !mc.staging.itemStartedAt.Equal(tItem0) {
			t.Fatalf("duplicate seq=0 corrupted staged item or reset itemStartedAt: %+v", mc.staging)
		}

		// 1ms before t0+2100ms: retries #51(1) at 1100ms and 1600ms, still alive at 2099ms.
		_ = mc.pollUploadTimers(t0.Add(1100 * time.Millisecond))
		_ = mc.pollUploadTimers(t0.Add(1600 * time.Millisecond))
		if pre := mc.pollUploadTimers(t0.Add(2099 * time.Millisecond)); len(pre) != 0 || mc.staging == nil {
			t.Fatalf("expired 1ms early at 2099ms: out=%+v staging=%v", pre, mc.staging)
		}
		// At exact t0+2100ms: emits OPERATION_CANCELLED and preserves mission A!
		exp := mc.pollUploadTimers(t0.Add(2100 * time.Millisecond))
		if len(exp) != 1 || exp[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionOperationCancelled {
			t.Fatalf("2100ms timeout = %+v, want OPERATION_CANCELLED", exp)
		}
		if len(mc.store) != 1 || mc.store[0].wire.X != wpA.X {
			t.Fatalf("timeout altered committed mission A: %+v", mc.store)
		}
	})

	t.Run("repeat-final-ACK recovery and accepted-only invalidation plus all 3 staging cancellation histories", func(t *testing.T) {
		s := &Swarm{}
		rover := seedVehicle(1, 2, mavcodec.LinkTierSITLLocal)
		rover.ned = [3]float64{0, 0, 0}
		rover.lastMotionAt = t0

		// Commit 2-item mission A from peerA (final item has Current=1, Param4=-0.0).
		negZero := float32(math.Copysign(0, -1))
		wp0 := makeWaypointItem(0, 12, 0, origin)
		wp1 := makeWaypointItem(1, 24, 0, origin)
		wp1.Current = 1
		wp1.Param4 = negZero
		_ = rover.mission.handleMissionCount(t0, peerA, mavcodec.MissionCount{Count: 2})
		_ = rover.mission.handleMissionItemInt(t0, peerA, wp0, origin)
		commitOut := rover.mission.handleMissionItemInt(t0, peerA, wp1, origin)
		if len(commitOut) != 2 || commitOut[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
			t.Fatalf("commit A failed: %+v", commitOut)
		}

		// Lost final ACK recovery: resending final item (even with Current=1) from peerA returns ACCEPTED!
		repAck := rover.mission.handleMissionItemInt(t0.Add(100*time.Millisecond), peerA, wp1, origin)
		if len(repAck) != 1 || repAck[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
			t.Fatalf("repeat final item did not re-ACK ACCEPTED: %+v", repAck)
		}
		// Mismatched IEEE-754 sign bit (+0.0 vs -0.0) or wrong peer must NOT re-ACK.
		wp1PosZero := wp1
		wp1PosZero.Param4 = 0.0
		if badBits := rover.mission.handleMissionItemInt(t0.Add(110*time.Millisecond), peerA, wp1PosZero, origin); len(badBits) != 0 {
			t.Fatalf("mismatched +0.0/-0.0 float bits unexpectedly re-ACKed: %+v", badBits)
		}
		if wrongPeer := rover.mission.handleMissionItemInt(t0.Add(120*time.Millisecond), peerB, wp1, origin); len(wrongPeer) != 0 {
			t.Fatalf("wrong peer unexpectedly re-ACKed: %+v", wrongPeer)
		}

		// Rejected commands (disarmed 300, Idle 193(1), invalid #44 count=0/129/fence, fence #45, and 224) preserve repeat-ACK eligibility!
		rover.armed = false
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdMissionStart}, t0); res != mavcodec.MAVResultDenied {
			t.Fatalf("disarmed 300 res = %d, want DENIED", res)
		}
		rover.armed = true
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, t0); res != mavcodec.MAVResultDenied {
			t.Fatalf("Idle 193(1) res = %d, want DENIED", res)
		}
		_ = rover.mission.handleMissionCount(t0, peerB, mavcodec.MissionCount{Count: 0})
		_ = rover.mission.handleMissionCount(t0, peerB, mavcodec.MissionCount{Count: 129})
		_ = rover.mission.handleMissionCount(t0, peerB, mavcodec.MissionCount{Count: 1, MissionType: 1})
		_, _ = rover.mission.handleMissionClearAll(t0, peerB, mavcodec.MissionClearAll{MissionType: 1})
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0}, t0); res != mavcodec.MAVResultAccepted {
			t.Fatalf("224 res = %d, want ACCEPTED", res)
		}
		if stillEligible := rover.mission.handleMissionItemInt(t0.Add(150*time.Millisecond), peerA, wp1, origin); len(stillEligible) != 1 ||
			stillEligible[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
			t.Fatalf("rejected commands or 224 invalidated repeat-ACK eligibility: %+v", stillEligible)
		}

		// History 1: Idle A -> COUNT B (from peerB, stage item 0) -> denied 300 while disarmed leaves staging B intact ->
		// re-arm -> accepted Start 300 runs A, cancels B with #47 OPERATION_CANCELLED to peerB, invalidates repeat-ACK, and ignores late B item!
		_ = rover.mission.handleMissionCount(t0.Add(200*time.Millisecond), peerB, mavcodec.MissionCount{Count: 2})
		_ = rover.mission.handleMissionItemInt(t0.Add(210*time.Millisecond), peerB, makeWaypointItem(0, 50, 0, origin), origin)
		rover.armed = false
		if res, extra, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdMissionStart}, t0.Add(220*time.Millisecond)); res != mavcodec.MAVResultDenied || len(extra) != 0 || rover.mission.staging == nil {
			t.Fatalf("denied 300 disturbed staging B: res=%d extra=%+v staging=%v", res, extra, rover.mission.staging)
		}
		rover.armed = true
		res, extra, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdMissionStart}, t0.Add(230*time.Millisecond))
		if res != mavcodec.MAVResultAccepted || len(extra) != 2 {
			t.Fatalf("Start A during staging B: res=%d extra=%+v", res, extra)
		}
		cancelAck := extra[0].(mavcodec.MissionAck)
		if cancelAck.Type != mavcodec.MAVMissionOperationCancelled || cancelAck.TargetSystem != peerB.sysID {
			t.Fatalf("Start A cancel ACK = %+v, want OPERATION_CANCELLED to peerB", cancelAck)
		}
		if extra[1].(mavcodec.MissionCurrent).MissionState != mavcodec.MissionStateActive {
			t.Fatalf("Start A burst = %+v, want ACTIVE", extra[1])
		}
		if late := rover.mission.handleMissionItemInt(t0.Add(240*time.Millisecond), peerB, makeWaypointItem(1, 60, 0, origin), origin); len(late) != 0 {
			t.Fatalf("late B item after Start A not ignored: %+v", late)
		}

		// History 2: Paused A -> COUNT B (stage item 0) -> denied 193(1) under P4 trunk fault leaves staging B intact ->
		// restore trunk -> accepted Continue 193(1) runs A, emits #47 OPERATION_CANCELLED, and ignores late B item!
		_, _, _ = applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 0}, t0.Add(300*time.Millisecond))
		_ = rover.mission.handleMissionCount(t0.Add(310*time.Millisecond), peerB, mavcodec.MissionCount{Count: 2})
		_ = rover.mission.handleMissionItemInt(t0.Add(320*time.Millisecond), peerB, makeWaypointItem(0, 50, 0, origin), origin)
		rover.flags.CompanionTrunkHealthy = false
		rover.authority = mavcodec.AuthorityMCUFailsafe
		if res, extra, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, t0.Add(330*time.Millisecond)); res != mavcodec.MAVResultDenied || len(extra) != 0 || rover.mission.staging == nil {
			t.Fatalf("denied 193(1) under P4 disturbed staging B: res=%d extra=%+v staging=%v", res, extra, rover.mission.staging)
		}
		rover.flags.CompanionTrunkHealthy = true
		rover.authority = mavcodec.AuthorityCompanionAutonomous
		res, extra, _ = applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, t0.Add(340*time.Millisecond))
		if res != mavcodec.MAVResultAccepted || len(extra) != 2 || extra[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionOperationCancelled {
			t.Fatalf("Continue A during staging B = (%d, %+v), want ACCEPTED + OPERATION_CANCELLED + ACTIVE", res, extra)
		}
		if late := rover.mission.handleMissionItemInt(t0.Add(350*time.Millisecond), peerB, makeWaypointItem(1, 60, 0, origin), origin); len(late) != 0 {
			t.Fatalf("late B item after Continue A not ignored: %+v", late)
		}

		// History 3: Paused A -> COUNT B (stage item 0) -> accepted Clear #45 -> ONLY #47 ACCEPTED + #42 NO_MISSION -> late B item ignored!
		_, _, _ = applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 0}, t0.Add(400*time.Millisecond))
		_ = rover.mission.handleMissionCount(t0.Add(410*time.Millisecond), peerB, mavcodec.MissionCount{Count: 2})
		_ = rover.mission.handleMissionItemInt(t0.Add(420*time.Millisecond), peerB, makeWaypointItem(0, 50, 0, origin), origin)
		clrOut, cleared := rover.mission.handleMissionClearAll(t0.Add(430*time.Millisecond), peerA, mavcodec.MissionClearAll{})
		if !cleared || len(clrOut) != 2 || clrOut[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted ||
			clrOut[1].(mavcodec.MissionCurrent).MissionState != mavcodec.MissionStateNoMission {
			t.Fatalf("Clear during staging B = (%+v, %v), want ONLY ACCEPTED + NO_MISSION", clrOut, cleared)
		}
		if late := rover.mission.handleMissionItemInt(t0.Add(440*time.Millisecond), peerB, makeWaypointItem(1, 60, 0, origin), origin); len(late) != 0 {
			t.Fatalf("late B item after Clear not ignored: %+v", late)
		}

		// History 4: Denied 300 while disarmed during staging B -> finish uploading B -> re-arm -> Start 300 runs B!
		rover.armed = false
		rover.mode = mavcodec.ModeDisarmed
		_ = s.handleInboundFrameLocked(rover, mavcodec.Frame{
			SystemID: peerB.sysID, ComponentID: peerB.compID,
			Message: mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 2},
		}, t0.Add(500*time.Millisecond))
		_ = s.handleInboundFrameLocked(rover, mavcodec.Frame{
			SystemID: peerB.sysID, ComponentID: peerB.compID,
			Message: makeWaypointItem(0, 15, 5, origin),
		}, t0.Add(510*time.Millisecond))
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdMissionStart}, t0.Add(520*time.Millisecond)); res != mavcodec.MAVResultDenied {
			t.Fatalf("disarmed 300 res = %d, want DENIED", res)
		}
		bLast := makeWaypointItem(1, 30, 10, origin)
		bCommit := rover.mission.handleMissionItemInt(t0.Add(530*time.Millisecond), peerB, bLast, origin)
		if len(bCommit) != 2 || bCommit[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
			t.Fatalf("staging B failed to commit after denied 300: %+v", bCommit)
		}
		// Re-arm via 31010 and start B cleanly.
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 1,
		}, t0.Add(540*time.Millisecond)); res != mavcodec.MAVResultAccepted || !rover.armed {
			t.Fatalf("re-arm failed: res=%d armed=%v", res, rover.armed)
		}
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdMissionStart}, t0.Add(550*time.Millisecond)); res != mavcodec.MAVResultAccepted || rover.mission.runnerState != missionRunnerRunning {
			t.Fatalf("post-recovery Start B failed: res=%d state=%d", res, rover.mission.runnerState)
		}
	})
}

type refStaging struct {
	peer          missionPeer
	expectedCount uint16
	items         []mavcodec.MissionItemInt
	itemStartedAt time.Time
	lastRequestAt time.Time
}

type refMissionModel struct {
	store            []mavcodec.MissionItemInt
	state            missionRunnerState
	currentSeq       uint16
	lastSeq          uint16
	staging          *refStaging
	hasRepeatAckPeer bool
	repeatAckPeer    missionPeer
	armed            bool
	authority        mavcodec.ControlAuthority
	mode             mavcodec.CompanionMode
	trunkHealthy     bool
	holdOnRelease    bool
	teleopTakeover   bool
	zeroedAuto       bool
	hasTeleopRx      bool
	lastTeleopAt     time.Time
	blackoutUntil    time.Time
	lastCurrentTxAt  time.Time
}

func (r *refMissionModel) currentMsg() mavcodec.MissionCurrent {
	if len(r.store) == 0 {
		return mavcodec.MissionCurrent{Seq: 0, Total: mavcodec.MissionCurrentEmptyTotal, MissionState: mavcodec.MissionStateNoMission}
	}
	st := uint8(mavcodec.MissionStateUnknown)
	switch r.state {
	case missionRunnerIdle:
		st = mavcodec.MissionStateNotStarted
	case missionRunnerRunning:
		st = mavcodec.MissionStateActive
	case missionRunnerPaused:
		st = mavcodec.MissionStatePaused
	case missionRunnerCompleted:
		st = mavcodec.MissionStateComplete
	}
	return mavcodec.MissionCurrent{Seq: r.currentSeq, Total: uint16(len(r.store)), MissionState: st}
}

// refItemsEqualBitwise is an independent test-owned bitwise MissionItemInt comparator
// (never calling production missionItemMatchesCommitted).
func refItemsEqualBitwise(a, b mavcodec.MissionItemInt) bool {
	return a.Seq == b.Seq &&
		a.MissionType == b.MissionType &&
		a.Command == b.Command &&
		a.Frame == b.Frame &&
		a.TargetSystem == b.TargetSystem &&
		a.TargetComponent == b.TargetComponent &&
		a.Current == b.Current &&
		a.Autocontinue == b.Autocontinue &&
		a.X == b.X &&
		a.Y == b.Y &&
		math.Float32bits(a.Z) == math.Float32bits(b.Z) &&
		math.Float32bits(a.Param1) == math.Float32bits(b.Param1) &&
		math.Float32bits(a.Param2) == math.Float32bits(b.Param2) &&
		math.Float32bits(a.Param3) == math.Float32bits(b.Param3) &&
		math.Float32bits(a.Param4) == math.Float32bits(b.Param4)
}

func refMatchesCommittedFinal(incoming, committed mavcodec.MissionItemInt) bool {
	norm := incoming
	norm.Current = 0
	return refItemsEqualBitwise(norm, committed)
}

// refValidateSpecItem independently encodes bbstack § 2 item validation rules without
// calling production validateMissionItem.
func refValidateSpecItem(expectedSeq uint16, it mavcodec.MissionItemInt) (uint8, bool) {
	if it.MissionType != 0 {
		return mavcodec.MAVMissionUnsupported, false
	}
	if it.Seq != expectedSeq {
		return mavcodec.MAVMissionInvalidSequence, false
	}
	if it.Command != 16 {
		return mavcodec.MAVMissionUnsupported, false
	}
	if it.Frame != 6 && it.Frame != 5 {
		return mavcodec.MAVMissionUnsupportedFrame, false
	}
	if it.X < -900_000_000 || it.X > 900_000_000 {
		return mavcodec.MAVMissionInvalidParam5X, false
	}
	if it.Y < -1_800_000_000 || it.Y > 1_800_000_000 {
		return mavcodec.MAVMissionInvalidParam6Y, false
	}
	if math.IsNaN(float64(it.Z)) || math.IsInf(float64(it.Z), 0) {
		return mavcodec.MAVMissionInvalidParam7, false
	}
	if math.IsNaN(float64(it.Param1)) || math.IsInf(float64(it.Param1), 0) || it.Param1 != 0 {
		return mavcodec.MAVMissionInvalidParam1, false
	}
	p2 := float64(it.Param2)
	if math.IsNaN(p2) || math.IsInf(p2, 0) || !(p2 == 0 || (p2 >= 0.5 && p2 <= 50.0)) {
		return mavcodec.MAVMissionInvalidParam2, false
	}
	if math.IsNaN(float64(it.Param3)) || math.IsInf(float64(it.Param3), 0) || it.Param3 != 0 {
		return mavcodec.MAVMissionInvalidParam3, false
	}
	if math.IsInf(float64(it.Param4), 0) {
		return mavcodec.MAVMissionInvalidParam4, false
	}
	if it.Autocontinue != 1 {
		return mavcodec.MAVMissionInvalid, false
	}
	return mavcodec.MAVMissionAccepted, true
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestMissionControllerAndSwarmHistoryAgainstReferenceModel(t *testing.T) {
	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}
	peers := []missionPeer{
		{sysID: 255, compID: 190},
		{sysID: 254, compID: 190},
	}

	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP sink: %v", err)
	}
	defer func() { _ = sink.Close() }()
	txConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP tx: %v", err)
	}
	defer func() { _ = txConn.Close() }()

	drainExact := func(sw *Swarm, prevSent uint64) []mavcodec.Message {
		t.Helper()
		want := int(sw.Stats().SentDatagrams - prevSent)
		if want == 0 {
			return nil
		}
		out := make([]mavcodec.Message, 0, want)
		buf := make([]byte, 512)
		_ = sink.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		for i := 0; i < want; i++ {
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				t.Fatalf("drainExact(%d/%d): %v", i, want, rErr)
			}
			fr, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				t.Fatalf("DecodeFrame(%d/%d): %v", i, want, dErr)
			}
			out = append(out, fr.Message)
		}
		return out
	}

	var (
		commitsSeen                 int
		retriesSeen                 int
		timeoutsSeen                int
		duplicatesSeen              int
		repeatAcksSeen              int
		coordMismatchRejectedSeen   int
		cancelByStartSeen           int
		cancelByResumeSeen          int
		cancelByClearSeen           int
		clearPreservedMotionSeen    int
		deniedKeepStageSeen         int
		unusedParamsAcceptedSeen    int
		setCurrFailedSeen           int
		setCurrDeniedSeen           int
		completedToPauseSeen        int
		teleopTakeoverSeen          int
		takeoverHeldAt300msSeen     int
		deadmanToHoldSeen           int
		redundantRestoreRunningSeen int
		p1PauseSeen                 int
		p4PauseSeen                 int
		disarmResetSeen             int
	)

	for seed := int64(1); seed <= 80; seed++ {
		rng := rand.New(rand.NewSource(seed * 7919))
		now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
		curNow := now

		sw := &Swarm{
			cfg: resolvedConfig{
				targetAddr:     sink.LocalAddr().(*net.UDPAddr),
				deadmanTimeout: DefaultDeadmanTimeout,
				originLLA:      origin,
				nowFn:          func() time.Time { return curNow },
			},
			sysids:       []uint8{2},
			vehicles:     make(map[uint8]*simVehicle, 1),
			deadlineWake: make(chan struct{}, 1),
			startedAt:    now,
		}
		vs := seedVehicleFromSpec(0, PeerSpec{
			SysID:    2,
			Domain:   mavcodec.DomainRover,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeHoldPosition,
		})
		vs.conn = txConn
		// Place far from waypoints so guidance steps across short clocks don't auto-arrive mid-command test;
		// explicit synthetic completion action exercises Completed -> Paused transitions deterministically.
		vs.ned = [3]float64{-500, -500, 0}
		vs.lastMotionAt = now
		_, _ = vs.mission.pollPeriodicCurrent(now)
		sw.vehicles[2] = vs

		ref := &refMissionModel{
			state:           missionRunnerIdle,
			armed:           true,
			authority:       mavcodec.AuthorityCompanionTeleop,
			mode:            mavcodec.ModeHoldPosition,
			trunkHealthy:    true,
			lastCurrentTxAt: now,
		}

		advanceDeadlinesRef := func(target time.Time) {
			for {
				var (
					kind int
					at   time.Time
				)
				if !ref.blackoutUntil.IsZero() && !target.Before(ref.blackoutUntil) {
					kind = 1
					at = ref.blackoutUntil
				}
				if ref.mode == mavcodec.ModeTeleopVelocity && ref.hasTeleopRx {
					dAt := ref.lastTeleopAt.Add(DefaultDeadmanTimeout)
					if ref.teleopTakeover {
						dAt = dAt.Add(time.Nanosecond)
					}
					if !target.Before(dAt) && (kind == 0 || dAt.Before(at)) {
						kind = 2
						at = dAt
					}
				}
				if ref.staging != nil {
					tAt := ref.staging.itemStartedAt.Add(MissionUploadTimeout)
					rAt := ref.staging.lastRequestAt.Add(MissionUploadRetryInterval)
					uAt := tAt
					if rAt.Before(tAt) {
						uAt = rAt
					}
					if !target.Before(uAt) && (kind == 0 || uAt.Before(at)) {
						kind = 3
						at = uAt
					}
				}
				if !ref.lastCurrentTxAt.IsZero() {
					cAt := ref.lastCurrentTxAt.Add(MissionCurrentInterval)
					if !target.Before(cAt) && (kind == 0 || cAt.Before(at)) {
						kind = 4
						at = cAt
					}
				}
				if kind == 0 {
					break
				}
				switch kind {
				case 1:
					ref.blackoutUntil = time.Time{}
					ref.trunkHealthy = true
					if ref.authority == mavcodec.AuthorityMCUFailsafe {
						if ref.armed && ref.holdOnRelease {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
						} else {
							ref.authority = mavcodec.AuthorityCompanionTeleop
						}
						if ref.armed {
							ref.mode = mavcodec.ModeHoldPosition
						} else {
							ref.mode = mavcodec.ModeDisarmed
						}
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
					}
				case 2:
					ref.hasTeleopRx = false
					ref.lastTeleopAt = time.Time{}
					if ref.teleopTakeover {
						ref.teleopTakeover = false
						ref.holdOnRelease = true
						if ref.armed {
							ref.mode = mavcodec.ModeHoldPosition
						}
						if ref.authority != mavcodec.AuthorityDirectCRSFOverride && ref.authority != mavcodec.AuthorityMCUFailsafe {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
						}
						deadmanToHoldSeen++
					}
				case 3:
					if !at.Before(ref.staging.itemStartedAt.Add(MissionUploadTimeout)) {
						ref.staging = nil
						timeoutsSeen++
					} else {
						ref.staging.lastRequestAt = at
						retriesSeen++
					}
				case 4:
					ref.lastCurrentTxAt = target
				}
			}
		}

		assertMatchesRef := func(step int, op string) {
			t.Helper()
			if vs.mission.runnerState != ref.state ||
				vs.mission.currentSeq != ref.currentSeq ||
				vs.mission.lastSeq != ref.lastSeq ||
				len(vs.mission.store) != len(ref.store) ||
				vs.mission.hasRepeatAckPeer != ref.hasRepeatAckPeer ||
				vs.mission.repeatAckPeer != ref.repeatAckPeer ||
				(vs.mission.staging != nil) != (ref.staging != nil) ||
				vs.armed != ref.armed ||
				vs.authority != ref.authority ||
				vs.mode != ref.mode ||
				vs.flags.CompanionTrunkHealthy != ref.trunkHealthy ||
				vs.missionHoldOnRelease != ref.holdOnRelease ||
				vs.missionTeleopTakeover != ref.teleopTakeover ||
				vs.missionZeroedAuto != ref.zeroedAuto {
				t.Fatalf("seed=%d step=%d (%s) state mismatch:\n got state=%d seq=%d/%d store=%d stage=%v rep=(%v,%v) armed=%v auth=%d mode=%d trunk=%v holdRel=%v takeover=%v zeroAuto=%v\nwant state=%d seq=%d/%d store=%d stage=%v rep=(%v,%v) armed=%v auth=%d mode=%d trunk=%v holdRel=%v takeover=%v zeroAuto=%v",
					seed, step, op,
					vs.mission.runnerState, vs.mission.currentSeq, vs.mission.lastSeq, len(vs.mission.store), vs.mission.staging != nil, vs.mission.hasRepeatAckPeer, vs.mission.repeatAckPeer, vs.armed, vs.authority, vs.mode, vs.flags.CompanionTrunkHealthy, vs.missionHoldOnRelease, vs.missionTeleopTakeover, vs.missionZeroedAuto,
					ref.state, ref.currentSeq, ref.lastSeq, len(ref.store), ref.staging != nil, ref.hasRepeatAckPeer, ref.repeatAckPeer, ref.armed, ref.authority, ref.mode, ref.trunkHealthy, ref.holdOnRelease, ref.teleopTakeover, ref.zeroedAuto)
			}
			for i := range ref.store {
				if !refItemsEqualBitwise(vs.mission.store[i].wire, ref.store[i]) || vs.mission.store[i].wire.Current != 0 {
					t.Fatalf("seed=%d step=%d (%s) store[%d] mismatch: got %+v want %+v",
						seed, step, op, i, vs.mission.store[i].wire, ref.store[i])
				}
			}
			if ref.staging != nil {
				st := vs.mission.staging
				if st.peer != ref.staging.peer ||
					st.expectedCount != ref.staging.expectedCount ||
					!st.itemStartedAt.Equal(ref.staging.itemStartedAt) ||
					!st.lastRequestAt.Equal(ref.staging.lastRequestAt) ||
					len(st.items) != len(ref.staging.items) {
					t.Fatalf("seed=%d step=%d (%s) staging metadata mismatch:\n got peer=%v exp=%d start=%v last=%v len=%d\nwant peer=%v exp=%d start=%v last=%v len=%d",
						seed, step, op,
						st.peer, st.expectedCount, st.itemStartedAt, st.lastRequestAt, len(st.items),
						ref.staging.peer, ref.staging.expectedCount, ref.staging.itemStartedAt, ref.staging.lastRequestAt, len(ref.staging.items))
				}
				for i := range ref.staging.items {
					if !refItemsEqualBitwise(st.items[i].wire, ref.staging.items[i]) {
						t.Fatalf("seed=%d step=%d (%s) staging.items[%d] mismatch: got %+v want %+v",
							seed, step, op, i, st.items[i].wire, ref.staging.items[i])
					}
				}
			}
			if !ref.armed || ref.mode == mavcodec.ModeHoldPosition || ref.zeroedAuto {
				if vs.vel != ([3]float64{}) {
					t.Fatalf("seed=%d step=%d (%s) unexpected nonzero velocity %v in armed=%v mode=%d zeroedAuto=%v",
						seed, step, op, vs.vel, ref.armed, ref.mode, ref.zeroedAuto)
				}
			}
			if vs.mission.missionCurrentMsg() != ref.currentMsg() {
				t.Fatalf("seed=%d step=%d (%s) #42 mismatch: got %+v want %+v",
					seed, step, op, vs.mission.missionCurrentMsg(), ref.currentMsg())
			}
		}

		findMissionReply := func(msgs []mavcodec.Message) []mavcodec.Message {
			var filtered []mavcodec.Message
			for _, m := range msgs {
				switch m.(type) {
				case mavcodec.MissionAck, mavcodec.MissionRequestInt, mavcodec.MissionCount, mavcodec.MissionItemInt:
					filtered = append(filtered, m)
				}
			}
			return filtered
		}
		findCommandAck := func(msgs []mavcodec.Message, cmd uint16) (mavcodec.CommandAck, bool) {
			for _, m := range msgs {
				if ack, ok := m.(mavcodec.CommandAck); ok && ack.Command == cmd {
					return ack, true
				}
			}
			return mavcodec.CommandAck{}, false
		}

		for step := 0; step < 150; step++ {
			// Pin rover far away so geometric arrival doesn't drift away from state-machine reference model.
			vs.ned = [3]float64{-500, -500, 0}
			peer := peers[rng.Intn(len(peers))]
			choice := rng.Intn(13)
			if ref.staging != nil && len(ref.store) > 0 && rng.Intn(10) < 2 {
				if ref.state == missionRunnerPaused {
					choice = 5
				} else {
					choice = 4
				}
			} else if ref.staging != nil && rng.Intn(10) < 5 {
				choice = 2
			} else if len(ref.store) == 0 && ref.staging == nil && rng.Intn(10) < 5 {
				choice = 1
			} else if ref.state == missionRunnerCompleted && rng.Intn(10) < 5 {
				choice = 6
			} else if (!ref.armed || ref.authority == mavcodec.AuthorityDirectCRSFOverride) && rng.Intn(10) < 3 {
				if !ref.armed {
					choice = 12
				} else {
					choice = 10
				}
			} else if ref.state == missionRunnerIdle && len(ref.store) > 0 && ref.staging == nil && rng.Intn(10) < 3 {
				choice = 4
			} else if choice == 3 && rng.Intn(4) != 0 {
				choice = 4 + rng.Intn(9)
			}

			switch choice {
			case 0: // Advance clock (including exact 300ms takeover boundary and 300ms+1ns expiry)
				var dt time.Duration
				if ref.teleopTakeover && ref.hasTeleopRx && now.Equal(ref.lastTeleopAt) && rng.Intn(2) == 0 {
					dt = DefaultDeadmanTimeout // exact 300ms equality: must remain P2!
				} else if ref.teleopTakeover && ref.hasTeleopRx && now.Equal(ref.lastTeleopAt.Add(DefaultDeadmanTimeout)) {
					dt = time.Nanosecond // strictly after 300ms: expires to P3 HoldPosition!
				} else {
					durs := []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 301 * time.Millisecond, 520 * time.Millisecond, 1600 * time.Millisecond}
					dt = durs[rng.Intn(len(durs))]
				}
				wasTakeoverAtStart := ref.teleopTakeover && ref.hasTeleopRx && now.Equal(ref.lastTeleopAt) && dt == DefaultDeadmanTimeout
				now = now.Add(dt)
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				sw.checkVehicleDeadlinesLocked(vs, now)
				advanceVehicleMotionLocked(vs, now)
				_ = drainExact(sw, prevSent)
				if wasTakeoverAtStart && ref.teleopTakeover && vs.mode == mavcodec.ModeTeleopVelocity && vs.authority == mavcodec.AuthorityCompanionTeleop {
					takeoverHeldAt300msSeen++
				}
				assertMatchesRef(step, "advance_time")

			case 1: // #44 MISSION_COUNT dispatched through handleInboundFrameLocked
				counts := []uint16{0, 1, 2, 3, 129}
				cnt := counts[rng.Intn(len(counts))]
				mType := uint8(mavcodec.MAVMissionTypeMission)
				if rng.Intn(6) == 0 {
					mType = mavcodec.MAVMissionTypeFence
				}
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: cnt, MissionType: mType},
				}, now)
				gotOut := findMissionReply(drainExact(sw, prevSent))

				wantAck := -1
				if mType != mavcodec.MAVMissionTypeMission {
					wantAck = int(mavcodec.MAVMissionUnsupported)
				} else if ref.state == missionRunnerRunning {
					wantAck = int(mavcodec.MAVMissionDenied)
				} else if cnt == 0 {
					wantAck = int(mavcodec.MAVMissionInvalid)
				} else if int(cnt) > MaxMissionItems {
					wantAck = int(mavcodec.MAVMissionNoSpace)
				} else {
					ref.hasRepeatAckPeer = false
					ref.repeatAckPeer = missionPeer{}
					ref.staging = &refStaging{
						peer:          peer,
						expectedCount: cnt,
						items:         nil,
						itemStartedAt: now,
						lastRequestAt: now,
					}
				}
				if wantAck >= 0 {
					if len(gotOut) != 1 || int(gotOut[0].(mavcodec.MissionAck).Type) != wantAck {
						t.Fatalf("seed=%d step=%d #44 got %+v want ack %d", seed, step, gotOut, wantAck)
					}
				} else if len(gotOut) != 1 || gotOut[0].(mavcodec.MissionRequestInt).Seq != 0 {
					t.Fatalf("seed=%d step=%d #44 got %+v want REQUEST_INT(0)", seed, step, gotOut)
				}
				assertMatchesRef(step, "mission_count")

			case 2: // #73 MISSION_ITEM_INT dispatched through handleInboundFrameLocked (including X-only and Y-only repeat-ACK mutations)
				curNow = now
				advanceDeadlinesRef(now)

				var item mavcodec.MissionItemInt
				sub := rng.Intn(10)
				if ref.staging != nil {
					nextSeq := uint16(len(ref.staging.items))
					item = makeWaypointItem(nextSeq, float64(20+int(nextSeq)*15+rng.Intn(5)), float64(rng.Intn(10)), origin)
					item.TargetSystem = 2
					item.Current = uint8(rng.Intn(2))
					switch {
					case sub == 6 && nextSeq > 0:
						item.Seq = nextSeq - 1
						item.X += 12345
						peer = ref.staging.peer
					case sub == 7:
						item.Seq = nextSeq + 1
						peer = ref.staging.peer
					case sub == 8:
						item.Param2 = 0.25
						peer = ref.staging.peer
					case sub <= 5:
						peer = ref.staging.peer
					}
				} else if len(ref.store) > 0 && sub <= 6 {
					item = ref.store[len(ref.store)-1]
					item.Current = uint8(rng.Intn(2))
					if ref.hasRepeatAckPeer && sub <= 4 {
						peer = ref.repeatAckPeer
						switch sub {
						case 2: // Mutate ONLY X (lat degE7) -> must NOT match committed final item!
							item.X += 1
						case 3: // Mutate ONLY Y (lon degE7) -> must NOT match committed final item!
							item.Y -= 1
						case 4: // Mutate ONLY float sign bit (+0.0 -> -0.0) -> must NOT match!
							item.Param4 = float32(math.Copysign(0, -1))
						}
					}
				} else {
					item = makeWaypointItem(0, 10, 10, origin)
					item.TargetSystem = 2
				}

				prevSent := sw.Stats().SentDatagrams
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: item,
				}, now)
				wireMsgs := drainExact(sw, prevSent)
				gotOut := findMissionReply(wireMsgs)

				if ref.staging != nil {
					if ref.staging.peer != peer {
						if len(gotOut) != 0 {
							t.Fatalf("wrong peer staging #73 emitted %+v", gotOut)
						}
					} else if item.Seq < uint16(len(ref.staging.items)) {
						duplicatesSeen++
						if len(gotOut) != 0 {
							t.Fatalf("duplicate #73 emitted %+v", gotOut)
						}
					} else if errCode, ok := refValidateSpecItem(uint16(len(ref.staging.items)), item); !ok {
						ref.staging = nil
						if len(gotOut) != 1 || gotOut[0].(mavcodec.MissionAck).Type != errCode {
							t.Fatalf("invalid #73 got %+v want ack %d", gotOut, errCode)
						}
					} else {
						norm := item
						norm.Current = 0
						ref.staging.items = append(ref.staging.items, norm)
						if uint16(len(ref.staging.items)) < ref.staging.expectedCount {
							ref.staging.itemStartedAt = now
							ref.staging.lastRequestAt = now
							if len(gotOut) != 1 || gotOut[0].(mavcodec.MissionRequestInt).Seq != uint16(len(ref.staging.items)) {
								t.Fatalf("staging next request got %+v", gotOut)
							}
						} else {
							fin := ref.staging
							ref.staging = nil
							if ref.state != missionRunnerRunning {
								ref.store = fin.items
								ref.state = missionRunnerIdle
								ref.currentSeq = 0
								ref.lastSeq = uint16(len(ref.store) - 1)
								ref.hasRepeatAckPeer = true
								ref.repeatAckPeer = peer
								ref.lastCurrentTxAt = now
								commitsSeen++
								if len(gotOut) != 1 || gotOut[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
									t.Fatalf("commit #73 got %+v, want ACCEPTED", gotOut)
								}
							}
						}
					}
				} else if ref.state != missionRunnerRunning &&
					ref.hasRepeatAckPeer &&
					ref.repeatAckPeer == peer &&
					item.MissionType == mavcodec.MAVMissionTypeMission &&
					len(ref.store) > 0 &&
					refMatchesCommittedFinal(item, ref.store[len(ref.store)-1]) {
					repeatAcksSeen++
					if len(gotOut) != 1 || gotOut[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
						t.Fatalf("repeat final ACK got %+v, want ACCEPTED", gotOut)
					}
				} else {
					if ref.state != missionRunnerRunning && ref.hasRepeatAckPeer && ref.repeatAckPeer == peer && len(ref.store) > 0 {
						coordMismatchRejectedSeen++
					}
					if len(gotOut) != 0 {
						t.Fatalf("seed=%d step=%d unsolicited/mismatched #73 got %+v, want empty (item=%+v committed=%+v)",
							seed, step, gotOut, item, ref.store)
					}
				}
				assertMatchesRef(step, "mission_item_int")

			case 3: // #45 MISSION_CLEAR_ALL dispatched through handleInboundFrameLocked (must preserve motion & release flags!)
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				hadStaging := ref.staging != nil
				hadMotionOrReleaseLatch := ref.holdOnRelease || ref.teleopTakeover || ref.zeroedAuto
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1},
				}, now)
				wireMsgs := drainExact(sw, prevSent)
				gotOut := findMissionReply(wireMsgs)

				if ref.state == missionRunnerRunning {
					if len(gotOut) != 1 || gotOut[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionDenied {
						t.Fatalf("clear while Running got %+v, want DENIED", gotOut)
					}
				} else {
					if hadStaging {
						cancelByClearSeen++
					}
					if hadMotionOrReleaseLatch {
						clearPreservedMotionSeen++
					}
					ref.staging = nil
					ref.hasRepeatAckPeer = false
					ref.repeatAckPeer = missionPeer{}
					ref.store = nil
					ref.state = missionRunnerIdle
					ref.currentSeq = 0
					ref.lastSeq = 0
					ref.lastCurrentTxAt = now
					if len(gotOut) != 1 || gotOut[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
						t.Fatalf("clear while stopped got %+v, want ACCEPTED", gotOut)
					}
				}
				assertMatchesRef(step, "mission_clear")

			case 4: // 300 MAV_CMD_MISSION_START dispatched through handleInboundFrameLocked (independent §4 bounds, no exactU16)
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				firstChoices := []int{-1, 0, 0, 0, 1, 2, 3}
				fChoice := firstChoices[rng.Intn(len(firstChoices))]
				first := float32(fChoice)
				if rng.Intn(12) == 0 {
					first = 0.5
				}
				lastChoice := 0
				if rng.Intn(3) == 0 {
					lastChoice = rng.Intn(4)
				}
				last := float32(lastChoice)
				extraP3 := float32(0)
				if rng.Intn(7) == 0 {
					extraP3 = 1.0
				}
				hadStaging := ref.staging != nil
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1,
						Command: mavcodec.MAVCmdMissionStart,
						Param1:  first, Param2: last, Param3: extraP3,
					},
				}, now)
				wireMsgs := drainExact(sw, prevSent)
				ack, hasAck := findCommandAck(wireMsgs, mavcodec.MAVCmdMissionStart)
				if !hasAck {
					t.Fatalf("300 missing COMMAND_ACK")
				}

				ready := ref.armed && ref.trunkHealthy &&
					ref.authority != mavcodec.AuthorityDirectCRSFOverride &&
					ref.authority != mavcodec.AuthorityMCUFailsafe
				cnt := len(ref.store)
				firstValid := first == float32(fChoice) && fChoice >= 0 && fChoice < cnt
				effLast := cnt - 1
				lastValid := cnt > 0
				if lastChoice != 0 {
					effLast = lastChoice
					lastValid = lastChoice >= fChoice && lastChoice < cnt
				}
				if ready && extraP3 == 0 && cnt > 0 && firstValid && lastValid {
					if hadStaging {
						cancelByStartSeen++
						mReplies := findMissionReply(wireMsgs)
						if len(mReplies) != 1 || mReplies[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionOperationCancelled {
							t.Fatalf("start cancel staging replies = %+v", mReplies)
						}
					}
					ref.staging = nil
					ref.hasRepeatAckPeer = false
					ref.repeatAckPeer = missionPeer{}
					ref.state = missionRunnerRunning
					ref.currentSeq = uint16(fChoice)
					ref.lastSeq = uint16(effLast)
					ref.holdOnRelease = false
					ref.teleopTakeover = false
					ref.zeroedAuto = false
					ref.hasTeleopRx = false
					ref.lastTeleopAt = time.Time{}
					ref.authority = mavcodec.AuthorityCompanionAutonomous
					ref.mode = mavcodec.ModeAutonomousVelocity
					ref.lastCurrentTxAt = now
					if ack.Result != mavcodec.MAVResultAccepted {
						t.Fatalf("expected 300 ACCEPTED, got %d", ack.Result)
					}
				} else {
					if hadStaging {
						deniedKeepStageSeen++
					}
					if ack.Result != mavcodec.MAVResultDenied || len(findMissionReply(wireMsgs)) != 0 {
						t.Fatalf("expected 300 DENIED with 0 mission replies, got (%d, %+v)", ack.Result, wireMsgs)
					}
				}
				assertMatchesRef(step, "mission_start")

			case 5: // 193 MAV_CMD_DO_PAUSE_CONTINUE dispatched through handleInboundFrameLocked (with nonzero unused finite Param2..Param7)
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				p1Opts := []float32{0.0, 1.0, 2.0}
				p1 := p1Opts[rng.Intn(len(p1Opts))]
				if ref.staging != nil && ref.state == missionRunnerPaused && rng.Intn(2) == 0 {
					p1 = 1.0
				}
				unusedP2, unusedP7 := float32(0), float32(0)
				if rng.Intn(2) == 0 {
					unusedP2 = 1.0
					unusedP7 = -7.5
				}
				hadStaging := ref.staging != nil
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1,
						Command: mavcodec.MAVCmdDoPauseContinue,
						Param1:  p1, Param2: unusedP2, Param7: unusedP7,
					},
				}, now)
				wireMsgs := drainExact(sw, prevSent)
				ack, hasAck := findCommandAck(wireMsgs, mavcodec.MAVCmdDoPauseContinue)
				if !hasAck {
					t.Fatalf("193 missing COMMAND_ACK")
				}

				if p1 == 0.0 {
					if ref.state == missionRunnerRunning || ref.state == missionRunnerPaused {
						if ref.state == missionRunnerRunning {
							ref.lastCurrentTxAt = now
						}
						ref.state = missionRunnerPaused
						ref.teleopTakeover = false
						ref.zeroedAuto = false
						ref.holdOnRelease = true
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
						if ref.armed {
							ref.mode = mavcodec.ModeHoldPosition
						}
						if ref.authority != mavcodec.AuthorityDirectCRSFOverride && ref.authority != mavcodec.AuthorityMCUFailsafe {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
						}
						if unusedP2 != 0 {
							unusedParamsAcceptedSeen++
						}
						if ack.Result != mavcodec.MAVResultAccepted {
							t.Fatalf("expected 193(0) ACCEPTED (unusedP2=%v), got %d", unusedP2, ack.Result)
						}
					} else if ack.Result != mavcodec.MAVResultDenied {
						t.Fatalf("expected 193(0) DENIED, got %d", ack.Result)
					}
				} else if p1 == 1.0 {
					ready := ref.armed && ref.trunkHealthy &&
						ref.authority != mavcodec.AuthorityDirectCRSFOverride &&
						ref.authority != mavcodec.AuthorityMCUFailsafe
					if ready && ref.state == missionRunnerPaused && len(ref.store) > 0 {
						if hadStaging {
							cancelByResumeSeen++
							mReplies := findMissionReply(wireMsgs)
							if len(mReplies) != 1 || mReplies[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionOperationCancelled {
								t.Fatalf("resume cancel staging replies = %+v", mReplies)
							}
						}
						if unusedP7 != 0 {
							unusedParamsAcceptedSeen++
						}
						ref.staging = nil
						ref.hasRepeatAckPeer = false
						ref.repeatAckPeer = missionPeer{}
						ref.state = missionRunnerRunning
						ref.holdOnRelease = false
						ref.teleopTakeover = false
						ref.zeroedAuto = false
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
						ref.authority = mavcodec.AuthorityCompanionAutonomous
						ref.mode = mavcodec.ModeAutonomousVelocity
						ref.lastCurrentTxAt = now
						if ack.Result != mavcodec.MAVResultAccepted {
							t.Fatalf("expected 193(1) ACCEPTED, got %d", ack.Result)
						}
					} else {
						if hadStaging {
							deniedKeepStageSeen++
						}
						if ack.Result != mavcodec.MAVResultDenied || len(findMissionReply(wireMsgs)) != 0 {
							t.Fatalf("expected 193(1) DENIED, got (%d, %+v)", ack.Result, wireMsgs)
						}
					}
				} else if ack.Result != mavcodec.MAVResultDenied {
					t.Fatalf("expected 193(2) DENIED, got %d", ack.Result)
				}
				assertMatchesRef(step, "pause_continue")

			case 6: // 224 MAV_CMD_DO_SET_MISSION_CURRENT dispatched through handleInboundFrameLocked (with nonzero unused finite Param3..Param7)
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				seqChoices := []float32{-2, -1, 0, 1, 2, 1.5, 16_777_218, 1e20}
				p1 := seqChoices[rng.Intn(len(seqChoices))]
				p2Choices := []float32{0.0, 1.0, 2.0}
				p2 := p2Choices[rng.Intn(len(p2Choices))]
				unusedP3 := float32(0)
				if rng.Intn(2) == 0 {
					unusedP3 = 3.25
				}
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1,
						Command: mavcodec.MAVCmdDoSetMissionCurrent,
						Param1:  p1, Param2: p2, Param3: unusedP3,
					},
				}, now)
				wireMsgs := drainExact(sw, prevSent)
				ack, hasAck := findCommandAck(wireMsgs, mavcodec.MAVCmdDoSetMissionCurrent)
				if !hasAck {
					t.Fatalf("224 missing COMMAND_ACK")
				}

				isIntegral := p1 != 1.5
				if !(p2 == 0.0 || p2 == 1.0) || !isIntegral {
					setCurrDeniedSeen++
					if ack.Result != mavcodec.MAVResultDenied {
						t.Fatalf("224(%v,%v,p3=%v) got %d want DENIED", p1, p2, unusedP3, ack.Result)
					}
				} else if len(ref.store) == 0 || float64(p1) < -1.0 || float64(p1) >= float64(len(ref.store)) {
					setCurrFailedSeen++
					if ack.Result != mavcodec.MAVResultFailed {
						t.Fatalf("224(%v,%v,p3=%v) store=%d got %d want FAILED", p1, p2, unusedP3, len(ref.store), ack.Result)
					}
				} else {
					if unusedP3 != 0 {
						unusedParamsAcceptedSeen++
					}
					if int(p1) >= 0 {
						sel := uint16(int(p1))
						ref.currentSeq = sel
						if sel > ref.lastSeq {
							ref.lastSeq = sel
						}
					}
					if p2 == 1.0 && ref.state == missionRunnerCompleted {
						ref.state = missionRunnerPaused
						completedToPauseSeen++
					}
					ref.lastCurrentTxAt = now
					if ack.Result != mavcodec.MAVResultAccepted {
						t.Fatalf("224(%v,%v,p3=%v) got %d want ACCEPTED", p1, p2, unusedP3, ack.Result)
					}
				}
				assertMatchesRef(step, "set_mission_current")

			case 7: // Simulated final-waypoint arrival when Running -> Completed + P3 HoldPosition
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				sw.checkVehicleDeadlinesLocked(vs, now)
				advanceVehicleMotionLocked(vs, now)
				if ref.state == missionRunnerRunning && len(ref.store) > 0 {
					vs.mission.currentSeq = vs.mission.lastSeq
					ref.currentSeq = ref.lastSeq
					wpNE := vs.mission.store[vs.mission.currentSeq].posNE
					vs.ned = [3]float64{wpNE[0], wpNE[1], 0}
					_, completed, _, msgs := vs.mission.stepGuidance(now, wpNE, vs.domain)
					if !completed {
						t.Fatalf("expected arrival completion at target waypoint")
					}
					vs.pendingMissionOut = append(vs.pendingMissionOut, msgs...)
					completeMissionToHoldLocked(vs)
					sw.flushPendingMissionLocked(vs, now)

					ref.state = missionRunnerCompleted
					ref.holdOnRelease = true
					ref.teleopTakeover = false
					ref.zeroedAuto = false
					ref.hasTeleopRx = false
					ref.lastTeleopAt = time.Time{}
					ref.mode = mavcodec.ModeHoldPosition
					ref.authority = mavcodec.AuthorityCompanionAutonomous
					ref.lastCurrentTxAt = now
				}
				_ = drainExact(sw, prevSent)
				assertMatchesRef(step, "synthetic_arrival_complete")

			case 8: // #84 Teleop velocity setpoint via handleInboundFrameLocked
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: mavcodec.SetPositionTargetLocalNED{
						TargetSystem: 2, TargetComponent: 1,
						CoordinateFrame: mavcodec.MAVFrameLocalNED,
						TypeMask:        PositionTargetVelocityYawRateMask,
						Vx:              1.5, Vy: -0.5,
					},
				}, now)
				_ = drainExact(sw, prevSent)
				canTakeover := ref.authority == mavcodec.AuthorityCompanionAutonomous &&
					(ref.state == missionRunnerRunning || ref.holdOnRelease)
				if ref.armed && (ref.authority == mavcodec.AuthorityCompanionTeleop || canTakeover) {
					if ref.state == missionRunnerRunning {
						ref.state = missionRunnerPaused
						ref.teleopTakeover = true
						ref.holdOnRelease = true
						ref.zeroedAuto = false
						ref.lastCurrentTxAt = now
						teleopTakeoverSeen++
					} else if canTakeover {
						ref.teleopTakeover = true
						ref.holdOnRelease = true
						ref.zeroedAuto = false
					}
					ref.authority = mavcodec.AuthorityCompanionTeleop
					ref.mode = mavcodec.ModeTeleopVelocity
					ref.hasTeleopRx = true
					ref.lastTeleopAt = now
				}
				assertMatchesRef(step, "teleop_84")

			case 9: // 17 NAV_LOITER_UNLIM or 176 DO_SET_MODE (Rover words 0xB1001100, 0xB1001200, 0xB1001300) via handleInboundFrameLocked
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				which := rng.Intn(4)
				if which == 0 {
					_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
						SystemID: peer.sysID, ComponentID: peer.compID,
						Message: mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim},
					}, now)
					if ref.state == missionRunnerRunning {
						ref.state = missionRunnerPaused
						ref.holdOnRelease = true
						ref.lastCurrentTxAt = now
					}
					ref.teleopTakeover = false
					ref.zeroedAuto = false
					ref.hasTeleopRx = false
					ref.lastTeleopAt = time.Time{}
					ref.mode = mavcodec.ModeHoldPosition
					if ref.authority != mavcodec.AuthorityDirectCRSFOverride && ref.authority != mavcodec.AuthorityMCUFailsafe {
						if ref.holdOnRelease {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
						} else {
							ref.authority = mavcodec.AuthorityCompanionTeleop
						}
					}
				} else {
					words := []uint32{0xB1001100, 0xB1001200, 0xB1001300}
					w := words[which-1]
					_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
						SystemID: peer.sysID, ComponentID: peer.compID,
						Message: mavcodec.CommandLong{
							TargetSystem: 2, TargetComponent: 1,
							Command: mavcodec.MAVCmdDoSetMode,
							Param1:  float32(mavcodec.ModeFlagCustomModeEnabled),
							Param2:  float32(w),
						},
					}, now)
					switch w {
					case 0xB1001100: // Teleop
						if ref.state == missionRunnerRunning {
							ref.state = missionRunnerPaused
							ref.teleopTakeover = true
							ref.holdOnRelease = true
							ref.lastCurrentTxAt = now
							teleopTakeoverSeen++
						} else if ref.holdOnRelease {
							ref.teleopTakeover = true
						}
						ref.zeroedAuto = false
						ref.mode = mavcodec.ModeTeleopVelocity
						if ref.authority != mavcodec.AuthorityDirectCRSFOverride && ref.authority != mavcodec.AuthorityMCUFailsafe {
							ref.authority = mavcodec.AuthorityCompanionTeleop
						}
						ref.hasTeleopRx = true
						ref.lastTeleopAt = now
					case 0xB1001200: // Auto
						if ref.state == missionRunnerRunning {
							ref.state = missionRunnerPaused
							ref.lastCurrentTxAt = now
						}
						ref.teleopTakeover = false
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
						ref.mode = mavcodec.ModeAutonomousVelocity
						if ref.authority != mavcodec.AuthorityDirectCRSFOverride && ref.authority != mavcodec.AuthorityMCUFailsafe {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
						}
						if len(ref.store) > 0 {
							ref.zeroedAuto = true
							ref.holdOnRelease = true
						} else {
							ref.zeroedAuto = false
							ref.holdOnRelease = false
						}
					case 0xB1001300: // Hold
						if ref.state == missionRunnerRunning {
							ref.state = missionRunnerPaused
							ref.holdOnRelease = true
							ref.lastCurrentTxAt = now
						}
						ref.teleopTakeover = false
						ref.zeroedAuto = false
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
						ref.mode = mavcodec.ModeHoldPosition
						if ref.authority != mavcodec.AuthorityDirectCRSFOverride && ref.authority != mavcodec.AuthorityMCUFailsafe {
							if ref.holdOnRelease {
								ref.authority = mavcodec.AuthorityCompanionAutonomous
							} else {
								ref.authority = mavcodec.AuthorityCompanionTeleop
							}
						}
					}
				}
				_ = drainExact(sw, prevSent)
				assertMatchesRef(step, "hold_or_set_mode")

			case 10: // P1 CRSF toggle OR direct RestoreCompanionTeleop hook (including redundant restore while Running!)
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				if rng.Intn(3) == 0 {
					// Direct RestoreCompanionTeleop hook
					wasRunning := ref.armed && ref.state == missionRunnerRunning
					if err := sw.RestoreCompanionTeleop(2); err != nil {
						t.Fatalf("RestoreCompanionTeleop: %v", err)
					}
					ref.blackoutUntil = time.Time{}
					ref.trunkHealthy = true
					if wasRunning {
						ref.authority = mavcodec.AuthorityCompanionAutonomous
						ref.mode = mavcodec.ModeAutonomousVelocity
						redundantRestoreRunningSeen++
					} else {
						ref.teleopTakeover = false
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
						if ref.armed && ref.holdOnRelease {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
							ref.mode = mavcodec.ModeHoldPosition
						} else {
							ref.authority = mavcodec.AuthorityCompanionTeleop
							if ref.armed {
								ref.mode = mavcodec.ModeTeleopVelocity
							} else {
								ref.mode = mavcodec.ModeDisarmed
							}
						}
					}
				} else {
					crsfOn := ref.authority != mavcodec.AuthorityDirectCRSFOverride
					p2 := float32(0)
					if crsfOn {
						p2 = 1
					}
					_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
						SystemID: peer.sysID, ComponentID: peer.compID,
						Message: mavcodec.CommandLong{
							TargetSystem: 2, TargetComponent: 1,
							Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: p2, Param5: -1,
						},
					}, now)
					if crsfOn {
						if ref.state == missionRunnerRunning {
							ref.state = missionRunnerPaused
							ref.holdOnRelease = true
							ref.lastCurrentTxAt = now
							p1PauseSeen++
						} else if ref.teleopTakeover {
							ref.holdOnRelease = true
						}
						ref.teleopTakeover = false
						ref.zeroedAuto = false
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
						ref.authority = mavcodec.AuthorityDirectCRSFOverride
						ref.mode = mavcodec.ModeHoldPosition
					} else if ref.authority == mavcodec.AuthorityDirectCRSFOverride {
						ref.teleopTakeover = false
						if ref.armed && ref.holdOnRelease {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
							ref.mode = mavcodec.ModeHoldPosition
						} else {
							ref.authority = mavcodec.AuthorityCompanionTeleop
							if ref.armed {
								ref.mode = mavcodec.ModeTeleopVelocity
							} else {
								ref.mode = mavcodec.ModeDisarmed
							}
						}
					}
				}
				_ = drainExact(sw, prevSent)
				assertMatchesRef(step, "crsf_or_restore_teleop")

			case 11: // P4 Blackout (250ms) OR direct RestoreTrunkHealth hook (including redundant restore while Running!)
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				if rng.Intn(3) == 0 {
					wasRunning := ref.armed && ref.state == missionRunnerRunning
					if err := sw.RestoreTrunkHealth(2); err != nil {
						t.Fatalf("RestoreTrunkHealth: %v", err)
					}
					ref.blackoutUntil = time.Time{}
					ref.trunkHealthy = true
					if wasRunning {
						ref.authority = mavcodec.AuthorityCompanionAutonomous
						ref.mode = mavcodec.ModeAutonomousVelocity
						redundantRestoreRunningSeen++
					} else {
						ref.teleopTakeover = false
						ref.hasTeleopRx = false
						ref.lastTeleopAt = time.Time{}
						if ref.armed && ref.holdOnRelease {
							ref.authority = mavcodec.AuthorityCompanionAutonomous
							ref.mode = mavcodec.ModeHoldPosition
						} else {
							ref.authority = mavcodec.AuthorityCompanionTeleop
							if ref.armed {
								ref.mode = mavcodec.ModeHoldPosition
							} else {
								ref.mode = mavcodec.ModeDisarmed
							}
						}
					}
				} else {
					_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
						SystemID: peer.sysID, ComponentID: peer.compID,
						Message: mavcodec.CommandLong{
							TargetSystem: 2, TargetComponent: 1,
							Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: -1, Param5: -1,
						},
					}, now)
					if ref.state == missionRunnerRunning {
						ref.state = missionRunnerPaused
						ref.holdOnRelease = true
						ref.lastCurrentTxAt = now
						p4PauseSeen++
					} else if ref.teleopTakeover {
						ref.holdOnRelease = true
					}
					ref.teleopTakeover = false
					ref.zeroedAuto = false
					ref.hasTeleopRx = false
					ref.lastTeleopAt = time.Time{}
					ref.authority = mavcodec.AuthorityMCUFailsafe
					ref.mode = mavcodec.ModeHoldPosition
					ref.trunkHealthy = false
					ref.blackoutUntil = now.Add(250 * time.Millisecond)
				}
				_ = drainExact(sw, prevSent)
				assertMatchesRef(step, "blackout_or_restore_trunk")

			case 12: // Disarm / Re-arm via 31010 through handleInboundFrameLocked
				curNow = now
				prevSent := sw.Stats().SentDatagrams
				advanceDeadlinesRef(now)
				armNext := !ref.armed
				p5 := float32(0)
				if armNext {
					p5 = 1
				}
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: peer.sysID, ComponentID: peer.compID,
					Message: mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1,
						Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: p5,
					},
				}, now)
				_ = drainExact(sw, prevSent)
				ref.armed = armNext
				if !armNext {
					defLast := uint16(0)
					if len(ref.store) > 0 {
						defLast = uint16(len(ref.store) - 1)
					}
					if ref.state != missionRunnerIdle || ref.currentSeq != 0 || ref.lastSeq != defLast {
						disarmResetSeen++
						ref.lastCurrentTxAt = now
					}
					ref.state = missionRunnerIdle
					ref.currentSeq = 0
					ref.lastSeq = defLast
					ref.teleopTakeover = false
					ref.holdOnRelease = false
					ref.zeroedAuto = false
					ref.hasTeleopRx = false
					ref.lastTeleopAt = time.Time{}
					ref.mode = mavcodec.ModeDisarmed
				} else if ref.mode == mavcodec.ModeDisarmed {
					ref.mode = mavcodec.ModeTeleopVelocity
					if ref.authority == mavcodec.AuthorityCompanionAutonomous {
						ref.authority = mavcodec.AuthorityCompanionTeleop
					}
				}
				assertMatchesRef(step, "arm_disarm_toggle")
			}
		}
	}

	// Prove assertion activation & boundary reach across all interacting transition families.
	activations := map[string]int{
		"commits":                 commitsSeen,
		"retries":                 retriesSeen,
		"timeouts":                timeoutsSeen,
		"duplicates":              duplicatesSeen,
		"repeatAcks":              repeatAcksSeen,
		"coordMismatchRejected":   coordMismatchRejectedSeen,
		"cancelByStart":           cancelByStartSeen,
		"cancelByResume":          cancelByResumeSeen,
		"cancelByClear":           cancelByClearSeen,
		"clearPreservedMotion":    clearPreservedMotionSeen,
		"deniedKeepStaging":       deniedKeepStageSeen,
		"unusedParamsAccepted":    unusedParamsAcceptedSeen,
		"setCurrFailed":           setCurrFailedSeen,
		"setCurrDenied":           setCurrDeniedSeen,
		"completedToPaused":       completedToPauseSeen,
		"teleopTakeover":          teleopTakeoverSeen,
		"takeoverHeldAt300ms":     takeoverHeldAt300msSeen,
		"deadmanToHold":           deadmanToHoldSeen,
		"redundantRestoreRunning": redundantRestoreRunningSeen,
		"p1Pause":                 p1PauseSeen,
		"p4Pause":                 p4PauseSeen,
		"disarmReset":             disarmResetSeen,
	}
	for name, count := range activations {
		if count == 0 {
			t.Fatalf("reference-model history did not activate %s (count=0): %+v", name, activations)
		}
	}
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestSingleShot224And300And193BoundariesAndPurePursuitGeometry(t *testing.T) {
	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}
	t0 := time.Date(2026, 12, 29, 17, 0, 0, 0, time.UTC)
	peer := missionPeer{sysID: 255, compID: 190}

	t.Run("224 DO_SET_MISSION_CURRENT distinguishes FAILED vs DENIED, preserves -1, extends last_seq, and resets Completed -> Paused", func(t *testing.T) {
		rover := seedVehicle(1, 2, mavcodec.LinkTierSITLLocal)
		rover.ned = [3]float64{0, 0, 0}
		rover.lastMotionAt = t0

		// Empty store: integral seq (-1, 0, 1) returns MAV_RESULT_FAILED; fractional/NaN/bad param2 returns MAV_RESULT_DENIED.
		for _, p1 := range []float32{-1, 0, 1, -2, 16_777_218, 1e20, math.MaxFloat32, -math.MaxFloat32} {
			res, extra, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
				Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: p1, Param2: 0,
			}, t0)
			if res != mavcodec.MAVResultFailed || len(extra) != 0 {
				t.Fatalf("empty store 224(param1=%v) = (%d, %+v), want FAILED", p1, res, extra)
			}
		}
		for _, bad := range []mavcodec.CommandLong{
			{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0.5, Param2: 0},
			{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: float32(math.NaN()), Param2: 0},
			{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: float32(math.Inf(1)), Param2: 0},
			{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0, Param2: 2.0},
			{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0, Param2: -1.0},
			{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0, Param2: 0, Param7: float32(math.NaN())},
		} {
			if res, _, _ := applyCommandWithExtraLocked(rover, bad, t0); res != mavcodec.MAVResultDenied {
				t.Fatalf("bad 224 %+v = %d, want DENIED", bad, res)
			}
		}
		// Empty store with nonzero finite unused Param3..Param7 returns MAV_RESULT_FAILED (not DENIED).
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0, Param2: 0, Param3: 1.0, Param7: -5.0,
		}, t0); res != mavcodec.MAVResultFailed {
			t.Fatalf("empty store 224(0,0,param3=1) = %d, want FAILED", res)
		}

		// Upload 4 waypoints (0..3).
		_ = rover.mission.handleMissionCount(t0, peer, mavcodec.MissionCount{Count: 4})
		for i := uint16(0); i < 4; i++ {
			_ = rover.mission.handleMissionItemInt(t0, peer, makeWaypointItem(i, float64((i+1)*20), 0, origin), origin)
		}

		// Out-of-range integral sequences on 4-item store return FAILED without mutating currentSeq/lastSeq.
		for _, oob := range []float32{-2, 4, 128, 16_777_218, 1e20, math.MaxFloat32, -math.MaxFloat32} {
			if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
				Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: oob, Param2: 0,
			}, t0); res != mavcodec.MAVResultFailed {
				t.Fatalf("4-item store 224(param1=%v) = %d, want FAILED", oob, res)
			}
		}

		// Subrange start first=0, last=1 -> pause -> select seq=3 extends lastSeq to 3 without starting motion!
		if res, _, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdMissionStart, Param1: 0, Param2: 1,
		}, t0); res != mavcodec.MAVResultAccepted || rover.mission.lastSeq != 1 {
			t.Fatalf("subrange start failed: res=%d lastSeq=%d", res, rover.mission.lastSeq)
		}
		_, _, _ = applyCommandWithExtraLocked(rover, mavcodec.CommandLong{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 0}, t0)
		res, extra, _ := applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 3, Param2: 0,
		}, t0)
		if res != mavcodec.MAVResultAccepted || rover.mission.currentSeq != 3 || rover.mission.lastSeq != 3 ||
			rover.mission.runnerState != missionRunnerPaused || rover.vel != ([3]float64{}) ||
			len(extra) != 1 || extra[0].(mavcodec.MissionCurrent).Seq != 3 {
			t.Fatalf("224(seq=3) while Paused failed: res=%d seq=%d/%d state=%d vel=%v extra=%+v",
				res, rover.mission.currentSeq, rover.mission.lastSeq, rover.mission.runnerState, rover.vel, extra)
		}
		// Param1 = -1 preserves currentSeq=3 and lastSeq=3.
		res, _, _ = applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: -1, Param2: 0,
		}, t0)
		if res != mavcodec.MAVResultAccepted || rover.mission.currentSeq != 3 || rover.mission.lastSeq != 3 {
			t.Fatalf("224(param1=-1) altered seq: res=%d seq=%d/%d", res, rover.mission.currentSeq, rover.mission.lastSeq)
		}

		// Completed state: Param2=0 keeps Completed; Param2=1 resets Completed -> Paused without starting motion.
		rover.mission.runnerState = missionRunnerCompleted
		_, _, _ = applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0, Param2: 0,
		}, t0)
		if rover.mission.runnerState != missionRunnerCompleted || rover.mission.currentSeq != 0 {
			t.Fatalf("224(0,0) in Completed: state=%d seq=%d", rover.mission.runnerState, rover.mission.currentSeq)
		}
		res, extra, _ = applyCommandWithExtraLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: -1, Param2: 1,
		}, t0)
		if res != mavcodec.MAVResultAccepted || rover.mission.runnerState != missionRunnerPaused ||
			extra[0].(mavcodec.MissionCurrent).MissionState != mavcodec.MissionStatePaused {
			t.Fatalf("224(-1,1) in Completed did not transition to Paused: res=%d state=%d extra=%+v",
				res, rover.mission.runnerState, extra)
		}
	})

	t.Run("Quadcopter and non-SitlLocal tiers deny 300, 193, and 224 while allowing mission store upload/download", func(t *testing.T) {
		quad := seedVehicle(0, 1, mavcodec.LinkTierSITLLocal)
		benchRover := seedVehicle(1, 2, mavcodec.LinkTierDirectBench)
		for _, vs := range []*simVehicle{quad, benchRover} {
			_ = vs.mission.handleMissionCount(t0, peer, mavcodec.MissionCount{Count: 1})
			commit := vs.mission.handleMissionItemInt(t0, peer, makeWaypointItem(0, 15, 0, origin), origin)
			if len(commit) != 2 || commit[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted {
				t.Fatalf("domain=%d tier=%d store upload failed: %+v", vs.domain, vs.linkTier, commit)
			}
			for _, cmd := range []mavcodec.CommandLong{
				{Command: mavcodec.MAVCmdMissionStart},
				{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 0},
				{Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1},
				{Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0},
			} {
				if res, extra, _ := applyCommandWithExtraLocked(vs, cmd, t0); res != mavcodec.MAVResultDenied || len(extra) != 0 {
					t.Fatalf("domain=%d tier=%d cmd=%d = (%d, %+v), want DENIED", vs.domain, vs.linkTier, cmd.Command, res, extra)
				}
			}
		}
	})

	t.Run("Coulter 1992 purePursuitVelocityNE geometry and WGS-84 antimeridian unprojection", func(t *testing.T) {
		if v := purePursuitVelocityNE([2]float64{0, 0}, [2]float64{10, 0}, [2]float64{0, 0}, 0, 2.0); v != ([2]float64{}) {
			t.Fatalf("zero cruise speed velocity = %v, want [0,0]", v)
		}
		if v := purePursuitVelocityNE([2]float64{0, 0}, [2]float64{10, 0}, [2]float64{math.NaN(), 0}, 2.0, 2.0); v != ([2]float64{}) {
			t.Fatalf("NaN pos velocity = %v, want [0,0]", v)
		}
		// Degenerate zero-length leg aims directly at target at cruiseSpeed.
		vDeg := purePursuitVelocityNE([2]float64{10, 0}, [2]float64{10, 0}, [2]float64{0, 0}, 2.0, 2.0)
		if math.Abs(vDeg[0]-2.0) > 1e-5 || math.Abs(vDeg[1]) > 1e-5 {
			t.Fatalf("degenerate leg velocity = %v, want [2, 0]", vDeg)
		}
		// Cross-track error e_perp = 2.4 m <= L_d = 4.0 m on North leg (0,0)->(20,0) from pos (5, 2.4):
		// along = sqrt(16 - 5.76) = 3.2 -> lookahead point = (8.2, 0) -> d = (3.2, -2.4), |d| = 4.0 -> v = 2.0 * (0.8, -0.6) = (1.6, -1.2).
		vCross := purePursuitVelocityNE([2]float64{0, 0}, [2]float64{20, 0}, [2]float64{5, 2.4}, 2.0, 2.0)
		if math.Abs(vCross[0]-1.6) > 1e-5 || math.Abs(vCross[1]+1.2) > 1e-5 {
			t.Fatalf("e_perp <= L_d velocity = %v, want [1.6, -1.2]", vCross)
		}
		// Large cross-track error e_perp = 10.0 m > L_d = 4.0 m from pos (5, 10): aims perpendicularly West [0, -2.0] toward foot (5, 0).
		vFar := purePursuitVelocityNE([2]float64{0, 0}, [2]float64{20, 0}, [2]float64{5, 10}, 2.0, 2.0)
		if math.Abs(vFar[0]) > 1e-5 || math.Abs(vFar[1]+2.0) > 1e-5 {
			t.Fatalf("e_perp > L_d velocity = %v, want [0, -2.0]", vFar)
		}

		// Antimeridian WGS-84 round-trip across +179.9999° -> -179.9998°.
		antiOrigin := [3]float64{10.0, 179.9999, 5.0}
		it := makeWaypointItem(0, -35.0, 45.0, antiOrigin)
		ne := unprojectWaypointNE(it.X, it.Y, antiOrigin)
		if math.Hypot(ne[0]+35.0, ne[1]-45.0) > 0.02 {
			t.Fatalf("antimeridian unprojectWaypointNE = %v, want [-35, 45] ±0.02m", ne)
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestLoopbackUDPWirePurePursuitRoverBoatIngressAndTakeovers(t *testing.T) {
	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}

	sendUDP := func(t *testing.T, conn *net.UDPConn, dst *net.UDPAddr, seq uint8, msg mavcodec.Message, key mavcodec.SigningKey, ts uint64) {
		t.Helper()
		f := mavcodec.Frame{
			Sequence:    seq,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message:     msg,
		}
		var (
			raw []byte
			err error
		)
		if !key.IsZero() {
			raw, err = mavcodec.EncodeSignedFrame(f, key, 1, ts)
		} else {
			raw, err = mavcodec.EncodeFrame(f)
		}
		if err != nil {
			t.Fatalf("encode frame %T: %v", msg, err)
		}
		if _, err := conn.WriteToUDP(raw, dst); err != nil {
			t.Fatalf("WriteToUDP %T: %v", msg, err)
		}
	}

	awaitMatching := func(
		t *testing.T,
		conn *net.UDPConn,
		from *net.UDPAddr,
		key mavcodec.SigningKey,
		timeout time.Duration,
		match func(mavcodec.Message) bool,
	) (mavcodec.Message, bool) {
		t.Helper()
		buf := make([]byte, 512)
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
			n, sender, err := conn.ReadFromUDP(buf)
			if err != nil {
				continue
			}
			if from != nil && sender.Port != from.Port {
				continue
			}
			var (
				f    mavcodec.Frame
				dErr error
			)
			if !key.IsZero() {
				f, _, dErr = mavcodec.DecodeVerifiedFrame(buf[:n], key)
			} else {
				f, dErr = mavcodec.DecodeFrame(buf[:n])
			}
			if dErr != nil {
				continue
			}
			if match(f.Message) {
				return f.Message, true
			}
		}
		return nil, false
	}

	t.Run("periodic 1Hz #42 emits on SitlLocal and DirectBench only (omitted on MeshHighRate, MeshSupervisory, and PoseLess) and Untrusted ingress denies #76 and drops MISSION_*", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		sw, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 10.0,
			HeartbeatHz:  2.0,
			Peers: []PeerSpec{
				{SysID: 1, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition},
				{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierDirectBench, Mode: mavcodec.ModeHoldPosition},
				{SysID: 3, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierMeshHighRate, Mode: mavcodec.ModeHoldPosition},
				{SysID: 4, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierMeshSupervisory, Mode: mavcodec.ModeHoldPosition},
				{SysID: 5, Domain: mavcodec.DomainQuadcopter, LinkTier: mavcodec.LinkTierDirectBench, Mode: mavcodec.ModeDisarmed, PoseLess: true},
				{SysID: 6, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition, Ingress: IngressUntrustedNetworkTelemetryOnly},
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sw.Stop(context.Background()) }()

		ap6, _ := sw.VehicleLocalAddr(6)
		udp6 := net.UDPAddrFromAddrPort(ap6)

		// Untrusted peer 6: #44 MISSION_COUNT and #84 are dropped silently; targeted #76 replies MAV_RESULT_DENIED.
		sendUDP(t, sink, udp6, 1, mavcodec.MissionCount{TargetSystem: 6, TargetComponent: 1, Count: 1}, mavcodec.SigningKey{}, 0)
		sendUDP(t, sink, udp6, 2, mavcodec.SetPositionTargetLocalNED{
			TargetSystem: 6, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
			TypeMask: PositionTargetVelocityYawRateMask, Vx: 2.0,
		}, mavcodec.SigningKey{}, 0)
		sendUDP(t, sink, udp6, 3, mavcodec.CommandLong{
			TargetSystem: 6, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1001100)),
		}, mavcodec.SigningKey{}, 0)

		missionCurrBySysID := make(map[uint8]int)
		gotDeniedAck6 := false
		buf := make([]byte, 512)
		collectUntil := time.Now().Add(1250 * time.Millisecond)
		for time.Now().Before(collectUntil) {
			_ = sink.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			switch m := f.Message.(type) {
			case mavcodec.MissionCurrent:
				missionCurrBySysID[f.SystemID]++
				if m.Total != mavcodec.MissionCurrentEmptyTotal || m.MissionState != mavcodec.MissionStateNoMission {
					t.Fatalf("sysid %d initial #42 = %+v, want total=65535 NO_MISSION", f.SystemID, m)
				}
			case mavcodec.MissionRequestInt, mavcodec.MissionAck:
				if f.SystemID == 6 {
					t.Fatalf("untrusted peer 6 replied to MISSION_* frame: %+v", m)
				}
			case mavcodec.CommandAck:
				if f.SystemID == 6 && m.Command == mavcodec.MAVCmdDoSetMode && m.Result == mavcodec.MAVResultDenied {
					gotDeniedAck6 = true
				}
			}
		}
		if !gotDeniedAck6 {
			t.Fatal("untrusted peer 6 did not return MAV_RESULT_DENIED on targeted #76")
		}
		if st6, _ := sw.VehicleState(6); st6.Mode != mavcodec.ModeHoldPosition || st6.Vel != ([3]float64{}) {
			t.Fatalf("untrusted peer 6 mutated state: %+v", st6)
		}
		for _, wantDirect := range []uint8{1, 2, 6} {
			if missionCurrBySysID[wantDirect] < 2 {
				t.Fatalf("direct peer sysid=%d #42 count = %d, want >= 2 (initial + 1Hz)", wantDirect, missionCurrBySysID[wantDirect])
			}
		}
		for _, wantOmitted := range []uint8{3, 4, 5} {
			if missionCurrBySysID[wantOmitted] != 0 {
				t.Fatalf("sysid=%d emitted %d #42 frames, want 0", wantOmitted, missionCurrBySysID[wantOmitted])
			}
		}
	})

	t.Run("IngressNetworkSigned enforces 5s startup watermark and clock bound before replay commit while keeping stop exemptions and LoopbackTrusted unchanged", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		rawKey := make([]byte, mavcodec.SigningKeySize)
		for i := range rawKey {
			rawKey[i] = byte(0x55 + i)
		}
		key, err := mavcodec.NewSigningKey(rawKey)
		if err != nil {
			t.Fatalf("NewSigningKey: %v", err)
		}
		var clockMu sync.Mutex
		curNow := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return curNow
		}
		setNow := func(next time.Time) uint64 {
			clockMu.Lock()
			curNow = next
			clockMu.Unlock()
			ticks, err := mavcodec.SigningTimestampFromTime(next.UTC())
			if err != nil {
				t.Fatalf("SigningTimestampFromTime: %v", err)
			}
			return ticks
		}

		startTicks, _ := mavcodec.SigningTimestampFromTime(curNow.UTC())
		sw, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 20.0,
			HeartbeatHz:  2.0,
			SigningKey:   key,
			Now:          getNow,
			Peers: []PeerSpec{
				{SysID: 1, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition, Ingress: IngressLoopbackTrusted, NED: &[3]float64{0, 0, 0}},
				{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition, Ingress: IngressNetworkSigned, NED: &[3]float64{0, 0, 0}},
			},
		})
		if err != nil {
			t.Fatalf("Start signed swarm: %v", err)
		}
		defer func() { _ = sw.Stop(context.Background()) }()

		ap1, _ := sw.VehicleLocalAddr(1)
		ap2, _ := sw.VehicleLocalAddr(2)
		udp1 := net.UDPAddrFromAddrPort(ap1)
		udp2 := net.UDPAddrFromAddrPort(ap2)

		// 1. Keyed LoopbackTrusted peer 1 accepts signed #44 and 31010 at startTicks+10 (100 µs after Start).
		sendUDP(t, sink, udp1, 1, mavcodec.MissionCount{TargetSystem: 1, TargetComponent: 1, Count: 1}, key, startTicks+10)
		if _, ok := awaitMatching(t, sink, udp1, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			req, isReq := m.(mavcodec.MissionRequestInt)
			return isReq && req.Seq == 0
		}); !ok {
			t.Fatal("keyed LoopbackTrusted peer 1 rejected immediate post-Start #44")
		}
		sendUDP(t, sink, udp1, 2, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: -1,
		}, key, startTicks+20)
		if _, ok := awaitMatching(t, sink, udp1, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.CommandAck)
			return isAck && ack.Command == mavcodec.MAVCmdUser1 && ack.Result == mavcodec.MAVResultAccepted
		}); !ok {
			t.Fatal("keyed LoopbackTrusted peer 1 rejected 31010")
		}

		// 2. IngressNetworkSigned peer 2 within 5 s startup watermark (at t0 + 2s = startTicks + 200_000):
		// non-exempt #44 and 176(Teleop) are dropped WITHOUT committing replay watermark; stop-exempt 17(Loiter) succeeds!
		ts2s := setNow(curNow.Add(2 * time.Second))
		sendUDP(t, sink, udp2, 1, mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 1}, key, ts2s)
		sendUDP(t, sink, udp2, 2, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1001100)),
		}, key, ts2s+50_000)
		if msg, ok := awaitMatching(t, sink, udp2, key, 150*time.Millisecond, func(m mavcodec.Message) bool {
			_, isReq := m.(mavcodec.MissionRequestInt)
			_, isAck := m.(mavcodec.CommandAck)
			return isReq || isAck
		}); ok {
			t.Fatalf("IngressNetworkSigned peer 2 accepted pre-watermark non-exempt frame: %+v", msg)
		}
		// Because ts2s+50_000 was dropped BEFORE replay commit, stop-exempt Loiter (17) at LOWER timestamp ts2s+10 succeeds!
		sendUDP(t, sink, udp2, 3, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim,
		}, key, ts2s+10)
		if _, ok := awaitMatching(t, sink, udp2, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.CommandAck)
			return isAck && ack.Command == mavcodec.MAVCmdNavLoiterUnlim && ack.Result == mavcodec.MAVResultAccepted
		}); !ok {
			t.Fatal("IngressNetworkSigned peer 2 rejected stop-exempt NAV_LOITER_UNLIM or poisoned replay watermark on pre-watermark drop")
		}

		// 3. Advance past 5 s startup watermark (t0 + 6s): upload 1 waypoint and Start (300) on peer 2, and verify 31010 is DENIED.
		ts6s := setNow(curNow.Add(4 * time.Second)) // t0 + 6s
		sendUDP(t, sink, udp2, 4, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: -1,
		}, key, ts6s)
		if _, ok := awaitMatching(t, sink, udp2, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.CommandAck)
			return isAck && ack.Command == mavcodec.MAVCmdUser1 && ack.Result == mavcodec.MAVResultDenied
		}); !ok {
			t.Fatal("IngressNetworkSigned peer 2 did not deny MAV_CMD_USER_1")
		}

		sendUDP(t, sink, udp2, 5, mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 1}, key, ts6s+10)
		if _, ok := awaitMatching(t, sink, udp2, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			req, isReq := m.(mavcodec.MissionRequestInt)
			return isReq && req.Seq == 0
		}); !ok {
			t.Fatal("post-watermark #44 did not emit #51(0)")
		}
		wp := makeWaypointItem(0, 60, 0, origin)
		wp.TargetSystem = 2
		sendUDP(t, sink, udp2, 6, wp, key, ts6s+20)
		if _, ok := awaitMatching(t, sink, udp2, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.MissionAck)
			return isAck && ack.Type == mavcodec.MAVMissionAccepted
		}); !ok {
			t.Fatal("post-watermark #73 did not commit ACCEPTED")
		}
		sendUDP(t, sink, udp2, 7, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart,
		}, key, ts6s+30)
		if _, ok := awaitMatching(t, sink, udp2, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.CommandAck)
			return isAck && ack.Command == mavcodec.MAVCmdMissionStart && ack.Result == mavcodec.MAVResultAccepted
		}); !ok {
			t.Fatal("post-watermark 300 did not start mission")
		}

		// 4. While Running: send clock-skewed (> 5s future: ts6s + 700_000) #84 and 176(Teleop) takeovers.
		// Both must be dropped BEFORE replay state commit, leaving mission Running AND allowing valid ts6s+40 #84 takeover afterward!
		sendUDP(t, sink, udp2, 8, mavcodec.SetPositionTargetLocalNED{
			TargetSystem: 2, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
			TypeMask: PositionTargetVelocityYawRateMask, Vx: -1.0, Vy: 2.0,
		}, key, ts6s+700_000)
		sendUDP(t, sink, udp2, 9, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1001100)),
		}, key, ts6s+800_000)
		time.Sleep(80 * time.Millisecond)
		if st2, _ := sw.VehicleState(2); st2.Mode != mavcodec.ModeAutonomousVelocity || st2.Authority != mavcodec.AuthorityCompanionAutonomous {
			t.Fatalf("future-skewed #84/176 interrupted Running mission: %+v", st2)
		}

		// Valid in-window #84 at ts6s+40 (< dropped ts6s+700_000!) succeeds because replay watermark was NOT poisoned!
		sendUDP(t, sink, udp2, 10, mavcodec.SetPositionTargetLocalNED{
			TargetSystem: 2, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
			TypeMask: PositionTargetVelocityYawRateMask, Vx: 0.0, Vy: 1.5,
		}, key, ts6s+40)
		if _, ok := awaitMatching(t, sink, udp2, key, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStatePaused
		}); !ok {
			t.Fatal("valid in-window #84 takeover failed after future-skewed drop")
		}
		if st2, _ := sw.VehicleState(2); st2.Mode != mavcodec.ModeTeleopVelocity || st2.Authority != mavcodec.AuthorityCompanionTeleop {
			t.Fatalf("valid #84 takeover state = %+v, want P2 ModeTeleopVelocity", st2)
		}
	})

	t.Run("live UDP Rover 180deg boustrophedon hairpin, crabbing SurfaceBoat param2 sweep under GCS silence, and takeover/disarm matrix", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		sw, err := Start(context.Background(), Config{
			TargetAddr:     sink.LocalAddr().String(),
			KinematicsHz:   25.0,
			HeartbeatHz:    2.0,
			DeadmanTimeout: 160 * time.Millisecond,
			HasOriginLLA:   true,
			OriginLLA:      origin,
			Peers: []PeerSpec{
				{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition, NED: &[3]float64{0, 0, 0}},
				{SysID: 3, Domain: mavcodec.DomainSurfaceBoat, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition, NED: &[3]float64{0, 0, 0}},
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sw.Stop(context.Background()) }()

		apRover, _ := sw.VehicleLocalAddr(2)
		apBoat, _ := sw.VehicleLocalAddr(3)
		udpRover := net.UDPAddrFromAddrPort(apRover)
		udpBoat := net.UDPAddrFromAddrPort(apBoat)

		// SurfaceBoat #3 boots at its default [0.5, 0.0] m/s North cross-current (below 1.5 m/s cruise speed) with zero MAV_CMD_USER_1 override.
		if stInit, ok := sw.VehicleState(3); !ok || stInit.CrossCurrentNED != ([2]float64{0.5, 0.0}) {
			t.Fatalf("SurfaceBoat #3 default startup current = %+v, want [0.5 0]", stInit.CrossCurrentNED)
		}

		// Upload 3-waypoint 180° hairpin sweep to Rover: (6, 0) -> (6, 5) -> (0, 5) (total ~17m at 2.0 m/s => ~6.5s).
		roverWPs := []mavcodec.MissionItemInt{
			makeWaypointItem(0, 6.0, 0.0, origin),
			makeWaypointItem(1, 6.0, 5.0, origin),
			makeWaypointItem(2, 0.0, 5.0, origin),
		}
		sendUDP(t, sink, udpRover, 2, mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 3}, mavcodec.SigningKey{}, 0)
		for i, wp := range roverWPs {
			wp.TargetSystem = 2
			if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
				req, isReq := m.(mavcodec.MissionRequestInt)
				return isReq && int(req.Seq) == i
			}); !ok {
				t.Fatalf("Rover missing REQUEST_INT(%d)", i)
			}
			sendUDP(t, sink, udpRover, uint8(3+i), wp, mavcodec.SigningKey{}, 0)
		}
		if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.MissionAck)
			return isAck && ack.Type == mavcodec.MAVMissionAccepted
		}); !ok {
			t.Fatal("Rover upload ACCEPTED missing")
		}

		// Read-only download check on Rover (#43 -> #44(3) -> #51(1) -> #73(1)).
		sendUDP(t, sink, udpRover, 10, mavcodec.MissionRequestList{TargetSystem: 2, TargetComponent: 1}, mavcodec.SigningKey{}, 0)
		if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			cnt, isCnt := m.(mavcodec.MissionCount)
			return isCnt && cnt.Count == 3
		}); !ok {
			t.Fatal("Rover #43 -> #44(3) missing")
		}
		sendUDP(t, sink, udpRover, 11, mavcodec.MissionRequestInt{TargetSystem: 2, TargetComponent: 1, Seq: 1}, mavcodec.SigningKey{}, 0)
		if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			it, isIt := m.(mavcodec.MissionItemInt)
			return isIt && it.Seq == 1 && it.X == roverWPs[1].X && it.Y == roverWPs[1].Y
		}); !ok {
			t.Fatal("Rover #51(1) -> #73(1) readback mismatch")
		}

		// Upload 2-waypoint Eastward sweep to SurfaceBoat: (0, 6) with param2=3.5m override -> (0, 12) default 3.0m.
		boatWP0 := makeWaypointItem(0, 0.0, 6.0, origin)
		boatWP0.TargetSystem = 3
		boatWP0.Param2 = 3.5
		boatWP1 := makeWaypointItem(1, 0.0, 12.0, origin)
		boatWP1.TargetSystem = 3
		sendUDP(t, sink, udpBoat, 20, mavcodec.MissionCount{TargetSystem: 3, TargetComponent: 1, Count: 2}, mavcodec.SigningKey{}, 0)
		for i, wp := range []mavcodec.MissionItemInt{boatWP0, boatWP1} {
			if _, ok := awaitMatching(t, sink, udpBoat, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
				req, isReq := m.(mavcodec.MissionRequestInt)
				return isReq && int(req.Seq) == i
			}); !ok {
				t.Fatalf("Boat missing REQUEST_INT(%d)", i)
			}
			sendUDP(t, sink, udpBoat, uint8(21+i), wp, mavcodec.SigningKey{}, 0)
		}
		if _, ok := awaitMatching(t, sink, udpBoat, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.MissionAck)
			return isAck && ack.Type == mavcodec.MAVMissionAccepted
		}); !ok {
			t.Fatal("Boat upload ACCEPTED missing")
		}

		// Start both missions (zero GCS HEARTBEATs sent — lost-GCS continuation law!).
		sendUDP(t, sink, udpRover, 30, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart}, mavcodec.SigningKey{}, 0)
		sendUDP(t, sink, udpBoat, 31, mavcodec.CommandLong{TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart}, mavcodec.SigningKey{}, 0)

		var (
			roverReached []uint16
			boatReached  []uint16
			roverDone    bool
			boatDone     bool
			sawBoatCrab  bool
		)
		buf := make([]byte, 512)
		sweepDeadline := time.Now().Add(9 * time.Second)
		for time.Now().Before(sweepDeadline) && (!roverDone || !boatDone) {
			if stB, ok := sw.VehicleState(3); ok && stB.Mode == mavcodec.ModeAutonomousVelocity {
				// Moving East against +North current: bow yaws South-of-East (> 93 deg) while ground track stays ~East.
				if stB.YawDeg > 93.0 && stB.YawDeg < 160.0 && stB.Vel[1] > 1.0 {
					sawBoatCrab = true
				}
			}
			_ = sink.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			switch m := f.Message.(type) {
			case mavcodec.MissionItemReached:
				switch f.SystemID {
				case 2:
					roverReached = append(roverReached, m.Seq)
				case 3:
					boatReached = append(boatReached, m.Seq)
				}
			case mavcodec.MissionCurrent:
				if f.SystemID == 2 && m.MissionState == mavcodec.MissionStateComplete {
					roverDone = true
				}
				if f.SystemID == 3 && m.MissionState == mavcodec.MissionStateComplete {
					boatDone = true
				}
			}
		}
		if !roverDone || len(roverReached) != 3 || roverReached[0] != 0 || roverReached[1] != 1 || roverReached[2] != 2 {
			t.Fatalf("Rover 180deg hairpin incomplete: done=%v reached=%v", roverDone, roverReached)
		}
		if !boatDone || len(boatReached) != 2 || boatReached[0] != 0 || boatReached[1] != 1 || !sawBoatCrab {
			t.Fatalf("SurfaceBoat crab sweep incomplete: done=%v reached=%v sawCrab=%v", boatDone, boatReached, sawBoatCrab)
		}
		stR, _ := sw.VehicleState(2)
		stB, _ := sw.VehicleState(3)
		if stR.Mode != mavcodec.ModeHoldPosition || stR.Authority != mavcodec.AuthorityCompanionAutonomous || stR.Vel != ([3]float64{}) || stR.GCSHeartbeatCount != 0 {
			t.Fatalf("Rover post-completion state = %+v, want P3 HoldPosition vel=0 gcsHB=0", stR)
		}
		if stB.Mode != mavcodec.ModeHoldPosition || stB.Authority != mavcodec.AuthorityCompanionAutonomous || stB.Vel != ([3]float64{}) || stB.CrossCurrentNED != ([2]float64{0.5, 0}) {
			t.Fatalf("Boat post-completion state = %+v, want P3 HoldPosition vel=0 retained current", stB)
		}

		// Takeover & fault matrix on Rover: restart from seq=0 (Rover is currently near (0, 5), heading toward (6, 0)).
		sendUDP(t, sink, udpRover, 40, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart}, mavcodec.SigningKey{}, 0)
		if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStateActive
		}); !ok {
			t.Fatal("Rover restart ACTIVE missing")
		}

		// (a) #84 teleop takeover -> P2 ModeTeleopVelocity + #42 PAUSED -> after >160ms silence settles to P3 ModeHoldPosition!
		sendUDP(t, sink, udpRover, 41, mavcodec.SetPositionTargetLocalNED{
			TargetSystem: 2, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
			TypeMask: PositionTargetVelocityYawRateMask, Vx: 0, Vy: -1.0,
		}, mavcodec.SigningKey{}, 0)
		if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStatePaused
		}); !ok {
			t.Fatal("Rover #84 takeover PAUSED missing")
		}
		time.Sleep(240 * time.Millisecond)
		if st, _ := sw.VehicleState(2); st.Mode != mavcodec.ModeHoldPosition || st.Authority != mavcodec.AuthorityCompanionAutonomous ||
			st.Flags.TeleopDeadmanClamped || st.Vel != ([3]float64{}) {
			t.Fatalf("after #84 deadman release: got %+v, want P3 ModeHoldPosition unclamped vel=0", st)
		}

		// (b) Resume (193(1)) -> explicit DO_SET_MODE(Auto) pauses with zeroed propulsion velocity (no demo orbit jump).
		sendUDP(t, sink, udpRover, 42, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, mavcodec.SigningKey{}, 0)
		_, _ = awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStateActive
		})
		sendUDP(t, sink, udpRover, 43, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
			Param1: 1, Param2: float32(uint32(0xB1001200)),
		}, mavcodec.SigningKey{}, 0)
		_, _ = awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStatePaused
		})
		if st, _ := sw.VehicleState(2); st.Mode != mavcodec.ModeAutonomousVelocity || st.Authority != mavcodec.AuthorityCompanionAutonomous || st.Vel != ([3]float64{}) {
			t.Fatalf("after explicit DO_SET_MODE(Auto): got %+v, want zeroed P3 ModeAutonomousVelocity", st)
		}

		// (c) Resume -> PulseCRSFOverride / RestoreCompanionTeleop & TriggerTrunkPull / RestoreTrunkHealth hold P3 HoldPosition without auto-resume.
		sendUDP(t, sink, udpRover, 44, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, mavcodec.SigningKey{}, 0)
		_, _ = awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStateActive
		})
		if err := sw.PulseCRSFOverride(2); err != nil {
			t.Fatalf("PulseCRSFOverride: %v", err)
		}
		if err := sw.RestoreCompanionTeleop(2); err != nil {
			t.Fatalf("RestoreCompanionTeleop: %v", err)
		}
		if st, _ := sw.VehicleState(2); st.Mode != mavcodec.ModeHoldPosition || st.Authority != mavcodec.AuthorityCompanionAutonomous || st.Vel != ([3]float64{}) {
			t.Fatalf("after RestoreCompanionTeleop: got %+v, want P3 HoldPosition", st)
		}

		sendUDP(t, sink, udpRover, 45, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, mavcodec.SigningKey{}, 0)
		_, _ = awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStateActive
		})
		if err := sw.TriggerTrunkPull(2); err != nil {
			t.Fatalf("TriggerTrunkPull: %v", err)
		}
		if err := sw.RestoreTrunkHealth(2); err != nil {
			t.Fatalf("RestoreTrunkHealth: %v", err)
		}
		if st, _ := sw.VehicleState(2); st.Mode != mavcodec.ModeHoldPosition || st.Authority != mavcodec.AuthorityCompanionAutonomous || st.Vel != ([3]float64{}) {
			t.Fatalf("after RestoreTrunkHealth: got %+v, want P3 HoldPosition", st)
		}

		// (d) SetVehicleLinkTier(DirectBench -> SitlLocal) and SetVehicleLocalKinematics pause a Running mission cleanly.
		sendUDP(t, sink, udpRover, 46, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, mavcodec.SigningKey{}, 0)
		_, _ = awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStateActive
		})
		if err := sw.SetVehicleLinkTier(2, mavcodec.LinkTierDirectBench); err != nil {
			t.Fatalf("SetVehicleLinkTier(DirectBench): %v", err)
		}
		if st, _ := sw.VehicleState(2); st.Mode != mavcodec.ModeHoldPosition || st.Vel != ([3]float64{}) {
			t.Fatalf("after SetVehicleLinkTier(DirectBench): %+v", st)
		}
		_ = sw.SetVehicleLinkTier(2, mavcodec.LinkTierSITLLocal)
		sendUDP(t, sink, udpRover, 47, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1}, mavcodec.SigningKey{}, 0)
		_, _ = awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStateActive
		})
		if err := sw.SetVehicleLocalKinematics(2, [3]float64{1, 1, 0}, [3]float64{}); err != nil {
			t.Fatalf("SetVehicleLocalKinematics: %v", err)
		}
		if st, _ := sw.VehicleState(2); st.Mode != mavcodec.ModeHoldPosition || st.Authority != mavcodec.AuthorityCompanionAutonomous {
			t.Fatalf("after SetVehicleLocalKinematics: %+v", st)
		}

		// (e) Disarm (31010 Param5=0) resets runner to Idle (#42 NOT_STARTED, seq=0), preserves stored waypoints, and denies Continue after re-arm!
		sendUDP(t, sink, udpRover, 48, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0,
		}, mavcodec.SigningKey{}, 0)
		if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			curr, isCurr := m.(mavcodec.MissionCurrent)
			return isCurr && curr.MissionState == mavcodec.MissionStateNotStarted && curr.Seq == 0 && curr.Total == 3
		}); !ok {
			t.Fatal("disarm did not reset runner to NOT_STARTED seq=0 total=3")
		}
		sendUDP(t, sink, udpRover, 49, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 1,
		}, mavcodec.SigningKey{}, 0)
		_, _ = awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.CommandAck)
			return isAck && ack.Command == mavcodec.MAVCmdUser1 && ack.Result == mavcodec.MAVResultAccepted
		})
		sendUDP(t, sink, udpRover, 50, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1,
		}, mavcodec.SigningKey{}, 0)
		if _, ok := awaitMatching(t, sink, udpRover, mavcodec.SigningKey{}, 600*time.Millisecond, func(m mavcodec.Message) bool {
			ack, isAck := m.(mavcodec.CommandAck)
			return isAck && ack.Command == mavcodec.MAVCmdDoPauseContinue && ack.Result == mavcodec.MAVResultDenied
		}); !ok {
			t.Fatal("Continue (193(1)) after disarm + re-arm was not DENIED")
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestRound1ReviewFindingsClearUnusedParamsRestoresTakeoverBoundaryAnd1HzCadence(t *testing.T) {
	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}
	base := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)

	newDispatchedRover := func(t *testing.T) (*Swarm, *simVehicle, *net.UDPConn, *time.Time) {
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

		cur := base
		vs := seedVehicleFromSpec(0, PeerSpec{
			SysID:    2,
			Domain:   mavcodec.DomainRover,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeHoldPosition,
			NED:      &[3]float64{0, 0, 0},
		})
		vs.conn = txConn
		vs.lastMotionAt = cur
		sw := &Swarm{
			cfg: resolvedConfig{
				targetAddr:     sink.LocalAddr().(*net.UDPAddr),
				deadmanTimeout: DefaultDeadmanTimeout,
				originLLA:      origin,
				nowFn:          func() time.Time { return cur },
			},
			sysids:       []uint8{2},
			vehicles:     map[uint8]*simVehicle{2: vs},
			deadlineWake: make(chan struct{}, 1),
			startedAt:    cur,
		}
		return sw, vs, sink, &cur
	}

	drainSent := func(t *testing.T, sw *Swarm, sink *net.UDPConn, prevSent uint64) []mavcodec.Message {
		t.Helper()
		want := int(sw.Stats().SentDatagrams - prevSent)
		if want == 0 {
			return nil
		}
		out := make([]mavcodec.Message, 0, want)
		buf := make([]byte, 512)
		_ = sink.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		for i := 0; i < want; i++ {
			n, _, err := sink.ReadFromUDP(buf)
			if err != nil {
				t.Fatalf("drainSent(%d/%d): %v", i, want, err)
			}
			fr, err := mavcodec.DecodeFrame(buf[:n])
			if err != nil {
				t.Fatalf("DecodeFrame(%d/%d): %v", i, want, err)
			}
			out = append(out, fr.Message)
		}
		return out
	}

	uploadAndStartN100 := func(t *testing.T, sw *Swarm, vs *simVehicle, sink *net.UDPConn, cur *time.Time) {
		t.Helper()
		prev := sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 1},
		}, *cur)
		wp := makeWaypointItem(0, 100.0, 0.0, origin)
		wp.TargetSystem = 2
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190, Message: wp,
		}, *cur)
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart},
		}, *cur)
		_ = drainSent(t, sw, sink, prev)
	}

	t.Run("Finding 1: Clear preserves zeroed Auto and pending P2/P1/P4 release-to-Hold while subsequent explicit Auto re-anchors at current NED", func(t *testing.T) {
		// (a) Start Rover N=0->100, advance 5s to N=10, 176(Auto) -> zeroed Auto, Clear (#45), advance 50ms & 1s -> 0 displacement!
		sw, vs, sink, cur := newDispatchedRover(t)
		uploadAndStartN100(t, sw, vs, sink, cur)

		*cur = cur.Add(5 * time.Second)
		prev := sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(uint32(0xB1001200)),
			},
		}, *cur)
		_ = drainSent(t, sw, sink, prev)
		pausedNED := vs.ned
		if math.Abs(pausedNED[0]-10.0) > 0.05 || vs.vel != ([3]float64{}) {
			t.Fatalf("after 5s + 176(Auto): ned=%v vel=%v, want N~10 vel=[0,0,0]", pausedNED, vs.vel)
		}

		// Clear via inbound dispatcher (#45): must NOT start demo orbit!
		prev = sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1},
		}, *cur)
		clrMsgs := drainSent(t, sw, sink, prev)
		if len(clrMsgs) != 2 || clrMsgs[0].(mavcodec.MissionAck).Type != mavcodec.MAVMissionAccepted ||
			clrMsgs[1].(mavcodec.MissionCurrent).MissionState != mavcodec.MissionStateNoMission {
			t.Fatalf("Clear replies = %+v, want ACCEPTED + NO_MISSION", clrMsgs)
		}

		for _, dt := range []time.Duration{50 * time.Millisecond, time.Second} {
			*cur = cur.Add(dt)
			advanceVehicleMotionLocked(vs, *cur)
			if vs.ned != pausedNED || vs.vel != ([3]float64{}) {
				t.Fatalf("Clear in zeroed Auto started uncommanded motion after %v: ned=%v (was %v) vel=%v",
					dt, vs.ned, pausedNED, vs.vel)
			}
		}

		// Subsequent explicit no-mission 176(Auto) re-anchors orbit at pausedNED without jump and begins smooth orbit motion.
		prev = sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1,
				Command: mavcodec.MAVCmdDoSetMode,
				Param1:  1, Param2: float32(uint32(0xB1001200)),
			},
		}, *cur)
		_ = drainSent(t, sw, sink, prev)
		if vs.ned != pausedNED {
			t.Fatalf("explicit no-mission Auto jumped immediately: %v -> %v", pausedNED, vs.ned)
		}
		*cur = cur.Add(50 * time.Millisecond)
		advanceVehicleMotionLocked(vs, *cur)
		stepDist := math.Hypot(vs.ned[0]-pausedNED[0], vs.ned[1]-pausedNED[1])
		if stepDist <= 0.01 || stepDist > 0.40 {
			t.Fatalf("re-anchored post-clear orbit 50ms step = %.6f m (%v -> %v), want smooth 0.01..0.40 m",
				stepDist, pausedNED, vs.ned)
		}

		// (b) Both #84 takeover and 176(Teleop) takeover + Clear at 20ms still hold P2 at 300ms and release to P3 Hold at 301ms!
		for _, useSetMode := range []bool{false, true} {
			swT, vsT, sinkT, curT := newDispatchedRover(t)
			uploadAndStartN100(t, swT, vsT, sinkT, curT)
			tTakeover := *curT
			prevT := swT.Stats().SentDatagrams
			if useSetMode {
				_ = swT.handleInboundFrameLocked(vsT, mavcodec.Frame{
					SystemID: 255, ComponentID: 190,
					Message: mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
						Param1: 1, Param2: float32(uint32(0xB1001100)),
					},
				}, tTakeover)
			} else {
				_ = swT.handleInboundFrameLocked(vsT, mavcodec.Frame{
					SystemID: 255, ComponentID: 190,
					Message: mavcodec.SetPositionTargetLocalNED{
						TargetSystem: 2, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
						TypeMask: PositionTargetVelocityYawRateMask, Vx: 0, Vy: 1.0,
					},
				}, tTakeover)
			}
			// Clear at +20ms
			*curT = tTakeover.Add(20 * time.Millisecond)
			_ = swT.handleInboundFrameLocked(vsT, mavcodec.Frame{
				SystemID: 255, ComponentID: 190,
				Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1},
			}, *curT)
			_ = drainSent(t, swT, sinkT, prevT)

			// At +300ms: still P2 ModeTeleopVelocity
			*curT = tTakeover.Add(300 * time.Millisecond)
			swT.checkDeadlinesLocked(*curT)
			if vsT.authority != mavcodec.AuthorityCompanionTeleop || vsT.mode != mavcodec.ModeTeleopVelocity {
				t.Fatalf("useSetMode=%v at 300ms after Clear: auth=%d mode=%d, want P2 Teleop", useSetMode, vsT.authority, vsT.mode)
			}
			// At +301ms: releases to P3 ModeHoldPosition!
			*curT = tTakeover.Add(301 * time.Millisecond)
			prevT = swT.Stats().SentDatagrams
			swT.checkDeadlinesLocked(*curT)
			_ = drainSent(t, swT, sinkT, prevT)
			if vsT.authority != mavcodec.AuthorityCompanionAutonomous || vsT.mode != mavcodec.ModeHoldPosition || vsT.vel != ([3]float64{}) {
				t.Fatalf("useSetMode=%v at 301ms after Clear: auth=%d mode=%d vel=%v, want P3 Hold vel=0",
					useSetMode, vsT.authority, vsT.mode, vsT.vel)
			}
		}

		// (c) P1 override (hook & 31010) + Clear -> P1 release returns P3 HoldPosition; P4 fault (hook & 31010 blackout) + Clear -> P4 recovery returns P3 HoldPosition.
		swP1, vsP1, sinkP1, curP1 := newDispatchedRover(t)
		uploadAndStartN100(t, swP1, vsP1, sinkP1, curP1)
		_ = swP1.PulseCRSFOverride(2)
		_ = swP1.handleInboundFrameLocked(vsP1, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1},
		}, *curP1)
		_ = swP1.RestoreCompanionTeleop(2)
		if vsP1.authority != mavcodec.AuthorityCompanionAutonomous || vsP1.mode != mavcodec.ModeHoldPosition || vsP1.vel != ([3]float64{}) {
			t.Fatalf("P1 release after Clear: auth=%d mode=%d vel=%v, want P3 Hold", vsP1.authority, vsP1.mode, vsP1.vel)
		}

		swP4, vsP4, sinkP4, curP4 := newDispatchedRover(t)
		uploadAndStartN100(t, swP4, vsP4, sinkP4, curP4)
		_ = swP4.TriggerTrunkPull(2)
		_ = swP4.handleInboundFrameLocked(vsP4, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1},
		}, *curP4)
		_ = swP4.RestoreTrunkHealth(2)
		if vsP4.authority != mavcodec.AuthorityCompanionAutonomous || vsP4.mode != mavcodec.ModeHoldPosition || vsP4.vel != ([3]float64{}) {
			t.Fatalf("P4 RestoreTrunkHealth after Clear: auth=%d mode=%d vel=%v, want P3 Hold", vsP4.authority, vsP4.mode, vsP4.vel)
		}

		swBlk, vsBlk, sinkBlk, curBlk := newDispatchedRover(t)
		uploadAndStartN100(t, swBlk, vsBlk, sinkBlk, curBlk)
		prevBlk := swBlk.Stats().SentDatagrams
		_ = swBlk.handleInboundFrameLocked(vsBlk, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 200, Param2: -1, Param5: -1},
		}, *curBlk)
		_ = swBlk.handleInboundFrameLocked(vsBlk, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1},
		}, *curBlk)
		*curBlk = curBlk.Add(200 * time.Millisecond)
		swBlk.checkDeadlinesLocked(*curBlk)
		_ = drainSent(t, swBlk, sinkBlk, prevBlk)
		if vsBlk.authority != mavcodec.AuthorityCompanionAutonomous || vsBlk.mode != mavcodec.ModeHoldPosition || vsBlk.vel != ([3]float64{}) {
			t.Fatalf("P4 blackout expiry after Clear: auth=%d mode=%d vel=%v, want P3 Hold", vsBlk.authority, vsBlk.mode, vsBlk.vel)
		}

		// Wire 31010 CRSF=1 -> Clear -> 31010 CRSF=0 also returns P3 HoldPosition.
		swCrsf, vsCrsf, sinkCrsf, curCrsf := newDispatchedRover(t)
		uploadAndStartN100(t, swCrsf, vsCrsf, sinkCrsf, curCrsf)
		prevCrsf := swCrsf.Stats().SentDatagrams
		_ = swCrsf.handleInboundFrameLocked(vsCrsf, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: 1, Param5: -1},
		}, *curCrsf)
		_ = swCrsf.handleInboundFrameLocked(vsCrsf, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1},
		}, *curCrsf)
		_ = swCrsf.handleInboundFrameLocked(vsCrsf, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: 0, Param5: -1},
		}, *curCrsf)
		_ = drainSent(t, swCrsf, sinkCrsf, prevCrsf)
		if vsCrsf.authority != mavcodec.AuthorityCompanionAutonomous || vsCrsf.mode != mavcodec.ModeHoldPosition || vsCrsf.vel != ([3]float64{}) {
			t.Fatalf("31010 CRSF off after Clear: auth=%d mode=%d vel=%v, want P3 Hold", vsCrsf.authority, vsCrsf.mode, vsCrsf.vel)
		}

		// Sibling store replacement (#44 + #73) while in zeroed Auto also preserves zeroed Auto without starting demo orbit.
		swRep, vsRep, sinkRep, curRep := newDispatchedRover(t)
		uploadAndStartN100(t, swRep, vsRep, sinkRep, curRep)
		*curRep = curRep.Add(2 * time.Second)
		prevRep := swRep.Stats().SentDatagrams
		_ = swRep.handleInboundFrameLocked(vsRep, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1001200))},
		}, *curRep)
		_ = swRep.handleInboundFrameLocked(vsRep, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 1},
		}, *curRep)
		wpRep := makeWaypointItem(0, 60.0, 20.0, origin)
		wpRep.TargetSystem = 2
		_ = swRep.handleInboundFrameLocked(vsRep, mavcodec.Frame{
			SystemID: 255, ComponentID: 190, Message: wpRep,
		}, *curRep)
		_ = drainSent(t, swRep, sinkRep, prevRep)
		nedBeforeRepStep := vsRep.ned
		*curRep = curRep.Add(50 * time.Millisecond)
		advanceVehicleMotionLocked(vsRep, *curRep)
		if vsRep.ned != nedBeforeRepStep || vsRep.vel != ([3]float64{}) {
			t.Fatalf("store replacement in zeroed Auto started uncommanded motion: %v -> %v vel=%v",
				nedBeforeRepStep, vsRep.ned, vsRep.vel)
		}
	})

	t.Run("Finding 2: 193 and 224 accept nonzero finite unused parameters while keeping finiteness, 300 zero rule, empty 224 FAILED, and signed stop-exempt 193(0)", func(t *testing.T) {
		sw, vs, sink, cur := newDispatchedRover(t)

		// Empty 224 with nonzero finite Param3..Param7 returns MAV_RESULT_FAILED.
		prev := sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1,
				Command: mavcodec.MAVCmdDoSetMissionCurrent,
				Param1:  0, Param2: 0, Param3: 1.0, Param4: -2.0, Param5: 3.0, Param6: 4.0, Param7: 5.0,
			},
		}, *cur)
		emptyMsgs := drainSent(t, sw, sink, prev)
		if len(emptyMsgs) == 0 || emptyMsgs[0].(mavcodec.CommandAck).Result != mavcodec.MAVResultFailed {
			t.Fatalf("empty 224 with nonzero unused params = %+v, want FAILED", emptyMsgs)
		}

		uploadAndStartN100(t, sw, vs, sink, cur)

		// 300 still enforces Param3..Param7 == 0.0.
		prev = sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart, Param3: 1.0,
			},
		}, *cur)
		if m := drainSent(t, sw, sink, prev); len(m) == 0 || m[0].(mavcodec.CommandAck).Result != mavcodec.MAVResultDenied {
			t.Fatalf("300 with Param3=1 = %+v, want DENIED", m)
		}

		// 193(0) with Param2=1, Param6=9 pauses Running -> Paused (ACCEPTED)!
		prev = sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue,
				Param1: 0, Param2: 1, Param6: 9,
			},
		}, *cur)
		pMsgs := drainSent(t, sw, sink, prev)
		if len(pMsgs) == 0 || pMsgs[0].(mavcodec.CommandAck).Result != mavcodec.MAVResultAccepted || vs.mission.runnerState != missionRunnerPaused {
			t.Fatalf("193(0, param2=1) = %+v state=%d, want ACCEPTED + Paused", pMsgs, vs.mission.runnerState)
		}

		// 224(0, 0) with Param3=1, Param7=8 succeeds (ACCEPTED)!
		prev = sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMissionCurrent,
				Param1: 0, Param2: 0, Param3: 1, Param7: 8,
			},
		}, *cur)
		if m := drainSent(t, sw, sink, prev); len(m) == 0 || m[0].(mavcodec.CommandAck).Result != mavcodec.MAVResultAccepted {
			t.Fatalf("224(0, 0, param3=1) = %+v, want ACCEPTED", m)
		}

		// 193(1) with Param7=1 resumes Paused -> Running (ACCEPTED)!
		prev = sw.Stats().SentDatagrams
		_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
			SystemID: 255, ComponentID: 190,
			Message: mavcodec.CommandLong{
				TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue,
				Param1: 1, Param7: 1,
			},
		}, *cur)
		if m := drainSent(t, sw, sink, prev); len(m) == 0 || m[0].(mavcodec.CommandAck).Result != mavcodec.MAVResultAccepted || vs.mission.runnerState != missionRunnerRunning {
			t.Fatalf("193(1, param7=1) failed to resume Running: msgs=%+v state=%d", m, vs.mission.runnerState)
		}

		// Non-finite unused Param7=NaN on 193(0) is still DENIED and NOT stop-exempt!
		badPause := mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue,
			Param1: 0, Param7: float32(math.NaN()),
		}
		if exemptFromStartClockBound(mavcodec.DomainRover, badPause) {
			t.Fatal("193(0) with NaN Param7 must not be exemptFromStartClockBound")
		}
		finiteUnusedPause := mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue,
			Param1: 0, Param2: 1.0, Param7: -3.0,
		}
		if !exemptFromStartClockBound(mavcodec.DomainRover, finiteUnusedPause) {
			t.Fatal("193(0) with finite unused Param2=1 must be exemptFromStartClockBound")
		}

		// Live signed IngressNetworkSigned UDP check: skewed timestamp (> 5s) finite 193(0, Param2=1) is stop-exempt and pauses Running!
		rawKey := make([]byte, mavcodec.SigningKeySize)
		for i := range rawKey {
			rawKey[i] = byte(0x91 + i)
		}
		key, _ := mavcodec.NewSigningKey(rawKey)
		sigSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP sigSink: %v", err)
		}
		defer func() { _ = sigSink.Close() }()
		var clkMu sync.Mutex
		sigNow := base
		swSig, err := Start(context.Background(), Config{
			TargetAddr:   sigSink.LocalAddr().String(),
			KinematicsHz: 10.0,
			HeartbeatHz:  1.0,
			SigningKey:   key,
			Now:          func() time.Time { clkMu.Lock(); defer clkMu.Unlock(); return sigNow },
			Peers: []PeerSpec{{
				SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal,
				Mode: mavcodec.ModeHoldPosition, Ingress: IngressNetworkSigned, NED: &[3]float64{0, 0, 0},
			}},
		})
		if err != nil {
			t.Fatalf("Start signed: %v", err)
		}
		defer func() { _ = swSig.Stop(context.Background()) }()
		apSig, _ := swSig.VehicleLocalAddr(2)
		udpSig := net.UDPAddrFromAddrPort(apSig)
		clkMu.Lock()
		sigNow = base.Add(6 * time.Second)
		clkMu.Unlock()
		ts6, _ := mavcodec.SigningTimestampFromTime(base.Add(6 * time.Second))

		sendSigned := func(seq uint8, msg mavcodec.Message, ts uint64) {
			raw, eErr := mavcodec.EncodeSignedFrame(mavcodec.Frame{
				Sequence: seq, SystemID: 255, ComponentID: 190, Message: msg,
			}, key, 1, ts)
			if eErr != nil {
				t.Fatalf("EncodeSignedFrame: %v", eErr)
			}
			_, _ = sigSink.WriteToUDP(raw, udpSig)
		}
		awaitSigned := func(match func(mavcodec.Message) bool) {
			buf := make([]byte, 512)
			dl := time.Now().Add(800 * time.Millisecond)
			for time.Now().Before(dl) {
				_ = sigSink.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
				n, _, rErr := sigSink.ReadFromUDP(buf)
				if rErr != nil {
					continue
				}
				fr, _, dErr := mavcodec.DecodeVerifiedFrame(buf[:n], key)
				if dErr == nil && match(fr.Message) {
					return
				}
			}
			t.Fatal("timed out awaiting signed reply")
		}
		sendSigned(1, mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 1}, ts6+10)
		awaitSigned(func(m mavcodec.Message) bool { _, ok := m.(mavcodec.MissionRequestInt); return ok })
		wp := makeWaypointItem(0, 80, 0, origin)
		wp.TargetSystem = 2
		sendSigned(2, wp, ts6+20)
		awaitSigned(func(m mavcodec.Message) bool {
			a, ok := m.(mavcodec.MissionAck)
			return ok && a.Type == mavcodec.MAVMissionAccepted
		})
		sendSigned(3, mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart}, ts6+30)
		awaitSigned(func(m mavcodec.Message) bool {
			a, ok := m.(mavcodec.CommandAck)
			return ok && a.Command == mavcodec.MAVCmdMissionStart && a.Result == mavcodec.MAVResultAccepted
		})
		// Skewed timestamp (+9 s > 5 s bound) finite 193(0, Param2=1) is stop-exempt and ACCEPTED!
		sendSigned(4, finiteUnusedPause, ts6+900_000)
		awaitSigned(func(m mavcodec.Message) bool {
			a, ok := m.(mavcodec.CommandAck)
			return ok && a.Command == mavcodec.MAVCmdDoPauseContinue && a.Result == mavcodec.MAVResultAccepted
		})
	})

	t.Run("Finding 3: Redundant and post-resume RestoreCompanionTeleop and RestoreTrunkHealth preserve Running, P3 Auto heartbeat, and Pure Pursuit motion", func(t *testing.T) {
		for _, useTrunk := range []bool{false, true} {
			sw, vs, sink, cur := newDispatchedRover(t)
			uploadAndStartN100(t, sw, vs, sink, cur)

			// 1. Direct redundant restore right after Start:
			prev := sw.Stats().SentDatagrams
			if useTrunk {
				if err := sw.RestoreTrunkHealth(2); err != nil {
					t.Fatalf("RestoreTrunkHealth: %v", err)
				}
			} else {
				if err := sw.RestoreCompanionTeleop(2); err != nil {
					t.Fatalf("RestoreCompanionTeleop: %v", err)
				}
			}
			msgs := drainSent(t, sw, sink, prev)
			if len(msgs) != 1 {
				t.Fatalf("useTrunk=%v direct restore msgs = %+v, want 1 HEARTBEAT", useTrunk, msgs)
			}
			vh, err := mavcodec.DecodeHeartbeat(msgs[0].(mavcodec.Heartbeat))
			if err != nil || vh.Custom.ControlAuthority != mavcodec.AuthorityCompanionAutonomous ||
				vh.Custom.CompanionMode != mavcodec.ModeAutonomousVelocity {
				t.Fatalf("useTrunk=%v direct restore heartbeat = %+v (err=%v), want P3 Auto", useTrunk, vh, err)
			}
			if curr := vs.mission.missionCurrentMsg(); curr.MissionState != mavcodec.MissionStateActive {
				t.Fatalf("useTrunk=%v direct restore #42 = %+v, want ACTIVE", useTrunk, curr)
			}
			*cur = cur.Add(time.Second)
			advanceVehicleMotionLocked(vs, *cur)
			if math.Abs(vs.ned[0]-2.0) > 0.05 || vs.authority != mavcodec.AuthorityCompanionAutonomous || vs.mode != mavcodec.ModeAutonomousVelocity {
				t.Fatalf("useTrunk=%v motion after direct restore: ned=%v auth=%d mode=%d, want N~2.0m P3 Auto",
					useTrunk, vs.ned, vs.authority, vs.mode)
			}

			// 2. Paired override/pull -> first restore (P3 Hold, PAUSED) -> 193(1) Resume -> repeated restore while Running:
			prev = sw.Stats().SentDatagrams
			if useTrunk {
				_ = sw.TriggerTrunkPull(2)
				_ = sw.RestoreTrunkHealth(2)
			} else {
				_ = sw.PulseCRSFOverride(2)
				_ = sw.RestoreCompanionTeleop(2)
			}
			if vs.mission.missionCurrentMsg().MissionState != mavcodec.MissionStatePaused ||
				vs.authority != mavcodec.AuthorityCompanionAutonomous || vs.mode != mavcodec.ModeHoldPosition {
				t.Fatalf("useTrunk=%v after paired restore: state=%+v auth=%d mode=%d",
					useTrunk, vs.mission.missionCurrentMsg(), vs.authority, vs.mode)
			}
			_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
				SystemID: 255, ComponentID: 190,
				Message: mavcodec.CommandLong{TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1},
			}, *cur)
			_ = drainSent(t, sw, sink, prev)
			nedBeforeRepeat := vs.ned[0]

			prev = sw.Stats().SentDatagrams
			if useTrunk {
				_ = sw.RestoreTrunkHealth(2)
			} else {
				_ = sw.RestoreCompanionTeleop(2)
			}
			repMsgs := drainSent(t, sw, sink, prev)
			vh2, err := mavcodec.DecodeHeartbeat(repMsgs[len(repMsgs)-1].(mavcodec.Heartbeat))
			if err != nil || vh2.Custom.ControlAuthority != mavcodec.AuthorityCompanionAutonomous ||
				vh2.Custom.CompanionMode != mavcodec.ModeAutonomousVelocity {
				t.Fatalf("useTrunk=%v repeated restore post-resume heartbeat = %+v, want P3 Auto", useTrunk, vh2)
			}
			*cur = cur.Add(time.Second)
			advanceVehicleMotionLocked(vs, *cur)
			if math.Abs((vs.ned[0]-nedBeforeRepeat)-2.0) > 0.05 ||
				vs.mission.missionCurrentMsg().MissionState != mavcodec.MissionStateActive ||
				vs.authority != mavcodec.AuthorityCompanionAutonomous || vs.mode != mavcodec.ModeAutonomousVelocity {
				t.Fatalf("useTrunk=%v motion after repeated restore: dN=%.3f #42=%+v auth=%d mode=%d, want +2.0m ACTIVE P3 Auto",
					useTrunk, vs.ned[0]-nedBeforeRepeat, vs.mission.missionCurrentMsg(), vs.authority, vs.mode)
			}
		}
	})

	t.Run("Finding 4: Mission takeover keeps P2 through exact 300ms boundary, refreshes cleanly at equality, and expires strictly after 300ms", func(t *testing.T) {
		for _, useSetMode := range []bool{false, true} {
			sw, vs, sink, cur := newDispatchedRover(t)
			uploadAndStartN100(t, sw, vs, sink, cur)
			t0 := *cur

			prev := sw.Stats().SentDatagrams
			if useSetMode {
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: 255, ComponentID: 190,
					Message: mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
						Param1: 1, Param2: float32(uint32(0xB1001100)),
					},
				}, t0)
			} else {
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: 255, ComponentID: 190,
					Message: mavcodec.SetPositionTargetLocalNED{
						TargetSystem: 2, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
						TypeMask: PositionTargetVelocityYawRateMask, Vx: 1.0,
					},
				}, t0)
			}
			_ = drainSent(t, sw, sink, prev)

			// At exact 300 ms: still P2 ModeTeleopVelocity with zero expiry frames!
			*cur = t0.Add(300 * time.Millisecond)
			prev = sw.Stats().SentDatagrams
			sw.checkDeadlinesLocked(*cur)
			if got := drainSent(t, sw, sink, prev); len(got) != 0 {
				t.Fatalf("useSetMode=%v emitted premature frames at exact 300ms: %+v", useSetMode, got)
			}
			if vs.authority != mavcodec.AuthorityCompanionTeleop || vs.mode != mavcodec.ModeTeleopVelocity {
				t.Fatalf("useSetMode=%v expired early at exact 300ms: auth=%d mode=%d", useSetMode, vs.authority, vs.mode)
			}

			// Refresh at exact 300 ms equality -> extends P2 cleanly through 600 ms!
			prev = sw.Stats().SentDatagrams
			if useSetMode {
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: 255, ComponentID: 190,
					Message: mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
						Param1: 1, Param2: float32(uint32(0xB1001100)),
					},
				}, *cur)
			} else {
				_ = sw.handleInboundFrameLocked(vs, mavcodec.Frame{
					SystemID: 255, ComponentID: 190,
					Message: mavcodec.SetPositionTargetLocalNED{
						TargetSystem: 2, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
						TypeMask: PositionTargetVelocityYawRateMask, Vx: 1.0,
					},
				}, *cur)
			}
			_ = drainSent(t, sw, sink, prev)

			*cur = t0.Add(600 * time.Millisecond)
			sw.checkDeadlinesLocked(*cur)
			if vs.authority != mavcodec.AuthorityCompanionTeleop || vs.mode != mavcodec.ModeTeleopVelocity {
				t.Fatalf("useSetMode=%v expired early at refreshed 600ms: auth=%d mode=%d", useSetMode, vs.authority, vs.mode)
			}

			// Strictly after 600 ms (+1 ns): transitions to P3 ModeHoldPosition!
			*cur = t0.Add(600*time.Millisecond + time.Nanosecond)
			prev = sw.Stats().SentDatagrams
			sw.checkDeadlinesLocked(*cur)
			expMsgs := drainSent(t, sw, sink, prev)
			if vs.authority != mavcodec.AuthorityCompanionAutonomous || vs.mode != mavcodec.ModeHoldPosition ||
				vs.vel != ([3]float64{}) || vs.flags.TeleopDeadmanClamped || len(expMsgs) != 1 {
				t.Fatalf("useSetMode=%v at 600ms+1ns: auth=%d mode=%d vel=%v clamped=%v msgs=%+v",
					useSetMode, vs.authority, vs.mode, vs.vel, vs.flags.TeleopDeadmanClamped, expMsgs)
			}
		}
	})

	t.Run("Finding 5: Periodic 1Hz #42 schedules independently of 1.5Hz kinematics and 0.2Hz heartbeat for Start and AddPeer peers", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		sw, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 1.5, // 667 ms (non-aligned with 1.0 s)
			HeartbeatHz:  0.2, // 5.0 s
			Peers: []PeerSpec{
				{SysID: 1, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeHoldPosition},
				{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierMeshHighRate, Mode: mavcodec.ModeHoldPosition},
				{SysID: 3, Domain: mavcodec.DomainQuadcopter, LinkTier: mavcodec.LinkTierDirectBench, Mode: mavcodec.ModeDisarmed, PoseLess: true},
			},
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = sw.Stop(context.Background()) }()

		timesBySysID := make(map[uint8][]time.Time)
		doneAdd := false
		startWall := time.Now()
		buf := make([]byte, 512)
		for time.Since(startWall) < 3350*time.Millisecond {
			if !doneAdd && time.Since(startWall) >= 350*time.Millisecond {
				doneAdd = true
				if _, aErr := sw.AddPeer(PeerSpec{
					SysID: 4, Domain: mavcodec.DomainSurfaceBoat, LinkTier: mavcodec.LinkTierDirectBench, Mode: mavcodec.ModeHoldPosition,
				}); aErr != nil {
					t.Fatalf("AddPeer(4): %v", aErr)
				}
			}
			_ = sink.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
			n, _, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			rxAt := time.Now()
			fr, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			if _, ok := fr.Message.(mavcodec.MissionCurrent); ok {
				timesBySysID[fr.SystemID] = append(timesBySysID[fr.SystemID], rxAt)
			}
		}

		if len(timesBySysID[2]) != 0 || len(timesBySysID[3]) != 0 {
			t.Fatalf("excluded peers emitted #42: mesh=%d poseless=%d", len(timesBySysID[2]), len(timesBySysID[3]))
		}
		if len(timesBySysID[1]) < 4 {
			t.Fatalf("initial SitlLocal peer #1 emitted only %d #42 frames in 3.35s (want >= 4 at 1 Hz): %v", len(timesBySysID[1]), timesBySysID[1])
		}
		for i := 1; i < 4; i++ {
			gap := timesBySysID[1][i].Sub(timesBySysID[1][i-1])
			if gap < 850*time.Millisecond || gap > 1180*time.Millisecond {
				t.Fatalf("peer #1 #42 interval[%d] = %v, want ~1.0s (not 1.335s / 0.75 Hz)", i, gap)
			}
		}
		if len(timesBySysID[4]) < 3 {
			t.Fatalf("AddPeer DirectBench peer #4 emitted only %d #42 frames in 3.0s (want >= 3 at 1 Hz): %v", len(timesBySysID[4]), timesBySysID[4])
		}
		for i := 1; i < 3; i++ {
			gap := timesBySysID[4][i].Sub(timesBySysID[4][i-1])
			if gap < 850*time.Millisecond || gap > 1180*time.Millisecond {
				t.Fatalf("AddPeer #4 #42 interval[%d] = %v, want ~1.0s", i, gap)
			}
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestRound2ReviewFindingsSupervisoryTakeoverReleaseMaxDeadmanAndZeroClockCadence(t *testing.T) {
	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}

	sendWire := func(t *testing.T, conn *net.UDPConn, dst *net.UDPAddr, seq uint8, msg mavcodec.Message) {
		t.Helper()
		raw, err := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    seq,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message:     msg,
		})
		if err != nil {
			t.Fatalf("EncodeFrame(%T): %v", msg, err)
		}
		if _, err := conn.WriteToUDP(raw, dst); err != nil {
			t.Fatalf("WriteToUDP(%T): %v", msg, err)
		}
	}

	awaitWire := func(t *testing.T, conn *net.UDPConn, from *net.UDPAddr, match func(mavcodec.Message) bool) mavcodec.Message {
		t.Helper()
		buf := make([]byte, 512)
		deadline := time.Now().Add(900 * time.Millisecond)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
			n, sender, err := conn.ReadFromUDP(buf)
			if err != nil {
				continue
			}
			if from != nil && sender.Port != from.Port {
				continue
			}
			fr, err := mavcodec.DecodeFrame(buf[:n])
			if err == nil && match(fr.Message) {
				return fr.Message
			}
		}
		t.Fatal("timed out awaiting matching wire frame")
		return nil
	}

	t.Run("Finding 4a: MeshSupervisory tier change and stationary SetVehicleLocalKinematics finish mission takeover release to P3 Hold with zero SurfaceBoat drift", func(t *testing.T) {
		base := time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC)

		// Public Swarm UDP reproducer across Rover (#2) and default-current SurfaceBoat (#3, 0.5 m/s North),
		// both #84 and 176(Teleop) takeovers, and both with and without #45 Clear at +20 ms.
		for _, useSetMode := range []bool{false, true} {
			for _, clearAt20ms := range []bool{false, true} {
				sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
				if err != nil {
					t.Fatalf("ListenUDP: %v", err)
				}
				var clkMu sync.Mutex
				cur := base
				setClock := func(next time.Time) {
					clkMu.Lock()
					cur = next
					clkMu.Unlock()
				}
				// Default 3-vehicle swarm seeds Rover (#2) and crabbing SurfaceBoat (#3 with [0.5, 0.0] m/s North current).
				sw, err := Start(context.Background(), Config{
					TargetAddr:     sink.LocalAddr().String(),
					Vehicles:       3,
					KinematicsHz:   20.0,
					HeartbeatHz:    2.0,
					DeadmanTimeout: 300 * time.Millisecond,
					HasOriginLLA:   true,
					OriginLLA:      origin,
					Now:            func() time.Time { clkMu.Lock(); defer clkMu.Unlock(); return cur },
				})
				if err != nil {
					_ = sink.Close()
					t.Fatalf("Start: %v", err)
				}

				for _, sysid := range []uint8{2, 3} {
					ap, _ := sw.VehicleLocalAddr(sysid)
					udpPeer := net.UDPAddrFromAddrPort(ap)
					// Upload 2 waypoints so we also verify currentSeq/lastSeq preservation when !clearAt20ms.
					sendWire(t, sink, udpPeer, 1, mavcodec.MissionCount{TargetSystem: sysid, TargetComponent: 1, Count: 2})
					awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
						r, ok := m.(mavcodec.MissionRequestInt)
						return ok && r.Seq == 0
					})
					wp0 := makeWaypointItem(0, 80, 0, origin)
					wp0.TargetSystem = sysid
					sendWire(t, sink, udpPeer, 2, wp0)
					awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
						r, ok := m.(mavcodec.MissionRequestInt)
						return ok && r.Seq == 1
					})
					wp1 := makeWaypointItem(1, 120, 20, origin)
					wp1.TargetSystem = sysid
					sendWire(t, sink, udpPeer, 3, wp1)
					awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
						a, ok := m.(mavcodec.MissionAck)
						return ok && a.Type == mavcodec.MAVMissionAccepted
					})
					// Start subrange first=1, last=1 so currentSeq=1 is distinguishable from 0.
					sendWire(t, sink, udpPeer, 4, mavcodec.CommandLong{
						TargetSystem: sysid, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart, Param1: 1, Param2: 1,
					})
					awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
						c, ok := m.(mavcodec.MissionCurrent)
						return ok && c.MissionState == mavcodec.MissionStateActive && c.Seq == 1
					})

					// Take over via 176(Teleop) or #84 at t = base.
					if useSetMode {
						word := uint32(0xB1001100)
						if sysid == 3 {
							word = 0xB1002100
						}
						sendWire(t, sink, udpPeer, 5, mavcodec.CommandLong{
							TargetSystem: sysid, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
							Param1: 1, Param2: float32(word),
						})
					} else {
						sendWire(t, sink, udpPeer, 5, mavcodec.SetPositionTargetLocalNED{
							TargetSystem: sysid, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
							TypeMask: PositionTargetVelocityYawRateMask, Vx: 0.0, Vy: 1.0,
						})
					}
					awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
						c, ok := m.(mavcodec.MissionCurrent)
						return ok && c.MissionState == mavcodec.MissionStatePaused
					})

					if clearAt20ms {
						setClock(base.Add(20 * time.Millisecond))
						sendWire(t, sink, udpPeer, 6, mavcodec.MissionClearAll{TargetSystem: sysid, TargetComponent: 1})
						awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
							c, ok := m.(mavcodec.MissionCurrent)
							return ok && c.MissionState == mavcodec.MissionStateNoMission
						})
					}
				}

				// Switch both Rover (#2) and SurfaceBoat (#3) to MeshSupervisory at +50 ms, then back to SitlLocal at +100 ms.
				setClock(base.Add(50 * time.Millisecond))
				for _, sysid := range []uint8{2, 3} {
					if err := sw.SetVehicleLinkTier(sysid, mavcodec.LinkTierMeshSupervisory); err != nil {
						t.Fatalf("SetVehicleLinkTier(%d, MeshSupervisory): %v", sysid, err)
					}
				}
				setClock(base.Add(100 * time.Millisecond))
				for _, sysid := range []uint8{2, 3} {
					if err := sw.SetVehicleLinkTier(sysid, mavcodec.LinkTierSITLLocal); err != nil {
						t.Fatalf("SetVehicleLinkTier(%d, SitlLocal): %v", sysid, err)
					}
				}
				boatNEDAt100ms, _ := sw.VehicleState(3)

				// Advance to +1 s and let kinematics tick.
				setClock(base.Add(time.Second))
				time.Sleep(80 * time.Millisecond)

				stRover, _ := sw.VehicleState(2)
				stBoat, _ := sw.VehicleState(3)
				if stRover.Authority != mavcodec.AuthorityCompanionAutonomous || stRover.Mode != mavcodec.ModeHoldPosition || stRover.Vel != ([3]float64{}) {
					_ = sw.Stop(context.Background())
					_ = sink.Close()
					t.Fatalf("Rover (useSetMode=%v clear=%v) at +1s: got %+v, want P3 HoldPosition vel=0",
						useSetMode, clearAt20ms, stRover)
				}
				if stBoat.Authority != mavcodec.AuthorityCompanionAutonomous || stBoat.Mode != mavcodec.ModeHoldPosition ||
					stBoat.Vel != ([3]float64{}) || stBoat.CrossCurrentNED != ([2]float64{0.5, 0}) ||
					stBoat.NED != boatNEDAt100ms.NED {
					_ = sw.Stop(context.Background())
					_ = sink.Close()
					t.Fatalf("SurfaceBoat (useSetMode=%v clear=%v) at +1s: got %+v (100ms NED=%v), want P3 HoldPosition vel=0 zero drift displacement",
						useSetMode, clearAt20ms, stBoat, boatNEDAt100ms.NED)
				}

				// When not cleared, sequence (seq=1) is preserved and 193(1) resumes cleanly!
				if !clearAt20ms {
					apB, _ := sw.VehicleLocalAddr(3)
					udpB := net.UDPAddrFromAddrPort(apB)
					sendWire(t, sink, udpB, 7, mavcodec.CommandLong{
						TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1,
					})
					awaitWire(t, sink, udpB, func(m mavcodec.Message) bool {
						c, ok := m.(mavcodec.MissionCurrent)
						return ok && c.MissionState == mavcodec.MissionStateActive && c.Seq == 1
					})
				}

				// Sibling check on SurfaceBoat: stationary SetVehicleLocalKinematics(..., [0,0,0]) during active #84 takeover
				// also finishes release to P3 ModeHoldPosition with zero 0.5 m/s current drift!
				if !clearAt20ms && !useSetMode {
					apB, _ := sw.VehicleLocalAddr(3)
					udpB := net.UDPAddrFromAddrPort(apB)
					setClock(base.Add(1100 * time.Millisecond))
					sendWire(t, sink, udpB, 8, mavcodec.SetPositionTargetLocalNED{
						TargetSystem: 3, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
						TypeMask: PositionTargetVelocityYawRateMask, Vx: 0, Vy: 1.0,
					})
					awaitWire(t, sink, udpB, func(m mavcodec.Message) bool {
						c, ok := m.(mavcodec.MissionCurrent)
						return ok && c.MissionState == mavcodec.MissionStatePaused
					})
					setClock(base.Add(1150 * time.Millisecond))
					if err := sw.SetVehicleLocalKinematics(3, [3]float64{5, 5, 0}, [3]float64{}); err != nil {
						t.Fatalf("SetVehicleLocalKinematics: %v", err)
					}
					setClock(base.Add(2 * time.Second))
					time.Sleep(80 * time.Millisecond)
					stKin, _ := sw.VehicleState(3)
					if stKin.Authority != mavcodec.AuthorityCompanionAutonomous || stKin.Mode != mavcodec.ModeHoldPosition ||
						stKin.Vel != ([3]float64{}) || stKin.NED != ([3]float64{5, 5, 0}) {
						_ = sw.Stop(context.Background())
						_ = sink.Close()
						t.Fatalf("SurfaceBoat after SetVehicleLocalKinematics([0,0,0]) during takeover: %+v, want P3 Hold stationary at [5,5,0]", stKin)
					}
				}

				_ = sw.Stop(context.Background())
				_ = sink.Close()
			}
		}
	})

	t.Run("Finding 4b: DeadmanTimeout=MaxInt64 never overflows duration addition on #84 or 176(Teleop) mission takeover", func(t *testing.T) {
		for _, useFrozenClock := range []bool{true, false} {
			for _, useSetMode := range []bool{false, true} {
				sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
				if err != nil {
					t.Fatalf("ListenUDP: %v", err)
				}
				frozen := time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)
				cfg := Config{
					TargetAddr:     sink.LocalAddr().String(),
					KinematicsHz:   20.0,
					HeartbeatHz:    2.0,
					DeadmanTimeout: time.Duration(math.MaxInt64),
					HasOriginLLA:   true,
					OriginLLA:      origin,
					Peers: []PeerSpec{{
						SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal,
						Mode: mavcodec.ModeHoldPosition, NED: &[3]float64{0, 0, 0},
					}},
				}
				if useFrozenClock {
					cfg.Now = func() time.Time { return frozen }
				}
				sw, err := Start(context.Background(), cfg)
				if err != nil {
					_ = sink.Close()
					t.Fatalf("Start(MaxInt64): %v", err)
				}
				ap, _ := sw.VehicleLocalAddr(2)
				udpPeer := net.UDPAddrFromAddrPort(ap)

				sendWire(t, sink, udpPeer, 1, mavcodec.MissionCount{TargetSystem: 2, TargetComponent: 1, Count: 1})
				awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool { _, ok := m.(mavcodec.MissionRequestInt); return ok })
				wp := makeWaypointItem(0, 100, 0, origin)
				wp.TargetSystem = 2
				sendWire(t, sink, udpPeer, 2, wp)
				awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
					a, ok := m.(mavcodec.MissionAck)
					return ok && a.Type == mavcodec.MAVMissionAccepted
				})
				sendWire(t, sink, udpPeer, 3, mavcodec.CommandLong{
					TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart,
				})
				awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
					c, ok := m.(mavcodec.MissionCurrent)
					return ok && c.MissionState == mavcodec.MissionStateActive
				})

				if useSetMode {
					sendWire(t, sink, udpPeer, 4, mavcodec.CommandLong{
						TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode,
						Param1: 1, Param2: float32(uint32(0xB1001100)),
					})
				} else {
					sendWire(t, sink, udpPeer, 4, mavcodec.SetPositionTargetLocalNED{
						TargetSystem: 2, TargetComponent: 1, CoordinateFrame: mavcodec.MAVFrameLocalNED,
						TypeMask: PositionTargetVelocityYawRateMask, Vx: 1.5,
					})
				}
				awaitWire(t, sink, udpPeer, func(m mavcodec.Message) bool {
					c, ok := m.(mavcodec.MissionCurrent)
					return ok && c.MissionState == mavcodec.MissionStatePaused
				})

				time.Sleep(80 * time.Millisecond)
				st, _ := sw.VehicleState(2)
				if st.Authority != mavcodec.AuthorityCompanionTeleop || st.Mode != mavcodec.ModeTeleopVelocity {
					_ = sw.Stop(context.Background())
					_ = sink.Close()
					t.Fatalf("MaxInt64 takeover (frozen=%v setMode=%v) expired prematurely: %+v, want P2 ModeTeleopVelocity",
						useFrozenClock, useSetMode, st)
				}
				sw.mu.Lock()
				vs := sw.vehicles[2]
				dl, hasDL := sw.teleopDeadlineLocked(vs)
				rxAt := vs.lastTeleopAt
				sw.mu.Unlock()
				if !hasDL || !dl.After(rxAt) {
					_ = sw.Stop(context.Background())
					_ = sink.Close()
					t.Fatalf("MaxInt64 teleopDeadlineLocked = (%v, %v) vs rxAt=%v, want deadline strictly after receipt",
						dl, hasDL, rxAt)
				}

				_ = sw.Stop(context.Background())
				_ = sink.Close()
			}
		}
	})

	t.Run("Finding 5: Simulation clock starting at time.Time{} emits initial #42 without early duplicates and schedules +1s and +2s across Start, AddPeer, unpause, and mesh-to-direct entry", func(t *testing.T) {
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		defer func() { _ = sink.Close() }()

		var clkMu sync.Mutex
		cur := time.Time{} // Go's zero time: 0001-01-01 00:00:00 +0000 UTC
		setClock := func(next time.Time) {
			clkMu.Lock()
			cur = next
			clkMu.Unlock()
		}

		sw, err := Start(context.Background(), Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 20.0,
			HeartbeatHz:  0.2,
			Now:          func() time.Time { clkMu.Lock(); defer clkMu.Unlock(); return cur },
			Peers: []PeerSpec{
				{SysID: 1, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierSITLLocal, Mode: mavcodec.ModeAutonomousVelocity},
				{SysID: 2, Domain: mavcodec.DomainRover, LinkTier: mavcodec.LinkTierMeshHighRate, Mode: mavcodec.ModeHoldPosition},
			},
		})
		if err != nil {
			t.Fatalf("Start at time.Time{}: %v", err)
		}
		defer func() { _ = sw.Stop(context.Background()) }()

		// AddPeer DirectBench (#3) at time.Time{}, pause + unpause #1 at time.Time{}, and transition #2 MeshHighRate -> DirectBench at time.Time{}.
		if _, err := sw.AddPeer(PeerSpec{
			SysID: 3, Domain: mavcodec.DomainSurfaceBoat, LinkTier: mavcodec.LinkTierDirectBench, Mode: mavcodec.ModeHoldPosition,
		}); err != nil {
			t.Fatalf("AddPeer(3) at time.Time{}: %v", err)
		}
		if err := sw.SetPeriodicTelemetryPaused(1, true); err != nil {
			t.Fatalf("pause(1): %v", err)
		}
		if err := sw.SetPeriodicTelemetryPaused(1, false); err != nil {
			t.Fatalf("unpause(1): %v", err)
		}
		if err := sw.SetVehicleLinkTier(2, mavcodec.LinkTierDirectBench); err != nil {
			t.Fatalf("SetVehicleLinkTier(2, DirectBench): %v", err)
		}

		drainCurrentCounts := func(window time.Duration) map[uint8]int {
			counts := make(map[uint8]int)
			buf := make([]byte, 512)
			until := time.Now().Add(window)
			for time.Now().Before(until) {
				_ = sink.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
				n, _, rErr := sink.ReadFromUDP(buf)
				if rErr != nil {
					continue
				}
				fr, dErr := mavcodec.DecodeFrame(buf[:n])
				if dErr == nil {
					if _, ok := fr.Message.(mavcodec.MissionCurrent); ok {
						counts[fr.SystemID]++
					}
				}
			}
			return counts
		}

		// At t = time.Time{} (0s): exactly 1 initial #42 per peer (#1 from Start with 0 duplicate on unpause, #2 from mesh->direct entry, #3 from AddPeer).
		c0 := drainCurrentCounts(120 * time.Millisecond)
		for _, sysid := range []uint8{1, 2, 3} {
			if c0[sysid] != 1 {
				t.Fatalf("t=0s (time.Time{}) sysid=%d #42 count = %d, want 1 (all=%v)", sysid, c0[sysid], c0)
			}
		}

		// Advance to +500 ms: zero early duplicate #42 emissions, AND peer #1 integrates motion from time.Time{}!
		st1At0, _ := sw.VehicleState(1)
		setClock(time.Time{}.Add(500 * time.Millisecond))
		c500 := drainCurrentCounts(120 * time.Millisecond)
		for _, sysid := range []uint8{1, 2, 3} {
			if c500[sysid] != 0 {
				t.Fatalf("t=+500ms sysid=%d emitted early duplicate #42: %v", sysid, c500)
			}
		}
		st1At500, _ := sw.VehicleState(1)
		if st1At500.NED == st1At0.NED {
			t.Fatalf("peer #1 failed to integrate motion from time.Time{} to +500ms: %v", st1At500.NED)
		}

		// Advance to +1 s: each of #1, #2, #3 emits 1 periodic #42!
		setClock(time.Time{}.Add(time.Second))
		sw.signalDeadlineWake()
		c1s := drainCurrentCounts(150 * time.Millisecond)
		for _, sysid := range []uint8{1, 2, 3} {
			if c1s[sysid] != 1 {
				t.Fatalf("t=+1s sysid=%d #42 count = %d, want 1 (all=%v)", sysid, c1s[sysid], c1s)
			}
		}

		// Advance to +2 s: each of #1, #2, #3 emits 1 periodic #42!
		setClock(time.Time{}.Add(2 * time.Second))
		sw.signalDeadlineWake()
		c2s := drainCurrentCounts(150 * time.Millisecond)
		for _, sysid := range []uint8{1, 2, 3} {
			if c2s[sysid] != 1 {
				t.Fatalf("t=+2s sysid=%d #42 count = %d, want 1 (all=%v)", sysid, c2s[sysid], c2s)
			}
		}
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestDefaultCurrentSurfaceBoatCompletesMultiLegLawnmowerSurvey(t *testing.T) {
	// Independent analytical kinematics oracle:
	// - BoatDefaultCruiseSpeedMPS = 1.5 m/s, BoatDefaultAcceptRadiusM = 3.0 m.
	// - Default SurfaceBoat #3 seeds crossCurrentNED = [0.5, 0.0] m/s North (< 1.5 m/s cruise).
	// - On 24 m East/West cross-current legs, steady-state water-relative bow crabs South by
	//   arcsin(0.5 / 1.5) = 19.47 deg (|crab| > 10 deg) with along-track groundspeed sqrt(1.5^2 - 0.5^2) = 1.414 m/s
	//   and steady cross-track offset L_d * (0.5 / 1.5) = 3.0 * (1/3) = 1.0 m (< 3.0 m accept radius).
	// - On 8 m Southbound turnaround legs directly opposing the +0.5 m/s North current, net groundspeed is
	//   -1.5 + 0.5 = -1.0 m/s Southward (whereas the old [1.8, 0.0] m/s default yielded -1.5 + 1.8 = +0.3 m/s
	//   Northward drift away from the waypoint, stalling mission completion indefinitely).
	origin := [3]float64{37.7749, -122.4194, 10.0}
	base := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)

	sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sink.Close() }()

	var clkMu sync.Mutex
	cur := base
	nowFn := func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return cur
	}

	// Start the unmodified default 3-vehicle demo swarm (zero Peers override, zero MAV_CMD_USER_1 current command).
	sw, err := Start(context.Background(), Config{
		TargetAddr:   sink.LocalAddr().String(),
		Vehicles:     DefaultVehicles,
		KinematicsHz: 1.0,
		HeartbeatHz:  0.2,
		HasOriginLLA: true,
		OriginLLA:    origin,
		Now:          nowFn,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sw.Stop(context.Background()) }()

	bootState, ok := sw.VehicleState(3)
	if !ok {
		t.Fatal("missing SurfaceBoat #3 in default 3-vehicle swarm")
	}
	if bootState.Domain != mavcodec.DomainSurfaceBoat ||
		bootState.LinkTier != mavcodec.LinkTierSITLLocal ||
		bootState.CrossCurrentNED[0] <= 0 ||
		bootState.Vel[1] < 3.0 {
		t.Fatalf("SurfaceBoat #3 default startup state = %+v, want sitl-local with positive North current and Eastward surge", bootState)
	}

	apBoat, _ := sw.VehicleLocalAddr(3)
	udpBoat := net.UDPAddrFromAddrPort(apBoat)

	sendBoatWire := func(seq uint8, msg mavcodec.Message) {
		t.Helper()
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence: seq, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner, Message: msg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		if _, wErr := sink.WriteToUDP(raw, udpBoat); wErr != nil {
			t.Fatalf("WriteToUDP: %v", wErr)
		}
	}
	awaitBoatWire := func(pred func(mavcodec.Message) bool) mavcodec.Message {
		t.Helper()
		buf := make([]byte, 512)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			_ = sink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
			n, from, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				continue
			}
			if from.Port != udpBoat.Port {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr == nil && pred(f.Message) {
				return f.Message
			}
		}
		t.Fatal("timed out awaiting matching SurfaceBoat #3 wire frame")
		return nil
	}

	// Build a 4-waypoint 24 m x 16 m boustrophedon lawnmower survey anchored at bootState.NED:
	// East (+24 m cross-current) -> South (-8 m head-current) -> West (-24 m cross-current) -> South (-8 m head-current).
	startN, startE := bootState.NED[0], bootState.NED[1]
	coords := [][2]float64{
		{startN, startE + 24.0},
		{startN - 8.0, startE + 24.0},
		{startN - 8.0, startE},
		{startN - 16.0, startE},
	}
	sendBoatWire(1, mavcodec.MissionCount{TargetSystem: 3, TargetComponent: 1, Count: uint16(len(coords))})
	for i, ne := range coords {
		awaitBoatWire(func(m mavcodec.Message) bool {
			req, isReq := m.(mavcodec.MissionRequestInt)
			return isReq && int(req.Seq) == i
		})
		wp := makeWaypointItem(uint16(i), ne[0], ne[1], origin)
		wp.TargetSystem = 3
		sendBoatWire(uint8(2+i), wp)
	}
	awaitBoatWire(func(m mavcodec.Message) bool {
		ack, isAck := m.(mavcodec.MissionAck)
		return isAck && ack.Type == mavcodec.MAVMissionAccepted
	})

	// Start survey with zero GCS HEARTBEATs and zero current overrides.
	sendBoatWire(10, mavcodec.CommandLong{
		TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart,
	})
	awaitBoatWire(func(m mavcodec.Message) bool {
		curr, isCurr := m.(mavcodec.MissionCurrent)
		return isCurr && curr.MissionState == mavcodec.MissionStateActive && curr.Seq == 0 && curr.Total == 4
	})

	var (
		reached        []uint16
		sawEastCrab    bool
		sawSouthbound  bool
		completed      bool
		completedAfter time.Duration
	)
	drainBoatMissionFrames := func() {
		buf := make([]byte, 512)
		for {
			_ = sink.SetReadDeadline(time.Now().Add(2 * time.Millisecond))
			n, from, rErr := sink.ReadFromUDP(buf)
			if rErr != nil {
				return
			}
			if from.Port != udpBoat.Port {
				continue
			}
			f, dErr := mavcodec.DecodeFrame(buf[:n])
			if dErr != nil {
				continue
			}
			switch m := f.Message.(type) {
			case mavcodec.MissionItemReached:
				reached = append(reached, m.Seq)
			case mavcodec.MissionCurrent:
				if m.MissionState == mavcodec.MissionStateComplete && m.Seq == 3 && m.Total == 4 {
					completed = true
				}
			}
		}
	}

	// Step virtual clock deterministically at 200 ms increments (internally subdivided at purePursuitMaxStepSec = 50 ms)
	// up to 90 simulated seconds. Analytical completion time is ~45-54 s.
	for step := 1; step <= 450 && !completed; step++ {
		next := base.Add(time.Duration(step) * 200 * time.Millisecond)
		clkMu.Lock()
		cur = next
		clkMu.Unlock()

		sw.mu.Lock()
		vs := sw.vehicles[3]
		advanceVehicleMotionLocked(vs, next)
		sw.flushPendingMissionLocked(vs, next)
		stVel := vs.vel
		stYaw := vs.yawDeg
		stMode := vs.mode
		if vs.mission.runnerState == missionRunnerCompleted {
			completed = true
			completedAfter = next.Sub(base)
		}
		sw.mu.Unlock()

		if stMode == mavcodec.ModeAutonomousVelocity {
			if stVel[1] > 1.2 && stYaw > 98.0 && stYaw < 130.0 {
				sawEastCrab = true
			}
			if stVel[0] <= -0.95 {
				sawSouthbound = true
			}
		}
	}
	drainBoatMissionFrames()

	if !completed {
		finalSt, _ := sw.VehicleState(3)
		t.Fatalf("default-current SurfaceBoat failed to complete 4-waypoint survey within 90s: reached=%v finalNED=%v (start=[%.1f %.1f]) current=%v",
			reached, finalSt.NED, startN, startE, finalSt.CrossCurrentNED)
	}
	if completedAfter < 32*time.Second || completedAfter > 65*time.Second {
		t.Fatalf("completedAfter = %v, want within analytical [32s, 65s] bound", completedAfter)
	}
	if len(reached) != 4 || reached[0] != 0 || reached[1] != 1 || reached[2] != 2 || reached[3] != 3 {
		t.Fatalf("reached sequence = %v, want [0 1 2 3]", reached)
	}
	if !sawEastCrab || !sawSouthbound {
		t.Fatalf("kinematic crab/southbound checks: sawEastCrab=%v sawSouthbound=%v", sawEastCrab, sawSouthbound)
	}
	postSt, _ := sw.VehicleState(3)
	if postSt.Mode != mavcodec.ModeHoldPosition ||
		postSt.Authority != mavcodec.AuthorityCompanionAutonomous ||
		postSt.Vel != ([3]float64{}) ||
		postSt.CrossCurrentNED != ([2]float64{0.5, 0.0}) {
		t.Fatalf("post-survey SurfaceBoat state = %+v, want P3 ModeHoldPosition vel=[0 0 0] current=[0.5 0]", postSt)
	}
}
