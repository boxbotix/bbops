// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/copfeeds"
	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/boxbotix/bbops/internal/host"
	"github.com/boxbotix/bbops/internal/mavcodec"
	"github.com/boxbotix/bbops/internal/tak"
	"github.com/boxbotix/bbops/internal/uxsvocab"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/message"
	"github.com/c360studio/semengine/vocabulary"
	"github.com/gorilla/websocket"
)

func floatPtr(v float64) *float64 { return &v }
func intPtr(v int) *int           { return &v }

// spec: host-runtime / Optional host COP feed configuration validation, vocabulary registration, and lifecycle management
// spec: cop-ingest / COP consumer vocabulary pack, local-authority ID minting, and ContactSnapshot payload
func TestHostZeroFlagBootAcceptsDirectCopContactAndPreservesPredicateIndexRevisions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Actual zero-flag boot (no COPFeedsPath, no COPFeeds).
	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-m42-zeroflag",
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

	// Zero-flag boot starts zero outbound pollers.
	if rt.COPFeedsService() == nil {
		t.Fatal("COPFeedsService() = nil")
	}
	if rt.COPFeedsService().FeedCount() != 0 {
		t.Fatalf("zero-flag FeedCount() = %d, want 0", rt.COPFeedsService().FeedCount())
	}
	if stats := rt.COPFeedsService().Stats(); stats.PollsCompleted != 0 || stats.PollErrors != 0 {
		t.Fatalf("zero-flag Stats() = %+v, want zero polls", stats)
	}

	// Direct cop.contact.v1 upsert on entity.cop.upsert materializes cleanly with IndexingProfileSignal.
	platform := rt.Platform()
	obs1 := time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)
	snap1, err := copvocab.NewContactSnapshot(platform.Org, platform.Platform, "direct-csapi", "foreign.remote.track/99", copvocab.CategoryAirTraffic)
	if err != nil {
		t.Fatalf("NewContactSnapshot: %v", err)
	}
	snap1.Title = "Direct Track 99"
	snap1.ObservedAt = &obs1
	snap1.TTLSec = intPtr(30)
	snap1.Latitude = floatPtr(37.75)
	snap1.Longitude = floatPtr(-122.42)
	// Intentionally omit Altitude and ResultTime (2D sparse contact).

	entityID := snap1.EntityID()
	msg1, err := json.Marshal(message.NewBaseMessage(snap1.Schema(), snap1, "m42-zeroflag-test"))
	if err != nil {
		t.Fatalf("Marshal BaseMessage 1: %v", err)
	}
	if err := rt.NATSClient().PublishToStream(ctx, copfeeds.EntityUpsertSubject, msg1); err != nil {
		t.Fatalf("PublishToStream 1: %v", err)
	}

	predBucket, err := rt.NATSClient().GetKeyValueBucket(ctx, graph.BucketPredicateIndex)
	if err != nil {
		t.Fatalf("lookup PREDICATE_INDEX: %v", err)
	}
	expectedPreds := []string{
		copvocab.PredicateContactCategory,
		copvocab.PredicateSourceObservedAt,
		copvocab.PredicateSourceTTLSec,
		copvocab.PredicateSourceProvider,
		copvocab.PredicateSourceExternalID,
		vocabulary.GeoLocationLatitude,
		vocabulary.GeoLocationLongitude,
		vocabulary.DCTermsTitle,
		vocabulary.EntityIndexingProfile,
	}
	initialRevs := make(map[string]uint64, len(expectedPreds))
	waitForCondition(t, 10*time.Second, "PREDICATE_INDEX populated for sparse cop.contact.v1 predicates", func() bool {
		for _, pred := range expectedPreds {
			entry, getErr := predBucket.Get(ctx, pred+"."+entityID)
			if getErr != nil || entry.Revision() == 0 {
				return false
			}
			initialRevs[pred] = entry.Revision()
		}
		return true
	})

	// Second observation with the EXACT same predicate set advances ENTITY_STATES kvRevision >= 2
	// while leaving every PREDICATE_INDEX per-key revision unchanged.
	snap2 := *snap1
	obs2 := obs1.Add(2 * time.Second)
	snap2.ObservedAt = &obs2
	snap2.Latitude = floatPtr(37.76)
	snap2.Longitude = floatPtr(-122.41)
	msg2, err := json.Marshal(message.NewBaseMessage(snap2.Schema(), &snap2, "m42-zeroflag-test"))
	if err != nil {
		t.Fatalf("Marshal BaseMessage 2: %v", err)
	}
	if err := rt.NATSClient().PublishToStream(ctx, copfeeds.EntityUpsertSubject, msg2); err != nil {
		t.Fatalf("PublishToStream 2: %v", err)
	}

	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"
	waitForCondition(t, 10*time.Second, "GraphQL reflects updated sparse cop.contact.v1 with signal profile", func() bool {
		reqBody, _ := json.Marshal(map[string]any{
			"query":     `query($id: String!) { entity(id: $id) { kvRevision entity { id triples { predicate object } } } }`,
			"variables": map[string]any{"id": entityID},
		})
		resp, reqErr := http.Post(gqlURL, "application/json", bytes.NewReader(reqBody))
		if reqErr != nil {
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var out struct {
			Data struct {
				Entity struct {
					KVRevision int `json:"kvRevision"`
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
		if json.Unmarshal(raw, &out) != nil || out.Data.Entity.KVRevision < 2 {
			return false
		}
		byPred := make(map[string]any, len(out.Data.Entity.Entity.Triples))
		for _, tr := range out.Data.Entity.Entity.Triples {
			byPred[tr.Predicate] = tr.Object
		}
		if _, hasAlt := byPred[vocabulary.GeoLocationAltitude]; hasAlt {
			t.Errorf("2D sparse contact fabricated geo.location.altitude in ENTITY_STATES")
		}
		return byPred[vocabulary.EntityIndexingProfile] == vocabulary.IndexingProfileSignal &&
			byPred[copvocab.PredicateSourceExternalID] == "foreign.remote.track/99"
	})

	// Allow graph-index coalesce window (500ms) to settle and confirm zero PREDICATE_INDEX rewrites.
	time.Sleep(700 * time.Millisecond)
	for _, pred := range expectedPreds {
		entry, getErr := predBucket.Get(ctx, pred+"."+entityID)
		if getErr != nil {
			t.Fatalf("re-read PREDICATE_INDEX %s: %v", pred, getErr)
		}
		if entry.Revision() != initialRevs[pred] {
			t.Fatalf("PREDICATE_INDEX %q revision changed from %d to %d across same-predicate-set repeat", pred, initialRevs[pred], entry.Revision())
		}
	}
}

// spec: host-runtime / Optional host COP feed configuration validation, vocabulary registration, and lifecycle management
// spec: cop-ingest / OGC API - Connected Systems (Parts 1 & 2) edge adapter
// spec: cop-ingest / Pluggable multi-source COP adapters, SSRF allowlists, byte caps, and rate governance
func TestHostConfiguredCOPFeedsCSAPIAndStaticGeoJSONMaterializeAndIsolateTelemetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	// Loopback mock OGC CS API Parts 1 & 2 server.
	mux := http.NewServeMux()
	mux.HandleFunc("/systems", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/geo+json")
		_, _ = w.Write([]byte(`{
			"type":"FeatureCollection",
			"features":[{
				"type":"Feature",
				"id":"cam-1",
				"geometry":{"type":"Point","coordinates":[-122.40,37.78,42.0]},
				"properties":{"uid":"foreign.coalition.cam.1","name":"Coalition Cam 1","systemType":"camera"}
			}]
		}`))
	})
	mux.HandleFunc("/samplingFeatures", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/geo+json")
		_, _ = w.Write([]byte(`{
			"type":"FeatureCollection",
			"features":[{
				"type":"Feature",
				"id":"sf-1",
				"geometry":{"type":"Polygon","coordinates":[[[-122.40,37.78],[-122.39,37.79],[-122.38,37.78],[-122.40,37.78]]]},
				"properties":{"featureType":"viewing-sector","system@id":"cam-1"}
			}]
		}`))
	})
	mux.HandleFunc("/datastreams", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"ds-1","system@id":"cam-1"}]}`))
	})
	mux.HandleFunc("/observations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/om+json")
		_, _ = w.Write([]byte(`{"items":[{"id":"obs-1","datastream@id":"ds-1","phenomenonTime":"2026-12-13T15:10:00Z","resultTime":"2026-12-13T15:10:03Z","result":{"location":[-122.40,37.78,42.0],"course":120,"speed_mps":0}}]}`))
	})
	csapiSrv := httptest.NewServer(mux)
	defer csapiSrv.Close()

	// Static local GeoJSON geofence pack.
	dir := t.TempDir()
	geoPath := filepath.Join(dir, "geofence.geojson")
	if err := os.WriteFile(geoPath, []byte(`{
		"type":"FeatureCollection",
		"features":[{
			"type":"Feature",
			"id":"tfr-alpha",
			"geometry":{"type":"Polygon","coordinates":[[[-122.5,37.7],[-122.45,37.7],[-122.45,37.75],[-122.5,37.75],[-122.5,37.7]]]},
			"properties":{"title":"TFR Alpha","category":"geofence"}
		}]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	credURL := strings.Replace(csapiSrv.URL, "http://", "http://svc:supersecret@", 1) + "?token=dontleak"
	feedsCfgPath := filepath.Join(dir, "cop-feeds.json")
	cfgBytes, err := json.Marshal(copfeeds.Config{
		Feeds: []copfeeds.FeedConfig{
			{
				ID:           "mock-csapi",
				Type:         copfeeds.FeedTypeCSAPI,
				URL:          credURL,
				PollInterval: "500ms",
				Headers:      map[string]string{"Authorization": "Bearer host-only-secret"},
			},
			{
				ID:           "local-zones",
				Type:         copfeeds.FeedTypeStaticGeoJSON,
				FilePath:     geoPath,
				PollInterval: "500ms",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(feedsCfgPath, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir:      t.TempDir(),
		UIDir:        t.TempDir(),
		COPFeedsPath: feedsCfgPath,
		Version:      "v0.1.0-m42-feeds",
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

	// Connect to WS #1 (bbops.telemetry.>) to confirm ZERO external COP traffic leaks onto Lane 1.
	ws1, _, err := websocket.DefaultDialer.DialContext(ctx, rt.Endpoints().TelemetryWS, nil)
	if err != nil {
		t.Fatalf("dial TelemetryWS: %v", err)
	}
	defer func() { _ = ws1.Close() }()

	platform := rt.Platform()
	wantCamID, err := copvocab.ContactEntityID(platform.Org, platform.Platform, "mock-csapi", "foreign.coalition.cam.1")
	if err != nil {
		t.Fatal(err)
	}
	wantZoneID, err := copvocab.ContactEntityID(platform.Org, platform.Platform, "local-zones", "tfr-alpha")
	if err != nil {
		t.Fatal(err)
	}

	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"
	queryEntity := func(id string) (map[string]any, string, bool) {
		reqBody, _ := json.Marshal(map[string]any{
			"query":     `query($id: String!) { entity(id: $id) { kvRevision entity { id triples { predicate object } } } }`,
			"variables": map[string]any{"id": id},
		})
		resp, reqErr := http.Post(gqlURL, "application/json", bytes.NewReader(reqBody))
		if reqErr != nil {
			return nil, "", false
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var out struct {
			Data struct {
				Entity struct {
					KVRevision int `json:"kvRevision"`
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
		if json.Unmarshal(raw, &out) != nil || out.Data.Entity.KVRevision < 1 {
			return nil, "", false
		}
		byPred := make(map[string]any, len(out.Data.Entity.Entity.Triples))
		for _, tr := range out.Data.Entity.Entity.Triples {
			byPred[tr.Predicate] = tr.Object
		}
		return byPred, string(raw), true
	}

	var camPreds map[string]any
	var camRaw string
	waitForCondition(t, 10*time.Second, "CS API camera contact materialized in ENTITY_STATES", func() bool {
		p, r, ok := queryEntity(wantCamID)
		if !ok {
			return false
		}
		camPreds = p
		camRaw = r
		return true
	})

	if camPreds[vocabulary.EntityIndexingProfile] != vocabulary.IndexingProfileSignal {
		t.Fatalf("cam indexing profile = %v, want signal", camPreds[vocabulary.EntityIndexingProfile])
	}
	if camPreds[vocabulary.GeoLocationLatitude] != 37.78 || camPreds[vocabulary.GeoLocationLongitude] != -122.40 {
		t.Fatalf("cam CRS84 swap = (%v, %v), want (37.78, -122.40)", camPreds[vocabulary.GeoLocationLatitude], camPreds[vocabulary.GeoLocationLongitude])
	}
	if camPreds[copvocab.PredicateSourceObservedAt] != "2026-12-13T15:10:00Z" || camPreds[copvocab.PredicateSourceResultTime] != "2026-12-13T15:10:03Z" {
		t.Fatalf("cam dual timestamps = obs:%v res:%v", camPreds[copvocab.PredicateSourceObservedAt], camPreds[copvocab.PredicateSourceResultTime])
	}
	if camPreds[copvocab.PredicateSensorViewshed] == nil {
		t.Fatal("cam missing cop.sensor.viewshed")
	}
	for _, secret := range []string{"supersecret", "dontleak", "host-only-secret"} {
		if strings.Contains(camRaw, secret) {
			t.Fatalf("GraphQL response leaked secret %q", secret)
		}
	}

	waitForCondition(t, 10*time.Second, "Static GeoJSON geofence materialized in ENTITY_STATES", func() bool {
		p, _, ok := queryEntity(wantZoneID)
		if !ok {
			return false
		}
		return p[copvocab.PredicateContactCategory] == copvocab.CategoryGeofence && p[copvocab.PredicateSensorViewshed] != nil
	})

	// Confirm WS #1 (bbops.telemetry.>) receives zero frames from COP feeds.
	_ = ws1.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	if _, msg, readErr := ws1.ReadMessage(); readErr == nil {
		t.Fatalf("unexpected frame on 20 Hz UXS telemetry WS #1 from COP feeds: %s", string(msg))
	}
}

// spec: host-runtime / Host COP feed secret redaction and fault isolation from GCS and TAK
func TestHostOfflineAndFailingCOPFeedsDoNotImpairGCSOrTAK(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	const feedEnvSecret = "HOST_ENV_FEED_SECRET_774411"
	t.Setenv("BBOPS_TEST_HOST_FEED_SECRET", "Bearer "+feedEnvSecret)

	// 1. Failing/offline optional COP feed endpoints: unreachable port, HTTP 500, malformed JSON, oversized body.
	closedSrv := httptest.NewServer(http.NewServeMux())
	closedURL := closedSrv.URL
	closedSrv.Close()

	err500Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream failure", http.StatusInternalServerError)
	}))
	defer err500Srv.Close()

	malformedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{{{malformed-json`))
	}))
	defer malformedSrv.Close()

	oversizeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.Repeat(" ", 2048)))
	}))
	defer oversizeSrv.Close()

	// 2. Live loopback mTLS TAK mock server: streams inbound responder and captures outbound shared CoT.
	pki := makeHostTAKPKI(t, "tak.iso.internal")
	clientCAs := x509.NewCertPool()
	clientCAs.AppendCertsFromPEM(pki.caCertPEM)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{pki.serverCert},
		ClientCAs:    clientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	})
	if err != nil {
		t.Fatalf("tls.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	var (
		sharedMu     sync.Mutex
		sharedEvents []tak.RawEvent
	)
	go func() {
		conn, aErr := ln.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if hErr := conn.(*tls.Conn).Handshake(); hErr != nil {
			return
		}
		now := time.Now().UTC()
		inbound := fmt.Sprintf(
			`<event version="2.0" uid="resp-tak-iso-1" type="a-f-G-U-C" time="%s" start="%s" stale="%s" how="m-g"><point lat="37.7650" lon="-122.4250" hae="15.0" ce="4.0" le="6.0"/><detail><contact callsign="ISO-RESPONDER"/></detail></event>`+"\n",
			now.Format(time.RFC3339), now.Format(time.RFC3339), now.Add(10*time.Minute).Format(time.RFC3339),
		)
		_, _ = io.WriteString(conn, inbound)
		sr := tak.NewStreamReader(conn, tak.DefaultMaxEventBytes)
		for {
			ev, rErr := sr.Next()
			if rErr != nil {
				return
			}
			sharedMu.Lock()
			sharedEvents = append(sharedEvents, ev)
			sharedMu.Unlock()
		}
	}()

	var logBuf syncLogBuffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	rt, err := host.StartEphemeral(ctx, host.Options{
		DataDir: t.TempDir(),
		UIDir:   t.TempDir(),
		Version: "v0.1.0-copfeeds-iso",
		Logger:  logger,
		COPFeeds: []copfeeds.FeedConfig{
			{
				ID:           "offline-adsb",
				Type:         copfeeds.FeedTypeADSBDump1090,
				URL:          closedURL + "/aircraft.json",
				PollInterval: "300ms",
				HeaderEnv:    map[string]string{"Authorization": "BBOPS_TEST_HOST_FEED_SECRET"},
			},
			{
				ID:           "err500-ais",
				Type:         copfeeds.FeedTypeAISJSON,
				URL:          err500Srv.URL + "/vessels",
				PollInterval: "300ms",
				HeaderEnv:    map[string]string{"Authorization": "BBOPS_TEST_HOST_FEED_SECRET"},
			},
			{
				ID:           "malformed-wx",
				Type:         copfeeds.FeedTypeWeatherGeoJSON,
				URL:          malformedSrv.URL + "/alerts",
				PollInterval: "300ms",
			},
			{
				ID:           "oversize-opensky",
				Type:         copfeeds.FeedTypeADSBOpenSky,
				URL:          oversizeSrv.URL + "/states",
				PollInterval: "300ms",
				MaxBodyBytes: 512,
			},
		},
		TAKConfig: &tak.Config{
			Enabled:    true,
			ServerSlug: "isolab",
			Address:    ln.Addr().String(),
			ServerName: "tak.iso.internal",
			CAFile:     pki.caFile,
			CertFile:   pki.clientCertFile,
			KeyFile:    pki.clientKeyFile,
			Sharing: tak.SharingConfig{
				Enabled:       true,
				AllowSysIDs:   []int{1},
				MinIntervalMs: 1000,
			},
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

	readyCtx, readyCancel := context.WithTimeout(ctx, 15*time.Second)
	defer readyCancel()
	if err := rt.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady failed despite optional COP feed errors: %v", err)
	}

	// Confirm HTTP readiness endpoint reports 200.
	resp, err := http.Get(rt.Endpoints().HTTPBaseURL + "/readyz")
	if err != nil {
		t.Fatalf("GET /readyz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /readyz status = %d, want 200", resp.StatusCode)
	}

	// Connect WS #1 (bbops.telemetry.>) and stream live 0xB1 MAVLink v2 UDP frames for UXS #1.
	ws1, _, err := websocket.DefaultDialer.DialContext(ctx, rt.Endpoints().TelemetryWS, nil)
	if err != nil {
		t.Fatalf("dial TelemetryWS: %v", err)
	}
	defer func() { _ = ws1.Close() }()

	udpConn, err := net.Dial("udp", rt.Endpoints().MAVLinkUDPAddr)
	if err != nil {
		t.Fatalf("dial MAVLink UDP: %v", err)
	}
	defer func() { _ = udpConn.Close() }()

	var seq uint8
	sendMAV := func(msg mavcodec.Message) {
		t.Helper()
		raw, encErr := mavcodec.EncodeFrame(mavcodec.Frame{
			Sequence:    seq,
			SystemID:    1,
			ComponentID: 1,
			Message:     msg,
		})
		if encErr != nil {
			t.Fatalf("EncodeFrame: %v", encErr)
		}
		seq++
		if _, wErr := udpConn.Write(raw); wErr != nil {
			t.Fatalf("udp write: %v", wErr)
		}
	}
	hb, err := mavcodec.EncodeVehicleHeartbeat(mavcodec.VehicleHeartbeat{
		Armed:        true,
		SystemStatus: 4,
		Custom: mavcodec.CustomMode{
			LinkTier:         mavcodec.LinkTierSITLLocal,
			Domain:           mavcodec.DomainQuadcopter,
			CompanionMode:    mavcodec.ModeTeleopVelocity,
			ControlAuthority: mavcodec.AuthorityCompanionTeleop,
		},
	})
	if err != nil {
		t.Fatalf("EncodeVehicleHeartbeat: %v", err)
	}
	sendMAV(hb)
	sendMAV(mavcodec.AttitudeQuaternion{TimeBootMs: 100, Q1: 1, Q2: 0, Q3: 0, Q4: 0})
	sendMAV(mavcodec.LocalPositionNED{TimeBootMs: 100, X: 1, Y: 2, Z: -3})
	sendMAV(mavcodec.GlobalPositionInt{TimeBootMs: 100, Lat: 377749000, Lon: -1224194000, Alt: 50000, RelativeAlt: 15000, Hdg: 9000})

	udpLocalAP := udpConn.LocalAddr().(*net.UDPAddr).AddrPort()
	wantOwnVKey, err := uxsvocab.FormatVehicleKey(udpLocalAP, 1)
	if err != nil {
		t.Fatal(err)
	}
	wantOwnSubj := "bbops.telemetry." + wantOwnVKey

	// WS #1 must deliver live UXS #1 telemetry and never deliver COP feed frames.
	_ = ws1.SetReadDeadline(time.Now().Add(5 * time.Second))
	sawTelemetry := false
	for !sawTelemetry {
		_, payload, rErr := ws1.ReadMessage()
		if rErr != nil {
			t.Fatalf("read TelemetryWS: %v", rErr)
		}
		text := string(payload)
		if strings.Contains(text, "entity.cop") || strings.Contains(text, "offline-adsb") {
			t.Fatalf("unexpected COP feed payload on TelemetryWS: %s", text)
		}
		if strings.Contains(text, wantOwnSubj) {
			sawTelemetry = true
		}
	}

	// ENTITY_STATES / GraphQL must materialize both ownship UXS #1 and inbound TAK responder.
	platform := rt.Platform()
	wantVehID, err := uxsvocab.VehicleEntityIDForEndpoint(platform.Org, platform.Platform, udpLocalAP, 1)
	if err != nil {
		t.Fatal(err)
	}
	wantTAKID, err := copvocab.ContactEntityID(platform.Org, platform.Platform, "isolab", "resp-tak-iso-1")
	if err != nil {
		t.Fatal(err)
	}
	gqlURL := rt.Endpoints().HTTPBaseURL + "/graph-gateway/graphql"
	waitForCondition(t, 10*time.Second, "UXS #1 materialized despite failing COP feeds", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, wantVehID)
		return ok && tr[uxsvocab.PredicateDomainKind] == uxsvocab.DomainQuadcopter
	})
	waitForCondition(t, 10*time.Second, "inbound TAK responder materialized despite failing COP feeds", func() bool {
		tr, ok := queryEntityTriples(ctx, gqlURL, wantTAKID)
		return ok && tr[copvocab.PredicateProvenanceNetwork] == "tak:isolab"
	})

	// Outbound TAK opt-in sharing must emit CoT XML for UXS #1 despite failing COP feeds.
	wantOwnUID := fmt.Sprintf("bbops.%s.%s.uxs.1", platform.Org, platform.Platform)
	waitForCondition(t, 10*time.Second, "outbound TAK sharing emitted CoT XML for UXS #1", func() bool {
		sendMAV(mavcodec.GlobalPositionInt{TimeBootMs: 200, Lat: 377750000, Lon: -1224193000, Alt: 50000, RelativeAlt: 15000, Hdg: 9000})
		sharedMu.Lock()
		defer sharedMu.Unlock()
		for _, ev := range sharedEvents {
			if ev.UID == wantOwnUID {
				return true
			}
		}
		return false
	})

	// FeedStatuses must honestly report all 4 failing feeds as offline with scrubbed errors.
	waitForCondition(t, 5*time.Second, "all 4 failing COP feeds reported offline with last_error", func() bool {
		statuses := rt.COPFeedsService().FeedStatuses(time.Now().UTC())
		if len(statuses) != 4 {
			return false
		}
		for _, st := range statuses {
			if st.Status != "offline" || st.LastError == "" {
				return false
			}
		}
		return true
	})

	for _, st := range rt.COPFeedsService().FeedStatuses(time.Now().UTC()) {
		if strings.Contains(st.LastError, feedEnvSecret) {
			t.Fatalf("FeedStatus[%s].LastError leaked env secret: %s", st.ID, st.LastError)
		}
	}
	if logs := logBuf.String(); strings.Contains(logs, feedEnvSecret) {
		t.Fatalf("host runtime logs leaked feed header_env secret: %s", logs)
	}
}
