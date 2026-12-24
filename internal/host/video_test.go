// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeTempVideoConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "video-config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", path, err)
	}
	return path
}

// spec: host-runtime / Optional per-vehicle WHEP stream configuration, offline URL and origin validation, and same-origin metadata route
func TestValidateVideoConfigAndMetadataShape(t *testing.T) {
	// 1. Omitted flag returns nil and empty {"streams":[]} JSON.
	if err := ValidateVideoConfigFlag("", false, "boxbotix", "bbops"); err != nil {
		t.Fatalf("omitted -video-config unexpected error: %v", err)
	}
	omittedResolved, err := loadVideoConfig("", false, "boxbotix", "bbops")
	if err != nil {
		t.Fatalf("loadVideoConfig omitted: %v", err)
	}
	if got, want := string(omittedResolved.jsonBody), "{\"streams\":[]}\n"; got != want {
		t.Fatalf("omitted jsonBody = %q, want %q", got, want)
	}

	// 2. Valid loopback and allowlisted non-loopback entries across <vkey>, 6-part entity ID, IPv6, and bare <sysid>.
	validJSON := `{
  "allowed_origins": [
    "http://10.42.0.11:8889",
    "https://CAM.BOXBOTIX.LOCAL:443"
  ],
  "streams": [
    {
      "vehicle_id": "v4-127-0-0-1-p14561-s1",
      "name": "Quad Front EO",
      "whep_url": "http://127.0.0.1:8889/quad/whep"
    },
    {
      "vehicle_id": "boxbotix.bbops.robotics.uxs.vehicle.v4-10-42-0-11-p14550-s2",
      "name": "Rover Mast",
      "whep_url": "http://10.42.0.11:8889/rover/whep"
    },
    {
      "vehicle_id": "v6-00000000000000000000000000000001-p14563-s3",
      "whep_url": "http://[::1]:80/boat/whep"
    },
    {
      "vehicle_id": "4",
      "name": "Bench Cam",
      "whep_url": "https://CAM.BOXBOTIX.LOCAL:443/bench/whep"
    }
  ]
}`
	validPath := writeTempVideoConfig(t, validJSON)
	if err := ValidateVideoConfigFlag(validPath, true, "boxbotix", "bbops"); err != nil {
		t.Fatalf("ValidateVideoConfigFlag(valid) unexpected error: %v", err)
	}
	resolved, err := loadVideoConfig(validPath, true, "boxbotix", "bbops")
	if err != nil {
		t.Fatalf("loadVideoConfig(valid): %v", err)
	}

	// Independent literal oracle of expected JSON payload.
	var got struct {
		Streams []map[string]any `json:"streams"`
	}
	if err := json.Unmarshal(resolved.jsonBody, &got); err != nil {
		t.Fatalf("Unmarshal(resolved.jsonBody): %v", err)
	}
	want := []map[string]any{
		{
			"id":           "whep-v4-127-0-0-1-p14561-s1",
			"name":         "Quad Front EO",
			"vehicle_key":  "v4-127-0-0-1-p14561-s1",
			"sysid":        float64(1),
			"has_endpoint": true,
			"protocol":     "whep",
			"media_type":   "video",
			"whep_url":     "http://127.0.0.1:8889/quad/whep",
			"origin":       "http://127.0.0.1:8889",
		},
		{
			"id":           "whep-v4-10-42-0-11-p14550-s2",
			"name":         "Rover Mast",
			"vehicle_key":  "v4-10-42-0-11-p14550-s2",
			"sysid":        float64(2),
			"has_endpoint": true,
			"protocol":     "whep",
			"media_type":   "video",
			"whep_url":     "http://10.42.0.11:8889/rover/whep",
			"origin":       "http://10.42.0.11:8889",
		},
		{
			"id":           "whep-v6-00000000000000000000000000000001-p14563-s3",
			"vehicle_key":  "v6-00000000000000000000000000000001-p14563-s3",
			"sysid":        float64(3),
			"has_endpoint": true,
			"protocol":     "whep",
			"media_type":   "video",
			"whep_url":     "http://[::1]/boat/whep",
			"origin":       "http://[::1]",
		},
		{
			"id":           "whep-4",
			"name":         "Bench Cam",
			"vehicle_key":  "4",
			"sysid":        float64(4),
			"has_endpoint": false,
			"protocol":     "whep",
			"media_type":   "video",
			"whep_url":     "https://cam.boxbotix.local/bench/whep",
			"origin":       "https://cam.boxbotix.local",
		},
	}
	gotEncoded, _ := json.Marshal(got.Streams)
	wantEncoded, _ := json.Marshal(want)
	if string(gotEncoded) != string(wantEncoded) {
		t.Fatalf("streams JSON mismatch:\n got: %s\nwant: %s", gotEncoded, wantEncoded)
	}

	// 3. Explicit empty or whitespace flag, missing file, directory, symlink, and >1 MiB file fail closed.
	for _, emptyFlag := range []string{"", "   "} {
		if err := ValidateVideoConfigFlag(emptyFlag, true, "boxbotix", "bbops"); err == nil {
			t.Fatalf("explicitlySet empty flag %q = nil, want error", emptyFlag)
		}
	}
	if err := ValidateVideoConfigFlag(filepath.Join(t.TempDir(), "missing.json"), true, "boxbotix", "bbops"); err == nil {
		t.Fatal("missing file = nil, want error")
	}
	if err := ValidateVideoConfigFlag(t.TempDir(), true, "boxbotix", "bbops"); err == nil {
		t.Fatal("directory path = nil, want error")
	}
	symlinkPath := filepath.Join(t.TempDir(), "symlink-video.json")
	if err := os.Symlink(validPath, symlinkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := ValidateVideoConfigFlag(symlinkPath, true, "boxbotix", "bbops"); err == nil {
		t.Fatal("symlink video-config = nil, want O_NOFOLLOW refusal")
	}
	oversizedPath := filepath.Join(t.TempDir(), "oversized.json")
	oversizedPayload := `{"streams":[]}` + strings.Repeat(" ", int(maxVideoConfigBytes)+16)
	if err := os.WriteFile(oversizedPath, []byte(oversizedPayload), 0o600); err != nil {
		t.Fatalf("WriteFile(oversized): %v", err)
	}
	if err := ValidateVideoConfigFlag(oversizedPath, true, "boxbotix", "bbops"); err == nil {
		t.Fatal("oversized (>1 MiB) video-config = nil, want error")
	}

	// 4. Reject malformed JSON, unknown fields (including user-supplied id slug), null fields,
	// duplicate canonical targets, invalid vehicle IDs, unsafe IPs, unallowlisted origins, and
	// credential/query/fragment-bearing URLs without leaking secrets in error text.
	const secretToken = "s3cr3t_whep_token_123"
	invalidDocs := []struct {
		name string
		doc  string
	}{
		{"root null", `null`},
		{"trailing value", `{"streams":[]}{"streams":[]}`},
		{"unknown root field", `{"streams":[],"extra":true}`},
		{"rejected user id slug", `{"streams":[{"id":"cam-1","vehicle_id":"1","whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"null allowed_origins", `{"allowed_origins":null,"streams":[]}`},
		{"null allowed_origins entry", `{"allowed_origins":[null],"streams":[]}`},
		{"path in allowed_origins", `{"allowed_origins":["http://10.42.0.11:8889/whep"],"streams":[]}`},
		{"secret in allowed_origins", `{"allowed_origins":["http://op:` + secretToken + `@10.42.0.11:8889"],"streams":[]}`},
		{"null streams", `{"streams":null}`},
		{"null vehicle_id", `{"streams":[{"vehicle_id":null,"whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"whitespace vehicle_id", `{"streams":[{"vehicle_id":" 1 ","whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"out-of-range sysid 0", `{"streams":[{"vehicle_id":"0","whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"out-of-range sysid 255", `{"streams":[{"vehicle_id":"255","whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"non-vehicle entity ID", `{"streams":[{"vehicle_id":"boxbotix.bbops.situational.cop.contact.c1","whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"foreign org entity ID", `{"streams":[{"vehicle_id":"other.bbops.robotics.uxs.vehicle.1","whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"duplicate bare and entity target", `{"streams":[{"vehicle_id":"1","whep_url":"http://127.0.0.1:8889/a"},{"vehicle_id":"boxbotix.bbops.robotics.uxs.vehicle.1","whep_url":"http://127.0.0.1:8889/b"}]}`},
		{"duplicate vkey and entity target", `{"streams":[{"vehicle_id":"v4-127-0-0-1-p14561-s1","whep_url":"http://127.0.0.1:8889/a"},{"vehicle_id":"boxbotix.bbops.robotics.uxs.vehicle.v4-127-0-0-1-p14561-s1","whep_url":"http://127.0.0.1:8889/b"}]}`},
		{"null name", `{"streams":[{"vehicle_id":"1","name":null,"whep_url":"http://127.0.0.1:8889/whep"}]}`},
		{"control char in name", "{\"streams\":[{\"vehicle_id\":\"1\",\"name\":\"bad\\nname\",\"whep_url\":\"http://127.0.0.1:8889/whep\"}]}"},
		{"null whep_url", `{"streams":[{"vehicle_id":"1","whep_url":null}]}`},
		{"userinfo credential in whep_url", `{"streams":[{"vehicle_id":"1","whep_url":"http://op:` + secretToken + `@127.0.0.1:8889/whep"}]}`},
		{"query token in whep_url", `{"streams":[{"vehicle_id":"1","whep_url":"http://127.0.0.1:8889/whep?token=` + secretToken + `"}]}`},
		{"empty force-query in whep_url", `{"streams":[{"vehicle_id":"1","whep_url":"http://127.0.0.1:8889/whep?"}]}`},
		{"fragment secret in whep_url", `{"streams":[{"vehicle_id":"1","whep_url":"http://127.0.0.1:8889/whep#` + secretToken + `"}]}`},
		{"rtsp scheme with secret", `{"streams":[{"vehicle_id":"1","whep_url":"rtsp://127.0.0.1:8554/` + secretToken + `"}]}`},
		{"ws scheme with secret", `{"streams":[{"vehicle_id":"1","whep_url":"ws://127.0.0.1:8889/` + secretToken + `"}]}`},
		{"schemeless secret", `{"streams":[{"vehicle_id":"1","whep_url":"` + secretToken + `"}]}`},
		{"missing path", `{"streams":[{"vehicle_id":"1","whep_url":"http://127.0.0.1:8889"}]}`},
		{"double-slash path", `{"streams":[{"vehicle_id":"1","whep_url":"http://127.0.0.1:8889//evil.example"}]}`},
		{"ipv4 wildcard", `{"streams":[{"vehicle_id":"1","whep_url":"http://0.0.0.0:8889/whep"}]}`},
		{"ipv6 wildcard", `{"streams":[{"vehicle_id":"1","whep_url":"http://[::]:8889/whep"}]}`},
		{"ipv4-mapped ipv6", `{"streams":[{"vehicle_id":"1","whep_url":"http://[::ffff:127.0.0.1]:8889/whep"}]}`},
		{"zoned ipv6", `{"streams":[{"vehicle_id":"1","whep_url":"http://[fe80::1%25en0]:8889/whep"}]}`},
		{"ipv4 link-local", `{"allowed_origins":["http://169.254.1.10:8889"],"streams":[{"vehicle_id":"1","whep_url":"http://169.254.1.10:8889/whep"}]}`},
		{"ipv6 link-local", `{"allowed_origins":["http://[fe80::1]:8889"],"streams":[{"vehicle_id":"1","whep_url":"http://[fe80::1]:8889/whep"}]}`},
		{"ipv4 multicast", `{"allowed_origins":["http://224.0.0.1:8889"],"streams":[{"vehicle_id":"1","whep_url":"http://224.0.0.1:8889/whep"}]}`},
		{"ipv6 multicast", `{"allowed_origins":["http://[ff02::1]:8889"],"streams":[{"vehicle_id":"1","whep_url":"http://[ff02::1]:8889/whep"}]}`},
		{"unallowlisted non-loopback origin", `{"streams":[{"vehicle_id":"1","whep_url":"http://10.42.0.11:8889/whep"}]}`},
		{"mismatched non-loopback port", `{"allowed_origins":["http://10.42.0.11:8888"],"streams":[{"vehicle_id":"1","whep_url":"http://10.42.0.11:8889/whep"}]}`},
		{"mismatched non-loopback scheme", `{"allowed_origins":["https://10.42.0.11:8889"],"streams":[{"vehicle_id":"1","whep_url":"http://10.42.0.11:8889/whep"}]}`},
	}

	for _, tc := range invalidDocs {
		path := writeTempVideoConfig(t, tc.doc)
		err := ValidateVideoConfigFlag(path, true, "boxbotix", "bbops")
		if err == nil {
			t.Errorf("case %q: ValidateVideoConfigFlag = nil, want error", tc.name)
			continue
		}
		if strings.Contains(err.Error(), secretToken) {
			t.Fatalf("case %q: diagnostic %q leaked secret token %q", tc.name, err.Error(), secretToken)
		}
	}
}

// spec: host-runtime / Optional per-vehicle WHEP stream configuration, offline URL and origin validation, and same-origin metadata route
func TestVideoStreamsHTTPMiddlewareAndRuntimeZeroKVPersistence(t *testing.T) {
	// 1. Direct middleware readiness, Host/Origin allowlist, method, and non-SPA 404 checks.
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html><title>SPA</title>"), 0o600); err != nil {
		t.Fatalf("WriteFile(index.html): %v", err)
	}
	cfgPath := writeTempVideoConfig(t, `{
  "allowed_origins": ["http://10.42.0.11:8889"],
  "streams": [
    {
      "vehicle_id": "v4-10-42-0-11-p14550-s1",
      "name": "Quad Nose",
      "whep_url": "http://10.42.0.11:8889/quad/whep"
    }
  ]
}`)
	resolved, err := loadVideoConfig(cfgPath, true, "boxbotix", "bbops")
	if err != nil {
		t.Fatalf("loadVideoConfig: %v", err)
	}

	var ready atomic.Bool
	mw, err := NewUIMiddleware(uiDir, ready.Load, WebSocketProxyRoutes{
		AllowedHosts: []string{"gcs.boxbotix.local"},
		Video:        resolved,
	})
	if err != nil {
		t.Fatalf("NewUIMiddleware: %v", err)
	}
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))

	// Disallowed Host or cross-origin Origin returns 403 even before readiness.
	for _, tc := range []struct {
		name   string
		host   string
		origin string
	}{
		{"evil host", "evil.example:8080", ""},
		{"cross-origin header", "127.0.0.1:8080", "http://evil.example:8080"},
		{"cross-port origin", "127.0.0.1:8080", "http://127.0.0.1:9999"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/video/streams", nil)
		req.Host = tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403", tc.name, rec.Code)
		}
	}

	// Pre-ready same-origin requests return 503 Service Unavailable.
	preReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/video/streams", nil)
	preRec := httptest.NewRecorder()
	handler.ServeHTTP(preRec, preReq)
	if preRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("pre-ready status = %d, want 503", preRec.Code)
	}

	ready.Store(true)

	// Non-GET/HEAD returns 405 with Allow: GET, HEAD.
	for _, method := range []string{http.MethodPost, http.MethodDelete, http.MethodPut} {
		req := httptest.NewRequest(method, "http://127.0.0.1:8080/video/streams", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /video/streams status = %d, want 405", method, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Fatalf("%s Allow header = %q, want %q", method, got, "GET, HEAD")
		}
	}

	// Unknown /video and /video/unknown subpaths return 404 without falling back to SPA index.html.
	for _, subpath := range []string{"/video", "/video/", "/video/unknown"} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080"+subpath, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404 (body=%q)", subpath, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "SPA") {
			t.Fatalf("GET %s fell back to SPA index.html: %q", subpath, rec.Body.String())
		}
	}

	// HEAD /video/streams returns 200 OK with Cache-Control: no-store and empty body.
	headReq := httptest.NewRequest(http.MethodHead, "http://gcs.boxbotix.local/video/streams", nil)
	headReq.Host = "gcs.boxbotix.local"
	headReq.Header.Set("Origin", "http://gcs.boxbotix.local")
	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD /video/streams: status=%d bodyLen=%d", headRec.Code, headRec.Body.Len())
	}
	if got := headRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("HEAD Cache-Control = %q, want no-store", got)
	}

	// 2. Live StartEphemeral boot (configured and unconfigured) serves /video/streams and writes zero video config to JetStream KV.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	rtDefault, err := StartEphemeral(ctx, Options{
		DataDir: t.TempDir(),
		UIDir:   uiDir,
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral(default): %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rtDefault.Stop(stopCtx)
	}()
	if err := rtDefault.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady(default): %v", err)
	}
	defResp, err := http.Get(rtDefault.Endpoints().HTTPBaseURL + "/video/streams")
	if err != nil {
		t.Fatalf("GET default /video/streams: %v", err)
	}
	defBody, _ := io.ReadAll(defResp.Body)
	_ = defResp.Body.Close()
	if defResp.StatusCode != http.StatusOK || string(defBody) != "{\"streams\":[]}\n" {
		t.Fatalf("default /video/streams: status=%d body=%q", defResp.StatusCode, string(defBody))
	}

	rtConfigured, err := StartEphemeral(ctx, Options{
		DataDir:            t.TempDir(),
		UIDir:              uiDir,
		VideoConfigPath:    cfgPath,
		VideoConfigFileSet: true,
	}, 4)
	if err != nil {
		t.Fatalf("StartEphemeral(configured): %v", err)
	}
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = rtConfigured.Stop(stopCtx)
	}()
	if err := rtConfigured.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady(configured): %v", err)
	}

	cfgResp, err := http.Get(rtConfigured.Endpoints().HTTPBaseURL + "/video/streams")
	if err != nil {
		t.Fatalf("GET configured /video/streams: %v", err)
	}
	cfgBody, _ := io.ReadAll(cfgResp.Body)
	_ = cfgResp.Body.Close()
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("configured /video/streams status = %d, want 200", cfgResp.StatusCode)
	}
	if cfgResp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("configured Cache-Control = %q, want no-store", cfgResp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(string(cfgBody), `"id":"whep-v4-10-42-0-11-p14550-s1"`) ||
		!strings.Contains(string(cfgBody), `"whep_url":"http://10.42.0.11:8889/quad/whep"`) {
		t.Fatalf("configured /video/streams body = %s", string(cfgBody))
	}

	// Verify zero video URLs or stream IDs are persisted across all JetStream KV buckets.
	js, err := rtConfigured.NATSClient().JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	namesLister := js.KeyValueStoreNames(ctx)
	for bucket := range namesLister.Name() {
		kv, kvErr := js.KeyValue(ctx, bucket)
		if kvErr != nil {
			t.Fatalf("KeyValue(%q): %v", bucket, kvErr)
		}
		keyLister, kErr := kv.ListKeys(ctx)
		if kErr != nil {
			t.Fatalf("ListKeys(%q): %v", bucket, kErr)
		}
		for key := range keyLister.Keys() {
			entry, gErr := kv.Get(ctx, key)
			if gErr != nil {
				continue
			}
			rawVal := string(entry.Value())
			if strings.Contains(rawVal, "10.42.0.11:8889") || strings.Contains(rawVal, "whep-v4-") {
				t.Fatalf("KV bucket %q key %q persisted video stream config: %s", bucket, key, rawVal)
			}
		}
	}
}
