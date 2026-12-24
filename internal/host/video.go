// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/boxbotix/bbops/internal/uxsvocab"
)

const (
	// VideoFrontDoorPrefix reserves /video and /video/* ahead of static SPA fallback.
	VideoFrontDoorPrefix = "/video"
	// VideoStreamsFrontDoorPath is the read-only per-vehicle WHEP stream discovery route.
	VideoStreamsFrontDoorPath = "/video/streams"

	maxVideoConfigBytes     int64 = 1 << 20 // 1 MiB
	maxVideoStreamNameBytes       = 128
)

var emptyVideoStreamsJSON = []byte("{\"streams\":[]}\n")

type nullableRawJSON struct {
	present bool
	raw     json.RawMessage
}

func (n *nullableRawJSON) UnmarshalJSON(data []byte) error {
	n.present = true
	n.raw = append(n.raw[:0], data...)
	return nil
}

type rawVideoConfigFile struct {
	AllowedOrigins nullableRawJSON `json:"allowed_origins"`
	Streams        nullableRawJSON `json:"streams"`
}

type rawVideoStreamEntry struct {
	VehicleID nullableRawJSON `json:"vehicle_id"`
	Name      nullableRawJSON `json:"name"`
	WHEPURL   nullableRawJSON `json:"whep_url"`
}

type videoStreamDescriptor struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	VehicleKey  string `json:"vehicle_key"`
	SysID       uint8  `json:"sysid"`
	HasEndpoint bool   `json:"has_endpoint"`
	Protocol    string `json:"protocol"`
	MediaType   string `json:"media_type"`
	WHEPURL     string `json:"whep_url"`
	Origin      string `json:"origin"`
}

type videoStreamsResponse struct {
	Streams []videoStreamDescriptor `json:"streams"`
}

type videoEntityPlatformConstraint struct {
	index    int
	org      string
	platform string
}

type resolvedVideoConfig struct {
	jsonBody            []byte
	platformConstraints []videoEntityPlatformConstraint
}

func newEmptyResolvedVideoConfig() *resolvedVideoConfig {
	return &resolvedVideoConfig{jsonBody: emptyVideoStreamsJSON}
}

func (c *resolvedVideoConfig) verifyPlatform(org, platform string) error {
	if c == nil || org == "" || platform == "" {
		return nil
	}
	for _, item := range c.platformConstraints {
		if item.org != org || item.platform != platform {
			return fmt.Errorf(
				"video-config: streams[%d]: vehicle_id entity authority %q.%q does not match host platform %q.%q",
				item.index,
				item.org,
				item.platform,
				org,
				platform,
			)
		}
	}
	return nil
}

// ValidateVideoConfigFlag validates an optional `-video-config <path>` CLI or
// host option offline through the single shared file loader used by host.Start,
// keeping the parsed configuration internal.
func ValidateVideoConfigFlag(path string, explicitlySet bool, org, platform string) error {
	_, err := loadVideoConfig(path, explicitlySet, org, platform)
	return err
}

func loadVideoConfig(path string, explicitlySet bool, org, platform string) (*resolvedVideoConfig, error) {
	if !explicitlySet && path == "" {
		return newEmptyResolvedVideoConfig(), nil
	}
	trimmedPath := strings.TrimSpace(path)
	if trimmedPath == "" {
		return nil, errors.New("video-config: path must not be empty")
	}

	absPath, err := filepath.Abs(trimmedPath)
	if err != nil {
		return nil, fmt.Errorf("video-config: resolve path: %w", err)
	}
	data, err := readRegularVideoConfigBounded(absPath, maxVideoConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("video-config: %w", err)
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, errors.New("video-config: root document must be a JSON object, not null")
	}

	var rawDoc rawVideoConfigFile
	if err := decodeStrictSingleJSON(data, &rawDoc); err != nil {
		return nil, fmt.Errorf("video-config: parse JSON: %w", err)
	}

	allowedOrigins, err := parseAllowedVideoOrigins(rawDoc.AllowedOrigins)
	if err != nil {
		return nil, err
	}

	var rawStreams []rawVideoStreamEntry
	if rawDoc.Streams.present {
		if bytes.Equal(bytes.TrimSpace(rawDoc.Streams.raw), []byte("null")) {
			return nil, errors.New("video-config: streams must be an array, not null")
		}
		if err := decodeStrictSingleJSON(rawDoc.Streams.raw, &rawStreams); err != nil {
			return nil, fmt.Errorf("video-config: decode streams: %w", err)
		}
	}

	descriptors := make([]videoStreamDescriptor, 0, len(rawStreams))
	seenKeys := make(map[string]struct{}, len(rawStreams))
	var constraints []videoEntityPlatformConstraint

	for i, entry := range rawStreams {
		rawVehicleID, err := decodeRequiredNonEmptyString(entry.VehicleID, "vehicle_id")
		if err != nil {
			return nil, fmt.Errorf("video-config: streams[%d]: %w", i, err)
		}
		if rawVehicleID != strings.TrimSpace(rawVehicleID) {
			return nil, fmt.Errorf("video-config: streams[%d]: vehicle_id must not contain leading or trailing whitespace", i)
		}

		var vid uxsvocab.VehicleIdentity
		if strings.Contains(rawVehicleID, ".") {
			vid, err = uxsvocab.ParseVehicleEntityID(rawVehicleID)
			if err != nil {
				return nil, fmt.Errorf("video-config: streams[%d]: invalid vehicle_id entity ID: %w", i, err)
			}
			constraints = append(constraints, videoEntityPlatformConstraint{
				index:    i,
				org:      vid.Org,
				platform: vid.Platform,
			})
		} else {
			vid, err = uxsvocab.ParseVehicleKey(rawVehicleID)
			if err != nil {
				return nil, fmt.Errorf("video-config: streams[%d]: invalid vehicle_id key: %w", i, err)
			}
		}

		if _, dup := seenKeys[vid.Key]; dup {
			return nil, fmt.Errorf("video-config: streams[%d]: duplicate vehicle target %q", i, vid.Key)
		}
		seenKeys[vid.Key] = struct{}{}

		name, err := decodeOptionalVideoStreamName(entry.Name)
		if err != nil {
			return nil, fmt.Errorf("video-config: streams[%d]: %w", i, err)
		}

		rawWHEPURL, err := decodeRequiredNonEmptyString(entry.WHEPURL, "whep_url")
		if err != nil {
			return nil, fmt.Errorf("video-config: streams[%d]: %w", i, err)
		}
		canonicalURL, origin, isLoopback, err := validateVideoWHEPURL(rawWHEPURL)
		if err != nil {
			return nil, fmt.Errorf("video-config: streams[%d]: %w", i, err)
		}
		if !isLoopback {
			if _, ok := allowedOrigins[origin]; !ok {
				return nil, fmt.Errorf(
					"video-config: streams[%d]: non-loopback whep_url origin %s requires matching allowed_origins entry",
					i,
					origin,
				)
			}
		}

		descriptors = append(descriptors, videoStreamDescriptor{
			ID:          "whep-" + vid.Key,
			Name:        name,
			VehicleKey:  vid.Key,
			SysID:       vid.SysID,
			HasEndpoint: vid.HasEndpoint,
			Protocol:    "whep",
			MediaType:   "video",
			WHEPURL:     canonicalURL,
			Origin:      origin,
		})
	}

	encoded, err := json.Marshal(videoStreamsResponse{Streams: descriptors})
	if err != nil {
		return nil, fmt.Errorf("video-config: encode streams metadata: %w", err)
	}
	encoded = append(encoded, '\n')

	resolved := &resolvedVideoConfig{
		jsonBody:            encoded,
		platformConstraints: constraints,
	}
	if err := resolved.verifyPlatform(org, platform); err != nil {
		return nil, err
	}
	return resolved, nil
}

func readRegularVideoConfigBounded(absPath string, maxBytes int64) ([]byte, error) {
	f, err := openRegularVideoConfigFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("open regular file: %w", err)
	}
	defer func() {
		_ = f.Close()
	}()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("path is not a regular file")
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file size %d exceeds %d-byte limit", info.Size(), maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d-byte limit", maxBytes)
	}
	return data, nil
}

func decodeStrictSingleJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}

func decodeRequiredNonEmptyString(fieldVal nullableRawJSON, field string) (string, error) {
	if !fieldVal.present {
		return "", fmt.Errorf("%s is required", field)
	}
	if bytes.Equal(bytes.TrimSpace(fieldVal.raw), []byte("null")) {
		return "", fmt.Errorf("%s must be a string, not null", field)
	}
	var val string
	if err := decodeStrictSingleJSON(fieldVal.raw, &val); err != nil {
		return "", fmt.Errorf("invalid %s: must be a string", field)
	}
	if strings.TrimSpace(val) == "" {
		return "", fmt.Errorf("%s must not be empty", field)
	}
	return val, nil
}

func decodeOptionalVideoStreamName(fieldVal nullableRawJSON) (string, error) {
	if !fieldVal.present {
		return "", nil
	}
	if bytes.Equal(bytes.TrimSpace(fieldVal.raw), []byte("null")) {
		return "", errors.New("name must be a string, not null")
	}
	var val string
	if err := decodeStrictSingleJSON(fieldVal.raw, &val); err != nil {
		return "", errors.New("invalid name: must be a string")
	}
	trimmed := strings.TrimSpace(val)
	if len(trimmed) > maxVideoStreamNameBytes {
		return "", fmt.Errorf("name exceeds %d bytes", maxVideoStreamNameBytes)
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < 0x20 || trimmed[i] == 0x7f {
			return "", errors.New("name must not contain control characters")
		}
	}
	return trimmed, nil
}

func parseAllowedVideoOrigins(fieldVal nullableRawJSON) (map[string]struct{}, error) {
	if !fieldVal.present {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(fieldVal.raw), []byte("null")) {
		return nil, errors.New("video-config: allowed_origins must be an array, not null")
	}
	var items []*string
	if err := decodeStrictSingleJSON(fieldVal.raw, &items); err != nil {
		return nil, errors.New("video-config: allowed_origins must be an array of origin strings")
	}
	out := make(map[string]struct{}, len(items))
	for i, item := range items {
		if item == nil {
			return nil, fmt.Errorf("video-config: allowed_origins[%d]: origin must be a string, not null", i)
		}
		origin, err := validateVideoOriginEntry(*item)
		if err != nil {
			return nil, fmt.Errorf("video-config: allowed_origins[%d]: %w", i, err)
		}
		out[origin] = struct{}{}
	}
	return out, nil
}

// validateVideoOriginEntry validates one allowed_origins entry strictly as
// http(s)://host[:port] with zero path, userinfo, query, fragment, or unsafe IP.
// Diagnostics intentionally omit raw rejected input so malformed URLs cannot echo secrets.
func validateVideoOriginEntry(rawOrigin string) (string, error) {
	if rawOrigin == "" {
		return "", errors.New("origin must not be empty")
	}
	if err := checkPrintableASCIIURL(rawOrigin); err != nil {
		return "", fmt.Errorf("origin %w", err)
	}
	if strings.ContainsAny(rawOrigin, "@?#\\") {
		return "", errors.New("origin must not contain userinfo, query, fragment, or backslashes")
	}
	u, err := url.Parse(rawOrigin)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("malformed origin (expected http://host[:port] or https://host[:port])")
	}
	if u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("origin must not include a path, userinfo, query, or fragment")
	}
	scheme, defaultPort, ok := normalizeHTTPSScheme(u.Scheme)
	if !ok {
		return "", errors.New("origin scheme must be http or https")
	}
	canonicalHost, effectivePort, ok := parseRequestHostHeader(u.Host, defaultPort)
	if !ok {
		return "", errors.New("origin host or port is invalid")
	}
	if _, err := checkVideoHostSafety(canonicalHost); err != nil {
		return "", err
	}
	return formatCanonicalOrigin(scheme, canonicalHost, effectivePort, defaultPort), nil
}

// validateVideoWHEPURL validates one whep_url entry strictly as
// http(s)://host[:port]/path with zero userinfo, query, fragment, or unsafe IP.
// Diagnostics intentionally omit raw rejected input so credentials or query tokens never leak.
func validateVideoWHEPURL(rawURL string) (canonicalURL string, origin string, isLoopback bool, err error) {
	if rawURL == "" {
		return "", "", false, errors.New("whep_url must not be empty")
	}
	if err := checkPrintableASCIIURL(rawURL); err != nil {
		return "", "", false, fmt.Errorf("whep_url %w", err)
	}
	if strings.Contains(rawURL, "\\") {
		return "", "", false, errors.New("whep_url must not contain backslashes")
	}
	if strings.Contains(rawURL, "@") {
		return "", "", false, errors.New("whep_url must not contain embedded userinfo credentials")
	}
	if strings.Contains(rawURL, "?") {
		return "", "", false, errors.New("whep_url must not contain query parameters")
	}
	if strings.Contains(rawURL, "#") {
		return "", "", false, errors.New("whep_url must not contain a URL fragment")
	}
	u, parseErr := url.Parse(rawURL)
	if parseErr != nil || u.Scheme == "" || u.Host == "" {
		return "", "", false, errors.New("malformed whep_url (expected http:// or https:// endpoint URL)")
	}
	if u.User != nil {
		return "", "", false, errors.New("whep_url must not contain embedded userinfo credentials")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", "", false, errors.New("whep_url must not contain query parameters")
	}
	if u.Fragment != "" {
		return "", "", false, errors.New("whep_url must not contain a URL fragment")
	}
	scheme, defaultPort, ok := normalizeHTTPSScheme(u.Scheme)
	if !ok {
		return "", "", false, errors.New("whep_url scheme must be http or https")
	}
	canonicalHost, effectivePort, ok := parseRequestHostHeader(u.Host, defaultPort)
	if !ok {
		return "", "", false, errors.New("whep_url host or port is invalid")
	}
	loopback, err := checkVideoHostSafety(canonicalHost)
	if err != nil {
		return "", "", false, err
	}
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "", "", false, errors.New("whep_url must include an explicit path starting with a single '/'")
	}
	escapedPath := u.EscapedPath()
	if escapedPath == "" || !strings.HasPrefix(escapedPath, "/") || strings.HasPrefix(escapedPath, "//") {
		return "", "", false, errors.New("whep_url path is invalid")
	}
	origin = formatCanonicalOrigin(scheme, canonicalHost, effectivePort, defaultPort)
	return origin + escapedPath, origin, loopback, nil
}

func checkPrintableASCIIURL(raw string) error {
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] >= 0x7f {
			return errors.New("must contain only printable ASCII without whitespace")
		}
	}
	return nil
}

func normalizeHTTPSScheme(rawScheme string) (scheme, defaultPort string, ok bool) {
	switch strings.ToLower(rawScheme) {
	case "http":
		return "http", "80", true
	case "https":
		return "https", "443", true
	default:
		return "", "", false
	}
}

func checkVideoHostSafety(canonicalHost string) (isLoopback bool, err error) {
	if canonicalHost == "localhost" {
		return true, nil
	}
	addr, parseErr := netip.ParseAddr(canonicalHost)
	if parseErr != nil {
		return false, nil
	}
	if addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return false, errors.New("unspecified, multicast, and link-local IP addresses are not allowed")
	}
	return addr.IsLoopback(), nil
}

func formatCanonicalOrigin(scheme, canonicalHost, effectivePort, defaultPort string) string {
	hostToken := canonicalHost
	if strings.Contains(canonicalHost, ":") {
		hostToken = "[" + canonicalHost + "]"
	}
	if effectivePort == defaultPort {
		return scheme + "://" + hostToken
	}
	return scheme + "://" + hostToken + ":" + effectivePort
}

func isReservedVideoPath(normalizedPath string) bool {
	return normalizedPath == VideoFrontDoorPrefix || strings.HasPrefix(normalizedPath, VideoFrontDoorPrefix+"/")
}

func serveVideoStreamsRoute(w http.ResponseWriter, r *http.Request, normalizedPath string, cfg *resolvedVideoConfig) {
	if normalizedPath != VideoStreamsFrontDoorPath {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body := emptyVideoStreamsJSON
	if cfg != nil && len(cfg.jsonBody) > 0 {
		body = cfg.jsonBody
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
