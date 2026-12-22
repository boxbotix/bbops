// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

//go:build unix

package mavlink

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/natsclient"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"golang.org/x/sys/unix"
)

func startDSCPTestNATS(t *testing.T) *natsclient.Client {
	t.Helper()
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
	return nc
}

func allocateUDPPortForHost(t *testing.T, host string) (int, bool) {
	t.Helper()
	udpAddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(host, "0"))
	if err != nil {
		return 0, false
	}
	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return 0, false
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port, true
}

func newDSCPTestComponent(
	t *testing.T,
	nc *natsclient.Client,
	host string,
	port int,
	allowedPeers []string,
) (*Component, *bytes.Buffer) {
	t.Helper()
	cfg := map[string]any{
		"skg_hz":          4,
		"link_timeout_ms": 500,
		"ports": map[string]any{
			"inputs": []map[string]any{
				{
					"name":     "mavlink_udp",
					"external": true,
					"config": map[string]any{
						"kind":     "network",
						"protocol": "udp",
						"host":     host,
						"port":     port,
					},
				},
			},
		},
	}
	if len(allowedPeers) > 0 {
		cfg["allowed_peers"] = allowedPeers
	}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal config: %v", err)
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	comp, err := NewComponent(rawCfg, component.Dependencies{
		NATSClient: nc,
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewComponent(%s:%d): %v", host, port, err)
	}
	comp.logger = logger
	if err := comp.Initialize(); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return comp, &logBuf
}

func verifyOutboundC2AndHeartbeatEgress(t *testing.T, comp *Component, peerHost string) {
	t.Helper()
	peerUDPAddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(peerHost, "0"))
	if err != nil {
		t.Fatalf("ResolveUDPAddr(%q): %v", peerHost, err)
	}
	peerConn, err := net.ListenUDP("udp", peerUDPAddr)
	if err != nil {
		t.Fatalf("ListenUDP(%q): %v", peerHost, err)
	}
	t.Cleanup(func() { _ = peerConn.Close() })
	peerAP := peerConn.LocalAddr().(*net.UDPAddr).AddrPort()

	outbound := []mavcodec.Frame{
		{
			Sequence:    1,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.Heartbeat{
				CustomMode:     0,
				Type:           mavcodec.MAVTypeGCS,
				Autopilot:      mavcodec.AutopilotGeneric,
				BaseMode:       0,
				SystemStatus:   mavcodec.MAVStateActive,
				MAVLinkVersion: mavcodec.MAVLinkVersionV2,
			},
		},
		{
			Sequence:    2,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.CommandLong{
				TargetSystem:    1,
				TargetComponent: mavcodec.CompIDAutopilot1,
				Command:         mavcodec.MAVCmdComponentArmDisarm,
				Param1:          1,
			},
		},
		{
			Sequence:    3,
			SystemID:    mavcodec.GCSSystemID,
			ComponentID: mavcodec.CompIDMissionPlanner,
			Message: mavcodec.SetPositionTargetLocalNED{
				TimeBootMs:      100,
				TargetSystem:    1,
				TargetComponent: mavcodec.CompIDAutopilot1,
				CoordinateFrame: 1, // MAV_FRAME_LOCAL_NED
				TypeMask:        mavcodec.PositionTargetTypeMaskVelocityOnly,
				Vx:              1.25,
				Vy:              -0.5,
				Vz:              0,
				YawRate:         0.1,
			},
		},
	}

	buf := make([]byte, 512)
	for i, want := range outbound {
		if err := comp.SendFrame(want, peerAP); err != nil {
			t.Fatalf("SendFrame[%d]: %v", i, err)
		}
		_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := peerConn.ReadFromUDPAddrPort(buf)
		if err != nil {
			t.Fatalf("ReadFromUDPAddrPort[%d]: %v", i, err)
		}
		got, err := mavcodec.DecodeFrame(buf[:n])
		if err != nil {
			t.Fatalf("DecodeFrame[%d]: %v", i, err)
		}
		if got.Sequence != want.Sequence || got.SystemID != mavcodec.GCSSystemID || got.Message.MessageID() != want.Message.MessageID() {
			t.Fatalf("received frame[%d] = (seq=%d sys=%d msg=%d), want (seq=%d sys=%d msg=%d)",
				i, got.Sequence, got.SystemID, got.Message.MessageID(), want.Sequence, mavcodec.GCSSystemID, want.Message.MessageID())
		}
	}
}

func readSocketIntOpt(t *testing.T, conn *net.UDPConn, level, opt int) int {
	t.Helper()
	rawConn, err := conn.SyscallConn()
	if err != nil {
		t.Fatalf("SyscallConn: %v", err)
	}
	var (
		val    int
		optErr error
	)
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		val, optErr = unix.GetsockoptInt(int(fd), level, opt)
	}); ctrlErr != nil {
		t.Fatalf("RawConn.Control: %v", ctrlErr)
	}
	if optErr != nil {
		t.Fatalf("GetsockoptInt(level=%d, opt=%d): %v", level, opt, optErr)
	}
	return val
}

// spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
func TestComponentUDPSocketDSCPEFMarkingAndRefusalWarnings(t *testing.T) {
	// Independent RFC 3246 oracle: Expedited Forwarding DSCP codepoint is decimal 46 (0b101110)
	// in bits [7:2] of the 8-bit TOS / Traffic Class octet with ECN bits [1:0] = 0b00 -> decimal 184 (0xB8).
	const (
		oracleDSCPEF = 46
		oracleTOSEF  = 184
	)
	if DSCPEF != oracleDSCPEF || TOSEF != oracleTOSEF {
		t.Fatalf("(DSCPEF, TOSEF) = (0x%X, 0x%X), want (0x%X, 0x%X)", DSCPEF, TOSEF, oracleDSCPEF, oracleTOSEF)
	}

	nc := startDSCPTestNATS(t)

	t.Run("live IPv4 socket sets IP_TOS to 0xB8 without warnings and delivers C2 and heartbeat egress", func(t *testing.T) {
		port := allocateLoopbackUDPPort(t)
		comp, logBuf := newDSCPTestComponent(t, nc, "127.0.0.1", port, nil)
		if err := comp.Start(context.Background()); err != nil {
			t.Fatalf("Start IPv4: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = comp.Stop(stopCtx)
		})

		gotTOS := readSocketIntOpt(t, comp.UDPConn(), unix.IPPROTO_IP, unix.IP_TOS)
		if (gotTOS & 0xFC) != oracleTOSEF {
			t.Fatalf("IPv4 IP_TOS & 0xFC = 0x%X (raw 0x%X), want 0x%X", gotTOS&0xFC, gotTOS, oracleTOSEF)
		}
		if (gotTOS >> 2) != oracleDSCPEF {
			t.Fatalf("IPv4 DSCP = %d, want %d", gotTOS>>2, oracleDSCPEF)
		}
		if logs := logBuf.String(); logs != "" {
			t.Fatalf("unexpected DSCP warning on IPv4 socket: %s", logs)
		}
		verifyOutboundC2AndHeartbeatEgress(t, comp, "127.0.0.1")
	})

	t.Run("live IPv6 socket sets IPV6_TCLASS to 0xB8 without warnings and delivers C2 and heartbeat egress", func(t *testing.T) {
		port, ok := allocateUDPPortForHost(t, "::1")
		if !ok {
			t.Skip("IPv6 loopback unavailable on host")
		}
		comp, logBuf := newDSCPTestComponent(t, nc, "::1", port, []string{"::1/128"})
		if err := comp.Start(context.Background()); err != nil {
			t.Fatalf("Start IPv6: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = comp.Stop(stopCtx)
		})

		gotTClass := readSocketIntOpt(t, comp.UDPConn(), unix.IPPROTO_IPV6, unix.IPV6_TCLASS)
		if (gotTClass & 0xFC) != oracleTOSEF {
			t.Fatalf("IPv6 IPV6_TCLASS & 0xFC = 0x%X (raw 0x%X), want 0x%X", gotTClass&0xFC, gotTClass, oracleTOSEF)
		}
		if logs := logBuf.String(); logs != "" {
			t.Fatalf("unexpected DSCP warning on specific IPv6 socket: %s", logs)
		}
		verifyOutboundC2AndHeartbeatEgress(t, comp, "::1")
	})

	t.Run("dual-stack partial refusal warns identifying refused option and preserves startup and egress", func(t *testing.T) {
		port, ok := allocateUDPPortForHost(t, "::")
		if !ok {
			t.Skip("dual-stack :: UDP bind unavailable on host")
		}
		comp, logBuf := newDSCPTestComponent(t, nc, "::", port, []string{"127.0.0.1/32", "::1/128"})

		type recordedCall struct {
			level int
			opt   int
			value int
		}
		var (
			mu    sync.Mutex
			calls []recordedCall
		)
		comp.setsockoptIntFn = func(_, level, opt, value int) error {
			mu.Lock()
			calls = append(calls, recordedCall{level: level, opt: opt, value: value})
			mu.Unlock()
			if level == unix.IPPROTO_IP && opt == unix.IP_TOS {
				return unix.ENOPROTOOPT
			}
			return nil
		}

		if err := comp.Start(context.Background()); err != nil {
			t.Fatalf("Start dual-stack with partial refusal: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = comp.Stop(stopCtx)
		})

		mu.Lock()
		gotCalls := append([]recordedCall(nil), calls...)
		mu.Unlock()
		wantCalls := []recordedCall{
			{level: unix.IPPROTO_IPV6, opt: unix.IPV6_TCLASS, value: oracleTOSEF},
			{level: unix.IPPROTO_IP, opt: unix.IP_TOS, value: oracleTOSEF},
		}
		if len(gotCalls) != len(wantCalls) || gotCalls[0] != wantCalls[0] || gotCalls[1] != wantCalls[1] {
			t.Fatalf("dual-stack setsockopt calls = %+v, want %+v", gotCalls, wantCalls)
		}

		logs := logBuf.String()
		if !strings.Contains(logs, "option=IP_TOS") {
			t.Fatalf("partial refusal warning missing option=IP_TOS: %q", logs)
		}
		if strings.Contains(logs, "option=IPV6_TCLASS") {
			t.Fatalf("partial refusal logged unexpected warning for succeeding IPV6_TCLASS: %q", logs)
		}
		verifyOutboundC2AndHeartbeatEgress(t, comp, "::1")
	})

	t.Run("total refusal on dual-stack and IPv4 warns for every refused option and preserves startup and egress", func(t *testing.T) {
		// Dual-stack total refusal via configureUDPSocketDSCPEF against a bound UDP socket + live IPv4 Component.Start total refusal.
		dsConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if err != nil {
			t.Fatalf("ListenUDP: %v", err)
		}
		t.Cleanup(func() { _ = dsConn.Close() })

		var dsLogBuf bytes.Buffer
		dsLogger := slog.New(slog.NewTextHandler(&dsLogBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		dsCalls := 0
		configureUDPSocketDSCPEF(dsConn, netip.IPv6Unspecified(), dsLogger, func(_, _, _, value int) error {
			if value != oracleTOSEF {
				t.Errorf("setsockopt value = 0x%X, want 0x%X", value, oracleTOSEF)
			}
			dsCalls++
			return unix.EPERM
		})
		if dsCalls != 2 {
			t.Fatalf("dual-stack total refusal attempted %d options, want 2", dsCalls)
		}
		dsLogs := dsLogBuf.String()
		if !strings.Contains(dsLogs, "option=IPV6_TCLASS") || !strings.Contains(dsLogs, "option=IP_TOS") {
			t.Fatalf("dual-stack total refusal logs must identify both IPV6_TCLASS and IP_TOS, got: %q", dsLogs)
		}

		port := allocateLoopbackUDPPort(t)
		comp, v4LogBuf := newDSCPTestComponent(t, nc, "127.0.0.1", port, nil)
		v4Calls := 0
		comp.setsockoptIntFn = func(_, level, opt, value int) error {
			v4Calls++
			if level != unix.IPPROTO_IP || opt != unix.IP_TOS || value != oracleTOSEF {
				t.Errorf("IPv4 setsockopt = (level=%d opt=%d val=0x%X), want (IPPROTO_IP, IP_TOS, 0x%X)", level, opt, value, oracleTOSEF)
			}
			return unix.EPERM
		}
		if err := comp.Start(context.Background()); err != nil {
			t.Fatalf("Start IPv4 with total refusal: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = comp.Stop(stopCtx)
		})
		if v4Calls != 1 {
			t.Fatalf("IPv4 total refusal attempted %d options, want 1", v4Calls)
		}
		if !strings.Contains(v4LogBuf.String(), "option=IP_TOS") {
			t.Fatalf("IPv4 total refusal logs missing option=IP_TOS: %q", v4LogBuf.String())
		}
		verifyOutboundC2AndHeartbeatEgress(t, comp, "127.0.0.1")
	})
}
