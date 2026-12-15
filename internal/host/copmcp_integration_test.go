// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package host

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boxbotix/bbops/internal/copmcp"
	"github.com/boxbotix/bbops/internal/copvocab"
)

// spec: host-runtime / Optional Copilot configuration validation, annotation projection wiring, and COP director HTTP routes
// spec: cop-director / Tactical geo-whiteboard annotation vocabulary, persistence, and deletion
// spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
func TestCOPDirectorAnnotationsMCPSSEAndOfflineBootIntegration(t *testing.T) {
	// 1. Pre-ready middleware gate returns 503 on /cop/* without SPA fallback.
	uiDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<!doctype html><html><body>SPA</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	dummySrv, err := copmcp.NewServer(copmcp.Options{Org: "boxbotix", Platform: "bbops"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	mw, err := NewUIMiddleware(uiDir, func() bool { return false }, WebSocketProxyRoutes{
		COPMCP: dummySrv,
	})
	if err != nil {
		t.Fatalf("NewUIMiddleware: %v", err)
	}
	preHandler := mw(http.NotFoundHandler())
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, copmcp.MCPFrontDoorPath},
		{http.MethodPost, copmcp.AnnotationsFrontDoorPath},
		{http.MethodGet, copmcp.DirectorEventsPath},
		{http.MethodGet, copmcp.CopilotStatusPath},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:8080"+tc.path, nil)
		preHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "<html") {
			t.Fatalf("pre-ready %s %s = %d %q, want 503 NOT READY without SPA fallback", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		evilRec := httptest.NewRecorder()
		evilReq := httptest.NewRequest(tc.method, "http://evil.example:8080"+tc.path, nil)
		preHandler.ServeHTTP(evilRec, evilReq)
		if evilRec.Code != http.StatusForbidden {
			t.Fatalf("pre-ready DNS-rebinding %s %s = %d %q, want 403", tc.method, tc.path, evilRec.Code, evilRec.Body.String())
		}
	}

	// 2. Zero-flag ephemeral boot with real NATS/JetStream + GraphQL + projection.MutationClient.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rt, err := StartEphemeral(ctx, Options{
		DataDir: t.TempDir(),
		UIDir:   uiDir,
		Version: "test-m4-4",
	}, 3)
	if err != nil {
		t.Fatalf("StartEphemeral: %v", err)
	}
	if err := rt.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	baseURL := rt.Endpoints().HTTPBaseURL
	client := &http.Client{Timeout: 5 * time.Second}

	// Copilot disabled cleanly on default offline boot.
	statusResp, err := client.Get(baseURL + copmcp.CopilotStatusPath)
	if err != nil {
		t.Fatalf("GET /cop/copilot/status: %v", err)
	}
	var statusBody map[string]any
	_ = json.NewDecoder(statusResp.Body).Decode(&statusBody)
	_ = statusResp.Body.Close()
	if statusResp.StatusCode != http.StatusOK || statusBody["enabled"] != false {
		t.Fatalf("/cop/copilot/status = %d %+v, want 200 enabled=false", statusResp.StatusCode, statusBody)
	}

	// Cross-origin POST /cop/annotations fails closed with 403.
	xorigReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+copmcp.AnnotationsFrontDoorPath, strings.NewReader(`{}`))
	xorigReq.Header.Set("Origin", "https://evil.example")
	xorigResp, err := client.Do(xorigReq)
	if err != nil {
		t.Fatalf("cross-origin POST: %v", err)
	}
	_ = xorigResp.Body.Close()
	if xorigResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin POST /cop/annotations = %d, want 403", xorigResp.StatusCode)
	}

	// Create tactical measure annotation via POST /cop/annotations and verify it materializes in ENTITY_STATES + MCP query.
	createPayload := `{
		"kind": "measure",
		"title": "Harbor Measure",
		"role": "range-bearing",
		"geometry": {"type":"LineString","coordinates":[[-122.4194,37.7749],[-122.4094,37.7749]]}
	}`
	createResp, err := client.Post(baseURL+copmcp.AnnotationsFrontDoorPath, "application/json", strings.NewReader(createPayload))
	if err != nil {
		t.Fatalf("POST /cop/annotations: %v", err)
	}
	var created struct {
		OK     bool                    `json:"ok"`
		Result copmcp.AnnotationResult `json:"result"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&created)
	_ = createResp.Body.Close()
	if createResp.StatusCode != http.StatusOK || !created.OK || !copvocab.IsLocalAnnotationEntityID(rt.Platform().Org, rt.Platform().Platform, created.Result.EntityID) {
		t.Fatalf("create annotation failed: status=%d body=%+v", createResp.StatusCode, created)
	}
	annEntityID := created.Result.EntityID

	// Wait until MCP query_entities_by_prefix sees the persisted annotation via real SemEngine GraphQL.
	annPrefix := rt.Platform().Org + "." + rt.Platform().Platform + ".situational.cop.annotation."
	deadline := time.Now().Add(10 * time.Second)
	foundAnnotation := false
	var lastMCPRaw string
	for time.Now().Before(deadline) {
		mcpReq := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"query_entities_by_prefix","arguments":{"prefix":"` + annPrefix + `","limit":10}}}`
		resp, postErr := client.Post(baseURL+copmcp.MCPFrontDoorPath, "application/json", strings.NewReader(mcpReq))
		if postErr == nil {
			var rawBuf strings.Builder
			_, _ = bufio.NewReader(resp.Body).WriteTo(&rawBuf)
			_ = resp.Body.Close()
			lastMCPRaw = rawBuf.String()
			var env struct {
				Result struct {
					StructuredContent struct {
						Entities    []copmcp.AnalystEntity `json:"entities"`
						Attribution copmcp.Attribution     `json:"attribution"`
					} `json:"structuredContent"`
				} `json:"result"`
			}
			decErr := json.Unmarshal([]byte(lastMCPRaw), &env)
			if decErr == nil && len(env.Result.StructuredContent.Attribution.Feeds) > 0 {
				for _, ent := range env.Result.StructuredContent.Entities {
					if ent.ID == annEntityID && ent.Kind == "annotation" && ent.Title == "Harbor Measure" {
						foundAnnotation = true
						break
					}
				}
			}
		}
		if foundAnnotation {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !foundAnnotation {
		t.Fatalf("MCP query_entities_by_prefix did not observe persisted annotation %q within 10s; last response=%s", annEntityID, lastMCPRaw)
	}

	// Subscribe to GET /cop/director/events SSE, invoke fly_to via POST /cop/mcp, verify SSE delivery.
	sseCtx, sseCancel := context.WithCancel(ctx)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+copmcp.DirectorEventsPath, nil)
	sseClient := &http.Client{}
	sseResp, err := sseClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /cop/director/events: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()
	sseReader := bufio.NewReader(sseResp.Body)
	firstLine, err := sseReader.ReadString('\n')
	if err != nil || !strings.HasPrefix(firstLine, ": connected") {
		t.Fatalf("SSE handshake line = %q err=%v", firstLine, err)
	}

	flyResp, err := client.Post(baseURL+copmcp.MCPFrontDoorPath, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fly_to","arguments":{"lat":37.7749,"lon":-122.4194,"zoom_px_per_m":0.25}}}`))
	if err != nil {
		t.Fatalf("POST fly_to: %v", err)
	}
	_ = flyResp.Body.Close()

	var sseData string
	for i := 0; i < 10; i++ {
		l, rErr := sseReader.ReadString('\n')
		if rErr != nil {
			t.Fatalf("read SSE directive: %v", rErr)
		}
		if strings.HasPrefix(l, "data: ") {
			sseData = strings.TrimSpace(strings.TrimPrefix(l, "data: "))
			break
		}
	}
	if !strings.Contains(sseData, `"kind":"flyTo"`) {
		t.Fatalf("SSE payload = %q, want flyTo directive", sseData)
	}

	// Operator revision-fenced DELETE /cop/annotations/{id} removes the annotation cleanly.
	delReq, _ := http.NewRequestWithContext(ctx, http.MethodDelete, baseURL+copmcp.AnnotationsPrefixPath+annEntityID, nil)
	delResp, err := client.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE annotation: %v", err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE annotation status = %d, want 200", delResp.StatusCode)
	}

	// Confirm the deleted annotation actually disappeared from ENTITY_STATES via MCP query.
	deleteDeadline := time.Now().Add(5 * time.Second)
	annotationGone := false
	for time.Now().Before(deleteDeadline) {
		mcpReq := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"query_entities_by_prefix","arguments":{"prefix":"` + annPrefix + `","limit":10}}}`
		resp, postErr := client.Post(baseURL+copmcp.MCPFrontDoorPath, "application/json", strings.NewReader(mcpReq))
		if postErr == nil {
			var env struct {
				Result struct {
					StructuredContent struct {
						Entities []copmcp.AnalystEntity `json:"entities"`
					} `json:"structuredContent"`
				} `json:"result"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&env)
			_ = resp.Body.Close()
			stillPresent := false
			for _, ent := range env.Result.StructuredContent.Entities {
				if ent.ID == annEntityID {
					stillPresent = true
					break
				}
			}
			if !stillPresent {
				annotationGone = true
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !annotationGone {
		t.Fatalf("deleted annotation %q still returned by query_entities_by_prefix after DELETE", annEntityID)
	}

	// Non-annotation delete is refused with 403.
	badDelReq, _ := http.NewRequestWithContext(ctx, http.MethodDelete, baseURL+copmcp.AnnotationsPrefixPath+"boxbotix.bbops.uxs.vehicle.quadcopter.1", nil)
	badDelResp, err := client.Do(badDelReq)
	if err != nil {
		t.Fatalf("DELETE vehicle: %v", err)
	}
	_ = badDelResp.Body.Close()
	if badDelResp.StatusCode != http.StatusForbidden {
		t.Fatalf("DELETE vehicle status = %d, want 403", badDelResp.StatusCode)
	}

	// Runtime.Stop disconnects active SSE clients cleanly without hanging, and SSE stream reaches EOF.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer stopCancel()
	if err := rt.Stop(stopCtx); err != nil {
		t.Fatalf("Runtime.Stop with active SSE client: %v", err)
	}
	sseClosed := make(chan error, 1)
	go func() {
		for {
			_, rErr := sseReader.ReadString('\n')
			if rErr != nil {
				sseClosed <- rErr
				return
			}
		}
	}()
	select {
	case rErr := <-sseClosed:
		if rErr == nil {
			t.Fatal("expected SSE stream error/EOF after Runtime.Stop")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SSE reader did not observe stream close after Runtime.Stop")
	}
}
