// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copfeeds

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// spec: cop-director / Read-only MCP COP analyst and viewport director surface with hard actuation firewall
func TestServiceFeedStatusesTransitions(t *testing.T) {
	dir := t.TempDir()
	geoPath := filepath.Join(dir, "zones.geojson")
	if err := os.WriteFile(geoPath, []byte(`{"type":"FeatureCollection","features":[{"type":"Feature","id":"z1","geometry":{"type":"Point","coordinates":[-122.4,37.7]},"properties":{"name":"Zone 1"}}]}`), 0o600); err != nil {
		t.Fatalf("write geojson: %v", err)
	}
	ttl := 10
	svc, err := NewService(ServiceOptions{
		Org:      "boxbotix",
		Platform: "bbops",
		Feeds: []FeedConfig{
			{
				ID:       "local-zones",
				Type:     FeedTypeStaticGeoJSON,
				FilePath: geoPath,
				TTLSec:   &ttl,
			},
		},
		PublishBatch: func(context.Context, string, [][]byte) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Before any poll succeeds, feed reports offline.
	before := svc.FeedStatuses(time.Now().UTC())
	if len(before) != 1 || before[0].Status != "offline" {
		t.Fatalf("before poll statuses = %+v, want offline", before)
	}

	// After a successful poll, feed reports live within TTL and stale past TTL.
	if err := svc.PollOnce(context.Background()); err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	now := time.Now().UTC()
	live := svc.FeedStatuses(now)
	if len(live) != 1 || live[0].Status != "live" || live[0].ContactCount != 1 || live[0].LastPollAt == nil {
		t.Fatalf("live statuses = %+v, want live with 1 contact", live)
	}
	stale := svc.FeedStatuses(now.Add(15 * time.Second))
	if len(stale) != 1 || stale[0].Status != "stale" {
		t.Fatalf("stale statuses = %+v, want stale past 10s TTL", stale)
	}

	// Removing the file causes a poll error -> stale within TTL, offline past TTL.
	if err := os.Remove(geoPath); err != nil {
		t.Fatalf("remove geojson: %v", err)
	}
	if err := svc.PollOnce(context.Background()); err == nil {
		t.Fatal("expected PollOnce error after removing file")
	}
	degraded := svc.FeedStatuses(time.Now().UTC())
	if len(degraded) != 1 || degraded[0].Status != "stale" || degraded[0].LastError == "" {
		t.Fatalf("degraded statuses = %+v, want stale with last_error", degraded)
	}
	offline := svc.FeedStatuses(time.Now().UTC().Add(15 * time.Second))
	if len(offline) != 1 || offline[0].Status != "offline" {
		t.Fatalf("offline statuses = %+v, want offline past TTL with error", offline)
	}
}
