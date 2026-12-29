package e2eharness

import (
	"context"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
)

func sendWireCommandAndAwaitAck(
	t *testing.T,
	sink *net.UDPConn,
	peerAP netip.AddrPort,
	seq uint8,
	cmd mavcodec.CommandLong,
	key mavcodec.SigningKey,
	signingTs uint64,
) uint8 {
	t.Helper()
	peerUDP := net.UDPAddrFromAddrPort(peerAP)
	frame := mavcodec.Frame{
		Sequence:    seq,
		SystemID:    mavcodec.GCSSystemID,
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message:     cmd,
	}
	var (
		raw []byte
		err error
	)
	if !key.IsZero() {
		raw, err = mavcodec.EncodeSignedFrame(frame, key, 1, signingTs)
	} else {
		raw, err = mavcodec.EncodeFrame(frame)
	}
	if err != nil {
		t.Fatalf("encode wire command %d: %v", cmd.Command, err)
	}
	if _, err := sink.WriteToUDP(raw, peerUDP); err != nil {
		t.Fatalf("WriteToUDP command %d: %v", cmd.Command, err)
	}

	buf := make([]byte, 512)
	deadline := time.Now().Add(900 * time.Millisecond)
	for time.Now().Before(deadline) {
		_ = sink.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
		n, from, rErr := sink.ReadFromUDP(buf)
		if rErr != nil {
			continue
		}
		if from.AddrPort() != peerAP {
			continue
		}
		var decoded mavcodec.Frame
		if !key.IsZero() {
			decoded, _, err = mavcodec.DecodeVerifiedFrame(buf[:n], key)
		} else {
			decoded, err = mavcodec.DecodeFrame(buf[:n])
		}
		if err != nil {
			continue
		}
		if ack, ok := decoded.Message.(mavcodec.CommandAck); ok && ack.Command == cmd.Command {
			return ack.Result
		}
	}
	t.Fatalf("timed out waiting for #77 COMMAND_ACK for command %d from %v", cmd.Command, peerAP)
	return 0
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestHarnessDoSetModeRequiresOwnDomain0xB1WordAndPreservesAuthorityGate(t *testing.T) {
	startSinglePeerSwarm := func(t *testing.T, spec mocksitl.PeerSpec) (*net.UDPConn, *mocksitl.Swarm, netip.AddrPort) {
		t.Helper()
		sink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		t.Cleanup(func() { _ = sink.Close() })

		sw, err := mocksitl.Start(context.Background(), mocksitl.Config{
			TargetAddr:   sink.LocalAddr().String(),
			KinematicsHz: 5.0,
			HeartbeatHz:  1.0,
			Peers:        []mocksitl.PeerSpec{spec},
		})
		if err != nil {
			t.Fatalf("mocksitl.Start: %v", err)
		}
		t.Cleanup(func() { _ = sw.Stop(context.Background()) })

		ap, ok := sw.VehicleLocalAddr(spec.SysID)
		if !ok {
			t.Fatalf("VehicleLocalAddr(%d) missing", spec.SysID)
		}
		return sink, sw, ap
	}

	t.Run("command_capable_peers_accept_own_domain_non_disarmed_words_with_custom_mode_flag", func(t *testing.T) {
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
				bootMode := mavcodec.ModeHoldPosition
				if tc.wantMode == mavcodec.ModeHoldPosition {
					bootMode = mavcodec.ModeTeleopVelocity
				}
				sink, sw, ap := startSinglePeerSwarm(t, mocksitl.PeerSpec{
					SysID:    1,
					Domain:   tc.domain,
					LinkTier: mavcodec.LinkTierSITLLocal,
					Mode:     bootMode,
				})
				got := sendWireCommandAndAwaitAck(t, sink, ap, 1, mavcodec.CommandLong{
					TargetSystem:    1,
					TargetComponent: mavcodec.CompIDAutopilot1,
					Command:         mavcodec.MAVCmdDoSetMode,
					Param1:          float32(mavcodec.ModeFlagCustomModeEnabled),
					Param2:          float32(tc.word),
				}, mavcodec.SigningKey{}, 0)
				if got != mavcodec.MAVResultAccepted {
					t.Fatalf("DO_SET_MODE(0x%08X) = %d, want MAVResultAccepted (%d)", tc.word, got, mavcodec.MAVResultAccepted)
				}
				st, _ := sw.VehicleState(1)
				if st.Mode != tc.wantMode || st.Authority != tc.wantAuthority {
					t.Fatalf("after 0x%08X: mode=%d authority=%d, want mode=%d authority=%d", tc.word, st.Mode, st.Authority, tc.wantMode, tc.wantAuthority)
				}
			})
		}
	})

	t.Run("denies_missing_custom_mode_bit_bare_indices_wrong_domain_disarmed_and_invalid_param2", func(t *testing.T) {
		denied := []struct {
			name   string
			domain mavcodec.VehicleDomain
			param1 float32
			param2 float32
		}{
			{name: "missing_custom_mode_bit_zero", domain: mavcodec.DomainSurfaceBoat, param1: 0.0, param2: float32(uint32(0xB1002200))},
			{name: "missing_custom_mode_bit_even", domain: mavcodec.DomainSurfaceBoat, param1: 2.0, param2: float32(uint32(0xB1002200))},
			{name: "fractional_param1", domain: mavcodec.DomainSurfaceBoat, param1: 1.5, param2: float32(uint32(0xB1002200))},
			{name: "overflow_u8_param1", domain: mavcodec.DomainSurfaceBoat, param1: 256.0, param2: float32(uint32(0xB1002200))},
			{name: "bare_zero", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: 0.0},
			{name: "bare_teleop_1", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: 1.0},
			{name: "bare_autonomous_2", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: 2.0},
			{name: "bare_hold_3", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: 3.0},
			{name: "wrong_domain_quadcopter_to_boat", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(uint32(0xB1000100))},
			{name: "wrong_domain_rover_to_boat", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(uint32(0xB1001200))},
			{name: "wrong_domain_boat_to_quadcopter", domain: mavcodec.DomainQuadcopter, param1: 1, param2: float32(uint32(0xB1002100))},
			{name: "disarmed_own_domain_quadcopter", domain: mavcodec.DomainQuadcopter, param1: 1, param2: float32(uint32(0xB1000000))},
			{name: "disarmed_own_domain_rover", domain: mavcodec.DomainRover, param1: 1, param2: float32(uint32(0xB1001000))},
			{name: "disarmed_own_domain_boat", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(uint32(0xB1002000))},
			{name: "bad_magic_byte", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(uint32(0xB2002100))},
			{name: "invalid_mode_nibble", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(uint32(0xB1002400))},
			{name: "invalid_link_tier_nibble", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(uint32(0xB1F02100))},
			{name: "negative_param2", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: -1.0},
			{name: "fractional_param2", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: 1.5},
			{name: "nan_param2", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(math.NaN())},
			{name: "pos_inf_param2", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(math.Inf(1))},
			{name: "neg_inf_param2", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(math.Inf(-1))},
			{name: "overflow_uint32_param2", domain: mavcodec.DomainSurfaceBoat, param1: 1, param2: float32(math.MaxUint32)},
		}

		for _, tc := range denied {
			t.Run(tc.name, func(t *testing.T) {
				sink, sw, ap := startSinglePeerSwarm(t, mocksitl.PeerSpec{
					SysID:    3,
					Domain:   tc.domain,
					LinkTier: mavcodec.LinkTierSITLLocal,
					Mode:     mavcodec.ModeHoldPosition,
				})
				got := sendWireCommandAndAwaitAck(t, sink, ap, 1, mavcodec.CommandLong{
					TargetSystem:    3,
					TargetComponent: mavcodec.CompIDAutopilot1,
					Command:         mavcodec.MAVCmdDoSetMode,
					Param1:          tc.param1,
					Param2:          tc.param2,
				}, mavcodec.SigningKey{}, 0)
				if got != mavcodec.MAVResultDenied {
					t.Fatalf("%s: result = %d, want MAVResultDenied (%d)", tc.name, got, mavcodec.MAVResultDenied)
				}
				st, _ := sw.VehicleState(3)
				if st.Mode != mavcodec.ModeHoldPosition || st.Authority != mavcodec.AuthorityCompanionTeleop {
					t.Fatalf("%s: mutated vehicle state to mode=%d authority=%d, want preserved", tc.name, st.Mode, st.Authority)
				}
			})
		}
	})

	t.Run("command_capable_peers_accept_valid_mode_words_under_P1_and_P4_while_preserving_hardware_authority", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			useP4     bool
			authority mavcodec.ControlAuthority
			word      uint32
			wantMode  mavcodec.CompanionMode
		}{
			{name: "crsf_override_teleop_word", useP4: false, authority: mavcodec.AuthorityDirectCRSFOverride, word: 0xB1002100, wantMode: mavcodec.ModeTeleopVelocity},
			{name: "crsf_override_autonomous_word", useP4: false, authority: mavcodec.AuthorityDirectCRSFOverride, word: 0xB1002200, wantMode: mavcodec.ModeAutonomousVelocity},
			{name: "mcu_failsafe_teleop_word", useP4: true, authority: mavcodec.AuthorityMCUFailsafe, word: 0xB1002100, wantMode: mavcodec.ModeTeleopVelocity},
			{name: "mcu_failsafe_autonomous_word", useP4: true, authority: mavcodec.AuthorityMCUFailsafe, word: 0xB1002200, wantMode: mavcodec.ModeAutonomousVelocity},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sink, sw, ap := startSinglePeerSwarm(t, mocksitl.PeerSpec{
					SysID:    3,
					Domain:   mavcodec.DomainSurfaceBoat,
					LinkTier: mavcodec.LinkTierSITLLocal,
					Mode:     mavcodec.ModeHoldPosition,
				})
				if tc.useP4 {
					if err := sw.TriggerTrunkPull(3); err != nil {
						t.Fatalf("TriggerTrunkPull: %v", err)
					}
				} else {
					if err := sw.PulseCRSFOverride(3); err != nil {
						t.Fatalf("PulseCRSFOverride: %v", err)
					}
				}
				got := sendWireCommandAndAwaitAck(t, sink, ap, 1, mavcodec.CommandLong{
					TargetSystem:    3,
					TargetComponent: mavcodec.CompIDAutopilot1,
					Command:         mavcodec.MAVCmdDoSetMode,
					Param1:          float32(mavcodec.ModeFlagCustomModeEnabled),
					Param2:          float32(tc.word),
				}, mavcodec.SigningKey{}, 0)
				if got != mavcodec.MAVResultAccepted {
					t.Fatalf("%s: result = %d, want MAVResultAccepted (%d)", tc.name, got, mavcodec.MAVResultAccepted)
				}
				st, _ := sw.VehicleState(3)
				if st.Mode != tc.wantMode || st.Authority != tc.authority {
					t.Fatalf("%s: state mode=%d authority=%d, want mode=%d preserved hardware authority=%d",
						tc.name, st.Mode, st.Authority, tc.wantMode, tc.authority)
				}
			})
		}
	})

	t.Run("separately_enforces_PoseLess_bench_#76_denial_and_ordinary_disarmed_colliding_peer_mode_acceptance", func(t *testing.T) {
		// 1. PoseLess bench peer denies every targeted #76 command even on valid 0xB1 mode words.
		benchSink, benchSw, benchAP := startSinglePeerSwarm(t, mocksitl.PeerSpec{
			SysID:    1,
			Domain:   mavcodec.DomainQuadcopter,
			LinkTier: mavcodec.LinkTierDirectBench,
			Mode:     mavcodec.ModeDisarmed,
			PoseLess: true,
		})
		for i, cmd := range []mavcodec.CommandLong{
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1000100))},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1000200))},
		} {
			got := sendWireCommandAndAwaitAck(t, benchSink, benchAP, uint8(i+1), cmd, mavcodec.SigningKey{}, 0)
			if got != mavcodec.MAVResultDenied {
				t.Fatalf("PoseLess bench cmd[%d] = %d, want MAVResultDenied", i, got)
			}
			st, _ := benchSw.VehicleState(1)
			if st.Armed || st.Mode != mavcodec.ModeDisarmed || st.Authority != mavcodec.AuthorityCompanionTeleop {
				t.Fatalf("PoseLess bench state mutated on cmd[%d]: %+v", i, st)
			}
		}

		// 2. Ordinary disarmed colliding peer (PoseLess=false) accepts Hold Position and valid own-domain 0xB1 mode words.
		colSink, colSw, _ := startSinglePeerSwarm(t, mocksitl.PeerSpec{
			SysID:    1,
			Domain:   mavcodec.DomainQuadcopter,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeAutonomousVelocity,
		})
		collideAP, err := colSw.AddPeer(mocksitl.PeerSpec{
			SysID:    1,
			Domain:   mavcodec.DomainQuadcopter,
			LinkTier: mavcodec.LinkTierDirectBench,
			Mode:     mavcodec.ModeDisarmed,
			NED:      &[3]float64{10, 14, -45},
			PoseLess: false,
		})
		if err != nil {
			t.Fatalf("AddPeer colliding: %v", err)
		}
		for i, cmd := range []mavcodec.CommandLong{
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1000100))},
			{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMode, Param1: 1, Param2: float32(uint32(0xB1000200))},
		} {
			got := sendWireCommandAndAwaitAck(t, colSink, collideAP, uint8(i+1), cmd, mavcodec.SigningKey{}, 0)
			if got != mavcodec.MAVResultAccepted {
				t.Fatalf("ordinary disarmed colliding peer cmd[%d] = %d, want MAVResultAccepted", i, got)
			}
		}
	})
}

// spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
func TestPeerStatsCountsOnlySignedAcceptedDisarmAndRejectsUnsigned(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html><title>bbops</title>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	// 1. Unsigned Stack.PeerStats and Stack.InjectForgedAndReplay fail closed.
	unsignedSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = unsignedSink.Close() }()
	unsignedSwarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr: unsignedSink.LocalAddr().String(),
		Peers: []mocksitl.PeerSpec{{
			SysID:    1,
			Domain:   mavcodec.DomainRover,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeTeleopVelocity,
		}},
	})
	if err != nil {
		t.Fatalf("mocksitl.Start unsigned: %v", err)
	}
	defer func() { _ = unsignedSwarm.Stop(context.Background()) }()

	unsignedStack := &Stack{swarm: unsignedSwarm}
	unsignedAP, _ := unsignedSwarm.VehicleLocalAddr(1)
	if res := sendWireCommandAndAwaitAck(t, unsignedSink, unsignedAP, 1, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0,
	}, mavcodec.SigningKey{}, 0); res != mavcodec.MAVResultAccepted {
		t.Fatalf("unsigned USER_1 disarm res = %d, want ACCEPTED", res)
	}
	if _, err := unsignedStack.PeerStats(1); err == nil {
		t.Fatal("PeerStats on unsigned stack unexpectedly succeeded")
	}
	if err := unsignedStack.InjectForgedAndReplay(1); err == nil {
		t.Fatal("InjectForgedAndReplay on unsigned stack unexpectedly succeeded")
	}

	// 2. Signed Stack over UDP: unsigned packets ignored, denied 400 and accepted Hold keep VerifiedDisarmCount == 0,
	//    and signed accepted MAVCmdUser1(Param5=0) increments VerifiedDisarmCount by +1.
	rawKey := make([]byte, mavcodec.SigningKeySize)
	rawWrong := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(i + 7)
		rawWrong[i] = byte(i + 87)
	}
	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	wrongKey, err := mavcodec.NewSigningKey(rawWrong)
	if err != nil {
		t.Fatalf("NewSigningKey wrong: %v", err)
	}

	signedSink, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP signed: %v", err)
	}
	defer func() { _ = signedSink.Close() }()

	signedSwarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr: signedSink.LocalAddr().String(),
		SigningKey: key,
		Peers: []mocksitl.PeerSpec{{
			SysID:    1,
			Domain:   mavcodec.DomainRover,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeTeleopVelocity,
		}},
	})
	if err != nil {
		t.Fatalf("mocksitl.Start signed: %v", err)
	}
	defer func() { _ = signedSwarm.Stop(context.Background()) }()

	signedStack := &Stack{swarm: signedSwarm, signingKey: key, wrongKey: wrongKey}
	signedAP, _ := signedSwarm.VehicleLocalAddr(1)
	baseTs, err := mavcodec.SigningTimestampFromTime(time.Now().UTC())
	if err != nil {
		t.Fatalf("SigningTimestampFromTime: %v", err)
	}

	// Unsigned wire Disarm sent to signed peer must be dropped.
	rawUnsigned, _ := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence: 1, SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.CommandLong{TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0},
	})
	_, _ = signedSink.WriteToUDP(rawUnsigned, net.UDPAddrFromAddrPort(signedAP))
	time.Sleep(60 * time.Millisecond)

	if resDenied400 := sendWireCommandAndAwaitAck(t, signedSink, signedAP, 2, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdComponentArmDisarm, Param1: 0,
	}, key, baseTs+100); resDenied400 != mavcodec.MAVResultDenied {
		t.Fatalf("signed ARM_DISARM(400) = %d, want MAVResultDenied", resDenied400)
	}
	if resHold := sendWireCommandAndAwaitAck(t, signedSink, signedAP, 3, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdNavLoiterUnlim,
	}, key, baseTs+200); resHold != mavcodec.MAVResultAccepted {
		t.Fatalf("signed Hold Position = %d, want MAVResultAccepted", resHold)
	}
	statsAfterHold, err := signedStack.PeerStats(1)
	if err != nil {
		t.Fatalf("PeerStats(after Hold): %v", err)
	}
	if statsAfterHold.VerifiedDisarmCount != 0 {
		t.Fatalf("Hold/400/unsigned counted %d Disarms, want 0", statsAfterHold.VerifiedDisarmCount)
	}

	if resDisarm := sendWireCommandAndAwaitAck(t, signedSink, signedAP, 4, mavcodec.CommandLong{
		TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1, Param1: 0, Param2: -1, Param5: 0,
	}, key, baseTs+300); resDisarm != mavcodec.MAVResultAccepted {
		t.Fatalf("signed USER_1 Disarm = %d, want MAVResultAccepted", resDisarm)
	}
	statsAfterDisarm, err := signedStack.PeerStats(1)
	if err != nil {
		t.Fatalf("PeerStats(after Disarm): %v", err)
	}
	if statsAfterDisarm.VerifiedDisarmCount != 1 {
		t.Fatalf("post-Disarm VerifiedDisarmCount = %d, want 1", statsAfterDisarm.VerifiedDisarmCount)
	}
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: cop-ui / ControlPanel signed warmup countdown, clock-sync gating, and live signed browser E2E qualification
func TestHarnessPositionalMAVCmdUser1ValidationAndZeroPartialEffects(t *testing.T) {
	rawKey := make([]byte, mavcodec.SigningKeySize)
	for i := range rawKey {
		rawKey[i] = byte(i + 19)
	}
	key, err := mavcodec.NewSigningKey(rawKey)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}

	startSignedDomainPeer := func(t *testing.T, sysid uint8, domain mavcodec.VehicleDomain, tier mavcodec.LinkTier) (*net.UDPConn, *mocksitl.Swarm, netip.AddrPort, uint64) {
		t.Helper()
		sink, lErr := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if lErr != nil {
			t.Fatalf("ListenUDP: %v", lErr)
		}
		t.Cleanup(func() { _ = sink.Close() })

		sw, sErr := mocksitl.Start(context.Background(), mocksitl.Config{
			TargetAddr:     sink.LocalAddr().String(),
			SigningKey:     key,
			KinematicsHz:   5.0,
			HeartbeatHz:    1.0,
			DeadmanTimeout: 5 * time.Second,
			Peers: []mocksitl.PeerSpec{{
				SysID:    sysid,
				Domain:   domain,
				LinkTier: tier,
				Mode:     mavcodec.ModeTeleopVelocity,
				NED:      &[3]float64{0, 0, 0},
			}},
		})
		if sErr != nil {
			t.Fatalf("mocksitl.Start: %v", sErr)
		}
		t.Cleanup(func() { _ = sw.Stop(context.Background()) })

		ap, ok := sw.VehicleLocalAddr(sysid)
		if !ok {
			t.Fatalf("VehicleLocalAddr(%d) missing", sysid)
		}
		baseTs, tsErr := mavcodec.SigningTimestampFromTime(time.Now().UTC())
		if tsErr != nil {
			t.Fatalf("SigningTimestampFromTime: %v", tsErr)
		}
		// Zero default SurfaceBoat cross-current via SetVehicleLocalKinematics or startup state check, and engage non-zero velocity if non-supervisory.
		if tier != mavcodec.LinkTierMeshSupervisory {
			raw84, encErr := mavcodec.EncodeSignedFrame(mavcodec.Frame{
				Sequence:    1,
				SystemID:    mavcodec.GCSSystemID,
				ComponentID: mavcodec.CompIDMissionPlanner,
				Message: mavcodec.SetPositionTargetLocalNED{
					TargetSystem:    sysid,
					TargetComponent: mavcodec.CompIDAutopilot1,
					CoordinateFrame: mavcodec.MAVFrameLocalNED,
					TypeMask:        mocksitl.PositionTargetVelocityYawRateMask,
					Vx:              1.4,
					Vy:              -0.6,
					YawRate:         float32(12.0 * math.Pi / 180.0),
				},
			}, key, 1, baseTs+10)
			if encErr != nil {
				t.Fatalf("EncodeSignedFrame #84: %v", encErr)
			}
			_, _ = sink.WriteToUDP(raw84, net.UDPAddrFromAddrPort(ap))
			waitDeadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(waitDeadline) {
				if ps, _ := sw.PeerStats(sysid); ps.VerifiedNonZeroTeleopCount == 1 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		return sink, sw, ap, baseTs + 100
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
			{name: "direct_bench_tier", tier: mavcodec.LinkTierDirectBench, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 3.1, Param4: -0.9, Param5: 0}},
			{name: "mesh_high_rate_tier", tier: mavcodec.LinkTierMeshHighRate, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 3.1, Param4: -0.9, Param5: 0}},
			{name: "mesh_supervisory_tier", tier: mavcodec.LinkTierMeshSupervisory, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 3.1, Param4: -0.9, Param5: 0}},
			{name: "nan_param1", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: nan32, Param2: 1, Param5: 0}},
			{name: "pos_inf_param2", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: posInf32, Param5: 0}},
			{name: "nan_param3_drift_north", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: nan32, Param5: 0}},
			{name: "neg_inf_param4_drift_east", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param4: negInf32, Param5: 0}},
			{name: "pos_inf_param5", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param5: posInf32}},
			{name: "nan_param6_unused_slot", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param5: 0, Param6: nan32}},
			{name: "neg_inf_param7_unused_slot", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param5: 0, Param7: negInf32}},
			{name: "negative_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: -1, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "negative_fractional_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: -0.5, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "sub_millisecond_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 0.5, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "fractional_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 350.25, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "above_max_exact_u32_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 16_777_218, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "overflow_duration", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 1e9, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "param2_between_0_and_1_quarter", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 0.25, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "param2_between_0_and_1_half", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 0.5, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "param2_above_1_fractional", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1.5, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "param2_two", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 2.0, Param3: 3.1, Param4: -1.0, Param5: 0}},
			{name: "param5_between_0_and_1_quarter", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0.25}},
			{name: "param5_between_0_and_1_half", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 0.5}},
			{name: "param5_above_1_fractional", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 1.5}},
			{name: "param5_two", tier: mavcodec.LinkTierSITLLocal, msg: mavcodec.CommandLong{Command: mavcodec.MAVCmdUser1, Param1: 250, Param2: 1, Param3: 3.1, Param4: -1.0, Param5: 2.0}},
		}

		for _, tc := range denied {
			t.Run(tc.name, func(t *testing.T) {
				sink, sw, ap, nextTs := startSignedDomainPeer(t, 3, mavcodec.DomainSurfaceBoat, tc.tier)
				before, _ := sw.VehicleState(3)
				cmd := tc.msg
				cmd.TargetSystem = 3
				cmd.TargetComponent = mavcodec.CompIDAutopilot1
				got := sendWireCommandAndAwaitAck(t, sink, ap, 2, cmd, key, nextTs)
				if got != mavcodec.MAVResultDenied {
					t.Fatalf("%s: result = %d, want MAVResultDenied (%d)", tc.name, got, mavcodec.MAVResultDenied)
				}
				after, _ := sw.VehicleState(3)
				ps, _ := sw.PeerStats(3)
				if !after.Armed ||
					after.Authority != before.Authority ||
					after.Mode != before.Mode ||
					after.LinkTier != tc.tier ||
					!after.Flags.CompanionTrunkHealthy ||
					after.Flags.TeleopDeadmanClamped ||
					after.FailsafeCount != 0 ||
					after.CrossCurrentNED != before.CrossCurrentNED ||
					after.TeleopActive != before.TeleopActive ||
					after.CmdVel != before.CmdVel ||
					ps.VerifiedDisarmCount != 0 {
					t.Fatalf("%s: partial state mutation on DENIED command: before=%+v after=%+v ps=%+v", tc.name, before, after, ps)
				}
			})
		}
	})

	t.Run("accepts_negative_sentinels_boundary_durations_0_1_switches_and_domain_drift_controls", func(t *testing.T) {
		sink, sw, ap, ts := startSignedDomainPeer(t, 3, mavcodec.DomainSurfaceBoat, mavcodec.LinkTierSITLLocal)

		// 1. Negative sentinels (-1, -0.25) leave authority and armed unchanged while applying non-Rover drift.
		res := sendWireCommandAndAwaitAck(t, sink, ap, 2, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -0.25, Param3: 2.25, Param4: -1.5, Param5: -1,
		}, key, ts)
		st, _ := sw.VehicleState(3)
		ps, _ := sw.PeerStats(3)
		if res != mavcodec.MAVResultAccepted ||
			!st.Armed ||
			st.Authority != mavcodec.AuthorityCompanionTeleop ||
			st.FailsafeCount != 0 ||
			st.CrossCurrentNED != ([2]float64{2.25, -1.5}) ||
			ps.VerifiedDisarmCount != 0 {
			t.Fatalf("negative sentinels + drift failed: res=%d st=%+v ps=%+v", res, st, ps)
		}

		// 2. Both boundary durations (1 ms and 16_777_216 ms) with untouched switches trigger MCUFailsafe +
		//    CompanionTrunkHealthy=false on entry and recover cleanly at their exact deadlines.
		var clockNs atomic.Int64
		tFixed := time.Date(2026, 12, 28, 21, 0, 0, 0, time.UTC)
		clockNs.Store(tFixed.UnixNano())
		bSink, bSw, bAP, bTs := func() (*net.UDPConn, *mocksitl.Swarm, netip.AddrPort, uint64) {
			s2, lErr := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
			if lErr != nil {
				t.Fatalf("ListenUDP boundary: %v", lErr)
			}
			t.Cleanup(func() { _ = s2.Close() })
			sw2, sErr := mocksitl.Start(context.Background(), mocksitl.Config{
				TargetAddr:     s2.LocalAddr().String(),
				SigningKey:     key,
				KinematicsHz:   1.0,
				HeartbeatHz:    0.2,
				DeadmanTimeout: 5 * time.Second,
				Now:            func() time.Time { return time.Unix(0, clockNs.Load()).UTC() },
				Peers: []mocksitl.PeerSpec{{
					SysID:    3,
					Domain:   mavcodec.DomainSurfaceBoat,
					LinkTier: mavcodec.LinkTierSITLLocal,
					Mode:     mavcodec.ModeTeleopVelocity,
					NED:      &[3]float64{0, 0, 0},
				}},
			})
			if sErr != nil {
				t.Fatalf("mocksitl.Start boundary: %v", sErr)
			}
			t.Cleanup(func() { _ = sw2.Stop(context.Background()) })
			ap2, _ := sw2.VehicleLocalAddr(3)
			ts0, _ := mavcodec.SigningTimestampFromTime(tFixed)
			return s2, sw2, ap2, ts0 + 100
		}()
		for idx, durMs := range []uint32{1, 16_777_216} {
			bTs += 10
			cmdAt := time.Unix(0, clockNs.Load()).UTC()
			bRes := sendWireCommandAndAwaitAck(t, bSink, bAP, uint8(10+idx*2), mavcodec.CommandLong{
				TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
				Param1: float32(durMs), Param2: -1, Param3: 2.25, Param4: -1.5, Param5: -1,
			}, key, bTs)
			bSt, _ := bSw.VehicleState(3)
			if bRes != mavcodec.MAVResultAccepted ||
				bSt.Authority != mavcodec.AuthorityMCUFailsafe ||
				bSt.Mode != mavcodec.ModeHoldPosition ||
				bSt.Flags.CompanionTrunkHealthy ||
				!bSt.Flags.TeleopDeadmanClamped ||
				bSt.FailsafeCount != uint16(idx+1) {
				t.Fatalf("boundary blackout %d ms entry failed: res=%d st=%+v", durMs, bRes, bSt)
			}
			// 1 ns before exact deadline: trigger an inbound GCS heartbeat to reconcile deadlines and confirm P4 still holds.
			clockNs.Store(cmdAt.Add(time.Duration(durMs)*time.Millisecond - time.Nanosecond).UnixNano())
			bTs += 10
			probeBefore, _ := mavcodec.EncodeSignedFrame(mavcodec.Frame{
				Sequence: uint8(11 + idx*2), SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
				Message: mavcodec.Heartbeat{Type: mavcodec.MAVTypeGCS},
			}, key, 1, bTs)
			_, _ = bSink.WriteToUDP(probeBefore, net.UDPAddrFromAddrPort(bAP))
			probeWait := time.Now().Add(400 * time.Millisecond)
			for time.Now().Before(probeWait) {
				if curSt, _ := bSw.VehicleState(3); curSt.GCSHeartbeatCount >= idx*2+1 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if curSt, _ := bSw.VehicleState(3); curSt.GCSHeartbeatCount < idx*2+1 {
				t.Fatalf("boundary blackout %d ms: pre-deadline GCS probe not received (count=%d)", durMs, curSt.GCSHeartbeatCount)
			}
			if preSt, _ := bSw.VehicleState(3); preSt.Authority != mavcodec.AuthorityMCUFailsafe || preSt.Flags.CompanionTrunkHealthy {
				t.Fatalf("boundary blackout %d ms expired early before deadline: %+v", durMs, preSt)
			}

			// At exact deadline: reconciles back to CompanionTeleop + stationary HoldPosition + CompanionTrunkHealthy=true.
			clockNs.Store(cmdAt.Add(time.Duration(durMs) * time.Millisecond).UnixNano())
			bTs += 10
			probeAt, _ := mavcodec.EncodeSignedFrame(mavcodec.Frame{
				Sequence: uint8(20 + idx*2), SystemID: mavcodec.GCSSystemID, ComponentID: mavcodec.CompIDMissionPlanner,
				Message: mavcodec.Heartbeat{Type: mavcodec.MAVTypeGCS},
			}, key, 1, bTs)
			_, _ = bSink.WriteToUDP(probeAt, net.UDPAddrFromAddrPort(bAP))
			probeWait = time.Now().Add(400 * time.Millisecond)
			for time.Now().Before(probeWait) {
				if curSt, _ := bSw.VehicleState(3); curSt.GCSHeartbeatCount >= idx*2+2 {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if curSt, _ := bSw.VehicleState(3); curSt.GCSHeartbeatCount < idx*2+2 {
				t.Fatalf("boundary blackout %d ms: deadline GCS probe not received (count=%d)", durMs, curSt.GCSHeartbeatCount)
			}
			if recSt, _ := bSw.VehicleState(3); recSt.Authority != mavcodec.AuthorityCompanionTeleop ||
				recSt.Mode != mavcodec.ModeHoldPosition ||
				!recSt.Flags.CompanionTrunkHealthy {
				t.Fatalf("boundary blackout %d ms failed exact recovery at deadline: %+v", durMs, recSt)
			}
		}

		// 3. Explicit CRSF 1 -> DirectCRSFOverride, [-0.0, -0.0] clears drift; Arm 0 -> Disarmed (+1 signed count); CRSF 0 -> CompanionTeleop; Arm 1 -> Armed.
		negZero := float32(math.Copysign(0, -1))
		ts += 10
		res = sendWireCommandAndAwaitAck(t, sink, ap, 4, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: 1, Param3: negZero, Param4: negZero, Param5: -1,
		}, key, ts)
		st, _ = sw.VehicleState(3)
		if res != mavcodec.MAVResultAccepted || st.Authority != mavcodec.AuthorityDirectCRSFOverride || st.CrossCurrentNED != ([2]float64{0, 0}) {
			t.Fatalf("CRSF=1 + zero drift clear failed: res=%d st=%+v", res, st)
		}

		ts += 10
		res = sendWireCommandAndAwaitAck(t, sink, ap, 5, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param5: 0,
		}, key, ts)
		st, _ = sw.VehicleState(3)
		ps, _ = sw.PeerStats(3)
		if res != mavcodec.MAVResultAccepted || st.Armed || st.Mode != mavcodec.ModeDisarmed || st.Authority != mavcodec.AuthorityDirectCRSFOverride || ps.VerifiedDisarmCount != 1 {
			t.Fatalf("Param5=0 disarm under P1 failed: res=%d st=%+v ps=%+v", res, st, ps)
		}

		ts += 10
		res = sendWireCommandAndAwaitAck(t, sink, ap, 6, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: 0, Param5: -1,
		}, key, ts)
		st, _ = sw.VehicleState(3)
		if res != mavcodec.MAVResultAccepted || st.Authority != mavcodec.AuthorityCompanionTeleop || st.Mode != mavcodec.ModeDisarmed || st.Armed {
			t.Fatalf("CRSF=0 while disarmed failed: res=%d st=%+v", res, st)
		}

		ts += 10
		res = sendWireCommandAndAwaitAck(t, sink, ap, 7, mavcodec.CommandLong{
			TargetSystem: 3, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param5: 1,
		}, key, ts)
		st, _ = sw.VehicleState(3)
		if res != mavcodec.MAVResultAccepted || !st.Armed || st.Mode != mavcodec.ModeTeleopVelocity {
			t.Fatalf("Param5=1 re-arm failed: res=%d st=%+v", res, st)
		}

		// 4. Rover ignores [Param3, Param4] drift while Quadcopter applies wind drift.
		rSink, rSw, rAP, rTs := startSignedDomainPeer(t, 2, mavcodec.DomainRover, mavcodec.LinkTierSITLLocal)
		res = sendWireCommandAndAwaitAck(t, rSink, rAP, 2, mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param3: 3.5, Param4: -2.0, Param5: -1,
		}, key, rTs)
		rSt, _ := rSw.VehicleState(2)
		if res != mavcodec.MAVResultAccepted || rSt.CrossCurrentNED != ([2]float64{0, 0}) {
			t.Fatalf("Rover unexpectedly applied drift: res=%d st=%+v", res, rSt)
		}

		qSink, qSw, qAP, qTs := startSignedDomainPeer(t, 1, mavcodec.DomainQuadcopter, mavcodec.LinkTierSITLLocal)
		res = sendWireCommandAndAwaitAck(t, qSink, qAP, 2, mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: 1, Command: mavcodec.MAVCmdUser1,
			Param1: 0, Param2: -1, Param3: 3.5, Param4: -2.0, Param5: -1,
		}, key, qTs)
		qSt, _ := qSw.VehicleState(1)
		if res != mavcodec.MAVResultAccepted || qSt.CrossCurrentNED != ([2]float64{3.5, -2.0}) {
			t.Fatalf("Quadcopter failed to apply wind drift: res=%d st=%+v", res, qSt)
		}
	})
}
