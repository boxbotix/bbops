// SPDX-License-Identifier: MIT
// Copyright (c) 2026 boxbotix

package copmcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/boxbotix/bbops/internal/copvocab"
	semtypes "github.com/c360studio/semengine/pkg/types"
)

const (
	// MCPFrontDoorPath is the read-only + viewport/annotation MCP JSON-RPC 2.0 endpoint.
	MCPFrontDoorPath = "/cop/mcp"
	// DirectorEventsPath is the viewport-only SSE directive endpoint.
	DirectorEventsPath = "/cop/director/events"
	// MaxMCPBodyBytes caps inbound JSON-RPC 2.0 POST /cop/mcp requests at 64 KiB.
	MaxMCPBodyBytes = 64 * 1024

	mcpProtocolVersion = "2025-03-26"
	mcpServerName      = "bbops-cop-director"

	// Closed 8-tool MCP catalog: 3 SKG analyst tools + 5 view/whiteboard tools.
	ToolQueryEntitiesByPrefix    = "query_entities_by_prefix"
	ToolQueryEntitiesByPredicate = "query_entities_by_predicate"
	ToolQueryPathSearch          = "query_path_search"
	ToolFlyTo                    = "fly_to"
	ToolTetherEntity             = "tether_entity"
	ToolToggleLayer              = "toggle_layer"
	ToolSetOpticsPreset          = "set_optics_preset"
	ToolDrawAnnotation           = "draw_annotation"

	jsonRPCParseError         = -32700
	jsonRPCInvalidRequest     = -32600
	jsonRPCMethodNotFound     = -32601
	jsonRPCInvalidParams      = -32602
	jsonRPCInternalError      = -32603
	jsonRPCActuationForbidden = -32001
)

// Options configures a firewalled COP MCP & director Server.
type Options struct {
	Org           string
	Platform      string
	Version       string
	GraphQL       GraphQLQuerier
	FeedStatuses  FeedStatusProvider
	PublishBatch  BatchPublishFunc
	Mutations     EntityDeleter
	CopilotConfig CopilotConfig
	Logger        *slog.Logger
	Now           func() time.Time
}

// Server serves POST /cop/mcp (closed 8-tool MCP JSON-RPC 2.0 catalog),
// GET /cop/director/events (viewport-only SSE), /cop/annotations operator CRUD,
// and opt-in /cop/copilot/* loopback session broker.
type Server struct {
	org          string
	platform     string
	version      string
	graphql      GraphQLQuerier
	feedStatuses FeedStatusProvider
	publishBatch BatchPublishFunc
	mutations    EntityDeleter
	director     *DirectorBus
	copilot      *copilotBroker
	logger       *slog.Logger
	now          func() time.Time
}

// NewServer validates opts and constructs a Server with zero actuation dependencies.
func NewServer(opts Options) (*Server, error) {
	if strings.TrimSpace(opts.Org) == "" {
		return nil, errors.New("copmcp: empty org")
	}
	if strings.TrimSpace(opts.Platform) == "" {
		return nil, errors.New("copmcp: empty platform")
	}
	resolvedCopilot, err := opts.CopilotConfig.Validate()
	if err != nil {
		return nil, err
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "dev"
	}

	s := &Server{
		org:          opts.Org,
		platform:     opts.Platform,
		version:      version,
		graphql:      opts.GraphQL,
		feedStatuses: opts.FeedStatuses,
		publishBatch: opts.PublishBatch,
		mutations:    opts.Mutations,
		director:     NewDirectorBus(nowFn),
		logger:       logger,
		now:          nowFn,
	}
	s.copilot = newCopilotBroker(resolvedCopilot, s, nowFn)
	return s, nil
}

// Director returns the viewport-only SSE DirectorBus.
func (s *Server) Director() *DirectorBus {
	return s.director
}

// ToolDefinition describes one MCP tool entry returned by tools/list and
// passed as tool schema to the optional openai-compatible-http Copilot backend.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ToolDefinitions returns the closed 8-tool MCP catalog (3 analyst + 5 director/whiteboard).
func (s *Server) ToolDefinitions() []ToolDefinition {
	bboxSchema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"min_lat", "max_lat", "min_lon", "max_lon"},
		"properties": map[string]any{
			"min_lat": map[string]any{"type": "number", "minimum": -90, "maximum": 90},
			"max_lat": map[string]any{"type": "number", "minimum": -90, "maximum": 90},
			"min_lon": map[string]any{"type": "number", "minimum": -180, "maximum": 180},
			"max_lon": map[string]any{"type": "number", "minimum": -180, "maximum": 180},
		},
	}
	nearSchema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"lat", "lon", "radius_m"},
		"properties": map[string]any{
			"lat":      map[string]any{"type": "number", "minimum": -90, "maximum": 90},
			"lon":      map[string]any{"type": "number", "minimum": -180, "maximum": 180},
			"radius_m": map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": maxNearRadiusM},
		},
	}
	freshnessSchema := map[string]any{
		"type": "string",
		"enum": []string{"all", "live", "stale"},
	}

	return []ToolDefinition{
		{
			Name:        ToolQueryEntitiesByPrefix,
			Description: "Query SKG entities by canonical ID prefix with optional per-page spatial (bbox/near) and freshness filters and feed-staleness attribution; follow next_cursor when attribution.truncated is true.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"prefix"},
				"properties": map[string]any{
					"prefix":    map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
					"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": maxAnalystLimit},
					"cursor":    map[string]any{"type": "string", "maxLength": 256},
					"bbox":      bboxSchema,
					"near":      nearSchema,
					"freshness": freshnessSchema,
				},
			},
		},
		{
			Name:        ToolQueryEntitiesByPredicate,
			Description: "Query SKG entities carrying a canonical predicate (uxs.*, cop.*, geo.*, dcterms.*) with optional value and per-page spatial/freshness filters; attribution.truncated indicates additional pages.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"predicate"},
				"properties": map[string]any{
					"predicate": map[string]any{"type": "string", "minLength": 3, "maxLength": 128},
					"value":     map[string]any{"type": "string", "maxLength": 256},
					"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": maxAnalystLimit},
					"bbox":      bboxSchema,
					"near":      nearSchema,
					"freshness": freshnessSchema,
				},
			},
		},
		{
			Name:        ToolQueryPathSearch,
			Description: "Run bounded multi-hop SKG pathSearch traversal from a canonical entity ID with feed-staleness attribution.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"start_entity", "direction", "max_depth"},
				"properties": map[string]any{
					"start_entity": map[string]any{"type": "string", "minLength": 5, "maxLength": 256},
					"direction":    map[string]any{"type": "string", "enum": []string{"outgoing", "incoming", "both"}},
					"max_depth":    map[string]any{"type": "integer", "minimum": 1, "maximum": maxPathSearchDepth},
					"max_nodes":    map[string]any{"type": "integer", "minimum": 1, "maximum": maxPathSearchNodes},
					"predicates":   map[string]any{"type": "array", "maxItems": 16, "items": map[string]any{"type": "string"}},
				},
			},
		},
		{
			Name:        ToolFlyTo,
			Description: "Move the operator COP viewport camera to WGS-84 coordinates (view-only; never actuates vehicles).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"lat", "lon"},
				"properties": map[string]any{
					"lat":           map[string]any{"type": "number", "minimum": -90, "maximum": 90},
					"lon":           map[string]any{"type": "number", "minimum": -180, "maximum": 180},
					"zoom_px_per_m": map[string]any{"type": "number", "minimum": minZoomPxPerM, "maximum": maxZoomPxPerM},
					"bearing_deg":   map[string]any{"type": "number", "minimum": -180, "maximum": 180},
					"pitch_deg":     map[string]any{"type": "number", "minimum": minPitchDeg, "maximum": maxPitchDeg},
				},
			},
		},
		{
			Name:        ToolTetherEntity,
			Description: "Tether or untether the COP viewport camera to a canonical entity ID (view-only; never actuates vehicles).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"entity_id":    map[string]any{"type": []string{"string", "null"}},
					"chase_lock":   map[string]any{"type": "boolean"},
					"cockpit_lock": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        ToolToggleLayer,
			Description: "Toggle visibility of a COP map layer (vehicles, contacts, trails, grid, alerts, annotations).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"layer"},
				"properties": map[string]any{
					"layer":   map[string]any{"type": "string", "enum": []string{"vehicles", "contacts", "trails", "grid", "alerts", "annotations"}},
					"enabled": map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        ToolSetOpticsPreset,
			Description: "Switch the COP viewport sensor optics shader preset (normal, nvg, flir, noir) and optional ramp/contrast/gain.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"preset"},
				"properties": map[string]any{
					"preset":    map[string]any{"type": "string", "enum": []string{"normal", "nvg", "flir", "noir"}},
					"flir_ramp": map[string]any{"type": "string", "enum": []string{"white-hot", "black-hot", "ironbow"}},
					"contrast":  map[string]any{"type": "number", "minimum": minOpticsGain, "maximum": maxOpticsGain},
					"gain":      map[string]any{"type": "number", "minimum": minOpticsGain, "maximum": maxOpticsGain},
				},
			},
		},
		{
			Name:        ToolDrawAnnotation,
			Description: "Create a new tactical geo-whiteboard polygon, polyline, pin, or range/bearing measure annotation in ENTITY_STATES with a server-assigned ID.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"kind", "title", "geometry"},
				"properties": map[string]any{
					"kind":     map[string]any{"type": "string", "enum": []string{"polygon", "polyline", "pin", "measure"}},
					"title":    map[string]any{"type": "string", "minLength": 1, "maxLength": copvocab.MaxAnnotationTitleBytes},
					"role":     map[string]any{"type": "string", "maxLength": copvocab.MaxAnnotationRoleBytes},
					"notes":    map[string]any{"type": "string", "maxLength": copvocab.MaxAnnotationNotesBytes},
					"geometry": map[string]any{"type": "object"},
				},
			},
		},
	}
}

// ToolError represents a typed refusal or validation failure from CallTool.
type ToolError struct {
	Code    int
	Reason  string
	Message string
}

func (e *ToolError) Error() string {
	return e.Message
}

// IsForbiddenActuationTool reports whether name looks like a vehicle actuation
// or MAVLink command verb blocked by the Hard Actuation Firewall.
func IsForbiddenActuationTool(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	exact := map[string]bool{
		"arm":                           true,
		"disarm":                        true,
		"command_long":                  true,
		"set_position_target_local_ned": true,
		"teleop":                        true,
		"set_mode":                      true,
		"do_set_mode":                   true,
		"takeoff":                       true,
		"land":                          true,
		"rtl":                           true,
		"return_to_launch":              true,
		"hold_position":                 true,
		"nav_loiter_unlim":              true,
		"send_command":                  true,
		"submit_command":                true,
		"submit_teleop":                 true,
		"actuate":                       true,
		"vehicle_command":               true,
		"mavlink_send":                  true,
	}
	if exact[lower] {
		return true
	}
	for _, token := range []string{
		"command_long", "set_position_target", "teleop", "arm_disarm",
		"actuat", "mavlink", "control/", "disarm", "takeoff",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// CallTool executes one of the 8 closed MCP tools through the Hard Actuation
// Firewall, returning a JSON-serializable structured result or a typed *ToolError.
func (s *Server) CallTool(ctx context.Context, name string, rawArgs json.RawMessage, author string) (any, error) {
	trimmedName := strings.TrimSpace(name)
	if IsForbiddenActuationTool(trimmedName) {
		return nil, &ToolError{
			Code:    jsonRPCActuationForbidden,
			Reason:  "actuation_forbidden",
			Message: fmt.Sprintf("tool %q blocked by Hard Actuation Firewall: vehicle actuation is restricted to the human GCS Vehicle control panel", trimmedName),
		}
	}
	if len(bytes.TrimSpace(rawArgs)) == 0 {
		rawArgs = json.RawMessage(`{}`)
	}

	switch trimmedName {
	case ToolQueryEntitiesByPrefix:
		return s.callQueryEntitiesByPrefix(ctx, rawArgs)
	case ToolQueryEntitiesByPredicate:
		return s.callQueryEntitiesByPredicate(ctx, rawArgs)
	case ToolQueryPathSearch:
		return s.callQueryPathSearch(ctx, rawArgs)
	case ToolFlyTo:
		return s.callFlyTo(rawArgs)
	case ToolTetherEntity:
		return s.callTetherEntity(rawArgs)
	case ToolToggleLayer:
		return s.callToggleLayer(rawArgs)
	case ToolSetOpticsPreset:
		return s.callSetOpticsPreset(rawArgs)
	case ToolDrawAnnotation:
		return s.callDrawAnnotation(ctx, rawArgs, author)
	default:
		return nil, &ToolError{
			Code:    jsonRPCInvalidParams,
			Reason:  "unknown_tool",
			Message: fmt.Sprintf("unknown MCP tool %q (closed 8-tool catalog)", trimmedName),
		}
	}
}

func (s *Server) buildAttribution(now time.Time, damaged int, truncated bool) Attribution {
	var feeds []FeedStatus
	if s.feedStatuses != nil {
		feeds = s.feedStatuses(now)
	}
	if len(feeds) == 0 {
		feeds = []FeedStatus{
			{ID: "cop-feeds", Type: "multi-source", Status: "unconfigured"},
		}
	}
	return Attribution{
		QueriedAt:       now.UTC().Format(time.RFC3339Nano),
		DamagedEntities: damaged,
		Truncated:       truncated,
		Feeds:           feeds,
	}
}

func (s *Server) callQueryEntitiesByPrefix(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	if s.graphql == nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "graphql_unavailable", Message: "GraphQL query client unavailable"}
	}
	var args struct {
		Prefix    string      `json:"prefix"`
		Limit     *int        `json:"limit,omitempty"`
		Cursor    string      `json:"cursor,omitempty"`
		BBox      *BBoxFilter `json:"bbox,omitempty"`
		Near      *NearFilter `json:"near,omitempty"`
		Freshness string      `json:"freshness,omitempty"`
	}
	if err := decodeStrictJSONObject(rawArgs, &args); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	prefix := strings.TrimSpace(args.Prefix)
	if prefix == "" || len(prefix) > 128 {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: "prefix must be 1..128 characters"}
	}
	limit := defaultAnalystLimit
	if args.Limit != nil {
		if *args.Limit < 1 || *args.Limit > maxAnalystLimit {
			return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: fmt.Sprintf("limit %d out of [1..%d]", *args.Limit, maxAnalystLimit)}
		}
		limit = *args.Limit
	}
	if err := validateSpatialFilters(args.BBox, args.Near); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	freshness, err := validateFreshnessFilter(args.Freshness)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}

	resp, err := s.graphql.EntitiesByPrefix(ctx, prefix, limit, strings.TrimSpace(args.Cursor))
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "graphql_error", Message: err.Error()}
	}
	now := s.now().UTC()
	matched := make([]AnalystEntity, 0, len(resp.Entities))
	for _, rec := range resp.Entities {
		ent := summarizeEntity(rec, now)
		if matchesEntityFilters(&ent, args.BBox, args.Near, freshness) {
			matched = append(matched, ent)
		}
	}
	return map[string]any{
		"entities":    matched,
		"total":       resp.Total,
		"next_cursor": resp.NextCursor,
		"attribution": s.buildAttribution(now, resp.DamagedEntities, resp.NextCursor != ""),
	}, nil
}

func isAllowedAnalystPredicate(pred string) bool {
	p := strings.TrimSpace(pred)
	if p == "" || len(p) > 128 {
		return false
	}
	for _, prefix := range []string{"uxs.", "cop.", "geo.", "dcterms.", "dc.terms."} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func (s *Server) callQueryEntitiesByPredicate(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	if s.graphql == nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "graphql_unavailable", Message: "GraphQL query client unavailable"}
	}
	var args struct {
		Predicate string      `json:"predicate"`
		Value     string      `json:"value,omitempty"`
		Limit     *int        `json:"limit,omitempty"`
		BBox      *BBoxFilter `json:"bbox,omitempty"`
		Near      *NearFilter `json:"near,omitempty"`
		Freshness string      `json:"freshness,omitempty"`
	}
	if err := decodeStrictJSONObject(rawArgs, &args); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	if !isAllowedAnalystPredicate(args.Predicate) {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: "predicate must start with uxs., cop., geo., dcterms., or dc.terms."}
	}
	limit := defaultAnalystLimit
	if args.Limit != nil {
		if *args.Limit < 1 || *args.Limit > maxAnalystLimit {
			return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: fmt.Sprintf("limit %d out of [1..%d]", *args.Limit, maxAnalystLimit)}
		}
		limit = *args.Limit
	}
	if err := validateSpatialFilters(args.BBox, args.Near); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	freshness, err := validateFreshnessFilter(args.Freshness)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}

	resp, err := s.graphql.EntitiesByPredicate(ctx, strings.TrimSpace(args.Predicate), args.Value, limit)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "graphql_error", Message: err.Error()}
	}

	now := s.now().UTC()
	damaged := resp.DamagedEntities
	matched := make([]AnalystEntity, 0, len(resp.EntityIDs))
	for _, id := range resp.EntityIDs {
		rec, dmg, eErr := s.graphql.Entity(ctx, id)
		damaged += dmg
		if eErr != nil || rec == nil {
			continue
		}
		ent := summarizeEntity(*rec, now)
		if matchesEntityFilters(&ent, args.BBox, args.Near, freshness) {
			matched = append(matched, ent)
		}
	}
	return map[string]any{
		"entities":    matched,
		"attribution": s.buildAttribution(now, damaged, len(resp.EntityIDs) >= limit),
	}, nil
}

func (s *Server) callQueryPathSearch(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	if s.graphql == nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "graphql_unavailable", Message: "GraphQL query client unavailable"}
	}
	var args struct {
		StartEntity string   `json:"start_entity"`
		Direction   string   `json:"direction"`
		MaxDepth    int      `json:"max_depth"`
		MaxNodes    *int     `json:"max_nodes,omitempty"`
		Predicates  []string `json:"predicates,omitempty"`
	}
	if err := decodeStrictJSONObject(rawArgs, &args); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	if _, err := semtypes.ParseEntityID(strings.TrimSpace(args.StartEntity)); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: fmt.Sprintf("invalid start_entity: %v", err)}
	}
	switch args.Direction {
	case "outgoing", "incoming", "both":
	default:
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: "direction must be outgoing, incoming, or both"}
	}
	if args.MaxDepth < 1 || args.MaxDepth > maxPathSearchDepth {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: fmt.Sprintf("max_depth %d out of [1..%d]", args.MaxDepth, maxPathSearchDepth)}
	}
	maxNodes := defaultPathNodes
	if args.MaxNodes != nil {
		if *args.MaxNodes < 1 || *args.MaxNodes > maxPathSearchNodes {
			return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: fmt.Sprintf("max_nodes %d out of [1..%d]", *args.MaxNodes, maxPathSearchNodes)}
		}
		maxNodes = *args.MaxNodes
	}
	if len(args.Predicates) > 16 {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: "predicates exceeds limit of 16"}
	}
	for _, p := range args.Predicates {
		if strings.TrimSpace(p) == "" {
			return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: "predicates must be non-empty"}
		}
	}

	resp, err := s.graphql.PathSearch(ctx, strings.TrimSpace(args.StartEntity), args.Direction, args.MaxDepth, maxNodes, args.Predicates)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "graphql_error", Message: err.Error()}
	}
	now := s.now().UTC()
	return map[string]any{
		"entities":    resp.Entities,
		"paths":       resp.Paths,
		"truncated":   resp.Truncated,
		"attribution": s.buildAttribution(now, resp.DamagedEntities, resp.Truncated),
	}, nil
}

func (s *Server) callFlyTo(rawArgs json.RawMessage) (any, error) {
	var p FlyToPayload
	if err := decodeStrictJSONObject(rawArgs, &p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	if err := validateFlyTo(p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	dir, delivered, err := s.director.Publish(DirectiveFlyTo, p)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "publish_error", Message: err.Error()}
	}
	return map[string]any{"directive": dir, "delivered_clients": delivered}, nil
}

func (s *Server) callTetherEntity(rawArgs json.RawMessage) (any, error) {
	var p TetherEntityPayload
	if err := decodeStrictJSONObject(rawArgs, &p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	if err := validateTetherEntity(p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	dir, delivered, err := s.director.Publish(DirectiveTetherEntity, p)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "publish_error", Message: err.Error()}
	}
	return map[string]any{"directive": dir, "delivered_clients": delivered}, nil
}

func (s *Server) callToggleLayer(rawArgs json.RawMessage) (any, error) {
	var p ToggleLayerPayload
	if err := decodeStrictJSONObject(rawArgs, &p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	if err := validateToggleLayer(p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	dir, delivered, err := s.director.Publish(DirectiveToggleLayer, p)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "publish_error", Message: err.Error()}
	}
	return map[string]any{"directive": dir, "delivered_clients": delivered}, nil
}

func (s *Server) callSetOpticsPreset(rawArgs json.RawMessage) (any, error) {
	var p SetOpticsPresetPayload
	if err := decodeStrictJSONObject(rawArgs, &p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	if err := validateSetOpticsPreset(p); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	dir, delivered, err := s.director.Publish(DirectiveSetOpticsPreset, p)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInternalError, Reason: "publish_error", Message: err.Error()}
	}
	return map[string]any{"directive": dir, "delivered_clients": delivered}, nil
}

func (s *Server) callDrawAnnotation(ctx context.Context, rawArgs json.RawMessage, author string) (any, error) {
	var req DrawAnnotationRequest
	if err := decodeStrictJSONObject(rawArgs, &req); err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_params", Message: err.Error()}
	}
	if !copvocab.IsValidAnnotationAuthor(author) {
		author = copvocab.AnnotationAuthorMCP
	}
	res, err := s.CreateAnnotation(ctx, req, author)
	if err != nil {
		return nil, &ToolError{Code: jsonRPCInvalidParams, Reason: "invalid_annotation", Message: err.Error()}
	}
	return res, nil
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

// ServeMCP handles POST /cop/mcp (MCP JSON-RPC 2.0 over HTTP only).
func (s *Server) ServeMCP(w http.ResponseWriter, r *http.Request, shutdownCtx context.Context) {
	raw, ok := readBoundedBody(w, r, MaxMCPBodyBytes)
	if !ok {
		return
	}
	var req jsonRPCRequest
	if err := decodeStrictJSONObject(raw, &req); err != nil {
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &jsonRPCError{Code: jsonRPCParseError, Message: err.Error()},
		})
		return
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		id := req.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &jsonRPCError{Code: jsonRPCInvalidRequest, Message: "jsonrpc 2.0 and non-empty method are required"},
		})
		return
	}

	// JSON-RPC 2.0 notifications omit "id" and receive 202 Accepted with no body.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	id := req.ID

	reqCtx, cleanup := bindShutdownContext(r.Context(), shutdownCtx)
	defer cleanup()

	switch req.Method {
	case "initialize":
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    mcpServerName,
					"version": s.version,
				},
			},
		})
	case "ping":
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result:  map[string]any{},
		})
	case "tools/list":
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"tools": s.ToolDefinitions(),
			},
		})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments,omitempty"`
		}
		if err := decodeStrictJSONObject(req.Params, &params); err != nil {
			writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &jsonRPCError{Code: jsonRPCInvalidParams, Message: err.Error()},
			})
			return
		}
		res, err := s.CallTool(reqCtx, params.Name, params.Arguments, copvocab.AnnotationAuthorMCP)
		if err != nil {
			var te *ToolError
			if errors.As(err, &te) {
				writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
					JSONRPC: "2.0",
					ID:      id,
					Error: &jsonRPCError{
						Code:    te.Code,
						Message: te.Message,
						Data:    map[string]any{"code": te.Reason},
					},
				})
				return
			}
			writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &jsonRPCError{Code: jsonRPCInternalError, Message: err.Error()},
			})
			return
		}
		encoded, _ := json.Marshal(res)
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": string(encoded)},
				},
				"structuredContent": res,
				"isError":           false,
			},
		})
	default:
		writeJSONRPC(w, http.StatusOK, jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &jsonRPCError{Code: jsonRPCMethodNotFound, Message: fmt.Sprintf("unsupported MCP method %q", req.Method)},
		})
	}
}

func readBoundedBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	limited := http.MaxBytesReader(w, r.Body, limit)
	defer func() { _ = limited.Close() }()
	raw, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONError(w, http.StatusBadRequest, "request_too_large", fmt.Sprintf("request body exceeds %d byte limit", limit))
			return nil, false
		}
		writeJSONError(w, http.StatusBadRequest, "bad_request", "failed to read request body")
		return nil, false
	}
	return raw, true
}

func decodeStrictJSONObject(raw []byte, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func bindShutdownContext(base, shutdownCtx context.Context) (context.Context, func()) {
	if shutdownCtx == nil {
		return base, func() {}
	}
	reqCtx, cancel := context.WithCancel(base)
	stop := context.AfterFunc(shutdownCtx, cancel)
	return reqCtx, func() {
		stop()
		cancel()
	}
}

func writeJSONRPC(w http.ResponseWriter, status int, resp jsonRPCResponse) {
	encoded, _ := json.Marshal(resp)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSONEnvelope(w, status, map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}

func writeJSONEnvelope(w http.ResponseWriter, status int, payload any) {
	encoded, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

func randomHexBytes(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
