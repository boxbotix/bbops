// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package sitldrift

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/vocabulary"
	"github.com/gorilla/websocket"
)

const (
	// EnvRequireLiveSITL forces fail-closed live subprocess qualification when truthy ("1", "true", "yes").
	EnvRequireLiveSITL = "BBOPS_REQUIRE_LIVE_SITL"
	// EnvBBNavBin points to the compiled boxbotix/bbstack bbnav binary.
	EnvBBNavBin = "BBNAV_BIN"
	// EnvBBopsBin points to the compiled bbops host binary.
	EnvBBopsBin = "BBOPS_BIN"
	// EnvBridgeBin points to the compiled bbops-mock-sitl binary used in -bridge-sitl mode.
	EnvBridgeBin = "BRIDGE_BIN"
	// EnvBBStackTarget optionally labels the qualified bbstack leg ("pinned" or "main").
	EnvBBStackTarget = "BBSTACK_TARGET"
	// EnvBBStackCommit optionally records the checked-out 40-char bbstack commit SHA.
	EnvBBStackCommit = "BBSTACK_COMMIT"

	// BlackoutEvidenceDirectP4 indicates WS #1 directly observed Authority == "mcu-failsafe" prior to recovery.
	BlackoutEvidenceDirectP4 = "direct-p4"
	// BlackoutEvidenceInferredTrunkDrop indicates bidirectional trunk blackout masked the P4 heartbeat
	// while WS #1 observed !CompanionTrunkHealthy -> CompanionTrunkHealthy recovery and a real failsafe increment.
	BlackoutEvidenceInferredTrunkDrop = "inferred-trunk-blackout"

	expectedSignalTripleCount = 27
	maxCapturedLogBytes       = 16 * 1024

	defaultStageTimeout   = 12 * time.Second
	defaultPhysicsTimeout = 6 * time.Second
	defaultPollInterval   = 30 * time.Millisecond
	teleopStreamInterval  = 50 * time.Millisecond
	boatLaunchMinDwell    = 900 * time.Millisecond
)

// SubprocessConfig configures a 3-process loopback qualification run matching scripts/demo-sitl.sh.
type SubprocessConfig struct {
	BBNavBin      string
	BBopsBin      string
	BridgeBin     string
	UIDir         string
	DataDir       string
	BBStackTarget string
	BBStackCommit string
}

// QualifyOptions tunes polling deadlines, direct-P4 requirements, and optional early-abort hooks.
type QualifyOptions struct {
	StageTimeout            time.Duration
	PhysicsTimeout          time.Duration
	PollInterval            time.Duration
	RequireDirectBlackoutP4 bool
	AbortErr                func() error
}

// DomainSummary records the admitted endpoint-keyed identity verified for one UXS domain.
type DomainSummary struct {
	SysID      uint8
	Domain     string
	VehicleID  string
	EntityID   string
	Endpoint   string
	WS1Samples int
}

// Report summarizes a completed closed-loop 3-domain SITL qualification run.
type Report struct {
	HTTPBaseURL                 string
	Vehicles                    map[uint8]DomainSummary
	QuadPeakVelNED              [3]float64
	QuadRestSpeedMPS            float64
	QuadDeadmanClampObserved    bool
	RoverPeakSpeedMPS           float64
	RoverMissionQualified       bool
	BoatDriftVelNED             [3]float64
	BoatPreBlackoutFailsafe     int
	BoatBlackoutFailsafe        int
	BoatBlackoutEvidence        string
	SurfaceBoatMissionQualified bool
}

// ResolveLiveEnvConfig parses live-SITL environment variables, failing closed when
// BBOPS_REQUIRE_LIVE_SITL=1 (or when BBNAV_BIN is supplied with missing/non-executable
// companion binaries, or when BBSTACK_TARGET=pinned disagrees with mocksitl.UpstreamBBStackCommit).
func ResolveLiveEnvConfig(getenv func(string) string) (cfg SubprocessConfig, required bool, configured bool, err error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	reqRaw := strings.ToLower(strings.TrimSpace(getenv(EnvRequireLiveSITL)))
	switch reqRaw {
	case "", "0", "false", "no":
		required = false
	case "1", "true", "yes":
		required = true
	default:
		return SubprocessConfig{}, false, false, fmt.Errorf(
			"sitldrift: invalid %s=%q (expected 0/1 or true/false)",
			EnvRequireLiveSITL,
			getenv(EnvRequireLiveSITL),
		)
	}

	cfg = SubprocessConfig{
		BBNavBin:      strings.TrimSpace(getenv(EnvBBNavBin)),
		BBopsBin:      strings.TrimSpace(getenv(EnvBBopsBin)),
		BridgeBin:     strings.TrimSpace(getenv(EnvBridgeBin)),
		BBStackTarget: strings.TrimSpace(getenv(EnvBBStackTarget)),
		BBStackCommit: strings.TrimSpace(getenv(EnvBBStackCommit)),
	}

	if err := validateTargetCommit(cfg.BBStackTarget, cfg.BBStackCommit); err != nil {
		return SubprocessConfig{}, required, false, err
	}

	if !required && cfg.BBNavBin == "" {
		return cfg, false, false, nil
	}
	if err := ValidateSubprocessConfig(cfg); err != nil {
		return cfg, required, true, err
	}
	return cfg, required, true, nil
}

func validateTargetCommit(target, commit string) error {
	if target == "" && commit == "" {
		return nil
	}
	if target != "" && target != "pinned" && target != "main" {
		return fmt.Errorf("sitldrift: unsupported %s=%q (expected \"pinned\" or \"main\")", EnvBBStackTarget, target)
	}
	if commit != "" && !isHexCommitSHA(commit) {
		return fmt.Errorf("sitldrift: invalid %s=%q (expected 40-char lowercase hex SHA)", EnvBBStackCommit, commit)
	}
	if target == "pinned" {
		if commit == "" {
			return fmt.Errorf("sitldrift: %s=pinned requires %s matching %s", EnvBBStackTarget, EnvBBStackCommit, mocksitl.UpstreamBBStackCommit)
		}
		if commit != mocksitl.UpstreamBBStackCommit {
			return fmt.Errorf(
				"sitldrift: pinned %s=%s does not match mocksitl.UpstreamBBStackCommit=%s",
				EnvBBStackCommit,
				commit,
				mocksitl.UpstreamBBStackCommit,
			)
		}
	}
	return nil
}

func isHexCommitSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ValidateSubprocessConfig checks that BBNavBin, BBopsBin, and BridgeBin all name
// existing regular executable files and that any optional target/commit tags are valid.
func ValidateSubprocessConfig(cfg SubprocessConfig) error {
	if err := validateTargetCommit(cfg.BBStackTarget, cfg.BBStackCommit); err != nil {
		return err
	}
	checks := []struct {
		envName string
		path    string
	}{
		{envName: EnvBBNavBin, path: cfg.BBNavBin},
		{envName: EnvBBopsBin, path: cfg.BBopsBin},
		{envName: EnvBridgeBin, path: cfg.BridgeBin},
	}
	for _, chk := range checks {
		if err := validateExecutableFile(chk.envName, chk.path); err != nil {
			return err
		}
	}
	return nil
}

func validateExecutableFile(label, path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return fmt.Errorf("sitldrift: missing required binary path %s", label)
	}
	info, err := os.Stat(trimmed)
	if err != nil {
		return fmt.Errorf("sitldrift: %s (%q) stat failed: %w", label, trimmed, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("sitldrift: %s (%q) must be a regular file", label, trimmed)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("sitldrift: %s (%q) is not executable (mode %04o)", label, trimmed, info.Mode().Perm())
	}
	return nil
}

type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func newTailBuffer(maxBytes int) *tailBuffer {
	return &tailBuffer{max: maxBytes}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n >= b.max {
		b.buf = append(b.buf[:0], p[n-b.max:]...)
		return n, nil
	}
	if len(b.buf)+n > b.max {
		drop := len(b.buf) + n - b.max
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

type managedProc struct {
	role   string
	cmd    *exec.Cmd
	logs   *tailBuffer
	doneCh chan struct{}
	mu     sync.Mutex
	exited bool
	err    error
}

func startManagedProc(role, bin string, args ...string) (*managedProc, error) {
	logs := newTailBuffer(maxCapturedLogBytes)
	cmd := exec.Command(bin, args...) //nolint:noctx
	cmd.Stdout = logs
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("sitldrift: start %s (%s): %w", role, bin, err)
	}
	mp := &managedProc{
		role:   role,
		cmd:    cmd,
		logs:   logs,
		doneCh: make(chan struct{}),
	}
	go func() {
		wErr := cmd.Wait()
		mp.mu.Lock()
		mp.exited = true
		mp.err = wErr
		mp.mu.Unlock()
		close(mp.doneCh)
	}()
	return mp, nil
}

func (p *managedProc) unexpectedExitErr() error {
	p.mu.Lock()
	exited := p.exited
	wErr := p.err
	p.mu.Unlock()
	if !exited {
		return nil
	}
	logTail := p.logs.String()
	if wErr == nil {
		return fmt.Errorf("sitldrift: %s exited unexpectedly with status 0 (logs: %s)", p.role, logTail)
	}
	return fmt.Errorf("sitldrift: %s exited unexpectedly: %w (logs: %s)", p.role, wErr, logTail)
}

func (p *managedProc) stop(timeout time.Duration) {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return
	}
	p.mu.Lock()
	alreadyExited := p.exited
	p.mu.Unlock()
	if alreadyExited {
		return
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.doneCh:
		return
	case <-time.After(timeout):
		_ = p.cmd.Process.Kill()
		<-p.doneCh
	}
}

// RunSubprocessQualification launches compiled bbnav sitl, bbops-mock-sitl -bridge-sitl, and bbops
// on dynamically allocated loopback ports, executes the closed-loop 3-domain qualification suite,
// and stops all child processes deterministically on exit.
func RunSubprocessQualification(ctx context.Context, cfg SubprocessConfig) (*Report, error) {
	return RunSubprocessQualificationWithOptions(ctx, cfg, QualifyOptions{})
}

// RunSubprocessQualificationWithOptions launches the 3-process loopback SITL stack with custom QualifyOptions.
func RunSubprocessQualificationWithOptions(ctx context.Context, cfg SubprocessConfig, opts QualifyOptions) (*Report, error) {
	if ctx == nil {
		return nil, errors.New("sitldrift: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("sitldrift: context already canceled: %w", err)
	}
	if err := ValidateSubprocessConfig(cfg); err != nil {
		return nil, err
	}

	uiDir := strings.TrimSpace(cfg.UIDir)
	var cleanDirs []string
	defer func() {
		for _, d := range cleanDirs {
			_ = os.RemoveAll(d)
		}
	}()
	if uiDir == "" {
		tmpUI, err := os.MkdirTemp("", "bbops-sitldrift-ui-*")
		if err != nil {
			return nil, fmt.Errorf("sitldrift: create temp ui dir: %w", err)
		}
		cleanDirs = append(cleanDirs, tmpUI)
		if err := os.WriteFile(filepath.Join(tmpUI, "index.html"), []byte("<!doctype html><title>bbops sitldrift</title>\n"), 0o600); err != nil {
			return nil, fmt.Errorf("sitldrift: seed temp index.html: %w", err)
		}
		uiDir = tmpUI
	}

	dataDir := strings.TrimSpace(cfg.DataDir)
	if dataDir == "" {
		tmpData, err := os.MkdirTemp("", "bbops-sitldrift-data-*")
		if err != nil {
			return nil, fmt.Errorf("sitldrift: create temp data dir: %w", err)
		}
		cleanDirs = append(cleanDirs, tmpData)
		dataDir = tmpData
	}

	tcpPorts, err := host.AllocateLoopbackPorts(3)
	if err != nil {
		return nil, fmt.Errorf("sitldrift: allocate loopback TCP ports: %w", err)
	}
	udpPorts, err := host.AllocateLoopbackUDPPorts(2)
	if err != nil {
		return nil, fmt.Errorf("sitldrift: allocate loopback UDP ports: %w", err)
	}
	httpPort, telWSPort, graphWSPort := tcpPorts[0], tcpPorts[1], tcpPorts[2]
	bbopsUDPPort, sitlUDPPort := udpPorts[0], udpPorts[1]

	sitlAddr := fmt.Sprintf("127.0.0.1:%d", sitlUDPPort)
	bbopsUDPAddr := fmt.Sprintf("127.0.0.1:%d", bbopsUDPPort)
	httpBaseURL := fmt.Sprintf("http://127.0.0.1:%d", httpPort)

	var procs []*managedProc
	stopAll := func() {
		for i := len(procs) - 1; i >= 0; i-- {
			procs[i].stop(5 * time.Second)
		}
	}
	defer stopAll()

	sitlProc, err := startManagedProc(
		"bbnav-sitl",
		cfg.BBNavBin,
		"sitl",
		"--vehicles", "quad,rover,boat",
		"--sysid-base", "1",
		"--mavlink-udp", sitlAddr,
	)
	if err != nil {
		return nil, err
	}
	procs = append(procs, sitlProc)

	bridgeProc, err := startManagedProc(
		"bbops-bridge-sitl",
		cfg.BridgeBin,
		"-bridge-sitl", sitlAddr,
		"-target", bbopsUDPAddr,
	)
	if err != nil {
		return nil, err
	}
	procs = append(procs, bridgeProc)

	bbopsProc, err := startManagedProc(
		"bbops-host",
		cfg.BBopsBin,
		"-ui-dir", uiDir,
		"-data-dir", dataDir,
		"-http-port", strconv.Itoa(httpPort),
		"-telemetry-ws-port", strconv.Itoa(telWSPort),
		"-graph-ws-port", strconv.Itoa(graphWSPort),
		"-mavlink-udp-port", strconv.Itoa(bbopsUDPPort),
		"-metrics-port", "-1",
	)
	if err != nil {
		return nil, err
	}
	procs = append(procs, bbopsProc)

	prevAbort := opts.AbortErr
	checkChildren := func() error {
		if prevAbort != nil {
			if err := prevAbort(); err != nil {
				return err
			}
		}
		for _, p := range procs {
			if cErr := p.unexpectedExitErr(); cErr != nil {
				return cErr
			}
		}
		return nil
	}
	opts.AbortErr = checkChildren

	report, err := QualifyHTTPStack(ctx, httpBaseURL, opts)
	if err != nil {
		return nil, fmt.Errorf(
			"%w\n--- process logs ---\n[bbnav-sitl] %s\n[bbops-bridge-sitl] %s\n[bbops-host] %s",
			err,
			sitlProc.logs.String(),
			bridgeProc.logs.String(),
			bbopsProc.logs.String(),
		)
	}
	if err := checkChildren(); err != nil {
		return nil, err
	}
	return report, nil
}

type wsEnvelope struct {
	Type    string          `json:"type"`
	Subject string          `json:"subject"`
	Bucket  string          `json:"bucket"`
	Key     string          `json:"key"`
	Payload json.RawMessage `json:"payload"`
}

type teleopEngageObservation struct {
	ObservationRev       uint64
	AuthorityEpoch       uint64
	AuthorityIncarnation string
}

type wsStreamObserver struct {
	mu                sync.Mutex
	framesByKey       map[string][]mavlink.TelemetryFrame
	totalFramesByKey  map[string]int
	eventsByKey       map[string][]mavlink.TransitionEvent
	graphEntitiesSeen map[string]bool
	graphSynced       bool
}

func newWSStreamObserver() *wsStreamObserver {
	return &wsStreamObserver{
		framesByKey:       make(map[string][]mavlink.TelemetryFrame),
		totalFramesByKey:  make(map[string]int),
		eventsByKey:       make(map[string][]mavlink.TransitionEvent),
		graphEntitiesSeen: make(map[string]bool),
	}
}

func (o *wsStreamObserver) recordTelemetryFrame(vkey string, frame mavlink.TelemetryFrame) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.totalFramesByKey[vkey]++
	list := append(o.framesByKey[vkey], frame)
	if len(list) > 128 {
		list = append([]mavlink.TelemetryFrame(nil), list[len(list)-128:]...)
	}
	o.framesByKey[vkey] = list
}

func (o *wsStreamObserver) recordTransitionEvent(vkey string, ev mavlink.TransitionEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.eventsByKey[vkey] = append(o.eventsByKey[vkey], ev)
}

func (o *wsStreamObserver) latestFrames(vkey string) []mavlink.TelemetryFrame {
	o.mu.Lock()
	defer o.mu.Unlock()
	src := o.framesByKey[vkey]
	out := make([]mavlink.TelemetryFrame, len(src))
	copy(out, src)
	return out
}

func (o *wsStreamObserver) frameCount(vkey string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.totalFramesByKey[vkey]
}

func (o *wsStreamObserver) events(vkey string) []mavlink.TransitionEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	src := o.eventsByKey[vkey]
	out := make([]mavlink.TransitionEvent, len(src))
	copy(out, src)
	return out
}

func (o *wsStreamObserver) blackoutWatermark(vkey string) (int, uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	evs := o.eventsByKey[vkey]
	var latestRev uint64
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].ObservationRev > 0 {
			latestRev = evs[i].ObservationRev
			break
		}
	}
	return len(evs), latestRev
}

func (o *wsStreamObserver) latestObservationRev(vkey string) uint64 {
	_, rev := o.blackoutWatermark(vkey)
	return rev
}

func (o *wsStreamObserver) latestCompanionTeleopObs(vkey string, minExclusiveRev uint64) (teleopEngageObservation, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	evs := o.eventsByKey[vkey]
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if ev.ObservationRev == 0 {
			continue
		}
		if !ev.Armed || ev.Authority != uxsvocab.AuthorityCompanionTeleop {
			return teleopEngageObservation{}, false
		}
		if ev.ObservationRev > minExclusiveRev {
			return teleopEngageObservation{
				ObservationRev:       ev.ObservationRev,
				AuthorityEpoch:       ev.AuthorityEpoch,
				AuthorityIncarnation: ev.AuthorityIncarnation,
			}, true
		}
	}
	return teleopEngageObservation{}, false
}

func (o *wsStreamObserver) hasGraphEntityAndSync(entityIDs []string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.graphSynced {
		return false
	}
	for _, id := range entityIDs {
		if !o.graphEntitiesSeen[id] {
			return false
		}
	}
	return true
}

// QualifyHTTPStack executes the closed-loop 3-domain 0xB1 telemetry, neutral-hold pre-arm,
// positional MAV_CMD_USER_1 arming/fault, #84 velocity teleop + deadman health-flag clamp,
// and #76 mode/hold qualification suite against a running bbops HTTP/WebSocket front door.
func QualifyHTTPStack(ctx context.Context, baseURL string, opts QualifyOptions) (*Report, error) {
	if ctx == nil {
		return nil, errors.New("sitldrift: nil context")
	}
	trimmedBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	parsedBase, err := url.Parse(trimmedBase)
	if err != nil || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") || parsedBase.Host == "" {
		return nil, fmt.Errorf("sitldrift: invalid baseURL %q", baseURL)
	}
	stageTimeout := opts.StageTimeout
	if stageTimeout <= 0 {
		stageTimeout = defaultStageTimeout
	}
	physicsTimeout := opts.PhysicsTimeout
	if physicsTimeout <= 0 {
		physicsTimeout = defaultPhysicsTimeout
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}

	checkAbort := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if opts.AbortErr != nil {
			return opts.AbortErr()
		}
		return nil
	}

	pollUntil := func(timeout time.Duration, desc string, cond func() (bool, error)) error {
		deadline := time.Now().Add(timeout)
		var lastErr error
		for {
			if err := checkAbort(); err != nil {
				return fmt.Errorf("sitldrift: aborted while waiting for %s: %w", desc, err)
			}
			ok, cErr := cond()
			if cErr != nil {
				lastErr = cErr
			}
			if ok {
				return nil
			}
			if !time.Now().Before(deadline) {
				if lastErr != nil {
					return fmt.Errorf("sitldrift: timed out after %s waiting for %s: %w", timeout, desc, lastErr)
				}
				return fmt.Errorf("sitldrift: timed out after %s waiting for %s", timeout, desc)
			}
			sleep := pollInterval
			if rem := time.Until(deadline); rem < sleep {
				sleep = max(rem, time.Millisecond)
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("sitldrift: context canceled waiting for %s: %w", desc, ctx.Err())
			case <-time.After(sleep):
			}
		}
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}
	gqlURL := trimmedBase + "/graph-gateway/graphql"

	// Stage 0: Wait for bbops HTTP front-door readiness on GET /control/status.
	if err := pollUntil(stageTimeout, "bbops HTTP readiness on GET /control/status", func() (bool, error) {
		st, code, sErr := fetchControlStatus(ctx, httpClient, trimmedBase)
		if sErr != nil {
			return false, sErr
		}
		return code == http.StatusOK && st != nil, nil
	}); err != nil {
		return nil, err
	}

	// Stage 1: Connect /ws/telemetry (WS #1) and /ws/graph (WS #2) and verify cold-start 3-domain admission.
	wsScheme := "ws"
	if parsedBase.Scheme == "https" {
		wsScheme = "wss"
	}
	wsBase := wsScheme + "://" + parsedBase.Host
	originHdr := http.Header{"Origin": []string{trimmedBase}}

	telConn, telResp, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/telemetry", originHdr)
	if telResp != nil && telResp.Body != nil {
		_ = telResp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("sitldrift: dial /ws/telemetry: %w", err)
	}
	graphConn, graphResp, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/graph", originHdr)
	if graphResp != nil && graphResp.Body != nil {
		_ = graphResp.Body.Close()
	}
	if err != nil {
		_ = telConn.Close()
		return nil, fmt.Errorf("sitldrift: dial /ws/graph: %w", err)
	}

	obs := newWSStreamObserver()
	var wsWg sync.WaitGroup
	wsWg.Add(2)
	go func() {
		defer wsWg.Done()
		for {
			_, payload, rErr := telConn.ReadMessage()
			if rErr != nil {
				return
			}
			var env wsEnvelope
			if json.Unmarshal(payload, &env) != nil || env.Type != "data" {
				continue
			}
			if vkey, ok := strings.CutPrefix(env.Subject, "bbops.telemetry.events."); ok && vkey != "" {
				var ev mavlink.TransitionEvent
				if json.Unmarshal(env.Payload, &ev) == nil {
					obs.recordTransitionEvent(vkey, ev)
				}
				continue
			}
			if vkey, ok := strings.CutPrefix(env.Subject, "bbops.telemetry."); ok && vkey != "" {
				var tf mavlink.TelemetryFrame
				if json.Unmarshal(env.Payload, &tf) == nil {
					obs.recordTelemetryFrame(vkey, tf)
				}
			}
		}
	}()
	go func() {
		defer wsWg.Done()
		for {
			_, payload, rErr := graphConn.ReadMessage()
			if rErr != nil {
				return
			}
			var env wsEnvelope
			if json.Unmarshal(payload, &env) != nil {
				continue
			}
			obs.mu.Lock()
			switch env.Type {
			case "put":
				if env.Bucket == graph.BucketEntityStates && env.Key != "" {
					obs.graphEntitiesSeen[env.Key] = true
				}
			case "synced":
				if env.Bucket == graph.BucketEntityStates {
					obs.graphSynced = true
				}
			}
			obs.mu.Unlock()
		}
	}()
	defer func() {
		_ = telConn.Close()
		_ = graphConn.Close()
		wsWg.Wait()
	}()

	wantDomains := map[uint8]string{
		1: uxsvocab.DomainQuadcopter,
		2: uxsvocab.DomainRover,
		3: uxsvocab.DomainSurfaceBoat,
	}
	admitted := make(map[uint8]DomainSummary, 3)

	if err := pollUntil(stageTimeout, "cold-start 3-domain 0xB1 telemetry and SKG admission", func() (bool, error) {
		st, code, sErr := fetchControlStatus(ctx, httpClient, trimmedBase)
		if sErr != nil || code != http.StatusOK || st == nil {
			return false, sErr
		}
		bySys := make(map[uint8]control.VehicleControlStatus, 3)
		for _, v := range st.Vehicles {
			if _, wanted := wantDomains[v.SysID]; !wanted || v.LinkLost || v.VehicleID == "" || v.EntityID == "" {
				continue
			}
			bySys[v.SysID] = v
		}
		if len(bySys) < 3 {
			return false, fmt.Errorf("admitted %d/3 live vehicles in GET /control/status", len(bySys))
		}
		sharedEndpoint := bySys[1].Endpoint
		if sharedEndpoint == "" || bySys[2].Endpoint != sharedEndpoint || bySys[3].Endpoint != sharedEndpoint {
			return false, fmt.Errorf(
				"expected bridged SITL vehicles to share bridge endpoint, got (%q, %q, %q)",
				bySys[1].Endpoint,
				bySys[2].Endpoint,
				bySys[3].Endpoint,
			)
		}
		entityIDs := []string{bySys[1].EntityID, bySys[2].EntityID, bySys[3].EntityID}
		if !obs.hasGraphEntityAndSync(entityIDs) {
			return false, errors.New("waiting for /ws/graph ENTITY_STATES puts and synced")
		}
		for _, sysid := range []uint8{1, 2, 3} {
			vs := bySys[sysid]
			frames := obs.latestFrames(vs.VehicleID)
			if len(frames) < 2 {
				return false, fmt.Errorf("sysid %d (%s) has %d WS #1 frames, want >= 2", sysid, vs.VehicleID, len(frames))
			}
			lastFrame := frames[len(frames)-1]
			if !lastFrame.HasAttitude || !lastFrame.HasLocalPos || !lastFrame.HasGlobalPos || !allFinite3(lastFrame.NEDXYZ) || !allFinite3(lastFrame.NEDVel) {
				return false, fmt.Errorf("sysid %d WS #1 frame incomplete pose/kinematics: %+v", sysid, lastFrame)
			}
			triples, gErr := queryEntityTriples(ctx, httpClient, gqlURL, vs.EntityID)
			if gErr != nil {
				return false, gErr
			}
			if len(triples) != expectedSignalTripleCount {
				return false, fmt.Errorf("sysid %d GraphQL triple count = %d, want %d", sysid, len(triples), expectedSignalTripleCount)
			}
			if triples[vocabulary.EntityIndexingProfile] != vocabulary.IndexingProfileSignal {
				return false, fmt.Errorf("sysid %d indexing profile = %v, want %q", sysid, triples[vocabulary.EntityIndexingProfile], vocabulary.IndexingProfileSignal)
			}
			if triples[uxsvocab.PredicateDomainKind] != wantDomains[sysid] {
				return false, fmt.Errorf("sysid %d domain = %v, want %q", sysid, triples[uxsvocab.PredicateDomainKind], wantDomains[sysid])
			}
			if triples[uxsvocab.PredicateLinkTier] != uxsvocab.LinkTierSITLLocal {
				return false, fmt.Errorf("sysid %d link_tier = %v, want %q", sysid, triples[uxsvocab.PredicateLinkTier], uxsvocab.LinkTierSITLLocal)
			}
			admitted[sysid] = DomainSummary{
				SysID:      sysid,
				Domain:     wantDomains[sysid],
				VehicleID:  vs.VehicleID,
				EntityID:   vs.EntityID,
				Endpoint:   vs.Endpoint,
				WS1Samples: len(frames),
			}
		}
		return true, nil
	}); err != nil {
		return nil, err
	}

	submitCommand := func(req control.CommandRequest, allowCommitUnknown bool) (string, error) {
		code, rawBody, pErr := postJSON(ctx, httpClient, trimmedBase, control.CommandFrontDoorPath, req)
		if pErr != nil {
			return "", pErr
		}
		if code != http.StatusOK {
			return "", fmt.Errorf("POST /control/command (%s sysid=%d) status=%d body=%s", req.Action, req.SysID, code, string(rawBody))
		}
		var env control.Envelope[control.CommandResult]
		if err := json.Unmarshal(rawBody, &env); err != nil || !env.OK || env.Result == nil || env.Result.CommandID == "" {
			return "", fmt.Errorf("decode /control/command (%s sysid=%d): err=%v body=%s", req.Action, req.SysID, err, string(rawBody))
		}
		cmdID := env.Result.CommandID
		var gotPhase string
		waitErr := pollUntil(stageTimeout, fmt.Sprintf("command %s (%s sysid=%d) settlement", cmdID, req.Action, req.SysID), func() (bool, error) {
			triples, gErr := queryEntityTriples(ctx, httpClient, gqlURL, cmdID)
			if gErr != nil {
				return false, gErr
			}
			phase, _ := triples[control.PredicateCommandPhase].(string)
			if phase == "" || phase == control.PhasePending {
				return false, nil
			}
			gotPhase = phase
			return true, nil
		})
		if waitErr != nil {
			return "", waitErr
		}
		if gotPhase == control.PhaseConfirmed || (allowCommitUnknown && gotPhase == control.PhaseCommitUnknown) {
			return cmdID, nil
		}
		return "", fmt.Errorf("command %s (%s sysid=%d) settled to %q, want confirmed", cmdID, req.Action, req.SysID, gotPhase)
	}

	awaitVehiclePredicates := func(sysid uint8, desc string, match func(map[string]any) (bool, error)) error {
		entID := admitted[sysid].EntityID
		return pollUntil(stageTimeout, fmt.Sprintf("sysid %d %s", sysid, desc), func() (bool, error) {
			triples, gErr := queryEntityTriples(ctx, httpClient, gqlURL, entID)
			if gErr != nil {
				return false, gErr
			}
			return match(triples)
		})
	}

	selectModeTeleopAndAwaitObs := func(v DomainSummary) (teleopEngageObservation, error) {
		preRev := obs.latestObservationRev(v.VehicleID)
		// Repeat #76 DO_SET_MODE (cmdID=176, after Stage 3's confirmed mode-autonomous) can settle
		// to commit_unknown on an unsigned 8-bit MAVLink seq wrap collision; SKG + WS #1 state below is authoritative.
		if _, err := submitCommand(control.CommandRequest{
			VehicleID: v.VehicleID,
			SysID:     v.SysID,
			Action:    control.ActionModeTeleop,
		}, true); err != nil {
			return teleopEngageObservation{}, err
		}
		if err := awaitVehiclePredicates(v.SysID, "teleop-velocity / companion-teleop", func(tr map[string]any) (bool, error) {
			return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeTeleopVelocity &&
				tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionTeleop, nil
		}); err != nil {
			return teleopEngageObservation{}, err
		}
		var engageObs teleopEngageObservation
		err := pollUntil(stageTimeout, fmt.Sprintf("sysid %d fresh WS #1 companion-teleop observation", v.SysID), func() (bool, error) {
			if fresh, ok := obs.latestCompanionTeleopObs(v.VehicleID, preRev); ok {
				engageObs = fresh
				return true, nil
			}
			if cur, ok := obs.latestCompanionTeleopObs(v.VehicleID, 0); ok {
				engageObs = cur
				return true, nil
			}
			return false, nil
		})
		return engageObs, err
	}

	// Stage 2: Establish neutral hold (NAV_LOITER_UNLIM -> hold-position / companion-autonomous)
	// out of cold-start P4 mcu-failsafe before Option-B MAV_CMD_USER_1 (31010) arming on all 3 domains.
	for _, sysid := range []uint8{1, 2, 3} {
		v := admitted[sysid]
		if _, err := submitCommand(control.CommandRequest{
			VehicleID: v.VehicleID,
			SysID:     sysid,
			Action:    control.ActionHoldPosition,
		}, false); err != nil {
			return nil, err
		}
		if err := awaitVehiclePredicates(sysid, "pre-arm hold-position / companion-autonomous", func(tr map[string]any) (bool, error) {
			return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
				tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
		}); err != nil {
			return nil, err
		}

		if _, err := submitCommand(control.CommandRequest{
			VehicleID: v.VehicleID,
			SysID:     sysid,
			Action:    control.ActionArm,
		}, false); err != nil {
			return nil, err
		}
		if err := awaitVehiclePredicates(sysid, "uxs.health.armed == true", func(tr map[string]any) (bool, error) {
			armed, _ := tr[uxsvocab.PredicateHealthArmed].(bool)
			return armed, nil
		}); err != nil {
			return nil, err
		}
	}

	// Stage 3: #76 DO_SET_MODE (mode-autonomous / mode-teleop) and NAV_LOITER_UNLIM (hold-position)
	// across all 3 domains, plus Rover (#2) BODY_NED teleop stopped cleanly by hold-position.
	engageObsBySys := make(map[uint8]teleopEngageObservation, 3)
	for _, sysid := range []uint8{1, 2, 3} {
		v := admitted[sysid]
		if _, err := submitCommand(control.CommandRequest{
			VehicleID: v.VehicleID,
			SysID:     sysid,
			Action:    control.ActionModeAutonomous,
		}, false); err != nil {
			return nil, err
		}
		if err := awaitVehiclePredicates(sysid, "autonomous-velocity / companion-autonomous", func(tr map[string]any) (bool, error) {
			return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeAutonomousVelocity &&
				tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
		}); err != nil {
			return nil, err
		}

		autoTeleopCode, autoTeleopBody, err := postJSON(ctx, httpClient, trimmedBase, control.TeleopFrontDoorPath, control.TeleopRequest{
			VehicleID: v.VehicleID,
			SysID:     sysid,
			Frame:     control.FrameLocalNED,
			Vx:        1.0,
			Engage:    true,
		})
		if err != nil {
			return nil, err
		}
		if autoTeleopCode != http.StatusConflict || !strings.Contains(string(autoTeleopBody), "authority_not_teleop") {
			return nil, fmt.Errorf("sysid %d teleop in autonomous authority = (%d, %s), want 409 authority_not_teleop", sysid, autoTeleopCode, string(autoTeleopBody))
		}

		if _, err := submitCommand(control.CommandRequest{
			VehicleID: v.VehicleID,
			SysID:     sysid,
			Action:    control.ActionHoldPosition,
		}, true); err != nil {
			return nil, err
		}
		if err := awaitVehiclePredicates(sysid, "hold-position / companion-autonomous", func(tr map[string]any) (bool, error) {
			return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
				tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
		}); err != nil {
			return nil, err
		}

		eObs, err := selectModeTeleopAndAwaitObs(v)
		if err != nil {
			return nil, err
		}
		engageObsBySys[sysid] = eObs
	}

	roverPeakSpeed, err := qualifyRoverTeleopToHold(
		ctx,
		httpClient,
		trimmedBase,
		obs,
		admitted[2],
		engageObsBySys[2],
		physicsTimeout,
		pollUntil,
		submitCommand,
		awaitVehiclePredicates,
	)
	if err != nil {
		return nil, err
	}

	// Stage 4: #84 LOCAL_NED velocity teleop acceleration + stalled-nudge deadman health-flag clamp on Quadcopter (#1).
	quadEngageObs, err := selectModeTeleopAndAwaitObs(admitted[1])
	if err != nil {
		return nil, err
	}
	quadPeakVel, quadRestSpeed, quadClampObserved, err := qualifyQuadTeleopAndDeadman(
		ctx,
		httpClient,
		trimmedBase,
		gqlURL,
		obs,
		admitted[1],
		quadEngageObs,
		physicsTimeout,
		pollUntil,
	)
	if err != nil {
		return nil, err
	}

	// Stage 5: Launch-dwell boat motion, positional MAV_CMD_USER_1 (31010) cross-current, 350 ms blackout
	// (real failsafe counter increase + ordered recovery), CRSF P1/P2 override, and disarm -> hold -> re-arm on SurfaceBoat (#3).
	boatEngageObs, err := selectModeTeleopAndAwaitObs(admitted[3])
	if err != nil {
		return nil, err
	}
	boatRes, err := qualifyBoatFaultsAndArmLifecycle(
		ctx,
		httpClient,
		trimmedBase,
		gqlURL,
		obs,
		admitted[3],
		boatEngageObs,
		opts.RequireDirectBlackoutP4,
		physicsTimeout,
		pollUntil,
		submitCommand,
		awaitVehiclePredicates,
		selectModeTeleopAndAwaitObs,
	)
	if err != nil {
		return nil, err
	}

	// Stage 6: 0xB1 2D integer waypoint mission upload, download, pause, active-run teleop takeover,
	// resume, completion, set-current reset, and clear across Rover (#2) and SurfaceBoat (#3).
	if err := qualifyRover2DMissionLifecycle(
		ctx,
		httpClient,
		trimmedBase,
		obs,
		admitted[2],
		stageTimeout,
		physicsTimeout,
		pollUntil,
		submitCommand,
		awaitVehiclePredicates,
	); err != nil {
		return nil, err
	}
	if err := qualifySurfaceBoat2DMissionAndTakeover(
		ctx,
		httpClient,
		trimmedBase,
		obs,
		admitted[3],
		stageTimeout,
		physicsTimeout,
		pollUntil,
		submitCommand,
		awaitVehiclePredicates,
		selectModeTeleopAndAwaitObs,
	); err != nil {
		return nil, err
	}

	for _, sysid := range []uint8{1, 2, 3} {
		ds := admitted[sysid]
		ds.WS1Samples = obs.frameCount(ds.VehicleID)
		admitted[sysid] = ds
	}

	return &Report{
		HTTPBaseURL:                 trimmedBase,
		Vehicles:                    admitted,
		QuadPeakVelNED:              quadPeakVel,
		QuadRestSpeedMPS:            quadRestSpeed,
		QuadDeadmanClampObserved:    quadClampObserved,
		RoverPeakSpeedMPS:           roverPeakSpeed,
		RoverMissionQualified:       true,
		BoatDriftVelNED:             boatRes.driftVel,
		BoatPreBlackoutFailsafe:     boatRes.preFailsafes,
		BoatBlackoutFailsafe:        boatRes.postFailsafes,
		BoatBlackoutEvidence:        boatRes.evidenceKind,
		SurfaceBoatMissionQualified: true,
	}, nil
}

func buildTeleopNudge(
	v DomainSummary,
	session string,
	seq uint64,
	eObs teleopEngageObservation,
	frame string,
	vx, vy, vz, yawRate float64,
) control.TeleopRequest {
	req := control.TeleopRequest{
		VehicleID: v.VehicleID,
		SysID:     v.SysID,
		Session:   session,
		Seq:       seq,
		Frame:     frame,
		Vx:        vx,
		Vy:        vy,
		Vz:        vz,
		YawRate:   yawRate,
		Engage:    seq == 1,
	}
	if seq == 1 {
		req.ObservationRev = eObs.ObservationRev
		req.AuthorityEpoch = eObs.AuthorityEpoch
		req.AuthorityIncarnation = eObs.AuthorityIncarnation
	}
	return req
}

func qualifyRoverTeleopToHold(
	ctx context.Context,
	httpClient *http.Client,
	baseURL string,
	obs *wsStreamObserver,
	rover DomainSummary,
	engageObs teleopEngageObservation,
	physicsTimeout time.Duration,
	pollUntil func(time.Duration, string, func() (bool, error)) error,
	submitCommand func(control.CommandRequest, bool) (string, error),
	awaitVehiclePredicates func(uint8, string, func(map[string]any) (bool, error)) error,
) (float64, error) {
	frames := obs.latestFrames(rover.VehicleID)
	if len(frames) == 0 {
		return 0, errors.New("sitldrift: missing baseline WS #1 frames for Rover #2")
	}
	baseNED := frames[len(frames)-1].NEDXYZ

	deadline := time.Now().Add(physicsTimeout)
	var (
		peakSpeed float64
		seq       uint64
		moving    bool
	)
	for time.Now().Before(deadline) {
		seq++
		req := buildTeleopNudge(rover, "sitldrift-rover-2", seq, engageObs, control.FrameBodyNED, 2.0, 0.0, 0.0, 0.0)
		code, rawBody, err := postJSON(ctx, httpClient, baseURL, control.TeleopFrontDoorPath, req)
		if err != nil {
			return 0, err
		}
		if code != http.StatusOK {
			return 0, fmt.Errorf("sitldrift: Rover #2 POST /control/teleop status=%d body=%s", code, string(rawBody))
		}
		curFrames := obs.latestFrames(rover.VehicleID)
		if len(curFrames) > 0 {
			last := curFrames[len(curFrames)-1]
			speed := math.Hypot(last.NEDVel[0], last.NEDVel[1])
			disp := math.Hypot(last.NEDXYZ[0]-baseNED[0], last.NEDXYZ[1]-baseNED[1])
			if speed > peakSpeed {
				peakSpeed = speed
			}
			if speed > 0.6 && disp > 0.2 {
				moving = true
				break
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(teleopStreamInterval):
		}
	}
	if !moving {
		return 0, fmt.Errorf("sitldrift: Rover #2 did not accelerate under BODY_NED teleop (peak_speed=%.3f m/s)", peakSpeed)
	}

	if _, err := submitCommand(control.CommandRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
		Action:    control.ActionHoldPosition,
	}, true); err != nil {
		return 0, err
	}
	if err := awaitVehiclePredicates(rover.SysID, "Rover hold-position / companion-autonomous confirmed", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	}); err != nil {
		return 0, err
	}
	if err := awaitHorizontalRest(obs, rover.VehicleID, 0.25, physicsTimeout, "Rover #2 hold-position stop", pollUntil); err != nil {
		return 0, err
	}
	return peakSpeed, nil
}

func qualifyQuadTeleopAndDeadman(
	ctx context.Context,
	httpClient *http.Client,
	baseURL string,
	gqlURL string,
	obs *wsStreamObserver,
	quad DomainSummary,
	engageObs teleopEngageObservation,
	physicsTimeout time.Duration,
	pollUntil func(time.Duration, string, func() (bool, error)) error,
) ([3]float64, float64, bool, error) {
	if err := awaitHorizontalRest(obs, quad.VehicleID, 0.25, physicsTimeout, "Quadcopter #1 pre-teleop rest", pollUntil); err != nil {
		return [3]float64{}, 0, false, err
	}
	baseFrames := obs.latestFrames(quad.VehicleID)
	baseNED := baseFrames[len(baseFrames)-1].NEDXYZ
	streamStartEventIdx := len(obs.events(quad.VehicleID))

	deadline := time.Now().Add(physicsTimeout)
	var (
		peakVel       [3]float64
		seq           uint64
		tracking      bool
		sawUnclamped  bool
		lastGraphPoll time.Time
	)
	for time.Now().Before(deadline) {
		seq++
		req := buildTeleopNudge(quad, "sitldrift-quad-1", seq, engageObs, control.FrameLocalNED, 3.0, -1.5, 0.0, 0.2)
		code, rawBody, err := postJSON(ctx, httpClient, baseURL, control.TeleopFrontDoorPath, req)
		if err != nil {
			return [3]float64{}, 0, false, err
		}
		if code != http.StatusOK {
			return [3]float64{}, 0, false, fmt.Errorf("sitldrift: Quadcopter #1 POST /control/teleop status=%d body=%s", code, string(rawBody))
		}

		streamEvents := obs.events(quad.VehicleID)[streamStartEventIdx:]
		if len(streamEvents) > 0 {
			sawUnclamped = !streamEvents[len(streamEvents)-1].Flags.TeleopDeadmanClamped
		} else if !sawUnclamped && seq >= 2 && time.Since(lastGraphPoll) >= 120*time.Millisecond {
			lastGraphPoll = time.Now()
			if tr, gErr := queryEntityTriples(ctx, httpClient, gqlURL, quad.EntityID); gErr == nil {
				if clamped, ok := extractDeadmanClampedFlag(tr[uxsvocab.PredicateHealthFlags]); ok && !clamped {
					sawUnclamped = true
				}
			}
		}

		curFrames := obs.latestFrames(quad.VehicleID)
		if len(curFrames) > 0 {
			last := curFrames[len(curFrames)-1]
			if math.Hypot(last.NEDVel[0], last.NEDVel[1]) > math.Hypot(peakVel[0], peakVel[1]) {
				peakVel = last.NEDVel
			}
			dN := last.NEDXYZ[0] - baseNED[0]
			dE := last.NEDXYZ[1] - baseNED[1]
			if last.NEDVel[0] > 0.8 && last.NEDVel[1] < -0.4 && dN > 0.2 && dE < -0.1 && sawUnclamped {
				tracking = true
				break
			}
		}
		select {
		case <-ctx.Done():
			return [3]float64{}, 0, false, ctx.Err()
		case <-time.After(teleopStreamInterval):
		}
	}
	if !tracking {
		return [3]float64{}, 0, false, fmt.Errorf(
			"sitldrift: Quadcopter #1 failed to establish active unclamped LOCAL_NED [3.0, -1.5] teleop (peak_vel=%v saw_unclamped=%v)",
			peakVel,
			sawUnclamped,
		)
	}

	// Record event watermark strictly at stream termination while unclamped so any earlier
	// mode-selection clamp before or at stream start cannot satisfy the post-stream clamp check.
	postStreamEventIdx, postStreamObsRev := obs.blackoutWatermark(quad.VehicleID)

	if err := awaitHorizontalRest(obs, quad.VehicleID, 0.25, physicsTimeout, "Quadcopter #1 stalled-nudge deadman rest", pollUntil); err != nil {
		return [3]float64{}, 0, false, err
	}
	var permanentQuadErr error
	quadPollErr := pollUntil(physicsTimeout, "Quadcopter #1 post-stream unclamped-to-clamped teleop_deadman_clamped transition", func() (bool, error) {
		if permanentQuadErr != nil {
			return true, nil
		}
		postEvents := obs.events(quad.VehicleID)[postStreamEventIdx:]
		sawPostClampEvent := false
		for _, ev := range postEvents {
			if ev.ObservationRev <= postStreamObsRev {
				continue
			}
			if !ev.Armed {
				permanentQuadErr = fmt.Errorf(
					"sitldrift: Quadcopter #1 unexpectedly disarmed during deadman clamp window at observation_rev=%d",
					ev.ObservationRev,
				)
				return true, nil
			}
			if ev.Flags.TeleopDeadmanClamped {
				sawPostClampEvent = true
			}
		}
		if !sawPostClampEvent {
			return false, errors.New("no post-stream WS #1 TransitionEvent observed teleop_deadman_clamped=true")
		}
		triples, gErr := queryEntityTriples(ctx, httpClient, gqlURL, quad.EntityID)
		if gErr != nil {
			return false, gErr
		}
		if armed, armedOK := triples[uxsvocab.PredicateHealthArmed].(bool); !armedOK || !armed {
			permanentQuadErr = fmt.Errorf(
				"sitldrift: Quadcopter #1 unexpectedly disarmed in GraphQL ENTITY_STATES during deadman clamp (armed=%v present=%v)",
				armed,
				armedOK,
			)
			return true, nil
		}
		clamped, ok := extractDeadmanClampedFlag(triples[uxsvocab.PredicateHealthFlags])
		if !ok || !clamped {
			return false, fmt.Errorf("GraphQL uxs.health.flags teleop_deadman_clamped = (%v, %v), want true", clamped, ok)
		}
		return true, nil
	})
	if permanentQuadErr != nil {
		return [3]float64{}, 0, false, permanentQuadErr
	}
	if quadPollErr != nil {
		return [3]float64{}, 0, false, quadPollErr
	}

	restFrames := obs.latestFrames(quad.VehicleID)
	lastRest := restFrames[len(restFrames)-1]
	return peakVel, math.Hypot(lastRest.NEDVel[0], lastRest.NEDVel[1]), true, nil
}

type boatQualificationResult struct {
	driftVel      [3]float64
	preFailsafes  int
	postFailsafes int
	evidenceKind  string
}

func qualifyBoatFaultsAndArmLifecycle(
	ctx context.Context,
	httpClient *http.Client,
	baseURL string,
	gqlURL string,
	obs *wsStreamObserver,
	boat DomainSummary,
	engageObs teleopEngageObservation,
	requireDirectP4 bool,
	physicsTimeout time.Duration,
	pollUntil func(time.Duration, string, func() (bool, error)) error,
	submitCommand func(control.CommandRequest, bool) (string, error),
	awaitVehiclePredicates func(uint8, string, func(map[string]any) (bool, error)) error,
	selectModeTeleopAndAwaitObs func(DomainSummary) (teleopEngageObservation, error),
) (boatQualificationResult, error) {
	// 1. Drive SurfaceBoat #3 under sustained #84 teleop through launch dwell so the vehicle
	// is launched/underway before P4 companion blackout (preventing pre-launch safety disarm).
	baseFrames := obs.latestFrames(boat.VehicleID)
	if len(baseFrames) == 0 {
		return boatQualificationResult{}, errors.New("sitldrift: missing baseline WS #1 frames for SurfaceBoat #3")
	}
	launchBaseNED := baseFrames[len(baseFrames)-1].NEDXYZ
	launchStart := time.Now()
	launchDeadline := launchStart.Add(physicsTimeout)
	var (
		launchSeq uint64
		launched  bool
	)
	for time.Now().Before(launchDeadline) {
		launchSeq++
		req := buildTeleopNudge(boat, "sitldrift-boat-launch", launchSeq, engageObs, control.FrameBodyNED, 2.5, 0.0, 0.0, 0.0)
		code, rawBody, err := postJSON(ctx, httpClient, baseURL, control.TeleopFrontDoorPath, req)
		if err != nil {
			return boatQualificationResult{}, err
		}
		if code != http.StatusOK {
			return boatQualificationResult{}, fmt.Errorf("sitldrift: SurfaceBoat #3 launch-dwell teleop status=%d body=%s", code, string(rawBody))
		}
		curFrames := obs.latestFrames(boat.VehicleID)
		if len(curFrames) > 0 {
			last := curFrames[len(curFrames)-1]
			speed := math.Hypot(last.NEDVel[0], last.NEDVel[1])
			disp := math.Hypot(last.NEDXYZ[0]-launchBaseNED[0], last.NEDXYZ[1]-launchBaseNED[1])
			if time.Since(launchStart) >= boatLaunchMinDwell && speed > 0.5 && disp > 0.3 {
				launched = true
				break
			}
		}
		select {
		case <-ctx.Done():
			return boatQualificationResult{}, ctx.Err()
		case <-time.After(teleopStreamInterval):
		}
	}
	if !launched {
		return boatQualificationResult{}, errors.New("sitldrift: SurfaceBoat #3 did not complete pre-blackout launch-dwell motion")
	}

	stopCode, stopBody, err := postJSON(ctx, httpClient, baseURL, control.TeleopFrontDoorPath, control.TeleopRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Session:   "sitldrift-boat-launch",
		Stop:      true,
	})
	if err != nil {
		return boatQualificationResult{}, err
	}
	if stopCode != http.StatusOK {
		return boatQualificationResult{}, fmt.Errorf("sitldrift: SurfaceBoat #3 launch stop status=%d body=%s", stopCode, string(stopBody))
	}
	if err := awaitHorizontalRest(obs, boat.VehicleID, 0.35, physicsTimeout, "SurfaceBoat #3 post-launch-dwell settle", pollUntil); err != nil {
		return boatQualificationResult{}, err
	}

	// 2. Apply [1.8, -2.4] m/s cross-current and verify ambient [North, -East] drift with zero teleop nudges.
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionSITLCrossCurrent,
		Param1:    1.8,
		Param2:    -2.4,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}

	awaitBoatDrift := func(desc string) ([3]float64, error) {
		var observed [3]float64
		startCount := obs.frameCount(boat.VehicleID)
		err := pollUntil(physicsTimeout, desc, func() (bool, error) {
			frames := obs.latestFrames(boat.VehicleID)
			if obs.frameCount(boat.VehicleID) <= startCount || len(frames) == 0 {
				return false, nil
			}
			last := frames[len(frames)-1]
			speed := math.Hypot(last.NEDVel[0], last.NEDVel[1])
			dotAlign := 0.0
			if speed > 0 {
				dotAlign = (last.NEDVel[0]*1.8 + last.NEDVel[1]*(-2.4)) / (speed * 3.0)
			}
			if last.NEDVel[0] > 0.45 && last.NEDVel[1] < -0.60 && speed > 0.75 && dotAlign > 0.90 {
				observed = last.NEDVel
				return true, nil
			}
			return false, fmt.Errorf("latest boat vel=%v (speed=%.3f align=%.3f)", last.NEDVel, speed, dotAlign)
		})
		return observed, err
	}

	driftVel, err := awaitBoatDrift("SurfaceBoat #3 [1.8, -2.4] m/s cross-current drift")
	if err != nil {
		return boatQualificationResult{}, err
	}

	preTriples, err := queryEntityTriples(ctx, httpClient, gqlURL, boat.EntityID)
	if err != nil {
		return boatQualificationResult{}, err
	}
	if preArmed, ok := preTriples[uxsvocab.PredicateHealthArmed].(bool); !ok || !preArmed {
		return boatQualificationResult{}, fmt.Errorf("sitldrift: SurfaceBoat #3 not armed prior to companion blackout (armed=%v present=%v)", preArmed, ok)
	}
	preFailsafes := asInt(preTriples[uxsvocab.PredicateHealthFailsafes])
	preEventIdx, preObsRev := obs.blackoutWatermark(boat.VehicleID)

	// 3. 350 ms companion blackout: require real measured failsafe counter increase (fsNow > preFailsafes),
	// ordered post-command fault onset (direct P4 or trunk-unhealthy) -> fresh P2 companion-teleop recovery,
	// and ARMED preserved throughout (permanently rejecting any interim WS or GraphQL disarm across polls).
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionSITLCompanionBlackout,
		Param1:    350,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}

	var (
		measuredFailsafes    int
		evidenceKind         string
		permanentBlackoutErr error
	)
	blackoutPollErr := pollUntil(physicsTimeout, "SurfaceBoat #3 350 ms blackout counter increase and ordered P2 recovery", func() (bool, error) {
		if permanentBlackoutErr != nil {
			return true, nil
		}
		postEvents := obs.events(boat.VehicleID)[preEventIdx:]
		_, orderedOK, fatalEvErr := EvaluateOrderedBlackoutHistory(postEvents, preObsRev)
		if fatalEvErr != nil {
			permanentBlackoutErr = fatalEvErr
			return true, nil
		}

		triples, gErr := queryEntityTriples(ctx, httpClient, gqlURL, boat.EntityID)
		if gErr != nil {
			return false, gErr
		}
		if armed, armedOK := triples[uxsvocab.PredicateHealthArmed].(bool); !armedOK || !armed {
			permanentBlackoutErr = fmt.Errorf(
				"sitldrift: SurfaceBoat #3 unexpectedly disarmed in GraphQL ENTITY_STATES during companion blackout (armed=%v present=%v)",
				armed,
				armedOK,
			)
			return true, nil
		}
		fsNow := asInt(triples[uxsvocab.PredicateHealthFailsafes])
		if fsNow <= preFailsafes {
			return false, fmt.Errorf("failsafe counter did not increment (got %d, pre %d)", fsNow, preFailsafes)
		}
		if triples[uxsvocab.PredicateAuthorityState] != uxsvocab.AuthorityCompanionTeleop {
			return false, fmt.Errorf("current authority = %v, waiting for companion-teleop recovery", triples[uxsvocab.PredicateAuthorityState])
		}
		trunkHealthy, trunkOK := extractTrunkHealthyFlag(triples[uxsvocab.PredicateHealthFlags])
		if !trunkOK || !trunkHealthy {
			return false, fmt.Errorf("companion_trunk_healthy = (%v, %v), want true after recovery", trunkHealthy, trunkOK)
		}
		if !orderedOK {
			return false, errors.New("waiting for ordered post-blackout fault-onset -> companion-teleop recovery events")
		}

		latestPostEvents := obs.events(boat.VehicleID)[preEventIdx:]
		evKindFinal, orderedFinalOK, fatalFinalErr := EvaluateOrderedBlackoutHistory(latestPostEvents, preObsRev)
		if fatalFinalErr != nil {
			permanentBlackoutErr = fatalFinalErr
			return true, nil
		}
		if !orderedFinalOK {
			return false, errors.New("waiting for ordered post-blackout fault-onset -> companion-teleop recovery events")
		}
		measuredFailsafes = fsNow
		evidenceKind = evKindFinal
		return true, nil
	})
	if permanentBlackoutErr != nil {
		return boatQualificationResult{}, permanentBlackoutErr
	}
	if blackoutPollErr != nil {
		return boatQualificationResult{}, blackoutPollErr
	}
	if requireDirectP4 && evidenceKind != BlackoutEvidenceDirectP4 {
		return boatQualificationResult{}, fmt.Errorf(
			"sitldrift: SurfaceBoat #3 blackout required %s observation, got %s",
			BlackoutEvidenceDirectP4,
			evidenceKind,
		)
	}

	// Re-select mode-teleop without re-applying sitl-cross-current to verify [1.8, -2.4] drift persisted across blackout.
	if _, err := selectModeTeleopAndAwaitObs(boat); err != nil {
		return boatQualificationResult{}, err
	}
	if _, err := awaitBoatDrift("SurfaceBoat #3 preserved [1.8, -2.4] drift after blackout recovery"); err != nil {
		return boatQualificationResult{}, err
	}

	// 4. Inject P1 CRSF override (param1 = 1), verify teleop refusal (409), then restore P2 (param1 = 0) and confirm drift persists.
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionSITLCRSFOverride,
		Param1:    1,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}
	if err := awaitVehiclePredicates(boat.SysID, "direct-crsf-override P1 active", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityDirectCRSFOverride, nil
	}); err != nil {
		return boatQualificationResult{}, err
	}
	p1Code, p1Body, err := postJSON(ctx, httpClient, baseURL, control.TeleopFrontDoorPath, control.TeleopRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Frame:     control.FrameLocalNED,
		Vx:        1.0,
		Engage:    true,
	})
	if err != nil {
		return boatQualificationResult{}, err
	}
	if p1Code != http.StatusConflict ||
		(!strings.Contains(string(p1Body), "authority_not_teleop") && !strings.Contains(string(p1Body), "authority_preempted")) ||
		!strings.Contains(string(p1Body), uxsvocab.AuthorityDirectCRSFOverride) {
		return boatQualificationResult{}, fmt.Errorf("SurfaceBoat #3 teleop under P1 CRSF = (%d, %s), want 409 direct-crsf-override refusal", p1Code, string(p1Body))
	}

	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionSITLCRSFOverride,
		Param1:    0,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}
	if err := awaitVehiclePredicates(boat.SysID, "companion-teleop P2 restored with armed == true", func(tr map[string]any) (bool, error) {
		armed, _ := tr[uxsvocab.PredicateHealthArmed].(bool)
		return armed && tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionTeleop, nil
	}); err != nil {
		return boatQualificationResult{}, err
	}
	if _, err := selectModeTeleopAndAwaitObs(boat); err != nil {
		return boatQualificationResult{}, err
	}
	if _, err := awaitBoatDrift("SurfaceBoat #3 preserved [1.8, -2.4] drift after CRSF P1->P2 toggle"); err != nil {
		return boatQualificationResult{}, err
	}

	// 5. Reset cross-current to [0, 0], verify decay to rest, disarm (checking armed==false and 409 refusal
	// without requiring ModeDisarmed), re-establish neutral hold, and re-arm.
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionSITLCrossCurrent,
		Param1:    0,
		Param2:    0,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}
	if err := awaitHorizontalRest(obs, boat.VehicleID, 0.25, physicsTimeout, "SurfaceBoat #3 [0, 0] current reset decay", pollUntil); err != nil {
		return boatQualificationResult{}, err
	}

	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionDisarm,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}
	if err := awaitVehiclePredicates(boat.SysID, "uxs.health.armed == false", func(tr map[string]any) (bool, error) {
		armed, armedOK := tr[uxsvocab.PredicateHealthArmed].(bool)
		return armedOK && !armed, nil
	}); err != nil {
		return boatQualificationResult{}, err
	}
	disarmedCode, _, err := postJSON(ctx, httpClient, baseURL, control.TeleopFrontDoorPath, control.TeleopRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Frame:     control.FrameLocalNED,
		Vx:        1.0,
		Engage:    true,
	})
	if err != nil {
		return boatQualificationResult{}, err
	}
	if disarmedCode != http.StatusConflict {
		return boatQualificationResult{}, fmt.Errorf("SurfaceBoat #3 teleop while disarmed status=%d, want 409", disarmedCode)
	}

	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionHoldPosition,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}
	if err := awaitVehiclePredicates(boat.SysID, "pre-rearm hold-position / companion-autonomous", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	}); err != nil {
		return boatQualificationResult{}, err
	}

	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionArm,
	}, true); err != nil {
		return boatQualificationResult{}, err
	}
	if err := awaitVehiclePredicates(boat.SysID, "re-armed state", func(tr map[string]any) (bool, error) {
		armed, _ := tr[uxsvocab.PredicateHealthArmed].(bool)
		return armed, nil
	}); err != nil {
		return boatQualificationResult{}, err
	}

	return boatQualificationResult{
		driftVel:      driftVel,
		preFailsafes:  preFailsafes,
		postFailsafes: measuredFailsafes,
		evidenceKind:  evidenceKind,
	}, nil
}

func latestGlobalOriginLLA(
	obs *wsStreamObserver,
	vehicleID string,
	timeout time.Duration,
	pollUntil func(time.Duration, string, func() (bool, error)) error,
) ([3]float64, error) {
	var out [3]float64
	err := pollUntil(timeout, fmt.Sprintf("%s fresh #33 GLOBAL_POSITION_INT sample", vehicleID), func() (bool, error) {
		frames := obs.latestFrames(vehicleID)
		for i := len(frames) - 1; i >= 0; i-- {
			f := frames[i]
			if f.HasGlobalPos && allFinite3(f.LatLonAlt) {
				out = f.LatLonAlt
				return true, nil
			}
		}
		return false, nil
	})
	return out, err
}

func deriveNorthWaypoint(originLLA [3]float64, northOffsetM float64, frame string, altM, radiusM float64, yawDeg *float64) (control.MissionWaypoint, error) {
	lla, err := mocksitl.LocalNEDToLLA([3]float64{northOffsetM, 0, 0}, originLLA)
	if err != nil {
		return control.MissionWaypoint{}, err
	}
	return control.MissionWaypoint{
		Frame:         frame,
		LatE7:         int32(math.Round(lla[0] * 1e7)),
		LonE7:         int32(math.Round(lla[1] * 1e7)),
		AltM:          altM,
		AcceptRadiusM: radiusM,
		YawDeg:        yawDeg,
	}, nil
}

func qualifyRover2DMissionLifecycle(
	ctx context.Context,
	httpClient *http.Client,
	baseURL string,
	obs *wsStreamObserver,
	rover DomainSummary,
	stageTimeout time.Duration,
	physicsTimeout time.Duration,
	pollUntil func(time.Duration, string, func() (bool, error)) error,
	submitCommand func(control.CommandRequest, bool) (string, error),
	awaitVehiclePredicates func(uint8, string, func(map[string]any) (bool, error)) error,
) error {
	// Ensure Rover #2 starts stationary in hold-position before sampling live #33 origin.
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
		Action:    control.ActionHoldPosition,
	}, true); err != nil {
		return err
	}
	if err := awaitVehiclePredicates(rover.SysID, "Rover #2 pre-mission hold-position / companion-autonomous", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	}); err != nil {
		return err
	}
	if err := awaitHorizontalRest(obs, rover.VehicleID, 0.25, physicsTimeout, "Rover #2 pre-mission rest", pollUntil); err != nil {
		return err
	}

	curLLA, err := latestGlobalOriginLLA(obs, rover.VehicleID, stageTimeout, pollUntil)
	if err != nil {
		return err
	}
	yaw90 := 90.0
	wp0, err := deriveNorthWaypoint(curLLA, 3.0, control.MissionFrameGlobalRelativeAltInt, 2.5, 0.8, nil)
	if err != nil {
		return err
	}
	wp1, err := deriveNorthWaypoint(curLLA, 6.0, control.MissionFrameGlobalInt, math.Round(curLLA[2])+1.5, 0.8, &yaw90)
	if err != nil {
		return err
	}

	// 1. Upload 2-waypoint plan -> SKG projects not-started, seq=0, total=2, reachedseq=-1.
	upCode, upRaw, err := postJSON(ctx, httpClient, baseURL, control.MissionUploadFrontDoorPath, control.MissionUploadRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
		Items:     []control.MissionWaypoint{wp0, wp1},
	})
	if err != nil {
		return err
	}
	if upCode != http.StatusOK {
		return fmt.Errorf("sitldrift: Rover #2 mission upload status=%d body=%s", upCode, string(upRaw))
	}
	if err := awaitVehiclePredicates(rover.SysID, "uploaded not-started 2-waypoint mission", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateNotStarted &&
			HasExactInt(tr, uxsvocab.PredicateMissionSeq, 0) &&
			HasExactInt(tr, uxsvocab.PredicateMissionTotal, 2) &&
			HasExactInt(tr, uxsvocab.PredicateMissionReachedSeq, -1), nil
	}); err != nil {
		return err
	}

	// 2. Rover-only lossless download round-trip (seq, frame, degE7, alt_m, accept_radius_m, nil <-> NaN and finite yaw_deg).
	dlCode, dlRaw, err := postJSON(ctx, httpClient, baseURL, control.MissionDownloadFrontDoorPath, control.MissionDownloadRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
	})
	if err != nil {
		return err
	}
	if dlCode != http.StatusOK {
		return fmt.Errorf("sitldrift: Rover #2 mission download status=%d body=%s", dlCode, string(dlRaw))
	}
	var dlEnv control.Envelope[control.MissionDownloadResult]
	if err := json.Unmarshal(dlRaw, &dlEnv); err != nil || !dlEnv.OK || dlEnv.Result == nil || dlEnv.Result.Count != 2 || len(dlEnv.Result.Items) != 2 {
		return fmt.Errorf("sitldrift: Rover #2 decode mission download: err=%v body=%s", err, string(dlRaw))
	}
	got0, got1 := dlEnv.Result.Items[0], dlEnv.Result.Items[1]
	if got0.Seq == nil || *got0.Seq != 0 ||
		got0.Frame != wp0.Frame || got0.LatE7 != wp0.LatE7 || got0.LonE7 != wp0.LonE7 ||
		math.Abs(got0.AltM-wp0.AltM) > 1e-4 ||
		got0.YawDeg != nil || math.Abs(got0.AcceptRadiusM-wp0.AcceptRadiusM) > 1e-4 {
		return fmt.Errorf("sitldrift: Rover #2 downloaded item[0] = %+v, want %+v (seq=0, nil yaw_deg)", got0, wp0)
	}
	if got1.Seq == nil || *got1.Seq != 1 ||
		got1.Frame != wp1.Frame || got1.LatE7 != wp1.LatE7 || got1.LonE7 != wp1.LonE7 ||
		math.Abs(got1.AltM-wp1.AltM) > 1e-4 ||
		got1.YawDeg == nil || math.Abs(*got1.YawDeg-90.0) > 1e-4 || math.Abs(got1.AcceptRadiusM-wp1.AcceptRadiusM) > 1e-4 {
		return fmt.Errorf("sitldrift: Rover #2 downloaded item[1] = %+v, want %+v (seq=1, yaw_deg=90)", got1, wp1)
	}

	// 3. Start mission -> active + motion, verify Running #45 clear denial (409 mission_denied),
	//    observe explicit #46(0) progress, then execute manual mission-pause -> paused + rest.
	roverMissionEventStart := len(obs.events(rover.VehicleID))
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
		Action:    control.ActionMissionStart,
	}, false); err != nil {
		return err
	}
	if err := awaitVehiclePredicates(rover.SysID, "mission active", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateActive &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	}); err != nil {
		return err
	}

	denyCode, denyRaw, err := postJSON(ctx, httpClient, baseURL, control.MissionClearFrontDoorPath, control.MissionClearRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
	})
	if err != nil {
		return err
	}
	if denyCode != http.StatusConflict || !strings.Contains(string(denyRaw), "mission_denied") {
		return fmt.Errorf("sitldrift: Rover #2 clear while Running = (%d, %s), want 409 mission_denied", denyCode, string(denyRaw))
	}

	var roverOrderErr error
	roverStep0Err := pollUntil(physicsTimeout, "Rover #2 #46(0) waypoint 0 reached", func() (bool, error) {
		seen0, _, ordErr := EvaluateOrderedMissionItemReached(obs.events(rover.VehicleID)[roverMissionEventStart:])
		if ordErr != nil {
			roverOrderErr = ordErr
			return true, nil
		}
		if !seen0 {
			return false, nil
		}
		triples, gErr := queryEntityTriples(ctx, httpClient, baseURL+"/graph-gateway/graphql", rover.EntityID)
		if gErr != nil {
			return false, gErr
		}
		return HasExactInt(triples, uxsvocab.PredicateMissionReachedSeq, 0) &&
			HasExactInt(triples, uxsvocab.PredicateMissionSeq, 1), nil
	})
	if roverOrderErr != nil {
		return roverOrderErr
	}
	if roverStep0Err != nil {
		return roverStep0Err
	}

	if _, err := submitCommand(control.CommandRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
		Action:    control.ActionMissionPause,
	}, false); err != nil {
		return err
	}
	if err := awaitVehiclePredicates(rover.SysID, "manual mission-pause -> paused / hold-position", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStatePaused &&
			tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous &&
			HasExactInt(tr, uxsvocab.PredicateMissionReachedSeq, 0), nil
	}); err != nil {
		return err
	}
	if err := awaitHorizontalRest(obs, rover.VehicleID, 0.25, physicsTimeout, "Rover #2 manual mission-pause rest", pollUntil); err != nil {
		return err
	}

	// 4. Resume via mission-continue -> ordered #46(0) then #46(1) + complete + hold-position rest, then clear -> no-mission (total=65535) and empty download.
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
		Action:    control.ActionMissionContinue,
	}, true); err != nil {
		return err
	}
	roverStep1Err := pollUntil(physicsTimeout, "Rover #2 #46(1) + mission complete", func() (bool, error) {
		_, seen0Then1, ordErr := EvaluateOrderedMissionItemReached(obs.events(rover.VehicleID)[roverMissionEventStart:])
		if ordErr != nil {
			roverOrderErr = ordErr
			return true, nil
		}
		if !seen0Then1 {
			return false, nil
		}
		triples, gErr := queryEntityTriples(ctx, httpClient, baseURL+"/graph-gateway/graphql", rover.EntityID)
		if gErr != nil {
			return false, gErr
		}
		return triples[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateComplete &&
			HasExactInt(triples, uxsvocab.PredicateMissionReachedSeq, 1) &&
			triples[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			triples[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	})
	if roverOrderErr != nil {
		return roverOrderErr
	}
	if roverStep1Err != nil {
		return roverStep1Err
	}
	if err := awaitHorizontalRest(obs, rover.VehicleID, 0.25, physicsTimeout, "Rover #2 mission complete rest", pollUntil); err != nil {
		return err
	}

	clrCode, clrRaw, err := postJSON(ctx, httpClient, baseURL, control.MissionClearFrontDoorPath, control.MissionClearRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
	})
	if err != nil {
		return err
	}
	if clrCode != http.StatusOK {
		return fmt.Errorf("sitldrift: Rover #2 mission clear status=%d body=%s", clrCode, string(clrRaw))
	}
	if err := awaitVehiclePredicates(rover.SysID, "cleared no-mission (total=65535, reachedseq=-1)", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateNoMission &&
			HasExactInt(tr, uxsvocab.PredicateMissionTotal, 65535) &&
			HasExactInt(tr, uxsvocab.PredicateMissionSeq, 0) &&
			HasExactInt(tr, uxsvocab.PredicateMissionReachedSeq, -1), nil
	}); err != nil {
		return err
	}

	emptyCode, emptyRaw, err := postJSON(ctx, httpClient, baseURL, control.MissionDownloadFrontDoorPath, control.MissionDownloadRequest{
		VehicleID: rover.VehicleID,
		SysID:     rover.SysID,
	})
	if err != nil {
		return err
	}
	if emptyCode != http.StatusOK {
		return fmt.Errorf("sitldrift: Rover #2 post-clear download status=%d body=%s", emptyCode, string(emptyRaw))
	}
	var emptyEnv control.Envelope[control.MissionDownloadResult]
	if err := json.Unmarshal(emptyRaw, &emptyEnv); err != nil || !emptyEnv.OK || emptyEnv.Result == nil ||
		emptyEnv.Result.Count != 0 || len(emptyEnv.Result.Items) != 0 {
		return fmt.Errorf("sitldrift: Rover #2 post-clear download = (%+v, %v), want count=0 items=[]", emptyEnv, err)
	}
	return nil
}

func qualifySurfaceBoat2DMissionAndTakeover(
	ctx context.Context,
	httpClient *http.Client,
	baseURL string,
	obs *wsStreamObserver,
	boat DomainSummary,
	stageTimeout time.Duration,
	physicsTimeout time.Duration,
	pollUntil func(time.Duration, string, func() (bool, error)) error,
	submitCommand func(control.CommandRequest, bool) (string, error),
	awaitVehiclePredicates func(uint8, string, func(map[string]any) (bool, error)) error,
	selectModeTeleopAndAwaitObs func(DomainSummary) (teleopEngageObservation, error),
) error {
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionHoldPosition,
	}, true); err != nil {
		return err
	}
	if err := awaitVehiclePredicates(boat.SysID, "SurfaceBoat #3 pre-mission hold-position / companion-autonomous", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	}); err != nil {
		return err
	}
	if err := awaitHorizontalRest(obs, boat.VehicleID, 0.25, physicsTimeout, "SurfaceBoat #3 pre-mission rest", pollUntil); err != nil {
		return err
	}

	curLLA, err := latestGlobalOriginLLA(obs, boat.VehicleID, stageTimeout, pollUntil)
	if err != nil {
		return err
	}
	wp0, err := deriveNorthWaypoint(curLLA, 2.5, control.MissionFrameGlobalRelativeAltInt, 0, 0.8, nil)
	if err != nil {
		return err
	}
	wp1, err := deriveNorthWaypoint(curLLA, 4.5, control.MissionFrameGlobalRelativeAltInt, 0, 0.8, nil)
	if err != nil {
		return err
	}

	// 1. Upload 2-waypoint plan -> not-started, then mission-start -> active + Northward cruise motion.
	upCode, upRaw, err := postJSON(ctx, httpClient, baseURL, control.MissionUploadFrontDoorPath, control.MissionUploadRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Items:     []control.MissionWaypoint{wp0, wp1},
	})
	if err != nil {
		return err
	}
	if upCode != http.StatusOK {
		return fmt.Errorf("sitldrift: SurfaceBoat #3 mission upload status=%d body=%s", upCode, string(upRaw))
	}
	if err := awaitVehiclePredicates(boat.SysID, "uploaded not-started 2-waypoint mission", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateNotStarted &&
			HasExactInt(tr, uxsvocab.PredicateMissionSeq, 0) &&
			HasExactInt(tr, uxsvocab.PredicateMissionTotal, 2) &&
			HasExactInt(tr, uxsvocab.PredicateMissionReachedSeq, -1), nil
	}); err != nil {
		return err
	}

	boatMissionEventStart := len(obs.events(boat.VehicleID))
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionMissionStart,
	}, false); err != nil {
		return err
	}
	if err := awaitVehiclePredicates(boat.SysID, "mission active", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateActive &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	}); err != nil {
		return err
	}
	if err := pollUntil(physicsTimeout, "SurfaceBoat #3 active mission North velocity > 0.4 m/s", func() (bool, error) {
		frames := obs.latestFrames(boat.VehicleID)
		if len(frames) == 0 {
			return false, nil
		}
		return frames[len(frames)-1].NEDVel[0] > 0.4, nil
	}); err != nil {
		return err
	}

	// 2. SurfaceBoat-only active-run teleop takeover: switch mode-teleop directly while active (Running),
	//    stream #84 Eastward nudges, stop streaming for > 300 ms, and verify stationary hold-position /
	//    companion-autonomous with paused mission state and NO auto-resume.
	takeoverObs, err := selectModeTeleopAndAwaitObs(boat)
	if err != nil {
		return err
	}
	for seq := uint64(1); seq <= 4; seq++ {
		nudge := buildTeleopNudge(boat, "boat-mission-takeover", seq, takeoverObs, control.FrameLocalNED, 0.0, 1.2, 0.0, 0.0)
		code, raw, pErr := postJSON(ctx, httpClient, baseURL, control.TeleopFrontDoorPath, nudge)
		if pErr != nil {
			return pErr
		}
		if code != http.StatusOK {
			return fmt.Errorf("sitldrift: SurfaceBoat #3 takeover teleop seq=%d status=%d body=%s", seq, code, string(raw))
		}
		if seq < 4 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(teleopStreamInterval):
			}
		}
	}

	// Wait > 300 ms past bbops lease expiry without sending hold-position or mission-pause:
	// vehicle must settle into hold-position / companion-autonomous with mission state == paused at rest.
	if err := awaitVehiclePredicates(boat.SysID, "post-takeover release hold-position / companion-autonomous / paused", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStatePaused &&
			tr[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			tr[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	}); err != nil {
		return err
	}
	if err := awaitHorizontalRest(obs, boat.VehicleID, 0.25, physicsTimeout, "SurfaceBoat #3 post-takeover release rest", pollUntil); err != nil {
		return err
	}
	// Dwell > 300 ms after release rest to prove the vehicle does NOT auto-resume without mission-continue.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(340 * time.Millisecond):
	}
	postDwellTriples, err := queryEntityTriples(ctx, httpClient, baseURL+"/graph-gateway/graphql", boat.EntityID)
	if err != nil {
		return err
	}
	if postDwellTriples[uxsvocab.PredicateMissionState] != uxsvocab.MissionStatePaused ||
		postDwellTriples[uxsvocab.PredicateModeCompanion] != uxsvocab.ModeHoldPosition ||
		postDwellTriples[uxsvocab.PredicateAuthorityState] != uxsvocab.AuthorityCompanionAutonomous {
		return fmt.Errorf("sitldrift: SurfaceBoat #3 auto-resumed or left autonomous hold after >300ms takeover release: state=%v mode=%v auth=%v",
			postDwellTriples[uxsvocab.PredicateMissionState],
			postDwellTriples[uxsvocab.PredicateModeCompanion],
			postDwellTriples[uxsvocab.PredicateAuthorityState])
	}
	if err := awaitHorizontalRest(obs, boat.VehicleID, 0.25, physicsTimeout, "SurfaceBoat #3 stationary hold dwell check", pollUntil); err != nil {
		return err
	}

	// 3. Resume via mission-continue -> require observed ordered #46(0) (exact reachedseq == 0) then #46(1) + complete.
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionMissionContinue,
	}, false); err != nil {
		return err
	}
	var boatOrderErr error
	boatStep0Err := pollUntil(physicsTimeout, "SurfaceBoat #3 #46(0) waypoint 0 reached", func() (bool, error) {
		seen0, _, ordErr := EvaluateOrderedMissionItemReached(obs.events(boat.VehicleID)[boatMissionEventStart:])
		if ordErr != nil {
			boatOrderErr = ordErr
			return true, nil
		}
		if !seen0 {
			return false, nil
		}
		triples, gErr := queryEntityTriples(ctx, httpClient, baseURL+"/graph-gateway/graphql", boat.EntityID)
		if gErr != nil {
			return false, gErr
		}
		return HasExactInt(triples, uxsvocab.PredicateMissionReachedSeq, 0), nil
	})
	if boatOrderErr != nil {
		return boatOrderErr
	}
	if boatStep0Err != nil {
		return boatStep0Err
	}
	boatStep1Err := pollUntil(physicsTimeout, "SurfaceBoat #3 #46(1) + mission complete", func() (bool, error) {
		_, seen0Then1, ordErr := EvaluateOrderedMissionItemReached(obs.events(boat.VehicleID)[boatMissionEventStart:])
		if ordErr != nil {
			boatOrderErr = ordErr
			return true, nil
		}
		if !seen0Then1 {
			return false, nil
		}
		triples, gErr := queryEntityTriples(ctx, httpClient, baseURL+"/graph-gateway/graphql", boat.EntityID)
		if gErr != nil {
			return false, gErr
		}
		return triples[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateComplete &&
			HasExactInt(triples, uxsvocab.PredicateMissionReachedSeq, 1) &&
			triples[uxsvocab.PredicateModeCompanion] == uxsvocab.ModeHoldPosition &&
			triples[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityCompanionAutonomous, nil
	})
	if boatOrderErr != nil {
		return boatOrderErr
	}
	if boatStep1Err != nil {
		return boatStep1Err
	}

	// 4. SurfaceBoat-only mission-set-current(seq=-1, reset=1) resets complete -> paused (preserving current seq=1), then clear -> no-mission (65535).
	if _, err := submitCommand(control.CommandRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
		Action:    control.ActionMissionSetCurrent,
		Param1:    -1,
		Param2:    1,
	}, false); err != nil {
		return err
	}
	if err := awaitVehiclePredicates(boat.SysID, "mission-set-current(-1, 1) complete -> paused seq=1", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStatePaused &&
			HasExactInt(tr, uxsvocab.PredicateMissionSeq, 1), nil
	}); err != nil {
		return err
	}

	clrCode, clrRaw, err := postJSON(ctx, httpClient, baseURL, control.MissionClearFrontDoorPath, control.MissionClearRequest{
		VehicleID: boat.VehicleID,
		SysID:     boat.SysID,
	})
	if err != nil {
		return err
	}
	if clrCode != http.StatusOK {
		return fmt.Errorf("sitldrift: SurfaceBoat #3 mission clear status=%d body=%s", clrCode, string(clrRaw))
	}
	return awaitVehiclePredicates(boat.SysID, "cleared no-mission (total=65535, reachedseq=-1)", func(tr map[string]any) (bool, error) {
		return tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateNoMission &&
			HasExactInt(tr, uxsvocab.PredicateMissionTotal, 65535) &&
			HasExactInt(tr, uxsvocab.PredicateMissionSeq, 0) &&
			HasExactInt(tr, uxsvocab.PredicateMissionReachedSeq, -1), nil
	})
}

// EvaluateOrderedBlackoutHistory scans post-command WS #1 TransitionEvents in arrival
// order against cutoffRev:
//   - ignores observations at or older than cutoffRev (ObservationRev <= cutoffRev);
//   - permanently rejects any post-cutoff observation (ObservationRev > cutoffRev) reporting !Armed;
//   - skips out-of-order stale revisions (ObservationRev < maxSeenRev) so stale P4 observations
//     cannot upgrade an inferred recovery to direct-p4;
//   - requires recovery (Armed && Authority == companion-teleop && CompanionTrunkHealthy)
//     at an ObservationRev strictly greater than the latest preceding qualifying fault
//     (Authority == mcu-failsafe || !CompanionTrunkHealthy);
//   - reports BlackoutEvidenceDirectP4 strictly when Authority == mcu-failsafe preceded its
//     recovery in that fault window, and clears recovery if a later fault or non-P2 authority
//     follows without a newer recovery after it.
func EvaluateOrderedBlackoutHistory(events []mavlink.TransitionEvent, cutoffRev uint64) (string, bool, error) {
	var (
		maxSeenRev       uint64
		inFault          bool
		lastFaultRev     uint64
		faultHasDirectP4 bool
		recovered        bool
		evidenceKind     string
	)
	for _, ev := range events {
		if ev.ObservationRev <= cutoffRev {
			continue
		}
		if !ev.Armed {
			return "", false, fmt.Errorf(
				"sitldrift: SurfaceBoat #3 unexpectedly disarmed during companion blackout at observation_rev=%d (authority=%q kind=%q)",
				ev.ObservationRev,
				ev.Authority,
				ev.Kind,
			)
		}
		if ev.ObservationRev < maxSeenRev {
			continue
		}
		maxSeenRev = ev.ObservationRev

		isDirectP4 := ev.Authority == uxsvocab.AuthorityMCUFailsafe
		isTrunkDrop := !ev.Flags.CompanionTrunkHealthy
		if isDirectP4 || isTrunkDrop {
			if !inFault {
				inFault = true
				recovered = false
				evidenceKind = ""
				faultHasDirectP4 = isDirectP4
			} else if isDirectP4 {
				faultHasDirectP4 = true
			}
			lastFaultRev = ev.ObservationRev
			continue
		}

		if inFault {
			if ev.ObservationRev > lastFaultRev &&
				ev.Authority == uxsvocab.AuthorityCompanionTeleop &&
				ev.Flags.CompanionTrunkHealthy {
				inFault = false
				recovered = true
				if faultHasDirectP4 {
					evidenceKind = BlackoutEvidenceDirectP4
				} else {
					evidenceKind = BlackoutEvidenceInferredTrunkDrop
				}
			}
			continue
		}

		if recovered && ev.Authority != uxsvocab.AuthorityCompanionTeleop {
			recovered = false
			evidenceKind = ""
		}
	}
	if !recovered {
		return "", false, nil
	}
	return evidenceKind, true, nil
}

func extractDeadmanClampedFlag(raw any) (bool, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return false, false
	}
	v, ok := m["teleop_deadman_clamped"].(bool)
	return v, ok
}

func extractTrunkHealthyFlag(raw any) (bool, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return false, false
	}
	v, ok := m["companion_trunk_healthy"].(bool)
	return v, ok
}

func awaitHorizontalRest(
	obs *wsStreamObserver,
	vehicleID string,
	maxSpeedMPS float64,
	timeout time.Duration,
	desc string,
	pollUntil func(time.Duration, string, func() (bool, error)) error,
) error {
	startCount := obs.frameCount(vehicleID)
	return pollUntil(timeout, desc, func() (bool, error) {
		if obs.frameCount(vehicleID) < startCount+3 {
			return false, nil
		}
		frames := obs.latestFrames(vehicleID)
		if len(frames) < 3 {
			return false, nil
		}
		for _, f := range frames[len(frames)-3:] {
			speed := math.Hypot(f.NEDVel[0], f.NEDVel[1])
			if speed > maxSpeedMPS {
				return false, fmt.Errorf("horizontal speed %.3f m/s > %.3f m/s", speed, maxSpeedMPS)
			}
		}
		return true, nil
	})
}

func allFinite3(v [3]float64) bool {
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return false
		}
	}
	return true
}

func exactInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// HasExactInt reports whether tr[pred] is present and holds an exact integer equal to want
// (never treating a missing/nil predicate or fractional float64 as integer 0).
func HasExactInt(tr map[string]any, pred string, want int) bool {
	if tr == nil {
		return false
	}
	got, ok := exactInt(tr[pred])
	return ok && got == want
}

// EvaluateOrderedMissionItemReached scans WS #1 TransitionEvents in arrival order and reports
// whether #46 MISSION_ITEM_REACHED(seq=0) and then #46(seq=1) were observed, failing closed
// if #46(seq=1) arrives without a preceding #46(seq=0).
func EvaluateOrderedMissionItemReached(events []mavlink.TransitionEvent) (seen0, seen0Then1 bool, err error) {
	for _, ev := range events {
		if ev.Kind != mavlink.EventKindMissionItemReached || ev.Mission == nil {
			continue
		}
		switch ev.Mission.ReachedSeq {
		case 0:
			seen0 = true
		case 1:
			if !seen0 {
				return false, false, errors.New("sitldrift: observed #46 MISSION_ITEM_REACHED(seq=1) without preceding #46(seq=0)")
			}
			seen0Then1 = true
		}
	}
	return seen0, seen0Then1, nil
}

func asInt(v any) int {
	n, _ := exactInt(v)
	return n
}

func fetchControlStatus(ctx context.Context, client *http.Client, baseURL string) (*control.StatusResult, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+control.StatusFrontDoorPath, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Origin", baseURL)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, nil
	}
	var env control.Envelope[control.StatusResult]
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, resp.StatusCode, err
	}
	if !env.OK || env.Result == nil {
		return nil, resp.StatusCode, fmt.Errorf("GET /control/status envelope not ok: %s", string(raw))
	}
	return env.Result, resp.StatusCode, nil
}

func postJSON(ctx context.Context, client *http.Client, baseURL, route string, body any) (int, []byte, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+route, bytes.NewReader(encoded))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Origin", baseURL)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, raw, readErr
}

func queryEntityTriples(ctx context.Context, client *http.Client, gqlURL, entityID string) (map[string]any, error) {
	queryBody, err := json.Marshal(map[string]any{
		"query":     `query($id: String!) { entity(id: $id) { entity { triples { predicate object } } } }`,
		"variables": map[string]any{"id": entityID},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(queryBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GraphQL HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var decoded struct {
		Data struct {
			Entity *struct {
				Entity *struct {
					Triples []struct {
						Predicate string `json:"predicate"`
						Object    any    `json:"object"`
					} `json:"triples"`
				} `json:"entity"`
			} `json:"entity"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	if decoded.Data.Entity == nil || decoded.Data.Entity.Entity == nil {
		return nil, fmt.Errorf("entity %q not materialized in ENTITY_STATES", entityID)
	}
	out := make(map[string]any, len(decoded.Data.Entity.Entity.Triples))
	for _, tr := range decoded.Data.Entity.Entity.Triples {
		out[tr.Predicate] = tr.Object
	}
	return out, nil
}
