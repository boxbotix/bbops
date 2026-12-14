// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copmcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
	"github.com/c360studio/semengine/graph"
	"github.com/c360studio/semengine/pkg/projection"
)

type stubGraphQL struct {
	entities  map[string]GraphEntityRecord
	predIndex map[string][]string
	pathResp  PathSearchResponse
	damaged   int
}

func (g *stubGraphQL) Entity(_ context.Context, id string) (*GraphEntityRecord, int, error) {
	rec, ok := g.entities[id]
	if !ok {
		return nil, g.damaged, nil
	}
	cp := rec
	return &cp, g.damaged, nil
}

func (g *stubGraphQL) EntitiesByPrefix(_ context.Context, prefix string, limit int, _ string) (EntitiesByPrefixResponse, error) {
	var out []GraphEntityRecord
	for id, rec := range g.entities {
		if strings.HasPrefix(id, prefix) {
			out = append(out, rec)
		}
	}
	total := len(out)
	nextCursor := ""
	if len(out) > limit {
		out = out[:limit]
		nextCursor = "next-page"
	}
	return EntitiesByPrefixResponse{
		Entities:        out,
		Total:           total,
		NextCursor:      nextCursor,
		DamagedEntities: g.damaged,
	}, nil
}

func (g *stubGraphQL) EntitiesByPredicate(_ context.Context, predicate, value string, limit int) (EntitiesByPredicateResponse, error) {
	key := predicate
	if value != "" {
		key = predicate + "=" + value
	}
	ids := append([]string(nil), g.predIndex[key]...)
	if len(ids) == 0 && value == "" {
		ids = append([]string(nil), g.predIndex[predicate]...)
	}
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return EntitiesByPredicateResponse{
		EntityIDs:       ids,
		DamagedEntities: g.damaged,
	}, nil
}

func (g *stubGraphQL) PathSearch(_ context.Context, _, _ string, _, _ int, _ []string) (PathSearchResponse, error) {
	resp := g.pathResp
	resp.DamagedEntities = g.damaged
	return resp, nil
}

type stubDeleter struct {
	mu       sync.Mutex
	existing map[string]uint64
	deleted  []string
}

func (d *stubDeleter) ReadAuthoritative(_ context.Context, entityID string) (*graph.ExactEntity, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rev, ok := d.existing[entityID]
	if !ok {
		return nil, nil
	}
	return &graph.ExactEntity{
		Entity:     &graph.EntityState{ID: entityID},
		KVRevision: rev,
	}, nil
}

func (d *stubDeleter) Delete(_ context.Context, req projection.DeleteMutation) (projection.MutationReceipt, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rev, ok := d.existing[req.EntityID]
	if !ok || rev != req.ExpectedRevision {
		return projection.MutationReceipt{}, context.DeadlineExceeded
	}
	delete(d.existing, req.EntityID)
	d.deleted = append(d.deleted, req.EntityID)
	return projection.MutationReceipt{KVRevision: rev + 1}, nil
}

func postMCP(t *testing.T, srv *Server, body string) jsonRPCResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, MCPFrontDoorPath, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:41000"
	rec := httptest.NewRecorder()
	srv.ServeMCP(rec, req, context.Background())
	if rec.Code != http.StatusOK {
		t.Fatalf("ServeMCP status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp jsonRPCResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal jsonRPCResponse: %v (raw=%s)", err, rec.Body.String())
	}
	return resp
}

// spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
func TestHardActuationFirewallImportGraphAndRuntime(t *testing.T) {
	// 1. Structural compile-time check: non-test Go files in internal/copmcp MUST NOT import
	// internal/control, internal/mavlink, internal/mavcodec, or internal/tak.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	forbidden := []string{
		"github.com/boxbotix/bbops/internal/control",
		"github.com/boxbotix/bbops/internal/mavlink",
		"github.com/boxbotix/bbops/internal/mavcodec",
		"github.com/boxbotix/bbops/internal/tak",
	}
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Fatalf("ParseFile(%s): %v", name, parseErr)
		}
		checked++
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
					t.Fatalf("Hard Actuation Firewall breach: %s imports forbidden package %q", name, importPath)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one non-test .go file in internal/copmcp")
	}

	// 2. Runtime firewall check: actuation verbs fail closed with actuation_forbidden (-32001),
	// and removed delete_annotation / summarize_cop_picture fail with unknown_tool (-32602).
	srv, err := NewServer(Options{Org: "boxbotix", Platform: "bbops"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	for _, verb := range []string{
		"arm", "disarm", "command_long", "set_position_target_local_ned",
		"teleop", "set_mode", "takeoff", "mavlink_send",
	} {
		resp := postMCP(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+verb+`","arguments":{}}}`)
		if resp.Error == nil || resp.Error.Code != jsonRPCActuationForbidden || resp.Error.Data["code"] != "actuation_forbidden" {
			t.Fatalf("actuation tool %q response = %+v, want actuation_forbidden (-32001)", verb, resp.Error)
		}
	}
	for _, cutVerb := range []string{"delete_annotation", "summarize_cop_picture", "raw_graphql"} {
		resp := postMCP(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"`+cutVerb+`","arguments":{}}}`)
		if resp.Error == nil || resp.Error.Code != jsonRPCInvalidParams || resp.Error.Data["code"] != "unknown_tool" {
			t.Fatalf("cut/unknown tool %q response = %+v, want unknown_tool (-32602)", cutVerb, resp.Error)
		}
	}
}

// spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
func TestMCPToolsCatalogAnalystFiltersAndFeedAttribution(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	freshObs := now.Add(-2 * time.Second).Format(time.RFC3339Nano)
	staleObs := now.Add(-120 * time.Second).Format(time.RFC3339Nano)

	gql := &stubGraphQL{
		damaged: 1,
		entities: map[string]GraphEntityRecord{
			"boxbotix.bbops.uxs.vehicle.quadcopter.1": {
				ID: "boxbotix.bbops.uxs.vehicle.quadcopter.1",
				Triples: []GraphTriple{
					{Predicate: "dcterms.title", Object: "Quad 1", Source: "bbops-mavlink-ingest", Timestamp: freshObs},
					{Predicate: "uxs.domain.kind", Object: "quadcopter", Source: "bbops-mavlink-ingest", Timestamp: freshObs},
					{Predicate: "geo.location.latitude", Object: 37.775, Timestamp: freshObs},
					{Predicate: "geo.location.longitude", Object: -122.419, Timestamp: freshObs},
				},
			},
			"boxbotix.bbops.situational.cop.contact.adsb-1234567890abcdef": {
				ID: "boxbotix.bbops.situational.cop.contact.adsb-1234567890abcdef",
				Triples: []GraphTriple{
					{Predicate: "dcterms.title", Object: "N12345", Source: "bbops-copfeeds", Timestamp: staleObs},
					{Predicate: copvocab.PredicateContactCategory, Object: copvocab.CategoryAirTraffic},
					{Predicate: copvocab.PredicateSourceProvider, Object: "adsb-local"},
					{Predicate: copvocab.PredicateSourceObservedAt, Object: staleObs},
					{Predicate: copvocab.PredicateSourceTTLSec, Object: float64(30)},
					{Predicate: "geo.location.latitude", Object: 37.780},
					{Predicate: "geo.location.longitude", Object: -122.410},
				},
			},
		},
		predIndex: map[string][]string{
			copvocab.PredicateContactCategory: {"boxbotix.bbops.situational.cop.contact.adsb-1234567890abcdef"},
		},
		pathResp: PathSearchResponse{
			Entities:  []PathSearchNode{{ID: "boxbotix.bbops.uxs.vehicle.quadcopter.1", Depth: 0}},
			Paths:     [][]PathSearchEdge{},
			Truncated: false,
		},
	}

	srv, err := NewServer(Options{
		Org:      "boxbotix",
		Platform: "bbops",
		Version:  "test-1",
		GraphQL:  gql,
		Now:      func() time.Time { return now },
		FeedStatuses: func(time.Time) []FeedStatus {
			return []FeedStatus{
				{ID: "adsb-local", Type: "adsb-dump1090", Provider: "adsb-local", Status: "stale", LastError: "timeout"},
				{ID: "ais-maritime", Type: "ais-json", Status: "unconfigured"},
			}
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// initialize & tools/list must advertise exact closed 8-tool catalog.
	initResp := postMCP(t, srv, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}
	listResp := postMCP(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if listResp.Error != nil {
		t.Fatalf("tools/list error: %+v", listResp.Error)
	}
	rawTools, _ := json.Marshal(listResp.Result)
	var listDecoded struct {
		Tools []ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(rawTools, &listDecoded); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listDecoded.Tools) != 8 {
		t.Fatalf("tools/list count = %d, want exact closed 8-tool catalog", len(listDecoded.Tools))
	}

	// query_entities_by_prefix with freshness="stale" + near filter returns stale ADS-B contact with attribution.
	staleResp := postMCP(t, srv, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"query_entities_by_prefix","arguments":{"prefix":"boxbotix.bbops.","freshness":"stale","near":{"lat":37.775,"lon":-122.419,"radius_m":5000}}}}`)
	if staleResp.Error != nil {
		t.Fatalf("query_entities_by_prefix error: %+v", staleResp.Error)
	}
	rawStale, _ := json.Marshal(staleResp.Result)
	var staleBody struct {
		StructuredContent struct {
			Entities    []AnalystEntity `json:"entities"`
			Attribution Attribution     `json:"attribution"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(rawStale, &staleBody); err != nil {
		t.Fatalf("decode stale result: %v", err)
	}
	if len(staleBody.StructuredContent.Entities) != 1 || !staleBody.StructuredContent.Entities[0].Stale {
		t.Fatalf("expected 1 stale entity, got %+v", staleBody.StructuredContent.Entities)
	}
	if staleBody.StructuredContent.Entities[0].Source != "adsb-local" {
		t.Fatalf("source = %q, want adsb-local", staleBody.StructuredContent.Entities[0].Source)
	}
	if staleBody.StructuredContent.Attribution.DamagedEntities != 1 || len(staleBody.StructuredContent.Attribution.Feeds) != 2 {
		t.Fatalf("unexpected attribution: %+v", staleBody.StructuredContent.Attribution)
	}
	if staleBody.StructuredContent.Attribution.Feeds[0].Status != "stale" || staleBody.StructuredContent.Attribution.Feeds[1].Status != "unconfigured" {
		t.Fatalf("feed fallback statuses = %+v", staleBody.StructuredContent.Attribution.Feeds)
	}

	// query_entities_by_predicate & query_path_search return attribution and enforce bounds.
	predResp := postMCP(t, srv, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"query_entities_by_predicate","arguments":{"predicate":"cop.contact.category","limit":10}}}`)
	if predResp.Error != nil {
		t.Fatalf("query_entities_by_predicate error: %+v", predResp.Error)
	}
	pathResp := postMCP(t, srv, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"query_path_search","arguments":{"start_entity":"boxbotix.bbops.uxs.vehicle.quadcopter.1","direction":"both","max_depth":2,"max_nodes":20}}}`)
	if pathResp.Error != nil {
		t.Fatalf("query_path_search error: %+v", pathResp.Error)
	}

	// Any valid JSON-RPC 2.0 notification (omitted "id") returns 202 Accepted with empty body.
	for _, notif := range []string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`,
	} {
		nReq := httptest.NewRequest(http.MethodPost, MCPFrontDoorPath, strings.NewReader(notif))
		nReq.RemoteAddr = "127.0.0.1:41000"
		nRec := httptest.NewRecorder()
		srv.ServeMCP(nRec, nReq, context.Background())
		if nRec.Code != http.StatusAccepted || nRec.Body.Len() != 0 {
			t.Fatalf("notification %s = status %d body %q, want 202 empty", notif, nRec.Code, nRec.Body.String())
		}
	}

	// Out-of-bounds limits/depths and unknown fields fail closed.
	for _, badCall := range []string{
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"query_entities_by_prefix","arguments":{"prefix":"boxbotix.","limit":101}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"query_entities_by_prefix","arguments":{"prefix":"boxbotix.","unknown_field":true}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"query_path_search","arguments":{"start_entity":"boxbotix.bbops.uxs.vehicle.quadcopter.1","direction":"both","max_depth":6}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"query_entities_by_predicate","arguments":{"predicate":"secret.internal.key"}}}`,
	} {
		r := postMCP(t, srv, badCall)
		if r.Error == nil || r.Error.Code != jsonRPCInvalidParams {
			t.Fatalf("bad call %s expected -32602, got %+v", badCall, r)
		}
	}
}

// spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
func TestDirectorBusSSEViewportOnlyCapacityAndDropOldest(t *testing.T) {
	bus := NewDirectorBus(nil)

	// Annotation events are NOT permitted on the viewport-only SSE bus.
	if _, _, err := bus.Publish("annotationCreated", map[string]any{}); err == nil {
		t.Fatal("expected DirectorBus.Publish to reject annotationCreated")
	}

	// Fill subscriber capacity (16) and verify 17th fails closed.
	subs := make([]*sseSubscriber, 0, MaxSSEClients)
	for i := 0; i < MaxSSEClients; i++ {
		sub, err := bus.subscribe()
		if err != nil {
			t.Fatalf("subscribe #%d failed: %v", i, err)
		}
		subs = append(subs, sub)
	}
	if _, err := bus.subscribe(); err == nil {
		t.Fatal("expected 17th subscriber to be rejected at MaxSSEClients")
	}
	// Overflow ring buffer (32) with 40 directives: drop-oldest keeps seq 9..40.
	for i := 0; i < 40; i++ {
		_, _, err := bus.Publish(DirectiveFlyTo, FlyToPayload{Lat: 37.0, Lon: -122.0})
		if err != nil {
			t.Fatalf("Publish #%d: %v", i, err)
		}
	}
	drained := subs[0].drain()
	if len(drained) != SubscriberBufferSize {
		t.Fatalf("drained len = %d, want %d", len(drained), SubscriberBufferSize)
	}
	if drained[0].Seq != 9 || drained[len(drained)-1].Seq != 40 {
		t.Fatalf("drop-oldest seq range = [%d..%d], want [9..40]", drained[0].Seq, drained[len(drained)-1].Seq)
	}
	for _, sub := range subs {
		bus.unsubscribe(sub)
	}
	if bus.SubscriberCount() != 0 {
		t.Fatalf("SubscriberCount = %d after cleanup, want 0", bus.SubscriberCount())
	}

	// Verify live HTTP SSE delivery via ServeEvents + clean shutdown cancel.
	srv, err := NewServer(Options{Org: "boxbotix", Platform: "bbops"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Director().ServeEvents(w, r, context.Background())
	}))
	defer ts.Close()

	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	httpReq, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL, nil)
	resp, err := ts.Client().Do(httpReq)
	if err != nil {
		t.Fatalf("GET SSE: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ": connected") {
		t.Fatalf("initial SSE line = %q, err = %v", line, err)
	}

	mcpResp := postMCP(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_optics_preset","arguments":{"preset":"flir","flir_ramp":"ironbow","contrast":1.2,"gain":1.1}}}`)
	if mcpResp.Error != nil {
		t.Fatalf("set_optics_preset failed: %+v", mcpResp.Error)
	}

	var gotData string
	for i := 0; i < 10; i++ {
		l, rErr := reader.ReadString('\n')
		if rErr != nil {
			t.Fatalf("read SSE event: %v", rErr)
		}
		if strings.HasPrefix(l, "data: ") {
			gotData = strings.TrimPrefix(strings.TrimSpace(l), "data: ")
			break
		}
	}
	if !strings.Contains(gotData, `"kind":"setOpticsPreset"`) || !strings.Contains(gotData, `"ironbow"`) {
		t.Fatalf("unexpected SSE directive payload: %s", gotData)
	}
}

// spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
func TestOperatorAnnotationsCRUDAndScopeGuard(t *testing.T) {
	var publishedSubject string
	var publishedCount int
	deleter := &stubDeleter{existing: map[string]uint64{}}

	srv, err := NewServer(Options{
		Org:      "boxbotix",
		Platform: "bbops",
		PublishBatch: func(_ context.Context, subject string, msgs [][]byte) error {
			publishedSubject = subject
			publishedCount += len(msgs)
			return nil
		},
		Mutations: deleter,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// Operator POST /cop/annotations creates a polygon annotation with a server-minted ID.
	createReq := httptest.NewRequest(http.MethodPost, AnnotationsFrontDoorPath, strings.NewReader(`{
		"kind": "polygon",
		"title": "ROZ West",
		"role": "roz",
		"geometry": {"type":"Polygon","coordinates":[[[-122.42,37.77],[-122.41,37.77],[-122.41,37.78],[-122.42,37.78],[-122.42,37.77]]]}
	}`))
	rec := httptest.NewRecorder()
	srv.ServeCreateAnnotation(rec, createReq, context.Background())
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /cop/annotations status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if publishedSubject != copvocab.AnnotationUpsertSubject || publishedCount != 1 {
		t.Fatalf("published = (%q, %d), want (%q, 1)", publishedSubject, publishedCount, copvocab.AnnotationUpsertSubject)
	}
	var createBody struct {
		OK     bool             `json:"ok"`
		Result AnnotationResult `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createBody); err != nil || !createBody.OK {
		t.Fatalf("decode create body: %v (%s)", err, rec.Body.String())
	}
	entityID := createBody.Result.EntityID
	deleter.existing[entityID] = 7

	// Caller-supplied "id" fails closed on both operator POST /cop/annotations and MCP draw_annotation,
	// preventing any agent or request from overwriting an existing operator-created annotation.
	overwriteHTTP := httptest.NewRequest(http.MethodPost, AnnotationsFrontDoorPath, strings.NewReader(`{
		"id": "`+entityID+`",
		"kind": "pin",
		"title": "Overwrite Attempt",
		"geometry": {"type":"Point","coordinates":[-122.42,37.77]}
	}`))
	overwriteHTTPRec := httptest.NewRecorder()
	srv.ServeCreateAnnotation(overwriteHTTPRec, overwriteHTTP, context.Background())
	if overwriteHTTPRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /cop/annotations with caller id = %d, want 400 (%s)", overwriteHTTPRec.Code, overwriteHTTPRec.Body.String())
	}
	for _, attemptID := range []string{"roz-west", entityID} {
		overwriteMCP := postMCP(t, srv, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"draw_annotation","arguments":{"id":"`+attemptID+`","kind":"pin","title":"Spoof","geometry":{"type":"Point","coordinates":[-122.42,37.77]}}}}`)
		if overwriteMCP.Error == nil || overwriteMCP.Error.Code != jsonRPCInvalidParams {
			t.Fatalf("MCP draw_annotation with id=%q expected -32602, got %+v", attemptID, overwriteMCP)
		}
	}
	if publishedCount != 1 {
		t.Fatalf("publishedCount = %d after rejected overwrite attempts, want 1", publishedCount)
	}

	// Two MCP draw_annotation calls with identical title mint distinct server-assigned entity IDs.
	mcpDrawA := postMCP(t, srv, `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"draw_annotation","arguments":{"kind":"pin","title":"Identical Pin","geometry":{"type":"Point","coordinates":[-122.42,37.77]}}}}`)
	mcpDrawB := postMCP(t, srv, `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"draw_annotation","arguments":{"kind":"pin","title":"Identical Pin","geometry":{"type":"Point","coordinates":[-122.42,37.77]}}}}`)
	if mcpDrawA.Error != nil || mcpDrawB.Error != nil {
		t.Fatalf("MCP draw_annotation failed: A=%+v B=%+v", mcpDrawA.Error, mcpDrawB.Error)
	}
	decodeDrawID := func(r jsonRPCResponse) string {
		raw, _ := json.Marshal(r.Result)
		var out struct {
			StructuredContent AnnotationResult `json:"structuredContent"`
		}
		_ = json.Unmarshal(raw, &out)
		return out.StructuredContent.EntityID
	}
	idA, idB := decodeDrawID(mcpDrawA), decodeDrawID(mcpDrawB)
	if idA == "" || idB == "" || idA == idB || idA == entityID || idB == entityID {
		t.Fatalf("expected distinct server-minted annotation IDs, got operator=%q mcpA=%q mcpB=%q", entityID, idA, idB)
	}

	// Operator DELETE /cop/annotations/{id} succeeds for local annotation.
	delReq := httptest.NewRequest(http.MethodDelete, AnnotationsPrefixPath+entityID, nil)
	delRec := httptest.NewRecorder()
	srv.ServeDeleteAnnotation(delRec, delReq, context.Background())
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE local annotation status = %d, body = %s", delRec.Code, delRec.Body.String())
	}

	// Operator DELETE rejects uxs.vehicle entity ID with 403 forbidden_entity_scope.
	badDel := httptest.NewRequest(http.MethodDelete, AnnotationsPrefixPath+"boxbotix.bbops.uxs.vehicle.quadcopter.1", nil)
	badRec := httptest.NewRecorder()
	srv.ServeDeleteAnnotation(badRec, badDel, context.Background())
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("DELETE vehicle status = %d, want 403 (%s)", badRec.Code, badRec.Body.String())
	}
}

// spec: cop-director / Optional loopback-brokered copilot session adapter and push-to-talk panel
func TestCopilotBrokerDisabledByDefaultAndOpenAICompatibleMock(t *testing.T) {
	// 1. Disabled by default: zero outbound I/O, status reports disabled, session/turn return 503.
	disabledSrv, err := NewServer(Options{Org: "boxbotix", Platform: "bbops"})
	if err != nil {
		t.Fatalf("NewServer(disabled): %v", err)
	}
	stRec := httptest.NewRecorder()
	disabledSrv.ServeCopilotStatus(stRec, httptest.NewRequest(http.MethodGet, CopilotStatusPath, nil))
	if stRec.Code != http.StatusOK || !strings.Contains(stRec.Body.String(), `"enabled":false`) {
		t.Fatalf("disabled status = %d %s", stRec.Code, stRec.Body.String())
	}
	sessRec := httptest.NewRecorder()
	sessReq := httptest.NewRequest(http.MethodPost, CopilotSessionPath, nil)
	sessReq.RemoteAddr = "127.0.0.1:42000"
	disabledSrv.ServeCopilotSession(sessRec, sessReq)
	if sessRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled session status = %d, want 503", sessRec.Code)
	}

	// 2. Offline config validation catches symlink, unsupported mode, remote host without allowlist, embedded creds.
	dir := t.TempDir()
	realCfg := filepath.Join(dir, "real.json")
	_ = os.WriteFile(realCfg, []byte(`{"enabled":false}`), 0o600)
	linkCfg := filepath.Join(dir, "link.json")
	_ = os.Symlink(realCfg, linkCfg)
	if _, err := LoadCopilotConfigFile(linkCfg); err == nil {
		t.Fatal("expected LoadCopilotConfigFile to reject symlink")
	}
	for _, bad := range []CopilotConfig{
		{Enabled: true, Mode: "local-deterministic", EndpointURL: "http://127.0.0.1:9999/v1/chat/completions", Model: "m"},
		{Enabled: true, Mode: CopilotModeOpenAICompatibleHTTP, EndpointURL: "https://api.example.com/v1/chat/completions", Model: "m"},
		{Enabled: true, Mode: CopilotModeOpenAICompatibleHTTP, EndpointURL: "http://user:pass@127.0.0.1:9999/v1/chat/completions", Model: "m"},
		{Enabled: true, Mode: CopilotModeOpenAICompatibleHTTP, EndpointURL: "http://127.0.0.1:9999/v1/chat/completions", Model: "m", SessionTTLSec: 10},
	} {
		if _, err := bad.Validate(); err == nil {
			t.Fatalf("expected CopilotConfig %+v to fail Validate", bad)
		}
	}

	// 3. Enabled mock openai-compatible-http server: tests short-lived session token, valid fly_to tool call,
	// and Hard Actuation Firewall blocking an upstream "arm" tool call without exposing API key.
	const testSecret = "sk-bbops-test-secret-never-leak"
	t.Setenv("BBOPS_TEST_COPILOT_KEY", testSecret)

	var seenAuthHeader string
	round := 0
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuthHeader = r.Header.Get("Authorization")
		bodyBytes, _ := io.ReadAll(r.Body)
		round++
		w.Header().Set("Content-Type", "application/json")
		if round == 1 {
			// Emit one valid director tool call (fly_to) AND one forbidden actuation tool call (arm).
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{
						"message": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{
								{
									"id":   "call_fly",
									"type": "function",
									"function": map[string]any{
										"name":      "fly_to",
										"arguments": `{"lat":37.7749,"lon":-122.4194,"zoom_px_per_m":0.5}`,
									},
								},
								{
									"id":   "call_arm",
									"type": "function",
									"function": map[string]any{
										"name":      "arm",
										"arguments": `{"sysid":1}`,
									},
								},
								{
									"id":   "call_overwrite_ann",
									"type": "function",
									"function": map[string]any{
										"name":      "draw_annotation",
										"arguments": `{"id":"boxbotix.bbops.situational.cop.annotation.operator-owned","kind":"pin","title":"Overwrite","geometry":{"type":"Point","coordinates":[-122.42,37.77]}}`,
									},
								},
							},
						},
					},
				},
			})
			return
		}
		if !bytes.Contains(bodyBytes, []byte("Hard Actuation Firewall")) {
			t.Errorf("second round did not feed firewall refusal back to model: %s", string(bodyBytes))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]any{
						"role":    "assistant",
						"content": "Centered map on San Francisco. Vehicle arming is blocked by the Hard Actuation Firewall.",
					},
				},
			},
		})
	}))
	defer mockLLM.Close()

	clockNow := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	cfg := CopilotConfig{
		Enabled:       true,
		Mode:          CopilotModeOpenAICompatibleHTTP,
		EndpointURL:   mockLLM.URL + "/v1/chat/completions",
		Model:         "mock-analyst-1",
		APIKeyEnv:     "BBOPS_TEST_COPILOT_KEY",
		SessionTTLSec: 120,
	}
	if secrets := cfg.SecretStrings(); len(secrets) != 1 || secrets[0] != testSecret {
		t.Fatalf("SecretStrings() = %v, want [%s]", secrets, testSecret)
	}

	copilotPublishes := 0
	srv, err := NewServer(Options{
		Org:           "boxbotix",
		Platform:      "bbops",
		CopilotConfig: cfg,
		Now:           func() time.Time { return clockNow },
		PublishBatch: func(context.Context, string, [][]byte) error {
			copilotPublishes++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer(enabled): %v", err)
	}

	// Non-loopback remote addr is rejected with 403.
	remoteReq := httptest.NewRequest(http.MethodPost, CopilotSessionPath, nil)
	remoteReq.RemoteAddr = "198.51.100.10:5555"
	remoteRec := httptest.NewRecorder()
	srv.ServeCopilotSession(remoteRec, remoteReq)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback session status = %d, want 403", remoteRec.Code)
	}

	// Mint session on loopback; verify API key is NOT leaked in session response.
	okSessReq := httptest.NewRequest(http.MethodPost, CopilotSessionPath, nil)
	okSessReq.RemoteAddr = "127.0.0.1:42001"
	okSessRec := httptest.NewRecorder()
	srv.ServeCopilotSession(okSessRec, okSessReq)
	if okSessRec.Code != http.StatusOK {
		t.Fatalf("session mint failed: %d %s", okSessRec.Code, okSessRec.Body.String())
	}
	if strings.Contains(okSessRec.Body.String(), testSecret) {
		t.Fatal("session response leaked upstream API key!")
	}
	var sessBody struct {
		Session struct {
			Token string `json:"token"`
		} `json:"session"`
	}
	_ = json.Unmarshal(okSessRec.Body.Bytes(), &sessBody)

	// Missing token returns 401.
	unauthReq := httptest.NewRequest(http.MethodPost, CopilotTurnPath, strings.NewReader(`{"prompt":"fly to SF"}`))
	unauthReq.RemoteAddr = "127.0.0.1:42002"
	unauthRec := httptest.NewRecorder()
	srv.ServeCopilotTurn(unauthRec, unauthReq, context.Background())
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth turn status = %d, want 401", unauthRec.Code)
	}

	// Valid turn executes fly_to, blocks arm at firewall, and carries attribution.
	turnReq := httptest.NewRequest(http.MethodPost, CopilotTurnPath, strings.NewReader(`{"prompt":"fly to SF and arm vehicle 1"}`))
	turnReq.RemoteAddr = "127.0.0.1:42003"
	turnReq.Header.Set("Authorization", "Bearer "+sessBody.Session.Token)
	turnRec := httptest.NewRecorder()
	srv.ServeCopilotTurn(turnRec, turnReq, context.Background())
	if turnRec.Code != http.StatusOK {
		t.Fatalf("turn status = %d, body = %s", turnRec.Code, turnRec.Body.String())
	}
	if seenAuthHeader != "Bearer "+testSecret {
		t.Fatalf("upstream auth header = %q, want Bearer <testSecret>", seenAuthHeader)
	}
	var turnBody struct {
		OK             bool                  `json:"ok"`
		Reply          string                `json:"reply"`
		Actions        []CopilotActionRecord `json:"actions"`
		BlockedActions []CopilotActionRecord `json:"blocked_actions"`
		Attribution    Attribution           `json:"attribution"`
	}
	if err := json.Unmarshal(turnRec.Body.Bytes(), &turnBody); err != nil || !turnBody.OK {
		t.Fatalf("decode turn body: %v (%s)", err, turnRec.Body.String())
	}
	if len(turnBody.Actions) != 2 || turnBody.Actions[0].Tool != "fly_to" || turnBody.Actions[0].Status != "ok" ||
		turnBody.Actions[1].Tool != "draw_annotation" || turnBody.Actions[1].Status != "error" ||
		!strings.Contains(turnBody.Actions[1].Error, `unknown field "id"`) {
		t.Fatalf("actions = %+v, want [fly_to ok, draw_annotation error unknown field \"id\"]", turnBody.Actions)
	}
	if copilotPublishes != 0 {
		t.Fatalf("copilotPublishes = %d after rejected draw_annotation overwrite, want 0", copilotPublishes)
	}
	if len(turnBody.BlockedActions) != 1 || turnBody.BlockedActions[0].Tool != "arm" || turnBody.BlockedActions[0].Status != "blocked" {
		t.Fatalf("blocked_actions = %+v, want [arm blocked]", turnBody.BlockedActions)
	}
	if len(turnBody.Attribution.Feeds) == 0 {
		t.Fatal("expected non-empty attribution.feeds in copilot turn response")
	}

	// Advance clock past session TTL (120s): token must be rejected with 401.
	clockNow = clockNow.Add(121 * time.Second)
	expReq := httptest.NewRequest(http.MethodPost, CopilotTurnPath, strings.NewReader(`{"prompt":"hello"}`))
	expReq.RemoteAddr = "127.0.0.1:42004"
	expReq.Header.Set("Authorization", "Bearer "+sessBody.Session.Token)
	expRec := httptest.NewRecorder()
	srv.ServeCopilotTurn(expRec, expReq, context.Background())
	if expRec.Code != http.StatusUnauthorized {
		t.Fatalf("expired token turn status = %d, want 401", expRec.Code)
	}
}

// spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
func FuzzServeMCP(f *testing.F) {
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"arm","arguments":{}}}`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fly_to","arguments":{"lat":999,"lon":0}}}`))
	f.Add([]byte(`not-json`))
	srv, _ := NewServer(Options{Org: "boxbotix", Platform: "bbops"})
	f.Fuzz(func(t *testing.T, raw []byte) {
		req := httptest.NewRequest(http.MethodPost, MCPFrontDoorPath, bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		srv.ServeMCP(rec, req, context.Background())
		if rec.Code == http.StatusAccepted {
			return
		}
		if !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("ServeMCP emitted invalid JSON: %q", rec.Body.String())
		}
	})
}
