package mavlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/types"
)

const (
	udpReadBufferBytes = 2048

	// DSCPEF is the RFC 3246 Expedited Forwarding DSCP codepoint (46 / 0x2E) used to
	// prioritize outbound MAVLink v2 UDP C2 and heartbeat datagrams in router queues.
	DSCPEF = 0x2E
	// TOSEF is the 8-bit IPv4 IP_TOS / IPv6 IPV6_TCLASS octet for DSCPEF with ECN 0b00 (0xB8).
	TOSEF = DSCPEF << 2
)

type transportHolder struct {
	tr DatagramTransport
}

func vehicleStripeIndex(vkey string) uint8 {
	var h uint32 = 2166136261
	for i := 0; i < len(vkey); i++ {
		h ^= uint32(vkey[i])
		h *= 16777619
	}
	return uint8(h ^ (h >> 8) ^ (h >> 16) ^ (h >> 24))
}

// Component is the SemEngine `input` LifecycleComponent ("mavlink-udp") that routes
// `0xB1` vehicle telemetry across the 3-lane hybrid SKG architecture via an internal
// 4-method DatagramTransport seam keyed by canonical `(endpoint, sysid)` identity.
type Component struct {
	settings  resolvedSettings
	deps      component.Dependencies
	logger    *slog.Logger
	tracker   *Tracker
	publisher *Publisher
	lifecycle component.Lifecycle

	transport atomic.Pointer[transportHolder]
	boundAddr atomic.Pointer[netip.AddrPort]

	// vehicleMu serializes per-(endpoint, sysid) Tracker transitions with Core NATS
	// Lane 1 / Lane 3 publication across readLoop and tickLoop via 256 FNV-1a stripes.
	vehicleMu [256]sync.Mutex

	actuationHooks atomic.Pointer[actuationCallbacks]
	wallNowFn      atomic.Pointer[func() time.Time]
	monoNowFn      atomic.Pointer[func() time.Time]
	signing        atomic.Pointer[signingState]

	skgIntervalNs  atomic.Int64
	skgRateChanged chan struct{}

	udpDatagramsRead          atomic.Uint64
	acceptedFrames            atomic.Uint64
	decodeErrors              atomic.Uint64
	lane1FramesPublished      atomic.Uint64
	lane1PublishErrors        atomic.Uint64
	lane1FramesPublishedBySys [256]atomic.Uint64
	readLoopBusyNs            atomic.Uint64

	// Test-only synchronization and in-memory transport injection hooks (nil in production).
	testTransport     DatagramTransport
	beforeIngestFrame func(frame mavcodec.Frame)
	afterSilenceEval  func(ev TransitionEvent)
	beforeSignedWrite func(frame mavcodec.Frame, raw []byte)
	setsockoptIntFn   func(fd, level, opt, value int) error

	runMu     sync.Mutex
	runCancel context.CancelFunc
	wg        sync.WaitGroup
}

type actuationCallbacks struct {
	onEvent        func(TransitionEvent)
	onAck          func(sysid uint8, ack mavcodec.CommandAck, observedAt time.Time)
	onAckFrame     func(sysid, seq uint8, ack mavcodec.CommandAck, observedAt time.Time)
	onAckKeyFrame  func(vkey string, peer netip.AddrPort, sysid, seq uint8, ack mavcodec.CommandAck, observedAt time.Time)
	onMissionFrame func(MissionReplyFrame)
	onEvict        func(EvictedSession)
}

var (
	_ component.Discoverable       = (*Component)(nil)
	_ component.LifecycleComponent = (*Component)(nil)
)

// Register registers the "mavlink-udp" input component factory with registry.
func Register(registry *component.Registry) error {
	return RegisterWithHook(registry, nil)
}

// RegisterWithHook registers the "mavlink-udp" factory and invokes onCreated
// whenever a Component instance is constructed (used by host.Runtime to expose
// peer endpoint lookup without global state).
func RegisterWithHook(registry *component.Registry, onCreated func(*Component)) error {
	if registry == nil {
		return errors.New("mavlink: nil component registry")
	}
	return registry.Register(component.Registration{
		Name:        FactoryName,
		Type:        types.ComponentTypeInput,
		Protocol:    "mavlink",
		Domain:      "robotics",
		Description: "Clean-room 0xB1 MAVLink v2 UDP telemetry and 3-lane SKG ingest adapter",
		Version:     "0.1.0",
		Schema:      configSchema,
		Factory: func(rawConfig json.RawMessage, deps component.Dependencies) (component.Discoverable, error) {
			comp, err := NewComponent(rawConfig, deps)
			if err != nil {
				return nil, err
			}
			if onCreated != nil {
				onCreated(comp)
			}
			return comp, nil
		},
		Ports: declarePorts,
	})
}

// NewComponent validates rawConfig and constructs an unstarted MAVLink v2 UDP Component.
func NewComponent(rawConfig json.RawMessage, deps component.Dependencies) (*Component, error) {
	settings, err := resolveConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	org := deps.Platform.Org
	if org == "" {
		org = "boxbotix"
	}
	platform := deps.Platform.Platform
	if platform == "" {
		platform = "bbops"
	}
	tracker, err := NewTrackerWithOptions(org, platform, settings.linkTimeout, settings.supervisoryTimeout, settings.allowedPeers)
	if err != nil {
		return nil, err
	}
	if err := tracker.SetGCSSysID(settings.gcsSysID); err != nil {
		return nil, err
	}
	logger := deps.GetLoggerWithComponent(DefaultInstanceName)
	c := &Component{
		settings:       settings,
		deps:           deps,
		logger:         logger,
		tracker:        tracker,
		skgRateChanged: make(chan struct{}, 1),
	}
	c.skgIntervalNs.Store(settings.skgInterval.Nanoseconds())
	c.publisher = NewPublisher(
		settings.entitySubject,
		func(ctx context.Context, subject string, msgs [][]byte) error {
			if c.deps.NATSClient == nil {
				return errors.New("mavlink: nil NATS client")
			}
			return c.deps.NATSClient.PublishBatchToStream(ctx, subject, msgs)
		},
		tracker.BuildUrgentBatch,
		tracker.BuildPeriodicBatch,
		c.lifecycle.CountError,
	)
	c.publisher.SetActiveSessionGen(tracker.ActiveSessionGen)
	tracker.SetOnEvict(func(ev EvictedSession) {
		if c.publisher != nil {
			c.publisher.RetireSession(ev.VehicleKey, ev.SessionGen)
		}
	})
	return c, nil
}

// InputPorts implements component.Discoverable.
func (c *Component) InputPorts() []component.Port {
	return []component.Port{c.settings.inputPort}
}

// OutputPorts implements component.Discoverable.
func (c *Component) OutputPorts() []component.Port {
	out := make([]component.Port, len(c.settings.outputPorts))
	copy(out, c.settings.outputPorts)
	return out
}

// Health implements component.Discoverable without blocking on Start or Stop.
func (c *Component) Health() component.HealthStatus {
	return c.lifecycle.Health()
}

// DataFlow implements component.Discoverable without blocking on Start or Stop.
func (c *Component) DataFlow() component.FlowMetrics {
	return c.lifecycle.DataFlow()
}

// Initialize implements component.LifecycleComponent.
func (c *Component) Initialize() error {
	return c.lifecycle.Initialize()
}

// Start binds the configured transport (defaulting to DSCP-marked UDP) and launches
// the datagram read loop, periodic SKG snapshot ticker, and JetStream batch publisher.
func (c *Component) Start(ctx context.Context) error {
	return c.lifecycle.Start(ctx, c.start, c.cleanup)
}

// Stop cancels background workers, closes the transport, and waits for all
// goroutines to exit within ctx's deadline (`ADR-108` / `ADR-113`).
func (c *Component) Stop(ctx context.Context) error {
	return c.lifecycle.Stop(ctx)
}

// BoundAddr returns the local address reported by the active transport's LocalAddr,
// or an invalid AddrPort before Start.
func (c *Component) BoundAddr() netip.AddrPort {
	if ptr := c.boundAddr.Load(); ptr != nil {
		return *ptr
	}
	return netip.AddrPort{}
}

// UDPConn returns the underlying bound *net.UDPConn when backed by UDPDatagramTransport
// while running, or nil before Start, after Stop, or on an in-memory test transport.
func (c *Component) UDPConn() *net.UDPConn {
	holder := c.transport.Load()
	if holder == nil || holder.tr == nil {
		return nil
	}
	if udpTr, ok := holder.tr.(*UDPDatagramTransport); ok {
		return udpTr.UDPConn()
	}
	return nil
}

// GCSSysID returns the configured station outbound MAVLink system ID (`1..=255`, default `255`).
func (c *Component) GCSSysID() uint8 {
	return c.tracker.GCSSysID()
}

// SigningLinkID returns the active or configured outbound MAVLink v2 signing link_id (`0..=255`, default `1`).
func (c *Component) SigningLinkID() uint8 {
	if st := c.signing.Load(); st != nil {
		return st.linkID
	}
	return c.settings.signingLinkID
}

// PeerAddrByKey returns the pinned endpoint recorded for vehicleKey or 6-part entity ID.
func (c *Component) PeerAddrByKey(keyOrEntityID string) (netip.AddrPort, bool) {
	return c.tracker.PeerAddrByKey(keyOrEntityID)
}

// PeerAddr returns the pinned endpoint when exactly one admitted session matches sysid.
func (c *Component) PeerAddr(sysid uint8) (netip.AddrPort, bool) {
	return c.tracker.PeerAddr(sysid)
}

// PeersByKey returns a snapshot map of all admitted vehicle keys and their pinned endpoints.
func (c *Component) PeersByKey() map[string]netip.AddrPort {
	return c.tracker.PeersByKey()
}

// Peers returns a snapshot map of unambiguous single-session sysids and their pinned endpoints.
func (c *Component) Peers() map[uint8]netip.AddrPort {
	return c.tracker.Peers()
}

// ActuationTargetByKey returns the pinned endpoint and safety state for vehicleKey or 6-part entity ID.
func (c *Component) ActuationTargetByKey(keyOrEntityID string) (ActuationTarget, bool) {
	return c.tracker.ActuationTargetByKey(keyOrEntityID)
}

// ActuationTargetsForSysID returns all currently admitted vehicles' actuation targets matching sysid.
func (c *Component) ActuationTargetsForSysID(sysid uint8) []ActuationTarget {
	return c.tracker.ActuationTargetsForSysID(sysid)
}

// ActuationTarget returns the pinned endpoint and current safety state when exactly
// one admitted session matches sysid (failing closed when zero or >= 2 share sysid).
func (c *Component) ActuationTarget(sysid uint8) (ActuationTarget, bool) {
	return c.tracker.ActuationTarget(sysid)
}

// ActuationTargets returns all currently admitted vehicles' actuation targets in `(SysID, VehicleKey)` order.
func (c *Component) ActuationTargets() []ActuationTarget {
	return c.tracker.ActuationTargets()
}

// ConfigureSigning enables strict MAVLink v2 message signing and verification on c.
// Must be called before Start.
func (c *Component) ConfigureSigning(cfg SigningConfig) error {
	if cfg.GCSSysID == 0 {
		cfg.GCSSysID = c.GCSSysID()
	}
	st, err := newSigningState(cfg)
	if err != nil {
		return err
	}
	c.signing.Store(st)
	c.tracker.SetSigningActive(true)
	return nil
}

// SigningActive reports whether MAVLink v2 message signing is enabled on c.
func (c *Component) SigningActive() bool {
	return c.signing.Load() != nil
}

// SigningReplayStreamCount returns the number of admitted signed replay streams tracked by c.
func (c *Component) SigningReplayStreamCount() int {
	if st := c.signing.Load(); st != nil {
		return st.ReplayStreamCount()
	}
	return 0
}

// ShareSnapshot returns a value copy of the current VehicleSnapshot and its
// active link-tier freshness timeout for the earliest-admitted live (`!linkLost`) session matching sysid.
func (c *Component) ShareSnapshot(sysid uint8) (uxsvocab.VehicleSnapshot, time.Duration, bool) {
	return c.tracker.ShareSnapshot(sysid)
}

// ResolveObservationByKey resolves an inbound operator observation for vehicleKey or 6-part entity ID.
func (c *Component) ResolveObservationByKey(keyOrEntityID string, obsRev, authorityEpoch uint64, observedMs int64) (uint64, bool) {
	return c.tracker.ResolveObservationByKey(keyOrEntityID, obsRev, authorityEpoch, observedMs)
}

// ResolveObservation resolves an inbound operator observation when exactly one admitted session matches sysid.
func (c *Component) ResolveObservation(sysid uint8, obsRev, authorityEpoch uint64, observedMs int64) (uint64, bool) {
	return c.tracker.ResolveObservation(sysid, obsRev, authorityEpoch, observedMs)
}

// SetWallClock configures an optional wall-clock source for UTC timestamps while
// keeping monotonic elapsed-time silence tracking anchored to time.Now().
func (c *Component) SetWallClock(fn func() time.Time) {
	if fn == nil {
		c.wallNowFn.Store(nil)
		return
	}
	c.wallNowFn.Store(&fn)
}

// SetMonoClock configures an optional monotonic elapsed-time clock source for
// deterministic tests; production defaults to time.Now().
func (c *Component) SetMonoClock(fn func() time.Time) {
	if fn == nil {
		c.monoNowFn.Store(nil)
		return
	}
	c.monoNowFn.Store(&fn)
}

func (c *Component) currentClocks() (time.Time, time.Time) {
	now := time.Now()
	wall := now
	mono := now
	if ptr := c.wallNowFn.Load(); ptr != nil && *ptr != nil {
		wall = (*ptr)()
	}
	if ptr := c.monoNowFn.Load(); ptr != nil && *ptr != nil {
		mono = (*ptr)()
	}
	return wall, mono
}

// SetActuationCallbacks registers synchronous callbacks invoked on Lane 3 state
// transitions (`heartbeat_edge`, `link_lost`, etc.) and `#77 COMMAND_ACK` ingest.
func (c *Component) SetActuationCallbacks(
	onEvent func(TransitionEvent),
	onAck func(sysid uint8, ack mavcodec.CommandAck, observedAt time.Time),
) {
	if onEvent == nil && onAck == nil {
		c.actuationHooks.Store(nil)
		return
	}
	c.actuationHooks.Store(&actuationCallbacks{
		onEvent: onEvent,
		onAck:   onAck,
	})
}

// SetActuationFrameCallbacks registers synchronous callbacks invoked on Lane 3 state
// transitions and `#77 COMMAND_ACK` ingest with the originating MAVLink v2 frame sequence.
func (c *Component) SetActuationFrameCallbacks(
	onEvent func(TransitionEvent),
	onAckFrame func(sysid, seq uint8, ack mavcodec.CommandAck, observedAt time.Time),
) {
	if onEvent == nil && onAckFrame == nil {
		c.actuationHooks.Store(nil)
		return
	}
	c.actuationHooks.Store(&actuationCallbacks{
		onEvent:    onEvent,
		onAckFrame: onAckFrame,
	})
}

// SetActuationKeyCallbacks registers synchronous callbacks invoked on Lane 3 state
// transitions, endpoint-keyed `#77 COMMAND_ACK` frames, and `linkLost` session evictions.
func (c *Component) SetActuationKeyCallbacks(
	onEvent func(TransitionEvent),
	onAckKeyFrame func(vkey string, peer netip.AddrPort, sysid, seq uint8, ack mavcodec.CommandAck, observedAt time.Time),
	onEvict func(EvictedSession),
) {
	prev := c.actuationHooks.Load()
	var onMission func(MissionReplyFrame)
	if prev != nil {
		onMission = prev.onMissionFrame
	}
	if onEvent == nil && onAckKeyFrame == nil && onEvict == nil && onMission == nil {
		c.actuationHooks.Store(nil)
		return
	}
	c.actuationHooks.Store(&actuationCallbacks{
		onEvent:        onEvent,
		onAckKeyFrame:  onAckKeyFrame,
		onMissionFrame: onMission,
		onEvict:        onEvict,
	})
}

// SetMissionReplyCallback registers a synchronous callback invoked outside vehicleMu
// whenever an admitted, station-addressed `#44/#47/#51/#73` mission reply is accepted.
func (c *Component) SetMissionReplyCallback(onMission func(MissionReplyFrame)) {
	prev := c.actuationHooks.Load()
	if prev == nil && onMission == nil {
		return
	}
	var next actuationCallbacks
	if prev != nil {
		next = *prev
	}
	next.onMissionFrame = onMission
	if next.onEvent == nil &&
		next.onAck == nil &&
		next.onAckFrame == nil &&
		next.onAckKeyFrame == nil &&
		next.onMissionFrame == nil &&
		next.onEvict == nil {
		c.actuationHooks.Store(nil)
		return
	}
	c.actuationHooks.Store(&next)
}

// IngestStats reports non-blocking read-only datagram ingest, Lane 1 publish, and
// read-loop wall-time processing occupancy counters accumulated by Component since startup.
type IngestStats struct {
	UDPDatagramsRead            uint64
	AcceptedFrames              uint64
	DecodeErrors                uint64
	Lane1FramesPublished        uint64
	Lane1PublishErrors          uint64
	Lane1FramesPublishedBySysID map[uint8]uint64
	ReadLoopBusyNs              uint64
	SKGHz                       float64
}

// SetSKGHz adjusts the Lane 2 periodic SKG snapshot rate live within [MinSKGHz, MaxSKGHz]
// (1..5 Hz) without restarting the transport or losing active vehicle sessions.
func (c *Component) SetSKGHz(hz float64) error {
	if math.IsNaN(hz) || math.IsInf(hz, 0) || hz < MinSKGHz || hz > MaxSKGHz {
		return fmt.Errorf("mavlink: skg_hz %v out of range [%v, %v]", hz, MinSKGHz, MaxSKGHz)
	}
	intervalNs := int64(math.Round(float64(time.Second) / hz))
	c.skgIntervalNs.Store(intervalNs)
	if c.skgRateChanged != nil {
		select {
		case c.skgRateChanged <- struct{}{}:
		default:
		}
	}
	return nil
}

// SKGHz returns the currently active Lane 2 periodic SKG snapshot rate in Hz.
func (c *Component) SKGHz() float64 {
	if ns := c.skgIntervalNs.Load(); ns > 0 {
		return float64(time.Second) / float64(ns)
	}
	return c.settings.skgHz
}

// Stats returns a non-blocking snapshot of datagram ingest, confirmed Lane 1 publish,
// publish error, and read-loop wall occupancy counters.
func (c *Component) Stats() IngestStats {
	bySys := make(map[uint8]uint64)
	for i := range c.lane1FramesPublishedBySys {
		if n := c.lane1FramesPublishedBySys[i].Load(); n > 0 {
			bySys[uint8(i)] = n
		}
	}
	return IngestStats{
		UDPDatagramsRead:            c.udpDatagramsRead.Load(),
		AcceptedFrames:              c.acceptedFrames.Load(),
		DecodeErrors:                c.decodeErrors.Load(),
		Lane1FramesPublished:        c.lane1FramesPublished.Load(),
		Lane1PublishErrors:          c.lane1PublishErrors.Load(),
		Lane1FramesPublishedBySysID: bySys,
		ReadLoopBusyNs:              c.readLoopBusyNs.Load(),
		SKGHz:                       c.SKGHz(),
	}
}

// SendFrame encodes frame as a MAVLink v2 (`0xFD`) packet (signed when signing is
// configured) and transmits it over the active DatagramTransport to peer.
func (c *Component) SendFrame(frame mavcodec.Frame, peer netip.AddrPort) error {
	_, _, err := c.SendFrameWithTimestamp(frame, peer)
	return err
}

// SendFrameWithTimestamp encodes and sends frame to peer, returning `(sigTimestamp, true, nil)`
// when MAVLink v2 signing is active or `(0, false, nil)` when unsigned.
func (c *Component) SendFrameWithTimestamp(frame mavcodec.Frame, peer netip.AddrPort) (uint64, bool, error) {
	if !peer.IsValid() {
		return 0, false, errors.New("mavlink: invalid peer address")
	}
	holder := c.transport.Load()
	if holder == nil || holder.tr == nil {
		return 0, false, errors.New("mavlink: transport is not running")
	}
	if st := c.signing.Load(); st != nil {
		st.sendMu.Lock()
		defer st.sendMu.Unlock()
		wallNow, _ := c.currentClocks()
		raw, sigTs, err := st.EncodeOutbound(frame, wallNow)
		if err != nil {
			return 0, false, err
		}
		if c.beforeSignedWrite != nil {
			c.beforeSignedWrite(frame, raw)
		}
		if err := holder.tr.WriteDatagram(raw, peer); err != nil {
			return 0, false, err
		}
		return sigTs, true, nil
	}
	raw, err := mavcodec.EncodeFrame(frame)
	if err != nil {
		return 0, false, err
	}
	if err := holder.tr.WriteDatagram(raw, peer); err != nil {
		return 0, false, err
	}
	return 0, false, nil
}

func (c *Component) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.deps.NATSClient == nil {
		return errors.New("mavlink: NATSClient dependency is required")
	}

	var tr DatagramTransport
	if c.testTransport != nil {
		tr = c.testTransport
	} else {
		udpTr, err := ListenUDPTransport(c.settings.udpHost, c.settings.udpPort, c.logger, c.setsockoptIntFn)
		if err != nil {
			return err
		}
		tr = udpTr
	}
	c.transport.Store(&transportHolder{tr: tr})
	if ap := tr.LocalAddr(); ap.IsValid() {
		c.boundAddr.Store(&ap)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	c.runMu.Lock()
	c.runCancel = runCancel
	c.runMu.Unlock()

	c.wg.Add(3)
	go func() {
		defer c.wg.Done()
		c.readLoop(runCtx, tr)
	}()
	go func() {
		defer c.wg.Done()
		c.tickLoop(runCtx)
	}()
	go func() {
		defer c.wg.Done()
		c.publisher.Run(runCtx)
	}()

	return nil
}

func (c *Component) cleanup(ctx context.Context) error {
	c.runMu.Lock()
	cancel := c.runCancel
	c.runCancel = nil
	c.runMu.Unlock()
	if cancel != nil {
		cancel()
	}

	var closeErr error
	if holder := c.transport.Swap(nil); holder != nil && holder.tr != nil {
		if err := holder.tr.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			closeErr = fmt.Errorf("mavlink: close transport: %w", err)
		}
	}

	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return closeErr
	case <-ctx.Done():
		return errors.Join(closeErr, ctx.Err())
	}
}

func (c *Component) readLoop(ctx context.Context, tr DatagramTransport) {
	buf := make([]byte, udpReadBufferBytes)
	for {
		n, peerAddr, err := tr.ReadDatagram(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			c.lifecycle.CountError()
			continue
		}
		if n <= 0 {
			continue
		}
		c.udpDatagramsRead.Add(1)
		procStart := time.Now()

		if st := c.signing.Load(); st != nil {
			if !c.tracker.PeerAllowed(peerAddr) {
				c.decodeErrors.Add(1)
				c.lifecycle.CountError()
				c.recordReadLoopProc(procStart)
				continue
			}
			frame, sig, decErr := mavcodec.DecodeVerifiedFrame(buf[:n], st.key)
			if decErr != nil {
				c.decodeErrors.Add(1)
				c.lifecycle.CountError()
				c.recordReadLoopProc(procStart)
				continue
			}
			if c.beforeIngestFrame != nil {
				c.beforeIngestFrame(frame)
			}
			c.ingestDecodedFrame(ctx, frame, peerAddr, n, st, &sig)
			c.recordReadLoopProc(procStart)
			continue
		}

		frame, decErr := mavcodec.DecodeFrame(buf[:n])
		if decErr != nil {
			c.decodeErrors.Add(1)
			c.lifecycle.CountError()
			c.recordReadLoopProc(procStart)
			continue
		}
		if c.beforeIngestFrame != nil {
			c.beforeIngestFrame(frame)
		}
		c.ingestDecodedFrame(ctx, frame, peerAddr, n, nil, nil)
		c.recordReadLoopProc(procStart)
	}
}

func (c *Component) recordReadLoopProc(start time.Time) {
	if d := time.Since(start).Nanoseconds(); d > 0 {
		c.readLoopBusyNs.Add(uint64(d))
	}
}

func (c *Component) lockForInbound(peerAddr netip.AddrPort, sysid uint8) *sync.Mutex {
	if vkey, err := uxsvocab.FormatVehicleKey(peerAddr, sysid); err == nil {
		return &c.vehicleMu[vehicleStripeIndex(vkey)]
	}
	return &c.vehicleMu[sysid]
}

func (c *Component) ingestDecodedFrame(
	ctx context.Context,
	frame mavcodec.Frame,
	peerAddr netip.AddrPort,
	n int,
	signing *signingState,
	sig *mavcodec.Signature,
) {
	wallNow, monoNow := c.currentClocks()
	mu := c.lockForInbound(peerAddr, frame.SystemID)
	mu.Lock()
	var streamKey ReplayStreamKey
	if signing != nil && sig != nil {
		streamKey = ReplayStreamKey{
			LinkID: sig.LinkID,
			SysID:  frame.SystemID,
			CompID: frame.ComponentID,
		}
		if err := signing.CheckInboundReplay(streamKey, sig.Timestamp, wallNow); err != nil {
			c.decodeErrors.Add(1)
			c.lifecycle.CountError()
			mu.Unlock()
			return
		}
	}
	signed := signing != nil && sig != nil
	var sigTs uint64
	if signed {
		sigTs = sig.Timestamp
	}
	outcome := c.tracker.IngestSignedFrameWithClock(frame, peerAddr, wallNow, monoNow, signed, sigTs)
	if outcome.CountedError {
		c.lifecycle.CountError()
		mu.Unlock()
		return
	}
	if !outcome.Accepted {
		mu.Unlock()
		return
	}
	if signed {
		signing.CommitInboundReplay(streamKey, sig.Timestamp)
	}
	c.lifecycle.CountInput(n)
	c.acceptedFrames.Add(1)

	for i := range outcome.Events {
		c.publishCoreJSON(ctx, c.eventSubject(outcome.VehicleKey), outcome.Events[i])
	}
	if outcome.Telemetry != nil {
		if c.publishCoreJSON(ctx, c.telemetrySubject(outcome.VehicleKey), outcome.Telemetry) {
			c.lane1FramesPublished.Add(1)
			c.lane1FramesPublishedBySys[outcome.SysID].Add(1)
		} else {
			c.lane1PublishErrors.Add(1)
		}
	}
	if outcome.UrgentSKGSync {
		c.publisher.NotifyUrgent(outcome.VehicleKey)
	}
	mu.Unlock()

	if hooks := c.actuationHooks.Load(); hooks != nil {
		if outcome.Evicted != nil && hooks.onEvict != nil {
			hooks.onEvict(*outcome.Evicted)
		}
		if hooks.onEvent != nil {
			for i := range outcome.Events {
				hooks.onEvent(outcome.Events[i])
			}
		}
		if outcome.CommandAck != nil {
			normPeer, err := uxsvocab.NormalizeVehicleEndpoint(peerAddr)
			if err != nil {
				normPeer = normalizeAddrPort(peerAddr)
			}
			if hooks.onAckKeyFrame != nil {
				hooks.onAckKeyFrame(outcome.VehicleKey, normPeer, outcome.SysID, outcome.CommandAckSeq, *outcome.CommandAck, wallNow)
			} else if hooks.onAckFrame != nil {
				hooks.onAckFrame(outcome.SysID, outcome.CommandAckSeq, *outcome.CommandAck, wallNow)
			} else if hooks.onAck != nil {
				hooks.onAck(outcome.SysID, *outcome.CommandAck, wallNow)
			}
		}
		if outcome.MissionReply != nil && hooks.onMissionFrame != nil {
			hooks.onMissionFrame(*outcome.MissionReply)
		}
	}
}

func (c *Component) tickLoop(ctx context.Context) {
	interval := time.Duration(c.skgIntervalNs.Load())
	if interval <= 0 {
		interval = c.settings.skgInterval
	}
	lastTick := time.Now()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	shortened := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.skgRateChanged:
			next := time.Duration(c.skgIntervalNs.Load())
			if next <= 0 {
				continue
			}
			interval = next
			elapsed := time.Since(lastTick)
			if elapsed >= interval {
				c.evaluateSilenceTick(ctx)
				lastTick = time.Now()
				ticker.Reset(interval)
				shortened = false
			} else {
				rem := interval - elapsed
				if rem < time.Millisecond {
					rem = time.Millisecond
				}
				ticker.Reset(rem)
				shortened = true
			}
		case <-ticker.C:
			c.evaluateSilenceTick(ctx)
			lastTick = time.Now()
			if shortened {
				ticker.Reset(interval)
				shortened = false
			}
		}
	}
}

func (c *Component) evaluateSilenceTick(ctx context.Context) {
	hooks := c.actuationHooks.Load()
	for _, vkey := range c.tracker.admittedVehicleKeys() {
		wallNow, monoNow := c.currentClocks()
		mu := &c.vehicleMu[vehicleStripeIndex(vkey)]
		mu.Lock()
		ev, lost := c.tracker.evaluateSilenceKeyAt(vkey, wallNow, monoNow)
		if lost {
			if c.afterSilenceEval != nil {
				c.afterSilenceEval(ev)
			}
			c.publishCoreJSON(ctx, c.eventSubject(vkey), ev)
		}
		mu.Unlock()
		if lost && hooks != nil && hooks.onEvent != nil {
			hooks.onEvent(ev)
		}
	}
	c.publisher.NotifyPeriodic()
}

func (c *Component) publishCoreJSON(ctx context.Context, subject string, v any) bool {
	raw, err := json.Marshal(v)
	if err != nil {
		c.lifecycle.CountError()
		return false
	}
	if err := c.deps.NATSClient.Publish(ctx, subject, raw); err != nil {
		if ctx.Err() == nil {
			c.lifecycle.CountError()
		}
		return false
	}
	return true
}

func (c *Component) telemetrySubject(vkey string) string {
	return c.settings.telemetryPrefix + "." + vkey
}

func (c *Component) eventSubject(vkey string) string {
	return c.settings.telemetryPrefix + ".events." + vkey
}
