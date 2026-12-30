package host

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/boxbotix/bbops/internal/control"
	"github.com/boxbotix/bbops/internal/copmcp"
	"github.com/c360studio/semengine/service"
)

const (
	telemetryWSFrontDoorPath = "/ws/telemetry"
	graphWSFrontDoorPath     = "/ws/graph"
)

// WebSocketProxyRoutes holds the resolved internal output/websocket URLs to
// expose at same-origin /ws/telemetry and /ws/graph on the HTTP front door,
// plus optional explicitly allowlisted HTTP Host/Origin hostnames, the
// read-only SKG search requester, offline PMTiles/OGC handler, and same-origin
// UXS control and COP director services.
type WebSocketProxyRoutes struct {
	TelemetryWS      string
	GraphWS          string
	AllowedHosts     []string
	GraphSearch      GraphRequester
	Control          *control.Service
	COPMCP           *copmcp.Server
	Video            *resolvedVideoConfig
	TilesDir         string
	OGCSources       []OGCSourceConfig
	AllowLoopbackOGC bool
	ShutdownCtx      context.Context
}

// NewStaticUIMiddleware serves compiled SvelteKit static assets from uiDir on
// unmatched GET/HEAD paths once isReady reports true, while passing all reserved
// SemEngine diagnostic, component, and ADR-115 GraphQL routes straight through.
func NewStaticUIMiddleware(uiDir string, isReady func() bool) service.HTTPMiddleware {
	mw, _ := NewUIMiddleware(uiDir, isReady, WebSocketProxyRoutes{})
	return mw
}

// NewUIMiddleware extends NewStaticUIMiddleware with front-door Host/Origin
// allowlist enforcement and reverse-proxying for middleware-handled /ws/telemetry
// and /ws/graph routes (optional direct-output ui/Caddyfile routes bypass this
// middleware), the read-only SKG POST /graph-gateway/search bridge, and
// same-origin UXS control and COP director routes gated on readiness.
func NewUIMiddleware(uiDir string, isReady func() bool, wsRoutes WebSocketProxyRoutes) (service.HTTPMiddleware, error) {
	telemetryProxy, telemetryHost, err := newSingleEndpointWSProxy("telemetry_ws", wsRoutes.TelemetryWS)
	if err != nil {
		return nil, err
	}
	graphProxy, graphHost, err := newSingleEndpointWSProxy("graph_ws", wsRoutes.GraphWS)
	if err != nil {
		return nil, err
	}
	allowlist, err := newHostAllowlist(wsRoutes.AllowedHosts, telemetryHost, graphHost)
	if err != nil {
		return nil, err
	}
	tilesHandler, err := NewTilesHandler(TilesOptions{
		TilesDir:              wsRoutes.TilesDir,
		OGCSources:            wsRoutes.OGCSources,
		AllowLoopbackUpstream: wsRoutes.AllowLoopbackOGC,
		ShutdownCtx:           wsRoutes.ShutdownCtx,
	})
	if err != nil {
		return nil, err
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isRawTilesRequestPath(r) {
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					w.Header().Set("Allow", "GET, HEAD")
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				if isReady != nil && !isReady() {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("NOT READY"))
					return
				}
				tilesHandler.ServeHTTP(w, r)
				return
			}
			normalizedPath := strings.ToLower(path.Clean("/" + r.URL.Path))
			if normalizedPath == GraphSearchFrontDoorPath {
				if r.Method != http.MethodPost {
					w.Header().Set("Allow", http.MethodPost)
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				if isReady != nil && !isReady() {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("NOT READY"))
					return
				}
				if wsRoutes.GraphSearch == nil {
					next.ServeHTTP(w, r)
					return
				}
				serveGraphSearch(w, r, wsRoutes.GraphSearch, wsRoutes.ShutdownCtx)
				return
			}

			if isReservedControlPath(normalizedPath) {
				if !allowlist.allowsSameOriginRequest(r) {
					http.Error(w, "forbidden control origin", http.StatusForbidden)
					return
				}
				if normalizedPath == control.StatusFrontDoorPath {
					if r.Method != http.MethodGet {
						w.Header().Set("Allow", http.MethodGet)
						http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
						return
					}
					if isReady != nil && !isReady() {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte("NOT READY"))
						return
					}
					if wsRoutes.Control == nil {
						next.ServeHTTP(w, r)
						return
					}
					wsRoutes.Control.ServeStatus(w, r)
					return
				}
				if normalizedPath == control.CommandFrontDoorPath ||
					normalizedPath == control.TeleopFrontDoorPath ||
					normalizedPath == control.MissionUploadFrontDoorPath ||
					normalizedPath == control.MissionDownloadFrontDoorPath ||
					normalizedPath == control.MissionClearFrontDoorPath {
					if r.Method != http.MethodPost {
						w.Header().Set("Allow", http.MethodPost)
						http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
						return
					}
					if isReady != nil && !isReady() {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte("NOT READY"))
						return
					}
					if wsRoutes.Control == nil {
						next.ServeHTTP(w, r)
						return
					}
					switch normalizedPath {
					case control.CommandFrontDoorPath:
						wsRoutes.Control.ServeCommand(w, r, wsRoutes.ShutdownCtx)
					case control.TeleopFrontDoorPath:
						wsRoutes.Control.ServeTeleop(w, r, wsRoutes.ShutdownCtx)
					case control.MissionUploadFrontDoorPath:
						wsRoutes.Control.ServeMissionUpload(w, r, wsRoutes.ShutdownCtx)
					case control.MissionDownloadFrontDoorPath:
						wsRoutes.Control.ServeMissionDownload(w, r, wsRoutes.ShutdownCtx)
					case control.MissionClearFrontDoorPath:
						wsRoutes.Control.ServeMissionClear(w, r, wsRoutes.ShutdownCtx)
					}
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			if isReservedCOPPath(normalizedPath) {
				if !allowlist.allowsSameOriginRequest(r) {
					http.Error(w, "forbidden origin", http.StatusForbidden)
					return
				}
				if wsRoutes.COPMCP == nil {
					next.ServeHTTP(w, r)
					return
				}
				if isReady != nil && !isReady() {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("NOT READY"))
					return
				}
				serveCOPDirectorRoute(w, r, normalizedPath, wsRoutes.COPMCP, wsRoutes.ShutdownCtx)
				return
			}

			if isReservedVideoPath(normalizedPath) {
				if !allowlist.allowsSameOriginRequest(r) {
					http.Error(w, "forbidden video origin", http.StatusForbidden)
					return
				}
				if isReady != nil && !isReady() {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("NOT READY"))
					return
				}
				serveVideoStreamsRoute(w, r, normalizedPath, wsRoutes.Video)
				return
			}

			wsProxy := matchWebSocketProxy(normalizedPath, telemetryProxy, graphProxy)
			if wsProxy != nil || isReservedWebSocketPath(normalizedPath) {
				if !allowlist.allowsSameOriginRequest(r) {
					http.Error(w, "forbidden websocket origin", http.StatusForbidden)
					return
				}
				if r.Method != http.MethodGet {
					http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
					return
				}
				if isReady != nil && !isReady() {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("NOT READY"))
					return
				}
				if wsProxy == nil {
					next.ServeHTTP(w, r)
					return
				}
				if wsRoutes.ShutdownCtx != nil {
					reqCtx, cancel := context.WithCancel(r.Context())
					stopCancel := context.AfterFunc(wsRoutes.ShutdownCtx, cancel)
					defer func() {
						stopCancel()
						cancel()
					}()
					r = r.WithContext(reqCtx)
				}
				wsProxy.ServeHTTP(w, r)
				return
			}

			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			if isReservedBackendPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			if isReady != nil && !isReady() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("NOT READY"))
				return
			}
			if uiDir == "" {
				next.ServeHTTP(w, r)
				return
			}
			dirInfo, err := os.Stat(uiDir)
			if err != nil || !dirInfo.IsDir() {
				next.ServeHTTP(w, r)
				return
			}

			fsys := os.DirFS(uiDir)
			fileServer := http.FileServerFS(fsys)
			cleaned := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
			if cleaned == "" || cleaned == "." {
				if _, err := fs.Stat(fsys, "index.html"); err == nil {
					serveIndexHTML(w, r, fsys)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			if info, err := fs.Stat(fsys, cleaned); err == nil {
				if !info.IsDir() {
					fileServer.ServeHTTP(w, r)
					return
				}
				if _, idxErr := fs.Stat(fsys, path.Join(cleaned, "index.html")); idxErr == nil {
					fileServer.ServeHTTP(w, r)
					return
				}
			}

			// SvelteKit static SPA fallback to index.html for client-side routes.
			if _, err := fs.Stat(fsys, "index.html"); err == nil {
				serveIndexHTML(w, r, fsys)
				return
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}

// ValidateAllowedHosts validates explicit operator-supplied Host/Origin
// allowlist entries offline and before listener bind. Each entry must be a
// single hostname or bare non-wildcard IP literal with no port, scheme, path,
// wildcard, trailing dot, IPv4-mapped IPv6 form, or IPv6 zone ID.
// Diagnostics omit raw rejected values so malformed URLs cannot disclose credentials.
func ValidateAllowedHosts(hosts []string) error {
	for i, raw := range hosts {
		if _, err := normalizeAllowedHost(raw); err != nil {
			return fmt.Errorf("allowed-host[%d]: %w", i, err)
		}
	}
	return nil
}

type hostAllowlist struct {
	hosts map[string]struct{}
}

func newHostAllowlist(explicitHosts []string, derivedHosts ...string) (*hostAllowlist, error) {
	if err := ValidateAllowedHosts(explicitHosts); err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(explicitHosts)+len(derivedHosts))
	for i, raw := range explicitHosts {
		canonical, err := normalizeAllowedHost(raw)
		if err != nil {
			return nil, fmt.Errorf("allowed-host[%d]: %w", i, err)
		}
		allowed[canonical] = struct{}{}
	}
	for _, raw := range derivedHosts {
		if raw == "" {
			continue
		}
		canonical, err := normalizeAllowedHost(raw)
		if err != nil {
			return nil, fmt.Errorf("derived listener host: %w", err)
		}
		allowed[canonical] = struct{}{}
	}
	return &hostAllowlist{hosts: allowed}, nil
}

func (a *hostAllowlist) admitsHost(canonicalHost string) bool {
	if canonicalHost == "" {
		return false
	}
	if canonicalHost == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(canonicalHost); err == nil {
		if !addr.Is4In6() && addr.Zone() == "" && addr.IsLoopback() {
			return true
		}
	}
	_, ok := a.hosts[canonicalHost]
	return ok
}

func (a *hostAllowlist) allowsSameOriginRequest(r *http.Request) bool {
	if a == nil || r == nil {
		return false
	}
	reqScheme := "http"
	defaultPort := "80"
	if r.TLS != nil {
		reqScheme = "https"
		defaultPort = "443"
	}
	reqHost, reqPort, ok := parseRequestHostHeader(r.Host, defaultPort)
	if !ok || !a.admitsHost(reqHost) {
		return false
	}

	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) > 1 {
		return false
	}
	rawOrigin := strings.TrimSpace(origins[0])
	if rawOrigin == "" || strings.ContainsAny(rawOrigin, "?#") {
		return false
	}
	originURL, err := url.Parse(rawOrigin)
	if err != nil || originURL.Host == "" || originURL.User != nil ||
		originURL.Path != "" || originURL.RawPath != "" ||
		originURL.RawQuery != "" || originURL.ForceQuery || originURL.Fragment != "" {
		return false
	}
	if strings.ToLower(originURL.Scheme) != reqScheme {
		return false
	}
	originHost, originPort, ok := parseRequestHostHeader(originURL.Host, defaultPort)
	if !ok {
		return false
	}
	return originHost == reqHost && originPort == reqPort
}

func normalizeAllowedHost(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("must not be empty")
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c <= 0x20 || c >= 0x7f {
			return "", fmt.Errorf("must contain only printable ASCII without whitespace")
		}
		switch c {
		case '/', '\\', '?', '#', '@', '*', ',', '[', ']', '%':
			return "", fmt.Errorf("contains disallowed character")
		}
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		if addr.Zone() != "" {
			return "", fmt.Errorf("IPv6 zone IDs are not allowed")
		}
		if addr.Is4In6() {
			return "", fmt.Errorf("IPv4-mapped IPv6 addresses are not allowed")
		}
		if addr.IsUnspecified() {
			return "", fmt.Errorf("wildcard address is not allowed")
		}
		return addr.String(), nil
	}
	if strings.Contains(raw, ":") {
		return "", fmt.Errorf("must be a bare hostname or IP without a port")
	}
	lower := strings.ToLower(raw)
	if len(lower) > 253 {
		return "", fmt.Errorf("hostname exceeds 253 characters")
	}
	labels := strings.Split(lower, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return "", fmt.Errorf("invalid hostname label")
		}
		if !isASCIIAlnum(label[0]) || !isASCIIAlnum(label[len(label)-1]) {
			return "", fmt.Errorf("hostname label must start and end with alphanumeric character")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !isASCIIAlnum(c) && c != '-' {
				return "", fmt.Errorf("hostname label contains invalid character")
			}
		}
	}
	lastLabel := labels[len(labels)-1]
	if isWHATWGIPv4NumberLabel(lastLabel) {
		return "", fmt.Errorf("hostname top-level label must not be a numeric IPv4 component")
	}
	hasAlpha := false
	for i := 0; i < len(lastLabel); i++ {
		if lastLabel[i] >= 'a' && lastLabel[i] <= 'z' {
			hasAlpha = true
			break
		}
	}
	if !hasAlpha {
		return "", fmt.Errorf("hostname top-level label must contain an ASCII letter")
	}
	return lower, nil
}

// isWHATWGIPv4NumberLabel reports whether a lowercase label matches the WHATWG
// URL Standard "ends in a number" IPv4 component check: all ASCII decimal
// digits ("0".."9") or "0x" followed by zero or more ASCII hex digits.
func isWHATWGIPv4NumberLabel(label string) bool {
	if label == "" {
		return false
	}
	if strings.HasPrefix(label, "0x") {
		for i := 2; i < len(label); i++ {
			c := label[i]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(label); i++ {
		if label[i] < '0' || label[i] > '9' {
			return false
		}
	}
	return true
}

func isASCIIAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func parseRequestHostHeader(rawHost, defaultPort string) (string, string, bool) {
	if rawHost == "" {
		return "", "", false
	}
	for i := 0; i < len(rawHost); i++ {
		c := rawHost[i]
		if c <= 0x20 || c >= 0x7f {
			return "", "", false
		}
		switch c {
		case '/', '\\', '?', '#', '@', '*', ',', '%':
			return "", "", false
		}
	}

	var hostPart, portPart string
	if rawHost[0] == '[' {
		closeIdx := strings.IndexByte(rawHost, ']')
		if closeIdx < 2 {
			return "", "", false
		}
		hostPart = rawHost[1:closeIdx]
		addr, err := netip.ParseAddr(hostPart)
		if err != nil || !addr.Is6() || addr.Is4In6() || addr.Zone() != "" {
			return "", "", false
		}
		rest := rawHost[closeIdx+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") || len(rest) == 1 {
				return "", "", false
			}
			portPart = rest[1:]
		}
	} else {
		if strings.ContainsAny(rawHost, "[]") {
			return "", "", false
		}
		switch strings.Count(rawHost, ":") {
		case 0:
			hostPart = rawHost
		case 1:
			var found bool
			hostPart, portPart, found = strings.Cut(rawHost, ":")
			if !found || hostPart == "" || portPart == "" {
				return "", "", false
			}
		default:
			return "", "", false
		}
	}

	effectivePort := defaultPort
	if portPart != "" {
		p, err := strconv.Atoi(portPart)
		if err != nil || p < 1 || p > 65535 || strconv.Itoa(p) != portPart {
			return "", "", false
		}
		effectivePort = portPart
	}

	canonicalHost, err := normalizeAllowedHost(hostPart)
	if err != nil {
		return "", "", false
	}
	return canonicalHost, effectivePort, true
}

func newSingleEndpointWSProxy(label, rawTarget string) (http.Handler, string, error) {
	trimmed := strings.TrimSpace(rawTarget)
	if trimmed == "" {
		return nil, "", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return nil, "", fmt.Errorf("invalid %s URL: malformed URL", label)
	}
	if parsed.User != nil {
		return nil, "", fmt.Errorf("invalid %s URL: userinfo is not allowed", label)
	}
	if parsed.Host == "" {
		return nil, "", fmt.Errorf("invalid %s URL: missing host", label)
	}
	rawHost := parsed.Hostname()
	if rawHost == "" {
		return nil, "", fmt.Errorf("invalid %s URL: empty hostname", label)
	}
	canonicalHost, err := normalizeAllowedHost(rawHost)
	if err != nil {
		return nil, "", fmt.Errorf("invalid %s host: %w", label, err)
	}
	var scheme string
	switch strings.ToLower(parsed.Scheme) {
	case "ws", "http":
		scheme = "http"
	case "wss", "https":
		scheme = "https"
	default:
		return nil, "", fmt.Errorf("unsupported %s URL scheme (expected ws, wss, http, or https)", label)
	}
	targetPath := parsed.Path
	if targetPath == "" {
		targetPath = "/ws"
	}
	upstreamBase := &url.URL{
		Scheme: scheme,
		Host:   parsed.Host,
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(upstreamBase)
			pr.Out.URL.Path = targetPath
			pr.Out.URL.RawPath = ""
			pr.Out.Host = upstreamBase.Host
			pr.SetXForwarded()
		},
	}
	return proxy, canonicalHost, nil
}

func matchWebSocketProxy(normalizedPath string, telemetryProxy, graphProxy http.Handler) http.Handler {
	switch normalizedPath {
	case telemetryWSFrontDoorPath:
		return telemetryProxy
	case graphWSFrontDoorPath:
		return graphProxy
	default:
		return nil
	}
}

func isReservedControlPath(normalizedPath string) bool {
	return normalizedPath == "/control" || strings.HasPrefix(normalizedPath, "/control/")
}

func isReservedCOPPath(normalizedPath string) bool {
	return normalizedPath == "/cop" || strings.HasPrefix(normalizedPath, "/cop/")
}

func isReservedWebSocketPath(normalizedPath string) bool {
	return normalizedPath == "/ws" || strings.HasPrefix(normalizedPath, "/ws/")
}

func serveIndexHTML(w http.ResponseWriter, r *http.Request, fsys fs.FS) {
	data, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		http.Error(w, "failed to read UI index", http.StatusInternalServerError)
		return
	}
	info, err := fs.Stat(fsys, "index.html")
	if err != nil {
		http.Error(w, "failed to stat UI index", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", info.ModTime(), bytes.NewReader(data))
}

func isReservedBackendPath(urlPath string) bool {
	cleaned := strings.ToLower(path.Clean("/" + urlPath))
	switch cleaned {
	case "/health", "/healthz", "/readyz", "/services", "/openapi.json", "/docs",
		"/components", "/control", "/cop", "/graph", "/graph-gateway", "/message-logger", "/storage-observability", "/tiles", "/video":
		return true
	}
	for _, prefix := range []string{
		"/services/",
		"/docs/",
		"/components/",
		"/control/",
		"/cop/",
		"/graph/",
		"/graph-gateway/",
		"/message-logger/",
		"/storage-observability/",
		"/tiles/",
		"/video/",
	} {
		if strings.HasPrefix(cleaned, prefix) {
			return true
		}
	}
	return false
}

func serveCOPDirectorRoute(
	w http.ResponseWriter,
	r *http.Request,
	normalizedPath string,
	srv *copmcp.Server,
	shutdownCtx context.Context,
) {
	switch {
	case normalizedPath == copmcp.MCPFrontDoorPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.ServeMCP(w, r, shutdownCtx)

	case normalizedPath == copmcp.DirectorEventsPath:
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.Director().ServeEvents(w, r, shutdownCtx)

	case normalizedPath == copmcp.AnnotationsFrontDoorPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.ServeCreateAnnotation(w, r, shutdownCtx)

	case strings.HasPrefix(normalizedPath, copmcp.AnnotationsPrefixPath):
		if r.Method != http.MethodDelete {
			w.Header().Set("Allow", http.MethodDelete)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.ServeDeleteAnnotation(w, r, shutdownCtx)

	case normalizedPath == copmcp.CopilotStatusPath:
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.ServeCopilotStatus(w, r)

	case normalizedPath == copmcp.CopilotSessionPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.ServeCopilotSession(w, r)

	case normalizedPath == copmcp.CopilotTurnPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srv.ServeCopilotTurn(w, r, shutdownCtx)

	default:
		http.NotFound(w, r)
	}
}
