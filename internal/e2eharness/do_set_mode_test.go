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

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
func TestHarnessPositionalMAVCmdUser1ValidationAndZeroPartialEffects(t *testing.T) {
	now := time.Date(2026, 12, 28, 16, 40, 0, 0, time.UTC)
	rawKey := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(i + 19)
	}
	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	stack := &Stack{signingKey: key}

	newBaselineBoat := func(tier mavcodec.LinkTier) *vehicleSimState {
		return &vehicleSimState{
			sysid:            3,
			domain:           mavcodec.DomainSurfaceBoat,
			armed:            true,
			authority:        mavcodec.AuthorityCompanionTeleop,
			mode:             mavcodec.ModeTeleopVelocity,
			linkTier:         tier,
			flags:            uxsvocab.HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			teleopControlled: true,
			teleopActive:     true,
			cmdVel:           [3]float64{1.4, -0.6, 0},
			vel:              [3]float64{1.4, -0.6, 0},
			yawRateDegS:      12.0,
		}
	}

	assertUnchanged := func(t *testing.T, label string, vs *vehicleSimState, wantTier mavcodec.LinkTier) {
		t.Helper()
		if !vs.armed ||
			vs.authority != mavcodec.AuthorityCompanionTeleop ||
			vs.mode != mavcodec.ModeTeleopVelocity ||
			vs.linkTier != wantTier ||
			!vs.flags.CompanionTrunkHealthy ||
			vs.flags.TeleopDeadmanClamped ||
			vs.failsafeCount != 0 ||
			!vs.blackoutUntil.IsZero() ||
			vs.crossCurrentNED != ([2]float64{}) ||
			vs.hasInjectedCurrent ||
			!vs.teleopActive ||
			vs.cmdVel != ([3]float64{1.4, -0.6, 0}) ||
			vs.yawRateDegS != 12.0 ||
			vs.verifiedDisarmCount != 0 {
			t.Fatalf("%s: partial state mutation on DENIED command: %+v", label, vs)
		}
	}

	t.Run("rejects_non_sitl_tiers_non_finite_params_invalid_durations_and_each_invalid_switch_with_zero_partial_effects", func(t *testing.T) {
		nan32 := float32(math.NaN())
		posInf32 := float32(math.Inf(1))
		negInf32 := float32(math.Inf(-1))

		denied := []struct {
			name string
			tier mavcodec.LinkTier
			msg  mavcodec.CommandLong
		}{
			// Non-sitl-local LinkTier refusal across all 3 physical tiers with otherwise-valid params.
			{
				name: "direct_bench_tier",
				tier: mavcodec.LinkTierDirectBench,
				msg:  mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 1.8, Param4: -0.9, Param5: 0},
			},
			{
				name: "mesh_high_rate_tier",
				tier: mavcodec.LinkTierMeshHighRate,
				msg:  mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 1.8, Param4: -0.9, Param5: 0},
			},
			{
				name: "mesh_supervisory_tier",
				tier: mavcodec.LinkTierMeshSupervisory,
				msg:  mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 1.8, Param4: -0.9, Param5: 0},
			},
			// Non-finite parameters across Param1..Param7 paired with valid blackout/switches.
			{name: "nan_param1", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: nan32, Param2: 1, Param5: 0}},
			{name: "pos_inf_param2", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: posInf32, Param5: 0}},
			{name: "nan_param3_drift_north", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: nan32, Param5: 0}},
			{name: "neg_inf_param4_drift_east", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param4: negInf32, Param5: 0}},
			{name: "pos_inf_param5", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param5: posInf32}},
			{name: "nan_param6_unused_slot", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param5: 0, Param6: nan32}},
			{name: "neg_inf_param7_unused_slot", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param5: 0, Param7: negInf32}},
			// Invalid Param1 blackout durations paired with valid CRSF/drift/disarm switches.
			{name: "negative_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: -1, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "negative_fractional_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: -0.5, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "sub_millisecond_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 0.5, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "fractional_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 350.25, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "above_max_exact_u32_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 16_777_218, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "overflow_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 1e9, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0}},
			// Invalid Param2 CRSF switch paired with valid blackout (250ms), drift, and disarm (Param5=0).
			{name: "param2_between_0_and_1_quarter", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 0.25, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "param2_between_0_and_1_half", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 0.5, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "param2_above_1_fractional", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1.5, Param3: 2.0, Param4: -1.0, Param5: 0}},
			{name: "param2_two", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 2.0, Param3: 2.0, Param4: -1.0, Param5: 0}},
			// Invalid Param5 arm switch paired with valid blackout (250ms), CRSF override (Param2=1), and drift.
			{name: "param5_between_0_and_1_quarter", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0.25}},
			{name: "param5_between_0_and_1_half", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 0.5}},
			{name: "param5_above_1_fractional", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 1.5}},
			{name: "param5_two", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 2.0, Param4: -1.0, Param5: 2.0}},
		}

		for _, tc := range denied {
			t.Run(tc.name, func(t *testing.T) {
				vs := newBaselineBoat(tc.tier)
				got := stack.applyVehicleCommandLocked(vs, tc.msg, now)
				if got != mavcodec.MAVResultDenied {
					t.Fatalf("%s: result = %d, want MAVResultDenied (%d)", tc.name, got, mavcodec.MAVResultDenied)
				}
				assertUnchanged(t, tc.name, vs, tc.tier)
			})
		}
	})

	t.Run("accepts_negative_sentinels_boundary_durations_0_1_switches_and_domain_drift_controls", func(t *testing.T) {
		boat := newBaselineBoat(mavcodec.LinkTierSITLLocal)

		// 1. Negative sentinels (-1, -0.25) leave authority and armed unchanged while applying non-Rover drift.
		res := stack.applyVehicleCommandLocked(boat, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -0.25, Param3: 2.25, Param4: -1.5, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted ||
			!boat.armed ||
			boat.authority != mavcodec.AuthorityCompanionTeleop ||
			boat.failsafeCount != 0 ||
			boat.crossCurrentNED != ([2]float64{2.25, -1.5}) ||
			!boat.hasInjectedCurrent ||
			boat.verifiedDisarmCount != 0 {
			t.Fatalf("negative sentinels + drift failed: res=%d boat=%+v", res, boat)
		}

		// 2. Boundary durations 1 ms and 16_777_216 ms trigger MCUFailsafe + CompanionTrunkHealthy=false.
		for idx, durMs := range []uint32{1, 16_777_216} {
			boat.authority = mavcodec.AuthorityCompanionTeleop
			boat.flags.CompanionTrunkHealthy = true
			res = stack.applyVehicleCommandLocked(boat, mavcodec.CommandLong{
				Command: mavcodec.MAVCmdUser1, Param1: float32(durMs), Param2: -1, Param3: 2.25, Param4: -1.5, Param5: -1,
			}, now)
			wantUntil := now.Add(time.Duration(durMs) * time.Millisecond)
			if res != mavcodec.MAVResultAccepted ||
				boat.authority != mavcodec.AuthorityMCUFailsafe ||
				boat.mode != mavcodec.ModeHoldPosition ||
				boat.flags.CompanionTrunkHealthy ||
				!boat.flags.TeleopDeadmanClamped ||
				boat.failsafeCount != uint16(idx+1) ||
				!boat.blackoutUntil.Equal(wantUntil) {
				t.Fatalf("boundary blackout %d ms failed: res=%d boat=%+v", durMs, res, boat)
			}
		}

		// 3. Explicit CRSF 1 -> DirectCRSFOverride, 0 -> CompanionTeleop; explicit Arm 0 -> Disarmed (+1 signed count), 1 -> Armed; [-0.0, -0.0] clears drift.
		negZero := float32(math.Copysign(0, -1))
		res = stack.applyVehicleCommandLocked(boat, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: 1, Param3: negZero, Param4: negZero, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted ||
			boat.authority != mavcodec.AuthorityDirectCRSFOverride ||
			boat.crossCurrentNED != ([2]float64{0, 0}) ||
			boat.hasInjectedCurrent {
			t.Fatalf("CRSF=1 + zero drift clear failed: res=%d boat=%+v", res, boat)
		}
		res = stack.applyVehicleCommandLocked(boat, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0,
		}, now)
		if res != mavcodec.MAVResultAccepted ||
			boat.armed ||
			boat.mode != mavcodec.ModeDisarmed ||
			boat.authority != mavcodec.AuthorityDirectCRSFOverride ||
			boat.verifiedDisarmCount != 1 {
			t.Fatalf("Param5=0 disarm under P1 failed: res=%d boat=%+v", res, boat)
		}
		res = stack.applyVehicleCommandLocked(boat, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: 0, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted ||
			boat.authority != mavcodec.AuthorityCompanionTeleop ||
			boat.mode != mavcodec.ModeDisarmed ||
			boat.armed {
			t.Fatalf("CRSF=0 while disarmed failed: res=%d boat=%+v", res, boat)
		}
		res = stack.applyVehicleCommandLocked(boat, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 1,
		}, now)
		if res != mavcodec.MAVResultAccepted || !boat.armed || boat.mode != mavcodec.ModeTeleopVelocity {
			t.Fatalf("Param5=1 re-arm failed: res=%d boat=%+v", res, boat)
		}

		// 4. Rover ignores [Param3, Param4] drift while Quadcopter applies wind drift.
		rover := newBaselineBoat(mavcodec.LinkTierSITLLocal)
		rover.domain = mavcodec.DomainRover
		res = stack.applyVehicleCommandLocked(rover, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param3: 3.5, Param4: -2.0, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted || rover.crossCurrentNED != ([2]float64{0, 0}) || rover.hasInjectedCurrent {
			t.Fatalf("Rover unexpectedly applied drift: res=%d rover=%+v", res, rover)
		}
		quad := newBaselineBoat(mavcodec.LinkTierSITLLocal)
		quad.domain = mavcodec.DomainQuadcopter
		res = stack.applyVehicleCommandLocked(quad, mavcodec.CommandLong{
			Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param3: 3.5, Param4: -2.0, Param5: -1,
		}, now)
		if res != mavcodec.MAVResultAccepted || quad.crossCurrentNED != ([2]float64{3.5, -2.0}) || !quad.hasInjectedCurrent {
			t.Fatalf("Quadcopter failed to apply wind drift: res=%d quad=%+v", res, quad)
		}
	})
}
