package mavlink

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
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

// spec: mavlink-ingest / Runtime SKG snapshot rate dial and Lane 1 ingest observability
func TestRuntimeSKGRateDialAndStatsObservability(t *testing.T) {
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
	defer srv.Shutdown()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded NATS did not become ready")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := natsclient.NewClient(srv.ClientURL())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = client.Close(context.Background()) }()
	if err := client.WaitForConnection(ctx); err != nil {
		t.Fatalf("WaitForConnection: %v", err)
	}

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

	// Count periodic SKG batch flushes directly on the publisher hook without needing a JS stream.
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

	// 1. Invalid SetSKGHz inputs fail closed and leave SKGHz unchanged at 1.0 Hz.
	for _, badHz := range []float64{0, 0.5, 5.01, -2, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := comp.SetSKGHz(badHz); err == nil {
			t.Fatalf("SetSKGHz(%v) = nil, want error", badHz)
		}
		if got := comp.SKGHz(); got != 1.0 {
			t.Fatalf("SKGHz changed to %v after rejected SetSKGHz(%v)", got, badHz)
		}
	}

	// 2. Send 1 valid #0 HEARTBEAT + 3 kinematic packets (#31, #32, #33) + 1 malformed datagram.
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
		[]byte{0xFE, 0x01, 0x02}, // invalid v1 packet -> decode error
	}
	for _, raw := range frames {
		if _, wErr := peer.WriteToUDP(raw, dst); wErr != nil {
			t.Fatalf("WriteToUDP: %v", wErr)
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := comp.Stats()
		if st.UDPDatagramsRead >= 5 && st.AcceptedFrames >= 4 && st.Lane1FramesTotal >= 3 && st.DecodeErrors >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := comp.Stats()
	if st.UDPDatagramsRead != 5 {
		t.Fatalf("UDPDatagramsRead = %d, want 5", st.UDPDatagramsRead)
	}
	if st.AcceptedFrames != 4 {
		t.Fatalf("AcceptedFrames = %d, want 4", st.AcceptedFrames)
	}
	if st.DecodeErrors != 1 {
		t.Fatalf("DecodeErrors = %d, want 1", st.DecodeErrors)
	}
	if st.Lane1FramesTotal != 3 || st.Lane1FramesBySysID[7] != 3 {
		t.Fatalf("Lane1 counts = total:%d sys7:%d, want 3/3", st.Lane1FramesTotal, st.Lane1FramesBySysID[7])
	}
	if st.ReadLoopProcessNs == 0 {
		t.Fatal("ReadLoopProcessNs = 0, want > 0")
	}
	if st.SKGHz != 1.0 {
		t.Fatalf("Stats().SKGHz = %v, want 1.0", st.SKGHz)
	}

	// 3. Dial SKG rate live from 1 Hz -> 5 Hz (200 ms) without dropping peer session.
	if err := comp.SetSKGHz(5.0); err != nil {
		t.Fatalf("SetSKGHz(5.0): %v", err)
	}
	if got := comp.SKGHz(); math.Abs(got-5.0) > 1e-6 {
		t.Fatalf("SKGHz() = %v, want 5.0", got)
	}
	if _, ok := comp.PeerAddr(7); !ok {
		t.Fatal("active peer session lost after SetSKGHz(5.0)")
	}

	// Stream updates at 20 Hz for 900 ms and verify 5 Hz periodic SKG flushes produce >= 3 batches
	// (at 1 Hz, 900 ms could produce at most 1 periodic flush).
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
