// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
)

const (
	defaultGraphQLTimeout = 5 * time.Second
	maxGraphQLBodyBytes   = 4 << 20

	maxAnalystLimit     = 100
	defaultAnalystLimit = 25
	maxPathSearchDepth  = 5
	maxPathSearchNodes  = 100
	defaultPathNodes    = 50
	maxNearRadiusM      = 500_000.0
)

// FeedStatus reports the read-only freshness or fallback state of an external
// COP feed layer (or unconfigured marker) included in every analyst response.
type FeedStatus struct {
	ID           string     `json:"id"`
	Type         string     `json:"type"`
	Provider     string     `json:"provider,omitempty"`
	Status       string     `json:"status"`
	LastPollAt   *time.Time `json:"last_poll_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	ContactCount int        `json:"contact_count"`
	TTLSec       *int       `json:"ttl_sec,omitempty"`
}

// FeedStatusProvider supplies current read-only feed health snapshots.
type FeedStatusProvider func(now time.Time) []FeedStatus

// Attribution accompanies every SKG analyst MCP tool response so agents and
// operators always see query timestamp, damaged entities, truncation, and
// external feed live/stale/offline/unconfigured status.
type Attribution struct {
	QueriedAt       string       `json:"queried_at"`
	DamagedEntities int          `json:"damaged_entities"`
	Truncated       bool         `json:"truncated"`
	Feeds           []FeedStatus `json:"feeds"`
}

// GraphTriple represents one triple returned by SemEngine GraphQL.
type GraphTriple struct {
	Subject    string  `json:"subject"`
	Predicate  string  `json:"predicate"`
	Object     any     `json:"object"`
	Source     string  `json:"source"`
	Timestamp  string  `json:"timestamp"`
	Confidence float64 `json:"confidence"`
}

// GraphEntityRecord is one entity returned by SemEngine GraphQL.
type GraphEntityRecord struct {
	ID      string        `json:"id"`
	Triples []GraphTriple `json:"triples"`
}

// EntitiesByPrefixResponse is the typed GraphQL entitiesByPrefix result.
type EntitiesByPrefixResponse struct {
	Entities        []GraphEntityRecord
	Total           int
	NextCursor      string
	DamagedEntities int
}

// EntitiesByPredicateResponse is the typed GraphQL entitiesByPredicate result.
type EntitiesByPredicateResponse struct {
	EntityIDs       []string
	DamagedEntities int
}

// PathSearchNode is one visited node returned by GraphQL pathSearch.
type PathSearchNode struct {
	ID    string `json:"id"`
	Depth int    `json:"depth"`
}

// PathSearchEdge is one edge along a pathSearch traversal.
type PathSearchEdge struct {
	From      string `json:"from"`
	Predicate string `json:"predicate"`
	To        string `json:"to"`
}

// PathSearchResponse is the typed GraphQL pathSearch result.
type PathSearchResponse struct {
	Entities        []PathSearchNode
	Paths           [][]PathSearchEdge
	Truncated       bool
	DamagedEntities int
}

// GraphQLQuerier defines the strictly read-only SemEngine GraphQL operations
// reachable from internal/copmcp (zero GraphQL mutations).
type GraphQLQuerier interface {
	Entity(ctx context.Context, id string) (*GraphEntityRecord, int, error)
	EntitiesByPrefix(ctx context.Context, prefix string, limit int, cursor string) (EntitiesByPrefixResponse, error)
	EntitiesByPredicate(ctx context.Context, predicate, value string, limit int) (EntitiesByPredicateResponse, error)
	PathSearch(ctx context.Context, startEntity, direction string, maxDepth, maxNodes int, predicates []string) (PathSearchResponse, error)
}

// HTTPGraphQLClient executes bounded read-only GraphQL queries against the
// local SemEngine `/graph-gateway/graphql` front door.
type HTTPGraphQLClient struct {
	endpoint string
	client   *http.Client
}

// NewHTTPGraphQLClient creates a read-only HTTP GraphQL client targeting endpoint.
func NewHTTPGraphQLClient(endpoint string, httpClient *http.Client) *HTTPGraphQLClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultGraphQLTimeout}
	}
	return &HTTPGraphQLClient{
		endpoint: strings.TrimSpace(endpoint),
		client:   httpClient,
	}
}

const (
	queryEntity = `query GetEntity($id: String!) {
  entity(id: $id) {
    kvRevision
    entity {
      id
      triples { subject predicate object source timestamp confidence }
    }
  }
}`
	queryEntitiesByPrefix = `query EntitiesByPrefix($prefix: String!, $limit: Int, $cursor: String) {
  entitiesByPrefix(prefix: $prefix, limit: $limit, cursor: $cursor) {
    entities {
      id
      triples { subject predicate object source timestamp confidence }
    }
    total
    next_cursor
  }
}`
	queryEntitiesByPredicate = `query EntitiesByPredicate($predicate: String!, $value: String, $limit: Int) {
  entitiesByPredicate(predicate: $predicate, value: $value, limit: $limit) {
    entities
  }
}`
	queryPathSearch = `query PathSearch($startEntity: String!, $direction: String!, $maxDepth: Int!, $maxNodes: Int, $predicates: [String]) {
  pathSearch(startEntity: $startEntity, direction: $direction, maxDepth: $maxDepth, maxNodes: $maxNodes, predicates: $predicates) {
    entities { id depth }
    paths { from predicate to }
    truncated
  }
}`
)

type graphqlEnvelope struct {
	Data   map[string]json.RawMessage `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
	Extensions struct {
		DamagedEntities int `json:"damagedEntities"`
	} `json:"extensions"`
}

func (c *HTTPGraphQLClient) execute(ctx context.Context, query string, variables map[string]any) (graphqlEnvelope, error) {
	if c == nil || c.endpoint == "" {
		return graphqlEnvelope{}, errors.New("copmcp: graphql endpoint not configured")
	}
	body, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return graphqlEnvelope{}, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, defaultGraphQLTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return graphqlEnvelope{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return graphqlEnvelope{}, fmt.Errorf("copmcp: graphql request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphQLBodyBytes+1))
	if err != nil {
		return graphqlEnvelope{}, fmt.Errorf("copmcp: read graphql response: %w", err)
	}
	if len(raw) > maxGraphQLBodyBytes {
		return graphqlEnvelope{}, errors.New("copmcp: graphql response exceeds 4 MiB limit")
	}

	var env graphqlEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return graphqlEnvelope{}, fmt.Errorf("copmcp: decode graphql response (HTTP %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || len(env.Errors) > 0 {
		msg := fmt.Sprintf("graphql HTTP %d", resp.StatusCode)
		if len(env.Errors) > 0 && strings.TrimSpace(env.Errors[0].Message) != "" {
			msg = env.Errors[0].Message
		}
		return env, fmt.Errorf("copmcp: %s", msg)
	}
	return env, nil
}

// Entity queries a single entity record by canonical ID.
func (c *HTTPGraphQLClient) Entity(ctx context.Context, id string) (*GraphEntityRecord, int, error) {
	env, err := c.execute(ctx, queryEntity, map[string]any{"id": id})
	if err != nil {
		return nil, env.Extensions.DamagedEntities, err
	}
	raw, ok := env.Data["entity"]
	if !ok || len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, env.Extensions.DamagedEntities, nil
	}
	var payload struct {
		Entity *GraphEntityRecord `json:"entity"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, env.Extensions.DamagedEntities, fmt.Errorf("copmcp: decode entity payload: %w", err)
	}
	return payload.Entity, env.Extensions.DamagedEntities, nil
}

// EntitiesByPrefix queries entities matching prefix with bounded limit and cursor.
func (c *HTTPGraphQLClient) EntitiesByPrefix(ctx context.Context, prefix string, limit int, cursor string) (EntitiesByPrefixResponse, error) {
	cleanPrefix := strings.TrimRight(strings.TrimSpace(prefix), ".")
	vars := map[string]any{"prefix": cleanPrefix, "limit": limit}
	if cursor != "" {
		vars["cursor"] = cursor
	}
	env, err := c.execute(ctx, queryEntitiesByPrefix, vars)
	if err != nil {
		return EntitiesByPrefixResponse{DamagedEntities: env.Extensions.DamagedEntities}, err
	}
	raw, ok := env.Data["entitiesByPrefix"]
	if !ok {
		return EntitiesByPrefixResponse{}, errors.New("copmcp: missing data.entitiesByPrefix")
	}
	var payload struct {
		Entities   []GraphEntityRecord `json:"entities"`
		Total      int                 `json:"total"`
		NextCursor string              `json:"next_cursor"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return EntitiesByPrefixResponse{}, fmt.Errorf("copmcp: decode entitiesByPrefix: %w", err)
	}
	return EntitiesByPrefixResponse{
		Entities:        payload.Entities,
		Total:           payload.Total,
		NextCursor:      payload.NextCursor,
		DamagedEntities: env.Extensions.DamagedEntities,
	}, nil
}

// EntitiesByPredicate queries entity IDs carrying predicate (optionally matching value).
func (c *HTTPGraphQLClient) EntitiesByPredicate(ctx context.Context, predicate, value string, limit int) (EntitiesByPredicateResponse, error) {
	vars := map[string]any{"predicate": predicate, "limit": limit}
	if value != "" {
		vars["value"] = value
	}
	env, err := c.execute(ctx, queryEntitiesByPredicate, vars)
	if err != nil {
		return EntitiesByPredicateResponse{DamagedEntities: env.Extensions.DamagedEntities}, err
	}
	raw, ok := env.Data["entitiesByPredicate"]
	if !ok {
		return EntitiesByPredicateResponse{}, errors.New("copmcp: missing data.entitiesByPredicate")
	}
	var payload struct {
		Entities []string `json:"entities"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return EntitiesByPredicateResponse{}, fmt.Errorf("copmcp: decode entitiesByPredicate: %w", err)
	}
	return EntitiesByPredicateResponse{
		EntityIDs:       payload.Entities,
		DamagedEntities: env.Extensions.DamagedEntities,
	}, nil
}

// PathSearch traverses bounded graph paths from startEntity.
func (c *HTTPGraphQLClient) PathSearch(ctx context.Context, startEntity, direction string, maxDepth, maxNodes int, predicates []string) (PathSearchResponse, error) {
	vars := map[string]any{
		"startEntity": startEntity,
		"direction":   direction,
		"maxDepth":    maxDepth,
		"maxNodes":    maxNodes,
	}
	if len(predicates) > 0 {
		vars["predicates"] = predicates
	}
	env, err := c.execute(ctx, queryPathSearch, vars)
	if err != nil {
		return PathSearchResponse{DamagedEntities: env.Extensions.DamagedEntities}, err
	}
	raw, ok := env.Data["pathSearch"]
	if !ok {
		return PathSearchResponse{}, errors.New("copmcp: missing data.pathSearch")
	}
	var payload struct {
		Entities  []PathSearchNode   `json:"entities"`
		Paths     [][]PathSearchEdge `json:"paths"`
		Truncated bool               `json:"truncated"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return PathSearchResponse{}, fmt.Errorf("copmcp: decode pathSearch: %w", err)
	}
	return PathSearchResponse{
		Entities:        payload.Entities,
		Paths:           payload.Paths,
		Truncated:       payload.Truncated,
		DamagedEntities: env.Extensions.DamagedEntities,
	}, nil
}

// BBoxFilter filters entities to a WGS-84 latitude/longitude bounding box.
type BBoxFilter struct {
	MinLat float64 `json:"min_lat"`
	MaxLat float64 `json:"max_lat"`
	MinLon float64 `json:"min_lon"`
	MaxLon float64 `json:"max_lon"`
}

// NearFilter filters entities within RadiusM meters of (Lat, Lon).
type NearFilter struct {
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	RadiusM float64 `json:"radius_m"`
}

func validateSpatialFilters(bbox *BBoxFilter, near *NearFilter) error {
	if bbox != nil {
		if !isFinite(bbox.MinLat) || !isFinite(bbox.MaxLat) || !isFinite(bbox.MinLon) || !isFinite(bbox.MaxLon) {
			return errors.New("bbox coordinates must be finite")
		}
		if bbox.MinLat < -90 || bbox.MaxLat > 90 || bbox.MinLat > bbox.MaxLat {
			return errors.New("bbox latitude bounds invalid")
		}
		if bbox.MinLon < -180 || bbox.MaxLon > 180 || bbox.MinLon > bbox.MaxLon {
			return errors.New("bbox longitude bounds invalid")
		}
	}
	if near != nil {
		if !isFinite(near.Lat) || near.Lat < -90 || near.Lat > 90 {
			return errors.New("near.lat out of [-90, 90]")
		}
		if !isFinite(near.Lon) || near.Lon < -180 || near.Lon > 180 {
			return errors.New("near.lon out of [-180, 180]")
		}
		if !isFinite(near.RadiusM) || near.RadiusM <= 0 || near.RadiusM > maxNearRadiusM {
			return fmt.Errorf("near.radius_m must be in (0, %.0f]", maxNearRadiusM)
		}
	}
	return nil
}

func validateFreshnessFilter(raw string) (string, error) {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	if trimmed == "" {
		return "all", nil
	}
	switch trimmed {
	case "all", "live", "stale":
		return trimmed, nil
	default:
		return "", fmt.Errorf("freshness %q must be one of all, live, stale", raw)
	}
}

// AnalystEntity is the normalized entity summary returned by MCP analyst tools,
// carrying explicit source and staleness metadata.
type AnalystEntity struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	Title      string         `json:"title,omitempty"`
	Category   string         `json:"category,omitempty"`
	Lat        *float64       `json:"lat,omitempty"`
	Lon        *float64       `json:"lon,omitempty"`
	AltM       *float64       `json:"alt_m,omitempty"`
	DistanceM  *float64       `json:"distance_m,omitempty"`
	Source     string         `json:"source,omitempty"`
	ObservedAt string         `json:"observed_at,omitempty"`
	AgeSec     *float64       `json:"age_sec,omitempty"`
	FeedStatus string         `json:"feed_status"`
	Stale      bool           `json:"stale"`
	Predicates map[string]any `json:"predicates,omitempty"`
}

func summarizeEntity(rec GraphEntityRecord, now time.Time) AnalystEntity {
	byPred := make(map[string]GraphTriple, len(rec.Triples))
	preds := make(map[string]any, len(rec.Triples))
	for _, tr := range rec.Triples {
		byPred[tr.Predicate] = tr
		preds[tr.Predicate] = tr.Object
	}

	kind := classifyEntityKind(rec.ID, byPred)
	ent := AnalystEntity{
		ID:         rec.ID,
		Kind:       kind,
		FeedStatus: "unknown",
		Predicates: preds,
	}

	if title, ok := stringObj(byPred["dcterms.title"].Object); ok {
		ent.Title = title
	} else if title, ok := stringObj(byPred["dc.terms.title"].Object); ok {
		ent.Title = title
	}
	if cat, ok := stringObj(byPred[copvocab.PredicateContactCategory].Object); ok {
		ent.Category = cat
	} else if annKind, ok := stringObj(byPred[copvocab.PredicateAnnotationKind].Object); ok {
		ent.Category = annKind
	} else if domain, ok := stringObj(byPred["uxs.domain.kind"].Object); ok {
		ent.Category = domain
	}

	if lat, ok := floatObj(byPred["geo.location.latitude"].Object); ok {
		if lon, okLon := floatObj(byPred["geo.location.longitude"].Object); okLon {
			ent.Lat = &lat
			ent.Lon = &lon
		}
	}
	if alt, ok := floatObj(byPred["geo.location.altitude"].Object); ok {
		ent.AltM = &alt
	}

	ent.Source = firstNonEmpty(
		stringVal(byPred[copvocab.PredicateProvenanceSource].Object),
		stringVal(byPred[copvocab.PredicateSourceProvider].Object),
		stringVal(byPred[copvocab.PredicateAnnotationAuthor].Object),
		firstTripleSource(rec.Triples),
	)

	observedTime, observedRaw := resolveObservedTime(byPred, rec.Triples)
	if observedRaw != "" {
		ent.ObservedAt = observedRaw
	}
	if !observedTime.IsZero() {
		age := now.Sub(observedTime).Seconds()
		if age < 0 {
			age = 0
		}
		ent.AgeSec = &age
	}

	ent.FeedStatus, ent.Stale = evaluateEntityFreshness(kind, byPred, observedTime, now)
	return ent
}

func classifyEntityKind(id string, byPred map[string]GraphTriple) string {
	parts := strings.Split(id, ".")
	if len(parts) == 6 && parts[2] == "uxs" && parts[3] == "vehicle" {
		return "uxs-vehicle"
	}
	if _, ok := byPred[copvocab.PredicateAnnotationKind]; ok || (len(parts) == 6 && parts[3] == "cop" && parts[4] == "annotation") {
		return "annotation"
	}
	if len(parts) == 6 && (parts[3] == "cop" || parts[2] == "cop") {
		return "external-contact"
	}
	for pred := range byPred {
		if strings.HasPrefix(pred, "cop.") {
			return "external-contact"
		}
	}
	return "generic"
}

func resolveObservedTime(byPred map[string]GraphTriple, triples []GraphTriple) (time.Time, string) {
	for _, pred := range []string{
		copvocab.PredicateSourceObservedAt,
		copvocab.PredicateTimeObserved,
		copvocab.PredicateAnnotationUpdatedAt,
		copvocab.PredicateAnnotationCreatedAt,
	} {
		if raw, ok := stringObj(byPred[pred].Object); ok {
			if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil && !ts.IsZero() {
				return ts.UTC(), ts.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	var latest time.Time
	for _, tr := range triples {
		if ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(tr.Timestamp)); err == nil && ts.After(latest) {
			latest = ts.UTC()
		}
	}
	if !latest.IsZero() {
		return latest, latest.Format(time.RFC3339Nano)
	}
	return time.Time{}, ""
}

func evaluateEntityFreshness(kind string, byPred map[string]GraphTriple, observed time.Time, now time.Time) (string, bool) {
	if kind == "annotation" {
		return "live", false
	}
	if explicitStale, ok := byPred[copvocab.PredicateSourceStale].Object.(bool); ok && explicitStale {
		return "stale", true
	}
	if rawStatus, ok := stringObj(byPred[copvocab.PredicateFeedStatus].Object); ok {
		switch rawStatus {
		case copvocab.FeedStatusStale, copvocab.FeedStatusDisconnected:
			return rawStatus, true
		case copvocab.FeedStatusLive, copvocab.FeedStatusDegraded:
			// Still verify explicit expiry / TTL below.
		}
	}
	if expRaw, ok := stringObj(byPred[copvocab.PredicateTimeExpires].Object); ok {
		if exp, err := time.Parse(time.RFC3339Nano, expRaw); err == nil && !exp.IsZero() && !now.Before(exp) {
			return "stale", true
		}
	}
	if ttl, ok := floatObj(byPred[copvocab.PredicateSourceTTLSec].Object); ok && ttl >= 0 && !observed.IsZero() {
		if now.Sub(observed).Seconds() > ttl {
			return "stale", true
		}
		return "live", false
	}
	if kind == "uxs-vehicle" && !observed.IsZero() {
		thresholdSec := 4.0
		if tier, ok := stringObj(byPred["uxs.link.tier"].Object); ok && tier == "mesh-supervisory" {
			thresholdSec = 11.0
		}
		if now.Sub(observed).Seconds() > thresholdSec {
			return "stale", true
		}
		return "live", false
	}
	if rawStatus, ok := stringObj(byPred[copvocab.PredicateFeedStatus].Object); ok {
		return rawStatus, rawStatus == copvocab.FeedStatusStale || rawStatus == copvocab.FeedStatusDisconnected
	}
	if !observed.IsZero() {
		return "live", false
	}
	return "unknown", false
}

func matchesEntityFilters(ent *AnalystEntity, bbox *BBoxFilter, near *NearFilter, freshness string) bool {
	if freshness == "live" && (ent.Stale || ent.FeedStatus != "live") {
		return false
	}
	if freshness == "stale" && !ent.Stale {
		return false
	}
	if bbox != nil {
		if ent.Lat == nil || ent.Lon == nil {
			return false
		}
		if *ent.Lat < bbox.MinLat || *ent.Lat > bbox.MaxLat || *ent.Lon < bbox.MinLon || *ent.Lon > bbox.MaxLon {
			return false
		}
	}
	if near != nil {
		if ent.Lat == nil || ent.Lon == nil {
			return false
		}
		dist := copvocab.HaversineMeters(near.Lat, near.Lon, *ent.Lat, *ent.Lon)
		if dist > near.RadiusM {
			return false
		}
		ent.DistanceM = &dist
	}
	return true
}

func stringObj(v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(s)
	return trimmed, trimmed != ""
}

func stringVal(v any) string {
	s, _ := stringObj(v)
	return s
}

func floatObj(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, isFinite(n)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil && isFinite(f)
	default:
		return 0, false
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstTripleSource(triples []GraphTriple) string {
	for _, tr := range triples {
		if strings.TrimSpace(tr.Source) != "" {
			return strings.TrimSpace(tr.Source)
		}
	}
	return ""
}
