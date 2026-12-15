// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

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
		{"crlf injection", "gcs.local\r\nX-Test: 1"},
		{"label over 63 chars", strings.Repeat("a", 64) + ".local"},
		{"host over 253 chars", strings.Repeat("a.", 127) + "local"},
	}
	for _, tc := range invalid {
		if err := ValidateAllowedHosts([]string{tc.host}); err == nil {
			t.Errorf("ValidateAllowedHosts(%s=%q) = nil, want error", tc.name, tc.host)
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

	// Invalid explicit or derived WS hosts fail NewUIMiddleware construction closed.
	for _, bad := range []struct {
		name   string
		routes WebSocketProxyRoutes
	}{
		{"port-bearing allowed host", WebSocketProxyRoutes{AllowedHosts: []string{"gcs.boxbotix.local:80"}}},
		{"wildcard allowed host", WebSocketProxyRoutes{AllowedHosts: []string{"0.0.0.0"}}},
		{"derived wildcard telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://0.0.0.0:8081/ws"}},
		{"derived wildcard graph ws", WebSocketProxyRoutes{GraphWS: "ws://[::]:8082/ws"}},
		{"derived ipv4-mapped telemetry ws", WebSocketProxyRoutes{TelemetryWS: "ws://[::ffff:127.0.0.1]:8081/ws"}},
		{"derived trailing-dot graph ws", WebSocketProxyRoutes{GraphWS: "ws://gcs.local.:8082/ws"}},
	} {
		if _, mwErr := NewUIMiddleware("", func() bool { return true }, bad.routes); mwErr == nil {
			t.Errorf("NewUIMiddleware(%s) = nil error, want fail-closed error", bad.name)
		}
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

	// Every DNS-rebinding, wildcard, mapped, trailing-dot, malformed, or cross-origin request returns 403 on every covered route.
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
		AllowedHosts: []string{"gcs.boxbotix.local", "fd00::1"},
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

// spec: host-runtime / DNS-rebinding Host and Origin allowlist enforcement across control, COP, and WebSocket routes
func FuzzSameOriginHostAllowlist(f *testing.F) {
	f.Add("127.0.0.1:8080", "http://127.0.0.1:8080", "", false)
	f.Add("evil.example:8080", "http://evil.example:8080", "", false)
	f.Add("evil.example:8080", "", "", false)
	f.Add("gcs.boxbotix.local", "http://GCS.BOXBOTIX.LOCAL:80", "gcs.boxbotix.local", false)
	f.Add("gcs.boxbotix.local", "http://GCS.BOXBOTIX.LOCAL:80", "gcs.boxbotix.local:80", false)
	f.Add("[::1]:8080", "http://[::1]:8080", "", false)
	f.Add("[::ffff:127.0.0.1]:8080", "http://[::ffff:127.0.0.1]:8080", "", false)
	f.Add("0.0.0.0:8080", "http://0.0.0.0:8080", "0.0.0.0", false)
	f.Add("localhost.", "http://localhost.", "", false)
	f.Add("[fd00::1]:443", "https://[FD00::1]", "fd00::1", true)

	f.Fuzz(func(t *testing.T, rawHost, rawOrigin, rawAllowed string, useTLS bool) {
		var explicit []string
		if rawAllowed != "" {
			explicit = []string{rawAllowed}
		}
		allowlist, err := newHostAllowlist(explicit)
		if err != nil {
			// Invalid explicit host must also fail ValidateAllowedHosts.
			if valErr := ValidateAllowedHosts(explicit); valErr == nil {
				t.Fatalf("newHostAllowlist(%q) failed (%v) but ValidateAllowedHosts succeeded", rawAllowed, err)
			}
			return
		}
		if valErr := ValidateAllowedHosts(explicit); valErr != nil {
			t.Fatalf("newHostAllowlist(%q) succeeded but ValidateAllowedHosts failed: %v", rawAllowed, valErr)
		}

		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/control/command", nil)
		req.Host = rawHost
		if rawOrigin != "" {
			req.Header.Set("Origin", rawOrigin)
		}
		if useTLS {
			req.TLS = &tls.ConnectionState{}
		}

		if !allowlist.allowsSameOriginRequest(req) {
			return
		}

		// Independent post-condition invariants for every admitted request.
		wantScheme := "http"
		defaultPort := "80"
		if useTLS {
			wantScheme = "https"
			defaultPort = "443"
		}
		reqHost, reqPort, ok := parseRequestHostHeader(rawHost, defaultPort)
		if !ok {
			t.Fatalf("admitted unparseable Host %q", rawHost)
		}
		if strings.HasSuffix(reqHost, ".") || strings.Contains(reqHost, "%") || reqHost == "0.0.0.0" || reqHost == "::" {
			t.Fatalf("admitted forbidden canonical host %q from Host %q", reqHost, rawHost)
		}
		if addr, addrErr := netip.ParseAddr(reqHost); addrErr == nil {
			if addr.Is4In6() || addr.IsUnspecified() || addr.Zone() != "" {
				t.Fatalf("admitted forbidden IP %q from Host %q", reqHost, rawHost)
			}
		}
		if rawOrigin != "" {
			u, uErr := url.Parse(strings.TrimSpace(rawOrigin))
			if uErr != nil || !strings.EqualFold(u.Scheme, wantScheme) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				t.Fatalf("admitted invalid Origin %q for Host %q (useTLS=%v)", rawOrigin, rawHost, useTLS)
			}
			origHost, origPort, origOK := parseRequestHostHeader(u.Host, defaultPort)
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
		{http.MethodPost, control.CommandFrontDoorPath},
		{http.MethodPost, control.TeleopFrontDoorPath},
		{http.MethodPost, copmcp.MCPFrontDoorPath},
		{http.MethodGet, copmcp.DirectorEventsPath},
		{http.MethodPost, copmcp.AnnotationsFrontDoorPath},
		{http.MethodDelete, copmcp.AnnotationsPrefixPath + "ann-1"},
		{http.MethodGet, copmcp.CopilotStatusPath},
		{http.MethodPost, copmcp.CopilotSessionPath},
		{http.MethodPost, copmcp.CopilotTurnPath},
		{http.MethodGet, telemetryWSFrontDoorPath},
		{http.MethodGet, graphWSFrontDoorPath},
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

	// 3. Invalid AllowedHosts fails host.Start before starting NATS or binding listeners.
	if _, badErr := Start(ctx, Options{
		DataDir:      t.TempDir(),
		UIDir:        t.TempDir(),
		AllowedHosts: []string{"gcs.boxbotix.local:80"},
	}); badErr == nil {
		t.Fatal("Start with port-bearing AllowedHosts succeeded, want fail-closed error")
	}
}
