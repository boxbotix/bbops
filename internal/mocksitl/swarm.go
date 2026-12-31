// SPDX-License-Identifier: MIT
// Copyright (c) 2026 C360Studio
// Copyright (c) 2026 boxbotix
// Command, target/parameter validation, candidate-staged 0xB1 integer waypoint mission
// transfer & 2D Pure Pursuit execution, teleop deadman expiry, and SITL fault-directive
// semantics adapted from boxbotix/bbstack (Apache-2.0 OR MIT, elected under MIT):
// crates/bbnav/src/mavlink.rs, crates/bbnav/src/mission.rs, and crates/bbnav/src/sitl.rs
// @ c3227154686a562c3871e92086ff9cd938d947a9.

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
	// command, 0xB1 integer mission, and SITL fault contract internal/mocksitl implements.
	UpstreamBBStackCommit = "c3227154686a562c3871e92086ff9cd938d947a9"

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

	dropAckStandardHeartbeatHoldoff    = 1600 * time.Millisecond
	dropAckSupervisoryHeartbeatHoldoff = 3600 * time.Millisecond

	wgs84SemiMajorM     = 6378137.0
	wgs84Flattening     = 1.0 / 298.257223563
	wgs84EccentricitySq = wgs84Flattening * (2.0 - wgs84Flattening)

	defaultOriginLatDeg = 37.7749
	defaultOriginLonDeg = -122.4194
	defaultOriginAltM   = 10.0
)

// PeerSpec configures an explicit initial or dynamically added simulated 0xB1 vehicle peer.
// Startup armed state derives from Mode != mavcodec.ModeDisarmed, and startup authority
// derives from Mode (AuthorityCompanionAutonomous for ModeAutonomousVelocity;
// AuthorityCompanionTeleop for the other modes). When PoseLess is true, Mode must be
// ModeDisarmed, #31/#32/#33 pose frames are omitted, and every targeted #76 command
// replies MAV_RESULT_DENIED without mutating vehicle state.
type PeerSpec struct {
	SysID    uint8
	Domain   mavcodec.VehicleDomain
	LinkTier mavcodec.LinkTier
	Mode     mavcodec.CompanionMode
	NED      *[3]float64
	PoseLess bool
	Ingress  EdgeIngress
}

// PeerStats summarizes signature- and watermark-verified inbound actuation frames
// received by a simulated signed vehicle peer.
type PeerStats struct {
	VerifiedDisarmCount        int        `json:"verified_disarm_count"`
	VerifiedNonZeroTeleopCount int        `json:"verified_nonzero_teleop_count"`
	LastVerifiedNonZeroVel     [3]float64 `json:"last_verified_nonzero_vel"`
}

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
	SigningKey            mavcodec.SigningKey
	Peers                 []PeerSpec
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
	PoseLess          bool
}

type signingStreamKey struct {
	linkID uint8
	sysID  uint8
	compID uint8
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
	signingKey            mavcodec.SigningKey
	peers                 []PeerSpec
	nowFn                 func() time.Time
}

func validateWirePosition(ned, originLLA [3]float64) error {
	lla, err := LocalNEDToLLA(ned, originLLA)
	if err != nil {
		return err
	}
	for i, c := range ned {
		f32 := float64(float32(c))
		if math.IsNaN(f32) || math.IsInf(f32, 0) {
			return fmt.Errorf("mocksitl: NED[%d]=%v overflows float32 LOCAL_POSITION_NED", i, c)
		}
	}
	latE7 := math.Round(lla[0] * 1e7)
	if math.IsNaN(latE7) || math.IsInf(latE7, 0) || latE7 < -900_000_000 || latE7 > 900_000_000 {
		return fmt.Errorf("mocksitl: latitude %v overflows GLOBAL_POSITION_INT degE7", lla[0])
	}
	lonE7 := math.Round(lla[1] * 1e7)
	if math.IsNaN(lonE7) || math.IsInf(lonE7, 0) || lonE7 < -1_800_000_000 || lonE7 > 1_800_000_000 {
		return fmt.Errorf("mocksitl: longitude %v overflows GLOBAL_POSITION_INT degE7", lla[1])
	}
	altMM := math.Round(lla[2] * 1000.0)
	if math.IsNaN(altMM) || math.IsInf(altMM, 0) || altMM < math.MinInt32 || altMM > math.MaxInt32 {
		return fmt.Errorf("mocksitl: MSL altitude %v m overflows int32 mm", lla[2])
	}
	relAltMM := math.Round(-ned[2] * 1000.0)
	if math.IsNaN(relAltMM) || math.IsInf(relAltMM, 0) || relAltMM < math.MinInt32 || relAltMM > math.MaxInt32 {
		return fmt.Errorf("mocksitl: relative altitude %v m overflows int32 mm", -ned[2])
	}
	return nil
}

func validateWireVelocity(vel [3]float64) error {
	for i, v := range vel {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("mocksitl: non-finite velocity[%d]=%v", i, v)
		}
		f32 := float64(float32(v))
		if math.IsNaN(f32) || math.IsInf(f32, 0) {
			return fmt.Errorf("mocksitl: velocity[%d]=%v overflows float32 LOCAL_POSITION_NED", i, v)
		}
		cmS := math.Round(v * 100.0)
		if math.IsNaN(cmS) || math.IsInf(cmS, 0) || cmS < math.MinInt16 || cmS > math.MaxInt16 {
			return fmt.Errorf("mocksitl: velocity[%d]=%v m/s overflows int16 cm/s", i, v)
		}
	}
	return nil
}

func validateWireKinematics(ned, vel, originLLA [3]float64) error {
	if err := validateWirePosition(ned, originLLA); err != nil {
		return err
	}
	return validateWireVelocity(vel)
}

func validatePeerSpecAtIndex(index int, spec PeerSpec, originLLA [3]float64, signingKey mavcodec.SigningKey) error {
	if spec.SysID < 1 || spec.SysID > 254 {
		return fmt.Errorf("mocksitl: invalid peer sysid %d (want 1..254)", spec.SysID)
	}
	if spec.Domain > mavcodec.DomainSurfaceBoat {
		return fmt.Errorf("mocksitl: unsupported peer domain %d", spec.Domain)
	}
	if spec.LinkTier > mavcodec.LinkTierMeshSupervisory {
		return fmt.Errorf("mocksitl: unsupported peer link tier %d", spec.LinkTier)
	}
	if spec.Mode > mavcodec.ModeHoldPosition {
		return fmt.Errorf("mocksitl: unsupported peer mode %d", spec.Mode)
	}
	if spec.Ingress > IngressUntrustedNetworkTelemetryOnly {
		return fmt.Errorf("mocksitl: unsupported peer ingress %d", spec.Ingress)
	}
	if spec.Ingress == IngressNetworkSigned && signingKey.IsZero() {
		return fmt.Errorf("mocksitl: peer sysid %d IngressNetworkSigned requires non-zero Config.SigningKey", spec.SysID)
	}
	if spec.PoseLess && spec.Mode != mavcodec.ModeDisarmed {
		return fmt.Errorf("mocksitl: pose-less peer sysid %d requires ModeDisarmed", spec.SysID)
	}
	if spec.NED != nil {
		if err := validateWirePosition(*spec.NED, originLLA); err != nil {
			return err
		}
	}
	if !spec.PoseLess {
		vs := seedVehicleFromSpec(index, spec)
		if err := validateWireKinematics(vs.ned, vs.vel, originLLA); err != nil {
			return err
		}
	}
	return nil
}

func clonePeerSpec(spec PeerSpec) PeerSpec {
	out := spec
	if spec.NED != nil {
		nedCopy := *spec.NED
		out.NED = &nedCopy
	}
	return out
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

	origin := [3]float64{defaultOriginLatDeg, defaultOriginLonDeg, defaultOriginAltM}
	if cfg.HasOriginLLA {
		origin = cfg.OriginLLA
	}
	if err := validateWirePosition([3]float64{0, 0, 0}, origin); err != nil {
		return resolvedConfig{}, err
	}

	tier := mavcodec.LinkTierSITLLocal
	if cfg.HasLinkTier {
		if cfg.LinkTier > mavcodec.LinkTierMeshSupervisory {
			return resolvedConfig{}, fmt.Errorf("mocksitl: unsupported link tier %d", cfg.LinkTier)
		}
		tier = cfg.LinkTier
	}

	var peers []PeerSpec
	vehicles := cfg.Vehicles
	startSysID := cfg.StartSysID
	if len(cfg.Peers) > 0 {
		if len(cfg.Peers) > MaxVehicles {
			return resolvedConfig{}, fmt.Errorf("mocksitl: peers count %d out of range [%d, %d]", len(cfg.Peers), MinVehicles, MaxVehicles)
		}
		if vehicles != 0 && vehicles != len(cfg.Peers) {
			return resolvedConfig{}, fmt.Errorf("mocksitl: vehicles %d conflicts with peers count %d", vehicles, len(cfg.Peers))
		}
		vehicles = len(cfg.Peers)
		seenSysIDs := make(map[uint8]bool, len(cfg.Peers))
		peers = make([]PeerSpec, len(cfg.Peers))
		for i, spec := range cfg.Peers {
			if err := validatePeerSpecAtIndex(i, spec, origin, cfg.SigningKey); err != nil {
				return resolvedConfig{}, err
			}
			if seenSysIDs[spec.SysID] {
				return resolvedConfig{}, fmt.Errorf("mocksitl: duplicate initial peer sysid %d", spec.SysID)
			}
			seenSysIDs[spec.SysID] = true
			peers[i] = clonePeerSpec(spec)
		}
		if startSysID == 0 {
			startSysID = peers[0].SysID
		}
	} else {
		if vehicles == 0 {
			vehicles = DefaultVehicles
		}
		if vehicles < MinVehicles || vehicles > MaxVehicles {
			return resolvedConfig{}, fmt.Errorf("mocksitl: vehicles %d out of range [%d, %d]", vehicles, MinVehicles, MaxVehicles)
		}
		if startSysID == 0 {
			startSysID = 1
		}
		if int(startSysID)+vehicles-1 > 254 {
			return resolvedConfig{}, fmt.Errorf("mocksitl: sysid range %d..%d exceeds max vehicle sysid 254", startSysID, int(startSysID)+vehicles-1)
		}
		for i := 0; i < vehicles; i++ {
			vs := seedVehicle(i, startSysID+uint8(i), tier)
			if err := validateWireKinematics(vs.ned, vs.vel, origin); err != nil {
				return resolvedConfig{}, err
			}
		}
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
		signingKey:            cfg.SigningKey,
		peers:                 peers,
		nowFn:                 nowFn,
	}, nil
}

type simVehicle struct {
	sysid                      uint8
	domain                     mavcodec.VehicleDomain
	armed                      bool
	authority                  mavcodec.ControlAuthority
	mode                       mavcodec.CompanionMode
	linkTier                   mavcodec.LinkTier
	flags                      uxsvocab.HealthFlags
	homeNED                    [3]float64
	ned                        [3]float64
	vel                        [3]float64
	cruiseVel                  [3]float64
	cmdVel                     [3]float64
	crossCurrentNED            [2]float64
	yawRateDegS                float64
	rollDeg                    float64
	pitchDeg                   float64
	yawDeg                     float64
	poseLess                   bool
	ingress                    EdgeIngress
	hasStartWatermark          bool
	startWatermark             uint64
	mission                    missionController
	missionTeleopTakeover      bool
	missionHoldOnRelease       bool
	missionZeroedAuto          bool
	pendingMissionOut          []mavcodec.Message
	pendingMissionHB           bool
	periodicPaused             bool
	teleopActive               bool
	hasTeleopRx                bool
	lastTeleopAt               time.Time
	hasLastMotionAt            bool
	lastMotionAt               time.Time
	blackoutUntil              time.Time
	suppressHeartbeatUntil     time.Time
	dropAckCount               int
	failsafeCount              uint16
	gcsHeartbeatCount          int
	seq                        uint8
	phaseRad                   float64
	lastOutSigningTs           uint64
	inSigningTs                map[signingStreamKey]uint64
	verifiedDisarmCount        int
	verifiedNonZeroTeleopCount int
	lastVerifiedNonZeroVel     [3]float64
	conn                       *net.UDPConn
}

// Swarm manages 1..=25 deterministic 0xB1 MAVLink v2 UDP vehicle peers.
type Swarm struct {
	cfg          resolvedConfig
	sysids       []uint8
	mu           sync.Mutex
	vehicles     map[uint8]*simVehicle
	extraPeers   []*simVehicle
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
		var vs *simVehicle
		if len(resolved.peers) > 0 {
			vs = seedVehicleFromSpec(i, resolved.peers[i])
		} else {
			sysid := resolved.startSysID + uint8(i)
			vs = seedVehicle(i, sysid, resolved.linkTier)
		}
		vs.lastMotionAt = s.startedAt
		vs.hasLastMotionAt = true
		vs.initSigningClock(s.startedAt)
		conn, listenErr := net.ListenUDP("udp", &net.UDPAddr{IP: resolved.bindIP, Port: 0})
		if listenErr != nil {
			_ = s.Stop(context.Background())
			return nil, fmt.Errorf("mocksitl: open vehicle %d UDP socket: %w", vs.sysid, listenErr)
		}
		vs.conn = conn
		s.sysids = append(s.sysids, vs.sysid)
		s.vehicles[vs.sysid] = vs
	}

	for _, sysid := range s.sysids {
		vs := s.vehicles[sysid]
		s.rxWg.Add(1)
		go s.readVehicleLoop(vs)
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

// AddPeer validates spec, binds an additional ephemeral loopback UDP socket (including
// colliding-sysid peers sharing an existing sysid on a distinct <host:port>), emits
// its initial telemetry burst, and attaches it to Swarm's heartbeat, kinematics,
// deadline, and inbound command loops.
func (s *Swarm) AddPeer(spec PeerSpec) (netip.AddrPort, error) {
	if err := validatePeerSpecAtIndex(0, spec, s.cfg.originLLA, s.cfg.signingKey); err != nil {
		return netip.AddrPort{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.stopCh:
		return netip.AddrPort{}, errors.New("mocksitl: swarm stopped")
	default:
	}
	total := len(s.sysids) + len(s.extraPeers)
	if total >= MaxVehicles {
		return netip.AddrPort{}, fmt.Errorf("mocksitl: swarm at max capacity %d", MaxVehicles)
	}
	if err := validatePeerSpecAtIndex(total, spec, s.cfg.originLLA, s.cfg.signingKey); err != nil {
		return netip.AddrPort{}, err
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: s.cfg.bindIP, Port: 0})
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("mocksitl: open extra peer %d UDP socket: %w", spec.SysID, err)
	}
	ap := normalizeUDPAddrPort(conn.LocalAddr().(*net.UDPAddr))
	if !ap.IsValid() {
		_ = conn.Close()
		return netip.AddrPort{}, fmt.Errorf("mocksitl: invalid local UDP address for extra peer %d", spec.SysID)
	}
	now := s.cfg.nowFn()
	vs := seedVehicleFromSpec(total, spec)
	vs.lastMotionAt = now
	vs.hasLastMotionAt = true
	vs.initSigningClock(now)
	vs.conn = conn
	if err := s.sendVehicleHeartbeatLocked(vs); err != nil {
		_ = conn.Close()
		return netip.AddrPort{}, err
	}
	if err := s.sendVehicleKinematicsLocked(vs, now); err != nil {
		_ = conn.Close()
		return netip.AddrPort{}, err
	}
	if s.canEmitPeriodicMissionCurrentLocked(vs) {
		if curr, ok := vs.mission.pollPeriodicCurrent(now); ok {
			if err := s.sendFrameLocked(vs, curr); err != nil {
				_ = conn.Close()
				return netip.AddrPort{}, err
			}
		}
	}
	s.extraPeers = append(s.extraPeers, vs)
	s.rxWg.Add(1)
	go s.readVehicleLoop(vs)
	s.signalDeadlineWake()
	return ap, nil
}

// VehicleLocalAddr returns the bound local loopback UDP address of sysid's primary simulated vehicle socket.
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

func defaultDomainForIndex(index int) mavcodec.VehicleDomain {
	switch index % 3 {
	case 0:
		return mavcodec.DomainQuadcopter
	case 1:
		return mavcodec.DomainRover
	default:
		return mavcodec.DomainSurfaceBoat
	}
}

func seedVehicle(index int, sysid uint8, tier mavcodec.LinkTier) *simVehicle {
	return seedVehicleForDomain(index, sysid, defaultDomainForIndex(index), tier)
}

func seedVehicleForDomain(index int, sysid uint8, domain mavcodec.VehicleDomain, tier mavcodec.LinkTier) *simVehicle {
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
	switch domain {
	case mavcodec.DomainQuadcopter:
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
			yawDeg:    normalizeDeg360(math.Atan2(vel[1], vel[0]) * 180.0 / math.Pi),
			phaseRad:  phase,
		}
	case mavcodec.DomainRover:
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
			yawDeg:    normalizeDeg360(math.Atan2(vel[1], vel[0]) * 180.0 / math.Pi),
			phaseRad:  phase,
		}
	default: // SurfaceBoat with deterministic cross-current crab angle (< 1.5 m/s mission cruise)
		surge := [3]float64{0.0, 3.2, 0.0}
		current := [2]float64{0.5, 0.0}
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

func seedVehicleFromSpec(index int, spec PeerSpec) *simVehicle {
	vs := seedVehicleForDomain(index, spec.SysID, spec.Domain, spec.LinkTier)
	vs.poseLess = spec.PoseLess
	vs.ingress = spec.Ingress
	vs.mode = spec.Mode
	vs.armed = spec.Mode != mavcodec.ModeDisarmed
	if spec.Mode == mavcodec.ModeAutonomousVelocity {
		vs.authority = mavcodec.AuthorityCompanionAutonomous
	} else {
		vs.authority = mavcodec.AuthorityCompanionTeleop
	}
	if spec.NED != nil {
		vs.ned = [3]float64{cleanZero(spec.NED[0]), cleanZero(spec.NED[1]), cleanZero(spec.NED[2])}
	}
	if vs.poseLess {
		vs.ned = [3]float64{}
		vs.rollDeg = 0
		vs.pitchDeg = 0
		vs.yawDeg = 0
	}
	reanchorOrbitLocked(vs)
	recomputeEffectiveVelLocked(vs)
	return vs
}

func (vs *simVehicle) initSigningClock(now time.Time) {
	if vs == nil || vs.ingress != IngressNetworkSigned {
		return
	}
	if ticks, err := mavcodec.SigningTimestampFromTime(now.UTC()); err == nil && ticks > 0 {
		vs.observeSigningClock(ticks)
	}
}

func (vs *simVehicle) observeSigningClock(nowTicks uint64) {
	if vs == nil || vs.ingress != IngressNetworkSigned {
		return
	}
	if !vs.hasStartWatermark && nowTicks > 0 {
		vs.startWatermark = nowTicks
		vs.hasStartWatermark = true
	}
}

func (s *Swarm) canEmitPeriodicMissionCurrentLocked(vs *simVehicle) bool {
	return vs != nil &&
		!vs.periodicPaused &&
		!vs.poseLess &&
		(vs.linkTier == mavcodec.LinkTierSITLLocal || vs.linkTier == mavcodec.LinkTierDirectBench)
}

func (s *Swarm) periodicMissionCurrentDeadlineLocked(vs *simVehicle) (time.Time, bool) {
	if vs == nil || vs.conn == nil || !s.canEmitPeriodicMissionCurrentLocked(vs) || !vs.mission.hasEmittedCurrent {
		return time.Time{}, false
	}
	return vs.mission.lastCurrentTxAt.Add(MissionCurrentInterval), true
}

func (s *Swarm) teleopDeadlineLocked(vs *simVehicle) (time.Time, bool) {
	if vs == nil || vs.mode != mavcodec.ModeTeleopVelocity || vs.flags.TeleopDeadmanClamped || !vs.hasTeleopRx {
		return time.Time{}, false
	}
	if vs.missionTeleopTakeover {
		return vs.lastTeleopAt.Add(s.cfg.deadmanTimeout).Add(time.Nanosecond), true
	}
	return vs.lastTeleopAt.Add(s.cfg.deadmanTimeout), true
}

func (s *Swarm) flushPendingMissionLocked(vs *simVehicle, now time.Time) {
	if vs == nil {
		return
	}
	if len(vs.pendingMissionOut) > 0 {
		msgs := vs.pendingMissionOut
		vs.pendingMissionOut = nil
		for _, msg := range msgs {
			_ = s.sendFrameLocked(vs, msg)
		}
	}
	if vs.pendingMissionHB {
		vs.pendingMissionHB = false
		if s.canEmitPeriodicHeartbeatLocked(vs, now) {
			_ = s.sendVehicleHeartbeatLocked(vs)
		}
	}
}

func (s *Swarm) allPeersLocked() []*simVehicle {
	out := make([]*simVehicle, 0, len(s.sysids)+len(s.extraPeers))
	for _, sysid := range s.sysids {
		if vs := s.vehicles[sysid]; vs != nil {
			out = append(out, vs)
		}
	}
	out = append(out, s.extraPeers...)
	return out
}

func (s *Swarm) emitInitialBurstLocked() error {
	now := s.cfg.nowFn()
	if err := s.sendAllHeartbeatsLocked(now); err != nil {
		return err
	}
	if err := s.sendAllKinematicsLocked(now); err != nil {
		return err
	}
	for _, vs := range s.allPeersLocked() {
		if s.canEmitPeriodicMissionCurrentLocked(vs) {
			if curr, ok := vs.mission.pollPeriodicCurrent(now); ok {
				if err := s.sendFrameLocked(vs, curr); err != nil {
					return err
				}
			}
		}
	}
	if !s.cfg.emitInitialStatusText {
		return nil
	}
	for _, vs := range s.allPeersLocked() {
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

// SysIDs returns a copy of the ordered primary MAVLink system IDs managed by Swarm.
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

// VehicleState returns a read-only snapshot of sysid's primary simulated state.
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
		PoseLess:          vs.poseLess,
	}, true
}

// PeerStats returns verified inbound actuation counters observed by sysid's signed UDP peer.
func (s *Swarm) PeerStats(sysid uint8) (PeerStats, error) {
	if s.cfg.signingKey.IsZero() {
		return PeerStats{}, errors.New("mocksitl: signing is not enabled")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return PeerStats{}, fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	return PeerStats{
		VerifiedDisarmCount:        vs.verifiedDisarmCount,
		VerifiedNonZeroTeleopCount: vs.verifiedNonZeroTeleopCount,
		LastVerifiedNonZeroVel:     vs.lastVerifiedNonZeroVel,
	}, nil
}

// InjectForgedAndReplay sends a wrong-key signed heartbeat claiming P1 CRSF override
// (with a far-future timestamp) and a replayed signed heartbeat claiming P4 MCU failsafe
// from sysid's UDP socket without advancing sysid's legitimate sequence or signing timestamp.
func (s *Swarm) InjectForgedAndReplay(sysid uint8, wrongKey mavcodec.SigningKey) error {
	if s.cfg.signingKey.IsZero() {
		return errors.New("mocksitl: signing is not enabled")
	}
	if wrongKey.IsZero() || wrongKey == s.cfg.signingKey {
		return errors.New("mocksitl: distinct non-zero wrong signing key required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	nowTicks, err := mavcodec.SigningTimestampFromTime(s.cfg.nowFn().UTC())
	if err != nil {
		return err
	}
	forgedHB, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        vs.armed,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			Domain:           vs.domain,
			ControlAuthority: mavcodec.AuthorityDirectCRSFOverride,
			CompanionMode:    vs.mode,
			LinkTier:         vs.linkTier,
			HealthFlags:      vs.flags,
		},
	})
	if err != nil {
		return err
	}
	forgedRaw, err := mavcodec.EncodeSignedFrame(mavcodec.Frame{
		Sequence:    vs.seq + 1,
		SystemID:    vs.sysid,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     forgedHB,
	}, wrongKey, 0, nowTicks+10_000_000)
	if err != nil {
		return err
	}
	if _, err := vs.conn.WriteToUDP(forgedRaw, s.cfg.targetAddr); err != nil {
		return err
	}

	replayTs := vs.lastOutSigningTs
	if replayTs == 0 {
		replayTs = nowTicks
	}
	replayHB, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        vs.armed,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			Domain:           vs.domain,
			ControlAuthority: mavcodec.AuthorityMCUFailsafe,
			CompanionMode:    vs.mode,
			LinkTier:         vs.linkTier,
			HealthFlags:      vs.flags,
		},
	})
	if err != nil {
		return err
	}
	replayRaw, err := mavcodec.EncodeSignedFrame(mavcodec.Frame{
		Sequence:    vs.seq + 2,
		SystemID:    vs.sysid,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     replayHB,
	}, s.cfg.signingKey, 0, replayTs)
	if err != nil {
		return err
	}
	_, err = vs.conn.WriteToUDP(replayRaw, s.cfg.targetAddr)
	return err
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

// SetVehicleLinkTier switches sysid's 0xB1 LinkTier (pausing any running mission if
// leaving sitl-local and clearing active teleop if transitioning to mesh-supervisory)
// and emits a #0 HEARTBEAT frame unless a dropped-ACK holdoff is currently withholding
// ordinary heartbeats.
func (s *Swarm) SetVehicleLinkTier(sysid uint8, tier mavcodec.LinkTier) error {
	if tier > mavcodec.LinkTierMeshSupervisory {
		return fmt.Errorf("mocksitl: unsupported link tier %d", tier)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	vs.linkTier = tier
	if tier != mavcodec.LinkTierSITLLocal {
		if curr, paused := vs.mission.pauseFromTakeover(now); paused {
			_ = s.sendFrameLocked(vs, curr)
			vs.missionTeleopTakeover = false
			vs.missionZeroedAuto = false
			vs.missionHoldOnRelease = true
			if vs.armed {
				vs.mode = mavcodec.ModeHoldPosition
			}
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionAutonomous
			}
			vs.flags.TeleopDeadmanClamped = false
			clearCommandedMotionLocked(vs)
		}
	}
	if tier == mavcodec.LinkTierMeshSupervisory {
		if vs.missionTeleopTakeover {
			vs.missionTeleopTakeover = false
			vs.missionHoldOnRelease = true
			vs.flags.TeleopDeadmanClamped = false
			if vs.armed {
				vs.mode = mavcodec.ModeHoldPosition
			}
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionAutonomous
			}
		}
		clearCommandedMotionLocked(vs)
	}
	if vs.conn != nil && s.canEmitPeriodicMissionCurrentLocked(vs) {
		if !vs.mission.hasEmittedCurrent {
			if curr, ok := vs.mission.pollPeriodicCurrent(now); ok {
				_ = s.sendFrameLocked(vs, curr)
			}
		}
		s.signalDeadlineWake()
	}
	if !s.isHeartbeatSuppressedLocked(vs, now) {
		return s.sendVehicleHeartbeatLocked(vs)
	}
	return nil
}

// SetClockSyncLocked updates sysid's clock_sync_locked health flag and emits a
// #0 HEARTBEAT frame unless a dropped-ACK holdoff is currently withholding ordinary heartbeats.
func (s *Swarm) SetClockSyncLocked(sysid uint8, locked bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	vs.flags.ClockSyncLocked = locked
	if !s.isHeartbeatSuppressedLocked(vs, now) {
		return s.sendVehicleHeartbeatLocked(vs)
	}
	return nil
}

// SetPeriodicTelemetryPaused suppresses or resumes periodic #0/#1/#31/#32/#33/#42
// emissions for sysid, integrating any pre-pause motion before freezing motion
// across the paused window and emitting an immediate current-state #0 HEARTBEAT
// upon unpausing unless a dropped-ACK holdoff is active.
func (s *Swarm) SetPeriodicTelemetryPaused(sysid uint8, paused bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	wasPaused := vs.periodicPaused
	vs.periodicPaused = paused
	if wasPaused && !paused {
		if vs.conn != nil && s.canEmitPeriodicMissionCurrentLocked(vs) {
			if curr, ok := vs.mission.pollPeriodicCurrent(now); ok {
				_ = s.sendFrameLocked(vs, curr)
			}
			s.signalDeadlineWake()
		}
		if !s.isHeartbeatSuppressedLocked(vs, now) {
			return s.sendVehicleHeartbeatLocked(vs)
		}
	}
	return nil
}

// SetDropCommandAck configures sysid to apply the next count targeted #76 commands
// while omitting their #77 COMMAND_ACK replies and withholding the resulting state
// #0 HEARTBEAT through the ACK timeout so Swarm's existing heartbeat cadence reports
// the updated state afterward.
func (s *Swarm) SetDropCommandAck(sysid uint8, count int) error {
	if count < 0 {
		return errors.New("mocksitl: drop count cannot be negative")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	vs.dropAckCount = count
	return nil
}

// SetVehicleLocalKinematics validates #32/#33 wire projection bounds, updates sysid's
// simulated local NED position and velocity (rejecting pose-less vehicles or non-zero
// velocity on disarmed vehicles, pausing any running mission, and exiting autonomous
// orbit cleanly without arming the 300 ms teleop deadman), and immediately transmits
// #32 LOCAL_POSITION_NED + #33 GLOBAL_POSITION_INT (plus #0 HEARTBEAT on mode/authority
// change when not suppressed).
func (s *Swarm) SetVehicleLocalKinematics(sysid uint8, ned, vel [3]float64) error {
	if err := validateWireKinematics(ned, vel, s.cfg.originLLA); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	if vs.poseLess {
		return fmt.Errorf("mocksitl: vehicle sysid %d is pose-less", sysid)
	}
	cleanVel := [3]float64{cleanZero(vel[0]), cleanZero(vel[1]), cleanZero(vel[2])}
	if !vs.armed && cleanVel != ([3]float64{}) {
		return fmt.Errorf("mocksitl: disarmed vehicle sysid %d cannot have non-zero velocity %v", sysid, cleanVel)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	prevMode := vs.mode
	prevAuth := vs.authority

	wasMissionTakeover := vs.missionTeleopTakeover
	if curr, paused := vs.mission.pauseFromTakeover(now); paused {
		_ = s.sendFrameLocked(vs, curr)
		vs.missionHoldOnRelease = cleanVel == ([3]float64{})
	} else if wasMissionTakeover && cleanVel == ([3]float64{}) {
		vs.missionHoldOnRelease = true
	} else if cleanVel != ([3]float64{}) {
		vs.missionHoldOnRelease = false
	}
	vs.missionTeleopTakeover = false
	vs.missionZeroedAuto = false
	vs.teleopActive = false
	vs.hasTeleopRx = false
	vs.lastTeleopAt = time.Time{}
	vs.yawRateDegS = 0
	vs.ned = [3]float64{cleanZero(ned[0]), cleanZero(ned[1]), cleanZero(ned[2])}
	if vs.armed {
		if cleanVel == ([3]float64{}) {
			if vs.mode == mavcodec.ModeAutonomousVelocity || wasMissionTakeover {
				if wasMissionTakeover {
					vs.flags.TeleopDeadmanClamped = false
				}
				vs.mode = mavcodec.ModeHoldPosition
				if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
					if vs.missionHoldOnRelease {
						vs.authority = mavcodec.AuthorityCompanionAutonomous
					} else {
						vs.authority = mavcodec.AuthorityCompanionTeleop
					}
				}
			}
			vs.cmdVel = [3]float64{}
			vs.vel = [3]float64{}
		} else {
			vs.mode = mavcodec.ModeTeleopVelocity
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionTeleop
			}
			vs.cmdVel = cleanVel
			vs.vel = cleanVel
		}
	} else {
		vs.cmdVel = [3]float64{}
		vs.vel = [3]float64{}
	}
	reanchorOrbitLocked(vs)
	if (vs.mode != prevMode || vs.authority != prevAuth) && !s.isHeartbeatSuppressedLocked(vs, now) {
		if err := s.sendVehicleHeartbeatLocked(vs); err != nil {
			return err
		}
	}
	bootMs := uint32(max(int64(0), now.Sub(s.startedAt).Milliseconds()))
	return s.sendVehiclePositionLocked(vs, bootMs)
}

// PulseCRSFOverride switches sysid to P1 DirectCRSFOverride (pausing any running mission
// and entering stationary HoldPosition when armed while preserving sysid's active LinkTier
// and crossCurrentNED) and immediately emits a #0 HEARTBEAT frame.
func (s *Swarm) PulseCRSFOverride(sysid uint8) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	if curr, paused := vs.mission.pauseFromTakeover(now); paused {
		_ = s.sendFrameLocked(vs, curr)
		vs.missionHoldOnRelease = true
	} else if vs.missionTeleopTakeover {
		vs.missionHoldOnRelease = true
	}
	vs.missionTeleopTakeover = false
	vs.missionZeroedAuto = false
	vs.authority = mavcodec.AuthorityDirectCRSFOverride
	if vs.armed {
		vs.mode = mavcodec.ModeHoldPosition
	}
	vs.flags.TeleopDeadmanClamped = true
	clearCommandedMotionLocked(vs)
	vs.suppressHeartbeatUntil = time.Time{}
	return s.sendVehicleHeartbeatLocked(vs)
}

// RestoreCompanionTeleop returns sysid to companion control after P1 CRSF override
// (preserving Running/P3 ModeAutonomousVelocity on a redundant restore while Running,
// P3 ModeHoldPosition when holding a paused/completed/cleared mission, else P2
// ModeTeleopVelocity when armed or ModeDisarmed when disarmed) while preserving its
// active LinkTier and immediately emits a #0 HEARTBEAT frame.
func (s *Swarm) RestoreCompanionTeleop(sysid uint8) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	vs.blackoutUntil = time.Time{}
	vs.flags.CompanionTrunkHealthy = true
	vs.flags.TeleopDeadmanClamped = false
	vs.suppressHeartbeatUntil = time.Time{}
	if vs.armed && vs.mission.runnerState == missionRunnerRunning {
		vs.authority = mavcodec.AuthorityCompanionAutonomous
		vs.mode = mavcodec.ModeAutonomousVelocity
		return s.sendVehicleHeartbeatLocked(vs)
	}
	vs.missionTeleopTakeover = false
	if vs.armed && vs.missionHoldOnRelease {
		vs.authority = mavcodec.AuthorityCompanionAutonomous
		vs.mode = mavcodec.ModeHoldPosition
	} else {
		vs.authority = mavcodec.AuthorityCompanionTeleop
		if vs.armed {
			vs.mode = mavcodec.ModeTeleopVelocity
		} else {
			vs.mode = mavcodec.ModeDisarmed
		}
	}
	clearCommandedMotionLocked(vs)
	return s.sendVehicleHeartbeatLocked(vs)
}

// TriggerTrunkPull simulates an instant CM5-to-MCU companion trunk disconnect
// (companion_trunk_healthy = false, P4 McuFailsafe, pausing any running mission,
// stationary HoldPosition when armed, failsafe increment) and immediately emits
// #0 HEARTBEAT + #1 SYS_STATUS frames.
func (s *Swarm) TriggerTrunkPull(sysid uint8) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	if curr, paused := vs.mission.pauseFromTakeover(now); paused {
		_ = s.sendFrameLocked(vs, curr)
		vs.missionHoldOnRelease = true
	} else if vs.missionTeleopTakeover {
		vs.missionHoldOnRelease = true
	}
	vs.missionTeleopTakeover = false
	vs.missionZeroedAuto = false
	vs.blackoutUntil = time.Time{}
	vs.flags.CompanionTrunkHealthy = false
	vs.authority = mavcodec.AuthorityMCUFailsafe
	vs.failsafeCount++
	if vs.armed {
		vs.mode = mavcodec.ModeHoldPosition
		vs.flags.TeleopDeadmanClamped = true
	}
	clearCommandedMotionLocked(vs)
	vs.suppressHeartbeatUntil = time.Time{}
	if err := s.sendVehicleHeartbeatLocked(vs); err != nil {
		return err
	}
	return s.sendSysStatusLocked(vs)
}

// RestoreTrunkHealth restores companion trunk health (preserving Running/P3
// ModeAutonomousVelocity on a redundant restore while Running, P3 ModeHoldPosition
// when holding a paused/completed/cleared mission, else P2 CompanionTeleop
// ModeHoldPosition when armed or ModeDisarmed when disarmed) and immediately emits
// a #0 HEARTBEAT frame.
func (s *Swarm) RestoreTrunkHealth(sysid uint8) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	vs, ok := s.vehicles[sysid]
	if !ok {
		return fmt.Errorf("mocksitl: unknown vehicle sysid %d", sysid)
	}
	now := s.cfg.nowFn()
	s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)
	vs.blackoutUntil = time.Time{}
	vs.flags.CompanionTrunkHealthy = true
	vs.flags.TeleopDeadmanClamped = false
	vs.suppressHeartbeatUntil = time.Time{}
	if vs.armed && vs.mission.runnerState == missionRunnerRunning {
		vs.authority = mavcodec.AuthorityCompanionAutonomous
		vs.mode = mavcodec.ModeAutonomousVelocity
		return s.sendVehicleHeartbeatLocked(vs)
	}
	vs.missionTeleopTakeover = false
	if vs.armed && vs.missionHoldOnRelease {
		vs.authority = mavcodec.AuthorityCompanionAutonomous
		vs.mode = mavcodec.ModeHoldPosition
	} else {
		vs.authority = mavcodec.AuthorityCompanionTeleop
		if vs.armed {
			vs.mode = mavcodec.ModeHoldPosition
		} else {
			vs.mode = mavcodec.ModeDisarmed
		}
	}
	clearCommandedMotionLocked(vs)
	return s.sendVehicleHeartbeatLocked(vs)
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
		for _, vs := range s.allPeersLocked() {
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

	s.mu.Lock()
	armDeadlineLocked(s.cfg.nowFn())
	s.mu.Unlock()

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
			_ = s.sendAllHeartbeatsLocked(now)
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
	for _, vs := range s.allPeersLocked() {
		if !vs.blackoutUntil.IsZero() {
			consider(vs.blackoutUntil)
		}
		if deadmanAt, ok := s.teleopDeadlineLocked(vs); ok {
			consider(deadmanAt)
		}
		if uploadAt, ok := vs.mission.nextUploadDeadline(); ok {
			consider(uploadAt)
		}
		if currAt, ok := s.periodicMissionCurrentDeadlineLocked(vs); ok {
			consider(currAt)
		}
	}
	return earliest, has
}

func (s *Swarm) checkDeadlinesLocked(now time.Time) {
	for _, vs := range s.allPeersLocked() {
		s.checkVehicleDeadlinesLocked(vs, now)
	}
}

func (s *Swarm) isHeartbeatSuppressedLocked(vs *simVehicle, now time.Time) bool {
	if vs == nil || vs.suppressHeartbeatUntil.IsZero() {
		return false
	}
	if now.Before(vs.suppressHeartbeatUntil) {
		return true
	}
	vs.suppressHeartbeatUntil = time.Time{}
	return false
}

func (s *Swarm) canEmitPeriodicHeartbeatLocked(vs *simVehicle, now time.Time) bool {
	return vs != nil && !vs.periodicPaused && !s.isHeartbeatSuppressedLocked(vs, now)
}

// checkVehicleDeadlinesLocked processes all due transitions for vs up to now
// strictly in chronological timestamp order (integrating motion to each transition's
// own timestamp before applying its state change) and advances motion once to now
// after all due transitions complete.
func (s *Swarm) checkVehicleDeadlinesLocked(vs *simVehicle, now time.Time) bool {
	fired := false
	for {
		var (
			nextKind uint8 // 1 = blackout expiry, 2 = teleop deadman expiry, 3 = mission upload retry/timeout, 4 = 1 Hz #42 MISSION_CURRENT
			nextAt   time.Time
		)
		if !vs.blackoutUntil.IsZero() && !now.Before(vs.blackoutUntil) {
			nextKind = 1
			nextAt = vs.blackoutUntil
		}
		if deadmanAt, ok := s.teleopDeadlineLocked(vs); ok && !now.Before(deadmanAt) && (nextKind == 0 || deadmanAt.Before(nextAt)) {
			nextKind = 2
			nextAt = deadmanAt
		}
		if uploadAt, ok := vs.mission.nextUploadDeadline(); ok && !now.Before(uploadAt) && (nextKind == 0 || uploadAt.Before(nextAt)) {
			nextKind = 3
			nextAt = uploadAt
		}
		if currAt, ok := s.periodicMissionCurrentDeadlineLocked(vs); ok && !now.Before(currAt) && (nextKind == 0 || currAt.Before(nextAt)) {
			nextKind = 4
			nextAt = currAt
		}
		if nextKind == 0 {
			break
		}
		advanceVehicleMotionLocked(vs, nextAt)
		s.flushPendingMissionLocked(vs, nextAt)
		switch nextKind {
		case 1:
			vs.blackoutUntil = time.Time{}
			vs.flags.CompanionTrunkHealthy = true
			if vs.authority == mavcodec.AuthorityMCUFailsafe {
				if vs.armed && vs.missionHoldOnRelease {
					vs.authority = mavcodec.AuthorityCompanionAutonomous
					vs.flags.TeleopDeadmanClamped = false
				} else {
					vs.authority = mavcodec.AuthorityCompanionTeleop
				}
				if vs.armed {
					vs.mode = mavcodec.ModeHoldPosition
				} else {
					vs.mode = mavcodec.ModeDisarmed
				}
				clearCommandedMotionLocked(vs)
			}
			if s.canEmitPeriodicHeartbeatLocked(vs, nextAt) {
				_ = s.sendVehicleHeartbeatLocked(vs)
			}
		case 2:
			vs.teleopActive = false
			vs.hasTeleopRx = false
			vs.lastTeleopAt = time.Time{}
			vs.cmdVel = [3]float64{}
			vs.yawRateDegS = 0
			if vs.missionTeleopTakeover {
				vs.missionTeleopTakeover = false
				vs.missionHoldOnRelease = true
				vs.flags.TeleopDeadmanClamped = false
				if vs.armed {
					vs.mode = mavcodec.ModeHoldPosition
				}
				if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
					vs.authority = mavcodec.AuthorityCompanionAutonomous
				}
			} else {
				vs.flags.TeleopDeadmanClamped = true
			}
			recomputeEffectiveVelLocked(vs)
			if s.canEmitPeriodicHeartbeatLocked(vs, nextAt) {
				_ = s.sendVehicleHeartbeatLocked(vs)
			}
		case 3:
			for _, m := range vs.mission.pollUploadTimers(nextAt) {
				_ = s.sendFrameLocked(vs, m)
			}
		case 4:
			if curr, ok := vs.mission.pollPeriodicCurrent(now); ok {
				_ = s.sendFrameLocked(vs, curr)
			}
		}
		fired = true
	}
	if fired {
		advanceVehicleMotionLocked(vs, now)
		s.flushPendingMissionLocked(vs, now)
	}
	return fired
}

func (s *Swarm) advanceAllMotionLocked(now time.Time) {
	for _, vs := range s.allPeersLocked() {
		advanceVehicleMotionLocked(vs, now)
		s.flushPendingMissionLocked(vs, now)
	}
}

func isAutonomousDemoOrbitLocked(vs *simVehicle) bool {
	return vs != nil &&
		vs.armed &&
		vs.mode == mavcodec.ModeAutonomousVelocity &&
		vs.authority == mavcodec.AuthorityCompanionAutonomous &&
		vs.mission.runnerState != missionRunnerRunning &&
		!vs.missionZeroedAuto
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

func applyMissionGuidanceVelocityLocked(vs *simVehicle, velNE [2]float64) {
	vs.cmdVel = [3]float64{velNE[0], velNE[1], 0}
	vs.yawRateDegS = 0
	if math.Hypot(velNE[0], velNE[1]) > degenerateDistM {
		vs.yawDeg = normalizeDeg360(math.Atan2(velNE[1], velNE[0]) * 180.0 / math.Pi)
	}
	recomputeEffectiveVelLocked(vs)
}

func completeMissionToHoldLocked(vs *simVehicle) {
	vs.missionTeleopTakeover = false
	vs.missionZeroedAuto = false
	vs.missionHoldOnRelease = true
	if vs.armed {
		vs.mode = mavcodec.ModeHoldPosition
	}
	if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
		vs.authority = mavcodec.AuthorityCompanionAutonomous
	}
	vs.flags.TeleopDeadmanClamped = false
	clearCommandedMotionLocked(vs)
	vs.pendingMissionHB = true
}

func advanceVehicleMotionLocked(vs *simVehicle, until time.Time) {
	if vs == nil {
		return
	}
	if !vs.hasLastMotionAt {
		if until.IsZero() {
			return
		}
		vs.lastMotionAt = until
		vs.hasLastMotionAt = true
		return
	}
	if !until.After(vs.lastMotionAt) {
		return
	}
	startAt := vs.lastMotionAt
	dt := until.Sub(startAt).Seconds()
	vs.lastMotionAt = until
	if dt <= 0 || vs.periodicPaused || !vs.armed || vs.poseLess {
		return
	}
	if vs.mission.runnerState == missionRunnerRunning {
		maxStep := time.Duration(purePursuitMaxStepSec * float64(time.Second))
		cur := startAt
		for cur.Before(until) && vs.mission.runnerState == missionRunnerRunning {
			stepEnd := cur.Add(maxStep)
			if stepEnd.After(until) {
				stepEnd = until
			}
			stepDt := stepEnd.Sub(cur).Seconds()
			velNE, completed, active, msgs := vs.mission.stepGuidance(
				cur,
				[2]float64{vs.ned[0], vs.ned[1]},
				vs.domain,
			)
			if len(msgs) > 0 {
				vs.pendingMissionOut = append(vs.pendingMissionOut, msgs...)
			}
			if completed {
				completeMissionToHoldLocked(vs)
				break
			}
			if active {
				applyMissionGuidanceVelocityLocked(vs, velNE)
			}
			if stepDt > 0 {
				vs.ned[0] += vs.vel[0] * stepDt
				vs.ned[1] += vs.vel[1] * stepDt
				vs.ned[2] += vs.vel[2] * stepDt
				velNE2, completed2, active2, msgs2 := vs.mission.stepGuidance(
					stepEnd,
					[2]float64{vs.ned[0], vs.ned[1]},
					vs.domain,
				)
				if len(msgs2) > 0 {
					vs.pendingMissionOut = append(vs.pendingMissionOut, msgs2...)
				}
				if completed2 {
					completeMissionToHoldLocked(vs)
					break
				}
				if active2 {
					applyMissionGuidanceVelocityLocked(vs, velNE2)
				}
			}
			cur = stepEnd
		}
		return
	}
	if !isAutonomousDemoOrbitLocked(vs) {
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
	if !vs.armed || vs.poseLess || vs.mode == mavcodec.ModeHoldPosition {
		vs.vel = [3]float64{}
		return
	}
	if isAutonomousDemoOrbitLocked(vs) {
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

func (s *Swarm) readVehicleLoop(vs *simVehicle) {
	defer s.rxWg.Done()
	if vs == nil || vs.conn == nil {
		return
	}
	buf := make([]byte, 512)
	for {
		n, _, err := vs.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if !s.cfg.signingKey.IsZero() {
			frame, sig, decErr := mavcodec.DecodeVerifiedFrame(buf[:n], s.cfg.signingKey)
			if decErr != nil {
				continue
			}
			s.mu.Lock()
			now := s.cfg.nowFn()
			if vs.inSigningTs == nil {
				vs.inSigningTs = make(map[signingStreamKey]uint64)
			}
			skey := signingStreamKey{
				linkID: sig.LinkID,
				sysID:  frame.SystemID,
				compID: frame.ComponentID,
			}
			if prevTs, seen := vs.inSigningTs[skey]; seen && sig.Timestamp <= prevTs {
				s.mu.Unlock()
				continue
			}
			if vs.ingress == IngressNetworkSigned {
				nowTicks, tsErr := mavcodec.SigningTimestampFromTime(now.UTC())
				if tsErr == nil {
					vs.observeSigningClock(nowTicks)
				}
				if !exemptFromStartClockBound(vs.domain, frame.Message) {
					if tsErr != nil ||
						!vs.hasStartWatermark ||
						absDiffU64(sig.Timestamp, nowTicks) > SigningStartCommandMaxOffset ||
						sig.Timestamp <= vs.startWatermark+SigningStartCommandMaxOffset {
						s.mu.Unlock()
						continue
					}
				}
			}
			vs.inSigningTs[skey] = sig.Timestamp
			s.receivedFrames.Add(1)
			wake := s.handleInboundFrameWithAuthLocked(vs, frame, now, true)
			s.mu.Unlock()
			if wake {
				s.signalDeadlineWake()
			}
			continue
		}

		frame, decErr := mavcodec.DecodeFrame(buf[:n])
		if decErr != nil {
			continue
		}
		s.receivedFrames.Add(1)
		s.mu.Lock()
		wake := s.handleInboundFrameWithAuthLocked(vs, frame, s.cfg.nowFn(), false)
		s.mu.Unlock()
		if wake {
			s.signalDeadlineWake()
		}
	}
}

func (s *Swarm) handleInboundFrameLocked(vs *simVehicle, frame mavcodec.Frame, now time.Time) bool {
	return s.handleInboundFrameWithAuthLocked(vs, frame, now, false)
}

func (s *Swarm) handleInboundFrameWithAuthLocked(vs *simVehicle, frame mavcodec.Frame, now time.Time, signedVerified bool) bool {
	// Reconcile elapsed deadlines and integrate position/yaw up to event receipt time BEFORE
	// inspecting authority, mode, or heading so incoming LOCAL_NED/BODY_NED setpoints and
	// hold/mode/fault/arm/mission commands never outrun an expired deadman/blackout/upload timer
	// or rotate by stale yaw.
	deadlineFired := s.checkVehicleDeadlinesLocked(vs, now)
	advanceVehicleMotionLocked(vs, now)
	s.flushPendingMissionLocked(vs, now)

	if vs.ingress == IngressUntrustedNetworkTelemetryOnly {
		if cmd, ok := frame.Message.(mavcodec.CommandLong); ok && targetsThisNode(vs.sysid, cmd.TargetSystem, cmd.TargetComponent) {
			if vs.dropAckCount > 0 {
				vs.dropAckCount--
				holdoff := dropAckStandardHeartbeatHoldoff
				if vs.linkTier == mavcodec.LinkTierMeshSupervisory {
					holdoff = dropAckSupervisoryHeartbeatHoldoff
				}
				if until := now.Add(holdoff); until.After(vs.suppressHeartbeatUntil) {
					vs.suppressHeartbeatUntil = until
				}
				return deadlineFired
			}
			if err := s.sendFrameLocked(vs, mavcodec.CommandAck{
				Command:         cmd.Command,
				Result:          mavcodec.MAVResultDenied,
				TargetSystem:    frame.SystemID,
				TargetComponent: frame.ComponentID,
			}); err == nil {
				s.sentAcks.Add(1)
			}
		}
		return deadlineFired
	}

	peer := missionPeer{sysID: frame.SystemID, compID: frame.ComponentID}

	switch msg := frame.Message.(type) {
	case mavcodec.Heartbeat:
		if frame.SystemID >= 1 && msg.Type == mavcodec.MAVTypeGCS {
			vs.gcsHeartbeatCount++
		}
		return deadlineFired

	case mavcodec.MissionRequestList:
		if vs.poseLess || !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		for _, reply := range vs.mission.handleMissionRequestList(peer, msg) {
			_ = s.sendFrameLocked(vs, reply)
		}
		return deadlineFired

	case mavcodec.MissionCount:
		if vs.poseLess || !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		for _, reply := range vs.mission.handleMissionCount(now, peer, msg) {
			_ = s.sendFrameLocked(vs, reply)
		}
		return vs.mission.staging != nil || deadlineFired

	case mavcodec.MissionClearAll:
		if vs.poseLess || !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		replies, _ := vs.mission.handleMissionClearAll(now, peer, msg)
		for _, reply := range replies {
			_ = s.sendFrameLocked(vs, reply)
		}
		return deadlineFired

	case mavcodec.MissionRequestInt:
		if vs.poseLess || !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		for _, reply := range vs.mission.handleMissionRequestInt(peer, msg) {
			_ = s.sendFrameLocked(vs, reply)
		}
		return deadlineFired

	case mavcodec.MissionItemInt:
		if vs.poseLess || !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		for _, reply := range vs.mission.handleMissionItemInt(now, peer, msg, s.cfg.originLLA) {
			_ = s.sendFrameLocked(vs, reply)
		}
		return vs.mission.staging != nil || deadlineFired

	case mavcodec.SetPositionTargetLocalNED:
		if vs.poseLess || vs.linkTier == mavcodec.LinkTierMeshSupervisory {
			return deadlineFired
		}
		if !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		if msg.TypeMask != PositionTargetVelocityYawRateMask {
			return deadlineFired
		}
		canMissionTakeover := vs.authority == mavcodec.AuthorityCompanionAutonomous &&
			(vs.mission.runnerState == missionRunnerRunning || vs.missionHoldOnRelease)
		if !vs.armed || (vs.authority != mavcodec.AuthorityCompanionTeleop && !canMissionTakeover) {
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
		prevAuth := vs.authority
		prevClamped := vs.flags.TeleopDeadmanClamped

		if curr, paused := vs.mission.pauseFromTakeover(now); paused {
			_ = s.sendFrameLocked(vs, curr)
			vs.missionTeleopTakeover = true
			vs.missionHoldOnRelease = true
			vs.missionZeroedAuto = false
		} else if canMissionTakeover {
			vs.missionTeleopTakeover = true
			vs.missionHoldOnRelease = true
			vs.missionZeroedAuto = false
		}
		vs.authority = mavcodec.AuthorityCompanionTeleop
		vs.mode = mavcodec.ModeTeleopVelocity
		vs.cmdVel = [3]float64{vN, vE, vz}
		vs.yawRateDegS = cleanZero(yawRate * 180.0 / math.Pi)
		vs.flags.TeleopDeadmanClamped = false
		vs.hasTeleopRx = true
		vs.lastTeleopAt = now
		vs.teleopActive = vN != 0 || vE != 0 || vz != 0 || yawRate != 0
		if signedVerified && !s.cfg.signingKey.IsZero() && vs.teleopActive {
			vs.verifiedNonZeroTeleopCount++
			vs.lastVerifiedNonZeroVel = vs.cmdVel
		}
		recomputeEffectiveVelLocked(vs)
		if (vs.mode != prevMode || vs.authority != prevAuth || vs.flags.TeleopDeadmanClamped != prevClamped) &&
			s.canEmitPeriodicHeartbeatLocked(vs, now) {
			_ = s.sendVehicleHeartbeatLocked(vs)
		}
		return true

	case mavcodec.CommandLong:
		if !targetsThisNode(vs.sysid, msg.TargetSystem, msg.TargetComponent) {
			return deadlineFired
		}
		result, extraMsgs, wake := applyCommandWithExtraLocked(vs, msg, now)
		if signedVerified && !s.cfg.signingKey.IsZero() &&
			result == mavcodec.MAVResultAccepted &&
			msg.Command == mavcodec.MAVCmdUser1 &&
			msg.Param5 == 0 {
			vs.verifiedDisarmCount++
		}
		if vs.dropAckCount > 0 {
			vs.dropAckCount--
			holdoff := dropAckStandardHeartbeatHoldoff
			if vs.linkTier == mavcodec.LinkTierMeshSupervisory {
				holdoff = dropAckSupervisoryHeartbeatHoldoff
			}
			if until := now.Add(holdoff); until.After(vs.suppressHeartbeatUntil) {
				vs.suppressHeartbeatUntil = until
			}
			for _, extra := range extraMsgs {
				_ = s.sendFrameLocked(vs, extra)
			}
			return wake || deadlineFired
		}
		if err := s.sendFrameLocked(vs, mavcodec.CommandAck{
			Command:         msg.Command,
			Result:          result,
			TargetSystem:    frame.SystemID,
			TargetComponent: frame.ComponentID,
		}); err == nil {
			s.sentAcks.Add(1)
		}
		for _, extra := range extraMsgs {
			_ = s.sendFrameLocked(vs, extra)
		}
		if result == mavcodec.MAVResultAccepted && !s.isHeartbeatSuppressedLocked(vs, now) {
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

func canExecuteMissionLocked(vs *simVehicle) bool {
	return vs != nil &&
		vs.linkTier == mavcodec.LinkTierSITLLocal &&
		(vs.domain == mavcodec.DomainRover || vs.domain == mavcodec.DomainSurfaceBoat)
}

func missionReadyToRunLocked(vs *simVehicle) bool {
	return vs != nil &&
		vs.armed &&
		!vs.poseLess &&
		vs.flags.CompanionTrunkHealthy &&
		vs.authority != mavcodec.AuthorityDirectCRSFOverride &&
		vs.authority != mavcodec.AuthorityMCUFailsafe &&
		!math.IsNaN(vs.ned[0]) && !math.IsInf(vs.ned[0], 0) &&
		!math.IsNaN(vs.ned[1]) && !math.IsInf(vs.ned[1], 0)
}

func applyCommandLocked(vs *simVehicle, msg mavcodec.CommandLong, now time.Time) (uint8, bool) {
	res, _, wake := applyCommandWithExtraLocked(vs, msg, now)
	return res, wake
}

func applyCommandWithExtraLocked(vs *simVehicle, msg mavcodec.CommandLong, now time.Time) (uint8, []mavcodec.Message, bool) {
	if vs.poseLess || !allCommandParamsFinite(msg) {
		return mavcodec.MAVResultDenied, nil, false
	}
	switch msg.Command {
	case mavcodec.MAVCmdComponentArmDisarm:
		// Matches boxbotix/bbstack @ c3227154686a562c3871e92086ff9cd938d947a9:
		// deny MAVLink ARM_DISARM until companion arm request frame & MCU-side checks land (bbstack#90).
		return mavcodec.MAVResultDenied, nil, false

	case mavcodec.MAVCmdNavLoiterUnlim:
		advanceVehicleMotionLocked(vs, now)
		var extra []mavcodec.Message
		if curr, paused := vs.mission.pauseFromTakeover(now); paused {
			extra = append(extra, curr)
			vs.missionHoldOnRelease = true
		}
		vs.missionTeleopTakeover = false
		vs.missionZeroedAuto = false
		vs.mode = mavcodec.ModeHoldPosition
		if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
			if vs.missionHoldOnRelease {
				vs.authority = mavcodec.AuthorityCompanionAutonomous
			} else {
				vs.authority = mavcodec.AuthorityCompanionTeleop
			}
		}
		vs.flags.TeleopDeadmanClamped = false
		clearCommandedMotionLocked(vs)
		return mavcodec.MAVResultAccepted, extra, false

	case mavcodec.MAVCmdDoSetMode:
		baseFlags, ok := exactU8(msg.Param1)
		if !ok || (baseFlags&mavcodec.ModeFlagCustomModeEnabled) == 0 {
			return mavcodec.MAVResultDenied, nil, false
		}
		cmMode, ok := decodeSetModeParam2(msg.Param2, vs.domain)
		if !ok {
			return mavcodec.MAVResultDenied, nil, false
		}
		advanceVehicleMotionLocked(vs, now)
		vs.flags.TeleopDeadmanClamped = false
		var extra []mavcodec.Message
		switch cmMode {
		case mavcodec.ModeTeleopVelocity:
			if curr, paused := vs.mission.pauseFromTakeover(now); paused {
				extra = append(extra, curr)
				vs.missionTeleopTakeover = true
				vs.missionHoldOnRelease = true
			} else if vs.missionHoldOnRelease {
				vs.missionTeleopTakeover = true
			}
			vs.missionZeroedAuto = false
			vs.mode = mavcodec.ModeTeleopVelocity
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionTeleop
			}
			clearCommandedMotionLocked(vs)
			vs.hasTeleopRx = true
			vs.lastTeleopAt = now
			return mavcodec.MAVResultAccepted, extra, true
		case mavcodec.ModeAutonomousVelocity:
			if curr, paused := vs.mission.pauseFromTakeover(now); paused {
				extra = append(extra, curr)
			}
			vs.missionTeleopTakeover = false
			vs.mode = mavcodec.ModeAutonomousVelocity
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionAutonomous
			}
			if len(vs.mission.store) > 0 {
				vs.missionZeroedAuto = true
				vs.missionHoldOnRelease = true
			} else {
				vs.missionZeroedAuto = false
				vs.missionHoldOnRelease = false
				reanchorOrbitLocked(vs)
			}
			clearCommandedMotionLocked(vs)
			return mavcodec.MAVResultAccepted, extra, false
		case mavcodec.ModeHoldPosition:
			if curr, paused := vs.mission.pauseFromTakeover(now); paused {
				extra = append(extra, curr)
				vs.missionHoldOnRelease = true
			}
			vs.missionTeleopTakeover = false
			vs.missionZeroedAuto = false
			vs.mode = mavcodec.ModeHoldPosition
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				if vs.missionHoldOnRelease {
					vs.authority = mavcodec.AuthorityCompanionAutonomous
				} else {
					vs.authority = mavcodec.AuthorityCompanionTeleop
				}
			}
			clearCommandedMotionLocked(vs)
			return mavcodec.MAVResultAccepted, extra, false
		default:
			return mavcodec.MAVResultDenied, nil, false
		}

	case mavcodec.MAVCmdMissionStart:
		advanceVehicleMotionLocked(vs, now)
		if !canExecuteMissionLocked(vs) || !missionReadyToRunLocked(vs) {
			return mavcodec.MAVResultDenied, nil, false
		}
		velNE, extra, res := vs.mission.start(
			now,
			msg.Param1,
			msg.Param2,
			[5]float32{msg.Param3, msg.Param4, msg.Param5, msg.Param6, msg.Param7},
			[2]float64{vs.ned[0], vs.ned[1]},
			vs.domain,
		)
		if res != mavcodec.MAVResultAccepted {
			return res, nil, false
		}
		vs.missionTeleopTakeover = false
		vs.missionHoldOnRelease = false
		vs.missionZeroedAuto = false
		vs.teleopActive = false
		vs.hasTeleopRx = false
		vs.lastTeleopAt = time.Time{}
		vs.flags.TeleopDeadmanClamped = false
		vs.authority = mavcodec.AuthorityCompanionAutonomous
		vs.mode = mavcodec.ModeAutonomousVelocity
		applyMissionGuidanceVelocityLocked(vs, velNE)
		return mavcodec.MAVResultAccepted, extra, false

	case mavcodec.MAVCmdDoPauseContinue:
		advanceVehicleMotionLocked(vs, now)
		if !canExecuteMissionLocked(vs) {
			return mavcodec.MAVResultDenied, nil, false
		}
		if msg.Param1 == 0.0 {
			extra, res := vs.mission.pause(now)
			if res != mavcodec.MAVResultAccepted {
				return res, nil, false
			}
			vs.missionTeleopTakeover = false
			vs.missionZeroedAuto = false
			vs.missionHoldOnRelease = true
			if vs.armed {
				vs.mode = mavcodec.ModeHoldPosition
			}
			if vs.authority != mavcodec.AuthorityDirectCRSFOverride && vs.authority != mavcodec.AuthorityMCUFailsafe {
				vs.authority = mavcodec.AuthorityCompanionAutonomous
			}
			vs.flags.TeleopDeadmanClamped = false
			clearCommandedMotionLocked(vs)
			return mavcodec.MAVResultAccepted, extra, false
		}
		if msg.Param1 == 1.0 {
			if !missionReadyToRunLocked(vs) {
				return mavcodec.MAVResultDenied, nil, false
			}
			velNE, extra, res := vs.mission.resume(
				now,
				[2]float64{vs.ned[0], vs.ned[1]},
				vs.domain,
			)
			if res != mavcodec.MAVResultAccepted {
				return res, nil, false
			}
			vs.missionTeleopTakeover = false
			vs.missionHoldOnRelease = false
			vs.missionZeroedAuto = false
			vs.teleopActive = false
			vs.hasTeleopRx = false
			vs.lastTeleopAt = time.Time{}
			vs.flags.TeleopDeadmanClamped = false
			vs.authority = mavcodec.AuthorityCompanionAutonomous
			vs.mode = mavcodec.ModeAutonomousVelocity
			applyMissionGuidanceVelocityLocked(vs, velNE)
			return mavcodec.MAVResultAccepted, extra, false
		}
		return mavcodec.MAVResultDenied, nil, false

	case mavcodec.MAVCmdDoSetMissionCurrent:
		advanceVehicleMotionLocked(vs, now)
		if !canExecuteMissionLocked(vs) {
			return mavcodec.MAVResultDenied, nil, false
		}
		poseOK := !vs.poseLess &&
			!math.IsNaN(vs.ned[0]) && !math.IsInf(vs.ned[0], 0) &&
			!math.IsNaN(vs.ned[1]) && !math.IsInf(vs.ned[1], 0)
		velNE, updateVel, extra, res := vs.mission.setCurrent(
			now,
			msg.Param1,
			msg.Param2,
			poseOK,
			[2]float64{vs.ned[0], vs.ned[1]},
			vs.domain,
		)
		if res != mavcodec.MAVResultAccepted {
			return res, nil, false
		}
		if updateVel {
			applyMissionGuidanceVelocityLocked(vs, velNE)
		}
		return mavcodec.MAVResultAccepted, extra, false

	case mavcodec.MAVCmdUser1:
		// Matches boxbotix/bbstack @ c3227154686a562c3871e92086ff9cd938d947a9:
		// sitl-local + LoopbackTrusted only;
		// param1 = trunk_blackout_ms (exact u32 in 0..=16_777_216; 0 unchanged),
		// param2 = crsf_override_active (<0 unchanged, 0 off, 1 on),
		// param3, param4 = drift_ned_m_s [north, east] (water current on SurfaceBoat, wind on Quadcopter, ignored on Rover),
		// param5 = arm_switch_high (<0 unchanged, 0 disarmed, 1 armed).
		if vs.linkTier != mavcodec.LinkTierSITLLocal || vs.ingress != IngressLoopbackTrusted {
			return mavcodec.MAVResultDenied, nil, false
		}
		blackoutMs, ok := exactU32Ms(msg.Param1)
		if !ok {
			return mavcodec.MAVResultDenied, nil, false
		}
		crsfOn, hasCRSF, ok := sitlSwitchParam(msg.Param2)
		if !ok {
			return mavcodec.MAVResultDenied, nil, false
		}
		armHigh, hasArm, ok := sitlSwitchParam(msg.Param5)
		if !ok {
			return mavcodec.MAVResultDenied, nil, false
		}

		advanceVehicleMotionLocked(vs, now)

		wake := false
		var missionBurst *mavcodec.MissionCurrent
		if blackoutMs > 0 {
			if curr, paused := vs.mission.pauseFromTakeover(now); paused {
				c := curr
				missionBurst = &c
				vs.missionHoldOnRelease = true
			} else if vs.missionTeleopTakeover {
				vs.missionHoldOnRelease = true
			}
			vs.missionTeleopTakeover = false
			vs.missionZeroedAuto = false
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
				if curr, paused := vs.mission.pauseFromTakeover(now); paused {
					c := curr
					missionBurst = &c
					vs.missionHoldOnRelease = true
				} else if vs.missionTeleopTakeover {
					vs.missionHoldOnRelease = true
				}
				vs.missionTeleopTakeover = false
				vs.missionZeroedAuto = false
				vs.authority = mavcodec.AuthorityDirectCRSFOverride
				vs.mode = mavcodec.ModeHoldPosition
				vs.flags.TeleopDeadmanClamped = true
				clearCommandedMotionLocked(vs)
			} else if vs.authority == mavcodec.AuthorityDirectCRSFOverride {
				vs.missionTeleopTakeover = false
				if vs.armed && vs.missionHoldOnRelease {
					vs.authority = mavcodec.AuthorityCompanionAutonomous
					vs.mode = mavcodec.ModeHoldPosition
				} else {
					vs.authority = mavcodec.AuthorityCompanionTeleop
					if vs.armed {
						vs.mode = mavcodec.ModeTeleopVelocity
					} else {
						vs.mode = mavcodec.ModeDisarmed
					}
				}
				vs.flags.TeleopDeadmanClamped = false
				recomputeEffectiveVelLocked(vs)
			}
		}
		if hasArm {
			vs.armed = armHigh
			if !armHigh {
				if _, curr, reset := vs.mission.disarmToIdle(now); reset {
					c := curr
					missionBurst = &c
				}
				vs.missionTeleopTakeover = false
				vs.missionHoldOnRelease = false
				vs.missionZeroedAuto = false
				vs.mode = mavcodec.ModeDisarmed
				clearCommandedMotionLocked(vs)
			} else if vs.mode == mavcodec.ModeDisarmed {
				vs.mode = mavcodec.ModeTeleopVelocity
				if vs.authority == mavcodec.AuthorityCompanionAutonomous {
					vs.authority = mavcodec.AuthorityCompanionTeleop
				}
				recomputeEffectiveVelLocked(vs)
			} else {
				if vs.mode == mavcodec.ModeAutonomousVelocity && len(vs.mission.store) == 0 && !vs.missionZeroedAuto {
					reanchorOrbitLocked(vs)
				}
				recomputeEffectiveVelLocked(vs)
			}
		}
		if vs.domain != mavcodec.DomainRover {
			vs.crossCurrentNED = [2]float64{cleanZero(float64(msg.Param3)), cleanZero(float64(msg.Param4))}
			recomputeEffectiveVelLocked(vs)
		}
		var extra []mavcodec.Message
		if missionBurst != nil {
			extra = append(extra, *missionBurst)
		}
		return mavcodec.MAVResultAccepted, extra, wake

	default:
		return mavcodec.MAVResultUnsupported, nil, false
	}
}

func (s *Swarm) sendAllHeartbeatsLocked(now time.Time) error {
	var firstErr error
	for _, vs := range s.allPeersLocked() {
		if !s.canEmitPeriodicHeartbeatLocked(vs, now) {
			continue
		}
		if err := s.sendVehicleHeartbeatLocked(vs); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Swarm) sendSysStatusLocked(vs *simVehicle) error {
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
	return nil
}

func (s *Swarm) sendVehiclePositionLocked(vs *simVehicle, bootMs uint32) error {
	if err := validateWireKinematics(vs.ned, vs.vel, s.cfg.originLLA); err != nil {
		s.sendErrors.Add(1)
		return err
	}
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
	return nil
}

func (s *Swarm) sendVehicleKinematicsLocked(vs *simVehicle, now time.Time) error {
	if err := s.sendSysStatusLocked(vs); err != nil {
		return err
	}
	if vs.poseLess {
		return nil
	}
	bootMs := uint32(max(int64(0), now.Sub(s.startedAt).Milliseconds()))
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
	return s.sendVehiclePositionLocked(vs, bootMs)
}

func (s *Swarm) sendAllKinematicsLocked(now time.Time) error {
	var firstErr error
	for _, vs := range s.allPeersLocked() {
		if vs == nil || vs.periodicPaused {
			continue
		}
		if err := s.sendVehicleKinematicsLocked(vs, now); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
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
	if vs == nil || vs.conn == nil || s.cfg.targetAddr == nil {
		s.sendErrors.Add(1)
		return errors.New("mocksitl: vehicle UDP socket not open")
	}
	vs.seq++
	frame := mavcodec.Frame{
		Sequence:    vs.seq,
		SystemID:    vs.sysid,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     msg,
	}
	var (
		raw []byte
		err error
	)
	if !s.cfg.signingKey.IsZero() {
		nowTicks, tsErr := mavcodec.SigningTimestampFromTime(s.cfg.nowFn().UTC())
		if tsErr != nil {
			s.sendErrors.Add(1)
			return tsErr
		}
		ts := vs.lastOutSigningTs + 1
		if nowTicks > ts {
			ts = nowTicks
		}
		vs.lastOutSigningTs = ts
		raw, err = mavcodec.EncodeSignedFrame(frame, s.cfg.signingKey, 0, ts)
	} else {
		raw, err = mavcodec.EncodeFrame(frame)
	}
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
