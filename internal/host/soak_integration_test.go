package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
)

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

	// Dial same-origin WS #1 (/ws/telemetry) and WS #2 (/ws/graph) before starting mock-sitl.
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
	wsStop := make(chan struct{})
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
			var env struct {
				Type   string `json:"type"`
				Bucket string `json:"bucket"`
				Key    string `json:"key"`
			}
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
		close(wsStop)
		_ = telConn.Close()
		_ = graphConn.Close()
		wsWg.Wait()
	}()

	swarm, err := mocksitl.Start(ctx, mocksitl.Config{
		TargetAddr:            endpoints.MAVLinkUDPAddr,
		Vehicles:              3,
		KinematicsHz:          20,
		HeartbeatHz:           2,
		DeadmanTimeout:        300 * time.Millisecond,
		EmitInitialStatusText: true,
	})
	if err != nil {
		t.Fatalf("mocksitl.Start: %v", err)
	}
	defer func() { _ = swarm.Stop(context.Background()) }()

	platform := rt.Platform()
	wantIDs := make([]string, 3)
	for i := 0; i < 3; i++ {
		id, idErr := uxsvocab.VehicleEntityID(platform.Org, platform.Platform, uint8(i+1))
		if idErr != nil {
			t.Fatalf("VehicleEntityID(%d): %v", i+1, idErr)
		}
		wantIDs[i] = id
	}

	// 1. Verify WS #1 telemetry + statustext and WS #2 ENTITY_STATES puts + synced.
	waitForCondition(t, 10*time.Second, "WS #1 and WS #2 deliver all 3 mock-sitl vehicles", func() bool {
		wsMu.Lock()
		defer wsMu.Unlock()
		if !seenGraphSynced || seenEventKinds["statustext"] < 3 {
			return false
		}
		for i, id := range wantIDs {
			subj := fmt.Sprintf("bbops.telemetry.%d", i+1)
			if seenTelSys[subj] < 2 || !seenGraphEntities[id] {
				return false
			}
		}
		return true
	})

	// 2. Query GraphQL for SurfaceBoat (#3) and assert 23 predicates, signal profile, and crabbing drift.
	gqlURL := baseURL + "/graph-gateway/graphql"
	waitForCondition(t, 10*time.Second, "GraphQL returns crabbing SurfaceBoat #3 with 23 triples", func() bool {
		triples, ok := queryEntityTriples(ctx, gqlURL, wantIDs[2])
		if !ok || len(triples) != 23 {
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
		return hOK && vxOK && vyOK && math.Abs(hdg-90.0) < 0.5 && vx > 1.0 && vy > 2.0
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

	submitCommandAndAwaitConfirmed := func(req control.CommandRequest) string {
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
		waitForCondition(t, 5*time.Second, fmt.Sprintf("command %s (%s) confirmed in ENTITY_STATES", cmdID, req.Action), func() bool {
			triples, ok := queryEntityTriples(ctx, gqlURL, cmdID)
			return ok && triples[control.PredicateCommandPhase] == control.PhaseConfirmed
		})
		return cmdID
	}

	// 3. #84 velocity teleop on Quadcopter (#1) + server lease expiry / 300ms deadman clamp.
	status, teleopBody := postControl(control.TeleopFrontDoorPath, map[string]any{
		"sysid":    1,
		"frame":    control.FrameLocalNED,
		"vx":       3.5,
		"vy":       -1.0,
		"vz":       0.0,
		"yaw_rate": 0.15,
		"engage":   true,
	})
	if status != http.StatusOK {
		t.Fatalf("POST /control/teleop status=%d body=%s", status, string(teleopBody))
	}
	waitForCondition(t, 3*time.Second, "mock-sitl Quadcopter #1 applies #84 velocity setpoint and receives GCS heartbeat", func() bool {
		st, ok := swarm.VehicleState(1)
		return ok && st.TeleopActive && st.GCSHeartbeatCount > 0 && math.Abs(st.Vel[0]-3.5) < 1e-3
	})
	// Stop sending nudges and verify bbops lease expiry + vehicle zeroing.
	waitForCondition(t, 3*time.Second, "Quadcopter #1 velocity returns to zero after teleop silence", func() bool {
		st, ok := swarm.VehicleState(1)
		return ok && !st.TeleopActive && st.Vel == [3]float64{}
	})

	// 4. #76 DO_SET_MODE (mode-autonomous) on Rover (#2) verifies f32-exact 0xB1 word loopback.
	submitCommandAndAwaitConfirmed(control.CommandRequest{
		SysID:  2,
		Action: control.ActionModeAutonomous,
	})
	waitForCondition(t, 3*time.Second, "Rover #2 switches to companion-autonomous", func() bool {
		st, ok := swarm.VehicleState(2)
		return ok && st.Mode == mavcodec.ModeAutonomousVelocity && st.Authority == mavcodec.AuthorityCompanionAutonomous
	})

	// 5. #76 MAV_CMD_USER_1 fault-injection loopback: blackout, CRSF override, and cross-current.
	submitCommandAndAwaitConfirmed(control.CommandRequest{
		SysID:  1,
		Action: control.ActionSITLCompanionBlackout,
		Param1: 250,
	})
	waitForCondition(t, 3*time.Second, "WS #1 sees failsafe_increment after blackout injection", func() bool {
		wsMu.Lock()
		defer wsMu.Unlock()
		return seenEventKinds["failsafe_increment"] > 0 && seenEventKinds["heartbeat_edge"] > 0
	})

	submitCommandAndAwaitConfirmed(control.CommandRequest{
		SysID:  3,
		Action: control.ActionSITLCRSFOverride,
		Param1: 1,
	})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 enters direct-crsf-override", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && st.Authority == mavcodec.AuthorityDirectCRSFOverride
	})
	submitCommandAndAwaitConfirmed(control.CommandRequest{
		SysID:  3,
		Action: control.ActionSITLCRSFOverride,
		Param1: -1,
	})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 restores companion-teleop", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && st.Authority == mavcodec.AuthorityCompanionTeleop
	})

	submitCommandAndAwaitConfirmed(control.CommandRequest{
		SysID:  3,
		Action: control.ActionSITLCrossCurrent,
		Param1: 2.8,
		Param2: 0.4,
	})
	waitForCondition(t, 3*time.Second, "SurfaceBoat #3 updates cross-current drift", func() bool {
		st, ok := swarm.VehicleState(3)
		return ok && math.Abs(st.CrossCurrentNED[0]-2.8) < 1e-5 && math.Abs(st.CrossCurrentNED[1]-0.4) < 1e-5
	})
}

type soakReport struct {
	RecordedAtUTC              string  `json:"recorded_at_utc"`
	GOOS                       string  `json:"goos"`
	GOARCH                     string  `json:"goarch"`
	NumCPU                     int     `json:"num_cpu"`
	Vehicles                   int     `json:"vehicles"`
	KinematicsHz               float64 `json:"kinematics_hz"`
	SoakDurationSec            float64 `json:"soak_duration_sec"`
	Phase1DurationSec          float64 `json:"phase1_1hz_sec"`
	Phase2DurationSec          float64 `json:"phase2_5hz_sec"`
	SwarmSentDatagrams         uint64  `json:"swarm_sent_datagrams"`
	IngestReadDatagrams        uint64  `json:"ingest_read_datagrams"`
	IngestAcceptedFrames       uint64  `json:"ingest_accepted_frames"`
	IngestDecodeErrors         uint64  `json:"ingest_decode_errors"`
	LoopbackUDPDrops           uint64  `json:"loopback_udp_drops"`
	KernelUDPDropsDelta        uint64  `json:"kernel_udp_drops_delta"`
	KernelUDPDropsSource       string  `json:"kernel_udp_drops_source"`
	Lane1MsgsTotal             uint64  `json:"lane1_msgs_total"`
	Lane1MsgsPerSecTotal       float64 `json:"lane1_msgs_per_sec_total"`
	Lane1MsgsPerSecPerVehAvg   float64 `json:"lane1_msgs_per_sec_per_vehicle_avg"`
	Lane1MsgsPerSecPerVehMin   float64 `json:"lane1_msgs_per_sec_per_vehicle_min"`
	Lane1MsgsPerSecPerVehMax   float64 `json:"lane1_msgs_per_sec_per_vehicle_max"`
	ReadLoopProcMs             float64 `json:"read_loop_proc_ms"`
	ReadLoopCPUPct             float64 `json:"read_loop_cpu_pct"`
	ProcessCPUPct              float64 `json:"process_cpu_pct"`
	WS1FramesTotal             uint64  `json:"ws1_frames_total"`
	WS1BytesTotal              uint64  `json:"ws1_bytes_total"`
	WS1BytesPerSec             float64 `json:"ws1_bytes_per_sec"`
	WS1Disconnects             uint64  `json:"ws1_disconnects"`
	WS2FramesTotal             uint64  `json:"ws2_frames_total"`
	WS2BytesTotal              uint64  `json:"ws2_bytes_total"`
	WS2BytesPerSec             float64 `json:"ws2_bytes_per_sec"`
	WS2Disconnects             uint64  `json:"ws2_disconnects"`
	EntityStatesKeys           int     `json:"entity_states_keys"`
	EntityStatesValues         uint64  `json:"entity_states_values"`
	EntityStatesBytes          uint64  `json:"entity_states_bytes"`
	EntityStatesHistory        int64   `json:"entity_states_history"`
	PredicateIndexKeys         int     `json:"predicate_index_keys"`
	PredicateIndexRewrites     int     `json:"predicate_index_rewrites"`
	GraphIndexPredicatePutsPre uint64  `json:"graph_index_predicate_puts_pre"`
	GraphIndexPredicatePutsEnd uint64  `json:"graph_index_predicate_puts_end"`
	GraphIndexUnchangedEnd     uint64  `json:"graph_index_unchanged_end"`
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
		id, idErr := uxsvocab.VehicleEntityID(platform.Org, platform.Platform, uint8(i+1))
		if idErr != nil {
			t.Fatalf("VehicleEntityID(%d): %v", i+1, idErr)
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

	// Wait until all 20 entities and all 460 (20*23) PREDICATE_INDEX entries are created and stable.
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

	// Capture baseline graph-index predicate put counter after initial creation.
	predPutsPre := scrapePrometheusCounter(t, ctx, metricsURL, `semengine_graph_index_reconcile_operations_total{index_type="predicate",operation="put",result="success"}`)

	// Open two passive receive-only WebSocket clients on same-origin /ws/telemetry and /ws/graph.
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

	// Snapshot window start counters cleanly right after initial convergence + WS connect.
	startTime := time.Now()
	beforeIngest := rt.MAVLinkIngest().Stats()
	beforeSwarm := swarm.Stats()
	beforeKernelDrops, kernelDropSrc := readKernelUDPRcvbufErrors()
	beforeCPU := readProcessCPUTime()
	ws1FramesStart, ws1BytesStart := ws1Frames.Load(), ws1Bytes.Load()
	ws2FramesStart, ws2BytesStart := ws2Frames.Load(), ws2Bytes.Load()

	phase1Dur := soakDuration / 2
	phase2Dur := soakDuration - phase1Dur

	checkBoundedEntities := func(phase string) {
		keys, kErr := entityBucket.Keys(ctx)
		if kErr != nil {
			t.Fatalf("%s: ENTITY_STATES Keys: %v", phase, kErr)
		}
		if len(keys) != vehicleCount {
			t.Fatalf("%s: ENTITY_STATES key count = %d, want strictly %d (unbounded KV growth)", phase, len(keys), vehicleCount)
		}
		st, sErr := entityBucket.Status(ctx)
		if sErr != nil {
			t.Fatalf("%s: ENTITY_STATES Status: %v", phase, sErr)
		}
		if st.History() != 1 {
			t.Fatalf("%s: ENTITY_STATES History = %d, want 1", phase, st.History())
		}
		if st.Values() != vehicleCount {
			t.Fatalf("%s: ENTITY_STATES Values = %d, want strictly %d (History: 1 compaction)", phase, st.Values(), vehicleCount)
		}
	}

	// Phase 1: 1 Hz SKG soak.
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
			checkBoundedEntities("phase1-1hz")
		case <-phase1Timer.C:
			done = true
		}
	}
	actualPhase1 := time.Since(phase1Start)
	checkBoundedEntities("phase1-end")

	// Live SKG load dial: 1 Hz -> 5 Hz without restarting UDP or WebSockets.
	if err := rt.MAVLinkIngest().SetSKGHz(5.0); err != nil {
		t.Fatalf("SetSKGHz(5.0): %v", err)
	}

	// Phase 2: 5 Hz SKG soak.
	phase2Start := time.Now()
	phase2Timer := time.NewTimer(phase2Dur)
	for done := false; !done; {
		select {
		case <-ctx.Done():
			phase2Timer.Stop()
			t.Fatalf("context canceled during phase 2: %v", ctx.Err())
		case <-sampleTicker.C:
			checkBoundedEntities("phase2-5hz")
		case <-phase2Timer.C:
			done = true
		}
	}
	actualPhase2 := time.Since(phase2Start)

	// Capture end-of-window counters before closing sockets.
	elapsed := time.Since(startTime)
	afterIngest := rt.MAVLinkIngest().Stats()
	afterSwarm := swarm.Stats()
	afterKernelDrops, _ := readKernelUDPRcvbufErrors()
	afterCPU := readProcessCPUTime()
	ws1FramesDelta := ws1Frames.Load() - ws1FramesStart
	ws1BytesDelta := ws1Bytes.Load() - ws1BytesStart
	ws2FramesDelta := ws2Frames.Load() - ws2FramesStart
	ws2BytesDelta := ws2Bytes.Load() - ws2BytesStart
	ws1Disc := ws1Disconnects.Load()
	ws2Disc := ws2Disconnects.Load()

	// Graceful close of passive WS clients.
	closingWS.Store(true)
	_ = ws1.Close()
	_ = ws2.Close()
	wsWg.Wait()

	// Final KV compaction + zero predicate-index rewrite verification.
	checkBoundedEntities("final")
	finalKeys, err := entityBucket.Keys(ctx)
	if err != nil {
		t.Fatalf("final ENTITY_STATES Keys: %v", err)
	}
	finalStatus, err := entityBucket.Status(ctx)
	if err != nil {
		t.Fatalf("final ENTITY_STATES Status: %v", err)
	}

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

	// Compute all requested throughput, CPU, UDP drop, and WS #1 byte-rate metrics.
	elapsedSec := elapsed.Seconds()
	sentDelta := afterSwarm.SentDatagrams - beforeSwarm.SentDatagrams
	readDelta := afterIngest.UDPDatagramsRead - beforeIngest.UDPDatagramsRead
	var loopbackDrops uint64
	if sentDelta > readDelta {
		loopbackDrops = sentDelta - readDelta
	}
	var kernelDropDelta uint64
	if afterKernelDrops >= beforeKernelDrops {
		kernelDropDelta = afterKernelDrops - beforeKernelDrops
	}
	lane1Delta := afterIngest.Lane1FramesTotal - beforeIngest.Lane1FramesTotal
	minPerVeh, maxPerVeh := math.MaxFloat64, 0.0
	for sysid := uint8(1); sysid <= vehicleCount; sysid++ {
		d := afterIngest.Lane1FramesBySysID[sysid] - beforeIngest.Lane1FramesBySysID[sysid]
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
	readLoopProcNs := afterIngest.ReadLoopProcessNs - beforeIngest.ReadLoopProcessNs
	readLoopCPUPct := 100.0 * float64(readLoopProcNs) / float64(elapsed.Nanoseconds())
	procCPUPct := 100.0 * float64(afterCPU-beforeCPU) / float64(elapsed.Nanoseconds())

	report := soakReport{
		RecordedAtUTC:              time.Now().UTC().Format(time.RFC3339),
		GOOS:                       runtime.GOOS,
		GOARCH:                     runtime.GOARCH,
		NumCPU:                     runtime.NumCPU(),
		Vehicles:                   vehicleCount,
		KinematicsHz:               kinematicsHz,
		SoakDurationSec:            elapsedSec,
		Phase1DurationSec:          actualPhase1.Seconds(),
		Phase2DurationSec:          actualPhase2.Seconds(),
		SwarmSentDatagrams:         sentDelta,
		IngestReadDatagrams:        readDelta,
		IngestAcceptedFrames:       afterIngest.AcceptedFrames - beforeIngest.AcceptedFrames,
		IngestDecodeErrors:         afterIngest.DecodeErrors - beforeIngest.DecodeErrors,
		LoopbackUDPDrops:           loopbackDrops,
		KernelUDPDropsDelta:        kernelDropDelta,
		KernelUDPDropsSource:       kernelDropSrc,
		Lane1MsgsTotal:             lane1Delta,
		Lane1MsgsPerSecTotal:       float64(lane1Delta) / elapsedSec,
		Lane1MsgsPerSecPerVehAvg:   float64(lane1Delta) / elapsedSec / float64(vehicleCount),
		Lane1MsgsPerSecPerVehMin:   minPerVeh,
		Lane1MsgsPerSecPerVehMax:   maxPerVeh,
		ReadLoopProcMs:             float64(readLoopProcNs) / 1e6,
		ReadLoopCPUPct:             readLoopCPUPct,
		ProcessCPUPct:              procCPUPct,
		WS1FramesTotal:             ws1FramesDelta,
		WS1BytesTotal:              ws1BytesDelta,
		WS1BytesPerSec:             float64(ws1BytesDelta) / elapsedSec,
		WS1Disconnects:             ws1Disc,
		WS2FramesTotal:             ws2FramesDelta,
		WS2BytesTotal:              ws2BytesDelta,
		WS2BytesPerSec:             float64(ws2BytesDelta) / elapsedSec,
		WS2Disconnects:             ws2Disc,
		EntityStatesKeys:           len(finalKeys),
		EntityStatesValues:         finalStatus.Values(),
		EntityStatesBytes:          finalStatus.Bytes(),
		EntityStatesHistory:        finalStatus.History(),
		PredicateIndexKeys:         len(initialPredRevs),
		PredicateIndexRewrites:     rewrites,
		GraphIndexPredicatePutsPre: predPutsPre,
		GraphIndexPredicatePutsEnd: predPutsEnd,
		GraphIndexUnchangedEnd:     unchangedEnd,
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

func readProcessCPUTime() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return ru.Utime.Nano() + ru.Stime.Nano()
}

func readKernelUDPRcvbufErrors() (uint64, string) {
	switch runtime.GOOS {
	case "linux":
		raw, err := os.ReadFile("/proc/net/snmp")
		if err != nil {
			return 0, "linux:/proc/net/snmp(unavailable)"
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
						return v, "linux:/proc/net/snmp:Udp.RcvbufErrors"
					}
				}
			}
		}
		return 0, "linux:/proc/net/snmp(missing-RcvbufErrors)"
	case "darwin":
		out, err := exec.Command("netstat", "-s", "-p", "udp").Output()
		if err != nil {
			return 0, "darwin:netstat(unavailable)"
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "dropped due to full socket buffers") {
				fields := strings.Fields(line)
				if len(fields) > 0 {
					v, pErr := strconv.ParseUint(fields[0], 10, 64)
					if pErr == nil {
						return v, "darwin:netstat-udp-full-socket-buffers"
					}
				}
			}
		}
		return 0, "darwin:netstat-udp-full-socket-buffers(0)"
	default:
		return 0, fmt.Sprintf("%s:unsupported", runtime.GOOS)
	}
}
