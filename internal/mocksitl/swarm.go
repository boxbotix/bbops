// SPDX-License-Identifier: MIT
// Copyright (c) 2026 C360Studio
// Copyright (c) 2026 boxbotix
// Command, target/parameter validation, teleop deadman expiry, and SITL fault-directive
// semantics adapted from boxbotix/bbstack (Apache-2.0 OR MIT, elected under MIT):
// crates/bbnav/src/mavlink.rs and crates/bbnav/src/sitl.rs
// @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b.

package mocksitl

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/uxsvocab"
)

const (
	// UpstreamBBStackCommit pins the boxbotix/bbstack revision whose MAVLink v2
	// command and SITL fault contract internal/mocksitl implements.
	UpstreamBBStackCommit = "327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b"

	// MinVehicles is the minimum supported synthetic swarm size.
	MinVehicles = 1
	// MaxVehicles is the maximum supported synthetic swarm size (1..=25).
	MaxVehicles = 25

	// DefaultTargetAddr is the default bbops MAVLink v2 UDP ingest endpoint.
	DefaultTargetAddr = "127.0.0.1:14550"
	// DefaultBindHost is the default local bind host for per-vehicle UDP peers.
	DefaultBindHost = "127.0.0.1"
	// DefaultVehicles is the default multi-domain swarm count (Quadcopter, Rover, SurfaceBoat).
	DefaultVehicles = 3
	// DefaultKinematicsHz is the default kinematic telemetry rate per vehicle (20 Hz).
	DefaultKinematicsHz = 20.0
	// DefaultHeartbeatHz is the default #0 HEARTBEAT emission rate per vehicle (1 Hz).
	DefaultHeartbeatHz = 1.0
	// DefaultDeadmanTimeout matches bbnav CommandMux's 300 ms teleop deadman clamp.
	DefaultDeadmanTimeout = 300 * time.Millisecond

	// MinKinematicsHz and MaxKinematicsHz bound per-vehicle kinematics cadence.
	MinKinematicsHz = 1.0
	MaxKinematicsHz = 50.0
	// MinHeartbeatHz and MaxHeartbeatHz bound per-vehicle #0 HEARTBEAT cadence.
	MinHeartbeatHz = 0.2
	MaxHeartbeatHz = 10.0

	// PositionTargetVelocityYawRateMask matches bbnav POSITION_TARGET_VELOCITY_YAW_RATE_MASK (0x07C7).
	PositionTargetVelocityYawRateMask uint16 = 0x07C7

	maxExactU32Ms = 16_777_216.0

	wgs84SemiMajorM     = 6378137.0
	wgs84Flattening     = 1.0 / 298.257223563
	wgs84EccentricitySq = wgs84Flattening * (2.0 - wgs84Flattening)

	defaultOriginLatDeg = 37.7749
	defaultOriginLonDeg = -122.4194
	defaultOriginAltM   = 10.0
)

// Config configures a deterministic pure-Go 0xB1 MAVLink v2 UDP vehicle swarm.
type Config struct {
	TargetAddr            string
	BindHost              string
	Vehicles              int
	StartSysID            uint8
	KinematicsHz          float64
	HeartbeatHz           float64
	DeadmanTimeout        time.Duration
	OriginLLA             [3]float64
	HasOriginLLA          bool
	LinkTier              mavcodec.LinkTier
	HasLinkTier           bool
	EmitInitialStatusText bool
	Now                   func() time.Time
}

// SwarmStats reports atomic TX/RX counters accumulated by a running Swarm.
type SwarmStats struct {
	SentDatagrams  uint64
	SentHeartbeats uint64
	SentKinematics uint64
	SentSysStatus  uint64
	SentStatusText uint64
	SentAcks       uint64
	ReceivedFrames uint64
	SendErrors     uint64
}

// VehicleSnapshot is a read-only copy of a simulated vehicle's current state.
type VehicleSnapshot struct {
	SysID             uint8
	Domain            mavcodec.VehicleDomain
	Armed             bool
	Authority         mavcodec.ControlAuthority
	Mode              mavcodec.CompanionMode
	LinkTier          mavcodec.LinkTier
	Flags             uxsvocab.HealthFlags
	NED               [3]float64
	Vel               [3]float64
	CmdVel            [3]float64
	CrossCurrentNED   [2]float64
	YawRateDegS       float64
	RollDeg           float64
	PitchDeg          float64
	YawDeg            float64
	FailsafeCount     uint16
	GCSHeartbeatCount int
	TeleopActive      bool
}

type resolvedConfig struct {
	targetAddr            *net.UDPAddr
	bindIP                net.IP
	vehicles              int
	startSysID            uint8
	kinematicsHz          float64
	heartbeatHz           float64
	deadmanTimeout        time.Duration
	originLLA             [3]float64
	linkTier              mavcodec.LinkTier
	emitInitialStatusText bool
	nowFn                 func() time.Time
}

func resolveConfig(cfg Config) (resolvedConfig, error) {
	targetStr := cfg.TargetAddr
	if targetStr == "" {
		targetStr = DefaultTargetAddr
	}
	targetAddr, err := net.ResolveUDPAddr("udp", targetStr)
	if err != nil {
		return resolvedConfig{}, fmt.Errorf("mocksitl: resolve target %q: %w", targetStr, err)
	}
	if targetAddr.Port <= 0 || targetAddr.Port > 65535 {
		return resolvedConfig{}, fmt.Errorf("mocksitl: target port %d out of range 1..65535", targetAddr.Port)
	}

	bindHost := cfg.BindHost
	if bindHost == "" {
		bindHost = DefaultBindHost
	}
	bindIP := net.ParseIP(bindHost)
	if bindIP == nil {
		return resolvedConfig{}, fmt.Errorf("mocksitl: invalid bind host %q", bindHost)
	}

	vehicles := cfg.Vehicles
	if vehicles == 0 {
		vehicles = DefaultVehicles
	}
	if vehicles < MinVehicles || vehicles > MaxVehicles {
		return resolvedConfig{}, fmt.Errorf("mocksitl: vehicles %d out of range [%d, %d]", vehicles, MinVehicles, MaxVehicles)
	}

	startSysID := cfg.StartSysID
	if startSysID == 0 {
		startSysID = 1
	}
	if int(startSysID)+vehicles-1 > 254 {
		return resolvedConfig{}, fmt.Errorf("mocksitl: sysid range %d..%d exceeds max vehicle sysid 254", startSysID, int(startSysID)+vehicles-1)
	}

	kinHz := cfg.KinematicsHz
	if kinHz == 0 {
		kinHz = DefaultKinematicsHz
	}
	if math.IsNaN(kinHz) || math.IsInf(kinHz, 0) || kinHz < MinKinematicsHz || kinHz > MaxKinematicsHz {
		return resolvedConfig{}, fmt.Errorf("mocksitl: kinematics_hz %v out of range [%v, %v]", kinHz, MinKinematicsHz, MaxKinematicsHz)
	}

	hbHz := cfg.HeartbeatHz
	if hbHz == 0 {
		hbHz = DefaultHeartbeatHz
	}
	if math.IsNaN(hbHz) || math.IsInf(hbHz, 0) || hbHz < MinHeartbeatHz || hbHz > MaxHeartbeatHz {
		return resolvedConfig{}, fmt.Errorf("mocksitl: heartbeat_hz %v out of range [%v, %v]", hbHz, MinHeartbeatHz, MaxHeartbeatHz)
	}

	deadman := cfg.DeadmanTimeout
	if deadman == 0 {
		deadman = DefaultDeadmanTimeout
	}
	if deadman < 0 {
		return resolvedConfig{}, fmt.Errorf("mocksitl: deadman_timeout %v must be positive", deadman)
	}

	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}
	if cfg.HasOriginLLA {
		origin = cfg.OriginLLA
	}
	if _, err := LocalNEDToLLA([3]float64{0, 0, 0}, origin); err != nil {
		return resolvedConfig{}, err
	}

	tier := mavcodec.LinkTierSITLLocal
	if cfg.HasLinkTier {
		if cfg.LinkTier > mavcodec.LinkTierMeshSupervisory {
			return resolvedConfig{}, fmt.Errorf("mocksitl: unsupported link tier %d", cfg.LinkTier)
		}
		tier = cfg.LinkTier
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return resolvedConfig{
		targetAddr:            targetAddr,
		bindIP:                bindIP,
		vehicles:              vehicles,
		startSysID:            startSysID,
		kinematicsHz:          kinHz,
		heartbeatHz:           hbHz,
		deadmanTimeout:        deadman,
		originLLA:             origin,
		linkTier:              tier,
		emitInitialStatusText: cfg.EmitInitialStatusText,
		nowFn:                 nowFn,
	}, nil
}

type simVehicle struct {
	sysid             uint8
	domain            mavcodec.VehicleDomain
	armed             bool
	authority         mavcodec.ControlAuthority
	mode              mavcodec.CompanionMode
	linkTier          mavcodec.LinkTier
	flags             uxsvocab.HealthFlags
	homeNED           [3]float64
	ned               [3]float64
	vel               [3]float64
	cruiseVel         [3]float64
	cmdVel            [3]float64
	crossCurrentNED   [2]float64
	yawRateDegS       float64
	rollDeg           float64
	pitchDeg          float64
	yawDeg            float64
	teleopActive      bool
	hasTeleopRx       bool
	lastTeleopAt      time.Time
	lastMotionAt      time.Time
	blackoutUntil     time.Time
	failsafeCount     uint16
	gcsHeartbeatCount int
	seq               uint8
	phaseRad          float64
	conn              *net.UDPConn
}

// Swarm manages 1..=25 deterministic 0xB1 MAVLink v2 UDP vehicle peers.
type Swarm struct {
	cfg          resolvedConfig
	sysids       []uint8
	mu           sync.Mutex
	vehicles     map[uint8]*simVehicle
	rxWg         sync.WaitGroup
	deadlineWake chan struct{}
	stopCh       chan struct{}
	doneCh       chan struct{}
	loopStarted  atomic.Bool
	stopOnce     sync.Once
	startedAt    time.Time

	sentDatagrams  atomic.Uint64
	sentHeartbeats atomic.Uint64
	sentKinematics atomic.Uint64
	sentSysStatus  atomic.Uint64
	sentStatusText atomic.Uint64
	sentAcks       atomic.Uint64
	receivedFrames atomic.Uint64
	sendErrors     atomic.Uint64
}

// Start validates cfg, binds one ephemeral loopback UDP socket per vehicle,
// emits an initial burst of 0xB1 telemetry, and runs independent heartbeat,
// kinematics, deadline, and inbound command loops until Stop or ctx cancellation.
func Start(ctx context.Context, cfg Config) (*Swarm, error) {
	if ctx == nil {
		return nil, errors.New("mocksitl: nil context")
	}
	resolved, err := resolveConfig(cfg)
	if err != nil {
		return nil, err
	}

	s := &Swarm{
		cfg:          resolved,
		sysids:       make([]uint8, 0, resolved.vehicles),
		vehicles:     make(map[uint8]*simVehicle, resolved.vehicles),
		deadlineWake: make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
		startedAt:    resolved.nowFn(),
	}

	for i := 0; i < resolved.vehicles; i++ {
		sysid := resolved.startSysID + uint8(i)
		vs := seedVehicle(i, sysid, resolved.linkTier)
		vs.lastMotionAt = s.startedAt
		conn, listenErr := net.ListenUDP("udp", &net.UDPAddr{IP: resolved.bindIP, Port: 0})
		if listenErr != nil {
			_ = s.Stop(context.Background())
			return nil, fmt.Errorf("mocksitl: open vehicle %d UDP socket: %w", sysid, listenErr)
		}
		vs.conn = conn
		s.sysids = append(s.sysids, sysid)
		s.vehicles[sysid] = vs
	}

	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		s.rxWg.Add(1)
		go s.readVehicleLoop(vs.sysid, vs.conn)
	}

	s.mu.Lock()
	bootErr := s.emitInitialBurstLocked()
	s.mu.Unlock()
	if bootErr != nil {
		_ = s.Stop(context.Background())
		return nil, bootErr
	}

	s.loopStarted.Store(true)
	go s.runLoop(ctx)
	return s, nil
}

// VehicleLocalAddr returns the bound local loopback UDP address of sysid's simulated vehicle socket.
func (s *Swarm) VehicleLocalAddr(sysid uint8) (netip.AddrPort, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok || vs == nil || vs.conn == nil {
		return netip.AddrPort{}, false
	}
	udpAddr, ok := vs.conn.LocalAddr().(*net.UDPAddr)
	if !ok || udpAddr == nil {
		return netip.AddrPort{}, false
	}
	ap := normalizeUDPAddrPort(udpAddr)
	return ap, ap.IsValid()
}

func seedVehicle(index int, sysid uint8, tier mavcodec.LinkTier) *simVehicle {
	healthy := uxsvocab.HealthFlags{
		ClockSyncLocked:       true,
		TeleopDeadmanClamped:  false,
		CRSFLinkHealthy:       true,
		CompanionTrunkHealthy: true,
	}
	row := float64(index / 5)
	col := float64(index % 5)
	baseN := (row - 2.0) * 35.0
	baseE := (col - 2.0) * 35.0
	phase := float64(index) * 0.45

	var vs *simVehicle
	switch index % 3 {
	case 0: // Quadcopter
		altDown := -(30.0 + float64(index/3)*6.0)
		vel := [3]float64{3.2, 1.4, 0.0}
		vs = &simVehicle{
			sysid:     sysid,
			domain:    mavcodec.DomainQuadcopter,
			armed:     true,
			authority: mavcodec.AuthorityCompanionAutonomous,
			mode:      mavcodec.ModeAutonomousVelocity,
			linkTier:  tier,
			flags:     healthy,
			ned:       [3]float64{baseN, baseE, altDown},
			cruiseVel: vel,
			rollDeg:   6.0,
			pitchDeg:  -4.0,
			phaseRad:  phase,
		}
	case 1: // Rover
		vel := [3]float64{1.8, 0.9, 0.0}
		vs = &simVehicle{
			sysid:     sysid,
			domain:    mavcodec.DomainRover,
			armed:     true,
			authority: mavcodec.AuthorityCompanionAutonomous,
			mode:      mavcodec.ModeAutonomousVelocity,
			linkTier:  tier,
			flags:     healthy,
			ned:       [3]float64{baseN, baseE, 0.0},
			cruiseVel: vel,
			rollDeg:   0.0,
			pitchDeg:  1.5,
			phaseRad:  phase,
		}
	default: // SurfaceBoat with deterministic cross-current crab angle
		surge := [3]float64{0.0, 3.2, 0.0}
		current := [2]float64{1.8, 0.0}
		vs = &simVehicle{
			sysid:           sysid,
			domain:          mavcodec.DomainSurfaceBoat,
			armed:           true,
			authority:       mavcodec.AuthorityCompanionAutonomous,
			mode:            mavcodec.ModeAutonomousVelocity,
			linkTier:        tier,
			flags:           healthy,
			ned:             [3]float64{baseN, baseE, 0.0},
			cruiseVel:       surge,
			crossCurrentNED: current,
			rollDeg:         2.5,
			pitchDeg:        1.0,
			yawDeg:          90.0,
			phaseRad:        phase,
		}
	}
	reanchorOrbitLocked(vs)
	recomputeEffectiveVelLocked(vs)
	return vs
}

func (s *Swarm) emitInitialBurstLocked() error {
	now := s.cfg.nowFn()
	if err := s.sendAllHeartbeatsLocked(); err != nil {
		return err
	}
	if err := s.sendAllKinematicsLocked(now); err != nil {
		return err
	}
	if !s.cfg.emitInitialStatusText {
		return nil
	}
	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		if err := s.sendFrameLocked(vs, mavcodec.StatusText{
			Severity: 6,
			Text:     fmt.Sprintf("mock-sitl sysid=%d %s online", vs.sysid, domainLabel(vs.domain)),
		}); err != nil {
			return err
		}
		s.sentStatusText.Add(1)
	}
	return nil
}

func domainLabel(d mavcodec.VehicleDomain) string {
	switch d {
	case mavcodec.DomainQuadcopter:
		return "quadcopter"
	case mavcodec.DomainRover:
		return "rover"
	case mavcodec.DomainSurfaceBoat:
		return "surface-boat"
	default:
		return "unknown"
	}
}

// SysIDs returns a copy of the ordered MAVLink system IDs managed by Swarm.
func (s *Swarm) SysIDs() []uint8 {
	out := make([]uint8, len(s.sysids))
	copy(out, s.sysids)
	return out
}

// Stats returns a snapshot of the Swarm's atomic TX/RX counters.
func (s *Swarm) Stats() SwarmStats {
	return SwarmStats{
		SentDatagrams:  s.sentDatagrams.Load(),
		SentHeartbeats: s.sentHeartbeats.Load(),
		SentKinematics: s.sentKinematics.Load(),
		SentSysStatus:  s.sentSysStatus.Load(),
		SentStatusText: s.sentStatusText.Load(),
		SentAcks:       s.sentAcks.Load(),
		ReceivedFrames: s.receivedFrames.Load(),
		SendErrors:     s.sendErrors.Load(),
	}
}

// VehicleState returns a read-only snapshot of sysid's simulated state.
func (s *Swarm) VehicleState(sysid uint8) (VehicleSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return VehicleSnapshot{}, false
	}
	return VehicleSnapshot{
		SysID:             vs.sysid,
		Domain:            vs.domain,
		Armed:             vs.armed,
		Authority:         vs.authority,
		Mode:              vs.mode,
		LinkTier:          vs.linkTier,
		Flags:             vs.flags,
		NED:               vs.ned,
		Vel:               vs.vel,
		CmdVel:            vs.cmdVel,
		CrossCurrentNED:   vs.crossCurrentNED,
		YawRateDegS:       vs.yawRateDegS,
		RollDeg:           vs.rollDeg,
		PitchDeg:          vs.pitchDeg,
		YawDeg:            vs.yawDeg,
		FailsafeCount:     vs.failsafeCount,
		GCSHeartbeatCount: vs.gcsHeartbeatCount,
		TeleopActive:      vs.teleopActive,
	}, true
}

// EmitStatusText sends an explicit #253 STATUSTEXT datagram from sysid.
func (s *Swarm) EmitStatusText(sysid uint8, severity uint8, text string) error {
	if len(text) == 0 || len(text) > mavcodec.MaxStatusTextBytes {
		return fmt.Errorf("mocksitl: statustext length %d out of range 1..%d", len(text), mavcodec.MaxStatusTextBytes)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	if err := s.sendFrameLocked(vs, mavcodec.StatusText{
		Severity: severity,
		Text:     text,
	}); err != nil {
		return err
	}
	s.sentStatusText.Add(1)
	return nil
}

// Stop halts simulation loops, closes all per-vehicle UDP sockets, and waits for
// reader goroutines to exit. It is safe to call more than once.
func (s *Swarm) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var stopErr error
	s.stopOnce.Do(func() {
		close(s.stopCh)
		if s.loopStarted.Load() {
			select {
			case <-s.doneCh:
			case <-ctx.Done():
				stopErr = ctx.Err()
			case <-time.After(3 * time.Second):
			}
		}
		s.mu.Lock()
		for _, vs := range s.vehicles {
			if vs.conn != nil {
				_ = vs.conn.Close()
			}
		}
		s.mu.Unlock()
		rxDone := make(chan struct{})
		go func() {
			s.rxWg.Wait()
			close(rxDone)
		}()
		select {
		case <-rxDone:
		case <-ctx.Done():
			if stopErr == nil {
				stopErr = ctx.Err()
			}
		case <-time.After(3 * time.Second):
		}
	})
	return stopErr
}

func (s *Swarm) signalDeadlineWake() {
	select {
	case s.deadlineWake <- struct{}{}:
	default:
	}
}

func (s *Swarm) runLoop(ctx context.Context) {
	defer close(s.doneCh)
	kinInterval := max(time.Millisecond, time.Duration(math.Round(float64(time.Second)/s.cfg.kinematicsHz)))
	hbInterval := max(time.Millisecond, time.Duration(math.Round(float64(time.Second)/s.cfg.heartbeatHz)))

	kinTicker := time.NewTicker(kinInterval)
	defer kinTicker.Stop()
	hbTicker := time.NewTicker(hbInterval)
	defer hbTicker.Stop()

	deadlineTimer := time.NewTimer(time.Hour)
	if !deadlineTimer.Stop() {
		select {
		case <-deadlineTimer.C:
		default:
		}
	}
	defer deadlineTimer.Stop()
	var deadlineCh <-chan time.Time

	armDeadlineLocked := func(now time.Time) {
		if !deadlineTimer.Stop() {
			select {
			case <-deadlineTimer.C:
			default:
			}
		}
		nextAt, hasDeadline := s.earliestDeadlineLocked()
		if !hasDeadline {
			deadlineCh = nil
			return
		}
		wait := nextAt.Sub(now)
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		deadlineTimer.Reset(wait)
		deadlineCh = deadlineTimer.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		case <-s.deadlineWake:
			now := s.cfg.nowFn()
			s.mu.Lock()
			s.checkDeadlinesLocked(now)
			armDeadlineLocked(now)
			s.mu.Unlock()
		case <-deadlineCh:
			now := s.cfg.nowFn()
			s.mu.Lock()
			s.checkDeadlinesLocked(now)
			armDeadlineLocked(now)
			s.mu.Unlock()
		case <-hbTicker.C:
			now := s.cfg.nowFn()
			s.mu.Lock()
			s.checkDeadlinesLocked(now)
			_ = s.sendAllHeartbeatsLocked()
			armDeadlineLocked(now)
			s.mu.Unlock()
		case <-kinTicker.C:
			now := s.cfg.nowFn()
			s.mu.Lock()
			s.checkDeadlinesLocked(now)
			s.advanceAllMotionLocked(now)
			_ = s.sendAllKinematicsLocked(now)
			armDeadlineLocked(now)
			s.mu.Unlock()
		}
	}
}

func (s *Swarm) earliestDeadlineLocked() (time.Time, bool) {
	var earliest time.Time
	has := false
	consider := func(t time.Time) {
		if !has || t.Before(earliest) {
			earliest = t
			has = true
		}
	}
	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		if vs == nil {
			continue
		}
		if !vs.blackoutUntil.IsZero() {
			consider(vs.blackoutUntil)
		}
		if vs.mode == mavcodec.ModeTeleopVelocity && !vs.flags.TeleopDeadmanClamped && vs.hasTeleopRx {
			consider(vs.lastTeleopAt.Add(s.cfg.deadmanTimeout))
		}
	}
	return earliest, has
}

func (s *Swarm) checkDeadlinesLocked(now time.Time) {
	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		if vs == nil {
			continue
		}
		s.checkVehicleDeadlinesLocked(vs, now)
	}
}

// checkVehicleDeadlinesLocked processes all due transitions for vs up to now
// strictly in chronological timestamp order (integrating motion to each transition's
// own timestamp before applying its state change) and advances motion once to now
// after all due transitions complete.
func (s *Swarm) checkVehicleDeadlinesLocked(vs *simVehicle, now time.Time) bool {
	fired := false
	for {
		var (
			nextKind uint8 // 1 = blackout expiry, 2 = teleop deadman expiry
			nextAt   time.Time
		)
		if !vs.blackoutUntil.IsZero() && !now.Before(vs.blackoutUntil) {
			nextKind = 1
			nextAt = vs.blackoutUntil
		}
		if vs.mode == mavcodec.ModeTeleopVelocity && !vs.flags.TeleopDeadmanClamped && vs.hasTeleopRx {
			deadmanAt := vs.lastTeleopAt.Add(s.cfg.deadmanTimeout)
			if !now.Before(deadmanAt) && (nextKind == 0 || deadmanAt.Before(nextAt)) {
				nextKind = 2
				nextAt = deadmanAt
			}
		}
		if nextKind == 0 {
			break
		}
		advanceVehicleMotionLocked(vs, nextAt)
		switch nextKind {
		case 1:
			vs.blackoutUntil = time.Time{}
			vs.flags.CompanionTrunkHealthy = true
			if vs.authority == mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionTeleop
				vs.mode = mavcodec.ModeHoldPosition
				clearCommandedMotionLocked(vs)
			}
		case 2:
			vs.teleopActive = false
			vs.hasTeleopRx = false
			vs.lastTeleopAt = time.Time{}
			vs.cmdVel = [3]float64{}
			vs.yawRateDegS = 0
			vs.flags.TeleopDeadmanClamped = true
			recomputeEffectiveVelLocked(vs)
		}
		_ = s.sendVehicleHeartbeatLocked(vs)
		fired = true
	}
	if fired {
		advanceVehicleMotionLocked(vs, now)
	}
	return fired
}

func (s *Swarm) advanceAllMotionLocked(now time.Time) {
	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		if vs == nil {
			continue
		}
		advanceVehicleMotionLocked(vs, now)
	}
}

func isAutonomousCruiseLocked(vs *simVehicle) bool {
	return vs != nil &&
		vs.armed &&
		vs.mode == mavcodec.ModeAutonomousVelocity &&
		vs.authority == mavcodec.AuthorityCompanionAutonomous
}

func orbitOffsetNED(domain mavcodec.VehicleDomain, phaseRad float64) (float64, float64) {
	if domain == mavcodec.DomainSurfaceBoat {
		return 12.0 * math.Sin(phaseRad), 18.0 * math.Cos(phaseRad)
	}
	return 20.0 * math.Sin(phaseRad), 20.0 * (1.0 - math.Cos(phaseRad))
}

func reanchorOrbitLocked(vs *simVehicle) {
	offN, offE := orbitOffsetNED(vs.domain, vs.phaseRad)
	vs.homeNED = [3]float64{
		vs.ned[0] - offN,
		vs.ned[1] - offE,
		vs.ned[2],
	}
}

func advanceVehicleMotionLocked(vs *simVehicle, until time.Time) {
	if vs == nil || until.IsZero() {
		return
	}
	if vs.lastMotionAt.IsZero() {
		vs.lastMotionAt = until
		return
	}
	if !until.After(vs.lastMotionAt) {
		return
	}
	dt := until.Sub(vs.lastMotionAt).Seconds()
	vs.lastMotionAt = until
	if dt <= 0 || !vs.armed {
		return
	}
	if !isAutonomousCruiseLocked(vs) {
		vs.ned[0] += vs.vel[0] * dt
		vs.ned[1] += vs.vel[1] * dt
		vs.ned[2] += vs.vel[2] * dt
		vs.yawDeg = normalizeDeg360(vs.yawDeg + vs.yawRateDegS*dt)
		return
	}
	vs.phaseRad += dt * 0.25
	offN, offE := orbitOffsetNED(vs.domain, vs.phaseRad)
	vs.ned[0] = vs.homeNED[0] + offN
	vs.ned[1] = vs.homeNED[1] + offE
	recomputeEffectiveVelLocked(vs)
}

func recomputeEffectiveVelLocked(vs *simVehicle) {
	if !vs.armed || vs.mode == mavcodec.ModeHoldPosition {
		vs.vel = [3]float64{}
		return
	}
	if isAutonomousCruiseLocked(vs) {
		if vs.domain == mavcodec.DomainSurfaceBoat {
			vs.yawDeg = 90.0
			vs.vel = [3]float64{
				cleanZero(vs.cruiseVel[0] + vs.crossCurrentNED[0]),
				cleanZero(vs.cruiseVel[1] + vs.crossCurrentNED[1]),
				0.0,
			}
			return
		}
		vx := vs.cruiseVel[0]*math.Cos(vs.phaseRad) - vs.cruiseVel[1]*math.Sin(vs.phaseRad)
		vy := vs.cruiseVel[0]*math.Sin(vs.phaseRad) + vs.cruiseVel[1]*math.Cos(vs.phaseRad)
		vs.vel = [3]float64{
			cleanZero(vx + vs.crossCurrentNED[0]),
			cleanZero(vy + vs.crossCurrentNED[1]),
			0.0,
		}
		vs.yawDeg = normalizeDeg360(math.Atan2(vy, vx) * 180.0 / math.Pi)
		return
	}
	v := vs.cmdVel
	if vs.domain != mavcodec.DomainRover && (vs.crossCurrentNED[0] != 0 || vs.crossCurrentNED[1] != 0) {
		v[0] += vs.crossCurrentNED[0]
		v[1] += vs.crossCurrentNED[1]
	}
	vs.vel = [3]float64{cleanZero(v[0]), cleanZero(v[1]), cleanZero(v[2])}
}

func cleanZero(v float64) float64 {
	if v == 0 {
		return 0
	}
	return v
}

func targetsThisNode(selfSysID, targetSys, targetComp uint8) bool {
	sysOK := targetSys == 0 || targetSys == selfSysID
	compOK := targetComp == 0 || targetComp == mavcodec.CompIDAutopilot1
	return sysOK && compOK
}

func (s *Swarm) readVehicleLoop(sysid uint8, conn *net.UDPConn) {
	defer s.rxWg.Done()
	buf := make([]byte, 512)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		frame, decErr := mavcodec.DecodeFrame(buf[:n])
		if decErr != nil {
			continue
		}
		s.receivedFrames.Add(1)
		s.mu.Lock()
		vs := s.vehicles[sysid]
		wake := false
		if vs != nil {
			wake = s.handleInboundFrameLocked(vs, frame, s.cfg.nowFn())
		}
		s.mu.Unlock()
		if wake {
			s.signalDeadlineWake()
		}
	}
}

func (s *Swarm) handleInboundFrameLocked(vs *simVehicle, frame mavcodec.Frame, now time.Time) bool {
	// Reconcile elapsed deadlines and integrate position/yaw up to event receipt time BEFORE
	// inspecting authority, mode, or heading so incoming LOCAL_NED/BODY_NED setpoints and
	// hold/mode/fault/arm commands never outrun an expired deadman/blackout or rotate by stale yaw.
	deadlineFired := s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)

	switch msg := frame.Message.(type) {
	case mavcodec.Heartbeat:
		if frame.SystemID >= 1 && msg.Type == mavcodec.MAVTypeGCS {
			vs.gcsHeartbeatCount++
		}
		return deadlineFired

	case mavcodec.SetPositionTargetLocalNED:
		if vs.linkTier == mavcodec.LinkTierMeshSupervisory {
			return deadlineFired
		}
		if !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		if msg.TypeMask != PositionTargetVelocityYawRateMask {
			return deadlineFired
		}
		if !vs.armed || vs.authority != mavcodec.AuthorityCompanionTeleop {
			return deadlineFired
		}
		vx := float64(msg.Vx)
		vy := float64(msg.Vy)
		vz := float64(msg.Vz)
		yawRate := float64(msg.YawRate)
		if math.IsNaN(vx) || math.IsInf(vx, 0) ||
			math.IsNaN(vy) || math.IsInf(vy, 0) ||
			math.IsNaN(vz) || math.IsInf(vz, 0) ||
			math.IsNaN(yawRate) || math.IsInf(yawRate, 0) {
			return deadlineFired
		}
		var vN, vE float64
		switch msg.CoordinateFrame {
		case mavcodec.MAVFrameLocalNED:
			vN, vE = cleanZero(vx), cleanZero(vy)
		case mavcodec.MAVFrameBodyNED:
			yawRad := vs.yawDeg * math.Pi / 180.0
			cy, sy := math.Cos(yawRad), math.Sin(yawRad)
			vN = cleanZero(vx*cy - vy*sy)
			vE = cleanZero(vx*sy + vy*cy)
		default:
			return deadlineFired
		}
		vz = cleanZero(vz)
		yawRate = cleanZero(yawRate)

		prevMode := vs.mode
		prevClamped := vs.flags.TeleopDeadmanClamped

		vs.mode = mavcodec.ModeTeleopVelocity
		vs.cmdVel = [3]float64{vN, vE, vz}
		vs.yawRateDegS = cleanZero(yawRate * 180.0 / math.Pi)
		vs.flags.TeleopDeadmanClamped = false
		vs.hasTeleopRx = true
		vs.lastTeleopAt = now
		vs.teleopActive = vN != 0 || vE != 0 || vz != 0 || yawRate != 0
		recomputeEffectiveVelLocked(vs)
		if vs.mode != prevMode || vs.flags.TeleopDeadmanClamped != prevClamped {
			_ = s.sendVehicleHeartbeatLocked(vs)
		}
		return true

	case mavcodec.CommandLong:
		if !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		result, wake := applyCommandLocked(vs, msg, now)
		if err := s.sendFrameLocked(vs, mavcodec.CommandAck{
			Command:         msg.Command,
			Result:          result,
			TargetSystem:    frame.SystemID,
			TargetComponent: frame.ComponentID,
		}); err == nil {
			s.sentAcks.Add(1)
		}
		if result == mavcodec.MAVResultAccepted {
			_ = s.sendVehicleHeartbeatLocked(vs)
		}
		return wake || deadlineFired
	}
	return deadlineFired
}

func allCommandParamsFinite(msg mavcodec.CommandLong) bool {
	params := [7]float32{msg.Param1, msg.Param2, msg.Param3, msg.Param4, msg.Param5, msg.Param6, msg.Param7}
	for _, p := range params {
		v := float64(p)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}

func exactU8(val float32) (uint8, bool) {
	v := float64(val)
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 255 || math.Trunc(v) != v {
		return 0, false
	}
	return uint8(v), true
}

func exactU32Ms(val float32) (uint32, bool) {
	v := float64(val)
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxExactU32Ms || math.Trunc(v) != v {
		return 0, false
	}
	return uint32(v), true
}

// sitlSwitchParam matches bbstack crates/bbnav/src/mavlink.rs:2853-2863:
// < 0 leaves switch unchanged (present=false, ok=true), 0.0 => false, 1.0 => true,
// any other value is invalid (ok=false -> MAV_RESULT_DENIED).
func sitlSwitchParam(val float32) (value bool, present bool, ok bool) {
	if val < 0 {
		return false, false, true
	}
	if val == 0 {
		return false, true, true
	}
	if val == 1 {
		return true, true, true
	}
	return false, false, false
}

func clearCommandedMotionLocked(vs *simVehicle) {
	vs.teleopActive = false
	vs.hasTeleopRx = false
	vs.lastTeleopAt = time.Time{}
	vs.cmdVel = [3]float64{}
	vs.yawRateDegS = 0
	recomputeEffectiveVelLocked(vs)
}

func applyCommandLocked(vs *simVehicle, msg mavcodec.CommandLong, now time.Time) (uint8, bool) {
	if !allCommandParamsFinite(msg) {
		return mavcodec.MAVResultDenied, false
	}
	switch msg.Command {
	case mavcodec.MAVCmdComponentArmDisarm:
		// Matches boxbotix/bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b (crates/bbnav/src/mavlink.rs:2793-2796):
		// deny MAVLink ARM_DISARM until companion arm request frame & MCU-side checks land (bbstack#90).
		return mavcodec.MAVResultDenied, false

	case mavcodec.MAVCmdNavLoiterUnlim:
		advanceVehicleMotionLocked(vs, now)
		vs.mode = mavcodec.ModeHoldPosition
		if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
			vs.authority = mavcodec.AuthorityCompanionTeleop
		}
		vs.flags.TeleopDeadmanClamped = false
		clearCommandedMotionLocked(vs)
		return mavcodec.MAVResultAccepted, false

	case mavcodec.MAVCmdDoSetMode:
		baseFlags, ok := exactU8(msg.Param1)
		if !ok || (baseFlags&mavcodec.ModeFlagCustomModeEnabled) == 0 {
			return mavcodec.MAVResultDenied, false
		}
		p2 := float64(msg.Param2)
		if p2 < 1.0 || p2 >= 4_294_967_296.0 || math.Trunc(p2) != p2 {
			return mavcodec.MAVResultDenied, false
		}
		word := uint32(p2)
		if float32(word) != msg.Param2 {
			return mavcodec.MAVResultDenied, false
		}
		cm, err := mavcodec.DecodeCustomMode(word)
		if err != nil || cm.Domain != vs.domain || cm.CompanionMode == mavcodec.ModeDisarmed {
			return mavcodec.MAVResultDenied, false
		}
		advanceVehicleMotionLocked(vs, now)
		vs.flags.TeleopDeadmanClamped = false
		switch cm.CompanionMode {
		case mavcodec.ModeTeleopVelocity:
			vs.mode = mavcodec.ModeTeleopVelocity
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionTeleop
			}
			clearCommandedMotionLocked(vs)
			vs.hasTeleopRx = true
			vs.lastTeleopAt = now
			return mavcodec.MAVResultAccepted, true
		case mavcodec.ModeAutonomousVelocity:
			vs.mode = mavcodec.ModeAutonomousVelocity
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionAutonomous
			}
			reanchorOrbitLocked(vs)
			clearCommandedMotionLocked(vs)
			return mavcodec.MAVResultAccepted, false
		case mavcodec.ModeHoldPosition:
			vs.mode = mavcodec.ModeHoldPosition
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionTeleop
			}
			clearCommandedMotionLocked(vs)
			return mavcodec.MAVResultAccepted, false
		default:
			return mavcodec.MAVResultDenied, false
		}

	case mavcodec.MAVCmdUser1:
		// Matches boxbotix/bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b (crates/bbnav/src/mavlink.rs:2822-2863):
		// param1 = trunk_blackout_ms (exact u32 in 0..=16_777_216; 0 unchanged),
		// param2 = crsf_override_active (<0 unchanged, 0 off, 1 on),
		// param3, param4 = drift_ned_m_s [north, east] (water current on SurfaceBoat, wind on Quadcopter, ignored on Rover),
		// param5 = arm_switch_high (<0 unchanged, 0 disarmed, 1 armed).
		if vs.linkTier != mavcodec.LinkTierSITLLocal {
			return mavcodec.MAVResultDenied, false
		}
		blackoutMs, ok := exactU32Ms(msg.Param1)
		if !ok {
			return mavcodec.MAVResultDenied, false
		}
		crsfOn, hasCRSF, ok := sitlSwitchParam(msg.Param2)
		if !ok {
			return mavcodec.MAVResultDenied, false
		}
		armHigh, hasArm, ok := sitlSwitchParam(msg.Param5)
		if !ok {
			return mavcodec.MAVResultDenied, false
		}

		advanceVehicleMotionLocked(vs, now)

		wake := false
		if blackoutMs > 0 {
			vs.authority = mavcodec.AuthorityMCUFailsafe
			vs.mode = mavcodec.ModeHoldPosition
			vs.flags.CompanionTrunkHealthy = false
			vs.flags.TeleopDeadmanClamped = true
			vs.failsafeCount++
			clearCommandedMotionLocked(vs)
			vs.blackoutUntil = now.Add(time.Duration(blackoutMs) * time.Millisecond)
			wake = true
		}
		if hasCRSF {
			if crsfOn {
				vs.authority = mavcodec.AuthorityDirectCRSFOverride
				vs.mode = mavcodec.ModeHoldPosition
				vs.flags.TeleopDeadmanClamped = true
				clearCommandedMotionLocked(vs)
			} else if vs.authority == mavcodec.AuthorityDirectCRSFOverride {
				vs.authority = mavcodec.AuthorityCompanionTeleop
				if vs.armed {
					vs.mode = mavcodec.ModeTeleopVelocity
				} else {
					vs.mode = mavcodec.ModeDisarmed
				}
				vs.flags.TeleopDeadmanClamped = false
				recomputeEffectiveVelLocked(vs)
			}
		}
		if hasArm {
			vs.armed = armHigh
			if !armHigh {
				vs.mode = mavcodec.ModeDisarmed
				clearCommandedMotionLocked(vs)
			} else if vs.mode == mavcodec.ModeDisarmed {
				vs.mode = mavcodec.ModeTeleopVelocity
				if vs.authority == mavcodec.AuthorityCompanionAutonomous {
					vs.authority = mavcodec.AuthorityCompanionTeleop
				}
				recomputeEffectiveVelLocked(vs)
			} else {
				if vs.mode == mavcodec.ModeAutonomousVelocity {
					reanchorOrbitLocked(vs)
				}
				recomputeEffectiveVelLocked(vs)
			}
		}
		if vs.domain != mavcodec.DomainRover {
			vs.crossCurrentNED = [2]float64{cleanZero(float64(msg.Param3)), cleanZero(float64(msg.Param4))}
			recomputeEffectiveVelLocked(vs)
		}
		return mavcodec.MAVResultAccepted, wake

	default:
		return mavcodec.MAVResultUnsupported, false
	}
}

func (s *Swarm) sendAllHeartbeatsLocked() error {
	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		if vs == nil {
			continue
		}
		if err := s.sendVehicleHeartbeatLocked(vs); err != nil {
			return err
		}
	}
	return nil
}

func (s *Swarm) sendAllKinematicsLocked(now time.Time) error {
	bootMs := uint32(max(int64(0), now.Sub(s.startedAt).Milliseconds()))
	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		if vs == nil {
			continue
		}
		if err := s.sendFrameLocked(vs, mavcodec.SysStatus{
			Load:         820,
			ErrorsComm:   0,
			ErrorsCount1: vs.failsafeCount,
			ErrorsCount2: 1100,
			ErrorsCount3: 420,
		}); err != nil {
			return err
		}
		s.sentSysStatus.Add(1)

		quat := EulerZYXDegToQuaternion(vs.rollDeg, vs.pitchDeg, vs.yawDeg)
		if err := s.sendFrameLocked(vs, mavcodec.AttitudeQuaternion{
			TimeBootMs: bootMs,
			Q1:         quat[0],
			Q2:         quat[1],
			Q3:         quat[2],
			Q4:         quat[3],
			Yawspeed:   float32(vs.yawRateDegS * math.Pi / 180.0),
		}); err != nil {
			return err
		}
		s.sentKinematics.Add(1)

		if err := s.sendFrameLocked(vs, mavcodec.LocalPositionNED{
			TimeBootMs: bootMs,
			X:          float32(vs.ned[0]),
			Y:          float32(vs.ned[1]),
			Z:          float32(vs.ned[2]),
			Vx:         float32(vs.vel[0]),
			Vy:         float32(vs.vel[1]),
			Vz:         float32(vs.vel[2]),
		}); err != nil {
			return err
		}
		s.sentKinematics.Add(1)

		lla, err := LocalNEDToLLA(vs.ned, s.cfg.originLLA)
		if err != nil {
			return err
		}
		hdgCdeg := uint16(math.Floor(normalizeDeg360(vs.yawDeg) * 100.0))
		if hdgCdeg > 35999 {
			hdgCdeg = 0
		}
		if err := s.sendFrameLocked(vs, mavcodec.GlobalPositionInt{
			TimeBootMs:  bootMs,
			Lat:         int32(math.Round(lla[0] * 1e7)),
			Lon:         int32(math.Round(lla[1] * 1e7)),
			Alt:         int32(math.Round(lla[2] * 1000.0)),
			RelativeAlt: int32(math.Round(-vs.ned[2] * 1000.0)),
			Vx:          int16(math.Round(vs.vel[0] * 100.0)),
			Vy:          int16(math.Round(vs.vel[1] * 100.0)),
			Vz:          int16(math.Round(vs.vel[2] * 100.0)),
			Hdg:         hdgCdeg,
		}); err != nil {
			return err
		}
		s.sentKinematics.Add(1)
	}
	return nil
}

func (s *Swarm) sendVehicleHeartbeatLocked(vs *simVehicle) error {
	hb, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        vs.armed,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			Domain:           vs.domain,
			ControlAuthority: vs.authority,
			CompanionMode:    vs.mode,
			LinkTier:         vs.linkTier,
			HealthFlags:      vs.flags,
		},
	})
	if err != nil {
		return err
	}
	if err := s.sendFrameLocked(vs, hb); err != nil {
		return err
	}
	s.sentHeartbeats.Add(1)
	return nil
}

func (s *Swarm) sendFrameLocked(vs *simVehicle, msg mavcodec.Message) error {
	vs.seq++
	raw, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    vs.seq,
		SystemID:    vs.sysid,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     msg,
	})
	if err != nil {
		s.sendErrors.Add(1)
		return err
	}
	if _, err := vs.conn.WriteToUDP(raw, s.cfg.targetAddr); err != nil {
		s.sendErrors.Add(1)
		return err
	}
	s.sentDatagrams.Add(1)
	return nil
}

func normalizeDeg360(deg float64) float64 {
	m := math.Mod(math.Mod(deg, 360.0)+360.0, 360.0)
	if m >= 360.0 || m == 0 {
		return 0
	}
	return m
}

// LocalNEDToLLA converts a local tangent-plane NED offset [northM, eastM, downM]
// from originLLA [lat0Deg, lon0Deg, alt0M] into WGS-84 [latDeg, lonDeg, altM].
func LocalNEDToLLA(ned [3]float64, originLLA [3]float64) ([3]float64, error) {
	lat0Deg, lon0Deg, alt0M := originLLA[0], originLLA[1], originLLA[2]
	if math.IsNaN(lat0Deg) || math.IsInf(lat0Deg, 0) || lat0Deg < -90 || lat0Deg > 90 ||
		math.IsNaN(lon0Deg) || math.IsInf(lon0Deg, 0) || lon0Deg < -180 || lon0Deg > 180 ||
		math.IsNaN(alt0M) || math.IsInf(alt0M, 0) {
		return [3]float64{}, fmt.Errorf("mocksitl: invalid origin LLA %v", originLLA)
	}
	for _, v := range ned {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return [3]float64{}, fmt.Errorf("mocksitl: non-finite NED %v", ned)
		}
	}
	lat0Rad := lat0Deg * math.Pi / 180.0
	sinLat := math.Sin(lat0Rad)
	denomSq := 1.0 - wgs84EccentricitySq*sinLat*sinLat
	denom := math.Sqrt(denomSq)
	primeVerticalM := wgs84SemiMajorM / denom
	meridionalM := (wgs84SemiMajorM * (1.0 - wgs84EccentricitySq)) / (denomSq * denom)
	cosLat0 := math.Max(math.Cos(lat0Rad), 1e-9)

	dLatDeg := (ned[0] / (meridionalM + alt0M)) * (180.0 / math.Pi)
	dLonDeg := (ned[1] / ((primeVerticalM + alt0M) * cosLat0)) * (180.0 / math.Pi)
	latDeg := math.Max(-90.0, math.Min(90.0, lat0Deg+dLatDeg))
	lonRad := math.Remainder((lon0Deg+dLonDeg)*(math.Pi/180.0), 2.0*math.Pi)
	lonDeg := lonRad * (180.0 / math.Pi)
	altM := alt0M - ned[2]
	return [3]float64{latDeg, lonDeg, altM}, nil
}

// EulerZYXDegToQuaternion converts ZYX (3-2-1, NED-to-FRD) Euler angles in degrees
// into a normalized Hamilton quaternion [w, x, y, z].
func EulerZYXDegToQuaternion(rollDeg, pitchDeg, yawDeg float64) [4]float32 {
	r := (rollDeg * math.Pi / 180.0) * 0.5
	p := (pitchDeg * math.Pi / 180.0) * 0.5
	y := (yawDeg * math.Pi / 180.0) * 0.5
	cr, sr := math.Cos(r), math.Sin(r)
	cp, sp := math.Cos(p), math.Sin(p)
	cy, sy := math.Cos(y), math.Sin(y)
	w := cr*cp*cy + sr*sp*sy
	x := sr*cp*cy - cr*sp*sy
	yQ := cr*sp*cy + sr*cp*sy
	z := cr*cp*sy - sr*sp*cy
	norm := math.Sqrt(w*w + x*x + yQ*yQ + z*z)
	if norm <= 1e-9 {
		return [4]float32{1, 0, 0, 0}
	}
	return [4]float32{
		float32(w / norm),
		float32(x / norm),
		float32(yQ / norm),
		float32(z / norm),
	}
}
