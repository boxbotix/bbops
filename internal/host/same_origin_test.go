// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boxbotix/bbops/configs"
	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/copmcp"
)

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func TestValidateAllowedHosts(t *testing.T) {
	valid := []string{
		"localhost",
		"LOCALHOST",
		"127.0.0.1",
		"127.0.0.2",
		"192.168.1.50",
		"::1",
		"fd00::1",
		"0:0:0:0:0:0:0:1",
		"gcs.boxbotix.local",
		"GCS.BOXBOTIX.LOCAL",
		"bench-01.lan",
		"workstation1",
		"0x1.boxbotix.local",
		"0xdeadbeef.lan",
		"0x0.gcs.local",
		"0xgrid",
	}
	for _, h := range valid {
		if err := ValidateAllowedHosts([]string{h}); err != nil {
			t.Errorf("ValidateAllowedHosts(%q) unexpected error: %v", h, err)
		}
	}

	invalid := []struct {
		name string
		host string
	}{
		{"empty", ""},
		{"space only", " "},
		{"leading space", " gcs.boxbotix.local"},
		{"trailing space", "gcs.boxbotix.local "},
		{"port on hostname", "gcs.boxbotix.local:80"},
		{"port on ipv4", "127.0.0.1:8080"},
		{"bracketed ipv6", "[::1]"},
		{"bracketed ipv6 with port", "[::1]:8080"},
		{"scheme prefix", "http://gcs.boxbotix.local"},
		{"path suffix", "gcs.boxbotix.local/ws"},
		{"query suffix", "gcs.boxbotix.local?a=1"},
		{"fragment suffix", "gcs.boxbotix.local#x"},
		{"userinfo", "user@gcs.boxbotix.local"},
		{"wildcard star", "*"},
		{"wildcard subdomain", "*.boxbotix.local"},
		{"comma list", "a.local,b.local"},
		{"ipv4 wildcard", "0.0.0.0"},
		{"ipv6 wildcard", "::"},
		{"ipv4-mapped loopback", "::ffff:127.0.0.1"},
		{"ipv4-mapped lan", "::ffff:192.168.1.50"},
		{"ipv6 zone id", "fe80::1%en0"},
		{"ipv6 percent-encoded zone", "fe80::1%25en0"},
		{"trailing dot", "gcs.boxbotix.local."},
		{"trailing dot localhost", "localhost."},
		{"leading dot", ".boxbotix.local"},
		{"empty middle label", "gcs..boxbotix.local"},
		{"leading hyphen", "-gcs.boxbotix.local"},
		{"trailing hyphen", "gcs-.boxbotix.local"},
		{"underscore", "gcs_1.boxbotix.local"},
		{"octal ipv4", "0177.0.0.1"},
		{"short ipv4", "127.1"},
		{"decimal ipv4", "2130706433"},
		{"all-numeric tld", "gcs.123"},
		{"hex wildcard 0x0", "0x0"},
		{"hex bare 0x", "0x"},
		{"hex uppercase 0X0", "0X0"},
		{"hex loopback 0x7f000001", "0x7f000001"},
		{"hex dotted 127.0.0.0x1", "127.0.0.0x1"},
		{"hex all-parts 0x7f.0x0.0x0.0x1", "0x7f.0x0.0x0.0x1"},
		{"hex final component foo.0x1", "foo.0x1"},
		{"hex final component foo.0xdeadbeef", "foo.0xdeadbeef"},
		{"crlf injection", "gcs.local\r\nX-Test: 1"},
		{"label over 63 chars", strings.Repeat("a", 64) + ".local"},
		{"host over 253 chars", strings.Repeat("a.", 127) + "local"},
	}
	const syntheticSecret = "s3cr3t_fixture_pw_106"
	for _, tc := range invalid {
		if err := ValidateAllowedHosts([]string{tc.host}); err == nil {
			t.Errorf("ValidateAllowedHosts(%s=%q) = nil, want error", tc.name, tc.host)
		}
	}
	// Diagnostics must identify the flag and rule without echoing raw rejected values or embedded credentials.
	for _, leaky := range []string{
		"http://op:" + syntheticSecret + "@127.0.0.1:8080",
		"-" + syntheticSecret + ".local",
		syntheticSecret + "_bad.local",
		syntheticSecret + ".0x1",
		syntheticSecret + ".123-456",
	} {
		err := ValidateAllowedHosts([]string{leaky})
		if err == nil {
			t.Fatalf("ValidateAllowedHosts(%q) = nil, want error", leaky)
		}
		if !strings.Contains(err.Error(), "allowed-host") {
			t.Errorf("ValidateAllowedHosts error %q missing allowed-host identifier", err.Error())
		}
		if strings.Contains(err.Error(), syntheticSecret) {
			t.Errorf("ValidateAllowedHosts error disclosed synthetic credential: %q", err.Error())
		}
	}
}

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func TestCoveredNamespacesGuardBeforeFallbackWithCountingNext(t *testing.T) {
	wsUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("UPSTREAM-OK"))
	}))
	t.Cleanup(wsUpstream.Close)
	wsURL := strings.Replace(wsUpstream.URL, "http://", "ws://", 1) + "/ws"

	copSrv, err := copmcp.NewServer(copmcp.Options{Org: "boxbotix", Platform: "bbops"})
	if err != nil {
		t.Fatalf("copmcp.NewServer: %v", err)
	}

	emptyMW, err := NewUIMiddleware("", func() bool { return true }, WebSocketProxyRoutes{})
	if err != nil {
		t.Fatalf("NewUIMiddleware(empty): %v", err)
	}
	configuredMW, err := NewUIMiddleware("", func() bool { return true }, WebSocketProxyRoutes{
		TelemetryWS: wsURL,
		GraphWS:     wsURL,
		COPMCP:      copSrv,
	})
	if err != nil {
		t.Fatalf("NewUIMiddleware(configured): %v", err)
	}

	configsToCheck := []struct {
		name           string
		mw             func(http.Handler) http.Handler
		hasCOP         bool
		hasWS          bool
		expectNextAuth map[string]bool
	}{
		{
			name:   "NewStaticUIMiddleware (nil Control, nil COPMCP, no WS proxy)",
			mw:     NewStaticUIMiddleware("", func() bool { return true }),
			hasCOP: false,
			hasWS:  false,
		},
		{
			name:   "NewUIMiddleware with empty routes (nil Control, nil COPMCP, no WS proxy)",
			mw:     emptyMW,
			hasCOP: false,
			hasWS:  false,
		},
		{
			name:   "NewUIMiddleware with COPMCP and WS proxies (Control nil)",
			mw:     configuredMW,
			hasCOP: true,
			hasWS:  true,
		},
	}

	routes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/control"},
		{http.MethodPost, control.CommandFrontDoorPath},
		{http.MethodPost, control.TeleopFrontDoorPath},
		{http.MethodPost, control.MissionUploadFrontDoorPath},
		{http.MethodPost, control.MissionDownloadFrontDoorPath},
		{http.MethodPost, control.MissionClearFrontDoorPath},
		{http.MethodGet, "/control/extra"},
		{http.MethodGet, "/cop"},
		{http.MethodPost, copmcp.MCPFrontDoorPath},
		{http.MethodGet, copmcp.DirectorEventsPath},
		{http.MethodPost, copmcp.AnnotationsFrontDoorPath},
		{http.MethodDelete, copmcp.AnnotationsPrefixPath + "ann-1"},
		{http.MethodGet, copmcp.CopilotStatusPath},
		{http.MethodPost, copmcp.CopilotSessionPath},
		{http.MethodPost, copmcp.CopilotTurnPath},
		{http.MethodGet, "/cop/extra"},
		{http.MethodGet, "/ws"},
		{http.MethodGet, telemetryWSFrontDoorPath},
		{http.MethodGet, graphWSFrontDoorPath},
		{http.MethodGet, "/ws/extra"},
	}

	rejectedHeaders := []struct {
		name   string
		host   string
		origin string
	}{
		{"dns rebinding matching origin", "evil.example:8080", "http://evil.example:8080"},
		{"dns rebinding originless", "evil.example:8080", ""},
		{"cross-origin on loopback", "127.0.0.1:8080", "http://evil.example"},
	}

	for _, cfg := range configsToCheck {
		var nextHits atomic.Int32
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextHits.Add(1)
			w.WriteHeader(http.StatusTeapot)
		})
		handler := cfg.mw(next)

		for _, r := range routes {
			for _, hdr := range rejectedHeaders {
				before := nextHits.Load()
				rec := httptest.NewRecorder()
				reqCtx, reqCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				req := httptest.NewRequest(r.method, "http://127.0.0.1:8080"+r.path, nil).WithContext(reqCtx)
				req.Host = hdr.host
				if hdr.origin != "" {
					req.Header.Set("Origin", hdr.origin)
				}
				handler.ServeHTTP(rec, req)
				reqCancel()
				if rec.Code != http.StatusForbidden {
					t.Errorf("[%s] rejected %s %s (%s) = %d, want 403", cfg.name, r.method, r.path, hdr.name, rec.Code)
				}
				if gotHits := nextHits.Load() - before; gotHits != 0 {
					t.Errorf("[%s] rejected %s %s (%s) invoked next %d times, want 0", cfg.name, r.method, r.path, hdr.name, gotHits)
				}
			}
		}

		// Authorized loopback callers preserve existing fallback/dispatch semantics.
		for _, authProbe := range []struct {
			method     string
			path       string
			wantStatus int
			wantNext   int32
		}{
			{http.MethodGet, "/control/extra", http.StatusTeapot, 1},
			{http.MethodPost, control.CommandFrontDoorPath, http.StatusTeapot, 1},
			{http.MethodGet, "/cop/extra", func() int {
				if cfg.hasCOP {
					return http.StatusNotFound
				}
				return http.StatusTeapot
			}(), func() int32 {
				if cfg.hasCOP {
					return 0
				}
				return 1
			}()},
			{http.MethodGet, copmcp.CopilotStatusPath, func() int {
				if cfg.hasCOP {
					return http.StatusOK
				}
				return http.StatusTeapot
			}(), func() int32 {
				if cfg.hasCOP {
					return 0
				}
				return 1
			}()},
			{http.MethodGet, telemetryWSFrontDoorPath, func() int {
				if cfg.hasWS {
					return http.StatusOK
				}
				return http.StatusTeapot
			}(), func() int32 {
				if cfg.hasWS {
					return 0
				}
				return 1
			}()},
			{http.MethodGet, "/ws/extra", http.StatusTeapot, 1},
		} {
			before := nextHits.Load()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(authProbe.method, "http://127.0.0.1:8080"+authProbe.path, nil)
			req.Header.Set("Origin", "http://127.0.0.1:8080")
			handler.ServeHTTP(rec, req)
			if rec.Code != authProbe.wantStatus || nextHits.Load()-before != authProbe.wantNext {
				t.Errorf("[%s] authorized %s %s = (status %d, nextHits %d), want (%d, %d)",
					cfg.name, authProbe.method, authProbe.path, rec.Code, nextHits.Load()-before, authProbe.wantStatus, authProbe.wantNext)
			}
		}
	}
}

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func TestOfflineAndMiddlewareWebSocketHostValidation(t *testing.T) {
	// 1. Middleware constructor rejects configured endpoints with empty hostname or invalid hostnames
	// while allowing omitted optional proxies.
	if _, err := NewUIMiddleware("", func() bool { return true }, WebSocketProxyRoutes{}); err != nil {
		t.Fatalf("NewUIMiddleware(omitted proxies) unexpected error: %v", err)
	}
	const syntheticSecret = "s3cr3t_fixture_ws_106"
	for _, bad := range []struct {
		name      string
		routes    WebSocketProxyRoutes
		wantIdent string
	}{
		{"empty hostname telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://:8081/ws?tok=" + syntheticSecret}, "telemetry_ws"},
		{"empty hostname graph ws", WebSocketProxyRoutes{GraphWS: "ws://:8082/ws?tok=" + syntheticSecret}, "graph_ws"},
		{"userinfo telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://op:" + syntheticSecret + "@127.0.0.1:8081/ws"}, "telemetry_ws"},
		{"userinfo graph ws", WebSocketProxyRoutes{GraphWS: "ws://op:" + syntheticSecret + "@127.0.0.1:8082/ws"}, "graph_ws"},
		{"malformed url telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://op:" + syntheticSecret + "@[::1:8081/ws"}, "telemetry_ws"},
		{"malformed url graph ws", WebSocketProxyRoutes{GraphWS: "ws://op:" + syntheticSecret + "@[::1:8082/ws"}, "graph_ws"},
		{"unsupported scheme with secret telemetry ws", WebSocketProxyRoutes{TelemetryWS: syntheticSecret + "://127.0.0.1:8081/ws"}, "telemetry_ws"},
		{"unsupported scheme with secret graph ws", WebSocketProxyRoutes{GraphWS: syntheticSecret + "://127.0.0.1:8082/ws"}, "graph_ws"},
		{"invalid label with secret telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://" + syntheticSecret + "_bad.local:8081/ws"}, "telemetry_ws"},
		{"invalid label with secret graph ws", WebSocketProxyRoutes{GraphWS: "ws://-" + syntheticSecret + ".local:8082/ws"}, "graph_ws"},
		{"hex wildcard telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://0x0:8081/ws"}, "telemetry_ws"},
		{"hex loopback graph ws", WebSocketProxyRoutes{GraphWS: "ws://0x7f000001:8082/ws"}, "graph_ws"},
		{"trailing dot telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://localhost.:8081/ws"}, "telemetry_ws"},
		{"trailing dot graph ws", WebSocketProxyRoutes{GraphWS: "ws://localhost.:8082/ws"}, "graph_ws"},
		{"wildcard telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://0.0.0.0:8081/ws"}, "telemetry_ws"},
		{"wildcard graph ws", WebSocketProxyRoutes{GraphWS: "ws://[::]:8082/ws"}, "graph_ws"},
		{"ipv4-mapped telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://[::ffff:127.0.0.1]:8081/ws"}, "telemetry_ws"},
	} {
		_, err := NewUIMiddleware("", func() bool { return true }, bad.routes)
		if err == nil {
			t.Errorf("NewUIMiddleware(%s) = nil, want fail-closed error", bad.name)
			continue
		}
		if !strings.Contains(err.Error(), bad.wantIdent) {
			t.Errorf("NewUIMiddleware(%s) error %q missing identifier %q", bad.name, err.Error(), bad.wantIdent)
		}
		if strings.Contains(err.Error(), syntheticSecret) {
			t.Errorf("NewUIMiddleware(%s) error disclosed synthetic credential: %q", bad.name, err.Error())
		}
	}
	if _, err := NewUIMiddleware("", func() bool { return true }, WebSocketProxyRoutes{
		TelemetryWS: "ws://0x1.boxbotix.local:8081/ws",
		GraphWS:     "ws://0xdeadbeef.lan:8082/ws",
	}); err != nil {
		t.Fatalf("NewUIMiddleware(valid hex-labeled DNS WS hosts) unexpected error: %v", err)
	}

	// 2. Offline PrepareConfig/ResolveEndpoints validates resolved WS hostnames for bind overrides
	// and file configs (both telemetry-websocket and graph-websocket), while preserving wildcard mapping
	// and never disclosing raw rejected host values or embedded credentials.
	for _, badHost := range []string{
		"localhost.",
		"0x0",
		"0x7f000001",
		"gcs.local:80",
		"::ffff:127.0.0.1",
		"fe80::1%en0",
		"ws://op:" + syntheticSecret + "@127.0.0.1:8081/ws",
		syntheticSecret + "_bad.local",
	} {
		_, err := PrepareConfig("", PortOverrides{BindHost: badHost, MAVLinkUDPPort: -1}, "dev")
		if err == nil {
			t.Errorf("PrepareConfig(BindHost=%q) = nil, want offline validation error", badHost)
			continue
		}
		if strings.Contains(err.Error(), syntheticSecret) {
			t.Errorf("PrepareConfig(BindHost) disclosed synthetic credential: %q", err.Error())
		}
	}

	writeFlowWithWSHost := func(componentName, hostVal string) string {
		t.Helper()
		var doc map[string]any
		if err := json.Unmarshal(configs.DefaultFlowJSON, &doc); err != nil {
			t.Fatalf("unmarshal default flow: %v", err)
		}
		comps := doc["components"].(map[string]any)
		comp := comps[componentName].(map[string]any)
		cfg := comp["config"].(map[string]any)
		ports := cfg["ports"].(map[string]any)
		outputs := ports["outputs"].([]any)
		out := outputs[0].(map[string]any)
		outCfg := out["config"].(map[string]any)
		outCfg["host"] = hostVal
		encoded, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal mutated flow: %v", err)
		}
		p := filepath.Join(t.TempDir(), componentName+".json")
		if err := os.WriteFile(p, encoded, 0o600); err != nil {
			t.Fatalf("write flow: %v", err)
		}
		return p
	}

	for _, compName := range []string{TelemetryWSComponent, GraphWSComponent} {
		for _, badHost := range []string{"localhost.", "0x0", "127.0.0.0x1", "gcs.local:80", "ws://op:" + syntheticSecret + "@127.0.0.1:8081/ws"} {
			cfgPath := writeFlowWithWSHost(compName, badHost)
			_, err := PrepareConfig(cfgPath, PortOverrides{MAVLinkUDPPort: -1}, "dev")
			if err == nil {
				t.Errorf("PrepareConfig(file %s host=%q) = nil, want offline validation error", compName, badHost)
				continue
			}
			if !strings.Contains(err.Error(), compName) {
				t.Errorf("PrepareConfig(file %s) error %q missing component name", compName, err.Error())
			}
			if strings.Contains(err.Error(), syntheticSecret) {
				t.Errorf("PrepareConfig(file %s) error disclosed synthetic credential: %q", compName, err.Error())
			}
		}
		// Wildcard binds map to loopback 127.0.0.1 and valid hex-labeled DNS hostnames succeed.
		for _, wildcard := range []string{"", "0.0.0.0", "::"} {
			cfgPath := writeFlowWithWSHost(compName, wildcard)
			prep, err := PrepareConfig(cfgPath, PortOverrides{MAVLinkUDPPort: -1}, "dev")
			if err != nil {
				t.Errorf("PrepareConfig(file %s wildcard=%q) unexpected error: %v", compName, wildcard, err)
				continue
			}
			ep, epErr := ResolveEndpoints(prep.Effective)
			if epErr != nil {
				t.Errorf("ResolveEndpoints(file %s wildcard=%q): %v", compName, wildcard, epErr)
				continue
			}
			gotURL := ep.TelemetryWS
			if compName == GraphWSComponent {
				gotURL = ep.GraphWS
			}
			if !strings.HasPrefix(gotURL, "ws://127.0.0.1:") {
				t.Errorf("ResolveEndpoints(%s wildcard=%q) = %q, want ws://127.0.0.1:...", compName, wildcard, gotURL)
			}
		}
		hexDNSPath := writeFlowWithWSHost(compName, "0x1.boxbotix.local")
		if _, err := PrepareConfig(hexDNSPath, PortOverrides{MAVLinkUDPPort: -1}, "dev"); err != nil {
			t.Errorf("PrepareConfig(file %s valid hex-label host) unexpected error: %v", compName, err)
		}
	}
}

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func TestSameOriginHostAllowlistDecisionMatrix(t *testing.T) {
	wsUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("UPSTREAM-OK"))
	}))
	t.Cleanup(wsUpstream.Close)
	wsURL := strings.Replace(wsUpstream.URL, "http://", "ws://", 1) + "/ws"

	copSrv, err := copmcp.NewServer(copmcp.Options{Org: "boxbotix", Platform: "bbops"})
	if err != nil {
		t.Fatalf("copmcp.NewServer: %v", err)
	}

	// Default loopback-only middleware covering /control/*, all /cop/*, and front-door /ws/*.
	defaultMW, err := NewUIMiddleware("", func() bool { return true }, WebSocketProxyRoutes{
		TelemetryWS: wsURL,
		GraphWS:     wsURL,
		COPMCP:      copSrv,
	})
	if err != nil {
		t.Fatalf("NewUIMiddleware(default): %v", err)
	}
	sentinelNext := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	defaultHandler := defaultMW(sentinelNext)

	coveredRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, control.CommandFrontDoorPath},
		{http.MethodPost, control.TeleopFrontDoorPath},
		{http.MethodGet, "/control/extra"},
		{http.MethodPost, copmcp.MCPFrontDoorPath},
		{http.MethodGet, copmcp.DirectorEventsPath},
		{http.MethodPost, copmcp.AnnotationsFrontDoorPath},
		{http.MethodDelete, copmcp.AnnotationsPrefixPath + "ann-1"},
		{http.MethodGet, copmcp.CopilotStatusPath},
		{http.MethodPost, copmcp.CopilotSessionPath},
		{http.MethodPost, copmcp.CopilotTurnPath},
		{http.MethodGet, telemetryWSFrontDoorPath},
		{http.MethodGet, graphWSFrontDoorPath},
		{http.MethodGet, "/ws/reserved"},
	}

	// Every DNS-rebinding, wildcard, mapped, trailing-dot, hex-IPv4, malformed, or cross-origin request returns 403 on every covered route.
	deniedCases := []struct {
		name    string
		host    string
		origins []string
		useTLS  bool
	}{
		{"dns rebinding matching host and origin", "evil.example:8080", []string{"http://evil.example:8080"}, false},
		{"dns rebinding originless GET/SSE", "evil.example:8080", nil, false},
		{"unlisted custom host matching origin", "gcs.boxbotix.local", []string{"http://GCS.BOXBOTIX.LOCAL:80"}, false},
		{"unlisted custom host originless", "gcs.boxbotix.local", nil, false},
		{"default httptest example.com host", "example.com", nil, false},
		{"wildcard ipv4 host", "0.0.0.0:8080", []string{"http://0.0.0.0:8080"}, false},
		{"wildcard ipv6 host", "[::]:8080", []string{"http://[::]:8080"}, false},
		{"ipv4-mapped loopback host", "[::ffff:127.0.0.1]:8080", []string{"http://[::ffff:127.0.0.1]:8080"}, false},
		{"zoned ipv6 host", "[::1%25lo0]:8080", nil, false},
		{"trailing dot localhost", "localhost.:8080", []string{"http://localhost.:8080"}, false},
		{"octal ipv4 host", "0177.0.0.1:8080", nil, false},
		{"short ipv4 host", "127.1:8080", nil, false},
		{"decimal ipv4 host", "2130706433:8080", nil, false},
		{"hex wildcard 0x0 host", "0x0:8080", []string{"http://0x0:8080"}, false},
		{"hex loopback 0x7f000001 host", "0x7f000001:8080", []string{"http://0x7f000001:8080"}, false},
		{"hex dotted 127.0.0.0x1 host", "127.0.0.0x1:8080", []string{"http://127.0.0.0x1:8080"}, false},
		{"bracketed ipv4 host", "[127.0.0.1]:8080", nil, false},
		{"unbracketed ipv6 host", "::1", nil, false},
		{"empty host", "", nil, false},
		{"leading zero port", "127.0.0.1:080", nil, false},
		{"port zero", "127.0.0.1:0", nil, false},
		{"port overflow", "127.0.0.1:65536", nil, false},
		{"empty port after colon", "127.0.0.1:", nil, false},
		{"cross-origin foreign origin on loopback", "127.0.0.1:8080", []string{"http://evil.example"}, false},
		{"cross-origin localhost vs 127.0.0.1", "127.0.0.1:8080", []string{"http://localhost:8080"}, false},
		{"cross-port on loopback", "127.0.0.1:8080", []string{"http://127.0.0.1:5173"}, false},
		{"scheme mismatch https origin on http", "127.0.0.1:8080", []string{"https://127.0.0.1:8080"}, false},
		{"scheme mismatch http origin on https", "127.0.0.1:8443", []string{"http://127.0.0.1:8443"}, true},
		{"multiple origins", "127.0.0.1:8080", []string{"http://127.0.0.1:8080", "http://evil.example"}, false},
		{"null origin", "127.0.0.1:8080", []string{"null"}, false},
		{"empty origin header", "127.0.0.1:8080", []string{""}, false},
		{"origin with trailing slash", "127.0.0.1:8080", []string{"http://127.0.0.1:8080/"}, false},
		{"origin with query marker", "127.0.0.1:8080", []string{"http://127.0.0.1:8080?"}, false},
		{"origin with fragment marker", "127.0.0.1:8080", []string{"http://127.0.0.1:8080#"}, false},
		{"origin with userinfo", "127.0.0.1:8080", []string{"http://user@127.0.0.1:8080"}, false},
	}

	for _, route := range coveredRoutes {
		for _, tc := range deniedCases {
			rec := httptest.NewRecorder()
			reqCtx, reqCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			req := httptest.NewRequest(route.method, "http://127.0.0.1:8080"+route.path, nil).WithContext(reqCtx)
			req.Host = tc.host
			for _, o := range tc.origins {
				req.Header.Add("Origin", o)
			}
			if tc.useTLS {
				req.TLS = &tls.ConnectionState{}
			}
			defaultHandler.ServeHTTP(rec, req)
			reqCancel()
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s [%s] Host=%q Origin=%v -> status %d, want 403",
					route.method, route.path, tc.name, tc.host, tc.origins, rec.Code)
			}
		}
	}

	// Valid loopback requests pass the guard across /control/*, /cop/copilot/status, and /ws/telemetry.
	loopbackAllowed := []struct {
		name   string
		host   string
		origin string
		useTLS bool
	}{
		{"ipv4 loopback with matching origin", "127.0.0.1:8080", "http://127.0.0.1:8080", false},
		{"ipv4 loopback originless", "127.0.0.1:8080", "", false},
		{"127.0.0.2 loopback", "127.0.0.2:3000", "http://127.0.0.2:3000", false},
		{"localhost case-insensitive default :80", "LOCALHOST", "http://localhost:80", false},
		{"ipv6 loopback bracketed", "[::1]:8080", "http://[::1]:8080", false},
		{"ipv6 loopback expanded canonicalized", "[0:0:0:0:0:0:0:1]:8080", "http://[::1]:8080", false},
		{"ipv4 loopback https default :443", "127.0.0.1", "https://127.0.0.1:443", true},
	}
	for _, tc := range loopbackAllowed {
		for _, probe := range []struct {
			method     string
			path       string
			wantStatus int
		}{
			{http.MethodPost, control.CommandFrontDoorPath, http.StatusTeapot},
			{http.MethodGet, copmcp.CopilotStatusPath, http.StatusOK},
			{http.MethodGet, telemetryWSFrontDoorPath, http.StatusOK},
		} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(probe.method, "http://127.0.0.1:8080"+probe.path, nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.useTLS {
				req.TLS = &tls.ConnectionState{}
			}
			defaultHandler.ServeHTTP(rec, req)
			if rec.Code != probe.wantStatus {
				t.Errorf("%s %s [%s] -> status %d, want %d", probe.method, probe.path, tc.name, rec.Code, probe.wantStatus)
			}
		}
	}

	// Derived hosts from TelemetryWS/GraphWS and explicit AllowedHosts pass while unlisted hosts still fail.
	extendedMW, err := NewUIMiddleware("", func() bool { return true }, WebSocketProxyRoutes{
		TelemetryWS:  "ws://192.168.10.5:8081/ws",
		GraphWS:      "ws://gcs-graph.lan:8082/ws",
		AllowedHosts: []string{"gcs.boxbotix.local", "0x1.boxbotix.local", "fd00::1"},
		COPMCP:       copSrv,
	})
	if err != nil {
		t.Fatalf("NewUIMiddleware(extended): %v", err)
	}
	extendedHandler := extendedMW(sentinelNext)

	for _, tc := range []struct {
		name       string
		host       string
		origin     string
		useTLS     bool
		wantStatus int
	}{
		{"derived TelemetryWS LAN IP", "192.168.10.5:8080", "http://192.168.10.5:8080", false, http.StatusOK},
		{"derived GraphWS LAN hostname", "GCS-GRAPH.LAN:8080", "http://gcs-graph.lan:8080", false, http.StatusOK},
		{"explicit AllowedHosts hostname with HTTP :80 normalization", "gcs.boxbotix.local", "http://GCS.BOXBOTIX.LOCAL:80", false, http.StatusOK},
		{"explicit AllowedHosts hex-labeled DNS host", "0x1.boxbotix.local", "http://0X1.BOXBOTIX.LOCAL:80", false, http.StatusOK},
		{"explicit AllowedHosts hostname with HTTPS :443 normalization", "gcs.boxbotix.local", "https://GCS.BOXBOTIX.LOCAL:443", true, http.StatusOK},
		{"explicit AllowedHosts IPv6 uppercase", "[FD00::1]:8080", "http://[fd00::1]:8080", false, http.StatusOK},
		{"unlisted attacker domain still rejected", "evil.example:8080", "http://evil.example:8080", false, http.StatusForbidden},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+copmcp.CopilotStatusPath, nil)
		req.Host = tc.host
		req.Header.Set("Origin", tc.origin)
		if tc.useTLS {
			req.TLS = &tls.ConnectionState{}
		}
		extendedHandler.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Errorf("extended [%s] -> status %d, want %d", tc.name, rec.Code, tc.wantStatus)
		}
	}
}

// independentExtractHostPort is a test-local reference parser independent of
// production parseRequestHostHeader/normalizeAllowedHost, used by the fuzz
// oracle to cross-check admitted requests.
func independentExtractHostPort(raw, defaultPort string) (host, port string, ok bool) {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n/?#@*,%") {
		return "", "", false
	}
	u, err := url.Parse("http://" + raw)
	if err != nil || u.Host != raw || u.User != nil || u.Path != "" {
		return "", "", false
	}
	h := strings.ToLower(u.Hostname())
	if h == "" {
		return "", "", false
	}
	if addr, addrErr := netip.ParseAddr(h); addrErr == nil {
		h = addr.String()
	}
	p := u.Port()
	if p == "" {
		p = defaultPort
	}
	return h, p, true
}

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func FuzzSameOriginHostAllowlist(f *testing.F) {
	f.Add("127.0.0.1:8080", "http://127.0.0.1:8080", "", uint16(8080), uint8(1), false)
	f.Add("evil.example:8080", "http://evil.example:8080", "", uint16(80), uint8(2), false)
	f.Add("evil.example:8080", "", "", uint16(443), uint8(3), true)
	f.Add("gcs.boxbotix.local", "http://GCS.BOXBOTIX.LOCAL:80", "gcs.boxbotix.local", uint16(80), uint8(4), false)
	f.Add("gcs.boxbotix.local", "http://GCS.BOXBOTIX.LOCAL:80", "gcs.boxbotix.local:80", uint16(8080), uint8(5), false)
	f.Add("[::1]:8080", "http://[::1]:8080", "", uint16(3000), uint8(6), false)
	f.Add("[::ffff:127.0.0.1]:8080", "http://[::ffff:127.0.0.1]:8080", "", uint16(8080), uint8(7), false)
	f.Add("0.0.0.0:8080", "http://0.0.0.0:8080", "0.0.0.0", uint16(8080), uint8(8), false)
	f.Add("0x0:8080", "http://0x0:8080", "0x0", uint16(8080), uint8(9), false)
	f.Add("localhost.", "http://localhost.", "", uint16(8080), uint8(10), false)
	f.Add("[fd00::1]:443", "https://[FD00::1]", "fd00::1", uint16(443), uint8(11), true)

	f.Fuzz(func(t *testing.T, rawHost, rawOrigin, rawAllowed string, portSeed uint16, labelSeed uint8, useTLS bool) {
		scheme := "http"
		defaultPort := "80"
		otherScheme := "https"
		if useTLS {
			scheme = "https"
			defaultPort = "443"
			otherScheme = "http"
		}
		port := 1 + int(portSeed)%65535
		portStr := strconv.Itoa(port)
		otherPortStr := strconv.Itoa(1 + (port % 65535))

		// Part A: Independent two-sided property over generated known-allowed vs known-unlisted hosts.
		// Proves both allow (catches deny-all regressions) and deny (catches allow-all/DNS-rebinding regressions).
		allowedName := fmt.Sprintf("gcs-%02x.boxbotix.local", labelSeed)
		unlistedName := fmt.Sprintf("evil-%02x.example", labelSeed)
		propAllowlist, propErr := newHostAllowlist([]string{allowedName})
		if propErr != nil {
			t.Fatalf("newHostAllowlist(%q) unexpected error: %v", allowedName, propErr)
		}

		makeReq := func(hostHdr, originHdr string) *http.Request {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/control/command", nil)
			req.Host = hostHdr
			if originHdr != "" {
				req.Header.Set("Origin", originHdr)
			}
			if useTLS {
				req.TLS = &tls.ConnectionState{}
			}
			return req
		}

		// Known-allowed positive assertions (explicit allowlisted host + loopback, with and without Origin).
		if !propAllowlist.allowsSameOriginRequest(makeReq(allowedName+":"+portStr, scheme+"://"+strings.ToUpper(allowedName)+":"+portStr)) {
			t.Fatalf("denied allowlisted host %s:%s with matching origin", allowedName, portStr)
		}
		if !propAllowlist.allowsSameOriginRequest(makeReq(allowedName, scheme+"://"+strings.ToUpper(allowedName)+":"+defaultPort)) {
			t.Fatalf("denied allowlisted host %s with explicit default port :%s origin", allowedName, defaultPort)
		}
		if !propAllowlist.allowsSameOriginRequest(makeReq(allowedName+":"+portStr, "")) {
			t.Fatalf("denied originless request for allowlisted host %s:%s", allowedName, portStr)
		}
		if !propAllowlist.allowsSameOriginRequest(makeReq("127.0.0.1:"+portStr, scheme+"://127.0.0.1:"+portStr)) {
			t.Fatalf("denied loopback 127.0.0.1:%s with matching origin", portStr)
		}
		if !propAllowlist.allowsSameOriginRequest(makeReq("[::1]:"+portStr, scheme+"://[::1]:"+portStr)) {
			t.Fatalf("denied loopback [::1]:%s with matching origin", portStr)
		}

		// Known-unlisted & mismatch negative assertions.
		if propAllowlist.allowsSameOriginRequest(makeReq(unlistedName+":"+portStr, scheme+"://"+unlistedName+":"+portStr)) {
			t.Fatalf("admitted unlisted DNS-rebinding host %s:%s with matching origin", unlistedName, portStr)
		}
		if propAllowlist.allowsSameOriginRequest(makeReq(unlistedName+":"+portStr, "")) {
			t.Fatalf("admitted originless unlisted DNS-rebinding host %s:%s", unlistedName, portStr)
		}
		if propAllowlist.allowsSameOriginRequest(makeReq(allowedName+":"+portStr, scheme+"://"+allowedName+":"+otherPortStr)) {
			t.Fatalf("admitted cross-port origin on %s (%s vs %s)", allowedName, portStr, otherPortStr)
		}
		if propAllowlist.allowsSameOriginRequest(makeReq(allowedName+":"+portStr, otherScheme+"://"+allowedName+":"+portStr)) {
			t.Fatalf("admitted scheme-mismatched origin on %s", allowedName)
		}

		// Part B: Arbitrary fuzzed inputs checked against independent post-condition invariants.
		var explicit []string
		if rawAllowed != "" {
			explicit = []string{rawAllowed}
		}
		allowlist, err := newHostAllowlist(explicit)
		if err != nil {
			if valErr := ValidateAllowedHosts(explicit); valErr == nil {
				t.Fatalf("newHostAllowlist(%q) failed (%v) but ValidateAllowedHosts succeeded", rawAllowed, err)
			}
			return
		}
		if valErr := ValidateAllowedHosts(explicit); valErr != nil {
			t.Fatalf("newHostAllowlist(%q) succeeded but ValidateAllowedHosts failed: %v", rawAllowed, valErr)
		}

		req := makeReq(rawHost, rawOrigin)
		if !allowlist.allowsSameOriginRequest(req) {
			return
		}

		// Independent oracle: verify host syntax, membership in loopback ∪ {rawAllowed}, and Origin match.
		reqHost, reqPort, ok := independentExtractHostPort(rawHost, defaultPort)
		if !ok {
			t.Fatalf("admitted unparseable Host %q", rawHost)
		}
		if strings.HasSuffix(reqHost, ".") || strings.Contains(reqHost, "%") || reqHost == "0.0.0.0" || reqHost == "::" {
			t.Fatalf("admitted forbidden host %q from Host %q", reqHost, rawHost)
		}
		parts := strings.Split(reqHost, ".")
		last := parts[len(parts)-1]
		if addr, addrErr := netip.ParseAddr(reqHost); addrErr == nil {
			if addr.Is4In6() || addr.IsUnspecified() || addr.Zone() != "" {
				t.Fatalf("admitted forbidden IP %q from Host %q", reqHost, rawHost)
			}
		} else if strings.HasPrefix(last, "0x") {
			allHex := true
			for i := 2; i < len(last); i++ {
				c := last[i]
				if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
					allHex = false
					break
				}
			}
			if allHex {
				t.Fatalf("admitted hex numeric IPv4 host %q from Host %q", reqHost, rawHost)
			}
		}

		isAllowedByOracle := reqHost == "localhost"
		if addr, addrErr := netip.ParseAddr(reqHost); addrErr == nil && !addr.Is4In6() && addr.Zone() == "" && addr.IsLoopback() {
			isAllowedByOracle = true
		}
		if rawAllowed != "" {
			allowedLower := strings.ToLower(rawAllowed)
			if addr, addrErr := netip.ParseAddr(rawAllowed); addrErr == nil {
				allowedLower = addr.String()
			}
			if reqHost == allowedLower {
				isAllowedByOracle = true
			}
		}
		if !isAllowedByOracle {
			t.Fatalf("admitted host %q not in loopback or explicit allowlist %q", reqHost, rawAllowed)
		}

		if rawOrigin != "" {
			u, uErr := url.Parse(strings.TrimSpace(rawOrigin))
			if uErr != nil || !strings.EqualFold(u.Scheme, scheme) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				t.Fatalf("admitted invalid Origin %q for Host %q (useTLS=%v)", rawOrigin, rawHost, useTLS)
			}
			origHost, origPort, origOK := independentExtractHostPort(u.Host, defaultPort)
			if !origOK || origHost != reqHost || origPort != reqPort {
				t.Fatalf("admitted mismatched Origin %q (%q:%q) vs Host %q (%q:%q)", rawOrigin, origHost, origPort, rawHost, reqHost, reqPort)
			}
		}
	})
}

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func TestHostLiveDNSRebindingIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	// 1. Default zero-flag host blocks DNS rebinding across /control/*, /cop/*, and /ws/* (with and without Origin)
	// and rejects unlisted custom hostname gcs.boxbotix.local.
	defaultRT, err := StartEphemeral(ctx, Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "test-106-default",
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral(default): %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = defaultRT.Stop(stopCtx)
	}()
	if err := defaultRT.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady(default): %v", err)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	defaultBase := defaultRT.Endpoints().HTTPBaseURL

	sendWithHost := func(base, method, route, hostHeader, originHeader string) int {
		t.Helper()
		var body *strings.Reader
		if method == http.MethodPost {
			body = strings.NewReader(`{}`)
		} else {
			body = strings.NewReader("")
		}
		req, reqErr := http.NewRequestWithContext(ctx, method, base+route, body)
		if reqErr != nil {
			t.Fatalf("NewRequest(%s %s): %v", method, route, reqErr)
		}
		req.Host = hostHeader
		if originHeader != "" {
			req.Header.Set("Origin", originHeader)
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			t.Fatalf("Do(%s %s Host=%q Origin=%q): %v", method, route, hostHeader, originHeader, doErr)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	liveRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/control"},
		{http.MethodPost, control.CommandFrontDoorPath},
		{http.MethodPost, control.TeleopFrontDoorPath},
		{http.MethodPost, control.MissionUploadFrontDoorPath},
		{http.MethodPost, control.MissionDownloadFrontDoorPath},
		{http.MethodPost, control.MissionClearFrontDoorPath},
		{http.MethodGet, "/control/extra"},
		{http.MethodGet, "/cop"},
		{http.MethodPost, copmcp.MCPFrontDoorPath},
		{http.MethodGet, copmcp.DirectorEventsPath},
		{http.MethodPost, copmcp.AnnotationsFrontDoorPath},
		{http.MethodDelete, copmcp.AnnotationsPrefixPath + "ann-1"},
		{http.MethodGet, copmcp.CopilotStatusPath},
		{http.MethodPost, copmcp.CopilotSessionPath},
		{http.MethodPost, copmcp.CopilotTurnPath},
		{http.MethodGet, "/cop/extra"},
		{http.MethodGet, "/ws"},
		{http.MethodGet, telemetryWSFrontDoorPath},
		{http.MethodGet, graphWSFrontDoorPath},
		{http.MethodGet, "/ws/extra"},
	}

	for _, r := range liveRoutes {
		if got := sendWithHost(defaultBase, r.method, r.path, "evil.example:8080", "http://evil.example:8080"); got != http.StatusForbidden {
			t.Errorf("default host DNS-rebinding (matching Origin) %s %s = %d, want 403", r.method, r.path, got)
		}
		if got := sendWithHost(defaultBase, r.method, r.path, "evil.example:8080", ""); got != http.StatusForbidden {
			t.Errorf("default host DNS-rebinding (no Origin) %s %s = %d, want 403", r.method, r.path, got)
		}
		if got := sendWithHost(defaultBase, r.method, r.path, "gcs.boxbotix.local", "http://GCS.BOXBOTIX.LOCAL:80"); got != http.StatusForbidden {
			t.Errorf("default host unlisted gcs.boxbotix.local %s %s = %d, want 403", r.method, r.path, got)
		}
	}

	// 2. Host booted with AllowedHosts=["gcs.boxbotix.local"] admits gcs.boxbotix.local + Origin http://GCS.BOXBOTIX.LOCAL:80
	// while still rejecting evil.example.
	allowedRT, err := StartEphemeral(ctx, Options{
		DataDir:      t.TempDir(),
		UIDir:        t.TempDir(),
		AllowedHosts: []string{"gcs.boxbotix.local"},
		Version:      "test-106-allowed",
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral(allowed): %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = allowedRT.Stop(stopCtx)
	}()
	if err := allowedRT.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady(allowed): %v", err)
	}

	allowedBase := allowedRT.Endpoints().HTTPBaseURL
	if got := sendWithHost(allowedBase, http.MethodGet, copmcp.CopilotStatusPath, "gcs.boxbotix.local", "http://GCS.BOXBOTIX.LOCAL:80"); got != http.StatusOK {
		t.Fatalf("allowed host GET /cop/copilot/status (gcs.boxbotix.local + :80 Origin) = %d, want 200", got)
	}
	if got := sendWithHost(allowedBase, http.MethodGet, copmcp.CopilotStatusPath, "evil.example:8080", "http://evil.example:8080"); got != http.StatusForbidden {
		t.Fatalf("allowed host GET /cop/copilot/status (evil.example) = %d, want 403", got)
	}

	// 3. Invalid AllowedHosts or invalid BindHost fails host.Start before creating JetStream state or binding listeners.
	for _, badOpts := range []struct {
		name string
		opts Options
	}{
		{"port-bearing AllowedHosts", Options{AllowedHosts: []string{"gcs.boxbotix.local:80"}}},
		{"hex wildcard AllowedHosts", Options{AllowedHosts: []string{"0x0"}}},
		{"trailing-dot BindHost", Options{Overrides: PortOverrides{BindHost: "localhost.", MAVLinkUDPPort: -1}}},
		{"hex wildcard BindHost", Options{Overrides: PortOverrides{BindHost: "0x0", MAVLinkUDPPort: -1}}},
	} {
		dataDir := filepath.Join(t.TempDir(), "jetstream-untouched")
		badOpts.opts.DataDir = dataDir
		badOpts.opts.UIDir = t.TempDir()
		if _, badErr := Start(ctx, badOpts.opts); badErr == nil {
			t.Errorf("Start(%s) succeeded, want fail-closed error", badOpts.name)
		}
		if _, statErr := os.Stat(dataDir); !os.IsNotExist(statErr) {
			t.Errorf("Start(%s) created data dir %q before failing validation", badOpts.name, dataDir)
		}
	}
}
