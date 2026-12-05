package mavlink

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/types"
	natsserver "github.com/nats-io/nats-server/v2/server"
)

func startTestEmbeddedNATS(t *testing.T, ctx context.Context) (*natsserver.Server, *natsclient.Client) {
	t.Helper()
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		NoLog:     true,
		NoSigs:    true,
		JetStream: true,
		StoreDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.Start()
	t.Cleanup(srv.Shutdown)
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded NATS did not become ready")
	}
	client, err := natsclient.NewClient(srv.ClientURL())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	if err := client.WaitForConnection(ctx); err != nil {
		t.Fatalf("WaitForConnection: %v", err)
	}
	return srv, client
}

// spec: mavlink-ingest / Runtime SKG snapshot rate dial and Lane 1 ingest observability
func TestRuntimeSKGRateDialAndStatsObservability(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, client := startTestEmbeddedNATS(t, ctx)

	udpPort := allocateLoopbackUDPPort(t)
	rawCfg := json.RawMessage(fmt.Sprintf(`{
		"skg_hz": 1,
		"ports": {
			"inputs": [{"name":"mavlink_udp","required":true,"external":true,"config":{"kind":"network","protocol":"udp","host":"127.0.0.1","port":%d}}],
			"outputs": [
				{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},
				{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}
			]
		}
	}`, udpPort))

	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: client,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}

	var batchFlushes atomic.Int64
	comp.publisher = NewPublisher(
		comp.settings.entitySubject,
		func(_ context.Context, _ string, msgs [][]byte) error {
			batchFlushes.Add(int64(len(msgs)))
			return nil
		},
		comp.tracker.BuildUrgentBatch,
		comp.tracker.BuildPeriodicBatch,
		comp.lifecycle.CountError,
	)

	if err := comp.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := comp.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = comp.Stop(context.Background()) }()

	for _, badHz := range []float64{0, 0.5, 5.01, -2, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := comp.SetSKGHz(badHz); err == nil {
			t.Fatalf("SetSKGHz(%v) = nil, want error", badHz)
		}
		if got := comp.SKGHz(); got != 1.0 {
			t.Fatalf("SKGHz changed to %v after rejected SetSKGHz(%v)", got, badHz)
		}
	}

	peer, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP peer: %v", err)
	}
	defer func() { _ = peer.Close() }()
	dst := net.UDPAddrFromAddrPort(comp.BoundAddr())

	hb := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
	)
	frames := [][]byte{
		encodeFrameBytes(t, 7, mavcodec.CompIDAutopilot1, 1, hb),
		encodeFrameBytes(t, 7, mavcodec.CompIDAutopilot1, 2, mavcodec.AttitudeQuaternion{Q1: 1}),
		encodeFrameBytes(t, 7, mavcodec.CompIDAutopilot1, 3, mavcodec.LocalPositionNED{X: 1, Y: 2, Z: -10}),
		encodeFrameBytes(t, 7, mavcodec.CompIDAutopilot1, 4, mavcodec.GlobalPositionInt{Lat: 377749000, Lon: -1224194000, Alt: 20000, Hdg: 9000}),
		[]byte{0xFE, 0x01, 0x02},
	}
	for _, raw := range frames {
		if _, wErr := peer.WriteToUDP(raw, dst); wErr != nil {
			t.Fatalf("WriteToUDP: %v", wErr)
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := comp.Stats()
		if st.UDPDatagramsRead >= 5 && st.AcceptedFrames >= 4 && st.Lane1FramesPublished >= 3 && st.DecodeErrors >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := comp.Stats()
	if st.UDPDatagramsRead != 5 || st.AcceptedFrames != 4 || st.DecodeErrors != 1 {
		t.Fatalf("counts = read:%d acc:%d decErr:%d, want 5/4/1", st.UDPDatagramsRead, st.AcceptedFrames, st.DecodeErrors)
	}
	if st.Lane1FramesPublished != 3 || st.Lane1PublishErrors != 0 || st.Lane1FramesPublishedBySysID[7] != 3 {
		t.Fatalf("Lane1 counts = pub:%d err:%d sys7:%d, want 3/0/3", st.Lane1FramesPublished, st.Lane1PublishErrors, st.Lane1FramesPublishedBySysID[7])
	}
	if st.ReadLoopBusyNs == 0 {
		t.Fatal("ReadLoopBusyNs = 0, want > 0")
	}
	if st.SKGHz != 1.0 {
		t.Fatalf("Stats().SKGHz = %v, want 1.0", st.SKGHz)
	}

	if err := comp.SetSKGHz(5.0); err != nil {
		t.Fatalf("SetSKGHz(5.0): %v", err)
	}
	if got := comp.SKGHz(); math.Abs(got-5.0) > 1e-6 {
		t.Fatalf("SKGHz() = %v, want 5.0", got)
	}
	if _, ok := comp.PeerAddr(7); !ok {
		t.Fatal("active peer session lost after SetSKGHz(5.0)")
	}

	beforeFlushes := batchFlushes.Load()
	seq := uint8(5)
	end := time.Now().Add(950 * time.Millisecond)
	for time.Now().Before(end) {
		raw := encodeFrameBytes(t, 7, mavcodec.CompIDAutopilot1, seq, mavcodec.LocalPositionNED{X: float32(seq), Y: 2, Z: -10})
		seq++
		_, _ = peer.WriteToUDP(raw, dst)
		time.Sleep(50 * time.Millisecond)
	}
	deltaFlushes := batchFlushes.Load() - beforeFlushes
	if deltaFlushes < 3 {
		t.Fatalf("5 Hz SKG dial produced %d periodic flushes in 950ms, want >= 3", deltaFlushes)
	}
}

// spec: mavlink-ingest / Runtime SKG snapshot rate dial and Lane 1 ingest observability
func TestReadLoopOccupancyAndRejectedLane1PublishAccounting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, client := startTestEmbeddedNATS(t, ctx)

	udpPort := allocateLoopbackUDPPort(t)
	rawCfg := json.RawMessage(fmt.Sprintf(`{
		"skg_hz": 1,
		"ports": {
			"inputs": [{"name":"mavlink_udp","required":true,"external":true,"config":{"kind":"network","protocol":"udp","host":"127.0.0.1","port":%d}}],
			"outputs": [
				{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},
				{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}
			]
		}
	}`, udpPort))

	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: client,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}
	// Inject a 25ms blocked interval on LocalPositionNED to prove ReadLoopBusyNs captures wall occupancy.
	comp.beforeIngestFrame = func(frame mavcodec.Frame) {
		if frame.Message.MessageID() == mavcodec.MsgIDLocalPositionNED {
			time.Sleep(25 * time.Millisecond)
		}
	}
	comp.publisher = NewPublisher(comp.settings.entitySubject, func(context.Context, string, [][]byte) error { return nil }, comp.tracker.BuildUrgentBatch, comp.tracker.BuildPeriodicBatch, comp.lifecycle.CountError)
	if err := comp.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := comp.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = comp.Stop(context.Background()) }()

	peer, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = peer.Close() }()
	dst := net.UDPAddrFromAddrPort(comp.BoundAddr())

	hb := makeVehicleHB(mavcodec.DomainRover, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{ClockSyncLocked: true})
	_, _ = peer.WriteToUDP(encodeFrameBytes(t, 4, mavcodec.CompIDAutopilot1, 1, hb), dst)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := comp.PeerAddr(4); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Close the NATS client so Core NATS Lane 1 publish fails cleanly.
	if err := client.Close(context.Background()); err != nil {
		t.Fatalf("Close NATS client: %v", err)
	}

	_, _ = peer.WriteToUDP(encodeFrameBytes(t, 4, mavcodec.CompIDAutopilot1, 2, mavcodec.LocalPositionNED{X: 1, Y: 2, Z: 0}), dst)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := comp.Stats()
		if st.UDPDatagramsRead >= 2 && st.Lane1PublishErrors >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := comp.Stats()
	if st.Lane1FramesPublished != 0 {
		t.Fatalf("Lane1FramesPublished = %d on rejected publish, want 0", st.Lane1FramesPublished)
	}
	if st.Lane1PublishErrors != 1 {
		t.Fatalf("Lane1PublishErrors = %d on rejected publish, want 1", st.Lane1PublishErrors)
	}
	if len(st.Lane1FramesPublishedBySysID) != 0 {
		t.Fatalf("Lane1FramesPublishedBySysID = %v on rejected publish, want empty", st.Lane1FramesPublishedBySysID)
	}
	if st.ReadLoopBusyNs < uint64(25*time.Millisecond) {
		t.Fatalf("ReadLoopBusyNs = %d ns after 25ms blocked hook, want >= 25ms", st.ReadLoopBusyNs)
	}
}

// spec: mavlink-ingest / Runtime SKG snapshot rate dial and Lane 1 ingest observability
func TestRepeatedSKGRateChangesDoNotStarveSilenceOrPeriodicFlushes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, client := startTestEmbeddedNATS(t, ctx)

	udpPort := allocateLoopbackUDPPort(t)
	rawCfg := json.RawMessage(fmt.Sprintf(`{
		"skg_hz": 1,
		"link_timeout_ms": 400,
		"ports": {
			"inputs": [{"name":"mavlink_udp","required":true,"external":true,"config":{"kind":"network","protocol":"udp","host":"127.0.0.1","port":%d}}],
			"outputs": [
				{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},
				{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}
			]
		}
	}`, udpPort))

	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: client,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}

	var (
		evMu          sync.Mutex
		silentLinkLst bool
		periodicHits  atomic.Int64
	)
	comp.SetActuationFrameCallbacks(func(ev TransitionEvent) {
		if ev.SysID == 1 && ev.Kind == EventKindLinkLost {
			evMu.Lock()
			silentLinkLst = true
			evMu.Unlock()
		}
	}, nil)
	comp.publisher = NewPublisher(
		comp.settings.entitySubject,
		func(_ context.Context, _ string, msgs [][]byte) error {
			periodicHits.Add(int64(len(msgs)))
			return nil
		},
		comp.tracker.BuildUrgentBatch,
		comp.tracker.BuildPeriodicBatch,
		comp.lifecycle.CountError,
	)

	if err := comp.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := comp.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = comp.Stop(context.Background()) }()

	peer1, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP peer1: %v", err)
	}
	defer func() { _ = peer1.Close() }()
	peer2, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP peer2: %v", err)
	}
	defer func() { _ = peer2.Close() }()
	dst := net.UDPAddrFromAddrPort(comp.BoundAddr())

	hb := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{ClockSyncLocked: true})
	_, _ = peer1.WriteToUDP(encodeFrameBytes(t, 1, mavcodec.CompIDAutopilot1, 1, hb), dst)
	_, _ = peer2.WriteToUDP(encodeFrameBytes(t, 2, mavcodec.CompIDAutopilot1, 1, hb), dst)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, ok1 := comp.PeerAddr(1)
		_, ok2 := comp.PeerAddr(2)
		if ok1 && ok2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Continuously oscillate SetSKGHz every 75ms (faster than any interval >= 200ms) while
	// sysid 1 stays silent past its 400ms timeout and sysid 2 streams kinematics.
	beforeHits := periodicHits.Load()
	rates := []float64{2.0, 3.0, 4.0, 5.0, 1.5, 2.5, 3.5, 4.5, 1.0}
	seq2 := uint8(2)
	for i := 0; i < 20; i++ {
		if err := comp.SetSKGHz(rates[i%len(rates)]); err != nil {
			t.Fatalf("SetSKGHz: %v", err)
		}
		_, _ = peer2.WriteToUDP(encodeFrameBytes(t, 2, mavcodec.CompIDAutopilot1, seq2, mavcodec.LocalPositionNED{X: float32(seq2), Y: 1, Z: -5}), dst)
		seq2++
		time.Sleep(75 * time.Millisecond)
	}

	evMu.Lock()
	gotLinkLost := silentLinkLst
	evMu.Unlock()
	if !gotLinkLost {
		t.Fatal("silent sysid 1 did not emit link_lost under repeated SetSKGHz rate changes (starvation)")
	}
	if delta := periodicHits.Load() - beforeHits; delta < 2 {
		t.Fatalf("fresh sysid 2 produced only %d periodic SKG flushes under repeated SetSKGHz changes, want >= 2", delta)
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestBootstrapPeerDiscoveryEmitsUntilAdmittedAndValidatesConfig(t *testing.T) {
	// Reject invalid bootstrap peers or peers outside allowed_peers.
	if _, err := resolveConfig(json.RawMessage(`{"bootstrap_peer":"not-a-peer"}`)); err == nil {
		t.Fatal("expected error for malformed bootstrap_peer")
	}
	if _, err := resolveConfig(json.RawMessage(`{"bootstrap_peer":"10.0.0.5:14551"}`)); err == nil {
		t.Fatal("expected error for bootstrap_peer outside default loopback allowed_peers")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, client := startTestEmbeddedNATS(t, ctx)

	passivePeer, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP passivePeer: %v", err)
	}
	defer func() { _ = passivePeer.Close() }()

	udpPort := allocateLoopbackUDPPort(t)
	rawCfg := json.RawMessage(fmt.Sprintf(`{
		"skg_hz": 5,
		"bootstrap_peer": %q,
		"ports": {
			"inputs": [{"name":"mavlink_udp","required":true,"external":true,"config":{"kind":"network","protocol":"udp","host":"127.0.0.1","port":%d}}],
			"outputs": [
				{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},
				{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}
			]
		}
	}`, passivePeer.LocalAddr().String(), udpPort))

	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: client,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}
	comp.publisher = NewPublisher(comp.settings.entitySubject, func(context.Context, string, [][]byte) error { return nil }, comp.tracker.BuildUrgentBatch, comp.tracker.BuildPeriodicBatch, comp.lifecycle.CountError)
	if err := comp.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := comp.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = comp.Stop(context.Background()) }()

	// Passive peer receives GCS #0 HEARTBEAT from Component's bound UDP socket.
	buf := make([]byte, 512)
	_ = passivePeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, srcAddr, err := passivePeer.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("passivePeer did not receive bootstrap GCS HEARTBEAT: %v", err)
	}
	frame, err := mavcodec.DecodeFrame(buf[:n])
	if err != nil {
		t.Fatalf("DecodeFrame bootstrap packet: %v", err)
	}
	hbMsg, ok := frame.Message.(mavcodec.Heartbeat)
	if !ok || frame.SystemID != mavcodec.GCSSystemID || hbMsg.Type != mavcodec.MAVTypeGCS {
		t.Fatalf("bootstrap frame = %+v, want GCS #0 HEARTBEAT", frame)
	}
	if srcAddr.Port != int(comp.BoundAddr().Port()) {
		t.Fatalf("bootstrap packet source port = %d, want Component bound port %d", srcAddr.Port, comp.BoundAddr().Port())
	}

	// Reply with a 0xB1 vehicle HEARTBEAT -> Component admits sysid=1 and stops idle bootstrap pings.
	vhb := makeVehicleHB(mavcodec.DomainSurfaceBoat, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{ClockSyncLocked: true})
	_, _ = passivePeer.WriteToUDP(encodeFrameBytes(t, 1, mavcodec.CompIDAutopilot1, 1, vhb), srcAddr)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, admitted := comp.PeerAddr(1); admitted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, admitted := comp.PeerAddr(1); !admitted {
		t.Fatal("sysid 1 was not admitted after passive peer replied")
	}

	// Drain any packet already in flight, then confirm zero extra bootstrap pings across >2 ticks (500ms at 5Hz).
	_ = passivePeer.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	_, _, _ = passivePeer.ReadFromUDP(buf)
	_ = passivePeer.SetReadDeadline(time.Now().Add(550 * time.Millisecond))
	if nExtra, _, rErr := passivePeer.ReadFromUDP(buf); rErr == nil && nExtra > 0 {
		t.Fatalf("received unexpected bootstrap ping (%d bytes) after peer was admitted", nExtra)
	}
}
