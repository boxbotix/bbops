package e2eharness

import (
	"math"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/uxsvocab"
)

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestHarnessDoSetModeRequiresOwnDomain0xB1WordAndPreservesAuthorityGate(t *testing.T) {
	now := time.Date(2026, 12, 5, 13, 45, 0, 0, time.UTC)
	stack := &Stack{}

	t.Run("accepts_own_domain_non_disarmed_words", func(t *testing.T) {
		cases := []struct {
			name          string
			domain        mavcodec.VehicleDomain
			word          uint32
			wantMode      mavcodec.CompanionMode
			wantAuthority mavcodec.ControlAuthority
		}{
			{name: "quadcopter_teleop", domain: mavcodec.DomainQuadcopter, word: 0xB1000100, wantMode: mavcodec.ModeTeleopVelocity, wantAuthority: mavcodec.AuthorityCompanionTeleop},
			{name: "quadcopter_autonomous", domain: mavcodec.DomainQuadcopter, word: 0xB1000200, wantMode: mavcodec.ModeAutonomousVelocity, wantAuthority: mavcodec.AuthorityCompanionAutonomous},
			{name: "quadcopter_hold", domain: mavcodec.DomainQuadcopter, word: 0xB1000300, wantMode: mavcodec.ModeHoldPosition, wantAuthority: mavcodec.AuthorityCompanionTeleop},
			{name: "rover_teleop", domain: mavcodec.DomainRover, word: 0xB1001100, wantMode: mavcodec.ModeTeleopVelocity, wantAuthority: mavcodec.AuthorityCompanionTeleop},
			{name: "rover_autonomous", domain: mavcodec.DomainRover, word: 0xB1001200, wantMode: mavcodec.ModeAutonomousVelocity, wantAuthority: mavcodec.AuthorityCompanionAutonomous},
			{name: "rover_hold", domain: mavcodec.DomainRover, word: 0xB1001300, wantMode: mavcodec.ModeHoldPosition, wantAuthority: mavcodec.AuthorityCompanionTeleop},
			{name: "surface_boat_teleop", domain: mavcodec.DomainSurfaceBoat, word: 0xB1002100, wantMode: mavcodec.ModeTeleopVelocity, wantAuthority: mavcodec.AuthorityCompanionTeleop},
			{name: "surface_boat_autonomous", domain: mavcodec.DomainSurfaceBoat, word: 0xB1002200, wantMode: mavcodec.ModeAutonomousVelocity, wantAuthority: mavcodec.AuthorityCompanionAutonomous},
			{name: "surface_boat_hold", domain: mavcodec.DomainSurfaceBoat, word: 0xB1002300, wantMode: mavcodec.ModeHoldPosition, wantAuthority: mavcodec.AuthorityCompanionTeleop},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				vs := &vehicleSimState{
					sysid:     1,
					domain:    tc.domain,
					armed:     true,
					authority: mavcodec.AuthorityCompanionTeleop,
					mode:      mavcodec.ModeHoldPosition,
					linkTier:  mavcodec.LinkTierSITLLocal,
					flags:     uxsvocab.HealthFlags{TeleopDeadmanClamped: true},
					cmdVel:    [3]float64{1.2, 0.4, 0},
				}
				if tc.wantMode == mavcodec.ModeHoldPosition {
					vs.mode = mavcodec.ModeTeleopVelocity
				}

				got := stack.applyVehicleCommandLocked(vs, mavcodec.CommandLong{
					Command: mavcodec.MAVCmdDoSetMode,
					Param1:  float32(mavcodec.ModeFlagCustomModeEnabled),
					Param2:  float32(tc.word),
				}, now)
				if got != mavcodec.MAVResultAccepted {
					t.Fatalf("applyVehicleCommandLocked(0x%08X) = %d, want MAVResultAccepted (%d)", tc.word, got, mavcodec.MAVResultAccepted)
				}
				if vs.mode != tc.wantMode || vs.authority != tc.wantAuthority {
					t.Fatalf("after 0x%08X: mode=%d authority=%d, want mode=%d authority=%d", tc.word, vs.mode, vs.authority, tc.wantMode, tc.wantAuthority)
				}
			})
		}
	})

	t.Run("denies_bare_indices_wrong_domain_disarmed_and_invalid_param2", func(t *testing.T) {
		denied := []struct {
			name   string
			domain mavcodec.VehicleDomain
			param2 float32
		}{
			{name: "bare_zero", domain: mavcodec.DomainSurfaceBoat, param2: 0.0},
			{name: "bare_teleop_1", domain: mavcodec.DomainSurfaceBoat, param2: 1.0},
			{name: "bare_autonomous_2", domain: mavcodec.DomainSurfaceBoat, param2: 2.0},
			{name: "bare_hold_3", domain: mavcodec.DomainSurfaceBoat, param2: 3.0},
			{name: "wrong_domain_quadcopter_to_boat", domain: mavcodec.DomainSurfaceBoat, param2: float32(uint32(0xB1000100))},
			{name: "wrong_domain_rover_to_boat", domain: mavcodec.DomainSurfaceBoat, param2: float32(uint32(0xB1001200))},
			{name: "wrong_domain_boat_to_quadcopter", domain: mavcodec.DomainQuadcopter, param2: float32(uint32(0xB1002100))},
			{name: "disarmed_own_domain_quadcopter", domain: mavcodec.DomainQuadcopter, param2: float32(uint32(0xB1000000))},
			{name: "disarmed_own_domain_rover", domain: mavcodec.DomainRover, param2: float32(uint32(0xB1001000))},
			{name: "disarmed_own_domain_boat", domain: mavcodec.DomainSurfaceBoat, param2: float32(uint32(0xB1002000))},
			{name: "bad_magic_byte", domain: mavcodec.DomainSurfaceBoat, param2: float32(uint32(0xB2002100))},
			{name: "invalid_mode_nibble", domain: mavcodec.DomainSurfaceBoat, param2: float32(uint32(0xB1002400))},
			{name: "invalid_link_tier_nibble", domain: mavcodec.DomainSurfaceBoat, param2: float32(uint32(0xB1F02100))},
			{name: "negative_param2", domain: mavcodec.DomainSurfaceBoat, param2: -1.0},
			{name: "fractional_param2", domain: mavcodec.DomainSurfaceBoat, param2: 1.5},
			{name: "nan_param2", domain: mavcodec.DomainSurfaceBoat, param2: float32(math.NaN())},
			{name: "pos_inf_param2", domain: mavcodec.DomainSurfaceBoat, param2: float32(math.Inf(1))},
			{name: "neg_inf_param2", domain: mavcodec.DomainSurfaceBoat, param2: float32(math.Inf(-1))},
			{name: "overflow_uint32_param2", domain: mavcodec.DomainSurfaceBoat, param2: float32(math.MaxUint32)},
		}

		for _, tc := range denied {
			t.Run(tc.name, func(t *testing.T) {
				vs := &vehicleSimState{
					sysid:     3,
					domain:    tc.domain,
					armed:     true,
					authority: mavcodec.AuthorityCompanionTeleop,
					mode:      mavcodec.ModeTeleopVelocity,
					linkTier:  mavcodec.LinkTierSITLLocal,
				}
				got := stack.applyVehicleCommandLocked(vs, mavcodec.CommandLong{
					Command: mavcodec.MAVCmdDoSetMode,
					Param1:  float32(mavcodec.ModeFlagCustomModeEnabled),
					Param2:  tc.param2,
				}, now)
				if got != mavcodec.MAVResultDenied {
					t.Fatalf("%s: result = %d, want MAVResultDenied (%d)", tc.name, got, mavcodec.MAVResultDenied)
				}
				if vs.mode != mavcodec.ModeTeleopVelocity || vs.authority != mavcodec.AuthorityCompanionTeleop {
					t.Fatalf("%s: mutated vehicle state to mode=%d authority=%d, want preserved", tc.name, vs.mode, vs.authority)
				}
			})
		}
	})

	t.Run("preserves_authority_gate_under_override_and_failsafe", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			authority mavcodec.ControlAuthority
			word      uint32
		}{
			{name: "crsf_override_teleop_word", authority: mavcodec.AuthorityDirectCRSFOverride, word: 0xB1002100},
			{name: "crsf_override_autonomous_word", authority: mavcodec.AuthorityDirectCRSFOverride, word: 0xB1002200},
			{name: "mcu_failsafe_teleop_word", authority: mavcodec.AuthorityMCUFailsafe, word: 0xB1002100},
			{name: "mcu_failsafe_autonomous_word", authority: mavcodec.AuthorityMCUFailsafe, word: 0xB1002200},
		} {
			t.Run(tc.name, func(t *testing.T) {
				vs := &vehicleSimState{
					sysid:     3,
					domain:    mavcodec.DomainSurfaceBoat,
					armed:     true,
					authority: tc.authority,
					mode:      mavcodec.ModeHoldPosition,
					linkTier:  mavcodec.LinkTierSITLLocal,
				}
				got := stack.applyVehicleCommandLocked(vs, mavcodec.CommandLong{
					Command: mavcodec.MAVCmdDoSetMode,
					Param1:  float32(mavcodec.ModeFlagCustomModeEnabled),
					Param2:  float32(tc.word),
				}, now)
				if got != mavcodec.MAVResultTemporarilyRejected {
					t.Fatalf("%s: result = %d, want MAVResultTemporarilyRejected (%d)", tc.name, got, mavcodec.MAVResultTemporarilyRejected)
				}
				if vs.mode != mavcodec.ModeHoldPosition || vs.authority != tc.authority {
					t.Fatalf("%s: mutated vehicle state to mode=%d authority=%d, want preserved", tc.name, vs.mode, vs.authority)
				}
			})
		}
	})
}

// spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
func TestPeerStatsCountsOnlySignedAcceptedDisarmAndRejectsUnsigned(t *testing.T) {
	rawKey := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(i + 7)
	}
	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}

	vs := &vehicleSimState{
		sysid:     1,
		domain:    mavcodec.DomainRover,
		armed:     true,
		authority: mavcodec.AuthorityCompanionTeleop,
		mode:      mavcodec.ModeTeleopVelocity,
		linkTier:  mavcodec.LinkTierSITLLocal,
	}

	// Unsigned stack: PeerStats MUST fail closed and unsigned Disarm MUST NOT increment verified counters.
	unsignedStack := &Stack{vehicles: map[uint8]*vehicleSimState{1: vs}}
	unsignedStack.applyVehicleCommandLocked(vs, mavcodec.CommandLong{
		TargetSystem:    1,
		TargetComponent: 1,
		Command:         mavcodec.MAVCmdUser1,
		Param1:          0,
		Param2:          -1,
		Param5:          0,
	}, time.Now())
	if vs.verifiedDisarmCount != 0 {
		t.Fatalf("unsigned Disarm incremented verifiedDisarmCount to %d, want 0", vs.verifiedDisarmCount)
	}
	if _, err := unsignedStack.PeerStats(1); err == nil {
		t.Fatal("PeerStats on unsigned stack unexpectedly succeeded")
	}

	// Signed stack: Hold Position and denied MAV_CMD_COMPONENT_ARM_DISARM (400) MUST NOT increment verifiedDisarmCount;
	// sitl-local positional MAV_CMD_USER_1 (31010) Param5=0 Disarm MUST increment by +1.
	vs.armed = true
	vs.mode = mavcodec.ModeTeleopVelocity
	signedStack := &Stack{
		signingKey: key,
		vehicles:   map[uint8]*vehicleSimState{1: vs},
	}
	resDenied400 := signedStack.applyVehicleCommandLocked(vs, mavcodec.CommandLong{
		TargetSystem:    1,
		TargetComponent: 1,
		Command:         mavcodec.MAVCmdComponentArmDisarm,
		Param1:          0,
	}, time.Now())
	if resDenied400 != mavcodec.MAVResultDenied || !vs.armed {
		t.Fatalf("MAVCmdComponentArmDisarm(400) result=%d armed=%v, want MAVResultDenied and armed=true", resDenied400, vs.armed)
	}
	resHold := signedStack.applyVehicleCommandLocked(vs, mavcodec.CommandLong{
		TargetSystem:    1,
		TargetComponent: 1,
		Command:         mavcodec.MAVCmdNavLoiterUnlim,
	}, time.Now())
	if resHold != mavcodec.MAVResultAccepted {
		t.Fatalf("Hold Position result = %d, want MAVResultAccepted", resHold)
	}
	statsAfterHold, err := signedStack.PeerStats(1)
	if err != nil {
		t.Fatalf("PeerStats(after Hold): %v", err)
	}
	if statsAfterHold.VerifiedDisarmCount != 0 {
		t.Fatalf("Hold/400 counted %d Disarms, want 0", statsAfterHold.VerifiedDisarmCount)
	}

	resDisarm := signedStack.applyVehicleCommandLocked(vs, mavcodec.CommandLong{
		TargetSystem:    1,
		TargetComponent: 1,
		Command:         mavcodec.MAVCmdUser1,
		Param1:          0,
		Param2:          -1,
		Param5:          0,
	}, time.Now())
	if resDisarm != mavcodec.MAVResultAccepted {
		t.Fatalf("Disarm result = %d, want MAVResultAccepted", resDisarm)
	}
	statsAfterDisarm, err := signedStack.PeerStats(1)
	if err != nil {
		t.Fatalf("PeerStats(after Disarm): %v", err)
	}
	if statsAfterDisarm.VerifiedDisarmCount != statsAfterHold.VerifiedDisarmCount+1 {
		t.Fatalf("post-Disarm VerifiedDisarmCount = %d, want %d", statsAfterDisarm.VerifiedDisarmCount, statsAfterHold.VerifiedDisarmCount+1)
	}
}
