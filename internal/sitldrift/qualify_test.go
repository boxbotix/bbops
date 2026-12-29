// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package sitldrift_test

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/sitldrift"
)

const testHelperRoleEnv = "BBOPS_SITLDRIFT_TEST_ROLE"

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
	cleanup, err := startPassiveMockSITL(ctx, *mavUDP, 3)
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

// startPassiveMockSITL wraps internal/mocksitl.Swarm behind one passive UDP listener matching
// boxbotix/bbstack bbnav sitl: zero packets are emitted until a valid inbound MAVLink v2 frame
// discovers the GCS/bridge peer address, after which all vehicle telemetry and #76/#77/#84 C2
// multiplex through that single passive UDP socket.
func startPassiveMockSITL(ctx context.Context, listenAddr string, vehicles int) (func(), error) {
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
	for i := 0; i < vehicles; i++ {
		ned := [3]float64{float64(i) * 15.0, float64(i) * -10.0, 0}
		if domains[i%len(domains)] == mavcodec.DomainQuadcopter {
			ned[2] = -25.0
		}
		nedCopy := ned
		peers = append(peers, mocksitl.PeerSpec{
			SysID:    uint8(i + 1),
			Domain:   domains[i%len(domains)],
			LinkTier: mavcodec.LinkTierSITLLocal,
			Mode:     mavcodec.ModeDisarmed,
			NED:      &nedCopy,
		})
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
		peerMu      sync.Mutex
		learnedPeer *net.UDPAddr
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
			peerMu.Lock()
			learnedPeer = src
			peerMu.Unlock()

			switch msg := frame.Message.(type) {
			case mavcodec.CommandLong:
				if msg.TargetSystem == 0 {
					for _, dst := range swarmPeers {
						_, _ = internalConn.WriteToUDP(buf[:n], dst)
					}
				} else if dst := swarmPeers[msg.TargetSystem]; dst != nil {
					_, _ = internalConn.WriteToUDP(buf[:n], dst)
				}
			case mavcodec.SetPositionTargetLocalNED:
				if msg.TargetSystem == 0 {
					for _, dst := range swarmPeers {
						_, _ = internalConn.WriteToUDP(buf[:n], dst)
					}
				} else if dst := swarmPeers[msg.TargetSystem]; dst != nil {
					_, _ = internalConn.WriteToUDP(buf[:n], dst)
				}
			default:
				for _, dst := range swarmPeers {
					_, _ = internalConn.WriteToUDP(buf[:n], dst)
				}
			}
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
			peerMu.Lock()
			dst := learnedPeer
			peerMu.Unlock()
			if dst == nil {
				continue
			}
			_, _ = passiveConn.WriteToUDP(buf[:n], dst)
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

	// Default verify mode (neither BBOPS_REQUIRE_LIVE_SITL nor BBNAV_BIN set) reports unconfigured with nil error.
	cfg, required, configured, err := sitldrift.ResolveLiveEnvConfig(func(string) string { return "" })
	if err != nil || required || configured || cfg.BBNavBin != "" {
		t.Fatalf("empty env = (cfg=%+v, required=%v, configured=%v, err=%v), want unconfigured nil error", cfg, required, configured, err)
	}

	// Invalid BBOPS_REQUIRE_LIVE_SITL token fails closed rather than silently disabling live checks.
	if _, _, _, err := sitldrift.ResolveLiveEnvConfig(func(k string) string {
		if k == sitldrift.EnvRequireLiveSITL {
			return "maybe"
		}
		return ""
	}); err == nil {
		t.Fatal("invalid BBOPS_REQUIRE_LIVE_SITL=maybe succeeded, want error")
	}

	// BBOPS_REQUIRE_LIVE_SITL=1 with missing, directory, or non-executable binaries MUST fail closed.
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

	// Valid pinned configuration matching mocksitl.UpstreamBBStackCommit succeeds.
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
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// 1. Negative contract-drift check: a stack admitting only 2 domains (missing SurfaceBoat #3)
	// MUST fail closed with a 2/3 domain admission diagnostic rather than passing silently.
	rt2, err := host.StartEphemeral(ctx, host.Options{
		DataDir:   t.TempDir(),
		UIDir:     t.TempDir(),
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: host.PortOverrides{MetricsPort: -1},
		Version:   "test-sitldrift-missing-domain",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral(2-domain): %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt2.Stop(stopCtx)
	})
	if err := rt2.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady(2-domain): %v", err)
	}
	udpPorts, err := host.AllocateLoopbackUDPPorts(1)
	if err != nil {
		t.Fatalf("AllocateLoopbackUDPPorts: %v", err)
	}
	sitl2Addr := fmt.Sprintf("127.0.0.1:%d", udpPorts[0])
	cleanup2, err := startPassiveMockSITL(ctx, sitl2Addr, 2)
	if err != nil {
		t.Fatalf("startPassiveMockSITL(2): %v", err)
	}
	defer cleanup2()
	bridge2, err := mocksitl.StartBridge(ctx, mocksitl.BridgeConfig{
		SITLAddr:      sitl2Addr,
		BBopsAddr:     rt2.Endpoints().MAVLinkUDPAddr,
		ProbeInterval: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StartBridge(2): %v", err)
	}
	defer func() { _ = bridge2.Stop(context.Background()) }()

	if _, err := sitldrift.QualifyHTTPStack(ctx, rt2.Endpoints().HTTPBaseURL, sitldrift.QualifyOptions{
		StageTimeout:   600 * time.Millisecond,
		PhysicsTimeout: 600 * time.Millisecond,
		PollInterval:   25 * time.Millisecond,
	}); err == nil || !strings.Contains(err.Error(), "2/3") {
		t.Fatalf("2-domain stack QualifyHTTPStack err = %v, want 2/3 admission failure", err)
	}

	// 2. Negative subprocess crash check: early bbnav sitl exit aborts immediately with captured stderr log.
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

	// 3. Full 3-process closed-loop qualification across passive SITL + -bridge-sitl + bbops.
	sitlScript := writeHelperScript(t, helperDir, "bbnav-sitl", "sitl")
	report, err := sitldrift.RunSubprocessQualification(ctx, sitldrift.SubprocessConfig{
		BBNavBin:      sitlScript,
		BBopsBin:      bbopsScript,
		BridgeBin:     bridgeScript,
		BBStackTarget: "pinned",
		BBStackCommit: mocksitl.UpstreamBBStackCommit,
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
	if report.QuadPeakVelNED[0] <= 0.8 || report.QuadPeakVelNED[1] >= -0.4 || report.QuadRestSpeedMPS > 0.25 {
		t.Fatalf("unexpected Quadcopter teleop/deadman metrics: peak=%v rest=%.3f", report.QuadPeakVelNED, report.QuadRestSpeedMPS)
	}
	if report.RoverPeakSpeedMPS <= 0.6 {
		t.Fatalf("unexpected Rover peak speed %.3f, want > 0.6 m/s", report.RoverPeakSpeedMPS)
	}
	if report.BoatDriftVelNED[0] <= 0.7 || report.BoatDriftVelNED[1] >= -0.9 || report.BoatBlackoutFailsafe < 1 {
		t.Fatalf("unexpected SurfaceBoat drift/blackout metrics: drift=%v failsafes=%d", report.BoatDriftVelNED, report.BoatBlackoutFailsafe)
	}
}

// spec: host-runtime / Scheduled non-required live bbstack SITL contract-drift workflow and closed-loop qualification
func TestBBStackSITLDriftWorkflowContract(t *testing.T) {
	workflowPath := filepath.Join("..", "..", ".github", "workflows", "bbstack-sitl-drift.yml")
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", workflowPath, err)
	}
	text := string(raw)

	// Must trigger strictly on schedule + workflow_dispatch, never pull_request, pull_request_target, or push.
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

	// Must declare read-only permissions, non-required job naming, secret-safe preflight,
	// persist-credentials: false, fail-fast: false [pinned, main] matrix, and BBOPS_REQUIRE_LIVE_SITL=1.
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
		"GITHUB_STEP_SUMMARY",
	}
	for _, snippet := range requiredSnippets {
		if !strings.Contains(text, snippet) {
			t.Fatalf("workflow %s missing required contract snippet %q", workflowPath, snippet)
		}
	}

	// Job and workflow names must remain disjoint from required merge gates ("Required" and "Merge check").
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "name:") {
			val := strings.Trim(strings.TrimSpace(strings.TrimPrefix(trimmed, "name:")), `"'`)
			if val == "CI" || val == "Required" || val == "Merge check" {
				t.Fatalf("workflow %s uses reserved merge-gate name %q", workflowPath, val)
			}
		}
	}

	// Verify dynamic sed pattern extracts mocksitl.UpstreamBBStackCommit from internal/mocksitl/swarm.go.
	swarmRaw, err := os.ReadFile(filepath.Join("..", "mocksitl", "swarm.go"))
	if err != nil {
		t.Fatalf("ReadFile(internal/mocksitl/swarm.go): %v", err)
	}
	pinRe := regexp.MustCompile(`(?m)^\s*UpstreamBBStackCommit\s*=\s*"([0-9a-f]{40})"$`)
	pinMatch := pinRe.FindStringSubmatch(string(swarmRaw))
	if len(pinMatch) != 2 || pinMatch[1] != mocksitl.UpstreamBBStackCommit {
		t.Fatalf("UpstreamBBStackCommit extraction = %v, want %q", pinMatch, mocksitl.UpstreamBBStackCommit)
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
		"live bbnav sitl qualified (target=%q commit=%q): quad_peak_vel=%v quad_rest=%.3fm/s rover_peak=%.3fm/s boat_drift=%v boat_failsafes=%d",
		cfg.BBStackTarget,
		cfg.BBStackCommit,
		report.QuadPeakVelNED,
		report.QuadRestSpeedMPS,
		report.RoverPeakSpeedMPS,
		report.BoatDriftVelNED,
		report.BoatBlackoutFailsafe,
	)
}
