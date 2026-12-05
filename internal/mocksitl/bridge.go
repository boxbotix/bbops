package mocksitl

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
)

const (
	defaultBridgeProbeInterval  = 250 * time.Millisecond
	defaultBridgeSilenceTimeout = 3 * time.Second
)

// BridgeConfig configures a loopback UDP discovery and forwarding bridge between
// an unmodified bbops host (e.g. 127.0.0.1:14550) and a passive-listener
// boxbotix/bbstack `bbnav sitl` instance (e.g. 127.0.0.1:14551).
type BridgeConfig struct {
	BBopsAddr      string
	SITLAddr       string
	BindHost       string
	ProbeInterval  time.Duration
	SilenceTimeout time.Duration
}

// BridgeStats reports atomic datagram forwarding and discovery counters.
type BridgeStats struct {
	ProbesSent  uint64
	SITLToBBops uint64
	BBopsToSITL uint64
}

// Bridge owns one ephemeral loopback UDP socket that initiates cold-start GCS
// #0 HEARTBEAT discovery toward `bbnav sitl` (pausing once telemetry arrives)
// and forwards MAVLink v2 datagrams bidirectionally between `bbnav sitl` and `bbops`.
type Bridge struct {
	conn           *net.UDPConn
	localAddr      netip.AddrPort
	bbopsAddr      netip.AddrPort
	sitlAddr       netip.AddrPort
	probeInterval  time.Duration
	silenceTimeout time.Duration

	lastSITLRxNs atomic.Int64
	probeSeq     atomic.Uint32
	probesSent   atomic.Uint64
	sitlToBBops  atomic.Uint64
	bbopsToSITL  atomic.Uint64

	stopCh   chan struct{}
	doneWg   sync.WaitGroup
	stopOnce sync.Once
}

// StartBridge validates cfg, opens an ephemeral loopback UDP socket, probes
// cfg.SITLAddr until telemetry arrives, and forwards datagrams strictly between
// cfg.SITLAddr and cfg.BBopsAddr until Stop or ctx cancellation.
func StartBridge(ctx context.Context, cfg BridgeConfig) (*Bridge, error) {
	if ctx == nil {
		return nil, errors.New("mocksitl: nil context")
	}
	bbopsStr := cfg.BBopsAddr
	if bbopsStr == "" {
		bbopsStr = DefaultTargetAddr
	}
	bbopsUDP, err := net.ResolveUDPAddr("udp", bbopsStr)
	if err != nil || bbopsUDP.Port <= 0 || bbopsUDP.Port > 65535 {
		return nil, fmt.Errorf("mocksitl: invalid bbops address %q: %w", bbopsStr, err)
	}
	sitlUDP, err := net.ResolveUDPAddr("udp", cfg.SITLAddr)
	if err != nil || sitlUDP.Port <= 0 || sitlUDP.Port > 65535 {
		return nil, fmt.Errorf("mocksitl: invalid sitl address %q: %w", cfg.SITLAddr, err)
	}
	bbopsAP := normalizeUDPAddrPort(bbopsUDP)
	sitlAP := normalizeUDPAddrPort(sitlUDP)
	if !bbopsAP.IsValid() || !sitlAP.IsValid() {
		return nil, errors.New("mocksitl: bridge endpoints must resolve to valid IP:port pairs")
	}
	if bbopsAP == sitlAP {
		return nil, fmt.Errorf("mocksitl: bridge bbops (%s) and sitl (%s) addresses must be distinct", bbopsAP, sitlAP)
	}

	bindHost := cfg.BindHost
	if bindHost == "" {
		bindHost = DefaultBindHost
	}
	bindIP := net.ParseIP(bindHost)
	if bindIP == nil {
		return nil, fmt.Errorf("mocksitl: invalid bind host %q", bindHost)
	}

	probeInterval := cfg.ProbeInterval
	if probeInterval <= 0 {
		probeInterval = defaultBridgeProbeInterval
	}
	silenceTimeout := cfg.SilenceTimeout
	if silenceTimeout <= 0 {
		silenceTimeout = defaultBridgeSilenceTimeout
	}

	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: bindIP, Port: 0})
	if err != nil {
		return nil, fmt.Errorf("mocksitl: listen bridge UDP: %w", err)
	}
	localAP := normalizeUDPAddrPort(conn.LocalAddr().(*net.UDPAddr))

	b := &Bridge{
		conn:           conn,
		localAddr:      localAP,
		bbopsAddr:      bbopsAP,
		sitlAddr:       sitlAP,
		probeInterval:  probeInterval,
		silenceTimeout: silenceTimeout,
		stopCh:         make(chan struct{}),
	}

	b.sendProbe()
	b.doneWg.Add(2)
	go b.readLoop()
	go b.probeLoop(ctx)
	return b, nil
}

func normalizeUDPAddrPort(a *net.UDPAddr) netip.AddrPort {
	if a == nil {
		return netip.AddrPort{}
	}
	ap := a.AddrPort()
	if !ap.IsValid() {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

// LocalAddr returns the ephemeral loopback UDP address owned by Bridge.
func (b *Bridge) LocalAddr() netip.AddrPort { return b.localAddr }

// Stats returns a snapshot of Bridge's atomic counters.
func (b *Bridge) Stats() BridgeStats {
	return BridgeStats{
		ProbesSent:  b.probesSent.Load(),
		SITLToBBops: b.sitlToBBops.Load(),
		BBopsToSITL: b.bbopsToSITL.Load(),
	}
}

// Stop closes the bridge socket and waits for background loops to exit.
func (b *Bridge) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var stopErr error
	b.stopOnce.Do(func() {
		close(b.stopCh)
		_ = b.conn.Close()
		done := make(chan struct{})
		go func() {
			b.doneWg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
			stopErr = ctx.Err()
		case <-time.After(3 * time.Second):
		}
	})
	return stopErr
}

func (b *Bridge) sendProbe() {
	seq := uint8(b.probeSeq.Add(1))
	raw, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    seq,
		SystemID:    mavcodec.GCSSystemID,
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.Heartbeat{
			Type:           mavcodec.MAVTypeGCS,
			Autopilot:      mavcodec.AutopilotGeneric,
			BaseMode:       0,
			CustomMode:     0,
			SystemStatus:   mavcodec.MAVStateActive,
			MAVLinkVersion: mavcodec.MAVLinkVersionV2,
		},
	})
	if err != nil {
		return
	}
	if _, err := b.conn.WriteToUDPAddrPort(raw, b.sitlAddr); err == nil {
		b.probesSent.Add(1)
	}
}

func (b *Bridge) probeLoop(ctx context.Context) {
	defer b.doneWg.Done()
	ticker := time.NewTicker(b.probeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.stopCh:
			return
		case now := <-ticker.C:
			lastNs := b.lastSITLRxNs.Load()
			if lastNs == 0 || now.Sub(time.Unix(0, lastNs)) >= b.silenceTimeout {
				b.sendProbe()
			}
		}
	}
}

func (b *Bridge) readLoop() {
	defer b.doneWg.Done()
	buf := make([]byte, 2048)
	for {
		n, rawSrc, err := b.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if n <= 0 {
			continue
		}
		src := netip.AddrPortFrom(rawSrc.Addr().Unmap(), rawSrc.Port())
		switch src {
		case b.sitlAddr:
			b.lastSITLRxNs.Store(time.Now().UnixNano())
			if _, wErr := b.conn.WriteToUDPAddrPort(buf[:n], b.bbopsAddr); wErr == nil {
				b.sitlToBBops.Add(1)
			}
		case b.bbopsAddr:
			if _, wErr := b.conn.WriteToUDPAddrPort(buf[:n], b.sitlAddr); wErr == nil {
				b.bbopsToSITL.Add(1)
			}
		}
	}
}
