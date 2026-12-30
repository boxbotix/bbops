package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boxbotix/bbops/configs"
	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/graph"
)

// spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
// spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
func TestRuntimeControlEndpointsAndLifecycleCAS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	rt, err := StartEphemeral(ctx, Options{
		DataDir:   t.TempDir(),
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: PortOverrides{MetricsPort: -1},
		UIDir:     t.TempDir(),
		Version:   "test-m3.1",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	}()

	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	baseURL := rt.Endpoints().HTTPBaseURL

	// 1. Method & same-origin enforcement on /control/command, /control/teleop, and /control/mission/{upload,download,clear}.
	for _, route := range []string{
		control.CommandFrontDoorPath,
		control.TeleopFrontDoorPath,
		control.MissionUploadFrontDoorPath,
		control.MissionDownloadFrontDoorPath,
		control.MissionClearFrontDoorPath,
	} {
		getResp, err := http.Get(baseURL + route) //nolint:noctx
		if err != nil {
			t.Fatalf("GET %s: %v", route, err)
		}
		_ = getResp.Body.Close()
		if getResp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s status = %d, want 405", route, getResp.StatusCode)
		}

		evilReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+route, strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("NewRequestWithContext %s: %v", route, err)
		}
		evilReq.Header.Set("Origin", "http://evil.example")
		evilReq.Header.Set("Content-Type", "application/json")
		evilResp, err := http.DefaultClient.Do(evilReq)
		if err != nil {
			t.Fatalf("cross-origin POST %s: %v", route, err)
		}
		_ = evilResp.Body.Close()
		if evilResp.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-origin POST %s status = %d, want 403", route, evilResp.StatusCode)
		}
	}

	// 2. Admit vehicle sysid=1 from pinned loopback UDP peer.
	udpDst, err := net.ResolveUDPAddr("udp", rt.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr: %v", err)
	}
	peerConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP peer: %v", err)
	}
	defer func() { _ = peerConn.Close() }()

	spoofConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP spoof: %v", err)
	}
	defer func() { _ = spoofConn.Close() }()

	hbMsg, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        true,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierSITLLocal,
			HealthFlags:      mavcodec.HealthFlags{CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			Domain:           mavcodec.DomainQuadcopter,
			CompanionMode:    mavcodec.ModeTeleopVelocity,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}
	hbBytes, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    1,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hbMsg,
	})
	if err != nil {
		t.Fatalf("EncodeFrame heartbeat: %v", err)
	}
	if _, err := peerConn.WriteToUDP(hbBytes, udpDst); err != nil {
		t.Fatalf("peerConn WriteToUDP heartbeat: %v", err)
	}

	admitDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(admitDeadline) {
		if target, ok := rt.MAVLinkIngest().ActuationTarget(1); ok && target.Armed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, ok := rt.MAVLinkIngest().ActuationTarget(1); !ok {
		t.Fatal("vehicle sysid=1 was not admitted within 3s")
	}

	peerKey, err := uxsvocab.FormatVehicleKey(peerConn.LocalAddr().(*net.UDPAddr).AddrPort(), 1)
	if err != nil {
		t.Fatalf("FormatVehicleKey(peerConn): %v", err)
	}

	// Second allowed loopback sender claiming sysid=1 admits as a distinct session without hijacking peerConn;
	// bare-sysid calls then fail closed with 409 ambiguous_vehicle_sysid while vehicle_id targets peerConn strictly.
	if _, err := spoofConn.WriteToUDP(hbBytes, udpDst); err != nil {
		t.Fatalf("spoofConn WriteToUDP: %v", err)
	}
	spoofKey, err := uxsvocab.FormatVehicleKey(spoofConn.LocalAddr().(*net.UDPAddr).AddrPort(), 1)
	if err != nil {
		t.Fatalf("FormatVehicleKey(spoofConn): %v", err)
	}
	spoofDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(spoofDeadline) {
		if _, ok := rt.MAVLinkIngest().ActuationTargetByKey(spoofKey); ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	ambReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.TeleopFrontDoorPath,
		bytes.NewBufferString(`{"sysid":1,"frame":"local-ned","vx":1.0,"vy":0,"vz":0,"yaw_rate":0,"engage":true}`))
	if err != nil {
		t.Fatalf("NewRequest ambiguous bare-sysid teleop: %v", err)
	}
	ambReq.Header.Set("Origin", baseURL)
	ambReq.Header.Set("Content-Type", "application/json")
	ambResp, err := http.DefaultClient.Do(ambReq)
	if err != nil {
		t.Fatalf("POST ambiguous bare-sysid /control/teleop: %v", err)
	}
	ambBody, _ := io.ReadAll(ambResp.Body)
	_ = ambResp.Body.Close()
	if ambResp.StatusCode != http.StatusConflict || !strings.Contains(string(ambBody), "ambiguous_vehicle_sysid") {
		t.Fatalf("bare-sysid teleop status=%d body=%s, want 409 ambiguous_vehicle_sysid", ambResp.StatusCode, string(ambBody))
	}

	// 3. Before #31 ATTITUDE_QUATERNION, body-ned teleop on peerKey is refused with 409 attitude_unmeasured and zero UDP frames.
	preAttReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.TeleopFrontDoorPath,
		bytes.NewBufferString(fmt.Sprintf(`{"vehicle_id":%q,"sysid":1,"frame":"body-ned","vx":1.4,"vy":-0.3,"vz":0,"yaw_rate":0.2,"engage":true}`, peerKey)))
	if err != nil {
		t.Fatalf("NewRequest pre-attitude body-ned teleop: %v", err)
	}
	preAttReq.Header.Set("Origin", baseURL)
	preAttReq.Header.Set("Content-Type", "application/json")
	preAttResp, err := http.DefaultClient.Do(preAttReq)
	if err != nil {
		t.Fatalf("POST pre-attitude /control/teleop: %v", err)
	}
	preAttBody, _ := io.ReadAll(preAttResp.Body)
	_ = preAttResp.Body.Close()
	if preAttResp.StatusCode != http.StatusConflict || !strings.Contains(string(preAttBody), "attitude_unmeasured") {
		t.Fatalf("pre-attitude body-ned status=%d body=%s, want 409 attitude_unmeasured", preAttResp.StatusCode, string(preAttBody))
	}

	// Send valid #31 ATTITUDE_QUATERNION so HasAttitude becomes true before body-ned teleop.
	attBytes, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    2,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     mavcodec.AttitudeQuaternion{Q1: 1, Q2: 0, Q3: 0, Q4: 0},
	})
	if err != nil {
		t.Fatalf("EncodeFrame attitude: %v", err)
	}
	if _, err := peerConn.WriteToUDP(attBytes, udpDst); err != nil {
		t.Fatalf("peerConn WriteToUDP attitude: %v", err)
	}
	attDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(attDeadline) {
		if target, ok := rt.MAVLinkIngest().ActuationTargetByKey(peerKey); ok && target.HasAttitude {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if target, ok := rt.MAVLinkIngest().ActuationTargetByKey(peerKey); !ok || !target.HasAttitude {
		t.Fatalf("vehicle %s HasAttitude did not flip true after #31: (%+v, %v)", peerKey, target, ok)
	}

	// 3b. Same-origin POST /control/teleop delivers GCS #0 HEARTBEAT + #84 velocity frame to peerConn (never spoofConn).
	teleopReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.TeleopFrontDoorPath,
		bytes.NewBufferString(fmt.Sprintf(`{"vehicle_id":%q,"sysid":1,"frame":"body-ned","vx":1.4,"vy":-0.3,"vz":0,"yaw_rate":0.2,"engage":true}`, peerKey)))
	if err != nil {
		t.Fatalf("NewRequest teleop: %v", err)
	}
	teleopReq.Header.Set("Origin", baseURL)
	teleopReq.Header.Set("Content-Type", "application/json")
	teleopResp, err := http.DefaultClient.Do(teleopReq)
	if err != nil {
		t.Fatalf("POST /control/teleop: %v", err)
	}
	teleopBody, _ := io.ReadAll(teleopResp.Body)
	_ = teleopResp.Body.Close()
	if teleopResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /control/teleop status=%d body=%s", teleopResp.StatusCode, string(teleopBody))
	}

	readPeerFrames := func(conn *net.UDPConn, maxFrames int, wait time.Duration) []mavcodec.Frame {
		t.Helper()
		var out []mavcodec.Frame
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		buf := make([]byte, 512)
		for len(out) < maxFrames {
			n, _, readErr := conn.ReadFromUDP(buf)
			if readErr != nil {
				break
			}
			f, decErr := mavcodec.DecodeFrame(buf[:n])
			if decErr != nil {
				t.Fatalf("DecodeFrame outbound: %v", decErr)
			}
			out = append(out, f)
		}
		return out
	}

	outbound := readPeerFrames(peerConn, 2, time.Second)
	var sawGCSHB, sawSetpoint bool
	for _, f := range outbound {
		switch m := f.Message.(type) {
		case mavcodec.Heartbeat:
			if f.SystemID == mavcodec.GCSSystemID && m.Type == mavcodec.MAVTypeGCS {
				sawGCSHB = true
			}
		case mavcodec.SetPositionTargetLocalNED:
			if m.TargetSystem == 1 && m.CoordinateFrame == mavcodec.MAVFrameBodyNED &&
				math.Abs(float64(m.Vx)-1.4) < 1e-4 {
				sawSetpoint = true
			}
		}
	}
	if !sawGCSHB || !sawSetpoint {
		t.Fatalf("outbound frames on pinned peer missing GCS heartbeat (%v) or #84 setpoint (%v): %+v", sawGCSHB, sawSetpoint, outbound)
	}
	if spoofFrames := readPeerFrames(spoofConn, 1, 50*time.Millisecond); len(spoofFrames) != 0 {
		t.Fatalf("spoof peer unexpectedly received %d outbound frames", len(spoofFrames))
	}

	// 4. Same-origin POST /control/command sends single #76 COMMAND_LONG, creates CommandEntity in ENTITY_STATES,
	// and CAS-transitions pending -> confirmed upon inbound #77 COMMAND_ACK from pinned peer.
	cmdReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.CommandFrontDoorPath,
		bytes.NewBufferString(fmt.Sprintf(`{"vehicle_id":%q,"sysid":1,"action":"hold-position"}`, peerKey)))
	if err != nil {
		t.Fatalf("NewRequest command: %v", err)
	}
	cmdReq.Header.Set("Origin", baseURL)
	cmdReq.Header.Set("Content-Type", "application/json")
	cmdResp, err := http.DefaultClient.Do(cmdReq)
	if err != nil {
		t.Fatalf("POST /control/command: %v", err)
	}
	cmdBody, _ := io.ReadAll(cmdResp.Body)
	_ = cmdResp.Body.Close()
	if cmdResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /control/command status=%d body=%s", cmdResp.StatusCode, string(cmdBody))
	}
	var cmdEnv control.Envelope[control.CommandResult]
	if err := json.Unmarshal(cmdBody, &cmdEnv); err != nil || !cmdEnv.OK || cmdEnv.Result == nil {
		t.Fatalf("decode command envelope: %+v err=%v", cmdEnv, err)
	}
	commandID := cmdEnv.Result.CommandID

	cmdFrames := readPeerFrames(peerConn, 2, time.Second)
	var sawHoldCmd bool
	for _, f := range cmdFrames {
		if cl, ok := f.Message.(mavcodec.CommandLong); ok && cl.Command == mavcodec.MAVCmdNavLoiterUnlim && cl.Confirmation == 0 {
			sawHoldCmd = true
		}
	}
	if !sawHoldCmd {
		t.Fatalf("expected outbound #76 MAV_CMD_NAV_LOITER_UNLIM on pinned peer, got %+v", cmdFrames)
	}

	js, err := rt.NATSClient().JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(ctx, graph.BucketEntityStates)
	if err != nil {
		t.Fatalf("open ENTITY_STATES KV: %v", err)
	}

	readCommandPhase := func() (string, int) {
		entry, kvErr := kv.Get(ctx, commandID)
		if kvErr != nil {
			return "", -999
		}
		var es graph.EntityState
		if jsonErr := json.Unmarshal(entry.Value(), &es); jsonErr != nil {
			return "", -999
		}
		phase := ""
		ackRes := -999
		for _, tr := range es.Triples {
			switch tr.Predicate {
			case control.PredicateCommandPhase:
				if s, ok := tr.Object.(string); ok {
					phase = s
				}
			case control.PredicateCommandAckResult:
				if v, ok := tr.Object.(float64); ok {
					ackRes = int(v)
				}
			}
		}
		return phase, ackRes
	}

	pendingDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(pendingDeadline) {
		if phase, _ := readCommandPhase(); phase == control.PhasePending {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if phase, ackRes := readCommandPhase(); phase != control.PhasePending || ackRes != control.UnacknowledgedResult {
		t.Fatalf("ENTITY_STATES before ACK = (phase=%q, ackRes=%d), want (%q, %d)", phase, ackRes, control.PhasePending, control.UnacknowledgedResult)
	}

	ackBytes, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    2,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message: mavcodec.CommandAck{
			Command:      mavcodec.MAVCmdNavLoiterUnlim,
			Result:       mavcodec.MAVResultAccepted,
			TargetSystem: mavcodec.GCSSystemID,
		},
	})
	if err != nil {
		t.Fatalf("EncodeFrame CommandAck: %v", err)
	}
	if _, err := peerConn.WriteToUDP(ackBytes, udpDst); err != nil {
		t.Fatalf("peerConn WriteToUDP CommandAck: %v", err)
	}

	confirmDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(confirmDeadline) {
		if phase, ackRes := readCommandPhase(); phase == control.PhaseConfirmed && ackRes == int(mavcodec.MAVResultAccepted) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	phase, ackRes := readCommandPhase()
	t.Fatalf("ENTITY_STATES after #77 ACCEPTED = (phase=%q, ackRes=%d), want (%q, 0)", phase, ackRes, control.PhaseConfirmed)
}

// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestRuntimeControlRestartRetainedDataDir(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	retainedDataDir := t.TempDir()
	uiDir := t.TempDir()

	peerConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP peer: %v", err)
	}
	defer func() { _ = peerConn.Close() }()

	readPeerFrames := func(maxFrames int, wait time.Duration) []mavcodec.Frame {
		t.Helper()
		var out []mavcodec.Frame
		_ = peerConn.SetReadDeadline(time.Now().Add(wait))
		buf := make([]byte, 512)
		for len(out) < maxFrames {
			n, _, readErr := peerConn.ReadFromUDP(buf)
			if readErr != nil {
				break
			}
			f, decErr := mavcodec.DecodeFrame(buf[:n])
			if decErr != nil {
				t.Fatalf("DecodeFrame outbound: %v", decErr)
			}
			out = append(out, f)
		}
		return out
	}

	readKVPhase := func(rt *Runtime, commandID string) string {
		js, jsErr := rt.NATSClient().JetStream()
		if jsErr != nil {
			return ""
		}
		kv, kvErr := js.KeyValue(ctx, graph.BucketEntityStates)
		if kvErr != nil {
			return ""
		}
		entry, getErr := kv.Get(ctx, commandID)
		if getErr != nil {
			return ""
		}
		var es graph.EntityState
		if jsonErr := json.Unmarshal(entry.Value(), &es); jsonErr != nil {
			return ""
		}
		for _, tr := range es.Triples {
			if tr.Predicate == control.PredicateCommandPhase {
				if s, ok := tr.Object.(string); ok {
					return s
				}
			}
		}
		return ""
	}

	postCommand := func(baseURL, body string) control.CommandResult {
		t.Helper()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.CommandFrontDoorPath, bytes.NewBufferString(body))
		if reqErr != nil {
			t.Fatalf("NewRequest: %v", reqErr)
		}
		req.Header.Set("Origin", baseURL)
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("POST /control/command: %v", doErr)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /control/command status=%d body=%s", resp.StatusCode, string(raw))
		}
		var env control.Envelope[control.CommandResult]
		if decErr := json.Unmarshal(raw, &env); decErr != nil || !env.OK || env.Result == nil {
			t.Fatalf("decode command envelope: %+v err=%v", env, decErr)
		}
		return *env.Result
	}

	// --- Boot #1 on retainedDataDir ---
	rt1, err := StartEphemeral(ctx, Options{
		DataDir:   retainedDataDir,
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: PortOverrides{MetricsPort: -1},
		UIDir:     uiDir,
		Version:   "test-m3.1-boot1",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral boot 1: %v", err)
	}
	if err := rt1.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady boot 1: %v", err)
	}

	udpDst1, err := net.ResolveUDPAddr("udp4", rt1.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr boot 1: %v", err)
	}
	hbMsg1, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        true,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierSITLLocal,
			HealthFlags:      mavcodec.HealthFlags{CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			Domain:           mavcodec.DomainQuadcopter,
			CompanionMode:    mavcodec.ModeTeleopVelocity,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat hb1: %v", err)
	}
	hb1, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    1,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hbMsg1,
	})
	if err != nil {
		t.Fatalf("EncodeFrame hb1: %v", err)
	}
	if _, err := peerConn.WriteToUDP(hb1, udpDst1); err != nil {
		t.Fatalf("WriteToUDP hb1: %v", err)
	}
	time.Sleep(40 * time.Millisecond)

	// 1) Complete one command on Boot #1.
	cmdDone := postCommand(rt1.Endpoints().HTTPBaseURL, `{"sysid":1,"action":"mode-autonomous"}`)
	_ = readPeerFrames(2, 500*time.Millisecond)
	ackDone, _ := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    2,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message: mavcodec.CommandAck{
			Command:      mavcodec.MAVCmdDoSetMode,
			Result:       mavcodec.MAVResultAccepted,
			TargetSystem: mavcodec.GCSSystemID,
		},
	})
	_, _ = peerConn.WriteToUDP(ackDone, udpDst1)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && readKVPhase(rt1, cmdDone.CommandID) != control.PhaseConfirmed {
		time.Sleep(15 * time.Millisecond)
	}
	if got := readKVPhase(rt1, cmdDone.CommandID); got != control.PhaseConfirmed {
		t.Fatalf("boot 1 completed command phase = %q, want confirmed", got)
	}

	// 2) Submit a second command (`hold-position`) whose ACK is never sent before Boot #1 stops.
	cmdIndeterminate := postCommand(rt1.Endpoints().HTTPBaseURL, `{"sysid":1,"action":"hold-position"}`)
	_ = readPeerFrames(2, 500*time.Millisecond)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && readKVPhase(rt1, cmdIndeterminate.CommandID) == "" {
		time.Sleep(15 * time.Millisecond)
	}

	stopCtx1, stopCancel1 := context.WithTimeout(ctx, 10*time.Second)
	stopErr1 := rt1.Stop(stopCtx1)
	stopCancel1()
	if stopErr1 != nil {
		t.Fatalf("Stop boot 1: %v", stopErr1)
	}

	// --- Boot #2 on the SAME retainedDataDir ---
	rt2, err := StartEphemeral(ctx, Options{
		DataDir:   retainedDataDir,
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: PortOverrides{MetricsPort: -1},
		UIDir:     uiDir,
		Version:   "test-m3.1-boot2",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral boot 2: %v", err)
	}
	defer func() {
		stopCtx2, stopCancel2 := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel2()
		_ = rt2.Stop(stopCtx2)
	}()
	if err := rt2.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady boot 2: %v", err)
	}

	// Pre-restart pending command MUST recover to commit_unknown in ENTITY_STATES without retransmitting #76!
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && readKVPhase(rt2, cmdIndeterminate.CommandID) != control.PhaseCommitUnknown {
		time.Sleep(20 * time.Millisecond)
	}
	if got := readKVPhase(rt2, cmdIndeterminate.CommandID); got != control.PhaseCommitUnknown {
		t.Fatalf("boot 2 recovered indeterminate command phase = %q, want commit_unknown", got)
	}
	for _, f := range readPeerFrames(4, 150*time.Millisecond) {
		if cl, isCmd := f.Message.(mavcodec.CommandLong); isCmd {
			t.Fatalf("boot 2 retransmitted pre-restart COMMAND_LONG: %+v", cl)
		}
	}

	// Admit vehicle on Boot #2 with fresh Hold-Position HEARTBEAT -> vehicle observation updates separately,
	// recovered cmdIndeterminate STAYS commit_unknown (D2: #0 HEARTBEAT never promotes commit_unknown),
	// and a new command on Boot #2 succeeds with a collision-free restart-safe ID!
	udpDst2, err := net.ResolveUDPAddr("udp4", rt2.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr boot 2: %v", err)
	}
	hbMsg2, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        true,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierSITLLocal,
			HealthFlags:      mavcodec.HealthFlags{CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			Domain:           mavcodec.DomainQuadcopter,
			CompanionMode:    mavcodec.ModeHoldPosition,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat hb2: %v", err)
	}
	hb2, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    3,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hbMsg2,
	})
	if err != nil {
		t.Fatalf("EncodeFrame hb2: %v", err)
	}
	if _, err := peerConn.WriteToUDP(hb2, udpDst2); err != nil {
		t.Fatalf("WriteToUDP hb2: %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if target, ok := rt2.MAVLinkIngest().ActuationTarget(1); ok && target.CompanionMode == "hold-position" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if target, ok := rt2.MAVLinkIngest().ActuationTarget(1); !ok || target.CompanionMode != "hold-position" {
		t.Fatalf("boot 2 vehicle observation failed to update to hold-position: ok=%v target=%+v", ok, target)
	}
	if got := readKVPhase(rt2, cmdIndeterminate.CommandID); got != control.PhaseCommitUnknown {
		t.Fatalf("boot 2 post-restart HEARTBEAT falsely promoted recovered command: phase=%q, want commit_unknown", got)
	}

	cmdBoot2 := postCommand(rt2.Endpoints().HTTPBaseURL, `{"sysid":1,"action":"mode-teleop"}`)
	if cmdBoot2.CommandID == cmdDone.CommandID || cmdBoot2.CommandID == cmdIndeterminate.CommandID {
		t.Fatalf("boot 2 reused pre-restart command entity ID: %s", cmdBoot2.CommandID)
	}
	// Resolve cmdBoot2 cleanly via its #77 ACCEPTED before shutting down Boot #2.
	ackBoot2, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    4,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message: mavcodec.CommandAck{
			Command: mavcodec.MAVCmdDoSetMode,
			Result:  mavcodec.MAVResultAccepted,
		},
	})
	if err != nil {
		t.Fatalf("EncodeFrame ackBoot2: %v", err)
	}
	if _, err := peerConn.WriteToUDP(ackBoot2, udpDst2); err != nil {
		t.Fatalf("WriteToUDP ackBoot2: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && readKVPhase(rt2, cmdBoot2.CommandID) != control.PhaseConfirmed {
		time.Sleep(20 * time.Millisecond)
	}

	// Boot #3 on the SAME DataDir: cmdIndeterminate remains PhaseCommitUnknown (AckResult=-1)
	// in JetStream ENTITY_STATES! Verify LifecycleStore.ListCommands recovers its unacked status so a new
	// Hold-Position command on Boot #3 treats a delayed #77 ACCEPTED as ambiguous (commit_unknown)!
	stopCtx2Explicit, stopCancel2Explicit := context.WithTimeout(ctx, 10*time.Second)
	stopErr2 := rt2.Stop(stopCtx2Explicit)
	stopCancel2Explicit()
	if stopErr2 != nil {
		t.Fatalf("Stop boot 2: %v", stopErr2)
	}

	rt3, err := StartEphemeral(ctx, Options{
		DataDir:   retainedDataDir,
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: PortOverrides{MetricsPort: -1},
		UIDir:     uiDir,
		Version:   "test-m3.1-boot3",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral boot 3: %v", err)
	}
	rt3Stopped := false
	defer func() {
		if rt3Stopped {
			return
		}
		stopCtx3, stopCancel3 := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel3()
		_ = rt3.Stop(stopCtx3)
	}()
	if err := rt3.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady boot 3: %v", err)
	}

	udpDst3, err := net.ResolveUDPAddr("udp4", rt3.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr boot 3: %v", err)
	}
	hbMsg3, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        true,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierSITLLocal,
			HealthFlags:      mavcodec.HealthFlags{CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			Domain:           mavcodec.DomainQuadcopter,
			CompanionMode:    mavcodec.ModeTeleopVelocity,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat hb3: %v", err)
	}
	hb3, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    5,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hbMsg3,
	})
	if err != nil {
		t.Fatalf("EncodeFrame hb3: %v", err)
	}
	if _, err := peerConn.WriteToUDP(hb3, udpDst3); err != nil {
		t.Fatalf("WriteToUDP hb3: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if target, ok := rt3.MAVLinkIngest().ActuationTarget(1); ok && target.Armed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	cmdBoot3 := postCommand(rt3.Endpoints().HTTPBaseURL, `{"sysid":1,"action":"hold-position"}`)
	_ = readPeerFrames(2, 100*time.Millisecond)

	// Send delayed #77 ACCEPTED for MAVCmdNavLoiterUnlim while vehicle is still in teleop-velocity mode:
	// Boot #3 MUST transition cmdBoot3 to commit_unknown (not confirmed) because cmdIndeterminate was never ACKed!
	staleLoiterAck, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    6,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message: mavcodec.CommandAck{
			Command: mavcodec.MAVCmdNavLoiterUnlim,
			Result:  mavcodec.MAVResultAccepted,
		},
	})
	if err != nil {
		t.Fatalf("EncodeFrame staleLoiterAck: %v", err)
	}
	if _, err := peerConn.WriteToUDP(staleLoiterAck, udpDst3); err != nil {
		t.Fatalf("WriteToUDP staleLoiterAck: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && readKVPhase(rt3, cmdBoot3.CommandID) != control.PhaseCommitUnknown {
		time.Sleep(20 * time.Millisecond)
	}
	if got := readKVPhase(rt3, cmdBoot3.CommandID); got != control.PhaseCommitUnknown {
		t.Fatalf("boot 3 failed to preserve recovered unacked ACK ambiguity: phase=%q, want commit_unknown", got)
	}

	// Deliver #0 HEARTBEAT (ModeHoldPosition): vehicle state updates separately while cmdBoot3 stays commit_unknown,
	// then deliver the second #77 ACCEPTED so LifecycleStore.RecordConsumedAck marks both prior Loiter slots accounted!
	hbBoot3Loiter, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    7,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hbMsg2,
	})
	if err != nil {
		t.Fatalf("EncodeFrame hbBoot3Loiter: %v", err)
	}
	if _, err := peerConn.WriteToUDP(hbBoot3Loiter, udpDst3); err != nil {
		t.Fatalf("WriteToUDP hbBoot3Loiter: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if target, ok := rt3.MAVLinkIngest().ActuationTarget(1); ok && target.CompanionMode == "hold-position" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := readKVPhase(rt3, cmdBoot3.CommandID); got != control.PhaseCommitUnknown {
		t.Fatalf("boot 3 ModeHoldPosition heartbeat falsely promoted cmdBoot3: phase=%q, want commit_unknown", got)
	}

	idleAckBoot3, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    8,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message: mavcodec.CommandAck{
			Command: mavcodec.MAVCmdNavLoiterUnlim,
			Result:  mavcodec.MAVResultAccepted,
		},
	})
	if err != nil {
		t.Fatalf("EncodeFrame idleAckBoot3: %v", err)
	}
	if _, err := peerConn.WriteToUDP(idleAckBoot3, udpDst3); err != nil {
		t.Fatalf("WriteToUDP idleAckBoot3: %v", err)
	}
	readKVAccounted := func(rt *Runtime, commandID string) int {
		js, jsErr := rt.NATSClient().JetStream()
		if jsErr != nil {
			return 0
		}
		kv, kvErr := js.KeyValue(ctx, graph.BucketEntityStates)
		if kvErr != nil {
			return 0
		}
		entry, getErr := kv.Get(ctx, commandID)
		if getErr != nil {
			return 0
		}
		var es graph.EntityState
		if jsonErr := json.Unmarshal(entry.Value(), &es); jsonErr != nil {
			return 0
		}
		for _, tr := range es.Triples {
			if tr.Predicate == control.PredicateCommandAckAccounted {
				if v, ok := tr.Object.(float64); ok {
					return int(v)
				}
			}
		}
		return 0
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && (readKVAccounted(rt3, cmdIndeterminate.CommandID) != 1 || readKVAccounted(rt3, cmdBoot3.CommandID) != 1) {
		time.Sleep(20 * time.Millisecond)
	}
	if readKVAccounted(rt3, cmdIndeterminate.CommandID) != 1 || readKVAccounted(rt3, cmdBoot3.CommandID) != 1 {
		t.Fatalf("boot 3 failed to persist AckAccounted=1 on both Loiter slots (%d, %d)",
			readKVAccounted(rt3, cmdIndeterminate.CommandID), readKVAccounted(rt3, cmdBoot3.CommandID))
	}
	if got := readKVPhase(rt3, cmdBoot3.CommandID); got != control.PhaseCommitUnknown {
		t.Fatalf("boot 3 ambiguous 2nd #77 promoted cmdBoot3: phase=%q, want commit_unknown", got)
	}

	// Boot #4 on the SAME retainedDataDir: both prior Loiter commands have now consumed their ACKs
	// durably in JetStream ENTITY_STATES, so a new Hold-Position command receiving explicit DENIED
	// MUST transition to PhaseRejected (NOT commit_unknown)!
	stopCtx3Explicit, stopCancel3Explicit := context.WithTimeout(ctx, 10*time.Second)
	stopErr3 := rt3.Stop(stopCtx3Explicit)
	stopCancel3Explicit()
	rt3Stopped = true
	if stopErr3 != nil {
		t.Fatalf("Stop boot 3: %v", stopErr3)
	}

	rt4, err := StartEphemeral(ctx, Options{
		DataDir:   retainedDataDir,
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: PortOverrides{MetricsPort: -1},
		UIDir:     uiDir,
		Version:   "test-m3.1-boot4",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral boot 4: %v", err)
	}
	defer func() {
		stopCtx4, stopCancel4 := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel4()
		_ = rt4.Stop(stopCtx4)
	}()
	if err := rt4.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady boot 4: %v", err)
	}

	udpDst4, err := net.ResolveUDPAddr("udp4", rt4.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr boot 4: %v", err)
	}
	hb4, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    9,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hbMsg3,
	})
	if err != nil {
		t.Fatalf("EncodeFrame hb4: %v", err)
	}
	if _, err := peerConn.WriteToUDP(hb4, udpDst4); err != nil {
		t.Fatalf("WriteToUDP hb4: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if target, ok := rt4.MAVLinkIngest().ActuationTarget(1); ok && target.Armed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	cmdBoot4 := postCommand(rt4.Endpoints().HTTPBaseURL, `{"sysid":1,"action":"hold-position"}`)
	_ = readPeerFrames(2, 100*time.Millisecond)

	deniedAckBoot4, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    10,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message: mavcodec.CommandAck{
			Command: mavcodec.MAVCmdNavLoiterUnlim,
			Result:  mavcodec.MAVResultDenied,
		},
	})
	if err != nil {
		t.Fatalf("EncodeFrame deniedAckBoot4: %v", err)
	}
	if _, err := peerConn.WriteToUDP(deniedAckBoot4, udpDst4); err != nil {
		t.Fatalf("WriteToUDP deniedAckBoot4: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && readKVPhase(rt4, cmdBoot4.CommandID) != control.PhaseRejected {
		time.Sleep(20 * time.Millisecond)
	}
	if got := readKVPhase(rt4, cmdBoot4.CommandID); got != control.PhaseRejected {
		t.Fatalf("boot 4 explicit DENIED after idle ACK consumption = %q, want %q (not commit_unknown)", got, control.PhaseRejected)
	}
}

// spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
func TestRuntimeBackwardClockTeleopEngageAndCollidedTimestampFence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t0 := time.Date(2026, 11, 27, 20, 45, 0, 0, time.UTC)
	clockNs := t0.UnixNano()
	readClock := func() time.Time {
		return time.Unix(0, clockNs).UTC()
	}
	setClock := func(next time.Time) {
		clockNs = next.UTC().UnixNano()
	}

	// Guard wall clock for concurrent runtime HTTP + UDP goroutines.
	type syncedClock struct {
		ch chan func()
	}
	sc := &syncedClock{ch: make(chan func(), 1)}
	sc.ch <- func() {}
	getWall := func() time.Time {
		tok := <-sc.ch
		cur := readClock()
		sc.ch <- tok
		return cur
	}
	putWall := func(next time.Time) {
		tok := <-sc.ch
		setClock(next)
		sc.ch <- tok
	}

	rt, err := StartEphemeral(ctx, Options{
		DataDir:   t.TempDir(),
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: PortOverrides{MetricsPort: -1},
		UIDir:     t.TempDir(),
		Version:   "test-m3.1-wallclock",
		Now:       getWall,
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	}()
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	bridge := runtimeMAVLinkBridge{comp: &rt.mavlinkIngest}
	if _, ok := any(bridge).(control.ObservationResolver); !ok {
		t.Fatal("runtimeMAVLinkBridge must implement control.ObservationResolver")
	}

	baseURL := rt.Endpoints().HTTPBaseURL
	udpDst, err := net.ResolveUDPAddr("udp4", rt.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr: %v", err)
	}
	peerConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = peerConn.Close() }()

	sendHB := func(seq uint8, mode mavcodec.CompanionMode, auth mavcodec.ControlAuthority, waitObsRev uint64) {
		t.Helper()
		hbMsg, encErr := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
			Armed:        true,
			SystemStatus: mavcodec.MAVStateActive,
			Custom: mavcodec.CustomMode{
				LinkTier:         mavcodec.LinkTierSITLLocal,
				HealthFlags:      mavcodec.HealthFlags{CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
				Domain:           mavcodec.DomainQuadcopter,
				CompanionMode:    mode,
				ControlAuthority: auth,
			},
		})
		if encErr != nil {
			t.Fatalf("EncodeVehicleHeartbeat: %v", encErr)
		}
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    seq,
			SystemID:    1,
			ComponentID: mavcodec.CompIDAutopilot1,
			Message:     hbMsg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		if _, wErr := peerConn.WriteToUDP(raw, udpDst); wErr != nil {
			t.Fatalf("WriteToUDP: %v", wErr)
		}
		waitDeadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(waitDeadline) {
			if tgt, ok := rt.MAVLinkIngest().ActuationTarget(1); ok && tgt.ObservationRev >= waitObsRev {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for ObservationRev >= %d", waitObsRev)
	}

	postTeleopJSON := func(body any) (int, map[string]any) {
		t.Helper()
		rawBody, mErr := json.Marshal(body)
		if mErr != nil {
			t.Fatalf("json.Marshal: %v", mErr)
		}
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+control.TeleopFrontDoorPath, bytes.NewReader(rawBody))
		if rErr != nil {
			t.Fatalf("NewRequestWithContext: %v", rErr)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, dErr := http.DefaultClient.Do(req)
		if dErr != nil {
			t.Fatalf("POST /control/teleop: %v", dErr)
		}
		defer func() { _ = resp.Body.Close() }()
		respBytes, _ := io.ReadAll(resp.Body)
		var parsed map[string]any
		_ = json.Unmarshal(respBytes, &parsed)
		return resp.StatusCode, parsed
	}

	// 1) Admit sysid=1 at t0, engage and stop session s1 over live HTTP /control/teleop.
	sendHB(1, mavcodec.ModeTeleopVelocity, mavcodec.AuthorityCompanionTeleop, 1)
	tgt1, _ := rt.MAVLinkIngest().ActuationTarget(1)
	if code, body := postTeleopJSON(map[string]any{
		"sysid":                 1,
		"session":               "host-s1",
		"seq":                   1,
		"vx":                    0.4,
		"engage":                true,
		"observed_ms":           t0.UnixMilli(),
		"observation_rev":       tgt1.ObservationRev,
		"authority_incarnation": tgt1.AuthorityIncarnation,
		"authority_epoch":       tgt1.AuthorityEpoch,
	}); code != http.StatusOK {
		t.Fatalf("initial HTTP Engage status=%d body=%v, want 200", code, body)
	}
	if code, body := postTeleopJSON(map[string]any{
		"sysid":   1,
		"session": "host-s1",
		"seq":     2,
		"stop":    true,
	}); code != http.StatusOK {
		t.Fatalf("initial HTTP Stop status=%d body=%v, want 200", code, body)
	}

	// 2) Step host wall clock BACKWARD by 60 seconds and verify timestamp-only HTTP Engage succeeds
	// end-to-end through runtimeMAVLinkBridge.ResolveObservation!
	tBack := t0.Add(-60 * time.Second)
	putWall(tBack)
	sendHB(2, mavcodec.ModeTeleopVelocity, mavcodec.AuthorityCompanionTeleop, 2)
	if code, body := postTeleopJSON(map[string]any{
		"sysid":       1,
		"session":     "host-s2-after-backward-step",
		"seq":         1,
		"vx":          0.6,
		"engage":      true,
		"observed_ms": tBack.UnixMilli(),
	}); code != http.StatusOK {
		t.Fatalf("post-backward-clock HTTP Engage (observed_ms only) status=%d body=%v, want 200", code, body)
	}
	if code, body := postTeleopJSON(map[string]any{
		"sysid":   1,
		"session": "host-s2-after-backward-step",
		"seq":     2,
		"stop":    true,
	}); code != http.StatusOK {
		t.Fatalf("post-backward-clock HTTP Stop status=%d body=%v, want 200", code, body)
	}

	// 3) Collided timestamp across authority boundary over live UDP + HTTP:
	// P2 at tClick -> P1 override at tClick+20ms -> backward clock step landing P2 recovery on tClick!
	tClick := t0.Add(5 * time.Second)
	putWall(tClick)
	sendHB(3, mavcodec.ModeTeleopVelocity, mavcodec.AuthorityCompanionTeleop, 3)

	putWall(tClick.Add(20 * time.Millisecond))
	sendHB(4, mavcodec.ModeHoldPosition, mavcodec.AuthorityDirectCRSFOverride, 4)

	putWall(tClick)
	sendHB(5, mavcodec.ModeTeleopVelocity, mavcodec.AuthorityCompanionTeleop, 5)
	recTgt, _ := rt.MAVLinkIngest().ActuationTarget(1)

	code, body := postTeleopJSON(map[string]any{
		"sysid":       1,
		"session":     "host-stale-collided-ts",
		"seq":         1,
		"vx":          0.9,
		"engage":      true,
		"observed_ms": tClick.UnixMilli(),
	})
	errObj, _ := body["error"].(map[string]any)
	if code != http.StatusConflict || errObj["code"] != "preemption_latched" {
		t.Fatalf("collided timestamp-only HTTP Engage status=%d body=%v, want 409 preemption_latched", code, body)
	}

	if code, body := postTeleopJSON(map[string]any{
		"sysid":                 1,
		"session":               "host-fresh-explicit-rev",
		"seq":                   1,
		"vx":                    0.7,
		"engage":                true,
		"observed_ms":           tClick.UnixMilli(),
		"observation_rev":       recTgt.ObservationRev,
		"authority_incarnation": recTgt.AuthorityIncarnation,
		"authority_epoch":       recTgt.AuthorityEpoch,
	}); code != http.StatusOK {
		t.Fatalf("explicit observation_rev HTTP Engage status=%d body=%v, want 200", code, body)
	}
}

// spec: uxs-control / Attitude-gated Body NED velocity setpoint refusal and focused Bench Gate 4 wire checks
// spec: host-runtime / Decoupled MAVLink UDP LAN bind host, loopback HTTP default, and repeatable peer allowlist CLI overrides
func TestRuntimeBenchGate4FocusedPeerAttitudeAndWireDenied(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Find an active non-loopback IPv4 address if present so we can exercise a live
	// non-loopback MAVLink UDP bind while proving HTTP and both UI WebSockets bind 127.0.0.1 only.
	lanIP := findNonLoopbackIPv4ForTest()
	mavBindHost := "127.0.0.1"
	if lanIP != "" {
		mavBindHost = lanIP
	}

	// 1. Unlisted peer is rejected by explicit MAVLinkAllowedPeers while HTTP (:http_port) and
	// both UI WebSockets bind strictly to 127.0.0.1 (never wildcard 0.0.0.0 / ::) at the OS socket layer.
	rtBlocked, err := StartEphemeral(ctx, Options{
		DataDir: t.TempDir(),
		Logger:  slog.New(slog.DiscardHandler),
		UIDir:   t.TempDir(),
		Version: "test-gate4-peer",
		Overrides: PortOverrides{
			MetricsPort:         -1,
			MAVLinkBindHost:     mavBindHost,
			MAVLinkAllowedPeers: []string{"192.0.2.99"},
		},
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral peer-pinned: %v", err)
	}
	if err := rtBlocked.WaitReady(ctx); err != nil {
		_ = rtBlocked.Stop(context.Background())
		t.Fatalf("WaitReady peer-pinned: %v", err)
	}
	blockedEp := rtBlocked.Endpoints()
	if !strings.HasPrefix(blockedEp.HTTPBaseURL, "http://127.0.0.1:") ||
		!strings.HasPrefix(blockedEp.TelemetryWS, "ws://127.0.0.1:") ||
		!strings.HasPrefix(blockedEp.GraphWS, "ws://127.0.0.1:") {
		_ = rtBlocked.Stop(context.Background())
		t.Fatalf("expected loopback HTTP + WebSocket endpoints under MAVLinkBindHost=%q, got %+v", mavBindHost, blockedEp)
	}
	if boundUDP := rtBlocked.MAVLinkIngest().BoundAddr(); !boundUDP.IsValid() || boundUDP.Addr().String() != mavBindHost {
		_ = rtBlocked.Stop(context.Background())
		t.Fatalf("MAVLinkIngest().BoundAddr() = %v, want IP %q", boundUDP, mavBindHost)
	}
	parseWSPort := func(rawURL string) int {
		t.Helper()
		u, uErr := url.Parse(rawURL)
		if uErr != nil {
			t.Fatalf("url.Parse(%q): %v", rawURL, uErr)
		}
		p, pErr := strconv.Atoi(u.Port())
		if pErr != nil {
			t.Fatalf("strconv.Atoi(%q): %v", u.Port(), pErr)
		}
		return p
	}
	assertLoopbackOnlyTCPListener(t, "service-manager HTTP", blockedEp.HTTPPort, lanIP)
	assertLoopbackOnlyTCPListener(t, "telemetry-websocket", parseWSPort(blockedEp.TelemetryWS), lanIP)
	assertLoopbackOnlyTCPListener(t, "graph-websocket", parseWSPort(blockedEp.GraphWS), lanIP)

	blockedDst, err := net.ResolveUDPAddr("udp4", blockedEp.MAVLinkUDPAddr)
	if err != nil {
		_ = rtBlocked.Stop(context.Background())
		t.Fatalf("ResolveUDPAddr blocked: %v", err)
	}
	unlistedConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(mavBindHost), Port: 0})
	if err != nil {
		_ = rtBlocked.Stop(context.Background())
		t.Fatalf("ListenUDP unlisted: %v", err)
	}
	hbDisarmedBench, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        false,
		SystemStatus: mavcodec.MAVStateActive,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierDirectBench,
			HealthFlags:      mavcodec.HealthFlags{ClockSyncLocked: true, CRSFLinkHealthy: true, CompanionTrunkHealthy: true},
			Domain:           mavcodec.DomainQuadcopter,
			CompanionMode:    mavcodec.ModeDisarmed,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		_ = unlistedConn.Close()
		_ = rtBlocked.Stop(context.Background())
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}
	hbFrameBytes, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence:    1,
		SystemID:    1,
		ComponentID: mavcodec.CompIDAutopilot1,
		Message:     hbDisarmedBench,
	})
	if err != nil {
		_ = unlistedConn.Close()
		_ = rtBlocked.Stop(context.Background())
		t.Fatalf("EncodeFrame: %v", err)
	}
	_, _ = unlistedConn.WriteToUDP(hbFrameBytes, blockedDst)
	time.Sleep(120 * time.Millisecond)
	if _, ok := rtBlocked.MAVLinkIngest().ActuationTarget(1); ok {
		_ = unlistedConn.Close()
		_ = rtBlocked.Stop(context.Background())
		t.Fatal("unlisted loopback peer unexpectedly admitted when MAVLinkAllowedPeers=[192.0.2.99]")
	}
	_ = unlistedConn.Close()
	stopCtx1, stopCancel1 := context.WithTimeout(context.Background(), 10*time.Second)
	_ = rtBlocked.Stop(stopCtx1)
	stopCancel1()

	// 2. Allowed pose-less direct-bench peer: unsigned #76 -> wire #77 COMMAND_ACK (MAV_RESULT_DENIED)
	// settles CommandEntity to rejected without mutating vehicle state.
	rt, err := StartEphemeral(ctx, Options{
		DataDir: t.TempDir(),
		Logger:  slog.New(slog.DiscardHandler),
		UIDir:   t.TempDir(),
		Version: "test-gate4-denied",
		Overrides: PortOverrides{
			MetricsPort:         -1,
			MAVLinkBindHost:     "127.0.0.1",
			MAVLinkAllowedPeers: []string{"127.0.0.1"},
		},
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral bench-gate4: %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	}()
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady bench-gate4: %v", err)
	}

	ep := rt.Endpoints()
	udpDst, err := net.ResolveUDPAddr("udp", ep.MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr: %v", err)
	}
	peerConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP peer: %v", err)
	}
	defer func() { _ = peerConn.Close() }()

	if _, err := peerConn.WriteToUDP(hbFrameBytes, udpDst); err != nil {
		t.Fatalf("WriteToUDP hb: %v", err)
	}
	admitDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(admitDeadline) {
		if target, ok := rt.MAVLinkIngest().ActuationTarget(1); ok && target.LinkTier == "direct-bench" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	beforeTgt, ok := rt.MAVLinkIngest().ActuationTarget(1)
	if !ok || beforeTgt.HasAttitude || beforeTgt.Armed || beforeTgt.Authority != "companion-teleop" {
		t.Fatalf("initial pose-less direct-bench target = (%+v, %v), want disarmed companion-teleop HasAttitude=false", beforeTgt, ok)
	}

	cmdReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.HTTPBaseURL+control.CommandFrontDoorPath,
		bytes.NewBufferString(`{"sysid":1,"action":"hold-position"}`))
	if err != nil {
		t.Fatalf("NewRequest command: %v", err)
	}
	cmdReq.Header.Set("Origin", ep.HTTPBaseURL)
	cmdReq.Header.Set("Content-Type", "application/json")
	cmdResp, err := http.DefaultClient.Do(cmdReq)
	if err != nil {
		t.Fatalf("POST /control/command: %v", err)
	}
	cmdRaw, _ := io.ReadAll(cmdResp.Body)
	_ = cmdResp.Body.Close()
	if cmdResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /control/command status=%d body=%s", cmdResp.StatusCode, string(cmdRaw))
	}
	var cmdEnv struct {
		OK     bool `json:"ok"`
		Result struct {
			CommandID string `json:"command_id"`
			CmdID     uint16 `json:"cmd_id"`
			Phase     string `json:"phase"`
		} `json:"result"`
	}
	if err := json.Unmarshal(cmdRaw, &cmdEnv); err != nil || !cmdEnv.OK || cmdEnv.Result.CommandID == "" {
		t.Fatalf("decode command envelope: err=%v raw=%s", err, string(cmdRaw))
	}

	// Read outbound #76 COMMAND_LONG from pinned peer and answer with wire #77 COMMAND_ACK (MAV_RESULT_DENIED).
	_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 512)
	var sawCmdLong bool
	for !sawCmdLong {
		n, _, readErr := peerConn.ReadFromUDP(buf)
		if readErr != nil {
			t.Fatalf("timed out waiting for outbound #76 COMMAND_LONG: %v", readErr)
		}
		f, decErr := mavcodec.DecodeFrame(buf[:n])
		if decErr != nil {
			t.Fatalf("DecodeFrame outbound: %v", decErr)
		}
		if cl, isCL := f.Message.(mavcodec.CommandLong); isCL && cl.Command == mavcodec.MAVCmdNavLoiterUnlim && cl.TargetSystem == 1 {
			sawCmdLong = true
			ackBytes, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
				Sequence:    2,
				SystemID:    1,
				ComponentID: mavcodec.CompIDAutopilot1,
				Message: mavcodec.CommandAck{
					Command:         cl.Command,
					Result:          mavcodec.MAVResultDenied,
					TargetSystem:    f.SystemID,
					TargetComponent: f.ComponentID,
				},
			})
			if encErr != nil {
				t.Fatalf("EncodeFrame COMMAND_ACK DENIED: %v", encErr)
			}
			if _, wErr := peerConn.WriteToUDP(ackBytes, udpDst); wErr != nil {
				t.Fatalf("WriteToUDP COMMAND_ACK DENIED: %v", wErr)
			}
		}
	}

	kv, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketEntityStates)
	if err != nil {
		t.Fatalf("GetKeyValueBucket ENTITY_STATES: %v", err)
	}
	settleDeadline := time.Now().Add(4 * time.Second)
	var settledRejected bool
	for time.Now().Before(settleDeadline) {
		entry, getErr := kv.Get(ctx, cmdEnv.Result.CommandID)
		if getErr == nil && entry != nil {
			var state graph.EntityState
			if uErr := json.Unmarshal(entry.Value(), &state); uErr == nil {
				var phase string
				ackResult := -1
				for _, tr := range state.Triples {
					switch tr.Predicate {
					case "uxs.command.phase":
						phase, _ = tr.Object.(string)
					case "uxs.command.ackresult":
						if f, ok := tr.Object.(float64); ok {
							ackResult = int(f)
						}
					}
				}
				if phase == control.PhaseRejected && ackResult == int(mavcodec.MAVResultDenied) {
					settledRejected = true
					break
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !settledRejected {
		t.Fatalf("command %q did not settle to rejected (MAV_RESULT_DENIED=4) in ENTITY_STATES", cmdEnv.Result.CommandID)
	}

	afterTgt, ok := rt.MAVLinkIngest().ActuationTarget(1)
	if !ok || afterTgt.Armed != beforeTgt.Armed || afterTgt.Authority != beforeTgt.Authority ||
		afterTgt.CompanionMode != beforeTgt.CompanionMode || afterTgt.LinkTier != beforeTgt.LinkTier || afterTgt.HasAttitude {
		t.Fatalf("vehicle state mutated after wire DENIED: before=%+v after=%+v", beforeTgt, afterTgt)
	}
}

func findNonLoopbackIPv4ForTest() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			return v4.String()
		}
	}
	return ""
}

func assertLoopbackOnlyTCPListener(t *testing.T, label string, port int, lanIP string) {
	t.Helper()
	portStr := strconv.Itoa(port)

	loopConn, dialErr := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", portStr), time.Second)
	if dialErr != nil {
		t.Fatalf("%s: expected 127.0.0.1:%d to accept TCP, got %v", label, port, dialErr)
	}
	_ = loopConn.Close()

	// Verify dual-stack wildcard (:: / :<port>) is not bound when IPv6 loopback is available.
	if probeV6, v6Err := net.Listen("tcp6", "[::1]:0"); v6Err == nil {
		_ = probeV6.Close()
		v6Addr := net.JoinHostPort("::1", portStr)
		if c, err := net.DialTimeout("tcp6", v6Addr, 200*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatalf("%s: %s unexpectedly accepted TCP connection (dual-stack wildcard bind leak)", label, v6Addr)
		}
		lnV6, listenErr := net.Listen("tcp6", v6Addr)
		if listenErr != nil {
			t.Fatalf("%s: expected %s to remain free when bound strictly to 127.0.0.1, got %v", label, v6Addr, listenErr)
		}
		_ = lnV6.Close()
	}

	// Verify IPv4 wildcard (0.0.0.0:<port>) is not bound on any active non-loopback IPv4 interface
	// or alternate loopback IP (127.0.0.2 on Linux).
	probeV4Hosts := make([]string, 0, 2)
	if lanIP != "" {
		probeV4Hosts = append(probeV4Hosts, lanIP)
	}
	if probeAltLoop, altErr := net.Listen("tcp4", "127.0.0.2:0"); altErr == nil {
		_ = probeAltLoop.Close()
		probeV4Hosts = append(probeV4Hosts, "127.0.0.2")
	}
	for _, host := range probeV4Hosts {
		addr := net.JoinHostPort(host, portStr)
		if c, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatalf("%s: %s unexpectedly accepted TCP connection (IPv4 wildcard bind leak)", label, addr)
		}
		ln, listenErr := net.Listen("tcp4", addr)
		if listenErr != nil {
			t.Fatalf("%s: expected %s to remain free when bound strictly to 127.0.0.1, got %v", label, addr, listenErr)
		}
		_ = ln.Close()
	}
}

// spec: host-runtime / Decoupled MAVLink UDP LAN bind host, loopback HTTP default, and repeatable peer allowlist CLI overrides
func TestRuntimeDefaultHTTPHostLoopbackOnWarmStoreAndExplicitConfigOmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	lanIP := findNonLoopbackIPv4ForTest()
	writeFlow := func(mutate func(smCfg map[string]any)) string {
		t.Helper()
		var doc map[string]any
		if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
			t.Fatalf("unmarshal DefaultFlowJSON: %v", err)
		}
		services := doc["services"].(map[string]any)
		sm := services["service-manager"].(map[string]any)
		smCfg := sm["config"].(map[string]any)
		mutate(smCfg)
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal flow: %v", err)
		}
		p := filepath.Join(t.TempDir(), "flow.json")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatalf("write flow: %v", err)
		}
		return p
	}

	noHTTPHostPath := writeFlow(func(smCfg map[string]any) {
		delete(smCfg, "http_host")
	})

	// 1. Explicit -config file omitting http_host defaults to 127.0.0.1 at socket bind AND seeds
	// a warm 1.0.0 KV store whose persisted service-manager config also omits http_host.
	warmDataDir := t.TempDir()
	rt1, err := StartEphemeral(ctx, Options{
		ConfigPath: noHTTPHostPath,
		DataDir:    warmDataDir,
		Logger:     slog.New(slog.DiscardHandler),
		UIDir:      t.TempDir(),
		Version:    "test-explicit-no-httphost",
		Overrides:  PortOverrides{MetricsPort: -1},
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral explicit -config omitting http_host: %v", err)
	}
	if err := rt1.WaitReady(ctx); err != nil {
		_ = rt1.Stop(context.Background())
		t.Fatalf("WaitReady explicit -config: %v", err)
	}
	assertLoopbackOnlyTCPListener(t, "explicit -config omitting http_host", rt1.Endpoints().HTTPPort, lanIP)
	stopCtx1, stopCancel1 := context.WithTimeout(context.Background(), 15*time.Second)
	stopErr1 := rt1.Stop(stopCtx1)
	stopCancel1()
	if stopErr1 != nil {
		t.Fatalf("Stop explicit -config: %v", stopErr1)
	}

	// 2. Restart on the SAME base-version (1.0.0) warm KV store using default embedded config:
	// ConfigManager selects the stored 1.0.0 snapshot (omitting http_host), and post-arbitration
	// defaulting still binds the actual HTTP listener strictly to 127.0.0.1.
	rt2, err := StartEphemeral(ctx, Options{
		DataDir:   warmDataDir,
		Logger:    slog.New(slog.DiscardHandler),
		UIDir:     t.TempDir(),
		Version:   "test-warm-store-no-httphost",
		Overrides: PortOverrides{MetricsPort: -1},
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral warm 1.0.0 KV store: %v", err)
	}
	if err := rt2.WaitReady(ctx); err != nil {
		_ = rt2.Stop(context.Background())
		t.Fatalf("WaitReady warm store: %v", err)
	}
	assertLoopbackOnlyTCPListener(t, "warm 1.0.0 KV store omitting http_host", rt2.Endpoints().HTTPPort, lanIP)
	stopCtx2, stopCancel2 := context.WithTimeout(context.Background(), 15*time.Second)
	stopErr2 := rt2.Stop(stopCtx2)
	stopCancel2()
	if stopErr2 != nil {
		t.Fatalf("Stop warm store: %v", stopErr2)
	}

	// 3. Explicit operator http_host ("" for wildcard, "::1" for IPv6 loopback) is preserved
	// both in PrepareConfig and on a warm KV store restart.
	explicitWildcardPath := writeFlow(func(smCfg map[string]any) {
		smCfg["http_host"] = ""
	})
	wildPrep, err := PrepareConfig(explicitWildcardPath, PortOverrides{}, "test-explicit-wildcard")
	if err != nil {
		t.Fatalf("PrepareConfig explicit wildcard http_host=\"\": %v", err)
	}
	var smWild struct {
		HTTPHost *string `json:"http_host"`
	}
	if err := json.Unmarshal(wildPrep.Effective.Services["service-manager"].Config, &smWild); err != nil {
		t.Fatalf("unmarshal explicit wildcard service-manager: %v", err)
	}
	if smWild.HTTPHost == nil || *smWild.HTTPHost != "" {
		t.Fatalf("explicit http_host=\"\" was overwritten: got %v", smWild.HTTPHost)
	}

	if probeV6, v6Err := net.Listen("tcp6", "[::1]:0"); v6Err == nil {
		_ = probeV6.Close()
		v6Path := writeFlow(func(smCfg map[string]any) {
			smCfg["http_host"] = "::1"
		})
		v6DataDir := t.TempDir()
		rtV6Seed, err := StartEphemeral(ctx, Options{
			ConfigPath: v6Path,
			DataDir:    v6DataDir,
			Logger:     slog.New(slog.DiscardHandler),
			UIDir:      t.TempDir(),
			Version:    "test-v6-seed",
			Overrides:  PortOverrides{MetricsPort: -1},
		}, 4)
		if err != nil {
			t.Fatalf("StartEphemeral explicit ::1 seed: %v", err)
		}
		if err := rtV6Seed.WaitReady(ctx); err != nil {
			_ = rtV6Seed.Stop(context.Background())
			t.Fatalf("WaitReady explicit ::1 seed: %v", err)
		}
		stopCtxV6A, stopCancelV6A := context.WithTimeout(context.Background(), 15*time.Second)
		_ = rtV6Seed.Stop(stopCtxV6A)
		stopCancelV6A()

		// Warm restart on the ::1 stored KV snapshot preserves stored operator http_host="::1".
		rtV6Warm, err := StartEphemeral(ctx, Options{
			DataDir:   v6DataDir,
			Logger:    slog.New(slog.DiscardHandler),
			UIDir:     t.TempDir(),
			Version:   "test-v6-warm",
			Overrides: PortOverrides{MetricsPort: -1},
		}, 4)
		if err != nil {
			t.Fatalf("StartEphemeral warm ::1 store: %v", err)
		}
		defer func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer stopCancel()
			_ = rtV6Warm.Stop(stopCtx)
		}()
		if err := rtV6Warm.WaitReady(ctx); err != nil {
			t.Fatalf("WaitReady warm ::1 store: %v", err)
		}
		if !strings.HasPrefix(rtV6Warm.Endpoints().HTTPBaseURL, "http://[::1]:") {
			t.Fatalf("warm ::1 HTTPBaseURL = %q, want http://[::1]:...", rtV6Warm.Endpoints().HTTPBaseURL)
		}
		v6Conn, dErr := net.DialTimeout("tcp6", net.JoinHostPort("::1", strconv.Itoa(rtV6Warm.Endpoints().HTTPPort)), time.Second)
		if dErr != nil {
			t.Fatalf("expected stored operator http_host=::1 to listen on [::1]:%d, got %v", rtV6Warm.Endpoints().HTTPPort, dErr)
		}
		_ = v6Conn.Close()
	}
}

// spec: uxs-control / Guarded same-origin HTTP 0xB1 mission upload, download, and clear transfer service
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestRuntimeMissionHTTPEndpointsAndSKGProjection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	rt, err := StartEphemeral(ctx, Options{
		DataDir:   t.TempDir(),
		Logger:    slog.New(slog.DiscardHandler),
		Overrides: PortOverrides{MetricsPort: -1},
		UIDir:     t.TempDir(),
		Version:   "test-m5.3-mission",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rt.Stop(stopCtx)
	}()
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:   rt.Endpoints().MAVLinkUDPAddr,
		Vehicles:     3,
		KinematicsHz: 20.0,
		HeartbeatHz:  10.0,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	defer func() { _ = swarm.Stop(context.Background()) }()

	admitDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(admitDeadline) {
		if tgt, ok := rt.MAVLinkIngest().ActuationTarget(2); ok && tgt.Armed && tgt.HasAttitude {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	baseURL := rt.Endpoints().HTTPBaseURL
	postJSON := func(path, body string) (int, []byte) {
		t.Helper()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, strings.NewReader(body))
		if reqErr != nil {
			t.Fatalf("NewRequest %s: %v", path, reqErr)
		}
		req.Header.Set("Origin", baseURL)
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("POST %s: %v", path, doErr)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, raw
	}

	// 1. Body size caps at HTTP front door: >64 KiB upload -> 400 request_too_large; >16 KiB download -> 400 request_too_large.
	stBigUp, rawBigUp := postJSON(control.MissionUploadFrontDoorPath,
		`{"sysid":2,"vehicle_id":"`+strings.Repeat("x", control.MaxMissionUploadBodyBytes)+`","items":[]}`)
	if stBigUp != http.StatusBadRequest || !strings.Contains(string(rawBigUp), "request_too_large") {
		t.Fatalf(">64 KiB upload HTTP = (%d, %s), want 400 request_too_large", stBigUp, string(rawBigUp))
	}
	stBigDL, rawBigDL := postJSON(control.MissionDownloadFrontDoorPath,
		`{"sysid":2,"vehicle_id":"`+strings.Repeat("x", control.MaxControlBodyBytes)+`"}`)
	if stBigDL != http.StatusBadRequest || !strings.Contains(string(rawBigDL), "request_too_large") {
		t.Fatalf(">16 KiB download HTTP = (%d, %s), want 400 request_too_large", stBigDL, string(rawBigDL))
	}

	// 2. Upload 2-waypoint plan to Rover #2 over HTTP, verify download round-trip, run to completion, and verify 27-triple SKG state.
	roverSnap, ok := swarm.VehicleState(2)
	if !ok {
		t.Fatal("missing Rover #2 snapshot")
	}
	originLLA := [3]float64{37.7749, -122.4194, 10.0}
	lla0, _ := mocksitl.LocalNEDToLLA([3]float64{roverSnap.NED[0] + 2.2, roverSnap.NED[1], 0}, originLLA)
	lla1, _ := mocksitl.LocalNEDToLLA([3]float64{roverSnap.NED[0] + 4.4, roverSnap.NED[1], 0}, originLLA)
	wp0Lat, wp0Lon := int32(math.Round(lla0[0]*1e7)), int32(math.Round(lla0[1]*1e7))
	wp1Lat, wp1Lon := int32(math.Round(lla1[0]*1e7)), int32(math.Round(lla1[1]*1e7))

	upPayload := fmt.Sprintf(`{"sysid":2,"items":[{"lat_e7":%d,"lon_e7":%d,"alt_m":0,"yaw_deg":null},{"lat_e7":%d,"lon_e7":%d,"alt_m":0,"accept_radius_m":2.5,"yaw_deg":90.0}]}`,
		wp0Lat, wp0Lon, wp1Lat, wp1Lon)
	stUp, rawUp := postJSON(control.MissionUploadFrontDoorPath, upPayload)
	if stUp != http.StatusOK {
		t.Fatalf("POST /control/mission/upload = (%d, %s)", stUp, string(rawUp))
	}

	stDL, rawDL := postJSON(control.MissionDownloadFrontDoorPath, `{"sysid":2}`)
	if stDL != http.StatusOK {
		t.Fatalf("POST /control/mission/download = (%d, %s)", stDL, string(rawDL))
	}
	var dlEnv control.Envelope[control.MissionDownloadResult]
	if err := json.Unmarshal(rawDL, &dlEnv); err != nil || !dlEnv.OK || dlEnv.Result == nil || dlEnv.Result.Count != 2 {
		t.Fatalf("decode download result: (%+v, %v)", dlEnv, err)
	}
	if dlEnv.Result.Items[0].YawDeg != nil || dlEnv.Result.Items[1].YawDeg == nil || *dlEnv.Result.Items[1].YawDeg != 90.0 {
		t.Fatalf("unexpected downloaded yaw_deg values: %+v", dlEnv.Result.Items)
	}

	stStart, rawStart := postJSON(control.CommandFrontDoorPath, `{"sysid":2,"action":"mission-start"}`)
	if stStart != http.StatusOK {
		t.Fatalf("POST /control/command mission-start = (%d, %s)", stStart, string(rawStart))
	}

	roverTgt, _ := rt.MAVLinkIngest().ActuationTarget(2)
	queryMissionTriples := func() map[string]any {
		qBody, _ := json.Marshal(map[string]any{
			"query":     `query($id: String!) { entity(id: $id) { entity { triples { predicate object } } } }`,
			"variables": map[string]any{"id": roverTgt.EntityID},
		})
		_, rawQ := postJSON("/graph-gateway/graphql", string(qBody))
		var resp struct {
			Data struct {
				Entity *struct {
					Entity *struct {
						Triples []struct {
							Predicate string `json:"predicate"`
							Object    any    `json:"object"`
						} `json:"triples"`
					} `json:"entity"`
				} `json:"entity"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rawQ, &resp); err != nil || resp.Data.Entity == nil || resp.Data.Entity.Entity == nil {
			return nil
		}
		if len(resp.Data.Entity.Entity.Triples) != 27 {
			t.Fatalf("Rover #2 signal triple count = %d, want 27", len(resp.Data.Entity.Entity.Triples))
		}
		m := make(map[string]any, len(resp.Data.Entity.Entity.Triples))
		for _, tr := range resp.Data.Entity.Entity.Triples {
			m[tr.Predicate] = tr.Object
		}
		return m
	}

	compDeadline := time.Now().Add(8 * time.Second)
	completed := false
	for time.Now().Before(compDeadline) {
		tr := queryMissionTriples()
		if tr != nil && tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateComplete &&
			fmt.Sprint(tr[uxsvocab.PredicateMissionReachedSeq]) == "1" {
			completed = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !completed {
		t.Fatalf("Rover #2 did not reach mission complete + reachedseq=1 in SKG: last=%v", queryMissionTriples())
	}

	stClear, rawClear := postJSON(control.MissionClearFrontDoorPath, `{"sysid":2}`)
	if stClear != http.StatusOK {
		t.Fatalf("POST /control/mission/clear = (%d, %s)", stClear, string(rawClear))
	}
	clearDeadline := time.Now().Add(4 * time.Second)
	cleared := false
	for time.Now().Before(clearDeadline) {
		tr := queryMissionTriples()
		if tr != nil && tr[uxsvocab.PredicateMissionState] == uxsvocab.MissionStateNoMission &&
			fmt.Sprint(tr[uxsvocab.PredicateMissionTotal]) == "65535" &&
			fmt.Sprint(tr[uxsvocab.PredicateMissionReachedSeq]) == "-1" {
			cleared = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !cleared {
		t.Fatalf("Rover #2 did not project cleared no-mission/65535/-1 in SKG: last=%v", queryMissionTriples())
	}
}
