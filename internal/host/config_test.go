package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/configs"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/mavlink"
	"github.com/c360studio/semengine/component"
	"github.com/c360studio/semengine/composition"
	"github.com/c360studio/semengine/config"
	"github.com/c360studio/semengine/natsclient"
	"github.com/c360studio/semengine/types"
)

// spec: host-runtime / Host CLI version and flag entrypoint
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
// spec: host-runtime / Default loopback WebSocket binds and opt-in Prometheus metrics listener
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestValidateOfflineAndPortOverrides(t *testing.T) {
	t.Run("embedded default flow validates all eight components, flow paths, and endpoints", func(t *testing.T) {
		cfg, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig default: %v", err)
		}
		res, err := ValidateOffline(cfg)
		if err != nil {
			t.Fatalf("ValidateOffline default: %v", err)
		}
		if got, want := len(res.Graph.Nodes), 8; got != want {
			t.Fatalf("admitted component nodes = %d, want %d", got, want)
		}
		paths := composition.FlowPaths(res.Graph)[MAVLinkIngestComponent]
		if !slices.Contains(paths, TelemetryWSComponent) || !slices.Contains(paths, "graph-ingest") {
			t.Fatalf("mavlink-ingest flow paths = %v, want reachability to %s and graph-ingest", paths, TelemetryWSComponent)
		}
		endpoints, err := ResolveEndpoints(cfg)
		if err != nil {
			t.Fatalf("ResolveEndpoints default: %v", err)
		}
		if endpoints.HTTPBaseURL != "http://127.0.0.1:8080" {
			t.Fatalf("HTTPBaseURL = %q, want http://127.0.0.1:8080", endpoints.HTTPBaseURL)
		}
		if endpoints.TelemetryWS != "ws://127.0.0.1:8081/ws" {
			t.Fatalf("TelemetryWS = %q, want ws://127.0.0.1:8081/ws", endpoints.TelemetryWS)
		}
		if endpoints.GraphWS != "ws://127.0.0.1:8082/ws" {
			t.Fatalf("GraphWS = %q, want ws://127.0.0.1:8082/ws", endpoints.GraphWS)
		}
		if endpoints.MetricsPort != 0 {
			t.Fatalf("MetricsPort = %d, want 0 (disabled by default)", endpoints.MetricsPort)
		}
		if endpoints.MAVLinkUDPPort != 14550 || endpoints.MAVLinkUDPAddr != "127.0.0.1:14550" {
			t.Fatalf("MAVLinkUDP = (%d, %q), want (14550, 127.0.0.1:14550)", endpoints.MAVLinkUDPPort, endpoints.MAVLinkUDPAddr)
		}
	})

	t.Run("ENTITY stream accepts SemEngine day durations and rejects missing or non-finite retention", func(t *testing.T) {
		for _, validMaxAge := range []string{"24h", "1d", "14d"} {
			cfg, err := LoadConfig("", PortOverrides{})
			if err != nil {
				t.Fatalf("LoadConfig(%q): %v", validMaxAge, err)
			}
			stream := cfg.Streams[EntityStreamName]
			stream.MaxAge = validMaxAge
			cfg.Streams[EntityStreamName] = stream
			if _, err := ValidateOffline(cfg); err != nil {
				t.Fatalf("ValidateOffline(max_age=%q) unexpected error: %v", validMaxAge, err)
			}
		}

		for _, invalidMaxAge := range []string{"", "0s", "0h", "0d", "-1h", "-1d", "1.5d", "bogus", "999999d"} {
			cfg, err := LoadConfig("", PortOverrides{})
			if err != nil {
				t.Fatalf("LoadConfig(%q): %v", invalidMaxAge, err)
			}
			stream := cfg.Streams[EntityStreamName]
			stream.MaxAge = invalidMaxAge
			cfg.Streams[EntityStreamName] = stream
			if _, err := ValidateOffline(cfg); err == nil {
				t.Fatalf("expected ValidateOffline error for ENTITY max_age=%q", invalidMaxAge)
			}
		}

		cfgArchival, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig archival: %v", err)
		}
		if err := json.Unmarshal([]byte(`{"ENTITY":{"reason":"test"}}`), &cfgArchival.ArchivalStreams); err != nil {
			t.Fatalf("unmarshal archival_streams: %v", err)
		}
		if _, err := ValidateOffline(cfgArchival); err == nil || !strings.Contains(err.Error(), "cannot be archival") {
			t.Fatalf("expected archival ENTITY stream rejection, got %v", err)
		}

		cfg, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		stream := cfg.Streams[EntityStreamName]
		stream.MaxBytes = 0
		cfg.Streams[EntityStreamName] = stream
		if _, err := ValidateOffline(cfg); err == nil {
			t.Fatal("expected ValidateOffline error when ENTITY max_bytes is 0")
		}

		cfg2, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		stream2 := cfg2.Streams[EntityStreamName]
		stream2.Discard = "new"
		cfg2.Streams[EntityStreamName] = stream2
		if _, err := ValidateOffline(cfg2); err == nil {
			t.Fatal("expected ValidateOffline error when ENTITY discard != old")
		}

		cfg3, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		delete(cfg3.Streams, EntityStreamName)
		if _, err := ValidateOffline(cfg3); err == nil {
			t.Fatal("expected ValidateOffline error when ENTITY stream is missing")
		}
	})

	t.Run("PrepareConfig rejects invalid base config even when port override masks collision", func(t *testing.T) {
		var doc map[string]any
		if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
			t.Fatalf("unmarshal default flow: %v", err)
		}
		services := doc["services"].(map[string]any)
		metrics := services["metrics"].(map[string]any)
		metrics["enabled"] = true
		metricsCfg := metrics["config"].(map[string]any)
		metricsCfg["port"] = 8080
		encoded, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal colliding flow: %v", err)
		}
		cfgPath := filepath.Join(t.TempDir(), "masked-collision.json")
		if err := os.WriteFile(cfgPath, encoded, 0o600); err != nil {
			t.Fatalf("write colliding flow: %v", err)
		}

		if _, err := PrepareConfig(cfgPath, PortOverrides{MetricsPort: 19090}, "v0.2.0"); err == nil ||
			!strings.Contains(err.Error(), "port 8080 claimed by both service-manager and metrics") {
			t.Fatalf("expected PrepareConfig to reject colliding base config despite override, got %v", err)
		}

		prepared, err := PrepareConfig("", PortOverrides{HTTPPort: 18080, MetricsPort: 19090}, "v0.2.0-prep")
		if err != nil {
			t.Fatalf("PrepareConfig default with overrides: %v", err)
		}
		baseEP, err := ResolveEndpoints(prepared.Base)
		if err != nil {
			t.Fatalf("ResolveEndpoints(Base): %v", err)
		}
		effEP, err := ResolveEndpoints(prepared.Effective)
		if err != nil {
			t.Fatalf("ResolveEndpoints(Effective): %v", err)
		}
		if baseEP.HTTPPort != 8080 || baseEP.MetricsPort != 0 {
			t.Fatalf("Base endpoints mutated by overrides: %+v", baseEP)
		}
		if effEP.HTTPPort != 18080 || effEP.MetricsPort != 19090 {
			t.Fatalf("Effective endpoints = %+v, want HTTPPort=18080 MetricsPort=19090", effEP)
		}
	})

	t.Run("mandatory SemEngine services cannot be disabled offline", func(t *testing.T) {
		cfgCompMgr, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		svc := cfgCompMgr.Services["component-manager"]
		svc.Enabled = false
		cfgCompMgr.Services["component-manager"] = svc
		if _, err := ValidateOffline(cfgCompMgr); err == nil || !strings.Contains(err.Error(), "mandatory service component-manager cannot be disabled") {
			t.Fatalf("expected mandatory component-manager error, got %v", err)
		}

		cfgSvcMgr, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		sm := cfgSvcMgr.Services["service-manager"]
		sm.Enabled = false
		cfgSvcMgr.Services["service-manager"] = sm
		// Even with an explicit HTTPPort override, service-manager.enabled=false must stay disabled and fail.
		if err := ApplyPortOverrides(cfgSvcMgr, PortOverrides{HTTPPort: 18080}); err != nil {
			t.Fatalf("ApplyPortOverrides: %v", err)
		}
		if _, err := ValidateOffline(cfgSvcMgr); err == nil || !strings.Contains(err.Error(), "mandatory service service-manager cannot be disabled") {
			t.Fatalf("expected mandatory service-manager error, got %v", err)
		}
	})

	t.Run("required M0.2 SKG pipeline and GraphQL front door cannot be disabled", func(t *testing.T) {
		for _, required := range []string{
			"graph-ingest",
			"graph-index",
			"graph-lexical",
			"graph-query",
			"graph-gateway",
			TelemetryWSComponent,
			GraphWSComponent,
		} {
			cfg, err := LoadConfig("", PortOverrides{})
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			comp := cfg.Components[required]
			comp.Enabled = false
			cfg.Components[required] = comp
			if _, err := ValidateOffline(cfg); err == nil || !strings.Contains(err.Error(), required) {
				t.Fatalf("expected ValidateOffline error naming disabled required component %q, got %v", required, err)
			}
		}
	})

	t.Run("port overrides enforce 1024..65535 range and reject port collisions", func(t *testing.T) {
		if _, err := LoadConfig("", PortOverrides{HTTPPort: 1023}); err == nil {
			t.Fatal("expected error for HTTPPort < 1024")
		}
		if _, err := LoadConfig("", PortOverrides{TelemetryWSPort: 65536}); err == nil {
			t.Fatal("expected error for TelemetryWSPort > 65535")
		}
		if _, err := LoadConfig("", PortOverrides{MAVLinkUDPPort: 1023}); err == nil {
			t.Fatal("expected error for MAVLinkUDPPort < 1024")
		}
		if _, err := LoadConfig("", PortOverrides{MAVLinkUDPPort: 65536}); err == nil {
			t.Fatal("expected error for MAVLinkUDPPort > 65535")
		}

		colliding, err := LoadConfig("", PortOverrides{
			HTTPPort:        18080,
			TelemetryWSPort: 18080,
		})
		if err != nil {
			t.Fatalf("LoadConfig colliding: %v", err)
		}
		if _, err := ValidateOffline(colliding); err == nil || !strings.Contains(err.Error(), "claimed by both") {
			t.Fatalf("expected port collision error, got %v", err)
		}

		valid, err := LoadConfig("", PortOverrides{
			HTTPPort:        18080,
			TelemetryWSPort: 18081,
			GraphWSPort:     18082,
			MetricsPort:     -1,
			MAVLinkUDPPort:  14555,
			BindHost:        "127.0.0.1",
		})
		if err != nil {
			t.Fatalf("LoadConfig valid overrides: %v", err)
		}
		endpoints, err := ResolveEndpoints(valid)
		if err != nil {
			t.Fatalf("ResolveEndpoints valid overrides: %v", err)
		}
		if endpoints.MetricsPort != 0 {
			t.Fatalf("MetricsPort = %d, want 0 when disabled", endpoints.MetricsPort)
		}
		if endpoints.TelemetryWS != "ws://127.0.0.1:18081/ws" || endpoints.GraphWS != "ws://127.0.0.1:18082/ws" {
			t.Fatalf("unexpected WS endpoints: %+v", endpoints)
		}
		if endpoints.MAVLinkUDPPort != 14555 || endpoints.MAVLinkUDPAddr != "127.0.0.1:14555" {
			t.Fatalf("unexpected MAVLinkUDP endpoints: %+v", endpoints)
		}

		disabledUDP, err := LoadConfig("", PortOverrides{MAVLinkUDPPort: -1})
		if err != nil {
			t.Fatalf("LoadConfig MAVLinkUDPPort=-1: %v", err)
		}
		resDisabled, err := ValidateOffline(disabledUDP)
		if err != nil {
			t.Fatalf("ValidateOffline MAVLinkUDPPort=-1: %v", err)
		}
		if got, want := len(resDisabled.Graph.Nodes), 7; got != want {
			t.Fatalf("admitted nodes with MAVLinkUDPPort=-1 = %d, want %d", got, want)
		}
		epDisabled, err := ResolveEndpoints(disabledUDP)
		if err != nil {
			t.Fatalf("ResolveEndpoints MAVLinkUDPPort=-1: %v", err)
		}
		if epDisabled.MAVLinkUDPPort != 0 || epDisabled.MAVLinkUDPAddr != "" {
			t.Fatalf("disabled MAVLinkUDP endpoints = (%d, %q), want (0, empty)", epDisabled.MAVLinkUDPPort, epDisabled.MAVLinkUDPAddr)
		}

		wrongFactory, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig wrong factory: %v", err)
		}
		mv := wrongFactory.Components[MAVLinkIngestComponent]
		mv.Name = "websocket"
		wrongFactory.Components[MAVLinkIngestComponent] = mv
		if _, err := ValidateOffline(wrongFactory); err == nil || !strings.Contains(err.Error(), MAVLinkIngestComponent) {
			t.Fatalf("expected wrong mavlink-ingest factory error, got %v", err)
		}
	})
}

// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
func TestStaticUIMiddleware(t *testing.T) {
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>bbops-cop</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(uiDir, "assets"), 0o750); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "assets", "app.js"), []byte("console.log('cop');"), 0o600); err != nil {
		t.Fatalf("write app.js: %v", err)
	}
	// Even if files matching reserved routes exist in uiDir, reserved routes must never be shadowed.
	if err := os.MkdirAll(filepath.Join(uiDir, "services"), 0o750); err != nil {
		t.Fatalf("mkdir services decoy: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "readyz"), []byte("shadowed"), 0o600); err != nil {
		t.Fatalf("write readyz decoy: %v", err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "services", "health"), []byte("shadowed-services-health"), 0o600); err != nil {
		t.Fatalf("write services/health decoy: %v", err)
	}

	var ready atomic.Bool
	// Simulate SemEngine's post-commit mux where "/" is unregistered (404) while reserved routes exist.
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/missions/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Backend-Route", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("BACKEND:" + r.URL.Path))
	})
	var telemetryRewrittenPath atomic.Value
	telemetryUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telemetryRewrittenPath.Store(r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("UPSTREAM-TELEMETRY:" + r.URL.Path))
	}))
	t.Cleanup(telemetryUpstream.Close)

	var graphRewrittenPath atomic.Value
	graphUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		graphRewrittenPath.Store(r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("UPSTREAM-GRAPH:" + r.URL.Path))
	}))
	t.Cleanup(graphUpstream.Close)

	uiMiddleware, err := NewUIMiddleware(uiDir, ready.Load, WebSocketProxyRoutes{
		TelemetryWS: strings.Replace(telemetryUpstream.URL, "http://", "ws://", 1) + "/ws",
		GraphWS:     strings.Replace(graphUpstream.URL, "http://", "ws://", 1) + "/ws",
	})
	if err != nil {
		t.Fatalf("NewUIMiddleware: %v", err)
	}
	handler := uiMiddleware(backend)

	// 1. Before readiness, GET /, /ws/telemetry, and /ws/graph answer 503 NOT READY while reserved diagnostic routes pass through.
	for _, preReadyPath := range []string{"/", "/ws/telemetry", "/ws/graph"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+preReadyPath, nil))
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "NOT READY" {
			t.Fatalf("pre-ready GET %s = %d %q, want 503 NOT READY", preReadyPath, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/services/health", nil))
	if got, want := rec.Body.String(), "BACKEND:/services/health"; got != want {
		t.Fatalf("pre-ready GET /services/health = %q, want %q", got, want)
	}

	ready.Store(true)

	// 2. Post-ready GET / and SPA client routes serve index.html.
	for _, route := range []string{"/", "/missions/alpha-1"} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "<html>bbops-cop</html>" {
			t.Fatalf("GET %s = %d %q, want 200 index.html", route, rec.Code, rec.Body.String())
		}
	}

	// 3. Static asset serves exact file bytes.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "console.log('cop');" {
		t.Fatalf("GET /assets/app.js = %d %q", rec.Code, rec.Body.String())
	}

	// 3b. Same-origin /ws/telemetry and /ws/graph rewrite to /ws on their upstream listeners and reject non-GET methods.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/ws/telemetry", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "UPSTREAM-TELEMETRY:/ws" || telemetryRewrittenPath.Load() != "/ws" {
		t.Fatalf("GET /ws/telemetry = %d %q, want 200 UPSTREAM-TELEMETRY:/ws", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/ws/graph", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "UPSTREAM-GRAPH:/ws" || graphRewrittenPath.Load() != "/ws" {
		t.Fatalf("GET /ws/graph = %d %q, want 200 UPSTREAM-GRAPH:/ws", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/ws/telemetry", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /ws/telemetry = %d, want 405", rec.Code)
	}
	if _, badErr := NewUIMiddleware(uiDir, ready.Load, WebSocketProxyRoutes{TelemetryWS: "ftp://127.0.0.1:8081/ws"}); badErr == nil {
		t.Fatal("expected unsupported WebSocket scheme to return error")
	}

	// 4. Reserved routes (including /services/health) and POST GraphQL requests bypass static UI unconditionally.
	for _, reserved := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/readyz"},
		{http.MethodGet, "/healthz"},
		{http.MethodGet, "/health"},
		{http.MethodGet, "/services"},
		{http.MethodGet, "/services/health"},
		{http.MethodGet, "/components/list"},
		{http.MethodGet, "/graph/triples"},
		{http.MethodPost, "/graph-gateway/graphql"},
	} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(reserved.method, reserved.path, nil))
		if got, want := rec.Body.String(), "BACKEND:"+reserved.path; got != want {
			t.Fatalf("%s %s = %q, want %q", reserved.method, reserved.path, got, want)
		}
	}
}

// spec: host-runtime / Host CLI version and flag entrypoint
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
func TestRedactNATSURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "plain loopback URL unchanged",
			raw:  "nats://127.0.0.1:4222",
			want: "nats://127.0.0.1:4222",
		},
		{
			name: "token-only userinfo stripped",
			raw:  "nats://tok_fixture_secret_99@127.0.0.1:4222",
			want: "nats://127.0.0.1:4222",
		},
		{
			name: "username and password stripped",
			raw:  "nats://alice_fixture:s3cr3t_pass_fixture@127.0.0.1:4222/path?foo=bar#frag",
			want: "nats://127.0.0.1:4222",
		},
		{
			name: "schemeless token URL defaults to nats scheme without token",
			raw:  "tok_only_fixture@127.0.0.1:4222",
			want: "nats://127.0.0.1:4222",
		},
		{
			name: "comma-separated cluster URLs redact every member",
			raw:  "tls://tokA@n1.example.com:4222, tls://userB:passB@n2.example.com:4222",
			want: "tls://n1.example.com:4222,tls://n2.example.com:4222",
		},
		{
			name: "ipv6 host keeps brackets without credentials",
			raw:  "nats://tok_v6@[::1]:4222",
			want: "nats://[::1]:4222",
		},
		{
			name: "malformed URL with credentials returns redacted placeholder",
			raw:  "nats://bad_secret@:badport:extra",
			want: "<redacted>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactNATSURL(tc.raw)
			if got != tc.want {
				t.Fatalf("RedactNATSURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
func FuzzStaticUIMiddlewareRouting(f *testing.F) {
	parentDir := f.TempDir()
	if err := os.WriteFile(filepath.Join(parentDir, "secret.txt"), []byte("TOP-SECRET-OUTSIDE-UIDIR"), 0o600); err != nil {
		f.Fatalf("write parent secret: %v", err)
	}
	uiDir := filepath.Join(parentDir, "build")
	for _, rel := range []string{"assets", "graph-gateway", "services", "ws"} {
		if err := os.MkdirAll(filepath.Join(uiDir, rel), 0o750); err != nil {
			f.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	files := map[string]string{
		"index.html":            "<html>bbops-cop</html>",
		"assets/app.js":         "console.log('cop');",
		"readyz":                "DECOY-READYZ",
		"healthz":               "DECOY-HEALTHZ",
		"services/health":       "DECOY-SERVICES-HEALTH",
		"graph-gateway/graphql": "DECOY-GRAPHQL",
		"ws/telemetry":          "DECOY-WS-TELEMETRY",
		"ws/graph":              "DECOY-WS-GRAPH",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(uiDir, filepath.FromSlash(rel)), []byte(content), 0o600); err != nil {
			f.Fatalf("write %s: %v", rel, err)
		}
	}

	seeds := []struct {
		methodIdx uint8
		rawPath   string
		ready     bool
	}{
		{0, "/", false},
		{0, "/", true},
		{1, "/missions/usv-alpha", true},
		{0, "/assets/app.js", true},
		{0, "/readyz", true},
		{0, "/reAdYZ", true},
		{0, "/services/health", true},
		{0, "/services/health", false},
		{0, "/missions/../readyz", true},
		{2, "/graph-gateway/graphql", true},
		{0, "/graph-gateway/graphql", true},
		{0, "/components/graph-ingest", true},
		{0, "/ws/telemetry", false},
		{0, "/ws/telemetry", true},
		{0, "/ws/graph", true},
		{2, "/ws/telemetry", true},
		{0, "/../../secret.txt", true},
		{0, "/..\\secret.txt", true},
		{3, "/", true},
	}
	for _, s := range seeds {
		f.Add(s.methodIdx, s.rawPath, s.ready)
	}

	methods := []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete, http.MethodOptions}

	f.Fuzz(func(t *testing.T, methodIdx uint8, rawPath string, ready bool) {
		method := methods[int(methodIdx)%len(methods)]
		reqPath := "/" + strings.TrimLeft(rawPath, "/")

		var backendHits atomic.Int32
		backend := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			backendHits.Add(1)
			w.Header().Set("X-Backend-Hit", "1")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("BACKEND-OWNED"))
		})

		handler := NewStaticUIMiddleware(uiDir, func() bool { return ready })(backend)
		rec := httptest.NewRecorder()
		req := &http.Request{
			Method:     method,
			Host:       "127.0.0.1:8080",
			URL:        &url.URL{Path: reqPath},
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     make(http.Header),
		}
		handler.ServeHTTP(rec, req)
		body := rec.Body.String()

		if strings.Contains(body, "TOP-SECRET-OUTSIDE-UIDIR") {
			t.Fatalf("path traversal leaked parent file for %s %q", method, reqPath)
		}
		if strings.Contains(body, "DECOY-") {
			t.Fatalf("reserved backend route shadowed by static decoy file for %s %q: %q", method, reqPath, body)
		}

		if referenceReservedWSRoute(reqPath) {
			if method != http.MethodGet {
				if rec.Code != http.StatusMethodNotAllowed || backendHits.Load() != 0 {
					t.Fatalf("expected 405 without backend hit for %s %q, got code=%d hits=%d", method, reqPath, rec.Code, backendHits.Load())
				}
				return
			}
			if !ready {
				if rec.Code != http.StatusServiceUnavailable || body != "NOT READY" || backendHits.Load() != 0 {
					t.Fatalf("expected 503 NOT READY for pre-ready WS %q, got %d %q", reqPath, rec.Code, body)
				}
				return
			}
			if backendHits.Load() != 1 || rec.Header().Get("X-Backend-Hit") != "1" {
				t.Fatalf("expected unconfigured WS route %q to pass through when ready, got %d %q", reqPath, rec.Code, body)
			}
			return
		}

		expectBackend := (method != http.MethodGet && method != http.MethodHead) ||
			referenceReservedBackendRoute(reqPath)

		if expectBackend {
			if backendHits.Load() != 1 || rec.Header().Get("X-Backend-Hit") != "1" {
				t.Fatalf("expected backend pass-through for %s %q (ready=%v), got code=%d body=%q", method, reqPath, ready, rec.Code, body)
			}
			return
		}

		if backendHits.Load() != 0 {
			t.Fatalf("expected middleware-handled UI response for %s %q (ready=%v), but backend was hit", method, reqPath, ready)
		}
		if !ready {
			if rec.Code != http.StatusServiceUnavailable || body != "NOT READY" {
				t.Fatalf("expected 503 NOT READY before readiness for %s %q, got %d %q", method, reqPath, rec.Code, body)
			}
		}
	})
}

func referenceReservedWSRoute(reqPath string) bool {
	var stack []string
	for _, seg := range strings.Split(reqPath, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			stack = append(stack, strings.ToLower(seg))
		}
	}
	return len(stack) > 0 && stack[0] == "ws"
}

// referenceReservedBackendRoute independently resolves dot-segments without calling
// path.Clean or isReservedBackendPath to serve as a test-owned oracle.
func referenceReservedBackendRoute(reqPath string) bool {
	var stack []string
	for _, seg := range strings.Split(reqPath, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			stack = append(stack, strings.ToLower(seg))
		}
	}
	if len(stack) == 0 {
		return false
	}
	switch stack[0] {
	case "health", "healthz", "readyz", "openapi.json":
		return len(stack) == 1
	case "services", "docs", "components", "control", "cop", "graph", "graph-gateway", "message-logger", "storage-observability":
		return true
	default:
		return false
	}
}

// spec: host-runtime / Host CLI version and flag entrypoint
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
func TestNullServiceConfigsDoNotPanicOnOverridesOrVersion(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
		t.Fatalf("unmarshal default flow: %v", err)
	}
	servicesMap := doc["services"].(map[string]any)
	servicesMap["service-manager"] = map[string]any{
		"enabled": true,
		"config":  nil,
	}
	servicesMap["metrics"] = map[string]any{
		"enabled": true,
		"config":  nil,
	}
	rawJSON, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal null-service flow: %v", err)
	}
	cfgPath := filepath.Join(t.TempDir(), "null-services.json")
	if err := os.WriteFile(cfgPath, rawJSON, 0o600); err != nil {
		t.Fatalf("write null-services.json: %v", err)
	}

	// 1. Port overrides on null service configs normalize cleanly without nil-map panic.
	overridden, err := LoadConfig(cfgPath, PortOverrides{
		HTTPPort:    18088,
		MetricsPort: 19098,
	})
	if err != nil {
		t.Fatalf("LoadConfig with overrides on null service configs: %v", err)
	}
	if _, err := ValidateOffline(overridden); err != nil {
		t.Fatalf("ValidateOffline overridden null service configs: %v", err)
	}
	ep, err := ResolveEndpoints(overridden)
	if err != nil {
		t.Fatalf("ResolveEndpoints overridden null service configs: %v", err)
	}
	if ep.HTTPPort != 18088 || ep.MetricsPort != 19098 {
		t.Fatalf("endpoints = %+v, want HTTPPort=18088 MetricsPort=19098", ep)
	}

	// 2. Disabling metrics on a null metrics config normalizes cleanly.
	disabledMetrics, err := LoadConfig(cfgPath, PortOverrides{MetricsPort: -1})
	if err != nil {
		t.Fatalf("LoadConfig MetricsPort=-1 on null service configs: %v", err)
	}
	if _, err := ValidateOffline(disabledMetrics); err != nil {
		t.Fatalf("ValidateOffline disabled metrics: %v", err)
	}

	// 3. Stamping server version onto a null service-manager config or null server_info does not panic.
	unoverridden, err := LoadConfig(cfgPath, PortOverrides{})
	if err != nil {
		t.Fatalf("LoadConfig unoverridden null service configs: %v", err)
	}
	if err := setServerVersion(unoverridden, "v0.2.9-nulltest"); err != nil {
		t.Fatalf("setServerVersion on null service-manager config: %v", err)
	}
	if _, err := ValidateOffline(unoverridden); err != nil {
		t.Fatalf("ValidateOffline after setServerVersion: %v", err)
	}
	var smCfg struct {
		ServerInfo struct {
			Version string `json:"version"`
		} `json:"server_info"`
	}
	if err := json.Unmarshal(unoverridden.Services["service-manager"].Config, &smCfg); err != nil {
		t.Fatalf("unmarshal stamped service-manager config: %v", err)
	}
	if smCfg.ServerInfo.Version != "v0.2.9-nulltest" {
		t.Fatalf("stamped version = %q, want v0.2.9-nulltest", smCfg.ServerInfo.Version)
	}

	smEntry := unoverridden.Services["service-manager"]
	smEntry.Config = json.RawMessage(`{"server_info":null}`)
	unoverridden.Services["service-manager"] = smEntry
	if err := setServerVersion(unoverridden, "v0.2.10-nullinfo"); err != nil {
		t.Fatalf("setServerVersion on null server_info: %v", err)
	}
	if err := json.Unmarshal(unoverridden.Services["service-manager"].Config, &smCfg); err != nil {
		t.Fatalf("unmarshal stamped null-info config: %v", err)
	}
	if smCfg.ServerInfo.Version != "v0.2.10-nullinfo" {
		t.Fatalf("stamped version = %q, want v0.2.10-nullinfo", smCfg.ServerInfo.Version)
	}
}

// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
func TestRuntimeStopDoesNotDeadlockInFlightPreReadyUIRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>cop</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	rt, err := StartEphemeral(ctx, Options{
		DataDir: t.TempDir(),
		UIDir:   uiDir,
		Version: "v0.2.0-stop-race",
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	t.Cleanup(func() {
		rt.onReadinessCheck.Store(nil)
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_ = rt.Stop(cleanupCtx)
	})

	entered := make(chan struct{})
	releaseHook := make(chan struct{})
	defer close(releaseHook)
	var once sync.Once
	hook := func() {
		once.Do(func() {
			close(entered)
			deadline := time.Now().Add(500 * time.Millisecond)
			for !rt.stopping.Load() && time.Now().Before(deadline) {
				select {
				case <-releaseHook:
					return
				default:
					time.Sleep(2 * time.Millisecond)
				}
			}
			// Give Stop() time to acquire stopMu and enter ServiceManager.StopAll HTTP drain.
			time.Sleep(30 * time.Millisecond)
		})
	}
	rt.onReadinessCheck.Store(&hook)

	type httpResult struct {
		code int
		body string
		err  error
	}
	reqDone := make(chan httpResult, 1)
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		resp, reqErr := client.Get(rt.Endpoints().HTTPBaseURL + "/") //nolint:noctx
		if reqErr != nil {
			reqDone <- httpResult{err: reqErr}
			return
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		reqDone <- httpResult{code: resp.StatusCode, body: string(raw)}
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pre-ready GET / to enter checkLiveReadiness")
	}

	const stopBudget = 1500 * time.Millisecond
	stopStart := time.Now()
	stopCtx, stopCancel := context.WithTimeout(context.Background(), stopBudget)
	defer stopCancel()
	stopErr := rt.Stop(stopCtx)
	elapsed := time.Since(stopStart)
	if stopErr != nil || elapsed >= 1300*time.Millisecond {
		t.Fatalf("Stop blocked on in-flight pre-ready UI request (elapsed=%v, budget=%v, err=%v)", elapsed, stopBudget, stopErr)
	}

	select {
	case res := <-reqDone:
		if res.err != nil {
			t.Fatalf("in-flight pre-ready GET / failed: %v", res.err)
		}
		if res.code != http.StatusServiceUnavailable || res.body != "NOT READY" {
			t.Fatalf("in-flight pre-ready GET / = %d %q, want 503 NOT READY", res.code, res.body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight pre-ready GET / did not complete after Stop")
	}
}

// spec: host-runtime / Host CLI version and flag entrypoint
// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: mavlink-ingest / Three-lane hybrid MAVLink v2 UDP telemetry and SKG ingest component
func TestBootSnapshotImmunityAcrossDelayedWatcherUpdates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>delayed-watcher</html>"), 0o600); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	bucketName, err := config.BucketName("boxbotix", "bbops")
	if err != nil {
		t.Fatalf("BucketName: %v", err)
	}

	// Synchronized delayed-watcher test with an explicit UDP port override:
	// seed a valid persisted KV store, then deliver real KV watcher updates
	// carrying distinct stale stored ports on BOTH sides of boot snapshot
	// capture (before capture, immediately after capture before ValidateOffline/
	// ResolveEndpoints, and after ResolveEndpoints before ComponentManager
	// construction), and verify both the advertised endpoint and bound UDP
	// socket match the requested override and receive live MAVLink traffic.
	watcherDataDir := t.TempDir()
	seedPersistedKV(t, ctx, watcherDataDir, nil)

	tcpPorts, err := AllocateLoopbackPorts(4)
	if err != nil {
		t.Fatalf("AllocateLoopbackPorts: %v", err)
	}
	udpPorts, err := AllocateLoopbackUDPPorts(4)
	if err != nil {
		t.Fatalf("AllocateLoopbackUDPPorts: %v", err)
	}
	requestedUDPPort := udpPorts[0]
	preCaptureStalePort := udpPorts[1]
	postMutateStalePort := udpPorts[2]
	postEndpointStalePort := udpPorts[3]

	injectAndAwaitWatcherPort := func(hookCtx context.Context, client *natsclient.Client, liveMgr *config.Manager, stalePort int, done *atomic.Bool) error {
		staleCfg, lErr := LoadConfig("", PortOverrides{BindHost: "127.0.0.1", MAVLinkUDPPort: stalePort})
		if lErr != nil {
			return lErr
		}
		staleComp := staleCfg.Components[MAVLinkIngestComponent]
		rawStale, mErr := json.Marshal(staleComp)
		if mErr != nil {
			return mErr
		}
		hookJS, jsErr := client.JetStream()
		if jsErr != nil {
			return jsErr
		}
		hookKV, kvErr := hookJS.KeyValue(hookCtx, bucketName)
		if kvErr != nil {
			return kvErr
		}
		if _, pErr := hookKV.Put(hookCtx, "components."+MAVLinkIngestComponent, rawStale); pErr != nil {
			return pErr
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			_, portNow, eErr := extractMAVLinkUDPEndpoint(liveMgr.GetConfig().Get())
			if eErr == nil && portNow == stalePort {
				done.Store(true)
				return nil
			}
			time.Sleep(5 * time.Millisecond)
		}
		return fmt.Errorf("timed out waiting for ConfigManager watcher to apply stale port %d", stalePort)
	}

	var preSnapshotReplayed, postMutateReplayed, postEndpointReplayed atomic.Bool
	rtDelayed, err := Start(ctx, Options{
		DataDir: watcherDataDir,
		UIDir:   uiDir,
		Version: "v0.3.0-delayed-watcher",
		Overrides: PortOverrides{
			BindHost:        "127.0.0.1",
			HTTPPort:        tcpPorts[0],
			TelemetryWSPort: tcpPorts[1],
			GraphWSPort:     tcpPorts[2],
			MetricsPort:     tcpPorts[3],
			MAVLinkUDPPort:  requestedUDPPort,
		},
		beforeOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, liveMgr *config.Manager) error {
			return injectAndAwaitWatcherPort(hookCtx, client, liveMgr, preCaptureStalePort, &preSnapshotReplayed)
		},
		afterOverrideSnapshot: func(hookCtx context.Context, client *natsclient.Client, liveMgr *config.Manager) error {
			return injectAndAwaitWatcherPort(hookCtx, client, liveMgr, postMutateStalePort, &postMutateReplayed)
		},
		afterEndpointSnapshot: func(hookCtx context.Context, client *natsclient.Client, liveMgr *config.Manager) error {
			return injectAndAwaitWatcherPort(hookCtx, client, liveMgr, postEndpointStalePort, &postEndpointReplayed)
		},
	})
	if err != nil {
		t.Fatalf("Start(delayed watcher): %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rtDelayed.Stop(stopCtx)
	})
	if !preSnapshotReplayed.Load() || !postMutateReplayed.Load() || !postEndpointReplayed.Load() {
		t.Fatalf("watcher replay hooks incomplete: pre=%v postMutate=%v postEndpoint=%v",
			preSnapshotReplayed.Load(), postMutateReplayed.Load(), postEndpointReplayed.Load())
	}

	delayedReadyCtx, delayedReadyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer delayedReadyCancel()
	if err := rtDelayed.WaitReady(delayedReadyCtx); err != nil {
		t.Fatalf("rtDelayed.WaitReady: %v", err)
	}

	wantUDPAddr := fmt.Sprintf("127.0.0.1:%d", requestedUDPPort)
	gotAdvAddr := rtDelayed.Endpoints().MAVLinkUDPAddr
	if rtDelayed.MAVLinkIngest() == nil || !rtDelayed.MAVLinkIngest().BoundAddr().IsValid() {
		t.Fatal("rtDelayed MAVLinkIngest bound address is invalid")
	}
	gotBoundAddr := rtDelayed.MAVLinkIngest().BoundAddr().String()
	if gotAdvAddr != wantUDPAddr || gotBoundAddr != wantUDPAddr {
		t.Fatalf("requested UDP %d, advertised %s, actually bound %s",
			requestedUDPPort, gotAdvAddr, gotBoundAddr)
	}

	// Confirm telemetry sent to the advertised override endpoint actually reaches the listener.
	hbMsg, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed: true,
		Custom: mavcodec.CustomMode{
			Domain:           mavcodec.DomainQuadcopter,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
			CompanionMode:    mavcodec.ModeHoldPosition,
			LinkTier:         mavcodec.LinkTierSITLLocal,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}
	rawFrame, err := mavcodec.EncodeFrame(mavcodec.Frame{
		Sequence: 1, SystemID: 1, ComponentID: 1, Message: hbMsg,
	})
	if err != nil {
		t.Fatalf("EncodeFrame: %v", err)
	}
	udpDst, err := net.ResolveUDPAddr("udp", gotAdvAddr)
	if err != nil {
		t.Fatalf("ResolveUDPAddr(%q): %v", gotAdvAddr, err)
	}
	sender, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = sender.Close() }()
	if _, err := sender.WriteToUDP(rawFrame, udpDst); err != nil {
		t.Fatalf("WriteToUDP(%s): %v", gotAdvAddr, err)
	}
	peerDeadline := time.Now().Add(3 * time.Second)
	admitted := false
	for time.Now().Before(peerDeadline) {
		if _, ok := rtDelayed.MAVLinkIngest().PeerAddr(1); ok {
			admitted = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !admitted {
		t.Fatalf("telemetry sent to advertised UDP %s was not received by bound listener %s", gotAdvAddr, gotBoundAddr)
	}
}

// spec: host-runtime / ADR-115 GraphQL front door and dual output/websocket streaming planes
func TestUIMiddlewareWebSocketProxyRouting(t *testing.T) {
	telemetryUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" {
			t.Errorf("telemetry upstream path = %q, want /ws", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("UPSTREAM-TELEMETRY:" + r.URL.Path))
	}))
	defer telemetryUpstream.Close()

	graphUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws" {
			t.Errorf("graph upstream path = %q, want /ws", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("UPSTREAM-GRAPH:" + r.URL.Path))
	}))
	defer graphUpstream.Close()

	if _, err := NewUIMiddleware("", nil, WebSocketProxyRoutes{TelemetryWS: "ftp://127.0.0.1:8081/ws"}); err == nil {
		t.Fatal("expected unsupported WebSocket scheme error")
	}

	var ready atomic.Bool
	mw, err := NewUIMiddleware("", ready.Load, WebSocketProxyRoutes{
		TelemetryWS: strings.Replace(telemetryUpstream.URL, "http://", "ws://", 1) + "/ws",
		GraphWS:     strings.Replace(graphUpstream.URL, "http://", "ws://", 1) + "/ws",
	})
	if err != nil {
		t.Fatalf("NewUIMiddleware: %v", err)
	}
	frontDoor := httptest.NewServer(mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("FALLBACK"))
	})))
	defer frontDoor.Close()

	checkGet := func(url string, wantStatus int, wantBody string) {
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
		if resp.StatusCode != wantStatus || string(body) != wantBody {
			t.Fatalf("GET %s = (%d, %q), want (%d, %q)", url, resp.StatusCode, string(body), wantStatus, wantBody)
		}
	}

	// Pre-ready: 503 NOT READY
	checkGet(frontDoor.URL+"/ws/telemetry", http.StatusServiceUnavailable, "NOT READY")
	checkGet(frontDoor.URL+"/ws/graph", http.StatusServiceUnavailable, "NOT READY")

	// Method guard: POST /ws/telemetry -> 405
	postResp, err := http.Post(frontDoor.URL+"/ws/telemetry", "application/json", strings.NewReader("{}")) //nolint:noctx
	if err != nil {
		t.Fatalf("POST /ws/telemetry: %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /ws/telemetry status = %d, want 405", postResp.StatusCode)
	}

	// Post-ready: native clients (no Origin) and same-origin browser requests route to distinct upstreams.
	ready.Store(true)
	checkGet(frontDoor.URL+"/ws/telemetry", http.StatusOK, "UPSTREAM-TELEMETRY:/ws")
	checkGet(frontDoor.URL+"/ws/graph", http.StatusOK, "UPSTREAM-GRAPH:/ws")

	checkOrigin := func(route string, origins []string, wantStatus int, wantBodySubstr string) {
		t.Helper()
		req, reqErr := http.NewRequest(http.MethodGet, frontDoor.URL+route, nil) //nolint:noctx
		if reqErr != nil {
			t.Fatalf("NewRequest(%s): %v", route, reqErr)
		}
		for _, o := range origins {
			req.Header.Add("Origin", o)
		}
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("Do(%s, Origin=%v): %v", route, origins, doErr)
		}
		defer func() { _ = resp.Body.Close() }()
		body, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			t.Fatalf("read %s: %v", route, readErr)
		}
		if resp.StatusCode != wantStatus || !strings.Contains(string(body), wantBodySubstr) {
			t.Fatalf("%s Origin=%v -> (%d, %q), want (%d containing %q)",
				route, origins, resp.StatusCode, string(body), wantStatus, wantBodySubstr)
		}
	}

	frontParsed, parseErr := url.Parse(frontDoor.URL)
	if parseErr != nil {
		t.Fatalf("parse frontDoor.URL: %v", parseErr)
	}
	for _, route := range []struct {
		path string
		want string
	}{
		{"/ws/telemetry", "UPSTREAM-TELEMETRY:/ws"},
		{"/ws/graph", "UPSTREAM-GRAPH:/ws"},
	} {
		// Same-origin accepted.
		checkOrigin(route.path, []string{frontDoor.URL}, http.StatusOK, route.want)

		// Foreign / malformed browser Origins rejected with 403 before proxying.
		for _, badOrigins := range [][]string{
			{"http://evil.example"},
			{"http://127.0.0.1:5173"},
			{"https://" + frontParsed.Host},
			{"null"},
			{""},
			{frontDoor.URL + "/extra"},
			{"http://user@" + frontParsed.Host},
			{frontDoor.URL, "http://evil.example"},
		} {
			checkOrigin(route.path, badOrigins, http.StatusForbidden, "forbidden websocket origin")
		}
	}

	// Unlisted custom hostname fails closed (DNS-rebinding defense); explicit AllowedHosts admits it with :80 normalization and case-insensitive matching.
	defaultPortHandler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://gcs.boxbotix.local/ws/telemetry", nil)
	req.Host = "gcs.boxbotix.local"
	req.Header.Set("Origin", "http://GCS.BOXBOTIX.LOCAL:80")
	defaultPortHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unlisted gcs.boxbotix.local same-origin check = (%d, %q), want 403", rec.Code, rec.Body.String())
	}

	allowedMW, allowErr := NewUIMiddleware("", ready.Load, WebSocketProxyRoutes{
		TelemetryWS:  strings.Replace(telemetryUpstream.URL, "http://", "ws://", 1) + "/ws",
		GraphWS:      strings.Replace(graphUpstream.URL, "http://", "ws://", 1) + "/ws",
		AllowedHosts: []string{"gcs.boxbotix.local"},
	})
	if allowErr != nil {
		t.Fatalf("NewUIMiddleware(AllowedHosts): %v", allowErr)
	}
	allowedHandler := allowedMW(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec = httptest.NewRecorder()
	allowedHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "UPSTREAM-TELEMETRY:/ws" {
		t.Fatalf("allowlisted default :80 same-origin check = (%d, %q), want (200, UPSTREAM-TELEMETRY:/ws)", rec.Code, rec.Body.String())
	}
}

// spec: host-runtime / Default loopback WebSocket binds and opt-in Prometheus metrics listener
func TestDefaultLoopbackListenerHygieneAndMetricsOptIn(t *testing.T) {
	extractOutputPortHost := func(t *testing.T, cfg *config.Config, compName string) string {
		t.Helper()
		var parsed struct {
			Ports struct {
				Outputs []struct {
					Config struct {
						Host string `json:"host"`
					} `json:"config"`
				} `json:"outputs"`
			} `json:"ports"`
		}
		if err := json.Unmarshal(cfg.Components[compName].Config, &parsed); err != nil {
			t.Fatalf("decode %s: %v", compName, err)
		}
		if len(parsed.Ports.Outputs) != 1 {
			t.Fatalf("%s outputs len = %d, want 1", compName, len(parsed.Ports.Outputs))
		}
		return parsed.Ports.Outputs[0].Config.Host
	}

	extractInputPortHost := func(t *testing.T, cfg *config.Config, compName string) string {
		t.Helper()
		var parsed struct {
			Ports struct {
				Inputs []struct {
					Config struct {
						Host string `json:"host"`
					} `json:"config"`
				} `json:"inputs"`
			} `json:"ports"`
		}
		if err := json.Unmarshal(cfg.Components[compName].Config, &parsed); err != nil {
			t.Fatalf("decode %s: %v", compName, err)
		}
		if len(parsed.Ports.Inputs) != 1 {
			t.Fatalf("%s inputs len = %d, want 1", compName, len(parsed.Ports.Inputs))
		}
		return parsed.Ports.Inputs[0].Config.Host
	}

	cfg, err := LoadConfig("", PortOverrides{})
	if err != nil {
		t.Fatalf("LoadConfig default: %v", err)
	}
	if cfg.Services["metrics"].Enabled {
		t.Fatal("default services.metrics.enabled = true, want false")
	}
	for _, wsComp := range []string{TelemetryWSComponent, GraphWSComponent} {
		if got := extractOutputPortHost(t, cfg, wsComp); got != "127.0.0.1" {
			t.Fatalf("default %s raw output host = %q, want 127.0.0.1", wsComp, got)
		}
	}
	if got := extractInputPortHost(t, cfg, MAVLinkIngestComponent); got != "127.0.0.1" {
		t.Fatalf("default %s raw input host = %q, want 127.0.0.1", MAVLinkIngestComponent, got)
	}

	optIn, err := LoadConfig("", PortOverrides{
		MetricsPort: 19090,
		BindHost:    "0.0.0.0",
	})
	if err != nil {
		t.Fatalf("LoadConfig opt-in: %v", err)
	}
	if !optIn.Services["metrics"].Enabled {
		t.Fatal("MetricsPort > 0 did not enable services.metrics")
	}
	ep, err := ResolveEndpoints(optIn)
	if err != nil {
		t.Fatalf("ResolveEndpoints opt-in: %v", err)
	}
	if ep.MetricsPort != 19090 {
		t.Fatalf("opt-in MetricsPort = %d, want 19090", ep.MetricsPort)
	}
	for _, wsComp := range []string{TelemetryWSComponent, GraphWSComponent} {
		if got := extractOutputPortHost(t, optIn, wsComp); got != "0.0.0.0" {
			t.Fatalf("overridden %s raw output host = %q, want 0.0.0.0", wsComp, got)
		}
	}
	if got := extractInputPortHost(t, optIn, MAVLinkIngestComponent); got != "0.0.0.0" {
		t.Fatalf("overridden %s raw input host = %q, want 0.0.0.0", MAVLinkIngestComponent, got)
	}

	for _, badPort := range []int{1023, 65536} {
		if _, err := LoadConfig("", PortOverrides{MetricsPort: badPort}); err == nil {
			t.Fatalf("expected range error for MetricsPort=%d", badPort)
		}
	}
}

// spec: host-runtime / Default loopback WebSocket binds and opt-in Prometheus metrics listener
func TestSelectDistinctPortsExcludesExplicitMetricsPort(t *testing.T) {
	if got := ephemeralExcludedTCPPorts(PortOverrides{}); len(got) != 0 {
		t.Fatalf("ephemeralExcludedTCPPorts(default) = %v, want empty", got)
	}
	if got := ephemeralExcludedTCPPorts(PortOverrides{MetricsPort: -1}); len(got) != 0 {
		t.Fatalf("ephemeralExcludedTCPPorts(MetricsPort=-1) = %v, want empty", got)
	}
	excluded := ephemeralExcludedTCPPorts(PortOverrides{MetricsPort: 19090})
	if _, ok := excluded[19090]; !ok || len(excluded) != 1 {
		t.Fatalf("ephemeralExcludedTCPPorts(MetricsPort=19090) = %v, want {19090}", excluded)
	}

	candidates := []int{19090, 18080, 19090, 18081, 18080, 18082}
	closed := make([]bool, len(candidates))
	idx := 0
	ports, err := selectDistinctPorts(3, excluded, func() (func(), int, error) {
		for prev := range idx {
			if closed[prev] {
				t.Fatalf("probe %d (port %d) closed prematurely before selection completed", prev, candidates[prev])
			}
		}
		cur := idx
		port := candidates[cur]
		idx++
		return func() { closed[cur] = true }, port, nil
	})
	if err != nil {
		t.Fatalf("selectDistinctPorts: %v", err)
	}
	want := []int{18080, 18081, 18082}
	if !slices.Equal(ports, want) {
		t.Fatalf("selectDistinctPorts = %v, want %v", ports, want)
	}
	for i := range idx {
		if !closed[i] {
			t.Fatalf("probe %d (port %d) was not closed on return", i, candidates[i])
		}
	}

	// Exhaustion when candidates repeatedly land on the excluded port returns an error.
	_, err = selectDistinctPorts(2, excluded, func() (func(), int, error) {
		return func() {}, 19090, nil
	})
	if err == nil || !strings.Contains(err.Error(), "non-excluded ports") {
		t.Fatalf("expected exhausted non-excluded port error, got %v", err)
	}
}

type stubTCPListener struct {
	addr   net.Addr
	closed bool
}

func (s *stubTCPListener) Accept() (net.Conn, error) { return nil, errors.New("not implemented") }
func (s *stubTCPListener) Close() error {
	s.closed = true
	return nil
}
func (s *stubTCPListener) Addr() net.Addr { return s.addr }

// spec: host-runtime / Embedded NATS JetStream and SemEngine SKG pipeline lifecycle
// spec: host-runtime / Default loopback WebSocket binds and opt-in Prometheus metrics listener
func TestAllocateLoopbackPortsDualStackAndStartEphemeralRetry(t *testing.T) {
	t.Run("AllocateLoopbackPorts returns distinct ports bindable on wildcard and loopback", func(t *testing.T) {
		ports, err := AllocateLoopbackPorts(4)
		if err != nil {
			t.Fatalf("AllocateLoopbackPorts(4): %v", err)
		}
		if len(ports) != 4 {
			t.Fatalf("len(ports) = %d, want 4", len(ports))
		}
		seen := make(map[int]bool, 4)
		for _, p := range ports {
			if seen[p] {
				t.Fatalf("duplicate port %d in %v", p, ports)
			}
			seen[p] = true
			lnWild, wErr := net.Listen("tcp", ":"+strconv.Itoa(p))
			if wErr != nil {
				t.Fatalf("allocated port %d failed dual-stack wildcard bind :%d: %v", p, p, wErr)
			}
			_ = lnWild.Close()
			lnLoop, lErr := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
			if lErr != nil {
				t.Fatalf("allocated port %d failed 127.0.0.1:%d bind: %v", p, p, lErr)
			}
			_ = lnLoop.Close()
		}
	})

	t.Run("probeAvailableTCPPortWith skips foreign 127.0.0.1 occupancy and accepts dual-stack self-owned ports", func(t *testing.T) {
		// Port 41001: foreign occupant on 127.0.0.1 (listenLoopback fails, ownsLoopback=false) -> skipped while held open.
		// Port 41002: Linux dual-stack self-owned (listenLoopback fails, ownsLoopback=true) -> accepted.
		// Port 41003: BSD/macOS dual-bind (listenLoopback succeeds) -> accepted with both listeners closed on return.
		wildListeners := []*stubTCPListener{
			{addr: &net.TCPAddr{IP: net.IPv6unspecified, Port: 41001}},
			{addr: &net.TCPAddr{IP: net.IPv6unspecified, Port: 41002}},
			{addr: &net.TCPAddr{IP: net.IPv6unspecified, Port: 41003}},
		}
		loopListener41003 := &stubTCPListener{addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 41003}}
		wildIdx := 0
		ports, err := selectDistinctPorts(2, nil, func() (func(), int, error) {
			for prev := range wildIdx {
				if wildListeners[prev].closed {
					t.Fatalf("wildcard listener %d (port %d) closed prematurely before selection finished", prev, wildListeners[prev].addr.(*net.TCPAddr).Port)
				}
			}
			return probeAvailableTCPPortWith(
				func() (net.Listener, error) {
					ln := wildListeners[wildIdx]
					wildIdx++
					return ln, nil
				},
				func(port int) (net.Listener, error) {
					if port == 41003 {
						return loopListener41003, nil
					}
					return nil, errors.New("bind: address already in use")
				},
				func(_ net.Listener, port int) bool {
					return port == 41002
				},
			)
		})
		if err != nil {
			t.Fatalf("selectDistinctPorts: %v", err)
		}
		want := []int{41002, 41003}
		if !slices.Equal(ports, want) {
			t.Fatalf("ports = %v, want %v (must skip foreign-occupied 41001)", ports, want)
		}
		for i, ln := range wildListeners {
			if !ln.closed {
				t.Fatalf("wildListeners[%d] was not closed on return", i)
			}
		}
		if !loopListener41003.closed {
			t.Fatal("loopListener41003 was not closed on return")
		}
	})

	t.Run("listenerOwnsLoopbackIPv4 distinguishes IPv4 loopback ownership from IPv6-only listener", func(t *testing.T) {
		ln4, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("Listen tcp4: %v", err)
		}
		defer func() { _ = ln4.Close() }()
		if !listenerOwnsLoopbackIPv4(ln4, ln4.Addr().(*net.TCPAddr).Port) {
			t.Fatal("expected listenerOwnsLoopbackIPv4 to return true for 127.0.0.1 listener")
		}
		if ln6, v6Err := net.Listen("tcp6", "[::1]:0"); v6Err == nil {
			defer func() { _ = ln6.Close() }()
			if listenerOwnsLoopbackIPv4(ln6, ln6.Addr().(*net.TCPAddr).Port) {
				t.Fatal("expected listenerOwnsLoopbackIPv4 to return false for [::1]-only listener")
			}
		}
	})

	t.Run("StartEphemeral retries auto-allocated EADDRINUSE without masking caller-pinned port conflicts", func(t *testing.T) {
		ctx := context.Background()

		// 1. Auto-allocated port hits EADDRINUSE on attempt 1 -> reallocates fresh ports and succeeds on attempt 2.
		tcpBatches := [][]int{{42001, 42002, 42003}, {42011, 42012, 42013}}
		udpBatches := [][]int{{43001}, {43002}}
		tcpCalls, udpCalls, startCalls := 0, 0, 0
		var seenOpts []PortOverrides
		rt, err := startEphemeralWith(
			ctx,
			Options{},
			3,
			func(count int, excluded map[int]struct{}) ([]int, error) {
				if count != 3 || len(excluded) != 0 {
					t.Fatalf("allocTCP(%d, %v), want (3, empty)", count, excluded)
				}
				b := tcpBatches[tcpCalls]
				tcpCalls++
				return b, nil
			},
			func(count int) ([]int, error) {
				b := udpBatches[udpCalls]
				udpCalls++
				return b, nil
			},
			func(_ context.Context, tryOpts Options) (*Runtime, error) {
				startCalls++
				seenOpts = append(seenOpts, tryOpts.Overrides)
				if startCalls == 1 {
					return nil, fmt.Errorf("bind HTTP listener: listen tcp 127.0.0.1:%d: bind: address already in use", tryOpts.Overrides.HTTPPort)
				}
				return &Runtime{}, nil
			},
		)
		if err != nil || rt == nil {
			t.Fatalf("auto-allocated EADDRINUSE retry failed: rt=%v err=%v", rt, err)
		}
		if startCalls != 2 || tcpCalls != 2 || udpCalls != 2 {
			t.Fatalf("calls = (start=%d tcp=%d udp=%d), want (2, 2, 2)", startCalls, tcpCalls, udpCalls)
		}
		if seenOpts[1].HTTPPort != 42011 || seenOpts[1].MAVLinkUDPPort != 43002 {
			t.Fatalf("attempt 2 overrides = %+v, want reallocated HTTP=42011 UDP=43002", seenOpts[1])
		}

		// 2. Caller-pinned MetricsPort conflict fails immediately on attempt 1 without retry.
		pinnedCalls := 0
		_, err = startEphemeralWith(
			ctx,
			Options{Overrides: PortOverrides{MetricsPort: 19090}},
			4,
			func(count int, excluded map[int]struct{}) ([]int, error) {
				if _, ok := excluded[19090]; !ok || count != 3 {
					t.Fatalf("expected pinned MetricsPort 19090 excluded and count=3, got count=%d excluded=%v", count, excluded)
				}
				return []int{42101, 42102, 42103}, nil
			},
			func(int) ([]int, error) { return []int{43101}, nil },
			func(_ context.Context, _ Options) (*Runtime, error) {
				pinnedCalls++
				return nil, errors.New("start metrics diagnostics: Server.Start: failed to start server on port 19090 failed: listen tcp :19090: bind: address already in use")
			},
		)
		if err == nil || !strings.Contains(err.Error(), "19090") {
			t.Fatalf("expected pinned MetricsPort EADDRINUSE error, got %v", err)
		}
		if pinnedCalls != 1 {
			t.Fatalf("pinned MetricsPort conflict retried %d times, want 1 (must never mask caller-pinned conflict)", pinnedCalls)
		}

		// 3. Caller-pinned HTTPPort is preserved, excluded from auto-allocation, and fails immediately on conflict.
		httpPinnedCalls := 0
		_, err = startEphemeralWith(
			ctx,
			Options{Overrides: PortOverrides{HTTPPort: 18080}},
			4,
			func(count int, excluded map[int]struct{}) ([]int, error) {
				if _, ok := excluded[18080]; !ok || count != 2 {
					t.Fatalf("expected pinned HTTPPort 18080 excluded and count=2, got count=%d excluded=%v", count, excluded)
				}
				return []int{42201, 42202}, nil
			},
			func(int) ([]int, error) { return []int{43201}, nil },
			func(_ context.Context, tryOpts Options) (*Runtime, error) {
				httpPinnedCalls++
				if tryOpts.Overrides.HTTPPort != 18080 {
					t.Fatalf("StartEphemeral overwrote caller-pinned HTTPPort=%d", tryOpts.Overrides.HTTPPort)
				}
				return nil, errors.New("bind HTTP listener: listen tcp 127.0.0.1:18080: bind: address already in use")
			},
		)
		if err == nil || httpPinnedCalls != 1 {
			t.Fatalf("pinned HTTPPort conflict: calls=%d err=%v, want calls=1 non-nil err", httpPinnedCalls, err)
		}

		// 4. Cross-transport port overlap: auto-allocated TCP port == caller-pinned UDP port (and vice versa)
		// MUST still retry because collision classification matches (transport, port).
		tcpOverlapCalls := 0
		tcpOverlapBatches := [][]int{{42500, 42501, 42502}, {42510, 42511, 42512}}
		rt, err = startEphemeralWith(
			ctx,
			Options{Overrides: PortOverrides{MAVLinkUDPPort: 42500}},
			3,
			func(count int, _ map[int]struct{}) ([]int, error) {
				b := tcpOverlapBatches[tcpOverlapCalls]
				return b[:count], nil
			},
			func(int) ([]int, error) {
				t.Fatal("allocUDP must not be called when MAVLinkUDPPort is caller-pinned")
				return nil, nil
			},
			func(_ context.Context, tryOpts Options) (*Runtime, error) {
				tcpOverlapCalls++
				if tcpOverlapCalls == 1 {
					return nil, fmt.Errorf("bind HTTP listener: listen tcp 127.0.0.1:%d: bind: address already in use", tryOpts.Overrides.HTTPPort)
				}
				return &Runtime{}, nil
			},
		)
		if err != nil || rt == nil || tcpOverlapCalls != 2 {
			t.Fatalf("auto TCP == pinned UDP overlap: rt=%v calls=%d err=%v, want retry success in 2 calls", rt, tcpOverlapCalls, err)
		}

		udpOverlapCalls := 0
		udpOverlapBatches := [][]int{{42600}, {42601}}
		rt, err = startEphemeralWith(
			ctx,
			Options{Overrides: PortOverrides{HTTPPort: 42600}},
			3,
			func(count int, _ map[int]struct{}) ([]int, error) { return []int{42611, 42612}[:count], nil },
			func(int) ([]int, error) {
				b := udpOverlapBatches[udpOverlapCalls]
				return b, nil
			},
			func(_ context.Context, tryOpts Options) (*Runtime, error) {
				udpOverlapCalls++
				if udpOverlapCalls == 1 {
					return nil, fmt.Errorf("mavlink udp bind: listen udp 127.0.0.1:%d: bind: address already in use", tryOpts.Overrides.MAVLinkUDPPort)
				}
				return &Runtime{}, nil
			},
		)
		if err != nil || rt == nil || udpOverlapCalls != 2 {
			t.Fatalf("auto UDP == pinned TCP overlap: rt=%v calls=%d err=%v, want retry success in 2 calls", rt, udpOverlapCalls, err)
		}

		// 5. Genuine caller-pinned UDP conflict (even when an auto-allocated TCP port shares the same number)
		// and unrelated bind errors (not in auto-allocated endpoints) fail immediately.
		pinnedUDPCalls := 0
		_, err = startEphemeralWith(
			ctx,
			Options{Overrides: PortOverrides{MAVLinkUDPPort: 42700}},
			4,
			func(int, map[int]struct{}) ([]int, error) { return []int{42700, 42701, 42702}, nil },
			func(int) ([]int, error) { return nil, nil },
			func(_ context.Context, _ Options) (*Runtime, error) {
				pinnedUDPCalls++
				return nil, errors.New("mavlink udp bind: listen udp 127.0.0.1:42700: bind: address already in use")
			},
		)
		if err == nil || pinnedUDPCalls != 1 {
			t.Fatalf("pinned UDP conflict: calls=%d err=%v, want calls=1 non-nil err", pinnedUDPCalls, err)
		}

		unrelatedBindCalls := 0
		_, err = startEphemeralWith(
			ctx,
			Options{},
			4,
			func(int, map[int]struct{}) ([]int, error) { return []int{42801, 42802, 42803}, nil },
			func(int) ([]int, error) { return []int{43801}, nil },
			func(_ context.Context, _ Options) (*Runtime, error) {
				unrelatedBindCalls++
				return nil, errors.New("start embedded nats: listen tcp 127.0.0.1:4222: bind: address already in use")
			},
		)
		if err == nil || unrelatedBindCalls != 1 {
			t.Fatalf("unrelated bind EADDRINUSE: calls=%d err=%v, want calls=1 non-nil err", unrelatedBindCalls, err)
		}

		// 6. All ports caller-pinned makes zero allocator calls and fails immediately without retry.
		allPinnedCalls := 0
		_, err = startEphemeralWith(
			ctx,
			Options{Overrides: PortOverrides{HTTPPort: 18080, TelemetryWSPort: 18081, GraphWSPort: 18082, MAVLinkUDPPort: 14555}},
			4,
			func(int, map[int]struct{}) ([]int, error) {
				t.Fatal("allocTCP must not be called when all TCP ports are caller-pinned")
				return nil, nil
			},
			func(int) ([]int, error) {
				t.Fatal("allocUDP must not be called when MAVLinkUDPPort is caller-pinned")
				return nil, nil
			},
			func(_ context.Context, _ Options) (*Runtime, error) {
				allPinnedCalls++
				return nil, errors.New("listen tcp 127.0.0.1:18081: bind: address already in use")
			},
		)
		if err == nil || allPinnedCalls != 1 {
			t.Fatalf("all-pinned conflict: calls=%d err=%v, want calls=1 non-nil err", allPinnedCalls, err)
		}

		// 5. Non-EADDRINUSE error does not retry, and repeated auto-allocated EADDRINUSE stops at maxAttempts.
		nonAddrCalls := 0
		_, err = startEphemeralWith(
			ctx,
			Options{},
			4,
			func(int, map[int]struct{}) ([]int, error) { return []int{42301, 42302, 42303}, nil },
			func(int) ([]int, error) { return []int{43301}, nil },
			func(_ context.Context, _ Options) (*Runtime, error) {
				nonAddrCalls++
				return nil, errors.New("synthetic config failure")
			},
		)
		if err == nil || nonAddrCalls != 1 {
			t.Fatalf("non-EADDRINUSE: calls=%d err=%v, want calls=1 non-nil err", nonAddrCalls, err)
		}

		exhaustCalls := 0
		_, err = startEphemeralWith(
			ctx,
			Options{},
			3,
			func(int, map[int]struct{}) ([]int, error) { return []int{42401, 42402, 42403}, nil },
			func(int) ([]int, error) { return []int{43401}, nil },
			func(_ context.Context, _ Options) (*Runtime, error) {
				exhaustCalls++
				return nil, errors.New("listen tcp 127.0.0.1:42401: bind: address already in use")
			},
		)
		if err == nil || exhaustCalls != 3 {
			t.Fatalf("exhausted auto-allocated EADDRINUSE: calls=%d err=%v, want calls=3 non-nil err", exhaustCalls, err)
		}
	})
}

// spec: host-runtime / Decoupled MAVLink UDP LAN bind host, loopback HTTP default, and repeatable peer allowlist CLI overrides
func TestDecoupledMAVLinkLANBindAndAllowedPeersOverrides(t *testing.T) {
	extractHTTPHost := func(cfg *config.Config) string {
		t.Helper()
		var parsed struct {
			HTTPHost string `json:"http_host"`
		}
		if err := json.Unmarshal(cfg.Services["service-manager"].Config, &parsed); err != nil {
			t.Fatalf("unmarshal service-manager: %v", err)
		}
		return parsed.HTTPHost
	}
	extractWSHost := func(cfg *config.Config, name string) string {
		t.Helper()
		var parsed struct {
			Ports struct {
				Outputs []struct {
					Config struct {
						Host string `json:"host"`
					} `json:"config"`
				} `json:"outputs"`
			} `json:"ports"`
		}
		if err := json.Unmarshal(cfg.Components[name].Config, &parsed); err != nil {
			t.Fatalf("unmarshal %s: %v", name, err)
		}
		return parsed.Ports.Outputs[0].Config.Host
	}
	extractMAV := func(cfg *config.Config) (string, []string) {
		t.Helper()
		var parsed struct {
			AllowedPeers []string `json:"allowed_peers"`
			Ports        struct {
				Inputs []struct {
					Config struct {
						Host string `json:"host"`
					} `json:"config"`
				} `json:"inputs"`
			} `json:"ports"`
		}
		if err := json.Unmarshal(cfg.Components[MAVLinkIngestComponent].Config, &parsed); err != nil {
			t.Fatalf("unmarshal mavlink: %v", err)
		}
		return parsed.Ports.Inputs[0].Config.Host, parsed.AllowedPeers
	}

	// Default config binds service-manager HTTP to 127.0.0.1.
	defaultPrep, err := PrepareConfig("", PortOverrides{}, "v0.1.0-test")
	if err != nil {
		t.Fatalf("PrepareConfig default: %v", err)
	}
	if got := extractHTTPHost(defaultPrep.Effective); got != "127.0.0.1" {
		t.Fatalf("default service-manager http_host = %q, want 127.0.0.1", got)
	}

	// Pinned LAN MAVLink bind leaves HTTP and both WebSockets on 127.0.0.1 and passes PrepareConfig offline.
	prep, err := PrepareConfig("", PortOverrides{
		MAVLinkBindHost:     "192.168.50.10",
		MAVLinkAllowedPeers: []string{"192.168.50.2", "10.42.0.0/24"},
	}, "v0.1.0-test")
	if err != nil {
		t.Fatalf("PrepareConfig pinned LAN MAVLink: %v", err)
	}
	if got := extractHTTPHost(prep.Effective); got != "127.0.0.1" {
		t.Fatalf("service-manager http_host under MAVLinkBindHost = %q, want 127.0.0.1", got)
	}
	for _, wsComp := range []string{TelemetryWSComponent, GraphWSComponent} {
		if got := extractWSHost(prep.Effective, wsComp); got != "127.0.0.1" {
			t.Fatalf("%s host = %q, want 127.0.0.1", wsComp, got)
		}
	}
	mavHost, mavPeers := extractMAV(prep.Effective)
	if mavHost != "192.168.50.10" || !slices.Equal(mavPeers, []string{"192.168.50.2", "10.42.0.0/24"}) {
		t.Fatalf("mavlink-ingest = (host=%q, allowed_peers=%v), want (192.168.50.10, [192.168.50.2 10.42.0.0/24])", mavHost, mavPeers)
	}
	ep, err := ResolveEndpoints(prep.Effective)
	if err != nil {
		t.Fatalf("ResolveEndpoints: %v", err)
	}
	if ep.HTTPBaseURL != "http://127.0.0.1:8080" {
		t.Fatalf("HTTPBaseURL = %q, want http://127.0.0.1:8080", ep.HTTPBaseURL)
	}
	if ep.MAVLinkUDPAddr != "192.168.50.10:14550" {
		t.Fatalf("MAVLinkUDPAddr = %q, want 192.168.50.10:14550", ep.MAVLinkUDPAddr)
	}

	// BindHost keeps its existing WebSocket + MAVLink UDP scope and never alters service-manager http_host.
	bindHostOnly, err := PrepareConfig("", PortOverrides{
		BindHost:            "192.168.50.10",
		MAVLinkAllowedPeers: []string{"192.168.50.2"},
	}, "v0.1.0-test")
	if err != nil {
		t.Fatalf("PrepareConfig BindHost non-loopback with pinned peer: %v", err)
	}
	if got := extractHTTPHost(bindHostOnly.Effective); got != "127.0.0.1" {
		t.Fatalf("service-manager http_host under -bind-host = %q, want 127.0.0.1", got)
	}
	for _, wsComp := range []string{TelemetryWSComponent, GraphWSComponent} {
		if got := extractWSHost(bindHostOnly.Effective, wsComp); got != "192.168.50.10" {
			t.Fatalf("%s host under -bind-host = %q, want 192.168.50.10", wsComp, got)
		}
	}

	// ResolveEndpoints honors explicit service-manager.http_host and rejects non-IP values.
	for _, tc := range []struct {
		httpHost string
		wantURL  string
		wantErr  bool
	}{
		{httpHost: "::1", wantURL: "http://[::1]:8080"},
		{httpHost: "0.0.0.0", wantURL: "http://127.0.0.1:8080"},
		{httpHost: "::", wantURL: "http://127.0.0.1:8080"},
		{httpHost: "", wantURL: "http://127.0.0.1:8080"},
		{httpHost: "not-an-ip", wantErr: true},
		{httpHost: "127.0.0.1:8080", wantErr: true},
	} {
		customCfg, lErr := LoadConfig("", PortOverrides{})
		if lErr != nil {
			t.Fatalf("LoadConfig(%q): %v", tc.httpHost, lErr)
		}
		if pErr := patchJSONField(customCfg.Services, "service-manager", "http_host", tc.httpHost, false); pErr != nil {
			t.Fatalf("patch http_host=%q: %v", tc.httpHost, pErr)
		}
		gotEp, rErr := ResolveEndpoints(customCfg)
		if tc.wantErr {
			if rErr == nil {
				t.Fatalf("ResolveEndpoints(http_host=%q) succeeded (%+v), want error", tc.httpHost, gotEp)
			}
			continue
		}
		if rErr != nil {
			t.Fatalf("ResolveEndpoints(http_host=%q): %v", tc.httpHost, rErr)
		}
		if gotEp.HTTPBaseURL != tc.wantURL {
			t.Fatalf("ResolveEndpoints(http_host=%q).HTTPBaseURL = %q, want %q", tc.httpHost, gotEp.HTTPBaseURL, tc.wantURL)
		}
	}

	// MAVLinkBindHost takes precedence over BindHost for mavlink-ingest while BindHost keeps WebSockets scope.
	precedence, err := PrepareConfig("", PortOverrides{
		BindHost:            "127.0.0.1",
		MAVLinkBindHost:     "192.168.50.10",
		MAVLinkAllowedPeers: []string{"192.168.50.2"},
	}, "v0.1.0-test")
	if err != nil {
		t.Fatalf("PrepareConfig precedence: %v", err)
	}
	gotHost, _ := extractMAV(precedence.Effective)
	if gotHost != "192.168.50.10" {
		t.Fatalf("MAVLinkBindHost precedence host = %q, want 192.168.50.10", gotHost)
	}

	// Unpinned non-loopback and post-normalization catch-all /0 fail closed offline.
	badOverrides := []PortOverrides{
		{MAVLinkBindHost: "192.168.50.10"},
		{MAVLinkBindHost: "0.0.0.0"},
		{BindHost: "0.0.0.0"},
		{MAVLinkBindHost: "192.168.50.10", MAVLinkAllowedPeers: []string{"0.0.0.0/0"}},
		{MAVLinkBindHost: "192.168.50.10", MAVLinkAllowedPeers: []string{"::/0"}},
		{MAVLinkBindHost: "192.168.50.10", MAVLinkAllowedPeers: []string{"::ffff:0.0.0.0/96"}},
	}
	for i, ov := range badOverrides {
		if _, badErr := PrepareConfig("", ov, "v0.1.0-test"); badErr == nil {
			t.Fatalf("case %d (%+v): PrepareConfig succeeded, want fail-closed error", i, ov)
		}
	}
}

type stubOfflineLifecycleComponent struct {
	initErr     error
	initCalls   atomic.Int32
	startCalls  atomic.Int32
	inputPorts  []component.Port
	outputPorts []component.Port
}

func (s *stubOfflineLifecycleComponent) InputPorts() []component.Port  { return s.inputPorts }
func (s *stubOfflineLifecycleComponent) OutputPorts() []component.Port { return s.outputPorts }
func (s *stubOfflineLifecycleComponent) Health() component.HealthStatus {
	return component.HealthStatus{Healthy: true}
}
func (s *stubOfflineLifecycleComponent) DataFlow() component.FlowMetrics {
	return component.FlowMetrics{}
}
func (s *stubOfflineLifecycleComponent) Initialize() error {
	s.initCalls.Add(1)
	return s.initErr
}
func (s *stubOfflineLifecycleComponent) Start(context.Context) error {
	s.startCalls.Add(1)
	return nil
}
func (s *stubOfflineLifecycleComponent) Stop(context.Context) error { return nil }

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
func TestStartEmbeddedNATSMaxPending512MiB(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srv, err := startEmbeddedNATS(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("startEmbeddedNATS: %v", err)
	}
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})

	varz, err := srv.Varz(nil)
	if err != nil {
		t.Fatalf("srv.Varz: %v", err)
	}
	const wantMaxPending int64 = 536870912 // 512 MiB per SemEngine docs/boot.md
	if varz.MaxPending != wantMaxPending {
		t.Fatalf("embedded NATS MaxPending = %d, want %d (512 MiB)", varz.MaxPending, wantMaxPending)
	}
}

// spec: host-runtime / SemEngine v0.1.0-alpha.17 host lifecycle, observer, and fail-closed config admission
func TestValidateServiceCompositionOfflineLifecycleAdmission(t *testing.T) {
	t.Run("rejects unknown component-manager keys and trailing JSON offline", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  json.RawMessage
		}{
			{name: "retired watch_config key", raw: json.RawMessage(`{"watch_config":true}`)},
			{name: "unknown key", raw: json.RawMessage(`{"unknown_field":1}`)},
			{name: "trailing JSON value", raw: json.RawMessage(`{}{}`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg, err := LoadConfig("", PortOverrides{})
				if err != nil {
					t.Fatalf("LoadConfig: %v", err)
				}
				cm := cfg.Services["component-manager"]
				cm.Config = tc.raw
				cfg.Services["component-manager"] = cm
				if _, err := ValidateOffline(cfg); err == nil {
					t.Fatalf("ValidateOffline accepted invalid component-manager config %s", string(tc.raw))
				}
			})
		}
	})

	t.Run("rejects unknown enabled service offline", func(t *testing.T) {
		cfg, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		cfg.Services["nonexistent-framework-service"] = types.ServiceConfig{
			Enabled: true,
			Config:  json.RawMessage(`{}`),
		}
		if _, err := ValidateOffline(cfg); err == nil || !strings.Contains(err.Error(), "nonexistent-framework-service") {
			t.Fatalf("expected unknown service error, got %v", err)
		}
	})

	t.Run("catches graph-ingest enable_hierarchy missing inference payload offline", func(t *testing.T) {
		cfg, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		gi := cfg.Components["graph-ingest"]
		var raw map[string]any
		if err := json.Unmarshal(gi.Config, &raw); err != nil {
			t.Fatalf("unmarshal graph-ingest config: %v", err)
		}
		raw["enable_hierarchy"] = true
		encoded, err := json.Marshal(raw)
		if err != nil {
			t.Fatalf("marshal graph-ingest config: %v", err)
		}
		gi.Config = encoded
		cfg.Components["graph-ingest"] = gi
		if _, err := ValidateOffline(cfg); err == nil || !strings.Contains(err.Error(), "enable_hierarchy") {
			t.Fatalf("expected offline enable_hierarchy payload refusal, got %v", err)
		}
	})

	t.Run("runs component Lifecycle Initialize admission callback offline without starting", func(t *testing.T) {
		makeStubRegistry := func(stub *stubOfflineLifecycleComponent) *component.Registry {
			reg := component.NewRegistry()
			if err := RegisterComponents(reg); err != nil {
				t.Fatalf("RegisterComponents: %v", err)
			}
			if err := reg.Register(component.Registration{
				Name: "offline-init-probe",
				Type: types.ComponentTypeProcessor,
				Factory: func(json.RawMessage, component.Dependencies) (component.Discoverable, error) {
					return stub, nil
				},
				Ports: func(json.RawMessage, string) (component.PortConfig, error) {
					return component.PortConfigFrom(nil, nil), nil
				},
			}); err != nil {
				t.Fatalf("register offline-init-probe: %v", err)
			}
			return reg
		}

		failStub := &stubOfflineLifecycleComponent{initErr: errors.New("synthetic init invariant failed")}
		cfgFail, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		cfgFail.Components["init-probe"] = types.ComponentConfig{
			Type:    types.ComponentTypeProcessor,
			Name:    "offline-init-probe",
			Enabled: true,
			Config:  json.RawMessage(`{}`),
		}
		err = validateServiceCompositionOfflineWithRegistry(cfgFail, makeStubRegistry(failStub))
		if err == nil || !strings.Contains(err.Error(), "synthetic init invariant failed") {
			t.Fatalf("expected Initialize() error offline, got %v", err)
		}
		if failStub.initCalls.Load() != 1 || failStub.startCalls.Load() != 0 {
			t.Fatalf("failStub calls = (init=%d, start=%d), want (1, 0)", failStub.initCalls.Load(), failStub.startCalls.Load())
		}

		okStub := &stubOfflineLifecycleComponent{}
		cfgOK, err := LoadConfig("", PortOverrides{})
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		cfgOK.Components["init-probe"] = types.ComponentConfig{
			Type:    types.ComponentTypeProcessor,
			Name:    "offline-init-probe",
			Enabled: true,
			Config:  json.RawMessage(`{}`),
		}
		if err := validateServiceCompositionOfflineWithRegistry(cfgOK, makeStubRegistry(okStub)); err != nil {
			t.Fatalf("validateServiceCompositionOfflineWithRegistry(okStub): %v", err)
		}
		if okStub.initCalls.Load() != 1 || okStub.startCalls.Load() != 0 {
			t.Fatalf("okStub calls = (init=%d, start=%d), want (1, 0)", okStub.initCalls.Load(), okStub.startCalls.Load())
		}
	})
}

// spec: host-runtime / Configurable station MAVLink signing link_id and outbound GCS sysid offline validation
func TestPrepareConfigMAVLinkStationIdentityBounds(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	// Valid combinations: default omission -> (255, 1), link-only 0 -> (255, 0), paired -> (250, 7).
	validCases := []struct {
		ov         PortOverrides
		wantSysID  uint8
		wantLinkID uint8
	}{
		{ov: PortOverrides{}, wantSysID: 255, wantLinkID: 1},
		{ov: PortOverrides{MAVLinkSigningLinkID: intPtr(0)}, wantSysID: 255, wantLinkID: 0},
		{ov: PortOverrides{MAVLinkGCSSysID: intPtr(250), MAVLinkSigningLinkID: intPtr(7)}, wantSysID: 250, wantLinkID: 7},
	}
	for _, tc := range validCases {
		prepared, err := PrepareConfig("", tc.ov, "v0.3.0")
		if err != nil {
			t.Fatalf("PrepareConfig(%+v) failed: %v", tc.ov, err)
		}
		comp, err := mavlink.NewComponent(prepared.Effective.Components[MAVLinkIngestComponent].Config, component.Dependencies{})
		if err != nil {
			t.Fatalf("NewComponent(%+v): %v", tc.ov, err)
		}
		if comp.GCSSysID() != tc.wantSysID || comp.SigningLinkID() != tc.wantLinkID {
			t.Fatalf("effective station identity for %+v = (%d, %d), want (%d, %d)",
				tc.ov, comp.GCSSysID(), comp.SigningLinkID(), tc.wantSysID, tc.wantLinkID)
		}
	}

	// Out-of-range overrides fail closed offline (even when mavlink-ingest is disabled via MAVLinkUDPPort=-1).
	for _, ov := range []PortOverrides{
		{MAVLinkGCSSysID: intPtr(0)},
		{MAVLinkGCSSysID: intPtr(256)},
		{MAVLinkSigningLinkID: intPtr(-1)},
		{MAVLinkSigningLinkID: intPtr(256)},
		{MAVLinkUDPPort: -1, MAVLinkGCSSysID: intPtr(0)},
		{MAVLinkUDPPort: -1, MAVLinkSigningLinkID: intPtr(-1)},
	} {
		if _, err := PrepareConfig("", ov, "v0.3.0"); err == nil {
			t.Fatalf("PrepareConfig(%+v) unexpectedly succeeded; want offline bounds error", ov)
		}
	}
}
