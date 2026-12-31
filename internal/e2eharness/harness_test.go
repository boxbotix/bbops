package e2eharness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/e2eharness"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/mocksitl"
	"github.com/gorilla/websocket"
)

// spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
func TestEulerAndGeodesyOraclesAndValidation(t *testing.T) {
	// Independent 3x3 ZYX rotation matrix oracle: R = Rz(yaw) * Ry(pitch) * Rx(roll)
	// applied to body forward [1, 0, 0]^T must equal quaternion rotation q * [0, 1, 0, 0] * q*.
	cases := [][3]float64{
		{0, 0, 0},
		{14, -8, 132},
		{-25, 19, 270},
		{3, 1, 90},
	}
	for _, tc := range cases {
		rollRad := tc[0] * math.Pi / 180.0
		pitchRad := tc[1] * math.Pi / 180.0
		yawRad := tc[2] * math.Pi / 180.0

		wantNorth := math.Cos(yawRad) * math.Cos(pitchRad)
		wantEast := math.Sin(yawRad) * math.Cos(pitchRad)
		wantDown := -math.Sin(pitchRad)
		_ = rollRad

		q := mocksitl.EulerZYXDegToQuaternion(tc[0], tc[1], tc[2])
		w, x, y, z := float64(q[0]), float64(q[1]), float64(q[2]), float64(q[3])
		norm := math.Sqrt(w*w + x*x + y*y + z*z)
		if math.Abs(norm-1.0) > 1e-5 {
			t.Fatalf("quaternion norm for %v = %v, want 1.0", tc, norm)
		}

		// Rotate body X=[1,0,0] to NED via q * (0, 1, 0, 0) * q_conj:
		gotNorth := 1.0 - 2.0*(y*y+z*z)
		gotEast := 2.0 * (x*y + w*z)
		gotDown := 2.0 * (x*z - w*y)
		if math.Abs(gotNorth-wantNorth) > 1e-5 || math.Abs(gotEast-wantEast) > 1e-5 || math.Abs(gotDown-wantDown) > 1e-5 {
			t.Fatalf("rotated forward vector for %v = [%v,%v,%v], want [%v,%v,%v]",
				tc, gotNorth, gotEast, gotDown, wantNorth, wantEast, wantDown)
		}

		// Rotate body Y=[0,1,0] to NED to verify roll dependence as well:
		sr, cr := math.Sin(rollRad), math.Cos(rollRad)
		sp, cp := math.Sin(pitchRad), math.Cos(pitchRad)
		sy, cy := math.Sin(yawRad), math.Cos(yawRad)
		wantRightNorth := cy*sp*sr - sy*cr
		wantRightEast := sy*sp*sr + cy*cr
		wantRightDown := cp * sr
		gotRightNorth := 2.0 * (x*y - w*z)
		gotRightEast := 1.0 - 2.0*(x*x+z*z)
		gotRightDown := 2.0 * (y*z + w*x)
		if math.Abs(gotRightNorth-wantRightNorth) > 1e-5 ||
			math.Abs(gotRightEast-wantRightEast) > 1e-5 ||
			math.Abs(gotRightDown-wantRightDown) > 1e-5 {
			t.Fatalf("rotated right vector for %v = [%v,%v,%v], want [%v,%v,%v]",
				tc, gotRightNorth, gotRightEast, gotRightDown, wantRightNorth, wantRightEast, wantRightDown)
		}
	}

	origin := [3]float64{37.7749, -122.4194, 10.0}
	lla, err := mocksitl.LocalNEDToLLA([3]float64{100.0, 200.0, -50.0}, origin)
	if err != nil {
		t.Fatalf("LocalNEDToLLA valid: %v", err)
	}
	if lla[0] <= origin[0] || lla[1] <= origin[1] || math.Abs(lla[2]-60.0) > 1e-6 {
		t.Fatalf("LocalNEDToLLA([100,200,-50]) = %v, expected NE offset and alt=60m", lla)
	}
	if _, badErr := mocksitl.LocalNEDToLLA([3]float64{0, 0, 0}, [3]float64{95.0, 0, 0}); badErr == nil {
		t.Fatal("expected LocalNEDToLLA to reject out-of-bounds origin latitude")
	}
	if _, badNedErr := mocksitl.LocalNEDToLLA([3]float64{math.NaN(), 0, 0}, origin); badNedErr == nil {
		t.Fatal("expected LocalNEDToLLA to reject NaN NED component")
	}

	// Missing UIDir / missing index.html must fail closed before starting runtime.
	if _, err := e2eharness.StartStack(context.Background(), e2eharness.Options{}); err == nil {
		t.Fatal("expected StartStack with empty UIDir to fail")
	}
	emptyDir := t.TempDir()
	if _, err := e2eharness.StartStack(context.Background(), e2eharness.Options{UIDir: emptyDir}); err == nil {
		t.Fatal("expected StartStack without index.html to fail")
	}

	badSeeds := []e2eharness.ExternalContactSeed{
		{ID: "boxbotix.local.robotics.uxs.vehicle.1", Title: "Not COP", Latitude: 37.7, Longitude: -122.4},
		{ID: "boxbotix.local.sensor.cop.vessel.1", Title: "   ", Latitude: 37.7, Longitude: -122.4},
		{ID: "boxbotix.local.sensor.cop.vessel.1", Title: "Bad Lat", Latitude: 91.0, Longitude: -122.4},
		{ID: "boxbotix.local.sensor.cop.vessel.1", Title: "Bad Lon", Latitude: 37.7, Longitude: -181.0},
	}
	for i, seed := range badSeeds {
		if err := seed.Validate(); err == nil {
			t.Fatalf("badSeeds[%d] (%+v) unexpectedly passed Validate()", i, seed)
		}
	}
}

// spec: cop-ui / Full-stack headless browser COP end-to-end verification and visual legibility
func TestStartStackStreamsMultiDomainTelemetryEdgesAndPathSearch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	const wantIndex = "<!doctype html><title>bbops E2E</title>"
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte(wantIndex), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	stack, err := e2eharness.StartStack(ctx, e2eharness.Options{
		UIDir:             uiDir,
		TelemetryInterval: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StartStack: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		if stopErr := stack.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})

	info := stack.Info()
	if !info.Ready || !strings.HasPrefix(info.BaseURL, "http://127.0.0.1:") {
		t.Fatalf("unexpected StackInfo: %+v", info)
	}

	// Verify front-door static UI serving.
	resp, err := http.Get(info.BaseURL + "/") //nolint:noctx
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != wantIndex {
		t.Fatalf("GET / = %d %q, want 200 %q", resp.StatusCode, string(body), wantIndex)
	}

	// Verify WS #1 (/ws/telemetry) receives live frames and Lane 3 transitions via PulseCRSFOverride + EmitStatusText.
	wsBase := strings.Replace(info.BaseURL, "http://", "ws://", 1)
	telConn, telHTTPResp, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/telemetry", http.Header{
		"Origin": []string{info.BaseURL},
	})
	if telHTTPResp != nil && telHTTPResp.Body != nil {
		_ = telHTTPResp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial /ws/telemetry: %v", err)
	}
	defer func() { _ = telConn.Close() }()

	if err := stack.PulseCRSFOverride(99); err == nil {
		t.Fatal("expected PulseCRSFOverride(99) to reject unknown sysid")
	}
	if err := stack.EmitStatusText(1, 3, ""); err == nil {
		t.Fatal("expected EmitStatusText with empty text to fail")
	}
	if err := stack.PulseCRSFOverride(1); err != nil {
		t.Fatalf("PulseCRSFOverride(1): %v", err)
	}
	if err := stack.EmitStatusText(3, 4, "CROSS CURRENT DRIFT"); err != nil {
		t.Fatalf("EmitStatusText(3): %v", err)
	}

	sawAuthorityEvent := false
	sawStatusTextEvent := false
	sawBoatKinematics := false
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && (!sawAuthorityEvent || !sawStatusTextEvent || !sawBoatKinematics) {
		_ = telConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, raw, readErr := telConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/telemetry: %v", readErr)
		}
		var env struct {
			Type    string          `json:"type"`
			Subject string          `json:"subject"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || env.Type != "data" {
			continue
		}
		if strings.HasPrefix(env.Subject, "bbops.telemetry.events.") {
			var ev mavlink.TransitionEvent
			if err := json.Unmarshal(env.Payload, &ev); err != nil {
				t.Fatalf("decode TransitionEvent: %v", err)
			}
			if ev.SysID == 1 && ev.Kind == mavlink.EventKindHeartbeatEdge && ev.Authority == "direct-crsf-override" {
				sawAuthorityEvent = true
			}
			if ev.SysID == 3 && ev.Kind == mavlink.EventKindStatusText && ev.StatusText != nil && ev.StatusText.Text == "CROSS CURRENT DRIFT" {
				sawStatusTextEvent = true
			}
		} else if strings.HasPrefix(env.Subject, "bbops.telemetry.") {
			var tf mavlink.TelemetryFrame
			if err := json.Unmarshal(env.Payload, &tf); err == nil && tf.SysID == 3 && tf.HasLocalPos && tf.NEDVel[0] > 0.3 && tf.NEDVel[0] < 1.0 && tf.NEDVel[1] > 1.0 {
				sawBoatKinematics = true
			}
		}
	}
	if !sawAuthorityEvent || !sawStatusTextEvent || !sawBoatKinematics {
		t.Fatalf("missing expected WS1 frames: authority=%v statustext=%v boatKinematics=%v",
			sawAuthorityEvent, sawStatusTextEvent, sawBoatKinematics)
	}

	// Verify exact GraphQL pathSearch query shape used by ui/src/lib/graphql.ts.
	gqlReq, err := json.Marshal(map[string]any{
		"query": `query PathSearch($startEntity: String!, $direction: String!, $maxDepth: Int!, $maxNodes: Int) {
			pathSearch(startEntity: $startEntity, direction: $direction, maxDepth: $maxDepth, maxNodes: $maxNodes) {
				entities { id depth }
				paths { from predicate to }
				truncated
			}
		}`,
		"variables": map[string]any{
			"startEntity": info.Vehicles.Quadcopter,
			"direction":   "both",
			"maxDepth":    2,
			"maxNodes":    50,
		},
	})
	if err != nil {
		t.Fatalf("marshal GraphQL query: %v", err)
	}
	gqlResp, err := http.Post(info.BaseURL+"/graph-gateway/graphql", "application/json", bytes.NewReader(gqlReq)) //nolint:noctx
	if err != nil {
		t.Fatalf("POST /graph-gateway/graphql: %v", err)
	}
	gqlRaw, _ := io.ReadAll(gqlResp.Body)
	_ = gqlResp.Body.Close()
	if gqlResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /graph-gateway/graphql = %d %s", gqlResp.StatusCode, string(gqlRaw))
	}
	var gqlOut struct {
		Data struct {
			PathSearch *struct {
				Entities []struct {
					ID    string `json:"id"`
					Depth int    `json:"depth"`
				} `json:"entities"`
				Paths [][]struct {
					From      string `json:"from"`
					Predicate string `json:"predicate"`
					To        string `json:"to"`
				} `json:"paths"`
				Truncated bool `json:"truncated"`
			} `json:"pathSearch"`
		} `json:"data"`
		Errors []struct{ Message string } `json:"errors"`
	}
	if err := json.Unmarshal(gqlRaw, &gqlOut); err != nil {
		t.Fatalf("decode pathSearch response %s: %v", string(gqlRaw), err)
	}
	if len(gqlOut.Errors) > 0 || gqlOut.Data.PathSearch == nil || len(gqlOut.Data.PathSearch.Paths) == 0 {
		t.Fatalf("unexpected pathSearch response: %s", string(gqlRaw))
	}

	obs := time.Date(2030, 1, 15, 12, 0, 0, 0, time.UTC)
	rec := obs.Add(12500 * time.Millisecond)
	exp := obs.Add(5 * time.Minute)
	unc := 14.5
	if err := stack.UpsertExternalContact(ctx, e2eharness.ExternalContactSeed{
		ID:                info.Org + "." + info.Platform + ".sensor.cop.vessel.delayed-check",
		Title:             "Delayed Check Contact",
		ContactType:       "cargo-vessel",
		Source:            "ais-test",
		FeedStatus:        "degraded",
		Latitude:          37.772,
		Longitude:         -122.423,
		ObservedAt:        &obs,
		ReceivedAt:        &rec,
		ExpiresAt:         &exp,
		UncertaintyMeters: &unc,
	}); err != nil {
		t.Fatalf("UpsertExternalContact full provenance: %v", err)
	}

	if _, err := stack.SpawnCollidingPeer(ctx, 0); err == nil {
		t.Fatal("expected SpawnCollidingPeer(0) to reject sysid < 1")
	}
	if _, err := stack.SpawnCollidingPeer(ctx, 255); err == nil {
		t.Fatal("expected SpawnCollidingPeer(255) to reject sysid > 254")
	}
	collidingID, err := stack.SpawnCollidingPeer(ctx, 1)
	if err != nil {
		t.Fatalf("SpawnCollidingPeer(1): %v", err)
	}
	if collidingID == "" || collidingID == info.Vehicles.Quadcopter ||
		!strings.HasPrefix(collidingID, info.Org+"."+info.Platform+".robotics.uxs.vehicle.v4-127-0-0-1-p") ||
		!strings.HasSuffix(collidingID, "-s1") {
		t.Fatalf("SpawnCollidingPeer(1) = %q, expected distinct endpoint-qualified vehicle.v4-127-0-0-1-p*-s1 entity (primary=%q)",
			collidingID, info.Vehicles.Quadcopter)
	}
}

// spec: uxs-control / Pin-on-admission MAVLink v2 UDP command egress and 1 Hz GCS liveness
// spec: uxs-control / Lease-bound at-most-once #84 velocity teleop with LinkTier and authority safety gates
// spec: uxs-control / ADR-111 non-retrying #76 COMMAND_LONG execution, #77 COMMAND_ACK correlation, and preemption
func TestStackClosedLoopActuationTeleopDeadmanAndSITLFaults(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html><title>bbops</title>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	stack, err := e2eharness.StartStack(ctx, e2eharness.Options{
		UIDir:             uiDir,
		TelemetryInterval: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StartStack: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = stack.Stop(stopCtx)
	})

	info := stack.Info()
	wsBase := strings.Replace(info.BaseURL, "http://", "ws://", 1)

	telConn, telHTTP, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/telemetry", http.Header{"Origin": []string{info.BaseURL}})
	if telHTTP != nil && telHTTP.Body != nil {
		_ = telHTTP.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial /ws/telemetry: %v", err)
	}
	defer func() { _ = telConn.Close() }()

	graphConn, graphHTTP, err := websocket.DefaultDialer.DialContext(ctx, wsBase+"/ws/graph", http.Header{"Origin": []string{info.BaseURL}})
	if graphHTTP != nil && graphHTTP.Body != nil {
		_ = graphHTTP.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial /ws/graph: %v", err)
	}
	defer func() { _ = graphConn.Close() }()

	postJSON := func(route, body string) (int, []byte) {
		t.Helper()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, info.BaseURL+route, strings.NewReader(body))
		if reqErr != nil {
			t.Fatalf("NewRequest(%s): %v", route, reqErr)
		}
		req.Header.Set("Origin", info.BaseURL)
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("POST %s: %v", route, doErr)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, raw
	}

	// 1. Switch Quadcopter (#1) from startup CompanionAutonomous into CompanionTeleop via Hold Position,
	//    observe stationary baseline NED North, then engage #84 velocity teleop and verify GCS #0 HEARTBEAT + NED motion.
	holdStatus, holdRaw := postJSON("/control/command", `{"sysid":1,"action":"hold-position"}`)
	if holdStatus != http.StatusOK {
		t.Fatalf("POST hold-position = %d %s", holdStatus, string(holdRaw))
	}
	sawTeleopAuthority := false
	baselineNorth := 0.0
	haveBaselineNorth := false
	prepDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(prepDeadline) && (!sawTeleopAuthority || !haveBaselineNorth) {
		_ = telConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, raw, readErr := telConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/telemetry prep: %v", readErr)
		}
		var env struct {
			Subject string          `json:"subject"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if strings.HasPrefix(env.Subject, "bbops.telemetry.events.") {
			var ev mavlink.TransitionEvent
			if json.Unmarshal(env.Payload, &ev) == nil && ev.SysID == 1 && ev.Authority == "companion-teleop" && ev.CompanionMode == "hold-position" {
				sawTeleopAuthority = true
			}
		} else if sawTeleopAuthority && strings.HasPrefix(env.Subject, "bbops.telemetry.") {
			var tf mavlink.TelemetryFrame
			if json.Unmarshal(env.Payload, &tf) == nil && tf.SysID == 1 && tf.HasLocalPos {
				baselineNorth = tf.NEDXYZ[0]
				haveBaselineNorth = true
			}
		}
	}
	if !sawTeleopAuthority || !haveBaselineNorth {
		t.Fatalf("hold-position prep before teleop: sawTeleopAuthority=%v haveBaselineNorth=%v", sawTeleopAuthority, haveBaselineNorth)
	}

	for range 4 {
		status, raw := postJSON("/control/teleop", `{"sysid":1,"frame":"local-ned","vx":4.0,"vy":0,"vz":0,"yaw_rate":0,"engage":true}`)
		if status != http.StatusOK {
			t.Fatalf("POST /control/teleop = %d %s", status, string(raw))
		}
		time.Sleep(60 * time.Millisecond)
	}
	if gotHB := stack.GCSHeartbeatCount(1); gotHB < 1 {
		t.Fatalf("GCSHeartbeatCount(1) = %d, want >= 1", gotHB)
	}

	movedNorth := false
	moveDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(moveDeadline) && !movedNorth {
		_ = telConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, raw, readErr := telConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/telemetry: %v", readErr)
		}
		var env struct {
			Subject string          `json:"subject"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(raw, &env) == nil && strings.HasPrefix(env.Subject, "bbops.telemetry.") && !strings.HasPrefix(env.Subject, "bbops.telemetry.events.") {
			var tf mavlink.TelemetryFrame
			if json.Unmarshal(env.Payload, &tf) == nil && tf.SysID == 1 && tf.HasLocalPos && tf.NEDXYZ[0] > baselineNorth+0.4 {
				movedNorth = true
			}
		}
	}
	if !movedNorth {
		t.Fatalf("expected Quadcopter (#1) NED North position to advance > +0.4 m beyond baseline %.3f under #84 velocity teleop", baselineNorth)
	}

	// 2. Inject MAV_CMD_USER_1 350ms companion blackout on sitl-local Quadcopter (#1) -> mcu-failsafe -> restored companion-teleop.
	status, raw := postJSON("/control/command", `{"sysid":1,"action":"sitl-companion-blackout","param1":250}`)
	if status != http.StatusOK {
		t.Fatalf("POST sitl-companion-blackout = %d %s", status, string(raw))
	}
	sawFailsafe := false
	sawRecovered := false
	faultDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(faultDeadline) && (!sawFailsafe || !sawRecovered) {
		_ = telConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, wsRaw, readErr := telConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/telemetry fault: %v", readErr)
		}
		var env struct {
			Subject string          `json:"subject"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(wsRaw, &env) == nil && strings.HasPrefix(env.Subject, "bbops.telemetry.events.") {
			var ev mavlink.TransitionEvent
			if json.Unmarshal(env.Payload, &ev) == nil && ev.SysID == 1 && ev.Kind == mavlink.EventKindHeartbeatEdge {
				if ev.Authority == "mcu-failsafe" {
					sawFailsafe = true
				} else if sawFailsafe && ev.Authority == "companion-teleop" {
					sawRecovered = true
				}
			}
		}
	}
	if !sawFailsafe || !sawRecovered {
		t.Fatalf("SITL blackout edges: sawFailsafe=%v sawRecovered=%v", sawFailsafe, sawRecovered)
	}

	// 3. Dropped #77 COMMAND_ACK on disarm (pr58-control-simplification D2):
	// verify command enters and stays commit_unknown while vehicle entity updates to disarmed separately,
	// and a subsequent acknowledged arm reaches confirmed with ackresult=0.
	if err := stack.SetDropCommandAck(1, 1); err != nil {
		t.Fatalf("SetDropCommandAck: %v", err)
	}
	status, cmdRaw := postJSON("/control/command", `{"sysid":1,"action":"disarm"}`)
	if status != http.StatusOK {
		t.Fatalf("POST disarm = %d %s", status, string(cmdRaw))
	}
	var cmdOut struct {
		Result struct {
			CommandID string `json:"command_id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(cmdRaw, &cmdOut); err != nil || cmdOut.Result.CommandID == "" {
		t.Fatalf("decode disarm response: %s err=%v", string(cmdRaw), err)
	}

	sawUnknown := false
	unknownDetail := ""
	sawVehicleDisarmed := false
	graphDeadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(graphDeadline) && (!sawUnknown || !sawVehicleDisarmed) {
		_ = graphConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, gRaw, readErr := graphConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/graph: %v", readErr)
		}
		var gEnv struct {
			Type    string `json:"type"`
			Key     string `json:"key"`
			Payload struct {
				Triples []struct {
					Predicate string `json:"predicate"`
					Object    any    `json:"object"`
				} `json:"triples"`
			} `json:"payload"`
		}
		if json.Unmarshal(gRaw, &gEnv) != nil || gEnv.Type != "put" {
			continue
		}
		switch gEnv.Key {
		case cmdOut.Result.CommandID:
			for _, tr := range gEnv.Payload.Triples {
				switch tr.Predicate {
				case "uxs.command.phase":
					if tr.Object == "commit_unknown" {
						sawUnknown = true
					}
					if tr.Object == "confirmed" {
						t.Fatalf("dropped-ACK disarm falsely promoted to confirmed without #77 COMMAND_ACK")
					}
				case "uxs.command.detail":
					if s, ok := tr.Object.(string); ok {
						unknownDetail = s
					}
				}
			}
		case info.Vehicles.Quadcopter:
			for _, tr := range gEnv.Payload.Triples {
				if tr.Predicate == "uxs.health.armed" && tr.Object == false {
					sawVehicleDisarmed = true
				}
			}
		}
	}
	if !sawUnknown || !sawVehicleDisarmed {
		t.Fatalf("dropped-ACK separation on /ws/graph: sawUnknown=%v sawVehicleDisarmed=%v", sawUnknown, sawVehicleDisarmed)
	}
	if unknownDetail != "Command acceptance unknown. Vehicle state is shown separately." {
		t.Fatalf("commit_unknown detail = %q, want %q", unknownDetail, "Command acceptance unknown. Vehicle state is shown separately.")
	}

	// Re-arm vehicle 1 (same cmdID=400 pool as unacknowledged disarm -> enters commit_unknown due to #77 pool ambiguity while vehicle arms),
	// then issue distinct-cmdID mode-teleop (cmdID=176) which reaches confirmed with ackresult == 0!
	status, armRaw := postJSON("/control/command", `{"sysid":1,"action":"arm"}`)
	if status != http.StatusOK {
		t.Fatalf("POST arm = %d %s", status, string(armRaw))
	}
	var armOut struct {
		Result struct {
			CommandID string `json:"command_id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(armRaw, &armOut); err != nil || armOut.Result.CommandID == "" {
		t.Fatalf("decode arm response: %s err=%v", string(armRaw), err)
	}
	sawArmUnknown := false
	sawVehicleArmedAgain := false
	graphDeadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(graphDeadline) && (!sawArmUnknown || !sawVehicleArmedAgain) {
		_ = graphConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, gRaw, readErr := graphConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/graph arm: %v", readErr)
		}
		var gEnv struct {
			Type    string `json:"type"`
			Key     string `json:"key"`
			Payload struct {
				Triples []struct {
					Predicate string `json:"predicate"`
					Object    any    `json:"object"`
				} `json:"triples"`
			} `json:"payload"`
		}
		if json.Unmarshal(gRaw, &gEnv) != nil || gEnv.Type != "put" {
			continue
		}
		switch gEnv.Key {
		case cmdOut.Result.CommandID:
			for _, tr := range gEnv.Payload.Triples {
				if tr.Predicate == "uxs.command.phase" && tr.Object == "confirmed" {
					t.Fatalf("dropped-ACK disarm promoted to confirmed during subsequent activity")
				}
			}
		case armOut.Result.CommandID:
			for _, tr := range gEnv.Payload.Triples {
				if tr.Predicate == "uxs.command.phase" {
					if tr.Object == "commit_unknown" {
						sawArmUnknown = true
					}
					if tr.Object == "confirmed" {
						t.Fatalf("same-cmdID arm after unacknowledged disarm falsely confirmed")
					}
				}
			}
		case info.Vehicles.Quadcopter:
			for _, tr := range gEnv.Payload.Triples {
				if tr.Predicate == "uxs.health.armed" && tr.Object == true {
					sawVehicleArmedAgain = true
				}
			}
		}
	}
	if !sawArmUnknown || !sawVehicleArmedAgain {
		t.Fatalf("same-cmdID arm ambiguity + vehicle re-arm: sawArmUnknown=%v sawVehicleArmedAgain=%v", sawArmUnknown, sawVehicleArmedAgain)
	}

	status, modeRaw := postJSON("/control/command", `{"sysid":1,"action":"mode-teleop"}`)
	if status != http.StatusOK {
		t.Fatalf("POST mode-teleop = %d %s", status, string(modeRaw))
	}
	var modeOut struct {
		Result struct {
			CommandID string `json:"command_id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(modeRaw, &modeOut); err != nil || modeOut.Result.CommandID == "" {
		t.Fatalf("decode mode-teleop response: %s err=%v", string(modeRaw), err)
	}
	sawModeConfirmed := false
	modeAckResult := -999
	graphDeadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(graphDeadline) && !sawModeConfirmed {
		_ = graphConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, gRaw, readErr := graphConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/graph mode-teleop: %v", readErr)
		}
		var gEnv struct {
			Type    string `json:"type"`
			Key     string `json:"key"`
			Payload struct {
				Triples []struct {
					Predicate string `json:"predicate"`
					Object    any    `json:"object"`
				} `json:"triples"`
			} `json:"payload"`
		}
		if json.Unmarshal(gRaw, &gEnv) != nil || gEnv.Type != "put" {
			continue
		}
		if gEnv.Key == modeOut.Result.CommandID {
			for _, tr := range gEnv.Payload.Triples {
				switch tr.Predicate {
				case "uxs.command.phase":
					if tr.Object == "confirmed" {
						sawModeConfirmed = true
					}
				case "uxs.command.ackresult":
					if v, ok := tr.Object.(float64); ok {
						modeAckResult = int(v)
					}
				}
			}
		}
	}
	if !sawModeConfirmed || modeAckResult != 0 {
		t.Fatalf("acknowledged mode-teleop on /ws/graph: sawConfirmed=%v ackresult=%d, want true, 0", sawModeConfirmed, modeAckResult)
	}

	// 4. Default-current SurfaceBoat #3 completes a 2-leg (East cross-current + South head-current) 2D survey
	// on e2eharness without any sitl-cross-current override (#173):
	if err := stack.SetVehicleLinkTier(3, "sitl-local"); err != nil {
		t.Fatalf("SetVehicleLinkTier(3, sitl-local): %v", err)
	}
	if err := stack.SetVehicleLocalKinematics(3, [3]float64{0, 0, 0}, [3]float64{0, 0, 0}); err != nil {
		t.Fatalf("SetVehicleLocalKinematics(3): %v", err)
	}
	sawBoatSITL := false
	graphDeadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(graphDeadline) && !sawBoatSITL {
		_ = graphConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, gRaw, readErr := graphConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/graph boat sitl-local: %v", readErr)
		}
		var gEnv struct {
			Type    string `json:"type"`
			Key     string `json:"key"`
			Payload struct {
				Triples []struct {
					Predicate string `json:"predicate"`
					Object    any    `json:"object"`
				} `json:"triples"`
			} `json:"payload"`
		}
		if json.Unmarshal(gRaw, &gEnv) == nil && gEnv.Type == "put" && gEnv.Key == info.Vehicles.SurfaceBoat {
			for _, tr := range gEnv.Payload.Triples {
				if tr.Predicate == "uxs.link.tier" && tr.Object == "sitl-local" {
					sawBoatSITL = true
				}
			}
		}
	}
	if !sawBoatSITL {
		t.Fatal("SurfaceBoat #3 did not converge to sitl-local on /ws/graph")
	}

	harnessOrigin := [3]float64{37.7749, -122.4194, 10.0}
	wpEastLLA, err := mocksitl.LocalNEDToLLA([3]float64{0, 6, 0}, harnessOrigin)
	if err != nil {
		t.Fatalf("LocalNEDToLLA East: %v", err)
	}
	wpSouthLLA, err := mocksitl.LocalNEDToLLA([3]float64{-6, 6, 0}, harnessOrigin)
	if err != nil {
		t.Fatalf("LocalNEDToLLA South: %v", err)
	}
	uploadPayload, err := json.Marshal(map[string]any{
		"sysid": 3,
		"items": []map[string]any{
			{
				"lat_e7": int32(math.Round(wpEastLLA[0] * 1e7)),
				"lon_e7": int32(math.Round(wpEastLLA[1] * 1e7)),
				"alt_m":  0,
			},
			{
				"lat_e7": int32(math.Round(wpSouthLLA[0] * 1e7)),
				"lon_e7": int32(math.Round(wpSouthLLA[1] * 1e7)),
				"alt_m":  0,
			},
		},
	})
	if err != nil {
		t.Fatalf("Marshal mission upload: %v", err)
	}
	status, upRaw := postJSON("/control/mission/upload", string(uploadPayload))
	if status != http.StatusOK {
		t.Fatalf("POST /control/mission/upload boat = %d %s", status, string(upRaw))
	}
	status, startRaw := postJSON("/control/command", `{"sysid":3,"action":"mission-start"}`)
	if status != http.StatusOK {
		t.Fatalf("POST mission-start boat = %d %s", status, string(startRaw))
	}

	sawBoatComplete := false
	sawBoatReachedLast := false
	graphDeadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(graphDeadline) && (!sawBoatComplete || !sawBoatReachedLast) {
		_ = graphConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, gRaw, readErr := graphConn.ReadMessage()
		if readErr != nil {
			t.Fatalf("read /ws/graph boat survey completion: %v", readErr)
		}
		var gEnv struct {
			Type    string `json:"type"`
			Key     string `json:"key"`
			Payload struct {
				Triples []struct {
					Predicate string `json:"predicate"`
					Object    any    `json:"object"`
				} `json:"triples"`
			} `json:"payload"`
		}
		if json.Unmarshal(gRaw, &gEnv) != nil || gEnv.Type != "put" || gEnv.Key != info.Vehicles.SurfaceBoat {
			continue
		}
		for _, tr := range gEnv.Payload.Triples {
			switch tr.Predicate {
			case "uxs.mission.state":
				if tr.Object == "complete" {
					sawBoatComplete = true
				}
			case "uxs.mission.reachedseq":
				if v, ok := tr.Object.(float64); ok && int(v) == 1 {
					sawBoatReachedLast = true
				}
			}
		}
	}
	if !sawBoatComplete || !sawBoatReachedLast {
		t.Fatalf("default-current SurfaceBoat #3 survey on e2eharness: sawComplete=%v sawReachedLast=%v", sawBoatComplete, sawBoatReachedLast)
	}
}
