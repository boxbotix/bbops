// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package sitldrift_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/sitldrift"
	"github.com/boxbotix/bbops/internal/uxsvocab"
)

const testHelperRoleEnv = "BBOPS_SITLDRIFT_TEST_ROLE"

type passiveSITLOptions struct {
	disableBlackoutP4                 bool
	keepTrunkHealthyDuringBlackout    bool
	disableBlackoutFailsafeIncrement  bool
	disableDeadmanClamp               bool
	transientDisarmDuringBlackout     bool
	suppressMissionItemReached        bool
	suppressBoatMissionItem0Reached   bool
	corruptRoverStandaloneDownloadAlt bool
	allowClearWhileMissionRunning     bool
	autoResumeAfterMissionTakeover    bool
	forceRepeatAckSeqCollision        bool
}

type liveVehicleContractOverlay struct {
	domain                     mavcodec.VehicleDomain
	coldStartP4                bool
	holdActive                 bool
	stagedAfterDisarmNeedsHold bool
	lastStagedMode             mavcodec.CompanionMode
	hasLaunched                bool
	teleopMotionTicks          int
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestHelperSubprocessEntrypoint(t *testing.T) {
	role := strings.TrimSpace(os.Getenv(testHelperRoleEnv))
	if role == "" {
		return
	}
	args := helperCLIArgs(os.Args)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var code int
	switch role {
	case "sitl":
		code = runHelperPassiveSITL(ctx, args, os.Stderr)
	case "bridge":
		code = runHelperBridge(ctx, args, os.Stderr)
	case "bbops":
		code = runHelperBBops(ctx, args, os.Stderr)
	case "crash-sitl":
		_, _ = fmt.Fprintln(os.Stderr, "simulated bbnav sitl startup crash")
		code = 2
	default:
		_, _ = fmt.Fprintf(os.Stderr, "unknown helper role %q\n", role)
		code = 2
	}
	os.Exit(code)
}

func helperCLIArgs(osArgs []string) []string {
	for i, arg := range osArgs {
		if arg == "--" {
			return osArgs[i+1:]
		}
	}
	return nil
}

func runHelperPassiveSITL(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "sitl" {
		_, _ = fmt.Fprintf(stderr, "expected leading 'sitl' subcommand, got %v\n", args)
		return 2
	}
	fs := flag.NewFlagSet("bbnav-sitl-helper", flag.ContinueOnError)
	fs.SetOutput(stderr)
	vehicles := fs.String("vehicles", "", "comma-separated vehicle domains")
	sysidBase := fs.Int("sysid-base", 0, "starting sysid")
	mavUDP := fs.String("mavlink-udp", "", "passive UDP bind address")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *vehicles != "quad,rover,boat" || *sysidBase != 1 || *mavUDP == "" {
		_, _ = fmt.Fprintf(stderr, "unexpected sitl flags: vehicles=%q sysid-base=%d mavlink-udp=%q\n", *vehicles, *sysidBase, *mavUDP)
		return 2
	}
	cleanup, err := startPassiveMockSITL(ctx, *mavUDP, 3, passiveSITLOptions{})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "startPassiveMockSITL: %v\n", err)
		return 1
	}
	defer cleanup()
	<-ctx.Done()
	return 0
}

func runHelperBridge(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("bridge-helper", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sitlAddr := fs.String("bridge-sitl", "", "sitl address")
	targetAddr := fs.String("target", "", "bbops target address")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	bridge, err := mocksitl.StartBridge(ctx, mocksitl.BridgeConfig{
		SITLAddr:      *sitlAddr,
		BBopsAddr:     *targetAddr,
		ProbeInterval: 40 * time.Millisecond,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "StartBridge: %v\n", err)
		return 1
	}
	defer func() { _ = bridge.Stop(context.Background()) }()
	<-ctx.Done()
	return 0
}

func runHelperBBops(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("bbops-helper", flag.ContinueOnError)
	fs.SetOutput(stderr)
	uiDir := fs.String("ui-dir", "", "ui dir")
	dataDir := fs.String("data-dir", "", "data dir")
	httpPort := fs.Int("http-port", 0, "http port")
	telWSPort := fs.Int("telemetry-ws-port", 0, "telemetry ws port")
	graphWSPort := fs.Int("graph-ws-port", 0, "graph ws port")
	mavUDPPort := fs.Int("mavlink-udp-port", 0, "mavlink udp port")
	metricsPort := fs.Int("metrics-port", -1, "metrics port")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rt, err := host.Start(ctx, host.Options{
		UIDir:   *uiDir,
		DataDir: *dataDir,
		Logger:  slog.New(slog.DiscardHandler),
		Version: "test-sitldrift-subprocess",
		Overrides: host.PortOverrides{
			HTTPPort:        *httpPort,
			TelemetryWSPort: *telWSPort,
			GraphWSPort:     *graphWSPort,
			MAVLinkUDPPort:  *mavUDPPort,
			MetricsPort:     *metricsPort,
		},
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "host.Start: %v\n", err)
		return 1
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt.Stop(stopCtx)
	}()
	if err := rt.WaitReady(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "WaitReady: %v\n", err)
		return 1
	}
	<-ctx.Done()
	return 0
}

// startPassiveMockSITL wraps internal/mocksitl.Swarm behind one passive UDP listener modeling
// live boxbotix/bbstack bbnav sitl wire behavior:
//   - cold-start disarmed vehicles report AuthorityMCUFailsafe (P4) until NAV_LOITER_UNLIM stages
//     neutral hold (hold-position / companion-autonomous), latching preemption in control.Service;
//   - NAV_LOITER_UNLIM reports hold-position / companion-autonomous (including stopping a moving Rover);
//   - pre-launch SurfaceBoat disarms on P4 companion blackout unless sustained #84 teleop establishes launch dwell;
//   - explicit MAV_CMD_USER_1 disarm clears armed=false while retaining staged teleop-velocity mode and
//     requiring neutral NAV_LOITER_UNLIM hold before re-arming.
func startPassiveMockSITL(ctx context.Context, listenAddr string, vehicles int, opts passiveSITLOptions) (func(), error) {
	passiveAddr, err := net.ResolveUDPAddr("udp", listenAddr)
	if err != nil {
		return nil, err
	}
	passiveConn, err := net.ListenUDP("udp", passiveAddr)
	if err != nil {
		return nil, err
	}
	internalConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_ = passiveConn.Close()
		return nil, err
	}

	peers := make([]mocksitl.PeerSpec, 0, vehicles)
	domains := []mavcodec.VehicleDomain{
		mavcodec.DomainQuadcopter,
		mavcodec.DomainRover,
		mavcodec.DomainSurfaceBoat,
	}
	overlays := make(map[uint8]*liveVehicleContractOverlay, vehicles)
	for i := 0; i < vehicles; i++ {
		dom := domains[i%len(domains)]
		sysid := uint8(i + 1)
		ned := [3]float64{float64(i) * 15.0, float64(i) * -10.0, 0}
		if dom == mavcodec.DomainQuadcopter {
			ned[2] = -25.0
		}
		nedCopy := ned
		peers = append(peers, mocksitl.PeerSpec{
			SysID:    sysid,
			Domain:   dom,
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeDisarmed,
			NED:      &nedCopy,
		})
		overlays[sysid] = &liveVehicleContractOverlay{
			domain:         dom,
			coldStartP4:    true,
			lastStagedMode: mavcodec.ModeDisarmed,
		}
	}

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:            internalConn.LocalAddr().String(),
		KinematicsHz:          25.0,
		HeartbeatHz:           4.0,
		DeadmanTimeout:        300 * time.Millisecond,
		EmitInitialStatusText: true,
		Peers:                 peers,
	})
	if err != nil {
		_ = passiveConn.Close()
		_ = internalConn.Close()
		return nil, err
	}

	swarmPeers := make(map[uint8]*net.UDPAddr, vehicles)
	for i := 0; i < vehicles; i++ {
		sysid := uint8(i + 1)
		ap, ok := swarm.VehicleLocalAddr(sysid)
		if !ok {
			_ = swarm.Stop(context.Background())
			_ = passiveConn.Close()
			_ = internalConn.Close()
			return nil, fmt.Errorf("missing VehicleLocalAddr(%d)", sysid)
		}
		swarmPeers[sysid] = net.UDPAddrFromAddrPort(ap)
	}

	var (
		stateMu        sync.Mutex
		learnedPeer    *net.UDPAddr
		ackSeq         uint8
		roverListCount int
		outFrameOrder  = make(map[uint8]uint64, vehicles)
		firstAckSeq    = make(map[[2]uint16]uint8)
		firstAckOrder  = make(map[[2]uint16]uint64)
		stopCh         = make(chan struct{})
		wg             sync.WaitGroup
		closeOnce      sync.Once
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, 2048)
		for {
			n, src, rErr := passiveConn.ReadFromUDP(buf)
			if rErr != nil {
				select {
				case <-stopCh:
					return
				default:
					continue
				}
			}
			frame, decErr := mavcodec.DecodeFrame(buf[:n])
			if decErr != nil {
				continue
			}

			stateMu.Lock()
			learnedPeer = src

			switch msg := frame.Message.(type) {
			case mavcodec.CommandLong:
				targetIDs := make([]uint8, 0, vehicles)
				if msg.TargetSystem == 0 {
					for sysid := range swarmPeers {
						targetIDs = append(targetIDs, sysid)
					}
				} else if _, ok := swarmPeers[msg.TargetSystem]; ok {
					targetIDs = append(targetIDs, msg.TargetSystem)
				}
				for _, sysid := range targetIDs {
					ov := overlays[sysid]
					dst := swarmPeers[sysid]
					if ov == nil || dst == nil {
						continue
					}
					forwardBytes := buf[:n]
					switch msg.Command {
					case mavcodec.MAVCmdNavLoiterUnlim:
						ov.coldStartP4 = false
						ov.stagedAfterDisarmNeedsHold = false
						ov.holdActive = true
						ov.lastStagedMode = mavcodec.ModeHoldPosition
					case mavcodec.MAVCmdMissionStart:
						ov.coldStartP4 = false
						ov.stagedAfterDisarmNeedsHold = false
						ov.holdActive = false
						ov.lastStagedMode = mavcodec.ModeAutonomousVelocity
					case mavcodec.MAVCmdDoPauseContinue:
						ov.coldStartP4 = false
						switch msg.Param1 {
						case 0:
							ov.holdActive = true
							ov.lastStagedMode = mavcodec.ModeHoldPosition
						case 1:
							ov.holdActive = false
							ov.lastStagedMode = mavcodec.ModeAutonomousVelocity
						}
					case mavcodec.MAVCmdDoSetMode:
						cm, decCMErr := mavcodec.DecodeCustomMode(uint32(msg.Param2))
						if decCMErr == nil {
							ov.coldStartP4 = false
							ov.lastStagedMode = cm.CompanionMode
							ov.holdActive = cm.CompanionMode == mavcodec.ModeHoldPosition
							if cm.CompanionMode == mavcodec.ModeHoldPosition {
								ov.stagedAfterDisarmNeedsHold = false
							}
						}
					case mavcodec.MAVCmdUser1:
						// Live CommandMux requires neutral HoldPosition staged before arm or re-arm.
						if msg.Param5 == 1 && (ov.coldStartP4 || ov.stagedAfterDisarmNeedsHold) {
							ackSeq++
							if rawAck, eErr := mavcodec.EncodeFrame(mavcodec.Frame{
								Sequence:    ackSeq,
								SystemID:    sysid,
								ComponentID: mavcodec.CompIDAutopilot1,
								Message: mavcodec.CommandAck{
									Command:         msg.Command,
									Result:          mavcodec.MAVResultAccepted,
									TargetSystem:    frame.SystemID,
									TargetComponent: frame.ComponentID,
								},
							}); eErr == nil {
								_, _ = passiveConn.WriteToUDP(rawAck, src)
							}
							continue
						}
						if msg.Param5 == 1 {
							ov.holdActive = false
							if ov.lastStagedMode == mavcodec.ModeDisarmed {
								ov.lastStagedMode = mavcodec.ModeHoldPosition
							}
						}
						if msg.Param5 == 0 {
							ov.stagedAfterDisarmNeedsHold = ov.lastStagedMode != mavcodec.ModeHoldPosition
							ov.holdActive = false
							ov.hasLaunched = false
							ov.teleopMotionTicks = 0
						}
						// Pre-launch P4 blackout disarms the vehicle just like live bbnav CommandMux.
						if msg.Param1 > 0 && !ov.hasLaunched {
							mutMsg := msg
							mutMsg.Param5 = 0
							ov.stagedAfterDisarmNeedsHold = true
							ov.holdActive = false
							if rewritten, eErr := mavcodec.EncodeFrame(mavcodec.Frame{
								Sequence:    frame.Sequence,
								SystemID:    frame.SystemID,
								ComponentID: frame.ComponentID,
								Message:     mutMsg,
							}); eErr == nil {
								forwardBytes = rewritten
							}
						}
					}
					_, _ = internalConn.WriteToUDP(forwardBytes, dst)
				}

			case mavcodec.SetPositionTargetLocalNED:
				targetIDs := make([]uint8, 0, vehicles)
				if msg.TargetSystem == 0 {
					for sysid := range swarmPeers {
						targetIDs = append(targetIDs, sysid)
					}
				} else if _, ok := swarmPeers[msg.TargetSystem]; ok {
					targetIDs = append(targetIDs, msg.TargetSystem)
				}
				for _, sysid := range targetIDs {
					if ov := overlays[sysid]; ov != nil {
						ov.holdActive = false
						ov.lastStagedMode = mavcodec.ModeTeleopVelocity
						if math.Hypot(float64(msg.Vx), float64(msg.Vy)) > 0.5 {
							ov.teleopMotionTicks++
							if ov.teleopMotionTicks >= 12 {
								ov.hasLaunched = true
							}
						}
					}
					if dst := swarmPeers[sysid]; dst != nil {
						_, _ = internalConn.WriteToUDP(buf[:n], dst)
					}
				}

			default:
				if ml, isList := frame.Message.(mavcodec.MissionRequestList); isList && ml.TargetSystem == 2 {
					roverListCount++
				}
				if mc, isClear := frame.Message.(mavcodec.MissionClearAll); isClear && opts.allowClearWhileMissionRunning {
					if snap, ok := swarm.VehicleState(mc.TargetSystem); ok && snap.Mode == mavcodec.ModeAutonomousVelocity {
						ackSeq++
						if rawAck, eErr := mavcodec.EncodeFrame(mavcodec.Frame{
							Sequence:    ackSeq,
							SystemID:    mc.TargetSystem,
							ComponentID: mavcodec.CompIDAutopilot1,
							Message: mavcodec.MissionAck{
								TargetSystem:    frame.SystemID,
								TargetComponent: frame.ComponentID,
								Type:            mavcodec.MAVMissionAccepted,
								MissionType:     mc.MissionType,
							},
						}); eErr == nil {
							_, _ = passiveConn.WriteToUDP(rawAck, src)
						}
						stateMu.Unlock()
						continue
					}
				}
				for _, dst := range swarmPeers {
					_, _ = internalConn.WriteToUDP(buf[:n], dst)
				}
			}
			stateMu.Unlock()
		}
	}()

	go func() {
		defer wg.Done()
		buf := make([]byte, 2048)
		for {
			n, _, rErr := internalConn.ReadFromUDP(buf)
			if rErr != nil {
				select {
				case <-stopCh:
					return
				default:
					continue
				}
			}
			outBytes := buf[:n]
			stateMu.Lock()
			dst := learnedPeer
			if dst != nil {
				if frame, decErr := mavcodec.DecodeFrame(outBytes); decErr == nil {
					outFrameOrder[frame.SystemID]++
					curOrder := outFrameOrder[frame.SystemID]
					ov := overlays[frame.SystemID]
					switch msg := frame.Message.(type) {
					case mavcodec.Heartbeat:
						if ov != nil {
							if vhb, hErr := mavcodec.DecodeHeartbeat(msg); hErr == nil {
								mutated := false
								if ov.coldStartP4 {
									vhb.Custom.ControlAuthority = mavcodec.AuthorityMCUFailsafe
									mutated = true
								} else {
									if ov.holdActive &&
										vhb.Custom.CompanionMode == mavcodec.ModeHoldPosition &&
										vhb.Custom.ControlAuthority == mavcodec.AuthorityCompanionTeleop {
										vhb.Custom.ControlAuthority = mavcodec.AuthorityCompanionAutonomous
										mutated = true
									}
									if !vhb.Armed && ov.stagedAfterDisarmNeedsHold && ov.lastStagedMode == mavcodec.ModeTeleopVelocity {
										vhb.Custom.CompanionMode = mavcodec.ModeTeleopVelocity
										mutated = true
									}
									if opts.transientDisarmDuringBlackout &&
										(vhb.Custom.ControlAuthority == mavcodec.AuthorityMCUFailsafe || !vhb.Custom.HealthFlags.CompanionTrunkHealthy) {
										vhb.Armed = false
										mutated = true
									}
									if opts.disableBlackoutP4 && vhb.Custom.ControlAuthority == mavcodec.AuthorityMCUFailsafe {
										vhb.Custom.ControlAuthority = mavcodec.AuthorityCompanionTeleop
										if opts.keepTrunkHealthyDuringBlackout {
											vhb.Custom.HealthFlags.CompanionTrunkHealthy = true
										}
										mutated = true
									}
								}
								if opts.disableDeadmanClamp && vhb.Custom.HealthFlags.TeleopDeadmanClamped {
									vhb.Custom.HealthFlags.TeleopDeadmanClamped = false
									mutated = true
								}
								if mutated {
									if newHB, encHBErr := mavcodec.EncodeVehicleHeartbeat(vhb); encHBErr == nil {
										if raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
											Sequence:    frame.Sequence,
											SystemID:    frame.SystemID,
											ComponentID: frame.ComponentID,
											Message:     newHB,
										}); encErr == nil {
											outBytes = raw
										}
									}
								}
							}
						}
					case mavcodec.SysStatus:
						if opts.disableBlackoutFailsafeIncrement && msg.ErrorsCount1 > 0 {
							msg.ErrorsCount1 = 0
							if raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
								Sequence:    frame.Sequence,
								SystemID:    frame.SystemID,
								ComponentID: frame.ComponentID,
								Message:     msg,
							}); encErr == nil {
								outBytes = raw
							}
						}
					case mavcodec.MissionItemReached:
						if opts.suppressMissionItemReached ||
							(opts.suppressBoatMissionItem0Reached && frame.SystemID == 3 && msg.Seq == 0) {
							stateMu.Unlock()
							continue
						}
					case mavcodec.MissionItemInt:
						// Corrupt Z (alt_m) strictly on Rover #2's standalone download (second #43 list read after upload verification).
						if opts.corruptRoverStandaloneDownloadAlt && frame.SystemID == 2 && roverListCount >= 2 && msg.Seq == 0 {
							msg.Z = 99.0
							if raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
								Sequence:    frame.Sequence,
								SystemID:    frame.SystemID,
								ComponentID: frame.ComponentID,
								Message:     msg,
							}); encErr == nil {
								outBytes = raw
							}
						}
					case mavcodec.MissionCurrent:
						if opts.autoResumeAfterMissionTakeover && frame.SystemID == 3 && msg.MissionState == mavcodec.MissionStatePaused {
							msg.MissionState = mavcodec.MissionStateActive
							if raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
								Sequence:    frame.Sequence,
								SystemID:    frame.SystemID,
								ComponentID: frame.ComponentID,
								Message:     msg,
							}); encErr == nil {
								outBytes = raw
							}
						}
					case mavcodec.CommandAck:
						if opts.forceRepeatAckSeqCollision {
							ackKey := [2]uint16{uint16(frame.SystemID), msg.Command}
							if origSeq, seen := firstAckSeq[ackKey]; !seen {
								firstAckSeq[ackKey] = frame.Sequence
								firstAckOrder[ackKey] = curOrder
							} else if curOrder-firstAckOrder[ackKey] >= 256 {
								if raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
									Sequence:    origSeq,
									SystemID:    frame.SystemID,
									ComponentID: frame.ComponentID,
									Message:     msg,
								}); encErr == nil {
									outBytes = raw
								}
							}
						}
					}
				}
			}
			stateMu.Unlock()
			if dst == nil {
				continue
			}
			_, _ = passiveConn.WriteToUDP(outBytes, dst)
		}
	}()

	cleanup := func() {
		closeOnce.Do(func() {
			close(stopCh)
			_ = swarm.Stop(context.Background())
			_ = passiveConn.Close()
			_ = internalConn.Close()
			wg.Wait()
		})
	}
	return cleanup, nil
}

func writeHelperScript(t *testing.T, dir, name, role string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	scriptPath := filepath.Join(dir, name)
	script := fmt.Sprintf(
		"#!/bin/sh\nexport %s=%q\nexec %q -test.run='^TestHelperSubprocessEntrypoint$' -- \"$@\"\n",
		testHelperRoleEnv,
		role,
		exe,
	)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile(%s): %v", scriptPath, err)
	}
	return scriptPath
}

func startInProcessBridgedStack(t *testing.T, ctx context.Context, vehicles int, opts passiveSITLOptions) string {
	t.Helper()
	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir:   t.TempDir(),
		UIDir:     t.TempDir(),
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: host.PortOverrides{MetricsPort: -1},
		Version:   "test-sitldrift-bridged",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	udpPorts, err := host.AllocateLoopbackUDPPorts(1)
	if err != nil {
		t.Fatalf("AllocateLoopbackUDPPorts: %v", err)
	}
	sitlAddr := fmt.Sprintf("127.0.0.1:%d", udpPorts[0])
	cleanupSITL, err := startPassiveMockSITL(ctx, sitlAddr, vehicles, opts)
	if err != nil {
		t.Fatalf("startPassiveMockSITL: %v", err)
	}
	t.Cleanup(cleanupSITL)

	bridge, err := mocksitl.StartBridge(ctx, mocksitl.BridgeConfig{
		SITLAddr:      sitlAddr,
		BBopsAddr:     rt.Endpoints().MAVLinkUDPAddr,
		ProbeInterval: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StartBridge: %v", err)
	}
	t.Cleanup(func() { _ = bridge.Stop(context.Background()) })
	return rt.Endpoints().HTTPBaseURL
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestResolveLiveEnvConfigAndFailClosedGuards(t *testing.T) {
	tmp := t.TempDir()
	execFile := filepath.Join(tmp, "exec.sh")
	if err := os.WriteFile(execFile, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write execFile: %v", err)
	}
	nonExecFile := filepath.Join(tmp, "nonexec.txt")
	if err := os.WriteFile(nonExecFile, []byte("plain"), 0o600); err != nil {
		t.Fatalf("write nonExecFile: %v", err)
	}

	cfg, required, configured, err := sitldrift.ResolveLiveEnvConfig(func(string) string { return "" })
	if err != nil || required || configured || cfg.BBNavBin != "" {
		t.Fatalf("empty env = (cfg=%+v, required=%v, configured=%v, err=%v), want unconfigured nil error", cfg, required, configured, err)
	}

	if _, _, _, err := sitldrift.ResolveLiveEnvConfig(func(k string) string {
		if k == sitldrift.EnvRequireLiveSITL {
			return "maybe"
		}
		return ""
	}); err == nil {
		t.Fatal("invalid BBOPS_REQUIRE_LIVE_SITL=maybe succeeded, want error")
	}

	failureCases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "missing BBNAV_BIN",
			env: map[string]string{
				sitldrift.EnvRequireLiveSITL: "1",
				sitldrift.EnvBBopsBin:        execFile,
				sitldrift.EnvBridgeBin:       execFile,
			},
		},
		{
			name: "directory BBOPS_BIN",
			env: map[string]string{
				sitldrift.EnvRequireLiveSITL: "1",
				sitldrift.EnvBBNavBin:        execFile,
				sitldrift.EnvBBopsBin:        tmp,
				sitldrift.EnvBridgeBin:       execFile,
			},
		},
		{
			name: "non-executable BRIDGE_BIN",
			env: map[string]string{
				sitldrift.EnvRequireLiveSITL: "true",
				sitldrift.EnvBBNavBin:        execFile,
				sitldrift.EnvBBopsBin:        execFile,
				sitldrift.EnvBridgeBin:       nonExecFile,
			},
		},
		{
			name: "pinned target commit mismatch against UpstreamBBStackCommit",
			env: map[string]string{
				sitldrift.EnvRequireLiveSITL: "1",
				sitldrift.EnvBBNavBin:        execFile,
				sitldrift.EnvBBopsBin:        execFile,
				sitldrift.EnvBridgeBin:       execFile,
				sitldrift.EnvBBStackTarget:   "pinned",
				sitldrift.EnvBBStackCommit:   "0000000000000000000000000000000000000000",
			},
		},
		{
			name: "pinned target missing commit SHA",
			env: map[string]string{
				sitldrift.EnvRequireLiveSITL: "1",
				sitldrift.EnvBBNavBin:        execFile,
				sitldrift.EnvBBopsBin:        execFile,
				sitldrift.EnvBridgeBin:       execFile,
				sitldrift.EnvBBStackTarget:   "pinned",
			},
		},
		{
			name: "unknown BBSTACK_TARGET label",
			env: map[string]string{
				sitldrift.EnvRequireLiveSITL: "1",
				sitldrift.EnvBBNavBin:        execFile,
				sitldrift.EnvBBopsBin:        execFile,
				sitldrift.EnvBridgeBin:       execFile,
				sitldrift.EnvBBStackTarget:   "develop",
			},
		},
	}
	for _, tc := range failureCases {
		if _, _, _, err := sitldrift.ResolveLiveEnvConfig(func(k string) string { return tc.env[k] }); err == nil {
			t.Fatalf("%s: expected fail-closed validation error, got nil", tc.name)
		}
	}

	validEnv := map[string]string{
		sitldrift.EnvRequireLiveSITL: "1",
		sitldrift.EnvBBNavBin:        execFile,
		sitldrift.EnvBBopsBin:        execFile,
		sitldrift.EnvBridgeBin:       execFile,
		sitldrift.EnvBBStackTarget:   "pinned",
		sitldrift.EnvBBStackCommit:   mocksitl.UpstreamBBStackCommit,
	}
	validCfg, required, configured, err := sitldrift.ResolveLiveEnvConfig(func(k string) string { return validEnv[k] })
	if err != nil || !required || !configured || validCfg.BBStackCommit != mocksitl.UpstreamBBStackCommit {
		t.Fatalf("valid pinned env = (%+v, required=%v, configured=%v, err=%v)", validCfg, required, configured, err)
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestClosedLoopQualificationRunnerAndDriftDetection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 1. Verify live cold-start P4 arm refusal and post-preemption observation_rev engage latch on the fixture.
	guardBaseURL := startInProcessBridgedStack(t, ctx, 3, passiveSITLOptions{})
	httpClient := &http.Client{Timeout: 5 * time.Second}
	var vkey1 string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, guardBaseURL+control.StatusFrontDoorPath, nil)
		req.Header.Set("Origin", guardBaseURL)
		resp, err := httpClient.Do(req)
		if err == nil {
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			var env control.Envelope[control.StatusResult]
			if json.Unmarshal(raw, &env) == nil && env.OK && env.Result != nil {
				for _, v := range env.Result.Vehicles {
					if v.SysID == 1 && !v.LinkLost {
						vkey1 = v.VehicleID
						break
					}
				}
			}
		}
		if vkey1 != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if vkey1 == "" {
		t.Fatal("vehicle #1 failed to admit in cold-start guard check")
	}

	// Direct arm before neutral hold MUST fail with 409 authority_preempted on cold-start P4.
	armBody, _ := json.Marshal(control.CommandRequest{VehicleID: vkey1, SysID: 1, Action: control.ActionArm})
	armReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, guardBaseURL+control.CommandFrontDoorPath, bytes.NewReader(armBody))
	armReq.Header.Set("Origin", guardBaseURL)
	armReq.Header.Set("Content-Type", "application/json")
	armResp, err := httpClient.Do(armReq)
	if err != nil {
		t.Fatalf("cold-start POST /control/command arm: %v", err)
	}
	armRespBytes, _ := io.ReadAll(armResp.Body)
	_ = armResp.Body.Close()
	if armResp.StatusCode != http.StatusConflict || !strings.Contains(string(armRespBytes), "authority_preempted") {
		t.Fatalf("cold-start arm before neutral hold = (%d, %s), want 409 authority_preempted", armResp.StatusCode, string(armRespBytes))
	}

	// 2. Negative 2-domain contract-drift check: missing SurfaceBoat #3 fails closed with 2/3 admission diagnostic.
	twoDomainBaseURL := startInProcessBridgedStack(t, ctx, 2, passiveSITLOptions{})
	if _, err := sitldrift.QualifyHTTPStack(ctx, twoDomainBaseURL, sitldrift.QualifyOptions{
		StageTimeout:   600 * time.Millisecond,
		PhysicsTimeout: 600 * time.Millisecond,
		PollInterval:   25 * time.Millisecond,
	}); err == nil || !strings.Contains(err.Error(), "2/3") {
		t.Fatalf("2-domain stack QualifyHTTPStack err = %v, want 2/3 admission failure", err)
	}

	// 3. Negative subprocess crash check: early bbnav sitl exit aborts immediately with captured stderr log.
	helperDir := t.TempDir()
	crashSITL := writeHelperScript(t, helperDir, "bbnav-crash", "crash-sitl")
	bridgeScript := writeHelperScript(t, helperDir, "bbops-bridge", "bridge")
	bbopsScript := writeHelperScript(t, helperDir, "bbops-host", "bbops")

	if _, err := sitldrift.RunSubprocessQualification(ctx, sitldrift.SubprocessConfig{
		BBNavBin:  crashSITL,
		BBopsBin:  bbopsScript,
		BridgeBin: bridgeScript,
	}); err == nil || !strings.Contains(err.Error(), "simulated bbnav sitl startup crash") {
		t.Fatalf("crashed sitl subprocess err = %v, want captured startup crash error", err)
	}

	// 4. Full 3-process closed-loop qualification across live-contract passive SITL + -bridge-sitl + bbops.
	sitlScript := writeHelperScript(t, helperDir, "bbnav-sitl", "sitl")
	report, err := sitldrift.RunSubprocessQualificationWithOptions(ctx, sitldrift.SubprocessConfig{
		BBNavBin:      sitlScript,
		BBopsBin:      bbopsScript,
		BridgeBin:     bridgeScript,
		BBStackTarget: "pinned",
		BBStackCommit: mocksitl.UpstreamBBStackCommit,
	}, sitldrift.QualifyOptions{
		RequireDirectBlackoutP4: true,
	})
	if err != nil {
		t.Fatalf("RunSubprocessQualification(3-domain): %v", err)
	}
	if len(report.Vehicles) != 3 {
		t.Fatalf("qualified vehicles = %d, want 3", len(report.Vehicles))
	}
	if report.Vehicles[1].Domain != "quadcopter" || report.Vehicles[2].Domain != "rover" || report.Vehicles[3].Domain != "surface-boat" {
		t.Fatalf("unexpected domain summary: %+v", report.Vehicles)
	}
	if report.QuadPeakVelNED[0] <= 0.8 || report.QuadPeakVelNED[1] >= -0.4 || report.QuadRestSpeedMPS > 0.25 || !report.QuadDeadmanClampObserved {
		t.Fatalf("unexpected Quadcopter teleop/deadman metrics: peak=%v rest=%.3f clamp=%v", report.QuadPeakVelNED, report.QuadRestSpeedMPS, report.QuadDeadmanClampObserved)
	}
	if report.RoverPeakSpeedMPS <= 0.6 {
		t.Fatalf("unexpected Rover peak speed %.3f, want > 0.6 m/s", report.RoverPeakSpeedMPS)
	}
	if report.BoatDriftVelNED[0] <= 0.45 || report.BoatDriftVelNED[1] >= -0.60 ||
		report.BoatBlackoutFailsafe <= report.BoatPreBlackoutFailsafe ||
		report.BoatBlackoutEvidence != sitldrift.BlackoutEvidenceDirectP4 {
		t.Fatalf(
			"unexpected SurfaceBoat drift/blackout metrics: drift=%v pre_fs=%d post_fs=%d evidence=%q",
			report.BoatDriftVelNED,
			report.BoatPreBlackoutFailsafe,
			report.BoatBlackoutFailsafe,
			report.BoatBlackoutEvidence,
		)
	}
	if !report.RoverMissionQualified || !report.SurfaceBoatMissionQualified {
		t.Fatalf("expected 2D mission qualification flags true: rover=%v boat=%v", report.RoverMissionQualified, report.SurfaceBoatMissionQualified)
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestFaultAndDeadmanTransitionNegativeHistories(t *testing.T) {
	cases := []struct {
		name            string
		opts            passiveSITLOptions
		requireDirectP4 bool
		physicsTimeout  time.Duration
		wantErrSubstr   string
	}{
		{
			name: "missing simulator 300ms teleop_deadman_clamped transition fails despite host zero-frame rest",
			opts: passiveSITLOptions{
				disableDeadmanClamp: true,
			},
			wantErrSubstr: "teleop_deadman_clamped",
		},
		{
			name: "missing failsafe counter increase on companion blackout fails even when P4 edge occurs",
			opts: passiveSITLOptions{
				disableBlackoutFailsafeIncrement: true,
			},
			wantErrSubstr: "failsafe counter did not increment",
		},
		{
			name: "missing P4 authority edge fails direct-p4 requirement even when trunk drops and counter increments",
			opts: passiveSITLOptions{
				disableBlackoutP4: true,
			},
			requireDirectP4: true,
			wantErrSubstr:   "required direct-p4 observation",
		},
		{
			name: "missing both P4 authority edge and trunk-unhealthy edge fails ordered blackout check",
			opts: passiveSITLOptions{
				disableBlackoutP4:              true,
				keepTrunkHealthyDuringBlackout: true,
			},
			wantErrSubstr: "ordered post-blackout fault-onset",
		},
		{
			name: "interim disarm then uncommanded re-arm on direct-p4 blackout path fails permanently",
			opts: passiveSITLOptions{
				transientDisarmDuringBlackout: true,
			},
			requireDirectP4: true,
			wantErrSubstr:   "unexpectedly disarmed",
		},
		{
			name: "interim disarm then uncommanded re-arm on inferred-trunk-blackout path fails permanently",
			opts: passiveSITLOptions{
				disableBlackoutP4:             true,
				transientDisarmDuringBlackout: true,
			},
			requireDirectP4: false,
			wantErrSubstr:   "unexpectedly disarmed",
		},
		{
			name: "suppressed #46 MISSION_ITEM_REACHED telemetry fails 2D mission progress qualification",
			opts: passiveSITLOptions{
				suppressMissionItemReached: true,
			},
			wantErrSubstr: "waypoint 0 reached",
		},
		{
			name: "suppressed SurfaceBoat #3 #46(seq=0) while Rover #2 and SurfaceBoat #46(seq=1) still arrive fails qualification",
			opts: passiveSITLOptions{
				suppressBoatMissionItem0Reached: true,
			},
			physicsTimeout: 3500 * time.Millisecond,
			wantErrSubstr:  "without preceding #46(seq=0)",
		},
		{
			name: "corrupted Rover #2 standalone downloaded waypoint alt_m fails lossless round-trip qualification",
			opts: passiveSITLOptions{
				corruptRoverStandaloneDownloadAlt: true,
			},
			wantErrSubstr: "downloaded item[0]",
		},
		{
			name: "accepted #45 MISSION_CLEAR_ALL while Rover mission is Running fails denial qualification",
			opts: passiveSITLOptions{
				allowClearWhileMissionRunning: true,
			},
			wantErrSubstr: "mission_denied",
		},
		{
			name: "uncommanded auto-resume after SurfaceBoat active-run teleop takeover release fails qualification",
			opts: passiveSITLOptions{
				autoResumeAfterMissionTakeover: true,
			},
			wantErrSubstr: "paused",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			physTimeout := 1800 * time.Millisecond
			if tc.physicsTimeout > 0 {
				physTimeout = tc.physicsTimeout
			}
			baseURL := startInProcessBridgedStack(t, ctx, 3, tc.opts)
			_, err := sitldrift.QualifyHTTPStack(ctx, baseURL, sitldrift.QualifyOptions{
				StageTimeout:            6 * time.Second,
				PhysicsTimeout:          physTimeout,
				PollInterval:            25 * time.Millisecond,
				RequireDirectBlackoutP4: tc.requireDirectP4,
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("QualifyHTTPStack err = %v, want error containing %q", err, tc.wantErrSubstr)
			}
		})
	}

	// Positive control for inferred-trunk-blackout without interim disarm: confirms the inferred
	// negative case above fails specifically because of the interim disarm rather than P4 masking.
	t.Run("armed inferred-trunk-blackout without interim disarm succeeds when direct-p4 is not required", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		baseURL := startInProcessBridgedStack(t, ctx, 3, passiveSITLOptions{
			disableBlackoutP4: true,
		})
		rep, err := sitldrift.QualifyHTTPStack(ctx, baseURL, sitldrift.QualifyOptions{
			StageTimeout:            6 * time.Second,
			PhysicsTimeout:          2500 * time.Millisecond,
			PollInterval:            25 * time.Millisecond,
			RequireDirectBlackoutP4: false,
		})
		if err != nil {
			t.Fatalf("QualifyHTTPStack(inferred-trunk-blackout armed) failed: %v", err)
		}
		if rep.BoatBlackoutEvidence != sitldrift.BlackoutEvidenceInferredTrunkDrop {
			t.Fatalf("BoatBlackoutEvidence = %q, want %q", rep.BoatBlackoutEvidence, sitldrift.BlackoutEvidenceInferredTrunkDrop)
		}
	})

	// GraphQL-only single-poll transient disarm followed by armed P2 recovery (while WS events stay armed):
	// proves the GraphQL disarm failure is retained permanently across polls rather than treated as retryable.
	t.Run("single disarmed GraphQL sample during blackout fails permanently even when WS events stay armed", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		upstreamBaseURL := startInProcessBridgedStack(t, ctx, 3, passiveSITLOptions{})
		targetURL, err := url.Parse(upstreamBaseURL)
		if err != nil {
			t.Fatalf("url.Parse(%s): %v", upstreamBaseURL, err)
		}

		var (
			blackoutSent     atomic.Bool
			injectedGQLFalse atomic.Bool
		)
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(targetURL)
				pr.Out.Header.Set("Origin", upstreamBaseURL)
				pr.Out.Header.Del("Accept-Encoding")
				if pr.Out.Method == http.MethodPost && pr.Out.URL.Path == control.CommandFrontDoorPath && pr.Out.Body != nil {
					raw, rErr := io.ReadAll(pr.Out.Body)
					_ = pr.Out.Body.Close()
					if rErr == nil {
						if bytes.Contains(raw, []byte(control.ActionSITLCompanionBlackout)) {
							blackoutSent.Store(true)
						}
						pr.Out.Body = io.NopCloser(bytes.NewReader(raw))
						pr.Out.ContentLength = int64(len(raw))
					}
				}
			},
		}
		proxy.ModifyResponse = func(resp *http.Response) error {
			if !blackoutSent.Load() || injectedGQLFalse.Load() || resp.Request == nil || resp.Request.URL.Path != "/graph-gateway/graphql" {
				return nil
			}
			raw, rErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if rErr != nil {
				return rErr
			}
			var payload map[string]any
			if json.Unmarshal(raw, &payload) == nil {
				dataMap, _ := payload["data"].(map[string]any)
				entOuter, _ := dataMap["entity"].(map[string]any)
				entInner, _ := entOuter["entity"].(map[string]any)
				triplesList, _ := entInner["triples"].([]any)
				isBoat := false
				armedIdx := -1
				for idx, item := range triplesList {
					tr, _ := item.(map[string]any)
					if tr["predicate"] == uxsvocab.PredicateDomainKind && tr["object"] == uxsvocab.DomainSurfaceBoat {
						isBoat = true
					}
					if tr["predicate"] == uxsvocab.PredicateHealthArmed && tr["object"] == true {
						armedIdx = idx
					}
				}
				if isBoat && armedIdx >= 0 && injectedGQLFalse.CompareAndSwap(false, true) {
					if tr, ok := triplesList[armedIdx].(map[string]any); ok {
						tr["object"] = false
					}
					if rewritten, mErr := json.Marshal(payload); mErr == nil {
						raw = rewritten
					}
				}
			}
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			resp.ContentLength = int64(len(raw))
			resp.Header.Set("Content-Length", fmt.Sprintf("%d", len(raw)))
			return nil
		}
		srv := httptest.NewServer(proxy)
		defer srv.Close()

		_, qErr := sitldrift.QualifyHTTPStack(ctx, srv.URL, sitldrift.QualifyOptions{
			StageTimeout:            6 * time.Second,
			PhysicsTimeout:          2500 * time.Millisecond,
			PollInterval:            25 * time.Millisecond,
			RequireDirectBlackoutP4: true,
		})
		if !injectedGQLFalse.Load() {
			t.Fatal("reverse proxy never intercepted a post-blackout SurfaceBoat GraphQL armed=true response")
		}
		if qErr == nil || !strings.Contains(qErr.Error(), "unexpectedly disarmed in GraphQL ENTITY_STATES") {
			t.Fatalf("QualifyHTTPStack(transient GraphQL disarm) err = %v, want permanent GraphQL disarm error", qErr)
		}
	})
}

func makeBlackoutEvent(rev uint64, armed bool, authority string, trunkHealthy bool, kind string) mavlink.TransitionEvent {
	if kind == "" {
		kind = mavlink.EventKindHeartbeatEdge
	}
	return mavlink.TransitionEvent{
		SysID:          3,
		Kind:           kind,
		Armed:          armed,
		Authority:      authority,
		ObservationRev: rev,
		Flags: uxsvocab.HealthFlags{
			CompanionTrunkHealthy: trunkHealthy,
		},
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestOrderedBlackoutHistoryEvaluator(t *testing.T) {
	cases := []struct {
		name         string
		cutoffRev    uint64
		events       []mavlink.TransitionEvent
		wantKind     string
		wantComplete bool
		wantErr      bool
	}{
		{
			name:      "ordered direct-p4 followed by newer armed healthy P2 succeeds",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityMCUFailsafe, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantKind:     sitldrift.BlackoutEvidenceDirectP4,
			wantComplete: true,
		},
		{
			name:      "ordered inferred-trunk-blackout followed by newer armed healthy P2 succeeds",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantKind:     sitldrift.BlackoutEvidenceInferredTrunkDrop,
			wantComplete: true,
		},
		{
			name:      "late P4 at rev 13 after inferred recovery at rev 12 without subsequent P2 does not complete or claim direct-p4",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
				makeBlackoutEvent(13, true, uxsvocab.AuthorityMCUFailsafe, false, ""),
			},
			wantKind:     "",
			wantComplete: false,
		},
		{
			name:      "late trunk-unhealthy P2 at rev 13 after recovery at rev 12 clears recovery until healthy P2 returns",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
				makeBlackoutEvent(13, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
			},
			wantKind:     "",
			wantComplete: false,
		},
		{
			name:      "late P4 at rev 13 followed by newer armed healthy P2 recovery at rev 14 recovers as direct-p4",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
				makeBlackoutEvent(13, true, uxsvocab.AuthorityMCUFailsafe, false, ""),
				makeBlackoutEvent(14, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantKind:     sitldrift.BlackoutEvidenceDirectP4,
			wantComplete: true,
		},
		{
			name:      "stale P4 at rev 9 at-or-below cutoff 10 between rev 11 and rev 12 does not upgrade inferred recovery to direct-p4",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(9, true, uxsvocab.AuthorityMCUFailsafe, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantKind:     sitldrift.BlackoutEvidenceInferredTrunkDrop,
			wantComplete: true,
		},
		{
			name:      "out-of-order stale P4 above cutoff (rev 9 after rev 11 with cutoff 8) does not upgrade inferred recovery to direct-p4",
			cutoffRev: 8,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(9, true, uxsvocab.AuthorityMCUFailsafe, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantKind:     sitldrift.BlackoutEvidenceInferredTrunkDrop,
			wantComplete: true,
		},
		{
			name:      "fault at cutoff revision 10 followed by healthy P2 at 11 requires post-cutoff fault",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(10, true, uxsvocab.AuthorityMCUFailsafe, false, ""),
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantKind:     "",
			wantComplete: false,
		},
		{
			name:      "same-revision fault and healthy P2 requires recovery strictly after qualifying fault revision",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(11, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantKind:     "",
			wantComplete: false,
		},
		{
			name:      "disarmed direct-p4 followed by failsafe increment and armed P2 recovery fails permanently",
			cutoffRev: 112,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(113, false, uxsvocab.AuthorityMCUFailsafe, false, ""),
				makeBlackoutEvent(114, false, uxsvocab.AuthorityMCUFailsafe, false, mavlink.EventKindFailsafeIncrement),
				makeBlackoutEvent(118, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantErr: true,
		},
		{
			name:      "disarmed inferred-trunk-blackout followed by armed P2 recovery fails permanently",
			cutoffRev: 112,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(113, false, uxsvocab.AuthorityCompanionTeleop, false, ""),
				makeBlackoutEvent(118, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantErr: true,
		},
		{
			name:      "disarm after recovery within blackout window fails permanently",
			cutoffRev: 10,
			events: []mavlink.TransitionEvent{
				makeBlackoutEvent(11, true, uxsvocab.AuthorityMCUFailsafe, false, ""),
				makeBlackoutEvent(12, true, uxsvocab.AuthorityCompanionTeleop, true, ""),
				makeBlackoutEvent(13, false, uxsvocab.AuthorityCompanionTeleop, true, ""),
			},
			wantErr: true,
		},
	}

	var (
		reachedFatal    bool
		reachedDirect   bool
		reachedInferred bool
		reachedPending  bool
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotKind, gotComplete, err := sitldrift.EvaluateOrderedBlackoutHistory(tc.events, tc.cutoffRev)
			refKind, refComplete, refFatal := referenceBlackoutOracle(tc.events, tc.cutoffRev)
			if (err != nil) != refFatal || gotKind != refKind || gotComplete != refComplete {
				t.Fatalf(
					"EvaluateOrderedBlackoutHistory(%s) = (%q, %v, %v) disagreed with reference oracle (%q, %v, fatal=%v)",
					tc.name,
					gotKind,
					gotComplete,
					err,
					refKind,
					refComplete,
					refFatal,
				)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("EvaluateOrderedBlackoutHistory(%s) = (%q, %v, nil), want fatal disarm error", tc.name, gotKind, gotComplete)
				}
				reachedFatal = true
				return
			}
			if err != nil || gotKind != tc.wantKind || gotComplete != tc.wantComplete {
				t.Fatalf(
					"EvaluateOrderedBlackoutHistory(%s) = (%q, %v, %v), want (%q, %v, nil)",
					tc.name,
					gotKind,
					gotComplete,
					err,
					tc.wantKind,
					tc.wantComplete,
				)
			}
			switch {
			case !gotComplete:
				reachedPending = true
			case gotKind == sitldrift.BlackoutEvidenceDirectP4:
				reachedDirect = true
			case gotKind == sitldrift.BlackoutEvidenceInferredTrunkDrop:
				reachedInferred = true
			}
		})
	}
	if !reachedFatal || !reachedDirect || !reachedInferred || !reachedPending {
		t.Fatalf(
			"incomplete boundary reach across blackout history partitions: fatal=%v direct=%v inferred=%v pending=%v",
			reachedFatal,
			reachedDirect,
			reachedInferred,
			reachedPending,
		)
	}
}

func referenceBlackoutOracle(events []mavlink.TransitionEvent, cutoff uint64) (string, bool, bool) {
	// Independent two-stage reference model over filtered monotonic post-cutoff stream:
	// 1. Any post-cutoff event (!Armed && ObservationRev > cutoff) is a fatal disarm.
	// 2. Project strictly post-cutoff, monotonic-nondecreasing revisions into canonical observations.
	// 3. Walk canonical observations to locate the final state: complete iff currently recovered
	//    from a preceding fault window at strictly lower revision with no trailing fault or non-P2 state.
	var filtered []mavlink.TransitionEvent
	var highWater uint64
	for _, ev := range events {
		if ev.ObservationRev <= cutoff {
			continue
		}
		if !ev.Armed {
			return "", false, true
		}
		if ev.ObservationRev < highWater {
			continue
		}
		highWater = ev.ObservationRev
		filtered = append(filtered, ev)
	}

	type segment struct {
		hasP4   bool
		lastRev uint64
	}
	var (
		curFault *segment
		doneKind string
	)
	for _, ev := range filtered {
		p4 := ev.Authority == uxsvocab.AuthorityMCUFailsafe
		unhealthy := !ev.Flags.CompanionTrunkHealthy
		if p4 || unhealthy {
			if curFault == nil {
				curFault = &segment{}
				doneKind = ""
			}
			if p4 {
				curFault.hasP4 = true
			}
			curFault.lastRev = ev.ObservationRev
			continue
		}
		if curFault != nil {
			if ev.ObservationRev > curFault.lastRev && ev.Authority == uxsvocab.AuthorityCompanionTeleop {
				if curFault.hasP4 {
					doneKind = sitldrift.BlackoutEvidenceDirectP4
				} else {
					doneKind = sitldrift.BlackoutEvidenceInferredTrunkDrop
				}
				curFault = nil
			}
			continue
		}
		if doneKind != "" && ev.Authority != uxsvocab.AuthorityCompanionTeleop {
			doneKind = ""
		}
	}
	if doneKind == "" {
		return "", false, false
	}
	return doneKind, true, false
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func FuzzEvaluateOrderedBlackoutHistory(f *testing.F) {
	// Each 2-byte pair encodes one TransitionEvent:
	//   byte 0: ObservationRev (0..31)
	//   byte 1: bit0=Armed, bits1..2=Authority (0=P2, 1=P4, 2=autonomous, 3=crsf), bit3=TrunkHealthy
	f.Add(uint8(10), []byte{11, 0x03, 12, 0x09})           // direct-p4 -> armed healthy P2
	f.Add(uint8(10), []byte{11, 0x01, 12, 0x09})           // inferred -> armed healthy P2
	f.Add(uint8(10), []byte{11, 0x01, 12, 0x09, 13, 0x03}) // late P4 at 13 after recovery at 12
	f.Add(uint8(10), []byte{11, 0x01, 9, 0x03, 12, 0x09})  // stale P4 at 9
	f.Add(uint8(10), []byte{11, 0x02, 12, 0x09})           // disarmed P4 -> armed healthy P2
	f.Add(uint8(10), []byte{11, 0x00, 12, 0x09})           // disarmed unhealthy P2 -> armed healthy P2

	authorities := [4]string{
		uxsvocab.AuthorityCompanionTeleop,
		uxsvocab.AuthorityMCUFailsafe,
		uxsvocab.AuthorityCompanionAutonomous,
		uxsvocab.AuthorityDirectCRSFOverride,
	}

	var (
		sawFatal    bool
		sawDirect   bool
		sawInferred bool
		sawPending  bool
	)
	f.Fuzz(func(t *testing.T, cutoffRaw uint8, packed []byte) {
		cutoff := uint64(cutoffRaw & 0x1f)
		events := make([]mavlink.TransitionEvent, 0, len(packed)/2)
		for i := 0; i+1 < len(packed) && len(events) < 32; i += 2 {
			rev := uint64(packed[i] & 0x1f)
			flagsByte := packed[i+1]
			armed := (flagsByte & 0x01) != 0
			auth := authorities[(flagsByte>>1)&0x03]
			trunkHealthy := (flagsByte & 0x08) != 0
			events = append(events, makeBlackoutEvent(rev, armed, auth, trunkHealthy, ""))
		}

		gotKind, gotOK, gotErr := sitldrift.EvaluateOrderedBlackoutHistory(events, cutoff)
		wantKind, wantOK, wantFatal := referenceBlackoutOracle(events, cutoff)
		if (gotErr != nil) != wantFatal || gotKind != wantKind || gotOK != wantOK {
			t.Fatalf(
				"cutoff=%d events=%+v: got=(%q, %v, err=%v), want=(%q, %v, fatal=%v)",
				cutoff,
				events,
				gotKind,
				gotOK,
				gotErr,
				wantKind,
				wantOK,
				wantFatal,
			)
		}
		switch {
		case gotErr != nil:
			sawFatal = true
		case gotOK && gotKind == sitldrift.BlackoutEvidenceDirectP4:
			sawDirect = true
		case gotOK && gotKind == sitldrift.BlackoutEvidenceInferredTrunkDrop:
			sawInferred = true
		default:
			sawPending = true
		}
	})
	_ = sawFatal
	_ = sawDirect
	_ = sawInferred
	_ = sawPending
}

func extractWorkflowStepScript(t *testing.T, workflowText, stepID string) string {
	t.Helper()
	pattern := fmt.Sprintf(`(?ms)^\s*-\s+name:[^\n]+\n\s+id:\s*%s\b.*?\n(\s+)run:\s*\|\n(.*?)(?:^\s*-\s+name:|^  [a-z_-]+:|^[a-z_]+:|\z)`, regexp.QuoteMeta(stepID))
	re := regexp.MustCompile(pattern)
	m := re.FindStringSubmatch(workflowText)
	if len(m) != 3 {
		t.Fatalf("failed to extract run: script for step id %q", stepID)
	}
	indent := m[1] + "  "
	var lines []string
	for _, line := range strings.Split(m[2], "\n") {
		if strings.TrimSpace(line) == "" {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, strings.TrimPrefix(line, indent))
	}
	return strings.Join(lines, "\n")
}

func runWorkflowShellStep(t *testing.T, script string, env map[string]string) (exitCode int, outputs map[string]string, summary string) {
	t.Helper()
	tmp := t.TempDir()
	outFile := filepath.Join(tmp, "github_output.txt")
	sumFile := filepath.Join(tmp, "github_summary.md")
	if err := os.WriteFile(outFile, nil, 0o600); err != nil {
		t.Fatalf("WriteFile(outFile): %v", err)
	}
	if err := os.WriteFile(sumFile, nil, 0o600); err != nil {
		t.Fatalf("WriteFile(sumFile): %v", err)
	}

	cmd := exec.Command("/bin/sh", "-e", "-c", script) //nolint:noctx
	cmd.Dir = tmp
	cmdEnv := append(os.Environ(),
		"GITHUB_OUTPUT="+outFile,
		"GITHUB_STEP_SUMMARY="+sumFile,
	)
	for k, v := range env {
		cmdEnv = append(cmdEnv, k+"="+v)
	}
	cmd.Env = cmdEnv
	_, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if ok := errorAsExitError(err, &exitErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("exec shell step: %v", err)
		}
	}

	outputs = make(map[string]string)
	rawOut, _ := os.ReadFile(outFile)
	for _, line := range strings.Split(string(rawOut), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && k != "" {
			outputs[k] = v
		}
	}
	rawSum, _ := os.ReadFile(sumFile)
	return exitCode, outputs, string(rawSum)
}

func errorAsExitError(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	if ok {
		*target = ee
	}
	return ok
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestBBStackSITLDriftWorkflowContract(t *testing.T) {
	workflowPath := filepath.Join("..", "..", ".github", "workflows", "bbstack-sitl-drift.yml")
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", workflowPath, err)
	}
	text := string(raw)

	// 1. Trigger isolation: strictly schedule + workflow_dispatch, never pull_request, pull_request_target, or push.
	onSectionRe := regexp.MustCompile(`(?ms)^on:\n(.*?)^[a-z_]+:`)
	m := onSectionRe.FindStringSubmatch(text)
	if len(m) != 2 {
		t.Fatalf("failed to isolate top-level 'on:' trigger block in %s", workflowPath)
	}
	onBlock := m[1]
	for _, requiredTrigger := range []string{"schedule:", "cron:", "workflow_dispatch:"} {
		if !strings.Contains(onBlock, requiredTrigger) {
			t.Fatalf("workflow on: block missing %q:\n%s", requiredTrigger, onBlock)
		}
	}
	for _, forbiddenTrigger := range []string{"pull_request", "pull_request_target", "push:"} {
		if strings.Contains(onBlock, forbiddenTrigger) {
			t.Fatalf("workflow on: block contains forbidden trigger %q:\n%s", forbiddenTrigger, onBlock)
		}
	}

	requiredSnippets := []string{
		"contents: read",
		"issues: write",
		"fail-fast: false",
		"target: [pinned, main]",
		"repository: boxbotix/bbstack",
		"persist-credentials: false",
		"UpstreamBBStackCommit",
		"cargo build --release -p bbnav",
		"BBOPS_REQUIRE_LIVE_SITL=1",
		"TestLiveBBStackSITLContractQualification",
		"if: ${{ always() }}",
		"if: ${{ failure() }}",
		"needs: [qualify]",
		"<!-- bbops-sitl-drift-tracker -->",
	}
	for _, snippet := range requiredSnippets {
		if !strings.Contains(text, snippet) {
			t.Fatalf("workflow %s missing required contract snippet %q", workflowPath, snippet)
		}
	}
	for _, forbiddenSnippet := range []string{"BBSTACK_READ_TOKEN", "preflight-secret", "private boxbotix/bbstack"} {
		if strings.Contains(text, forbiddenSnippet) {
			t.Fatalf("workflow %s still contains obsolete snippet %q", workflowPath, forbiddenSnippet)
		}
	}

	// Verify permissions scoping: top-level and qualify job remain read-only (no issues: write);
	// only compare declares issues: write.
	qualifySplit := strings.SplitN(text, "\n  compare:\n", 2)
	if len(qualifySplit) != 2 {
		t.Fatalf("failed to split %s at compare job boundary", workflowPath)
	}
	if strings.Contains(qualifySplit[0], "issues: write") {
		t.Fatalf("workflow %s granted issues: write outside compare job", workflowPath)
	}
	if !strings.Contains(qualifySplit[1], "issues: write") {
		t.Fatalf("compare job in %s missing issues: write permission", workflowPath)
	}

	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "name:") {
			val := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "name:")), `"'`)
			if val == "CI" || val == "Required" || val == "Merge check" {
				t.Fatalf("workflow %s uses reserved merge-gate name %q", workflowPath, val)
			}
		}
	}

	swarmRaw, err := os.ReadFile(filepath.Join("..", "mocksitl", "swarm.go"))
	if err != nil {
		t.Fatalf("ReadFile(internal/mocksitl/swarm.go): %v", err)
	}
	pinRe := regexp.MustCompile(`(?m)^\s*UpstreamBBStackCommit\s*=\s*"([0-9a-f]{40})"$`)
	pinMatch := pinRe.FindStringSubmatch(string(swarmRaw))
	if len(pinMatch) != 2 || pinMatch[1] != mocksitl.UpstreamBBStackCommit {
		t.Fatalf("UpstreamBBStackCommit extraction = %v, want %q", pinMatch, mocksitl.UpstreamBBStackCommit)
	}

	// 2. Execute extracted leg-summary, compare-drift, and report-failure shell scripts across
	//    stage outcomes, missing/cancelled/skipped outputs, drift classifications, and REST issue upsert.
	legSummaryScript := extractWorkflowStepScript(t, text, "leg-summary")
	compareScript := extractWorkflowStepScript(t, text, "compare-drift")
	reportFailureScript := extractWorkflowStepScript(t, text, "report-failure")

	allSuccessLegEnv := func(target, bbstackSHA string) map[string]string {
		return map[string]string{
			"MATRIX_TARGET":            target,
			"PINNED_SHA":               mocksitl.UpstreamBBStackCommit,
			"BBOPS_SHA_OVERRIDE":       "1111111111111111111111111111111111111111",
			"BBSTACK_SHA_OVERRIDE":     bbstackSHA,
			"CHECKOUT_BBOPS_OUTCOME":   "success",
			"RESOLVE_OUTCOME":          "success",
			"CHECKOUT_BBSTACK_OUTCOME": "success",
			"SETUP_GO_OUTCOME":         "success",
			"RUST_OUTCOME":             "success",
			"BUILD_OUTCOME":            "success",
			"QUALIFY_OUTCOME":          "success",
		}
	}

	legCases := []struct {
		name       string
		target     string
		overrides  map[string]string
		wantResult string
		wantStage  string
	}{
		{
			name:   "checkout-bbops failure with skipped downstream steps records checkout-bbops",
			target: "main",
			overrides: map[string]string{
				"CHECKOUT_BBOPS_OUTCOME":   "failure",
				"RESOLVE_OUTCOME":          "skipped",
				"CHECKOUT_BBSTACK_OUTCOME": "skipped",
				"SETUP_GO_OUTCOME":         "skipped",
				"RUST_OUTCOME":             "skipped",
				"BUILD_OUTCOME":            "skipped",
				"QUALIFY_OUTCOME":          "skipped",
			},
			wantResult: "failure",
			wantStage:  "checkout-bbops",
		},
		{
			name:   "cancelled checkout-bbops with skipped downstream steps records cancelled result at checkout-bbops",
			target: "pinned",
			overrides: map[string]string{
				"CHECKOUT_BBOPS_OUTCOME":   "cancelled",
				"RESOLVE_OUTCOME":          "skipped",
				"CHECKOUT_BBSTACK_OUTCOME": "skipped",
				"SETUP_GO_OUTCOME":         "skipped",
				"RUST_OUTCOME":             "skipped",
				"BUILD_OUTCOME":            "skipped",
				"QUALIFY_OUTCOME":          "skipped",
			},
			wantResult: "cancelled",
			wantStage:  "checkout-bbops",
		},
		{
			name:   "missing checkout-bbops outcome fails closed as missing rather than success",
			target: "main",
			overrides: map[string]string{
				"CHECKOUT_BBOPS_OUTCOME": "",
			},
			wantResult: "missing",
			wantStage:  "checkout-bbops",
		},
		{
			name:   "resolve-ref failure with skipped downstream steps records resolve-ref",
			target: "pinned",
			overrides: map[string]string{
				"RESOLVE_OUTCOME":          "failure",
				"CHECKOUT_BBSTACK_OUTCOME": "skipped",
				"SETUP_GO_OUTCOME":         "skipped",
				"RUST_OUTCOME":             "skipped",
				"BUILD_OUTCOME":            "skipped",
				"QUALIFY_OUTCOME":          "skipped",
			},
			wantResult: "failure",
			wantStage:  "resolve-ref",
		},
		{
			name:   "skipped qualify-test without prior failure records skipped rather than explicit failure",
			target: "main",
			overrides: map[string]string{
				"QUALIFY_OUTCOME": "skipped",
			},
			wantResult: "skipped",
			wantStage:  "qualify-test",
		},
		{
			name:   "setup-go failure with skipped downstream steps records setup-go",
			target: "main",
			overrides: map[string]string{
				"SETUP_GO_OUTCOME": "failure",
				"RUST_OUTCOME":     "skipped",
				"BUILD_OUTCOME":    "skipped",
				"QUALIFY_OUTCOME":  "skipped",
			},
			wantResult: "failure",
			wantStage:  "setup-go",
		},
		{
			name:   "build failure with skipped qualify-test records build",
			target: "main",
			overrides: map[string]string{
				"BUILD_OUTCOME":   "failure",
				"QUALIFY_OUTCOME": "skipped",
			},
			wantResult: "failure",
			wantStage:  "build",
		},
		{
			name:   "qualify-test failure records qualify-test",
			target: "main",
			overrides: map[string]string{
				"QUALIFY_OUTCOME": "failure",
			},
			wantResult: "failure",
			wantStage:  "qualify-test",
		},
		{
			name:       "all stages success records success and none",
			target:     "pinned",
			overrides:  nil,
			wantResult: "success",
			wantStage:  "none",
		},
	}

	for _, lc := range legCases {
		env := allSuccessLegEnv(lc.target, "2222222222222222222222222222222222222222")
		for k, v := range lc.overrides {
			env[k] = v
		}
		code, out, sum := runWorkflowShellStep(t, legSummaryScript, env)
		if code != 0 || out["leg_result"] != lc.wantResult || out["failed_stage"] != lc.wantStage {
			t.Fatalf("%s: leg-summary = (code=%d, out=%v, sum=%s), want (%s, %s)", lc.name, code, out, sum, lc.wantResult, lc.wantStage)
		}
		if strings.Contains(strings.ToLower(sum), "upstream main drift") || strings.Contains(strings.ToLower(sum), "upstream-main-drift") {
			t.Fatalf("%s: per-leg summary must never guess cross-leg drift:\n%s", lc.name, sum)
		}
	}

	compareCases := []struct {
		name               string
		pinnedResult       string
		pinnedStage        string
		mainResult         string
		mainStage          string
		wantExitZero       bool
		wantClassification string
	}{
		{
			name:               "all-pass succeeds with no-drift",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "success",
			mainStage:          "none",
			wantExitZero:       true,
			wantClassification: "no-drift",
		},
		{
			name:               "pinned success + main qualify-test failure attributes upstream-main-drift",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "failure",
			mainStage:          "qualify-test",
			wantExitZero:       false,
			wantClassification: "upstream-main-drift",
		},
		{
			name:               "pinned success + main build failure retains main-build-failed without claiming upstream-main-drift",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "failure",
			mainStage:          "build",
			wantExitZero:       false,
			wantClassification: "main-build-failed",
		},
		{
			name:               "pinned build failure + main success retains pinned-build-failed",
			pinnedResult:       "failure",
			pinnedStage:        "build",
			mainResult:         "success",
			mainStage:          "none",
			wantExitZero:       false,
			wantClassification: "pinned-build-failed",
		},
		{
			name:               "pinned qualify-test failure + main success reports pinned-only-failed",
			pinnedResult:       "failure",
			pinnedStage:        "qualify-test",
			mainResult:         "success",
			mainStage:          "none",
			wantExitZero:       false,
			wantClassification: "pinned-only-failed",
		},
		{
			name:               "both legs failing qualify-test reports both-legs-failed",
			pinnedResult:       "failure",
			pinnedStage:        "qualify-test",
			mainResult:         "failure",
			mainStage:          "qualify-test",
			wantExitZero:       false,
			wantClassification: "both-legs-failed",
		},
		{
			name:               "both legs failing build reports both-legs-failed",
			pinnedResult:       "failure",
			pinnedStage:        "build",
			mainResult:         "failure",
			mainStage:          "build",
			wantExitZero:       false,
			wantClassification: "both-legs-failed",
		},
		{
			name:               "pinned success + main checkout-bbops failure reports neutral setup-failed",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "failure",
			mainStage:          "checkout-bbops",
			wantExitZero:       false,
			wantClassification: "setup-failed",
		},
		{
			name:               "pinned success + main checkout-bbstack failure reports neutral setup-failed",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "failure",
			mainStage:          "checkout-bbstack",
			wantExitZero:       false,
			wantClassification: "setup-failed",
		},
		{
			name:               "pinned success + main setup-go failure reports neutral setup-failed",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "failure",
			mainStage:          "setup-go",
			wantExitZero:       false,
			wantClassification: "setup-failed",
		},
		{
			name:               "pinned setup-go failure + main success reports neutral setup-failed",
			pinnedResult:       "failure",
			pinnedStage:        "setup-go",
			mainResult:         "success",
			mainStage:          "none",
			wantExitZero:       false,
			wantClassification: "setup-failed",
		},
		{
			name:               "both legs resolve-ref failure reports neutral setup-failed",
			pinnedResult:       "failure",
			pinnedStage:        "resolve-ref",
			mainResult:         "failure",
			mainStage:          "resolve-ref",
			wantExitZero:       false,
			wantClassification: "setup-failed",
		},
		{
			name:               "pinned success + missing main outputs reports neutral incomplete-evidence",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "",
			mainStage:          "",
			wantExitZero:       false,
			wantClassification: "incomplete-evidence",
		},
		{
			name:               "missing pinned outputs + main success reports neutral incomplete-evidence",
			pinnedResult:       "",
			pinnedStage:        "",
			mainResult:         "success",
			mainStage:          "none",
			wantExitZero:       false,
			wantClassification: "incomplete-evidence",
		},
		{
			name:               "missing pinned outputs + main qualify-test failure reports neutral incomplete-evidence",
			pinnedResult:       "",
			pinnedStage:        "",
			mainResult:         "failure",
			mainStage:          "qualify-test",
			wantExitZero:       false,
			wantClassification: "incomplete-evidence",
		},
		{
			name:               "pinned success + cancelled main leg reports neutral incomplete-evidence",
			pinnedResult:       "success",
			pinnedStage:        "none",
			mainResult:         "cancelled",
			mainStage:          "build",
			wantExitZero:       false,
			wantClassification: "incomplete-evidence",
		},
		{
			name:               "skipped pinned leg + main success reports neutral incomplete-evidence",
			pinnedResult:       "skipped",
			pinnedStage:        "qualify-test",
			mainResult:         "success",
			mainStage:          "none",
			wantExitZero:       false,
			wantClassification: "incomplete-evidence",
		},
	}

	for _, cc := range compareCases {
		code, out, sum := runWorkflowShellStep(t, compareScript, map[string]string{
			"PINNED_RESULT":      cc.pinnedResult,
			"PINNED_STAGE":       cc.pinnedStage,
			"PINNED_BBSTACK_SHA": mocksitl.UpstreamBBStackCommit,
			"UPSTREAM_PIN_SHA":   mocksitl.UpstreamBBStackCommit,
			"BBOPS_SHA":          "1111111111111111111111111111111111111111",
			"MAIN_RESULT":        cc.mainResult,
			"MAIN_STAGE":         cc.mainStage,
			"MAIN_BBSTACK_SHA":   "2222222222222222222222222222222222222222",
		})
		if (code == 0) != cc.wantExitZero || out["classification"] != cc.wantClassification || strings.TrimSpace(out["note"]) == "" {
			t.Fatalf(
				"%s: compare-drift = (code=%d, out=%v, sum=%s), want (exitZero=%v, classification=%s, non-empty note)",
				cc.name,
				code,
				out,
				sum,
				cc.wantExitZero,
				cc.wantClassification,
			)
		}
		if cc.wantClassification != "upstream-main-drift" && strings.Contains(sum, "`upstream-main-drift`") {
			t.Fatalf("%s: summary unexpectedly claimed upstream-main-drift:\n%s", cc.name, sum)
		}
	}

	// 3. Verify report-failure single-tracking-issue REST upsert across pagination, PR filtering,
	//    lowest-open-issue PATCH deduplication, JSON escaping, missing-token refusal, and HTTP 500 failure.
	testReportFailureStep(t, reportFailureScript)
}

func testReportFailureStep(t *testing.T, reportFailureScript string) {
	t.Helper()

	type issueWriteCall struct {
		method string
		path   string
		title  string
		body   string
		labels []string
	}

	var (
		mu         sync.Mutex
		pages      map[string][]map[string]any
		writes     []issueWriteCall
		getQueries []string
		forceErr   bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-gh-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		failNow := forceErr
		mu.Unlock()
		if failNow {
			http.Error(w, "upstream outage", http.StatusInternalServerError)
			return
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/boxbotix/bbops/issues":
			if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("per_page") != "100" {
				http.Error(w, "unexpected query: "+r.URL.RawQuery, http.StatusBadRequest)
				return
			}
			page := r.URL.Query().Get("page")
			mu.Lock()
			getQueries = append(getQueries, page)
			items := pages[page]
			mu.Unlock()
			if items == nil {
				items = []map[string]any{}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(items)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/boxbotix/bbops/issues":
			var payload struct {
				Title  string   `json:"title"`
				Body   string   `json:"body"`
				Labels []string `json:"labels"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			writes = append(writes, issueWriteCall{
				method: r.Method,
				path:   r.URL.Path,
				title:  payload.Title,
				body:   payload.Body,
				labels: payload.Labels,
			})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   301,
				"html_url": "https://github.com/boxbotix/bbops/issues/301",
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/repos/boxbotix/bbops/issues/"):
			var payload struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			numStr := strings.TrimPrefix(r.URL.Path, "/repos/boxbotix/bbops/issues/")
			mu.Lock()
			writes = append(writes, issueWriteCall{
				method: r.Method,
				path:   r.URL.Path,
				title:  payload.Title,
				body:   payload.Body,
			})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   195,
				"html_url": "https://github.com/boxbotix/bbops/issues/" + numStr,
			})
		default:
			http.Error(w, "unexpected route "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	specialNote := `Drift note with "quotes", ` + "`backticks`" + `, $UNEXPANDED_VAR, and \backslash`
	baseEnv := func() map[string]string {
		return map[string]string{
			"NO_PROXY":           "127.0.0.1,localhost",
			"no_proxy":           "127.0.0.1,localhost",
			"GH_TOKEN":           "test-gh-token",
			"GITHUB_API_URL":     srv.URL,
			"GITHUB_REPOSITORY":  "boxbotix/bbops",
			"GITHUB_SERVER_URL":  "https://github.com",
			"GITHUB_RUN_ID":      "987654321",
			"GITHUB_REF_NAME":    "main",
			"GITHUB_EVENT_NAME":  "schedule",
			"CLASSIFICATION":     "upstream-main-drift",
			"FAILURE_NOTE":       specialNote,
			"PINNED_RESULT":      "success",
			"PINNED_STAGE":       "none",
			"PINNED_BBSTACK_SHA": mocksitl.UpstreamBBStackCommit,
			"UPSTREAM_PIN_SHA":   mocksitl.UpstreamBBStackCommit,
			"BBOPS_SHA":          "1111111111111111111111111111111111111111",
			"MAIN_RESULT":        "failure",
			"MAIN_STAGE":         "qualify-test",
			"MAIN_BBSTACK_SHA":   "2222222222222222222222222222222222222222",
		}
	}

	// Case A: 100 items on page 1 (including null-body issue and an open PR mentioning the tracker marker!)
	// and 1 unrelated open issue on page 2 -> ignores PR, creates 1 new bug-labeled tracking issue.
	page1Create := make([]map[string]any, 0, 100)
	page1Create = append(page1Create,
		map[string]any{"number": 187, "body": "PR mentioning <!-- bbops-sitl-drift-tracker -->", "pull_request": map[string]any{"url": "https://api.github.com/pulls/187"}},
		map[string]any{"number": 100, "body": nil},
	)
	for i := 2; i < 100; i++ {
		page1Create = append(page1Create, map[string]any{"number": 400 + i, "body": "unrelated open issue"})
	}
	mu.Lock()
	pages = map[string][]map[string]any{
		"1": page1Create,
		"2": {{"number": 505, "body": "second-page unrelated open issue"}},
	}
	writes = nil
	getQueries = nil
	forceErr = false
	mu.Unlock()

	code, out, sum := runWorkflowShellStep(t, reportFailureScript, baseEnv())
	if code != 0 || out["tracking_action"] != "created" || out["tracking_issue_number"] != "301" {
		t.Fatalf("create case: code=%d out=%v sum=%s", code, out, sum)
	}
	mu.Lock()
	gotQueries := append([]string(nil), getQueries...)
	gotWrites := append([]issueWriteCall(nil), writes...)
	mu.Unlock()
	if strings.Join(gotQueries, ",") != "1,2" {
		t.Fatalf("create case queried pages %v, want [1 2]", gotQueries)
	}
	if len(gotWrites) != 1 || gotWrites[0].method != http.MethodPost || len(gotWrites[0].labels) != 1 || gotWrites[0].labels[0] != "bug" {
		t.Fatalf("create case writes = %+v, want single POST with bug label", gotWrites)
	}
	for _, wantSub := range []string{
		"<!-- bbops-sitl-drift-tracker -->",
		"https://github.com/boxbotix/bbops/actions/runs/987654321",
		"upstream-main-drift",
		mocksitl.UpstreamBBStackCommit,
		specialNote,
	} {
		if !strings.Contains(gotWrites[0].body, wantSub) {
			t.Fatalf("created tracking issue body missing %q:\n%s", wantSub, gotWrites[0].body)
		}
	}

	// Case B: Open tracking issues exist on page 1 (#210) and page 2 (#195) -> updates lowest open issue #195 via PATCH with 0 POSTs.
	page1Update := append([]map[string]any{}, page1Create[:99]...)
	page1Update = append(page1Update, map[string]any{"number": 210, "body": "<!-- bbops-sitl-drift-tracker -->\nolder duplicate"})
	mu.Lock()
	pages = map[string][]map[string]any{
		"1": page1Update,
		"2": {{"number": 195, "body": "<!-- bbops-sitl-drift-tracker -->\ncanonical tracker"}},
	}
	writes = nil
	getQueries = nil
	mu.Unlock()

	updEnv := baseEnv()
	updEnv["CLASSIFICATION"] = "both-legs-failed"
	code, out, sum = runWorkflowShellStep(t, reportFailureScript, updEnv)
	if code != 0 || out["tracking_action"] != "updated" || out["tracking_issue_number"] != "195" {
		t.Fatalf("update case: code=%d out=%v sum=%s", code, out, sum)
	}
	mu.Lock()
	gotWrites = append([]issueWriteCall(nil), writes...)
	mu.Unlock()
	if len(gotWrites) != 1 || gotWrites[0].method != http.MethodPatch || gotWrites[0].path != "/repos/boxbotix/bbops/issues/195" {
		t.Fatalf("update case writes = %+v, want single PATCH to issue 195", gotWrites)
	}
	if gotWrites[0].title != "ci(sitldrift): bbstack SITL contract-drift workflow failed (both-legs-failed)" {
		t.Fatalf("updated title = %q, want both-legs-failed classification", gotWrites[0].title)
	}

	// Case C: Missing GH_TOKEN fails closed without issuing HTTP writes.
	noTokenEnv := baseEnv()
	noTokenEnv["GH_TOKEN"] = ""
	mu.Lock()
	writes = nil
	mu.Unlock()
	if badCode, _, _ := runWorkflowShellStep(t, reportFailureScript, noTokenEnv); badCode == 0 {
		t.Fatal("missing GH_TOKEN unexpectedly succeeded")
	}

	// Case D: GitHub Issues API HTTP 500 fails closed.
	mu.Lock()
	forceErr = true
	mu.Unlock()
	if errCode, _, _ := runWorkflowShellStep(t, reportFailureScript, baseEnv()); errCode == 0 {
		t.Fatal("HTTP 500 from Issues API unexpectedly succeeded")
	}

	// Case E: > 20 full pages (2000+ open items) fails closed rather than silently opening a duplicate issue.
	overflowPages := make(map[string][]map[string]any, 21)
	for p := 1; p <= 21; p++ {
		overflowPages[fmt.Sprintf("%d", p)] = page1Create
	}
	mu.Lock()
	forceErr = false
	pages = overflowPages
	writes = nil
	mu.Unlock()
	if overCode, _, _ := runWorkflowShellStep(t, reportFailureScript, baseEnv()); overCode == 0 {
		t.Fatal(">20-page overflow unexpectedly succeeded")
	}
	mu.Lock()
	overflowWrites := len(writes)
	mu.Unlock()
	if overflowWrites != 0 {
		t.Fatalf(">20-page overflow issued %d writes, want 0", overflowWrites)
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestQualifyToleratesUnsignedRepeatCommandAckSeqWrapCollision(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	baseURL := startInProcessBridgedStack(t, ctx, 3, passiveSITLOptions{
		forceRepeatAckSeqCollision: true,
	})
	report, err := sitldrift.QualifyHTTPStack(ctx, baseURL, sitldrift.QualifyOptions{
		StageTimeout:   10 * time.Second,
		PhysicsTimeout: 6 * time.Second,
		PollInterval:   25 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("QualifyHTTPStack failed under >=256-packet unsigned #77 seq wrap collision: %v", err)
	}
	if !report.RoverMissionQualified || !report.SurfaceBoatMissionQualified {
		t.Fatalf("mission qualification flags = (rover=%v, boat=%v), want both true", report.RoverMissionQualified, report.SurfaceBoatMissionQualified)
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestDemoSITLScriptPinVerification(t *testing.T) {
	realScriptPath := filepath.Join("..", "..", "scripts", "demo-sitl.sh")
	scriptBytes, err := os.ReadFile(realScriptPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", realScriptPath, err)
	}

	// 1. Missing BBSTACK_DIR against real repository script names current UpstreamBBStackCommit (never stale 327a2f15).
	missingCmd := exec.Command("/bin/sh", realScriptPath) //nolint:noctx
	missingCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	missingOut, missingErr := missingCmd.CombinedOutput()
	if missingErr == nil {
		t.Fatalf("demo-sitl.sh without BBSTACK_DIR unexpectedly succeeded: %s", string(missingOut))
	}
	if !strings.Contains(string(missingOut), mocksitl.UpstreamBBStackCommit) {
		t.Fatalf("missing-BBSTACK_DIR message = %q, want current pin %q", string(missingOut), mocksitl.UpstreamBBStackCommit)
	}
	if strings.Contains(string(missingOut), "327a2f15") {
		t.Fatalf("missing-BBSTACK_DIR message still names stale 327a2f15 pin: %s", string(missingOut))
	}

	// Build a hermetic repo copy + fake cargo binary + real 2-commit git repository to verify exact match,
	// mismatched HEAD warning, unresolvable HEAD warning, and malformed swarm.go fail-closed behavior.
	tmpRoot := t.TempDir()
	fakeBinDir := filepath.Join(tmpRoot, "bin")
	if err := os.MkdirAll(fakeBinDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(fakeBinDir): %v", err)
	}
	cargoMarker := filepath.Join(tmpRoot, "cargo-invoked.txt")
	fakeCargoPath := filepath.Join(fakeBinDir, "cargo")
	fakeCargoScript := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"" + cargoMarker + "\"\nexit 42\n"
	if err := os.WriteFile(fakeCargoPath, []byte(fakeCargoScript), 0o755); err != nil {
		t.Fatalf("WriteFile(fakeCargo): %v", err)
	}

	bbstackRepo := filepath.Join(tmpRoot, "bbstack")
	if err := os.MkdirAll(bbstackRepo, 0o755); err != nil {
		t.Fatalf("MkdirAll(bbstackRepo): %v", err)
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		c := exec.Command("git", args...) //nolint:noctx
		c.Dir = dir
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, gErr := c.CombinedOutput()
		if gErr != nil {
			t.Fatalf("git %v: %v\n%s", args, gErr, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit(bbstackRepo, "init")
	runGit(bbstackRepo, "commit", "--allow-empty", "-m", "pinned baseline")
	pinnedCommit := runGit(bbstackRepo, "rev-parse", "--verify", "HEAD")
	runGit(bbstackRepo, "commit", "--allow-empty", "-m", "newer commit")
	newerCommit := runGit(bbstackRepo, "rev-parse", "--verify", "HEAD")

	copyRepoRoot := filepath.Join(tmpRoot, "bbops-copy")
	if err := os.MkdirAll(filepath.Join(copyRepoRoot, "scripts"), 0o755); err != nil {
		t.Fatalf("MkdirAll(scripts): %v", err)
	}
	if err := os.MkdirAll(filepath.Join(copyRepoRoot, "internal", "mocksitl"), 0o755); err != nil {
		t.Fatalf("MkdirAll(internal/mocksitl): %v", err)
	}
	copiedScript := filepath.Join(copyRepoRoot, "scripts", "demo-sitl.sh")
	if err := os.WriteFile(copiedScript, scriptBytes, 0o755); err != nil {
		t.Fatalf("WriteFile(copiedScript): %v", err)
	}
	copiedSwarmGo := filepath.Join(copyRepoRoot, "internal", "mocksitl", "swarm.go")
	writePinnedSwarm := func(pin string) {
		t.Helper()
		content := fmt.Sprintf("package mocksitl\nconst (\n\tUpstreamBBStackCommit = %q\n)\n", pin)
		if err := os.WriteFile(copiedSwarmGo, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile(copiedSwarmGo): %v", err)
		}
	}
	writePinnedSwarm(pinnedCommit)

	invokeDemoSITL := func(bbstackDir string) (int, string, bool) {
		t.Helper()
		_ = os.Remove(cargoMarker)
		c := exec.Command("/bin/sh", copiedScript) //nolint:noctx
		c.Dir = copyRepoRoot
		c.Env = []string{
			"PATH=" + fakeBinDir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"HOME=" + tmpRoot,
			"BBSTACK_DIR=" + bbstackDir,
		}
		out, cErr := c.CombinedOutput()
		code := 0
		if cErr != nil {
			var ee *exec.ExitError
			if errorAsExitError(cErr, &ee) {
				code = ee.ExitCode()
			} else {
				t.Fatalf("exec demo-sitl.sh: %v", cErr)
			}
		}
		_, statErr := os.Stat(cargoMarker)
		return code, string(out), statErr == nil
	}

	// 2. Mismatched checkout HEAD warns naming both newerCommit and pinnedCommit and continues into cargo build.
	code, outText, cargoRan := invokeDemoSITL(bbstackRepo)
	if code != 42 || !cargoRan {
		t.Fatalf("mismatch HEAD run = (code=%d, cargoRan=%v, out=%q), want (42, true)", code, cargoRan, outText)
	}
	if !strings.Contains(outText, "warning:") || !strings.Contains(outText, newerCommit) || !strings.Contains(outText, pinnedCommit) {
		t.Fatalf("mismatch HEAD output missing warning with both revisions (%s vs %s): %q", newerCommit, pinnedCommit, outText)
	}

	// 3. Matching checkout HEAD emits zero warnings and continues into cargo build.
	runGit(bbstackRepo, "checkout", "--quiet", pinnedCommit)
	code, outText, cargoRan = invokeDemoSITL(bbstackRepo)
	if code != 42 || !cargoRan {
		t.Fatalf("matching HEAD run = (code=%d, cargoRan=%v, out=%q), want (42, true)", code, cargoRan, outText)
	}
	if strings.Contains(strings.ToLower(outText), "warning") {
		t.Fatalf("matching HEAD unexpectedly emitted warning: %q", outText)
	}

	// 4. Non-git BBSTACK_DIR warns naming pinnedCommit and continues into cargo build.
	nonGitDir := filepath.Join(tmpRoot, "plain-bbstack-dir")
	if err := os.MkdirAll(nonGitDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(nonGitDir): %v", err)
	}
	code, outText, cargoRan = invokeDemoSITL(nonGitDir)
	if code != 42 || !cargoRan {
		t.Fatalf("non-git dir run = (code=%d, cargoRan=%v, out=%q), want (42, true)", code, cargoRan, outText)
	}
	if !strings.Contains(outText, "warning:") || !strings.Contains(outText, pinnedCommit) {
		t.Fatalf("non-git dir output missing warning naming %s: %q", pinnedCommit, outText)
	}

	// 5. Malformed UpstreamBBStackCommit fails closed before running cargo.
	writePinnedSwarm("not-a-40-char-sha")
	code, outText, cargoRan = invokeDemoSITL(bbstackRepo)
	if code == 0 || code == 42 || cargoRan {
		t.Fatalf("malformed UpstreamBBStackCommit = (code=%d, cargoRan=%v, out=%q), want fail-closed before cargo", code, cargoRan, outText)
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestOrderedMissionItemReachedAndExactIntEvaluators(t *testing.T) {
	// 1. HasExactInt rejects nil maps, missing predicates, nil values, strings, booleans, NaN/Inf, and fractional floats
	//    (never treating absent uxs.mission.reachedseq as 0).
	if sitldrift.HasExactInt(nil, uxsvocab.PredicateMissionReachedSeq, 0) {
		t.Fatal("HasExactInt(nil, ..., 0) = true, want false")
	}
	if sitldrift.HasExactInt(map[string]any{}, uxsvocab.PredicateMissionReachedSeq, 0) {
		t.Fatal("HasExactInt(empty, reachedseq, 0) = true, want false")
	}
	for _, bad := range []any{nil, "0", true, 0.5, math.NaN(), math.Inf(1)} {
		if sitldrift.HasExactInt(map[string]any{uxsvocab.PredicateMissionReachedSeq: bad}, uxsvocab.PredicateMissionReachedSeq, 0) {
			t.Fatalf("HasExactInt(%v, 0) = true, want false", bad)
		}
	}
	for _, exactZero := range []any{float64(0), int(0), int64(0)} {
		if !sitldrift.HasExactInt(map[string]any{uxsvocab.PredicateMissionReachedSeq: exactZero}, uxsvocab.PredicateMissionReachedSeq, 0) {
			t.Fatalf("HasExactInt(%T(%v), 0) = false, want true", exactZero, exactZero)
		}
	}

	// 2. EvaluateOrderedMissionItemReached requires #46(seq=0) strictly prior to #46(seq=1).
	mkReached := func(seq int) mavlink.TransitionEvent {
		return mavlink.TransitionEvent{
			Kind:    mavlink.EventKindMissionItemReached,
			Mission: &mavlink.MissionEvent{ReachedSeq: seq},
		}
	}
	if s0, s01, err := sitldrift.EvaluateOrderedMissionItemReached(nil); err != nil || s0 || s01 {
		t.Fatalf("empty EvaluateOrderedMissionItemReached = (%v, %v, %v), want (false, false, nil)", s0, s01, err)
	}
	if s0, s01, err := sitldrift.EvaluateOrderedMissionItemReached([]mavlink.TransitionEvent{mkReached(0)}); err != nil || !s0 || s01 {
		t.Fatalf("seq=0 only = (%v, %v, %v), want (true, false, nil)", s0, s01, err)
	}
	if s0, s01, err := sitldrift.EvaluateOrderedMissionItemReached([]mavlink.TransitionEvent{mkReached(0), mkReached(1)}); err != nil || !s0 || !s01 {
		t.Fatalf("seq=0->1 = (%v, %v, %v), want (true, true, nil)", s0, s01, err)
	}
	if _, _, err := sitldrift.EvaluateOrderedMissionItemReached([]mavlink.TransitionEvent{mkReached(1)}); err == nil || !strings.Contains(err.Error(), "without preceding #46(seq=0)") {
		t.Fatalf("seq=1 without seq=0 err = %v, want missing preceding #46(seq=0) error", err)
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestLiveBBStackSITLContractQualification(t *testing.T) {
	cfg, required, configured, err := sitldrift.ResolveLiveEnvConfig(os.Getenv)
	if err != nil {
		t.Fatalf("live SITL qualification configuration failed: %v", err)
	}
	if !configured {
		if required {
			t.Fatal("BBOPS_REQUIRE_LIVE_SITL is set without BBNAV_BIN/BBOPS_BIN/BRIDGE_BIN")
		}
		t.Skip("live bbnav sitl not configured (set BBNAV_BIN, BBOPS_BIN, BRIDGE_BIN, and optional BBOPS_REQUIRE_LIVE_SITL=1; runs in .github/workflows/bbstack-sitl-drift.yml)")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	report, err := sitldrift.RunSubprocessQualification(ctx, cfg)
	if err != nil {
		t.Fatalf("live bbnav sitl closed-loop contract qualification failed (target=%q commit=%q): %v", cfg.BBStackTarget, cfg.BBStackCommit, err)
	}
	t.Logf(
		"live bbnav sitl qualified (target=%q commit=%q): quad_peak_vel=%v quad_rest=%.3fm/s quad_clamp=%v rover_peak=%.3fm/s rover_mission=%v boat_drift=%v boat_failsafes=%d->%d (%s) boat_mission=%v",
		cfg.BBStackTarget,
		cfg.BBStackCommit,
		report.QuadPeakVelNED,
		report.QuadRestSpeedMPS,
		report.QuadDeadmanClampObserved,
		report.RoverPeakSpeedMPS,
		report.RoverMissionQualified,
		report.BoatDriftVelNED,
		report.BoatPreBlackoutFailsafe,
		report.BoatBlackoutFailsafe,
		report.BoatBlackoutEvidence,
		report.SurfaceBoatMissionQualified,
	)
}
