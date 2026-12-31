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
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boxbotix/bbops/configs"
	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/config"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/payloadregistry"
	"github.com/c360studio/semengine/vocabulary"
	"github.com/gorilla/websocket"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"
)

type testVehiclePayload struct {
	ID       string    `json:"id"`
	Domain   string    `json:"domain"`
	Callsign string    `json:"callsign"`
	Observed time.Time `json:"observed"`
}

func (p *testVehiclePayload) Schema() message.Type {
	return message.Type{Domain: "test", Category: "vehicle", Version: "v1"}
}

func (p *testVehiclePayload) Validate() error {
	if p.ID == "" {
		return errors.New("vehicle id required")
	}
	return nil
}

func (p *testVehiclePayload) MarshalJSON() ([]byte, error) {
	type alias testVehiclePayload
	return json.Marshal((*alias)(p))
}

func (p *testVehiclePayload) UnmarshalJSON(data []byte) error {
	type alias testVehiclePayload
	return json.Unmarshal(data, (*alias)(p))
}

func (p *testVehiclePayload) EntityID() string { return p.ID }

func (p *testVehiclePayload) Triples() []message.Triple {
	if p.ID == "" {
		return nil
	}
	ts := p.Observed
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return []message.Triple{
		{
			Subject:    p.ID,
			Predicate:  "test.vehicle.domain",
			Object:     p.Domain,
			Source:     "host-integration-test",
			Timestamp:  ts,
			Confidence: 1.0,
		},
		{
			Subject:    p.ID,
			Predicate:  "test.vehicle.callsign",
			Object:     p.Callsign,
			Source:     "host-integration-test",
			Timestamp:  ts,
			Confidence: 1.0,
		},
	}
}

var _ graph.Graphable = (*testVehiclePayload)(nil)

type wsEnvelope struct {
	Type      string          `json:"type"`
	Subject   string          `json:"subject"`
	Bucket    string          `json:"bucket"`
	Key       string          `json:"key"`
	Revision  uint64          `json:"revision"`
	Timestamp int64           `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
// spec: host-runtime / Default loopback WebSocket binds and opt-in Prometheus metrics listener
func TestRuntimeEndToEndSKGAndDualWebSockets(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	const wantIndex = "<!doctype html><title>bbops COP</title>"
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte(wantIndex), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   uiDir,
		Version: "v0.2.0-test",
		RegisterPayloads: func(reg *payloadregistry.Registry) error {
			return reg.Register(&payloadregistry.Registration{
				Factory:     func() any { return &testVehiclePayload{} },
				Domain:      "test",
				Category:    "vehicle",
				Version:     "v1",
				Description: "In-process M0.2 host integration test entity payload",
			})
		},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})

	endpoints := rt.Endpoints()
	if endpoints.MetricsPort != 0 {
		t.Fatalf("StartEphemeral default MetricsPort = %d, want 0 (disabled by default)", endpoints.MetricsPort)
	}

	// 1. Verify /healthz liveness immediately, verify cold-start pre-ready gating on both /readyz and /,
	// then wait with a bounded deadline for ADR-109 readiness and verify static UI + /services/health diagnostic JSON.
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/healthz", http.StatusOK, "OK")
	if rt.IsReady() {
		t.Fatal("expected cold-start runtime to report IsReady=false before graph-websocket ENTITY_STATES catch-up")
	}
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/readyz", http.StatusServiceUnavailable, "NOT READY")
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/", http.StatusServiceUnavailable, "NOT READY")
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/ws/telemetry", http.StatusServiceUnavailable, "NOT READY")
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/ws/graph", http.StatusServiceUnavailable, "NOT READY")
	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rt.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/readyz", http.StatusOK, "READY")
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/", http.StatusOK, wantIndex)

	svcHealthResp, err := http.Get(endpoints.HTTPBaseURL + "/services/health") //nolint:noctx
	if err != nil {
		t.Fatalf("GET /services/health: %v", err)
	}
	svcHealthBody, err := io.ReadAll(svcHealthResp.Body)
	_ = svcHealthResp.Body.Close()
	if err != nil {
		t.Fatalf("read /services/health: %v", err)
	}
	if svcHealthResp.StatusCode != http.StatusOK || strings.Contains(string(svcHealthBody), wantIndex) {
		t.Fatalf("GET /services/health = %d %q, want 200 JSON (not SPA)", svcHealthResp.StatusCode, string(svcHealthBody))
	}
	var svcHealthJSON map[string]any
	if err := json.Unmarshal(svcHealthBody, &svcHealthJSON); err != nil {
		t.Fatalf("unmarshal /services/health JSON %q: %v", string(svcHealthBody), err)
	}

	// 2. Independently verify JetStream ENTITY stream bounds and ENTITY_STATES KV History: 1 compaction.
	js, err := rt.NATSClient().JetStream()
	if err != nil {
		t.Fatalf("JetStream handle: %v", err)
	}
	stream, err := js.Stream(ctx, host.EntityStreamName)
	if err != nil {
		t.Fatalf("lookup ENTITY stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("ENTITY stream info: %v", err)
	}
	if info.Config.MaxBytes != 268435456 || info.Config.MaxAge != 24*time.Hour || info.Config.Discard != jetstream.DiscardOld {
		t.Fatalf("ENTITY stream config = %+v, want max_bytes=268435456 max_age=24h discard=old", info.Config)
	}

	kv, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketEntityStates)
	if err != nil {
		t.Fatalf("lookup ENTITY_STATES KV: %v", err)
	}
	kvStatus, err := kv.Status(ctx)
	if err != nil {
		t.Fatalf("ENTITY_STATES status: %v", err)
	}
	if kvStatus.History() != 1 || kvStatus.TTL() != 0 {
		t.Fatalf("ENTITY_STATES history=%d ttl=%v, want history=1 ttl=0", kvStatus.History(), kvStatus.TTL())
	}

	// 3. Publish a test entity through entity.> -> graph-ingest -> ENTITY_STATES.
	platform := rt.Platform()
	entityPrefix := fmt.Sprintf("%s.%s.uxs.mavlink.drone", platform.Org, platform.Platform)
	entityID := entityPrefix + ".alpha1"
	payload := &testVehiclePayload{
		ID:       entityID,
		Domain:   "Quadcopter",
		Callsign: "ALPHA-1",
		Observed: time.Now().UTC().Truncate(time.Millisecond),
	}
	wireBytes, err := json.Marshal(message.NewBaseMessage(payload.Schema(), payload, "host-integration-test"))
	if err != nil {
		t.Fatalf("marshal BaseMessage: %v", err)
	}
	if err := rt.NATSClient().PublishToStream(ctx, "entity."+entityID, wireBytes); err != nil {
		t.Fatalf("PublishToStream entity: %v", err)
	}

	// Wait until ENTITY_STATES materializes the entity via graph-ingest.
	waitForCondition(t, 10*time.Second, "entity materialized in ENTITY_STATES", func() bool {
		_, getErr := kv.Get(ctx, entityID)
		return getErr == nil
	})

	// 4. Dial output/websocket #2 (ENTITY_STATES kv-watch) both directly and via same-origin /ws/graph.
	frontDoorWSBase := strings.Replace(endpoints.HTTPBaseURL, "http://", "ws://", 1)
	for _, graphWSURL := range []string{endpoints.GraphWS, frontDoorWSBase + "/ws/graph"} {
		graphConn := dialWebSocketWithRetry(ctx, t, graphWSURL)
		sawPut := false
		sawSynced := false
		for !sawSynced {
			frame := readWSFrame(t, graphConn, 10*time.Second)
			switch frame.Type {
			case "put":
				if frame.Bucket == graph.BucketEntityStates && frame.Key == entityID {
					var stored struct {
						ID string `json:"id"`
					}
					if err := json.Unmarshal(frame.Payload, &stored); err != nil {
						_ = graphConn.Close()
						t.Fatalf("decode WS #2 (%s) put payload: %v", graphWSURL, err)
					}
					if stored.ID != entityID {
						_ = graphConn.Close()
						t.Fatalf("WS #2 (%s) put payload id = %q, want %q", graphWSURL, stored.ID, entityID)
					}
					sawPut = true
				}
			case "synced":
				if frame.Bucket != graph.BucketEntityStates {
					_ = graphConn.Close()
					t.Fatalf("WS #2 (%s) synced bucket = %q, want %s", graphWSURL, frame.Bucket, graph.BucketEntityStates)
				}
				sawSynced = true
			}
		}
		_ = graphConn.Close()
		if !sawPut {
			t.Fatalf("WS #2 (%s) reached synced without delivering snapshot put for %s", graphWSURL, entityID)
		}
	}

	// 5. Query POST /graph-gateway/graphql for exact entity and prefix match (once graph-index coalesces).
	queryVehicleGraphQL(ctx, t, endpoints.HTTPBaseURL+"/graph-gateway/graphql", entityID, entityPrefix)

	// 5b. Verify standalone front-door WebSocket routes reject foreign browser Origin headers
	// with 403 Forbidden while accepting explicit same-origin Origin headers on both routes.
	for _, wsRoute := range []string{"/ws/telemetry", "/ws/graph"} {
		badHdr := http.Header{"Origin": []string{"http://evil.example:3000"}}
		badConn, badResp, badErr := websocket.DefaultDialer.DialContext(ctx, frontDoorWSBase+wsRoute, badHdr)
		if badConn != nil {
			_ = badConn.Close()
		}
		if badResp != nil && badResp.Body != nil {
			_ = badResp.Body.Close()
		}
		if badErr == nil || badResp == nil || badResp.StatusCode != http.StatusForbidden {
			t.Fatalf("foreign Origin dial on %s = (err=%v, resp=%v), want HTTP 403", wsRoute, badErr, badResp)
		}

		sameOriginHdr := http.Header{"Origin": []string{endpoints.HTTPBaseURL}}
		okConn, okResp, okErr := websocket.DefaultDialer.DialContext(ctx, frontDoorWSBase+wsRoute, sameOriginHdr)
		if okResp != nil && okResp.Body != nil {
			_ = okResp.Body.Close()
		}
		if okErr != nil {
			t.Fatalf("same-origin dial on %s failed: %v", wsRoute, okErr)
		}
		_ = okConn.Close()
	}

	// 6. Dial output/websocket #1 (bbops.telemetry.>) both directly and via same-origin /ws/telemetry (native nil header).
	telemetryConn := dialWebSocketWithRetry(ctx, t, endpoints.TelemetryWS)
	defer func() { _ = telemetryConn.Close() }()
	frontDoorTelemetryConn := dialWebSocketWithRetry(ctx, t, frontDoorWSBase+"/ws/telemetry")
	defer func() { _ = frontDoorTelemetryConn.Close() }()

	nc := rt.NATSClient().GetConnection()
	if nc == nil {
		t.Fatal("expected underlying NATS connection")
	}

	// Confirm both upgraded WebSocket clients have completed post-101 hub registration
	// before publishing the one-shot ordered seq=1..2 burst on bbops.telemetry.test.
	// Note: gorilla/websocket latches ReadMessage timeout errors permanently on Conn, so
	// publish periodic probes from a helper goroutine under one 5s read deadline rather
	// than polling with short SetReadDeadline timeouts.
	stopProbes := make(chan struct{})
	probesDone := make(chan struct{})
	go func() {
		defer close(probesDone)
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			_ = nc.Publish("bbops.telemetry.ready_probe", []byte(`{"probe":true}`))
			_ = nc.FlushTimeout(500 * time.Millisecond)
			select {
			case <-stopProbes:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	awaitTelemetrySubscriberReady := func(conn *websocket.Conn, label string) {
		for {
			frame := readWSFrame(t, conn, 5*time.Second)
			if frame.Type == "data" && frame.Subject == "bbops.telemetry.ready_probe" {
				return
			}
			t.Fatalf("unexpected pre-test WS #1 frame on %s: %+v", label, frame)
		}
	}
	awaitTelemetrySubscriberReady(telemetryConn, "direct")
	awaitTelemetrySubscriberReady(frontDoorTelemetryConn, "front-door")
	close(stopProbes)
	<-probesDone

	for seq := 1; seq <= 2; seq++ {
		frameBytes := []byte(fmt.Sprintf(`{"seq":%d,"roll_rad":0.12,"pitch_rad":-0.04}`, seq))
		if err := nc.Publish("bbops.telemetry.test", frameBytes); err != nil {
			t.Fatalf("publish bbops.telemetry.test seq=%d: %v", seq, err)
		}
	}
	if err := nc.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("flush telemetry publish: %v", err)
	}

	readNextTelemetryTestFrame := func(conn *websocket.Conn) wsEnvelope {
		for {
			frame := readWSFrame(t, conn, 5*time.Second)
			if frame.Type == "data" && frame.Subject == "bbops.telemetry.ready_probe" {
				continue
			}
			return frame
		}
	}

	for _, conn := range []*websocket.Conn{telemetryConn, frontDoorTelemetryConn} {
		for wantSeq := 1; wantSeq <= 2; wantSeq++ {
			frame := readNextTelemetryTestFrame(conn)
			if frame.Type != "data" || frame.Subject != "bbops.telemetry.test" {
				t.Fatalf("WS #1 frame = %+v, want type=data subject=bbops.telemetry.test", frame)
			}
			var telemetry struct {
				Seq int `json:"seq"`
			}
			if err := json.Unmarshal(frame.Payload, &telemetry); err != nil {
				t.Fatalf("decode WS #1 telemetry payload: %v", err)
			}
			if telemetry.Seq != wantSeq {
				t.Fatalf("WS #1 telemetry seq = %d, want %d (uncoalesced order)", telemetry.Seq, wantSeq)
			}
		}
	}

	// 7. Verify /health reports 200 OK once all components and NATS are healthy, then stop cleanly.
	resp, err := http.Get(endpoints.HTTPBaseURL + "/health") //nolint:noctx
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", resp.StatusCode)
	}

	// Keep frontDoorTelemetryConn open across rt.Stop to verify ShutdownCtx aborts
	// active hijacked /ws/* ReverseProxy connections without blocking HTTP shutdown.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer stopCancel()
	if err := rt.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}

func assertHTTPGet(t *testing.T, url string, wantStatus int, wantBody string) {
	t.Helper()
	resp, err := http.Get(url) //nolint:noctx
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s body: %v", url, err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("GET %s status = %d, want %d (body=%q)", url, resp.StatusCode, wantStatus, string(body))
	}
	if string(body) != wantBody {
		t.Fatalf("GET %s body = %q, want %q", url, string(body), wantBody)
	}
}

func dialWebSocketWithRetry(ctx context.Context, t *testing.T, wsURL string) *websocket.Conn {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, resp, err := websocket.DefaultDialer.DialContext(ctx, wsURL, nil)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			return conn
		}
		lastErr = err
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("dial %s failed before deadline: %v", wsURL, lastErr)
	return nil
}

func readWSFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) wsEnvelope {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	var env wsEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal WS frame %q: %v", string(raw), err)
	}
	return env
}

func queryVehicleGraphQL(ctx context.Context, t *testing.T, endpoint, entityID, prefix string) {
	t.Helper()
	postGQL := func(query string, vars map[string]any, dst any) (int, string, error) {
		reqBody, err := json.Marshal(map[string]any{"query": query, "variables": vars})
		if err != nil {
			t.Fatalf("marshal GraphQL request: %v", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
		if err != nil {
			t.Fatalf("build GraphQL request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, string(raw), fmt.Errorf("status %d", resp.StatusCode)
		}
		return resp.StatusCode, string(raw), json.Unmarshal(raw, dst)
	}

	var lastStatus int
	var lastBody string
	defer func() {
		if t.Failed() {
			t.Logf("last GraphQL status=%d body=%s", lastStatus, lastBody)
		}
	}()

	// 5a. Exact entity lookup via POST /graph-gateway/graphql -> graph-query -> graph-ingest.
	waitForCondition(t, 10*time.Second, "GraphQL entity(id) returns vehicle", func() bool {
		var decoded struct {
			Data struct {
				Entity *struct {
					Entity struct {
						ID      string `json:"id"`
						Triples []struct {
							Predicate string `json:"predicate"`
							Object    any    `json:"object"`
						} `json:"triples"`
					} `json:"entity"`
				} `json:"entity"`
			} `json:"data"`
			Errors []struct{ Message string } `json:"errors"`
		}
		status, body, err := postGQL(
			`query($id: String!) { entity(id: $id) { kvRevision entity { id triples { predicate object } } } }`,
			map[string]any{"id": entityID},
			&decoded,
		)
		lastStatus, lastBody = status, body
		if err != nil || len(decoded.Errors) > 0 || decoded.Data.Entity == nil {
			return false
		}
		if decoded.Data.Entity.Entity.ID != entityID {
			return false
		}
		preds := map[string]any{}
		for _, tr := range decoded.Data.Entity.Entity.Triples {
			preds[tr.Predicate] = tr.Object
		}
		return preds["test.vehicle.domain"] == "Quadcopter" && preds["test.vehicle.callsign"] == "ALPHA-1"
	})

	// 5b. Prefix lookup via POST /graph-gateway/graphql.
	waitForCondition(t, 10*time.Second, "GraphQL entitiesByPrefix returns vehicle", func() bool {
		var decoded struct {
			Data struct {
				EntitiesByPrefix *struct {
					Total    int `json:"total"`
					Entities []struct {
						ID string `json:"id"`
					} `json:"entities"`
				} `json:"entitiesByPrefix"`
			} `json:"data"`
			Errors []struct{ Message string } `json:"errors"`
		}
		status, body, err := postGQL(
			`query($p: String!) { entitiesByPrefix(prefix: $p, limit: 10) { total entities { id } } }`,
			map[string]any{"p": prefix},
			&decoded,
		)
		lastStatus, lastBody = status, body
		return err == nil && len(decoded.Errors) == 0 &&
			decoded.Data.EntitiesByPrefix != nil && decoded.Data.EntitiesByPrefix.Total >= 1 &&
			decoded.Data.EntitiesByPrefix.Entities[0].ID == entityID
	})

	// 5c. Predicate lookup via POST /graph-gateway/graphql -> graph-query -> graph-index (after 500ms coalesce).
	waitForCondition(t, 10*time.Second, "GraphQL entitiesByPredicate returns vehicle from graph-index", func() bool {
		var decoded struct {
			Data struct {
				EntitiesByPredicate *struct {
					Entities []string `json:"entities"`
				} `json:"entitiesByPredicate"`
			} `json:"data"`
			Errors []struct{ Message string } `json:"errors"`
		}
		status, body, err := postGQL(
			`query($pred: String!, $val: String) { entitiesByPredicate(predicate: $pred, value: $val, limit: 10) { entities } }`,
			map[string]any{"pred": "test.vehicle.domain", "val": "Quadcopter"},
			&decoded,
		)
		lastStatus, lastBody = status, body
		return err == nil && len(decoded.Errors) == 0 &&
			decoded.Data.EntitiesByPredicate != nil && len(decoded.Data.EntitiesByPredicate.Entities) == 1 &&
			decoded.Data.EntitiesByPredicate.Entities[0] == entityID
	})
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

// spec: host-runtime / Host CLI version and flag entrypoint
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
func TestRuntimeWarmRestartAppliesOverridesAndReleasesOldListeners(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>warm-cop</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	portsA, err := host.AllocateLoopbackPorts(4)
	if err != nil {
		t.Fatalf("allocate boot-1 ports: %v", err)
	}
	udpA, err := host.AllocateLoopbackUDPPorts(1)
	if err != nil {
		t.Fatalf("allocate boot-1 UDP port: %v", err)
	}

	// Boot 1: cold start on dataDir with explicit listener overrides portsA + udpA.
	rt1, err := host.Start(ctx, host.Options{
		DataDir: dataDir,
		UIDir:   uiDir,
		Version: "v0.2.0-boot1",
		Overrides: host.PortOverrides{
			BindHost:        "127.0.0.1",
			HTTPPort:        portsA[0],
			TelemetryWSPort: portsA[1],
			GraphWSPort:     portsA[2],
			MetricsPort:     portsA[3],
			MAVLinkUDPPort:  udpA[0],
		},
	})
	if err != nil {
		t.Fatalf("Boot 1 Start: %v", err)
	}
	readyCtx1, readyCancel1 := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel1()
	if err := rt1.WaitReady(readyCtx1); err != nil {
		_ = rt1.Stop(context.Background())
		t.Fatalf("Boot 1 WaitReady: %v", err)
	}
	assertHTTPGet(t, fmt.Sprintf("http://127.0.0.1:%d/readyz", portsA[0]), http.StatusOK, "READY")
	assertMetricsReachable(t, portsA[3])
	wsTel1 := dialWebSocketWithRetry(ctx, t, fmt.Sprintf("ws://127.0.0.1:%d/ws", portsA[1]))
	_ = wsTel1.Close()
	wsGraph1 := dialWebSocketWithRetry(ctx, t, fmt.Sprintf("ws://127.0.0.1:%d/ws", portsA[2]))
	_ = wsGraph1.Close()

	stopCtx1, stopCancel1 := context.WithTimeout(context.Background(), 15*time.Second)
	defer stopCancel1()
	if err := rt1.Stop(stopCtx1); err != nil {
		t.Fatalf("Boot 1 Stop: %v", err)
	}

	// Allocate distinct port set B + udpB for Boot 2 on the same persisted JetStream KV store.
	var portsB []int
	for range 10 {
		cand, allocErr := host.AllocateLoopbackPorts(4)
		if allocErr != nil {
			t.Fatalf("allocate boot-2 ports: %v", allocErr)
		}
		distinct := true
		for _, pb := range cand {
			for _, pa := range portsA {
				if pb == pa {
					distinct = false
				}
			}
		}
		if distinct {
			portsB = cand
			break
		}
	}
	if len(portsB) != 4 {
		t.Fatalf("failed to allocate 4 ports distinct from %v", portsA)
	}
	var udpB int
	for range 10 {
		candUDP, allocErr := host.AllocateLoopbackUDPPorts(1)
		if allocErr != nil {
			t.Fatalf("allocate boot-2 UDP port: %v", allocErr)
		}
		if candUDP[0] != udpA[0] {
			udpB = candUDP[0]
			break
		}
	}
	if udpB == 0 {
		t.Fatalf("failed to allocate UDP port distinct from %d", udpA[0])
	}

	// Boot 2: warm restart against same dataDir (equal config version triggers syncFromKV).
	rt2, err := host.Start(ctx, host.Options{
		DataDir: dataDir,
		UIDir:   uiDir,
		Version: "v0.2.0-boot2",
		Overrides: host.PortOverrides{
			BindHost:        "127.0.0.1",
			HTTPPort:        portsB[0],
			TelemetryWSPort: portsB[1],
			GraphWSPort:     portsB[2],
			MetricsPort:     portsB[3],
			MAVLinkUDPPort:  udpB,
		},
	})
	if err != nil {
		t.Fatalf("Boot 2 Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx2, stopCancel2 := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel2()
		if stopErr := rt2.Stop(stopCtx2); stopErr != nil {
			t.Errorf("Boot 2 Stop: %v", stopErr)
		}
	})

	readyCtx2, readyCancel2 := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel2()
	if err := rt2.WaitReady(readyCtx2); err != nil {
		t.Fatalf("Boot 2 WaitReady: %v", err)
	}

	ep2 := rt2.Endpoints()
	if ep2.HTTPPort != portsB[0] || ep2.MetricsPort != portsB[3] ||
		ep2.MAVLinkUDPPort != udpB || ep2.MAVLinkUDPAddr != fmt.Sprintf("127.0.0.1:%d", udpB) ||
		ep2.TelemetryWS != fmt.Sprintf("ws://127.0.0.1:%d/ws", portsB[1]) ||
		ep2.GraphWS != fmt.Sprintf("ws://127.0.0.1:%d/ws", portsB[2]) {
		t.Fatalf("Boot 2 advertised endpoints = %+v, want portsB %v udpB %d", ep2, portsB, udpB)
	}

	// Verify every requested Boot 2 listener answers on portsB.
	assertHTTPGet(t, fmt.Sprintf("http://127.0.0.1:%d/readyz", portsB[0]), http.StatusOK, "READY")
	assertHTTPGet(t, fmt.Sprintf("http://127.0.0.1:%d/", portsB[0]), http.StatusOK, "<html>warm-cop</html>")
	assertMetricsReachable(t, portsB[3])
	wsTel2 := dialWebSocketWithRetry(ctx, t, ep2.TelemetryWS)
	_ = wsTel2.Close()
	wsGraph2 := dialWebSocketWithRetry(ctx, t, ep2.GraphWS)
	_ = wsGraph2.Close()

	// Verify every Boot 1 TCP listener on portsA and UDP listener on udpA[0] is released.
	for _, oldPort := range portsA {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(oldPort))
		conn, dialErr := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			t.Fatalf("stale Boot 1 listener still accepting connections on %s", addr)
		}
	}
	reboundUDP, reboundErr := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: udpA[0]})
	if reboundErr != nil {
		t.Fatalf("stale Boot 1 UDP socket still holding 127.0.0.1:%d: %v", udpA[0], reboundErr)
	}
	_ = reboundUDP.Close()
}

func assertMetricsReachable(t *testing.T, port int) {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d/metrics", port)
	resp, err := http.Get(url) //nolint:noctx
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", url, resp.StatusCode)
	}
}

// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
func TestRuntimeInvalidServiceConfigDoesNotPoisonDataDir(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	dataDir := t.TempDir()

	// Boot 1: disabled mandatory component-manager must fail before persisting to KV.
	var brokenDoc map[string]any
	if err := json.Unmarshal(configs.DefaultFlowJSON, &brokenDoc); err != nil {
		t.Fatalf("unmarshal default flow: %v", err)
	}
	brokenDoc["services"].(map[string]any)["component-manager"] = map[string]any{
		"enabled": false,
		"config":  map[string]any{},
	}
	brokenRaw, err := json.Marshal(brokenDoc)
	if err != nil {
		t.Fatalf("marshal broken flow: %v", err)
	}
	brokenPath := filepath.Join(t.TempDir(), "broken-component-manager.json")
	if err := os.WriteFile(brokenPath, brokenRaw, 0o600); err != nil {
		t.Fatalf("write broken flow: %v", err)
	}

	if rtBroken, err := host.StartEphemeral(ctx, host.Options{
		ConfigPath: brokenPath,
		DataDir:    dataDir,
	}, 2); err == nil {
		_ = rtBroken.Stop(context.Background())
		t.Fatal("expected Boot 1 with disabled component-manager to fail")
	} else if !strings.Contains(err.Error(), "mandatory service component-manager cannot be disabled") {
		t.Fatalf("Boot 1 error = %v, want mandatory service diagnostic", err)
	}

	// Boot 2: corrected config with SemEngine day-duration ENTITY max_age ("1d") on the SAME
	// dataDir must succeed cleanly without poisoned KV state and provision MaxAge=24h.
	var validDoc map[string]any
	if err := json.Unmarshal(configs.DefaultFlowJSON, &validDoc); err != nil {
		t.Fatalf("unmarshal default flow for Boot 2: %v", err)
	}
	validDoc["streams"].(map[string]any)["ENTITY"].(map[string]any)["max_age"] = "1d"
	validRaw, err := json.Marshal(validDoc)
	if err != nil {
		t.Fatalf("marshal 1d flow: %v", err)
	}
	validPath := filepath.Join(t.TempDir(), "one-day-entity.json")
	if err := os.WriteFile(validPath, validRaw, 0o600); err != nil {
		t.Fatalf("write 1d flow: %v", err)
	}

	rtValid, err := host.StartEphemeral(ctx, host.Options{
		ConfigPath: validPath,
		DataDir:    dataDir,
		UIDir:      t.TempDir(),
		Version:    "v0.2.0-recovered",
	}, 4)
	if err != nil {
		t.Fatalf("Boot 2 with valid 1d config on shared dataDir failed (KV poisoned or 1d rejected): %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if stopErr := rtValid.Stop(stopCtx); stopErr != nil {
			t.Errorf("Boot 2 Stop: %v", stopErr)
		}
	})

	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rtValid.WaitReady(readyCtx); err != nil {
		t.Fatalf("Boot 2 WaitReady: %v", err)
	}

	assertHTTPGet(t, rtValid.Endpoints().HTTPBaseURL+"/readyz", http.StatusOK, "READY")

	js, err := rtValid.NATSClient().JetStream()
	if err != nil {
		t.Fatalf("Boot 2 JetStream handle: %v", err)
	}
	stream, err := js.Stream(ctx, host.EntityStreamName)
	if err != nil {
		t.Fatalf("Boot 2 lookup ENTITY stream: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatalf("Boot 2 ENTITY stream info: %v", err)
	}
	if info.Config.MaxAge != 24*time.Hour {
		t.Fatalf("Boot 2 ENTITY stream MaxAge = %v, want 24h from \"1d\"", info.Config.MaxAge)
	}

	gqlReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		rtValid.Endpoints().HTTPBaseURL+"/graph-gateway/graphql",
		bytes.NewBufferString(`{"query":"{ entitiesByPrefix(prefix: \"boxbotix.\", limit: 10) { total entities { id } } }"}`))
	if err != nil {
		t.Fatalf("build GraphQL request: %v", err)
	}
	gqlReq.Header.Set("Content-Type", "application/json")
	gqlResp, err := http.DefaultClient.Do(gqlReq)
	if err != nil {
		t.Fatalf("POST /graph-gateway/graphql: %v", err)
	}
	_ = gqlResp.Body.Close()
	if gqlResp.StatusCode != http.StatusOK {
		t.Fatalf("Boot 2 GraphQL status = %d, want 200", gqlResp.StatusCode)
	}
}

// spec: mavlink-ingest / Constant-predicate Graphable vehicle snapshot payload
// spec: mavlink-ingest / UXS consumer vocabulary pack and ADR-102 vehicle entity identity
func TestHostIngestsUXSVehicleSnapshotWithSignalIndexingProfile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Boot with zero custom RegisterPayloads to prove D3 Option A registers
	// uxsvocab + uxs.vehicle.v1 automatically on host.Start; opt into metrics so
	// /metrics counter verification below remains deterministic.
	metricsPorts, err := host.AllocateLoopbackPorts(1)
	if err != nil {
		t.Fatalf("AllocateLoopbackPorts: %v", err)
	}
	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir:   t.TempDir(),
		UIDir:     t.TempDir(),
		Version:   "v0.1.0-m11-test",
		Overrides: host.PortOverrides{MetricsPort: metricsPorts[0]},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})

	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rt.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	platform := rt.Platform()
	snap1, err := uxsvocab.NewVehicleSnapshot(platform.Org, platform.Platform, 7, uxsvocab.DomainSurfaceBoat)
	if err != nil {
		t.Fatalf("NewVehicleSnapshot: %v", err)
	}
	snap1.Flags = uxsvocab.HealthFlags{ClockSyncLocked: true, CompanionTrunkHealthy: true}
	snap1.Quaternion = [4]float64{0.70710678, 0, 0, 0.70710678}
	snap1.ObservedAt = time.Date(2026, 11, 23, 21, 10, 0, 0, time.UTC)

	entityID := snap1.EntityID()
	msg1, err := json.Marshal(message.NewBaseMessage(snap1.Schema(), snap1, "m11-host-test"))
	if err != nil {
		t.Fatalf("Marshal BaseMessage 1: %v", err)
	}
	if err := rt.NATSClient().PublishToStream(ctx, "entity.uxs.upsert", msg1); err != nil {
		t.Fatalf("PublishToStream 1: %v", err)
	}

	predBucket, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketPredicateIndex)
	if err != nil {
		t.Fatalf("lookup PREDICATE_INDEX: %v", err)
	}
	expectedIndexPreds := append(uxsvocab.SnapshotPredicates(), vocabulary.EntityIndexingProfile)
	initialRevs := make(map[string]uint64, len(expectedIndexPreds))
	waitForCondition(t, 10*time.Second, "PREDICATE_INDEX populated for all 27 vehicle predicates", func() bool {
		for _, pred := range expectedIndexPreds {
			entry, getErr := predBucket.Get(ctx, pred+"."+entityID)
			if getErr != nil || entry.Revision() == 0 {
				return false
			}
			initialRevs[pred] = entry.Revision()
		}
		return true
	})

	// Publish a second snapshot with updated values (armed + altitude + authority) and
	// verify ENTITY_STATES advances to kvRevision >= 2 while PREDICATE_INDEX per-key
	// revisions remain unchanged (zero predicate-index rewrite amplification).
	snap2 := *snap1
	snap2.Armed = true
	snap2.Authority = uxsvocab.AuthorityCompanionTeleop
	snap2.CompanionMode = uxsvocab.ModeTeleopVelocity
	snap2.Altitude = 88.5
	snap2.ObservedAt = snap1.ObservedAt.Add(time.Second)

	msg2, err := json.Marshal(message.NewBaseMessage(snap2.Schema(), &snap2, "m11-host-test"))
	if err != nil {
		t.Fatalf("Marshal BaseMessage 2: %v", err)
	}
	if err := rt.NATSClient().PublishToStream(ctx, "entity.uxs.upsert", msg2); err != nil {
		t.Fatalf("PublishToStream 2: %v", err)
	}

	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"
	waitForCondition(t, 10*time.Second, "GraphQL entity reflects updated VehicleSnapshot + signal profile", func() bool {
		reqBody, _ := json.Marshal(map[string]any{
			"query":     `query($id: String!) { entity(id: $id) { kvRevision entity { id triples { predicate object } } } }`,
			"variables": map[string]any{"id": entityID},
		})
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(reqBody))
		if reqErr != nil {
			return false
		}
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			return false
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}

		var decoded struct {
			Data struct {
				Entity *struct {
					KVRevision uint64 `json:"kvRevision"`
					Entity     struct {
						ID      string `json:"id"`
						Triples []struct {
							Predicate string `json:"predicate"`
							Object    any    `json:"object"`
						} `json:"triples"`
					} `json:"entity"`
				} `json:"entity"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &decoded) != nil || decoded.Data.Entity == nil || decoded.Data.Entity.KVRevision < 2 {
			return false
		}

		byPred := make(map[string]any, len(decoded.Data.Entity.Entity.Triples))
		for _, tr := range decoded.Data.Entity.Entity.Triples {
			byPred[tr.Predicate] = tr.Object
		}
		if len(byPred) != 27 {
			return false
		}
		if byPred[vocabulary.EntityIndexingProfile] != vocabulary.IndexingProfileSignal {
			return false
		}
		if byPred[uxsvocab.PredicateDomainKind] != uxsvocab.DomainSurfaceBoat {
			return false
		}
		if byPred[uxsvocab.PredicateAuthorityState] != uxsvocab.AuthorityCompanionTeleop {
			return false
		}
		if byPred[uxsvocab.PredicateHealthArmed] != true {
			return false
		}
		// D2 Option A: flags and quaternion arrive as native JSON map/slice in GraphQL.
		flagsMap, ok := byPred[uxsvocab.PredicateHealthFlags].(map[string]any)
		if !ok || flagsMap["clock_sync_locked"] != true {
			return false
		}
		quatSlice, ok := byPred[uxsvocab.PredicateAttitudeQuaternion].([]any)
		return ok && len(quatSlice) == 4
	})

	// Deterministically wait for graph-index to finish re-indexing snap2 via /metrics
	// (no time.Sleep) and assert unchanged index-projection + zero extra predicate puts.
	metricsURL := fmt.Sprintf("http://127.0.0.1:%d/metrics", rt.Endpoints().MetricsPort)
	var metricsBody string
	waitForCondition(t, 10*time.Second, "graph-index processed second VehicleSnapshot with unchanged projection", func() bool {
		resp, getErr := http.Get(metricsURL)
		if getErr != nil {
			return false
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		metricsBody = string(raw)
		return strings.Contains(metricsBody, "semengine_graph_index_events_processed_total 2") &&
			strings.Contains(metricsBody, `semengine_graph_index_reindex_events_total{result="unchanged"} 1`)
	})
	if !strings.Contains(metricsBody, `semengine_graph_index_reconcile_operations_total{index_type="predicate",operation="put",result="success"} 27`) {
		t.Fatalf("expected exactly 27 predicate-index put operations across 2 snapshots; metrics:\n%s", metricsBody)
	}
	for _, pred := range expectedIndexPreds {
		entry, getErr := predBucket.Get(ctx, pred+"."+entityID)
		if getErr != nil {
			t.Fatalf("PREDICATE_INDEX missing %s.%s: %v", pred, entityID, getErr)
		}
		if entry.Revision() != initialRevs[pred] {
			t.Fatalf("PREDICATE_INDEX %s.%s revision = %d, want %d (unexpected rewrite)",
				pred, entityID, entry.Revision(), initialRevs[pred])
		}
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
func TestRuntimeMAVLinkThreeLaneUDPIngest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-m12-test",
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})

	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rt.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	endpoints := rt.Endpoints()
	ingestComp := rt.MAVLinkIngest()
	if ingestComp == nil || !ingestComp.BoundAddr().IsValid() {
		t.Fatalf("MAVLinkIngest = %v, expected active bound UDP component", ingestComp)
	}
	serverUDPAddr, err := net.ResolveUDPAddr("udp", endpoints.MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr(%q): %v", endpoints.MAVLinkUDPAddr, err)
	}

	// Connect WS #1 (bbops.telemetry.>) and WS #2 (ENTITY_STATES kv-watch) before sending UDP datagrams.
	telWS := dialWebSocketWithRetry(ctx, t, endpoints.TelemetryWS)
	defer func() { _ = telWS.Close() }()

	graphWS := dialWebSocketWithRetry(ctx, t, endpoints.GraphWS)
	defer func() { _ = graphWS.Close() }()
	// Drain initial empty-snapshot `synced` barrier on WS #2.
	for {
		f := readWSFrame(t, graphWS, 10*time.Second)
		if f.Type == "synced" {
			break
		}
	}

	openUDPClient := func() *net.UDPConn {
		c, listenErr := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
		if listenErr != nil {
			t.Fatalf("ListenUDP client: %v", listenErr)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	sendFrame := func(conn *net.UDPConn, sysid, compid, seq uint8, msg mavcodec.Message) {
		t.Helper()
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    seq,
			SystemID:    sysid,
			ComponentID: compid,
			Message:     msg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		if _, wErr := conn.WriteToUDP(raw, serverUDPAddr); wErr != nil {
			t.Fatalf("WriteToUDP: %v", wErr)
		}
	}

	noiseClient := openUDPClient()
	// 1. Send benign GCS HEARTBEAT (sysid=255), pre-admission kinematics (sysid=9), and corrupted datagram;
	// verify /readyz stays 200 READY and no ghost peer is admitted.
	sendFrame(noiseClient, 255, 190, 0, mavcodec.Heartbeat{Type: 6, Autopilot: 8})
	sendFrame(noiseClient, 9, 1, 1, mavcodec.LocalPositionNED{X: 42})
	if _, err := noiseClient.WriteToUDP([]byte{0xFD, 0x09, 0x00, 0x00, 0x01, 0x01, 0x01, 0xFF}, serverUDPAddr); err != nil {
		t.Fatalf("WriteToUDP corrupt: %v", err)
	}
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/readyz", http.StatusOK, "READY")
	if peers := ingestComp.Peers(); len(peers) != 0 {
		t.Fatalf("unexpected ghost peers admitted from noise traffic: %+v", peers)
	}

	// 2. Open 3 vehicle UDP sockets: sysid=1 (Quadcopter), sysid=2 (Rover), sysid=3 (SurfaceBoat).
	s45 := float32(math.Sqrt2 / 2)
	vehicles := []struct {
		sysid   uint8
		domain  mavcodec.VehicleDomain
		domName string
		quat    [4]float32
		wantYaw float64
		latE7   int32
		lonE7   int32
		conn    *net.UDPConn
	}{
		{
			sysid: 1, domain: mavcodec.DomainQuadcopter, domName: uxsvocab.DomainQuadcopter,
			quat: [4]float32{s45, 0, 0, s45}, wantYaw: 90.0,
			latE7: 377749000, lonE7: -1224194000, conn: openUDPClient(),
		},
		{
			sysid: 2, domain: mavcodec.DomainRover, domName: uxsvocab.DomainRover,
			quat: [4]float32{0, 0, 0, 1}, wantYaw: 180.0,
			latE7: 377750000, lonE7: -1224195000, conn: openUDPClient(),
		},
		{
			sysid: 3, domain: mavcodec.DomainSurfaceBoat, domName: uxsvocab.DomainSurfaceBoat,
			quat: [4]float32{s45, 0, 0, -s45}, wantYaw: 270.0,
			latE7: 377751000, lonE7: -1224196000, conn: openUDPClient(),
		},
	}

	for _, v := range vehicles {
		hb, hbErr := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
			Armed: true,
			Custom: mavcodec.CustomMode{
				Domain:           v.domain,
				ControlAuthority: mavcodec.AuthorityCompanionTeleop,
				CompanionMode:    mavcodec.ModeTeleopVelocity,
				LinkTier:         mavcodec.LinkTierSITLLocal,
				HealthFlags:      uxsvocab.HealthFlags{ClockSyncLocked: true, CompanionTrunkHealthy: true},
			},
		})
		if hbErr != nil {
			t.Fatalf("EncodeVehicleHeartbeat(%d): %v", v.sysid, hbErr)
		}
		sendFrame(v.conn, v.sysid, 1, 1, hb)
	}

	waitForCondition(t, 5*time.Second, "all 3 vehicle UDP peer endpoints recorded", func() bool {
		for _, v := range vehicles {
			gotPeer, ok := ingestComp.PeerAddr(v.sysid)
			wantPeer := v.conn.LocalAddr().(*net.UDPAddr).AddrPort()
			if !ok || gotPeer != wantPeer {
				return false
			}
		}
		return true
	})

	// Stream #1 SYS_STATUS (with nonzero historical failsafe count on join to verify no false baseline alert),
	// #31 ATTITUDE_QUATERNION, #32 LOCAL_POSITION_NED, and #33 GLOBAL_POSITION_INT
	// (with Hdg=4500 which must NOT override #31's quaternion yaw!).
	for _, v := range vehicles {
		sendFrame(v.conn, v.sysid, 1, 2, mavcodec.SysStatus{
			Load: 950, ErrorsComm: 1, ErrorsCount1: uint16(v.sysid), ErrorsCount2: 1400, ErrorsCount3: 600,
		})
		sendFrame(v.conn, v.sysid, 1, 3, mavcodec.AttitudeQuaternion{
			Q1: v.quat[0], Q2: v.quat[1], Q3: v.quat[2], Q4: v.quat[3], Yawspeed: 0.15,
		})
		sendFrame(v.conn, v.sysid, 1, 4, mavcodec.LocalPositionNED{
			X: float32(v.sysid) * 10, Y: -5, Z: -20, Vx: 2.5, Vy: -0.5, Vz: 0,
		})
		sendFrame(v.conn, v.sysid, 1, 5, mavcodec.GlobalPositionInt{
			Lat: v.latE7, Lon: v.lonE7, Alt: 15000, Hdg: 4500,
		})
	}

	// Inject sanitized-out bad packets (NaN #31 and out-of-bounds #33) from noiseClient for sysid=1;
	// verify /readyz stays 200 READY and sysid=1's PeerAddr is preserved.
	sendFrame(noiseClient, 1, 1, 90, mavcodec.AttitudeQuaternion{Q1: float32(math.NaN())})
	sendFrame(noiseClient, 1, 1, 91, mavcodec.GlobalPositionInt{Lat: 900_000_001, Lon: 0, Hdg: 0})
	assertHTTPGet(t, endpoints.HTTPBaseURL+"/readyz", http.StatusOK, "READY")

	// Verify Lane 1: WS #1 receives all 9 uncoalesced TelemetryFrames (#31 seq=3, #32 seq=4, #33 seq=5)
	// on exact concrete subjects bbops.telemetry.{1,2,3} without any spurious baseline TransitionEvent.
	type receivedTelemetry struct {
		subject string
		frame   mavlink.TelemetryFrame
	}
	gotTelemetry := make(map[uint8][]receivedTelemetry, 3)
	seenFinalSeq := make(map[uint8]bool, len(vehicles))
	totalFrames := 0
	for totalFrames < 9 && len(seenFinalSeq) < len(vehicles) {
		wsFrame := readWSFrame(t, telWS, 5*time.Second)
		if wsFrame.Type != "data" {
			continue
		}
		if strings.HasPrefix(wsFrame.Subject, "bbops.telemetry.events.") {
			t.Fatalf("unexpected pre-transition Lane 3 event on %s: %s", wsFrame.Subject, string(wsFrame.Payload))
		}
		var tf mavlink.TelemetryFrame
		if err := json.Unmarshal(wsFrame.Payload, &tf); err != nil {
			t.Fatalf("unmarshal WS #1 TelemetryFrame (%s): %v", wsFrame.Subject, err)
		}
		gotTelemetry[tf.SysID] = append(gotTelemetry[tf.SysID], receivedTelemetry{
			subject: wsFrame.Subject,
			frame:   tf,
		})
		if tf.Seq == 5 {
			seenFinalSeq[tf.SysID] = true
		}
		totalFrames++
	}
	type seqMsgPair struct {
		seq   uint8
		msgID uint32
	}
	wantSeqMsgs := []seqMsgPair{
		{seq: 3, msgID: mavcodec.MsgIDAttitudeQuaternion},
		{seq: 4, msgID: mavcodec.MsgIDLocalPositionNED},
		{seq: 5, msgID: mavcodec.MsgIDGlobalPositionInt},
	}
	for _, v := range vehicles {
		frames := gotTelemetry[v.sysid]
		if len(frames) != len(wantSeqMsgs) {
			t.Fatalf("sysid=%d WS #1 frame count = %d (%+v), want %d (#31, #32, #33)",
				v.sysid, len(frames), frames, len(wantSeqMsgs))
		}
		wantPeer := v.conn.LocalAddr().(*net.UDPAddr).AddrPort()
		wantKey, kErr := uxsvocab.FormatVehicleKey(wantPeer, v.sysid)
		if kErr != nil {
			t.Fatalf("FormatVehicleKey(%v, %d): %v", wantPeer, v.sysid, kErr)
		}
		wantSubject := "bbops.telemetry." + wantKey
		gotPairs := make([]seqMsgPair, 0, len(frames))
		for _, rec := range frames {
			if rec.subject != wantSubject {
				t.Fatalf("sysid=%d WS #1 subject = %q, want %q", v.sysid, rec.subject, wantSubject)
			}
			gotPairs = append(gotPairs, seqMsgPair{seq: rec.frame.Seq, msgID: rec.frame.MsgID})
		}
		if !slices.Equal(gotPairs, wantSeqMsgs) {
			t.Fatalf("sysid=%d WS #1 (seq, msg_id) sequence = %+v, want %+v", v.sysid, gotPairs, wantSeqMsgs)
		}
		tf := frames[len(frames)-1].frame
		if tf.Domain != v.domName || !tf.HasGlobalPos || tf.NEDXYZ[0] != float64(v.sysid)*10 || math.Abs(tf.HdgDeg-v.wantYaw) > 1e-2 {
			t.Fatalf("sysid=%d fused WS #1 TelemetryFrame = %+v, want domain=%s nedX=%v yaw=%v HasGlobalPos=true",
				v.sysid, tf, v.domName, float64(v.sysid)*10, v.wantYaw)
		}
		if gotPeer, ok := ingestComp.PeerAddr(v.sysid); !ok || gotPeer != wantPeer {
			t.Fatalf("sysid=%d PeerAddr = (%v, %v), want (%v, true)", v.sysid, gotPeer, ok, wantPeer)
		}
	}

	// Verify Lane 2: 1 Hz periodic coalesced batch materializes all 3 vehicle entities in ENTITY_STATES + WS #2.
	platform := rt.Platform()
	wantEntities := make(map[string]bool, 3)
	for _, v := range vehicles {
		eid, idErr := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, v.conn.LocalAddr().(*net.UDPAddr).AddrPort(), v.sysid)
		if idErr != nil {
			t.Fatalf("VehicleEntityIDForEndpoint(%d): %v", v.sysid, idErr)
		}
		wantEntities[eid] = false
	}
	seenCount := 0
	for seenCount < 3 {
		wsFrame := readWSFrame(t, graphWS, 5*time.Second)
		if wsFrame.Type == "put" && wsFrame.Bucket == graph.BucketEntityStates {
			if seen, tracked := wantEntities[wsFrame.Key]; tracked && !seen {
				wantEntities[wsFrame.Key] = true
				seenCount++
			}
		}
	}

	// 3. Verify Lane 3 instant edge dual-route (< 1 Hz periodic cadence):
	//    - sysid=1: HEARTBEAT authority preemption CompanionTeleop -> DirectCRSFOverride + TeleopDeadmanClamped
	//    - sysid=2: #1 SYS_STATUS failsafe increment 2 -> 3
	//    - sysid=3: #253 STATUSTEXT "USV HOLD ENGAGED"
	edgeStart := time.Now()
	crsfHB, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed: true,
		Custom: mavcodec.CustomMode{
			Domain:           mavcodec.DomainQuadcopter,
			ControlAuthority: mavcodec.AuthorityDirectCRSFOverride,
			CompanionMode:    mavcodec.ModeHoldPosition,
			LinkTier:         mavcodec.LinkTierMeshHighRate,
			HealthFlags:      uxsvocab.HealthFlags{ClockSyncLocked: true, TeleopDeadmanClamped: true, CRSFLinkHealthy: true},
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat CRSF override: %v", err)
	}
	sendFrame(vehicles[0].conn, 1, 1, 50, crsfHB)
	sendFrame(vehicles[1].conn, 2, 1, 50, mavcodec.SysStatus{Load: 1100, ErrorsCount1: 3})
	sendFrame(vehicles[2].conn, 3, 1, 50, mavcodec.StatusText{Severity: 3, Text: "USV HOLD ENGAGED"})

	gotEvents := make(map[uint8]mavlink.TransitionEvent, 3)
	for len(gotEvents) < 3 {
		wsFrame := readWSFrame(t, telWS, 5*time.Second)
		if wsFrame.Type != "data" || !strings.HasPrefix(wsFrame.Subject, "bbops.telemetry.events.") {
			continue
		}
		var ev mavlink.TransitionEvent
		if err := json.Unmarshal(wsFrame.Payload, &ev); err != nil {
			t.Fatalf("unmarshal WS #1 TransitionEvent (%s): %v", wsFrame.Subject, err)
		}
		gotEvents[ev.SysID] = ev
	}
	if ev1 := gotEvents[1]; ev1.Kind != mavlink.EventKindHeartbeatEdge ||
		ev1.Authority != uxsvocab.AuthorityDirectCRSFOverride ||
		ev1.PrevAuthority != uxsvocab.AuthorityCompanionTeleop ||
		!ev1.Flags.TeleopDeadmanClamped {
		t.Fatalf("sysid=1 Lane 3 TransitionEvent = %+v", ev1)
	}
	if ev2 := gotEvents[2]; ev2.Kind != mavlink.EventKindFailsafeIncrement || ev2.Failsafes != 3 {
		t.Fatalf("sysid=2 Lane 3 TransitionEvent = %+v", ev2)
	}
	if ev3 := gotEvents[3]; ev3.Kind != mavlink.EventKindStatusText || ev3.StatusText == nil || ev3.StatusText.Text != "USV HOLD ENGAGED" {
		t.Fatalf("sysid=3 Lane 3 TransitionEvent = %+v", ev3)
	}

	// Verify out-of-band SKG upsert converges in GraphQL / ENTITY_STATES without waiting for the 1000ms periodic tick!
	vehicle1ID, _ := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, vehicles[0].conn.LocalAddr().(*net.UDPAddr).AddrPort(), 1)
	gqlURL := endpoints.HTTPBaseURL + "/graph-gateway/graphql"
	waitForCondition(t, 5*time.Second, "GraphQL reflects urgent DirectCRSFOverride edge on vehicle.1", func() bool {
		reqBody, _ := json.Marshal(map[string]any{
			"query":     `query($id: String!) { entity(id: $id) { entity { triples { predicate object } } } }`,
			"variables": map[string]any{"id": vehicle1ID},
		})
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(reqBody))
		if reqErr != nil {
			return false
		}
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			return false
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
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
			return false
		}
		byPred := make(map[string]any, len(decoded.Data.Entity.Entity.Triples))
		for _, tr := range decoded.Data.Entity.Entity.Triples {
			byPred[tr.Predicate] = tr.Object
		}
		return len(byPred) == 27 &&
			byPred[vocabulary.EntityIndexingProfile] == vocabulary.IndexingProfileSignal &&
			byPred[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityDirectCRSFOverride
	})
	if edgeElapsed := time.Since(edgeStart); edgeElapsed >= 850*time.Millisecond {
		t.Fatalf("urgent Lane 3 edge + SKG GraphQL convergence took %v, expected out-of-band flush well below 1s periodic tick", edgeElapsed)
	}
}

// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
func TestRuntimeMAVLinkLinkLossSilenceAndRestoration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	flowCfg, err := config.NewLoader().LoadFromBytes(configs.DefaultFlowJSON)
	if err != nil {
		t.Fatalf("LoadFromBytes: %v", err)
	}
	ingestCompCfg := flowCfg.Components[host.MAVLinkIngestComponent]
	var rawIngest map[string]any
	if uErr := json.Unmarshal(ingestCompCfg.Config, &rawIngest); uErr != nil {
		t.Fatalf("Unmarshal mavlink-ingest config: %v", uErr)
	}
	rawIngest["skg_hz"] = 5
	rawIngest["link_timeout_ms"] = 800
	rawIngest["supervisory_timeout_ms"] = 1800
	patchedIngest, err := json.Marshal(rawIngest)
	if err != nil {
		t.Fatalf("Marshal patched mavlink-ingest config: %v", err)
	}
	ingestCompCfg.Config = patchedIngest
	flowCfg.Components[host.MAVLinkIngestComponent] = ingestCompCfg

	rawFlow, err := json.Marshal(flowCfg)
	if err != nil {
		t.Fatalf("Marshal patched flow: %v", err)
	}
	flowPath := filepath.Join(t.TempDir(), "flow-link-loss.json")
	if wErr := os.WriteFile(flowPath, rawFlow, 0o600); wErr != nil {
		t.Fatalf("WriteFile(%q): %v", flowPath, wErr)
	}

	rt, err := host.StartEphemeral(ctx, host.Options{
		ConfigPath: flowPath,
		DataDir:    t.TempDir(),
		UIDir:      t.TempDir(),
		Version:    "v0.1.0-link-loss-test",
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})

	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rt.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	endpoints := rt.Endpoints()
	serverUDPAddr, err := net.ResolveUDPAddr("udp", endpoints.MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr(%q): %v", endpoints.MAVLinkUDPAddr, err)
	}
	telWS := dialWebSocketWithRetry(ctx, t, endpoints.TelemetryWS)
	defer func() { _ = telWS.Close() }()

	udpClient, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = udpClient.Close() }()

	sendFrame := func(sysid, seq uint8, msg mavcodec.Message) {
		t.Helper()
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    seq,
			SystemID:    sysid,
			ComponentID: 1,
			Message:     msg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		if _, wErr := udpClient.WriteToUDP(raw, serverUDPAddr); wErr != nil {
			t.Fatalf("WriteToUDP: %v", wErr)
		}
	}

	// Admit sysid=1 (sitl-local, 800ms timeout, DirectCRSFOverride + Failsafes=2) and
	// sysid=2 (mesh-supervisory, 1800ms timeout, CompanionAutonomous).
	hb1, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed: true,
		Custom: mavcodec.CustomMode{
			Domain:           mavcodec.DomainQuadcopter,
			ControlAuthority: mavcodec.AuthorityDirectCRSFOverride,
			CompanionMode:    mavcodec.ModeHoldPosition,
			LinkTier:         mavcodec.LinkTierSITLLocal,
			HealthFlags:      uxsvocab.HealthFlags{TeleopDeadmanClamped: true, CRSFLinkHealthy: true},
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat(1): %v", err)
	}
	hb2, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed: true,
		Custom: mavcodec.CustomMode{
			Domain:           mavcodec.DomainRover,
			ControlAuthority: mavcodec.AuthorityCompanionAutonomous,
			CompanionMode:    mavcodec.ModeAutonomousVelocity,
			LinkTier:         mavcodec.LinkTierMeshSupervisory,
			HealthFlags:      uxsvocab.HealthFlags{ClockSyncLocked: true},
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat(2): %v", err)
	}
	sendFrame(1, 1, hb1)
	sendFrame(1, 2, mavcodec.SysStatus{Load: 950, ErrorsCount1: 2})
	sendFrame(2, 1, hb2)

	platform := rt.Platform()
	clientAP := udpClient.LocalAddr().(*net.UDPAddr).AddrPort()
	vkey1, _ := uxsvocab.FormatVehicleKey(clientAP, 1)
	vehicle1ID, _ := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, clientAP, 1)
	vehicle2ID, _ := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, clientAP, 2)
	entityBucket, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketEntityStates)
	if err != nil {
		t.Fatalf("lookup ENTITY_STATES: %v", err)
	}
	gqlURL := endpoints.HTTPBaseURL + "/graph-gateway/graphql"

	queryEntityPredicates := func(id string) (map[string]any, uint64, bool) {
		reqBody, _ := json.Marshal(map[string]any{
			"query":     `query($id: String!) { entity(id: $id) { kvRevision entity { triples { predicate object } } } }`,
			"variables": map[string]any{"id": id},
		})
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, gqlURL, bytes.NewReader(reqBody))
		if reqErr != nil {
			return nil, 0, false
		}
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			return nil, 0, false
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, 0, false
		}
		var decoded struct {
			Data struct {
				Entity *struct {
					KVRevision uint64 `json:"kvRevision"`
					Entity     struct {
						Triples []struct {
							Predicate string `json:"predicate"`
							Object    any    `json:"object"`
						} `json:"triples"`
					} `json:"entity"`
				} `json:"entity"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &decoded) != nil || decoded.Data.Entity == nil {
			return nil, 0, false
		}
		byPred := make(map[string]any, len(decoded.Data.Entity.Entity.Triples))
		for _, tr := range decoded.Data.Entity.Entity.Triples {
			byPred[tr.Predicate] = tr.Object
		}
		return byPred, decoded.Data.Entity.KVRevision, true
	}

	waitForCondition(t, 5*time.Second, "initial SKG materialization for vehicle.1 (Failsafes=2) and vehicle.2", func() bool {
		preds1, _, ok1 := queryEntityPredicates(vehicle1ID)
		preds2, _, ok2 := queryEntityPredicates(vehicle2ID)
		return ok1 && ok2 &&
			preds1[uxsvocab.PredicateAuthorityState] == uxsvocab.AuthorityDirectCRSFOverride &&
			preds1[uxsvocab.PredicateHealthFailsafes] == float64(2) &&
			preds2[uxsvocab.PredicateLinkTier] == uxsvocab.LinkTierMeshSupervisory
	})

	entry1Initial, err := entityBucket.Get(ctx, vehicle1ID)
	if err != nil {
		t.Fatalf("ENTITY_STATES.Get(%q) initial: %v", vehicle1ID, err)
	}
	entry2Initial, err := entityBucket.Get(ctx, vehicle2ID)
	if err != nil {
		t.Fatalf("ENTITY_STATES.Get(%q) initial: %v", vehicle2ID, err)
	}
	rev1Initial := entry1Initial.Revision()
	maxInitialRev := max(rev1Initial, entry2Initial.Revision())

	// Phase 1 — LinkTier-scaled silence ordering & silent SKG non-re-upsert:
	// - sysid=1 (`sitl-local`, 800ms) MUST emit `link_lost` first while sysid=2 (`mesh-supervisory`, 1800ms) stays alive.
	// - sysid=2 MUST emit `link_lost` after ~1800ms with zero duplicate `link_lost` for sysid=1.
	var lostOrder []mavlink.TransitionEvent
	for len(lostOrder) < 2 {
		wsFrame := readWSFrame(t, telWS, 5*time.Second)
		if wsFrame.Type != "data" || !strings.HasPrefix(wsFrame.Subject, "bbops.telemetry.events.") {
			continue
		}
		var ev mavlink.TransitionEvent
		if uErr := json.Unmarshal(wsFrame.Payload, &ev); uErr != nil {
			t.Fatalf("unmarshal link_lost TransitionEvent: %v", uErr)
		}
		if ev.Kind != mavlink.EventKindLinkLost {
			t.Fatalf("unexpected Lane 3 event during initial silence = %+v, want link_lost", ev)
		}
		lostOrder = append(lostOrder, ev)
	}
	if lostOrder[0].SysID != 1 || lostOrder[0].Seq != 2 ||
		lostOrder[0].Authority != uxsvocab.AuthorityDirectCRSFOverride || lostOrder[0].Failsafes != 2 {
		t.Fatalf("first link_lost = %+v, want sysid=1 seq=2 preserving DirectCRSFOverride and Failsafes=2", lostOrder[0])
	}
	if lostOrder[1].SysID != 2 || lostOrder[1].Seq != 1 || lostOrder[1].LinkTier != uxsvocab.LinkTierMeshSupervisory {
		t.Fatalf("second link_lost = %+v, want sysid=2 seq=1 mesh-supervisory", lostOrder[1])
	}

	// Across ~1800ms of 5 Hz periodic ticks while silent, vehicle.1 MUST NOT have been redundantly
	// re-upserted into ENTITY_STATES, while retaining all 27 predicates in GraphQL.
	entry1DuringSilence, err := entityBucket.Get(ctx, vehicle1ID)
	if err != nil {
		t.Fatalf("ENTITY_STATES.Get(%q) during silence: %v", vehicle1ID, err)
	}
	if entry1DuringSilence.Revision() != rev1Initial {
		t.Fatalf("vehicle.1 ENTITY_STATES revision advanced while silent (%d -> %d), want %d",
			rev1Initial, entry1DuringSilence.Revision(), rev1Initial)
	}
	predsSilent, _, okSilent := queryEntityPredicates(vehicle1ID)
	if !okSilent || len(predsSilent) != 27 ||
		predsSilent[uxsvocab.PredicateAuthorityState] != uxsvocab.AuthorityDirectCRSFOverride ||
		predsSilent[uxsvocab.PredicateHealthFailsafes] != float64(2) {
		t.Fatalf("retained GraphQL predicates during silence = (%+v, ok=%v), want 27 predicates with DirectCRSFOverride & Failsafes=2",
			predsSilent, okSilent)
	}

	// Phase 2 — Restoring #253 STATUSTEXT followed immediately by steady-state #253 STATUSTEXT:
	// Sent back-to-back before waiting on WebSocket or KV so slow KV reads can never race the silence timer.
	// WS #1 MUST deliver [link_restored(seq=3), statustext(seq=3), statustext(seq=4)], and ENTITY_STATES
	// MUST advance by exactly 1 bucket revision (`maxInitialRev + 1`) for the pair.
	sendFrame(1, 3, mavcodec.StatusText{Severity: 5, Text: "RESTORE VIA STATUSTEXT"})
	sendFrame(1, 4, mavcodec.StatusText{Severity: 6, Text: "BENCH READY"})

	var pairEvents []mavlink.TransitionEvent
	for len(pairEvents) < 3 {
		wsFrame := readWSFrame(t, telWS, 5*time.Second)
		if wsFrame.Type != "data" || !strings.HasPrefix(wsFrame.Subject, "bbops.telemetry.events.") {
			continue
		}
		var ev mavlink.TransitionEvent
		if uErr := json.Unmarshal(wsFrame.Payload, &ev); uErr != nil {
			t.Fatalf("unmarshal STATUSTEXT pair TransitionEvent: %v", uErr)
		}
		pairEvents = append(pairEvents, ev)
	}
	if pairEvents[0].SysID != 1 || pairEvents[0].Kind != mavlink.EventKindLinkRestored || pairEvents[0].Seq != 3 ||
		pairEvents[1].SysID != 1 || pairEvents[1].Kind != mavlink.EventKindStatusText || pairEvents[1].Seq != 3 ||
		pairEvents[1].StatusText == nil || pairEvents[1].StatusText.Text != "RESTORE VIA STATUSTEXT" ||
		pairEvents[2].SysID != 1 || pairEvents[2].Kind != mavlink.EventKindStatusText || pairEvents[2].Seq != 4 ||
		pairEvents[2].StatusText == nil || pairEvents[2].StatusText.Text != "BENCH READY" {
		t.Fatalf("STATUSTEXT [restore, steady] pair events = %+v, want [link_restored(3), statustext(3), statustext(4)]", pairEvents)
	}

	var rev1AfterPair uint64
	waitForCondition(t, 5*time.Second, "vehicle.1 ENTITY_STATES single urgent flush on STATUSTEXT pair", func() bool {
		entry1, err1 := entityBucket.Get(ctx, vehicle1ID)
		if err1 != nil || entry1.Revision() <= maxInitialRev {
			return false
		}
		rev1AfterPair = entry1.Revision()
		return true
	})
	if rev1AfterPair != maxInitialRev+1 {
		t.Fatalf("vehicle.1 ENTITY_STATES revision after [restoring, steady] STATUSTEXT pair = %d, want %d (single upsert)",
			rev1AfterPair, maxInitialRev+1)
	}

	// Phase 3 — Await sysid=1's next silence timeout (seq=4), confirm neither steady-state STATUSTEXT
	// nor subsequent periodic ticks wrote a second upsert, then verify #32 LOCAL_POSITION_NED restoration order.
	for {
		wsFrame := readWSFrame(t, telWS, 5*time.Second)
		if wsFrame.Type != "data" || !strings.HasPrefix(wsFrame.Subject, "bbops.telemetry.events.") {
			continue
		}
		var ev mavlink.TransitionEvent
		if uErr := json.Unmarshal(wsFrame.Payload, &ev); uErr != nil {
			t.Fatalf("unmarshal post-pair silence TransitionEvent: %v", uErr)
		}
		if ev.SysID != 1 || ev.Kind != mavlink.EventKindLinkLost || ev.Seq != 4 {
			t.Fatalf("post-pair silence event = %+v, want sysid=1 link_lost seq=4 (with zero duplicate sysid=2 link_lost)", ev)
		}
		break
	}
	entry1SecondSilence, err := entityBucket.Get(ctx, vehicle1ID)
	if err != nil {
		t.Fatalf("ENTITY_STATES.Get(%q) post-pair silence: %v", vehicle1ID, err)
	}
	if entry1SecondSilence.Revision() != rev1AfterPair {
		t.Fatalf("vehicle.1 ENTITY_STATES revision advanced after steady STATUSTEXT / second silence (%d -> %d), want %d",
			rev1AfterPair, entry1SecondSilence.Revision(), rev1AfterPair)
	}

	// Phase 4 — Resume UDP traffic on sysid=1 with #32 LOCAL_POSITION_NED:
	// 1. WS #1 MUST deliver `link_restored` (`bbops.telemetry.events.1`) BEFORE the resuming TelemetryFrame (`bbops.telemetry.1`).
	// 2. Urgent SKG sync on `link_restored` MUST immediately advance vehicle.1 in ENTITY_STATES.
	sendFrame(1, 5, mavcodec.LocalPositionNED{X: 33, Y: -4, Z: -12})

	wantEventSubj1 := "bbops.telemetry.events." + vkey1
	wantTelSubj1 := "bbops.telemetry." + vkey1
	var resumeSubjects []string
	for len(resumeSubjects) < 2 {
		wsFrame := readWSFrame(t, telWS, 5*time.Second)
		if wsFrame.Type != "data" {
			continue
		}
		switch wsFrame.Subject {
		case wantEventSubj1:
			var ev mavlink.TransitionEvent
			if uErr := json.Unmarshal(wsFrame.Payload, &ev); uErr != nil {
				t.Fatalf("unmarshal link_restored: %v", uErr)
			}
			if ev.Kind != mavlink.EventKindLinkRestored || ev.Seq != 5 {
				t.Fatalf("event on resume = %+v, want link_restored seq=5", ev)
			}
			resumeSubjects = append(resumeSubjects, wsFrame.Subject)
		case wantTelSubj1:
			var tf mavlink.TelemetryFrame
			if uErr := json.Unmarshal(wsFrame.Payload, &tf); uErr != nil {
				t.Fatalf("unmarshal TelemetryFrame on resume: %v", uErr)
			}
			if !tf.HasLocalPos || tf.NEDXYZ[0] != 33 {
				t.Fatalf("resuming TelemetryFrame = %+v, want NEDXYZ[0]=33", tf)
			}
			resumeSubjects = append(resumeSubjects, wsFrame.Subject)
		}
	}
	if !slices.Equal(resumeSubjects, []string{wantEventSubj1, wantTelSubj1}) {
		t.Fatalf("WS #1 resume ordering = %v, want [%s, %s]", resumeSubjects, wantEventSubj1, wantTelSubj1)
	}

	waitForCondition(t, 5*time.Second, "vehicle.1 ENTITY_STATES revision advances on link_restored", func() bool {
		entry, getErr := entityBucket.Get(ctx, vehicle1ID)
		return getErr == nil && entry.Revision() > rev1AfterPair
	})
}

// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestRuntimeWarmBootPersistedFlowPreservesOperatorSettings(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	seedKV := func(t *testing.T, dataDir string, mutate func(*config.Config)) {
		t.Helper()
		seedCfg, err := config.NewLoader().LoadFromBytes(configs.DefaultFlowJSON)
		if err != nil {
			t.Fatalf("LoadFromBytes: %v", err)
		}
		if mutate != nil {
			mutate(seedCfg)
		}

		srv, err := natsserver.NewServer(&natsserver.Options{
			Host:      "127.0.0.1",
			Port:      -1,
			NoLog:     true,
			NoSigs:    true,
			JetStream: true,
			StoreDir:  filepath.Join(dataDir, "jetstream"),
		})
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		srv.Start()
		if !srv.ReadyForConnections(10 * time.Second) {
			srv.Shutdown()
			srv.WaitForShutdown()
			t.Fatal("seed embedded NATS did not become ready")
		}
		defer func() {
			srv.Shutdown()
			srv.WaitForShutdown()
		}()

		discardLogger := slog.New(slog.DiscardHandler)
		seedCfg.NATS.URLs = []string{srv.ClientURL()}
		client, err := natsclient.NewClient(srv.ClientURL(), natsclient.WithLogger(discardLogger))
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

		if err := config.NewStreamsManager(client, discardLogger).EnsureStreams(ctx, seedCfg); err != nil {
			t.Fatalf("EnsureStreams: %v", err)
		}
		cfgMgr, err := config.NewConfigManager(seedCfg, client, discardLogger)
		if err != nil {
			t.Fatalf("NewConfigManager: %v", err)
		}
		if err := cfgMgr.Start(ctx); err != nil {
			t.Fatalf("cfgMgr.Start: %v", err)
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := cfgMgr.Stop(stopCtx); err != nil {
			t.Fatalf("cfgMgr.Stop: %v", err)
		}
	}

	// 1. Seed a valid persisted JetStream directory with operator customizations:
	//    - metrics.config.path = "/operator-custom-metrics" (default "/metrics")
	//    - telemetry-websocket output path = "/operator-tel-ws" (default "/ws")
	//    - graph-index.config.coalesce_ms = 225 (default 500)
	dataDir := t.TempDir()
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>warm-cop</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	seedKV(t, dataDir, func(c *config.Config) {
		metricsSvc := c.Services["metrics"]
		metricsSvc.Enabled = true
		metricsSvc.Config = json.RawMessage(`{"port":9090,"path":"/operator-custom-metrics"}`)
		c.Services["metrics"] = metricsSvc

		giComp := c.Components["graph-index"]
		var giDoc map[string]any
		if err := json.Unmarshal(giComp.Config, &giDoc); err != nil {
			t.Fatalf("decode graph-index config: %v", err)
		}
		giDoc["coalesce_ms"] = 225
		rawGI, err := json.Marshal(giDoc)
		if err != nil {
			t.Fatalf("encode graph-index config: %v", err)
		}
		giComp.Config = rawGI
		c.Components["graph-index"] = giComp

		telComp := c.Components[host.TelemetryWSComponent]
		var telDoc map[string]any
		if err := json.Unmarshal(telComp.Config, &telDoc); err != nil {
			t.Fatalf("decode telemetry-websocket config: %v", err)
		}
		telDoc["path"] = "/operator-tel-ws"
		rawTel, err := json.Marshal(telDoc)
		if err != nil {
			t.Fatalf("encode telemetry-websocket config: %v", err)
		}
		telComp.Config = rawTel
		c.Components[host.TelemetryWSComponent] = telComp
	})

	// 2. Boot the upgraded M1.2 runtime against the pre-M1.2 dataDir using the default embedded flow.
	metricsPorts, err := host.AllocateLoopbackPorts(1)
	if err != nil {
		t.Fatalf("AllocateLoopbackPorts: %v", err)
	}
	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir:   dataDir,
		UIDir:     uiDir,
		Version:   "v0.3.0-m1.2",
		Overrides: host.PortOverrides{MetricsPort: metricsPorts[0]},
	}, 3)
	if err != nil {
		t.Fatalf("upgrade StartEphemeral failed: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("upgraded Stop: %v", stopErr)
		}
	})

	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rt.WaitReady(readyCtx); err != nil {
		t.Fatalf("upgraded WaitReady: %v", err)
	}

	ep := rt.Endpoints()
	assertHTTPGet(t, ep.HTTPBaseURL+"/readyz", http.StatusOK, "READY")

	// 3. Verify existing customized operator settings were preserved (not wiped out by file push).
	if !strings.HasSuffix(ep.TelemetryWS, "/operator-tel-ws") {
		t.Fatalf("upgraded TelemetryWS = %q, want preserved /operator-tel-ws suffix", ep.TelemetryWS)
	}
	customMetricsURL := fmt.Sprintf("http://127.0.0.1:%d/operator-custom-metrics", ep.MetricsPort)
	respCustom, err := http.Get(customMetricsURL) //nolint:noctx
	if err != nil {
		t.Fatalf("GET %s: %v", customMetricsURL, err)
	}
	metricsBody, _ := io.ReadAll(respCustom.Body)
	_ = respCustom.Body.Close()
	if respCustom.StatusCode != http.StatusOK || !bytes.Contains(metricsBody, []byte("go_goroutines")) {
		t.Fatalf("GET %s = (%d, %d bytes), want 200 Prometheus payload on preserved operator metrics path",
			customMetricsURL, respCustom.StatusCode, len(metricsBody))
	}
	defaultTelWSURL := strings.TrimSuffix(ep.TelemetryWS, "/operator-tel-ws") + "/ws"
	if badConn, badResp, badErr := websocket.DefaultDialer.DialContext(ctx, defaultTelWSURL, nil); badErr == nil {
		_ = badConn.Close()
		t.Fatalf("dial %s unexpectedly succeeded when operator customized path to /operator-tel-ws", defaultTelWSURL)
	} else if badResp != nil && badResp.Body != nil {
		_ = badResp.Body.Close()
	}

	js, err := rt.NATSClient().JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}
	kv, err := js.KeyValue(ctx, bucketName)
	if err != nil {
		t.Fatalf("KeyValue(%q): %v", bucketName, err)
	}
	giEntry, err := kv.Get(ctx, "components.graph-index")
	if err != nil {
		t.Fatalf("kv.Get components.graph-index: %v", err)
	}
	var persistedGI struct {
		Config struct {
			CoalesceMS int `json:"coalesce_ms"`
		} `json:"config"`
	}
	if err := json.Unmarshal(giEntry.Value(), &persistedGI); err != nil {
		t.Fatalf("decode persisted graph-index: %v", err)
	}
	if persistedGI.Config.CoalesceMS != 225 {
		t.Fatalf("persisted graph-index coalesce_ms = %d, want preserved 225", persistedGI.Config.CoalesceMS)
	}
	mavEntry, err := kv.Get(ctx, "components."+host.MAVLinkIngestComponent)
	if err != nil {
		t.Fatalf("kv.Get components.%s: %v", host.MAVLinkIngestComponent, err)
	}
	if !bytes.Contains(mavEntry.Value(), []byte(`"mavlink-udp"`)) || !bytes.Contains(mavEntry.Value(), []byte(`14550`)) {
		t.Fatalf("persisted %s = %s, want factory mavlink-udp with un-overridden port 14550", host.MAVLinkIngestComponent, string(mavEntry.Value()))
	}

	// 4. Verify the migrated MAVLink UDP listener is bound and streams live telemetry onto the customized WS #1 path.
	ingestComp := rt.MAVLinkIngest()
	if ingestComp == nil || ingestComp.BoundAddr().String() != ep.MAVLinkUDPAddr {
		t.Fatalf("upgraded MAVLinkIngest = %v, want bound %s", ingestComp, ep.MAVLinkUDPAddr)
	}
	telWS := dialWebSocketWithRetry(ctx, t, ep.TelemetryWS)
	defer func() { _ = telWS.Close() }()

	udpDst, err := net.ResolveUDPAddr("udp", ep.MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr(%q): %v", ep.MAVLinkUDPAddr, err)
	}
	udpClient, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = udpClient.Close() }()

	hbMsg, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed: true,
		Custom: mavcodec.CustomMode{
			Domain:           mavcodec.DomainRover,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
			CompanionMode:    mavcodec.ModeTeleopVelocity,
			LinkTier:         mavcodec.LinkTierSITLLocal,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}
	for i, msg := range []mavcodec.Message{
		hbMsg,
		mavcodec.LocalPositionNED{X: 77, Y: -3, Z: 0},
	} {
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence: uint8(i + 1), SystemID: 1, ComponentID: 1, Message: msg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		if _, wErr := udpClient.WriteToUDP(raw, udpDst); wErr != nil {
			t.Fatalf("WriteToUDP: %v", wErr)
		}
	}

	wsFrame := readWSFrame(t, telWS, 5*time.Second)
	var tf mavlink.TelemetryFrame
	if err := json.Unmarshal(wsFrame.Payload, &tf); err != nil {
		t.Fatalf("unmarshal upgraded WS #1 frame: %v", err)
	}
	wantWarmKey, _ := uxsvocab.FormatVehicleKey(udpClient.LocalAddr().(*net.UDPAddr).AddrPort(), 1)
	wantWarmSubj := "bbops.telemetry." + wantWarmKey
	if wsFrame.Subject != wantWarmSubj || tf.SysID != 1 || tf.MsgID != mavcodec.MsgIDLocalPositionNED || tf.NEDXYZ[0] != 77 {
		t.Fatalf("upgraded UDP -> custom WS #1 frame = (%q, %+v), want subject=%s NEDXYZ[0]=77", wsFrame.Subject, tf, wantWarmSubj)
	}

	// 5. Verify a stale pre-M1.2 KV store (missing required mavlink-ingest) fails closed WITHOUT mutating KV.
	corruptDir := t.TempDir()
	seedKV(t, corruptDir, func(c *config.Config) {
		delete(c.Components, host.MAVLinkIngestComponent)
	})
	if _, corruptErr := host.StartEphemeral(ctx, host.Options{
		DataDir: corruptDir,
		UIDir:   uiDir,
	}, 1); corruptErr == nil || !strings.Contains(corruptErr.Error(), host.MAVLinkIngestComponent) {
		t.Fatalf("stale KV StartEphemeral err = %v, want missing %s error", corruptErr, host.MAVLinkIngestComponent)
	}
	verifySrv, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, JetStream: true,
		StoreDir: filepath.Join(corruptDir, "jetstream"),
	})
	if err != nil {
		t.Fatalf("verifySrv NewServer: %v", err)
	}
	verifySrv.Start()
	defer func() {
		verifySrv.Shutdown()
		verifySrv.WaitForShutdown()
	}()
	if !verifySrv.ReadyForConnections(10 * time.Second) {
		t.Fatal("verifySrv not ready")
	}
	verifyClient, err := natsclient.NewClient(verifySrv.ClientURL(), natsclient.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatalf("verifyClient NewClient: %v", err)
	}
	if err := verifyClient.Connect(ctx); err != nil {
		t.Fatalf("verifyClient Connect: %v", err)
	}
	defer func() { _ = verifyClient.Close(context.Background()) }()
	verifyJS, err := verifyClient.JetStream()
	if err != nil {
		t.Fatalf("verifyClient JetStream: %v", err)
	}
	corruptKV, err := verifyJS.KeyValue(ctx, bucketName)
	if err != nil {
		t.Fatalf("verifyJS KeyValue: %v", err)
	}
	if _, getErr := corruptKV.Get(ctx, "components."+host.MAVLinkIngestComponent); !errors.Is(getErr, jetstream.ErrKeyNotFound) {
		t.Fatalf("corrupt KV unexpectedly mutated with components.%s (err=%v)", host.MAVLinkIngestComponent, getErr)
	}
}

type testExternalContactPayload struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Source      string    `json:"source"`
	Observed    time.Time `json:"observed"`
}

func (p *testExternalContactPayload) Schema() message.Type {
	return message.Type{Domain: "test", Category: "contact", Version: "v1"}
}

func (p *testExternalContactPayload) Validate() error {
	if p.ID == "" {
		return errors.New("contact id required")
	}
	return nil
}

func (p *testExternalContactPayload) MarshalJSON() ([]byte, error) {
	type alias testExternalContactPayload
	return json.Marshal((*alias)(p))
}

func (p *testExternalContactPayload) UnmarshalJSON(data []byte) error {
	type alias testExternalContactPayload
	return json.Unmarshal(data, (*alias)(p))
}

func (p *testExternalContactPayload) EntityID() string { return p.ID }

func (p *testExternalContactPayload) Triples() []message.Triple {
	ts := p.Observed
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return []message.Triple{
		{
			Subject:    p.ID,
			Predicate:  vocabulary.DCTermsTitle,
			Object:     p.Title,
			Source:     "ais-ingest-test",
			Timestamp:  ts,
			Confidence: 1.0,
		},
		{
			Subject:    p.ID,
			Predicate:  "dc.terms.description",
			Object:     p.Description,
			Source:     "ais-ingest-test",
			Timestamp:  ts,
			Confidence: 1.0,
		},
		{
			Subject:    p.ID,
			Predicate:  "cop.contact.source",
			Object:     p.Source,
			Source:     "ais-ingest-test",
			Timestamp:  ts,
			Confidence: 1.0,
		},
	}
}

var _ graph.Graphable = (*testExternalContactPayload)(nil)

// spec: host-runtime / Read-only SKG lexical and neural search HTTP bridge
func TestRuntimeGraphGatewaySearchBridge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.2.0-search-test",
		RegisterPayloads: func(reg *payloadregistry.Registry) error {
			return reg.Register(&payloadregistry.Registration{
				Factory:     func() any { return &testExternalContactPayload{} },
				Domain:      "test",
				Category:    "contact",
				Version:     "v1",
				Description: "In-process COP external contact test payload",
			})
		},
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if stopErr := rt.Stop(stopCtx); stopErr != nil {
			t.Errorf("Stop: %v", stopErr)
		}
	})

	searchURL := rt.Endpoints().HTTPBaseURL + host.GraphSearchFrontDoorPath

	// 1. Pre-ready POST returns 503 Service Unavailable, and GET returns 405 Method Not Allowed.
	if !rt.IsReady() {
		preResp, postErr := http.Post(searchURL, "application/json", strings.NewReader(`{"verb":"globalSearch","params":{"query":"rover"}}`)) //nolint:noctx
		if postErr != nil {
			t.Fatalf("pre-ready POST /graph-gateway/search: %v", postErr)
		}
		preBody, _ := io.ReadAll(preResp.Body)
		_ = preResp.Body.Close()
		if preResp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("pre-ready POST status = %d (%s), want 503", preResp.StatusCode, string(preBody))
		}
	}

	assertHTTPGet(t, searchURL, http.StatusMethodNotAllowed, "method not allowed\n")

	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rt.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// 2. Malformed or non-whitelisted requests fail closed with 400 after readiness.
	badResp, err := http.Post(searchURL, "application/json", strings.NewReader(`{"verb":"graph.mutation.apply","params":{"query":"rover"}}`)) //nolint:noctx
	if err != nil {
		t.Fatalf("malformed POST: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-whitelisted verb status = %d, want 400", badResp.StatusCode)
	}

	// 3. Ingest both an ownship UXS vehicle and an external COP contact into ENTITY_STATES.
	platform := rt.Platform()
	vehicleSnap, err := uxsvocab.NewVehicleSnapshot(platform.Org, platform.Platform, 2, uxsvocab.DomainRover)
	if err != nil {
		t.Fatalf("NewVehicleSnapshot: %v", err)
	}
	vehicleSnap.Title = "UXS Vanguard Rover"
	vehicleSnap.ObservedAt = time.Now().UTC().Truncate(time.Millisecond)
	vehicleID := vehicleSnap.EntityID()
	vehicleBytes, err := json.Marshal(message.NewBaseMessage(uxsvocab.VehiclePayloadType, vehicleSnap, uxsvocab.TripleSource))
	if err != nil {
		t.Fatalf("marshal vehicle BaseMessage: %v", err)
	}
	if err := rt.NATSClient().PublishToStream(ctx, "entity."+vehicleID, vehicleBytes); err != nil {
		t.Fatalf("publish vehicle entity: %v", err)
	}

	contactID := fmt.Sprintf("%s.%s.cop.ais.vessel.harbor7", platform.Org, platform.Platform)
	contact := &testExternalContactPayload{
		ID:          contactID,
		Title:       "AIS Harbor Escort",
		Description: "Coastal radar and AIS vessel near north channel",
		Source:      "ais",
		Observed:    time.Now().UTC().Truncate(time.Millisecond),
	}
	contactBytes, err := json.Marshal(message.NewBaseMessage(contact.Schema(), contact, "ais-ingest-test"))
	if err != nil {
		t.Fatalf("marshal contact BaseMessage: %v", err)
	}
	if err := rt.NATSClient().PublishToStream(ctx, "entity."+contactID, contactBytes); err != nil {
		t.Fatalf("publish contact entity: %v", err)
	}

	// 4. Poll globalSearch until graph-lexical indexes both entities, verifying matches + indexed_revision.
	waitForCondition(t, 10*time.Second, "globalSearch returns Vanguard Rover", func() bool {
		resp, ok := postGraphSearch(t, searchURL, `{"verb":"globalSearch","params":{"query":"Vanguard","limit":10}}`)
		if !ok || !resp.OK {
			return false
		}
		var qr graph.QueryResponse[graph.GlobalSearchData]
		if err := json.Unmarshal(resp.Result, &qr); err != nil || qr.Data.Text == nil {
			return false
		}
		return qr.IndexedRevision > 0 && slices.ContainsFunc(qr.Data.Text.Matches, func(m graph.TextSearchMatch) bool {
			return m.ID == vehicleID
		})
	})

	waitForCondition(t, 10*time.Second, "localSearch returns AIS Harbor Escort in its group", func() bool {
		body := fmt.Sprintf(`{"verb":"localSearch","params":{"entity_id":%q,"query":"Harbor","level":0,"limit":5}}`, contactID)
		resp, ok := postGraphSearch(t, searchURL, body)
		if !ok || !resp.OK {
			return false
		}
		var qr graph.QueryResponse[graph.LocalSearchData]
		if err := json.Unmarshal(resp.Result, &qr); err != nil {
			return false
		}
		return qr.IndexedRevision > 0 && slices.ContainsFunc(qr.Data.Matches, func(m graph.TextSearchMatch) bool {
			return m.ID == contactID
		})
	})

	// 5. Verify semantic and similar surface structured not_enabled refusals when embedding_enabled: false.
	for _, tc := range []struct {
		verb string
		body string
	}{
		{verb: "semantic", body: `{"verb":"semantic","params":{"query":"coastal escort","limit":5}}`},
		{verb: "similar", body: fmt.Sprintf(`{"verb":"similar","params":{"entity_id":%q,"limit":5}}`, vehicleID)},
	} {
		resp, ok := postGraphSearch(t, searchURL, tc.body)
		if !ok {
			t.Fatalf("%s HTTP call failed", tc.verb)
		}
		if resp.OK || resp.Error == nil || resp.Error.Code != "not_enabled" {
			t.Fatalf("%s response = %+v (err=%+v), want ok=false error.code=not_enabled", tc.verb, resp, resp.Error)
		}
	}
}

func postGraphSearch(t *testing.T, searchURL, body string) (host.GraphSearchResponse, bool) {
	t.Helper()
	httpResp, err := http.Post(searchURL, "application/json", strings.NewReader(body)) //nolint:noctx
	if err != nil {
		return host.GraphSearchResponse{}, false
	}
	raw, readErr := io.ReadAll(httpResp.Body)
	_ = httpResp.Body.Close()
	if readErr != nil || httpResp.StatusCode != http.StatusOK {
		return host.GraphSearchResponse{}, false
	}
	var parsed host.GraphSearchResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return host.GraphSearchResponse{}, false
	}
	return parsed, true
}

// spec: host-runtime / Default loopback WebSocket binds and opt-in Prometheus metrics listener
func TestRuntimeDefaultLoopbackWebSocketBindsAndOptInMetrics(t *testing.T) {
	t.Run("default Start binds WebSockets on loopback only, proxies same-origin WS routes, and leaves metrics off", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		var (
			rt       *host.Runtime
			tcpPorts []int
			startErr error
		)
		for range 3 {
			var err error
			tcpPorts, err = host.AllocateLoopbackPorts(3)
			if err != nil {
				t.Fatalf("AllocateLoopbackPorts: %v", err)
			}
			udpPorts, err := host.AllocateLoopbackUDPPorts(1)
			if err != nil {
				t.Fatalf("AllocateLoopbackUDPPorts: %v", err)
			}
			rt, startErr = host.Start(ctx, host.Options{
				DataDir: t.TempDir(),
				UIDir:   t.TempDir(),
				Version: "v0.1.0-loopback-default",
				Overrides: host.PortOverrides{
					HTTPPort:        tcpPorts[0],
					TelemetryWSPort: tcpPorts[1],
					GraphWSPort:     tcpPorts[2],
					MAVLinkUDPPort:  udpPorts[0],
					// BindHost intentionally "" and MetricsPort intentionally 0 so
					// configs/bbops.json's default "127.0.0.1" and enabled:false are exercised live.
				},
			})
			if startErr == nil {
				break
			}
		}
		if startErr != nil {
			t.Fatalf("host.Start with default BindHost/MetricsPort: %v", startErr)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer stopCancel()
			if stopErr := rt.Stop(stopCtx); stopErr != nil {
				t.Errorf("Stop: %v", stopErr)
			}
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("WaitReady: %v", err)
		}

		ep := rt.Endpoints()
		if ep.MetricsPort != 0 {
			t.Fatalf("default MetricsPort = %d, want 0", ep.MetricsPort)
		}

		// Same-origin /ws/telemetry and /ws/graph upgrades on :httpPort remain functional.
		wsHeader := http.Header{"Origin": []string{ep.HTTPBaseURL}}
		telProxyURL := "ws" + strings.TrimPrefix(ep.HTTPBaseURL, "http") + "/ws/telemetry"
		graphProxyURL := "ws" + strings.TrimPrefix(ep.HTTPBaseURL, "http") + "/ws/graph"
		telConn, _, err := websocket.DefaultDialer.DialContext(ctx, telProxyURL, wsHeader) //nolint:bodyclose
		if err != nil {
			t.Fatalf("dial %s: %v", telProxyURL, err)
		}
		defer func() { _ = telConn.Close() }()
		graphConn, _, err := websocket.DefaultDialer.DialContext(ctx, graphProxyURL, wsHeader) //nolint:bodyclose
		if err != nil {
			t.Fatalf("dial %s: %v", graphProxyURL, err)
		}
		defer func() { _ = graphConn.Close() }()

		lanIP := firstNonLoopbackIPv4()
		for _, wsPort := range []int{tcpPorts[1], tcpPorts[2]} {
			loopConn, dialErr := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(wsPort)), time.Second)
			if dialErr != nil {
				t.Fatalf("expected 127.0.0.1:%d loopback WS listener to accept TCP, got %v", wsPort, dialErr)
			}
			_ = loopConn.Close()

			if lanIP != "" {
				lanAddr := net.JoinHostPort(lanIP, strconv.Itoa(wsPort))
				if c, err := net.DialTimeout("tcp4", lanAddr, 200*time.Millisecond); err == nil {
					_ = c.Close()
					t.Fatalf("non-loopback %s unexpectedly accepted TCP connection (wildcard bind leak)", lanAddr)
				}
				ln, listenErr := net.Listen("tcp4", lanAddr)
				if listenErr != nil {
					t.Fatalf("expected non-loopback %s to remain unallocated when WS binds 127.0.0.1, got %v", lanAddr, listenErr)
				}
				_ = ln.Close()
			}
		}
	})

	t.Run("explicit MetricsPort opts into /metrics until shutdown and StartEphemeral preserves caller BindHost", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		mPorts, err := host.AllocateLoopbackPorts(1)
		if err != nil {
			t.Fatalf("AllocateLoopbackPorts: %v", err)
		}
		rt, err := host.StartEphemeral(ctx, host.Options{
			DataDir: t.TempDir(),
			UIDir:   t.TempDir(),
			Version: "v0.1.0-metrics-optin",
			Overrides: host.PortOverrides{
				MetricsPort: mPorts[0],
				BindHost:    "localhost",
			},
		}, 3)
		if err != nil {
			t.Fatalf("StartEphemeral with MetricsPort: %v", err)
		}
		stopped := false
		t.Cleanup(func() {
			if stopped {
				return
			}
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer stopCancel()
			if stopErr := rt.Stop(stopCtx); stopErr != nil {
				t.Errorf("Stop: %v", stopErr)
			}
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("WaitReady: %v", err)
		}

		ep := rt.Endpoints()
		if ep.MetricsPort != mPorts[0] {
			t.Fatalf("MetricsPort = %d, want %d", ep.MetricsPort, mPorts[0])
		}
		if !strings.HasPrefix(ep.TelemetryWS, "ws://localhost:") || !strings.HasPrefix(ep.GraphWS, "ws://localhost:") {
			t.Fatalf("StartEphemeral clobbered caller BindHost=localhost: TelemetryWS=%q GraphWS=%q", ep.TelemetryWS, ep.GraphWS)
		}
		metricsURL := fmt.Sprintf("http://127.0.0.1:%d/metrics", ep.MetricsPort)
		metricsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, metricsURL, nil)
		if err != nil {
			t.Fatalf("build request %s: %v", metricsURL, err)
		}
		resp, err := http.DefaultClient.Do(metricsReq)
		if err != nil {
			t.Fatalf("GET %s: %v", metricsURL, err)
		}
		metricsBody, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", metricsURL, err)
		}
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(metricsBody), "# HELP") {
			t.Fatalf("GET %s = (%d, %q), want 200 containing # HELP", metricsURL, resp.StatusCode, string(metricsBody))
		}

		stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer stopCancel()
		if err := rt.Stop(stopCtx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		stopped = true

		if c, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(ep.MetricsPort)), 200*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatalf("metrics listener 127.0.0.1:%d remained open after Stop", ep.MetricsPort)
		}
	})

	t.Run("Caddyfile routes telemetry and graph WebSockets via front door by default and honors explicit WS host overrides", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()

		caddyBytes, err := os.ReadFile(filepath.Join("..", "..", "ui", "Caddyfile"))
		if err != nil {
			t.Fatalf("read ui/Caddyfile: %v", err)
		}
		routes, err := parseCaddyWebSocketRoutes(string(caddyBytes))
		if err != nil {
			t.Fatalf("parse ui/Caddyfile WebSocket routes: %v", err)
		}

		rt, err := host.StartEphemeral(ctx, host.Options{
			DataDir: t.TempDir(),
			UIDir:   t.TempDir(),
			Version: "v0.1.0-caddy-proxy",
		}, 3)
		if err != nil {
			t.Fatalf("StartEphemeral: %v", err)
		}
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer stopCancel()
			if stopErr := rt.Stop(stopCtx); stopErr != nil {
				t.Errorf("Stop: %v", stopErr)
			}
		})

		readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
		defer readyCancel()
		if err := rt.WaitReady(readyCtx); err != nil {
			t.Fatalf("WaitReady: %v", err)
		}

		// Reserve and immediately close a loopback port to stand in for unreachable
		// cross-namespace backend:8081 / backend:8082 loopback listeners.
		closedPorts, err := host.AllocateLoopbackPorts(1)
		if err != nil {
			t.Fatalf("AllocateLoopbackPorts: %v", err)
		}
		unreachableAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(closedPorts[0]))

		ep := rt.Endpoints()
		backendURL, err := url.Parse(ep.HTTPBaseURL)
		if err != nil {
			t.Fatalf("parse HTTPBaseURL: %v", err)
		}

		// Case 1a: All proxy env vars unset (and empty/whitespace WS overrides) exercise the literal
		// backend:8080 default in {$BACKEND_HOST:backend:8080}; only backend:8080 maps to the live
		// HTTP front door while backend:8081, backend:8082, and any other backend:* port hit unreachableAddr.
		for _, defaultEnv := range []map[string]string{
			{},
			{"TELEMETRY_WS_HOST": "", "GRAPH_WS_HOST": "   "},
		} {
			assertCaddyProxyFrontDoorCase(ctx, t, routes, defaultEnv, backendURL.Host, unreachableAddr)
		}

		// Case 1b: Explicit BACKEND_HOST override routes both streams even when default backend:8080 is unreachable.
		assertCaddyProxyFrontDoorCase(
			ctx,
			t,
			routes,
			map[string]string{"BACKEND_HOST": backendURL.Host},
			unreachableAddr,
			unreachableAddr,
		)

		// Case 2: Explicit TELEMETRY_WS_HOST and GRAPH_WS_HOST overrides route directly to output/websocket (/ws)
		// even when BACKEND_HOST is unreachable, preserving query parameters.
		telWSURL, err := url.Parse(ep.TelemetryWS)
		if err != nil {
			t.Fatalf("parse TelemetryWS: %v", err)
		}
		graphWSURL, err := url.Parse(ep.GraphWS)
		if err != nil {
			t.Fatalf("parse GraphWS: %v", err)
		}
		directEnv := map[string]string{
			"BACKEND_HOST":      unreachableAddr,
			"TELEMETRY_WS_HOST": telWSURL.Host,
			"GRAPH_WS_HOST":     graphWSURL.Host,
		}
		directSrv := httptest.NewServer(newCaddyWebSocketProxyHandler(t, routes, directEnv, unreachableAddr, unreachableAddr))
		defer directSrv.Close()
		directProxyURL, err := url.Parse(directSrv.URL)
		if err != nil {
			t.Fatalf("parse direct proxy URL: %v", err)
		}
		directHeader := http.Header{"Origin": []string{directSrv.URL}}
		for _, wsPath := range []string{"/ws/telemetry?probe=direct", "/ws/graph?probe=direct"} {
			wsURL := "ws://" + directProxyURL.Host + wsPath
			conn, wsResp, dialErr := websocket.DefaultDialer.DialContext(ctx, wsURL, directHeader) //nolint:bodyclose
			if dialErr != nil {
				t.Fatalf("explicit WS host override %s upgrade failed: %v", wsURL, dialErr)
			}
			if wsResp.StatusCode != http.StatusSwitchingProtocols {
				_ = conn.Close()
				t.Fatalf("explicit WS host override %s status = %d, want 101", wsURL, wsResp.StatusCode)
			}
			_ = conn.Close()
		}
	})
}

func assertCaddyProxyFrontDoorCase(
	ctx context.Context,
	t *testing.T,
	routes map[string]caddyWSRoute,
	env map[string]string,
	defaultBackend8080Addr string,
	unreachableBackendAddr string,
) {
	t.Helper()
	proxySrv := httptest.NewServer(newCaddyWebSocketProxyHandler(t, routes, env, defaultBackend8080Addr, unreachableBackendAddr))
	defer proxySrv.Close()

	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxy URL: %v", err)
	}

	sameOriginHeader := http.Header{"Origin": []string{proxySrv.URL}}
	for _, wsPath := range []string{"/ws/telemetry", "/ws/graph"} {
		wsURL := "ws://" + proxyURL.Host + wsPath
		conn, wsResp, dialErr := websocket.DefaultDialer.DialContext(ctx, wsURL, sameOriginHeader) //nolint:bodyclose
		if dialErr != nil {
			t.Fatalf("Caddy proxy %s (env=%v) upgrade failed: %v", wsURL, env, dialErr)
		}
		if wsResp.StatusCode != http.StatusSwitchingProtocols {
			_ = conn.Close()
			t.Fatalf("Caddy proxy %s (env=%v) status = %d, want 101", wsURL, env, wsResp.StatusCode)
		}
		if wsPath == "/ws/graph" {
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			_, msg, readErr := conn.ReadMessage()
			if readErr != nil || !strings.Contains(string(msg), `"type"`) {
				_ = conn.Close()
				t.Fatalf("Caddy proxy /ws/graph (env=%v) initial frame = (%q, %v), want envelope JSON", env, string(msg), readErr)
			}
		}
		_ = conn.Close()
	}

	// Cross-origin browser request through Caddy is still rejected with 403 by :8080 same-origin guard.
	evilHeader := http.Header{"Origin": []string{"http://evil.example"}}
	badConn, badResp, badErr := websocket.DefaultDialer.DialContext(ctx, "ws://"+proxyURL.Host+"/ws/telemetry", evilHeader) //nolint:bodyclose
	if badErr == nil {
		_ = badConn.Close()
		t.Fatalf("expected cross-origin /ws/telemetry upgrade through Caddy proxy (env=%v) to fail", env)
	}
	if badResp == nil || badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin /ws/telemetry (env=%v) status = %v, want 403", env, badResp)
	}
}

type caddyWSBranch struct {
	uriReplaceFrom string
	uriReplaceTo   string
	upstreamExpr   string
	hostHeaderExpr string
}

type caddyWSRoute struct {
	matcherEnvVar  string
	matcherRegex   *regexp.Regexp
	directBranch   *caddyWSBranch
	fallbackBranch caddyWSBranch
}

func parseCaddyWebSocketRoutes(caddyfile string) (map[string]caddyWSRoute, error) {
	out := make(map[string]caddyWSRoute, 2)
	for _, wsPath := range []string{"/ws/telemetry", "/ws/graph"} {
		body, err := extractCaddyBlock(caddyfile, "handle "+wsPath)
		if err != nil {
			return nil, err
		}
		var route caddyWSRoute
		matcherRe := regexp.MustCompile(`(?m)^\s*@(\S+)\s+vars_regexp\s+\{env\.([A-Za-z0-9_]+)\}\s+(\S+)\s*$`)
		if m := matcherRe.FindStringSubmatch(body); m != nil {
			re, compErr := regexp.Compile(m[3])
			if compErr != nil {
				return nil, fmt.Errorf("%s matcher regex %q: %w", wsPath, m[3], compErr)
			}
			directBody, blkErr := extractCaddyBlock(body, "handle @"+m[1])
			if blkErr != nil {
				return nil, fmt.Errorf("%s direct handle: %w", wsPath, blkErr)
			}
			directBranch, brErr := parseCaddyWSBranch(directBody)
			if brErr != nil {
				return nil, fmt.Errorf("%s direct branch: %w", wsPath, brErr)
			}
			fallbackBody, fbErr := extractCaddyBlock(body, "handle")
			if fbErr != nil {
				return nil, fmt.Errorf("%s fallback handle: %w", wsPath, fbErr)
			}
			fallbackBranch, fbBrErr := parseCaddyWSBranch(fallbackBody)
			if fbBrErr != nil {
				return nil, fmt.Errorf("%s fallback branch: %w", wsPath, fbBrErr)
			}
			route.matcherEnvVar = m[2]
			route.matcherRegex = re
			route.directBranch = &directBranch
			route.fallbackBranch = fallbackBranch
		} else {
			fallbackBranch, brErr := parseCaddyWSBranch(body)
			if brErr != nil {
				return nil, fmt.Errorf("%s branch: %w", wsPath, brErr)
			}
			route.fallbackBranch = fallbackBranch
		}
		out[wsPath] = route
	}
	return out, nil
}

func extractCaddyBlock(src, header string) (string, error) {
	re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(header) + `\s*\{`)
	loc := re.FindStringIndex(src)
	if loc == nil {
		return "", fmt.Errorf("missing %q block", header)
	}
	openIdx := strings.IndexByte(src[loc[0]:], '{') + loc[0]
	depth := 0
	for i := openIdx; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[openIdx+1 : i], nil
			}
		}
	}
	return "", fmt.Errorf("unclosed %q block", header)
}

func parseCaddyWSBranch(body string) (caddyWSBranch, error) {
	var b caddyWSBranch
	if m := regexp.MustCompile(`(?m)^\s*uri\s+replace\s+(\S+)\s+(\S+)\s*$`).FindStringSubmatch(body); m != nil {
		b.uriReplaceFrom = m[1]
		b.uriReplaceTo = m[2]
	}
	rp := regexp.MustCompile(`(?m)^\s*reverse_proxy\s+(\S+)`).FindStringSubmatch(body)
	if rp == nil {
		return b, errors.New("missing reverse_proxy directive")
	}
	b.upstreamExpr = rp[1]
	if m := regexp.MustCompile(`(?m)^\s*header_up\s+Host\s+(\S+)\s*$`).FindStringSubmatch(body); m != nil {
		b.hostHeaderExpr = m[1]
	}
	return b, nil
}

func expandCaddyEnvExpr(expr string, env map[string]string, defaultBackend8080Addr, unreachableBackendAddr string) string {
	re := regexp.MustCompile(`\{\$([A-Za-z0-9_]+):([^}]+)\}`)
	expanded := re.ReplaceAllStringFunc(expr, func(tok string) string {
		sub := re.FindStringSubmatch(tok)
		if v, ok := env[sub[1]]; ok && v != "" {
			return v
		}
		return sub[2]
	})
	switch {
	case expanded == "backend:8080":
		return defaultBackend8080Addr
	case expanded == "http://backend:8080":
		return "http://" + defaultBackend8080Addr
	case strings.HasPrefix(expanded, "backend:"), strings.HasPrefix(expanded, "http://backend:"):
		return unreachableBackendAddr
	default:
		return expanded
	}
}

func resolveCaddyOutboundHost(hostHeaderExpr, upstreamExpr, incomingHost, upstreamHost string) string {
	switch hostHeaderExpr {
	case "{http.request.hostport}", "{hostport}":
		return incomingHost
	case "{http.request.host}", "{host}":
		// Caddy's {http.request.host} strips :port, unlike {http.request.hostport}.
		if h, _, err := net.SplitHostPort(incomingHost); err == nil {
			return h
		}
		return incomingHost
	case "":
		if strings.HasPrefix(upstreamExpr, "https://") {
			return upstreamHost
		}
		return incomingHost
	default:
		return upstreamHost
	}
}

func newCaddyWebSocketProxyHandler(
	t *testing.T,
	routes map[string]caddyWSRoute,
	env map[string]string,
	defaultBackend8080Addr string,
	unreachableBackendAddr string,
) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		branch := route.fallbackBranch
		if route.directBranch != nil && route.matcherRegex.MatchString(env[route.matcherEnvVar]) {
			branch = *route.directBranch
		}
		upstreamHost := expandCaddyEnvExpr(branch.upstreamExpr, env, defaultBackend8080Addr, unreachableBackendAddr)
		if !strings.Contains(upstreamHost, "://") {
			upstreamHost = "http://" + upstreamHost
		}
		targetURL, err := url.Parse(upstreamHost)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		incomingHost := r.Host
		outHost := resolveCaddyOutboundHost(branch.hostHeaderExpr, branch.upstreamExpr, incomingHost, targetURL.Host)
		rp := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(targetURL)
				if branch.uriReplaceFrom != "" {
					pr.Out.URL.Path = strings.ReplaceAll(pr.In.URL.Path, branch.uriReplaceFrom, branch.uriReplaceTo)
					pr.Out.URL.RawPath = ""
				}
				pr.Out.Host = outHost
			},
		}
		rp.ServeHTTP(w, r)
	})
}

func firstNonLoopbackIPv4() string {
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
			ip4 := ipNet.IP.To4()
			if ip4 != nil && !ip4.IsLoopback() && !ip4.IsUnspecified() && !ip4.IsLinkLocalUnicast() {
				return ip4.String()
			}
		}
	}
	return ""
}
