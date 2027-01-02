package mavlink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/tak"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/types"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
)

func allocateLoopbackUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP ephemeral: %v", err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func makeVehicleHB(
	domain mavcodec.VehicleDomain,
	armed bool,
	auth mavcodec.ControlAuthority,
	mode mavcodec.CompanionMode,
	tier mavcodec.LinkTier,
	flags uxsvocab.HealthFlags,
) mavcodec.Heartbeat {
	hb, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed: armed,
		Custom: mavcodec.CustomMode{
			Domain:           domain,
			ControlAuthority: auth,
			CompanionMode:    mode,
			LinkTier:         tier,
			HealthFlags:      flags,
		},
	})
	if err != nil {
		panic(err)
	}
	return hb
}

func encodeFrameBytes(t *testing.T, sysid, compid, seq uint8, msg mavcodec.Message) []byte {
	t.Helper()
	raw, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    seq,
		SystemID:    sysid,
		ComponentID: compid,
		Message:     msg,
	})
	if err != nil {
		t.Fatalf("EncodeFrame: %v", err)
	}
	return raw
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestConfigAndComponentLifecycle(t *testing.T) {
	t.Run("resolveConfig applies defaults and enforces rate, port, and subject invariants", func(t *testing.T) {
		for _, emptyRaw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`)} {
			s, err := resolveConfig(emptyRaw)
			if err != nil {
				t.Fatalf("resolveConfig(%q): %v", string(emptyRaw), err)
			}
			if s.udpHost != DefaultUDPHost || s.udpPort != DefaultUDPPort {
				t.Fatalf("default UDP = %s:%d, want %s:%d", s.udpHost, s.udpPort, DefaultUDPHost, DefaultUDPPort)
			}
			if s.skgHz != 1.0 || s.skgInterval != time.Second {
				t.Fatalf("default skg = (%v, %v), want (1.0, 1s)", s.skgHz, s.skgInterval)
			}
			if s.linkTimeout != 3*time.Second || s.supervisoryTimeout != 10*time.Second {
				t.Fatalf("default timeouts = (%v, %v), want (3s, 10s)", s.linkTimeout, s.supervisoryTimeout)
			}
			if s.telemetryPrefix != DefaultTelemetryPrefix || s.entitySubject != DefaultEntitySubject {
				t.Fatalf("default subjects = (%q, %q)", s.telemetryPrefix, s.entitySubject)
			}
		}

		sCustomTimeouts, err := resolveConfig(json.RawMessage(`{"link_timeout_ms":400,"supervisory_timeout_ms":1200}`))
		if err != nil {
			t.Fatalf("resolveConfig custom timeouts: %v", err)
		}
		if sCustomTimeouts.linkTimeout != 400*time.Millisecond || sCustomTimeouts.supervisoryTimeout != 1200*time.Millisecond {
			t.Fatalf("custom timeouts = (%v, %v), want (400ms, 1200ms)", sCustomTimeouts.linkTimeout, sCustomTimeouts.supervisoryTimeout)
		}

		sAutoRaisedSup, err := resolveConfig(json.RawMessage(`{"link_timeout_ms":15000}`))
		if err != nil {
			t.Fatalf("resolveConfig raised link_timeout_ms: %v", err)
		}
		if sAutoRaisedSup.linkTimeout != 15*time.Second || sAutoRaisedSup.supervisoryTimeout != 15*time.Second {
			t.Fatalf("auto-raised supervisory timeout = (%v, %v), want (15s, 15s)", sAutoRaisedSup.linkTimeout, sAutoRaisedSup.supervisoryTimeout)
		}

		for _, validHz := range []struct {
			raw  string
			want time.Duration
		}{
			{`{"skg_hz":1}`, time.Second},
			{`{"skg_hz":2.5}`, 400 * time.Millisecond},
			{`{"skg_hz":5}`, 200 * time.Millisecond},
		} {
			s, err := resolveConfig(json.RawMessage(validHz.raw))
			if err != nil {
				t.Fatalf("resolveConfig(%s): %v", validHz.raw, err)
			}
			if s.skgInterval != validHz.want {
				t.Fatalf("skgInterval(%s) = %v, want %v", validHz.raw, s.skgInterval, validHz.want)
			}
		}

		emptyHostCfg := json.RawMessage(`{
			"skg_hz": 4,
			"allowed_peers": ["192.168.50.2"],
			"ports": {
				"inputs": [{"name":"mavlink_udp","external":true,"config":{"kind":"network","protocol":"UDP","host":"","port":14555}}],
				"outputs": [
					{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.*"}},
					{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}
				]
			}
		}`)
		sEmptyHost, err := resolveConfig(emptyHostCfg)
		if err != nil {
			t.Fatalf("resolveConfig empty host with allowed_peers: %v", err)
		}
		if sEmptyHost.udpHost != "0.0.0.0" || sEmptyHost.udpPort != 14555 || sEmptyHost.telemetryPrefix != "bbops.telemetry" {
			t.Fatalf("resolved empty-host config = %+v", sEmptyHost)
		}

		invalidConfigs := []string{
			`{"unknown_field": true}`,
			`{"skg_hz": 0}`,
			`{"skg_hz": 0.99}`,
			`{"skg_hz": 5.01}`,
			`{"skg_hz": -1}`,
			`{"link_timeout_ms": 0}`,
			`{"link_timeout_ms": 199}`,
			`{"link_timeout_ms": 300001}`,
			`{"supervisory_timeout_ms": 199}`,
			`{"supervisory_timeout_ms": 300001}`,
			`{"link_timeout_ms": 4000, "supervisory_timeout_ms": 3999}`,
			`{"ports":{"inputs":[{"name":"a","config":{"kind":"network","protocol":"udp","port":14550}},{"name":"b","config":{"kind":"network","protocol":"udp","port":14551}}]}}`,
			`{"ports":{"inputs":[{"name":"mavlink_udp","config":{"kind":"network","protocol":"tcp","port":14550}}]}}`,
			`{"ports":{"inputs":[{"name":"mavlink_udp","config":{"kind":"network","protocol":"udp","port":1023}}]}}`,
			`{"ports":{"inputs":[{"name":"mavlink_udp","config":{"kind":"network","protocol":"udp","port":65536}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}}]}}`,
			`{"ports":{"outputs":[{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}},{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},{"name":"bogus","config":{"kind":"nats","subject":"entity.uxs.upsert"}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},{"name":"entity_upsert","config":{"kind":"nats","subject":"   "}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":".>"}},{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":"bbops.*.telemetry.>"}},{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.upsert"}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},{"name":"entity_upsert","config":{"kind":"nats","subject":"entity.uxs.>"}}]}}`,
			`{"ports":{"outputs":[{"name":"telemetry","config":{"kind":"nats","subject":"bbops.telemetry.>"}},{"name":"entity_upsert","config":{"kind":"nats","subject":".entity.uxs"}}]}}`,
		}
		for _, bad := range invalidConfigs {
			if _, err := resolveConfig(json.RawMessage(bad)); err == nil {
				t.Fatalf("expected resolveConfig error for %s", bad)
			}
			if _, err := declarePorts(json.RawMessage(bad), DefaultInstanceName); err == nil {
				t.Fatalf("expected declarePorts error for %s", bad)
			}
		}

		if _, err := NewTrackerWithTimeouts("boxbotix", "bbops", 0, time.Second); err == nil {
			t.Fatal("expected NewTrackerWithTimeouts error for non-positive linkTimeout")
		}
		if _, err := NewTrackerWithTimeouts("boxbotix", "bbops", 4*time.Second, 3*time.Second); err == nil {
			t.Fatal("expected NewTrackerWithTimeouts error when supervisoryTimeout < linkTimeout")
		}
	})

	t.Run("component registration and ADR-108/113 lifecycle invariants", func(t *testing.T) {
		if err := Register(nil); err == nil {
			t.Fatal("expected error for nil registry")
		}
		reg := component.NewRegistry()
		var hooked *Component
		if err := RegisterWithHook(reg, func(c *Component) { hooked = c }); err != nil {
			t.Fatalf("RegisterWithHook: %v", err)
		}
		if _, err := declarePorts(json.RawMessage(`{}`), DefaultInstanceName); err != nil {
			t.Fatalf("declarePorts valid: %v", err)
		}

		// Stop before Start is a safe no-op; Start before Initialize fails.
		uninitComp, err := NewComponent(json.RawMessage(`{}`), component.Dependencies{})
		if err != nil {
			t.Fatalf("NewComponent: %v", err)
		}
		if err := uninitComp.Stop(context.Background()); err != nil {
			t.Fatalf("Stop before Start: %v", err)
		}
		if err := uninitComp.Start(context.Background()); err == nil {
			t.Fatal("expected Start before Initialize to fail")
		}
		if err := uninitComp.Initialize(); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		canceledCtx, cancelNow := context.WithCancel(context.Background())
		cancelNow()
		if err := uninitComp.Start(canceledCtx); err == nil {
			t.Fatal("expected Start with canceled context to fail")
		}
		if err := uninitComp.Start(context.Background()); err == nil {
			t.Fatal("expected Start with nil NATSClient to fail")
		}

		// Boot a minimal embedded NATS server to exercise live Start / UDP bind / Stop release.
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
		t.Cleanup(func() {
			srv.Shutdown()
			srv.WaitForShutdown()
		})
		if !srv.ReadyForConnections(5 * time.Second) {
			t.Fatal("embedded NATS server not ready")
		}

		nc, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithMaxReconnects(0))
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if err := nc.Connect(context.Background()); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		t.Cleanup(func() { _ = nc.Close(context.Background()) })

		udpPort := allocateLoopbackUDPPort(t)
		rawCfg, err := json.Marshal(map[string]any{
			"skg_hz": 5,
			"ports": map[string]any{
				"inputs": []map[string]any{
					{
						"name":     "mavlink_udp",
						"external": true,
						"config": map[string]any{
							"kind":     "network",
							"protocol": "udp",
							"host":     "127.0.0.1",
							"port":     udpPort,
						},
					},
				},
			},
		})
		if err != nil {
			t.Fatalf("marshal rawCfg: %v", err)
		}

		compCfg := types.ComponentConfig{
			Type:    types.ComponentTypeInput,
			Name:    FactoryName,
			Enabled: true,
			Config:  rawCfg,
		}
		if _, err := reg.Declare(DefaultInstanceName, compCfg); err != nil {
			t.Fatalf("reg.Declare: %v", err)
		}
		disc, err := reg.CreateComponent(DefaultInstanceName, compCfg, component.Dependencies{
			NATSClient: nc,
			Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
		}, nil)
		if err != nil {
			t.Fatalf("factory construct: %v", err)
		}
		liveComp, ok := disc.(*Component)
		if !ok || hooked != liveComp {
			t.Fatalf("constructed component = %T (hooked=%p, live=%p)", disc, hooked, liveComp)
		}
		if len(liveComp.InputPorts()) != 1 || len(liveComp.OutputPorts()) != 2 {
			t.Fatalf("ports = (%d in, %d out), want (1, 2)", len(liveComp.InputPorts()), len(liveComp.OutputPorts()))
		}
		if liveComp.BoundAddr().IsValid() || liveComp.UDPConn() != nil {
			t.Fatal("expected unbound UDP state before Start")
		}

		if err := liveComp.Initialize(); err != nil {
			t.Fatalf("liveComp.Initialize: %v", err)
		}
		startCtx, startCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer startCancel()
		if err := liveComp.Start(startCtx); err != nil {
			t.Fatalf("liveComp.Start: %v", err)
		}
		if !liveComp.Health().Healthy {
			t.Fatalf("Health = %+v, want Healthy=true", liveComp.Health())
		}
		_ = liveComp.DataFlow()
		if gotPort := int(liveComp.BoundAddr().Port()); gotPort != udpPort || liveComp.UDPConn() == nil {
			t.Fatalf("BoundAddr = %v (conn=%v), want port %d", liveComp.BoundAddr(), liveComp.UDPConn(), udpPort)
		}
		if err := liveComp.Start(startCtx); err == nil {
			t.Fatal("expected second Start while running to fail")
		}

		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := liveComp.Stop(stopCtx); err != nil {
			t.Fatalf("liveComp.Stop: %v", err)
		}
		if liveComp.UDPConn() != nil || liveComp.Health().Healthy {
			t.Fatalf("post-Stop state: conn=%v health=%+v", liveComp.UDPConn(), liveComp.Health())
		}
		rebound, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: udpPort})
		if err != nil {
			t.Fatalf("UDP socket %d not released after Stop: %v", udpPort, err)
		}
		_ = rebound.Close()
	})
}

// referenceBodyXHeadingDeg computes the horizontal NED heading of the body +X axis
// directly from the ZYX direction-cosine matrix R = Rz(yaw)*Ry(pitch)*Rx(roll)
// without touching quaternion formulas, serving as an independent mathematical oracle.
func referenceBodyXHeadingDeg(rollDeg, pitchDeg, yawDeg float64) (quatWXYZ [4]float64, wantHeadingDeg float64) {
	phi := rollDeg * (math.Pi / 180.0)
	theta := pitchDeg * (math.Pi / 180.0)
	psi := yawDeg * (math.Pi / 180.0)

	// Body +X unit vector [1, 0, 0]^T mapped to NED via R = Rz(psi)*Ry(theta)*Rx(phi):
	// north = R_11 = cos(psi)*cos(theta), east = R_21 = sin(psi)*cos(theta).
	r11 := math.Cos(psi) * math.Cos(theta)
	r21 := math.Sin(psi) * math.Cos(theta)
	want := math.Atan2(r21, r11) * (180.0 / math.Pi)
	if want < 0 {
		want += 360.0
	}
	if want >= 360.0 || math.Abs(want) < 1e-12 {
		want = 0
	}

	cr, sr := math.Cos(phi*0.5), math.Sin(phi*0.5)
	cp, sp := math.Cos(theta*0.5), math.Sin(theta*0.5)
	cy, sy := math.Cos(psi*0.5), math.Sin(psi*0.5)

	w := cy*cp*cr + sy*sp*sr
	x := cy*cp*sr - sy*sp*cr
	y := cy*sp*cr + sy*cp*sr
	z := sy*cp*cr - cy*sp*sr
	return [4]float64{w, x, y, z}, want
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestQuaternionYawDegIndependentOracle(t *testing.T) {
	tracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:41001")
	t0 := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)

	hb := makeVehicleHB(
		mavcodec.DomainSurfaceBoat,
		true,
		mavcodec.AuthorityCompanionAutonomous,
		mavcodec.ModeAutonomousVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{},
	)
	if out := tracker.IngestDatagram(encodeFrameBytes(t, 3, 1, 0, hb), peer, t0); !out.Accepted {
		t.Fatalf("admit USV heartbeat failed: %+v", out)
	}

	angles := []struct {
		roll, pitch, yaw float64
		scale            float32
	}{
		{0, 0, 0, 1.0},
		{0, 0, 90, 1.0},
		{0, 0, 180, -1.0},
		{0, 0, 270, 2.5},
		{0, 0, 359.75, 0.4},
		{0, 0, -1e-9, 1.0},
		{22.5, -15.0, 42.25, 1.0},
		{-35.0, 28.0, 137.5, -1.75},
		{48.0, 33.0, 224.8, 3.2},
		{-60.0, -45.0, 315.125, 0.8},
	}

	for i, tc := range angles {
		q, wantYaw := referenceBodyXHeadingDeg(tc.roll, tc.pitch, tc.yaw)
		att := mavcodec.AttitudeQuaternion{
			TimeBootMs: uint32(100 + i*50),
			Q1:         float32(q[0]) * tc.scale,
			Q2:         float32(q[1]) * tc.scale,
			Q3:         float32(q[2]) * tc.scale,
			Q4:         float32(q[3]) * tc.scale,
			Rollspeed:  0.1,
			Pitchspeed: -0.2,
			Yawspeed:   0.3,
		}
		out := tracker.IngestDatagram(encodeFrameBytes(t, 3, 1, uint8(i+1), att), peer, t0.Add(time.Duration(i)*50*time.Millisecond))
		if !out.Accepted || out.CountedError || out.Telemetry == nil {
			t.Fatalf("case %d (%+v): unexpected outcome %+v", i, tc, out)
		}
		gotQ := out.Telemetry.QuatWXYZ
		norm := math.Sqrt(gotQ[0]*gotQ[0] + gotQ[1]*gotQ[1] + gotQ[2]*gotQ[2] + gotQ[3]*gotQ[3])
		if math.Abs(norm-1.0) > 1e-6 {
			t.Fatalf("case %d: normalized quaternion norm = %v, want 1.0", i, norm)
		}
		gotYaw := out.Telemetry.HdgDeg
		if gotYaw < 0 || gotYaw >= 360.0 || math.Signbit(gotYaw) {
			t.Fatalf("case %d: HdgDeg = %v (signbit=%v), want [0, 360) without -0", i, gotYaw, math.Signbit(gotYaw))
		}
		diff := math.Abs(gotYaw - wantYaw)
		if diff > 180.0 {
			diff = 360.0 - diff
		}
		if diff > 1e-2 {
			t.Fatalf("case %d (r=%v p=%v y=%v scale=%v): HdgDeg = %v, want %v (diff=%v)",
				i, tc.roll, tc.pitch, tc.yaw, tc.scale, gotYaw, wantYaw, diff)
		}
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerSessionAdmissionSanitizationAndThreeLanes(t *testing.T) {
	if _, err := NewTracker("Bad Org!", "bbops"); err == nil {
		t.Fatal("expected NewTracker error for invalid org segment")
	}

	tracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	peerA := netip.MustParseAddrPort("127.0.0.1:45001")
	peerB := netip.MustParseAddrPort("127.0.0.1:45002")
	t0 := time.Date(2026, 11, 24, 1, 0, 0, 0, time.UTC)

	// 1. Pre-admission packets for sysid=2 are ignored without admitting a ghost session.
	prePackets := []mavcodec.Message{
		mavcodec.SysStatus{Load: 500, ErrorsCount1: 1},
		mavcodec.AttitudeQuaternion{Q1: 1},
		mavcodec.LocalPositionNED{X: 1, Y: 2, Z: -3},
		mavcodec.GlobalPositionInt{Lat: 377749000, Lon: -1224194000, Alt: 15000, Hdg: 9000},
		mavcodec.StatusText{Severity: 4, Text: "PRE_ADMIT"},
	}
	for _, msg := range prePackets {
		out := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 1, msg), peerA, t0)
		if out.Accepted || out.CountedError || out.Telemetry != nil || len(out.Events) != 0 || out.UrgentSKGSync {
			t.Fatalf("pre-admission %T unexpected outcome: %+v", msg, out)
		}
	}
	if _, ok := tracker.Snapshot(2); ok {
		t.Fatal("ghost session created before first valid 0xB1 HEARTBEAT")
	}
	if _, ok := tracker.PeerAddr(2); ok {
		t.Fatal("peerAddr recorded before first valid 0xB1 HEARTBEAT")
	}

	// 2. Peer GCS heartbeats (MAV_TYPE_GCS=6, custom_mode=0) are ignored with CountedError=false,
	// whereas malformed frames, MAVLink v1, invalid sysid/compid, and non-0xB1 vehicle heartbeats count errors.
	gcsHB := mavcodec.Heartbeat{
		Type:         6, // MAV_TYPE_GCS
		Autopilot:    8, // MAV_AUTOPILOT_INVALID
		BaseMode:     0,
		CustomMode:   0,
		SystemStatus: 4,
	}
	gcsOut := tracker.IngestDatagram(encodeFrameBytes(t, 255, 190, 1, gcsHB), peerA, t0)
	if gcsOut.Accepted || gcsOut.CountedError {
		t.Fatalf("peer GCS heartbeat outcome = %+v, want silently ignored", gcsOut)
	}

	validRoverHB := makeVehicleHB(
		mavcodec.DomainRover,
		false,
		mavcodec.AuthorityMCUFailsafe,
		mavcodec.ModeDisarmed,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{},
	)
	for name, badDatagram := range map[string][]byte{
		"truncated":      {0xFD, 0x01, 0x02},
		"mavlink_v1":     {0xFE, 0x09, 0x01, 0x01, 0x01, 0x00, 0, 0, 0, 0, 2, 0, 1, 4, 3, 0xAA, 0xBB},
		"sysid_255_hb":   encodeFrameBytes(t, 255, 1, 1, validRoverHB),
		"compid_2_hb":    encodeFrameBytes(t, 2, 2, 1, validRoverHB),
		"sysid_255_ned":  encodeFrameBytes(t, 255, 1, 1, mavcodec.LocalPositionNED{X: 1}),
		"compid_191_ned": encodeFrameBytes(t, 2, 191, 1, mavcodec.LocalPositionNED{X: 1}),
	} {
		out := tracker.IngestDatagram(badDatagram, peerA, t0)
		if out.Accepted || !out.CountedError {
			t.Fatalf("bad datagram %q outcome = %+v, want CountedError=true", name, out)
		}
	}
	if sys0Out := tracker.IngestFrame(mavcodec.Frame{SystemID: 0, ComponentID: 1, Message: validRoverHB}, peerA, t0); !sys0Out.CountedError {
		t.Fatalf("sysid=0 HB frame outcome = %+v, want CountedError=true", sys0Out)
	}
	if nilFrameOut := tracker.IngestFrame(mavcodec.Frame{SystemID: 2, ComponentID: 1}, peerA, t0); !nilFrameOut.CountedError {
		t.Fatalf("nil Message frame outcome = %+v, want CountedError=true", nilFrameOut)
	}

	// Outbound actuation frames (#76 COMMAND_LONG) are ignored cleanly without counting errors.
	cmdOut := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 2, mavcodec.CommandLong{Command: 400}), peerA, t0)
	if cmdOut.Accepted || cmdOut.CountedError {
		t.Fatalf("COMMAND_LONG outcome = %+v, want ignored", cmdOut)
	}

	// 3. First valid 0xB1 HEARTBEAT admits sysid=2 without a spurious edge event.
	admitOut := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 3, validRoverHB), peerA, t0)
	if !admitOut.Accepted || admitOut.CountedError || len(admitOut.Events) != 0 || admitOut.UrgentSKGSync || admitOut.Telemetry != nil {
		t.Fatalf("admission HEARTBEAT outcome = %+v", admitOut)
	}
	if gotPeer, ok := tracker.PeerAddr(2); !ok || gotPeer != peerA {
		t.Fatalf("PeerAddr(2) = (%v, %v), want (%v, true)", gotPeer, ok, peerA)
	}

	// Second allowed peerB sharing sysid=2 admits as its own independent session without redirecting peerA;
	// verify peerA stays isolated when we exercise peerA's own single-session path on a clean tracker or distinct sysid.
	disallowedTracker, err := NewTrackerWithOptions("boxbotix", "bbops", DefaultLinkTimeout, DefaultSupervisoryTimeout, []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	if err != nil {
		t.Fatalf("NewTrackerWithOptions(disallowedTracker): %v", err)
	}
	_ = disallowedTracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 3, validRoverHB), peerA, t0)
	spoofOut := disallowedTracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 4, validRoverHB), netip.MustParseAddrPort("10.0.0.9:45002"), t0.Add(500*time.Millisecond))
	if spoofOut.Accepted || !spoofOut.CountedError || len(spoofOut.Events) != 0 || spoofOut.UrgentSKGSync {
		t.Fatalf("disallowed peerB HEARTBEAT while live outcome = %+v, want rejected", spoofOut)
	}
	if gotPeer, ok := disallowedTracker.PeerAddr(2); !ok || gotPeer != peerA {
		t.Fatalf("PeerAddr(2) after disallowed peerB = (%v, %v), want (%v, true)", gotPeer, ok, peerA)
	}
	unadmittedNonHB := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 4, mavcodec.SysStatus{Load: 999}), peerB, t0.Add(500*time.Millisecond))
	if unadmittedNonHB.Accepted || len(unadmittedNonHB.Events) != 0 || unadmittedNonHB.UrgentSKGSync {
		t.Fatalf("unadmitted peerB non-HB outcome = %+v, want ignored", unadmittedNonHB)
	}
	if gotPeer, ok := tracker.PeerAddr(2); !ok || gotPeer != peerA {
		t.Fatalf("PeerAddr(2) after unadmitted peerB non-HB = (%v, %v), want (%v, true)", gotPeer, ok, peerA)
	}

	// Steady HEARTBEAT from pinned peerA refreshes liveness without emitting an edge event.
	steadyOut := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 4, validRoverHB), peerA, t0.Add(time.Second))
	if !steadyOut.Accepted || len(steadyOut.Events) != 0 || steadyOut.UrgentSKGSync {
		t.Fatalf("steady HEARTBEAT outcome = %+v", steadyOut)
	}

	// 4. Heading fallback (#33 before #31) and quaternion precedence (#31 overrides #33.Hdg).
	gpUnknownHdg := mavcodec.GlobalPositionInt{
		Lat: 377749000,
		Lon: -1224194000,
		Alt: 12345,
		Hdg: 65535, // UINT16_MAX = unknown
	}
	gpOut1 := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 5, gpUnknownHdg), peerA, t0.Add(2*time.Second))
	if !gpOut1.Accepted || gpOut1.Telemetry == nil || !gpOut1.Telemetry.HasGlobalPos || gpOut1.Telemetry.HasLocalPos ||
		gpOut1.Telemetry.HasAttitude || gpOut1.Telemetry.HasHeading || gpOut1.Telemetry.QuatWXYZ != [4]float64{0, 0, 0, 0} || gpOut1.Telemetry.HdgDeg != 0 {
		t.Fatalf("GLOBAL_POSITION_INT(Hdg=65535) outcome = %+v, want HasHeading=false", gpOut1)
	}
	snapUnknownHdg, _ := tracker.Snapshot(2)
	if hdgTr := snapUnknownHdg.Triples()[17]; hdgTr.Confidence != 0 || hdgTr.Context != "" {
		t.Fatalf("GLOBAL_POSITION_INT(Hdg=65535) heading triple = %+v, want Confidence=0 Context=\"\"", hdgTr)
	}

	gpZeroNorthHdg := gpUnknownHdg
	gpZeroNorthHdg.Hdg = 0 // measured 0.00 deg North before any #31
	gpOutZero := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 5, gpZeroNorthHdg), peerA, t0.Add(2500*time.Millisecond))
	if !gpOutZero.Accepted || gpOutZero.Telemetry == nil || gpOutZero.Telemetry.HasAttitude ||
		!gpOutZero.Telemetry.HasHeading || gpOutZero.Telemetry.HdgDeg != 0 {
		t.Fatalf("GLOBAL_POSITION_INT(Hdg=0) outcome = %+v, want HasHeading=true HdgDeg=0", gpOutZero.Telemetry)
	}
	snapZeroHdg, _ := tracker.Snapshot(2)
	if hdgTr := snapZeroHdg.Triples()[17]; hdgTr.Confidence != 1.0 || hdgTr.Context != "measured" || hdgTr.Object != 0.0 {
		t.Fatalf("GLOBAL_POSITION_INT(Hdg=0) heading triple = %+v, want Confidence=1 Context=measured Object=0", hdgTr)
	}

	gpFallbackHdg := gpUnknownHdg
	gpFallbackHdg.Hdg = 27450 // 274.50 deg before any #31
	gpOut2 := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 6, gpFallbackHdg), peerA, t0.Add(3*time.Second))
	if !gpOut2.Accepted || gpOut2.Telemetry == nil || gpOut2.Telemetry.HasAttitude || gpOut2.Telemetry.HasLocalPos ||
		!gpOut2.Telemetry.HasHeading || gpOut2.Telemetry.QuatWXYZ != [4]float64{0, 0, 0, 0} || math.Abs(gpOut2.Telemetry.HdgDeg-274.5) > 1e-6 {
		t.Fatalf("GLOBAL_POSITION_INT(Hdg=27450) HdgDeg = %v, want 274.5 with HasAttitude=false HasHeading=true", gpOut2.Telemetry)
	}
	findTriple := func(triples []message.Triple, pred string) message.Triple {
		t.Helper()
		for _, tr := range triples {
			if tr.Predicate == pred {
				return tr
			}
		}
		t.Fatalf("predicate %q missing from merged triples", pred)
		return message.Triple{}
	}
	snap274, _ := tracker.Snapshot(2)
	skgMerged := graph.ReplaceBySource(nil, snap274.Triples())
	if len(skgMerged.Stale) != 0 {
		t.Fatalf("ReplaceBySource(274.5) stale = %+v, want empty", skgMerged.Stale)
	}
	if hdgTr := findTriple(skgMerged.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 1.0 || hdgTr.Context != "measured" || hdgTr.Object != 274.5 {
		t.Fatalf("ReplaceBySource(274.5) heading triple = %+v, want Object=274.5 Confidence=1 Context=measured", hdgTr)
	}

	// Subsequent #33 with unknown Hdg=65535 before any #31 MUST invalidate fallback heading on both lanes
	// AND carry obsNs so SemEngine graph.ReplaceBySource replaces the stored 274.5 deg triple!
	tLostHdg := t0.Add(3250 * time.Millisecond)
	gpOutLostHdg := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 6, gpUnknownHdg), peerA, tLostHdg)
	if !gpOutLostHdg.Accepted || gpOutLostHdg.Telemetry == nil || gpOutLostHdg.Telemetry.HasAttitude ||
		gpOutLostHdg.Telemetry.HasHeading || gpOutLostHdg.Telemetry.HdgDeg != 0 {
		t.Fatalf("GLOBAL_POSITION_INT(Hdg=65535 after 274.5) = %+v, want HasHeading=false HdgDeg=0", gpOutLostHdg.Telemetry)
	}
	snapLostHdg, _ := tracker.Snapshot(2)
	skgMerged = graph.ReplaceBySource(skgMerged.Triples, snapLostHdg.Triples())
	if len(skgMerged.Stale) != 0 {
		t.Fatalf("ReplaceBySource(unknown 65535 after 274.5) rejected invalidation as stale: %+v", skgMerged.Stale)
	}
	if hdgTr := findTriple(skgMerged.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 0 || hdgTr.Context != "" || hdgTr.Object != 0.0 || !hdgTr.Timestamp.Equal(tLostHdg) {
		t.Fatalf("ReplaceBySource(unknown 65535 after 274.5) heading triple = %+v, want Object=0 Confidence=0 Context=\"\" Timestamp=%v", hdgTr, tLostHdg)
	}

	// Health-only update while heading is unknown MUST keep heading unmeasured at tLostHdg (neither reverting to 274.5 nor advancing heading timestamp).
	tHealthWhileUnknown := t0.Add(3375 * time.Millisecond)
	hbSteadyWhileUnknown := makeVehicleHB(mavcodec.DomainRover, false, mavcodec.AuthorityMCUFailsafe, mavcodec.ModeDisarmed, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{})
	if hbWhileUnknownOut := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 6, hbSteadyWhileUnknown), peerA, tHealthWhileUnknown); !hbWhileUnknownOut.Accepted {
		t.Fatalf("HEARTBEAT while heading unknown outcome = %+v", hbWhileUnknownOut)
	}
	snapHealthWhileUnknown, _ := tracker.Snapshot(2)
	skgMerged = graph.ReplaceBySource(skgMerged.Triples, snapHealthWhileUnknown.Triples())
	if len(skgMerged.Stale) != 0 {
		t.Fatalf("ReplaceBySource(health-only while heading unknown) stale = %+v, want empty", skgMerged.Stale)
	}
	if hdgTr := findTriple(skgMerged.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 0 || hdgTr.Context != "" || hdgTr.Object != 0.0 || !hdgTr.Timestamp.Equal(tLostHdg) {
		t.Fatalf("ReplaceBySource(health-only while heading unknown) heading triple = %+v, want Confidence=0 Timestamp=%v", hdgTr, tLostHdg)
	}
	if armedTr := findTriple(skgMerged.Triples, uxsvocab.PredicateHealthArmed); !armedTr.Timestamp.Equal(tHealthWhileUnknown) {
		t.Fatalf("ReplaceBySource(health-only while heading unknown) armed timestamp = %v, want %v", armedTr.Timestamp, tHealthWhileUnknown)
	}

	// Measured 0.00 deg North restores HasHeading=true and Confidence=1 / Context="measured" in ReplaceBySource.
	tRestoredNorth := t0.Add(3500 * time.Millisecond)
	gpOutRestoredNorth := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 6, gpZeroNorthHdg), peerA, tRestoredNorth)
	if !gpOutRestoredNorth.Accepted || gpOutRestoredNorth.Telemetry == nil || gpOutRestoredNorth.Telemetry.HasAttitude ||
		!gpOutRestoredNorth.Telemetry.HasHeading || gpOutRestoredNorth.Telemetry.HdgDeg != 0 {
		t.Fatalf("GLOBAL_POSITION_INT(Hdg=0 after unknown) = %+v, want HasHeading=true HdgDeg=0", gpOutRestoredNorth.Telemetry)
	}
	snapRestoredNorth, _ := tracker.Snapshot(2)
	skgMerged = graph.ReplaceBySource(skgMerged.Triples, snapRestoredNorth.Triples())
	if len(skgMerged.Stale) != 0 {
		t.Fatalf("ReplaceBySource(Hdg=0 after unknown) stale = %+v, want empty", skgMerged.Stale)
	}
	if hdgTr := findTriple(skgMerged.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 1.0 || hdgTr.Context != "measured" || hdgTr.Object != 0.0 || !hdgTr.Timestamp.Equal(tRestoredNorth) {
		t.Fatalf("ReplaceBySource(Hdg=0 after unknown) heading triple = %+v, want Confidence=1 Context=measured Object=0 Timestamp=%v", hdgTr, tRestoredNorth)
	}

	// #31 arrives with 90 deg East yaw ([cos(45), 0, 0, sin(45)]).
	s45 := float32(math.Sqrt2 / 2)
	attEast := mavcodec.AttitudeQuaternion{Q1: s45, Q2: 0, Q3: 0, Q4: s45, Yawspeed: 0.25}
	attOut := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 7, attEast), peerA, t0.Add(4*time.Second))
	if !attOut.Accepted || attOut.Telemetry == nil || !attOut.Telemetry.HasAttitude || attOut.Telemetry.HasLocalPos ||
		math.Abs(attOut.Telemetry.HdgDeg-90.0) > 1e-4 || !attOut.Telemetry.HasGlobalPos {
		t.Fatalf("ATTITUDE_QUATERNION East outcome = %+v", attOut.Telemetry)
	}

	// Subsequent #33 with Hdg=18000 must NOT overwrite #31's 90.0 deg heading!
	gpSouthHdg := mavcodec.GlobalPositionInt{Lat: -900_000_000, Lon: 1_800_000_000, Alt: -500, Hdg: 18000}
	gpOut3 := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 8, gpSouthHdg), peerA, t0.Add(5*time.Second))
	if !gpOut3.Accepted || gpOut3.Telemetry == nil {
		t.Fatalf("GLOBAL_POSITION_INT boundary outcome = %+v", gpOut3)
	}
	if math.Abs(gpOut3.Telemetry.HdgDeg-90.0) > 1e-4 {
		t.Fatalf("HdgDeg overwritten by #33 after #31: got %v, want 90.0", gpOut3.Telemetry.HdgDeg)
	}
	if gpOut3.Telemetry.LatLonAlt != [3]float64{-90.0, 180.0, -0.5} {
		t.Fatalf("LatLonAlt = %v, want [-90, 180, -0.5]", gpOut3.Telemetry.LatLonAlt)
	}

	// #32 LOCAL_POSITION_NED fuses with existing attitude + global position.
	nedOut := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 9, mavcodec.LocalPositionNED{
		X: 12.5, Y: -4.25, Z: -0.5, Vx: 1.5, Vy: -0.5, Vz: 0.0,
	}), peerA, t0.Add(6*time.Second))
	if !nedOut.Accepted || nedOut.Telemetry == nil || !nedOut.Telemetry.HasLocalPos ||
		nedOut.Telemetry.NEDXYZ != [3]float64{12.5, -4.25, -0.5} ||
		nedOut.Telemetry.NEDVel != [3]float64{1.5, -0.5, 0} || !nedOut.Telemetry.HasGlobalPos {
		t.Fatalf("LOCAL_POSITION_NED fused frame = %+v", nedOut.Telemetry)
	}

	// 5. Out-of-bounds & non-finite sanitization rejects bad packets while preserving last-good state.
	snapBeforeBad, _ := tracker.Snapshot(2)
	nan32 := float32(math.NaN())
	inf32 := float32(math.Inf(1))
	badPayloads := []mavcodec.Message{
		mavcodec.AttitudeQuaternion{Q1: 0, Q2: 0, Q3: 0, Q4: 0},
		mavcodec.AttitudeQuaternion{Q1: 1e-4, Q2: 0, Q3: 0, Q4: 0},
		mavcodec.AttitudeQuaternion{Q1: nan32, Q2: 0, Q3: 0, Q4: 1},
		mavcodec.AttitudeQuaternion{Q1: 1, Rollspeed: inf32},
		mavcodec.LocalPositionNED{X: nan32},
		mavcodec.LocalPositionNED{Vz: -inf32},
		mavcodec.GlobalPositionInt{Lat: 900_000_001, Lon: 0, Hdg: 0},
		mavcodec.GlobalPositionInt{Lat: -900_000_001, Lon: 0, Hdg: 0},
		mavcodec.GlobalPositionInt{Lat: 0, Lon: 1_800_000_001, Hdg: 0},
		mavcodec.GlobalPositionInt{Lat: 0, Lon: -1_800_000_001, Hdg: 0},
		mavcodec.GlobalPositionInt{Lat: 0, Lon: 0, Hdg: 36000},
		mavcodec.GlobalPositionInt{Lat: 0, Lon: 0, Hdg: 65534},
	}
	evilPeer := netip.MustParseAddrPort("127.0.0.1:59999")
	for i, badMsg := range badPayloads {
		out := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, uint8(20+i), badMsg), evilPeer, t0.Add(7*time.Second))
		if out.Accepted || !out.CountedError || out.Telemetry != nil || len(out.Events) != 0 || out.UrgentSKGSync {
			t.Fatalf("bad payload %d (%T) outcome = %+v, want rejected", i, badMsg, out)
		}
	}
	snapAfterBad, _ := tracker.Snapshot(2)
	if snapAfterBad != snapBeforeBad {
		t.Fatalf("sanitization failure mutated snapshot:\nbefore=%+v\nafter =%+v", snapBeforeBad, snapAfterBad)
	}
	if gotPeer, _ := tracker.PeerAddr(2); gotPeer != peerA {
		t.Fatalf("rejected packet overwrote PeerAddr: got %v, want %v", gotPeer, peerA)
	}

	// 6. Lane 3 edge transitions: HEARTBEAT preemption, #1 SYS_STATUS failsafe increment, and event-only #253 STATUSTEXT.
	preemptHB := makeVehicleHB(
		mavcodec.DomainRover,
		true,
		mavcodec.AuthorityDirectCRSFOverride,
		mavcodec.ModeAutonomousVelocity,
		mavcodec.LinkTierMeshHighRate,
		uxsvocab.HealthFlags{TeleopDeadmanClamped: true},
	)
	hbEdge := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 40, preemptHB), peerA, t0.Add(8*time.Second))
	if !hbEdge.Accepted || !hbEdge.UrgentSKGSync || len(hbEdge.Events) != 1 {
		t.Fatalf("HEARTBEAT preemption outcome = %+v", hbEdge)
	}
	if hbEdge.Events[0].Kind != EventKindHeartbeatEdge || hbEdge.Events[0].PrevAuthority != uxsvocab.AuthorityMCUFailsafe ||
		hbEdge.Events[0].Authority != uxsvocab.AuthorityDirectCRSFOverride {
		t.Fatalf("HEARTBEAT edge event = %+v", hbEdge.Events[0])
	}
	wantReasons := []string{"armed_changed", "authority_changed", "companion_mode_changed", "link_tier_changed", "health_flags_changed"}
	if !slices.Equal(hbEdge.Events[0].Reasons, wantReasons) {
		t.Fatalf("HEARTBEAT edge reasons = %v, want %v", hbEdge.Events[0].Reasons, wantReasons)
	}

	// #1 SYS_STATUS: initial nonzero baseline (7) and steady sample (7) update snapshot without a false alert;
	// strict increment (7 -> 8) emits exactly one failsafe_increment edge; decrement (8 -> 6) updates without edge.
	sysBaseline := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 41, mavcodec.SysStatus{
		Load: 1200, ErrorsComm: 3, ErrorsCount1: 7, ErrorsCount2: 1850, ErrorsCount3: 900,
	}), peerA, t0.Add(9*time.Second))
	if !sysBaseline.Accepted || sysBaseline.UrgentSKGSync || len(sysBaseline.Events) != 0 {
		t.Fatalf("SYS_STATUS initial baseline(7) outcome = %+v, want no false failsafe alert", sysBaseline)
	}
	if snap, _ := tracker.Snapshot(2); snap.Failsafes != 7 || snap.LoopDtUs != 1200 {
		t.Fatalf("SYS_STATUS initial baseline(7) snapshot = %+v, want Failsafes=7 LoopDtUs=1200", snap)
	}

	sysSteady := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 42, mavcodec.SysStatus{
		Load: 1100, ErrorsComm: 4, ErrorsCount1: 7, ErrorsCount2: 1850, ErrorsCount3: 850,
	}), peerA, t0.Add(10*time.Second))
	if !sysSteady.Accepted || sysSteady.UrgentSKGSync || len(sysSteady.Events) != 0 {
		t.Fatalf("SYS_STATUS steady(7->7) outcome = %+v, want no edge event", sysSteady)
	}
	if snap, _ := tracker.Snapshot(2); snap.Failsafes != 7 || snap.LoopDtUs != 1100 {
		t.Fatalf("SYS_STATUS steady(7->7) snapshot = %+v, want Failsafes=7 LoopDtUs=1100", snap)
	}

	sysInc := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 43, mavcodec.SysStatus{
		Load: 1050, ErrorsComm: 5, ErrorsCount1: 8, ErrorsCount2: 1900, ErrorsCount3: 820,
	}), peerA, t0.Add(11*time.Second))
	if !sysInc.Accepted || !sysInc.UrgentSKGSync || len(sysInc.Events) != 1 || sysInc.Events[0].Kind != EventKindFailsafeIncrement || sysInc.Events[0].Failsafes != 8 {
		t.Fatalf("SYS_STATUS increment(7->8) outcome = %+v, want failsafe_increment(8)", sysInc)
	}
	if snap, _ := tracker.Snapshot(2); snap.Failsafes != 8 || snap.LoopDtUs != 1050 {
		t.Fatalf("SYS_STATUS increment(7->8) snapshot = %+v, want Failsafes=8 LoopDtUs=1050", snap)
	}

	sysDec := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 44, mavcodec.SysStatus{
		Load: 1000, ErrorsComm: 5, ErrorsCount1: 6, ErrorsCount2: 1900, ErrorsCount3: 800,
	}), peerA, t0.Add(12*time.Second))
	if !sysDec.Accepted || sysDec.UrgentSKGSync || len(sysDec.Events) != 0 {
		t.Fatalf("SYS_STATUS decrement(8->6) outcome = %+v, want no edge event", sysDec)
	}
	if snap, _ := tracker.Snapshot(2); snap.Failsafes != 6 || snap.LoopDtUs != 1000 {
		t.Fatalf("SYS_STATUS decrement(8->6) snapshot = %+v, want Failsafes=6 LoopDtUs=1000", snap)
	}

	// Steady-state #253 STATUSTEXT emits immediate Lane 3 statustext event WITHOUT triggering an urgent or periodic SKG rewrite (`OQ3 Option A`).
	stOut := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 45, mavcodec.StatusText{
		Severity: 2,
		Text:     "CRSF OVERRIDE ENGAGED",
		ID:       7,
		ChunkSeq: 0,
	}), peerA, t0.Add(13*time.Second))
	if !stOut.Accepted || stOut.UrgentSKGSync || len(stOut.Events) != 1 || stOut.Events[0].Kind != EventKindStatusText ||
		stOut.Events[0].StatusText == nil || stOut.Events[0].StatusText.Text != "CRSF OVERRIDE ENGAGED" {
		t.Fatalf("STATUSTEXT wire outcome = %+v, want UrgentSKGSync=false and statustext event", stOut)
	}
	stNulOut := tracker.IngestFrame(mavcodec.Frame{
		SystemID: 2, ComponentID: 1, Sequence: 46,
		Message: mavcodec.StatusText{Severity: 4, Text: "PADDED\x00\x00"},
	}, peerA, t0.Add(14*time.Second))
	if !stNulOut.Accepted || stNulOut.UrgentSKGSync || len(stNulOut.Events) != 1 || stNulOut.Events[0].StatusText.Text != "PADDED" {
		t.Fatalf("STATUSTEXT NUL-trim outcome = %+v", stNulOut)
	}

	// Verify #0 HEARTBEAT (t0+8s) kept heartbeat triple timestamps at t0+8s, #1 SYS_STATUS (t0+9..12s) advanced
	// SYS_STATUS counter/timing timestamps to t0+12s, #32 stayed at t0+6s, and steady-state #253 STATUSTEXT (t0+13..14s) left all untouched!
	finalSnap, ok := tracker.Snapshot(2)
	if !ok {
		t.Fatal("missing final sysid=2 snapshot")
	}
	finalTriples := finalSnap.Triples()
	byPred := make(map[string]message.Triple, len(finalTriples))
	for _, tr := range finalTriples {
		byPred[tr.Predicate] = tr
	}
	if !byPred[uxsvocab.PredicateHealthArmed].Timestamp.Equal(t0.Add(8 * time.Second)) {
		t.Fatalf("heartbeat triple timestamp = %v, want %v (from #0 HEARTBEAT at t0+8s)", byPred[uxsvocab.PredicateHealthArmed].Timestamp, t0.Add(8*time.Second))
	}
	if !byPred[uxsvocab.PredicateHealthFailsafes].Timestamp.Equal(t0.Add(12*time.Second)) ||
		!byPred[uxsvocab.PredicateHealthLoopDtUs].Timestamp.Equal(t0.Add(12*time.Second)) {
		t.Fatalf("SYS_STATUS triple timestamps = (%v, %v), want %v (untouched by steady-state STATUSTEXT)",
			byPred[uxsvocab.PredicateHealthFailsafes].Timestamp, byPred[uxsvocab.PredicateHealthLoopDtUs].Timestamp, t0.Add(12*time.Second))
	}
	if !byPred[uxsvocab.PredicateKinematicsNED].Timestamp.Equal(t0.Add(6*time.Second)) ||
		byPred[uxsvocab.PredicateKinematicsNED].Context != "measured" {
		t.Fatalf("NED triple after health/status updates = %+v, want Timestamp=%v Context=measured",
			byPred[uxsvocab.PredicateKinematicsNED], t0.Add(6*time.Second))
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerLinkLossSilenceThresholdsAndRestoration(t *testing.T) {
	tracker, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
	if err != nil {
		t.Fatalf("NewTrackerWithTimeouts: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:45100")
	t0 := time.Date(2026, 11, 25, 1, 0, 0, 0, time.UTC)

	// Admit sysid=1 on mesh-high-rate (3s threshold) and sysid=2 on mesh-supervisory (10s threshold).
	hbHigh := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierMeshHighRate, uxsvocab.HealthFlags{ClockSyncLocked: true})
	hbSup := makeVehicleHB(mavcodec.DomainRover, false, mavcodec.AuthorityMCUFailsafe, mavcodec.ModeDisarmed, mavcodec.LinkTierMeshSupervisory, uxsvocab.HealthFlags{})
	tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 10, hbHigh), peer, t0)
	tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 20, hbSup), peer, t0)

	initBatch, err := tracker.BuildPeriodicBatch(nil)
	if err != nil || len(initBatch) != 2 {
		t.Fatalf("initial BuildPeriodicBatch = (%d, %v), want 2 items", len(initBatch), err)
	}
	confirmed := map[string]ConfirmedRevision{
		initBatch[0].VehicleKey: {SessionGen: initBatch[0].SessionGen, Rev: initBatch[0].Rev},
		initBatch[1].VehicleKey: {SessionGen: initBatch[1].SessionGen, Rev: initBatch[1].Rev},
	}

	// Rejected datagrams (GCS HB, bad sysid/compid, NaN #31, out-of-bounds #33, outbound #76) MUST NOT refresh lastPacketAt.
	tReject := t0.Add(2500 * time.Millisecond)
	_ = tracker.IngestDatagram(encodeFrameBytes(t, 255, 190, 1, mavcodec.Heartbeat{Type: 6, Autopilot: 8}), peer, tReject)
	_ = tracker.IngestDatagram(encodeFrameBytes(t, 1, 2, 11, hbHigh), peer, tReject)
	_ = tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 12, mavcodec.AttitudeQuaternion{Q1: float32(math.NaN())}), peer, tReject)
	_ = tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 13, mavcodec.GlobalPositionInt{Lat: 900_000_001}), peer, tReject)
	_ = tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 14, mavcodec.CommandLong{Command: 400}), peer, tReject)

	// Boundary 1: threshold - 1ns emits zero link_lost events.
	if evs := tracker.EvaluateSilence(t0.Add(3*time.Second - time.Nanosecond)); len(evs) != 0 {
		t.Fatalf("EvaluateSilence(3s - 1ns) = %+v, want empty", evs)
	}
	if tracker.IsLinkLost(1) || tracker.IsLinkLost(2) {
		t.Fatal("unexpected IsLinkLost before threshold")
	}

	// Boundary 2: exact 3s threshold marks sysid=1 lost once while keeping mesh-supervisory sysid=2 online
	// and freezing sysid=1's VehicleSnapshot.ObservedAt at t0 (`OQ2 Option A`).
	evs3s := tracker.EvaluateSilence(t0.Add(3 * time.Second))
	if len(evs3s) != 1 || evs3s[0].SysID != 1 || evs3s[0].Kind != EventKindLinkLost ||
		evs3s[0].Seq != 10 || evs3s[0].MsgID != mavcodec.MsgIDHeartbeat ||
		!slices.Equal(evs3s[0].Reasons, []string{"silence_timeout"}) ||
		evs3s[0].Timestamp != t0.Add(3*time.Second).UnixMilli() {
		t.Fatalf("EvaluateSilence(3s) = %+v, want single sysid=1 link_lost event", evs3s)
	}
	if !tracker.IsLinkLost(1) || tracker.IsLinkLost(2) {
		t.Fatalf("IsLinkLost at 3s = (sys1=%v, sys2=%v), want (true, false)", tracker.IsLinkLost(1), tracker.IsLinkLost(2))
	}
	if snap1, _ := tracker.Snapshot(1); !snap1.ObservedAt.Equal(t0) {
		t.Fatalf("link_lost mutated sysid=1 ObservedAt = %v, want frozen %v", snap1.ObservedAt, t0)
	}
	if silentBatch, bErr := tracker.BuildPeriodicBatch(confirmed); bErr != nil || len(silentBatch) != 0 {
		t.Fatalf("BuildPeriodicBatch while silent = (%+v, %v), want empty", silentBatch, bErr)
	}

	// Repeated silent ticks emit zero duplicate link_lost events for sysid=1, and sysid=2 stays online through 10s - 1ns.
	for _, ts := range []time.Time{
		t0.Add(4 * time.Second),
		t0.Add(9 * time.Second),
		t0.Add(10*time.Second - time.Nanosecond),
	} {
		if evs := tracker.EvaluateSilence(ts); len(evs) != 0 {
			t.Fatalf("EvaluateSilence(%v) = %+v, want zero events", ts.Sub(t0), evs)
		}
	}

	// Boundary 3: exact 10s supervisory threshold marks sysid=2 lost.
	evs10s := tracker.EvaluateSilence(t0.Add(10 * time.Second))
	if len(evs10s) != 1 || evs10s[0].SysID != 2 || evs10s[0].Kind != EventKindLinkLost || evs10s[0].LinkTier != uxsvocab.LinkTierMeshSupervisory {
		t.Fatalf("EvaluateSilence(10s) = %+v, want sysid=2 mesh-supervisory link_lost", evs10s)
	}

	// Rejected datagram while lost MUST NOT clear linkLost or emit link_restored.
	badWhileLost := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 15, mavcodec.AttitudeQuaternion{}), peer, t0.Add(10500*time.Millisecond))
	if badWhileLost.Accepted || !badWhileLost.CountedError || !tracker.IsLinkLost(1) {
		t.Fatalf("rejected #31 while lost cleared linkLost: out=%+v lost=%v", badWhileLost, tracker.IsLinkLost(1))
	}

	// Resumption A: sysid=1 resumes with #32 LOCAL_POSITION_NED -> emits link_restored + Telemetry + UrgentSKGSync.
	tResume := t0.Add(11 * time.Second)
	res1 := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 16, mavcodec.LocalPositionNED{X: 4, Y: -2, Z: -8}), peer, tResume)
	if !res1.Accepted || !res1.UrgentSKGSync || res1.Telemetry == nil || len(res1.Events) != 1 ||
		res1.Events[0].Kind != EventKindLinkRestored || tracker.IsLinkLost(1) {
		t.Fatalf("sysid=1 kinematic resume outcome = %+v (lost=%v)", res1, tracker.IsLinkLost(1))
	}
	if snap1, _ := tracker.Snapshot(1); !snap1.ObservedAt.Equal(tResume) {
		t.Fatalf("sysid=1 ObservedAt on resume = %v, want %v", snap1.ObservedAt, tResume)
	}

	// Resumption B: sysid=2 resumes with #0 HEARTBEAT that ALSO flips authority (MCUFailsafe -> DirectCRSFOverride)
	// and cuts LinkTier over from mesh-supervisory (10s) to mesh-high-rate (3s) -> emits [link_restored, heartbeat_edge]!
	hbCutover := makeVehicleHB(mavcodec.DomainRover, true, mavcodec.AuthorityDirectCRSFOverride, mavcodec.ModeHoldPosition, mavcodec.LinkTierMeshHighRate, uxsvocab.HealthFlags{TeleopDeadmanClamped: true})
	res2 := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 21, hbCutover), peer, tResume)
	if !res2.Accepted || !res2.UrgentSKGSync || len(res2.Events) != 2 ||
		res2.Events[0].Kind != EventKindLinkRestored || res2.Events[1].Kind != EventKindHeartbeatEdge ||
		res2.Events[1].PrevAuthority != uxsvocab.AuthorityMCUFailsafe || res2.Events[1].Authority != uxsvocab.AuthorityDirectCRSFOverride {
		t.Fatalf("sysid=2 concurrent HEARTBEAT resume outcome = %+v, want [link_restored, heartbeat_edge]", res2)
	}

	// Verify dynamic LinkTier cutover: sysid=2 now times out after 3s (tResume + 3s) instead of 10s!
	// Establish SYS_STATUS baseline on sysid=2 at tResume + 1s first so we can test concurrent failsafe_increment on resume.
	_ = tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 22, mavcodec.SysStatus{Load: 900, ErrorsCount1: 2}), peer, tResume.Add(time.Second))
	if evs := tracker.EvaluateSilence(tResume.Add(4*time.Second - time.Nanosecond)); len(evs) != 1 || evs[0].SysID != 1 {
		t.Fatalf("EvaluateSilence(tResume + 4s - 1ns) = %+v, want only sysid=1 lost while sysid=2 is 1ns short", evs)
	}
	if evs := tracker.EvaluateSilence(tResume.Add(4 * time.Second)); len(evs) != 1 || evs[0].SysID != 2 {
		t.Fatalf("EvaluateSilence(tResume + 4s) = %+v, want sysid=2 lost at new 3s mesh-high-rate threshold", evs)
	}

	// Resumption C: sysid=2 resumes with #1 SYS_STATUS incrementing failsafes (2 -> 3) -> [link_restored, failsafe_increment].
	tResumeFS := tResume.Add(5 * time.Second)
	resFS := tracker.IngestDatagram(encodeFrameBytes(t, 2, 1, 23, mavcodec.SysStatus{Load: 950, ErrorsCount1: 3}), peer, tResumeFS)
	if !resFS.Accepted || !resFS.UrgentSKGSync || len(resFS.Events) != 2 ||
		resFS.Events[0].Kind != EventKindLinkRestored || resFS.Events[1].Kind != EventKindFailsafeIncrement {
		t.Fatalf("sysid=2 concurrent SYS_STATUS resume = %+v, want [link_restored, failsafe_increment]", resFS)
	}

	// Resumption D: sysid=1 (still lost from tResume + 4s - 1ns) resumes via #253 STATUSTEXT -> [link_restored, statustext] + UrgentSKGSync,
	// whereas a follow-up steady-state #253 STATUSTEXT refreshes lastPacketAt without UrgentSKGSync.
	tResumeST := tResume.Add(6 * time.Second)
	resST := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 17, mavcodec.StatusText{Severity: 5, Text: "REJOINED"}), peer, tResumeST)
	if !resST.Accepted || !resST.UrgentSKGSync || len(resST.Events) != 2 ||
		resST.Events[0].Kind != EventKindLinkRestored || resST.Events[1].Kind != EventKindStatusText {
		t.Fatalf("sysid=1 STATUSTEXT resume = %+v, want [link_restored, statustext] + UrgentSKGSync", resST)
	}
	steadyST := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 18, mavcodec.StatusText{Severity: 6, Text: "KEEPALIVE"}), peer, tResumeST.Add(2*time.Second))
	if !steadyST.Accepted || steadyST.UrgentSKGSync || len(steadyST.Events) != 1 || steadyST.Events[0].Kind != EventKindStatusText {
		t.Fatalf("sysid=1 steady STATUSTEXT = %+v, want event-only without UrgentSKGSync", steadyST)
	}
	if evs := tracker.EvaluateSilence(tResumeST.Add(4 * time.Second)); len(evs) != 1 || evs[0].SysID != 2 || tracker.IsLinkLost(1) {
		t.Fatalf("EvaluateSilence 2s after sysid=1 steady STATUSTEXT = %+v (lost1=%v), want only silent sysid=2 lost while sysid=1 stays fresh",
			evs, tracker.IsLinkLost(1))
	}
}

func hasMonotonicClock(ts time.Time) bool {
	return strings.Contains(ts.String(), " m=")
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerMonotonicSilenceAcrossWallClockSteps(t *testing.T) {
	tracker, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
	if err != nil {
		t.Fatalf("NewTrackerWithTimeouts: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:45101")
	hb := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{})

	// Verify public IngestDatagram(time.Now()) preserves Go's monotonic clock reading while publishing UTC ObservedAt.
	liveTracker, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
	if err != nil {
		t.Fatalf("NewTrackerWithTimeouts(live): %v", err)
	}
	liveTracker.IngestDatagram(encodeFrameBytes(t, 9, 1, 1, hb), peer, time.Now())
	if sample, ok := liveTracker.lastPacketSample(9); !ok || !hasMonotonicClock(sample) {
		t.Fatalf("lastPacketSample(9) = (%v, ok=%v), want preserved monotonic clock reading", sample, ok)
	}
	if snap9, ok := liveTracker.Snapshot(9); !ok || snap9.ObservedAt.Location() != time.UTC {
		t.Fatalf("Snapshot(9).ObservedAt = %v, want UTC location", snap9.ObservedAt)
	}

	wall0 := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	mono0 := time.Now()
	hbFrame1 := mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb}
	tracker.ingestFrameAt(hbFrame1, peer, wall0, mono0)

	// Direction 1: 1-minute BACKWARD wall-clock step right after packet arrival.
	// Silence MUST still fire at +3s monotonic (not delayed by 60s), while publishing the stepped UTC wall timestamp.
	wallBack := wall0.Add(-1 * time.Minute)
	if evs := tracker.evaluateSilenceAt(wallBack.Add(3*time.Second-time.Nanosecond), mono0.Add(3*time.Second-time.Nanosecond)); len(evs) != 0 {
		t.Fatalf("backward step before 3s monotonic = %+v, want empty", evs)
	}
	backLossWall := wallBack.Add(3 * time.Second)
	evsBack := tracker.evaluateSilenceAt(backLossWall, mono0.Add(3*time.Second))
	var sys1Lost *TransitionEvent
	for i := range evsBack {
		if evsBack[i].SysID == 1 {
			sys1Lost = &evsBack[i]
		}
	}
	if sys1Lost == nil || sys1Lost.Kind != EventKindLinkLost || sys1Lost.Timestamp != backLossWall.UnixMilli() {
		t.Fatalf("backward wall-step silence at +3s monotonic = %+v, want sysid=1 link_lost with stepped Timestamp=%d",
			evsBack, backLossWall.UnixMilli())
	}
	if snap1, _ := tracker.Snapshot(1); !snap1.ObservedAt.Equal(wall0) {
		t.Fatalf("backward wall-step link_lost mutated ObservedAt = %v, want %v", snap1.ObservedAt, wall0)
	}

	// Resuming packet while wall clock is still behind wall0 MUST update lastPacketAt monotonically and restore cleanly.
	resumeBackWall := wall0.Add(-55 * time.Second)
	resBack := tracker.ingestFrameAt(
		mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 2, Message: mavcodec.LocalPositionNED{X: 7}},
		peer,
		resumeBackWall,
		mono0.Add(4*time.Second),
	)
	if !resBack.Accepted || len(resBack.Events) != 1 || resBack.Events[0].Kind != EventKindLinkRestored ||
		resBack.Events[0].Timestamp != resumeBackWall.UnixMilli() || resBack.Telemetry == nil ||
		resBack.Telemetry.Timestamp != resumeBackWall.UnixMilli() {
		t.Fatalf("resume under backward wall clock = %+v, want link_restored + Telemetry at %d", resBack, resumeBackWall.UnixMilli())
	}
	if evs := tracker.evaluateSilenceAt(wall0.Add(-53*time.Second), mono0.Add(6900*time.Millisecond)); len(evs) != 0 && slices.ContainsFunc(evs, func(e TransitionEvent) bool { return e.SysID == 1 }) {
		t.Fatalf("unexpected early re-loss after backward-wall resume: %+v", evs)
	}
	if evs := tracker.evaluateSilenceAt(wall0.Add(-52*time.Second), mono0.Add(7*time.Second)); !slices.ContainsFunc(evs, func(e TransitionEvent) bool { return e.SysID == 1 && e.Kind == EventKindLinkLost }) {
		t.Fatalf("missing +3s monotonic re-loss after backward-wall resume: %+v", evs)
	}

	// Direction 2: 1-minute FORWARD wall-clock step 100ms after admission MUST NOT cause a false link_lost.
	hbFrame2 := mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hb}
	tracker.ingestFrameAt(hbFrame2, peer, wall0, mono0)
	wallFwdJump := wall0.Add(time.Minute)
	if evs := tracker.evaluateSilenceAt(wallFwdJump, mono0.Add(100*time.Millisecond)); slices.ContainsFunc(evs, func(e TransitionEvent) bool { return e.SysID == 2 }) || tracker.IsLinkLost(2) {
		t.Fatalf("forward +1m wall step at +100ms monotonic caused false link_lost: evs=%+v lost=%v", evs, tracker.IsLinkLost(2))
	}
	if evs := tracker.evaluateSilenceAt(wallFwdJump.Add(2900*time.Millisecond-time.Nanosecond), mono0.Add(3*time.Second-time.Nanosecond)); slices.ContainsFunc(evs, func(e TransitionEvent) bool { return e.SysID == 2 }) {
		t.Fatalf("forward wall step fired before +3s monotonic: %+v", evs)
	}
	fwdLossWall := wallFwdJump.Add(2900 * time.Millisecond)
	evsFwd := tracker.evaluateSilenceAt(fwdLossWall, mono0.Add(3*time.Second))
	if !slices.ContainsFunc(evsFwd, func(e TransitionEvent) bool {
		return e.SysID == 2 && e.Kind == EventKindLinkLost && e.Timestamp == fwdLossWall.UnixMilli()
	}) {
		t.Fatalf("forward wall step at +3s monotonic = %+v, want sysid=2 link_lost with Timestamp=%d", evsFwd, fwdLossWall.UnixMilli())
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestComponentSerializesSilenceLossBeforeConcurrentResumption(t *testing.T) {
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
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded NATS server not ready")
	}

	pubNC, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithMaxReconnects(0))
	if err != nil {
		t.Fatalf("NewClient(pub): %v", err)
	}
	if err := pubNC.Connect(context.Background()); err != nil {
		t.Fatalf("Connect(pub): %v", err)
	}
	t.Cleanup(func() { _ = pubNC.Close(context.Background()) })

	subNC, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithMaxReconnects(0))
	if err != nil {
		t.Fatalf("NewClient(sub): %v", err)
	}
	if err := subNC.Connect(context.Background()); err != nil {
		t.Fatalf("Connect(sub): %v", err)
	}
	t.Cleanup(func() { _ = subNC.Close(context.Background()) })

	sub, err := subNC.GetConnection().SubscribeSync("bbops.telemetry.>")
	if err != nil {
		t.Fatalf("SubscribeSync: %v", err)
	}
	if err := subNC.GetConnection().Flush(); err != nil {
		t.Fatalf("Flush subscriber: %v", err)
	}

	udpPort := allocateLoopbackUDPPort(t)
	rawCfg, err := json.Marshal(map[string]any{
		"skg_hz":                 5,
		"link_timeout_ms":        220,
		"supervisory_timeout_ms": 1000,
		"ports": map[string]any{
			"inputs": []map[string]any{
				{
					"name":     "mavlink_udp",
					"external": true,
					"config": map[string]any{
						"kind":     "network",
						"protocol": "udp",
						"host":     "127.0.0.1",
						"port":     udpPort,
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal rawCfg: %v", err)
	}

	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: pubNC,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}

	// Block JetStream acknowledgements on the SKG Publisher worker for the entire contention test
	// to prove neither readLoop nor tickLoop blocks on JetStream acks.
	releaseJetStream := make(chan struct{})
	comp.publisher.publishBatch = func(ctx context.Context, _ string, _ [][]byte) error {
		select {
		case <-releaseJetStream:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	evalPaused := make(chan struct{})
	readerAtBoundary := make(chan struct{})
	var evalOnce sync.Once
	var readerOnce sync.Once

	comp.afterSilenceEval = func(ev TransitionEvent) {
		if ev.SysID == 1 && ev.Kind == EventKindLinkLost {
			evalOnce.Do(func() {
				close(evalPaused)
				select {
				case <-readerAtBoundary:
				case <-time.After(3 * time.Second):
				}
				// Give readLoop a window where, without per-sysid serialization, it would
				// complete IngestFrame + publishCoreJSON([link_restored, telemetry]) before link_lost.
				time.Sleep(15 * time.Millisecond)
			})
		}
	}
	comp.beforeIngestFrame = func(frame mavcodec.Frame) {
		if frame.SystemID == 1 && frame.Message != nil && frame.Message.MessageID() == mavcodec.MsgIDLocalPositionNED {
			readerOnce.Do(func() {
				close(readerAtBoundary)
			})
		}
	}

	if err := comp.Initialize(); err != nil {
		t.Fatalf("comp.Initialize: %v", err)
	}
	startCtx, startCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer startCancel()
	if err := comp.Start(startCtx); err != nil {
		t.Fatalf("comp.Start: %v", err)
	}
	defer func() {
		close(releaseJetStream)
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if stopErr := comp.Stop(stopCtx); stopErr != nil {
			t.Errorf("comp.Stop: %v", stopErr)
		}
	}()

	udpClient, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP client: %v", err)
	}
	defer func() { _ = udpClient.Close() }()
	dest := net.UDPAddrFromAddrPort(comp.BoundAddr())

	hb := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{})
	if _, err := udpClient.WriteToUDP(encodeFrameBytes(t, 1, 1, 1, hb), dest); err != nil {
		t.Fatalf("WriteToUDP(HB): %v", err)
	}

	// Verify Component's live readLoop preserved Go's monotonic clock reading on lastPacketAt.
	admitDeadline := time.Now().Add(2 * time.Second)
	for {
		if sample, ok := comp.tracker.lastPacketSample(1); ok {
			if !hasMonotonicClock(sample) {
				t.Fatalf("Component readLoop stripped monotonic clock reading: %v", sample)
			}
			break
		}
		if time.Now().After(admitDeadline) {
			t.Fatal("timed out waiting for sysid=1 admission")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Wait until tickLoop marks sysid=1 link-lost and pauses right before publishing link_lost.
	select {
	case <-evalPaused:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tickLoop silence evaluation")
	}

	// Inject resuming #32 LOCAL_POSITION_NED while tickLoop is paused inside afterSilenceEval.
	if _, err := udpClient.WriteToUDP(encodeFrameBytes(t, 1, 1, 2, mavcodec.LocalPositionNED{X: 42, Y: -3, Z: -10}), dest); err != nil {
		t.Fatalf("WriteToUDP(LocalPositionNED): %v", err)
	}

	clientAP := udpClient.LocalAddr().(*net.UDPAddr).AddrPort()
	wantVKey, err := uxsvocab.FormatVehicleKey(clientAP, 1)
	if err != nil {
		t.Fatalf("FormatVehicleKey(clientAP): %v", err)
	}
	wantEventSubj := "bbops.telemetry.events." + wantVKey
	wantTelSubj := "bbops.telemetry." + wantVKey

	// Collect wire order while JetStream publishBatch remains blocked!
	var wireOrder []string
	for len(wireOrder) < 3 {
		msg, nextErr := sub.NextMsg(3 * time.Second)
		if nextErr != nil {
			t.Fatalf("NextMsg(%d): %v (wireOrder so far: %v)", len(wireOrder), nextErr, wireOrder)
		}
		switch msg.Subject {
		case wantEventSubj:
			var ev TransitionEvent
			if uErr := json.Unmarshal(msg.Data, &ev); uErr != nil {
				t.Fatalf("unmarshal TransitionEvent: %v", uErr)
			}
			wireOrder = append(wireOrder, ev.Kind)
		case wantTelSubj:
			var tf TelemetryFrame
			if uErr := json.Unmarshal(msg.Data, &tf); uErr != nil {
				t.Fatalf("unmarshal TelemetryFrame: %v", uErr)
			}
			if !tf.HasLocalPos || tf.NEDXYZ[0] != 42 || tf.VehicleKey != wantVKey {
				t.Fatalf("TelemetryFrame = %+v, want NEDXYZ[0]=42 VehicleKey=%q", tf, wantVKey)
			}
			wireOrder = append(wireOrder, "telemetry")
		default:
			t.Fatalf("unexpected NATS subject %q (want %q or %q)", msg.Subject, wantEventSubj, wantTelSubj)
		}
	}
	wantOrder := []string{EventKindLinkLost, EventKindLinkRestored, "telemetry"}
	if !slices.Equal(wireOrder, wantOrder) {
		t.Fatalf("wire order = %v, want %v", wireOrder, wantOrder)
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestPublisherBackpressureAndUrgentPriority(t *testing.T) {
	type recordedCall struct {
		subject string
		snaps   []uxsvocab.VehicleSnapshot
	}

	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}
	reg := payloadregistry.New()
	if err := uxsvocab.RegisterPayloads(reg); err != nil {
		t.Fatalf("uxsvocab.RegisterPayloads: %v", err)
	}
	decoder := message.NewDecoder(reg)

	decodeBatch := func(t *testing.T, msgs [][]byte) []uxsvocab.VehicleSnapshot {
		t.Helper()
		out := make([]uxsvocab.VehicleSnapshot, 0, len(msgs))
		for _, raw := range msgs {
			bm, err := decoder.Decode(raw)
			if err != nil {
				t.Fatalf("decoder.Decode: %v", err)
			}
			snap, ok := bm.Payload().(*uxsvocab.VehicleSnapshot)
			if !ok {
				t.Fatalf("payload = %T, want *uxsvocab.VehicleSnapshot", bm.Payload())
			}
			out = append(out, *snap)
		}
		return out
	}

	tracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:46001")
	t0 := time.Date(2026, 11, 24, 2, 0, 0, 0, time.UTC)

	// Periodic notification with zero admitted vehicles is a clean no-op.
	emptyTracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker empty: %v", err)
	}
	if emptyItems, bErr := emptyTracker.BuildPeriodicBatch(nil); bErr != nil || len(emptyItems) != 0 {
		t.Fatalf("empty BuildPeriodicBatch = (%+v, %v), want empty", emptyItems, bErr)
	}

	// Admit sysid=1 (Quadcopter) and sysid=2 (Rover).
	hb1 := makeVehicleHB(mavcodec.DomainQuadcopter, false, mavcodec.AuthorityMCUFailsafe, mavcodec.ModeDisarmed, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{})
	hb2 := makeVehicleHB(mavcodec.DomainRover, false, mavcodec.AuthorityMCUFailsafe, mavcodec.ModeDisarmed, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{})
	out1 := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb1}, peer, t0)
	out2 := tracker.IngestFrame(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hb2}, peer, t0)
	vkey1, gen1 := out1.VehicleKey, out1.SessionGen
	vkey2, gen2 := out2.VehicleKey, out2.SessionGen
	if skippedAll, bErr := tracker.BuildPeriodicBatch(map[string]ConfirmedRevision{
		vkey1: {SessionGen: gen1, Rev: 1},
		vkey2: {SessionGen: gen2, Rev: 1},
	}); bErr != nil || len(skippedAll) != 0 {
		t.Fatalf("BuildPeriodicBatch with all revisions confirmed = (%+v, %v), want empty pre-marshal skip", skippedAll, bErr)
	}
	if only2, bErr := tracker.BuildPeriodicBatch(map[string]ConfirmedRevision{
		vkey1: {SessionGen: gen1, Rev: 1},
	}); bErr != nil || len(only2) != 1 || only2[0].SysID != 2 || only2[0].VehicleKey != vkey2 {
		t.Fatalf("BuildPeriodicBatch with sysid=1 confirmed = (%+v, %v), want only sysid=2", only2, bErr)
	}

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var calls []recordedCall
	var errCount atomic.Int32

	pub := NewPublisher(
		DefaultEntitySubject,
		func(_ context.Context, subject string, msgs [][]byte) error {
			snaps := decodeBatch(t, msgs)
			mu.Lock()
			callIdx := len(calls)
			calls = append(calls, recordedCall{subject: subject, snaps: snaps})
			mu.Unlock()
			if callIdx == 0 {
				close(firstEntered)
				<-releaseFirst
			}
			return nil
		},
		tracker.BuildUrgentBatch,
		tracker.BuildPeriodicBatch,
		func() { errCount.Add(1) },
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		pub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})

	// Trigger initial periodic flush (#0), which stalls inside publishBatch.
	pub.NotifyPeriodic()

	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first batch to enter publishBatch")
	}

	// While publishBatch is stalled, advance state 5 times (LoopDtUs = 100..500) and call NotifyPeriodic
	// without blocking or building stale intermediate snapshots on the caller goroutine!
	notifyStart := time.Now()
	for step := 1; step <= 5; step++ {
		tracker.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: 1,
			Sequence:    uint8(10 + step),
			Message:     mavcodec.SysStatus{Load: uint16(step * 100)},
		}, peer, t0.Add(time.Duration(step)*time.Second))
		tracker.IngestFrame(mavcodec.Frame{
			SystemID:    2,
			ComponentID: 1,
			Sequence:    uint8(10 + step),
			Message:     mavcodec.SysStatus{Load: uint16(step * 100)},
		}, peer, t0.Add(time.Duration(step)*time.Second))
		pub.NotifyPeriodic()
	}
	if elapsed := time.Since(notifyStart); elapsed > 100*time.Millisecond {
		t.Fatalf("NotifyPeriodic blocked under stalled publisher (%v)", elapsed)
	}

	// Trigger a Lane 3 urgent edge ONLY on sysid=1 (Armed=true, Authority=DirectCRSFOverride, LoopDtUs stays 500)
	// while periodicPending is already set.
	edgeHB := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityDirectCRSFOverride, mavcodec.ModeHoldPosition, mavcodec.LinkTierMeshHighRate, uxsvocab.HealthFlags{TeleopDeadmanClamped: true})
	tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 99, Message: edgeHB}, peer, t0.Add(10*time.Second))
	pub.NotifyUrgent(vkey1)

	// Release stalled call #0 and wait for urgent flush (#1) + coalesced build-at-flush periodic batch (#2).
	close(releaseFirst)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		if n >= 3 && !pub.hasPending() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)

	mu.Lock()
	gotCalls := slices.Clone(calls)
	mu.Unlock()

	if errCount.Load() != 0 {
		t.Fatalf("unexpected publisher error count = %d", errCount.Load())
	}
	if len(gotCalls) != 3 {
		t.Fatalf("recorded publishBatch calls = %d, want exactly 3 (initial + preempting urgent + 1 coalesced periodic)", len(gotCalls))
	}

	// Call 1 (immediately after stalled call 0) MUST be the preempting urgent flush for sysid=1!
	if len(gotCalls[1].snaps) != 1 || gotCalls[1].snaps[0].SysID != 1 || !gotCalls[1].snaps[0].Armed ||
		gotCalls[1].snaps[0].Authority != uxsvocab.AuthorityDirectCRSFOverride {
		t.Fatalf("call[1] = %+v, want urgent sysid=1 %s snapshot ahead of periodic flush", gotCalls[1].snaps, uxsvocab.AuthorityDirectCRSFOverride)
	}

	// Call 2 (coalesced build-at-flush periodic batch) MUST skip already-confirmed sysid=1 (rev 7 <= 7)
	// and publish ONLY sysid=2's newest live state (LoopDtUs = 500)!
	if len(gotCalls[2].snaps) != 1 || gotCalls[2].snaps[0].SysID != 2 || gotCalls[2].snaps[0].LoopDtUs != 500 {
		t.Fatalf("call[2] = %+v, want single build-at-flush sysid=2 snapshot with LoopDtUs=500", gotCalls[2].snaps)
	}

	// Subsequent NotifyPeriodic ticks while sessions are silent / unchanged MUST NOT re-upsert!
	tracker.EvaluateSilence(t0.Add(20 * time.Second))
	pub.NotifyPeriodic()
	pub.NotifyPeriodic()
	deadline = time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && pub.hasPending() {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(25 * time.Millisecond)
	mu.Lock()
	afterSilentCalls := len(calls)
	mu.Unlock()
	if afterSilentCalls != 3 {
		t.Fatalf("publishBatch calls after silent NotifyPeriodic = %d, want 3 (zero redundant re-upserts)", afterSilentCalls)
	}

	// Verify buildUrgent, buildPeriodic, and publishBatch errors invoke onError without panicking.
	var failCount atomic.Int32
	var buildPeriodicAttempt atomic.Int32
	failPub := NewPublisher(
		DefaultEntitySubject,
		func(_ context.Context, _ string, _ [][]byte) error {
			return errors.New("jetstream publish timeout")
		},
		func(_ []string) ([]SnapshotBatchItem, error) {
			return nil, errors.New("build urgent failure")
		},
		func(confirmed map[string]ConfirmedRevision) ([]SnapshotBatchItem, error) {
			if buildPeriodicAttempt.Add(1) == 1 {
				return nil, errors.New("build periodic failure")
			}
			return tracker.BuildPeriodicBatch(confirmed)
		},
		func() { failCount.Add(1) },
	)
	failPub.NotifyUrgent(vkey1)
	failPub.NotifyPeriodic()
	failCtx, failCancel := context.WithCancel(context.Background())
	failDone := make(chan struct{})
	go func() {
		defer close(failDone)
		failPub.Run(failCtx)
	}()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && failCount.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	// Trigger a second periodic flush that builds items and hits the publishBatch error path.
	failPub.NotifyPeriodic()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && failCount.Load() < 3 {
		time.Sleep(5 * time.Millisecond)
	}
	failCancel()
	<-failDone
	if got := failCount.Load(); got != 3 {
		t.Fatalf("onError count = %d, want 3 (urgent build + periodic build + periodic publish)", got)
	}

	// Verify partial urgent batch failure (`PublishBatchToStream` acknowledging item 0 and failing on item 1):
	// 1. Acknowledged sysid=1 (rev=2) MUST NOT regress to [new, old] because stale rev=1 snapshots are never queued.
	// 2. Unconfirmed revisions remain > lastConfirmedRev so the next NotifyPeriodic recovers sysid=2 (rev=2).
	partialTracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker partial: %v", err)
	}
	partialTracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb1}, peer, t0)
	partialTracker.IngestFrame(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hb2}, peer, t0)

	edgeHB2 := makeVehicleHB(mavcodec.DomainRover, true, mavcodec.AuthorityDirectCRSFOverride, mavcodec.ModeHoldPosition, mavcodec.LinkTierMeshHighRate, uxsvocab.HealthFlags{TeleopDeadmanClamped: true})
	partialTracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 2, Message: edgeHB}, peer, t0.Add(time.Second))
	partialTracker.IngestFrame(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 2, Message: edgeHB2}, peer, t0.Add(time.Second))

	var partialMu sync.Mutex
	deliveredArmedBySysID := map[uint8][]bool{}
	var partialErrors atomic.Int32
	var batchAttempt atomic.Int32
	partialFailed := make(chan struct{})

	partialPub := NewPublisher(
		DefaultEntitySubject,
		func(_ context.Context, _ string, msgs [][]byte) error {
			snaps := decodeBatch(t, msgs)
			attempt := batchAttempt.Add(1)
			partialMu.Lock()
			if attempt == 1 {
				// Simulate SemEngine PublishBatchToStream acknowledging sysid=1 (msgs[0])
				// before returning an error on sysid=2 (msgs[1]).
				deliveredArmedBySysID[snaps[0].SysID] = append(deliveredArmedBySysID[snaps[0].SysID], snaps[0].Armed)
				partialMu.Unlock()
				close(partialFailed)
				return errors.New("simulated JetStream ack failure on item 1")
			}
			for _, s := range snaps {
				deliveredArmedBySysID[s.SysID] = append(deliveredArmedBySysID[s.SysID], s.Armed)
			}
			partialMu.Unlock()
			return nil
		},
		partialTracker.BuildUrgentBatch,
		partialTracker.BuildPeriodicBatch,
		func() { partialErrors.Add(1) },
	)

	partialPub.NotifyUrgent(vkey1)
	partialPub.NotifyUrgent(vkey2)

	partialCtx, partialCancel := context.WithCancel(context.Background())
	partialDone := make(chan struct{})
	go func() {
		defer close(partialDone)
		partialPub.Run(partialCtx)
	}()

	select {
	case <-partialFailed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for simulated partial urgent batch failure")
	}

	// Trigger NotifyPeriodic to verify unconfirmed rev=2 recovers sysid=2 without regressing sysid=1.
	partialPub.NotifyPeriodic()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		partialMu.Lock()
		recovered := len(deliveredArmedBySysID[2]) >= 1
		partialMu.Unlock()
		if recovered && !partialPub.hasPending() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	partialCancel()
	<-partialDone

	if partialErrors.Load() != 1 {
		t.Fatalf("partialErrors = %d, want 1", partialErrors.Load())
	}
	partialMu.Lock()
	sys1History := slices.Clone(deliveredArmedBySysID[1])
	sys2History := slices.Clone(deliveredArmedBySysID[2])
	partialMu.Unlock()

	if len(sys1History) == 0 || slices.Contains(sys1History, false) {
		t.Fatalf("sysid=1 publications after partial ack = %v, want only Armed=true (no [new old] regression)", sys1History)
	}
	if !slices.Equal(sys2History, []bool{true}) {
		t.Fatalf("unacknowledged sysid=2 recovery publications = %v, want [true] from build-at-flush retry", sys2History)
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerRestartClearsRetainedGraphPoseDomains(t *testing.T) {
	peer := netip.MustParseAddrPort("127.0.0.1:47001")
	findTriple := func(triples []message.Triple, pred string) message.Triple {
		t.Helper()
		for _, tr := range triples {
			if tr.Predicate == pred {
				return tr
			}
		}
		t.Fatalf("predicate %q missing from merged triples", pred)
		return message.Triple{}
	}

	// Session 1 (12:00:00Z): vehicle measures 90° East yaw (#31), local NED (#32), and global fix (#33).
	tracker1, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker(1): %v", err)
	}
	t1 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	hb := makeVehicleHB(
		mavcodec.DomainRover,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierMeshHighRate,
		uxsvocab.HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
	)
	tracker1.IngestDatagram(encodeFrameBytes(t, 1, 1, 1, hb), peer, t1)
	s45 := float32(math.Sqrt2 / 2)
	tracker1.IngestDatagram(encodeFrameBytes(t, 1, 1, 2, mavcodec.AttitudeQuaternion{
		Q1: s45, Q2: 0, Q3: 0, Q4: s45, Yawspeed: 0.1,
	}), peer, t1.Add(100*time.Millisecond))
	tracker1.IngestDatagram(encodeFrameBytes(t, 1, 1, 3, mavcodec.LocalPositionNED{
		X: 12.5, Y: -4.25, Z: -2.0, Vx: 1.2, Vy: -0.3, Vz: 0.0,
	}), peer, t1.Add(200*time.Millisecond))
	tracker1.IngestDatagram(encodeFrameBytes(t, 1, 1, 4, mavcodec.GlobalPositionInt{
		Lat: 377749000, Lon: -1224194000, Alt: 25000, Hdg: 9000,
	}), peer, t1.Add(300*time.Millisecond))

	snap1, ok := tracker1.Snapshot(1)
	if !ok {
		t.Fatal("missing session 1 snapshot")
	}
	retained := graph.ReplaceBySource(nil, snap1.Triples())
	if len(retained.Stale) != 0 {
		t.Fatalf("session 1 ReplaceBySource stale = %+v, want empty", retained.Stale)
	}
	if qTr := findTriple(retained.Triples, uxsvocab.PredicateAttitudeQuaternion); qTr.Confidence != 1.0 || qTr.Context != "measured" {
		t.Fatalf("session 1 quaternion triple = %+v, want measured", qTr)
	}

	// Session 2 restarts 1 hour later (13:00:00Z) on the same vehicle identity.
	tracker2, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker(2): %v", err)
	}
	t2 := t1.Add(time.Hour)
	tracker2.IngestDatagram(encodeFrameBytes(t, 1, 1, 1, hb), peer, t2)

	// Health-only #1 SYS_STATUS before any pose frame MUST preserve t2 on all 4 unmeasured pose domains.
	t2Health1 := t2.Add(100 * time.Millisecond)
	tracker2.IngestDatagram(encodeFrameBytes(t, 1, 1, 2, mavcodec.SysStatus{
		Load: 950, ErrorsComm: 1, ErrorsCount1: 0, ErrorsCount2: 1100, ErrorsCount3: 350,
	}), peer, t2Health1)
	snapAdmitHealth, _ := tracker2.Snapshot(1)
	for _, pred := range []string{
		uxsvocab.PredicateAttitudeQuaternion,
		uxsvocab.PredicateAttitudeRates,
		uxsvocab.PredicateKinematicsNED,
		uxsvocab.PredicateKinematicsVx,
		uxsvocab.PredicateKinematicsVy,
		uxsvocab.PredicateKinematicsVz,
		uxsvocab.PredicateKinematicsHeadingDeg,
	} {
		tr := findTriple(snapAdmitHealth.Triples(), pred)
		if tr.Confidence != 0.0 || tr.Context != "" || !tr.Timestamp.Equal(t2) {
			t.Fatalf("post-admission health-only %s = %+v, want Confidence=0 Timestamp=%v", pred, tr, t2)
		}
	}

	// Global fix with unknown heading (65535) arrives before any #31/#32 frame, then merges directly
	// onto Session 1's retained graph (exercising the case where Session 2 had not flushed yet).
	t2Global := t2.Add(250 * time.Millisecond)
	gpOut := tracker2.IngestDatagram(encodeFrameBytes(t, 1, 1, 3, mavcodec.GlobalPositionInt{
		Lat: 302672000, Lon: -977431000, Alt: 150000, Hdg: 65535,
	}), peer, t2Global)
	if !gpOut.Accepted || gpOut.Telemetry == nil || gpOut.Telemetry.HasAttitude || gpOut.Telemetry.HasHeading || gpOut.Telemetry.HasLocalPos || !gpOut.Telemetry.HasGlobalPos {
		t.Fatalf("session 2 direct telemetry after #33(Hdg=65535) = %+v, want only HasGlobalPos=true", gpOut.Telemetry)
	}

	snap2Global, _ := tracker2.Snapshot(1)
	retained = graph.ReplaceBySource(retained.Triples, snap2Global.Triples())
	if len(retained.Stale) != 0 {
		t.Fatalf("session 2 ReplaceBySource rejected unmeasured pose reset as stale: %+v", retained.Stale)
	}
	if qTr := findTriple(retained.Triples, uxsvocab.PredicateAttitudeQuaternion); qTr.Confidence != 0.0 || qTr.Context != "" || qTr.Object != ([4]float64{0, 0, 0, 0}) || !qTr.Timestamp.Equal(t2) {
		t.Fatalf("retained quaternion after restart = %+v, want [0,0,0,0] Confidence=0 Timestamp=%v", qTr, t2)
	}
	if nedTr := findTriple(retained.Triples, uxsvocab.PredicateKinematicsNED); nedTr.Confidence != 0.0 || nedTr.Context != "" || nedTr.Object != ([3]float64{0, 0, 0}) || !nedTr.Timestamp.Equal(t2) {
		t.Fatalf("retained NED after restart = %+v, want [0,0,0] Confidence=0 Timestamp=%v", nedTr, t2)
	}
	if hdgTr := findTriple(retained.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 0.0 || hdgTr.Context != "" || hdgTr.Object != 0.0 || !hdgTr.Timestamp.Equal(t2Global) {
		t.Fatalf("retained heading after restart = %+v, want 0 Confidence=0 Timestamp=%v", hdgTr, t2Global)
	}
	if latTr := findTriple(retained.Triples, "geo.location.latitude"); latTr.Confidence != 1.0 || latTr.Context != "measured" || math.Abs(latTr.Object.(float64)-30.2672) > 1e-6 || !latTr.Timestamp.Equal(t2Global) {
		t.Fatalf("retained latitude after restart = %+v, want 30.2672 Confidence=1 Timestamp=%v", latTr, t2Global)
	}

	// Another health-only update (#0 HEARTBEAT) keeps attitude/local-pos at t2 and global/heading at t2Global.
	t2Health2 := t2.Add(500 * time.Millisecond)
	tracker2.IngestDatagram(encodeFrameBytes(t, 1, 1, 4, hb), peer, t2Health2)
	snap2Health2, _ := tracker2.Snapshot(1)
	retained = graph.ReplaceBySource(retained.Triples, snap2Health2.Triples())
	if len(retained.Stale) != 0 {
		t.Fatalf("health-only ReplaceBySource stale = %+v", retained.Stale)
	}
	if qTr := findTriple(retained.Triples, uxsvocab.PredicateAttitudeQuaternion); qTr.Confidence != 0.0 || !qTr.Timestamp.Equal(t2) {
		t.Fatalf("quaternion after health-only update = %+v, want Confidence=0 Timestamp=%v", qTr, t2)
	}
	if hdgTr := findTriple(retained.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 0.0 || !hdgTr.Timestamp.Equal(t2Global) {
		t.Fatalf("heading after health-only update = %+v, want Confidence=0 Timestamp=%v", hdgTr, t2Global)
	}

	// Re-measure heading (#33 Hdg=18000), then local position (#32), then attitude (#31) one by one.
	t2Hdg := t2.Add(750 * time.Millisecond)
	tracker2.IngestDatagram(encodeFrameBytes(t, 1, 1, 5, mavcodec.GlobalPositionInt{
		Lat: 302672000, Lon: -977431000, Alt: 150000, Hdg: 18000,
	}), peer, t2Hdg)
	snap2Hdg, _ := tracker2.Snapshot(1)
	retained = graph.ReplaceBySource(retained.Triples, snap2Hdg.Triples())
	if hdgTr := findTriple(retained.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 1.0 || hdgTr.Context != "measured" || hdgTr.Object != 180.0 || !hdgTr.Timestamp.Equal(t2Hdg) {
		t.Fatalf("re-measured heading = %+v, want 180 Confidence=1 Timestamp=%v", hdgTr, t2Hdg)
	}
	if qTr := findTriple(retained.Triples, uxsvocab.PredicateAttitudeQuaternion); qTr.Confidence != 0.0 {
		t.Fatalf("attitude unexpectedly measured on #33: %+v", qTr)
	}
	if nedTr := findTriple(retained.Triples, uxsvocab.PredicateKinematicsNED); nedTr.Confidence != 0.0 {
		t.Fatalf("local NED unexpectedly measured on #33: %+v", nedTr)
	}

	t2Ned := t2.Add(1000 * time.Millisecond)
	tracker2.IngestDatagram(encodeFrameBytes(t, 1, 1, 6, mavcodec.LocalPositionNED{
		X: 15.0, Y: -8.0, Z: -4.0, Vx: 0.5, Vy: 0.0, Vz: 0.0,
	}), peer, t2Ned)
	snap2Ned, _ := tracker2.Snapshot(1)
	retained = graph.ReplaceBySource(retained.Triples, snap2Ned.Triples())
	if nedTr := findTriple(retained.Triples, uxsvocab.PredicateKinematicsNED); nedTr.Confidence != 1.0 || nedTr.Context != "measured" || nedTr.Object != ([3]float64{15, -8, -4}) || !nedTr.Timestamp.Equal(t2Ned) {
		t.Fatalf("re-measured NED = %+v, want [15,-8,-4] Confidence=1 Timestamp=%v", nedTr, t2Ned)
	}
	if qTr := findTriple(retained.Triples, uxsvocab.PredicateAttitudeQuaternion); qTr.Confidence != 0.0 {
		t.Fatalf("attitude unexpectedly measured on #32: %+v", qTr)
	}

	t2Att := t2.Add(1250 * time.Millisecond)
	c225 := float32(math.Cos(math.Pi / 8))
	s225 := float32(math.Sin(math.Pi / 8))
	tracker2.IngestDatagram(encodeFrameBytes(t, 1, 1, 7, mavcodec.AttitudeQuaternion{
		Q1: c225, Q2: 0, Q3: 0, Q4: s225,
	}), peer, t2Att)
	snap2Att, _ := tracker2.Snapshot(1)
	retained = graph.ReplaceBySource(retained.Triples, snap2Att.Triples())
	if qTr := findTriple(retained.Triples, uxsvocab.PredicateAttitudeQuaternion); qTr.Confidence != 1.0 || qTr.Context != "measured" || !qTr.Timestamp.Equal(t2Att) {
		t.Fatalf("re-measured attitude = %+v, want Confidence=1 Timestamp=%v", qTr, t2Att)
	}
	if hdgTr := findTriple(retained.Triples, uxsvocab.PredicateKinematicsHeadingDeg); hdgTr.Confidence != 1.0 || angularDiffDeg(hdgTr.Object.(float64), 45.0) > 1e-2 {
		t.Fatalf("attitude yaw heading = %+v, want 45 deg", hdgTr)
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
// spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
func TestPropertyThreeLaneHistoryAgainstReferenceModel(t *testing.T) {
	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}
	reg := payloadregistry.New()
	if err := uxsvocab.RegisterPayloads(reg); err != nil {
		t.Fatalf("uxsvocab.RegisterPayloads: %v", err)
	}
	decoder := message.NewDecoder(reg)

	type refVehicle struct {
		admitted      bool
		vkey          string
		sysid         uint8
		peerAddr      netip.AddrPort
		domain        string
		armed         bool
		authority     string
		mode          string
		tier          string
		flags         uxsvocab.HealthFlags
		hasSysStatus  bool
		failsafes     int
		hasAttitude   bool
		hasLocalPos   bool
		hasGlobalPos  bool
		hasHeading    bool
		hdgDeg        float64
		latLonAlt     [3]float64
		nedXYZ        [3]float64
		lastPacketAt  time.Time
		skgObservedAt time.Time
		linkLost      bool
		rev           uint64
	}

	domains := []mavcodec.VehicleDomain{mavcodec.DomainQuadcopter, mavcodec.DomainRover, mavcodec.DomainSurfaceBoat}
	authorities := []mavcodec.ControlAuthority{
		mavcodec.AuthorityDirectCRSFOverride,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.AuthorityCompanionAutonomous,
		mavcodec.AuthorityMCUFailsafe,
	}
	modes := []mavcodec.CompanionMode{
		mavcodec.ModeDisarmed,
		mavcodec.ModeTeleopVelocity,
		mavcodec.ModeAutonomousVelocity,
		mavcodec.ModeHoldPosition,
	}
	tiers := []mavcodec.LinkTier{
		mavcodec.LinkTierSITLLocal,
		mavcodec.LinkTierDirectBench,
		mavcodec.LinkTierMeshHighRate,
		mavcodec.LinkTierMeshSupervisory,
	}

	// Slot endpoints include two simultaneous peers sharing sysid=1 (ports 40011 and 40012),
	// plus sysid=2 and sysid=3, alongside disallowed and unadmitted probe peers.
	slotSpecs := []struct {
		sysid uint8
		peer  netip.AddrPort
	}{
		{sysid: 1, peer: netip.MustParseAddrPort("127.0.0.1:40011")},
		{sysid: 1, peer: netip.MustParseAddrPort("127.0.0.1:40012")},
		{sysid: 2, peer: netip.MustParseAddrPort("127.0.0.1:40021")},
		{sysid: 3, peer: netip.MustParseAddrPort("127.0.0.1:40031")},
	}
	disallowedProbePeer := netip.MustParseAddrPort("192.168.99.9:14550")
	unadmittedAllowedPeer := netip.MustParseAddrPort("127.0.0.1:49999")
	allowedLoopback := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}

	// Boundary reach & assertion activation counters across generated histories.
	var (
		sawAdmission             int
		sawSameSysIDDualLive     int
		sawSysStatusBaseline     int
		sawQuatOverride          int
		sawHdgFallback           int
		sawHdgInvalidation       int
		sawHeartbeatEdge         int
		sawFailsafeEdge          int
		sawStatusText            int
		sawSanitizedReject       int
		sawDisallowedPeerReject  int
		sawUnadmittedPeerIgnore  int
		sawCoalescedPeriodic     int
		sawTrackerRestart        int
		sawLinkLost              int
		sawSupervisoryHold       int
		sawLinkRestored          int
		sawConcurrentRestoreEdge int
		sawSilentNoReupsert      int
	)

	newRefSlots := func() ([]*refVehicle, map[string]*refVehicle) {
		slots := make([]*refVehicle, len(slotSpecs))
		byKey := make(map[string]*refVehicle, len(slotSpecs))
		for i, sp := range slotSpecs {
			vk, err := uxsvocab.FormatVehicleKey(sp.peer, sp.sysid)
			if err != nil {
				t.Fatalf("FormatVehicleKey(%v, %d): %v", sp.peer, sp.sysid, err)
			}
			rv := &refVehicle{vkey: vk, sysid: sp.sysid, peerAddr: sp.peer}
			slots[i] = rv
			byKey[vk] = rv
		}
		return slots, byKey
	}

	for seed := uint64(1); seed <= 50; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		tracker, err := NewTrackerWithOptions("boxbotix", "bbops", 3*time.Second, 10*time.Second, allowedLoopback)
		if err != nil {
			t.Fatalf("NewTrackerWithOptions: %v", err)
		}
		slots, ref := newRefSlots()

		var publishedMu sync.Mutex
		var publishCalls atomic.Int64
		materialized := map[string]uxsvocab.VehicleSnapshot{}
		mergedTriples := map[string][]message.Triple{}
		lastObservedAt := map[string]time.Time{}

		materializedNotify := make(chan struct{}, 1)
		newPub := func() *Publisher {
			p := NewPublisher(
				DefaultEntitySubject,
				func(_ context.Context, _ string, msgs [][]byte) error {
					publishCalls.Add(1)
					publishedMu.Lock()
					for _, raw := range msgs {
						bm, uErr := decoder.Decode(raw)
						if uErr != nil {
							publishedMu.Unlock()
							t.Fatalf("seed %d: decoder.Decode: %v", seed, uErr)
						}
						snap := *bm.Payload().(*uxsvocab.VehicleSnapshot)
						parsedID, idErr := uxsvocab.ParseVehicleEntityID(snap.EntityID())
						if idErr != nil {
							publishedMu.Unlock()
							t.Fatalf("seed %d: ParseVehicleEntityID(%q): %v", seed, snap.EntityID(), idErr)
						}
						vk := parsedID.Key
						if prevTS, ok := lastObservedAt[vk]; ok && snap.ObservedAt.Before(prevTS) {
							publishedMu.Unlock()
							t.Fatalf("seed %d vkey=%s: monotonic ObservedAt regressed (%v < %v)", seed, vk, snap.ObservedAt, prevTS)
						}
						lastObservedAt[vk] = snap.ObservedAt
						materialized[vk] = snap
						rep := graph.ReplaceBySource(mergedTriples[vk], snap.Triples())
						if len(rep.Stale) != 0 {
							publishedMu.Unlock()
							t.Fatalf("seed %d vkey=%s: ReplaceBySource rejected triples as stale: %+v", seed, vk, rep.Stale)
						}
						mergedTriples[vk] = rep.Triples
					}
					publishedMu.Unlock()
					select {
					case materializedNotify <- struct{}{}:
					default:
					}
					return nil
				},
				func(keys []string) ([]SnapshotBatchItem, error) {
					return tracker.BuildUrgentBatch(keys)
				},
				func(confirmed map[string]ConfirmedRevision) ([]SnapshotBatchItem, error) {
					return tracker.BuildPeriodicBatch(confirmed)
				},
				func() { t.Errorf("seed %d: unexpected publisher error", seed) },
			)
			p.SetActiveSessionGen(tracker.ActiveSessionGen)
			return p
		}
		pub := newPub()

		drainPub := func() {
			wantObserved := make(map[string]time.Time, len(ref))
			for vk, rv := range ref {
				if !rv.admitted {
					continue
				}
				snap, ok := tracker.SnapshotByKey(vk)
				if !ok {
					t.Fatalf("seed %d: admitted vkey=%s missing from tracker", seed, vk)
				}
				if !snap.ObservedAt.Equal(rv.skgObservedAt) {
					t.Fatalf("seed %d vkey=%s: Snapshot ObservedAt = %v, want reference %v", seed, vk, snap.ObservedAt, rv.skgObservedAt)
				}
				wantObserved[vk] = rv.skgObservedAt
			}

			converged := func() bool {
				if pub.hasPending() {
					return false
				}
				publishedMu.Lock()
				defer publishedMu.Unlock()
				for vk, wantTS := range wantObserved {
					got, ok := materialized[vk]
					if !ok || !got.ObservedAt.Equal(wantTS) {
						return false
					}
				}
				return true
			}

			runCtx, runCancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				pub.Run(runCtx)
			}()

			deadline := time.NewTimer(2 * time.Second)
			defer deadline.Stop()
			poll := time.NewTicker(time.Millisecond)
			defer poll.Stop()

			for !converged() {
				select {
				case <-materializedNotify:
				case <-poll.C:
				case <-deadline.C:
					runCancel()
					<-done
					t.Fatalf("seed %d: timed out waiting for publisher to materialize %d vehicle(s)", seed, len(wantObserved))
				}
			}

			runCancel()
			<-done
		}

		now := time.Date(2026, 11, 24, 3, 0, 0, 0, time.UTC)
		for step := range 75 {
			if seed%2 == 0 && step == 35 {
				pub.NotifyPeriodic()
				drainPub()

				tracker, err = NewTrackerWithOptions("boxbotix", "bbops", 3*time.Second, 10*time.Second, allowedLoopback)
				if err != nil {
					t.Fatalf("seed %d: restart NewTrackerWithOptions: %v", seed, err)
				}
				pub = newPub()
				publishedMu.Lock()
				materialized = map[string]uxsvocab.VehicleSnapshot{}
				mergedTriples = map[string][]message.Triple{}
				lastObservedAt = map[string]time.Time{}
				publishedMu.Unlock()
				slots, ref = newRefSlots()
				now = now.Add(time.Minute)
				sawTrackerRestart++
			}

			now = now.Add(50 * time.Millisecond)
			slotIdx := rng.IntN(len(slots))
			rv := slots[slotIdx]
			sysid := rv.sysid
			peer := rv.peerAddr
			probeDisallowed := false
			probeUnadmittedNonHB := false
			if rng.IntN(12) == 0 {
				peer = disallowedProbePeer
				probeDisallowed = true
			} else if rng.IntN(12) == 0 {
				peer = unadmittedAllowedPeer
				probeUnadmittedNonHB = true
			}

			switch rng.IntN(8) {
			case 0: // #0 HEARTBEAT
				if probeUnadmittedNonHB {
					peer = rv.peerAddr
				}
				dom := domains[(slotIdx+rng.IntN(len(domains)))%len(domains)]
				armed := rng.IntN(2) == 1
				auth := authorities[rng.IntN(len(authorities))]
				mode := modes[rng.IntN(len(modes))]
				tier := tiers[rng.IntN(len(tiers))]
				flags := uxsvocab.HealthFlags{TeleopDeadmanClamped: rng.IntN(3) == 0}
				hb := makeVehicleHB(dom, armed, auth, mode, tier, flags)

				out := tracker.IngestFrame(mavcodec.Frame{SystemID: sysid, ComponentID: 1, Sequence: uint8(step), Message: hb}, peer, now)
				if probeDisallowed {
					if out.Accepted || !out.CountedError {
						t.Fatalf("seed %d step %d: disallowed peer HB not rejected: %+v", seed, step, out)
					}
					sawDisallowedPeerReject++
					continue
				}
				if !out.Accepted || out.CountedError || out.VehicleKey != rv.vkey {
					t.Fatalf("seed %d step %d: valid HB outcome=%+v, want vkey=%s", seed, step, out, rv.vkey)
				}

				domS, _ := dom.VocabString()
				authS, _ := auth.VocabString()
				modeS, _ := mode.VocabString()
				tierS, _ := tier.VocabString()
				if !rv.admitted {
					rv.admitted = true
					sawAdmission++
					if len(out.Events) != 0 || out.UrgentSKGSync {
						t.Fatalf("seed %d step %d: first HB emitted edge event: %+v", seed, step, out)
					}
				} else {
					wasLost := rv.linkLost
					changed := rv.domain != domS || rv.armed != armed || rv.authority != authS ||
						rv.mode != modeS || rv.tier != tierS || rv.flags != flags
					var wantKinds []string
					if wasLost {
						wantKinds = append(wantKinds, EventKindLinkRestored)
						sawLinkRestored++
					}
					if changed {
						wantKinds = append(wantKinds, EventKindHeartbeatEdge)
						sawHeartbeatEdge++
					}
					if wasLost && changed {
						sawConcurrentRestoreEdge++
					}
					gotKinds := make([]string, len(out.Events))
					for i := range out.Events {
						gotKinds[i] = out.Events[i].Kind
					}
					if !slices.Equal(gotKinds, wantKinds) || out.UrgentSKGSync != (len(wantKinds) > 0) {
						t.Fatalf("seed %d step %d: HB kinds=%v urgent=%v, want kinds=%v", seed, step, gotKinds, out.UrgentSKGSync, wantKinds)
					}
					if out.UrgentSKGSync {
						pub.NotifyUrgent(rv.vkey)
					}
				}
				rv.domain, rv.armed, rv.authority, rv.mode, rv.tier, rv.flags = domS, armed, authS, modeS, tierS, flags
				rv.lastPacketAt = now
				rv.skgObservedAt = now
				rv.linkLost = false
				rv.rev++
				if slots[0].admitted && !slots[0].linkLost && slots[1].admitted && !slots[1].linkLost {
					if _, ok := tracker.ActuationTarget(1); ok {
						t.Fatalf("seed %d step %d: ambiguous ActuationTarget(1) succeeded with 2 live peers", seed, step)
					}
					sawSameSysIDDualLive++
				}

			case 1: // #1 SYS_STATUS
				var nextFS uint16
				if !rv.hasSysStatus {
					nextFS = uint16(rng.IntN(6))
				} else {
					switch rng.IntN(3) {
					case 0:
						nextFS = uint16(rv.failsafes + 1)
					case 1:
						nextFS = uint16(rv.failsafes)
					default:
						if rv.failsafes > 0 {
							nextFS = uint16(rv.failsafes - 1)
						}
					}
				}
				out := tracker.IngestFrame(mavcodec.Frame{
					SystemID: sysid, ComponentID: 1, Sequence: uint8(step),
					Message: mavcodec.SysStatus{Load: 800, ErrorsCount1: nextFS},
				}, peer, now)
				if probeDisallowed {
					if out.Accepted || !out.CountedError {
						t.Fatalf("seed %d: disallowed peer SYS_STATUS accepted", seed)
					}
					sawDisallowedPeerReject++
					continue
				}
				if probeUnadmittedNonHB || !rv.admitted {
					if out.Accepted || out.CountedError {
						t.Fatalf("seed %d: unadmitted SYS_STATUS outcome=%+v", seed, out)
					}
					if probeUnadmittedNonHB {
						sawUnadmittedPeerIgnore++
					}
					continue
				}
				wasLost := rv.linkLost
				wantEdge := rv.hasSysStatus && int(nextFS) > rv.failsafes
				var wantKinds []string
				if wasLost {
					wantKinds = append(wantKinds, EventKindLinkRestored)
					sawLinkRestored++
				}
				if wantEdge {
					wantKinds = append(wantKinds, EventKindFailsafeIncrement)
					sawFailsafeEdge++
				}
				if wasLost && wantEdge {
					sawConcurrentRestoreEdge++
				}
				gotKinds := make([]string, len(out.Events))
				for i := range out.Events {
					gotKinds[i] = out.Events[i].Kind
				}
				if !slices.Equal(gotKinds, wantKinds) || out.UrgentSKGSync != (len(wantKinds) > 0) {
					t.Fatalf("seed %d step %d: SYS_STATUS kinds=%v urgent=%v, want kinds=%v", seed, step, gotKinds, out.UrgentSKGSync, wantKinds)
				}
				if !rv.hasSysStatus && nextFS > 0 {
					sawSysStatusBaseline++
				}
				if out.UrgentSKGSync {
					pub.NotifyUrgent(rv.vkey)
				}
				rv.hasSysStatus = true
				rv.failsafes = int(nextFS)
				rv.lastPacketAt = now
				rv.skgObservedAt = now
				rv.linkLost = false
				rv.rev++

			case 2: // #31 ATTITUDE_QUATERNION (valid or injected NaN/zero-norm)
				if rng.IntN(4) == 0 {
					badQ := mavcodec.AttitudeQuaternion{} // zero norm
					if rng.IntN(2) == 0 {
						badQ.Q1 = float32(math.NaN())
					}
					out := tracker.IngestFrame(mavcodec.Frame{SystemID: sysid, ComponentID: 1, Sequence: uint8(step), Message: badQ}, rv.peerAddr, now)
					if !out.CountedError || out.Accepted {
						t.Fatalf("seed %d: invalid #31 not rejected: %+v", seed, out)
					}
					if rv.admitted && tracker.IsLinkLostByKey(rv.vkey) != rv.linkLost {
						t.Fatalf("seed %d: invalid #31 mutated linkLost state", seed)
					}
					sawSanitizedReject++
					continue
				}
				yaw := float64(rng.IntN(360))
				q, wantYaw := referenceBodyXHeadingDeg(5.0, -3.0, yaw)
				out := tracker.IngestFrame(mavcodec.Frame{
					SystemID: sysid, ComponentID: 1, Sequence: uint8(step),
					Message: mavcodec.AttitudeQuaternion{Q1: float32(q[0]), Q2: float32(q[1]), Q3: float32(q[2]), Q4: float32(q[3])},
				}, peer, now)
				if probeDisallowed {
					if out.Accepted || !out.CountedError {
						t.Fatalf("seed %d: disallowed peer #31 accepted", seed)
					}
					sawDisallowedPeerReject++
					continue
				}
				if probeUnadmittedNonHB || !rv.admitted {
					if out.Accepted || out.CountedError {
						t.Fatalf("seed %d: unadmitted #31 outcome=%+v", seed, out)
					}
					if probeUnadmittedNonHB {
						sawUnadmittedPeerIgnore++
					}
					continue
				}
				wasLost := rv.linkLost
				if wasLost {
					if len(out.Events) != 1 || out.Events[0].Kind != EventKindLinkRestored || !out.UrgentSKGSync {
						t.Fatalf("seed %d: #31 link_restored mismatch: %+v", seed, out)
					}
					sawLinkRestored++
					pub.NotifyUrgent(rv.vkey)
				} else if len(out.Events) != 0 || out.UrgentSKGSync {
					t.Fatalf("seed %d: unexpected #31 edge: %+v", seed, out)
				}
				if rv.hasGlobalPos {
					sawQuatOverride++
				}
				rv.hasAttitude = true
				rv.hasHeading = true
				rv.hdgDeg = wantYaw
				rv.lastPacketAt = now
				rv.skgObservedAt = now
				rv.linkLost = false
				rv.rev++
				if out.Telemetry == nil || !out.Telemetry.HasHeading || angularDiffDeg(out.Telemetry.HdgDeg, wantYaw) > 1e-2 {
					t.Fatalf("seed %d: #31 telemetry heading = %+v, want %v", seed, out.Telemetry, wantYaw)
				}

			case 3: // #33 GLOBAL_POSITION_INT (valid or out-of-bounds)
				if rng.IntN(5) == 0 {
					out := tracker.IngestFrame(mavcodec.Frame{
						SystemID: sysid, ComponentID: 1, Sequence: uint8(step),
						Message: mavcodec.GlobalPositionInt{Lat: 900_000_001, Lon: 0, Hdg: 0},
					}, rv.peerAddr, now)
					if !out.CountedError || out.Accepted {
						t.Fatalf("seed %d: out-of-bounds #33 not rejected", seed)
					}
					if rv.admitted && tracker.IsLinkLostByKey(rv.vkey) != rv.linkLost {
						t.Fatalf("seed %d: invalid #33 mutated linkLost state", seed)
					}
					sawSanitizedReject++
					continue
				}
				hdgCdeg := uint16(rng.IntN(36000))
				if rng.IntN(4) == 0 {
					hdgCdeg = 65535
				}
				latE7 := int32(rng.IntN(1_800_000_001)) - 900_000_000
				lonE7 := int32(rng.IntN(3_600_000_001)) - 1_800_000_000
				out := tracker.IngestFrame(mavcodec.Frame{
					SystemID: sysid, ComponentID: 1, Sequence: uint8(step),
					Message: mavcodec.GlobalPositionInt{Lat: latE7, Lon: lonE7, Alt: 25000, Hdg: hdgCdeg},
				}, peer, now)
				if probeDisallowed {
					if out.Accepted || !out.CountedError {
						t.Fatalf("seed %d: disallowed peer #33 accepted", seed)
					}
					sawDisallowedPeerReject++
					continue
				}
				if probeUnadmittedNonHB || !rv.admitted {
					if out.Accepted || out.CountedError {
						t.Fatalf("seed %d: unadmitted #33 outcome=%+v", seed, out)
					}
					if probeUnadmittedNonHB {
						sawUnadmittedPeerIgnore++
					}
					continue
				}
				wasLost := rv.linkLost
				if wasLost {
					if len(out.Events) != 1 || out.Events[0].Kind != EventKindLinkRestored || !out.UrgentSKGSync {
						t.Fatalf("seed %d: #33 link_restored mismatch: %+v", seed, out)
					}
					sawLinkRestored++
					pub.NotifyUrgent(rv.vkey)
				} else if len(out.Events) != 0 || out.UrgentSKGSync {
					t.Fatalf("seed %d: unexpected #33 edge: %+v", seed, out)
				}
				rv.hasGlobalPos = true
				rv.latLonAlt = [3]float64{float64(latE7) / 1e7, float64(lonE7) / 1e7, 25.0}
				if !rv.hasAttitude {
					if hdgCdeg < 36000 {
						rv.hdgDeg = float64(hdgCdeg) / 100.0
						rv.hasHeading = true
						sawHdgFallback++
					} else {
						if rv.hasHeading {
							sawHdgInvalidation++
						}
						rv.hdgDeg = 0
						rv.hasHeading = false
					}
				}
				rv.lastPacketAt = now
				rv.skgObservedAt = now
				rv.linkLost = false
				rv.rev++
				if out.Telemetry == nil || !out.Telemetry.HasGlobalPos || out.Telemetry.HasHeading != rv.hasHeading || angularDiffDeg(out.Telemetry.HdgDeg, rv.hdgDeg) > 1e-2 {
					t.Fatalf("seed %d: #33 telemetry = %+v, want hasHeading=%v hdg=%v", seed, out.Telemetry, rv.hasHeading, rv.hdgDeg)
				}

			case 4: // #32 LOCAL_POSITION_NED
				x := float32(rng.IntN(200) - 100)
				out := tracker.IngestFrame(mavcodec.Frame{
					SystemID: sysid, ComponentID: 1, Sequence: uint8(step),
					Message: mavcodec.LocalPositionNED{X: x, Y: 5, Z: -10},
				}, peer, now)
				if probeDisallowed {
					if out.Accepted || !out.CountedError {
						t.Fatalf("seed %d: disallowed peer #32 accepted", seed)
					}
					sawDisallowedPeerReject++
					continue
				}
				if probeUnadmittedNonHB || !rv.admitted {
					if out.Accepted || out.CountedError {
						t.Fatalf("seed %d: unadmitted #32 outcome=%+v", seed, out)
					}
					if probeUnadmittedNonHB {
						sawUnadmittedPeerIgnore++
					}
					continue
				}
				wasLost := rv.linkLost
				if wasLost {
					if len(out.Events) != 1 || out.Events[0].Kind != EventKindLinkRestored || !out.UrgentSKGSync {
						t.Fatalf("seed %d: #32 link_restored mismatch: %+v", seed, out)
					}
					sawLinkRestored++
					pub.NotifyUrgent(rv.vkey)
				} else if len(out.Events) != 0 || out.UrgentSKGSync {
					t.Fatalf("seed %d: unexpected #32 edge: %+v", seed, out)
				}
				rv.hasLocalPos = true
				rv.nedXYZ = [3]float64{float64(x), 5, -10}
				rv.lastPacketAt = now
				rv.skgObservedAt = now
				rv.linkLost = false
				rv.rev++
				if out.Telemetry == nil || !out.Telemetry.HasLocalPos || out.Telemetry.NEDXYZ != rv.nedXYZ {
					t.Fatalf("seed %d: #32 telemetry = %+v, want %v", seed, out.Telemetry, rv.nedXYZ)
				}

			case 5: // #253 STATUSTEXT (event-only in steady state; restores + UrgentSKGSync if silent)
				out := tracker.IngestFrame(mavcodec.Frame{
					SystemID: sysid, ComponentID: 1, Sequence: uint8(step),
					Message: mavcodec.StatusText{Severity: 6, Text: "OK\x00"},
				}, peer, now)
				if probeDisallowed {
					if out.Accepted || !out.CountedError {
						t.Fatalf("seed %d: disallowed peer #253 accepted", seed)
					}
					sawDisallowedPeerReject++
					continue
				}
				if probeUnadmittedNonHB || !rv.admitted {
					if out.Accepted || out.CountedError {
						t.Fatalf("seed %d: unadmitted #253 outcome=%+v", seed, out)
					}
					if probeUnadmittedNonHB {
						sawUnadmittedPeerIgnore++
					}
					continue
				}
				sawStatusText++
				wasLost := rv.linkLost
				rv.lastPacketAt = now
				rv.linkLost = false
				if wasLost {
					rv.skgObservedAt = now
					rv.rev++
					if !out.UrgentSKGSync || len(out.Events) != 2 ||
						out.Events[0].Kind != EventKindLinkRestored ||
						out.Events[1].Kind != EventKindStatusText || out.Events[1].StatusText.Text != "OK" {
						t.Fatalf("seed %d: resuming #253 outcome = %+v", seed, out)
					}
					sawLinkRestored++
					sawConcurrentRestoreEdge++
					pub.NotifyUrgent(rv.vkey)
				} else {
					if out.UrgentSKGSync || len(out.Events) != 1 ||
						out.Events[0].Kind != EventKindStatusText || out.Events[0].StatusText.Text != "OK" {
						t.Fatalf("seed %d: steady-state #253 outcome = %+v, want event-only without UrgentSKGSync", seed, out)
					}
				}

			case 6: // Coalesced periodic notification burst
				burst := 1 + rng.IntN(4)
				if burst > 1 {
					sawCoalescedPeriodic++
				}
				for range burst {
					pub.NotifyPeriodic()
				}

			case 7: // Virtual-clock silence evaluation across LinkTier thresholds + silent non-re-upsert check
				advance := time.Duration(2+rng.IntN(11)) * time.Second
				now = now.Add(advance)

				var wantLost []string
				anyAdmitted := false
				for _, srv := range slots {
					if !srv.admitted {
						continue
					}
					anyAdmitted = true
					if srv.linkLost {
						continue
					}
					thresh := 3 * time.Second
					if srv.tier == uxsvocab.LinkTierMeshSupervisory {
						thresh = 10 * time.Second
					}
					elapsed := now.Sub(srv.lastPacketAt)
					if elapsed >= thresh {
						srv.linkLost = true
						wantLost = append(wantLost, srv.vkey)
					} else if srv.tier == uxsvocab.LinkTierMeshSupervisory && elapsed >= 3*time.Second {
						sawSupervisoryHold++
					}
				}
				slices.SortFunc(wantLost, func(a, b string) int {
					ra, rb := ref[a], ref[b]
					if c := int(ra.sysid) - int(rb.sysid); c != 0 {
						return c
					}
					return strings.Compare(a, b)
				})

				gotLostEvs := tracker.EvaluateSilence(now)
				gotLostKeys := make([]string, len(gotLostEvs))
				for i, ev := range gotLostEvs {
					if ev.Kind != EventKindLinkLost || ev.Timestamp != now.UnixMilli() {
						t.Fatalf("seed %d step %d: EvaluateSilence event = %+v", seed, step, ev)
					}
					gotLostKeys[i] = ev.VehicleKey
				}
				if !slices.Equal(gotLostKeys, wantLost) {
					t.Fatalf("seed %d step %d: EvaluateSilence keys = %v, want %v", seed, step, gotLostKeys, wantLost)
				}
				sawLinkLost += len(gotLostEvs)

				// Immediate re-evaluation at the same timestamp MUST NOT duplicate link_lost!
				if dup := tracker.EvaluateSilence(now); len(dup) != 0 {
					t.Fatalf("seed %d step %d: duplicate link_lost emitted: %+v", seed, step, dup)
				}
				for _, srv := range slots {
					if !srv.admitted {
						continue
					}
					if tracker.IsLinkLostByKey(srv.vkey) != srv.linkLost {
						t.Fatalf("seed %d step %d vkey=%s: IsLinkLostByKey=%v, want %v", seed, step, srv.vkey, tracker.IsLinkLostByKey(srv.vkey), srv.linkLost)
					}
					if snap, _ := tracker.SnapshotByKey(srv.vkey); !snap.ObservedAt.Equal(srv.skgObservedAt) {
						t.Fatalf("seed %d step %d vkey=%s: EvaluateSilence mutated ObservedAt (%v != %v)", seed, step, srv.vkey, snap.ObservedAt, srv.skgObservedAt)
					}
				}

				// Verify silent / unchanged sessions do not re-upsert on repeated NotifyPeriodic ticks.
				if anyAdmitted && rng.IntN(2) == 0 {
					pub.NotifyPeriodic()
					drainPub()
					beforeSilentCalls := publishCalls.Load()
					pub.NotifyPeriodic()
					drainPub()
					if afterSilentCalls := publishCalls.Load(); afterSilentCalls != beforeSilentCalls {
						t.Fatalf("seed %d step %d: silent NotifyPeriodic re-upserted (%d -> %d)", seed, step, beforeSilentCalls, afterSilentCalls)
					}
					sawSilentNoReupsert++
				}
			}
		}

		// Final periodic notify + drain Publisher worker to convergence.
		pub.NotifyPeriodic()
		drainPub()

		// Verify materialized SKG snapshots and retained ReplaceBySource triples match the reference model.
		publishedMu.Lock()
		for vk, rv := range ref {
			snap, ok := materialized[vk]
			if !rv.admitted {
				if ok {
					t.Fatalf("seed %d: unadmitted vkey=%s materialized", seed, vk)
				}
				continue
			}
			if !ok {
				t.Fatalf("seed %d: admitted vkey=%s missing from materialized SKG", seed, vk)
			}
			if snap.Domain != rv.domain || snap.Armed != rv.armed || snap.Authority != rv.authority ||
				snap.CompanionMode != rv.mode || snap.LinkTier != rv.tier || snap.Flags != rv.flags ||
				snap.Failsafes != rv.failsafes || snap.HasSysStatus != rv.hasSysStatus || snap.HasAttitude != rv.hasAttitude ||
				snap.HasLocalPos != rv.hasLocalPos || snap.HasGlobalPos != rv.hasGlobalPos ||
				snap.HasHeading != rv.hasHeading || angularDiffDeg(snap.HeadingDeg, rv.hdgDeg) > 1e-2 ||
				snap.NED != rv.nedXYZ || [3]float64{snap.Latitude, snap.Longitude, snap.Altitude} != rv.latLonAlt ||
				!snap.ObservedAt.Equal(rv.skgObservedAt) {
				t.Fatalf("seed %d vkey=%s materialized mismatch:\ngot =%+v\nwant=%+v", seed, vk, snap, *rv)
			}
			assertMergedDomain := func(pred string, wantMeasured bool) message.Triple {
				for i := range mergedTriples[vk] {
					if mergedTriples[vk][i].Predicate == pred {
						tr := mergedTriples[vk][i]
						wantConf := 0.0
						wantCtx := ""
						if wantMeasured {
							wantConf = 1.0
							wantCtx = "measured"
						}
						if tr.Confidence != wantConf || tr.Context != wantCtx {
							t.Fatalf("seed %d vkey=%s ReplaceBySource %s = %+v, want measured=%v", seed, vk, pred, tr, wantMeasured)
						}
						return tr
					}
				}
				t.Fatalf("seed %d vkey=%s: missing %s in ReplaceBySource output", seed, vk, pred)
				return message.Triple{}
			}
			assertMergedDomain(uxsvocab.PredicateHealthLoopDtUs, rv.hasSysStatus)
			assertMergedDomain(uxsvocab.PredicateHealthRTTUs, rv.hasSysStatus)
			assertMergedDomain(uxsvocab.PredicateAttitudeQuaternion, rv.hasAttitude)
			assertMergedDomain(uxsvocab.PredicateKinematicsNED, rv.hasLocalPos)
			assertMergedDomain("geo.location.latitude", rv.hasGlobalPos)
			gotHdgTr := assertMergedDomain(uxsvocab.PredicateKinematicsHeadingDeg, rv.hasHeading)
			gotHdgVal, okHdg := gotHdgTr.Object.(float64)
			if !okHdg || angularDiffDeg(gotHdgVal, rv.hdgDeg) > 1e-2 {
				t.Fatalf("seed %d vkey=%s ReplaceBySource heading value = %+v, want %v", seed, vk, gotHdgTr, rv.hdgDeg)
			}
		}
		publishedMu.Unlock()
	}

	if sawAdmission == 0 || sawSameSysIDDualLive == 0 || sawSysStatusBaseline == 0 || sawQuatOverride == 0 || sawHdgFallback == 0 || sawHdgInvalidation == 0 ||
		sawHeartbeatEdge == 0 || sawFailsafeEdge == 0 || sawStatusText == 0 ||
		sawSanitizedReject == 0 || sawDisallowedPeerReject == 0 || sawUnadmittedPeerIgnore == 0 ||
		sawCoalescedPeriodic == 0 || sawTrackerRestart == 0 ||
		sawLinkLost == 0 || sawSupervisoryHold == 0 || sawLinkRestored == 0 ||
		sawConcurrentRestoreEdge == 0 || sawSilentNoReupsert == 0 {
		t.Fatalf("insufficient property boundary reach: admit=%d dualSameSys=%d sysBaseline=%d quatOverride=%d hdgFallback=%d hdgInvalid=%d hbEdge=%d fsEdge=%d st=%d reject=%d disallowed=%d unadmittedIgnore=%d coalesced=%d restart=%d lost=%d supHold=%d restored=%d concurrent=%d silentSkip=%d",
			sawAdmission, sawSameSysIDDualLive, sawSysStatusBaseline, sawQuatOverride, sawHdgFallback, sawHdgInvalidation,
			sawHeartbeatEdge, sawFailsafeEdge, sawStatusText, sawSanitizedReject, sawDisallowedPeerReject, sawUnadmittedPeerIgnore,
			sawCoalescedPeriodic, sawTrackerRestart, sawLinkLost, sawSupervisoryHold, sawLinkRestored, sawConcurrentRestoreEdge, sawSilentNoReupsert)
	}
}

func angularDiffDeg(a, b float64) float64 {
	d := math.Mod(math.Abs(a-b), 360.0)
	if d > 180.0 {
		return 360.0 - d
	}
	return d
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func FuzzTrackerIngestDatagram(f *testing.F) {
	hb := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{},
	)
	seedMsgs := []mavcodec.Message{
		hb,
		mavcodec.Heartbeat{Type: 6, Autopilot: 8},
		mavcodec.SysStatus{Load: 500, ErrorsCount1: 1},
		mavcodec.AttitudeQuaternion{Q1: 1},
		mavcodec.AttitudeQuaternion{Q1: float32(math.NaN())},
		mavcodec.LocalPositionNED{X: 1, Y: 2, Z: -3},
		mavcodec.GlobalPositionInt{Lat: 377749000, Lon: -1224194000, Alt: 10000, Hdg: 18000},
		mavcodec.GlobalPositionInt{Lat: 900_000_001, Lon: 0, Hdg: 0},
		mavcodec.StatusText{Severity: 4, Text: "FUZZ_SEED"},
	}
	for i, m := range seedMsgs {
		raw, err := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    uint8(i),
			SystemID:    1,
			ComponentID: 1,
			Message:     m,
		})
		if err == nil {
			f.Add(raw)
		}
	}
	f.Add([]byte{0xFE, 0x09, 0x00, 0x01, 0x01, 0x00, 0, 0, 0, 0, 2, 0, 0x81, 4, 3, 0x11, 0x22})
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, datagram []byte) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		peer := netip.MustParseAddrPort("127.0.0.1:14555")
		t0 := time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC)

		// First feed on an empty tracker, then admit sysid=1 and feed the same datagram again
		// so fuzzing reaches both pre-admission and post-admission paths!
		outPre := tracker.IngestDatagram(datagram, peer, t0)
		if outPre.Accepted && outPre.CountedError {
			t.Fatalf("mutually exclusive Accepted && CountedError on pre-admission: %+v", outPre)
		}

		admitRaw, err := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence: 0, SystemID: 1, ComponentID: 1, Message: hb,
		})
		if err != nil {
			t.Fatalf("EncodeFrame seed HB: %v", err)
		}
		tracker.IngestDatagram(admitRaw, peer, t0)
		before, _ := tracker.Snapshot(1)

		outPost := tracker.IngestDatagram(datagram, peer, t0.Add(time.Second))
		if outPost.Accepted && outPost.CountedError {
			t.Fatalf("mutually exclusive Accepted && CountedError on post-admission: %+v", outPost)
		}
		after, ok := tracker.Snapshot(1)
		if !ok {
			t.Fatal("admitted sysid=1 disappeared")
		}
		//Note: steady-state #253 STATUSTEXT is accepted without mutating Snapshot(1), whereas rejected datagrams MUST NOT mutate Snapshot(1).
		if !outPost.Accepted && after != before {
			t.Fatalf("rejected datagram mutated sysid=1 snapshot:\nbefore=%+v\nafter =%+v", before, after)
		}
		if err := after.Validate(); err != nil {
			t.Fatalf("admitted snapshot violated Validate() after arbitrary datagram: %v", err)
		}
		if triples := after.Triples(); len(triples) != 26 {
			t.Fatalf("Triples() count = %d, want 26", len(triples))
		}

		// Silence evaluation after arbitrary input must preserve the 26-predicate invariant and frozen ObservedAt.
		_ = tracker.EvaluateSilence(t0.Add(20 * time.Second))
		silentSnap, _ := tracker.Snapshot(1)
		if silentSnap != after {
			t.Fatalf("EvaluateSilence mutated VehicleSnapshot:\nbefore=%+v\nafter =%+v", after, silentSnap)
		}
	})
}

// spec: mavlink-ingest / Constant-predicate Graphable vehicle snapshot payload
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerPositionOnlyPacketsFreezeHeartbeatTripleTimestamps(t *testing.T) {
	tracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:45210")
	t0 := time.Date(2026, 11, 25, 19, 0, 0, 0, time.UTC)

	hb := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierMeshHighRate,
		uxsvocab.HealthFlags{
			ClockSyncLocked:       true,
			CRSFLinkHealthy:       true,
			CompanionTrunkHealthy: true,
		},
	)
	if out := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 1, hb), peer, t0); !out.Accepted {
		t.Fatalf("initial HEARTBEAT rejected: %+v", out)
	}

	snap0, _ := tracker.Snapshot(1)
	storedTriples := snap0.Triples()

	heartbeatPredicates := []string{
		uxsvocab.PredicateDomainKind,
		uxsvocab.PredicateAuthorityState,
		uxsvocab.PredicateModeCompanion,
		uxsvocab.PredicateLinkTier,
		uxsvocab.PredicateHealthArmed,
		uxsvocab.PredicateHealthFlags,
	}

	// Feed 1 Hz #32 LOCAL_POSITION_NED for 6 seconds (plus #1 SYS_STATUS at T+5s) with zero heartbeats.
	for sec := 1; sec <= 6; sec++ {
		sampleTS := t0.Add(time.Duration(sec) * time.Second)
		posOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, uint8(1+sec), mavcodec.LocalPositionNED{
			X: float32(sec * 2), Y: -1.5, Z: -12.0, Vx: 2.0,
		}), peer, sampleTS)
		if !posOut.Accepted {
			t.Fatalf("LOCAL_POSITION_NED at +%ds rejected: %+v", sec, posOut)
		}
		if sec == 5 {
			sysOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 50, mavcodec.SysStatus{
				Load: 1100, ErrorsComm: 0, ErrorsCount1: 0, ErrorsCount2: 1400, ErrorsCount3: 390,
			}), peer, sampleTS)
			if !sysOut.Accepted {
				t.Fatalf("SYS_STATUS at +5s rejected: %+v", sysOut)
			}
		}

		snap, _ := tracker.Snapshot(1)
		rep := graph.ReplaceBySource(storedTriples, snap.Triples())
		if len(rep.Stale) != 0 {
			t.Fatalf("ReplaceBySource at +%ds rejected stale triples: %+v", sec, rep.Stale)
		}
		storedTriples = rep.Triples

		byPred := make(map[string]message.Triple, len(storedTriples))
		for _, tr := range storedTriples {
			byPred[tr.Predicate] = tr
		}
		for _, pred := range heartbeatPredicates {
			if !byPred[pred].Timestamp.Equal(t0) {
				t.Fatalf("after +%ds without HEARTBEAT, %s Timestamp = %v, want frozen %v",
					sec, pred, byPred[pred].Timestamp, t0)
			}
		}
		if !byPred[uxsvocab.PredicateKinematicsNED].Timestamp.Equal(sampleTS) {
			t.Fatalf("after +%ds, uxs.kinematics.ned Timestamp = %v, want %v",
				sec, byPred[uxsvocab.PredicateKinematicsNED].Timestamp, sampleTS)
		}
	}

	// Delivering a new #0 HEARTBEAT at T+7s advances all heartbeat safety predicates to T+7s.
	t7 := t0.Add(7 * time.Second)
	if out := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 60, hb), peer, t7); !out.Accepted {
		t.Fatalf("recovery HEARTBEAT at +7s rejected: %+v", out)
	}
	snap7, _ := tracker.Snapshot(1)
	rep7 := graph.ReplaceBySource(storedTriples, snap7.Triples())
	if len(rep7.Stale) != 0 {
		t.Fatalf("ReplaceBySource at +7s rejected stale triples: %+v", rep7.Stale)
	}
	storedTriples = rep7.Triples
	byPred7 := make(map[string]message.Triple, len(storedTriples))
	for _, tr := range storedTriples {
		byPred7[tr.Predicate] = tr
	}
	for _, pred := range heartbeatPredicates {
		if !byPred7[pred].Timestamp.Equal(t7) {
			t.Fatalf("after +7s HEARTBEAT, %s Timestamp = %v, want %v", pred, byPred7[pred].Timestamp, t7)
		}
	}
}

// spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestTrackerPeerPinningAndCommandAck(t *testing.T) {
	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}

	// Verify resolveConfig default loopback allowed_peers vs explicit CIDR/IP parsing.
	defaultCfg, err := resolveConfig(json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("resolveConfig default: %v", err)
	}
	if len(defaultCfg.allowedPeers) != 2 {
		t.Fatalf("default loopback allowedPeers = %v, want [127.0.0.0/8 ::1/128]", defaultCfg.allowedPeers)
	}
	if _, err := resolveConfig(json.RawMessage(`{"ports":{"inputs":[{"name":"mavlink_udp","external":true,"config":{"kind":"network","protocol":"udp","host":"0.0.0.0","port":14550}}]}}`)); err == nil {
		t.Fatal("resolveConfig 0.0.0.0 without allowed_peers succeeded, want fail-closed error")
	}
	customCfg, err := resolveConfig(json.RawMessage(`{"allowed_peers":["127.0.0.1","10.42.0.0/16","::1"]}`))
	if err != nil {
		t.Fatalf("resolveConfig custom allowed_peers: %v", err)
	}
	if len(customCfg.allowedPeers) != 3 {
		t.Fatalf("custom allowedPeers = %v, want 3 entries", customCfg.allowedPeers)
	}
	for _, badJSON := range []string{
		`{"allowed_peers":[""]}`,
		`{"allowed_peers":["not-a-cidr"]}`,
	} {
		if _, badErr := resolveConfig(json.RawMessage(badJSON)); badErr == nil {
			t.Fatalf("resolveConfig(%s) succeeded, want error", badJSON)
		}
	}

	tracker, err := NewTrackerWithOptions(
		"boxbotix",
		"bbops",
		3*time.Second,
		10*time.Second,
		customCfg.allowedPeers,
	)
	if err != nil {
		t.Fatalf("NewTrackerWithOptions: %v", err)
	}

	t0 := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)
	peerPinned := netip.MustParseAddrPort("127.0.0.1:41001")
	peerPinnedV6Mapped := netip.MustParseAddrPort("[::ffff:127.0.0.1]:41001")
	peerSpoofAllowed := netip.MustParseAddrPort("10.42.1.9:55555")
	peerDisallowed := netip.MustParseAddrPort("192.168.1.77:14550")
	peerRotated := netip.MustParseAddrPort("10.42.2.10:41002")

	hbTeleop := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)

	// Disallowed peer outside allowed_peers is rejected on admission.
	disallowedOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 1, hbTeleop), peerDisallowed, t0)
	if disallowedOut.Accepted || !disallowedOut.CountedError {
		t.Fatalf("disallowed peer admission outcome = %+v, want CountedError=true", disallowedOut)
	}
	if _, ok := tracker.ActuationTarget(1); ok {
		t.Fatal("disallowed peer must not admit sysid=1")
	}

	// #77 COMMAND_ACK before admission is ignored without accepting or counting an error.
	preAdmitAck := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 2, mavcodec.CommandAck{
		Command: mavcodec.MAVCmdComponentArmDisarm,
		Result:  mavcodec.MAVResultAccepted,
	}), peerPinned, t0)
	if preAdmitAck.Accepted || preAdmitAck.CountedError || preAdmitAck.CommandAck != nil {
		t.Fatalf("pre-admission COMMAND_ACK outcome = %+v, want ignored", preAdmitAck)
	}

	// Admit sysid=1 from peerPinned (via IPv4-mapped IPv6 to verify canonical normalization),
	// then measure attitude on peerPinned so peer rotation after link loss proves attitude invalidation.
	admitOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 3, hbTeleop), peerPinnedV6Mapped, t0)
	if !admitOut.Accepted || admitOut.CountedError {
		t.Fatalf("admission outcome = %+v, want Accepted", admitOut)
	}
	initAttOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 4, mavcodec.AttitudeQuaternion{
		Q1: 0.7071068, Q2: 0, Q3: 0, Q4: 0.7071068, Rollspeed: 0.1, Pitchspeed: -0.2, Yawspeed: 0.3,
	}), peerPinnedV6Mapped, t0.Add(100*time.Millisecond))
	if !initAttOut.Accepted || initAttOut.CountedError || initAttOut.Telemetry == nil || !initAttOut.Telemetry.HasAttitude {
		t.Fatalf("initial peer #31 ATTITUDE_QUATERNION outcome = %+v, want Accepted + HasAttitude", initAttOut)
	}
	target, ok := tracker.ActuationTarget(1)
	if !ok || target.PeerAddr != peerPinned || !target.Armed || !target.HasAttitude || target.Authority != uxsvocab.AuthorityCompanionTeleop || target.LinkLost {
		t.Fatalf("ActuationTarget(1) = (%+v, %v), want pinned %v armed HasAttitude=true companion-teleop", target, ok, peerPinned)
	}

	keyPinned, err := uxsvocab.FormatVehicleKey(peerPinned, 1)
	if err != nil {
		t.Fatalf("FormatVehicleKey(peerPinned): %v", err)
	}
	keyRotated, err := uxsvocab.FormatVehicleKey(peerRotated, 1)
	if err != nil {
		t.Fatalf("FormatVehicleKey(peerRotated): %v", err)
	}
	snapBeforeSpoof, _ := tracker.SnapshotByKey(keyPinned)

	// Disallowed peers are rejected with CountedError=true across all message types, while
	// non-HEARTBEAT packets from an unadmitted allowed peer are ignored without mutating peerPinned!
	disallowedMsgs := []mavcodec.Message{
		makeVehicleHB(mavcodec.DomainRover, false, mavcodec.AuthorityMCUFailsafe, mavcodec.ModeDisarmed, mavcodec.LinkTierMeshSupervisory, uxsvocab.HealthFlags{}),
		mavcodec.SysStatus{Load: 999, ErrorsCount1: 5},
		mavcodec.AttitudeQuaternion{Q1: 1},
		mavcodec.LocalPositionNED{X: 99},
		mavcodec.GlobalPositionInt{Lat: 100, Lon: 200, Hdg: 9000},
		mavcodec.CommandAck{Command: mavcodec.MAVCmdComponentArmDisarm, Result: mavcodec.MAVResultDenied},
		mavcodec.StatusText{Severity: 1, Text: "SPOOF"},
	}
	for i, msg := range disallowedMsgs {
		out := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, uint8(10+i), msg), peerDisallowed, t0.Add(2*time.Second))
		if out.Accepted || !out.CountedError || out.CommandAck != nil || len(out.Events) != 0 || out.Telemetry != nil {
			t.Fatalf("disallowed message %d (%T) while live = %+v, want rejected CountedError", i, msg, out)
		}
	}
	for i, msg := range disallowedMsgs[1:] {
		out := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, uint8(20+i), msg), peerSpoofAllowed, t0.Add(2*time.Second))
		if out.Accepted || out.CountedError || out.CommandAck != nil || len(out.Events) != 0 || out.Telemetry != nil {
			t.Fatalf("unadmitted allowed non-HB %d (%T) = %+v, want ignored", i, msg, out)
		}
	}
	snapAfterSpoof, _ := tracker.SnapshotByKey(keyPinned)
	if snapAfterSpoof != snapBeforeSpoof {
		t.Fatalf("rejected packets mutated snapshot:\nbefore=%+v\nafter =%+v", snapBeforeSpoof, snapAfterSpoof)
	}
	if gotPeer, _ := tracker.PeerAddr(1); gotPeer != peerPinned {
		t.Fatalf("PeerAddr(1) after spoof = %v, want %v", gotPeer, peerPinned)
	}

	// Because rejected packets at t0+2s did NOT refresh freshness, silence evaluation at t0+3.1s marks keyPinned link_lost!
	lostEvs := tracker.EvaluateSilence(t0.Add(3100 * time.Millisecond))
	if len(lostEvs) != 1 || lostEvs[0].SysID != 1 || lostEvs[0].VehicleKey != keyPinned || lostEvs[0].Kind != EventKindLinkLost {
		t.Fatalf("EvaluateSilence after spoof = %+v, want link_lost on %s", lostEvs, keyPinned)
	}
	if targetLost, ok := tracker.ActuationTarget(1); !ok || !targetLost.LinkLost {
		t.Fatalf("ActuationTarget(1) after silence = (%+v, %v), want LinkLost=true", targetLost, ok)
	}

	// Non-HEARTBEAT frame (#32) from unadmitted peerRotated is ignored, and disallowed peer HEARTBEAT fails with CountedError!
	rotNonHB := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 30, mavcodec.LocalPositionNED{X: 5}), peerRotated, t0.Add(3500*time.Millisecond))
	if rotNonHB.Accepted || rotNonHB.CountedError {
		t.Fatalf("non-HEARTBEAT from unadmitted peerRotated = %+v, want ignored", rotNonHB)
	}
	rotDisallowedHB := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 31, hbTeleop), peerDisallowed, t0.Add(3600*time.Millisecond))
	if rotDisallowedHB.Accepted || !rotDisallowedHB.CountedError {
		t.Fatalf("disallowed peer HEARTBEAT after link_lost = %+v, want rejected", rotDisallowedHB)
	}

	// Valid 0xB1 #0 HEARTBEAT from allowed peerRotated admits (peerRotated, 1) as an independent session (keyRotated)
	// starting with HasAttitude=false, leaves (peerPinned, 1) untouched in linkLost, and makes bare ActuationTarget(1) fail closed!
	rebindOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 32, hbTeleop), peerRotated, t0.Add(4*time.Second))
	if !rebindOut.Accepted || rebindOut.CountedError || rebindOut.VehicleKey != keyRotated || len(rebindOut.Events) != 0 {
		t.Fatalf("second allowed peer admission = %+v, want Accepted on %s without link_restored", rebindOut, keyRotated)
	}
	if _, ok := tracker.PeerAddr(1); ok {
		t.Fatal("ambiguous PeerAddr(1) succeeded when two sessions share sysid=1")
	}
	if _, ok := tracker.ActuationTarget(1); ok {
		t.Fatal("ambiguous ActuationTarget(1) succeeded when two sessions share sysid=1")
	}
	pinnedStillLost, ok := tracker.ActuationTargetByKey(keyPinned)
	if !ok || !pinnedStillLost.LinkLost || pinnedStillLost.PeerAddr != peerPinned || !pinnedStillLost.HasAttitude {
		t.Fatalf("ActuationTargetByKey(keyPinned) = (%+v, %v), want untouched LinkLost=true on %v", pinnedStillLost, ok, peerPinned)
	}
	reboundTarget, ok := tracker.ActuationTargetByKey(keyRotated)
	if !ok || reboundTarget.PeerAddr != peerRotated || reboundTarget.HasAttitude || reboundTarget.LinkLost {
		t.Fatalf("ActuationTargetByKey(keyRotated) = (%+v, %v), want PeerAddr=%v HasAttitude=false", reboundTarget, ok, peerRotated)
	}
	reboundSnap, ok := tracker.SnapshotByKey(keyRotated)
	if !ok || reboundSnap.HasAttitude || reboundSnap.Quaternion != [4]float64{} || reboundSnap.BodyRates != [3]float64{} {
		t.Fatalf("SnapshotByKey(keyRotated) = (%+v, %v), want unmeasured attitude (HasAttitude=false, zero quat/rates)", reboundSnap, ok)
	}

	// Telemetry frames from keyRotated before its own #31 report HasAttitude=false with zero quat/rates.
	rotPosOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 33, mavcodec.LocalPositionNED{X: 1.5, Y: -0.5, Z: -2.0}), peerRotated, t0.Add(4100*time.Millisecond))
	if !rotPosOut.Accepted || rotPosOut.Telemetry == nil || rotPosOut.Telemetry.HasAttitude ||
		rotPosOut.Telemetry.QuatWXYZ != [4]float64{} || rotPosOut.Telemetry.BodyRates != [3]float64{} {
		t.Fatalf("keyRotated pre-#31 telemetry = %+v, want HasAttitude=false and zero attitude", rotPosOut.Telemetry)
	}

	// keyRotated's first valid #31 ATTITUDE_QUATERNION establishes measured attitude on keyRotated.
	rotAttOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 34, mavcodec.AttitudeQuaternion{
		Q1: 1, Q2: 0, Q3: 0, Q4: 0,
	}), peerRotated, t0.Add(4150*time.Millisecond))
	if !rotAttOut.Accepted || rotAttOut.CountedError || rotAttOut.Telemetry == nil || !rotAttOut.Telemetry.HasAttitude ||
		rotAttOut.Telemetry.QuatWXYZ != [4]float64{1, 0, 0, 0} {
		t.Fatalf("keyRotated first #31 outcome = %+v, want Accepted + HasAttitude=true + identity quat", rotAttOut)
	}
	rotAttTarget, ok := tracker.ActuationTargetByKey(keyRotated)
	if !ok || !rotAttTarget.HasAttitude || rotAttTarget.PeerAddr != peerRotated {
		t.Fatalf("ActuationTargetByKey(keyRotated) after #31 = (%+v, %v), want HasAttitude=true on %v", rotAttTarget, ok, peerRotated)
	}
	rotAttSnap, ok := tracker.SnapshotByKey(keyRotated)
	if !ok || !rotAttSnap.HasAttitude || rotAttSnap.Quaternion != [4]float64{1, 0, 0, 0} {
		t.Fatalf("SnapshotByKey(keyRotated) after #31 = (%+v, %v), want HasAttitude=true + identity quat", rotAttSnap, ok)
	}

	// #77 COMMAND_ACK from keyRotated is accepted and surfaced on IngestOutcome with keyRotated.
	ackOut := tracker.IngestDatagram(encodeFrameBytes(t, 1, 1, 35, mavcodec.CommandAck{
		Command:      mavcodec.MAVCmdComponentArmDisarm,
		Result:       mavcodec.MAVResultAccepted,
		TargetSystem: mavcodec.GCSSystemID,
	}), peerRotated, t0.Add(4200*time.Millisecond))
	if !ackOut.Accepted || ackOut.CountedError || ackOut.VehicleKey != keyRotated || ackOut.CommandAck == nil ||
		ackOut.CommandAck.Command != mavcodec.MAVCmdComponentArmDisarm ||
		ackOut.CommandAck.Result != mavcodec.MAVResultAccepted {
		t.Fatalf("COMMAND_ACK from keyRotated = %+v, want CommandAck(400, Accepted)", ackOut)
	}
}

// spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
func TestComponentActuationCallbacksAndSendFrame(t *testing.T) {
	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}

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
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded NATS server not ready")
	}

	nc, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithMaxReconnects(0))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := nc.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = nc.Close(context.Background()) })

	udpPort := allocateLoopbackUDPPort(t)
	rawCfg, err := json.Marshal(map[string]any{
		"skg_hz":          4,
		"link_timeout_ms": 250,
		"ports": map[string]any{
			"inputs": []map[string]any{
				{
					"name":     "mavlink_udp",
					"external": true,
					"config": map[string]any{
						"kind":     "network",
						"protocol": "udp",
						"host":     "127.0.0.1",
						"port":     udpPort,
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Marshal config: %v", err)
	}

	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: nc,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}

	// SendFrame before Start returns an error cleanly.
	if err := comp.SendFrame(mavcodec.Frame{
		SystemID:    mavcodec.GCSSystemID,
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message:     mavcodec.Heartbeat{Type: mavcodec.MAVTypeGCS, SystemStatus: mavcodec.MAVStateActive},
	}, netip.MustParseAddrPort("127.0.0.1:45550")); err == nil {
		t.Fatal("SendFrame before Start succeeded, want error")
	}

	evCh := make(chan TransitionEvent, 8)
	ackCh := make(chan mavcodec.CommandAck, 4)
	comp.SetActuationCallbacks(
		func(ev TransitionEvent) { evCh <- ev },
		func(sysid uint8, ack mavcodec.CommandAck, _ time.Time) {
			if sysid == 1 {
				ackCh <- ack
			}
		},
	)

	if err := comp.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := comp.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = comp.Stop(stopCtx)
	})

	simConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("simConn ListenUDP: %v", err)
	}
	t.Cleanup(func() { _ = simConn.Close() })

	bound := comp.BoundAddr()
	hbInit := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	if _, err := simConn.WriteToUDPAddrPort(encodeFrameBytes(t, 1, 1, 1, hbInit), bound); err != nil {
		t.Fatalf("WriteToUDPAddrPort admission HB: %v", err)
	}

	var target ActuationTarget
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if tgt, ok := comp.ActuationTarget(1); ok {
			target = tgt
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !target.PeerAddr.IsValid() {
		t.Fatal("timed out waiting for sysid=1 admission")
	}

	// Send outbound #76 COMMAND_LONG via SendFrame and verify simConn receives exact wire frame.
	if err := comp.SendFrame(mavcodec.Frame{
		Sequence:    9,
		SystemID:    mavcodec.GCSSystemID,
		ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.CommandLong{
			TargetSystem:    1,
			TargetComponent: mavcodec.CompIDAutopilot1,
			Command:         mavcodec.MAVCmdComponentArmDisarm,
			Param1:          1,
		},
	}, target.PeerAddr); err != nil {
		t.Fatalf("SendFrame(#76): %v", err)
	}

	_ = simConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 512)
	n, _, err := simConn.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatalf("simConn ReadFromUDPAddrPort: %v", err)
	}
	rxFrame, err := mavcodec.DecodeFrame(buf[:n])
	if err != nil {
		t.Fatalf("DecodeFrame outbound #76: %v", err)
	}
	cmdLong, ok := rxFrame.Message.(mavcodec.CommandLong)
	if !ok || rxFrame.SystemID != mavcodec.GCSSystemID || rxFrame.ComponentID != mavcodec.CompIDMissionPlanner ||
		cmdLong.Command != mavcodec.MAVCmdComponentArmDisarm || cmdLong.TargetSystem != 1 || cmdLong.Param1 != 1 {
		t.Fatalf("decoded outbound #76 = (%+v, %+v)", rxFrame, cmdLong)
	}

	// Reply with #77 COMMAND_ACK + a preempting #0 HEARTBEAT and verify callbacks fire synchronously.
	if _, err := simConn.WriteToUDPAddrPort(encodeFrameBytes(t, 1, 1, 2, mavcodec.CommandAck{
		Command: mavcodec.MAVCmdComponentArmDisarm,
		Result:  mavcodec.MAVResultAccepted,
	}), bound); err != nil {
		t.Fatalf("WriteToUDPAddrPort #77: %v", err)
	}
	hbOverride := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityDirectCRSFOverride,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	if _, err := simConn.WriteToUDPAddrPort(encodeFrameBytes(t, 1, 1, 3, hbOverride), bound); err != nil {
		t.Fatalf("WriteToUDPAddrPort override HB: %v", err)
	}

	select {
	case gotAck := <-ackCh:
		if gotAck.Command != mavcodec.MAVCmdComponentArmDisarm || gotAck.Result != mavcodec.MAVResultAccepted {
			t.Fatalf("onAck callback = %+v, want (400, Accepted)", gotAck)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onAck callback")
	}

	select {
	case gotEv := <-evCh:
		if gotEv.Kind != EventKindHeartbeatEdge || gotEv.Authority != uxsvocab.AuthorityDirectCRSFOverride {
			t.Fatalf("onEvent callback = %+v, want heartbeat_edge -> direct-crsf-override", gotEv)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onEvent heartbeat_edge callback")
	}

	// Wait past link_timeout_ms (250ms) and verify link_lost also invokes onEvent!
	select {
	case lostEv := <-evCh:
		if lostEv.Kind != EventKindLinkLost || lostEv.SysID != 1 {
			t.Fatalf("onEvent silence callback = %+v, want link_lost on sysid=1", lostEv)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onEvent link_lost callback")
	}
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
func TestTrackerDuplicateCommandAckSuppressionAndAuthorityEpoch(t *testing.T) {
	tracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:24551")
	t0 := time.Date(2026, 11, 27, 16, 0, 0, 0, time.UTC)

	hbAdmit := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	out0 := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    1,
		Message:     hbAdmit,
	}, peer, t0)
	if len(out0.Events) != 0 {
		t.Fatalf("admission Events = %+v, want none", out0.Events)
	}
	if tg, ok := tracker.ActuationTarget(1); !ok || tg.AuthorityEpoch != 1 {
		t.Fatalf("ActuationTarget after admission = (%+v, %v), want AuthorityEpoch=1", tg, ok)
	}

	// First #77 COMMAND_ACK at Sequence=42 is emitted with CommandAckSeq=42.
	ackMsg := mavcodec.CommandAck{
		Command: mavcodec.MAVCmdComponentArmDisarm,
		Result:  mavcodec.MAVResultAccepted,
	}
	outAck1 := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    42,
		Message:     ackMsg,
	}, peer, t0.Add(10*time.Millisecond))
	if outAck1.CommandAck == nil || outAck1.CommandAckSeq != 42 || *outAck1.CommandAck != ackMsg {
		t.Fatalf("first COMMAND_ACK outcome = %+v, want CommandAckSeq=42 Accepted", outAck1)
	}

	// Exact duplicate delivery of Sequence=42 MUST be suppressed (CommandAck == nil, not counted as error).
	outAckDup := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    42,
		Message:     ackMsg,
	}, peer, t0.Add(20*time.Millisecond))
	if !outAckDup.Accepted || outAckDup.CountedError || outAckDup.CommandAck != nil {
		t.Fatalf("duplicate COMMAND_ACK outcome = %+v, want Accepted=true CommandAck=nil", outAckDup)
	}

	// Distinct Sequence=43 with the same payload IS delivered.
	outAck2 := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    43,
		Message:     ackMsg,
	}, peer, t0.Add(30*time.Millisecond))
	if outAck2.CommandAck == nil || outAck2.CommandAckSeq != 43 {
		t.Fatalf("distinct Sequence=43 COMMAND_ACK outcome = %+v, want CommandAckSeq=43", outAck2)
	}

	// After 256 intervening accepted frames (uint8 sequence wraparound), Sequence=42 IS delivered again.
	for i := 0; i < 256; i++ {
		tracker.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Sequence:    uint8(44 + i),
			Message:     mavcodec.LocalPositionNED{X: 1},
		}, peer, t0.Add(time.Duration(40+i)*time.Millisecond))
	}
	outAckWrapped := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    42,
		Message:     ackMsg,
	}, peer, t0.Add(400*time.Millisecond))
	if outAckWrapped.CommandAck == nil || outAckWrapped.CommandAckSeq != 42 {
		t.Fatalf("wrapped Sequence=42 COMMAND_ACK after 256 packets = %+v, want delivered", outAckWrapped)
	}

	// Authority transition P2 -> P1 increments AuthorityEpoch (1 -> 2), P1 -> P2 increments (2 -> 3),
	// link_lost increments (3 -> 4), and link_restored increments (4 -> 5) while resetting ACK dedup slots!
	hbOverride := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityDirectCRSFOverride,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	outOv := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    50,
		Message:     hbOverride,
	}, peer, t0.Add(500*time.Millisecond))
	if len(outOv.Events) != 1 || outOv.Events[0].AuthorityEpoch != 2 {
		t.Fatalf("override AuthorityEpoch = %+v, want 2", outOv.Events)
	}

	outRec := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    51,
		Message:     hbAdmit,
	}, peer, t0.Add(550*time.Millisecond))
	if len(outRec.Events) != 1 || outRec.Events[0].AuthorityEpoch != 3 {
		t.Fatalf("recovery AuthorityEpoch = %+v, want 3", outRec.Events)
	}

	lostEvs := tracker.EvaluateSilence(t0.Add(5 * time.Second))
	if len(lostEvs) != 1 || lostEvs[0].AuthorityEpoch != 4 {
		t.Fatalf("link_lost AuthorityEpoch = %+v, want 4", lostEvs)
	}

	// Re-admit after link_lost: AuthorityEpoch advances to 5, and Sequence=42 is accepted cleanly on the new link session.
	outRestored := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    1,
		Message:     hbAdmit,
	}, peer, t0.Add(6*time.Second))
	if len(outRestored.Events) == 0 || outRestored.Events[0].AuthorityEpoch != 5 {
		t.Fatalf("link_restored AuthorityEpoch = %+v, want 5", outRestored.Events)
	}
	outPostRestoreAck := tracker.IngestFrame(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    42,
		Message:     ackMsg,
	}, peer, t0.Add(6100*time.Millisecond))
	if outPostRestoreAck.CommandAck == nil {
		t.Fatal("expected Sequence=42 COMMAND_ACK to be delivered after link_lost/link_restored reset")
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerIgnoresStaleAndDuplicateHeartbeatsForStateAndFreshness(t *testing.T) {
	tracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:45210")
	t0 := time.Date(2026, 11, 27, 21, 0, 0, 0, time.UTC)
	monoBase := time.Now()

	hbArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbDisarmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		false,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeDisarmed,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)

	// 1. Admit armed vehicle at seq=10, monoBase + 100ms.
	outAdmit := tracker.IngestFrameWithClock(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    10,
		Message:     hbArmed,
	}, peer, t0, monoBase.Add(100*time.Millisecond))
	if !outAdmit.Accepted || len(outAdmit.Events) != 0 {
		t.Fatalf("admit outcome = %+v, want Accepted with 0 birth events", outAdmit)
	}
	baseTarget, ok := tracker.ActuationTarget(1)
	if !ok || !baseTarget.Armed || baseTarget.HeartbeatSeq != 1 || baseTarget.HeartbeatOrder == 0 {
		t.Fatalf("base target = %+v (ok=%v), want Armed=true HeartbeatSeq=1 HeartbeatOrder>0", baseTarget, ok)
	}

	// 2. Older monotonic sample (monoBase + 50ms < monoBase + 100ms) carrying disarmed seq=11 MUST NOT overwrite state or freshness.
	outOldMono := tracker.IngestFrameWithClock(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    11,
		Message:     hbDisarmed,
	}, peer, t0.Add(-50*time.Millisecond), monoBase.Add(50*time.Millisecond))
	if !outOldMono.Accepted || len(outOldMono.Events) != 0 || outOldMono.UrgentSKGSync {
		t.Fatalf("older monotonic heartbeat outcome = %+v, want Accepted=true with zero state/event mutation", outOldMono)
	}
	if got, _ := tracker.ActuationTarget(1); !got.Armed || got.HeartbeatSeq != baseTarget.HeartbeatSeq || got.HeartbeatOrder != baseTarget.HeartbeatOrder || got.ObservationRev != baseTarget.ObservationRev {
		t.Fatalf("target mutated on older monotonic heartbeat: got %+v, want %+v", got, baseTarget)
	}

	// 3. Duplicate seq=10 and out-of-order older seq=9 arriving at newer monotonic timestamps MUST NOT overwrite armed state or advance HeartbeatSeq/HeartbeatOrder.
	for i, staleSeq := range []uint8{10, 9} {
		outStale := tracker.IngestFrameWithClock(mavcodec.Frame{
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Sequence:    staleSeq,
			Message:     hbDisarmed,
		}, peer, t0.Add(time.Duration(i+1)*10*time.Millisecond), monoBase.Add(time.Duration(110+i*10)*time.Millisecond))
		if !outStale.Accepted || len(outStale.Events) != 0 || outStale.UrgentSKGSync {
			t.Fatalf("stale seq=%d heartbeat outcome = %+v, want zero events/sync", staleSeq, outStale)
		}
		if got, _ := tracker.ActuationTarget(1); !got.Armed || got.HeartbeatSeq != baseTarget.HeartbeatSeq || got.HeartbeatOrder != baseTarget.HeartbeatOrder {
			t.Fatalf("target mutated on stale seq=%d: got %+v, want %+v", staleSeq, got, baseTarget)
		}
		if snap, _ := tracker.Snapshot(1); !snap.Armed {
			t.Fatalf("snapshot Armed became false on stale seq=%d", staleSeq)
		}
	}

	// 4. Unconfirmed large gap (seq=80, delta=70 in 65..128) WITHholds HeartbeatOrder advancement until confirmed by seq=81.
	outGap := tracker.IngestFrameWithClock(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    80,
		Message:     hbArmed,
	}, peer, t0.Add(40*time.Millisecond), monoBase.Add(140*time.Millisecond))
	if !outGap.Accepted {
		t.Fatal("expected gap heartbeat seq=80 to be accepted")
	}
	if gotGap, _ := tracker.ActuationTarget(1); gotGap.HeartbeatOrder != baseTarget.HeartbeatOrder {
		t.Fatalf("unconfirmed gap seq=80 advanced HeartbeatOrder to %d, want held at %d", gotGap.HeartbeatOrder, baseTarget.HeartbeatOrder)
	}
	// Confirm gap with telemetry seq=81 -> promotes pending gap heartbeat order!
	_ = tracker.IngestFrameWithClock(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    81,
		Message:     mavcodec.AttitudeQuaternion{Q1: 1},
	}, peer, t0.Add(45*time.Millisecond), monoBase.Add(145*time.Millisecond))
	if gotConfirmed, _ := tracker.ActuationTarget(1); gotConfirmed.HeartbeatOrder <= baseTarget.HeartbeatOrder {
		t.Fatalf("confirmed gap seq=80->81 did not promote HeartbeatOrder: got %d, base %d", gotConfirmed.HeartbeatOrder, baseTarget.HeartbeatOrder)
	}

	// 5. Genuine forward seq=82 disarmed heartbeat updates state, increments HeartbeatSeq & HeartbeatOrder, and emits TransitionEvent.
	preDisarmTarget, _ := tracker.ActuationTarget(1)
	outFresh := tracker.IngestFrameWithClock(mavcodec.Frame{
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Sequence:    82,
		Message:     hbDisarmed,
	}, peer, t0.Add(60*time.Millisecond), monoBase.Add(160*time.Millisecond))
	if !outFresh.Accepted || len(outFresh.Events) != 1 || outFresh.Events[0].Armed {
		t.Fatalf("fresh seq=82 disarmed outcome = %+v, want 1 disarmed event", outFresh)
	}
	postTarget, _ := tracker.ActuationTarget(1)
	if postTarget.Armed || postTarget.HeartbeatSeq <= preDisarmTarget.HeartbeatSeq || postTarget.HeartbeatOrder <= preDisarmTarget.HeartbeatOrder {
		t.Fatalf("fresh seq=82 target = %+v, want Armed=false and monotonically higher HeartbeatSeq/HeartbeatOrder than %+v", postTarget, preDisarmTarget)
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerRecoversAfterOver128LostPacketsAndHoldsWrappedDuplicateHeartbeat(t *testing.T) {
	peer := netip.MustParseAddrPort("127.0.0.1:45211")
	t0 := time.Date(2026, 11, 27, 22, 0, 0, 0, time.UTC)

	hbTeleopArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbTeleopDisarmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		false,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeDisarmed,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbOverrideArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityDirectCRSFOverride,
		mavcodec.ModeHoldPosition,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)

	t.Run("over_128_packet_loss_establishes_override_and_blocks_isolated_stale_teleop", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		// Initial companion-teleop heartbeat at seq=10.
		if out := tracker.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Sequence:    10,
			Message:     hbTeleopArmed,
		}, peer, now); !out.Accepted {
			t.Fatalf("admit seq=10 failed: %+v", out)
		}

		// Lose 139 packets (> 128); consecutive direct-crsf-override heartbeats at seq=150 and seq=151 arrive.
		now = now.Add(100 * time.Millisecond)
		out150 := tracker.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Sequence:    150,
			Message:     hbOverrideArmed,
		}, peer, now)
		now = now.Add(100 * time.Millisecond)
		out151 := tracker.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Sequence:    151,
			Message:     hbOverrideArmed,
		}, peer, now)

		allEvents := append(slices.Clone(out150.Events), out151.Events...)
		if len(allEvents) != 1 || allEvents[0].Kind != EventKindHeartbeatEdge || allEvents[0].Authority != uxsvocab.AuthorityDirectCRSFOverride {
			t.Fatalf("seq=150..151 events = %+v, want single direct-crsf-override heartbeat_edge", allEvents)
		}
		ovTarget, ok := tracker.ActuationTarget(1)
		if !ok || ovTarget.Authority != uxsvocab.AuthorityDirectCRSFOverride || ovTarget.HeartbeatSeq <= 1 || ovTarget.HeartbeatOrder <= 1 {
			t.Fatalf("target after seq=150..151 = %+v, want direct-crsf-override with HeartbeatSeq>1 HeartbeatOrder>1", ovTarget)
		}

		// Isolated older companion-teleop heartbeats (seq=10, seq=11, seq=149) MUST NOT restore companion-teleop!
		for i, staleSeq := range []uint8{10, 149, 11} {
			now = now.Add(10 * time.Millisecond)
			outStale := tracker.IngestFrame(mavcodec.Frame{
				SystemID:    1,
				ComponentID: mavcodec.CompIDAutopilot1,
				Sequence:    staleSeq,
				Message:     hbTeleopArmed,
			}, peer, now)
			if len(outStale.Events) != 0 {
				t.Fatalf("isolated stale seq=%d (#%d) emitted unexpected events: %+v", staleSeq, i, outStale.Events)
			}
			if cur, _ := tracker.ActuationTarget(1); cur.Authority != uxsvocab.AuthorityDirectCRSFOverride {
				t.Fatalf("isolated stale seq=%d restored authority=%q, want direct-crsf-override", staleSeq, cur.Authority)
			}
			// Normal stream continuation at seq=152+i wipes any unconfirmed gap candidate cleanly.
			now = now.Add(10 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{
				SystemID:    1,
				ComponentID: mavcodec.CompIDAutopilot1,
				Sequence:    uint8(152 + i),
				Message:     mavcodec.LocalPositionNED{X: 1},
			}, peer, now)
		}

		// Genuine >128 packet loss back to companion-teleop (seq=154 -> seq=40, 41; delta=142) recovers on consecutive confirmation!
		now = now.Add(100 * time.Millisecond)
		out40 := tracker.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Sequence:    40,
			Message:     hbTeleopArmed,
		}, peer, now)
		if len(out40.Events) != 0 {
			t.Fatalf("unconfirmed single gap seq=40 emitted early recovery event: %+v", out40.Events)
		}
		if cur, _ := tracker.ActuationTarget(1); cur.Authority != uxsvocab.AuthorityDirectCRSFOverride {
			t.Fatalf("single unconfirmed seq=40 flipped authority to %q before confirmation", cur.Authority)
		}
		now = now.Add(100 * time.Millisecond)
		out41 := tracker.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Sequence:    41,
			Message:     hbTeleopArmed,
		}, peer, now)
		if len(out41.Events) != 1 || out41.Events[0].Authority != uxsvocab.AuthorityCompanionTeleop {
			t.Fatalf("confirmed gap seq=40..41 events = %+v, want companion-teleop recovery edge", out41.Events)
		}
		if cur, _ := tracker.ActuationTarget(1); cur.Authority != uxsvocab.AuthorityCompanionTeleop {
			t.Fatalf("confirmed gap seq=40..41 authority = %q, want companion-teleop", cur.Authority)
		}
	})

	t.Run("wrapped_duplicate_disarmed_hb_held_until_corroborated", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		// seq=1 disarmed, seq=2 armed, then telemetry seq=3..255, 0 (full uint8 wrap back to seq=1).
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopArmed}, peer, now)
		seq := uint8(2)
		for i := 0; i < 254; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}
		armedTarget, _ := tracker.ActuationTarget(1)

		// Delayed network duplicate of seq=1 disarmed heartbeat arrives at wrap boundary -> MUST be held!
		now = now.Add(10 * time.Millisecond)
		outDupWrap := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		if len(outDupWrap.Events) != 0 || outDupWrap.UrgentSKGSync {
			t.Fatalf("wrapped duplicate seq=1 disarmed HB emitted %+v, want held", outDupWrap)
		}
		if snap, _ := tracker.Snapshot(1); !snap.Armed {
			t.Fatal("Snapshot(1).Armed flipped false on isolated wrapped duplicate seq=1 disarmed HB")
		}
		if got, _ := tracker.ActuationTarget(1); !got.Armed || got.HeartbeatSeq != armedTarget.HeartbeatSeq || got.HeartbeatOrder != armedTarget.HeartbeatOrder {
			t.Fatalf("ActuationTarget mutated on wrapped duplicate seq=1 HB: got %+v, want %+v", got, armedTarget)
		}

		// Corroborating disarmed HB at seq=2 confirms genuine post-wrap disarmed state!
		now = now.Add(10 * time.Millisecond)
		outCorr := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopDisarmed}, peer, now)
		if len(outCorr.Events) != 1 || outCorr.Events[0].Armed {
			t.Fatalf("corroborated disarmed HB seq=2 outcome = %+v, want disarmed edge", outCorr)
		}
		if snap, _ := tracker.Snapshot(1); snap.Armed {
			t.Fatal("Snapshot(1).Armed stayed true after corroborated seq=2 disarmed HB")
		}
	})
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerMultiWrapHistoryAndLossPreemption(t *testing.T) {
	peer := netip.MustParseAddrPort("127.0.0.1:45212")
	t0 := time.Date(2026, 11, 27, 23, 0, 0, 0, time.UTC)

	hbTeleopArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbTeleopDisarmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		false,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeDisarmed,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbOverrideArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityDirectCRSFOverride,
		mavcodec.ModeHoldPosition,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)

	t.Run("two_wraps_preserve_prior_disarmed_history_at_seq1", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		// Cycle 0: seq=1 disarmed, seq=2 armed, telemetry seq=3..255, 0.
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopArmed}, peer, now)
		seq := uint8(2)
		for i := 0; i < 254; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}

		// Cycle 1: seq=1 armed (overwrote single-state slot before fix!), telemetry seq=2..255, 0.
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopArmed}, peer, now)
		seq = 1
		for i := 0; i < 255; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}

		armedTarget, _ := tracker.ActuationTarget(1)

		// Cycle 2: delayed copy of Cycle 0 (seq=1, Disarmed) arrives -> MUST still be held!
		now = now.Add(10 * time.Millisecond)
		outOld := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		if len(outOld.Events) != 0 || outOld.UrgentSKGSync {
			t.Fatalf("two-wrap old (seq=1, Disarmed) emitted %+v, want held", outOld)
		}
		if snap, _ := tracker.Snapshot(1); !snap.Armed {
			t.Fatal("Snapshot(1).Armed flipped false on two-wrap old (seq=1, Disarmed)")
		}
		if got, _ := tracker.ActuationTarget(1); !got.Armed || got.HeartbeatSeq != armedTarget.HeartbeatSeq || got.HeartbeatOrder != armedTarget.HeartbeatOrder {
			t.Fatalf("ActuationTarget mutated on two-wrap old (seq=1, Disarmed): got %+v, want %+v", got, armedTarget)
		}

		// Corroborating disarmed HB at seq=2 confirms genuine disarmed transition!
		now = now.Add(10 * time.Millisecond)
		outCorr := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopDisarmed}, peer, now)
		if len(outCorr.Events) != 1 || outCorr.Events[0].Armed {
			t.Fatalf("corroborated seq=2 disarmed outcome = %+v, want disarmed edge", outCorr)
		}
		if snap, _ := tracker.Snapshot(1); snap.Armed {
			t.Fatal("Snapshot(1).Armed stayed true after corroborated seq=2 disarmed HB")
		}
	})

	t.Run("override_after_199_lost_packets_and_post_wrap_seq1_preempts_immediately", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		// Packets 1..220 in companion-teleop.
		for s := 1; s <= 220; s++ {
			now = now.Add(2 * time.Millisecond)
			var msg mavcodec.Message = mavcodec.AttitudeQuaternion{Q1: 1}
			if s == 1 || s == 164 || s == 220 {
				msg = hbTeleopArmed
			}
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: uint8(s), Message: msg}, peer, now)
		}

		// Lose 199 packets (221..255, 0..163); receive consecutive override heartbeats at seq=164 and seq=165.
		now = now.Add(50 * time.Millisecond)
		out164 := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 164, Message: hbOverrideArmed}, peer, now)
		if len(out164.Events) != 1 || out164.Events[0].Authority != uxsvocab.AuthorityDirectCRSFOverride {
			t.Fatalf("seq=164 override after 199 lost packets events = %+v, want immediate direct-crsf-override edge", out164.Events)
		}
		target164, _ := tracker.ActuationTarget(1)
		if target164.Authority != uxsvocab.AuthorityDirectCRSFOverride || target164.HeartbeatOrder != 0 {
			t.Fatalf("target after unconfirmed seq=164 = %+v, want Authority=direct-crsf-override with uncertain HeartbeatOrder=0", target164)
		}

		now = now.Add(20 * time.Millisecond)
		out165 := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 165, Message: hbOverrideArmed}, peer, now)
		if len(out165.Events) != 0 {
			t.Fatalf("corroborating seq=165 override emitted duplicate events: %+v", out165.Events)
		}
		target165, _ := tracker.ActuationTarget(1)
		if target165.Authority != uxsvocab.AuthorityDirectCRSFOverride || target165.HeartbeatOrder == 0 {
			t.Fatalf("target after corroborated seq=165 = %+v, want confirmed HeartbeatOrder>0", target165)
		}

		// Subcase B: override at seq=1, companion at seq=2, telemetry through wrap, genuine override at seq=1.
		trackerWrap, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker wrap: %v", err)
		}
		now = t0
		_ = trackerWrap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbOverrideArmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = trackerWrap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopArmed}, peer, now)
		seq := uint8(2)
		for i := 0; i < 254; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			_ = trackerWrap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}

		now = now.Add(10 * time.Millisecond)
		outWrapOv := trackerWrap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbOverrideArmed}, peer, now)
		if len(outWrapOv.Events) != 1 || outWrapOv.Events[0].Authority != uxsvocab.AuthorityDirectCRSFOverride {
			t.Fatalf("post-wrap seq=1 override events = %+v, want immediate direct-crsf-override edge", outWrapOv.Events)
		}
		wrapTarget1, _ := trackerWrap.ActuationTarget(1)
		if wrapTarget1.Authority != uxsvocab.AuthorityDirectCRSFOverride || wrapTarget1.HeartbeatOrder != 0 {
			t.Fatalf("post-wrap seq=1 target = %+v, want Authority=direct-crsf-override with uncertain HeartbeatOrder=0", wrapTarget1)
		}

		now = now.Add(10 * time.Millisecond)
		_ = trackerWrap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbOverrideArmed}, peer, now)
		wrapTarget2, _ := trackerWrap.ActuationTarget(1)
		if wrapTarget2.Authority != uxsvocab.AuthorityDirectCRSFOverride || wrapTarget2.HeartbeatOrder == 0 {
			t.Fatalf("post-wrap corroborated seq=2 target = %+v, want HeartbeatOrder>0", wrapTarget2)
		}
	})
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerWrapHeldTeleopSuspensionHoleLossAndHistoricalRepeatGuard(t *testing.T) {
	peer := netip.MustParseAddrPort("127.0.0.1:45213")
	t0 := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)

	hbTeleopArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbTeleopDisarmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		false,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeDisarmed,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbOverrideArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityDirectCRSFOverride,
		mavcodec.ModeHoldPosition,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)

	t.Run("wrap_held_disarmed_suspends_teleop_immediately_without_advancing_heartbeat_order", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopArmed}, peer, now)
		seq := uint8(2)
		for i := 0; i < 254; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			var msg mavcodec.Message = mavcodec.AttitudeQuaternion{Q1: 1}
			if seq == 0 {
				msg = hbTeleopArmed
			}
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: msg}, peer, now)
		}

		armedTarget, _ := tracker.ActuationTarget(1)
		if armedTarget.TeleopUncertain {
			t.Fatalf("unexpected TeleopUncertain on confirmed armed target: %+v", armedTarget)
		}

		// Post-wrap seq=1 disarmed matches Cycle 0 (seq=1, Disarmed): TeleopUncertain MUST flip true
		// immediately while Armed, HeartbeatSeq, and HeartbeatOrder stay at the confirmed armed baseline.
		now = now.Add(10 * time.Millisecond)
		outHeld := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		if len(outHeld.Events) != 0 {
			t.Fatalf("wrap-held seq=1 disarmed emitted unexpected events: %+v", outHeld.Events)
		}
		heldTarget, _ := tracker.ActuationTarget(1)
		if !heldTarget.TeleopUncertain || heldTarget.TeleopUncertainReason != "vehicle_disarmed" {
			t.Fatalf("wrap-held seq=1 disarmed target = %+v, want TeleopUncertain=true reason=vehicle_disarmed", heldTarget)
		}
		if !heldTarget.Armed || heldTarget.HeartbeatSeq != armedTarget.HeartbeatSeq || heldTarget.HeartbeatOrder != armedTarget.HeartbeatOrder {
			t.Fatalf("wrap-held seq=1 disarmed mutated confirmed state: got %+v, want Armed=true seq=%d order=%d",
				heldTarget, armedTarget.HeartbeatSeq, armedTarget.HeartbeatOrder)
		}

		// Corroborating seq=2 disarmed confirms transition and clears TeleopUncertain.
		now = now.Add(10 * time.Millisecond)
		outCorr := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopDisarmed}, peer, now)
		if len(outCorr.Events) != 1 || outCorr.Events[0].Armed {
			t.Fatalf("corroborating seq=2 disarmed outcome = %+v, want disarmed edge", outCorr)
		}
		confirmedTarget, _ := tracker.ActuationTarget(1)
		if confirmedTarget.Armed || confirmedTarget.TeleopUncertain || confirmedTarget.TeleopUncertainReason != "" {
			t.Fatalf("confirmed target after seq=2 disarmed = %+v, want Armed=false TeleopUncertain=false", confirmedTarget)
		}
	})

	t.Run("loss_199_over_prior_holes_and_over_matching_prior_override_slot", func(t *testing.T) {
		// Subcase A: seq=164 and seq=165 were DROPPED holes in Cycle 0; lose 199 packets -> seq=164 override MUST preempt immediately!
		trackerHoles, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker holes: %v", err)
		}
		now := t0
		for s := 1; s <= 220; s++ {
			if s == 164 || s == 165 {
				continue
			}
			now = now.Add(2 * time.Millisecond)
			var msg mavcodec.Message = mavcodec.AttitudeQuaternion{Q1: 1}
			if s == 1 || s == 220 {
				msg = hbTeleopArmed
			}
			_ = trackerHoles.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: uint8(s), Message: msg}, peer, now)
		}
		now = now.Add(40 * time.Millisecond)
		outHole164 := trackerHoles.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 164, Message: hbOverrideArmed}, peer, now)
		if len(outHole164.Events) != 1 || outHole164.Events[0].Authority != uxsvocab.AuthorityDirectCRSFOverride {
			t.Fatalf("seq=164 override over Cycle 0 hole events = %+v, want immediate direct-crsf-override edge", outHole164.Events)
		}
		tgtHole164, _ := trackerHoles.ActuationTarget(1)
		if tgtHole164.Authority != uxsvocab.AuthorityDirectCRSFOverride || tgtHole164.HeartbeatOrder != 0 {
			t.Fatalf("target after seq=164 over hole = %+v, want Authority=direct-crsf-override HeartbeatOrder=0", tgtHole164)
		}
		now = now.Add(20 * time.Millisecond)
		_ = trackerHoles.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 165, Message: hbOverrideArmed}, peer, now)
		tgtHole165, _ := trackerHoles.ActuationTarget(1)
		if tgtHole165.Authority != uxsvocab.AuthorityDirectCRSFOverride || tgtHole165.HeartbeatOrder == 0 {
			t.Fatalf("target after seq=165 over hole = %+v, want confirmed HeartbeatOrder>0", tgtHole165)
		}

		// Subcase B: seq=164 WAS DirectCRSFOverride in Cycle 0 before seq=220 restored CompanionTeleop;
		// after 199 lost packets, seq=164 override matches recentHbFrame[164] -> TeleopUncertain MUST suspend teleop immediately!
		trackerDupSlot, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker dup slot: %v", err)
		}
		now = t0
		for s := 1; s <= 220; s++ {
			now = now.Add(2 * time.Millisecond)
			var msg mavcodec.Message = mavcodec.AttitudeQuaternion{Q1: 1}
			switch s {
			case 1, 220:
				msg = hbTeleopArmed
			case 164:
				msg = hbOverrideArmed
			}
			_ = trackerDupSlot.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: uint8(s), Message: msg}, peer, now)
		}
		now = now.Add(40 * time.Millisecond)
		outDup164 := trackerDupSlot.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 164, Message: hbOverrideArmed}, peer, now)
		if len(outDup164.Events) != 1 || outDup164.Events[0].Authority != uxsvocab.AuthorityDirectCRSFOverride {
			t.Fatalf("seq=164 override matching prior override slot events = %+v, want immediate direct-crsf-override edge", outDup164.Events)
		}
		tgtDup164, _ := trackerDupSlot.ActuationTarget(1)
		if tgtDup164.Authority != uxsvocab.AuthorityDirectCRSFOverride || tgtDup164.HeartbeatOrder != 0 {
			t.Fatalf("target after seq=164 matching prior override slot = %+v, want Authority=direct-crsf-override HeartbeatOrder=0", tgtDup164)
		}
		now = now.Add(20 * time.Millisecond)
		outDup165 := trackerDupSlot.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 165, Message: hbOverrideArmed}, peer, now)
		if len(outDup165.Events) != 0 {
			t.Fatalf("corroborating seq=165 override emitted duplicate events = %+v", outDup165.Events)
		}
		tgtDup165, _ := trackerDupSlot.ActuationTarget(1)
		if tgtDup165.Authority != uxsvocab.AuthorityDirectCRSFOverride || tgtDup165.TeleopUncertain || tgtDup165.HeartbeatOrder == 0 {
			t.Fatalf("target after corroborated seq=165 = %+v, want confirmed DirectCRSFOverride with TeleopUncertain=false", tgtDup165)
		}
	})

	t.Run("multiple_historical_disarmed_heartbeats_never_mutually_corroborate_after_wrap", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		// Cycle 0: BOTH seq=1 and seq=2 are Disarmed; seq=3 is Armed; telemetry runs through wrap.
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopDisarmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 3, Message: hbTeleopArmed}, peer, now)
		seq := uint8(3)
		for i := 0; i < 253; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}
		armedBase, _ := tracker.ActuationTarget(1)

		// Delayed historical copies of BOTH (seq=1, Disarmed) AND (seq=2, Disarmed) arrive after wrap:
		// NEITHER may commit Disarmed or advance HeartbeatOrder!
		now = now.Add(10 * time.Millisecond)
		outDup1 := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		now = now.Add(10 * time.Millisecond)
		outDup2 := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopDisarmed}, peer, now)
		if len(outDup1.Events) != 0 || len(outDup2.Events) != 0 {
			t.Fatalf("delayed historical seq=1,2 disarmed copies corroborated each other: ev1=%+v ev2=%+v", outDup1.Events, outDup2.Events)
		}
		afterDups, _ := tracker.ActuationTarget(1)
		if !afterDups.Armed || afterDups.HeartbeatOrder != armedBase.HeartbeatOrder || !afterDups.TeleopUncertain {
			t.Fatalf("target after delayed seq=1,2 copies = %+v, want Armed=true HeartbeatOrder=%d TeleopUncertain=true",
				afterDups, armedBase.HeartbeatOrder)
		}

		// A genuine fresh Disarmed at seq=3 (which was Armed in Cycle 0, NOT Disarmed!) confirms immediately.
		now = now.Add(10 * time.Millisecond)
		outFresh3 := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 3, Message: hbTeleopDisarmed}, peer, now)
		if len(outFresh3.Events) != 1 || outFresh3.Events[0].Armed {
			t.Fatalf("fresh seq=3 disarmed outcome = %+v, want disarmed edge", outFresh3)
		}
		confirmed, _ := tracker.ActuationTarget(1)
		if confirmed.Armed || confirmed.TeleopUncertain || confirmed.HeartbeatOrder <= armedBase.HeartbeatOrder {
			t.Fatalf("target after fresh seq=3 disarmed = %+v, want Armed=false TeleopUncertain=false HeartbeatOrder>%d",
				confirmed, armedBase.HeartbeatOrder)
		}
	})
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerGapAndWrapSuspensionPersistenceAndRegularCadenceRecovery(t *testing.T) {
	peer := netip.MustParseAddrPort("127.0.0.1:45214")
	t0 := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)

	hbTeleopArmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)
	hbTeleopDisarmed := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		false,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeDisarmed,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
	)

	t.Run("gap_disarmed_suspension_survives_delayed_attitude_until_fresh_heartbeat", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopArmed}, peer, now)
		for seq := uint8(2); seq <= 10; seq++ {
			now = now.Add(5 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}

		// Genuine disarmed heartbeat opens a sequence gap (seq=91, delta=81) and suspends motion.
		now = now.Add(20 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 91, Message: hbTeleopDisarmed}, peer, now)
		if tgt, _ := tracker.ActuationTarget(1); !tgt.TeleopUncertain || tgt.TeleopUncertainReason != "vehicle_disarmed" {
			t.Fatalf("gap disarmed target = %+v, want TeleopUncertain=true reason=vehicle_disarmed", tgt)
		}

		// Delayed attitude packet at seq=11 (normalDelta=1) MUST NOT clear motion suspension.
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		if tgt, _ := tracker.ActuationTarget(1); !tgt.TeleopUncertain || tgt.TeleopUncertainReason != "vehicle_disarmed" {
			t.Fatalf("delayed attitude seq=11 cleared motion suspension: %+v", tgt)
		}

		// Backward-reordered heartbeat from before seq=10 (seq=9) MUST NOT clear motion suspension either.
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 9, Message: hbTeleopArmed}, peer, now)
		if tgt, _ := tracker.ActuationTarget(1); !tgt.TeleopUncertain || tgt.TeleopUncertainReason != "vehicle_disarmed" {
			t.Fatalf("backward-reordered armed heartbeat seq=9 cleared motion suspension: %+v", tgt)
		}

		// Delayed pre-disarm armed heartbeat at seq=12 (hbOrder=12 <= 91) MUST NOT clear motion suspension either.
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbTeleopArmed}, peer, now)
		if tgt, _ := tracker.ActuationTarget(1); !tgt.TeleopUncertain || tgt.TeleopUncertainReason != "vehicle_disarmed" {
			t.Fatalf("delayed pre-disarm armed heartbeat seq=12 cleared motion suspension: %+v", tgt)
		}

		// Genuinely post-disarm armed heartbeat at seq=92 corroborated by seq=93 (hbOrder=92 > 91) clears suspension.
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 92, Message: hbTeleopArmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 93, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		if tgt, _ := tracker.ActuationTarget(1); tgt.TeleopUncertain || !tgt.Armed {
			t.Fatalf("post-disarm armed heartbeat seq=92..93 did not clear suspension: %+v", tgt)
		}
	})

	t.Run("wrap_disarmed_suspension_survives_copied_earlier_armed_heartbeat", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		// Cycle 0: seq=1 disarmed, seq=2 armed, seq=3 armed, telemetry through wrap.
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopArmed}, peer, now)
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 3, Message: hbTeleopArmed}, peer, now)
		seq := uint8(3)
		for i := 0; i < 253; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}
		armedBase, _ := tracker.ActuationTarget(1)

		// Post-wrap genuine disarmed heartbeat at seq=1 suspends motion.
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopDisarmed}, peer, now)
		if tgt, _ := tracker.ActuationTarget(1); !tgt.TeleopUncertain || tgt.TeleopUncertainReason != "vehicle_disarmed" {
			t.Fatalf("post-wrap seq=1 disarmed target = %+v, want TeleopUncertain=true", tgt)
		}

		// Copy of earlier armed heartbeat at seq=2 MUST NOT clear TeleopUncertain or advance HeartbeatOrder.
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: hbTeleopArmed}, peer, now)
		afterCopiedArmed, _ := tracker.ActuationTarget(1)
		if !afterCopiedArmed.TeleopUncertain || afterCopiedArmed.TeleopUncertainReason != "vehicle_disarmed" ||
			afterCopiedArmed.HeartbeatOrder != armedBase.HeartbeatOrder {
			t.Fatalf("copied Cycle 0 armed heartbeat cleared suspension or advanced order: got %+v, base %+v",
				afterCopiedArmed, armedBase)
		}

		// Fresh unseen post-disarm armed heartbeat at seq=4 (hbOrder=260 > 257, never armed in Cycle 0) clears suspension.
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 4, Message: hbTeleopArmed}, peer, now)
		if cleared, _ := tracker.ActuationTarget(1); cleared.TeleopUncertain || cleared.HeartbeatOrder <= armedBase.HeartbeatOrder {
			t.Fatalf("fresh unseen armed heartbeat seq=4 did not clear suspension: %+v", cleared)
		}
	})

	t.Run("four_historical_disarmed_heartbeats_inside_reorder_window_never_promote_disarmed_state", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		for seq := uint8(1); seq <= 4; seq++ {
			now = now.Add(5 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: hbTeleopDisarmed}, peer, now)
		}
		now = now.Add(5 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 5, Message: hbTeleopArmed}, peer, now)
		seq := uint8(5)
		for i := 0; i < 251; i++ {
			seq++
			now = now.Add(2 * time.Millisecond)
			_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		}
		// Delayed copies of seq=1..4 inside the 512-packet reorder window MUST ALL remain held (including the 4th).
		for copySeq := uint8(1); copySeq <= 4; copySeq++ {
			now = now.Add(5 * time.Millisecond)
			out := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: copySeq, Message: hbTeleopDisarmed}, peer, now)
			if len(out.Events) != 0 {
				t.Fatalf("delayed historical copy seq=%d emitted unexpected TransitionEvent: %+v", copySeq, out.Events)
			}
			if snap, _ := tracker.Snapshot(1); !snap.Armed {
				t.Fatalf("delayed historical copy seq=%d flipped Snapshot(1).Armed false without new evidence", copySeq)
			}
		}
		// Comparison: genuinely fresh disarmed heartbeat at seq=6 (never disarmed in Cycle 0) confirms immediately.
		now = now.Add(5 * time.Millisecond)
		out := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 6, Message: hbTeleopDisarmed}, peer, now)
		if snap, _ := tracker.Snapshot(1); snap.Armed || len(out.Events) == 0 {
			t.Fatalf("fresh unseen disarmed heartbeat seq=6 did not confirm: snap=%+v events=%+v", snap, out.Events)
		}
	})

	t.Run("regular_1hz_heartbeat_31hz_kinematics_cadence_recovers_from_populated_slots", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		var seq uint8
		emitSecond := func(hb mavcodec.Heartbeat) IngestOutcome {
			seq++
			now = now.Add(31 * time.Millisecond)
			out := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: hb}, peer, now)
			for k := 0; k < 31; k++ {
				seq++
				now = now.Add(31 * time.Millisecond)
				_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
			}
			return out
		}

		// 8 disarmed heartbeats + 8 armed heartbeats populate all 8 fixed cadence slots.
		for i := 0; i < 8; i++ {
			_ = emitSecond(hbTeleopDisarmed)
		}
		for i := 0; i < 8; i++ {
			_ = emitSecond(hbTeleopArmed)
		}
		if snap, _ := tracker.Snapshot(1); !snap.Armed {
			t.Fatal("expected Snapshot(1).Armed == true after 8 armed seconds")
		}

		// Delayed historical copies inside the 512-packet reorder window (seconds 1..8) remain held, while
		// sustained genuine 32 pkt/s disarmed traffic ages past maxHistoricalHbReorderPackets and confirms at second 9 (<64s).
		confirmedSecond := -1
		for sec := 1; sec <= 64; sec++ {
			out := emitSecond(hbTeleopDisarmed)
			snap, _ := tracker.Snapshot(1)
			if sec <= 8 && snap.Armed == false {
				t.Fatalf("historical slot sec=%d inside 512-packet window confirmed Disarmed too early", sec)
			}
			if !snap.Armed && confirmedSecond < 0 {
				confirmedSecond = sec
				if len(out.Events) == 0 || out.Events[0].Armed {
					t.Fatalf("confirming second %d did not emit disarmed TransitionEvent: %+v", sec, out.Events)
				}
			}
		}
		if confirmedSecond != 9 {
			t.Fatalf("confirmedSecond = %d, want 9 once prior disarmed slots age past 512 packets on 32 pkt/s cadence",
				confirmedSecond)
		}
		if snap, _ := tracker.Snapshot(1); snap.Armed {
			t.Fatal("Snapshot(1).Armed remained true after sustained genuine disarmed heartbeats")
		}
	})

	t.Run("uncertain_non_sitl_heartbeats_propagate_uncertain_link_tier_independently_of_teleop_eligibility", func(t *testing.T) {
		cases := []struct {
			name            string
			tierByte        mavcodec.LinkTier
			wantTier        string
			wantTeleopUncrt bool
		}{
			{
				name:            "direct_bench",
				tierByte:        mavcodec.LinkTierDirectBench,
				wantTier:        uxsvocab.LinkTierDirectBench,
				wantTeleopUncrt: false,
			},
			{
				name:            "mesh_high_rate",
				tierByte:        mavcodec.LinkTierMeshHighRate,
				wantTier:        uxsvocab.LinkTierMeshHighRate,
				wantTeleopUncrt: false,
			},
			{
				name:            "mesh_supervisory",
				tierByte:        mavcodec.LinkTierMeshSupervisory,
				wantTier:        uxsvocab.LinkTierMeshSupervisory,
				wantTeleopUncrt: true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tracker, err := NewTracker("boxbotix", "bbops")
				if err != nil {
					t.Fatalf("NewTracker: %v", err)
				}
				now := t0
				_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopArmed}, peer, now)
				now = now.Add(20 * time.Millisecond)
				hbNonSITL := makeVehicleHB(
					mavcodec.DomainQuadcopter,
					true,
					mavcodec.AuthorityCompanionTeleop,
					mavcodec.ModeTeleopVelocity,
					tc.tierByte,
					uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
				)
				_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 90, Message: hbNonSITL}, peer, now)
				tgt, ok := tracker.ActuationTarget(1)
				if !ok || tgt.UncertainLinkTier != tc.wantTier || tgt.TeleopUncertain != tc.wantTeleopUncrt {
					t.Fatalf("target for %s = %+v (ok=%v), want UncertainLinkTier=%q TeleopUncertain=%v",
						tc.name, tgt, ok, tc.wantTier, tc.wantTeleopUncrt)
				}
				if tc.wantTier == uxsvocab.LinkTierMeshSupervisory && tgt.TeleopUncertainReason != "supervisory_link_only" {
					t.Fatalf("supervisory TeleopUncertainReason = %q, want supervisory_link_only", tgt.TeleopUncertainReason)
				}
			})
		}
	})

	t.Run("older_second_gap_pair_cannot_clear_newer_disarm_or_tier_restriction", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, now)

		// Newer disarmed + direct-bench observation at seq=160 (order=151).
		hbDisarmedBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			false,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeDisarmed,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)
		now = now.Add(20 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 160, Message: hbDisarmedBench}, peer, now)

		// Delayed attitude at seq=11, followed by older armed + sitl-local pair at seq=80/81 (order=71).
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 80, Message: hbTeleopArmed}, peer, now)
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 81, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)

		tgt81, ok := tracker.ActuationTarget(1)
		if !ok || !tgt81.TeleopUncertain || tgt81.TeleopUncertainReason != "vehicle_disarmed" || tgt81.UncertainLinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("target after older gap pair 80/81 = %+v (ok=%v), want TeleopUncertain=true(vehicle_disarmed) UncertainLinkTier=direct-bench", tgt81, ok)
		}

		// Positive control: genuinely newer pair at seq=161/162 (order=152 > 151) clears both restrictions.
		now = now.Add(20 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 161, Message: hbTeleopArmed}, peer, now)
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 162, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)

		tgt162, ok := tracker.ActuationTarget(1)
		if !ok || tgt162.TeleopUncertain || tgt162.UncertainLinkTier != "" || tgt162.LinkTier != uxsvocab.LinkTierSITLLocal || !tgt162.Armed {
			t.Fatalf("target after newer gap pair 161/162 = %+v (ok=%v), want confirmed armed sitl-local", tgt162, ok)
		}
	})

	t.Run("uncorroborated_preempt_heartbeat_holds_sitl_tier_promotion_until_corroborated", func(t *testing.T) {
		tiers := []struct {
			name     string
			tierByte mavcodec.LinkTier
			wantTier string
		}{
			{name: "direct_bench", tierByte: mavcodec.LinkTierDirectBench, wantTier: uxsvocab.LinkTierDirectBench},
			{name: "mesh_high_rate", tierByte: mavcodec.LinkTierMeshHighRate, wantTier: uxsvocab.LinkTierMeshHighRate},
			{name: "mesh_supervisory", tierByte: mavcodec.LinkTierMeshSupervisory, wantTier: uxsvocab.LinkTierMeshSupervisory},
		}
		for _, tc := range tiers {
			t.Run(tc.name, func(t *testing.T) {
				tracker, err := NewTracker("boxbotix", "bbops")
				if err != nil {
					t.Fatalf("NewTracker: %v", err)
				}
				now := t0
				hbStart := makeVehicleHB(
					mavcodec.DomainQuadcopter,
					true,
					mavcodec.AuthorityCompanionTeleop,
					mavcodec.ModeTeleopVelocity,
					tc.tierByte,
					uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
				)
				_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbStart}, peer, now)

				hbPreemptSITL := makeVehicleHB(
					mavcodec.DomainQuadcopter,
					true,
					mavcodec.AuthorityDirectCRSFOverride,
					mavcodec.ModeHoldPosition,
					mavcodec.LinkTierSITLLocal,
					uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
				)
				now = now.Add(20 * time.Millisecond)
				_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 90, Message: hbPreemptSITL}, peer, now)

				tgtUncorroborated, ok := tracker.ActuationTarget(1)
				if !ok || tgtUncorroborated.Authority != uxsvocab.AuthorityDirectCRSFOverride || tgtUncorroborated.HeartbeatOrder != 0 || tgtUncorroborated.LinkTier != tc.wantTier {
					t.Fatalf("%s uncorroborated preempt target = %+v (ok=%v), want direct-crsf-override HeartbeatOrder=0 LinkTier=%q",
						tc.name, tgtUncorroborated, ok, tc.wantTier)
				}

				// Corroborate seq=90 with consecutive packet seq=91 -> LinkTier now promotes to sitl-local.
				now = now.Add(10 * time.Millisecond)
				_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 91, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
				tgtCorroborated, ok := tracker.ActuationTarget(1)
				if !ok || tgtCorroborated.LinkTier != uxsvocab.LinkTierSITLLocal || tgtCorroborated.HeartbeatOrder == 0 {
					t.Fatalf("%s corroborated preempt target = %+v (ok=%v), want LinkTier=sitl-local HeartbeatOrder>0",
						tc.name, tgtCorroborated, ok)
				}
			})
		}
	})

	t.Run("non_heartbeat_link_restore_marks_current_link_hb_unconfirmed_until_heartbeat", func(t *testing.T) {
		tracker, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
		if err != nil {
			t.Fatalf("NewTrackerWithTimeouts: %v", err)
		}
		now := t0
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopArmed}, peer, now)
		hbBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeTeleopVelocity,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)
		now = now.Add(20 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 80, Message: hbBench}, peer, now)

		now = now.Add(3100 * time.Millisecond)
		lostEvents := tracker.EvaluateSilence(now)
		if len(lostEvents) != 1 || lostEvents[0].Kind != EventKindLinkLost {
			t.Fatalf("EvaluateSilence events = %+v, want single link_lost", lostEvents)
		}

		now = now.Add(20 * time.Millisecond)
		restoreOut := tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 81, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		if len(restoreOut.Events) != 1 || restoreOut.Events[0].Kind != EventKindLinkRestored {
			t.Fatalf("attitude restore events = %+v, want single link_restored", restoreOut.Events)
		}
		tgtRestored, ok := tracker.ActuationTarget(1)
		if !ok || tgtRestored.LinkLost || !tgtRestored.CurrentLinkHbUnconfirmed {
			t.Fatalf("target after attitude link_restored = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true", tgtRestored, ok)
		}

		now = now.Add(20 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 82, Message: hbTeleopArmed}, peer, now)
		tgtConfirmed, ok := tracker.ActuationTarget(1)
		if !ok || tgtConfirmed.CurrentLinkHbUnconfirmed || tgtConfirmed.LinkTier != uxsvocab.LinkTierSITLLocal {
			t.Fatalf("target after current-link SITL heartbeat = %+v (ok=%v), want CurrentLinkHbUnconfirmed=false LinkTier=sitl-local", tgtConfirmed, ok)
		}
	})

	t.Run("deferred_gap_promotion_preserves_original_heartbeat_receipt_revision", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		now := t0
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbTeleopArmed}, peer, now)

		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 80, Message: hbTeleopDisarmed}, peer, now)
		tgtHeld, ok := tracker.ActuationTarget(1)
		if !ok || tgtHeld.HeartbeatReceiptRev != 1 || tgtHeld.LatestHeartbeatReceiptRev != 2 {
			t.Fatalf("target while gap HB held = %+v (ok=%v), want HeartbeatReceiptRev=1 LatestHeartbeatReceiptRev=2", tgtHeld, ok)
		}

		// Corroborate seq=80 via AttitudeQuaternion(seq=81) -> promoted HeartbeatReceiptRev equals original receipt rev 2.
		now = now.Add(2020 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 81, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		tgtPromoted, ok := tracker.ActuationTarget(1)
		if !ok || tgtPromoted.Armed || tgtPromoted.HeartbeatReceiptRev != 2 || tgtPromoted.LatestHeartbeatReceiptRev != 2 {
			t.Fatalf("target after deferred gap promotion = %+v (ok=%v), want Armed=false HeartbeatReceiptRev=2 LatestHeartbeatReceiptRev=2", tgtPromoted, ok)
		}
	})

	t.Run("pre_loss_sitl_heartbeat_copy_cannot_promote_link_tier_or_confirm_restored_link", func(t *testing.T) {
		hbBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeTeleopVelocity,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)
		newLostTracker := func(t *testing.T) (*Tracker, time.Time) {
			t.Helper()
			tr, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
			if err != nil {
				t.Fatalf("NewTrackerWithTimeouts: %v", err)
			}
			now := t0
			_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, now)
			now = now.Add(20 * time.Millisecond)
			_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: hbBench}, peer, now)
			now = now.Add(3100 * time.Millisecond)
			if evs := tr.EvaluateSilence(now); len(evs) != 1 || evs[0].Kind != EventKindLinkLost {
				t.Fatalf("EvaluateSilence = %+v, want single link_lost", evs)
			}
			return tr, now
		}

		// Path A: Direct reconnect with exact copy of pre-loss (seq=10, sitl-local) on same endpoint.
		trDirect, nowDirect := newLostTracker(t)
		nowDirect = nowDirect.Add(20 * time.Millisecond)
		outDirect := trDirect.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowDirect)
		if len(outDirect.Events) != 1 || outDirect.Events[0].Kind != EventKindLinkRestored {
			t.Fatalf("direct replay restore events = %+v, want [link_restored]", outDirect.Events)
		}
		tgtDirect, ok := trDirect.ActuationTarget(1)
		if !ok || tgtDirect.LinkLost || !tgtDirect.CurrentLinkHbUnconfirmed || tgtDirect.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("target after pre-loss SITL replay = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", tgtDirect, ok)
		}

		// Path B: AttitudeQuaternion restores link first, then pre-loss (seq=10, sitl-local) + (seq=11, AttitudeQuaternion) arrive.
		trAfterAtt, nowAtt := newLostTracker(t)
		nowAtt = nowAtt.Add(20 * time.Millisecond)
		_ = trAfterAtt.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 9, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowAtt)
		nowAtt = nowAtt.Add(10 * time.Millisecond)
		_ = trAfterAtt.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowAtt)
		tgtAfterAtt, ok := trAfterAtt.ActuationTarget(1)
		if !ok || !tgtAfterAtt.CurrentLinkHbUnconfirmed || tgtAfterAtt.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("target after post-attitude pre-loss SITL replay = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", tgtAfterAtt, ok)
		}

		// Positive controls: fresh direct-bench HB confirms direct-bench, and fresh sitl-local HB confirms sitl-local.
		nowDirect = nowDirect.Add(20 * time.Millisecond)
		_ = trDirect.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbBench}, peer, nowDirect)
		if tgtBench, _ := trDirect.ActuationTarget(1); tgtBench.CurrentLinkHbUnconfirmed || tgtBench.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("target after fresh direct-bench HB = %+v, want confirmed direct-bench", tgtBench)
		}

		nowAtt = nowAtt.Add(20 * time.Millisecond)
		_ = trAfterAtt.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbTeleopArmed}, peer, nowAtt)
		if tgtSITL, _ := trAfterAtt.ActuationTarget(1); tgtSITL.CurrentLinkHbUnconfirmed || tgtSITL.LinkTier != uxsvocab.LinkTierSITLLocal {
			t.Fatalf("target after fresh sitl-local HB = %+v, want confirmed sitl-local", tgtSITL)
		}
	})

	t.Run("uncorroborated_disarmed_mcu_failsafe_heartbeat_retains_confirmed_armed_restriction_until_corroborated", func(t *testing.T) {
		tracker, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		hbFailsafeArmed := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityMCUFailsafe,
			mavcodec.ModeHoldPosition,
			mavcodec.LinkTierSITLLocal,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)
		hbFailsafeDisarmed := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			false,
			mavcodec.AuthorityMCUFailsafe,
			mavcodec.ModeDisarmed,
			mavcodec.LinkTierSITLLocal,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)

		now := t0
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbFailsafeArmed}, peer, now)

		// Unconfirmed gap disarmed mcu-failsafe heartbeat (seq=80) MUST NOT clear Armed=true before corroboration.
		now = now.Add(20 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 80, Message: hbFailsafeDisarmed}, peer, now)
		tgtUncorroborated, ok := tracker.ActuationTarget(1)
		if !ok || !tgtUncorroborated.Armed || tgtUncorroborated.HeartbeatOrder != 0 || tgtUncorroborated.Authority != uxsvocab.AuthorityMCUFailsafe {
			t.Fatalf("uncorroborated disarmed mcu-failsafe target = %+v (ok=%v), want Armed=true HeartbeatOrder=0 Authority=mcu-failsafe", tgtUncorroborated, ok)
		}

		// Corroborating packet (seq=81) commits Armed=false.
		now = now.Add(10 * time.Millisecond)
		_ = tracker.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 81, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
		tgtCorroborated, ok := tracker.ActuationTarget(1)
		if !ok || tgtCorroborated.Armed || tgtCorroborated.HeartbeatOrder == 0 {
			t.Fatalf("corroborated disarmed mcu-failsafe target = %+v (ok=%v), want Armed=false HeartbeatOrder>0", tgtCorroborated, ok)
		}
	})

	t.Run("out_of_order_stale_sitl_heartbeat_before_loss_is_remembered_across_reconnect", func(t *testing.T) {
		hbBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeTeleopVelocity,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)

		// Subcase A: Out-of-order sequence staleOrDup (seq=10 sitl-local arriving after seq=11 direct-bench).
		for _, restoreViaAttitude := range []bool{false, true} {
			tr, err := NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker: %v", err)
			}
			now := t0
			_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: hbBench}, peer, now)
			now = now.Add(20 * time.Millisecond)
			_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, now)
			if tgtPre, ok := tr.ActuationTarget(1); !ok || tgtPre.LinkTier != uxsvocab.LinkTierDirectBench || tgtPre.CurrentLinkHbUnconfirmed {
				t.Fatalf("pre-loss target after stale seq=10 sitl-local = %+v (ok=%v), want confirmed direct-bench", tgtPre, ok)
			}

			now = now.Add(3100 * time.Millisecond)
			if lost := tr.EvaluateSilence(now); len(lost) != 1 || lost[0].Kind != EventKindLinkLost {
				t.Fatalf("EvaluateSilence = %+v, want single link_lost", lost)
			}

			if restoreViaAttitude {
				now = now.Add(20 * time.Millisecond)
				_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 9, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, now)
			}
			now = now.Add(20 * time.Millisecond)
			_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, now)
			tgtPost, ok := tr.ActuationTarget(1)
			if !ok || !tgtPost.CurrentLinkHbUnconfirmed || tgtPost.LinkTier != uxsvocab.LinkTierDirectBench {
				t.Fatalf("restoreViaAttitude=%v: target after replaying stale pre-loss seq=10 sitl-local = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench",
					restoreViaAttitude, tgtPost, ok)
			}

			// Positive control: fresh current-link sitl-local heartbeat at seq=12 confirms sitl-local.
			now = now.Add(20 * time.Millisecond)
			_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbTeleopArmed}, peer, now)
			if tgtFresh, _ := tr.ActuationTarget(1); tgtFresh.CurrentLinkHbUnconfirmed || tgtFresh.LinkTier != uxsvocab.LinkTierSITLLocal {
				t.Fatalf("restoreViaAttitude=%v: target after fresh seq=12 sitl-local = %+v, want confirmed sitl-local", restoreViaAttitude, tgtFresh)
			}
		}

		// Subcase B: Monotonic-sample stale heartbeat (monoSample < lastHbMonoAt) before loss is also remembered across reconnect.
		trMono, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker mono: %v", err)
		}
		nowMono := t0.Add(50 * time.Millisecond)
		_ = trMono.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: hbBench}, peer, nowMono, nowMono)
		staleMono := t0.Add(10 * time.Millisecond)
		_ = trMono.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbTeleopArmed}, peer, nowMono.Add(5*time.Millisecond), staleMono)

		nowMono = nowMono.Add(3100 * time.Millisecond)
		if lost := trMono.EvaluateSilence(nowMono); len(lost) != 1 || lost[0].Kind != EventKindLinkLost {
			t.Fatalf("EvaluateSilence mono = %+v, want single link_lost", lost)
		}
		nowMono = nowMono.Add(20 * time.Millisecond)
		_ = trMono.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbTeleopArmed}, peer, nowMono, nowMono)
		if tgtMono, ok := trMono.ActuationTarget(1); !ok || !tgtMono.CurrentLinkHbUnconfirmed || tgtMono.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("target after replaying mono-stale seq=12 sitl-local = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", tgtMono, ok)
		}
		nowMono = nowMono.Add(20 * time.Millisecond)
		_ = trMono.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 13, Message: hbTeleopArmed}, peer, nowMono, nowMono)
		if tgtMonoFresh, _ := trMono.ActuationTarget(1); tgtMonoFresh.CurrentLinkHbUnconfirmed || tgtMonoFresh.LinkTier != uxsvocab.LinkTierSITLLocal {
			t.Fatalf("target after fresh seq=13 sitl-local = %+v, want confirmed sitl-local", tgtMonoFresh)
		}
	})

	t.Run("sustained_1hz_heartbeat_stream_after_full_256_slot_history_confirms_within_513_packets_while_1024_single_packet_copies_stay_unconfirmed", func(t *testing.T) {
		hbBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeTeleopVelocity,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)

		// Control A: Full 256-slot history (seq=0..255) before link_lost -> 1 Hz consecutive heartbeats
		// stay unconfirmed through packet 512, confirm at packet 513 (well before 769), and stay confirmed through 769.
		trFull, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker full: %v", err)
		}
		nowFull := t0
		for i := 0; i < 256; i++ {
			nowFull = nowFull.Add(time.Second)
			_ = trFull.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: uint8(i), Message: hbBench}, peer, nowFull)
		}
		nowFull = nowFull.Add(3100 * time.Millisecond)
		if lost := trFull.EvaluateSilence(nowFull); len(lost) != 1 || lost[0].Kind != EventKindLinkLost {
			t.Fatalf("EvaluateSilence full = %+v, want single link_lost", lost)
		}
		for pkt := 1; pkt <= 769; pkt++ {
			nowFull = nowFull.Add(time.Second)
			seq := uint8((pkt - 1) % 256)
			_ = trFull.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: hbBench}, peer, nowFull)
			tgt, ok := trFull.ActuationTarget(1)
			if !ok {
				t.Fatalf("pkt %d: ActuationTarget missing", pkt)
			}
			if pkt <= 512 && !tgt.CurrentLinkHbUnconfirmed {
				t.Fatalf("pkt %d (seq=%d): confirmed prematurely inside 512-packet hold window: %+v", pkt, seq, tgt)
			}
			if pkt >= 513 && tgt.CurrentLinkHbUnconfirmed {
				t.Fatalf("pkt %d (seq=%d): still CurrentLinkHbUnconfirmed after 512-packet aging window: %+v", pkt, seq, tgt)
			}
		}

		// Control B: Partial 10-slot history (seq=0..9) before link_lost -> confirms on packet 11 (seq=10).
		trPartial, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker partial: %v", err)
		}
		nowPartial := t0
		for i := 0; i < 10; i++ {
			nowPartial = nowPartial.Add(time.Second)
			_ = trPartial.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: uint8(i), Message: hbBench}, peer, nowPartial)
		}
		nowPartial = nowPartial.Add(3100 * time.Millisecond)
		_ = trPartial.EvaluateSilence(nowPartial)
		for pkt := 1; pkt <= 11; pkt++ {
			nowPartial = nowPartial.Add(time.Second)
			seq := uint8(pkt - 1)
			_ = trPartial.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seq, Message: hbBench}, peer, nowPartial)
			tgt, _ := trPartial.ActuationTarget(1)
			if pkt <= 10 && !tgt.CurrentLinkHbUnconfirmed {
				t.Fatalf("partial pkt %d (seq=%d): confirmed prematurely on seen slot: %+v", pkt, seq, tgt)
			}
			if pkt == 11 && tgt.CurrentLinkHbUnconfirmed {
				t.Fatalf("partial pkt 11 (seq=10): remained unconfirmed on unseen slot: %+v", tgt)
			}
		}

		// Control C: 1,024 copies of a single pre-loss heartbeat (seq=5) never advance history aging to confirm.
		for _, withSilenceBetweenCopies := range []bool{false, true} {
			trDup, err := NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker dup: %v", err)
			}
			nowDup := t0
			for i := 0; i < 10; i++ {
				nowDup = nowDup.Add(time.Second)
				_ = trDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: uint8(i), Message: hbTeleopArmed}, peer, nowDup)
			}
			nowDup = nowDup.Add(3100 * time.Millisecond)
			_ = trDup.EvaluateSilence(nowDup)
			for copyIdx := 1; copyIdx <= 1024; copyIdx++ {
				if withSilenceBetweenCopies && copyIdx > 1 {
					nowDup = nowDup.Add(3100 * time.Millisecond)
					_ = trDup.EvaluateSilence(nowDup)
				}
				nowDup = nowDup.Add(time.Second)
				_ = trDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 5, Message: hbTeleopArmed}, peer, nowDup)
				if tgt, _ := trDup.ActuationTarget(1); !tgt.CurrentLinkHbUnconfirmed {
					t.Fatalf("withSilence=%v copy #%d: repeated pre-loss seq=5 falsely confirmed link: %+v", withSilenceBetweenCopies, copyIdx, tgt)
				}
			}
		}
	})

	t.Run("recent_out_of_order_sitl_heartbeat_reusing_expired_slot_is_held_across_reconnect_without_duplicate_aging", func(t *testing.T) {
		hbBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeTeleopVelocity,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)

		// Subcase A: Expired entry at (seq=10, sitl-local) -> >512 packets pass -> new out-of-order (seq=10, sitl-local)
		// arrives 1 packet behind (seq=11, direct-bench) right before link_lost -> reconnect copy MUST stay held!
		trExp, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker exp: %v", err)
		}
		nowExp := t0
		_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowExp)

		// Advance 2 full 256-packet wraps + 1 packet (>512 packets), skipping seq=10 on the final wrap so seq=11 direct-bench lands first.
		curSeq := uint8(10)
		for step := 1; step <= 512; step++ {
			curSeq++
			if step == 512 {
				// Jump from seq=9 to seq=11 (delta=2) with direct-bench HB!
				curSeq = 11
				nowExp = nowExp.Add(5 * time.Millisecond)
				_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: hbBench}, peer, nowExp)
				break
			}
			nowExp = nowExp.Add(5 * time.Millisecond)
			_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowExp)
		}
		// Ensure >512 packets have elapsed since initial seq=10 (lifetimePacketPos == 513; send seq=9 attitude? No, add one extra wrap or check 514 > 1+512).
		// Let's advance one more full 256-packet cycle to seq=11 so lifetimePacketPos is ~769 >> 513!
		for step := 1; step <= 255; step++ {
			nowExp = nowExp.Add(5 * time.Millisecond)
			if step == 255 {
				// Last step jumps seq=9 -> seq=11 (delta=2) with direct-bench HB!
				curSeq = 11
				_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: hbBench}, peer, nowExp)
			} else {
				curSeq++
				_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowExp)
			}
		}

		// Out-of-order recent (seq=10, sitl-local) arrives 1 packet behind (seq=11, direct-bench) right before link_lost.
		nowExp = nowExp.Add(5 * time.Millisecond)
		_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowExp)
		if tgtPre, ok := trExp.ActuationTarget(1); !ok || tgtPre.LinkTier != uxsvocab.LinkTierDirectBench || tgtPre.CurrentLinkHbUnconfirmed {
			t.Fatalf("pre-loss target after recent out-of-order seq=10 sitl-local = %+v (ok=%v), want confirmed direct-bench", tgtPre, ok)
		}

		nowExp = nowExp.Add(3100 * time.Millisecond)
		if lost := trExp.EvaluateSilence(nowExp); len(lost) != 1 || lost[0].Kind != EventKindLinkLost {
			t.Fatalf("EvaluateSilence exp = %+v, want single link_lost", lost)
		}

		// Reconnect copy of (seq=10, sitl-local) MUST stay held and keep direct-bench!
		nowExp = nowExp.Add(20 * time.Millisecond)
		_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowExp)
		if tgtPost, ok := trExp.ActuationTarget(1); !ok || !tgtPost.CurrentLinkHbUnconfirmed || tgtPost.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("post-reconnect target after replaying recent out-of-order seq=10 sitl-local over expired slot = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", tgtPost, ok)
		}

		// Positive control: fresh unseen (seq=12, sitl-local) confirms sitl-local.
		nowExp = nowExp.Add(20 * time.Millisecond)
		_ = trExp.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbTeleopArmed}, peer, nowExp)
		if tgtFresh, _ := trExp.ActuationTarget(1); tgtFresh.CurrentLinkHbUnconfirmed || tgtFresh.LinkTier != uxsvocab.LinkTierSITLLocal {
			t.Fatalf("target after fresh seq=12 sitl-local = %+v, want confirmed sitl-local", tgtFresh)
		}

		// Subcase B: Duplicate of (seq=10, sitl-local) within the same 256-packet cycle (both fresh-monotonic gap path
		// and older-monotonic staleOrDup path) does NOT advance its recorded history position.
		for _, olderMono := range []bool{false, true} {
			trNoDupAdvance, err := NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker nodup (olderMono=%v): %v", olderMono, err)
			}
			nowND := t0
			// Packet 1 (pos=1): (seq=10, sitl-local).
			_ = trNoDupAdvance.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowND)
			// Packet 2 (pos=2): (seq=11, direct-bench).
			nowND = nowND.Add(10 * time.Millisecond)
			_ = trNoDupAdvance.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: hbBench}, peer, nowND)
			// Packets 3..8 (pos=3..8, seq=12..17): AttitudeQuaternion.
			for s := uint8(12); s <= 17; s++ {
				nowND = nowND.Add(5 * time.Millisecond)
				_ = trNoDupAdvance.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: s, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowND)
			}
			// Same-cycle duplicate of (seq=10, sitl-local) arrives at pos=8 (back=7, hbOrder=1): MUST NOT advance curLinkLife from 1 to 8!
			dupTs := nowND.Add(5 * time.Millisecond)
			if olderMono {
				dupTs = t0.Add(2 * time.Millisecond)
			} else {
				nowND = dupTs
			}
			_ = trNoDupAdvance.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, dupTs)
			// Advance 506 more AttitudeQuaternion packets -> total lifetimePacketPos = 514 (514 > 1+512, whereas <= 8+512, so expired IFF curLinkLife stayed 1!).
			seqND := uint8(17)
			for i := 0; i < 506; i++ {
				seqND++
				nowND = nowND.Add(5 * time.Millisecond)
				_ = trNoDupAdvance.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seqND, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowND)
			}
			nowND = nowND.Add(3100 * time.Millisecond)
			_ = trNoDupAdvance.EvaluateSilence(nowND)
			// At candPos = 514 (> 1+512, whereas <= 8+512), (seq=10, sitl-local) has aged past 512 packets and confirms cleanly.
			nowND = nowND.Add(20 * time.Millisecond)
			_ = trNoDupAdvance.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowND)
			if tgtAged, _ := trNoDupAdvance.ActuationTarget(1); tgtAged.CurrentLinkHbUnconfirmed || tgtAged.LinkTier != uxsvocab.LinkTierSITLLocal {
				t.Fatalf("olderMono=%v: duplicate falsely advanced history position past 512-packet boundary: %+v", olderMono, tgtAged)
			}
		}
	})

	t.Run("window_crossing_sitl_heartbeat_after_dropped_packets_refreshes_history_for_stale_and_uncorroborated_observations", func(t *testing.T) {
		hbBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeTeleopVelocity,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)

		// Subcase A: Initial (seq=10, sitl-local) at pos=1; across 2 sequence wraps with 4 dropped telemetry packets,
		// cycle-3 (seq=10, sitl-local) arrives at candPos <= 513 (while the cycle-1 entry is still unexpired!), followed by
		// 10 ordinary telemetry packets (pos > 513) that age out the cycle-1 entry before link_lost.
		for _, mode := range []string{"uncorroborated_after_bench_12", "stale_mono_after_bench_12", "one_pos_late_after_bench_11"} {
			trWin, err := NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker (%s): %v", mode, err)
			}
			nowW := t0
			_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowW)

			curSeq := uint8(10)
			// Wrap 1: 256 sequence steps back to seq=10, dropping 2 telemetry packets (seq=50, 51) -> lifetimePacketPos = 255.
			for step := 1; step <= 256; step++ {
				curSeq++
				if curSeq == 50 || curSeq == 51 {
					continue
				}
				nowW = nowW.Add(5 * time.Millisecond)
				_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowW)
			}
			// Wrap 2 up to seq=9: 255 sequence steps, dropping 2 telemetry packets (seq=200, 201) -> lifetimePacketPos = 508.
			for step := 1; step <= 255; step++ {
				curSeq++
				if curSeq == 200 || curSeq == 201 {
					continue
				}
				nowW = nowW.Add(5 * time.Millisecond)
				_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowW)
			}

			// Cycle 3: skip seq=10 initially so candPos <= 513 when seq=10 arrives out of order.
			var benchTs time.Time
			if mode == "one_pos_late_after_bench_11" {
				nowW = nowW.Add(5 * time.Millisecond)
				benchTs = nowW
				_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: hbBench}, peer, benchTs)
				curSeq = 11
			} else {
				nowW = nowW.Add(5 * time.Millisecond)
				_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowW)
				nowW = nowW.Add(5 * time.Millisecond)
				benchTs = nowW
				_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 12, Message: hbBench}, peer, benchTs)
				curSeq = 12
			}

			obsTs := nowW.Add(5 * time.Millisecond)
			if mode == "stale_mono_after_bench_12" {
				obsTs = benchTs.Add(-2 * time.Millisecond)
			} else {
				nowW = obsTs
			}
			_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, obsTs)
			if tgtPre, ok := trWin.ActuationTarget(1); !ok || tgtPre.LinkTier != uxsvocab.LinkTierDirectBench || tgtPre.CurrentLinkHbUnconfirmed {
				t.Fatalf("%s: pre-loss target = %+v (ok=%v), want confirmed direct-bench", mode, tgtPre, ok)
			}

			// Advance 10 ordinary telemetry packets so lifetimePacketPos > 513 (aging out the cycle-1 pos=1 entry).
			for i := 0; i < 10; i++ {
				curSeq++
				nowW = nowW.Add(5 * time.Millisecond)
				_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowW)
			}

			nowW = nowW.Add(3100 * time.Millisecond)
			if lost := trWin.EvaluateSilence(nowW); len(lost) != 1 || lost[0].Kind != EventKindLinkLost {
				t.Fatalf("%s: EvaluateSilence = %+v, want single link_lost", mode, lost)
			}

			// Reconnect copy of (seq=10, sitl-local) MUST remain held and keep direct-bench!
			nowW = nowW.Add(20 * time.Millisecond)
			_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowW)
			if tgtPost, ok := trWin.ActuationTarget(1); !ok || !tgtPost.CurrentLinkHbUnconfirmed || tgtPost.LinkTier != uxsvocab.LinkTierDirectBench {
				t.Fatalf("%s: post-reconnect target after replaying recent seq=10 sitl-local = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", mode, tgtPost, ok)
			}

			// Positive control: fresh unseen (seq=25, sitl-local) confirms sitl-local cleanly.
			nowW = nowW.Add(20 * time.Millisecond)
			_ = trWin.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 25, Message: hbTeleopArmed}, peer, nowW)
			if tgtFresh, _ := trWin.ActuationTarget(1); tgtFresh.CurrentLinkHbUnconfirmed || tgtFresh.LinkTier != uxsvocab.LinkTierSITLLocal {
				t.Fatalf("%s: target after fresh seq=25 sitl-local = %+v, want confirmed sitl-local", mode, tgtFresh)
			}
		}

		// Subcase B: olderMono=true (capture timestamp before lastHbMonoAt) does NOT advance curLinkLife past pos=1,
		// whereas olderMono=false (delta=116 plausible forward gap after packet loss) refreshes curLinkLife fail-closed.
		for _, olderMono := range []bool{false, true} {
			trLateDup, err := NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker lateDup (olderMono=%v): %v", olderMono, err)
			}
			nowLD := t0
			_ = trLateDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowLD)
			nowLD = nowLD.Add(5 * time.Millisecond)
			_ = trLateDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 11, Message: hbBench}, peer, nowLD)
			for s := uint8(12); s <= 150; s++ {
				nowLD = nowLD.Add(5 * time.Millisecond)
				_ = trLateDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: s, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowLD)
			}
			dupTs := nowLD.Add(5 * time.Millisecond)
			if olderMono {
				dupTs = t0.Add(2 * time.Millisecond)
			} else {
				nowLD = dupTs
			}
			_ = trLateDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, dupTs)

			seqLD := uint8(150)
			for i := 0; i < 373; i++ {
				seqLD++
				nowLD = nowLD.Add(5 * time.Millisecond)
				_ = trLateDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: seqLD, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowLD)
			}
			nowLD = nowLD.Add(3100 * time.Millisecond)
			_ = trLateDup.EvaluateSilence(nowLD)
			nowLD = nowLD.Add(20 * time.Millisecond)
			_ = trLateDup.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowLD)
			tgtPost, _ := trLateDup.ActuationTarget(1)
			if olderMono {
				if tgtPost.CurrentLinkHbUnconfirmed || tgtPost.LinkTier != uxsvocab.LinkTierSITLLocal {
					t.Fatalf("olderMono=true: stale-timestamp duplicate falsely advanced history position: %+v", tgtPost)
				}
			} else {
				if !tgtPost.CurrentLinkHbUnconfirmed || tgtPost.LinkTier != uxsvocab.LinkTierDirectBench {
					t.Fatalf("olderMono=false: delta=116 forward-gap observation failed to refresh history and hold reconnect copy: %+v", tgtPost)
				}
			}
		}
	})

	t.Run("forward_gap_unconfirmed_sitl_heartbeat_after_packet_drop_refreshes_history_and_holds_reconnect_copy", func(t *testing.T) {
		hbBench := makeVehicleHB(
			mavcodec.DomainQuadcopter,
			true,
			mavcodec.AuthorityCompanionTeleop,
			mavcodec.ModeTeleopVelocity,
			mavcodec.LinkTierDirectBench,
			uxsvocab.HealthFlags{CompanionTrunkHealthy: true},
		)

		runDroppedGapTrace := func(extraPacketsAfter266 int, cancelWithPreDropAttitude bool) *Tracker {
			trGap, err := NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("NewTracker gap: %v", err)
			}
			nowG := t0
			// Active link receives seq=1..150 (pos=1..150): seq=10 is sitl-local, seq=20 transitions to confirmed direct-bench.
			for s := uint8(1); s <= 150; s++ {
				nowG = nowG.Add(5 * time.Millisecond)
				var msg mavcodec.Message = mavcodec.AttitudeQuaternion{Q1: 1}
				switch s {
				case 1, 10:
					msg = hbTeleopArmed
				case 20:
					msg = hbBench
				}
				_ = trGap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: s, Message: msg}, peer, nowG)
			}
			if tgtInit, _ := trGap.ActuationTarget(1); tgtInit.LinkTier != uxsvocab.LinkTierDirectBench || tgtInit.CurrentLinkHbUnconfirmed {
				t.Fatalf("initial target at pos=150 = %+v, want confirmed direct-bench", tgtInit)
			}

			// Transmitted positions 151..265 (seq=151..255, 0..9) are dropped; transmitted position 266 emits (seq=10, sitl-local), delta=116.
			nowG = nowG.Add(5 * time.Millisecond)
			_ = trGap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, nowG)

			if cancelWithPreDropAttitude {
				// Slightly delayed pre-drop attitude packet (seq=149) cancels pending-gap corroboration.
				nowG = nowG.Add(2 * time.Millisecond)
				_ = trGap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 149, Message: mavcodec.AttitudeQuaternion{Q1: 1}}, peer, nowG)
			}

			// Link continues on direct-bench from transmitted position 267 (seq=11) for extraPacketsAfter266 packets.
			curSeq := uint8(10)
			for i := 0; i < extraPacketsAfter266; i++ {
				curSeq++
				nowG = nowG.Add(5 * time.Millisecond)
				var msg mavcodec.Message = mavcodec.AttitudeQuaternion{Q1: 1}
				if i == 0 || i == 1 {
					msg = hbBench
				}
				_ = trGap.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: curSeq, Message: msg}, peer, nowG)
			}
			if tgtMid, _ := trGap.ActuationTarget(1); tgtMid.LinkTier != uxsvocab.LinkTierDirectBench || tgtMid.CurrentLinkHbUnconfirmed {
				t.Fatalf("mid-stream target after %d packets = %+v, want confirmed direct-bench", extraPacketsAfter266, tgtMid)
			}

			nowG = nowG.Add(3100 * time.Millisecond)
			if lost := trGap.EvaluateSilence(nowG); len(lost) != 1 || lost[0].Kind != EventKindLinkLost {
				t.Fatalf("EvaluateSilence = %+v, want single link_lost", lost)
			}
			return trGap
		}

		// Primary regression: 384 packets after transmitted position 266 (transmitted position 650, inside 512-packet window).
		tr384 := runDroppedGapTrace(384, true)
		reconnectTs := t0.Add(10 * time.Second)
		_ = tr384.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, reconnectTs)
		if tgtHeld, ok := tr384.ActuationTarget(1); !ok || !tgtHeld.CurrentLinkHbUnconfirmed || tgtHeld.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("post-reconnect target after delayed (seq=10, sitl-local) at pos 650 = %+v (ok=%v), want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", tgtHeld, ok)
		}
		// Control 1: genuinely new SITL observation on unused slot (seq=25) establishes sitl-local immediately.
		_ = tr384.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 25, Message: hbTeleopArmed}, peer, reconnectTs.Add(20*time.Millisecond))
		if tgtNew, _ := tr384.ActuationTarget(1); tgtNew.CurrentLinkHbUnconfirmed || tgtNew.LinkTier != uxsvocab.LinkTierSITLLocal {
			t.Fatalf("target after fresh (seq=25, sitl-local) = %+v, want confirmed sitl-local", tgtNew)
		}

		// Control 2: in-order corroboration without pre-drop attitude cancellation also holds reconnect copy at pos 650.
		trInOrder := runDroppedGapTrace(384, false)
		_ = trInOrder.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, reconnectTs)
		if tgtInOrder, _ := trInOrder.ActuationTarget(1); !tgtInOrder.CurrentLinkHbUnconfirmed || tgtInOrder.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("in-order control target = %+v, want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", tgtInOrder)
		}

		// Control 3: earlier link loss (100 packets after position 266) also holds reconnect copy.
		trEarly := runDroppedGapTrace(100, true)
		_ = trEarly.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, reconnectTs)
		if tgtEarly, _ := trEarly.ActuationTarget(1); !tgtEarly.CurrentLinkHbUnconfirmed || tgtEarly.LinkTier != uxsvocab.LinkTierDirectBench {
			t.Fatalf("earlier link-loss control target = %+v, want CurrentLinkHbUnconfirmed=true LinkTier=direct-bench", tgtEarly)
		}

		// Control 4: aging past >512 received packets after position 266 allows (seq=10, sitl-local) to confirm again.
		trAged := runDroppedGapTrace(520, true)
		_ = trAged.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 10, Message: hbTeleopArmed}, peer, reconnectTs)
		if tgtAged, _ := trAged.ActuationTarget(1); tgtAged.CurrentLinkHbUnconfirmed || tgtAged.LinkTier != uxsvocab.LinkTierSITLLocal {
			t.Fatalf("aged (>512 received packets) control target = %+v, want confirmed sitl-local", tgtAged)
		}
	})
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
func TestTrackerShareSnapshotActiveLinkTierTimeout(t *testing.T) {
	tr, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
	if err != nil {
		t.Fatalf("NewTrackerWithTimeouts: %v", err)
	}
	if _, _, ok := tr.ShareSnapshot(1); ok {
		t.Fatal("expected ShareSnapshot(1) false before admission")
	}

	peer := netip.MustParseAddrPort("127.0.0.1:14555")
	t0 := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)

	hbBench := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierDirectBench, uxsvocab.HealthFlags{})
	hbSup := makeVehicleHB(mavcodec.DomainSurfaceBoat, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierMeshSupervisory, uxsvocab.HealthFlags{})

	_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbBench}, peer, t0)
	_ = tr.IngestFrame(mavcodec.Frame{SystemID: 2, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbSup}, peer, t0)

	snap1, to1, ok1 := tr.ShareSnapshot(1)
	if !ok1 || to1 != 3*time.Second || snap1.HasGlobalPos {
		t.Fatalf("ShareSnapshot(1 bench) = (ok=%v timeout=%v hasGlobalPos=%v), want (true, 3s, false)", ok1, to1, snap1.HasGlobalPos)
	}
	snap2, to2, ok2 := tr.ShareSnapshot(2)
	if !ok2 || to2 != 10*time.Second || snap2.LinkTier != uxsvocab.LinkTierMeshSupervisory {
		t.Fatalf("ShareSnapshot(2 supervisory) = (ok=%v timeout=%v tier=%q), want (true, 10s, mesh-supervisory)", ok2, to2, snap2.LinkTier)
	}
}

// spec: mavlink-ingest / Fail-closed non-loopback MAVLink UDP peer allowlist and measured-attitude actuation state
func TestNonLoopbackAllowedPeersFailClosedAndActuationTargetHasAttitude(t *testing.T) {
	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}

	// Loopback hosts default to loopback-only peers without requiring allowed_peers.
	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		raw := fmt.Sprintf(`{"ports":{"inputs":[{"name":"mavlink_udp","external":true,"config":{"kind":"network","protocol":"udp","host":%q,"port":14550}}]}}`, host)
		cfg, err := resolveConfig(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("resolveConfig loopback %q: %v", host, err)
		}
		if len(cfg.allowedPeers) != 2 {
			t.Fatalf("loopback %q allowedPeers = %v, want 2 loopback prefixes", host, cfg.allowedPeers)
		}
	}

	// Non-loopback hosts without explicit allowed_peers fail closed.
	for _, host := range []string{"", "0.0.0.0", "::", "192.168.50.10", "bench.local"} {
		raw := fmt.Sprintf(`{"ports":{"inputs":[{"name":"mavlink_udp","external":true,"config":{"kind":"network","protocol":"udp","host":%q,"port":14550}}]}}`, host)
		if _, err := resolveConfig(json.RawMessage(raw)); err == nil {
			t.Fatalf("resolveConfig non-loopback %q without allowed_peers succeeded, want error", host)
		}
	}

	// Paired loopback vs non-loopback catch-all checks across native IPv4, IPv6, and IPv4-mapped IPv6:
	// loopback binds preserve previously valid explicit /0 allowlists, while non-loopback binds fail closed.
	catchAlls := []string{
		"0.0.0.0/0",
		"::/0",
		"::ffff:0.0.0.0/96",
		"::ffff:192.168.50.2/96",
		"::ffff:0.0.0.0/80",
	}
	for _, loopHost := range []string{"127.0.0.1", "::1", "localhost", "::ffff:127.0.0.1"} {
		for _, catchAll := range catchAlls {
			raw := fmt.Sprintf(`{"allowed_peers":[%q],"ports":{"inputs":[{"name":"mavlink_udp","external":true,"config":{"kind":"network","protocol":"udp","host":%q,"port":14550}}]}}`, catchAll, loopHost)
			cfg, err := resolveConfig(json.RawMessage(raw))
			if err != nil {
				t.Fatalf("resolveConfig loopback %q with explicit %q failed: %v", loopHost, catchAll, err)
			}
			if len(cfg.allowedPeers) != 1 || cfg.allowedPeers[0].Bits() != 0 {
				t.Fatalf("resolveConfig loopback %q with %q allowedPeers = %v, want normalized /0 prefix", loopHost, catchAll, cfg.allowedPeers)
			}
		}
	}
	for _, lanHost := range []string{"192.168.50.10", "0.0.0.0", "::"} {
		for _, catchAll := range catchAlls {
			raw := fmt.Sprintf(`{"allowed_peers":[%q],"ports":{"inputs":[{"name":"mavlink_udp","external":true,"config":{"kind":"network","protocol":"udp","host":%q,"port":14550}}]}}`, catchAll, lanHost)
			if _, err := resolveConfig(json.RawMessage(raw)); err == nil {
				t.Fatalf("resolveConfig non-loopback %q with catch-all %q succeeded, want error", lanHost, catchAll)
			}
		}
	}

	// Explicit pinned IP/CIDR (including normalized IPv4-mapped IPv6 /128) succeeds and restricts admission.
	pinnedCfg, err := resolveConfig(json.RawMessage(`{
		"allowed_peers": ["192.168.50.2", "::ffff:10.42.0.5/128"],
		"ports": {"inputs": [{"name": "mavlink_udp", "external": true, "config": {"kind": "network", "protocol": "udp", "host": "192.168.50.10", "port": 14550}}]}
	}`))
	if err != nil {
		t.Fatalf("resolveConfig pinned LAN peers: %v", err)
	}
	if len(pinnedCfg.allowedPeers) != 2 || pinnedCfg.allowedPeers[0].String() != "192.168.50.2/32" || pinnedCfg.allowedPeers[1].String() != "10.42.0.5/32" {
		t.Fatalf("pinned allowedPeers = %v, want [192.168.50.2/32 10.42.0.5/32]", pinnedCfg.allowedPeers)
	}

	tr, err := NewTrackerWithOptions("boxbotix", "bbops", 3*time.Second, 10*time.Second, pinnedCfg.allowedPeers)
	if err != nil {
		t.Fatalf("NewTrackerWithOptions: %v", err)
	}
	t0 := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	hb := makeVehicleHB(mavcodec.DomainQuadcopter, false, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeDisarmed, mavcodec.LinkTierDirectBench, uxsvocab.HealthFlags{ClockSyncLocked: true, CompanionTrunkHealthy: true})
	cm5Peer := netip.MustParseAddrPort("192.168.50.2:14550")
	strangerPeer := netip.MustParseAddrPort("192.168.50.99:14550")

	if out := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hb}, strangerPeer, t0); out.Accepted || !out.CountedError {
		t.Fatalf("unlisted peer outcome = %+v, want rejected CountedError", out)
	}
	if _, ok := tr.ActuationTarget(1); ok {
		t.Fatal("unlisted peer must not admit sysid=1")
	}

	if out := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hb}, cm5Peer, t0); !out.Accepted {
		t.Fatalf("pinned CM5 heartbeat rejected: %+v", out)
	}
	_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: mavcodec.SysStatus{Load: 700, ErrorsCount2: 950, ErrorsCount3: 320}}, cm5Peer, t0.Add(100*time.Millisecond))
	_ = tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 3, Message: mavcodec.StatusText{Severity: 6, Text: "bench ready"}}, cm5Peer, t0.Add(200*time.Millisecond))
	tgtPre, ok := tr.ActuationTarget(1)
	if !ok || tgtPre.HasAttitude {
		t.Fatalf("pre-#31 ActuationTarget(1) = (%+v, %v), want ok=true HasAttitude=false", tgtPre, ok)
	}

	if out := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 4, Message: mavcodec.AttitudeQuaternion{Q1: 1, Q2: 0, Q3: 0, Q4: 0}}, cm5Peer, t0.Add(300*time.Millisecond)); !out.Accepted {
		t.Fatalf("valid #31 ATTITUDE_QUATERNION rejected: %+v", out)
	}
	tgtPost, ok := tr.ActuationTarget(1)
	if !ok || !tgtPost.HasAttitude {
		t.Fatalf("post-#31 ActuationTarget(1) = (%+v, %v), want ok=true HasAttitude=true", tgtPost, ok)
	}
}

type inMemoryPacket struct {
	peer netip.AddrPort
	data []byte
}

type inMemoryDatagramTransport struct {
	local netip.AddrPort
	rxCh  chan inMemoryPacket

	mu       sync.Mutex
	closed   bool
	outbound []inMemoryPacket
}

func newInMemoryDatagramTransport(local netip.AddrPort) *inMemoryDatagramTransport {
	return &inMemoryDatagramTransport{
		local: local,
		rxCh:  make(chan inMemoryPacket, 64),
	}
}

func (m *inMemoryDatagramTransport) Inject(peer netip.AddrPort, raw []byte) {
	cp := append([]byte(nil), raw...)
	m.rxCh <- inMemoryPacket{peer: peer, data: cp}
}

func (m *inMemoryDatagramTransport) ReadDatagram(buf []byte) (int, netip.AddrPort, error) {
	pkt, ok := <-m.rxCh
	if !ok {
		return 0, netip.AddrPort{}, net.ErrClosed
	}
	n := copy(buf, pkt.data)
	return n, pkt.peer, nil
}

func (m *inMemoryDatagramTransport) WriteDatagram(payload []byte, peer netip.AddrPort) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return net.ErrClosed
	}
	m.outbound = append(m.outbound, inMemoryPacket{
		peer: peer,
		data: append([]byte(nil), payload...),
	})
	return nil
}

func (m *inMemoryDatagramTransport) LocalAddr() netip.AddrPort {
	return m.local
}

func (m *inMemoryDatagramTransport) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.closed {
		m.closed = true
		close(m.rxCh)
	}
	return nil
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
// spec: host-runtime / Configurable station MAVLink signing link_id and outbound GCS sysid offline validation
func TestInMemoryDatagramTransportMultiVehicleSameSysIDAndStationConfig(t *testing.T) {
	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}
	reg := payloadregistry.New()
	if err := uxsvocab.RegisterPayloads(reg); err != nil {
		t.Fatalf("uxsvocab.RegisterPayloads: %v", err)
	}
	decoder := message.NewDecoder(reg)

	// Validate gcs_sysid (1..255, default 255) and signing_link_id (0..255, default 1) bounds offline.
	defSettings, err := resolveConfig(nil)
	if err != nil || defSettings.gcsSysID != 255 || defSettings.signingLinkID != 1 {
		t.Fatalf("default resolveConfig = (gcs=%d link=%d err=%v), want (255, 1, nil)", defSettings.gcsSysID, defSettings.signingLinkID, err)
	}
	zeroLinkSettings, err := resolveConfig(json.RawMessage(`{"signing_link_id":0}`))
	if err != nil || zeroLinkSettings.gcsSysID != 255 || zeroLinkSettings.signingLinkID != 0 {
		t.Fatalf("link=0 resolveConfig = (gcs=%d link=%d err=%v), want (255, 0, nil)", zeroLinkSettings.gcsSysID, zeroLinkSettings.signingLinkID, err)
	}
	pairedSettings, err := resolveConfig(json.RawMessage(`{"gcs_sysid":250,"signing_link_id":7}`))
	if err != nil || pairedSettings.gcsSysID != 250 || pairedSettings.signingLinkID != 7 {
		t.Fatalf("paired resolveConfig = (gcs=%d link=%d err=%v), want (250, 7, nil)", pairedSettings.gcsSysID, pairedSettings.signingLinkID, err)
	}
	for _, badRaw := range []string{
		`{"gcs_sysid":0}`,
		`{"gcs_sysid":256}`,
		`{"gcs_sysid":-1}`,
		`{"signing_link_id":-1}`,
		`{"signing_link_id":256}`,
	} {
		if _, err := resolveConfig(json.RawMessage(badRaw)); err == nil {
			t.Fatalf("resolveConfig(%s) succeeded, want error", badRaw)
		}
	}

	// Verify watermark entryKey compatibility for gcs_sysid=255 vs isolation for gcs_sysid!=255.
	keyBytes := bytes.Repeat([]byte{0x42}, mavcodec.SigningKeySize)
	sigKey, err := mavcodec.NewSigningKey(keyBytes)
	if err != nil {
		t.Fatalf("NewSigningKey: %v", err)
	}
	wmStore, err := OpenSigningWatermarkStore(t.TempDir() + "/wm.json")
	if err != nil {
		t.Fatalf("OpenSigningWatermarkStore: %v", err)
	}
	stDef, err := newSigningState(SigningConfig{Key: sigKey, LinkID: 1, GCSSysID: 255, Store: wmStore})
	if err != nil || stDef.entryKey != sigKey.Fingerprint()+":1" {
		t.Fatalf("default entryKey = (%q, %v)", stDef.entryKey, err)
	}
	stZero, err := newSigningState(SigningConfig{Key: sigKey, LinkID: 0, GCSSysID: 255, Store: wmStore})
	if err != nil || stZero.entryKey != sigKey.Fingerprint()+":0" {
		t.Fatalf("link=0 entryKey = (%q, %v)", stZero.entryKey, err)
	}
	stPaired, err := newSigningState(SigningConfig{Key: sigKey, LinkID: 7, GCSSysID: 250, Store: wmStore})
	if err != nil || stPaired.entryKey != sigKey.Fingerprint()+":7:sys250" {
		t.Fatalf("paired entryKey = (%q, %v)", stPaired.entryKey, err)
	}

	srv, err := natsserver.NewServer(&natsserver.Options{
		Host:      "127.0.0.1",
		Port:      -1,
		NoLog:     true,
		NoSigs:    true,
		JetStream: true,
		StoreDir:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("natsserver.NewServer: %v", err)
	}
	srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("NATS server not ready")
	}
	t.Cleanup(srv.Shutdown)

	nc, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithMaxReconnects(0))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if err := nc.Connect(context.Background()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = nc.Close(context.Background()) })
	if _, err := nc.CreateStream(context.Background(), jetstream.StreamConfig{
		Name:     "ENTITY",
		Subjects: []string{"entity.>"},
		Storage:  jetstream.MemoryStorage,
		MaxAge:   time.Hour,
		MaxBytes: 16 << 20,
		Discard:  jetstream.DiscardOld,
	}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}

	subTel, err := nc.GetConnection().SubscribeSync("bbops.telemetry.>")
	if err != nil {
		t.Fatalf("SubscribeSync(telemetry): %v", err)
	}
	subEnt, err := nc.GetConnection().SubscribeSync("entity.uxs.upsert")
	if err != nil {
		t.Fatalf("SubscribeSync(entity): %v", err)
	}
	_ = nc.GetConnection().Flush()

	comp, err := NewComponent(json.RawMessage(`{"skg_hz":5,"link_timeout_ms":250,"gcs_sysid":250,"signing_link_id":7}`), component.Dependencies{
		NATSClient: nc,
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	})
	if err != nil {
		t.Fatalf("NewComponent: %v", err)
	}
	memTr := newInMemoryDatagramTransport(netip.MustParseAddrPort("127.0.0.1:14550"))
	comp.testTransport = memTr

	var ackMu sync.Mutex
	var acks []string
	comp.SetActuationKeyCallbacks(nil, func(vkey string, peer netip.AddrPort, sysid, _ uint8, ack mavcodec.CommandAck, _ time.Time) {
		ackMu.Lock()
		acks = append(acks, fmt.Sprintf("%s@%s:%d:%d:%d", vkey, peer, sysid, ack.Command, ack.Result))
		ackMu.Unlock()
	}, nil)

	if err := comp.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := comp.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = comp.Stop(context.Background()) }()

	if comp.BoundAddr() != memTr.LocalAddr() || comp.UDPConn() != nil || comp.GCSSysID() != 250 || comp.SigningLinkID() != 7 {
		t.Fatalf("component transport/station state = (bound=%v conn=%v gcs=%d link=%d)", comp.BoundAddr(), comp.UDPConn(), comp.GCSSysID(), comp.SigningLinkID())
	}

	peerA := netip.MustParseAddrPort("127.0.0.1:14561")
	peerB := netip.MustParseAddrPort("127.0.0.1:14562")
	vkeyA, _ := uxsvocab.FormatVehicleKey(peerA, 1)
	vkeyB, _ := uxsvocab.FormatVehicleKey(peerB, 1)

	hbQuad := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{ClockSyncLocked: true})
	hbBoat := makeVehicleHB(mavcodec.DomainSurfaceBoat, false, mavcodec.AuthorityCompanionAutonomous, mavcodec.ModeAutonomousVelocity, mavcodec.LinkTierDirectBench, uxsvocab.HealthFlags{ClockSyncLocked: true})

	memTr.Inject(peerA, encodeFrameBytes(t, 1, 1, 1, hbQuad))
	memTr.Inject(peerB, encodeFrameBytes(t, 1, 1, 1, hbBoat))
	memTr.Inject(peerA, encodeFrameBytes(t, 1, 1, 2, mavcodec.LocalPositionNED{X: 11}))
	memTr.Inject(peerB, encodeFrameBytes(t, 1, 1, 2, mavcodec.LocalPositionNED{X: 22}))
	// ACK addressed to 255 must be ignored when gcs_sysid=250; ACK addressed to 250 must match peerB only!
	memTr.Inject(peerA, encodeFrameBytes(t, 1, 1, 3, mavcodec.CommandAck{Command: 400, Result: 0, TargetSystem: 255}))
	memTr.Inject(peerB, encodeFrameBytes(t, 1, 1, 3, mavcodec.CommandAck{Command: 400, Result: 0, TargetSystem: 250}))

	seenTel := map[string]float64{}
	deadline := time.Now().Add(2 * time.Second)
	for len(seenTel) < 2 && time.Now().Before(deadline) {
		msg, nErr := subTel.NextMsg(200 * time.Millisecond)
		if nErr != nil {
			continue
		}
		var tf TelemetryFrame
		if json.Unmarshal(msg.Data, &tf) == nil && tf.HasLocalPos {
			seenTel[msg.Subject] = tf.NEDXYZ[0]
		}
	}
	if seenTel["bbops.telemetry."+vkeyA] != 11 || seenTel["bbops.telemetry."+vkeyB] != 22 {
		t.Fatalf("Lane 1 subjects = %+v, want %s->11 and %s->22", seenTel, vkeyA, vkeyB)
	}

	seenEnt := map[string]string{}
	for len(seenEnt) < 2 && time.Now().Before(deadline) {
		msg, nErr := subEnt.NextMsg(300 * time.Millisecond)
		if nErr != nil {
			continue
		}
		bm, dErr := decoder.Decode(msg.Data)
		if dErr != nil {
			t.Fatalf("Decode entity upsert: %v", dErr)
		}
		snap := bm.Payload().(*uxsvocab.VehicleSnapshot)
		seenEnt[snap.EntityID()] = snap.Domain
	}
	if seenEnt["boxbotix.bbops.robotics.uxs.vehicle."+vkeyA] != uxsvocab.DomainQuadcopter ||
		seenEnt["boxbotix.bbops.robotics.uxs.vehicle."+vkeyB] != uxsvocab.DomainSurfaceBoat {
		t.Fatalf("Lane 2 SKG entities = %+v", seenEnt)
	}

	// Ambiguous bare sysid actuation lookups fail closed while ShareSnapshot selects
	// the earliest-admitted live session and key lookups isolate each vehicle.
	if _, ok := comp.ActuationTarget(1); ok {
		t.Fatal("ambiguous comp.ActuationTarget(1) succeeded")
	}
	tgtA, okA := comp.ActuationTargetByKey(vkeyA)
	tgtB, okB := comp.ActuationTargetByKey(vkeyB)
	if !okA || !okB || tgtA.Domain != uxsvocab.DomainQuadcopter || tgtB.Domain != uxsvocab.DomainSurfaceBoat {
		t.Fatalf("ActuationTargetByKey = (%+v/%v, %+v/%v)", tgtA, okA, tgtB, okB)
	}
	wantEarliestEntity := tgtA.EntityID
	if tgtB.SessionGen < tgtA.SessionGen {
		wantEarliestEntity = tgtB.EntityID
	}
	if shareSnap, _, ok := comp.ShareSnapshot(1); !ok || shareSnap.EntityID() != wantEarliestEntity {
		t.Fatalf("comp.ShareSnapshot(1) = (%+v, ok=%v), want earliest-live entity %s", shareSnap, ok, wantEarliestEntity)
	}

	ackMu.Lock()
	gotAcks := slices.Clone(acks)
	ackMu.Unlock()
	wantAck := fmt.Sprintf("%s@%s:1:400:0", vkeyB, peerB)
	if !slices.Equal(gotAcks, []string{wantAck}) {
		t.Fatalf("recorded ACKs = %v, want [%s]", gotAcks, wantAck)
	}

	// SendFrame writes through the injected DatagramTransport to the target peer.
	if err := comp.SendFrame(mavcodec.Frame{
		SystemID:    comp.GCSSysID(),
		ComponentID: mavcodec.CompIDMissionPlanner,
		Sequence:    9,
		Message:     mavcodec.Heartbeat{Type: mavcodec.MAVTypeGCS},
	}, peerB); err != nil {
		t.Fatalf("SendFrame: %v", err)
	}
	memTr.mu.Lock()
	if len(memTr.outbound) != 1 || memTr.outbound[0].peer != peerB {
		memTr.mu.Unlock()
		t.Fatalf("outbound packets = %+v, want 1 packet to %v", memTr.outbound, peerB)
	}
	memTr.mu.Unlock()
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestMaxVehicleSessionsEvictionRetiresPublisherStateAndFencesDelayedFlush(t *testing.T) {
	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}
	reg := payloadregistry.New()
	if err := uxsvocab.RegisterPayloads(reg); err != nil {
		t.Fatalf("uxsvocab.RegisterPayloads: %v", err)
	}
	decoder := message.NewDecoder(reg)

	tr, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
	if err != nil {
		t.Fatalf("NewTrackerWithTimeouts: %v", err)
	}
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	hb := makeVehicleHB(mavcodec.DomainQuadcopter, false, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeDisarmed, mavcodec.LinkTierSITLLocal, uxsvocab.HealthFlags{})

	peerA := netip.MustParseAddrPort("127.0.0.1:30000")
	admitA := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb}, peerA, t0)
	if !admitA.Accepted || admitA.SessionGen != 1 {
		t.Fatalf("admitA = %+v, want SessionGen=1", admitA)
	}
	keyA := admitA.VehicleKey
	// Advance A to rev=5 so a retained high-water mark would suppress rev=1 on re-admission!
	for step := 1; step <= 4; step++ {
		tr.IngestFrame(mavcodec.Frame{
			SystemID:    1,
			ComponentID: 1,
			Sequence:    uint8(1 + step),
			Message:     mavcodec.SysStatus{Load: uint16(100 * step)},
		}, peerA, t0.Add(time.Duration(step)*10*time.Millisecond))
	}

	blockFirstFlush := make(chan struct{})
	releaseFirstFlush := make(chan struct{})
	var mu sync.Mutex
	var deliveredForA []int
	var callNum atomic.Int32

	pub := NewPublisher(
		DefaultEntitySubject,
		func(_ context.Context, _ string, msgs [][]byte) error {
			n := callNum.Add(1)
			if n == 1 {
				close(blockFirstFlush)
				<-releaseFirstFlush
			}
			for _, raw := range msgs {
				bm, dErr := decoder.Decode(raw)
				if dErr != nil {
					t.Fatalf("Decode: %v", dErr)
				}
				snap := bm.Payload().(*uxsvocab.VehicleSnapshot)
				if snap.Endpoint == peerA.String() {
					mu.Lock()
					deliveredForA = append(deliveredForA, snap.LoopDtUs)
					mu.Unlock()
				}
			}
			return nil
		},
		tr.BuildUrgentBatch,
		tr.BuildPeriodicBatch,
		func() { t.Error("unexpected Publisher error") },
	)
	pub.SetActiveSessionGen(tr.ActiveSessionGen)
	var evictedEvents []EvictedSession
	tr.SetOnEvict(func(ev EvictedSession) {
		evictedEvents = append(evictedEvents, ev)
		pub.RetireSession(ev.VehicleKey, ev.SessionGen)
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		pub.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Start flush #1 for A (SessionGen=1, Rev=5, LoopDtUs=400) and stall inside publishBatch.
	pub.NotifyPeriodic()
	select {
	case <-blockFirstFlush:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first flush to enter publishBatch")
	}

	// Fill remaining 511 live slots (total 512 live sessions) and verify 513th live peer is refused!
	tLive := t0.Add(time.Second)
	for i := 1; i < MaxVehicleSessions; i++ {
		p := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(30000+i))
		out := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb}, p, tLive)
		if !out.Accepted {
			t.Fatalf("slot %d admission failed: %+v", i, out)
		}
	}
	overflowPeer := netip.MustParseAddrPort("127.0.0.1:39999")
	if overOut := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb}, overflowPeer, tLive); overOut.Accepted || !overOut.CountedError {
		t.Fatalf("513th admission with 512 live sessions = %+v, want refused CountedError", overOut)
	}

	// Advance clock to t0+3.5s so A (last packet t0+40ms) crosses 3s link_lost while the 511 peers at t0+1s stay live!
	lost := tr.EvaluateSilence(t0.Add(3500 * time.Millisecond))
	if len(lost) != 1 || lost[0].VehicleKey != keyA {
		t.Fatalf("EvaluateSilence(3.5s) = %+v, want only A lost", lost)
	}

	// Now admitting overflowPeer MUST evict oldest linkLost session A (SessionGen=1)!
	evictOut := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb}, overflowPeer, t0.Add(3600*time.Millisecond))
	if !evictOut.Accepted || evictOut.Evicted == nil || evictOut.Evicted.VehicleKey != keyA || evictOut.Evicted.SessionGen != 1 {
		t.Fatalf("eviction admission = %+v, want Evicted=%s gen=1", evictOut, keyA)
	}
	if len(evictedEvents) != 1 || evictedEvents[0].VehicleKey != keyA || tr.SessionCount() != MaxVehicleSessions {
		t.Fatalf("evictedEvents=%+v count=%d", evictedEvents, tr.SessionCount())
	}

	// Advance clock to t0+4.5s so the 511 peers from t0+1s go link_lost, then re-admit A at rev=1 (LoopDtUs=0)!
	_ = tr.EvaluateSilence(t0.Add(4500 * time.Millisecond))
	readmitA := tr.IngestFrame(mavcodec.Frame{SystemID: 1, ComponentID: 1, Sequence: 1, Message: hb}, peerA, t0.Add(4600*time.Millisecond))
	if !readmitA.Accepted || readmitA.SessionGen <= 1 {
		t.Fatalf("re-admit A = %+v, want new SessionGen > 1", readmitA)
	}

	// Release the delayed publishBatch completion from old A (SessionGen=1, Rev=5, LoopDtUs=400),
	// then flush periodic snapshots and verify re-admitted A's fresh Rev=1 (LoopDtUs=0) is NOT suppressed!
	close(releaseFirstFlush)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && pub.hasPending() {
		time.Sleep(5 * time.Millisecond)
	}
	pub.NotifyPeriodic()
	for time.Now().Before(deadline) {
		mu.Lock()
		got := slices.Clone(deliveredForA)
		mu.Unlock()
		if len(got) >= 2 && !pub.hasPending() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	mu.Lock()
	finalA := slices.Clone(deliveredForA)
	mu.Unlock()
	if !slices.Equal(finalA, []int{400, 0}) {
		t.Fatalf("delivered LoopDtUs history for A = %v, want [400, 0] (re-admitted Rev=1 must not be suppressed by delayed Gen=1 Rev=5 completion)", finalA)
	}
	if gotKeys := pub.ConfirmedKeyCount(); gotKeys > MaxVehicleSessions {
		t.Fatalf("Publisher.ConfirmedKeyCount() = %d, exceeds MaxVehicleSessions (%d)", gotKeys, MaxVehicleSessions)
	}
}

// spec: host-runtime / Configurable station MAVLink signing link_id and outbound GCS sysid offline validation
func TestConfigRejectsExplicitNullAndNonIntegerStationIDs(t *testing.T) {
	deps := component.Dependencies{
		NATSClient: &natsclient.Client{},
		Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
	}

	// Omitted fields select defaults (255, 1); explicit signing_link_id: 0 selects (255, 0).
	dc, err := NewComponent(json.RawMessage(`{}`), deps)
	if err != nil {
		t.Fatalf("NewComponent({}): %v", err)
	}
	if dc.GCSSysID() != 255 || dc.SigningLinkID() != 1 {
		t.Fatalf("default (GCSSysID, SigningLinkID) = (%d, %d), want (255, 1)", dc.GCSSysID(), dc.SigningLinkID())
	}

	zc, err := NewComponent(json.RawMessage(`{"signing_link_id":0}`), deps)
	if err != nil {
		t.Fatalf("NewComponent(signing_link_id=0): %v", err)
	}
	if zc.GCSSysID() != 255 || zc.SigningLinkID() != 0 {
		t.Fatalf("zero-link (GCSSysID, SigningLinkID) = (%d, %d), want (255, 0)", zc.GCSSysID(), zc.SigningLinkID())
	}

	invalidJSONs := []string{
		`{"gcs_sysid":null}`,
		`{"signing_link_id":null}`,
		`{"gcs_sysid":"250"}`,
		`{"signing_link_id":"1"}`,
		`{"gcs_sysid":true}`,
		`{"signing_link_id":false}`,
		`{"gcs_sysid":250.5}`,
		`{"signing_link_id":1.0}`,
		`{"gcs_sysid":1e2}`,
		`{"gcs_sysid":{}}`,
		`{"signing_link_id":[]}`,
	}
	for _, raw := range invalidJSONs {
		if _, err := resolveConfig(json.RawMessage(raw)); err == nil {
			t.Fatalf("resolveConfig(%s) succeeded, want error", raw)
		}
		if _, err := NewComponent(json.RawMessage(raw), deps); err == nil {
			t.Fatalf("NewComponent(%s) succeeded, want error", raw)
		}
	}
}

// spec: tak-interop / Opt-in allowlisted vehicle CoT sharing, deterministic origin UIDs, and split-horizon echo suppression
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerShareSnapshotEarliestLiveAcrossPortReconnectAndTwoLivePeers(t *testing.T) {
	newExporter := func(t *testing.T) *tak.Exporter {
		t.Helper()
		exp, err := tak.NewExporter("boxbotix", "bbops", tak.ResolvedSharingConfig{
			Enabled:      true,
			AllowSysIDs:  []uint8{1},
			MinInterval:  time.Second,
			StaleHorizon: 15 * time.Second,
		}, tak.DefaultMaxEventBytes)
		if err != nil {
			t.Fatalf("tak.NewExporter: %v", err)
		}
		return exp
	}

	t.Run("port_reconnect_after_link_loss_continues_tak_cot_export", func(t *testing.T) {
		tr, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
		if err != nil {
			t.Fatalf("NewTrackerWithTimeouts: %v", err)
		}
		exp := newExporter(t)
		now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

		peer1 := netip.MustParseAddrPort("127.0.0.1:41001")
		peer2 := netip.MustParseAddrPort("127.0.0.1:41002")
		hbQuad := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierDirectBench, uxsvocab.HealthFlags{})

		// 1) Initial port 41001 emits valid CoT XML.
		_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbQuad}, peer1, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2,
			Message: mavcodec.GlobalPositionInt{Lat: 377749000, Lon: -1224194000, Alt: 45000, Hdg: 9000},
		}, peer1, now, now)

		snap1, to1, ok1 := tr.ShareSnapshot(1)
		if !ok1 || snap1.Endpoint != peer1.String() {
			t.Fatalf("initial ShareSnapshot(1) = (%+v, %v, ok=%v), want endpoint %s", snap1, to1, ok1, peer1)
		}
		dec1, err := exp.Export(tak.ShareCandidateFromSnapshot(snap1, to1), now)
		if err != nil || dec1.Outcome != tak.ShareEmit || !strings.Contains(string(dec1.Payload), `lat="37.7749000"`) {
			t.Fatalf("initial Export = (outcome=%v err=%v payload=%s), want ShareEmit at 37.7749000", dec1.Outcome, err, string(dec1.Payload))
		}

		// 2) Port 41001 goes silent and crosses LinkTimeout -> ShareSnapshot(1) ignores linkLost session.
		now = now.Add(3500 * time.Millisecond)
		if lost := tr.EvaluateSilence(now); len(lost) != 1 {
			t.Fatalf("EvaluateSilence events = %d, want 1", len(lost))
		}
		if _, _, okLost := tr.ShareSnapshot(1); okLost {
			t.Fatal("expected ShareSnapshot(1) false when all sessions for sysid=1 are linkLost")
		}

		// 3) Vehicle returns on new source port 41002 while 41001 stays admitted as linkLost -> export resumes!
		now = now.Add(100 * time.Millisecond)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbQuad}, peer2, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2,
			Message: mavcodec.GlobalPositionInt{Lat: 377850000, Lon: -1224090000, Alt: 48000, Hdg: 12000},
		}, peer2, now, now)
		if tr.SessionCount() != 2 {
			t.Fatalf("SessionCount = %d, want 2 (lost 41001 + live 41002)", tr.SessionCount())
		}

		snap2, to2, ok2 := tr.ShareSnapshot(1)
		if !ok2 || snap2.Endpoint != peer2.String() {
			t.Fatalf("reconnect ShareSnapshot(1) = (%+v, %v, ok=%v), want live endpoint %s", snap2, to2, ok2, peer2)
		}
		dec2, err := exp.Export(tak.ShareCandidateFromSnapshot(snap2, to2), now)
		if err != nil || dec2.Outcome != tak.ShareEmit || !strings.Contains(string(dec2.Payload), `lat="37.7850000"`) {
			t.Fatalf("reconnect Export = (outcome=%v err=%v payload=%s), want ShareEmit at 37.7850000", dec2.Outcome, err, string(dec2.Payload))
		}
	})

	t.Run("two_live_peers_export_earliest_admitted_session_and_promote_next_live_on_silence", func(t *testing.T) {
		tr, err := NewTrackerWithTimeouts("boxbotix", "bbops", 3*time.Second, 10*time.Second)
		if err != nil {
			t.Fatalf("NewTrackerWithTimeouts: %v", err)
		}
		exp := newExporter(t)
		now := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)

		peerA := netip.MustParseAddrPort("127.0.0.1:42001")
		peerB := netip.MustParseAddrPort("127.0.0.1:42002")
		hbQuad := makeVehicleHB(mavcodec.DomainQuadcopter, true, mavcodec.AuthorityCompanionTeleop, mavcodec.ModeTeleopVelocity, mavcodec.LinkTierDirectBench, uxsvocab.HealthFlags{})
		hbBoat := makeVehicleHB(mavcodec.DomainSurfaceBoat, true, mavcodec.AuthorityCompanionAutonomous, mavcodec.ModeAutonomousVelocity, mavcodec.LinkTierMeshSupervisory, uxsvocab.HealthFlags{})

		// Admit peerA first (sessionGen=1), export initial position.
		_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbQuad}, peerA, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2,
			Message: mavcodec.GlobalPositionInt{Lat: 377700000, Lon: -1224100000, Alt: 30000, Hdg: 4500},
		}, peerA, now, now)
		snapInit, toInit, okInit := tr.ShareSnapshot(1)
		if !okInit || snapInit.Endpoint != peerA.String() {
			t.Fatalf("initial ShareSnapshot(1) = (%+v, ok=%v), want %s", snapInit, okInit, peerA)
		}
		if decInit, err := exp.Export(tak.ShareCandidateFromSnapshot(snapInit, toInit), now); err != nil || decInit.Outcome != tak.ShareEmit {
			t.Fatalf("initial peerA Export = (%+v, %v), want ShareEmit", decInit, err)
		}

		// Admit second live peerB with sysid=1 (sessionGen=2) while peerA stays live.
		now = now.Add(200 * time.Millisecond)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: hbBoat}, peerB, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2,
			Message: mavcodec.GlobalPositionInt{Lat: 378100000, Lon: -1224500000, Alt: 1000, Hdg: 18000},
		}, peerB, now, now)

		// Refresh both live peers > 1s later: ShareSnapshot(1) MUST deterministically select earliest-live peerA (sessionGen=1).
		now = now.Add(1100 * time.Millisecond)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 3, Message: hbQuad}, peerA, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 4,
			Message: mavcodec.GlobalPositionInt{Lat: 377710000, Lon: -1224110000, Alt: 31000, Hdg: 5000},
		}, peerA, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 3, Message: hbBoat}, peerB, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 4,
			Message: mavcodec.GlobalPositionInt{Lat: 378110000, Lon: -1224510000, Alt: 1000, Hdg: 18500},
		}, peerB, now, now)

		for i := 0; i < 32; i++ {
			snapDual, toDual, okDual := tr.ShareSnapshot(1)
			if !okDual || snapDual.Endpoint != peerA.String() || toDual != 3*time.Second {
				t.Fatalf("iter %d: dual-live ShareSnapshot(1) = (endpoint=%q to=%v ok=%v), want earliest-live %s (3s)", i, snapDual.Endpoint, toDual, okDual, peerA)
			}
		}
		snapDual, toDual, _ := tr.ShareSnapshot(1)
		decDual, err := exp.Export(tak.ShareCandidateFromSnapshot(snapDual, toDual), now)
		if err != nil || decDual.Outcome != tak.ShareEmit || !strings.Contains(string(decDual.Payload), `lat="37.7710000"`) || !strings.Contains(string(decDual.Payload), `type="a-f-A-M-F-Q"`) {
			t.Fatalf("dual-live Export = (outcome=%v err=%v payload=%s), want peerA quadcopter at 37.7710000", decDual.Outcome, err, string(decDual.Payload))
		}

		// Let earliest peerA cross its 3s bench LinkTimeout while keeping peerB live -> ShareSnapshot(1) promotes peerB!
		now = now.Add(3200 * time.Millisecond)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 5, Message: hbBoat}, peerB, now, now)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 1, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 6,
			Message: mavcodec.GlobalPositionInt{Lat: 378120000, Lon: -1224520000, Alt: 1000, Hdg: 19000},
		}, peerB, now, now)
		if lost := tr.EvaluateSilence(now); len(lost) != 1 || lost[0].Endpoint != peerA.String() {
			t.Fatalf("EvaluateSilence = %+v, want only peerA link_lost", lost)
		}

		snapFailover, toFailover, okFailover := tr.ShareSnapshot(1)
		if !okFailover || snapFailover.Endpoint != peerB.String() || toFailover != 10*time.Second {
			t.Fatalf("post-silence ShareSnapshot(1) = (endpoint=%q to=%v ok=%v), want peerB %s (10s)", snapFailover.Endpoint, toFailover, okFailover, peerB)
		}
		decFailover, err := exp.Export(tak.ShareCandidateFromSnapshot(snapFailover, toFailover), now)
		if err != nil || decFailover.Outcome != tak.ShareEmit || !strings.Contains(string(decFailover.Payload), `lat="37.8120000"`) || !strings.Contains(string(decFailover.Payload), `type="a-f-S-X"`) {
			t.Fatalf("post-silence Export = (outcome=%v err=%v payload=%s), want peerB surface-boat at 37.8120000", decFailover.Outcome, err, string(decFailover.Payload))
		}
	})
}

// spec: mavlink-ingest / Constant-predicate Graphable vehicle snapshot payload
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerAndComponentMissionIngestAndReplyRouting(t *testing.T) {
	if err := uxsvocab.Register(); err != nil {
		t.Fatalf("uxsvocab.Register: %v", err)
	}

	peerA := netip.MustParseAddrPort("127.0.0.1:24561")
	peerB := netip.MustParseAddrPort("127.0.0.1:24562")
	hbRover := makeVehicleHB(
		mavcodec.DomainRover,
		true,
		mavcodec.AuthorityCompanionAutonomous,
		mavcodec.ModeHoldPosition,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{ClockSyncLocked: true, CompanionTrunkHealthy: true},
	)

	t.Run("both #42-first and #46-first orders, reachedseq resets, steady-state 1Hz suppression, and silent restoration", func(t *testing.T) {
		tr, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		if err := tr.SetGCSSysID(250); err != nil {
			t.Fatalf("SetGCSSysID: %v", err)
		}
		base := time.Date(2026, 12, 30, 3, 0, 0, 0, time.UTC)

		// Unadmitted #42, #46, and #44 are ignored without error; echoed #43/#45 from GCS are ignored cleanly.
		for _, pre := range []mavcodec.Frame{
			{SystemID: 2, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 1, Message: mavcodec.MissionCurrent{MissionState: mavcodec.MissionStateNoMission, Total: 65535}},
			{SystemID: 2, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 2, Message: mavcodec.MissionItemReached{Seq: 0}},
			{SystemID: 2, ComponentID: mavcodec.CompIDAutopilot1, Sequence: 3, Message: mavcodec.MissionCount{TargetSystem: 250, TargetComponent: mavcodec.CompIDMissionPlanner}},
			{SystemID: 250, ComponentID: mavcodec.CompIDMissionPlanner, Sequence: 4, Message: mavcodec.MissionRequestList{TargetSystem: 2, TargetComponent: 1}},
			{SystemID: 250, ComponentID: mavcodec.CompIDMissionPlanner, Sequence: 5, Message: mavcodec.MissionClearAll{TargetSystem: 2, TargetComponent: 1}},
		} {
			out := tr.IngestFrameWithClock(pre, peerA, base, base)
			if out.Accepted || out.CountedError || out.UrgentSKGSync || len(out.Events) != 0 || out.MissionReply != nil {
				t.Fatalf("pre-admission/echoed frame %T outcome = %+v, want clean ignore", pre.Message, out)
			}
		}

		// Peer A (#46-first before any #42): marks ONLY reachedseq at Confidence=1.0 while state/seq/total stay Confidence=0.0.
		if out := tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peerA, base, base); !out.Accepted {
			t.Fatalf("admit peerA: %+v", out)
		}
		t1 := base.Add(50 * time.Millisecond)
		out46First := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionItemReached{Seq: 3},
		}, peerA, t1, t1)
		if !out46First.Accepted || !out46First.UrgentSKGSync || len(out46First.Events) != 1 ||
			out46First.Events[0].Kind != EventKindMissionItemReached ||
			out46First.Events[0].Mission == nil ||
			out46First.Events[0].Mission.ReachedSeq != 3 ||
			out46First.Events[0].Mission.State != uxsvocab.MissionStateUnknown {
			t.Fatalf("#46-first outcome = %+v", out46First)
		}
		vkeyA, _ := uxsvocab.FormatVehicleKey(peerA, 2)
		snapA, ok := tr.SnapshotByKey(vkeyA)
		if !ok || snapA.HasMission || !snapA.HasMissionReached || snapA.MissionReachedSeq != 3 {
			t.Fatalf("snapA after #46-first = %+v", snapA)
		}
		byPredA := make(map[string]message.Triple, 26)
		for _, trp := range snapA.Triples() {
			byPredA[trp.Predicate] = trp
		}
		if byPredA[uxsvocab.PredicateMissionState].Confidence != 0.0 ||
			byPredA[uxsvocab.PredicateMissionSeq].Confidence != 0.0 ||
			byPredA[uxsvocab.PredicateMissionTotal].Confidence != 0.0 ||
			byPredA[uxsvocab.PredicateMissionReachedSeq].Confidence != 1.0 ||
			byPredA[uxsvocab.PredicateMissionReachedSeq].Object != 3 {
			t.Fatalf("#46-first triples = %+v", byPredA)
		}

		// Peer B (#42-first, full lifecycle, reachedseq resets, steady-state 1Hz suppression, and link_lost restoration).
		if out := tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 3, ComponentID: 1, Sequence: 1, Message: hbRover}, peerB, base, base); !out.Accepted {
			t.Fatalf("admit peerB: %+v", out)
		}
		vkeyB, _ := uxsvocab.FormatVehicleKey(peerB, 3)

		// Invalid mission_state > 5 fails closed without mutating snapshot or advancing revision.
		bad42 := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 3, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: 6},
		}, peerB, t1, t1)
		if bad42.Accepted || !bad42.CountedError {
			t.Fatalf("mission_state=6 outcome = %+v, want CountedError", bad42)
		}
		snapBBad, _ := tr.SnapshotByKey(vkeyB)
		if snapBBad.HasMission {
			t.Fatalf("invalid #42 mutated snapB: %+v", snapBBad)
		}

		// #42-first NO_MISSION (total = 65535) marks only state/seq/total at Confidence=1.0; reachedseq stays -1 at Confidence=0.0.
		outNoMission := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 3, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: mavcodec.MissionCurrentEmptyTotal, MissionState: mavcodec.MissionStateNoMission},
		}, peerB, t1, t1)
		if !outNoMission.Accepted || !outNoMission.UrgentSKGSync || len(outNoMission.Events) != 1 ||
			outNoMission.Events[0].Kind != EventKindMissionCurrentEdge ||
			outNoMission.Events[0].Mission.State != uxsvocab.MissionStateNoMission ||
			outNoMission.Events[0].Mission.Total != 65535 ||
			outNoMission.Events[0].Mission.ReachedSeq != -1 {
			t.Fatalf("#42 NO_MISSION outcome = %+v", outNoMission)
		}

		// Flush periodic batch and confirm steady-state unchanged 1 Hz #42 emits zero events, zero UrgentSKGSync, and zero batch items!
		batch0, err := tr.BuildPeriodicBatch(nil)
		if err != nil {
			t.Fatalf("BuildPeriodicBatch: %v", err)
		}
		confirmed := make(map[string]ConfirmedRevision, len(batch0))
		for _, item := range batch0 {
			confirmed[item.VehicleKey] = ConfirmedRevision{SessionGen: item.SessionGen, Rev: item.Rev}
		}
		t2 := t1.Add(time.Second)
		outSteady := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 3, ComponentID: 1, Sequence: 3,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: mavcodec.MissionCurrentEmptyTotal, MissionState: mavcodec.MissionStateNoMission},
		}, peerB, t2, t2)
		if !outSteady.Accepted || outSteady.UrgentSKGSync || outSteady.Telemetry != nil || len(outSteady.Events) != 0 {
			t.Fatalf("steady-state unchanged #42 outcome = %+v, want zero events/urgent/telemetry", outSteady)
		}
		if batchSteady, bErr := tr.BuildPeriodicBatch(confirmed); bErr != nil || len(batchSteady) != 0 {
			t.Fatalf("steady-state unchanged #42 bumped revision: batch=%+v err=%v", batchSteady, bErr)
		}

		// Drive silent -> link_lost -> unchanged #42 restores session with ONLY link_restored + SKG refresh (no mission_current_edge!).
		tSilent := t2.Add(4 * time.Second)
		if lost := tr.EvaluateSilence(tSilent); len(lost) == 0 {
			t.Fatal("expected link_lost after 4s silence")
		}
		tRestore := tSilent.Add(100 * time.Millisecond)
		outRestored := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 3, ComponentID: 1, Sequence: 1,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: mavcodec.MissionCurrentEmptyTotal, MissionState: mavcodec.MissionStateNoMission},
		}, peerB, tRestore, tRestore)
		if !outRestored.Accepted || !outRestored.UrgentSKGSync || len(outRestored.Events) != 1 || outRestored.Events[0].Kind != EventKindLinkRestored {
			t.Fatalf("unchanged #42 after link_lost outcome = %+v, want ONLY link_restored + UrgentSKGSync", outRestored)
		}
		batchRestore, err := tr.BuildPeriodicBatch(confirmed)
		if err != nil || len(batchRestore) != 1 || batchRestore[0].VehicleKey != vkeyB {
			t.Fatalf("unchanged #42 restoration batch = (%+v, %v), want 1 refreshed peerB item", batchRestore, err)
		}

		// Transition NOT_STARTED -> ACTIVE -> #46(0) -> PAUSED -> ACTIVE (preserves reachedseq=0) -> #46(1) -> COMPLETE -> ACTIVE (resets reachedseq=-1) -> NOT_STARTED (resets) -> NO_MISSION (resets).
		curT := tRestore
		step42 := func(seq uint8, wpSeq, total uint16, state uint8) IngestOutcome {
			curT = curT.Add(50 * time.Millisecond)
			return tr.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 3, ComponentID: 1, Sequence: seq,
				Message: mavcodec.MissionCurrent{Seq: wpSeq, Total: total, MissionState: state},
			}, peerB, curT, curT)
		}
		step46 := func(seq uint8, reached uint16) IngestOutcome {
			curT = curT.Add(50 * time.Millisecond)
			return tr.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 3, ComponentID: 1, Sequence: seq,
				Message: mavcodec.MissionItemReached{Seq: reached},
			}, peerB, curT, curT)
		}

		_ = step42(2, 0, 2, mavcodec.MissionStateNotStarted)
		_ = step42(3, 0, 2, mavcodec.MissionStateActive)
		_ = step46(4, 0)
		_ = step42(5, 1, 2, mavcodec.MissionStatePaused)
		_ = step42(6, 1, 2, mavcodec.MissionStateActive)
		snapPausedResume, _ := tr.SnapshotByKey(vkeyB)
		if !snapPausedResume.HasMissionReached || snapPausedResume.MissionReachedSeq != 0 {
			t.Fatalf("paused <-> active lost reachedseq: %+v", snapPausedResume)
		}
		_ = step46(7, 1)
		_ = step42(8, 1, 2, mavcodec.MissionStateComplete)
		snapComplete, _ := tr.SnapshotByKey(vkeyB)
		if !snapComplete.HasMissionReached || snapComplete.MissionReachedSeq != 1 || snapComplete.MissionState != uxsvocab.MissionStateComplete {
			t.Fatalf("complete state = %+v", snapComplete)
		}
		triplesComplete := snapComplete.Triples()

		// Restart COMPLETE -> ACTIVE must reset HasMissionReached=false, reachedseq=-1 with monotonic timestamp accepted by ReplaceBySource.
		outRestart := step42(9, 0, 2, mavcodec.MissionStateActive)
		if !outRestart.Accepted || len(outRestart.Events) != 1 || outRestart.Events[0].Mission.ReachedSeq != -1 {
			t.Fatalf("complete -> active outcome = %+v", outRestart)
		}
		snapRestart, _ := tr.SnapshotByKey(vkeyB)
		if snapRestart.HasMissionReached || snapRestart.MissionReachedSeq != -1 {
			t.Fatalf("complete -> active failed to reset reachedseq: %+v", snapRestart)
		}
		repRestart := graph.ReplaceBySource(triplesComplete, snapRestart.Triples())
		if len(repRestart.Stale) != 0 {
			t.Fatalf("ReplaceBySource rejected complete->active reachedseq reset: %+v", repRestart.Stale)
		}

		// Re-reach 0, then NOT_STARTED resets reachedseq; re-reach 0, then NO_MISSION resets reachedseq.
		_ = step46(10, 0)
		_ = step42(11, 0, 2, mavcodec.MissionStateNotStarted)
		if s, _ := tr.SnapshotByKey(vkeyB); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("not-started failed to reset reachedseq: %+v", s)
		}
		_ = step46(12, 0)
		_ = step42(13, 0, 65535, mavcodec.MissionStateNoMission)
		if s, _ := tr.SnapshotByKey(vkeyB); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("no-mission failed to reset reachedseq: %+v", s)
		}

		// Addressing & sequence metadata on #44/#47/#51/#73 replies.
		// Wrong target_system (255 != 250) or wrong target_component (99 != 190) are ignored cleanly.
		for _, ignored := range []mavcodec.Message{
			mavcodec.MissionCount{Count: 2, TargetSystem: 255, TargetComponent: mavcodec.CompIDMissionPlanner},
			mavcodec.MissionAck{TargetSystem: 250, TargetComponent: 99},
			mavcodec.MissionRequestInt{Seq: 0, TargetSystem: 255, TargetComponent: mavcodec.CompIDMissionPlanner},
			mavcodec.MissionItemInt{Seq: 0, TargetSystem: 250, TargetComponent: 42},
		} {
			curT = curT.Add(10 * time.Millisecond)
			out := tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 3, ComponentID: 1, Sequence: 14, Message: ignored}, peerB, curT, curT)
			if out.Accepted || out.CountedError || out.MissionReply != nil {
				t.Fatalf("off-target %T outcome = %+v, want ignored", ignored, out)
			}
		}

		// Addressed replies (#44, #51, #73, #47) deliver MissionReplyFrame and track SeqGapCount/OrderUncertain.
		outCount := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 3, ComponentID: 1, Sequence: 14,
			Message: mavcodec.MissionCount{Count: 2, TargetSystem: 250, TargetComponent: mavcodec.CompIDMissionPlanner},
		}, peerB, curT, curT)
		if !outCount.Accepted || outCount.MissionReply == nil || outCount.MissionReply.OrderUncertain || outCount.MissionReply.SeqGapCount != 0 {
			t.Fatalf("addressed #44 outcome = %+v", outCount)
		}
		// Skip sequence 15 (send 16) -> SeqGapCount increments to 1, OrderUncertain remains false (delta=2 <= 64).
		outReq := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 3, ComponentID: 1, Sequence: 16,
			Message: mavcodec.MissionRequestInt{Seq: 0, TargetSystem: 250, TargetComponent: mavcodec.CompIDMissionPlanner},
		}, peerB, curT, curT)
		if !outReq.Accepted || outReq.MissionReply == nil || outReq.MissionReply.OrderUncertain || outReq.MissionReply.SeqGapCount != 1 {
			t.Fatalf("gapped #51 outcome = %+v", outReq)
		}
		// Unconfirmed gap delta (seq=116 from 16 -> delta=100 in 65..247) -> OrderUncertain=true.
		outGapItem := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 3, ComponentID: 1, Sequence: 116,
			Message: mavcodec.MissionItemInt{Seq: 0, TargetSystem: 250, TargetComponent: mavcodec.CompIDMissionPlanner},
		}, peerB, curT, curT)
		if !outGapItem.Accepted || outGapItem.MissionReply == nil || !outGapItem.MissionReply.OrderUncertain {
			t.Fatalf("100-delta #73 outcome = %+v, want OrderUncertain=true", outGapItem)
		}

		// Wrap-around HasUnseenPriorWrap / PriorWrapOrder & >256-packet backward-reorder seenSeqOrder updates:
		// Admit fresh vehicle #4 on peerA, hold back slot seq=35 while advancing >256 packets, and verify:
		//  1) 192..255-lagged reply on unseen seq=35 (delta in 1..64) reports HasUnseenPriorWrap=true, PriorWrapOrder=35,
		//     and does NOT jump seqStreamPos when delta > 1;
		//  2) an already-seen slot from the prior wrap (seq=36) reports HasUnseenPriorWrap=false;
		//  3) a backward-reordered telemetry packet in cycle 2 (>256) updates seenSeqOrder[seq] across cycles so cycle 3
		//     sees HasUnseenPriorWrap=false on that reordered slot.
		trWrap, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker wrap: %v", err)
		}
		wrapT := curT
		_ = trWrap.IngestFrameWithClock(mavcodec.Frame{SystemID: 4, ComponentID: 1, Sequence: 1, Message: hbRover}, peerA, wrapT, wrapT)
		for pos := 2; pos <= 260; pos++ {
			seq := uint8(pos)
			if pos == 35 {
				continue // Leave position 35 (seq=35) unseen in cycle 1!
			}
			wrapT = wrapT.Add(5 * time.Millisecond)
			_ = trWrap.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 4, ComponentID: 1, Sequence: seq,
				Message: mavcodec.AttitudeQuaternion{Q1: 1},
			}, peerA, wrapT, wrapT)
		}
		// At pos=260 (lastStreamSeq=4), seq=35 has delta=31 (<= 64, fwdPos=291, prevPos=35 unseen):
		// HasUnseenPriorWrap MUST be true with PriorWrapOrder=35, and StreamHeadBefore=260 MUST NOT jump to 291!
		wrapT = wrapT.Add(5 * time.Millisecond)
		outUnseenWrap := trWrap.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 4, ComponentID: 1, Sequence: 35,
			Message: mavcodec.MissionCount{Count: 0, TargetSystem: DefaultGCSSysID, TargetComponent: mavcodec.CompIDMissionPlanner},
		}, peerA, wrapT, wrapT)
		if !outUnseenWrap.Accepted || outUnseenWrap.MissionReply == nil ||
			!outUnseenWrap.MissionReply.HasUnseenPriorWrap ||
			outUnseenWrap.MissionReply.PriorWrapOrder != 35 ||
			outUnseenWrap.MissionReply.StreamHeadBefore != 260 {
			t.Fatalf("unseen prior wrap #44 outcome = %+v, want HasUnseenPriorWrap=true PriorWrapOrder=35 StreamHeadBefore=260", outUnseenWrap.MissionReply)
		}
		if tgt4, ok := trWrap.ActuationTarget(4); !ok || tgt4.PacketOrder != 260 {
			t.Fatalf("unseen prior wrap delta=31 jumped seqStreamPos: got PacketOrder=%d, want 260", tgt4.PacketOrder)
		}

		// Advance normally to pos=291 (seq=35 seen in cycle 2), skip pos=296 (seq=40) and deliver pos=297 (seq=41) first,
		// then deliver backward-reordered pos=296 (seq=40) in cycle 2 (updating seenSeqOrder[40] from 40 -> 296!).
		for pos := 261; pos <= 295; pos++ {
			wrapT = wrapT.Add(5 * time.Millisecond)
			_ = trWrap.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 4, ComponentID: 1, Sequence: uint8(pos),
				Message: mavcodec.AttitudeQuaternion{Q1: 1},
			}, peerA, wrapT, wrapT)
		}
		// At pos=291 (seq=35), next reply at pos=296 (seq=40, wait: first check seen seq=36 at pos=292 had seenSeqOrder[36]=36).
		wrapT = wrapT.Add(5 * time.Millisecond)
		_ = trWrap.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 4, ComponentID: 1, Sequence: uint8(297 & 0xff),
			Message: mavcodec.AttitudeQuaternion{Q1: 1},
		}, peerA, wrapT, wrapT)
		wrapT = wrapT.Add(2 * time.Millisecond)
		_ = trWrap.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 4, ComponentID: 1, Sequence: uint8(296 & 0xff),
			Message: mavcodec.AttitudeQuaternion{Q1: 1},
		}, peerA, wrapT, wrapT)
		// Now advance 255 more packets to pos=551 (seq=uint8(551&0xff)=39), and deliver fresh mission reply at pos=552 (seq=40, delta=1):
		// Because backward-reordered pos=296 updated seenSeqOrder[40]=296 (== 552-256), HasUnseenPriorWrap MUST be false!
		for pos := 298; pos <= 551; pos++ {
			wrapT = wrapT.Add(5 * time.Millisecond)
			_ = trWrap.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 4, ComponentID: 1, Sequence: uint8(pos),
				Message: mavcodec.AttitudeQuaternion{Q1: 1},
			}, peerA, wrapT, wrapT)
		}
		wrapT = wrapT.Add(5 * time.Millisecond)
		outReorderedSeen := trWrap.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 4, ComponentID: 1, Sequence: uint8(552 & 0xff),
			Message: mavcodec.MissionCount{Count: 1, TargetSystem: DefaultGCSSysID, TargetComponent: mavcodec.CompIDMissionPlanner},
		}, peerA, wrapT, wrapT)
		if !outReorderedSeen.Accepted || outReorderedSeen.MissionReply == nil || outReorderedSeen.MissionReply.HasUnseenPriorWrap {
			t.Fatalf("cycle-3 reply after cycle-2 backward-reordered telemetry = %+v, want HasUnseenPriorWrap=false", outReorderedSeen.MissionReply)
		}
	})

	t.Run("signed Component routes verified #44/#47/#51/#73 replies with SigTimestamp and returns outbound SendFrameWithTimestamp", func(t *testing.T) {
		srv, err := natsserver.NewServer(&natsserver.Options{
			Host:      "127.0.0.1",
			Port:      -1,
			NoLog:     true,
			NoSigs:    true,
			JetStream: true,
			StoreDir:  t.TempDir(),
		})
		if err != nil {
			t.Fatalf("natsserver.NewServer: %v", err)
		}
		srv.Start()
		if !srv.ReadyForConnections(5 * time.Second) {
			t.Fatal("NATS server not ready")
		}
		t.Cleanup(srv.Shutdown)

		nc, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithMaxReconnects(0))
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if err := nc.Connect(context.Background()); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		t.Cleanup(func() { _ = nc.Close(context.Background()) })
		if _, err := nc.CreateStream(context.Background(), jetstream.StreamConfig{
			Name:     "ENTITY",
			Subjects: []string{"entity.>"},
			Storage:  jetstream.MemoryStorage,
			MaxAge:   time.Hour,
			MaxBytes: 16 << 20,
			Discard:  jetstream.DiscardOld,
		}); err != nil {
			t.Fatalf("CreateStream: %v", err)
		}

		comp, err := NewComponent(json.RawMessage(`{"skg_hz":5,"link_timeout_ms":500,"gcs_sysid":255,"signing_link_id":3}`), component.Dependencies{
			NATSClient: nc,
			Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
		})
		if err != nil {
			t.Fatalf("NewComponent: %v", err)
		}
		key, err := mavcodec.NewSigningKey(bytes.Repeat([]byte{0x4B}, mavcodec.SigningKeySize))
		if err != nil {
			t.Fatalf("NewSigningKey: %v", err)
		}
		wmStore, err := OpenSigningWatermarkStore(filepath.Join(t.TempDir(), "wm.json"))
		if err != nil {
			t.Fatalf("OpenSigningWatermarkStore: %v", err)
		}
		if err := comp.ConfigureSigning(SigningConfig{
			Key:      key,
			LinkID:   3,
			GCSSysID: 255,
			Store:    wmStore,
		}); err != nil {
			t.Fatalf("ConfigureSigning: %v", err)
		}
		memTr := newInMemoryDatagramTransport(netip.MustParseAddrPort("127.0.0.1:14550"))
		comp.testTransport = memTr

		replyCh := make(chan MissionReplyFrame, 8)
		comp.SetMissionReplyCallback(func(r MissionReplyFrame) {
			replyCh <- r
		})

		if err := comp.Initialize(); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		if err := comp.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = comp.Stop(context.Background()) }()

		nowTicks, err := mavcodec.SigningTimestampFromTime(time.Now().UTC())
		if err != nil {
			t.Fatalf("SigningTimestampFromTime: %v", err)
		}
		rawHB, err := mavcodec.EncodeSignedFrame(mavcodec.Frame{
			Sequence: 1, SystemID: 2, ComponentID: 1, Message: hbRover,
		}, key, 1, nowTicks)
		if err != nil {
			t.Fatalf("EncodeSignedFrame(HB): %v", err)
		}
		memTr.Inject(peerA, rawHB)

		rawAck, err := mavcodec.EncodeSignedFrame(mavcodec.Frame{
			Sequence: 2, SystemID: 2, ComponentID: 1,
			Message: mavcodec.MissionAck{
				TargetSystem:    255,
				TargetComponent: mavcodec.CompIDMissionPlanner,
				Type:            mavcodec.MAVMissionAccepted,
			},
		}, key, 1, nowTicks+10)
		if err != nil {
			t.Fatalf("EncodeSignedFrame(MissionAck): %v", err)
		}
		memTr.Inject(peerA, rawAck)

		select {
		case got := <-replyCh:
			if !got.Signed || got.SigTimestamp != nowTicks+10 || got.SysID != 2 {
				t.Fatalf("signed MissionReplyFrame = %+v, want Signed=true SigTimestamp=%d", got, nowTicks+10)
			}
			tgt, ok := comp.ActuationTargetByKey(got.VehicleKey)
			if !ok || tgt.LastInboundSigTimestamp != nowTicks+10 {
				t.Fatalf("ActuationTarget LastInboundSigTimestamp = (%+v, ok=%v), want %d", tgt, ok, nowTicks+10)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for signed MissionReplyFrame")
		}

		outTs, outSigned, err := comp.SendFrameWithTimestamp(mavcodec.Frame{
			Sequence:    1,
			SystemID:    255,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message:     mavcodec.MissionRequestList{TargetSystem: 2, TargetComponent: 1},
		}, peerA)
		if err != nil || !outSigned || outTs == 0 {
			t.Fatalf("SendFrameWithTimestamp = (ts=%d signed=%v err=%v), want non-zero signed timestamp", outTs, outSigned, err)
		}
	})
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestTrackerCommandAckSequenceGapCountParity(t *testing.T) {
	tracker, err := NewTracker("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("NewTracker: %v", err)
	}
	peer := netip.MustParseAddrPort("127.0.0.1:45299")
	now := time.Date(2026, 12, 31, 15, 30, 0, 0, time.UTC)

	hb := makeVehicleHB(
		mavcodec.DomainQuadcopter,
		true,
		mavcodec.AuthorityCompanionTeleop,
		mavcodec.ModeTeleopVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{
			ClockSyncLocked:       true,
			CRSFLinkHealthy:       true,
			CompanionTrunkHealthy: true,
		},
	)
	if out := tracker.IngestFrame(mavcodec.Frame{Sequence: 40, SystemID: 1, ComponentID: 1, Message: hb}, peer, now); !out.Accepted {
		t.Fatalf("admit HB rejected: %+v", out)
	}

	// 1) Sequential #77 at seq=41 (delta=1): SeqGapCount remains 0.
	now = now.Add(5 * time.Millisecond)
	_ = tracker.IngestFrame(mavcodec.Frame{
		Sequence: 41, SystemID: 1, ComponentID: 1,
		Message: mavcodec.CommandAck{Command: mavcodec.MAVCmdUser1, Result: mavcodec.MAVResultAccepted},
	}, peer, now)
	if tgt, _ := tracker.ActuationTarget(1); tgt.SeqGapCount != 0 || tgt.PacketOrder != 2 || tgt.LastAckOrder != 2 {
		t.Fatalf("after sequential #77 at seq=41: tgt=%+v, want SeqGapCount=0 PacketOrder=2 LastAckOrder=2", tgt)
	}

	// 2) Duplicate #77 at seq=41: suppressed without mutating SeqGapCount or PacketOrder.
	now = now.Add(2 * time.Millisecond)
	_ = tracker.IngestFrame(mavcodec.Frame{
		Sequence: 41, SystemID: 1, ComponentID: 1,
		Message: mavcodec.CommandAck{Command: mavcodec.MAVCmdUser1, Result: mavcodec.MAVResultAccepted},
	}, peer, now)
	if tgt, _ := tracker.ActuationTarget(1); tgt.SeqGapCount != 0 || tgt.PacketOrder != 2 {
		t.Fatalf("after duplicate #77 at seq=41: tgt=%+v, want SeqGapCount=0 PacketOrder=2", tgt)
	}

	// 3) #77 skipping seq=42 -> arrives at seq=43 (delta=2 in 2..64): SeqGapCount increments 0 -> 1.
	now = now.Add(5 * time.Millisecond)
	_ = tracker.IngestFrame(mavcodec.Frame{
		Sequence: 43, SystemID: 1, ComponentID: 1,
		Message: mavcodec.CommandAck{Command: mavcodec.MAVCmdUser1, Result: mavcodec.MAVResultAccepted},
	}, peer, now)
	if tgt, _ := tracker.ActuationTarget(1); tgt.SeqGapCount != 1 || tgt.PacketOrder != 4 || tgt.LastAckOrder != 4 {
		t.Fatalf("after 1-packet-gap #77 at seq=43: tgt=%+v, want SeqGapCount=1 PacketOrder=4 LastAckOrder=4", tgt)
	}

	// 4) #77 opening a 65..128 pending gap (seq=115, delta=72): SeqGapCount increments 1 -> 2 and PacketOrder stays 4 (< LastAckOrder=76).
	now = now.Add(5 * time.Millisecond)
	_ = tracker.IngestFrame(mavcodec.Frame{
		Sequence: 115, SystemID: 1, ComponentID: 1,
		Message: mavcodec.CommandAck{Command: mavcodec.MAVCmdNavLoiterUnlim, Result: mavcodec.MAVResultAccepted},
	}, peer, now)
	if tgt, _ := tracker.ActuationTarget(1); tgt.SeqGapCount != 2 || tgt.PacketOrder != 4 || tgt.LastAckOrder != 76 {
		t.Fatalf("after pending-gap #77 at seq=115: tgt=%+v, want SeqGapCount=2 PacketOrder=4 LastAckOrder=76", tgt)
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestTrackerMissionProgressExpiryResetAndBounds(t *testing.T) {
	peer := netip.MustParseAddrPort("127.0.0.1:18551")
	vkey, err := uxsvocab.FormatVehicleKey(peer, 2)
	if err != nil {
		t.Fatalf("FormatVehicleKey: %v", err)
	}
	hbRover := makeVehicleHB(
		mavcodec.DomainRover,
		true,
		mavcodec.AuthorityCompanionAutonomous,
		mavcodec.ModeAutonomousVelocity,
		mavcodec.LinkTierSITLLocal,
		uxsvocab.HealthFlags{
			ClockSyncLocked:       true,
			CRSFLinkHealthy:       true,
			CompanionTrunkHealthy: true,
		},
	)
	hbSupervisory := makeVehicleHB(
		mavcodec.DomainRover,
		true,
		mavcodec.AuthorityCompanionAutonomous,
		mavcodec.ModeHoldPosition,
		mavcodec.LinkTierMeshSupervisory,
		uxsvocab.HealthFlags{
			ClockSyncLocked:       true,
			CRSFLinkHealthy:       true,
			CompanionTrunkHealthy: true,
		},
	)

	t.Run("three-second #42 expiry across sweeps, packet handlers, link_lost preservation, and ReplaceBySource", func(t *testing.T) {
		tr, err := NewTrackerWithTimeouts("boxbotix", "bbops", 500*time.Millisecond, 10*time.Second)
		if err != nil {
			t.Fatalf("NewTrackerWithTimeouts: %v", err)
		}
		base := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
		if out := tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbSupervisory}, peer, base, base); !out.Accepted {
			t.Fatalf("admit supervisory peer: %+v", out)
		}
		t42 := base.Add(100 * time.Millisecond)
		if out := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 1, Total: 4, MissionState: mavcodec.MissionStateActive},
		}, peer, t42, t42); !out.Accepted {
			t.Fatalf("ingest #42: %+v", out)
		}
		if out := tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 3,
			Message: mavcodec.MissionItemReached{Seq: 0},
		}, peer, t42.Add(10*time.Millisecond), t42.Add(10*time.Millisecond)); !out.Accepted {
			t.Fatalf("ingest #46(0): %+v", out)
		}

		// Steady 1 Hz unchanged #42 refreshes liveness past the configured 500 ms linkTimeout and 3 s initial deadline
		// without advancing MissionObservedUnixNs, emitting events, or incrementing SKG revision.
		batchInit, err := tr.BuildPeriodicBatch(nil)
		if err != nil || len(batchInit) != 1 {
			t.Fatalf("initial BuildPeriodicBatch = (%+v, %v), want 1 item", batchInit, err)
		}
		confirmed := map[string]ConfirmedRevision{
			vkey: {SessionGen: batchInit[0].SessionGen, Rev: batchInit[0].Rev},
		}
		var latestSteady time.Time
		for sec := 1; sec <= 4; sec++ {
			latestSteady = t42.Add(time.Duration(sec) * time.Second)
			out := tr.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: uint8(3 + sec),
				Message: mavcodec.MissionCurrent{Seq: 1, Total: 4, MissionState: mavcodec.MissionStateActive},
			}, peer, latestSteady, latestSteady)
			if !out.Accepted || out.UrgentSKGSync || len(out.Events) != 0 {
				t.Fatalf("steady #42 at +%ds = %+v, want quiet liveness refresh", sec, out)
			}
			if b, bErr := tr.BuildPeriodicBatch(confirmed); bErr != nil || len(b) != 0 {
				t.Fatalf("steady #42 at +%ds bumped revision: (%+v, %v)", sec, b, bErr)
			}
			snap, _ := tr.SnapshotByKey(vkey)
			if !snap.HasMission || snap.MissionObservedUnixNs != t42.UnixNano() {
				t.Fatalf("steady #42 mutated HasMission/MissionObservedUnixNs: %+v", snap)
			}
		}

		// Out-of-order older monoSample on #42 MUST NOT move lastMissionCurrentAt backward.
		olderMono := latestSteady.Add(-2 * time.Second)
		_ = tr.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 8,
			Message: mavcodec.MissionCurrent{Seq: 1, Total: 4, MissionState: mavcodec.MissionStateActive},
		}, peer, latestSteady, olderMono)

		// 3 s - 1 ns after latestSteady: HasMission survives and EvaluateSilence produces zero events and zero rev bump.
		almostExpired := latestSteady.Add(3*time.Second - time.Nanosecond)
		if evs := tr.EvaluateSilence(almostExpired); len(evs) != 0 {
			t.Fatalf("EvaluateSilence(3s-1ns) events = %+v, want empty", evs)
		}
		snapBefore, _ := tr.SnapshotByKey(vkey)
		if !snapBefore.HasMission || snapBefore.MissionState != uxsvocab.MissionStateActive || snapBefore.MissionSeq != 1 || snapBefore.MissionTotal != 4 {
			t.Fatalf("HasMission expired 1ns early: %+v", snapBefore)
		}
		if b, bErr := tr.BuildPeriodicBatch(confirmed); bErr != nil || len(b) != 0 {
			t.Fatalf("EvaluateSilence(3s-1ns) bumped rev: (%+v, %v)", b, bErr)
		}
		storedTriples := graph.ReplaceBySource(nil, snapBefore.Triples()).Triples

		// Exact 3 s after latestSteady on live mesh-supervisory link (with backward NTP wall clock to prove monotonicDomainObsNs):
		// HasMission drops to false ("unknown", 0, 0 at Confidence = 0.0), ObservedAt stays frozen, HasMissionReached stays intact,
		// zero synthetic Lane 3 event is emitted, and BuildPeriodicBatch flushes exactly once.
		exactExpiredMono := latestSteady.Add(3 * time.Second)
		ntpBackWall := t42.Add(-500 * time.Millisecond)
		if evs := tr.evaluateSilenceAt(ntpBackWall, exactExpiredMono); len(evs) != 0 {
			t.Fatalf("EvaluateSilence(3s) emitted synthetic event: %+v", evs)
		}
		if tr.IsLinkLostByKey(vkey) {
			t.Fatal("mesh-supervisory session marked link_lost before 10s supervisory timeout")
		}
		snapExpired, _ := tr.SnapshotByKey(vkey)
		if snapExpired.HasMission ||
			snapExpired.MissionState != uxsvocab.MissionStateUnknown ||
			snapExpired.MissionSeq != 0 ||
			snapExpired.MissionTotal != 0 ||
			snapExpired.MissionObservedUnixNs != t42.UnixNano() ||
			!snapExpired.ObservedAt.Equal(snapBefore.ObservedAt) ||
			!snapExpired.HasMissionReached ||
			snapExpired.MissionReachedSeq != 0 {
			t.Fatalf("snap after 3s #42 expiry = %+v, want HasMission=false sentinels + frozen ObservedAt + preserved reachedseq=0", snapExpired)
		}
		batchExp, err := tr.BuildPeriodicBatch(confirmed)
		if err != nil || len(batchExp) != 1 {
			t.Fatalf("BuildPeriodicBatch after 3s expiry = (%+v, %v), want 1 item", batchExp, err)
		}
		confirmed[vkey] = ConfirmedRevision{SessionGen: batchExp[0].SessionGen, Rev: batchExp[0].Rev}
		// Repeated EvaluateSilence after expiry must not re-upsert.
		if evs := tr.EvaluateSilence(exactExpiredMono.Add(500 * time.Millisecond)); len(evs) != 0 {
			t.Fatalf("post-expiry EvaluateSilence events = %+v", evs)
		}
		if b, bErr := tr.BuildPeriodicBatch(confirmed); bErr != nil || len(b) != 0 {
			t.Fatalf("post-expiry EvaluateSilence re-upserted: (%+v, %v)", b, bErr)
		}
		rep := graph.ReplaceBySource(storedTriples, snapExpired.Triples())
		if len(rep.Stale) != 0 {
			t.Fatalf("ReplaceBySource rejected expired HasMission triples as stale: %+v", rep.Stale)
		}
		for _, trp := range rep.Triples {
			switch trp.Predicate {
			case uxsvocab.PredicateMissionState:
				if trp.Confidence != 0.0 || trp.Object != uxsvocab.MissionStateUnknown {
					t.Fatalf("merged uxs.mission.state = %+v, want unknown @ Confidence=0", trp)
				}
			case uxsvocab.PredicateMissionSeq, uxsvocab.PredicateMissionTotal:
				if trp.Confidence != 0.0 || trp.Object != 0 {
					t.Fatalf("merged %s = %+v, want 0 @ Confidence=0", trp.Predicate, trp)
				}
			case uxsvocab.PredicateMissionReachedSeq:
				if trp.Confidence != 1.0 || trp.Object != 0 {
					t.Fatalf("merged uxs.mission.reachedseq = %+v, want 0 @ Confidence=1", trp)
				}
			}
		}

		// Total link_lost silence preserves frozen HasMission=true snapshot; unchanged #42 restoration keeps HasMission=true
		// with ONLY link_restored, whereas non-#42 restoration >= 3s after last #42 expires HasMission=false.
		trLost, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		_ = trLost.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, base, base)
		_ = trLost.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 2, Total: 5, MissionState: mavcodec.MissionStateActive},
		}, peer, base.Add(10*time.Millisecond), base.Add(10*time.Millisecond))
		preSilentSnap, _ := trLost.SnapshotByKey(vkey)
		tLost := base.Add(4 * time.Second)
		if lost := trLost.EvaluateSilence(tLost); len(lost) != 1 || lost[0].Kind != EventKindLinkLost {
			t.Fatalf("EvaluateSilence(4s) = %+v, want link_lost", lost)
		}
		if gotSilent, _ := trLost.SnapshotByKey(vkey); gotSilent != preSilentSnap {
			t.Fatalf("total link_lost mutated frozen snapshot:\ngot =%+v\nwant=%+v", gotSilent, preSilentSnap)
		}
		// Rejected frame during link_lost must not mutate frozen snapshot or expire HasMission.
		badNaN := trLost.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 3,
			Message: mavcodec.LocalPositionNED{X: float32(math.NaN())},
		}, peer, tLost.Add(10*time.Millisecond), tLost.Add(10*time.Millisecond))
		if badNaN.Accepted || !badNaN.CountedError {
			t.Fatalf("NaN #32 outcome = %+v, want CountedError", badNaN)
		}
		if gotAfterBad, _ := trLost.SnapshotByKey(vkey); gotAfterBad != preSilentSnap {
			t.Fatalf("rejected packet mutated snapshot: %+v", gotAfterBad)
		}
		// Restore with non-#42 heartbeat at +4.1s (>= 3s since last #42): expires HasMission=false.
		tRestoreHB := tLost.Add(100 * time.Millisecond)
		outRestoreHB := trLost.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 3, Message: hbRover,
		}, peer, tRestoreHB, tRestoreHB)
		if !outRestoreHB.Accepted {
			t.Fatalf("restore HB rejected: %+v", outRestoreHB)
		}
		if s, _ := trLost.SnapshotByKey(vkey); s.HasMission || s.MissionState != uxsvocab.MissionStateUnknown || s.MissionObservedUnixNs != tRestoreHB.UnixNano() {
			t.Fatalf("non-#42 restoration >=3s failed to expire HasMission: %+v", s)
		}

		// Verify every accepted non-#42 handler expires stale HasMission at exact 3s boundary (and #253 keeps UrgentSKGSync=false).
		handlerCases := []struct {
			name       string
			viaLost    bool
			msg        mavcodec.Message
			wantUrgent bool
		}{
			{name: "heartbeat_live", msg: hbRover, wantUrgent: false},
			{name: "sys_status", msg: mavcodec.SysStatus{Load: 120}, wantUrgent: false},
			{name: "attitude_quaternion", msg: mavcodec.AttitudeQuaternion{Q1: 1}, wantUrgent: false},
			{name: "local_position_ned", msg: mavcodec.LocalPositionNED{X: 1, Y: 2, Z: -1}, wantUrgent: false},
			{name: "global_position_int", msg: mavcodec.GlobalPositionInt{Lat: 377749000, Lon: -1224194000, Alt: 10000, Hdg: 9000}, wantUrgent: false},
			{name: "mission_item_reached_live", msg: mavcodec.MissionItemReached{Seq: 5}, wantUrgent: true},
			{name: "mission_item_reached_was_lost", viaLost: true, msg: mavcodec.MissionItemReached{Seq: 1}, wantUrgent: true},
			{name: "mission_reply_count", msg: mavcodec.MissionCount{Count: 2, TargetSystem: DefaultGCSSysID, TargetComponent: mavcodec.CompIDMissionPlanner}, wantUrgent: false},
			{name: "command_ack", msg: mavcodec.CommandAck{Command: mavcodec.MAVCmdMissionStart, Result: mavcodec.MAVResultAccepted, TargetSystem: DefaultGCSSysID}, wantUrgent: false},
			{name: "statustext_live", msg: mavcodec.StatusText{Severity: 6, Text: "mesh"}, wantUrgent: false},
		}
		for _, tc := range handlerCases {
			trH, hErr := NewTracker("boxbotix", "bbops")
			if hErr != nil {
				t.Fatalf("%s NewTracker: %v", tc.name, hErr)
			}
			_ = trH.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, base, base)
			tM := base.Add(100 * time.Millisecond)
			_ = trH.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: 2,
				Message: mavcodec.MissionCurrent{Seq: 1, Total: 2, MissionState: mavcodec.MissionStateActive},
			}, peer, tM, tM)
			seqNext := uint8(3)
			if tc.viaLost {
				if evs := trH.EvaluateSilence(tM.Add(3 * time.Second)); len(evs) != 1 {
					t.Fatalf("%s expected link_lost at +3s: %+v", tc.name, evs)
				}
			} else {
				// Keep link alive at +1.5s without sending #42, then test handler at exact tM + 3s!
				tKeep := tM.Add(1500 * time.Millisecond)
				_ = trH.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 3, Message: hbRover}, peer, tKeep, tKeep)
				seqNext = 4
			}
			bBefore, _ := trH.BuildPeriodicBatch(nil)
			confH := map[string]ConfirmedRevision{vkey: {SessionGen: bBefore[0].SessionGen, Rev: bBefore[0].Rev}}

			tExp := tM.Add(3 * time.Second)
			if tc.viaLost {
				tExp = tM.Add(3100 * time.Millisecond)
			}
			outH := trH.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: seqNext, Message: tc.msg,
			}, peer, tExp, tExp)
			if !outH.Accepted {
				t.Fatalf("%s frame rejected: %+v", tc.name, outH)
			}
			if !tc.viaLost && outH.UrgentSKGSync != tc.wantUrgent {
				t.Fatalf("%s UrgentSKGSync = %v, want %v", tc.name, outH.UrgentSKGSync, tc.wantUrgent)
			}
			sH, _ := trH.SnapshotByKey(vkey)
			if sH.HasMission || sH.MissionState != uxsvocab.MissionStateUnknown || sH.MissionSeq != 0 || sH.MissionTotal != 0 || sH.MissionObservedUnixNs != tExp.UnixNano() {
				t.Fatalf("%s failed to expire HasMission at >=3s: %+v", tc.name, sH)
			}
			if bAfter, bErr := trH.BuildPeriodicBatch(confH); bErr != nil || len(bAfter) != 1 {
				t.Fatalf("%s expected 1 dirty periodic batch item after expiry, got (%+v, %v)", tc.name, bAfter, bErr)
			}
		}
	})

	t.Run("reachedseq reset rules, round-1 judge traces, and #46 live count bounds", func(t *testing.T) {
		base := time.Date(2026, 12, 31, 13, 0, 0, 0, time.UTC)

		// 1. Round-1 judge trace A: #42(UNKNOWN, seq=1, total=2) -> #46(0) -> identical #42(UNKNOWN, seq=1, total=2) 1s later.
		// Must retain reachedseq=0, both observation timestamps, and rev, with zero event/urgent sync on the repeat;
		// and changed tuples targeting UNKNOWN (even at seq == reachedseq) must NOT reset reachedseq.
		trUnk, err := NewTracker("boxbotix", "bbops")
		if err != nil {
			t.Fatalf("NewTracker: %v", err)
		}
		_ = trUnk.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, base, base)
		tU1 := base.Add(100 * time.Millisecond)
		outU1 := trUnk.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 1, Total: 2, MissionState: mavcodec.MissionStateUnknown},
		}, peer, tU1, tU1)
		if !outU1.Accepted || !outU1.UrgentSKGSync || len(outU1.Events) != 1 {
			t.Fatalf("initial #42(UNKNOWN,1/2) = %+v", outU1)
		}
		tU2 := tU1.Add(100 * time.Millisecond)
		outU46 := trUnk.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 3,
			Message: mavcodec.MissionItemReached{Seq: 0},
		}, peer, tU2, tU2)
		if !outU46.Accepted || len(outU46.Events) != 1 || outU46.Events[0].Kind != EventKindMissionItemReached {
			t.Fatalf("#46(0) after #42(UNKNOWN,1/2) = %+v", outU46)
		}
		bUnk, _ := trUnk.BuildPeriodicBatch(nil)
		revBeforeRepeat := bUnk[0].Rev
		confUnk := map[string]ConfirmedRevision{vkey: {SessionGen: bUnk[0].SessionGen, Rev: revBeforeRepeat}}

		tU3 := tU1.Add(time.Second)
		outURepeat := trUnk.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 4,
			Message: mavcodec.MissionCurrent{Seq: 1, Total: 2, MissionState: mavcodec.MissionStateUnknown},
		}, peer, tU3, tU3)
		if !outURepeat.Accepted || outURepeat.UrgentSKGSync || len(outURepeat.Events) != 0 {
			t.Fatalf("repeat #42(UNKNOWN,1/2) outcome = %+v, want zero event/urgent", outURepeat)
		}
		snapURepeat, _ := trUnk.SnapshotByKey(vkey)
		if !snapURepeat.HasMissionReached ||
			snapURepeat.MissionReachedSeq != 0 ||
			snapURepeat.MissionObservedUnixNs != tU1.UnixNano() ||
			snapURepeat.MissionReachedObservedUnixNs != tU2.UnixNano() {
			t.Fatalf("repeat #42(UNKNOWN,1/2) mutated state/timestamps: %+v", snapURepeat)
		}
		if bAfterRepeat, bErr := trUnk.BuildPeriodicBatch(confUnk); bErr != nil || len(bAfterRepeat) != 0 {
			t.Fatalf("repeat #42(UNKNOWN,1/2) incremented rev: (%+v, %v)", bAfterRepeat, bErr)
		}
		// Changed tuple at equality targeting UNKNOWN (seq 1 -> 0 == reachedseq) also keeps reachedseq=0.
		tU4 := tU3.Add(100 * time.Millisecond)
		_ = trUnk.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 5,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateUnknown},
		}, peer, tU4, tU4)
		if s, _ := trUnk.SnapshotByKey(vkey); !s.HasMissionReached || s.MissionReachedSeq != 0 {
			t.Fatalf("changed tuple targeting UNKNOWN at equality reset reachedseq: %+v", s)
		}

		// 2. Round-1 judge trace B: #42(ACTIVE, 0/2) -> #46(1) -> identical #42(ACTIVE, 0/2) resets once (0 < 1)
		// publishing one urgent mission_current_edge, and subsequent steady repeats stay quiet.
		trLess, _ := NewTracker("boxbotix", "bbops")
		_ = trLess.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, base, base)
		tL1 := base.Add(100 * time.Millisecond)
		_ = trLess.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateActive},
		}, peer, tL1, tL1)
		tL2 := tL1.Add(100 * time.Millisecond)
		_ = trLess.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 3,
			Message: mavcodec.MissionItemReached{Seq: 1},
		}, peer, tL2, tL2)
		tL3 := tL1.Add(time.Second)
		outResetOnce := trLess.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 4,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateActive},
		}, peer, tL3, tL3)
		if !outResetOnce.Accepted || !outResetOnce.UrgentSKGSync || len(outResetOnce.Events) != 1 ||
			outResetOnce.Events[0].Kind != EventKindMissionCurrentEdge ||
			outResetOnce.Events[0].Mission.ReachedSeq != -1 {
			t.Fatalf("ACTIVE(0/2) after #46(1) reset outcome = %+v, want 1 urgent mission_current_edge with ReachedSeq=-1", outResetOnce)
		}
		snapResetOnce, _ := trLess.SnapshotByKey(vkey)
		if snapResetOnce.HasMissionReached || snapResetOnce.MissionReachedSeq != -1 || snapResetOnce.MissionReachedObservedUnixNs != tL3.UnixNano() {
			t.Fatalf("ACTIVE(0/2) after #46(1) snapshot = %+v, want HasMissionReached=false @ tL3", snapResetOnce)
		}
		bResetOnce, _ := trLess.BuildPeriodicBatch(nil)
		confLess := map[string]ConfirmedRevision{vkey: {SessionGen: bResetOnce[0].SessionGen, Rev: bResetOnce[0].Rev}}

		tL4 := tL3.Add(time.Second)
		outQuiet := trLess.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 5,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateActive},
		}, peer, tL4, tL4)
		if !outQuiet.Accepted || outQuiet.UrgentSKGSync || len(outQuiet.Events) != 0 {
			t.Fatalf("subsequent steady ACTIVE(0/2) repeat = %+v, want quiet refresh", outQuiet)
		}
		if bQuiet, bErr := trLess.BuildPeriodicBatch(confLess); bErr != nil || len(bQuiet) != 0 {
			t.Fatalf("subsequent steady ACTIVE(0/2) bumped rev: (%+v, %v)", bQuiet, bErr)
		}

		// 3. COMPLETE -> PAUSED / ACTIVE resets (including seq > reachedseq and 1-waypoint seq == reachedseq == 0),
		// COMPLETE -> UNKNOWN non-reset, equality changed-tuple resets (state-only, seq-only, total-only, post-expiry),
		// and out-of-order unchanged tuple preservation at equality.
		trMat, _ := NewTracker("boxbotix", "bbops")
		curT := base
		_ = trMat.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, curT, curT)
		seqN := uint8(1)
		send42 := func(wpSeq, total uint16, st uint8) IngestOutcome {
			seqN++
			curT = curT.Add(50 * time.Millisecond)
			return trMat.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: seqN,
				Message: mavcodec.MissionCurrent{Seq: wpSeq, Total: total, MissionState: st},
			}, peer, curT, curT)
		}
		send46 := func(reached uint16) IngestOutcome {
			seqN++
			curT = curT.Add(50 * time.Millisecond)
			return trMat.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: seqN,
				Message: mavcodec.MissionItemReached{Seq: reached},
			}, peer, curT, curT)
		}

		// COMPLETE(1/2) with reachedseq=0 (seq > reachedseq):
		// - COMPLETE -> UNKNOWN(1/2) does NOT reset;
		// - COMPLETE -> PAUSED(1/2) DOES reset;
		// - COMPLETE -> ACTIVE(1/2) DOES reset.
		_ = send42(1, 2, mavcodec.MissionStateComplete)
		_ = send46(0)
		_ = send42(1, 2, mavcodec.MissionStateUnknown)
		if s, _ := trMat.SnapshotByKey(vkey); !s.HasMissionReached || s.MissionReachedSeq != 0 {
			t.Fatalf("COMPLETE -> UNKNOWN reset reachedseq: %+v", s)
		}
		_ = send42(1, 2, mavcodec.MissionStateComplete)
		if s, _ := trMat.SnapshotByKey(vkey); !s.HasMissionReached || s.MissionReachedSeq != 0 {
			t.Fatalf("UNKNOWN -> COMPLETE lost reachedseq=0: %+v", s)
		}
		_ = send42(1, 2, mavcodec.MissionStatePaused)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("COMPLETE(1/2, reached=0) -> PAUSED(1/2) failed to reset: %+v", s)
		}
		_ = send42(1, 2, mavcodec.MissionStateComplete)
		_ = send46(0)
		_ = send42(1, 2, mavcodec.MissionStateActive)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("COMPLETE(1/2, reached=0) -> ACTIVE(1/2) failed to reset: %+v", s)
		}

		// 1-waypoint COMPLETE(0/1, reached=0) -> mission-set-current(reset) PAUSED(0/1) -> ACTIVE(0/1).
		_ = send42(0, 1, mavcodec.MissionStateComplete)
		_ = send46(0)
		_ = send42(0, 1, mavcodec.MissionStatePaused)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("1-wp COMPLETE(0/1) -> PAUSED(0/1) failed to reset: %+v", s)
		}

		// Out-of-order identical ACTIVE(0/2) after #46(0) preserves reachedseq=0;
		// then total-only change ACTIVE(0/3) at equality resets reachedseq=-1!
		_ = send42(0, 2, mavcodec.MissionStateActive)
		_ = send46(0)
		outIdentEq := send42(0, 2, mavcodec.MissionStateActive)
		if outIdentEq.UrgentSKGSync || len(outIdentEq.Events) != 0 {
			t.Fatalf("identical ACTIVE(0/2) at equality emitted event/urgent: %+v", outIdentEq)
		}
		if s, _ := trMat.SnapshotByKey(vkey); !s.HasMissionReached || s.MissionReachedSeq != 0 {
			t.Fatalf("identical ACTIVE(0/2) at equality erased #46(0): %+v", s)
		}
		_ = send42(0, 3, mavcodec.MissionStateActive)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("total-only change ACTIVE(0/2)->ACTIVE(0/3) at equality failed to reset: %+v", s)
		}

		// State-only change PAUSED(0/2, reached=0) -> ACTIVE(0/2) and UNKNOWN(0/2, reached=0) -> PAUSED(0/2) at equality reset;
		// and seq-only change ACTIVE(1/2, reached=0) -> ACTIVE(0/2) and PAUSED(1/2, reached=0) -> ACTIVE(0/2) reset.
		_ = send42(0, 2, mavcodec.MissionStatePaused)
		_ = send46(0)
		if outEqPause := send42(0, 2, mavcodec.MissionStatePaused); len(outEqPause.Events) != 0 {
			t.Fatalf("identical PAUSED(0/2) at equality emitted event: %+v", outEqPause)
		}
		_ = send42(0, 2, mavcodec.MissionStateActive)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("state-only change PAUSED(0/2)->ACTIVE(0/2) at equality failed to reset: %+v", s)
		}
		_ = send42(0, 2, mavcodec.MissionStateUnknown)
		_ = send46(0)
		_ = send42(0, 2, mavcodec.MissionStatePaused)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("state-only change UNKNOWN(0/2)->PAUSED(0/2) at equality failed to reset: %+v", s)
		}
		_ = send42(1, 2, mavcodec.MissionStateActive)
		_ = send46(0)
		_ = send42(0, 2, mavcodec.MissionStateActive)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("seq-only change ACTIVE(1/2)->ACTIVE(0/2) at equality failed to reset: %+v", s)
		}
		_ = send42(1, 2, mavcodec.MissionStatePaused)
		_ = send46(0)
		_ = send42(0, 2, mavcodec.MissionStateActive)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("PAUSED(1/2, reached=0) -> mission-start ACTIVE(0/2) failed to reset: %+v", s)
		}

		// Post-expiry restart: ACTIVE(1/2, reached=0) -> 3s live #42 expiry -> ACTIVE(0/2) resets reachedseq=-1.
		_ = send42(1, 2, mavcodec.MissionStateActive)
		_ = send46(0)
		curT = curT.Add(1500 * time.Millisecond)
		seqN++
		_ = trMat.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: seqN, Message: hbRover}, peer, curT, curT)
		curT = curT.Add(1500 * time.Millisecond)
		_ = trMat.EvaluateSilence(curT)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMission || !s.HasMissionReached || s.MissionReachedSeq != 0 {
			t.Fatalf("expected HasMission=false + retained reachedseq=0 after 3s expiry: %+v", s)
		}
		_ = send42(0, 2, mavcodec.MissionStateActive)
		if s, _ := trMat.SnapshotByKey(vkey); s.HasMissionReached || s.MissionReachedSeq != -1 {
			t.Fatalf("post-expiry ACTIVE(0/2) failed to reset reachedseq=0: %+v", s)
		}

		// 4. #46 live count bounds: 0..total-1 accepted; seq >= total, NO_MISSION (65535 and non-65535),
		// UNKNOWN(total=65535), UNKNOWN(total=0), and out-of-bounds #46 during link_lost ignored cleanly without mutating state.
		trBnd, _ := NewTracker("boxbotix", "bbops")
		tB := base
		_ = trBnd.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, tB, tB)
		tB = tB.Add(50 * time.Millisecond)
		_ = trBnd.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateActive},
		}, peer, tB, tB)
		tB = tB.Add(50 * time.Millisecond)
		if outOK := trBnd.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 3, Message: mavcodec.MissionItemReached{Seq: 1},
		}, peer, tB, tB); !outOK.Accepted {
			t.Fatalf("in-bounds #46(1) for total=2 rejected: %+v", outOK)
		}
		beforeIgn, _ := trBnd.SnapshotByKey(vkey)
		for i, badSeq := range []uint16{2, 3, 65535} {
			tB = tB.Add(50 * time.Millisecond)
			outIgn := trBnd.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: uint8(4 + i),
				Message: mavcodec.MissionItemReached{Seq: badSeq},
			}, peer, tB, tB)
			if outIgn.Accepted || outIgn.CountedError || outIgn.UrgentSKGSync || len(outIgn.Events) != 0 {
				t.Fatalf("out-of-bounds #46(%d) for total=2 = %+v, want clean ignore", badSeq, outIgn)
			}
			if got, _ := trBnd.SnapshotByKey(vkey); got != beforeIgn {
				t.Fatalf("out-of-bounds #46(%d) mutated snapshot: %+v", badSeq, got)
			}
		}

		// Out-of-bounds #46 during link_lost MUST NOT restore link_lost or mutate snapshot.
		tBLost := tB.Add(4 * time.Second)
		if evs := trBnd.EvaluateSilence(tBLost); len(evs) != 1 {
			t.Fatalf("expected link_lost at +4s: %+v", evs)
		}
		outLostBad46 := trBnd.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 10,
			Message: mavcodec.MissionItemReached{Seq: 2},
		}, peer, tBLost.Add(50*time.Millisecond), tBLost.Add(50*time.Millisecond))
		if outLostBad46.Accepted || outLostBad46.CountedError || !trBnd.IsLinkLostByKey(vkey) {
			t.Fatalf("out-of-bounds #46(2) during link_lost = %+v (linkLost=%v), want ignored + still linkLost", outLostBad46, trBnd.IsLinkLostByKey(vkey))
		}

		// Empty-count states: NO_MISSION (total=65535 and total=2), UNKNOWN (total=65535), UNKNOWN (total=0) all ignore #46(0).
		empty42Cases := []mavcodec.MissionCurrent{
			{Seq: 0, Total: mavcodec.MissionCurrentEmptyTotal, MissionState: mavcodec.MissionStateNoMission},
			{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateNoMission},
			{Seq: 0, Total: mavcodec.MissionCurrentEmptyTotal, MissionState: mavcodec.MissionStateUnknown},
			{Seq: 0, Total: 0, MissionState: mavcodec.MissionStateUnknown},
		}
		for idx, mc := range empty42Cases {
			trE, _ := NewTracker("boxbotix", "bbops")
			_ = trE.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, base, base)
			tE := base.Add(50 * time.Millisecond)
			_ = trE.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 2, Message: mc}, peer, tE, tE)
			snapEBefore, _ := trE.SnapshotByKey(vkey)
			outE46 := trE.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: 3,
				Message: mavcodec.MissionItemReached{Seq: 0},
			}, peer, tE.Add(50*time.Millisecond), tE.Add(50*time.Millisecond))
			if outE46.Accepted || outE46.CountedError || len(outE46.Events) != 0 {
				t.Fatalf("case %d (%+v) #46(0) = %+v, want clean ignore", idx, mc, outE46)
			}
			if gotE, _ := trE.SnapshotByKey(vkey); gotE != snapEBefore {
				t.Fatalf("case %d (%+v) #46(0) mutated snapshot: %+v", idx, mc, gotE)
			}
		}
	})

	t.Run("post-expiry #42 reset history survives across live sweeps, all 12 non-#42 packet paths, link_lost, and eviction", func(t *testing.T) {
		base := time.Date(2026, 12, 31, 13, 30, 0, 0, time.UTC)

		type expiryTrigger struct {
			name    string
			sweep   bool
			viaLost bool
			msg     mavcodec.Message
		}
		non42Msgs := []struct {
			name string
			msg  mavcodec.Message
		}{
			{name: "msg0_heartbeat", msg: hbRover},
			{name: "msg1_sys_status", msg: mavcodec.SysStatus{Load: 250}},
			{name: "msg31_attitude_quaternion", msg: mavcodec.AttitudeQuaternion{Q1: 1}},
			{name: "msg32_local_position_ned", msg: mavcodec.LocalPositionNED{X: 2, Y: 3, Z: 0}},
			{name: "msg33_global_position_int", msg: mavcodec.GlobalPositionInt{Lat: 377749000, Lon: -1224194000, Alt: 10000, Hdg: 18000}},
			{name: "msg44_mission_count", msg: mavcodec.MissionCount{Count: 3, TargetSystem: DefaultGCSSysID, TargetComponent: mavcodec.CompIDMissionPlanner}},
			{name: "msg46_mission_item_reached", msg: mavcodec.MissionItemReached{Seq: 1}},
			{name: "msg47_mission_ack", msg: mavcodec.MissionAck{Type: mavcodec.MAVMissionAccepted, TargetSystem: DefaultGCSSysID, TargetComponent: mavcodec.CompIDMissionPlanner}},
			{name: "msg51_mission_request_int", msg: mavcodec.MissionRequestInt{Seq: 0, TargetSystem: DefaultGCSSysID, TargetComponent: mavcodec.CompIDMissionPlanner}},
			{name: "msg73_mission_item_int", msg: mavcodec.MissionItemInt{Seq: 0, Command: mavcodec.MAVCmdNavWaypoint, Frame: mavcodec.MAVFrameGlobalRelativeAltInt, TargetSystem: DefaultGCSSysID, TargetComponent: mavcodec.CompIDMissionPlanner}},
			{name: "msg77_command_ack", msg: mavcodec.CommandAck{Command: mavcodec.MAVCmdMissionStart, Result: mavcodec.MAVResultAccepted, TargetSystem: DefaultGCSSysID}},
			{name: "msg253_statustext", msg: mavcodec.StatusText{Severity: 6, Text: "mesh"}},
		}
		triggers := make([]expiryTrigger, 0, 1+2*len(non42Msgs))
		triggers = append(triggers, expiryTrigger{name: "live_sweep_supervisory", sweep: true})
		for _, nm := range non42Msgs {
			triggers = append(triggers,
				expiryTrigger{name: "live_3s_" + nm.name, msg: nm.msg},
				expiryTrigger{name: "post_4s_link_lost_" + nm.name, viaLost: true, msg: nm.msg},
			)
		}

		driveExpiry := func(tr *Tracker, seq *uint8, last42At time.Time, trig expiryTrigger) time.Time {
			t.Helper()
			if trig.sweep {
				tExp := last42At.Add(3 * time.Second)
				if evs := tr.EvaluateSilence(tExp); len(evs) != 0 {
					t.Fatalf("%s unexpected link_lost: %+v", trig.name, evs)
				}
				return tExp
			}
			if trig.viaLost {
				tLost := last42At.Add(4 * time.Second)
				if evs := tr.EvaluateSilence(tLost); len(evs) != 1 || evs[0].Kind != EventKindLinkLost {
					t.Fatalf("%s expected link_lost at +4s, got %+v", trig.name, evs)
				}
				tExp := tLost.Add(100 * time.Millisecond)
				(*seq)++
				out := tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: *seq, Message: trig.msg,
				}, peer, tExp, tExp)
				if !out.Accepted {
					t.Fatalf("%s post-loss restore rejected: %+v", trig.name, out)
				}
				return tExp
			}
			tKeep := last42At.Add(1500 * time.Millisecond)
			(*seq)++
			if out := tr.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: *seq, Message: hbRover,
			}, peer, tKeep, tKeep); !out.Accepted {
				t.Fatalf("%s +1.5s keepalive HB rejected: %+v", trig.name, out)
			}
			tExp := last42At.Add(3 * time.Second)
			(*seq)++
			if out := tr.IngestFrameWithClock(mavcodec.Frame{
				SystemID: 2, ComponentID: 1, Sequence: *seq, Message: trig.msg,
			}, peer, tExp, tExp); !out.Accepted {
				t.Fatalf("%s +3s expiry packet rejected: %+v", trig.name, out)
			}
			return tExp
		}

		// 1. Completion -> 3s/4s expiry -> new partial run at later seq=2 > reachedseq=1 (ACTIVE(2/3) and PAUSED(2/3)):
		//    Old reachedseq=1 MUST reset to -1 across every expiry path!
		for _, trig := range triggers {
			for _, resumeRaw := range []struct {
				wire  uint8
				vocab string
			}{
				{wire: mavcodec.MissionStateActive, vocab: uxsvocab.MissionStateActive},
				{wire: mavcodec.MissionStatePaused, vocab: uxsvocab.MissionStatePaused},
			} {
				tr, err := NewTracker("boxbotix", "bbops")
				if err != nil {
					t.Fatalf("%s/%s NewTracker: %v", trig.name, resumeRaw.vocab, err)
				}
				admitHB := hbRover
				if trig.sweep {
					admitHB = hbSupervisory
				}
				seq := uint8(1)
				_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: seq, Message: admitHB}, peer, base, base)
				t1 := base.Add(50 * time.Millisecond)
				seq++
				_ = tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: mavcodec.MissionStateActive},
				}, peer, t1, t1)
				t2 := t1.Add(50 * time.Millisecond)
				seq++
				_ = tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionItemReached{Seq: 1},
				}, peer, t2, t2)
				t3 := t2.Add(50 * time.Millisecond)
				seq++
				_ = tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: mavcodec.MissionStateComplete},
				}, peer, t3, t3)
				snapPreExp, _ := tr.SnapshotByKey(vkey)
				merged := graph.ReplaceBySource(nil, snapPreExp.Triples()).Triples

				tExp := driveExpiry(tr, &seq, t3, trig)
				snapExp, _ := tr.SnapshotByKey(vkey)
				if snapExp.HasMission || !snapExp.HasMissionReached || snapExp.MissionReachedSeq != 1 {
					t.Fatalf("%s/%s after expiry = %+v, want HasMission=false + HasMissionReached=true (1)", trig.name, resumeRaw.vocab, snapExp)
				}
				repExp := graph.ReplaceBySource(merged, snapExp.Triples())
				if len(repExp.Stale) != 0 {
					t.Fatalf("%s/%s ReplaceBySource(exp) stale: %+v", trig.name, resumeRaw.vocab, repExp.Stale)
				}
				merged = repExp.Triples

				tResume := tExp.Add(100 * time.Millisecond)
				seq++
				outResume := tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionCurrent{Seq: 2, Total: 3, MissionState: resumeRaw.wire},
				}, peer, tResume, tResume)
				if !outResume.Accepted || !outResume.UrgentSKGSync || len(outResume.Events) != 1 ||
					outResume.Events[0].Kind != EventKindMissionCurrentEdge ||
					outResume.Events[0].Mission == nil ||
					*outResume.Events[0].Mission != (MissionEvent{State: resumeRaw.vocab, Seq: 2, Total: 3, ReachedSeq: -1}) {
					t.Fatalf("%s/%s post-expiry COMPLETE->%s(2/3) outcome = %+v, want 1 urgent mission_current_edge with ReachedSeq=-1",
						trig.name, resumeRaw.vocab, resumeRaw.vocab, outResume)
				}
				snapRes, _ := tr.SnapshotByKey(vkey)
				if !snapRes.HasMission ||
					snapRes.MissionState != resumeRaw.vocab ||
					snapRes.MissionSeq != 2 ||
					snapRes.MissionTotal != 3 ||
					snapRes.MissionObservedUnixNs != tResume.UnixNano() ||
					snapRes.HasMissionReached ||
					snapRes.MissionReachedSeq != -1 ||
					snapRes.MissionReachedObservedUnixNs != tResume.UnixNano() {
					t.Fatalf("%s/%s post-expiry COMPLETE->%s(2/3) snapshot = %+v, want reachedseq=-1 @ tResume",
						trig.name, resumeRaw.vocab, resumeRaw.vocab, snapRes)
				}
				repRes := graph.ReplaceBySource(merged, snapRes.Triples())
				if len(repRes.Stale) != 0 {
					t.Fatalf("%s/%s ReplaceBySource(resume) stale: %+v", trig.name, resumeRaw.vocab, repRes.Stale)
				}
				for _, trp := range repRes.Triples {
					if trp.Predicate == uxsvocab.PredicateMissionReachedSeq &&
						(trp.Confidence != 0.0 || trp.Object != -1 || !trp.Timestamp.Equal(tResume)) {
						t.Fatalf("%s/%s reachedseq triple = %+v, want -1 @ Confidence=0 Timestamp=%v", trig.name, resumeRaw.vocab, trp, tResume)
					}
					if trp.Predicate == uxsvocab.PredicateMissionState &&
						(trp.Confidence != 1.0 || trp.Object != resumeRaw.vocab || !trp.Timestamp.Equal(tResume)) {
						t.Fatalf("%s/%s state triple = %+v, want %s @ Confidence=1 Timestamp=%v", trig.name, resumeRaw.vocab, trp, resumeRaw.vocab, tResume)
					}
				}
				bRes, _ := tr.BuildPeriodicBatch(nil)
				conf := map[string]ConfirmedRevision{vkey: {SessionGen: bRes[0].SessionGen, Rev: bRes[0].Rev}}

				tRepeat := tResume.Add(time.Second)
				seq++
				outRepeat := tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionCurrent{Seq: 2, Total: 3, MissionState: resumeRaw.wire},
				}, peer, tRepeat, tRepeat)
				if !outRepeat.Accepted || outRepeat.UrgentSKGSync || len(outRepeat.Events) != 0 {
					t.Fatalf("%s/%s steady repeat outcome = %+v, want quiet", trig.name, resumeRaw.vocab, outRepeat)
				}
				if bRep, bErr := tr.BuildPeriodicBatch(conf); bErr != nil || len(bRep) != 0 {
					t.Fatalf("%s/%s steady repeat bumped rev: (%+v, %v)", trig.name, resumeRaw.vocab, bRep, bErr)
				}
			}
		}

		// 2. Identical ACTIVE(1/3) or PAUSED(1/3) after #46(1) and 3s/4s expiry:
		//    Reachedseq=1 and its original timestamp MUST survive reacquisition across every expiry path!
		for _, trig := range triggers {
			for _, holdRaw := range []struct {
				wire  uint8
				vocab string
			}{
				{wire: mavcodec.MissionStateActive, vocab: uxsvocab.MissionStateActive},
				{wire: mavcodec.MissionStatePaused, vocab: uxsvocab.MissionStatePaused},
			} {
				tr, err := NewTracker("boxbotix", "bbops")
				if err != nil {
					t.Fatalf("%s/%s NewTracker: %v", trig.name, holdRaw.vocab, err)
				}
				admitHB := hbRover
				if trig.sweep {
					admitHB = hbSupervisory
				}
				seq := uint8(1)
				_ = tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: seq, Message: admitHB}, peer, base, base)
				t1 := base.Add(50 * time.Millisecond)
				seq++
				_ = tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: holdRaw.wire},
				}, peer, t1, t1)
				t2 := t1.Add(50 * time.Millisecond)
				seq++
				_ = tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionItemReached{Seq: 1},
				}, peer, t2, t2)
				snapPreExp, _ := tr.SnapshotByKey(vkey)
				merged := graph.ReplaceBySource(nil, snapPreExp.Triples()).Triples

				tExp := driveExpiry(tr, &seq, t1, trig)
				wantReachedObs := t2
				if _, is46 := trig.msg.(mavcodec.MissionItemReached); is46 {
					wantReachedObs = tExp
				}
				snapExp, _ := tr.SnapshotByKey(vkey)
				if snapExp.HasMission || !snapExp.HasMissionReached || snapExp.MissionReachedSeq != 1 {
					t.Fatalf("%s/%s after expiry = %+v, want HasMission=false + reachedseq=1", trig.name, holdRaw.vocab, snapExp)
				}
				repExp := graph.ReplaceBySource(merged, snapExp.Triples())
				if len(repExp.Stale) != 0 {
					t.Fatalf("%s/%s ReplaceBySource(exp) stale: %+v", trig.name, holdRaw.vocab, repExp.Stale)
				}
				merged = repExp.Triples

				tReacq := tExp.Add(100 * time.Millisecond)
				seq++
				outReacq := tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: holdRaw.wire},
				}, peer, tReacq, tReacq)
				if !outReacq.Accepted || !outReacq.UrgentSKGSync || len(outReacq.Events) != 1 ||
					outReacq.Events[0].Kind != EventKindMissionCurrentEdge ||
					outReacq.Events[0].Mission == nil ||
					*outReacq.Events[0].Mission != (MissionEvent{State: holdRaw.vocab, Seq: 1, Total: 3, ReachedSeq: 1}) {
					t.Fatalf("%s/%s identical %s(1/3) after expiry outcome = %+v, want 1 urgent mission_current_edge with ReachedSeq=1",
						trig.name, holdRaw.vocab, holdRaw.vocab, outReacq)
				}
				snapReacq, _ := tr.SnapshotByKey(vkey)
				if !snapReacq.HasMission ||
					snapReacq.MissionState != holdRaw.vocab ||
					snapReacq.MissionSeq != 1 ||
					snapReacq.MissionTotal != 3 ||
					snapReacq.MissionObservedUnixNs != tReacq.UnixNano() ||
					!snapReacq.HasMissionReached ||
					snapReacq.MissionReachedSeq != 1 ||
					snapReacq.MissionReachedObservedUnixNs != wantReachedObs.UnixNano() {
					t.Fatalf("%s/%s identical %s(1/3) after expiry snapshot = %+v, want retained reachedseq=1 @ %v",
						trig.name, holdRaw.vocab, holdRaw.vocab, snapReacq, wantReachedObs)
				}
				repReacq := graph.ReplaceBySource(merged, snapReacq.Triples())
				if len(repReacq.Stale) != 0 {
					t.Fatalf("%s/%s ReplaceBySource(reacq) stale: %+v", trig.name, holdRaw.vocab, repReacq.Stale)
				}
				for _, trp := range repReacq.Triples {
					if trp.Predicate == uxsvocab.PredicateMissionReachedSeq &&
						(trp.Confidence != 1.0 || trp.Object != 1 || !trp.Timestamp.Equal(wantReachedObs)) {
						t.Fatalf("%s/%s reachedseq triple = %+v, want 1 @ Confidence=1 Timestamp=%v", trig.name, holdRaw.vocab, trp, wantReachedObs)
					}
					if trp.Predicate == uxsvocab.PredicateMissionState &&
						(trp.Confidence != 1.0 || trp.Object != holdRaw.vocab || !trp.Timestamp.Equal(tReacq)) {
						t.Fatalf("%s/%s state triple = %+v, want %s @ Confidence=1 Timestamp=%v", trig.name, holdRaw.vocab, trp, holdRaw.vocab, tReacq)
					}
				}
				bReacq, _ := tr.BuildPeriodicBatch(nil)
				conf := map[string]ConfirmedRevision{vkey: {SessionGen: bReacq[0].SessionGen, Rev: bReacq[0].Rev}}

				tRepeat := tReacq.Add(time.Second)
				seq++
				outRepeat := tr.IngestFrameWithClock(mavcodec.Frame{
					SystemID: 2, ComponentID: 1, Sequence: seq,
					Message: mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: holdRaw.wire},
				}, peer, tRepeat, tRepeat)
				if !outRepeat.Accepted || outRepeat.UrgentSKGSync || len(outRepeat.Events) != 0 {
					t.Fatalf("%s/%s steady repeat outcome = %+v, want quiet", trig.name, holdRaw.vocab, outRepeat)
				}
				if bRep, bErr := tr.BuildPeriodicBatch(conf); bErr != nil || len(bRep) != 0 {
					t.Fatalf("%s/%s steady repeat bumped rev: (%+v, %v)", trig.name, holdRaw.vocab, bRep, bErr)
				}
			}
		}

		// 3. Controls: changed tuple at equality after expiry (state change, seq change, total change, UNKNOWN->ACTIVE) resets,
		//    actual UNKNOWN(0/2) -> expiry -> UNKNOWN(0/2) retains, #46-first before any #42 distinguishes ACTIVE/PAUSED vs UNKNOWN/COMPLETE,
		//    and MaxVehicleSessions linkLost eviction clears lastMission* history on re-admission.
		eqAfterExpControls := []struct {
			name      string
			first     mavcodec.MissionCurrent
			reached   uint16
			afterExp  mavcodec.MissionCurrent
			wantReset bool
		}{
			{
				name:      "total_changed_at_equality_after_expiry",
				first:     mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: mavcodec.MissionStateActive},
				reached:   1,
				afterExp:  mavcodec.MissionCurrent{Seq: 1, Total: 4, MissionState: mavcodec.MissionStateActive},
				wantReset: true,
			},
			{
				name:      "state_changed_active_to_paused_at_equality_after_expiry",
				first:     mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: mavcodec.MissionStateActive},
				reached:   1,
				afterExp:  mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: mavcodec.MissionStatePaused},
				wantReset: true,
			},
			{
				name:      "seq_changed_2_to_1_at_equality_after_expiry",
				first:     mavcodec.MissionCurrent{Seq: 2, Total: 3, MissionState: mavcodec.MissionStateActive},
				reached:   1,
				afterExp:  mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: mavcodec.MissionStateActive},
				wantReset: true,
			},
			{
				name:      "actual_unknown_to_active_at_equality_after_expiry",
				first:     mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateUnknown},
				reached:   0,
				afterExp:  mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateActive},
				wantReset: true,
			},
			{
				name:      "actual_unknown_to_identical_unknown_after_expiry_retains",
				first:     mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateUnknown},
				reached:   0,
				afterExp:  mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateUnknown},
				wantReset: false,
			},
		}
		for _, ctl := range eqAfterExpControls {
			trC, _ := NewTracker("boxbotix", "bbops")
			_ = trC.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbSupervisory}, peer, base, base)
			tC1 := base.Add(50 * time.Millisecond)
			_ = trC.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 2, Message: ctl.first}, peer, tC1, tC1)
			tC2 := tC1.Add(50 * time.Millisecond)
			_ = trC.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 3, Message: mavcodec.MissionItemReached{Seq: ctl.reached}}, peer, tC2, tC2)
			tCExp := tC1.Add(3 * time.Second)
			_ = trC.EvaluateSilence(tCExp)
			tC3 := tCExp.Add(100 * time.Millisecond)
			_ = trC.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 4, Message: ctl.afterExp}, peer, tC3, tC3)
			sC, _ := trC.SnapshotByKey(vkey)
			if ctl.wantReset && (sC.HasMissionReached || sC.MissionReachedSeq != -1) {
				t.Fatalf("%s expected reachedseq reset, got %+v", ctl.name, sC)
			}
			if !ctl.wantReset && (!sC.HasMissionReached || sC.MissionReachedSeq != int(ctl.reached)) {
				t.Fatalf("%s expected reachedseq=%d retained, got %+v", ctl.name, ctl.reached, sC)
			}
		}

		// #46-first before any #42 (lastMissionState == ""): first #42 ACTIVE(0/2) resets #46(0), while UNKNOWN(0/2) and COMPLETE(0/1) retain #46(0).
		for _, f46 := range []struct {
			name      string
			first42   mavcodec.MissionCurrent
			wantReset bool
		}{
			{name: "46first_then_active_eq", first42: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateActive}, wantReset: true},
			{name: "46first_then_paused_eq", first42: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStatePaused}, wantReset: true},
			{name: "46first_then_unknown_eq", first42: mavcodec.MissionCurrent{Seq: 0, Total: 2, MissionState: mavcodec.MissionStateUnknown}, wantReset: false},
			{name: "46first_then_complete_eq", first42: mavcodec.MissionCurrent{Seq: 0, Total: 1, MissionState: mavcodec.MissionStateComplete}, wantReset: false},
		} {
			trF, _ := NewTracker("boxbotix", "bbops")
			_ = trF.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, base, base)
			_ = trF.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 2, Message: mavcodec.MissionItemReached{Seq: 0}}, peer, base.Add(10*time.Millisecond), base.Add(10*time.Millisecond))
			_ = trF.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 3, Message: f46.first42}, peer, base.Add(20*time.Millisecond), base.Add(20*time.Millisecond))
			sF, _ := trF.SnapshotByKey(vkey)
			if f46.wantReset != (!sF.HasMissionReached && sF.MissionReachedSeq == -1) {
				t.Fatalf("%s snapshot = %+v, wantReset=%v", f46.name, sF, f46.wantReset)
			}
		}

		// Eviction at MaxVehicleSessions + re-admission starts with clean #42 history (prior COMPLETE does not reset #46-first->ACTIVE(2/3) on new sessionGen).
		trEv, _ := NewTracker("boxbotix", "bbops")
		_ = trEv.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, base, base)
		_ = trEv.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 2,
			Message: mavcodec.MissionCurrent{Seq: 1, Total: 3, MissionState: mavcodec.MissionStateComplete},
		}, peer, base.Add(10*time.Millisecond), base.Add(10*time.Millisecond))
		_ = trEv.EvaluateSilence(base.Add(4 * time.Second))
		tChurn := base.Add(5 * time.Second)
		for i := 0; i < MaxVehicleSessions; i++ {
			churnPeer := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, byte(1 + i/250), byte(1 + i%250)}), 20000+uint16(i))
			_ = trEv.IngestFrameWithClock(mavcodec.Frame{SystemID: 3, ComponentID: 1, Sequence: 1, Message: hbRover}, churnPeer, tChurn, tChurn)
		}
		// Mark one churn peer linkLost so peer can re-admit under a fresh sessionGen.
		firstChurn := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 1, 1}), 20000)
		_, _ = trEv.evaluateSilenceSysIDAt(0, tChurn, tChurn)
		firstKey, _ := uxsvocab.FormatVehicleKey(firstChurn, 3)
		_, _ = trEv.evaluateSilenceKeyAt(firstKey, tChurn.Add(4*time.Second), tChurn.Add(4*time.Second))
		tReadmit := tChurn.Add(5 * time.Second)
		_ = trEv.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 1, Message: hbRover}, peer, tReadmit, tReadmit)
		_ = trEv.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: 2, Message: mavcodec.MissionItemReached{Seq: 1}}, peer, tReadmit.Add(10*time.Millisecond), tReadmit.Add(10*time.Millisecond))
		_ = trEv.IngestFrameWithClock(mavcodec.Frame{
			SystemID: 2, ComponentID: 1, Sequence: 3,
			Message: mavcodec.MissionCurrent{Seq: 2, Total: 3, MissionState: mavcodec.MissionStateActive},
		}, peer, tReadmit.Add(20*time.Millisecond), tReadmit.Add(20*time.Millisecond))
		if sReadmit, _ := trEv.SnapshotByKey(vkey); !sReadmit.HasMissionReached || sReadmit.MissionReachedSeq != 1 {
			t.Fatalf("evicted/re-admitted session leaked prior COMPLETE history: %+v", sReadmit)
		}
	})

	t.Run("generated history check against independent reference model", func(t *testing.T) {
		type wire42Report struct {
			rawState uint8
			seq      uint16
			total    uint16
		}
		wireStateLabel := func(raw uint8) (string, bool) {
			switch raw {
			case 0:
				return "unknown", true
			case 1:
				return "no-mission", true
			case 2:
				return "not-started", true
			case 3:
				return "active", true
			case 4:
				return "paused", true
			case 5:
				return "complete", true
			default:
				return "", false
			}
		}
		// Requirement-derived reset oracle over consecutive accepted wire #42 reports,
		// independent of production helpers and independent of whether the prior report is currently displayed.
		specResetReached := func(acceptedHistory []wire42Report, cur wire42Report, hasReached bool, reachedSeq int) bool {
			if cur.rawState == 1 || cur.rawState == 2 {
				return true
			}
			targetsRun := cur.rawState == 3 || cur.rawState == 4
			if len(acceptedHistory) > 0 && acceptedHistory[len(acceptedHistory)-1].rawState == 5 && targetsRun {
				return true
			}
			if !hasReached {
				return false
			}
			if int(cur.seq) < reachedSeq {
				return true
			}
			if int(cur.seq) == reachedSeq && targetsRun {
				return len(acceptedHistory) == 0 || acceptedHistory[len(acceptedHistory)-1] != cur
			}
			return false
		}

		var (
			sawLiveExpiry                      int
			sawLinkLostPreserved               int
			sawUnknownRetained                 int
			sawSeqLessReset                    int
			sawEqChangedReset                  int
			sawOutOfBounds46Ignore             int
			sawPostExpiryCompleteLaterSeqReset int
			sawPostExpiryIdenticalEqRetain     int
		)
		base := time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC)
		tiers := []mavcodec.LinkTier{
			mavcodec.LinkTierSITLLocal,
			mavcodec.LinkTierDirectBench,
			mavcodec.LinkTierMeshHighRate,
			mavcodec.LinkTierMeshSupervisory,
		}
		totals := []uint16{0, 1, 2, 3, mavcodec.MissionCurrentEmptyTotal}
		deltas := []time.Duration{
			50 * time.Millisecond,
			500 * time.Millisecond,
			time.Second,
			3*time.Second - time.Nanosecond,
			3 * time.Second,
			4 * time.Second,
			10 * time.Second,
		}

		for seed := uint64(1); seed <= 32; seed++ {
			rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
			tr, err := NewTracker("boxbotix", "bbops")
			if err != nil {
				t.Fatalf("seed %d NewTracker: %v", seed, err)
			}
			now := base
			seq := uint8(1)
			hb0 := makeVehicleHB(
				mavcodec.DomainRover,
				true,
				mavcodec.AuthorityCompanionAutonomous,
				mavcodec.ModeAutonomousVelocity,
				mavcodec.LinkTierSITLLocal,
				uxsvocab.HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			)
			if out := tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: seq, Message: hb0}, peer, now, now); !out.Accepted {
				t.Fatalf("seed %d admit: %+v", seed, out)
			}

			refLinkTier := "sitl-local"
			refLinkLost := false
			refLastPacketAt := now
			refDisplayHasMission := false
			refDisplayState := "unknown"
			refDisplaySeq := 0
			refDisplayTotal := 0
			refMissionObsNs := now.UnixNano()
			refLast42At := time.Time{}
			var accepted42 []wire42Report
			refHasReached := false
			refReachedSeq := -1
			refReachedObsNs := now.UnixNano()

			refExpireDisplayOnly := func(ts time.Time) bool {
				if refDisplayHasMission && ts.Sub(refLast42At) >= 3*time.Second {
					refDisplayHasMission = false
					refDisplayState = "unknown"
					refDisplaySeq = 0
					refDisplayTotal = 0
					if ts.UnixNano() > refMissionObsNs {
						refMissionObsNs = ts.UnixNano()
					}
					refLast42At = time.Time{}
					return true
				}
				return false
			}

			var mergedTriples []message.Triple
			initSnap, _ := tr.SnapshotByKey(vkey)
			mergedTriples = graph.ReplaceBySource(nil, initSnap.Triples()).Triples

			for step := 0; step < 100; step++ {
				now = now.Add(deltas[rng.IntN(len(deltas))])
				op := rng.IntN(5)
				switch op {
				case 0: // EvaluateSilence
					evs := tr.EvaluateSilence(now)
					thresh := 3 * time.Second
					if refLinkTier == "mesh-supervisory" {
						thresh = 10 * time.Second
					}
					if !refLinkLost {
						if now.Sub(refLastPacketAt) < thresh {
							if refExpireDisplayOnly(now) {
								sawLiveExpiry++
							}
						} else {
							refLinkLost = true
							if refDisplayHasMission {
								sawLinkLostPreserved++
							}
							if len(evs) != 1 || evs[0].Kind != EventKindLinkLost {
								t.Fatalf("seed %d step %d expected link_lost, got %+v", seed, step, evs)
							}
						}
					}
				case 1: // #0 HEARTBEAT
					tier := tiers[rng.IntN(len(tiers))]
					hb := makeVehicleHB(
						mavcodec.DomainRover,
						true,
						mavcodec.AuthorityCompanionAutonomous,
						mavcodec.ModeAutonomousVelocity,
						tier,
						uxsvocab.HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
					)
					seq++
					out := tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: seq, Message: hb}, peer, now, now)
					if !out.Accepted {
						t.Fatalf("seed %d step %d HB rejected: %+v", seed, step, out)
					}
					if refExpireDisplayOnly(now) {
						sawLiveExpiry++
					}
					tierStr, _ := tier.VocabString()
					refLinkTier = tierStr
					refLinkLost = false
					refLastPacketAt = now
				case 2: // #42 MISSION_CURRENT (including post-expiry identical repeats and post-COMPLETE later-seq transitions)
					var rep wire42Report
					if !refDisplayHasMission && len(accepted42) > 0 && rng.IntN(2) == 0 {
						prev42 := accepted42[len(accepted42)-1]
						if prev42.rawState == 5 && rng.IntN(2) == 0 {
							nextState := uint8(3 + rng.IntN(2))
							rep = wire42Report{rawState: nextState, seq: prev42.seq + 1, total: max(prev42.total, prev42.seq+2)}
						} else {
							rep = prev42
						}
					} else {
						rep = wire42Report{
							rawState: uint8(rng.IntN(7)),
							seq:      uint16(rng.IntN(4)),
							total:    totals[rng.IntN(len(totals))],
						}
						if rep.rawState == mavcodec.MissionStateNoMission && rng.IntN(2) == 0 {
							rep.total = mavcodec.MissionCurrentEmptyTotal
						}
					}
					seq++
					out := tr.IngestFrameWithClock(mavcodec.Frame{
						SystemID: 2, ComponentID: 1, Sequence: seq,
						Message: mavcodec.MissionCurrent{Seq: rep.seq, Total: rep.total, MissionState: rep.rawState},
					}, peer, now, now)
					stStr, validState := wireStateLabel(rep.rawState)
					if !validState {
						if out.Accepted || !out.CountedError {
							t.Fatalf("seed %d step %d invalid #42(%d) = %+v", seed, step, rep.rawState, out)
						}
						break
					}
					wasLost := refLinkLost
					wasDisplayed := refDisplayHasMission
					hadPrior := len(accepted42) > 0
					var priorRep wire42Report
					if hadPrior {
						priorRep = accepted42[len(accepted42)-1]
					}
					priorReached := refReachedSeq
					resetR := specResetReached(accepted42, rep, refHasReached, refReachedSeq)

					if refHasReached && rep.rawState == 0 && !resetR {
						sawUnknownRetained++
					}
					if refHasReached && int(rep.seq) < priorReached {
						sawSeqLessReset++
					}
					if refHasReached && int(rep.seq) == priorReached && (rep.rawState == 3 || rep.rawState == 4) && (!hadPrior || priorRep != rep) {
						sawEqChangedReset++
					}
					if !wasDisplayed && hadPrior && priorRep.rawState == 5 && (rep.rawState == 3 || rep.rawState == 4) && refHasReached && int(rep.seq) > priorReached {
						sawPostExpiryCompleteLaterSeqReset++
					}
					if !wasDisplayed && hadPrior && priorRep == rep && (rep.rawState == 3 || rep.rawState == 4) && refHasReached && int(rep.seq) == priorReached && !resetR {
						sawPostExpiryIdenticalEqRetain++
					}

					accepted42 = append(accepted42, rep)
					nextHasR := refHasReached
					if resetR {
						nextHasR = false
						refReachedSeq = -1
						if refHasReached && now.UnixNano() > refReachedObsNs {
							refReachedObsNs = now.UnixNano()
						}
					}
					displayChanged := !refDisplayHasMission ||
						refDisplayState != stStr ||
						refDisplaySeq != int(rep.seq) ||
						refDisplayTotal != int(rep.total) ||
						(refHasReached != nextHasR)
					refHasReached = nextHasR
					if displayChanged {
						refDisplayHasMission = true
						refDisplayState = stStr
						refDisplaySeq = int(rep.seq)
						refDisplayTotal = int(rep.total)
						if now.UnixNano() > refMissionObsNs {
							refMissionObsNs = now.UnixNano()
						}
					}
					refLast42At = now
					refLinkLost = false
					refLastPacketAt = now
					wantEdges := 0
					if wasLost {
						wantEdges++
					}
					if displayChanged {
						wantEdges++
					}
					if len(out.Events) != wantEdges || out.UrgentSKGSync != (wasLost || displayChanged) {
						t.Fatalf("seed %d step %d #42 events=%+v urgent=%v, want edges=%d urgent=%v",
							seed, step, out.Events, out.UrgentSKGSync, wantEdges, wasLost || displayChanged)
					}
				case 3: // #46 MISSION_ITEM_REACHED
					rSeq := []uint16{0, 1, 2, 3, 65535}[rng.IntN(5)]
					if refDisplayHasMission && refDisplayTotal > 0 && refDisplayTotal < 65535 && rng.IntN(2) == 0 {
						rSeq = uint16(min(refDisplaySeq, refDisplayTotal-1))
					}
					seq++
					out := tr.IngestFrameWithClock(mavcodec.Frame{
						SystemID: 2, ComponentID: 1, Sequence: seq,
						Message: mavcodec.MissionItemReached{Seq: rSeq},
					}, peer, now, now)
					effHasMission := refDisplayHasMission
					if !refLinkLost && effHasMission && now.Sub(refLast42At) >= 3*time.Second {
						effHasMission = false
					}
					inBounds := !effHasMission || (refDisplayState != "no-mission" && refDisplayTotal != 65535 && int(rSeq) < refDisplayTotal)
					if !inBounds {
						sawOutOfBounds46Ignore++
						if out.Accepted || out.CountedError || len(out.Events) != 0 {
							t.Fatalf("seed %d step %d out-of-bounds #46(%d) accepted: %+v", seed, step, rSeq, out)
						}
						break
					}
					if refExpireDisplayOnly(now) {
						sawLiveExpiry++
					}
					refHasReached = true
					refReachedSeq = int(rSeq)
					if now.UnixNano() > refReachedObsNs {
						refReachedObsNs = now.UnixNano()
					}
					refLinkLost = false
					refLastPacketAt = now
				case 4: // #32 LOCAL_POSITION_NED or #253 STATUSTEXT
					seq++
					var msg mavcodec.Message = mavcodec.LocalPositionNED{X: 1, Y: 2, Z: 0}
					if rng.IntN(2) == 0 {
						msg = mavcodec.StatusText{Severity: 6, Text: "tick"}
					}
					out := tr.IngestFrameWithClock(mavcodec.Frame{SystemID: 2, ComponentID: 1, Sequence: seq, Message: msg}, peer, now, now)
					if !out.Accepted {
						t.Fatalf("seed %d step %d non-#42 packet rejected: %+v", seed, step, out)
					}
					if refExpireDisplayOnly(now) {
						sawLiveExpiry++
					}
					refLinkLost = false
					refLastPacketAt = now
				}

				gotSnap, ok := tr.SnapshotByKey(vkey)
				if !ok {
					t.Fatalf("seed %d step %d missing snapshot", seed, step)
				}
				if gotSnap.HasMission != refDisplayHasMission ||
					gotSnap.MissionState != refDisplayState ||
					gotSnap.MissionSeq != refDisplaySeq ||
					gotSnap.MissionTotal != refDisplayTotal ||
					gotSnap.MissionObservedUnixNs != refMissionObsNs ||
					gotSnap.HasMissionReached != refHasReached ||
					gotSnap.MissionReachedSeq != refReachedSeq ||
					gotSnap.MissionReachedObservedUnixNs != refReachedObsNs ||
					tr.IsLinkLostByKey(vkey) != refLinkLost {
					t.Fatalf("seed %d step %d mismatch:\ngot =%+v (lost=%v)\nwant=(has=%v state=%s seq=%d tot=%d obs=%d hasR=%v rSeq=%d rObs=%d lost=%v)",
						seed, step, gotSnap, tr.IsLinkLostByKey(vkey),
						refDisplayHasMission, refDisplayState, refDisplaySeq, refDisplayTotal, refMissionObsNs, refHasReached, refReachedSeq, refReachedObsNs, refLinkLost)
				}
				rep := graph.ReplaceBySource(mergedTriples, gotSnap.Triples())
				if len(rep.Stale) != 0 {
					t.Fatalf("seed %d step %d ReplaceBySource stale: %+v", seed, step, rep.Stale)
				}
				mergedTriples = rep.Triples
			}
		}
		if sawLiveExpiry == 0 || sawLinkLostPreserved == 0 || sawUnknownRetained == 0 ||
			sawSeqLessReset == 0 || sawEqChangedReset == 0 || sawOutOfBounds46Ignore == 0 ||
			sawPostExpiryCompleteLaterSeqReset == 0 || sawPostExpiryIdenticalEqRetain == 0 {
			t.Fatalf("generated history missed required boundary branch: expiry=%d lostPres=%d unkRet=%d seqLess=%d eqChg=%d oob46=%d postExpComp=%d postExpIdent=%d",
				sawLiveExpiry, sawLinkLostPreserved, sawUnknownRetained, sawSeqLessReset, sawEqChangedReset, sawOutOfBounds46Ignore,
				sawPostExpiryCompleteLaterSeqReset, sawPostExpiryIdenticalEqRetain)
		}
	})

	t.Run("live mocksitl Swarm and Component UDP run across complete->set-current->continue, paused->start, and mesh-tier #42 expiry", func(t *testing.T) {
		srv, err := natsserver.NewServer(&natsserver.Options{
			Host:      "127.0.0.1",
			Port:      -1,
			NoLog:     true,
			NoSigs:    true,
			JetStream: true,
			StoreDir:  t.TempDir(),
		})
		if err != nil {
			t.Fatalf("natsserver.NewServer: %v", err)
		}
		srv.Start()
		if !srv.ReadyForConnections(5 * time.Second) {
			t.Fatal("NATS server not ready")
		}
		t.Cleanup(srv.Shutdown)

		nc, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithMaxReconnects(0))
		if err != nil {
			t.Fatalf("NewClient: %v", err)
		}
		if err := nc.Connect(context.Background()); err != nil {
			t.Fatalf("Connect: %v", err)
		}
		t.Cleanup(func() { _ = nc.Close(context.Background()) })
		js, err := nc.JetStream()
		if err != nil {
			t.Fatalf("JetStream: %v", err)
		}
		stream, err := nc.CreateStream(context.Background(), jetstream.StreamConfig{
			Name:     "ENTITY",
			Subjects: []string{"entity.>"},
			Storage:  jetstream.MemoryStorage,
			MaxAge:   time.Hour,
			MaxBytes: 16 << 20,
			Discard:  jetstream.DiscardOld,
		})
		if err != nil {
			t.Fatalf("CreateStream: %v", err)
		}
		_ = js

		udpPort := allocateLoopbackUDPPort(t)
		rawCfg, err := json.Marshal(map[string]any{
			"skg_hz":          5,
			"link_timeout_ms": 3000,
			"ports": map[string]any{
				"inputs": []map[string]any{
					{
						"name":     "mavlink_udp",
						"external": true,
						"config": map[string]any{
							"kind":     "network",
							"protocol": "udp",
							"host":     "127.0.0.1",
							"port":     udpPort,
						},
					},
				},
			},
		})
		if err != nil {
			t.Fatalf("json.Marshal config: %v", err)
		}
		comp, err := NewComponent(rawCfg, component.Dependencies{
			NATSClient: nc,
			Platform:   types.PlatformMeta{Org: "boxbotix", Platform: "bbops"},
		})
		if err != nil {
			t.Fatalf("NewComponent: %v", err)
		}
		acks := make(chan mavcodec.CommandAck, 16)
		comp.SetActuationCallbacks(nil, func(sysid uint8, ack mavcodec.CommandAck, _ time.Time) {
			if sysid == 2 {
				select {
				case acks <- ack:
				default:
				}
			}
		})
		replies := make(chan MissionReplyFrame, 32)
		comp.SetMissionReplyCallback(func(r MissionReplyFrame) {
			select {
			case replies <- r:
			default:
			}
		})

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := comp.Initialize(); err != nil {
			t.Fatalf("comp.Initialize: %v", err)
		}
		if err := comp.Start(ctx); err != nil {
			t.Fatalf("comp.Start: %v", err)
		}
		defer func() { _ = comp.Stop(context.Background()) }()

		origin := [3]float64{37.7749, -122.4194, 10.0}
		swarm, err := mocksitl.Start(ctx, mocksitl.Config{
			TargetAddr:   comp.BoundAddr().String(),
			KinematicsHz: 25.0,
			HeartbeatHz:  10.0,
			OriginLLA:    origin,
			HasOriginLLA: true,
			Peers: []mocksitl.PeerSpec{{
				SysID:    2,
				Domain:   mavcodec.DomainRover,
				LinkTier: mavcodec.LinkTierSITLLocal,
				Mode:     mavcodec.ModeTeleopVelocity,
				NED:      &[3]float64{0, 0, 0},
			}},
		})
		if err != nil {
			t.Fatalf("mocksitl.Start: %v", err)
		}
		defer func() { _ = swarm.Stop(context.Background()) }()

		awaitSnap := func(label string, timeout time.Duration, pred func(uxsvocab.VehicleSnapshot) bool) uxsvocab.VehicleSnapshot {
			t.Helper()
			dl := time.Now().Add(timeout)
			for time.Now().Before(dl) {
				if s, ok := comp.tracker.Snapshot(2); ok && pred(s) {
					return s
				}
				time.Sleep(15 * time.Millisecond)
			}
			cur, _ := comp.tracker.Snapshot(2)
			t.Fatalf("timed out awaiting %s; last snapshot = %+v", label, cur)
			return uxsvocab.VehicleSnapshot{}
		}

		_ = awaitSnap("admitted Rover no-mission", 3*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.HasMission && s.MissionState == uxsvocab.MissionStateNoMission
		})
		roverPeer, ok := comp.PeerAddr(2)
		if !ok {
			t.Fatal("missing Rover #2 peer address")
		}

		var outSeq uint8
		sendToRover := func(compID uint8, msg mavcodec.Message) {
			t.Helper()
			outSeq++
			if sErr := comp.SendFrame(mavcodec.Frame{
				Sequence:    outSeq,
				SystemID:    mavcodec.GCSSystemID,
				ComponentID: compID,
				Message:     msg,
			}, roverPeer); sErr != nil {
				t.Fatalf("SendFrame(%T): %v", msg, sErr)
			}
		}
		awaitCommandAccepted := func(label string, cmd mavcodec.CommandLong) {
			t.Helper()
			sendToRover(mavcodec.CompIDAutopilot1, cmd)
			dl := time.After(2 * time.Second)
			for {
				select {
				case ack := <-acks:
					if ack.Command == cmd.Command {
						if ack.Result != mavcodec.MAVResultAccepted {
							t.Fatalf("%s COMMAND_ACK result = %d, want ACCEPTED", label, ack.Result)
						}
						return
					}
				case <-dl:
					t.Fatalf("timed out awaiting COMMAND_ACK for %s", label)
				}
			}
		}

		// Upload 2 close waypoints (3.5 m North and 7.5 m North) over real UDP.
		lla0, err := mocksitl.LocalNEDToLLA([3]float64{3.5, 0, 0}, origin)
		if err != nil {
			t.Fatalf("LocalNEDToLLA(0): %v", err)
		}
		lla1, err := mocksitl.LocalNEDToLLA([3]float64{7.5, 0, 0}, origin)
		if err != nil {
			t.Fatalf("LocalNEDToLLA(1): %v", err)
		}
		wps := []mavcodec.MissionItemInt{
			{
				Seq: 0, Command: mavcodec.MAVCmdNavWaypoint, Frame: mavcodec.MAVFrameGlobalRelativeAltInt,
				X: int32(math.Round(lla0[0] * 1e7)), Y: int32(math.Round(lla0[1] * 1e7)),
				Param4: float32(math.NaN()), Autocontinue: 1, TargetSystem: 2, TargetComponent: 1,
			},
			{
				Seq: 1, Command: mavcodec.MAVCmdNavWaypoint, Frame: mavcodec.MAVFrameGlobalRelativeAltInt,
				X: int32(math.Round(lla1[0] * 1e7)), Y: int32(math.Round(lla1[1] * 1e7)),
				Param4: float32(math.NaN()), Autocontinue: 1, TargetSystem: 2, TargetComponent: 1,
			},
		}
		sendToRover(mavcodec.CompIDMissionPlanner, mavcodec.MissionCount{
			Count: 2, TargetSystem: 2, TargetComponent: 1, MissionType: mavcodec.MAVMissionTypeMission,
		})
		uploaded := false
		uploadDL := time.After(3 * time.Second)
		for !uploaded {
			select {
			case rep := <-replies:
				switch m := rep.Message.(type) {
				case mavcodec.MissionRequestInt:
					sendToRover(mavcodec.CompIDMissionPlanner, wps[m.Seq])
				case mavcodec.MissionAck:
					if m.Type != mavcodec.MAVMissionAccepted {
						t.Fatalf("upload MISSION_ACK = %d, want ACCEPTED", m.Type)
					}
					uploaded = true
				}
			case <-uploadDL:
				t.Fatal("timed out completing UDP mission upload")
			}
		}
		_ = awaitSnap("not-started total=2", 2*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.HasMission && s.MissionState == uxsvocab.MissionStateNotStarted && s.MissionTotal == 2
		})

		// 1. Run mission to COMPLETE (reachedseq == 1).
		awaitCommandAccepted("mission-start initial", mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart,
		})
		_ = awaitSnap("complete reachedseq=1", 6*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.HasMission && s.MissionState == uxsvocab.MissionStateComplete && s.HasMissionReached && s.MissionReachedSeq == 1
		})

		// 2. Teleport Rover back to origin, run mission-set-current(seq=0, reset=1) -> PAUSED:
		//    Tracker MUST immediately reset HasMissionReached=false, reachedseq=-1 before mission-continue!
		if err := swarm.SetVehicleLocalKinematics(2, [3]float64{0, 0, 0}, [3]float64{0, 0, 0}); err != nil {
			t.Fatalf("SetVehicleLocalKinematics: %v", err)
		}
		awaitCommandAccepted("mission-set-current(0, reset=1)", mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoSetMissionCurrent, Param1: 0, Param2: 1,
		})
		_ = awaitSnap("complete->paused reachedseq reset", 2*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.HasMission && s.MissionState == uxsvocab.MissionStatePaused && s.MissionSeq == 0 && !s.HasMissionReached && s.MissionReachedSeq == -1
		})

		// 3. Resume (mission-continue), wait for WP 0 reached (reachedseq == 0, active seq == 1), pause (preserving reachedseq == 0),
		//    then mission-start (paused -> active rewinding seq 1 -> 0 == reachedseq) -> resets reachedseq=-1!
		awaitCommandAccepted("mission-continue", mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 1,
		})
		_ = awaitSnap("active seq=1 reachedseq=0", 4*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.HasMission && s.MissionState == uxsvocab.MissionStateActive && s.MissionSeq == 1 && s.HasMissionReached && s.MissionReachedSeq == 0
		})
		awaitCommandAccepted("mission-pause on leg 0->1", mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdDoPauseContinue, Param1: 0,
		})
		_ = awaitSnap("paused seq=1 preserving reachedseq=0", 2*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.HasMission && s.MissionState == uxsvocab.MissionStatePaused && s.MissionSeq == 1 && s.HasMissionReached && s.MissionReachedSeq == 0
		})
		if err := swarm.SetVehicleLocalKinematics(2, [3]float64{0, 0, 0}, [3]float64{0, 0, 0}); err != nil {
			t.Fatalf("SetVehicleLocalKinematics(restart): %v", err)
		}
		awaitCommandAccepted("paused->mission-start rewind", mavcodec.CommandLong{
			TargetSystem: 2, TargetComponent: 1, Command: mavcodec.MAVCmdMissionStart,
		})
		_ = awaitSnap("paused->mission-start reachedseq reset", 2*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.HasMission && s.MissionState == uxsvocab.MissionStateActive && s.MissionSeq == 0 && !s.HasMissionReached && s.MissionReachedSeq == -1
		})

		// 4. Drop Rover from sitl-local to mesh-high-rate mid-run: periodic #42 stops while 10 Hz heartbeats and 25 Hz kinematics continue!
		if err := swarm.SetVehicleLinkTier(2, mavcodec.LinkTierMeshHighRate); err != nil {
			t.Fatalf("SetVehicleLinkTier(mesh-high-rate): %v", err)
		}
		_ = awaitSnap("mesh-high-rate while HasMission still live (<3s)", 2*time.Second, func(s uxsvocab.VehicleSnapshot) bool {
			return s.LinkTier == uxsvocab.LinkTierMeshHighRate && s.HasMission
		})
		expiredSnap := awaitSnap("mesh-high-rate HasMission=false after 3s without #42", 4500*time.Millisecond, func(s uxsvocab.VehicleSnapshot) bool {
			return s.LinkTier == uxsvocab.LinkTierMeshHighRate && !s.HasMission && s.MissionState == uxsvocab.MissionStateUnknown && s.MissionSeq == 0 && s.MissionTotal == 0
		})
		if comp.tracker.IsLinkLost(2) {
			t.Fatal("Rover #2 unexpectedly marked link_lost while 10 Hz mesh-high-rate heartbeats continued")
		}
		for _, trp := range expiredSnap.Triples() {
			if trp.Predicate == uxsvocab.PredicateMissionState && (trp.Confidence != 0.0 || trp.Object != uxsvocab.MissionStateUnknown) {
				t.Fatalf("expired live mesh snapshot mission.state triple = %+v", trp)
			}
		}

		// Confirm JetStream ENTITY stream received the post-expiry HasMission=false VehicleSnapshot upsert!
		cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
			DeliverPolicy: jetstream.DeliverLastPerSubjectPolicy,
			FilterSubject: "entity.uxs.upsert",
			AckPolicy:     jetstream.AckNonePolicy,
		})
		if err != nil {
			t.Fatalf("CreateOrUpdateConsumer: %v", err)
		}
		jsDeadline := time.Now().Add(2 * time.Second)
		sawJSExpired := false
		for time.Now().Before(jsDeadline) && !sawJSExpired {
			batch, fErr := cons.FetchNoWait(4)
			if fErr == nil {
				for m := range batch.Messages() {
					var env struct {
						Payload uxsvocab.VehicleSnapshot `json:"payload"`
					}
					if json.Unmarshal(m.Data(), &env) == nil &&
						env.Payload.SysID == 2 &&
						env.Payload.LinkTier == uxsvocab.LinkTierMeshHighRate &&
						!env.Payload.HasMission {
						sawJSExpired = true
					}
				}
			}
			if !sawJSExpired {
				time.Sleep(40 * time.Millisecond)
			}
		}
		if !sawJSExpired {
			t.Fatal("JetStream entity.uxs.upsert did not publish post-expiry HasMission=false VehicleSnapshot")
		}
	})
}
