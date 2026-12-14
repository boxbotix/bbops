// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
	semtypes "github.com/c360studio/semengine/pkg/types"
)

// spec: cop-ingest / OGC API - Connected Systems (Parts 1 & 2) edge adapter
func TestCSAPIParts1And2CRS84DualTimestampsAndViewshed(t *testing.T) {
	var authHeaderSeen string
	mux := http.NewServeMux()
	mux.HandleFunc("/systems", func(w http.ResponseWriter, r *http.Request) {
		authHeaderSeen = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/geo+json")
		_, _ = w.Write([]byte(`{
			"type": "FeatureCollection",
			"features": [
				{
					"type": "Feature",
					"id": "sys-eo-1",
					"geometry": { "type": "Point", "coordinates": [-122.4194, 37.7749, 125.5] },
					"properties": {
						"uid": "urn:ogc:semconnect:eo-cam-01",
						"name": "Harbor EO/IR Mast",
						"systemType": "camera-optic"
					}
				},
				{
					"type": "Feature",
					"id": "sys-buoy-2d",
					"geometry": { "type": "Point", "coordinates": [-122.5000, 37.8000] },
					"properties": {
						"uid": "foreign.remote.buoy.02",
						"name": "2D Surface Buoy"
					}
				}
			]
		}`))
	})
	mux.HandleFunc("/deployments", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/geo+json")
		_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[]}`))
	})
	mux.HandleFunc("/samplingFeatures", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/geo+json")
		_, _ = w.Write([]byte(`{
			"type": "FeatureCollection",
			"features": [
				{
					"type": "Feature",
					"id": "sf-frustum-1",
					"geometry": {
						"type": "Polygon",
						"coordinates": [[
							[-122.4194, 37.7749],
							[-122.4100, 37.7820],
							[-122.4050, 37.7760],
							[-122.4194, 37.7749]
						]]
					},
					"properties": {
						"featureType": "viewing-frustum",
						"system@link": { "href": "/systems/sys-eo-1" }
					}
				}
			]
		}`))
	})
	mux.HandleFunc("/datastreams", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"items": [
				{ "id": "ds-eo-pos", "system@link": { "href": "/systems/sys-eo-1" } },
				{ "id": "ds-buoy-pos", "system@id": "sys-buoy-2d" }
			]
		}`))
	})
	mux.HandleFunc("/observations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/om+json")
		_, _ = w.Write([]byte(`{
			"items": [
				{
					"id": "obs-old",
					"datastream@id": "ds-eo-pos",
					"phenomenonTime": "2026-12-13T12:00:00Z",
					"resultTime": "2026-12-13T12:00:01Z",
					"result": { "location": [-122.4194, 37.7749, 125.5], "course": 45.0, "speed_mps": 1.0 }
				},
				{
					"id": "obs-new",
					"datastream@id": "ds-eo-pos",
					"phenomenonTime": "2026-12-13T12:00:10Z",
					"resultTime": "2026-12-13T12:00:14Z",
					"result": { "location": [-122.4194, 37.7749, 125.5], "course": 92.5, "speed_mps": 0.0, "ttl_sec": 20 }
				},
				{
					"id": "obs-buoy",
					"datastream@id": "ds-buoy-pos",
					"phenomenonTime": "2026-12-13T12:00:05Z",
					"result": { "location": [-122.5010, 37.8010] }
				}
			]
		}`))
	})
	mux.HandleFunc("/systemEvents", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"system@id":"sys-eo-1","time":"2026-12-13T12:00:10Z","stale":false}]}`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Embed credentials in URL + Authorization header to verify strict scrubbing.
	credURL := strings.Replace(srv.URL, "http://", "http://operator:topsecret@", 1) + "?api_key=leakme"

	var (
		mu       sync.Mutex
		subjects []string
		payloads [][]byte
	)
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Feeds: []FeedConfig{
			{
				ID:           "semconnect-local",
				Type:         FeedTypeCSAPI,
				URL:          credURL,
				PollInterval: "500ms",
				Headers:      map[string]string{"Authorization": "Bearer secret-jwt"},
			},
		},
		PublishBatch: func(_ context.Context, subject string, msgs [][]byte) error {
			mu.Lock()
			defer mu.Unlock()
			subjects = append(subjects, subject)
			payloads = append(payloads, msgs...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	if authHeaderSeen != "Bearer secret-jwt" {
		t.Fatalf("upstream Authorization header = %q, want Bearer secret-jwt", authHeaderSeen)
	}
	if len(subjects) != 1 || subjects[0] != EntityUpsertSubject {
		t.Fatalf("published subjects = %v, want [%s]", subjects, EntityUpsertSubject)
	}
	if len(payloads) != 2 {
		t.Fatalf("published message count = %d, want 2", len(payloads))
	}

	// Verify zero credentials leaked anywhere in serialized SKG messages.
	for _, raw := range payloads {
		text := string(raw)
		for _, secret := range []string{"topsecret", "leakme", "secret-jwt", "operator:"} {
			if strings.Contains(text, secret) {
				t.Fatalf("serialized message leaked credential %q: %s", secret, text)
			}
		}
	}

	// Decode snapshots from published BaseMessages and assert CRS84 swap, dual timestamps, viewshed, and 2D omitted altitude.
	snaps := make(map[string]*copvocab.ContactSnapshot, 2)
	for _, raw := range payloads {
		var env struct {
			Payload copvocab.ContactSnapshot `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal BaseMessage: %v", err)
		}
		cp := env.Payload
		if err := semtypes.ValidateEntityID(cp.EntityID()); err != nil {
			t.Fatalf("invalid local entity ID %q: %v", cp.EntityID(), err)
		}
		if !strings.HasPrefix(cp.EntityID(), "boxbotix.bbops.situational.cop.contact.semconnect-local-") {
			t.Fatalf("unexpected local entity ID %q", cp.EntityID())
		}
		snaps[cp.ExternalID] = &cp
	}

	eo := snaps["urn:ogc:semconnect:eo-cam-01"]
	if eo == nil {
		t.Fatal("missing EO camera system snapshot")
	}
	if eo.Category != copvocab.CategoryCameraSensor {
		t.Fatalf("eo.Category = %q, want %q", eo.Category, copvocab.CategoryCameraSensor)
	}
	if eo.Latitude == nil || *eo.Latitude != 37.7749 || eo.Longitude == nil || *eo.Longitude != -122.4194 {
		t.Fatalf("CRS84 swap wrong: lat=%v lon=%v", eo.Latitude, eo.Longitude)
	}
	if eo.Altitude == nil || *eo.Altitude != 125.5 {
		t.Fatalf("eo.Altitude = %v, want 125.5", eo.Altitude)
	}
	if eo.ObservedAt == nil || eo.ObservedAt.Format(time.RFC3339) != "2026-12-13T12:00:10Z" {
		t.Fatalf("eo.ObservedAt = %v, want 2026-12-13T12:00:10Z", eo.ObservedAt)
	}
	if eo.ResultTime == nil || eo.ResultTime.Format(time.RFC3339) != "2026-12-13T12:00:14Z" {
		t.Fatalf("eo.ResultTime = %v, want 2026-12-13T12:00:14Z", eo.ResultTime)
	}
	if eo.CourseDeg == nil || *eo.CourseDeg != 92.5 || eo.SpeedMps == nil || *eo.SpeedMps != 0.0 {
		t.Fatalf("eo kinematics = (%v, %v), want (92.5, 0.0)", eo.CourseDeg, eo.SpeedMps)
	}
	if eo.Stale == nil || *eo.Stale != false {
		t.Fatalf("eo.Stale = %v, want false", eo.Stale)
	}
	if len(eo.Viewshed) == 0 {
		t.Fatal("eo.Viewshed empty, want SamplingFeature Polygon")
	}

	buoy := snaps["foreign.remote.buoy.02"]
	if buoy == nil {
		t.Fatal("missing 2D buoy snapshot")
	}
	if buoy.Latitude == nil || *buoy.Latitude != 37.8010 || buoy.Longitude == nil || *buoy.Longitude != -122.5010 {
		t.Fatalf("buoy CRS84 = (%v, %v), want (37.8010, -122.5010)", buoy.Latitude, buoy.Longitude)
	}
	if buoy.Altitude != nil {
		t.Fatalf("2D buoy fabricated Altitude = %v, want nil", *buoy.Altitude)
	}
	if buoy.ResultTime != nil {
		t.Fatalf("buoy without resultTime fabricated ResultTime = %v, want nil", *buoy.ResultTime)
	}
}

// spec: cop-ingest / Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
func TestMultiSourceAdaptersAndOver512StaticGeoJSON(t *testing.T) {
	// 1. dump1090 ADS-B: feet -> meters, knots -> m/s, "ground" -> 0.0 m, 2D omits altitude.
	dumpBody := []byte(`{
		"now": 1765630000.0,
		"aircraft": [
			{"hex":"a1b2c3","flight":"N12345 ","lat":37.62,"lon":-122.38,"alt_baro":10000,"gs":200,"track":270.0,"seen_pos":2.0},
			{"hex":"d4e5f6","lat":37.61,"lon":-122.37,"alt_baro":"ground","gs":0,"track":0},
			{"hex":"000001","lat":37.60,"lon":-122.36}
		]
	}`)
	adsbSnaps, err := ParseADSBDump1090("boxbotix", "bbops", "adsb-local", "http://127.0.0.1:8080/data/aircraft.json", intPtr(30), dumpBody)
	if err != nil {
		t.Fatalf("ParseADSBDump1090: %v", err)
	}
	if len(adsbSnaps) != 3 {
		t.Fatalf("len(adsbSnaps) = %d, want 3", len(adsbSnaps))
	}
	if adsbSnaps[0].Title != "N12345" || math.Abs(*adsbSnaps[0].Altitude-3048.0) > 1e-6 || math.Abs(*adsbSnaps[0].SpeedMps-102.8888) > 1e-4 {
		t.Fatalf("adsb[0] = %+v", adsbSnaps[0])
	}
	if adsbSnaps[0].ObservedAt.Unix() != 1765629998 || adsbSnaps[0].ResultTime.Unix() != 1765630000 {
		t.Fatalf("adsb[0] timestamps obs=%v res=%v", adsbSnaps[0].ObservedAt, adsbSnaps[0].ResultTime)
	}
	if adsbSnaps[1].Altitude != nil {
		t.Fatalf("ground aircraft alt = %v, want nil (unknown altitude omitted)", *adsbSnaps[1].Altitude)
	}
	if adsbSnaps[2].Altitude != nil {
		t.Fatalf("aircraft without alt fabricated %v", *adsbSnaps[2].Altitude)
	}

	// 2. OpenSky ADS-B.
	openSkyBody := []byte(`{"time":1765630010,"states":[["ab12cd","UAL100  ","US",1765630005,1765630008,-122.4,37.7,3000.0,false,150.5,180.0,0,null,3100.0]]}`)
	osSnaps, err := ParseADSBOpenSky("boxbotix", "bbops", "opensky", "https://opensky.local/api/states/all", intPtr(30), openSkyBody)
	if err != nil || len(osSnaps) != 1 {
		t.Fatalf("ParseADSBOpenSky: len=%d err=%v", len(osSnaps), err)
	}
	if *osSnaps[0].Altitude != 3100.0 || *osSnaps[0].SpeedMps != 150.5 || *osSnaps[0].CourseDeg != 180.0 {
		t.Fatalf("opensky snap = %+v", osSnaps[0])
	}

	// 3. AIS vessel JSON.
	aisBody := []byte(`{"vessels":[{"mmsi":366999111,"name":"USCG CUTTER","lat":37.81,"lon":-122.48,"cog":115.0,"sog":12.0,"timestamp":"2026-12-13T12:05:00Z"}]}`)
	aisSnaps, err := ParseAISJSON("boxbotix", "bbops", "ais-local", "http://127.0.0.1:9001/vessels", intPtr(60), aisBody)
	if err != nil || len(aisSnaps) != 1 {
		t.Fatalf("ParseAISJSON: len=%d err=%v", len(aisSnaps), err)
	}
	if aisSnaps[0].Category != copvocab.CategoryMaritimeAIS || aisSnaps[0].ExternalID != "366999111" || math.Abs(*aisSnaps[0].SpeedMps-(12.0*knotsToMps)) > 1e-6 {
		t.Fatalf("ais snap = %+v", aisSnaps[0])
	}

	// 4. Weather cell GeoJSON.
	wxBody := []byte(`{
		"type":"FeatureCollection",
		"features":[{
			"type":"Feature",
			"id":"wx-cell-7",
			"geometry":{"type":"Polygon","coordinates":[[[-122.5,37.7],[-122.3,37.7],[-122.3,37.9],[-122.5,37.9],[-122.5,37.7]]]},
			"properties":{
				"headline":"Gale Warning",
				"onset":"2026-12-13T12:00:00Z",
				"sent":"2026-12-13T12:01:00Z",
				"expires":"2026-12-13T12:30:00Z"
			}
		}]
	}`)
	wxSnaps, err := ParseWeatherGeoJSON("boxbotix", "bbops", "nws-local", "http://127.0.0.1:9002/alerts", intPtr(300), wxBody)
	if err != nil || len(wxSnaps) != 1 {
		t.Fatalf("ParseWeatherGeoJSON: len=%d err=%v", len(wxSnaps), err)
	}
	if wxSnaps[0].Category != copvocab.CategoryWeatherCell || *wxSnaps[0].TTLSec != 1800 || len(wxSnaps[0].Viewshed) == 0 {
		t.Fatalf("wx snap = %+v", wxSnaps[0])
	}
	if math.Abs(*wxSnaps[0].Latitude-37.8) > 1e-6 || math.Abs(*wxSnaps[0].Longitude-(-122.4)) > 1e-6 {
		t.Fatalf("wx centroid = (%v, %v), want (37.8, -122.4)", *wxSnaps[0].Latitude, *wxSnaps[0].Longitude)
	}

	// 5. Static local GeoJSON with 600 (> 512) small valid features within 8 MiB cap:
	// proves EVERY valid contact in an accepted payload is processed (no arbitrary 512 cutoff).
	var b strings.Builder
	b.WriteString(`{"type":"FeatureCollection","features":[`)
	for i := 0; i < 600; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"type":"Feature","id":"zone-%d","geometry":{"type":"Point","coordinates":[%.4f,%.4f]},"properties":{"title":"Infra %d","category":"infrastructure"}}`, i+1, -122.4+float64(i)*0.0001, 37.7+float64(i)*0.0001, i+1)
	}
	b.WriteString(`]}`)

	dir := t.TempDir()
	packPath := filepath.Join(dir, "infra600.geojson")
	if err := os.WriteFile(packPath, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write geojson: %v", err)
	}

	var publishedCount int
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Feeds: []FeedConfig{
			{ID: "infra-pack", Type: FeedTypeStaticGeoJSON, FilePath: packPath, PollInterval: "5s"},
		},
		PublishBatch: func(_ context.Context, subject string, msgs [][]byte) error {
			if subject != EntityUpsertSubject {
				t.Fatalf("unexpected subject %q", subject)
			}
			publishedCount += len(msgs)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewService(static): %v", err)
	}
	if err := svc.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce(static): %v", err)
	}
	if publishedCount != 600 {
		t.Fatalf("publishedCount = %d, want all 600 features without 512 cutoff", publishedCount)
	}
}

// spec: cop-ingest / Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
func TestSSRFByteCapRateGovernorRedirectAndSymlinkGuards(t *testing.T) {
	// 1. Unlisted non-loopback host rejected offline.
	if err := ValidateConfig(Config{Feeds: []FeedConfig{
		{ID: "remote", Type: FeedTypeCSAPI, URL: "https://coalition.example/csapi"},
	}}); err == nil {
		t.Fatal("unlisted remote host accepted, want error")
	}
	// Explicitly allowlisted remote host passes config validation.
	if err := ValidateConfig(Config{Feeds: []FeedConfig{
		{ID: "remote-ok", Type: FeedTypeCSAPI, URL: "https://coalition.example/csapi", AllowedHosts: []string{"coalition.example"}},
	}}); err != nil {
		t.Fatalf("allowlisted remote host rejected: %v", err)
	}
	// 2. Link-local cloud metadata IP rejected EVEN when listed in allowed_hosts.
	if err := ValidateConfig(Config{Feeds: []FeedConfig{
		{ID: "meta", Type: FeedTypeADSBDump1090, URL: "http://169.254.169.254/latest", AllowedHosts: []string{"169.254.169.254"}},
	}}); err == nil {
		t.Fatal("link-local metadata IP accepted, want error")
	}
	// 3. Rate governor floor < 250ms rejected.
	if err := ValidateConfig(Config{Feeds: []FeedConfig{
		{ID: "fast", Type: FeedTypeADSBDump1090, URL: "http://127.0.0.1:8080/aircraft.json", PollInterval: "100ms"},
	}}); err == nil {
		t.Fatal("100ms poll_interval accepted, want <= 4 Hz floor error")
	}
	// 4. Symlink static GeoJSON file rejected via os.OpenRoot + O_NOFOLLOW.
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real.geojson")
	linkFile := filepath.Join(dir, "link.geojson")
	if err := os.WriteFile(realFile, []byte(`{"type":"FeatureCollection","features":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFile, linkFile); err != nil {
		t.Fatal(err)
	}
	if err := ValidateConfig(Config{Feeds: []FeedConfig{
		{ID: "sym", Type: FeedTypeStaticGeoJSON, FilePath: linkFile},
	}}); err == nil {
		t.Fatal("symlink static-geojson accepted, want refusal")
	}

	// 5. HTTP redirect refused at runtime.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
	}))
	defer redirSrv.Close()

	svcRedir, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Feeds: []FeedConfig{
			{ID: "redir", Type: FeedTypeADSBDump1090, URL: redirSrv.URL},
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewService(redir): %v", err)
	}
	if err := svcRedir.PollOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("PollOnce(redirect) err = %v, want redirect refusal", err)
	}

	// 6. Oversized HTTP body (> configured/4 MiB cap) refused.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.Repeat(" ", 2048)))
	}))
	defer bigSrv.Close()

	svcBig, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Feeds: []FeedConfig{
			{ID: "oversize", Type: FeedTypeADSBDump1090, URL: bigSrv.URL, MaxBodyBytes: 1024},
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewService(big): %v", err)
	}
	if err := svcBig.PollOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "byte cap") {
		t.Fatalf("PollOnce(oversize) err = %v, want byte cap refusal", err)
	}

	// 7. Unknown fields in config file fail closed.
	badCfgPath := filepath.Join(dir, "bad_feeds.json")
	if err := os.WriteFile(badCfgPath, []byte(`{"feeds":[],"unknown_field":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigFile(badCfgPath); err == nil {
		t.Fatal("LoadConfigFile accepted unknown field, want error")
	}
}

// spec: cop-ingest / Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
// spec: cop-ingest / OGC API - Connected Systems (Parts 1 & 2) edge adapter
func TestPathTokenRedactionAcrossProvenanceAndFailureLogs(t *testing.T) {
	const pathToken = "PATH_TOKEN_9f8e7d6c5b4a"
	const querySecret = "QUERY_SECRET_112233"
	const userSecret = "USER_PASS_445566"
	const headerSecret = "HEADER_BEARER_778899"

	// 1. Live CS API + ADS-B servers mounted behind a secret path segment.
	csapiMux := http.NewServeMux()
	csapiMux.HandleFunc("/v1/"+pathToken+"/systems", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/geo+json")
		_, _ = w.Write([]byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"pub-sys-1","geometry":{"type":"Point","coordinates":[-122.4,37.75]},"properties":{"uid":"urn:pub:1","name":"Public Sys 1"}}]}`))
	})
	csapiSrv := httptest.NewServer(csapiMux)
	defer csapiSrv.Close()

	adsbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/"+pathToken+"/aircraft.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"now":1765630000,"aircraft":[{"hex":"a1b2c3","flight":"N100","lat":37.75,"lon":-122.4}]}`))
	}))
	defer adsbSrv.Close()

	// Failing HTTP 500 server and closed-port dial failure endpoint both carrying pathToken.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream exploded", http.StatusInternalServerError)
	}))
	defer errSrv.Close()

	closedSrv := httptest.NewServer(http.NewServeMux())
	closedURL := closedSrv.URL
	closedSrv.Close()

	withSecrets := func(base, path string) string {
		return strings.Replace(base, "http://", "http://svc:"+userSecret+"@", 1) + path + "?api_key=" + querySecret
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var published [][]byte
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Logger:   logger,
		Feeds: []FeedConfig{
			{
				ID:      "csapi-secret-path",
				Type:    FeedTypeCSAPI,
				URL:     withSecrets(csapiSrv.URL, "/v1/"+pathToken),
				Headers: map[string]string{"Authorization": "Bearer " + headerSecret},
			},
			{
				ID:      "adsb-secret-path",
				Type:    FeedTypeADSBDump1090,
				URL:     withSecrets(adsbSrv.URL, "/v1/"+pathToken+"/aircraft.json"),
				Headers: map[string]string{"Authorization": "Bearer " + headerSecret},
			},
			{
				ID:      "err500-secret-path",
				Type:    FeedTypeAISJSON,
				URL:     withSecrets(errSrv.URL, "/v1/"+pathToken+"/vessels"),
				Headers: map[string]string{"Authorization": "Bearer " + headerSecret},
			},
			{
				ID:      "dialerr-secret-path",
				Type:    FeedTypeWeatherGeoJSON,
				URL:     withSecrets(closedURL, "/v1/"+pathToken+"/alerts"),
				Headers: map[string]string{"Authorization": "Bearer " + headerSecret},
			},
		},
		PublishBatch: func(_ context.Context, _ string, msgs [][]byte) error {
			published = append(published, msgs...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	pollErr := svc.PollOnce(context.Background())
	if pollErr == nil {
		t.Fatal("PollOnce succeeded despite failing feeds, want error")
	}
	if len(published) != 2 {
		t.Fatalf("published count = %d, want 2 (CS API + ADS-B)", len(published))
	}

	// Verify serialized provenance carries strictly public origin (never pathToken/secrets).
	secrets := []string{pathToken, querySecret, userSecret, headerSecret}
	for i, raw := range published {
		text := string(raw)
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Fatalf("serialized provenance[%d] leaked %q: %s", i, secret, text)
			}
		}
		var env struct {
			Payload copvocab.ContactSnapshot `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal payload[%d]: %v", i, err)
		}
		if env.Payload.Provider == "adsb-secret-path" && env.Payload.SourceURI != adsbSrv.URL {
			t.Fatalf("ADS-B SourceURI = %q, want public origin %q", env.Payload.SourceURI, adsbSrv.URL)
		}
		if env.Payload.Provider == "csapi-secret-path" && env.Payload.SourceURI != csapiSrv.URL+"/systems/pub-sys-1" {
			t.Fatalf("CS API SourceURI = %q, want %q", env.Payload.SourceURI, csapiSrv.URL+"/systems/pub-sys-1")
		}
	}

	// Verify captured failure logs and returned poll error contain zero path/query/userinfo/header secrets.
	capturedLogs := logBuf.String()
	if !strings.Contains(capturedLogs, "copfeeds poll failed") {
		t.Fatalf("expected poll failure logs, got %q", capturedLogs)
	}
	for _, secret := range secrets {
		if strings.Contains(capturedLogs, secret) {
			t.Fatalf("captured failure log leaked %q: %s", secret, capturedLogs)
		}
		if strings.Contains(pollErr.Error(), secret) {
			t.Fatalf("returned poll error leaked %q: %s", secret, pollErr.Error())
		}
	}

	// Also verify direct parser calls scrub path tokens across OpenSky, AIS, and Weather.
	rawWithPath := "https://feed.example/private/" + pathToken + "/stream?k=" + querySecret
	osSnaps, err := ParseADSBOpenSky("boxbotix", "bbops", "opensky", rawWithPath, intPtr(30), []byte(`{"time":1765630010,"states":[["ab12cd","UAL1","US",1765630005,1765630008,-122.4,37.7,3000,false,150,180,0,null,3100]]}`))
	if err != nil || len(osSnaps) != 1 || osSnaps[0].SourceURI != "https://feed.example" {
		t.Fatalf("OpenSky SourceURI = %v (err=%v), want https://feed.example", osSnaps, err)
	}
	aisSnaps, err := ParseAISJSON("boxbotix", "bbops", "ais", rawWithPath, intPtr(30), []byte(`{"vessels":[{"mmsi":"366000111","lat":37.7,"lon":-122.4}]}`))
	if err != nil || len(aisSnaps) != 1 || aisSnaps[0].SourceURI != "https://feed.example" {
		t.Fatalf("AIS SourceURI = %v (err=%v), want https://feed.example", aisSnaps, err)
	}
	wxSnaps, err := ParseWeatherGeoJSON("boxbotix", "bbops", "wx", rawWithPath, intPtr(30), []byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"w1","geometry":{"type":"Point","coordinates":[-122.4,37.7]},"properties":{"headline":"Wind"}}]}`))
	if err != nil || len(wxSnaps) != 1 || wxSnaps[0].SourceURI != "https://feed.example" {
		t.Fatalf("Weather SourceURI = %v (err=%v), want https://feed.example", wxSnaps, err)
	}
}

// spec: cop-ingest / Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
func TestNoFollowAtomicOpenAndNameReplacementRefusal(t *testing.T) {
	dir := t.TempDir()

	// 1. Config loader (LoadConfigFile): intra-directory symlink and directory refusal.
	realCfg := filepath.Join(dir, "real-feeds.json")
	if err := os.WriteFile(realCfg, []byte(`{"feeds":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigFile(realCfg); err != nil {
		t.Fatalf("LoadConfigFile(regular) failed: %v", err)
	}

	// Cross-directory symlink escaping parent root must also be refused.
	outsideDir := t.TempDir()
	outsideCfg := filepath.Join(outsideDir, "outside-feeds.json")
	if err := os.WriteFile(outsideCfg, []byte(`{"feeds":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	crossLink := filepath.Join(dir, "cross-feeds.json")
	if err := os.Symlink(outsideCfg, crossLink); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigFile(crossLink); err == nil {
		t.Fatal("LoadConfigFile followed cross-directory symlink, want rooted O_NOFOLLOW refusal")
	}

	// Intra-directory symlink (which os.Root.Open without O_NOFOLLOW would follow) must be refused.
	cfgLink := filepath.Join(dir, "link-feeds.json")
	if err := os.Symlink("real-feeds.json", cfgLink); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigFile(cfgLink); err == nil {
		t.Fatal("LoadConfigFile followed intra-directory symlink, want O_NOFOLLOW refusal")
	}

	// Name replacement on config path: valid regular file swapped to intra-dir symlink must fail.
	swapCfg := filepath.Join(dir, "swap-feeds.json")
	if err := os.WriteFile(swapCfg, []byte(`{"feeds":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigFile(swapCfg); err != nil {
		t.Fatalf("LoadConfigFile(before swap): %v", err)
	}
	if err := os.Remove(swapCfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real-feeds.json", swapCfg); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigFile(swapCfg); err == nil {
		t.Fatal("LoadConfigFile succeeded after replacing config with intra-directory symlink, want refusal")
	}

	// Directory passed as config path or static-pack path must fail on opened handle f.Stat() regular-file check.
	subDir := filepath.Join(dir, "subdir.json")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigFile(subDir); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("LoadConfigFile(dir) err = %v, want regular-file refusal", err)
	}
	if err := ValidateConfig(Config{
		Feeds: []FeedConfig{{ID: "dir-pack", Type: FeedTypeStaticGeoJSON, FilePath: subDir, PollInterval: "5s"}},
	}); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("ValidateConfig(dir) err = %v, want regular-file refusal", err)
	}

	// 2. Static-pack polling (Service.PollOnce): name replacement after validation refuses intra-dir symlink.
	targetPack := filepath.Join(dir, "secret-target.geojson")
	if err := os.WriteFile(targetPack, []byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"symlink-leak","geometry":{"type":"Point","coordinates":[-122.4,37.7]},"properties":{"title":"Leaked"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	activePack := filepath.Join(dir, "active-pack.geojson")
	if err := os.WriteFile(activePack, []byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"legit-1","geometry":{"type":"Point","coordinates":[-122.4,37.7]},"properties":{"title":"Legit"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var publishedMsgs [][]byte
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Feeds: []FeedConfig{
			{ID: "static-swap", Type: FeedTypeStaticGeoJSON, FilePath: activePack, PollInterval: "5s"},
		},
		PublishBatch: func(_ context.Context, _ string, msgs [][]byte) error {
			publishedMsgs = append(publishedMsgs, msgs...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewService(activePack): %v", err)
	}
	if err := svc.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce(before swap): %v", err)
	}
	if len(publishedMsgs) != 1 {
		t.Fatalf("publishedMsgs before swap = %d, want 1", len(publishedMsgs))
	}

	// Replace activePack in-place with an intra-directory symlink pointing to targetPack.
	if err := os.Remove(activePack); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("secret-target.geojson", activePack); err != nil {
		t.Fatal(err)
	}

	if err := svc.PollOnce(context.Background()); err == nil {
		t.Fatal("PollOnce followed replacement intra-directory symlink, want O_NOFOLLOW refusal")
	}
	if len(publishedMsgs) != 1 {
		t.Fatalf("publishedMsgs after symlink replacement = %d, want 1 (symlink target must never be read)", len(publishedMsgs))
	}
	if svc.Stats().PollErrors == 0 {
		t.Fatal("expected PollErrors > 0 after symlink replacement refusal")
	}
}

// spec: cop-ingest / OGC API - Connected Systems (Parts 1 & 2) edge adapter
func TestCSAPIObservationProvenanceAndSelectionRules(t *testing.T) {
	baseSystems := []byte(`{
		"type": "FeatureCollection",
		"features": [
			{
				"type": "Feature",
				"id": "sys-1",
				"geometry": { "type": "Point", "coordinates": [-122.0, 37.0] },
				"properties": {
					"uid": "urn:csapi:sys-1",
					"name": "Rover Alpha",
					"validTime": ["2026-01-01T00:00:00Z", "2030-01-01T00:00:00Z"]
				}
			}
		]
	}`)
	baseDeployments := []byte(`{
		"type": "FeatureCollection",
		"features": [
			{
				"type": "Feature",
				"id": "dep-1",
				"properties": {
					"deployedSystems": ["sys-1"],
					"validTime": ["2026-01-01T00:00:00Z", "2031-01-01T00:00:00Z"]
				}
			}
		]
	}`)
	baseSampling := []byte(`{
		"type": "FeatureCollection",
		"features": [
			{
				"type": "Feature",
				"id": "sf-standalone",
				"geometry": { "type": "Point", "coordinates": [-122.2, 37.2] },
				"properties": {
					"uid": "urn:csapi:sf-standalone",
					"name": "Fixed Camera",
					"validTime": ["2026-01-01T00:00:00Z", "2032-01-01T00:00:00Z"]
				}
			}
		]
	}`)
	baseDatastreams := []byte(`{
		"items": [
			{ "id": "ds-pos", "system@id": "sys-1" },
			{ "id": "ds-bat", "system@id": "sys-1" }
		]
	}`)

	findByExtID := func(t *testing.T, snaps []*copvocab.ContactSnapshot, extID string) *copvocab.ContactSnapshot {
		t.Helper()
		for _, s := range snaps {
			if s.ExternalID == extID {
				return s
			}
		}
		t.Fatalf("missing snapshot for externalID %q", extID)
		return nil
	}

	// 1. Future validTime on /systems, /deployments, and standalone /samplingFeatures never writes ObservedAt
	// and never blocks a real timed position observation.
	t.Run("future validTime ignored and real timed observation applied", func(t *testing.T) {
		snaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-r1", "http://127.0.0.1:8080", intPtr(30), CSAPIBundle{
			Systems:          baseSystems,
			Deployments:      baseDeployments,
			SamplingFeatures: baseSampling,
			Datastreams:      baseDatastreams,
			Observations: []byte(`{
				"items": [
					{
						"id": "obs-real",
						"datastream@id": "ds-pos",
						"phenomenonTime": "2026-12-13T16:00:00Z",
						"resultTime": "2026-12-13T16:00:02Z",
						"result": { "location": [-121.5, 37.5, 42.0], "speed_mps": 6.5, "course": 90 }
					}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("ParseCSAPIBundle: %v", err)
		}
		sys := findByExtID(t, snaps, "urn:csapi:sys-1")
		if sys.ObservedAt == nil || sys.ObservedAt.Format(time.RFC3339) != "2026-12-13T16:00:00Z" {
			t.Fatalf("ObservedAt = %v, want 2026-12-13T16:00:00Z", sys.ObservedAt)
		}
		if sys.ResultTime == nil || sys.ResultTime.Format(time.RFC3339) != "2026-12-13T16:00:02Z" {
			t.Fatalf("ResultTime = %v, want 2026-12-13T16:00:02Z", sys.ResultTime)
		}
		if math.Abs(*sys.Longitude-(-121.5)) > 1e-6 || math.Abs(*sys.Latitude-37.5) > 1e-6 {
			t.Fatalf("position = [%v, %v], want [-121.5, 37.5]", *sys.Longitude, *sys.Latitude)
		}
		sf := findByExtID(t, snaps, "urn:csapi:sf-standalone")
		if sf.ObservedAt != nil {
			t.Fatalf("standalone samplingFeature ObservedAt = %v, want nil (validTime must not set ObservedAt)", sf.ObservedAt)
		}
	})

	// 2. Newer /systemEvents leaves ObservedAt and ResultTime unchanged while still applying stale.
	t.Run("newer systemEvents leaves ObservedAt and ResultTime unchanged", func(t *testing.T) {
		snaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-r1", "http://127.0.0.1:8080", intPtr(30), CSAPIBundle{
			Systems:     baseSystems,
			Datastreams: baseDatastreams,
			Observations: []byte(`{
				"items": [
					{
						"id": "obs-1",
						"datastream@id": "ds-pos",
						"phenomenonTime": "2026-12-13T16:00:00Z",
						"resultTime": "2026-12-13T16:00:01Z",
						"result": { "location": [-121.5, 37.5] }
					}
				]
			}`),
			SystemEvents: []byte(`{
				"items": [
					{
						"id": "ev-newer",
						"system@id": "sys-1",
						"time": "2026-12-13T16:10:00Z",
						"resultTime": "2026-12-13T16:10:05Z",
						"stale": true
					}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("ParseCSAPIBundle: %v", err)
		}
		sys := findByExtID(t, snaps, "urn:csapi:sys-1")
		if sys.ObservedAt == nil || sys.ObservedAt.Format(time.RFC3339) != "2026-12-13T16:00:00Z" {
			t.Fatalf("ObservedAt = %v, want 2026-12-13T16:00:00Z unchanged by /systemEvents", sys.ObservedAt)
		}
		if sys.ResultTime == nil || sys.ResultTime.Format(time.RFC3339) != "2026-12-13T16:00:01Z" {
			t.Fatalf("ResultTime = %v, want 2026-12-13T16:00:01Z unchanged by /systemEvents", sys.ResultTime)
		}
		if sys.Stale == nil || !*sys.Stale {
			t.Fatalf("Stale = %v, want true from /systemEvents", sys.Stale)
		}
	})

	// 3. Untimed observation after a timed observation leaves ObservedAt, ResultTime, and position unchanged.
	t.Run("untimed observation after timed observation leaves fix unchanged", func(t *testing.T) {
		snaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-r1", "http://127.0.0.1:8080", intPtr(30), CSAPIBundle{
			Systems:     baseSystems,
			Datastreams: baseDatastreams,
			Observations: []byte(`{
				"items": [
					{
						"id": "obs-timed",
						"datastream@id": "ds-pos",
						"phenomenonTime": "2026-12-13T16:00:00Z",
						"resultTime": "2026-12-13T16:00:02Z",
						"result": { "location": [-121.5, 37.5] }
					},
					{
						"id": "obs-untimed",
						"datastream@id": "ds-pos",
						"resultTime": "2026-12-13T16:05:00Z",
						"result": { "location": [-120.0, 38.0] }
					}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("ParseCSAPIBundle: %v", err)
		}
		sys := findByExtID(t, snaps, "urn:csapi:sys-1")
		if sys.ObservedAt == nil || sys.ObservedAt.Format(time.RFC3339) != "2026-12-13T16:00:00Z" {
			t.Fatalf("ObservedAt = %v, want 2026-12-13T16:00:00Z", sys.ObservedAt)
		}
		if sys.ResultTime == nil || sys.ResultTime.Format(time.RFC3339) != "2026-12-13T16:00:02Z" {
			t.Fatalf("ResultTime = %v, want 2026-12-13T16:00:02Z", sys.ResultTime)
		}
		if math.Abs(*sys.Longitude-(-121.5)) > 1e-6 || math.Abs(*sys.Latitude-37.5) > 1e-6 {
			t.Fatalf("position = [%v, %v], want [-121.5, 37.5] unchanged by untimed obs", *sys.Longitude, *sys.Latitude)
		}
	})

	// 4. Position-bearing observations served newest-first and oldest-first select the same winner
	// without leaking older ResultTime/kinematics, and equal phenomenonTime breaks ties to the later item.
	t.Run("newest-first and oldest-first select same winner and equal time picks later item", func(t *testing.T) {
		olderObs := `{
			"id": "obs-old",
			"datastream@id": "ds-pos",
			"phenomenonTime": "2026-12-13T16:00:00Z",
			"resultTime": "2026-12-13T16:00:03Z",
			"result": { "location": [-121.1, 37.1, 10.0], "course": 45 }
		}`
		newerObs := `{
			"id": "obs-new",
			"datastream@id": "ds-pos",
			"phenomenonTime": "2026-12-13T16:02:00Z",
			"result": { "location": [-121.8, 37.8] }
		}`
		for _, tc := range []struct {
			name string
			obs  string
		}{
			{name: "oldest-first", obs: `{"items":[` + olderObs + `,` + newerObs + `]}`},
			{name: "newest-first", obs: `{"items":[` + newerObs + `,` + olderObs + `]}`},
		} {
			snaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-r1", "http://127.0.0.1:8080", intPtr(30), CSAPIBundle{
				Systems:      baseSystems,
				Datastreams:  baseDatastreams,
				Observations: []byte(tc.obs),
			})
			if err != nil {
				t.Fatalf("%s: ParseCSAPIBundle: %v", tc.name, err)
			}
			sys := findByExtID(t, snaps, "urn:csapi:sys-1")
			if sys.ObservedAt == nil || sys.ObservedAt.Format(time.RFC3339) != "2026-12-13T16:02:00Z" {
				t.Fatalf("%s: ObservedAt = %v, want 2026-12-13T16:02:00Z", tc.name, sys.ObservedAt)
			}
			if sys.ResultTime != nil {
				t.Fatalf("%s: ResultTime = %v, want nil (must not leak older observation ResultTime)", tc.name, sys.ResultTime)
			}
			if sys.Altitude != nil {
				t.Fatalf("%s: Altitude = %v, want nil for 2D winner", tc.name, *sys.Altitude)
			}
			if sys.CourseDeg != nil {
				t.Fatalf("%s: CourseDeg = %v, want nil (must not leak older observation course)", tc.name, *sys.CourseDeg)
			}
			if math.Abs(*sys.Longitude-(-121.8)) > 1e-6 || math.Abs(*sys.Latitude-37.8) > 1e-6 {
				t.Fatalf("%s: position = [%v, %v], want [-121.8, 37.8]", tc.name, *sys.Longitude, *sys.Latitude)
			}
		}

		// Equal phenomenonTime: later item in response wins.
		tieSnaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-r1", "http://127.0.0.1:8080", intPtr(30), CSAPIBundle{
			Systems:     baseSystems,
			Datastreams: baseDatastreams,
			Observations: []byte(`{
				"items": [
					{
						"id": "obs-tie-1",
						"datastream@id": "ds-pos",
						"phenomenonTime": "2026-12-13T16:02:00Z",
						"result": { "location": [-121.1, 37.1] }
					},
					{
						"id": "obs-tie-2",
						"datastream@id": "ds-pos",
						"phenomenonTime": "2026-12-13T16:02:00Z",
						"result": { "location": [-121.9, 37.9] }
					}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("tie ParseCSAPIBundle: %v", err)
		}
		tieSys := findByExtID(t, tieSnaps, "urn:csapi:sys-1")
		if math.Abs(*tieSys.Longitude-(-121.9)) > 1e-6 || math.Abs(*tieSys.Latitude-37.9) > 1e-6 {
			t.Fatalf("equal-time position = [%v, %v], want later item [-121.9, 37.9]", *tieSys.Longitude, *tieSys.Latitude)
		}
	})

	// 5. Newer observation without a position (e.g. battery/temperature) after a position fix
	// leaves observedAt, resultTime, and position untouched at the position fix.
	t.Run("newer non-position observation does not overwrite position fix", func(t *testing.T) {
		snaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-r1", "http://127.0.0.1:8080", intPtr(30), CSAPIBundle{
			Systems:     baseSystems,
			Datastreams: baseDatastreams,
			Observations: []byte(`{
				"items": [
					{
						"id": "obs-pos",
						"datastream@id": "ds-pos",
						"phenomenonTime": "2026-12-13T16:00:00Z",
						"resultTime": "2026-12-13T16:00:01Z",
						"result": { "location": [-121.4, 37.4], "speed_mps": 4.2 }
					},
					{
						"id": "obs-battery",
						"datastream@id": "ds-bat",
						"phenomenonTime": "2026-12-13T16:05:00Z",
						"resultTime": "2026-12-13T16:05:01Z",
						"result": { "battery_pct": 88.0, "temperature_c": 26.5 }
					}
				]
			}`),
		})
		if err != nil {
			t.Fatalf("ParseCSAPIBundle: %v", err)
		}
		sys := findByExtID(t, snaps, "urn:csapi:sys-1")
		if sys.ObservedAt == nil || sys.ObservedAt.Format(time.RFC3339) != "2026-12-13T16:00:00Z" {
			t.Fatalf("ObservedAt = %v, want 2026-12-13T16:00:00Z (non-position obs must not advance ObservedAt)", sys.ObservedAt)
		}
		if sys.ResultTime == nil || sys.ResultTime.Format(time.RFC3339) != "2026-12-13T16:00:01Z" {
			t.Fatalf("ResultTime = %v, want 2026-12-13T16:00:01Z", sys.ResultTime)
		}
		if math.Abs(*sys.Longitude-(-121.4)) > 1e-6 || math.Abs(*sys.Latitude-37.4) > 1e-6 {
			t.Fatalf("position = [%v, %v], want [-121.4, 37.4]", *sys.Longitude, *sys.Latitude)
		}
		if sys.SpeedMps == nil || math.Abs(*sys.SpeedMps-4.2) > 1e-6 {
			t.Fatalf("SpeedMps = %v, want 4.2 from position fix", sys.SpeedMps)
		}
	})

	// 6. Stale events served in both orders apply the latest stale; untimed sorts before every timed event.
	t.Run("stale events in both orders apply latest stale and untimed sorts before timed", func(t *testing.T) {
		evOlder := `{"id":"ev-1","system@id":"sys-1","time":"2026-12-13T16:01:00Z","stale":true}`
		evNewer := `{"id":"ev-2","system@id":"sys-1","time":"2026-12-13T16:03:00Z","stale":false}`
		evUntimed := `{"id":"ev-0","system@id":"sys-1","stale":true}`
		evNoStale := `{"id":"ev-3","system@id":"sys-1","time":"2026-12-13T16:09:00Z","status":"ok"}`

		for _, tc := range []struct {
			name   string
			events string
			want   bool
		}{
			{name: "oldest-first", events: `{"items":[` + evUntimed + `,` + evOlder + `,` + evNewer + `,` + evNoStale + `]}`, want: false},
			{name: "newest-first-with-trailing-untimed", events: `{"items":[` + evNoStale + `,` + evNewer + `,` + evOlder + `,` + evUntimed + `]}`, want: false},
			{name: "equal-time-later-wins", events: `{"items":[` + evNewer + `,{"id":"ev-2b","system@id":"sys-1","time":"2026-12-13T16:03:00Z","stale":true}]}`, want: true},
		} {
			snaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-r1", "http://127.0.0.1:8080", intPtr(30), CSAPIBundle{
				Systems:      baseSystems,
				SystemEvents: []byte(tc.events),
			})
			if err != nil {
				t.Fatalf("%s: ParseCSAPIBundle: %v", tc.name, err)
			}
			sys := findByExtID(t, snaps, "urn:csapi:sys-1")
			if sys.Stale == nil || *sys.Stale != tc.want {
				t.Fatalf("%s: Stale = %v, want %v", tc.name, sys.Stale, tc.want)
			}
		}
	})
}

// spec: cop-ingest / Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
func TestStaticGeoJSONIdlessSameNameDistinctEntityIDs(t *testing.T) {
	raw := []byte(`{
		"type": "FeatureCollection",
		"features": [
			{
				"type": "Feature",
				"geometry": { "type": "Polygon", "coordinates": [[[-122.42, 37.77], [-122.41, 37.77], [-122.41, 37.78], [-122.42, 37.77]]] },
				"properties": { "name": "No-Fly Zone", "category": "geofence" }
			},
			{
				"type": "Feature",
				"geometry": { "type": "Polygon", "coordinates": [[[-122.39, 37.79], [-122.38, 37.79], [-122.38, 37.80], [-122.39, 37.79]]] },
				"properties": { "name": "No-Fly Zone", "category": "geofence" }
			},
			{
				"type": "Feature",
				"id": "zone-explicit",
				"geometry": { "type": "Point", "coordinates": [-122.35, 37.75] },
				"properties": { "name": "No-Fly Zone", "category": "geofence" }
			}
		]
	}`)

	snaps, err := ParseStaticGeoJSON("boxbotix", "bbops", "zones", "file://zones.geojson", copvocab.CategoryGeofence, nil, raw)
	if err != nil {
		t.Fatalf("ParseStaticGeoJSON: %v", err)
	}
	if len(snaps) != 3 {
		t.Fatalf("len(snaps) = %d, want 3", len(snaps))
	}
	ids := make(map[string]struct{}, len(snaps))
	for i, s := range snaps {
		if s.Title != "No-Fly Zone" {
			t.Fatalf("snap[%d].Title = %q, want No-Fly Zone", i, s.Title)
		}
		ids[s.EntityID()] = struct{}{}
	}
	if len(ids) != 3 {
		t.Fatalf("distinct entity IDs = %d, want 3 (id-less same-named features must not collide)", len(ids))
	}
	if snaps[0].ExternalID != "feature-1" || snaps[1].ExternalID != "feature-2" || snaps[2].ExternalID != "zone-explicit" {
		t.Fatalf("ExternalIDs = [%q, %q, %q], want [feature-1, feature-2, zone-explicit]",
			snaps[0].ExternalID, snaps[1].ExternalID, snaps[2].ExternalID)
	}
}

// spec: cop-ingest / Server-side feed credential brokering, measurement-honest adapter hardening, and documented representative fixtures
func TestHeaderEnvCredentialBrokeringAndSecretStrings(t *testing.T) {
	const (
		envSecret     = "ENV_BEARER_TOKEN_847291"
		literalSecret = "LITERAL_FALLBACK_192837"
		urlPass       = "URL_PASS_556677"
		urlQuery      = "QUERY_KEY_998877"
	)
	t.Setenv("BBOPS_TEST_FEED_AUTH", "Bearer "+envSecret)
	t.Setenv("BBOPS_TEST_FEED_CRLF", "Bearer bad\r\nInjected: 1")

	var gotAuth string
	var gotExtra string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotExtra = r.Header.Get("X-Feed-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"now":1765630000,"aircraft":[{"hex":"a1b2c3","flight":"N100","lat":37.75,"lon":-122.4}]}`))
	}))
	defer srv.Close()

	feedURL := strings.Replace(srv.URL, "http://", "http://svc:"+urlPass+"@", 1) + "/aircraft.json?api_key=" + urlQuery
	cfg := Config{
		Feeds: []FeedConfig{
			{
				ID:   "adsb-brokered",
				Type: FeedTypeADSBDump1090,
				URL:  feedURL,
				Headers: map[string]string{
					"authorization": "Bearer " + literalSecret,
					"X-Feed-Key":    literalSecret,
				},
				HeaderEnv: map[string]string{
					"Authorization": "BBOPS_TEST_FEED_AUTH",
					"X-Optional":    "BBOPS_TEST_UNSET_ENV_VAR_XYZ",
				},
			},
		},
	}

	// SecretStrings returns every resolved env secret, literal header, URL password, and URL query value.
	secrets := cfg.SecretStrings()
	wantSecrets := []string{"Bearer " + envSecret, "Bearer " + literalSecret, literalSecret, urlPass, urlQuery}
	for _, want := range wantSecrets {
		found := false
		for _, got := range secrets {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("SecretStrings() = %v, missing %q", secrets, want)
		}
	}

	var published [][]byte
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Feeds:    cfg.Feeds,
		PublishBatch: func(_ context.Context, _ string, msgs [][]byte) error {
			published = append(published, msgs...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := svc.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	if gotAuth != "Bearer "+envSecret {
		t.Fatalf("upstream Authorization = %q, want env-brokered %q", gotAuth, "Bearer "+envSecret)
	}
	if gotExtra != literalSecret {
		t.Fatalf("upstream X-Feed-Key = %q, want %q", gotExtra, literalSecret)
	}
	if len(published) != 1 {
		t.Fatalf("published = %d, want 1", len(published))
	}
	for _, secret := range []string{envSecret, literalSecret, urlPass, urlQuery} {
		if strings.Contains(string(published[0]), secret) {
			t.Fatalf("published payload leaked secret %q", secret)
		}
	}

	// Validation rejections: invalid header name, invalid env var name, CR/LF in env value,
	// canonical duplicate keys, and headers/header_env on static-geojson.
	dir := t.TempDir()
	geoPath := filepath.Join(dir, "ok.geojson")
	if err := os.WriteFile(geoPath, []byte(`{"type":"FeatureCollection","features":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	badCases := []struct {
		name string
		feed FeedConfig
	}{
		{
			name: "invalid header_env var name",
			feed: FeedConfig{ID: "bad1", Type: FeedTypeADSBDump1090, URL: srv.URL, HeaderEnv: map[string]string{"Authorization": "123-BAD"}},
		},
		{
			name: "invalid header_env header name",
			feed: FeedConfig{ID: "bad2", Type: FeedTypeADSBDump1090, URL: srv.URL, HeaderEnv: map[string]string{"Bad Header:": "BBOPS_TEST_FEED_AUTH"}},
		},
		{
			name: "CRLF in resolved env value",
			feed: FeedConfig{ID: "bad3", Type: FeedTypeADSBDump1090, URL: srv.URL, HeaderEnv: map[string]string{"Authorization": "BBOPS_TEST_FEED_CRLF"}},
		},
		{
			name: "CRLF in literal header value",
			feed: FeedConfig{ID: "bad4", Type: FeedTypeADSBDump1090, URL: srv.URL, Headers: map[string]string{"X-Bad": "ok\nInjected: 1"}},
		},
		{
			name: "duplicate canonical header_env keys",
			feed: FeedConfig{ID: "bad5", Type: FeedTypeADSBDump1090, URL: srv.URL, HeaderEnv: map[string]string{"Authorization": "BBOPS_TEST_FEED_AUTH", "authorization": "BBOPS_TEST_FEED_AUTH"}},
		},
		{
			name: "header_env on static-geojson",
			feed: FeedConfig{ID: "bad6", Type: FeedTypeStaticGeoJSON, FilePath: geoPath, HeaderEnv: map[string]string{"Authorization": "BBOPS_TEST_FEED_AUTH"}},
		},
	}
	for _, tc := range badCases {
		if err := ValidateConfig(Config{Feeds: []FeedConfig{tc.feed}}); err == nil {
			t.Fatalf("%s: ValidateConfig succeeded, want error", tc.name)
		}
	}
}

// spec: cop-ingest / Server-side feed credential brokering, measurement-honest adapter hardening, and documented representative fixtures
func TestRepresentativeFixturesAndMeasurementHonesty(t *testing.T) {
	readFixture := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatalf("read fixture %s: %v", name, err)
		}
		return b
	}

	// 1. adsb-dump1090.json: airborne baro, ground omitted alt, geom alt preference.
	dumpSnaps, err := ParseADSBDump1090("boxbotix", "bbops", "adsb-local", "http://127.0.0.1:8080/data/aircraft.json", intPtr(30), readFixture("adsb-dump1090.json"))
	if err != nil || len(dumpSnaps) != 3 {
		t.Fatalf("adsb-dump1090 fixture: len=%d err=%v, want 3", len(dumpSnaps), err)
	}
	if dumpSnaps[0].Title != "N12345" || dumpSnaps[0].Altitude == nil || math.Abs(*dumpSnaps[0].Altitude-3048.0) > 1e-6 {
		t.Fatalf("adsb-dump1090[0] = %+v", dumpSnaps[0])
	}
	if dumpSnaps[1].Title != "TAXI01" || dumpSnaps[1].Altitude != nil {
		t.Fatalf("adsb-dump1090[1] ground alt = %v, want nil", dumpSnaps[1].Altitude)
	}
	if dumpSnaps[2].Title != "MEDEVAC2" || dumpSnaps[2].Altitude == nil || math.Abs(*dumpSnaps[2].Altitude-487.68) > 1e-6 {
		t.Fatalf("adsb-dump1090[2] alt_geom = %v, want 487.68 m", dumpSnaps[2].Altitude)
	}

	// 2. adsb-opensky.json: 3D geometric alt + 2D omitted alt.
	osSnaps, err := ParseADSBOpenSky("boxbotix", "bbops", "adsb-opensky", "https://opensky-network.org/api/states/all", intPtr(30), readFixture("adsb-opensky.json"))
	if err != nil || len(osSnaps) != 2 {
		t.Fatalf("adsb-opensky fixture: len=%d err=%v, want 2", len(osSnaps), err)
	}
	if osSnaps[0].Altitude == nil || *osSnaps[0].Altitude != 3100.0 || osSnaps[1].Altitude != nil {
		t.Fatalf("adsb-opensky altitudes = (%v, %v), want (3100.0, nil)", osSnaps[0].Altitude, osSnaps[1].Altitude)
	}

	// 3. ais-vessels.json: underway, ITU-R M.1371 unavailable sentinels omitted, measured zeros preserved.
	aisSnaps, err := ParseAISJSON("boxbotix", "bbops", "ais-local", "http://127.0.0.1:9001/vessels", intPtr(60), readFixture("ais-vessels.json"))
	if err != nil || len(aisSnaps) != 3 {
		t.Fatalf("ais-vessels fixture: len=%d err=%v, want 3", len(aisSnaps), err)
	}
	if aisSnaps[0].CourseDeg == nil || *aisSnaps[0].CourseDeg != 115.0 || aisSnaps[0].SpeedMps == nil || math.Abs(*aisSnaps[0].SpeedMps-12.0*knotsToMps) > 1e-6 {
		t.Fatalf("ais[0] = %+v", aisSnaps[0])
	}
	if aisSnaps[1].CourseDeg != nil || aisSnaps[1].SpeedMps != nil {
		t.Fatalf("ais[1] ITU-R M.1371 sentinels leaked: course=%v speed=%v, want nil/nil", aisSnaps[1].CourseDeg, aisSnaps[1].SpeedMps)
	}
	if aisSnaps[2].CourseDeg == nil || *aisSnaps[2].CourseDeg != 0.0 || aisSnaps[2].SpeedMps == nil || *aisSnaps[2].SpeedMps != 0.0 {
		t.Fatalf("ais[2] measured zeros lost: course=%v speed=%v", aisSnaps[2].CourseDeg, aisSnaps[2].SpeedMps)
	}

	// 4. weather-advisories.geojson: wind_direction omitted from CourseDeg; explicit course preserved.
	wxSnaps, err := ParseWeatherGeoJSON("boxbotix", "bbops", "weather-local", "http://127.0.0.1:9002/alerts", intPtr(300), readFixture("weather-advisories.geojson"))
	if err != nil || len(wxSnaps) != 2 {
		t.Fatalf("weather-advisories fixture: len=%d err=%v, want 2", len(wxSnaps), err)
	}
	if wxSnaps[0].CourseDeg != nil {
		t.Fatalf("weather[0] mapped wind_direction to CourseDeg = %v, want nil", *wxSnaps[0].CourseDeg)
	}
	if len(wxSnaps[0].Viewshed) == 0 || *wxSnaps[0].TTLSec != 1800 {
		t.Fatalf("weather[0] viewshed/TTL wrong: ttl=%v viewshed=%d", wxSnaps[0].TTLSec, len(wxSnaps[0].Viewshed))
	}
	if wxSnaps[1].CourseDeg == nil || *wxSnaps[1].CourseDeg != 75.0 || wxSnaps[1].SpeedMps == nil || *wxSnaps[1].SpeedMps != 12.0 {
		t.Fatalf("weather[1] explicit course/speed = (%v, %v), want (75.0, 12.0)", wxSnaps[1].CourseDeg, wxSnaps[1].SpeedMps)
	}

	// 5. static-geofence-infra.geojson: polygon geofence + 3D point infrastructure.
	staticSnaps, err := ParseStaticGeoJSON("boxbotix", "bbops", "static-zones", "file://static-geofence-infra.geojson", copvocab.CategoryGeofence, nil, readFixture("static-geofence-infra.geojson"))
	if err != nil || len(staticSnaps) != 2 {
		t.Fatalf("static-geofence-infra fixture: len=%d err=%v, want 2", len(staticSnaps), err)
	}
	if staticSnaps[0].Category != copvocab.CategoryGeofence || len(staticSnaps[0].Viewshed) == 0 {
		t.Fatalf("static[0] = %+v", staticSnaps[0])
	}
	if staticSnaps[1].Category != copvocab.CategoryInfrastructure || staticSnaps[1].Altitude == nil || *staticSnaps[1].Altitude != 4.5 || len(staticSnaps[1].Viewshed) != 0 {
		t.Fatalf("static[1] = %+v", staticSnaps[1])
	}

	// 6. static-camera-viewshed.geojson: Point camera-sensor carrying properties.viewshed Polygon.
	camSnaps, err := ParseStaticGeoJSON("boxbotix", "bbops", "static-cameras", "file://static-camera-viewshed.geojson", copvocab.CategoryCameraSensor, nil, readFixture("static-camera-viewshed.geojson"))
	if err != nil || len(camSnaps) != 1 {
		t.Fatalf("static-camera-viewshed fixture: len=%d err=%v, want 1", len(camSnaps), err)
	}
	if camSnaps[0].Category != copvocab.CategoryCameraSensor || camSnaps[0].Altitude == nil || *camSnaps[0].Altitude != 42.0 {
		t.Fatalf("camera[0] = %+v", camSnaps[0])
	}
	if len(camSnaps[0].Viewshed) == 0 {
		t.Fatal("camera[0] properties.viewshed omitted, want validated Polygon")
	}
	if _, err := copvocab.ValidateViewshedJSON(camSnaps[0].Viewshed); err != nil {
		t.Fatalf("camera[0] viewshed invalid: %v", err)
	}
	// Malformed properties.viewshed on a Point camera fails closed (omits viewshed, preserves valid anchor).
	badViewshedRaw := []byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"cam-bad-vs","geometry":{"type":"Point","coordinates":[-122.4,37.77]},"properties":{"category":"camera-sensor","viewshed":{"type":"Polygon","coordinates":[[[-999,37.77],[-122.4,37.78],[-122.4,37.77]]]}}}]}`)
	badCamSnaps, err := ParseStaticGeoJSON("boxbotix", "bbops", "static-cameras", "file://bad.geojson", copvocab.CategoryCameraSensor, nil, badViewshedRaw)
	if err != nil || len(badCamSnaps) != 1 || len(badCamSnaps[0].Viewshed) != 0 {
		t.Fatalf("malformed properties.viewshed should omit viewshed and keep valid point: snaps=%+v err=%v", badCamSnaps, err)
	}

	// 7. CS API fixture bundle.
	csapiSnaps, err := ParseCSAPIBundle("boxbotix", "bbops", "csapi-fixture", "http://127.0.0.1:8090", intPtr(30), CSAPIBundle{
		Systems:          readFixture("csapi-systems.geojson"),
		SamplingFeatures: readFixture("csapi-sampling-features.geojson"),
		Datastreams:      readFixture("csapi-datastreams.json"),
		Observations:     readFixture("csapi-observations.json"),
	})
	if err != nil || len(csapiSnaps) != 1 || len(csapiSnaps[0].Viewshed) == 0 || csapiSnaps[0].ObservedAt == nil || csapiSnaps[0].ResultTime == nil {
		t.Fatalf("csapi fixture bundle: snaps=%+v err=%v", csapiSnaps, err)
	}

	// 8. example-cop-feeds.json decodes strictly and validates when file_paths resolve from repo root.
	var exCfg Config
	dec := json.NewDecoder(bytes.NewReader(readFixture("example-cop-feeds.json")))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&exCfg); err != nil {
		t.Fatalf("decode example-cop-feeds.json: %v", err)
	}
	if len(exCfg.Feeds) != 6 {
		t.Fatalf("example-cop-feeds.json feeds = %d, want 6", len(exCfg.Feeds))
	}
	for i := range exCfg.Feeds {
		if exCfg.Feeds[i].Type == FeedTypeStaticGeoJSON {
			exCfg.Feeds[i].FilePath = filepath.Join("testdata", filepath.Base(exCfg.Feeds[i].FilePath))
		}
	}
	if err := ValidateConfig(exCfg); err != nil {
		t.Fatalf("ValidateConfig(example-cop-feeds.json): %v", err)
	}
}

// spec: cop-ingest / Server-side feed credential brokering, measurement-honest adapter hardening, and documented representative fixtures
func TestAISAndWeatherPropertyBounds(t *testing.T) {
	// Deterministic xorshift32 PRNG covering valid/boundary/unavailable AIS sentinels and weather wind_direction.
	seed := uint32(0x7a31_9c45)
	nextFloat := func(minVal, maxVal float64) float64 {
		seed ^= seed << 13
		seed ^= seed >> 17
		seed ^= seed << 5
		u := float64(seed) / float64(math.MaxUint32)
		return minVal + u*(maxVal-minVal)
	}

	sawCogValid, sawCogUnavailable, sawHeadingFallback, sawHeadingUnavailable := 0, 0, 0, 0
	sawSogValid, sawSogUnavailable := 0, 0

	aisCases := []struct {
		cog     float64
		heading float64
		sog     float64
	}{
		{0.0, 511, 0.0},
		{359.9, 511, 102.2},
		{360.0, 511, 102.3},
		{360.0, 120.0, 102.3},
		{-1.0, 511, -0.1},
		{400.0, 360.0, 150.0},
	}
	for i := 0; i < 100; i++ {
		aisCases = append(aisCases, struct {
			cog     float64
			heading float64
			sog     float64
		}{
			cog:     nextFloat(-10, 420),
			heading: nextFloat(-10, 540),
			sog:     nextFloat(-5, 130),
		})
	}
	for i, tc := range aisCases {
		body := []byte(fmt.Sprintf(`{"vessels":[{"mmsi":"%d","lat":37.75,"lon":-122.4,"cog":%.4f,"heading":%.4f,"sog":%.4f}]}`, 366000000+i, tc.cog, tc.heading, tc.sog))
		snaps, err := ParseAISJSON("boxbotix", "bbops", "ais-prop", "http://127.0.0.1:9001", intPtr(60), body)
		if err != nil || len(snaps) != 1 {
			t.Fatalf("case %d: len=%d err=%v", i, len(snaps), err)
		}
		got := snaps[0]
		switch {
		case tc.cog >= 0 && tc.cog < 360.0:
			sawCogValid++
			if got.CourseDeg == nil || math.Abs(*got.CourseDeg-tc.cog) > 1e-4 {
				t.Fatalf("case %d: cog=%.4f got CourseDeg=%v", i, tc.cog, got.CourseDeg)
			}
		case tc.heading >= 0 && tc.heading < 360.0:
			sawHeadingFallback++
			if got.CourseDeg == nil || math.Abs(*got.CourseDeg-tc.heading) > 1e-4 {
				t.Fatalf("case %d: fallback heading=%.4f got CourseDeg=%v", i, tc.heading, got.CourseDeg)
			}
		default:
			sawCogUnavailable++
			if tc.heading >= 360.0 {
				sawHeadingUnavailable++
			}
			if got.CourseDeg != nil {
				t.Fatalf("case %d: unavailable cog=%.4f heading=%.4f leaked CourseDeg=%v", i, tc.cog, tc.heading, *got.CourseDeg)
			}
		}
		if tc.sog >= 0 && tc.sog < 102.3 {
			sawSogValid++
			if got.SpeedMps == nil || math.Abs(*got.SpeedMps-tc.sog*knotsToMps) > 1e-4 {
				t.Fatalf("case %d: sog=%.4f got SpeedMps=%v", i, tc.sog, got.SpeedMps)
			}
		} else {
			sawSogUnavailable++
			if got.SpeedMps != nil {
				t.Fatalf("case %d: unavailable sog=%.4f leaked SpeedMps=%v", i, tc.sog, *got.SpeedMps)
			}
		}
	}
	if sawCogValid == 0 || sawCogUnavailable == 0 || sawHeadingFallback == 0 || sawHeadingUnavailable == 0 || sawSogValid == 0 || sawSogUnavailable == 0 {
		t.Fatalf("property boundary reach incomplete: %d %d %d %d %d %d", sawCogValid, sawCogUnavailable, sawHeadingFallback, sawHeadingUnavailable, sawSogValid, sawSogUnavailable)
	}

	// Weather property: wind_direction never populates CourseDeg when course is absent.
	for i := 0; i < 40; i++ {
		wd := nextFloat(-360, 720)
		body := []byte(fmt.Sprintf(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"wx-%d","geometry":{"type":"Point","coordinates":[-122.4,37.75]},"properties":{"headline":"Wind","wind_direction":%.2f,"wind_speed_mps":10.5}}]}`, i, wd))
		snaps, err := ParseWeatherGeoJSON("boxbotix", "bbops", "wx-prop", "http://127.0.0.1:9002", intPtr(300), body)
		if err != nil || len(snaps) != 1 {
			t.Fatalf("wx case %d: len=%d err=%v", i, len(snaps), err)
		}
		if snaps[0].CourseDeg != nil {
			t.Fatalf("wx case %d: wind_direction=%.2f populated CourseDeg=%v, want nil", i, wd, *snaps[0].CourseDeg)
		}
	}
}

// spec: cop-ingest / Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
// spec: cop-ingest / Server-side feed credential brokering, measurement-honest adapter hardening, and documented representative fixtures
func FuzzCopFeedParsers(f *testing.F) {
	f.Add([]byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"s1","geometry":{"type":"Point","coordinates":[-122.4,37.7]},"properties":{"name":"S1"}}]}`))
	f.Add([]byte(`{"now":1765630000,"aircraft":[{"hex":"abc","lat":37.7,"lon":-122.4,"alt_baro":"ground"}]}`))
	f.Add([]byte(`{"time":1765630000,"states":[["abc","CALL","US",1765630000,1765630000,-122.4,37.7,100,false,20,90]]}`))
	f.Add([]byte(`{"vessels":[{"mmsi":"123456","lat":37.7,"lon":-122.4,"sog":102.3,"cog":360,"heading":511}]}`))
	f.Add([]byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"c1","geometry":{"type":"Point","coordinates":[-122.4,37.7]},"properties":{"category":"camera-sensor","viewshed":{"type":"Polygon","coordinates":[[[-122.4,37.7],[-122.3,37.7],[-122.3,37.8],[-122.4,37.7]]]}}}]}`))
	f.Add([]byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"w1","geometry":{"type":"Point","coordinates":[-122.4,37.7]},"properties":{"wind_direction":270}}]}`))
	f.Add([]byte(`not-json`))

	f.Fuzz(func(t *testing.T, data []byte) {
		ttl := intPtr(30)
		check := func(snaps []*copvocab.ContactSnapshot) {
			for _, s := range snaps {
				if err := s.Validate(); err != nil {
					t.Fatalf("parser returned invalid ContactSnapshot: %v", err)
				}
			}
		}
		if snaps, err := ParseCSAPIBundle("boxbotix", "bbops", "fuzz", "http://127.0.0.1", ttl, CSAPIBundle{Systems: data}); err == nil {
			check(snaps)
		}
		if snaps, err := ParseADSBDump1090("boxbotix", "bbops", "fuzz", "http://127.0.0.1", ttl, data); err == nil {
			check(snaps)
		}
		if snaps, err := ParseADSBOpenSky("boxbotix", "bbops", "fuzz", "http://127.0.0.1", ttl, data); err == nil {
			check(snaps)
		}
		if snaps, err := ParseAISJSON("boxbotix", "bbops", "fuzz", "http://127.0.0.1", ttl, data); err == nil {
			check(snaps)
		}
		if snaps, err := ParseWeatherGeoJSON("boxbotix", "bbops", "fuzz", "http://127.0.0.1", ttl, data); err == nil {
			check(snaps)
		}
		if snaps, err := ParseStaticGeoJSON("boxbotix", "bbops", "fuzz", "file://fuzz.geojson", copvocab.CategoryGeofence, ttl, data); err == nil {
			check(snaps)
		}
	})
}
