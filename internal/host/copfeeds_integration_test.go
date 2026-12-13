// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/copfeeds"
	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/boxbotix/bbops/internal/host"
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
