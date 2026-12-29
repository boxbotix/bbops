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
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/sitldrift"
)

const testHelperRoleEnv = "BBOPS_SITLDRIFT_TEST_ROLE"

type passiveSITLOptions struct {
	disableBlackoutP4                bool
	keepTrunkHealthyDuringBlackout   bool
	disableBlackoutFailsafeIncrement bool
	disableDeadmanClamp              bool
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
		stateMu     sync.Mutex
		learnedPeer *net.UDPAddr
		ackSeq      uint8
		stopCh      = make(chan struct{})
		wg          sync.WaitGroup
		closeOnce   sync.Once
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
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestFaultAndDeadmanTransitionNegativeHistories(t *testing.T) {
	cases := []struct {
		name            string
		opts            passiveSITLOptions
		requireDirectP4 bool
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
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			baseURL := startInProcessBridgedStack(t, ctx, 3, tc.opts)
			_, err := sitldrift.QualifyHTTPStack(ctx, baseURL, sitldrift.QualifyOptions{
				StageTimeout:            6 * time.Second,
				PhysicsTimeout:          1800 * time.Millisecond,
				PollInterval:            25 * time.Millisecond,
				RequireDirectBlackoutP4: tc.requireDirectP4,
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSubstr) {
				t.Fatalf("QualifyHTTPStack err = %v, want error containing %q", err, tc.wantErrSubstr)
			}
		})
	}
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
		"fail-fast: false",
		"target: [pinned, main]",
		"BBSTACK_TOKEN_PRESENT: ${{ secrets.BBSTACK_READ_TOKEN != '' && '1' || '0' }}",
		"Missing repository secret BBSTACK_READ_TOKEN",
		"repository: boxbotix/bbstack",
		"token: ${{ secrets.BBSTACK_READ_TOKEN }}",
		"persist-credentials: false",
		"UpstreamBBStackCommit",
		"cargo build --release -p bbnav",
		"BBOPS_REQUIRE_LIVE_SITL=1",
		"TestLiveBBStackSITLContractQualification",
		"if: ${{ always() }}",
		"needs: [qualify]",
	}
	for _, snippet := range requiredSnippets {
		if !strings.Contains(text, snippet) {
			t.Fatalf("workflow %s missing required contract snippet %q", workflowPath, snippet)
		}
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

	// 2. Execute extracted leg-summary and compare-drift shell scripts across:
	//    (a) both-fail (qualify-test failing on both legs -> neither leg nor comparison claims upstream-only drift),
	//    (b) main-only failure (pinned=success, main=failure -> comparison reports upstream-main-drift),
	//    (c) build failure (if: always() leg-summary runs when build fails and qualify-test is skipped, both for
	//        both-fail build errors and main-only build errors),
	//    (d) all-pass (pinned=success, main=success -> exit 0, no-drift).
	legSummaryScript := extractWorkflowStepScript(t, text, "leg-summary")
	compareScript := extractWorkflowStepScript(t, text, "compare-drift")

	// (a) Build failure on a leg (qualify-test skipped): leg-summary records failed_stage=build without guessing drift.
	legBuildCode, legBuildOut, legBuildSum := runWorkflowShellStep(t, legSummaryScript, map[string]string{
		"MATRIX_TARGET":            "main",
		"PINNED_SHA":               mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA_OVERRIDE":       "1111111111111111111111111111111111111111",
		"BBSTACK_SHA_OVERRIDE":     "2222222222222222222222222222222222222222",
		"PREFLIGHT_OUTCOME":        "success",
		"RESOLVE_OUTCOME":          "success",
		"CHECKOUT_BBSTACK_OUTCOME": "success",
		"SETUP_GO_OUTCOME":         "success",
		"RUST_OUTCOME":             "success",
		"BUILD_OUTCOME":            "failure",
		"QUALIFY_OUTCOME":          "skipped",
	})
	if legBuildCode != 0 || legBuildOut["leg_result"] != "failure" || legBuildOut["failed_stage"] != "build" {
		t.Fatalf("build-failure leg-summary = (code=%d, out=%v, sum=%s)", legBuildCode, legBuildOut, legBuildSum)
	}
	if !strings.Contains(legBuildSum, "`build`") || strings.Contains(strings.ToLower(legBuildSum), "upstream main drift") {
		t.Fatalf("per-leg build failure summary guessed cross-leg drift or omitted stage:\n%s", legBuildSum)
	}

	// (b) Both-fail at qualify-test: comparison exits 1 with both-legs-failed and NEVER claims upstream-main-drift.
	_, pinnedFailOut, pinnedFailSum := runWorkflowShellStep(t, legSummaryScript, map[string]string{
		"MATRIX_TARGET":            "pinned",
		"PINNED_SHA":               mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA_OVERRIDE":       "1111111111111111111111111111111111111111",
		"BBSTACK_SHA_OVERRIDE":     mocksitl.UpstreamBBStackCommit,
		"PREFLIGHT_OUTCOME":        "success",
		"RESOLVE_OUTCOME":          "success",
		"CHECKOUT_BBSTACK_OUTCOME": "success",
		"SETUP_GO_OUTCOME":         "success",
		"RUST_OUTCOME":             "success",
		"BUILD_OUTCOME":            "success",
		"QUALIFY_OUTCOME":          "failure",
	})
	_, mainFailOut, mainFailSum := runWorkflowShellStep(t, legSummaryScript, map[string]string{
		"MATRIX_TARGET":            "main",
		"PINNED_SHA":               mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA_OVERRIDE":       "1111111111111111111111111111111111111111",
		"BBSTACK_SHA_OVERRIDE":     "2222222222222222222222222222222222222222",
		"PREFLIGHT_OUTCOME":        "success",
		"RESOLVE_OUTCOME":          "success",
		"CHECKOUT_BBSTACK_OUTCOME": "success",
		"SETUP_GO_OUTCOME":         "success",
		"RUST_OUTCOME":             "success",
		"BUILD_OUTCOME":            "success",
		"QUALIFY_OUTCOME":          "failure",
	})
	if strings.Contains(strings.ToLower(pinnedFailSum), "upstream main drift") || strings.Contains(strings.ToLower(mainFailSum), "upstream main drift") {
		t.Fatalf("per-leg failure summaries must not guess cross-leg cause:\npinned=%s\nmain=%s", pinnedFailSum, mainFailSum)
	}

	bothFailCode, bothFailOut, bothFailSum := runWorkflowShellStep(t, compareScript, map[string]string{
		"PINNED_RESULT":      pinnedFailOut["leg_result"],
		"PINNED_STAGE":       pinnedFailOut["failed_stage"],
		"PINNED_BBSTACK_SHA": pinnedFailOut["bbstack_sha"],
		"UPSTREAM_PIN_SHA":   mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA":          "1111111111111111111111111111111111111111",
		"MAIN_RESULT":        mainFailOut["leg_result"],
		"MAIN_STAGE":         mainFailOut["failed_stage"],
		"MAIN_BBSTACK_SHA":   mainFailOut["bbstack_sha"],
	})
	if bothFailCode == 0 || bothFailOut["classification"] != "both-legs-failed" || strings.Contains(bothFailSum, "`upstream-main-drift`") {
		t.Fatalf("both-fail compare = (code=%d, out=%v, sum=%s), want exit!=0 both-legs-failed without upstream-main-drift", bothFailCode, bothFailOut, bothFailSum)
	}

	// (c) Both-fail at build: comparison exits 1 with both-legs-failed naming build stage.
	bothBuildCode, bothBuildOut, bothBuildSum := runWorkflowShellStep(t, compareScript, map[string]string{
		"PINNED_RESULT":      "failure",
		"PINNED_STAGE":       "build",
		"PINNED_BBSTACK_SHA": mocksitl.UpstreamBBStackCommit,
		"UPSTREAM_PIN_SHA":   mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA":          "1111111111111111111111111111111111111111",
		"MAIN_RESULT":        legBuildOut["leg_result"],
		"MAIN_STAGE":         legBuildOut["failed_stage"],
		"MAIN_BBSTACK_SHA":   legBuildOut["bbstack_sha"],
	})
	if bothBuildCode == 0 || bothBuildOut["classification"] != "both-legs-failed" || !strings.Contains(bothBuildSum, "`build`") {
		t.Fatalf("both-build-fail compare = (code=%d, out=%v, sum=%s)", bothBuildCode, bothBuildOut, bothBuildSum)
	}

	// (d) Main-only failure (pinned=success, main=failure): comparison exits 1 and attributes upstream-main-drift.
	_, pinnedPassOut, _ := runWorkflowShellStep(t, legSummaryScript, map[string]string{
		"MATRIX_TARGET":            "pinned",
		"PINNED_SHA":               mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA_OVERRIDE":       "1111111111111111111111111111111111111111",
		"BBSTACK_SHA_OVERRIDE":     mocksitl.UpstreamBBStackCommit,
		"PREFLIGHT_OUTCOME":        "success",
		"RESOLVE_OUTCOME":          "success",
		"CHECKOUT_BBSTACK_OUTCOME": "success",
		"SETUP_GO_OUTCOME":         "success",
		"RUST_OUTCOME":             "success",
		"BUILD_OUTCOME":            "success",
		"QUALIFY_OUTCOME":          "success",
	})
	driftCode, driftOut, driftSum := runWorkflowShellStep(t, compareScript, map[string]string{
		"PINNED_RESULT":      pinnedPassOut["leg_result"],
		"PINNED_STAGE":       pinnedPassOut["failed_stage"],
		"PINNED_BBSTACK_SHA": pinnedPassOut["bbstack_sha"],
		"UPSTREAM_PIN_SHA":   mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA":          "1111111111111111111111111111111111111111",
		"MAIN_RESULT":        mainFailOut["leg_result"],
		"MAIN_STAGE":         mainFailOut["failed_stage"],
		"MAIN_BBSTACK_SHA":   mainFailOut["bbstack_sha"],
	})
	if driftCode == 0 || driftOut["classification"] != "upstream-main-drift" || !strings.Contains(driftSum, "`upstream-main-drift`") {
		t.Fatalf("main-only-fail compare = (code=%d, out=%v, sum=%s), want exit!=0 upstream-main-drift", driftCode, driftOut, driftSum)
	}

	// (e) All-pass: comparison exits 0 with no-drift.
	passCode, passOut, passSum := runWorkflowShellStep(t, compareScript, map[string]string{
		"PINNED_RESULT":      "success",
		"PINNED_STAGE":       "none",
		"PINNED_BBSTACK_SHA": mocksitl.UpstreamBBStackCommit,
		"UPSTREAM_PIN_SHA":   mocksitl.UpstreamBBStackCommit,
		"BBOPS_SHA":          "1111111111111111111111111111111111111111",
		"MAIN_RESULT":        "success",
		"MAIN_STAGE":         "none",
		"MAIN_BBSTACK_SHA":   "2222222222222222222222222222222222222222",
	})
	if passCode != 0 || passOut["classification"] != "no-drift" || !strings.Contains(passSum, "`no-drift`") {
		t.Fatalf("all-pass compare = (code=%d, out=%v, sum=%s), want exit 0 no-drift", passCode, passOut, passSum)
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
		"live bbnav sitl qualified (target=%q commit=%q): quad_peak_vel=%v quad_rest=%.3fm/s quad_clamp=%v rover_peak=%.3fm/s boat_drift=%v boat_failsafes=%d->%d (%s)",
		cfg.BBStackTarget,
		cfg.BBStackCommit,
		report.QuadPeakVelNED,
		report.QuadRestSpeedMPS,
		report.QuadDeadmanClampObserved,
		report.RoverPeakSpeedMPS,
		report.BoatDriftVelNED,
		report.BoatPreBlackoutFailsafe,
		report.BoatBlackoutFailsafe,
		report.BoatBlackoutEvidence,
	)
}
