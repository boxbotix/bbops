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
	"strconv"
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

// Component is the SemEngine `input` LifecycleComponent ("mavlink-udp") that binds
// a local MAVLink v2 UDP socket and routes `0xB1` vehicle telemetry across the
// 3-lane hybrid SKG architecture (`D1`–`D4` Option A).
type Component struct {
	settings  resolvedSettings
	deps      component.Dependencies
	logger    *slog.Logger
	tracker   *Tracker
	publisher *Publisher
	lifecycle component.Lifecycle

	conn      atomic.Pointer[net.UDPConn]
	boundAddr atomic.Pointer[netip.AddrPort]

	// sysidMu serializes per-vehicle Tracker transitions with Core NATS Lane 1 / Lane 3
	// publication across readLoop and tickLoop while keeping JetStream acks off both paths.
	sysidMu [256]sync.Mutex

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

	// Test-only synchronization hooks (nil in production).
	beforeIngestFrame func(frame mavcodec.Frame)
	afterSilenceEval  func(ev TransitionEvent)
	beforeSignedWrite func(frame mavcodec.Frame, raw []byte)
	setsockoptIntFn   func(fd, level, opt, value int) error

	runMu     sync.Mutex
	runCancel context.CancelFunc
	wg        sync.WaitGroup
}

type actuationCallbacks struct {
	onEvent    func(TransitionEvent)
	onAck      func(sysid uint8, ack mavcodec.CommandAck, observedAt time.Time)
	onAckFrame func(sysid, seq uint8, ack mavcodec.CommandAck, observedAt time.Time)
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

// Start binds the configured UDP listener and launches the UDP read loop,
// periodic SKG snapshot ticker, and non-blocking JetStream batch publisher (`ADR-113`).
func (c *Component) Start(ctx context.Context) error {
	return c.lifecycle.Start(ctx, c.start, c.cleanup)
}

// Stop cancels background workers, closes the UDP listener, and waits for all
// goroutines to exit within ctx's deadline (`ADR-108` / `ADR-113`).
func (c *Component) Stop(ctx context.Context) error {
	return c.lifecycle.Stop(ctx)
}

// BoundAddr returns the local UDP address bound by Start, or an invalid AddrPort before Start.
func (c *Component) BoundAddr() netip.AddrPort {
	if ptr := c.boundAddr.Load(); ptr != nil {
		return *ptr
	}
	return netip.AddrPort{}
}

// UDPConn returns the underlying bound *net.UDPConn while running, or nil before Start / after Stop.
func (c *Component) UDPConn() *net.UDPConn {
	return c.conn.Load()
}

// PeerAddr returns the pinned validated peer UDP address recorded for sysid (`OQ1 Option A`).
func (c *Component) PeerAddr(sysid uint8) (netip.AddrPort, bool) {
	return c.tracker.PeerAddr(sysid)
}

// Peers returns a snapshot map of all admitted sysids and their pinned UDP peer endpoints.
func (c *Component) Peers() map[uint8]netip.AddrPort {
	return c.tracker.Peers()
}

// ActuationTarget returns the pinned UDP endpoint and current safety state for sysid.
func (c *Component) ActuationTarget(sysid uint8) (ActuationTarget, bool) {
	return c.tracker.ActuationTarget(sysid)
}

// ActuationTargets returns all currently admitted vehicles' actuation targets in sysid order.
func (c *Component) ActuationTargets() []ActuationTarget {
	return c.tracker.ActuationTargets()
}

// ConfigureSigning enables strict MAVLink v2 message signing and verification on c.
// Must be called before Start.
func (c *Component) ConfigureSigning(cfg SigningConfig) error {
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
// active link-tier freshness timeout for sysid, if admitted.
func (c *Component) ShareSnapshot(sysid uint8) (uxsvocab.VehicleSnapshot, time.Duration, bool) {
	return c.tracker.ShareSnapshot(sysid)
}

// ResolveObservation resolves an inbound operator observation against the underlying Tracker.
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

// IngestStats reports non-blocking read-only UDP ingest, Lane 1 publish, and
// read-loop wall-time processing occupancy counters accumulated by Component since startup.
// ReadLoopBusyNs measures elapsed wall time around decode, locking, and Core NATS publish
// (processing occupancy, including lock wait and scheduler preemption — not pure CPU time).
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
// (1..5 Hz) without restarting the UDP listener or losing active vehicle sessions.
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

// Stats returns a non-blocking snapshot of UDP ingest, confirmed Lane 1 publish,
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
// configured) and transmits it over the bound UDP socket to peer.
func (c *Component) SendFrame(frame mavcodec.Frame, peer netip.AddrPort) error {
	if !peer.IsValid() {
		return errors.New("mavlink: invalid peer address")
	}
	conn := c.UDPConn()
	if conn == nil {
		return errors.New("mavlink: UDP socket is not running")
	}
	if st := c.signing.Load(); st != nil {
		st.sendMu.Lock()
		defer st.sendMu.Unlock()
		wallNow, _ := c.currentClocks()
		raw, _, err := st.EncodeOutbound(frame, wallNow)
		if err != nil {
			return err
		}
		if c.beforeSignedWrite != nil {
			c.beforeSignedWrite(frame, raw)
		}
		_, err = conn.WriteToUDPAddrPort(raw, peer)
		return err
	}
	raw, err := mavcodec.EncodeFrame(frame)
	if err != nil {
		return err
	}
	_, err = conn.WriteToUDPAddrPort(raw, peer)
	return err
}

func (c *Component) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.deps.NATSClient == nil {
		return errors.New("mavlink: NATSClient dependency is required")
	}

	addrStr := net.JoinHostPort(c.settings.udpHost, strconv.Itoa(c.settings.udpPort))
	udpAddr, err := net.ResolveUDPAddr("udp", addrStr)
	if err != nil {
		return fmt.Errorf("mavlink: resolve UDP address %q: %w", addrStr, err)
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return fmt.Errorf("mavlink: listen UDP %q: %w", addrStr, err)
	}
	var boundAddr netip.Addr
	c.conn.Store(conn)
	if localUDP, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		ap := localUDP.AddrPort()
		boundAddr = ap.Addr()
		c.boundAddr.Store(&ap)
	}
	configureUDPSocketDSCPEF(conn, boundAddr, c.logger, c.setsockoptIntFn)

	runCtx, runCancel := context.WithCancel(context.Background())
	c.runMu.Lock()
	c.runCancel = runCancel
	c.runMu.Unlock()

	c.wg.Add(3)
	go func() {
		defer c.wg.Done()
		c.readLoop(runCtx, conn)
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
	if conn := c.conn.Swap(nil); conn != nil {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			closeErr = fmt.Errorf("mavlink: close UDP socket: %w", err)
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

func (c *Component) readLoop(ctx context.Context, conn *net.UDPConn) {
	buf := make([]byte, udpReadBufferBytes)
	for {
		n, peerAddr, err := conn.ReadFromUDPAddrPort(buf)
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

func (c *Component) ingestDecodedFrame(
	ctx context.Context,
	frame mavcodec.Frame,
	peerAddr netip.AddrPort,
	n int,
	signing *signingState,
	sig *mavcodec.Signature,
) {
	wallNow, monoNow := c.currentClocks()
	mu := &c.sysidMu[frame.SystemID]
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
	outcome := c.tracker.IngestFrameWithClock(frame, peerAddr, wallNow, monoNow)
	if outcome.CountedError {
		c.lifecycle.CountError()
		mu.Unlock()
		return
	}
	if !outcome.Accepted {
		mu.Unlock()
		return
	}
	if signing != nil && sig != nil {
		signing.CommitInboundReplay(streamKey, sig.Timestamp)
	}
	c.lifecycle.CountInput(n)
	c.acceptedFrames.Add(1)

	for i := range outcome.Events {
		c.publishCoreJSON(ctx, c.eventSubject(outcome.SysID), outcome.Events[i])
	}
	if outcome.Telemetry != nil {
		if c.publishCoreJSON(ctx, c.telemetrySubject(outcome.SysID), outcome.Telemetry) {
			c.lane1FramesPublished.Add(1)
			c.lane1FramesPublishedBySys[outcome.SysID].Add(1)
		} else {
			c.lane1PublishErrors.Add(1)
		}
	}
	if outcome.UrgentSKGSync {
		c.publisher.NotifyUrgent(outcome.SysID)
	}
	mu.Unlock()

	if hooks := c.actuationHooks.Load(); hooks != nil {
		if hooks.onEvent != nil {
			for i := range outcome.Events {
				hooks.onEvent(outcome.Events[i])
			}
		}
		if outcome.CommandAck != nil {
			if hooks.onAckFrame != nil {
				hooks.onAckFrame(outcome.SysID, outcome.CommandAckSeq, *outcome.CommandAck, wallNow)
			} else if hooks.onAck != nil {
				hooks.onAck(outcome.SysID, *outcome.CommandAck, wallNow)
			}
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
	for _, sysid := range c.tracker.admittedSysIDs() {
		wallNow, monoNow := c.currentClocks()
		mu := &c.sysidMu[sysid]
		mu.Lock()
		ev, lost := c.tracker.evaluateSilenceSysIDAt(sysid, wallNow, monoNow)
		if lost {
			if c.afterSilenceEval != nil {
				c.afterSilenceEval(ev)
			}
			c.publishCoreJSON(ctx, c.eventSubject(ev.SysID), ev)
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

func (c *Component) telemetrySubject(sysid uint8) string {
	return c.settings.telemetryPrefix + "." + strconv.FormatUint(uint64(sysid), 10)
}

func (c *Component) eventSubject(sysid uint8) string {
	return c.settings.telemetryPrefix + ".events." + strconv.FormatUint(uint64(sysid), 10)
}
