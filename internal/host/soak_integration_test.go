package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/vocabulary"
	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go/jetstream"
)

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestColdStartPassivePeerDiscoveryThreeDomains(t *testing.T) {
	// Models boxbotix/bbstack @ 327a2f1549f6e274d1e0d1c8db49c453cfb7ab5b (crates/bbnav/src/sitl.rs:698-731):
	// one shared UDP socket bound on its own port that emits zero packets until a decoded inbound
	// MAVLink v2 frame reveals the peer address, then streams Quad (#1), Rover (#2), and Boat (#3)
	// and ACKs #76 NAV_LOITER_UNLIM through the mocksitl loopback discovery bridge to unmodified bbops.
	passiveConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP passive SITL peer: %v", err)
	}
	defer func() { _ = passiveConn.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var (
		peerMu   sync.Mutex
		lastPeer *net.UDPAddr
	)
	stopPassive := make(chan struct{})
	var passiveWg sync.WaitGroup
	passiveWg.Add(2)
	go func() {
		defer passiveWg.Done()
		buf := make([]byte, 1024)
		var ackSeq uint8
		for {
			_ = passiveConn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, src, rErr := passiveConn.ReadFromUDP(buf)
			if rErr != nil {
				select {
				case <-stopPassive:
					return
				default:
					continue
				}
			}
			frame, decErr := mavcodec.DecodeFrame(buf[:n])
			if decErr != nil {
				continue
			}
			peerMu.Lock()
			lastPeer = src
			peerMu.Unlock()
			if cmd, ok := frame.Message.(mavcodec.CommandLong); ok && cmd.Command == mavcodec.MAVCmdNavLoiterUnlim {
				ackSeq++
				if raw, eErr := mavcodec.EncodeFrame(mavcodec.Frame{
					Sequence: ackSeq, SystemID: cmd.TargetSystem, ComponentID: mavcodec.CompIDAutopilot1,
					Message: mavcodec.CommandAck{
						Command:         cmd.Command,
						Result:          mavcodec.MAVResultAccepted,
						TargetSystem:    frame.SystemID,
						TargetComponent: frame.ComponentID,
					},
				}); eErr == nil {
					_, _ = passiveConn.WriteToUDP(raw, src)
				}
			}
		}
	}()
	go func() {
		defer passiveWg.Done()
		domains := []struct {
			sysid  uint8
			domain mavcodec.VehicleDomain
		}{
			{1, mavcodec.DomainQuadcopter},
			{2, mavcodec.DomainRover},
			{3, mavcodec.DomainSurfaceBoat},
		}
		var seq [4]uint8
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopPassive:
				return
			case <-ticker.C:
				peerMu.Lock()
				dst := lastPeer
				peerMu.Unlock()
				if dst == nil {
					continue
				}
				for _, d := range domains {
					hb, hErr := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
						Armed:        true,
						SystemStatus: mavcodec.MAVStateActive,
						Custom: mavcodec.CustomMode{
							Domain:           d.domain,
							ControlAuthority: mavcodec.AuthorityCompanionTeleop,
							CompanionMode:    mavcodec.ModeTeleopVelocity,
							LinkTier:         mavcodec.LinkTierSITLLocal,
							HealthFlags:      uxsvocab.HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
						},
					})
					if hErr != nil {
						continue
					}
					seq[d.sysid]++
					if raw, eErr := mavcodec.EncodeFrame(mavcodec.Frame{
						Sequence: seq[d.sysid], SystemID: d.sysid, ComponentID: mavcodec.CompIDAutopilot1, Message: hb,
					}); eErr == nil {
						_, _ = passiveConn.WriteToUDP(raw, dst)
					}
				}
			}
		}
	}()
	defer func() {
		close(stopPassive)
		_ = passiveConn.Close()
		passiveWg.Wait()
	}()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Logger:  slog.New(slog.DiscardHandler),
		Overrides: host.PortOverrides{
			MetricsPort: -1,
		},
		Version: "test-m3.2-passive-discovery",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	bridge, err := mocksitl.StartBridge(ctx, mocksitl.BridgeConfig{
		SITLAddr:      passiveConn.LocalAddr().String(),
		BBopsAddr:     rt.Endpoints().MAVLinkUDPAddr,
		ProbeInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("mocksitl.StartBridge: %v", err)
	}
	defer func() { _ = bridge.Stop(context.Background()) }()

	passiveAddr := passiveConn.LocalAddr().String()
	bbopsAddr := rt.Endpoints().MAVLinkUDPAddr
	bridgeAddr := bridge.LocalAddr().String()
	if bbopsAddr == passiveAddr || bbopsAddr == bridgeAddr || passiveAddr == bridgeAddr {
		t.Fatalf("expected three distinct loopback UDP ports (bbops=%s bridge=%s passive=%s)", bbopsAddr, bridgeAddr, passiveAddr)
	}

	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"
	platform := rt.Platform()
	wantDomains := map[uint8]string{
		1: uxsvocab.DomainQuadcopter,
		2: uxsvocab.DomainRover,
		3: uxsvocab.DomainSurfaceBoat,
	}
	waitForCondition(t, 10*time.Second, "all three domains discovered from cold start via SITL bridge", func() bool {
		for sysid, wantDomain := range wantDomains {
			id, idErr := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, bridge.LocalAddr(), sysid)
			if idErr != nil {
				return false
			}
			triples, ok := queryEntityTriples(ctx, gqlURL, id)
			if !ok || triples[uxsvocab.PredicateDomainKind] != wantDomain {
				return false
			}
		}
		return true
	})

	// Confirm bidirectional forwarding: unmodified bbops sends #76 -> bridge -> passive peer -> #77 ACK -> bridge -> bbops.
	rawReq, _ := json.Marshal(control.CommandRequest{SysID: 1, Action: control.ActionHoldPosition})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, rt.Endpoints().HTTPBaseURL+control.CommandFrontDoorPath, bytes.NewReader(rawReq))
	if err != nil {
		t.Fatalf("NewRequest hold-position: %v", err)
	}
	httpReq.Header.Set("Origin", rt.Endpoints().HTTPBaseURL)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("POST /control/command hold-position: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hold-position status=%d body=%s", resp.StatusCode, string(respBody))
	}
	var env control.Envelope[control.CommandResult]
	if err := json.Unmarshal(respBody, &env); err != nil || !env.OK || env.Result == nil {
		t.Fatalf("decode hold-position envelope: err=%v body=%s", err, string(respBody))
	}
	waitForCondition(t, 5*time.Second, "hold-position confirmed round-trip through SITL bridge", func() bool {
		triples, ok := queryEntityTriples(ctx, gqlURL, env.Result.CommandID)
		return ok && triples[control.PredicateCommandPhase] == control.PhaseConfirmed
	})
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestMockSITLClosedLoopIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir:   t.TempDir(),
		UIDir:     t.TempDir(),
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: host.PortOverrides{MetricsPort: -1},
		Version:   "test-m3.2-loopback",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	endpoints := rt.Endpoints()
	baseURL := endpoints.HTTPBaseURL
	parsedBase, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", baseURL, err)
	}
	sameOriginHdr := http.Header{"Origin": []string{baseURL}}
	wsBase := "ws://" + parsedBase.Host

	telConn, _, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/telemetry", sameOriginHdr) //nolint:bodyclose
	if err != nil {
		t.Fatalf("dial /ws/telemetry: %v", err)
	}
	defer func() { _ = telConn.Close() }()

	graphConn, _, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/graph", sameOriginHdr) //nolint:bodyclose
	if err != nil {
		t.Fatalf("dial /ws/graph: %v", err)
	}
	defer func() { _ = graphConn.Close() }()

	var (
		wsMu              sync.Mutex
		seenTelSys        = make(map[string]int)
		seenEventKinds    = make(map[string]int)
		seenGraphEntities = make(map[string]bool)
		seenGraphSynced   bool
	)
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
			wsMu.Lock()
			if strings.HasPrefix(env.Subject, "bbops.telemetry.events.") {
				var ev struct {
					Kind string `json:"kind"`
				}
				if json.Unmarshal(env.Payload, &ev) == nil && ev.Kind != "" {
					seenEventKinds[ev.Kind]++
				}
			} else if strings.HasPrefix(env.Subject, "bbops.telemetry.") {
				seenTelSys[env.Subject]++
			}
			wsMu.Unlock()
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
			wsMu.Lock()
			switch env.Type {
			case "put":
				if env.Bucket == graph.BucketEntityStates && env.Key != "" {
					seenGraphEntities[env.Key] = true
				}
			case "synced":
				if env.Bucket == graph.BucketEntityStates {
					seenGraphSynced = true
				}
			}
			wsMu.Unlock()
		}
	}()
	defer func() {
		_ = telConn.Close()
		_ = graphConn.Close()
		wsWg.Wait()
	}()

	hostUDPAddr, err := net.ResolveUDPAddr("udp", endpoints.MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr(%q): %v", endpoints.MAVLinkUDPAddr, err)
	}
	swarmTapConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP swarmTapConn: %v", err)
	}
	defer func() { _ = swarmTapConn.Close() }()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:            swarmTapConn.LocalAddr().String(),
		Vehicles:              3,
		KinematicsHz:          20,
		HeartbeatHz:           2,
		DeadmanTimeout:        300 * time.Millisecond,
		EmitInitialStatusText: true,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}

	type observedWireAck struct {
		Peer     string
		SwarmSrc string
		SysID    uint8
		Ack      mavcodec.CommandAck
	}
	type tapVehicleRelay struct {
		conn    *net.UDPConn
		relayAP string
		swarmAP *net.UDPAddr
	}
	var (
		ackMu        sync.Mutex
		observedAcks []observedWireAck
		relaysBySrc  = make(map[string]*tapVehicleRelay, 3)
		relayConns   = make([]*net.UDPConn, 0, 3)
		stopTap      = make(chan struct{})
		tapWg        sync.WaitGroup
	)
	defer func() {
		_ = swarm.Stop(context.Background())
		close(stopTap)
		_ = swarmTapConn.Close()
		for _, c := range relayConns {
			_ = c.Close()
		}
		tapWg.Wait()
	}()

	platform := rt.Platform()
	wantIDs := make([]string, 3)
	wantKeys := make([]string, 3)
	for i := 0; i < 3; i++ {
		sysid := uint8(i + 1)
		swarmAP, ok := swarm.VehicleLocalAddr(sysid)
		if !ok {
			t.Fatalf("VehicleLocalAddr(%d) unavailable", sysid)
		}
		relayConn, rErr := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if rErr != nil {
			t.Fatalf("ListenUDP relayConn(%d): %v", sysid, rErr)
		}
		relayConns = append(relayConns, relayConn)
		relayAddrPort := relayConn.LocalAddr().(*net.UDPAddr).AddrPort()
		vkey, kErr := uxsvocab.FormatVehicleKey(relayAddrPort, sysid)
		if kErr != nil {
			t.Fatalf("FormatVehicleKey(%d): %v", sysid, kErr)
		}
		id, idErr := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, relayAddrPort, sysid)
		if idErr != nil {
			t.Fatalf("VehicleEntityIDForEndpoint(%d): %v", sysid, idErr)
		}
		wantKeys[i] = vkey
		wantIDs[i] = id
		rv := &tapVehicleRelay{
			conn:    relayConn,
			relayAP: relayAddrPort.String(),
			swarmAP: net.UDPAddrFromAddrPort(swarmAP),
		}
		relaysBySrc[swarmAP.String()] = rv

		tapWg.Add(1)
		go func(r *tapVehicleRelay) {
			defer tapWg.Done()
			buf := make([]byte, 1024)
			for {
				_ = r.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
				n, _, readErr := r.conn.ReadFromUDP(buf)
				if readErr != nil {
					select {
					case <-stopTap:
						return
					default:
						continue
					}
				}
				_, _ = swarmTapConn.WriteToUDP(buf[:n], r.swarmAP)
			}
		}(rv)
	}

	tapWg.Add(1)
	go func() {
		defer tapWg.Done()
		buf := make([]byte, 1024)
		for {
			_ = swarmTapConn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, src, readErr := swarmTapConn.ReadFromUDP(buf)
			if readErr != nil {
				select {
				case <-stopTap:
					return
				default:
					continue
				}
			}
			rv := relaysBySrc[src.AddrPort().String()]
			if rv == nil {
				continue
			}
			if frame, decErr := mavcodec.DecodeFrame(buf[:n]); decErr == nil {
				if ack, isAck := frame.Message.(mavcodec.CommandAck); isAck {
					ackMu.Lock()
					observedAcks = append(observedAcks, observedWireAck{
						Peer:     rv.relayAP,
						SwarmSrc: src.AddrPort().String(),
						SysID:    frame.SystemID,
						Ack:      ack,
					})
					ackMu.Unlock()
				}
			}
			_, _ = rv.conn.WriteToUDP(buf[:n], hostUDPAddr)
		}
	}()

	// 1. Verify WS #1 telemetry + statustext and WS #2 ENTITY_STATES puts + synced.
	waitForCondition(t, 10*time.Second, "WS #1 and WS #2 deliver all 3 mock-sitl vehicles", func() bool {
		wsMu.Lock()
		defer wsMu.Unlock()
		if !seenGraphSynced || seenEventKinds["statustext"] < 3 {
			return false
		}
		for i, id := range wantIDs {
			subj := "bbops.telemetry." + wantKeys[i]
			if seenTelSys[subj] < 2 || !seenGraphEntities[id] {
				return false
			}
		}
		return true
	})

	// 2. Query GraphQL for SurfaceBoat (#3) and assert 27 predicates, signal profile, and crabbing drift.
	gqlURL := baseURL + "/graph-gateway/graphql"
	waitForCondition(t, 10*time.Second, "GraphQL returns crabbing SurfaceBoat #3 with 27 triples", func() bool {
		triples, ok := queryEntityTriples(ctx, gqlURL, wantIDs[2])
		if !ok || len(triples) != 27 {
			return false
		}
		if triples[vocabulary.EntityIndexingProfile] != vocabulary.IndexingProfileSignal {
			return false
		}
		if triples[uxsvocab.PredicateDomainKind] != uxsvocab.DomainSurfaceBoat {
			return false
		}
		hdg, hOK := triples[uxsvocab.PredicateKinematicsHeadingDeg].(float64)
		vx, vxOK := triples[uxsvocab.PredicateKinematicsVx].(float64)
		vy, vyOK := triples[uxsvocab.PredicateKinematicsVy].(float64)
		return hOK && vxOK && vyOK && math.Abs(hdg-90.0) < 0.5 && vx > 0.3 && vx < 1.0 && vy > 2.0
	})

	postControl := func(path string, body any) (int, []byte) {
		t.Helper()
		raw, mErr := json.Marshal(body)
		if mErr != nil {
			t.Fatalf("Marshal %s: %v", path, mErr)
		}
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(raw))
		if rErr != nil {
			t.Fatalf("NewRequest %s: %v", path, rErr)
		}
		req.Header.Set("Origin", baseURL)
		req.Header.Set("Content-Type", "application/json")
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil {
			t.Fatalf("POST %s: %v", path, dErr)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, respBody
	}

	submitCommandAndAwaitPhase := func(req control.CommandRequest, wantPhase string) string {
		t.Helper()
		status, body := postControl(control.CommandFrontDoorPath, req)
		if status != http.StatusOK {
			t.Fatalf("POST /control/command %+v status=%d body=%s", req, status, string(body))
		}
		var env control.Envelope[control.CommandResult]
		if err := json.Unmarshal(body, &env); err != nil || !env.OK || env.Result == nil {
			t.Fatalf("decode command envelope: err=%v body=%s", err, string(body))
		}
		cmdID := env.Result.CommandID
		waitForCondition(t, 5*time.Second, fmt.Sprintf("command %s (%s) -> %s", cmdID, req.Action, wantPhase), func() bool {
			triples, ok := queryEntityTriples(ctx, gqlURL, cmdID)
			return ok && triples[control.PredicateCommandPhase] == wantPhase
		})
		return cmdID
	}

	// 3. #84 velocity teleop on Quadcopter (#1) + server lease expiry / 300ms deadman clamp:
	// Quadcopter #1 boots armed in ModeAutonomousVelocity (AuthorityCompanionAutonomous), rejecting
	// #84 teleop with 409 authority_not_teleop until DO_SET_MODE (mode-teleop) enters CompanionTeleop.
	if st1Boot, ok := swarm.VehicleState(1); !ok || st1Boot.Mode != mavcodec.ModeAutonomousVelocity || st1Boot.Authority != mavcodec.AuthorityCompanionAutonomous {
		t.Fatalf("Quadcopter #1 boot state = (%+v, %v), want ModeAutonomousVelocity / AuthorityCompanionAutonomous", st1Boot, ok)
	}
	preModeStatus, preModeBody := postControl(control.TeleopFrontDoorPath, map[string]any{
		"sysid": 1, "frame": control.FrameLocalNED,
		"vx": 3.5, "vy": -1.0, "vz": 0.0, "yaw_rate": 0.15, "engage": true,
	})
	if preModeStatus != http.StatusConflict || !strings.Contains(string(preModeBody), "authority_not_teleop") {
		t.Fatalf("pre-mode-teleop POST /control/teleop = (%d, %s), want 409 authority_not_teleop", preModeStatus, string(preModeBody))
	}
	submitCommandAndAwaitPhase(control.CommandRequest{SysID: 1, Action: control.ActionModeTeleop}, control.PhaseConfirmed)
	status, teleopBody := postControl(control.TeleopFrontDoorPath, map[string]any{
		"sysid": 1, "frame": control.FrameLocalNED,
		"vx": 3.5, "vy": -1.0, "vz": 0.0, "yaw_rate": 0.15, "engage": true,
	})
	if status != http.StatusOK {
		t.Fatalf("POST /control/teleop status=%d body=%s", status, string(teleopBody))
	}
	waitForCondition(t, 3*time.Second, "Quadcopter #1 applies #84 velocity and receives GCS heartbeat", func() bool {
		st, ok := swarm.VehicleState(1)
		return ok && st.TeleopActive && st.GCSHeartbeatCount > 0 && math.Abs(st.Vel[0]-3.5) < 1e-3
	})
	waitForCondition(t, 3*time.Second, "Quadcopter #1 returns to zero velocity after teleop silence", func() bool {
		st, ok := swarm.VehicleState(1)
		return ok && !st.TeleopActive && st.Vel == [3]float64{}
	})

	// 4. ModeTeleop -> #84 teleop displacement -> Hold Position (NAV_LOITER_UNLIM) -> Auto Mode (DO_SET_MODE) on Rover (#2)
	// verifies f32-exact 0xB1 word, stationary hold, and jump-free autonomous orbit resumption from displaced NED.
	roverBoot, _ := swarm.VehicleState(2)
	submitCommandAndAwaitPhase(control.CommandRequest{SysID: 2, Action: control.ActionModeTeleop}, control.PhaseConfirmed)
	status, teleopBody = postControl(control.TeleopFrontDoorPath, map[string]any{
		"sysid": 2, "frame": control.FrameLocalNED,
		"vx": 18.0, "vy": -14.0, "vz": 0.0, "yaw_rate": 0.3, "engage": true,
	})
	if status != http.StatusOK {
		t.Fatalf("POST /control/teleop Rover #2 status=%d body=%s", status, string(teleopBody))
	}
	waitForCondition(t, 3*time.Second, "Rover #2 moving under #84 teleop", func() bool {
		st, ok := swarm.VehicleState(2)
		return ok && st.TeleopActive && math.Abs(st.CmdVel[0]-18.0) < 1e-3
	})

	// 5. #76 NAV_LOITER_UNLIM (hold-position) confirmed on Rover (#2) stops both commanded and cruise motion cleanly.
	submitCommandAndAwaitPhase(control.CommandRequest{SysID: 2, Action: control.ActionHoldPosition}, control.PhaseConfirmed)
	var roverHeld mocksitl.VehicleSnapshot
	waitForCondition(t, 3*time.Second, "Rover #2 holds stationary in ModeHoldPosition", func() bool {
		st, ok := swarm.VehicleState(2)
		if !ok || st.Mode != mavcodec.ModeHoldPosition || st.Authority != mavcodec.AuthorityCompanionTeleop ||
			st.TeleopActive || st.CmdVel != [3]float64{} || st.Vel != [3]float64{} {
			return false
		}
		roverHeld = st
		return true
	})

	submitCommandAndAwaitPhase(control.CommandRequest{SysID: 2, Action: control.ActionModeAutonomous}, control.PhaseConfirmed)
	waitForCondition(t, 3*time.Second, "Rover #2 resumes autonomous orbit smoothly from held NED without teleporting back to boot homeNED", func() bool {
		st, ok := swarm.VehicleState(2)
		if !ok || st.Mode != mavcodec.ModeAutonomousVelocity || st.Authority != mavcodec.AuthorityCompanionAutonomous ||
			st.TeleopActive || st.CmdVel != [3]float64{} || st.YawRateDegS != 0 {
			return false
		}
		speed := math.Hypot(st.Vel[0], st.Vel[1])
		distFromHeld := math.Hypot(st.NED[0]-roverHeld.NED[0], st.NED[1]-roverHeld.NED[1])
		_ = roverBoot
		return speed > 1.5 && distFromHeld > 0.05 && distFromHeld < 6.0
	})

	// 6. Positional MAV_CMD_USER_1 (31010) Fault Lab + Option-B SITL Arm/Disarm parity through control.Service -> mocksitl,
	// while raw wire MAV_CMD_COMPONENT_ARM_DISARM (400) returns an attributable #77 MAV_RESULT_DENIED upstream (bbstack#90).
	peer1, ok := rt.MAVLinkIngest().PeerAddr(1)
	if !ok {
		t.Fatal("missing pinned peer for sysid 1")
	}
	swarmPeer1, ok := swarm.VehicleLocalAddr(1)
	if !ok {
		t.Fatal("missing mocksitl local addr for sysid 1")
	}
	ackMu.Lock()
	acksBefore400 := len(observedAcks)
	ackMu.Unlock()
	gcsSysID := rt.MAVLinkIngest().GCSSysID()
	if err := rt.MAVLinkIngest().SendFrame(mavcodec.Frame{
		Sequence: 10, SystemID: gcsSysID, ComponentID: mavcodec.CompIDMissionPlanner,
		Message: mavcodec.CommandLong{
			TargetSystem: 1, TargetComponent: mavcodec.CompIDAutopilot1,
			Command: mavcodec.MAVCmdComponentArmDisarm,
			Param1:  0,
		},
	}, peer1); err != nil {
		t.Fatalf("SendFrame raw ARM_DISARM(400): %v", err)
	}
	waitForCondition(t, 3*time.Second, "Quadcopter #1 emits attributable #77 COMMAND_ACK MAV_RESULT_DENIED for raw ARM_DISARM(400)", func() bool {
		ackMu.Lock()
		defer ackMu.Unlock()
		for _, rec := range observedAcks[acksBefore400:] {
			if rec.Peer == peer1.String() &&
				rec.SwarmSrc == swarmPeer1.String() &&
				rec.SysID == 1 &&
				rec.Ack.Command == mavcodec.MAVCmdComponentArmDisarm &&
				rec.Ack.Result == mavcodec.MAVResultDenied &&
				rec.Ack.TargetSystem == gcsSysID &&
				rec.Ack.TargetComponent == mavcodec.CompIDMissionPlanner {
				return true
			}
		}
		return false
	})
	if st1, _ := swarm.VehicleState(1); !st1.Armed {
		t.Fatal("denied raw ARM_DISARM(400) mutated armed state")
	}

	submitCommandAndAwaitSettled31010 := func(req control.CommandRequest) string {
		t.Helper()
		status, body := postControl(control.CommandFrontDoorPath, req)
		if status != http.StatusOK {
			t.Fatalf("POST /control/command %+v status=%d body=%s", req, status, string(body))
		}
		var env control.Envelope[control.CommandResult]
		if err := json.Unmarshal(body, &env); err != nil || !env.OK || env.Result == nil {
			t.Fatalf("decode command envelope: err=%v body=%s", err, string(body))
		}
		cmdID := env.Result.CommandID
		waitForCondition(t, 5*time.Second, fmt.Sprintf("command %s (%s) settled", cmdID, req.Action), func() bool {
			triples, ok := queryEntityTriples(ctx, gqlURL, cmdID)
			if !ok {
				return false
			}
			ph := triples[control.PredicateCommandPhase]
			return ph == control.PhaseConfirmed || ph == control.PhaseCommitUnknown
		})
		return cmdID
	}

	submitCommandAndAwaitPhase(control.CommandRequest{
		SysID: 3, Action: control.ActionSITLCrossCurrent, Param1: 2.8, Param2: 0.4,
	}, control.PhaseConfirmed)
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 updates cross-current drift via control.Service ActionSITLCrossCurrent", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && math.Abs(st.CrossCurrentNED[0]-2.8) < 1e-5 && math.Abs(st.CrossCurrentNED[1]-0.4) < 1e-5
	})

	submitCommandAndAwaitSettled31010(control.CommandRequest{
		SysID: 3, Action: control.ActionSITLCompanionBlackout, Param1: 200,
	})
	waitForCondition(t, 3*time.Second, "WS #1 sees failsafe_increment + heartbeat_edge and SurfaceBoat #3 preserves commanded drift", func() bool {
		wsMu.Lock()
		hasEvents := seenEventKinds["failsafe_increment"] > 0 && seenEventKinds["heartbeat_edge"] > 0
		wsMu.Unlock()
		st, ok := swarm.VehicleState(3)
		return hasEvents && ok && st.Armed &&
			math.Abs(st.CrossCurrentNED[0]-2.8) < 1e-5 && math.Abs(st.CrossCurrentNED[1]-0.4) < 1e-5
	})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 recovers companion-teleop after 200ms blackout", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && st.Authority == mavcodec.AuthorityCompanionTeleop
	})

	postRawControl := func(path string, rawJSON string) (int, []byte) {
		t.Helper()
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, strings.NewReader(rawJSON))
		if rErr != nil {
			t.Fatalf("NewRequest %s: %v", path, rErr)
		}
		req.Header.Set("Origin", baseURL)
		req.Header.Set("Content-Type", "application/json")
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil {
			t.Fatalf("POST %s: %v", path, dErr)
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, respBody
	}

	// Raw JSON fractional rounding token (16777216.000000001) on sitl-companion-blackout MUST fail closed (HTTP 400).
	badBlackoutStatus, badBlackoutBody := postRawControl(control.CommandFrontDoorPath, `{"sysid":1,"action":"sitl-companion-blackout","param1":16777216.000000001}`)
	if badBlackoutStatus != http.StatusBadRequest || !strings.Contains(string(badBlackoutBody), "invalid_command_param") {
		t.Fatalf("raw blackout 16777216.000000001 = (%d, %s), want 400 invalid_command_param", badBlackoutStatus, string(badBlackoutBody))
	}
	if st1, _ := swarm.VehicleState(1); st1.FailsafeCount != 0 || st1.Authority != mavcodec.AuthorityCompanionTeleop {
		t.Fatalf("Quadcopter #1 mutated after refused 16777216.000000001 blackout: %+v", st1)
	}

	submitCommandAndAwaitSettled31010(control.CommandRequest{
		SysID: 3, Action: control.ActionSITLCRSFOverride, Param1: 1,
	})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 enters direct-crsf-override via explicit Param1=1 while preserving drift", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && st.Authority == mavcodec.AuthorityDirectCRSFOverride &&
			math.Abs(st.CrossCurrentNED[0]-2.8) < 1e-5 && math.Abs(st.CrossCurrentNED[1]-0.4) < 1e-5
	})
	// Raw JSON underflow token (1e-400) on sitl-crsf-override MUST fail closed (HTTP 400) without releasing P1.
	badCRSFStatus, badCRSFBody := postRawControl(control.CommandFrontDoorPath, `{"sysid":3,"action":"sitl-crsf-override","param1":1e-400}`)
	if badCRSFStatus != http.StatusBadRequest || !strings.Contains(string(badCRSFBody), "invalid_command_param") {
		t.Fatalf("raw CRSF 1e-400 = (%d, %s), want 400 invalid_command_param", badCRSFStatus, string(badCRSFBody))
	}
	if st3, _ := swarm.VehicleState(3); st3.Authority != mavcodec.AuthorityDirectCRSFOverride {
		t.Fatalf("SurfaceBoat #3 left P1 after refused CRSF 1e-400: %+v", st3)
	}
	submitCommandAndAwaitSettled31010(control.CommandRequest{
		SysID: 3, Action: control.ActionSITLCRSFOverride, Param1: 0,
	})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 restores companion-teleop via explicit Param1=0 while preserving drift", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && st.Authority == mavcodec.AuthorityCompanionTeleop &&
			math.Abs(st.CrossCurrentNED[0]-2.8) < 1e-5 && math.Abs(st.CrossCurrentNED[1]-0.4) < 1e-5
	})

	submitCommandAndAwaitSettled31010(control.CommandRequest{SysID: 3, Action: control.ActionDisarm})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 disarms via Option-B MAV_CMD_USER_1 while preserving commanded drift", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && !st.Armed &&
			math.Abs(st.CrossCurrentNED[0]-2.8) < 1e-5 && math.Abs(st.CrossCurrentNED[1]-0.4) < 1e-5
	})
	submitCommandAndAwaitSettled31010(control.CommandRequest{SysID: 3, Action: control.ActionArm})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 re-arms via Option-B MAV_CMD_USER_1 while preserving commanded drift", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && st.Armed &&
			math.Abs(st.CrossCurrentNED[0]-2.8) < 1e-5 && math.Abs(st.CrossCurrentNED[1]-0.4) < 1e-5
	})
}

type drainedUDPAccounting struct {
	TotalSent           uint64
	TotalRead           uint64
	DrainComplete       bool
	DropsDrained        *int64
	OutstandingEstimate int64
}

func computeDrainedUDPDrops(totalSent, totalRead uint64) int64 {
	return int64(totalSent) - int64(totalRead)
}

// waitForDrainedUDPAccounting polls readCount until it catches up to totalSent or maxWait expires.
// When maxWait expires with read < totalSent, DrainComplete is false and DropsDrained is nil so
// slow-to-drain datagrams are reported as an outstanding estimate rather than confirmed drops.
func waitForDrainedUDPAccounting(
	totalSent uint64,
	readCount func() uint64,
	maxWait time.Duration,
	pollInterval time.Duration,
) drainedUDPAccounting {
	if pollInterval <= 0 {
		pollInterval = 10 * time.Millisecond
	}
	deadline := time.Now().Add(maxWait)
	for {
		read := readCount()
		if read >= totalSent {
			drops := computeDrainedUDPDrops(totalSent, read)
			return drainedUDPAccounting{
				TotalSent:           totalSent,
				TotalRead:           read,
				DrainComplete:       true,
				DropsDrained:        &drops,
				OutstandingEstimate: 0,
			}
		}
		if !time.Now().Before(deadline) {
			return drainedUDPAccounting{
				TotalSent:           totalSent,
				TotalRead:           read,
				DrainComplete:       false,
				DropsDrained:        nil,
				OutstandingEstimate: computeDrainedUDPDrops(totalSent, read),
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			continue
		}
		if remaining < pollInterval {
			time.Sleep(remaining)
		} else {
			time.Sleep(pollInterval)
		}
	}
}

func computeKernelUDPDropsDelta(before uint64, beforeOK bool, after uint64, afterOK bool) (*uint64, bool) {
	if !beforeOK || !afterOK || after < before {
		return nil, false
	}
	delta := after - before
	return &delta, true
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestSoakAccountingBoundaryAndAvailabilityHelpers(t *testing.T) {
	// Signed UDP diff must NOT clip negative differences (e.g. unsynchronized in-flight packets) to zero.
	if got := computeDrainedUDPDrops(100, 105); got != -5 {
		t.Fatalf("computeDrainedUDPDrops(100, 105) = %d, want -5 (no zero-clipping)", got)
	}
	if got := computeDrainedUDPDrops(100, 97); got != 3 {
		t.Fatalf("computeDrainedUDPDrops(100, 97) = %d, want 3", got)
	}
	if got := computeDrainedUDPDrops(100, 100); got != 0 {
		t.Fatalf("computeDrainedUDPDrops(100, 100) = %d, want 0", got)
	}

	// Drained accounting completes with exact signed drops when read catches up before maxWait.
	var caughtUp atomic.Uint64
	caughtUp.Store(95)
	go func() {
		time.Sleep(25 * time.Millisecond)
		caughtUp.Store(100)
	}()
	doneAcc := waitForDrainedUDPAccounting(100, caughtUp.Load, 200*time.Millisecond, 5*time.Millisecond)
	if !doneAcc.DrainComplete || doneAcc.DropsDrained == nil || *doneAcc.DropsDrained != 0 || doneAcc.OutstandingEstimate != 0 {
		t.Fatalf("caught-up drain = %+v, want DrainComplete=true DropsDrained=0 OutstandingEstimate=0", doneAcc)
	}

	// Negative signed delta is preserved when read > totalSent at a complete boundary.
	overAcc := waitForDrainedUDPAccounting(100, func() uint64 { return 105 }, 50*time.Millisecond, 5*time.Millisecond)
	if !overAcc.DrainComplete || overAcc.DropsDrained == nil || *overAcc.DropsDrained != -5 || overAcc.OutstandingEstimate != 0 {
		t.Fatalf("over-read drain = %+v, want DrainComplete=true DropsDrained=-5 OutstandingEstimate=0", overAcc)
	}

	// Delayed reader that finishes AFTER maxWait expires MUST report DrainComplete=false and
	// DropsDrained=nil (unavailable), exposing the un-drained remainder only as OutstandingEstimate.
	var delayed atomic.Uint64
	delayed.Store(97)
	delayedDone := make(chan struct{})
	go func() {
		defer close(delayedDone)
		time.Sleep(120 * time.Millisecond)
		delayed.Store(100)
	}()
	incompleteAcc := waitForDrainedUDPAccounting(100, delayed.Load, 40*time.Millisecond, 5*time.Millisecond)
	if incompleteAcc.DrainComplete {
		t.Fatalf("incomplete drain reported DrainComplete=true: %+v", incompleteAcc)
	}
	if incompleteAcc.DropsDrained != nil {
		t.Fatalf("incomplete drain reported non-nil DropsDrained=%d (must not mislabel slow drain as drop)", *incompleteAcc.DropsDrained)
	}
	if incompleteAcc.OutstandingEstimate != 3 {
		t.Fatalf("incomplete drain OutstandingEstimate = %d, want 3", incompleteAcc.OutstandingEstimate)
	}
	<-delayedDone
	if delayed.Load() != 100 {
		t.Fatalf("delayed reader sanity check = %d, want 100", delayed.Load())
	}

	// Unavailable kernel UDP drop samples MUST return (nil, false), never 0.
	if d, ok := computeKernelUDPDropsDelta(0, false, 0, true); ok || d != nil {
		t.Fatalf("before unavailable: got (%v, %v), want (nil, false)", d, ok)
	}
	if d, ok := computeKernelUDPDropsDelta(10, true, 0, false); ok || d != nil {
		t.Fatalf("after unavailable: got (%v, %v), want (nil, false)", d, ok)
	}
	if d, ok := computeKernelUDPDropsDelta(10, true, 12, true); !ok || d == nil || *d != 2 {
		t.Fatalf("both available: got (%v, %v), want (2, true)", d, ok)
	}
}

type boundedEntityBucket interface {
	Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error)
	Keys(ctx context.Context, opts ...jetstream.WatchOpt) ([]string, error)
	Status(ctx context.Context) (jetstream.KeyValueStatus, error)
}

// verifyBoundedEntityStates validates single-revision (History: 1) ENTITY_STATES boundedness
// without relying on a single racy Keys(ctx) snapshot to return all len(expectedIDs) subjects
// under 100 Put/s churn:
//   - nats.go KeyValue.Keys(ctx) opens an ephemeral ordered WatchAll(IgnoreDeletes, MetaOnly)
//     consumer and stops when received >= initPending || delta == 0 (jetstream/kv.go:1326); a
//     concurrent Put on an already-delivered subject under History: 1 compaction delivers that
//     subject twice, hitting initPending after len(expectedIDs)-1 distinct keys before
//     slices.Compact deduplicates the slice.
//   - nats-server fileStore.StoreMsg increments fs.state.Msgs before briefly releasing fs.mu in
//     firstSeqForSubj prior to removeMsgViaLimits (nats-server/v2/server/filestore.go:5437-5459,5908),
//     so Status(ctx) can momentarily sample Values() == len(expectedIDs)+1 mid-Put; bounded
//     re-reads distinguish a transient in-flight overwrite from an actual History or key leak.
func verifyBoundedEntityStates(
	ctx context.Context,
	bucket boundedEntityBucket,
	expectedIDs []string,
) (int, jetstream.KeyValueStatus, error) {
	if len(expectedIDs) == 0 {
		return 0, nil, errors.New("ENTITY_STATES expectedIDs must not be empty")
	}
	expectedSet := make(map[string]struct{}, len(expectedIDs))
	for _, id := range expectedIDs {
		if _, dup := expectedSet[id]; dup {
			return 0, nil, fmt.Errorf("ENTITY_STATES duplicate expected entity ID %q", id)
		}
		expectedSet[id] = struct{}{}
	}
	wantCount := len(expectedIDs)

	const (
		maxStatusCompactionPolls = 10
		statusCompactionPollWait = 5 * time.Millisecond
	)
	st, err := bucket.Status(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("ENTITY_STATES Status: %w", err)
	}
	if st.History() != 1 {
		return 0, nil, fmt.Errorf("ENTITY_STATES History = %d, want 1", st.History())
	}
	for poll := 0; st.Values() > uint64(wantCount) && poll < maxStatusCompactionPolls; poll++ {
		select {
		case <-ctx.Done():
			return 0, nil, fmt.Errorf("ENTITY_STATES Status settle: %w", ctx.Err())
		case <-time.After(statusCompactionPollWait):
		}
		st, err = bucket.Status(ctx)
		if err != nil {
			return 0, nil, fmt.Errorf("ENTITY_STATES Status: %w", err)
		}
		if st.History() != 1 {
			return 0, nil, fmt.Errorf("ENTITY_STATES History = %d, want 1", st.History())
		}
	}
	if st.Values() == 0 || st.Values() > uint64(wantCount) {
		return 0, nil, fmt.Errorf("ENTITY_STATES Values = %d, want 1..%d", st.Values(), wantCount)
	}

	verifiedCount := 0
	for _, id := range expectedIDs {
		entry, gErr := bucket.Get(ctx, id)
		if gErr != nil {
			return 0, nil, fmt.Errorf("ENTITY_STATES Get(%q): %w", id, gErr)
		}
		if entry == nil || len(entry.Value()) == 0 {
			return 0, nil, fmt.Errorf("ENTITY_STATES Get(%q) returned empty value", id)
		}
		verifiedCount++
	}

	keys, err := bucket.Keys(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("ENTITY_STATES Keys: %w", err)
	}
	if len(keys) == 0 || len(keys) > wantCount {
		return 0, nil, fmt.Errorf("ENTITY_STATES key count = %d, want 1..%d", len(keys), wantCount)
	}
	for _, k := range keys {
		if _, ok := expectedSet[k]; !ok {
			return 0, nil, fmt.Errorf("ENTITY_STATES unexpected key %q (returned %d keys, expected %d)", k, len(keys), wantCount)
		}
	}

	return verifiedCount, st, nil
}

type fakeBoundedKVEntry struct {
	jetstream.KeyValueEntry
	key string
	val []byte
}

func (e fakeBoundedKVEntry) Key() string   { return e.key }
func (e fakeBoundedKVEntry) Value() []byte { return e.val }

type fakeBoundedKVStatus struct {
	jetstream.KeyValueStatus
	history int64
	values  uint64
	bytes   uint64
}

func (s fakeBoundedKVStatus) History() int64 { return s.history }
func (s fakeBoundedKVStatus) Values() uint64 { return s.values }
func (s fakeBoundedKVStatus) Bytes() uint64  { return s.bytes }

type fakeBoundedEntityBucket struct {
	entries    map[string][]byte
	keys       []string
	keysErr    error
	statuses   []fakeBoundedKVStatus
	statusErr  error
	statusCall int
}

func (b *fakeBoundedEntityBucket) Get(_ context.Context, key string) (jetstream.KeyValueEntry, error) {
	val, ok := b.entries[key]
	if !ok {
		return nil, jetstream.ErrKeyNotFound
	}
	return fakeBoundedKVEntry{key: key, val: val}, nil
}

func (b *fakeBoundedEntityBucket) Keys(_ context.Context, _ ...jetstream.WatchOpt) ([]string, error) {
	if b.keysErr != nil {
		return nil, b.keysErr
	}
	return b.keys, nil
}

func (b *fakeBoundedEntityBucket) Status(_ context.Context) (jetstream.KeyValueStatus, error) {
	b.statusCall++
	if b.statusErr != nil {
		return nil, b.statusErr
	}
	idx := b.statusCall - 1
	if idx >= len(b.statuses) {
		idx = len(b.statuses) - 1
	}
	return b.statuses[idx], nil
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
func TestVerifyBoundedEntityStatesCompactionAndBounds(t *testing.T) {
	ctx := context.Background()
	expectedIDs := []string{
		"c360.ops.uxs.mavlink.vehicle.001",
		"c360.ops.uxs.mavlink.vehicle.002",
		"c360.ops.uxs.mavlink.vehicle.003",
		"c360.ops.uxs.mavlink.vehicle.004",
		"c360.ops.uxs.mavlink.vehicle.005",
		"c360.ops.uxs.mavlink.vehicle.006",
		"c360.ops.uxs.mavlink.vehicle.007",
		"c360.ops.uxs.mavlink.vehicle.008",
		"c360.ops.uxs.mavlink.vehicle.009",
		"c360.ops.uxs.mavlink.vehicle.010",
		"c360.ops.uxs.mavlink.vehicle.011",
		"c360.ops.uxs.mavlink.vehicle.012",
		"c360.ops.uxs.mavlink.vehicle.013",
		"c360.ops.uxs.mavlink.vehicle.014",
		"c360.ops.uxs.mavlink.vehicle.015",
		"c360.ops.uxs.mavlink.vehicle.016",
		"c360.ops.uxs.mavlink.vehicle.017",
		"c360.ops.uxs.mavlink.vehicle.018",
		"c360.ops.uxs.mavlink.vehicle.019",
		"c360.ops.uxs.mavlink.vehicle.020",
	}
	makeEntries := func() map[string][]byte {
		m := make(map[string][]byte, len(expectedIDs))
		for _, id := range expectedIDs {
			m[id] = []byte(`{"id":"` + id + `"}`)
		}
		return m
	}

	// 1. Partial 19-of-20 Keys(ctx) compaction snapshot passes when all 20 resolve via Get(ctx, id)
	// and Status reports History == 1, Values <= 20.
	partialBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keys:     append([]string(nil), expectedIDs[:19]...),
		statuses: []fakeBoundedKVStatus{{history: 1, values: 20, bytes: 108856}},
	}
	gotCount, gotStatus, err := verifyBoundedEntityStates(ctx, partialBucket, expectedIDs)
	if err != nil {
		t.Fatalf("19-of-20 compaction snapshot failed unexpectedly: %v", err)
	}
	if gotCount != 20 || gotStatus.Values() != 20 || gotStatus.History() != 1 || partialBucket.statusCall != 1 {
		t.Fatalf("19-of-20 snapshot = (count=%d, values=%d, history=%d, statusCalls=%d), want (20, 20, 1, 1)",
			gotCount, gotStatus.Values(), gotStatus.History(), partialBucket.statusCall)
	}

	// 2. Transient mid-Put fileStore Values() == 21 settling to 20 passes on re-read.
	transientBucket := &fakeBoundedEntityBucket{
		entries: makeEntries(),
		keys:    append([]string(nil), expectedIDs...),
		statuses: []fakeBoundedKVStatus{
			{history: 1, values: 21, bytes: 114000},
			{history: 1, values: 20, bytes: 108856},
		},
	}
	gotCount, gotStatus, err = verifyBoundedEntityStates(ctx, transientBucket, expectedIDs)
	if err != nil {
		t.Fatalf("transient Values=21->20 failed unexpectedly: %v", err)
	}
	if gotCount != 20 || gotStatus.Values() != 20 || transientBucket.statusCall != 2 {
		t.Fatalf("transient settle = (count=%d, values=%d, statusCalls=%d), want (20, 20, 2)",
			gotCount, gotStatus.Values(), transientBucket.statusCall)
	}

	// 3. Persistent Values() > 20 fails closed after settle polls.
	overValuesBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keys:     append([]string(nil), expectedIDs...),
		statuses: []fakeBoundedKVStatus{{history: 1, values: 21, bytes: 114000}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, overValuesBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), "Values = 21, want 1..20") {
		t.Fatalf("persistent Values=21 err = %v, want Values = 21, want 1..20", err)
	}

	// 4. Values() == 0 fails closed immediately without polling.
	zeroValuesBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keys:     append([]string(nil), expectedIDs...),
		statuses: []fakeBoundedKVStatus{{history: 1, values: 0}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, zeroValuesBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), "Values = 0, want 1..20") || zeroValuesBucket.statusCall != 1 {
		t.Fatalf("Values=0 err = %v (statusCalls=%d), want Values = 0, want 1..20 (statusCalls=1)", err, zeroValuesBucket.statusCall)
	}

	// 5. History != 1 fails closed immediately without polling.
	badHistoryBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keys:     append([]string(nil), expectedIDs...),
		statuses: []fakeBoundedKVStatus{{history: 2, values: 21}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, badHistoryBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), "History = 2, want 1") || badHistoryBucket.statusCall != 1 {
		t.Fatalf("History=2 err = %v (statusCalls=%d), want History = 2, want 1 (statusCalls=1)", err, badHistoryBucket.statusCall)
	}

	// 6. Missing expected vehicle key in Get(ctx, id) fails closed even if Values <= 20 and Keys has 19 valid keys.
	missingEntries := makeEntries()
	delete(missingEntries, "c360.ops.uxs.mavlink.vehicle.014")
	missingKeyBucket := &fakeBoundedEntityBucket{
		entries:  missingEntries,
		keys:     append([]string(nil), expectedIDs[:13]...),
		statuses: []fakeBoundedKVStatus{{history: 1, values: 19}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, missingKeyBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), `"c360.ops.uxs.mavlink.vehicle.014"`) {
		t.Fatalf("missing vehicle.014 err = %v, want missing vehicle.014 failure", err)
	}

	// 7. Empty payload returned by Get(ctx, id) fails closed.
	emptyValEntries := makeEntries()
	emptyValEntries["c360.ops.uxs.mavlink.vehicle.007"] = nil
	emptyValBucket := &fakeBoundedEntityBucket{
		entries:  emptyValEntries,
		keys:     append([]string(nil), expectedIDs...),
		statuses: []fakeBoundedKVStatus{{history: 1, values: 20}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, emptyValBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), `Get("c360.ops.uxs.mavlink.vehicle.007") returned empty value`) {
		t.Fatalf("empty value err = %v, want empty value failure", err)
	}

	// 8. Unexpected key in Keys(ctx) fails closed even when len(keys) == 20 == len(expectedIDs).
	rogueKeys := append([]string(nil), expectedIDs[:19]...)
	rogueKeys = append(rogueKeys, "c360.ops.uxs.mavlink.vehicle.099")
	rogueKeyBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keys:     rogueKeys,
		statuses: []fakeBoundedKVStatus{{history: 1, values: 20}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, rogueKeyBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), `unexpected key "c360.ops.uxs.mavlink.vehicle.099"`) {
		t.Fatalf("rogue key err = %v, want unexpected key vehicle.099 failure", err)
	}

	// 9. Empty or over-limit Keys(ctx) slice and Status/Keys errors fail closed.
	emptyKeysBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keys:     []string{},
		statuses: []fakeBoundedKVStatus{{history: 1, values: 20}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, emptyKeysBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), "key count = 0, want 1..20") {
		t.Fatalf("empty keys err = %v, want key count = 0, want 1..20", err)
	}
	overKeysBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keys:     append(append([]string(nil), expectedIDs...), expectedIDs[0]),
		statuses: []fakeBoundedKVStatus{{history: 1, values: 20}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, overKeysBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), "key count = 21, want 1..20") {
		t.Fatalf("over keys err = %v, want key count = 21, want 1..20", err)
	}
	statusErrBucket := &fakeBoundedEntityBucket{statusErr: errors.New("status boom")}
	if _, _, err := verifyBoundedEntityStates(ctx, statusErrBucket, expectedIDs); err == nil || !strings.Contains(err.Error(), "status boom") {
		t.Fatalf("status error err = %v, want status boom", err)
	}
	keysErrBucket := &fakeBoundedEntityBucket{
		entries:  makeEntries(),
		keysErr:  jetstream.ErrNoKeysFound,
		statuses: []fakeBoundedKVStatus{{history: 1, values: 20}},
	}
	if _, _, err := verifyBoundedEntityStates(ctx, keysErrBucket, expectedIDs); err == nil || !errors.Is(err, jetstream.ErrNoKeysFound) {
		t.Fatalf("keys error err = %v, want ErrNoKeysFound", err)
	}
	if _, _, err := verifyBoundedEntityStates(ctx, partialBucket, nil); err == nil || !strings.Contains(err.Error(), "must not be empty") {
		t.Fatalf("empty expectedIDs err = %v, want must not be empty", err)
	}
	if _, _, err := verifyBoundedEntityStates(ctx, partialBucket, []string{"v1", "v1"}); err == nil || !strings.Contains(err.Error(), `duplicate expected entity ID "v1"`) {
		t.Fatalf("duplicate expectedIDs err = %v, want duplicate failure", err)
	}
}

type soakReport struct {
	RecordedAtUTC                  string   `json:"recorded_at_utc"`
	GOOS                           string   `json:"goos"`
	GOARCH                         string   `json:"goarch"`
	NumCPU                         int      `json:"num_cpu"`
	Vehicles                       int      `json:"vehicles"`
	KinematicsHz                   float64  `json:"kinematics_hz"`
	SoakDurationSec                float64  `json:"soak_duration_sec"`
	Phase1DurationSec              float64  `json:"phase1_1hz_sec"`
	Phase2DurationSec              float64  `json:"phase2_5hz_sec"`
	TotalSentDatagramsDrained      uint64   `json:"total_sent_datagrams_drained"`
	TotalReadDatagramsDrained      uint64   `json:"total_read_datagrams_drained"`
	DrainComplete                  bool     `json:"drain_complete"`
	LoopbackUDPDropsDrained        *int64   `json:"loopback_udp_drops_drained"`
	LoopbackUDPOutstandingEstimate int64    `json:"loopback_udp_outstanding_estimate"`
	WindowAcceptedFrames           uint64   `json:"window_accepted_frames"`
	WindowDecodeErrors             uint64   `json:"window_decode_errors"`
	KernelUDPDropsAvailable        bool     `json:"kernel_udp_drops_available"`
	KernelUDPDropsDelta            *uint64  `json:"kernel_udp_drops_delta"`
	KernelUDPDropsSource           string   `json:"kernel_udp_drops_source"`
	Lane1PublishedTotal            uint64   `json:"lane1_published_total"`
	Lane1PublishErrors             uint64   `json:"lane1_publish_errors"`
	Lane1MsgsPerSecTotal           float64  `json:"lane1_msgs_per_sec_total"`
	Lane1MsgsPerSecPerVehAvg       float64  `json:"lane1_msgs_per_sec_per_vehicle_avg"`
	Lane1MsgsPerSecPerVehMin       float64  `json:"lane1_msgs_per_sec_per_vehicle_min"`
	Lane1MsgsPerSecPerVehMax       float64  `json:"lane1_msgs_per_sec_per_vehicle_max"`
	ReadLoopBusyMs                 float64  `json:"read_loop_busy_ms"`
	ReadLoopOccupancyPct           float64  `json:"read_loop_occupancy_pct"`
	ProcessCPUAvailable            bool     `json:"process_cpu_available"`
	ProcessCPUPct                  *float64 `json:"process_cpu_pct"`
	WS1FramesTotal                 uint64   `json:"ws1_frames_total"`
	WS1BytesTotal                  uint64   `json:"ws1_bytes_total"`
	WS1BytesPerSec                 float64  `json:"ws1_bytes_per_sec"`
	WS1Disconnects                 uint64   `json:"ws1_disconnects"`
	WS2FramesTotal                 uint64   `json:"ws2_frames_total"`
	WS2BytesTotal                  uint64   `json:"ws2_bytes_total"`
	WS2BytesPerSec                 float64  `json:"ws2_bytes_per_sec"`
	WS2Disconnects                 uint64   `json:"ws2_disconnects"`
	EntityStatesKeys               int      `json:"entity_states_keys"`
	EntityStatesValues             uint64   `json:"entity_states_values"`
	EntityStatesBytes              uint64   `json:"entity_states_bytes"`
	EntityStatesHistory            int64    `json:"entity_states_history"`
	PredicateIndexKeys             int      `json:"predicate_index_keys"`
	PredicateIndexRewrites         int      `json:"predicate_index_rewrites"`
	GraphIndexPredicatePutsPre     uint64   `json:"graph_index_predicate_puts_pre"`
	GraphIndexPredicatePutsEnd     uint64   `json:"graph_index_predicate_puts_end"`
	GraphIndexUnchangedEnd         uint64   `json:"graph_index_unchanged_end"`
}

// spec: host-runtime / Synthetic 0xB1 MAVLink v2 swarm generator and SKG/WebSocket soak qualification
// spec: mavlink-ingest / Runtime SKG snapshot rate dial and Lane 1 ingest observability
func TestSwarm20VehicleThroughputAndSoakQualification(t *testing.T) {
	soakDuration := 5 * time.Second
	if raw := strings.TrimSpace(os.Getenv("BBOPS_SOAK_DURATION")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed < 2*time.Second {
			t.Fatalf("invalid BBOPS_SOAK_DURATION %q (want Go duration >= 2s): %v", raw, err)
		}
		soakDuration = parsed
	}
	const (
		vehicleCount = 20
		kinematicsHz = 20.0
	)

	ctx, cancel := context.WithTimeout(context.Background(), soakDuration+45*time.Second)
	defer cancel()

	metricsPorts, err := host.AllocateLoopbackPorts(1)
	if err != nil {
		t.Fatalf("AllocateLoopbackPorts(metrics): %v", err)
	}
	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Logger:  slog.New(slog.DiscardHandler),
		Overrides: host.PortOverrides{
			MetricsPort: metricsPorts[0],
		},
		Version: "test-m3.2-soak",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	})
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	endpoints := rt.Endpoints()
	metricsURL := fmt.Sprintf("http://127.0.0.1:%d/metrics", endpoints.MetricsPort)

	// Capture kernel UDP counter before any vehicle sends so the drained run covers the full life of swarm.
	beforeKernelDrops, beforeKernelOK, kernelDropSrc := readKernelUDPRcvbufErrors()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:            endpoints.MAVLinkUDPAddr,
		Vehicles:              vehicleCount,
		KinematicsHz:          kinematicsHz,
		HeartbeatHz:           1.0,
		EmitInitialStatusText: false,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start(20): %v", err)
	}
	defer func() { _ = swarm.Stop(context.Background()) }()

	platform := rt.Platform()
	entityIDs := make([]string, vehicleCount)
	for i := 0; i < vehicleCount; i++ {
		sysid := uint8(i + 1)
		ap, ok := swarm.VehicleLocalAddr(sysid)
		if !ok {
			t.Fatalf("VehicleLocalAddr(%d) unavailable", sysid)
		}
		id, idErr := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, ap, sysid)
		if idErr != nil {
			t.Fatalf("VehicleEntityIDForEndpoint(%d): %v", sysid, idErr)
		}
		entityIDs[i] = id
	}

	entityBucket, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketEntityStates)
	if err != nil {
		t.Fatalf("lookup ENTITY_STATES: %v", err)
	}
	predBucket, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketPredicateIndex)
	if err != nil {
		t.Fatalf("lookup PREDICATE_INDEX: %v", err)
	}

	expectedPreds := append(uxsvocab.SnapshotPredicates(), vocabulary.EntityIndexingProfile)
	initialPredRevs := make(map[string]uint64, vehicleCount*len(expectedPreds))

	waitForCondition(t, 15*time.Second, "all 20 vehicles materialized in ENTITY_STATES and PREDICATE_INDEX", func() bool {
		for _, id := range entityIDs {
			if _, gErr := entityBucket.Get(ctx, id); gErr != nil {
				return false
			}
			for _, pred := range expectedPreds {
				key := pred + "." + id
				entry, pErr := predBucket.Get(ctx, key)
				if pErr != nil || entry.Revision() == 0 {
					return false
				}
				initialPredRevs[key] = entry.Revision()
			}
		}
		return true
	})

	predPutsPre := scrapePrometheusCounter(t, ctx, metricsURL, `semengine_graph_index_reconcile_operations_total{index_type="predicate",operation="put",result="success"}`)

	parsedBase, err := url.Parse(endpoints.HTTPBaseURL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	wsBase := "ws://" + parsedBase.Host
	sameOriginHdr := http.Header{"Origin": []string{endpoints.HTTPBaseURL}}

	ws1, _, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/telemetry", sameOriginHdr) //nolint:bodyclose
	if err != nil {
		t.Fatalf("dial /ws/telemetry: %v", err)
	}
	ws2, _, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/graph", sameOriginHdr) //nolint:bodyclose
	if err != nil {
		_ = ws1.Close()
		t.Fatalf("dial /ws/graph: %v", err)
	}

	var (
		ws1Frames, ws1Bytes, ws1Disconnects atomic.Uint64
		ws2Frames, ws2Bytes, ws2Disconnects atomic.Uint64
		closingWS                           atomic.Bool
		wsErrMu                             sync.Mutex
		wsErrs                              []string
		wsWg                                sync.WaitGroup
	)
	recordWSErr := func(name string, err error) {
		wsErrMu.Lock()
		wsErrs = append(wsErrs, fmt.Sprintf("%s: %v", name, err))
		wsErrMu.Unlock()
	}
	wsWg.Add(2)
	go func() {
		defer wsWg.Done()
		for {
			_, payload, rErr := ws1.ReadMessage()
			if rErr != nil {
				if !closingWS.Load() {
					ws1Disconnects.Add(1)
					recordWSErr("ws1", rErr)
				}
				return
			}
			ws1Frames.Add(1)
			ws1Bytes.Add(uint64(len(payload)))
		}
	}()
	go func() {
		defer wsWg.Done()
		for {
			_, payload, rErr := ws2.ReadMessage()
			if rErr != nil {
				if !closingWS.Load() {
					ws2Disconnects.Add(1)
					recordWSErr("ws2", rErr)
				}
				return
			}
			ws2Frames.Add(1)
			ws2Bytes.Add(uint64(len(payload)))
		}
	}()
	defer func() {
		closingWS.Store(true)
		_ = ws1.Close()
		_ = ws2.Close()
		wsWg.Wait()
	}()

	startTime := time.Now()
	beforeIngest := rt.MAVLinkIngest().Stats()
	beforeCPU, beforeCPUOK := readProcessCPUTime()
	ws1FramesStart, ws1BytesStart := ws1Frames.Load(), ws1Bytes.Load()
	ws2FramesStart, ws2BytesStart := ws2Frames.Load(), ws2Bytes.Load()

	phase1Dur := soakDuration / 2
	phase2Dur := soakDuration - phase1Dur

	checkBoundedEntities := func(phase string) (int, jetstream.KeyValueStatus) {
		t.Helper()
		verifiedCount, st, bErr := verifyBoundedEntityStates(ctx, entityBucket, entityIDs)
		if bErr != nil {
			t.Fatalf("%s: %v", phase, bErr)
		}
		return verifiedCount, st
	}

	phase1Start := time.Now()
	sampleTicker := time.NewTicker(time.Second)
	defer sampleTicker.Stop()
	phase1Timer := time.NewTimer(phase1Dur)
	for done := false; !done; {
		select {
		case <-ctx.Done():
			phase1Timer.Stop()
			t.Fatalf("context canceled during phase 1: %v", ctx.Err())
		case <-sampleTicker.C:
			_, _ = checkBoundedEntities("phase1-1hz")
		case <-phase1Timer.C:
			done = true
		}
	}
	actualPhase1 := time.Since(phase1Start)
	_, _ = checkBoundedEntities("phase1-end")

	if err := rt.MAVLinkIngest().SetSKGHz(5.0); err != nil {
		t.Fatalf("SetSKGHz(5.0): %v", err)
	}

	phase2Start := time.Now()
	phase2Timer := time.NewTimer(phase2Dur)
	for done := false; !done; {
		select {
		case <-ctx.Done():
			phase2Timer.Stop()
			t.Fatalf("context canceled during phase 2: %v", ctx.Err())
		case <-sampleTicker.C:
			_, _ = checkBoundedEntities("phase2-5hz")
		case <-phase2Timer.C:
			done = true
		}
	}
	actualPhase2 := time.Since(phase2Start)

	// Capture rate-window counters right at window end before closing sockets/stopping swarm.
	elapsed := time.Since(startTime)
	afterIngest := rt.MAVLinkIngest().Stats()
	afterCPU, afterCPUOK := readProcessCPUTime()
	ws1FramesDelta := ws1Frames.Load() - ws1FramesStart
	ws1BytesDelta := ws1Bytes.Load() - ws1BytesStart
	ws2FramesDelta := ws2Frames.Load() - ws2FramesStart
	ws2BytesDelta := ws2Bytes.Load() - ws2BytesStart
	ws1Disc := ws1Disconnects.Load()
	ws2Disc := ws2Disconnects.Load()

	closingWS.Store(true)
	_ = ws1.Close()
	_ = ws2.Close()
	wsWg.Wait()

	// Stop swarm and drain in-flight loopback UDP packets so sent vs read comparison uses a drained boundary.
	if err := swarm.Stop(ctx); err != nil {
		t.Fatalf("swarm.Stop: %v", err)
	}
	drainAcc := waitForDrainedUDPAccounting(
		swarm.Stats().SentDatagrams,
		func() uint64 { return rt.MAVLinkIngest().Stats().UDPDatagramsRead },
		500*time.Millisecond,
		10*time.Millisecond,
	)
	afterKernelDrops, afterKernelOK, afterKernelSrc := readKernelUDPRcvbufErrors()
	if !beforeKernelOK {
		afterKernelSrc = kernelDropSrc
	}
	kernelDelta, kernelAvail := computeKernelUDPDropsDelta(beforeKernelDrops, beforeKernelOK, afterKernelDrops, afterKernelOK)

	finalKeyCount, finalStatus := checkBoundedEntities("final")

	rewrites := 0
	for key, wantRev := range initialPredRevs {
		entry, pErr := predBucket.Get(ctx, key)
		if pErr != nil {
			t.Fatalf("PREDICATE_INDEX missing %s after soak: %v", key, pErr)
		}
		if entry.Revision() != wantRev {
			rewrites++
		}
	}
	predPutsEnd := scrapePrometheusCounter(t, ctx, metricsURL, `semengine_graph_index_reconcile_operations_total{index_type="predicate",operation="put",result="success"}`)
	unchangedEnd := scrapePrometheusCounter(t, ctx, metricsURL, `semengine_graph_index_reindex_events_total{result="unchanged"}`)

	elapsedSec := elapsed.Seconds()
	lane1Delta := afterIngest.Lane1FramesPublished - beforeIngest.Lane1FramesPublished
	minPerVeh, maxPerVeh := math.MaxFloat64, 0.0
	for sysid := uint8(1); sysid <= vehicleCount; sysid++ {
		d := afterIngest.Lane1FramesPublishedBySysID[sysid] - beforeIngest.Lane1FramesPublishedBySysID[sysid]
		rate := float64(d) / elapsedSec
		if rate < minPerVeh {
			minPerVeh = rate
		}
		if rate > maxPerVeh {
			maxPerVeh = rate
		}
	}
	if minPerVeh == math.MaxFloat64 {
		minPerVeh = 0
	}
	readLoopBusyNs := afterIngest.ReadLoopBusyNs - beforeIngest.ReadLoopBusyNs
	readLoopOccPct := 100.0 * float64(readLoopBusyNs) / float64(elapsed.Nanoseconds())

	var procCPUPct *float64
	procCPUAvail := beforeCPUOK && afterCPUOK && afterCPU >= beforeCPU
	if procCPUAvail {
		pct := 100.0 * float64(afterCPU-beforeCPU) / float64(elapsed.Nanoseconds())
		procCPUPct = &pct
	}

	report := soakReport{
		RecordedAtUTC:                  time.Now().UTC().Format(time.RFC3339),
		GOOS:                           runtime.GOOS,
		GOARCH:                         runtime.GOARCH,
		NumCPU:                         runtime.NumCPU(),
		Vehicles:                       vehicleCount,
		KinematicsHz:                   kinematicsHz,
		SoakDurationSec:                elapsedSec,
		Phase1DurationSec:              actualPhase1.Seconds(),
		Phase2DurationSec:              actualPhase2.Seconds(),
		TotalSentDatagramsDrained:      drainAcc.TotalSent,
		TotalReadDatagramsDrained:      drainAcc.TotalRead,
		DrainComplete:                  drainAcc.DrainComplete,
		LoopbackUDPDropsDrained:        drainAcc.DropsDrained,
		LoopbackUDPOutstandingEstimate: drainAcc.OutstandingEstimate,
		WindowAcceptedFrames:           afterIngest.AcceptedFrames - beforeIngest.AcceptedFrames,
		WindowDecodeErrors:             afterIngest.DecodeErrors - beforeIngest.DecodeErrors,
		KernelUDPDropsAvailable:        kernelAvail,
		KernelUDPDropsDelta:            kernelDelta,
		KernelUDPDropsSource:           afterKernelSrc,
		Lane1PublishedTotal:            lane1Delta,
		Lane1PublishErrors:             afterIngest.Lane1PublishErrors - beforeIngest.Lane1PublishErrors,
		Lane1MsgsPerSecTotal:           float64(lane1Delta) / elapsedSec,
		Lane1MsgsPerSecPerVehAvg:       float64(lane1Delta) / elapsedSec / float64(vehicleCount),
		Lane1MsgsPerSecPerVehMin:       minPerVeh,
		Lane1MsgsPerSecPerVehMax:       maxPerVeh,
		ReadLoopBusyMs:                 float64(readLoopBusyNs) / 1e6,
		ReadLoopOccupancyPct:           readLoopOccPct,
		ProcessCPUAvailable:            procCPUAvail,
		ProcessCPUPct:                  procCPUPct,
		WS1FramesTotal:                 ws1FramesDelta,
		WS1BytesTotal:                  ws1BytesDelta,
		WS1BytesPerSec:                 float64(ws1BytesDelta) / elapsedSec,
		WS1Disconnects:                 ws1Disc,
		WS2FramesTotal:                 ws2FramesDelta,
		WS2BytesTotal:                  ws2BytesDelta,
		WS2BytesPerSec:                 float64(ws2BytesDelta) / elapsedSec,
		WS2Disconnects:                 ws2Disc,
		EntityStatesKeys:               finalKeyCount,
		EntityStatesValues:             finalStatus.Values(),
		EntityStatesBytes:              finalStatus.Bytes(),
		EntityStatesHistory:            finalStatus.History(),
		PredicateIndexKeys:             len(initialPredRevs),
		PredicateIndexRewrites:         rewrites,
		GraphIndexPredicatePutsPre:     predPutsPre,
		GraphIndexPredicatePutsEnd:     predPutsEnd,
		GraphIndexUnchangedEnd:         unchangedEnd,
	}

	reportJSON, _ := json.MarshalIndent(report, "", "  ")
	t.Logf("SOAK_REPORT:\n%s", string(reportJSON))

	if outPath := strings.TrimSpace(os.Getenv("BBOPS_SOAK_REPORT_PATH")); outPath != "" {
		if wErr := os.WriteFile(outPath, append(reportJSON, '\n'), 0o600); wErr != nil {
			t.Fatalf("write BBOPS_SOAK_REPORT_PATH %q: %v", outPath, wErr)
		}
	}

	if ws1Disc > 0 || ws2Disc > 0 {
		t.Fatalf("passive WebSocket disconnects observed (ws1=%d, ws2=%d): %v", ws1Disc, ws2Disc, wsErrs)
	}
	if ws1FramesDelta == 0 || ws2FramesDelta == 0 {
		t.Fatalf("expected active WS #1 and WS #2 traffic during soak, got ws1=%d ws2=%d", ws1FramesDelta, ws2FramesDelta)
	}
	if rewrites != 0 {
		t.Fatalf("PREDICATE_INDEX had %d steady-state rewrites across %d keys, want 0", rewrites, len(initialPredRevs))
	}
	if predPutsEnd != predPutsPre {
		t.Fatalf("graph-index predicate put counter advanced %d -> %d after initial creation, want 0 extra puts", predPutsPre, predPutsEnd)
	}
	if unchangedEnd == 0 {
		t.Fatal("expected graph-index unchanged reindex counter > 0 across 1 Hz -> 5 Hz soak")
	}
}

func queryEntityTriples(ctx context.Context, gqlURL, entityID string) (map[string]any, bool) {
	reqBody, err := json.Marshal(map[string]any{
		"query":     `query($id: String!) { entity(id: $id) { kvRevision entity { id triples { predicate object } } } }`,
		"variables": map[string]any{"id": entityID},
	})
	if err != nil {
		return nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, false
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var decoded struct {
		Data struct {
			Entity *struct {
				Entity struct {
					Triples []struct {
						Predicate string `json:"predicate"`
						Object    any    `json:"object"`
					} `json:"triples"`
				} `json:"entity"`
			} `json:"entity"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &decoded) != nil || decoded.Data.Entity == nil {
		return nil, false
	}
	out := make(map[string]any, len(decoded.Data.Entity.Entity.Triples))
	for _, tr := range decoded.Data.Entity.Entity.Triples {
		out[tr.Predicate] = tr.Object
	}
	return out, true
}

func scrapePrometheusCounter(t *testing.T, ctx context.Context, metricsURL, prefix string) uint64 {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metricsURL, nil)
	if err != nil {
		t.Fatalf("NewRequest(%s): %v", metricsURL, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", metricsURL, err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d", metricsURL, resp.StatusCode)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, prefix+" ") {
			continue
		}
		valStr := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		f, pErr := strconv.ParseFloat(valStr, 64)
		if pErr != nil {
			t.Fatalf("parse counter %q (%q): %v", prefix, valStr, pErr)
		}
		return uint64(math.Round(f))
	}
	return 0
}

func readKernelUDPRcvbufErrors() (uint64, bool, string) {
	switch runtime.GOOS {
	case "linux":
		raw, err := os.ReadFile("/proc/net/snmp")
		if err != nil {
			return 0, false, "linux:/proc/net/snmp(unavailable)"
		}
		lines := strings.Split(string(raw), "\n")
		for i := 0; i+1 < len(lines); i++ {
			if !strings.HasPrefix(lines[i], "Udp:") || !strings.HasPrefix(lines[i+1], "Udp:") {
				continue
			}
			headers := strings.Fields(lines[i])
			values := strings.Fields(lines[i+1])
			if len(headers) != len(values) {
				continue
			}
			for j, h := range headers {
				if h == "RcvbufErrors" {
					v, pErr := strconv.ParseUint(values[j], 10, 64)
					if pErr == nil {
						return v, true, "linux:/proc/net/snmp:Udp.RcvbufErrors"
					}
				}
			}
		}
		return 0, false, "linux:/proc/net/snmp(missing-RcvbufErrors)"
	case "darwin":
		var stdout, stderr bytes.Buffer
		cmd := exec.Command("netstat", "-s", "-p", "udp")
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return 0, false, "darwin:netstat(unavailable)"
		}
		if strings.Contains(stderr.String(), "Operation not permitted") {
			return 0, false, "darwin:netstat(unavailable:eperm)"
		}
		for _, line := range strings.Split(stdout.String(), "\n") {
			if strings.Contains(line, "dropped due to full socket buffers") {
				fields := strings.Fields(line)
				if len(fields) > 0 {
					v, pErr := strconv.ParseUint(fields[0], 10, 64)
					if pErr == nil {
						return v, true, "darwin:netstat-udp-full-socket-buffers"
					}
				}
			}
		}
		return 0, false, "darwin:netstat(missing-full-socket-buffers-counter)"
	default:
		return 0, false, fmt.Sprintf("%s:unsupported", runtime.GOOS)
	}
}
